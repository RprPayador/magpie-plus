package family

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFallbackCrossFamilyPlanHistoryAndLegacyPriorCycleMetrics(t *testing.T) {
	fPtr := func(v float64) *float64 { return &v }
	reset := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC).UnixMilli()
	start := reset - weekMS
	t1 := start + 3600_000
	t2 := start + 7200_000

	t.Run("plan_history_matches_enrichMemberMetrics_and_overrides_calibrated", func(t *testing.T) {
		caps := map[string]map[string]float64{
			"Ultra-Src": {"Gemini": 20},
			"Ultra-Dst": {"Gemini": 20},
		}

		// Build a target pool with 3 members:
		// 1. alice: over soft limit (QuotaLimitX=4 -> 20%, spend=$500 on $2000 estimate -> 25% -> 125% of limit, OverQuotaLimit=true)
		//    also has a pre-existing "calibrated" WindowPct to verify fullWindowUSD takes priority.
		// 2. bob: under soft limit (QuotaLimitPct=30, spend=$200 -> 10% -> 33.33% of limit, OverQuotaLimit=false)
		// 3. exempt: Coverage=="exempt" must NOT have WindowPct/OverQuotaLimit/Timeline backfilled.
		makeDstPool := func() Pool {
			calPct := 9.99
			return Pool{
				Name:  "Gemini",
				Start: start,
				Reset: reset,
				Read:  t2,
				Used:  fPtr(0),
				Total: Amount{Input: 700},
				Members: []Member{
					{
						Name:           "alice",
						At:             t2,
						Amount:         Amount{Input: 500},
						QuotaLimitX:    4,
						WindowPct:      &calPct,
						WindowPctBasis: "calibrated",
						Timeline: []MemberPoint{
							{At: start, USD: 0},
							{At: t1, USD: 200},
							{At: t2, USD: 500},
						},
					},
					{
						Name:          "bob",
						At:            t2,
						Amount:        Amount{Input: 200},
						QuotaLimitPct: 30,
						Timeline: []MemberPoint{
							{At: start, USD: 0},
							{At: t2, USD: 200},
						},
					},
					{
						Name:          "exempt-user",
						Coverage:      "exempt",
						At:            t2,
						Amount:        Amount{Input: 600},
						QuotaLimitPct: 10,
						Timeline: []MemberPoint{
							{At: t2, USD: 600},
						},
					},
				},
				UsageTimeline: []MemberPoint{
					{At: start, USD: 0},
					{At: t1, USD: 200},
					{At: t2, USD: 700},
				},
			}
		}

		reports := []Report{
			{
				Group: "Ultra-Src",
				Pools: []Pool{
					{Name: "Gemini", Read: t2, Estimate: 2000, EstimateBasis: EstimateBasisAligned},
				},
			},
			{
				Group: "Ultra-Dst",
				Pools: []Pool{makeDstPool()},
			},
		}

		applyCrossFamilyPlanEstimatesWithMetrics(reports, caps, true)
		got := reports[1].Pools[0]

		if got.Estimate != 2000 || got.EstimateBasis != EstimateBasisPlanHistory {
			t.Fatalf("unexpected fallback estimate: val=%.2f basis=%q", got.Estimate, got.EstimateBasis)
		}

		// Compare against native enrichMemberMetrics on an identical pool with prior_cycle estimate 2000.
		ref := makeDstPool()
		ref.History = []Closed{{Start: start - weekMS, End: start, Estimate: 2000, Amount: Amount{Input: 1000}}}
		refSrv := &Server{capacities: caps}
		refSrv.enrichMemberMetrics("Ultra-Dst", &ref)

		// alice
		alice, refAlice := got.Members[0], ref.Members[0]
		if alice.WindowPct == nil || math.Abs(*alice.WindowPct-25.0) > 1e-6 || math.Abs(*alice.WindowPct-*refAlice.WindowPct) > 1e-6 {
			t.Fatalf("alice WindowPct = %v, ref = %v, want 25.0", alice.WindowPct, refAlice.WindowPct)
		}
		if alice.WindowPctBasis != "pool_share" || alice.WindowPctBasis != refAlice.WindowPctBasis {
			t.Fatalf("alice WindowPctBasis = %q, ref = %q, want pool_share", alice.WindowPctBasis, refAlice.WindowPctBasis)
		}
		if math.Abs(alice.QuotaLimitPct-20.0) > 1e-6 || alice.QuotaLimitUsedPct == nil || math.Abs(*alice.QuotaLimitUsedPct-125.0) > 1e-6 {
			t.Fatalf("alice quota limit mismatch: limitPct=%.2f usedPct=%v", alice.QuotaLimitPct, alice.QuotaLimitUsedPct)
		}
		if !alice.OverQuotaLimit || !refAlice.OverQuotaLimit {
			t.Fatalf("alice OverQuotaLimit = %v, ref = %v, want true", alice.OverQuotaLimit, refAlice.OverQuotaLimit)
		}
		wantAliceTL := []float64{0, 10, 25}
		for i, want := range wantAliceTL {
			if alice.Timeline[i].WindowPct == nil || math.Abs(*alice.Timeline[i].WindowPct-want) > 1e-6 {
				t.Fatalf("alice Timeline[%d].WindowPct = %v, want %.2f", i, alice.Timeline[i].WindowPct, want)
			}
		}

		// bob
		bob := got.Members[1]
		if bob.WindowPct == nil || math.Abs(*bob.WindowPct-10.0) > 1e-6 || bob.WindowPctBasis != "pool_share" {
			t.Fatalf("bob WindowPct mismatch: %v basis=%q", bob.WindowPct, bob.WindowPctBasis)
		}
		if bob.QuotaLimitUsedPct == nil || math.Abs(*bob.QuotaLimitUsedPct-33.33) > 0.01 || bob.OverQuotaLimit {
			t.Fatalf("bob quota limit mismatch: usedPct=%v over=%v", bob.QuotaLimitUsedPct, bob.OverQuotaLimit)
		}
		if bob.Timeline[1].WindowPct == nil || math.Abs(*bob.Timeline[1].WindowPct-10.0) > 1e-6 {
			t.Fatalf("bob Timeline[1].WindowPct = %v, want 10.0", bob.Timeline[1].WindowPct)
		}

		// exempt member must be untouched
		ex := got.Members[2]
		if ex.WindowPct != nil || ex.WindowPctBasis != "" || ex.QuotaLimitUsedPct != nil || ex.OverQuotaLimit {
			t.Fatalf("exempt member should not receive metrics backfill: %+v", ex)
		}
		if ex.Timeline[0].WindowPct != nil {
			t.Fatalf("exempt member timeline should not be backfilled: %+v", ex.Timeline[0])
		}

		// UsageTimeline
		wantUsageTL := []float64{0, 10, 35}
		for i, want := range wantUsageTL {
			if got.UsageTimeline[i].WindowPct == nil || math.Abs(*got.UsageTimeline[i].WindowPct-want) > 1e-6 {
				t.Fatalf("UsageTimeline[%d].WindowPct = %v, want %.2f", i, got.UsageTimeline[i].WindowPct, want)
			}
		}
	})

	t.Run("legacy_prior_cycle_backfills_metrics_when_enabled_and_skips_when_disabled", func(t *testing.T) {
		makeReport := func() []Report {
			return []Report{{
				Group: "Solo-Group",
				Pools: []Pool{{
					Name:  "Gemini",
					Start: start,
					Reset: reset,
					Read:  t2,
					Used:  fPtr(0),
					Total: Amount{Input: 30},
					History: []Closed{
						// Legacy closed cycle without stored Estimate (Estimate==0, Amount==100)
						{Start: start - weekMS, End: start, Amount: Amount{Input: 100}},
					},
					Members: []Member{{
						Name:          "alice",
						At:            t2,
						Amount:        Amount{Input: 30},
						QuotaLimitPct: 25,
						Timeline:      []MemberPoint{{At: t2, USD: 30}},
					}},
					UsageTimeline: []MemberPoint{{At: t2, USD: 30}},
				}},
			}}
		}

		// Enabled
		repOn := makeReport()
		applyCrossFamilyPlanEstimatesWithMetrics(repOn, nil, true)
		pOn := repOn[0].Pools[0]
		if pOn.Estimate != 100 || pOn.EstimateBasis != EstimateBasisPriorCycle {
			t.Fatalf("unexpected legacy estimate: val=%.2f basis=%q", pOn.Estimate, pOn.EstimateBasis)
		}
		mOn := pOn.Members[0]
		if mOn.WindowPct == nil || math.Abs(*mOn.WindowPct-30.0) > 1e-6 || mOn.WindowPctBasis != "pool_share" {
			t.Fatalf("legacy member WindowPct mismatch: %v basis=%q", mOn.WindowPct, mOn.WindowPctBasis)
		}
		if mOn.QuotaLimitUsedPct == nil || math.Abs(*mOn.QuotaLimitUsedPct-120.0) > 1e-6 || !mOn.OverQuotaLimit {
			t.Fatalf("legacy member soft limit mismatch: usedPct=%v over=%v", mOn.QuotaLimitUsedPct, mOn.OverQuotaLimit)
		}
		if mOn.Timeline[0].WindowPct == nil || math.Abs(*mOn.Timeline[0].WindowPct-30.0) > 1e-6 {
			t.Fatalf("legacy member Timeline[0].WindowPct = %v, want 30", mOn.Timeline[0].WindowPct)
		}
		if pOn.UsageTimeline[0].WindowPct == nil || math.Abs(*pOn.UsageTimeline[0].WindowPct-30.0) > 1e-6 {
			t.Fatalf("legacy UsageTimeline[0].WindowPct = %v, want 30", pOn.UsageTimeline[0].WindowPct)
		}

		// Disabled (default applyCrossFamilyPlanEstimates)
		repOff := makeReport()
		applyCrossFamilyPlanEstimates(repOff, nil)
		pOff := repOff[0].Pools[0]
		if pOff.Estimate != 100 || pOff.EstimateBasis != EstimateBasisPriorCycle {
			t.Fatalf("unexpected disabled legacy estimate: val=%.2f basis=%q", pOff.Estimate, pOff.EstimateBasis)
		}
		mOff := pOff.Members[0]
		if mOff.WindowPct != nil || mOff.WindowPctBasis != "" || mOff.QuotaLimitUsedPct != nil || mOff.OverQuotaLimit {
			t.Fatalf("disabled mode must not inject member metrics: %+v", mOff)
		}
		if mOff.Timeline[0].WindowPct != nil || pOff.UsageTimeline[0].WindowPct != nil {
			t.Fatalf("disabled mode must not backfill timeline WindowPct")
		}
	})
}

