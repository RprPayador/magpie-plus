package usageapi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/testenv"
	"github.com/yetone/magpie/internal/usage"
)

func TestMain(m *testing.M) { testenv.Main(m) }

// A provider the usage log names but that isn't set up now is still named
// as magpie knows it (@ByronVon1 on X): the Claude Code subscription,
// signed out of since, showed as "claude" in the Requests page's Provider
// filter, between providers named by their names. A preset's removed
// since is named by the preset; a custom one magpie can't know stays its
// id. Every place the page names a provider from the log says the same:
// the filter, each row, the split-by legends, and the summary's models
// and accounts.
func TestProvidersNotSetUpAreNamed(t *testing.T) {
	for _, p := range provider.All() {
		if p.ID == "claude" || p.ID == "deepseek" {
			t.Fatalf("the test home has %s set up", p.ID)
		}
	}
	now := time.Now()
	for i, pid := range []string{"claude", "deepseek", "gone-custom"} {
		usage.Append(usage.Record{Time: now.Add(-time.Duration(i+1) * time.Minute), Agent: "claude", Provider: pid, Model: "m-" + pid, Input: 10, Output: 2, ProviderAccount: "me@example.com"})
	}
	want := map[string]string{"claude": "Claude Code", "deepseek": "DeepSeek", "gone-custom": "gone-custom"}

	l := LedgerPage(usage.All, usage.Filter{}, 0, 100)
	if len(l.Providers) != len(want) {
		t.Fatalf("providers: %+v", l.Providers)
	}
	for _, p := range l.Providers {
		if p.Name != want[p.ID] {
			t.Errorf("the Provider filter names %s %q, want %q", p.ID, p.Name, want[p.ID])
		}
	}
	for _, r := range l.Rows {
		if r.ProviderName != want[r.Provider] {
			t.Errorf("a row names %s %q, want %q", r.Provider, r.ProviderName, want[r.Provider])
		}
	}
	for _, s := range l.By["provider"] {
		if s.Name != want[s.ID] {
			t.Errorf("the split by provider names %s %q, want %q", s.ID, s.Name, want[s.ID])
		}
	}
	for _, s := range l.By["modelAt"] {
		if s.Name == "m-claude · claude" {
			t.Errorf("the split by model at provider names %q", s.Name)
		}
	}
	if len(l.Accounts) != 1 || len(l.Accounts[0].Providers) != 3 {
		t.Errorf("accounts: %+v", l.Accounts)
	}
	for _, a := range l.Accounts {
		for _, n := range a.Providers {
			if n == "claude" || n == "deepseek" {
				t.Errorf("the Account filter names a provider %q", n)
			}
		}
	}

	s := State(usage.All)
	for _, g := range append(s.Models, s.Accounts...) {
		if g.Sub == "claude" || g.Sub == "deepseek" {
			t.Errorf("the summary names %q's provider %q", g.Name, g.Sub)
		}
	}
	if len(s.Models) != 3 {
		t.Errorf("models: %+v", s.Models)
	}
}

// cybercaius on Discord: the Usage page's Provider filter lists a
// provider deleted and the one added under its id since apart, the
// deleted one by its own name with when it was deleted.
func TestDeletedProviderListedApartAndMarked(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	if err := provider.Save(provider.Provider{ID: "relay", Name: "Old relay", Key: "k", Chat: "http://127.0.0.1:1/v1", Models: []string{"gpt-9"}}); err != nil {
		t.Fatal(err)
	}
	usage.Append(usage.Record{Time: time.Now().Add(-time.Hour), Agent: "codex", Provider: "relay", Model: "gpt-9", Input: 10, Output: 2})
	if err := provider.Delete("relay"); err != nil {
		t.Fatal(err)
	}
	// while no other has its id, its calls stay under it, named as it was
	if ps := LedgerPage(usage.All, usage.Filter{}, 0, 100).Providers; len(ps) != 1 || ps[0].ID != "relay" || ps[0].Name != "Old relay" || ps[0].Deleted == nil {
		t.Fatalf("deleted, its id not taken: %+v", ps)
	}
	if err := provider.Save(provider.Provider{ID: "relay", Name: "New relay", Key: "k2", Chat: "http://127.0.0.1:2/v1", Models: []string{"gpt-9"}}); err != nil {
		t.Fatal(err)
	}
	usage.Append(usage.Record{Time: time.Now().Add(time.Second), Agent: "codex", Provider: "relay", Model: "gpt-9", Input: 10, Output: 2})

	got := map[string]Named{}
	for _, p := range LedgerPage(usage.All, usage.Filter{}, 0, 100).Providers {
		got[p.Name] = p
	}
	if n := got["New relay"]; n.ID != "relay" || n.Deleted != nil {
		t.Errorf("the new one: %+v", n)
	}
	if n := got["Old relay"]; !strings.HasPrefix(n.ID, "relay~") || n.Deleted == nil {
		t.Errorf("the deleted one: %+v (all %+v)", n, got)
	}
}

