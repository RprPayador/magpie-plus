package family

import (
	"bytes"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPartialCoverageIsolatesStaleAndWaitingMembers(t *testing.T) {
	t.Run("stale member isolated while active members calibrate", func(t *testing.T) {
		input := quotaTrained("alice", "bob")
		quotaPost(&input, 10, "bob", carbon, 100)
		// Add a third member who is stale (offline).
		input.Members = append(input.Members, Member{
			Name:     "charlie@example.invalid",
			Alias:    "Charlie",
			At:       quotaStart,
			Coverage: "stale",
			Reasons:  []string{"stale"},
		})
		audit := analyzeQuota([]QuotaInput{input})[0]
		if audit.Status != "partial" {
			t.Fatalf("expected status=partial, got %q (%+v)", audit.Status, audit)
		}
		if len(audit.Rates) != 1 || audit.Rates[0].Model != carbon || math.Abs(audit.Rates[0].USDPerX-100) > 1e-7 {
			t.Fatalf("expected calibrated rate for active members, got %+v", audit.Rates)
		}
		if len(audit.Intervals) != 4 {
			t.Fatalf("expected 4 intervals for active members, got %d (%+v)", len(audit.Intervals), audit.Intervals)
		}
		if audit.Members[0].EstimatedX == nil || audit.Members[1].EstimatedX == nil {
			t.Fatalf("expected active members EstimatedX populated: %+v", audit.Members)
		}
		if audit.Members[2].EstimatedX != nil {
			t.Fatalf("expected excluded stale member EstimatedX=nil, got %v", *audit.Members[2].EstimatedX)
		}
		var covDetail string
		for _, sig := range audit.Signals {
			if sig.Kind == "coverage" {
				covDetail = sig.Detail
			}
		}
		if !strings.Contains(covDetail, "Charlie") || !strings.Contains(covDetail, "离线") {
			t.Fatalf("expected coverage signal mentioning stale member Charlie, got %q (signals=%+v)", covDetail, audit.Signals)
		}
		if strings.Contains(covDetail, "example.invalid") {
			t.Fatalf("coverage signal leaked raw email: %q", covDetail)
		}
	})

	t.Run("waiting member At==0 isolated and single residual does not false-positive", func(t *testing.T) {
		input := quotaTrained("alice", "bob")
		// Single unexplained positive residual (observed=1x, explained=0.5x) while waiting member is excluded.
		quotaPost(&input, 10, "bob", carbon, 50)
		input.Members = append(input.Members, Member{
			Name:  "newbie@example.invalid",
			Alias: "Newbie",
			At:    0,
		})
		audit := analyzeQuota([]QuotaInput{input})[0]
		if audit.Status != "partial" {
			t.Fatalf("single positive residual under partial coverage must stay partial (not review), got %q (%+v)", audit.Status, audit)
		}
		if len(audit.Rates) != 1 || len(audit.Intervals) != 4 {
			t.Fatalf("expected rates & intervals populated, got rates=%+v intervals=%+v", audit.Rates, audit.Intervals)
		}
		if audit.Intervals[3].Status != "partial" {
			t.Fatalf("expected single residual interval status=partial, got %+v", audit.Intervals[3])
		}
		if quotaHas(audit, "member") || quotaHas(audit, "gap") {
			t.Fatalf("single residual under partial coverage must not emit member/gap accusation: %+v", audit.Signals)
		}
	})

	t.Run("repeated solo-member deviation under partial coverage still escalates to review", func(t *testing.T) {
		input := quotaTrained("alice", "bob")
		quotaPost(&input, 10, "bob", carbon, 50)
		quotaPost(&input, 10, "bob", carbon, 50)
		input.Members = append(input.Members, Member{
			Name:     "offline",
			At:       quotaStart,
			Coverage: "stale",
		})
		audit := analyzeQuota([]QuotaInput{input})[0]
		if audit.Status != "review" {
			t.Fatalf("repeated solo-member deviation should escalate to review, got %q (%+v)", audit.Status, audit)
		}
		if !quotaHas(audit, "member") {
			t.Fatalf("expected member signal for repeated solo deviation with control, got %+v", audit.Signals)
		}
	})

	t.Run("leak_risk cross-confirms single residual under partial coverage", func(t *testing.T) {
		input := quotaTrained("alice", "bob")
		quotaPost(&input, 10, "bob", carbon, 50)
		input.Members = append(input.Members, Member{Name: "newbie", At: 0})
		input.reserve = reserveEstimate{
			leakSuspect: true,
			leakDetail:  "检测到未上报额度消耗",
		}
		audit := analyzeQuota([]QuotaInput{input})[0]
		if audit.Status != "review" {
			t.Fatalf("leak_risk cross-confirmed residual should escalate to review, got %q (%+v)", audit.Status, audit)
		}
		if !quotaHas(audit, "leak_risk") {
			t.Fatalf("expected leak_risk signal, got %+v", audit.Signals)
		}
		if audit.Intervals[3].Status != "review" {
			t.Fatalf("expected cross-confirmed interval status=review, got %+v", audit.Intervals[3])
		}
	})

	t.Run("unpriced retained overlap member isolated without paralyzing active members", func(t *testing.T) {
		input := quotaTrained("alice", "bob")
		input.Members = append(input.Members, Member{
			Name:     "unpriced-user",
			At:       quotaStart + 3*quotaStep,
			Coverage: "partial",
			Reasons:  []string{"unpriced"},
			Amount:   Amount{Input: 10, Unpriced: 5, Incomplete: true},
		})
		audit := analyzeQuota([]QuotaInput{input})[0]
		if audit.Status != "partial" || len(audit.Rates) != 1 || len(audit.Intervals) != 3 {
			t.Fatalf("unpriced member should be isolated, got %+v", audit)
		}
	})

	t.Run("quotaInput isolates stale and At==0 members end-to-end", func(t *testing.T) {
		dir := t.TempDir()
		srv := &Server{dir: dir}
		reset := quotaStart + weekMS
		for i := range 4 {
			at := quotaStart + int64(i)*quotaStep
			usd := float64(i * 100)
			w := Window{
				Pool:   "Gemini",
				Codes:  []string{"0123456789abcdef"},
				Read:   at,
				Reset:  reset,
				Used:   new(float64(i * 10)),
				Last:   at,
				AtRead: usd,
				Amount: Amount{Input: usd},
			}
			if usd > 0 {
				w.addModel(carbon, Amount{Input: usd})
			}
			if err := srv.recordQuota("g1", "alice", sample{At: at, Window: w}); err != nil {
				t.Fatal(err)
			}
		}
		lastAt := quotaStart + 3*quotaStep
		aliceAmt := Amount{Input: 300}
		aliceAmt.addModel(carbon, Amount{Input: 300})
		pool := &Pool{
			Name:  "Gemini",
			Start: quotaStart,
			Reset: reset,
			Read:  lastAt,
			Used:  new(30.0),
			Members: []Member{
				{Name: "alice", At: lastAt, Codes: []string{"0123456789abcdef"}, Coverage: "complete", Amount: aliceAmt},
				{Name: "stale-bob", At: quotaStart, Codes: []string{"1111111111111111"}, Coverage: "stale", Reasons: []string{"stale"}},
				{Name: "waiting-eve", At: 0, Coverage: "waiting", Reasons: []string{"waiting"}},
			},
		}
		qIn := srv.quotaInput("g1", pool, 10, 300)
		if qIn.Limited {
			t.Fatalf("quotaInput must not set Limited=true when active member alice is alignable: %+v", qIn)
		}
		if qIn.Excluded["stale-bob"] != "stale" || qIn.Excluded["waiting-eve"] != "waiting" {
			t.Fatalf("expected stale-bob and waiting-eve in Excluded, got %+v", qIn.Excluded)
		}
		audit := analyzeQuota([]QuotaInput{qIn})[0]
		if audit.Status != "partial" || len(audit.Rates) != 1 || len(audit.Intervals) != 3 {
			t.Fatalf("expected partial audit with rates & intervals, got %+v", audit)
		}
	})
}

func TestMultiDeviceCodesAlternatingPreservesHistoryAndAudit(t *testing.T) {
	dir := t.TempDir()
	srv := &Server{dir: dir}
	reset := quotaStart + weekMS
	codesA := []string{"0123456789abcdef"}
	codesB := []string{"fedcba9876543210"}

	for i := range 5 {
		at := quotaStart + int64(i)*quotaStep
		usd := float64(i * 100)
		codes := codesA
		if i%2 == 1 {
			codes = codesB
		}
		w := Window{
			Pool:   "Gemini",
			Codes:  codes,
			Read:   at,
			Reset:  reset,
			Used:   new(float64(i * 10)),
			Last:   at,
			AtRead: usd,
			Amount: Amount{Input: usd},
		}
		if usd > 0 {
			w.addModel(carbon, Amount{Input: usd})
		}
		if err := srv.recordQuota("home", "multi@example.invalid", sample{At: at, Window: w}); err != nil {
			t.Fatalf("recordQuota step %d: %v", i, err)
		}
	}

	raw, err := os.ReadFile(srv.quotaPath("home", "multi@example.invalid", "Gemini"))
	if err != nil {
		t.Fatal(err)
	}
	if lines := bytes.Count(raw, []byte{'\n'}); lines != 5 {
		t.Fatalf("expected 5 preserved history lines across alternating Codes, got %d:\n%s", lines, raw)
	}

	lastAt := quotaStart + 4*quotaStep
	amt := Amount{Input: 400}
	amt.addModel(carbon, Amount{Input: 400})
	pool := &Pool{
		Name:  "Gemini",
		Start: quotaStart,
		Reset: reset,
		Read:  lastAt,
		Used:  new(40.0),
		Members: []Member{{
			Name:     "multi@example.invalid",
			At:       lastAt,
			Codes:    codesB, // deliberately differs from codesA on even history entries
			Coverage: "complete",
			Amount:   amt,
		}},
	}
	qIn := srv.quotaInput("home", pool, 10, 300)
	if qIn.Limited {
		t.Fatalf("quotaInput must not set Limited=true when history entries have different Codes: %+v", qIn)
	}
	if len(qIn.Points) != 5 {
		t.Fatalf("expected all 5 points loaded, got %d", len(qIn.Points))
	}
	audit := analyzeQuota([]QuotaInput{qIn})[0]
	if audit.Status != "ok" || len(audit.Rates) != 1 || len(audit.Intervals) != 4 {
		t.Fatalf("expected clean ok audit across multi-device Codes, got %+v", audit)
	}

	// Verify a different Reset still rotates history.
	nextReset := reset + weekMS
	nextAt := reset + quotaStep
	if err := srv.recordQuota("home", "multi@example.invalid", sample{
		At: nextAt,
		Window: Window{
			Pool:  "Gemini",
			Codes: codesA,
			Read:  nextAt,
			Reset: nextReset,
			Used:  new(1.0),
		},
	}); err != nil {
		t.Fatal(err)
	}
	rawAfterReset, err := os.ReadFile(srv.quotaPath("home", "multi@example.invalid", "Gemini"))
	if err != nil {
		t.Fatal(err)
	}
	if lines := bytes.Count(rawAfterReset, []byte{'\n'}); lines != 1 {
		t.Fatalf("expected history rotation on Reset change (1 line), got %d", lines)
	}
}

func TestPrejoinCheckAOwnerExemptionAndQuotaLagProtection(t *testing.T) {
	cycleStart := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC).UnixMilli()
	cycleReset := cycleStart + weekMS
	poolRead := cycleStart + 24*int64(time.Hour/time.Millisecond)
	poolUsed := 10.0
	baselineEst := 2000.0 // 10% => $200, 1.15 * 10% => 11.5% => $230

	t.Run("owner high spend exceeding 1.15*poolUsed is exempted in Check A and poolHasPrejoinSuspect", func(t *testing.T) {
		owner := Member{
			Name:   "owner@example.invalid",
			Alias:  "Owner",
			At:     poolRead,
			AtRead: 350, // 17.5% > 11.5%
			Amount: Amount{Input: 350},
		}
		suspects := detectPrejoinPollution(
			[]Member{owner},
			cycleStart, cycleReset, poolRead,
			&poolUsed, false,
			350, baselineEst, nil, nil, "owner@example.invalid",
		)
		if len(suspects) != 0 {
			t.Fatalf("owner must be exempted from Check A, got suspects: %+v", suspects)
		}
		pool := &Pool{
			Start:      cycleStart,
			Reset:      cycleReset,
			Read:       poolRead,
			Used:       &poolUsed,
			Members:    []Member{owner},
			Total:      Amount{Input: 350},
			ownerEmail: "owner@example.invalid",
		}
		if poolHasPrejoinSuspect(pool, baselineEst, "") {
			t.Fatal("poolHasPrejoinSuspect fallback must exempt pool.ownerEmail")
		}
		if poolHasPrejoinSuspect(pool, baselineEst, "owner@example.invalid") {
			t.Fatal("poolHasPrejoinSuspect must exempt explicit ownerEmail")
		}
	})

	t.Run("normal member with lagged quota uses m.AtRead and does not false-positive", func(t *testing.T) {
		member := Member{
			Name:   "bob@example.invalid",
			Alias:  "Bob",
			At:     poolRead + 20*int64(time.Minute/time.Millisecond),
			AtRead: 180,                // 9% <= 11.5%
			Amount: Amount{Input: 320}, // 16% > 11.5% (recent spend not yet reflected in official quota)
		}
		suspects := detectPrejoinPollution(
			[]Member{member},
			cycleStart, cycleReset, poolRead,
			&poolUsed, true,
			320, baselineEst, nil, nil, "owner@example.invalid",
		)
		if len(suspects) != 0 {
			t.Fatalf("lagged member with aligned AtRead=180 must not trigger Check A, got %+v", suspects)
		}
	})

	t.Run("lagged member without aligned AtRead skips Check A but still triggers Check B for real pre-join buckets", func(t *testing.T) {
		joinAt := cycleStart + 12*int64(time.Hour/time.Millisecond)
		cleanLagged := Member{
			Name:   "carol@example.invalid",
			Alias:  "Carol",
			At:     poolRead + 10*int64(time.Minute/time.Millisecond),
			AtRead: 0, // no aligned AtRead
			Amount: Amount{Input: 320},
		}
		if suspects := detectPrejoinPollution(
			[]Member{cleanLagged},
			cycleStart, cycleReset, poolRead,
			&poolUsed, true,
			320, baselineEst, nil, nil, "owner@example.invalid",
		); len(suspects) != 0 {
			t.Fatalf("lagged member without AtRead should skip Check A, got %+v", suspects)
		}

		pollutedLagged := cleanLagged
		pollutedLagged.buckets = []UsageBucket{
			{At: (cycleStart + int64(time.Hour/time.Millisecond)) / 1000, Input: 250},
			{At: (joinAt + int64(time.Hour/time.Millisecond)) / 1000, Input: 70},
		}
		suspects := detectPrejoinPollution(
			[]Member{pollutedLagged},
			cycleStart, cycleReset, poolRead,
			&poolUsed, true,
			320, baselineEst, nil, map[string]int64{"carol@example.invalid": joinAt}, "owner@example.invalid",
		)
		if len(suspects) != 1 || !strings.Contains(suspects[0].Detail, "入组前历史分桶") {
			t.Fatalf("Check B must still catch real pre-join pollution when Check A is skipped, got %+v", suspects)
		}
	})

	t.Run("real pre-join pollution where AtRead itself exceeds 1.15*poolUsed is still detected", func(t *testing.T) {
		polluted := Member{
			Name:   "dave@example.invalid",
			Alias:  "Dave",
			At:     poolRead,
			AtRead: 350, // 17.5% > 11.5%
			Amount: Amount{Input: 350},
		}
		suspects := detectPrejoinPollution(
			[]Member{polluted},
			cycleStart, cycleReset, poolRead,
			&poolUsed, false,
			350, baselineEst, nil, nil, "owner@example.invalid",
		)
		if len(suspects) != 1 || !strings.Contains(suspects[0].Detail, "已超过全组官方已用") {
			t.Fatalf("expected real pre-join pollution to trigger Check A, got %+v", suspects)
		}
	})
}

