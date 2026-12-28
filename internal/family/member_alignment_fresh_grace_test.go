package family

import (
	"math"
	"testing"
	"time"
)

func TestMemberAlignmentOfflineAndStaleMemberBlocked(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	reset := now.Add(3 * 24 * time.Hour).UnixMilli()
	readMS := now.Add(-5 * time.Minute).UnixMilli()
	offlineAt := readMS - freshMS - int64(10*time.Minute/time.Millisecond) // > fresh behind readMS

	used20 := 20.0
	used10 := 10.0

	grp := &group{
		Name: "Ultra-Offline",
		Members: []memberSpec{
			{Name: "alice@example.invalid"},
			{Name: "bob@example.invalid"},
		},
	}
	book := &ledger{
		Current: period{
			Reset: reset,
			Read:  readMS,
			Used:  used20,
			Entries: map[string]sample{
				digest("alice@example.invalid"): {
					At: readMS,
					Window: Window{
						Pool:   "Gemini",
						Read:   readMS,
						Reset:  reset,
						Used:   &used20,
						Last:   readMS,
						AtRead: 200,
						Amount: Amount{Input: 200},
					},
				},
				digest("bob@example.invalid"): {
					At: offlineAt,
					Window: Window{
						Pool:   "Gemini",
						Read:   offlineAt,
						Reset:  reset,
						Used:   &used10,
						Last:   offlineAt,
						AtRead: 20,
						Amount: Amount{Input: 20},
					},
				},
			},
		},
	}

	// 1. reportWithFresh must NOT populate pool.AtRead when Bob lags > fresh behind pool.Read.
	pool := book.reportWithFresh("Gemini", grp, now.UnixMilli(), freshMS)
	if pool.AtRead != 0 {
		t.Fatalf("reportWithFresh populated pool.AtRead=%v with offline member, want 0", pool.AtRead)
	}
	if pool.Estimate != 0 {
		t.Fatalf("reportWithFresh populated pool.Estimate=%v with offline member, want 0", pool.Estimate)
	}

	// 2. populatePoolAlignment (QuotaBehindUsage=true) must also keep pool.AtRead == 0.
	// Simulate Alice continuing to spend after readMS with buckets.
	aliceBucketAt := readMS / 1000
	afterReadMS := readMS + int64(3*time.Minute/time.Millisecond)
	pool.LastUsageAt = afterReadMS / 1000
	pool.Members[0].At = afterReadMS
	pool.Members[0].Amount = Amount{Input: 250}
	pool.Members[0].buckets = []UsageBucket{
		{At: aliceBucketAt, Input: 200},
		{At: aliceBucketAt + 1800, Input: 50},
	}
	pool.Total = Amount{Input: 270}

	(*Server)(nil).populatePoolAlignment("Ultra-Offline", &pool)
	if !pool.QuotaBehindUsage {
		t.Fatal("expected QuotaBehindUsage=true")
	}
	if pool.AtRead != 0 {
		t.Fatalf("populatePoolAlignment populated pool.AtRead=%v with offline member, want 0", pool.AtRead)
	}

	// 3. resolvePoolEstimateLocal must NOT emit underestimated aligned or live_at_read.
	res := (*Server)(nil).resolvePoolEstimateLocal("Ultra-Offline", &pool)
	if res.Basis == EstimateBasisAligned || res.Basis == EstimateBasisLiveAtRead {
		t.Fatalf("resolvePoolEstimateLocal returned basis=%q (val=%v) with offline member, want fallback away from aligned/live_at_read", res.Basis, res.Value)
	}
}

