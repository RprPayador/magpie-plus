package family

import (
	"cmp"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/steady"
)

type QuotaSnapshot struct {
	Family       string   `json:"family"`
	Pool         string   `json:"pool"`
	Used         *float64 `json:"used"`
	Reset        int64    `json:"reset"`
	Read         int64    `json:"read"`
	SessionUsed  *float64 `json:"sessionUsed,omitempty"`
	SessionReset int64    `json:"sessionReset,omitempty"`
	Source       string   `json:"source,omitempty"`
}

type quotaSnapshotStore map[string]map[string]QuotaSnapshot

type quotaRefreshState struct {
	RequestedAt  int64                          `json:"requestedAt,omitempty"`
	CompletedAt  int64                          `json:"completedAt,omitempty"`
	Families     map[string]FamilyRefreshStatus `json:"families,omitempty"`
	OwnerLastRun map[string]int64               `json:"ownerLastRun,omitempty"`
}

func updateOwnerLastRun(state *quotaRefreshState, owner string, atMS int64) bool {
	norm := strings.ToLower(strings.TrimSpace(owner))
	if state == nil || norm == "" || atMS <= 0 {
		return false
	}
	key := OwnerHomeKey(norm)
	if state.OwnerLastRun == nil {
		state.OwnerLastRun = map[string]int64{}
	}
	if atMS > state.OwnerLastRun[key] {
		state.OwnerLastRun[key] = atMS
		return true
	}
	return false
}

func quotaRefreshPath(dir string) string {
	return filepath.Join(dir, "quota_refresh.json")
}

func readQuotaRefreshState(dir string) (quotaRefreshState, error) {
	data, err := os.ReadFile(quotaRefreshPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return quotaRefreshState{}, nil
	}
	if err != nil {
		return quotaRefreshState{}, errUnavailable
	}
	var state quotaRefreshState
	if decodeForwardCompat(data, &state) != nil {
		return quotaRefreshState{}, errUnavailable
	}
	return state, nil
}

func writeQuotaRefreshState(dir string, state quotaRefreshState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return errUnavailable
	}
	if steady.WriteFile(quotaRefreshPath(dir), raw, 0600) != nil {
		return errUnavailable
	}
	return nil
}

func normalizeRefreshStatus(status FamilyRefreshStatus) (FamilyRefreshStatus, bool) {
	mode := strings.TrimSpace(status.Mode)
	switch mode {
	case "", "live-agy", "orca-cache", "needs-login", "unauthenticated", "refreshing", "cooldown", "error":
	default:
		return FamilyRefreshStatus{}, false
	}
	source := strings.TrimSpace(status.Source)
	if len(source) > 32 || (source != "" && !validName(source)) {
		return FamilyRefreshStatus{}, false
	}
	message := strings.TrimSpace(status.Message)
	if len(message) > 240 {
		message = message[:240]
	}
	reason := strings.TrimSpace(status.Reason)
	if len(reason) > 32 || (reason != "" && !validName(reason)) {
		return FamilyRefreshStatus{}, false
	}
	egress := strings.TrimSpace(status.Egress)
	if len(egress) > 64 || (egress != "" && !validName(egress)) {
		return FamilyRefreshStatus{}, false
	}
	if status.UpdatedAt < 0 || status.CooldownUntil < 0 || status.RequestedAt < 0 || status.CompletedAt < 0 {
		return FamilyRefreshStatus{}, false
	}
	return FamilyRefreshStatus{
		Mode:          mode,
		Source:        source,
		UpdatedAt:     status.UpdatedAt,
		RequestedAt:   status.RequestedAt,
		CompletedAt:   status.CompletedAt,
		Message:       message,
		NeedsLogin:    status.NeedsLogin,
		Refreshing:    status.Refreshing,
		Reason:        reason,
		Cooldown:      status.Cooldown,
		CooldownUntil: status.CooldownUntil,
		Egress:        egress,
	}, true
}

func NormalizePoolName(name string) string {
	trimmed := strings.TrimSpace(name)
	switch strings.ToLower(trimmed) {
	case "gemini", "gemini models", "gemini-weekly", "gemini-5h":
		return "Gemini"
	case "claude & gpt", "claude and gpt", "claude and gpt models", "3p-weekly", "3p-5h":
		return "Claude & GPT"
	case "claude":
		return "Claude"
	case "gpt":
		return "GPT"
	default:
		return trimmed
	}
}

