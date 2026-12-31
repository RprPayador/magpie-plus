package family

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yetone/magpie/internal/filelock"
	"github.com/yetone/magpie/internal/steady"
)

type Term struct {
	Start    string `json:"start"`
	StartAt  int64  `json:"startAt,omitempty"`
	End      string `json:"end"`
	Fen      int64  `json:"fen"`
	Product  string `json:"product,omitempty"`
	CostFen  int64  `json:"costFen,omitempty"`
	Currency string `json:"currency,omitempty"`
	PaidAt   string `json:"paidAt,omitempty"`
	Status   string `json:"status,omitempty"`
	Note     string `json:"note,omitempty"`
}

type Customer struct {
	Email                string  `json:"email"`
	Salutation           string  `json:"salutation,omitempty"`
	Contact              string  `json:"contact,omitempty"`
	Source               string  `json:"source"`
	Intent               string  `json:"intent"`
	Note                 string  `json:"note"`
	Terms                []Term  `json:"terms"`
	Family               string  `json:"family,omitempty"`
	Alias                string  `json:"alias,omitempty"`
	ViewOnly             bool    `json:"viewOnly,omitempty"`
	AutoUpgrade          *bool   `json:"autoUpgrade,omitempty"`
	Membership           string  `json:"membership,omitempty"`
	QuotaLimitX          float64 `json:"quotaLimitX,omitempty"`
	QuotaLimitPct        float64 `json:"quotaLimitPct,omitempty"`
	CycleQuotaLimitX     float64 `json:"cycleQuotaLimitX,omitempty"`
	CycleQuotaLimitPct   float64 `json:"cycleQuotaLimitPct,omitempty"`
	CycleQuotaLimitUntil int64   `json:"cycleQuotaLimitUntil,omitempty"`
	UsageSince           int64   `json:"usageSince,omitempty"`
}

func (customer Customer) person() memberSpec {
	orderStartMS, orderStartExact := earliestValidOrderStart(customer.Terms)
	return memberSpec{
		Name:                 customer.Email,
		Alias:                customer.Alias,
		ViewOnly:             customer.ViewOnly,
		AutoUpgrade:          cloneBoolPtr(customer.AutoUpgrade),
		Membership:           customer.Membership,
		QuotaLimitX:          customer.QuotaLimitX,
		QuotaLimitPct:        customer.QuotaLimitPct,
		CycleQuotaLimitX:     customer.CycleQuotaLimitX,
		CycleQuotaLimitPct:   customer.CycleQuotaLimitPct,
		CycleQuotaLimitUntil: customer.CycleQuotaLimitUntil,
		UsageSince:           customer.UsageSince,
		OrderStartMS:         orderStartMS,
		OrderStartExact:      orderStartExact,
	}
}

type AdminRequest struct {
	Action               string                         `json:"action"`
	Name                 string                         `json:"name,omitempty"`
	Revision             int                            `json:"revision"`
	Email                string                         `json:"email,omitempty"`
	Salutation           *string                        `json:"salutation,omitempty"`
	Contact              *string                        `json:"contact,omitempty"`
	OrderStart           string                         `json:"orderStart,omitempty"`
	LedgerOnly           bool                           `json:"ledgerOnly,omitempty"`
	Source               string                         `json:"source,omitempty"`
	Intent               string                         `json:"intent,omitempty"`
	Note                 string                         `json:"note,omitempty"`
	Term                 Term                           `json:"term"`
	Family               *string                        `json:"family,omitempty"`
	Alias                *string                        `json:"alias,omitempty"`
	ViewOnly             *bool                          `json:"viewOnly,omitempty"`
	History              bool                           `json:"history,omitempty"`
	TTL                  string                         `json:"ttl,omitempty"`
	TTLMinutes           int                            `json:"ttlMinutes,omitempty"`
	MaxUses              int                            `json:"maxUses,omitempty"`
	Mode                 string                         `json:"mode,omitempty"`
	ReplaceExisting      bool                           `json:"replaceExisting,omitempty"`
	DeviceID             string                         `json:"deviceId,omitempty"`
	DeviceLabel          string                         `json:"deviceLabel,omitempty"`
	AllowNativeRemote    bool                           `json:"allowNativeRemote,omitempty"`
	IntervalSeconds      int                            `json:"intervalSeconds,omitempty"`
	AutoUpgrade          *bool                          `json:"autoUpgrade,omitempty"`
	ClearAutoUpgrade     bool                           `json:"clearAutoUpgrade,omitempty"`
	Client               string                         `json:"client,omitempty"`
	Version              string                         `json:"version,omitempty"`
	Selections           map[string]string              `json:"selections,omitempty"`
	Pool                 string                         `json:"pool,omitempty"`
	CapacityX            *float64                       `json:"capacityX,omitempty"`
	QuotaLimitX          *float64                       `json:"quotaLimitX,omitempty"`
	QuotaLimitPct        *float64                       `json:"quotaLimitPct,omitempty"`
	CycleOnly            bool                           `json:"cycleOnly,omitempty"`
	CycleQuotaLimitUntil *int64                         `json:"cycleQuotaLimitUntil,omitempty"`
	UsageSince           *int64                         `json:"usageSince,omitempty"`
	StartAt              *int64                         `json:"startAt,omitempty"`
	OwnerEmail           *string                        `json:"ownerEmail,omitempty"`
	QuotaSnapshots       []QuotaSnapshot                `json:"quotaSnapshots,omitempty"`
	RefreshStatuses      map[string]FamilyRefreshStatus `json:"refreshStatuses,omitempty"`
}

type directory struct {
	Name       string                        `json:"name"`
	Revision   int                           `json:"revision"`
	Customers  []Customer                    `json:"customers"`
	Families   []string                      `json:"families"`
	Owners     map[string]string             `json:"owners,omitempty"`
	Capacities map[string]map[string]float64 `json:"capacities,omitempty"`
}

func cloneCapacities(src map[string]map[string]float64) map[string]map[string]float64 {
	if len(src) == 0 {
		return nil
	}
	copied := make(map[string]map[string]float64, len(src))
	for fam, pools := range src {
		copied[fam] = maps.Clone(pools)
	}
	return copied
}

func cloneDirectory(book directory) directory {
	copied := directory{
		Name:     book.Name,
		Revision: book.Revision,
		Families: slices.Clone(book.Families),
	}
	if book.Customers != nil {
		copied.Customers = make([]Customer, len(book.Customers))
		for i, c := range book.Customers {
			c.Terms = slices.Clone(c.Terms)
			c.AutoUpgrade = cloneBoolPtr(c.AutoUpgrade)
			copied.Customers[i] = c
		}
	}
	if len(book.Owners) > 0 {
		copied.Owners = maps.Clone(book.Owners)
	}
	copied.Capacities = cloneCapacities(book.Capacities)
	return copied
}

type AdminDeviceStatus struct {
	DeviceID                 string   `json:"deviceId"`
	Label                    string   `json:"label,omitempty"`
	State                    string   `json:"state"`
	IssuedAt                 int64    `json:"issuedAt,omitempty"`
	RedeemedAt               int64    `json:"redeemedAt,omitempty"`
	ExpiresAt                int64    `json:"expiresAt,omitempty"`
	MaxUses                  int      `json:"maxUses,omitempty"`
	Uses                     *int     `json:"uses,omitempty"`
	RemainingUses            *int     `json:"remainingUses,omitempty"`
	Until                    int64    `json:"until,omitempty"`
	Client                   string   `json:"client,omitempty"`
	Version                  string   `json:"version,omitempty"`
	ClientState              string   `json:"clientState,omitempty"`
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

type AdminResult struct {
	directory
	Invite               string                         `json:"invite,omitempty"`
	ExpiresAt            int64                          `json:"expiresAt,omitempty"`
	TTLMinutes           int                            `json:"ttlMinutes,omitempty"`
	MaxUses              int                            `json:"maxUses,omitempty"`
	DeviceID             string                         `json:"deviceId,omitempty"`
	DeviceLabel          string                         `json:"deviceLabel,omitempty"`
	Mode                 string                         `json:"mode,omitempty"`
	ActiveDeviceCount    int                            `json:"activeDeviceCount,omitempty"`
	AllowNativeRemote    bool                           `json:"allowNativeRemote,omitempty"`
	Access               map[string]string              `json:"access"`
	Until                map[string]int64               `json:"until"`
	EffectiveUsageSince  map[string]int64               `json:"effectiveUsageSince,omitempty"`
	EffectiveAutoUpgrade map[string]bool                `json:"effectiveAutoUpgrade,omitempty"`
	Policy               PolicyStatus                   `json:"policy"`
	Clients              map[string]ClientStatus        `json:"clients"`
	Devices              map[string][]AdminDeviceStatus `json:"devices,omitempty"`
	RefreshRequestedAt   int64                          `json:"refreshRequestedAt,omitempty"`
	RefreshCompletedAt   int64                          `json:"refreshCompletedAt,omitempty"`
	RefreshStatuses      map[string]FamilyRefreshStatus `json:"refreshStatuses,omitempty"`
	ServerTimeMs         int64                          `json:"serverTimeMs,omitempty"`
}

type AdminReports struct {
	Reports            []Report                       `json:"reports"`
	Revision           int                            `json:"revision,omitempty"`
	RefreshRequestedAt int64                          `json:"refreshRequestedAt,omitempty"`
	RefreshCompletedAt int64                          `json:"refreshCompletedAt,omitempty"`
	RefreshStatuses    map[string]FamilyRefreshStatus `json:"refreshStatuses,omitempty"`
	ServerTimeMs       int64                          `json:"serverTimeMs,omitempty"`
}

// Managed coordinates directory mutations, Server reloads, and admin/agent endpoints.
// Lock hierarchy:
//   - Managed.mu must always be acquired strictly before quotaStateMu, access.json.lock, ledgerMu, or VPSRefresher.mu.
//   - Managed.mu must never be acquired while holding quotaStateMu, access.json.lock, ledgerMu, or VPSRefresher.mu.
//   - quotaStateMu serializes quota_refresh.json read-modify-write I/O without holding Managed.mu during background callbacks.
//   - ledgerMu is shared across all Server instances built by this Managed to serialize
//     in-flight ledger writes with reloads and scrubMemberUsageSince.
type Managed struct {
	mu               sync.RWMutex
	quotaStateMu     sync.Mutex
	lastDoneSeq      map[string]uint64 // guarded by quotaStateMu
	dir, key         string
	book             directory
	service          *Server
	ledgerMu         *sync.RWMutex
	clock            atomic.Pointer[func() time.Time]
	refresher        *VPSRefresher
	limiter          *rateLimiter
	challenges       *challengeStore
	releasePublicKey atomic.Pointer[string]
	idempotency      map[string]agentIdempotencyRecord
	idempLoaded      bool
}

const adminMediaType = "application/vnd.magpie.family-admin+json"
const auditMediaType = "application/vnd.magpie.family-audit+json"

func readOrCreateAdminKey(path string) ([]byte, error) {
	unlock, held := filelock.Lock(path+".lock", filelock.Wait)
	if !held {
		return nil, errUnavailable
	}
	defer unlock()
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key = []byte(randomKey())
		err = steady.WriteFile(path, key, 0600)
	}
	return key, err
}

