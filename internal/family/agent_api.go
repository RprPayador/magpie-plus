package family

import (
	"bytes"
	"cmp"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/yetone/magpie/internal/steady"
)

const (
	agentAPIVersion        = "v1"
	agentMaxBodyBytes      = 128 << 10
	agentIdempotencyTTL    = 24 * time.Hour
	agentIdempotencyMax    = 512
	agentDefaultExpiring   = 7
	agentOfflineAlertAfter = 24 * time.Hour
)

type agentErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

type agentEnvelope struct {
	OK           bool            `json:"ok"`
	APIVersion   string          `json:"apiVersion"`
	Revision     int             `json:"revision"`
	ServerTime   int64           `json:"serverTime,omitempty"`
	ServerTimeMs int64           `json:"serverTimeMs,omitempty"`
	Data         any             `json:"data,omitempty"`
	Error        *agentErrorBody `json:"error,omitempty"`
}

type agentIdempotencyRecord struct {
	Action      string          `json:"action"`
	Key         string          `json:"key"`
	PayloadHash string          `json:"payloadHash"`
	Status      int             `json:"status"`
	Body        json.RawMessage `json:"body"`
	CreatedAt   int64           `json:"createdAt"`
	ExpiresAt   int64           `json:"expiresAt"`
}

var forbiddenAgentQueryKeys = map[string]bool{
	"key":           true,
	"token":         true,
	"admin":         true,
	"secret":        true,
	"auth":          true,
	"authorization": true,
	"api_key":       true,
	"apikey":        true,
	"bearer":        true,
	"password":      true,
}

func hasForbiddenSecretQuery(rawQuery, secret string) bool {
	if rawQuery == "" {
		return false
	}
	if secret != "" && strings.Contains(strings.ToLower(rawQuery), strings.ToLower(secret)) {
		return true
	}
	parsed, err := url.ParseQuery(rawQuery)
	if err != nil {
		return true
	}
	for k := range parsed {
		if forbiddenAgentQueryKeys[strings.ToLower(strings.TrimSpace(k))] {
			return true
		}
	}
	return false
}

func setAgentSecurityHeaders(rw http.ResponseWriter) {
	rw.Header().Set("Cache-Control", "no-store")
	rw.Header().Set("X-Content-Type-Options", "nosniff")
	rw.Header().Set("Content-Type", "application/json; charset=utf-8")
}

func writeAgentJSON(rw http.ResponseWriter, status int, payload agentEnvelope) []byte {
	setAgentSecurityHeaders(rw)
	raw, err := json.Marshal(payload)
	if err != nil {
		raw = []byte(`{"ok":false,"apiVersion":"v1","revision":0,"error":{"code":"internal_error","message":"failed to encode response"}}`)
		status = http.StatusInternalServerError
	}
	rw.WriteHeader(status)
	_, _ = rw.Write(raw)
	_, _ = rw.Write([]byte("\n"))
	return raw
}

func writeAgentOK(rw http.ResponseWriter, revision int, now time.Time, data any) []byte {
	return writeAgentJSON(rw, http.StatusOK, agentEnvelope{
		OK:           true,
		APIVersion:   agentAPIVersion,
		Revision:     revision,
		ServerTime:   now.Unix(),
		ServerTimeMs: now.UnixMilli(),
		Data:         data,
	})
}

func writeAgentErrorAt(rw http.ResponseWriter, status, revision int, now time.Time, code, message string, details any) []byte {
	return writeAgentJSON(rw, status, agentEnvelope{
		OK:           false,
		APIVersion:   agentAPIVersion,
		Revision:     revision,
		ServerTime:   now.Unix(),
		ServerTimeMs: now.UnixMilli(),
		Error: &agentErrorBody{
			Code:    code,
			Message: message,
			Details: details,
		},
	})
}

func writeAgentError(rw http.ResponseWriter, status, revision int, code, message string, details any) []byte {
	return writeAgentErrorAt(rw, status, revision, time.Now(), code, message, details)
}

func (manager *Managed) requireAdmin(rw http.ResponseWriter, req *http.Request) bool {
	setAgentSecurityHeaders(rw)
	if !requireDirectLoopback(req) {
		writeAgentError(rw, http.StatusForbidden, 0, "unauthorized", "direct loopback access required; reverse-proxied requests are forbidden", nil)
		return false
	}
	now := manager.now()
	clientIP := clientIPFromRequest(req)
	if manager.limiter != nil && manager.limiter.isBlocked("admin-auth", clientIP, adminAuthFailLimitPerMin, now) {
		rw.Header().Set("Retry-After", "60")
		writeAgentError(rw, http.StatusTooManyRequests, 0, "rate_limited", "too many failed administrator authentication attempts", nil)
		return false
	}
	if len(req.Header.Values("Origin")) != 0 {
		writeAgentError(rw, http.StatusForbidden, 0, "unauthorized", "cross-origin requests are forbidden", nil)
		return false
	}
	if hasForbiddenSecretQuery(req.URL.RawQuery, manager.key) {
		if manager.limiter != nil {
			manager.limiter.recordFailure("admin-auth", clientIP, now)
		}
		writeAgentError(rw, http.StatusUnauthorized, 0, "unauthorized", "credentials must be sent in Authorization Bearer header, never in query string", nil)
		return false
	}
	authValues := req.Header.Values("Authorization")
	if len(authValues) != 1 || !hmac.Equal([]byte(authValues[0]), []byte("Bearer "+manager.key)) {
		if manager.limiter != nil {
			manager.limiter.recordFailure("admin-auth", clientIP, now)
		}
		writeAgentError(rw, http.StatusUnauthorized, 0, "unauthorized", "missing or invalid administrator bearer token", nil)
		return false
	}
	return true
}

func agentCustomerStableID(email string) string {
	return "cust_" + digest(strings.ToLower(strings.TrimSpace(email)))[:12]
}

func agentOrderID(email, start string) string {
	return "ord_" + digest(strings.ToLower(strings.TrimSpace(email)))[:12] + "_" + start
}

func maskEmail(email string) string {
	email = strings.TrimSpace(email)
	local, domain, ok := strings.Cut(email, "@")
	if !ok || local == "" {
		return maskContact(email)
	}
	r := []rune(local)
	switch {
	case len(r) <= 1:
		return "*@" + domain
	case len(r) == 2:
		return string(r[:1]) + "***@" + domain
	default:
		return string(r[:2]) + "***" + string(r[len(r)-1:]) + "@" + domain
	}
}

func maskContact(contact string) string {
	contact = strings.TrimSpace(contact)
	if contact == "" {
		return ""
	}
	r := []rune(contact)
	switch {
	case len(r) <= 2:
		return "***"
	case len(r) <= 4:
		return string(r[:1]) + "***"
	default:
		return string(r[:2]) + "***" + string(r[len(r)-2:])
	}
}

func roundMoney2(v float64) float64 {
	return math.Round(v*100) / 100
}

func roundFloat4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func fenToYuan(fen int64) float64 {
	return roundMoney2(float64(fen) / 100.0)
}

func termCurrency(term Term) string {
	c := strings.ToUpper(strings.TrimSpace(term.Currency))
	if c == "" {
		return "CNY"
	}
	return c
}

