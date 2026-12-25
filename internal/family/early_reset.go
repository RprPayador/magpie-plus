package family

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"
)

const (
	earlyResetMinPrevUsed = 10.0
	earlyResetMaxCurUsed  = 5.0
	earlyResetMinDrop     = 10.0
	earlyResetReason      = "early_reset"
	earlyResetBucketMS    = int64(BucketSeconds) * 1000
	earlyResetNoteLow     = "重置后样本积累中，暂沿用重置前单池基准"
)

type earlyResetEvent struct {
	FloorMS        int64
	PrevReadMS     int64
	FirstLowReadMS int64
	PrevUsed       float64
	FirstLowUsed   float64
}

// computeEarlyResetFloorMS picks an exact 30-minute bucket boundary strictly
// after lastHighRead and <= firstLowRead when one exists; otherwise it falls
// back to firstLowRead so post-reset spend is never truncated.
func computeEarlyResetFloorMS(lastHighRead, firstLowRead int64) int64 {
	if lastHighRead <= 0 {
		return firstLowRead
	}
	snapped := ((lastHighRead / earlyResetBucketMS) + 1) * earlyResetBucketMS
	if snapped > lastHighRead && snapped <= firstLowRead {
		return snapped
	}
	return firstLowRead
}

// detectOfficialEarlyResets scans quota-official-*.jsonl for conservative
// full-pool resets occurring under the same natural Reset timestamp after
// afterFloorMS (prevUsed >= 10%, curUsed <= 5%, drop >= 10%).
func detectOfficialEarlyResets(dir, groupName, poolName string, reset, afterFloorMS int64) []earlyResetEvent {
	if dir == "" || groupName == "" || poolName == "" || reset <= 0 {
		return nil
	}
	raw, err := readOfficialQuotaHistory(officialQuotaPath(dir, groupName, poolName))
	if err != nil || len(raw) == 0 {
		return nil
	}
	samples := make([]officialQuotaSample, 0, 64)
	for line := range bytes.Lines(raw) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var entry officialQuotaSample
		if json.Unmarshal(trimmed, &entry) != nil || entry.Pool != poolName || entry.Reset != reset || entry.Read <= 0 {
			continue
		}
		if !(entry.Used >= 0 && entry.Used <= 100) || math.IsNaN(entry.Used) || math.IsInf(entry.Used, 0) {
			continue
		}
		if afterFloorMS > 0 && entry.Read <= afterFloorMS {
			continue
		}
		samples = append(samples, entry)
	}
	if len(samples) < 2 {
		return nil
	}
	slices.SortStableFunc(samples, func(a, b officialQuotaSample) int {
		return cmp.Compare(a.Read, b.Read)
	})

	var events []earlyResetEvent
	var (
		hasHigh      bool
		lastHighRead int64
		lastHighUsed float64
	)
	for _, s := range samples {
		if s.Used >= earlyResetMinPrevUsed {
			hasHigh = true
			lastHighRead = s.Read
			lastHighUsed = s.Used
			continue
		}
		if hasHigh && s.Used <= earlyResetMaxCurUsed && lastHighUsed-s.Used >= earlyResetMinDrop {
			floorMS := computeEarlyResetFloorMS(lastHighRead, s.Read)
			events = append(events, earlyResetEvent{
				FloorMS:        floorMS,
				PrevReadMS:     lastHighRead,
				FirstLowReadMS: s.Read,
				PrevUsed:       lastHighUsed,
				FirstLowUsed:   s.Used,
			})
			hasHigh = false
			lastHighRead = 0
			lastHighUsed = 0
		}
	}
	return events
}

