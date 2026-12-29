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
)

// Active quota reservations and multi-layer cross-validation on Antigravity's
// Gemini pool.
//
// Calibrated against official samples: real spend that moves weekly used% by x
// moves 5h sessionUsed% by sessionScale·x (4x).
//   - A new weekly+5h active-window reservation adds +1.00 to both meters, so
//     q = used - sessionUsed/sessionScale jumps by +0.75 (1 - 1/sessionScale).
//   - A session-only precharge (seen when weekly already holds an active slot
//     or at 5h reset) adds +1.00 only to sessionUsed%, lowering q by -0.25
//     while weekly used% does not drop. We neutralize those negative spikes so
//     they neither lower qMin nor falsely cancel an open weekly reservation.
//   - When a weekly reservation survives a 5h sessionReset, the 5h meter
//     resets while the weekly +1.00% stays on used%. Layer 2 carries that
//     residual reserve (R_carry) across windows within a bounded TTL, capped
//     with R_same at maxActiveReserve, and releases it immediately on a drop,
//     refund below the new session's starting q, rest settlement, or ΔtotalUSD
//     absorption.
const (
	sessionScale                = 4.0
	reserveStep                 = 1 - 1/sessionScale // 0.75 of q per +1.00 reservation
	reserveUnit                 = 1.0                // what one reservation adds to weekly used%
	reserveRoundUp              = 0.2                // a step of 0.8+ counts as a whole reservation
	maxActiveReserve            = 5.0                // never take off more than this many points
	maxSessionOnlyBias          = 2.5                // cap neutralized session-only -0.25 shifts per 5h window
	minReserveSamples           = 3                  // samples in the current session
	reserveUsedSlack            = 0.05               // exact official match slack
	reserveReadSlackMS          = int64(20 * 60 * 1000)
	reserveBridgeSlackMS        = int64(25 * 60 * 1000) // member-side reading bridge freshness
	reserveClockSkewMS          = int64(5 * 60 * 1000)  // small negative age tolerance for clock skew / polling offset
	reserveBridgeDropSlack      = 0.10                  // member used% may sit slightly below official
	reserveBridgeRefundMin      = 0.70                  // member drop >= 0.7% releases whole reserve unit(s)
	reserveCarryTTLMS           = int64(6 * 60 * 60 * 1000)
	minReserveMembers           = 2 // concurrent members; one member is never corrected
	minReservedUsedLeft         = 1.0
	lowUsedReserveCapThreshold  = 15.0 // apply relative reserve cap below 15% used
	lowUsedReserveFullUnlockPct = 20.0 // smoothly unlock full maxActiveReserve by 20% used
	lowUsedReserveRampSpan      = 4.0  // smooth ramp span above minReservedUsedLeft (1% -> 5%)
	maxLowUsedReserveRatio      = 0.20 // <= 20% of used% bounds denominator blowup to <= +25%
	restMaxSessionUsed          = 0.5
	slopeMinDurationMS          = int64(3 * 60 * 60 * 1000)
	slopeMinDeltaUsed           = 1.0
	leakMinExcessUsed           = 1.5
	leakFallbackMinExcessUsed   = 2.5  // conservative threshold for fSlope / earlyReset fallback baselines
	leakReserveMargin           = 0.75 // margin above active reserve for fRest leak checks
	leakFallbackReserveMargin   = 1.0  // conservative margin above active reserve for fallback baselines
	leakPrevWindowLookbackMS    = int64(6 * 60 * 60 * 1000)
)

// capEffectiveReserve bounds the active reservation deduction against used%.
// It always preserves used - capped >= minReservedUsedLeft (1.0%) and caps
// deductions in the low-used% regime (<= 20% of used% below 15%, smoothly
// ramping from 0 at 1% to 20% at 5%, and from 3% at 15% to maxActiveReserve at 20%)
// so low-denominator estimates cannot be amplified past +25%.
func capEffectiveReserve(used, reserve float64) float64 {
	if used <= minReservedUsedLeft || reserve <= 0 || math.IsNaN(used) || math.IsInf(used, 0) || math.IsNaN(reserve) || math.IsInf(reserve, 0) {
		return 0
	}
	var ratioCap float64
	switch {
	case used < minReservedUsedLeft+lowUsedReserveRampSpan:
		ramp := (used - minReservedUsedLeft) / lowUsedReserveRampSpan
		ratioCap = used * maxLowUsedReserveRatio * ramp
	case used <= lowUsedReserveCapThreshold:
		ratioCap = used * maxLowUsedReserveRatio
	case used < lowUsedReserveFullUnlockPct:
		baseCap := lowUsedReserveCapThreshold * maxLowUsedReserveRatio
		t := (used - lowUsedReserveCapThreshold) / (lowUsedReserveFullUnlockPct - lowUsedReserveCapThreshold)
		ratioCap = baseCap + t*(maxActiveReserve-baseCap)
	default:
		ratioCap = maxActiveReserve
	}
	capped := min(reserve, maxActiveReserve, used-minReservedUsedLeft, ratioCap)
	capped = math.Round(capped*100) / 100
	if capped < reserveUnit/2 || used-capped < minReservedUsedLeft-1e-9 {
		return 0
	}
	return capped
}

// supportsActiveReserveModel reports whether the given model pool has a
// calibrated 4:1 active-window reservation model (currently Gemini only).
func supportsActiveReserveModel(poolName string) bool {
	return strings.EqualFold(strings.TrimSpace(poolName), "Gemini")
}

// reserveEstimate holds internal multi-layer cross-validation results.
// It is never serialized to JSON so strict clients (agy-usage 0.4.17) are unaffected.
type reserveEstimate struct {
	same          float64
	carry         float64
	total         float64
	rawTotal      float64
	capped        bool
	fromOfficial  bool
	bridged       bool
	memberDropped bool
	officialUsed  float64
	officialRead  int64
	sessionReset  int64
	usedAtFloor   float64
	qAdj          float64
	// Layer 3: three-way steady-state validation
	fRest          float64
	restCount      int
	fSlope         float64
	slopeHours     float64
	slopeDeltaUsed float64
	fLiveClean     float64
	consistency    string // "converged" | "mild_deviation" | "strong_deviation" | ""
	// Layer 4: real leak/unreport/proxy risk (never mask as reservation)
	leakSuspect   bool
	leakDeltaUsed float64
	leakDeltaSess float64
	leakGapUSD    float64
	leakDetail    string
}

type sampleReserveState struct {
	read        int64
	used        float64
	sessionUsed float64
	sessReset   int64
	qRaw        float64
	qAdj        float64
	same        float64
	carry       float64
	rawSame     float64
	rawCarry    float64
	total       float64
	rawTotal    float64
	capped      bool
	usedAtFloor float64
	sessCount   int
}

type usdTimelinePoint struct {
	at  int64
	usd float64
}

type poolUSDLookup struct {
	points                 []usdTimelinePoint
	fromBuckets            bool
	allSpendingHaveBuckets bool
	cycleStartMS           int64
	obs                    []QuotaObservation
	memberJoinAt           map[string]int64
	ownerEmail             string
}

func obsUSDLookup(obs []QuotaObservation) func(int64) (float64, bool) {
	return func(at int64) (float64, bool) {
		if len(obs) == 0 || at <= 0 {
			return 0, false
		}
		bestDiff := int64(20 * 60 * 1000)
		bestUSD := 0.0
		found := false
		for _, o := range obs {
			if o.USD == nil || *o.USD <= 0 || o.At <= 0 {
				continue
			}
			diff := o.At - at
			if diff < 0 {
				diff = -diff
			}
			if diff <= bestDiff {
				bestDiff = diff
				bestUSD = *o.USD
				found = true
			}
		}
		return bestUSD, found
	}
}

// newPoolUSDLookup builds a cumulative USD lookup anchored to exact 30-minute
// member buckets (Priority 1) or pool.UsageTimeline (Priority 2), falling back
// to pool.Observations (Priority 3) only when no bucket timeline is available.
func newPoolUSDLookup(pool *Pool) poolUSDLookup {
	return newPoolUSDLookupFiltered(pool, nil, "")
}