func validCurrencyCode(code string) bool {
	if len(code) != 3 {
		return false
	}
	for _, r := range code {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}

func validOrderStatus(status string) bool {
	switch status {
	case "", "paid", "pending", "unpaid", "refunded":
		return true
	}
	return false
}

func validIdempotencyKey(key string) bool {
	if key == "" || len(key) > 128 || strings.TrimSpace(key) != key {
		return false
	}
	return strings.IndexFunc(key, func(r rune) bool {
		return !unicode.IsPrint(r) || unicode.IsSpace(r)
	}) == -1
}

func parseExpiringDays(q url.Values) (int, error) {
	raw := strings.TrimSpace(q.Get("expiringDays"))
	if raw == "" {
		return agentDefaultExpiring, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > 365 {
		return 0, errors.New("expiringDays must be an integer between 1 and 365")
	}
	return n, nil
}

func parseBoolParam(q url.Values, name string) (*bool, error) {
	raw := strings.TrimSpace(q.Get(name))
	if raw == "" {
		return nil, nil
	}
	switch strings.ToLower(raw) {
	case "true", "1", "yes":
		v := true
		return &v, nil
	case "false", "0", "no":
		v := false
		return &v, nil
	default:
		return nil, fmt.Errorf("%s must be true or false", name)
	}
}

func parseDateUTC(s string) (time.Time, error) {
	return time.Parse("2006-01-02", strings.TrimSpace(s))
}

func computeTermState(term Term, todayDate time.Time, expiringDays int) (status string, daysRemaining int) {
	start, errS := parseDateUTC(term.Start)
	end, errE := parseDateUTC(term.End)
	if errS != nil || errE != nil {
		return "unknown", 0
	}
	daysRemaining = int(end.Sub(todayDate) / (24 * time.Hour))
	switch {
	case daysRemaining <= 0:
		return "expired", daysRemaining
	case todayDate.Before(start):
		return "upcoming", daysRemaining
	case daysRemaining <= expiringDays:
		return "expiring", daysRemaining
	default:
		return "active", daysRemaining
	}
}

func planLabelForCapacities(caps map[string]float64) string {
	var maxCap float64
	for _, v := range caps {
		if v > maxCap {
			maxCap = v
		}
	}
	if maxCap <= 0 {
		return ""
	}
	switch {
	case math.Abs(maxCap-1) < 1e-6:
		return "1× Pro"
	case math.Abs(maxCap-20) < 1e-6:
		return "20× Ultra"
	case math.Abs(maxCap-math.Round(maxCap)) < 1e-6:
		return fmt.Sprintf("%d×", int(math.Round(maxCap)))
	default:
		return fmt.Sprintf("%.2f×", maxCap)
	}
}

func remainingPtr(used *float64) *float64 {
	if used == nil {
		return nil
	}
	rem := roundFloat4(math.Max(0, math.Min(100, 100-*used)))
	return &rem
}

type agentSnapshot struct {
	now          time.Time
	todayDate    time.Time
	book         directory
	reports      map[string]Report
	reportOrder  []string
	records      map[string]authorization
	policy       storedPolicy
	hasPolicy    bool
	refreshState quotaRefreshState
}

// collectAgentSnapshot builds a consistent, strictly read-only operational
// snapshot across customers, families, quotas, policies, and member metrics.
// It never mutates disk state or triggers background refreshes.
func (manager *Managed) collectAgentSnapshot() (agentSnapshot, error) {
	manager.mu.RLock()
	book := cloneDirectory(manager.book)
	service := manager.service
	refresher := manager.refresher
	dir := manager.dir
	manager.mu.RUnlock()

	now := time.Now()
	if service != nil && service.Now != nil {
		now = service.Now()
	}
	todayDate, _ := time.Parse("2006-01-02", now.Format("2006-01-02"))

	snapshots, snapErr := readQuotaSnapshots(dir)
	if snapErr != nil {
		snapshots = quotaSnapshotStore{}
	}
	refreshState, refreshErr := readQuotaRefreshState(dir)
	if refreshErr != nil {
		refreshState = quotaRefreshState{}
	}

	policySrv := service
	if policySrv == nil {
		policySrv = &Server{dir: dir}
	}
	policy, pErr := policySrv.readPolicy()
	hasPolicy := pErr == nil
	interval := defaultSyncSeconds
	if hasPolicy {
		interval = policy.IntervalSeconds
	}

	var records map[string]authorization
	if service != nil {
		if loaded, unlock, err := service.lockAccess(); err == nil {
			records = make(map[string]authorization, len(loaded))
			maps.Copy(records, loaded)
			unlock()
		}
	}

	reports := make([]Report, 0, len(book.Families))
	var inputs []QuotaInput
	var targets []*Pool

	for _, name := range book.Families {
		report := Report{
			Basis: Basis,
			Group: name,
			Owner: book.Owners[name],
			Now:   now.UnixMilli(),
			Pools: []Pool{},
			Setup: "members",
		}
		if service != nil && service.groups[name] != nil {
			var err error
			report, err = service.report(service.groups[name], now)
			if err != nil {
				return agentSnapshot{}, err
			}
			report.Owner = book.Owners[name]
		}
		fuseQuotaSnapshots(&report, book, snapshots[name])
		enrichAdminReport(&report, book, records, policy, hasPolicy, refreshState, now)
		reports = append(reports, report)
	}

	for rIdx := range reports {
		report := &reports[rIdx]
		joinAt := extractMemberJoinTimes(report.Group, book, records)
		for pIdx := range report.Pools {
			pool := &report.Pools[pIdx]
			if pool.QuotaOnly {
				applyQuotaOnlyEarlyReset(dir, report.Group, pool)
				if capVal := book.Capacities[report.Group][pool.Name]; capVal > 0 {
					c := capVal
					pool.Audit = &QuotaAudit{CapacityX: &c, Status: "limited"}
				}
				pool.Observations = mergeOfficialQuotaObservations(dir, report.Group, pool, nil)
				continue
			}
			if service != nil && service.groups[report.Group] != nil {
				pool.memberJoinAt = joinAt
				if pool.ownerEmail == "" {
					pool.ownerEmail = book.Owners[report.Group]
				}
				service.populatePoolAlignment(report.Group, pool)
				qIn := service.quotaInput(report.Group, pool, book.Capacities[report.Group][pool.Name], interval)
				obs := mergeOfficialQuotaObservationsWithJoin(dir, report.Group, pool, quotaObservations(qIn), joinAt, book.Owners[report.Group])
				pool.Observations = obs
				annotateActiveReserveFiltered(dir, report.Group, pool, joinAt, book.Owners[report.Group])
				qIn.Observations = obs
				qIn.reserve = pool.reserve
				qIn.Owner = book.Owners[report.Group]
				qIn.MemberJoinAt = joinAt
				inputs = append(inputs, qIn)
				targets = append(targets, pool)
			}
		}
	}
	if len(inputs) > 0 {
		audits := analyzeQuota(inputs)
		for idx, pool := range targets {
			pool.Audit = &audits[idx]
		}
	}

	for rIdx := range reports {
		report := &reports[rIdx]
		for pIdx := range report.Pools {
			if service != nil {
				service.enrichMemberMetrics(report.Group, &report.Pools[pIdx])
			} else {
				(*Server)(nil).enrichMemberMetrics(report.Group, &report.Pools[pIdx])
			}
		}
	}
	applyCrossFamilyPlanEstimatesWithMetrics(reports, book.Capacities, true)

	reportMap := make(map[string]Report, len(reports))
	order := make([]string, 0, len(reports))
	for rIdx := range reports {
		report := &reports[rIdx]
		if refresher != nil {
			owner := strings.ToLower(strings.TrimSpace(book.Owners[report.Group]))
			if owner != "" {
				if !refresher.HasCredentials(owner) {
					st := refresher.UnauthenticatedStatus(owner, report.RefreshStatus, now)
					report.RefreshStatus = &st
				} else if overlay, ok := refresher.StatusOverlay(report.Group, owner, report.RefreshStatus, now); ok {
					report.RefreshStatus = &overlay
				}
			}
		}
		reportMap[report.Group] = *report
		order = append(order, report.Group)
	}

	return agentSnapshot{
		now:          now,
		todayDate:    todayDate,
		book:         book,
		reports:      reportMap,
		reportOrder:  order,
		records:      records,
		policy:       policy,
		hasPolicy:    hasPolicy,
		refreshState: refreshState,
	}, nil
}

// --- DTOs for read endpoints ---

type agentOrderView struct {
	OrderID       string  `json:"orderId"`
	CustomerID    string  `json:"customerId,omitempty"`
	CustomerName  string  `json:"customerName,omitempty"`
	Family        string  `json:"family,omitempty"`
	Start         string  `json:"start"`
	StartAt       int64   `json:"startAt,omitempty"`
	End           string  `json:"end"`
	Product       string  `json:"product"`
	Fen           int64   `json:"fen"`
	Yuan          float64 `json:"yuan"`
	CostFen       int64   `json:"costFen"`
	CostYuan      float64 `json:"costYuan"`
	ProfitFen     int64   `json:"profitFen"`
	ProfitYuan    float64 `json:"profitYuan"`
	Currency      string  `json:"currency"`
	PaidAt        string  `json:"paidAt,omitempty"`
	Status        string  `json:"status"`
	Note          string  `json:"note,omitempty"`
	ServiceStatus string  `json:"serviceStatus"`
	DaysRemaining int     `json:"daysRemaining"`
}

type agentCustomerAccess struct {
	State   string `json:"state"`
	Until   int64  `json:"until,omitempty"`
	UntilAt string `json:"untilAt,omitempty"`
}

type agentCustomerClient struct {
	Client                   string   `json:"client,omitempty"`
	Version                  string   `json:"version,omitempty"`
	State                    string   `json:"state,omitempty"`
	Online                   bool     `json:"online"`
	LastSeen                 int64    `json:"lastSeen,omitempty"`
	Available                string   `json:"available,omitempty"`
	TargetVersion            string   `json:"targetVersion,omitempty"`
	ManualTarget             bool     `json:"manualTarget,omitempty"`
	UpgradePending           bool     `json:"upgradePending,omitempty"`
	IntegrityStatus          string   `json:"integrityStatus,omitempty"`
	IntegrityReason          string   `json:"integrityReason,omitempty"`
	IntegrityHash            string   `json:"integrityHash,omitempty"`
	IntegrityObservedVersion string   `json:"integrityObservedVersion,omitempty"`
	IntegrityCheckedAt       int64    `json:"integrityCheckedAt,omitempty"`
	IntegrityRejectedAt      int64    `json:"integrityRejectedAt,omitempty"`
	IntegrityRejectCount     int      `json:"integrityRejectCount,omitempty"`
	Audit                    []string `json:"audit,omitempty"`
}

type agentCustomerDevice struct {
	DeviceID                 string               `json:"deviceId"`
	Label                    string               `json:"label,omitempty"`
	State                    string               `json:"state"`
	Client                   string               `json:"client,omitempty"`
	Version                  string               `json:"version,omitempty"`
	ClientState              string               `json:"clientState,omitempty"`
	Online                   bool                 `json:"online"`
	LastSeen                 int64                `json:"lastSeen,omitempty"`
	IssuedAt                 int64                `json:"issuedAt,omitempty"`
	RedeemedAt               int64                `json:"redeemedAt,omitempty"`
	ExpiresAt                int64                `json:"expiresAt,omitempty"`
	MaxUses                  int                  `json:"maxUses,omitempty"`
	Uses                     *int                 `json:"uses,omitempty"`
	RemainingUses            *int                 `json:"remainingUses,omitempty"`
	Until                    int64                `json:"until,omitempty"`
	USD                      float64              `json:"usd"`
	TotalTokens              int64                `json:"totalTokens"`
	EstimatedTokens          bool                 `json:"estimatedTokens,omitempty"`
	Unpriced                 int                  `json:"unpriced,omitempty"`
	UnpricedModels           []UnpricedModelCount `json:"unpricedModels,omitempty"`
	LastReportAt             int64                `json:"lastReportAt,omitempty"`
	IntegrityStatus          string               `json:"integrityStatus,omitempty"`
	IntegrityReason          string               `json:"integrityReason,omitempty"`
	IntegrityHash            string               `json:"integrityHash,omitempty"`
	IntegrityObservedVersion string               `json:"integrityObservedVersion,omitempty"`
	IntegrityCheckedAt       int64                `json:"integrityCheckedAt,omitempty"`
	IntegrityRejectedAt      int64                `json:"integrityRejectedAt,omitempty"`
	IntegrityRejectCount     int                  `json:"integrityRejectCount,omitempty"`
	Audit                    []string             `json:"audit,omitempty"`
}

type agentCustomerPoolUsage struct {
	Pool                    string               `json:"pool"`
	USD                     float64              `json:"usd"`
	InputUSD                float64              `json:"inputUsd"`
	OutputUSD               float64              `json:"outputUsd"`
	CacheUSD                float64              `json:"cacheUsd"`
	TotalTokens             int64                `json:"totalTokens"`
	EstimatedTokens         bool                 `json:"estimatedTokens"`
	Unpriced                int                  `json:"unpriced,omitempty"`
	UnpricedModels          []UnpricedModelCount `json:"unpricedModels,omitempty"`
	WindowPct               *float64             `json:"windowPct,omitempty"`
	WindowPctBasis          string               `json:"windowPctBasis,omitempty"`
	SharePct                *float64             `json:"sharePct,omitempty"`
	QuotaLimitX             float64              `json:"quotaLimitX,omitempty"`
	QuotaLimitPct           float64              `json:"quotaLimitPct,omitempty"`
	QuotaLimitUsedPct       *float64             `json:"quotaLimitUsedPct,omitempty"`
	OverQuotaLimit          bool                 `json:"overQuotaLimit"`
	LastReportAt            int64                `json:"lastReportAt,omitempty"`
	Coverage                string               `json:"coverage,omitempty"`
	Reasons                 []string             `json:"reasons,omitempty"`
	DeviceCount             int                  `json:"deviceCount,omitempty"`
	Devices                 []MemberDeviceUsage  `json:"devices,omitempty"`
	TimelineSource          string               `json:"timelineSource,omitempty"`
	Timeline                []MemberPoint        `json:"timeline,omitempty"`
	CycleTimeline           []MemberPoint        `json:"cycleTimeline,omitempty"`
	Models                  []ModelAmount        `json:"models,omitempty"`
	CycleModels             []ModelAmount        `json:"cycleModels,omitempty"`
	PreReset                *Amount              `json:"preReset,omitempty"`
	PreResetTokens          int64                `json:"preResetTokens,omitempty"`
	PreResetEstimatedTokens bool                 `json:"preResetEstimatedTokens,omitempty"`
}

type agentCustomerUsage struct {
	TotalUSD        float64                  `json:"totalUSD"`
	TotalTokens     int64                    `json:"totalTokens"`
	EstimatedTokens bool                     `json:"estimatedTokens"`
	LastReportAt    int64                    `json:"lastReportAt,omitempty"`
	OverQuotaLimit  bool                     `json:"overQuotaLimit"`
	Pools           []agentCustomerPoolUsage `json:"pools"`
}

type agentCustomerView struct {
	ID                   string                `json:"id"`
	StableID             string                `json:"stableId"`
	Email                string                `json:"email"`
	Salutation           string                `json:"salutation,omitempty"`
	Contact              string                `json:"contact,omitempty"`
	DisplayName          string                `json:"displayName"`
	Alias                string                `json:"alias,omitempty"`
	Family               string                `json:"family,omitempty"`
	Assigned             bool                  `json:"assigned"`
	Exempt               bool                  `json:"exempt"`
	AutoUpgrade          *bool                 `json:"autoUpgrade,omitempty"`
	EffectiveAutoUpgrade bool                  `json:"effectiveAutoUpgrade"`
	Source               string                `json:"source"`
	Intent               string                `json:"intent"`
	Note                 string                `json:"note,omitempty"`
	QuotaLimitX          float64               `json:"quotaLimitX,omitempty"`
	QuotaLimitPct        float64               `json:"quotaLimitPct,omitempty"`
	CycleQuotaLimitX     float64               `json:"cycleQuotaLimitX,omitempty"`
	CycleQuotaLimitPct   float64               `json:"cycleQuotaLimitPct,omitempty"`
	CycleQuotaLimitUntil int64                 `json:"cycleQuotaLimitUntil,omitempty"`
	UsageSince           int64                 `json:"usageSince,omitempty"`
	EffectiveUsageSince  int64                 `json:"effectiveUsageSince,omitempty"`
	OverQuotaLimit       bool                  `json:"overQuotaLimit"`
	ServiceStatus        string                `json:"serviceStatus"`
	Product              string                `json:"product,omitempty"`
	TermStart            string                `json:"termStart,omitempty"`
	TermEnd              string                `json:"termEnd,omitempty"`
	DaysRemaining        int                   `json:"daysRemaining"`
	OrderCount           int                   `json:"orderCount"`
	TotalPaidFen         int64                 `json:"totalPaidFen"`
	TotalPaidYuan        float64               `json:"totalPaidYuan"`
	TotalCostFen         int64                 `json:"totalCostFen"`
	TotalCostYuan        float64               `json:"totalCostYuan"`
	CurrentOrder         *agentOrderView       `json:"currentOrder,omitempty"`
	Orders               []agentOrderView      `json:"orders"`
	Access               agentCustomerAccess   `json:"access"`
	Client               *agentCustomerClient  `json:"client,omitempty"`
	DeviceCount          int                   `json:"deviceCount"`
	Devices              []agentCustomerDevice `json:"devices"`
	Usage                agentCustomerUsage    `json:"usage"`
	lastActivityMS       int64
}

type agentPoolSummary struct {
	Name                string   `json:"name"`
	Capacity            *float64 `json:"capacity,omitempty"`
	Used                *float64 `json:"used,omitempty"`
	Remaining           *float64 `json:"remaining,omitempty"`
	SessionUsed         *float64 `json:"sessionUsed,omitempty"`
	SessionRemaining    *float64 `json:"sessionRemaining,omitempty"`
	SessionReset        int64    `json:"sessionReset,omitempty"`
	Reset               int64    `json:"reset,omitempty"`
	ResetAt             string   `json:"resetAt,omitempty"`
	Estimate            float64  `json:"estimate,omitempty"`
	EstimateBasis       string   `json:"estimateBasis,omitempty"`
	EstimateBias        string   `json:"estimateBias,omitempty"`
	EstimateNote        string   `json:"estimateNote,omitempty"`
	ArchivedPreResetUSD float64  `json:"archivedPreResetUsd,omitempty"`
	SinglePoolEstimate  float64  `json:"singlePoolEstimate,omitempty"`
	CycleEstimate       float64  `json:"cycleEstimate,omitempty"`
	EarlyResetCount     int      `json:"earlyResetCount,omitempty"`
	EarlyResetAt        int64    `json:"earlyResetAt,omitempty"`
	EarlyResets         []int64  `json:"earlyResets,omitempty"`
	CycleStart          int64    `json:"cycleStart,omitempty"`
	QuotaSource         string   `json:"quotaSource,omitempty"`
	QuotaReadAt         int64    `json:"quotaReadAt,omitempty"`
	LastUsageAt         int64    `json:"lastUsageAt,omitempty"`
	QuotaBehindUsage    bool     `json:"quotaBehindUsage"`
	QuotaLagSeconds     int64    `json:"quotaLagSeconds,omitempty"`
	QuotaOnly           bool     `json:"quotaOnly,omitempty"`
	TotalUSD            float64  `json:"totalUSD"`
	TotalTokens         int64    `json:"totalTokens"`
	EstimatedTokens     bool     `json:"estimatedTokens"`
}

type agentFamilyCard struct {
	Name          string               `json:"name"`
	IsDefault     bool                 `json:"isDefault"`
	Owner         string               `json:"owner,omitempty"`
	PlanLabel     string               `json:"planLabel,omitempty"`
	SeatCapacity  int                  `json:"seatCapacity"`
	UsedSeats     int                  `json:"usedSeats"`
	PaidMembers   int                  `json:"paidMembers"`
	ExemptMembers int                  `json:"exemptMembers"`
	ActiveMembers int                  `json:"activeMembers"`
	EmptySeats    int                  `json:"emptySeats"`
	RefreshStatus *FamilyRefreshStatus `json:"refreshStatus,omitempty"`
	Pools         []agentPoolSummary   `json:"pools"`
}

type agentFamilyMemberRow struct {
	CustomerID           string                `json:"customerId"`
	StableID             string                `json:"stableId"`
	Email                string                `json:"email"`
	Salutation           string                `json:"salutation,omitempty"`
	Alias                string                `json:"alias,omitempty"`
	DisplayName          string                `json:"displayName"`
	Exempt               bool                  `json:"exempt"`
	AutoUpgrade          *bool                 `json:"autoUpgrade,omitempty"`
	EffectiveAutoUpgrade bool                  `json:"effectiveAutoUpgrade"`
	Product              string                `json:"product,omitempty"`
	TermStart            string                `json:"termStart,omitempty"`
	TermEnd              string                `json:"termEnd,omitempty"`
	ServiceStatus        string                `json:"serviceStatus"`
	DaysRemaining        int                   `json:"daysRemaining"`
	QuotaLimitX          float64               `json:"quotaLimitX,omitempty"`
	QuotaLimitPct        float64               `json:"quotaLimitPct,omitempty"`
	CycleQuotaLimitX     float64               `json:"cycleQuotaLimitX,omitempty"`
	CycleQuotaLimitPct   float64               `json:"cycleQuotaLimitPct,omitempty"`
	CycleQuotaLimitUntil int64                 `json:"cycleQuotaLimitUntil,omitempty"`
	UsageSince           int64                 `json:"usageSince,omitempty"`
	EffectiveUsageSince  int64                 `json:"effectiveUsageSince,omitempty"`
	AccessState          string                `json:"accessState"`
	Client               *agentCustomerClient  `json:"client,omitempty"`
	DeviceCount          int                   `json:"deviceCount"`
	Devices              []agentCustomerDevice `json:"devices"`
}

type agentPoolDetail struct {
	agentPoolSummary
	Start              int64              `json:"start,omitempty"`
	Read               int64              `json:"read,omitempty"`
	AtRead             float64            `json:"atRead,omitempty"`
	Reason             string             `json:"reason,omitempty"`
	Coverage           string             `json:"coverage,omitempty"`
	Issues             []string           `json:"issues,omitempty"`
	Total              Amount             `json:"total"`
	CycleTotal         *Amount            `json:"cycleTotal,omitempty"`
	Audit              *QuotaAudit        `json:"audit,omitempty"`
	UsageTimeline      []MemberPoint      `json:"usageTimeline,omitempty"`
	CycleUsageTimeline []MemberPoint      `json:"cycleUsageTimeline,omitempty"`
	Members            []Member           `json:"members"`
	History            []Closed           `json:"history"`
	Observations       []QuotaObservation `json:"observations,omitempty"`
	CycleObservations  []QuotaObservation `json:"cycleObservations,omitempty"`
}

type agentFamilyDetail struct {
	Name               string                 `json:"name"`
	IsDefault          bool                   `json:"isDefault"`
	Owner              string                 `json:"owner,omitempty"`
	PlanLabel          string                 `json:"planLabel,omitempty"`
	Capacities         map[string]float64     `json:"capacities,omitempty"`
	SeatCapacity       int                    `json:"seatCapacity"`
	UsedSeats          int                    `json:"usedSeats"`
	PaidMembers        int                    `json:"paidMembers"`
	ExemptMembers      int                    `json:"exemptMembers"`
	ActiveMembers      int                    `json:"activeMembers"`
	EmptySeats         int                    `json:"emptySeats"`
	EmptySeatSlots     []string               `json:"emptySeatSlots"`
	RefreshRequestedAt int64                  `json:"refreshRequestedAt,omitempty"`
	RefreshCompletedAt int64                  `json:"refreshCompletedAt,omitempty"`
	RefreshStatus      *FamilyRefreshStatus   `json:"refreshStatus,omitempty"`
	Pools              []agentPoolDetail      `json:"pools"`
	Members            []agentFamilyMemberRow `json:"members"`
}

type agentCurrencyFinance struct {
	Currency           string  `json:"currency"`
	OrderCount         int     `json:"orderCount"`
	RevenueFen         int64   `json:"revenueFen"`
	RevenueYuan        float64 `json:"revenueYuan"`
	CostFen            int64   `json:"costFen"`
	CostYuan           float64 `json:"costYuan"`
	ProfitFen          int64   `json:"profitFen"`
	ProfitYuan         float64 `json:"profitYuan"`
	PendingOrderCount  int     `json:"pendingOrderCount"`
	PendingFen         int64   `json:"pendingFen"`
	PendingYuan        float64 `json:"pendingYuan"`
	RefundedOrderCount int     `json:"refundedOrderCount"`
	RefundedFen        int64   `json:"refundedFen"`
	RefundedYuan       float64 `json:"refundedYuan"`
}

type agentFinanceBucket struct {
	Key           string  `json:"key"`
	Currency      string  `json:"currency"`
	OrderCount    int     `json:"orderCount"`
	CustomerCount int     `json:"customerCount,omitempty"`
	RevenueFen    int64   `json:"revenueFen"`
	RevenueYuan   float64 `json:"revenueYuan"`
	CostFen       int64   `json:"costFen"`
	CostYuan      float64 `json:"costYuan"`
	ProfitFen     int64   `json:"profitFen"`
	ProfitYuan    float64 `json:"profitYuan"`
}

type agentAlert struct {
	Severity        string `json:"severity"`
	Code            string `json:"code"`
	Family          string `json:"family,omitempty"`
	CustomerID      string `json:"customerId,omitempty"`
	CustomerName    string `json:"customerName,omitempty"`
	Summary         string `json:"summary"`
	SuggestedAction string `json:"suggestedAction"`
	Details         any    `json:"details,omitempty"`
}

func severityRank(s string) int {
	switch s {
	case "high":
		return 0
	case "medium":
		return 1
	default:
		return 2
	}
}

func (snap agentSnapshot) buildCustomerView(idx int, expiringDays int, mask bool, includeDetail bool) agentCustomerView {
	c := snap.book.Customers[idx]
	idStr := strconv.Itoa(idx + 1)
	stableID := agentCustomerStableID(c.Email)
	emailOut := c.Email
	contactOut := c.Contact
	if mask {
		emailOut = maskEmail(c.Email)
		contactOut = maskContact(c.Contact)
	}
	displayName := strings.TrimSpace(c.Alias)
	if displayName == "" {
		displayName = strings.TrimSpace(c.Salutation)
	}
	if displayName == "" {
		displayName = emailOut
	}

	orders := make([]agentOrderView, 0, len(c.Terms))
	var totalPaidFen, totalCostFen int64
	for _, term := range c.Terms {
		st, days := computeTermState(term, snap.todayDate, expiringDays)
		cur := termCurrency(term)
		ordStatus := term.Status
		if ordStatus == "" {
			ordStatus = "paid"
		}
		if ordStatus != "refunded" {
			totalPaidFen += term.Fen
			totalCostFen += term.CostFen
		}
		orders = append(orders, agentOrderView{
			OrderID:       agentOrderID(c.Email, term.Start),
			Start:         term.Start,
			StartAt:       term.StartAt,
			End:           term.End,
			Product:       term.Product,
			Fen:           term.Fen,
			Yuan:          fenToYuan(term.Fen),
			CostFen:       term.CostFen,
			CostYuan:      fenToYuan(term.CostFen),
			ProfitFen:     term.Fen - term.CostFen,
			ProfitYuan:    fenToYuan(term.Fen - term.CostFen),
			Currency:      cur,
			PaidAt:        term.PaidAt,
			Status:        ordStatus,
			Note:          term.Note,
			ServiceStatus: st,
			DaysRemaining: days,
		})
	}

	var currentOrder *agentOrderView
	serviceStatus := "expired"
	var termStart, termEnd, product string
	var daysRemaining int
	var lastActivityMS int64
	if len(orders) > 0 {
		last := orders[len(orders)-1]
		currentOrder = &last
		serviceStatus = last.ServiceStatus
		termStart = last.Start
		termEnd = last.End
		product = last.Product
		daysRemaining = last.DaysRemaining
		if parsed, err := parseDateUTC(last.Start); err == nil {
			lastActivityMS = parsed.UnixMilli()
		}
	}

	access := agentCustomerAccess{State: "none"}
	var clientView *agentCustomerClient
	devices := []agentCustomerDevice{}
	deviceIndex := map[string]int{}
	interval := defaultSyncSeconds
	if snap.hasPolicy {
		interval = snap.policy.IntervalSeconds
	}
	if c.Family != "" && snap.records != nil {
		pid := c.person().id(c.Family)
		rec := snap.records[pid]
		if st, until := rec.summaryState(snap.now); st != "" {
			access.State = st
			if until > 0 {
				access.Until = until
				access.UntilAt = time.UnixMilli(until).UTC().Format(time.RFC3339)
			}
		}
		worstSt, worstReason, worstHash, worstVer, worstRejAt, worstRejCnt := worstIntegrityStatus(rec.slots())
		aggAudit := aggregateDeviceAudit(rec.slots(), snap.now)
		if primary := rec.primaryClientSlot(snap.now, interval); primary != nil {
			clientName, version, st, lastSeen, online := primary.clientInfo(snap.now, interval)
			if clientName != "" {
				cv := &agentCustomerClient{
					Client:                   clientName,
					Version:                  version,
					State:                    st,
					Online:                   online,
					LastSeen:                 lastSeen,
					IntegrityStatus:          worstSt,
					IntegrityReason:          worstReason,
					IntegrityHash:            worstHash,
					IntegrityObservedVersion: worstVer,
					IntegrityCheckedAt:       primary.IntegrityCheckedAt,
					IntegrityRejectedAt:      worstRejAt,
					IntegrityRejectCount:     worstRejCnt,
					Audit:                    aggAudit,
				}
				if snap.hasPolicy && primary.Client != "" {
					if target := snap.policy.selected(primary.Client); snap.policy.release(primary.Client, target) != nil &&
						primary.Permit.active(snap.now) && compareUpdateVersions(target, primary.Version) > 0 {
						cv.Available = target
					}
					cv.TargetVersion = snap.policy.targetSlotFor(pid, *primary, c.AutoUpgrade)
					cv.UpgradePending = snap.policy.offerSlotFor(pid, *primary, c.AutoUpgrade) != nil && primary.Permit.active(snap.now)
					cv.ManualTarget = snap.policy.manualSlot(pid, *primary) && cv.UpgradePending
				}
				clientView = cv
			}
		} else if worstSt != "" || len(aggAudit) > 0 {
			clientView = &agentCustomerClient{
				IntegrityStatus:          worstSt,
				IntegrityReason:          worstReason,
				IntegrityHash:            worstHash,
				IntegrityObservedVersion: worstVer,
				IntegrityRejectedAt:      worstRejAt,
				IntegrityRejectCount:     worstRejCnt,
				Audit:                    aggAudit,
			}
		}
		for _, slot := range rec.slots() {
			if slot.Revoked {
				continue
			}
			st := slot.state(snap.now)
			if st == "none" {
				continue
			}
			clientName, version, clientSt, lastSeen, online := slot.clientInfo(snap.now, interval)
			if lastSeen > lastActivityMS {
				lastActivityMS = lastSeen
			}
			dev := agentCustomerDevice{
				DeviceID:                 slot.DeviceID,
				Label:                    displayDeviceLabel(slot.DeviceID, slot.Label),
				State:                    st,
				Client:                   clientName,
				Version:                  version,
				ClientState:              clientSt,
				Online:                   online,
				LastSeen:                 lastSeen,
				IssuedAt:                 slot.IssuedAt,
				RedeemedAt:               slot.RedeemedAt,
				ExpiresAt:                slot.Expires,
				IntegrityStatus:          slot.IntegrityStatus,
				IntegrityReason:          slot.IntegrityReason,
				IntegrityHash:            slot.IntegrityHash,
				IntegrityObservedVersion: slot.IntegrityObservedVersion,
				IntegrityCheckedAt:       slot.IntegrityCheckedAt,
				IntegrityRejectedAt:      slot.IntegrityRejectedAt,
				IntegrityRejectCount:     slot.IntegrityRejectCount,
				Audit:                    slices.Clone(slot.Audit),
			}
			if slot.isActive(snap.now) {
				dev.Until = slot.Permit.Until
			} else if slot.isPending(snap.now) {
				uses := slot.Uses
				rem := slot.remainingUses()
				dev.MaxUses = slot.effectiveMaxUses()
				dev.Uses = &uses
				dev.RemainingUses = &rem
			}
			deviceIndex[slot.DeviceID] = len(devices)
			devices = append(devices, dev)
		}
	}

	usageView := agentCustomerUsage{Pools: []agentCustomerPoolUsage{}}
	if c.Family != "" {
		if report, ok := snap.reports[c.Family]; ok {
			for _, pool := range report.Pools {
				for _, m := range pool.Members {
					if !strings.EqualFold(m.Name, c.Email) {
						continue
					}
					usd := roundFloat4(m.USD())
					toks := m.TotalTokens
					if toks == 0 {
						toks = m.Amount.TotalTokens()
					}
					pu := agentCustomerPoolUsage{
						Pool:              pool.Name,
						USD:               usd,
						InputUSD:          roundFloat4(m.Input),
						OutputUSD:         roundFloat4(m.Output),
						CacheUSD:          roundFloat4(m.Cache),
						TotalTokens:       toks,
						EstimatedTokens:   m.EstimatedTokens,
						Unpriced:          m.Unpriced,
						UnpricedModels:    UnpricedModelCounts(m.Models),
						WindowPct:         cloneFloat(m.WindowPct),
						WindowPctBasis:    m.WindowPctBasis,
						SharePct:          cloneFloat(m.SharePct),
						QuotaLimitX:       m.QuotaLimitX,
						QuotaLimitPct:     m.QuotaLimitPct,
						QuotaLimitUsedPct: cloneFloat(m.QuotaLimitUsedPct),
						OverQuotaLimit:    m.OverQuotaLimit,
						LastReportAt:      m.At,
						Coverage:          m.Coverage,
						Reasons:           slices.Clone(m.Reasons),
						DeviceCount:       m.DeviceCount,
						Devices:           slices.Clone(m.Devices),
					}
					if m.PreReset != nil {
						pr := *m.PreReset
						pr.Models = slices.Clone(m.PreReset.Models)
						pu.PreReset = &pr
						pu.PreResetTokens = m.PreResetTokens
						pu.PreResetEstimatedTokens = m.PreResetEstimatedTokens
					}
					if includeDetail {
						pu.TimelineSource = m.TimelineSource
						pu.Timeline = slices.Clone(m.Timeline)
						pu.CycleTimeline = slices.Clone(m.CycleTimeline)
						pu.Models = slices.Clone(m.Models)
						pu.CycleModels = slices.Clone(m.CycleModels)
					}
					for _, md := range m.Devices {
						if pos, exists := deviceIndex[md.DeviceID]; exists {
							devices[pos].USD = roundFloat4(devices[pos].USD + md.USD)
							devices[pos].TotalTokens += md.TotalTokens
							devices[pos].Unpriced += md.Unpriced
							if len(md.UnpricedModels) > 0 {
								devices[pos].UnpricedModels = mergeUnpricedModelCounts(devices[pos].UnpricedModels, md.UnpricedModels)
							}
							if md.EstimatedTokens {
								devices[pos].EstimatedTokens = true
							}
							if md.LastReportAt > devices[pos].LastReportAt {
								devices[pos].LastReportAt = md.LastReportAt
							}
						} else {
							deviceIndex[md.DeviceID] = len(devices)
							devices = append(devices, agentCustomerDevice{
								DeviceID:        md.DeviceID,
								Label:           displayDeviceLabel(md.DeviceID, md.Label),
								State:           "reported",
								Client:          md.Client,
								Version:         md.Version,
								ClientState:     md.State,
								Online:          md.Online,
								LastSeen:        md.LastSeen,
								USD:             roundFloat4(md.USD),
								TotalTokens:     md.TotalTokens,
								EstimatedTokens: md.EstimatedTokens,
								Unpriced:        md.Unpriced,
								UnpricedModels:  slices.Clone(md.UnpricedModels),
								LastReportAt:    md.LastReportAt,
							})
						}
					}
					usageView.Pools = append(usageView.Pools, pu)
					usageView.TotalUSD = roundFloat4(usageView.TotalUSD + usd)
					usageView.TotalTokens += toks
					if m.EstimatedTokens {
						usageView.EstimatedTokens = true
					}
					if m.At > usageView.LastReportAt {
						usageView.LastReportAt = m.At
					}
					if m.At > lastActivityMS {
						lastActivityMS = m.At
					}
					if m.OverQuotaLimit {
						usageView.OverQuotaLimit = true
					}
				}
			}
		}
	}

	effAuto := true
	if snap.hasPolicy {
		effAuto = snap.policy.autoUpgradeFor(c.AutoUpgrade)
	} else if c.AutoUpgrade != nil {
		effAuto = *c.AutoUpgrade
	}

	return agentCustomerView{
		ID:                   idStr,
		StableID:             stableID,
		Email:                emailOut,
		Salutation:           c.Salutation,
		Contact:              contactOut,
		DisplayName:          displayName,
		Alias:                c.Alias,
		Family:               c.Family,
		Assigned:             c.Family != "",
		Exempt:               c.ViewOnly,
		AutoUpgrade:          cloneBoolPtr(c.AutoUpgrade),
		EffectiveAutoUpgrade: effAuto,
		Source:               c.Source,
		Intent:               c.Intent,
		Note:                 c.Note,
		QuotaLimitX:          c.QuotaLimitX,
		QuotaLimitPct:        c.QuotaLimitPct,
		CycleQuotaLimitX:     c.CycleQuotaLimitX,
		CycleQuotaLimitPct:   c.CycleQuotaLimitPct,
		CycleQuotaLimitUntil: c.CycleQuotaLimitUntil,
		UsageSince:           c.UsageSince,
		EffectiveUsageSince:  customerEffectiveUsageSince(snap.book, c),
		OverQuotaLimit:       usageView.OverQuotaLimit,
		ServiceStatus:        serviceStatus,
		Product:              product,
		TermStart:            termStart,
		TermEnd:              termEnd,
		DaysRemaining:        daysRemaining,
		OrderCount:           len(orders),
		TotalPaidFen:         totalPaidFen,
		TotalPaidYuan:        fenToYuan(totalPaidFen),
		TotalCostFen:         totalCostFen,
		TotalCostYuan:        fenToYuan(totalCostFen),
		CurrentOrder:         currentOrder,
		Orders:               orders,
		Access:               access,
		Client:               clientView,
		DeviceCount:          len(devices),
		Devices:              devices,
		Usage:                usageView,
		lastActivityMS:       lastActivityMS,
	}
}

func (snap agentSnapshot) buildPoolSummary(familyName string, pool Pool) agentPoolSummary {
	var capPtr *float64
	if capVal := snap.book.Capacities[familyName][pool.Name]; capVal > 0 {
		v := capVal
		capPtr = &v
	} else if pool.Audit != nil && pool.Audit.CapacityX != nil && *pool.Audit.CapacityX > 0 {
		v := *pool.Audit.CapacityX
		capPtr = &v
	}
	var totalTokens int64
	var estimated bool
	for _, m := range pool.Members {
		if m.Coverage == "exempt" {
			continue
		}
		if m.TotalTokens > 0 {
			totalTokens += m.TotalTokens
		} else {
			totalTokens += m.Amount.TotalTokens()
		}
		if m.EstimatedTokens {
			estimated = true
		}
	}
	if totalTokens == 0 && pool.Total.TotalTokens() > 0 {
		totalTokens = pool.Total.TotalTokens()
	}
	est := pool.Estimate
	estBasis := pool.EstimateBasis
	estBias := pool.EstimateBias
	estNote := pool.EstimateNote
	if est <= 0 {
		if res := (*Server)(nil).resolvePoolEstimateLocal(familyName, &pool); res.Value > 0 {
			est = res.Value
			estBasis = res.Basis
			estBias = res.Bias
			estNote = res.Note
		}
	}
	resetAt := ""
	if pool.Reset > 0 {
		resetAt = time.UnixMilli(pool.Reset).UTC().Format(time.RFC3339)
	}
	return agentPoolSummary{
		Name:                pool.Name,
		Capacity:            capPtr,
		Used:                cloneFloat(pool.Used),
		Remaining:           remainingPtr(pool.Used),
		SessionUsed:         cloneFloat(pool.SessionUsed),
		SessionRemaining:    remainingPtr(pool.SessionUsed),
		SessionReset:        pool.SessionReset,
		Reset:               pool.Reset,
		ResetAt:             resetAt,
		Estimate:            est,
		EstimateBasis:       estBasis,
		EstimateBias:        estBias,
		EstimateNote:        estNote,
		ArchivedPreResetUSD: pool.ArchivedPreResetUSD,
		SinglePoolEstimate:  pool.SinglePoolEstimate,
		CycleEstimate:       pool.CycleEstimate,
		EarlyResetCount:     pool.EarlyResetCount,
		EarlyResetAt:        pool.EarlyResetAt,
		EarlyResets:         slices.Clone(pool.EarlyResets),
		CycleStart:          pool.CycleStart,
		QuotaSource:         pool.QuotaSource,
		QuotaReadAt:         pool.QuotaReadAt,
		LastUsageAt:         pool.LastUsageAt,
		QuotaBehindUsage:    pool.QuotaBehindUsage,
		QuotaLagSeconds:     pool.QuotaLagSeconds,
		QuotaOnly:           pool.QuotaOnly,
		TotalUSD:            roundFloat4(pool.Total.USD()),
		TotalTokens:         totalTokens,
		EstimatedTokens:     estimated,
	}
}

func (snap agentSnapshot) buildFamilyCard(name string, mask bool) agentFamilyCard {
	report := snap.reports[name]
	owner := snap.book.Owners[name]
	if mask && owner != "" {
		owner = maskEmail(owner)
	}
	seatCap := report.SeatLimit
	if seatCap == 0 {
		seatCap = 6
	}
	emptySeats := max(0, seatCap-report.OccupiedSeats)
	pools := make([]agentPoolSummary, 0, len(report.Pools))
	for _, p := range report.Pools {
		pools = append(pools, snap.buildPoolSummary(name, p))
	}
	return agentFamilyCard{
		Name:          name,
		IsDefault:     snap.book.Name == name,
		Owner:         owner,
		PlanLabel:     planLabelForCapacities(snap.book.Capacities[name]),
		SeatCapacity:  seatCap,
		UsedSeats:     report.OccupiedSeats,
		PaidMembers:   report.PaidCount,
		ExemptMembers: report.ExemptCount,
		ActiveMembers: report.ActiveCount,
		EmptySeats:    emptySeats,
		RefreshStatus: report.RefreshStatus,
		Pools:         pools,
	}
}

func (snap agentSnapshot) buildFamilyDetail(name string, expiringDays int, mask bool) agentFamilyDetail {
	report := snap.reports[name]
	owner := snap.book.Owners[name]
	if mask && owner != "" {
		owner = maskEmail(owner)
	}
	seatCap := report.SeatLimit
	if seatCap == 0 {
		seatCap = 6
	}
	emptySeats := max(0, seatCap-report.OccupiedSeats)
	slots := make([]string, 0, emptySeats)
	for i := report.OccupiedSeats + 1; i <= seatCap; i++ {
		slots = append(slots, fmt.Sprintf("seat-%d", i))
	}

	pools := make([]agentPoolDetail, 0, len(report.Pools))
	for _, p := range report.Pools {
		members := make([]Member, len(p.Members))
		for i, m := range p.Members {
			m.Amount = cloneAmount(m.Amount)
			if m.PreReset != nil {
				pr := cloneAmount(*m.PreReset)
				m.PreReset = &pr
			}
			if mask {
				m.Name = maskEmail(m.Name)
			}
			members[i] = m
		}
		histCopy := make([]Closed, len(p.History))
		for hIdx, h := range p.History {
			hc := h
			if len(h.Members) > 0 {
				hc.Members = make([]ArchivedMember, len(h.Members))
				for amIdx, am := range h.Members {
					amc := am
					if mask {
						amc.Name = maskEmail(amc.Name)
					}
					hc.Members[amIdx] = amc
				}
			}
			histCopy[hIdx] = hc
		}
		var cycleTotalCopy *Amount
		if p.CycleTotal != nil {
			ct := *p.CycleTotal
			ct.Models = slices.Clone(p.CycleTotal.Models)
			cycleTotalCopy = &ct
		}
		pools = append(pools, agentPoolDetail{
			agentPoolSummary:   snap.buildPoolSummary(name, p),
			Start:              p.Start,
			Read:               p.Read,
			AtRead:             p.AtRead,
			Reason:             p.Reason,
			Coverage:           p.Coverage,
			Issues:             slices.Clone(p.Issues),
			Total:              p.Total,
			CycleTotal:         cycleTotalCopy,
			Audit:              p.Audit,
			UsageTimeline:      slices.Clone(p.UsageTimeline),
			CycleUsageTimeline: slices.Clone(p.CycleUsageTimeline),
			Members:            members,
			History:            histCopy,
			Observations:       slices.Clone(p.Observations),
			CycleObservations:  slices.Clone(p.CycleObservations),
		})
	}

	memberRows := []agentFamilyMemberRow{}
	for idx, c := range snap.book.Customers {
		if c.Family != name {
			continue
		}
		cv := snap.buildCustomerView(idx, expiringDays, mask, false)
		memberRows = append(memberRows, agentFamilyMemberRow{
			CustomerID:           cv.ID,
			StableID:             cv.StableID,
			Email:                cv.Email,
			Salutation:           cv.Salutation,
			Alias:                cv.Alias,
			DisplayName:          cv.DisplayName,
			Exempt:               cv.Exempt,
			AutoUpgrade:          cloneBoolPtr(cv.AutoUpgrade),
			EffectiveAutoUpgrade: cv.EffectiveAutoUpgrade,
			Product:              cv.Product,
			TermStart:            cv.TermStart,
			TermEnd:              cv.TermEnd,
			ServiceStatus:        cv.ServiceStatus,
			DaysRemaining:        cv.DaysRemaining,
			QuotaLimitX:          cv.QuotaLimitX,
			QuotaLimitPct:        cv.QuotaLimitPct,
			CycleQuotaLimitX:     cv.CycleQuotaLimitX,
			CycleQuotaLimitPct:   cv.CycleQuotaLimitPct,
			CycleQuotaLimitUntil: cv.CycleQuotaLimitUntil,
			UsageSince:           cv.UsageSince,
			EffectiveUsageSince:  cv.EffectiveUsageSince,
			AccessState:          cv.Access.State,
			Client:               cv.Client,
			DeviceCount:          cv.DeviceCount,
			Devices:              cv.Devices,
		})
	}

	var caps map[string]float64
	if len(snap.book.Capacities[name]) > 0 {
		caps = maps.Clone(snap.book.Capacities[name])
	}

	return agentFamilyDetail{
		Name:               name,
		IsDefault:          snap.book.Name == name,
		Owner:              owner,
		PlanLabel:          planLabelForCapacities(caps),
		Capacities:         caps,
		SeatCapacity:       seatCap,
		UsedSeats:          report.OccupiedSeats,
		PaidMembers:        report.PaidCount,
		ExemptMembers:      report.ExemptCount,
		ActiveMembers:      report.ActiveCount,
		EmptySeats:         emptySeats,
		EmptySeatSlots:     slots,
		RefreshRequestedAt: report.RefreshRequestedAt,
		RefreshCompletedAt: report.RefreshCompletedAt,
		RefreshStatus:      report.RefreshStatus,
		Pools:              pools,
		Members:            memberRows,
	}
}

func (snap agentSnapshot) buildFinance(monthFilter, familyFilter, productFilter, currencyFilter string, expiringDays int, mask bool) map[string]any {
	byCurrency := map[string]*agentCurrencyFinance{}
	byMonth := map[string]*agentFinanceBucket{}
	byFamily := map[string]*agentFinanceBucket{}
	byFamilyCustomers := map[string]map[string]bool{}
	byProduct := map[string]*agentFinanceBucket{}
	intents := map[string]int{}
	pendingOrders := []agentOrderView{}

	getCurrency := func(cur string) *agentCurrencyFinance {
		acc := byCurrency[cur]
		if acc == nil {
			acc = &agentCurrencyFinance{Currency: cur}
			byCurrency[cur] = acc
		}
		return acc
	}
	addBucket := func(m map[string]*agentFinanceBucket, key, cur string, fen, cost int64) {
		k := key + "\x00" + cur
		b := m[k]
		if b == nil {
			b = &agentFinanceBucket{Key: key, Currency: cur}
			m[k] = b
		}
		b.OrderCount++
		b.RevenueFen += fen
		b.CostFen += cost
		b.ProfitFen = b.RevenueFen - b.CostFen
		b.RevenueYuan = fenToYuan(b.RevenueFen)
		b.CostYuan = fenToYuan(b.CostFen)
		b.ProfitYuan = fenToYuan(b.ProfitFen)
	}

	for idx, c := range snap.book.Customers {
		famName := c.Family
		if famName == "" {
			famName = "(unassigned)"
		}
		if familyFilter != "" {
			if strings.EqualFold(familyFilter, "unassigned") || strings.EqualFold(familyFilter, "none") {
				if c.Family != "" {
					continue
				}
			} else if !strings.EqualFold(c.Family, familyFilter) {
				continue
			}
		}
		customerMatched := false
		custName := c.Salutation
		if custName == "" {
			custName = c.Alias
		}
		if custName == "" {
			if mask {
				custName = maskEmail(c.Email)
			} else {
				custName = c.Email
			}
		}
		for _, term := range c.Terms {
			cur := termCurrency(term)
			if currencyFilter != "" && !strings.EqualFold(cur, currencyFilter) {
				continue
			}
			month := ""
			if len(term.Start) >= 7 {
				month = term.Start[:7]
			}
			if monthFilter != "" && month != monthFilter {
				continue
			}
			prod := term.Product
			if prod == "" {
				prod = "未指定产品"
			}
			if productFilter != "" && !strings.Contains(strings.ToLower(prod), strings.ToLower(productFilter)) {
				continue
			}
			customerMatched = true
			ordStatus := term.Status
			if ordStatus == "" {
				ordStatus = "paid"
			}
			cf := getCurrency(cur)
			cf.OrderCount++
			switch ordStatus {
			case "refunded":
				cf.RefundedOrderCount++
				cf.RefundedFen += term.Fen
				cf.RefundedYuan = fenToYuan(cf.RefundedFen)
			case "pending", "unpaid":
				cf.PendingOrderCount++
				cf.PendingFen += term.Fen
				cf.PendingYuan = fenToYuan(cf.PendingFen)
				st, days := computeTermState(term, snap.todayDate, expiringDays)
				pendingOrders = append(pendingOrders, agentOrderView{
					OrderID:       agentOrderID(c.Email, term.Start),
					CustomerID:    strconv.Itoa(idx + 1),
					CustomerName:  custName,
					Family:        c.Family,
					Start:         term.Start,
					StartAt:       term.StartAt,
					End:           term.End,
					Product:       term.Product,
					Fen:           term.Fen,
					Yuan:          fenToYuan(term.Fen),
					CostFen:       term.CostFen,
					CostYuan:      fenToYuan(term.CostFen),
					ProfitFen:     term.Fen - term.CostFen,
					ProfitYuan:    fenToYuan(term.Fen - term.CostFen),
					Currency:      cur,
					PaidAt:        term.PaidAt,
					Status:        ordStatus,
					Note:          term.Note,
					ServiceStatus: st,
					DaysRemaining: days,
				})
				cf.CostFen += term.CostFen
				cf.ProfitFen = cf.RevenueFen - cf.CostFen
				cf.CostYuan = fenToYuan(cf.CostFen)
				cf.ProfitYuan = fenToYuan(cf.ProfitFen)
			default:
				cf.RevenueFen += term.Fen
				cf.CostFen += term.CostFen
				cf.ProfitFen = cf.RevenueFen - cf.CostFen
				cf.RevenueYuan = fenToYuan(cf.RevenueFen)
				cf.CostYuan = fenToYuan(cf.CostFen)
				cf.ProfitYuan = fenToYuan(cf.ProfitFen)
				addBucket(byMonth, month, cur, term.Fen, term.CostFen)
				addBucket(byFamily, famName, cur, term.Fen, term.CostFen)
				fk := famName + "\x00" + cur
				if byFamilyCustomers[fk] == nil {
					byFamilyCustomers[fk] = map[string]bool{}
				}
				byFamilyCustomers[fk][c.Email] = true
				addBucket(byProduct, prod, cur, term.Fen, term.CostFen)
			}
		}
		if customerMatched {
			intent := strings.TrimSpace(c.Intent)
			if intent == "" {
				intent = "未标注"
			}
			intents[intent]++
		}
	}

	sortBuckets := func(m map[string]*agentFinanceBucket, descKey bool) []agentFinanceBucket {
		out := make([]agentFinanceBucket, 0, len(m))
		for k, v := range m {
			if set, ok := byFamilyCustomers[k]; ok {
				v.CustomerCount = len(set)
			}
			out = append(out, *v)
		}
		slices.SortFunc(out, func(a, b agentFinanceBucket) int {
			if descKey {
				if d := cmp.Compare(b.Key, a.Key); d != 0 {
					return d
				}
			} else {
				if d := cmp.Compare(a.Key, b.Key); d != 0 {
					return d
				}
			}
			return cmp.Compare(a.Currency, b.Currency)
		})
		return out
	}

	currencyOut := map[string]agentCurrencyFinance{}
	for k, v := range byCurrency {
		currencyOut[k] = *v
	}

	return map[string]any{
		"filters": map[string]string{
			"month":    monthFilter,
			"family":   familyFilter,
			"product":  productFilter,
			"currency": currencyFilter,
		},
		"byCurrency":    currencyOut,
		"byMonth":       sortBuckets(byMonth, true),
		"byFamily":      sortBuckets(byFamily, false),
		"byProduct":     sortBuckets(byProduct, false),
		"intents":       intents,
		"pendingOrders": pendingOrders,
	}
}

func (snap agentSnapshot) buildAlerts(expiringDays int, mask bool) []agentAlert {
	alerts := []agentAlert{}
	nowMS := snap.now.UnixMilli()
	offlineThresholdMS := int64(agentOfflineAlertAfter / time.Millisecond)

	for idx, c := range snap.book.Customers {
		cv := snap.buildCustomerView(idx, expiringDays, mask, false)
		name := cv.DisplayName
		if cv.Salutation != "" {
			name = cv.Salutation
		}
		// 1. Expired or expiring soon
		switch cv.ServiceStatus {
		case "expired":
			alerts = append(alerts, agentAlert{
				Severity:        "high",
				Code:            "customer_expired",
				Family:          c.Family,
				CustomerID:      cv.ID,
				CustomerName:    name,
				Summary:         fmt.Sprintf("客户 %s（%s）服务期已于 %s 到期（逾期 %d 天）", name, cv.Product, cv.TermEnd, -cv.DaysRemaining),
				SuggestedAction: fmt.Sprintf("确认续费意向（当前：%s）；续费可调用 POST /v1/agent/customers/%s/orders，若不续费请移除或撤销授权", c.Intent, cv.ID),
				Details: map[string]any{
					"termEnd":       cv.TermEnd,
					"daysRemaining": cv.DaysRemaining,
					"intent":        c.Intent,
				},
			})
		case "expiring":
			sev := "medium"
			if cv.DaysRemaining <= 2 {
				sev = "high"
			}
			alerts = append(alerts, agentAlert{
				Severity:        sev,
				Code:            "customer_expiring_soon",
				Family:          c.Family,
				CustomerID:      cv.ID,
				CustomerName:    name,
				Summary:         fmt.Sprintf("客户 %s（%s）将在 %d 天后到期（%s）", name, cv.Product, cv.DaysRemaining, cv.TermEnd),
				SuggestedAction: fmt.Sprintf("提前提醒续费；续费可调用 POST /v1/agent/customers/%s/orders", cv.ID),
				Details: map[string]any{
					"termEnd":       cv.TermEnd,
					"daysRemaining": cv.DaysRemaining,
					"intent":        c.Intent,
				},
			})
		}

		// 2. Over personal soft quota limit
		for _, pu := range cv.Usage.Pools {
			if pu.OverQuotaLimit {
				alerts = append(alerts, agentAlert{
					Severity:        "high",
					Code:            "member_over_quota_limit",
					Family:          c.Family,
					CustomerID:      cv.ID,
					CustomerName:    name,
					Summary:         fmt.Sprintf("成员 %s 在 %s 的 %s 池已超出软上限标记（已占整窗 %.2f%% / 上限 %.2f%%）", name, c.Family, pu.Pool, derefFloat(pu.WindowPct), pu.QuotaLimitPct),
					SuggestedAction: fmt.Sprintf("核查本周用量明细 GET /v1/agent/customers/%s，按需沟通或调整软上限 POST /v1/agent/customers/%s/limit", cv.ID, cv.ID),
					Details: map[string]any{
						"pool":              pu.Pool,
						"windowPct":         pu.WindowPct,
						"quotaLimitX":       pu.QuotaLimitX,
						"quotaLimitPct":     pu.QuotaLimitPct,
						"quotaLimitUsedPct": pu.QuotaLimitUsedPct,
					},
				})
			}
		}

		// 3. Active non-exempt reporter offline > 24h
		if !c.ViewOnly && c.Family != "" && cv.Access.State == "active" {
			var lastActive int64
			if cv.Client != nil && cv.Client.LastSeen > lastActive {
				lastActive = cv.Client.LastSeen
			}
			for _, dev := range cv.Devices {
				if dev.State == "active" {
					if dev.LastSeen > lastActive {
						lastActive = dev.LastSeen
					}
					if dev.LastReportAt > lastActive {
						lastActive = dev.LastReportAt
					}
				}
			}
			if cv.Usage.LastReportAt > lastActive {
				lastActive = cv.Usage.LastReportAt
			}
			pid := c.person().id(c.Family)
			permitFrom := int64(0)
			if snap.records != nil {
				for _, slot := range snap.records[pid].slots() {
					if slot.isActive(snap.now) && slot.Permit.From > permitFrom {
						permitFrom = slot.Permit.From
					}
				}
			}
			offline := false
			var silenceHours float64
			if lastActive > 0 && nowMS-lastActive > offlineThresholdMS {
				offline = true
				silenceHours = roundMoney2(float64(nowMS-lastActive) / float64(time.Hour/time.Millisecond))
			} else if lastActive == 0 && permitFrom > 0 && nowMS-permitFrom > offlineThresholdMS {
				offline = true
				silenceHours = roundMoney2(float64(nowMS-permitFrom) / float64(time.Hour/time.Millisecond))
			}
			if offline {
				alerts = append(alerts, agentAlert{
					Severity:        "medium",
					Code:            "member_reporter_offline",
					Family:          c.Family,
					CustomerID:      cv.ID,
					CustomerName:    name,
					Summary:         fmt.Sprintf("活跃上报成员 %s（%s）已超过 %.1f 小时未上报或离线", name, c.Family, silenceHours),
					SuggestedAction: "检查成员端 agy-usage / family-usage 插件是否运行在线，必要时提醒重启或重新签发邀请",
					Details: map[string]any{
						"lastActiveAt": lastActive,
						"silenceHours": silenceHours,
					},
				})
			}
		}

		// 3b. Client integrity tamper / unofficial build alert
		if c.Family != "" && snap.records != nil {
			pid := c.person().id(c.Family)
			for _, slot := range snap.records[pid].slots() {
				if slot.Revoked || slot.IntegrityStatus != integrityStatusTampered {
					continue
				}
				reason := slot.IntegrityReason
				if reason == "" {
					reason = "客户端未通过官方哈希或签名校验"
				}
				hashPreview := slot.IntegrityHash
				if len(hashPreview) > 16 {
					hashPreview = hashPreview[:16]
				}
				alerts = append(alerts, agentAlert{
					Severity:        "high",
					Code:            "client_integrity_tampered",
					Family:          c.Family,
					CustomerID:      cv.ID,
					CustomerName:    name,
					Summary:         fmt.Sprintf("成员 %s（%s · 设备 %s）检测到非官方或疑似篡改客户端（已被 403 拦截 %d 次）：%s", name, c.Family, displayDeviceLabel(slot.DeviceID, slot.Label), max(1, slot.IntegrityRejectCount), reason),
					SuggestedAction: fmt.Sprintf("核查成员端是否自行修改/编译插件，必要时撤销该设备 POST /v1/agent/invites {\"action\":\"revoke\",\"customerId\":%q,\"deviceId\":%q} 并要求重装官方签名版", cv.ID, slot.DeviceID),
					Details: map[string]any{
						"deviceId":        slot.DeviceID,
						"deviceLabel":     displayDeviceLabel(slot.DeviceID, slot.Label),
						"observedVersion": slot.IntegrityObservedVersion,
						"observedHash":    hashPreview,
						"reason":          reason,
						"rejectedAt":      slot.IntegrityRejectedAt,
						"rejectCount":     slot.IntegrityRejectCount,
					},
				})
			}

			// 3c. Proxy / transport environment block alert
			for _, slot := range snap.records[pid].slots() {
				if !slot.isActive(snap.now) {
					continue
				}
				var blocking []string
				for _, tag := range slot.Audit {
					if isBlockingAuditTag(tag) {
						blocking = append(blocking, tag)
					}
				}
				if slot.State != "proxy-env-blocked" && len(blocking) == 0 {
					continue
				}
				devLabel := displayDeviceLabel(slot.DeviceID, slot.Label)
				reasonSummary := strings.Join(slot.Audit, ", ")
				if reasonSummary == "" {
					reasonSummary = "客户端上报 proxy-env-blocked"
				}
				alerts = append(alerts, agentAlert{
					Severity:        "high",
					Code:            "client_proxy_env_blocked",
					Family:          c.Family,
					CustomerID:      cv.ID,
					CustomerName:    name,
					Summary:         fmt.Sprintf("成员 %s（%s · 设备 %s）触发本地反代或 hosts 劫持阻断：%s", name, c.Family, devLabel, reasonSummary),
					SuggestedAction: "通知成员清理本地端点覆盖环境变量（如 CODE_ASSIST_ENDPOINT / GEMINI_API_BASE）或 hosts 劫持条目后重启插件恢复上报",
					Details: map[string]any{
						"deviceId":      slot.DeviceID,
						"deviceLabel":   devLabel,
						"clientState":   slot.State,
						"audit":         slices.Clone(slot.Audit),
						"blockingAudit": blocking,
						"lastSeen":      slot.LastSeen,
					},
				})
			}
		}
	}

	customerByEmail := make(map[string]struct {
		id   string
		name string
	}, len(snap.book.Customers))
	for idx, c := range snap.book.Customers {
		nm := c.Salutation
		if nm == "" {
			nm = c.Alias
		}
		if nm == "" {
			if mask {
				nm = maskEmail(c.Email)
			} else {
				nm = c.Email
			}
		}
		customerByEmail[strings.ToLower(strings.TrimSpace(c.Email))] = struct {
			id   string
			name string
		}{id: strconv.Itoa(idx + 1), name: nm}
	}

	for _, fam := range snap.reportOrder {
		report := snap.reports[fam]
		// 4. Quota behind usage + consistency audit anomalies
		for _, pool := range report.Pools {
			if pool.QuotaBehindUsage {
				lagMin := int64(math.Ceil(float64(pool.QuotaLagSeconds) / 60.0))
				alerts = append(alerts, agentAlert{
					Severity:        "medium",
					Code:            "family_quota_behind_usage",
					Family:          fam,
					Summary:         fmt.Sprintf("家庭组 %s 的 %s 池官方额度读数落后最新消费约 %d 分钟", fam, pool.Name, lagMin),
					SuggestedAction: fmt.Sprintf("可调用 POST /v1/agent/refresh {\"family\": %q} 触发 VPS 美区官方对齐刷新", fam),
					Details: map[string]any{
						"pool":            pool.Name,
						"quotaLagSeconds": pool.QuotaLagSeconds,
						"quotaReadAt":     pool.QuotaReadAt,
						"lastUsageAt":     pool.LastUsageAt,
					},
				})
			}
			if pool.Audit != nil {
				for _, sig := range pool.Audit.Signals {
					switch sig.Kind {
					case "leak_risk":
						alerts = append(alerts, agentAlert{
							Severity:        "high",
							Code:            "leak_risk",
							Family:          fam,
							Summary:         fmt.Sprintf("家庭组 %s（%s）疑似漏报或反代分流：%s", fam, pool.Name, sig.Detail),
							SuggestedAction: "排查是否有成员设备未上报/停用插件、存在未统计的客户端或反代分流；切勿将其按活跃预扣剔除",
							Details: map[string]any{
								"pool":         pool.Name,
								"signalKind":   sig.Kind,
								"detail":       sig.Detail,
								"estimate":     pool.Estimate,
								"estimateBias": pool.EstimateBias,
								"estimateNote": pool.EstimateNote,
							},
						})
					case "prejoin_pollution":
						cust := customerByEmail[strings.ToLower(strings.TrimSpace(sig.Member))]
						action := "核查疑似成员入组时间，并通过 PATCH /v1/agent/customers/{id} 设置 usageSince 截断入组前历史脏桶"
						if cust.id != "" {
							action = fmt.Sprintf("核查成员 %s 入组时间并设置 usageSince 截断入组前旧账：PATCH /v1/agent/customers/%s {\"usageSince\": <入组毫秒时间戳>}", cust.name, cust.id)
						}
						alerts = append(alerts, agentAlert{
							Severity:        "high",
							Code:            "prejoin_pollution",
							Family:          fam,
							CustomerID:      cust.id,
							CustomerName:    cust.name,
							Summary:         fmt.Sprintf("家庭组 %s（%s）检测到疑似入组前/组外串账：%s", fam, pool.Name, sig.Detail),
							SuggestedAction: action,
							Details: map[string]any{
								"pool":         pool.Name,
								"signalKind":   sig.Kind,
								"detail":       sig.Detail,
								"estimate":     pool.Estimate,
								"estimateBias": pool.EstimateBias,
							},
						})
					case "estimate_anomaly":
						alerts = append(alerts, agentAlert{
							Severity:        "high",
							Code:            "estimate_anomaly",
							Family:          fam,
							Summary:         fmt.Sprintf("家庭组 %s（%s）整窗估值异常：%s", fam, pool.Name, sig.Detail),
							SuggestedAction: "排查是否含入组前旧订阅回填、未定价调用或额度读数滞后，必要时为异常成员设置 usageSince",
							Details: map[string]any{
								"pool":         pool.Name,
								"signalKind":   sig.Kind,
								"detail":       sig.Detail,
								"estimate":     pool.Estimate,
								"estimateBias": pool.EstimateBias,
								"estimateNote": pool.EstimateNote,
							},
						})
					case "unpriced_gap":
						cust := customerByEmail[strings.ToLower(strings.TrimSpace(sig.Member))]
						unpricedCount := pool.Total.Unpriced
						unpricedModels := pool.Total.Models
						if sig.Member != "" {
							for _, pm := range pool.Members {
								if strings.EqualFold(pm.Name, sig.Member) {
									unpricedCount = pm.Unpriced
									unpricedModels = pm.Models
									break
								}
							}
						}
						unpricedSummary, unpricedList := SummarizeUnpricedModels(unpricedCount, unpricedModels)
						details := map[string]any{
							"pool":            pool.Name,
							"signalKind":      sig.Kind,
							"detail":          sig.Detail,
							"unpriced":        unpricedCount,
							"unpricedSummary": unpricedSummary,
						}
						if len(unpricedList) > 0 {
							details["unpricedModels"] = unpricedList
						}
						if sig.Model != "" {
							details["model"] = sig.Model
						}
						alerts = append(alerts, agentAlert{
							Severity:        "medium",
							Code:            "unpriced_gap",
							Family:          fam,
							CustomerID:      cust.id,
							CustomerName:    cust.name,
							Summary:         fmt.Sprintf("家庭组 %s（%s）存在大量未定价调用：%s", fam, pool.Name, sig.Detail),
							SuggestedAction: "检查成员插件价目版本与未定价模型清单，或确认是否含入组前旧订阅未定价调用（可配合 usageSince 清洗）",
							Details:         details,
						})
					}
				}
			}
		}

		// 5. Unauthenticated VPS owner
		if report.RefreshStatus != nil && (report.RefreshStatus.Mode == "unauthenticated" || report.RefreshStatus.NeedsLogin) {
			owner := snap.book.Owners[fam]
			ownerOut := owner
			if mask && ownerOut != "" {
				ownerOut = maskEmail(ownerOut)
			}
			alerts = append(alerts, agentAlert{
				Severity:        "medium",
				Code:            "family_owner_unauthenticated",
				Family:          fam,
				Summary:         fmt.Sprintf("家庭组 %s 主号（%s）尚未完成 VPS 美区官方登录授权", fam, ownerOut),
				SuggestedAction: fmt.Sprintf("在本机运行 %s 完成一次性隔离授权", VPSLoginCommand(ownerOut)),
				Details: map[string]any{
					"owner":  ownerOut,
					"egress": report.RefreshStatus.Egress,
				},
			})
		}

		// 6. Empty sellable seats summary
		seatCap := report.SeatLimit
		if seatCap == 0 {
			seatCap = 6
		}
		emptySeats := max(0, seatCap-report.OccupiedSeats)
		if emptySeats > 0 {
			alerts = append(alerts, agentAlert{
				Severity:        "info",
				Code:            "family_empty_seats",
				Family:          fam,
				Summary:         fmt.Sprintf("家庭组 %s 当前有 %d 个可售空余席位（已占 %d/%d）", fam, emptySeats, report.OccupiedSeats, seatCap),
				SuggestedAction: fmt.Sprintf("新增付费客户并分配至该组可调用 POST /v1/agent/customers {\"family\": %q, ...}", fam),
				Details: map[string]any{
					"emptySeats":    emptySeats,
					"occupiedSeats": report.OccupiedSeats,
					"seatCapacity":  seatCap,
				},
			})
		}
	}

	slices.SortStableFunc(alerts, func(a, b agentAlert) int {
		if d := cmp.Compare(severityRank(a.Severity), severityRank(b.Severity)); d != 0 {
			return d
		}
		if d := cmp.Compare(a.Code, b.Code); d != 0 {
			return d
		}
		if d := cmp.Compare(a.Family, b.Family); d != 0 {
			return d
		}
		return cmp.Compare(a.CustomerID, b.CustomerID)
	})
	return alerts
}

func derefFloat(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

// --- Idempotency store ---

func agentIdempotencyPath(dir string) string {
	return filepath.Join(dir, "agent_idempotency.json")
}

func (manager *Managed) loadIdempotencyLocked(now time.Time) {
	if manager.idempLoaded {
		manager.pruneIdempotencyLocked(now)
		return
	}
	manager.idempLoaded = true
	manager.idempotency = map[string]agentIdempotencyRecord{}
	raw, err := os.ReadFile(agentIdempotencyPath(manager.dir))
	if err != nil {
		return
	}
	var list []agentIdempotencyRecord
	if json.Unmarshal(raw, &list) != nil {
		return
	}
	nowSec := now.Unix()
	for _, rec := range list {
		if rec.Action == "" || rec.Key == "" || rec.ExpiresAt <= nowSec {
			continue
		}
		manager.idempotency[rec.Action+"\x00"+rec.Key] = rec
	}
}

func (manager *Managed) pruneIdempotencyLocked(now time.Time) {
	nowSec := now.Unix()
	for k, rec := range manager.idempotency {
		if rec.ExpiresAt <= nowSec {
			delete(manager.idempotency, k)
		}
	}
	if len(manager.idempotency) <= agentIdempotencyMax {
		return
	}
	list := make([]agentIdempotencyRecord, 0, len(manager.idempotency))
	for _, rec := range manager.idempotency {
		list = append(list, rec)
	}
	slices.SortFunc(list, func(a, b agentIdempotencyRecord) int {
		return cmp.Compare(b.CreatedAt, a.CreatedAt)
	})
	next := make(map[string]agentIdempotencyRecord, agentIdempotencyMax)
	for i := 0; i < agentIdempotencyMax && i < len(list); i++ {
		next[list[i].Action+"\x00"+list[i].Key] = list[i]
	}
	manager.idempotency = next
}

func (manager *Managed) persistIdempotencyLocked() {
	list := make([]agentIdempotencyRecord, 0, len(manager.idempotency))
	for _, rec := range manager.idempotency {
		list = append(list, rec)
	}
	slices.SortFunc(list, func(a, b agentIdempotencyRecord) int {
		return cmp.Compare(a.CreatedAt, b.CreatedAt)
	})
	raw, err := json.Marshal(list)
	if err != nil {
		return
	}
	_ = steady.WriteFile(agentIdempotencyPath(manager.dir), raw, 0600)
}

func (manager *Managed) lookupIdempotencyLocked(action, key, payloadHash string, now time.Time) (rec agentIdempotencyRecord, hit bool, conflict bool) {
	if key == "" {
		return agentIdempotencyRecord{}, false, false
	}
	manager.loadIdempotencyLocked(now)
	stored, ok := manager.idempotency[action+"\x00"+key]
	if !ok {
		return agentIdempotencyRecord{}, false, false
	}
	if stored.PayloadHash != payloadHash {
		return agentIdempotencyRecord{}, true, true
	}
	return stored, true, false
}

func (manager *Managed) recordIdempotencyLocked(action, key, payloadHash string, status int, body []byte, now time.Time) {
	manager.recordIdempotencyWithTTLLocked(action, key, payloadHash, status, body, now, agentIdempotencyTTL)
}

func (manager *Managed) recordIdempotencyWithTTLLocked(action, key, payloadHash string, status int, body []byte, now time.Time, ttl time.Duration) {
	if key == "" {
		return
	}
	if ttl <= 0 || ttl > agentIdempotencyTTL {
		ttl = agentIdempotencyTTL
	}
	manager.loadIdempotencyLocked(now)
	rec := agentIdempotencyRecord{
		Action:      action,
		Key:         key,
		PayloadHash: payloadHash,
		Status:      status,
		Body:        append(json.RawMessage(nil), body...),
		CreatedAt:   now.Unix(),
		ExpiresAt:   now.Add(ttl).Unix(),
	}
	manager.idempotency[action+"\x00"+key] = rec
	manager.pruneIdempotencyLocked(now)
	manager.persistIdempotencyLocked()
}

// --- Write request helpers ---

type agentWriteMeta struct {
	ExpectedRevision *int   `json:"expectedRevision,omitempty"`
	IdempotencyKey   string `json:"idempotencyKey,omitempty"`
	DryRun           bool   `json:"dryRun,omitempty"`
}

type nullableBool struct {
	Set   bool
	Value *bool
}

func (nb *nullableBool) UnmarshalJSON(data []byte) error {
	nb.Set = true
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		nb.Value = nil
		return nil
	}
	var v bool
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return err
	}
	nb.Value = &v
	return nil
}

func (manager *Managed) effectiveAutoUpgradeLocked(memberOverride *bool) bool {
	if memberOverride != nil {
		return *memberOverride
	}
	if policy, err := (&Server{dir: manager.dir}).readPolicy(); err == nil {
		return policy.AutoUpgrade
	}
	return true
}

func readAgentBody(rw http.ResponseWriter, req *http.Request, allowEmpty bool) ([]byte, error) {
	if req.ContentLength == 0 && allowEmpty {
		return nil, nil
	}
	if req.ContentLength > agentMaxBodyBytes {
		return nil, errors.New("request body exceeds 128 KiB limit")
	}
	ct := strings.ToLower(strings.TrimSpace(req.Header.Get("Content-Type")))
	if ct != "" && !strings.HasPrefix(ct, "application/json") {
		return nil, errors.New("Content-Type must be application/json")
	}
	data, err := io.ReadAll(http.MaxBytesReader(rw, req.Body, agentMaxBodyBytes))
	if err != nil {
		return nil, errors.New("unable to read request body")
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		if allowEmpty {
			return nil, nil
		}
		return nil, errors.New("request body is required")
	}
	if ct == "" {
		return nil, errors.New("Content-Type: application/json header is required for non-empty JSON body")
	}
	return trimmed, nil
}

func resolveWriteMeta(req *http.Request, meta *agentWriteMeta) (expectedRev *int, idempKey string, dryRun bool, err error) {
	dryRun = meta.DryRun
	if qDry, qErr := parseBoolParam(req.URL.Query(), "dryRun"); qErr != nil {
		return nil, "", false, qErr
	} else if qDry != nil && *qDry {
		dryRun = true
	}

	expectedRev = meta.ExpectedRevision
	if hdr := strings.TrimSpace(req.Header.Get("X-Expected-Revision")); hdr != "" {
		n, convErr := strconv.Atoi(hdr)
		if convErr != nil || n < 0 {
			return nil, "", false, errors.New("invalid X-Expected-Revision header")
		}
		if expectedRev != nil && *expectedRev != n {
			return nil, "", false, errors.New("conflicting expectedRevision between header and body")
		}
		expectedRev = &n
	} else if ifMatch := strings.Trim(strings.TrimSpace(req.Header.Get("If-Match")), `"`); ifMatch != "" {
		n, convErr := strconv.Atoi(ifMatch)
		if convErr == nil && n >= 0 {
			if expectedRev != nil && *expectedRev != n {
				return nil, "", false, errors.New("conflicting expectedRevision between If-Match and body")
			}
			expectedRev = &n
		}
	}

	hdrKey := strings.TrimSpace(req.Header.Get("Idempotency-Key"))
	bodyKey := strings.TrimSpace(meta.IdempotencyKey)
	if hdrKey != "" && bodyKey != "" && hdrKey != bodyKey {
		return nil, "", false, errors.New("conflicting idempotencyKey between Idempotency-Key header and body")
	}
	idempKey = hdrKey
	if idempKey == "" {
		idempKey = bodyKey
	}
	if idempKey != "" && !validIdempotencyKey(idempKey) {
		return nil, "", false, errors.New("idempotencyKey must be 1..128 printable non-whitespace characters")
	}
	return expectedRev, idempKey, dryRun, nil
}

func hashAgentPayload(v any) string {
	raw, _ := json.Marshal(v)
	return digest(string(raw))
}

func findCustomerIndex(book directory, rawID string) int {
	token := strings.TrimSpace(rawID)
	if token == "" {
		return -1
	}
	lower := strings.ToLower(token)
	for i, c := range book.Customers {
		if strings.EqualFold(c.Email, lower) || agentCustomerStableID(c.Email) == lower {
			return i
		}
	}
	if n, err := strconv.Atoi(token); err == nil && n >= 1 && n <= len(book.Customers) {
		return n - 1
	}
	return -1
}

func findFamilyName(book directory, rawName string) (string, bool) {
	target := strings.TrimSpace(rawName)
	if target == "" {
		return "", false
	}
	if slices.Contains(book.Families, target) {
		return target, true
	}
	for _, f := range book.Families {
		if strings.EqualFold(f, target) {
			return f, true
		}
	}
	return "", false
}

func findOrderPosition(book directory, rawOrderID string) (custIdx int, termIdx int, ok bool) {
	token := strings.TrimSpace(rawOrderID)
	if token == "" {
		return -1, -1, false
	}
	// 1. Canonical ord_<12hex>_<YYYY-MM-DD>
	for ci, c := range book.Customers {
		for ti, t := range c.Terms {
			if agentOrderID(c.Email, t.Start) == token {
				return ci, ti, true
			}
		}
	}
	// 2. Convenience formats: <custId>:<YYYY-MM-DD>, <email>:<YYYY-MM-DD>, ord_<custIdx>_<YYYY-MM-DD>
	if left, start, hasColon := strings.Cut(token, ":"); hasColon {
		ci := findCustomerIndex(book, left)
		if ci >= 0 {
			for ti, t := range book.Customers[ci].Terms {
				if t.Start == start {
					return ci, ti, true
				}
			}
		}
	}
	if rest, hasPrefix := strings.CutPrefix(token, "ord_"); hasPrefix {
		if left, start, hasUnder := strings.Cut(rest, "_"); hasUnder {
			ci := findCustomerIndex(book, left)
			if ci >= 0 {
				for ti, t := range book.Customers[ci].Terms {
					if t.Start == start {
						return ci, ti, true
					}
				}
			}
		}
	}
	return -1, -1, false
}

func resolveFenInput(fen *int64, yuan *float64, field string) (int64, bool, error) {
	if fen != nil && yuan != nil {
		fromYuan := int64(math.Round(*yuan * 100))
		if fromYuan != *fen {
			return 0, false, fmt.Errorf("conflicting %s and yuan values", field)
		}
		return *fen, true, nil
	}
	if fen != nil {
		if *fen < 0 || *fen > 100000000 {
			return 0, false, fmt.Errorf("%s must be between 0 and 100000000", field)
		}
		return *fen, true, nil
	}
	if yuan != nil {
		if math.IsNaN(*yuan) || math.IsInf(*yuan, 0) || *yuan < 0 || *yuan > 1000000 {
			return 0, false, fmt.Errorf("%s yuan must be between 0 and 1000000", field)
		}
		return int64(math.Round(*yuan * 100)), true, nil
	}
	return 0, false, nil
}

func validateTermFields(term *Term) error {
	term.Start = strings.TrimSpace(term.Start)
	term.End = strings.TrimSpace(term.End)
	start, errS := parseDateUTC(term.Start)
	end, errE := parseDateUTC(term.End)
	if errS != nil || errE != nil || !end.After(start) {
		return errors.New("start and end must be valid YYYY-MM-DD dates with end > start")
	}
	if err := validateTermStartAt(term.StartAt); err != nil {
		return err
	}
	if term.Fen < 0 || term.Fen > 100000000 {
		return errors.New("fen must be between 0 and 100000000")
	}
	if term.CostFen < 0 || term.CostFen > 100000000 {
		return errors.New("costFen must be between 0 and 100000000")
	}
	term.Product = strings.TrimSpace(term.Product)
	if term.Product != "" && !validName(term.Product) {
		return errors.New("invalid product name")
	}
	term.Currency = strings.ToUpper(strings.TrimSpace(term.Currency))
	if term.Currency != "" && !validCurrencyCode(term.Currency) {
		return errors.New("currency must be a 3-letter ISO code such as CNY or USD")
	}
	if term.Currency == "CNY" {
		term.Currency = ""
	}
	term.PaidAt = strings.TrimSpace(term.PaidAt)
	if term.PaidAt != "" {
		if _, err := parseDateUTC(term.PaidAt); err != nil {
			return errors.New("paidAt must be a valid YYYY-MM-DD date")
		}
	}
	term.Status = strings.ToLower(strings.TrimSpace(term.Status))
	if !validOrderStatus(term.Status) {
		return errors.New("status must be one of paid, pending, unpaid, refunded")
	}
	if term.Status == "paid" {
		term.Status = ""
	}
	term.Note = strings.TrimSpace(term.Note)
	if len(term.Note) > 400 {
		return errors.New("order note exceeds 400 bytes")
	}
	return nil
}

func insertTermNonOverlapping(existing []Term, incoming Term) ([]Term, error) {
	if len(existing) >= 120 {
		return nil, errors.New("customer cannot have more than 120 orders")
	}
	terms := slices.Clone(existing)
	pos := 0
	for pos < len(terms) && terms[pos].Start < incoming.Start {
		pos++
	}
	if pos > 0 && terms[pos-1].End > incoming.Start {
		return nil, fmt.Errorf("order period %s..%s overlaps previous order %s..%s", incoming.Start, incoming.End, terms[pos-1].Start, terms[pos-1].End)
	}
	if pos < len(terms) && incoming.End > terms[pos].Start {
		return nil, fmt.Errorf("order period %s..%s overlaps existing order %s..%s", incoming.Start, incoming.End, terms[pos].Start, terms[pos].End)
	}
	return slices.Insert(terms, pos, incoming), nil
}

func (manager *Managed) commitBookLocked(book directory) error {
	service, err := manager.build(book)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(book)
	if err != nil {
		return errUnavailable
	}
	if steady.WriteFile(filepath.Join(manager.dir, "customers.json"), raw, 0600) != nil {
		return errUnavailable
	}
	manager.book = book
	manager.service = service
	return nil
}

// --- Main router for /v1/agent/* ---

func (manager *Managed) serveAgent(rw http.ResponseWriter, req *http.Request) {
	if !manager.requireAdmin(rw, req) {
		return
	}
	sub := strings.TrimPrefix(req.URL.EscapedPath(), "/v1/agent")
	sub = strings.TrimSuffix(sub, "/")
	if sub == "" {
		sub = "/"
	}
	rawSegs := strings.Split(strings.TrimPrefix(sub, "/"), "/")
	segs := make([]string, 0, len(rawSegs))
	for _, s := range rawSegs {
		if s == "" {
			continue
		}
		dec, err := url.PathUnescape(s)
		if err != nil {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "invalid URL path encoding", nil)
			return
		}
		segs = append(segs, dec)
	}

	switch {
	// Read-only endpoints
	case req.Method == http.MethodGet && len(segs) == 1 && segs[0] == "overview":
		manager.handleAgentOverview(rw, req)
	case req.Method == http.MethodGet && len(segs) == 1 && segs[0] == "customers":
		manager.handleAgentCustomersList(rw, req)
	case req.Method == http.MethodGet && len(segs) == 2 && segs[0] == "customers":
		manager.handleAgentCustomerGet(rw, req, segs[1])
	case req.Method == http.MethodGet && len(segs) == 1 && segs[0] == "families":
		manager.handleAgentFamiliesList(rw, req)
	case req.Method == http.MethodGet && len(segs) == 2 && segs[0] == "families":
		manager.handleAgentFamilyGet(rw, req, segs[1])
	case req.Method == http.MethodGet && len(segs) == 1 && segs[0] == "finance":
		manager.handleAgentFinance(rw, req)
	case req.Method == http.MethodGet && len(segs) == 1 && segs[0] == "alerts":
		manager.handleAgentAlerts(rw, req)
	case req.Method == http.MethodGet && len(segs) == 1 && segs[0] == "schema":
		manager.handleAgentSchema(rw, req)

	// Controlled write & action endpoints
	case req.Method == http.MethodPost && len(segs) == 1 && segs[0] == "families":
		manager.handleAgentUpsertFamily(rw, req)
	case req.Method == http.MethodDelete && len(segs) == 2 && segs[0] == "families":
		manager.handleAgentDeleteFamily(rw, req, segs[1])
	case req.Method == http.MethodPost && len(segs) == 1 && segs[0] == "customers":
		manager.handleAgentCreateCustomer(rw, req)
	case req.Method == http.MethodPatch && len(segs) == 2 && segs[0] == "customers":
		manager.handleAgentPatchCustomer(rw, req, segs[1])
	case req.Method == http.MethodPost && len(segs) == 3 && segs[0] == "customers" && segs[2] == "limit":
		manager.handleAgentSetCustomerLimit(rw, req, segs[1])
	case req.Method == http.MethodPost && len(segs) == 3 && segs[0] == "customers" && segs[2] == "orders":
		manager.handleAgentAddOrder(rw, req, segs[1])
	case req.Method == http.MethodPatch && len(segs) == 2 && segs[0] == "orders":
		manager.handleAgentPatchOrder(rw, req, segs[1])
	case req.Method == http.MethodPost && len(segs) == 1 && segs[0] == "invites":
		manager.handleAgentInvites(rw, req)
	case req.Method == http.MethodPost && len(segs) == 1 && segs[0] == "refresh":
		manager.handleAgentRefresh(rw, req)
	default:
		writeAgentError(rw, http.StatusNotFound, manager.currentRevision(), "not_found", fmt.Sprintf("unknown agent endpoint: %s /v1/agent/%s", req.Method, strings.Join(segs, "/")), nil)
	}
}