func NewManaged(dir string) (*Managed, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	key, err := readOrCreateAdminKey(filepath.Join(dir, "admin.key"))
	if err != nil {
		return nil, err
	}
	defaultClock := time.Now
	manager := &Managed{
		dir:        dir,
		key:        strings.TrimSpace(string(key)),
		book:       directory{Families: []string{}},
		ledgerMu:   &sync.RWMutex{},
		limiter:    newRateLimiter(),
		challenges: newChallengeStore(),
	}
	manager.clock.Store(&defaultClock)
	manager.refresher = NewVPSRefresherFromEnv(manager.onVPSRefreshDone)
	if manager.refresher != nil {
		manager.refresher.onAttempt = manager.onVPSRefreshAttempt
		if manager.refresher.cfg.OnQueued == nil {
			manager.refresher.cfg.OnQueued = manager.onVPSRefreshQueued
		}
		if state, stateErr := readQuotaRefreshState(dir); stateErr == nil {
			manager.refresher.HydrateLastRun(state.OwnerLastRun)
		}
	}
	if !validHex(manager.key, 64) {
		return nil, ErrDenied
	}
	raw, err := os.ReadFile(filepath.Join(dir, "customers.json"))
	if errors.Is(err, os.ErrNotExist) {
		return manager, nil
	}
	if err != nil {
		return nil, errUnavailable
	}
	var stored directory
	if decodeForwardCompat(raw, &stored) != nil {
		return nil, errUnavailable
	}
	if stored.Families == nil {
		stored.Families = []string{}
		if !validName(stored.Name) {
			return nil, errUnavailable
		}
		stored.Families = append(stored.Families, stored.Name)
		for index := range stored.Customers {
			stored.Customers[index].Family = stored.Name
		}
	}
	manager.book = stored
	manager.service, err = manager.build(manager.book)
	return manager, err
}

func viewerKey(key string) string { return digest("family-view:" + key) }

func (manager *Managed) build(book directory) (*Server, error) {
	groups := make(map[string]*group, len(book.Families))
	for _, name := range book.Families {
		if !validName(name) || strings.ContainsRune(name, '@') || groups[name] != nil {
			return nil, ErrDenied
		}
		groups[name] = &group{Name: name, Owner: book.Owners[name]}
	}
	if book.Name != "" && groups[book.Name] == nil || len(groups) > 64 {
		return nil, ErrDenied
	}
	if first := groups[book.Name]; first != nil {
		first.Viewers = []string{digest(viewerKey(manager.key))}
	}
	var configured []group
	for _, customer := range book.Customers {
		if len(customer.Terms) == 0 || identityTag("validate", customer.Email) == "" {
			return nil, ErrDenied
		}
		if customer.Family != "" {
			current := groups[customer.Family]
			if current == nil {
				return nil, ErrDenied
			}
			current.Members = append(current.Members, customer.person())
		}
	}
	for _, current := range groups {
		if len(current.Members) != 0 {
			configured = append(configured, *current)
		}
	}
	if len(configured) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(configured)
	if err != nil {
		return nil, err
	}
	service, err := NewServer(raw, manager.dir)
	if err != nil {
		return nil, err
	}
	if manager.ledgerMu == nil {
		manager.ledgerMu = &sync.RWMutex{}
	}
	service.mu = manager.ledgerMu
	service.capacities = cloneCapacities(book.Capacities)
	service.onUsageSaved = manager.onUsageSaved
	service.agentHandler = manager.serveAgent
	if manager.limiter != nil {
		service.limiter = manager.limiter
	}
	if manager.challenges != nil {
		service.challenges = manager.challenges
	}
	if manager.service != nil && manager.service.Now != nil {
		prevNowPtr := reflect.ValueOf(manager.service.Now).Pointer()
		if prevNowPtr != reflect.ValueOf(time.Now).Pointer() &&
			prevNowPtr != reflect.ValueOf(manager.now).Pointer() {
			clockFn := manager.service.Now
			manager.clock.Store(&clockFn)
		}
	}
	service.Now = manager.now
	service.releasePublicKey = &manager.releasePublicKey
	return service, nil
}

// SetReleasePublicKey overrides the Ed25519 release public key used to verify
// updates/agy/*.json descriptors and client manifests (used in unit tests).
func (manager *Managed) SetReleasePublicKey(hexKey string) {
	trimmed := strings.TrimSpace(hexKey)
	if trimmed == "" {
		manager.releasePublicKey.Store(nil)
		return
	}
	manager.releasePublicKey.Store(&trimmed)
}

// SetVPSRefresher attaches or replaces the server-side VPS isolated AGY
// refresher (primarily used by unit tests to inject deterministic configs).
func (manager *Managed) SetVPSRefresher(refresher *VPSRefresher) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if refresher != nil {
		if refresher.onDone == nil {
			refresher.onDone = manager.onVPSRefreshDone
		}
		if refresher.onAttempt == nil {
			refresher.onAttempt = manager.onVPSRefreshAttempt
		}
		if state, err := readQuotaRefreshState(manager.dir); err == nil {
			refresher.HydrateLastRun(state.OwnerLastRun)
		}
	}
	if refresher != nil && refresher.cfg.OnQueued == nil {
		refresher.cfg.OnQueued = manager.onVPSRefreshQueued
	}
	manager.quotaStateMu.Lock()
	manager.lastDoneSeq = nil
	manager.quotaStateMu.Unlock()
	manager.refresher = refresher
}

// StartAutoRefresh launches the cancellable background hourly lazy VPS official
// quota refresh loop when a VPS refresher is configured on this Managed instance.
func (manager *Managed) StartAutoRefresh(ctx context.Context) bool {
	manager.mu.RLock()
	refresher := manager.refresher
	manager.mu.RUnlock()
	if refresher == nil {
		return false
	}
	return refresher.StartAutoRefresh(ctx, manager.collectAutoRefreshCandidates)
}

// RunAutoRefreshSweep runs a single lazy hourly refresh evaluation immediately.
func (manager *Managed) RunAutoRefreshSweep() VPSAutoRefreshSweepStats {
	manager.mu.RLock()
	refresher := manager.refresher
	manager.mu.RUnlock()
	if refresher == nil {
		return VPSAutoRefreshSweepStats{}
	}
	return refresher.RunAutoRefreshSweep(manager.collectAutoRefreshCandidates())
}

// WaitAutoRefreshStopped waits until the background auto-refresh goroutine exits.
func (manager *Managed) WaitAutoRefreshStopped(ctx context.Context) error {
	manager.mu.RLock()
	refresher := manager.refresher
	manager.mu.RUnlock()
	if refresher == nil {
		return nil
	}
	return refresher.WaitAutoRefreshStopped(ctx)
}

func (manager *Managed) autoRefreshInfo() VPSAutoRefreshInfo {
	manager.mu.RLock()
	refresher := manager.refresher
	manager.mu.RUnlock()
	return refresher.AutoRefreshInfo()
}

func (manager *Managed) collectAutoRefreshCandidates() []VPSAutoRefreshCandidate {
	manager.mu.RLock()
	book := cloneDirectory(manager.book)
	service := manager.service
	dir := manager.dir
	manager.mu.RUnlock()

	snaps, snapErr := readQuotaSnapshots(dir)
	if snapErr != nil {
		snaps = quotaSnapshotStore{}
	}
	refreshState, refreshErr := readQuotaRefreshState(dir)
	if refreshErr != nil {
		refreshState = quotaRefreshState{}
	}

	customerCount := make(map[string]int, len(book.Families))
	for _, c := range book.Customers {
		if c.Family != "" {
			customerCount[c.Family]++
		}
	}

	candidates := make([]VPSAutoRefreshCandidate, 0, len(book.Families))
	for _, fam := range book.Families {
		owner := strings.ToLower(strings.TrimSpace(book.Owners[fam]))
		if owner == "" {
			continue
		}
		hasActiveOrPaid := customerCount[fam] > 0
		if !hasActiveOrPaid && service != nil && service.groups[fam] != nil && len(service.groups[fam].Members) > 0 {
			hasActiveOrPaid = true
		}
		var lastLiveMS int64
		for _, s := range snaps[fam] {
			if (s.Source == vpsQuotaSource || s.Source == "agy-live") && s.Read > lastLiveMS {
				lastLiveMS = s.Read
			}
		}
		var existingPtr *FamilyRefreshStatus
		if st, ok := refreshState.Families[fam]; ok {
			copied := st
			existingPtr = &copied
		}
		candidates = append(candidates, VPSAutoRefreshCandidate{
			Family:           fam,
			Owner:            owner,
			HasActiveOrPaid:  hasActiveOrPaid,
			LastLiveReadAtMS: lastLiveMS,
			ExistingStatus:   existingPtr,
		})
	}
	return candidates
}

