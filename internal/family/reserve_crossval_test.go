package family

import (
	"encoding/json"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func bjtMS(month, day, hour, min int) int64 {
	loc := time.FixedZone("BJT", 8*3600)
	return time.Date(2026, time.Month(month), day, hour, min, 0, 0, loc).UnixMilli()
}

type replayRow struct {
	label string
	at    int64
	used  float64
	sess  float64
	sr    int64
	usd   float64 // aligned observation USD (>0 when available)
	wantS float64 // expected R_same (if >=0)
	wantC float64 // expected R_carry (if >=0)
	wantT float64 // expected R_total (if >=0)
}

// ultraReplay contains strictly anonymized official quota readings and aligned
// aggregate USD observations from the 2026-12-22..2026-12-24 Gemini cycle
// (no emails, names, keys, or IPs).
func ultraReplayData() []replayRow {
	sr0 := bjtMS(12, 23, 1, 32)
	sr1 := bjtMS(12, 23, 12, 29)
	sr2 := bjtMS(12, 24, 4, 31)
	sr3 := bjtMS(12, 24, 9, 31)
	sr4 := bjtMS(12, 24, 14, 31)
	sr5 := bjtMS(12, 24, 19, 31)
	sr6 := bjtMS(12, 25, 0, 31)

	return []replayRow{
		// Rest anchor 12-22 20:41 (early partial coverage, no USD yet)
		{"12-22 20:41", bjtMS(12, 22, 20, 41), 16.0161, 0.3636, sr0, 0, 0, 0, 0},
		// Rest anchor 12-23 07:29 (clean sessionUsed=0)
		{"12-23 07:29", bjtMS(12, 23, 7, 29), 23.7484, 0.0000, sr1, 494.63, 0, 0, 0},
		// Session sr2: clean baseline -> +1 weekly -> two session-only +1 precharges
		{"12-24 00:31", bjtMS(12, 24, 0, 31), 37.5461, 0.7437, sr2, 844.42, 0, 0, 0},
		{"12-24 00:33", bjtMS(12, 24, 0, 33), 37.5585, 0.7932, sr2, 845.67, 0, 0, 0},
		{"12-24 00:51", bjtMS(12, 24, 0, 51), 37.5988, 0.9542, sr2, 0, 0, 0, 0},
		{"12-24 01:09", bjtMS(12, 24, 1, 9), 38.6021, 1.9675, sr2, 0, 1, 0, 1},
		{"12-24 02:32", bjtMS(12, 24, 2, 32), 38.6021, 1.9675, sr2, 849.00, 1, 0, 1},
		{"12-24 02:52", bjtMS(12, 24, 2, 52), 38.6021, 2.9675, sr2, 0, 1, 0, 1}, // session-only +1
		{"12-24 03:38", bjtMS(12, 24, 3, 38), 38.6353, 3.1003, sr2, 0, 1, 0, 1},
		{"12-24 04:24", bjtMS(12, 24, 4, 24), 38.6353, 4.1003, sr2, 0, 1, 0, 1}, // session-only +1
		// Session sr3: carried reserve remains until partial true-up at 07:32, then rest 09:32
		{"12-24 04:39", bjtMS(12, 24, 4, 39), 38.6353, 1.0003, sr3, 0, 0, 1, 1},
		{"12-24 06:32", bjtMS(12, 24, 6, 32), 38.6353, 1.0003, sr3, 0, 0, 1, 1},
		{"12-24 07:32", bjtMS(12, 24, 7, 32), 38.4267, 0.8162, sr3, 863.08, 0, 0, 0},
		// Session sr4: pure rest 09:32 -> +1 at 10:15 -> refunded 11:29 -> +1 at 13:58
		{"12-24 09:32", bjtMS(12, 24, 9, 32), 38.4267, 0.0000, sr4, 863.08, 0, 0, 0},
		{"12-24 10:15", bjtMS(12, 24, 10, 15), 39.4267, 1.0003, sr4, 0, 0, 0, 0}, // count=2
		{"12-24 11:29", bjtMS(12, 24, 11, 29), 38.4791, 0.2096, sr4, 864.28, 0, 0, 0},
		{"12-24 12:05", bjtMS(12, 24, 12, 5), 38.4992, 0.2900, sr4, 864.34, 0, 0, 0},
		{"12-24 12:52", bjtMS(12, 24, 12, 52), 38.6712, 0.9782, sr4, 0, 0, 0, 0},
		{"12-24 13:42", bjtMS(12, 24, 13, 42), 38.7386, 1.2476, sr4, 0, 0, 0, 0},
		{"12-24 13:58", bjtMS(12, 24, 13, 58), 39.8480, 2.6852, sr4, 0, 1, 0, 1},
		{"12-24 14:18", bjtMS(12, 24, 14, 18), 39.8947, 2.8721, sr4, 0, 1, 0, 1},
		// Session sr5: cross-window carry=1 from 13:58 -> +3 same-window -> refunds -> clean at 19:25
		{"12-24 14:36", bjtMS(12, 24, 14, 36), 39.9997, 0.0272, sr5, 0, 0, 1, 1},
		{"12-24 14:51", bjtMS(12, 24, 14, 51), 40.0427, 0.1994, sr5, 0, 0, 1, 1},
		{"12-24 15:06", bjtMS(12, 24, 15, 6), 40.1008, 0.4315, sr5, 0, 0, 1, 1},
		{"12-24 15:21", bjtMS(12, 24, 15, 21), 41.9460, 4.3069, sr5, 0, 1, 1, 2},
		{"12-24 15:36", bjtMS(12, 24, 15, 36), 44.0504, 6.7243, sr5, 0, 3, 1, 4},
		{"12-24 16:23", bjtMS(12, 24, 16, 23), 45.0277, 10.1834, sr5, 899.72, 3, 1, 4},
		{"12-24 16:38", bjtMS(12, 24, 16, 38), 45.0277, 10.1834, sr5, 901.67, 3, 1, 4},
		{"12-24 17:08", bjtMS(12, 24, 17, 8), 45.3508, 12.5578, sr5, 907.21, 3, 1, 4}, // session-only +1
		{"12-24 17:26", bjtMS(12, 24, 17, 26), 45.3849, 12.6941, sr5, 909.50, 3, 1, 4},
		{"12-24 17:41", bjtMS(12, 24, 17, 41), 44.4113, 11.7997, sr5, 913.93, 2, 1, 3},
		{"12-24 17:57", bjtMS(12, 24, 17, 57), 45.4533, 12.9676, sr5, 914.07, 3, 1, 4},
		{"12-24 18:14", bjtMS(12, 24, 18, 14), 45.8537, 13.9908, sr5, 916.77, 3, 1, 4},
		{"12-24 18:31", bjtMS(12, 24, 18, 31), 45.0311, 12.6567, sr5, 0, 3, 1, 4},
		{"12-24 18:46", bjtMS(12, 24, 18, 46), 44.0971, 11.9206, sr5, 0, 2, 1, 3},
		{"12-24 19:02", bjtMS(12, 24, 19, 2), 42.4380, 12.2017, sr5, 919.56, 0, 0, 0},
		{"12-24 19:18", bjtMS(12, 24, 19, 18), 42.0067, 11.0552, sr5, 922.98, 0, 0, 0},
		{"12-24 19:25", bjtMS(12, 24, 19, 25), 42.0198, 11.1074, sr5, 922.98, 0, 0, 0},
		// Session sr6: clean open (session-only +1) -> +1 weekly at 19:46 -> confirmed 20:04
		{"12-24 19:33", bjtMS(12, 24, 19, 33), 42.0808, 1.2256, sr6, 922.98, 0, 0, 0},
		{"12-24 19:46", bjtMS(12, 24, 19, 46), 43.0979, 1.6378, sr6, 926.39, 0, 0, 0}, // count=2
		{"12-24 20:04", bjtMS(12, 24, 20, 4), 43.1390, 2.0476, sr6, 927.45, 1, 0, 1},
	}
}

func makeSpenders() []Member {
	return []Member{
		{Name: "m1", Amount: Amount{Input: 500}},
		{Name: "m2", Amount: Amount{Input: 200}},
		{Name: "m3", Amount: Amount{Input: 100}},
	}
}

func TestUltraReplayMultiLayerCrossValidation(t *testing.T) {
	rows := ultraReplayData()
	var samples []officialQuotaSample
	var obs []QuotaObservation
	var rawEsts, oldEsts, newEsts []float64

	t.Log("time        | used%   | usd     | rawEst | oldR | oldEst | newR(S+C) | newEst | note")
	for i, r := range rows {
		samples = append(samples, officialQuotaSample{
			Pool: "Gemini", Reset: testCycleReset, Read: r.at,
			Used: r.used, SessionUsed: f64(r.sess), SessionReset: r.sr, Source: vpsQuotaSource,
		})
		if r.usd > 0 {
			obs = append(obs, QuotaObservation{At: r.at, Used: r.used, USD: f64(r.usd)})
		}
		states := buildReserveTimeline(samples, obs, 0)
		got := states[len(states)-1]
		if got.same != r.wantS || got.carry != r.wantC || got.total != r.wantT {
			t.Errorf("%s (#%d): got same=%v carry=%v total=%v, want same=%v carry=%v total=%v",
				r.label, i, got.same, got.carry, got.total, r.wantS, r.wantC, r.wantT)
		}
		if r.usd > 0 && r.at >= bjtMS(12, 24, 0, 0) && r.label != "12-24 19:02" {
			// Compute old baseline (raw same-window qMin without sessOnlyBias or carry)
			oldQMin, oldCnt, oldUsedMin := math.Inf(1), 0, 0.0
			for _, s := range samples {
				if s.SessionReset != r.sr || s.Read > r.at {
					continue
				}
				oldCnt++
				if q := s.Used - *s.SessionUsed/sessionScale; q < oldQMin {
					oldQMin, oldUsedMin = q, s.Used
				}
			}
			oldR := 0.0
			if oldCnt >= minReserveSamples {
				qNow := r.used - r.sess/sessionScale
				if op := math.Floor((qNow-oldQMin)/reserveStep + reserveRoundUp + 1e-9); op >= 1 {
					oldR = min(op, maxActiveReserve, r.used-oldUsedMin, r.used-minReservedUsedLeft)
				}
			}
			pool := Pool{
				Name: "Gemini", Reset: testCycleReset, Read: r.at, Used: f64(r.used),
				AtRead: r.usd, Coverage: "complete", Members: makeSpenders(), Observations: obs,
			}
			res := analyzeReserve(samples, &pool)
			rawE := r.usd / (r.used / 100.0)
			oldE := r.usd / ((r.used - oldR) / 100.0)
			newE := r.usd / ((r.used - res.total) / 100.0)
			rawEsts = append(rawEsts, rawE)
			oldEsts = append(oldEsts, oldE)
			newEsts = append(newEsts, newE)
			t.Logf("%-11s | %7.4f | %7.2f | %6.0f | %4.0f | %6.0f | %4.0f(%1.0f+%1.0f) | %6.0f | cons=%s",
				r.label, r.used, r.usd, rawE, oldR, oldE, res.total, res.same, res.carry, newE, res.consistency)
		}
	}

	stats := func(vals []float64) (mean, rng, sd float64) {
		minV, maxV, sum := vals[0], vals[0], 0.0
		for _, v := range vals {
			sum += v
			if v < minV {
				minV = v
			}
			if v > maxV {
				maxV = v
			}
		}
		mean = sum / float64(len(vals))
		var sq float64
		for _, v := range vals {
			sq += (v - mean) * (v - mean)
		}
		return mean, maxV - minV, math.Sqrt(sq / float64(len(vals)))
	}
	rM, rR, rSD := stats(rawEsts)
	oM, oR, oSD := stats(oldEsts)
	nM, nR, nSD := stats(newEsts)
	t.Logf("SUMMARY (n=%d): RAW mean=$%.0f range=$%.0f sd=$%.1f | OLD mean=$%.0f range=$%.0f sd=$%.1f | NEW mean=$%.0f range=$%.0f sd=$%.1f",
		len(rawEsts), rM, rR, rSD, oM, oR, oSD, nM, nR, nSD)
	if nSD >= oSD || nR >= oR {
		t.Fatalf("expected 5-layer estimate to tighten variance vs old single-window: old(range=%.0f, sd=%.1f) new(range=%.0f, sd=%.1f)", oR, oSD, nR, nSD)
	}
}

func TestMemberSideBridgeAndRefundAdjustment(t *testing.T) {
	rows := ultraReplayData()
	var samples []officialQuotaSample
	var obs []QuotaObservation
	for _, r := range rows {
		if r.at > bjtMS(12, 24, 18, 14) {
			break
		}
		samples = append(samples, officialQuotaSample{
			Pool: "Gemini", Reset: testCycleReset, Read: r.at,
			Used: r.used, SessionUsed: f64(r.sess), SessionReset: r.sr, Source: vpsQuotaSource,
		})
		if r.usd > 0 {
			obs = append(obs, QuotaObservation{At: r.at, Used: r.used, USD: f64(r.usd)})
		}
	}

	// Case 1: Member reports unchanged/slightly higher used% 10min after official 18:14 (total=4)
	poolBridge := Pool{
		Name: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 18, 24),
		Used: f64(45.92), AtRead: 918.0, Coverage: "complete", Members: makeSpenders(), Observations: obs,
	}
	res := analyzeReserve(samples, &poolBridge)
	if res.total != 4 || !res.bridged || res.memberDropped {
		t.Fatalf("bridge keep: got %+v, want total=4 bridged=true memberDropped=false", res)
	}
	poolBridge.reserve = res
	poolBridge.activeReserve = res.total
	est := (*Server)(nil).resolvePoolEstimateLocal("", &poolBridge)
	if !strings.Contains(est.Note, "含跨窗残留 1%") || !strings.Contains(est.Note, "沿用官方近期读数") {
		t.Fatalf("bridge note missing provenance: %q", est.Note)
	}

	// Case 2: Member reports used% dropped by 1.0% (45.85 -> 44.85) -> automatically releases 1% (4 -> 3)
	poolDrop1 := Pool{
		Name: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 18, 24),
		Used: f64(44.85), AtRead: 918.0, Coverage: "complete", Members: makeSpenders(), Observations: obs,
	}
	resDrop := analyzeReserve(samples, &poolDrop1)
	if resDrop.total != 3 || !resDrop.bridged || !resDrop.memberDropped {
		t.Fatalf("member drop 1%%: got %+v, want total=3 bridged=true memberDropped=true", resDrop)
	}

	// Case 3: Member reports used% dropped 0.58% below official 20:04 (R=1: 43.139 -> 42.56) -> conservative 0
	var samplesAll []officialQuotaSample
	var obsAll []QuotaObservation
	for _, r := range rows {
		samplesAll = append(samplesAll, officialQuotaSample{
			Pool: "Gemini", Reset: testCycleReset, Read: r.at,
			Used: r.used, SessionUsed: f64(r.sess), SessionReset: r.sr, Source: vpsQuotaSource,
		})
		if r.usd > 0 {
			obsAll = append(obsAll, QuotaObservation{At: r.at, Used: r.used, USD: f64(r.usd)})
		}
	}
	pool2011 := Pool{
		Name: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 20, 11),
		Used: f64(42.5599), AtRead: 929.50, Coverage: "complete", Members: makeSpenders(), Observations: obsAll,
	}
	res2011 := analyzeReserve(samplesAll, &pool2011)
	if res2011.total != 0 {
		t.Fatalf("20:11 member 0.58%% below official R=1: got total=%v, want 0", res2011.total)
	}

	// Case 4: Member reading older than 25min bridge window -> 0 deduction
	poolStale := Pool{
		Name: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 18, 45),
		Used: f64(45.92), AtRead: 918.0, Coverage: "complete", Members: makeSpenders(), Observations: obs,
	}
	if got := analyzeReserve(samples, &poolStale); got.total != 0 {
		t.Fatalf("stale bridge >25min: got total=%v, want 0", got.total)
	}
}

