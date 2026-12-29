package family

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
)

const (
	earlyResetMinPrevUsed            = 10.0
	earlyResetMaxCurUsed             = 5.0
	earlyResetMinDrop                = 10.0
	earlyResetReason                 = "early_reset"
	earlyResetBucketMS               = int64(BucketSeconds) * 1000
	earlyResetNoteLow                = "重置刚起步 (<1%)，暂参考重置前单池基准"
	earlyResetNoteBlend              = "重置后平滑收敛中"
	earlyResetAnchorCleanUsedPct     = 1.0
	earlyResetFullLiveCleanUsedPct   = 3.0
	earlyResetHighReserveRatio       = 0.60
	earlyResetHighReserveMaxCleanPct = 2.0
	duplicateEarlyResetMaxGapMS      = int64(3 * time.Hour / time.Millisecond)
	duplicateEarlyResetPrevUsedTol   = 5.0
)

// earlyResetReadFloor returns the authoritative post-reset read timestamp floor
// for a cycle that has already applied an early reset. Because CycleFloorMS is
// snapped to an earlier 30-minute bucket boundary (<= FirstLowReadMS), a
// pre-reset reading from another source can fall in [CycleFloorMS, FirstLowReadMS).
// Once an early reset has been applied, cycle.FirstRead records FirstLowReadMS,
// so max(CycleFloorMS, FirstRead) separates pre-reset from post-reset readings.
func earlyResetReadFloor(cycle period) int64 {
	if cycle.CycleFloorMS <= 0 {
		return 0
	}
	if cycle.FirstRead > cycle.CycleFloorMS {
		return cycle.FirstRead
	}
	return cycle.CycleFloorMS
}

func archiveIsEmpty(h archive) bool {
	const tol = 1e-6
	if h.Estimate > tol {
		return false
	}
	for _, e := range h.Entries {
		if e.USD() > tol || e.TotalTokens() > 0 || e.Unpriced > 0 {
			return false
		}
	}
	for _, devs := range h.DeviceEntries {
		for _, e := range devs {
			if e.USD() > tol || e.TotalTokens() > 0 || e.Unpriced > 0 {
				return false
			}
		}
	}
	for _, m := range h.Members {
		if m.USD() > tol || m.TotalTokens > 0 || m.Amount.TotalTokens() > 0 || m.Unpriced > 0 {
			return false
		}
	}
	return true
}

func isDuplicateEmptyEarlyResetPair(newer, older archive) bool {
	if newer.Reason != earlyResetReason || older.Reason != earlyResetReason {
		return false
	}
	if newer.Reset <= 0 || newer.Reset != older.Reset {
		return false
	}
	if newer.Start != older.End || newer.End <= newer.Start {
		return false
	}
	if newer.End-newer.Start > duplicateEarlyResetMaxGapMS {
		return false
	}
	if !archiveIsEmpty(newer) {
		return false
	}
	if older.PrevUsed <= 0 || newer.PrevUsed <= 0 {
		return false
	}
	return math.Abs(newer.PrevUsed-older.PrevUsed) <= duplicateEarlyResetPrevUsedTol
}

func (book *ledger) hasDuplicateEmptyEarlyReset() bool {
	if book == nil || len(book.History) < 2 {
		return false
	}
	for i := 0; i < len(book.History)-1; i++ {
		if isDuplicateEmptyEarlyResetPair(book.History[i], book.History[i+1]) {
			return true
		}
	}
	return false
}

// compactDuplicateEmptyEarlyResets collapses contiguous empty same-reset
// early_reset archives caused by staggered official vs member reads during a
// single platform reset, extending the real pre-reset archive's End to match
// the newer boundary so CycleFloorMS and History stay contiguous.
func (book *ledger) compactDuplicateEmptyEarlyResets() bool {
	if !book.hasDuplicateEmptyEarlyReset() {
		return false
	}
	// Walk oldest-to-newest (book.History is newest-first) so consecutive
	// duplicate empty slices fold cleanly into the preceding real archive.
	merged := make([]archive, 0, len(book.History))
	for i := len(book.History) - 1; i >= 0; i-- {
		cur := book.History[i]
		if len(merged) > 0 && isDuplicateEmptyEarlyResetPair(cur, merged[len(merged)-1]) {
			merged[len(merged)-1].End = cur.End
			continue
		}
		merged = append(merged, cur)
	}
	if len(merged) == len(book.History) {
		return false
	}
	slices.Reverse(merged)
	book.History = merged
	return true
}

