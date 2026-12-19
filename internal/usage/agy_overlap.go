package usage

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/sessions"
)

type agyCandidateKey struct {
	model  string
	tokens [3]int64
}

func agyIdentified(row Record) bool {
	return row.ResponseID != "" || row.RequestID != "" || row.RouteID != 0
}

func agyCandidateModel(id string) string {
	base, _ := sessions.GeminiDeployment(strings.ToLower(strings.TrimSpace(id)))
	return provider.EffortFamily(base)
}

func agyCandidateTokens(input, output, read, write int) [6]int32 {
	return [6]int32{tokensOf(int64(input)), tokensOf(int64(output)), tokensOf(int64(read)), tokensOf(int64(write))}
}

func visitAgyCandidates(routed []Record, native []sessions.Call, visit func(Record, bool)) {
	if len(routed) == 0 || len(native) == 0 {
		for _, row := range routed {
			if agyIdentified(row) {
				visit(row, false)
			}
		}
		for _, call := range native {
			visit(logRecord(call), false)
		}
		return
	}
	type ending struct {
		at    time.Time
		index int
	}
	ends := map[agyCandidateKey][]ending{}
	for index, row := range routed {
		model := agyCandidateModel(cmp.Or(strings.TrimSpace(row.Served), row.Model))
		key := agyCandidateKey{model, matchTokens(agyCandidateTokens(row.Input, row.Output, row.CacheRead, row.CacheWrite))}
		end := row.Time.Add(time.Duration(row.Millis) * time.Millisecond)
		ends[key] = append(ends[key], ending{end, index})
	}
	for _, group := range ends {
		slices.SortFunc(group, func(left, right ending) int { return left.at.Compare(right.at) })
	}
	parent := make([]int, len(routed)+len(native))
	for index := range parent {
		parent[index] = index
	}
	root := func(index int) int {
		for index != parent[index] {
			parent[index] = parent[parent[index]]
			index = parent[index]
		}
		return index
	}
	unidentified := make([]bool, len(native))
	for index, call := range native {
		model := agyCandidateModel(call.Model)
		ways, count := localMatchTokens(agyCandidateTokens(call.Input, call.Output, call.CacheRead, call.CacheWrite))
		from := call.Time.Add(-2 * time.Second)
		until := call.Time.Add(time.Duration(call.Millis)*time.Millisecond + 2*time.Second)
		for _, tokens := range ways[:count] {
			group := ends[agyCandidateKey{model, tokens}]
			pos, _ := slices.BinarySearchFunc(group, from, func(end ending, at time.Time) int { return end.at.Compare(at) })
			for _, end := range group[pos:] {
				if end.at.After(until) {
					break
				}
				if !agyIdentified(routed[end.index]) {
					unidentified[index] = true
					continue
				}
				parent[root(end.index)] = len(routed) + index
			}
		}
	}
	type counts struct{ gateway, native int }
	groups := make([]counts, len(parent))
	for index := range routed {
		if agyIdentified(routed[index]) {
			groups[root(index)].gateway++
		}
	}
	for index := range native {
		groups[root(len(routed)+index)].native++
	}
	for index, row := range routed {
		group := groups[root(index)]
		if group.gateway > group.native {
			visit(row, group.native > 0)
		}
	}
	for index, call := range native {
		group := groups[root(len(routed)+index)]
		if group.native >= group.gateway {
			visit(logRecord(call), group.gateway > 0 || unidentified[index])
		}
	}
}
