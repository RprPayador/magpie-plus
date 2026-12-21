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
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yetone/magpie/internal/proc"
)

const (
	defaultVPSManualCooldown = 3 * time.Minute
	defaultVPSUsageCooldown  = 15 * time.Minute
	defaultVPSStaleAfter     = 30 * time.Minute
	defaultVPSMinJitter      = 8 * time.Second
	defaultVPSMaxJitter      = 12 * time.Second
	defaultVPSExecTimeout    = 25 * time.Second
	defaultVPSEgressLabel    = "egress"
	vpsQuotaSource           = "vps-gcp-agy"
)

// VPSRefresherConfig configures the server-side isolated official `agy usage`
// refresher running on family-host over the US GCP egress loopback proxy.
type VPSRefresherConfig struct {
	AgyBin         string
	HomesDir       string
	HTTPProxy      string
	SocksProxy     string
	EgressLabel    string
	ManualCooldown time.Duration
	UsageCooldown  time.Duration
	StaleAfter     time.Duration
	MinJitter      time.Duration
	MaxJitter      time.Duration
	ExecTimeout    time.Duration
	Now            func() time.Time
	RandInt63n     func(int64) int64
	Sleep          func(context.Context, time.Duration) error
	RunAgy         func(ctx context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error)
}

type vpsRefreshJob struct {
	family   string
	owner    string
	reason   string // "manual", "stale", "behind_usage", "usage_event"
	isManual bool
}

// VPSRefresher executes official isolated `agy usage --output-format json`
// on demand with strict anti-risk guardrails:
//   - Zero idle periodic background polling.
//   - Per-owner cooldown: 3m for manual/page-open refresh, 15m for usage-event catch-up.
//   - Global single-flight lock: at most 1 refresh goroutine runs at any time.
//   - Serial execution with 8-12s random jitter between distinct owners.
//   - Never invokes `agy` when isolated credentials are absent.
type VPSRefresher struct {
	cfg     VPSRefresherConfig
	onDone  func(familyName string, snapshots []QuotaSnapshot, status FamilyRefreshStatus)
	mu      sync.Mutex
	running bool
	idleCh  chan struct{}
	pending map[string]vpsRefreshJob
	order   []string
	active  map[string]string // family -> reason
	lastRun map[string]time.Time
}

// OwnerHomeKey returns the deterministic 16-hex directory name for an owner's
// isolated official agy home directory: sha256(lowercase(email))[:16].
func OwnerHomeKey(email string) string {
	norm := strings.ToLower(strings.TrimSpace(email))
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:8])
}

// VPSLoginCommand returns the PowerShell helper command to authorize an owner
// account inside family-host's isolated agy home directory over US GCP egress.
func VPSLoginCommand(owner string) string {
	return fmt.Sprintf(`.\scripts\family-owner-login -Email %s`, strings.TrimSpace(owner))
}

