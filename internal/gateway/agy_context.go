package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/sessions"
	"github.com/yetone/magpie/internal/usage"
)

const sharedRoutingPrefix = ".shared-"

// AgyContextRoutesForDays converts live local Antigravity/agy transcript turns
// into synthetic gateway.Route entries for the Context tab and cross-device sync.
func AgyContextRoutesForDays(days []string) ([]Route, string) {
	turns, stamp := sessions.AgyContextTurnsForDays(days)
	if len(turns) == 0 {
		return nil, stamp
	}
	out := make([]Route, 0, len(turns))
	for _, t := range turns {
		totalIn := t.Input + t.CacheRead
		if totalIn <= 0 {
			continue
		}
		out = append(out, Route{
			ID:       agyRouteID(t.ConvID, t.StepIndex),
			Time:     t.Time,
			Agent:    "antigravity",
			Session:  t.ConvID,
			Title:    t.Title,
			Model:    t.Model,
			Provider: "antigravity",
			Done:     true,
			Status:   200,
			Millis:   1000,
			Tokens:   totalIn + t.Output,
			Output:   t.Output,
			Usage: []RouteUsage{
				{
					Provider:  "antigravity",
					Model:     t.Model,
					Input:     t.Input,
					Output:    t.Output,
					CacheRead: t.CacheRead,
				},
			},
			Prompt: &Prompt{
				Window:  agyWindowFor(t.Model),
				Tokens:  totalIn,
				Counted: true,
				Turns:   t.Turn,
				Parts: []PromptPart{
					{
						Kind:   PartChat,
						Tokens: totalIn,
						Items: []PromptItem{
							{
								Name:   fmt.Sprintf("turn-%d", t.Turn),
								Tag:    "turn",
								Tokens: totalIn,
							},
						},
					},
				},
			},
		})
	}
	return out, stamp
}

func agyRouteID(convID string, stepIndex int) int64 {
	sum := sha256.Sum256([]byte(convID + ":" + strconv.Itoa(stepIndex)))
	v := binary.BigEndian.Uint64(sum[:8]) % 8000000000000000
	return 9000000000000000 + int64(v)
}

func agyWindowFor(model string) int {
	low := strings.ToLower(model)
	if strings.Contains(low, "gemini") || strings.Contains(low, "hydrogen") || strings.Contains(low, "argon") {
		return 1000000
	}
	return 200000
}

// OwnRoutingDays returns this computer's own non-via routing records (plus
// live local Antigravity/agy context turns) per local YYYY-MM-DD day since
// `since`, encoded as compact JSONL bytes ready for WebDAV sync.
func OwnRoutingDays(since time.Time, viaResponseIDs map[string]bool, viaTimeAgents map[string]bool) map[string][]byte {
	today := time.Now().Local()
	start := time.Date(since.Local().Year(), since.Local().Month(), since.Local().Day(), 0, 0, 0, 0, time.Local)
	end := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.Local)

	var days []string
	want := map[string]bool{}
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		ds := d.Format(dayForm)
		days = append(days, ds)
		want[ds] = true
	}

	byDay := map[string]map[int64]Route{}
	for _, df := range historyFiles(HistoryDir()) {
		if !want[df.day] || !isOwnRoutingFile(filepath.Base(df.path), df.day) {
			continue
		}
		readDay(df.path, func(line []byte) bool {
			var r Route
			if json.Unmarshal(line, &r) != nil || !r.Done || r.ID == 0 {
				return true
			}
			if r.ResponseID != "" && viaResponseIDs[r.ResponseID] {
				return true
			}
			if r.Agent != "" && !r.Time.IsZero() {
				k := r.Time.UTC().Truncate(time.Second).Format(time.RFC3339) + "\x00" + r.Agent
				if viaTimeAgents[k] {
					return true
				}
			}
			day := r.Time.Local().Format(dayForm)
			if !want[day] {
				day = df.day
			}
			m := byDay[day]
			if m == nil {
				m = map[int64]Route{}
				byDay[day] = m
			}
			m[r.ID] = r
			return true
		})
	}

	agyRoutes, _ := AgyContextRoutesForDays(days)
	for _, r := range agyRoutes {
		day := r.Time.Local().Format(dayForm)
		if !want[day] {
			continue
		}
		m := byDay[day]
		if m == nil {
			m = map[int64]Route{}
			byDay[day] = m
		}
		m[r.ID] = r
	}

	out := map[string][]byte{}
	for day, m := range byDay {
		if len(m) == 0 {
			continue
		}
		list := make([]Route, 0, len(m))
		for _, r := range m {
			list = append(list, r)
		}
		sort.SliceStable(list, func(i, j int) bool {
			if !list[i].Time.Equal(list[j].Time) {
				return list[i].Time.Before(list[j].Time)
			}
			return list[i].ID < list[j].ID
		})
		if len(list) > historyMax {
			list = list[len(list)-historyMax:]
		}
		var buf bytes.Buffer
		for _, r := range list {
			b, err := json.Marshal(r)
			if err != nil {
				continue
			}
			buf.Write(b)
			buf.WriteByte('\n')
		}
		if buf.Len() > 0 {
			out[day] = buf.Bytes()
		}
	}
	return out
}

func isOwnRoutingFile(name, day string) bool {
	if name == day+".jsonl" || name == day+".jsonl.gz" {
		return true
	}
	rest, ok := strings.CutPrefix(name, day+".")
	if !ok {
		return false
	}
	rest = strings.TrimSuffix(rest, ".gz")
	num, ok := strings.CutSuffix(rest, ".jsonl")
	if !ok || num == "" {
		return false
	}
	_, err := strconv.Atoi(num)
	return err == nil
}

func sharedRoutingPath(who, day string) (string, bool) {
	if !usage.ValidComputer(who) {
		return "", false
	}
	if _, err := time.Parse(dayForm, day); err != nil {
		return "", false
	}
	return filepath.Join(HistoryDir(), day+sharedRoutingPrefix+who+".jsonl"), true
}

// KeepSharedRouting stores another computer's synced routing day JSONL on disk
// so gateway.History picks it up cleanly for the Context and Routing views.
func KeepSharedRouting(who, day string, jsonl []byte) error {
	p, ok := sharedRoutingPath(who, day)
	if !ok {
		return fmt.Errorf("invalid shared routing target %q/%q", who, day)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, jsonl, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// DropSharedRouting removes a previously synced computer's routing day file.
func DropSharedRouting(who, day string) {
	if p, ok := sharedRoutingPath(who, day); ok {
		_ = os.Remove(p)
	}
}

// SharedRoutingKept lists currently cached "<who>/<day>" shared routing files.
func SharedRoutingKept() []string {
	entries, _ := os.ReadDir(HistoryDir())
	var out []string
	for _, e := range entries {
		name := e.Name()
		day, rest, ok := strings.Cut(name, sharedRoutingPrefix)
		if !ok {
			continue
		}
		who, ok := strings.CutSuffix(rest, ".jsonl")
		if !ok || !usage.ValidComputer(who) {
			continue
		}
		if _, err := time.Parse(dayForm, day); err != nil {
			continue
		}
		out = append(out, who+"/"+day)
	}
	return out
}