func cloneFloat(value *float64) *float64 {
	if value == nil {
		return nil
	}
	v := *value
	return &v
}

func validPercent(value *float64) bool {
	return value != nil && !math.IsNaN(*value) && !math.IsInf(*value, 0) && *value >= 0 && *value <= 100
}

func (snap QuotaSnapshot) normalize() (QuotaSnapshot, bool) {
	pool := NormalizePoolName(snap.Pool)
	if !validName(snap.Family) || !validPool(pool) || !validPercent(snap.Used) || snap.Read <= 0 || snap.Reset < 0 {
		return QuotaSnapshot{}, false
	}
	if snap.SessionUsed != nil && !validPercent(snap.SessionUsed) {
		return QuotaSnapshot{}, false
	}
	if snap.SessionReset < 0 {
		return QuotaSnapshot{}, false
	}
	source := strings.TrimSpace(snap.Source)
	if source == "" {
		source = "orca"
	}
	if len(source) > 32 || !validName(source) {
		return QuotaSnapshot{}, false
	}
	return QuotaSnapshot{
		Family:       snap.Family,
		Pool:         pool,
		Used:         cloneFloat(snap.Used),
		Reset:        snap.Reset,
		Read:         snap.Read,
		SessionUsed:  cloneFloat(snap.SessionUsed),
		SessionReset: snap.SessionReset,
		Source:       source,
	}, true
}

func quotaSnapshotsPath(dir string) string {
	return filepath.Join(dir, "quota_snapshots.json")
}

func readQuotaSnapshots(dir string) (quotaSnapshotStore, error) {
	data, err := os.ReadFile(quotaSnapshotsPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return quotaSnapshotStore{}, nil
	}
	if err != nil {
		return nil, errUnavailable
	}
	var store quotaSnapshotStore
	if decodeForwardCompat(data, &store) != nil || store == nil {
		return nil, errUnavailable
	}
	return store, nil
}

func writeQuotaSnapshots(dir string, store quotaSnapshotStore) error {
	if store == nil {
		store = quotaSnapshotStore{}
	}
	raw, err := json.Marshal(store)
	if err != nil {
		return errUnavailable
	}
	if steady.WriteFile(quotaSnapshotsPath(dir), raw, 0600) != nil {
		return errUnavailable
	}
	return nil
}

func mergeQuotaSnapshots(store quotaSnapshotStore, incoming []QuotaSnapshot) quotaSnapshotStore {
	next := make(quotaSnapshotStore, len(store)+len(incoming))
	for fam, pools := range store {
		copied := make(map[string]QuotaSnapshot, len(pools))
		maps.Copy(copied, pools)
		next[fam] = copied
	}
	for _, snap := range incoming {
		pools := next[snap.Family]
		if pools == nil {
			pools = map[string]QuotaSnapshot{}
			next[snap.Family] = pools
		}
		if existing, exists := pools[snap.Pool]; exists && existing.Read > snap.Read {
			continue
		}
		pools[snap.Pool] = snap
	}
	return next
}

func poolOrderRank(name string) int {
	switch name {
	case "Gemini":
		return 0
	case "Claude & GPT":
		return 1
	case "Claude":
		return 2
	case "GPT":
		return 3
	default:
		return 4
	}
}

func sortPools(pools []Pool) {
	slices.SortStableFunc(pools, func(left, right Pool) int {
		if diff := cmp.Compare(poolOrderRank(left.Name), poolOrderRank(right.Name)); diff != 0 {
			return diff
		}
		return cmp.Compare(left.Name, right.Name)
	})
}

const (
	officialFusionFreshWindowMS = int64(15 * 60 * 1000)
	resetJitterToleranceMS      = int64(5 * time.Minute / time.Millisecond)
)

func shouldPreferOfficialSnapshot(pool *Pool, snap QuotaSnapshot) bool {
	if pool.Used == nil || snap.Read > pool.Read {
		return true
	}
	if !isOfficialObsSource(snap.Source) || snap.Read <= 0 || pool.Read <= 0 {
		return false
	}
	if snap.Reset > 0 && pool.Reset > 0 && snap.Reset != pool.Reset {
		return false
	}
	memberLead := pool.Read - snap.Read
	if memberLead < 0 || memberLead > officialFusionFreshWindowMS {
		return false
	}
	drop := *snap.Used - *pool.Used
	return drop > 0 && drop < earlyResetMinDrop
}