func (manager *Managed) currentRevision() int {
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	return manager.book.Revision
}

// --- Read handlers ---

func (manager *Managed) handleAgentOverview(rw http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	expiringDays, err := parseExpiringDays(q)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	maskPtr, err := parseBoolParam(q, "mask")
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	mask := maskPtr != nil && *maskPtr

	snap, err := manager.collectAgentSnapshot()
	if err != nil {
		writeAgentError(rw, http.StatusInternalServerError, manager.currentRevision(), "internal_error", "failed to load family overview", nil)
		return
	}

	families := make([]agentFamilyCard, 0, len(snap.reportOrder))
	var totalSeats, usedSeats, emptySeats, behindUsageFamilies, unauthOwners int
	var weeklyUSD float64
	var weeklyTokens int64
	for _, fam := range snap.reportOrder {
		card := snap.buildFamilyCard(fam, mask)
		families = append(families, card)
		totalSeats += card.SeatCapacity
		usedSeats += card.UsedSeats
		emptySeats += card.EmptySeats
		famBehind := false
		for _, p := range card.Pools {
			weeklyUSD += p.TotalUSD
			weeklyTokens += p.TotalTokens
			if p.QuotaBehindUsage {
				famBehind = true
			}
		}
		if famBehind {
			behindUsageFamilies++
		}
		if card.RefreshStatus != nil && (card.RefreshStatus.Mode == "unauthenticated" || card.RefreshStatus.NeedsLogin) {
			unauthOwners++
		}
	}

	var paidCustomers, unassignedCustomers, expiringCount, expiredCount, overLimitCount, autoUpgradeDisabledCount int
	memberAutoOverrides := []map[string]any{}
	for idx, c := range snap.book.Customers {
		cv := snap.buildCustomerView(idx, expiringDays, mask, false)
		if c.Family == "" {
			unassignedCustomers++
		}
		if cv.TotalPaidFen > 0 {
			paidCustomers++
		}
		if cv.ServiceStatus == "expiring" {
			expiringCount++
		}
		if cv.ServiceStatus == "expired" {
			expiredCount++
		}
		if cv.OverQuotaLimit {
			overLimitCount++
		}
		if !cv.EffectiveAutoUpgrade {
			autoUpgradeDisabledCount++
		}
		if c.AutoUpgrade != nil {
			memberAutoOverrides = append(memberAutoOverrides, map[string]any{
				"id":                   cv.ID,
				"stableId":             cv.StableID,
				"displayName":          cv.DisplayName,
				"family":               cv.Family,
				"autoUpgrade":          *c.AutoUpgrade,
				"effectiveAutoUpgrade": cv.EffectiveAutoUpgrade,
			})
		}
	}

	financeFull := snap.buildFinance("", "", "", "", expiringDays, mask)
	updates := map[string]any{
		"intervalSeconds":                defaultSyncSeconds,
		"autoUpgrade":                    true,
		"memberAutoUpgradeDisabledCount": autoUpgradeDisabledCount,
		"memberOverrides":                memberAutoOverrides,
		"agy":                            map[string]any{"latest": "", "selected": "", "releases": []string{}},
		"magpie":                         map[string]any{"latest": "", "selected": "", "releases": []string{}},
	}
	if snap.hasPolicy {
		ps := snap.policy.status()
		updates["intervalSeconds"] = ps.IntervalSeconds
		updates["autoUpgrade"] = ps.AutoUpgrade
		for _, client := range []string{"agy", "magpie"} {
			rels := ps.Releases[client]
			if rels == nil {
				rels = []string{}
			}
			updates[client] = map[string]any{
				"latest":   ps.Latest[client],
				"selected": snap.policy.selected(client),
				"releases": rels,
			}
		}
	}

	alerts := snap.buildAlerts(expiringDays, mask)
	autoRefresh := manager.autoRefreshInfo()

	writeAgentOK(rw, snap.book.Revision, snap.now, map[string]any{
		"summary": map[string]any{
			"familyCount":              len(families),
			"totalSeats":               totalSeats,
			"usedSeats":                usedSeats,
			"paidCustomers":            paidCustomers,
			"totalCustomers":           len(snap.book.Customers),
			"unassignedCustomers":      unassignedCustomers,
			"emptySeats":               emptySeats,
			"weeklyTotalUSD":           roundFloat4(weeklyUSD),
			"weeklyTotalTokens":        weeklyTokens,
			"expiringDays":             expiringDays,
			"expiringSoonCount":        expiringCount,
			"expiredCount":             expiredCount,
			"overLimitCount":           overLimitCount,
			"autoUpgradeDisabledCount": autoUpgradeDisabledCount,
			"behindUsageFamilies":      behindUsageFamilies,
			"unauthenticatedOwners":    unauthOwners,
		},
		"autoRefresh": autoRefresh,
		"families":    families,
		"finance": map[string]any{
			"byCurrency": financeFull["byCurrency"],
			"intents":    financeFull["intents"],
		},
		"updates": updates,
		"alerts":  alerts,
	})
}