// effectiveMemberQuotaLimit returns the active soft limit for a member on a
// given pool reset cycle. Temporary cycle-only overrides expire automatically
// as soon as poolReset advances past CycleQuotaLimitUntil.
func effectiveMemberQuotaLimit(spec memberSpec, poolReset int64) (limitX, limitPct float64, isOverride bool, until int64) {
	if spec.CycleQuotaLimitUntil > 0 && (spec.CycleQuotaLimitX > 0 || spec.CycleQuotaLimitPct > 0) {
		if poolReset > 0 && poolReset <= spec.CycleQuotaLimitUntil {
			return spec.CycleQuotaLimitX, spec.CycleQuotaLimitPct, true, spec.CycleQuotaLimitUntil
		}
	}
	return spec.QuotaLimitX, spec.QuotaLimitPct, false, 0
}

func sumBucketsAmount(buckets []UsageBucket) Amount {
	var amt Amount
	for _, b := range buckets {
		amt.Input += b.Input
		amt.Output += b.Output
		amt.Cache += b.Cache
		amt.InputTokens += b.InputTokens
		amt.OutputTokens += b.OutputTokens
		amt.CacheTokens += b.CacheTokens
	}
	return amt
}

// splitSampleAtFloor separates a device sample into its pre-reset archive part
// (< floorMS) and its post-reset active part (>= floorMS) using exact 30-min
// buckets whenever available.
func splitSampleAtFloor(s sample, floorMS int64, preModels []ModelAmount, preUnpriced int, hasPreSnapshot bool) (pre sample, post sample) {
	if floorMS <= 0 {
		return sample{}, cloneSample(s)
	}
	pre = cloneSample(s)
	post = cloneSample(s)

	if len(s.Buckets) > 0 {
		var preBuckets, postBuckets []UsageBucket
		for _, b := range s.Buckets {
			if b.At*1000+earlyResetBucketMS <= floorMS {
				preBuckets = append(preBuckets, b)
			} else {
				postBuckets = append(postBuckets, b)
			}
		}
		if len(postBuckets) == 0 {
			// Entire spend occurred before the reset: preserve exact original Amount/Models/Tokens.
			pre.Buckets = preBuckets
			post.Amount = Amount{}
			post.AtRead = 0
			post.Last = 0
			post.Buckets = nil
			post.CoverageFrom = max(post.CoverageFrom, floorMS)
			return pre, post
		}
		if len(preBuckets) == 0 {
			// Entire spend occurred after the reset: nothing belongs to pre-reset archive.
			pre.Amount = Amount{}
			pre.AtRead = 0
			pre.Last = 0
			pre.Buckets = nil
			post.Buckets = postBuckets
			post.CoverageFrom = max(post.CoverageFrom, floorMS)
			return pre, post
		}

		// Mixed pre- and post-reset buckets: compute exact split amounts from buckets.
		preAmt := sumBucketsAmount(preBuckets)
		postAmt := sumBucketsAmount(postBuckets)
		if hasPreSnapshot {
			preAmt.Unpriced = preUnpriced
			preAmt.Models = slices.Clone(preModels)
		} else if len(s.Models) > 0 {
			// Fall back to proportional model scaling only when no exact pre-reset snapshot exists.
			if origUSD := s.USD(); origUSD > 0 && preAmt.USD() > 0 {
				ratio := preAmt.USD() / origUSD
				models := make([]ModelAmount, 0, len(s.Models))
				for _, m := range s.Models {
					if m.USD() <= 0 && m.TotalTokens() <= 0 {
						continue
					}
					scaled := ModelAmount{
						Model: m.Model,
						Amount: Amount{
							Input:        m.Input * ratio,
							Output:       m.Output * ratio,
							Cache:        m.Cache * ratio,
							InputTokens:  int64(math.Round(float64(m.InputTokens) * ratio)),
							OutputTokens: int64(math.Round(float64(m.OutputTokens) * ratio)),
							CacheTokens:  int64(math.Round(float64(m.CacheTokens) * ratio)),
						},
					}
					models = append(models, scaled)
				}
				preAmt.Models = models
			}
		}
		pre.Amount = preAmt
		pre.Buckets = preBuckets
		pre.Last = min(pre.Last, floorMS-1)
		if pre.Last <= 0 && len(preBuckets) > 0 {
			pre.Last = preBuckets[len(preBuckets)-1].At*1000 + earlyResetBucketMS - 1
		}
		pre.AtRead = preAmt.USD()
		pre.Retained = false
		pre.Incomplete = false

		post.Amount = postAmt
		post.Buckets = postBuckets
		var postAtRead float64
		for _, b := range postBuckets {
			if post.Read > 0 && b.At*1000 <= post.Read {
				postAtRead += b.USD()
			}
		}
		post.AtRead = min(postAtRead, postAmt.USD())
		post.Unpriced = max(0, s.Unpriced-preAmt.Unpriced)
		post.Models = nil
		post.Retained = false
		post.CoverageFrom = max(post.CoverageFrom, floorMS)
		post.Incomplete = post.Overlap
		return pre, post
	}

	// No buckets on this sample: classify by Last timestamp.
	if s.Last == 0 || s.Last < floorMS {
		post.Amount = Amount{}
		post.AtRead = 0
		post.Last = 0
		post.CoverageFrom = max(post.CoverageFrom, floorMS)
		return pre, post
	}
	pre.Amount = Amount{}
	pre.AtRead = 0
	pre.Last = 0
	return pre, post
}

