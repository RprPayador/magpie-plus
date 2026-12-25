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
	sessionScale           = 4.0
	reserveStep            = 1 - 1/sessionScale // 0.75 of q per +1.00 reservation
	reserveUnit            = 1.0                // what one reservation adds to weekly used%
	reserveRoundUp         = 0.2                // a step of 0.8+ counts as a whole reservation
	maxActiveReserve       = 5.0                // never take off more than this many points
	maxSessionOnlyBias     = 2.5                // cap neutralized session-only -0.25 shifts per 5h window
	minReserveSamples      = 3                  // samples in the current session
	reserveUsedSlack       = 0.05               // exact official match slack
	reserveReadSlackMS     = int64(20 * 60 * 1000)
	reserveBridgeSlackMS   = int64(25 * 60 * 1000) // member-side reading bridge freshness
	reserveBridgeDropSlack = 0.10                  // member used% may sit slightly below official
	reserveBridgeRefundMin = 0.70                  // member drop >= 0.7% releases whole reserve unit(s)
	reserveCarryTTLMS      = int64(6 * 60 * 60 * 1000)
	minReserveMembers      = 2 // concurrent members; one member is never corrected
	minReservedUsedLeft    = 1.0
	restMaxSessionUsed     = 0.5
	slopeMinDurationMS     = int64(3 * 60 * 60 * 1000)
	slopeMinDeltaUsed      = 1.0
	leakMinExcessUsed      = 1.5
)