func TestSyntheticCounterexampleRealLeakNeverMaskedAsReserve(t *testing.T) {
	sr := bjtMS(12, 24, 23, 0)
	t0 := bjtMS(12, 24, 18, 0)
	// Clean rest anchor establishing F_rest = $2200 (20% -> $440), followed by
	// a real 3% leak (Δused = +3.0%, ΔsessionUsed = +12.0%, ΔUSD = $0).
	samples := []officialQuotaSample{
		{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 15*60000, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 30*60000, Used: 23.0, SessionUsed: f64(12.0), SessionReset: sr},
	}
	obs := []QuotaObservation{
		{At: t0, Used: 20.0, USD: f64(440.0)},
		{At: t0 + 15*60000, Used: 20.0, USD: f64(440.0)},
		{At: t0 + 30*60000, Used: 23.0, USD: f64(440.0)},
	}
	pool := Pool{
		Name: "Gemini", Reset: testCycleReset, Read: t0 + 30*60000, Used: f64(23.0),
		AtRead: 440.0, Coverage: "complete", Members: makeSpenders(), Observations: obs,
	}
	res := analyzeReserve(samples, &pool)
	if res.total != 0 {
		t.Fatalf("real 3%% leak deducted reserve: got total=%v, want 0", res.total)
	}
	if !res.leakSuspect || res.leakGapUSD < 60 || res.leakGapUSD > 72 {
		t.Fatalf("expected leak_risk with gap ~$66, got %+v", res)
	}
	pool.reserve = res
	est := (*Server)(nil).resolvePoolEstimateLocal("", &pool)
	if est.Bias != EstimateBiasLow || !strings.Contains(est.Note, "疑似漏报") {
		t.Fatalf("expected low bias leak note, got %+v", est)
	}

	audit := QuotaAudit{Status: "ok"}
	audit.applyStructuredAnomalies(QuotaInput{
		Pool: "Gemini", Reset: testCycleReset, Used: f64(23.0), AtRead: 440.0,
		Members: makeSpenders(), Observations: obs, reserve: res,
	})
	if audit.Status != "review" {
		t.Fatalf("expected audit status=review, got %q", audit.Status)
	}
	found := false
	for _, sig := range audit.Signals {
		if sig.Kind == "leak_risk" && strings.Contains(sig.Detail, "非预扣步阶") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected leak_risk signal, got %+v", audit.Signals)
	}
}

func TestCrossWindowCarryAbsorbedByRealSpend(t *testing.T) {
	sr1 := bjtMS(12, 24, 14, 0)
	sr2 := bjtMS(12, 24, 19, 0)
	t0 := bjtMS(12, 24, 13, 0)
	samples := []officialQuotaSample{
		{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 15*60000, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 30*60000, Used: 21.0, SessionUsed: f64(1.0), SessionReset: sr1}, // +1% reserve
		// Cross into sr2: used stays flat while ΔUSD = +$22 (= +1% at $2200) absorbs it.
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 90*60000, Used: 21.0, SessionUsed: f64(0.2), SessionReset: sr2},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 105*60000, Used: 21.0, SessionUsed: f64(0.8), SessionReset: sr2},
	}
	obs := []QuotaObservation{
		{At: t0, Used: 20.0, USD: f64(440.0)},
		{At: t0 + 30*60000, Used: 21.0, USD: f64(440.0)},
		{At: t0 + 90*60000, Used: 21.0, USD: f64(440.0)},
		{At: t0 + 105*60000, Used: 21.0, USD: f64(462.0)}, // +$22 absorbs +1% carry
	}
	states := buildReserveTimeline(samples, obs, 2200.0)
	if states[3].carry != 1 {
		t.Fatalf("at 90m before absorption: got carry=%v, want 1", states[3].carry)
	}
	if states[4].carry != 0 || states[4].total != 0 {
		t.Fatalf("at 105m after $22 absorption: got carry=%v total=%v, want 0", states[4].carry, states[4].total)
	}
}

func TestReserveMetaNeverLeaksIntoJSON(t *testing.T) {
	pool := Pool{
		Name: "Gemini", Reset: testCycleReset, Used: f64(45.0), AtRead: 900.0,
		activeReserve: 3,
		reserve:       reserveEstimate{same: 2, carry: 1, total: 3, fRest: 2200, fSlope: 2180, consistency: "converged", leakSuspect: true, leakGapUSD: 60},
	}
	data, err := json.Marshal(pool)
	if err != nil {
		t.Fatal(err)
	}
	lower := strings.ToLower(string(data))
	for _, forbidden := range []string{"reserve", "frest", "fslope", "leaksuspect", "consistency"} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("internal field %q leaked into JSON: %s", forbidden, data)
		}
	}
}

func TestClassifyConsistency(t *testing.T) {
	if got := classifyConsistency(2200, 2180, 2210); got != "converged" {
		t.Fatalf("converged: got %q", got)
	}
	if got := classifyConsistency(2200, 2000, 2250); got != "mild_deviation" {
		t.Fatalf("mild_deviation: got %q", got)
	}
	if got := classifyConsistency(2200, 1500, 2300); got != "strong_deviation" {
		t.Fatalf("strong_deviation: got %q", got)
	}
}

// TestLeakRiskNoFalsePositiveOnStaleObsWithRealBuckets reproduces the
// 2026-12-24 19:33 -> 21:37 Ultra false positive (Item #168) using strictly
// anonymized readings: pool.Observations froze at $932.78 (and had an inflated
// rest anchor $868.41), while member 30-min buckets cleanly recorded real spend
// (+$31.27 tail-lagged / +$34.89 full). Must produce zero leak_risk alarms.
func TestLeakRiskNoFalsePositiveOnStaleObsWithRealBuckets(t *testing.T) {
	sr5 := bjtMS(12, 24, 19, 31)
	sr6 := bjtMS(12, 25, 0, 31)
	samples := []officialQuotaSample{
		// Clean rest anchor at 09:32 (38.4267%, sessionUsed=0%)
		{Pool: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 9, 32), Used: 38.4267, SessionUsed: f64(0.0), SessionReset: bjtMS(12, 24, 14, 31), Source: vpsQuotaSource},
		// Closing sr5 sample at 19:25
		{Pool: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 19, 25), Used: 42.0198, SessionUsed: f64(11.1074), SessionReset: sr5, Source: vpsQuotaSource},
		// sr6 window: 19:33 -> 19:46 (+1.02% / +0.41% precharge step) -> 21:37 (du=+2.15%, ds=+6.21%)
		{Pool: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 19, 33), Used: 42.0808, SessionUsed: f64(1.2256), SessionReset: sr6, Source: vpsQuotaSource},
		{Pool: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 19, 46), Used: 43.0979, SessionUsed: f64(1.6378), SessionReset: sr6, Source: vpsQuotaSource},
		{Pool: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 20, 4), Used: 43.1390, SessionUsed: f64(2.0476), SessionReset: sr6, Source: vpsQuotaSource},
		{Pool: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 20, 19), Used: 43.2154, SessionUsed: f64(2.3533), SessionReset: sr6, Source: vpsQuotaSource},
		{Pool: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 20, 24), Used: 43.2438, SessionUsed: f64(2.4668), SessionReset: sr6, Source: vpsQuotaSource},
		{Pool: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 20, 39), Used: 43.3420, SessionUsed: f64(3.8596), SessionReset: sr6, Source: vpsQuotaSource},
		{Pool: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 20, 55), Used: 43.6538, SessionUsed: f64(5.1071), SessionReset: sr6, Source: vpsQuotaSource},
		{Pool: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 21, 11), Used: 44.0020, SessionUsed: f64(6.4998), SessionReset: sr6, Source: vpsQuotaSource},
		{Pool: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 21, 26), Used: 44.1399, SessionUsed: f64(7.0513), SessionReset: sr6, Source: vpsQuotaSource},
		{Pool: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 21, 37), Used: 44.2355, SessionUsed: f64(7.4336), SessionReset: sr6, Source: vpsQuotaSource},
	}

	// Poisoned Observations: inflated rest USD ($868.41 -> $2260) and frozen tail at $932.78.
	staleObs := []QuotaObservation{
		{At: bjtMS(12, 24, 9, 32), Used: 38.4267, USD: f64(868.41)},
		{At: bjtMS(12, 24, 19, 34), Used: 42.4746, USD: f64(931.73)},
		{At: bjtMS(12, 24, 19, 50), Used: 42.5185, USD: f64(932.78)},
		{At: bjtMS(12, 24, 20, 11), Used: 42.5599, USD: f64(932.78)},
		{At: bjtMS(12, 24, 21, 37), Used: 44.2355, USD: f64(932.78)},
	}

	bSec := func(h, m int) int64 { return bjtMS(12, 24, h, m) / 1000 }
	membersWithBuckets := func(tailAmt float64) []Member {
		// Split across two active members so reserve logic stays enabled.
		return []Member{
			{
				Name: "m1", At: bjtMS(12, 24, 21, 45),
				Amount: Amount{Input: 842.40 + 80.55 + 5.88 + 7.69 + 15.25 + tailAmt},
				buckets: []UsageBucket{
					{At: bSec(9, 0), Input: 842.40},
					{At: bSec(19, 0), Input: 80.55},
					{At: bSec(19, 30), Input: 5.88},
					{At: bSec(20, 0), Input: 7.69},
					{At: bSec(20, 30), Input: 15.25},
					{At: bSec(21, 0), Input: tailAmt},
				},
			},
			{Name: "m2", At: bjtMS(12, 24, 21, 45), Amount: Amount{Input: 0.01}, buckets: []UsageBucket{{At: bSec(9, 0), Input: 0.01}}},
		}
	}

	for _, tc := range []struct {
		name    string
		tailAmt float64 // makes 19:30 -> 21:30 delta = 5.88+7.69+15.25+tailAmt
	}{
		{"tail_lag_31_27", 2.45}, // delta = $31.27 (matches real ~$2.53 tail lag)
		{"full_34_89", 6.07},     // delta = $34.89 (matches full settled bucket sum)
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := Pool{
				Name: "Gemini", Start: bjtMS(12, 20, 17, 37), Reset: testCycleReset,
				Read: bjtMS(12, 24, 21, 46), Used: f64(43.8285),
				AtRead: 954.23 + tc.tailAmt, Coverage: "complete",
				Members: membersWithBuckets(tc.tailAmt), Observations: staleObs,
			}
			res := analyzeReserve(samples, &pool)
			if res.leakSuspect {
				t.Fatalf("false leak_risk fired with stale obs + real buckets: %+v", res)
			}
			if res.fRest < 2180 || res.fRest > 2210 {
				t.Fatalf("expected bucket-anchored fRest ~$2192 (not stale obs $2260), got %.2f", res.fRest)
			}
			pool.reserve = res
			pool.activeReserve = res.total
			est := (*Server)(nil).resolvePoolEstimateLocal("", &pool)
			if strings.Contains(est.Note, "疑似漏报") || est.Bias == EstimateBiasLow {
				t.Fatalf("unexpected low-bias leak note: %+v", est)
			}
		})
	}

	// Also verify UsageTimeline-only pool (no unexported member.buckets) avoids the false positive.
	t.Run("usage_timeline_only", func(t *testing.T) {
		pool := Pool{
			Name: "Gemini", Start: bjtMS(12, 20, 17, 37), Reset: testCycleReset,
			Read: bjtMS(12, 24, 21, 46), Used: f64(43.8285),
			AtRead: 957.84, Coverage: "complete",
			Members: makeSpenders(), Observations: staleObs,
			UsageTimeline: []MemberPoint{
				{At: bjtMS(12, 24, 9, 30), USD: 842.40},
				{At: bjtMS(12, 24, 19, 30), USD: 922.95},
				{At: bjtMS(12, 24, 20, 0), USD: 928.83},
				{At: bjtMS(12, 24, 20, 30), USD: 936.52},
				{At: bjtMS(12, 24, 21, 0), USD: 951.77},
				{At: bjtMS(12, 24, 21, 30), USD: 957.84},
			},
		}
		res := analyzeReserve(samples, &pool)
		if res.leakSuspect {
			t.Fatalf("false leak_risk fired with UsageTimeline: %+v", res)
		}
	})
}

