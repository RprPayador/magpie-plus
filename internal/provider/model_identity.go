package provider

import (
	"cmp"
	"maps"
	"strings"
	"unicode"

	"github.com/yetone/magpie/internal/lazyre"
)

// ModelGroupKey is the identity the Gateway page uses to fold equivalent
// routes. same is a user's explicit Same as, and name is the provider's
// published name before display-name overrides.
func ModelGroupKey(p Provider, id, name, same string) string {
	if same != "" {
		return sameModel(same)
	}
	if p.IsRemoteMagpie() {
		source, model := upstreamModel(id)
		if source == "group" {
			if alias, ok := strings.CutPrefix(model, "auto-"); ok {
				return sameModel(alias)
			}
			return "" // a custom routing group can send to different models
		}
	}
	if alias := publishedModelID(p, id, name); alias != "" {
		return sameModel(alias)
	}
	switch strings.ToLower(lastPart(id)) {
	case "auto", "default":
		return ""
	}
	if qoderModelPrefix(id) != "" && isQoderModel(p, id) {
		return ""
	}
	return mergeKey(p.ID, id, nil)
}

// modelIDsIn adds publisher-confirmed identities to the explicit Same as
// lookup for this catalog. It never saves an alias: a key such as
// gmodel_latest can point to a different version in a later listing.
func modelIDsIn(entries []Entry, same map[string]string) map[string]string {
	out := same
	copied := false
	for _, e := range entries {
		if !mayHavePublishedID(e.Model) {
			continue
		}
		ref := e.Provider.ID + "/" + e.Model
		if out[ref] != "" {
			continue
		}
		if id := publishedModelID(*e.Provider, e.Model, cmp.Or(e.Plain, e.Default, e.Name)); id != "" {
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
// it spells out the expected maker and a version. DeepSeek-Flash, Qoder's
// Auto, and a relay merely renaming a row don't identify a versioned model.
func publishedModelID(p Provider, id, name string) string {
	if p.IsRemoteMagpie() {
		source, model := upstreamModel(id)
		if twin := editionTwins[source+"/"+model]; twin != "" {
			return twin
		}
	}
	if !isQoderModel(p, id) {
		return ""
	}
	prefix := qoderModelPrefix(id)
	if prefix == "" {
		return ""
	}
	name, _, _ = strings.Cut(name, " · ")
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return unicode.IsSpace(r) || r == '_' || r == '-'
	})
	model := strings.Join(words, "-")
	if version, ok := strings.CutPrefix(model, prefix); ok && qoderVersion.MatchString(version) {
		return model
	}
	return ""
}

func mayHavePublishedID(id string) bool {
	if qoderModelPrefix(id) != "" {
		return true
	}
	source, model := upstreamModel(id)
	return source != "" && editionTwins[source+"/"+model] != ""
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
		return lastPart(id[:i]), id[i+1:]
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
	case "q":
		return "qwen"
	case "d", "df":
		return "deepseek-v"
	}
	return ""
}

var qoderVersion = lazyre.New(`^[0-9]+(\.[0-9]+)*(-[a-z0-9]+)*$`)