// newPoolUSDLookupFiltered is like newPoolUSDLookup but skips buckets strictly
// predating a late-joining non-owner member's join timestamp so backfilled
// pre-join buckets never corrupt historical baseline observations.
func newPoolUSDLookupFiltered(pool *Pool, memberJoinAt map[string]int64, ownerEmail string) poolUSDLookup {
	if pool == nil {
		return poolUSDLookup{}
	}
	cycleStart := pool.Start
	if cycleStart == 0 && pool.Reset > 0 {
		cycleStart = pool.Reset - weekMS
	}
	minAt := int64(0)
	if cycleStart > 0 && pool.earlyResetFloorMS == 0 {
		minAt = cycleStart/1000 - BucketSeconds
	}
	bucketDurMS := int64(BucketSeconds) * 1000
	ownerNorm := strings.ToLower(strings.TrimSpace(ownerEmail))

	merged := map[int64]float64{}
	var tailAt int64
	hasAnyBuckets := false
	allSpendingHaveBuckets := true
	skippedPrejoin := false
	for _, m := range pool.Members {
		if m.Coverage == "exempt" {
			continue
		}
		var memberBucketFloorMS int64
		if len(memberJoinAt) > 0 && cycleStart > 0 {
			nameNorm := strings.ToLower(strings.TrimSpace(m.Name))
			isOwner := ownerNorm != "" && nameNorm == ownerNorm
			if !isOwner {
				if joinAt := memberJoinAt[nameNorm]; joinAt > cycleStart+prejoinMinJoinDelayMS {
					memberBucketFloorMS = joinAt - prejoinBucketGraceMS
				}
			}
		}
		if len(m.buckets) > 0 {
			hasAnyBuckets = true
			if m.At > tailAt {
				tailAt = m.At
			}
			for _, b := range m.buckets {
				if b.At <= 0 || (minAt > 0 && b.At < minAt) || (pool.Reset > 0 && b.At*1000 >= pool.Reset) {
					continue
				}
				if pool.earlyResetFloorMS > 0 && b.At*1000+bucketDurMS <= pool.earlyResetFloorMS {
					continue
				}
				if memberBucketFloorMS > 0 && b.At*1000 < memberBucketFloorMS {
					if b.USD() > 0 {
						skippedPrejoin = true
					}
					continue
				}
				if u := b.USD(); u > 0 {
					merged[b.At] += u
				}
			}
		} else if m.USD() > 0 {
			allSpendingHaveBuckets = false
		}
	}

	if hasAnyBuckets && len(merged) > 0 {
		ats := slices.Sorted(maps.Keys(merged))
		pts := make([]usdTimelinePoint, 0, len(ats)*2+2)
		if cycleStart > 0 {
			pts = append(pts, usdTimelinePoint{at: cycleStart, usd: 0})
		}
		var cum float64
		for _, sec := range ats {
			amt := merged[sec]
			if amt <= 0 {
				continue
			}
			bStart := sec * 1000
			if cycleStart > 0 && bStart < cycleStart {
				bStart = cycleStart
			}
			bEnd := (sec + BucketSeconds) * 1000
			if pool.Reset > 0 && bEnd > pool.Reset {
				bEnd = pool.Reset
			}
			if tailAt > 0 && bEnd > tailAt && bStart <= tailAt {
				bEnd = max(bStart, tailAt)
			}
			if bEnd <= bStart {
				bEnd = bStart + 1000
			}
			if len(pts) == 0 || bStart > pts[len(pts)-1].at {
				pts = append(pts, usdTimelinePoint{at: bStart, usd: cum})
			}
			cum += amt
			if len(pts) > 0 && bEnd == pts[len(pts)-1].at {
				pts[len(pts)-1].usd = cum
			} else {
				pts = append(pts, usdTimelinePoint{at: bEnd, usd: cum})
			}
		}
		if allSpendingHaveBuckets && !skippedPrejoin && pool.Total.USD() > cum+0.005 && len(pts) > 0 {
			finalAt := max(pts[len(pts)-1].at, tailAt, pool.Read)
			if pool.Reset > 0 && finalAt >= pool.Reset {
				finalAt = pts[len(pts)-1].at
			}
			if finalAt == pts[len(pts)-1].at {
				pts[len(pts)-1].usd = pool.Total.USD()
			} else {
				pts = append(pts, usdTimelinePoint{at: finalAt, usd: pool.Total.USD()})
			}
		}
		if len(pts) > 0 && pts[len(pts)-1].usd > 0 {
			return poolUSDLookup{
				points:                 pts,
				fromBuckets:            true,
				allSpendingHaveBuckets: allSpendingHaveBuckets,
				cycleStartMS:           cycleStart,
				obs:                    pool.Observations,
				memberJoinAt:           memberJoinAt,
				ownerEmail:             ownerEmail,
			}
		}
	}

	if len(pool.UsageTimeline) > 0 {
		pts := make([]usdTimelinePoint, 0, len(pool.UsageTimeline))
		for _, pt := range pool.UsageTimeline {
			if pt.At <= 0 {
				continue
			}
			pts = append(pts, usdTimelinePoint{at: pt.At, usd: pt.USD})
		}
		slices.SortStableFunc(pts, func(a, b usdTimelinePoint) int {
			return cmp.Compare(a.at, b.at)
		})
		if len(pts) > 0 && pts[len(pts)-1].usd > 0 {
			return poolUSDLookup{
				points:                 pts,
				fromBuckets:            true,
				allSpendingHaveBuckets: allSpendingHaveBuckets,
				cycleStartMS:           cycleStart,
				obs:                    pool.Observations,
				memberJoinAt:           memberJoinAt,
				ownerEmail:             ownerEmail,
			}
		}
	}

	return poolUSDLookup{
		cycleStartMS: cycleStart,
		obs:          pool.Observations,
		memberJoinAt: memberJoinAt,
		ownerEmail:   ownerEmail,
	}
}

// newPoolCycleUSDLookup builds a full-natural-cycle cumulative USD lookup
// spanning [pool.Reset - weekMS, pool.Reset) using member fullBuckets (pre-reset
// + post-reset) for full-cycle chart display without affecting post-reset math.
func newPoolCycleUSDLookup(pool *Pool) poolUSDLookup {
	if pool == nil || pool.Reset <= 0 {
		return poolUSDLookup{}
	}
	cycleStart := pool.CycleStart
	if cycleStart <= 0 {
		cycleStart = pool.Reset - weekMS
	}
	minAt := cycleStart/1000 - BucketSeconds
	merged := map[int64]float64{}
	var tailAt int64
	for _, m := range pool.Members {
		if m.Coverage == "exempt" {
			continue
		}
		bkts := m.fullBuckets
		if len(bkts) == 0 {
			bkts = m.buckets
		}
		if len(bkts) == 0 {
			continue
		}
		if m.At > tailAt {
			tailAt = m.At
		}
		for _, b := range bkts {
			if b.At <= 0 || b.At < minAt || b.At*1000 >= pool.Reset {
				continue
			}
			if u := b.USD(); u > 0 {
				merged[b.At] += u
			}
		}
	}
	if len(merged) == 0 {
		return poolUSDLookup{cycleStartMS: cycleStart}
	}
	ats := slices.Sorted(maps.Keys(merged))
	pts := make([]usdTimelinePoint, 0, len(ats)*2+2)
	pts = append(pts, usdTimelinePoint{at: cycleStart, usd: 0})
	var cum float64
	for _, sec := range ats {
		amt := merged[sec]
		if amt <= 0 {
			continue
		}
		bStart := max(cycleStart, sec*1000)
		bEnd := min(pool.Reset, (sec+BucketSeconds)*1000)
		if tailAt > 0 && bEnd > tailAt && bStart <= tailAt {
			bEnd = max(bStart, tailAt)
		}
		if bEnd <= bStart {
			bEnd = bStart + 1000
		}
		if bStart > pts[len(pts)-1].at {
			pts = append(pts, usdTimelinePoint{at: bStart, usd: cum})
		}
		cum += amt
		if bEnd == pts[len(pts)-1].at {
			pts[len(pts)-1].usd = cum
		} else {
			pts = append(pts, usdTimelinePoint{at: bEnd, usd: cum})
		}
	}
	return poolUSDLookup{
		points:                 pts,
		fromBuckets:            true,
		allSpendingHaveBuckets: true,
		cycleStartMS:           cycleStart,
	}
}

