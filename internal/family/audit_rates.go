package family

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
)

const (
	quotaMinSamples = 3
	quotaRateSpread = .15
)

func (change quotaDelta) soloModel() string {
	if change.member != "" && len(change.bill) == 1 {
		for model := range change.bill {
			return model
		}
	}
	return ""
}

func quotaMedian(values []float64) float64 {
	slices.Sort(values)
	middle := len(values) / 2
	lower := values[(len(values)-1)/2]
	return lower + (values[middle]-lower)/2
}

func quotaBaseline(values []float64) (float64, int) {
	for end := quotaMinSamples; end <= len(values); end++ {
		recent := values[max(0, end-5):end]
		center := quotaMedian(slices.Clone(recent))
		matches := func(value float64) bool {
			return math.Abs(value-center) <= quotaRateSpread*center
		}
		count := 0
		for _, value := range recent {
			if matches(value) {
				count++
			}
		}
		if count < quotaMinSamples {
			continue
		}
		inliers := make([]float64, 0, len(values))
		for _, value := range values {
			if matches(value) {
				inliers = append(inliers, value)
			}
		}
		return quotaMedian(inliers), len(inliers)
	}
	return 0, 0
}

func (audit *QuotaAudit) calibrate(changes []quotaDelta, tick float64) map[string]float64 {
	samples := map[string][]float64{}
	for _, change := range changes {
		model := change.soloModel()
		if model != "" && change.observed >= 2*tick && change.observed > 0 {
			value := change.usd / change.observed
			if value > 0 && !math.IsInf(value, 0) {
				samples[model] = append(samples[model], value)
			}
		}
	}
	rates := map[string]float64{}
	for _, model := range slices.Sorted(maps.Keys(samples)) {
		if rate, count := quotaBaseline(samples[model]); count > 0 {
			rates[model] = rate
			audit.Rates = append(audit.Rates, QuotaRate{model, rate, count})
			audit.Samples += count
		}
	}
	return rates
}

func (bill quotaBill) estimated(rates map[string]float64) *float64 {
	var total float64
	for _, model := range slices.Sorted(maps.Keys(bill)) {
		if rates[model] == 0 {
			return nil
		}
		total += bill[model] / rates[model]
	}
	if math.IsInf(total, 0) {
		return nil
	}
	return &total
}

func (audit *QuotaAudit) totals(input QuotaInput, bills []quotaBill, rates map[string]float64, excluded map[string]string) {
	for index, member := range input.Members {
		if excluded[member.Name] != "" {
			continue
		}
		if current, ok := quotaCurrent(member); ok {
			audit.Members[index].EstimatedX = current.estimated(rates)
		}
	}
	if audit.ObservedX == nil || len(bills) == 0 || len(rates) == 0 {
		return
	}
	var explained float64
	for _, bill := range bills {
		estimate := bill.estimated(rates)
		if estimate == nil {
			return
		}
		explained += *estimate
	}
	if !math.IsInf(explained, 0) {
		audit.ExplainedX = &explained
		audit.UnknownX = new(max(0, *audit.ObservedX-explained))
		audit.Status = "ok"
	}
}

func quotaDirection(observed, explained, tick float64) int {
	if math.Abs(observed-explained) <= max(tick, .2*max(observed, explained))+quotaEpsilon {
		return 0
	}
	if observed > explained {
		return 1
	}
	return -1
}

func (change quotaDelta) evaluate(rates map[string]float64, tick float64) (QuotaInterval, int) {
	interval := QuotaInterval{
		Start: change.start, End: change.end, USD: &change.usd,
		ObservedX: &change.observed, Status: "learning",
	}
	if len(rates) == 0 || change.pending {
		return interval, 0
	}
	estimate := change.bill.estimated(rates)
	if estimate == nil {
		return interval, 0
	}
	interval.ExplainedX = estimate
	interval.UnknownX = new(max(0, change.observed-*estimate))
	interval.Status = "ok"
	direction := quotaDirection(change.observed, *estimate, tick)
	if direction != 0 {
		interval.Status = "review"
	}
	return interval, direction
}