func archiveAndResetCrossCyclePool(pool *Pool, nextReset int64) {
	hasOldRecords := pool.Total.USD() > 0 || pool.Total.TotalTokens() > 0 || pool.Total.Unpriced > 0
	if !hasOldRecords {
		for _, m := range pool.Members {
			if m.Coverage != "exempt" && (m.At > 0 || m.USD() > 0 || m.TotalTokens > 0 || m.Unpriced > 0) {
				hasOldRecords = true
				break
			}
		}
	}
	alreadyArchived := len(pool.History) > 0 && pool.History[0].Reset == pool.Reset && pool.History[0].Reason == ""
	if hasOldRecords && !alreadyArchived {
		start := pool.Start
		if start == 0 && pool.Reset > 0 {
			start = pool.Reset - weekMS
		}
		var prevUsed float64
		if validPercent(pool.Used) {
			prevUsed = *pool.Used
		}
		estimate := pool.SinglePoolEstimate
		if estimate <= 0 {
			estimate = pool.Estimate
		}
		totalUSD := pool.Total.USD()
		if estimate <= 0 && prevUsed > 0 && totalUSD > 0 {
			estimate = roundMoney2(totalUSD / (prevUsed / 100.0))
		}
		if floorUSD := roundMoney2(totalUSD); estimate > 0 && floorUSD > 0 && estimate < floorUSD {
			estimate = floorUSD
		}
		archivedMembers := make([]ArchivedMember, 0, len(pool.Members))
		for _, m := range pool.Members {
			if m.Coverage == "exempt" {
				continue
			}
			if m.At <= 0 && m.USD() <= 0 && m.TotalTokens == 0 && m.Unpriced == 0 {
				continue
			}
			amt := cloneAmount(m.Amount)
			totalTok := m.TotalTokens
			estTok := m.EstimatedTokens
			if totalTok == 0 {
				_, _, _, totalTok, estTok = resolveAmountTokens(amt, pool.Name)
			}
			archivedMembers = append(archivedMembers, ArchivedMember{
				Name:            m.Name,
				Alias:           m.Alias,
				Salutation:      m.Salutation,
				TotalTokens:     totalTok,
				EstimatedTokens: estTok,
				QuotaLimitX:     m.QuotaLimitX,
				QuotaLimitPct:   m.QuotaLimitPct,
				Amount:          amt,
			})
		}
		if len(archivedMembers) > 0 {
			recomputeArchivedMemberPcts(archivedMembers, totalUSD, estimate)
		}
		closed := Closed{
			Start:    start,
			End:      pool.Reset,
			Reset:    pool.Reset,
			PrevUsed: prevUsed,
			Estimate: estimate,
			Members:  archivedMembers,
			Amount:   cloneAmount(pool.Total),
		}
		pool.History = append([]Closed{closed}, pool.History...)
		if len(pool.History) > historyLimit {
			pool.History = pool.History[:historyLimit]
		}
	}

	// Clear previous-cycle cumulative and derived state so stale spend never
	// leaks into the new cycle's alignment, valuation, or anomaly audit.
	pool.Total = Amount{}
	pool.CycleTotal = nil
	pool.CycleStart = 0
	pool.EarlyResets = nil
	pool.EarlyResetCount = 0
	pool.EarlyResetAt = 0
	pool.earlyResetFloorMS = 0
	pool.LastUsageAt = 0
	pool.AtRead = 0
	pool.atReadGrace = false
	pool.Estimate = 0
	pool.EstimateBasis = ""
	pool.EstimateBias = ""
	pool.EstimateNote = ""
	pool.SinglePoolEstimate = 0
	pool.CycleEstimate = 0
	pool.ArchivedPreResetUSD = 0
	pool.UsageTimeline = nil
	pool.CycleUsageTimeline = nil
	pool.Observations = nil
	pool.CycleObservations = nil
	pool.memberObservations = nil
	pool.QuotaBehindUsage = false
	pool.QuotaLagSeconds = 0
	pool.Audit = nil
	pool.activeReserve = 0
	pool.reserve = reserveEstimate{}

	hasTracked := false
	rebuilt := make([]Member, 0, len(pool.Members))
	for _, m := range pool.Members {
		next := Member{
			Name:       m.Name,
			Salutation: m.Salutation,
			Alias:      m.Alias,
			Product:    m.Product,
			TermStart:  m.TermStart,
			TermEnd:    m.TermEnd,
		}
		if m.Coverage == "exempt" {
			next.Coverage = "exempt"
			next.Reasons = []string{"exempt"}
		} else {
			hasTracked = true
			next.Coverage = "waiting"
			next.Reasons = []string{"waiting"}
		}
		rebuilt = append(rebuilt, next)
	}
	pool.Members = rebuilt
	pool.Reset = nextReset
	pool.Start = nextReset - weekMS
	pool.QuotaOnly = true
	pool.Reason = "quota-only"
	if !hasTracked {
		pool.Coverage = "exempt"
		pool.Issues = []string{"exempt"}
	} else {
		pool.Coverage = "waiting"
		pool.Issues = []string{"waiting"}
	}
}