func (p poolUSDLookup) at(atMS int64) (float64, bool) {
	if p.fromBuckets && len(p.points) > 0 {
		if atMS <= 0 {
			return 0, false
		}
		if p.cycleStartMS > 0 && atMS < p.cycleStartMS {
			return 0, false
		}
		if atMS < p.points[0].at {
			if p.cycleStartMS > 0 && atMS >= p.cycleStartMS {
				return 0, true
			}
			return 0, false
		}
		last := p.points[len(p.points)-1]
		if atMS >= last.at {
			return last.usd, true
		}
		lo, hi := 0, len(p.points)-1
		for lo+1 < hi {
			mid := (lo + hi) / 2
			if p.points[mid].at <= atMS {
				lo = mid
			} else {
				hi = mid
			}
		}
		a, b := p.points[lo], p.points[hi]
		if b.at <= a.at {
			return b.usd, true
		}
		frac := float64(atMS-a.at) / float64(b.at-a.at)
		return a.usd + (b.usd-a.usd)*frac, true
	}
	return obsUSDLookup(p.obs)(atMS)
}

// bucketCumulativeUSD returns the pool's cumulative USD at atMS using exact
// 30-minute member buckets (linearly interpolated across each bucket span so
// cross-boundary intervals neither drop nor double-count spend), then
// pool.UsageTimeline, and falls back to pool.Observations only when no bucket
// timeline exists.
func bucketCumulativeUSD(pool *Pool, atMS int64) (float64, bool) {
	return newPoolUSDLookup(pool).at(atMS)
}

// buildReserveTimeline scans official quota samples chronologically across
// 5h sessionReset boundaries, neutralizing session-only +1 precharges (Layer 1)
// and tracking cross-window carried reservations (Layer 2).
func buildReserveTimeline(samples []officialQuotaSample, obs []QuotaObservation, fRest float64) []sampleReserveState {
	return buildReserveTimelineWithUSD(samples, obsUSDLookup(obs), fRest)
}

func buildReserveTimelineWithUSD(samples []officialQuotaSample, usdAt func(int64) (float64, bool), fRest float64) []sampleReserveState {
	valid := make([]officialQuotaSample, 0, len(samples))
	for _, s := range samples {
		if s.SessionUsed == nil || s.SessionReset <= 0 || !validPercent(s.SessionUsed) {
			continue
		}
		if !(s.Used >= 0 && s.Used <= 100) || s.Read <= 0 {
			continue
		}
		valid = append(valid, s)
	}
	if len(valid) == 0 {
		return nil
	}
	slices.SortStableFunc(valid, func(a, b officialQuotaSample) int {
		return cmp.Compare(a.Read, b.Read)
	})

	if usdAt == nil {
		usdAt = func(int64) (float64, bool) { return 0, false }
	}

	type carryLot struct {
		units      float64
		fromRead   int64
		fromUsed   float64
		fromUSD    float64
		hasFromUSD bool
	}

	out := make([]sampleReserveState, 0, len(valid))
	var (
		sessReset    int64
		sessCount    int
		sessOnlyBias float64
		qStartRaw    float64
		qStartAdj    float64
		qMin         float64
		usedAtMin    float64
		prev         officialQuotaSample
		hasPrev      bool
		prevOpen     float64
		carryLots    []carryLot
	)

	carryTotal := func() float64 {
		total := 0.0
		for _, lot := range carryLots {
			total += lot.units
		}
		return total
	}

	resetCarry := func() {
		carryLots = nil
	}

	releaseCarryFIFO := func(units float64) {
		rem := units
		for rem > 1e-9 && len(carryLots) > 0 {
			if carryLots[0].units <= rem+1e-9 {
				rem -= carryLots[0].units
				carryLots = carryLots[1:]
			} else {
				carryLots[0].units = math.Round((carryLots[0].units-rem)*100) / 100
				rem = 0
			}
		}
		if carryTotal() < reserveUnit/2 {
			resetCarry()
		}
	}

	pushCarryLot := func(units float64, read int64, used float64) {
		if units <= 0 {
			return
		}
		u, ok := usdAt(read)
		carryLots = append(carryLots, carryLot{
			units:      units,
			fromRead:   read,
			fromUsed:   used,
			fromUSD:    u,
			hasFromUSD: ok,
		})
		if excess := carryTotal() - maxActiveReserve; excess > 1e-9 {
			releaseCarryFIFO(excess)
		}
	}

	expireCarryLots := func(nowRead int64) {
		if len(carryLots) == 0 {
			return
		}
		kept := carryLots[:0]
		for _, lot := range carryLots {
			if nowRead-lot.fromRead <= reserveCarryTTLMS {
				kept = append(kept, lot)
			}
		}
		carryLots = kept
		if len(carryLots) == 0 {
			carryLots = nil
		}
	}

	absorbCarryByUSD := func(curRead int64, curUsed float64) {
		if len(carryLots) == 0 || fRest <= 0 {
			return
		}
		uCur, ok := usdAt(curRead)
		if !ok {
			return
		}
		for len(carryLots) > 0 {
			lot := &carryLots[0]
			if !lot.hasFromUSD || uCur <= lot.fromUSD {
				break
			}
			impliedRise := (uCur - lot.fromUSD) / fRest * 100.0
			actualRise := max(0, curUsed-lot.fromUsed)
			absorbed := max(0, impliedRise-actualRise)
			if lot.units-absorbed < 0.35 {
				consumedUnits := lot.units
				carryLots = carryLots[1:]
				if len(carryLots) > 0 && carryLots[0].hasFromUSD && carryLots[0].fromUSD < uCur {
					carryLots[0].fromUSD = min(uCur, carryLots[0].fromUSD+consumedUnits/100.0*fRest)
				}
				continue
			}
			released := math.Floor((absorbed+0.35)/reserveUnit + 1e-9)
			if released < 1 {
				break
			}
			consumedUnits := released * reserveUnit
			lot.units = math.Round((lot.units-consumedUnits)*100) / 100
			if lot.units < reserveUnit/2 {
				carryLots = carryLots[1:]
				if len(carryLots) > 0 && carryLots[0].hasFromUSD && carryLots[0].fromUSD < uCur {
					carryLots[0].fromUSD = min(uCur, carryLots[0].fromUSD+consumedUnits/100.0*fRest)
				}
				continue
			}
			lot.fromUSD = uCur
			lot.fromUsed = curUsed
			break
		}
		if carryTotal() < reserveUnit/2 {
			resetCarry()
		}
	}

	for _, cur := range valid {
		qRaw := cur.Used - *cur.SessionUsed/sessionScale
		if !hasPrev || cur.SessionReset != sessReset {
			// Transition into a new 5h session window.
			expireCarryLots(cur.Read)
			if hasPrev {
				duCross := cur.Used - prev.Used
				// Carry any open same-session reservations from the closing window.
				if prevOpen > 0 {
					pushCarryLot(prevOpen, prev.Read, prev.Used)
				}
				// Cross-window +1% jump with low sessionUsed (not 4x real spend)
				// and unexplained by ΔtotalUSD.
				if duCross >= 0.85 && duCross <= 1.25 && *cur.SessionUsed <= 1.50 {
					implied := 0.0
					u0, ok0 := usdAt(prev.Read)
					u1, ok1 := usdAt(cur.Read)
					if ok0 && ok1 && u1 >= u0 && fRest > 0 {
						implied = (u1 - u0) / fRest * 100.0
					}
					if prevOpen == 0 && duCross-implied >= 0.65 {
						pushCarryLot(reserveUnit, cur.Read, cur.Used)
					}
				}
				// Enforce cross-window carry TTL so stale reservations never linger.
				expireCarryLots(cur.Read)
				// Immediate drop at session open releases corresponding carried units.
				if duCross < -0.10 && carryTotal() > 0 {
					released := math.Floor((-duCross+0.35)/reserveUnit + 1e-9)
					if released < 1 {
						released = 1
					}
					releaseCarryFIFO(released * reserveUnit)
				}
				// Pure rest reset (sessionUsed == 0 and weekly did not jump) clears carry.
				if *cur.SessionUsed <= 0.01 && duCross <= 0.05 && carryTotal() > 0 {
					resetCarry()
				}
			}
			sessReset = cur.SessionReset
			sessCount = 1
			sessOnlyBias = 0
			qStartRaw = qRaw
			qStartAdj = qRaw
			qMin = qRaw
			usedAtMin = cur.Used
		} else {
			sessCount++
			du := cur.Used - prev.Used
			ds := *cur.SessionUsed - *prev.SessionUsed
			dq := qRaw - (prev.Used - *prev.SessionUsed/sessionScale)

			// Layer 1 hardening: neutralize session-only +1 precharges
			// (weekly meter flat/rising while sessionUsed jumps and q dips).
			if du >= -0.02 && ds >= 0.50 && dq <= -0.10 {
				sessOnlyBias = min(maxSessionOnlyBias, sessOnlyBias-dq)
			} else if sessOnlyBias > 0 && du >= -0.05 && du <= 0.05 && ds <= -0.50 && dq >= 0.10 {
				sessOnlyBias = max(0, sessOnlyBias-dq)
			}

			qAdj := qRaw + sessOnlyBias
			if qAdj < qMin {
				qMin = qAdj
				usedAtMin = cur.Used
			}

			// Layer 2 release: if weekly drops and q falls materially below the
			// new window's opening q, a carried-over reservation was refunded.
			// Remove positive session-consumption amplification on q, normalize
			// netBelow (q-space, 0.75/unit) and -du (weekly-space, 1.0/unit) to
			// reservation units before taking min so a single -1.0% refund
			// alongside concurrent spend releases 1 unit while 2/3-unit
			// simultaneous pure refunds release 2/3 units accurately.
			if carryTotal() > 0 && du < -0.05 {
				belowRaw := qStartRaw - qRaw
				belowAdj := qStartAdj - qAdj
				below := max(belowRaw, belowAdj)
				netBelow := below - max(0, ds)/sessionScale
				netUnits := netBelow / reserveStep
				dropUnits := min(-du/reserveUnit, netUnits)
				if dropUnits >= 0.40/reserveStep {
					released := math.Floor(dropUnits + 0.35 + 1e-9)
					if released < 1 {
						released = 1
					}
					releaseCarryFIFO(released * reserveUnit)
				} else if carryTotal() <= reserveUnit+0.05 && du <= -0.15 && *cur.SessionUsed <= 1.0 {
					// Partial remainder true-up after real spend absorbed most of a carried slot
					// (e.g. 12-24 07:32: used -0.2086%, sessionUsed 0.816%).
					resetCarry()
				}
			}

			// Layer 2 release: real spend ΔtotalUSD absorbed carried reservation(s)
			// while weekly used% rose less than implied by ΔtotalUSD. Release
			// FIFO lot-by-lot / unit-by-unit without extending lot fromRead TTL.
			absorbCarryByUSD(cur.Read, cur.Used)

			// Layer 2 TTL guard inside long windows.
			expireCarryLots(cur.Read)
			// Pure rest anchor with zero activity clears lingering carry.
			if carryTotal() > 0 && *cur.SessionUsed <= 0.01 && du <= 0.05 {
				resetCarry()
			}
		}

		qAdj := qRaw + sessOnlyBias
		open := 0.0
		if sessCount >= minReserveSamples {
			open = math.Floor((qAdj-qMin)/reserveStep + reserveRoundUp + 1e-9)
			if open < 0 {
				open = 0
			}
		}
		same := 0.0
		if open >= 1 {
			same = min(open*reserveUnit, maxActiveReserve, cur.Used-usedAtMin, cur.Used-minReservedUsedLeft)
			if same < reserveUnit/2 {
				same = 0
			}
		}
		carry := carryTotal()
		rawTotal := min(same+carry, maxActiveReserve, cur.Used-minReservedUsedLeft)
		if rawTotal < reserveUnit/2 {
			rawTotal = 0
		}
		rawTotal = math.Round(rawTotal*100) / 100
		rawSame := math.Round(min(same, rawTotal)*100) / 100
		rawCarry := math.Round(max(0, rawTotal-rawSame)*100) / 100
		total := capEffectiveReserve(cur.Used, rawTotal)
		capped := total > 0 && total+1e-6 < rawTotal
		// Keep carry capped cleanly to remaining headroom after same (trim carry first).
		effSame := math.Round(min(same, total)*100) / 100
		effCarry := math.Round(max(0, total-effSame)*100) / 100
		effTotal := math.Round((effSame+effCarry)*100) / 100

		out = append(out, sampleReserveState{
			read:        cur.Read,
			used:        cur.Used,
			sessionUsed: *cur.SessionUsed,
			sessReset:   cur.SessionReset,
			qRaw:        qRaw,
			qAdj:        qAdj,
			same:        effSame,
			carry:       effCarry,
			rawSame:     rawSame,
			rawCarry:    rawCarry,
			total:       effTotal,
			rawTotal:    rawTotal,
			capped:      capped,
			usedAtFloor: usedAtMin,
			sessCount:   sessCount,
		})

		prev = cur
		hasPrev = true
		prevOpen = open * reserveUnit
		if prevOpen > 0 {
			prevOpen = min(prevOpen, maxActiveReserve, cur.Used-usedAtMin)
		}
	}
	return out
}

