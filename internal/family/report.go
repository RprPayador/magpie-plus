package family

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
)

const (
	Basis            = "agy-bound-week-usd-v3"
	Week             = 7 * 24 * time.Hour
	weekMS           = int64(Week / time.Millisecond)
	historyLimit     = 4
	BucketSeconds    = 1800
	maxWindowBuckets = 400
)

type UsageBucket struct {
	At           int64   `json:"at"`
	Input        float64 `json:"input,omitempty"`
	Output       float64 `json:"output,omitempty"`
	Cache        float64 `json:"cache,omitempty"`
	InputTokens  int64   `json:"inputTokens,omitempty"`
	OutputTokens int64   `json:"outputTokens,omitempty"`
	CacheTokens  int64   `json:"cacheTokens,omitempty"`
}

func (bucket UsageBucket) USD() float64 {
	return bucket.Input + bucket.Output + bucket.Cache
}

func (bucket UsageBucket) TotalTokens() int64 {
	return bucket.InputTokens + bucket.OutputTokens + bucket.CacheTokens
}

func (bucket UsageBucket) valid() bool {
	if bucket.At <= 0 {
		return false
	}
	if !(bucket.Input >= 0 && bucket.Output >= 0 && bucket.Cache >= 0) {
		return false
	}
	usdVal := bucket.USD()
	if !(usdVal >= 0 && usdVal <= 1e8) {
		return false
	}
	if bucket.InputTokens < 0 || bucket.OutputTokens < 0 || bucket.CacheTokens < 0 || bucket.TotalTokens() > 1e14 {
		return false
	}
	return true
}

type Amount struct {
	Input        float64       `json:"input"`
	Output       float64       `json:"output"`
	Cache        float64       `json:"cache"`
	InputTokens  int64         `json:"inputTokens,omitempty"`
	OutputTokens int64         `json:"outputTokens,omitempty"`
	CacheTokens  int64         `json:"cacheTokens,omitempty"`
	Unpriced     int           `json:"unpriced"`
	Incomplete   bool          `json:"incomplete,omitempty"`
	Overlap      bool          `json:"overlap,omitempty"`
	Retained     bool          `json:"retained,omitempty"`
	Models       []ModelAmount `json:"models,omitempty"`
}

type ModelAmount struct {
	Model string `json:"model"`
	Amount
}

func (amount Amount) USD() float64 { return amount.Input + amount.Output + amount.Cache }

func (amount Amount) TotalTokens() int64 {
	return amount.InputTokens + amount.OutputTokens + amount.CacheTokens
}

func (amount *Amount) addModel(model string, part Amount) {
	if model == "" || part.USD() == 0 && part.TotalTokens() == 0 && part.Unpriced == 0 {
		return
	}
	norm := strings.ToLower(strings.TrimSpace(model))
	for index := range amount.Models {
		if strings.ToLower(strings.TrimSpace(amount.Models[index].Model)) == norm {
			amount.Models[index].Input += part.Input
			amount.Models[index].Output += part.Output
			amount.Models[index].Cache += part.Cache
			amount.Models[index].InputTokens += part.InputTokens
			amount.Models[index].OutputTokens += part.OutputTokens
			amount.Models[index].CacheTokens += part.CacheTokens
			amount.Models[index].Unpriced += part.Unpriced
			amount.Models[index].Incomplete = amount.Models[index].Incomplete || part.Incomplete
			amount.Models[index].Overlap = amount.Models[index].Overlap || part.Overlap
			amount.Models[index].Retained = amount.Models[index].Retained || part.Retained
			return
		}
	}
	part.Models = nil
	amount.Models = append(amount.Models, ModelAmount{Model: strings.TrimSpace(model), Amount: part})
}

func (amount *Amount) add(other Amount) {
	amount.Input += other.Input
	amount.Output += other.Output
	amount.Cache += other.Cache
	amount.InputTokens += other.InputTokens
	amount.OutputTokens += other.OutputTokens
	amount.CacheTokens += other.CacheTokens
	amount.Unpriced += other.Unpriced
	amount.Incomplete = amount.Incomplete || other.Incomplete
	amount.Overlap = amount.Overlap || other.Overlap
	amount.Retained = amount.Retained || other.Retained
	for _, model := range other.Models {
		amount.addModel(model.Model, model.Amount)
	}
}