// reserveEstimate holds internal multi-layer cross-validation results.
// It is never serialized to JSON so strict clients (agy-usage 0.4.17) are unaffected.
type reserveEstimate struct {
	same          float64
	carry         float64
	total         float64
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
	total       float64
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
		if allSpendingHaveBuckets && pool.Total.USD() > cum+0.005 && len(pts) > 0 {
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
			}
		}
	}

	return poolUSDLookup{
		cycleStartMS: cycleStart,
		obs:          pool.Observations,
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

	out := make([]sampleReserveState, 0, len(valid))
	var (
		sessReset       int64
		sessCount       int
		sessOnlyBias    float64
		qStartRaw       float64
		qStartAdj       float64
		qMin            float64
		usedAtMin       float64
		prev            officialQuotaSample
		hasPrev         bool
		prevOpen        float64
		carry           float64
		carryFromRead   int64
		carryFromUsed   float64
		carryFromUSD    float64
		carryHasFromUSD bool
	)

	resetCarry := func() {
		carry = 0
		carryFromRead = 0
		carryFromUsed = 0
		carryFromUSD = 0
		carryHasFromUSD = false
	}

	for _, cur := range valid {
		qRaw := cur.Used - *cur.SessionUsed/sessionScale
		if !hasPrev || cur.SessionReset != sessReset {
			// Transition into a new 5h session window.
			if hasPrev {
				duCross := cur.Used - prev.Used
				// Carry any open same-session reservations from the closing window.
				if prevOpen > 0 {
					carry = min(maxActiveReserve, carry+prevOpen)
					if carryFromRead == 0 {
						carryFromRead = prev.Read
						carryFromUsed = prev.Used
						carryFromUSD, carryHasFromUSD = usdAt(prev.Read)
					}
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
						carry = min(maxActiveReserve, carry+reserveUnit)
						carryFromRead = cur.Read
						carryFromUsed = cur.Used
						carryFromUSD, carryHasFromUSD = u1, ok1
					}
				}
				// Immediate drop at session open releases corresponding carried units.
				if duCross < -0.10 && carry > 0 {
					released := math.Floor((-duCross+0.35)/reserveUnit + 1e-9)
					if released < 1 {
						released = 1
					}
					carry = max(0, carry-released)
					if carry <= 0 {
						resetCarry()
					}
				}
				// Pure rest reset (sessionUsed == 0 and weekly did not jump) clears carry.
				if *cur.SessionUsed <= 0.01 && duCross <= 0.05 && carry > 0 {
					resetCarry()
				}
			}
			// Enforce cross-window carry TTL so stale reservations never linger.
			if carry > 0 && cur.Read-carryFromRead > reserveCarryTTLMS {
				resetCarry()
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
			if carry > 0 && du < -0.05 {
				belowRaw := qStartRaw - qRaw
				belowAdj := qStartAdj - qAdj
				below := max(belowRaw, belowAdj)
				if below >= 0.40 {
					released := math.Floor((below+0.35)/reserveStep + 1e-9)
					if released < 1 {
						released = 1
					}
					carry = max(0, carry-released)
					if carry <= 0 {
						resetCarry()
					}
				} else if carry <= reserveUnit+0.05 && du <= -0.15 && *cur.SessionUsed <= 1.0 {
					// Partial remainder true-up after real spend absorbed most of a carried slot
					// (e.g. 12-24 07:32: used -0.2086%, sessionUsed 0.816%).
					resetCarry()
				}
			}

			// Layer 2 release: real spend ΔtotalUSD absorbed the carried reservation
			// while weekly used% barely rose.
			if carry > 0 && carryHasFromUSD && fRest > 0 {
				if uCur, ok := usdAt(cur.Read); ok && uCur > carryFromUSD {
					impliedRise := (uCur - carryFromUSD) / fRest * 100.0
					actualRise := max(0, cur.Used-carryFromUsed)
					absorbed := max(0, impliedRise-actualRise)
					if carry-absorbed < 0.35 {
						resetCarry()
					}
				}
			}

			// Layer 2 TTL guard inside long windows.
			if carry > 0 && cur.Read-carryFromRead > reserveCarryTTLMS {
				resetCarry()
			}
			// Pure rest anchor with zero activity clears lingering carry.
			if carry > 0 && *cur.SessionUsed <= 0.01 && du <= 0.05 {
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
		total := min(same+carry, maxActiveReserve, cur.Used-minReservedUsedLeft)
		if total < reserveUnit/2 {
			total = 0
		}
		// Keep carry capped cleanly to remaining headroom after same.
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
			total:       effTotal,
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
	if math.Abs(newest.Used-used) > reserveUsedSlack || newest.Read < read-reserveReadSlackMS {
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
		for _, m := range pool.Members {
			if m.Coverage == "exempt" {
				continue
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

// detectLeakRisk checks whether an observed surge in weekly used% is REAL
// unrecorded consumption (ΔsessionUsed ≈ 4·Δused, NOT a +1/+1 reservation step)
// exceeding what ΔtotalUSD can explain under fRest. When triggered, we never
// deduct reservations and instead report a leak/unreport/proxy risk signal.
func detectLeakRisk(samples []officialQuotaSample, obs []QuotaObservation, fRest, currentReserve float64) (suspect bool, excessUsed, dSess, gapUSD float64, detail string) {
	return detectLeakRiskWithUSD(samples, obsUSDLookup(obs), fRest, currentReserve)
}

func detectLeakRiskWithUSD(samples []officialQuotaSample, usdAt func(int64) (float64, bool), fRest, currentReserve float64) (suspect bool, excessUsed, dSess, gapUSD float64, detail string) {
	if fRest <= 0 || len(samples) < 2 || usdAt == nil {
		return false, 0, 0, 0, ""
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
	// Only check inside the newest session window where ΔsessionUsed is comparable.
	u1, ok1 := usdAt(cur.Read)
	for i := len(valid) - 2; i >= 0; i-- {
		prev := valid[i]
		if prev.SessionReset != cur.SessionReset {
			break
		}
		du := cur.Used - prev.Used
		ds := *cur.SessionUsed - *prev.SessionUsed
		if du < leakMinExcessUsed || ds < 2.5*du {
			continue
		}
		// Must track real spend scale (~4x), not a +1/+1 reservation step.
		expectedDS := sessionScale * du
		if math.Abs(ds-expectedDS) > max(1.0, 0.35*expectedDS) {
			continue
		}
		u0, ok0 := usdAt(prev.Read)
		implied := 0.0
		if ok0 && ok1 && u1 >= u0 {
			implied = (u1 - u0) / fRest * 100.0
		} else if !ok0 || !ok1 {
			continue
		}
		realUsedDelta := ds / sessionScale
		duExcess := du - implied
		realExcess := realUsedDelta - implied
		// Require BOTH raw weekly delta and reservation-free real spend delta
		// (ΔsessionUsed / 4) to exceed implied USD by leakMinExcessUsed so mixed
		// precharge remainders and short tail lags never trigger false alarms.
		if realExcess >= leakMinExcessUsed && duExcess >= leakMinExcessUsed && duExcess > currentReserve+0.75 {
			excess := min(duExcess, realExcess)
			gap := roundMoney2(excess / 100.0 * fRest)
			msg := fmt.Sprintf("检测到真实消耗超出已上报金额（Δused +%.2f%%，ΔsessionUsed +%.2f%% ≈ %.1f×，去押金约 +%.2f%%，已上报约 +%.2f%%，非预扣步阶），疑似漏报/未上报或反代分流，缺口约 $%.0f。", du, ds, ds/du, realUsedDelta, implied, gap)
			return true, math.Round(excess*100) / 100, math.Round(ds*100) / 100, gap, msg
		}
	}
	return false, 0, 0, 0, ""
}

// analyzeReserve runs all 5 layers of cross-validation for one pool.
func analyzeReserve(samples []officialQuotaSample, pool *Pool) reserveEstimate {
	var res reserveEstimate
	if pool == nil || pool.Used == nil || pool.Reset <= 0 || len(samples) == 0 {
		return res
	}
	used := *pool.Used
	read := pool.Read
	obs := pool.Observations
	usdLookup := newPoolUSDLookup(pool)

	// Pass 1: build timeline without fRest to identify clean rest anchors.
	rawStates := buildReserveTimelineWithUSD(samples, usdLookup.at, 0)
	if len(rawStates) == 0 {
		return res
	}
	fRest, restCount := computeRestAnchorWithUSD(obs, rawStates, pool, usdLookup)
	res.fRest = fRest
	res.restCount = restCount

	// Pass 2: rebuild timeline with fRest (or same-cycle pre-reset baseline when
	// post-reset rest anchors haven't arrived yet) for ΔtotalUSD absorption & cross-window detection.
	states := rawStates
	refEstForCarry := fRest
	if refEstForCarry <= 0 {
		refEstForCarry = sameCycleEarlyResetBaseline(pool.History, pool.Reset)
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

	// Layer 4: check for real unrecorded consumption BEFORE applying any reserve deduction.
	if fRest > 0 && last.read >= read-reserveBridgeSlackMS {
		suspect, excess, ds, gap, detail := detectLeakRiskWithUSD(samples, usdLookup.at, fRest, last.total)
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
	age := read - last.read
	if diffUsed <= reserveUsedSlack && age <= reserveReadSlackMS {
		res.fromOfficial = true
		res.same = last.same
		res.carry = last.carry
		res.total = last.total
	} else if age <= reserveBridgeSlackMS && last.total > 0 {
		// Member-side reading is newer/different from the latest official snapshot.
		if used >= last.used-reserveBridgeDropSlack {
			// Pool used% has not dropped (either flat or slightly higher);
			// safely bridge the official open reserve without inventing new units.
			res.bridged = true
			res.same = last.same
			res.carry = last.carry
			res.total = last.total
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
			rem := max(0, last.total-released*reserveUnit)
			rem = math.Round(rem*100) / 100
			if rem >= reserveUnit/2 {
				res.bridged = true
				res.memberDropped = true
				res.total = rem
				// Release same-session units first, then carried units.
				if last.same >= released*reserveUnit {
					res.same = math.Round((last.same-released*reserveUnit)*100) / 100
					res.carry = last.carry
				} else {
					left := released*reserveUnit - last.same
					res.same = 0
					res.carry = math.Round(max(0, last.carry-left)*100) / 100
				}
			} else {
				res.memberDropped = true
			}
		}
	}

	// Enforce safety bounds against actual pool.Used.
	if res.total > 0 {
		res.total = min(res.total, maxActiveReserve, used-minReservedUsedLeft)
		if res.total < reserveUnit/2 {
			res.same, res.carry, res.total = 0, 0, 0
		} else {
			res.total = math.Round(res.total*100) / 100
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

// annotateActiveReserve populates pool.activeReserve and pool.reserve from the
// family's official quota samples of the pool's current cycle.
func annotateActiveReserve(dir, group string, pool *Pool) {
	if pool == nil {
		return
	}
	pool.activeReserve = 0
	pool.reserve = reserveEstimate{}
	if dir == "" || group == "" || pool.Used == nil || pool.Reset <= 0 {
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
	res := analyzeReserve(samples, pool)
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
