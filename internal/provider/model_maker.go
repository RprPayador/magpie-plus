package provider

import "strings"

// byFamily pairs a model id prefix with the vendor logo it belongs to.
var byFamily = []struct{ prefix, icon string }{
	{"claude", "claude-color"},
	{"gpt", "openai"}, {"o1", "openai"}, {"o3", "openai"}, {"o4", "openai"}, {"codex", "openai"},
	{"gemini", "gemini-color"}, {"gemma", "gemini-color"},
	{"deepseek", "deepseek-color"},
	{"grok", "xai"},
	{"glm", "zhipu-color"}, {"hy4", "hunyuan-color"}, {"hunyuan", "hunyuan-color"},
	{"kimi", "kimi"}, {"moonshot", "kimi"},
	{"qwen", "qwen-color"}, {"qwq", "qwen-color"},
	{"mistral", "mistral-color"}, {"codestral", "mistral-color"}, {"devstral", "mistral-color"}, {"magistral", "mistral-color"},
	{"minimax", "minimax-color"},
	{"mimo", "mimocode"}, {"xiaomi", "mimocode"},
	{"step", "stepfun"},
}

// ModelMakerIcon returns the bundled icon of a model family.
func ModelMakerIcon(model string) string {
	id := strings.ToLower(lastPart(model))
	if id == "hy" || strings.HasPrefix(id, "hy-") {
		return "hunyuan-color"
	}
	for _, f := range byFamily {
		if strings.HasPrefix(id, f.prefix) {
			return f.icon
		}
	}
	return ""
}
