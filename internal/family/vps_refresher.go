package family

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yetone/magpie/internal/proc"
)

const (
	defaultVPSManualCooldown          = 3 * time.Minute
	defaultVPSUsageCooldown           = 15 * time.Minute
	defaultVPSStaleAfter              = 30 * time.Minute
	defaultVPSAutoRefreshInterval     = 1 * time.Hour
	minVPSAutoRefreshInterval         = 15 * time.Minute
	defaultVPSAutoRefreshFreshMargin  = 10 * time.Minute
	defaultVPSAutoRefreshStartupDelay = 10 * time.Second
	maxVPSAutoRefreshBackoff          = 6 * time.Hour
	defaultVPSMinJitter               = 8 * time.Second
	defaultVPSMaxJitter               = 12 * time.Second
	defaultVPSExecTimeout             = 25 * time.Second
	defaultVPSEgressLabel             = "egress"
	vpsQuotaSource                    = "vps-gcp-agy"
)

// VPSRefresherConfig configures the server-side isolated official `agy usage`
// refresher running on the family host over the egress loopback proxy.
type VPSRefresherConfig struct {
	AgyBin                  string
	HomesDir                string
	HTTPProxy               string
	SocksProxy              string
	EgressLabel             string
	ManualCooldown          time.Duration
	UsageCooldown           time.Duration
	StaleAfter              time.Duration
	AutoRefreshInterval     time.Duration
	AutoRefreshDisabled     bool
	AutoRefreshFreshWindow  time.Duration
	AutoRefreshStartupDelay time.Duration
	MinJitter               time.Duration
	MaxJitter               time.Duration
	ExecTimeout             time.Duration
	Now                     func() time.Time
	RandInt63n              func(int64) int64
	Sleep                   func(context.Context, time.Duration) error
	RunAgy                  func(ctx context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error)
	OnQueued                func(familyName string, status FamilyRefreshStatus, requestedAtMS int64)
	Logf                    func(format string, args ...any)
}

// VPSAutoRefreshCandidate describes one bound family evaluated during a lazy
// periodic auto-refresh sweep.
type VPSAutoRefreshCandidate struct {
	Family           string
	Owner            string
	HasActiveOrPaid  bool
	LastLiveReadAtMS int64
	ExistingStatus   *FamilyRefreshStatus
}

// VPSAutoRefreshSweepStats records zero-PII counts from the most recent
// background hourly lazy refresh sweep.
type VPSAutoRefreshSweepStats struct {
	AtMS                   int64 `json:"lastSweepAt,omitempty"`
	Evaluated              int   `json:"lastEvaluated,omitempty"`
	Queued                 int   `json:"lastQueued"`
	SkippedFresh           int   `json:"lastSkippedFresh"`
	SkippedUnauthenticated int   `json:"lastSkippedUnauth"`
	SkippedInactive        int   `json:"lastSkippedIdle"`
	SkippedBusyOrBackoff   int   `json:"lastSkippedBusyOrBackoff"`
}

// VPSAutoRefreshInfo exposes the active auto-refresh cadence and latest lazy
// deduplication statistics for /v1/agent/overview.
type VPSAutoRefreshInfo struct {
	VPSEnabled         bool   `json:"vpsEnabled"`
	Enabled            bool   `json:"enabled"`
	Running            bool   `json:"running"`
	Strategy           string `json:"strategy"`
	IntervalSeconds    int    `json:"intervalSeconds"`
	FreshWindowSeconds int    `json:"freshWindowSeconds"`
	VPSAutoRefreshSweepStats
}

type vpsRefreshJob struct {
	family   string
	owner    string
	reason   string // "manual", "stale", "behind_usage", "usage_event", "auto_hourly"
	isManual bool
	seq      uint64
}

// VPSRefresher executes official isolated `agy usage --output-format json`
// with strict anti-risk guardrails:
//   - Optional hourly automatic refresh with lazy deduplication (skips fresh,
//     unauthenticated, idle/empty, in-flight, cooldown, and backed-off owners).
//   - Per-owner cooldown: 3m for manual/page-open refresh, 15m for usage-event/auto catch-up.
//   - Global single-flight lock: at most 1 refresh goroutine runs at any time.
//   - Serial execution with 8-12s random jitter between distinct owners.
//   - Never invokes `agy` when isolated credentials are absent.
type VPSRefresher struct {
	cfg             VPSRefresherConfig
	onDone          func(familyName string, snapshots []QuotaSnapshot, status FamilyRefreshStatus)
	onAttempt       func(owner string, attemptAt time.Time)
	mu              sync.Mutex
	nextSeq         uint64
	running         bool
	idleCh          chan struct{}
	pending         map[string]vpsRefreshJob
	manualOrder     []string
	backgroundOrder []string
	active          map[string]string // family -> reason
	lastRun         map[string]time.Time
	failCount       map[string]int
	backoffUntil    map[string]time.Time
	autoRunning     bool
	autoDone        chan struct{}
	lastSweep       VPSAutoRefreshSweepStats
}

// OwnerHomeKey returns the deterministic 16-hex directory name for an owner's
// isolated official agy home directory: sha256(lowercase(email))[:16].
func OwnerHomeKey(email string) string {
	norm := strings.ToLower(strings.TrimSpace(email))
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:8])
}

// VPSLoginCommand returns the helper command to authorize an owner
// account inside the family host's isolated agy home directory.
func VPSLoginCommand(owner string) string {
	return fmt.Sprintf(`family-owner-login -Email %s`, strings.TrimSpace(owner))
}

