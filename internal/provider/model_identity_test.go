package provider

import (
	"slices"
	"testing"
)

func TestAutomaticGroupsUseVersionedQoderNames(t *testing.T) {
	qoder := PluginForTest("qoder-cn", "qoder-cn")
	qwenwork := PluginForTest("qwenwork", "qwenwork")
	other := Provider{ID: "workbuddy"}
	relay := Provider{ID: "unrelated-relay"}
	entry := func(p *Provider, id, name string) Entry {
		return Entry{ID: p.ID + "/" + id, Model: id, Name: name, Provider: p}
	}
	entries := []Entry{
		entry(&qoder, "gfmodel", "GLM-5.3-Flash"),
		entry(&qoder, "gmodel_latest", "GLM-5.4"),
		entry(&qoder, "kmodel_latest", "Kimi-K3.1-Pro"),
		entry(&qoder, "mmodel", "MiniMax-M3.1-Flash"),
		entry(&qoder, "dfmodel", "DeepSeek-Flash"),
		entry(&qwenwork, "deepseek-flash", "DeepSeek-V4.1-Flash"),
		entry(&other, "glm-5.3-flash", "GLM-5.3-Flash"),
		entry(&other, "glm-5.4", "GLM-5.4"),
		entry(&other, "kimi-k3.1-pro", "Kimi-K3.1-Pro"),
		entry(&other, "minimax-m3.1-flash", "MiniMax-M3.1-Flash"),
		entry(&other, "deepseek-v4.1-flash", "DeepSeek-V4.1-Flash"),
		entry(&relay, "gfmodel", "GLM-5.3-Flash"),
	}
	entries[0].Default, entries[0].Name = entries[0].Name, "My custom label"
	want := map[string][]string{
		"auto/deepseek-v4.1-flash": {"qoder-cn/dfmodel", "qwenwork/deepseek-flash", "workbuddy/deepseek-v4.1-flash"},
		"auto/glm-5.3-flash":       {"qoder-cn/gfmodel", "workbuddy/glm-5.3-flash"},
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
		{"qwenwork/deepseek-flash", "DeepSeek-V4.1-Flash", "", "deepseek-v4-1-flash"},
		{"qwenwork/deepseek-flash", "DeepSeek-V4.2-Flash", "", "deepseek-flash"},
		{"workbuddy/hy4std", "Hy4", "", "hy4"},
		{"workbuddy/hy4flash-free", "Hy4 flash", "", "hy4-flash"},
		{"auto/hy4flash", "Hy4 flash", "", "hy4-flash"},
		{"workbuddy/auto", "Auto", "", ""},
		{"workbuddy/gfmodel", "GLM-5.3-Flash", "", "gfmodel"},
		{"workbuddy-ai/deepseek-v4.1-flash-sg", "DeepSeek V4.1 Flash", "", "deepseek-v4-1-flash"},
		{"group/glm-5-4", "GLM-5.4", "", ""},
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
