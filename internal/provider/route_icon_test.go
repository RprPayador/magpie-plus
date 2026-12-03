package provider

import "testing"

func TestRemoteModelRouteIcon(t *testing.T) {
	remote := Provider{Preset: RemoteMagpiePreset, Icon: "magpie"}
	for _, tt := range []struct {
		id, upstream, want string
	}{
		{"office/auto/glm-5.4", "qoder", "magpie"},
		{"office/group/fast", "", "magpie"},
		{"office/other/qoder-cn/gmodel_latest", "", "qoder"},
		{"office/workbuddy-ai/vendor/glm-5.4", "generic", "workbuddy-color"},
		{"office/qoder-cn/gmodel_latest", "trae", "trae"},
		{"office/team-7/vendor/model", "qoder", "qoder"},
		{"office/qwenwork/deepseek-flash", "file:remote.png", "qwenwork"},
		{"office/qwenwork/deepseek-flash", "qoder", "qwenwork"},
		{"office/qwenwork-intl/kimi-k3.1-pro", "file:remote.png", "qwenwork"},
		{"office/qoder-cn/vendor/grouped", "magpie", "magpie"},
		{"office/team-7/model", "../qoder", "generic"},
		{"bare-model", "", "generic"},
	} {
		if got := remote.RouteIcon(tt.id, tt.upstream); got != tt.want {
			t.Errorf("RouteIcon(%q, %q) = %q, want %q", tt.id, tt.upstream, got, tt.want)
		}
	}
	local := Provider{Icon: "qoder"}
	if got := local.RouteIcon("glm-5.4", "zai"); got != "qoder" {
		t.Errorf("local supplier icon = %q, want qoder", got)
	}
	if got := (Entry{Group: "auto-glm-5.4"}).RouteIcon(); got != "magpie" {
		t.Errorf("routing group icon = %q, want magpie", got)
	}
}