func quotaReconciles(first, second QuotaInterval, tick float64) bool {
	if first.End != second.Start || first.Status != "review" || second.Status != "review" {
		return false
	}
	observed := *first.ObservedX + *second.ObservedX
	explained := *first.ExplainedX + *second.ExplainedX
	return math.Abs(observed-explained) <= max(tick, .05*observed)+quotaEpsilon
}

func exclusionReasonLabel(reason string) string {
	switch reason {
	case "waiting":
		return "尚未上报"
	case "stale":
		return "离线/同步过期"
	case "history_missing":
		return "历史缺失"
	case "history_invalid":
		return "历史异常"
	case "history_mismatch":
		return "历史未对齐"
	case "unpriced":
		return "存在未定价调用"
	case "retained":
		return "存在保留数据"
	case "overlap":
		return "存在重叠统计"
	case "exempt":
		return "豁免统计"
	default:
		return "记录不完整"
	}
}

func formatExcludedCoverageDetail(input QuotaInput, activeCount int, excluded map[string]string) string {
	missing := make([]string, 0, len(excluded))
	for _, member := range input.Members {
		reason, ok := excluded[member.Name]
		if !ok {
			continue
		}
		missing = append(missing, fmt.Sprintf("%s（%s）", memberPublicDisplayName(member), exclusionReasonLabel(reason)))
	}
	return fmt.Sprintf("局部覆盖：当前仅对已对齐的 %d/%d 名活跃成员执行区间核验；未纳入成员：%s。", activeCount, len(input.Members), strings.Join(missing, "、"))
}

func partialPoolCrossConfirmed(input QuotaInput) bool {
	if input.reserve.leakSuspect {
		return true
	}
	baselineEst, earlyBaseline, cleanUsed, currentEst := resolveAuditBaselineAndEstimate(input)
	earlyAnchorPhase := earlyBaseline > 0 && cleanUsed < earlyResetFullLiveCleanUsedPct
	if !earlyAnchorPhase && baselineEst > 0 && currentEst > 0 {
		ratio := (currentEst - baselineEst) / baselineEst
		if ratio < -0.25 {
			return true
		}
	}
	return false
}

func (audit *QuotaAudit) compare(input QuotaInput, changes []quotaDelta, rates map[string]float64, tick float64, partialExcluded bool) []quotaComparison {
	type evaluatedEntry struct {
		interval  QuotaInterval
		change    quotaDelta
		direction int
	}
	entries := make([]evaluatedEntry, 0, len(changes))
	for index := 0; index < len(changes); index++ {
		change := changes[index]
		interval, direction := change.evaluate(rates, tick)
		if direction != 0 && index+1 < len(changes) {
			next, _ := changes[index+1].evaluate(rates, tick)
			if next.End-change.start <= 3*quotaPeriod(input) && quotaReconciles(interval, next, tick) {
				interval.End = next.End
				interval.ObservedX = new(*interval.ObservedX + *next.ObservedX)
				interval.ExplainedX = new(*interval.ExplainedX + *next.ExplainedX)
				interval.UnknownX = new(max(0, *interval.ObservedX-*interval.ExplainedX))
				interval.USD = new(*interval.USD + *next.USD)
				interval.Status = "ok"
				entries = append(entries, evaluatedEntry{interval: interval, change: change, direction: 0})
				index++
				continue
			}
		}
		entries = append(entries, evaluatedEntry{interval: interval, change: change, direction: direction})
	}

	type soloKey struct {
		member string
		model  string
	}
	var soloPosCount map[soloKey]int
	poolCrossConfirmed := false
	if partialExcluded {
		poolCrossConfirmed = partialPoolCrossConfirmed(input)
		soloPosCount = make(map[soloKey]int)
		for _, entry := range entries {
			if entry.direction > 0 && entry.change.observed >= 2*tick {
				if model := entry.change.soloModel(); model != "" {
					soloPosCount[soloKey{entry.change.member, model}]++
				}
			}
		}
	}

	var evidence []quotaComparison
	for _, entry := range entries {
		interval := entry.interval
		change := entry.change
		direction := entry.direction
		model := change.soloModel()
		if partialExcluded && direction > 0 {
			repeatedSolo := model != "" && soloPosCount[soloKey{change.member, model}] >= 2
			if repeatedSolo || poolCrossConfirmed {
				interval.Status = "review"
				audit.Status = "review"
				evidence = append(evidence, quotaComparison{model, change.member, change.end, direction})
			} else {
				// Under partial coverage, a single unexplained positive residual may come
				// from an excluded/offline member; keep the interval visible without falsely
				// escalating or attributing under-reporting to an active member.
				interval.Status = "partial"
			}
			audit.Intervals = append(audit.Intervals, interval)
			continue
		}
		audit.Intervals = append(audit.Intervals, interval)
		if direction != 0 {
			audit.Status = "review"
		}
		if direction != 0 || interval.Status == "ok" && model != "" && change.observed >= 2*tick {
			evidence = append(evidence, quotaComparison{model, change.member, change.end, direction})
		}
	}
	return evidence
}

