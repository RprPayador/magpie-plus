package provider

import (
	"slices"
	"testing"
	"time"
)

func TestPoolValuableAndPurePoolCounts(t *testing.T) {
	five, week := 5*time.Hour, 7*24*time.Hour
	pure := []QuotaWindow{
		{Name: "5 hours", Pool: "Gemini", Span: five, Aside: true},
		{Name: "7 days", Pool: "Gemini", Span: week, Aside: true},
		{Name: "5 hours", Pool: "Claude & GPT", Span: five, Aside: true},
		{Name: "7 days", Pool: "Claude & GPT", Span: week, Aside: true},
	}

	if !PoolValuable(pure, pure[0]) || !PoolValuable(pure, pure[1]) {
		t.Fatalf("Gemini pure pool should be valuable")
	}
	if !PoolValuable(pure, pure[2]) || !PoolValuable(pure, pure[3]) {
		t.Fatalf("Claude & GPT pure pool should be valuable")
	}

	// Gemini pure pool matches Gemini models and Antigravity Gemini roles only.
	for _, m := range []string{
		"gemini-4-neon",
		"gemini-4-neon-high",
		"gemini-4-hydrogen",
		"gemini-4-helium",
		"gemini-pro-orchestrator-neon",
		"gemini-flash-worker-agy",
		"antigravity/gemini-4-carbon-medium",
	} {
		if !pure[0].CountsIn(pure, m) {
			t.Errorf("Gemini pure pool should count %q", m)
		}
		if pure[2].CountsIn(pure, m) {
			t.Errorf("Claude & GPT pure pool should not count %q", m)
		}
	}

	// Claude & GPT pure pool matches Claude and GPT models only.
	for _, m := range []string{
		"claude-opus-5-5",
		"claude-sonnet-5-5-medium",
		"gpt-oss-120b",
		"gpt-oss-120b-medium",
		"gpt-5.5",
	} {
		if !pure[2].CountsIn(pure, m) {
			t.Errorf("Claude & GPT pure pool should count %q", m)
		}
		if pure[0].CountsIn(pure, m) {
			t.Errorf("Gemini pure pool should not count %q", m)
		}
	}

	// Unrecognized models match neither pool.
	for _, m := range []string{"", "some-other-model", "nano-banana-3"} {
		if pure[0].CountsIn(pure, m) || pure[2].CountsIn(pure, m) {
			t.Errorf("unknown model %q should not match pure pools", m)
		}
	}

	// Sibling single-model pool ("Gemini 4 Argon") claims Argon exclusively.
	withArgon := append(slices.Clone(pure), QuotaWindow{Name: "7 days", Pool: "Gemini 4 Argon", Span: week, Aside: true})
	argon := withArgon[4]
	if !PoolValuable(withArgon, argon) {
		t.Fatalf("Gemini 4 Argon pure pool should be valuable")
	}
	for _, m := range []string{"gemini-4-argon", "gemini-4-argon-high", "gemini-pro-orchestrator-argon"} {
		if !argon.CountsIn(withArgon, m) {
			t.Errorf("Gemini 4 Argon pool should count %q", m)
		}
		if withArgon[0].CountsIn(withArgon, m) {
			t.Errorf("Gemini family pool must exclude %q claimed by Gemini 4 Argon", m)
		}
	}
	if argon.CountsIn(withArgon, "gemini-4-neon") {
		t.Errorf("Gemini 4 Argon pool should not count gemini-4-neon")
	}
	if !withArgon[0].CountsIn(withArgon, "gemini-4-neon") {
		t.Errorf("Gemini family pool should still count gemini-4-neon")
	}

	// Empty pool is not a pool window at all.
	if w := (QuotaWindow{Name: "7 days", Span: week, Aside: true}); PoolValuable([]QuotaWindow{w}, w) {
		t.Errorf("empty pool should not be PoolValuable")
	}
	// Unknown non-empty pools remain non-valuable and match nothing.
	for _, name := range []string{"All", "Custom Pool", "Plan 2", "Gemini & Unknown"} {
		w := QuotaWindow{Name: "7 days", Pool: name, Span: week, Aside: true}
		ws := []QuotaWindow{w}
		if PoolValuable(ws, w) {
			t.Errorf("unknown pool %q should not be valuable", name)
		}
		if w.CountsIn(ws, "gemini-4-neon") || w.CountsIn(ws, "claude-opus-5-5") {
			t.Errorf("unknown pool %q should not count models", name)
		}
	}

	// When per-model PoolMembers exist, they keep exact precedence.
	withMembers := []QuotaWindow{
		{Name: "Gemini 3.8 Flash", Model: "gemini-3.8-flash-medium", Family: "Gemini", Pool: "Gemini"},
		{Name: "5 hours", Pool: "Gemini", Span: five, Aside: true},
	}
	if !withMembers[1].CountsIn(withMembers, "gemini-3.8-flash") {
		t.Errorf("pool with explicit members should count its member")
	}
	if withMembers[1].CountsIn(withMembers, "gemini-4-neon") {
		t.Errorf("pool with explicit members should not fall back to family matching")
	}
}

func TestGemini4HeliumPricedNames(t *testing.T) {
	for _, m := range []string{
		"gemini-4-helium",
		"gemini-4-helium-high",
		"antigravity/gemini-4-helium-medium",
		"gemini-4-helium-tiered-high",
	} {
		if got := pricedNames(m); !slices.Contains(got, "gemini-helium") {
			t.Errorf("pricedNames(%q) = %v, want gemini-helium fallback", m, got)
		}
	}
	if got := pricedNames("gemini-4-helium-2"); slices.Contains(got, "gemini-helium") {
		t.Errorf("pricedNames(%q) = %v, should not map distinct model to gemini-helium", "gemini-4-helium-2", got)
	}
}