type Closed struct {
	Start    int64   `json:"start"`
	End      int64   `json:"end"`
	Estimate float64 `json:"estimate,omitempty"`
	Amount
}

type Window struct {
	Pool      string        `json:"pool"`
	Codes     []string      `json:"codes"`
	Read      int64         `json:"read"`
	Reset     int64         `json:"reset"`
	Used      *float64      `json:"used"`
	Conflict  bool          `json:"conflict,omitempty"`
	Recovered bool          `json:"recovered,omitempty"`
	Last      int64         `json:"last"`
	AtRead    float64       `json:"atRead"`
	Previous  []Closed      `json:"previous,omitempty"`
	Buckets   []UsageBucket `json:"buckets,omitempty"`
	// CoverageFrom is the server's authorization start for this reading.
	// It is persisted with the ledger and never accepted from a client.
	CoverageFrom int64 `json:"coverageFrom,omitempty"`
	Amount
}

type Snapshot struct {
	Basis   string   `json:"basis"`
	At      int64    `json:"at"`
	Windows []Window `json:"windows"`
}

type FamilyRefreshStatus struct {
	Mode          string `json:"mode,omitempty"`
	Source        string `json:"source,omitempty"`
	UpdatedAt     int64  `json:"updatedAt,omitempty"`
	Message       string `json:"message,omitempty"`
	NeedsLogin    bool   `json:"needsLogin,omitempty"`
	Refreshing    bool   `json:"refreshing,omitempty"`
	Reason        string `json:"reason,omitempty"`
	Cooldown      bool   `json:"cooldown,omitempty"`
	CooldownUntil int64  `json:"cooldownUntil,omitempty"`
	Egress        string `json:"egress,omitempty"`
}

type MemberPoint struct {
	At              int64    `json:"at"`
	USD             float64  `json:"usd"`
	DeltaUSD        float64  `json:"deltaUsd,omitempty"`
	InputTokens     int64    `json:"inputTokens,omitempty"`
	OutputTokens    int64    `json:"outputTokens,omitempty"`
	CacheTokens     int64    `json:"cacheTokens,omitempty"`
	TotalTokens     int64    `json:"totalTokens,omitempty"`
	EstimatedTokens bool     `json:"estimatedTokens,omitempty"`
	PoolUsed        *float64 `json:"poolUsed,omitempty"`
	WindowPct       *float64 `json:"windowPct,omitempty"`
}

type MemberDeviceUsage struct {
	DeviceID             string  `json:"deviceId"`
	Label                string  `json:"label,omitempty"`
	USD                  float64 `json:"usd"`
	TotalTokens          int64   `json:"totalTokens,omitempty"`
	EstimatedTokens      bool    `json:"estimatedTokens,omitempty"`
	LastReportAt         int64   `json:"lastReportAt,omitempty"`
	Online               bool    `json:"online"`
	Client               string  `json:"client,omitempty"`
	Version              string  `json:"version,omitempty"`
	State                string  `json:"state,omitempty"`
	LastSeen             int64   `json:"lastSeen,omitempty"`
	IntegrityStatus      string  `json:"integrityStatus,omitempty"`
	IntegrityReason      string  `json:"integrityReason,omitempty"`
	IntegrityHash        string  `json:"integrityHash,omitempty"`
	IntegrityRejectCount int     `json:"integrityRejectCount,omitempty"`
	amount               Amount
}

