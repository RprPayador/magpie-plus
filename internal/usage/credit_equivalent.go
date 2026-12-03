package usage

import (
	"cmp"
	"slices"
	"time"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
)

const (
	referenceInput = .045
	referenceRead  = .95
	referenceOut   = .005
)

// WeightedUSDPerMillion prices the fixed reference mix at the maker's base
// context tier and scheduled peak rate. If no cache price is listed, the
// reference charges those tokens at the full input price.
func WeightedUSDPerMillion(price catalog.Price, at time.Time) float64 {
	p := price.In(at)
	read := p.CacheRead
	if read <= 0 {
		read = p.Input
	}
	return referenceInput*p.Input + referenceRead*read + referenceOut*p.Output
}

type EquivalentPrice struct {
	Model         string        `json:"model"`
	Name          string        `json:"name"`
	Price         catalog.Price `json:"price"`
	USDPerMillion float64       `json:"usdPerMillion"`
}

type CreditModelEquivalent struct {
	Model               string   `json:"model"`
	CreditMultiplier    float64  `json:"creditMultiplier"`
	USDPerMillion       *float64 `json:"usdPerMillion,omitempty"`
	EffectiveMultiplier *float64 `json:"effectiveMultiplier,omitempty"`
}

type CreditEquivalence struct {
	References      []EquivalentPrice       `json:"references"`
	Reference       *EquivalentPrice        `json:"reference,omitempty"`
	Value           *provider.CreditValue   `json:"value,omitempty"`
	TokensPerCredit float64                 `json:"tokensPerCredit,omitempty"`
	Models          []CreditModelEquivalent `json:"models"`
}

func referencePrice(model, name string, at time.Time) (EquivalentPrice, bool) {
	price, known := provider.MakerPrice(model)
	weighted := WeightedUSDPerMillion(price, at)
	return EquivalentPrice{Model: model, Name: name, Price: price, USDPerMillion: weighted}, known && positive(weighted)
}

func tokensPerCredit(usdPerCredit, usdPerMillion float64) float64 {
	if !positive(usdPerCredit) || !positive(usdPerMillion) {
		return 0
	}
	return usdPerCredit / usdPerMillion * 1e6
}

// CreditEquivalences gives callers a choice of references and the account's
// exchange at the chosen reference's official API price.
func CreditEquivalences(id, user, reference string, at time.Time) CreditEquivalence {
	out := CreditEquivalence{References: []EquivalentPrice{}, Models: []CreditModelEquivalent{}}
	state, _ := readCreditDaily(creditDailyPath())
	out.Value = state.rateFor(id, user).Value
	seen := map[string]bool{}
	for _, e := range provider.Served() {
		if e.Group != "" || seen[e.Model] || e.Model == "" {
			continue
		}
		seen[e.Model] = true
		if ref, ok := referencePrice(e.Model, cmp.Or(e.Plain, e.Name, e.Model), at); ok {
			out.References = append(out.References, ref)
		}
	}
	if reference != "" && !seen[reference] {
		if ref, ok := referencePrice(reference, reference, at); ok {
			out.References = append(out.References, ref)
		}
	}
	slices.SortFunc(out.References, func(a, b EquivalentPrice) int { return cmp.Compare(a.Model, b.Model) })
	for i := range out.References {
		if out.References[i].Model == reference || reference == "" {
			out.Reference = &out.References[i]
			break
		}
	}
	if out.Value != nil && out.Reference != nil {
		out.TokensPerCredit = tokensPerCredit(out.Value.USDPerCredit, out.Reference.USDPerMillion)
	}
	if p, err := provider.Find(id); err == nil && p.IsPlugin() {
		for _, m := range p.Available() {
			rate, known := p.CurrentCreditRate(m.ID, cmp.Or(user, p.Account.User))
			if !known {
				continue
			}
			out.Models = append(out.Models, creditModelEquivalent(m.ID, rate, out.Value, out.Reference))
		}
	}
	return out
}

func creditModelEquivalent(model string, rate float64, value *provider.CreditValue, reference *EquivalentPrice) CreditModelEquivalent {
	v := CreditModelEquivalent{Model: model, CreditMultiplier: rate}
	if rate == 0 || value != nil && positive(value.BaseUSDPerMillion) {
		usd := 0.0
		if rate > 0 {
			usd = rate * value.BaseUSDPerMillion
		}
		v.USDPerMillion = &usd
		if reference != nil {
			multiplier := usd / reference.USDPerMillion
			v.EffectiveMultiplier = &multiplier
		}
	}
	return v
}

// EffectiveCreditPrice is the maker tariff scaled to a credit wallet's
// observed cost at the reference mix. It only prices a known credit model
// whose base-rate evidence is fresh enough to guide routing.
func EffectiveCreditPrice(p provider.Provider, model string, now time.Time) (catalog.Price, bool) {
	usd, ok := EffectiveCreditCost(p, model, now)
	if !ok || usd == 0 {
		return catalog.Price{}, ok
	}
	ref, ok := referencePrice(model, model, now)
	if !ok {
		return catalog.Price{}, false
	}
	return ref.Price.Times(usd / ref.USDPerMillion), true
}

// EffectiveCreditCost is the calibrated USD per million tokens. It does
// not require a maker tariff for the model to compare wallet costs.
func EffectiveCreditCost(p provider.Provider, model string, now time.Time) (float64, bool) {
	rate, ok := p.CreditModelRate(model)
	if !ok {
		return 0, false
	}
	if rate == 0 {
		return 0, true
	}
	state, err := readCreditDaily(creditDailyPath())
	if err != nil {
		return 0, false
	}
	v := state.rateFor(p.ID, p.Account.User).Value
	if !freshCreditRate(v, now) || v.BaseSampledAt == nil || v.BaseSampledAt.After(now) ||
		now.Sub(*v.BaseSampledAt) > creditFreshFor || !positive(v.BaseUSDPerMillion) {
		return 0, false
	}
	return rate * v.BaseUSDPerMillion, true
}