func (manager *Managed) handleAgentCustomersList(rw http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	expiringDays, err := parseExpiringDays(q)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	exemptPtr, err := parseBoolParam(q, "exempt")
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	overLimitPtr, err := parseBoolParam(q, "overLimit")
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	autoUpgradePtr, err := parseBoolParam(q, "autoUpgrade")
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	maskPtr, err := parseBoolParam(q, "mask")
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	mask := maskPtr != nil && *maskPtr

	limit := 0
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		n, convErr := strconv.Atoi(raw)
		if convErr != nil || n < 0 || n > 1000 {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "limit must be an integer between 0 and 1000", nil)
			return
		}
		limit = n
	}
	offset := 0
	if raw := strings.TrimSpace(q.Get("offset")); raw != "" {
		n, convErr := strconv.Atoi(raw)
		if convErr != nil || n < 0 {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "offset must be a non-negative integer", nil)
			return
		}
		offset = n
	}

	sortBy := strings.ToLower(strings.TrimSpace(q.Get("sort")))
	orderDir := strings.ToLower(strings.TrimSpace(q.Get("order")))
	if strings.HasPrefix(sortBy, "-") {
		sortBy = strings.TrimPrefix(sortBy, "-")
		if orderDir == "" {
			orderDir = "desc"
		}
	}
	switch sortBy {
	case "", "expiry", "spend", "name", "updated":
	default:
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "sort must be one of expiry, spend, name, updated", nil)
		return
	}
	if orderDir != "" && orderDir != "asc" && orderDir != "desc" {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "order must be asc or desc", nil)
		return
	}

	statusFilter := strings.ToLower(strings.TrimSpace(q.Get("status")))
	if statusFilter != "" {
		switch statusFilter {
		case "active", "expiring", "expired", "unassigned", "upcoming":
		default:
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "status must be one of active, expiring, expired, unassigned, upcoming", nil)
			return
		}
	}

	searchQ := strings.ToLower(strings.TrimSpace(q.Get("q")))
	familyFilter := strings.TrimSpace(q.Get("family"))
	productFilter := strings.ToLower(strings.TrimSpace(q.Get("product")))

	snap, err := manager.collectAgentSnapshot()
	if err != nil {
		writeAgentError(rw, http.StatusInternalServerError, manager.currentRevision(), "internal_error", "failed to collect customers", nil)
		return
	}

	items := make([]agentCustomerView, 0, len(snap.book.Customers))
	for idx, c := range snap.book.Customers {
		cv := snap.buildCustomerView(idx, expiringDays, mask, false)
		if familyFilter != "" {
			if strings.EqualFold(familyFilter, "unassigned") || strings.EqualFold(familyFilter, "none") {
				if c.Family != "" {
					continue
				}
			} else if !strings.EqualFold(c.Family, familyFilter) {
				continue
			}
		}
		if productFilter != "" {
			matchedProd := false
			for _, t := range c.Terms {
				if strings.Contains(strings.ToLower(t.Product), productFilter) {
					matchedProd = true
					break
				}
			}
			if !matchedProd {
				continue
			}
		}
		if exemptPtr != nil && c.ViewOnly != *exemptPtr {
			continue
		}
		if overLimitPtr != nil && cv.OverQuotaLimit != *overLimitPtr {
			continue
		}
		if autoUpgradePtr != nil && cv.EffectiveAutoUpgrade != *autoUpgradePtr {
			continue
		}
		if statusFilter != "" {
			switch statusFilter {
			case "unassigned":
				if c.Family != "" {
					continue
				}
			case "active":
				if cv.ServiceStatus != "active" && cv.ServiceStatus != "expiring" {
					continue
				}
			default:
				if cv.ServiceStatus != statusFilter {
					continue
				}
			}
		}
		if searchQ != "" {
			haystack := strings.ToLower(strings.Join([]string{
				c.Salutation, c.Email, c.Contact, c.Note, c.Alias, c.Family, c.Source, c.Intent, cv.Product,
			}, "\x00"))
			if !strings.Contains(haystack, searchQ) {
				continue
			}
		}
		items = append(items, cv)
	}

	if sortBy != "" {
		desc := orderDir == "desc"
		if orderDir == "" && (sortBy == "spend" || sortBy == "updated") {
			desc = true
		}
		slices.SortStableFunc(items, func(a, b agentCustomerView) int {
			var d int
			switch sortBy {
			case "expiry":
				d = cmp.Compare(a.TermEnd, b.TermEnd)
			case "spend":
				d = cmp.Compare(a.Usage.TotalUSD, b.Usage.TotalUSD)
			case "name":
				d = cmp.Compare(strings.ToLower(a.DisplayName), strings.ToLower(b.DisplayName))
			case "updated":
				d = cmp.Compare(a.lastActivityMS, b.lastActivityMS)
			}
			if desc {
				d = -d
			}
			if d != 0 {
				return d
			}
			return cmp.Compare(a.ID, b.ID)
		})
	}

	total := len(items)
	if offset >= total {
		items = []agentCustomerView{}
	} else {
		items = items[offset:]
		if limit > 0 && len(items) > limit {
			items = items[:limit]
		}
	}

	writeAgentOK(rw, snap.book.Revision, snap.now, map[string]any{
		"total":  total,
		"limit":  limit,
		"offset": offset,
		"masked": mask,
		"items":  items,
	})
}

