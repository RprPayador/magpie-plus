package provider

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// CreditBatch is a grant the vendor includes in a credit window.
type CreditBatch struct {
	ID        string     `json:"id,omitempty"`
	Left      float64    `json:"left"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	Label     string     `json:"label,omitempty"`
	Permanent bool       `json:"permanent,omitempty"`
	Estimated bool       `json:"estimated,omitempty"`
}

// CreditExchange separates the number of receipts from how many could be
// priced. Its USD and priced credits are drawn from the same receipts.
type CreditExchange struct {
	Calls         int     `json:"calls"`
	PricedCalls   int     `json:"pricedCalls"`
	ActualCredits float64 `json:"actualCredits"`
	PricedCredits float64 `json:"pricedCredits"`
	USD           float64 `json:"usd,omitempty"`
	BaseCalls     int     `json:"baseCalls,omitempty"`
	BaseUSD       float64 `json:"baseUSD,omitempty"`
	BaseCredits   float64 `json:"baseCredits,omitempty"`
}

type CreditValue struct {
	SampledAt         time.Time  `json:"sampledAt"`
	BaseSampledAt     *time.Time `json:"baseSampledAt,omitempty"`
	USDPerCredit      float64    `json:"usdPerCredit"`
	BaseUSDPerCredit  float64    `json:"baseUSDPerCredit,omitempty"`
	BaseUSDPerMillion float64    `json:"baseUSDPerMillion,omitempty"`
	SampleUSD         float64    `json:"sampleUSD"`
	SampleCredits     float64    `json:"sampleCredits"`
	Calls             int        `json:"calls"`
	Basis             string     `json:"basis"`
}

// CreditModelRate is a credit-wallet model's multiplier and optional
// calibrated or official USD-per-million reference, synced across peer Magpies.
type CreditModelRate struct {
	Model                 string   `json:"model"`
	Name                  string   `json:"name,omitempty"`
	CreditMultiplier      float64  `json:"creditMultiplier"`
	USDPerMillion         *float64 `json:"usdPerMillion,omitempty"`
	OfficialUSDPerMillion *float64 `json:"officialUsdPerMillion,omitempty"`
}

// CreditUnit accepts plan credits and points, including a displayed balance
// with a number beside the unit.
func CreditUnit(s string) bool {
	return creditUnit(s) == "credits" || strings.Contains(strings.ToLower(s), "point")
}

// CreditWindowFor picks the wallet's whole before any breakdown of it.
func CreditWindowFor(q SubscriptionQuota) (QuotaWindow, bool) {
	var best QuotaWindow
	for _, w := range q.Windows {
		if w.Text || w.Unlimited || w.Family != "" || !CreditUnit(w.Unit) || w.Limit <= 0 && w.Balance == nil {
			continue
		}
		switch strings.ToLower(w.Name) {
		case "total credits", "total points", "总积分", "累计积分":
			return w, true
		}
		if best.Name == "" || best.Aside && !w.Aside {
			best = w
		}
	}
	return best, best.Name != ""
}

// creditGrantEvidence records the configuration without the moving balance.
// Unidentified or estimated grants can still tell us when a debit is unsafe.
func creditGrantEvidence(w QuotaWindow) (identity, expiries string) {
	type grant struct{ ID, Label, Ends string }
	var keys, ends []string
	identified := len(w.CreditBatches) > 0
	for _, b := range w.CreditBatches {
		var end string
		if b.ExpiresAt != nil {
			end = b.ExpiresAt.UTC().Format(time.RFC3339Nano)
			ends = append(ends, end)
		}
		if b.Estimated || b.ID == "" && (end == "" || b.Label == "") {
			identified = false
		}
		key, _ := json.Marshal(grant{b.ID, b.Label, end})
		keys = append(keys, string(key))
	}
	if w.RunsOutAt != nil {
		ends = append(ends, w.RunsOutAt.UTC().Format(time.RFC3339Nano))
	}
	slices.Sort(ends)
	if identified {
		slices.Sort(keys)
		hash := sha256.Sum256([]byte(strings.Join(keys, "\n")))
		identity = hex.EncodeToString(hash[:])
	}
	return identity, strings.Join(slices.Compact(ends), " ")
}

// CreditModelRate reads a plugin's exact model rate. An explicit free model
// returns zero with ok set, whereas an unlisted rate is unknown.
func (p Provider) CreditModelRate(model string) (rate float64, ok bool) {
	return p.PlanCreditRate(model)
}
