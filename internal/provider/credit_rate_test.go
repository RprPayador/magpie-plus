package provider

import (
	"testing"
	"time"

	"github.com/yetone/magpie/internal/plugin"
)

func TestCreditRateUsesTheDispatchedAccount(t *testing.T) {
	pp := plugin.Provider{ID: "example", Models: []plugin.Model{{ID: "flash", Free: true}, {ID: "flash-sg", Rate: .11}}, Accounts: []plugin.Account{
		{Key: "a", AccountID: "alpha", Models: []string{"flash", "flash-sg"}, Rates: map[string]float64{"flash": 0, "flash-sg": .11}},
		{Key: "b", AccountID: "beta", Models: []string{"flash", "flash-sg"}, Rates: map[string]float64{"flash": .25, "flash-sg": .11}},
	}}
	p := Provider{ID: pp.ID, Account: &Account{User: "beta", Plan: "Free trial", plugin: &pp, pluginKey: "b"}}
	if rate, ok := p.PlanCreditRate("flash"); !ok || rate != .25 || p.ModelFree("flash") || !FreePlan(p.Account.Plan) {
		t.Fatalf("free trial charges .25 for flash, got %g, %v", rate, ok)
	}
	for _, tt := range []struct {
		model, user string
		rate        float64
		known       bool
	}{
		{"flash", "alpha", 0, true}, {"flash", "beta", .25, true}, {"flash", "", 0, false},
		{"flash-sg", "", .11, true}, {"flash-sg", "historic label", .11, true}, {"flash:free", "beta", 0, false},
	} {
		if rate, known := p.CurrentCreditRate(tt.model, tt.user); rate != tt.rate || known != tt.known {
			t.Errorf("%s on %q = %g, %v, want %g, %v", tt.model, tt.user, rate, known, tt.rate, tt.known)
		}
	}
	pp.Accounts[1].Rates = nil // legacy cache cannot borrow another account's zero
	if _, ok := p.PlanCreditRate("flash"); ok || p.ModelFree("flash") {
		t.Fatal("unknown legacy account marked free")
	}
	p.Account.pluginKey = "a"
	pp.Accounts[0].Rates = nil
	if rate, ok := p.PlanCreditRate("flash"); !ok || rate != 0 || !p.ModelFree("flash") {
		t.Fatal("legacy primary account lost the vendor's zero")
	}
	pp.Models[0].Rate = .5
	if p.ModelFree("flash") {
		t.Fatal("positive billed rate was masked by the listing's Free flag")
	}
	pp.Accounts[0].FellBack = true
	if _, ok := p.PlanCreditRate("flash"); ok || p.ModelFree("flash") {
		t.Fatal("fallback catalog marked the account free")
	}
}

func TestCreditRateActiveExpirySkipsOldAndEmptyGrants(t *testing.T) {
	now := time.Now()
	past, soon, active := now.Add(-time.Hour), now.Add(time.Hour), now.Add(2*time.Hour)
	w := QuotaWindow{Name: "Credits", Unit: "credits", Limit: 100, ResetsAt: &past, RunsOutAt: &soon,
		CreditBatches: []CreditBatch{{Left: 0, ExpiresAt: &soon}, {Left: 1, ExpiresAt: &past}, {Left: 5, ExpiresAt: &active}}}
	a := allowanceOf([]QuotaWindow{w}, now)
	if got := a.ActiveExpiry("flash", now); !got.Equal(active) {
		t.Fatalf("active expiry = %v, want %v", got, active)
	}
}
