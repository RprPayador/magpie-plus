package usage

import (
	"strings"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/lazyre"
	"github.com/yetone/magpie/internal/provider"
)

var (
	agyDeploymentRe = lazyre.New(`^(gemini-.+)-[a-z]$`)
	agyEffortRe     = lazyre.New(`-(?:extra-high|extra-low|minimal|low|medium|high|xhigh|none|thinking)$`)
	agyExperimentRe = lazyre.New(`^(gemini-.+)-(?:control|treatment|baseline|canary|experiment|shadow|variant)(?:-[a-z0-9]+)?$`)
	agyDisplayParen = lazyre.New(`\s*\([^)]*\)\s*$`)
	agySpaceGaps    = lazyre.New(`[\s_]+`)
	agyClaudeDotRe  = lazyre.New(`^(claude-[a-z]+-\d+)\.(\d+.*)$`)
)

// agyRoleAliases maps Antigravity Orchestrator / worker role IDs to the
// underlying Gemini model family they execute on.
var agyRoleAliases = map[string]string{
	"gemini-pro-orchestrator":        "gemini-4-carbon",
	"gemini-pro-orchestrator-carbon": "gemini-4-carbon",
	"gemini-pro-orchestrator-argon":  "gemini-4-argon",
	"gemini-pro-orchestrator-g1-pro": "gemini-4-argon",
	"gemini-pro-orchestrator-neon":   "gemini-4-neon",
	"gemini-pro-orchestrator-helium": "gemini-4-helium",
	"gemini-flash-worker-agy":        "gemini-4-hydrogen",
}

// agyDisplayRoleAliases maps display-name-only Antigravity Orchestrator strings
// (when gen_metadata field 19 is absent and field 21 holds the display label).
var agyDisplayRoleAliases = map[string]string{
	"orchestrator (carbon)": "gemini-4-carbon",
	"orchestrator (argon)":  "gemini-4-argon",
	"orchestrator (neon)":   "gemini-4-neon",
	"orchestrator (helium)": "gemini-4-helium",
	"gemini flash":          "gemini-4-hydrogen",
}

// agyCanonicalAliases maps short or non-preview aliases onto their canonical
// catalog model IDs.
var agyCanonicalAliases = map[string]string{
	"gemini-neon":                   "gemini-4-neon",
	"gemini-carbon":                 "gemini-4-carbon",
	"gemini-argon":                  "gemini-4-argon",
	"gemini-helium":                 "gemini-4-helium",
	"gemini-hydrogen":               "gemini-4-hydrogen",
	"gemini-3.1-pro":                "gemini-3.1-pro-preview",
	"gemini-3-pro":                  "gemini-3.1-pro-preview",
	"gemini-3-flash":                "gemini-3-flash-preview",
	"gemini-3.1-flash-lite-preview": "gemini-3.1-flash-lite",
	"gemini-3-flash-agent":          "gemini-3.5-flash",
}

// NormalizeAgyModel normalizes any raw Antigravity / AGY model identifier
// (including route prefixes, display-name-only labels, single-letter Google
// deployment suffixes, effort/thinking suffixes, Gemini -tiered/-trial suffixes,
// Orchestrator/worker role IDs, and short Gemini 4 codenames) to its canonical
// billing family ID. Unknown model names are preserved in lowercase trimmed form.
func NormalizeAgyModel(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if mapped, ok := agyDisplayRoleAliases[s]; ok {
		return mapped
	}
	// Strip known provider route prefixes, preserving custom routing groups.
	for _, prefix := range []string{"antigravity/", "agy-cli/", "agy-cli-plugin/", "google/", "anthropic/", "openai/"} {
		if after, ok := strings.CutPrefix(s, prefix); ok && after != "" {
			s = after
			break
		}
	}
	// Convert display-name-only labels such as "Gemini 4 Neon (XHigh)" or
	// "Claude Opus 5.5 (High)" when gen_metadata field 19 is missing.
	if strings.ContainsAny(s, " ()") {
		cleaned := strings.TrimSpace(agyDisplayParen.ReplaceAllString(s, ""))
		if mapped, ok := agyDisplayRoleAliases[cleaned]; ok {
			return mapped
		}
		if strings.HasPrefix(cleaned, "gemini ") || strings.HasPrefix(cleaned, "claude ") || strings.HasPrefix(cleaned, "gpt-") || strings.HasPrefix(cleaned, "gpt ") {
			s = agySpaceGaps.ReplaceAllString(cleaned, "-")
		}
	}
	// Normalize Claude dotted version spelling ("claude-opus-5.5" -> "claude-opus-5-5").
	if strings.HasPrefix(s, "claude-") {
		for agyClaudeDotRe.MatchString(s) {
			s = agyClaudeDotRe.ReplaceAllString(s, "$1-$2")
		}
	}
	// Strip single-letter Google deployment suffix ("gemini-3.8-flash-n").
	s = agyDeploymentRe.ReplaceAllString(s, "$1")
	// Strip effort / thinking suffixes iteratively, along with Gemini
	// -tiered/-trial and Google A/B experiment group suffixes in any order
	// (e.g. "gemini-4-neon-control-high", "gemini-4-neon-tiered-control").
	for range 6 {
		before := s
		s = agyEffortRe.ReplaceAllString(s, "")
		if strings.HasPrefix(s, "gemini-") {
			s = strings.TrimSuffix(s, "-tiered")
			s = strings.TrimSuffix(s, "-trial")
			s = agyExperimentRe.ReplaceAllString(s, "$1")
		}
		if s == before {
			break
		}
	}
	if mapped, ok := agyRoleAliases[s]; ok {
		s = mapped
	}
	if mapped, ok := agyCanonicalAliases[s]; ok {
		s = mapped
	}
	return s
}

