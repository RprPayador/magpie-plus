package family

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/yetone/magpie/internal/steady"
)

const (
	hdrEstimateMeta = "X-Magpie-Family-Estimate-Meta"
	hdrEarlyReset   = "X-Magpie-Family-Early-Reset"
	hdrPresence     = "X-Magpie-Family-Presence"
)

func isTruthyHeader(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

type group struct {
	Name    string       `json:"name"`
	Owner   string       `json:"owner,omitempty"`
	Viewers []string     `json:"viewers"`
	Members []memberSpec `json:"members"`
}

type memberSpec struct {
	Name                 string  `json:"name"`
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
	OrderStartMS         int64   `json:"orderStartMs,omitempty"`
	OrderStartExact      bool    `json:"orderStartExact,omitempty"`
}

func memberUsageSince(current *group, memberName string) int64 {
	if current == nil || memberName == "" {
		return 0
	}
	for _, person := range current.Members {
		if person.Name == memberName {
			return memberEffectiveUsageSince(current, person)
		}
	}
	return 0
}

func (person memberSpec) id(family string) string {
	if person.Membership == "" {
		return personID(family, person.Name)
	}
	return personID(family, person.Name+"\x00"+person.Membership)
}

type grant struct {
	group       *group
	writer      string
	viewOnly    bool
	autoUpgrade *bool
}

// Lock hierarchy across internal/family:
//  1. Managed.mu (directory/service management lock)
//  2. access.json.lock (file lock acquired via Server.lockAccess)
//  3. ledgerMu (Server.mu, shared across Managed reloads)
//
// Rules:
//   - Managed.mu must always be acquired strictly before access.json.lock or ledgerMu.
//   - Never acquire Managed.mu while holding access.json.lock or ledgerMu.
//   - Never nest access.json.lock and ledgerMu in either order.
//   - Server.onUsageSaved must only be invoked after releasing both access.json.lock and ledgerMu.
var fallbackLedgerMu sync.RWMutex

type Server struct {
	dir              string
	capacities       map[string]map[string]float64
	grants           map[string]grant
	people           map[string]grant
	groups           map[string]*group
	Now              func() time.Time
	onUsageSaved     func(familyName string, deltaUSD float64, lastUsageMS int64)
	agentHandler     http.HandlerFunc
	releasePublicKey *atomic.Pointer[string]
	limiter          *rateLimiter
	challenges       *challengeStore
	attestClockSkew  time.Duration
	writeLedger      func(path string, data []byte, perm os.FileMode) error
	mu               *sync.RWMutex
}

func (srv *Server) writeLedgerFile(path string, data []byte, perm os.FileMode) error {
	if srv != nil && srv.writeLedger != nil {
		return srv.writeLedger(path, data, perm)
	}
	return steady.WriteFile(path, data, perm)
}

func (srv *Server) ledgerLock() *sync.RWMutex {
	if srv != nil && srv.mu != nil {
		return srv.mu
	}
	return &fallbackLedgerMu
}

func digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func validName(name string) bool {
	return name != "" && len(name) <= 80 && strings.TrimSpace(name) == name && strings.IndexFunc(name, func(char rune) bool {
		return !unicode.IsPrint(char)
	}) == -1
}

func NewServer(config []byte, dir string) (*Server, error) {
	var groups []group
	bad := errors.New("invalid family groups or duplicate grant")
	if decodeForwardCompat(config, &groups) != nil || len(groups) == 0 {
		return nil, bad
	}
	srv := &Server{dir: dir, grants: map[string]grant{}, people: map[string]grant{}, groups: map[string]*group{}, Now: time.Now, limiter: newRateLimiter(), challenges: newChallengeStore(), mu: &sync.RWMutex{}}
	bind := func(hash string, access grant) bool {
		hash = strings.ToLower(hash)
		if !validHex(hash, 64) || srv.grants[hash].group != nil {
			return false
		}
		srv.grants[hash] = access
		return true
	}
	for index := range groups {
		current := &groups[index]
		if !validName(current.Name) || srv.groups[current.Name] != nil || len(current.Members) == 0 || len(current.Members) > 64 {
			return nil, bad
		}
		srv.groups[current.Name] = current
		for _, viewer := range current.Viewers {
			if !bind(viewer, grant{group: current}) {
				return nil, bad
			}
		}
		members := map[string]bool{}
		for _, member := range current.Members {
			if !validName(member.Name) || members[member.Name] {
				return nil, bad
			}
			srv.people[member.id(current.Name)] = grant{
				group:       current,
				writer:      member.Name,
				viewOnly:    member.ViewOnly,
				autoUpgrade: cloneBoolPtr(member.AutoUpgrade),
			}
			members[member.Name] = true
		}
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return srv, nil
}

func readUpload(rw http.ResponseWriter, req *http.Request) ([]byte, int) {
	if req.URL.Path != "/v1/usage" || req.Method != http.MethodPost ||
		len(req.Header.Get("Authorization")) != len("Bearer ")+64 {
		return nil, 0
	}
	if req.ContentLength > 256<<10 {
		return nil, http.StatusRequestEntityTooLarge
	}
	data, err := io.ReadAll(http.MaxBytesReader(rw, req.Body, 256<<10))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, http.StatusRequestEntityTooLarge
		}
		return nil, http.StatusBadRequest
	}
	return data, 0
}

