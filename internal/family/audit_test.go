package family

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
)

const (
	quotaStart = int64(1797638400000)
	quotaStep  = int64(300000)
	carbon     = "gemini-4-carbon"
	neon       = "gemini-4-neon"
)

func quotaFixture(names ...string) QuotaInput {
	input := QuotaInput{Group: "home", Pool: "Gemini", Reset: quotaStart + weekMS, CapacityX: 10, IntervalSeconds: 300}
	for _, name := range names {
		input.Members = append(input.Members, Member{Name: name, Coverage: "complete"})
	}
	quotaPost(&input, 0, "", "", 0)
	return input
}

func quotaPost(input *QuotaInput, percent float64, name, model string, usd float64) {
	at := quotaStart
	used := percent
	if count := len(input.Points); count > 0 {
		prior := input.Points[count-1]
		at = prior.At + quotaStep
		if prior.Window.Used != nil {
			used += *prior.Window.Used
		}
	}
	for index := range input.Members {
		member := &input.Members[index]
		member.At = at
		var last int64
		if count := len(input.Points); count >= len(input.Members) {
			last = input.Points[count-len(input.Members)].Window.Last
		}
		if member.Name == name && usd > 0 {
			member.Input += usd
			member.addModel(model, Amount{Input: usd})
			last = at
		}
		window := Window{Pool: input.Pool, Reset: input.Reset, Used: new(used), Read: at, Last: last, AtRead: member.USD(), Amount: member.Amount}
		window.Models = slices.Clone(member.Models)
		input.Points = append(input.Points, QuotaPoint{Name: member.Name, At: at, Window: window})
	}
}

func quotaTrained(names ...string) QuotaInput {
	input := quotaFixture(names...)
	for range 3 {
		quotaPost(&input, 10, names[0], carbon, 100)
	}
	return input
}

func quotaAssert(test *testing.T, value *float64, want float64) {
	test.Helper()
	if value == nil {
		test.Fatalf("missing result, want %v", want)
	}
	if !(math.Abs(*value-want) < 1e-7) {
		test.Fatalf("got %v, want %v", *value, want)
	}
}

func quotaHas(audit QuotaAudit, kind string) bool {
	return slices.ContainsFunc(audit.Signals, func(signal QuotaSignal) bool { return signal.Kind == kind })
}

func TestFamilyQuotaShortfallAndStableRate(test *testing.T) {
	input := quotaTrained("first", "second")
	for index := 1; index <= 6; index++ {
		quotaPost(&input, 10, "second", carbon, 50)
		audit := analyzeQuota([]QuotaInput{input})[0]
		if audit.Status != "review" || audit.Samples != 3 || !slices.Equal(audit.Rates, []QuotaRate{{carbon, 100, 3}}) {
			test.Fatalf("after %d shortfalls: %+v", index, audit)
		}
		if index == 1 && (!quotaHas(audit, "gap") || audit.Signals[0].Member != "") {
			test.Fatalf("single deviation attributed to a member: %+v", audit.Signals)
		}
		quotaAssert(test, audit.CapacityX, 10)
		quotaAssert(test, audit.ObservedX, 3+float64(index))
		quotaAssert(test, audit.ExplainedX, 3+float64(index)/2)
		quotaAssert(test, audit.UnknownX, float64(index)/2)
		quotaAssert(test, audit.Members[1].EstimatedX, float64(index)/2)
		last := audit.Intervals[len(audit.Intervals)-1]
		if last.Start != quotaStart+int64(index+2)*quotaStep || last.End != last.Start+quotaStep || last.Status != "review" {
			test.Fatalf("wrong interval %+v", last)
		}
		quotaAssert(test, last.USD, 50)
		quotaAssert(test, last.ObservedX, 1)
		quotaAssert(test, last.ExplainedX, .5)
		quotaAssert(test, last.UnknownX, .5)
	}
}

