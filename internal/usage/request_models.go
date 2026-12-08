package usage

import (
	"cmp"
	"strings"
	"sync"
	"time"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/settings"
)

// RequestModelCatalog reads model identities from the same cached catalog
// as the gateway. It does not fetch a provider's list to read old requests.
type RequestModelCatalog struct {
	providers map[string]provider.Provider
	lists     map[string]func() map[string]catalog.Model
	same      map[string]string
	faces     sync.Map // [2]string{provider, model} to requestModelFace
}

var requestModelCache struct {
	sync.Mutex
	stamp  provider.Stamp
	at     time.Time
	models *RequestModelCatalog
}

func RequestModels() *RequestModelCatalog {
	stamp := provider.StampNow()
	requestModelCache.Lock()
	if requestModelCache.models != nil && requestModelCache.stamp == stamp && time.Since(requestModelCache.at) < time.Minute {
		models := requestModelCache.models
		requestModelCache.Unlock()
		return models
	}
	requestModelCache.Unlock()
	c := &RequestModelCatalog{providers: map[string]provider.Provider{}, lists: map[string]func() map[string]catalog.Model{}, same: settings.Shared().ModelSameAs}
	for _, p := range provider.All() {
		c.providers[p.ID] = p
		c.lists[p.ID] = sync.OnceValue(func() map[string]catalog.Model {
			by := map[string]catalog.Model{}
			list := provider.KeptListing(p)
			for _, entries := range [][]catalog.Model{list.Available, list.Exposed} {
				for _, m := range entries {
					by[m.ID] = m
				}
			}
			return by
		})
	}
	requestModelCache.Lock()
	requestModelCache.models, requestModelCache.stamp, requestModelCache.at = c, stamp, time.Now()
	requestModelCache.Unlock()
	return c
}

// Face is the grouping identity, model name and supplier icon of a recorded
// route. The exact provider and model stay the values used to select a leaf.
type requestModelFace struct{ key, name, icon string }

func (c *RequestModelCatalog) Face(pid, model string) (key, name, icon string) {
	route := [2]string{pid, model}
	if saved, ok := c.faces.Load(route); ok {
		face := saved.(requestModelFace)
		return face.key, face.name, face.icon
	}
	key, name, icon = c.face(pid, model)
	// pid and model may be lent strings backed by lentRows()'s reused buffer;
	// clone keys and values before caching so buffer reuse cannot corrupt
	// sync.Map's HashTrieMap or returned strings.
	owned := [2]string{strings.Clone(pid), strings.Clone(model)}
	face := requestModelFace{strings.Clone(key), strings.Clone(name), strings.Clone(icon)}
	c.faces.Store(owned, face)
	return face.key, face.name, face.icon
}

func (c *RequestModelCatalog) face(pid, model string) (key, name, icon string) {
	path := provider.CanonicalProviderPath(pid)
	p := c.providers[pid]
	id := model
	if p.ID == "" {
		p = c.providers[path.Relay]
		if p.IsRemoteMagpie() && path.Provider != "" && !strings.Contains(id, "/") {
			id = path.Provider + "/" + id
		}
	}
	if p.ID == "" {
		p = c.providers[path.Provider]
		if p.ID == "" {
			p.ID = path.Provider
		}
	}
	if p.ID == "" || p.ID == UnknownProvider {
		if head, tail, ok := strings.Cut(id, "/"); ok && c.providers[head].ID != "" {
			p, id = c.providers[head], tail
		}
	}
	if alias, ok := strings.CutPrefix(id, provider.AutoPrefix); ok {
		key = provider.AutoModelKey(alias)
	} else if alias, ok := strings.CutPrefix(id, provider.GroupPrefix+"auto-"); ok {
		key = provider.AutoModelKey(alias)
	} else if strings.HasPrefix(id, provider.GroupPrefix) {
		return "", id, "magpie"
	}
	if key != "" {
		return key, provider.ModelGroupName(key, "", id), "magpie"
	}
	var m catalog.Model
	if list := c.lists[p.ID]; list != nil {
		m = list()[id]
	}
	published := cmp.Or(m.Plain, m.Name, provider.PublishedQoderName(p, id))
	key = provider.ModelGroupKey(p, id, published, c.same[p.ID+"/"+id], m.UpstreamModelKey)
	return key, provider.ModelGroupName(key, published, id), p.RouteIcon(id, m.ByIcon)
}

// WithModelTreePick applies a parent identity or an exact route from the
// Requests picker. The regular model and provider facets remain independent.
func (f Filter) WithModelTreePick(key, routeProvider, routeModel string) Filter {
	if key != "" {
		f.ModelKey, f.modelCatalog = key, RequestModels()
	} else if routeProvider != "" && routeModel != "" {
		f.ModelProvider, f.RouteModel = routeProvider, routeModel
	}
	return f
}
