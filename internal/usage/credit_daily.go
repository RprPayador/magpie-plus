package usage

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/edit"
	"github.com/yetone/magpie/internal/filelock"
	"github.com/yetone/magpie/internal/filememo"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/settings"
)

const (
	creditRefreshInterval = time.Hour
	creditFreshFor        = 72 * time.Hour
	creditMinimumCalls    = 10
	creditMinimumDebits   = 3
)

type creditSupplierIndex map[string]bool

func creditSuppliers() creditSupplierIndex {
	ids := creditSupplierIndex{"remote-magpie": true}
	for _, p := range provider.All() {
		if p.IsRemoteMagpie() {
			ids[p.ID] = true
		}
	}
	return ids
}

func (ids creditSupplierIndex) supplier(r Record) string {
	for _, raw := range []string{r.Upstream, r.RoutePath, r.Provider} {
		if strings.HasSuffix(strings.ToLower(raw), ":auto") || strings.HasSuffix(strings.ToLower(raw), "/auto") {
			continue // a route naming auto without the supplier it picked
		}
		path := provider.CanonicalProviderPath(raw)
		if id := path.Provider; id != "" && !ids[id] {
			return id
		}
	}
	// Older callers recorded a remote provider in Provider and the
	// forwarded supplier's route in Model ("supplier/model").
	first := provider.CanonicalProviderPath(r.Provider)
	if ids[first.Provider] || first.ViaAuto || strings.EqualFold(r.Provider, "auto") {
		if route := provider.CanonicalProviderPath(r.Requested); route.ViaAuto && route.Provider != "" && !ids[route.Provider] {
			return route.Provider
		}
		if id, _, ok := strings.Cut(r.Model, "/"); ok && id != "auto" && id != "group" && !ids[id] &&
			strings.HasSuffix(r.Requested, "/"+r.Model) {
			return provider.CanonicalProviderPath(id).Provider
		}
	}
	return ""
}

// DailyCreditSpend is the positive vendor receipts for one supplier and
// calendar day in the Usage view's time zone.
type DailyCreditSpend struct {
	Day      string  `json:"day"`
	Provider string  `json:"provider"`
	Credits  float64 `json:"credits"`
	Receipts int     `json:"receipts"`
}

type creditRate struct {
	Value    *provider.CreditValue    `json:"value,omitempty"`
	Exchange *provider.CreditExchange `json:"exchange,omitempty"`
}

type creditRatePool struct {
	creditRate
	Accounts map[string]creditRate `json:"accounts,omitempty"`
}

type creditDailyState struct {
	RefreshedAt time.Time                 `json:"refreshedAt"`
	Rates       map[string]creditRatePool `json:"rates"`
}

func creditDailyPath() string { return filepath.Join(filepath.Dir(Path()), "credit-rates.json") }

func readCreditDaily(path string) (creditDailyState, error) {
	return filememo.Read("credit-rates", path, func(b []byte) (creditDailyState, error) {
		var s creditDailyState
		err := json.Unmarshal(b, &s)
		return s, err
	})
}

