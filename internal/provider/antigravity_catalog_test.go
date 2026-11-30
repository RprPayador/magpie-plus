package provider

import (
	"slices"
	"testing"
)

func TestAntigravityCatalogPrefersRemoteAuto(t *testing.T) {
	remote := &Provider{ID: "remote-magpie", Preset: RemoteMagpiePreset}
	entry := func(model, plain string) Entry {
		return Entry{ID: remote.ID + "/" + model, Model: model, Provider: remote, Plain: plain}
	}
	localAuto := Entry{ID: "auto/glm-5.3-flash", Group: "auto-glm-5-3-flash", Provider: remote}
	oldAuto := Entry{ID: "group/auto-deepseek-v4-1-flash", Group: "auto-deepseek-v4-1-flash", Provider: remote}
	available := []Entry{
		entry("qoder-cn/gfmodel", "GLM-5.3-Flash"),
		localAuto,
		entry("workbuddy/glm-5.3-flash", ""),
		entry("auto/glm-5.3-flash", ""),
		entry("workbuddy-ai/deepseek-v4.1-flash-sg", ""),
		oldAuto,
		entry("qoder-cn/dfmodel", "DeepSeek-Flash"),
		entry("qoder-cn/qmodel_latest", "Qwen4-Max"),
		entry("qoder-cn/hmodel", "HungerG"),
		entry("codex/gpt-6-luna", "GLM-5.3-Flash"),
		entry("group/claude-active", "Claude"),
		entry("workbuddy/hy4std", "Hy4"),
		entry("workbuddy/hyperbolic", ""),
	}
	shown := AntigravityCatalog(available)
	var ids, icons []string
	for _, e := range shown {
		ids = append(ids, e.ID)
		icons = append(icons, e.Icons...)
	}
	if want := []string{
		"remote-magpie/auto/glm-5.3-flash",
		oldAuto.ID,
		"remote-magpie/qoder-cn/dfmodel",
		"remote-magpie/qoder-cn/qmodel_latest",
		"remote-magpie/workbuddy/hy4std",
	}; !slices.Equal(ids, want) {
		t.Fatalf("shown %v, want %v", ids, want)
	}
	if want := []string{"zai", "deepseek-color", "deepseek-color", "qwen-color", "hunyuan-color"}; !slices.Equal(icons, want) {
		t.Fatalf("icons %v, want %v", icons, want)
	}
	if pick, ok := AntigravityPick(available[0].ID, available, shown); !ok || pick.ID != ids[0] {
		t.Fatalf("old Qoder pick: %q, %v", pick.ID, ok)
	}
	if got := AntigravityCatalog(available[:1]); len(got) != 1 || got[0].ID != available[0].ID {
		t.Fatalf("when the key only sees Qoder: %+v", got)
	}
}