func (manager *Managed) handleAgentCustomerGet(rw http.ResponseWriter, req *http.Request, idParam string) {
	q := req.URL.Query()
	expiringDays, err := parseExpiringDays(q)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	maskPtr, err := parseBoolParam(q, "mask")
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	mask := maskPtr != nil && *maskPtr

	snap, err := manager.collectAgentSnapshot()
	if err != nil {
		writeAgentError(rw, http.StatusInternalServerError, manager.currentRevision(), "internal_error", "failed to load customer", nil)
		return
	}
	idx := findCustomerIndex(snap.book, idParam)
	if idx < 0 {
		writeAgentError(rw, http.StatusNotFound, snap.book.Revision, "not_found", fmt.Sprintf("customer %q not found", idParam), nil)
		return
	}
	cv := snap.buildCustomerView(idx, expiringDays, mask, true)
	var famCard *agentFamilyCard
	if cv.Family != "" {
		card := snap.buildFamilyCard(cv.Family, mask)
		famCard = &card
	}
	writeAgentOK(rw, snap.book.Revision, snap.now, map[string]any{
		"masked":   mask,
		"customer": cv,
		"family":   famCard,
	})
}

func (manager *Managed) handleAgentFamiliesList(rw http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	expiringDays, err := parseExpiringDays(q)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	maskPtr, err := parseBoolParam(q, "mask")
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	mask := maskPtr != nil && *maskPtr

	snap, err := manager.collectAgentSnapshot()
	if err != nil {
		writeAgentError(rw, http.StatusInternalServerError, manager.currentRevision(), "internal_error", "failed to collect families", nil)
		return
	}
	items := make([]agentFamilyDetail, 0, len(snap.reportOrder))
	for _, fam := range snap.reportOrder {
		items = append(items, snap.buildFamilyDetail(fam, expiringDays, mask))
	}
	writeAgentOK(rw, snap.book.Revision, snap.now, map[string]any{
		"total":  len(items),
		"masked": mask,
		"items":  items,
	})
}

func (manager *Managed) handleAgentFamilyGet(rw http.ResponseWriter, req *http.Request, nameParam string) {
	q := req.URL.Query()
	expiringDays, err := parseExpiringDays(q)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	maskPtr, err := parseBoolParam(q, "mask")
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	mask := maskPtr != nil && *maskPtr

	snap, err := manager.collectAgentSnapshot()
	if err != nil {
		writeAgentError(rw, http.StatusInternalServerError, manager.currentRevision(), "internal_error", "failed to load family", nil)
		return
	}
	famName, found := findFamilyName(snap.book, nameParam)
	if !found {
		writeAgentError(rw, http.StatusNotFound, snap.book.Revision, "not_found", fmt.Sprintf("family %q not found", nameParam), nil)
		return
	}
	detail := snap.buildFamilyDetail(famName, expiringDays, mask)
	writeAgentOK(rw, snap.book.Revision, snap.now, map[string]any{
		"masked": mask,
		"family": detail,
	})
}

func (manager *Managed) handleAgentFinance(rw http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	expiringDays, err := parseExpiringDays(q)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	maskPtr, err := parseBoolParam(q, "mask")
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	mask := maskPtr != nil && *maskPtr

	month := strings.TrimSpace(q.Get("month"))
	if month != "" {
		if _, err := time.Parse("2006-01", month); err != nil {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "month must use YYYY-MM format", nil)
			return
		}
	}
	currency := strings.ToUpper(strings.TrimSpace(q.Get("currency")))
	if currency != "" && !validCurrencyCode(currency) {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "currency must be a 3-letter ISO code", nil)
		return
	}

	snap, err := manager.collectAgentSnapshot()
	if err != nil {
		writeAgentError(rw, http.StatusInternalServerError, manager.currentRevision(), "internal_error", "failed to aggregate finance", nil)
		return
	}
	data := snap.buildFinance(month, strings.TrimSpace(q.Get("family")), strings.TrimSpace(q.Get("product")), currency, expiringDays, mask)
	writeAgentOK(rw, snap.book.Revision, snap.now, data)
}

func (manager *Managed) handleAgentAlerts(rw http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	expiringDays, err := parseExpiringDays(q)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	maskPtr, err := parseBoolParam(q, "mask")
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	mask := maskPtr != nil && *maskPtr

	snap, err := manager.collectAgentSnapshot()
	if err != nil {
		writeAgentError(rw, http.StatusInternalServerError, manager.currentRevision(), "internal_error", "failed to evaluate alerts", nil)
		return
	}
	alerts := snap.buildAlerts(expiringDays, mask)
	counts := map[string]int{"high": 0, "medium": 0, "info": 0}
	for _, a := range alerts {
		counts[a.Severity]++
	}
	writeAgentOK(rw, snap.book.Revision, snap.now, map[string]any{
		"expiringDays": expiringDays,
		"total":        len(alerts),
		"counts":       counts,
		"items":        alerts,
	})
}

func (manager *Managed) handleAgentSchema(rw http.ResponseWriter, req *http.Request) {
	manager.mu.RLock()
	rev := manager.book.Revision
	now := manager.now()
	manager.mu.RUnlock()

	writeAgentOK(rw, rev, now, agentSchemaDocument())
}

// --- Write handlers ---

func (manager *Managed) handleAgentUpsertFamily(rw http.ResponseWriter, req *http.Request) {
	raw, err := readAgentBody(rw, req, false)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	var input struct {
		agentWriteMeta
		Name       string             `json:"name"`
		Owner      *string            `json:"owner,omitempty"`
		OwnerEmail *string            `json:"ownerEmail,omitempty"`
		Capacities map[string]float64 `json:"capacities,omitempty"`
	}
	if decode(raw, &input) != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "invalid JSON payload or unknown field", nil)
		return
	}
	expectedRev, idempKey, dryRun, err := resolveWriteMeta(req, &input.agentWriteMeta)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	if input.Owner != nil && input.OwnerEmail != nil && strings.TrimSpace(*input.Owner) != strings.TrimSpace(*input.OwnerEmail) {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "conflicting owner and ownerEmail fields", nil)
		return
	}
	ownerPtr := input.Owner
	if ownerPtr == nil {
		ownerPtr = input.OwnerEmail
	}
	name := strings.TrimSpace(input.Name)
	if !validName(name) || strings.ContainsRune(name, '@') {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "invalid family name", nil)
		return
	}
	var normOwner string
	if ownerPtr != nil {
		normOwner = strings.ToLower(strings.TrimSpace(*ownerPtr))
		if normOwner != "" && (!validName(normOwner) || identityTag("validate", normOwner) == "") {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "invalid owner email", nil)
			return
		}
	}
	normCaps := map[string]float64{}
	for rawPool, val := range input.Capacities {
		pool := NormalizePoolName(rawPool)
		if !validPool(pool) || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 || val > 10000 {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", fmt.Sprintf("invalid capacity for pool %q", rawPool), nil)
			return
		}
		normCaps[pool] = math.Round(val*1000) / 1000
	}

	actionKey := "POST /v1/agent/families"
	payloadHash := hashAgentPayload(map[string]any{"name": name, "owner": ownerPtr, "capacities": normCaps, "expectedRevision": expectedRev})

	manager.mu.Lock()
	defer manager.mu.Unlock()
	now := manager.now()

	if !dryRun && idempKey != "" {
		if rec, hit, conflict := manager.lookupIdempotencyLocked(actionKey, idempKey, payloadHash, now); hit {
			if conflict {
				writeAgentError(rw, http.StatusConflict, manager.book.Revision, "idempotency_conflict", "idempotencyKey was already used with a different payload", nil)
				return
			}
			setAgentSecurityHeaders(rw)
			rw.Header().Set("X-Idempotency-Replayed", "true")
			rw.WriteHeader(rec.Status)
			_, _ = rw.Write(rec.Body)
			return
		}
	}
	if expectedRev != nil && *expectedRev != manager.book.Revision {
		writeAgentError(rw, http.StatusConflict, manager.book.Revision, "revision_conflict", "revision mismatch", map[string]any{
			"expectedRevision": *expectedRev,
			"currentRevision":  manager.book.Revision,
		})
		return
	}

	book := cloneDirectory(manager.book)
	exists := slices.Contains(book.Families, name)
	if !exists && len(book.Families) >= 64 {
		writeAgentError(rw, http.StatusBadRequest, manager.book.Revision, "validation_error", "maximum of 64 families reached", nil)
		return
	}

	beforeOwner := book.Owners[name]
	beforeCaps := maps.Clone(book.Capacities[name])
	if beforeCaps == nil {
		beforeCaps = map[string]float64{}
	}
	changes := map[string]any{}
	wouldChange := false

	if !exists {
		book.Families = append(book.Families, name)
		if book.Name == "" {
			book.Name = name
		}
		changes["created"] = true
		wouldChange = true
	}
	if ownerPtr != nil && normOwner != beforeOwner {
		if book.Owners == nil {
			book.Owners = map[string]string{}
		}
		if normOwner == "" {
			delete(book.Owners, name)
		} else {
			book.Owners[name] = normOwner
		}
		if len(book.Owners) == 0 {
			book.Owners = nil
		}
		changes["owner"] = map[string]string{"before": beforeOwner, "after": normOwner}
		wouldChange = true
	}
	if len(normCaps) > 0 {
		capChanges := map[string]any{}
		for pool, val := range normCaps {
			prev := beforeCaps[pool]
			if math.Abs(prev-val) > 1e-9 {
				book.Capacities = updatedCapacities(book.Capacities, name, pool, val)
				capChanges[pool] = map[string]float64{"before": prev, "after": val}
				wouldChange = true
			}
		}
		if len(capChanges) > 0 {
			changes["capacities"] = capChanges
		}
	}

	afterCaps := maps.Clone(book.Capacities[name])
	if afterCaps == nil {
		afterCaps = map[string]float64{}
	}
	nextRev := book.Revision
	if wouldChange {
		nextRev++
	}
	familySummary := map[string]any{
		"name":       name,
		"isDefault":  book.Name == name,
		"owner":      book.Owners[name],
		"capacities": afterCaps,
		"planLabel":  planLabelForCapacities(afterCaps),
	}

	if dryRun {
		writeAgentOK(rw, manager.book.Revision, now, map[string]any{
			"dryRun":       true,
			"wouldChange":  wouldChange,
			"nextRevision": nextRev,
			"diff":         changes,
			"preview":      familySummary,
		})
		return
	}

	if wouldChange {
		book.Revision = nextRev
		if err := manager.commitBookLocked(book); err != nil {
			writeAgentError(rw, http.StatusInternalServerError, manager.book.Revision, "internal_error", "failed to save family", nil)
			return
		}
		if ownerPtr != nil && normOwner != beforeOwner && manager.service != nil {
			for _, cust := range book.Customers {
				if cust.Family != name {
					continue
				}
				effBefore := effectiveUsageSinceFor(cust.Email, beforeOwner, cust.UsageSince, cust.Terms)
				effAfter := customerEffectiveUsageSince(book, cust)
				if effAfter > 0 && effAfter > effBefore {
					if _, err := manager.service.scrubMemberUsageSince(cust.Family, cust.Email, effAfter); err != nil {
						manager.logQuotaStateError(manager.logfLocked(), fmt.Sprintf("agent put family scrubMemberUsageSince for family %s failed", cust.Family), err)
					}
				}
			}
		}
	}

	body := writeAgentOK(rw, manager.book.Revision, now, map[string]any{
		"created": !exists,
		"changed": wouldChange,
		"diff":    changes,
		"family":  familySummary,
	})
	manager.recordIdempotencyLocked(actionKey, idempKey, payloadHash, http.StatusOK, body, now)
}

func (manager *Managed) handleAgentDeleteFamily(rw http.ResponseWriter, req *http.Request, nameParam string) {
	raw, err := readAgentBody(rw, req, true)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	var meta agentWriteMeta
	if len(raw) > 0 && decode(raw, &meta) != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "invalid JSON payload or unknown field", nil)
		return
	}
	expectedRev, idempKey, dryRun, err := resolveWriteMeta(req, &meta)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}

	actionKey := "DELETE /v1/agent/families/" + nameParam
	payloadHash := hashAgentPayload(map[string]any{"name": nameParam, "expectedRevision": expectedRev})

	manager.mu.Lock()
	defer manager.mu.Unlock()
	now := manager.now()

	if !dryRun && idempKey != "" {
		if rec, hit, conflict := manager.lookupIdempotencyLocked(actionKey, idempKey, payloadHash, now); hit {
			if conflict {
				writeAgentError(rw, http.StatusConflict, manager.book.Revision, "idempotency_conflict", "idempotencyKey was already used with a different payload", nil)
				return
			}
			setAgentSecurityHeaders(rw)
			rw.Header().Set("X-Idempotency-Replayed", "true")
			rw.WriteHeader(rec.Status)
			_, _ = rw.Write(rec.Body)
			return
		}
	}
	if expectedRev != nil && *expectedRev != manager.book.Revision {
		writeAgentError(rw, http.StatusConflict, manager.book.Revision, "revision_conflict", "revision mismatch", map[string]any{
			"expectedRevision": *expectedRev,
			"currentRevision":  manager.book.Revision,
		})
		return
	}

	famName, found := findFamilyName(manager.book, nameParam)
	if !found {
		writeAgentError(rw, http.StatusNotFound, manager.book.Revision, "not_found", fmt.Sprintf("family %q not found", nameParam), nil)
		return
	}
	memberCount := 0
	for _, c := range manager.book.Customers {
		if c.Family == famName {
			memberCount++
		}
	}
	if memberCount > 0 {
		writeAgentError(rw, http.StatusBadRequest, manager.book.Revision, "validation_error", fmt.Sprintf("family %q is not empty (%d members assigned)", famName, memberCount), map[string]any{
			"memberCount": memberCount,
		})
		return
	}

	book := cloneDirectory(manager.book)
	pos := slices.Index(book.Families, famName)
	book.Families = slices.Delete(book.Families, pos, pos+1)
	if book.Name == famName {
		if len(book.Families) > 0 {
			book.Name = book.Families[0]
		} else {
			book.Name = ""
		}
	}
	delete(book.Owners, famName)
	if len(book.Owners) == 0 {
		book.Owners = nil
	}
	delete(book.Capacities, famName)
	if len(book.Capacities) == 0 {
		book.Capacities = nil
	}
	nextRev := book.Revision + 1

	diff := map[string]any{
		"deleted":          famName,
		"newDefaultFamily": book.Name,
	}
	if dryRun {
		writeAgentOK(rw, manager.book.Revision, now, map[string]any{
			"dryRun":       true,
			"wouldChange":  true,
			"nextRevision": nextRev,
			"diff":         diff,
		})
		return
	}

	book.Revision = nextRev
	if err := manager.commitBookLocked(book); err != nil {
		writeAgentError(rw, http.StatusInternalServerError, manager.book.Revision, "internal_error", "failed to delete family", nil)
		return
	}
	logf := manager.logfLocked()
	if store, snapErr := readQuotaSnapshots(manager.dir); snapErr != nil {
		manager.logQuotaStateError(logf, fmt.Sprintf("agent delete family readQuotaSnapshots for family %s failed", famName), snapErr)
	} else if len(store[famName]) > 0 {
		delete(store, famName)
		if err := writeQuotaSnapshots(manager.dir, store); err != nil {
			manager.logQuotaStateError(logf, fmt.Sprintf("agent delete family writeQuotaSnapshots for family %s failed", famName), err)
		}
	}
	if err := removeOfficialQuotaFiles(manager.dir, famName); err != nil {
		manager.logQuotaStateError(logf, fmt.Sprintf("agent delete family removeOfficialQuotaFiles for family %s failed", famName), err)
	}
	manager.quotaStateMu.Lock()
	if rState, rErr := readQuotaRefreshState(manager.dir); rErr != nil {
		manager.logQuotaStateError(logf, fmt.Sprintf("agent delete family readQuotaRefreshState for family %s failed", famName), rErr)
	} else if len(rState.Families) > 0 {
		if _, ok := rState.Families[famName]; ok {
			delete(rState.Families, famName)
			if err := writeQuotaRefreshState(manager.dir, rState); err != nil {
				manager.logQuotaStateError(logf, fmt.Sprintf("agent delete family writeQuotaRefreshState for family %s failed", famName), err)
			}
		}
	}
	manager.quotaStateMu.Unlock()

	body := writeAgentOK(rw, manager.book.Revision, now, map[string]any{
		"deleted": famName,
		"diff":    diff,
	})
	manager.recordIdempotencyLocked(actionKey, idempKey, payloadHash, http.StatusOK, body, now)
}

type agentOrderInput struct {
	Start    string   `json:"start"`
	StartAt  *int64   `json:"startAt,omitempty"`
	End      string   `json:"end"`
	Fen      *int64   `json:"fen,omitempty"`
	Yuan     *float64 `json:"yuan,omitempty"`
	CostFen  *int64   `json:"costFen,omitempty"`
	CostYuan *float64 `json:"costYuan,omitempty"`
	Currency string   `json:"currency,omitempty"`
	PaidAt   string   `json:"paidAt,omitempty"`
	Status   string   `json:"status,omitempty"`
	Product  string   `json:"product,omitempty"`
	Note     string   `json:"note,omitempty"`
}

func (in agentOrderInput) toTerm() (Term, error) {
	fen, _, err := resolveFenInput(in.Fen, in.Yuan, "fen")
	if err != nil {
		return Term{}, err
	}
	costFen, _, err := resolveFenInput(in.CostFen, in.CostYuan, "costFen")
	if err != nil {
		return Term{}, err
	}
	var startAt int64
	if in.StartAt != nil {
		startAt = *in.StartAt
	}
	term := Term{
		Start:    in.Start,
		StartAt:  startAt,
		End:      in.End,
		Fen:      fen,
		Product:  in.Product,
		CostFen:  costFen,
		Currency: in.Currency,
		PaidAt:   in.PaidAt,
		Status:   in.Status,
		Note:     in.Note,
	}
	if err := validateTermFields(&term); err != nil {
		return Term{}, err
	}
	return term, nil
}

