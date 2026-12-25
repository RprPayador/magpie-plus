package family

import (
	"cmp"
	"maps"
	"math"
	"slices"
)

type QuotaInput struct {
	Group, Pool      string
	Start            int64
	Reset            int64
	Read             int64
	QuotaBehindUsage bool
	CapacityX        float64
	IntervalSeconds  int
	Limited          bool
	Excluded         map[string]string
	Used             *float64
	AtRead           float64
	Estimate         float64
	Total            Amount
	Reason           string
	Owner            string
	Points           []QuotaPoint
	Members          []Member
	Observations     []QuotaObservation
	History          []Closed
	MemberJoinAt     map[string]int64
	reserve          reserveEstimate
}

type QuotaPoint struct {
	Name   string `json:"name"`
	At     int64  `json:"at"`
	Window Window `json:"window"`
}

type QuotaAudit struct {
	CapacityX  *float64        `json:"capacityX"`
	ObservedX  *float64        `json:"observedX"`
	ExplainedX *float64        `json:"explainedX"`
	UnknownX   *float64        `json:"unknownX"`
	Status     string          `json:"status"`
	Samples    int             `json:"samples"`
	Rates      []QuotaRate     `json:"rates"`
	Members    []QuotaMember   `json:"members"`
	Intervals  []QuotaInterval `json:"intervals"`
	Signals    []QuotaSignal   `json:"signals"`
}

type QuotaRate struct {
	Model   string  `json:"model"`
	USDPerX float64 `json:"usdPerX"`
	Samples int     `json:"samples"`
}

type QuotaMember struct {
	Name       string   `json:"name"`
	EstimatedX *float64 `json:"estimatedX"`
}

type QuotaInterval struct {
	Start      int64    `json:"start"`
	End        int64    `json:"end"`
	ObservedX  *float64 `json:"observedX"`
	ExplainedX *float64 `json:"explainedX"`
	UnknownX   *float64 `json:"unknownX"`
	Status     string   `json:"status"`
	USD        *float64 `json:"usd"`
}

type QuotaSignal struct {
	Kind   string `json:"kind"`
	Model  string `json:"model"`
	Member string `json:"member"`
	Detail string `json:"detail"`
}

const quotaEpsilon = 1e-7

type quotaBill map[string]float64

func quotaModels(amount Amount) (quotaBill, bool) {
	if amount.Unpriced != 0 || amount.Incomplete || amount.Overlap || amount.Retained || !amount.valid() {
		return nil, false
	}
	bill := make(quotaBill, len(amount.Models))
	var sum float64
	for _, part := range amount.Models {
		if part.Unpriced != 0 || part.Incomplete || part.Overlap || part.Retained || len(part.Models) != 0 {
			return nil, false
		}
		if usd := part.USD(); usd > 0 {
			bill[part.Model] = usd
			sum += usd
		}
	}
	return bill, math.Abs(sum-amount.USD()) <= quotaEpsilon
}

func (bill quotaBill) covers(before quotaBill) bool {
	for model, usd := range before {
		if bill[model]+quotaEpsilon < usd {
			return false
		}
	}
	return true
}

type quotaRecord struct {
	at, read, last int64
	from           int64
	atRead         float64
	bill           quotaBill
}

func (record quotaRecord) cutoff(read int64) quotaBill {
	if record.last <= read {
		return record.bill
	}
	if record.read != read {
		return nil
	}
	if record.atRead == 0 {
		return quotaBill{}
	}
	if len(record.bill) == 1 {
		for model := range record.bill {
			return quotaBill{model: record.atRead}
		}
	}
	return nil
}

type quotaCut struct {
	read  int64
	used  float64
	bills []quotaBill
}

type quotaDelta struct {
	start, end int64
	observed   float64
	usd        float64
	bill       quotaBill
	member     string
	pending    bool
}

func (cut quotaCut) since(before quotaCut, input QuotaInput, active []int) (quotaDelta, bool) {
	change := quotaDelta{
		start: before.read, end: cut.read,
		observed: (cut.used - before.used) * (input.CapacityX / 100),
		bill:     quotaBill{},
	}
	changedCount := 0
	for pos, bill := range cut.bills {
		prior := before.bills[pos]
		if !bill.covers(prior) {
			return quotaDelta{}, false
		}
		changed := false
		for model, usd := range bill {
			if diff := usd - prior[model]; diff > quotaEpsilon {
				changed = true
				change.bill[model] += diff
			}
		}
		if changed {
			changedCount++
			change.member = input.Members[active[pos]].Name
		}
	}
	if changedCount != 1 {
		change.member = ""
	}
	for _, model := range slices.Sorted(maps.Keys(change.bill)) {
		change.usd += change.bill[model]
	}
	return change, true
}