func TestMemberAlignmentNeverReportedMemberBlocked(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	reset := now.Add(3 * 24 * time.Hour).UnixMilli()
	readMS := now.Add(-2 * time.Minute).UnixMilli()
	used25 := 25.0

	grp := &group{
		Name: "Ultra-NeverReported",
		Members: []memberSpec{
			{Name: "alice@example.invalid"},
			{Name: "ghost@example.invalid"},
		},
	}
	book := &ledger{
		Current: period{
			Reset: reset,
			Read:  readMS,
			Used:  used25,
			Entries: map[string]sample{
				digest("alice@example.invalid"): {
					At: readMS,
					Window: Window{
						Pool:   "Gemini",
						Read:   readMS,
						Reset:  reset,
						Used:   &used25,
						Last:   readMS,
						AtRead: 250,
						Amount: Amount{Input: 250},
					},
				},
			},
		},
	}

	// reportWithFresh must keep pool.AtRead == 0 when ghost has never reported (At == 0, USD == 0).
	pool := book.reportWithFresh("Gemini", grp, now.UnixMilli(), freshMS)
	if pool.AtRead != 0 {
		t.Fatalf("reportWithFresh populated pool.AtRead=%v with never-reported member, want 0", pool.AtRead)
	}

	// alignedMemberUSDAtRead must return (0, false) for never-reported member.
	ghost := Member{Name: "ghost@example.invalid", At: 0, Coverage: "waiting"}
	if usd, ok := (*Server)(nil).alignedMemberUSDAtRead("Ultra-NeverReported", &pool, ghost, readMS); ok || usd != 0 {
		t.Fatalf("alignedMemberUSDAtRead(never-reported) = (%v, %v), want (0, false)", usd, ok)
	}
	// Even without Coverage set, At == 0 must return (0, false).
	ghostNoCov := Member{Name: "ghost@example.invalid", At: 0}
	if usd, ok := (*Server)(nil).alignedMemberUSDAtRead("Ultra-NeverReported", &pool, ghostNoCov, readMS); ok || usd != 0 {
		t.Fatalf("alignedMemberUSDAtRead(At==0) = (%v, %v), want (0, false)", usd, ok)
	}
}

