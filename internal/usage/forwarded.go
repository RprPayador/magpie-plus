package usage

import (
	"strings"
	"time"

	"github.com/yetone/magpie/internal/provider"
)

// RequestPath is the recorded route or the hops evidenced by an older row.
func (r Record) RequestPath() string {
	if r.RoutePath != "" {
		return r.RoutePath
	}
	if strings.Contains(r.Provider, ":") {
		return r.Provider
	}
	auto := func(ref string) bool {
		return strings.HasPrefix(ref, provider.AutoPrefix) || strings.HasPrefix(ref, provider.GroupPrefix+"auto-")
	}
	if r.Upstream != "" && r.Upstream != r.Provider {
		if ref, ok := strings.CutPrefix(r.Requested, r.Provider+"/"); ok && auto(ref) || auto(r.Model) {
			return r.Provider + ":auto:" + r.Upstream
		}
		return r.Provider + ":" + r.Upstream
	}
	if auto(r.Requested) && r.Provider != "" && r.Provider != "auto" {
		return "auto:" + r.Provider
	}
	return r.Provider
}

func (r Record) matchesProvider(id string) bool {
	if r.Provider == id {
		return true
	}
	raw := r.RequestPath()
	if raw == id {
		return true
	}
	path := provider.CanonicalProviderPath(raw)
	return path.Provider == id || path.Relay == id || id == "auto" && path.ViaAuto ||
		r.Upstream != "" && provider.CanonicalProviderPath(r.Upstream).Provider == id
}

func forwardedComputer(computer, owner string) string {
	if owner != "" {
		return owner
	}
	return computer
}

// canonicalForwardedResponseID strips protocol prefixes that magpie's
// translators add or rewrite across API boundaries (msg_, chatcmpl-, resp_),
// returning "" when no ID body remains.
func canonicalForwardedResponseID(id string) string {
	id = strings.TrimSpace(id)
	for {
		switch {
		case strings.HasPrefix(id, "msg_"):
			id = id[len("msg_"):]
		case strings.HasPrefix(id, "chatcmpl-"):
			id = id[len("chatcmpl-"):]
		case strings.HasPrefix(id, "resp_"):
			id = id[len("resp_"):]
		default:
			return id
		}
	}
}

