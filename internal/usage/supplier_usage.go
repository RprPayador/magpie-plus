package usage

import (
	"strings"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
)

// SupplierUsage separates the supplier, the first relay (Relay), the last
// known relay (TerminalRelay), and the originating Magpie of forwarded calls.
type SupplierUsage struct {
	Group
	Relay, TerminalRelay, Origin string
}

func (c *summaryCounts) addSupplier(suppliers creditSupplierIndex, r Record, pr *catalog.Price) {
	raw := r.RequestPath()
	path := provider.CanonicalProviderPath(raw)
	relay := path.Relay
	if !suppliers[relay] {
		relay = path.Provider
		if !suppliers[relay] {
			relay = ""
		}
	}
	id := suppliers.supplier(r)
	if id == "" {
		return
	}
	terminal := relay
	if relay != "" && path.Relay != "" {
		// A chain can name a configured peer between the first hop and
		// the supplier. That peer, if reached, owns the terminal reading.
		if i := strings.LastIndexAny(raw, ":/"); i >= 0 {
			if hop := provider.CanonicalProviderPath(raw[:i]).Provider; suppliers[hop] {
				terminal = hop
			}
		}
	}
	origin := ""
	if r.Via != "" {
		origin = r.ViaComputer
		if origin == "" {
			origin = "unknown"
		}
	}
	key := relay + "\x00" + terminal + "\x00" + origin
	g := c.suppliers.at(key+"\x00"+id, func() Group { return Group{ID: key + "\x00" + id, Provider: id, Host: key} })
	c.count(&g.Totals, r, pr)
}
