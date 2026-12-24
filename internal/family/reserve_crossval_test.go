package family

import (
	"encoding/json"
	"math"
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