func TestFallbackApplyPlanHistoryEstimateForPoolSingleAndMultiGroup(t *testing.T) {
	fPtr := func(v float64) *float64 { return &v }
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	reset := now.Add(72 * time.Hour).UnixMilli()
	start := reset - weekMS
	t1 := now.Add(-time.Hour).UnixMilli()

	t.Run("single_group_legacy_prior_cycle", func(t *testing.T) {
		srv := &Server{
			groups:     map[string]*group{"Solo": {Name: "Solo"}},
			capacities: map[string]map[string]float64{"Solo": {"Gemini": 10}},
		}
		makePool := func() Pool {
			return Pool{
				Name:  "Gemini",
				Start: start,
				Reset: reset,
				Read:  t1,
				Used:  fPtr(0),
				Total: Amount{Input: 40},
				History: []Closed{
					{Start: start - weekMS, End: start, Amount: Amount{Input: 100}},
				},
				Members: []Member{{
					Name:        "alice",
					At:          t1,
					Amount:      Amount{Input: 40},
					QuotaLimitX: 2.5, // 25% of 10x
					Timeline:    []MemberPoint{{At: t1, USD: 40}},
				}},
				UsageTimeline: []MemberPoint{{At: t1, USD: 40}},
			}
		}

		pOn := makePool()
		srv.applyPlanHistoryEstimateForPool("Solo", &pOn, now, true)
		if pOn.Estimate != 100 || pOn.EstimateBasis != EstimateBasisPriorCycle {
			t.Fatalf("single-group fallback estimate mismatch: %+v", pOn)
		}
		m := pOn.Members[0]
		if m.WindowPct == nil || math.Abs(*m.WindowPct-40.0) > 1e-6 || m.WindowPctBasis != "pool_share" {
			t.Fatalf("single-group member WindowPct = %v basis=%q, want 40.0 pool_share", m.WindowPct, m.WindowPctBasis)
		}
		if math.Abs(m.QuotaLimitPct-25.0) > 1e-6 || m.QuotaLimitUsedPct == nil || math.Abs(*m.QuotaLimitUsedPct-160.0) > 1e-6 || !m.OverQuotaLimit {
			t.Fatalf("single-group member quota limit mismatch: pct=%.2f used=%v over=%v", m.QuotaLimitPct, m.QuotaLimitUsedPct, m.OverQuotaLimit)
		}
		if m.Timeline[0].WindowPct == nil || math.Abs(*m.Timeline[0].WindowPct-40.0) > 1e-6 || pOn.UsageTimeline[0].WindowPct == nil || math.Abs(*pOn.UsageTimeline[0].WindowPct-40.0) > 1e-6 {
			t.Fatalf("single-group timeline WindowPct not backfilled")
		}

		pOff := makePool()
		srv.applyPlanHistoryEstimateForPool("Solo", &pOff, now, false)
		if pOff.Estimate != 100 {
			t.Fatalf("single-group disabled estimate = %.2f, want 100", pOff.Estimate)
		}
		if pOff.Members[0].WindowPct != nil || pOff.Members[0].OverQuotaLimit || pOff.UsageTimeline[0].WindowPct != nil {
			t.Fatalf("single-group disabled must not backfill metrics: %+v", pOff.Members[0])
		}
	})

	t.Run("multi_group_plan_history", func(t *testing.T) {
		dir := t.TempDir()
		manager, err := NewManaged(dir)
		if err != nil {
			t.Fatal(err)
		}
		adminCall := func(req AdminRequest) AdminResult {
			t.Helper()
			if req.Action != "list" {
				req.Revision = manager.book.Revision
			}
			res, err := manager.handle(req)
			if err != nil {
				t.Fatalf("admin %s: %v", req.Action, err)
			}
			return res
		}
		srcFam, dstFam := "Pro-Src", "Pro-Dst"
		adminCall(AdminRequest{Action: "create", Name: srcFam})
		adminCall(AdminRequest{Action: "create", Name: dstFam})
		term := Term{Start: "2026-12-01", End: "2027-01-01", Fen: 1000, Product: "1x-Pro"}
		adminCall(AdminRequest{Action: "add", Email: "src@example.invalid", Source: "self", Intent: "active", Family: &srcFam, Term: term})
		adminCall(AdminRequest{Action: "add", Email: "dst@example.invalid", Source: "self", Intent: "active", Family: &dstFam, Term: term})
		adminCall(AdminRequest{Action: "capacity", Name: srcFam, Pool: "Gemini", CapacityX: new(1.0)})
		adminCall(AdminRequest{Action: "capacity", Name: dstFam, Pool: "Gemini", CapacityX: new(1.0)})

		// Upload on Pro-Src so it produces a live estimate of $100 (50% used, $50 spend).
		srv := httptest.NewServer(manager)
		defer srv.Close()
		inv := adminCall(AdminRequest{Action: "invite", Email: "src@example.invalid", History: true}).Invite
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/redeem", nil)
		req.Header.Set("Authorization", "Bearer "+identityTag(inv[:64], "src@example.invalid"))
		req.Header.Set("X-Magpie-Family-History", "allow")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var srcCred redemption
		if err := json.NewDecoder(res.Body).Decode(&srcCred); err != nil {
			t.Fatal(err)
		}
		base := time.UnixMilli(srcCred.Permit.From).Add(10 * time.Minute).Truncate(time.Second)
		manager.service.Now = func() time.Time { return base }
		resetTime := base.Add(72 * time.Hour)
		snap := weekly(base, resetTime, 50, 50)
		snap.Windows[0].Codes = []string{srcCred.Permit.Code}
		rawSnap, _ := json.Marshal(snap)
		upReq := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(rawSnap))
		upReq.RemoteAddr = "127.0.0.1:50001"
		upReq.Header.Set("Authorization", "Bearer "+srcCred.Upload)
		upReq.Header.Set("Content-Type", "application/json")
		upRec := httptest.NewRecorder()
		manager.ServeHTTP(upRec, upReq)
		if upRec.Code != http.StatusNoContent {
			t.Fatalf("upload failed: %d", upRec.Code)
		}

		makeDstPool := func() Pool {
			return Pool{
				Name:  "Gemini",
				Start: resetTime.UnixMilli() - weekMS,
				Reset: resetTime.UnixMilli(),
				Read:  base.UnixMilli(),
				Used:  fPtr(0),
				Total: Amount{Input: 35},
				Members: []Member{{
					Name:        "dst@example.invalid",
					At:          base.UnixMilli(),
					Amount:      Amount{Input: 35},
					QuotaLimitX: 0.3, // 30% of 1x
					Timeline:    []MemberPoint{{At: base.UnixMilli(), USD: 35}},
				}},
				UsageTimeline: []MemberPoint{{At: base.UnixMilli(), USD: 35}},
			}
		}

		pOn := makeDstPool()
		manager.service.applyPlanHistoryEstimateForPool(dstFam, &pOn, base, true)
		if pOn.Estimate != 100 || pOn.EstimateBasis != EstimateBasisPlanHistory {
			t.Fatalf("multi-group fallback estimate mismatch: val=%.2f basis=%q", pOn.Estimate, pOn.EstimateBasis)
		}
		m := pOn.Members[0]
		if m.WindowPct == nil || math.Abs(*m.WindowPct-35.0) > 1e-6 || m.WindowPctBasis != "pool_share" {
			t.Fatalf("multi-group WindowPct = %v basis=%q, want 35.0 pool_share", m.WindowPct, m.WindowPctBasis)
		}
		if !m.OverQuotaLimit || m.QuotaLimitUsedPct == nil || math.Abs(*m.QuotaLimitUsedPct-116.67) > 0.01 {
			t.Fatalf("multi-group soft limit mismatch: used=%v over=%v", m.QuotaLimitUsedPct, m.OverQuotaLimit)
		}
		if m.Timeline[0].WindowPct == nil || math.Abs(*m.Timeline[0].WindowPct-35.0) > 1e-6 || pOn.UsageTimeline[0].WindowPct == nil || math.Abs(*pOn.UsageTimeline[0].WindowPct-35.0) > 1e-6 {
			t.Fatalf("multi-group timeline WindowPct not backfilled")
		}

		pOff := makeDstPool()
		manager.service.applyPlanHistoryEstimateForPool(dstFam, &pOff, base, false)
		if pOff.Estimate != 100 || pOff.Members[0].WindowPct != nil || pOff.Members[0].OverQuotaLimit || pOff.UsageTimeline[0].WindowPct != nil {
			t.Fatalf("multi-group disabled should not backfill metrics: est=%.2f member=%+v", pOff.Estimate, pOff.Members[0])
		}
	})
}

