package provider

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestQuotaHistoryCreditGrantRoundTrip(t *testing.T) {
	at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	end := at.Add(time.Hour)
	w := QuotaWindow{Name: "Credits", Unit: "credits", Used: 30, Limit: 500, ResetsAt: &end,
		CreditBatches: []CreditBatch{{ID: "first", Left: 250, ExpiresAt: &end}, {ID: "second", Left: 100, Permanent: true}}}
	a, ok := pointOf(w, at, at)
	if !ok || a.CreditLimit != 500 || a.CreditGrants == "" || !strings.Contains(a.CreditExpiry, end.Format(time.RFC3339)) {
		t.Fatalf("quota reading lost grant data: %+v", a)
	}
	w.CreditBatches[0].Left -= 50
	b, _ := pointOf(w, at.Add(time.Minute), at.Add(time.Minute))
	if b.CreditGrants != a.CreditGrants {
		t.Fatal("spending changed grant identity")
	}
	w.CreditBatches[0].ID = "replacement"
	w.Limit = 9350
	c, _ := pointOf(w, b.At.Add(time.Second), b.At.Add(time.Second))
	if c.CreditGrants == a.CreditGrants || len(addPoint([]QuotaPoint{a, b}, c)) != 3 {
		t.Fatalf("grant change was coalesced: %+v", c)
	}
	absolute := 0.0
	c.CreditBalance = &absolute
	h := quotaHist{"supplier|user": {"Credits": {a, b, c}}}
	got, err := marshalQuotaHist(h)
	want, _ := json.Marshal(h)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("history encoding = %s, %v; want %s", got, err, want)
	}
	read, err := parseQuotaHist(got)
	if err != nil || !samePoint(read["supplier|user"]["Credits"][2], c) || samePoint(b, c) {
		t.Fatalf("history roundtrip = %+v, %v", read, err)
	}
	legacy := QuotaPoint{At: a.At, Left: a.Left, ResetsAt: a.ResetsAt}
	mergeQuotaHist(h, quotaHist{"supplier|user": {"Credits": {legacy}}})
	if first := h["supplier|user"]["Credits"][0]; first.CreditLimit != 500 || first.CreditGrants != a.CreditGrants {
		t.Fatalf("legacy sync dropped evidence: %+v", first)
	}
}

func TestBalanceHistoryKeepsAbsoluteCreditReadings(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	q := SubscriptionQuota{Provider: "credit-wallet", User: "one", Balance: "588 credits"}
	noteCardHistory([]SubscriptionQuota{q}, at)
	q.Balance = "563 credits"
	noteCardHistory([]SubscriptionQuota{q}, at.Add(time.Minute*20))
	got := CreditQuotaHistories(at)
	if len(got) != 1 || len(got[0].Lines) != 1 || got[0].Lines[0].Name != CreditBalanceLine {
		t.Fatalf("wallet history = %+v", got)
	}
	ps := got[0].Lines[0].Points
	if len(ps) != 2 || ps[0].CreditBalance == nil || *ps[0].CreditBalance != 588 || *ps[1].CreditBalance != 563 {
		t.Fatalf("wallet points = %+v", ps)
	}
}
