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

func TestUnifiedModelsMergesDeepSeekFlash1017AndAliases(t *testing.T) {
	c := &RequestModelCatalog{
		providers: map[string]provider.Provider{
			"deepseek": {ID: "deepseek"},
			"codearts": {ID: "codearts"},
			"raccoon":  {ID: "raccoon"},
			"qwenwork": {ID: "qwenwork"},
			"qoder-cn": {ID: "qoder-cn"},
		},
		lists: map[string]func() map[string]catalog.Model{
			"qoder-cn": func() map[string]catalog.Model {
				return map[string]catalog.Model{"dfmodel": {ID: "dfmodel", Name: "DeepSeek-Flash"}}
			},
		},
	}
	rows := []Row{
		{Record: Record{Provider: "deepseek", Model: "deepseek-v4.1-flash", Input: 100}},
		{Record: Record{Provider: "codearts", Model: "deepseek-v4.1-flash-1017", Input: 200}},
		{Record: Record{Provider: "raccoon", Model: "sn-deepseek-v4-1-flash-1017", Input: 300}},
		{Record: Record{Provider: "qwenwork", Model: "deepseek-flash", Input: 400}},
		{Record: Record{Provider: "qoder-cn", Model: "dfmodel", Input: 500}},
		{Record: Record{Provider: "deepseek", Model: "deepseek-v4.1", Input: 50}},
	}
	f := Filter{UnifiedModels: true, modelCatalog: c}
	by := f.keyer().breakdown(rows, "model")
	if len(by) != 2 {
		t.Fatalf("expected 2 grouped models, got %d: %+v", len(by), by)
	}
	if by[0].ID != "deepseek-v4-1-flash" || by[0].Input != 1500 || by[0].Calls != 5 {
		t.Fatalf("expected merged deepseek-v4-1-flash with 1500 input / 5 calls, got %+v", by[0])
	}
	if by[1].ID != "deepseek-v4-1" || by[1].Input != 50 {
		t.Fatalf("expected separate deepseek-v4-1, got %+v", by[1])
	}
}