// NewVPSRefresherFromEnv returns a configured VPSRefresher when both AGY_BIN
// and AGY_HOMES_DIR are set in the environment, or nil otherwise.
func NewVPSRefresherFromEnv(onDone func(string, []QuotaSnapshot, FamilyRefreshStatus)) *VPSRefresher {
	bin := strings.TrimSpace(os.Getenv("AGY_BIN"))
	homes := strings.TrimSpace(os.Getenv("AGY_HOMES_DIR"))
	if bin == "" || homes == "" {
		return nil
	}
	return NewVPSRefresher(VPSRefresherConfig{
		AgyBin:      bin,
		HomesDir:    homes,
		HTTPProxy:   strings.TrimSpace(os.Getenv("AGY_EGRESS_PROXY")),
		SocksProxy:  strings.TrimSpace(os.Getenv("AGY_EGRESS_SOCKS")),
		EgressLabel: strings.TrimSpace(os.Getenv("FAMILY_AGY_EGRESS_LABEL")),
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
		cfg:     cfg,
		onDone:  onDone,
		idleCh:  closed,
		pending: map[string]vpsRefreshJob{},
		active:  map[string]string{},
		lastRun: map[string]time.Time{},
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
// yet completed the one-time isolated official sign-in on family-host.
func (r *VPSRefresher) UnauthenticatedStatus(owner string, existing *FamilyRefreshStatus, now time.Time) FamilyRefreshStatus {
	st := FamilyRefreshStatus{
		Mode:       "unauthenticated",
		UpdatedAt:  now.UnixMilli(),
		NeedsLogin: true,
		Message:    fmt.Sprintf("待 VPS 授权，请运行 %s", VPSLoginCommand(owner)),
		Egress:     r.cfg.EgressLabel,
	}
	if existing != nil && existing.Source != "" && existing.Source != vpsQuotaSource {
		st.Source = existing.Source
		if existing.UpdatedAt > 0 {
			st.UpdatedAt = existing.UpdatedAt
		}
		st.Message = fmt.Sprintf("待 VPS 授权 · 暂用缓存（请运行 %s）", VPSLoginCommand(owner))
	}
	return st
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
	if last, ok := r.lastRun[normOwner]; ok && !last.IsZero() {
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
			if existing != nil && existing.Mode != "" {
				st.Mode = existing.Mode
				if existing.Source != "" {
					st.Source = existing.Source
				}
				if existing.UpdatedAt > 0 {
					st.UpdatedAt = existing.UpdatedAt
				}
				st.Message = existing.Message
			}
			return st, true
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
	}
	if existing != nil && existing.Source != "" {
		st.Source = existing.Source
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
	if reason == "usage_event" {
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
		}
		return r.refreshingStatus(existing, job.reason, now), false
	}

	if last, ok := r.lastRun[normOwner]; ok && !last.IsZero() {
		until := last.Add(cooldown)
		if now.Before(until) {
			remSec := int64(math.Ceil(until.Sub(now).Seconds()))
			if remSec < 1 {
				remSec = 1
			}
			mode := "cooldown"
			src := vpsQuotaSource
			updatedAt := last.UnixMilli()
			if existing != nil {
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
				Cooldown:      true,
				CooldownUntil: until.UnixMilli(),
				Reason:        reason,
				Egress:        r.cfg.EgressLabel,
				Message:       fmt.Sprintf("防风控冷却中（剩余 %ds），已展示最新读数", remSec),
			}, false
		}
	}

	r.pending[familyName] = vpsRefreshJob{
		family:   familyName,
		owner:    normOwner,
		reason:   reason,
		isManual: isManual,
	}
	r.order = append(r.order, familyName)
	if !r.running {
		r.running = true
		r.idleCh = make(chan struct{})
		go r.drain()
	}
	return r.refreshingStatus(existing, reason, now), true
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
		if len(r.order) == 0 {
			r.running = false
			clear(r.active)
			close(r.idleCh)
			r.mu.Unlock()
			return
		}
		fam := r.order[0]
		r.order = r.order[1:]
		job, ok := r.pending[fam]
		if !ok {
			r.mu.Unlock()
			continue
		}
		delete(r.pending, fam)
		r.active[fam] = job.reason
		r.mu.Unlock()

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
			r.mu.Lock()
			r.lastRun[job.owner] = attemptAt
			r.mu.Unlock()

			snaps, status = r.executeOne(job)
			passResults[job.owner] = struct {
				snaps  []QuotaSnapshot
				status FamilyRefreshStatus
			}{snaps: snaps, status: status}
		}

		r.mu.Lock()
		delete(r.active, fam)
		r.mu.Unlock()

		if r.onDone != nil {
			r.onDone(job.family, snaps, status)
		}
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
			Egress:    r.cfg.EgressLabel,
			Message:   "VPS 官方额度解析失败：" + sanitizeRefreshError(parseErr.Error()),
		}
	}
	return snaps, FamilyRefreshStatus{
		Mode:      "live-agy",
		Source:    vpsQuotaSource,
		UpdatedAt: now.UnixMilli(),
		Egress:    r.cfg.EgressLabel,
		Message:   fmt.Sprintf("已通过 VPS 美区出口 (%s) 官方 AGY 直刷", r.cfg.EgressLabel),
	}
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
	usedFromRemaining := func(remPtr *float64) float64 {
		if remPtr == nil {
			return 100
		}
		rem := *remPtr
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
			if b.Disabled {
				continue
			}
			pool, isSession := vpsBucketPoolAndKind(b.ID, grp.Name, b.Window, b.Name)
			if !validPool(pool) {
				continue
			}
			acc := getAcc(pool)
			used := usedFromRemaining(b.RemainingFraction)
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
		return nil, errors.New("agy usage contained no valid weekly quota pools")
	}
	return out, nil
}
