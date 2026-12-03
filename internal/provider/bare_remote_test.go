package provider

import "testing"

func TestBareEntriesKeepRemoteRoutingLeavesOutOfAliases(t *testing.T) {
	remote := &Provider{ID: "remote-magpie", Preset: RemoteMagpiePreset}
	shown := []Entry{
		{ID: "remote-magpie/auto/glm-5.4", Model: "auto/glm-5.4", Provider: remote},
		{ID: "remote-magpie/group/mine", Model: "group/mine", Provider: remote},
		{ID: "remote-magpie/workbuddy/glm-5.4", Model: "workbuddy/glm-5.4", Provider: remote},
		{ID: "remote-magpie/glm-5.4", Model: "glm-5.4", Provider: remote},
	}
	for _, bare := range BareEntries(shown) {
		if bare.ID == "auto/glm-5.4" || bare.ID == "group/mine" {
			t.Fatalf("remote routing leaf listed again as %q", bare.ID)
		}
	}
}
