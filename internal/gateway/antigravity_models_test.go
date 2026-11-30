package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
)

// Antigravity's app reads /v1/models by id alone and gives a model its
// catalog doesn't know a window of 200K tokens (YujunT46308 on X); its
// models.listSource catalog takes one per model. magpie's, at
// /v1/models?format=antigravity, is {"list": [...]} in the app's own
// fields, the models the key may use, each with its window and name.
func TestAntigravityCatalog(t *testing.T) {
	t.Cleanup(provider.AntigravityBuiltinForTest()) // the retired built-in route
	setup(t, provider.Anthropic, &fake{})
	if err := provider.Save(provider.Provider{ID: "ds", Name: "DS", Key: "k", Chat: "http://127.0.0.1:1/v1", Models: []string{"deepseek-v4.1-flash", "deepseek-v4-pro", "claude-sonnet-5"}}); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SaveLive("ds", "http://127.0.0.1:1/v1", []catalog.Model{{ID: "deepseek-v4.1-flash", Context: 1048576, Output: 65536, Images: true, Efforts: []string{"low", "high"}}, {ID: "deepseek-v4-pro"}, {ID: "claude-sonnet-5"}}); err != nil {
		t.Fatal(err)
	}
	get := func(path, agent string) []byte {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer "+TokenFor(agent))
		rec := httptest.NewRecorder()
		New().Handler().ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		return rec.Body.Bytes()
	}
	var got struct {
		List []map[string]any `json:"list"`
	}
	body := get("/v1/models?format="+AntigravityFormat, "antigravity")
	if err := json.Unmarshal(body, &got); err != nil || got.List == nil {
		t.Fatalf("not the app's catalog: %s", body)
	}
	by := map[string]map[string]any{}
	var ids []string
	for _, m := range got.List {
		id, _ := m["modelId"].(string)
		by[id] = m
		ids = append(ids, id)
	}
	if by["ds/claude-sonnet-5"] != nil {
		t.Errorf("foreign model in the app's catalog: %s", body)
	}
	// a model with levels is listed once a level, named as the app's
	// picker gathers into one row with an effort menu
	if by["ds/deepseek-v4.1-flash"] != nil {
		t.Errorf("ds/deepseek-v4.1-flash listed without a level: %s", body)
	}
	big := by["ds/deepseek-v4.1-flash:high"]
	if big == nil || by["ds/deepseek-v4.1-flash:low"] == nil {
		t.Fatalf("ds/deepseek-v4.1-flash's levels not listed: %s", body)
	}
	low, _ := by["ds/deepseek-v4.1-flash:low"]["displayName"].(string)
	high, _ := big["displayName"].(string)
	name, ok := strings.CutSuffix(high, " (High)")
	if !ok || low != name+" (Low)" {
		t.Errorf("ds/deepseek-v4.1-flash's levels named %q and %q", low, high)
	}
	if big["maxTokens"] != float64(1048576) || big["maxOutputTokens"] != float64(65536) {
		t.Errorf("ds/deepseek-v4.1-flash's window: %v", big)
	}
	if big["supportsImages"] != true || big["supportsThinking"] != true {
		t.Errorf("ds/deepseek-v4.1-flash's abilities: %v", big)
	}
	if n, _ := big["displayName"].(string); n == "" {
		t.Errorf("ds/deepseek-v4.1-flash has no name: %v", big)
	}
	// a window magpie doesn't know is left to the app's default
	if p := by["ds/deepseek-v4-pro"]; p == nil {
		t.Fatalf("ds/deepseek-v4-pro not listed: %s", body)
	} else if _, ok := p["maxTokens"]; ok {
		t.Errorf("ds/deepseek-v4-pro given a window: %v", p)
	}
	// the same models as the plain list asked with the key
	var plain struct {
		Data []struct{ ID string } `json:"data"`
	}
	json.Unmarshal(get("/v1/models", "antigravity"), &plain)
	var want []string
	for _, d := range plain.Data {
		if d.ID == "ds/deepseek-v4.1-flash" {
			want = append(want, "ds/deepseek-v4.1-flash:high", "ds/deepseek-v4.1-flash:low")
			continue
		}
		want = append(want, d.ID)
	}
	slices.Sort(ids)
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Errorf("catalog %v, list %v", ids, want)
	}
	if !strings.Contains(string(get("/v1/models", "pi")), "ds/claude-sonnet-5") {
		t.Error("another agent lost its Claude model")
	}
}

// Antigravity's picker (2.29.0) gathers "<name> (Low)", "(Medium)",
// "(High)", "(XHigh)", "(Max)" into one row with an effort menu; a
// level it has no word for is left out, and a model with one level left
// is listed once, as a menu of one is no choice (YujunT46308 on X).
func TestAntigravityLevels(t *testing.T) {
	t.Cleanup(provider.AntigravityBuiltinForTest()) // the retired built-in route
	for _, c := range []struct {
		in, want []string
	}{
		{[]string{"high", "low"}, []string{"low", "high"}},
		{[]string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}, []string{"low", "medium", "high", "xhigh", "max"}},
		{[]string{"minimal", "high"}, nil},
		{[]string{"high"}, nil},
		{nil, nil},
	} {
		if got := antigravityLevels(c.in); !slices.Equal(got, c.want) {
			t.Errorf("antigravityLevels(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

// The model the app starts on is listed as its catalog lists it: at the
// level asked, fitted to the model's, else at medium, as the app's own
// picker starts one, else its weakest; a model with no levels as it is.
func TestAntigravityModelStartsOnALevel(t *testing.T) {
	t.Cleanup(provider.AntigravityBuiltinForTest()) // the retired built-in route
	setup(t, provider.Anthropic, &fake{})
	if err := provider.Save(provider.Provider{ID: "ds", Name: "DS", Key: "k", Chat: "http://127.0.0.1:1/v1", Models: []string{"glm-5.4", "glm-5.3-flash", "deepseek-v4-pro"}}); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SaveLive("ds", "http://127.0.0.1:1/v1", []catalog.Model{{ID: "glm-5.4", Efforts: []string{"low", "medium", "high"}}, {ID: "glm-5.3-flash", Efforts: []string{"low", "high"}}, {ID: "deepseek-v4-pro"}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ ref, want, got string }{
		{"ds/glm-5.4", "", "ds/glm-5.4:medium"},
		{"ds/glm-5.4", "high", "ds/glm-5.4:high"},
		{"ds/glm-5.4", "xhigh", "ds/glm-5.4:high"},
		{"ds/glm-5.3-flash", "", "ds/glm-5.3-flash:low"},
		{"ds/glm-5.3-flash", "medium", "ds/glm-5.3-flash:high"},
		{"ds/deepseek-v4-pro", "high", "ds/deepseek-v4-pro"},
		{"ds/gone", "high", "ds/gone"},
	} {
		if got := AntigravityModel(c.ref, c.want); got != c.got {
			t.Errorf("AntigravityModel(%q, %q) = %q, want %q", c.ref, c.want, got, c.got)
		}
	}
}