func TestBucketCumulativeUSDAlignmentAndFallback(t *testing.T) {
	bSec := func(h, m int) int64 { return bjtMS(12, 24, h, m) / 1000 }
	pool := &Pool{
		Name: "Gemini", Start: bjtMS(12, 24, 18, 0), Reset: testCycleReset, Read: bjtMS(12, 24, 20, 0),
		Members: []Member{
			{
				Name: "m1", At: bjtMS(12, 24, 19, 50), Amount: Amount{Input: 16},
				buckets: []UsageBucket{
					{At: bSec(19, 0), Input: 10}, // [19:00, 19:30)
					{At: bSec(19, 30), Input: 6}, // [19:30, 19:50] (clamped to tailAt)
				},
			},
			// Exempt member must be ignored.
			{
				Name: "ex", Coverage: "exempt", At: bjtMS(12, 24, 19, 50), Amount: Amount{Input: 999},
				buckets: []UsageBucket{{At: bSec(19, 0), Input: 999}},
			},
		},
		// Stale observations must NOT be used when buckets exist.
		Observations: []QuotaObservation{{At: bjtMS(12, 24, 19, 30), Used: 10, USD: f64(500)}},
	}

	// Just before 19:30 boundary: 29/30 of $10 = $9.67 (not $0 cliff).
	uBefore, ok := bucketCumulativeUSD(pool, bjtMS(12, 24, 19, 29))
	if !ok || math.Abs(uBefore-10.0*(29.0/30.0)) > 0.01 {
		t.Fatalf("at 19:29 got (%v, %v), want ~%.4f", uBefore, ok, 10.0*(29.0/30.0))
	}
	// Exact boundary 19:30: $10.00.
	uBound, ok := bucketCumulativeUSD(pool, bjtMS(12, 24, 19, 30))
	if !ok || math.Abs(uBound-10.0) > 1e-6 {
		t.Fatalf("at 19:30 got (%v, %v), want 10.0", uBound, ok)
	}
	// 10 min into clamped [19:30, 19:50] bucket: $10 + $3 = $13.
	uMid, ok := bucketCumulativeUSD(pool, bjtMS(12, 24, 19, 40))
	if !ok || math.Abs(uMid-13.0) > 1e-6 {
		t.Fatalf("at 19:40 got (%v, %v), want 13.0", uMid, ok)
	}
	// After tailAt: full $16.00.
	uEnd, ok := bucketCumulativeUSD(pool, bjtMS(12, 24, 20, 0))
	if !ok || math.Abs(uEnd-16.0) > 1e-6 {
		t.Fatalf("at 20:00 got (%v, %v), want 16.0", uEnd, ok)
	}

	// Fallback to Observations only when both buckets and UsageTimeline are absent.
	obsOnly := &Pool{
		Name: "Gemini", Start: bjtMS(12, 24, 18, 0), Reset: testCycleReset,
		Observations: []QuotaObservation{{At: bjtMS(12, 24, 19, 30), Used: 10, USD: f64(500)}},
	}
	uFallback, ok := bucketCumulativeUSD(obsOnly, bjtMS(12, 24, 19, 35))
	if !ok || math.Abs(uFallback-500.0) > 1e-6 {
		t.Fatalf("obs fallback got (%v, %v), want 500.0", uFallback, ok)
	}
}

func TestDetectLeakRiskTightenedWithRealUsedDelta(t *testing.T) {
	sr := bjtMS(12, 24, 23, 0)
	t0 := bjtMS(12, 24, 18, 0)
	samples := []officialQuotaSample{
		{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 15*60000, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr},
		// Mixed +1% reservation + real +1.05% spend: du=2.05%, ds=5.20% -> realUsedDelta=1.30% < 1.5%.
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 30*60000, Used: 22.05, SessionUsed: f64(5.20), SessionReset: sr},
	}
	flatObs := []QuotaObservation{
		{At: t0, Used: 20.0, USD: f64(440.0)},
		{At: t0 + 30*60000, Used: 22.05, USD: f64(440.0)},
	}
	if suspect, _, _, _, msg := detectLeakRisk(samples, flatObs, 2200.0, 0); suspect {
		t.Fatalf("mixed precharge with realUsedDelta=1.30%% falsely flagged: %s", msg)
	}

	// Real 3% leak backed by buckets (dUSD=$0 while du=+3%, ds=+12%) must still fire with 0 reserve.
	leakSamples := []officialQuotaSample{
		{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 15*60000, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 30*60000, Used: 23.0, SessionUsed: f64(12.0), SessionReset: sr},
	}
	bPool := Pool{
		Name: "Gemini", Start: bjtMS(12, 24, 10, 0), Reset: testCycleReset,
		Read: t0 + 30*60000, Used: f64(23.0), AtRead: 440.0, Coverage: "complete",
		Members: []Member{
			{Name: "m1", At: t0 + 30*60000, Amount: Amount{Input: 400}, buckets: []UsageBucket{{At: bjtMS(12, 24, 12, 0) / 1000, Input: 400}}},
			{Name: "m2", At: t0 + 30*60000, Amount: Amount{Input: 40}, buckets: []UsageBucket{{At: bjtMS(12, 24, 12, 0) / 1000, Input: 40}}},
		},
	}
	res := analyzeReserve(leakSamples, &bPool)
	if res.total != 0 || !res.leakSuspect || res.leakGapUSD < 60 || res.leakGapUSD > 72 {
		t.Fatalf("bucket-backed real 3%% leak failed: %+v", res)
	}
}

func TestActiveReserveGatedToGeminiOnly(t *testing.T) {
	dir := t.TempDir()
	baseSamples := sessionSamples(len(todaySession))
	last := baseSamples[len(baseSamples)-1]

	writePoolSamples := func(poolName string, src []officialQuotaSample) {
		var lines []string
		for i := len(src) - 1; i >= 0; i-- {
			s := src[i]
			s.Pool = poolName
			data, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, string(data))
		}
		if err := os.WriteFile(officialQuotaPath(dir, "Ultra-gate", poolName), []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	// Non-Gemini pools must always clear activeReserve and reserve, and never
	// emit 4:1 leak_risk false positives.
	for _, poolName := range []string{"Claude & GPT", "Claude", "GPT"} {
		writePoolSamples(poolName, baseSamples)
		pool := Pool{
			Name: poolName, Reset: testCycleReset, Read: last.Read, Used: f64(last.Used),
			AtRead: 900, Coverage: "complete", Members: makeSpenders(),
			activeReserve: 2,
			reserve:       reserveEstimate{total: 2, same: 2, leakSuspect: true, leakGapUSD: 50},
		}
		annotateActiveReserve(dir, "Ultra-gate", &pool)
		if pool.activeReserve != 0 || pool.reserve != (reserveEstimate{}) {
			t.Fatalf("%s: expected zero activeReserve and reserve, got activeReserve=%v reserve=%+v", poolName, pool.activeReserve, pool.reserve)
		}

		// Direct analyzeReserve call with leak-shaped samples must also be gated off.
		sr := bjtMS(12, 24, 23, 0)
		t0 := bjtMS(12, 24, 18, 0)
		leakSamples := []officialQuotaSample{
			{Pool: poolName, Reset: testCycleReset, Read: t0, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr},
			{Pool: poolName, Reset: testCycleReset, Read: t0 + 15*60000, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr},
			{Pool: poolName, Reset: testCycleReset, Read: t0 + 30*60000, Used: 23.0, SessionUsed: f64(12.0), SessionReset: sr},
		}
		leakPool := Pool{
			Name: poolName, Reset: testCycleReset, Read: t0 + 30*60000, Used: f64(23.0),
			AtRead: 440.0, Coverage: "complete", Members: makeSpenders(),
			Observations: []QuotaObservation{
				{At: t0, Used: 20.0, USD: f64(440.0)},
				{At: t0 + 30*60000, Used: 23.0, USD: f64(440.0)},
			},
		}
		if res := analyzeReserve(leakSamples, &leakPool); res != (reserveEstimate{}) {
			t.Fatalf("%s direct analyzeReserve: got %+v, want zero", poolName, res)
		}
	}

	// Gemini pool remains enabled and computes the expected 3% active reserve.
	writePoolSamples("Gemini", baseSamples)
	gemPool := Pool{
		Name: "Gemini", Reset: testCycleReset, Read: last.Read, Used: f64(last.Used),
		AtRead: 900, Coverage: "complete", Members: makeSpenders(),
	}
	annotateActiveReserve(dir, "Ultra-gate", &gemPool)
	if gemPool.activeReserve != 3 || gemPool.reserve.total != 3 {
		t.Fatalf("Gemini: got activeReserve=%v reserve=%+v, want 3", gemPool.activeReserve, gemPool.reserve)
	}
}

func TestLaggingMemberReadRejectedByBidirectionalAgeGuard(t *testing.T) {
	rows := ultraReplayData()
	var samples []officialQuotaSample
	var obs []QuotaObservation
	for _, r := range rows {
		if r.at > bjtMS(12, 24, 18, 14) {
			break
		}
		samples = append(samples, officialQuotaSample{
			Pool: "Gemini", Reset: testCycleReset, Read: r.at,
			Used: r.used, SessionUsed: f64(r.sess), SessionReset: r.sr, Source: vpsQuotaSource,
		})
		if r.usd > 0 {
			obs = append(obs, QuotaObservation{At: r.at, Used: r.used, USD: f64(r.usd)})
		}
	}
	// Official latest snapshot is 18:14 with used=45.8537%, total reserve=4.

	// Lagging member read 3 hours earlier with lower used% must NOT bridge or trigger memberDropped.
	lagDrop := Pool{
		Name: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 15, 14),
		Used: f64(44.0), AtRead: 880.0, Coverage: "complete", Members: makeSpenders(), Observations: obs,
	}
	resLagDrop := analyzeReserve(samples, &lagDrop)
	if resLagDrop.total != 0 || resLagDrop.bridged || resLagDrop.memberDropped || resLagDrop.fromOfficial {
		t.Fatalf("lagging drop read entered bridge/refund: %+v", resLagDrop)
	}

	// Lagging member read 3 hours earlier with matching used% must NOT match official either.
	lagSame := Pool{
		Name: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 15, 14),
		Used: f64(45.8537), AtRead: 916.77, Coverage: "complete", Members: makeSpenders(), Observations: obs,
	}
	resLagSame := analyzeReserve(samples, &lagSame)
	if resLagSame.total != 0 || resLagSame.fromOfficial || resLagSame.bridged || resLagSame.memberDropped {
		t.Fatalf("lagging matching read should be rejected: %+v", resLagSame)
	}

	// Small clock skew (-1 min, within -reserveClockSkewMS) is still tolerated.
	skewPool := Pool{
		Name: "Gemini", Reset: testCycleReset, Read: bjtMS(12, 24, 18, 13),
		Used: f64(45.8537), AtRead: 916.77, Coverage: "complete", Members: makeSpenders(), Observations: obs,
	}
	resSkew := analyzeReserve(samples, &skewPool)
	if resSkew.total != 4 || !resSkew.fromOfficial {
		t.Fatalf("small negative clock skew (-1m) should match official: got %+v", resSkew)
	}

	// activeReservation helper must also reject lagging member read.
	last := samples[len(samples)-1]
	if got := activeReservation(samples, last.Used, last.Read-3*3600*1000); got != 0 {
		t.Fatalf("activeReservation accepted lagging read: got %v, want 0", got)
	}
}