func quotaPeriod(input QuotaInput) int64 {
	seconds := input.IntervalSeconds
	if seconds <= 0 {
		seconds = defaultSyncSeconds
	}
	return int64(min(seconds, maxSyncSeconds)) * 1000
}

type quotaTimeline struct {
	series   [][]quotaRecord
	active   []int
	excluded map[string]string
	used     map[int64]float64
	gaps     map[int64]bool
	lastAt   int64
	limited  bool
	partial  bool
}

func memberExclusionReason(member Member) string {
	switch {
	case member.Coverage == "exempt":
		return "exempt"
	case member.Coverage == "stale":
		return "stale"
	case member.Coverage == "waiting" || member.At == 0:
		return "waiting"
	case member.Unpriced > 0:
		return "unpriced"
	case member.Retained:
		return "retained"
	case member.Overlap:
		return "overlap"
	}
	for _, part := range member.Models {
		switch {
		case part.Unpriced > 0:
			return "unpriced"
		case part.Retained:
			return "retained"
		case part.Overlap:
			return "overlap"
		}
	}
	return "incomplete"
}

func quotaCurrent(member Member) (quotaBill, bool) {
	if member.Coverage == "partial" && slices.Equal(member.Reasons, []string{"coverage-start"}) {
		member.Incomplete = false
	} else if member.Coverage != "" && member.Coverage != "complete" || len(member.Reasons) != 0 {
		return nil, false
	}
	return quotaModels(member.Amount)
}

func quotaSeries(input QuotaInput) quotaTimeline {
	excluded := make(map[string]string, len(input.Excluded))
	maps.Copy(excluded, input.Excluded)
	timeline := quotaTimeline{
		series:   make([][]quotaRecord, len(input.Members)),
		excluded: excluded,
		used:     map[int64]float64{},
		gaps:     map[int64]bool{},
		limited:  input.Limited,
	}
	exclude := func(name, reason string) {
		if _, exists := timeline.excluded[name]; !exists {
			timeline.excluded[name] = reason
		}
	}
	roster := make(map[string]int, len(input.Members))
	for index, member := range input.Members {
		if _, duplicate := roster[member.Name]; duplicate || member.Name == "" {
			timeline.limited = true
		}
		roster[member.Name] = index
		timeline.partial = timeline.partial || member.Coverage == "partial"
		if member.Coverage == "exempt" {
			exclude(member.Name, "exempt")
			continue
		}
		if member.Coverage == "stale" || member.Coverage == "waiting" {
			exclude(member.Name, member.Coverage)
			continue
		}
		if member.At == 0 && len(input.Points) > 0 {
			exclude(member.Name, "waiting")
			continue
		}
		if _, priced := quotaCurrent(member); !priced {
			exclude(member.Name, memberExclusionReason(member))
		}
	}
	for _, point := range input.Points {
		window := point.Window
		if window.Pool != "" && window.Pool != input.Pool || window.Reset != 0 && window.Reset != input.Reset {
			continue
		}
		timeline.lastAt = max(timeline.lastAt, point.At)
		read := window.Read
		if read <= 0 || read < input.Reset-weekMS || read >= input.Reset || point.At >= input.Reset || read > point.At {
			timeline.used[point.At] = -1
			continue
		}
		prior, exists := timeline.used[read]
		if window.Used == nil || !(*window.Used >= 0 && *window.Used <= 100) || window.Conflict ||
			exists && math.Abs(prior-*window.Used) > quotaEpsilon {
			timeline.used[read] = -1
			continue
		}
		timeline.used[read] = *window.Used
		if window.CoverageFrom > input.Reset-weekMS && window.CoverageFrom > 0 {
			window.Incomplete = false
			timeline.partial = true
		}
		index, known := roster[point.Name]
		if !known {
			timeline.gaps[read] = true
			continue
		}
		if timeline.excluded[point.Name] != "" {
			continue
		}
		bill, priced := quotaModels(window.Amount)
		if !priced || window.Recovered || window.Last > point.At ||
			window.Last != 0 && window.Last <= read && math.Abs(window.AtRead-window.USD()) > quotaEpsilon ||
			window.CoverageFrom > read || !(window.AtRead >= 0 && window.AtRead <= window.USD()+quotaEpsilon) {
			timeline.gaps[read] = true
			continue
		}
		timeline.series[index] = append(timeline.series[index], quotaRecord{point.At, read, window.Last, window.CoverageFrom, window.AtRead, bill})
	}
	for index, records := range timeline.series {
		name := input.Members[index].Name
		if timeline.excluded[name] != "" {
			continue
		}
		slices.SortFunc(records, func(left, right quotaRecord) int { return cmp.Compare(left.at, right.at) })
		for pos := 1; pos < len(records); pos++ {
			last, next := records[pos-1], records[pos]
			if !next.bill.covers(last.bill) || next.read < last.read || next.from != last.from ||
				next.at == last.at && (last.read != next.read || last.last != next.last || !last.bill.covers(next.bill)) ||
				next.read == last.read && math.Abs(next.atRead-last.atRead) > quotaEpsilon {
				timeline.gaps[next.read] = true
				if next.at == last.at {
					timeline.gaps[last.read] = true
				}
			}
		}
		current, priced := quotaCurrent(input.Members[index])
		if !priced {
			exclude(name, memberExclusionReason(input.Members[index]))
		} else if len(timeline.used) > 0 && (len(records) == 0 || !current.covers(records[len(records)-1].bill)) {
			exclude(name, "history_mismatch")
		}
	}
	timeline.active = make([]int, 0, len(input.Members))
	for index, member := range input.Members {
		if timeline.excluded[member.Name] == "" {
			timeline.active = append(timeline.active, index)
		} else {
			timeline.partial = true
		}
	}
	if len(timeline.active) == 0 {
		timeline.limited = true
	}
	return timeline
}

