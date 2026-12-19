package provider

import (
	"testing"
	"time"
)

func TestFamilyStoredAgyQuota(t *testing.T) {
	claudeHome(t)
	t.Setenv("MAGPIE_NO_ACCOUNTS", "")
	const login = "home@example.invalid"
	forget := func() {
		lastQuotas.Lock()
		lastQuotas.m, lastQuotas.loaded = nil, false
		lastQuotas.Unlock()
	}
	forget()
	t.Cleanup(forget)
	reset := time.Now().Add(72 * time.Hour)
	card := SubscriptionQuota{Provider: "antigravity", User: login, Windows: []QuotaWindow{
		{Pool: "Gemini", Name: "7 days", Used: 11, ResetsAt: &reset},
		{Pool: "Gemini", Family: "Gemini", Model: "gemini-4-neon-high"},
	}}
	keepLast(card, login)
	card.Provider, card.From = "agy-cli", "remote"
	keepLast(card, login)
	card.Provider, card.From, card.User = "agy-cli-plugin", "", "private@example.invalid"
	keepLast(card, login)
	forget()
	cards := CachedAgyCards(login, time.Now())
	if len(cards) != 1 || cards[0].Provider != "antigravity" || cards[0].AsOf == nil ||
		len(cards[0].Windows) != 2 || !cards[0].Windows[0].CountsIn(cards[0].Windows, "gemini-4-neon") {
		t.Fatal("expected one locally saved weekly quota with its original model membership")
	}
	t.Setenv("MAGPIE_NO_ACCOUNTS", "1")
	if len(CachedAgyCards(login, time.Now())) != 0 || ActiveAgyLogin() != "" {
		t.Fatal("account discovery disabled")
	}
}

func TestFamilyQuotaShare(t *testing.T) {
	if (QuotaWindow{Aside: true, noShare: true}).HasMeasuredShare() || !(QuotaWindow{Aside: true, Used: 0}).HasMeasuredShare() {
		t.Fatal("missing share and measured zero must be distinct")
	}
}

func TestFamilyActiveAgyLogin(t *testing.T) {
	for _, name := range agyEnvSignIns {
		t.Setenv(name, "")
	}
	store := &desktopAgyKeyring{}
	before := antigravityKeyringHere
	antigravityKeyringHere = func() (agyKeyring, error) { return store, nil }
	t.Cleanup(func() { antigravityKeyringHere = before })
	for _, invalid := range []string{
		`{}`,
		`{"id_token_email":"one@example.invalid","token":{}}`,
		`{"id_token_email":"one@example.invalid","id_token":"invalid","token":{"refresh_token":"test"}}`,
	} {
		store.raw = invalid
		if ActiveAgyLogin() != "" {
			t.Fatal("ambiguous account")
		}
	}
	store.raw = `{"id_token_email":"ONE@example.invalid","token":{"refresh_token":"test"}}`
	if ActiveAgyLogin() != "one@example.invalid" {
		t.Fatal("missing current login")
	}
	t.Setenv(agyEnvSignIns[0], "override")
	if ActiveAgyLogin() != "" {
		t.Fatal("environment overrides the shared login")
	}
}
