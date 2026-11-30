package agent

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/tidwall/gjson"
	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
)

func TestAgyDomesticPicksAndSettingsUseTheSameRoutes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	p := provider.Provider{ID: "remote-magpie", Name: "Remote Magpie", Preset: provider.RemoteMagpiePreset, Chat: "http://127.0.0.1:1/v1", Key: "test"}
	models := []catalog.Model{
		{ID: "auto/glm-5.3-flash", Efforts: []string{"low", "high"}},
		{ID: "qoder-cn/gfmodel", Plain: "GLM-5.3-Flash"},
		{ID: "trae-cn/qwen3.8-flash"},
		{ID: "codex/gpt-6-luna"},
	}
	for _, m := range models {
		p.Models = append(p.Models, m.ID)
	}
	if err := provider.Save(p); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SaveLive(p.ID, p.Chat, models); err != nil {
		t.Fatal(err)
	}
	a, err := Find("agy")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, a.Path, `{"model":"mine","customModelsConfig":{"customModels":{"mine":{"apiProvider":"API_PROVIDER_GOOGLE_GEMINI","modelName":"gemini-3-pro"}}}}`)
	if err := a.Apply("model", "magpie/remote-magpie/qoder-cn/gfmodel:high"); err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, o := range a.Field("model").Options(a.Values()) {
		refs = append(refs, o.Value)
		if o.Ref == "remote-magpie/auto/glm-5.3-flash" && o.Icon != "zai" {
			t.Fatalf("GLM icon %q", o.Icon)
		}
	}
	selected := "magpie/remote-magpie/auto/glm-5.3-flash"
	unique := "magpie/remote-magpie/trae-cn/qwen3.8-flash"
	if want := []string{"mine", selected, unique}; !slices.Equal(refs, want) {
		t.Fatalf("picker %v, want %v", refs, want)
	}
	override := agyRead(t, filepath.Join(filepath.Dir(a.Path), agyOverride))
	if got := gjson.Get(override, "model").String(); got != selected+":high" {
		t.Fatalf("default %q, want %s:high", got, selected)
	}
	custom := gjson.Get(override, agyModels).Map()
	if len(custom) != 5 || !custom["mine"].Exists() || !custom[unique].Exists() ||
		custom[selected+":high"].Get("modelName").String() != "remote-magpie/auto/glm-5.3-flash" {
		t.Fatalf("custom models: %v", custom)
	}
}