func TestFamilyQuotaDifferentRatesAndMixedUse(test *testing.T) {
	input := quotaTrained("first", "second")
	for range 3 {
		quotaPost(&input, 10, "second", neon, 50)
	}
	quotaPost(&input, 10, "second", neon, 25)
	member := &input.Members[0]
	member.Input += 50
	member.Models[0].Input += 50
	window := &input.Points[len(input.Points)-2].Window
	window.Amount, window.Last, window.AtRead = member.Amount, member.At, member.USD()
	audit := analyzeQuota([]QuotaInput{input})[0]
	if audit.Status != "ok" || len(audit.Signals) > 0 || audit.Samples != 6 ||
		!slices.Equal(audit.Rates, []QuotaRate{{carbon, 100, 3}, {neon, 50, 3}}) {
		test.Fatalf("pricing or mixed-use error: %+v", audit)
	}
	quotaAssert(test, audit.Members[0].EstimatedX, 3.5)
	quotaAssert(test, audit.Members[1].EstimatedX, 3.5)
	quotaAssert(test, audit.ObservedX, 7)
	quotaAssert(test, audit.ExplainedX, 7)
	quotaAssert(test, audit.UnknownX, 0)
	quotaAssert(test, audit.Intervals[6].ExplainedX, 1)
}

func TestFamilyQuotaResumesAfterBreak(test *testing.T) {
	for name, breakReading := range map[string]func(*QuotaPoint){
		"overnight": func(point *QuotaPoint) {
			point.At += 100 * quotaStep
			point.Window.Read = point.At
			point.Window.Last = point.At
		},
		"missing":    func(point *QuotaPoint) { point.Window.Used = nil },
		"conflict":   func(point *QuotaPoint) { point.Window.Conflict = true },
		"recovered":  func(point *QuotaPoint) { point.Window.Recovered = true },
		"unpriced":   func(point *QuotaPoint) { point.Window.Unpriced++ },
		"rollback":   func(point *QuotaPoint) { point.Window.Amount = Amount{} },
		"percentage": func(point *QuotaPoint) { point.Window.Used = new(5.0) },
	} {
		test.Run(name, func(test *testing.T) {
			input := quotaTrained("solo")
			quotaPost(&input, 10, "solo", carbon, 1)
			breakReading(&input.Points[4])
			quotaPost(&input, 10, "solo", carbon, 100)
			quotaPost(&input, 10, "solo", carbon, 50)
			audit := analyzeQuota([]QuotaInput{input})[0]
			if audit.Status != "review" || len(audit.Rates) != 1 || math.Abs(audit.Rates[0].USDPerX-100) > 1e-7 {
				test.Fatalf("never resumed: %+v", audit)
			}
			for _, interval := range audit.Intervals {
				if interval.Start < input.Points[4].At && interval.End >= input.Points[4].At {
					test.Fatalf("compared across a gap: %+v", interval)
				}
			}
			quotaAssert(test, audit.Intervals[len(audit.Intervals)-1].UnknownX, .5)
		})
	}
}

func TestFamilyQuotaLateAuthorization(test *testing.T) {
	input := quotaTrained("solo")
	quotaPost(&input, 10, "solo", carbon, 50)
	for index := range input.Points {
		point := &input.Points[index]
		point.At += 10 * quotaStep
		point.Window.Read = point.At
		*point.Window.Used += 30
		point.Window.CoverageFrom = quotaStart + 10*quotaStep
		point.Window.Incomplete = true
	}
	member := &input.Members[0]
	member.At += 10 * quotaStep
	member.Coverage = "partial"
	member.Reasons = []string{"coverage-start"}
	member.Incomplete = true
	audit := analyzeQuota([]QuotaInput{input})[0]
	if audit.Status != "review" || audit.Samples != 3 || audit.UnknownX != nil || len(audit.Intervals) != 4 {
		test.Fatalf("incorrect partial-window calculation: %+v", audit)
	}
	quotaAssert(test, audit.Intervals[3].UnknownX, .5)
	member.Reasons = append(member.Reasons, "overlap")
	audit = analyzeQuota([]QuotaInput{input})[0]
	if audit.Status != "limited" || audit.UnknownX != nil || audit.Samples != 0 {
		test.Fatalf("partial coverage treated as complete: %+v", audit)
	}
}

