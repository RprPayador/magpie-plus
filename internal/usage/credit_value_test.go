package usage

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/plugin"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/settings"
)

func TestCreditIntervalsUseRecordedLimitsAndGrantContinuity(t *testing.T) {
	at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	first, second := at.Add(3*time.Hour), at.Add(24*time.Hour)
	expiry := first.Format(time.RFC3339) + " " + second.Format(time.RFC3339)
	point := func(minute int, left, limit float64, grants string, reset *time.Time) provider.QuotaPoint {
		p := provider.QuotaPoint{At: at.Add(time.Duration(minute) * time.Minute), Left: left, CreditLimit: limit, CreditGrants: grants, ResetsAt: reset}
		if grants != "" {
			p.CreditExpiry = expiry
		}
		return p
	}
	q := provider.SubscriptionQuota{Provider: "wallet", Windows: []provider.QuotaWindow{{Name: "Credits", Unit: "credits", Limit: 9350,
		CreditBatches: []provider.CreditBatch{{ID: "today"}}}}}
	w := creditSampleWindow{at, at.Add(5 * time.Hour), 1, 1}
	ps := []provider.QuotaPoint{
		point(0, 99, 0, "", &first),
		point(5, 97, 0, "", &first), // no proved limit here
		point(10, 96, 500, "old", &first),
		point(15, 94, 0, "", &first), // anchored by the same grant
		point(20, 92, 500, "old", &first),
		point(25, 89, 500, "old", &second), // same grants, earliest exhausted before expiry
		point(30, 88, 9350, "refill", &second),
		point(35, 85, 0, "", &second),
		point(40, 82, 8500, "changed", &second), // no legacy backfill across a change
		point(175, 70, 8500, "changed", &second),
		point(185, 40, 8500, "changed", &second), // expiry in the old schedule
		point(190, 39, 8500, "other", &first),    // expiry shifted without continuity
	}
	got := creditIntervals(q, []provider.QuotaLine{{Name: "Credits", Points: ps}}, w)
	var debits []float64
	for _, d := range got {
		debits = append(debits, d.credits)
	}
	if want := []float64{10, 10, 15, 1020}; !reflect.DeepEqual(debits, want) {
		t.Fatalf("accepted debits = %v, want %v", debits, want)
	}
	if ps[3].CreditLimit != 0 {
		t.Fatal("backfill rewrote its input")
	}
}

func TestCreditRateRequiresReceiptCoverageAndKeepsAccountsSeparate(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	now := time.Now()
	q := provider.SubscriptionQuota{Provider: "wallet", Balance: "100 credits"}
	a, b, c, d, e := q, q, q, q, q
	a.User, b.User, c.User, d.User = "Alice", "Bob", "Carla", "Dana"
	e.User = "Ellen"
	var records []Record
	add := func(user string, n int, model string, charge float64) {
		for range n {
			records = append(records, Record{Time: now.Add(-time.Minute), Provider: q.Provider, ProviderAccount: user, Model: model,
				Input: 100000, Status: 200, CreditCharged: &charge, CreditMultiplier: .5})
		}
	}
	add("alice", 10, "list", 1)
	add("bob", 10, "list", 2)
	add("carla", 7, "list", 1)
	add("carla", 3, "unpriced", 1)
	add("dana", 10, "list", 1)
	add("dana", 1, "unpriced", 10)
	add("ellen", 50, "list", 1)
	window := creditSampleWindow{now.Add(-time.Hour), now, 3, 3}
	price := func(r Record) *catalog.Price {
		if r.Model == "list" {
			return &catalog.Price{Input: 10}
		}
		return nil
	}
	got := calibrateCredits([]provider.SubscriptionQuota{a, b, c, d, e}, window, nil, price, provider.Renames{}, func(fn func(Record)) {
		for _, r := range records {
			fn(r)
		}
	})
	state := creditDailyState{Rates: got.rates(window)}
	if a, b := state.rateFor("wallet", "alice"), state.rateFor("wallet", "Bob"); a.Value == nil || b.Value == nil ||
		a.Value.USDPerCredit != 1 || b.Value.USDPerCredit != .5 || a.Exchange.ActualCredits != 10 || b.Exchange.ActualCredits != 20 {
		t.Fatalf("account values Alice=%+v Bob=%+v", a.Value, b.Value)
	}
	alice := state.rateFor("wallet", "alice").Value
	if math.Abs(alice.BaseUSDPerMillion-19.9) > 1e-10 {
		t.Fatalf("base reference tariff = %v, want 19.9 USD per million", alice.BaseUSDPerMillion)
	}
	for _, tc := range []struct{ reference, want float64 }{{9.95, 1}, {4.975, 2}} {
		got := creditModelEquivalent("list", .5, alice, &EquivalentPrice{USDPerMillion: tc.reference})
		if got.EffectiveMultiplier == nil || math.Abs(*got.EffectiveMultiplier-tc.want) > 1e-10 {
			t.Fatalf("reference price %v gave %+v, want multiplier %v", tc.reference, got, tc.want)
		}
	}
	for _, tc := range []struct {
		user          string
		calls, priced int
		credits       float64
	}{
		{"Carla", 10, 7, 10}, {"Dana", 11, 10, 20},
	} {
		r := state.rateFor("wallet", tc.user)
		if r.Value != nil || r.Exchange == nil || r.Exchange.Calls != tc.calls || r.Exchange.PricedCalls != tc.priced ||
			r.Exchange.ActualCredits != tc.credits || r.Exchange.USD != 0 {
			t.Fatalf("%s published an incomplete estimate or lost receipt evidence: %+v / %+v", tc.user, r.Value, r.Exchange)
		}
	}
	// The pooled exchange remains available to an account with no own receipts.
	if noReceipts := state.rateFor("wallet", "new"); noReceipts.Value == nil || noReceipts.Exchange == nil || noReceipts.Exchange.Calls != 91 {
		t.Fatalf("fallback = %+v / %+v", noReceipts.Value, noReceipts.Exchange)
	}
}