func (srv *Server) findPreResetQuotaSnapshot(groupName, memberName, poolName string, reset, floorMS int64) (models []ModelAmount, unpriced int, ok bool) {
	if srv == nil || srv.dir == "" || floorMS <= 0 {
		return nil, 0, false
	}
	raw, err := readQuotaHistory(srv.quotaPath(groupName, memberName, poolName))
	if err != nil || len(raw) == 0 {
		return nil, 0, false
	}
	for line := range bytes.Lines(raw) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var entry sample
		if json.Unmarshal(trimmed, &entry) != nil || entry.Pool != poolName {
			continue
		}
		if reset > 0 && entry.Reset != 0 && entry.Reset != reset {
			continue
		}
		ts := entry.Read
		if ts <= 0 {
			ts = entry.At
		}
		if ts > 0 && ts <= floorMS && len(entry.Models) > 0 {
			return slices.Clone(entry.Models), entry.Unpriced, true
		}
	}
	return nil, 0, false
}

func buildArchiveMembers(past archive, groupSpec *group, capX, archiveEst float64) []ArchivedMember {
	if groupSpec == nil {
		return nil
	}
	var totalUSD float64
	for _, m := range groupSpec.Members {
		if m.ViewOnly {
			continue
		}
		if entry, ok := past.Entries[digest(m.Name)]; ok {
			totalUSD += entry.USD()
		}
	}
	members := make([]ArchivedMember, 0, len(groupSpec.Members))
	for _, spec := range groupSpec.Members {
		if spec.ViewOnly {
			continue
		}
		entry, ok := past.Entries[digest(spec.Name)]
		if !ok {
			continue
		}
		inTok, outTok, cacheTok, totalTok, estimated := resolveAmountTokens(entry.Amount, "")
		amt := entry.Amount
		if totalTok > 0 && amt.TotalTokens() == 0 && estimated {
			amt.InputTokens = inTok
			amt.OutputTokens = outTok
			amt.CacheTokens = cacheTok
		}
		am := ArchivedMember{
			Name:            spec.Name,
			Alias:           spec.Alias,
			TotalTokens:     totalTok,
			EstimatedTokens: estimated,
			Amount:          amt,
		}
		mUSD := entry.USD()
		if totalUSD > 0 {
			sp := clampPercent(mUSD / totalUSD * 100.0)
			am.SharePct = &sp
		}
		if archiveEst > 0 {
			wp := clampPercent(mUSD / archiveEst * 100.0)
			am.WindowPct = &wp
		}
		effX, effPct, _, _ := effectiveMemberQuotaLimit(spec, past.Reset)
		if effX > 0 {
			am.QuotaLimitX = effX
			if capX > 0 {
				effPct = clampPercent(effX / capX * 100.0)
			}
		}
		if effPct > 0 {
			am.QuotaLimitPct = effPct
			if am.WindowPct != nil {
				usedLim := math.Round((*am.WindowPct/effPct)*10000) / 100
				am.QuotaLimitUsedPct = &usedLim
				am.OverQuotaLimit = *am.WindowPct > effPct+1e-6
			}
		}
		members = append(members, am)
	}
	slices.SortFunc(members, func(a, b ArchivedMember) int {
		if diff := cmp.Compare(b.USD(), a.USD()); diff != 0 {
			return diff
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return members
}

func (book *ledger) hasEarlyResetArchive(reset, floorMS int64) bool {
	for _, h := range book.History {
		if h.Reason == earlyResetReason && h.Reset == reset && h.End == floorMS {
			return true
		}
	}
	return false
}

// applyEarlyResetToLedger archives book.Current as an early_reset entry in
// book.History and isolates book.Current strictly to >= ev.FloorMS.
func (book *ledger) applyEarlyResetToLedger(srv *Server, groupName, poolName string, groupSpec *group, capX float64, ev earlyResetEvent) bool {
	if book == nil || ev.FloorMS <= 0 || book.Current.Reset <= 0 {
		return false
	}
	if book.hasEarlyResetArchive(book.Current.Reset, ev.FloorMS) {
		if book.Current.CycleFloorMS < ev.FloorMS {
			book.Current.CycleFloorMS = ev.FloorMS
			return true
		}
		return false
	}
	cycle := book.Current
	prevStart := cycle.CycleFloorMS
	if prevStart <= 0 {
		prevStart = cycle.Reset - weekMS
	}

	preEntries := map[string]sample{}
	preDevs := map[string]map[string]sample{}
	postEntries := map[string]sample{}
	postDevs := map[string]map[string]sample{}

	memberByKey := map[string]string{}
	if groupSpec != nil {
		for _, m := range groupSpec.Members {
			memberByKey[digest(m.Name)] = m.Name
		}
	}

	keys := slices.Sorted(maps.Keys(cycle.Entries))
	var preTotalUSD float64
	for _, memberKey := range keys {
		devs := cycle.memberDevices(memberKey)
		if len(devs) == 0 {
			continue
		}
		var preModels []ModelAmount
		var preUnpriced int
		var hasPreSnap bool
		if memberName := memberByKey[memberKey]; memberName != "" {
			preModels, preUnpriced, hasPreSnap = srv.findPreResetQuotaSnapshot(groupName, memberName, poolName, cycle.Reset, ev.FloorMS)
		}
		mPreDevs := map[string]sample{}
		mPostDevs := map[string]sample{}
		for devID, s := range devs {
			preS, postS := splitSampleAtFloor(s, ev.FloorMS, preModels, preUnpriced, hasPreSnap)
			if preS.USD() > 0 || preS.Unpriced > 0 || preS.TotalTokens() > 0 {
				mPreDevs[devID] = preS
			}
			mPostDevs[devID] = postS
		}
		if len(mPreDevs) > 0 {
			preDevs[memberKey] = mPreDevs
			mergedPre := mergeDeviceSamples(mPreDevs)
			preEntries[memberKey] = mergedPre
			preTotalUSD += mergedPre.USD()
		}
		if len(mPostDevs) > 0 {
			postDevs[memberKey] = mPostDevs
			postEntries[memberKey] = mergeDeviceSamplesWithSince(mPostDevs, ev.FloorMS)
		}
	}

	var preEst float64
	if ev.PrevUsed > 0 && ev.PrevUsed <= 100 && preTotalUSD > 0 {
		preEst = roundMoney2(preTotalUSD / (ev.PrevUsed / 100.0))
	}

	past := archive{
		Start:         prevStart,
		End:           ev.FloorMS,
		Reset:         cycle.Reset,
		Reason:        earlyResetReason,
		PrevUsed:      ev.PrevUsed,
		Entries:       preEntries,
		DeviceEntries: preDevs,
		Estimate:      preEst,
	}
	if groupSpec != nil {
		past.Members = buildArchiveMembers(past, groupSpec, capX, preEst)
	}

	book.History = append([]archive{past}, book.History...)
	if len(book.History) > historyLimit {
		book.History = book.History[:historyLimit]
	}

	next := cycle
	next.CycleFloorMS = ev.FloorMS
	next.Entries = postEntries
	next.DeviceEntries = postDevs
	next.Recovered = false
	next.Conflict = false
	if next.FirstRead < ev.FloorMS {
		next.FirstRead = ev.FirstLowReadMS
	}
	if next.Read < ev.FloorMS {
		next.Read = ev.FirstLowReadMS
		next.Used = ev.FirstLowUsed
	}
	book.Current = next
	book.Pending = nil
	return true
}

func (srv *Server) reconcileLedgerEarlyResets(groupName, poolName string, book *ledger, groupSpec *group, capX float64) bool {
	if srv == nil || srv.dir == "" || book == nil || book.Current.Reset <= 0 {
		return false
	}
	events := detectOfficialEarlyResets(srv.dir, groupName, poolName, book.Current.Reset, book.Current.CycleFloorMS)
	if len(events) == 0 {
		return false
	}
	changed := false
	for _, ev := range events {
		if book.applyEarlyResetToLedger(srv, groupName, poolName, groupSpec, capX, ev) {
			changed = true
		}
	}
	return changed
}

func formatCycleResetLabel(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).In(businessTZ).Format("01-02 15:04")
}

func formatEarlyResetBreakdownNote(baseNote string, usedFallback bool, archivedUSD, singleEst, cycleEst float64) string {
	var parts []string
	if usedFallback {
		parts = append(parts, earlyResetNoteLow)
	}
	if baseNote != "" && !usedFallback {
		parts = append(parts, baseNote)
	}
	parts = append(parts, fmt.Sprintf("本周期含提前重置 · 重置前归档 $%.2f + 重置后整窗 $%.0f = 合计 $%.0f", archivedUSD, singleEst, cycleEst))
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += " · "
		}
		out += p
	}
	return out
}

