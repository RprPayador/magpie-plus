package gateway

import (
	"bytes"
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
		if t.Input+t.CacheRead <= 0 {
			continue
		}
		out = append(out, newLocalContextRoute(localRouteSpec{
			id:        syntheticRouteID(agyRouteIDBase, t.ConvID+":"+strconv.Itoa(t.StepIndex)),
			time:      t.Time,
			agent:     "antigravity",
			session:   t.ConvID,
			title:     t.Title,
			model:     t.Model,
			provider:  "antigravity",
			input:     t.Input,
			output:    t.Output,
			cacheRead: t.CacheRead,
			window:    contextWindowFor(t.Model, ""),
			turn:      t.Turn,
			breakdown: t.Breakdown,
		}))
	}
	return out, stamp
}

// OwnRoutingDays returns this computer's own non-via routing records (plus
// live local non-gateway context turns across all agents) per local YYYY-MM-DD
// day since `since`, encoded as compact JSONL bytes ready for WebDAV sync.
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

	localRoutes, _ := LocalContextRoutesForDays(days)
	for _, r := range localRoutes {
		if r.ResponseID != "" && viaResponseIDs[r.ResponseID] {
			continue
		}
		if r.Agent != "" && !r.Time.IsZero() {
			k := r.Time.UTC().Truncate(time.Second).Format(time.RFC3339) + "\x00" + r.Agent
			if viaTimeAgents[k] {
				continue
			}
		}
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
	if err := os.Rename(tmp, p); err != nil {
		return err
	}
	_ = os.Remove(p + ".gz")
	return nil
}

// DropSharedRouting removes a previously synced computer's routing day file.
func DropSharedRouting(who, day string) {
	if p, ok := sharedRoutingPath(who, day); ok {
		_ = os.Remove(p)
		_ = os.Remove(p + ".gz")
	}
}

// SharedRoutingKept lists currently cached "<who>/<day>" shared routing files.
func SharedRoutingKept() []string {
	entries, _ := os.ReadDir(HistoryDir())
	seen := map[string]bool{}
	var out []string
	for _, e := range entries {
		name := e.Name()
		day, rest, ok := strings.Cut(name, sharedRoutingPrefix)
		if !ok {
			continue
		}
		rest = strings.TrimSuffix(rest, ".gz")
		who, ok := strings.CutSuffix(rest, ".jsonl")
		if !ok || !usage.ValidComputer(who) {
			continue
		}
		if _, err := time.Parse(dayForm, day); err != nil {
			continue
		}
		k := who + "/" + day
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}
