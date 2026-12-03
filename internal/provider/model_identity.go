package provider

import (
	"cmp"
	"maps"
	"strings"
	"unicode"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/lazyre"
)

// ModelGroupKey is the identity the Gateway page uses to fold equivalent
// routes. same is a user's explicit Same as, and name is the provider's
// published name before display-name overrides.
func ModelGroupKey(p Provider, id, name, same, upstream string) string {
	if same != "" {
		return mergeName(same)
	}
	if p.IsRemoteMagpie() {
		if key := upstreamModelKey(upstream); key != "" {
			return mergeName(key)
		}
		source, model := upstreamModel(id)
		if source == "group" {
			if alias, ok := strings.CutPrefix(model, "auto-"); ok {
				return AutoModelKey(alias)
			}
			return "" // a custom routing group can send to different models
		}
		if source == "auto" {
			return AutoModelKey(model)
		}
	}
	if alias := publishedModelID(p, id, name); alias != "" {
		return mergeName(alias)
	}
	source, model := cmp.Or(p.PluginProvider(), p.ID), id
	if p.IsRemoteMagpie() {
		source, model = upstreamModel(id)
	}
	if (source == "workbuddy" || source == "workbuddy-ai") &&
		(model == "hy4std" || model == "hy4flash" || model == "hy4flash-free") {
		return AutoModelKey(model)
	}
	switch strings.ToLower(lastPart(id)) {
	case "auto", "default":
		return ""
	}
	if qoderModelPrefix(id) != "" && isQoderModel(p, id) {
		return ""
	}
	return MergeName(p, id)
}

// ModelGroupName gives a group its canonical catalog name, with the
// published name standing in when the model has no catalog entry yet.
func ModelGroupName(key, published, id string) string {
	name, _, _ := strings.Cut(published, " · ")
	return cmp.Or(catalog.NameOf(key), name, catalog.NameOf(id), lastPart(id))
}

func upstreamModelKey(key string) string {
	if len(key) <= 192 && strings.TrimSpace(key) == key {
		return key
	}
	return ""
}

func AutoModelKey(model string) string {
	switch model {
	case "hy4std":
		return "hy4"
	case "hy4flash", "hy4flash-free":
		return "hy4-flash"
	default:
		if k := mergeName(model); k == "deepseek-v4-1-flash-1017" {
			return "deepseek-v4-1-flash"
		} else {
			return k
		}
	}
}

// modelIDsIn adds publisher-confirmed identities to the explicit Same as
// lookup for this catalog. It never saves an alias: a key such as
// gmodel_latest can point to a different version in a later listing.
func modelIDsIn(entries []Entry, same map[string]string) map[string]string {
	out := same
	copied := false
	for _, e := range entries {
		ref := e.Provider.ID + "/" + e.Model
		if out[ref] != "" {
			continue
		}
		id := ""
		if e.Provider.IsRemoteMagpie() {
			id = upstreamModelKey(e.UpstreamModelKey)
		}
		if id == "" && (mayHavePublishedID(e.Model) || e.Provider.IsRemoteMagpie()) {
			id = publishedModelID(*e.Provider, e.Model, cmp.Or(e.Plain, e.Default, e.Name))
		}
		if id != "" {
			if !copied {
				out, copied = maps.Clone(same), true
				if out == nil {
					out = map[string]string{}
				}
			}
			out[ref] = id
		}
	}
	return out
}

