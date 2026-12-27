package family

import (
	"math"
	"testing"
	"time"
)

func TestArchiveEstimateFloorCycleClosingAlignmentAndFloor(t *testing.T) {
	reset := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC).UnixMilli()
	readAt := reset - int64(2*time.Hour/time.Millisecond)
	afterRead := reset - int64(30*time.Minute/time.Millisecond)
	groupSpec := &group{
		Members: []memberSpec{
			{Name: "alice"},
			{Name: "bob"},
		},
	}

	t.Run("misaligned_member_falls_back_to_total_usd", func(t *testing.T) {
		// Ultra-095 shape: alice is aligned at cycle.Read ($450), while bob has
		// entry.Read != cycle.Read and entry.Last > cycle.Read ($901.46).
		// Previously bob was silently omitted from atReadSum, yielding
		// 450 / 0.46 = 978.26 < actual total 1351.46.
		cycle := period{
			Reset: reset,
			Read:  readAt,
			Used:  46.0,
			Entries: map[string]sample{
				digest("alice"): {
					At: readAt,
					Window: Window{
						Read:   readAt,
						Last:   readAt,
						AtRead: 450.0,
						Amount: Amount{Input: 450.0},
					},
				},
				digest("bob"): {
					At: afterRead,
					Window: Window{
						Read:   readAt - 60_000,
						Last:   afterRead,
						AtRead: 100.0,
						Amount: Amount{Input: 901.46},
					},
				},
			},
		}
		got := cycleClosingEstimateWithGroup(cycle, groupSpec)
		want := roundMoney2(1351.46 / 0.46)
		if math.Abs(got-want) > 1e-6 {
			t.Fatalf("cycleClosingEstimateWithGroup = %.2f, want %.2f", got, want)
		}
		if got < 1351.46 {
			t.Fatalf("cycleClosingEstimateWithGroup = %.2f < actualTotalUSD 1351.46", got)
		}
	})

	t.Run("aligned_post_read_spend_clamped_to_total_usd_floor", func(t *testing.T) {
		// All members aligned at cycle.Read, but post-read spend grew beyond the
		// atRead-derived estimate at high used%.
		cycle := period{
			Reset: reset,
			Read:  readAt,
			Used:  90.0,
			Entries: map[string]sample{
				digest("alice"): {
					At: afterRead,
					Window: Window{
						Read:   readAt,
						Last:   afterRead,
						AtRead: 800.0,
						Amount: Amount{Input: 1050.0},
					},
				},
			},
		}
		// atReadSum/(90%) = 888.89 < totalUSD 1050.00 -> must clamp to 1050.00.
		got := cycleClosingEstimateWithGroup(cycle, groupSpec)
		if math.Abs(got-1050.0) > 1e-6 {
			t.Fatalf("cycleClosingEstimateWithGroup = %.2f, want floor 1050.00", got)
		}
	})

	t.Run("recovered_sub_1pct_does_not_persist_prev_used_or_blow_up", func(t *testing.T) {
		cycle := period{
			Reset:     reset,
			Read:      readAt,
			Used:      0.4,
			Recovered: true,
			Entries: map[string]sample{
				digest("alice"): {
					At: readAt,
					Window: Window{
						Read:   readAt,
						Last:   readAt,
						AtRead: 300.0,
						Amount: Amount{Input: 300.0},
					},
				},
			},
		}
		if got := cycleClosingEstimateWithGroup(cycle, groupSpec); got != 0 {
			t.Fatalf("cycleClosingEstimateWithGroup = %.2f, want 0 for recovered <1%%", got)
		}
		if prev := cycleArchivePrevUsed(cycle); prev != 0 {
			t.Fatalf("cycleArchivePrevUsed = %.4f, want 0 for recovered <1%%", prev)
		}
	})
}