func TestFamilyQuotaSmallDeductions(test *testing.T) {
	input := quotaFixture("solo")
	for index := 1; index <= 100; index++ {
		percent := math.Floor(float64(index)/5) - math.Floor(float64(index-1)/5)
		quotaPost(&input, percent, "solo", carbon, 2)
	}
	audit := analyzeQuota([]QuotaInput{input})[0]
	if audit.Status != "ok" || len(audit.Rates) != 1 || math.Abs(audit.Rates[0].USDPerX-100) > .001 || len(audit.Intervals) > 10 {
		test.Fatalf("quantized readings created noise: %+v", audit)
	}
	quotaAssert(test, audit.UnknownX, 0)
	quotaPost(&input, 10, "solo", carbon, 50)
	audit = analyzeQuota([]QuotaInput{input})[0]
	if audit.Status != "review" {
		test.Fatalf("missed shortfall after small deductions: %+v", audit)
	}
	quotaAssert(test, audit.Intervals[len(audit.Intervals)-1].UnknownX, .5)
}

func TestFamilyQuotaFineReadings(test *testing.T) {
	input := quotaFixture("solo")
	*input.Points[0].Window.Used = 56.546059
	for range 4 {
		quotaPost(&input, .007391, "solo", carbon, .07391)
	}
	quotaPost(&input, .007391, "solo", carbon, .036955)
	audit := analyzeQuota([]QuotaInput{input})[0]
	if audit.Status != "review" || audit.Samples != 4 || len(audit.Intervals) != 5 || math.Abs(audit.Rates[0].USDPerX-100) > .00001 {
		test.Fatalf("sub-percent usage was lost: %+v", audit)
	}
	quotaAssert(test, audit.Intervals[4].UnknownX, .00036955)
}

func TestFamilyQuotaPeerPrivacy(test *testing.T) {
	home := quotaTrained("local", "other")
	quotaPost(&home, 10, "other", carbon, 50)
	quotaPost(&home, 10, "other", carbon, 50)
	peer := quotaTrained("privateMember")
	peer.Group = "privateGroup"
	quotaPost(&peer, 10, "privateMember", carbon, 50)
	quotaPost(&peer, 10, "privateMember", "privateModel", 123.456)
	audits := analyzeQuota([]QuotaInput{peer, home})
	if len(audits) != 2 || !quotaHas(audits[1], "policy") || quotaHas(audits[1], "member") || !quotaHas(audits[0], "policy") {
		test.Fatalf("missed common change: %+v", audits)
	}
	raw, err := json.Marshal(audits[1])
	if err != nil || strings.Contains(string(raw), "private") || strings.Contains(string(raw), "123.456") {
		test.Fatalf("leaked peer data: %s (%v)", raw, err)
	}
	peer.Pool = "other-pool"
	for index := range peer.Points {
		peer.Points[index].Window.Pool = peer.Pool
	}
	local := analyzeQuota([]QuotaInput{home, peer})[0]
	if !quotaHas(local, "member") || quotaHas(local, "policy") {
		test.Fatalf("unrelated pool: %+v", local.Signals)
	}
}

func TestFamilyQuotaSharedChangeOrLocalDifference(test *testing.T) {
	input := quotaTrained("first", "second")
	quotaPost(&input, 10, "second", carbon, 50)
	quotaPost(&input, 10, "second", carbon, 50)
	audit := analyzeQuota([]QuotaInput{input})[0]
	if len(audit.Signals) != 1 || audit.Signals[0].Kind != "member" || audit.Signals[0].Member != "second" || audit.Signals[0].Model != carbon {
		test.Fatalf("same-model comparison missing: %+v", audit.Signals)
	}
	quotaPost(&input, 10, "first", carbon, 50)
	audit = analyzeQuota([]QuotaInput{input})[0]
	if len(audit.Signals) != 1 || audit.Signals[0].Kind != "policy" || audit.Signals[0].Member != "" {
		test.Fatalf("common change attributed to one member: %+v", audit.Signals)
	}
}

