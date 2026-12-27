package family

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

// TestUltra095InterleavedSawtoothDebounceAndBaseline replays an Ultra-095-style
// 19-point interleaved sequence (47 minutes, 7 cross-source dips of 0.43%–0.75%
// between official and member streams) and verifies:
//  1. mergeOfficialQuotaObservationsWithJoin produces a monotonic single-source stream.
//  2. poolCycleBaselineEstimateFromData recovers the single-source steady median
//     instead of being distorted by cross-source interleaving.
//  3. analyzeQuota does not raise a false-positive estimate_anomaly.
func TestUltra095InterleavedSawtoothDebounceAndBaseline(t *testing.T) {
	dir := t.TempDir()
	group := "Ultra-095"
	base := time.Date(2026, 12, 27, 21, 52, 17, 0, time.FixedZone("BJT", 8*3600))
	reset := base.Add(5 * 24 * time.Hour).UnixMilli()
	start := reset - weekMS

	type samplePt struct {
		offsetSec int
		used      float64
		usd       float64
		official  bool
	}
	// 19 interleaved points over 47 minutes (21:52:17 .. 22:39:10):
	// Official track advances monotonically (~9.15% -> 9.75%, steady ~$1,790/100%),
	// while member track sits 0.43%–0.75% lower (~8.55% -> 9.05%, ~$1,944/100%),
	// producing 7 downward sawtooth jumps if merged naively by millisecond.
	seq := []samplePt{
		{0, 9.15, 163.80, true},
		{110, 8.62, 164.50, false}, // dip -0.53%
		{280, 9.20, 164.80, true},
		{420, 8.70, 165.40, false}, // dip -0.50%
		{610, 9.28, 166.10, true},
		{790, 8.75, 167.20, false}, // dip -0.53%
		{980, 9.35, 167.40, true},
		{1140, 8.80, 168.10, false}, // dip -0.55%
		{1320, 9.42, 168.65, true},
		{1500, 8.99, 169.40, false}, // dip -0.43%
		{1690, 9.50, 170.05, true},
		{1860, 8.88, 170.90, false}, // dip -0.62%
		{2050, 9.58, 171.50, true},
		{2230, 8.87, 172.30, false}, // dip -0.71%
		{2410, 9.62, 172.25, true},
		{2520, 8.87, 172.50, false}, // dip -0.75%
		{2620, 9.68, 173.30, true},
		{2720, 9.02, 173.80, false}, // dip -0.66%
		{2813, 9.75, 174.55, true},
	}

	var memberObs []QuotaObservation
	var officialOnly []QuotaObservation
	for _, pt := range seq {
		at := base.Add(time.Duration(pt.offsetSec) * time.Second).UnixMilli()
		u := pt.used
		usd := pt.usd
		if pt.official {
			if err := recordOfficialQuota(dir, QuotaSnapshot{
				Family: group,
				Pool:   "Gemini",
				Reset:  reset,
				Read:   at,
				Used:   &u,
				Source: vpsQuotaSource,
			}); err != nil {
				t.Fatalf("recordOfficialQuota failed: %v", err)
			}
			officialOnly = append(officialOnly, QuotaObservation{At: at, Used: u, USD: &usd, source: vpsQuotaSource})
		} else {
			memberObs = append(memberObs, QuotaObservation{At: at, Used: u, USD: &usd, source: obsSourceMember})
		}
	}

	lastAt := base.Add(2813 * time.Second).UnixMilli()
	lastUsed := 9.75
	pool := &Pool{
		Name:        "Gemini",
		Start:       start,
		Reset:       reset,
		Read:        lastAt,
		Used:        &lastUsed,
		QuotaSource: vpsQuotaSource,
		AtRead:      174.55,
		Total:       Amount{Input: 174.55},
		Members: []Member{
			{Name: "a@example.com", Amount: Amount{Input: 100.00}},
			{Name: "b@example.com", Amount: Amount{Input: 74.55}},
		},
	}

	merged := mergeOfficialQuotaObservationsWithJoin(dir, group, pool, memberObs, nil, "")
	if len(merged) != len(officialOnly) {
		t.Fatalf("expected %d pure official observations after debounce, got %d: %+v", len(officialOnly), len(merged), merged)
	}
	for i := 1; i < len(merged); i++ {
		if merged[i].Used < merged[i-1].Used {
			t.Fatalf("sawtooth drop persisted at index %d: %.2f%% -> %.2f%%", i, merged[i-1].Used, merged[i].Used)
		}
	}
	// Attach official USD to merged observations (as 30-min buckets do in production)
	// and verify steady-state baseline matches the pure official single-stream median.
	for i := range merged {
		usd := officialOnly[i].USD
		merged[i].USD = usd
	}
	estMerged, cntMerged := poolCycleBaselineEstimateFromData(merged, nil, pool.Members, nil, start, reset, pool.Used, nil, "")
	estOfficial, cntOfficial := poolCycleBaselineEstimateFromData(officialOnly, nil, pool.Members, nil, start, reset, pool.Used, nil, "")
	if cntMerged != cntOfficial || math.Abs(estMerged-estOfficial) > 0.01 {
		t.Fatalf("merged baseline ($%.2f, n=%d) diverged from official single-stream baseline ($%.2f, n=%d)",
			estMerged, cntMerged, estOfficial, cntOfficial)
	}

	// Verify no false-positive estimate_anomaly when auditing with de-sawtoothed observations.
	qIn := QuotaInput{
		Pool:         "Gemini",
		Start:        start,
		Reset:        reset,
		Read:         lastAt,
		Used:         &lastUsed,
		AtRead:       174.55,
		Total:        Amount{Input: 174.55},
		Members:      pool.Members,
		Observations: merged,
	}
	audits := analyzeQuota([]QuotaInput{qIn})
	if len(audits) != 1 {
		t.Fatalf("expected 1 audit result, got %d", len(audits))
	}
	for _, sig := range audits[0].Signals {
		if sig.Kind == "estimate_anomaly" {
			t.Fatalf("unexpected false-positive estimate_anomaly signal: %+v", sig)
		}
	}
}