func TestArchiveEstimateFloorAdvanceAndDelayedBackfill(t *testing.T) {
	reset1 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC).UnixMilli()
	start1 := reset1 - weekMS
	reset2 := reset1 + weekMS
	read1 := reset1 - int64(time.Hour/time.Millisecond)
	groupSpec := &group{
		Members: []memberSpec{
			{Name: "alice"},
			{Name: "bob"},
		},
	}

	t.Run("advanceWithGroup_saves_prevUsed_and_refreshes_after_previous_backfill", func(t *testing.T) {
		book := ledger{
			Current: period{
				Reset: reset1,
				Read:  read1,
				Used:  80.0,
				Entries: map[string]sample{
					digest("alice"): {
						At: read1,
						Window: Window{
							Read:   read1,
							Last:   read1,
							AtRead: 600.0,
							Amount: Amount{Input: 600.0},
						},
					},
				},
			},
		}
		next := newPeriod(reset2)
		next.Entries[digest("bob")] = sample{
			At: reset1 + 60_000,
			Window: Window{
				Reset: reset2,
				Read:  reset1 + 60_000,
				Previous: []Closed{
					{
						Start:  start1,
						End:    reset1,
						Amount: Amount{Input: 500.0},
					},
				},
			},
		}

		book.advanceWithGroup(next, groupSpec)
		if len(book.History) != 1 {
			t.Fatalf("len(book.History) = %d, want 1", len(book.History))
		}
		past := book.History[0]
		if math.Abs(past.PrevUsed-80.0) > 1e-6 {
			t.Fatalf("past.PrevUsed = %.2f, want 80.00", past.PrevUsed)
		}
		// Initial estimate before backfill was 600/0.8 = 750.
		// After bob's Previous backfill ($500), total = $1,100 > $750 -> recompute 1100/0.8 = 1375.
		if math.Abs(past.Estimate-1375.0) > 1e-6 {
			t.Fatalf("past.Estimate = %.2f, want 1375.00", past.Estimate)
		}
	})

	t.Run("delayed_old_cycle_report_and_window_previous_refresh_estimate_and_members", func(t *testing.T) {
		used2 := 10.0
		used1 := 80.0
		oldPct := 50.0
		book := ledger{
			Current: period{
				Reset: reset2,
				Read:  reset1 + 120_000,
				Used:  used2,
				Entries: map[string]sample{
					digest("alice"): {
						At:     reset1 + 120_000,
						Window: Window{Reset: reset2, Read: reset1 + 120_000, Used: &used2},
					},
				},
			},
			History: []archive{
				{
					Start:    start1,
					End:      reset1,
					Reset:    reset1,
					PrevUsed: 0, // Legacy archive without PrevUsed -> must clamp to actual total.
					Estimate: 978.29,
					Entries: map[string]sample{
						digest("alice"): {
							At:     read1,
							Window: Window{Amount: Amount{Input: 600.0}},
						},
					},
					Members: []ArchivedMember{
						{
							Name:          "alice",
							Amount:        Amount{Input: 600.0},
							WindowPct:     &oldPct,
							QuotaLimitPct: 50.0,
						},
					},
				},
			},
		}

		// Path A: delayed old-cycle report (window.Reset < cycle.Reset)
		book.acceptDeviceWithGroup(digest("bob"), "dev-b", reset1-10_000, Window{
			Reset:  reset1,
			Read:   reset1 - 20_000,
			Used:   &used1,
			Last:   reset1 - 20_000,
			Amount: Amount{Input: 751.46},
		}, 0, groupSpec)

		past := book.History[0]
		if math.Abs(past.Estimate-1351.46) > 1e-6 {
			t.Fatalf("after delayed old-cycle report past.Estimate = %.2f, want 1351.46", past.Estimate)
		}
		if past.Members[0].WindowPct == nil || math.Abs(*past.Members[0].WindowPct-clampPercent(600.0/1351.46*100.0)) > 1e-4 {
			t.Fatalf("after delayed report alice WindowPct = %v, want %.4f", past.Members[0].WindowPct, clampPercent(600.0/1351.46*100.0))
		}

		// Path B: window.Previous backfill with valid PrevUsed recomputes via PrevUsed
		book.History[0].PrevUsed = 80.0
		book.acceptDeviceWithGroup(digest("bob"), "dev-b2", reset1+180_000, Window{
			Reset: reset2,
			Read:  reset1 + 180_000,
			Used:  &used2,
			Previous: []Closed{
				{
					Start:  start1,
					End:    reset1,
					Amount: Amount{Input: 200.0},
				},
			},
		}, 0, groupSpec)

		past = book.History[0]
		// Total is now 600 + 751.46 + 200 = 1551.46; 1551.46 / 0.8 = 1939.33.
		wantEst := roundMoney2(1551.46 / 0.80)
		if math.Abs(past.Estimate-wantEst) > 1e-6 {
			t.Fatalf("after window.Previous backfill past.Estimate = %.2f, want %.2f", past.Estimate, wantEst)
		}
		if past.Members[0].WindowPct == nil || math.Abs(*past.Members[0].WindowPct-clampPercent(600.0/wantEst*100.0)) > 1e-4 {
			t.Fatalf("after window.Previous backfill alice WindowPct = %v, want %.4f", past.Members[0].WindowPct, clampPercent(600.0/wantEst*100.0))
		}
	})
}