// refineOfficialEarlyResetWithLedger tightens an official early-reset boundary
// when the ledger already holds a verified non-conflicting pre-reset high
// member reading strictly between ev.PrevReadMS and the earliest observed
// post-reset low reading. This keeps pre-reset spend inside the pre-reset
// archive when official polling lags behind the actual reset boundary.
func refineOfficialEarlyResetWithLedger(book *ledger, ev earlyResetEvent) earlyResetEvent {
	if book == nil || ev.PrevReadMS <= 0 || ev.FirstLowReadMS <= ev.PrevReadMS {
		return ev
	}
	firstLowBound := ev.FirstLowReadMS
	if book.Current.hasValidPendingEarlyReset() &&
		book.Current.PendingLowAt > ev.PrevReadMS &&
		book.Current.PendingLowAt < firstLowBound &&
		book.Current.PendingLowMin <= earlyResetMaxCurUsed {
		firstLowBound = book.Current.PendingLowAt
	}
	considerLow := func(s sample) {
		if s.Used == nil || s.Conflict {
			return
		}
		if s.Read > ev.PrevReadMS && s.Read < firstLowBound &&
			*s.Used <= earlyResetMaxCurUsed && ev.PrevUsed-*s.Used >= earlyResetMinDrop {
			firstLowBound = s.Read
		}
	}
	for _, entry := range book.Current.Entries {
		considerLow(entry)
	}
	for _, devs := range book.Current.DeviceEntries {
		for _, dev := range devs {
			considerLow(dev)
		}
	}

	bestHighRead := ev.PrevReadMS
	bestHighUsed := ev.PrevUsed
	considerHigh := func(readMS int64, used float64) {
		if readMS <= bestHighRead || readMS >= firstLowBound {
			return
		}
		if !(used >= earlyResetMinPrevUsed && used <= 100) || math.IsNaN(used) || math.IsInf(used, 0) {
			return
		}
		if used-ev.FirstLowUsed < earlyResetMinDrop {
			return
		}
		bestHighRead = readMS
		bestHighUsed = used
	}
	if !book.Current.Conflict {
		considerHigh(book.Current.Read, book.Current.Used)
	}
	if book.Current.hasValidPendingEarlyReset() {
		considerHigh(book.Current.PendingHighRead, book.Current.PendingHighUsed)
	}
	for _, entry := range book.Current.Entries {
		if entry.Used != nil && !entry.Conflict {
			considerHigh(entry.Read, *entry.Used)
		}
	}
	for _, devs := range book.Current.DeviceEntries {
		for _, dev := range devs {
			if dev.Used != nil && !dev.Conflict {
				considerHigh(dev.Read, *dev.Used)
			}
		}
	}
	if bestHighRead > ev.PrevReadMS {
		ev.PrevReadMS = bestHighRead
		ev.PrevUsed = bestHighUsed
		ev.FloorMS = computeEarlyResetFloorMS(bestHighRead, firstLowBound)
	}
	return ev
}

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

// isBucketBeforeEarlyResetFloor is the single authoritative predicate deciding
// whether a 30-minute usage bucket belongs to the pre-reset archive.
// When floorMS is aligned to a 30-minute boundary this is equivalent to
// bucketAtSec*1000+earlyResetBucketMS <= floorMS; when a same-bucket early
// reset leaves floorMS unaligned inside a bucket, the straddling bucket is
// assigned consistently to the pre-reset archive across all read/aggregate paths.
func isBucketBeforeEarlyResetFloor(bucketAtSec, floorMS int64) bool {
	return floorMS > 0 && bucketAtSec*1000 < floorMS
}

