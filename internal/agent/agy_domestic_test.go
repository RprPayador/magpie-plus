package agent

import (
	"slices"
	"testing"
)

func TestAgyDomesticListKeepsAutoAndDropsDuplicates(t *testing.T) {
	own := Option{Value: "mine", Group: "Antigravity CLI", Direct: "Google"}
	opts := []Option{
		own,
		{Value: magpieID + "/auto/glm-5.4", Ref: "auto/glm-5.4", Group: RoutingGroups, Icon: "magpie"},
		{Value: magpieID + "/workbuddy/glm-5.4", Ref: "workbuddy/glm-5.4", Group: RoutingGroups, Icon: "magpie"},
		{Value: magpieID + "/auto/deepseek-v4.1-flash", Ref: "auto/deepseek-v4.1-flash", Group: RoutingGroups, Icon: "magpie"},
		{Value: magpieID + "/zcode/deepseek-v4.1-flash", Ref: "zcode/deepseek-v4.1-flash", Group: RoutingGroups, Icon: "magpie"},
		{Value: magpieID + "/qoder-cn/qoder-cli", Ref: "qoder-cn/qoder-cli", Group: RoutingGroups, Icon: "magpie"},
		{Value: magpieID + "/codex/gpt-6-luna", Ref: "codex/gpt-6-luna", Group: RoutingGroups, Icon: "magpie"},
	}

	got := agyDomesticList(opts)

	wantValues := []string{own.Value, magpieID + "/auto/glm-5.4", magpieID + "/auto/deepseek-v4.1-flash", magpieID + "/qoder-cn/qoder-cli"}
	if len(got) != len(wantValues) {
		t.Fatalf("got %d options, want %d: %#v", len(got), len(wantValues), got)
	}
	for _, want := range wantValues {
		if !slices.ContainsFunc(got, func(o Option) bool { return o.Value == want }) {
			t.Fatalf("missing %q in %#v", want, got)
		}
	}
	for _, o := range got {
		if o.Group == "" {
			t.Fatalf("option %#v lost its group", o)
		}
	}
	if got[1].Icon != "zai" || got[2].Icon != "deepseek-color" || got[3].Icon != "qoder" {
		t.Fatalf("icons not overridden: %#v", got)
	}
}
