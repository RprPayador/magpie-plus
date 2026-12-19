package provider

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// A Remote magpie's routing cards are only for accounts the user left on.
// Its Usage page may still keep the unchecked account's reading, but
// /v1/magpie/quotas/cards must not offer that account to another magpie.
func TestPeerCardsOnlyOnAccounts(t *testing.T) {
	azureHome(t)
	auth := json.RawMessage(`{"tokens":{"access_token":"a","refresh_token":"r"}}`)
	saveLogins(t,
		savedLogin{Agent: "codex", User: "a@example.com", On: true, Auth: auth},
		savedLogin{Agent: "codex", User: "off@example.com", On: false, Auth: auth},
		savedLogin{Agent: "codex", User: "c@example.com", On: true, Auth: auth},
	)

	c := &subscriptionUsageCache
	c.Lock()
	keep, keepAt := c.data, c.at
	c.data = []SubscriptionQuota{
		{Provider: "codex", Name: "Codex", User: "a@example.com", Windows: []QuotaWindow{{Name: "5h", Used: 10}}},
		{Provider: "codex", Name: "Codex", User: "off@example.com", Windows: []QuotaWindow{{Name: "5h", Used: 1}}},
		{Provider: "codex", Name: "Codex", User: "c@example.com", Windows: []QuotaWindow{{Name: "5h", Used: 20}}},
	}
	c.at = time.Now()
	c.Unlock()
	t.Cleanup(func() {
		c.Lock()
		c.data, c.at = keep, keepAt
		c.Unlock()
	})

	users := func(cs []SubscriptionQuota) map[string]bool {
		got := map[string]bool{}
		for _, q := range cs {
			if q.Provider == "codex" {
				got[q.User] = true
			}
		}
		return got
	}
	if got := users(PeerCards(time.Now())); !got["a@example.com"] || !got["c@example.com"] || got["off@example.com"] {
		t.Fatalf("cards told another magpie: %v", got)
	}
	// the Usage page and the status line (CachedCards) keep its reading
	if got := users(CachedCards(time.Now())); !got["a@example.com"] || !got["c@example.com"] || !got["off@example.com"] {
		t.Fatalf("cards kept here: %v", got)
	}
	if off := cardOf(CachedCards(time.Now()), "codex", "off@example.com"); off == nil || !off.LeftOff {
		t.Fatalf("CachedCards did not mark the switched-off account: %+v", off)
	}
	// a remote page's display list keeps the switched-off account, marked,
	// so the local and remote usage pages show the same accounts
	display := DisplayCards(time.Now())
	if got := users(display); !got["a@example.com"] || !got["c@example.com"] || !got["off@example.com"] {
		t.Fatalf("display cards: %v", got)
	}
	if off := cardOf(display, "codex", "off@example.com"); off == nil || !off.LeftOff {
		t.Fatalf("switched-off account not marked: %+v", off)
	}
	if on := cardOf(display, "codex", "a@example.com"); on == nil || on.LeftOff {
		t.Fatalf("active account marked off: %+v", on)
	}
	// routing cards never carry a switched-off account, here or from a peer
	if got := cardOf(PeerCards(time.Now()), "codex", "off@example.com"); got != nil {
		t.Fatalf("routing cards kept switched-off account: %+v", got)
	}
	remote := []SubscriptionQuota{
		{Provider: "codex", User: "r@example.com", From: "peer", LeftOff: true},
		{Provider: "codex", User: "s@example.com", From: "peer"},
	}
	if got := cardsToldPeers(remote); len(got) != 1 || got[0].User != "s@example.com" {
		t.Fatalf("peer's switched-off card passed on: %+v", got)
	}
}

// The local Usage page and quota APIs mark switched-off accounts too, so
// a Magpie that shows its own cards matches the remote display list.
func TestLocalQuotaViewsMarkLeftOffAccounts(t *testing.T) {
	azureHome(t)
	auth := json.RawMessage(`{"tokens":{"access_token":"a","refresh_token":"r"}}`)
	saveLogins(t,
		savedLogin{Agent: "codex", User: "on@example.com", On: true, Auth: auth},
		savedLogin{Agent: "codex", User: "off@example.com", On: false, Auth: auth},
	)
	c := &subscriptionUsageCache
	c.Lock()
	keep, keepAt := c.data, c.at
	c.data = []SubscriptionQuota{
		{Provider: "codex", Name: "ChatGPT", User: "on@example.com", Windows: []QuotaWindow{{Name: "5h", Used: 10}}},
		{Provider: "codex", Name: "ChatGPT", User: "off@example.com", Windows: []QuotaWindow{{Name: "5h", Used: 1}}},
	}
	c.at = time.Now()
	c.Unlock()
	t.Cleanup(func() {
		c.Lock()
		c.data, c.at = keep, keepAt
		c.Unlock()
	})

	check := func(label string, cards []SubscriptionQuota) {
		t.Helper()
		if on := cardOf(cards, "codex", "on@example.com"); on == nil || on.LeftOff {
			t.Fatalf("%s active card: %+v", label, on)
		}
		if off := cardOf(cards, "codex", "off@example.com"); off == nil || !off.LeftOff {
			t.Fatalf("%s switched-off card: %+v", label, off)
		}
	}
	check("Quotas", Quotas(context.Background()))
	check("KeptQuotaReport", func() []SubscriptionQuota {
		var out []SubscriptionQuota
		for _, q := range KeptQuotaReport(time.Now()) {
			out = append(out, SubscriptionQuota{Provider: q.Provider, User: q.User, LeftOff: q.LeftOff})
		}
		return out
	}())
	check("QuotaReport", func() []SubscriptionQuota {
		var out []SubscriptionQuota
		for _, q := range QuotaReport(context.Background(), time.Now()) {
			out = append(out, SubscriptionQuota{Provider: q.Provider, User: q.User, LeftOff: q.LeftOff})
		}
		return out
	}())
}