func TestCrossWindowCarrySingleRefundWithPositiveSessionSpend(t *testing.T) {
	sr1 := bjtMS(12, 24, 14, 0)
	sr2 := bjtMS(12, 24, 19, 0)
	t0 := bjtMS(12, 24, 13, 0)
	samples := []officialQuotaSample{
		// Window sr1: open 2 reservations (+2.0% weekly, +2.0% session -> dq = +1.50 = 2 * reserveStep).
		{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 38.0, SessionUsed: f64(0.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 15*60000, Used: 38.0, SessionUsed: f64(0.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 30*60000, Used: 40.0, SessionUsed: f64(2.0), SessionReset: sr1},
		// Window sr2: carry = 2.0 survives reset (non-zero sessionUsed so not a pure rest reset).
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 75*60000, Used: 40.0, SessionUsed: f64(0.2), SessionReset: sr2},
		// Single -1.0% weekly refund accompanied by +2.0% session growth must release only 1.0 unit (carry 2 -> 1).
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 90*60000, Used: 39.0, SessionUsed: f64(2.2), SessionReset: sr2},
		// Second -1.0% weekly refund releases the remaining 1.0 unit (carry 1 -> 0).
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 105*60000, Used: 38.0, SessionUsed: f64(2.2), SessionReset: sr2},
	}
	states := buildReserveTimeline(samples, nil, 0)
	if len(states) != len(samples) {
		t.Fatalf("expected %d states, got %d", len(samples), len(states))
	}
	if states[2].same != 2 || states[2].total != 2 {
		t.Fatalf("sr1 open reserve: got %+v, want same=2 total=2", states[2])
	}
	if states[3].carry != 2 || states[3].total != 2 {
		t.Fatalf("sr2 open carry: got %+v, want carry=2 total=2", states[3])
	}
	if states[4].carry != 1 || states[4].total != 1 {
		t.Fatalf("sr2 after -1%% drop +2%% session: got carry=%v total=%v, want carry=1 total=1", states[4].carry, states[4].total)
	}
	if states[5].carry != 0 || states[5].total != 0 {
		t.Fatalf("sr2 after second -1%% drop: got carry=%v total=%v, want 0", states[5].carry, states[5].total)
	}
}

func TestCrossWindowCarryMultiUnitSimultaneousPureRefund(t *testing.T) {
	sr1 := bjtMS(12, 24, 14, 0)
	sr2 := bjtMS(12, 24, 19, 0)
	t0 := bjtMS(12, 24, 13, 0)

	t.Run("two_unit_pure_refund_releases_two_units", func(t *testing.T) {
		samples := []officialQuotaSample{
			// Window sr1: open 2 reservations (+2.0% weekly, +2.0% session -> dq = +1.50 = 2 * reserveStep).
			{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 38.0, SessionUsed: f64(0.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 15*60000, Used: 38.0, SessionUsed: f64(0.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 30*60000, Used: 40.0, SessionUsed: f64(2.0), SessionReset: sr1},
			// Window sr2: carry = 2.0 survives reset.
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 75*60000, Used: 40.0, SessionUsed: f64(2.2), SessionReset: sr2},
			// Simultaneous 2-unit pure refund (du = -2.0, ds = -2.0 -> below = 1.50 = 2 * reserveStep) releases 2 units.
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 90*60000, Used: 38.0, SessionUsed: f64(0.2), SessionReset: sr2},
		}
		states := buildReserveTimeline(samples, nil, 0)
		if states[2].same != 2 || states[2].total != 2 {
			t.Fatalf("sr1 open reserve: got %+v, want same=2 total=2", states[2])
		}
		if states[3].carry != 2 || states[3].total != 2 {
			t.Fatalf("sr2 open carry: got %+v, want carry=2 total=2", states[3])
		}
		if states[4].carry != 0 || states[4].total != 0 {
			t.Fatalf("sr2 after 2-unit pure refund (du=-2, ds=-2): got carry=%v total=%v, want 0", states[4].carry, states[4].total)
		}
	})

	t.Run("two_unit_pure_refund_from_three_carry_leaves_one", func(t *testing.T) {
		samples := []officialQuotaSample{
			// Window sr1: open 3 reservations (+3.0% weekly, +3.0% session -> dq = +2.25 = 3 * reserveStep).
			{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 38.0, SessionUsed: f64(0.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 15*60000, Used: 38.0, SessionUsed: f64(0.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 30*60000, Used: 41.0, SessionUsed: f64(3.0), SessionReset: sr1},
			// Window sr2: carry = 3.0 survives reset.
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 75*60000, Used: 41.0, SessionUsed: f64(3.2), SessionReset: sr2},
			// Simultaneous 2-unit pure refund (du = -2.0, ds = -2.0) releases 2 units (carry 3 -> 1).
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 90*60000, Used: 39.0, SessionUsed: f64(1.2), SessionReset: sr2},
		}
		states := buildReserveTimeline(samples, nil, 0)
		if states[3].carry != 3 || states[3].total != 3 {
			t.Fatalf("sr2 open carry: got %+v, want carry=3 total=3", states[3])
		}
		if states[4].carry != 1 || states[4].total != 1 {
			t.Fatalf("sr2 after 2-unit pure refund from carry=3: got carry=%v total=%v, want carry=1 total=1", states[4].carry, states[4].total)
		}
	})

	t.Run("three_unit_pure_refund_releases_three_units", func(t *testing.T) {
		samples := []officialQuotaSample{
			// Window sr1: open 3 reservations (+3.0% weekly, +3.0% session -> dq = +2.25 = 3 * reserveStep).
			{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 38.0, SessionUsed: f64(0.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 15*60000, Used: 38.0, SessionUsed: f64(0.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 30*60000, Used: 41.0, SessionUsed: f64(3.0), SessionReset: sr1},
			// Window sr2: carry = 3.0 survives reset.
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 75*60000, Used: 41.0, SessionUsed: f64(3.2), SessionReset: sr2},
			// Simultaneous 3-unit pure refund (du = -3.0, ds = -3.0 -> below = 2.25 = 3 * reserveStep) releases 3 units.
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 90*60000, Used: 38.0, SessionUsed: f64(0.2), SessionReset: sr2},
		}
		states := buildReserveTimeline(samples, nil, 0)
		if states[2].same != 3 || states[2].total != 3 {
			t.Fatalf("sr1 open reserve: got %+v, want same=3 total=3", states[2])
		}
		if states[3].carry != 3 || states[3].total != 3 {
			t.Fatalf("sr2 open carry: got %+v, want carry=3 total=3", states[3])
		}
		if states[4].carry != 0 || states[4].total != 0 {
			t.Fatalf("sr2 after 3-unit pure refund (du=-3, ds=-3): got carry=%v total=%v, want 0", states[4].carry, states[4].total)
		}
	})
}

func TestDetectLeakRiskAcrossFiveHourResetAndAbsorption(t *testing.T) {
	sr1 := bjtMS(12, 24, 19, 0)
	sr2 := bjtMS(12, 25, 0, 0)
	t0 := bjtMS(12, 24, 18, 0)

	// Unreported 3% real spend occurs in sr1, then sr2 resets 15 min later.
	samples := []officialQuotaSample{
		{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 20*60000, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 45*60000, Used: 23.0, SessionUsed: f64(12.0), SessionReset: sr1},
		// 5h window just reset into sr2; no new usage yet.
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 65*60000, Used: 23.0, SessionUsed: f64(0.2), SessionReset: sr2},
	}

	t.Run("unabsorbed_prev_window_leak_persists_after_reset", func(t *testing.T) {
		obs := []QuotaObservation{
			{At: t0, Used: 20.0, USD: f64(440.0)},
			{At: t0 + 45*60000, Used: 23.0, USD: f64(440.0)},
			{At: t0 + 65*60000, Used: 23.0, USD: f64(440.0)},
		}
		suspect, excess, _, gap, detail := detectLeakRiskWithUSD(samples, obsUSDLookup(obs), 2200.0, 0)
		if !suspect || excess < 2.9 || gap < 60 || !strings.Contains(detail, "前序5h窗口") {
			t.Fatalf("expected prev-window leak after 5h reset, got suspect=%v excess=%v gap=%v detail=%q", suspect, excess, gap, detail)
		}
		pool := Pool{
			Name: "Gemini", Reset: testCycleReset, Read: t0 + 65*60000, Used: f64(23.0),
			AtRead: 440.0, Coverage: "complete", Members: makeSpenders(), Observations: obs,
		}
		res := analyzeReserve(samples, &pool)
		if !res.leakSuspect || res.total != 0 {
			t.Fatalf("analyzeReserve missed prev-window leak after reset: %+v", res)
		}
	})

	t.Run("absorbed_by_subsequent_reported_usd", func(t *testing.T) {
		obsAbsorbed := []QuotaObservation{
			{At: t0, Used: 20.0, USD: f64(440.0)},
			{At: t0 + 45*60000, Used: 23.0, USD: f64(440.0)},
			// Delayed upload arrives in sr2 covering the +$66 (= 3% at $2200).
			{At: t0 + 65*60000, Used: 23.0, USD: f64(506.0)},
		}
		suspect, _, _, _, detail := detectLeakRiskWithUSD(samples, obsUSDLookup(obsAbsorbed), 2200.0, 0)
		if suspect {
			t.Fatalf("absorbed prev-window leak should clear, got detail=%q", detail)
		}
	})
}

