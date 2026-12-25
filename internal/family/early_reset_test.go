package family

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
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

	// Verify current post-reset pool totals and fallback valuation (NO $99,243!).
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
	if math.Abs(gem.SinglePoolEstimate-wantSingleEst) > 1.0 {
		t.Fatalf("SinglePoolEstimate=%.2f, want fallback %.2f", gem.SinglePoolEstimate, wantSingleEst)
	}
	wantCycleEst := roundMoney2(gem.ArchivedPreResetUSD + gem.SinglePoolEstimate)
	if math.Abs(gem.CycleEstimate-wantCycleEst) > 0.05 || math.Abs(gem.Estimate-wantCycleEst) > 0.05 {
		t.Fatalf("CycleEstimate=%.2f Estimate=%.2f, want %.2f", gem.CycleEstimate, gem.Estimate, wantCycleEst)
	}
	if !strings.Contains(gem.EstimateNote, earlyResetNoteLow) || !strings.Contains(gem.EstimateNote, "重置前归档") {
		t.Fatalf("EstimateNote missing breakdown: %q", gem.EstimateNote)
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
	// 1) At cleanUsed=17.5% (midpoint between 10% and 25%): 50/50 blend between priorSingleEst and live.
	blendTime := bjtTime(2026, 12, 25, 13, 0, 0)
	srv.Now = func() time.Time { return blendTime }
	ownerBlend := UsageBucket{At: bjtTime(2026, 12, 25, 12, 0, 0).Unix(), Input: 200.0, Output: 141.7834, Cache: 0}
	saveWin(members[0], blendTime.UnixMilli(), Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: blendTime.UnixMilli(), Reset: resetMS, Used: testFloatPtr(17.5),
		Last: blendTime.UnixMilli() - 1000, AtRead: 976.9845, Buckets: []UsageBucket{ownerPre, ownerPost, ownerBlend},
		Amount: Amount{
			Input: 602.5, Output: 343.0385, Cache: 31.446,
			Models: []ModelAmount{{Model: "gemini-4-neon", Amount: Amount{Input: 602.5, Output: 343.0385, Cache: 31.446}}},
		},
	})
	saveWin(members[1], blendTime.UnixMilli(), Window{
		Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: blendTime.UnixMilli(), Reset: resetMS, Used: testFloatPtr(17.5),
		Last: bjtTime(2026, 12, 25, 1, 54, 12).UnixMilli(), AtRead: 164.2019, Buckets: []UsageBucket{m1Pre},
		Amount: Amount{Input: 100.0, Output: 50.0, Cache: 14.2019},
	})
	saveWin(members[2], blendTime.UnixMilli(), Window{
		Pool: "Gemini", Codes: []string{"3333333333333333"}, Read: blendTime.UnixMilli(), Reset: resetMS, Used: testFloatPtr(17.5),
		Last: postTime - 1000, AtRead: 134.3439, Buckets: []UsageBucket{m2Pre, m2Post},
		Amount: Amount{Input: 82.0, Output: 41.5, Cache: 10.8439},
	})
	saveWin(members[3], blendTime.UnixMilli(), Window{
		Pool: "Gemini", Codes: []string{"4444444444444444"}, Read: blendTime.UnixMilli(), Reset: resetMS, Used: testFloatPtr(17.5),
		Last: bjtTime(2026, 12, 25, 5, 42, 59).UnixMilli(), AtRead: 138.3507, Buckets: []UsageBucket{m3Pre},
		Amount: Amount{Input: 90.0, Output: 40.0, Cache: 8.3507},
	})
	repBlend, err := srv.report(srv.groups["Ultra-095"], blendTime)
	if err != nil {
		t.Fatal(err)
	}
	for i := range repBlend.Pools {
		if repBlend.Pools[i].Name == "Gemini" {
			p := &repBlend.Pools[i]
			srv.enrichMemberMetrics("Ultra-095", p)
			// Post-reset total = 4.2551 + 341.7834 + 3.9615 = 350.0 at 17.5% -> live = 2000.0; 50/50 blend with 2218.54 = 2109.27.
			wantLive := roundMoney2(p.Total.USD() / 0.175)
			wantBlend := roundMoney2(0.5*wantSingleEst + 0.5*wantLive)
			if math.Abs(p.SinglePoolEstimate-wantBlend) > 2.0 {
				t.Fatalf("at 17.5%% cleanUsed expected blended singlePoolEstimate=%.2f, got %.2f", wantBlend, p.SinglePoolEstimate)
			}
			if !strings.Contains(p.EstimateNote, earlyResetNoteBlend) {
				t.Fatalf("at 17.5%% expected blend note, got %q", p.EstimateNote)
			}
			// Verify post-reset owner models were derived (NOT empty!).
			for _, m := range p.Members {
				if m.Name == members[0] && (len(m.Models) == 0 || m.Models[0].Model != "gemini-4-neon") {
					t.Fatalf("expected derived post-reset models on owner, got %+v", m.Models)
				}
			}
		}
	}

	// 2) At cleanUsed=25%: full convergence to live single-pool estimate.
	muchLater := bjtTime(2026, 12, 25, 16, 0, 0)
	srv.Now = func() time.Time { return muchLater }
	ownerMore := UsageBucket{At: bjtTime(2026, 12, 25, 15, 0, 0).Unix(), Input: 100.0, Output: 50.0, Cache: 0}
	saveWin(members[0], muchLater.UnixMilli(), Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: muchLater.UnixMilli(), Reset: resetMS, Used: testFloatPtr(25.0),
		Last: muchLater.UnixMilli() - 1000, AtRead: 1126.9845, Buckets: []UsageBucket{ownerPre, ownerPost, ownerBlend, ownerMore},
		Amount: Amount{Input: 702.5, Output: 393.0385, Cache: 31.446},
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

	// 1) singlePoolEstimate MUST stay anchored ~$2,218.54 (NEVER drop to $875 / $993!), cycleEstimate ~$3,282.42.
	singleEst := gemMap["singlePoolEstimate"].(float64)
	cycleEst := gemMap["cycleEstimate"].(float64)
	if math.Abs(singleEst-2218.54) > 5.0 {
		t.Fatalf("singlePoolEstimate=%.2f, want anchored ~2218.54 (must not collapse at rawUsed=5.31%%/cleanUsed=2.31%%)", singleEst)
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
	mRep, _, err := manager.service.memberReportWithRecords(access, now, false, true, true, true, nil)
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
	// Member-facing estimate MUST stay single-pool ($2,000), while EstimateNote carries combined total ($2,400).
	if math.Abs(decoded.Pools[0].Estimate-2000.0) > 1.0 {
		t.Fatalf("memberPool.Estimate=%.2f, want single-pool 2000.00", decoded.Pools[0].Estimate)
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
	// 2. Official 0.4.15 on /v1/check with empty manifest sig/hash -> 200 legacy; /v1/usage -> 403 transitioning (NOT rejected).
	rB := redeem("p0415b@example.invalid", 2)
	if rec := postReq("/v1/check", rB.Upload, nil, hdr0415NoSig); rec.Code != 200 {
		t.Fatalf("0.4.15 check transition got %d hdr=%q, want 200", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := postReq("/v1/usage", rB.Upload, makeIntegrityTestSnapshot(now, rB.Permit), hdr0415NoSig); rec.Code != 403 || rec.Header().Get(hdrIntegrityResult) != "transitioning" {
		t.Fatalf("0.4.15 usage transition got %d hdr=%q, want 403/transitioning", rec.Code, rec.Header().Get(hdrIntegrityResult))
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