func (manager *Managed) handleAgentCreateCustomer(rw http.ResponseWriter, req *http.Request) {
	raw, err := readAgentBody(rw, req, false)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	var input struct {
		agentWriteMeta
		Email         string           `json:"email"`
		Salutation    string           `json:"salutation,omitempty"`
		Contact       string           `json:"contact,omitempty"`
		Source        string           `json:"source,omitempty"`
		Intent        string           `json:"intent,omitempty"`
		Note          string           `json:"note,omitempty"`
		Family        *string          `json:"family,omitempty"`
		Alias         *string          `json:"alias,omitempty"`
		DisplayName   *string          `json:"displayName,omitempty"`
		Exempt        *bool            `json:"exempt,omitempty"`
		ViewOnly      *bool            `json:"viewOnly,omitempty"`
		AutoUpgrade   *bool            `json:"autoUpgrade,omitempty"`
		QuotaLimitX   *float64         `json:"quotaLimitX,omitempty"`
		QuotaLimitPct *float64         `json:"quotaLimitPct,omitempty"`
		UsageSince    *int64           `json:"usageSince,omitempty"`
		Order         *agentOrderInput `json:"order,omitempty"`
		Term          *agentOrderInput `json:"term,omitempty"`
	}
	if decode(raw, &input) != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "invalid JSON payload or unknown field", nil)
		return
	}
	expectedRev, idempKey, dryRun, err := resolveWriteMeta(req, &input.agentWriteMeta)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}

	email := strings.ToLower(strings.TrimSpace(input.Email))
	if !validName(email) || identityTag("validate", email) == "" {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "valid customer email is required", nil)
		return
	}
	salutation := strings.TrimSpace(input.Salutation)
	contact := strings.TrimSpace(input.Contact)
	if len(salutation) > 120 || len(contact) > 480 || len(input.Note) > 1200 {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "salutation, contact, or note exceeds length limit", nil)
		return
	}
	source := strings.TrimSpace(input.Source)
	if source == "" {
		source = "未指定"
	}
	intent := strings.TrimSpace(input.Intent)
	if intent == "" {
		intent = "待跟进"
	}
	if !validName(source) || !validName(intent) {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "invalid source or intent", nil)
		return
	}

	aliasPtr := input.Alias
	if input.DisplayName != nil {
		if aliasPtr != nil && strings.TrimSpace(*aliasPtr) != strings.TrimSpace(*input.DisplayName) {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "conflicting alias and displayName fields", nil)
			return
		}
		aliasPtr = input.DisplayName
	}
	var alias string
	if aliasPtr != nil {
		alias = strings.TrimSpace(*aliasPtr)
		if alias != "" && (!validName(alias) || strings.ContainsRune(alias, '@')) {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "invalid displayName/alias", nil)
			return
		}
	}

	var exempt bool
	if input.Exempt != nil && input.ViewOnly != nil && *input.Exempt != *input.ViewOnly {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "conflicting exempt and viewOnly fields", nil)
		return
	}
	if input.Exempt != nil {
		exempt = *input.Exempt
	} else if input.ViewOnly != nil {
		exempt = *input.ViewOnly
	}

	var limitX, limitPct float64
	if input.QuotaLimitX != nil {
		if math.IsNaN(*input.QuotaLimitX) || math.IsInf(*input.QuotaLimitX, 0) || *input.QuotaLimitX < 0 || *input.QuotaLimitX > 10000 {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "quotaLimitX must be between 0 and 10000", nil)
			return
		}
		limitX = math.Round(*input.QuotaLimitX*1000) / 1000
	}
	if input.QuotaLimitPct != nil {
		if math.IsNaN(*input.QuotaLimitPct) || math.IsInf(*input.QuotaLimitPct, 0) || *input.QuotaLimitPct < 0 || *input.QuotaLimitPct > 100 {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "quotaLimitPct must be between 0 and 100", nil)
			return
		}
		limitPct = math.Round(*input.QuotaLimitPct*100) / 100
	}

	var usageSince int64
	if input.UsageSince != nil {
		if *input.UsageSince < 0 {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "usageSince must be >= 0 (Unix ms)", nil)
			return
		}
		usageSince = *input.UsageSince
	}

	orderIn := input.Order
	if input.Term != nil {
		if orderIn != nil {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "provide either order or term, not both", nil)
			return
		}
		orderIn = input.Term
	}
	if orderIn == nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "initial order (start, end, fen/yuan, product) is required", nil)
		return
	}
	firstTerm, err := orderIn.toTerm()
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}

	familyName := ""
	if input.Family != nil {
		familyName = strings.TrimSpace(*input.Family)
	}

	actionKey := "POST /v1/agent/customers"
	payloadHash := hashAgentPayload(map[string]any{
		"email": email, "salutation": salutation, "contact": contact, "source": source,
		"intent": intent, "note": input.Note, "family": familyName, "alias": alias,
		"exempt": exempt, "autoUpgrade": input.AutoUpgrade, "quotaLimitX": limitX, "quotaLimitPct": limitPct, "usageSince": usageSince, "order": firstTerm,
		"expectedRevision": expectedRev,
	})

	manager.mu.Lock()
	defer manager.mu.Unlock()
	now := manager.now()

	if !dryRun && idempKey != "" {
		if rec, hit, conflict := manager.lookupIdempotencyLocked(actionKey, idempKey, payloadHash, now); hit {
			if conflict {
				writeAgentError(rw, http.StatusConflict, manager.book.Revision, "idempotency_conflict", "idempotencyKey was already used with a different payload", nil)
				return
			}
			setAgentSecurityHeaders(rw)
			rw.Header().Set("X-Idempotency-Replayed", "true")
			rw.WriteHeader(rec.Status)
			_, _ = rw.Write(rec.Body)
			return
		}
	}
	if expectedRev != nil && *expectedRev != manager.book.Revision {
		writeAgentError(rw, http.StatusConflict, manager.book.Revision, "revision_conflict", "revision mismatch", map[string]any{
			"expectedRevision": *expectedRev,
			"currentRevision":  manager.book.Revision,
		})
		return
	}
	if len(manager.book.Customers) >= 1024 {
		writeAgentError(rw, http.StatusBadRequest, manager.book.Revision, "validation_error", "maximum of 1024 customers reached", nil)
		return
	}
	for _, existing := range manager.book.Customers {
		if strings.EqualFold(existing.Email, email) {
			writeAgentError(rw, http.StatusBadRequest, manager.book.Revision, "validation_error", fmt.Sprintf("customer with email %q already exists", email), nil)
			return
		}
	}
	if familyName != "" {
		resolved, ok := findFamilyName(manager.book, familyName)
		if !ok {
			writeAgentError(rw, http.StatusBadRequest, manager.book.Revision, "validation_error", fmt.Sprintf("family %q does not exist", familyName), nil)
			return
		}
		familyName = resolved
	}

	book := cloneDirectory(manager.book)
	newCust := Customer{
		Email:         email,
		Salutation:    salutation,
		Contact:       contact,
		Source:        source,
		Intent:        intent,
		Note:          input.Note,
		Terms:         []Term{firstTerm},
		Family:        familyName,
		Alias:         alias,
		ViewOnly:      exempt,
		AutoUpgrade:   cloneBoolPtr(input.AutoUpgrade),
		QuotaLimitX:   limitX,
		QuotaLimitPct: limitPct,
		UsageSince:    usageSince,
	}
	book.Customers = append(book.Customers, newCust)
	newID := strconv.Itoa(len(book.Customers))
	nextRev := book.Revision + 1

	effSince := customerEffectiveUsageSince(book, newCust)
	effAuto := manager.effectiveAutoUpgradeLocked(newCust.AutoUpgrade)
	preview := map[string]any{
		"id":                   newID,
		"stableId":             agentCustomerStableID(email),
		"email":                email,
		"salutation":           salutation,
		"family":               familyName,
		"alias":                alias,
		"exempt":               exempt,
		"effectiveAutoUpgrade": effAuto,
		"quotaLimitX":          limitX,
		"quotaLimitPct":        limitPct,
		"usageSince":           usageSince,
		"effectiveUsageSince":  effSince,
		"orderId":              agentOrderID(email, firstTerm.Start),
		"order":                firstTerm,
	}
	if newCust.AutoUpgrade != nil {
		preview["autoUpgrade"] = *newCust.AutoUpgrade
	}
	diff := map[string]any{
		"created": true,
		"id":      newID,
		"family":  familyName,
	}

	if dryRun {
		writeAgentOK(rw, manager.book.Revision, now, map[string]any{
			"dryRun":       true,
			"wouldChange":  true,
			"nextRevision": nextRev,
			"diff":         diff,
			"preview":      preview,
		})
		return
	}

	book.Revision = nextRev
	if err := manager.commitBookLocked(book); err != nil {
		writeAgentError(rw, http.StatusInternalServerError, manager.book.Revision, "internal_error", "failed to save customer", nil)
		return
	}
	if effSince > 0 && newCust.Family != "" && manager.service != nil {
		if _, err := manager.service.scrubMemberUsageSince(newCust.Family, newCust.Email, effSince); err != nil {
			manager.logQuotaStateError(manager.logfLocked(), fmt.Sprintf("agent create customer scrubMemberUsageSince for family %s failed", newCust.Family), err)
		}
	}

	body := writeAgentOK(rw, manager.book.Revision, now, map[string]any{
		"created":  true,
		"diff":     diff,
		"customer": preview,
	})
	manager.recordIdempotencyLocked(actionKey, idempKey, payloadHash, http.StatusOK, body, now)
}

func (manager *Managed) handleAgentPatchCustomer(rw http.ResponseWriter, req *http.Request, idParam string) {
	raw, err := readAgentBody(rw, req, false)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	var input struct {
		agentWriteMeta
		Salutation    *string      `json:"salutation,omitempty"`
		Contact       *string      `json:"contact,omitempty"`
		Source        *string      `json:"source,omitempty"`
		Intent        *string      `json:"intent,omitempty"`
		Note          *string      `json:"note,omitempty"`
		Family        *string      `json:"family,omitempty"`
		Alias         *string      `json:"alias,omitempty"`
		DisplayName   *string      `json:"displayName,omitempty"`
		Exempt        *bool        `json:"exempt,omitempty"`
		ViewOnly      *bool        `json:"viewOnly,omitempty"`
		AutoUpgrade   nullableBool `json:"autoUpgrade"`
		QuotaLimitX   *float64     `json:"quotaLimitX,omitempty"`
		QuotaLimitPct *float64     `json:"quotaLimitPct,omitempty"`
		UsageSince    *int64       `json:"usageSince,omitempty"`
	}
	if decode(raw, &input) != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "invalid JSON payload or unknown field", nil)
		return
	}
	expectedRev, idempKey, dryRun, err := resolveWriteMeta(req, &input.agentWriteMeta)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}

	aliasPtr := input.Alias
	if input.DisplayName != nil {
		if aliasPtr != nil && strings.TrimSpace(*aliasPtr) != strings.TrimSpace(*input.DisplayName) {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "conflicting alias and displayName fields", nil)
			return
		}
		aliasPtr = input.DisplayName
	}
	exemptPtr := input.Exempt
	if input.ViewOnly != nil {
		if exemptPtr != nil && *exemptPtr != *input.ViewOnly {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "conflicting exempt and viewOnly fields", nil)
			return
		}
		exemptPtr = input.ViewOnly
	}

	if input.Salutation == nil && input.Contact == nil && input.Source == nil && input.Intent == nil &&
		input.Note == nil && input.Family == nil && aliasPtr == nil && exemptPtr == nil && !input.AutoUpgrade.Set &&
		input.QuotaLimitX == nil && input.QuotaLimitPct == nil && input.UsageSince == nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "at least one updatable field must be provided", nil)
		return
	}

	if input.Salutation != nil && len(strings.TrimSpace(*input.Salutation)) > 120 {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "salutation exceeds 120 bytes", nil)
		return
	}
	if input.Contact != nil && len(strings.TrimSpace(*input.Contact)) > 480 {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "contact exceeds 480 bytes", nil)
		return
	}
	if input.Source != nil && !validName(strings.TrimSpace(*input.Source)) {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "invalid source", nil)
		return
	}
	if input.Intent != nil && !validName(strings.TrimSpace(*input.Intent)) {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "invalid intent", nil)
		return
	}
	if input.Note != nil && len(*input.Note) > 1200 {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "note exceeds 1200 bytes", nil)
		return
	}
	if aliasPtr != nil {
		a := strings.TrimSpace(*aliasPtr)
		if a != "" && (!validName(a) || strings.ContainsRune(a, '@')) {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "invalid displayName/alias", nil)
			return
		}
	}
	if input.QuotaLimitX != nil && (math.IsNaN(*input.QuotaLimitX) || math.IsInf(*input.QuotaLimitX, 0) || *input.QuotaLimitX < 0 || *input.QuotaLimitX > 10000) {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "quotaLimitX must be between 0 and 10000", nil)
		return
	}
	if input.QuotaLimitPct != nil && (math.IsNaN(*input.QuotaLimitPct) || math.IsInf(*input.QuotaLimitPct, 0) || *input.QuotaLimitPct < 0 || *input.QuotaLimitPct > 100) {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "quotaLimitPct must be between 0 and 100", nil)
		return
	}
	if input.UsageSince != nil && *input.UsageSince < 0 {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "usageSince must be >= 0 (Unix ms)", nil)
		return
	}

	actionKey := "PATCH /v1/agent/customers/" + idParam
	payloadHash := hashAgentPayload(map[string]any{
		"id": idParam, "salutation": input.Salutation, "contact": input.Contact,
		"source": input.Source, "intent": input.Intent, "note": input.Note,
		"family": input.Family, "alias": aliasPtr, "exempt": exemptPtr,
		"autoUpgradeSet": input.AutoUpgrade.Set, "autoUpgrade": input.AutoUpgrade.Value,
		"quotaLimitX": input.QuotaLimitX, "quotaLimitPct": input.QuotaLimitPct,
		"usageSince":       input.UsageSince,
		"expectedRevision": expectedRev,
	})

	manager.mu.Lock()
	defer manager.mu.Unlock()
	now := manager.now()

	if !dryRun && idempKey != "" {
		if rec, hit, conflict := manager.lookupIdempotencyLocked(actionKey, idempKey, payloadHash, now); hit {
			if conflict {
				writeAgentError(rw, http.StatusConflict, manager.book.Revision, "idempotency_conflict", "idempotencyKey was already used with a different payload", nil)
				return
			}
			setAgentSecurityHeaders(rw)
			rw.Header().Set("X-Idempotency-Replayed", "true")
			rw.WriteHeader(rec.Status)
			_, _ = rw.Write(rec.Body)
			return
		}
	}
	if expectedRev != nil && *expectedRev != manager.book.Revision {
		writeAgentError(rw, http.StatusConflict, manager.book.Revision, "revision_conflict", "revision mismatch", map[string]any{
			"expectedRevision": *expectedRev,
			"currentRevision":  manager.book.Revision,
		})
		return
	}

	idx := findCustomerIndex(manager.book, idParam)
	if idx < 0 {
		writeAgentError(rw, http.StatusNotFound, manager.book.Revision, "not_found", fmt.Sprintf("customer %q not found", idParam), nil)
		return
	}

	book := cloneDirectory(manager.book)
	c := &book.Customers[idx]
	effBefore := customerEffectiveUsageSince(manager.book, *c)
	diff := map[string]any{}
	wouldChange := false

	if input.Salutation != nil {
		next := strings.TrimSpace(*input.Salutation)
		if next != c.Salutation {
			diff["salutation"] = map[string]string{"before": c.Salutation, "after": next}
			c.Salutation = next
			wouldChange = true
		}
	}
	if input.Contact != nil {
		next := strings.TrimSpace(*input.Contact)
		if next != c.Contact {
			diff["contact"] = map[string]string{"before": c.Contact, "after": next}
			c.Contact = next
			wouldChange = true
		}
	}
	if input.Source != nil {
		next := strings.TrimSpace(*input.Source)
		if next != c.Source {
			diff["source"] = map[string]string{"before": c.Source, "after": next}
			c.Source = next
			wouldChange = true
		}
	}
	if input.Intent != nil {
		next := strings.TrimSpace(*input.Intent)
		if next != c.Intent {
			diff["intent"] = map[string]string{"before": c.Intent, "after": next}
			c.Intent = next
			wouldChange = true
		}
	}
	if input.Note != nil {
		if *input.Note != c.Note {
			diff["note"] = map[string]string{"before": c.Note, "after": *input.Note}
			c.Note = *input.Note
			wouldChange = true
		}
	}
	var revokedOldPersonID string
	if input.Family != nil {
		next := strings.TrimSpace(*input.Family)
		if next != "" {
			resolved, ok := findFamilyName(book, next)
			if !ok {
				writeAgentError(rw, http.StatusBadRequest, manager.book.Revision, "validation_error", fmt.Sprintf("family %q does not exist", next), nil)
				return
			}
			next = resolved
		}
		if next != c.Family {
			if c.Family != "" {
				revokedOldPersonID = c.person().id(c.Family)
			}
			diff["family"] = map[string]string{"before": c.Family, "after": next}
			diff["membershipRotated"] = true
			c.Family = next
			c.Membership = randomKey()
			wouldChange = true
		}
	}
	if aliasPtr != nil {
		next := strings.TrimSpace(*aliasPtr)
		if next != c.Alias {
			diff["alias"] = map[string]string{"before": c.Alias, "after": next}
			c.Alias = next
			wouldChange = true
		}
	}
	if exemptPtr != nil && *exemptPtr != c.ViewOnly {
		diff["exempt"] = map[string]bool{"before": c.ViewOnly, "after": *exemptPtr}
		c.ViewOnly = *exemptPtr
		wouldChange = true
	}
	effAutoBefore := manager.effectiveAutoUpgradeLocked(c.AutoUpgrade)
	if input.AutoUpgrade.Set && !boolPtrEqual(c.AutoUpgrade, input.AutoUpgrade.Value) {
		diff["autoUpgrade"] = map[string]any{"before": cloneBoolPtr(c.AutoUpgrade), "after": cloneBoolPtr(input.AutoUpgrade.Value)}
		c.AutoUpgrade = cloneBoolPtr(input.AutoUpgrade.Value)
		wouldChange = true
	}
	effAutoAfter := manager.effectiveAutoUpgradeLocked(c.AutoUpgrade)
	if effAutoAfter != effAutoBefore {
		diff["effectiveAutoUpgrade"] = map[string]bool{"before": effAutoBefore, "after": effAutoAfter}
	}
	if input.QuotaLimitX != nil {
		next := math.Round(*input.QuotaLimitX*1000) / 1000
		if math.Abs(next-c.QuotaLimitX) > 1e-9 {
			diff["quotaLimitX"] = map[string]float64{"before": c.QuotaLimitX, "after": next}
			c.QuotaLimitX = next
			wouldChange = true
		}
	}
	if input.QuotaLimitPct != nil {
		next := math.Round(*input.QuotaLimitPct*100) / 100
		if math.Abs(next-c.QuotaLimitPct) > 1e-9 {
			diff["quotaLimitPct"] = map[string]float64{"before": c.QuotaLimitPct, "after": next}
			c.QuotaLimitPct = next
			wouldChange = true
		}
	}
	var scrubUsageSince int64
	if input.UsageSince != nil {
		next := *input.UsageSince
		if next != c.UsageSince {
			diff["usageSince"] = map[string]int64{"before": c.UsageSince, "after": next}
			c.UsageSince = next
			wouldChange = true
		}
		if next > 0 {
			scrubUsageSince = next
		}
	}
	effAfter := customerEffectiveUsageSince(book, *c)
	if effAfter != effBefore {
		diff["effectiveUsageSince"] = map[string]int64{"before": effBefore, "after": effAfter}
	}
	if effAfter > scrubUsageSince && (effAfter > effBefore || scrubUsageSince > 0) {
		scrubUsageSince = effAfter
	}

	nextRev := book.Revision
	if wouldChange {
		nextRev++
	}
	summary := map[string]any{
		"id":                   strconv.Itoa(idx + 1),
		"stableId":             agentCustomerStableID(c.Email),
		"email":                c.Email,
		"salutation":           c.Salutation,
		"contact":              c.Contact,
		"source":               c.Source,
		"intent":               c.Intent,
		"note":                 c.Note,
		"family":               c.Family,
		"alias":                c.Alias,
		"exempt":               c.ViewOnly,
		"effectiveAutoUpgrade": effAutoAfter,
		"quotaLimitX":          c.QuotaLimitX,
		"quotaLimitPct":        c.QuotaLimitPct,
		"usageSince":           c.UsageSince,
		"effectiveUsageSince":  effAfter,
	}
	if c.AutoUpgrade != nil {
		summary["autoUpgrade"] = *c.AutoUpgrade
	}

	if dryRun {
		writeAgentOK(rw, manager.book.Revision, now, map[string]any{
			"dryRun":       true,
			"wouldChange":  wouldChange,
			"nextRevision": nextRev,
			"diff":         diff,
			"preview":      summary,
		})
		return
	}

	scrubbed := false
	if wouldChange {
		book.Revision = nextRev
		if err := manager.commitBookLocked(book); err != nil {
			writeAgentError(rw, http.StatusInternalServerError, manager.book.Revision, "internal_error", "failed to update customer", nil)
			return
		}
		if revokedOldPersonID != "" {
			if svc := manager.service; svc != nil {
				_ = svc.revoke(revokedOldPersonID)
			} else {
				_ = (&Server{dir: manager.dir}).revoke(revokedOldPersonID)
			}
		}
	}
	if scrubUsageSince > 0 && c.Family != "" && manager.service != nil {
		if didScrub, err := manager.service.scrubMemberUsageSince(c.Family, c.Email, scrubUsageSince); err != nil {
			manager.logQuotaStateError(manager.logfLocked(), fmt.Sprintf("agent patch customer scrubMemberUsageSince for family %s failed", c.Family), err)
		} else if didScrub {
			scrubbed = true
		}
	}

	body := writeAgentOK(rw, manager.book.Revision, now, map[string]any{
		"changed":  wouldChange,
		"scrubbed": scrubbed,
		"diff":     diff,
		"customer": summary,
	})
	manager.recordIdempotencyLocked(actionKey, idempKey, payloadHash, http.StatusOK, body, now)
}

func (manager *Managed) handleAgentSetCustomerLimit(rw http.ResponseWriter, req *http.Request, idParam string) {
	raw, err := readAgentBody(rw, req, false)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	var input struct {
		agentWriteMeta
		QuotaLimitX          *float64 `json:"quotaLimitX,omitempty"`
		QuotaLimitPct        *float64 `json:"quotaLimitPct,omitempty"`
		CycleOnly            bool     `json:"cycleOnly,omitempty"`
		CycleQuotaLimitUntil *int64   `json:"cycleQuotaLimitUntil,omitempty"`
		Clear                bool     `json:"clear,omitempty"`
	}
	if decode(raw, &input) != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "invalid JSON payload or unknown field", nil)
		return
	}
	expectedRev, idempKey, dryRun, err := resolveWriteMeta(req, &input.agentWriteMeta)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	if !input.Clear && input.QuotaLimitX == nil && input.QuotaLimitPct == nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "provide quotaLimitX, quotaLimitPct, or clear: true", nil)
		return
	}
	if input.Clear && ((input.QuotaLimitX != nil && *input.QuotaLimitX > 0) || (input.QuotaLimitPct != nil && *input.QuotaLimitPct > 0)) {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "clear: true cannot be combined with a positive quota limit", nil)
		return
	}
	if input.QuotaLimitX != nil && (math.IsNaN(*input.QuotaLimitX) || math.IsInf(*input.QuotaLimitX, 0) || *input.QuotaLimitX < 0 || *input.QuotaLimitX > 10000) {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "quotaLimitX must be between 0 and 10000", nil)
		return
	}
	if input.QuotaLimitPct != nil && (math.IsNaN(*input.QuotaLimitPct) || math.IsInf(*input.QuotaLimitPct, 0) || *input.QuotaLimitPct < 0 || *input.QuotaLimitPct > 100) {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "quotaLimitPct must be between 0 and 100", nil)
		return
	}

	actionKey := "POST /v1/agent/customers/" + idParam + "/limit"
	payloadHash := hashAgentPayload(map[string]any{
		"id": idParam, "quotaLimitX": input.QuotaLimitX, "quotaLimitPct": input.QuotaLimitPct,
		"cycleOnly": input.CycleOnly, "cycleQuotaLimitUntil": input.CycleQuotaLimitUntil,
		"clear": input.Clear, "expectedRevision": expectedRev,
	})

	manager.mu.Lock()
	defer manager.mu.Unlock()
	now := manager.now()

	if !dryRun && idempKey != "" {
		if rec, hit, conflict := manager.lookupIdempotencyLocked(actionKey, idempKey, payloadHash, now); hit {
			if conflict {
				writeAgentError(rw, http.StatusConflict, manager.book.Revision, "idempotency_conflict", "idempotencyKey was already used with a different payload", nil)
				return
			}
			setAgentSecurityHeaders(rw)
			rw.Header().Set("X-Idempotency-Replayed", "true")
			rw.WriteHeader(rec.Status)
			_, _ = rw.Write(rec.Body)
			return
		}
	}
	if expectedRev != nil && *expectedRev != manager.book.Revision {
		writeAgentError(rw, http.StatusConflict, manager.book.Revision, "revision_conflict", "revision mismatch", map[string]any{
			"expectedRevision": *expectedRev,
			"currentRevision":  manager.book.Revision,
		})
		return
	}

	idx := findCustomerIndex(manager.book, idParam)
	if idx < 0 {
		writeAgentError(rw, http.StatusNotFound, manager.book.Revision, "not_found", fmt.Sprintf("customer %q not found", idParam), nil)
		return
	}

	book := cloneDirectory(manager.book)
	c := &book.Customers[idx]
	diff := map[string]any{}
	wouldChange := false
	if input.CycleOnly {
		nextX, nextPct := c.CycleQuotaLimitX, c.CycleQuotaLimitPct
		if input.Clear {
			nextX, nextPct = 0, 0
		} else {
			if input.QuotaLimitX != nil {
				nextX = math.Round(*input.QuotaLimitX*1000) / 1000
			}
			if input.QuotaLimitPct != nil {
				nextPct = math.Round(*input.QuotaLimitPct*100) / 100
			}
		}
		var nextUntil int64
		if nextX > 0 || nextPct > 0 {
			nextUntil = manager.resolveCycleQuotaLimitUntil(c.Family, input.CycleQuotaLimitUntil)
		}
		if math.Abs(nextX-c.CycleQuotaLimitX) > 1e-9 {
			diff["cycleQuotaLimitX"] = map[string]float64{"before": c.CycleQuotaLimitX, "after": nextX}
			c.CycleQuotaLimitX = nextX
			wouldChange = true
		}
		if math.Abs(nextPct-c.CycleQuotaLimitPct) > 1e-9 {
			diff["cycleQuotaLimitPct"] = map[string]float64{"before": c.CycleQuotaLimitPct, "after": nextPct}
			c.CycleQuotaLimitPct = nextPct
			wouldChange = true
		}
		if nextUntil != c.CycleQuotaLimitUntil {
			diff["cycleQuotaLimitUntil"] = map[string]int64{"before": c.CycleQuotaLimitUntil, "after": nextUntil}
			c.CycleQuotaLimitUntil = nextUntil
			wouldChange = true
		}
	} else {
		nextX, nextPct := c.QuotaLimitX, c.QuotaLimitPct
		if input.Clear {
			nextX, nextPct = 0, 0
		} else {
			if input.QuotaLimitX != nil {
				nextX = math.Round(*input.QuotaLimitX*1000) / 1000
			}
			if input.QuotaLimitPct != nil {
				nextPct = math.Round(*input.QuotaLimitPct*100) / 100
			}
		}
		if math.Abs(nextX-c.QuotaLimitX) > 1e-9 {
			diff["quotaLimitX"] = map[string]float64{"before": c.QuotaLimitX, "after": nextX}
			c.QuotaLimitX = nextX
			wouldChange = true
		}
		if math.Abs(nextPct-c.QuotaLimitPct) > 1e-9 {
			diff["quotaLimitPct"] = map[string]float64{"before": c.QuotaLimitPct, "after": nextPct}
			c.QuotaLimitPct = nextPct
			wouldChange = true
		}
	}

	nextRev := book.Revision
	if wouldChange {
		nextRev++
	}
	preview := map[string]any{
		"customerId":           strconv.Itoa(idx + 1),
		"stableId":             agentCustomerStableID(c.Email),
		"email":                c.Email,
		"salutation":           c.Salutation,
		"family":               c.Family,
		"quotaLimitX":          c.QuotaLimitX,
		"quotaLimitPct":        c.QuotaLimitPct,
		"cycleQuotaLimitX":     c.CycleQuotaLimitX,
		"cycleQuotaLimitPct":   c.CycleQuotaLimitPct,
		"cycleQuotaLimitUntil": c.CycleQuotaLimitUntil,
	}

	if dryRun {
		writeAgentOK(rw, manager.book.Revision, now, map[string]any{
			"dryRun":       true,
			"wouldChange":  wouldChange,
			"nextRevision": nextRev,
			"diff":         diff,
			"preview":      preview,
		})
		return
	}

	if wouldChange {
		book.Revision = nextRev
		if err := manager.commitBookLocked(book); err != nil {
			writeAgentError(rw, http.StatusInternalServerError, manager.book.Revision, "internal_error", "failed to save member limit", nil)
			return
		}
	}

	body := writeAgentOK(rw, manager.book.Revision, now, map[string]any{
		"changed": wouldChange,
		"diff":    diff,
		"limit":   preview,
	})
	manager.recordIdempotencyLocked(actionKey, idempKey, payloadHash, http.StatusOK, body, now)
}