func fuseQuotaSnapshots(report *Report, book directory, snaps map[string]QuotaSnapshot) {
	if len(snaps) == 0 {
		return
	}
	byPool := make(map[string]int, len(report.Pools))
	for index := range report.Pools {
		byPool[report.Pools[index].Name] = index
	}
	for _, poolName := range slices.Sorted(maps.Keys(snaps)) {
		snap := snaps[poolName]
		if !validPercent(snap.Used) {
			continue
		}
		if index, exists := byPool[poolName]; exists {
			pool := &report.Pools[index]
			if snap.Reset > 0 && pool.Reset > 0 && pool.Reset-snap.Reset > resetJitterToleranceMS {
				continue
			}
			if shouldPreferOfficialSnapshot(pool, snap) {
				prevRead := pool.Read
				hadUsed := pool.Used != nil
				isCrossCycle := pool.Reset > 0 && snap.Reset > 0 &&
					(snap.Reset-pool.Reset > resetJitterToleranceMS || snap.Reset-weekMS >= pool.Reset)
				if isCrossCycle {
					archiveAndResetCrossCyclePool(pool, snap.Reset)
				} else if snap.Read != prevRead {
					// Official snapshot replaced the previous aligned estimate;
					// clear stale pool and member AtRead/Estimate so alignment
					// recalculates at snap.Read and audits never read old values.
					pool.AtRead = 0
					pool.atReadGrace = false
					pool.Estimate = 0
					for i := range pool.Members {
						pool.Members[i].AtRead = 0
						pool.Members[i].atReadGrace = false
						pool.Members[i].read = 0
					}
				}
				pool.Used = cloneFloat(snap.Used)
				pool.Read = snap.Read
				pool.QuotaRead = snap.Read
				pool.QuotaReadAt = snap.Read / 1000
				pool.QuotaSource = snap.Source
				if snap.SessionUsed != nil {
					pool.SessionUsed = cloneFloat(snap.SessionUsed)
					pool.SessionReset = snap.SessionReset
				} else if !hadUsed || snap.Read != prevRead {
					pool.SessionUsed = nil
					pool.SessionReset = 0
				}
				if !isCrossCycle && snap.Reset > 0 && pool.Reset == 0 {
					pool.Reset = snap.Reset
					pool.Start = snap.Reset - weekMS
				}
				if !isCrossCycle && (pool.Reason == "stale" || pool.Reason == "expired") {
					hasTracked := false
					hasReported := false
					for _, m := range pool.Members {
						if m.Coverage != "exempt" {
							hasTracked = true
							if m.At > 0 {
								hasReported = true
							}
						}
					}
					if !hasTracked || !hasReported {
						pool.QuotaOnly = true
						pool.Reason = "quota-only"
						if !hasTracked {
							pool.Coverage = "exempt"
							pool.Issues = []string{"exempt"}
						}
					} else {
						pool.Reason = "coverage"
					}
				}
			} else if snap.Read == pool.Read && pool.SessionUsed == nil && snap.SessionUsed != nil {
				pool.SessionUsed = cloneFloat(snap.SessionUsed)
				pool.SessionReset = snap.SessionReset
			}
			continue
		}
		pool := Pool{
			Name:         poolName,
			Reset:        snap.Reset,
			Read:         snap.Read,
			Used:         cloneFloat(snap.Used),
			SessionUsed:  cloneFloat(snap.SessionUsed),
			SessionReset: snap.SessionReset,
			QuotaSource:  snap.Source,
			QuotaRead:    snap.Read,
			QuotaReadAt:  snap.Read / 1000,
			QuotaOnly:    true,
			Members:      []Member{},
			History:      []Closed{},
		}
		if snap.Reset > 0 {
			pool.Start = snap.Reset - weekMS
		}
		hasTracked := false
		for _, customer := range book.Customers {
			if customer.Family != report.Group {
				continue
			}
			member := Member{Name: customer.Email}
			if customer.ViewOnly {
				member.Coverage = "exempt"
				member.Reasons = []string{"exempt"}
			} else {
				hasTracked = true
				member.Coverage = "waiting"
				member.Reasons = []string{"waiting"}
			}
			pool.Members = append(pool.Members, member)
		}
		if !hasTracked {
			pool.Coverage = "exempt"
			pool.Issues = []string{"exempt"}
		} else {
			pool.Coverage = "waiting"
			pool.Issues = []string{"waiting"}
		}
		pool.Reason = "quota-only"
		report.Pools = append(report.Pools, pool)
	}
	if len(report.Pools) > 0 {
		report.Setup = ""
		sortPools(report.Pools)
	}
}