// activeReservation is the pure same-session official-sample helper kept for
// strict exact-match checks (pool.Used within reserveUsedSlack of newest official).
// It includes session-only +1 neutralization so qMin cannot be distorted.
func activeReservation(samples []officialQuotaSample, used float64, read int64) float64 {
	latest := -1
	for i, s := range samples {
		if latest < 0 || s.Read > samples[latest].Read {
			latest = i
		}
	}
	if latest < 0 {
		return 0
	}
	newest := samples[latest]
	if newest.SessionUsed == nil || newest.SessionReset <= 0 || !validPercent(newest.SessionUsed) {
		return 0
	}
	age := read - newest.Read
	if math.Abs(newest.Used-used) > reserveUsedSlack || age < -reserveClockSkewMS || age > reserveReadSlackMS {
		return 0
	}
	var sess []officialQuotaSample
	for _, s := range samples {
		if s.SessionReset == newest.SessionReset && s.SessionUsed != nil && validPercent(s.SessionUsed) &&
			s.Read <= newest.Read && s.Used >= 0 && s.Used <= 100 {
			sess = append(sess, s)
		}
	}
	if len(sess) < minReserveSamples {
		return 0
	}
	states := buildReserveTimeline(sess, nil, 0)
	if len(states) == 0 {
		return 0
	}
	last := states[len(states)-1]
	if last.same < reserveUnit/2 {
		return 0
	}
	return last.same
}

// activeReserveMembers counts the pool's members that are spending.
func activeReserveMembers(pool *Pool) int {
	count := 0
	for _, m := range pool.Members {
		if m.Coverage == "exempt" {
			continue
		}
		if m.USD() > 0 {
			count++
		}
	}
	return count
}

func computeRestAnchor(obs []QuotaObservation, states []sampleReserveState, pool *Pool) (float64, int) {
	return computeRestAnchorWithUSD(obs, states, pool, newPoolUSDLookup(pool))
}

