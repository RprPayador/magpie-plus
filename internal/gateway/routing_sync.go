package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/edit"
	"github.com/yetone/magpie/internal/usage"
)

const sharedRoutingPrefix = ".shared-"

// RoutingSharedDays matches the retention of the routing history that reads the shards.
const RoutingSharedDays = historyDays

// extraLocalRoutesForDays can supply completed context turns without gateway traces.
var extraLocalRoutesForDays = func(days []string) []Route {
	routes, _ := LocalContextRoutesForDays(days)
	return routes
}

// RoutingViaKey matches legacy traces whose ledger rows predate route IDs.
func RoutingViaKey(at time.Time, agent string) string {
	return at.UTC().Truncate(time.Second).Format(time.RFC3339) + "\x00" + agent
}

// OwnRoutingDays returns completed local traces, by local day, as JSONL.
func OwnRoutingDays(since time.Time, viaIDs, viaLegacy map[string]bool) map[string][]byte {
	from := since.Local().Format(dayForm)
	byDay := map[string]map[int64]Route{}
	responses := map[string]bool{}
	add := func(r Route) {
		day := r.Time.Local().Format(dayForm)
		if day < from || !r.Done || r.ID == 0 || r.Via != "" ||
			viaIDs[strconv.FormatInt(r.ID, 10)] ||
			r.ResponseID != "" && viaIDs["response:"+r.ResponseID] ||
			r.ResponseID == "" && r.Agent != "" && viaLegacy[RoutingViaKey(r.Time, r.Agent)] {
			return
		}
		r.Archive, r.Held, r.Client, r.ClientFwd = "", "", "", ""
		if byDay[day] == nil {
			byDay[day] = map[int64]Route{}
		}
		byDay[day][r.ID] = r
		if r.ResponseID != "" {
			responses[r.ResponseID] = true
		}
	}
	for _, f := range historyFiles(HistoryDir()) {
		if f.day < from || strings.Contains(filepath.Base(f.path), sharedRoutingPrefix) {
			continue
		}
		readDay(f.path, func(line []byte) bool {
			var r Route
			if json.Unmarshal(line, &r) == nil {
				add(r)
			}
			return true
		})
	}
	if extraLocalRoutesForDays != nil {
		var days []string
		for day, today := since.In(time.Local), usage.Clock().In(time.Local).Format(dayForm); day.Format(dayForm) <= today; day = day.AddDate(0, 0, 1) {
			days = append(days, day.Format(dayForm))
		}
		for _, r := range extraLocalRoutesForDays(days) {
			if r.ResponseID == "" || !responses[r.ResponseID] {
				add(r)
			}
		}
	}
	out := make(map[string][]byte, len(byDay))
	for day, routes := range byDay {
		list := make([]Route, 0, len(routes))
		for _, r := range routes {
			list = append(list, r)
		}
		slices.SortFunc(list, func(a, b Route) int {
			if c := a.Time.Compare(b.Time); c != 0 {
				return c
			}
			if a.ID < b.ID {
				return -1
			}
			if a.ID > b.ID {
				return 1
			}
			return 0
		})
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		for _, r := range list[max(0, len(list)-historyMax):] {
			if err := enc.Encode(r); err != nil {
				continue
			}
		}
		if buf.Len() > 0 {
			out[day] = buf.Bytes()
		}
	}
	return out
}

func sharedRoutingPath(who, day string) string {
	if _, err := time.Parse(dayForm, day); err != nil || !usage.ValidComputer(who) {
		return ""
	}
	return filepath.Join(HistoryDir(), day+sharedRoutingPrefix+who+".jsonl")
}

// WriteSharedRouting atomically replaces a peer's cached routing day.
func WriteSharedRouting(who, day string, data []byte) error {
	p := sharedRoutingPath(who, day)
	if p == "" {
		return os.ErrInvalid
	}
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var r Route
		if json.Unmarshal(line, &r) != nil || !r.Done || r.ID == 0 {
			return fmt.Errorf("invalid routing record in %s/%s", who, day)
		}
	}
	history.mu.Lock()
	defer history.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	if err := edit.WriteAtomic(p, data); err != nil {
		return err
	}
	os.Remove(p + ".gz")
	return nil
}

// DropSharedRouting removes both representations of a peer's routing day.
func DropSharedRouting(who, day string) {
	if p := sharedRoutingPath(who, day); p != "" {
		history.mu.Lock()
		defer history.mu.Unlock()
		os.Remove(p)
		os.Remove(p + ".gz")
	}
}

// SharedRoutingKept reports cached peer routing days as "<computer>/<day>".
func SharedRoutingKept() []string {
	es, _ := os.ReadDir(HistoryDir())
	seen := map[string]bool{}
	var out []string
	for _, e := range es {
		filename := strings.TrimSuffix(e.Name(), ".gz")
		day, tail, ok := strings.Cut(filename, sharedRoutingPrefix)
		who, jsonl := strings.CutSuffix(tail, ".jsonl")
		key := who + "/" + day
		if !e.IsDir() && ok && jsonl && !seen[key] && sharedRoutingPath(who, day) != "" {
			seen[key] = true
			out = append(out, key)
		}
	}
	return out
}
