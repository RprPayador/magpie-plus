package usage

import (
	"math"
	"slices"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
)

const creditBalanceSampleWindow = 6 * time.Hour

type creditAccount struct{ provider, user string }

func creditAccountOf(id, user string) creditAccount {
	return creditAccount{id, strings.ToLower(strings.TrimSpace(user))}
}

func creditWallet(q provider.SubscriptionQuota) bool {
	_, hasWindow := provider.CreditWindowFor(q)
	return q.Error == "" && q.From == "" && (hasWindow || provider.CreditUnit(q.Balance))
}

type creditSample struct {
	usd, credits                      float64
	calls                             int
	at                                time.Time
	referenceTokens, referenceBaseUSD float64
}

func (s *creditSample) add(o creditSample) {
	s.usd += o.usd
	s.credits += o.credits
	s.calls += o.calls
	s.referenceTokens += o.referenceTokens
	s.referenceBaseUSD += o.referenceBaseUSD
	if o.at.After(s.at) {
		s.at = o.at
	}
}

func (s creditSample) value(basis string, base creditSample) *provider.CreditValue {
	if !positive(s.usd) || !positive(s.credits) {
		return nil
	}
	v := &provider.CreditValue{USDPerCredit: s.usd / s.credits, SampleUSD: s.usd, SampleCredits: s.credits,
		Calls: s.calls, Basis: basis, SampledAt: s.at}
	if positive(base.credits) {
		v.BaseUSDPerCredit = base.usd / base.credits
		v.BaseSampledAt = &base.at
	}
	if positive(base.referenceTokens) {
		v.BaseUSDPerMillion = base.referenceBaseUSD / base.referenceTokens * 1e6
	}
	return v
}

func positive(n float64) bool { return n > 0 && !math.IsInf(n, 0) }

func pricedCreditCall(usd, multiplier, usdPerMillion float64, at time.Time) creditSample {
	s := creditSample{usd: usd, calls: 1, at: at}
	if positive(multiplier) && positive(usdPerMillion) {
		// Express the observed cost as tokens at this model's reference mix,
		// and its tariff as dollars at the vendor's 1x multiplier.
		s.referenceTokens = usd / usdPerMillion * 1e6
		s.referenceBaseUSD = usd / multiplier
	}
	return s
}

type creditInterval struct {
	start, end time.Time
	credits    float64
	calls      creditSample
	// No list price means no defensible upper bound on the omitted USD.
	unpriced bool
	drained  bool
	rate     float64
	mixed    bool
	receipts float64
}

func (i *creditInterval) add(call creditSample, rate float64) {
	i.mixed = i.mixed || !positive(rate) || i.calls.calls > 0 && rate != i.rate
	i.rate = rate
	i.calls.add(call)
}

func creditTimeEqual(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}

func crossesCreditExpiry(from, until time.Time, dates ...string) bool {
	for _, date := range dates {
		for _, text := range strings.Fields(date) {
			at, err := time.Parse(time.RFC3339Nano, text)
			if err == nil && !at.Before(from) && !at.After(until) {
				return true
			}
		}
	}
	return false
}

func sameCreditGrant(a, b provider.QuotaPoint) bool {
	return a.CreditLimit == b.CreditLimit && a.CreditGrants == b.CreditGrants && a.CreditExpiry == b.CreditExpiry
}

// Old percentages use a limit only when readings on both sides establish the
// same grant and reset, with an unbroken sequence of decreases between them.
func backfillCreditLimits(points []provider.QuotaPoint) []provider.QuotaPoint {
	var out []provider.QuotaPoint
	for left := 0; left+2 < len(points); left++ {
		a := points[left]
		if !positive(a.CreditLimit) || a.CreditGrants == "" || points[left+1].CreditLimit != 0 {
			continue
		}
		right := left + 1
		for right < len(points) && points[right].CreditLimit == 0 && points[right].CreditBalance == nil &&
			points[right].CreditGrants == "" && points[right].CreditExpiry == "" &&
			creditTimeEqual(a.ResetsAt, points[right].ResetsAt) && points[right].Left <= points[right-1].Left {
			right++
		}
		if right == left+1 || right == len(points) || !sameCreditGrant(a, points[right]) ||
			!creditTimeEqual(a.ResetsAt, points[right].ResetsAt) || points[right].Left > points[right-1].Left {
			continue
		}
		if out == nil {
			out = slices.Clone(points)
		}
		for j := left + 1; j < right; j++ {
			out[j].CreditLimit, out[j].CreditGrants, out[j].CreditExpiry = a.CreditLimit, a.CreditGrants, a.CreditExpiry
		}
		left = right - 1
	}
	if out != nil {
		return out
	}
	return points
}

