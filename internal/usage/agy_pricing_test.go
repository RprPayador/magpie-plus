package usage

import (
	"testing"
)

func TestNormalizeAgyModel(t *testing.T) {
	cases := map[string]string{
		"gemini-4-neon":                       "gemini-4-neon",
		"gemini-4-neon-xhigh":                 "gemini-4-neon",
		"agy-cli/gemini-4-neon-high":          "gemini-4-neon",
		"antigravity/gemini-4-carbon-low":     "gemini-4-carbon",
		"gemini-4-hydrogen-tiered-high":       "gemini-4-hydrogen",
		"gemini-4-hydrogen-tiered":            "gemini-4-hydrogen",
		"gemini-3.8-flash-tiered":             "gemini-3.8-flash",
		"gemini-3.8-flash-n":                  "gemini-3.8-flash",
		"gemini-4-argon-d":                    "gemini-4-argon",
		"gemini-4-argon-trial":                "gemini-4-argon",
		"gemini-4-argon-trial-high":           "gemini-4-argon",
		"gemini-4-argon-high-trial":           "gemini-4-argon",
		"gemini-helium":                       "gemini-4-helium",
		"gemini-helium-high":                  "gemini-4-helium",
		"gemini-helium-xhigh":                 "gemini-4-helium",
		"gemini-4-helium-tiered-high":         "gemini-4-helium",
		"gemini-neon-high":                    "gemini-4-neon",
		"gemini-pro-orchestrator":             "gemini-4-carbon",
		"gemini-pro-orchestrator-carbon":      "gemini-4-carbon",
		"gemini-pro-orchestrator-argon":       "gemini-4-argon",
		"gemini-pro-orchestrator-g1-pro":      "gemini-4-argon",
		"gemini-pro-orchestrator-g1-pro-high": "gemini-4-argon",
		"gemini-pro-orchestrator-neon":        "gemini-4-neon",
		"gemini-pro-orchestrator-helium":      "gemini-4-helium",
		"gemini-flash-worker-agy":             "gemini-4-hydrogen",
		"gemini-flash-worker-agy-extra-high":  "gemini-4-hydrogen",
		"gemini-3.1-pro":                      "gemini-3.1-pro-preview",
		"gemini-3.1-pro-high":                 "gemini-3.1-pro-preview",
		"gemini-3-pro":                        "gemini-3.1-pro-preview",
		"gemini-3-flash":                      "gemini-3-flash-preview",
		"gemini-3-flash-agent":                "gemini-3.5-flash",
		"gemini-3.1-flash-lite-preview":       "gemini-3.1-flash-lite",
		"Gemini 4 Neon (XHigh)":               "gemini-4-neon",
		"Gemini Neon (High)":                  "gemini-4-neon",
		"Gemini 4 Hydrogen (High)":            "gemini-4-hydrogen",
		"Gemini Helium (XHigh)":               "gemini-4-helium",
		"Gemini 3.8 Flash (High)":             "gemini-3.8-flash",
		"Orchestrator (Neon)":                 "gemini-4-neon",
		"Orchestrator (Carbon)":               "gemini-4-carbon",
		"Claude Opus 5.5 (High)":              "claude-opus-5-5",
		"Claude Sonnet 5.5 (Medium)":          "claude-sonnet-5-5",
		"claude-opus-4-6-thinking":            "claude-opus-4-6",
		"claude-opus-5-6-high":                "claude-opus-5-6",
		"claude-sonnet-5-6-medium":            "claude-sonnet-5-6",
		"gpt-oss-120b-medium":                 "gpt-oss-120b",
		"GPT-OSS 120B (Medium)":               "gpt-oss-120b",
		"gemini-4-neon-control":               "gemini-4-neon",
		"gemini-4-neon-control-high":          "gemini-4-neon",
		"gemini-4-neon-high-control":          "gemini-4-neon",
		"gemini-4-neon-tiered-control":        "gemini-4-neon",
		"gemini-4-neon-control-tiered":        "gemini-4-neon",
		"gemini-4-neon-treatment-a":           "gemini-4-neon",
		"gemini-4-neon-treatment-a-high":      "gemini-4-neon",
		"gemini-4-neon-variant-1":             "gemini-4-neon",
		"gemini-4-neon-control-v2":            "gemini-4-neon",
		"gemini-4-neon-shadow":                "gemini-4-neon",
		"gemini-4-neon-experiment":            "gemini-4-neon",
		"gemini-4-carbon-treatment":           "gemini-4-carbon",
		"gemini-4-helium-canary":              "gemini-4-helium",
		"gemini-4-hydrogen-baseline":          "gemini-4-hydrogen",
		"gemini-3.5-flash-lite":               "gemini-3.5-flash-lite",
		"gemini-3.5-flash-lite-control":       "gemini-3.5-flash-lite",
		"Gemini 3.5 Flash Lite (High)":        "gemini-3.5-flash-lite",
		"gemini-2.0-pro-exp-02-05":            "gemini-2.0-pro-exp-02-05",
		"claude-opus-5-5-control":             "claude-opus-5-5-control",
		"gemini-future-unknown-model":         "gemini-future-unknown-model",
	}
	for raw, want := range cases {
		if got := NormalizeAgyModel(raw); got != want {
			t.Errorf("NormalizeAgyModel(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestAgyFallbackPriceCoverageAndTiers(t *testing.T) {
	checks := []struct {
		model               string
		in, out, cr, cw     float64
		overTierIn, overOut float64
		tierTokens          int
	}{
		{"gemini-4-neon-xhigh", 3, 15, 0.15, 0, 0, 0, 0},
		{"gemini-4-neon-control", 3, 15, 0.15, 0, 0, 0, 0},
		{"gemini-4-neon-control-high", 3, 15, 0.15, 0, 0, 0, 0},
		{"gemini-4-neon-high-control", 3, 15, 0.15, 0, 0, 0, 0},
		{"gemini-4-neon-tiered-control", 3, 15, 0.15, 0, 0, 0, 0},
		{"gemini-4-neon-treatment-a", 3, 15, 0.15, 0, 0, 0, 0},
		{"gemini-4-neon-variant-1", 3, 15, 0.15, 0, 0, 0, 0},
		{"gemini-4-neon-control-v2", 3, 15, 0.15, 0, 0, 0, 0},
		{"gemini-4-carbon", 12, 60, 0.6, 0, 0, 0, 0},
		{"gemini-4-carbon-high", 12, 60, 0.6, 0, 0, 0, 0},
		{"gemini-4-carbon-treatment", 12, 60, 0.6, 0, 0, 0, 0},
		{"gemini-4-carbon-preview", 12, 60, 0.6, 0, 0, 0, 0},
		{"gemini-4-argon-trial", 4, 20, 0.2, 0, 0, 0, 0},
		{"gemini-helium-high", 1.5, 7.5, 0.075, 0, 0, 0, 0},
		{"gemini-4-helium-canary", 1.5, 7.5, 0.075, 0, 0, 0, 0},
		{"gemini-4-hydrogen-tiered-high", 1.5, 7.5, 0.075, 0, 0, 0, 0},
		{"gemini-4-hydrogen-baseline", 1.5, 7.5, 0.075, 0, 0, 0, 0},
		{"gemini-pro-orchestrator-neon", 3, 15, 0.15, 0, 0, 0, 0},
		{"gemini-pro-orchestrator", 12, 60, 0.6, 0, 0, 0, 0},
		{"gemini-pro-orchestrator-g1-pro", 4, 20, 0.2, 0, 0, 0, 0},
		{"gemini-flash-worker-agy", 1.5, 7.5, 0.075, 0, 0, 0, 0},
		{"gemini-3.8-flash-tiered", 1.5, 7.5, 0.15, 0, 0, 0, 0},
		{"gemini-3.5-flash-lite", 0.3, 2.5, 0.03, 0, 0, 0, 0},
		{"gemini-3.5-flash-lite-control", 0.3, 2.5, 0.03, 0, 0, 0, 0},
		{"gemini-2.5-pro", 1.5, 7.5, 0.15, 0, 0, 0, 0},
		{"gemini-3.1-pro-high", 2, 12, 0.2, 0, 4, 18, 250000},
		{"gemini-3-flash", 0.5, 3, 0.05, 0, 0, 0, 0},
		{"claude-opus-5-6-high", 4, 20, 0.2, 5, 0, 0, 0},
		{"claude-sonnet-5-6", 2, 10, 0.1, 2.5, 0, 0, 0},
		{"claude-opus-4-6-thinking", 5, 25, 0.5, 6.25, 0, 0, 0},
		{"claude-mythos-5-2", 8, 40, 0.2, 10, 0, 0, 0},
		{"gpt-6.3-astra", 8, 40, 0.4, 10, 16, 60, 300000},
		{"gpt-oss-120b-medium", 0.15, 0.6, 0.015, 0, 0, 0, 0},
	}
	for _, tc := range checks {
		pr, ok := AgyFallbackPrice(tc.model)
		if !ok {
			t.Errorf("AgyFallbackPrice(%q) not found", tc.model)
			continue
		}
		if pr.Input != tc.in || pr.Output != tc.out || pr.CacheRead != tc.cr || pr.CacheWrite != tc.cw {
			t.Errorf("AgyFallbackPrice(%q) = {in:%v out:%v cr:%v cw:%v}, want {in:%v out:%v cr:%v cw:%v}",
				tc.model, pr.Input, pr.Output, pr.CacheRead, pr.CacheWrite, tc.in, tc.out, tc.cr, tc.cw)
		}
		if tc.tierTokens > 0 {
			tier := pr.At(tc.tierTokens)
			if tier.Input != tc.overTierIn || tier.Output != tc.overOut {
				t.Errorf("AgyFallbackPrice(%q).At(%d) = {in:%v out:%v}, want {in:%v out:%v}",
					tc.model, tc.tierTokens, tier.Input, tier.Output, tc.overTierIn, tc.overOut)
			}
		}
	}
	if _, ok := AgyFallbackPrice("gemini-future-unknown-model"); ok {
		t.Error("unknown model unexpectedly matched fallback price")
	}
}
