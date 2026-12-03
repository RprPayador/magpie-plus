package provider

import "strings"

// RouteIcon reports the supplier's icon, carrying the upstream icon across
// Magpie relays. For older relays, recognize providers in the nested route ID.
func (p Provider) RouteIcon(id, upstream string) string {
	if !p.IsRemoteMagpie() {
		return p.Icon
	}
	source, model := upstreamModel(id)
	if source == "auto" || source == "group" {
		return "magpie"
	}
	if isQwenWork(source) && upstream == "qoder" {
		// Older qoder-auth releases identified their separate QwenWork
		// provider with Qoder's icon. The route id keeps the actual supplier.
		return "qwenwork"
	}
	const iconChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_"
	if upstream != "" && upstream != "generic" && len(upstream) <= 80 && strings.Trim(upstream, iconChars) == "" {
		return upstream
	}
	path := strings.TrimSuffix(id, "/"+model)
	for path != id && path != "" {
		i := strings.LastIndexByte(path, '/')
		name := path[i+1:]
		if isQwenWork(name) {
			return "qwenwork"
		}
		switch name {
		case "qoder", "qoder-cn":
			return "qoder"
		case "workbuddy", "workbuddy-ai":
			return "workbuddy-color"
		case "trae", "trae-cn":
			return "trae"
		case "codex":
			return "openai"
		}
		if preset := Preset(name); preset != nil && preset.Icon != "" && preset.Icon != "magpie" {
			return preset.Icon
		}
		if i < 0 {
			break
		}
		path = path[:i]
	}
	return "generic"
}

// RouteIcon is the icon of the provider serving this entry, or Magpie's
// icon for a routing group.
func (e Entry) RouteIcon() string {
	if e.Group != "" {
		return "magpie"
	}
	if e.Provider == nil {
		return ""
	}
	return e.Provider.RouteIcon(e.Model, e.ByIcon)
}

func isQwenWork(id string) bool {
	switch id {
	case "qwenwork", "qwenwork-intl", "qwenwork-global", "qwenwork-enterprise":
		return true
	}
	return false
}