// KeepCreditRates samples saved readings and the gateway log off the
// request path. It never polls a vendor.
func KeepCreditRates(ctx context.Context) {
	for ctx.Err() == nil {
		if err := refreshCreditDaily(Clock()); err != nil {
			log.Printf("credit rates: %v", err)
		}
		timer := time.NewTimer(creditRefreshInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func refreshCreditDaily(now time.Time) error {
	path := creditDailyPath()
	unlock, held := filelock.Lock(path+".lock", time.Second)
	defer unlock()
	if !held {
		return nil
	}
	state, err := readCreditDaily(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if now.Sub(state.RefreshedAt) < creditRefreshInterval {
		return nil
	}
	cards := slices.DeleteFunc(provider.CachedCards(now), func(q provider.SubscriptionQuota) bool { return !creditWallet(q) })
	if len(cards) == 0 {
		return nil
	}
	logs := readLogSnapshot()
	prices, renamed := apiPricer(), provider.UsageRenames()
	sample := func(span time.Duration) (creditCalibration, creditSampleWindow) {
		w := creditSampleWindow{now.Add(-span), now, creditMinimumCalls, creditMinimumDebits}
		return calibrateCredits(cards, w, provider.CreditQuotaHistories(w.from), prices, renamed,
			func(f func(Record)) { logs.visit(w.from, f) }), w
	}
	short, w := sample(72 * time.Hour)
	state.Rates, state.RefreshedAt = short.rates(w), now
	if sparseCreditRates(state.Rates) {
		wide, w := sample(7 * 24 * time.Hour)
		widenCreditRates(state.Rates, wide.rates(w))
	}
	b, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return edit.WriteAtomic(path, b)
}

func (e *creditEvidence) rate(w creditSampleWindow) creditRate {
	r := creditRate{Value: e.value(w)}
	if e.exchange.Calls > 0 {
		x := e.exchange
		if !e.pricedReceipts() || x.Calls*5 < e.calls*4 {
			x.USD, x.BaseUSD, x.BaseCredits, x.BaseCalls = 0, 0, 0, 0
		}
		r.Exchange = &x
	}
	return r
}

func (c creditCalibration) rates(w creditSampleWindow) map[string]creditRatePool {
	rates := make(map[string]creditRatePool, len(c.providers))
	for id, e := range c.providers {
		rates[id] = creditRatePool{creditRate: e.rate(w), Accounts: map[string]creditRate{}}
	}
	for key, e := range c.accounts {
		rates[key.provider].Accounts[key.user] = e.rate(w)
	}
	return rates
}

func sparseCreditRates(rates map[string]creditRatePool) bool {
	sparse := func(r creditRate) bool { return r.Value == nil || r.Value.Calls < 25 || r.Value.SampleCredits < 15 }
	for _, pool := range rates {
		if sparse(pool.creditRate) {
			return true
		}
		for _, r := range pool.Accounts {
			if sparse(r) {
				return true
			}
		}
	}
	return false
}

func widenCreditRates(short, wide map[string]creditRatePool) {
	choose := func(a, b creditRate) creditRate {
		if b.Value != nil && (a.Value == nil ||
			b.Value.Calls >= a.Value.Calls && b.Value.SampleCredits >= a.Value.SampleCredits &&
				(b.Value.Calls > a.Value.Calls || b.Value.SampleCredits > a.Value.SampleCredits)) {
			return b
		}
		if a.Value == nil && a.Exchange == nil {
			return b // keep evidence that this account has its own receipts
		}
		return a
	}
	for id, p := range short {
		other := wide[id]
		p.creditRate = choose(p.creditRate, other.creditRate)
		for user, r := range p.Accounts {
			p.Accounts[user] = choose(r, other.Accounts[user])
		}
		short[id] = p
	}
}

func (s creditDailyState) rateFor(id, user string) creditRate {
	pool := s.Rates[id]
	if own := pool.Accounts[creditAccountOf(id, user).user]; own.Exchange != nil || own.Value != nil {
		return own
	}
	return pool.creditRate
}

func freshCreditRate(v *provider.CreditValue, now time.Time) bool {
	return v != nil && !v.SampledAt.IsZero() && !v.SampledAt.After(now) && now.Sub(v.SampledAt) <= creditFreshFor
}

// CreditUSDPerCredit is a routing estimate from evidence for this account
// or, for accounts without receipts of their own, the provider's aggregate.
func CreditUSDPerCredit(id, user string, now time.Time) (float64, bool) {
	s, err := readCreditDaily(creditDailyPath())
	if err != nil {
		return 0, false
	}
	v := s.rateFor(id, user).Value
	if !freshCreditRate(v, now) {
		return 0, false
	}
	return v.USDPerCredit, positive(v.USDPerCredit)
}

func WithCreditValues(cards []provider.SubscriptionQuota) []provider.SubscriptionQuota {
	if !slices.ContainsFunc(cards, creditWallet) {
		return cards
	}
	s, err := readCreditDaily(creditDailyPath())
	now := Clock()
	out := slices.Clone(cards)
	provs := map[string]*provider.Provider{}
	same := settings.Shared().ModelSameAs
	for i, q := range out {
		if !creditWallet(q) {
			continue
		}
		if err == nil && q.From == "" {
			// Attach account evidence here. A provider aggregate pools receipts
			// across plans and units; the Overview can build a compatible
			// fallback from accounts whose current units and plans it knows.
			if r := s.Rates[q.Provider].Accounts[creditAccountOf(q.Provider, q.User).user]; r.Value != nil || r.Exchange != nil {
				out[i].CreditValue, out[i].CreditExchange = r.Value, r.Exchange
			}
		}
		if q.From == "" && len(out[i].CreditModels) == 0 {
			p, ok := provs[q.Provider]
			if !ok {
				if found, ferr := provider.Find(q.Provider); ferr == nil {
					p = found
				}
				provs[q.Provider] = p
			}
			if p != nil && p.IsPlugin() {
				val := out[i].CreditValue
				if (val == nil || !positive(val.BaseUSDPerMillion)) && err == nil {
					if pool := s.Rates[q.Provider].Value; pool != nil && positive(pool.BaseUSDPerMillion) {
						val = pool
					}
				}
				out[i].CreditModels = pluginCreditModels(p, q.User, val, same, now)
			}
		}
	}
	return out
}