func parseVPSAutoRefreshEnv(logf func(string, ...any)) (interval time.Duration, disabled bool, freshWindow time.Duration) {
	rawInterval := strings.TrimSpace(os.Getenv("FAMILY_VPS_AUTO_REFRESH_INTERVAL"))
	switch {
	case rawInterval == "":
		interval = defaultVPSAutoRefreshInterval
	case rawInterval == "0" || strings.EqualFold(rawInterval, "off") || strings.EqualFold(rawInterval, "false") || strings.EqualFold(rawInterval, "disabled"):
		disabled = true
		return 0, true, 0
	default:
		parsed, err := time.ParseDuration(rawInterval)
		if err != nil {
			if logf != nil {
				logf("family-usage: invalid FAMILY_VPS_AUTO_REFRESH_INTERVAL=%q, falling back to %s", rawInterval, defaultVPSAutoRefreshInterval)
			}
			interval = defaultVPSAutoRefreshInterval
		} else if parsed <= 0 {
			return 0, true, 0
		} else if parsed < minVPSAutoRefreshInterval {
			if logf != nil {
				logf("family-usage: clamping FAMILY_VPS_AUTO_REFRESH_INTERVAL=%s to minimum %s", parsed, minVPSAutoRefreshInterval)
			}
			interval = minVPSAutoRefreshInterval
		} else {
			interval = parsed
		}
	}

	rawFresh := strings.TrimSpace(os.Getenv("FAMILY_VPS_AUTO_REFRESH_FRESH_WINDOW"))
	if rawFresh != "" {
		parsed, err := time.ParseDuration(rawFresh)
		if err != nil || parsed <= 0 {
			if logf != nil {
				logf("family-usage: invalid FAMILY_VPS_AUTO_REFRESH_FRESH_WINDOW=%q, using default freshness window", rawFresh)
			}
		} else {
			freshWindow = parsed
		}
	}
	return interval, false, freshWindow
}

// NewVPSRefresherFromEnv returns a configured VPSRefresher when both AGY_BIN
// and AGY_HOMES_DIR are set in the environment, or nil otherwise.
func NewVPSRefresherFromEnv(onDone func(string, []QuotaSnapshot, FamilyRefreshStatus)) *VPSRefresher {
	bin := strings.TrimSpace(os.Getenv("AGY_BIN"))
	homes := strings.TrimSpace(os.Getenv("AGY_HOMES_DIR"))
	if bin == "" || homes == "" {
		return nil
	}
	interval, disabled, freshWindow := parseVPSAutoRefreshEnv(log.Printf)
	return NewVPSRefresher(VPSRefresherConfig{
		AgyBin:                  bin,
		HomesDir:                homes,
		HTTPProxy:               strings.TrimSpace(os.Getenv("AGY_EGRESS_PROXY")),
		SocksProxy:              strings.TrimSpace(os.Getenv("AGY_EGRESS_SOCKS")),
		EgressLabel:             strings.TrimSpace(os.Getenv("FAMILY_AGY_EGRESS_LABEL")),
		AutoRefreshInterval:     interval,
		AutoRefreshDisabled:     disabled,
		AutoRefreshFreshWindow:  freshWindow,
		AutoRefreshStartupDelay: defaultVPSAutoRefreshStartupDelay,
		Logf:                    log.Printf,
	}, onDone)
}

// NewVPSRefresher constructs a VPSRefresher with sensible defaults.
func NewVPSRefresher(cfg VPSRefresherConfig, onDone func(string, []QuotaSnapshot, FamilyRefreshStatus)) *VPSRefresher {
	if cfg.EgressLabel == "" {
		cfg.EgressLabel = defaultVPSEgressLabel
	}
	if cfg.ManualCooldown <= 0 {
		cfg.ManualCooldown = defaultVPSManualCooldown
	}
	if cfg.UsageCooldown <= 0 {
		cfg.UsageCooldown = defaultVPSUsageCooldown
	}
	if cfg.StaleAfter <= 0 {
		cfg.StaleAfter = defaultVPSStaleAfter
	}
	if cfg.AutoRefreshDisabled {
		cfg.AutoRefreshInterval = 0
		cfg.AutoRefreshFreshWindow = 0
	} else {
		if cfg.AutoRefreshInterval <= 0 {
			cfg.AutoRefreshInterval = defaultVPSAutoRefreshInterval
		} else if cfg.AutoRefreshInterval < minVPSAutoRefreshInterval {
			cfg.AutoRefreshInterval = minVPSAutoRefreshInterval
		}
		if cfg.AutoRefreshFreshWindow <= 0 {
			if cfg.AutoRefreshInterval > defaultVPSAutoRefreshFreshMargin {
				cfg.AutoRefreshFreshWindow = cfg.AutoRefreshInterval - defaultVPSAutoRefreshFreshMargin
			} else {
				cfg.AutoRefreshFreshWindow = cfg.AutoRefreshInterval * 5 / 6
			}
		}
	}
	if cfg.AutoRefreshStartupDelay < 0 {
		cfg.AutoRefreshStartupDelay = 0
	}
	if cfg.MinJitter < 0 {
		cfg.MinJitter = 0
	}
	if cfg.MaxJitter < cfg.MinJitter {
		cfg.MaxJitter = cfg.MinJitter
	}
	if cfg.MinJitter == 0 && cfg.MaxJitter == 0 {
		cfg.MinJitter = defaultVPSMinJitter
		cfg.MaxJitter = defaultVPSMaxJitter
	}
	if cfg.ExecTimeout <= 0 {
		cfg.ExecTimeout = defaultVPSExecTimeout
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.RandInt63n == nil {
		cfg.RandInt63n = cryptoRandInt63n
	}
	if cfg.Sleep == nil {
		cfg.Sleep = contextSleep
	}
	if cfg.RunAgy == nil {
		cfg.RunAgy = defaultRunVPSAgy
	}
	closed := make(chan struct{})
	close(closed)
	return &VPSRefresher{
		cfg:          cfg,
		onDone:       onDone,
		idleCh:       closed,
		pending:      map[string]vpsRefreshJob{},
		active:       map[string]string{},
		lastRun:      map[string]time.Time{},
		failCount:    map[string]int{},
		backoffUntil: map[string]time.Time{},
	}
}

func cryptoRandInt63n(n int64) int64 {
	if n <= 1 {
		return 0
	}
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return 0
	}
	return int64(binary.BigEndian.Uint64(buf[:]) % uint64(n))
}

func contextSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (r *VPSRefresher) ownerHomeDir(email string) string {
	return filepath.Join(r.cfg.HomesDir, OwnerHomeKey(email))
}

// HasCredentials reports whether the owner's isolated agy home directory
// already holds a non-empty official OAuth credential file.
func (r *VPSRefresher) HasCredentials(email string) bool {
	if r == nil || strings.TrimSpace(email) == "" || r.cfg.HomesDir == "" {
		return false
	}
	credDir := filepath.Join(r.ownerHomeDir(email), ".gemini", "antigravity-cli")
	for _, name := range []string{"antigravity-oauth-token", "antigravity-oauth-token-unified"} {
		if info, err := os.Stat(filepath.Join(credDir, name)); err == nil && !info.IsDir() && info.Size() > 0 {
			return true
		}
	}
	entries, err := os.ReadDir(credDir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		lower := strings.ToLower(entry.Name())
		if strings.HasSuffix(lower, ".tmp") || strings.HasSuffix(lower, ".lock") || strings.HasSuffix(lower, ".log") {
			continue
		}
		if strings.Contains(lower, "oauth") || strings.Contains(lower, "token") || strings.Contains(lower, "cred") {
			if info, err := entry.Info(); err == nil && info.Size() > 0 {
				return true
			}
		}
	}
	return false
}

// UnauthenticatedStatus builds the standard status for an owner that has not
// yet completed the one-time isolated official sign-in on the family host.
func (r *VPSRefresher) UnauthenticatedStatus(owner string, existing *FamilyRefreshStatus, now time.Time) FamilyRefreshStatus {
	st := FamilyRefreshStatus{
		Mode:       "unauthenticated",
		UpdatedAt:  now.UnixMilli(),
		NeedsLogin: true,
		Message:    fmt.Sprintf("待 VPS 授权，请运行 %s", VPSLoginCommand(owner)),
		Egress:     r.cfg.EgressLabel,
	}
	if existing != nil {
		st.RequestedAt = existing.RequestedAt
		st.CompletedAt = existing.CompletedAt
		if existing.Source != "" && existing.Source != vpsQuotaSource {
			st.Source = existing.Source
			if existing.UpdatedAt > 0 {
				st.UpdatedAt = existing.UpdatedAt
			}
			st.Message = fmt.Sprintf("待 VPS 授权 · 暂用缓存（请运行 %s）", VPSLoginCommand(owner))
		}
	}
	return st
}

// HydrateLastRun restores persisted per-owner cooldown timestamps (keyed by
// 16-hex OwnerHomeKey hashes) into memory on startup without overwriting newer
// in-memory values.
func (r *VPSRefresher) HydrateLastRun(ownerLastRunMS map[string]int64) {
	if r == nil || len(ownerLastRunMS) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastRun == nil {
		r.lastRun = map[string]time.Time{}
	}
	for rawKey, tsMS := range ownerLastRunMS {
		key := strings.ToLower(strings.TrimSpace(rawKey))
		if tsMS <= 0 || !validHex(key, 16) {
			continue
		}
		at := time.UnixMilli(tsMS)
		if at.After(r.lastRun[key]) {
			r.lastRun[key] = at
		}
	}
}

// NoteExternalSnapshot monotonically advances the per-owner cooldown timestamp
// when a fresh official snapshot (agy-live or vps-gcp-agy) is uploaded via
// POST /v1/admin quota-snapshot. Never performs I/O or callbacks under r.mu.
func (r *VPSRefresher) NoteExternalSnapshot(owner string, readAt time.Time) bool {
	if r == nil {
		return false
	}
	norm := strings.ToLower(strings.TrimSpace(owner))
	if norm == "" || readAt.IsZero() {
		return false
	}
	key := OwnerHomeKey(norm)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastRun == nil {
		r.lastRun = map[string]time.Time{}
	}
	if readAt.After(r.lastRun[key]) {
		r.lastRun[key] = readAt
		return true
	}
	return false
}