func TestFamilyQuotaUncertainCoverage(test *testing.T) {
	for name, edit := range map[string]func(*QuotaInput){
		"limited": func(input *QuotaInput) { input.Limited = true },
		"exempt": func(input *QuotaInput) {
			input.Members = append(input.Members, Member{Name: "first", Coverage: "exempt"}, Member{Name: "second", Coverage: "exempt"})
		},
		"partial":     func(input *QuotaInput) { input.Members[0].Coverage = "partial" },
		"stale":       func(input *QuotaInput) { input.Members[0].Coverage = "stale" },
		"waiting":     func(input *QuotaInput) { input.Members = append(input.Members, Member{Name: "waiting"}) },
		"same name":   func(input *QuotaInput) { input.Members = append(input.Members, input.Members[0]) },
		"unpriced":    func(input *QuotaInput) { input.Members[0].Unpriced++ },
		"overlap":     func(input *QuotaInput) { input.Members[0].Overlap = true },
		"retained":    func(input *QuotaInput) { input.Members[0].Retained = true },
		"incomplete":  func(input *QuotaInput) { input.Members[0].Incomplete = true },
		"unassigned":  func(input *QuotaInput) { input.Members[0].Input++ },
		"model error": func(input *QuotaInput) { input.Members[0].Models[0].Unpriced = 1 },
		"model zero":  func(input *QuotaInput) { input.Members[0].Models = nil },
		"no reading":  func(input *QuotaInput) { input.Points[4].Window.Used = nil },
		"nonfinite":   func(input *QuotaInput) { input.Points[4].Window.Used = new(math.NaN()) },
		"recovery":    func(input *QuotaInput) { input.Points[4].Window.Used = new(2.0) },
		"duplicate conflict": func(input *QuotaInput) {
			duplicate := input.Points[4]
			duplicate.Window.Used = new(55.0)
			input.Points = append(input.Points, duplicate)
		},
		"stale cached reading": func(input *QuotaInput) {
			duplicate := input.Points[4]
			duplicate.At += 12 * quotaStep
			input.Points = append(input.Points, duplicate)
		},
	} {
		test.Run(name, func(test *testing.T) {
			input := quotaTrained("solo")
			quotaPost(&input, 10, "solo", carbon, 50)
			edit(&input)
			audit := analyzeQuota([]QuotaInput{input})[0]
			if audit.Status != "limited" || audit.UnknownX != nil || audit.ExplainedX != nil || audit.Samples != 0 ||
				len(audit.Rates) != 0 || len(audit.Intervals) != 0 || len(audit.Signals) != 1 || !quotaHas(audit, "coverage") {
				test.Fatalf("insufficient evidence: %+v", audit)
			}
			if _, err := json.Marshal(audit); err != nil {
				test.Fatal(err)
			}
		})
	}
}

func TestFamilyQuotaLearningAndUnknownValues(test *testing.T) {
	input := quotaTrained("solo")
	quotaPost(&input, 10, "solo", neon, 50)
	audit := analyzeQuota([]QuotaInput{input})[0]
	if audit.Status != "learning" || audit.UnknownX != nil || audit.ExplainedX != nil || audit.Members[0].EstimatedX != nil ||
		len(audit.Rates) != 1 || audit.Intervals[3].UnknownX != nil || audit.Intervals[3].Status != "learning" {
		test.Fatalf("borrowed a different model's rate: %+v", audit)
	}
	for _, capacity := range []float64{0, -1, math.Inf(1), math.NaN()} {
		input.CapacityX = capacity
		audit = analyzeQuota([]QuotaInput{input})[0]
		if audit.Status != "learning" || audit.CapacityX != nil || audit.ObservedX != nil || audit.UnknownX != nil || len(audit.Rates) != 0 {
			test.Fatalf("unknown capacity: %+v", audit)
		}
		raw, err := json.Marshal(audit)
		var fields map[string]json.RawMessage
		if err != nil || json.Unmarshal(raw, &fields) != nil {
			test.Fatalf("audit JSON: %s (%v)", raw, err)
		}
		for _, key := range []string{"capacityX", "observedX", "explainedX", "unknownX"} {
			if string(fields[key]) != "null" {
				test.Fatalf("unknown %s: %s", key, raw)
			}
		}
		for _, key := range []string{"rates", "signals", "intervals"} {
			if string(fields[key]) != "[]" {
				test.Fatalf("missing list %s: %s", key, raw)
			}
		}
	}
	if results := analyzeQuota(nil); len(results) != 0 {
		test.Fatalf("empty input: %v", results)
	}
}