func computeRestAnchorWithUSD(obs []QuotaObservation, states []sampleReserveState, pool *Pool, usdLookup poolUSDLookup) (float64, int) {
	if len(states) == 0 || (!usdLookup.fromBuckets && len(obs) == 0) {
		return 0, 0
	}
	cycleStart := int64(0)
	if pool != nil {
		cycleStart = pool.Start
		if cycleStart == 0 && pool.Reset > 0 {
			cycleStart = pool.Reset - weekMS
		}
	}
	var maxNonLateMemberUSD float64
	curUsed := 0.0
	if pool != nil {
		ownerNorm := strings.ToLower(strings.TrimSpace(usdLookup.ownerEmail))
		for _, m := range pool.Members {
			if m.Coverage == "exempt" {
				continue
			}
			if len(usdLookup.memberJoinAt) > 0 && cycleStart > 0 {
				nameNorm := strings.ToLower(strings.TrimSpace(m.Name))
				isOwner := ownerNorm != "" && nameNorm == ownerNorm
				if !isOwner {
					if joinAt := usdLookup.memberJoinAt[nameNorm]; joinAt > cycleStart+prejoinMinJoinDelayMS {
						continue
					}
				}
			}
			if u := m.USD(); u > maxNonLateMemberUSD {
				maxNonLateMemberUSD = u
			}
		}
		if pool.Used != nil && *pool.Used > 0 && *pool.Used <= 100 {
			curUsed = *pool.Used
		}
	}
	matchState := func(at int64) (sampleReserveState, bool) {
		bestDiff := int64(10 * 60 * 1000)
		var best sampleReserveState
		found := false
		for _, st := range states {
			diff := st.read - at
			if diff < 0 {
				diff = -diff
			}
			if diff <= bestDiff {
				bestDiff = diff
				best = st
				found = true
			}
		}
		return best, found
	}

	var ests []float64
	var recentEsts []float64
	if usdLookup.fromBuckets {
		latestAt := states[len(states)-1].read
		for _, st := range states {
			if st.sessionUsed > restMaxSessionUsed || st.total > 0 || st.used < 2.0 || st.used > 100 {
				continue
			}
			if cycleStart > 0 && st.read > 0 && st.read < cycleStart {
				continue
			}
			usd, ok := usdLookup.at(st.read)
			if !ok || usd <= 0 {
				continue
			}
			if maxNonLateMemberUSD > 20 && curUsed >= 5 && st.used >= curUsed*0.50 && usd < maxNonLateMemberUSD*0.15 {
				continue
			}
			v := usd / (st.used / 100.0)
			if v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			ests = append(ests, v)
			if latestAt-st.read <= int64(36*60*60*1000) {
				recentEsts = append(recentEsts, v)
			}
		}
	} else {
		latestAt := obs[len(obs)-1].At
		for _, o := range obs {
			if o.USD == nil || *o.USD <= 0 || o.Used < 2.0 || o.Used > 100 {
				continue
			}
			if cycleStart > 0 && o.At > 0 && o.At < cycleStart {
				continue
			}
			// Reject provably partial-coverage early points (same guard as poolCycleBaselineEstimateFromData).
			if maxNonLateMemberUSD > 20 && curUsed >= 5 && o.Used >= curUsed*0.50 && *o.USD < maxNonLateMemberUSD*0.15 {
				continue
			}
			st, ok := matchState(o.At)
			if !ok || st.sessionUsed > restMaxSessionUsed || st.total > 0 {
				continue
			}
			v := *o.USD / (o.Used / 100.0)
			if v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			ests = append(ests, v)
			if latestAt-o.At <= int64(36*60*60*1000) {
				recentEsts = append(recentEsts, v)
			}
		}
	}
	if len(recentEsts) >= 2 {
		return roundMoney2(quotaMedian(recentEsts)), len(recentEsts)
	}
	if len(ests) >= 1 {
		return roundMoney2(quotaMedian(ests)), len(ests)
	}
	return 0, 0
}

func computeIncrementalSlope(obs []QuotaObservation, states []sampleReserveState) (fSlope, hours, deltaUsed float64) {
	return computeIncrementalSlopeWithUSD(obs, states, poolUSDLookup{obs: obs})
}

func computeIncrementalSlopeWithUSD(obs []QuotaObservation, states []sampleReserveState, usdLookup poolUSDLookup) (fSlope, hours, deltaUsed float64) {
	if (!usdLookup.fromBuckets && len(obs) < 2) || (usdLookup.fromBuckets && len(states) < 2) {
		return 0, 0, 0
	}
	matchState := func(at int64) (sampleReserveState, bool) {
		bestDiff := int64(10 * 60 * 1000)
		var best sampleReserveState
		found := false
		for _, st := range states {
			diff := st.read - at
			if diff < 0 {
				diff = -diff
			}
			if diff <= bestDiff {
				bestDiff = diff
				best = st
				found = true
			}
		}
		return best, found
	}
	type cleanPt struct {
		at        int64
		usd       float64
		usedClean float64
		cleanZero bool
	}
	var pts []cleanPt
	if usdLookup.fromBuckets && len(states) > 0 {
		pts = make([]cleanPt, 0, len(states))
		for _, st := range states {
			if st.read <= 0 || st.used <= 0 || st.used > 100 {
				continue
			}
			usd, ok := usdLookup.at(st.read)
			if !ok || usd <= 0 {
				continue
			}
			uc := st.used - st.total
			if uc <= 0 {
				continue
			}
			pts = append(pts, cleanPt{at: st.read, usd: usd, usedClean: uc, cleanZero: st.total == 0})
		}
	} else {
		pts = make([]cleanPt, 0, len(obs))
		for _, o := range obs {
			if o.USD == nil || *o.USD <= 0 || o.At <= 0 || o.Used <= 0 || o.Used > 100 {
				continue
			}
			reserve := 0.0
			cleanZero := false
			if len(states) > 0 {
				st, ok := matchState(o.At)
				if !ok {
					continue
				}
				reserve = st.total
				cleanZero = st.total == 0
			}
			uc := o.Used - reserve
			if uc <= 0 {
				continue
			}
			pts = append(pts, cleanPt{at: o.At, usd: *o.USD, usedClean: uc, cleanZero: cleanZero})
		}
	}
	if len(pts) < 2 {
		return 0, 0, 0
	}
	// Prefer most recent monotonic interval >= 3h with Δused_clean >= 1.0%,
	// favoring endpoints with reserve == 0 when available.
	var best *struct {
		score    int
		slope    float64
		hours    float64
		dUsed    float64
		endIndex int
	}
	for j := len(pts) - 1; j >= 1; j-- {
		b := pts[j]
		for i := j - 1; i >= 0; i-- {
			a := pts[i]
			dt := b.at - a.at
			if dt < slopeMinDurationMS {
				continue
			}
			dUsed := b.usedClean - a.usedClean
			dUSD := b.usd - a.usd
			if dUsed < slopeMinDeltaUsed || dUSD <= 0 {
				continue
			}
			// Reject intervals crossing a large USD rollback (repricing or bucket reset).
			rollback := false
			for k := i + 1; k <= j; k++ {
				if pts[k].usd < pts[k-1].usd-5.0 {
					rollback = true
					break
				}
			}
			if rollback {
				continue
			}
			slope := dUSD / (dUsed / 100.0)
			if slope <= 0 || math.IsNaN(slope) || math.IsInf(slope, 0) {
				continue
			}
			score := 1
			if a.cleanZero && b.cleanZero {
				score = 2
			}
			if best == nil || score > best.score || (score == best.score && j > best.endIndex) {
				best = &struct {
					score    int
					slope    float64
					hours    float64
					dUsed    float64
					endIndex int
				}{
					score:    score,
					slope:    roundMoney2(slope),
					hours:    math.Round(float64(dt)/3600000.0*10) / 10,
					dUsed:    math.Round(dUsed*100) / 100,
					endIndex: j,
				}
			}
			break
		}
	}
	if best == nil {
		return 0, 0, 0
	}
	return best.slope, best.hours, best.dUsed
}

func classifyConsistency(fRest, fSlope, fLiveClean float64) string {
	var vals []float64
	if fRest > 0 {
		vals = append(vals, fRest)
	}
	if fSlope > 0 {
		vals = append(vals, fSlope)
	}
	if fLiveClean > 0 {
		vals = append(vals, fLiveClean)
	}
	if len(vals) < 2 {
		return ""
	}
	slices.Sort(vals)
	med := quotaMedian(slices.Clone(vals))
	if med <= 0 {
		return ""
	}
	spread := (vals[len(vals)-1] - vals[0]) / med
	switch {
	case spread <= 0.10:
		return "converged"
	case spread <= 0.25:
		return "mild_deviation"
	default:
		return "strong_deviation"
	}
}

