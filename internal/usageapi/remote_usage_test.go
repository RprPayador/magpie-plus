package usageapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/usage"
)

func TestRemoteUsageReconcilesAcrossRelays(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	id, _ := usage.Computer()
	var asks atomic.Int32
	for _, peer := range []string{"middle", "office"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/magpie/usage" {
				http.NotFound(w, r)
				return
			}
			asks.Add(1)
			if r.URL.Query().Get("tz") != "Asia/Shanghai" || r.URL.Query().Get("period") != string(usage.Today) {
				t.Errorf("peer query %s", r.URL.RawQuery)
			}
			served := []servedGroup{}
			computer := "1234567890abcdef"
			if peer == "office" {
				computer = "2234567890abcdef"
				group := func(credits float64) Group {
					return Group{Group: usage.Group{ID: "substrate", Provider: "substrate", Totals: usage.Totals{Calls: 1, Credits: credits, Credited: 1}}, Name: "Substrate API", Icon: "custom-star"}
				}
				served = append(served, servedGroup{group(4), id}, servedGroup{group(7), ""})
			}
			json.NewEncoder(w).Encode(Usage{Peer: &peerUsage{Computer: computer, Served: served}})
		}))
		t.Cleanup(srv.Close)
		if err := provider.Save(provider.Provider{ID: peer, Name: peer, Key: "test-key", Preset: provider.RemoteMagpiePreset, Chat: srv.URL + "/v1", Anthropic: srv.URL + "/v1"}); err != nil {
			t.Fatal(err)
		}
	}
	credits := 4.0
	usage.Append(usage.Record{Time: time.Now(), Provider: "middle", RoutePath: "middle:office:substrate", Model: "m", Input: 100, Status: 200, Credits: &credits})
	zone, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	local := StateLocal(usage.Today, zone)
	if asks.Load() != 0 || len(local.CreditSuppliers) != 1 || local.CreditSuppliers[0].Credits != 4 {
		t.Fatalf("local suppliers %+v, asks %d", local.CreditSuppliers, asks.Load())
	}
	page := PageIn(usage.Today, zone)
	if asks.Load() != 2 || len(page.CreditSuppliers) != 1 || page.CreditSuppliers[0].Credits != 11 || page.CreditSuppliers[0].Credited != 2 || page.CreditSuppliers[0].Name != "Substrate API" || page.CreditSuppliers[0].Icon != "custom-star" {
		t.Fatalf("suppliers %+v, asks %d", page.CreditSuppliers, asks.Load())
	}
	if !slices.ContainsFunc(page.Providers, func(g Group) bool {
		return g.Provider == "office/substrate" && g.Name == "office › Substrate API" && g.Credits == 11 && g.Icon == "custom-star"
	}) {
		t.Fatalf("providers %+v", page.Providers)
	}
}

func TestRemoteUsageKeepsChargesFromUnavailableRelay(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	id, _ := usage.Computer()
	for _, peer := range []string{"office", "unavailable"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if peer == "unavailable" {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			json.NewEncoder(w).Encode(Usage{Peer: &peerUsage{
				Computer: "2234567890abcdef",
				Served: []servedGroup{{Origin: id, Group: Group{Group: usage.Group{
					Provider: "substrate", Totals: usage.Totals{Calls: 2, Credits: 8, Credited: 2},
				}}}},
			}})
		}))
		t.Cleanup(srv.Close)
		if err := provider.Save(provider.Provider{ID: peer, Name: peer, Key: "test-key", Preset: provider.RemoteMagpiePreset, Chat: srv.URL + "/v1", Anthropic: srv.URL + "/v1"}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	for relay, credits := range map[string]float64{"office": 2, "unavailable": 3} {
		usage.Append(usage.Record{Time: now, Provider: relay, RoutePath: relay + ":substrate", Model: "m", Input: 100, Status: 200, Credits: &credits})
	}
	page := PageIn(usage.All, time.UTC)
	if got := page.CreditSuppliers; len(got) != 1 || got[0].Provider != "substrate" || got[0].Credits != 11 || got[0].Credited != 3 {
		t.Fatalf("suppliers %+v, want 8 credits from office and 3 from the unavailable relay", got)
	}
	for relay, credits := range map[string]float64{"office": 8, "unavailable": 3} {
		if !slices.ContainsFunc(page.Providers, func(g Group) bool {
			return g.Provider == relay+"/substrate" && g.Credits == credits
		}) {
			t.Errorf("provider rows %+v, want %s/substrate at %g credits", page.Providers, relay, credits)
		}
	}
}

func TestRemoteUsageSkipsDisabledPeerProviderFromSpendCards(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	id, _ := usage.Computer()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/magpie/usage" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(struct {
			Peer      *peerUsage `json:"peerUsage"`
			Providers []Group    `json:"providers"`
		}{
			Peer: &peerUsage{
				Computer: "2234567890abcdef",
				Served: []servedGroup{
					{Origin: "", Group: Group{Group: usage.Group{ID: "workbuddy", Provider: "workbuddy", Totals: usage.Totals{Calls: 5, Credits: 2, Credited: 1, Cost: 0.06}}, Name: "WorkBuddy"}},
					{Origin: id, Group: Group{Group: usage.Group{ID: "workbuddy", Provider: "workbuddy", Totals: usage.Totals{Calls: 2, Cost: 0.005}}, Name: "WorkBuddy"}},
					{Origin: "", Group: Group{Group: usage.Group{ID: "qwen", Provider: "qwen", Totals: usage.Totals{Calls: 3, Cost: 0.12}}, Name: "Qwen"}},
				},
			},
			// Remote explicitly reports only enabled providers (workbuddy is turned off there).
			Providers: []Group{
				{Group: usage.Group{ID: "qwen", Provider: "qwen", Totals: usage.Totals{Calls: 3, Cost: 0.12}}, Name: "Qwen"},
			},
		})
	}))
	t.Cleanup(srv.Close)
	if err := provider.Save(provider.Provider{ID: "office", Name: "Office", Key: "test-key", Preset: provider.RemoteMagpiePreset, Chat: srv.URL + "/v1", Anthropic: srv.URL + "/v1"}); err != nil {
		t.Fatal(err)
	}
	page := PageIn(usage.Today, time.UTC)
	if slices.ContainsFunc(page.Providers, func(g Group) bool { return g.Provider == "office/workbuddy" }) {
		t.Fatalf("disabled remote provider must not appear in spend-card Providers: %+v", page.Providers)
	}
	if !slices.ContainsFunc(page.Providers, func(g Group) bool { return g.Provider == "office/qwen" && g.Calls == 3 }) {
		t.Fatalf("enabled remote provider should still appear in Providers: %+v", page.Providers)
	}
	if !slices.ContainsFunc(page.CreditSuppliers, func(g Group) bool { return g.Provider == "workbuddy" && g.Credits == 2 }) {
		t.Fatalf("CreditSuppliers should still retain credit charges: %+v", page.CreditSuppliers)
	}
}