func TestFamilyQuotaShuffledRepeatedSharedReadings(test *testing.T) {
	input := quotaTrained("first", "second")
	quotaPost(&input, 10, "first", carbon, 50)
	clean, _ := json.Marshal(analyzeQuota([]QuotaInput{input}))
	duplicate := input.Points[2]
	duplicate.At += quotaStep / 2
	duplicate.Window.Input += 5
	duplicate.Window.Models = []ModelAmount{{Model: carbon, Amount: Amount{Input: 105}}}
	duplicate.Window.Last = duplicate.At
	input.Points = append(input.Points, duplicate, input.Points[3])
	for _, foreign := range []string{"pool", "reset"} {
		point := input.Points[0]
		point.Window.Used = new(86.0)
		if foreign == "pool" {
			point.Window.Pool = "GPT"
		} else {
			point.Window.Reset -= weekMS
		}
		input.Points = append(input.Points, point)
	}
	slices.Reverse(input.Points)
	before, _ := json.Marshal(input)
	for range 4 {
		actual, err := json.Marshal(analyzeQuota([]QuotaInput{input}))
		after, _ := json.Marshal(input)
		if err != nil || string(clean) != string(actual) || string(before) != string(after) {
			test.Fatalf("history order, duplication or mutation: %s (%v)", actual, err)
		}
	}
}

func TestFamilyQuotaAfterReadAndDelayedAmounts(test *testing.T) {
	input := quotaTrained("solo")
	quotaPost(&input, 10, "solo", carbon, 50)
	quotaPost(&input, 10, "solo", carbon, 150)
	audit := analyzeQuota([]QuotaInput{input})[0]
	if audit.Status != "ok" || audit.Samples != 3 || len(audit.Signals) != 0 {
		test.Fatalf("catch-up attributed to member: %+v", audit)
	}
	quotaAssert(test, audit.UnknownX, 0)
	quotaAssert(test, audit.Intervals[3].ObservedX, 2)
	quotaAssert(test, audit.Intervals[3].ExplainedX, 2)
	quotaPost(&input, 10, "solo", carbon, 130)
	point := &input.Points[6]
	point.At += quotaStep / 3
	point.Window.Last = point.At
	point.Window.AtRead -= 30
	audit = analyzeQuota([]QuotaInput{input})[0]
	if audit.Status != "ok" || audit.Samples != 4 || len(audit.Signals) != 0 {
		test.Fatalf("used post-read charges: %+v", audit)
	}
	quotaAssert(test, audit.ObservedX, 6)
	quotaAssert(test, audit.ExplainedX, 6)
	quotaAssert(test, audit.Members[0].EstimatedX, 6.3)
	quotaAssert(test, audit.Intervals[4].USD, 100)
}

func TestFamilyQuotaOneSidedDelay(test *testing.T) {
	for _, officialFirst := range []bool{true, false} {
		input := quotaTrained("solo")
		if officialFirst {
			quotaPost(&input, 10, "solo", carbon, 0)
		} else {
			quotaPost(&input, 0, "solo", carbon, 100)
		}
		pending := analyzeQuota([]QuotaInput{input})[0]
		if pending.Status != "learning" || pending.UnknownX != nil || pending.Intervals[3].Status != "learning" || len(pending.Signals) > 0 {
			test.Fatalf("unsettled sample flagged before next report: %+v", pending)
		}
		if officialFirst {
			quotaPost(&input, 0, "solo", carbon, 100)
		} else {
			quotaPost(&input, 10, "solo", carbon, 0)
		}
		quotaPost(&input, 10, "solo", carbon, 100)
		settled := analyzeQuota([]QuotaInput{input})[0]
		if settled.Status != "ok" || len(settled.Signals) > 0 || len(settled.Rates) != 1 || settled.Rates[0].USDPerX != 100 {
			test.Fatalf("delayed sample broke calibration: %+v", settled)
		}
		quotaAssert(test, settled.UnknownX, 0)
	}
}