// StatusOverlay returns an active refreshing or cooldown overlay for a family,
// if any is currently in effect.
func (r *VPSRefresher) StatusOverlay(familyName, owner string, existing *FamilyRefreshStatus, now time.Time) (FamilyRefreshStatus, bool) {
	if r == nil {
		return FamilyRefreshStatus{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if reason, ok := r.active[familyName]; ok {
		return r.refreshingStatus(existing, reason, now), true
	}
	if job, ok := r.pending[familyName]; ok {
		return r.refreshingStatus(existing, job.reason, now), true
	}
	normOwner := strings.ToLower(strings.TrimSpace(owner))
	if normOwner != "" {
		if last, ok := r.lastRun[OwnerHomeKey(normOwner)]; ok && !last.IsZero() {
			until := last.Add(r.cfg.ManualCooldown)
			if now.Before(until) {
				st := FamilyRefreshStatus{
					Mode:          "live-agy",
					Source:        vpsQuotaSource,
					UpdatedAt:     last.UnixMilli(),
					Cooldown:      true,
					CooldownUntil: until.UnixMilli(),
					Egress:        r.cfg.EgressLabel,
				}
				if existing != nil {
					st.RequestedAt = existing.RequestedAt
					st.CompletedAt = existing.CompletedAt
					if existing.Mode != "" && existing.Mode != "refreshing" && !existing.Refreshing {
						st.Mode = existing.Mode
						if existing.Source != "" {
							st.Source = existing.Source
						}
						if existing.UpdatedAt > 0 {
							st.UpdatedAt = existing.UpdatedAt
						}
						st.Message = existing.Message
					}
				}
				return st, true
			}
		}
	}
	return FamilyRefreshStatus{}, false
}

func (r *VPSRefresher) refreshingStatus(existing *FamilyRefreshStatus, reason string, now time.Time) FamilyRefreshStatus {
	st := FamilyRefreshStatus{
		Mode:       "refreshing",
		Source:     vpsQuotaSource,
		UpdatedAt:  now.UnixMilli(),
		Refreshing: true,
		Reason:     reason,
		Egress:     r.cfg.EgressLabel,
		Message:    "正在经 VPS 美区出口刷新官方额度…",
	}
	if reason == "behind_usage" {
		st.Message = "额度读数落后最新消费，正在经 VPS 美区出口对齐…"
	} else if reason == "auto_hourly" {
		st.Message = "每小时自动巡检：正在经 VPS 美区出口刷新官方额度…"
	}
	if existing != nil {
		st.RequestedAt = existing.RequestedAt
		st.CompletedAt = existing.CompletedAt
		if existing.Source != "" {
			st.Source = existing.Source
		}
	}
	return st
}

// Enqueue attempts to schedule an asynchronous isolated official agy refresh
// for the given family & owner under the applicable anti-risk cooldown.
// Returns (status, queued). Never blocks on network or subprocess execution.
func (r *VPSRefresher) Enqueue(familyName, owner, reason string, existing *FamilyRefreshStatus) (FamilyRefreshStatus, bool) {
	if r == nil {
		return FamilyRefreshStatus{}, false
	}
	now := r.cfg.Now()
	normOwner := strings.ToLower(strings.TrimSpace(owner))
	if normOwner == "" {
		return FamilyRefreshStatus{}, false
	}
	if !r.HasCredentials(normOwner) {
		return r.UnauthenticatedStatus(normOwner, existing, now), false
	}

	isManual := reason == "manual"
	cooldown := r.cfg.ManualCooldown
	if reason == "usage_event" || reason == "auto_hourly" {
		cooldown = r.cfg.UsageCooldown
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if activeReason, ok := r.active[familyName]; ok {
		return r.refreshingStatus(existing, activeReason, now), false
	}
	if job, ok := r.pending[familyName]; ok {
		if isManual && !job.isManual {
			job.isManual = true
			job.reason = reason
			r.pending[familyName] = job
			r.promoteToManualLocked(familyName)
		}
		st := r.refreshingStatus(existing, job.reason, now)
		st.refreshSeq = job.seq
		if isManual {
			st.RequestedAt = now.UnixMilli()
		}
		return st, false
	}

	if reason == "auto_hourly" {
		if until, ok := r.backoffUntil[normOwner]; ok && now.Before(until) {
			return r.cooldownStatus(existing, reason, now, until), false
		}
	}

	if last, ok := r.lastRun[OwnerHomeKey(normOwner)]; ok && !last.IsZero() {
		until := last.Add(cooldown)
		if now.Before(until) {
			return r.cooldownStatus(existing, reason, now, until), false
		}
	}

	r.nextSeq++
	seq := r.nextSeq
	r.pending[familyName] = vpsRefreshJob{
		family:   familyName,
		owner:    normOwner,
		reason:   reason,
		isManual: isManual,
		seq:      seq,
	}
	if isManual {
		r.manualOrder = append(r.manualOrder, familyName)
	} else {
		r.backgroundOrder = append(r.backgroundOrder, familyName)
	}
	if !r.running {
		r.running = true
		r.idleCh = make(chan struct{})
		go r.drain()
	}
	st := r.refreshingStatus(existing, reason, now)
	st.RequestedAt = now.UnixMilli()
	st.refreshSeq = seq
	return st, true
}

func (r *VPSRefresher) promoteToManualLocked(familyName string) {
	for i, fam := range r.backgroundOrder {
		if fam == familyName {
			r.backgroundOrder = append(r.backgroundOrder[:i], r.backgroundOrder[i+1:]...)
			break
		}
	}
	for _, fam := range r.manualOrder {
		if fam == familyName {
			return
		}
	}
	r.manualOrder = append(r.manualOrder, familyName)
}

func (r *VPSRefresher) cooldownStatus(existing *FamilyRefreshStatus, reason string, now, until time.Time) FamilyRefreshStatus {
	remSec := int64(math.Ceil(until.Sub(now).Seconds()))
	if remSec < 1 {
		remSec = 1
	}
	mode := "cooldown"
	src := vpsQuotaSource
	updatedAt := now.UnixMilli()
	var requestedAt, completedAt int64
	if existing != nil {
		requestedAt = existing.RequestedAt
		completedAt = existing.CompletedAt
		if existing.Mode == "live-agy" || existing.Mode == "orca-cache" {
			mode = existing.Mode
		}
		if existing.Source != "" {
			src = existing.Source
		}
		if existing.UpdatedAt > 0 {
			updatedAt = existing.UpdatedAt
		}
	}
	return FamilyRefreshStatus{
		Mode:          mode,
		Source:        src,
		UpdatedAt:     updatedAt,
		RequestedAt:   requestedAt,
		CompletedAt:   completedAt,
		Cooldown:      true,
		CooldownUntil: until.UnixMilli(),
		Reason:        reason,
		Egress:        r.cfg.EgressLabel,
		Message:       fmt.Sprintf("防风控冷却中（剩余 %ds），已展示最新读数", remSec),
	}
}

// AutoRefreshInfo returns current hourly auto-refresh configuration and latest
// sweep deduplication counts without exposing any account PII.
func (r *VPSRefresher) AutoRefreshInfo() VPSAutoRefreshInfo {
	if r == nil {
		return VPSAutoRefreshInfo{
			VPSEnabled: false,
			Enabled:    false,
			Strategy:   "disabled",
		}
	}
	r.mu.Lock()
	running := r.autoRunning
	sweep := r.lastSweep
	r.mu.Unlock()
	if r.cfg.AutoRefreshDisabled || r.cfg.AutoRefreshInterval <= 0 {
		return VPSAutoRefreshInfo{
			VPSEnabled:               true,
			Enabled:                  false,
			Running:                  false,
			Strategy:                 "on-demand-only",
			VPSAutoRefreshSweepStats: sweep,
		}
	}
	return VPSAutoRefreshInfo{
		VPSEnabled:               true,
		Enabled:                  true,
		Running:                  running,
		Strategy:                 "hourly-lazy-dedup",
		IntervalSeconds:          int(r.cfg.AutoRefreshInterval / time.Second),
		FreshWindowSeconds:       int(r.cfg.AutoRefreshFreshWindow / time.Second),
		VPSAutoRefreshSweepStats: sweep,
	}
}

// StartAutoRefresh launches the cancellable background hourly lazy refresh
// loop. Calling it when auto-refresh is disabled or already running is a no-op.
func (r *VPSRefresher) StartAutoRefresh(ctx context.Context, collect func() []VPSAutoRefreshCandidate) bool {
	if r == nil || r.cfg.AutoRefreshDisabled || r.cfg.AutoRefreshInterval <= 0 || collect == nil {
		return false
	}
	r.mu.Lock()
	if r.autoRunning {
		r.mu.Unlock()
		return false
	}
	r.autoRunning = true
	done := make(chan struct{})
	r.autoDone = done
	r.mu.Unlock()

	if r.cfg.Logf != nil {
		r.cfg.Logf("family-usage: vps hourly lazy auto-refresh started (interval=%s fresh_window=%s startup_delay=%s)",
			r.cfg.AutoRefreshInterval, r.cfg.AutoRefreshFreshWindow, r.cfg.AutoRefreshStartupDelay)
	}

	go func() {
		defer func() {
			r.mu.Lock()
			r.autoRunning = false
			close(done)
			r.mu.Unlock()
		}()
		r.autoRefreshLoop(ctx, collect)
	}()
	return true
}

// WaitAutoRefreshStopped blocks until the background auto-refresh goroutine exits.
func (r *VPSRefresher) WaitAutoRefreshStopped(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	ch := r.autoDone
	r.mu.Unlock()
	if ch == nil {
		return nil
	}
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *VPSRefresher) autoRefreshLoop(ctx context.Context, collect func() []VPSAutoRefreshCandidate) {
	if r.cfg.AutoRefreshStartupDelay > 0 {
		if err := r.cfg.Sleep(ctx, r.cfg.AutoRefreshStartupDelay); err != nil {
			return
		}
	}
	for {
		if ctx.Err() != nil {
			return
		}
		r.RunAutoRefreshSweep(collect())
		if err := r.cfg.Sleep(ctx, r.cfg.AutoRefreshInterval); err != nil {
			return
		}
	}
}

// RunAutoRefreshSweep evaluates every bound family with lazy deduplication and
// enqueues only stale, authenticated, active families onto the existing serial
// staggered queue.
func (r *VPSRefresher) RunAutoRefreshSweep(candidates []VPSAutoRefreshCandidate) VPSAutoRefreshSweepStats {
	if r == nil || r.cfg.AutoRefreshDisabled || r.cfg.AutoRefreshInterval <= 0 {
		return VPSAutoRefreshSweepStats{}
	}
	now := r.cfg.Now()
	nowMS := now.UnixMilli()
	freshMS := r.cfg.AutoRefreshFreshWindow.Milliseconds()
	stats := VPSAutoRefreshSweepStats{AtMS: nowMS}

	for _, cand := range candidates {
		stats.Evaluated++
		owner := strings.ToLower(strings.TrimSpace(cand.Owner))
		// Lazy Skip 1: Unauthenticated owner.
		if owner == "" || !r.HasCredentials(owner) {
			stats.SkippedUnauthenticated++
			continue
		}
		// Lazy Skip 3: Empty / inactive family with no customers or active members.
		if !cand.HasActiveOrPaid {
			stats.SkippedInactive++
			continue
		}
		// Lazy Skip 2: Already has a live official reading fresher than freshWindow.
		lastLiveMS := cand.LastLiveReadAtMS
		if cand.ExistingStatus != nil && cand.ExistingStatus.Mode == "live-agy" &&
			(cand.ExistingStatus.Source == vpsQuotaSource || cand.ExistingStatus.Source == "agy-live") &&
			cand.ExistingStatus.UpdatedAt > lastLiveMS {
			lastLiveMS = cand.ExistingStatus.UpdatedAt
		}
		if lastLiveMS > 0 && freshMS > 0 && nowMS-lastLiveMS < freshMS {
			stats.SkippedFresh++
			continue
		}
		// Lazy Skip 4: In-flight, cooldown, or failure backoff enforced atomically inside Enqueue.
		st, queued := r.Enqueue(cand.Family, owner, "auto_hourly", cand.ExistingStatus)
		if queued {
			stats.Queued++
			if r.cfg.OnQueued != nil {
				r.cfg.OnQueued(cand.Family, st, nowMS)
			}
		} else {
			stats.SkippedBusyOrBackoff++
		}
	}

	r.mu.Lock()
	r.lastSweep = stats
	r.mu.Unlock()

	if r.cfg.Logf != nil {
		r.cfg.Logf("family-usage: hourly lazy sweep evaluated=%d queued=%d skipped_fresh=%d skipped_unauth=%d skipped_idle=%d skipped_busy_backoff=%d",
			stats.Evaluated, stats.Queued, stats.SkippedFresh, stats.SkippedUnauthenticated, stats.SkippedInactive, stats.SkippedBusyOrBackoff)
	}
	return stats
}

// WaitIdle blocks until any active single-flight refresh goroutine completes.
// Intended for deterministic tests and clean shutdown.
func (r *VPSRefresher) WaitIdle(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	ch := r.idleCh
	r.mu.Unlock()
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *VPSRefresher) drain() {
	executed := 0
	// Cache results within one drain pass in case two families share the same owner email.
	passResults := map[string]struct {
		snaps  []QuotaSnapshot
		status FamilyRefreshStatus
	}{}

	for {
		r.mu.Lock()
		if len(r.manualOrder) == 0 && len(r.backgroundOrder) == 0 {
			r.running = false
			clear(r.active)
			close(r.idleCh)
			r.mu.Unlock()
			return
		}
		var fam string
		if len(r.manualOrder) > 0 {
			fam = r.manualOrder[0]
			r.manualOrder = r.manualOrder[1:]
		} else {
			fam = r.backgroundOrder[0]
			r.backgroundOrder = r.backgroundOrder[1:]
		}
		job, ok := r.pending[fam]
		if !ok {
			r.mu.Unlock()
			continue
		}
		delete(r.pending, fam)
		r.active[fam] = job.reason
		r.mu.Unlock()

		func() {
			defer func() {
				r.mu.Lock()
				delete(r.active, fam)
				r.mu.Unlock()
			}()

			var snaps []QuotaSnapshot
			var status FamilyRefreshStatus
			now := r.cfg.Now()

			if cached, hit := passResults[job.owner]; hit {
				for _, s := range cached.snaps {
					copied := s
					copied.Family = job.family
					copied.Used = cloneFloat(s.Used)
					copied.SessionUsed = cloneFloat(s.SessionUsed)
					snaps = append(snaps, copied)
				}
				status = cached.status
				status.Reason = job.reason
				if status.Mode == "live-agy" {
					status.Message = r.liveAgyMessage(job.reason)
				}
			} else if !r.HasCredentials(job.owner) {
				status = r.UnauthenticatedStatus(job.owner, nil, now)
			} else {
				if executed > 0 {
					if jitter := r.nextJitter(); jitter > 0 {
						_ = r.cfg.Sleep(context.Background(), jitter)
					}
				}
				executed++
				// Record attempt time right before execution so concurrent triggers
				// immediately respect per-owner cooldown.
				attemptAt := r.cfg.Now()
				ownerKey := OwnerHomeKey(job.owner)
				r.mu.Lock()
				if attemptAt.After(r.lastRun[ownerKey]) {
					r.lastRun[ownerKey] = attemptAt
				}
				onAttempt := r.onAttempt
				r.mu.Unlock()
				if onAttempt != nil {
					onAttempt(job.owner, attemptAt)
				}

				snaps, status = r.executeOne(job)
				r.recordOutcome(job.owner, status, r.cfg.Now())
				passResults[job.owner] = struct {
					snaps  []QuotaSnapshot
					status FamilyRefreshStatus
				}{snaps: snaps, status: status}
			}

			// Persist snapshot/status before clearing r.active[fam] (via defer above)
			// while holding neither r.mu nor Managed.mu across callbacks.
			status.refreshSeq = job.seq
			if r.onDone != nil {
				r.onDone(job.family, snaps, status)
			}
		}()
	}
}

func (r *VPSRefresher) recordOutcome(owner string, status FamilyRefreshStatus, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if status.Mode == "live-agy" {
		delete(r.failCount, owner)
		delete(r.backoffUntil, owner)
		return
	}
	if status.Mode == "error" || status.Mode == "unauthenticated" {
		fails := r.failCount[owner] + 1
		r.failCount[owner] = fails
		base := r.cfg.AutoRefreshInterval
		if base <= 0 {
			base = defaultVPSAutoRefreshInterval
		}
		shift := min(fails-1, 3)
		backoff := time.Duration(1<<shift)*base + base/2
		if backoff > maxVPSAutoRefreshBackoff {
			backoff = maxVPSAutoRefreshBackoff
		}
		r.backoffUntil[owner] = now.Add(backoff)
	}
}

func (r *VPSRefresher) nextJitter() time.Duration {
	if r.cfg.MaxJitter <= r.cfg.MinJitter {
		return r.cfg.MinJitter
	}
	span := int64(r.cfg.MaxJitter - r.cfg.MinJitter + 1)
	return r.cfg.MinJitter + time.Duration(r.cfg.RandInt63n(span))
}

func (r *VPSRefresher) executeOne(job vpsRefreshJob) ([]QuotaSnapshot, FamilyRefreshStatus) {
	ctx, cancel := context.WithTimeout(context.Background(), r.cfg.ExecTimeout)
	defer cancel()
	homeDir := r.ownerHomeDir(job.owner)
	raw, err := r.cfg.RunAgy(ctx, r.cfg.AgyBin, homeDir, r.cfg.HTTPProxy, r.cfg.SocksProxy)
	now := r.cfg.Now()
	if err != nil {
		if looksUnauthenticated(err.Error()) {
			return nil, r.UnauthenticatedStatus(job.owner, nil, now)
		}
		return nil, FamilyRefreshStatus{
			Mode:      "error",
			Source:    vpsQuotaSource,
			UpdatedAt: now.UnixMilli(),
			Reason:    job.reason,
			Egress:    r.cfg.EgressLabel,
			Message:   "VPS 官方直刷失败：" + sanitizeRefreshError(err.Error()),
		}
	}
	snaps, parseErr := ParseVPSAgyUsageJSON(job.family, raw, now)
	if parseErr != nil {
		if looksUnauthenticated(parseErr.Error()) {
			return nil, r.UnauthenticatedStatus(job.owner, nil, now)
		}
		return nil, FamilyRefreshStatus{
			Mode:      "error",
			Source:    vpsQuotaSource,
			UpdatedAt: now.UnixMilli(),
			Reason:    job.reason,
			Egress:    r.cfg.EgressLabel,
			Message:   "VPS 官方额度解析失败：" + sanitizeRefreshError(parseErr.Error()),
		}
	}
	return snaps, FamilyRefreshStatus{
		Mode:      "live-agy",
		Source:    vpsQuotaSource,
		UpdatedAt: now.UnixMilli(),
		Reason:    job.reason,
		Egress:    r.cfg.EgressLabel,
		Message:   r.liveAgyMessage(job.reason),
	}
}

func (r *VPSRefresher) liveAgyMessage(reason string) string {
	if reason == "auto_hourly" {
		return fmt.Sprintf("每小时自动巡检：已通过 VPS 美区出口 (%s) 官方 AGY 直刷", r.cfg.EgressLabel)
	}
	return fmt.Sprintf("已通过 VPS 美区出口 (%s) 官方 AGY 直刷", r.cfg.EgressLabel)
}

func defaultRunVPSAgy(ctx context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error) {
	cmd := proc.CommandContext(ctx, bin, "usage", "--output-format", "json")
	pathVal := os.Getenv("PATH")
	if pathVal == "" {
		pathVal = "/usr/local/bin:/usr/bin:/bin"
	}
	env := []string{
		"PATH=" + pathVal,
		"HOME=" + homeDir,
		"XDG_CONFIG_HOME=" + filepath.Join(homeDir, ".config"),
		"XDG_DATA_HOME=" + filepath.Join(homeDir, ".local", "share"),
		"XDG_STATE_HOME=" + filepath.Join(homeDir, ".local", "state"),
		"XDG_CACHE_HOME=" + filepath.Join(homeDir, ".cache"),
		"NO_PROXY=127.0.0.1,localhost,::1",
		"no_proxy=127.0.0.1,localhost,::1",
	}
	if httpProxy != "" {
		env = append(env,
			"HTTP_PROXY="+httpProxy,
			"HTTPS_PROXY="+httpProxy,
			"http_proxy="+httpProxy,
			"https_proxy="+httpProxy,
		)
	}
	allProxy := socksProxy
	if allProxy == "" {
		allProxy = httpProxy
	}
	if allProxy != "" {
		env = append(env,
			"ALL_PROXY="+allProxy,
			"all_proxy="+allProxy,
		)
	}
	// Explicitly omit DBUS_SESSION_BUS_ADDRESS so official agy never touches desktop keyrings.
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		if detail != "" {
			return nil, fmt.Errorf("%w: %s", err, sanitizeRefreshError(detail))
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

func looksUnauthenticated(msg string) bool {
	lower := strings.ToLower(msg)
	for _, needle := range []string{"please sign in", "not signed in", "not logged in", "login required", "unauthenticated", "authentication required", "re-authenticate"} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func sanitizeRefreshError(msg string) string {
	msg = strings.TrimSpace(msg)
	if idx := strings.IndexByte(msg, '\n'); idx >= 0 {
		msg = strings.TrimSpace(msg[:idx])
	}
	lower := strings.ToLower(msg)
	for _, secret := range []string{"access_token", "refresh_token", "id_token", "ya29.", "1//", "bearer "} {
		if strings.Contains(lower, secret) {
			return "凭据或鉴权响应异常"
		}
	}
	if len(msg) > 140 {
		msg = msg[:140] + "…"
	}
	return msg
}

type vpsAgyUsageJSON struct {
	Status  string `json:"status"`
	Command struct {
		Name string `json:"name"`
		Data struct {
			Groups []struct {
				Name    string `json:"name"`
				Buckets []struct {
					ID                string   `json:"id"`
					Name              string   `json:"name"`
					Window            string   `json:"window"`
					RemainingFraction *float64 `json:"remaining_fraction"`
					ResetTime         string   `json:"reset_time"`
					Disabled          bool     `json:"disabled"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

func vpsBucketPoolAndKind(id, group, window, name string) (pool string, isSession bool) {
	lowerID := strings.ToLower(strings.TrimSpace(id))
	switch {
	case strings.Contains(lowerID, "gemini"):
		pool = "Gemini"
	case strings.Contains(lowerID, "3p") || strings.Contains(lowerID, "claude") || strings.Contains(lowerID, "gpt"):
		pool = "Claude & GPT"
	default:
		pool = NormalizePoolName(group)
	}
	win := strings.ToLower(strings.TrimSpace(window))
	lowerName := strings.ToLower(strings.TrimSpace(name))
	switch {
	case win == "5h" || strings.Contains(win, "5 hour") || strings.Contains(lowerID, "5h") || strings.Contains(lowerName, "5 hour"):
		isSession = true
	case win == "weekly" || win == "7d" || strings.Contains(win, "7 day") || strings.Contains(lowerID, "weekly") || strings.Contains(lowerID, "7d"):
		isSession = false
	default:
		isSession = strings.Contains(lowerID, "5h")
	}
	return pool, isSession
}

// ErrNoValidAgyQuotaPools is returned when official `agy usage --output-format json`
// parses cleanly but contains no enabled weekly quota pools with a valid remaining_fraction.
var ErrNoValidAgyQuotaPools = errors.New("agy usage contained no valid weekly quota pools")

// ParseVPSAgyUsageJSON parses official `agy usage --output-format json` stdout
// preserving exact floating-point remaining_fraction precision into QuotaSnapshots.
func ParseVPSAgyUsageJSON(familyName string, raw []byte, readAt time.Time) ([]QuotaSnapshot, error) {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))
	if idx := bytes.IndexByte(trimmed, '{'); idx > 0 {
		trimmed = trimmed[idx:]
	}
	if len(trimmed) == 0 {
		return nil, errors.New("empty agy usage output")
	}
	var payload vpsAgyUsageJSON
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return nil, err
	}
	if !strings.EqualFold(payload.Status, "SUCCESS") && len(payload.Command.Data.Groups) == 0 {
		return nil, errors.New("agy usage did not succeed")
	}
	readMS := readAt.UnixMilli()
	type poolAcc struct {
		hasWeekly    bool
		used         float64
		reset        int64
		sessionUsed  *float64
		sessionReset int64
	}
	byPool := map[string]*poolAcc{}
	getAcc := func(pool string) *poolAcc {
		acc := byPool[pool]
		if acc == nil {
			acc = &poolAcc{}
			byPool[pool] = acc
		}
		return acc
	}
	parseReset := func(s string) int64 {
		s = strings.TrimSpace(s)
		if s == "" {
			return 0
		}
		parsed, err := time.Parse(time.RFC3339, s)
		if err != nil || parsed.Year() <= 1971 {
			return 0
		}
		return parsed.UnixMilli()
	}
	usedFromRemaining := func(rem float64) float64 {
		if math.IsNaN(rem) || math.IsInf(rem, 0) {
			return 0
		}
		rem = math.Max(0, math.Min(1, rem))
		used := (1 - rem) * 100
		// Preserve 0.0001% precision (matching exact float remaining_fraction without IEEE754 tail noise).
		return math.Round(used*10000) / 10000
	}

	for _, grp := range payload.Command.Data.Groups {
		for _, b := range grp.Buckets {
			if b.Disabled || b.RemainingFraction == nil {
				continue
			}
			pool, isSession := vpsBucketPoolAndKind(b.ID, grp.Name, b.Window, b.Name)
			if !validPool(pool) {
				continue
			}
			acc := getAcc(pool)
			used := usedFromRemaining(*b.RemainingFraction)
			resetMS := parseReset(b.ResetTime)
			if isSession {
				v := used
				acc.sessionUsed = &v
				acc.sessionReset = resetMS
			} else {
				acc.hasWeekly = true
				acc.used = used
				acc.reset = resetMS
			}
		}
	}

	out := make([]QuotaSnapshot, 0, len(byPool))
	for _, pool := range []string{"Gemini", "Claude & GPT", "Claude", "GPT"} {
		acc := byPool[pool]
		if acc == nil || !acc.hasWeekly {
			continue
		}
		u := acc.used
		out = append(out, QuotaSnapshot{
			Family:       familyName,
			Pool:         pool,
			Used:         &u,
			Reset:        acc.reset,
			Read:         readMS,
			SessionUsed:  cloneFloat(acc.sessionUsed),
			SessionReset: acc.sessionReset,
			Source:       vpsQuotaSource,
		})
	}
	if len(out) == 0 {
		return nil, ErrNoValidAgyQuotaPools
	}
	return out, nil
}