func readPolicyRequest(rw http.ResponseWriter, req *http.Request) []byte {
	if req.URL.Path != "/v1/policy" || req.Method != http.MethodPost || req.ContentLength > 4096 ||
		len(req.Header.Get("Authorization")) != len("Bearer ")+64 {
		return nil
	}
	mediaType, _, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return nil
	}
	data, err := io.ReadAll(http.MaxBytesReader(rw, req.Body, 4096))
	if err != nil {
		return nil
	}
	return data
}

func (srv *Server) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	if req.URL.Path == "/v1/agent" || strings.HasPrefix(req.URL.Path, "/v1/agent/") {
		if srv.agentHandler != nil {
			srv.agentHandler(rw, req)
			return
		}
		writeAgentError(rw, http.StatusUnauthorized, 0, "unauthorized", "agent API requires managed family service", nil)
		return
	}
	if req.URL.Path == "/v1/update" && req.Method == http.MethodGet {
		rw.Header().Set("Cache-Control", "no-store")
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		file, modified, filename := srv.openUpdate(rw, req)
		sendUpdate(rw, req, file, modified, filename)
		return
	}
	upload, uploadStatus := readUpload(rw, req)
	if upload == nil && uploadStatus == 0 {
		upload = readPolicyRequest(rw, req)
	}
	srv.serve(rw, req, upload, uploadStatus)
}

func requestToken(req *http.Request) (string, int) {
	token, found := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	if !found || !validHex(token, 64) || len(req.Header.Values("Authorization")) != 1 {
		return "", http.StatusUnauthorized
	}
	if req.URL.RawQuery != "" || req.URL.ForceQuery || len(req.Header.Values("Origin")) != 0 {
		return "", http.StatusForbidden
	}
	return token, 0
}

func (srv *Server) memberAccess(records map[string]authorization, token string, now time.Time) (grant, string, string, deviceAccess) {
	hash := digest(token)
	for id, record := range records {
		for _, slot := range record.slots() {
			if !slot.Revoked && slot.Upload == hash && slot.Permit.active(now) {
				return srv.people[id], id, slot.DeviceID, slot
			}
		}
	}
	return grant{}, "", "", deviceAccess{}
}

