package family

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

const (
	prejoinMinJoinDelayMS = int64(6 * time.Hour / time.Millisecond)
	prejoinBucketGraceMS  = int64(30 * time.Minute / time.Millisecond)
)

type prejoinSuspect struct {
	Member      string
	DisplayName string
	Detail      string
}

func memberPublicDisplayName(m Member) string {
	if a := strings.TrimSpace(m.Alias); a != "" && !strings.ContainsRune(a, '@') {
		return a
	}
	if s := strings.TrimSpace(m.Salutation); s != "" && !strings.ContainsRune(s, '@') {
		return s
	}
	if n := strings.TrimSpace(m.Name); n != "" && !strings.ContainsRune(n, '@') {
		return n
	}
	return "该成员"
}

func extractMemberJoinTimes(groupName string, book directory, records map[string]authorization) map[string]int64 {
	if len(records) == 0 || groupName == "" {
		return nil
	}
	out := make(map[string]int64)
	for _, c := range book.Customers {
		if c.Family != groupName || c.ViewOnly {
			continue
		}
		pid := c.person().id(groupName)
		if ts := earliestRecordJoinAt(records[pid]); ts > 0 {
			out[strings.ToLower(strings.TrimSpace(c.Email))] = ts
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func extractGroupJoinTimes(current *group, records map[string]authorization) map[string]int64 {
	if current == nil || len(records) == 0 {
		return nil
	}
	out := make(map[string]int64)
	for _, person := range current.Members {
		if person.ViewOnly {
			continue
		}
		pid := person.id(current.Name)
		if ts := earliestRecordJoinAt(records[pid]); ts > 0 {
			out[strings.ToLower(strings.TrimSpace(person.Name))] = ts
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func earliestRecordJoinAt(record authorization) int64 {
	var earliest int64
	consider := func(ts int64) {
		if ts > 0 && (earliest == 0 || ts < earliest) {
			earliest = ts
		}
	}
	for _, slot := range record.slots() {
		if slot.Revoked {
			continue
		}
		consider(slot.IssuedAt)
		consider(slot.RedeemedAt)
		consider(slot.Permit.From)
	}
	return earliest
}

// sameCycleEarlyResetBaseline returns the latest pre-reset single-pool steady
// estimate archived under the same natural Reset timestamp, or 0 if none exists.
func sameCycleEarlyResetBaseline(history []Closed, poolReset int64) float64 {
	if poolReset <= 0 || len(history) == 0 {
		return 0
	}
	var bestEnd int64
	var bestEst float64
	for _, h := range history {
		if h.Reason != earlyResetReason || h.Reset != poolReset {
			continue
		}
		if h.Estimate > 0 && !math.IsNaN(h.Estimate) && !math.IsInf(h.Estimate, 0) {
			if h.End > bestEnd || bestEst == 0 {
				bestEnd = h.End
				bestEst = roundMoney2(h.Estimate)
			}
		}
	}
	return bestEst
}

// poolCycleBaselineEstimateFromData computes the steady-state reference
// full-window estimate for a pool. It excludes provably incomplete early-cycle
// observations where a major existing member had not yet reported (e.g. obs.At
// before that member's first quota point, or obs.USD tiny relative to a major
// non-late member's spend while pool used% is already high). When a same-cycle
// early_reset archive exists with a robust pre-reset single-pool estimate and
// post-reset used% is still micro-spend (< 1%), it anchors to that pre-reset
// baseline instead of noisy sub-1% points.
func poolCycleBaselineEstimateFromData(
	observations []QuotaObservation,
	history []Closed,
	members []Member,
	points []QuotaPoint,
	poolStart, poolReset int64,
	poolUsed *float64,
	memberJoinAt map[string]int64,
	ownerEmail string,
) (float64, int) {
	earlyBaseline := sameCycleEarlyResetBaseline(history, poolReset)
	curUsed := 0.0
	if poolUsed != nil && *poolUsed > 0 && *poolUsed <= 100 {
		curUsed = *poolUsed
	}
	// Right after an official early reset, micro-spend (< 1%) post-reset points
	// are dominated by active-window reservations; trust the large-sample
	// pre-reset single-pool steady baseline instead of noisy < 1% points.
	if earlyBaseline > 0 && curUsed < earlyResetAnchorCleanUsedPct {
		return earlyBaseline, 0
	}
	if len(observations) > 0 {
		cycleStart := poolStart
		if cycleStart == 0 && poolReset > 0 {
			cycleStart = poolReset - weekMS
		}
		ownerNorm := strings.ToLower(strings.TrimSpace(ownerEmail))
		var totalMemberUSD float64
		for _, m := range members {
			if m.Coverage != "exempt" {
				totalMemberUSD += m.USD()
			}
		}
		// Identify major existing members (>=10% of pool USD, excluding late mid-cycle joiners
		// other than the family owner who may have re-redeemed a device mid-cycle).
		firstPointByMember := make(map[string]int64)
		for _, pt := range points {
			ts := pt.Window.Read
			if ts <= 0 {
				ts = pt.At
			}
			if ts <= 0 {
				continue
			}
			if prev, ok := firstPointByMember[pt.Name]; !ok || ts < prev {
				firstPointByMember[pt.Name] = ts
			}
		}
		var fullCoverageAt int64
		var maxNonLateMemberUSD float64
		for _, m := range members {
			if m.Coverage == "exempt" {
				continue
			}
			u := m.USD()
			if u <= 0 {
				continue
			}
			nameNorm := strings.ToLower(strings.TrimSpace(m.Name))
			isOwner := ownerNorm != "" && nameNorm == ownerNorm
			joinAt := int64(0)
			if memberJoinAt != nil {
				joinAt = memberJoinAt[nameNorm]
			}
			isLateJoiner := !isOwner && cycleStart > 0 && joinAt > cycleStart+prejoinMinJoinDelayMS
			if isLateJoiner {
				continue
			}
			if u > maxNonLateMemberUSD {
				maxNonLateMemberUSD = u
			}
			if totalMemberUSD > 0 && u/totalMemberUSD >= 0.10 {
				if firstAt := firstPointByMember[m.Name]; firstAt > fullCoverageAt {
					fullCoverageAt = firstAt
				}
			}
		}

		minObsUsed := 2.0
		if earlyBaseline > 0 {
			minObsUsed = 5.0
		}
		ests := make([]float64, 0, len(observations))
		for _, obs := range observations {
			if obs.Used < minObsUsed || obs.Used > 100 || obs.USD == nil || *obs.USD <= 0 {
				continue
			}
			if fullCoverageAt > 0 && obs.At > 0 && obs.At < fullCoverageAt {
				continue
			}
			// Also reject provably partial-coverage points when points history is unavailable:
			// if used% is already >=50% of current used%, yet obs.USD is <15% of a single
			// non-late member's spend, that member had not reported yet at obs.At.
			if maxNonLateMemberUSD > 20 && curUsed >= 5 && obs.Used >= curUsed*0.50 && *obs.USD < maxNonLateMemberUSD*0.15 {
				continue
			}
			v := *obs.USD / (obs.Used / 100.0)
			if v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
				ests = append(ests, v)
			}
		}
		if len(ests) >= 3 {
			return roundMoney2(quotaMedian(ests)), len(ests)
		}
	}
	if earlyBaseline > 0 {
		return earlyBaseline, 0
	}
	if est, _, ok := selectReliableHistoryEstimate(history); ok {
		return est, 0
	}
	return 0, 0
}

func poolCycleBaselineEstimate(pool *Pool) (float64, int) {
	if pool == nil {
		return 0, 0
	}
	return poolCycleBaselineEstimateFromData(pool.Observations, pool.History, pool.Members, nil, pool.Start, pool.Reset, pool.Used, pool.memberJoinAt, pool.ownerEmail)
}

// resolveSteadyBaselineEstimate arbitrates the steady-state full-window baseline
// with a unified priority shared by member metrics and structured audit:
// 1. Cycle observation median (poolCycleBaselineEstimateFromData)
// 2. Clean rest anchor fRest (unconditional override when fRest > 0 && restCount >= 1)
// 3. Same-cycle early-reset baseline only during cold start (cleanUsed < earlyResetAnchorCleanUsedPct || baselineEst == 0).
func resolveSteadyBaselineEstimate(
	observations []QuotaObservation,
	history []Closed,
	members []Member,
	points []QuotaPoint,
	poolStart, poolReset int64,
	poolUsed *float64,
	memberJoinAt map[string]int64,
	ownerEmail string,
	resMeta reserveEstimate,
	cleanUsed float64,
) (baselineEst float64, earlyBaseline float64) {
	baselineEst, _ = poolCycleBaselineEstimateFromData(
		observations,
		history,
		members,
		points,
		poolStart,
		poolReset,
		poolUsed,
		memberJoinAt,
		ownerEmail,
	)
	if resMeta.fRest > 0 && resMeta.restCount >= 1 {
		baselineEst = resMeta.fRest
	}
	earlyBaseline = sameCycleEarlyResetBaseline(history, poolReset)
	if earlyBaseline > 0 {
		if cleanUsed < earlyResetAnchorCleanUsedPct || baselineEst == 0 {
			baselineEst = earlyBaseline
		}
	}
	return baselineEst, earlyBaseline
}

func resolveAuditBaselineAndEstimate(input QuotaInput) (baselineEst, earlyBaseline, cleanUsed, currentEst float64) {
	rawUsed := 0.0
	if input.Used != nil && *input.Used > 0 && *input.Used <= 100 {
		rawUsed = *input.Used
	}
	reserveDeduct := 0.0
	if !input.reserve.leakSuspect && input.reserve.total > 0 {
		reserveDeduct = capEffectiveReserve(rawUsed, input.reserve.total)
	}
	cleanUsed = max(0.0, rawUsed-reserveDeduct)

	baselineEst, earlyBaseline = resolveSteadyBaselineEstimate(
		input.Observations,
		input.History,
		input.Members,
		input.Points,
		input.Start,
		input.Reset,
		input.Used,
		input.MemberJoinAt,
		input.Owner,
		input.reserve,
		cleanUsed,
	)

	// Compute reserve-cleaned single-pool estimate so open active-window
	// reservations never cause estimate_anomaly to evaluate an un-deducted value.
	currentEst = input.Estimate
	if reserveDeduct > 0 && cleanUsed > 0 && !(input.Reason == "recovered" && cleanUsed < 1) {
		switch {
		case input.AtRead > 0:
			currentEst = roundMoney2(input.AtRead / (cleanUsed / 100.0))
		case input.Total.USD() > 0:
			currentEst = roundMoney2(input.Total.USD() / (cleanUsed / 100.0))
		}
	} else if currentEst <= 0 && cleanUsed > 0 && cleanUsed <= 100 &&
		!(input.Reason == "recovered" && cleanUsed < 1) {
		switch {
		case input.AtRead > 0:
			currentEst = roundMoney2(input.AtRead / (cleanUsed / 100.0))
		case input.Total.USD() > 0:
			currentEst = roundMoney2(input.Total.USD() / (cleanUsed / 100.0))
		}
	}
	return baselineEst, earlyBaseline, cleanUsed, currentEst
}

// alignedMemberUSDAtRead aligns a member's reported spend to the official quota
// read timestamp when the official quota reading lags behind the member's
// latest upload or when a strictly smaller aligned AtRead snapshot is present.
func alignedMemberUSDAtRead(m Member, memberUSD float64, poolRead int64, quotaBehindUsage bool) float64 {
	lagged := quotaBehindUsage || (poolRead > 0 && m.At > poolRead)
	if lagged {
		if m.AtRead > 0 {
			return min(m.AtRead, memberUSD)
		}
		return 0
	}
	if m.AtRead > 0 && m.AtRead+quotaEpsilon < memberUSD {
		return m.AtRead
	}
	return memberUSD
}

func detectPrejoinPollution(
	members []Member,
	poolStart, poolReset, poolRead int64,
	poolUsed *float64,
	quotaBehindUsage bool,
	poolTotalUSD, baselineEst float64,
	observations []QuotaObservation,
	memberJoinAt map[string]int64,
	ownerEmail string,
) []prejoinSuspect {
	cycleStart := poolStart
	if cycleStart == 0 && poolReset > 0 {
		cycleStart = poolReset - weekMS
	}
	ownerNorm := strings.ToLower(strings.TrimSpace(ownerEmail))
	var suspects []prejoinSuspect

	for _, m := range members {
		if m.Coverage == "exempt" {
			continue
		}
		memberUSD := m.USD()
		if memberUSD <= 0 {
			continue
		}
		nameNorm := strings.ToLower(strings.TrimSpace(m.Name))
		isOwner := ownerNorm != "" && nameNorm == ownerNorm
		disp := memberPublicDisplayName(m)
		alignedUSD := alignedMemberUSDAtRead(m, memberUSD, poolRead, quotaBehindUsage)

		var reasons []string

		// Check A: single member's baseline-implied share exceeds entire pool's official used% by >15%.
		// Exempt the family owner (consistent with Check B/C) and align spend to official quota read
		// time when the member's upload is newer than the official reading or quota is lagging.
		if !isOwner && baselineEst > 0 && poolUsed != nil && *poolUsed > 0 {
			checkAUSD := alignedUSD
			if checkAUSD > 20 {
				impliedPct := (checkAUSD / baselineEst) * 100.0
				if impliedPct > *poolUsed*1.15 {
					reasons = append(reasons, fmt.Sprintf("单人上报 $%.2f（按稳态基线 $%.0f 折算占 %.1f%%）已超过全组官方已用 %.1f%%", checkAUSD, baselineEst, impliedPct, *poolUsed))
				}
			}
		}

		// Check B: large share of historical 30m buckets strictly pre-dates member's join/invite time.
		joinAt := int64(0)
		if memberJoinAt != nil {
			joinAt = memberJoinAt[nameNorm]
		}
		if !isOwner && cycleStart > 0 && joinAt > cycleStart+prejoinMinJoinDelayMS && len(m.buckets) > 0 {
			cutoffMS := joinAt - prejoinBucketGraceMS
			var prejoinUSD float64
			prejoinBuckets := 0
			for _, b := range m.buckets {
				if b.At*1000 < cutoffMS {
					prejoinUSD += b.USD()
					prejoinBuckets++
				}
			}
			if prejoinUSD >= 20 && prejoinUSD/memberUSD >= 0.60 {
				reasons = append(reasons, fmt.Sprintf("含 %d 个入组前历史分桶（$%.2f，占本人上报 %.0f%%）", prejoinBuckets, prejoinUSD, (prejoinUSD/memberUSD)*100.0))
			}
		}

		// Check C: member holds >30% of pool spend while official used% delta since join is <1/3 of implied delta.
		// Require an official quota reading taken after the member joined (poolRead > joinAt) and align the
		// member's spend to poolRead so post-join consumption during an official refresh lag cannot false-positive.
		checkCUSD := alignedUSD
		if !isOwner && cycleStart > 0 && joinAt > cycleStart+prejoinMinJoinDelayMS &&
			poolRead > joinAt &&
			baselineEst > 0 && poolUsed != nil && *poolUsed > 0 && poolTotalUSD > 0 &&
			checkCUSD > 30 && checkCUSD/poolTotalUSD > 0.30 {
			var beforeTS int64
			var usedBefore float64
			foundBefore := false
			for _, obs := range observations {
				if obs.At > 0 && obs.At <= joinAt && obs.Used >= 0 && obs.Used <= 100 && obs.At >= beforeTS {
					beforeTS = obs.At
					usedBefore = obs.Used
					foundBefore = true
				}
			}
			if foundBefore {
				deltaUsed := max(0.0, *poolUsed-usedBefore)
				impliedDelta := (checkCUSD / baselineEst) * 100.0
				if impliedDelta > 3.0*max(deltaUsed, 0.5) {
					reasons = append(reasons, fmt.Sprintf("占全组金额 %.0f%% 但入组后官方已用仅增 %.1f%%（折算需 %.1f%%）", (checkCUSD/poolTotalUSD)*100.0, deltaUsed, impliedDelta))
				}
			}
		}

		if len(reasons) > 0 {
			suspects = append(suspects, prejoinSuspect{
				Member:      m.Name,
				DisplayName: disp,
				Detail:      fmt.Sprintf("成员 %s 疑似含入组前/组外旧账：%s。", disp, strings.Join(reasons, "；")),
			})
		}
	}
	return suspects
}

func (audit *QuotaAudit) applyStructuredAnomalies(input QuotaInput) {
	if audit == nil {
		return
	}
	baselineEst, earlyBaseline, cleanUsed, currentEst := resolveAuditBaselineAndEstimate(input)

	var highSignals []QuotaSignal
	var otherSignals []QuotaSignal

	// 0. leak_risk: real consumption (ΔsessionUsed ≈ 4·Δused) exceeded reported USD
	// under clean rest anchor — never mask this as an active-window reservation.
	if input.reserve.leakSuspect && input.reserve.leakDetail != "" {
		highSignals = append(highSignals, QuotaSignal{
			Kind:   "leak_risk",
			Detail: input.reserve.leakDetail,
		})
	}

	// Pre-compute prejoin_pollution suspects so estimate_anomaly can perform
	// dual-basis verification when active reserves are deducted against a non-rest baseline.
	suspects := detectPrejoinPollution(
		input.Members,
		input.Start,
		input.Reset,
		input.Read,
		input.Used,
		input.QuotaBehindUsage,
		input.Total.USD(),
		baselineEst,
		input.Observations,
		input.MemberJoinAt,
		input.Owner,
	)

	// 1. estimate_anomaly: current clean single-pool estimate deviates >+30% or <-25%
	// from steady baseline. Suppress during the cold-start early-reset anchor/blend
	// window (cleanUsed < 3%) where singlePoolEstimate has not yet converged 100% to live.
	earlyCleanUsed := cleanUsed
	if !input.reserve.leakSuspect && input.Used != nil && *input.Used > 0 && *input.Used <= 100 && input.reserve.rawTotal > 0 && *input.Used-input.reserve.rawTotal >= minReservedUsedLeft {
		earlyCleanUsed = min(earlyCleanUsed, max(0.0, *input.Used-input.reserve.rawTotal))
	}
	earlyAnchorPhase := earlyBaseline > 0 && earlyCleanUsed < earlyResetFullLiveCleanUsedPct
	if !earlyAnchorPhase && baselineEst > 0 && currentEst > 0 {
		ratio := (currentEst - baselineEst) / baselineEst
		if ratio > 0.30 {
			// Guard: early post-reset rawUsed observations carry open reservations
			// that depress the post-reset median; never flag a clean single-pool
			// estimate as "异常偏高" when it is <= 1.30x of the same-cycle pre-reset baseline.
			allowHigh := earlyBaseline <= 0 || currentEst > earlyBaseline*1.30
			// Dual-basis guard: when active reserves were deducted and baseline did
			// not come from a clean rest anchor (fRest <= 0), require raw un-deducted
			// estimate to also exceed 1.30x baseline (or independent prejoin_pollution
			// evidence) before emitting a high-severity historical-spend anomaly.
			if allowHigh {
				rawUsed := 0.0
				if input.Used != nil && *input.Used > 0 && *input.Used <= 100 {
					rawUsed = *input.Used
				}
				reserveDeduct := 0.0
				if !input.reserve.leakSuspect && input.reserve.total > 0 {
					reserveDeduct = capEffectiveReserve(rawUsed, input.reserve.total)
				}
				hasCleanRestBaseline := input.reserve.fRest > 0 && input.reserve.restCount >= 1
				if reserveDeduct > 0 && !hasCleanRestBaseline && len(suspects) == 0 && rawUsed > 0 {
					spend := input.AtRead
					if spend <= 0 {
						spend = input.Total.USD()
					}
					if spend > 0 {
						rawEst := roundMoney2(spend / (rawUsed / 100.0))
						if rawEst <= baselineEst*1.30 {
							allowHigh = false
						}
					}
				}
			}
			if allowHigh {
				highSignals = append(highSignals, QuotaSignal{
					Kind:   "estimate_anomaly",
					Detail: fmt.Sprintf("整窗估值 $%.0f 较本周期稳态中位数 $%.0f 异常偏高 +%d%%，疑似含组外或入组前历史消费。", currentEst, baselineEst, int(math.Round(ratio*100))),
				})
			}
		} else if ratio < -0.25 {
			highSignals = append(highSignals, QuotaSignal{
				Kind:   "estimate_anomaly",
				Detail: fmt.Sprintf("整窗估值 $%.0f 较本周期稳态中位数 $%.0f 异常偏低 -%d%%，疑似额度虚涨、成员漏报或存在未定价调用。", currentEst, baselineEst, int(math.Round(-ratio*100))),
			})
		}
	}

	// 2. prejoin_pollution: single member outlier or heavy pre-join buckets.
	for _, s := range suspects {
		highSignals = append(highSignals, QuotaSignal{
			Kind:   "prejoin_pollution",
			Member: s.Member,
			Detail: s.Detail,
		})
	}

	// 3. unpriced_gap: >=10 unpriced calls on a member or across the pool.
	memberUnpricedFound := false
	for _, m := range input.Members {
		if m.Coverage == "exempt" || m.Unpriced < 10 {
			continue
		}
		memberUnpricedFound = true
		disp := memberPublicDisplayName(m)
		summary, items := SummarizeUnpricedModels(m.Unpriced, m.Models)
		topModel := ""
		if len(items) > 0 {
			topModel = items[0].Model
		}
		otherSignals = append(otherSignals, QuotaSignal{
			Kind:   "unpriced_gap",
			Model:  topModel,
			Member: m.Name,
			Detail: fmt.Sprintf("成员 %s 存在 %d 次未定价调用未计入美元金额（%s），可能导致实际消费低估。", disp, m.Unpriced, summary),
		})
	}
	if !memberUnpricedFound && input.Total.Unpriced >= 10 {
		summary, items := SummarizeUnpricedModels(input.Total.Unpriced, input.Total.Models)
		topModel := ""
		if len(items) > 0 {
			topModel = items[0].Model
		}
		otherSignals = append(otherSignals, QuotaSignal{
			Kind:   "unpriced_gap",
			Model:  topModel,
			Detail: fmt.Sprintf("全池存在 %d 次未定价调用未计入美元金额（%s），可能导致实际消费低估。", input.Total.Unpriced, summary),
		})
	}

	if len(highSignals) == 0 && len(otherSignals) == 0 {
		return
	}

	type sigKey struct {
		kind, member, model string
	}
	seen := make(map[sigKey]bool, len(audit.Signals)+len(highSignals)+len(otherSignals))
	merged := make([]QuotaSignal, 0, len(audit.Signals)+len(highSignals)+len(otherSignals))
	appendUnique := func(sig QuotaSignal) {
		k := sigKey{sig.Kind, sig.Member, sig.Model}
		if seen[k] {
			return
		}
		seen[k] = true
		merged = append(merged, sig)
	}

	// High-severity anomalies always override "limited"/"learning"/"ok" -> "review"
	// and suppress passive "暂不判断差额" coverage disclaimers.
	if len(highSignals) > 0 {
		audit.Status = "review"
		for _, sig := range highSignals {
			appendUnique(sig)
		}
		for _, sig := range otherSignals {
			appendUnique(sig)
		}
		for _, existing := range audit.Signals {
			if existing.Kind == "coverage" && strings.Contains(existing.Detail, "暂不判断差额") {
				continue
			}
			appendUnique(existing)
		}
	} else {
		for _, existing := range audit.Signals {
			appendUnique(existing)
		}
		for _, sig := range otherSignals {
			appendUnique(sig)
		}
		if audit.Status == "ok" {
			audit.Status = "review"
		}
	}

	audit.Signals = merged[:min(16, len(merged))]
}

func poolHasPrejoinSuspect(pool *Pool, baselineEst float64, ownerEmail string) bool {
	if pool == nil {
		return false
	}
	if pool.Audit != nil && slices.ContainsFunc(pool.Audit.Signals, func(s QuotaSignal) bool {
		return s.Kind == "prejoin_pollution"
	}) {
		return true
	}
	if ownerEmail == "" {
		ownerEmail = pool.ownerEmail
	}
	return len(detectPrejoinPollution(pool.Members, pool.Start, pool.Reset, pool.Read, pool.Used, pool.QuotaBehindUsage, pool.Total.USD(), baselineEst, pool.Observations, pool.memberJoinAt, ownerEmail)) > 0
}