func TestMemberAlignmentFreshSyncGraceSilentMemberAndCutoffTiering(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	reset := now.Add(3 * 24 * time.Hour).UnixMilli()
	readMS := now.Add(-2 * time.Minute).UnixMilli()
	silentAt := readMS - int64(15*time.Minute/time.Millisecond) // within 45m fresh window
	used20 := 20.0
	used18 := 18.0

	grp := &group{
		Name: "Ultra-Grace",
		Members: []memberSpec{
			{Name: "alice@example.invalid"},
			{Name: "silent@example.invalid"},
			{Name: "viewer@example.invalid", ViewOnly: true},
		},
	}
	book := &ledger{
		Current: period{
			Reset: reset,
			Read:  readMS,
			Used:  used20,
			Entries: map[string]sample{
				digest("alice@example.invalid"): {
					At: readMS,
					Window: Window{
						Pool:   "Gemini",
						Read:   readMS,
						Reset:  reset,
						Used:   &used20,
						Last:   readMS,
						AtRead: 200,
						Amount: Amount{Input: 200},
					},
				},
				digest("silent@example.invalid"): {
					At: silentAt,
					Window: Window{
						Pool:   "Gemini",
						Read:   silentAt,
						Reset:  reset,
						Used:   &used18,
						Last:   0,
						AtRead: 0,
						Amount: Amount{},
					},
				},
			},
		},
	}

	// Scenario A: Another member triggers a newer pool.Read while silent member synced 15m earlier.
	// Note: because viewer is ViewOnly (exempt), we also test a pure 2-member group below where Pool.estimate runs and sets Reason=="cutoff".
	poolWithExempt := book.reportWithFresh("Gemini", grp, now.UnixMilli(), freshMS)
	if math.Abs(poolWithExempt.AtRead-200) > 1e-6 {
		t.Fatalf("reportWithFresh with exempt + fresh silent member: AtRead=%v, want 200", poolWithExempt.AtRead)
	}
	if !poolWithExempt.atReadGrace {
		t.Fatal("expected poolWithExempt.atReadGrace=true")
	}

	// Scenario B: 2 non-exempt members -> Pool.estimate runs, rejects strict alignment (Reason="cutoff"),
	// reportWithFresh fills pool.AtRead via fresh-sync grace, and resolvePoolEstimateLocal MUST NOT emit Tier 1 aligned/normal.
	grpNoExempt := &group{
		Name: "Ultra-Cutoff",
		Members: []memberSpec{
			{Name: "alice@example.invalid"},
			{Name: "silent@example.invalid"},
		},
	}
	pool := book.reportWithFresh("Gemini", grpNoExempt, now.UnixMilli(), freshMS)
	if pool.Reason != "cutoff" {
		t.Fatalf("expected pool.Reason=%q, got %q", "cutoff", pool.Reason)
	}
	if math.Abs(pool.AtRead-200) > 1e-6 {
		t.Fatalf("expected grace-filled pool.AtRead=200, got %v", pool.AtRead)
	}
	if !pool.atReadGrace {
		t.Fatal("expected pool.atReadGrace=true")
	}
	res := (*Server)(nil).resolvePoolEstimateLocal("Ultra-Cutoff", &pool)
	if res.Basis != EstimateBasisLiveAtRead {
		t.Fatalf("resolvePoolEstimateLocal under cutoff+grace: basis=%q, want %q", res.Basis, EstimateBasisLiveAtRead)
	}
	if res.Bias == EstimateBiasNormal {
		t.Fatalf("resolvePoolEstimateLocal under cutoff+grace: bias=%q, must not be %q", res.Bias, EstimateBiasNormal)
	}
	if math.Abs(res.Value-1000) > 0.01 {
		t.Fatalf("resolvePoolEstimateLocal under cutoff+grace: value=%v, want 1000", res.Value)
	}

	// Scenario C: vps-gcp-agy official snapshot advances pool.Read while active member spends after snap.Read
	// (QuotaBehindUsage=true) and silent member synced within fresh window.
	snapReadMS := readMS + int64(5*time.Minute/time.Millisecond)
	aliceLaterMS := snapReadMS + int64(5*time.Minute/time.Millisecond)
	used25 := 25.0
	rep := Report{
		Group: "Ultra-Cutoff",
		Now:   now.UnixMilli(),
		Pools: []Pool{pool},
	}
	fuseQuotaSnapshots(&rep, directory{}, map[string]QuotaSnapshot{
		"Gemini": {
			Family: "Ultra-Cutoff",
			Pool:   "Gemini",
			Used:   &used25,
			Reset:  reset,
			Read:   snapReadMS,
			Source: "vps-gcp-agy",
		},
	})
	fused := &rep.Pools[0]
	if fused.AtRead != 0 || fused.atReadGrace {
		t.Fatalf("fuseQuotaSnapshots should clear AtRead and atReadGrace, got atRead=%v grace=%v", fused.AtRead, fused.atReadGrace)
	}
	// Alice continued spending after snapReadMS (buckets record $200 at snapReadMS and $50 later).
	fused.LastUsageAt = aliceLaterMS / 1000
	fused.Members[0].At = aliceLaterMS
	fused.Members[0].Amount = Amount{Input: 250}
	fused.Members[0].buckets = []UsageBucket{
		{At: snapReadMS / 1000, Input: 200},
		{At: snapReadMS/1000 + 1800, Input: 50},
	}
	fused.Total = Amount{Input: 250}

	(*Server)(nil).populatePoolAlignment("Ultra-Cutoff", fused)
	if !fused.QuotaBehindUsage {
		t.Fatal("expected fused.QuotaBehindUsage=true")
	}
	if math.Abs(fused.AtRead-200) > 1e-6 {
		t.Fatalf("populatePoolAlignment after vps-gcp-agy refresh: AtRead=%v, want 200", fused.AtRead)
	}
	if !fused.atReadGrace {
		t.Fatal("expected fused.atReadGrace=true after grace alignment")
	}
	resFused := (*Server)(nil).resolvePoolEstimateLocal("Ultra-Cutoff", fused)
	if resFused.Basis != EstimateBasisLiveAtRead {
		t.Fatalf("resolvePoolEstimateLocal after vps-gcp-agy grace alignment: basis=%q, want %q", resFused.Basis, EstimateBasisLiveAtRead)
	}
	if math.Abs(resFused.Value-800) > 0.01 {
		t.Fatalf("resolvePoolEstimateLocal after vps-gcp-agy grace alignment: value=%v, want 800", resFused.Value)
	}
}