func TestFamilyQuotaEarlyOutlierAndDifferentTimes(test *testing.T) {
	input := quotaFixture("local")
	for _, usd := range []float64{100, 50, 100, 100, 50} {
		quotaPost(&input, 10, "local", carbon, usd)
	}
	peer := quotaTrained("private")
	peer.Group = "elsewhere"
	quotaPost(&peer, 10, "private", carbon, 50)
	for index := range peer.Points {
		peer.Points[index].At += 40 * quotaStep
		peer.Points[index].Window.Read += 40 * quotaStep
	}
	peer.Members[0].At += 40 * quotaStep
	audit := analyzeQuota([]QuotaInput{input, peer})[0]
	if !slices.Equal(audit.Rates, []QuotaRate{{carbon, 100, 3}}) || quotaHas(audit, "policy") || quotaHas(audit, "member") || !quotaHas(audit, "gap") {
		test.Fatalf("baseline or time isolation: %+v", audit)
	}
	quotaAssert(test, audit.UnknownX, 1)
}

func TestFamilyQuotaAsynchronousReports(test *testing.T) {
	input := quotaTrained("active", "idle")
	quotaPost(&input, 10, "active", carbon, 50)
	for index := range input.Points {
		point := &input.Points[index]
		if point.Name == "idle" {
			point.At += quotaStep / 5
			point.Window.Read = point.At
		}
	}
	audit := analyzeQuota([]QuotaInput{input})[0]
	if audit.Status != "review" || audit.Samples != 3 || len(audit.Intervals) != 4 {
		test.Fatalf("asynchronous snapshots do not align: %+v", audit)
	}
	quotaAssert(test, audit.Intervals[3].UnknownX, .5)
	input.Points = input.Points[:len(input.Points)-3]
	audit = analyzeQuota([]QuotaInput{input})[0]
	if audit.Status == "review" || audit.UnknownX != nil {
		test.Fatalf("extrapolated beyond member coverage: %+v", audit)
	}
}

func TestFamilyQuotaMultiModelDoesNotTrain(test *testing.T) {
	input := quotaFixture("solo")
	for range 4 {
		quotaPost(&input, 10, "solo", carbon, 50)
		member := &input.Members[0]
		member.Output += 25
		member.addModel(neon, Amount{Output: 25})
		window := &input.Points[len(input.Points)-1].Window
		window.Amount, window.AtRead = member.Amount, member.USD()
		window.Models = slices.Clone(member.Models)
	}
	audit := analyzeQuota([]QuotaInput{input})[0]
	if audit.Status != "learning" || len(audit.Rates) > 0 || audit.Samples != 0 || audit.UnknownX != nil {
		test.Fatalf("trained from mixed models: %+v", audit)
	}
}

func TestFamilyQuotaBoundedIntervals(test *testing.T) {
	input := quotaFixture("solo")
	for index := range 500 {
		usd := .12345
		if index == 11 {
			usd /= 2
		}
		quotaPost(&input, .012345, "solo", carbon, usd)
	}
	audit := analyzeQuota([]QuotaInput{input})[0]
	if audit.Status != "review" || audit.Samples != 499 || len(audit.Intervals) > 64 ||
		audit.Intervals[0].Status != "review" || audit.Intervals[len(audit.Intervals)-1].End != quotaStart+500*quotaStep {
		test.Fatalf("history truncated before analysis: status=%s samples=%d intervals=%d", audit.Status, audit.Samples, len(audit.Intervals))
	}
	quotaAssert(test, audit.UnknownX, .00061725)
}
