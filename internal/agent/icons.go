package agent

import (
	"strings"

	"github.com/yetone/magpie/internal/provider"
)

// Every model in a picker carries its vendor's real logo. A models.dev
// provider id maps through the presets; a model id the presets do not
// cover is recognised by its family name. Anything else has no icon at
// all, never a made-up one.

// byFamily pairs a model id prefix with the vendor logo it belongs to.
var byFamily = []struct{ prefix, icon string }{
	{"claude", "claude-color"},
	{"gpt", "openai"}, {"o1", "openai"}, {"o3", "openai"}, {"o4", "openai"}, {"codex", "openai"},
	{"gemini", "gemini-color"}, {"gemma", "gemini-color"},
	{"grok", "xai"},
	{"hy4", "hunyuan-color"}, {"hunyuan", "hunyuan-color"},
	{"mistral", "mistral-color"}, {"codestral", "mistral-color"}, {"devstral", "mistral-color"}, {"magistral", "mistral-color"},
}

// providerIcon is the logo of a models.dev provider itself, which for one
// serving other vendors' models (GitHub Copilot) is none of theirs.
func providerIcon(catalogID string) string {
	if ic := provider.IconForCatalog(catalogID); ic != "" {
		return ic
	}
	switch catalogID {
	case "github-copilot":
		return "githubcopilot"
	case "openai-codex": // Pi's and omp's ChatGPT sign-in
		return providerIcon("openai")
	}
	return ""
}

// modelIcon names the bundled logo for a model, given the models.dev
// provider it came from (may be empty) and its id.
func modelIcon(catalogID, modelID string) string {
	domestic := provider.DomesticModelIcon(modelID)
	if domestic == "zai" {
		return domestic
	}
	if catalogID != "" {
		if ic := provider.IconForCatalog(catalogID); ic != "" {
			return ic
		}
	}
	if domestic != "" {
		return domestic
	}
	id := strings.ToLower(modelID[strings.LastIndexByte(modelID, '/')+1:])
	for _, f := range byFamily {
		if strings.HasPrefix(id, f.prefix) {
			return f.icon
		}
	}
	return ""
}

// ModelIcon is the logo of a model's maker, known by its id's (or name's)
// family alone; "" when it isn't one of them.
func ModelIcon(model string) string { return modelIcon("", model) }