type Member struct {
	Name                 string              `json:"name"`
	At                   int64               `json:"at"`
	Codes                []string            `json:"codes"`
	Coverage             string              `json:"coverage,omitempty"`
	Reasons              []string            `json:"reasons,omitempty"`
	Salutation           string              `json:"salutation,omitempty"`
	Alias                string              `json:"alias,omitempty"`
	Product              string              `json:"product,omitempty"`
	TermStart            string              `json:"termStart,omitempty"`
	TermEnd              string              `json:"termEnd,omitempty"`
	Client               string              `json:"client,omitempty"`
	ClientState          string              `json:"clientState,omitempty"`
	LastSeen             int64               `json:"lastSeen,omitempty"`
	AccessState          string              `json:"accessState,omitempty"`
	IntegrityStatus      string              `json:"integrityStatus,omitempty"`
	IntegrityReason      string              `json:"integrityReason,omitempty"`
	IntegrityHash        string              `json:"integrityHash,omitempty"`
	IntegrityRejectCount int                 `json:"integrityRejectCount,omitempty"`
	WindowPct            *float64            `json:"windowPct,omitempty"`
	WindowPctBasis       string              `json:"windowPctBasis,omitempty"`
	SharePct             *float64            `json:"sharePct,omitempty"`
	TotalTokens          int64               `json:"totalTokens,omitempty"`
	EstimatedTokens      bool                `json:"estimatedTokens,omitempty"`
	TimelineSource       string              `json:"timelineSource,omitempty"`
	Timeline             []MemberPoint       `json:"timeline,omitempty"`
	QuotaLimitX          float64             `json:"quotaLimitX,omitempty"`
	QuotaLimitPct        float64             `json:"quotaLimitPct,omitempty"`
	QuotaLimitUsedPct    *float64            `json:"quotaLimitUsedPct,omitempty"`
	OverQuotaLimit       bool                `json:"overQuotaLimit,omitempty"`
	DeviceCount          int                 `json:"deviceCount,omitempty"`
	Devices              []MemberDeviceUsage `json:"devices,omitempty"`
	buckets              []UsageBucket
	Amount
}

type Pool struct {
	Name             string             `json:"name"`
	Start            int64              `json:"start"`
	Reset            int64              `json:"reset"`
	Read             int64              `json:"read"`
	Used             *float64           `json:"used,omitempty"`
	SessionUsed      *float64           `json:"sessionUsed,omitempty"`
	SessionReset     int64              `json:"sessionReset,omitempty"`
	QuotaSource      string             `json:"quotaSource,omitempty"`
	QuotaRead        int64              `json:"quotaRead,omitempty"`
	QuotaReadAt      int64              `json:"quotaReadAt,omitempty"`
	LastUsageAt      int64              `json:"lastUsageAt,omitempty"`
	QuotaBehindUsage bool               `json:"quotaBehindUsage,omitempty"`
	QuotaLagSeconds  int64              `json:"quotaLagSeconds,omitempty"`
	QuotaOnly        bool               `json:"quotaOnly,omitempty"`
	AtRead           float64            `json:"atRead,omitempty"`
	Estimate         float64            `json:"estimate,omitempty"`
	EstimateBasis    string             `json:"estimateBasis,omitempty"`
	EstimateBias     string             `json:"estimateBias,omitempty"`
	EstimateNote     string             `json:"estimateNote,omitempty"`
	Reason           string             `json:"reason,omitempty"`
	Coverage         string             `json:"coverage,omitempty"`
	Issues           []string           `json:"issues,omitempty"`
	Members          []Member           `json:"members"`
	Total            Amount             `json:"total"`
	History          []Closed           `json:"history"`
	Audit            *QuotaAudit        `json:"audit,omitempty"`
	Observations     []QuotaObservation `json:"observations,omitempty"`
	UsageTimeline    []MemberPoint      `json:"usageTimeline,omitempty"`
}

type Report struct {
	Basis              string               `json:"basis"`
	Group              string               `json:"group"`
	Owner              string               `json:"owner,omitempty"`
	Now                int64                `json:"now"`
	Pools              []Pool               `json:"pools"`
	Setup              string               `json:"setup,omitempty"`
	SeatLimit          int                  `json:"seatLimit,omitempty"`
	OccupiedSeats      int                  `json:"occupiedSeats,omitempty"`
	MemberCount        int                  `json:"memberCount,omitempty"`
	PaidCount          int                  `json:"paidCount,omitempty"`
	ExemptCount        int                  `json:"exemptCount,omitempty"`
	ActiveCount        int                  `json:"activeCount,omitempty"`
	PolicyInterval     int                  `json:"policyInterval,omitempty"`
	AutoUpgrade        *bool                `json:"autoUpgrade,omitempty"`
	RefreshRequestedAt int64                `json:"refreshRequestedAt,omitempty"`
	RefreshCompletedAt int64                `json:"refreshCompletedAt,omitempty"`
	RefreshStatus      *FamilyRefreshStatus `json:"refreshStatus,omitempty"`
}