func analyzeQuota(inputs []QuotaInput) []QuotaAudit {
	results := make([]QuotaAudit, len(inputs))
	evidence := make([][]quotaComparison, len(inputs))
	for index, input := range inputs {
		audit := &results[index]
		audit.Status = "learning"
		audit.Rates = []QuotaRate{}
		audit.Intervals = []QuotaInterval{}
		audit.Signals = []QuotaSignal{}
		audit.Members = make([]QuotaMember, len(input.Members))
		for pos, member := range input.Members {
			audit.Members[pos].Name = member.Name
		}
		if input.CapacityX > 0 && !math.IsInf(input.CapacityX, 0) {
			audit.CapacityX = &input.CapacityX
		}
		timeline := quotaSeries(input)
		step := timeline.resolution()
		changes, completeBills := timeline.changes(input, audit, step)
		if timeline.limited {
			audit.Status = "limited"
			audit.Signals = append(audit.Signals, QuotaSignal{
				Kind: "coverage", Detail: "读数或成员记录无法完整对齐，暂不判断差额。",
			})
			continue
		}
		if audit.CapacityX == nil {
			continue
		}
		hasExcluded := len(timeline.excluded) > 0
		if hasExcluded {
			audit.Status = "partial"
			audit.Signals = append(audit.Signals, QuotaSignal{
				Kind: "coverage", Detail: formatExcludedCoverageDetail(input, len(timeline.active), timeline.excluded),
			})
		} else if timeline.partial {
			audit.Status = "limited"
			audit.Signals = append(audit.Signals, QuotaSignal{
				Kind: "coverage", Detail: "仅比较授权后读数连续、成员上报完整的区间。",
			})
		}
		tick := step * (input.CapacityX / 100)
		rates := audit.calibrate(changes, tick)
		audit.totals(input, completeBills, rates, timeline.excluded)
		evidence[index] = audit.compare(input, changes, rates, tick, hasExcluded)
	}
	quotaSignals(inputs, results, evidence)
	for index := range results {
		audit := &results[index]
		audit.applyStructuredAnomalies(inputs[index])
		audit.Signals = audit.Signals[:min(16, len(audit.Signals))]
		audit.Rates = audit.Rates[:min(128, len(audit.Rates))]
		if len(audit.Intervals) > 64 {
			var selected []QuotaInterval
			for _, interval := range slices.Backward(audit.Intervals[:len(audit.Intervals)-48]) {
				if interval.Status == "review" {
					selected = append(selected, interval)
					if len(selected) == 16 {
						break
					}
				}
			}
			slices.Reverse(selected)
			audit.Intervals = append(selected, audit.Intervals[len(audit.Intervals)-48:]...)
		}
	}
	return results
}