// CyberCaius on Discord: a deleted provider can be shown by a name of the
// user's, and once merged into another it is listed as that one, which
// names it among its merged ones so the page can part them again.
func TestDeletedProviderNamedAndMerged(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	for _, p := range []provider.Provider{
		{ID: "relay", Key: "k", Chat: "http://127.0.0.1:1/v1", Models: []string{"gpt-9"}},
		{ID: "main", Name: "Main", Key: "k2", Chat: "http://127.0.0.1:2/v1", Models: []string{"gpt-9"}},
	} {
		if err := provider.Save(p); err != nil {
			t.Fatal(err)
		}
	}
	usage.Append(usage.Record{Time: time.Now().Add(-time.Hour), Agent: "codex", Provider: "relay", Model: "gpt-9", Input: 10, Output: 2})
	usage.Append(usage.Record{Time: time.Now().Add(-time.Minute), Agent: "codex", Provider: "main", Model: "gpt-9", Input: 10, Output: 2})
	if err := provider.Delete("relay"); err != nil {
		t.Fatal(err)
	}
	faces := func() map[string]Named {
		got := map[string]Named{}
		for _, p := range LedgerPage(usage.All, usage.Filter{}, 0, 100).Providers {
			got[p.ID] = p
		}
		return got
	}
	if err := provider.NameDeleted("relay", "  Leee (old key)  "); err != nil {
		t.Fatal(err)
	}
	if n := faces()["relay"]; n.Name != "Leee (old key)" || n.Deleted == nil {
		t.Fatalf("named: %+v", n)
	}
	if err := provider.NameDeleted("relay", ""); err != nil {
		t.Fatal(err)
	}
	if n := faces()["relay"]; n.Name != "relay" {
		t.Fatalf("its own name again: %+v", n)
	}
	if err := provider.NameDeleted("relay", "Leee"); err != nil {
		t.Fatal(err)
	}
	if err := provider.MergeDeleted("relay", "main"); err != nil {
		t.Fatal(err)
	}
	got := faces()
	if _, ok := got["relay"]; ok || len(got) != 1 {
		t.Fatalf("merged, still listed: %+v", got)
	}
	if m := got["main"].Merged; len(m) != 1 || m[0].ID != "relay" || m[0].Name != "Leee" {
		t.Fatalf("main's merged: %+v", got["main"])
	}
	if err := provider.MergeDeleted("relay", ""); err != nil {
		t.Fatal(err)
	}
	if got := faces(); got["relay"].Name != "Leee" || got["main"].Merged != nil {
		t.Fatalf("parted: %+v", got)
	}
	if err := provider.NameDeleted("main", "x"); err == nil {
		t.Fatal("named a provider that is not deleted")
	}
}

