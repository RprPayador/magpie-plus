package provider

import (
	"slices"
	"testing"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/plugin"
)

func TestAutomaticGroupsUseVersionedQoderNames(t *testing.T) {
	qoder := PluginForTest("qoder-cn", "qoder-cn")
	qwenwork := PluginForTest("qwenwork", "qwenwork")
	qwenworkIntl := PluginForTest("qwenwork-intl", "qwenwork-intl")
	codearts := PluginForTest("codearts", "codearts")
	other := Provider{ID: "workbuddy"}
	relay := Provider{ID: "unrelated-relay"}
	entry := func(p *Provider, id, name string) Entry {
		return Entry{ID: p.ID + "/" + id, Model: id, Name: name, Provider: p}
	}
	entries := []Entry{
		entry(&qoder, "jmodel", "Step-5"),
		entry(&other, "step-5", "Step-5"),
		entry(&Provider{ID: "trae-cn"}, "step-5-preview", "Step-5"),
		entry(&Provider{ID: "trae-cn"}, "step-5-preview-max", "Step-5 (Max)"),
		entry(&qoder, "gfmodel", "GLM-5.3-Flash"),
		entry(&qoder, "gmodel_latest", "GLM-5.4"),
		entry(&qoder, "kmodel_latest", "Kimi-K3.1-Pro"),
		entry(&qoder, "mmodel", "MiniMax-M3.1-Flash"),
		entry(&qoder, "dfmodel", "DeepSeek-Flash"),
		entry(&qwenwork, "deepseek-flash", "DeepSeek-V4.1-Flash"),
		entry(&qwenworkIntl, "deepseek-flash", "DeepSeek-V4.1-Flash"),
		entry(&qwenworkIntl, "glm-5.3-flash", "GLM-5.3-Flash"),
		entry(&other, "glm-5.3-flash", "GLM-5.3-Flash"),
		entry(&other, "glm-5.4", "GLM-5.4"),
		entry(&other, "kimi-k3.1-pro", "Kimi-K3.1-Pro"),
		entry(&other, "minimax-m3.1-flash", "MiniMax-M3.1-Flash"),
		entry(&other, "deepseek-v4.1-flash", "DeepSeek-V4.1-Flash"),
		entry(&codearts, "deepseek-v4.1-flash-1017", "DeepSeek-V4.1-Flash-1017"),
		entry(&relay, "gfmodel", "GLM-5.3-Flash"),
	}
	entries[4].Default, entries[4].Name = entries[4].Name, "My custom label"
	want := map[string][]string{
		"auto/step-5":              {"qoder-cn/jmodel", "workbuddy/step-5"},
		"auto/deepseek-v4.1-flash": {"qoder-cn/dfmodel", "qwenwork/deepseek-flash", "qwenwork-intl/deepseek-flash", "workbuddy/deepseek-v4.1-flash", "codearts/deepseek-v4.1-flash-1017"},
		"auto/glm-5.3-flash":       {"qoder-cn/gfmodel", "qwenwork-intl/glm-5.3-flash", "workbuddy/glm-5.3-flash"},
		"auto/glm-5.4":             {"qoder-cn/gmodel_latest", "workbuddy/glm-5.4"},
		"auto/kimi-k3.1-pro":       {"qoder-cn/kmodel_latest", "workbuddy/kimi-k3.1-pro"},
		"auto/minimax-m3.1-flash":  {"qoder-cn/mmodel", "workbuddy/minimax-m3.1-flash"},
	}
	got := autoGroups(entries, nil)
	for _, g := range got {
		if !slices.Equal(g.Members, want[g.Ref()]) {
			t.Errorf("%s: members %v, want %v", g.Ref(), g.Members, want[g.Ref()])
		}
	}
	if len(got) != len(want) {
		t.Fatalf("got %d groups, want %d", len(got), len(want))
	}
	same := map[string]string{"qoder-cn/gmodel_latest": "glm-5.3-flash"}
	got = autoGroups(entries, same)
	i := slices.IndexFunc(got, func(g Group) bool { return g.Ref() == "auto/glm-5.3-flash" })
	if i < 0 || slices.Contains(got[i].Members, "qoder-cn/gmodel_latest") {
		t.Fatal("explicit Same as did not win; only the first route per provider should be used")
	}
	if slices.ContainsFunc(got, func(g Group) bool { return g.Ref() == "auto/glm-5.4" }) || len(same) != 1 {
		t.Fatalf("the inferred aliases overrode or changed Same as: %v", same)
	}
}