// SetNow configures the clock source used by Managed and its current/future
// Server instances without racing concurrent readers.
func (manager *Managed) SetNow(fn func() time.Time) {
	if fn == nil {
		fn = time.Now
	}
	manager.clock.Store(&fn)
}

func (manager *Managed) now() time.Time {
	if fnPtr := manager.clock.Load(); fnPtr != nil && *fnPtr != nil {
		return (*fnPtr)()
	}
	return time.Now()
}

func (manager *Managed) logfLocked() func(string, ...any) {
	if manager != nil && manager.refresher != nil && manager.refresher.cfg.Logf != nil {
		return manager.refresher.cfg.Logf
	}
	return log.Printf
}

func (manager *Managed) logQuotaStateError(logf func(string, ...any), op string, err error) {
	if err == nil {
		return
	}
	if logf != nil {
		logf("family-usage: %s: %v", op, err)
		return
	}
	log.Printf("family-usage: %s: %v", op, err)
}

func (manager *Managed) onVPSRefreshAttempt(owner string, attemptAt time.Time) {
	if strings.TrimSpace(owner) == "" || attemptAt.IsZero() {
		return
	}
	manager.mu.RLock()
	dir := manager.dir
	var logf func(string, ...any)
	if manager.refresher != nil {
		logf = manager.refresher.cfg.Logf
	}
	manager.mu.RUnlock()

	manager.quotaStateMu.Lock()
	defer manager.quotaStateMu.Unlock()
	state, err := readQuotaRefreshState(dir)
	if err != nil {
		state = quotaRefreshState{}
	}
	if updateOwnerLastRun(&state, owner, attemptAt.UnixMilli()) {
		if writeErr := writeQuotaRefreshState(dir, state); writeErr != nil {
			manager.logQuotaStateError(logf, "persist vps refresh attempt failed", writeErr)
		}
	}
}

func (manager *Managed) onVPSRefreshQueued(familyName string, status FamilyRefreshStatus, requestedAtMS int64) {
	_, _ = manager.onVPSRefreshQueuedStatus(familyName, status, requestedAtMS)
}

func (manager *Managed) onVPSRefreshQueuedStatus(familyName string, status FamilyRefreshStatus, requestedAtMS int64) (FamilyRefreshStatus, bool) {
	manager.mu.RLock()
	hasFamily := slices.Contains(manager.book.Families, familyName)
	dir := manager.dir
	var logf func(string, ...any)
	if manager.refresher != nil {
		logf = manager.refresher.cfg.Logf
	}
	manager.mu.RUnlock()
	if !hasFamily {
		return status, false
	}
	if requestedAtMS <= 0 {
		requestedAtMS = manager.now().UnixMilli()
	}
	seq := status.refreshSeq
	manager.quotaStateMu.Lock()
	defer manager.quotaStateMu.Unlock()
	state, err := readQuotaRefreshState(dir)
	if err != nil {
		state = quotaRefreshState{}
	}
	if state.Families == nil {
		state.Families = map[string]FamilyRefreshStatus{}
	}
	prev := state.Families[familyName]
	// Guard against out-of-order queued callbacks arriving after a fast drain
	// completion (shared-owner passResults hit, missing creds, or same-ms finish).
	// When a monotonic refreshSeq is present (seq > 0), sequence order is
	// authoritative; timestamp fallback only applies when seq == 0.
	if (seq > 0 && manager.lastDoneSeq[familyName] >= seq) ||
		(seq == 0 && prev.CompletedAt >= requestedAtMS && !prev.Refreshing && prev.Mode != "refreshing") {
		return prev, true
	}
	next := prev
	if norm, ok := normalizeRefreshStatus(status); ok {
		next = norm
		if next.CompletedAt == 0 {
			next.CompletedAt = prev.CompletedAt
		}
	}
	next.RequestedAt = requestedAtMS
	state.Families[familyName] = next
	if requestedAtMS > state.RequestedAt {
		state.RequestedAt = requestedAtMS
	}
	if writeErr := writeQuotaRefreshState(dir, state); writeErr != nil {
		manager.logQuotaStateError(logf, "persist vps refresh queued state failed", writeErr)
	}
	return next, false
}

func (manager *Managed) onVPSRefreshDone(familyName string, snaps []QuotaSnapshot, status FamilyRefreshStatus) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if !slices.Contains(manager.book.Families, familyName) {
		return
	}
	logf := manager.logfLocked()
	if len(snaps) > 0 {
		normalized := make([]QuotaSnapshot, 0, len(snaps))
		for _, rawSnap := range snaps {
			if norm, ok := rawSnap.normalize(); ok {
				normalized = append(normalized, norm)
			}
		}
		if len(normalized) > 0 {
			store, err := readQuotaSnapshots(manager.dir)
			if err != nil {
				manager.logQuotaStateError(logf, fmt.Sprintf("read quota snapshots for family %s failed", familyName), err)
			} else {
				store = mergeQuotaSnapshots(store, normalized)
				if err := writeQuotaSnapshots(manager.dir, store); err != nil {
					manager.logQuotaStateError(logf, fmt.Sprintf("write quota snapshots for family %s failed", familyName), err)
				}
			}
			for _, snap := range normalized {
				if err := recordOfficialQuota(manager.dir, snap); err != nil {
					manager.logQuotaStateError(logf, fmt.Sprintf("record official quota history for %s/%s failed", snap.Family, snap.Pool), err)
				}
			}
		}
	}
	now := manager.now()
	if manager.service != nil && manager.service.Now != nil {
		now = manager.service.Now()
	}
	nowMS := now.UnixMilli()
	seq := status.refreshSeq
	manager.quotaStateMu.Lock()
	defer manager.quotaStateMu.Unlock()
	if seq > 0 {
		if manager.lastDoneSeq == nil {
			manager.lastDoneSeq = map[string]uint64{}
		}
		if seq > manager.lastDoneSeq[familyName] {
			manager.lastDoneSeq[familyName] = seq
		}
	}
	state, err := readQuotaRefreshState(manager.dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			manager.logQuotaStateError(logf, fmt.Sprintf("read quota refresh state for family %s failed", familyName), err)
		}
		state = quotaRefreshState{}
	}
	if state.Families == nil {
		state.Families = map[string]FamilyRefreshStatus{}
	}
	prev := state.Families[familyName]
	if norm, ok := normalizeRefreshStatus(status); ok {
		if norm.UpdatedAt == 0 {
			norm.UpdatedAt = nowMS
		}
		if norm.RequestedAt == 0 {
			norm.RequestedAt = prev.RequestedAt
		}
		completedAt := nowMS
		if prev.CompletedAt > completedAt {
			completedAt = prev.CompletedAt
		}
		if norm.CompletedAt > completedAt {
			completedAt = norm.CompletedAt
		}
		norm.CompletedAt = completedAt
		state.Families[familyName] = norm
	}
	if owner := strings.ToLower(strings.TrimSpace(manager.book.Owners[familyName])); owner != "" {
		var runMS int64
		if status.UpdatedAt > runMS {
			runMS = status.UpdatedAt
		}
		for _, snap := range snaps {
			if snap.Read > runMS {
				runMS = snap.Read
			}
		}
		if runMS == 0 {
			runMS = nowMS
		}
		updateOwnerLastRun(&state, owner, runMS)
	}
	if nowMS > state.CompletedAt {
		state.CompletedAt = nowMS
	}
	if famCompleted := state.Families[familyName].CompletedAt; famCompleted > state.CompletedAt {
		state.CompletedAt = famCompleted
	}
	if writeErr := writeQuotaRefreshState(manager.dir, state); writeErr != nil {
		manager.logQuotaStateError(logf, fmt.Sprintf("persist vps refresh completion for family %s failed", familyName), writeErr)
	}
}

func (manager *Managed) onUsageSaved(familyName string, deltaUSD float64, lastUsageMS int64) {
	if deltaUSD <= 0 {
		return
	}
	manager.mu.RLock()
	refresher := manager.refresher
	service := manager.service
	owner := strings.ToLower(strings.TrimSpace(manager.book.Owners[familyName]))
	snaps, snapErr := readQuotaSnapshots(manager.dir)
	rState, rErr := readQuotaRefreshState(manager.dir)
	manager.mu.RUnlock()

	if refresher == nil || owner == "" || !refresher.HasCredentials(owner) {
		return
	}
	var latestQuotaReadMS int64
	if snapErr == nil {
		for _, s := range snaps[familyName] {
			if s.Read > latestQuotaReadMS {
				latestQuotaReadMS = s.Read
			}
		}
	}
	if lastUsageMS > 0 && latestQuotaReadMS > 0 && lastUsageMS <= latestQuotaReadMS {
		return
	}
	var existing *FamilyRefreshStatus
	if rErr == nil {
		if st, ok := rState.Families[familyName]; ok {
			copied := st
			existing = &copied
		}
	}
	if st, queued := refresher.Enqueue(familyName, owner, "usage_event", existing); queued {
		now := manager.now()
		if service != nil && service.Now != nil {
			now = service.Now()
		}
		manager.onVPSRefreshQueued(familyName, st, now.UnixMilli())
	}
}

