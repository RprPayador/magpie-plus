package family

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func bjtTime(y int, m time.Month, d, hh, mm, ss int) time.Time {
	return time.Date(y, m, d, hh, mm, ss, 0, businessTZ)
}

func testFloatPtr(v float64) *float64 {
	return &v
}

func writeOfficialSamples(t *testing.T, dir, groupName, poolName string, samples []officialQuotaSample) {
	t.Helper()
	for _, s := range samples {
		snap := QuotaSnapshot{
			Family:       groupName,
			Pool:         poolName,
			Used:         testFloatPtr(s.Used),
			Reset:        s.Reset,
			Read:         s.Read,
			SessionUsed:  cloneFloat(s.SessionUsed),
			SessionReset: s.SessionReset,
			Source:       vpsQuotaSource,
		}
		if err := recordOfficialQuota(dir, snap); err != nil {
			t.Fatalf("recordOfficialQuota failed: %v", err)
		}
	}
}

func TestEarlyResetDetectionRolloverAndNoBounceBack(t *testing.T) {
	dir := t.TempDir()
	resetMS := bjtTime(2026, 12, 27, 17, 37, 26).UnixMilli()
	claudeResetMS := bjtTime(2026, 12, 30, 19, 10, 4).UnixMilli()
	floorExpected := bjtTime(2026, 12, 25, 7, 30, 0).UnixMilli()

	members := []string{
		"owner@example.invalid",
		"m1@example.invalid",
		"m2@example.invalid",
		"m3@example.invalid",
	}
	cfg := []group{{
		Name:    "Ultra-095",
		Owner:   members[0],
		Viewers: []string{digest(strings.Repeat("v", 64))},
		Members: []memberSpec{
			{Name: members[0], Alias: "主号"},
			{Name: members[1], Alias: "仙人", QuotaLimitX: 3},
			{Name: members[2], Alias: "LDD", QuotaLimitX: 5},
			{Name: members[3], Alias: "似醉非醒", QuotaLimitX: 3},
		},
	}}
	cfgBytes, _ := json.Marshal(cfg)
	srv, err := NewServer(cfgBytes, dir)
	if err != nil {
		t.Fatal(err)
	}
	srv.capacities = map[string]map[string]float64{
		"Ultra-095": {"Gemini": 20, "Claude & GPT": 20},
	}
	now := bjtTime(2026, 12, 25, 9, 51, 59)
	srv.Now = func() time.Time { return now }

	// Seed pre-reset + post-reset mixed ledger directly (matching live Ultra-095 state).
	ownerPre := UsageBucket{At: bjtTime(2026, 12, 25, 7, 0, 0).Unix(), Input: 400.0, Output: 200.0, Cache: 30.946, InputTokens: 1000000, OutputTokens: 200000, CacheTokens: 500000}
	ownerPost := UsageBucket{At: bjtTime(2026, 12, 25, 9, 0, 0).Unix(), Input: 2.5, Output: 1.2551, Cache: 0.5, InputTokens: 10000, OutputTokens: 2000, CacheTokens: 5000}
	m1Pre := UsageBucket{At: bjtTime(2026, 12, 25, 1, 30, 0).Unix(), Input: 100.0, Output: 50.0, Cache: 14.2019}
	m2Pre := UsageBucket{At: bjtTime(2026, 12, 25, 6, 0, 0).Unix(), Input: 80.0, Output: 40.0, Cache: 10.3824}
	m2Post := UsageBucket{At: bjtTime(2026, 12, 25, 9, 0, 0).Unix(), Input: 2.0, Output: 1.5, Cache: 0.4615}
	m3Pre := UsageBucket{At: bjtTime(2026, 12, 25, 5, 30, 0).Unix(), Input: 90.0, Output: 40.0, Cache: 8.3507}

	// Simulate pre-reset uploads BEFORE official reset arrives.
	preTime := bjtTime(2026, 12, 25, 7, 24, 47).UnixMilli()
	postTime := bjtTime(2026, 12, 25, 9, 51, 59).UnixMilli()

	saveWin := func(member string, at int64, w Window) {
		t.Helper()
		if err := srv.save(grant{group: &cfg[0], writer: member}, Snapshot{Basis: Basis, At: at, Windows: []Window{w}}, resetMS-weekMS); err != nil {
			t.Fatalf("save %s failed: %v", member, err)
		}
	}

	saveWin(members[0], preTime, Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: preTime, Reset: resetMS, Used: testFloatPtr(47.9540),
		Last: preTime - 1000, AtRead: 630.946, Buckets: []UsageBucket{ownerPre},
		Amount: Amount{Input: 400.0, Output: 200.0, Cache: 30.946, InputTokens: 1000000, OutputTokens: 200000, CacheTokens: 500000, Models: []ModelAmount{{Model: "gemini-4-neon", Amount: Amount{Input: 400, Output: 200, Cache: 30.946}}}},
	})
	saveWin(members[0], preTime, Window{
		Pool: "Claude & GPT", Codes: []string{"1111111111111111"}, Read: preTime, Reset: claudeResetMS, Used: testFloatPtr(100),
		Last: preTime - 1000, AtRead: 44.5766, Amount: Amount{Input: 20, Output: 20, Cache: 4.5766},
	})
	saveWin(members[1], preTime, Window{
		Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: preTime, Reset: resetMS, Used: testFloatPtr(47.9540),
		Last: bjtTime(2026, 12, 25, 1, 54, 12).UnixMilli(), AtRead: 164.2019, Buckets: []UsageBucket{m1Pre},
		Amount: Amount{Input: 100.0, Output: 50.0, Cache: 14.2019},
	})
	saveWin(members[2], preTime, Window{
		Pool: "Gemini", Codes: []string{"3333333333333333"}, Read: preTime, Reset: resetMS, Used: testFloatPtr(47.9540),
		Last: bjtTime(2026, 12, 25, 6, 20, 0).UnixMilli(), AtRead: 130.3824, Buckets: []UsageBucket{m2Pre},
		Amount: Amount{Input: 80.0, Output: 40.0, Cache: 10.3824},
	})
	saveWin(members[3], preTime, Window{
		Pool: "Gemini", Codes: []string{"4444444444444444"}, Read: bjtTime(2026, 12, 25, 6, 4, 23).UnixMilli(), Reset: resetMS, Used: testFloatPtr(48.506427),
		Last: bjtTime(2026, 12, 25, 5, 42, 59).UnixMilli(), AtRead: 138.3507, Buckets: []UsageBucket{m3Pre},
		Amount: Amount{Input: 90.0, Output: 40.0, Cache: 8.3507},
	})

	// Member post-reset uploads that arrived BEFORE official early-reset detection (worst case!).
	saveWin(members[0], postTime, Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: postTime, Reset: resetMS, Used: testFloatPtr(2.0479),
		Last: postTime - 1000, AtRead: 635.2011, Buckets: []UsageBucket{ownerPre, ownerPost},
		Amount: Amount{Input: 402.5, Output: 201.2551, Cache: 31.446, InputTokens: 1010000, OutputTokens: 202000, CacheTokens: 505000},
	})
	saveWin(members[2], postTime, Window{
		Pool: "Gemini", Codes: []string{"3333333333333333"}, Read: postTime, Reset: resetMS, Used: testFloatPtr(2.0479),
		Last: postTime - 1000, AtRead: 134.3439, Buckets: []UsageBucket{m2Pre, m2Post},
		Amount: Amount{Input: 82.0, Output: 41.5, Cache: 10.8439},
	})

	// Write official quota timeline showing 47.9540% -> 0.0000% -> 2.0479%.
	sessReset := bjtTime(2026, 12, 25, 10, 31, 27).UnixMilli()
	writeOfficialSamples(t, dir, "Ultra-095", "Gemini", []officialQuotaSample{
		{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 7, 7, 44).UnixMilli(), Used: 47.9429, SessionUsed: testFloatPtr(0.366), SessionReset: sessReset},
		{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 7, 24, 47).UnixMilli(), Used: 47.9540, SessionUsed: testFloatPtr(0.4102), SessionReset: sessReset},
		{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 7, 43, 46).UnixMilli(), Used: 0.0, SessionUsed: testFloatPtr(0.0), SessionReset: sessReset},
		{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 9, 14, 0).UnixMilli(), Used: 1.9512, SessionUsed: testFloatPtr(2.3583), SessionReset: sessReset},
		{Pool: "Gemini", Reset: resetMS, Read: postTime, Used: 2.0479, SessionUsed: testFloatPtr(2.7451), SessionReset: sessReset},
	})
	writeOfficialSamples(t, dir, "Ultra-095", "Claude & GPT", []officialQuotaSample{
		{Pool: "Claude & GPT", Reset: claudeResetMS, Read: bjtTime(2026, 12, 25, 7, 24, 47).UnixMilli(), Used: 100.0},
		{Pool: "Claude & GPT", Reset: claudeResetMS, Read: postTime, Used: 100.0},
	})

	// Trigger report (reconciles early reset idempotently).
	rep, err := srv.report(srv.groups["Ultra-095"], now)
	if err != nil {
		t.Fatal(err)
	}
	var gem, claude *Pool
	for i := range rep.Pools {
		srv.enrichMemberMetrics("Ultra-095", &rep.Pools[i])
		switch rep.Pools[i].Name {
		case "Gemini":
			gem = &rep.Pools[i]
		case "Claude & GPT":
			claude = &rep.Pools[i]
		}
	}
	if gem == nil || claude == nil {
		t.Fatalf("missing expected pools: %+v", rep.Pools)
	}

	// Verify Claude & GPT is completely untouched.
	if claude.EarlyResetCount != 0 || math.Abs(claude.Total.USD()-44.5766) > 0.01 {
		t.Fatalf("Claude & GPT affected: earlyCount=%d total=%.4f", claude.EarlyResetCount, claude.Total.USD())
	}

	// Verify Gemini early reset archive.
	if len(gem.History) != 1 {
		t.Fatalf("got %d history entries, want 1", len(gem.History))
	}
	h := gem.History[0]
	if h.Reason != earlyResetReason || h.Reset != resetMS || h.End != floorExpected {
		t.Fatalf("unexpected archive header: reason=%q reset=%d end=%d (want %d)", h.Reason, h.Reset, h.End, floorExpected)
	}
	if math.Abs(h.PrevUsed-47.9540) > 0.001 {
		t.Fatalf("prevUsed=%.4f, want 47.9540", h.PrevUsed)
	}
	if math.Abs(h.USD()-1063.881) > 0.02 {
		t.Fatalf("archived pre-reset USD=%.4f, want 1063.881", h.USD())
	}
	wantSingleEst := roundMoney2(h.USD() / (47.9540 / 100.0))
	if math.Abs(h.Estimate-wantSingleEst) > 1.0 {
		t.Fatalf("archive estimate=%.2f, want %.2f", h.Estimate, wantSingleEst)
	}
	if len(h.Members) != 4 {
		t.Fatalf("archived members count=%d, want 4", len(h.Members))
	}
	byAlias := map[string]ArchivedMember{}
	for _, am := range h.Members {
		byAlias[am.Alias] = am
	}
	if math.Abs(byAlias["主号"].USD()-630.946) > 0.01 || math.Abs(byAlias["仙人"].USD()-164.2019) > 0.01 ||
		math.Abs(byAlias["LDD"].USD()-130.3824) > 0.01 || math.Abs(byAlias["似醉非醒"].USD()-138.3507) > 0.01 {
		t.Fatalf("unexpected archived member amounts: %+v", byAlias)
	}
	if byAlias["仙人"].QuotaLimitX != 3 || byAlias["LDD"].QuotaLimitX != 5 {
		t.Fatalf("archived member quota limits missing: %+v", byAlias)
	}
	if len(byAlias["主号"].Models) == 0 || byAlias["主号"].Models[0].Model != "gemini-4-neon" {
		t.Fatalf("expected archived owner model breakdown, got %+v", byAlias["主号"].Models)
	}

	// Verify current post-reset pool totals and 1%->3% blend valuation at cleanUsed=2.0479% (NO $99,243!).
	if math.Abs(gem.Total.USD()-8.2166) > 0.02 {
		t.Fatalf("post-reset totalUSD=%.4f, want 8.2166", gem.Total.USD())
	}
	if gem.Start != floorExpected {
		t.Fatalf("gem.Start=%d, want floor %d", gem.Start, floorExpected)
	}
	if gem.EarlyResetCount != 1 || gem.EarlyResetAt != floorExpected {
		t.Fatalf("earlyReset metadata mismatch: count=%d at=%d", gem.EarlyResetCount, gem.EarlyResetAt)
	}
	if math.Abs(gem.ArchivedPreResetUSD-1063.88) > 0.05 {
		t.Fatalf("ArchivedPreResetUSD=%.2f, want 1063.88", gem.ArchivedPreResetUSD)
	}
	// At cleanUsed=2.0479% (inside 1%->3% blend, no active reserve): w = (2.0479-1)/2 = 0.52395.
	wantPostLive := roundMoney2(gem.Total.USD() / 0.020479)
	wantPostW := (2.0479 - earlyResetAnchorCleanUsedPct) / (earlyResetFullLiveCleanUsedPct - earlyResetAnchorCleanUsedPct)
	wantPostBlend := roundMoney2((1.0-wantPostW)*wantSingleEst + wantPostW*wantPostLive)
	if math.Abs(gem.SinglePoolEstimate-wantPostBlend) > 2.0 {
		t.Fatalf("SinglePoolEstimate=%.2f, want 1%%->3%% blend %.2f (prior=%.2f live=%.2f)", gem.SinglePoolEstimate, wantPostBlend, wantSingleEst, wantPostLive)
	}
	if gem.EstimateBasis == EstimateBasisPriorCycle {
		t.Fatalf("at cleanUsed=2.0479%% EstimateBasis must not be locked to prior_cycle, got %q", gem.EstimateBasis)
	}
	wantCycleEst := roundMoney2(gem.ArchivedPreResetUSD + gem.SinglePoolEstimate)
	if math.Abs(gem.CycleEstimate-wantCycleEst) > 0.05 || math.Abs(gem.Estimate-wantCycleEst) > 0.05 {
		t.Fatalf("CycleEstimate=%.2f Estimate=%.2f, want %.2f", gem.CycleEstimate, gem.Estimate, wantCycleEst)
	}
	if !strings.Contains(gem.EstimateNote, earlyResetNoteBlend) || !strings.Contains(gem.EstimateNote, "重置前归档") {
		t.Fatalf("EstimateNote missing blend breakdown: %q", gem.EstimateNote)
	}
	// Verify active_reserve never saw pre-reset samples.
	if gem.reserve.officialRead > 0 && gem.reserve.officialRead < floorExpected {
		t.Fatalf("active_reserve read pre-reset sample: %d < %d", gem.reserve.officialRead, floorExpected)
	}
	// Verify non-destructive persistence in ledger: pre-reset buckets and models[] MUST remain intact on disk!
	persisted, err := srv.read(srv.path("Ultra-095"))
	if err != nil {
		t.Fatal(err)
	}
	gemLedger := persisted["Gemini"]
	if gemLedger == nil || gemLedger.Current.CycleFloorMS != floorExpected {
		t.Fatalf("persisted CycleFloorMS=%v, want %d", gemLedger, floorExpected)
	}
	ownerPersisted := gemLedger.Current.Entries[digest(members[0])]
	if len(ownerPersisted.Buckets) < 2 {
		t.Fatalf("expected pre+post buckets preserved in persisted ledger, got %d", len(ownerPersisted.Buckets))
	}
	if len(ownerPersisted.Models) == 0 {
		t.Fatalf("expected owner models preserved in persisted ledger, got empty")
	}
	if len(gem.CycleUsageTimeline) == 0 || gem.CycleStart != resetMS-weekMS || len(gem.EarlyResets) != 1 || gem.EarlyResets[0] != floorExpected {
		t.Fatalf("expected full-cycle timeline & metadata preserved: start=%d resets=%v tlLen=%d", gem.CycleStart, gem.EarlyResets, len(gem.CycleUsageTimeline))
	}
	if gem.CycleTotal == nil || math.Abs(gem.CycleTotal.USD()-(1063.881+8.2166)) > 0.05 {
		t.Fatalf("expected CycleTotal=pre+post (~1072.10), got %+v", gem.CycleTotal)
	}
	// Verify member PreReset, CycleTimeline, and post-reset Models are preserved.
	for _, m := range gem.Members {
		if m.Name == members[1] || m.Name == members[3] {
			if m.USD() > 0.001 {
				t.Fatalf("member %s leaked pre-reset USD=%.4f", m.Name, m.USD())
			}
			if m.PreReset == nil || m.PreReset.USD() < 100 {
				t.Fatalf("member %s missing PreReset archived USD: %+v", m.Name, m.PreReset)
			}
			if len(m.CycleTimeline) == 0 {
				t.Fatalf("member %s missing full-cycle CycleTimeline", m.Name)
			}
		}
		if m.Name == members[0] {
			if math.Abs(m.USD()-4.2551) > 0.01 {
				t.Fatalf("owner post-reset USD=%.4f, want 4.2551", m.USD())
			}
			if m.PreReset == nil || math.Abs(m.PreReset.USD()-630.946) > 0.02 {
				t.Fatalf("owner PreReset=%+v, want 630.946", m.PreReset)
			}
			if len(m.CycleModels) == 0 {
				t.Fatalf("owner missing CycleModels")
			}
		}
	}

	// Verify idempotency: second report() never duplicates archive.
	rep2, err := srv.report(srv.groups["Ultra-095"], now)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range rep2.Pools {
		if p.Name == "Gemini" && len(p.History) != 1 {
			t.Fatalf("duplicate archive created on second report(): %d", len(p.History))
		}
	}

	// Verify bounce-back prevention: member re-uploads old pre-reset buckets with SAME Reset.
	later := bjtTime(2026, 12, 25, 10, 5, 0)
	srv.Now = func() time.Time { return later }
	saveWin(members[1], later.UnixMilli(), Window{
		Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: later.UnixMilli(), Reset: resetMS, Used: testFloatPtr(2.1),
		Last: bjtTime(2026, 12, 25, 1, 54, 12).UnixMilli(), AtRead: 164.2019, Buckets: []UsageBucket{m1Pre},
		Amount: Amount{Input: 100.0, Output: 50.0, Cache: 14.2019},
	})
	rep3, err := srv.report(srv.groups["Ultra-095"], later)
	if err != nil {
		t.Fatal(err)
	}
	for i := range rep3.Pools {
		if rep3.Pools[i].Name == "Gemini" {
			srv.enrichMemberMetrics("Ultra-095", &rep3.Pools[i])
			if math.Abs(rep3.Pools[i].Total.USD()-8.2166) > 0.02 {
				t.Fatalf("pre-reset buckets bounced back! totalUSD=%.4f", rep3.Pools[i].Total.USD())
			}
		}
	}

	// Verify smooth convergence across cleanUsed regimes:
	// 1) At cleanUsed=4.0% (>= 3.0%): ALREADY 100% pure live single-pool estimate (no blend, no prior_cycle!).
	convTime := bjtTime(2026, 12, 25, 13, 0, 0)
	srv.Now = func() time.Time { return convTime }
	ownerConv := UsageBucket{At: bjtTime(2026, 12, 25, 12, 0, 0).Unix(), Input: 40.0, Output: 31.7834, Cache: 0}
	saveWin(members[0], convTime.UnixMilli(), Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: convTime.UnixMilli(), Reset: resetMS, Used: testFloatPtr(4.0),
		Last: convTime.UnixMilli() - 1000, AtRead: 706.9845, Buckets: []UsageBucket{ownerPre, ownerPost, ownerConv},
		Amount: Amount{
			Input: 442.5, Output: 233.0385, Cache: 31.446,
			Models: []ModelAmount{{Model: "gemini-4-neon", Amount: Amount{Input: 442.5, Output: 233.0385, Cache: 31.446}}},
		},
	})
	saveWin(members[1], convTime.UnixMilli(), Window{
		Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: convTime.UnixMilli(), Reset: resetMS, Used: testFloatPtr(4.0),
		Last: bjtTime(2026, 12, 25, 1, 54, 12).UnixMilli(), AtRead: 164.2019, Buckets: []UsageBucket{m1Pre},
		Amount: Amount{Input: 100.0, Output: 50.0, Cache: 14.2019},
	})
	saveWin(members[2], convTime.UnixMilli(), Window{
		Pool: "Gemini", Codes: []string{"3333333333333333"}, Read: convTime.UnixMilli(), Reset: resetMS, Used: testFloatPtr(4.0),
		Last: postTime - 1000, AtRead: 134.3439, Buckets: []UsageBucket{m2Pre, m2Post},
		Amount: Amount{Input: 82.0, Output: 41.5, Cache: 10.8439},
	})
	saveWin(members[3], convTime.UnixMilli(), Window{
		Pool: "Gemini", Codes: []string{"4444444444444444"}, Read: convTime.UnixMilli(), Reset: resetMS, Used: testFloatPtr(4.0),
		Last: bjtTime(2026, 12, 25, 5, 42, 59).UnixMilli(), AtRead: 138.3507, Buckets: []UsageBucket{m3Pre},
		Amount: Amount{Input: 90.0, Output: 40.0, Cache: 8.3507},
	})
	repConv, err := srv.report(srv.groups["Ultra-095"], convTime)
	if err != nil {
		t.Fatal(err)
	}
	for i := range repConv.Pools {
		if repConv.Pools[i].Name == "Gemini" {
			p := &repConv.Pools[i]
			srv.enrichMemberMetrics("Ultra-095", p)
			// Post-reset total = 4.2551 + 71.7834 + 3.9615 = 80.0 at 4.0% -> 100% live = $2,000.00.
			wantLive := roundMoney2(p.Total.USD() / 0.04)
			if math.Abs(p.SinglePoolEstimate-wantLive) > 2.0 {
				t.Fatalf("at 4.0%% cleanUsed expected 100%% live singlePoolEstimate=%.2f, got %.2f", wantLive, p.SinglePoolEstimate)
			}
			if p.EstimateBasis == EstimateBasisPriorCycle {
				t.Fatalf("at 4.0%% cleanUsed EstimateBasis must be live, got %q", p.EstimateBasis)
			}
			if strings.Contains(p.EstimateNote, earlyResetNoteLow) || strings.Contains(p.EstimateNote, earlyResetNoteBlend) || strings.Contains(p.EstimateNote, "样本积累中") {
				t.Fatalf("at 4.0%% cleanUsed should have converged cleanly: %q", p.EstimateNote)
			}
			// Verify post-reset owner models were derived (NOT empty!).
			for _, m := range p.Members {
				if m.Name == members[0] && (len(m.Models) == 0 || m.Models[0].Model != "gemini-4-neon") {
					t.Fatalf("expected derived post-reset models on owner, got %+v", m.Models)
				}
			}
		}
	}

	// 2) At cleanUsed=25%: stays 100% live single-pool estimate.
	muchLater := bjtTime(2026, 12, 25, 16, 0, 0)
	srv.Now = func() time.Time { return muchLater }
	ownerMore := UsageBucket{At: bjtTime(2026, 12, 25, 15, 0, 0).Unix(), Input: 270.0, Output: 150.0, Cache: 0}
	saveWin(members[0], muchLater.UnixMilli(), Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: muchLater.UnixMilli(), Reset: resetMS, Used: testFloatPtr(25.0),
		Last: muchLater.UnixMilli() - 1000, AtRead: 1126.9845, Buckets: []UsageBucket{ownerPre, ownerPost, ownerConv, ownerMore},
		Amount: Amount{Input: 712.5, Output: 383.0385, Cache: 31.446},
	})
	saveWin(members[1], muchLater.UnixMilli(), Window{
		Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: muchLater.UnixMilli(), Reset: resetMS, Used: testFloatPtr(25.0),
		Last: bjtTime(2026, 12, 25, 1, 54, 12).UnixMilli(), AtRead: 164.2019, Buckets: []UsageBucket{m1Pre},
		Amount: Amount{Input: 100.0, Output: 50.0, Cache: 14.2019},
	})
	saveWin(members[2], muchLater.UnixMilli(), Window{
		Pool: "Gemini", Codes: []string{"3333333333333333"}, Read: muchLater.UnixMilli(), Reset: resetMS, Used: testFloatPtr(25.0),
		Last: postTime - 1000, AtRead: 134.3439, Buckets: []UsageBucket{m2Pre, m2Post},
		Amount: Amount{Input: 82.0, Output: 41.5, Cache: 10.8439},
	})
	saveWin(members[3], muchLater.UnixMilli(), Window{
		Pool: "Gemini", Codes: []string{"4444444444444444"}, Read: muchLater.UnixMilli(), Reset: resetMS, Used: testFloatPtr(25.0),
		Last: bjtTime(2026, 12, 25, 5, 42, 59).UnixMilli(), AtRead: 138.3507, Buckets: []UsageBucket{m3Pre},
		Amount: Amount{Input: 90.0, Output: 40.0, Cache: 8.3507},
	})
	rep4, err := srv.report(srv.groups["Ultra-095"], muchLater)
	if err != nil {
		t.Fatal(err)
	}
	for i := range rep4.Pools {
		if rep4.Pools[i].Name == "Gemini" {
			p := &rep4.Pools[i]
			srv.enrichMemberMetrics("Ultra-095", p)
			// Post-reset total = 500.0 at 25% -> live singlePool = $2,000.00.
			wantLive := roundMoney2(p.Total.USD() / 0.25)
			if math.Abs(p.SinglePoolEstimate-wantLive) > 2.0 {
				t.Fatalf("at 25%% cleanUsed expected live singlePoolEstimate=%.2f, got %.2f", wantLive, p.SinglePoolEstimate)
			}
			if strings.Contains(p.EstimateNote, earlyResetNoteLow) || strings.Contains(p.EstimateNote, earlyResetNoteBlend) {
				t.Fatalf("at 25%% cleanUsed should have converged cleanly: %q", p.EstimateNote)
			}
			if math.Abs(p.CycleEstimate-(p.ArchivedPreResetUSD+p.SinglePoolEstimate)) > 0.05 {
				t.Fatalf("CycleEstimate=%.2f != archived %.2f + single %.2f", p.CycleEstimate, p.ArchivedPreResetUSD, p.SinglePoolEstimate)
			}
		}
	}
}