func TestRemoteModelGroupKeysKeepRoutesDistinct(t *testing.T) {
	remote := Provider{ID: "remote-magpie", Preset: RemoteMagpiePreset}
	for _, c := range []struct{ id, name, same, want string }{
		{"auto/glm-5.4", "GLM-5.4", "", "glm-5-4"},
		{"group/auto-glm-5-4", "GLM-5.4", "", "glm-5-4"},
		{"qoder-cn/gmodel_latest", "GLM-5.4 · Qoder CN", "", "glm-5-4"},
		{"qoder-cn/gmodel_latest", "GLM-5.5", "", "glm-5-5"},
		{"relay/qoder-cn/gfmodel", "GLM-5.3-Flash", "", "glm-5-3-flash"},
		{"qoder-cn/gfmodel", "GLM-5.3-Flash", "glm-5.4", "glm-5-4"},
		{"qoder-cn/dfmodel", "DeepSeek-Flash", "", "deepseek-v4-1-flash"},
		{"qoder-cn/jmodel", "Step-5", "", "step-5"},
		{"qoder-cn/hmodel", "HungerG", "", "hunyuan-h"},
		{"qoder/jmodel", "Step-6", "", "step-6"},
		{"qoder/qfmodel", "Qwen3.8-Flash", "", "qwen3-8-flash"},
		{"trae-cn/step-5-preview", "Step-5", "", "step-5-preview"},
		{"trae-cn/step-5-preview-max", "Step-5 (Max)", "", "step-5-preview-max"},
		{"qwenwork/deepseek-flash", "DeepSeek-V4.1-Flash", "", "deepseek-v4-1-flash"},
		{"qwenwork/deepseek-flash", "DeepSeek-V4.2-Flash", "", "deepseek-flash"},
		{"qwenwork-intl/deepseek-flash", "DeepSeek-V4.1-Flash", "", "deepseek-v4-1-flash"},
		{"workbuddy/hy4std", "Hy4", "", "hy4"},
		{"workbuddy/hy4flash-free", "Hy4 flash", "", "hy4-flash"},
		{"auto/hy4flash", "Hy4 flash", "", "hy4-flash"},
		{"workbuddy/auto", "Auto", "", ""},
		{"workbuddy/gfmodel", "GLM-5.3-Flash", "", "gfmodel"},
		{"workbuddy-ai/deepseek-v4.1-flash-sg", "DeepSeek V4.1 Flash", "", "deepseek-v4-1-flash"},
		{"group/glm-5-4", "GLM-5.4", "", ""},
		{"raccoon/sn-glm-5-3", "GLM-5.3", "", "glm-5-3"},
		{"raccoon/sn-glm-5-3-flash", "GLM-5.3-Flash", "", "glm-5-3-flash"},
		{"raccoon/sn-kimi-k3-1-pro", "Kimi-K3.1-Pro", "", "kimi-k3-1-pro"},
		{"raccoon/sn-qwen4-max", "Qwen4-Max", "", "qwen4-max"},
		{"raccoon/sn-deepseek-v4-1-flash-1017", "DeepSeek-V4.1-Flash-1017", "", "deepseek-v4-1-flash"},
		{"codearts/deepseek-v4.1-flash-1017", "DeepSeek-V4.1-Flash-1017", "", "deepseek-v4-1-flash"},
		{"other/deepseek-v4.1-flash-1017", "DeepSeek-V4.1-Flash-1017", "", "deepseek-v4-1-flash-1017"},
	} {
		if got := ModelGroupKey(remote, c.id, c.name, c.same, ""); got != c.want {
			t.Errorf("%s (%s): key %q, want %q", c.id, c.name, got, c.want)
		}
	}
}

