package family

import (
	"maps"
	"math"
	"slices"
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

func (audit *QuotaAudit) totals(input QuotaInput, bills []quotaBill, rates map[string]float64) {
	for index, member := range input.Members {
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

func (audit *QuotaAudit) compare(input QuotaInput, changes []quotaDelta, rates map[string]float64, tick float64) []quotaComparison {
	var evidence []quotaComparison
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
				audit.Intervals = append(audit.Intervals, interval)
				index++
				continue
			}
		}
		audit.Intervals = append(audit.Intervals, interval)
		if direction != 0 {
			audit.Status = "review"
		}
		model := change.soloModel()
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
		if timeline.partial {
			audit.Status = "limited"
			audit.Signals = append(audit.Signals, QuotaSignal{
				Kind: "coverage", Detail: "仅比较授权后读数连续、成员上报完整的区间。",
			})
		}
		tick := step * (input.CapacityX / 100)
		rates := audit.calibrate(changes, tick)
		audit.totals(input, completeBills, rates)
		evidence[index] = audit.compare(input, changes, rates, tick)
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