func TestDetectLeakRiskFallbackBaselinesForHighActivityAndEarlyReset(t *testing.T) {
	sr1 := bjtMS(12, 24, 15, 0)
	sr2 := bjtMS(12, 24, 20, 0)
	t0 := bjtMS(12, 24, 11, 0)

	t.Run("high_activity_fSlope_fallback_detects_leak", func(t *testing.T) {
		// Every sample has sessionUsed > 1.0% so fRest == 0, while 4h clean spend
		// establishes fSlope = $2000 (10% -> 14%, $200 -> $280), followed by a 3% leak.
		samples := []officialQuotaSample{
			{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 10.0, SessionUsed: f64(2.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 2*3600*1000, Used: 12.0, SessionUsed: f64(10.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 4*3600*1000, Used: 14.0, SessionUsed: f64(18.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 4*3600*1000 + 30*60000, Used: 14.5, SessionUsed: f64(2.0), SessionReset: sr2},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 4*3600*1000 + 45*60000, Used: 17.5, SessionUsed: f64(14.0), SessionReset: sr2},
		}
		obs := []QuotaObservation{
			{At: t0, Used: 10.0, USD: f64(200.0)},
			{At: t0 + 2*3600*1000, Used: 12.0, USD: f64(240.0)},
			{At: t0 + 4*3600*1000, Used: 14.0, USD: f64(280.0)},
			{At: t0 + 4*3600*1000 + 30*60000, Used: 14.5, USD: f64(290.0)},
			{At: t0 + 4*3600*1000 + 45*60000, Used: 17.5, USD: f64(290.0)},
		}
		pool := Pool{
			Name: "Gemini", Reset: testCycleReset, Read: t0 + 4*3600*1000 + 45*60000, Used: f64(17.5),
			AtRead: 290.0, Coverage: "complete", Members: makeSpenders(), Observations: obs,
		}
		res := analyzeReserve(samples, &pool)
		if res.fRest != 0 {
			t.Fatalf("expected fRest=0 for continuous high-activity pool, got %v", res.fRest)
		}
		if res.fSlope <= 0 {
			t.Fatalf("expected positive fSlope, got %+v", res)
		}
		if !res.leakSuspect || res.total != 0 || !strings.Contains(res.leakDetail, "增量斜率基线") {
			t.Fatalf("expected fSlope fallback leakSuspect with baseline label, got %+v", res)
		}
	})

	t.Run("fallback_conservative_threshold_avoids_small_noise", func(t *testing.T) {
		// Same high-activity setup, but only +1.8% excess (< leakFallbackMinExcessUsed 2.5%).
		samples := []officialQuotaSample{
			{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 10.0, SessionUsed: f64(2.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 4*3600*1000, Used: 14.0, SessionUsed: f64(18.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 4*3600*1000 + 30*60000, Used: 14.5, SessionUsed: f64(2.0), SessionReset: sr2},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 4*3600*1000 + 45*60000, Used: 16.3, SessionUsed: f64(9.2), SessionReset: sr2},
		}
		obs := []QuotaObservation{
			{At: t0, Used: 10.0, USD: f64(200.0)},
			{At: t0 + 4*3600*1000, Used: 14.0, USD: f64(280.0)},
			{At: t0 + 4*3600*1000 + 30*60000, Used: 14.5, USD: f64(290.0)},
			{At: t0 + 4*3600*1000 + 45*60000, Used: 16.3, USD: f64(290.0)},
		}
		pool := Pool{
			Name: "Gemini", Reset: testCycleReset, Read: t0 + 4*3600*1000 + 45*60000, Used: f64(16.3),
			AtRead: 290.0, Coverage: "complete", Members: makeSpenders(), Observations: obs,
		}
		res := analyzeReserve(samples, &pool)
		if res.leakSuspect {
			t.Fatalf("fallback threshold should reject 1.8%% excess (< 2.5%%), got %+v", res)
		}
	})

	t.Run("same_cycle_early_reset_baseline_fallback", func(t *testing.T) {
		// Short span (<3h so fSlope == 0) and sessionUsed > 1% (fRest == 0),
		// falling back to sameCycleEarlyResetBaseline ($2200).
		samples := []officialQuotaSample{
			{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 5.0, SessionUsed: f64(2.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 20*60000, Used: 8.0, SessionUsed: f64(14.0), SessionReset: sr1},
		}
		obs := []QuotaObservation{
			{At: t0, Used: 5.0, USD: f64(110.0)},
			{At: t0 + 20*60000, Used: 8.0, USD: f64(110.0)},
		}
		pool := Pool{
			Name: "Gemini", Reset: testCycleReset, Read: t0 + 20*60000, Used: f64(8.0),
			AtRead: 110.0, Coverage: "complete", Members: makeSpenders(), Observations: obs,
			History: []Closed{
				{Reason: earlyResetReason, Reset: testCycleReset, End: t0 - 3600*1000, Estimate: 2200.0},
			},
		}
		res := analyzeReserve(samples, &pool)
		if res.fRest != 0 || res.fSlope != 0 {
			t.Fatalf("expected fRest=0 and fSlope=0, got %+v", res)
		}
		if !res.leakSuspect || res.total != 0 || !strings.Contains(res.leakDetail, "同周期早重置前基线") {
			t.Fatalf("expected earlyResetBaseline fallback leakSuspect, got %+v", res)
		}
	})
}

func TestAnalyzeReserveFiltersLateJoinerPreJoinBuckets(t *testing.T) {
	cycleStart := bjtMS(12, 20, 12, 0)
	tRest := bjtMS(12, 22, 10, 0)  // 46h into cycle (well after cycleStart)
	tSlope := bjtMS(12, 22, 14, 0) // +4h after tRest
	tLeak := bjtMS(12, 22, 14, 30)
	lateJoinAt := bjtMS(12, 22, 12, 0) // joined 48h into cycle (> 6h prejoinMinJoinDelayMS)
	sr := bjtMS(12, 22, 18, 0)

	// Clean group spend: $440 at 20% (fRest = $2200), +$44 by 22% (fSlope = $2200),
	// then +3% real leak ($0 reported -> gap ~$66).
	// Late-joining non-owner has a huge $2000 pre-join bucket at 12-21 10:00 (before lateJoinAt).
	samples := []officialQuotaSample{
		{Pool: "Gemini", Reset: testCycleReset, Read: tRest, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr},
		{Pool: "Gemini", Reset: testCycleReset, Read: tSlope, Used: 22.0, SessionUsed: f64(8.0), SessionReset: sr},
		{Pool: "Gemini", Reset: testCycleReset, Read: tLeak, Used: 25.0, SessionUsed: f64(20.0), SessionReset: sr},
	}

	pool := Pool{
		Name: "Gemini", Start: cycleStart, Reset: testCycleReset,
		Read: tLeak, Used: f64(25.0), AtRead: 484.0,
		Total:    Amount{Input: 2484.0}, // includes late joiner's $2000 pre-join bucket
		Coverage: "complete",
		Members: []Member{
			{
				Name: "owner@example.com", At: tLeak, Amount: Amount{Input: 384.0},
				buckets: []UsageBucket{
					{At: bjtMS(12, 21, 10, 0) / 1000, Input: 340.0},
					{At: bjtMS(12, 22, 13, 0) / 1000, Input: 44.0},
				},
			},
			{
				Name: "early@example.com", At: tLeak, Amount: Amount{Input: 100.0},
				buckets: []UsageBucket{
					{At: bjtMS(12, 21, 10, 0) / 1000, Input: 100.0},
				},
			},
			{
				Name: "late@example.com", At: tLeak, Amount: Amount{Input: 2000.0},
				buckets: []UsageBucket{
					// Pre-join bucket strictly before lateJoinAt - 30m grace: must be filtered out.
					{At: bjtMS(12, 21, 10, 0) / 1000, Input: 2000.0},
				},
			},
		},
	}
	joinAt := map[string]int64{
		"owner@example.com": bjtMS(12, 21, 0, 0), // owner is never filtered even if re-joined late
		"early@example.com": cycleStart,
		"late@example.com":  lateJoinAt,
	}

	// Before the leak: verify both fRest and fSlope equal clean $2200 (unpolluted by $2000 pre-join bucket).
	cleanPool := pool
	cleanPool.Read = tSlope
	cleanPool.Used = f64(22.0)
	resClean := analyzeReserveFiltered(samples[:2], &cleanPool, joinAt, "owner@example.com")
	if math.Abs(resClean.fRest-2200.0) > 1.0 {
		t.Fatalf("pre-join bucket polluted fRest: got %.2f, want 2200.0", resClean.fRest)
	}
	if math.Abs(resClean.fSlope-2200.0) > 1.0 {
		t.Fatalf("pre-join bucket polluted fSlope: got %.2f, want 2200.0", resClean.fSlope)
	}

	// After the 3% leak: verify fRest stays $2200 and leak gap (~$66) is unaffected by pre-join buckets.
	res := analyzeReserveFiltered(samples, &pool, joinAt, "owner@example.com")
	if math.Abs(res.fRest-2200.0) > 1.0 {
		t.Fatalf("pre-join bucket polluted fRest after leak: got %.2f, want 2200.0", res.fRest)
	}
	if !res.leakSuspect || res.leakGapUSD < 60 || res.leakGapUSD > 72 {
		t.Fatalf("pre-join bucket distorted leak detection: got %+v, want leakSuspect=true gap~$66", res)
	}

	// Verify unexported filter fields on Pool never leak into JSON.
	pool.memberJoinAt = joinAt
	pool.ownerEmail = "owner@example.com"
	data, err := json.Marshal(pool)
	if err != nil {
		t.Fatal(err)
	}
	lower := strings.ToLower(string(data))
	for _, forbidden := range []string{"memberjoinat", "owneremail"} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("internal field %q leaked into JSON: %s", forbidden, data)
		}
	}
}

func TestCapEffectiveReserveLowUsedBoundaries(t *testing.T) {
	cases := []struct {
		name    string
		used    float64
		reserve float64
		want    float64
	}{
		{name: "at-1pct-floor", used: 1.0, reserve: 1.0, want: 0},
		{name: "tiny-2.5pct-2pct-reserve", used: 2.5, reserve: 2.0, want: 0},
		{name: "tiny-2.5pct-1pct-reserve", used: 2.5, reserve: 1.0, want: 0},
		{name: "ultra-2015-5.10pct-1pct-reserve", used: 5.10084, reserve: 1.0, want: 1.0},
		{name: "ultra-2058-7.35pct-3pct-reserve", used: 7.3548, reserve: 3.0, want: 1.47},
		{name: "ultra-2244-8.87pct-3pct-reserve", used: 8.870292, reserve: 3.0, want: 1.77},
		{name: "low-12pct-3pct-reserve", used: 12.0, reserve: 3.0, want: 2.4},
		{name: "low-12pct-2pct-reserve-uncapped", used: 12.0, reserve: 2.0, want: 2.0},
		{name: "threshold-15pct-4pct-reserve", used: 15.0, reserve: 4.0, want: 3.0},
		{name: "transition-17.5pct-5pct-reserve", used: 17.5, reserve: 5.0, want: 4.0},
		{name: "unlocked-20pct-5pct-reserve", used: 20.0, reserve: 5.0, want: 5.0},
		{name: "unlocked-20pct-3pct-reserve", used: 20.0, reserve: 3.0, want: 3.0},
		{name: "high-45pct-6pct-clamped-max", used: 45.0, reserve: 6.0, want: 5.0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := capEffectiveReserve(tc.used, tc.reserve)
			if math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("capEffectiveReserve(%.4f, %.2f) = %.2f, want %.2f", tc.used, tc.reserve, got, tc.want)
			}
			if got > 0 {
				if tc.used-got < minReservedUsedLeft-1e-9 {
					t.Fatalf("denominator floor violated: used=%.4f got=%.2f left=%.4f", tc.used, got, tc.used-got)
				}
				if tc.used <= lowUsedReserveCapThreshold {
					amp := tc.used / (tc.used - got)
					if amp > 1.251 {
						t.Fatalf("low-used amplification %.4fx exceeds 1.25x at used=%.4f got=%.2f", amp, tc.used, got)
					}
				}
			}
		})
	}
}

func TestMemberDropReleasesCarryBeforeSame(t *testing.T) {
	sr1 := bjtMS(12, 27, 19, 0)
	sr2 := bjtMS(12, 28, 0, 0)
	t0 := bjtMS(12, 27, 17, 0)
	// Session 1 opens 2% reserve; Session 2 carries 2% and opens 1% same-session reserve (total=3% at used=35%).
	samples := []officialQuotaSample{
		{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 30.0, SessionUsed: f64(4.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 15*60000, Used: 30.0, SessionUsed: f64(4.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 30*60000, Used: 32.0, SessionUsed: f64(6.0), SessionReset: sr1}, // +2% same -> carried into sr2
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 130*60000, Used: 32.0, SessionUsed: f64(1.0), SessionReset: sr2},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 145*60000, Used: 32.5, SessionUsed: f64(3.0), SessionReset: sr2},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 160*60000, Used: 35.0, SessionUsed: f64(9.0), SessionReset: sr2}, // +1% same -> same=1, carry=2, total=3
	}
	basePool := Pool{
		Name: "Gemini", Reset: testCycleReset, Read: t0 + 165*60000,
		AtRead: 700.0, Coverage: "complete", Members: makeSpenders(),
	}

	// Sanity check exact official reading: same=1, carry=2, total=3.
	exact := basePool
	exact.Used = f64(35.0)
	resExact := analyzeReserve(samples, &exact)
	if resExact.same != 1 || resExact.carry != 2 || resExact.total != 3 {
		t.Fatalf("exact reading: got same=%v carry=%v total=%v, want 1/2/3", resExact.same, resExact.carry, resExact.total)
	}

	// Member drop -1.0% must deduct from carry first (carry 2 -> 1, same stays 1).
	drop1 := basePool
	drop1.Used = f64(34.0)
	resDrop1 := analyzeReserve(samples, &drop1)
	if !resDrop1.memberDropped || resDrop1.carry != 1 || resDrop1.same != 1 || resDrop1.total != 2 {
		t.Fatalf("drop 1%%: got %+v, want memberDropped=true carry=1 same=1 total=2", resDrop1)
	}

	// Member drop -2.0% must clear carry completely (carry 2 -> 0, same stays 1).
	drop2 := basePool
	drop2.Used = f64(33.0)
	resDrop2 := analyzeReserve(samples, &drop2)
	if !resDrop2.memberDropped || resDrop2.carry != 0 || resDrop2.same != 1 || resDrop2.total != 1 || resDrop2.rawTotal != 1 || resDrop2.capped {
		t.Fatalf("drop 2%%: got %+v, want memberDropped=true carry=0 same=1 total=1 rawTotal=1 capped=false", resDrop2)
	}

	// Same-source confirmed drop on QuotaSource == "member" must follow the exact
	// same carry-first release and rawTotal/capped propagation semantics.
	memberDrop1 := basePool
	memberDrop1.QuotaSource = obsSourceMember
	memberDrop1.Used = f64(34.0)
	memberDrop1.memberObservations = []QuotaObservation{
		{At: t0 + 162*60000, Used: 35.0, USD: f64(700.0), source: obsSourceMember},
	}
	resMemberDrop1 := analyzeReserve(samples, &memberDrop1)
	if !resMemberDrop1.memberDropped || !resMemberDrop1.bridged || resMemberDrop1.carry != 1 || resMemberDrop1.same != 1 || resMemberDrop1.total != 2 || resMemberDrop1.rawTotal != 2 || resMemberDrop1.capped {
		t.Fatalf("member-source drop 1%%: got %+v, want memberDropped=true bridged=true carry=1 same=1 total=2 rawTotal=2 capped=false", resMemberDrop1)
	}

	memberDrop2 := basePool
	memberDrop2.QuotaSource = obsSourceMember
	memberDrop2.Used = f64(33.0)
	memberDrop2.memberObservations = []QuotaObservation{
		{At: t0 + 162*60000, Used: 35.0, USD: f64(700.0), source: obsSourceMember},
	}
	resMemberDrop2 := analyzeReserve(samples, &memberDrop2)
	if !resMemberDrop2.memberDropped || !resMemberDrop2.bridged || resMemberDrop2.carry != 0 || resMemberDrop2.same != 1 || resMemberDrop2.total != 1 || resMemberDrop2.rawTotal != 1 || resMemberDrop2.capped {
		t.Fatalf("member-source drop 2%%: got %+v, want memberDropped=true bridged=true carry=0 same=1 total=1 rawTotal=1 capped=false", resMemberDrop2)
	}
}