func TestRemoteModelGroupUsesUpstreamIdentity(t *testing.T) {
	remote := Provider{ID: "relay", Preset: RemoteMagpiePreset}
	const route = "trae-cn/DeepSeek-V4-Pro-Official"
	const upstream = "deepseek-v4-pro"
	if key := ModelGroupKey(remote, route, "DeepSeek-V4-Pro", "", upstream); key != upstream {
		t.Fatalf("relayed model key = %q, want %q", key, upstream)
	}
	if key := ModelGroupKey(remote, route, "DeepSeek-V4-Pro", "deepseek-v4.1-flash", upstream); key != "deepseek-v4-1-flash" {
		t.Fatalf("local Same as lost to the remote model key: %q", key)
	}
	if key := ModelGroupKey(Provider{ID: "trae-cn"}, route, "DeepSeek-V4-Pro", "", upstream); key == upstream {
		t.Fatalf("a non-Magpie provider set the relayed model key: %q", key)
	}
	entries := []Entry{{ID: "relay/" + route, Provider: &remote, Model: route, UpstreamModelKey: upstream}}
	if got := modelIDsIn(entries, nil)[entries[0].ID]; got != upstream {
		t.Fatalf("automatic groups did not retain the remote model key: %q", got)
	}
}

func TestQwenWorkSlotsUseOnlyPublishedModelNames(t *testing.T) {
	for _, tt := range []struct {
		id, name, want string
	}{
		{"qwork-auto", "Standard｜Qwen3.8-Flash", "qwen3-8-flash"},
		{"qwork-advanced", "Qwen4-Max", "qwen4-max"},
		{"qwork-auto", "Standard", "qwork-auto"},
	} {
		p := PluginForTest("qwenwork-intl", "qwenwork-intl")
		if got := ModelGroupKey(p, tt.id, tt.name, "", ""); got != mergeName(tt.want) && tt.want != "" || got != "" && tt.want == "" {
			t.Errorf("%s (%s) = %q, want %q", tt.id, tt.name, got, tt.want)
		}
	}
}

func TestRemoteModelFactsRecoverUnnamedQoderSlots(t *testing.T) {
	remote := Provider{ID: "remote-magpie", Preset: RemoteMagpiePreset}
	input := []catalog.Model{
		{ID: "qoder-cn/gfmodel", Name: "qoder-cn/gfmodel"},
		{ID: "qoder-cn/gmodel_latest", Name: "qoder-cn/gmodel_latest"},
		{ID: "qoder/dmodel", Name: "DeepSeek-V4-Pro"},
		{ID: "workbuddy/glm-5.3", Name: "GLM-5.3"},
	}
	got := remoteModelFacts(remote, input)
	if got[0].Name != "GLM-5.3-Flash" || got[0].UpstreamModelKey != "glm-5-3-flash" || got[0].ByIcon != "qoder" {
		t.Fatalf("gfmodel was not identified: %+v", got[0])
	}
	if got[1].Name != "qoder-cn/gmodel_latest" || got[1].UpstreamModelKey != "" {
		t.Fatalf("moving alias was assigned an old model identity: %+v", got[1])
	}
	if got[2].Name != "DeepSeek-V4-Pro" || got[2].UpstreamModelKey != "deepseek-v4-pro" || got[3].Name != "GLM-5.3" {
		t.Fatalf("published names or other suppliers changed: %+v", got)
	}
	if input[0].Name != "qoder-cn/gfmodel" {
		t.Fatal("the cached model list was changed in place")
	}
}