func TestEarlyResetOverlapObservationsNoFakeHighBiasAndActiveReserveAnchor(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	resetTime := bjtTime(2026, 12, 27, 17, 37, 26)
	resetMS := resetTime.UnixMilli()
	sessReset := bjtTime(2026, 12, 25, 10, 31, 27).UnixMilli()
	now := bjtTime(2026, 12, 25, 10, 31, 24)
	env := &agentTestEnv{t: t, dir: dir, manager: manager}
	env.clock.Store(now.UnixMilli())

	adminPost := func(body any) AdminResult {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:50002"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("admin %d %s", rec.Code, rec.Body.String())
		}
		var out AdminResult
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	adminPost(map[string]any{"action": "create", "name": "Ultra-095", "revision": 0})
	adminPost(map[string]any{"action": "family-owner", "name": "Ultra-095", "ownerEmail": "owner095@example.invalid", "revision": 1})
	adminPost(map[string]any{"action": "capacity", "name": "Ultra-095", "pool": "Gemini", "capacityX": 20, "revision": 2})
	adminPost(map[string]any{
		"action": "add", "email": "owner095@example.invalid", "alias": "主号", "source": "direct", "intent": "renew", "revision": 3,
		"term": map[string]any{"start": "2026-12-20", "end": "2027-01-20", "fen": 0, "product": "Ultra"},
	})
	adminPost(map[string]any{
		"action": "add", "email": "ldd@example.invalid", "alias": "LDD", "source": "direct", "intent": "renew", "revision": 4, "quotaLimitX": 5.0,
		"term": map[string]any{"start": "2026-12-20", "end": "2027-01-20", "fen": 10000, "product": "Ultra"},
	})
	adminPost(map[string]any{
		"action": "add", "email": "xianren@example.invalid", "alias": "仙人", "source": "direct", "intent": "renew", "revision": 5, "quotaLimitX": 3.0,
		"term": map[string]any{"start": "2026-12-20", "end": "2027-01-20", "fen": 10000, "product": "Ultra"},
	})
	adminPost(map[string]any{
		"action": "add", "email": "cxli@example.invalid", "alias": "似醉非醒", "source": "direct", "intent": "renew", "revision": 6, "quotaLimitX": 3.0,
		"term": map[string]any{"start": "2026-12-20", "end": "2027-01-20", "fen": 10000, "product": "Ultra"},
	})
	env.bindClock()

	// Pre-reset uploads (total = $1,063.88 at 47.954% => steady single-pool baseline = $2,218.54).
	preAt := bjtTime(2026, 12, 25, 7, 24, 47).UnixMilli()
	ownerPre := UsageBucket{At: bjtTime(2026, 12, 25, 6, 30, 0).Unix(), Input: 400, Output: 200, Cache: 30.95}
	lddPre := UsageBucket{At: bjtTime(2026, 12, 25, 6, 0, 0).Unix(), Input: 80, Output: 40, Cache: 10.38}
	xrPre := UsageBucket{At: bjtTime(2026, 12, 25, 1, 30, 0).Unix(), Input: 100, Output: 50, Cache: 14.20}
	cxPre := UsageBucket{At: bjtTime(2026, 12, 25, 5, 30, 0).Unix(), Input: 90, Output: 40, Cache: 8.35}
	saveAs := func(email string, at int64, w Window) {
		t.Helper()
		if err := manager.service.save(grant{group: manager.service.groups["Ultra-095"], writer: email}, Snapshot{
			Basis: Basis, At: at, Windows: []Window{w},
		}, resetMS-weekMS); err != nil {
			t.Fatalf("save %s failed: %v", email, err)
		}
	}

	saveAs("owner095@example.invalid", preAt, Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: preAt, Reset: resetMS, Used: testFloatPtr(47.954),
		Last: preAt - 1000, AtRead: 630.95, Buckets: []UsageBucket{ownerPre},
		Amount: Amount{Input: 400, Output: 200, Cache: 30.95, Overlap: true, Incomplete: true, Models: []ModelAmount{
			{Model: "gemini-4-neon", Amount: Amount{Input: 300, Output: 150, Cache: 20}},
			{Model: "gemini-4-helium", Amount: Amount{Input: 100, Output: 50, Cache: 10.95}},
		}},
	})
	saveAs("ldd@example.invalid", preAt, Window{
		Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: preAt, Reset: resetMS, Used: testFloatPtr(47.954),
		Last: preAt - 1000, AtRead: 130.38, Buckets: []UsageBucket{lddPre},
		Amount: Amount{Input: 80, Output: 40, Cache: 10.38, Models: []ModelAmount{
			{Model: "gemini-4-carbon", Amount: Amount{Input: 80, Output: 40, Cache: 10.38}},
		}},
	})
	saveAs("xianren@example.invalid", preAt, Window{
		Pool: "Gemini", Codes: []string{"3333333333333333"}, Read: preAt, Reset: resetMS, Used: testFloatPtr(47.954),
		Last: preAt - 1000, AtRead: 164.20, Buckets: []UsageBucket{xrPre},
		Amount: Amount{Input: 100, Output: 50, Cache: 14.20},
	})
	saveAs("cxli@example.invalid", preAt, Window{
		Pool: "Gemini", Codes: []string{"4444444444444444"}, Read: preAt, Reset: resetMS, Used: testFloatPtr(47.954),
		Last: preAt - 1000, AtRead: 138.35, Buckets: []UsageBucket{cxPre},
		Amount: Amount{Input: 90, Output: 40, Cache: 8.35},
	})

	// Official quota timeline matching live 12-25 07:24 -> 10:31 (5.3052% with ~3% open reservations => cleanUsed ~2.31%).
	writeOfficialSamples(t, dir, "Ultra-095", "Gemini", []officialQuotaSample{
		{Pool: "Gemini", Reset: resetMS, Read: preAt, Used: 47.9540, SessionUsed: testFloatPtr(0.4102), SessionReset: sessReset},
		{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 7, 43, 46).UnixMilli(), Used: 0.0, SessionUsed: testFloatPtr(0.0), SessionReset: sessReset},
		{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 9, 14, 0).UnixMilli(), Used: 1.9512, SessionUsed: testFloatPtr(2.3583), SessionReset: sessReset},
		{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 9, 51, 59).UnixMilli(), Used: 2.0479, SessionUsed: testFloatPtr(2.7451), SessionReset: sessReset},
		{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 10, 8, 11).UnixMilli(), Used: 3.8317, SessionUsed: testFloatPtr(7.0486), SessionReset: sessReset},
		{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 10, 26, 20).UnixMilli(), Used: 4.8965, SessionUsed: testFloatPtr(11.8481), SessionReset: sessReset},
		{Pool: "Gemini", Reset: resetMS, Read: now.UnixMilli(), Used: 5.3052, SessionUsed: testFloatPtr(13.0351), SessionReset: sessReset},
	})

	// Post-reset uploads: owner095 has Overlap:true ($16.51), LDD has $6.39 across multiple reads.
	ownerPost1 := UsageBucket{At: bjtTime(2026, 12, 25, 9, 30, 0).Unix(), Input: 6.0, Output: 3.0, Cache: 0.5}
	ownerPost2 := UsageBucket{At: bjtTime(2026, 12, 25, 10, 0, 0).Unix(), Input: 4.5, Output: 2.01, Cache: 0.5}
	lddPost1 := UsageBucket{At: bjtTime(2026, 12, 25, 9, 0, 0).Unix(), Input: 2.5, Output: 1.5, Cache: 0.46}
	lddPost2 := UsageBucket{At: bjtTime(2026, 12, 25, 10, 0, 0).Unix(), Input: 1.0, Output: 0.73, Cache: 0.20}

	saveAs("owner095@example.invalid", bjtTime(2026, 12, 25, 10, 29, 0).UnixMilli(), Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: bjtTime(2026, 12, 25, 10, 10, 14).UnixMilli(), Reset: resetMS, Used: testFloatPtr(3.84),
		Last: bjtTime(2026, 12, 25, 10, 28, 0).UnixMilli(), AtRead: 647.46, Buckets: []UsageBucket{ownerPre, ownerPost1, ownerPost2},
		Amount: Amount{Input: 410.5, Output: 205.01, Cache: 31.95, Overlap: true, Incomplete: true, Models: []ModelAmount{
			{Model: "gemini-4-neon", Amount: Amount{Input: 308.0, Output: 154.01, Cache: 20.5}},
			{Model: "gemini-4-helium", Amount: Amount{Input: 102.5, Output: 51.0, Cache: 11.45}},
		}},
	})
	for _, step := range []struct {
		at   time.Time
		used float64
		add  float64
	}{
		{bjtTime(2026, 12, 25, 10, 8, 11), 3.8317, 4.46},
		{bjtTime(2026, 12, 25, 10, 17, 3), 4.6067, 5.57},
		{bjtTime(2026, 12, 25, 10, 27, 21), 5.3052, 6.39},
	} {
		b2In := max(0.0, step.add-4.46)
		bkts := []UsageBucket{lddPre, lddPost1}
		if b2In > 0 {
			bkts = append(bkts, UsageBucket{At: lddPost2.At, Input: b2In})
		}
		saveAs("ldd@example.invalid", step.at.UnixMilli()+5000, Window{
			Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: step.at.UnixMilli(), Reset: resetMS, Used: testFloatPtr(step.used),
			Last: step.at.UnixMilli(), AtRead: 130.38 + step.add, Buckets: bkts,
			Amount: Amount{Input: 82.5 + b2In, Output: 41.5, Cache: 10.84, Models: []ModelAmount{
				{Model: "gemini-4-carbon", Amount: Amount{Input: 82.5 + b2In, Output: 41.5, Cache: 10.84}},
			}},
		})
	}

	// Query /v1/agent/families/Ultra-095 and verify all 4 invariants!
	rwFam, famResp := env.do(http.MethodGet, "/v1/agent/families/Ultra-095", nil, nil, true)
	if rwFam.Code != 200 {
		t.Fatalf("agent family get failed: %d %v", rwFam.Code, famResp)
	}
	famData := famResp["data"].(map[string]any)["family"].(map[string]any)
	gemMap := famData["pools"].([]any)[0].(map[string]any)

	// 1) At rawUsed=5.3052% with ~3% open reservations (cleanUsed=~2.3052%),
	// singlePoolEstimate MUST be in the 1%->3% smooth blend (strictly between live ~$993 and prior $2,218.54),
	// NOT 100% locked to $2,218.54 and NOT prior_cycle; cycleEstimate == archived + singlePoolEstimate.
	singleEst := gemMap["singlePoolEstimate"].(float64)
	cycleEst := gemMap["cycleEstimate"].(float64)
	if singleEst >= 2100.0 || singleEst <= 1100.0 {
		t.Fatalf("singlePoolEstimate=%.2f, want 1%%->3%% blend strictly between live (~$993) and prior ($2218.54) at cleanUsed=2.31%%", singleEst)
	}
	if basis, _ := gemMap["estimateBasis"].(string); basis == EstimateBasisPriorCycle {
		t.Fatalf("at cleanUsed=2.31%% estimateBasis must not be prior_cycle, got %q", basis)
	}
	if note, _ := gemMap["estimateNote"].(string); !strings.Contains(note, earlyResetNoteBlend) || strings.Contains(note, "样本积累中") {
		t.Fatalf("at cleanUsed=2.31%% expected blend note without 样本积累中, got %q", note)
	}
	if math.Abs(cycleEst-(1063.88+singleEst)) > 1.0 {
		t.Fatalf("cycleEstimate=%.2f, want archived+single ~%.2f", cycleEst, 1063.88+singleEst)
	}

	// 2) estimateBias MUST NOT be "high" and estimateNote MUST NOT say "明显偏高".
	if bias, _ := gemMap["estimateBias"].(string); bias == EstimateBiasHigh {
		t.Fatalf("estimateBias=%q (note=%q), must NEVER be high when live estimate is below steady baseline", bias, gemMap["estimateNote"])
	}
	if note, _ := gemMap["estimateNote"].(string); strings.Contains(note, "明显偏高") || strings.Contains(note, "异常偏高") {
		t.Fatalf("estimateNote falsely says high: %q", note)
	}

	// 3) audit.signals MUST NOT emit false estimate_anomaly ("异常偏高 +257%").
	if auditMap, ok := gemMap["audit"].(map[string]any); ok {
		if sigs, ok := auditMap["signals"].([]any); ok {
			for _, rawSig := range sigs {
				sig := rawSig.(map[string]any)
				if sig["kind"] == "estimate_anomaly" {
					t.Fatalf("unexpected false estimate_anomaly signal: %+v", sig)
				}
			}
		}
	}

	// 4) observations[].usd MUST reflect full-group post-reset spend (~$22.90), NOT LDD-only $6.39!
	obsList := gemMap["observations"].([]any)
	if len(obsList) == 0 {
		t.Fatalf("expected non-empty post-reset observations")
	}
	lastObs := obsList[len(obsList)-1].(map[string]any)
	lastObsUSD, _ := lastObs["usd"].(float64)
	if lastObsUSD < 20.0 {
		t.Fatalf("last observation usd=%.2f missed owner095 ($16.51); want full-group ~$22.90", lastObsUSD)
	}

	// 5) Full natural-cycle observations & usage timeline MUST be preserved.
	cycleObs, _ := gemMap["cycleObservations"].([]any)
	cycleTL, _ := gemMap["cycleUsageTimeline"].([]any)
	if len(cycleObs) < 5 || len(cycleTL) < 3 {
		t.Fatalf("expected full natural-cycle observations (%d) and timeline (%d) preserved", len(cycleObs), len(cycleTL))
	}

	// 6) Even at high cleanUsed (>= 25%), an UNDER-estimate (below pre-reset steady baseline $2,218)
	// MUST NEVER be misclassified as EstimateBiasHigh / "明显偏高".
	lowLate := bjtTime(2026, 12, 26, 12, 0, 0)
	env.clock.Store(lowLate.UnixMilli())
	writeOfficialSamples(t, dir, "Ultra-095", "Gemini", []officialQuotaSample{
		{Pool: "Gemini", Reset: resetMS, Read: lowLate.UnixMilli(), Used: 26.0, SessionUsed: testFloatPtr(0.0), SessionReset: lowLate.UnixMilli() + 5*3600*1000},
	})
	ownerLow := UsageBucket{At: bjtTime(2026, 12, 26, 11, 0, 0).Unix(), Input: 200.0, Output: 140.0, Cache: 27.1}
	saveAs("owner095@example.invalid", lowLate.UnixMilli(), Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: lowLate.UnixMilli(), Reset: resetMS, Used: testFloatPtr(26.0),
		Last: lowLate.UnixMilli() - 1000, AtRead: 647.46 + 367.1, Buckets: []UsageBucket{ownerPre, ownerPost1, ownerPost2, ownerLow},
		Amount: Amount{Input: 610.5, Output: 345.01, Cache: 59.05, Overlap: true, Incomplete: true},
	})
	rwLate, lateResp := env.do(http.MethodGet, "/v1/agent/families/Ultra-095", nil, nil, true)
	if rwLate.Code != 200 {
		t.Fatalf("late agent family get failed: %d %v", rwLate.Code, lateResp)
	}
	lateGem := lateResp["data"].(map[string]any)["family"].(map[string]any)["pools"].([]any)[0].(map[string]any)
	// Post-reset USD = ~$390 at 26% => live singlePool = ~$1,500 (< $2,218 baseline).
	if lateSingle := lateGem["singlePoolEstimate"].(float64); lateSingle > 1700 || lateSingle < 1300 {
		t.Fatalf("late singlePoolEstimate=%.2f, want ~$1500", lateSingle)
	}
	if lateBias, _ := lateGem["estimateBias"].(string); lateBias == EstimateBiasHigh {
		t.Fatalf("under-estimate ($1500 vs $2218) must NEVER have estimateBias=high (note=%q)", lateGem["estimateNote"])
	}
	if lateNote, _ := lateGem["estimateNote"].(string); strings.Contains(lateNote, "明显偏高") || strings.Contains(lateNote, "异常偏高") {
		t.Fatalf("under-estimate note must NEVER say high: %q", lateNote)
	}
}

func TestEarlyResetIgnoresSmallDropsAndMultipleResetsAndNaturalRollover(t *testing.T) {
	dir := t.TempDir()
	resetMS := bjtTime(2026, 12, 27, 17, 37, 26).UnixMilli()
	nextResetMS := bjtTime(2027, 1, 3, 17, 37, 26).UnixMilli()

	// Normal reserve refund (45.85% -> 42.01%) must NOT trigger early reset.
	writeOfficialSamples(t, dir, "Refund-Group", "Gemini", []officialQuotaSample{
		{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 6, 0, 0).UnixMilli(), Used: 45.85},
		{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 6, 30, 0).UnixMilli(), Used: 42.01},
	})
	if evs := detectOfficialEarlyResets(dir, "Refund-Group", "Gemini", resetMS, 0); len(evs) != 0 {
		t.Fatalf("reserve refund falsely triggered early reset: %+v", evs)
	}

	// Small Pro-177 style drop (0.47% -> 0%) must NOT trigger early reset.
	writeOfficialSamples(t, dir, "Pro-177", "Gemini", []officialQuotaSample{
		{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 7, 2, 42).UnixMilli(), Used: 0.4675},
		{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 8, 2, 40).UnixMilli(), Used: 0.0},
	})
	if evs := detectOfficialEarlyResets(dir, "Pro-177", "Gemini", resetMS, 0); len(evs) != 0 {
		t.Fatalf("Pro-177 small drop falsely triggered early reset: %+v", evs)
	}

	// Multiple early resets in the same natural Reset accumulate archived USD.
	cfg := []group{{
		Name:    "Multi-Reset",
		Owner:   "o@example.invalid",
		Viewers: []string{digest(strings.Repeat("v", 64))},
		Members: []memberSpec{{Name: "o@example.invalid", Alias: "主号"}},
	}}
	cfgBytes, _ := json.Marshal(cfg)
	srv, err := NewServer(cfgBytes, dir)
	if err != nil {
		t.Fatal(err)
	}
	b1 := UsageBucket{At: bjtTime(2026, 12, 24, 10, 0, 0).Unix(), Input: 100, Output: 50}
	b2 := UsageBucket{At: bjtTime(2026, 12, 25, 10, 0, 0).Unix(), Input: 200, Output: 50}
	b3 := UsageBucket{At: bjtTime(2026, 12, 26, 10, 0, 0).Unix(), Input: 20, Output: 5}
	t1 := bjtTime(2026, 12, 24, 12, 0, 0).UnixMilli()
	t2 := bjtTime(2026, 12, 25, 12, 0, 0).UnixMilli()
	t3 := bjtTime(2026, 12, 26, 12, 0, 0).UnixMilli()
	_ = srv.save(grant{group: &cfg[0], writer: "o@example.invalid"}, Snapshot{
		Basis: Basis, At: t3, Windows: []Window{{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: t3, Reset: resetMS, Used: testFloatPtr(1.0),
			Last: t3 - 1000, AtRead: 425, Buckets: []UsageBucket{b1, b2, b3}, Amount: Amount{Input: 320, Output: 105},
		}},
	}, resetMS-weekMS)
	writeOfficialSamples(t, dir, "Multi-Reset", "Gemini", []officialQuotaSample{
		{Pool: "Gemini", Reset: resetMS, Read: t1, Used: 20.0},
		{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 24, 12, 40, 0).UnixMilli(), Used: 0.0},
		{Pool: "Gemini", Reset: resetMS, Read: t2, Used: 25.0},
		{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 12, 40, 0).UnixMilli(), Used: 0.0},
		{Pool: "Gemini", Reset: resetMS, Read: t3, Used: 1.0},
	})
	rep, err := srv.report(srv.groups["Multi-Reset"], bjtTime(2026, 12, 26, 12, 5, 0))
	if err != nil {
		t.Fatal(err)
	}
	p := &rep.Pools[0]
	srv.enrichMemberMetrics("Multi-Reset", p)
	if p.EarlyResetCount != 2 {
		t.Fatalf("EarlyResetCount=%d, want 2", p.EarlyResetCount)
	}
	if math.Abs(p.ArchivedPreResetUSD-400.0) > 0.05 {
		t.Fatalf("ArchivedPreResetUSD=%.2f, want 400.00 (150+250)", p.ArchivedPreResetUSD)
	}
	if math.Abs(p.SinglePoolEstimate-1000.0) > 1.0 || math.Abs(p.CycleEstimate-1400.0) > 1.0 {
		t.Fatalf("got single=%.2f cycle=%.2f, want 1000 / 1400", p.SinglePoolEstimate, p.CycleEstimate)
	}

	// Natural reset advances to next week: clears CycleFloorMS and ArchivedPreResetUSD.
	natTime := bjtTime(2026, 12, 27, 18, 0, 0).UnixMilli()
	srv.Now = func() time.Time { return time.UnixMilli(natTime) }
	_ = srv.save(grant{group: &cfg[0], writer: "o@example.invalid"}, Snapshot{
		Basis: Basis, At: natTime, Windows: []Window{{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: natTime, Reset: nextResetMS, Used: testFloatPtr(10.0),
			Last: natTime - 1000, AtRead: 120, Amount: Amount{Input: 100, Output: 20},
		}},
	}, nextResetMS-weekMS)
	repNat, err := srv.report(srv.groups["Multi-Reset"], time.UnixMilli(natTime))
	if err != nil {
		t.Fatal(err)
	}
	pn := &repNat.Pools[0]
	srv.enrichMemberMetrics("Multi-Reset", pn)
	if pn.EarlyResetCount != 0 || pn.ArchivedPreResetUSD != 0 || pn.CycleEstimate != 0 || pn.SinglePoolEstimate != 0 {
		t.Fatalf("natural reset did not clear early-reset state: %+v", pn)
	}
	if math.Abs(pn.Estimate-1200.0) > 1.0 {
		t.Fatalf("natural reset estimate=%.2f, want 1200.00", pn.Estimate)
	}
}

