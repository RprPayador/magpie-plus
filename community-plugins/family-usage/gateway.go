//go:build windows

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type transaction struct {
	call
	Provider, ProviderAccount, Host, Served, ProviderKeyID, ForwardID, ViaComputer, Device, Via, Computer, Source string
	ClientIP                                                                                                      string `json:"client_ip"`
	Fwd                                                                                                           string `json:"client_fwd"`
	Millis                                                                                                        int64  `json:"ms"`
	Request                                                                                                       string `json:"rid"`
	Route                                                                                                         int64  `json:"route_id"`
	Handed                                                                                                        bool   `json:"handed_on"`
	Rejected                                                                                                      bool
	Status                                                                                                        int
	Error                                                                                                         string `json:"err"`
	CacheUnknown                                                                                                  bool   `json:"cache_unknown"`
}

func (row transaction) known() bool {
	return row.ID != "" || row.Request != "" || row.Route != 0
}

func (row transaction) eligible(login string) bool {
	_, as, found := strings.Cut(row.Host, " as ")
	return slices.Contains(agyProviders, row.Provider) && row.ProviderKeyID == "" && row.Status >= 200 && row.Status < 300 &&
		!row.Rejected && !row.Handed && row.Error == "" && row.Via == "" && row.ViaComputer == "" && row.ForwardID == "" &&
		row.Device == "" && row.Computer == "" && row.Fwd == "" && row.Source == "" && net.ParseIP(row.ClientIP).IsLoopback() &&
		normalize(row.ProviderAccount) == login && (!found || normalize(as) == login) && row.tokens.valid() && !row.CacheUnknown &&
		row.Millis >= 0 && row.Millis < 86400000
}

func gateway(ctx context.Context, config, login string, since, now time.Time, native map[string]call) []transaction {
	file, err := os.Open(filepath.Join(config, "usage.jsonl"))
	if err != nil {
		return nil
	}
	defer file.Close()
	reader := bufio.NewScanner(file)
	reader.Buffer(nil, 4<<20)
	var rows []transaction
	requests, responses, routes := map[string]int{}, map[string]int{}, map[int64]int{}
	rejected := map[int]bool{}
	for reader.Scan() {
		if ctx.Err() != nil {
			return nil
		}
		var row transaction
		if json.Unmarshal(reader.Bytes(), &row) != nil || row.At.Before(since) || row.At.After(now) {
			continue
		}
		if row.ID != "" && !row.Rejected && row.Source == "" {
			delete(native, row.ID)
		}
		if !slices.Contains(agyProviders, row.Provider) {
			continue
		}
		if row.Served != "" {
			row.Model = row.Served
		}
		row.Model = normalize(row.Model)
		row.End = row.At.Add(time.Duration(row.Millis) * time.Millisecond)
		valid := row.eligible(login) && !row.End.After(now) && row.Model != ""
		index := len(rows) + 1
		for _, match := range []int{requests[row.Request], responses[row.ID], routes[row.Route]} {
			if match == 0 || index == match {
				continue
			}
			other := rows[match-1]
			if index != len(rows)+1 || !valid || other.call != row.call || other.Provider != row.Provider {
				rejected[index], rejected[match] = true, true
			}
			index = match
		}
		if row.Request != "" {
			requests[row.Request] = index
		}
		if row.ID != "" {
			responses[row.ID] = index
		}
		if row.Route != 0 {
			routes[row.Route] = index
		}
		if index != len(rows)+1 || !valid {
			rejected[len(rows)+1] = true
		}
		rows = append(rows, row)
	}
	if reader.Err() != nil {
		return nil
	}
	var valid []transaction
	for index, row := range rows {
		if !rejected[index+1] {
			valid = append(valid, row)
		}
	}
	return valid
}

type signature struct {
	model               string
	input, output, read int64
}

func (row call) signature() signature {
	return signature{familyID(row.Model), row.Input + row.Write, row.Output, row.Read}
}

func mergeCalls(native map[string]call, routed []transaction) []call {
	var directCalls, merged []call
	for _, row := range native {
		directCalls = append(directCalls, row)
	}
	byTokens := map[signature][]int{}
	for index, row := range routed {
		if row.ID != "" {
			merged = append(merged, row.call)
			continue
		}
		key := row.signature()
		byTokens[key] = append(byTokens[key], index)
	}
	offset := len(routed)
	parent := make([]int, offset+len(directCalls))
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
	for index, row := range directCalls {
		key := row.signature()
		keys := []signature{key}
		if row.Read > 0 && row.Input >= row.Read {
			key.input -= row.Read
			keys = append(keys, key)
		}
		for _, candidate := range keys {
			for _, pos := range byTokens[candidate] {
				other := routed[pos]
				if other.End.Before(row.At.Add(-2*time.Second)) || other.End.After(row.End.Add(2*time.Second)) {
					continue
				}
				if !other.known() {
					directCalls[index].Overlap = true
					continue
				}
				parent[root(pos)] = root(offset + index)
			}
		}
	}
	type counts struct{ gateway, native int }
	groups := make([]counts, len(parent))
	for index, row := range routed {
		if row.ID == "" && row.known() {
			groups[root(index)].gateway++
		}
	}
	for index := range directCalls {
		groups[root(offset+index)].native++
	}
	for index, row := range routed {
		group := groups[root(index)]
		if row.ID == "" && row.known() && group.gateway > group.native {
			row.Overlap = group.native > 0
			merged = append(merged, row.call)
		}
	}
	for index, row := range directCalls {
		group := groups[root(offset+index)]
		if group.native >= group.gateway {
			row.Overlap = row.Overlap || group.gateway > 0
			merged = append(merged, row)
		}
	}
	slices.SortFunc(merged, func(left, right call) int {
		if order := left.At.Compare(right.At); order != 0 {
			return order
		}
		return strings.Compare(left.ID, right.ID)
	})
	return merged
}
