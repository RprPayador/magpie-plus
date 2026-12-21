package usageapi

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/usage"
)

// The peer list reports only terminal calls served by that peer, with
// incoming relays separated from calls that originated there. This lets
// a caller combine the peer's independent spend with its own relay ledger.
type peerUsage struct {
	Computer string        `json:"computer"`
	Served   []servedGroup `json:"served"`
}

type servedGroup struct {
	Group
	Origin string `json:"origin,omitempty"`
}

func supplierGroup(g usage.SupplierUsage, face func(string) Named) Group {
	named := face(g.Provider)
	g.ID = g.Provider
	return Group{Group: g.Group, Name: named.Name, Icon: named.Icon}
}

func localCreditSuppliers(groups []usage.SupplierUsage, face func(string) Named) []Group {
	sums := map[string]Group{}
	for _, g := range groups {
		addGroup(sums, supplierGroup(g, face))
	}
	return creditGroups(sums)
}

func addGroup(sums map[string]Group, g Group) {
	if old, ok := sums[g.Provider]; ok {
		old.Totals.Plus(g.Totals)
		g = preferFace(old, g)
	}
	sums[g.Provider] = g
}

func preferFace(g, face Group) Group {
	if face.Name != "" && face.Name != face.Provider {
		g.Name = face.Name
	}
	if face.Icon != "" && face.Icon != "generic" {
		g.Icon = face.Icon
	}
	return g
}

func creditGroups(sums map[string]Group) []Group {
	out := []Group{}
	for _, g := range sums {
		if g.Credited > 0 || g.Credits > 0 {
			out = append(out, g)
		}
	}
	slices.SortFunc(out, func(a, b Group) int {
		return cmp.Or(cmp.Compare(b.Credits, a.Credits), cmp.Compare(b.Credited, a.Credited), strings.Compare(a.Provider, b.Provider))
	})
	return out
}

type relayUsage struct {
	origin, terminal, supplier string
}

