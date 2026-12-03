package usage

import (
	"testing"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
)

func TestRequestModelTreePicksOneSupplierOrTheWholeModel(t *testing.T) {
	const key = "glm-5-3-flash"
	const remote = "qoder-cn/gfmodel"
	c := &RequestModelCatalog{
		providers: map[string]provider.Provider{
			"office": {ID: "office", Preset: provider.RemoteMagpiePreset},
			"zhipu":  {ID: "zhipu", Icon: "zhipu-color"},
		},
		lists: map[string]func() map[string]catalog.Model{
			"office": func() map[string]catalog.Model {
				return map[string]catalog.Model{remote: {ID: remote, Name: "GLM-5.3-Flash", UpstreamModelKey: key, ByIcon: "qoder"}}
			},
		},
	}
	if got, _, icon := c.Face("office", remote); got != key || icon != "qoder" {
		t.Fatalf("remote face = %q, %q", got, icon)
	}
	one := Record{Provider: "office", Model: remote}
	two := Record{Provider: "zhipu", Model: "glm-5.3-flash"}
	other := Record{Provider: "zhipu", Model: "glm-5.4"}
	parent := Filter{ModelKey: key, modelCatalog: c}
	if !parent.keeps(one) || !parent.keeps(two) || parent.keeps(other) {
		t.Fatal("parent did not filter by model identity")
	}
	leaf := Filter{}.WithModelTreePick("", "office", remote)
	if !leaf.keeps(one) || leaf.keeps(two) || !leaf.Without("model").keeps(two) {
		t.Fatal("leaf did not filter by exact route")
	}
}