func TestCycleOnlyQuotaLimitOverrideAndStrictMemberDecode(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	resetTime := bjtTime(2026, 12, 27, 17, 37, 26)
	now := bjtTime(2026, 12, 25, 10, 0, 0)
	env := &agentTestEnv{t: t, dir: dir, manager: manager}
	env.clock.Store(now.UnixMilli())

	// Create family, add customer with base monthly limit 3x.
	adminPost := func(body any) AdminResult {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("admin %d %s", rec.Code, rec.Body.String())
		}
		var out AdminResult
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	adminPost(map[string]any{"action": "create", "name": "Ultra-095", "revision": 0})
	adminPost(map[string]any{"action": "capacity", "name": "Ultra-095", "pool": "Gemini", "capacityX": 20, "revision": 1})
	adminPost(map[string]any{
		"action": "add", "email": "cust@example.invalid", "source": "direct", "intent": "renew",
		"revision": 2, "quotaLimitX": 3.0,
		"term": map[string]any{"start": "2026-12-20", "end": "2027-01-20", "fen": 10000, "product": "Ultra"},
	})
	env.bindClock()

	// Seed pre-reset + early reset + post-reset data.
	bPre := UsageBucket{At: bjtTime(2026, 12, 25, 6, 0, 0).Unix(), Input: 400, Output: 0}
	bPost := UsageBucket{At: bjtTime(2026, 12, 25, 9, 0, 0).Unix(), Input: 20, Output: 0}
	_ = manager.service.save(grant{group: manager.service.groups["Ultra-095"], writer: "cust@example.invalid"}, Snapshot{
		Basis: Basis, At: now.UnixMilli(), Windows: []Window{{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: now.UnixMilli(), Reset: resetTime.UnixMilli(), Used: testFloatPtr(2.0),
			Last: now.UnixMilli() - 1000, AtRead: 420, Buckets: []UsageBucket{bPre, bPost}, Amount: Amount{Input: 420},
		}},
	}, resetTime.Add(-7*24*time.Hour).UnixMilli())
	writeOfficialSamples(t, dir, "Ultra-095", "Gemini", []officialQuotaSample{
		{Pool: "Gemini", Reset: resetTime.UnixMilli(), Read: bjtTime(2026, 12, 25, 7, 20, 0).UnixMilli(), Used: 20.0},
		{Pool: "Gemini", Reset: resetTime.UnixMilli(), Read: bjtTime(2026, 12, 25, 7, 40, 0).UnixMilli(), Used: 0.0},
		{Pool: "Gemini", Reset: resetTime.UnixMilli(), Read: now.UnixMilli(), Used: 2.0},
	})

	// Set cycle-only override to 1.5x via Agent API without overwriting base 3.0x.
	rw, resp := env.do(http.MethodPost, "/v1/agent/customers/1/limit", map[string]any{
		"quotaLimitX": 1.5,
		"cycleOnly":   true,
	}, nil, true)
	if rw.Code != 200 {
		t.Fatalf("agent set cycleOnly limit failed: %d %v", rw.Code, resp)
	}
	lim := resp["data"].(map[string]any)["limit"].(map[string]any)
	if lim["quotaLimitX"].(float64) != 3.0 || lim["cycleQuotaLimitX"].(float64) != 1.5 {
		t.Fatalf("unexpected limit payload: %+v", lim)
	}

	// Verify /v1/agent/families/Ultra-095 shows early reset & masked archived members.
	rwFam, famResp := env.do(http.MethodGet, "/v1/agent/families/Ultra-095", nil, nil, true)
	if rwFam.Code != 200 {
		t.Fatalf("agent family get failed: %d %v", rwFam.Code, famResp)
	}
	famData := famResp["data"].(map[string]any)["family"].(map[string]any)
	gemMap := famData["pools"].([]any)[0].(map[string]any)
	if gemMap["earlyResetCount"].(float64) != 1 {
		t.Fatalf("agent pool missing earlyResetCount: %+v", gemMap)
	}
	histList := gemMap["history"].([]any)
	if len(histList) != 1 || histList[0].(map[string]any)["reason"] != earlyResetReason {
		t.Fatalf("agent pool history missing early_reset: %+v", histList)
	}

	// Verify memberReport (agy-usage 0.4.18) strict DisallowUnknownFields decode and effective limit=1.5x.
	access := grant{group: manager.service.groups["Ultra-095"], writer: "cust@example.invalid"}
	mRep, _, err := manager.service.memberReportWithRecords(access, now, false, true, true, true, false, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	rawMember, err := json.Marshal(mRep)
	if err != nil {
		t.Fatal(err)
	}
	type strictMemberPool struct {
		Name             string             `json:"name"`
		Start            int64              `json:"start,omitempty"`
		Used             *float64           `json:"used,omitempty"`
		SessionUsed      *float64           `json:"sessionUsed,omitempty"`
		SessionReset     int64              `json:"sessionReset,omitempty"`
		Read             int64              `json:"read"`
		Reset            int64              `json:"reset"`
		CapacityX        float64            `json:"capacityX,omitempty"`
		Estimate         float64            `json:"estimate,omitempty"`
		EstimateBasis    string             `json:"estimateBasis,omitempty"`
		EstimateBias     string             `json:"estimateBias,omitempty"`
		EstimateNote     string             `json:"estimateNote,omitempty"`
		AtRead           float64            `json:"atRead,omitempty"`
		QuotaSource      string             `json:"quotaSource,omitempty"`
		QuotaReadAt      int64              `json:"quotaReadAt,omitempty"`
		LastUsageAt      int64              `json:"lastUsageAt,omitempty"`
		QuotaBehindUsage bool               `json:"quotaBehindUsage,omitempty"`
		QuotaLagSeconds  int64              `json:"quotaLagSeconds,omitempty"`
		Observations     []QuotaObservation `json:"observations,omitempty"`
		UsageTimeline    []MemberPoint      `json:"usageTimeline,omitempty"`
		Audit            *QuotaAudit        `json:"audit,omitempty"`
	}
	type strictMemberReport struct {
		Group         string                 `json:"group"`
		Now           int64                  `json:"now"`
		UploadAllowed bool                   `json:"uploadAllowed"`
		Pools         []strictMemberPool     `json:"pools"`
		Members       []memberRow            `json:"members"`
		Limits        map[string]memberLimit `json:"limits,omitempty"`
	}
	var decoded strictMemberReport
	dec := json.NewDecoder(bytes.NewReader(rawMember))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&decoded); err != nil {
		t.Fatalf("agy-usage 0.4.18 strict decode failed: %v\nbody=%s", err, string(rawMember))
	}
	if decoded.Members[0].QuotaLimitX != 1.5 {
		t.Fatalf("memberReport effective quotaLimitX=%v, want 1.5", decoded.Members[0].QuotaLimitX)
	}
	// Member-facing estimate MUST stay single-pool (at cleanUsed=2.0%, 50/50 blend of $2,000 prior and $1,000 live = $1,500),
	// while EstimateNote carries archived pre-reset $400.00 + combined total ($1,900).
	if math.Abs(decoded.Pools[0].Estimate-1500.0) > 1.0 {
		t.Fatalf("memberPool.Estimate=%.2f, want single-pool blended 1500.00", decoded.Pools[0].Estimate)
	}
	if !strings.Contains(decoded.Pools[0].EstimateNote, "重置前归档 $400.00") {
		t.Fatalf("memberPool.EstimateNote missing breakdown: %q", decoded.Pools[0].EstimateNote)
	}

	// Advance past CycleQuotaLimitUntil (natural reset): effective limit MUST revert to base 3.0x!
	nextReset := resetTime.Add(7 * 24 * time.Hour)
	effX, _, active, _ := effectiveMemberQuotaLimit(manager.service.groups["Ultra-095"].Members[0], nextReset.UnixMilli())
	if active || effX != 3.0 {
		t.Fatalf("after natural reset expected base 3.0x (active=false), got effX=%.2f active=%v", effX, active)
	}

	// Clear cycleOnly override keeps base 3.0x intact.
	rwClr, respClr := env.do(http.MethodPost, "/v1/agent/customers/1/limit", map[string]any{
		"clear":     true,
		"cycleOnly": true,
	}, nil, true)
	if rwClr.Code != 200 {
		t.Fatalf("clear cycleOnly failed: %d %v", rwClr.Code, respClr)
	}
	limClr := respClr["data"].(map[string]any)["limit"].(map[string]any)
	if limClr["quotaLimitX"].(float64) != 3.0 || limClr["cycleQuotaLimitX"].(float64) != 0 || limClr["cycleQuotaLimitUntil"].(float64) != 0 {
		t.Fatalf("expected base 3.0 preserved and cycleQuotaLimitX cleared, got %+v", limClr)
	}
}