// applyEarlyResetCycleSummary overlays early-reset archive totals onto the
// pool's display fields strictly AFTER all single-pool math (active_reserve,
// leak detection, member WindowPct, QuotaLimitUsedPct, timelines) has finished.
func applyEarlyResetCycleSummary(pool *Pool, singleEst float64) {
	if pool == nil || pool.Reset <= 0 {
		return
	}
	var (
		archivedUSD   float64
		latestArchEst float64
		earlyCount    int
		latestEarlyAt int64
	)
	for _, h := range pool.History {
		if h.Reason != earlyResetReason || h.Reset != pool.Reset {
			continue
		}
		earlyCount++
		archivedUSD += h.USD()
		if h.End > latestEarlyAt {
			latestEarlyAt = h.End
			if h.Estimate > 0 {
				latestArchEst = roundMoney2(h.Estimate)
			}
		} else if latestArchEst == 0 && h.Estimate > 0 {
			latestArchEst = roundMoney2(h.Estimate)
		}
	}
	if earlyCount == 0 {
		pool.ArchivedPreResetUSD = 0
		pool.SinglePoolEstimate = 0
		pool.CycleEstimate = 0
		pool.EarlyResetCount = 0
		pool.EarlyResetAt = 0
		return
	}

	archivedUSD = roundMoney2(archivedUSD)
	curUsed := 0.0
	if pool.Used != nil && !math.IsNaN(*pool.Used) && !math.IsInf(*pool.Used, 0) {
		curUsed = *pool.Used
	}

	// Short-cycle stability guard: while post-reset used% < 5% (or live single-pool
	// estimate is unavailable), fall back to the most recent pre-reset single-pool
	// estimate so the valuation never explodes or jitters at 0%~2%.
	usedFallback := false
	effSingle := singleEst
	if (curUsed < 5.0 || effSingle <= 0) && latestArchEst > 0 {
		effSingle = latestArchEst
		usedFallback = true
	}

	pool.EarlyResetCount = earlyCount
	pool.EarlyResetAt = latestEarlyAt
	pool.ArchivedPreResetUSD = archivedUSD
	if effSingle > 0 {
		effSingle = roundMoney2(effSingle)
		cycleEst := roundMoney2(archivedUSD + effSingle)
		pool.SinglePoolEstimate = effSingle
		pool.CycleEstimate = cycleEst
		pool.Estimate = cycleEst
		if usedFallback {
			pool.EstimateBasis = EstimateBasisPriorCycle
			pool.EstimateBias = EstimateBiasUncertain
		}
		pool.EstimateNote = formatEarlyResetBreakdownNote(pool.EstimateNote, usedFallback, archivedUSD, effSingle, cycleEst)
	}
}