func TestCappedLowUsedMemberDropDeductsFromRawAndRecaps(t *testing.T) {
	sr1 := bjtMS(12, 27, 19, 0)
	sr2 := bjtMS(12, 28, 0, 0)
	t0 := bjtMS(12, 27, 17, 0)
	// Session 1 opens 2% reserve carried into sr2; sr2 opens 1% same-session reserve
	// at used=7.35% -> rawTotal=3.0%, capped total=1.47% (capped=true, same=1.0, carry=0.47).
	samples := []officialQuotaSample{
		{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 3.0, SessionUsed: f64(4.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 15*60000, Used: 3.0, SessionUsed: f64(4.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 30*60000, Used: 5.0, SessionUsed: f64(6.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 130*60000, Used: 5.0, SessionUsed: f64(1.0), SessionReset: sr2},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 145*60000, Used: 5.35, SessionUsed: f64(2.4), SessionReset: sr2},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 160*60000, Used: 7.35, SessionUsed: f64(6.4), SessionReset: sr2},
	}
	basePool := Pool{
		Name: "Gemini", Reset: testCycleReset, Read: t0 + 165*60000,
		AtRead: 132.0, Coverage: "complete", Members: makeSpenders(),
	}

	// Verify exact official reading is capped at 1.47% with rawTotal=3.0%.
	exact := basePool
	exact.Used = f64(7.35)
	resExact := analyzeReserve(samples, &exact)
	if resExact.rawTotal != 3.0 || resExact.total != 1.47 || !resExact.capped || resExact.same != 1.0 || resExact.carry != 0.47 {
		t.Fatalf("exact capped reading: got %+v, want rawTotal=3.0 total=1.47 capped=true same=1.0 carry=0.47", resExact)
	}

	wantAfter1 := capEffectiveReserve(6.35, 2.0) // 1.27%
	for _, tc := range []struct {
		name        string
		quotaSource string
	}{
		{name: "fallback-source", quotaSource: ""},
		{name: "member-source-confirmed", quotaSource: obsSourceMember},
	} {
		t.Run(tc.name, func(t *testing.T) {
			drop1 := basePool
			drop1.QuotaSource = tc.quotaSource
			drop1.Used = f64(6.35)
			if tc.quotaSource == obsSourceMember {
				drop1.memberObservations = []QuotaObservation{
					{At: t0 + 162*60000, Used: 7.35, USD: f64(132.0), source: obsSourceMember},
				}
			}
			res1 := analyzeReserve(samples, &drop1)
			if !res1.memberDropped || !res1.bridged {
				t.Fatalf("drop 1%% from capped state: expected memberDropped=true bridged=true, got %+v", res1)
			}
			if res1.rawTotal != 2.0 || res1.total != wantAfter1 || !res1.capped {
				t.Fatalf("drop 1%% from capped state: got rawTotal=%v total=%v capped=%v, want rawTotal=2.0 total=%v capped=true",
					res1.rawTotal, res1.total, res1.capped, wantAfter1)
			}
			if res1.same != 1.0 || res1.carry != 0.27 {
				t.Fatalf("drop 1%% from capped state: expected carry-first deduction + recapped carry (same=1.0 carry=0.27), got same=%v carry=%v",
					res1.same, res1.carry)
			}

			// Drop 2.0% (7.35% -> 5.35%): rawTotal 3.0% -> 1.0%, which fits under 5.35%*0.20=1.07%, so capped becomes false.
			drop2 := basePool
			drop2.QuotaSource = tc.quotaSource
			drop2.Used = f64(5.35)
			if tc.quotaSource == obsSourceMember {
				drop2.memberObservations = []QuotaObservation{
					{At: t0 + 162*60000, Used: 7.35, USD: f64(132.0), source: obsSourceMember},
				}
			}
			res2 := analyzeReserve(samples, &drop2)
			if !res2.memberDropped || !res2.bridged || res2.rawTotal != 1.0 || res2.total != 1.0 || res2.capped || res2.same != 1.0 || res2.carry != 0 {
				t.Fatalf("drop 2%% from capped state: got %+v, want memberDropped=true bridged=true rawTotal=1.0 total=1.0 capped=false same=1.0 carry=0", res2)
			}
		})
	}
}

func TestCarryUnitByUnitAbsorptionWithoutFRestFallback(t *testing.T) {
	sr1 := bjtMS(12, 27, 19, 0)
	sr2 := bjtMS(12, 28, 0, 0)
	t0 := bjtMS(12, 27, 17, 0)
	// No rest anchor (sessionUsed > 0.5 everywhere) and no earlyBaseline.
	// Session 1 opens 2% reserve carried into sr2.
	// In sr2, USD grows by $20 at +150m (+1.0% implied at ~$2000 median) -> carry 2 -> 1;
	// then grows by another $20 at +180m (+1.0% implied) -> carry 1 -> 0.
	samples := []officialQuotaSample{
		{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 20.0, SessionUsed: f64(4.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 15*60000, Used: 20.0, SessionUsed: f64(4.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 30*60000, Used: 22.0, SessionUsed: f64(6.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 130*60000, Used: 22.0, SessionUsed: f64(1.0), SessionReset: sr2},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 150*60000, Used: 22.0, SessionUsed: f64(5.0), SessionReset: sr2},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 180*60000, Used: 22.0, SessionUsed: f64(9.0), SessionReset: sr2},
	}
	obs := []QuotaObservation{
		{At: t0, Used: 20.0, USD: f64(400.0)},
		{At: t0 + 15*60000, Used: 20.0, USD: f64(400.0)},
		{At: t0 + 30*60000, Used: 22.0, USD: f64(400.0)},
		{At: t0 + 130*60000, Used: 22.0, USD: f64(400.0)},
		{At: t0 + 150*60000, Used: 22.0, USD: f64(420.0)}, // +$20 absorbs 1st carried unit (2 -> 1)
		{At: t0 + 180*60000, Used: 22.0, USD: f64(440.0)}, // +$20 absorbs 2nd carried unit (1 -> 0)
	}

	// Verify unit-by-unit absorption directly in buildReserveTimeline.
	states := buildReserveTimeline(samples, obs, 2000.0)
	if states[3].carry != 2 {
		t.Fatalf("at +130m before absorption: got carry=%v, want 2", states[3].carry)
	}
	if states[4].carry != 1 {
		t.Fatalf("at +150m after 1st $20 absorption: got carry=%v, want 1", states[4].carry)
	}
	if states[5].carry != 0 || states[5].total != 0 {
		t.Fatalf("at +180m after 2nd $20 absorption: got carry=%v total=%v, want 0", states[5].carry, states[5].total)
	}

	// Verify analyzeReserve with fRest == 0 && earlyBaseline == 0 falls back to
	// cycle observation median (~$1,909) and absorbs both carried units.
	poolMid := Pool{
		Name: "Gemini", Reset: testCycleReset, Read: t0 + 150*60000,
		Used: f64(22.0), AtRead: 420.0, Coverage: "complete",
		Members: makeSpenders(), Observations: obs[:5],
	}
	resMid := analyzeReserve(samples[:5], &poolMid)
	if resMid.fRest != 0 {
		t.Fatalf("expected fRest=0 (no rest anchor), got %.2f", resMid.fRest)
	}
	if resMid.carry != 1 {
		t.Fatalf("fallback median at +150m: got carry=%v, want 1", resMid.carry)
	}

	poolEnd := Pool{
		Name: "Gemini", Reset: testCycleReset, Read: t0 + 180*60000,
		Used: f64(22.0), AtRead: 440.0, Coverage: "complete",
		Members: makeSpenders(), Observations: obs,
	}
	resEnd := analyzeReserve(samples, &poolEnd)
	if resEnd.carry != 0 || resEnd.total != 0 {
		t.Fatalf("fallback median at +180m: got carry=%v total=%v, want 0", resEnd.carry, resEnd.total)
	}

	// Also verify prior-cycle closed estimate fallback when observations < 3.
	poolPrior := Pool{
		Name: "Gemini", Reset: testCycleReset, Read: t0 + 180*60000,
		Used: f64(22.0), AtRead: 440.0, Coverage: "complete",
		Members: makeSpenders(),
		Observations: []QuotaObservation{
			{At: t0 + 30*60000, Used: 22.0, USD: f64(400.0)},
			{At: t0 + 180*60000, Used: 22.0, USD: f64(440.0)},
		},
		History: []Closed{{Reset: testCycleReset - weekMS, Estimate: 2000.0}},
	}
	resPrior := analyzeReserve(samples, &poolPrior)
	if resPrior.carry != 0 || resPrior.total != 0 {
		t.Fatalf("prior-cycle fallback: got carry=%v total=%v, want 0", resPrior.carry, resPrior.total)
	}
}

func TestUltra095LowUsedCarryReleaseCapAndNoFalseEstimateAnomaly(t *testing.T) {
	cycleStart := bjtTime(2026, 12, 27, 17, 37, 26).UnixMilli()
	cycleReset := bjtTime(2027, 1, 3, 17, 37, 26).UnixMilli()
	sr1 := bjtTime(2026, 12, 27, 19, 4, 17).UnixMilli()
	sr2 := bjtTime(2026, 12, 28, 0, 4, 17).UnixMilli()

	// Cold-start natural cycle (fRest == 0, no earlyBaseline).
	// Session 1 opens 2% active reserve carried into sr2; sr2 has 20:15, 20:58, and 22:44 snapshots.
	t1800 := bjtTime(2026, 12, 27, 18, 0, 0).UnixMilli()
	t1820 := bjtTime(2026, 12, 27, 18, 20, 0).UnixMilli()
	t1850 := bjtTime(2026, 12, 27, 18, 50, 0).UnixMilli()
	t2015 := bjtTime(2026, 12, 27, 20, 15, 0).UnixMilli()
	t2035 := bjtTime(2026, 12, 27, 20, 35, 0).UnixMilli()
	t2058 := bjtTime(2026, 12, 27, 20, 58, 0).UnixMilli()
	t2244 := bjtTime(2026, 12, 27, 22, 44, 0).UnixMilli()

	samples := []officialQuotaSample{
		{Pool: "Gemini", Reset: cycleReset, Read: t1800, Used: 2.50, SessionUsed: f64(4.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: cycleReset, Read: t1820, Used: 2.50, SessionUsed: f64(4.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: cycleReset, Read: t1850, Used: 4.50, SessionUsed: f64(6.0), SessionReset: sr1}, // +2% carry into sr2
		{Pool: "Gemini", Reset: cycleReset, Read: t2015, Used: 5.10084, SessionUsed: f64(6.4), SessionReset: sr2},
		{Pool: "Gemini", Reset: cycleReset, Read: t2035, Used: 5.80, SessionUsed: f64(9.2), SessionReset: sr2},
		{Pool: "Gemini", Reset: cycleReset, Read: t2058, Used: 7.3548, SessionUsed: f64(15.2417), SessionReset: sr2},
		{Pool: "Gemini", Reset: cycleReset, Read: t2244, Used: 8.870292, SessionUsed: f64(21.5918), SessionReset: sr2},
	}
	obs2058 := []QuotaObservation{
		{At: t1800, Used: 2.50, USD: f64(43.00)},
		{At: t1850, Used: 4.50, USD: f64(77.45)},
		{At: t2015, Used: 5.10084, USD: f64(95.1585)},
		{At: t2035, Used: 5.80, USD: f64(99.82)},
		{At: t2058, Used: 7.3548, USD: f64(132.0517)},
	}
	obs2244 := append(slices.Clone(obs2058),
		QuotaObservation{At: t2244, Used: 8.870292, USD: f64(175.7847)},
	)

	members2058 := []Member{
		{Name: "m1", Amount: Amount{Input: 80}},
		{Name: "m2", Amount: Amount{Input: 52.0517}},
	}
	members2244 := []Member{
		{Name: "m1", Amount: Amount{Input: 100}},
		{Name: "m2", Amount: Amount{Input: 75.7847}},
	}

	// 1. 20:58 snapshot: rawEst = $1795.45, median ~$1721.
	// Even with carried reserve active, reported estimate must not exceed +25% over raw,
	// and audit must not emit false-positive estimate_anomaly.
	pool2058 := Pool{
		Name: "Gemini", Start: cycleStart, Reset: cycleReset, Read: t2058,
		Used: f64(7.3548), AtRead: 132.0517, Total: Amount{Input: 80, Output: 52.0517},
		Coverage: "complete", Members: members2058, Observations: obs2058,
	}
	res2058 := analyzeReserve(samples[:6], &pool2058)
	pool2058.reserve = res2058
	pool2058.activeReserve = res2058.total
	est2058 := (*Server)(nil).resolvePoolEstimateLocal("", &pool2058)
	raw2058 := roundMoney2(132.0517 / (7.3548 / 100.0))
	if est2058.Value > raw2058*1.251 {
		t.Fatalf("20:58 estimate amplified >+25%%: got $%.2f vs raw $%.2f (reserve=%+v)", est2058.Value, raw2058, res2058)
	}
	if est2058.Bias == EstimateBiasHigh && strings.Contains(est2058.Note, "明显偏高") {
		t.Fatalf("20:58 false high bias: got %+v", est2058)
	}

	audit2058 := QuotaAudit{Status: "ok"}
	audit2058.applyStructuredAnomalies(QuotaInput{
		Pool: "Gemini", Start: cycleStart, Reset: cycleReset, Read: t2058,
		Used: pool2058.Used, AtRead: pool2058.AtRead, Total: pool2058.Total,
		Members: pool2058.Members, Observations: obs2058, reserve: res2058,
	})
	for _, sig := range audit2058.Signals {
		if sig.Kind == "estimate_anomaly" {
			t.Fatalf("20:58 unexpected estimate_anomaly false positive: %+v", sig)
		}
	}

	// 2. 22:44 snapshot: USD grew from $77.45 -> $175.78 (+$98.33, ~5.5% implied vs +4.37% used rise)
	// so carry=2% must be absorbed unit-by-unit, reported estimate <= +25% over raw, and no estimate_anomaly.
	pool2244 := Pool{
		Name: "Gemini", Start: cycleStart, Reset: cycleReset, Read: t2244,
		Used: f64(8.870292), AtRead: 175.7847, Total: Amount{Input: 100, Output: 75.7847},
		Coverage: "complete", Members: members2244, Observations: obs2244,
	}
	res2244 := analyzeReserve(samples, &pool2244)
	if res2244.carry >= 2.0 {
		t.Fatalf("22:44 carry=2%% was not absorbed as totalUSD grew: got carry=%v (%+v)", res2244.carry, res2244)
	}
	pool2244.reserve = res2244
	pool2244.activeReserve = res2244.total
	est2244 := (*Server)(nil).resolvePoolEstimateLocal("", &pool2244)
	raw2244 := roundMoney2(175.7847 / (8.870292 / 100.0))
	if est2244.Value > raw2244*1.251 {
		t.Fatalf("22:44 estimate amplified >+25%%: got $%.2f vs raw $%.2f (reserve=%+v)", est2244.Value, raw2244, res2244)
	}
	audit2244 := QuotaAudit{Status: "ok"}
	audit2244.applyStructuredAnomalies(QuotaInput{
		Pool: "Gemini", Start: cycleStart, Reset: cycleReset, Read: t2244,
		Used: pool2244.Used, AtRead: pool2244.AtRead, Total: pool2244.Total,
		Members: pool2244.Members, Observations: obs2244, reserve: res2244,
	})
	for _, sig := range audit2244.Signals {
		if sig.Kind == "estimate_anomaly" {
			t.Fatalf("22:44 unexpected estimate_anomaly false positive: %+v", sig)
		}
	}

	// 3. Direct worst-case cap check: even if reserve=3% (same=1%, carry=2%) were
	// unabsorbed at 20:58 (used=7.3548%), capEffectiveReserve caps it to 1.47%,
	// keeping estimate <= +25% over raw, annotating "低占比限幅" + "未剔除 $1795",
	// and suppressing false estimate_anomaly.
	worst := pool2058
	worst.reserve = reserveEstimate{same: 1, carry: 2, total: 3}
	worst.activeReserve = 3
	estWorst := (*Server)(nil).resolvePoolEstimateLocal("", &worst)
	if estWorst.Value > raw2058*1.251 {
		t.Fatalf("worst-case 20:58 capped estimate exceeded +25%%: got $%.2f vs raw $%.2f", estWorst.Value, raw2058)
	}
	if !strings.Contains(estWorst.Note, "低占比限幅") || !strings.Contains(estWorst.Note, "未剔除 $1795") {
		t.Fatalf("worst-case note should explain cap and raw estimate: %q", estWorst.Note)
	}
	if estWorst.Bias == EstimateBiasHigh && strings.Contains(estWorst.Note, "明显偏高") {
		t.Fatalf("worst-case 20:58 should not be flagged 明显偏高: %+v", estWorst)
	}
	auditWorst := QuotaAudit{Status: "ok"}
	auditWorst.applyStructuredAnomalies(QuotaInput{
		Pool: "Gemini", Start: cycleStart, Reset: cycleReset, Read: t2058,
		Used: worst.Used, AtRead: worst.AtRead, Total: worst.Total,
		Members: worst.Members, Observations: obs2058, reserve: worst.reserve,
	})
	for _, sig := range auditWorst.Signals {
		if sig.Kind == "estimate_anomaly" {
			t.Fatalf("worst-case 20:58 unexpected estimate_anomaly: %+v", sig)
		}
	}
}

func TestDualBasisAnomalyCheckStillCatchesRealHistoricalPollution(t *testing.T) {
	cycleStart := bjtTime(2026, 12, 27, 17, 37, 26).UnixMilli()
	cycleReset := bjtTime(2027, 1, 3, 17, 37, 26).UnixMilli()
	tNow := bjtTime(2026, 12, 27, 22, 44, 0).UnixMilli()

	// Steady median baseline = $1,786 (from 3 observations).
	obs := []QuotaObservation{
		{At: tNow - 3*3600000, Used: 5.0, USD: f64(89.30)},
		{At: tNow - 2*3600000, Used: 6.0, USD: f64(107.16)},
		{At: tNow - 1*3600000, Used: 7.0, USD: f64(125.02)},
	}
	// Real historical pollution: used = 8.87%, spend = $225 -> rawEst = $2,536.64 (+42% > +30% over $1,786).
	// Even with active reserve deducted and fRest == 0, both rawEst and currentEst exceed 1.30x baseline.
	used := 8.87
	spend := 225.0
	res := reserveEstimate{same: 1, carry: 1, total: 2}
	members := []Member{
		{Name: "m1", Amount: Amount{Input: 125}},
		{Name: "m2", Amount: Amount{Input: 100}},
	}
	pool := Pool{
		Name: "Gemini", Start: cycleStart, Reset: cycleReset, Read: tNow,
		Used: f64(used), AtRead: spend, Total: Amount{Input: 125, Output: 100},
		Coverage: "complete", Members: members, Observations: obs,
		reserve: res, activeReserve: 2,
	}

	est := (*Server)(nil).resolvePoolEstimateLocal("", &pool)
	if est.Bias != EstimateBiasHigh {
		t.Fatalf("real historical pollution should keep high bias: got %+v", est)
	}

	audit := QuotaAudit{Status: "ok"}
	audit.applyStructuredAnomalies(QuotaInput{
		Pool: "Gemini", Start: cycleStart, Reset: cycleReset, Read: tNow,
		Used: pool.Used, AtRead: pool.AtRead, Total: pool.Total,
		Members: pool.Members, Observations: obs, reserve: res,
	})
	found := false
	for _, sig := range audit.Signals {
		if sig.Kind == "estimate_anomaly" && strings.Contains(sig.Detail, "疑似含组外或入组前历史消费") {
			found = true
		}
	}
	if !found {
		t.Fatalf("real historical pollution (rawEst > 1.30x baseline) must still trigger estimate_anomaly, got %+v", audit.Signals)
	}
}

func TestDetectLeakRiskPrevWindowUsesIndependentReserveSnapshot(t *testing.T) {
	sr1 := bjtMS(12, 24, 19, 0)
	sr2 := bjtMS(12, 25, 0, 0)
	t0 := bjtMS(12, 24, 18, 0)

	// Prev window (sr1): clean rest anchor at 20% ($440 -> fRest = $2200), then
	// +2.5% real unreported leak (+10.0% sessionUsed) with 0 active reserve.
	// Current window (sr2): opens 2.0% active reserve (+2.0% used, +2.0% session).
	// Previously, curWindowReserve (2.0) + reserveMargin (0.75) = 2.75 > 2.5 suppressed sr1's leak.
	samples := []officialQuotaSample{
		{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 15*60000, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 45*60000, Used: 22.5, SessionUsed: f64(10.0), SessionReset: sr1},
		// Transition to sr2 and open 2.0% active reserve.
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 70*60000, Used: 22.5, SessionUsed: f64(0.2), SessionReset: sr2},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 85*60000, Used: 22.5, SessionUsed: f64(0.2), SessionReset: sr2},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 100*60000, Used: 24.5, SessionUsed: f64(2.2), SessionReset: sr2},
	}

	t.Run("current_window_reserve_does_not_suppress_prev_window_leak", func(t *testing.T) {
		obs := []QuotaObservation{
			{At: t0, Used: 20.0, USD: f64(440.0)},
			{At: t0 + 45*60000, Used: 22.5, USD: f64(440.0)},
			{At: t0 + 100*60000, Used: 24.5, USD: f64(440.0)},
		}
		pool := Pool{
			Name: "Gemini", Reset: testCycleReset, Read: t0 + 100*60000, Used: f64(24.5),
			AtRead: 440.0, Coverage: "complete", Members: makeSpenders(), Observations: obs,
		}
		res := analyzeReserve(samples, &pool)
		if !res.leakSuspect || res.total != 0 || !strings.Contains(res.leakDetail, "前序5h窗口") {
			t.Fatalf("expected prev-window leak to fire despite curWindowReserve=2%%, got %+v", res)
		}
		if res.leakDeltaUsed < 2.4 || res.leakGapUSD < 50 || res.leakGapUSD > 60 {
			t.Fatalf("unexpected prev-window leak metrics: deltaUsed=%.2f gapUSD=%.2f detail=%q", res.leakDeltaUsed, res.leakGapUSD, res.leakDetail)
		}
	})

	t.Run("delayed_usd_upload_still_absorbs_prev_window_leak", func(t *testing.T) {
		// Delayed upload in sr2 brings USD to $440 + $99 (= 4.5% implied: covers 2.0% postUsedDelta + 2.5% prev gap).
		obsAbsorbed := []QuotaObservation{
			{At: t0, Used: 20.0, USD: f64(440.0)},
			{At: t0 + 45*60000, Used: 22.5, USD: f64(440.0)},
			{At: t0 + 100*60000, Used: 24.5, USD: f64(539.0)},
		}
		pool := Pool{
			Name: "Gemini", Reset: testCycleReset, Read: t0 + 100*60000, Used: f64(24.5),
			AtRead: 539.0, Coverage: "complete", Members: makeSpenders(), Observations: obsAbsorbed,
		}
		res := analyzeReserve(samples, &pool)
		if res.leakSuspect {
			t.Fatalf("expected delayed USD absorption to clear prev-window leak, got %+v", res)
		}
		if res.same != 2 || res.total != 2 {
			t.Fatalf("expected current window reserve=2%% preserved after absorption, got %+v", res)
		}
	})
}

func TestDetectLeakRiskMixedWindowLinearDecomposition(t *testing.T) {
	sr := bjtMS(12, 24, 23, 0)
	t0 := bjtMS(12, 24, 18, 0)
	fRest := 2200.0

	t.Run("2pct_real_leak_plus_2pct_reserve_2.5x_detected", func(t *testing.T) {
		// du = 4.0%, ds = 10.0% (2.5x) -> realUsedDelta = 2.0%, impliedReserve = 2.0%.
		samples := []officialQuotaSample{
			{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 15*60000, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 30*60000, Used: 24.0, SessionUsed: f64(10.0), SessionReset: sr},
		}
		obs := []QuotaObservation{
			{At: t0, Used: 20.0, USD: f64(440.0)},
			{At: t0 + 30*60000, Used: 24.0, USD: f64(440.0)},
		}
		suspect, excess, ds, gap, detail := detectLeakRiskWithUSD(samples, obsUSDLookup(obs), fRest, 2.0)
		if !suspect || math.Abs(excess-2.0) > 0.05 || math.Abs(ds-10.0) > 0.05 || gap < 42 || gap > 46 {
			t.Fatalf("expected 2%% leak + 2%% reserve to fire, got suspect=%v excess=%v ds=%v gap=%v detail=%q", suspect, excess, ds, gap, detail)
		}
		if !strings.Contains(detail, "隐含预扣约 +2.00%") {
			t.Fatalf("expected impliedReserve in detail, got %q", detail)
		}
	})

	t.Run("2pct_real_leak_plus_3pct_reserve_2.2x_detected", func(t *testing.T) {
		// du = 5.0%, ds = 11.0% (2.2x) -> realUsedDelta = 2.0%, impliedReserve = 3.0%.
		samples := []officialQuotaSample{
			{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 15*60000, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 30*60000, Used: 25.0, SessionUsed: f64(11.0), SessionReset: sr},
		}
		obs := []QuotaObservation{
			{At: t0, Used: 20.0, USD: f64(440.0)},
			{At: t0 + 30*60000, Used: 25.0, USD: f64(440.0)},
		}
		suspect, excess, ds, gap, detail := detectLeakRiskWithUSD(samples, obsUSDLookup(obs), fRest, 3.0)
		if !suspect || math.Abs(excess-2.0) > 0.05 || math.Abs(ds-11.0) > 0.05 || gap < 42 || gap > 46 {
			t.Fatalf("expected 2%% leak + 3%% reserve to fire, got suspect=%v excess=%v ds=%v gap=%v detail=%q", suspect, excess, ds, gap, detail)
		}
		if !strings.Contains(detail, "隐含预扣约 +3.00%") {
			t.Fatalf("expected impliedReserve in detail, got %q", detail)
		}
	})

	t.Run("pure_reserve_no_false_positive", func(t *testing.T) {
		// du = 3.0%, ds = 3.0% -> realUsedDelta = 0.0%.
		samples := []officialQuotaSample{
			{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 30*60000, Used: 23.0, SessionUsed: f64(3.0), SessionReset: sr},
		}
		obs := []QuotaObservation{
			{At: t0, Used: 20.0, USD: f64(440.0)},
			{At: t0 + 30*60000, Used: 23.0, USD: f64(440.0)},
		}
		if suspect, _, _, _, detail := detectLeakRiskWithUSD(samples, obsUSDLookup(obs), fRest, 3.0); suspect {
			t.Fatalf("pure reserve falsely flagged: %q", detail)
		}
	})

	t.Run("reported_spend_plus_reserve_no_false_positive", func(t *testing.T) {
		// 2.0% reported real spend ($44 at $2200) + 3.0% active reserve -> realExcess = 0%.
		samples := []officialQuotaSample{
			{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 30*60000, Used: 25.0, SessionUsed: f64(11.0), SessionReset: sr},
		}
		obs := []QuotaObservation{
			{At: t0, Used: 20.0, USD: f64(440.0)},
			{At: t0 + 30*60000, Used: 25.0, USD: f64(484.0)},
		}
		if suspect, _, _, _, detail := detectLeakRiskWithUSD(samples, obsUSDLookup(obs), fRest, 3.0); suspect {
			t.Fatalf("reported spend + reserve falsely flagged: %q", detail)
		}
	})

	t.Run("mixed_interval_below_minExcess_no_false_positive", func(t *testing.T) {
		// 1.2% real + 2.0% reserve -> du = 3.2%, ds = 6.8% -> realUsedDelta = 1.2% < 1.5%.
		samples := []officialQuotaSample{
			{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 30*60000, Used: 23.2, SessionUsed: f64(6.8), SessionReset: sr},
		}
		obs := []QuotaObservation{
			{At: t0, Used: 20.0, USD: f64(440.0)},
			{At: t0 + 30*60000, Used: 23.2, USD: f64(440.0)},
		}
		if suspect, _, _, _, detail := detectLeakRiskWithUSD(samples, obsUSDLookup(obs), fRest, 2.0); suspect {
			t.Fatalf("mixed interval with realUsedDelta=1.2%% (<1.5%%) falsely flagged: %q", detail)
		}
	})

	t.Run("anomalous_upward_session_spike_skipped", func(t *testing.T) {
		// du = 2.0%, ds = 12.0% > 4*2.0 + 2.5 = 10.5% -> skipped by upward deviation guard.
		samples := []officialQuotaSample{
			{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 20.0, SessionUsed: f64(0.0), SessionReset: sr},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 30*60000, Used: 22.0, SessionUsed: f64(12.0), SessionReset: sr},
		}
		obs := []QuotaObservation{
			{At: t0, Used: 20.0, USD: f64(440.0)},
			{At: t0 + 30*60000, Used: 22.0, USD: f64(440.0)},
		}
		if suspect, _, _, _, detail := detectLeakRiskWithUSD(samples, obsUSDLookup(obs), fRest, 0); suspect {
			t.Fatalf("anomalous upward session spike falsely flagged: %q", detail)
		}
	})
}

