package provider

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOverviewQuotasFiltersDisabledRemoteProxy(t *testing.T) {
	on, off := true, false
	p := Provider{ID: "office", Name: "Office", Models: []string{"antigravity-proxy/gemini"}}
	cards := []SubscriptionQuota{
		{Provider: "antigravity", Name: "Antigravity", User: "parked@example.test", ProxyEnabled: &off},
		{Provider: "antigravity", Name: "Antigravity", User: "active@example.test", ProxyEnabled: &on, Checkins: true, Checkin: &WorkBuddyCheckin{}, CheckinKey: "local-action", CreditValue: &CreditValue{}, CreditExchange: &CreditExchange{}, CreditModels: []CreditModelRate{{Model: "m1", CreditMultiplier: 0.5}}},
	}
	got := namedRemoteCards(p, cards)
	if len(got) != 1 || got[0].Provider != "office/antigravity" || got[0].User != "active@example.test" || got[0].ProxyFrom != "office" || got[0].CreditValue == nil || got[0].CreditExchange == nil || len(got[0].CreditModels) != 1 || got[0].CreditModels[0].CreditMultiplier != 0.5 || got[0].Checkin == nil || got[0].CheckinKey != "" {
		t.Fatalf("remote quota cards %+v", got)
	}
}

func TestOneCardPerAccountKeepsProxyControl(t *testing.T) {
	on := true
	native := SubscriptionQuota{Provider: "antigravity", Kind: "subscription", User: "me@example.test", Windows: []QuotaWindow{{Name: "daily"}}}
	proxy := SubscriptionQuota{Provider: "office/antigravity-proxy", Kind: "subscription", User: "ME@example.test", From: "Office", ProxyFrom: "office", ProxyEnabled: &on}
	for _, cards := range [][]SubscriptionQuota{{native, proxy}, {proxy, native}} {
		got := oneCardPerAccount(cards)
		if len(got) != 1 || got[0].Provider != native.Provider || got[0].ProxyEnabled == nil || !*got[0].ProxyEnabled || got[0].ProxyFrom != "office" {
			t.Fatalf("winning cards %+v", got)
		}
	}
	if native.ProxyEnabled != nil {
		t.Fatal("input changed")
	}
}

func TestOverviewQuotasProxyToggleMovesOnlyNamedAccount(t *testing.T) {
	active, parked := cliProxyDir, cliProxyDisabledDir
	cliProxyDir, cliProxyDisabledDir = t.TempDir(), t.TempDir()
	t.Cleanup(func() { cliProxyDir, cliProxyDisabledDir = active, parked })
	name := "antigravity-example.json"
	path := filepath.Join(cliProxyDir, name)
	if err := os.WriteFile(path, []byte(`{"email":"me@example.test","type":"antigravity","refresh_token":"fixture"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ToggleAntigravityProxyAccount("me@example.test", false); got || err != nil {
		t.Fatalf("disable = %v, %v", got, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("active file still present: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cliProxyDisabledDir, name)); err != nil {
		t.Fatal(err)
	}
	if got, err := ToggleAntigravityProxyAccount("ME@example.test", true); !got || err != nil {
		t.Fatalf("enable = %v, %v", got, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}
