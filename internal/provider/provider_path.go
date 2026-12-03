package provider

import "strings"

// ProviderPath describes the provider hops of a route. Relay is the first hop
// when there is another hop, and Provider is the last known supplier. An auto
// model reference without a supplier leaves Provider empty.
type ProviderPath struct {
	Relay    string
	ViaAuto  bool
	Provider string
}

// CanonicalProviderPath reads the colon-separated provider paths recorded by
// Magpie and their slash-separated equivalents. In a slash path ending in
// auto/<model>, the tail names a model rather than a supplier.
func CanonicalProviderPath(raw string) ProviderPath {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if head, tail, ok := strings.Cut(raw, "/auto/"); ok && tail != "" {
		return ProviderPath{Relay: head, ViaAuto: true}
	}
	if strings.HasPrefix(raw, AutoPrefix) {
		return ProviderPath{ViaAuto: true}
	}
	var out ProviderPath
	for _, hop := range strings.FieldsFunc(raw, func(r rune) bool { return r == ':' || r == '/' }) {
		if hop == "auto" {
			out.ViaAuto = true
			continue
		}
		if out.Relay == "" && out.Provider != "" {
			out.Relay = out.Provider
		}
		out.Provider = hop
	}
	return out
}