func appendRemoteUsage(ctx context.Context, out *Usage, period usage.Period, zone string) {
	bodies := provider.RemoteUsageBodies(ctx, string(period), zone)
	if len(bodies) == 0 {
		return
	}
	id, _ := usage.Computer()
	face := providerFaces(provider.All())
	sums := map[string]Group{}
	sent := map[relayUsage]map[string]Group{}
	served := map[relayUsage]map[string]Group{}
	shown := map[string]map[string]Group{}
	names := map[string]map[string]Group{}
	active := map[string]map[string]bool{}
	replaced := map[string]bool{}

	add := func(relay string, g Group) {
		if shown[relay] == nil {
			shown[relay] = map[string]Group{}
		}
		addGroup(shown[relay], g)
		addGroup(sums, g)
	}
	note := func(dst map[relayUsage]map[string]Group, origin, relay, terminal string, g Group) {
		if origin == "" || origin == "unknown" {
			origin = id
		}
		key := relayUsage{origin, terminal, g.Provider}
		if dst[key] == nil {
			dst[key] = map[string]Group{}
		}
		current := dst[key][relay]
		current.Totals.Plus(g.Totals)
		g.Totals = current.Totals
		dst[key][relay] = preferFace(g, current)
	}
	for _, source := range out.SupplierUsage {
		g := supplierGroup(source, face)
		if source.Relay == "" {
			addGroup(sums, g)
		} else {
			note(sent, source.Origin, source.Relay, cmp.Or(source.TerminalRelay, source.Relay), g)
			replaced[source.Relay] = true
		}
	}

	seenPeers := map[string]bool{id: true}
	for _, name := range slices.Sorted(maps.Keys(bodies)) {
		var remote struct {
			Providers       []Group    `json:"providers"`
			CreditSuppliers []Group    `json:"creditSuppliers"`
			Peer            *peerUsage `json:"peerUsage"`
		}
		if json.Unmarshal(bodies[name], &remote) != nil {
			continue
		}
		names[name] = map[string]Group{}
		if remote.Providers != nil {
			active[name] = map[string]bool{}
			for _, g := range remote.Providers {
				if g.Provider != "" {
					active[name][g.Provider] = true
				}
			}
		}
		for _, list := range [][]Group{remote.Providers, remote.CreditSuppliers} {
			for _, g := range list {
				if g.Provider != "" {
					names[name][g.Provider] = preferFace(g, names[name][g.Provider])
				}
			}
		}
		if peer := remote.Peer; peer != nil && usage.ValidComputer(peer.Computer) {
			if seenPeers[peer.Computer] {
				continue
			}
			seenPeers[peer.Computer] = true
			for _, g := range peer.Served {
				if g.Provider == "" {
					continue
				}
				g.Group = preferFace(g.Group, names[name][g.Provider])
				if g.Origin == "" {
					add(name, g.Group)
				} else {
					note(served, g.Origin, name, name, g.Group)
				}
			}
			continue
		}
		// Older peers don't separate direct from relayed calls. Reconcile their
		// whole supplier reading against the local observations of this hop.
		local := map[string]Group{}
		for key, relays := range sent {
			if g, ok := relays[name]; ok {
				addGroup(local, g)
				delete(relays, name)
				if len(relays) == 0 {
					delete(sent, key)
				}
			}
		}
		remoteGroups := map[string]Group{}
		if remote.CreditSuppliers == nil {
			remote.CreditSuppliers = remote.Providers
		}
		for _, g := range remote.CreditSuppliers {
			if g.Provider != "" {
				addGroup(remoteGroups, g)
			}
		}
		for _, g := range remote.Providers {
			if g.Provider == "" {
				continue
			}
			if credit, ok := remoteGroups[g.Provider]; ok {
				g.Credits, g.Credited = credit.Credits, credit.Credited
			} else {
				g.Credits, g.Credited = 0, 0
			}
			remoteGroups[g.Provider] = g
		}
		for _, k := range slices.Sorted(maps.Keys(remoteGroups)) {
			g := remoteGroups[k]
			if moreUsage(local[k].Totals, g.Totals) {
				g = preferFace(local[k], g)
			}
			add(name, g)
			delete(local, k)
		}
		for _, g := range local {
			add(name, g)
		}
	}

	// Match the peer's reading only against calls whose recorded route
	// leads to that peer, for the same origin and supplier.
	for key, peers := range served {
		local := sent[key]
		if moreUsage(groupTotals(local), groupTotals(peers)) {
			peers = local
		}
		for _, peer := range slices.Sorted(maps.Keys(peers)) {
			add(peer, peers[peer])
		}
		delete(sent, key)
	}
	for _, relays := range sent {
		for _, name := range slices.Sorted(maps.Keys(relays)) {
			add(name, relays[name])
		}
	}

	seen := map[string]bool{}
	out.Providers = slices.DeleteFunc(out.Providers, func(g Group) bool {
		seen[g.Provider] = true
		return replaced[g.Provider] || len(shown[g.Provider]) > 0
	})
	for _, name := range slices.Sorted(maps.Keys(shown)) {
		for _, supplier := range slices.Sorted(maps.Keys(shown[name])) {
			if on := active[name]; on != nil && !on[supplier] {
				continue
			}
			g := shown[name][supplier]
			key := name + "/" + supplier
			if g.Calls == 0 || seen[key] {
				continue
			}
			g = preferFace(g, names[name][supplier])
			g.ID, g.Provider = key, key
			g.Name = face(name).Name + " › " + cmp.Or(g.Name, supplier)
			if g.Icon == "" || g.Icon == "generic" {
				g.Icon = face(supplier).Icon
			}
			out.Providers = append(out.Providers, g)
		}
	}
	out.CreditSuppliers = creditGroups(sums)
}

func groupTotals(gs map[string]Group) (out usage.Totals) {
	for _, id := range slices.Sorted(maps.Keys(gs)) {
		g := gs[id]
		out.Credits += g.Credits
		out.Credited += g.Credited
		out.Calls += g.Calls
	}
	return out
}

func moreUsage(a, b usage.Totals) bool {
	return a.Credits > b.Credits || a.Credits == b.Credits && (a.Credited > b.Credited || a.Credited == b.Credited && a.Calls > b.Calls)
}