// applyQuotaOnlyEarlyReset annotates a quota-only pool (no current-cycle member
// ledger entries, e.g. Pro-dana Gemini) when official samples record an early
// reset under the same Reset timestamp.
func applyQuotaOnlyEarlyReset(dir, groupName string, pool *Pool) {
	if dir == "" || groupName == "" || pool == nil || pool.Reset <= 0 {
		return
	}
	events := detectOfficialEarlyResets(dir, groupName, pool.Name, pool.Reset, 0)
	if len(events) == 0 {
		return
	}
	for _, ev := range events {
		exists := false
		for _, h := range pool.History {
			if h.Reason == earlyResetReason && h.Reset == pool.Reset && h.End == ev.FloorMS {
				exists = true
				break
			}
		}
		if !exists {
			start := pool.Reset - weekMS
			pool.History = append([]Closed{{
				Start:    start,
				End:      ev.FloorMS,
				Reset:    pool.Reset,
				Reason:   earlyResetReason,
				PrevUsed: ev.PrevUsed,
			}}, pool.History...)
			if len(pool.History) > historyLimit {
				pool.History = pool.History[:historyLimit]
			}
		}
	}
	latest := events[len(events)-1]
	if latest.FloorMS > pool.Start {
		pool.Start = latest.FloorMS
	}
	pool.earlyResetFloorMS = latest.FloorMS
	pool.EarlyResetCount = len(events)
	pool.EarlyResetAt = latest.FloorMS
}