func quotaCreditDebit(a, b provider.QuotaPoint) float64 {
	if !sameCreditGrant(a, b) || crossesCreditExpiry(a.At, b.At, a.CreditExpiry, b.CreditExpiry) {
		return 0
	}
	if a.ResetsAt != nil && !a.ResetsAt.After(b.At) || b.ResetsAt != nil && !b.ResetsAt.After(b.At) {
		return 0
	}
	if !creditTimeEqual(a.ResetsAt, b.ResetsAt) {
		// Both readings must still name the same grants, with both reset
		// boundaries present in that schedule. A current batch count
		// cannot establish what happened between historical readings.
		if a.CreditGrants == "" || a.ResetsAt == nil || b.ResetsAt == nil || !b.ResetsAt.After(*a.ResetsAt) ||
			!crossesCreditExpiry(*a.ResetsAt, *a.ResetsAt, a.CreditExpiry) ||
			!crossesCreditExpiry(*b.ResetsAt, *b.ResetsAt, b.CreditExpiry) {
			return 0
		}
	}
	if a.CreditBalance != nil && b.CreditBalance != nil {
		return *a.CreditBalance - *b.CreditBalance
	}
	if a.CreditBalance != nil || b.CreditBalance != nil {
		return 0
	}
	return (a.Left - b.Left) * a.CreditLimit / 100
}

type creditSampleWindow struct {
	from, until            time.Time
	minCalls, minIntervals int
}

func (w creditSampleWindow) interval(a, b time.Time) bool {
	return !a.Before(w.from) && !b.After(w.until) && b.After(a) && b.Sub(a) <= creditBalanceSampleWindow
}

func creditIntervals(q provider.SubscriptionQuota, lines []provider.QuotaLine, w creditSampleWindow) []creditInterval {
	name := provider.CreditBalanceLine
	if wallet, ok := provider.CreditWindowFor(q); ok {
		name = wallet.LineName()
	}
	var out []creditInterval
	for _, line := range lines {
		if line.Name != name {
			continue
		}
		points := backfillCreditLimits(line.Points)
		for i := 1; i < len(points); i++ {
			a, b := points[i-1], points[i]
			if !w.interval(a.At, b.At) {
				continue
			}
			if debit := quotaCreditDebit(a, b); positive(debit) {
				drained := b.Left == 0
				if b.CreditBalance != nil {
					drained = *b.CreditBalance == 0
				}
				out = append(out, creditInterval{start: a.At, end: b.At, credits: debit, drained: drained})
			}
		}
		break
	}
	return out
}

type creditEvidence struct {
	exchange provider.CreditExchange
	exact    creditSample
	base     creditSample
	calls    int
	debits   []creditInterval
	balance  creditBalanceEvidence
}

func (e *creditEvidence) receipt(call creditSample, charged, multiplier float64, priced bool) {
	e.exchange.Calls++
	e.exchange.ActualCredits += charged
	if !priced {
		return
	}
	e.exchange.PricedCalls++
	e.exchange.PricedCredits += charged
	e.exchange.USD += call.usd
	call.credits = charged
	e.exact.add(call)
	if positive(multiplier) {
		e.exchange.BaseCalls++
		e.exchange.BaseUSD += call.usd
		e.exchange.BaseCredits += charged / multiplier
		call.credits = charged / multiplier
		e.base.add(call)
	}
}

func (e *creditEvidence) pricedReceipts() bool {
	x := e.exchange
	return x.Calls > 0 && x.PricedCalls*5 >= x.Calls*4 && x.PricedCredits >= .8*x.ActualCredits
}

func (e *creditEvidence) value(w creditSampleWindow) *provider.CreditValue {
	if e.exact.calls >= w.minCalls && e.exchange.Calls*5 >= e.calls*4 && e.pricedReceipts() {
		var base creditSample
		if e.base.calls >= w.minCalls && e.base.calls*5 >= e.exact.calls*4 {
			base = e.base
		}
		return e.exact.value("provider-receipt", base)
	}
	return e.balance.value(w)
}

type creditBalanceEvidence struct {
	sample, base creditSample
	n, baseN     int
}

func (e *creditBalanceEvidence) add(o creditBalanceEvidence) {
	e.sample.add(o.sample)
	e.base.add(o.base)
	e.n += o.n
	e.baseN += o.baseN
}