func (srv *Server) serve(rw http.ResponseWriter, req *http.Request, upload []byte, uploadStatus int) {
	rw.Header().Set("Cache-Control", "no-store")
	rw.Header().Set("X-Content-Type-Options", "nosniff")
	now := srv.Now()
	clientIP := clientIPFromRequest(req)
	if req.URL.Path == "/v1/report" && !requireDirectLoopback(req) {
		rw.WriteHeader(http.StatusForbidden)
		return
	}
	isMemberAPIRoute := req.URL.Path == "/v1/check" || req.URL.Path == "/v1/usage" || req.URL.Path == "/v1/policy"
	if req.URL.Path == "/v1/redeem" {
		if srv.limiter != nil && !srv.limiter.allowAndRecord(rateScopeRedeem, clientIP, redeemRateLimitPerMin, now) {
			writeRateLimited(rw)
			return
		}
	} else if isMemberAPIRoute {
		if srv.limiter != nil && srv.limiter.isBlocked(rateScopeMemberAuth, clientIP, memberAuthFailLimitPerMin, now) {
			writeRateLimited(rw)
			return
		}
	}
	token, status := requestToken(req)
	if status != 0 {
		if status == http.StatusUnauthorized && srv.limiter != nil && req.URL.Path != "/v1/redeem" && req.URL.Path != "/v1/report" {
			srv.limiter.recordFailure(rateScopeMemberAuth, clientIP, now)
		}
		rw.WriteHeader(status)
		return
	}
	tokenHash := digest(token)
	if isMemberAPIRoute && srv.limiter != nil && srv.limiter.isBlocked(rateScopeMemberAPI, tokenHash, memberAPIRateLimitPerMin, now) {
		writeRateLimited(rw)
		return
	}
	access := srv.grants[tokenHash]
	var permit Permit
	var reportRecords map[string]authorization
	var activeDevs int
	var accessID string
	var deviceID string
	var activeSlot deviceAccess
	if access.group == nil {
		loaded, unlock, err := srv.lockAccess()
		if err != nil {
			rw.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		unlocked := false
		releaseAccess := func() {
			if !unlocked {
				unlocked = true
				unlock()
			}
		}
		defer releaseAccess()
		records := loaded
		now = srv.Now()
		if req.URL.Path == "/v1/redeem" && req.Method == http.MethodPost && req.ContentLength == 0 {
			srv.redeem(rw, records, token, now, req.Header.Get("X-Magpie-Family-History") == "allow")
			return
		}
		access, accessID, deviceID, activeSlot = srv.memberAccess(records, token, now)
		if access.group == nil {
			if srv.limiter != nil && req.URL.Path != "/v1/redeem" && req.URL.Path != "/v1/report" {
				srv.limiter.recordFailure(rateScopeMemberAuth, clientIP, now)
			}
			rw.WriteHeader(http.StatusUnauthorized)
			return
		}
		if isMemberAPIRoute && srv.limiter != nil && !srv.limiter.allowAndRecord(rateScopeMemberAPI, tokenHash, memberAPIRateLimitPerMin, now) {
			writeRateLimited(rw)
			return
		}
		permit = activeSlot.Permit
		if req.URL.Path == "/v1/policy" && req.Method == http.MethodPost && accessID != "" {
			srv.recordHelloDevice(rw, req, upload, token, records, accessID, deviceID, access, now)
			return
		}
		if req.URL.Path == "/v1/usage" && req.Method == http.MethodPost && uploadStatus != 0 {
			rw.WriteHeader(uploadStatus)
			return
		}
		// Enforce client hash integrity policy on /v1/check and /v1/usage for member devices.
		if accessID != "" && (req.URL.Path == "/v1/check" || req.URL.Path == "/v1/usage") && req.Method == http.MethodPost {
			policy, pErr := srv.readPolicy()
			if pErr != nil {
				rw.Header().Set("Retry-After", "5")
				rw.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			verdict := srv.evaluateClientIntegrity(req, nil, activeSlot, policy, attestVerifyInput{
				accessID:    accessID,
				deviceID:    deviceID,
				uploadToken: token,
				rawBody:     upload,
				now:         now,
			})
			if verdict.ShouldRecord {
				rec := records[accessID]
				slots := rec.slots()
				for i := range slots {
					if slots[i].DeviceID == deviceID {
						if applyIntegrityToSlot(&slots[i], verdict, now.UnixMilli()) {
							rec.setDevices(slots)
							records[accessID] = rec
							if srv.storeAccess(records) != nil {
								rw.WriteHeader(http.StatusServiceUnavailable)
								return
							}
						}
						break
					}
				}
			}
			if !verdict.Allowed {
				writeIntegrityRejection(rw, verdict)
				return
			}
		}
		if req.URL.Path == "/v1/check" && req.Method == http.MethodPost && req.ContentLength == 0 &&
			access.writer != "" && req.Header.Get("Accept") == "application/vnd.magpie.family-report+json" {
			// records is a freshly unmarshaled map owned solely by this request.
			reportRecords = records
			if accessID != "" {
				activeDevs = records[accessID].activeCount(now)
			}
		}
		releaseAccess()
	}
	if req.URL.Path == "/v1/check" && req.Method == http.MethodPost && req.ContentLength == 0 &&
		access.writer != "" && req.Header.Get("Accept") == "application/vnd.magpie.family-report+json" {
		metricsHeader := req.Header.Get("X-Magpie-Family-Metrics")
		includeMetrics := metricsHeader == "1" || metricsHeader == "2"
		includeLimits := req.Header.Get("X-Magpie-Family-Limits") == "1"
		includeDevicesJSON := metricsHeader == "2" || req.Header.Get("X-Magpie-Family-Devices") == "1"
		includeEstimateMeta := req.Header.Get(hdrEstimateMeta) == "1"
		includeEarlyReset := req.Header.Get(hdrEarlyReset) == "1"
		// Gating contract for Limits + Metrics:
		//   - (Metrics=0, Limits=0): legacy base report; omits both pool.Audit and report.Limits.
		//   - (Metrics=0, Limits=1): legacy limits/audit report; emits pool.Audit and report.Limits without full metrics.
		//   - (Metrics=1|2, Limits=0|1): metrics report; omits pool.Audit (includeAudit=false) and emits full metrics + report.Limits.
		includeAudit := includeLimits && !includeMetrics
		includePresence := includeMetrics && isTruthyHeader(req.Header.Get(hdrPresence))
		report, myDeviceCount, err := srv.memberReportWithRecords(access, now, includeAudit, includeMetrics, includeDevicesJSON, includeEstimateMeta, includeEarlyReset, includePresence, reportRecords)
		if err != nil {
			rw.WriteHeader(http.StatusInternalServerError)
			return
		}
		if !includeLimits && !includeMetrics {
			report.Limits = nil
		}
		if includeMetrics {
			reportedCount := max(myDeviceCount, activeDevs)
			if reportedCount > 0 {
				rw.Header().Set("X-Magpie-Family-Device-Count", strconv.Itoa(reportedCount))
			}
		}
		writeChallengeHeaders(rw, srv.issueChallenge(accessID, deviceID, now, true), true)
		rw.Header().Set("Content-Type", "application/vnd.magpie.family-report+json")
		json.NewEncoder(rw).Encode(report)
		return
	}
	if access.viewOnly && (req.URL.Path == "/v1/check" || req.URL.Path == "/v1/usage") {
		rw.Header().Set("X-Magpie-Family-Mode", "view-only")
		rw.WriteHeader(http.StatusForbidden)
		return
	}
	switch {
	case req.URL.Path == "/v1/check" && req.Method == http.MethodPost && access.writer != "" && req.ContentLength == 0:
		writeChallengeHeaders(rw, srv.issueChallenge(accessID, deviceID, now, true), true)
		rw.Header().Set("Content-Type", "application/json")
		json.NewEncoder(rw).Encode(permit)
	case req.URL.Path == "/v1/usage" && req.Method == http.MethodPost && access.writer != "":
		var snap Snapshot
		if decode(upload, &snap) != nil || !snap.valid() ||
			snap.At > now.Add(5*time.Minute).UnixMilli() || snap.At < now.Add(-24*time.Hour).UnixMilli() {
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		if !permit.accepts(snap) {
			rw.WriteHeader(http.StatusForbidden)
			return
		}
		if err := srv.saveDeviceWithBackfill(access, deviceID, snap, permit.UsageFrom(), permit.HistoryFrom); err != nil {
			rw.WriteHeader(http.StatusInternalServerError)
			return
		}
		writeChallengeHeaders(rw, srv.issueChallenge(accessID, deviceID, now, true), true)
		rw.WriteHeader(http.StatusNoContent)
	case req.URL.Path == "/v1/report" && req.Method == http.MethodGet && access.writer == "":
		report, err := srv.report(access.group, now)
		if err != nil {
			rw.WriteHeader(http.StatusInternalServerError)
			return
		}
		for index := range report.Pools {
			srv.enrichMemberMetrics(report.Group, &report.Pools[index])
			if report.Pools[index].Estimate <= 0 {
				srv.applyPlanHistoryEstimateForPool(report.Group, &report.Pools[index], now, true)
			}
		}
		rw.Header().Set("Content-Type", "application/json")
		json.NewEncoder(rw).Encode(report)
	default:
		rw.WriteHeader(http.StatusForbidden)
	}
}

func (srv *Server) path(name string) string {
	return filepath.Join(srv.dir, digest(Basis+"\x00"+name)+".json")
}

func (srv *Server) read(path string) (map[string]*ledger, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]*ledger{}, nil
	}
	var pools map[string]*ledger
	if err != nil || decodeForwardCompat(data, &pools) != nil || pools == nil {
		return nil, errors.New("unreadable family ledger")
	}
	for name, book := range pools {
		if !validPool(name) || book == nil || book.Current.Entries == nil || len(book.History) > historyLimit {
			return nil, errors.New("invalid family ledger")
		}
	}
	return pools, nil
}

func (srv *Server) save(access grant, snap Snapshot, coverageFrom int64) error {
	return srv.saveDevice(access, defaultDeviceID, snap, coverageFrom)
}

func (srv *Server) saveDevice(access grant, deviceID string, snap Snapshot, coverageFrom int64) error {
	return srv.saveDeviceWithBackfill(access, deviceID, snap, coverageFrom, 0)
}

func (srv *Server) saveDeviceWithBackfill(access grant, deviceID string, snap Snapshot, coverageFrom int64, backfillFrom int64) error {
	if deviceID == "" {
		deviceID = defaultDeviceID
	}
	var deltaUSD float64
	var maxLastMS int64
	err := func() error {
		mu := srv.ledgerLock()
		mu.Lock()
		defer mu.Unlock()
		path := srv.path(access.group.Name)
		pools, err := srv.read(path)
		if err != nil {
			return err
		}
		memberKey := digest(access.writer)
		usageSince := memberUsageSince(access.group, access.writer)
		acceptedPools := make(map[string]bool, len(snap.Windows))
		for _, window := range snap.Windows {
			effCoverageFrom := coverageFrom
			window.CoverageFrom = effCoverageFrom
			window.Incomplete = window.Reset-weekMS < effCoverageFrom || window.Overlap || window.Retained
			for index := range window.Previous {
				previous := &window.Previous[index]
				previous.Incomplete = previous.Start < effCoverageFrom || previous.Overlap || previous.Retained
			}
			book := pools[window.Pool]
			if book == nil {
				if len(pools) >= 32 {
					continue
				}
				book = &ledger{Current: newPeriod(window.Reset)}
				pools[window.Pool] = book
			}
			prevReset := book.Current.Reset
			// Reconcile any official early reset BEFORE accepting the incoming
			// upload so pre-reset buckets (< floorMS) can never bounce back.
			srv.reconcileLedgerEarlyResets(access.group.Name, window.Pool, book, access.group, srv.capacities[access.group.Name][window.Pool])
			prevUSD := book.Current.Entries[memberKey].USD()
			accepted := book.acceptDeviceWithGroupAndBackfill(memberKey, deviceID, snap.At, window, usageSince, access.group, backfillFrom)
			// Populate member breakdown if acceptDeviceWithSince just triggered a member-side early reset.
			if len(book.History) > 0 && book.History[0].Reason == earlyResetReason && book.History[0].Reset == book.Current.Reset && len(book.History[0].Members) == 0 {
				book.History[0].Members = buildArchiveMembers(book.History[0], access.group, srv.capacities[access.group.Name][window.Pool], book.History[0].Estimate)
			}
			if accepted {
				acceptedPools[window.Pool] = true
			}
			nextEntry := book.Current.Entries[memberKey]
			if book.Current.Reset == prevReset {
				if diff := nextEntry.USD() - prevUSD; diff > 1e-7 {
					deltaUSD += diff
				}
			} else if nextEntry.USD() > 1e-7 {
				deltaUSD += nextEntry.USD()
			}
			if nextEntry.Last > maxLastMS {
				maxLastMS = nextEntry.Last
			}
		}
		data, err := json.Marshal(pools)
		if err != nil {
			return err
		}
		if err := steady.WriteFile(path, data, 0600); err != nil {
			return err
		}
		var fresh int64
		for _, window := range snap.Windows {
			book := pools[window.Pool]
			if book == nil || book.Current.Reset != window.Reset {
				continue
			}
			entry := book.Current.Entries[memberKey]
			if acceptedPools[window.Pool] || entry.At == snap.At {
				recEntry := entry
				if book.Current.CycleFloorMS > 0 {
					if fresh == 0 {
						fresh = srv.freshWindowMS()
					}
					fullDevs := book.Current.memberDevices(memberKey)
					_, postEntry, _, _ := book.buildMemberPostResetView(memberKey, fullDevs, entry, usageSince, fresh)
					recEntry = postEntry
				}
				if err := srv.recordQuota(access.group.Name, access.writer, recEntry); err != nil {
					return err
				}
			}
		}
		return nil
	}()
	if err != nil {
		return err
	}
	if deltaUSD > 0 && srv.onUsageSaved != nil {
		srv.onUsageSaved(access.group.Name, deltaUSD, maxLastMS)
	}
	return nil
}

func (srv *Server) scrubMemberUsageSince(groupName, memberName string, usageSince int64) (bool, error) {
	if srv == nil || srv.dir == "" || groupName == "" || memberName == "" || usageSince <= 0 {
		return false, nil
	}
	mu := srv.ledgerLock()
	mu.Lock()
	defer mu.Unlock()
	path := srv.path(groupName)
	pools, err := srv.read(path)
	if err != nil {
		return false, err
	}
	memberKey := digest(memberName)
	var groupSpec *group
	if srv.groups != nil {
		groupSpec = srv.groups[groupName]
	}
	var poolCaps map[string]float64
	if srv.capacities != nil {
		poolCaps = srv.capacities[groupName]
	}
	ledgerChanged := false
	for poolName, book := range pools {
		if book != nil && book.scrubMemberUsageSinceWithGroup(memberKey, usageSince, groupSpec, poolCaps[poolName]) {
			ledgerChanged = true
		}
	}
	if ledgerChanged {
		data, err := json.Marshal(pools)
		if err != nil {
			return false, err
		}
		if err := steady.WriteFile(path, data, 0600); err != nil {
			return false, err
		}
	}
	historyChanged := false
	for poolName, book := range pools {
		if book == nil {
			continue
		}
		entry, hasEntry := book.Current.Entries[memberKey]
		changed, err := srv.scrubQuotaHistoryUsageSince(groupName, memberName, poolName, usageSince, book.Current.Reset, entry, hasEntry)
		if err != nil {
			return ledgerChanged || historyChanged, err
		}
		if changed {
			historyChanged = true
		}
	}
	return ledgerChanged || historyChanged, nil
}

// markDevicesRevoked records RevokedAt metadata on the specified device
// entries in the member's current (and pending) weekly ledger without deleting
// or modifying historical usage. Callers MUST NOT hold access.json.lock.
func (srv *Server) markDevicesRevoked(groupName, memberName string, deviceIDs []string, revokedAtMS int64) error {
	if srv == nil || srv.dir == "" || groupName == "" || memberName == "" || len(deviceIDs) == 0 || revokedAtMS <= 0 {
		return nil
	}
	targets := make(map[string]bool, len(deviceIDs))
	for _, id := range deviceIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			id = defaultDeviceID
		}
		targets[id] = true
	}
	mu := srv.ledgerLock()
	mu.Lock()
	defer mu.Unlock()
	path := srv.path(groupName)
	pools, err := srv.read(path)
	if err != nil {
		return err
	}
	if len(pools) == 0 {
		return nil
	}
	memberKey := digest(memberName)
	fresh := freshMS
	if policy, pErr := srv.readPolicy(); pErr == nil {
		fresh = freshWindow(policy.IntervalSeconds)
	}
	markPeriod := func(cycle *period) bool {
		if cycle == nil {
			return false
		}
		periodChanged := false
		if cycle.DeviceEntries != nil {
			if devs := cycle.DeviceEntries[memberKey]; len(devs) > 0 {
				for devID := range targets {
					if s, ok := devs[devID]; ok && s.RevokedAt == 0 {
						s.RevokedAt = revokedAtMS
						devs[devID] = s
						periodChanged = true
					}
				}
				if periodChanged {
					cycle.Entries[memberKey] = mergeDeviceSamplesWithFresh(devs, fresh)
				}
				return periodChanged
			}
		}
		if targets[defaultDeviceID] {
			if legacy, ok := cycle.Entries[memberKey]; ok && legacy.RevokedAt == 0 {
				legacy.RevokedAt = revokedAtMS
				if cycle.DeviceEntries == nil {
					cycle.DeviceEntries = map[string]map[string]sample{}
				}
				cycle.DeviceEntries[memberKey] = map[string]sample{defaultDeviceID: legacy}
				cycle.Entries[memberKey] = legacy
				return true
			}
		}
		return false
	}
	changed := false
	for _, book := range pools {
		if book == nil {
			continue
		}
		if markPeriod(&book.Current) {
			changed = true
		}
		if markPeriod(book.Pending) {
			changed = true
		}
	}
	if !changed {
		return nil
	}
	data, err := json.Marshal(pools)
	if err != nil {
		return err
	}
	return srv.writeLedgerFile(path, data, 0600)
}