// selectLeakReferencePrice picks the reference full-window USD price for
// Layer 4 leak detection along a fallback chain:
//  1. fRest (clean rest anchor, standard threshold)
//  2. fSlope (incremental clean slope meeting duration & delta-used minimums, conservative threshold)
//  3. sameCycleEarlyResetBaseline (pre-reset steady estimate in same cycle, conservative threshold)
func selectLeakReferencePrice(fRest, fSlope, slopeHours, slopeDeltaUsed, earlyBaseline float64) (refPrice float64, refLabel string, minExcess, reserveMargin float64) {
	if fRest > 0 {
		return fRest, "静息基准", leakMinExcessUsed, leakReserveMargin
	}
	minSlopeHours := float64(slopeMinDurationMS) / 3600000.0
	if fSlope > 0 && slopeHours >= minSlopeHours-1e-6 && slopeDeltaUsed >= slopeMinDeltaUsed-1e-6 {
		return fSlope, "增量斜率基线", leakFallbackMinExcessUsed, leakFallbackReserveMargin
	}
	if earlyBaseline > 0 {
		return earlyBaseline, "同周期早重置前基线", leakFallbackMinExcessUsed, leakFallbackReserveMargin
	}
	return 0, "", 0, 0
}

// detectLeakRisk checks whether an observed surge in weekly used% is REAL
// unrecorded consumption (ΔsessionUsed ≈ 4·Δused, NOT a +1/+1 reservation step)
// exceeding what ΔtotalUSD can explain under fRest. When triggered, we never
// deduct reservations and instead report a leak/unreport/proxy risk signal.
func detectLeakRisk(samples []officialQuotaSample, obs []QuotaObservation, fRest, currentReserve float64) (suspect bool, excessUsed, dSess, gapUSD float64, detail string) {
	return detectLeakRiskWithUSD(samples, obsUSDLookup(obs), fRest, currentReserve)
}

func detectLeakRiskWithUSD(samples []officialQuotaSample, usdAt func(int64) (float64, bool), fRest, currentReserve float64) (suspect bool, excessUsed, dSess, gapUSD float64, detail string) {
	return detectLeakRiskWithRef(samples, usdAt, fRest, "静息基准", leakMinExcessUsed, leakReserveMargin, currentReserve)
}

func detectLeakRiskWithRef(
	samples []officialQuotaSample,
	usdAt func(int64) (float64, bool),
	refPrice float64,
	refLabel string,
	minExcess float64,
	reserveMargin float64,
	currentReserve float64,
) (suspect bool, excessUsed, dSess, gapUSD float64, detail string) {
	return detectLeakRiskWithRefAndWindowReserves(samples, usdAt, refPrice, refLabel, minExcess, reserveMargin, currentReserve, currentReserve)
}

func detectLeakRiskWithRefAndWindowReserves(
	samples []officialQuotaSample,
	usdAt func(int64) (float64, bool),
	refPrice float64,
	refLabel string,
	minExcess float64,
	reserveMargin float64,
	curReserve float64,
	prevReserve float64,
) (suspect bool, excessUsed, dSess, gapUSD float64, detail string) {
	if refPrice <= 0 || len(samples) < 2 || usdAt == nil {
		return false, 0, 0, 0, ""
	}
	if minExcess <= 0 {
		minExcess = leakMinExcessUsed
	}
	if reserveMargin <= 0 {
		reserveMargin = leakReserveMargin
	}
	if refLabel == "" {
		refLabel = "静息基准"
	}
	valid := make([]officialQuotaSample, 0, len(samples))
	for _, s := range samples {
		if s.SessionUsed != nil && s.SessionReset > 0 && validPercent(s.SessionUsed) && s.Used >= 0 && s.Used <= 100 && s.Read > 0 {
			valid = append(valid, s)
		}
	}
	if len(valid) < 2 {
		return false, 0, 0, 0, ""
	}
	slices.SortStableFunc(valid, func(a, b officialQuotaSample) int {
		return cmp.Compare(a.Read, b.Read)
	})

	cur := valid[len(valid)-1]
	uCur, okCur := usdAt(cur.Read)

	// Partition the tail into up to two contiguous 5h SessionReset windows:
	// current window [curStart, len(valid)-1] and immediately preceding window [prevStart, curStart-1].
	curStart := len(valid) - 1
	for curStart > 0 && valid[curStart-1].SessionReset == cur.SessionReset {
		curStart--
	}

	checkWindow := func(winStart, winEnd int, isPrevWindow bool) (bool, float64, float64, float64, string) {
		if winEnd <= winStart {
			return false, 0, 0, 0, ""
		}
		end := valid[winEnd]
		if isPrevWindow && cur.Read-end.Read > leakPrevWindowLookbackMS {
			return false, 0, 0, 0, ""
		}
		uEnd, okEnd := usdAt(end.Read)
		if !okEnd {
			return false, 0, 0, 0, ""
		}
		windowReserve := curReserve
		if isPrevWindow {
			windowReserve = prevReserve
		}
		// For the immediately preceding 5h window, check whether subsequent real
		// reported USD up to cur.Read has already absorbed the unexplained gap.
		absorbed := 0.0
		if isPrevWindow && okCur && uCur > uEnd {
			postImplied := (uCur - uEnd) / refPrice * 100.0
			postUsedDelta := max(0.0, cur.Used-end.Used)
			absorbed = max(0.0, postImplied-postUsedDelta)
		}
		for i := winEnd - 1; i >= winStart; i-- {
			prev := valid[i]
			du := end.Used - prev.Used
			ds := *end.SessionUsed - *prev.SessionUsed
			if du < minExcess {
				continue
			}
			// Guard against anomalous upward session-only spikes far above 4x·du.
			if ds > sessionScale*du+max(1.0, maxSessionOnlyBias) {
				continue
			}
			// 4x+1x linear decomposition:
			//   du = real + reserve
			//   ds = sessionScale*real + reserve
			// => real = (ds - du) / (sessionScale - 1)
			rawReal := (ds - du) / (sessionScale - 1.0)
			realUsedDelta := min(du, rawReal)
			impliedReserve := du - realUsedDelta
			if realUsedDelta < minExcess {
				continue
			}
			if impliedReserve < -0.25 || impliedReserve > maxActiveReserve+reserveMargin {
				continue
			}
			u0, ok0 := usdAt(prev.Read)
			if !ok0 {
				continue
			}
			implied := 0.0
			if uEnd >= u0 {
				implied = (uEnd - u0) / refPrice * 100.0
			}
			effectiveImplied := implied + absorbed
			duExcess := du - effectiveImplied
			realExcess := realUsedDelta - effectiveImplied
			// Require BOTH raw weekly delta and reservation-free real spend delta
			// to exceed implied USD by minExcess, and duExcess to clear this window's
			// independent reserve snapshot + margin.
			if realExcess >= minExcess && duExcess >= minExcess && duExcess > windowReserve+reserveMargin {
				excess := min(duExcess, realExcess)
				gap := roundMoney2(excess / 100.0 * refPrice)
				prefix := "检测到真实消耗超出已上报金额"
				if isPrevWindow {
					prefix = "检测到前序5h窗口真实消耗超出已上报金额"
				}
				msg := fmt.Sprintf("%s（Δused +%.2f%%，ΔsessionUsed +%.2f%% ≈ %.1f×，去押金约 +%.2f%%，隐含预扣约 +%.2f%%，已上报约 +%.2f%%，非预扣步阶，参考基准：%s $%.0f），疑似漏报/未上报或反代分流，缺口约 $%.0f。", prefix, du, ds, ds/du, realUsedDelta, impliedReserve, effectiveImplied, refLabel, refPrice, gap)
				return true, math.Round(excess*100) / 100, math.Round(ds*100) / 100, gap, msg
			}
		}
		return false, 0, 0, 0, ""
	}

	if ok, excess, ds, gap, msg := checkWindow(curStart, len(valid)-1, false); ok {
		return true, excess, ds, gap, msg
	}
	if curStart > 0 {
		prevEnd := curStart - 1
		prevStart := prevEnd
		for prevStart > 0 && valid[prevStart-1].SessionReset == valid[prevEnd].SessionReset {
			prevStart--
		}
		if ok, excess, ds, gap, msg := checkWindow(prevStart, prevEnd, true); ok {
			return true, excess, ds, gap, msg
		}
	}
	return false, 0, 0, 0, ""
}