func TestFallbackEarlyResetWithZeroArchivedEstimateUpdatesCycleSummaryAndTimelines(t *testing.T) {
	fPtr := func(v float64) *float64 { return &v }
	reset := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC).UnixMilli()
	cycleStart := reset - weekMS
	earlyResetAt := cycleStart + 2*24*3600_000
	postAt := earlyResetAt + 3600_000

	caps := map[string]map[string]float64{
		"Ultra-Src": {"Gemini": 20},
		"Ultra-Dst": {"Gemini": 20},
	}

	// Target pool had an early reset in the same cycle with archived spend $600 and archived Estimate == 0.
	// Post-reset spend is $400 (0% used reported so local estimate is 0).
	// Cross-family plan_history gives single-pool estimate $2000.
	// Expected:
	// - fullWindowUSD = 2000 (single pool, NOT cycleEstimate 2600!)
	// - Member.WindowPct = 400 / 2000 * 100 = 20%
	// - CycleTimeline / CycleUsageTimeline backfilled against 2000 (e.g. $600 -> 30%, $1000 -> 50%)
	// - SinglePoolEstimate = 2000, CycleEstimate = 2600, Estimate = 2600, EstimateNote contains breakdown.
	dstPool := Pool{
		Name:       "Gemini",
		Start:      earlyResetAt,
		CycleStart: cycleStart,
		Reset:      reset,
		Read:       postAt,
		Used:       fPtr(0),
		Total:      Amount{Input: 400},
		History: []Closed{
			{
				Start:    cycleStart,
				End:      earlyResetAt,
				Reset:    reset,
				Reason:   earlyResetReason,
				Estimate: 0, // latestArchEst == 0
				Amount:   Amount{Input: 600},
			},
		},
		Members: []Member{
			{
				Name:          "alice",
				At:            postAt,
				Amount:        Amount{Input: 400},
				QuotaLimitPct: 15,
				Timeline: []MemberPoint{
					{At: earlyResetAt, USD: 0},
					{At: postAt, USD: 400},
				},
				CycleTimeline: []MemberPoint{
					{At: cycleStart, USD: 0},
					{At: earlyResetAt, USD: 600},
					{At: postAt, USD: 1000},
				},
			},
		},
		UsageTimeline: []MemberPoint{
			{At: earlyResetAt, USD: 0},
			{At: postAt, USD: 400},
		},
		CycleUsageTimeline: []MemberPoint{
			{At: cycleStart, USD: 0},
			{At: earlyResetAt, USD: 600},
			{At: postAt, USD: 1000},
		},
	}

	reports := []Report{
		{
			Group: "Ultra-Src",
			Pools: []Pool{{Name: "Gemini", Read: postAt, Estimate: 2000, EstimateBasis: EstimateBasisAligned}},
		},
		{
			Group: "Ultra-Dst",
			Pools: []Pool{dstPool},
		},
	}

	applyCrossFamilyPlanEstimatesWithMetrics(reports, caps, true)
	got := reports[1].Pools[0]

	if got.SinglePoolEstimate != 2000 {
		t.Fatalf("SinglePoolEstimate = %.2f, want 2000", got.SinglePoolEstimate)
	}
	if got.CycleEstimate != 2600 || got.Estimate != 2600 {
		t.Fatalf("CycleEstimate = %.2f, Estimate = %.2f, want 2600", got.CycleEstimate, got.Estimate)
	}
	if !strings.Contains(got.EstimateNote, "2000") || !strings.Contains(got.EstimateNote, "2600") {
		t.Fatalf("EstimateNote missing early-reset breakdown: %q", got.EstimateNote)
	}

	alice := got.Members[0]
	// Strictly anchored to single-pool 2000 (400/2000 = 20%), NOT cycleEstimate 2600 (15.38%).
	if alice.WindowPct == nil || math.Abs(*alice.WindowPct-20.0) > 1e-6 {
		t.Fatalf("alice WindowPct = %v, want 20.0 (anchored to SinglePoolEstimate)", alice.WindowPct)
	}
	if !alice.OverQuotaLimit || alice.QuotaLimitUsedPct == nil || math.Abs(*alice.QuotaLimitUsedPct-133.33) > 0.01 {
		t.Fatalf("alice OverQuotaLimit=%v QuotaLimitUsedPct=%v, want true / 133.33", alice.OverQuotaLimit, alice.QuotaLimitUsedPct)
	}
	if alice.Timeline[1].WindowPct == nil || math.Abs(*alice.Timeline[1].WindowPct-20.0) > 1e-6 {
		t.Fatalf("alice Timeline[1].WindowPct = %v, want 20.0", alice.Timeline[1].WindowPct)
	}
	if alice.CycleTimeline[1].WindowPct == nil || math.Abs(*alice.CycleTimeline[1].WindowPct-30.0) > 1e-6 ||
		alice.CycleTimeline[2].WindowPct == nil || math.Abs(*alice.CycleTimeline[2].WindowPct-50.0) > 1e-6 {
		t.Fatalf("alice CycleTimeline WindowPct mismatch: [1]=%v [2]=%v, want 30 / 50", alice.CycleTimeline[1].WindowPct, alice.CycleTimeline[2].WindowPct)
	}
	if got.UsageTimeline[1].WindowPct == nil || math.Abs(*got.UsageTimeline[1].WindowPct-20.0) > 1e-6 {
		t.Fatalf("UsageTimeline[1].WindowPct = %v, want 20.0", got.UsageTimeline[1].WindowPct)
	}
	if got.CycleUsageTimeline[1].WindowPct == nil || math.Abs(*got.CycleUsageTimeline[1].WindowPct-30.0) > 1e-6 ||
		got.CycleUsageTimeline[2].WindowPct == nil || math.Abs(*got.CycleUsageTimeline[2].WindowPct-50.0) > 1e-6 {
		t.Fatalf("CycleUsageTimeline WindowPct mismatch: [1]=%v [2]=%v, want 30 / 50", got.CycleUsageTimeline[1].WindowPct, got.CycleUsageTimeline[2].WindowPct)
	}
}