func TestCreditBalanceRejectsUnboundedCallsAndExpiryBeforeMedian(t *testing.T) {
	at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	good := creditInterval{start: at, end: at.Add(time.Minute), credits: 10, calls: creditSample{usd: 1, calls: 20}, rate: .5}
	bad := good
	bad.unpriced = true // even one unpriced call out of 21 has no USD bound
	wipe := good
	wipe.drained, wipe.credits = true, 588
	outlier := good
	outlier.credits = 3000
	w := creditSampleWindow{at, at.Add(time.Hour), 50, 3}
	if v := balanceCreditEvidence([]creditInterval{good, good, bad, wipe}).value(w); v != nil {
		t.Fatalf("incomplete balance sample = %+v", v)
	}
	if v := balanceCreditEvidence([]creditInterval{good, bad, wipe, outlier, good, good}).value(w); v == nil ||
		v.SampleCredits != 30 || v.Calls != 60 || v.Basis != "balance-change" || v.USDPerCredit != .1 {
		t.Fatalf("clean balance sample = %+v", v)
	}
}

func TestCreditRateWideningAndFreshnessUseEvidence(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	now := time.Now()
	old := now.Add(-4 * 24 * time.Hour)
	mk := func(n int, credits float64) creditRate {
		return creditRate{Value: &provider.CreditValue{SampledAt: old, Calls: n, SampleCredits: credits, USDPerCredit: .2}}
	}
	short := map[string]creditRatePool{"wallet": {creditRate: mk(25, 4), Accounts: map[string]creditRate{
		"more-credits": mk(25, 4), "fewer-credits": mk(25, 4),
	}}}
	wide := map[string]creditRatePool{"wallet": {creditRate: mk(25, 20), Accounts: map[string]creditRate{
		"more-credits": mk(25, 20), "fewer-credits": mk(50, 3),
	}}}
	if !sparseCreditRates(short) {
		t.Fatal("ignored the sample's low credits")
	}
	widenCreditRates(short, wide)
	state := creditDailyState{RefreshedAt: now, Rates: short}
	if a, b := state.rateFor("wallet", "more-credits").Value, state.rateFor("wallet", "fewer-credits").Value; a.SampleCredits != 20 ||
		b.SampleCredits != 4 || freshCreditRate(a, now) || !a.SampledAt.Equal(old) {
		t.Fatalf("wide window or freshness misjudged: %+v %+v", a, b)
	}
	saveCreditState(t, state)
	if usd, ok := CreditUSDPerCredit("wallet", "more-credits", now); ok || usd != 0 {
		t.Fatalf("routing used %v from a stale sample", usd)
	}
	if usd, ok := CreditUSDPerCredit("wallet", "more-credits", old.Add(time.Hour)); !ok || usd != .2 {
		t.Fatalf("routing failed to use fresh sample: %v %v", usd, ok)
	}
	card := provider.SubscriptionQuota{Provider: "wallet", User: "more-credits", Balance: "50 credits"}
	if got := WithCreditValues([]provider.SubscriptionQuota{card})[0].CreditValue; got == nil || !got.SampledAt.Equal(old) {
		t.Fatalf("account card dropped the dated sample: %+v", got)
	}
}