// analyzeReserve runs all 5 layers of cross-validation for one pool.
func analyzeReserve(samples []officialQuotaSample, pool *Pool) reserveEstimate {
	if pool == nil {
		return reserveEstimate{}
	}
	return analyzeReserveFiltered(samples, pool, pool.memberJoinAt, pool.ownerEmail)
}

func analyzeReserveFiltered(samples []officialQuotaSample, pool *Pool, memberJoinAt map[string]int64, ownerEmail string) reserveEstimate {
	var res reserveEstimate
	if pool == nil || !supportsActiveReserveModel(pool.Name) || pool.Used == nil || pool.Reset <= 0 || len(samples) == 0 {
		return res
	}
	used := *pool.Used
	read := pool.Read
	obs := pool.Observations
	if len(memberJoinAt) == 0 && len(pool.memberJoinAt) > 0 {
		memberJoinAt = pool.memberJoinAt
	}
	if ownerEmail == "" && pool.ownerEmail != "" {
		ownerEmail = pool.ownerEmail
	}
	usdLookup := newPoolUSDLookupFiltered(pool, memberJoinAt, ownerEmail)

	// Pass 1: build timeline without fRest to identify clean rest anchors.
	rawStates := buildReserveTimelineWithUSD(samples, usdLookup.at, 0)
	if len(rawStates) == 0 {
		return res
	}
	fRest, restCount := computeRestAnchorWithUSD(obs, rawStates, pool, usdLookup)
	res.fRest = fRest
	res.restCount = restCount

	// Pass 2: rebuild timeline with fRest (falling back conservatively to
	// same-cycle early-reset baseline, current-cycle observation median, or
	// prior-cycle closed estimate) for ΔtotalUSD absorption & cross-window detection.
	states := rawStates
	earlyBaseline := sameCycleEarlyResetBaseline(pool.History, pool.Reset)
	refEstForCarry := fRest
	if refEstForCarry <= 0 {
		refEstForCarry = earlyBaseline
	}
	if refEstForCarry <= 0 {
		if obsBase, _ := poolCycleBaselineEstimateFromData(
			pool.Observations,
			pool.History,
			pool.Members,
			nil,
			pool.Start,
			pool.Reset,
			pool.Used,
			memberJoinAt,
			ownerEmail,
		); obsBase > 0 {
			refEstForCarry = obsBase
		}
	}
	if refEstForCarry <= 0 {
		refEstForCarry = priorCycleEstimate(pool, false)
	}
	if refEstForCarry > 0 {
		states = buildReserveTimelineWithUSD(samples, usdLookup.at, refEstForCarry)
	}
	last := states[len(states)-1]
	res.officialUsed = last.used
	res.officialRead = last.read
	res.sessionReset = last.sessReset
	res.usedAtFloor = last.usedAtFloor
	res.qAdj = last.qAdj

	// Layer 3: incremental slope & consistency.
	res.fSlope, res.slopeHours, res.slopeDeltaUsed = computeIncrementalSlopeWithUSD(obs, states, usdLookup)

	// Bidirectional age check: reject lagging member readings that significantly
	// predate the newest official snapshot while tolerating minor clock skew.
	age := read - last.read
	freshForBridge := age >= -reserveClockSkewMS && age <= reserveBridgeSlackMS

	// Layer 4: check for real unrecorded consumption BEFORE applying any reserve deduction.
	curWindowReserve := last.total
	prevWindowReserve := 0.0
	curWinStart := len(states) - 1
	for curWinStart > 0 && states[curWinStart-1].sessReset == last.sessReset {
		curWinStart--
	}
	if curWinStart > 0 {
		prevWindowReserve = states[curWinStart-1].total
	}
	leakRef, leakRefLabel, leakMinExcess, leakMargin := selectLeakReferencePrice(fRest, res.fSlope, res.slopeHours, res.slopeDeltaUsed, earlyBaseline)
	if leakRef > 0 && freshForBridge {
		suspect, excess, ds, gap, detail := detectLeakRiskWithRefAndWindowReserves(samples, usdLookup.at, leakRef, leakRefLabel, leakMinExcess, leakMargin, curWindowReserve, prevWindowReserve)
		if suspect {
			res.leakSuspect = true
			res.leakDeltaUsed = excess
			res.leakDeltaSess = ds
			res.leakGapUSD = gap
			res.leakDetail = detail
			spend := pool.AtRead
			if spend <= 0 {
				spend = pool.Total.USD()
			}
			if spend > 0 && used > 0 {
				res.fLiveClean = roundMoney2(spend / (used / 100.0))
			}
			res.consistency = classifyConsistency(res.fRest, res.fSlope, res.fLiveClean)
			return res
		}
	}

	// Single spending member: never deduct reservations, still report cross-validation metrics.
	if activeReserveMembers(pool) < minReserveMembers {
		spend := pool.AtRead
		if spend <= 0 {
			spend = pool.Total.USD()
		}
		if spend > 0 && used > 0 {
			res.fLiveClean = roundMoney2(spend / (used / 100.0))
		}
		res.consistency = classifyConsistency(res.fRest, res.fSlope, res.fLiveClean)
		return res
	}

	// Layer 1 & 2: apply exact match or conservative member-side bridging.
	diffUsed := math.Abs(last.used - used)
	if diffUsed <= reserveUsedSlack && age >= -reserveClockSkewMS && age <= reserveReadSlackMS {
		res.fromOfficial = true
		res.same = last.same
		res.carry = last.carry
		res.total = last.total
		res.rawTotal = last.rawTotal
		res.capped = last.capped
	} else if freshForBridge && last.total > 0 {
		// Member-side reading is newer/different from the latest official snapshot.
		if used >= last.used-reserveBridgeDropSlack {
			// Pool used% has not dropped (either flat or slightly higher);
			// safely bridge the official open reserve without inventing new units.
			res.bridged = true
			res.same = last.same
			res.carry = last.carry
			res.total = last.total
			res.rawTotal = last.rawTotal
			res.capped = last.capped
		} else if pool.QuotaSource == obsSourceMember {
			// Guard against cross-source baseline bias (official vs member):
			// only treat as a member drop when the member's own recent readings
			// actually dropped by >= reserveBridgeRefundMin (or >= earlyResetMinDrop).
			rawDrop := last.used - used
			if rawDrop >= earlyResetMinDrop {
				// Early reset: do not bridge pre-reset reserve.
			} else if confirmed, selfDrop := confirmMemberSelfDrop(pool, samples, used, read); confirmed {
				released := math.Floor((selfDrop+0.30)/reserveUnit + 1e-9)
				if released < 1 {
					released = 1
				}
				applyMemberDropToReserve(&res, last, used, released)
			} else {
				// Persistent cross-source offset without a same-source member drop:
				// safely bridge the official open reserve without false drop deduction.
				res.bridged = true
				res.same = last.same
				res.carry = last.carry
				res.total = last.total
				res.rawTotal = last.rawTotal
				res.capped = last.capped
			}
		} else {
			// Member reading dropped below official reading: release refunded units!
			drop := last.used - used
			released := 1.0
			if drop >= reserveBridgeRefundMin {
				released = math.Floor((drop+0.30)/reserveUnit + 1e-9)
				if released < 1 {
					released = 1
				}
			}
			applyMemberDropToReserve(&res, last, used, released)
		}
	}

	// Enforce safety bounds (including low-used% relative cap) against actual pool.Used.
	if res.total > 0 {
		rawTotal := res.total
		if res.rawTotal > rawTotal {
			rawTotal = min(res.rawTotal, maxActiveReserve, used-minReservedUsedLeft)
		}
		res.rawTotal = math.Round(max(0, rawTotal)*100) / 100
		capped := capEffectiveReserve(used, res.total)
		if capped < reserveUnit/2 {
			res.same, res.carry, res.total, res.capped = 0, 0, 0, false
		} else {
			if capped+1e-6 < min(res.rawTotal, maxActiveReserve) {
				res.capped = true
			}
			res.total = capped
			if res.same+res.carry > res.total {
				res.same = math.Round(min(res.same, res.total)*100) / 100
				res.carry = math.Round(max(0, res.total-res.same)*100) / 100
			}
		}
	}

	spend := pool.AtRead
	if spend <= 0 {
		spend = pool.Total.USD()
	}
	if spend > 0 && used-res.total > 0 {
		res.fLiveClean = roundMoney2(spend / ((used - res.total) / 100.0))
	}
	res.consistency = classifyConsistency(res.fRest, res.fSlope, res.fLiveClean)
	return res
}

