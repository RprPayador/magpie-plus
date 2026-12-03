package provider

import (
	"testing"

	"github.com/yetone/magpie/internal/filememo"
)

func remoteLeaf(id, model string) Entry {
	return Entry{ID: id, Model: model, Name: model, Provider: &Provider{ID: "rem", Preset: RemoteMagpiePreset}}
}

func localLeaf(id, model string) Entry {
	return Entry{ID: id, Model: model, Name: model, Provider: &Provider{ID: id[:1]}}
}

func TestAutoGroupsKeepRemoteRoutingLeaves(t *testing.T) {
	remote := remoteLeaf("rem/auto/glm-5.4", "auto/glm-5.4")
	remoteCustom := remoteLeaf("rem/group/mine", "group/mine")
	entries := []Entry{remote, remoteCustom, localLeaf("z/GLM-5.4", "GLM-5.4")}
	groups := autoGroupsOf(entries, nil, 2)
	if len(groups) != 0 {
		t.Fatalf("remote routing leaves made local groups: %+v", groups)
	}
	if groups := autoGroupsOf(entries, nil, 1); len(groups) != 1 || groups[0].Members[0] != "z/GLM-5.4" {
		t.Fatalf("groups of one should keep only the direct model: %+v", groups)
	}
}

func TestRemoteRoutingLeafStaysInCatalogAndStandsIn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	defer Hold()()
	defer filememo.Hold()()
	remote := Provider{ID: "rem", Name: "Remote", Preset: RemoteMagpiePreset, Key: "k", Chat: "http://127.0.0.1:1/v1", Models: []string{"auto/glm-5.4", "group/mine"}}
	if err := Save(remote); err != nil {
		t.Fatal(err)
	}
	if err := Save(Provider{ID: "z", Name: "Z", Key: "k", Chat: "http://127.0.0.1:1/v1", Models: []string{"GLM-5.4"}, Off: true}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"rem/auto/glm-5.4", "rem/group/mine"} {
		found := false
		for _, entry := range Catalog() {
			found = found || entry.ID == id
		}
		if !found {
			t.Fatalf("remote route %q left the catalog", id)
		}
	}
	for _, group := range Groups() {
		if group.Auto {
			t.Fatalf("remote route made a local auto group: %+v", group)
		}
	}
	// Disabling found groups leaves the remote leaf available to the
	// stand-in that keeps an existing agent configuration working.
	if err := SetAutoGroups(false); err != nil {
		t.Fatal(err)
	}
	if got, ok := AutoStandIn("group/auto-glm-5-4"); !ok || got != remote.ID+"/auto/glm-5.4" {
		t.Fatalf("remote auto stand-in = %q, %v", got, ok)
	}
}

func TestAutoGroupsMergeDirectRemoteModels(t *testing.T) {
	entries := []Entry{
		remoteLeaf("rem/qoder-cn/gmodel_latest", "qoder-cn/gmodel_latest"),
		localLeaf("z/GLM-5.4", "GLM-5.4"),
	}
	same := map[string]string{"rem/qoder-cn/gmodel_latest": "glm-5.4"}
	groups := autoGroupsOf(entries, same, 2)
	if len(groups) != 1 || groups[0].ID != "auto-glm-5-4" || len(groups[0].Members) != 2 {
		t.Fatalf("direct remote models did not merge: %+v", groups)
	}
}

func TestAutoGroupsMergeTwoLocalProviders(t *testing.T) {
	entries := []Entry{
		{ID: "a/model", Model: "model", Name: "Model", Provider: &Provider{ID: "a"}},
		{ID: "b/model", Model: "model", Name: "Model", Provider: &Provider{ID: "b"}},
	}
	groups := autoGroupsOf(entries, nil, 2)
	if len(groups) != 1 || groups[0].ID != "auto-model" || len(groups[0].Members) != 2 {
		t.Fatalf("local providers did not merge: %+v", groups)
	}
}

func TestRemoteGroupRouteRequiresRoutePrefix(t *testing.T) {
	for model, want := range map[string]bool{
		"auto/glm-5.4": true, "group/mine": true,
		"qoder-cn/gmodel_latest": false, "automobile/model": false,
	} {
		if got := remoteGroupRoute(model); got != want {
			t.Errorf("remoteGroupRoute(%q) = %v, want %v", model, got, want)
		}
	}
}
