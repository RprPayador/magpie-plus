package sessions

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/yetone/magpie/internal/dirent"
)

// AgyContextTurn is one model turn parsed from an Antigravity/agy
// conversation's plain transcript.jsonl alongside title and model metadata.
type AgyContextTurn struct {
	ConvID        string
	StepIndex     int
	Turn          int
	Time          time.Time
	Title         string
	Model         string
	Input         int
	CacheRead     int
	Output        int
	UserText      string
	AssistantText string
	Breakdown     *LocalPromptBreakdown
}

type agyRawStep struct {
	Step      *int    `json:"step_index"`
	Source    string  `json:"source"`
	Type      string  `json:"type"`
	CreatedAt string  `json:"created_at"`
	Input     *int    `json:"input_tokens"`
	CacheRead *int    `json:"cache_read_tokens"`
	Output    *int    `json:"output_tokens"`
	Content   string  `json:"content"`
	Thinking  string  `json:"thinking"`
	ToolCalls []struct {
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	} `json:"tool_calls"`
	Media []struct {
		MimeType string `json:"mime_type"`
		URI      string `json:"uri"`
	} `json:"media"`
}

type agyCacheKey struct {
	path    string
	size    int64
	modNano int64
	dbMod   int64
	title   string
}

type agyCachedFile struct {
	key   agyCacheKey
	byDay map[string][]AgyContextTurn
}

var (
	agyCtxMu    sync.Mutex
	agyCtxCache = map[string]agyCachedFile{}
)

const agyMaxDayPoints = 120

// AgyContextTurnsForDays returns live Antigravity/agy context turns from
// ~/.gemini/antigravity, antigravity-insiders, and antigravity-cli for the
// given local YYYY-MM-DD days, plus a stable cache stamp across those files.
func AgyContextTurnsForDays(days []string) ([]AgyContextTurn, string) {
	dirs := []string{AntigravityAppDir(), AntigravityInsidersDir(), AgyDir()}
	return agyContextTurnsIn(dirs, days, runtime.GOOS)
}