// applyMemberDropToReserve deducts released reservation units from the uncapped
// official reserve (releasing carried units before same-session units), then
// re-applies capEffectiveReserve against the member's actual used% so low-used%
// capped states are never prematurely zeroed out by a partial 1% refund.
func applyMemberDropToReserve(res *reserveEstimate, last sampleReserveState, used, released float64) {
	res.memberDropped = true
	baseTotal := max(last.rawTotal, last.total)
	releasedUnits := released * reserveUnit
	remRaw := math.Round(max(0, baseTotal-releasedUnits)*100) / 100
	if remRaw < reserveUnit/2 {
		return
	}
	baseSame := last.rawSame
	baseCarry := last.rawCarry
	if baseSame == 0 && baseCarry == 0 {
		baseSame = math.Round(min(last.same, baseTotal)*100) / 100
		baseCarry = math.Round(max(0, baseTotal-baseSame)*100) / 100
	}
	// Release carried units first, then same-session units.
	var remSame, remCarry float64
	if baseCarry >= releasedUnits {
		remCarry = math.Round((baseCarry-releasedUnits)*100) / 100
		remSame = baseSame
	} else {
		left := releasedUnits - baseCarry
		remCarry = 0
		remSame = math.Round(max(0, baseSame-left)*100) / 100
	}
	remRaw = math.Round(min(remRaw, maxActiveReserve, max(0, used-minReservedUsedLeft))*100) / 100
	if remRaw < reserveUnit/2 {
		return
	}
	res.rawTotal = remRaw
	capped := capEffectiveReserve(used, remRaw)
	if capped < reserveUnit/2 {
		return
	}
	res.bridged = true
	res.total = capped
	res.capped = capped+1e-6 < min(remRaw, maxActiveReserve)
	// Keep carry capped cleanly to remaining headroom after same (trim carry first).
	res.same = math.Round(min(remSame, capped)*100) / 100
	res.carry = math.Round(min(remCarry, max(0, capped-res.same))*100) / 100
}

// confirmMemberSelfDrop verifies whether a member-sourced reading actually
// dropped relative to the member's own recent readings (same-source drop >=
// reserveBridgeRefundMin), distinguishing real active-reserve refunds from
// persistent cross-source baseline offsets between official and member meters.
func confirmMemberSelfDrop(pool *Pool, samples []officialQuotaSample, used float64, read int64) (bool, float64) {
	if pool == nil || read <= 0 {
		return false, 0
	}
	var memberObs []QuotaObservation
	if len(pool.memberObservations) > 0 {
		memberObs = pool.memberObservations
	} else {
		hasSourceTag := false
		for _, o := range pool.Observations {
			if o.source != "" {
				hasSourceTag = true
				break
			}
		}
		if hasSourceTag {
			for _, o := range pool.Observations {
				if o.source == obsSourceMember {
					memberObs = append(memberObs, o)
				}
			}
		} else {
			// Untagged fallback (e.g. direct unit test fixtures): exclude timestamps
			// that match official samples so only member observations are inspected.
			for _, o := range pool.Observations {
				isOff := false
				for _, s := range samples {
					diff := s.Read - o.At
					if diff < 0 {
						diff = -diff
					}
					if diff <= 1000 {
						isOff = true
						break
					}
				}
				if !isOff {
					memberObs = append(memberObs, o)
				}
			}
		}
	}
	if len(memberObs) == 0 {
		return false, 0
	}
	var (
		hasPrev      bool
		prevAt       int64
		prevUsed     float64
		recentPeak   float64
		hasPeak      bool
		peakWindowMS = 2 * reserveBridgeSlackMS
	)
	for _, o := range memberObs {
		if o.At <= 0 || o.At >= read {
			continue
		}
		if pool.Start > 0 && o.At < pool.Start {
			continue
		}
		age := read - o.At
		if age > reserveCarryTTLMS {
			continue
		}
		if !hasPrev || o.At > prevAt {
			hasPrev = true
			prevAt = o.At
			prevUsed = o.Used
		}
		if age <= peakWindowMS && (!hasPeak || o.Used > recentPeak) {
			hasPeak = true
			recentPeak = o.Used
		}
	}
	if !hasPrev {
		return false, 0
	}
	drop := prevUsed - used
	if hasPeak && recentPeak-used > drop {
		drop = recentPeak - used
	}
	if drop >= reserveBridgeRefundMin {
		return true, drop
	}
	return false, 0
}

// annotateActiveReserve populates pool.activeReserve and pool.reserve from the
// family's official quota samples of the pool's current cycle.
func annotateActiveReserve(dir, group string, pool *Pool) {
	if pool == nil {
		return
	}
	annotateActiveReserveFiltered(dir, group, pool, pool.memberJoinAt, pool.ownerEmail)
}

func annotateActiveReserveFiltered(dir, group string, pool *Pool, memberJoinAt map[string]int64, ownerEmail string) {
	if pool == nil {
		return
	}
	pool.activeReserve = 0
	pool.reserve = reserveEstimate{}
	if len(memberJoinAt) > 0 {
		pool.memberJoinAt = memberJoinAt
	} else {
		memberJoinAt = pool.memberJoinAt
	}
	if ownerEmail != "" {
		pool.ownerEmail = ownerEmail
	} else {
		ownerEmail = pool.ownerEmail
	}
	if !supportsActiveReserveModel(pool.Name) || dir == "" || group == "" || pool.Used == nil || pool.Reset <= 0 {
		return
	}
	raw, err := readOfficialQuotaHistory(officialQuotaPath(dir, group, pool.Name))
	if err != nil || len(raw) == 0 {
		return
	}
	var samples []officialQuotaSample
	floorMS := pool.earlyResetFloorMS
	if floorMS <= 0 && pool.Start > 0 && pool.Start > pool.Reset-weekMS {
		floorMS = pool.Start
	}
	for line := range bytes.Lines(raw) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var entry officialQuotaSample
		if json.Unmarshal(trimmed, &entry) != nil || entry.Pool != pool.Name || entry.Reset != pool.Reset || entry.Read <= 0 {
			continue
		}
		if floorMS > 0 && entry.Read < floorMS {
			continue
		}
		samples = append(samples, entry)
	}
	res := analyzeReserveFiltered(samples, pool, memberJoinAt, ownerEmail)
	pool.reserve = res
	pool.activeReserve = res.total
}

func fmtReservePct(v float64) string {
	if math.Abs(v-math.Round(v)) < 0.05 {
		return fmt.Sprintf("%.0f%%", math.Round(v))
	}
	if math.Abs(v*10-math.Round(v*10)) < 0.05 {
		return fmt.Sprintf("%.1f%%", v)
	}
	return fmt.Sprintf("%.2f%%", v)
}

// reservedNote formats the estimate note describing active reservations taken off,
// including cross-window carry-over or member-side bridging provenance when relevant.
func reservedNote(note string, res reserveEstimate, rawEstimate float64) string {
	var details []string
	if res.carry >= reserveUnit/2 {
		details = append(details, "含跨窗残留 "+fmtReservePct(res.carry))
	}
	if res.capped {
		details = append(details, "低占比限幅")
	}
	if res.bridged {
		if res.memberDropped {
			details = append(details, "成员读数回落后核减")
		} else {
			details = append(details, "沿用官方近期读数")
		}
	}
	details = append(details, fmt.Sprintf("未剔除 $%.0f", rawEstimate))
	part := fmt.Sprintf("已剔除约 %s 活跃预扣（%s）", fmtReservePct(res.total), strings.Join(details, "，"))
	if note == "" {
		return part
	}
	return note + " · " + part
}
