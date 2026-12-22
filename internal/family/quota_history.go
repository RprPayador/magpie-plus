package family

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"

	"github.com/yetone/magpie/internal/steady"
)

const (
	quotaHistoryBytes         = 4 << 20
	officialQuotaHistoryBytes = 256 << 10
	officialQuotaMaxLines     = 504
)

type officialQuotaSample struct {
	Pool         string   `json:"pool"`
	Reset        int64    `json:"reset"`
	Read         int64    `json:"read"`
	Used         float64  `json:"used"`
	SessionUsed  *float64 `json:"sessionUsed,omitempty"`
	SessionReset int64    `json:"sessionReset,omitempty"`
	Source       string   `json:"source,omitempty"`
}

func officialQuotaPath(dir, group, pool string) string {
	return filepath.Join(dir, "quota-official-"+digest(group+"\x00"+pool)+".jsonl")
}

func readOfficialQuotaHistory(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, officialQuotaHistoryBytes+1))
	if len(data) > officialQuotaHistoryBytes {
		return nil, errUnavailable
	}
	return data, err
}

// recordOfficialQuota appends one bounded official live quota observation per
// (family, pool) to quota-official-<hash>.jsonl, preserving hourly observations
// even when used% is unchanged while deduplicating within the same minute and
// rotating automatically when the weekly cycle resets.
func recordOfficialQuota(dir string, snap QuotaSnapshot) error {
	if dir == "" || snap.Used == nil || snap.Read <= 0 {
		return nil
	}
	if snap.Source != vpsQuotaSource && snap.Source != "agy-live" {
		return nil
	}
	path := officialQuotaPath(dir, snap.Family, snap.Pool)
	history, err := readOfficialQuotaHistory(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		history = nil
	}
	if len(history) > 0 {
		line, rest, _ := bytes.Cut(history, []byte{'\n'})
		var latest officialQuotaSample
		if decode(line, &latest) != nil {
			history = nil
		} else if latest.Reset > 0 && snap.Reset > 0 && latest.Reset != snap.Reset {
			history = nil
		} else if snap.Reset > 0 && latest.Read < snap.Reset-weekMS {
			history = nil
		} else if snap.Read < latest.Read {
			return nil
		} else if snap.Read/60000 == latest.Read/60000 {
			history = rest
		}
	}
	entry := officialQuotaSample{
		Pool:         snap.Pool,
		Reset:        snap.Reset,
		Read:         snap.Read,
		Used:         *snap.Used,
		SessionUsed:  cloneFloat(snap.SessionUsed),
		SessionReset: snap.SessionReset,
		Source:       snap.Source,
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(history) > 0 {
		history = trimOfficialHistoryLines(history, officialQuotaMaxLines-1)
		if keep := officialQuotaHistoryBytes - len(data); keep < len(history) {
			if keep <= 0 {
				history = nil
			} else if cut := bytes.LastIndexByte(history[:keep], '\n'); cut >= 0 {
				history = history[:cut+1]
			} else {
				history = nil
			}
		}
	}
	return steady.WriteFile(path, append(data, history...), 0600)
}

func trimOfficialHistoryLines(history []byte, maxLines int) []byte {
	if maxLines <= 0 {
		return nil
	}
	lines := 0
	for i, b := range history {
		if b == '\n' {
			lines++
			if lines == maxLines {
				return history[:i+1]
			}
		}
	}
	return history
}

func removeOfficialQuotaFiles(dir, group string) {
	if dir == "" || group == "" {
		return
	}
	for _, pool := range []string{"Gemini", "Claude & GPT", "Claude", "GPT"} {
		_ = os.Remove(officialQuotaPath(dir, group, pool))
	}
}

func mergeOfficialQuotaObservations(dir, group string, pool *Pool, memberObs []QuotaObservation) []QuotaObservation {
	if dir == "" || group == "" || pool == nil {
		return memberObs
	}
	raw, err := readOfficialQuotaHistory(officialQuotaPath(dir, group, pool.Name))
	if err != nil || len(raw) == 0 {
		return memberObs
	}
	cycleStart := pool.Start
	if cycleStart == 0 && pool.Reset > 0 {
		cycleStart = pool.Reset - weekMS
	}
	var official []QuotaObservation
	for line := range bytes.Lines(raw) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var entry officialQuotaSample
		if json.Unmarshal(trimmed, &entry) != nil || entry.Pool != pool.Name || entry.Read <= 0 {
			continue
		}
		if !(entry.Used >= 0 && entry.Used <= 100) {
			continue
		}
		if pool.Reset > 0 {
			if entry.Reset > 0 && entry.Reset != pool.Reset {
				continue
			}
			if entry.Read < cycleStart || entry.Read >= pool.Reset {
				continue
			}
		} else if entry.Reset != 0 {
			continue
		}
		official = append(official, QuotaObservation{
			At:   entry.Read,
			Used: entry.Used,
		})
	}
	if len(official) == 0 {
		return memberObs
	}
	byAt := make(map[int64]QuotaObservation, len(memberObs)+len(official))
	for _, obs := range memberObs {
		byAt[obs.At] = obs
	}
	for _, obs := range official {
		if _, exists := byAt[obs.At]; !exists {
			byAt[obs.At] = obs
		}
	}
	times := slices.Sorted(maps.Keys(byAt))
	merged := make([]QuotaObservation, 0, len(times))
	for _, at := range times {
		merged = append(merged, byAt[at])
	}
	if len(merged) <= 504 {
		return merged
	}
	step := (len(merged) + 501) / 502
	out := []QuotaObservation{merged[0]}
	for index := step; index < len(merged)-1; index += step {
		out = append(out, merged[index])
	}
	return append(out, merged[len(merged)-1])
}