func TestRemoteMagpieProviderClassification(t *testing.T) {
	writeSharedDay := func(t *testing.T, nodeID, nodeName, day string, calls []usage.Record) {
		t.Helper()
		dir := filepath.Join(usage.OthersDir(), nodeID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "name"), []byte(nodeName), 0o644); err != nil {
			t.Fatal(err)
		}
		type dayPayload struct {
			Computer string         `json:"computer"`
			Name     string         `json:"name"`
			Day      string         `json:"day"`
			Calls    []usage.Record `json:"calls"`
		}
		b, err := json.Marshal(dayPayload{Computer: nodeID, Name: nodeName, Day: day, Calls: calls})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, day+".json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("local-node-unifies-remote-magpie-and-synced-vps", func(t *testing.T) {
		home := t.TempDir()
		cfg := filepath.Join(home, ".config")
		testenv.SetHome(t, home)
		t.Setenv("XDG_CONFIG_HOME", cfg)
		t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
		if err := provider.Save(provider.Provider{ID: "remote-magpie", Name: "Remote magpie", Preset: provider.RemoteMagpiePreset, Key: "k", Chat: "http://20.48.24.132:7863/v1"}); err != nil {
			t.Fatal(err)
		}
		if err := catalog.SaveLive("remote-magpie", "http://20.48.24.132:7863/v1", []catalog.Model{
			{ID: "auto/deepseek-v4.1-flash", Price: &catalog.Price{Input: 1.0, Output: 2.0}},
		}); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Truncate(time.Second)
		usage.Append(usage.Record{Time: now.Add(-3 * time.Minute), Agent: "Leo", Provider: "remote-magpie", Host: "20.48.24.132:7863", Model: "antigravity-proxy/gemini-3.8-flash-high", Input: 100, Output: 20, Status: 200})
		usage.Append(usage.Record{Time: now.Add(-2 * time.Minute), Agent: "codex", Provider: "remote-magpie", Host: "20.48.24.132:7863", Model: "workbuddy/kimi-k3.1-pro", Input: 50, Output: 10, Status: 200})
		usage.Append(usage.Record{Time: now.Add(-90 * time.Second), Agent: "pi", Provider: "remote-magpie", Host: "20.48.24.132:7863", Model: "auto/deepseek-v4.1-flash", Served: "deepseek-v4.1-flash", Input: 1000, Output: 500, TTFT: 200, Flow: 500, Millis: 700, Status: 200})
		usage.Append(usage.Record{Time: now.Add(-45 * time.Second), Agent: "claude", Provider: "remote-magpie", Host: "20.48.24.132:7863", Model: "auto/deepseek-v4.1-flash", Served: "deepseek-v4.1-flash", Upstream: "workbuddy", Input: 1000, Output: 500, TTFT: 180, Flow: 450, Millis: 630, Status: 200})
		usage.Append(usage.Record{Time: now.Add(-30 * time.Second), Agent: "pi", Provider: "remote-magpie", Host: "20.48.24.132:7863", Model: "antigravity-proxy/gemini-4-hydrogen-xhigh", Input: 300, Output: 60, Status: 200})
		usage.Append(usage.Record{Time: now.Add(-20 * time.Second), Agent: "antigravity", Provider: "antigravity", Host: "daily-cloudcode-pa.googleapis.com", Model: "gemini-4-hydrogen", Effort: "high", Input: 200, Output: 40, Status: 200})
		writeSharedDay(t, "41458785fd8002ae", "my-vps", now.Format(time.DateOnly), []usage.Record{
			{Time: now, Agent: "Alex", Provider: "antigravity-proxy", Host: "127.0.0.1:8318", Model: "gemini-3.8-flash-high", Input: 80, Output: 15, Status: 200},
			{Time: now.Add(-10 * time.Second), Agent: "Operit", Provider: "workbuddy", Host: "copilot.tencent.com", Model: "deepseek-v4.1-flash", Served: "deepseek-v4.1-flash", Input: 2000, Output: 600, TTFT: 150, Flow: 400, Millis: 550, Status: 200},
		})

		l := LedgerPage(usage.All, usage.Filter{}, 0, 50)
		byAgent := map[string]Row{}
		for _, r := range l.Rows {
			byAgent[r.Agent] = r
		}
		if byAgent["Leo"].Provider != "remote-magpie:antigravity-proxy" || byAgent["Leo"].ProviderName != "remote-magpie/antigravity-proxy" || byAgent["Leo"].Model != "gemini-3.8-flash" || byAgent["Leo"].Effort != "high" {
			t.Fatalf("Leo = %+v", byAgent["Leo"])
		}
		if byAgent["Alex"].Provider != "remote-magpie:antigravity-proxy" || byAgent["Alex"].ProviderName != "remote-magpie/antigravity-proxy" || byAgent["Alex"].Model != "gemini-3.8-flash" || byAgent["Alex"].Effort != "high" {
			t.Fatalf("Alex = %+v", byAgent["Alex"])
		}
		if byAgent["codex"].Provider != "remote-magpie:workbuddy" || byAgent["codex"].ProviderName != "remote-magpie/workbuddy" || byAgent["codex"].Model != "kimi-k3.1-pro" {
			t.Fatalf("codex = %+v", byAgent["codex"])
		}
		if byAgent["pi"].Model != "deepseek-v4.1-flash" || !byAgent["pi"].Priced || byAgent["pi"].Cost <= 0 {
			t.Fatalf("pi auto/deepseek-v4.1-flash = %+v", byAgent["pi"])
		}
		if byAgent["claude"].Provider != "remote-magpie:workbuddy" || byAgent["claude"].Model != "deepseek-v4.1-flash" {
			t.Fatalf("claude upstream-classified auto/deepseek-v4.1-flash = %+v", byAgent["claude"])
		}
		byModel := map[string]Share{}
		for _, s := range l.By["model"] {
			byModel[s.ID] = s
		}
		if _, split := byModel["auto/deepseek-v4.1-flash"]; split {
			t.Fatalf("auto/deepseek-v4.1-flash stayed split in By[model]: %+v", l.By["model"])
		}
		if ds := byModel["deepseek-v4.1-flash"]; ds.Calls != 3 || ds.Input != 4000 {
			t.Fatalf("deepseek-v4.1-flash share = %+v, want 3 unified calls", ds)
		}
		if gm := byModel["gemini-3.8-flash"]; gm.Calls != 2 || gm.Input != 180 {
			t.Fatalf("gemini-3.8-flash share = %+v, want 2 unified calls", gm)
		}
		if hy := byModel["gemini-4-hydrogen"]; hy.Calls != 2 || hy.Input != 500 || hy.Output != 100 {
			t.Fatalf("gemini-4-hydrogen share = %+v, want 2 unified calls (xhigh + suffix-free)", hy)
		}
		filtered := LedgerPage(usage.All, usage.Filter{Provider: "remote-magpie:antigravity-proxy"}, 0, 50)
		if filtered.Total != 3 {
			t.Fatalf("filtered remote-magpie:antigravity-proxy = %d, want 3 (Leo + Alex + pi hydrogen)", filtered.Total)
		}
		filteredModel := LedgerPage(usage.All, FilterOf(map[string][]string{"model": {"deepseek-v4.1-flash"}}), 0, 50)
		if filteredModel.Total != 3 {
			t.Fatalf("filtered model deepseek-v4.1-flash = %d, want 3", filteredModel.Total)
		}
		summary := State(usage.All)
		for _, g := range summary.Models {
			if strings.Contains(g.Model, "antigravity-proxy/") || strings.HasPrefix(g.Model, "auto/") || strings.HasSuffix(g.Model, "-high") || strings.HasSuffix(g.Model, "-xhigh") {
				t.Fatalf("summary kept unnormalized model prefix/suffix: %+v", g)
			}
		}
	})

	t.Run("vps-node-unwraps-synced-remote-magpie", func(t *testing.T) {
		home := t.TempDir()
		cfg := filepath.Join(home, ".config")
		testenv.SetHome(t, home)
		t.Setenv("XDG_CONFIG_HOME", cfg)
		t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
		if err := provider.Save(provider.Provider{ID: "antigravity-proxy", Name: "antigravity-proxy", Key: "k", Chat: "http://127.0.0.1:8318/v1"}); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Truncate(time.Second)
		usage.Append(usage.Record{Time: now.Add(-time.Minute), Agent: "Alex", Provider: "antigravity-proxy", Host: "127.0.0.1:8318", Model: "gemini-3.8-flash-high", Input: 80, Output: 15, Status: 200})
		writeSharedDay(t, "1bb6eff06364e143", "desktop", now.Format(time.DateOnly), []usage.Record{
			{Time: now, Agent: "Leo", Provider: "remote-magpie", Host: "20.48.24.132:7863", Model: "antigravity-proxy/gemini-3.8-flash-high", Input: 100, Output: 20, Status: 200},
		})

		l := LedgerPage(usage.All, usage.Filter{Provider: "antigravity-proxy"}, 0, 50)
		if l.Total != 2 {
			t.Fatalf("vps antigravity-proxy total = %d, want 2 (Alex + synced Leo)", l.Total)
		}
		if len(l.By["model"]) != 1 || l.By["model"][0].ID != "gemini-3.8-flash" || l.By["model"][0].Calls != 2 {
			t.Fatalf("vps model breakdown split: %+v", l.By["model"])
		}
	})
}