func TestCreditReferenceEquivalenceUsesFixedMix(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	path := catalog.CachePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const fixture = `{
		"deepseek":{"id":"deepseek","models":{"deepseek-v4.1-flash":{"id":"deepseek-v4.1-flash","cost":{"input":0.14,"output":0.28,"cache_read":0.014}}}},
		"anthropic":{"id":"anthropic","models":{"claude-opus-5-5":{"id":"claude-opus-5-5","cost":{"input":5,"output":25,"cache_read":0.5}}}}
	}`
	if err := os.WriteFile(path, []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog.Reset()
	t.Cleanup(catalog.Reset)
	at := time.Now()
	for _, tc := range []struct {
		p    catalog.Price
		want float64
	}{
		{catalog.Price{Input: 10, Output: 20, CacheRead: 2}, 2.45},
		{catalog.Price{Input: 10, Output: 20, CacheRead: 1}, 1.50},
	} {
		usd := WeightedUSDPerMillion(tc.p, at)
		if math.Abs(usd-tc.want) > 1e-12 || math.Abs(tokensPerCredit(.1, usd)-1e5/tc.want) > 1e-8 {
			t.Fatalf("quote USD per million = %v and tokens/credit = %v", usd, tokensPerCredit(.1, usd))
		}
	}
	saveCreditState(t, creditDailyState{Rates: map[string]creditRatePool{
		"wallet": {creditRate: creditRate{Value: &provider.CreditValue{SampledAt: at, USDPerCredit: .1}}},
	}})
	var tokens []float64
	for _, model := range []string{"deepseek-v4.1-flash", "claude-opus-5-5"} {
		got := CreditEquivalences("wallet", "", model, at)
		if got.Value == nil || got.Reference == nil || got.Reference.Model != model || got.TokensPerCredit <= 0 {
			t.Fatalf("selected reference %s yielded %+v", model, got)
		}
		tokens = append(tokens, got.TokensPerCredit)
	}
	if tokens[0] == tokens[1] {
		t.Fatalf("changing reference did not change tokens per credit: %v", tokens)
	}
}

func TestCreditEquivalencesUseRequestedPluginAccount(t *testing.T) {
	settleHome(t)
	const spec, plugID, model = "opencode-test-credit-wallet", "test-credit-wallet", "wallet-model"
	const first, second = "one@example.test", "two@example.test"
	if err := os.MkdirAll(settings.Dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"plugins.json": `{"plugins":[{"spec":"` + spec + `"}]}`,
		"plugin-auth.json": `{"` + plugID + `":{"type":"oauth","accountId":"` + first + `"},` +
			`"` + plugID + `#two":{"type":"oauth","accountId":"` + second + `"}}`,
	} {
		if err := os.WriteFile(filepath.Join(settings.Dir(), name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	plugin.UseCached([]plugin.Provider{{
		ID: plugID, Spec: spec, Name: "Wallet",
		Models: []plugin.Model{{ID: model, Name: "Wallet Model"}},
		Accounts: []plugin.Account{
			{Key: plugID, Rates: map[string]float64{model: 2}},
			{Key: plugID + "#two", Rates: map[string]float64{model: 0.5}},
		},
	}})
	t.Cleanup(func() { plugin.UseCached(nil) })
	now := time.Now()
	id := provider.PluginID(plugID)
	saveCreditState(t, creditDailyState{Rates: map[string]creditRatePool{
		id: {Accounts: map[string]creditRate{
			first:  {Value: &provider.CreditValue{BaseUSDPerMillion: 3}},
			second: {Value: &provider.CreditValue{BaseUSDPerMillion: 4}},
		}},
	}})
	for _, tc := range []struct {
		account   string
		rate, usd float64
	}{{first, 2, 6}, {second, 0.5, 2}} {
		got := CreditEquivalences(id, tc.account, "", now).Models
		if len(got) != 1 || got[0].Model != model || got[0].CreditMultiplier != tc.rate ||
			got[0].USDPerMillion == nil || *got[0].USDPerMillion != tc.usd {
			t.Errorf("%s: models %+v, want %s at %g credits and $%g per million", tc.account, got, model, tc.rate, tc.usd)
		}
	}
	// WithCreditValues attaches CreditModels to local plugin cards and preserves
	// CreditModels already synced on remote peer cards.
	remoteRates := []provider.CreditModelRate{{Model: "remote-m", Name: "Remote Model", CreditMultiplier: 1.5}}
	qs := WithCreditValues([]provider.SubscriptionQuota{
		{Provider: id, User: first, Balance: "100 credits"},
		{Provider: id, User: second, Balance: "50 credits"},
		{Provider: "remote/wallet", User: "peer-user", From: "remote", Balance: "80 credits", CreditModels: remoteRates},
	})
	if len(qs[0].CreditModels) != 1 || qs[0].CreditModels[0].CreditMultiplier != 2 || qs[0].CreditModels[0].Name != "Wallet Model" ||
		qs[0].CreditModels[0].USDPerMillion == nil || *qs[0].CreditModels[0].USDPerMillion != 6 {
		t.Fatalf("local card[0] CreditModels = %+v", qs[0].CreditModels)
	}
	if len(qs[1].CreditModels) != 1 || qs[1].CreditModels[0].CreditMultiplier != 0.5 ||
		qs[1].CreditModels[0].USDPerMillion == nil || *qs[1].CreditModels[0].USDPerMillion != 2 {
		t.Fatalf("local card[1] CreditModels = %+v", qs[1].CreditModels)
	}
	if !reflect.DeepEqual(qs[2].CreditModels, remoteRates) {
		t.Fatalf("remote card CreditModels = %+v, want %+v", qs[2].CreditModels, remoteRates)
	}
}

func saveCreditState(t *testing.T, state creditDailyState) {
	t.Helper()
	path := creditDailyPath()
	b, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}