// Qoder's catalog gives its internal key and the model's published name
// separately (gfmodel, GLM-5.3-Flash). Use the name for these keys only when
// it spells out the expected maker and a version or the publisher has
// documented that exact route as an alias.
func publishedModelID(p Provider, id, name string) string {
	source, modelID := cmp.Or(p.PluginProvider(), p.ID), id
	if p.IsRemoteMagpie() {
		source, modelID = upstreamModel(id)
		if twin := editionTwins[source+"/"+modelID]; twin != "" {
			return twin
		}
	}
	name, _, _ = strings.Cut(name, " · ")
	if source == "qoder" || source == "qoder-cn" {
		switch {
		case modelID == "dfmodel" && strings.EqualFold(name, "DeepSeek-Flash"):
			return "deepseek-v4.1-flash"
		case modelID == "hmodel" && strings.EqualFold(name, "HungerG"):
			return "hunyuan-h"
		}
	}
	// Raccoon (商汤小浣熊) resells makers' models under an "sn-" prefix and
	// sometimes a release tag (sn-deepseek-v4-1-flash-1017): the maker's
	// own id, so they join the group of the model every other provider serves.
	if source == "raccoon" || source == "" || source == "unknown" {
		if base, ok := strings.CutPrefix(strings.ToLower(modelID), "sn-"); ok {
			if i := strings.LastIndexByte(base, '-'); i > 0 && len(base)-i-1 == 4 && strings.Trim(base[i+1:], "0123456789") == "" {
				base = base[:i]
			}
			return mergeName(base)
		}
	}
	// models.dev & resellers (CodeArts, Mistral, Chutes, etc.) publish DeepSeek
	// V4.1 Flash under its snapshot tag deepseek-v4.1-flash-1017 / deepseek-v4-1-flash-1017.
	if mergeName(modelID) == "deepseek-v4-1-flash-1017" {
		return "deepseek-v4.1-flash"
	}
	if isQwenWork(source) && modelID == "deepseek-flash" {
		key := strings.NewReplacer(" ", "", "-", "", ".", "").Replace(strings.ToLower(name))
		if key == "" || key == "deepseekv41flash" {
			return "deepseek-v4.1-flash"
		}
	}
	if source == "opencode-zen-free" {
		if base, ok := strings.CutSuffix(strings.ToLower(modelID), "-free"); ok && base != "" {
			if catalog.HasModelID(base) {
				return AutoModelKey(base)
			}
		}
	}
	if source == "qwenwork-intl" && strings.HasPrefix(modelID, "qwork-") {
		if _, modelName, ok := strings.Cut(name, "｜"); ok {
			name = modelName
		}
		if key := qwenworkPublishedName(name); key != "" {
			return key
		}
	}
	if !isQoderModel(p, id) {
		return ""
	}
	prefix := qoderModelPrefix(id)
	if prefix == "" {
		return ""
	}
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return unicode.IsSpace(r) || r == '_' || r == '-'
	})
	model := strings.Join(words, "-")
	if version, ok := strings.CutPrefix(model, prefix); ok && qoderVersion.MatchString(version) {
		return model
	}
	return ""
}

// qwenworkPublishedName identifies a qwork slot only when the catalog gives
// its full model name. An unlabelled tier can change models on a later release.
func qwenworkPublishedName(name string) string {
	if !qwenworkName.MatchString(strings.TrimSpace(name)) {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(name))
}

func mayHavePublishedID(id string) bool {
	model := lastPart(id)
	if qoderModelPrefix(id) != "" || model == "deepseek-flash" || strings.HasPrefix(model, "sn-") || strings.HasPrefix(model, "qwork-") || strings.HasSuffix(strings.ToLower(model), "-free") {
		return true
	}
	source, model := upstreamModel(id)
	return source != "" && editionTwins[source+"/"+model] != ""
}

// remoteModelFacts recovers the model name and identity omitted by some
// Qoder CN listings. Their slot ids stay the request ids; only the display
// name and the model identity sent to a downstream magpie are filled in.
func remoteModelFacts(p Provider, models []catalog.Model) []catalog.Model {
	if !p.IsRemoteMagpie() {
		return models
	}
	out := models
	for i, m := range models {
		source, id := upstreamModel(m.ID)
		published := cmp.Or(m.Plain, m.Name)
		if m.UpstreamModelKey == "" && (published == "" || published == id || published == m.ID) {
			if name := qoderPublishedName(source, id); name != "" {
				m.Name, m.Plain, published = name, name, name
			}
		}
		m.UpstreamModelKey = ModelGroupKey(p, m.ID, published, "", m.UpstreamModelKey)
		m.ByIcon = p.RouteIcon(m.ID, m.ByIcon)
		if m.Name != models[i].Name || m.Plain != models[i].Plain || m.UpstreamModelKey != models[i].UpstreamModelKey || m.ByIcon != models[i].ByIcon {
			if &out[0] == &models[0] {
				out = append([]catalog.Model(nil), models...)
			}
			out[i] = m
		}
	}
	return out
}