func enrichAdminReport(report *Report, book directory, records map[string]authorization, policy storedPolicy, hasPolicy bool, refreshState quotaRefreshState, now time.Time) {
	byEmail := map[string]Customer{}
	occupied := map[string]bool{}
	if owner := strings.ToLower(strings.TrimSpace(report.Owner)); owner != "" {
		occupied[owner] = true
	}
	paidCount, exemptCount := 0, 0
	activeEmails := map[string]bool{}
	interval := defaultSyncSeconds
	if hasPolicy {
		interval = policy.IntervalSeconds
		report.PolicyInterval = policy.IntervalSeconds
		auto := policy.AutoUpgrade
		report.AutoUpgrade = &auto
	}
	for _, customer := range book.Customers {
		if customer.Family != report.Group {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(customer.Email))
		byEmail[key] = customer
		occupied[key] = true
		if customer.ViewOnly {
			exemptCount++
		}
		if len(customer.Terms) > 0 && customer.Terms[len(customer.Terms)-1].Fen > 0 {
			paidCount++
		}
		if records != nil {
			rec := records[customer.person().id(report.Group)]
			if rec.activeCount(now) > 0 {
				activeEmails[key] = true
			}
		}
	}
	for pIdx := range report.Pools {
		pool := &report.Pools[pIdx]
		for mIdx := range pool.Members {
			member := &pool.Members[mIdx]
			key := strings.ToLower(strings.TrimSpace(member.Name))
			if member.At > 0 && member.Coverage != "exempt" {
				activeEmails[key] = true
			}
			customer, found := byEmail[key]
			if !found {
				continue
			}
			member.Salutation = customer.Salutation
			member.Alias = customer.Alias
			member.QuotaLimitX, member.QuotaLimitPct, member.CycleQuotaLimitActive, member.CycleQuotaLimitUntil = effectiveMemberQuotaLimit(customer.person(), pool.Reset)
			if member.CycleQuotaLimitActive {
				member.BaseQuotaLimitX = customer.QuotaLimitX
				member.BaseQuotaLimitPct = customer.QuotaLimitPct
			}
			member.EffectiveUsageSince = customerEffectiveUsageSince(book, customer)
			member.AutoUpgrade = cloneBoolPtr(customer.AutoUpgrade)
			if hasPolicy {
				effAuto := policy.autoUpgradeFor(customer.AutoUpgrade)
				member.EffectiveAutoUpgrade = &effAuto
			}
			if len(customer.Terms) > 0 {
				latest := customer.Terms[len(customer.Terms)-1]
				member.Product = latest.Product
				member.TermStart = latest.Start
				member.TermEnd = latest.End
			}
			if records == nil {
				continue
			}
			rec := records[customer.person().id(report.Group)]
			if state, _ := rec.summaryState(now); state != "" {
				member.AccessState = state
			}
			worstSt, worstReason, worstHash, _, _, worstRejCnt := worstIntegrityStatus(rec.slots())
			member.IntegrityStatus = worstSt
			member.IntegrityReason = worstReason
			member.IntegrityHash = worstHash
			member.IntegrityRejectCount = worstRejCnt
			member.Audit = aggregateDeviceAudit(rec.slots(), now)
			if primary := rec.primaryClientSlot(now, interval); primary != nil {
				clientName, version, st, lastSeen, online := primary.clientInfo(now, interval)
				if clientName != "" {
					member.Client = strings.TrimSpace(clientName + " " + version)
					member.LastSeen = lastSeen
					member.Online = online
					if online {
						if st != "" && st != "sent" && st != "ok" && st != "online" {
							member.ClientState = st
						} else {
							member.ClientState = "online"
						}
					} else {
						member.ClientState = "offline"
					}
				}
			}
			slots := rec.slots()
			hadUsageDevices := len(member.Devices) > 0
			seenDeviceIDs := make(map[string]bool, len(member.Devices))
			if hadUsageDevices {
				slotByID := make(map[string]deviceAccess, len(slots))
				for _, slot := range slots {
					slotByID[slot.DeviceID] = slot
				}
				for dIdx := range member.Devices {
					dev := &member.Devices[dIdx]
					seenDeviceIDs[dev.DeviceID] = true
					if slot, ok := slotByID[dev.DeviceID]; ok {
						dev.Label = displayDeviceLabel(slot.DeviceID, slot.Label)
						clientName, version, st, lastSeen, online := slot.clientInfo(now, interval)
						dev.Client = clientName
						dev.Version = version
						if slot.Revoked {
							dev.State = "reported"
							dev.Online = false
						} else {
							dev.State = st
							dev.Online = online
						}
						dev.LastSeen = lastSeen
						dev.IntegrityStatus = slot.IntegrityStatus
						dev.IntegrityReason = slot.IntegrityReason
						dev.IntegrityHash = slot.IntegrityHash
						dev.IntegrityRejectCount = slot.IntegrityRejectCount
						dev.Audit = slices.Clone(slot.Audit)
					} else {
						dev.Label = displayDeviceLabel(dev.DeviceID, dev.Label)
						dev.State = "reported"
						dev.Online = false
					}
				}
			}
			for _, slot := range slots {
				if slot.Revoked || seenDeviceIDs[slot.DeviceID] {
					continue
				}
				clientName, version, st, lastSeen, online := slot.clientInfo(now, interval)
				includeSlot := false
				if !hadUsageDevices {
					includeSlot = lastSeen > 0 || online || (st != "" && st != "uninstalled")
				} else {
					includeSlot = online || (st != "" && st != "offline" && st != "uninstalled")
				}
				if !includeSlot {
					continue
				}
				member.Devices = append(member.Devices, MemberDeviceUsage{
					DeviceID:             slot.DeviceID,
					Label:                displayDeviceLabel(slot.DeviceID, slot.Label),
					Online:               online,
					Client:               clientName,
					Version:              version,
					State:                st,
					LastSeen:             lastSeen,
					IntegrityStatus:      slot.IntegrityStatus,
					IntegrityReason:      slot.IntegrityReason,
					IntegrityHash:        slot.IntegrityHash,
					IntegrityRejectCount: slot.IntegrityRejectCount,
					Audit:                slices.Clone(slot.Audit),
					presenceOnly:         true,
				})
				seenDeviceIDs[slot.DeviceID] = true
			}
		}
		for hIdx := range pool.History {
			hist := &pool.History[hIdx]
			for amIdx := range hist.Members {
				am := &hist.Members[amIdx]
				if customer, ok := byEmail[strings.ToLower(strings.TrimSpace(am.Name))]; ok {
					if am.Alias == "" {
						am.Alias = customer.Alias
					}
					if am.Salutation == "" {
						am.Salutation = customer.Salutation
					}
				}
			}
		}
	}
	report.MemberCount = len(byEmail)
	report.OccupiedSeats = len(occupied)
	report.SeatLimit = max(6, len(occupied))
	report.PaidCount = paidCount
	report.ExemptCount = exemptCount
	report.ActiveCount = len(activeEmails)
	hasPerFamilyTimestamps := false
	for _, st := range refreshState.Families {
		if st.RequestedAt > 0 || st.CompletedAt > 0 {
			hasPerFamilyTimestamps = true
			break
		}
	}
	if status, ok := refreshState.Families[report.Group]; ok {
		copied := status
		report.RefreshStatus = &copied
		if copied.RequestedAt > 0 {
			report.RefreshRequestedAt = copied.RequestedAt
		} else if !hasPerFamilyTimestamps {
			report.RefreshRequestedAt = refreshState.RequestedAt
		}
		if copied.CompletedAt > 0 {
			report.RefreshCompletedAt = copied.CompletedAt
		} else if !hasPerFamilyTimestamps {
			report.RefreshCompletedAt = refreshState.CompletedAt
		}
	} else if !hasPerFamilyTimestamps {
		report.RefreshRequestedAt = refreshState.RequestedAt
		report.RefreshCompletedAt = refreshState.CompletedAt
	}
}
