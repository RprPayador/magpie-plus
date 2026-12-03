package agent

import "github.com/yetone/magpie/internal/provider"

// Every model in a picker carries its vendor's real logo. A models.dev
// provider id maps through the presets; a model id the presets do not
// cover is recognised by its family name. Anything else has no icon at
// all, never a made-up one.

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
	maker := provider.ModelMakerIcon(modelID)
	if maker == "zhipu-color" || maker == "hunyuan-color" {
		return maker
	}
	if catalogID != "" {
		if ic := provider.IconForCatalog(catalogID); ic != "" {
			return ic
		}
	}
	return maker
}

// ModelIcon is the logo of a model's maker, known by its id's (or name's)
// family alone; "" when it isn't one of them.
func ModelIcon(model string) string { return modelIcon("", model) }