func (manager *Managed) serveReports(rw http.ResponseWriter, req *http.Request) {
	rw.Header().Set("Cache-Control", "no-store")
	if !requireDirectLoopback(req) {
		rw.WriteHeader(http.StatusForbidden)
		return
	}
	nowRL := manager.now()
	clientIP := clientIPFromRequest(req)
	if manager.limiter != nil && manager.limiter.isBlocked("admin-auth", clientIP, adminAuthFailLimitPerMin, nowRL) {
		writeRateLimited(rw)
		return
	}
	if req.Method != http.MethodGet || req.URL.RawQuery != "" || req.URL.ForceQuery ||
		len(req.Header.Values("Origin")) != 0 {
		rw.WriteHeader(http.StatusForbidden)
		return
	}
	if len(req.Header.Values("Authorization")) != 1 ||
		!hmac.Equal([]byte(req.Header.Get("Authorization")), []byte("Bearer "+manager.key)) {
		if manager.limiter != nil {
			manager.limiter.recordFailure("admin-auth", clientIP, nowRL)
		}
		rw.WriteHeader(http.StatusForbidden)
		return
	}
	manager.mu.RLock()
	book, service := cloneDirectory(manager.book), manager.service
	snapshots, snapErr := readQuotaSnapshots(manager.dir)
	refreshState, refreshErr := readQuotaRefreshState(manager.dir)
	manager.mu.RUnlock()
	if snapErr != nil {
		snapshots = quotaSnapshotStore{}
	}
	if refreshErr != nil {
		refreshState = quotaRefreshState{}
	}
	now := manager.now()
	if service != nil {
		now = service.Now()
	}
	result := AdminReports{
		Reports:      make([]Report, 0, len(book.Families)),
		ServerTimeMs: now.UnixMilli(),
	}
	withAudit := req.Header.Get("Accept") == auditMediaType
	var inputs []QuotaInput
	var targets []*Pool
	var interval int
	var policy storedPolicy
	var hasPolicy bool
	var records map[string]authorization
	if withAudit {
		result.Revision = book.Revision
		result.RefreshRequestedAt = refreshState.RequestedAt
		result.RefreshCompletedAt = refreshState.CompletedAt
		policySrv := service
		if policySrv == nil {
			policySrv = &Server{dir: manager.dir}
		}
		if p, err := policySrv.readPolicy(); err == nil {
			policy = p
			interval = p.IntervalSeconds
			hasPolicy = true
		}
	}
	if service != nil {
		if loaded, unlock, err := service.lockAccess(); err == nil {
			records = make(map[string]authorization, len(loaded))
			for k, v := range loaded {
				records[k] = v
			}
			unlock()
		}
	}
	for _, name := range book.Families {
		report := Report{Basis: Basis, Group: name, Owner: book.Owners[name], Now: now.UnixMilli(), Pools: []Pool{}, Setup: "members"}
		if service != nil && service.groups[name] != nil {
			var err error
			report, err = service.report(service.groups[name], now)
			if err != nil {
				rw.WriteHeader(http.StatusInternalServerError)
				return
			}
			report.Owner = book.Owners[name]
		}
		fuseQuotaSnapshots(&report, book, snapshots[name])
		if withAudit {
			enrichAdminReport(&report, book, records, policy, hasPolicy, refreshState, now)
		}
		result.Reports = append(result.Reports, report)
	}
	for rIdx := range result.Reports {
		report := &result.Reports[rIdx]
		joinAt := extractMemberJoinTimes(report.Group, book, records)
		for index := range report.Pools {
			pool := &report.Pools[index]
			pool.memberJoinAt = joinAt
			if pool.ownerEmail == "" {
				pool.ownerEmail = book.Owners[report.Group]
			}
		}
	}
	if withAudit {
		for rIdx := range result.Reports {
			report := &result.Reports[rIdx]
			for index := range report.Pools {
				pool := &report.Pools[index]
				if pool.QuotaOnly {
					applyQuotaOnlyEarlyReset(manager.dir, report.Group, pool)
					if capVal := book.Capacities[report.Group][pool.Name]; capVal > 0 {
						c := capVal
						pool.Audit = &QuotaAudit{CapacityX: &c, Status: "limited"}
					}
					pool.Observations = mergeOfficialQuotaObservations(manager.dir, report.Group, pool, nil)
					continue
				}
				if service != nil && service.groups[report.Group] != nil {
					service.populatePoolAlignment(report.Group, pool)
					qIn := service.quotaInput(report.Group, pool, book.Capacities[report.Group][pool.Name], interval)
					obs := mergeOfficialQuotaObservationsWithJoin(manager.dir, report.Group, pool, quotaObservations(qIn), pool.memberJoinAt, pool.ownerEmail)
					pool.Observations = obs
					annotateActiveReserveFiltered(manager.dir, report.Group, pool, pool.memberJoinAt, pool.ownerEmail)
					qIn.Observations = obs
					qIn.reserve = pool.reserve
					qIn.Owner = pool.ownerEmail
					qIn.MemberJoinAt = pool.memberJoinAt
					inputs = append(inputs, qIn)
					targets = append(targets, pool)
				}
			}
		}
	}
	if len(inputs) > 0 {
		audits := analyzeQuota(inputs)
		for index, pool := range targets {
			pool.Audit = &audits[index]
		}
	}
	if withAudit {
		result.RefreshStatuses = map[string]FamilyRefreshStatus{}
		manager.mu.RLock()
		refresher := manager.refresher
		manager.mu.RUnlock()
		for rIdx := range result.Reports {
			report := &result.Reports[rIdx]
			for index := range report.Pools {
				if service != nil {
					service.enrichMemberMetrics(report.Group, &report.Pools[index])
				} else {
					(*Server)(nil).enrichMemberMetrics(report.Group, &report.Pools[index])
				}
			}
			if refresher != nil {
				owner := strings.ToLower(strings.TrimSpace(book.Owners[report.Group]))
				if owner != "" {
					if !refresher.HasCredentials(owner) {
						st := refresher.UnauthenticatedStatus(owner, report.RefreshStatus, now)
						report.RefreshStatus = &st
					} else {
						var behind bool
						var newestReadAt int64
						for _, p := range report.Pools {
							if p.QuotaBehindUsage {
								behind = true
							}
							if p.QuotaReadAt > newestReadAt {
								newestReadAt = p.QuotaReadAt
							}
						}
						triggerReason := ""
						if behind {
							triggerReason = "behind_usage"
						} else if newestReadAt == 0 || now.Unix()-newestReadAt > int64(refresher.cfg.StaleAfter/time.Second) {
							triggerReason = "stale"
						}
						if triggerReason != "" {
							st, queued := refresher.Enqueue(report.Group, owner, triggerReason, report.RefreshStatus)
							if queued {
								reqAt := st.RequestedAt
								if reqAt <= 0 {
									reqAt = now.UnixMilli()
								}
								st.RequestedAt = reqAt
								effective, superseded := manager.onVPSRefreshQueuedStatus(report.Group, st, reqAt)
								if superseded {
									st = effective
									if effective.RequestedAt > 0 {
										report.RefreshRequestedAt = effective.RequestedAt
									}
									if effective.CompletedAt > 0 {
										report.RefreshCompletedAt = effective.CompletedAt
									}
								} else {
									st = effective
									report.RefreshRequestedAt = reqAt
								}
							}
							report.RefreshStatus = &st
						} else if overlay, ok := refresher.StatusOverlay(report.Group, owner, report.RefreshStatus, now); ok {
							report.RefreshStatus = &overlay
						}
					}
				}
			}
			if report.RefreshStatus != nil {
				result.RefreshStatuses[report.Group] = *report.RefreshStatus
			}
		}
		if len(result.RefreshStatuses) == 0 {
			result.RefreshStatuses = nil
		}
		applyCrossFamilyPlanEstimatesWithMetrics(result.Reports, book.Capacities, true)
	} else {
		for rIdx := range result.Reports {
			report := &result.Reports[rIdx]
			for index := range report.Pools {
				pool := &report.Pools[index]
				if service != nil {
					service.populatePoolAlignment(report.Group, pool)
					applyEstimateToPool(pool, service.resolvePoolEstimateLocal(report.Group, pool))
				} else {
					(*Server)(nil).populatePoolAlignment(report.Group, pool)
					applyEstimateToPool(pool, (*Server)(nil).resolvePoolEstimateLocal(report.Group, pool))
				}
			}
		}
		applyCrossFamilyPlanEstimates(result.Reports, book.Capacities)
	}
	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(result)
}

func (manager *Managed) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	if req.URL.Path == "/v1/admin/reports" {
		manager.serveReports(rw, req)
		return
	}
	if req.URL.Path == "/v1/agent" || strings.HasPrefix(req.URL.Path, "/v1/agent/") {
		manager.serveAgent(rw, req)
		return
	}
	rw.Header().Set("Cache-Control", "no-store")
	if req.URL.Path == "/v1/update" && req.Method == http.MethodGet {
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		manager.mu.RLock()
		service := manager.service
		manager.mu.RUnlock()
		if service == nil {
			rw.WriteHeader(http.StatusUnauthorized)
			return
		}
		file, modified, filename := service.openUpdate(rw, req)
		sendUpdate(rw, req, file, modified, filename)
		return
	}
	if req.URL.Path != "/v1/admin" {
		upload, uploadStatus := readUpload(rw, req)
		if upload == nil && uploadStatus == 0 {
			upload = readPolicyRequest(rw, req)
		}
		manager.mu.RLock()
		service, bookName := manager.service, manager.book.Name
		manager.mu.RUnlock()
		if service == nil || req.URL.Path == "/v1/report" && service.groups[bookName] == nil {
			if !requireDirectLoopback(req) || req.Method != http.MethodGet || req.URL.Path != "/v1/report" || req.URL.RawQuery != "" || req.URL.ForceQuery ||
				len(req.Header.Values("Origin")) != 0 || len(req.Header.Values("Authorization")) != 1 ||
				!hmac.Equal([]byte(req.Header.Get("Authorization")), []byte("Bearer "+viewerKey(manager.key))) {
				rw.WriteHeader(http.StatusForbidden)
				return
			}
			setup := "members"
			if bookName == "" {
				setup = "group"
			}
			rw.Header().Set("Content-Type", "application/json")
			json.NewEncoder(rw).Encode(Report{Basis: Basis, Now: time.Now().UnixMilli(), Group: bookName, Pools: []Pool{}, Setup: setup})
			return
		}
		service.serve(rw, req, upload, uploadStatus)
		return
	}
	if !requireDirectLoopback(req) {
		rw.WriteHeader(http.StatusForbidden)
		return
	}
	nowRL := manager.now()
	clientIP := clientIPFromRequest(req)
	if manager.limiter != nil && manager.limiter.isBlocked("admin-auth", clientIP, adminAuthFailLimitPerMin, nowRL) {
		writeRateLimited(rw)
		return
	}
	if req.Method != "POST" || req.URL.RawQuery != "" || req.URL.ForceQuery || len(req.Header.Values("Origin")) != 0 || req.Header.Get("Content-Type") != "application/json" {
		rw.WriteHeader(403)
		return
	}
	if len(req.Header.Values("Authorization")) != 1 || !hmac.Equal([]byte(req.Header.Get("Authorization")), []byte("Bearer "+manager.key)) {
		if manager.limiter != nil {
			manager.limiter.recordFailure("admin-auth", clientIP, nowRL)
		}
		rw.WriteHeader(403)
		return
	}
	var input AdminRequest
	body, err := io.ReadAll(http.MaxBytesReader(rw, req.Body, 65536))
	if err != nil || decode(body, &input) != nil {
		rw.WriteHeader(400)
		return
	}
	manager.mu.Lock()
	extended := req.Header.Get("Accept") == adminMediaType
	if !extended && input.Action != "list" && !manager.legacyRequest(&input) {
		manager.mu.Unlock()
		rw.WriteHeader(http.StatusConflict)
		return
	}
	result, err := manager.handle(input)
	manager.mu.Unlock()
	if err != nil {
		if errors.Is(err, errValidation) {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(rw).Encode(map[string]any{
				"error": map[string]any{
					"code":    "validation_error",
					"message": strings.TrimPrefix(err.Error(), errValidation.Error()+": "),
				},
			})
			return
		}
		rw.WriteHeader(409)
		return
	}
	rw.Header().Set("Content-Type", "application/json")
	if extended {
		json.NewEncoder(rw).Encode(result)
	} else {
		json.NewEncoder(rw).Encode(result.legacy())
	}
}