// detectOfficialEarlyResets scans quota-official-*.jsonl for conservative
// full-pool resets occurring under the same natural Reset timestamp after
// afterFloorMS (prevUsed >= 10%, curUsed <= 5%, drop >= 10%).
func detectOfficialEarlyResets(dir, groupName, poolName string, reset, afterFloorMS int64) []earlyResetEvent {
	if dir == "" || groupName == "" || poolName == "" || reset <= 0 {
		return nil
	}
	raw := readOfficialQuotaHistoryForRead(dir, groupName, poolName, "early-reset")
	if len(raw) == 0 {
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
			if isBucketBeforeEarlyResetFloor(b.At, floorMS) {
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
		// Require the upload/collection timestamp (At) to be at or before floorMS
		// so a post-reset upload carrying a stale pre-reset quota Read timestamp
		// is never mistaken for a pre-reset model snapshot.
		ts := entry.At
		if ts <= 0 {
			ts = entry.Read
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
		amt := cloneAmount(entry.Amount)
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

// derivePostResetModels recovers exact post-reset per-model usage from a
// member's full-natural-cycle models and archived pre-reset models so models[]
// is never wiped to empty after an official early reset.
func derivePostResetModels(fullModels, preModels []ModelAmount, preUSD, postUSD float64) []ModelAmount {
	const tol = 1e-6
	if postUSD <= tol || len(fullModels) == 0 {
		return nil
	}
	var fullSum float64
	for _, m := range fullModels {
		fullSum += m.USD()
	}
	if len(preModels) == 0 {
		if preUSD <= tol || fullSum <= postUSD*1.05+0.01 {
			return slices.Clone(fullModels)
		}
		return nil
	}
	var preSum float64
	preByKey := make(map[string]ModelAmount, len(preModels))
	for _, pm := range preModels {
		key := strings.ToLower(strings.TrimSpace(pm.Model))
		if key == "" {
			continue
		}
		cur := preByKey[key]
		cur.Model = pm.Model
		cur.Input += pm.Input
		cur.Output += pm.Output
		cur.Cache += pm.Cache
		cur.InputTokens += pm.InputTokens
		cur.OutputTokens += pm.OutputTokens
		cur.CacheTokens += pm.CacheTokens
		cur.Unpriced += pm.Unpriced
		preByKey[key] = cur
		preSum += pm.USD()
	}
	// If the reported models already only cover the post-reset segment, keep them directly.
	if fullSum <= postUSD*1.05+0.05 && preSum > postUSD*1.5+0.01 {
		return slices.Clone(fullModels)
	}
	// Guard against legacy bloated preModels (e.g., where multi-device preModels
	// were accidentally summed twice) so valid post-reset models are not zeroed out.
	if preUSD > tol && preSum > preUSD*1.05+0.05 {
		scale := preUSD / preSum
		for key, pm := range preByKey {
			pm.Input *= scale
			pm.Output *= scale
			pm.Cache *= scale
			pm.InputTokens = int64(math.Round(float64(pm.InputTokens) * scale))
			pm.OutputTokens = int64(math.Round(float64(pm.OutputTokens) * scale))
			pm.CacheTokens = int64(math.Round(float64(pm.CacheTokens) * scale))
			preByKey[key] = pm
		}
		preSum = preUSD
	}
	diff := make([]ModelAmount, 0, len(fullModels))
	var diffSum float64
	for _, fm := range fullModels {
		key := strings.ToLower(strings.TrimSpace(fm.Model))
		pm := preByKey[key]
		inUSD := max(0.0, fm.Input-pm.Input)
		outUSD := max(0.0, fm.Output-pm.Output)
		cacheUSD := max(0.0, fm.Cache-pm.Cache)
		inTok := max(int64(0), fm.InputTokens-pm.InputTokens)
		outTok := max(int64(0), fm.OutputTokens-pm.OutputTokens)
		cacheTok := max(int64(0), fm.CacheTokens-pm.CacheTokens)
		unp := max(0, fm.Unpriced-pm.Unpriced)
		partUSD := inUSD + outUSD + cacheUSD
		if partUSD <= tol && inTok+outTok+cacheTok == 0 && unp == 0 {
			continue
		}
		diffSum += partUSD
		diff = append(diff, ModelAmount{
			Model: fm.Model,
			Amount: Amount{
				Input:        inUSD,
				Output:       outUSD,
				Cache:        cacheUSD,
				InputTokens:  inTok,
				OutputTokens: outTok,
				CacheTokens:  cacheTok,
				Unpriced:     unp,
			},
		})
	}
	if len(diff) == 0 {
		return nil
	}
	maxAllowed := postUSD*1.05 + 0.05
	if diffSum > maxAllowed {
		if diffSum <= postUSD*1.5+0.05 {
			scale := postUSD / diffSum
			for i := range diff {
				diff[i].Input *= scale
				diff[i].Output *= scale
				diff[i].Cache *= scale
			}
		} else {
			// Wildly inconsistent full vs pre snapshot: never emit models whose
			// sum exceeds postUSD.
			return nil
		}
	} else if diffSum > tol && math.Abs(diffSum-postUSD) > max(0.02, postUSD*0.05) {
		// Re-normalize tiny rounding or clock-boundary discrepancy to exact postUSD.
		if diffSum <= postUSD*1.5+0.05 && diffSum >= postUSD*0.5-0.05 {
			scale := postUSD / diffSum
			for i := range diff {
				diff[i].Input *= scale
				diff[i].Output *= scale
				diff[i].Cache *= scale
			}
		}
	}
	slices.SortFunc(diff, func(a, b ModelAmount) int {
		if d := cmp.Compare(b.USD(), a.USD()); d != 0 {
			return d
		}
		return cmp.Compare(a.Model, b.Model)
	})
	return diff
}

func (book *ledger) archivedPreResetForDevice(reset int64, memberKey, devID string) (Amount, bool) {
	if book == nil || reset <= 0 || memberKey == "" || devID == "" {
		return Amount{}, false
	}
	var sum Amount
	found := false
	for _, h := range book.History {
		if h.Reason != earlyResetReason || h.Reset != reset {
			continue
		}
		if h.DeviceEntries != nil {
			if devs := h.DeviceEntries[memberKey]; len(devs) > 0 {
				if entry, ok := devs[devID]; ok {
					sum.add(entry.Amount)
					found = true
				}
				continue
			}
		}
		if devID == defaultDeviceID {
			if entry, ok := h.Entries[memberKey]; ok {
				sum.add(entry.Amount)
				found = true
			}
		}
	}
	return sum, found
}

// buildMemberPostResetView computes the isolated post-reset per-device and
// merged member samples for a ledger with CycleFloorMS > 0, deriving clean
// post-reset per-model breakdowns at device granularity first and falling back
// to member granularity only when device archives lack models.
func (book *ledger) buildMemberPostResetView(memberKey string, fullDevs map[string]sample, fullEntry sample, effSince int64, fresh int64) (postDevs map[string]sample, postEntry sample, preAmt Amount, hasPre bool) {
	cycle := book.Current
	poolFloor := cycle.CycleFloorMS
	preAmt, hasPre = book.archivedPreResetForMember(cycle.Reset, memberKey)
	if !hasPre && len(fullEntry.Buckets) > 0 {
		var preBuckets []UsageBucket
		for _, b := range fullEntry.Buckets {
			if isBucketBeforeEarlyResetFloor(b.At, poolFloor) {
				preBuckets = append(preBuckets, b)
			}
		}
		if len(preBuckets) > 0 {
			preAmt = sumBucketsAmount(preBuckets)
			hasPre = preAmt.USD() > 0 || preAmt.TotalTokens() > 0
		}
	}

	if len(fullDevs) > 0 {
		fullDevs = dedupRevokedOverlapDevices(fullDevs)
		postDevs = make(map[string]sample, len(fullDevs))
		for devID, devSample := range fullDevs {
			cs, _ := clipSampleUsageSinceWithFloor(devSample, effSince, poolFloor)
			if cs.USD() <= 1e-6 {
				cs.Models = nil
			} else if len(cs.Models) == 0 && len(devSample.Models) > 0 {
				preDev, hasPreDev := book.archivedPreResetForDevice(cycle.Reset, memberKey, devID)
				if hasPreDev && len(preDev.Models) > 0 && modelsUSD(preDev.Models) <= preDev.USD()*1.05+0.05 {
					cs.Models = derivePostResetModels(devSample.Models, preDev.Models, preDev.USD(), cs.USD())
				} else if !hasPreDev || preDev.USD() <= 1e-6 {
					if modelsUSD(devSample.Models) <= cs.USD()*1.05+0.05 {
						cs.Models = slices.Clone(devSample.Models)
					}
				}
			} else if len(cs.Models) > 0 && modelsUSD(cs.Models) > cs.USD()*1.05+0.05 {
				cs.Models = nil
			}
			postDevs[devID] = cs
		}
		postEntry = mergeDeviceSamplesWithFresh(postDevs, fresh)
	} else {
		postEntry, _ = clipSampleUsageSinceWithFloor(fullEntry, effSince, poolFloor)
		postDevs = fullDevs
	}

	if postEntry.USD() <= 1e-6 {
		postEntry.Models = nil
	} else if len(fullEntry.Models) > 0 {
		gotSum := modelsUSD(postEntry.Models)
		if len(postEntry.Models) == 0 || gotSum < postEntry.USD()*0.5-0.05 {
			derived := derivePostResetModels(fullEntry.Models, preAmt.Models, preAmt.USD(), postEntry.USD())
			if modelsUSD(derived) > gotSum+1e-6 {
				postEntry.Models = derived
			}
		}
		if modelsUSD(postEntry.Models) > postEntry.USD()*1.05+0.05 {
			postEntry.Models = nil
		}
	}
	return postDevs, postEntry, preAmt, hasPre
}

func (book *ledger) archivedPreResetForMember(reset int64, memberKey string) (Amount, bool) {
	if book == nil || reset <= 0 || memberKey == "" {
		return Amount{}, false
	}
	var sum Amount
	found := false
	for _, h := range book.History {
		if h.Reason != earlyResetReason || h.Reset != reset {
			continue
		}
		if entry, ok := h.Entries[memberKey]; ok {
			sum.add(entry.Amount)
			found = true
		}
	}
	return sum, found
}

func (book *ledger) earlyResetFloorsForReset(reset int64) []int64 {
	if book == nil || reset <= 0 {
		return nil
	}
	var floors []int64
	for _, h := range book.History {
		if h.Reason == earlyResetReason && h.Reset == reset && h.End > 0 {
			floors = append(floors, h.End)
		}
	}
	if book.Current.Reset == reset && book.Current.CycleFloorMS > 0 && !slices.Contains(floors, book.Current.CycleFloorMS) {
		floors = append(floors, book.Current.CycleFloorMS)
	}
	slices.Sort(floors)
	return slices.Compact(floors)
}

// applyEarlyResetToLedger archives the pre-reset segment [prevStart, ev.FloorMS)
// as an early_reset entry in book.History and advances book.Current.CycleFloorMS
// WITHOUT destructively erasing pre-reset buckets or models[] from book.Current.
// All post-reset math is isolated logically at read/aggregate time via CycleFloorMS.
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
	if readFloor := earlyResetReadFloor(book.Current); readFloor > 0 {
		if ev.FloorMS <= book.Current.CycleFloorMS {
			return false
		}
		if ev.PrevReadMS > 0 && ev.PrevReadMS <= readFloor {
			return false
		}
	}
	cycle := book.Current
	prevStart := cycle.CycleFloorMS
	if prevStart <= 0 {
		prevStart = cycle.Reset - weekMS
	}

	preEntries := map[string]sample{}
	preDevs := map[string]map[string]sample{}

	memberByKey := map[string]string{}
	memberSinceByKey := map[string]int64{}
	if groupSpec != nil {
		for _, m := range groupSpec.Members {
			key := digest(m.Name)
			memberByKey[key] = m.Name
			if effSince := memberEffectiveUsageSince(groupSpec, m); effSince > 0 {
				memberSinceByKey[key] = effSince
			}
		}
	}

	keys := slices.Sorted(maps.Keys(cycle.Entries))
	var preTotalUSD float64
	for _, memberKey := range keys {
		effSince := memberSinceByKey[memberKey]
		if effSince > 0 && effSince >= ev.FloorMS {
			continue
		}
		devs := cycle.memberDevices(memberKey)
		if len(devs) == 0 {
			continue
		}
		devs = dedupRevokedOverlapDevices(devs)
		var preModels []ModelAmount
		var preUnpriced int
		var hasPreSnap bool
		if memberName := memberByKey[memberKey]; memberName != "" {
			preModels, preUnpriced, hasPreSnap = srv.findPreResetQuotaSnapshot(groupName, memberName, poolName, cycle.Reset, ev.FloorMS)
		}
		priorArch, hasPriorArch := book.archivedPreResetForMember(cycle.Reset, memberKey)
		mPreDevs := map[string]sample{}
		var mixedDevIDs []string
		for devID, s := range devs {
			// Enforce both the member's authoritative usageSince cutoff and any prior
			// early-reset floor [prevStart, ev.FloorMS) so pre-join spend and earlier
			// archived segments never leak into the pre-reset archive.
			segSample := s
			if effSince > 0 || cycle.CycleFloorMS > 0 {
				segSample, _ = clipSampleUsageSinceWithFloor(s, effSince, cycle.CycleFloorMS)
			}
			// Check whether this device has both pre- and post-reset buckets.
			var hasPreB, hasPostB bool
			var preBucketUSD float64
			for _, b := range segSample.Buckets {
				if isBucketBeforeEarlyResetFloor(b.At, ev.FloorMS) {
					hasPreB = true
					preBucketUSD += b.USD()
				} else {
					hasPostB = true
				}
			}
			isMixed := hasPreB && hasPostB
			if isMixed {
				mixedDevIDs = append(mixedDevIDs, devID)
			}
			// Only pass the member-wide quota snapshot directly to a device when
			// there is a single device AND the snapshot matches that device's pre-reset USD.
			// Never copy a member-wide snapshot onto individual devices in multi-device setups
			// (which would double-count other devices' models when merging!).
			useDevSnap := len(devs) == 1 && hasPreSnap && math.Abs(modelsUSD(preModels)-preBucketUSD) <= max(0.05, preBucketUSD*0.05)
			var preS sample
			if useDevSnap {
				preS, _ = splitSampleAtFloor(segSample, ev.FloorMS, preModels, preUnpriced, true)
			} else {
				preS, _ = splitSampleAtFloor(segSample, ev.FloorMS, nil, 0, false)
			}
			if len(preS.Models) == 0 && preS.USD() > 0 && hasPriorArch && len(s.Models) > 0 {
				preDevPrior, hasPriorDev := book.archivedPreResetForDevice(cycle.Reset, memberKey, devID)
				if hasPriorDev {
					preS.Models = derivePostResetModels(s.Models, preDevPrior.Models, preDevPrior.USD(), preS.USD())
				} else if len(devs) == 1 {
					preS.Models = derivePostResetModels(s.Models, priorArch.Models, priorArch.USD(), preS.USD())
				}
			}
			if preS.USD() > 0 || preS.Unpriced > 0 || preS.TotalTokens() > 0 {
				mPreDevs[devID] = preS
			}
		}
		if len(mPreDevs) > 0 {
			// For multi-device members with a clean member-wide pre-reset snapshot,
			// recover exact residual preModels if exactly one device had mixed buckets,
			// and keep member-level mergedPre.Models exact without double-counting.
			mergedPre := mergeDeviceSamples(mPreDevs)
			if len(devs) > 1 && hasPreSnap && len(preModels) > 0 &&
				math.Abs(modelsUSD(preModels)-mergedPre.USD()) <= max(0.05, mergedPre.USD()*0.05) {
				if len(mixedDevIDs) == 1 {
					soleMixed := mixedDevIDs[0]
					if mixedPre, ok := mPreDevs[soleMixed]; ok && mixedPre.USD() > 1e-6 {
						var others Amount
						for otherID, otherPre := range mPreDevs {
							if otherID == soleMixed {
								continue
							}
							others.add(otherPre.Amount)
						}
						if exactMixed := derivePostResetModels(preModels, others.Models, others.USD(), mixedPre.USD()); len(exactMixed) > 0 {
							mixedPre.Models = exactMixed
							mPreDevs[soleMixed] = mixedPre
							mergedPre = mergeDeviceSamples(mPreDevs)
						}
					}
				}
				if math.Abs(modelsUSD(mergedPre.Models)-mergedPre.USD()) > max(0.05, mergedPre.USD()*0.05) {
					mergedPre.Models = slices.Clone(preModels)
					mergedPre.Unpriced = preUnpriced
				}
			}
			preDevs[memberKey] = mPreDevs
			preEntries[memberKey] = mergedPre
			preTotalUSD += mergedPre.USD()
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

	// Non-destructive update: keep full natural-cycle Entries & DeviceEntries intact;
	// advance CycleFloorMS so reporting/math logically splits pre- vs post-reset.
	next := cycle
	next.CycleFloorMS = ev.FloorMS
	next.Recovered = false
	next.Conflict = false
	next.clearPendingEarlyReset()
	resetBound := max(ev.FloorMS, ev.FirstLowReadMS)
	next.FirstRead = resetBound
	if next.Read < resetBound || (next.Read == resetBound && next.Used >= earlyResetMinPrevUsed) {
		next.Read = resetBound
		next.Used = ev.FirstLowUsed
		// A member reading strictly after resetBound may have been held back
		// from updating cycle.Read/Used while waiting for early-reset
		// confirmation. Once the early reset is applied, promote the latest
		// valid post-reset member reading so cycle.Read/Used stay current.
		bestRead := next.Read
		bestUsed := next.Used
		bestFound := false
		bestConflict := false
		for _, entry := range next.Entries {
			if entry.Used == nil || entry.Conflict || entry.Read <= next.Read {
				continue
			}
			switch {
			case !bestFound || entry.Read > bestRead:
				bestRead = entry.Read
				bestUsed = *entry.Used
				bestFound = true
				bestConflict = false
			case entry.Read == bestRead && *entry.Used != bestUsed:
				bestConflict = true
			}
		}
		if bestFound {
			next.Read = bestRead
			next.Used = bestUsed
			next.Conflict = bestConflict
		}
	}
	book.Current = next
	book.Pending = nil
	return true
}

func (srv *Server) reconcileLedgerEarlyResets(groupName, poolName string, book *ledger, groupSpec *group, capX float64) bool {
	if book == nil || book.Current.Reset <= 0 {
		return false
	}
	changed := book.compactDuplicateEmptyEarlyResets()
	if srv == nil || srv.dir == "" {
		return changed
	}
	events := detectOfficialEarlyResets(srv.dir, groupName, poolName, book.Current.Reset, earlyResetReadFloor(book.Current))
	if len(events) == 0 {
		return changed
	}
	for _, ev := range events {
		ev = refineOfficialEarlyResetWithLedger(book, ev)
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

func formatEarlyResetBreakdownNote(baseNote string, usedAnchor, blended bool, archivedUSD, singleEst, cycleEst float64) string {
	var parts []string
	if usedAnchor {
		parts = append(parts, earlyResetNoteLow)
	} else if blended {
		parts = append(parts, earlyResetNoteBlend)
	} else if baseNote != "" {
		parts = append(parts, baseNote)
	}
	parts = append(parts, fmt.Sprintf("本周期含提前重置 · 重置前归档 $%.2f + 重置后整窗 $%.0f = 合计 $%.0f", archivedUSD, singleEst, cycleEst))
	return strings.Join(parts, " · ")
}

func poolCleanUsedForEarlyReset(pool *Pool) (rawUsed, reserve, cleanUsed float64) {
	if pool == nil || pool.Used == nil || math.IsNaN(*pool.Used) || math.IsInf(*pool.Used, 0) {
		return 0, 0, 0
	}
	rawUsed = *pool.Used
	resTotal := max(pool.reserve.rawTotal, pool.reserve.total)
	if resTotal == 0 && pool.activeReserve > 0 {
		resTotal = pool.activeReserve
	}
	if !pool.reserve.leakSuspect && resTotal > 0 && rawUsed-resTotal >= minReservedUsedLeft {
		reserve = resTotal
	}
	cleanUsed = max(0.0, rawUsed-reserve)
	return rawUsed, reserve, cleanUsed
}

// resolveEarlyResetSinglePoolEstimate computes a noise-resistant post-reset
// single-pool estimate by evaluating NET reserve-free consumption cleanUsed
// rather than rawUsed:
//   - cleanUsed < 1% (or open reservations dominate >= 60% of rawUsed while
//     cleanUsed < 2%): anchored to priorSingleEst during genuine cold-start micro-spend.
//   - 1% <= cleanUsed < 3%: smoothly blends priorSingleEst -> liveSingleEst
//     with w = (cleanUsed - 1.0) / 2.0 (no restCount == 0 cap).
//   - cleanUsed >= 3%: 100% pure reserve-cleaned liveSingleEst.
func resolveEarlyResetSinglePoolEstimate(pool *Pool, liveSingleEst, priorSingleEst float64) (effSingle float64, usedAnchor, blended bool, liveWeight float64) {
	if priorSingleEst <= 0 {
		return roundMoney2(liveSingleEst), false, false, 1.0
	}
	if liveSingleEst <= 0 {
		return roundMoney2(priorSingleEst), true, false, 0.0
	}
	rawUsed, reserve, cleanUsed := poolCleanUsedForEarlyReset(pool)
	highReserveNoise := reserve > 0 && rawUsed > 0 && (reserve/rawUsed >= earlyResetHighReserveRatio) && cleanUsed < earlyResetHighReserveMaxCleanPct
	if cleanUsed < earlyResetAnchorCleanUsedPct || highReserveNoise {
		return roundMoney2(priorSingleEst), true, false, 0.0
	}
	if cleanUsed < earlyResetFullLiveCleanUsedPct {
		w := (cleanUsed - earlyResetAnchorCleanUsedPct) / (earlyResetFullLiveCleanUsedPct - earlyResetAnchorCleanUsedPct)
		w = max(0.0, min(1.0, w))
		if w <= 1e-6 {
			return roundMoney2(priorSingleEst), true, false, 0.0
		}
		eff := roundMoney2((1.0-w)*priorSingleEst + w*liveSingleEst)
		return eff, false, true, w
	}
	return roundMoney2(liveSingleEst), false, false, 1.0
}

func sameCycleEarlyResetStats(pool *Pool) (archivedUSD, latestArchEst float64, earlyCount int, latestEarlyAt int64, floors []int64) {
	if pool == nil || pool.Reset <= 0 {
		return 0, 0, 0, 0, nil
	}
	for _, h := range pool.History {
		if h.Reason != earlyResetReason || h.Reset != pool.Reset {
			continue
		}
		earlyCount++
		archivedUSD += h.USD()
		if h.End > 0 {
			floors = append(floors, h.End)
		}
		if h.End > latestEarlyAt {
			latestEarlyAt = h.End
			if h.Estimate > 0 {
				latestArchEst = roundMoney2(h.Estimate)
			}
		} else if latestArchEst == 0 && h.Estimate > 0 {
			latestArchEst = roundMoney2(h.Estimate)
		}
	}
	slices.Sort(floors)
	floors = slices.Compact(floors)
	return roundMoney2(archivedUSD), latestArchEst, earlyCount, latestEarlyAt, floors
}

// applyEarlyResetCycleSummary overlays early-reset archive totals onto the
// pool's display fields strictly AFTER all single-pool math (active_reserve,
// leak detection, member WindowPct, QuotaLimitUsedPct, timelines) has finished.
func applyEarlyResetCycleSummary(pool *Pool, singleEst float64) {
	if pool == nil || pool.Reset <= 0 {
		return
	}
	archivedUSD, latestArchEst, earlyCount, latestEarlyAt, floors := sameCycleEarlyResetStats(pool)
	if earlyCount == 0 {
		pool.ArchivedPreResetUSD = 0
		pool.SinglePoolEstimate = 0
		pool.CycleEstimate = 0
		pool.EarlyResetCount = 0
		pool.EarlyResetAt = 0
		pool.EarlyResets = nil
		pool.CycleStart = 0
		return
	}

	effSingle, usedAnchor, blended, _ := resolveEarlyResetSinglePoolEstimate(pool, singleEst, latestArchEst)

	pool.EarlyResetCount = earlyCount
	pool.EarlyResetAt = latestEarlyAt
	pool.EarlyResets = floors
	if pool.CycleStart <= 0 && pool.Reset > 0 {
		pool.CycleStart = pool.Reset - weekMS
	}
	pool.ArchivedPreResetUSD = archivedUSD
	if effSingle > 0 {
		effSingle = roundMoney2(effSingle)
		cycleEst := roundMoney2(archivedUSD + effSingle)
		pool.SinglePoolEstimate = effSingle
		pool.CycleEstimate = cycleEst
		pool.Estimate = cycleEst
		if usedAnchor {
			pool.EstimateBasis = EstimateBasisPriorCycle
			pool.EstimateBias = EstimateBiasUncertain
		} else if blended {
			pool.EstimateBias = EstimateBiasUncertain
		} else if latestArchEst > 0 && effSingle <= latestArchEst*1.30 && pool.EstimateBias == EstimateBiasHigh {
			// Guard: a clean post-reset single-pool estimate at or below 1.30x of
			// the pre-reset steady baseline can never be labeled "high" / "明显偏高".
			// Compare effSingle (NOT cycleEst) against latestArchEst and preserve any
			// active reserve deduction note when reserve > 0.
			bias, note := classifyEstimateBiasWithBaseline(pool, pool.EstimateBasis, effSingle, latestArchEst, poolHasPrejoinSuspect(pool, latestArchEst, pool.ownerEmail))
			if bias == EstimateBiasHigh && effSingle <= latestArchEst*1.30 {
				bias = EstimateBiasUncertain
				note = ""
			}
			rawUsed, rawReserve, _ := poolCleanUsedForEarlyReset(pool)
			reserve := capEffectiveReserve(rawUsed, rawReserve)
			if !pool.reserve.leakSuspect && reserve > 0 && rawUsed > 0 {
				spend := pool.AtRead
				if spend <= 0 {
					spend = pool.Total.USD()
				}
				if spend > 0 {
					meta := pool.reserve
					if reserve+1e-6 < min(rawReserve, maxActiveReserve) {
						meta.capped = true
						meta.same = math.Round(min(meta.same, reserve)*100) / 100
						meta.carry = math.Round(max(0, reserve-meta.same)*100) / 100
					}
					meta.total = reserve
					note = reservedNote(note, meta, roundMoney2(spend/(rawUsed/100.0)))
				}
			}
			pool.EstimateBias = bias
			pool.EstimateNote = note
		}
		pool.EstimateNote = formatEarlyResetBreakdownNote(pool.EstimateNote, usedAnchor, blended, archivedUSD, effSingle, cycleEst)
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
	floors := make([]int64, 0, len(events))
	for _, ev := range events {
		if ev.FloorMS > 0 {
			floors = append(floors, ev.FloorMS)
		}
	}
	slices.Sort(floors)
	floors = slices.Compact(floors)
	if latest.FloorMS > pool.Start {
		pool.Start = latest.FloorMS
	}
	pool.CycleStart = pool.Reset - weekMS
	pool.earlyResetFloorMS = latest.FloorMS
	pool.EarlyResetCount = len(events)
	pool.EarlyResetAt = latest.FloorMS
	pool.EarlyResets = floors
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