// readActiveDeviceIDs reads a lock-free snapshot of access.json (written
// atomically via steady.WriteFile) and returns each member's active/pending
// device IDs keyed by digest(member.Name). Must be called before ledgerMu.RLock().
func (srv *Server) readActiveDeviceIDs(current *group, now time.Time) map[string]map[string]bool {
	if srv == nil || srv.dir == "" || current == nil {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(srv.dir, "access.json"))
	if err != nil {
		return nil
	}
	var records map[string]authorization
	if decodeForwardCompat(raw, &records) != nil || records == nil {
		return nil
	}
	out := make(map[string]map[string]bool, len(current.Members))
	for _, person := range current.Members {
		pid := person.id(current.Name)
		memberKey := digest(person.Name)
		activeSet := map[string]bool{}
		if rec, ok := records[pid]; ok {
			for _, slot := range rec.liveSlots(now) {
				devID := slot.DeviceID
				if devID == "" {
					devID = defaultDeviceID
				}
				activeSet[devID] = true
			}
		}
		out[memberKey] = activeSet
	}
	return out
}

func (srv *Server) report(current *group, now time.Time) (Report, error) {
	if err := srv.reconcileGroupEarlyResets(current); err != nil {
		log.Printf("family-usage: reconcile early resets for family %s failed: %v", current.Name, err)
	}
	activeByMember := srv.readActiveDeviceIDs(current, now)
	mu := srv.ledgerLock()
	mu.RLock()
	defer mu.RUnlock()
	report := Report{Basis: Basis, Group: current.Name, Now: now.UnixMilli(), Pools: []Pool{}}
	pools, err := srv.read(srv.path(current.Name))
	if err != nil {
		return Report{}, err
	}
	fresh := freshMS
	if policy, err := srv.readPolicy(); err == nil {
		fresh = freshWindow(policy.IntervalSeconds)
	}
	for _, name := range slices.Sorted(maps.Keys(pools)) {
		report.Pools = append(report.Pools, pools[name].reportWithFreshAndActive(name, current, report.Now, fresh, activeByMember))
	}
	return report, nil
}