func TestArchiveSummaryEnforcesReadTimeFloorAndMemberPcts(t *testing.T) {
	reset := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC).UnixMilli()
	start := reset - weekMS
	groupSpec := &group{
		Members: []memberSpec{
			{Name: "alice"},
			{Name: "bob"},
		},
	}

	t.Run("legacy_persisted_inverted_archive_ultra095_snapshot", func(t *testing.T) {
		staleAliceWP := clampPercent(651.46 / 978.29 * 100.0)
		staleBobWP := clampPercent(700.00 / 978.29 * 100.0)
		past := archive{
			Start:    start,
			End:      reset,
			Reset:    reset,
			Estimate: 978.29,
			Entries: map[string]sample{
				digest("alice"): {
					At:     reset - 1000,
					Window: Window{Amount: Amount{Input: 651.46, Incomplete: true, Overlap: true}},
				},
				digest("bob"): {
					At:     reset - 1000,
					Window: Window{Amount: Amount{Input: 700.00}},
				},
			},
			Members: []ArchivedMember{
				{Name: "alice", Amount: Amount{Input: 651.46}, WindowPct: &staleAliceWP, QuotaLimitPct: 60.0},
				{Name: "bob", Amount: Amount{Input: 700.00}, WindowPct: &staleBobWP, QuotaLimitPct: 60.0},
			},
		}

		closed := past.summary(groupSpec)
		if math.Abs(closed.USD()-1351.46) > 1e-6 {
			t.Fatalf("closed.USD() = %.2f, want 1351.46", closed.USD())
		}
		if closed.Estimate < 1351.46 || math.Abs(closed.Estimate-1351.46) > 1e-6 {
			t.Fatalf("closed.Estimate = %.2f, want clamped 1351.46", closed.Estimate)
		}
		if !closed.Incomplete || !closed.Overlap {
			t.Fatalf("expected Incomplete=true and Overlap=true, got Incomplete=%v Overlap=%v", closed.Incomplete, closed.Overlap)
		}
		wantAliceWP := clampPercent(651.46 / 1351.46 * 100.0)
		wantBobWP := clampPercent(700.00 / 1351.46 * 100.0)
		if closed.Members[0].WindowPct == nil || math.Abs(*closed.Members[0].WindowPct-wantAliceWP) > 1e-4 {
			t.Fatalf("alice WindowPct = %v, want %.4f", closed.Members[0].WindowPct, wantAliceWP)
		}
		if closed.Members[1].WindowPct == nil || math.Abs(*closed.Members[1].WindowPct-wantBobWP) > 1e-4 {
			t.Fatalf("bob WindowPct = %v, want %.4f", closed.Members[1].WindowPct, wantBobWP)
		}
		// QuotaLimitUsedPct must also reflect the recomputed WindowPct.
		wantAliceLimUsed := math.Round((wantAliceWP/60.0)*10000) / 100
		if closed.Members[0].QuotaLimitUsedPct == nil || math.Abs(*closed.Members[0].QuotaLimitUsedPct-wantAliceLimUsed) > 1e-4 {
			t.Fatalf("alice QuotaLimitUsedPct = %v, want %.2f", closed.Members[0].QuotaLimitUsedPct, wantAliceLimUsed)
		}
	})

	t.Run("zero_estimate_legacy_archive_stays_zero", func(t *testing.T) {
		past := archive{
			Start:    start,
			End:      reset,
			Reset:    reset,
			Estimate: 0,
			Entries: map[string]sample{
				digest("alice"): {
					At:     reset - 1000,
					Window: Window{Amount: Amount{Input: 500.0}},
				},
			},
		}
		closed := past.summary(groupSpec)
		if closed.Estimate != 0 {
			t.Fatalf("closed.Estimate = %.2f, want 0 for legacy archive with no saved estimate", closed.Estimate)
		}
	})

	t.Run("reportWithFresh_virtual_expired_archive_enforces_floor_and_prevUsed", func(t *testing.T) {
		readAt := reset - int64(2*time.Hour/time.Millisecond)
		afterRead := reset - int64(10*time.Minute/time.Millisecond)
		book := ledger{
			Current: period{
				Reset: reset,
				Read:  readAt,
				Used:  90.0,
				Entries: map[string]sample{
					digest("alice"): {
						At: afterRead,
						Window: Window{
							Read:   readAt,
							Last:   afterRead,
							AtRead: 700.0,
							Amount: Amount{Input: 1000.0},
						},
					},
					digest("bob"): {
						At: afterRead,
						Window: Window{
							Read:   readAt - 60_000,
							Last:   afterRead,
							AtRead: 50.0,
							Amount: Amount{Input: 351.46},
						},
					},
				},
			},
		}
		pool := book.reportWithFresh("Gemini", groupSpec, reset+1000, freshMS)
		if pool.Reason != "expired" || len(pool.History) != 1 {
			t.Fatalf("unexpected expired pool: reason=%q historyLen=%d", pool.Reason, len(pool.History))
		}
		h := pool.History[0]
		if math.Abs(h.PrevUsed-90.0) > 1e-6 {
			t.Fatalf("virtual expired archive PrevUsed = %.2f, want 90.00", h.PrevUsed)
		}
		want := roundMoney2(1351.46 / 0.90)
		if math.Abs(h.Estimate-want) > 1e-6 || h.Estimate < h.USD() {
			t.Fatalf("virtual expired archive Estimate = %.2f, want %.2f (>= %.2f)", h.Estimate, want, h.USD())
		}
	})
}