func TestCrossWindowCarryFIFOTTL(t *testing.T) {
	const hourMS = int64(60 * 60 * 1000)
	t0 := bjtMS(12, 24, 10, 0) // t = 0h
	sr1 := t0 + 1*hourMS
	sr2 := t0 + 6*hourMS
	sr3 := t0 + 11*hourMS
	sr4 := t0 + 16*hourMS

	samples := []officialQuotaSample{
		// W1 (ends at t = 0h): open 1% reserve -> carried into W2 with fromRead = t0.
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 - 30*60000, Used: 30.0, SessionUsed: f64(1.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 - 15*60000, Used: 30.0, SessionUsed: f64(1.0), SessionReset: sr1},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 31.0, SessionUsed: f64(2.0), SessionReset: sr1},
		// W2 (ends at t = 5h): carries W1's 1%, opens another 1% reserve -> carried into W3 with fromRead = t0+5h.
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 2*hourMS, Used: 31.0, SessionUsed: f64(1.0), SessionReset: sr2},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 3*hourMS, Used: 31.0, SessionUsed: f64(1.0), SessionReset: sr2},
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 5*hourMS, Used: 32.0, SessionUsed: f64(2.0), SessionReset: sr2},
		// W3 at t = 6.5h: W1 lot (age 6.5h > 6h) expires, W2 lot (age 1.5h <= 6h) stays alive -> carry = 1%.
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 6*hourMS + 30*60000, Used: 32.0, SessionUsed: f64(1.0), SessionReset: sr3},
		// W3 at t = 10.5h: W2 lot (age 5.5h <= 6h) still alive -> carry = 1%.
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 10*hourMS + 30*60000, Used: 32.0, SessionUsed: f64(1.0), SessionReset: sr3},
		// W4 at t = 11.5h: W2 lot (age 6.5h > 6h) independently expires -> carry = 0%.
		{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 11*hourMS + 30*60000, Used: 32.0, SessionUsed: f64(1.0), SessionReset: sr4},
	}

	states := buildReserveTimeline(samples, nil, 0)
	if len(states) != len(samples) {
		t.Fatalf("expected %d states, got %d", len(samples), len(states))
	}
	if states[5].same != 1 || states[5].carry != 1 || states[5].total != 2 {
		t.Fatalf("W2 end (t=5h): got same=%v carry=%v total=%v, want 1/1/2", states[5].same, states[5].carry, states[5].total)
	}
	if states[6].carry != 1 || states[6].total != 1 {
		t.Fatalf("W3 at t=6.5h (W1 expired, W2 alive): got carry=%v total=%v, want 1/1", states[6].carry, states[6].total)
	}
	if states[7].carry != 1 || states[7].total != 1 {
		t.Fatalf("W3 at t=10.5h (W2 still within 6h TTL): got carry=%v total=%v, want 1/1", states[7].carry, states[7].total)
	}
	if states[8].carry != 0 || states[8].total != 0 {
		t.Fatalf("W4 at t=11.5h (W2 expired): got carry=%v total=%v, want 0/0", states[8].carry, states[8].total)
	}
}