func (timeline *quotaTimeline) align(read, period int64) quotaCut {
	cut := quotaCut{read: read, used: timeline.used[read], bills: make([]quotaBill, 0, len(timeline.active))}
	for _, index := range timeline.active {
		records := timeline.series[index]
		for len(records) > 0 && records[0].at < read {
			records = records[1:]
		}
		timeline.series[index] = records
		if len(records) == 0 || records[0].at-read > 2*period || records[0].from > read {
			return quotaCut{}
		}
		bill := records[0].cutoff(read)
		if bill == nil {
			return quotaCut{}
		}
		cut.bills = append(cut.bills, bill)
	}
	return cut
}

func (timeline *quotaTimeline) resolution() float64 {
	step := 1.0
	for _, percent := range timeline.used {
		for step > .0000011 && math.Abs(percent-math.Round(percent/step)*step) > quotaEpsilon {
			step /= 10
		}
	}
	return step
}

func (timeline *quotaTimeline) changes(input QuotaInput, audit *QuotaAudit, step float64) ([]quotaDelta, []quotaBill) {
	reads := slices.Sorted(maps.Keys(timeline.used))
	if len(reads) == 0 {
		return nil, nil
	}
	latest := reads[len(reads)-1]
	if audit.CapacityX != nil && timeline.used[latest] >= 0 {
		audit.ObservedX = new(timeline.used[latest] * (input.CapacityX / 100))
	}
	if latest <= 0 || timeline.lastAt-latest > freshWindow(input.IntervalSeconds) {
		timeline.limited = true
	}
	if timeline.limited || audit.CapacityX == nil {
		return nil, nil
	}
	var changes []quotaDelta
	var anchor quotaCut
	var aligned, waiting int64
	var priorUsed float64
	period := quotaPeriod(input)
	target := max(2*step, min(4*step, 100/input.CapacityX))
	for _, read := range reads {
		used := timeline.used[read]
		if used < 0 || timeline.gaps[read] || used+quotaEpsilon < priorUsed {
			timeline.partial = true
			anchor, priorUsed, waiting = quotaCut{}, 0, 0
			continue
		}
		priorUsed = used
		cut := timeline.align(read, period)
		if cut.read == 0 {
			continue
		}
		if anchor.read != 0 && read-aligned > period+period/2 {
			timeline.partial = true
			anchor, waiting = quotaCut{}, 0
		}
		aligned = read
		if anchor.read != 0 {
			change, ok := cut.since(anchor, input, timeline.active)
			if !ok {
				timeline.partial = true
				anchor, waiting = quotaCut{}, 0
				continue
			}
			if change.usd > 0 || change.observed > quotaEpsilon {
				if change.usd == 0 && waiting == 0 {
					waiting = read
				}
				if read != latest && (cut.used-anchor.used+quotaEpsilon < target || waiting == read) {
					continue
				}
				change.pending = read == latest && (waiting == read || change.observed <= quotaEpsilon)
				changes = append(changes, change)
			}
		}
		anchor, waiting = cut, 0
	}
	if anchor.read == 0 || latest-aligned > 2*period {
		timeline.limited = true
	}
	if anchor.read != latest || timeline.partial || len(changes) > 0 && changes[len(changes)-1].pending {
		return changes, nil
	}
	return changes, anchor.bills
}