func (e creditBalanceEvidence) value(w creditSampleWindow) *provider.CreditValue {
	if e.n < w.minIntervals || e.sample.calls < w.minCalls {
		return nil
	}
	if e.baseN < w.minIntervals || e.base.calls < w.minCalls {
		e.base = creditSample{}
	}
	return e.sample.value("balance-change", e.base)
}

func balanceCreditEvidence(debits []creditInterval) creditBalanceEvidence {
	valid := slices.DeleteFunc(slices.Clone(debits), func(d creditInterval) bool {
		// An empty wallet without matching receipts may be a vanished grant.
		return d.unpriced || !positive(d.calls.usd) || !positive(d.credits) || d.receipts > d.credits*1.05 ||
			d.drained && d.receipts < d.credits*.95
	})
	rates := make([]float64, 0, len(valid))
	for _, d := range valid {
		rates = append(rates, d.calls.usd/d.credits)
	}
	slices.Sort(rates)
	var e creditBalanceEvidence
	for _, d := range valid {
		if len(rates) >= 3 {
			rate, median := d.calls.usd/d.credits, rates[len(rates)/2]
			if rate < median/10 || rate > 10*median {
				continue
			}
		}
		s := d.calls
		s.credits = d.credits
		e.sample.add(s)
		e.n++
		if !d.mixed {
			s.credits /= d.rate
			e.base.add(s)
			e.baseN++
		}
	}
	return e
}

type creditCalibration struct {
	accounts  map[creditAccount]*creditEvidence
	providers map[string]*creditEvidence
}

func calibrateCredits(cards []provider.SubscriptionQuota, w creditSampleWindow, history []provider.QuotaHistory,
	price func(Record) *catalog.Price,
	renamed provider.Renames, read func(func(Record))) creditCalibration {
	c := creditCalibration{map[creditAccount]*creditEvidence{}, map[string]*creditEvidence{}}
	lines := map[creditAccount][]provider.QuotaLine{}
	for _, h := range history {
		lines[creditAccountOf(h.Provider, h.User)] = h.Lines
	}
	for _, q := range cards {
		if !creditWallet(q) {
			continue
		}
		key := creditAccountOf(q.Provider, q.User)
		c.accounts[key] = &creditEvidence{debits: creditIntervals(q, lines[key], w)}
		if c.providers[key.provider] == nil {
			c.providers[key.provider] = &creditEvidence{}
		}
	}
	cleared := readCleared()
	suppliers := creditSuppliers()
	read(func(r Record) {
		if r.IsReported() || r.IsProbe() || r.IsRejected() || r.Status < 200 || r.Status >= 300 ||
			r.Time.Before(w.from) || !r.Time.Before(w.until) {
			return
		}
		r.renameBy(renamed)
		if cleared.hides(&r) {
			return
		}
		id := provider.CanonicalProviderPath(r.Provider).Provider
		pool := c.providers[id]
		// A relay's account belongs to its own provider. Only the supplier's
		// row can establish which wallet's balance was debited.
		if pool == nil || suppliers[id] {
			return
		}
		account := c.accounts[creditAccountOf(id, r.Account())]
		if account == nil {
			return
		}
		charged := r.creditCharge()
		if charged != nil && !positive(*charged) ||
			charged == nil && r.CreditMultiplierSource == "catalog" && r.CreditMultiplier == 0 {
			return
		}
		account.calls++
		pool.calls++
		pr := price(r)
		var usd, weighted float64
		if pr != nil {
			usd = pricedTokens(*pr, r.Time, r.cacheNotCounted(), r.Input, r.Output, r.CacheRead, r.CacheWrite, r.CacheWrite1h)
			weighted = WeightedUSDPerMillion(*pr, r.Time)
		}
		priced := positive(usd)
		call := pricedCreditCall(usd, r.CreditMultiplier, weighted, r.Time)
		if charged != nil {
			account.receipt(call, *charged, r.CreditMultiplier, priced)
			pool.receipt(call, *charged, r.CreditMultiplier, priced)
		}
		i, _ := slices.BinarySearchFunc(account.debits, r.Time, func(d creditInterval, t time.Time) int { return d.end.Compare(t) })
		if i < len(account.debits) && r.Time.After(account.debits[i].start) {
			d := &account.debits[i]
			d.unpriced = d.unpriced || !priced
			if priced {
				d.add(call, r.CreditMultiplier)
			}
			if charged != nil {
				d.receipts += *charged
			}
		}
	})
	for key, account := range c.accounts {
		account.balance = balanceCreditEvidence(account.debits)
		c.providers[key.provider].balance.add(account.balance)
	}
	return c
}