func TestCrossWindowCarryFIFORefundAbsorptionAndCap(t *testing.T) {
	const hourMS = int64(60 * 60 * 1000)
	t0 := bjtMS(12, 24, 10, 0)

	t.Run("single_refund_releases_oldest_lot_preserving_newer_ttl", func(t *testing.T) {
		sr1 := t0 + 1*hourMS
		sr2 := t0 + 5*hourMS
		sr3 := t0 + 10*hourMS
		sr4 := t0 + 15*hourMS
		samples := []officialQuotaSample{
			// W1 (ends t=0h): open 1% reserve -> Lot 1 (fromRead = t0).
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 - 30*60000, Used: 30.0, SessionUsed: f64(1.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 - 15*60000, Used: 30.0, SessionUsed: f64(1.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 31.0, SessionUsed: f64(2.0), SessionReset: sr1},
			// W2 (ends t=4h): open 1% reserve -> Lot 2 (fromRead = t0+4h).
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 2*hourMS, Used: 31.0, SessionUsed: f64(1.0), SessionReset: sr2},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 3*hourMS, Used: 31.0, SessionUsed: f64(1.0), SessionReset: sr2},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 4*hourMS, Used: 32.0, SessionUsed: f64(2.0), SessionReset: sr2},
			// W3 at t=5h: both lots alive -> carry = 2%.
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 5*hourMS, Used: 32.0, SessionUsed: f64(2.2), SessionReset: sr3},
			// W3 at t=5.5h: single -1% refund consumes oldest Lot 1 (t=0h), leaving Lot 2 (t=4h).
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 5*hourMS + 30*60000, Used: 31.0, SessionUsed: f64(1.2), SessionReset: sr3},
			// W3 at t=7h: past Lot 1's 6h TTL, but Lot 2 is only 3h old -> carry must stay 1%.
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 7*hourMS, Used: 31.0, SessionUsed: f64(1.2), SessionReset: sr3},
			// W4 at t=10.5h: Lot 2 is now 6.5h old -> expires to 0%.
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 10*hourMS + 30*60000, Used: 31.0, SessionUsed: f64(1.2), SessionReset: sr4},
		}
		states := buildReserveTimeline(samples, nil, 0)
		if states[6].carry != 2 {
			t.Fatalf("at t=5h: got carry=%v, want 2", states[6].carry)
		}
		if states[7].carry != 1 {
			t.Fatalf("at t=5.5h after -1%% refund: got carry=%v, want 1", states[7].carry)
		}
		if states[8].carry != 1 {
			t.Fatalf("at t=7h (Lot 2 still within TTL): got carry=%v, want 1", states[8].carry)
		}
		if states[9].carry != 0 {
			t.Fatalf("at t=10.5h (Lot 2 expired): got carry=%v, want 0", states[9].carry)
		}
	})

	t.Run("usd_absorption_fifo_consumes_oldest_lot_first", func(t *testing.T) {
		sr1 := t0 + 1*hourMS
		sr2 := t0 + 5*hourMS
		sr3 := t0 + 10*hourMS
		// W1 (ends t=0h): open 2% -> Lot 1 (2%@0h, fromUsed=32, fromUSD=600).
		// W2 (ends t=4h): open 1% -> Lot 2 (1%@4h, fromUsed=33, fromUSD=600).
		// W3 at t=5h: carry = 3%.
		// W3 at t=5.5h: +$40 ($600 -> $640 = +2% implied vs +1% actualRise since Lot 1 -> 1% absorbed)
		//   releases 1% from Lot 1 (Lot 1: 2% -> 1%, carry: 3% -> 2%).
		// W3 at t=6.5h: Lot 1's remaining 1% expires (age 6.5h > 6h), Lot 2 (1%@4h) survives -> carry = 1%.
		// W3 at t=7.5h: +$20 ($640 -> $660) with used flat at 33 -> absorbs Lot 2 -> carry = 0%.
		samples := []officialQuotaSample{
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 - 30*60000, Used: 30.0, SessionUsed: f64(1.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 - 15*60000, Used: 30.0, SessionUsed: f64(1.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 32.0, SessionUsed: f64(3.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 2*hourMS, Used: 32.0, SessionUsed: f64(1.0), SessionReset: sr2},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 3*hourMS, Used: 32.0, SessionUsed: f64(1.0), SessionReset: sr2},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 4*hourMS, Used: 33.0, SessionUsed: f64(2.0), SessionReset: sr2},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 5*hourMS, Used: 33.0, SessionUsed: f64(1.0), SessionReset: sr3},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 5*hourMS + 30*60000, Used: 33.0, SessionUsed: f64(5.0), SessionReset: sr3},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 6*hourMS + 30*60000, Used: 33.0, SessionUsed: f64(5.0), SessionReset: sr3},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 7*hourMS + 30*60000, Used: 33.0, SessionUsed: f64(9.0), SessionReset: sr3},
		}
		obs := []QuotaObservation{
			{At: t0, Used: 32.0, USD: f64(600.0)},
			{At: t0 + 4*hourMS, Used: 33.0, USD: f64(600.0)},
			{At: t0 + 5*hourMS, Used: 33.0, USD: f64(600.0)},
			{At: t0 + 5*hourMS + 30*60000, Used: 33.0, USD: f64(640.0)},
			{At: t0 + 6*hourMS + 30*60000, Used: 33.0, USD: f64(640.0)},
			{At: t0 + 7*hourMS + 30*60000, Used: 33.0, USD: f64(660.0)},
		}
		states := buildReserveTimeline(samples, obs, 2000.0)
		if states[6].carry != 3 {
			t.Fatalf("at t=5h before USD absorption: got carry=%v, want 3", states[6].carry)
		}
		if states[7].carry != 2 {
			t.Fatalf("at t=5.5h after 1%% absorbed from Lot 1: got carry=%v, want 2", states[7].carry)
		}
		if states[8].carry != 1 {
			t.Fatalf("at t=6.5h after Lot 1 remaining 1%% expires and Lot 2 survives: got carry=%v, want 1", states[8].carry)
		}
		if states[9].carry != 0 || states[9].total != 0 {
			t.Fatalf("at t=7.5h after Lot 2 absorbed by USD: got carry=%v total=%v, want 0/0", states[9].carry, states[9].total)
		}
	})

	t.Run("cap_above_maxActiveReserve_trims_oldest_and_keeps_newest_lots", func(t *testing.T) {
		sr1 := t0 + 1*hourMS
		sr2 := t0 + 4*hourMS
		sr3 := t0 + 6*hourMS
		sr4 := t0 + 10*hourMS
		sr5 := t0 + 14*hourMS
		samples := []officialQuotaSample{
			// W1 (ends t=0h): open 2% -> Lot 1 (2%@0h).
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 - 30*60000, Used: 30.0, SessionUsed: f64(1.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 - 15*60000, Used: 30.0, SessionUsed: f64(1.0), SessionReset: sr1},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0, Used: 32.0, SessionUsed: f64(3.0), SessionReset: sr1},
			// W2 (ends t=3h): open 2% -> Lot 2 (2%@3h).
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 1*hourMS, Used: 32.0, SessionUsed: f64(1.0), SessionReset: sr2},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 2*hourMS, Used: 32.0, SessionUsed: f64(1.0), SessionReset: sr2},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 3*hourMS, Used: 34.0, SessionUsed: f64(3.0), SessionReset: sr2},
			// W3 (ends t=5.5h): open 2% -> pushed into W4 as Lot 3 (2%@5.5h).
			// Total before cap = 6% > maxActiveReserve(5%) -> FIFO trims 1% from oldest Lot 1 -> [1%@0h, 2%@3h, 2%@5.5h].
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 4*hourMS, Used: 34.0, SessionUsed: f64(1.0), SessionReset: sr3},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 4*hourMS + 30*60000, Used: 34.0, SessionUsed: f64(1.0), SessionReset: sr3},
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 5*hourMS + 30*60000, Used: 36.0, SessionUsed: f64(3.0), SessionReset: sr3},
			// W4 at t=5.8h: all three lots within TTL -> carry = 5% (capped).
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 5*hourMS + 48*60000, Used: 36.0, SessionUsed: f64(1.0), SessionReset: sr4},
			// W4 at t=6.5h: Lot 1 (1%@0h) expires; newest Lot 2 (2%@3h) + Lot 3 (2%@5.5h) remain -> carry = 4%.
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 6*hourMS + 30*60000, Used: 36.0, SessionUsed: f64(1.0), SessionReset: sr4},
			// W4 at t=9.5h: Lot 2 (2%@3h) expires; newest Lot 3 (2%@5.5h) remains -> carry = 2%.
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 9*hourMS + 30*60000, Used: 36.0, SessionUsed: f64(1.0), SessionReset: sr4},
			// W5 at t=12h: Lot 3 (2%@5.5h) expires -> carry = 0%.
			{Pool: "Gemini", Reset: testCycleReset, Read: t0 + 12*hourMS, Used: 36.0, SessionUsed: f64(1.0), SessionReset: sr5},
		}
		states := buildReserveTimeline(samples, nil, 0)
		if states[9].carry != 5 || states[9].total != 5 {
			t.Fatalf("at t=5.8h (capped at maxActiveReserve): got carry=%v total=%v, want 5/5", states[9].carry, states[9].total)
		}
		if states[10].carry != 4 || states[10].total != 4 {
			t.Fatalf("at t=6.5h (oldest trimmed 1%% expired, newest 4%% kept): got carry=%v total=%v, want 4/4", states[10].carry, states[10].total)
		}
		if states[11].carry != 2 || states[11].total != 2 {
			t.Fatalf("at t=9.5h (Lot 2 expired, newest 2%% kept): got carry=%v total=%v, want 2/2", states[11].carry, states[11].total)
		}
		if states[12].carry != 0 || states[12].total != 0 {
			t.Fatalf("at t=12h (all lots expired): got carry=%v total=%v, want 0/0", states[12].carry, states[12].total)
		}
	})
}