func TestTwoPassReliableArchiveBaselineSelectors(t *testing.T) {
	fPtr := func(v float64) *float64 { return &v }

	t.Run("prefers_reliable_history1_over_incomplete_or_clamped_history0", func(t *testing.T) {
		cases := []struct {
			name     string
			history0 Closed
		}{
			{
				name: "history0_incomplete_and_floor_clamped",
				history0: Closed{
					Start:    1000,
					End:      2000,
					Estimate: 1351.46,
					Amount:   Amount{Input: 1351.46, Incomplete: true, Overlap: true},
				},
			},
			{
				name: "history0_complete_but_floor_clamped",
				history0: Closed{
					Start:    1000,
					End:      2000,
					Estimate: 1351.46,
					Amount:   Amount{Input: 1351.46},
				},
			},
			{
				name: "history0_incomplete_even_above_floor",
				history0: Closed{
					Start:    1000,
					End:      2000,
					Estimate: 1600.00,
					Amount:   Amount{Input: 1200.00, Incomplete: true},
				},
			},
		}

		reliableH1 := Closed{
			Start:    100,
			End:      1000,
			Estimate: 2218.54,
			Amount:   Amount{Input: 1800.00},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				history := []Closed{tc.history0, reliableH1}

				// 1. priorCycleEstimate
				pool := &Pool{Name: "Gemini", Used: fPtr(0), History: history}
				if got := priorCycleEstimate(pool, false); math.Abs(got-2218.54) > 1e-6 {
					t.Fatalf("priorCycleEstimate = %.2f, want 2218.54", got)
				}

				// 2. poolCycleBaselineEstimateFromData
				if got, _ := poolCycleBaselineEstimateFromData(nil, history, nil, nil, 2000, 3000, fPtr(0), nil, ""); math.Abs(got-2218.54) > 1e-6 {
					t.Fatalf("poolCycleBaselineEstimateFromData = %.2f, want 2218.54", got)
				}

				// 3. applyCrossFamilyPlanEstimates
				caps := map[string]map[string]float64{
					"Ultra-095": {"Gemini": 20},
					"Ultra-096": {"Gemini": 20},
				}
				reports := []Report{
					{
						Group: "Ultra-095",
						Pools: []Pool{{Name: "Gemini", Used: fPtr(0), History: history}},
					},
					{
						Group: "Ultra-096",
						Pools: []Pool{{Name: "Gemini", Used: fPtr(0)}},
					},
				}
				applyCrossFamilyPlanEstimates(reports, caps)
				if got := reports[1].Pools[0].Estimate; math.Abs(got-2218.54) > 1e-6 {
					t.Fatalf("applyCrossFamilyPlanEstimates = %.2f, want 2218.54", got)
				}
			})
		}
	})

	t.Run("prefers_incomplete_non_overlap_early_reset_history1_over_clamped_history0", func(t *testing.T) {
		// Reproduces production Ultra-095 data where history[0] is floor-clamped
		// and overlapping, while history[1] is an early_reset archive that also
		// carries Incomplete=true due to a missing group member.
		clampedH0 := Closed{
			Start:    1000,
			End:      2000,
			Estimate: 1351.46,
			Amount:   Amount{Input: 1351.46, Incomplete: true, Overlap: true},
		}
		earlyResetH1 := Closed{
			Start:    100,
			End:      1000,
			Reason:   "early_reset",
			PrevUsed: 47.954,
			Estimate: 2218.54,
			Amount:   Amount{Input: 1063.88, Incomplete: true, Overlap: false},
		}
		history := []Closed{clampedH0, earlyResetH1}

		// 1. priorCycleEstimate
		pool := &Pool{Name: "Gemini", Used: fPtr(0), History: history}
		if got := priorCycleEstimate(pool, false); math.Abs(got-2218.54) > 1e-6 {
			t.Fatalf("priorCycleEstimate = %.2f, want 2218.54", got)
		}

		// 2. poolCycleBaselineEstimateFromData
		if got, _ := poolCycleBaselineEstimateFromData(nil, history, nil, nil, 2000, 3000, fPtr(0), nil, ""); math.Abs(got-2218.54) > 1e-6 {
			t.Fatalf("poolCycleBaselineEstimateFromData = %.2f, want 2218.54", got)
		}

		// 3. applyCrossFamilyPlanEstimates
		caps := map[string]map[string]float64{
			"Ultra-095": {"Gemini": 20},
			"Ultra-096": {"Gemini": 20},
		}
		reports := []Report{
			{
				Group: "Ultra-095",
				Pools: []Pool{{Name: "Gemini", Used: fPtr(0), History: history}},
			},
			{
				Group: "Ultra-096",
				Pools: []Pool{{Name: "Gemini", Used: fPtr(0)}},
			},
		}
		applyCrossFamilyPlanEstimates(reports, caps)
		if got := reports[1].Pools[0].Estimate; math.Abs(got-2218.54) > 1e-6 {
			t.Fatalf("applyCrossFamilyPlanEstimates = %.2f, want 2218.54", got)
		}

		// 4. Pass 2 prefers PrevUsed > 0 over an incomplete non-overlapping entry without PrevUsed.
		noPrevUsedH0 := Closed{
			Start:    1000,
			End:      2000,
			Estimate: 1600.00,
			Amount:   Amount{Input: 1200.00, Incomplete: true, Overlap: false},
		}
		if est, endTS, ok := selectReliableHistoryEstimate([]Closed{noPrevUsedH0, earlyResetH1}); !ok || math.Abs(est-2218.54) > 1e-6 || endTS != earlyResetH1.End {
			t.Fatalf("selectReliableHistoryEstimate = (%.2f, %d, %v), want (2218.54, %d, true)", est, endTS, ok, earlyResetH1.End)
		}
	})

	t.Run("falls_back_to_single_floor_clamped_archive_instead_of_zero", func(t *testing.T) {
		onlyHistory := []Closed{
			{
				Start:    1000,
				End:      2000,
				Estimate: 1351.46,
				Amount:   Amount{Input: 1351.46, Incomplete: true, Overlap: true},
			},
		}

		// 1. priorCycleEstimate
		pool := &Pool{Name: "Gemini", Used: fPtr(0), History: onlyHistory}
		if got := priorCycleEstimate(pool, false); math.Abs(got-1351.46) > 1e-6 {
			t.Fatalf("priorCycleEstimate = %.2f, want 1351.46", got)
		}

		// 2. poolCycleBaselineEstimateFromData
		if got, _ := poolCycleBaselineEstimateFromData(nil, onlyHistory, nil, nil, 2000, 3000, fPtr(0), nil, ""); math.Abs(got-1351.46) > 1e-6 {
			t.Fatalf("poolCycleBaselineEstimateFromData = %.2f, want 1351.46", got)
		}

		// 3. applyCrossFamilyPlanEstimates
		caps := map[string]map[string]float64{
			"Ultra-095": {"Gemini": 20},
			"Ultra-096": {"Gemini": 20},
		}
		reports := []Report{
			{
				Group: "Ultra-095",
				Pools: []Pool{{Name: "Gemini", Used: fPtr(0), History: onlyHistory}},
			},
			{
				Group: "Ultra-096",
				Pools: []Pool{{Name: "Gemini", Used: fPtr(0)}},
			},
		}
		applyCrossFamilyPlanEstimates(reports, caps)
		if got := reports[1].Pools[0].Estimate; math.Abs(got-1351.46) > 1e-6 {
			t.Fatalf("applyCrossFamilyPlanEstimates = %.2f, want 1351.46", got)
		}
	})
}
