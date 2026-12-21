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

const quotaHistoryBytes = 4 << 20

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