func (srv *Server) reconcileGroupEarlyResets(current *group) error {
	if srv == nil || current == nil || srv.dir == "" {
		return nil
	}
	path := srv.path(current.Name)
	needsWrite := false
	mu := srv.ledgerLock()
	mu.RLock()
	pools, err := srv.read(path)
	if err != nil {
		mu.RUnlock()
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("reconcile early resets read ledger %s: %w", current.Name, err)
	}
	for poolName, book := range pools {
		if book == nil || book.Current.Reset <= 0 {
			continue
		}
		if book.hasDuplicateEmptyEarlyReset() ||
			len(detectOfficialEarlyResets(srv.dir, current.Name, poolName, book.Current.Reset, earlyResetReadFloor(book.Current))) > 0 {
			needsWrite = true
			break
		}
	}
	mu.RUnlock()
	if !needsWrite {
		return nil
	}
	mu.Lock()
	defer mu.Unlock()
	pools, err = srv.read(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("reconcile early resets reload ledger %s: %w", current.Name, err)
	}
	changed := false
	for poolName, book := range pools {
		if srv.reconcileLedgerEarlyResets(current.Name, poolName, book, current, srv.capacities[current.Name][poolName]) {
			changed = true
		}
	}
	if changed {
		data, err := json.Marshal(pools)
		if err != nil {
			return fmt.Errorf("reconcile early resets marshal ledger %s: %w", current.Name, err)
		}
		if err := srv.writeLedgerFile(path, data, 0600); err != nil {
			return fmt.Errorf("reconcile early resets write ledger %s: %w", current.Name, err)
		}
	}
	return nil
}