func (manager *Managed) legacyRequest(input *AdminRequest) bool {
	if input.Salutation != nil || input.Contact != nil || input.OrderStart != "" || input.LedgerOnly {
		return false
	}
	if input.Family != nil || input.Alias != nil || input.ViewOnly != nil || input.History || input.TTL != "" || input.TTLMinutes != 0 || input.MaxUses != 0 ||
		input.Mode != "" || input.ReplaceExisting || input.DeviceID != "" || input.DeviceLabel != "" || input.AllowNativeRemote || input.Term.Product != "" ||
		input.IntervalSeconds != 0 || input.AutoUpgrade != nil || input.ClearAutoUpgrade || input.Client != "" || input.Version != "" || len(input.Selections) != 0 ||
		input.OwnerEmail != nil || len(input.QuotaSnapshots) != 0 || len(input.RefreshStatuses) != 0 ||
		input.QuotaLimitX != nil || input.QuotaLimitPct != nil || input.UsageSince != nil ||
		input.StartAt != nil || input.Term.StartAt != 0 {
		return false
	}
	switch input.Action {
	case "create":
		return manager.book.Name == ""
	case "add":
		return manager.book.Name != ""
	case "edit", "renew", "invite", "revoke":
	default:
		return false
	}
	email := strings.ToLower(strings.TrimSpace(input.Email))
	for _, customer := range manager.book.Customers {
		if customer.Email == email && customer.Family == manager.book.Name {
			if input.Action == "edit" && len(customer.Terms) > 0 {
				input.Term.Product = customer.Terms[len(customer.Terms)-1].Product
			}
			return true
		}
	}
	return false
}

func (result AdminResult) legacy() map[string]any {
	type order struct {
		Start string `json:"start"`
		End   string `json:"end"`
		Fen   int64  `json:"fen"`
	}
	type row struct {
		Email  string  `json:"email"`
		Source string  `json:"source"`
		Intent string  `json:"intent"`
		Note   string  `json:"note"`
		Terms  []order `json:"terms"`
	}
	var customers []row
	access, until := map[string]string{}, map[string]int64{}
	for _, customer := range result.Customers {
		if customer.Family == "" || customer.Family != result.Name {
			continue
		}
		item := row{Email: customer.Email, Source: customer.Source, Intent: customer.Intent, Note: customer.Note}
		for _, term := range customer.Terms {
			item.Terms = append(item.Terms, order{Start: term.Start, End: term.End, Fen: term.Fen})
		}
		customers = append(customers, item)
		if state, present := result.Access[customer.Email]; present {
			access[customer.Email] = state
		}
		if expiration, present := result.Until[customer.Email]; present {
			until[customer.Email] = expiration
		}
	}
	body := map[string]any{"name": result.Name, "revision": result.Revision, "customers": customers, "access": access, "until": until}
	if result.Invite != "" {
		body["invite"] = result.Invite
	}
	return body
}