func TestQoderMovingAliasesUseThePublishedCatalog(t *testing.T) {
	for _, tc := range []struct{ id, name, want string }{
		{"qmodel_latest", "Qwen3.7-Max", "qwen3-7-max"},
		{"qmodel_latest", "Qwen4-Max", "qwen4-max"},
		{"kmodel_latest", "Kimi-K3", "kimi-k3"},
		{"mmodel", "MiniMax-M3", "minimax-m3"},
		{"gmodel_latest", "GLM-5.4", "glm-5-4"},
	} {
		p := PluginForTest("qoder", "qoder")
		p.Account.plugin.Models = []plugin.Model{{ID: tc.id, Name: tc.name}}
		if got := PublishedQoderName(p, tc.id); got != tc.name {
			t.Errorf("PublishedQoderName(%s) = %q, want %q", tc.id, got, tc.name)
		}
		if got := ModelGroupKey(p, tc.id, PublishedQoderName(p, tc.id), "", ""); got != tc.want {
			t.Errorf("%s (%s) key = %q, want %q", tc.id, tc.name, got, tc.want)
		}
	}
}

func TestRemoteModelFactsKeepTheServingMagpieIdentity(t *testing.T) {
	remote := Provider{ID: "remote-magpie", Preset: RemoteMagpiePreset}
	input := []catalog.Model{{
		ID: "qoder-cn/qmodel_latest", Name: "Qwen4-Max", UpstreamModelKey: "qwen4-max",
	}}
	got := remoteModelFacts(remote, input)
	if got[0].Name != input[0].Name || got[0].UpstreamModelKey != input[0].UpstreamModelKey {
		t.Fatalf("remote fingerprint changed: %+v", got[0])
	}
}

func TestAutomaticGroupsLeavePreviewRoutesOut(t *testing.T) {
	qoder := PluginForTest("qoder-cn", "qoder-cn")
	other := Provider{ID: "workbuddy"}
	entries := []Entry{
		{ID: "qoder-cn/jmodel", Model: "jmodel", Name: "Step-5-Preview", Provider: &qoder},
		{ID: "workbuddy/step-5", Model: "step-5", Name: "Step-5", Provider: &other},
		{ID: "qoder-cn/gfmodel", Model: "gfmodel", Name: "GLM-5.3-Flash", Provider: &qoder},
		{ID: "workbuddy/glm-5.3-flash", Model: "glm-5.3-flash", Name: "GLM-5.3-Flash", Provider: &other},
	}
	got := autoGroups(entries, nil)
	if len(got) != 1 || got[0].ID != "auto-glm-5-3-flash" {
		t.Fatalf("preview entered an automatic group: %+v", got)
	}
}

func TestFreeSuffixRequiresAKnownModel(t *testing.T) {
	unprefixedHome(t)
	zen := Provider{ID: "opencode-zen-free"}
	if got := ModelGroupKey(zen, "kimi-k3.1-pro-free", "", "", ""); got != "kimi-k3-1-pro" {
		t.Fatalf("catalog-confirmed free route = %q", got)
	}
	for _, id := range []string{"deepseek-secret-11-free", "mimo-secret-11-free", "hy4-secret-11-free", "kimi-k3.1-pro-20260901-free"} {
		if got := ModelGroupKey(zen, id, "", "", ""); got != catalog.SameModel(id) {
			t.Errorf("unpublished %q folded into %q", id, got)
		}
	}
	if got := ModelGroupKey(zen, "mimo-secret-11-free", "", "mimo-secret-11", ""); got != "mimo-secret-11" {
		t.Fatalf("explicit alias = %q", got)
	}
}

func TestCanonicalProviderPath(t *testing.T) {
	for raw, want := range map[string]ProviderPath{
		"raccoon":                    {Provider: "raccoon"},
		"auto:raccoon":               {ViaAuto: true, Provider: "raccoon"},
		"remote-magpie:auto:raccoon": {Relay: "remote-magpie", ViaAuto: true, Provider: "raccoon"},
		"remote-magpie/raccoon":      {Relay: "remote-magpie", Provider: "raccoon"},
		"remote-magpie/auto/glm-5.4": {Relay: "remote-magpie", ViaAuto: true},
	} {
		if got := CanonicalProviderPath(raw); got != want {
			t.Errorf("%q = %+v, want %+v", raw, got, want)
		}
	}
}