func (manager *Managed) handleAgentAddOrder(rw http.ResponseWriter, req *http.Request, idParam string) {
	raw, err := readAgentBody(rw, req, false)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	var input struct {
		agentWriteMeta
		agentOrderInput
	}
	if decode(raw, &input) != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "invalid JSON payload or unknown field", nil)
		return
	}
	expectedRev, idempKey, dryRun, err := resolveWriteMeta(req, &input.agentWriteMeta)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	term, err := input.agentOrderInput.toTerm()
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}

	actionKey := "POST /v1/agent/customers/" + idParam + "/orders"
	payloadHash := hashAgentPayload(map[string]any{"id": idParam, "order": term, "expectedRevision": expectedRev})

	manager.mu.Lock()
	defer manager.mu.Unlock()
	now := manager.now()

	if !dryRun && idempKey != "" {
		if rec, hit, conflict := manager.lookupIdempotencyLocked(actionKey, idempKey, payloadHash, now); hit {
			if conflict {
				writeAgentError(rw, http.StatusConflict, manager.book.Revision, "idempotency_conflict", "idempotencyKey was already used with a different payload", nil)
				return
			}
			setAgentSecurityHeaders(rw)
			rw.Header().Set("X-Idempotency-Replayed", "true")
			rw.WriteHeader(rec.Status)
			_, _ = rw.Write(rec.Body)
			return
		}
	}
	if expectedRev != nil && *expectedRev != manager.book.Revision {
		writeAgentError(rw, http.StatusConflict, manager.book.Revision, "revision_conflict", "revision mismatch", map[string]any{
			"expectedRevision": *expectedRev,
			"currentRevision":  manager.book.Revision,
		})
		return
	}

	idx := findCustomerIndex(manager.book, idParam)
	if idx < 0 {
		writeAgentError(rw, http.StatusNotFound, manager.book.Revision, "not_found", fmt.Sprintf("customer %q not found", idParam), nil)
		return
	}

	book := cloneDirectory(manager.book)
	c := &book.Customers[idx]
	effBefore := customerEffectiveUsageSince(manager.book, *c)
	updatedTerms, err := insertTermNonOverlapping(c.Terms, term)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.book.Revision, "validation_error", err.Error(), nil)
		return
	}
	c.Terms = updatedTerms
	effAfter := customerEffectiveUsageSince(book, *c)
	nextRev := book.Revision + 1

	todayDate, _ := time.Parse("2006-01-02", now.Format("2006-01-02"))
	st, days := computeTermState(term, todayDate, agentDefaultExpiring)
	ordStatus := term.Status
	if ordStatus == "" {
		ordStatus = "paid"
	}
	orderView := agentOrderView{
		OrderID:       agentOrderID(c.Email, term.Start),
		CustomerID:    strconv.Itoa(idx + 1),
		Family:        c.Family,
		Start:         term.Start,
		StartAt:       term.StartAt,
		End:           term.End,
		Product:       term.Product,
		Fen:           term.Fen,
		Yuan:          fenToYuan(term.Fen),
		CostFen:       term.CostFen,
		CostYuan:      fenToYuan(term.CostFen),
		ProfitFen:     term.Fen - term.CostFen,
		ProfitYuan:    fenToYuan(term.Fen - term.CostFen),
		Currency:      termCurrency(term),
		PaidAt:        term.PaidAt,
		Status:        ordStatus,
		Note:          term.Note,
		ServiceStatus: st,
		DaysRemaining: days,
	}
	diff := map[string]any{
		"addedOrder": orderView,
		"orderCount": map[string]int{"before": len(manager.book.Customers[idx].Terms), "after": len(c.Terms)},
	}
	if effAfter != effBefore {
		diff["effectiveUsageSince"] = map[string]int64{"before": effBefore, "after": effAfter}
	}

	if dryRun {
		writeAgentOK(rw, manager.book.Revision, now, map[string]any{
			"dryRun":       true,
			"wouldChange":  true,
			"nextRevision": nextRev,
			"diff":         diff,
			"preview":      orderView,
		})
		return
	}

	book.Revision = nextRev
	if err := manager.commitBookLocked(book); err != nil {
		writeAgentError(rw, http.StatusInternalServerError, manager.book.Revision, "internal_error", "failed to save order", nil)
		return
	}
	scrubbed := false
	if effAfter > 0 && effAfter > effBefore && c.Family != "" && manager.service != nil {
		if didScrub, err := manager.service.scrubMemberUsageSince(c.Family, c.Email, effAfter); err != nil {
			manager.logQuotaStateError(manager.logfLocked(), fmt.Sprintf("agent add order scrubMemberUsageSince for family %s failed", c.Family), err)
		} else if didScrub {
			scrubbed = true
		}
	}

	body := writeAgentOK(rw, manager.book.Revision, now, map[string]any{
		"created":             true,
		"scrubbed":            scrubbed,
		"effectiveUsageSince": effAfter,
		"diff":                diff,
		"order":               orderView,
	})
	manager.recordIdempotencyLocked(actionKey, idempKey, payloadHash, http.StatusOK, body, now)
}

func (manager *Managed) handleAgentPatchOrder(rw http.ResponseWriter, req *http.Request, orderIDParam string) {
	raw, err := readAgentBody(rw, req, false)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	var input struct {
		agentWriteMeta
		Product  *string  `json:"product,omitempty"`
		Fen      *int64   `json:"fen,omitempty"`
		Yuan     *float64 `json:"yuan,omitempty"`
		CostFen  *int64   `json:"costFen,omitempty"`
		CostYuan *float64 `json:"costYuan,omitempty"`
		Currency *string  `json:"currency,omitempty"`
		PaidAt   *string  `json:"paidAt,omitempty"`
		Start    *string  `json:"start,omitempty"`
		StartAt  *int64   `json:"startAt,omitempty"`
		End      *string  `json:"end,omitempty"`
		Status   *string  `json:"status,omitempty"`
		Note     *string  `json:"note,omitempty"`
	}
	if decode(raw, &input) != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "invalid JSON payload or unknown field", nil)
		return
	}
	expectedRev, idempKey, dryRun, err := resolveWriteMeta(req, &input.agentWriteMeta)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	if input.Product == nil && input.Fen == nil && input.Yuan == nil && input.CostFen == nil && input.CostYuan == nil &&
		input.Currency == nil && input.PaidAt == nil && input.Start == nil && input.StartAt == nil && input.End == nil && input.Status == nil && input.Note == nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "at least one order field must be provided", nil)
		return
	}
	newFen, hasFen, err := resolveFenInput(input.Fen, input.Yuan, "fen")
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	newCostFen, hasCostFen, err := resolveFenInput(input.CostFen, input.CostYuan, "costFen")
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}

	actionKey := "PATCH /v1/agent/orders/" + orderIDParam
	payloadHash := hashAgentPayload(map[string]any{
		"orderId": orderIDParam, "product": input.Product, "hasFen": hasFen, "fen": newFen,
		"hasCostFen": hasCostFen, "costFen": newCostFen, "currency": input.Currency,
		"paidAt": input.PaidAt, "start": input.Start, "startAt": input.StartAt, "end": input.End,
		"status": input.Status, "note": input.Note, "expectedRevision": expectedRev,
	})

	manager.mu.Lock()
	defer manager.mu.Unlock()
	now := manager.now()

	if !dryRun && idempKey != "" {
		if rec, hit, conflict := manager.lookupIdempotencyLocked(actionKey, idempKey, payloadHash, now); hit {
			if conflict {
				writeAgentError(rw, http.StatusConflict, manager.book.Revision, "idempotency_conflict", "idempotencyKey was already used with a different payload", nil)
				return
			}
			setAgentSecurityHeaders(rw)
			rw.Header().Set("X-Idempotency-Replayed", "true")
			rw.WriteHeader(rec.Status)
			_, _ = rw.Write(rec.Body)
			return
		}
	}
	if expectedRev != nil && *expectedRev != manager.book.Revision {
		writeAgentError(rw, http.StatusConflict, manager.book.Revision, "revision_conflict", "revision mismatch", map[string]any{
			"expectedRevision": *expectedRev,
			"currentRevision":  manager.book.Revision,
		})
		return
	}

	ci, ti, ok := findOrderPosition(manager.book, orderIDParam)
	if !ok {
		writeAgentError(rw, http.StatusNotFound, manager.book.Revision, "not_found", fmt.Sprintf("order %q not found", orderIDParam), nil)
		return
	}

	book := cloneDirectory(manager.book)
	c := &book.Customers[ci]
	effBefore := customerEffectiveUsageSince(manager.book, *c)
	before := c.Terms[ti]
	after := before

	if input.Product != nil {
		after.Product = *input.Product
	}
	if hasFen {
		after.Fen = newFen
	}
	if hasCostFen {
		after.CostFen = newCostFen
	}
	if input.Currency != nil {
		after.Currency = *input.Currency
	}
	if input.PaidAt != nil {
		after.PaidAt = *input.PaidAt
	}
	if input.Start != nil {
		after.Start = *input.Start
	}
	if input.StartAt != nil {
		after.StartAt = *input.StartAt
	}
	if input.End != nil {
		after.End = *input.End
	}
	if input.Status != nil {
		after.Status = *input.Status
	}
	if input.Note != nil {
		after.Note = *input.Note
	}
	if err := validateTermFields(&after); err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.book.Revision, "validation_error", err.Error(), nil)
		return
	}

	remaining := slices.Delete(slices.Clone(c.Terms), ti, ti+1)
	rebuilt, err := insertTermNonOverlapping(remaining, after)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.book.Revision, "validation_error", err.Error(), nil)
		return
	}

	wouldChange := before != after
	diff := map[string]any{}
	if before.Product != after.Product {
		diff["product"] = map[string]string{"before": before.Product, "after": after.Product}
	}
	if before.Fen != after.Fen {
		diff["fen"] = map[string]int64{"before": before.Fen, "after": after.Fen}
	}
	if before.CostFen != after.CostFen {
		diff["costFen"] = map[string]int64{"before": before.CostFen, "after": after.CostFen}
	}
	if termCurrency(before) != termCurrency(after) {
		diff["currency"] = map[string]string{"before": termCurrency(before), "after": termCurrency(after)}
	}
	if before.PaidAt != after.PaidAt {
		diff["paidAt"] = map[string]string{"before": before.PaidAt, "after": after.PaidAt}
	}
	if before.Start != after.Start {
		diff["start"] = map[string]string{"before": before.Start, "after": after.Start}
	}
	if before.StartAt != after.StartAt {
		diff["startAt"] = map[string]int64{"before": before.StartAt, "after": after.StartAt}
	}
	if before.End != after.End {
		diff["end"] = map[string]string{"before": before.End, "after": after.End}
	}
	if before.Status != after.Status {
		diff["status"] = map[string]string{"before": before.Status, "after": after.Status}
	}
	if before.Note != after.Note {
		diff["note"] = map[string]string{"before": before.Note, "after": after.Note}
	}
	previewCust := *c
	previewCust.Terms = rebuilt
	effAfter := customerEffectiveUsageSince(book, previewCust)
	if effAfter != effBefore {
		diff["effectiveUsageSince"] = map[string]int64{"before": effBefore, "after": effAfter}
	}

	nextRev := book.Revision
	if wouldChange {
		nextRev++
	}
	todayDate, _ := time.Parse("2006-01-02", now.Format("2006-01-02"))
	st, days := computeTermState(after, todayDate, agentDefaultExpiring)
	ordStatus := after.Status
	if ordStatus == "" {
		ordStatus = "paid"
	}
	orderView := agentOrderView{
		OrderID:       agentOrderID(c.Email, after.Start),
		CustomerID:    strconv.Itoa(ci + 1),
		Family:        c.Family,
		Start:         after.Start,
		StartAt:       after.StartAt,
		End:           after.End,
		Product:       after.Product,
		Fen:           after.Fen,
		Yuan:          fenToYuan(after.Fen),
		CostFen:       after.CostFen,
		CostYuan:      fenToYuan(after.CostFen),
		ProfitFen:     after.Fen - after.CostFen,
		ProfitYuan:    fenToYuan(after.Fen - after.CostFen),
		Currency:      termCurrency(after),
		PaidAt:        after.PaidAt,
		Status:        ordStatus,
		Note:          after.Note,
		ServiceStatus: st,
		DaysRemaining: days,
	}

	if dryRun {
		writeAgentOK(rw, manager.book.Revision, now, map[string]any{
			"dryRun":       true,
			"wouldChange":  wouldChange,
			"nextRevision": nextRev,
			"diff":         diff,
			"preview":      orderView,
		})
		return
	}

	scrubbed := false
	if wouldChange {
		c.Terms = rebuilt
		book.Revision = nextRev
		if err := manager.commitBookLocked(book); err != nil {
			writeAgentError(rw, http.StatusInternalServerError, manager.book.Revision, "internal_error", "failed to update order", nil)
			return
		}
		if effAfter > 0 && effAfter > effBefore && c.Family != "" && manager.service != nil {
			if didScrub, err := manager.service.scrubMemberUsageSince(c.Family, c.Email, effAfter); err != nil {
				manager.logQuotaStateError(manager.logfLocked(), fmt.Sprintf("agent patch order scrubMemberUsageSince for family %s failed", c.Family), err)
			} else if didScrub {
				scrubbed = true
			}
		}
	}

	body := writeAgentOK(rw, manager.book.Revision, now, map[string]any{
		"changed":             wouldChange,
		"scrubbed":            scrubbed,
		"effectiveUsageSince": effAfter,
		"diff":                diff,
		"order":               orderView,
	})
	manager.recordIdempotencyLocked(actionKey, idempKey, payloadHash, http.StatusOK, body, now)
}

func (manager *Managed) handleAgentInvites(rw http.ResponseWriter, req *http.Request) {
	raw, err := readAgentBody(rw, req, false)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	var input struct {
		agentWriteMeta
		Action            string `json:"action,omitempty"`
		CustomerID        string `json:"customerId,omitempty"`
		Email             string `json:"email,omitempty"`
		Backfill7d        bool   `json:"backfill7d,omitempty"`
		History           bool   `json:"history,omitempty"`
		HistoryFrom       int64  `json:"historyFrom,omitempty"`
		TTL               string `json:"ttl,omitempty"`
		TTLMinutes        int    `json:"ttlMinutes,omitempty"`
		MaxUses           int    `json:"maxUses,omitempty"`
		Mode              string `json:"mode,omitempty"`
		ReplaceExisting   bool   `json:"replaceExisting,omitempty"`
		DeviceLabel       string `json:"deviceLabel,omitempty"`
		DeviceID          string `json:"deviceId,omitempty"`
		AllowNativeRemote bool   `json:"allowNativeRemote,omitempty"`
	}
	if decode(raw, &input) != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "invalid JSON payload or unknown field", nil)
		return
	}
	expectedRev, idempKey, dryRun, err := resolveWriteMeta(req, &input.agentWriteMeta)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}

	action := strings.ToLower(strings.TrimSpace(input.Action))
	if action == "" {
		action = "issue"
	}
	if action != "issue" && action != "revoke" {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "action must be issue or revoke", nil)
		return
	}
	target := strings.TrimSpace(input.CustomerID)
	if target == "" {
		target = strings.TrimSpace(input.Email)
	}
	if target == "" {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "customerId or email is required", nil)
		return
	}
	var ttl time.Duration
	var requestedMode string
	var deviceLabel string
	var maxUses int
	deviceID := strings.TrimSpace(input.DeviceID)
	if action == "issue" {
		var ttlErr error
		ttl, _, ttlErr = resolveInviteTTL(input.TTL, input.TTLMinutes)
		if ttlErr != nil {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", strings.TrimPrefix(ttlErr.Error(), errValidation.Error()+": "), nil)
			return
		}
		var maxUsesErr error
		maxUses, maxUsesErr = resolveInviteMaxUses(input.MaxUses)
		if maxUsesErr != nil {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", strings.TrimPrefix(maxUsesErr.Error(), errValidation.Error()+": "), nil)
			return
		}
		var modeErr error
		requestedMode, modeErr = resolveInviteMode(input.Mode, input.ReplaceExisting)
		if modeErr != nil {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", strings.TrimPrefix(modeErr.Error(), errValidation.Error()+": "), nil)
			return
		}
		var labelErr error
		deviceLabel, labelErr = normalizeDeviceLabel(input.DeviceLabel)
		if labelErr != nil {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", strings.TrimPrefix(labelErr.Error(), errValidation.Error()+": "), nil)
			return
		}
		if deviceID != "" {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "deviceId is only supported for action=revoke", nil)
			return
		}
		if input.HistoryFrom < 0 {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "historyFrom must be >= 0 (Unix ms)", nil)
			return
		}
	} else {
		if strings.TrimSpace(input.TTL) != "" || input.TTLMinutes != 0 {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "ttl and ttlMinutes are only supported for action=issue", nil)
			return
		}
		if input.MaxUses != 0 {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "maxUses is only supported for action=issue", nil)
			return
		}
		if strings.TrimSpace(input.Mode) != "" || input.ReplaceExisting || strings.TrimSpace(input.DeviceLabel) != "" {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "mode, replaceExisting, and deviceLabel are only supported for action=issue", nil)
			return
		}
		if input.HistoryFrom != 0 {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "historyFrom is only supported for action=issue", nil)
			return
		}
		if input.AllowNativeRemote {
			writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "allowNativeRemote is only supported for action=issue", nil)
			return
		}
	}
	backfill := input.Backfill7d || input.History

	actionKey := "POST /v1/agent/invites"
	payloadHash := hashAgentPayload(map[string]any{
		"action": action, "target": strings.ToLower(target), "backfill7d": backfill,
		"historyFrom": input.HistoryFrom, "allowNativeRemote": input.AllowNativeRemote,
		"ttlSeconds": int(ttl / time.Second), "maxUses": maxUses, "mode": requestedMode,
		"deviceLabel": deviceLabel, "deviceId": deviceID, "expectedRevision": expectedRev,
	})

	manager.mu.Lock()
	defer manager.mu.Unlock()
	now := manager.now()

	if !dryRun && idempKey != "" {
		if rec, hit, conflict := manager.lookupIdempotencyLocked(actionKey, idempKey, payloadHash, now); hit {
			if conflict {
				writeAgentError(rw, http.StatusConflict, manager.book.Revision, "idempotency_conflict", "idempotencyKey was already used with a different payload", nil)
				return
			}
			setAgentSecurityHeaders(rw)
			rw.Header().Set("X-Idempotency-Replayed", "true")
			rw.WriteHeader(rec.Status)
			_, _ = rw.Write(rec.Body)
			return
		}
	}
	if expectedRev != nil && *expectedRev != manager.book.Revision {
		writeAgentError(rw, http.StatusConflict, manager.book.Revision, "revision_conflict", "revision mismatch", map[string]any{
			"expectedRevision": *expectedRev,
			"currentRevision":  manager.book.Revision,
		})
		return
	}

	idx := findCustomerIndex(manager.book, target)
	if idx < 0 {
		writeAgentError(rw, http.StatusNotFound, manager.book.Revision, "not_found", fmt.Sprintf("customer %q not found", target), nil)
		return
	}
	customer := manager.book.Customers[idx]
	if customer.Family == "" || manager.service == nil {
		writeAgentError(rw, http.StatusBadRequest, manager.book.Revision, "validation_error", "customer must be assigned to a family before issuing or revoking an invite", nil)
		return
	}
	pid := customer.person().id(customer.Family)
	effectiveBackfill := backfill && !customer.ViewOnly

	if dryRun {
		if action == "revoke" {
			records, unlock, err := manager.service.lockAccess()
			if err != nil {
				writeAgentError(rw, http.StatusInternalServerError, manager.book.Revision, "internal_error", "failed to inspect access records", nil)
				return
			}
			rec, hasRec := records[pid]
			unlock()
			if !hasRec {
				writeAgentError(rw, http.StatusNotFound, manager.book.Revision, "not_found", "customer has no active invite or upload authorization to revoke", nil)
				return
			}
			slots := rec.slots()
			remaining := 0
			if deviceID != "" {
				found := false
				for _, s := range slots {
					if s.DeviceID == deviceID && !s.Revoked {
						found = true
					} else if !s.Revoked {
						remaining++
					}
				}
				if !found {
					writeAgentError(rw, http.StatusNotFound, manager.book.Revision, "not_found", fmt.Sprintf("device %q not found for customer", deviceID), nil)
					return
				}
			}
			diff := map[string]any{
				"action":               action,
				"customerId":           strconv.Itoa(idx + 1),
				"family":               customer.Family,
				"backfill7d":           effectiveBackfill,
				"revokedAll":           deviceID == "",
				"remainingDeviceCount": remaining,
			}
			if deviceID != "" {
				diff["deviceId"] = deviceID
			}
			writeAgentOK(rw, manager.book.Revision, now, map[string]any{
				"dryRun":       true,
				"wouldChange":  true,
				"nextRevision": manager.book.Revision,
				"diff":         diff,
			})
			return
		}
		previewRes, err := manager.service.previewIssueDeviceWithOptions(pid, customer.Email, ttl, requestedMode, deviceLabel, input.HistoryFrom, input.AllowNativeRemote, maxUses)
		if err != nil {
			if errors.Is(err, errValidation) {
				writeAgentError(rw, http.StatusBadRequest, manager.book.Revision, "validation_error", strings.TrimPrefix(err.Error(), errValidation.Error()+": "), nil)
				return
			}
			if errors.Is(err, ErrDenied) {
				writeAgentError(rw, http.StatusBadRequest, manager.book.Revision, "validation_error", "cannot issue invite (duplicate active login in another slot or invalid member)", nil)
				return
			}
			writeAgentError(rw, http.StatusInternalServerError, manager.book.Revision, "internal_error", "failed to preview invite", nil)
			return
		}
		ttlSeconds := int(ttl / time.Second)
		ttlMinutes := int(ttl / time.Minute)
		diff := map[string]any{
			"action":             action,
			"customerId":         strconv.Itoa(idx + 1),
			"family":             customer.Family,
			"backfill7d":         effectiveBackfill,
			"allowNativeRemote":  previewRes.AllowNativeRemote,
			"mode":               previewRes.Mode,
			"deviceLabel":        previewRes.Label,
			"activeDeviceCount":  previewRes.ActiveCount,
			"pendingDeviceCount": previewRes.PendingCount,
			"maxUses":            previewRes.MaxUses,
			"uses":               0,
			"remainingUses":      previewRes.MaxUses,
			"expiresAt":          previewRes.ExpiresAt.UnixMilli(),
			"expiresAtISO":       previewRes.ExpiresAt.UTC().Format(time.RFC3339),
			"ttlSeconds":         ttlSeconds,
			"ttlMinutes":         ttlMinutes,
		}
		preview := map[string]any{
			"action":             "issue",
			"customerId":         strconv.Itoa(idx + 1),
			"stableId":           agentCustomerStableID(customer.Email),
			"family":             customer.Family,
			"backfill7d":         effectiveBackfill,
			"allowNativeRemote":  previewRes.AllowNativeRemote,
			"mode":               previewRes.Mode,
			"deviceLabel":        previewRes.Label,
			"activeDeviceCount":  previewRes.ActiveCount,
			"pendingDeviceCount": previewRes.PendingCount,
			"maxUses":            previewRes.MaxUses,
			"uses":               0,
			"remainingUses":      previewRes.MaxUses,
			"expiresAt":          previewRes.ExpiresAt.UnixMilli(),
			"expiresAtISO":       previewRes.ExpiresAt.UTC().Format(time.RFC3339),
			"ttlSeconds":         ttlSeconds,
			"ttlMinutes":         ttlMinutes,
		}
		if previewRes.HistoryFrom > 0 {
			diff["historyFrom"] = previewRes.HistoryFrom
			preview["historyFrom"] = previewRes.HistoryFrom
		}
		writeAgentOK(rw, manager.book.Revision, now, map[string]any{
			"dryRun":       true,
			"wouldChange":  true,
			"nextRevision": manager.book.Revision,
			"diff":         diff,
			"preview":      preview,
		})
		return
	}

	if action == "revoke" {
		remaining, err := manager.service.revokeDevice(pid, deviceID)
		if err != nil {
			if errors.Is(err, ErrDenied) {
				msg := "customer has no active invite or upload authorization to revoke"
				if deviceID != "" {
					msg = fmt.Sprintf("device %q not found for customer", deviceID)
				}
				writeAgentError(rw, http.StatusNotFound, manager.book.Revision, "not_found", msg, nil)
				return
			}
			writeAgentError(rw, http.StatusInternalServerError, manager.book.Revision, "internal_error", "failed to revoke authorization", nil)
			return
		}
		respData := map[string]any{
			"action":               "revoke",
			"revoked":              true,
			"revokedAll":           deviceID == "",
			"remainingDeviceCount": remaining,
			"customerId":           strconv.Itoa(idx + 1),
			"stableId":             agentCustomerStableID(customer.Email),
			"family":               customer.Family,
		}
		if deviceID != "" {
			respData["deviceId"] = deviceID
		}
		body := writeAgentOK(rw, manager.book.Revision, now, respData)
		manager.recordIdempotencyLocked(actionKey, idempKey, payloadHash, http.StatusOK, body, now)
		return
	}

	issued, err := manager.service.issueDeviceWithOptions(pid, customer.Email, false, effectiveBackfill, input.HistoryFrom, ttl, requestedMode, deviceLabel, input.AllowNativeRemote, maxUses)
	if err != nil {
		if errors.Is(err, errValidation) {
			writeAgentError(rw, http.StatusBadRequest, manager.book.Revision, "validation_error", strings.TrimPrefix(err.Error(), errValidation.Error()+": "), nil)
			return
		}
		if errors.Is(err, ErrDenied) {
			writeAgentError(rw, http.StatusBadRequest, manager.book.Revision, "validation_error", "cannot issue invite (duplicate active login in another slot or invalid member)", nil)
			return
		}
		writeAgentError(rw, http.StatusInternalServerError, manager.book.Revision, "internal_error", "failed to issue invite", nil)
		return
	}
	effSince := customerEffectiveUsageSince(manager.book, customer)
	bodyData := map[string]any{
		"action":             "issue",
		"customerId":         strconv.Itoa(idx + 1),
		"stableId":           agentCustomerStableID(customer.Email),
		"family":             customer.Family,
		"backfill7d":         effectiveBackfill,
		"allowNativeRemote":  issued.AllowNativeRemote,
		"mode":               issued.Mode,
		"deviceId":           issued.DeviceID,
		"deviceLabel":        issued.Label,
		"activeDeviceCount":  issued.ActiveCount,
		"pendingDeviceCount": issued.PendingCount,
		"maxUses":            issued.MaxUses,
		"uses":               0,
		"remainingUses":      issued.MaxUses,
		"inviteCode":         issued.Code,
		"expiresAt":          issued.ExpiresAt.UnixMilli(),
		"expiresAtISO":       issued.ExpiresAt.UTC().Format(time.RFC3339),
		"ttlSeconds":         int(ttl / time.Second),
		"ttlMinutes":         int(ttl / time.Minute),
	}
	if issued.HistoryFrom > 0 {
		bodyData["historyFrom"] = issued.HistoryFrom
	}
	if effSince > 0 {
		bodyData["effectiveUsageSince"] = effSince
	}
	body := writeAgentOK(rw, manager.book.Revision, now, bodyData)
	inviteIdempTTL := ttl
	if inviteIdempTTL > agentIdempotencyTTL {
		inviteIdempTTL = agentIdempotencyTTL
	}
	manager.recordIdempotencyWithTTLLocked(actionKey, idempKey, payloadHash, http.StatusOK, body, now, inviteIdempTTL)
}