func (manager *Managed) handle(input AdminRequest) (AdminResult, error) {
	result := AdminResult{Access: map[string]string{}, Until: map[string]int64{}, Clients: map[string]ClientStatus{}}
	if input.AllowNativeRemote && input.Action != "invite" {
		return result, fmt.Errorf("%w: allowNativeRemote is only supported for action=invite", errValidation)
	}
	if input.MaxUses != 0 && input.Action != "invite" {
		return result, fmt.Errorf("%w: maxUses is only supported for action=invite", errValidation)
	}
	book := cloneDirectory(manager.book)
	email := strings.ToLower(strings.TrimSpace(input.Email))
	index := -1
	for pos, customer := range book.Customers {
		if customer.Email == email {
			index = pos
		}
	}
	if input.Action != "list" && input.Action != "quota-snapshot" && input.Action != "request-refresh" && input.Revision != book.Revision {
		return result, ErrDenied
	}
	switch input.Action {
	case "list":
	case "request-refresh":
		now := manager.now()
		nowMS := now.UnixMilli()
		var targets []string
		famRaw := ""
		if input.Family != nil {
			famRaw = strings.TrimSpace(*input.Family)
		}
		if famRaw != "" {
			resolved, ok := findFamilyName(book, famRaw)
			if !ok {
				return result, fmt.Errorf("%w: family %q not found", errValidation, famRaw)
			}
			if strings.TrimSpace(book.Owners[resolved]) == "" {
				return result, fmt.Errorf("%w: family %q has no owner email bound", errValidation, resolved)
			}
			targets = []string{resolved}
		} else {
			for _, fam := range book.Families {
				if strings.TrimSpace(book.Owners[fam]) != "" {
					targets = append(targets, fam)
				}
			}
		}
		manager.quotaStateMu.Lock()
		state, err := readQuotaRefreshState(manager.dir)
		if err != nil {
			manager.quotaStateMu.Unlock()
			return result, err
		}
		state.RequestedAt = nowMS
		if manager.refresher != nil {
			if state.Families == nil {
				state.Families = map[string]FamilyRefreshStatus{}
			}
			queuedCount, unauthCount, cooldownCount := 0, 0, 0
			for _, fam := range targets {
				owner := strings.ToLower(strings.TrimSpace(book.Owners[fam]))
				if owner == "" {
					continue
				}
				var existingPtr *FamilyRefreshStatus
				if prev, ok := state.Families[fam]; ok {
					copied := prev
					existingPtr = &copied
				}
				st, queued := manager.refresher.Enqueue(fam, owner, "manual", existingPtr)
				if queued || st.Refreshing {
					st.RequestedAt = nowMS
					queuedCount++
				}
				if st.Mode == "unauthenticated" {
					unauthCount++
				} else if st.Cooldown || st.Mode == "cooldown" {
					cooldownCount++
				}
				state.Families[fam] = st
			}
			if queuedCount == 0 && unauthCount == 0 && cooldownCount == 0 {
				state.CompletedAt = nowMS
			}
		} else if famRaw != "" {
			if state.Families == nil {
				state.Families = map[string]FamilyRefreshStatus{}
			}
			for _, fam := range targets {
				st := state.Families[fam]
				st.RequestedAt = nowMS
				state.Families[fam] = st
			}
		}
		writeErr := writeQuotaRefreshState(manager.dir, state)
		manager.quotaStateMu.Unlock()
		if writeErr != nil {
			return result, writeErr
		}
	case "quota-snapshot":
		if (len(input.QuotaSnapshots) == 0 && len(input.RefreshStatuses) == 0) || len(input.QuotaSnapshots) > 256 || len(input.RefreshStatuses) > 64 {
			return result, ErrDenied
		}
		normalized := make([]QuotaSnapshot, 0, len(input.QuotaSnapshots))
		for _, rawSnap := range input.QuotaSnapshots {
			snap, ok := rawSnap.normalize()
			if !ok || !slices.Contains(book.Families, snap.Family) {
				return result, ErrDenied
			}
			normalized = append(normalized, snap)
		}
		if len(normalized) > 0 {
			store, err := readQuotaSnapshots(manager.dir)
			if err != nil {
				return result, err
			}
			store = mergeQuotaSnapshots(store, normalized)
			if err := writeQuotaSnapshots(manager.dir, store); err != nil {
				return result, err
			}
			for _, snap := range normalized {
				if err := recordOfficialQuota(manager.dir, snap); err != nil {
					manager.logQuotaStateError(manager.logfLocked(), fmt.Sprintf("record official quota history for %s/%s failed", snap.Family, snap.Pool), err)
					return result, err
				}
			}
		}
		nowMS := time.Now().UnixMilli()
		if manager.service != nil {
			nowMS = manager.service.Now().UnixMilli()
		}
		manager.quotaStateMu.Lock()
		refreshState, err := readQuotaRefreshState(manager.dir)
		if err != nil {
			manager.quotaStateMu.Unlock()
			return result, err
		}
		if refreshState.Families == nil {
			refreshState.Families = map[string]FamilyRefreshStatus{}
		}
		for _, snap := range normalized {
			if snap.Source == "agy-live" || snap.Source == vpsQuotaSource {
				if owner := strings.ToLower(strings.TrimSpace(book.Owners[snap.Family])); owner != "" && snap.Read > 0 {
					effectiveMS := min(snap.Read, nowMS)
					updateOwnerLastRun(&refreshState, owner, effectiveMS)
					if manager.refresher != nil {
						manager.refresher.NoteExternalSnapshot(owner, time.UnixMilli(effectiveMS))
					}
				}
			}
			if _, explicit := input.RefreshStatuses[snap.Family]; explicit {
				continue
			}
			mode := "orca-cache"
			if snap.Source == "agy-live" || snap.Source == vpsQuotaSource {
				mode = "live-agy"
			}
			st := FamilyRefreshStatus{
				Mode:      mode,
				Source:    snap.Source,
				UpdatedAt: snap.Read,
			}
			if manager.refresher != nil {
				if owner := strings.ToLower(strings.TrimSpace(book.Owners[snap.Family])); owner != "" {
					if !manager.refresher.HasCredentials(owner) && snap.Source != vpsQuotaSource {
						st = manager.refresher.UnauthenticatedStatus(owner, &st, time.UnixMilli(nowMS))
					} else if prev, hasPrev := refreshState.Families[snap.Family]; hasPrev && prev.Source == vpsQuotaSource && prev.Mode == "live-agy" && snap.Source != vpsQuotaSource {
						continue
					}
				}
			}
			if prev, ok := refreshState.Families[snap.Family]; ok {
				st.RequestedAt = prev.RequestedAt
			}
			st.CompletedAt = nowMS
			refreshState.Families[snap.Family] = st
		}
		for fam, rawStatus := range input.RefreshStatuses {
			if !slices.Contains(book.Families, fam) {
				manager.quotaStateMu.Unlock()
				return result, ErrDenied
			}
			norm, ok := normalizeRefreshStatus(rawStatus)
			if !ok {
				manager.quotaStateMu.Unlock()
				return result, ErrDenied
			}
			if norm.UpdatedAt == 0 {
				norm.UpdatedAt = nowMS
			}
			if norm.Mode == "live-agy" && (norm.Source == "agy-live" || norm.Source == vpsQuotaSource) && norm.UpdatedAt > 0 {
				if owner := strings.ToLower(strings.TrimSpace(book.Owners[fam])); owner != "" {
					effectiveMS := min(norm.UpdatedAt, nowMS)
					updateOwnerLastRun(&refreshState, owner, effectiveMS)
					if manager.refresher != nil {
						manager.refresher.NoteExternalSnapshot(owner, time.UnixMilli(effectiveMS))
					}
				}
			}
			if prev, hasPrev := refreshState.Families[fam]; hasPrev && norm.RequestedAt == 0 {
				norm.RequestedAt = prev.RequestedAt
			}
			if norm.CompletedAt == 0 {
				norm.CompletedAt = nowMS
			}
			if manager.refresher != nil {
				if owner := strings.ToLower(strings.TrimSpace(book.Owners[fam])); owner != "" {
					if !manager.refresher.HasCredentials(owner) && norm.Source != vpsQuotaSource {
						norm = manager.refresher.UnauthenticatedStatus(owner, &norm, time.UnixMilli(nowMS))
					} else if prev, hasPrev := refreshState.Families[fam]; hasPrev && prev.Source == vpsQuotaSource && prev.Mode == "live-agy" && norm.Source != vpsQuotaSource {
						continue
					}
				}
			}
			refreshState.Families[fam] = norm
		}
		refreshState.CompletedAt = nowMS
		writeErr := writeQuotaRefreshState(manager.dir, refreshState)
		manager.quotaStateMu.Unlock()
		if writeErr != nil {
			return result, writeErr
		}
	case "policy":
		service := &Server{dir: manager.dir}
		policy, err := service.readPolicy()
		if err != nil {
			return result, err
		}
		if input.IntervalSeconds != 0 {
			if input.IntervalSeconds < minSyncSeconds || input.IntervalSeconds > maxSyncSeconds {
				return result, ErrDenied
			}
			policy.IntervalSeconds = input.IntervalSeconds
		}
		if input.AutoUpgrade != nil {
			policy.AutoUpgrade = *input.AutoUpgrade
		}
		for client, version := range input.Selections {
			if !validUpdateClient(client) || version != "" && policy.release(client, version) == nil {
				return result, ErrDenied
			}
			if version == "" {
				delete(policy.Selected, client)
			} else {
				policy.Selected[client] = version
			}
		}
		if err := service.writePolicy(policy); err != nil {
			return result, err
		}
	case "upgrade", "cancel-upgrade":
		if index < 0 || manager.service == nil || book.Customers[index].Family == "" {
			return result, ErrDenied
		}
		policy, err := manager.service.readPolicy()
		if err != nil {
			return result, err
		}
		id := book.Customers[index].person().id(book.Customers[index].Family)
		if input.Action == "cancel-upgrade" {
			delete(policy.Targets, id)
		} else {
			records, unlock, err := manager.service.lockAccess()
			if err != nil {
				return result, err
			}
			member := records[id]
			unlock()
			now := manager.service.Now()
			eligible := false
			for _, slot := range member.slots() {
				if slot.isActive(now) && slot.Client == input.Client &&
					compareUpdateVersions(input.Version, slot.Version) > 0 &&
					policy.releaseFor(input.Client, slot.effectivePlatform(), input.Version) != nil {
					eligible = true
					break
				}
			}
			if !eligible {
				return result, ErrDenied
			}
			policy.Targets[id] = policyTarget{Client: input.Client, Version: input.Version}
		}
		if manager.service.writePolicy(policy) != nil {
			return result, errUnavailable
		}
	case "create", "add", "edit", "renew", "profile", "capacity", "delete-family", "family-owner", "set-member-limit", "set-member-auto-upgrade":
		type scrubTarget struct {
			family     string
			email      string
			usageSince int64
		}
		var deletedFamily string
		var revokedOldPersonID string
		var scrubTargets []scrubTarget
		if input.Action == "set-member-auto-upgrade" {
			if index < 0 || (input.AutoUpgrade == nil && !input.ClearAutoUpgrade) || (input.AutoUpgrade != nil && input.ClearAutoUpgrade) {
				return result, ErrDenied
			}
			book.Customers = append([]Customer(nil), book.Customers...)
			customer := &book.Customers[index]
			if input.ClearAutoUpgrade {
				customer.AutoUpgrade = nil
			} else {
				customer.AutoUpgrade = cloneBoolPtr(input.AutoUpgrade)
			}
		} else if input.Action == "set-member-limit" {
			if index < 0 || (input.QuotaLimitX == nil && input.QuotaLimitPct == nil) {
				return result, ErrDenied
			}
			if input.QuotaLimitX != nil && (math.IsNaN(*input.QuotaLimitX) || math.IsInf(*input.QuotaLimitX, 0) || *input.QuotaLimitX < 0 || *input.QuotaLimitX > 10000) {
				return result, ErrDenied
			}
			if input.QuotaLimitPct != nil && (math.IsNaN(*input.QuotaLimitPct) || math.IsInf(*input.QuotaLimitPct, 0) || *input.QuotaLimitPct < 0 || *input.QuotaLimitPct > 100) {
				return result, ErrDenied
			}
			book.Customers = append([]Customer(nil), book.Customers...)
			customer := &book.Customers[index]
			if input.CycleOnly {
				nextX, nextPct := customer.CycleQuotaLimitX, customer.CycleQuotaLimitPct
				if input.QuotaLimitX != nil {
					nextX = math.Round(*input.QuotaLimitX*1000) / 1000
				}
				if input.QuotaLimitPct != nil {
					nextPct = math.Round(*input.QuotaLimitPct*100) / 100
				}
				customer.CycleQuotaLimitX = nextX
				customer.CycleQuotaLimitPct = nextPct
				if nextX == 0 && nextPct == 0 {
					customer.CycleQuotaLimitUntil = 0
				} else {
					customer.CycleQuotaLimitUntil = manager.resolveCycleQuotaLimitUntil(customer.Family, input.CycleQuotaLimitUntil)
				}
			} else {
				if input.QuotaLimitX != nil {
					customer.QuotaLimitX = math.Round(*input.QuotaLimitX*1000) / 1000
				}
				if input.QuotaLimitPct != nil {
					customer.QuotaLimitPct = math.Round(*input.QuotaLimitPct*100) / 100
				}
			}
		} else if input.Action == "capacity" {
			if !slices.Contains(book.Families, input.Name) || !validPool(input.Pool) || input.CapacityX == nil ||
				!(*input.CapacityX >= 0 && *input.CapacityX <= 10000) {
				return result, ErrDenied
			}
			book.Capacities = updatedCapacities(book.Capacities, input.Name, input.Pool, *input.CapacityX)
		} else if input.Action == "delete-family" {
			pos := slices.Index(book.Families, input.Name)
			if pos < 0 {
				return result, ErrDenied
			}
			for _, customer := range book.Customers {
				if customer.Family == input.Name {
					return result, ErrDenied
				}
			}
			book.Families = slices.Delete(slices.Clone(book.Families), pos, pos+1)
			if book.Name == input.Name {
				if len(book.Families) > 0 {
					book.Name = book.Families[0]
				} else {
					book.Name = ""
				}
			}
			if len(book.Owners) > 0 {
				nextOwners := make(map[string]string, len(book.Owners))
				for k, v := range book.Owners {
					if k != input.Name {
						nextOwners[k] = v
					}
				}
				if len(nextOwners) == 0 {
					book.Owners = nil
				} else {
					book.Owners = nextOwners
				}
			}
			if len(book.Capacities) > 0 {
				nextCaps := make(map[string]map[string]float64, len(book.Capacities))
				for k, v := range book.Capacities {
					if k != input.Name {
						nextCaps[k] = v
					}
				}
				if len(nextCaps) == 0 {
					book.Capacities = nil
				} else {
					book.Capacities = nextCaps
				}
			}
			deletedFamily = input.Name
		} else if input.Action == "family-owner" {
			if !slices.Contains(book.Families, input.Name) || input.OwnerEmail == nil {
				return result, ErrDenied
			}
			owner := strings.ToLower(strings.TrimSpace(*input.OwnerEmail))
			if owner != "" && (!validName(owner) || identityTag("validate", owner) == "") {
				return result, ErrDenied
			}
			prevBook := manager.book
			nextOwners := make(map[string]string, len(book.Owners)+1)
			for k, v := range book.Owners {
				nextOwners[k] = v
			}
			if owner == "" {
				delete(nextOwners, input.Name)
			} else {
				nextOwners[input.Name] = owner
			}
			if len(nextOwners) == 0 {
				book.Owners = nil
			} else {
				book.Owners = nextOwners
			}
			for _, cust := range book.Customers {
				if cust.Family != input.Name {
					continue
				}
				effBefore := customerEffectiveUsageSince(prevBook, cust)
				effAfter := customerEffectiveUsageSince(book, cust)
				if effAfter > 0 && effAfter > effBefore {
					scrubTargets = append(scrubTargets, scrubTarget{family: cust.Family, email: cust.Email, usageSince: effAfter})
				}
			}
		} else if input.Action == "create" {
			if !validName(input.Name) || slices.Contains(book.Families, input.Name) {
				return result, ErrDenied
			}
			book.Families = append(slices.Clone(book.Families), input.Name)
			if book.Name == "" {
				book.Name = input.Name
			}
			if input.OwnerEmail != nil {
				owner := strings.ToLower(strings.TrimSpace(*input.OwnerEmail))
				if owner != "" {
					if !validName(owner) || identityTag("validate", owner) == "" {
						return result, ErrDenied
					}
					nextOwners := make(map[string]string, len(book.Owners)+1)
					for k, v := range book.Owners {
						nextOwners[k] = v
					}
					nextOwners[input.Name] = owner
					book.Owners = nextOwners
				}
			}
		} else {
			term := input.Term
			start, errStart := time.Parse("2006-01-02", term.Start)
			end, errEnd := time.Parse("2006-01-02", term.End)
			if !validName(email) || identityTag("validate", email) == "" || !validName(input.Source) ||
				!validName(input.Intent) || len(input.Note) > 1200 ||
				input.Salutation != nil && len(*input.Salutation) > 120 || input.Contact != nil && len(*input.Contact) > 480 ||
				input.Action != "profile" && (errStart != nil || errEnd != nil || !end.After(start) ||
					term.Fen < 0 || term.Fen > 100000000 || term.Product != "" && !validName(term.Product)) ||
				(index < 0) != (input.Action == "add") || index < 0 && len(book.Customers) >= 1024 {
				return result, ErrDenied
			}
			if input.StartAt != nil {
				if err := validateTermStartAt(*input.StartAt); err != nil {
					return result, fmt.Errorf("%w: %s", errValidation, err.Error())
				}
			}
			if err := validateTermStartAt(term.StartAt); err != nil {
				return result, fmt.Errorf("%w: %s", errValidation, err.Error())
			}
			var effBefore, oldUsageSince int64
			familyChanged := false
			if index >= 0 {
				effBefore = customerEffectiveUsageSince(manager.book, manager.book.Customers[index])
				oldUsageSince = manager.book.Customers[index].UsageSince
			}
			book.Customers = append([]Customer(nil), book.Customers...)
			if index < 0 {
				index = len(book.Customers)
				book.Customers = append(book.Customers, Customer{Email: email, Family: book.Name})
			}
			customer := &book.Customers[index]
			customer.Source, customer.Intent, customer.Note = input.Source, input.Intent, input.Note
			if input.Salutation != nil {
				customer.Salutation = strings.TrimSpace(*input.Salutation)
			}
			if input.Contact != nil {
				customer.Contact = strings.TrimSpace(*input.Contact)
			}
			if input.Family != nil && customer.Family != *input.Family {
				if customer.Family != "" {
					revokedOldPersonID = customer.person().id(customer.Family)
				}
				customer.Family, customer.Membership = *input.Family, randomKey()
				familyChanged = true
			}
			if input.Alias != nil {
				if *input.Alias != "" && (!validName(*input.Alias) || strings.ContainsRune(*input.Alias, '@')) {
					return result, ErrDenied
				}
				customer.Alias = *input.Alias
			}
			if input.ViewOnly != nil {
				customer.ViewOnly = *input.ViewOnly
			}
			if input.AutoUpgrade != nil && input.ClearAutoUpgrade {
				return result, ErrDenied
			}
			if input.ClearAutoUpgrade {
				customer.AutoUpgrade = nil
			} else if input.AutoUpgrade != nil {
				customer.AutoUpgrade = cloneBoolPtr(input.AutoUpgrade)
			}
			if input.QuotaLimitX != nil {
				if math.IsNaN(*input.QuotaLimitX) || math.IsInf(*input.QuotaLimitX, 0) || *input.QuotaLimitX < 0 || *input.QuotaLimitX > 10000 {
					return result, ErrDenied
				}
				customer.QuotaLimitX = math.Round(*input.QuotaLimitX*1000) / 1000
			}
			if input.QuotaLimitPct != nil {
				if math.IsNaN(*input.QuotaLimitPct) || math.IsInf(*input.QuotaLimitPct, 0) || *input.QuotaLimitPct < 0 || *input.QuotaLimitPct > 100 {
					return result, ErrDenied
				}
				customer.QuotaLimitPct = math.Round(*input.QuotaLimitPct*100) / 100
			}
			explicitUsageChanged := false
			if input.UsageSince != nil {
				if *input.UsageSince < 0 {
					return result, ErrDenied
				}
				if *input.UsageSince != customer.UsageSince {
					customer.UsageSince = *input.UsageSince
					explicitUsageChanged = true
				}
			}
			if input.Action != "profile" {
				if input.StartAt != nil {
					term.StartAt = *input.StartAt
				}
				terms := slices.Clone(customer.Terms)
				position := len(terms)
				if input.Action == "edit" {
					position--
					if input.OrderStart != "" {
						position = slices.IndexFunc(terms, func(order Term) bool { return order.Start == input.OrderStart })
					}
					if position < 0 {
						return result, ErrDenied
					}
					prev := terms[position]
					if input.StartAt == nil && term.StartAt == 0 {
						term.StartAt = prev.StartAt
					}
					if term.CostFen == 0 {
						term.CostFen = prev.CostFen
					}
					if term.Currency == "" {
						term.Currency = prev.Currency
					}
					if term.PaidAt == "" {
						term.PaidAt = prev.PaidAt
					}
					if term.Status == "" {
						term.Status = prev.Status
					}
					if term.Note == "" {
						term.Note = prev.Note
					}
					terms = slices.Delete(terms, position, position+1)
				}
				if len(terms) >= 120 || position > 0 && terms[position-1].End > term.Start ||
					position < len(terms) && term.End > terms[position].Start {
					return result, ErrDenied
				}
				customer.Terms = slices.Insert(terms, position, term)
			}
			effAfter := customerEffectiveUsageSince(book, *customer)
			if effAfter > 0 && customer.Family != "" &&
				(effAfter > effBefore || (explicitUsageChanged && customer.UsageSince > 0 && customer.UsageSince != oldUsageSince) || familyChanged) {
				scrubTargets = append(scrubTargets, scrubTarget{family: customer.Family, email: customer.Email, usageSince: effAfter})
			}
		}
		book.Revision++
		service, err := manager.build(book)
		if err != nil {
			return result, err
		}
		raw, err := json.Marshal(book)
		if err != nil || steady.WriteFile(filepath.Join(manager.dir, "customers.json"), raw, 0600) != nil {
			return result, errUnavailable
		}
		manager.book, manager.service = book, service
		logf := manager.logfLocked()
		if manager.service != nil {
			for _, st := range scrubTargets {
				if _, err := manager.service.scrubMemberUsageSince(st.family, st.email, st.usageSince); err != nil {
					manager.logQuotaStateError(logf, fmt.Sprintf("post-commit scrubMemberUsageSince for family %s failed", st.family), err)
				}
			}
		}
		if revokedOldPersonID != "" {
			if svc := manager.service; svc != nil {
				_ = svc.revoke(revokedOldPersonID)
			} else {
				_ = (&Server{dir: manager.dir}).revoke(revokedOldPersonID)
			}
		}
		if deletedFamily != "" {
			if store, snapErr := readQuotaSnapshots(manager.dir); snapErr != nil {
				manager.logQuotaStateError(logf, fmt.Sprintf("post-commit readQuotaSnapshots for deleted family %s failed", deletedFamily), snapErr)
			} else if len(store[deletedFamily]) > 0 {
				delete(store, deletedFamily)
				if err := writeQuotaSnapshots(manager.dir, store); err != nil {
					manager.logQuotaStateError(logf, fmt.Sprintf("post-commit writeQuotaSnapshots for deleted family %s failed", deletedFamily), err)
				}
			}
			if err := removeOfficialQuotaFiles(manager.dir, deletedFamily); err != nil {
				manager.logQuotaStateError(logf, fmt.Sprintf("post-commit removeOfficialQuotaFiles for deleted family %s failed", deletedFamily), err)
			}
			manager.quotaStateMu.Lock()
			if rState, rErr := readQuotaRefreshState(manager.dir); rErr != nil {
				manager.logQuotaStateError(logf, fmt.Sprintf("post-commit readQuotaRefreshState for deleted family %s failed", deletedFamily), rErr)
			} else if len(rState.Families) > 0 {
				if _, ok := rState.Families[deletedFamily]; ok {
					delete(rState.Families, deletedFamily)
					if err := writeQuotaRefreshState(manager.dir, rState); err != nil {
						manager.logQuotaStateError(logf, fmt.Sprintf("post-commit writeQuotaRefreshState for deleted family %s failed", deletedFamily), err)
					}
				}
			}
			manager.quotaStateMu.Unlock()
		}
	case "invite", "revoke":
		if input.Action == "invite" {
			ttl, customTTL, ttlErr := resolveInviteTTL(input.TTL, input.TTLMinutes)
			if ttlErr != nil {
				return result, ttlErr
			}
			maxUses, maxUsesErr := resolveInviteMaxUses(input.MaxUses)
			if maxUsesErr != nil {
				return result, maxUsesErr
			}
			mode, modeErr := resolveInviteMode(input.Mode, input.ReplaceExisting)
			if modeErr != nil {
				return result, modeErr
			}
			label, labelErr := normalizeDeviceLabel(input.DeviceLabel)
			if labelErr != nil {
				return result, labelErr
			}
			if strings.TrimSpace(input.DeviceID) != "" {
				return result, ErrDenied
			}
			if index < 0 || manager.service == nil || book.Customers[index].Family == "" {
				return result, ErrDenied
			}
			customer := book.Customers[index]
			id := customer.person().id(customer.Family)
			issued, err := manager.service.issueDeviceWithOptions(id, email, false, input.History && !customer.ViewOnly, 0, ttl, mode, label, input.AllowNativeRemote, maxUses)
			if err != nil {
				return result, err
			}
			result.Invite = issued.Code
			result.DeviceID = issued.DeviceID
			result.DeviceLabel = issued.Label
			result.Mode = issued.Mode
			result.ActiveDeviceCount = issued.ActiveCount
			result.MaxUses = issued.MaxUses
			result.AllowNativeRemote = issued.AllowNativeRemote
			if customTTL {
				result.ExpiresAt = issued.ExpiresAt.UnixMilli()
				result.TTLMinutes = int(ttl / time.Minute)
			}
		} else {
			if index < 0 || manager.service == nil || book.Customers[index].Family == "" {
				return result, ErrDenied
			}
			customer := book.Customers[index]
			id := customer.person().id(customer.Family)
			if _, err := manager.service.revokeDevice(id, input.DeviceID); err != nil {
				return result, err
			}
		}
	default:
		return result, ErrDenied
	}
	result.directory = cloneDirectory(manager.book)
	result.Capacities = nil
	result.ServerTimeMs = manager.now().UnixMilli()
	effMap := map[string]int64{}
	for _, customer := range book.Customers {
		if eff := customerEffectiveUsageSince(book, customer); eff > 0 {
			effMap[customer.Email] = eff
		}
	}
	if len(effMap) > 0 {
		result.EffectiveUsageSince = effMap
	}
	if rState, rErr := readQuotaRefreshState(manager.dir); rErr == nil {
		result.RefreshRequestedAt = rState.RequestedAt
		result.RefreshCompletedAt = rState.CompletedAt
		statuses := make(map[string]FamilyRefreshStatus, len(book.Families))
		for fam, st := range rState.Families {
			statuses[fam] = st
		}
		if manager.refresher != nil {
			now := manager.now()
			for _, fam := range book.Families {
				owner := strings.ToLower(strings.TrimSpace(book.Owners[fam]))
				if owner == "" {
					continue
				}
				var existingPtr *FamilyRefreshStatus
				if prev, ok := statuses[fam]; ok {
					copied := prev
					existingPtr = &copied
				}
				if !manager.refresher.HasCredentials(owner) {
					statuses[fam] = manager.refresher.UnauthenticatedStatus(owner, existingPtr, now)
				} else if overlay, ok := manager.refresher.StatusOverlay(fam, owner, existingPtr, now); ok {
					statuses[fam] = overlay
				}
			}
		}
		if len(statuses) > 0 {
			result.RefreshStatuses = statuses
		}
	}
	service := &Server{dir: manager.dir}
	policy, err := service.readPolicy()
	if err != nil {
		return result, err
	}
	result.Policy = policy.status()
	if len(book.Customers) > 0 {
		effAutoMap := make(map[string]bool, len(book.Customers))
		for _, customer := range book.Customers {
			effAutoMap[customer.Email] = policy.autoUpgradeFor(customer.AutoUpgrade)
		}
		result.EffectiveAutoUpgrade = effAutoMap
	}
	if manager.service == nil {
		return result, nil
	}
	records, unlock, err := manager.service.lockAccess()
	if err != nil {
		return result, err
	}
	defer unlock()
	now := manager.service.Now()
	interval := policy.IntervalSeconds
	devicesByEmail := map[string][]AdminDeviceStatus{}
	for _, customer := range book.Customers {
		id := customer.person().id(customer.Family)
		record := records[id]
		if state, until := record.summaryState(now); state != "" {
			result.Access[customer.Email] = state
			if until > 0 {
				result.Until[customer.Email] = until
			}
		}
		worstStatus, worstReason, worstHash, worstVer, worstRejAt, worstRejCnt := worstIntegrityStatus(record.slots())
		aggAudit := aggregateDeviceAudit(record.slots(), now)
		if primary := record.primaryClientSlot(now, interval); primary != nil {
			clientName, version, st, lastSeen, _ := primary.clientInfo(now, interval)
			if clientName != "" {
				client := ClientStatus{
					Client:                   clientName,
					Version:                  version,
					State:                    st,
					LastSeen:                 lastSeen,
					IntegrityStatus:          worstStatus,
					IntegrityReason:          worstReason,
					IntegrityHash:            worstHash,
					IntegrityObservedVersion: worstVer,
					IntegrityCheckedAt:       primary.IntegrityCheckedAt,
					IntegrityRejectedAt:      worstRejAt,
					IntegrityRejectCount:     worstRejCnt,
					Audit:                    aggAudit,
				}
				if primary.Client != "" {
					if target := policy.selected(primary.Client); policy.release(primary.Client, target) != nil &&
						primary.Permit.active(now) && compareUpdateVersions(target, primary.Version) > 0 {
						client.Available = target
					}
					client.TargetVersion = policy.targetSlotFor(id, *primary, customer.AutoUpgrade)
					client.UpgradePending = policy.offerSlotFor(id, *primary, customer.AutoUpgrade) != nil && primary.Permit.active(now)
					client.ManualTarget = policy.manualSlot(id, *primary) && client.UpgradePending
				}
				result.Clients[customer.Email] = client
			}
		} else if worstStatus != "" || len(aggAudit) > 0 {
			result.Clients[customer.Email] = ClientStatus{
				IntegrityStatus:          worstStatus,
				IntegrityReason:          worstReason,
				IntegrityHash:            worstHash,
				IntegrityObservedVersion: worstVer,
				IntegrityRejectedAt:      worstRejAt,
				IntegrityRejectCount:     worstRejCnt,
				Audit:                    aggAudit,
			}
		}
		var devStatuses []AdminDeviceStatus
		for _, slot := range record.slots() {
			if slot.Revoked {
				continue
			}
			st := slot.state(now)
			if st == "none" {
				continue
			}
			clientName, version, clientSt, lastSeen, online := slot.clientInfo(now, interval)
			ds := AdminDeviceStatus{
				DeviceID:                 slot.DeviceID,
				Label:                    displayDeviceLabel(slot.DeviceID, slot.Label),
				State:                    st,
				IssuedAt:                 slot.IssuedAt,
				RedeemedAt:               slot.RedeemedAt,
				ExpiresAt:                slot.Expires,
				Client:                   clientName,
				Version:                  version,
				ClientState:              clientSt,
				Online:                   online,
				LastSeen:                 lastSeen,
				IntegrityStatus:          slot.IntegrityStatus,
				IntegrityReason:          slot.IntegrityReason,
				IntegrityHash:            slot.IntegrityHash,
				IntegrityObservedVersion: slot.IntegrityObservedVersion,
				IntegrityCheckedAt:       slot.IntegrityCheckedAt,
				IntegrityRejectedAt:      slot.IntegrityRejectedAt,
				IntegrityRejectCount:     slot.IntegrityRejectCount,
				Audit:                    slices.Clone(slot.Audit),
			}
			if slot.isActive(now) {
				ds.Until = slot.Permit.Until
				if slot.Client != "" {
					if target := policy.selected(slot.Client); policy.release(slot.Client, target) != nil &&
						compareUpdateVersions(target, slot.Version) > 0 {
						ds.Available = target
					}
					ds.TargetVersion = policy.targetSlotFor(id, slot, customer.AutoUpgrade)
					ds.UpgradePending = policy.offerSlotFor(id, slot, customer.AutoUpgrade) != nil
					ds.ManualTarget = policy.manualSlot(id, slot) && ds.UpgradePending
				}
			} else if slot.isPending(now) {
				uses := slot.Uses
				rem := slot.remainingUses()
				ds.MaxUses = slot.effectiveMaxUses()
				ds.Uses = &uses
				ds.RemainingUses = &rem
			}
			devStatuses = append(devStatuses, ds)
		}
		if len(devStatuses) > 0 {
			devicesByEmail[customer.Email] = devStatuses
		}
	}
	if len(devicesByEmail) > 0 {
		result.Devices = devicesByEmail
	}
	if input.LedgerOnly {
		return result, nil
	}
	return result, nil
}