func TestMemberAlignmentPreservesHistoricalCoverageWhenStaleAtNow(t *testing.T) {
	// Constraint 4: Official reading is 2h ago, member reported 1h ago (so member is stale at now,
	// yet member.At >= readMS). Historical alignment at readMS must still succeed.
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	reset := now.Add(3 * 24 * time.Hour).UnixMilli()
	histReadMS := now.Add(-2 * time.Hour).UnixMilli()
	memberAtMS := now.Add(-1 * time.Hour).UnixMilli()

	pool := &Pool{
		Name:  "Gemini",
		Start: reset - weekMS,
		Reset: reset,
		Read:  histReadMS,
	}
	staleNowMember := Member{
		Name:     "alice@example.invalid",
		At:       memberAtMS,
		Coverage: "stale",
		Amount:   Amount{Input: 120},
		buckets: []UsageBucket{
			{At: histReadMS / 1000, Input: 100},
			{At: memberAtMS / 1000, Input: 20},
		},
	}
	usd, ok, usedGrace := (*Server)(nil).alignedMemberUSDAtReadWithGrace("Ultra-Hist", pool, staleNowMember, histReadMS, freshMS)
	if !ok || usedGrace || math.Abs(usd-100) > 1e-6 {
		t.Fatalf("historical alignment for stale-at-now member with At >= readMS = (%v, %v, %v), want (100, true, false)", usd, ok, usedGrace)
	}
}