// resolveCycleQuotaLimitUntil resolves the expiration Reset timestamp for a
// temporary cycle-only soft limit override: explicit value if provided, else
// the family's active Gemini pool reset (or max active pool reset), else now+7d.
func (manager *Managed) resolveCycleQuotaLimitUntil(familyName string, explicit *int64) int64 {
	if explicit != nil && *explicit > 0 {
		return *explicit
	}
	nowMS := manager.now().UnixMilli()
	var bestGemini, bestAny int64
	if familyName != "" && manager.service != nil {
		if pools, err := manager.service.read(manager.service.path(familyName)); err == nil {
			for poolName, book := range pools {
				if book == nil || book.Current.Reset <= nowMS {
					continue
				}
				if poolName == "Gemini" && book.Current.Reset > bestGemini {
					bestGemini = book.Current.Reset
				}
				if book.Current.Reset > bestAny {
					bestAny = book.Current.Reset
				}
			}
		}
	}
	if familyName != "" && bestGemini == 0 {
		if snaps, err := readQuotaSnapshots(manager.dir); err == nil {
			for poolName, snap := range snaps[familyName] {
				if snap.Reset <= nowMS {
					continue
				}
				if poolName == "Gemini" && snap.Reset > bestGemini {
					bestGemini = snap.Reset
				}
				if snap.Reset > bestAny {
					bestAny = snap.Reset
				}
			}
		}
	}
	if bestGemini > 0 {
		return bestGemini
	}
	if bestAny > 0 {
		return bestAny
	}
	return nowMS + weekMS
}
