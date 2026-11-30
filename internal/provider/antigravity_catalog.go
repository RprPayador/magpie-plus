package provider

import (
	"cmp"
	"strings"

	"github.com/yetone/magpie/internal/catalog"
)

// UsesAntigravityCatalog reports which agents get the domestic model list.
func UsesAntigravityCatalog(agent string) bool {
	return agent == "antigravity" || agent == "agy"
}

// AntigravityCatalog keeps one route per recognized domestic model from
// entries the caller can already see. A remote automatic route takes
// precedence over a local automatic route, then a provider's own model.
// Ties follow the catalog's provider order. Each row carries its maker's icon.
func AntigravityCatalog(entries []Entry) []Entry {
	same := heldSettings().ModelSameAs
	type route struct{ index, priority int }
	seen := make(map[string]route)
	var out []Entry
	for _, e := range entries {
		key, priority := antigravityIdentity(e, same)
		icon := DomesticModelIcon(key)
		if icon == "" {
			continue
		}
		e.Icons = []string{icon}
		if found, ok := seen[key]; ok {
			if priority > found.priority {
				out[found.index] = e
				seen[key] = route{found.index, priority}
			}
			continue
		}
		seen[key] = route{len(out), priority}
		out = append(out, e)
	}
	return out
}

// AntigravityPick follows an existing selection to the preferred route for
// the same model. An explicitly hidden or unavailable model has no match.
func AntigravityPick(ref string, available, shown []Entry) (Entry, bool) {
	for _, e := range shown {
		if e.ID == ref {
			return e, true
		}
	}
	same := heldSettings().ModelSameAs
	for _, e := range available {
		if e.ID != ref {
			continue
		}
		key, _ := antigravityIdentity(e, same)
		for _, pick := range shown {
			if other, _ := antigravityIdentity(pick, same); key != "" && other == key {
				return pick, true
			}
		}
		break
	}
	return Entry{}, false
}

func antigravityIdentity(e Entry, same map[string]string) (key string, priority int) {
	// Only found groups have a model identity. A user-named group may
	// deliberately route different models and doesn't represent one model.
	if e.Group != "" {
		if model, ok := strings.CutPrefix(e.ID, AutoPrefix); ok {
			return catalog.SameModel(model), 1
		}
		if model, ok := strings.CutPrefix(e.ID, GroupPrefix+"auto-"); ok {
			return catalog.SameModel(model), 1
		}
		return "", 0
	}

	pid, model := e.Provider.ID, e.Model
	alias := same[pid+"/"+model]
	if e.Provider.IsRemoteMagpie() {
		// A remote model may have several relay prefixes. The final
		// provider/model pair still names the upstream route and model.
		if i := strings.LastIndex(model, "/"); i >= 0 {
			providerPath := model[:i]
			source := providerPath[strings.LastIndex(providerPath, "/")+1:]
			base := model[i+1:]
			switch source {
			case "auto":
				return catalog.SameModel(base), 2
			case "group":
				if base, ok := strings.CutPrefix(base, "auto-"); ok {
					return catalog.SameModel(base), 2
				}
				return "", 0
			}
			pid, model = source, base
		}
	}

	if alias != "" {
		return catalog.SameModel(alias), 0
	}
	key = mergeKey(pid, model, nil)
	// Qoder lists opaque routing keys such as gfmodel. Its catalog's
	// published model name identifies these for the picker. In particular
	// DeepSeek-Flash carries no version and stays apart from V4.1 Flash.
	if (pid == "qoder" || pid == "qoder-cn") &&
		(strings.HasSuffix(key, "model") || strings.HasSuffix(key, "model-latest")) {
		name, _, _ := strings.Cut(cmp.Or(e.Plain, e.Default, e.Name), " · ")
		key = catalog.SameModel(name)
	}
	return key, 0
}

// DomesticModelIcon names the maker of a recognized domestic model.
func DomesticModelIcon(model string) string {
	model = catalog.SameModel(model)
	for _, family := range domesticModelFamilies {
		if rest, ok := strings.CutPrefix(model, family.prefix); ok &&
			(rest == "" || rest[0] == '-' || rest[0] == ':' || rest[0] >= '0' && rest[0] <= '9') {
			return family.icon
		}
	}
	return ""
}

var domesticModelFamilies = []struct{ prefix, icon string }{
	{"deepseek", "deepseek-color"},
	{"glm", "zai"},
	{"qwen", "qwen-color"}, {"qwq", "qwen-color"},
	{"kimi", "kimi"}, {"moonshot", "kimi"},
	{"minimax", "minimax-color"},
	{"hunyuan", "hunyuan-color"}, {"hy", "hunyuan-color"},
	{"doubao", "doubao-color"}, {"seed", "doubao-color"},
	{"step", "stepfun"},
	{"mimo", "mimocode"}, {"xiaomi", "mimocode"},
	{"yi", "yi"},
	{"baichuan", "baichuan-color"},
	{"spark", "spark-color"},
	{"ernie", "wenxin-color"}, {"wenxin", "wenxin-color"},
	{"qoder", "qoder"},
}
