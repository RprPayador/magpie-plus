package provider

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

type desktopAgyKeyring struct {
	raw string
	err error
}

func (k *desktopAgyKeyring) Read() (string, error) { return k.raw, k.err }
func (k *desktopAgyKeyring) Write(string) error    { return errors.New("read-only test store") }
func (k *desktopAgyKeyring) Where() string         { return "test store" }

func TestAntigravityKeyringSwitchRefreshesLiveAllowance(t *testing.T) {
	vendor := &fakeGoogle{
		load:   `{"cloudaicompanionProject":"aicode-consumers"}`,
		models: `{"models":{"gemini-3.1-pro-high":{"quotaInfo":{"remainingFraction":0.75}}}}`,
	}
	googleSandbox(t, vendor)
	kr := &desktopAgyKeyring{}
	old := antigravityKeyringHere
	antigravityKeyringHere = func() (agyKeyring, error) { return kr, nil }
	t.Cleanup(func() { antigravityKeyringHere = old })
	set := func(user, access string) time.Time {
		t.Helper()
		expiry := time.Now().Add(time.Hour).UTC().Truncate(time.Millisecond)
		raw, err := json.Marshal(map[string]any{
			"id_token_email": user,
			"token": map[string]any{
				"access_token": access, "refresh_token": access + "-refresh", "expiry": expiry,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		kr.raw = string(raw)
		return expiry
	}
	cache := &subscriptionUsageCache
	cache.Lock()
	cache.data, cache.at, cache.agyUser = nil, time.Time{}, ""
	cache.Unlock()
	t.Cleanup(func() {
		cache.Lock()
		cache.data, cache.at, cache.agyUser = nil, time.Time{}, ""
		cache.Unlock()
	})
	ctx := Asked(t.Context())
	check := func(cards []SubscriptionQuota, user string) {
		t.Helper()
		for _, q := range cards {
			if q.localAgy && q.User == user && q.Error == "" && len(q.Windows) == 1 && q.Windows[0].Used == 25 {
				return
			}
		}
		t.Fatalf("no live allowance for %s: %+v", user, cards)
	}
	expiry := set("first@example.test", "first-access")
	if login, known := localAntigravityLogin(); !known || login.auth.Expiry != expiry.UnixMilli() {
		t.Fatalf("keyring expiry was not retained")
	}
	check(SubscriptionUsage(ctx), "first@example.test")
	set("second@example.test", "second-access")

	// The first poll after the switch hides the old card and starts a
	// refresh even though the old reading is still fresh.
	for _, q := range SubscriptionUsage(ctx) {
		if q.localAgy && q.User == "first@example.test" {
			t.Fatal("previous account is still displayed")
		}
	}
	cache.Lock()
	pending := cache.pending
	cache.Unlock()
	if pending != nil {
		<-pending
	}
	check(SubscriptionUsage(ctx), "second@example.test")
	vendor.mu.Lock()
	got := vendor.heads["/daily/v1internal:fetchAvailableModels"].Get("Authorization")
	vendor.mu.Unlock()
	if got != "Bearer second-access" {
		t.Error("quota did not use the switched account's access token")
	}
	kr.err = errAgyNoEntry
	for _, q := range CachedCards(time.Now()) {
		if q.localAgy {
			t.Error("signed-out account remains visible in peer cards")
		}
	}
	if got := googleLogins("antigravity"); len(got) != 0 {
		t.Error("the desktop credential was exposed to the retired gateway provider")
	}
}

func TestAntigravityKeyringRefreshFromOldCard(t *testing.T) {
	googleSandbox(t, &fakeGoogle{models: `{"models":{}}`})
	kr := &desktopAgyKeyring{raw: `{"id_token_email":"new@example.test","token":{"refresh_token":"test-token"}}`}
	old := antigravityKeyringHere
	antigravityKeyringHere = func() (agyKeyring, error) { return kr, nil }
	t.Cleanup(func() { antigravityKeyringHere = old })
	ctx := context.WithValue(t.Context(), cardRefreshKey{}, cardRefresh{"antigravity", "old@example.test"})
	for _, q := range fetchSubscriptionUsage(ctx) {
		if q.localAgy && q.User == "new@example.test" {
			return
		}
	}
	t.Fatal("refresh did not follow the desktop's new sign-in")
}