func TestUpgradeTransitionLegacy0415FriendlyNotTampered(t *testing.T) {
	dir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetReleasePublicKey(hex.EncodeToString(pub))
	rel0415 := writeSignedReleaseFixture(t, dir, "0.4.15", []byte("official-agy-0.4.15-win"), priv)
	rel0418 := writeSignedReleaseFixture(t, dir, "0.4.18", []byte("official-agy-0.4.18-win"), priv)

	now := bjtTime(2026, 12, 25, 3, 3, 11)
	adminCall := func(body string) AdminResult {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("admin failed: %d %s", rec.Code, rec.Body.String())
		}
		var out AdminResult
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	adminCall(`{"action":"create","name":"Family-0415","revision":0}`)
	emails := []string{"p0415a@example.invalid", "p0415b@example.invalid", "fakehash@example.invalid", "bad0415sig@example.invalid", "latestnosig@example.invalid", "unsignedissue@example.invalid"}
	for i, em := range emails {
		adminCall(`{"action":"add","email":"` + em + `","source":"direct","intent":"renew","revision":` + strconvFormatInt(int64(1+i)) + `,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`)
	}
	manager.service.Now = func() time.Time { return now }

	redeem := func(email string, idx int) redemption {
		t.Helper()
		inv := adminCall(`{"action":"invite","email":"` + email + `","revision":7}`)
		proof := identityTag(inv.Invite[:64], email)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+proof)
		req.Header.Set(edgeProxyHeader, edgeMemberProxy)
		req.Header.Set("X-Real-IP", "198.51.100."+strconvFormatInt(int64(20+idx)))
		req.Header.Set("X-Forwarded-For", "198.51.100."+strconvFormatInt(int64(20+idx)))
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		var out redemption
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	postReq := func(path, token string, body any, hdrs map[string]string) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496"+path, bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(edgeProxyHeader, edgeMemberProxy)
		req.Header.Set("X-Real-IP", "198.51.100.88")
		req.Header.Set("X-Forwarded-For", "198.51.100.88")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		return rec
	}

	// 1. Official 0.4.15 with manifestOk=false (plugin root replaced by 0.4.18) -> 200 legacy, friendly message, 0 rejects.
	rA := redeem("p0415a@example.invalid", 1)
	okFalse := false
	hdr0415NoSig := map[string]string{hdrClientVersion: "0.4.15", hdrClientHash: rel0415.SHA256}
	if rec := postReq("/v1/policy", rA.Upload, clientHello{
		Client: "agy", Version: "0.4.15", State: "sent", BinaryHash: rel0415.SHA256,
		ManifestOK: &okFalse, ManifestIssues: []string{"manifest.json", "plugin.json", "agy-usage.exe"},
	}, hdr0415NoSig); rec.Code != 200 {
		t.Fatalf("0.4.15 policy transition got %d hdr=%q, want 200", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	// 2. Official 0.4.15 on /v1/check with empty manifest sig/hash -> 200 legacy;
	// /v1/usage -> 503 transitioning + Retry-After (NEVER 401/403, which would
	// trigger agy-usage 0.4.15-0.4.19 to wipe local membership credentials!).
	rB := redeem("p0415b@example.invalid", 2)
	if rec := postReq("/v1/check", rB.Upload, nil, hdr0415NoSig); rec.Code != 200 {
		t.Fatalf("0.4.15 check transition got %d hdr=%q, want 200", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := postReq("/v1/usage", rB.Upload, makeIntegrityTestSnapshot(now, rB.Permit), hdr0415NoSig); rec.Code != http.StatusServiceUnavailable || rec.Header().Get(hdrIntegrityResult) != "transitioning" || rec.Header().Get("Retry-After") != "5" {
		t.Fatalf("0.4.15 usage transition got %d hdr=%q retry-after=%q, want 503/transitioning/Retry-After=5", rec.Code, rec.Header().Get(hdrIntegrityResult), rec.Header().Get("Retry-After"))
	}

	// 2b. Verify writeIntegrityRejection invariant directly: 403 is ONLY emitted
	// for tampered status and MUST carry X-Magpie-Integrity: rejected; any other
	// disallowed verdict MUST emit 503 + transitioning + Retry-After.
	for _, tc := range []struct {
		name           string
		verdict        integrityVerdict
		wantCode       int
		wantHeader     string
		wantRetryAfter string
	}{
		{
			name:           "legacy-transitioning",
			verdict:        integrityVerdict{Allowed: false, Status: integrityStatusLegacy},
			wantCode:       http.StatusServiceUnavailable,
			wantHeader:     "transitioning",
			wantRetryAfter: "5",
		},
		{
			name:           "empty-status-transitioning",
			verdict:        integrityVerdict{Allowed: false, Status: ""},
			wantCode:       http.StatusServiceUnavailable,
			wantHeader:     "transitioning",
			wantRetryAfter: "5",
		},
		{
			name:       "tampered-rejected",
			verdict:    integrityVerdict{Allowed: false, Status: integrityStatusTampered},
			wantCode:   http.StatusForbidden,
			wantHeader: "rejected",
		},
	} {
		rec := httptest.NewRecorder()
		writeIntegrityRejection(rec, tc.verdict)
		if rec.Code != tc.wantCode || rec.Header().Get(hdrIntegrityResult) != tc.wantHeader || rec.Header().Get("Retry-After") != tc.wantRetryAfter {
			t.Fatalf("writeIntegrityRejection(%s) got code=%d hdr=%q retry-after=%q, want %d/%q/%q",
				tc.name, rec.Code, rec.Header().Get(hdrIntegrityResult), rec.Header().Get("Retry-After"),
				tc.wantCode, tc.wantHeader, tc.wantRetryAfter)
		}
		if rec.Code == http.StatusForbidden && (tc.verdict.Status != integrityStatusTampered || rec.Header().Get(hdrIntegrityResult) != "rejected") {
			t.Fatalf("writeIntegrityRejection(%s) violated 403/rejected invariant", tc.name)
		}
	}

	// 3. Hard security negatives: MUST still return 403 rejected + tampered.
	rFake := redeem("fakehash@example.invalid", 3)
	if rec := postReq("/v1/check", rFake.Upload, nil, map[string]string{hdrClientVersion: "0.4.15", hdrClientHash: strings.Repeat("e", 64)}); rec.Code != 403 || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("fake hash got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	rBadSig := redeem("bad0415sig@example.invalid", 4)
	if rec := postReq("/v1/check", rBadSig.Upload, nil, map[string]string{
		hdrClientVersion: "0.4.15", hdrClientHash: rel0415.SHA256,
		hdrClientManifestHash: "release:123", hdrClientManifestSig: strings.Repeat("b", 128),
	}); rec.Code != 403 || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("forged sig got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	rLatest := redeem("latestnosig@example.invalid", 5)
	if rec := postReq("/v1/check", rLatest.Upload, nil, map[string]string{hdrClientVersion: "0.4.18", hdrClientHash: rel0418.SHA256}); rec.Code != 403 || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("latest 0.4.18 missing sig got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	rUnsigned := redeem("unsignedissue@example.invalid", 6)
	if rec := postReq("/v1/policy", rUnsigned.Upload, clientHello{
		Client: "agy", Version: "0.4.15", State: "sent", BinaryHash: rel0415.SHA256,
		ManifestOK: &okFalse, ManifestIssues: []string{"unsigned-build"},
	}, hdr0415NoSig); rec.Code != 403 || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("unsigned-build issue got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}

	list := adminCall(`{"action":"list"}`)
	for _, em := range []string{"p0415a@example.invalid", "p0415b@example.invalid"} {
		c := list.Clients[em]
		if c.IntegrityStatus != integrityStatusLegacy || c.IntegrityRejectCount != 0 || !strings.Contains(c.IntegrityReason, "插件已自动升级至最新版 v0.4.18") {
			t.Fatalf("%s = %+v, want legacy/0 rejects/friendly upgrade message", em, c)
		}
	}
	for _, em := range []string{"fakehash@example.invalid", "bad0415sig@example.invalid", "latestnosig@example.invalid", "unsignedissue@example.invalid"} {
		c := list.Clients[em]
		if c.IntegrityStatus != integrityStatusTampered || c.IntegrityRejectCount < 1 {
			t.Fatalf("%s = %+v, want tampered with rejectCount>=1", em, c)
		}
	}
}

func TestUpgradeTransition0418To0419Returns503Not403(t *testing.T) {
	dir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetReleasePublicKey(hex.EncodeToString(pub))
	rel0418 := writeSignedReleaseFixture(t, dir, "0.4.18", []byte("official-agy-0.4.18-win"), priv)
	rel0419 := writeSignedReleaseFixture(t, dir, "0.4.19", []byte("official-agy-0.4.19-win"), priv)

	now := bjtTime(2026, 12, 25, 13, 2, 0)
	adminCall := func(body string) AdminResult {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:50002"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("admin failed: %d %s", rec.Code, rec.Body.String())
		}
		var out AdminResult
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	adminCall(`{"action":"create","name":"Family-0419","revision":0}`)
	adminCall(`{"action":"add","email":"upgrading0418@example.invalid","source":"direct","intent":"renew","revision":1,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`)
	adminCall(`{"action":"add","email":"latest0419nosig@example.invalid","source":"direct","intent":"renew","revision":2,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`)
	manager.service.Now = func() time.Time { return now }

	redeem := func(email string, idx int) redemption {
		t.Helper()
		inv := adminCall(`{"action":"invite","email":"` + email + `","revision":3}`)
		proof := identityTag(inv.Invite[:64], email)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
		req.RemoteAddr = "127.0.0.1:50002"
		req.Header.Set("Authorization", "Bearer "+proof)
		req.Header.Set(edgeProxyHeader, edgeMemberProxy)
		req.Header.Set("X-Real-IP", "198.51.100."+strconvFormatInt(int64(40+idx)))
		req.Header.Set("X-Forwarded-For", "198.51.100."+strconvFormatInt(int64(40+idx)))
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("redeem %s failed: %d", email, rec.Code)
		}
		var out redemption
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	postReq := func(path, token string, body any, hdrs map[string]string) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496"+path, bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:50002"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(edgeProxyHeader, edgeMemberProxy)
		req.Header.Set("X-Real-IP", "198.51.100.99")
		req.Header.Set("X-Forwarded-For", "198.51.100.99")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		return rec
	}

	// Running 0.4.18 process after InstallBundle replaced plugin root with 0.4.19
	// sends empty manifest sig/hash. It MUST receive 503 + transitioning + Retry-After
	// on /v1/usage (never 401/403) so the client preserves pending usage and credentials.
	rOld := redeem("upgrading0418@example.invalid", 1)
	okFalse := false
	hdr0418NoSig := map[string]string{hdrClientVersion: "0.4.18", hdrClientHash: rel0418.SHA256}
	if rec := postReq("/v1/policy", rOld.Upload, clientHello{
		Client: "agy", Version: "0.4.18", State: "sent", BinaryHash: rel0418.SHA256,
		ManifestOK: &okFalse, ManifestIssues: []string{"manifest.json", "plugin.json", "agy-usage.exe"},
	}, hdr0418NoSig); rec.Code != http.StatusOK {
		t.Fatalf("0.4.18->0.4.19 /v1/policy got %d hdr=%q, want 200", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := postReq("/v1/check", rOld.Upload, nil, hdr0418NoSig); rec.Code != http.StatusOK {
		t.Fatalf("0.4.18->0.4.19 /v1/check got %d hdr=%q, want 200", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	usageRec := postReq("/v1/usage", rOld.Upload, makeIntegrityTestSnapshot(now, rOld.Permit), hdr0418NoSig)
	if usageRec.Code == http.StatusUnauthorized || usageRec.Code == http.StatusForbidden {
		t.Fatalf("0.4.18->0.4.19 /v1/usage returned credential-wiping status %d (hdr=%q)", usageRec.Code, usageRec.Header().Get(hdrIntegrityResult))
	}
	if usageRec.Code != http.StatusServiceUnavailable || usageRec.Header().Get(hdrIntegrityResult) != "transitioning" || usageRec.Header().Get("Retry-After") != "5" {
		t.Fatalf("0.4.18->0.4.19 /v1/usage got %d hdr=%q retry-after=%q, want 503/transitioning/Retry-After=5",
			usageRec.Code, usageRec.Header().Get(hdrIntegrityResult), usageRec.Header().Get("Retry-After"))
	}

	// Latest 0.4.19 missing manifest signature MUST still return 403 + rejected on all 3 routes.
	rLatest := redeem("latest0419nosig@example.invalid", 2)
	hdr0419NoSig := map[string]string{hdrClientVersion: "0.4.19", hdrClientHash: rel0419.SHA256}
	for _, ep := range []struct {
		path string
		body any
	}{
		{"/v1/policy", clientHello{Client: "agy", Version: "0.4.19", State: "sent", BinaryHash: rel0419.SHA256}},
		{"/v1/check", nil},
		{"/v1/usage", makeIntegrityTestSnapshot(now, rLatest.Permit)},
	} {
		rec := postReq(ep.path, rLatest.Upload, ep.body, hdr0419NoSig)
		if rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
			t.Fatalf("latest 0.4.19 missing sig on %s got %d hdr=%q, want 403/rejected", ep.path, rec.Code, rec.Header().Get(hdrIntegrityResult))
		}
	}

	list := adminCall(`{"action":"list"}`)
	if c := list.Clients["upgrading0418@example.invalid"]; c.IntegrityStatus != integrityStatusLegacy || c.IntegrityRejectCount != 0 {
		t.Fatalf("upgrading0418 = %+v, want legacy with 0 rejects", c)
	}
	if c := list.Clients["latest0419nosig@example.invalid"]; c.IntegrityStatus != integrityStatusTampered || c.IntegrityRejectCount != 3 {
		t.Fatalf("latest0419nosig = %+v, want tampered with 3 rejects", c)
	}
}

func TestEarlyResetCrossEndpointInvariantsAndMultiDeviceModels(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	resetTime := bjtTime(2026, 12, 27, 17, 37, 26)
	resetMS := resetTime.UnixMilli()
	floorMS := bjtTime(2026, 12, 25, 7, 30, 0).UnixMilli()
	now := bjtTime(2026, 12, 25, 12, 0, 0)
	env := &agentTestEnv{t: t, dir: dir, manager: manager}
	env.clock.Store(now.UnixMilli())

	adminPost := func(body any) AdminResult {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:50009"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("admin %d %s", rec.Code, rec.Body.String())
		}
		var out AdminResult
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	adminPost(map[string]any{"action": "create", "name": "Test-Ultra", "revision": 0})
	adminPost(map[string]any{"action": "family-owner", "name": "Test-Ultra", "ownerEmail": "owner@example.invalid", "revision": 1})
	adminPost(map[string]any{"action": "capacity", "name": "Test-Ultra", "pool": "Gemini", "capacityX": 20, "revision": 2})
	adminPost(map[string]any{
		"action": "add", "email": "owner@example.invalid", "alias": "Owner", "source": "direct", "intent": "renew", "revision": 3,
		"term": map[string]any{"start": "2026-12-20", "end": "2027-01-20", "fen": 0, "product": "Ultra"},
	})
	adminPost(map[string]any{
		"action": "add", "email": "memberb@example.invalid", "alias": "MemberB", "source": "direct", "intent": "renew", "revision": 4, "quotaLimitX": 5.0,
		"term": map[string]any{"start": "2026-12-20", "end": "2027-01-20", "fen": 10000, "product": "Ultra"},
	})
	adminPost(map[string]any{
		"action": "add", "email": "zeropost@example.invalid", "alias": "ZeroPost", "source": "direct", "intent": "renew", "revision": 5, "quotaLimitX": 3.0,
		"term": map[string]any{"start": "2026-12-20", "end": "2027-01-20", "fen": 10000, "product": "Ultra"},
	})
	adminPost(map[string]any{
		"action": "add", "email": "nobucket@example.invalid", "alias": "NoBucket", "source": "direct", "intent": "renew", "revision": 6, "quotaLimitX": 3.0,
		"term": map[string]any{"start": "2026-12-20", "end": "2027-01-20", "fen": 10000, "product": "Ultra"},
	})
	env.bindClock()

	// Redeem a real member token for /v1/check (agy-usage 0.4.18) testing.
	inv := adminPost(map[string]any{"action": "invite", "email": "memberb@example.invalid", "revision": 7})
	proof := identityTag(inv.Invite[:64], "memberb@example.invalid")
	redeemReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
	redeemReq.RemoteAddr = "127.0.0.1:50009"
	redeemReq.Header.Set("Authorization", "Bearer "+proof)
	redeemReq.Header.Set(edgeProxyHeader, edgeMemberProxy)
	redeemReq.Header.Set("X-Real-IP", "198.51.100.77")
	redeemReq.Header.Set("X-Forwarded-For", "198.51.100.77")
	redeemRec := httptest.NewRecorder()
	manager.ServeHTTP(redeemRec, redeemReq)
	if redeemRec.Code != 200 {
		t.Fatalf("redeem failed: %d %s", redeemRec.Code, redeemRec.Body.String())
	}
	var cred redemption
	if err := json.Unmarshal(redeemRec.Body.Bytes(), &cred); err != nil {
		t.Fatal(err)
	}

	saveDev := func(email, devID string, at int64, w Window) {
		t.Helper()
		if err := manager.service.saveDevice(grant{group: manager.service.groups["Test-Ultra"], writer: email}, devID, Snapshot{
			Basis: Basis, At: at, Windows: []Window{w},
		}, resetMS-weekMS); err != nil {
			t.Fatalf("save %s/%s failed: %v", email, devID, err)
		}
	}

	preAt := bjtTime(2026, 12, 25, 7, 25, 0).UnixMilli()
	// 1) Owner multi-device pre-reset uploads: PC ($613.44) + Tablet ($17.50) = $630.94.
	pcPreB := UsageBucket{At: bjtTime(2026, 12, 25, 6, 30, 0).Unix(), Input: 200.0, Output: 113.44, Cache: 300.0}
	tabPreB := UsageBucket{At: bjtTime(2026, 12, 25, 6, 0, 0).Unix(), Input: 9.5, Output: 2.5, Cache: 5.5}
	saveDev("owner@example.invalid", "default", preAt, Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: preAt, Reset: resetMS, Used: testFloatPtr(47.954),
		Last: preAt - 1000, AtRead: 613.44, Buckets: []UsageBucket{pcPreB},
		Amount: Amount{
			Input: 200.0, Output: 113.44, Cache: 300.0,
			Models: []ModelAmount{
				{Model: "gemini-4-neon", Amount: Amount{Input: 170.0, Output: 100.0, Cache: 242.20}},
				{Model: "gemini-4-hydrogen", Amount: Amount{Input: 12.0, Output: 7.48, Cache: 32.0}},
				{Model: "gemini-4-helium", Amount: Amount{Input: 8.0, Output: 3.17, Cache: 22.0}},
				{Model: "gemini-4-carbon-ultra", Amount: Amount{Input: 10.0, Output: 2.79, Cache: 3.80}},
			},
		},
	})
	saveDev("owner@example.invalid", "dev_tablet", preAt+1000, Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: preAt, Reset: resetMS, Used: testFloatPtr(47.954),
		Last: preAt - 1000, AtRead: 17.50, Buckets: []UsageBucket{tabPreB},
		Amount: Amount{
			Input: 9.5, Output: 2.5, Cache: 5.5,
			Models: []ModelAmount{
				{Model: "gemini-4-helium", Amount: Amount{Input: 9.25, Output: 2.35, Cache: 5.45}},
				{Model: "gemini-4-neon", Amount: Amount{Input: 0.25, Output: 0.15, Cache: 0.05}},
			},
		},
	})
	// Simulate a 07:54 upload carrying stale Read=07:25 (<= floorMS) BEFORE early reset detection!
	pcEarlyPostB := UsageBucket{At: bjtTime(2026, 12, 25, 7, 30, 0).Unix(), Input: 0.20, Output: 0.15, Cache: 0.12}
	saveDev("owner@example.invalid", "default", bjtTime(2026, 12, 25, 7, 54, 0).UnixMilli(), Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: preAt, Reset: resetMS, Used: testFloatPtr(47.96),
		Last: bjtTime(2026, 12, 25, 7, 50, 0).UnixMilli(), AtRead: 613.44, Buckets: []UsageBucket{pcPreB, pcEarlyPostB},
		Amount: Amount{
			Input: 200.20, Output: 113.59, Cache: 300.12,
			Models: []ModelAmount{
				{Model: "gemini-4-neon", Amount: Amount{Input: 170.0, Output: 100.0, Cache: 242.20}},
				{Model: "gemini-4-hydrogen", Amount: Amount{Input: 12.20, Output: 7.63, Cache: 32.12}},
				{Model: "gemini-4-helium", Amount: Amount{Input: 8.0, Output: 3.17, Cache: 22.0}},
				{Model: "gemini-4-carbon-ultra", Amount: Amount{Input: 10.0, Output: 2.79, Cache: 3.80}},
			},
		},
	})

	// 2) MemberB multi-device pre-reset: default ($53.11, no models) + dev_pc2 ($77.27, models).
	mbDefPre := UsageBucket{At: bjtTime(2026, 12, 24, 15, 0, 0).Unix(), Input: 30.0, Output: 15.11, Cache: 8.0}
	mbPc2Pre := UsageBucket{At: bjtTime(2026, 12, 25, 5, 0, 0).Unix(), Input: 25.0, Output: 27.27, Cache: 25.0}
	saveDev("memberb@example.invalid", "default", preAt, Window{
		Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: preAt, Reset: resetMS, Used: testFloatPtr(47.954),
		Last: bjtTime(2026, 12, 24, 15, 10, 0).UnixMilli(), AtRead: 53.11, Buckets: []UsageBucket{mbDefPre},
		Amount: Amount{Input: 30.0, Output: 15.11, Cache: 8.0},
	})
	saveDev("memberb@example.invalid", "dev_pc2", preAt+1000, Window{
		Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: preAt, Reset: resetMS, Used: testFloatPtr(47.954),
		Last: bjtTime(2026, 12, 25, 5, 20, 0).UnixMilli(), AtRead: 77.27, Buckets: []UsageBucket{mbPc2Pre},
		Amount: Amount{
			Input: 25.0, Output: 27.27, Cache: 25.0,
			Models: []ModelAmount{
				{Model: "gemini-4-carbon", Amount: Amount{Input: 15.0, Output: 18.11, Cache: 17.0}},
				{Model: "gemini-4-neon", Amount: Amount{Input: 10.0, Output: 9.16, Cache: 8.0}},
			},
		},
	})

	// 3) ZeroPost: $164.20 pre-reset, ZERO post-reset, continuous post-reset heartbeats!
	zpPre1 := UsageBucket{At: bjtTime(2026, 12, 22, 21, 30, 0).Unix(), Input: 40.0, Output: 20.0, Cache: 4.20}
	zpPre2 := UsageBucket{At: bjtTime(2026, 12, 25, 1, 30, 0).Unix(), Input: 60.0, Output: 30.0, Cache: 10.0}
	saveDev("zeropost@example.invalid", "dev_zp", preAt, Window{
		Pool: "Gemini", Codes: []string{"3333333333333333"}, Read: preAt, Reset: resetMS, Used: testFloatPtr(47.954),
		Last: bjtTime(2026, 12, 25, 1, 54, 0).UnixMilli(), AtRead: 164.20, Buckets: []UsageBucket{zpPre1, zpPre2},
		Amount: Amount{Input: 100.0, Output: 50.0, Cache: 14.20},
	})
	// Raw heartbeats between 07:31 and 07:57 BEFORE official reset detection — written to quota-*.jsonl with $164.20!
	for _, minOff := range []int{31, 42, 57} {
		hbAt := bjtTime(2026, 12, 25, 7, minOff, 0).UnixMilli()
		saveDev("zeropost@example.invalid", "dev_zp", hbAt, Window{
			Pool: "Gemini", Codes: []string{"3333333333333333"}, Read: hbAt, Reset: resetMS, Used: testFloatPtr(48.0),
			Last: bjtTime(2026, 12, 25, 1, 54, 0).UnixMilli(), AtRead: 164.20, Buckets: []UsageBucket{zpPre1, zpPre2},
			Amount: Amount{Input: 100.0, Output: 50.0, Cache: 14.20},
		})
	}

	// 4) NoBucket member: $100 pre-reset (no buckets, Last < floorMS), $0 post-reset, continuous post-reset heartbeats!
	saveDev("nobucket@example.invalid", "dev_nb", preAt, Window{
		Pool: "Gemini", Codes: []string{"4444444444444444"}, Read: preAt, Reset: resetMS, Used: testFloatPtr(47.954),
		Last: preAt - 1000, AtRead: 100.0,
		Amount: Amount{Input: 60.0, Output: 30.0, Cache: 10.0},
	})
	// Unclipped post-07:30 heartbeat in quota-*.jsonl ($100, Last still < floorMS) before early reset triggers.
	nbEarlyAt := bjtTime(2026, 12, 25, 7, 45, 0).UnixMilli()
	saveDev("nobucket@example.invalid", "dev_nb", nbEarlyAt, Window{
		Pool: "Gemini", Codes: []string{"4444444444444444"}, Read: nbEarlyAt, Reset: resetMS, Used: testFloatPtr(48.1),
		Last: preAt - 1000, AtRead: 100.0,
		Amount: Amount{Input: 60.0, Output: 30.0, Cache: 10.0},
	})

	// Official early reset arrives (47.954% -> 0.0% -> 5.83%).
	sessReset := bjtTime(2026, 12, 25, 14, 0, 0).UnixMilli()
	writeOfficialSamples(t, dir, "Test-Ultra", "Gemini", []officialQuotaSample{
		{Pool: "Gemini", Reset: resetMS, Read: preAt, Used: 47.954, SessionUsed: testFloatPtr(0.41), SessionReset: sessReset},
		{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 7, 43, 0).UnixMilli(), Used: 0.0, SessionUsed: testFloatPtr(0.0), SessionReset: sessReset},
		{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 11, 50, 0).UnixMilli(), Used: 5.83, SessionUsed: testFloatPtr(10.0), SessionReset: sessReset},
	})

	// Post-reset uploads (reconcile triggers automatically on save!).
	postAt := bjtTime(2026, 12, 25, 11, 55, 0).UnixMilli()
	// Owner PC: +$37.76 more post-reset (total post = $38.23: neon $26.61, hydrogen $4.65, helium $4.03, carbon-ultra $2.94).
	pcPostB := UsageBucket{At: bjtTime(2026, 12, 25, 10, 30, 0).Unix(), Input: 14.80, Output: 11.85, Cache: 11.11}
	saveDev("owner@example.invalid", "default", postAt, Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: bjtTime(2026, 12, 25, 11, 50, 0).UnixMilli(), Reset: resetMS, Used: testFloatPtr(5.83),
		Last: postAt - 1000, AtRead: 651.67, Buckets: []UsageBucket{pcPreB, pcEarlyPostB, pcPostB},
		Amount: Amount{
			Input: 215.0, Output: 125.44, Cache: 311.23,
			Models: []ModelAmount{
				{Model: "gemini-4-neon", Amount: Amount{Input: 180.0, Output: 108.0, Cache: 250.81}},
				{Model: "gemini-4-hydrogen", Amount: Amount{Input: 13.5, Output: 9.0, Cache: 33.63}},
				{Model: "gemini-4-helium", Amount: Amount{Input: 10.0, Output: 4.5, Cache: 22.70}},
				{Model: "gemini-4-carbon-ultra", Amount: Amount{Input: 11.5, Output: 3.94, Cache: 4.09}},
			},
		},
	})
	// Owner Tablet: +$0.96 helium post-reset.
	tabPostB := UsageBucket{At: bjtTime(2026, 12, 25, 11, 0, 0).Unix(), Input: 0.40, Output: 0.26, Cache: 0.30}
	saveDev("owner@example.invalid", "dev_tablet", postAt+1000, Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: bjtTime(2026, 12, 25, 11, 50, 0).UnixMilli(), Reset: resetMS, Used: testFloatPtr(5.83),
		Last: postAt - 1000, AtRead: 18.46, Buckets: []UsageBucket{tabPreB, tabPostB},
		Amount: Amount{
			Input: 9.90, Output: 2.76, Cache: 5.80,
			Models: []ModelAmount{
				{Model: "gemini-4-helium", Amount: Amount{Input: 9.65, Output: 2.61, Cache: 5.75}},
				{Model: "gemini-4-neon", Amount: Amount{Input: 0.25, Output: 0.15, Cache: 0.05}},
			},
		},
	})
	// MemberB default (0 post-reset, active heartbeat) + dev_pc2 (+$17.37 neon post-reset).
	saveDev("memberb@example.invalid", "default", postAt, Window{
		Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: bjtTime(2026, 12, 25, 11, 50, 0).UnixMilli(), Reset: resetMS, Used: testFloatPtr(5.83),
		Last: bjtTime(2026, 12, 24, 15, 10, 0).UnixMilli(), AtRead: 53.11, Buckets: []UsageBucket{mbDefPre},
		Amount: Amount{Input: 30.0, Output: 15.11, Cache: 8.0},
	})
	mbPc2Post := UsageBucket{At: bjtTime(2026, 12, 25, 10, 0, 0).Unix(), Input: 6.0, Output: 5.37, Cache: 6.0}
	saveDev("memberb@example.invalid", "dev_pc2", postAt+1000, Window{
		Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: bjtTime(2026, 12, 25, 11, 50, 0).UnixMilli(), Reset: resetMS, Used: testFloatPtr(5.83),
		Last: postAt - 1000, AtRead: 94.64, Buckets: []UsageBucket{mbPc2Pre, mbPc2Post},
		Amount: Amount{
			Input: 31.0, Output: 32.64, Cache: 31.0,
			Models: []ModelAmount{
				{Model: "gemini-4-carbon", Amount: Amount{Input: 15.0, Output: 18.11, Cache: 17.0}},
				{Model: "gemini-4-neon", Amount: Amount{Input: 16.0, Output: 14.53, Cache: 14.0}},
			},
		},
	})
	// ZeroPost continues sending heartbeats post-reset with $0 post-reset spend.
	saveDev("zeropost@example.invalid", "dev_zp", postAt, Window{
		Pool: "Gemini", Codes: []string{"3333333333333333"}, Read: bjtTime(2026, 12, 25, 11, 50, 0).UnixMilli(), Reset: resetMS, Used: testFloatPtr(5.83),
		Last: bjtTime(2026, 12, 25, 1, 54, 0).UnixMilli(), AtRead: 164.20, Buckets: []UsageBucket{zpPre1, zpPre2},
		Amount: Amount{Input: 100.0, Output: 50.0, Cache: 14.20},
	})
	// NoBucket keeps sending post-reset heartbeats with Last < floorMS ($0 post-reset).
	saveDev("nobucket@example.invalid", "dev_nb", postAt, Window{
		Pool: "Gemini", Codes: []string{"4444444444444444"}, Read: bjtTime(2026, 12, 25, 11, 50, 0).UnixMilli(), Reset: resetMS, Used: testFloatPtr(5.83),
		Last: preAt - 1000, AtRead: 100.0,
		Amount: Amount{Input: 60.0, Output: 30.0, Cache: 10.0},
	})

	// === 1. Call AdminReports (/v1/admin/reports) ===
	adminReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3496/v1/admin/reports", nil)
	adminReq.RemoteAddr = "127.0.0.1:50009"
	adminReq.Header.Set("Authorization", "Bearer "+manager.key)
	adminReq.Header.Set("Accept", auditMediaType)
	adminRec := httptest.NewRecorder()
	manager.ServeHTTP(adminRec, adminReq)
	if adminRec.Code != 200 {
		t.Fatalf("/v1/admin/reports failed: %d %s", adminRec.Code, adminRec.Body.String())
	}
	var adminRes AdminReports
	if err := json.Unmarshal(adminRec.Body.Bytes(), &adminRes); err != nil {
		t.Fatal(err)
	}
	var adminPool *Pool
	for i := range adminRes.Reports {
		if adminRes.Reports[i].Group == "Test-Ultra" {
			for j := range adminRes.Reports[i].Pools {
				if adminRes.Reports[i].Pools[j].Name == "Gemini" {
					adminPool = &adminRes.Reports[i].Pools[j]
				}
			}
		}
	}
	if adminPool == nil {
		t.Fatalf("missing Test-Ultra Gemini in /v1/admin/reports")
	}

	// === 2. Call MemberReport (/v1/check with agy-usage 0.4.18 headers + strict DisallowUnknownFields decode) ===
	chkReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/check", nil)
	chkReq.RemoteAddr = "127.0.0.1:50009"
	chkReq.Header.Set("Authorization", "Bearer "+cred.Upload)
	chkReq.Header.Set("Accept", "application/vnd.magpie.family-report+json")
	chkReq.Header.Set("X-Magpie-Family-Metrics", "2")
	chkReq.Header.Set(hdrEstimateMeta, "1")
	chkReq.Header.Set("X-Magpie-Family-Devices", "1")
	chkRec := httptest.NewRecorder()
	manager.ServeHTTP(chkRec, chkReq)
	if chkRec.Code != 200 {
		t.Fatalf("/v1/check failed: %d %s", chkRec.Code, chkRec.Body.String())
	}
	type strictMemberReport struct {
		Group         string                 `json:"group"`
		Now           int64                  `json:"now"`
		UploadAllowed bool                   `json:"uploadAllowed"`
		Pools         []memberPool           `json:"pools"`
		Members       []memberRow            `json:"members"`
		Limits        map[string]memberLimit `json:"limits,omitempty"`
	}
	var memRes strictMemberReport
	strictDec := json.NewDecoder(bytes.NewReader(chkRec.Body.Bytes()))
	strictDec.DisallowUnknownFields()
	if err := strictDec.Decode(&memRes); err != nil {
		t.Fatalf("agy-usage 0.4.18 strict DisallowUnknownFields decode failed: %v\nbody=%s", err, chkRec.Body.String())
	}

	// === 3. Call AgentFamilyDetail (/v1/agent/families/Test-Ultra?detail=1) ===
	rwAgent, _ := env.do(http.MethodGet, "/v1/agent/families/Test-Ultra?detail=1", nil, nil, true)
	if rwAgent.Code != 200 {
		t.Fatalf("/v1/agent/families/Test-Ultra?detail=1 failed: %d %s", rwAgent.Code, rwAgent.Body.String())
	}
	var agentEnv struct {
		OK   bool `json:"ok"`
		Data struct {
			Family agentFamilyDetail `json:"family"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rwAgent.Body.Bytes(), &agentEnv); err != nil {
		t.Fatal(err)
	}
	var agentPool *agentPoolDetail
	for i := range agentEnv.Data.Family.Pools {
		if agentEnv.Data.Family.Pools[i].Name == "Gemini" {
			agentPool = &agentEnv.Data.Family.Pools[i]
		}
	}
	if agentPool == nil {
		t.Fatalf("missing Gemini in /v1/agent/families/Test-Ultra?detail=1")
	}

	// Index members by Alias across all 3 endpoints.
	type viewMember struct {
		postUSD  float64
		timeline []MemberPoint
		models   []ModelAmount
	}
	adminByAlias := map[string]Member{}
	for _, m := range adminPool.Members {
		adminByAlias[m.Alias] = m
	}
	agentByAlias := map[string]Member{}
	for _, m := range agentPool.Members {
		agentByAlias[m.Alias] = m
	}
	memByAlias := map[string]viewMember{}
	for _, row := range memRes.Members {
		var vm viewMember
		for _, u := range row.Usage {
			if u.Pool == "Gemini" {
				vm.postUSD = u.Amount.USD()
				vm.timeline = u.Timeline
				vm.models = u.Amount.Models
			}
		}
		memByAlias[row.Name] = vm
	}

	// Cross-endpoint invariant assertions for EVERY member!
	checkInvariants := func(endpoint, alias string, postUSD float64, tl []MemberPoint, models []ModelAmount) {
		t.Helper()
		// Invariant 1: postUSD == 0 => Timeline must be empty or all points USD == 0, Models empty.
		if postUSD <= 1e-6 {
			for _, pt := range tl {
				if pt.USD > 1e-6 {
					t.Fatalf("[%s] %s postUSD=0 leaked non-zero timeline point: %+v", endpoint, alias, pt)
				}
			}
			if len(models) != 0 {
				t.Fatalf("[%s] %s postUSD=0 leaked non-empty models: %+v", endpoint, alias, models)
			}
		} else {
			// Invariant 2: postUSD > 0 => Timeline last point USD ~= postUSD (never preUSD + postUSD!).
			if len(tl) == 0 {
				t.Fatalf("[%s] %s postUSD=%.2f has empty timeline", endpoint, alias, postUSD)
			}
			lastUSD := tl[len(tl)-1].USD
			if math.Abs(lastUSD-postUSD) > max(0.05, postUSD*0.02) {
				t.Fatalf("[%s] %s timeline last USD=%.4f != postUSD=%.4f", endpoint, alias, lastUSD, postUSD)
			}
			for _, pt := range tl {
				if pt.USD > postUSD*1.02+0.05 {
					t.Fatalf("[%s] %s timeline point %.4f exceeded postUSD %.4f", endpoint, alias, pt.USD, postUSD)
				}
			}
		}
		// Invariant 3b: sum(Models.USD) MUST NEVER exceed postUSD*1.05 + 0.05 (prevents slice aliasing!).
		mSum := modelsUSD(models)
		if mSum > postUSD*1.05+0.05 {
			t.Fatalf("[%s] %s sum(Models)=%.4f exceeded postUSD=%.4f (models=%+v)", endpoint, alias, mSum, postUSD, models)
		}
	}

	sameTimeline := func(a, b []MemberPoint) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i].At != b[i].At || math.Abs(a[i].USD-b[i].USD) > 1e-4 {
				return false
			}
		}
		return true
	}

	for _, alias := range []string{"Owner", "MemberB", "ZeroPost", "NoBucket"} {
		am, okA := adminByAlias[alias]
		ag, okAg := agentByAlias[alias]
		mm, okM := memByAlias[alias]
		if !okA || !okAg || !okM {
			t.Fatalf("member %q missing across endpoints: admin=%v agent=%v member=%v", alias, okA, okAg, okM)
		}
		checkInvariants("AdminReports", alias, am.USD(), am.Timeline, am.Models)
		checkInvariants("AgentFamilyDetail", alias, ag.USD(), ag.Timeline, ag.Models)
		checkInvariants("MemberReport", alias, mm.postUSD, mm.timeline, mm.models)

		// Invariant 3a: postUSD, Timeline, and Models MUST be identical across all 3 endpoints.
		if math.Abs(am.USD()-ag.USD()) > 1e-4 || math.Abs(am.USD()-mm.postUSD) > 1e-4 {
			t.Fatalf("%s postUSD mismatch: admin=%.4f agent=%.4f member=%.4f", alias, am.USD(), ag.USD(), mm.postUSD)
		}
		if !sameTimeline(am.Timeline, ag.Timeline) || !sameTimeline(am.Timeline, mm.timeline) {
			t.Fatalf("%s Timeline mismatch: admin=%d agent=%d member=%d", alias, len(am.Timeline), len(ag.Timeline), len(mm.timeline))
		}
		if !sameModels(am.Models, ag.Models) || !sameModels(am.Models, mm.models) {
			t.Fatalf("%s Models mismatch:\n  admin=%+v\n  agent=%+v\n  member=%+v", alias, am.Models, ag.Models, mm.models)
		}
	}

	// Specific checks for Bug 1, Bug 2, Bug 3:
	// Bug 1: ZeroPost post=0, Timeline empty, PreReset=$164.20, CycleTimeline preserved & flat after 07:30.
	zp := adminByAlias["ZeroPost"]
	if zp.USD() != 0 || len(zp.Timeline) != 0 {
		t.Fatalf("ZeroPost post=%.4f timeline=%+v, want 0 and empty", zp.USD(), zp.Timeline)
	}
	if zp.PreReset == nil || math.Abs(zp.PreReset.USD()-164.20) > 0.02 {
		t.Fatalf("ZeroPost PreReset=%+v, want $164.20", zp.PreReset)
	}
	if len(zp.CycleTimeline) < 3 || math.Abs(zp.CycleTimeline[len(zp.CycleTimeline)-1].USD-164.20) > 0.02 {
		t.Fatalf("ZeroPost CycleTimeline not preserved: %+v", zp.CycleTimeline)
	}
	// Verify NoBucket post=$0 timeline is empty (never leaks $100) while PreReset=$100 is preserved.
	nb := adminByAlias["NoBucket"]
	if nb.USD() != 0 || len(nb.Timeline) != 0 {
		t.Fatalf("NoBucket post=%.2f timeline=%+v, want 0 and empty", nb.USD(), nb.Timeline)
	}
	if nb.PreReset == nil || math.Abs(nb.PreReset.USD()-100.0) > 0.02 {
		t.Fatalf("NoBucket PreReset=%+v, want 100.00", nb.PreReset)
	}

	// Bug 2 + Bug 3: Owner post=$39.19 with 4 models summing to ~$39.19 (NOT $571.32 and NOT $6.26!).
	o := adminByAlias["Owner"]
	if math.Abs(o.USD()-39.19) > 0.05 {
		t.Fatalf("Owner postUSD=%.2f, want 39.19", o.USD())
	}
	if mSum := modelsUSD(o.Models); math.Abs(mSum-39.19) > 0.50 {
		t.Fatalf("Owner post Models sum=%.2f (models=%+v), want ~39.19", mSum, o.Models)
	}
	if len(o.Models) != 4 {
		t.Fatalf("Owner expected 4 post-reset models, got %d: %+v", len(o.Models), o.Models)
	}
	// Verify Owner PreReset & CycleModels preserved without multi-device double-counting!
	if o.PreReset == nil || math.Abs(o.PreReset.USD()-630.94) > 0.05 {
		t.Fatalf("Owner PreReset=%+v, want ~630.94", o.PreReset)
	}
	if preMSum := modelsUSD(o.PreReset.Models); math.Abs(preMSum-630.94) > 0.50 {
		t.Fatalf("Owner PreReset.Models sum=%.2f (must NOT double-count tablet!), want ~630.94: %+v", preMSum, o.PreReset.Models)
	}
	if len(o.CycleModels) == 0 || math.Abs(modelsUSD(o.CycleModels)-670.13) > 0.50 {
		t.Fatalf("Owner CycleModels=%+v, want full-cycle sum ~670.13", o.CycleModels)
	}

	// MemberB post=$17.37 with [gemini-4-neon: $17.37] (NOT $44.28!).
	mb := adminByAlias["MemberB"]
	if math.Abs(mb.USD()-17.37) > 0.05 {
		t.Fatalf("MemberB postUSD=%.2f, want 17.37", mb.USD())
	}
	if len(mb.Models) != 1 || mb.Models[0].Model != "gemini-4-neon" || math.Abs(mb.Models[0].USD()-17.37) > 0.05 {
		t.Fatalf("MemberB post Models=%+v, want [gemini-4-neon: 17.37]", mb.Models)
	}
	if mb.PreReset == nil || math.Abs(mb.PreReset.USD()-130.38) > 0.05 {
		t.Fatalf("MemberB PreReset=%+v, want ~130.38", mb.PreReset)
	}
	// Verify CycleTimeline & early-reset floor metadata preserved.
	if adminPool.EarlyResetAt != floorMS || len(adminPool.CycleUsageTimeline) == 0 {
		t.Fatalf("expected pool EarlyResetAt=%d and non-empty CycleUsageTimeline, got at=%d len=%d", floorMS, adminPool.EarlyResetAt, len(adminPool.CycleUsageTimeline))
	}
}

func TestWindowRetainPreservesModelsOnBucketPreserved(t *testing.T) {
	now := bjtTime(2026, 12, 25, 11, 0, 0)
	resetMS := bjtTime(2026, 12, 27, 17, 37, 26).UnixMilli()
	b1 := UsageBucket{At: bjtTime(2026, 12, 24, 10, 0, 0).Unix(), Input: 20, Output: 10, Cache: 10}
	b2 := UsageBucket{At: bjtTime(2026, 12, 25, 9, 0, 0).Unix(), Input: 30, Output: 20, Cache: 10}
	b3 := UsageBucket{At: bjtTime(2026, 12, 25, 10, 30, 0).Unix(), Input: 10, Output: 5, Cache: 5}

	before := Window{
		Pool: "Gemini", Read: now.Add(-time.Hour).UnixMilli(), Reset: resetMS, Used: testFloatPtr(10.0),
		Last: now.Add(-time.Hour).UnixMilli(), AtRead: 100.0, Buckets: []UsageBucket{b1, b2},
		Amount: Amount{
			Input: 50, Output: 30, Cache: 20,
			Models: []ModelAmount{
				{Model: "gemini-4-helium", Amount: Amount{Input: 20, Output: 10, Cache: 10}},
				{Model: "gemini-4-neon", Amount: Amount{Input: 30, Output: 20, Cache: 10}},
			},
		},
	}
	// Incoming window dropped b1 ($40 helium) but added b3 ($20 hydrogen).
	incoming := Window{
		Pool: "Gemini", Read: now.UnixMilli(), Reset: resetMS, Used: testFloatPtr(12.0),
		Last: now.UnixMilli(), AtRead: 80.0, Buckets: []UsageBucket{b2, b3},
		Amount: Amount{
			Input: 40, Output: 25, Cache: 15,
			Models: []ModelAmount{
				{Model: "gemini-4-neon", Amount: Amount{Input: 30, Output: 20, Cache: 10}},
				{Model: "gemini-4-hydrogen", Amount: Amount{Input: 10, Output: 5, Cache: 5}},
			},
		},
	}
	incoming.retain(before)
	if math.Abs(incoming.USD()-120.0) > 1e-4 {
		t.Fatalf("retained USD=%.4f, want 120.0", incoming.USD())
	}
	if mSum := modelsUSD(incoming.Models); math.Abs(mSum-120.0) > 1e-4 {
		t.Fatalf("retained Models sum=%.4f, want 120.0 (models=%+v)", mSum, incoming.Models)
	}
	// Ensure before.Models was not mutated.
	if math.Abs(modelsUSD(before.Models)-100.0) > 1e-4 {
		t.Fatalf("before.Models mutated! %+v", before.Models)
	}
}

func TestMemberTimelineStripsPreResetFromSamples(t *testing.T) {
	resetMS := bjtTime(2026, 12, 27, 17, 37, 26).UnixMilli()
	floorMS := bjtTime(2026, 12, 25, 7, 30, 0).UnixMilli()

	runCase := func(name string, preUSD, postUSD float64, rawUSDs []float64, wantEnd float64, wantEmpty bool) {
		t.Helper()
		dir := t.TempDir()
		srv := &Server{dir: dir}
		pool := &Pool{
			Name:              "Gemini",
			Start:             floorMS,
			Reset:             resetMS,
			Read:              bjtTime(2026, 12, 25, 11, 55, 0).UnixMilli(),
			Used:              testFloatPtr(5.0),
			earlyResetFloorMS: floorMS,
		}
		for i, u := range rawUSDs {
			ts := bjtTime(2026, 12, 25, 7, 35+i*20, 0).UnixMilli()
			err := srv.recordQuota("Test-Ultra", "m@example.invalid", sample{
				At: ts,
				Window: Window{
					Pool:   "Gemini",
					Reset:  resetMS,
					Read:   ts,
					Used:   testFloatPtr(float64(i + 1)),
					Amount: Amount{Input: u * 0.6, Output: u * 0.3, Cache: u * 0.1},
				},
			})
			if err != nil {
				t.Fatalf("%s recordQuota: %v", name, err)
			}
		}
		member := Member{
			Name:     "m@example.invalid",
			At:       bjtTime(2026, 12, 25, 11, 55, 0).UnixMilli(),
			PreReset: &Amount{Input: preUSD * 0.6, Output: preUSD * 0.3, Cache: preUSD * 0.1},
			Amount:   Amount{Input: postUSD * 0.6, Output: postUSD * 0.3, Cache: postUSD * 0.1},
		}
		tl := srv.memberTimeline("Test-Ultra", pool, member, member.Amount, 2218.0)
		if wantEmpty {
			if len(tl) != 0 {
				t.Fatalf("%s: expected empty timeline, got %+v", name, tl)
			}
			return
		}
		if len(tl) == 0 {
			t.Fatalf("%s: expected non-empty timeline", name)
		}
		for _, pt := range tl {
			if pt.USD > postUSD+0.02 || pt.USD < 0 {
				t.Fatalf("%s: point out of [0, %.2f]: %+v", name, postUSD, pt)
			}
		}
		if math.Abs(tl[len(tl)-1].USD-wantEnd) > 0.02 {
			t.Fatalf("%s: last point USD=%.4f, want %.4f (tl=%+v)", name, tl[len(tl)-1].USD, wantEnd, tl)
		}
	}

	runCase("zero-post-with-prereset-heartbeats", 164.20, 0.0, []float64{164.20, 164.20, 0.0}, 0.0, true)
	runCase("mixed-unclipped-then-clipped", 100.0, 15.0, []float64{100.0, 105.0, 10.0, 15.0}, 15.0, false)
	runCase("all-unclipped-samples", 100.0, 15.0, []float64{100.0, 108.0, 115.0}, 15.0, false)
	runCase("all-clipped-samples", 100.0, 15.0, []float64{0.0, 6.0, 15.0}, 15.0, false)
}

func TestResolveEarlyResetSinglePoolEstimateRegimes(t *testing.T) {
	const prior = 2218.54
	const live = 1886.64

	cases := []struct {
		name         string
		rawUsed      float64
		reserve      float64
		restCount    int
		wantAnchor   bool
		wantBlended  bool
		wantWeight   float64
		wantEffMoney float64
	}{
		{
			name:         "cold-start-under-1pct-anchored",
			rawUsed:      0.60,
			reserve:      0.0,
			restCount:    0,
			wantAnchor:   true,
			wantBlended:  false,
			wantWeight:   0.0,
			wantEffMoney: prior,
		},
		{
			name:         "high-reserve-noise-ge60pct-under-2pct-anchored",
			rawUsed:      4.00,
			reserve:      2.50, // reserve/raw = 0.625 >= 0.60, cleanUsed = 1.50 < 2.0
			restCount:    0,
			wantAnchor:   true,
			wantBlended:  false,
			wantWeight:   0.0,
			wantEffMoney: prior,
		},
		{
			name:         "blend-1.5pct-moderate-reserve-no-restcount-cap",
			rawUsed:      2.50,
			reserve:      1.00, // reserve/raw = 0.40 < 0.60, cleanUsed = 1.50 -> w = 0.25
			restCount:    0,
			wantAnchor:   false,
			wantBlended:  true,
			wantWeight:   0.25,
			wantEffMoney: roundMoney2(0.75*prior + 0.25*live),
		},
		{
			name:         "blend-2.31pct-with-3pct-reserve-no-restcount-cap",
			rawUsed:      5.31,
			reserve:      3.00, // cleanUsed = 2.31 >= 2.0 -> w = 0.655 (NOT anchored!)
			restCount:    0,
			wantAnchor:   false,
			wantBlended:  true,
			wantWeight:   0.655,
			wantEffMoney: roundMoney2(0.345*prior + 0.655*live),
		},
		{
			name:         "exact-3pct-full-live-convergence",
			rawUsed:      4.00,
			reserve:      1.00, // cleanUsed = 3.00 -> 100% live even with restCount == 0
			restCount:    0,
			wantAnchor:   false,
			wantBlended:  false,
			wantWeight:   1.0,
			wantEffMoney: live,
		},
		{
			name:         "live-ultra-095-9.2895pct-raw-0.75pct-reserve-8.5395pct-clean",
			rawUsed:      9.2895,
			reserve:      0.75, // cleanUsed = 8.5395 >= 3.0 -> 100% live even with restCount == 0
			restCount:    0,
			wantAnchor:   false,
			wantBlended:  false,
			wantWeight:   1.0,
			wantEffMoney: live,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &Pool{
				Used: testFloatPtr(tc.rawUsed),
				reserve: reserveEstimate{
					total:     tc.reserve,
					same:      tc.reserve,
					restCount: tc.restCount,
				},
			}
			eff, anchored, blended, w := resolveEarlyResetSinglePoolEstimate(p, live, prior)
			if anchored != tc.wantAnchor || blended != tc.wantBlended {
				t.Fatalf("got anchored=%v blended=%v (w=%.4f eff=%.2f), want anchored=%v blended=%v",
					anchored, blended, w, eff, tc.wantAnchor, tc.wantBlended)
			}
			if math.Abs(w-tc.wantWeight) > 1e-4 {
				t.Fatalf("liveWeight=%.6f, want %.6f", w, tc.wantWeight)
			}
			if math.Abs(eff-tc.wantEffMoney) > 0.02 {
				t.Fatalf("effSingle=%.2f, want %.2f", eff, tc.wantEffMoney)
			}
		})
	}
}

func TestEarlyResetLiveConvergenceAt9PctWithActiveReserveAndNoPriorCycleLock(t *testing.T) {
	resetMS := bjtTime(2026, 12, 27, 17, 37, 26).UnixMilli()
	floorMS := bjtTime(2026, 12, 25, 7, 30, 0).UnixMilli()
	readMS := bjtTime(2026, 12, 25, 17, 40, 0).UnixMilli()

	// Reproduce exact live Ultra-095 Gemini case:
	//   rawUsed = 9.2895%, active open reserve = 0.75% => cleanUsed = 8.5395%
	//   post-reset spend at read = $161.11 (total = $162.69), restCount = 0
	//   archived pre-reset USD = $1,063.88, pre-reset steady singlePool baseline = $2,218.54
	//   early post-reset observations had depressed rawUsed implied estimates (~$1,100-$1,400)
	//   to ensure applyEarlyResetCycleSummary compares effSingle ($1,886.64) against
	//   latestArchEst ($2,218.54) — NOT cycleEst ($2,950.52) — and preserves the 0.75% reserve note!
	obsUSD := func(v float64) *float64 { return &v }
	pool := &Pool{
		Name:              "Gemini",
		Start:             floorMS,
		CycleStart:        resetMS - weekMS,
		Read:              readMS,
		Reset:             resetMS,
		Used:              testFloatPtr(9.2895),
		AtRead:            161.11,
		QuotaBehindUsage:  true,
		QuotaLagSeconds:   180,
		Reason:            "recovered",
		Coverage:          "partial",
		Total:             Amount{Input: 70.0, Output: 40.0, Cache: 52.69, Incomplete: true, Overlap: true},
		earlyResetFloorMS: floorMS,
		reserve: reserveEstimate{
			same:      0.75,
			total:     0.75,
			restCount: 0,
		},
		activeReserve: 0.75,
		History: []Closed{{
			Start:    resetMS - weekMS,
			End:      floorMS,
			Reset:    resetMS,
			Reason:   earlyResetReason,
			PrevUsed: 47.954,
			Estimate: 2218.54,
			Amount:   Amount{Input: 670.0, Output: 330.0, Cache: 63.88},
		}},
		Observations: []QuotaObservation{
			{At: bjtTime(2026, 12, 25, 11, 0, 0).UnixMilli(), Used: 5.5, USD: obsUSD(60.50)},
			{At: bjtTime(2026, 12, 25, 12, 30, 0).UnixMilli(), Used: 6.5, USD: obsUSD(81.25)},
			{At: bjtTime(2026, 12, 25, 14, 0, 0).UnixMilli(), Used: 7.5, USD: obsUSD(105.00)},
			{At: readMS, Used: 9.2895, USD: obsUSD(161.11)},
		},
		Members: []Member{
			{Name: "owner@example.invalid", Alias: "主号", At: readMS + 180000, Amount: Amount{Input: 50.0, Output: 30.0, Cache: 42.69}},
			{Name: "m2@example.invalid", Alias: "LDD", At: readMS, Amount: Amount{Input: 20.0, Output: 10.0, Cache: 10.0}},
		},
	}

	// Run structured anomaly audit first (matching agent_api.go / customers.go pipeline).
	qIn := QuotaInput{
		Group:        "Ultra-095",
		Pool:         "Gemini",
		Start:        pool.Start,
		Reset:        pool.Reset,
		CapacityX:    20,
		Used:         pool.Used,
		AtRead:       pool.AtRead,
		Total:        pool.Total,
		Reason:       pool.Reason,
		Owner:        "owner@example.invalid",
		Members:      pool.Members,
		Observations: pool.Observations,
		History:      pool.History,
		reserve:      pool.reserve,
	}
	audit := QuotaAudit{Status: "limited"}
	audit.applyStructuredAnomalies(qIn)
	pool.Audit = &audit
	for _, sig := range audit.Signals {
		if sig.Kind == "estimate_anomaly" {
			t.Fatalf("unexpected false estimate_anomaly at live 8.54%% cleanUsed ($1886 vs pre-reset $2218): %+v", sig)
		}
	}

	// Run local estimate resolution + early-reset summary (without overwriting pool.reserve via disk read).
	estRes := (*Server)(nil).resolvePoolEstimateLocal("Ultra-095", pool)
	applyEstimateToPool(pool, estRes)
	applyEarlyResetCycleSummary(pool, estRes.Value)

	wantLiveSingle := roundMoney2(161.11 / ((9.2895 - 0.75) / 100.0)) // 1886.64
	wantCycleEst := roundMoney2(1063.88 + wantLiveSingle)             // 2950.52

	if math.Abs(pool.SinglePoolEstimate-wantLiveSingle) > 0.05 {
		t.Fatalf("SinglePoolEstimate=%.2f, want 100%% live %.2f", pool.SinglePoolEstimate, wantLiveSingle)
	}
	if math.Abs(pool.CycleEstimate-wantCycleEst) > 0.05 || math.Abs(pool.Estimate-wantCycleEst) > 0.05 {
		t.Fatalf("CycleEstimate=%.2f Estimate=%.2f, want archived+single %.2f", pool.CycleEstimate, pool.Estimate, wantCycleEst)
	}
	if pool.EstimateBasis != EstimateBasisLiveAtRead && pool.EstimateBasis != EstimateBasisAligned && pool.EstimateBasis != EstimateBasisLiveTotal {
		t.Fatalf("EstimateBasis=%q, want live basis (NOT prior_cycle)", pool.EstimateBasis)
	}
	if pool.EstimateBias == EstimateBiasHigh {
		t.Fatalf("EstimateBias=%q (note=%q), must NOT be high when effSingle ($%.2f) < latestArchEst ($2218.54)", pool.EstimateBias, pool.EstimateNote, pool.SinglePoolEstimate)
	}
	if strings.Contains(pool.EstimateNote, "样本积累中") || strings.Contains(pool.EstimateNote, "重置刚起步") || strings.Contains(pool.EstimateNote, earlyResetNoteBlend) {
		t.Fatalf("EstimateNote must have ZERO cold-start/accumulation clamping text at cleanUsed=8.54%%: %q", pool.EstimateNote)
	}
	if !strings.Contains(pool.EstimateNote, "已剔除约 0.75% 活跃预扣") {
		t.Fatalf("EstimateNote lost 0.75%% active reserve deduction note: %q", pool.EstimateNote)
	}
	if !strings.Contains(pool.EstimateNote, "本周期含提前重置 · 重置前归档 $1063.88 + 重置后整窗 $1887 = 合计 $2951") {
		t.Fatalf("EstimateNote missing exact early-reset breakdown suffix: %q", pool.EstimateNote)
	}

	// Verify genuine cold-start (< 1% cleanUsed) still anchors to priorSingleEst with updated text.
	coldPool := &Pool{
		Name:              "Gemini",
		Start:             floorMS,
		CycleStart:        resetMS - weekMS,
		Read:              readMS,
		Reset:             resetMS,
		Used:              testFloatPtr(0.50),
		AtRead:            5.00,
		Total:             Amount{Input: 3.0, Output: 2.0},
		earlyResetFloorMS: floorMS,
		History:           pool.History,
	}
	coldRes := (*Server)(nil).resolvePoolEstimateLocal("Ultra-095", coldPool)
	applyEstimateToPool(coldPool, coldRes)
	applyEarlyResetCycleSummary(coldPool, coldRes.Value)
	if math.Abs(coldPool.SinglePoolEstimate-2218.54) > 0.02 {
		t.Fatalf("cold-start (<1%%) SinglePoolEstimate=%.2f, want anchored 2218.54", coldPool.SinglePoolEstimate)
	}
	if coldPool.EstimateBasis != EstimateBasisPriorCycle {
		t.Fatalf("cold-start (<1%%) EstimateBasis=%q, want prior_cycle", coldPool.EstimateBasis)
	}
	if !strings.Contains(coldPool.EstimateNote, "重置刚起步 (<1%)，暂参考重置前单池基准") {
		t.Fatalf("cold-start (<1%%) EstimateNote=%q, want updated <1%% text", coldPool.EstimateNote)
	}
}

func TestEarlyResetExpiredArchiveClipsByCycleFloorAndMatchesAdvance(t *testing.T) {
	t.Run("single_early_reset_and_pre_reset_only_member", func(t *testing.T) {
		dir := t.TempDir()
		resetMS := bjtTime(2026, 12, 27, 17, 37, 26).UnixMilli()
		nextResetMS := bjtTime(2027, 1, 3, 17, 37, 26).UnixMilli()
		floorExpected := bjtTime(2026, 12, 25, 7, 30, 0).UnixMilli()

		cfg := []group{{
			Name:    "Expired-Single",
			Owner:   "owner@example.invalid",
			Viewers: []string{digest(strings.Repeat("v", 64))},
			Members: []memberSpec{
				{Name: "owner@example.invalid", Alias: "主号"},
				{Name: "preonly@example.invalid", Alias: "仅重置前"},
			},
		}}
		cfgBytes, _ := json.Marshal(cfg)
		srv, err := NewServer(cfgBytes, dir)
		if err != nil {
			t.Fatal(err)
		}

		preAt := bjtTime(2026, 12, 25, 7, 24, 0).UnixMilli()
		postAt := bjtTime(2026, 12, 26, 18, 0, 0).UnixMilli()
		ownerPre := UsageBucket{At: bjtTime(2026, 12, 25, 6, 0, 0).Unix(), Input: 200, Output: 100, Cache: 20}
		ownerPost := UsageBucket{At: bjtTime(2026, 12, 26, 17, 0, 0).Unix(), Input: 40, Output: 20, Cache: 5}
		preOnlyBkt := UsageBucket{At: bjtTime(2026, 12, 25, 5, 0, 0).Unix(), Input: 120, Output: 60, Cache: 10}

		saveWin := func(member string, at int64, w Window) {
			t.Helper()
			if err := srv.save(grant{group: &cfg[0], writer: member}, Snapshot{Basis: Basis, At: at, Windows: []Window{w}}, resetMS-weekMS); err != nil {
				t.Fatalf("save %s failed: %v", member, err)
			}
		}

		// Pre-reset uploads ($320 + $190 = $510 at 50%).
		saveWin("owner@example.invalid", preAt, Window{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: preAt, Reset: resetMS, Used: testFloatPtr(50.0),
			Last: preAt - 1000, AtRead: 320, Buckets: []UsageBucket{ownerPre},
			Amount: Amount{Input: 200, Output: 100, Cache: 20},
		})
		saveWin("preonly@example.invalid", preAt, Window{
			Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: preAt, Reset: resetMS, Used: testFloatPtr(50.0),
			Last: preAt - 1000, AtRead: 190, Buckets: []UsageBucket{preOnlyBkt},
			Amount: Amount{Input: 120, Output: 60, Cache: 10},
		})

		// Official early reset drop 50% -> 0% -> 10%.
		writeOfficialSamples(t, dir, "Expired-Single", "Gemini", []officialQuotaSample{
			{Pool: "Gemini", Reset: resetMS, Read: preAt, Used: 50.0},
			{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 7, 45, 0).UnixMilli(), Used: 0.0},
			{Pool: "Gemini", Reset: resetMS, Read: postAt, Used: 10.0},
		})

		// Post-reset upload: only owner spends $65; preonly has 0 post-reset spend.
		saveWin("owner@example.invalid", postAt, Window{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: postAt, Reset: resetMS, Used: testFloatPtr(10.0),
			Last: postAt - 1000, AtRead: 385, Buckets: []UsageBucket{ownerPre, ownerPost},
			Amount: Amount{Input: 240, Output: 120, Cache: 25},
		})

		// Reconcile before expiry so early_reset archive is created and CycleFloorMS is set.
		if _, err := srv.report(srv.groups["Expired-Single"], bjtTime(2026, 12, 26, 18, 5, 0)); err != nil {
			t.Fatal(err)
		}

		// Now advance clock past cycle.Reset without any new-cycle upload.
		expiredNow := bjtTime(2026, 12, 27, 18, 0, 0)
		rep, err := srv.report(srv.groups["Expired-Single"], expiredNow)
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Pools) != 1 {
			t.Fatalf("got %d pools, want 1", len(rep.Pools))
		}
		pool := rep.Pools[0]
		if pool.Reason != "expired" {
			t.Fatalf("pool.Reason=%q, want %q", pool.Reason, "expired")
		}
		if len(pool.History) != 2 {
			t.Fatalf("len(pool.History)=%d, want 2 (post-reset expired + early_reset)", len(pool.History))
		}

		postHist := pool.History[0]
		preHist := pool.History[1]
		if postHist.Start != floorExpected || postHist.End != resetMS || postHist.Reset != resetMS {
			t.Fatalf("unexpected postHist bounds: start=%d end=%d reset=%d (want floor=%d reset=%d)", postHist.Start, postHist.End, postHist.Reset, floorExpected, resetMS)
		}
		if postHist.Incomplete {
			t.Fatalf("postHist.Incomplete=true, want false (pre-reset-only member key must be preserved)")
		}
		if math.Abs(postHist.USD()-65.0) > 0.01 {
			t.Fatalf("postHist.USD()=%.4f, want 65.00 (must not double-count pre-reset $510)", postHist.USD())
		}
		wantPostEst := roundMoney2(65.0 / 0.10)
		if math.Abs(postHist.Estimate-wantPostEst) > 0.01 {
			t.Fatalf("postHist.Estimate=%.2f, want %.2f (consistent with post-reset USD)", postHist.Estimate, wantPostEst)
		}
		if preHist.Reason != earlyResetReason || math.Abs(preHist.USD()-510.0) > 0.01 {
			t.Fatalf("unexpected preHist: reason=%q usd=%.4f, want early_reset / 510.00", preHist.Reason, preHist.USD())
		}
		if sumUSD := postHist.USD() + preHist.USD(); math.Abs(sumUSD-575.0) > 0.01 {
			t.Fatalf("history sum=%.4f, want true full-week total 575.00", sumUSD)
		}

		// Verify subsequent ledger.advance produces the same archived segment amounts and estimate.
		natAt := bjtTime(2026, 12, 27, 18, 10, 0).UnixMilli()
		if err := srv.save(grant{group: &cfg[0], writer: "owner@example.invalid"}, Snapshot{
			Basis: Basis, At: natAt, Windows: []Window{{
				Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: natAt, Reset: nextResetMS, Used: testFloatPtr(1.0),
				Last: natAt - 1000, AtRead: 10, Amount: Amount{Input: 10},
			}},
		}, nextResetMS-weekMS); err != nil {
			t.Fatal(err)
		}
		repAdv, err := srv.report(srv.groups["Expired-Single"], time.UnixMilli(natAt))
		if err != nil {
			t.Fatal(err)
		}
		advHist := repAdv.Pools[0].History[0]
		if advHist.Start != postHist.Start || advHist.End != postHist.End || advHist.Reset != postHist.Reset ||
			math.Abs(advHist.USD()-postHist.USD()) > 0.01 || math.Abs(advHist.Estimate-postHist.Estimate) > 0.01 {
			t.Fatalf("expired synthetic archive diverged from ledger.advance: expired=%+v advance=%+v", postHist, advHist)
		}
	})

	t.Run("multiple_early_resets_same_cycle", func(t *testing.T) {
		dir := t.TempDir()
		resetMS := bjtTime(2026, 12, 27, 17, 37, 26).UnixMilli()

		cfg := []group{{
			Name:    "Expired-Multi",
			Owner:   "owner@example.invalid",
			Viewers: []string{digest(strings.Repeat("v", 64))},
			Members: []memberSpec{
				{Name: "owner@example.invalid", Alias: "主号"},
				{Name: "early@example.invalid", Alias: "早期成员"},
			},
		}}
		cfgBytes, _ := json.Marshal(cfg)
		srv, err := NewServer(cfgBytes, dir)
		if err != nil {
			t.Fatal(err)
		}

		b1 := UsageBucket{At: bjtTime(2026, 12, 24, 10, 0, 0).Unix(), Input: 100, Output: 50}    // $150
		b2 := UsageBucket{At: bjtTime(2026, 12, 25, 10, 0, 0).Unix(), Input: 200, Output: 50}    // $250
		b3 := UsageBucket{At: bjtTime(2026, 12, 26, 10, 0, 0).Unix(), Input: 30, Output: 10}     // $40
		earlyB1 := UsageBucket{At: bjtTime(2026, 12, 24, 9, 0, 0).Unix(), Input: 50, Output: 10} // $60 (only before 1st reset)

		t1 := bjtTime(2026, 12, 24, 12, 0, 0).UnixMilli()
		t2 := bjtTime(2026, 12, 25, 12, 0, 0).UnixMilli()
		t3 := bjtTime(2026, 12, 26, 12, 0, 0).UnixMilli()
		floor2Expected := bjtTime(2026, 12, 25, 12, 30, 0).UnixMilli()

		if err := srv.save(grant{group: &cfg[0], writer: "early@example.invalid"}, Snapshot{
			Basis: Basis, At: t1, Windows: []Window{{
				Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: t1, Reset: resetMS, Used: testFloatPtr(20.0),
				Last: t1 - 1000, AtRead: 60, Buckets: []UsageBucket{earlyB1}, Amount: Amount{Input: 50, Output: 10},
			}},
		}, resetMS-weekMS); err != nil {
			t.Fatal(err)
		}
		if err := srv.save(grant{group: &cfg[0], writer: "owner@example.invalid"}, Snapshot{
			Basis: Basis, At: t3, Windows: []Window{{
				Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: t3, Reset: resetMS, Used: testFloatPtr(4.0),
				Last: t3 - 1000, AtRead: 440, Buckets: []UsageBucket{b1, b2, b3}, Amount: Amount{Input: 330, Output: 110},
			}},
		}, resetMS-weekMS); err != nil {
			t.Fatal(err)
		}

		writeOfficialSamples(t, dir, "Expired-Multi", "Gemini", []officialQuotaSample{
			{Pool: "Gemini", Reset: resetMS, Read: t1, Used: 20.0},
			{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 24, 12, 40, 0).UnixMilli(), Used: 0.0},
			{Pool: "Gemini", Reset: resetMS, Read: t2, Used: 25.0},
			{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 12, 40, 0).UnixMilli(), Used: 0.0},
			{Pool: "Gemini", Reset: resetMS, Read: t3, Used: 4.0},
		})

		// Query directly at expired time (reconciles both early resets and emits expired archive).
		rep, err := srv.report(srv.groups["Expired-Multi"], bjtTime(2026, 12, 27, 18, 0, 0))
		if err != nil {
			t.Fatal(err)
		}
		pool := rep.Pools[0]
		if pool.Reason != "expired" {
			t.Fatalf("pool.Reason=%q, want expired", pool.Reason)
		}
		if len(pool.History) != 3 {
			t.Fatalf("len(pool.History)=%d, want 3 (final segment + 2 early_reset archives)", len(pool.History))
		}
		finalSeg := pool.History[0]
		if finalSeg.Start != floor2Expected || finalSeg.End != resetMS || finalSeg.Reset != resetMS {
			t.Fatalf("finalSeg bounds mismatch: start=%d end=%d reset=%d (want floor2=%d reset=%d)", finalSeg.Start, finalSeg.End, finalSeg.Reset, floor2Expected, resetMS)
		}
		if finalSeg.Incomplete {
			t.Fatalf("finalSeg.Incomplete=true, want false")
		}
		if math.Abs(finalSeg.USD()-40.0) > 0.01 {
			t.Fatalf("finalSeg.USD()=%.4f, want 40.00", finalSeg.USD())
		}
		wantEst := roundMoney2(40.0 / 0.04)
		if math.Abs(finalSeg.Estimate-wantEst) > 0.01 {
			t.Fatalf("finalSeg.Estimate=%.2f, want %.2f", finalSeg.Estimate, wantEst)
		}
		totalHistoryUSD := pool.History[0].USD() + pool.History[1].USD() + pool.History[2].USD()
		if math.Abs(totalHistoryUSD-500.0) > 0.01 {
			t.Fatalf("totalHistoryUSD=%.4f, want true full-week total 500.00 (210 + 250 + 40)", totalHistoryUSD)
		}
	})

	t.Run("multi_device_member_split_pre_and_post_reset", func(t *testing.T) {
		dir := t.TempDir()
		resetMS := bjtTime(2026, 12, 27, 17, 37, 26).UnixMilli()
		floorExpected := bjtTime(2026, 12, 25, 7, 30, 0).UnixMilli()

		cfg := []group{{
			Name:    "Expired-MultiDev",
			Owner:   "multi@example.invalid",
			Viewers: []string{digest(strings.Repeat("v", 64))},
			Members: []memberSpec{
				{Name: "multi@example.invalid", Alias: "双设备成员"},
				{Name: "preonly@example.invalid", Alias: "仅重置前"},
			},
		}}
		cfgBytes, _ := json.Marshal(cfg)
		srv, err := NewServer(cfgBytes, dir)
		if err != nil {
			t.Fatal(err)
		}

		preAt := bjtTime(2026, 12, 25, 7, 20, 0).UnixMilli()
		postAt := bjtTime(2026, 12, 26, 15, 0, 0).UnixMilli()

		dev1Pre := UsageBucket{At: bjtTime(2026, 12, 25, 5, 0, 0).Unix(), Input: 150, Output: 50}   // $200 on dev-1 (pre-reset only)
		dev2Pre := UsageBucket{At: bjtTime(2026, 12, 25, 6, 0, 0).Unix(), Input: 80, Output: 20}    // $100 on dev-2 (pre-reset)
		dev2Post := UsageBucket{At: bjtTime(2026, 12, 26, 14, 0, 0).Unix(), Input: 50, Output: 25}  // $75 on dev-2 (post-reset)
		preOnlyBkt := UsageBucket{At: bjtTime(2026, 12, 25, 4, 0, 0).Unix(), Input: 60, Output: 40} // $100

		saveDev := func(member, devID string, at int64, w Window) {
			t.Helper()
			if err := srv.saveDevice(grant{group: &cfg[0], writer: member}, devID, Snapshot{Basis: Basis, At: at, Windows: []Window{w}}, resetMS-weekMS); err != nil {
				t.Fatalf("saveDevice %s/%s failed: %v", member, devID, err)
			}
		}

		saveDev("multi@example.invalid", "dev-1", preAt, Window{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: preAt, Reset: resetMS, Used: testFloatPtr(40.0),
			Last: preAt - 1000, AtRead: 200, Buckets: []UsageBucket{dev1Pre}, Amount: Amount{Input: 150, Output: 50},
		})
		saveDev("multi@example.invalid", "dev-2", preAt, Window{
			Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: preAt, Reset: resetMS, Used: testFloatPtr(40.0),
			Last: preAt - 1000, AtRead: 100, Buckets: []UsageBucket{dev2Pre}, Amount: Amount{Input: 80, Output: 20},
		})
		saveDev("preonly@example.invalid", "dev-a", preAt, Window{
			Pool: "Gemini", Codes: []string{"3333333333333333"}, Read: preAt, Reset: resetMS, Used: testFloatPtr(40.0),
			Last: preAt - 1000, AtRead: 100, Buckets: []UsageBucket{preOnlyBkt}, Amount: Amount{Input: 60, Output: 40},
		})

		writeOfficialSamples(t, dir, "Expired-MultiDev", "Gemini", []officialQuotaSample{
			{Pool: "Gemini", Reset: resetMS, Read: preAt, Used: 40.0},
			{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 25, 7, 45, 0).UnixMilli(), Used: 0.0},
			{Pool: "Gemini", Reset: resetMS, Read: postAt, Used: 5.0},
		})

		// Post-reset: dev-2 reports cumulative pre+post; dev-1 never reports post-reset.
		saveDev("multi@example.invalid", "dev-2", postAt, Window{
			Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: postAt, Reset: resetMS, Used: testFloatPtr(5.0),
			Last: postAt - 1000, AtRead: 175, Buckets: []UsageBucket{dev2Pre, dev2Post}, Amount: Amount{Input: 130, Output: 45},
		})

		rep, err := srv.report(srv.groups["Expired-MultiDev"], bjtTime(2026, 12, 27, 18, 0, 0))
		if err != nil {
			t.Fatal(err)
		}
		pool := rep.Pools[0]
		if pool.Reason != "expired" {
			t.Fatalf("pool.Reason=%q, want expired", pool.Reason)
		}
		if len(pool.History) != 2 {
			t.Fatalf("len(pool.History)=%d, want 2", len(pool.History))
		}
		postHist := pool.History[0]
		preHist := pool.History[1]
		if postHist.Start != floorExpected || postHist.End != resetMS || postHist.Reset != resetMS {
			t.Fatalf("postHist bounds mismatch: start=%d end=%d reset=%d", postHist.Start, postHist.End, postHist.Reset)
		}
		if postHist.Incomplete {
			t.Fatalf("postHist.Incomplete=true, want false")
		}
		if math.Abs(postHist.USD()-75.0) > 0.01 {
			t.Fatalf("postHist.USD()=%.4f, want 75.00 (only dev-2 post-reset)", postHist.USD())
		}
		wantPostEst := roundMoney2(75.0 / 0.05)
		if math.Abs(postHist.Estimate-wantPostEst) > 0.01 {
			t.Fatalf("postHist.Estimate=%.2f, want %.2f", postHist.Estimate, wantPostEst)
		}
		if math.Abs(preHist.USD()-400.0) > 0.01 {
			t.Fatalf("preHist.USD()=%.4f, want 400.00 (dev-1 $200 + dev-2 $100 + preonly $100)", preHist.USD())
		}
		if math.Abs(postHist.USD()+preHist.USD()-475.0) > 0.01 {
			t.Fatalf("history sum=%.4f, want 475.00", postHist.USD()+preHist.USD())
		}
	})
}

func TestMemberSideEarlyResetHighWatermarkAndEdgeCases(t *testing.T) {
	resetMS := bjtTime(2026, 12, 27, 17, 37, 26).UnixMilli()
	floorExpected := bjtTime(2026, 12, 25, 7, 30, 0).UnixMilli()
	tHigh := bjtTime(2026, 12, 25, 7, 24, 47).UnixMilli()
	tLow1 := bjtTime(2026, 12, 25, 7, 43, 46).UnixMilli()
	tLow2 := bjtTime(2026, 12, 25, 9, 14, 0).UnixMilli()

	t.Run("two_consecutive_low_reads_without_official_snapshots", func(t *testing.T) {
		dir := t.TempDir()
		owner := "owner@example.invalid"
		member := "m1@example.invalid"
		cfg := []group{{
			Name:    "Fallback-01",
			Owner:   owner,
			Viewers: []string{digest(strings.Repeat("v", 64))},
			Members: []memberSpec{
				{Name: owner, Alias: "主号"},
				{Name: member, Alias: "成员A", QuotaLimitX: 3},
			},
		}}
		cfgBytes, _ := json.Marshal(cfg)
		srv, err := NewServer(cfgBytes, dir)
		if err != nil {
			t.Fatal(err)
		}
		srv.capacities = map[string]map[string]float64{
			"Fallback-01": {"Gemini": 20},
		}
		srv.Now = func() time.Time { return time.UnixMilli(tLow2) }

		saveWin := func(email string, at int64, w Window) {
			t.Helper()
			if err := srv.save(grant{group: &cfg[0], writer: email}, Snapshot{
				Basis: Basis, At: at, Windows: []Window{w},
			}, resetMS-weekMS); err != nil {
				t.Fatalf("save %s failed: %v", email, err)
			}
		}

		ownerPre := UsageBucket{At: bjtTime(2026, 12, 25, 7, 0, 0).Unix(), Input: 400.0, Output: 200.0, Cache: 30.946}
		ownerPost := UsageBucket{At: bjtTime(2026, 12, 25, 9, 0, 0).Unix(), Input: 3.0, Output: 1.5, Cache: 0.5}
		m1Pre := UsageBucket{At: bjtTime(2026, 12, 25, 6, 0, 0).Unix(), Input: 100.0, Output: 50.0, Cache: 14.2019}

		// High-watermark pre-reset readings (no official quota JSONL files exist).
		saveWin(owner, tHigh, Window{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: tHigh, Reset: resetMS, Used: testFloatPtr(47.954),
			Last: tHigh - 1000, AtRead: 630.946, Buckets: []UsageBucket{ownerPre},
			Amount: Amount{Input: 400.0, Output: 200.0, Cache: 30.946},
		})
		saveWin(member, tHigh, Window{
			Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: tHigh, Reset: resetMS, Used: testFloatPtr(47.954),
			Last: tHigh - 2000, AtRead: 164.2019, Buckets: []UsageBucket{m1Pre},
			Amount: Amount{Input: 100.0, Output: 50.0, Cache: 14.2019},
		})

		// First low reading: opens pending confirmation window and preserves high-watermark baseline.
		saveWin(owner, tLow1, Window{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: tLow1, Reset: resetMS, Used: testFloatPtr(0.0),
			Last: tHigh - 1000, AtRead: 630.946, Buckets: []UsageBucket{ownerPre},
			Amount: Amount{Input: 400.0, Output: 200.0, Cache: 30.946},
		})

		persisted, err := srv.read(srv.path("Fallback-01"))
		if err != nil {
			t.Fatal(err)
		}
		book := persisted["Gemini"]
		if len(book.History) != 0 || book.Current.CycleFloorMS != 0 {
			t.Fatalf("first low read must not split yet: history=%d floor=%d", len(book.History), book.Current.CycleFloorMS)
		}
		if book.Current.PendingLowAt != tLow1 || book.Current.PendingLowMin != 0.0 ||
			book.Current.PendingHighRead != tHigh || math.Abs(book.Current.PendingHighUsed-47.954) > 1e-6 {
			t.Fatalf("unexpected pending state after first low read: %+v", book.Current)
		}
		if math.Abs(book.Current.Used-47.954) > 1e-6 || book.Current.Read != tHigh || book.Current.Recovered {
			t.Fatalf("first low read must preserve high watermark and Recovered=false: used=%.4f read=%d recovered=%v",
				book.Current.Used, book.Current.Read, book.Current.Recovered)
		}

		// Second consecutive low reading: confirms early reset and archives pre-reset usage.
		saveWin(owner, tLow2, Window{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: tLow2, Reset: resetMS, Used: testFloatPtr(1.95),
			Last: tLow2 - 1000, AtRead: 635.946, Buckets: []UsageBucket{ownerPre, ownerPost},
			Amount: Amount{Input: 403.0, Output: 201.5, Cache: 31.446},
		})

		persisted, err = srv.read(srv.path("Fallback-01"))
		if err != nil {
			t.Fatal(err)
		}
		book = persisted["Gemini"]
		if book.Current.CycleFloorMS != floorExpected {
			t.Fatalf("CycleFloorMS=%d, want %d", book.Current.CycleFloorMS, floorExpected)
		}
		if book.Current.PendingLowAt != 0 || book.Current.PendingLowMin != 0 ||
			book.Current.PendingHighRead != 0 || book.Current.PendingHighUsed != 0 {
			t.Fatalf("pending fields not cleared after confirmation: %+v", book.Current)
		}
		if len(book.History) != 1 {
			t.Fatalf("got %d history archives, want 1", len(book.History))
		}
		h := book.History[0]
		if h.Reason != earlyResetReason || h.Reset != resetMS || h.End != floorExpected {
			t.Fatalf("unexpected archive header: reason=%q reset=%d end=%d (want %d)", h.Reason, h.Reset, h.End, floorExpected)
		}
		if math.Abs(h.PrevUsed-47.954) > 1e-6 {
			t.Fatalf("archive PrevUsed=%.4f, want 47.954", h.PrevUsed)
		}
		wantPreUSD := 630.946 + 164.2019
		wantEst := roundMoney2(wantPreUSD / (47.954 / 100.0))
		if math.Abs(h.Estimate-wantEst) > 0.05 {
			t.Fatalf("archive Estimate=%.2f, want %.2f", h.Estimate, wantEst)
		}
		if len(h.Members) != 2 {
			t.Fatalf("archive Members count=%d, want 2: %+v", len(h.Members), h.Members)
		}
		byAlias := map[string]ArchivedMember{}
		for _, m := range h.Members {
			byAlias[m.Alias] = m
		}
		if math.Abs(byAlias["主号"].USD()-630.946) > 0.01 || math.Abs(byAlias["成员A"].USD()-164.2019) > 0.01 {
			t.Fatalf("unexpected archived member breakdown: %+v", byAlias)
		}
	})

	t.Run("rebound_reading_clears_pending_state", func(t *testing.T) {
		book := &ledger{Current: newPeriod(resetMS)}
		grp := &group{Members: []memberSpec{{Name: "m1"}}}
		memberKey := digest("m1")
		bPre := UsageBucket{At: bjtTime(2026, 12, 25, 7, 0, 0).Unix(), Input: 100}
		book.acceptDeviceWithSince(memberKey, "dev1", tHigh, Window{
			Pool: "Gemini", Read: tHigh, Reset: resetMS, Used: testFloatPtr(40.0),
			Last: tHigh - 1000, AtRead: 100, Buckets: []UsageBucket{bPre}, Amount: Amount{Input: 100},
		}, 0)
		book.acceptDeviceWithSince(memberKey, "dev1", tLow1, Window{
			Pool: "Gemini", Read: tLow1, Reset: resetMS, Used: testFloatPtr(1.0),
			Last: tHigh - 1000, AtRead: 100, Buckets: []UsageBucket{bPre}, Amount: Amount{Input: 100},
		}, 0)
		if book.Current.PendingLowAt != tLow1 || book.Current.PendingHighRead != tHigh || book.Current.PendingHighUsed != 40.0 {
			t.Fatalf("expected pending state set, got %+v", book.Current)
		}
		if book.Current.Used != 40.0 || book.Current.Read != tHigh || book.Current.Recovered {
			t.Fatalf("first low read must preserve high watermark and Recovered=false: used=%.4f read=%d recovered=%v",
				book.Current.Used, book.Current.Read, book.Current.Recovered)
		}
		// Rebound reading > 5% cancels false alarm.
		book.acceptDeviceWithSince(memberKey, "dev1", tLow2, Window{
			Pool: "Gemini", Read: tLow2, Reset: resetMS, Used: testFloatPtr(42.0),
			Last: tHigh - 1000, AtRead: 100, Buckets: []UsageBucket{bPre}, Amount: Amount{Input: 100},
		}, 0)
		if len(book.History) != 0 || book.Current.CycleFloorMS != 0 {
			t.Fatalf("rebound reading falsely triggered reset: history=%d floor=%d", len(book.History), book.Current.CycleFloorMS)
		}
		if book.Current.PendingLowAt != 0 || book.Current.PendingLowMin != 0 ||
			book.Current.PendingHighRead != 0 || book.Current.PendingHighUsed != 0 {
			t.Fatalf("rebound reading did not clear pending fields: %+v", book.Current)
		}
		if book.Current.Used != 42.0 || book.Current.Read != tLow2 || book.Current.Recovered {
			t.Fatalf("rebound reading must update watermark and keep Recovered=false: used=%.4f read=%d recovered=%v",
				book.Current.Used, book.Current.Read, book.Current.Recovered)
		}
		pool := book.reportWithFresh("Gemini", grp, tLow2, freshMS)
		if pool.Reason == "recovered" || pool.Reason != "" {
			t.Fatalf("rebound reportWithFresh unexpectedly skipped estimate: reason=%q estimate=%.2f", pool.Reason, pool.Estimate)
		}
		wantEst := 100.0 * 100.0 / 42.0
		if math.Abs(pool.Estimate-wantEst) > 0.01 {
			t.Fatalf("rebound reportWithFresh estimate=%.2f, want %.2f", pool.Estimate, wantEst)
		}
	})

	t.Run("duplicate_out_of_order_and_conflict_reads_do_not_trigger_or_clear", func(t *testing.T) {
		book := &ledger{Current: newPeriod(resetMS)}
		bPre := UsageBucket{At: bjtTime(2026, 12, 25, 7, 0, 0).Unix(), Input: 100}
		book.acceptDeviceWithSince("m1", "dev1", tHigh, Window{
			Pool: "Gemini", Read: tHigh, Reset: resetMS, Used: testFloatPtr(40.0),
			Buckets: []UsageBucket{bPre}, Amount: Amount{Input: 100},
		}, 0)
		book.acceptDeviceWithSince("m1", "dev1", tLow1, Window{
			Pool: "Gemini", Read: tLow1, Reset: resetMS, Used: testFloatPtr(1.0),
			Buckets: []UsageBucket{bPre}, Amount: Amount{Input: 100},
		}, 0)

		// Duplicate Read == PendingLowAt from another member must not trigger.
		book.acceptDeviceWithSince("m2", "dev1", tLow1+1000, Window{
			Pool: "Gemini", Read: tLow1, Reset: resetMS, Used: testFloatPtr(1.0),
			Buckets: []UsageBucket{bPre}, Amount: Amount{Input: 100},
		}, 0)
		// Out-of-order Read < PendingLowAt must not trigger or clear.
		book.acceptDeviceWithSince("m2", "dev2", tLow1+2000, Window{
			Pool: "Gemini", Read: tLow1 - 5000, Reset: resetMS, Used: testFloatPtr(35.0),
			Buckets: []UsageBucket{bPre}, Amount: Amount{Input: 100},
		}, 0)
		if book.Current.Used != 40.0 || book.Current.Read != tHigh || book.Current.Recovered {
			t.Fatalf("duplicate/out-of-order reads mutated watermark or Recovered: used=%.4f read=%d recovered=%v",
				book.Current.Used, book.Current.Read, book.Current.Recovered)
		}
		// Conflicting low reading must not trigger.
		book.acceptDeviceWithSince("m1", "dev1", tLow1+3000, Window{
			Pool: "Gemini", Read: tLow1 + 3000, Reset: resetMS, Used: testFloatPtr(0.5), Conflict: true,
			Buckets: []UsageBucket{bPre}, Amount: Amount{Input: 100},
		}, 0)
		// Conflicting high reading must not clear pending window.
		book.acceptDeviceWithSince("m1", "dev1", tLow1+4000, Window{
			Pool: "Gemini", Read: tLow1 + 4000, Reset: resetMS, Used: testFloatPtr(45.0), Conflict: true,
			Buckets: []UsageBucket{bPre}, Amount: Amount{Input: 100},
		}, 0)

		if len(book.History) != 0 || book.Current.CycleFloorMS != 0 {
			t.Fatalf("duplicate/out-of-order/conflict reads falsely triggered reset")
		}
		if book.Current.PendingLowAt != tLow1 || book.Current.PendingHighRead != tHigh || book.Current.PendingHighUsed != 40.0 {
			t.Fatalf("pending window unexpectedly mutated: %+v", book.Current)
		}
		if book.Current.Used != 40.0 || book.Current.Read != tHigh || book.Current.Recovered {
			t.Fatalf("conflict reads during pending mutated watermark or Recovered: used=%.4f read=%d recovered=%v",
				book.Current.Used, book.Current.Read, book.Current.Recovered)
		}

		// Subsequent valid low reading confirms early reset.
		book.acceptDeviceWithSince("m1", "dev1", tLow2, Window{
			Pool: "Gemini", Read: tLow2, Reset: resetMS, Used: testFloatPtr(2.0),
			Buckets: []UsageBucket{bPre}, Amount: Amount{Input: 100},
		}, 0)
		if len(book.History) != 1 || book.Current.CycleFloorMS != floorExpected {
			t.Fatalf("valid second low read failed to trigger reset: history=%d floor=%d", len(book.History), book.Current.CycleFloorMS)
		}
		if book.Current.PendingLowAt != 0 || book.Current.PendingHighRead != 0 || book.Current.PendingHighUsed != 0 {
			t.Fatalf("pending fields not cleared after confirmation: %+v", book.Current)
		}
		if book.Current.Used != 2.0 || book.Current.Read != tLow2 || book.Current.Recovered || book.Current.Conflict {
			t.Fatalf("confirmed early reset left unexpected cycle state: used=%.4f read=%d recovered=%v conflict=%v",
				book.Current.Used, book.Current.Read, book.Current.Recovered, book.Current.Conflict)
		}
	})

	t.Run("legacy_persisted_pending_without_high_watermark", func(t *testing.T) {
		book := &ledger{Current: newPeriod(resetMS)}
		book.Current.Read = tLow1
		book.Current.Used = 1.0
		book.Current.PendingLowAt = tLow1
		book.Current.PendingLowMin = 1.0
		// PendingHighRead and PendingHighUsed are 0 (legacy persisted ledger).

		// A low reading must NOT trigger early reset because PendingHighUsed == 0.
		book.acceptDeviceWithSince("m1", "dev1", tLow2, Window{
			Pool: "Gemini", Read: tLow2, Reset: resetMS, Used: testFloatPtr(1.5),
		}, 0)
		if len(book.History) != 0 || book.Current.CycleFloorMS != 0 {
			t.Fatalf("legacy pending state falsely triggered reset")
		}

		// A subsequent high reading clears the stale pending fields.
		tRebound := tLow2 + 60_000
		book.acceptDeviceWithSince("m1", "dev1", tRebound, Window{
			Pool: "Gemini", Read: tRebound, Reset: resetMS, Used: testFloatPtr(20.0),
		}, 0)
		if book.Current.PendingLowAt != 0 || book.Current.PendingLowMin != 0 ||
			book.Current.PendingHighRead != 0 || book.Current.PendingHighUsed != 0 {
			t.Fatalf("stale legacy pending fields not cleared on high read: %+v", book.Current)
		}
	})

	t.Run("official_snapshot_reconcile_clears_member_pending_state", func(t *testing.T) {
		dir := t.TempDir()
		owner := "owner@example.invalid"
		cfg := []group{{
			Name:    "Official-First",
			Owner:   owner,
			Viewers: []string{digest(strings.Repeat("v", 64))},
			Members: []memberSpec{{Name: owner, Alias: "主号"}},
		}}
		cfgBytes, _ := json.Marshal(cfg)
		srv, err := NewServer(cfgBytes, dir)
		if err != nil {
			t.Fatal(err)
		}
		srv.Now = func() time.Time { return time.UnixMilli(tLow2) }

		saveWin := func(at int64, w Window) {
			t.Helper()
			if err := srv.save(grant{group: &cfg[0], writer: owner}, Snapshot{
				Basis: Basis, At: at, Windows: []Window{w},
			}, resetMS-weekMS); err != nil {
				t.Fatalf("save failed: %v", err)
			}
		}

		bPre := UsageBucket{At: bjtTime(2026, 12, 25, 7, 0, 0).Unix(), Input: 200}
		bPost := UsageBucket{At: bjtTime(2026, 12, 25, 9, 0, 0).Unix(), Input: 5}

		// Member uploads high reading, then first low reading (opens pending window).
		saveWin(tHigh, Window{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: tHigh, Reset: resetMS, Used: testFloatPtr(45.0),
			Last: tHigh - 1000, AtRead: 200, Buckets: []UsageBucket{bPre}, Amount: Amount{Input: 200},
		})
		saveWin(tLow1, Window{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: tLow1, Reset: resetMS, Used: testFloatPtr(0.0),
			Last: tHigh - 1000, AtRead: 200, Buckets: []UsageBucket{bPre}, Amount: Amount{Input: 200},
		})

		// Official snapshots arrive before the member's second low reading.
		writeOfficialSamples(t, dir, "Official-First", "Gemini", []officialQuotaSample{
			{Pool: "Gemini", Reset: resetMS, Read: tHigh, Used: 45.0},
			{Pool: "Gemini", Reset: resetMS, Read: tLow1, Used: 0.0},
		})

		// Member's second low reading runs reconcileLedgerEarlyResets first, which must
		// split once and clear all 4 Pending* fields so acceptDeviceWithSince does not double-split.
		saveWin(tLow2, Window{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: tLow2, Reset: resetMS, Used: testFloatPtr(1.5),
			Last: tLow2 - 1000, AtRead: 205, Buckets: []UsageBucket{bPre, bPost}, Amount: Amount{Input: 205},
		})

		persisted, err := srv.read(srv.path("Official-First"))
		if err != nil {
			t.Fatal(err)
		}
		book := persisted["Gemini"]
		if len(book.History) != 1 {
			t.Fatalf("got %d archives, want 1 (no duplicate split)", len(book.History))
		}
		if book.Current.CycleFloorMS != floorExpected {
			t.Fatalf("CycleFloorMS=%d, want %d", book.Current.CycleFloorMS, floorExpected)
		}
		if book.Current.PendingLowAt != 0 || book.Current.PendingLowMin != 0 ||
			book.Current.PendingHighRead != 0 || book.Current.PendingHighUsed != 0 {
			t.Fatalf("pending fields not cleared after official reconcile: %+v", book.Current)
		}
	})
}

func TestEarlyResetNoDuplicateOnStaggeredOfficialAndMemberReads(t *testing.T) {
	t.Run("staggered_official_and_member_reads_ultra_jiayinli1839", func(t *testing.T) {
		dir := t.TempDir()
		resetMS := time.Date(2027, 1, 4, 3, 42, 4, 0, time.UTC).UnixMilli()
		floor0530 := bjtTime(2026, 12, 29, 5, 30, 0).UnixMilli()

		cfg := []group{{
			Name:    "Ultra-jiayinli1839",
			Owner:   "owner@example.invalid",
			Viewers: []string{digest(strings.Repeat("v", 64))},
			Members: []memberSpec{
				{Name: "owner@example.invalid", Alias: "主号"},
				{Name: "m1@example.invalid", Alias: "cf0f90c1"},
				{Name: "m2@example.invalid", Alias: "38261499"},
			},
		}}
		cfgBytes, _ := json.Marshal(cfg)
		srv, err := NewServer(cfgBytes, dir)
		if err != nil {
			t.Fatal(err)
		}
		srv.capacities = map[string]map[string]float64{"Ultra-jiayinli1839": {"Gemini": 20}}
		now := bjtTime(2026, 12, 29, 5, 50, 0)
		srv.Now = func() time.Time { return now }

		saveWin := func(email string, at int64, w Window) {
			t.Helper()
			if err := srv.save(grant{group: &cfg[0], writer: email}, Snapshot{
				Basis: Basis, At: at, Windows: []Window{w},
			}, resetMS-weekMS); err != nil {
				t.Fatalf("save %s failed: %v", email, err)
			}
		}

		preBkt := UsageBucket{At: bjtTime(2026, 12, 28, 22, 0, 0).Unix(), Input: 132.43, Output: 65.87, Cache: 71.21}
		// Official pre-reset read at 04:38:25 (14.0171%).
		writeOfficialSamples(t, dir, "Ultra-jiayinli1839", "Gemini", []officialQuotaSample{
			{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 29, 4, 38, 25).UnixMilli(), Used: 14.0171},
		})
		// Members upload pre-reset reads at 04:53:54 and 05:12:42 (14.05%).
		tM1Pre := bjtTime(2026, 12, 29, 4, 53, 54).UnixMilli()
		tM2Pre := bjtTime(2026, 12, 29, 5, 12, 42).UnixMilli()
		saveWin("m1@example.invalid", tM1Pre, Window{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: tM1Pre, Reset: resetMS, Used: testFloatPtr(14.05),
			Last: bjtTime(2026, 12, 28, 22, 10, 0).UnixMilli(), AtRead: 269.51, Buckets: []UsageBucket{preBkt},
			Amount: Amount{Input: 132.43, Output: 65.87, Cache: 71.21},
		})
		saveWin("m2@example.invalid", tM2Pre, Window{
			Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: tM2Pre, Reset: resetMS, Used: testFloatPtr(14.05),
		})

		// Official post-reset read arrives after ~05:30 reset (05:38:25, 0%).
		writeOfficialSamples(t, dir, "Ultra-jiayinli1839", "Gemini", []officialQuotaSample{
			{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 29, 5, 38, 25).UnixMilli(), Used: 0.0},
		})

		// Reconcile on report (or next upload) before members finish reporting post-reset low reads.
		if _, err := srv.report(srv.groups["Ultra-jiayinli1839"], bjtTime(2026, 12, 29, 5, 39, 0)); err != nil {
			t.Fatal(err)
		}

		// Member m1 uploads post-reset low reads (05:33:37 and 05:40:00, used=0%),
		// while stale m2 keeps uploading At=05:47:46 with stale Read=05:12:42, Used=14.05%.
		tM1Low1 := bjtTime(2026, 12, 29, 5, 33, 37).UnixMilli()
		tM1Low2 := bjtTime(2026, 12, 29, 5, 40, 0).UnixMilli()
		saveWin("m1@example.invalid", bjtTime(2026, 12, 29, 5, 39, 30).UnixMilli(), Window{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: tM1Low1, Reset: resetMS, Used: testFloatPtr(0.0),
			Last: bjtTime(2026, 12, 28, 22, 10, 0).UnixMilli(), AtRead: 269.51, Buckets: []UsageBucket{preBkt},
			Amount: Amount{Input: 132.43, Output: 65.87, Cache: 71.21},
		})
		saveWin("m1@example.invalid", tM1Low2, Window{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: tM1Low2, Reset: resetMS, Used: testFloatPtr(0.0),
			Last: bjtTime(2026, 12, 28, 22, 10, 0).UnixMilli(), AtRead: 269.51, Buckets: []UsageBucket{preBkt},
			Amount: Amount{Input: 132.43, Output: 65.87, Cache: 71.21},
		})
		saveWin("m2@example.invalid", bjtTime(2026, 12, 29, 5, 47, 46).UnixMilli(), Window{
			Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: tM2Pre, Reset: resetMS, Used: testFloatPtr(14.05),
		})

		rep, err := srv.report(srv.groups["Ultra-jiayinli1839"], now)
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Pools) != 1 {
			t.Fatalf("got %d pools, want 1", len(rep.Pools))
		}
		pool := rep.Pools[0]
		srv.enrichMemberMetrics("Ultra-jiayinli1839", &pool)
		if pool.EarlyResetCount != 1 {
			t.Fatalf("EarlyResetCount=%d, want 1 (earlyResets=%v, history=%+v)", pool.EarlyResetCount, pool.EarlyResets, pool.History)
		}
		if len(pool.EarlyResets) != 1 || pool.EarlyResets[0] != floor0530 {
			t.Fatalf("EarlyResets=%v, want [%d]", pool.EarlyResets, floor0530)
		}
		if len(pool.History) != 1 || pool.History[0].Reason != earlyResetReason {
			t.Fatalf("len(History)=%d, want 1 early_reset archive: %+v", len(pool.History), pool.History)
		}
		if math.Abs(pool.History[0].USD()-269.51) > 0.02 {
			t.Fatalf("History[0].USD()=%.4f, want 269.51", pool.History[0].USD())
		}
		persisted, err := srv.read(srv.path("Ultra-jiayinli1839"))
		if err != nil {
			t.Fatal(err)
		}
		book := persisted["Gemini"]
		if book.Current.Recovered {
			t.Fatalf("stale pre-reset member upload falsely set Current.Recovered=true")
		}
		if book.Current.Used != 0.0 {
			t.Fatalf("Current.Used=%.4f, want 0.0", book.Current.Used)
		}
	})

	t.Run("staggered_official_and_member_reads_ultra_095", func(t *testing.T) {
		dir := t.TempDir()
		resetMS := time.Date(2027, 1, 3, 9, 37, 26, 0, time.UTC).UnixMilli()
		floor0530 := bjtTime(2026, 12, 29, 5, 30, 0).UnixMilli()

		cfg := []group{{
			Name:    "Ultra-095",
			Owner:   "owner@example.invalid",
			Viewers: []string{digest(strings.Repeat("v", 64))},
			Members: []memberSpec{
				{Name: "owner@example.invalid", Alias: "主号"},
				{Name: "m1@example.invalid", Alias: "8182bf78"},
			},
		}}
		cfgBytes, _ := json.Marshal(cfg)
		srv, err := NewServer(cfgBytes, dir)
		if err != nil {
			t.Fatal(err)
		}
		srv.capacities = map[string]map[string]float64{"Ultra-095": {"Gemini": 20}}
		now := bjtTime(2026, 12, 29, 6, 0, 0)
		srv.Now = func() time.Time { return now }

		saveWin := func(email string, at int64, w Window) {
			t.Helper()
			if err := srv.save(grant{group: &cfg[0], writer: email}, Snapshot{
				Basis: Basis, At: at, Windows: []Window{w},
			}, resetMS-weekMS); err != nil {
				t.Fatalf("save %s failed: %v", email, err)
			}
		}

		bktEarly := UsageBucket{At: bjtTime(2026, 12, 28, 20, 0, 0).Unix(), Input: 500, Output: 200, Cache: 100}
		// Spend occurring in 05:00-05:30 BEFORE the 05:30 reset (while member still saw 39.04% at 05:28:19).
		bktBeforeReset := UsageBucket{At: bjtTime(2026, 12, 29, 5, 0, 0).Unix(), Input: 10, Output: 2, Cache: 0}

		// Official pre-reset read at 04:05:11 (38.9199%).
		writeOfficialSamples(t, dir, "Ultra-095", "Gemini", []officialQuotaSample{
			{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 29, 4, 5, 11).UnixMilli(), Used: 38.9199},
		})
		// Member uploads pre-reset reads up to 05:28:19 (39.040303%).
		tPre := bjtTime(2026, 12, 29, 5, 28, 19).UnixMilli()
		saveWin("m1@example.invalid", tPre, Window{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: tPre, Reset: resetMS, Used: testFloatPtr(39.040303),
			Last: bjtTime(2026, 12, 29, 5, 10, 0).UnixMilli(), AtRead: 812, Buckets: []UsageBucket{bktEarly, bktBeforeReset},
			Amount: Amount{Input: 510, Output: 202, Cache: 100},
		})

		// Official post-reset read at 05:35:00 (0%).
		writeOfficialSamples(t, dir, "Ultra-095", "Gemini", []officialQuotaSample{
			{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 29, 5, 35, 0).UnixMilli(), Used: 0.0},
		})

		// Stale upload at 05:44:03 still carrying Read=05:28:19, Used=39.040303%,
		// triggers reconcileLedgerEarlyResets inside srv.save first.
		saveWin("m1@example.invalid", bjtTime(2026, 12, 29, 5, 44, 03).UnixMilli(), Window{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: tPre, Reset: resetMS, Used: testFloatPtr(39.040303),
			Last: bjtTime(2026, 12, 29, 5, 10, 0).UnixMilli(), AtRead: 812, Buckets: []UsageBucket{bktEarly, bktBeforeReset},
			Amount: Amount{Input: 510, Output: 202, Cache: 100},
		})
		// Member then gets post-reset reads at 05:49:21 (0%) and 05:54:21 (0%).
		tLow1 := bjtTime(2026, 12, 29, 5, 49, 21).UnixMilli()
		tLow2 := bjtTime(2026, 12, 29, 5, 54, 21).UnixMilli()
		for _, ts := range []int64{tLow1, tLow2} {
			saveWin("m1@example.invalid", ts, Window{
				Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: ts, Reset: resetMS, Used: testFloatPtr(0.0),
				Last: bjtTime(2026, 12, 29, 5, 10, 0).UnixMilli(), AtRead: 812, Buckets: []UsageBucket{bktEarly, bktBeforeReset},
				Amount: Amount{Input: 510, Output: 202, Cache: 100},
			})
		}

		rep, err := srv.report(srv.groups["Ultra-095"], now)
		if err != nil {
			t.Fatal(err)
		}
		pool := rep.Pools[0]
		srv.enrichMemberMetrics("Ultra-095", &pool)
		if pool.EarlyResetCount != 1 {
			t.Fatalf("EarlyResetCount=%d, want 1 (earlyResets=%v, history=%+v)", pool.EarlyResetCount, pool.EarlyResets, pool.History)
		}
		if len(pool.EarlyResets) != 1 || pool.EarlyResets[0] != floor0530 {
			t.Fatalf("EarlyResets=%v, want [%d]", pool.EarlyResets, floor0530)
		}
		if len(pool.History) != 1 || math.Abs(pool.History[0].USD()-812.0) > 0.02 {
			t.Fatalf("expected single pre-reset archive with $812 (including 05:00 bucket), got %+v", pool.History)
		}
		if pool.Total.USD() > 0.01 {
			t.Fatalf("post-reset pool.Total.USD()=%.4f, want 0 (05:00 pre-reset bucket must not leak)", pool.Total.USD())
		}
	})

	t.Run("official_reconciles_before_late_stale_member_upload", func(t *testing.T) {
		dir := t.TempDir()
		resetMS := time.Date(2027, 1, 3, 9, 37, 26, 0, time.UTC).UnixMilli()

		cfg := []group{{
			Name:    "Late-Stale",
			Owner:   "owner@example.invalid",
			Viewers: []string{digest(strings.Repeat("v", 64))},
			Members: []memberSpec{{Name: "owner@example.invalid", Alias: "主号"}},
		}}
		cfgBytes, _ := json.Marshal(cfg)
		srv, err := NewServer(cfgBytes, dir)
		if err != nil {
			t.Fatal(err)
		}
		srv.Now = func() time.Time { return bjtTime(2026, 12, 29, 6, 0, 0) }
		saveWin := func(at int64, w Window) {
			t.Helper()
			if err := srv.save(grant{group: &cfg[0], writer: "owner@example.invalid"}, Snapshot{
				Basis: Basis, At: at, Windows: []Window{w},
			}, resetMS-weekMS); err != nil {
				t.Fatalf("save failed: %v", err)
			}
		}

		// Initial member upload at 04:05:11 (38.92%).
		t0 := bjtTime(2026, 12, 29, 4, 5, 11).UnixMilli()
		saveWin(t0, Window{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: t0, Reset: resetMS, Used: testFloatPtr(38.92),
			Amount: Amount{Input: 400}, Buckets: []UsageBucket{{At: bjtTime(2026, 12, 29, 3, 30, 0).Unix(), Input: 400}},
		})
		// Official detects reset at 05:35:00 -> reconciles with FloorMS=04:30:00, FirstRead=05:35:00.
		writeOfficialSamples(t, dir, "Late-Stale", "Gemini", []officialQuotaSample{
			{Pool: "Gemini", Reset: resetMS, Read: t0, Used: 38.92},
			{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 29, 5, 35, 0).UnixMilli(), Used: 0.0},
		})
		if _, err := srv.report(srv.groups["Late-Stale"], bjtTime(2026, 12, 29, 5, 36, 0)); err != nil {
			t.Fatal(err)
		}
		// Late stale member upload arrives at 05:44:03 with Read=05:28:19 (inside [04:30, 05:35)!), Used=39.04%,
		// followed by two post-reset reads at 05:49:21 and 05:54:21 (0%).
		saveWin(bjtTime(2026, 12, 29, 5, 44, 3).UnixMilli(), Window{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: bjtTime(2026, 12, 29, 5, 28, 19).UnixMilli(), Reset: resetMS, Used: testFloatPtr(39.04),
			Amount: Amount{Input: 400}, Buckets: []UsageBucket{{At: bjtTime(2026, 12, 29, 3, 30, 0).Unix(), Input: 400}},
		})
		for _, ts := range []int64{bjtTime(2026, 12, 29, 5, 49, 21).UnixMilli(), bjtTime(2026, 12, 29, 5, 54, 21).UnixMilli()} {
			saveWin(ts, Window{
				Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: ts, Reset: resetMS, Used: testFloatPtr(0.0),
				Amount: Amount{Input: 400}, Buckets: []UsageBucket{{At: bjtTime(2026, 12, 29, 3, 30, 0).Unix(), Input: 400}},
			})
		}

		persisted, err := srv.read(srv.path("Late-Stale"))
		if err != nil {
			t.Fatal(err)
		}
		book := persisted["Gemini"]
		if len(book.History) != 1 {
			t.Fatalf("len(History)=%d, want 1 (no duplicate): %+v", len(book.History), book.History)
		}
		if book.Current.Recovered {
			t.Fatalf("late pre-reset read in [CycleFloorMS, FirstLowReadMS) falsely set Current.Recovered=true")
		}
	})

	t.Run("member_fallback_first_then_official_with_staggered_high_read", func(t *testing.T) {
		dir := t.TempDir()
		resetMS := time.Date(2027, 1, 3, 9, 37, 26, 0, time.UTC).UnixMilli()
		floor0500 := bjtTime(2026, 12, 29, 5, 0, 0).UnixMilli()

		cfg := []group{{
			Name:    "Member-First",
			Owner:   "owner@example.invalid",
			Viewers: []string{digest(strings.Repeat("v", 64))},
			Members: []memberSpec{{Name: "owner@example.invalid", Alias: "主号"}},
		}}
		cfgBytes, _ := json.Marshal(cfg)
		srv, err := NewServer(cfgBytes, dir)
		if err != nil {
			t.Fatal(err)
		}
		srv.Now = func() time.Time { return bjtTime(2026, 12, 29, 6, 20, 0) }
		saveWin := func(at int64, w Window) {
			t.Helper()
			if err := srv.save(grant{group: &cfg[0], writer: "owner@example.invalid"}, Snapshot{
				Basis: Basis, At: at, Windows: []Window{w},
			}, resetMS-weekMS); err != nil {
				t.Fatalf("save failed: %v", err)
			}
		}

		// Official had a pre-reset high read at 05:15:00 (39.04%), while member's last high read was 04:45:00 (38.9%).
		writeOfficialSamples(t, dir, "Member-First", "Gemini", []officialQuotaSample{
			{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 29, 5, 15, 0).UnixMilli(), Used: 39.04},
		})
		tHigh := bjtTime(2026, 12, 29, 4, 45, 0).UnixMilli()
		saveWin(tHigh, Window{
			Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: tHigh, Reset: resetMS, Used: testFloatPtr(38.9),
			Amount: Amount{Input: 400}, Buckets: []UsageBucket{{At: bjtTime(2026, 12, 29, 4, 0, 0).Unix(), Input: 400}},
		})
		// Member observes two consecutive post-reset low reads BEFORE official polls again:
		// member-side fallback fires with FloorMS=05:00:00, FirstLowReadMS=05:33:00.
		for _, ts := range []int64{bjtTime(2026, 12, 29, 5, 33, 0).UnixMilli(), bjtTime(2026, 12, 29, 5, 38, 0).UnixMilli()} {
			saveWin(ts, Window{
				Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: ts, Reset: resetMS, Used: testFloatPtr(0.0),
				Amount: Amount{Input: 400}, Buckets: []UsageBucket{{At: bjtTime(2026, 12, 29, 4, 0, 0).Unix(), Input: 400}},
			})
		}
		// Official later polls 0% at 06:15:00; its earlier 05:15:00 sample (> 05:00:00 FloorMS,
		// but < 05:33:00 FirstLowReadMS) MUST NOT fire a second early_reset!
		writeOfficialSamples(t, dir, "Member-First", "Gemini", []officialQuotaSample{
			{Pool: "Gemini", Reset: resetMS, Read: bjtTime(2026, 12, 29, 6, 15, 0).UnixMilli(), Used: 0.0},
		})

		rep, err := srv.report(srv.groups["Member-First"], bjtTime(2026, 12, 29, 6, 20, 0))
		if err != nil {
			t.Fatal(err)
		}
		pool := rep.Pools[0]
		srv.enrichMemberMetrics("Member-First", &pool)
		if pool.EarlyResetCount != 1 || len(pool.History) != 1 {
			t.Fatalf("official post-hoc reconcile created duplicate early_reset: count=%d earlyResets=%v history=%+v",
				pool.EarlyResetCount, pool.EarlyResets, pool.History)
		}
		if pool.EarlyResets[0] != floor0500 {
			t.Fatalf("EarlyResets[0]=%d, want %d", pool.EarlyResets[0], floor0500)
		}
	})

	t.Run("compacts_existing_duplicate_empty_early_reset_archives", func(t *testing.T) {
		dir := t.TempDir()
		resetMS := time.Date(2027, 1, 4, 3, 42, 4, 0, time.UTC).UnixMilli()
		natStart := resetMS - weekMS
		floor0500 := bjtTime(2026, 12, 29, 5, 0, 0).UnixMilli()
		floor0530 := bjtTime(2026, 12, 29, 5, 30, 0).UnixMilli()

		cfg := []group{{
			Name:    "Prod-Heal",
			Owner:   "owner@example.invalid",
			Viewers: []string{digest(strings.Repeat("v", 64))},
			Members: []memberSpec{{Name: "owner@example.invalid", Alias: "主号"}},
		}}
		cfgBytes, _ := json.Marshal(cfg)
		srv, err := NewServer(cfgBytes, dir)
		if err != nil {
			t.Fatal(err)
		}
		now := bjtTime(2026, 12, 29, 6, 0, 0)
		srv.Now = func() time.Time { return now }

		// Seed ledger matching the exact corrupted production state on Ultra-jiayinli1839.
		ownerKey := digest("owner@example.invalid")
		preSample := sample{
			At: bjtTime(2026, 12, 29, 4, 53, 54).UnixMilli(),
			Window: Window{
				Pool:   "Gemini",
				Reset:  resetMS,
				Read:   bjtTime(2026, 12, 29, 4, 53, 54).UnixMilli(),
				Used:   testFloatPtr(14.05),
				Amount: Amount{Input: 132.43, Output: 65.87, Cache: 71.21},
			},
		}
		seeded := map[string]*ledger{
			"Gemini": {
				Current: period{
					Reset:        resetMS,
					CycleFloorMS: floor0530,
					FirstRead:    bjtTime(2026, 12, 29, 5, 33, 37).UnixMilli(),
					Read:         bjtTime(2026, 12, 29, 5, 50, 0).UnixMilli(),
					Used:         0.0,
					Entries: map[string]sample{
						ownerKey: preSample,
					},
				},
				History: []archive{
					{
						Start:    floor0500,
						End:      floor0530,
						Reset:    resetMS,
						Reason:   earlyResetReason,
						PrevUsed: 14.05,
						Entries:  map[string]sample{},
					},
					{
						Start:    natStart,
						End:      floor0500,
						Reset:    resetMS,
						Reason:   earlyResetReason,
						PrevUsed: 14.0171,
						Entries:  map[string]sample{ownerKey: preSample},
						Estimate: 1922.72,
					},
				},
			},
		}
		raw, _ := json.Marshal(seeded)
		if err := os.WriteFile(srv.path("Prod-Heal"), raw, 0600); err != nil {
			t.Fatal(err)
		}

		rep, err := srv.report(srv.groups["Prod-Heal"], now)
		if err != nil {
			t.Fatal(err)
		}
		pool := rep.Pools[0]
		srv.enrichMemberMetrics("Prod-Heal", &pool)
		if pool.EarlyResetCount != 1 {
			t.Fatalf("EarlyResetCount=%d, want 1 after compaction (earlyResets=%v, history=%+v)",
				pool.EarlyResetCount, pool.EarlyResets, pool.History)
		}
		if len(pool.EarlyResets) != 1 || pool.EarlyResets[0] != floor0530 {
			t.Fatalf("EarlyResets=%v, want [%d]", pool.EarlyResets, floor0530)
		}
		if len(pool.History) != 1 || pool.History[0].Start != natStart || pool.History[0].End != floor0530 {
			t.Fatalf("compacted history bounds mismatch: %+v", pool.History)
		}
		if math.Abs(pool.History[0].USD()-269.51) > 0.02 || math.Abs(pool.History[0].Estimate-1922.72) > 0.02 {
			t.Fatalf("compacted archive lost spend/estimate: %+v", pool.History[0])
		}
		// Verify compaction was persisted on disk.
		persisted, err := srv.read(srv.path("Prod-Heal"))
		if err != nil {
			t.Fatal(err)
		}
		if len(persisted["Gemini"].History) != 1 {
			t.Fatalf("compacted history not persisted: len=%d", len(persisted["Gemini"].History))
		}
	})

	t.Run("preserves_distinct_legitimate_early_resets_during_compaction", func(t *testing.T) {
		resetMS := time.Date(2027, 1, 4, 3, 42, 4, 0, time.UTC).UnixMilli()
		natStart := resetMS - weekMS
		t1 := bjtTime(2026, 12, 29, 5, 0, 0).UnixMilli()
		t2 := bjtTime(2026, 12, 29, 6, 0, 0).UnixMilli()
		t3 := bjtTime(2026, 12, 30, 5, 0, 0).UnixMilli()

		// Two non-empty resets even within 1h must NOT be compacted.
		nonEmpty := &ledger{
			Current: period{Reset: resetMS, CycleFloorMS: t2},
			History: []archive{
				{Start: t1, End: t2, Reset: resetMS, Reason: earlyResetReason, PrevUsed: 15.0, Estimate: 500, Entries: map[string]sample{"m1": {Window: Window{Amount: Amount{Input: 75}}}}},
				{Start: natStart, End: t1, Reset: resetMS, Reason: earlyResetReason, PrevUsed: 14.0, Estimate: 1900, Entries: map[string]sample{"m1": {Window: Window{Amount: Amount{Input: 266}}}}},
			},
		}
		if nonEmpty.compactDuplicateEmptyEarlyResets() || len(nonEmpty.History) != 2 {
			t.Fatalf("must not compact non-empty early_reset archives: len=%d", len(nonEmpty.History))
		}

		// Two empty resets separated by 24h (> 3h max gap) must NOT be compacted.
		farApart := &ledger{
			Current: period{Reset: resetMS, CycleFloorMS: t3},
			History: []archive{
				{Start: t1, End: t3, Reset: resetMS, Reason: earlyResetReason, PrevUsed: 14.05, Entries: map[string]sample{}},
				{Start: natStart, End: t1, Reset: resetMS, Reason: earlyResetReason, PrevUsed: 14.01, Entries: map[string]sample{}},
			},
		}
		if farApart.compactDuplicateEmptyEarlyResets() || len(farApart.History) != 2 {
			t.Fatalf("must not compact empty early_reset archives separated by 24h: len=%d", len(farApart.History))
		}
	})
}

func TestDetectOfficialEarlyResetsOnOversizedHistory(t *testing.T) {
	dir := t.TempDir()
	const groupName = "Fam-Oversized-ER"
	const poolName = "Gemini"
	resetMS := bjtTime(2026, 12, 30, 12, 0, 0).UnixMilli()
	path := officialQuotaPath(dir, groupName, poolName)

	// Newest-first: recent drop from 25% -> 2% near the top, followed by >256KiB of older samples.
	var buf bytes.Buffer
	writeSample := func(readMS int64, used float64) {
		enc, err := json.Marshal(officialQuotaSample{
			Pool:   poolName,
			Reset:  resetMS,
			Read:   readMS,
			Used:   used,
			Source: vpsQuotaSource,
		})
		if err != nil {
			t.Fatal(err)
		}
		buf.Write(enc)
		buf.WriteByte('\n')
	}
	dropAt := bjtTime(2026, 12, 28, 10, 0, 0).UnixMilli()
	highAt := bjtTime(2026, 12, 28, 9, 0, 0).UnixMilli()
	writeSample(dropAt, 2.0)
	writeSample(highAt, 25.0)
	for i := 1; i <= 3200; i++ {
		writeSample(highAt-int64(i)*60_000, 15.0)
	}
	if buf.Len() <= officialQuotaHistoryBytes {
		t.Fatalf("fixture too small: %d", buf.Len())
	}
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}

	var events []earlyResetEvent
	logs := captureFamilyLogs(t, func() {
		events = detectOfficialEarlyResets(dir, groupName, poolName, resetMS, 0)
	})
	if len(events) != 1 {
		t.Fatalf("expected 1 early reset event from bounded prefix of oversized file, got %d", len(events))
	}
	if events[0].PrevUsed != 25.0 || events[0].FirstLowUsed != 2.0 {
		t.Fatalf("unexpected early reset event: %+v", events[0])
	}
	if !strings.Contains(logs, "exceeded") || !strings.Contains(logs, groupName) {
		t.Fatalf("expected warning log for oversized official history in early reset detection, got %q", logs)
	}
}

func TestReconcileGroupEarlyResetsWriteErrorPropagatedAndLoggedByReport(t *testing.T) {
	dir := t.TempDir()
	const groupName = "Fam-Reconcile-Err"
	const poolName = "Gemini"
	resetMS := bjtTime(2026, 12, 30, 12, 0, 0).UnixMilli()
	highAt := bjtTime(2026, 12, 28, 9, 0, 0).UnixMilli()
	dropAt := bjtTime(2026, 12, 28, 10, 0, 0).UnixMilli()

	writeOfficialSamples(t, dir, groupName, poolName, []officialQuotaSample{
		{Pool: poolName, Reset: resetMS, Read: highAt, Used: 30.0},
		{Pool: poolName, Reset: resetMS, Read: dropAt, Used: 1.0},
	})

	writeErr := errors.New("injected ledger write failure")
	writeCalls := 0
	grp := &group{
		Name:    groupName,
		Owner:   "owner@example.invalid",
		Viewers: []string{digest(strings.Repeat("v", 64))},
		Members: []memberSpec{{Name: "owner@example.invalid"}},
	}
	srv := &Server{
		dir:    dir,
		groups: map[string]*group{groupName: grp},
		Now:    func() time.Time { return bjtTime(2026, 12, 28, 11, 0, 0) },
		writeLedger: func(string, []byte, os.FileMode) error {
			writeCalls++
			return writeErr
		},
	}
	// Seed a ledger file for the family so reconcileGroupEarlyResets detects the early reset and attempts writeback.
	pools := map[string]*ledger{
		poolName: {
			Current: period{
				Reset:   resetMS,
				Entries: map[string]sample{digest("owner@example.invalid"): {At: highAt, Window: Window{Pool: poolName, Reset: resetMS, Read: highAt, Used: testFloatPtr(30.0)}}},
			},
		},
	}
	raw, err := json.Marshal(pools)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srv.path(groupName), raw, 0600); err != nil {
		t.Fatal(err)
	}

	if err := srv.reconcileGroupEarlyResets(grp); !errors.Is(err, writeErr) {
		t.Fatalf("expected reconcileGroupEarlyResets to return wrapped %v, got %v", writeErr, err)
	}
	if writeCalls != 1 {
		t.Fatalf("expected 1 ledger write attempt from reconcileGroupEarlyResets, got %d", writeCalls)
	}

	var rep Report
	var repErr error
	logs := captureFamilyLogs(t, func() {
		rep, repErr = srv.report(grp, bjtTime(2026, 12, 28, 11, 0, 0))
	})
	if repErr != nil {
		t.Fatalf("expected report to succeed even when early-reset writeback fails, got %v", repErr)
	}
	if writeCalls != 2 {
		t.Fatalf("expected report to trigger ledger writeback attempt, got %d total calls", writeCalls)
	}
	if rep.Group != groupName {
		t.Fatalf("unexpected report group: %q", rep.Group)
	}
	if !strings.Contains(logs, "reconcile early resets") || !strings.Contains(logs, groupName) || !strings.Contains(logs, writeErr.Error()) {
		t.Fatalf("expected warning log from report when reconcileGroupEarlyResets fails, got %q", logs)
	}
}

func TestSameBucketEarlyResetUnifiesPredicateAcrossAllPaths(t *testing.T) {
	resetMS := bjtTime(2026, 12, 27, 18, 0, 0).UnixMilli()
	// Both lastHighRead and firstLowRead fall inside the [07:00, 07:30) bucket.
	lastHighRead := bjtTime(2026, 12, 25, 7, 5, 0).UnixMilli()
	firstLowRead := bjtTime(2026, 12, 25, 7, 20, 0).UnixMilli()
	floorMS := computeEarlyResetFloorMS(lastHighRead, firstLowRead)
	if floorMS != firstLowRead {
		t.Fatalf("computeEarlyResetFloorMS(%d, %d) = %d, want unaligned firstLowRead %d", lastHighRead, firstLowRead, floorMS, firstLowRead)
	}

	bPre := UsageBucket{
		At:           bjtTime(2026, 12, 25, 6, 30, 0).Unix(),
		Input:        40,
		Output:       20,
		Cache:        5,
		InputTokens:  100000,
		OutputTokens: 20000,
		CacheTokens:  50000,
	}
	bStraddle := UsageBucket{
		At:           bjtTime(2026, 12, 25, 7, 0, 0).Unix(),
		Input:        60,
		Output:       30,
		Cache:        10,
		InputTokens:  150000,
		OutputTokens: 30000,
		CacheTokens:  75000,
	}
	bPost := UsageBucket{
		At:           bjtTime(2026, 12, 25, 7, 30, 0).Unix(),
		Input:        3,
		Output:       1.5,
		Cache:        0.5,
		InputTokens:  8000,
		OutputTokens: 2000,
		CacheTokens:  4000,
	}
	allBuckets := []UsageBucket{bPre, bStraddle, bPost}
	postAt := bjtTime(2026, 12, 25, 7, 55, 0).UnixMilli()

	// 1. Predicate directly classifies both pre and straddling buckets as pre-reset.
	if !isBucketBeforeEarlyResetFloor(bPre.At, floorMS) {
		t.Fatalf("expected earlier bucket to be before floor")
	}
	if !isBucketBeforeEarlyResetFloor(bStraddle.At, floorMS) {
		t.Fatalf("expected straddling bucket to be before unaligned floor")
	}
	if isBucketBeforeEarlyResetFloor(bPost.At, floorMS) {
		t.Fatalf("expected post-reset bucket not to be before floor")
	}

	// 2. splitSampleAtFloor assigns the straddling bucket completely to pre.
	fullSample := sample{
		At: postAt,
		Window: Window{
			Pool:    "Gemini",
			Reset:   resetMS,
			Read:    postAt,
			Used:    testFloatPtr(2.0),
			Buckets: allBuckets,
			Amount:  sumBucketsAmount(allBuckets),
		},
	}
	preSplit, postSplit := splitSampleAtFloor(fullSample, floorMS, nil, 0, false)
	if math.Abs(preSplit.USD()-(bPre.USD()+bStraddle.USD())) > 1e-6 {
		t.Fatalf("splitSampleAtFloor pre USD = %.4f, want %.4f", preSplit.USD(), bPre.USD()+bStraddle.USD())
	}
	if math.Abs(postSplit.USD()-bPost.USD()) > 1e-6 {
		t.Fatalf("splitSampleAtFloor post USD = %.4f, want %.4f", postSplit.USD(), bPost.USD())
	}
	if len(preSplit.Buckets) != 2 || len(postSplit.Buckets) != 1 || postSplit.Buckets[0].At != bPost.At {
		t.Fatalf("unexpected bucket split: pre=%v post=%v", preSplit.Buckets, postSplit.Buckets)
	}

	// 3. clipWindowUsageSinceWithFloor drops the straddling bucket for poolFloorMS,
	//    while preserving the straddling bucket for a normal join-time usageSince.
	clippedFloor, wasClipped := clipWindowUsageSinceWithFloor(fullSample.Window, 0, floorMS)
	if !wasClipped {
		t.Fatalf("expected clipWindowUsageSinceWithFloor with poolFloorMS to clip")
	}
	if math.Abs(clippedFloor.USD()-bPost.USD()) > 1e-6 || len(clippedFloor.Buckets) != 1 || clippedFloor.Buckets[0].At != bPost.At {
		t.Fatalf("clipWindowUsageSinceWithFloor(poolFloorMS) got USD=%.4f buckets=%v, want USD=%.4f [bPost]", clippedFloor.USD(), clippedFloor.Buckets, bPost.USD())
	}

	clippedJoin, wasJoinClipped := clipWindowUsageSinceWithFloor(fullSample.Window, floorMS, 0)
	if !wasJoinClipped {
		t.Fatalf("expected clipWindowUsageSinceWithFloor with usageSince to clip bPre")
	}
	if math.Abs(clippedJoin.USD()-(bStraddle.USD()+bPost.USD())) > 1e-6 || len(clippedJoin.Buckets) != 2 {
		t.Fatalf("clipWindowUsageSinceWithFloor(usageSince) must keep join-straddling bucket: got USD=%.4f buckets=%v", clippedJoin.USD(), clippedJoin.Buckets)
	}

	// 4. bucketTimeline keeps only bPost and matches postSplit.Amount with no tail jump.
	pool := &Pool{
		Name:              "Gemini",
		Start:             floorMS,
		CycleStart:        resetMS - weekMS,
		Reset:             resetMS,
		Read:              postAt,
		earlyResetFloorMS: floorMS,
		Total:             postSplit.Amount,
		Members: []Member{{
			Name:    "owner@example.invalid",
			At:      postAt,
			Amount:  postSplit.Amount,
			buckets: allBuckets,
		}},
	}
	tl := bucketTimeline(allBuckets, pool, postAt, postSplit.Amount, 0)
	if len(tl) == 0 {
		t.Fatalf("expected non-empty bucketTimeline")
	}
	lastPt := tl[len(tl)-1]
	if math.Abs(lastPt.USD-postSplit.USD()) > 0.005 {
		t.Fatalf("bucketTimeline tail USD = %.4f, want %.4f (diff <= 0.005)", lastPt.USD, postSplit.USD())
	}
	// Verify no tail-backfill step was appended: the point reaching bPost.USD() must have DeltaUSD == bPost.USD().
	if math.Abs(lastPt.DeltaUSD-bPost.USD()) > 0.005 {
		t.Fatalf("bucketTimeline tail DeltaUSD = %.4f, want %.4f (no backfill jump)", lastPt.DeltaUSD, bPost.USD())
	}

	// 5. newPoolUSDLookupFiltered agrees with the exact same post-reset bucket set.
	lookup := newPoolUSDLookupFiltered(pool, nil, "")
	if !lookup.fromBuckets {
		t.Fatalf("expected newPoolUSDLookupFiltered to build from buckets")
	}
	gotUSD, ok := lookup.at(postAt)
	if !ok {
		t.Fatalf("expected lookup.at(postAt) to succeed")
	}
	if math.Abs(gotUSD-bPost.USD()) > 0.005 {
		t.Fatalf("newPoolUSDLookupFiltered usdAt(postAt) = %.4f, want %.4f", gotUSD, bPost.USD())
	}

	// 6. End-to-end report verification: pool.Total, UsageTimeline tail, PreReset, and CycleTotal align.
	dir := t.TempDir()
	memberName := "owner@example.invalid"
	cfg := []group{{
		Name:    "SameBucketFam",
		Owner:   memberName,
		Viewers: []string{digest(strings.Repeat("v", 64))},
		Members: []memberSpec{{Name: memberName, Alias: "Owner"}},
	}}
	cfgBytes, _ := json.Marshal(cfg)
	srv, err := NewServer(cfgBytes, dir)
	if err != nil {
		t.Fatal(err)
	}
	srv.capacities = map[string]map[string]float64{"SameBucketFam": {"Gemini": 20}}
	srv.Now = func() time.Time { return time.UnixMilli(postAt) }

	preAmt := sumBucketsAmount([]UsageBucket{bPre, bStraddle})
	if err := srv.save(grant{group: &cfg[0], writer: memberName}, Snapshot{
		Basis: Basis,
		At:    lastHighRead,
		Windows: []Window{{
			Pool:    "Gemini",
			Codes:   []string{"1111111111111111"},
			Read:    lastHighRead,
			Reset:   resetMS,
			Used:    testFloatPtr(40.0),
			Last:    lastHighRead,
			AtRead:  preAmt.USD(),
			Buckets: []UsageBucket{bPre, bStraddle},
			Amount:  preAmt,
		}},
	}, resetMS-weekMS); err != nil {
		t.Fatal(err)
	}
	writeOfficialSamples(t, dir, "SameBucketFam", "Gemini", []officialQuotaSample{
		{Pool: "Gemini", Reset: resetMS, Read: lastHighRead, Used: 40.0},
		{Pool: "Gemini", Reset: resetMS, Read: firstLowRead, Used: 1.0},
	})
	if err := srv.save(grant{group: &cfg[0], writer: memberName}, Snapshot{
		Basis: Basis,
		At:    postAt,
		Windows: []Window{{
			Pool:    "Gemini",
			Codes:   []string{"1111111111111111"},
			Read:    postAt,
			Reset:   resetMS,
			Used:    testFloatPtr(2.0),
			Last:    postAt,
			AtRead:  fullSample.USD(),
			Buckets: allBuckets,
			Amount:  fullSample.Amount,
		}},
	}, resetMS-weekMS); err != nil {
		t.Fatal(err)
	}

	rep, err := srv.report(&cfg[0], time.UnixMilli(postAt))
	if err != nil {
		t.Fatal(err)
	}
	var gemPool *Pool
	for i := range rep.Pools {
		if rep.Pools[i].Name == "Gemini" {
			gemPool = &rep.Pools[i]
			break
		}
	}
	if gemPool == nil {
		t.Fatalf("Gemini pool missing from report")
	}
	srv.enrichMemberMetrics("SameBucketFam", gemPool)
	if math.Abs(gemPool.Total.USD()-bPost.USD()) > 0.005 {
		t.Fatalf("report pool.Total = %.4f, want %.4f (straddling bucket must not leak)", gemPool.Total.USD(), bPost.USD())
	}
	if math.Abs(gemPool.ArchivedPreResetUSD-(bPre.USD()+bStraddle.USD())) > 0.005 {
		t.Fatalf("report ArchivedPreResetUSD = %.4f, want %.4f", gemPool.ArchivedPreResetUSD, bPre.USD()+bStraddle.USD())
	}
	if math.Abs(gemPool.CycleTotal.USD()-fullSample.USD()) > 0.005 {
		t.Fatalf("report CycleTotal = %.4f, want %.4f", gemPool.CycleTotal.USD(), fullSample.USD())
	}
	if len(gemPool.UsageTimeline) == 0 {
		t.Fatalf("expected non-empty pool UsageTimeline")
	}
	poolTail := gemPool.UsageTimeline[len(gemPool.UsageTimeline)-1]
	if math.Abs(poolTail.USD-gemPool.Total.USD()) > 0.005 {
		t.Fatalf("pool UsageTimeline tail %.4f != pool.Total %.4f", poolTail.USD, gemPool.Total.USD())
	}
	if math.Abs(poolTail.DeltaUSD-bPost.USD()) > 0.005 {
		t.Fatalf("pool UsageTimeline tail DeltaUSD %.4f != bPost %.4f (unexpected backfill step)", poolTail.DeltaUSD, bPost.USD())
	}
}

func TestCrossBucketAlignedEarlyResetZeroRegression(t *testing.T) {
	resetMS := bjtTime(2026, 12, 27, 18, 0, 0).UnixMilli()
	lastHighRead := bjtTime(2026, 12, 25, 7, 20, 0).UnixMilli()
	firstLowRead := bjtTime(2026, 12, 25, 7, 40, 0).UnixMilli()
	snapped := bjtTime(2026, 12, 25, 7, 30, 0).UnixMilli()

	floorMS := computeEarlyResetFloorMS(lastHighRead, firstLowRead)
	if floorMS != snapped {
		t.Fatalf("computeEarlyResetFloorMS = %d, want snapped %d", floorMS, snapped)
	}

	bPre := UsageBucket{
		At:           bjtTime(2026, 12, 25, 7, 0, 0).Unix(),
		Input:        80,
		Output:       20,
		InputTokens:  200000,
		OutputTokens: 40000,
	}
	bPost := UsageBucket{
		At:           bjtTime(2026, 12, 25, 7, 30, 0).Unix(),
		Input:        12,
		Output:       3,
		InputTokens:  30000,
		OutputTokens: 6000,
	}
	// Verify exact equivalence at aligned boundary.
	for _, b := range []UsageBucket{bPre, bPost} {
		oldPred := b.At*1000+earlyResetBucketMS <= floorMS
		newPred := isBucketBeforeEarlyResetFloor(b.At, floorMS)
		if oldPred != newPred {
			t.Fatalf("aligned floor predicate mismatch for bucket %d: old=%v new=%v", b.At, oldPred, newPred)
		}
	}

	postAt := bjtTime(2026, 12, 25, 7, 55, 0).UnixMilli()
	preModels := []ModelAmount{{Model: "gemini-2.5-pro", Amount: Amount{Input: 80, Output: 20}}}
	fullModels := []ModelAmount{
		{Model: "gemini-2.5-pro", Amount: Amount{Input: 92, Output: 23}},
	}
	allBuckets := []UsageBucket{bPre, bPost}
	amt := sumBucketsAmount(allBuckets)
	amt.Models = fullModels
	s := sample{
		At: postAt,
		Window: Window{
			Pool:    "Gemini",
			Reset:   resetMS,
			Read:    postAt,
			Used:    testFloatPtr(3.0),
			Buckets: allBuckets,
			Amount:  amt,
		},
	}

	preS, postS := splitSampleAtFloor(s, floorMS, preModels, 0, true)
	if math.Abs(preS.USD()-100.0) > 1e-6 || math.Abs(postS.USD()-15.0) > 1e-6 {
		t.Fatalf("aligned split USD mismatch: pre=%.4f post=%.4f", preS.USD(), postS.USD())
	}
	if len(preS.Models) != 1 || math.Abs(preS.Models[0].USD()-100.0) > 1e-6 {
		t.Fatalf("aligned pre models mismatch: %+v", preS.Models)
	}
	if postS.Models != nil {
		t.Fatalf("splitSampleAtFloor must leave post.Models nil for derivation, got %+v", postS.Models)
	}
	// Verify buildMemberPostResetView derives post-reset model breakdown cleanly.
	memberKey := digest("owner@example.invalid")
	book := &ledger{
		Current: period{
			Reset:        resetMS,
			CycleFloorMS: floorMS,
		},
		History: []archive{{
			Reason: earlyResetReason,
			Reset:  resetMS,
			End:    floorMS,
			Entries: map[string]sample{
				memberKey: preS,
			},
			DeviceEntries: map[string]map[string]sample{
				memberKey: {"dev1": preS},
			},
		}},
	}
	_, postView, preViewAmt, hasPre := book.buildMemberPostResetView(memberKey, map[string]sample{"dev1": s}, s, 0, postAt)
	if !hasPre || math.Abs(preViewAmt.USD()-100.0) > 1e-6 {
		t.Fatalf("buildMemberPostResetView pre mismatch: hasPre=%v usd=%.4f", hasPre, preViewAmt.USD())
	}
	if math.Abs(postView.USD()-15.0) > 1e-6 {
		t.Fatalf("buildMemberPostResetView post USD = %.4f, want 15.0", postView.USD())
	}
	if len(postView.Models) != 1 || math.Abs(postView.Models[0].USD()-15.0) > 1e-6 {
		t.Fatalf("buildMemberPostResetView post models mismatch: %+v", postView.Models)
	}

	pool := &Pool{
		Name:              "Gemini",
		Start:             floorMS,
		CycleStart:        resetMS - weekMS,
		Reset:             resetMS,
		Read:              postAt,
		earlyResetFloorMS: floorMS,
		Total:             postS.Amount,
		Members: []Member{{
			Name:    "owner@example.invalid",
			At:      postAt,
			Amount:  postS.Amount,
			buckets: allBuckets,
		}},
	}
	tl := bucketTimeline(allBuckets, pool, postAt, postS.Amount, 0)
	if len(tl) == 0 || math.Abs(tl[len(tl)-1].USD-15.0) > 0.005 {
		t.Fatalf("aligned bucketTimeline mismatch: %+v", tl)
	}
	lookup := newPoolUSDLookupFiltered(pool, nil, "")
	if u, ok := lookup.at(postAt); !ok || math.Abs(u-15.0) > 0.005 {
		t.Fatalf("aligned newPoolUSDLookupFiltered mismatch: u=%.4f ok=%v", u, ok)
	}
}

func TestQuotaInputSkipsOutOfOrderPreResetReadingsWithoutBreaking(t *testing.T) {
	dir := t.TempDir()
	const groupName = "OutOfOrderFam"
	const poolName = "Gemini"
	const memberName = "alice@example.invalid"

	resetMS := bjtTime(2026, 12, 27, 18, 0, 0).UnixMilli()
	floorMS := bjtTime(2026, 12, 25, 7, 30, 0).UnixMilli()

	grp := &group{
		Name:    groupName,
		Owner:   memberName,
		Viewers: []string{digest(strings.Repeat("v", 64))},
		Members: []memberSpec{{Name: memberName}},
	}
	srv := &Server{
		dir:    dir,
		groups: map[string]*group{groupName: grp},
	}

	tPre1 := bjtTime(2026, 12, 25, 7, 10, 0).UnixMilli()
	tPre2 := bjtTime(2026, 12, 25, 7, 25, 0).UnixMilli()
	tPost1 := bjtTime(2026, 12, 25, 7, 45, 0).UnixMilli()
	tPost2 := bjtTime(2026, 12, 25, 8, 15, 0).UnixMilli()
	tPost3 := bjtTime(2026, 12, 25, 8, 45, 0).UnixMilli()

	mkLine := func(at, read int64, used, usd float64) []byte {
		b, err := json.Marshal(sample{
			At: at,
			Window: Window{
				Pool:   poolName,
				Reset:  resetMS,
				Read:   read,
				Used:   testFloatPtr(used),
				AtRead: usd,
				Amount: Amount{Input: usd},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return append(b, '\n')
	}

	// Simulate multi-device out-of-order writes in newest-first quota-*.jsonl:
	// a lagging device wrote a pre-reset entry at the very top AND another between post-reset entries.
	var raw bytes.Buffer
	raw.Write(mkLine(tPost3+1000, tPre2, 42.0, 120.0)) // stale pre-reset read at line 1
	raw.Write(mkLine(tPost3, tPost3, 6.0, 15.0))       // latest valid post-reset read (matches member.At)
	raw.Write(mkLine(tPost2+500, tPre1, 38.0, 100.0))  // interleaved pre-reset read
	raw.Write(mkLine(tPost2, tPost2, 4.0, 10.0))       // earlier valid post-reset read
	raw.Write(mkLine(tPost1, tPost1, 2.0, 5.0))        // earliest valid post-reset read

	qPath := srv.quotaPath(groupName, memberName, poolName)
	if err := os.WriteFile(qPath, raw.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}

	pool := &Pool{
		Name:              poolName,
		Start:             floorMS,
		Reset:             resetMS,
		Read:              tPost3,
		Used:              testFloatPtr(6.0),
		earlyResetFloorMS: floorMS,
		Total:             Amount{Input: 15.0},
		Members: []Member{{
			Name:   memberName,
			At:     tPost3,
			Amount: Amount{Input: 15.0},
		}},
	}

	qi := srv.quotaInput(groupName, pool, 20, 300)
	if reason, excluded := qi.Excluded[memberName]; excluded {
		t.Fatalf("expected member not to be excluded, got excluded=%q", reason)
	}
	if len(qi.Points) != 3 {
		t.Fatalf("expected all 3 valid post-reset points, got %d: %+v", len(qi.Points), qi.Points)
	}
	wantAts := []int64{tPost1, tPost2, tPost3}
	for i, want := range wantAts {
		if qi.Points[i].At != want {
			t.Fatalf("point[%d].At = %d, want %d", i, qi.Points[i].At, want)
		}
	}
}

func TestQuotaInputUsageSinceIncludesPreResetUSD(t *testing.T) {
	dir := t.TempDir()
	const groupName = "UsageSincePreResetFam"
	const poolName = "Gemini"
	const memberName = "bob@example.invalid"

	resetMS := bjtTime(2026, 12, 27, 18, 0, 0).UnixMilli()
	usageSince := bjtTime(2026, 12, 22, 10, 0, 0).UnixMilli()
	floorMS := bjtTime(2026, 12, 25, 7, 30, 0).UnixMilli()

	grp := &group{
		Name:    groupName,
		Owner:   "owner@example.invalid",
		Viewers: []string{digest(strings.Repeat("v", 64))},
		Members: []memberSpec{{
			Name:       memberName,
			UsageSince: usageSince,
		}},
	}
	srv := &Server{
		dir:    dir,
		groups: map[string]*group{groupName: grp},
	}

	tPost1 := bjtTime(2026, 12, 25, 8, 0, 0).UnixMilli()
	tPost2 := bjtTime(2026, 12, 25, 8, 30, 0).UnixMilli()
	tOverCap := bjtTime(2026, 12, 25, 8, 15, 0).UnixMilli()

	mkLine := func(at, read int64, used, usd float64) []byte {
		b, err := json.Marshal(sample{
			At: at,
			Window: Window{
				Pool:   poolName,
				Reset:  resetMS,
				Read:   read,
				Used:   testFloatPtr(used),
				AtRead: usd,
				Amount: Amount{Input: usd},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return append(b, '\n')
	}

	// Post-reset member.USD() = 15, member.PreReset.USD() = 100 => allowed cap = 115.
	// Raw quota-*.jsonl entries carry natural-cycle cumulative USD (115 and 105),
	// which exceed member.USD() (15) but are <= member.USD() + preResetUSD (115).
	var raw bytes.Buffer
	raw.Write(mkLine(tPost2, tPost2, 5.0, 115.0))     // valid: matches member.At, within 15+100
	raw.Write(mkLine(tOverCap, tOverCap, 4.0, 180.0)) // invalid: exceeds 15+100 (pre-join leakage)
	raw.Write(mkLine(tPost1, tPost1, 2.0, 105.0))     // valid: within 15+100

	qPath := srv.quotaPath(groupName, memberName, poolName)
	if err := os.WriteFile(qPath, raw.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}

	preReset := Amount{Input: 100.0}
	pool := &Pool{
		Name:              poolName,
		Start:             floorMS,
		Reset:             resetMS,
		Read:              tPost2,
		Used:              testFloatPtr(5.0),
		earlyResetFloorMS: floorMS,
		Total:             Amount{Input: 15.0},
		Members: []Member{{
			Name:     memberName,
			At:       tPost2,
			Amount:   Amount{Input: 15.0},
			PreReset: &preReset,
		}},
	}

	qi := srv.quotaInput(groupName, pool, 20, 300)
	if reason, excluded := qi.Excluded[memberName]; excluded {
		t.Fatalf("expected member not to be excluded when preResetUSD is included, got excluded=%q", reason)
	}
	if len(qi.Points) != 2 {
		t.Fatalf("expected 2 valid post-reset points (excluding over-cap entry), got %d: %+v", len(qi.Points), qi.Points)
	}
	if qi.Points[0].At != tPost1 || qi.Points[1].At != tPost2 {
		t.Fatalf("unexpected points: %+v", qi.Points)
	}
}
