package usage

import (
	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
)

// SupplierUsage separates the supplier that served a call, the relay it
// was sent to, and the originating Magpie for forwarded calls served here.
type SupplierUsage struct {
	Group
	Relay, Origin string
}

func (c *summaryCounts) addSupplier(suppliers creditSupplierIndex, r Record, pr *catalog.Price) {
	path := provider.CanonicalProviderPath(r.RequestPath())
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
	origin := ""
	if r.Via != "" {
		origin = r.ViaComputer
		if origin == "" {
			origin = "unknown"
		}
	}
	key := relay + "\x00" + origin
	g := c.suppliers.at(key+"\x00"+id, func() Group { return Group{ID: key + "\x00" + id, Provider: id, Host: key} })
	c.count(&g.Totals, r, pr)
}