func TestMemberAlignmentRespectsPolicyFreshWindow(t *testing.T) {
	dir := t.TempDir()
	srv := &Server{dir: dir}
	// Configure a 1-hour sync interval -> freshWindow(3600) = 2h.
	if err := srv.writePolicy(storedPolicy{
		IntervalSeconds: 3600,
		Selected:        map[string]string{},
		Targets:         map[string]policyTarget{},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	reset := now.Add(3 * 24 * time.Hour).UnixMilli()
	readMS := now.UnixMilli()
	memberAt := readMS - int64(90*time.Minute/time.Millisecond) // > 45m default, <= 2h policy fresh

	pool := &Pool{Name: "Gemini", Start: reset - weekMS, Reset: reset, Read: readMS}
	m := Member{Name: "alice@example.invalid", At: memberAt, Coverage: "complete", Amount: Amount{Input: 50}}

	if usd, ok := srv.alignedMemberUSDAtRead("Ultra-Long", pool, m, readMS); !ok || math.Abs(usd-50) > 1e-6 {
		t.Fatalf("alignedMemberUSDAtRead with 1h policy interval = (%v, %v), want (50, true)", usd, ok)
	}
	// Default freshMS (45m) must reject the same 90m lag.
	if usd, ok := (*Server)(nil).alignedMemberUSDAtRead("Ultra-Long", pool, m, readMS); ok || usd != 0 {
		t.Fatalf("alignedMemberUSDAtRead with default freshMS = (%v, %v), want (0, false)", usd, ok)
	}
}

func TestMergeDeviceSamplesRejectsOfflineSecondaryDevice(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	reset := now.Add(3 * 24 * time.Hour).UnixMilli()
	readMS := now.Add(-5 * time.Minute).UnixMilli()
	offlineAt := readMS - freshMS - int64(30*time.Minute/time.Millisecond)
	graceAt := readMS - int64(15*time.Minute/time.Millisecond)
	used20 := 20.0
	used10 := 10.0

	primary := sample{
		At: readMS,
		Window: Window{
			Pool:   "Gemini",
			Read:   readMS,
			Reset:  reset,
			Used:   &used20,
			Last:   readMS,
			AtRead: 100,
			Amount: Amount{Input: 100},
		},
	}

	// 1. Offline secondary device (> fresh behind merged.Read) must zero merged.AtRead and mark unaligned.
	offlineSecondary := sample{
		At: offlineAt,
		Window: Window{
			Pool:   "Gemini",
			Read:   offlineAt,
			Reset:  reset,
			Used:   &used10,
			Last:   offlineAt,
			AtRead: 25,
			Amount: Amount{Input: 25},
		},
	}
	mergedOffline := mergeDeviceSamplesWithFresh(map[string]sample{
		"desktop": primary,
		"laptop":  offlineSecondary,
	}, freshMS)
	if mergedOffline.AtRead != 0 || !mergedOffline.atReadUnaligned {
		t.Fatalf("mergeDeviceSamples with offline secondary: AtRead=%v unaligned=%v, want (0, true)", mergedOffline.AtRead, mergedOffline.atReadUnaligned)
	}

	// Verify reportWithFresh also refuses to emit pool.AtRead when a member has an offline secondary device.
	grp := &group{
		Name: "Ultra-MultiDev",
		Members: []memberSpec{
			{Name: "alice@example.invalid"},
		},
	}
	book := &ledger{
		Current: period{
			Reset: reset,
			Read:  readMS,
			Used:  used20,
			Entries: map[string]sample{
				digest("alice@example.invalid"): mergedOffline,
			},
			DeviceEntries: map[string]map[string]sample{
				digest("alice@example.invalid"): {
					"desktop": primary,
					"laptop":  offlineSecondary,
				},
			},
		},
	}
	poolOffline := book.reportWithFresh("Gemini", grp, now.UnixMilli(), freshMS)
	if poolOffline.AtRead != 0 {
		t.Fatalf("reportWithFresh with offline secondary device: AtRead=%v, want 0", poolOffline.AtRead)
	}

	// 2. Fresh secondary device (within fresh window) allows grace AtRead, but must NOT enter Tier 1 aligned.
	graceSecondary := sample{
		At: graceAt,
		Window: Window{
			Pool:   "Gemini",
			Read:   graceAt,
			Reset:  reset,
			Used:   &used10,
			Last:   graceAt,
			AtRead: 25,
			Amount: Amount{Input: 25},
		},
	}
	mergedGrace := mergeDeviceSamplesWithFresh(map[string]sample{
		"desktop": primary,
		"laptop":  graceSecondary,
	}, freshMS)
	if math.Abs(mergedGrace.AtRead-125) > 1e-6 || !mergedGrace.atReadGrace || mergedGrace.atReadUnaligned {
		t.Fatalf("mergeDeviceSamples with fresh secondary: AtRead=%v grace=%v unaligned=%v, want (125, true, false)",
			mergedGrace.AtRead, mergedGrace.atReadGrace, mergedGrace.atReadUnaligned)
	}
	book.Current.Entries[digest("alice@example.invalid")] = mergedGrace
	book.Current.DeviceEntries[digest("alice@example.invalid")] = map[string]sample{
		"desktop": primary,
		"laptop":  graceSecondary,
	}
	poolGrace := book.reportWithFresh("Gemini", grp, now.UnixMilli(), freshMS)
	if math.Abs(poolGrace.AtRead-125) > 1e-6 || !poolGrace.atReadGrace {
		t.Fatalf("reportWithFresh with fresh secondary: AtRead=%v grace=%v, want (125, true)", poolGrace.AtRead, poolGrace.atReadGrace)
	}
	resGrace := (*Server)(nil).resolvePoolEstimateLocal("Ultra-MultiDev", &poolGrace)
	if resGrace.Basis != EstimateBasisLiveAtRead {
		t.Fatalf("resolvePoolEstimateLocal with fresh secondary grace: basis=%q, want %q", resGrace.Basis, EstimateBasisLiveAtRead)
	}
}