func readQuotaHistory(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, quotaHistoryBytes+1))
	if len(data) > quotaHistoryBytes {
		return nil, errUnavailable
	}
	return data, err
}

type QuotaObservation struct {
	At   int64    `json:"at"`
	Used float64  `json:"used"`
	USD  *float64 `json:"usd"`
}

func quotaObservations(input QuotaInput) []QuotaObservation {
	points := slices.Clone(input.Points)
	slices.SortStableFunc(points, func(left, right QuotaPoint) int {
		return cmp.Compare(left.Window.Read, right.Window.Read)
	})
	var observations []QuotaObservation
	amounts := make(map[string]float64)
	var total float64
	for index := 0; index < len(points); {
		window := points[index].Window
		conflict := window.Used == nil
		for index < len(points) && points[index].Window.Read == window.Read {
			point := points[index]
			current := point.Window
			index++
			if current.Conflict || current.Used == nil || window.Used == nil || *current.Used != *window.Used {
				conflict = true
			}
			if !current.Retained && !current.Overlap && current.AtRead >= amounts[point.Name] {
				total += current.AtRead - amounts[point.Name]
				amounts[point.Name] = current.AtRead
			}
		}
		if conflict {
			continue
		}
		observation := QuotaObservation{At: window.Read, Used: *window.Used}
		if len(amounts) > 0 {
			observation.USD = new(math.Max(0, total))
		}
		observations = append(observations, observation)
	}
	if len(observations) <= 504 {
		return observations
	}
	step := (len(observations) + 501) / 502
	out := []QuotaObservation{observations[0]}
	for index := step; index < len(observations)-1; index += step {
		out = append(out, observations[index])
	}
	return append(out, observations[len(observations)-1])
}

func updatedCapacities(previous map[string]map[string]float64, group, pool string, value float64) map[string]map[string]float64 {
	next := make(map[string]map[string]float64, len(previous)+1)
	maps.Copy(next, previous)
	values := make(map[string]float64, len(previous[group])+1)
	maps.Copy(values, previous[group])
	if value == 0 {
		delete(values, pool)
	} else {
		values[pool] = value
	}
	if len(values) == 0 {
		delete(next, group)
	} else {
		next[group] = values
	}
	return next
}

func (srv *Server) quotaPath(group, member, pool string) string {
	return filepath.Join(srv.dir, "quota-"+digest(group+"\x00"+member+"\x00"+pool)+".jsonl")
}

func (srv *Server) recordQuota(group, member string, entry sample) error {
	path := srv.quotaPath(group, member, entry.Pool)
	history, err := readQuotaHistory(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(history) > 0 {
		line, rest, _ := bytes.Cut(history, []byte{'\n'})
		var latest sample
		if decode(line, &latest) != nil || latest.Reset != entry.Reset || !slices.Equal(latest.Codes, entry.Codes) {
			history = nil
		} else if entry.At < latest.At {
			return nil
		} else if entry.At == latest.At {
			if math.Abs(entry.USD()-latest.USD()) <= 1e-7 && entry.TotalTokens() == latest.TotalTokens() {
				return nil
			}
			history = rest
		} else if entry.At/60000 == latest.At/60000 {
			history = rest
		}
	}
	entry.Previous = nil
	entry.Buckets = nil
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if keep := quotaHistoryBytes - len(data); keep < len(history) {
		if keep < 0 {
			return errUnavailable
		}
		history = history[:bytes.LastIndexByte(history[:keep], '\n')+1]
	}
	return steady.WriteFile(path, append(data, history...), 0600)
}

func (srv *Server) quotaInput(group string, pool *Pool, capacity float64, interval int) QuotaInput {
	input := QuotaInput{Group: group, Pool: pool.Name, Reset: pool.Reset, CapacityX: capacity,
		Members: pool.Members, IntervalSeconds: interval, Limited: pool.Used == nil || interval == 0}
	if pool.Start == 0 {
		return input
	}
	for _, member := range pool.Members {
		if member.Coverage == "exempt" || member.At == 0 {
			input.Limited = true
			continue
		}
		if member.Coverage == "stale" || member.Coverage == "waiting" {
			input.Limited = true
		}
		history, err := readQuotaHistory(srv.quotaPath(group, member.Name, pool.Name))
		if err != nil {
			input.Limited = true
			continue
		}
		first := len(input.Points)
		for line := range bytes.Lines(history) {
			var entry sample
			if json.Unmarshal(line, &entry) != nil || entry.Used == nil || entry.Pool != pool.Name ||
				entry.Reset != pool.Reset || !slices.Equal(entry.Codes, member.Codes) ||
				entry.Read < pool.Start || entry.Read >= pool.Reset || entry.Read > entry.At {
				input.Limited = true
				break
			}
			if entry.At > member.At {
				continue
			}
			if entry.At-entry.Read > int64(2*input.IntervalSeconds)*1000 {
				entry.Incomplete = true
			}
			input.Points = append(input.Points, QuotaPoint{Name: member.Name, At: entry.At, Window: entry.Window})
		}
		if len(input.Points) == first || input.Points[first].At != member.At {
			input.Limited = true
		}
		slices.Reverse(input.Points[first:])
	}
	slices.SortStableFunc(input.Points, func(left, right QuotaPoint) int {
		return cmp.Compare(left.At, right.At)
	})
	return input
}
