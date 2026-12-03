package gui

import (
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

func TestSavedAutoGroupUsesVisibleModelKeys(t *testing.T) {
	entry := provider.Entry{ID: "auto/glm-5.4", Group: "auto-glm-5-4", Named: true}
	group := provider.Group{Members: []string{"workbuddy/glm-5.4", "qoder-cn/gmodel_latest"}}
	for _, tc := range []struct {
		name string
		keys map[string]string
		want string
	}{
		{"unlisted member", map[string]string{"workbuddy/glm-5.4": "glm-5-4"}, "glm-5-4"},
		{"visible member of another model", map[string]string{"workbuddy/glm-5.4": "glm-5-4", "qoder-cn/gmodel_latest": "glm-5-5"}, ""},
		{"visible member of unknown identity", map[string]string{"workbuddy/glm-5.4": "glm-5-4", "qoder-cn/gmodel_latest": ""}, "glm-5-4"},
		{"no visible members", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := gatewayModelGroupKey(entry, group, tc.keys); got != tc.want {
				t.Errorf("model key = %q, want %q", got, tc.want)
			}
		})
	}
}