func agyContextTurnsIn(dirs, days []string, goos string) ([]AgyContextTurn, string) {
	if len(days) == 0 {
		return nil, ""
	}
	wantDays := make(map[string]bool, len(days))
	oldestDay := days[0]
	for _, d := range days {
		wantDays[d] = true
		if d < oldestDay {
			oldestDay = d
		}
	}
	cutoff := time.Now().AddDate(0, 0, -31)
	if parsed, err := time.ParseInLocation("2006-01-02", oldestDay, time.Local); err == nil {
		// Give 24h slack before local midnight of oldestDay for UTC/timezone boundary.
		cutoff = parsed.Add(-24 * time.Hour)
	}

	var out []AgyContextTurn
	stampHash := sha256.New()

	for _, base := range dirs {
		brain := filepath.Join(base, "brain")
		entries, err := os.ReadDir(brain)
		if err != nil || len(entries) == 0 {
			continue
		}
		summaries := agySummariesOn(base, goos)
		for _, e := range entries {
			if !dirent.IsFolder(brain, e) {
				continue
			}
			convID := e.Name()
			if !safeID.MatchString(convID) {
				continue
			}
			trPath := filepath.Join(brain, convID, ".system_generated", "logs", "transcript_full.jsonl")
			fi, err := os.Stat(trPath)
			if err != nil {
				trPath = filepath.Join(brain, convID, ".system_generated", "logs", "transcript.jsonl")
				fi, err = os.Stat(trPath)
				if err != nil {
					continue
				}
			}
			if fi.ModTime().Before(cutoff) {
				continue
			}

			dbPath := agyConversationDB(trPath)
			var dbMod int64
			for _, p := range []string{dbPath, dbPath + "-wal"} {
				if dfi, derr := os.Stat(p); derr == nil {
					dbMod ^= dfi.ModTime().UnixNano() + dfi.Size()
				}
			}

			title := ""
			if s, ok := summaries[convID]; ok {
				title = strings.TrimSpace(s.Title)
				if title == "" {
					title = strings.TrimSpace(s.Preview)
				}
			}

			key := agyCacheKey{
				path:    trPath,
				size:    fi.Size(),
				modNano: fi.ModTime().UnixNano(),
				dbMod:   dbMod,
				title:   title,
			}

			stampHash.Write([]byte(trPath))
			stampHash.Write([]byte{0})
			stampHash.Write([]byte(strconv.FormatInt(key.size, 10)))
			stampHash.Write([]byte{0})
			stampHash.Write([]byte(strconv.FormatInt(key.modNano, 10)))
			stampHash.Write([]byte{0})
			stampHash.Write([]byte(strconv.FormatInt(key.dbMod, 10)))
			stampHash.Write([]byte{0})
			stampHash.Write([]byte(title))
			stampHash.Write([]byte{'\n'})

			agyCtxMu.Lock()
			cached, ok := agyCtxCache[trPath]
			agyCtxMu.Unlock()
			var byDay map[string][]AgyContextTurn
			if ok && cached.key == key {
				byDay = cached.byDay
			} else {
				byDay = parseAgyTranscriptTurns(trPath, dbPath, convID, title, cutoff)
				agyCtxMu.Lock()
				agyCtxCache[trPath] = agyCachedFile{key: key, byDay: byDay}
				agyCtxMu.Unlock()
			}
			for day, list := range byDay {
				if wantDays[day] {
					out = append(out, list...)
				}
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out, hex.EncodeToString(stampHash.Sum(nil)[:12])
}

func parseAgyTranscriptTurns(trPath, dbPath, convID, title string, cutoff time.Time) map[string][]AgyContextTurn {
	f, err := os.Open(trPath)
	if err != nil {
		return nil
	}
	defer f.Close()

	stepModels := agyStepModels(dbPath)
	defaultModel := "gemini-3.8-flash"
	if len(stepModels) > 0 {
		bestIdx := -1
		for k, m := range stepModels {
			if m != "" && k > bestIdx {
				bestIdx = k
				defaultModel = m
			}
		}
	}

	byDay := map[string][]AgyContextTurn{}
	stepSeen := map[int]int{}
	addedSteps := map[int]bool{}
	acc := newLocalPromptAcc()
	lastUser := ""
	resolvedTitle := title
	turn := 0

	br := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 && len(line) <= 16<<20 {
			line = bytes.TrimSpace(line)
			if len(line) > 0 {
				var s agyRawStep
				if json.Unmarshal(line, &s) == nil {
					switch s.Type {
					case "USER_INPUT":
						txt := extractAgyUserText(s.Content)
						if txt != "" {
							lastUser = txt
							if resolvedTitle == "" {
								firstLine := strings.SplitN(txt, "\n", 2)[0]
								resolvedTitle = clipRunes(firstLine, 60)
							}
							acc.startUserTurn(estPromptTokens(txt))
						} else if len(s.Media) > 0 {
							acc.startUserTurn(0)
						}
						for _, m := range s.Media {
							name := filepath.Base(m.URI)
							if name == "" || name == "." {
								name = "user-image"
							}
							acc.addInlineImage(name)
						}
						if len(stepModels) == 0 && strings.Contains(s.Content, "changed setting `Model Selection`") {
							if m := parseAgySettingModel(s.Content); m != "" {
								defaultModel = m
							}
						}
					case "CHECKPOINT":
						acc.onCompactionSummary(s.Content)
					case "GENERIC":
						toks := estPromptTokens(s.Content)
						for _, m := range s.Media {
							name := filepath.Base(m.URI)
							if name == "" || name == "." {
								name = "tool-image"
							}
							acc.addInlineImage(name)
						}
						if len(acc.pendingTools) > 0 {
							acc.recordToolOutput("", toks)
						} else if toks > 0 {
							if s.Source == "SYSTEM" || strings.Contains(s.Content, "background") || strings.Contains(s.Content, "Command") {
								acc.recordToolOutput("background_task", toks)
							} else {
								acc.addTurnTokens(toks)
							}
						}
					case "PLANNER_RESPONSE":
						stepIdx := turn + 1
						if s.Step != nil {
							stepIdx = *s.Step
						}
						if s.Input != nil || s.CacheRead != nil {
							var inTok, cacheTok, outTok int
							if s.Input != nil {
								inTok = *s.Input
							}
							if s.CacheRead != nil {
								cacheTok = *s.CacheRead
							}
							if s.Output != nil {
								outTok = *s.Output
							}
							if inTok+cacheTok > 0 {
								bd := acc.snapshot(inTok + cacheTok)
								if dt, terr := time.Parse(time.RFC3339, s.CreatedAt); terr == nil && !dt.Before(cutoff) {
									model := stepModels[stepIdx]
									if model == "" {
										model = defaultModel
									}
									var assistant string
									if s.Content != "" {
										assistant = clipRunes(s.Content, 700)
									} else if len(s.ToolCalls) > 0 {
										var names []string
										for _, tc := range s.ToolCalls {
											if tc.Name != "" {
												names = append(names, tc.Name)
											}
										}
										if len(names) > 0 {
											assistant = "[tools] " + strings.Join(names, ", ")
										}
									}
									day := dt.Local().Format("2006-01-02")
									if idx, exists := stepSeen[stepIdx]; exists && idx < len(byDay[day]) {
										t := byDay[day][idx]
										t.Input, t.CacheRead, t.Output = inTok, cacheTok, outTok
										t.Model = model
										t.AssistantText = assistant
										t.Breakdown = bd
										byDay[day][idx] = t
									} else {
										turn++
										stepSeen[stepIdx] = len(byDay[day])
										byDay[day] = append(byDay[day], AgyContextTurn{
											ConvID:        convID,
											StepIndex:     stepIdx,
											Turn:          turn,
											Time:          dt,
											Title:         resolvedTitle,
											Model:         model,
											Input:         inTok,
											CacheRead:     cacheTok,
											Output:        outTok,
											UserText:      clipRunes(lastUser, 700),
											AssistantText: assistant,
											Breakdown:     bd,
										})
									}
								}
							}
						}
						if s.Step == nil || !addedSteps[*s.Step] {
							if s.Step != nil {
								addedSteps[*s.Step] = true
							}
							if s.Thinking != "" {
								acc.addTurnTokens(estPromptTokens(s.Thinking))
							}
							if s.Content != "" {
								acc.addTurnTokens(estPromptTokens(s.Content))
							}
							for _, tc := range s.ToolCalls {
								acc.recordToolCall(tc.Name, tc.Args, estPromptTokens(tc.Name)+estPromptTokens(string(tc.Args)))
							}
						}
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			break
		}
	}

	for day, list := range byDay {
		if resolvedTitle != "" {
			for i := range list {
				if list[i].Title == "" {
					list[i].Title = resolvedTitle
				}
			}
		}
		byDay[day] = downsampleAgyDayTurns(list, agyMaxDayPoints)
	}
	return byDay
}

func downsampleAgyDayTurns(steps []AgyContextTurn, maxPoints int) []AgyContextTurn {
	if len(steps) <= maxPoints || maxPoints <= 2 {
		return steps
	}
	keep := map[int]bool{0: true, len(steps) - 1: true}
	tailStart := max(0, len(steps)-48)
	for i := tailStart; i < len(steps); i++ {
		keep[i] = true
	}
	for i := 1; i < len(steps); i++ {
		prevTok := steps[i-1].Input + steps[i-1].CacheRead
		currTok := steps[i].Input + steps[i].CacheRead
		if prevTok > 0 && float64(currTok) < float64(prevTok)*0.85 && (prevTok-currTok) >= 5000 {
			keep[i-1] = true
			keep[i] = true
		}
	}
	budget := maxPoints - len(keep)
	if budget > 0 && tailStart > 1 {
		step := max(1, (tailStart-1)/budget)
		for i := 1; i < tailStart && len(keep) < maxPoints; i += step {
			keep[i] = true
		}
	}
	idxs := make([]int, 0, len(keep))
	for i := range keep {
		idxs = append(idxs, i)
	}
	sort.Ints(idxs)
	out := make([]AgyContextTurn, 0, len(idxs))
	for _, i := range idxs {
		out = append(out, steps[i])
	}
	return out
}

func extractAgyUserText(raw string) string {
	const openTag = "<USER_REQUEST>"
	const closeTag = "</USER_REQUEST>"
	if i := strings.Index(raw, openTag); i >= 0 {
		rest := raw[i+len(openTag):]
		if j := strings.Index(rest, closeTag); j >= 0 {
			return strings.TrimSpace(rest[:j])
		}
	}
	return strings.TrimSpace(raw)
}

func parseAgySettingModel(content string) string {
	const marker = "from "
	const toMarker = " to "
	idx := strings.Index(content, "changed setting `Model Selection`")
	if idx < 0 {
		return ""
	}
	sub := content[idx:]
	if i := strings.Index(sub, toMarker); i >= 0 {
		sub = sub[i+len(toMarker):]
		if dot := strings.Index(sub, "."); dot >= 0 {
			low := strings.ToLower(strings.TrimSpace(sub[:dot]))
			if strings.Contains(low, "gemini 3.8 flash") {
				if strings.Contains(low, "high") {
					return "gemini-3.8-flash-high"
				}
				return "gemini-3.8-flash"
			}
			low = strings.NewReplacer(" ", "-", "(", "", ")", "").Replace(low)
			return low
		}
	}
	_ = marker
	return ""
}

func clipRunes(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) <= maxLen {
		return s
	}
	var b strings.Builder
	b.Grow(maxLen + 4)
	n := 0
	for _, r := range s {
		if n >= maxLen {
			b.WriteRune('…')
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}