func Admin(ctx context.Context, address, key string, input AdminRequest) (AdminResult, error) {
	var result AdminResult
	client, err := loadLockedConfig()
	if err != nil {
		return result, err
	}
	connect := key != ""
	var connectBase, connectView string
	if connect {
		base, err := serverBase(address)
		if err != nil || input.Action != "list" || !validHex(key, 64) || client.base != "" && client.base != base || client.view != "" && client.view != viewerKey(key) {
			return result, ErrDenied
		}
		connectBase, connectView = base, viewerKey(key)
		client.base, client.admin, client.view = connectBase, key, connectView
	}
	if client.admin == "" {
		return result, ErrDenied
	}
	body, err := json.Marshal(input)
	if err != nil {
		return result, err
	}
	res, err := client.request(ctx, "POST", "/v1/admin", client.admin, body)
	if err != nil {
		return result, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, (4<<20)+1))
	if err != nil || len(raw) > 4<<20 || res.StatusCode != 200 || decodeForwardCompat(raw, &result) != nil {
		return result, errUnavailable
	}
	if connect {
		saved, err := updateLockedConfig(func(latest *Client) error {
			if latest.base != "" && latest.base != connectBase || latest.view != "" && latest.view != connectView {
				return ErrDenied
			}
			latest.base, latest.admin, latest.view = connectBase, key, connectView
			return nil
		})
		if err != nil {
			return result, err
		}
		client = saved
	}
	if result.Invite != "" {
		address := client.base
		if client.memberURL != "" {
			address = client.memberURL
			if client.memberCert != "" {
				result.Invite += "." + client.memberCert
			}
		}
		result.Invite = address + "#" + result.Invite
	}
	return result, nil
}