// agyFallbackPrices is the authoritative offline/fallback API list-price table
// for Antigravity / Gemini / Claude / GPT models (aligned with models.dev live
// catalog as of 2026-12-23 and Antigravity's original pricing rules).
var agyFallbackPrices = map[string]catalog.Price{
	// Gemini 4 family (Carbon at $12/$60/$0.60; Argon at Antigravity original $4/$20/$0.20)
	"gemini-4-neon":     {Input: 3, Output: 15, CacheRead: 0.15},
	"gemini-4-carbon":   {Input: 12, Output: 60, CacheRead: 0.6},
	"gemini-4-argon":    {Input: 4, Output: 20, CacheRead: 0.2},
	"gemini-4-helium":   {Input: 1.5, Output: 7.5, CacheRead: 0.075},
	"gemini-helium":     {Input: 1.5, Output: 7.5, CacheRead: 0.075},
	"gemini-4-hydrogen": {Input: 1.5, Output: 7.5, CacheRead: 0.075},

	// Gemini 3.x family
	"gemini-3.8-flash":                  {Input: 1.5, Output: 7.5, CacheRead: 0.15},
	"gemini-3.7-flash":                  {Input: 1.5, Output: 7.5, CacheRead: 0.15},
	"gemini-3.6-flash":                  {Input: 1.5, Output: 7.5, CacheRead: 0.15},
	"gemini-3.5-flash":                  {Input: 1.5, Output: 7.5, CacheRead: 0.15},
	"gemini-3.5-flash-lite":             {Input: 0.3, Output: 2.5, CacheRead: 0.03},
	"gemini-3.5-live-translate-preview": {Input: 3.5, Output: 21},
	"gemini-3.1-pro-preview": {
		Input: 2, Output: 12, CacheRead: 0.2,
		Tiers: []catalog.Tier{{Above: 200000, Input: 4, Output: 18, CacheRead: 0.4}},
	},
	"gemini-3.1-pro-preview-customtools": {
		Input: 2, Output: 12, CacheRead: 0.2,
		Tiers: []catalog.Tier{{Above: 200000, Input: 4, Output: 18, CacheRead: 0.4}},
	},
	"gemini-pro-latest": {
		Input: 2, Output: 12, CacheRead: 0.2,
		Tiers: []catalog.Tier{{Above: 200000, Input: 4, Output: 18, CacheRead: 0.4}},
	},
	"gemini-3.1-flash-lite":         {Input: 0.25, Output: 1.5, CacheRead: 0.025},
	"gemini-3.1-flash-image":        {Input: 0.5, Output: 3},
	"gemini-3.1-flash-lite-image":   {Input: 0.25, Output: 1.5},
	"gemini-3.1-flash-live-preview": {Input: 0.75, Output: 4.5},
	"gemini-3.1-flash-tts-preview":  {Input: 1, Output: 20},
	"gemini-3-flash-preview":        {Input: 0.5, Output: 3, CacheRead: 0.05},
	"gemini-3-pro-image":            {Input: 2, Output: 12},
	"gemini-flash-latest":           {Input: 1.5, Output: 7.5, CacheRead: 0.15},
	"gemini-flash-lite-latest":      {Input: 0.3, Output: 2.5, CacheRead: 0.03},

	// Gemini 2.5 & embedding family
	"gemini-2.5-pro":               {Input: 1.5, Output: 7.5, CacheRead: 0.15},
	"gemini-2.5-flash":             {Input: 0.3, Output: 2.5, CacheRead: 0.03},
	"gemini-2.5-flash-lite":        {Input: 0.1, Output: 0.4, CacheRead: 0.01},
	"gemini-2.5-flash-image":       {Input: 0.3, Output: 2.5},
	"gemini-2.5-flash-preview-tts": {Input: 0.5, Output: 10},
	"gemini-2.5-pro-preview-tts":   {Input: 1, Output: 20},
	"gemini-embedding-001":         {Input: 0.15, Output: 0},
	"gemini-embedding-2":           {Input: 0.2, Output: 0},

	// Claude family
	"claude-opus-5-6":          {Input: 4, Output: 20, CacheRead: 0.2, CacheWrite: 5},
	"claude-opus-5-5":          {Input: 4, Output: 20, CacheRead: 0.2, CacheWrite: 5},
	"claude-opus-5":            {Input: 5, Output: 25, CacheRead: 0.5, CacheWrite: 6.25},
	"claude-opus-4-8":          {Input: 5, Output: 25, CacheRead: 0.5, CacheWrite: 6.25},
	"claude-opus-4-7":          {Input: 5, Output: 25, CacheRead: 0.5, CacheWrite: 6.25},
	"claude-opus-4-6":          {Input: 5, Output: 25, CacheRead: 0.5, CacheWrite: 6.25},
	"claude-opus-4-5":          {Input: 5, Output: 25, CacheRead: 0.5, CacheWrite: 6.25},
	"claude-opus-4-5-20251101": {Input: 5, Output: 25, CacheRead: 0.5, CacheWrite: 6.25},
	"claude-sonnet-5-6":        {Input: 2, Output: 10, CacheRead: 0.1, CacheWrite: 2.5},
	"claude-sonnet-5-5":        {Input: 2, Output: 10, CacheRead: 0.1, CacheWrite: 2.5},
	"claude-sonnet-5":          {Input: 2, Output: 10, CacheRead: 0.2, CacheWrite: 2.5},
	"claude-sonnet-4-6":        {Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75},
	"claude-haiku-5-5": {
		Input: 0.1, Output: 0.5, CacheRead: 0.01, CacheWrite: 0.125,
		Tiers: []catalog.Tier{{Above: 100000, Input: 0.5, Output: 2.5, CacheRead: 0.05, CacheWrite: 0.625}},
	},
	"claude-haiku-4-5":          {Input: 1, Output: 5, CacheRead: 0.1, CacheWrite: 1.25},
	"claude-haiku-4-5-20251001": {Input: 1, Output: 5, CacheRead: 0.1, CacheWrite: 1.25},
	"claude-fable-5-2":          {Input: 8, Output: 40, CacheRead: 0.2, CacheWrite: 10},
	"claude-fable-5-1":          {Input: 10, Output: 50, CacheRead: 0.25, CacheWrite: 12.5},
	"claude-fable-5":            {Input: 10, Output: 50, CacheRead: 1, CacheWrite: 12.5},

	// GPT / Codex / Astra / OSS family
	"gpt-6.3-astra": {
		Input: 8, Output: 40, CacheRead: 0.4, CacheWrite: 10,
		Tiers: []catalog.Tier{{Above: 272000, Input: 16, Output: 60, CacheRead: 0.8, CacheWrite: 20}},
	},
	"gpt-6.3-astra-healthcare": {
		Input: 8, Output: 40, CacheRead: 0.4, CacheWrite: 10,
		Tiers: []catalog.Tier{{Above: 272000, Input: 16, Output: 60, CacheRead: 0.8, CacheWrite: 20}},
	},
	"gpt-6.2-astra": {
		Input: 8, Output: 40, CacheRead: 0.4, CacheWrite: 10,
		Tiers: []catalog.Tier{{Above: 272000, Input: 16, Output: 60, CacheRead: 0.8, CacheWrite: 20}},
	},
	"gpt-6.2-astra-healthcare": {
		Input: 8, Output: 40, CacheRead: 0.4, CacheWrite: 10,
		Tiers: []catalog.Tier{{Above: 272000, Input: 16, Output: 60, CacheRead: 0.8, CacheWrite: 20}},
	},
	"gpt-6.2-sol": {
		Input: 2, Output: 10, CacheRead: 0.1, CacheWrite: 2.5,
		Tiers: []catalog.Tier{{Above: 272000, Input: 4, Output: 15, CacheRead: 0.2, CacheWrite: 5}},
	},
	"gpt-6.2-sol-healthcare": {
		Input: 2, Output: 10, CacheRead: 0.1, CacheWrite: 2.5,
		Tiers: []catalog.Tier{{Above: 272000, Input: 4, Output: 15, CacheRead: 0.2, CacheWrite: 5}},
	},
	"gpt-6.1-sol": {
		Input: 2, Output: 10, CacheRead: 0.1, CacheWrite: 2.5,
		Tiers: []catalog.Tier{{Above: 272000, Input: 4, Output: 15, CacheRead: 0.2, CacheWrite: 5}},
	},
	"gpt-6.1-sol-healthcare": {
		Input: 2, Output: 10, CacheRead: 0.1,
		Tiers: []catalog.Tier{{Above: 272000, Input: 4, Output: 15, CacheRead: 0.2}},
	},
	"gpt-6.1-terra": {
		Input: 1, Output: 5, CacheRead: 0.05, CacheWrite: 1.25,
		Tiers: []catalog.Tier{{Above: 272000, Input: 2, Output: 7.5, CacheRead: 0.1, CacheWrite: 2.5}},
	},
	"gpt-6.1-terra-healthcare": {
		Input: 1, Output: 5, CacheRead: 0.05, CacheWrite: 1.25,
		Tiers: []catalog.Tier{{Above: 272000, Input: 2, Output: 7.5, CacheRead: 0.1, CacheWrite: 2.5}},
	},
	"gpt-6-astra": {
		Input: 10, Output: 50, CacheRead: 1, CacheWrite: 12.5,
		Tiers: []catalog.Tier{{Above: 272000, Input: 20, Output: 75, CacheRead: 2, CacheWrite: 25}},
	},
	"gpt-6-astra-healthcare": {
		Input: 10, Output: 50, CacheRead: 1,
		Tiers: []catalog.Tier{{Above: 272000, Input: 20, Output: 75, CacheRead: 2}},
	},
	"gpt-6-sol": {
		Input: 2, Output: 10, CacheRead: 0.2, CacheWrite: 2.5,
		Tiers: []catalog.Tier{{Above: 272000, Input: 4, Output: 15, CacheRead: 0.4, CacheWrite: 5}},
	},
	"gpt-6-luna": {
		Input: 0.1, Output: 0.5, CacheRead: 0.01, CacheWrite: 0.125,
		Tiers: []catalog.Tier{{Above: 272000, Input: 0.2, Output: 0.75, CacheRead: 0.02, CacheWrite: 0.25}},
	},
	"gpt-6-luna-healthcare": {
		Input: 0.1, Output: 0.5, CacheRead: 0.01, CacheWrite: 0.125,
		Tiers: []catalog.Tier{{Above: 272000, Input: 0.2, Output: 0.75, CacheRead: 0.02, CacheWrite: 0.25}},
	},
	"gpt-5.6": {
		Input: 5, Output: 30, CacheRead: 0.5, CacheWrite: 6.25,
		Tiers: []catalog.Tier{{Above: 272000, Input: 10, Output: 45, CacheRead: 1, CacheWrite: 12.5}},
	},
	"gpt-5.6-sol": {
		Input: 5, Output: 30, CacheRead: 0.5, CacheWrite: 6.25,
		Tiers: []catalog.Tier{{Above: 272000, Input: 10, Output: 45, CacheRead: 1, CacheWrite: 12.5}},
	},
	"gpt-5.6-terra": {
		Input: 2, Output: 12, CacheRead: 0.2, CacheWrite: 2.5,
		Tiers: []catalog.Tier{{Above: 272000, Input: 4, Output: 18, CacheRead: 0.4, CacheWrite: 5}},
	},
	"gpt-5.6-luna": {
		Input: 0.2, Output: 1.2, CacheRead: 0.02, CacheWrite: 0.25,
		Tiers: []catalog.Tier{{Above: 272000, Input: 0.4, Output: 1.8, CacheRead: 0.04, CacheWrite: 0.5}},
	},
	"gpt-5.5": {
		Input: 5, Output: 30, CacheRead: 0.5,
		Tiers: []catalog.Tier{{Above: 272000, Input: 10, Output: 45, CacheRead: 1}},
	},
	"gpt-5.5-pro": {
		Input: 30, Output: 180,
		Tiers: []catalog.Tier{{Above: 272000, Input: 60, Output: 270}},
	},
	"gpt-5.4": {
		Input: 2.5, Output: 15, CacheRead: 0.25,
		Tiers: []catalog.Tier{{Above: 272000, Input: 5, Output: 22.5, CacheRead: 0.5}},
	},
	"gpt-5.4-mini":             {Input: 0.75, Output: 4.5, CacheRead: 0.075},
	"gpt-5.4-nano":             {Input: 0.2, Output: 1.25, CacheRead: 0.02},
	"gpt-5.4-pro":              {Input: 30, Output: 180, Tiers: []catalog.Tier{{Above: 272000, Input: 60, Output: 270}}},
	"gpt-5.3-codex":            {Input: 1.75, Output: 14, CacheRead: 0.175},
	"gpt-5.2":                  {Input: 1.75, Output: 14, CacheRead: 0.175},
	"gpt-5.2-pro":              {Input: 21, Output: 168},
	"gpt-5.1":                  {Input: 1.25, Output: 10, CacheRead: 0.125},
	"gpt-5":                    {Input: 1.25, Output: 10, CacheRead: 0.125},
	"gpt-5-mini":               {Input: 0.25, Output: 2, CacheRead: 0.025},
	"gpt-5-nano":               {Input: 0.05, Output: 0.4, CacheRead: 0.005},
	"gpt-5-pro":                {Input: 15, Output: 120},
	"gpt-4.1":                  {Input: 2, Output: 8, CacheRead: 0.5},
	"gpt-4.1-mini":             {Input: 0.4, Output: 1.6, CacheRead: 0.1},
	"gpt-4o":                   {Input: 2.5, Output: 10, CacheRead: 1.25},
	"gpt-4o-2024-08-06":        {Input: 2.5, Output: 10, CacheRead: 1.25},
	"gpt-4o-2024-11-20":        {Input: 2.5, Output: 10, CacheRead: 1.25},
	"gpt-4o-mini":              {Input: 0.15, Output: 0.6, CacheRead: 0.075},
	"gpt-daybreak-blue-latest": {Input: 5, Output: 30, CacheRead: 0.5, CacheWrite: 6.25, Tiers: []catalog.Tier{{Above: 272000, Input: 10, Output: 45, CacheRead: 1, CacheWrite: 12.5}}},
	"gpt-daybreak-red-latest":  {Input: 12.5, Output: 75, CacheRead: 1.25, CacheWrite: 15.625},
	"gpt-image-1.5":            {Input: 5, Output: 10, CacheRead: 1.25},
	"gpt-oss-120b":             {Input: 0.15, Output: 0.6, CacheRead: 0.015},
	"gpt-oss-20b":              {Input: 0.05, Output: 0.2, CacheRead: 0.005},
}

// AgyFallbackPrice returns the bundled fallback API list price for an AGY call
// when the live catalog has no entry (or lacks a required rate component).
func AgyFallbackPrice(model string) (catalog.Price, bool) {
	raw := strings.ToLower(strings.TrimSpace(model))
	if raw == "" {
		return catalog.Price{}, false
	}
	if pr, ok := agyFallbackPrices[raw]; ok {
		return provider.AgyPriced(raw, pr), true
	}
	norm := NormalizeAgyModel(raw)
	if norm == "" {
		return catalog.Price{}, false
	}
	if pr, ok := agyFallbackPrices[norm]; ok {
		return provider.AgyPriced(norm, pr), true
	}
	if strings.HasPrefix(norm, "gemini-4-carbon-") {
		return provider.AgyPriced(norm, agyFallbackPrices["gemini-4-carbon"]), true
	}
	if strings.HasPrefix(norm, "claude-mythos-") {
		fable := "claude-fable-" + strings.TrimPrefix(norm, "claude-mythos-")
		if pr, ok := agyFallbackPrices[fable]; ok {
			return pr, true
		}
	}
	return catalog.Price{}, false
}