// qoderPublishedName is the fallback for a listing that gives only Qoder's
// slot id. Moving aliases such as qmodel_latest and kmodel_latest are absent:
// their identity comes from the current listing's published name or the
// serving magpie's model key, never from a name saved for an older release.
func qoderPublishedName(source, id string) string {
	if source != "qoder" && source != "qoder-cn" {
		return ""
	}
	return map[string]string{
		"qmodel_38max": "Qwen3.8-Max", "qfmodel": "Qwen3.8-Flash",
		"gmodel": "GLM-5.3", "gfmodel": "GLM-5.3-Flash",
		"kmodel": "Kimi-K2.8-Preview", "hmodel": "HungerG",
		"dmodel": "DeepSeek-V4-Pro", "dfmodel": "DeepSeek-V4.1-Flash",
	}[id]
}

// PublishedQoderName returns the model's published name only when the route
// is directly served by Qoder or Qoder CN. A QwenWork route shares some of
// this protocol's implementation but has neither Qoder's slots nor its
// model catalogue.
func PublishedQoderName(p Provider, id string) string {
	source := cmp.Or(p.PluginProvider(), p.ID)
	if p.IsRemoteMagpie() {
		source, id = upstreamModel(id)
	}
	if source != "qoder" && source != "qoder-cn" {
		return ""
	}
	if p.IsPlugin() {
		for _, m := range p.Account.plugin.Models {
			if m.ID == id && m.Name != "" && m.Name != id {
				return m.Name
			}
		}
	}
	return qoderPublishedName(source, id)
}

func isQoderModel(p Provider, id string) bool {
	source := p.PluginProvider()
	if p.IsRemoteMagpie() {
		source, _ = upstreamModel(id)
	}
	return source == "qoder" || source == "qoder-cn"
}

func upstreamModel(id string) (source, model string) {
	if i := strings.LastIndexByte(id, '/'); i >= 0 {
		source = lastPart(id[:i])
		if source != "auto" && source != "group" {
			source = CanonicalProviderPath(id[:i]).Provider
		}
		return source, id[i+1:]
	}
	return "", id
}

func qoderModelPrefix(id string) string {
	key, suffix, ok := strings.Cut(strings.ToLower(lastPart(id)), "model")
	if !ok || suffix != "" && !strings.HasPrefix(suffix, "_") {
		return ""
	}
	switch key {
	case "g", "gf":
		return "glm-"
	case "k":
		return "kimi-k"
	case "m":
		return "minimax-m"
	case "q", "qf":
		return "qwen"
	case "d", "df":
		return "deepseek-v"
	case "j":
		return "step-"
	case "h":
		return "hy"
	}
	return ""
}

var qoderVersion = lazyre.New(`^[0-9]+(\.[0-9]+)*(-[a-z0-9]+)*$`)
var qwenworkName = lazyre.New(`(?i)^Qwen[0-9]+(\.[0-9]+)*-[a-z0-9-]+$`)

// ModelIdentity gives a catalog entry's canonical identity and display name.
func (e Entry) ModelIdentity(same map[string]string) (key, name string) {
	published := cmp.Or(e.Plain, e.Default, e.Name)
	if e.Group != "" {
		if model, ok := strings.CutPrefix(e.ID, AutoPrefix); ok && !e.Named {
			key = AutoModelKey(model)
		}
	} else if e.Provider != nil {
		key = ModelGroupKey(*e.Provider, e.Model, published, same[e.Provider.ID+"/"+e.Model], e.UpstreamModelKey)
	}
	return key, ModelGroupName(key, published, e.Model)
}

// remoteGroupRoute reports whether a model is a routing leaf at the relay.
func remoteGroupRoute(model string) bool {
	supplier, _ := upstreamModel(model)
	return supplier == "auto" || supplier == "group"
}