func decode(data []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(into) != nil || decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid family data")
	}
	return nil
}

func validHex(value string, size int) bool {
	_, err := hex.DecodeString(value)
	return len(value) == size && err == nil
}

func validPool(name string) bool {
	switch name {
	case "Gemini", "Claude & GPT", "Claude", "GPT":
		return true
	}
	return validHex(name, 16)
}

func validCodes(codes []string) bool {
	seen := map[string]bool{}
	for _, code := range codes {
		if !validHex(code, 16) || seen[code] {
			return false
		}
		seen[code] = true
	}
	return len(codes) <= 64
}

func (amount Amount) valid() bool {
	seen := map[string]bool{}
	for _, model := range amount.Models {
		if model.Model == "" || len(model.Model) > 200 || seen[model.Model] || !model.Amount.valid() {
			return false
		}
		seen[model.Model] = true
	}
	return len(amount.Models) <= 128 &&
		amount.Unpriced >= 0 && amount.Unpriced <= 1e8 && min(amount.Input, amount.Output, amount.Cache) >= 0 && amount.USD() <= 1e8 &&
		amount.InputTokens >= 0 && amount.OutputTokens >= 0 && amount.CacheTokens >= 0 && amount.TotalTokens() <= 1e14 &&
		(amount.Incomplete || !amount.Overlap && !amount.Retained)
}

func (snap Snapshot) valid() bool {
	if snap.Basis != Basis || snap.At <= 0 || len(snap.Windows) > 32 || snap.Windows == nil {
		return false
	}
	seen := map[string]bool{}
	for _, window := range snap.Windows {
		start := window.Reset - weekMS
		if window.CoverageFrom != 0 || !validPool(window.Pool) || seen[window.Pool] || !validCodes(window.Codes) || len(window.Codes) == 0 ||
			window.Read <= 0 || window.Read > snap.At || window.Read < start || window.Read >= window.Reset ||
			window.Used == nil || !(*window.Used >= 0 && *window.Used <= 100) || !window.Amount.valid() || window.Retained ||
			!(window.AtRead >= 0 && window.AtRead <= window.USD()+1e-7) || window.Last > snap.At || window.Last >= window.Reset ||
			(window.Last != 0 && window.Last < start) || (window.Last == 0 && (window.USD() > 0 || window.Unpriced > 0)) ||
			(window.Last <= window.Read && window.USD()-window.AtRead > 1e-7) || len(window.Previous) > historyLimit ||
			len(window.Buckets) > maxWindowBuckets {
			return false
		}
		if len(window.Buckets) > 0 {
			minBucketAt := start/1000 - BucketSeconds
			var prevAt int64
			var bucketUSD float64
			var bucketTokens int64
			for _, b := range window.Buckets {
				if !b.valid() || b.At <= prevAt || b.At < minBucketAt || b.At*1000 >= window.Reset || b.At*1000 > snap.At {
					return false
				}
				prevAt = b.At
				bucketUSD += b.USD()
				bucketTokens += b.TotalTokens()
			}
			if bucketUSD > window.USD()+1e-3 || bucketUSD > 1e8 || bucketTokens > 1e14 {
				return false
			}
		}
		seen[window.Pool] = true
		for _, previous := range window.Previous {
			if previous.Start <= 0 || previous.Start >= previous.End || previous.End > start || previous.End-previous.Start > weekMS || !previous.Amount.valid() || previous.Retained || previous.Estimate != 0 {
				return false
			}
			start = previous.Start
		}
	}
	return true
}
