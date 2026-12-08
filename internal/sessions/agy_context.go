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
	Agent      string
	ConvID     string
	Parent     string
	ResponseID string
	Millis     int64
	StepIndex  int
	Turn       int
	Time       time.Time
	Title      string
	Model      string
	Input      int
	CacheRead  int
	CacheWrite int
	Reasoning  int
	Output     int
	Breakdown  *LocalPromptBreakdown
}

type agyRawStep struct {
	Step       *int   `json:"step_index"`
	Source     string `json:"source"`
	Type       string `json:"type"`
	CreatedAt  string `json:"created_at"`
	Input      *int   `json:"input_tokens"`
	CacheRead  *int   `json:"cache_read_tokens"`
	CacheWrite int    `json:"cache_write_tokens"`
	Reasoning  int    `json:"reasoning_tokens"`
	ResponseID string `json:"response_id"`
	Output     *int   `json:"output_tokens"`
	Content    string `json:"content"`
	Thinking   string `json:"thinking"`
	ToolCalls  []struct {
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

type agyContextSource struct {
	dir    string
	agent  string
	prefix string
}

// AgyContextTurnsForDays returns live Antigravity/agy context turns from
// ~/.gemini/antigravity, antigravity-insiders, and every agy data folder
// (antigravity-cli, T3 Code profiles, and Orca agy-sessions slots) for the
// given local YYYY-MM-DD days, plus a stable cache stamp across those files.
func AgyContextTurnsForDays(days []string) ([]AgyContextTurn, string) {
	var sources []agyContextSource
	if Reads("antigravity") {
		sources = append(sources,
			agyContextSource{dir: AntigravityAppDir(), agent: "antigravity"},
			agyContextSource{dir: AntigravityInsidersDir(), agent: "antigravity", prefix: "insiders-"},
		)
	}
	if Reads("agy") {
		for _, d := range agyDataDirs() {
			sources = append(sources, agyContextSource{dir: d, agent: "agy"})
		}
	}
	return agyContextTurnsInSources(sources, days, runtime.GOOS)
}

func agyContextTurnsIn(dirs, days []string, goos string) ([]AgyContextTurn, string) {
	sources := make([]agyContextSource, 0, len(dirs))
	for _, base := range dirs {
		src := agyContextSource{dir: base, agent: "antigravity"}
		switch filepath.Base(base) {
		case "antigravity-cli":
			src.agent = "agy"
		case "antigravity-insiders":
			src.prefix = "insiders-"
		}
		sources = append(sources, src)
	}
	return agyContextTurnsInSources(sources, days, goos)
}

func agyContextTurnsInSources(sources []agyContextSource, days []string, goos string) ([]AgyContextTurn, string) {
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

	type convEntry struct {
		src     agyContextSource
		convID  string
		trPath  string
		dbPath  string
		size    int64
		modNano int64
		dbMod   int64
		title   string
		parent  string
	}
	picked := make(map[string]convEntry)
	var order []string

	for _, src := range sources {
		base := src.dir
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

			title, parent := "", ""
			if s, ok := summaries[convID]; ok {
				if safeID.MatchString(s.Parent) && s.Parent != convID {
					parent = src.prefix + s.Parent
				}
				title = strings.TrimSpace(s.Title)
				if title == "" {
					title = strings.TrimSpace(s.Preview)
				}
			}

			entry := convEntry{
				src:     src,
				convID:  convID,
				trPath:  trPath,
				dbPath:  dbPath,
				size:    fi.Size(),
				modNano: fi.ModTime().UnixNano(),
				dbMod:   dbMod,
				title:   title,
				parent:  parent,
			}
			dedupKey := src.agent + "\x00" + src.prefix + convID
			if prev, exists := picked[dedupKey]; exists {
				if entry.modNano > prev.modNano || (entry.modNano == prev.modNano && entry.size > prev.size) {
					picked[dedupKey] = entry
				}
			} else {
				picked[dedupKey] = entry
				order = append(order, dedupKey)
			}
		}
	}

	var out []AgyContextTurn
	stampHash := sha256.New()

	for _, dk := range order {
		entry := picked[dk]
		key := agyCacheKey{
			path:    entry.trPath,
			size:    entry.size,
			modNano: entry.modNano,
			dbMod:   entry.dbMod,
			title:   entry.title,
		}

		stampHash.Write([]byte(entry.trPath))
		stampHash.Write([]byte{0})
		stampHash.Write([]byte(strconv.FormatInt(key.size, 10)))
		stampHash.Write([]byte{0})
		stampHash.Write([]byte(strconv.FormatInt(key.modNano, 10)))
		stampHash.Write([]byte{0})
		stampHash.Write([]byte(strconv.FormatInt(key.dbMod, 10)))
		stampHash.Write([]byte{0})
		stampHash.Write([]byte(entry.title))
		stampHash.Write([]byte{'\n'})

		agyCtxMu.Lock()
		cached, ok := agyCtxCache[entry.trPath]
		agyCtxMu.Unlock()
		var byDay map[string][]AgyContextTurn
		if ok && cached.key == key {
			byDay = cached.byDay
		} else {
			byDay = parseAgyTranscriptTurns(entry.trPath, entry.dbPath, entry.convID, entry.title)
			agyCtxMu.Lock()
			agyCtxCache[entry.trPath] = agyCachedFile{key: key, byDay: byDay}
			agyCtxMu.Unlock()
		}
		for day, list := range byDay {
			if wantDays[day] {
				for _, turn := range list {
					turn.Agent, turn.ConvID, turn.Parent = entry.src.agent, entry.src.prefix+entry.convID, entry.parent
					out = append(out, turn)
				}
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out, hex.EncodeToString(stampHash.Sum(nil)[:12])
}

func parseAgyTranscriptTurns(trPath, dbPath, convID, title string) map[string][]AgyContextTurn {
	f, err := os.Open(trPath)
	if err != nil {
		return nil
	}
	defer f.Close()

	stepModels, stepTimes := agyStepsOf(dbPath)
	defaultModel := "unknown"

	byDay := map[string][]AgyContextTurn{}
	type location struct {
		day string
		i   int
	}
	stepSeen := map[int]location{}
	addedSteps := map[int]bool{}
	acc := newLocalPromptAcc()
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
					case "SYSTEM", "SYSTEM_PROMPT", "CONTEXT", "REMINDER":
						acc.addContextText(s.Content)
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
						if s.Input != nil || s.CacheRead != nil || s.CacheWrite > 0 {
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
							if inTok+cacheTok+s.CacheWrite > 0 {
								if dt, terr := time.Parse(time.RFC3339, s.CreatedAt); terr == nil {
									model := stepModels[stepIdx]
									if model == "" {
										model = defaultModel
									}
									day := dt.Local().Format(time.DateOnly)
									if loc, exists := stepSeen[stepIdx]; exists {
										// A completed line may replace an earlier partial write of the step.
										t := &byDay[loc.day][loc.i]
										t.Input, t.CacheRead, t.CacheWrite, t.Output = inTok, cacheTok, s.CacheWrite, outTok
										t.Reasoning = s.Reasoning
										if s.ResponseID != "" {
											t.ResponseID = s.ResponseID
										}
									} else {
										turn++
										stepSeen[stepIdx] = location{day, len(byDay[day])}
										byDay[day] = append(byDay[day], AgyContextTurn{
											ConvID: convID, StepIndex: stepIdx, Turn: turn, Time: dt, Title: resolvedTitle, Model: model,
											Input: inTok, CacheRead: cacheTok, CacheWrite: s.CacheWrite, Output: outTok, Reasoning: s.Reasoning,
											ResponseID: s.ResponseID, Millis: stepTimes[stepIdx].millis,
											Breakdown: acc.snapshot(inTok + cacheTok + s.CacheWrite),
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
		byDay[day] = list
	}
	return byDay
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