// forwardedPairs joins only gateway rows of the same origin computer and
// request. An ambiguous ID, unrelated reported call or incomplete try is
// left independent. A serving gateway's ID survives protocol translation.
func forwardedPairs[K comparable](readLocal func(func(K, Row)), readShared func(func(string, string, string) bool, func(K, Row)), names map[string]string) map[K]K {
	type identity struct {
		computer, id string
		forward      bool
	}
	type candidate struct {
		key K
		row Row
	}
	type forwarded struct {
		candidate
		computer string
	}
	aliases, ambiguous := map[string]string{}, map[string]bool{}
	for computer, name := range names {
		if name = strings.ToLower(name); name != "" {
			if old := aliases[name]; old != "" && old != computer {
				ambiguous[name] = true
			}
			aliases[name] = computer
		}
	}
	eligible := func(r Row) bool {
		return r.Source == "" && !r.IsProbe() && !r.IsRejected() && !r.HandedOn && !clearedNow().hides(&r.Record)
	}
	ids := map[identity][]candidate{}
	var local []forwarded
	readLocal(func(k K, r Row) {
		if r.Via == "" || !eligible(r) {
			return
		}
		computer := r.ViaComputer
		if computer == "" {
			name := strings.ToLower(r.Via)
			if ambiguous[name] {
				return
			}
			computer = aliases[name]
			if computer == "" {
				computer = r.Via
			}
		}
		if r.ForwardID != "" {
			ids[identity{computer, r.ForwardID, true}] = nil
		}
		if rid := canonicalForwardedResponseID(r.ResponseID); rid != "" {
			ids[identity{computer, rid, false}] = nil
		}
		local = append(local, forwarded{candidate{k, r}, computer})
	})
	if len(ids) == 0 {
		return nil
	}
	wants := func(computer, response, forward string) bool {
		if forward != "" {
			if _, exact := ids[identity{computer, forward, true}]; exact {
				return true
			}
		}
		if rid := canonicalForwardedResponseID(response); rid != "" {
			if _, legacy := ids[identity{computer, rid, false}]; legacy {
				return true
			}
		}
		return false
	}
	readShared(wants, func(k K, r Row) {
		computer := forwardedComputer(r.Computer, r.shardOwner)
		rid := canonicalForwardedResponseID(r.ResponseID)
		exact, legacy := identity{computer, r.ForwardID, true}, identity{computer, rid, false}
		_, wantExact := ids[exact]
		_, wantLegacy := ids[legacy]
		if r.ForwardID == "" {
			wantExact = false
		}
		if rid == "" {
			wantLegacy = false
		}
		if r.Computer == "" || !wantExact && !wantLegacy || !eligible(r) {
			return
		}
		if wantExact {
			ids[exact] = append(ids[exact], candidate{k, r})
		}
		if wantLegacy {
			ids[legacy] = append(ids[legacy], candidate{k, r})
		}
	})
	out := map[K]K{}
	seen := map[K]K{}
	repeated := map[K]bool{}
	for _, l := range local {
		k, r, computer := l.key, l.row, l.computer
		var candidates []candidate
		if r.ForwardID != "" {
			candidates = ids[identity{computer, r.ForwardID, true}]
		}
		exact := len(candidates) != 0
		if !exact {
			if rid := canonicalForwardedResponseID(r.ResponseID); rid != "" {
				candidates = ids[identity{computer, rid, false}]
			}
		}
		var match K
		n := 0
		for _, c := range candidates {
			if c.row.Time.Sub(r.Time).Abs() > 10*time.Minute ||
				!exact && (r.ForwardID != "" && c.row.ForwardID != "" ||
					r.Status != c.row.Status || r.Agent != "" && c.row.Agent != "" && ReportedAs(r.Agent) != ReportedAs(c.row.Agent)) {
				continue
			}
			match, n = c.key, n+1
		}
		if n == 1 && !repeated[match] {
			if old, ok := seen[match]; ok {
				delete(out, old)
				repeated[match] = true
				continue
			}
			seen[match] = k
			out[k] = match
		}
	}
	return out
}

func mayPairForwarded(gateways, others []*rowChunk) bool {
	if len(others) == 0 {
		return false
	}
	for _, c := range gateways {
		if c.forwarded || c.raw != nil && c.raw.forwarded {
			return true
		}
	}
	return false
}

type forwardedRow struct {
	row Row
	sig uint64
}

func pairForwardedChunks(gateways, others []*rowChunk, since, until time.Time, skip *refSet) map[rowRef]*forwardedRow {
	if !mayPairForwarded(gateways, others) {
		return nil
	}
	rows := lentRows()
	defer rows.release()
	scan := func(set []*rowChunk, want func(string, string, string) bool, fn func(rowRef, Row)) {
		for _, c := range set {
			if want == nil && !c.forwarded {
				continue
			}
			open := rows.of(c)
			for i := range open.Rows {
				p := &open.Rows[i]
				forward, response := open.text(p, rowForwardID), open.text(p, rowResponseID)
				if forward == 0 && response == 0 || p.Time().Before(since) || after(until, p.Time()) ||
					want != nil && !want(forwardedComputer(c.Computer, c.shardOwner), open.Strings[response], open.Strings[forward]) {
					continue
				}
				r := open.row(i)
				r.cloneStrings()
				fn(rowRef{c, i}, r)
			}
		}
	}
	local := func(fn func(rowRef, Row)) { scan(gateways, nil, fn) }
	shared := func(want func(string, string, string) bool, fn func(rowRef, Row)) { scan(others, want, fn) }
	pairs := forwardedPairs(local, shared, sharedNames())
	out := make(map[rowRef]*forwardedRow, len(pairs))
	for gateway, shared := range pairs {
		alt := rows.row(shared)
		alt.cloneStrings()
		serial := shared.Chunk.serial
		if serial == 0 {
			serial = unnamedSerial(shared.Chunk)
		}
		out[gateway] = &forwardedRow{row: alt, sig: mix(serial, uint64(shared.Index))}
		skip.add(shared)
	}
	return out
}