func TestFallbackEndToEndFourReportRoutesAndAgentOverQuotaAlert(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	adminCall := func(req AdminRequest) AdminResult {
		t.Helper()
		if req.Action != "list" {
			req.Revision = manager.book.Revision
		}
		res, err := manager.handle(req)
		if err != nil {
			t.Fatalf("admin %s: %v", req.Action, err)
		}
		return res
	}

	srcFam, dstFam := "Pro-Source", "Pro-Target"
	adminCall(AdminRequest{Action: "create", Name: dstFam})
	adminCall(AdminRequest{Action: "create", Name: srcFam})
	term := Term{Start: "2026-12-01", End: "2027-01-01", Fen: 1000, Product: "1x-Pro"}
	aliasSrc, aliasDst := "源成员", "超限成员"
	adminCall(AdminRequest{Action: "add", Email: "src@example.invalid", Source: "self", Intent: "active", Family: &srcFam, Alias: &aliasSrc, Term: term})
	adminCall(AdminRequest{Action: "add", Email: "dst@example.invalid", Source: "self", Intent: "active", Family: &dstFam, Alias: &aliasDst, Term: term, QuotaLimitX: new(0.25)})
	adminCall(AdminRequest{Action: "capacity", Name: srcFam, Pool: "Gemini", CapacityX: new(1.0)})
	adminCall(AdminRequest{Action: "capacity", Name: dstFam, Pool: "Gemini", CapacityX: new(1.0)})

	httpSrv := httptest.NewServer(manager)
	defer httpSrv.Close()

	redeem := func(email string) redemption {
		t.Helper()
		inv := adminCall(AdminRequest{Action: "invite", Email: email, History: true}).Invite
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, httpSrv.URL+"/v1/redeem", nil)
		req.Header.Set("Authorization", "Bearer "+identityTag(inv[:64], email))
		req.Header.Set("X-Magpie-Family-History", "allow")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out redemption
		if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&out) != nil {
			t.Fatalf("redeem %s failed: %d", email, res.StatusCode)
		}
		return out
	}

	srcCred := redeem("src@example.invalid")
	dstCred := redeem("dst@example.invalid")
	dstReader := viewerKey(manager.key)

	base := time.UnixMilli(max(srcCred.Permit.From, dstCred.Permit.From)).Add(10 * time.Minute).Truncate(time.Second)
	manager.service.Now = func() time.Time { return base }
	reset := base.Add(72 * time.Hour)

	// 1. Pro-Source reports $50 at 50% used -> aligned estimate = $100.
	srcSnap := weekly(base, reset, 50, 50)
	srcSnap.Windows[0].Codes = []string{srcCred.Permit.Code}
	rawSrc, _ := json.Marshal(srcSnap)
	upSrc := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(rawSrc))
	upSrc.RemoteAddr = "127.0.0.1:50001"
	upSrc.Header.Set("Authorization", "Bearer "+srcCred.Upload)
	upSrc.Header.Set("Content-Type", "application/json")
	recSrc := httptest.NewRecorder()
	manager.ServeHTTP(recSrc, upSrc)
	if recSrc.Code != http.StatusNoContent {
		t.Fatalf("src upload failed: %d", recSrc.Code)
	}

	// 2. Pro-Target member reports $30 spend with 0% used -> local estimate == 0,
	//    so it must fall back to Pro-Source's $100 plan_history estimate!
	//    At $30 / $100 = 30% > 25% soft limit (QuotaLimitX=0.25 on 1x), member is over limit (120%).
	dstSnap := weekly(base, reset, 0, 30)
	dstSnap.Windows[0].Codes = []string{dstCred.Permit.Code}
	rawDst, _ := json.Marshal(dstSnap)
	upDst := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(rawDst))
	upDst.RemoteAddr = "127.0.0.1:50001"
	upDst.Header.Set("Authorization", "Bearer "+dstCred.Upload)
	upDst.Header.Set("Content-Type", "application/json")
	recDst := httptest.NewRecorder()
	manager.ServeHTTP(recDst, upDst)
	if recDst.Code != http.StatusNoContent {
		t.Fatalf("dst upload failed: %d", recDst.Code)
	}

	// Route A1: GET /v1/admin/reports with Accept: auditMediaType (withAudit == true)
	reqAdminOn := httptest.NewRequest(http.MethodGet, "/v1/admin/reports", nil)
	reqAdminOn.RemoteAddr = "127.0.0.1:50001"
	reqAdminOn.Header.Set("Authorization", "Bearer "+manager.key)
	reqAdminOn.Header.Set("Accept", auditMediaType)
	recAdminOn := httptest.NewRecorder()
	manager.ServeHTTP(recAdminOn, reqAdminOn)
	if recAdminOn.Code != http.StatusOK {
		t.Fatalf("GET /v1/admin/reports?audit=1 failed: %d %s", recAdminOn.Code, recAdminOn.Body.String())
	}
	var adminOn struct {
		Reports []Report `json:"reports"`
	}
	if err := json.Unmarshal(recAdminOn.Body.Bytes(), &adminOn); err != nil {
		t.Fatalf("decode admin reports: %v", err)
	}
	var dstAdminPool *Pool
	for i := range adminOn.Reports {
		if adminOn.Reports[i].Group == dstFam {
			dstAdminPool = &adminOn.Reports[i].Pools[0]
		}
	}
	if dstAdminPool == nil || dstAdminPool.Estimate != 100 || dstAdminPool.EstimateBasis != EstimateBasisPlanHistory {
		t.Fatalf("admin audit=1 pool fallback mismatch: %+v", dstAdminPool)
	}
	if len(dstAdminPool.Members) != 1 {
		t.Fatalf("expected 1 member in dstAdminPool, got %d", len(dstAdminPool.Members))
	}
	admMem := dstAdminPool.Members[0]
	if admMem.WindowPct == nil || math.Abs(*admMem.WindowPct-30.0) > 1e-6 || admMem.WindowPctBasis != "pool_share" {
		t.Fatalf("admin audit=1 member WindowPct=%v basis=%q, want 30.0 pool_share", admMem.WindowPct, admMem.WindowPctBasis)
	}
	if !admMem.OverQuotaLimit || admMem.QuotaLimitUsedPct == nil || math.Abs(*admMem.QuotaLimitUsedPct-120.0) > 1e-6 {
		t.Fatalf("admin audit=1 member soft limit mismatch: over=%v usedPct=%v", admMem.OverQuotaLimit, admMem.QuotaLimitUsedPct)
	}
	if len(admMem.Timeline) == 0 || admMem.Timeline[len(admMem.Timeline)-1].WindowPct == nil || math.Abs(*admMem.Timeline[len(admMem.Timeline)-1].WindowPct-30.0) > 1e-6 {
		t.Fatalf("admin audit=1 member timeline WindowPct missing: %+v", admMem.Timeline)
	}

	// Route A2: GET /v1/admin/reports (withAudit == false) must NOT inject member metrics
	reqAdminOff := httptest.NewRequest(http.MethodGet, "/v1/admin/reports", nil)
	reqAdminOff.RemoteAddr = "127.0.0.1:50001"
	reqAdminOff.Header.Set("Authorization", "Bearer "+manager.key)
	recAdminOff := httptest.NewRecorder()
	manager.ServeHTTP(recAdminOff, reqAdminOff)
	if recAdminOff.Code != http.StatusOK {
		t.Fatalf("GET /v1/admin/reports failed: %d", recAdminOff.Code)
	}
	var adminOff struct {
		Reports []Report `json:"reports"`
	}
	if err := json.Unmarshal(recAdminOff.Body.Bytes(), &adminOff); err != nil {
		t.Fatalf("decode admin reports off: %v", err)
	}
	for i := range adminOff.Reports {
		if adminOff.Reports[i].Group == dstFam {
			p := adminOff.Reports[i].Pools[0]
			if p.Estimate != 100 {
				t.Fatalf("admin audit=0 expected estimate 100, got %.2f", p.Estimate)
			}
			m := p.Members[0]
			if m.WindowPct != nil || m.WindowPctBasis != "" || m.QuotaLimitUsedPct != nil || m.OverQuotaLimit || len(m.Timeline) > 0 {
				t.Fatalf("admin audit=0 must not inject member metrics: %+v", m)
			}
		}
	}

	// Route B: collectAgentSnapshot + GET /v1/agent/alerts -> must emit member_over_quota_limit
	reqAlerts := httptest.NewRequest(http.MethodGet, "/v1/agent/alerts", nil)
	reqAlerts.RemoteAddr = "127.0.0.1:50001"
	reqAlerts.Header.Set("Authorization", "Bearer "+manager.key)
	recAlerts := httptest.NewRecorder()
	manager.ServeHTTP(recAlerts, reqAlerts)
	if recAlerts.Code != http.StatusOK {
		t.Fatalf("GET /v1/agent/alerts failed: %d %s", recAlerts.Code, recAlerts.Body.String())
	}
	var alertsResp struct {
		OK   bool `json:"ok"`
		Data struct {
			Items []agentAlert `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recAlerts.Body.Bytes(), &alertsResp); err != nil {
		t.Fatalf("decode agent alerts: %v", err)
	}
	var foundOverLimit *agentAlert
	for i := range alertsResp.Data.Items {
		if alertsResp.Data.Items[i].Code == "member_over_quota_limit" && alertsResp.Data.Items[i].Family == dstFam {
			foundOverLimit = &alertsResp.Data.Items[i]
			break
		}
	}
	if foundOverLimit == nil {
		t.Fatalf("expected member_over_quota_limit alert for %s, got items=%+v body=%s", dstFam, alertsResp.Data.Items, recAlerts.Body.String())
	}
	if foundOverLimit.Severity != "high" {
		t.Fatalf("expected high severity, got %q", foundOverLimit.Severity)
	}
	details, _ := foundOverLimit.Details.(map[string]any)
	wpVal, okWP := details["windowPct"].(float64)
	usedVal, okUsed := details["quotaLimitUsedPct"].(float64)
	if !okWP || math.Abs(wpVal-30.0) > 1e-6 || !okUsed || math.Abs(usedVal-120.0) > 1e-6 {
		t.Fatalf("unexpected alert Details: %+v", foundOverLimit.Details)
	}

	// Route C: GET /v1/report
	reqRep := httptest.NewRequest(http.MethodGet, "/v1/report", nil)
	reqRep.RemoteAddr = "127.0.0.1:50001"
	reqRep.Header.Set("Authorization", "Bearer "+dstReader)
	recRep := httptest.NewRecorder()
	manager.ServeHTTP(recRep, reqRep)
	if recRep.Code != http.StatusOK {
		t.Fatalf("GET /v1/report failed: %d %s", recRep.Code, recRep.Body.String())
	}
	var repOut Report
	if err := json.Unmarshal(recRep.Body.Bytes(), &repOut); err != nil {
		t.Fatalf("decode /v1/report: %v", err)
	}
	repMem := repOut.Pools[0].Members[0]
	if repOut.Pools[0].Estimate != 100 || repMem.WindowPct == nil || math.Abs(*repMem.WindowPct-30.0) > 1e-6 || repMem.WindowPctBasis != "pool_share" {
		t.Fatalf("/v1/report fallback metrics mismatch: poolEst=%.2f mem=%+v", repOut.Pools[0].Estimate, repMem)
	}
	if len(repMem.Timeline) == 0 || repMem.Timeline[len(repMem.Timeline)-1].WindowPct == nil || math.Abs(*repMem.Timeline[len(repMem.Timeline)-1].WindowPct-30.0) > 1e-6 {
		t.Fatalf("/v1/report fallback timeline WindowPct missing: %+v", repMem.Timeline)
	}

	// Route D1: POST /v1/check member report with X-Magpie-Family-Metrics: 1 (includeMetrics == true)
	const memberReportMediaType = "application/vnd.magpie.family-report+json"
	reqMemOn := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
	reqMemOn.RemoteAddr = "127.0.0.1:50001"
	reqMemOn.Header.Set("Authorization", "Bearer "+dstCred.Upload)
	reqMemOn.Header.Set("Accept", memberReportMediaType)
	reqMemOn.Header.Set("X-Magpie-Family-Metrics", "1")
	recMemOn := httptest.NewRecorder()
	manager.ServeHTTP(recMemOn, reqMemOn)
	if recMemOn.Code != http.StatusOK {
		t.Fatalf("POST /v1/check (metrics=1) failed: %d %s", recMemOn.Code, recMemOn.Body.String())
	}
	var memOn memberReport
	if err := json.Unmarshal(recMemOn.Body.Bytes(), &memOn); err != nil {
		t.Fatalf("decode member report on: %v", err)
	}
	if len(memOn.Members) != 1 || len(memOn.Members[0].Usage) != 1 {
		t.Fatalf("unexpected member report on structure: %+v", memOn)
	}
	muOn := memOn.Members[0].Usage[0]
	if muOn.WindowPct == nil || math.Abs(*muOn.WindowPct-30.0) > 1e-6 || muOn.WindowPctBasis != "pool_share" || !muOn.OverQuotaLimit || muOn.QuotaLimitUsedPct == nil || math.Abs(*muOn.QuotaLimitUsedPct-120.0) > 1e-6 {
		t.Fatalf("member report (metrics=1) usage metrics mismatch: %+v", muOn)
	}
	if len(muOn.Timeline) == 0 || muOn.Timeline[len(muOn.Timeline)-1].WindowPct == nil || math.Abs(*muOn.Timeline[len(muOn.Timeline)-1].WindowPct-30.0) > 1e-6 {
		t.Fatalf("member report (metrics=1) timeline WindowPct missing: %+v", muOn.Timeline)
	}

	// Route D2: POST /v1/check member report without X-Magpie-Family-Metrics (includeMetrics == false) must NOT inject member metrics
	reqMemOff := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
	reqMemOff.RemoteAddr = "127.0.0.1:50001"
	reqMemOff.Header.Set("Authorization", "Bearer "+dstCred.Upload)
	reqMemOff.Header.Set("Accept", memberReportMediaType)
	reqMemOff.Header.Set("X-Magpie-Family-Limits", "1")
	recMemOff := httptest.NewRecorder()
	manager.ServeHTTP(recMemOff, reqMemOff)
	if recMemOff.Code != http.StatusOK {
		t.Fatalf("POST /v1/check (metrics=0) failed: %d %s", recMemOff.Code, recMemOff.Body.String())
	}
	var memOff memberReport
	if err := json.Unmarshal(recMemOff.Body.Bytes(), &memOff); err != nil {
		t.Fatalf("decode member report off: %v", err)
	}
	if len(memOff.Pools) != 1 || memOff.Limits["Gemini"].Estimate != 100 {
		t.Fatalf("member/report off expected limits estimate 100, got pools=%+v limits=%+v", memOff.Pools, memOff.Limits)
	}
	muOff := memOff.Members[0].Usage[0]
	if muOff.WindowPct != nil || muOff.WindowPctBasis != "" || muOff.QuotaLimitUsedPct != nil || muOff.OverQuotaLimit || len(muOff.Timeline) > 0 {
		t.Fatalf("member/report without metrics=1 must not inject member metrics: %+v", muOff)
	}
}