func TestUnifiedFRestBaselineArbitration(t *testing.T) {
	cycleStart := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC).UnixMilli()
	cycleReset := cycleStart + weekMS
	usedNow := 20.0
	atRead := 410.0 // clean current estimate = $2,050

	// Raw observations depressed by active reservations (~$1,200 median).
	depressedObs := []QuotaObservation{
		{At: cycleStart + 1*int64(time.Hour/time.Millisecond), Used: 5, USD: new(60.0)},   // $1,200
		{At: cycleStart + 2*int64(time.Hour/time.Millisecond), Used: 8, USD: new(96.0)},   // $1,200
		{At: cycleStart + 3*int64(time.Hour/time.Millisecond), Used: 10, USD: new(120.0)}, // $1,200
		{At: cycleStart + 4*int64(time.Hour/time.Millisecond), Used: 12, USD: new(144.0)}, // $1,200
	}
	resMeta := reserveEstimate{
		fRest:     2100.0,
		restCount: 2,
	}
	members := []Member{
		{Name: "owner@example.invalid", At: cycleStart + 5*int64(time.Hour/time.Millisecond), AtRead: 410, Coverage: "complete", Amount: Amount{Input: 410}},
	}

	pool := &Pool{
		Name:         "Gemini",
		Start:        cycleStart,
		Reset:        cycleReset,
		Read:         cycleStart + 5*int64(time.Hour/time.Millisecond),
		Used:         &usedNow,
		AtRead:       atRead,
		Coverage:     "complete",
		Members:      members,
		Total:        Amount{Input: 410},
		Observations: depressedObs,
		reserve:      resMeta,
		ownerEmail:   "owner@example.invalid",
	}

	// 1. Metrics layer: resolvePoolEstimateLocal
	metricsRes := (*Server)(nil).resolvePoolEstimateLocal("g1", pool)
	if math.Abs(metricsRes.Value-2050.0) > 1e-6 {
		t.Fatalf("expected metrics estimate=$2050, got %.2f", metricsRes.Value)
	}
	if metricsRes.Bias == EstimateBiasHigh || metricsRes.Bias == EstimateBiasLow {
		t.Fatalf("expected normal/non-anomalous metrics bias under fRest=$2100, got bias=%q note=%q", metricsRes.Bias, metricsRes.Note)
	}

	// 2. Audit layer: applyStructuredAnomalies
	qIn := QuotaInput{
		Group:        "g1",
		Pool:         "Gemini",
		Start:        cycleStart,
		Reset:        cycleReset,
		Read:         pool.Read,
		Used:         &usedNow,
		AtRead:       atRead,
		Estimate:     metricsRes.Value,
		Total:        pool.Total,
		Owner:        "owner@example.invalid",
		Members:      members,
		Observations: depressedObs,
		reserve:      resMeta,
	}
	auditBaseline, _, _, _ := resolveAuditBaselineAndEstimate(qIn)
	metricsBaseline, _ := resolveSteadyBaselineEstimate(
		pool.Observations, pool.History, pool.Members, nil,
		pool.Start, pool.Reset, pool.Used, nil, pool.ownerEmail, resMeta, usedNow,
	)
	if auditBaseline != 2100.0 || metricsBaseline != 2100.0 {
		t.Fatalf("expected unified fRest baseline=$2100 in both layers, got audit=%.2f metrics=%.2f", auditBaseline, metricsBaseline)
	}

	audit := &QuotaAudit{Status: "ok", Signals: []QuotaSignal{}}
	audit.applyStructuredAnomalies(qIn)
	if slices.ContainsFunc(audit.Signals, func(s QuotaSignal) bool { return s.Kind == "estimate_anomaly" }) {
		t.Fatalf("audit must NOT false-positive estimate_anomaly when fRest=$2100 matches currentEst=$2050: %+v", audit.Signals)
	}
	if audit.Status != "ok" {
		t.Fatalf("expected audit.Status=ok, got %q (%+v)", audit.Status, audit)
	}

	// 3. Same-cycle early reset cold start (< earlyResetAnchorCleanUsedPct) overrides fRest with earlyBaseline in both layers.
	earlyHist := []Closed{{Reason: earlyResetReason, Reset: cycleReset, End: cycleStart - 1000, Estimate: 2400.0}}
	coldUsed := 0.5
	coldMetricsBase, _ := resolveSteadyBaselineEstimate(
		depressedObs, earlyHist, members, nil,
		cycleStart, cycleReset, &coldUsed, nil, "owner@example.invalid", resMeta, coldUsed,
	)
	qInCold := qIn
	qInCold.History = earlyHist
	qInCold.Used = &coldUsed
	coldAuditBase, _, _, _ := resolveAuditBaselineAndEstimate(qInCold)
	if coldMetricsBase != 2400.0 || coldAuditBase != 2400.0 {
		t.Fatalf("expected earlyBaseline=$2400 during cold start in both layers, got metrics=%.2f audit=%.2f", coldMetricsBase, coldAuditBase)
	}
}
