package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/yetone/magpie/internal/plugin"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/settings"
)

func TestRemoteMagpieListPublishesQoderModelIdentity(t *testing.T) {
	fresh(t)
	const spec = "opencode-qwenwork-global-auth"
	if err := os.MkdirAll(settings.Dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, value any) {
		t.Helper()
		b, _ := json.Marshal(value)
		if err := os.WriteFile(filepath.Join(settings.Dir(), name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("plugins.json", map[string]any{"plugins": []map[string]any{{"spec": spec}}})
	write("plugin-auth.json", map[string]any{
		"qoder-cn":      map[string]any{"type": "oauth"},
		"qwenwork-intl": map[string]any{"type": "oauth"},
	})
	plugin.UseCached([]plugin.Provider{
		{ID: "qoder-cn", Spec: spec, Name: "Qoder CN", Models: []plugin.Model{
			{ID: "gmodel_latest", Name: "GLM-5.4", NPM: "@ai-sdk/openai-compatible"},
		}},
		{ID: "qwenwork-intl", Spec: spec, Name: "QwenWork Global", Models: []plugin.Model{
			{ID: "qwork-auto", Name: "Standard｜Qwen3.8-Flash", NPM: "@ai-sdk/openai-compatible"},
		}},
	})
	t.Cleanup(func() { plugin.UseCached(nil) })
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/v1/models", nil)
	req.Header.Set("User-Agent", "magpie")
	req.Header.Set(provider.DrawersHeader, "1")
	New().Handler().ServeHTTP(rec, req)
	var answer struct {
		Data []struct {
			ID    string `json:"id"`
			Name  string `json:"display_name"`
			By    string `json:"magpie_by"`
			Icon  string `json:"magpie_provider_icon"`
			Model string `json:"magpie_model_key"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	got := map[string]struct {
		Name, By, Icon, Model string
	}{}
	for _, m := range answer.Data {
		got[m.ID] = struct{ Name, By, Icon, Model string }{m.Name, m.By, m.Icon, m.Model}
	}
	if want := (struct{ Name, By, Icon, Model string }{"GLM-5.4", "Qoder CN", "qoder", "glm-5-4"}); got["qoder-cn/gmodel_latest"] != want {
		t.Errorf("Qoder's route = %+v, want %+v", got["qoder-cn/gmodel_latest"], want)
	}
	if want := (struct{ Name, By, Icon, Model string }{"Standard｜Qwen3.8-Flash", "QwenWork Global", "qwenwork", "qwen3-8-flash"}); got["qwenwork-intl/qwork-auto"] != want {
		t.Errorf("QwenWork's own route = %+v, want %+v", got["qwenwork-intl/qwork-auto"], want)
	}
}
