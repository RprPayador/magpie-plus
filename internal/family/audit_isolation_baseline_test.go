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

func TestPrejoinCheckCReadTimingAndQuotaLagProtection(t *testing.T) {
	cycleStart := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC).UnixMilli()
	cycleReset := cycleStart + weekMS
	joinAt := cycleStart + 24*int64(time.Hour/time.Millisecond)
	poolUsed := 20.0
	baselineEst := 2000.0 // 20% => $400, Check A threshold 1.15 * 20% => 23% ($460)
	obsBeforeJoin := []QuotaObservation{
		{At: joinAt - int64(time.Hour/time.Millisecond), Used: 20.0, USD: new(100.0)},
	}
	memberJoinAt := map[string]int64{"newcomer@example.invalid": joinAt}

	t.Run("poolRead <= joinAt does not false-positive when mid-cycle joiner spends heavily before official refresh", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			poolRead int64
		}{
			{name: "before_join", poolRead: joinAt - 15*int64(time.Minute/time.Millisecond)},
			{name: "equal_join", poolRead: joinAt},
			{name: "zero_read", poolRead: 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				member := Member{
					Name:   "newcomer@example.invalid",
					Alias:  "Newcomer",
					At:     joinAt + 10*int64(time.Minute/time.Millisecond),
					AtRead: 120, // even if non-zero, poolRead <= joinAt must gate Check C
					Amount: Amount{Input: 120},
				}
				owner := Member{
					Name:   "owner@example.invalid",
					Alias:  "Owner",
					At:     joinAt,
					AtRead: 100,
					Amount: Amount{Input: 100},
				}
				suspects := detectPrejoinPollution(
					[]Member{owner, member},
					cycleStart, cycleReset, tc.poolRead,
					&poolUsed, false,
					220, baselineEst, obsBeforeJoin, memberJoinAt, "owner@example.invalid",
				)
				if len(suspects) != 0 {
					t.Fatalf("poolRead=%d <= joinAt=%d must not trigger Check C, got %+v", tc.poolRead, joinAt, suspects)
				}
				pool := &Pool{
					Name:         "Gemini",
					Start:        cycleStart,
					Reset:        cycleReset,
					Read:         tc.poolRead,
					Used:         &poolUsed,
					Members:      []Member{owner, member},
					Total:        Amount{Input: 220},
					Observations: obsBeforeJoin,
					memberJoinAt: memberJoinAt,
					ownerEmail:   "owner@example.invalid",
				}
				if poolHasPrejoinSuspect(pool, baselineEst, "") {
					t.Fatalf("poolHasPrejoinSuspect must return false when poolRead=%d <= joinAt=%d", tc.poolRead, joinAt)
				}
			})
		}
	})

	t.Run("poolRead > joinAt with quota lag or newer member upload does not false-positive when AtRead is 0 or below threshold", func(t *testing.T) {
		poolRead := joinAt + 30*int64(time.Minute/time.Millisecond)
		owner := Member{
			Name:   "owner@example.invalid",
			Alias:  "Owner",
			At:     poolRead,
			AtRead: 100,
			Amount: Amount{Input: 100},
		}
		for _, tc := range []struct {
			name             string
			quotaBehindUsage bool
			memberAt         int64
			atRead           float64
		}{
			{
				name:             "quota_behind_zero_at_read",
				quotaBehindUsage: true,
				memberAt:         poolRead + 10*int64(time.Minute/time.Millisecond),
				atRead:           0,
			},
			{
				name:             "member_newer_than_read_zero_at_read",
				quotaBehindUsage: false,
				memberAt:         poolRead + 10*int64(time.Minute/time.Millisecond),
				atRead:           0,
			},
			{
				name:             "quota_behind_at_read_below_30_usd",
				quotaBehindUsage: true,
				memberAt:         poolRead + 10*int64(time.Minute/time.Millisecond),
				atRead:           25, // <= $30 Check C floor
			},
			{
				name:             "quota_behind_at_read_below_30pct_pool_share",
				quotaBehindUsage: true,
				memberAt:         poolRead + 10*int64(time.Minute/time.Millisecond),
				atRead:           50, // 50 / 300 = 16.7% <= 30%
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				member := Member{
					Name:   "newcomer@example.invalid",
					Alias:  "Newcomer",
					At:     tc.memberAt,
					AtRead: tc.atRead,
					Amount: Amount{Input: 200}, // unaligned $200 > $30 and 66.7% > 30%
				}
				suspects := detectPrejoinPollution(
					[]Member{owner, member},
					cycleStart, cycleReset, poolRead,
					&poolUsed, tc.quotaBehindUsage,
					300, baselineEst, obsBeforeJoin, memberJoinAt, "owner@example.invalid",
				)
				if len(suspects) != 0 {
					t.Fatalf("%s must not trigger Check C under lag alignment, got %+v", tc.name, suspects)
				}
			})
		}
	})

	t.Run("poolRead > joinAt with high aligned AtRead still triggers Check C even under quota lag", func(t *testing.T) {
		poolRead := joinAt + 30*int64(time.Minute/time.Millisecond)
		owner := Member{
			Name:   "owner@example.invalid",
			Alias:  "Owner",
			At:     poolRead,
			AtRead: 100,
			Amount: Amount{Input: 100},
		}
		polluted := Member{
			Name:   "newcomer@example.invalid",
			Alias:  "Newcomer",
			At:     poolRead + 15*int64(time.Minute/time.Millisecond),
			AtRead: 150, // 150 / 300 = 50% > 30%, impliedDelta = 7.5% > 3*0.5%, Check A = 7.5% <= 23%
			Amount: Amount{Input: 200},
		}
		suspects := detectPrejoinPollution(
			[]Member{owner, polluted},
			cycleStart, cycleReset, poolRead,
			&poolUsed, true,
			300, baselineEst, obsBeforeJoin, memberJoinAt, "owner@example.invalid",
		)
		if len(suspects) != 1 || !strings.Contains(suspects[0].Detail, "占全组金额 50% 但入组后官方已用仅增 0.0%（折算需 7.5%）") {
			t.Fatalf("expected Check C to fire using aligned AtRead=150 (50%%, 7.5%%), got %+v", suspects)
		}
	})

	t.Run("poolRead <= joinAt with pre-join historical buckets still triggers Check B", func(t *testing.T) {
		poolRead := joinAt - 10*int64(time.Minute/time.Millisecond)
		polluted := Member{
			Name:   "newcomer@example.invalid",
			Alias:  "Newcomer",
			At:     joinAt + 10*int64(time.Minute/time.Millisecond),
			AtRead: 0,
			Amount: Amount{Input: 200},
			buckets: []UsageBucket{
				{At: (cycleStart + 2*int64(time.Hour/time.Millisecond)) / 1000, Input: 160},
				{At: (joinAt + 5*int64(time.Minute/time.Millisecond)) / 1000, Input: 40},
			},
		}
		owner := Member{
			Name:   "owner@example.invalid",
			Alias:  "Owner",
			At:     poolRead,
			AtRead: 100,
			Amount: Amount{Input: 100},
		}
		suspects := detectPrejoinPollution(
			[]Member{owner, polluted},
			cycleStart, cycleReset, poolRead,
			&poolUsed, true,
			300, baselineEst, obsBeforeJoin, memberJoinAt, "owner@example.invalid",
		)
		if len(suspects) != 1 || !strings.Contains(suspects[0].Detail, "入组前历史分桶") || strings.Contains(suspects[0].Detail, "入组后官方已用仅增") {
			t.Fatalf("expected Check B (and not Check C) when poolRead <= joinAt with pre-join buckets, got %+v", suspects)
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

func TestMemberJoinAtPropagationAlignsBaselineAndPrejoinFallback(t *testing.T) {
	cycleStart := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC).UnixMilli()
	cycleReset := cycleStart + weekMS
	joinAt := cycleStart + 24*int64(time.Hour/time.Millisecond)
	poolRead := joinAt + 2*int64(time.Hour/time.Millisecond)

	t.Run("metrics and audit baselines align without fRest when high-spend late joiner exists", func(t *testing.T) {
		usedNow := 20.0
		// 4 valid early observations (~$2,000) before the high-spend late joiner joined,
		// plus 3 polluted post-join observations (~$4,000).
		// Without memberJoinAt, late joiner ($1,800) raises maxNonLateMemberUSD to $1,800
		// (threshold $270), wrongly dropping all 4 early observations and shifting baseline to $4,000.
		obs := []QuotaObservation{
			{At: cycleStart + 4*int64(time.Hour/time.Millisecond), Used: 10.0, USD: new(200.0)},  // $2,000
			{At: cycleStart + 8*int64(time.Hour/time.Millisecond), Used: 11.0, USD: new(220.0)},  // $2,000
			{At: cycleStart + 12*int64(time.Hour/time.Millisecond), Used: 12.0, USD: new(240.0)}, // $2,000
			{At: cycleStart + 16*int64(time.Hour/time.Millisecond), Used: 13.0, USD: new(260.0)}, // $2,000
			{At: joinAt + 30*int64(time.Minute/time.Millisecond), Used: 18.0, USD: new(720.0)},   // $4,000
			{At: joinAt + 60*int64(time.Minute/time.Millisecond), Used: 19.0, USD: new(760.0)},   // $4,000
			{At: joinAt + 90*int64(time.Minute/time.Millisecond), Used: 20.0, USD: new(800.0)},   // $4,000
		}
		members := []Member{
			{Name: "owner@example.invalid", Alias: "Owner", At: poolRead, AtRead: 150, Coverage: "complete", Amount: Amount{Input: 150}},
			{Name: "late@example.invalid", Alias: "Late", At: poolRead, AtRead: 610, Coverage: "complete", Amount: Amount{Input: 1800}},
		}
		memberJoinAt := map[string]int64{
			"late@example.invalid": joinAt,
		}
		// AtRead=760 at 20% => currentEst=$3,800 (+90% vs $2,000 baseline, but only -5% vs buggy $4,000 baseline).
		pool := &Pool{
			Name:         "Gemini",
			Start:        cycleStart,
			Reset:        cycleReset,
			Read:         poolRead,
			Used:         &usedNow,
			AtRead:       760,
			Coverage:     "complete",
			Members:      members,
			Total:        Amount{Input: 1950},
			Observations: obs,
			memberJoinAt: memberJoinAt,
			ownerEmail:   "owner@example.invalid",
		}

		helperBaseline, helperCount := poolCycleBaselineEstimate(pool)
		if helperBaseline != 2000.0 || helperCount != 7 {
			t.Fatalf("poolCycleBaselineEstimate got baseline=%.2f count=%d, want 2000.00 count=7", helperBaseline, helperCount)
		}

		metricsRes := (*Server)(nil).resolvePoolEstimateLocal("g1", pool)
		if math.Abs(metricsRes.Value-3800.0) > 1e-6 {
			t.Fatalf("expected metrics estimate=$3800, got %.2f", metricsRes.Value)
		}
		if metricsRes.Bias != EstimateBiasHigh {
			t.Fatalf("expected metrics Bias=%q under $2000 baseline, got %q (note=%q)", EstimateBiasHigh, metricsRes.Bias, metricsRes.Note)
		}

		qIn := QuotaInput{
			Group:        "g1",
			Pool:         "Gemini",
			Start:        cycleStart,
			Reset:        cycleReset,
			Read:         poolRead,
			Used:         &usedNow,
			AtRead:       760,
			Estimate:     metricsRes.Value,
			Total:        pool.Total,
			Owner:        "owner@example.invalid",
			MemberJoinAt: memberJoinAt,
			Members:      members,
			Observations: obs,
		}
		auditBaseline, _, _, _ := resolveAuditBaselineAndEstimate(qIn)
		if auditBaseline != helperBaseline {
			t.Fatalf("audit baseline=%.2f diverged from poolCycleBaselineEstimate=%.2f", auditBaseline, helperBaseline)
		}
		audit := &QuotaAudit{Status: "ok", Signals: []QuotaSignal{}}
		audit.applyStructuredAnomalies(qIn)
		if !slices.ContainsFunc(audit.Signals, func(s QuotaSignal) bool { return s.Kind == "estimate_anomaly" }) {
			t.Fatalf("expected audit estimate_anomaly signal matching metrics EstimateBiasHigh, got %+v", audit.Signals)
		}
	})

	t.Run("poolHasPrejoinSuspect triggers Check B when pool.Audit is nil", func(t *testing.T) {
		usedNow := 20.0
		baselineEst := 2000.0
		lateMember := Member{
			Name:     "checkb@example.invalid",
			Alias:    "CheckB",
			At:       poolRead + 10*int64(time.Minute/time.Millisecond),
			AtRead:   0, // QuotaBehindUsage=true + AtRead=0 skips Check A
			Coverage: "complete",
			Amount:   Amount{Input: 300},
			buckets: []UsageBucket{
				{At: (cycleStart + 2*int64(time.Hour/time.Millisecond)) / 1000, Input: 240},
				{At: (joinAt + int64(time.Hour/time.Millisecond)) / 1000, Input: 60},
			},
		}
		pool := &Pool{
			Name:             "Gemini",
			Start:            cycleStart,
			Reset:            cycleReset,
			Read:             poolRead,
			Used:             &usedNow,
			QuotaBehindUsage: true,
			Members:          []Member{lateMember},
			Total:            Amount{Input: 300},
			memberJoinAt:     map[string]int64{"checkb@example.invalid": joinAt},
			ownerEmail:       "owner@example.invalid",
		}
		if !poolHasPrejoinSuspect(pool, baselineEst, "") {
			t.Fatal("expected poolHasPrejoinSuspect to detect Check B via pool.memberJoinAt when pool.Audit is nil")
		}

		// Owner exemption still applies even with identical buckets and joinAt.
		ownerPool := *pool
		ownerPool.ownerEmail = "checkb@example.invalid"
		if poolHasPrejoinSuspect(&ownerPool, baselineEst, "") {
			t.Fatal("expected poolHasPrejoinSuspect to exempt pool.ownerEmail on Check B")
		}

		// Nil memberJoinAt degrades safely without panic.
		nilPool := *pool
		nilPool.memberJoinAt = nil
		if poolHasPrejoinSuspect(&nilPool, baselineEst, "") {
			t.Fatal("expected Check B not to fire when pool.memberJoinAt is nil")
		}
	})

	t.Run("poolHasPrejoinSuspect triggers Check C when pool.Audit is nil", func(t *testing.T) {
		usedNow := 20.0
		baselineEst := 2000.0
		lateMember := Member{
			Name:     "checkc@example.invalid",
			Alias:    "CheckC",
			At:       poolRead,
			AtRead:   200, // aligned at poolRead > joinAt; 200/2000 = 10% <= 23% skips Check A; no buckets skips Check B
			Coverage: "complete",
			Amount:   Amount{Input: 200}, // >30 USD, >30% of pool total ($300), impliedDelta=10% > 3*0.5%
		}
		ownerMember := Member{
			Name:     "owner@example.invalid",
			Alias:    "Owner",
			At:       poolRead,
			AtRead:   100,
			Coverage: "complete",
			Amount:   Amount{Input: 100},
		}
		pool := &Pool{
			Name:             "Gemini",
			Start:            cycleStart,
			Reset:            cycleReset,
			Read:             poolRead,
			Used:             &usedNow,
			QuotaBehindUsage: false,
			Members:          []Member{ownerMember, lateMember},
			Total:            Amount{Input: 300},
			Observations: []QuotaObservation{
				{At: joinAt - int64(time.Hour/time.Millisecond), Used: 19.5, USD: new(100.0)},
			},
			memberJoinAt: map[string]int64{"checkc@example.invalid": joinAt},
			ownerEmail:   "owner@example.invalid",
		}
		if !poolHasPrejoinSuspect(pool, baselineEst, "") {
			t.Fatal("expected poolHasPrejoinSuspect to detect Check C via pool.memberJoinAt when pool.Audit is nil")
		}

		nilPool := *pool
		nilPool.memberJoinAt = nil
		if poolHasPrejoinSuspect(&nilPool, baselineEst, "") {
			t.Fatal("expected Check C not to fire when pool.memberJoinAt is nil")
		}
	})
}