func (manager *Managed) handleAgentRefresh(rw http.ResponseWriter, req *http.Request) {
	raw, err := readAgentBody(rw, req, true)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}
	var input struct {
		agentWriteMeta
		Family string `json:"family,omitempty"`
	}
	if len(raw) > 0 && decode(raw, &input) != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", "invalid JSON payload or unknown field", nil)
		return
	}
	expectedRev, idempKey, dryRun, err := resolveWriteMeta(req, &input.agentWriteMeta)
	if err != nil {
		writeAgentError(rw, http.StatusBadRequest, manager.currentRevision(), "validation_error", err.Error(), nil)
		return
	}

	actionKey := "POST /v1/agent/refresh"
	payloadHash := hashAgentPayload(map[string]any{"family": strings.TrimSpace(input.Family), "expectedRevision": expectedRev})

	manager.mu.Lock()
	defer manager.mu.Unlock()
	now := manager.now()

	if !dryRun && idempKey != "" {
		if rec, hit, conflict := manager.lookupIdempotencyLocked(actionKey, idempKey, payloadHash, now); hit {
			if conflict {
				writeAgentError(rw, http.StatusConflict, manager.book.Revision, "idempotency_conflict", "idempotencyKey was already used with a different payload", nil)
				return
			}
			setAgentSecurityHeaders(rw)
			rw.Header().Set("X-Idempotency-Replayed", "true")
			rw.WriteHeader(rec.Status)
			_, _ = rw.Write(rec.Body)
			return
		}
	}
	if expectedRev != nil && *expectedRev != manager.book.Revision {
		writeAgentError(rw, http.StatusConflict, manager.book.Revision, "revision_conflict", "revision mismatch", map[string]any{
			"expectedRevision": *expectedRev,
			"currentRevision":  manager.book.Revision,
		})
		return
	}

	var targets []string
	if famRaw := strings.TrimSpace(input.Family); famRaw != "" {
		resolved, ok := findFamilyName(manager.book, famRaw)
		if !ok {
			writeAgentError(rw, http.StatusNotFound, manager.book.Revision, "not_found", fmt.Sprintf("family %q not found", famRaw), nil)
			return
		}
		if strings.TrimSpace(manager.book.Owners[resolved]) == "" {
			writeAgentError(rw, http.StatusBadRequest, manager.book.Revision, "validation_error", fmt.Sprintf("family %q has no owner email bound", resolved), nil)
			return
		}
		targets = []string{resolved}
	} else {
		for _, fam := range manager.book.Families {
			if strings.TrimSpace(manager.book.Owners[fam]) != "" {
				targets = append(targets, fam)
			}
		}
	}

	manager.quotaStateMu.Lock()
	defer manager.quotaStateMu.Unlock()
	state, err := readQuotaRefreshState(manager.dir)
	if err != nil {
		writeAgentError(rw, http.StatusInternalServerError, manager.book.Revision, "internal_error", "failed to read refresh state", nil)
		return
	}
	if state.Families == nil {
		state.Families = map[string]FamilyRefreshStatus{}
	}

	if manager.refresher == nil {
		if dryRun {
			writeAgentOK(rw, manager.book.Revision, now, map[string]any{
				"dryRun":      true,
				"wouldChange": true,
				"vpsEnabled":  false,
				"targets":     targets,
				"message":     "VPS isolated refresher is not configured on this instance; real call will record a refresh request signal",
			})
			return
		}
		nowMS := now.UnixMilli()
		state.RequestedAt = nowMS
		if strings.TrimSpace(input.Family) != "" {
			for _, fam := range targets {
				st := state.Families[fam]
				st.RequestedAt = nowMS
				state.Families[fam] = st
			}
		}
		if err := writeQuotaRefreshState(manager.dir, state); err != nil {
			writeAgentErrorAt(rw, http.StatusInternalServerError, manager.book.Revision, now, "internal_error", "failed to persist refresh request", nil)
			return
		}
		body := writeAgentOK(rw, manager.book.Revision, now, map[string]any{
			"vpsEnabled":  false,
			"requestedAt": state.RequestedAt,
			"targets":     targets,
		})
		manager.recordIdempotencyLocked(actionKey, idempKey, payloadHash, http.StatusOK, body, now)
		return
	}

	if dryRun {
		preview := map[string]any{}
		wouldQueue := 0
		cooldownCount := 0
		var maxCooldownUntil int64
		for _, fam := range targets {
			owner := strings.ToLower(strings.TrimSpace(manager.book.Owners[fam]))
			var existingPtr *FamilyRefreshStatus
			if prev, ok := state.Families[fam]; ok {
				copied := prev
				existingPtr = &copied
			}
			if !manager.refresher.HasCredentials(owner) {
				preview[fam] = manager.refresher.UnauthenticatedStatus(owner, existingPtr, now)
				continue
			}
			if overlay, ok := manager.refresher.StatusOverlay(fam, owner, existingPtr, now); ok {
				preview[fam] = overlay
				if overlay.Cooldown {
					cooldownCount++
					if overlay.CooldownUntil > maxCooldownUntil {
						maxCooldownUntil = overlay.CooldownUntil
					}
				}
				continue
			}
			wouldQueue++
			preview[fam] = map[string]any{"mode": "would-queue", "egress": manager.refresher.cfg.EgressLabel}
		}
		if len(targets) > 0 && wouldQueue == 0 && cooldownCount == len(targets) {
			remSec := max(int64(1), int64(math.Ceil(float64(maxCooldownUntil-now.UnixMilli())/1000.0)))
			writeAgentErrorAt(rw, http.StatusTooManyRequests, manager.book.Revision, now, "cooldown_active", fmt.Sprintf("防风控冷却中（剩余 %ds）", remSec), map[string]any{
				"dryRun":          true,
				"cooldownSeconds": remSec,
				"cooldownUntil":   maxCooldownUntil,
				"serverTimeMs":    now.UnixMilli(),
				"families":        preview,
			})
			return
		}
		writeAgentOK(rw, manager.book.Revision, now, map[string]any{
			"dryRun":      true,
			"wouldChange": wouldQueue > 0,
			"vpsEnabled":  true,
			"wouldQueue":  wouldQueue,
			"families":    preview,
		})
		return
	}

	queuedFamilies := []string{}
	cooldownFamilies := []string{}
	unauthFamilies := []string{}
	statuses := map[string]FamilyRefreshStatus{}
	var maxCooldownUntil int64

	nowMS := now.UnixMilli()
	for _, fam := range targets {
		owner := strings.ToLower(strings.TrimSpace(manager.book.Owners[fam]))
		var existingPtr *FamilyRefreshStatus
		if prev, ok := state.Families[fam]; ok {
			copied := prev
			existingPtr = &copied
		}
		st, queued := manager.refresher.Enqueue(fam, owner, "manual", existingPtr)
		if queued || st.Refreshing {
			st.RequestedAt = nowMS
		}
		state.Families[fam] = st
		statuses[fam] = st
		switch {
		case queued || st.Refreshing:
			queuedFamilies = append(queuedFamilies, fam)
		case st.Mode == "unauthenticated":
			unauthFamilies = append(unauthFamilies, fam)
		case st.Cooldown:
			cooldownFamilies = append(cooldownFamilies, fam)
			if st.CooldownUntil > maxCooldownUntil {
				maxCooldownUntil = st.CooldownUntil
			}
		}
	}

	if len(targets) > 0 && len(queuedFamilies) == 0 && len(unauthFamilies) == 0 && len(cooldownFamilies) > 0 {
		remSec := max(int64(1), int64(math.Ceil(float64(maxCooldownUntil-nowMS)/1000.0)))
		writeAgentErrorAt(rw, http.StatusTooManyRequests, manager.book.Revision, now, "cooldown_active", fmt.Sprintf("防风控冷却中（剩余 %ds），请稍后重试", remSec), map[string]any{
			"cooldownSeconds": remSec,
			"cooldownUntil":   maxCooldownUntil,
			"serverTimeMs":    nowMS,
			"families":        statuses,
		})
		return
	}

	state.RequestedAt = nowMS
	if len(queuedFamilies) == 0 && len(unauthFamilies) == 0 {
		state.CompletedAt = nowMS
	}
	if err := writeQuotaRefreshState(manager.dir, state); err != nil {
		writeAgentErrorAt(rw, http.StatusInternalServerError, manager.book.Revision, now, "internal_error", "failed to persist refresh state", nil)
		return
	}

	body := writeAgentOK(rw, manager.book.Revision, now, map[string]any{
		"vpsEnabled":      true,
		"requestedAt":     state.RequestedAt,
		"queued":          queuedFamilies,
		"inCooldown":      cooldownFamilies,
		"unauthenticated": unauthFamilies,
		"statuses":        statuses,
	})
	manager.recordIdempotencyLocked(actionKey, idempKey, payloadHash, http.StatusOK, body, now)
}

func agentSchemaDocument() map[string]any {
	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":       "Magpie Family & Customer Ledger Agent API",
			"version":     agentAPIVersion,
			"description": "Structured, idempotent, optimistic-locking JSON API for reading and safely managing family usage groups, quotas, customer ledger, orders, finance, invites, and VPS US-egress AGY quota refreshes.",
		},
		"auth": map[string]any{
			"scheme":             "Bearer",
			"header":             "Authorization: Bearer <admin.key>",
			"querySecretAllowed": false,
			"originAllowed":      false,
			"cacheControl":       "no-store",
			"guiProxyPrefix":     "/api/artifacts/family/agent/*",
		},
		"envelope": map[string]any{
			"success": map[string]string{
				"ok":           "true",
				"apiVersion":   "v1",
				"revision":     "int (monotonic customers.json revision)",
				"serverTime":   "int64 (Unix seconds)",
				"serverTimeMs": "int64 (Unix milliseconds)",
				"data":         "object",
			},
			"error": map[string]string{
				"ok":           "false",
				"apiVersion":   "v1",
				"revision":     "int",
				"serverTime":   "int64 (Unix seconds)",
				"serverTimeMs": "int64 (Unix milliseconds)",
				"error":        "{code, message, details?}",
			},
		},
		"errorCodes": map[string]any{
			"unauthorized":         map[string]any{"httpStatus": 401, "description": "Missing/invalid admin Bearer token, secret passed in query string, or forbidden Origin header"},
			"not_found":            map[string]any{"httpStatus": 404, "description": "Endpoint, family, customer, order, or authorization record not found"},
			"revision_conflict":    map[string]any{"httpStatus": 409, "description": "expectedRevision does not match current server revision"},
			"validation_error":     map[string]any{"httpStatus": 400, "description": "Invalid parameter, overlapping order period, non-empty family deletion, or schema violation"},
			"cooldown_active":      map[string]any{"httpStatus": 429, "description": "VPS official AGY refresh is inside the 3-minute per-owner anti-risk cooldown window"},
			"idempotency_conflict": map[string]any{"httpStatus": 409, "description": "Same (action, idempotencyKey) re-sent within 24h with a different request payload"},
			"internal_error":       map[string]any{"httpStatus": 500, "description": "Unexpected storage or serialization failure"},
		},
		"writeSemantics": map[string]any{
			"expectedRevision": "Optional int in body or X-Expected-Revision header; returns 409 revision_conflict on mismatch.",
			"idempotencyKey":   "Optional key in Idempotency-Key header or body; replays identical response for 24h on same (action, key, payload), or returns 409 idempotency_conflict on payload mismatch.",
			"dryRun":           "Optional boolean in body or ?dryRun=true query; validates all constraints and returns preview diff without mutating disk or memory state.",
		},
		"endpoints": []map[string]any{
			{
				"method":      "GET",
				"path":        "/v1/agent/overview",
				"summary":     "Aggregated operational overview across families, seats, weekly spend/tokens, VPS hourly lazy auto-refresh status, finance, plugin updates, and prioritized alerts",
				"queryParams": []string{"expiringDays (int, default 7)", "mask (bool, default false)"},
			},
			{
				"method":      "GET",
				"path":        "/v1/agent/customers",
				"summary":     "Filterable, sortable customer list joined with orders, active status, multi-device slots (deviceCount, devices[]), family pool usage, soft limits, and client heartbeat",
				"queryParams": []string{"q", "family", "product", "status (active|expiring|expired|unassigned|upcoming)", "exempt (bool)", "overLimit (bool)", "autoUpgrade (bool, filters by effectiveAutoUpgrade)", "expiringDays (int)", "sort (expiry|spend|name|updated)", "order (asc|desc)", "limit (int)", "offset (int)", "mask (bool)"},
			},
			{
				"method":      "GET",
				"path":        "/v1/agent/customers/{id}",
				"summary":     "360-degree customer profile by 1-based id, stableId (cust_...), or exact email, including multi-device breakdown, per-pool timelines, and model breakdowns",
				"queryParams": []string{"expiringDays (int)", "mask (bool)"},
			},
			{
				"method":      "GET",
				"path":        "/v1/agent/families",
				"summary":     "All families with capacities, real-time pools, anti-proxy audits, usage timelines, members (with deviceCount & devices[]), empty seat slots, and VPS refresh status",
				"queryParams": []string{"expiringDays (int)", "mask (bool)"},
			},
			{
				"method":      "GET",
				"path":        "/v1/agent/families/{name}",
				"summary":     "Single family full structured detail",
				"queryParams": []string{"expiringDays (int)", "mask (bool)"},
			},
			{
				"method":      "GET",
				"path":        "/v1/agent/finance",
				"summary":     "Financial aggregation by currency (fen & yuan), month, family, product, renewal intents, and pending/unpaid orders",
				"queryParams": []string{"month (YYYY-MM)", "family", "product", "currency (3-letter ISO)", "expiringDays (int)", "mask (bool)"},
			},
			{
				"method":      "GET",
				"path":        "/v1/agent/alerts",
				"summary":     "Priority-sorted actionable alerts for expiring/expired customers, soft-limit overages, quota lag, unauthenticated VPS owners, offline reporters, and empty seats",
				"queryParams": []string{"expiringDays (int, default 7)", "mask (bool)"},
			},
			{
				"method":  "GET",
				"path":    "/v1/agent/schema",
				"summary": "Self-describing OpenAPI 3.1-style API manifest",
			},
			{
				"method":      "POST",
				"path":        "/v1/agent/families",
				"summary":     "Create a family or update its owner email and/or pool capacities",
				"requestBody": map[string]string{"name": "string (required)", "owner": "string (optional email, empty clears)", "capacities": "map<pool, float64> (optional, 0 clears)", "expectedRevision": "int?", "idempotencyKey": "string?", "dryRun": "bool?"},
			},
			{
				"method":      "DELETE",
				"path":        "/v1/agent/families/{name}",
				"summary":     "Delete an empty family (rejected if any customer is assigned)",
				"requestBody": map[string]string{"expectedRevision": "int?", "idempotencyKey": "string?", "dryRun": "bool?"},
			},
			{
				"method":      "POST",
				"path":        "/v1/agent/customers",
				"summary":     "Create a customer with initial order; supports unassigned family, displayName/alias, exempt, soft quota limits, and exact order.startAt cutoff",
				"requestBody": map[string]string{"email": "string (required)", "salutation": "string?", "contact": "string?", "source": "string?", "intent": "string?", "note": "string?", "family": "string? (empty=unassigned)", "displayName": "string?", "exempt": "bool?", "autoUpgrade": "bool? (per-member silent auto-upgrade override; omit/null inherits global default ON, false disables silent auto-upgrade for this member, true explicitly enables)", "quotaLimitX": "float64?", "quotaLimitPct": "float64?", "usageSince": "int64? (Unix ms cutoff; effective cutoff is max(usageSince, earliestValidOrderStart))", "order": "{start, startAt?, end, fen|yuan, product, costFen|costYuan?, currency?, paidAt?, status?, note?}", "expectedRevision": "int?", "idempotencyKey": "string?", "dryRun": "bool?"},
			},
			{
				"method":      "PATCH",
				"path":        "/v1/agent/customers/{id}",
				"summary":     "Incrementally update only provided customer profile fields (changing family rotates membership and invalidates old invite/upload grant; advancing effectiveUsageSince immediately scrubs pre-cutoff ledger buckets and quota history)",
				"requestBody": map[string]string{"salutation": "string?", "contact": "string?", "source": "string?", "intent": "string?", "note": "string?", "family": "string?", "displayName": "string?", "exempt": "bool?", "autoUpgrade": "bool|null? (false disables silent auto-upgrade for this member, true explicitly enables, null clears override to inherit global policy)", "quotaLimitX": "float64?", "quotaLimitPct": "float64?", "usageSince": "int64? (Unix ms cutoff; 0 clears explicit cutoff while order start cutoff still applies for non-owners)", "expectedRevision": "int?", "idempotencyKey": "string?", "dryRun": "bool?"},
			},
			{
				"method":      "POST",
				"path":        "/v1/agent/customers/{id}/limit",
				"summary":     "Quickly set or clear a customer's personal soft quota limit marker (advisory only, never blocks usage)",
				"requestBody": map[string]string{"quotaLimitX": "float64?", "quotaLimitPct": "float64?", "clear": "bool?", "expectedRevision": "int?", "idempotencyKey": "string?", "dryRun": "bool?"},
			},
			{
				"method":      "POST",
				"path":        "/v1/agent/customers/{id}/orders",
				"summary":     "Add or renew an order for a customer (enforces non-overlapping periods and amount bounds; optional startAt in Unix ms)",
				"requestBody": map[string]string{"start": "YYYY-MM-DD", "startAt": "int64? (optional Unix ms exact service start time; 0/omitted falls back to start 00:00 Asia/Shanghai)", "end": "YYYY-MM-DD", "fen": "int64? (or yuan)", "costFen": "int64? (or costYuan)", "currency": "string?", "paidAt": "YYYY-MM-DD?", "status": "paid|pending|unpaid|refunded?", "product": "string?", "note": "string?", "expectedRevision": "int?", "idempotencyKey": "string?", "dryRun": "bool?"},
			},
			{
				"method":      "PATCH",
				"path":        "/v1/agent/orders/{orderId}",
				"summary":     "Patch fields on an existing order, re-verify non-overlapping date boundaries, and auto-scrub pre-cutoff buckets when effectiveUsageSince advances",
				"requestBody": map[string]string{"product": "string?", "fen": "int64? (or yuan)", "costFen": "int64? (or costYuan)", "currency": "string?", "paidAt": "YYYY-MM-DD?", "start": "YYYY-MM-DD?", "startAt": "int64? (optional Unix ms exact start time; 0 clears back to start date 00:00)", "end": "YYYY-MM-DD?", "status": "string?", "note": "string?", "expectedRevision": "int?", "idempotencyKey": "string?", "dryRun": "bool?"},
			},
			{
				"method":  "POST",
				"path":    "/v1/agent/invites",
				"summary": "Issue a single-use or reusable multi-device invite code (up to 5 active/pending devices per member; optional maxUses 1-5, mode add_device default when active device exists, or replace; optional deviceLabel, custom ttl/ttlMinutes 5m-72h, and 7-day backfill) or revoke a single device (deviceId) or all devices",
				"requestBody": map[string]string{
					"action":            "issue|revoke (default issue)",
					"customerId":        "string? (or email)",
					"mode":              "add_device|replace (optional; defaults to add_device when active device exists, replace otherwise)",
					"replaceExisting":   "bool? (optional alias for mode=replace)",
					"maxUses":           "int? (action=issue only, 1-5; omit or 0 defaults to 1 single-use; when >1 the same invite code mints an independent deviceId/token/sessionSalt per redeem up to maxUses and the 5-device member cap)",
					"deviceLabel":       "string? (optional human label for the device, <=40 chars)",
					"deviceId":          "string? (action=revoke only; omit to revoke all devices of the member)",
					"backfill7d":        "bool? (换绑已有旧订阅消费的账号时应设置 backfill7d: false 或配合客户 usageSince 截断入组前历史消费)",
					"historyFrom":       "int64? (可选 Unix ms 精确回填起点，须满足 [now-7d, now)；非主号自动钳制至 >= effectiveUsageSince；设置后优先于 backfill7d 精确写入 Permit.HistoryFrom)",
					"ttl":               "string? (Go duration, e.g. 15m, 12h, 72h; default 15m; range 5m-72h)",
					"ttlMinutes":        "int? (minutes, default 15; range 5-4320; must match ttl if both set)",
					"allowNativeRemote": "bool? (action=issue only, default false; set true only when issuing for remote native Magpie 1.2.6 / magpie-plus clients; agy >= 0.4.6 bound slots remain strictly enforced)",
					"expectedRevision":  "int?",
					"idempotencyKey":    "string?",
					"dryRun":            "bool?",
				},
			},
			{
				"method":      "POST",
				"path":        "/v1/agent/refresh",
				"summary":     "Trigger official VPS US-egress agy usage refresh for one or all bound families under 3m cooldown and 8-12s serial stagger guardrails (complements the 1h automatic + lazy deduplication background scheduler)",
				"requestBody": map[string]string{"family": "string? (omit for all bound families)", "expectedRevision": "int?", "idempotencyKey": "string?", "dryRun": "bool?"},
			},
		},
	}
}