// TestQuotaObservationStrictJSONZeroSchemaBreak verifies that internal source
// tagging on QuotaObservation and memberObservations on Pool are never serialized
// and remain 100% compatible with v0.4.20 strict JSON decoders.
func TestQuotaObservationStrictJSONZeroSchemaBreak(t *testing.T) {
	usd := 172.25
	obs := QuotaObservation{
		At:     1766843537000,
		Used:   9.62,
		USD:    &usd,
		source: vpsQuotaSource,
	}
	raw, err := json.Marshal(obs)
	if err != nil {
		t.Fatalf("marshal QuotaObservation failed: %v", err)
	}
	if bytes.Contains(raw, []byte("source")) || bytes.Contains(raw, []byte("vps-gcp-agy")) {
		t.Fatalf("internal source field leaked into JSON: %s", raw)
	}
	type strictV0420Obs struct {
		At   int64    `json:"at"`
		Used float64  `json:"used"`
		USD  *float64 `json:"usd"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var decoded strictV0420Obs
	if err := dec.Decode(&decoded); err != nil {
		t.Fatalf("v0.4.20 strict decoder rejected QuotaObservation JSON %s: %v", raw, err)
	}
	if decoded.At != obs.At || decoded.Used != obs.Used || decoded.USD == nil || *decoded.USD != usd {
		t.Fatalf("decoded mismatch: %+v", decoded)
	}

	used := 9.62
	pool := Pool{
		Name:               "Gemini",
		Used:               &used,
		Observations:       []QuotaObservation{obs},
		memberObservations: []QuotaObservation{{At: obs.At + 1000, Used: 8.87, source: obsSourceMember}},
	}
	poolRaw, err := json.Marshal(pool)
	if err != nil {
		t.Fatalf("marshal Pool failed: %v", err)
	}
	if bytes.Contains(poolRaw, []byte("memberObservations")) || bytes.Contains(poolRaw, []byte(`"source"`)) {
		t.Fatalf("internal Pool fields leaked into JSON: %s", poolRaw)
	}
}

// TestMemberShortWindowCrossMemberConflictDebounce verifies that quotaObservations
// suppresses short-window reverse dips from different members while preserving
// same-member drops and >= 10% early resets.
func TestMemberShortWindowCrossMemberConflictDebounce(t *testing.T) {
	base := time.Date(2026, 12, 27, 20, 0, 0, 0, time.UTC).UnixMilli()
	pt := func(name string, offsetSec int, used, usd float64) QuotaPoint {
		at := base + int64(offsetSec)*1000
		u := used
		return QuotaPoint{Name: name, At: at, Window: Window{Read: at, Used: &u, AtRead: usd}}
	}

	// 1. Different member dips -0.60% within 90s -> debounced, while USD still accumulates.
	// 2. Same member drops -1.07% (45.92 -> 44.85) -> preserved (real reserve refund).
	// 3. Different member drops -30.0% (44.85 -> 14.85) -> preserved (early reset >= 10%).
	series := quotaObservations(QuotaInput{
		Limited: true,
		Points: []QuotaPoint{
			pt("alice", 0, 45.92, 100),
			pt("bob", 90, 45.32, 50),     // cross-member small dip within 5m -> debounced
			pt("alice", 180, 44.85, 105), // same-member drop -> preserved
			pt("bob", 240, 14.85, 55),    // >= 10% early reset -> preserved
		},
	})
	if len(series) != 3 {
		t.Fatalf("expected 3 observations (debouncing bob@90s), got %d: %+v", len(series), series)
	}
	if series[0].Used != 45.92 || series[1].Used != 44.85 || series[2].Used != 14.85 {
		t.Fatalf("unexpected used sequence: %+v", series)
	}
	// Verify bob's $50 at t=90s was still accumulated into alice's t=180s observation USD ($105 + $50 = $155).
	if series[1].USD == nil || *series[1].USD != 155 {
		t.Fatalf("expected accumulated USD=155 after debounced point, got %+v", series[1].USD)
	}
	for _, o := range series {
		if o.source != obsSourceMember {
			t.Fatalf("expected internal source=%q, got %q", obsSourceMember, o.source)
		}
	}
}

// TestFuseQuotaSnapshotsFreshOfficialDebounce verifies that fuseQuotaSnapshots
// keeps a fresh official snapshot when a member reading arrives slightly later
// with a lower value, while still allowing early resets, advancing member
// readings, and official-offline fallback.
func TestFuseQuotaSnapshotsFreshOfficialDebounce(t *testing.T) {
	base := time.Date(2026, 12, 27, 22, 0, 0, 0, time.UTC)
	reset := base.Add(5 * 24 * time.Hour).UnixMilli()
	offRead := base.UnixMilli()
	offUsed := 9.62

	makeReport := func(memRead time.Time, memUsed float64) *Report {
		u := memUsed
		return &Report{
			Group: "Ultra-095",
			Pools: []Pool{{
				Name:        "Gemini",
				Start:       reset - weekMS,
				Reset:       reset,
				Read:        memRead.UnixMilli(),
				Used:        &u,
				QuotaSource: obsSourceMember,
				AtRead:      172.0,
				Estimate:    1939.0,
			}},
		}
	}
	snaps := map[string]QuotaSnapshot{
		"Gemini": {
			Family: "Ultra-095",
			Pool:   "Gemini",
			Reset:  reset,
			Read:   offRead,
			Used:   &offUsed,
			Source: vpsQuotaSource,
		},
	}

	// Case 1: Member reports 30s later with 8.87% (< 9.62% official) -> keep fresh official 9.62%.
	rep1 := makeReport(base.Add(30*time.Second), 8.87)
	fuseQuotaSnapshots(rep1, directory{}, snaps)
	if rep1.Pools[0].QuotaSource != vpsQuotaSource || *rep1.Pools[0].Used != 9.62 || rep1.Pools[0].Read != offRead {
		t.Fatalf("expected fresh official snapshot to hold, got src=%q used=%.2f read=%d",
			rep1.Pools[0].QuotaSource, *rep1.Pools[0].Used, rep1.Pools[0].Read)
	}
	if rep1.Pools[0].AtRead != 0 || rep1.Pools[0].Estimate != 0 {
		t.Fatalf("expected stale AtRead/Estimate cleared when snapping back to official read")
	}

	// Case 2: Member reports 20m later (> 15m fresh window) -> official offline, keep member 8.87%.
	rep2 := makeReport(base.Add(20*time.Minute), 8.87)
	fuseQuotaSnapshots(rep2, directory{}, snaps)
	if rep2.Pools[0].QuotaSource != obsSourceMember || *rep2.Pools[0].Used != 8.87 {
		t.Fatalf("expected stale official (>15m) to fall back to member, got src=%q used=%.2f",
			rep2.Pools[0].QuotaSource, *rep2.Pools[0].Used)
	}

	// Case 3: Member reports 30s later with higher 10.10% -> keep advancing member reading.
	rep3 := makeReport(base.Add(30*time.Second), 10.10)
	fuseQuotaSnapshots(rep3, directory{}, snaps)
	if rep3.Pools[0].QuotaSource != obsSourceMember || *rep3.Pools[0].Used != 10.10 {
		t.Fatalf("expected advancing member reading to be preserved, got src=%q used=%.2f",
			rep3.Pools[0].QuotaSource, *rep3.Pools[0].Used)
	}

	// Case 4: Early reset drop >= 10% (official 25.0% -> member 2.0% 30s later) -> preserve early reset!
	highOff := 25.0
	snapsHigh := map[string]QuotaSnapshot{
		"Gemini": {Family: "Ultra-095", Pool: "Gemini", Reset: reset, Read: offRead, Used: &highOff, Source: vpsQuotaSource},
	}
	rep4 := makeReport(base.Add(30*time.Second), 2.0)
	fuseQuotaSnapshots(rep4, directory{}, snapsHigh)
	if rep4.Pools[0].QuotaSource != obsSourceMember || *rep4.Pools[0].Used != 2.0 {
		t.Fatalf("expected >=10%% early reset to bypass fusion debounce, got src=%q used=%.2f",
			rep4.Pools[0].QuotaSource, *rep4.Pools[0].Used)
	}
}

// TestAnalyzeReserveCrossSourceDropGuardAndRealRefund verifies:
//  1. Persistent cross-source offset (official 9.62% vs member 8.87%) does NOT
//     falsely set memberDropped=true or emit "成员读数回落后核减".
//  2. Genuine same-source member drop (45.92% -> 44.85%, >= 0.70%) DOES trigger
//     memberDropped=true and releases the refunded reserve unit.
//  3. Early reset (>= 10% drop) does NOT bridge pre-reset reserve.
func TestAnalyzeReserveCrossSourceDropGuardAndRealRefund(t *testing.T) {
	// --- Part 1: Persistent cross-source offset (official 9.62% vs member 8.87%) ---
	sr := bjtMS(12, 27, 23, 0)
	reset := bjtMS(12, 31, 0, 0)
	// Build an official sequence with 1 open active-window reservation (+1.00 weekly / +1.00 session).
	officialSamples := []officialQuotaSample{
		{Pool: "Gemini", Reset: reset, Read: bjtMS(12, 27, 21, 50), Used: 8.50, SessionUsed: f64(1.00), SessionReset: sr, Source: vpsQuotaSource},
		{Pool: "Gemini", Reset: reset, Read: bjtMS(12, 27, 22, 05), Used: 8.60, SessionUsed: f64(1.40), SessionReset: sr, Source: vpsQuotaSource},
		{Pool: "Gemini", Reset: reset, Read: bjtMS(12, 27, 22, 20), Used: 9.62, SessionUsed: f64(2.48), SessionReset: sr, Source: vpsQuotaSource},
	}
	// Member's own history rises monotonically (8.55 -> 8.70 -> 8.80 -> 8.87), persistently ~0.75% below official.
	memberHistory := []QuotaObservation{
		{At: bjtMS(12, 27, 21, 55), Used: 8.55, USD: f64(165.0), source: obsSourceMember},
		{At: bjtMS(12, 27, 22, 10), Used: 8.70, USD: f64(168.0), source: obsSourceMember},
		{At: bjtMS(12, 27, 22, 22), Used: 8.80, USD: f64(170.5), source: obsSourceMember},
	}
	poolBias := &Pool{
		Name:               "Gemini",
		Start:              reset - weekMS,
		Reset:              reset,
		Read:               bjtMS(12, 27, 22, 25),
		Used:               f64(8.87),
		QuotaSource:        obsSourceMember,
		AtRead:             172.0,
		Coverage:           "complete",
		Members:            makeSpenders(),
		Observations:       []QuotaObservation{{At: bjtMS(12, 27, 22, 20), Used: 9.62, USD: f64(171.0), source: vpsQuotaSource}},
		memberObservations: memberHistory,
	}
	resBias := analyzeReserve(officialSamples, poolBias)
	if resBias.memberDropped {
		t.Fatalf("persistent cross-source bias (9.62%% vs 8.87%%) falsely set memberDropped=true: %+v", resBias)
	}
	if !resBias.bridged || resBias.total != 1.0 {
		t.Fatalf("expected reserve=1.0 bridged cleanly on cross-source bias, got %+v", resBias)
	}
	noteBias := reservedNote("", resBias, 1939.0)
	if strings.Contains(noteBias, "成员读数回落后核减") {
		t.Fatalf("cross-source bias note must not say 成员读数回落后核减: %q", noteBias)
	}

	// --- Part 2: Genuine same-source member refund (45.92% -> 44.85%, drop=1.07% >= 0.70%) ---
	rows := ultraReplayData()
	var replaySamples []officialQuotaSample
	var replayObs []QuotaObservation
	for _, r := range rows {
		if r.at > bjtMS(12, 24, 18, 14) {
			break
		}
		replaySamples = append(replaySamples, officialQuotaSample{
			Pool: "Gemini", Reset: testCycleReset, Read: r.at,
			Used: r.used, SessionUsed: f64(r.sess), SessionReset: r.sr, Source: vpsQuotaSource,
		})
		if r.usd > 0 {
			replayObs = append(replayObs, QuotaObservation{At: r.at, Used: r.used, USD: f64(r.usd), source: vpsQuotaSource})
		}
	}
	poolRealRefund := &Pool{
		Name:         "Gemini",
		Start:        testCycleReset - weekMS,
		Reset:        testCycleReset,
		Read:         bjtMS(12, 24, 18, 24),
		Used:         f64(44.85),
		QuotaSource:  obsSourceMember,
		AtRead:       918.0,
		Coverage:     "complete",
		Members:      makeSpenders(),
		Observations: replayObs,
		memberObservations: []QuotaObservation{
			{At: bjtMS(12, 24, 18, 15), Used: 45.92, USD: f64(916.0), source: obsSourceMember},
		},
	}
	resRefund := analyzeReserve(replaySamples, poolRealRefund)
	if !resRefund.memberDropped || !resRefund.bridged || resRefund.total != 3.0 {
		t.Fatalf("real member refund (45.92%% -> 44.85%%) expected total=3 bridged=true memberDropped=true, got %+v", resRefund)
	}
	noteRefund := reservedNote("", resRefund, 2047.0)
	if !strings.Contains(noteRefund, "成员读数回落后核减") {
		t.Fatalf("real member refund note missing 成员读数回落后核减: %q", noteRefund)
	}

	// --- Part 3: Early reset (>= 10% drop) does NOT bridge pre-reset reserve ---
	poolEarlyReset := &Pool{
		Name:         "Gemini",
		Start:        testCycleReset - weekMS,
		Reset:        testCycleReset,
		Read:         bjtMS(12, 24, 18, 24),
		Used:         f64(2.0),
		QuotaSource:  obsSourceMember,
		AtRead:       40.0,
		Coverage:     "complete",
		Members:      makeSpenders(),
		Observations: replayObs,
	}
	resEarly := analyzeReserve(replaySamples, poolEarlyReset)
	if resEarly.total != 0 || resEarly.bridged {
		t.Fatalf("early reset (>=10%% drop) must not bridge pre-reset reserve: %+v", resEarly)
	}
}

// TestOfficialAbsenceAndOutageMemberFallback verifies that when official
// snapshots are completely absent or stop mid-cycle, member observations
// seamlessly take over and continue producing concrete full-window estimates.
func TestOfficialAbsenceAndOutageMemberFallback(t *testing.T) {
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	reset := base.Add(5 * 24 * time.Hour).UnixMilli()
	start := reset - weekMS
	members := []Member{
		{Name: "a@example.com", Amount: Amount{Input: 100.0}},
		{Name: "b@example.com", Amount: Amount{Input: 80.0}},
	}

	// Case A: Zero official snapshots -> member stream kept 100% intact.
	dirEmpty := t.TempDir()
	memberOnly := []QuotaObservation{
		{At: base.UnixMilli(), Used: 5.0, USD: f64(95.0), source: obsSourceMember},
		{At: base.Add(30 * time.Minute).UnixMilli(), Used: 6.0, USD: f64(114.0), source: obsSourceMember},
		{At: base.Add(60 * time.Minute).UnixMilli(), Used: 7.0, USD: f64(133.0), source: obsSourceMember},
		{At: base.Add(90 * time.Minute).UnixMilli(), Used: 8.0, USD: f64(152.0), source: obsSourceMember},
	}
	poolA := &Pool{
		Name:        "Gemini",
		Start:       start,
		Reset:       reset,
		Read:        base.Add(90 * time.Minute).UnixMilli(),
		Used:        f64(8.0),
		QuotaSource: obsSourceMember,
		Members:     members,
	}
	mergedA := mergeOfficialQuotaObservationsWithJoin(dirEmpty, "Fam-NoOff", poolA, memberOnly, nil, "")
	if len(mergedA) != 4 {
		t.Fatalf("expected all 4 member observations when no official history exists, got %d", len(mergedA))
	}
	poolA.Observations = mergedA
	estA, cntA := poolCycleBaselineEstimateFromData(mergedA, nil, members, nil, start, reset, poolA.Used, nil, "")
	if cntA != 4 || math.Abs(estA-1900.0) > 1.0 {
		t.Fatalf("expected concrete member fallback baseline ~$1900 (n=4), got $%.2f (n=%d)", estA, cntA)
	}
	histEstA := (*Server)(nil).cycleHistoryEstimate("Fam-NoOff", poolA)
	if math.Abs(histEstA-1900.0) > 1.0 {
		t.Fatalf("expected concrete cycleHistoryEstimate ~$1900, got $%.2f", histEstA)
	}

	// Case B: Official snapshots stop after t=0 (10.0%); member stream continues after outage (>20m).
	dirOutage := t.TempDir()
	offUsed := 10.0
	if err := recordOfficialQuota(dirOutage, QuotaSnapshot{
		Family: "Fam-Outage",
		Pool:   "Gemini",
		Reset:  reset,
		Read:   base.UnixMilli(),
		Used:   &offUsed,
		Source: vpsQuotaSource,
	}); err != nil {
		t.Fatalf("recordOfficialQuota failed: %v", err)
	}
	outageMember := []QuotaObservation{
		{At: base.Add(5 * time.Minute).UnixMilli(), Used: 9.4, USD: f64(188.0), source: obsSourceMember},  // within 20m & below official -> filtered
		{At: base.Add(40 * time.Minute).UnixMilli(), Used: 9.8, USD: f64(196.0), source: obsSourceMember}, // still below prev official -> filtered
		{At: base.Add(70 * time.Minute).UnixMilli(), Used: 10.5, USD: f64(210.0), source: obsSourceMember},
		{At: base.Add(100 * time.Minute).UnixMilli(), Used: 11.5, USD: f64(230.0), source: obsSourceMember},
	}
	poolB := &Pool{
		Name:        "Gemini",
		Start:       start,
		Reset:       reset,
		Read:        base.Add(100 * time.Minute).UnixMilli(),
		Used:        f64(11.5),
		QuotaSource: obsSourceMember,
		Members:     members,
	}
	mergedB := mergeOfficialQuotaObservationsWithJoin(dirOutage, "Fam-Outage", poolB, outageMember, nil, "")
	if len(mergedB) != 3 {
		t.Fatalf("expected 1 official + 2 post-outage advancing member points, got %d: %+v", len(mergedB), mergedB)
	}
	if mergedB[0].Used != 10.0 || mergedB[1].Used != 10.5 || mergedB[2].Used != 11.5 {
		t.Fatalf("unexpected outage fallback sequence: %+v", mergedB)
	}
	poolB.Observations = mergedB
	histEstB := (*Server)(nil).cycleHistoryEstimate("Fam-Outage", poolB)
	if math.Abs(histEstB-2000.0) > 1.0 {
		t.Fatalf("expected concrete post-outage cycleHistoryEstimate ~$2000, got $%.2f", histEstB)
	}
}
