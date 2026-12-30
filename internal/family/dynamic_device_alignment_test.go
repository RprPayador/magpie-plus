package family

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMultiDeviceNoQuotaReadingOfflineSecondaryBlocked(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	reset := now.Add(3 * 24 * time.Hour).UnixMilli()
	poolReadMS := now.Add(-5 * time.Minute).UnixMilli()
	alicePrimaryAt := now.Add(-1 * time.Minute).UnixMilli()
	aliceOfflineAt := poolReadMS - freshMS - int64(30*time.Minute/time.Millisecond)
	used25 := 25.0

	// Alice only reports local consumption (Read == 0, Used == nil) across two devices;
	// her secondary laptop has been offline longer than freshMS.
	aliceDesktop := sample{
		At: alicePrimaryAt,
		Window: Window{
			Pool:   "Gemini",
			Reset:  reset,
			Last:   poolReadMS - int64(2*time.Minute/time.Millisecond),
			Amount: Amount{Input: 100},
		},
	}
	aliceLaptopOffline := sample{
		At: aliceOfflineAt,
		Window: Window{
			Pool:   "Gemini",
			Reset:  reset,
			Last:   aliceOfflineAt,
			Amount: Amount{Input: 20},
		},
	}

	merged := mergeDeviceSamplesWithFresh(map[string]sample{
		"desktop": aliceDesktop,
		"laptop":  aliceLaptopOffline,
	}, freshMS)
	if merged.Read != 0 {
		t.Fatalf("expected merged.Read == 0, got %d", merged.Read)
	}
	if !merged.atReadUnaligned || merged.AtRead != 0 {
		t.Fatalf("mergeDeviceSamplesWithFresh(Read==0, offline secondary) = (AtRead=%v, unaligned=%v), want (0, true)",
			merged.AtRead, merged.atReadUnaligned)
	}

	bob := sample{
		At: poolReadMS,
		Window: Window{
			Pool:   "Gemini",
			Read:   poolReadMS,
			Reset:  reset,
			Used:   &used25,
			Last:   poolReadMS,
			AtRead: 80,
			Amount: Amount{Input: 80},
		},
	}

	grp := &group{
		Name: "Ultra-NoReadMultiDev",
		Members: []memberSpec{
			{Name: "alice@example.invalid"},
			{Name: "bob@example.invalid"},
		},
	}
	book := &ledger{
		Current: period{
			Reset: reset,
			Read:  poolReadMS,
			Used:  used25,
			Entries: map[string]sample{
				digest("alice@example.invalid"): merged,
				digest("bob@example.invalid"):   bob,
			},
			DeviceEntries: map[string]map[string]sample{
				digest("alice@example.invalid"): {
					"desktop": aliceDesktop,
					"laptop":  aliceLaptopOffline,
				},
				digest("bob@example.invalid"): {
					"default": bob,
				},
			},
		},
	}

	pool := book.reportWithFresh("Gemini", grp, now.UnixMilli(), freshMS)
	if len(pool.Members) != 2 {
		t.Fatalf("expected 2 members, got %d", len(pool.Members))
	}
	aliceMember := pool.Members[0]
	if aliceMember.Coverage == "complete" {
		t.Fatalf("alice with offline secondary device must not have coverage=complete, got %q (reasons=%v)",
			aliceMember.Coverage, aliceMember.Reasons)
	}
	if !slices.Contains(aliceMember.Reasons, "stale") {
		t.Fatalf("expected alice.Reasons to contain %q, got %v", "stale", aliceMember.Reasons)
	}
	if pool.Coverage == "complete" || !slices.Contains(pool.Issues, "stale") {
		t.Fatalf("expected pool coverage to reflect stale device: coverage=%q issues=%v", pool.Coverage, pool.Issues)
	}
	if pool.AtRead != 0 {
		t.Fatalf("pool.AtRead = %v, want 0 when multi-device member has offline secondary", pool.AtRead)
	}
	if pool.Estimate != 0 {
		t.Fatalf("pool.Estimate = %v, want 0 when multi-device member has offline secondary", pool.Estimate)
	}
}

func TestDynamicPerDeviceAlignmentBidirectionalCrossRead(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	reset := now.Add(3 * 24 * time.Hour).UnixMilli()
	t1 := now.Add(-2 * time.Hour).UnixMilli()
	t2 := now.Add(-10 * time.Minute).UnixMilli()
	t3 := now.Add(-2 * time.Minute).UnixMilli()

	// Case A: pool.Read (t2) > member.read (t1), primary kept reporting past t2 with buckets,
	// secondary went offline at t1 (> fresh behind t2). Static member.atReadUnaligned was false
	// because both devices were aligned at t1, yet alignment at t2 MUST fail.
	memberAfterRead := Member{
		Name:            "alice@example.invalid",
		At:              t3,
		Coverage:        "partial",
		Amount:          Amount{Input: 150},
		read:            t1,
		AtRead:          100,
		atReadUnaligned: false,
		buckets: []UsageBucket{
			{At: t1 / 1000, Input: 100},
			{At: t2 / 1000, Input: 30},
			{At: t3 / 1000, Input: 20},
		},
		Devices: []MemberDeviceUsage{
			{
				DeviceID:     "desktop",
				USD:          120,
				LastReportAt: t3,
				amount:       Amount{Input: 120},
				read:         t1,
				atRead:       70,
				lastUsageAt:  t3,
				buckets: []UsageBucket{
					{At: t1 / 1000, Input: 70},
					{At: t2 / 1000, Input: 30},
					{At: t3 / 1000, Input: 20},
				},
			},
			{
				DeviceID:     "laptop",
				USD:          30,
				LastReportAt: t1, // offline > fresh behind t2
				amount:       Amount{Input: 30},
				read:         t1,
				atRead:       30,
				lastUsageAt:  t1,
			},
		},
	}
	poolAhead := &Pool{
		Name:  "Gemini",
		Start: reset - weekMS,
		Reset: reset,
		Read:  t2,
	}
	if usd, ok, grace := (*Server)(nil).alignedMemberUSDAtReadWithGrace("Ultra-Cross", poolAhead, memberAfterRead, t2, freshMS); ok || usd != 0 || grace {
		t.Fatalf("alignedMemberUSDAtReadWithGrace(pool.Read > member.read, offline secondary) = (%v, %v, %v), want (0, false, false)",
			usd, ok, grace)
	}

	// Case B: pool.Read (t1) < member.read (t2). At t2, laptop was offline so static
	// member.atReadUnaligned == true. However, BOTH devices covered earlier t1:
	// desktop reported at t2 with buckets ($70 at t1, $50 at t2) and laptop reported at t1+10m
	// with lastUsageAt == t1 ($30). Historical alignment at t1 MUST succeed with exact $100.
	laptopCoverT1 := t1 + int64(10*time.Minute/time.Millisecond)
	memberHistorical := Member{
		Name:            "alice@example.invalid",
		At:              t2,
		Coverage:        "partial",
		Amount:          Amount{Input: 150},
		read:            t2,
		AtRead:          0,
		atReadUnaligned: true,
		Devices: []MemberDeviceUsage{
			{
				DeviceID:     "desktop",
				USD:          120,
				LastReportAt: t2,
				amount:       Amount{Input: 120},
				read:         t2,
				atRead:       120,
				lastUsageAt:  t2,
				buckets: []UsageBucket{
					{At: t1 / 1000, Input: 70},
					{At: t2 / 1000, Input: 50},
				},
			},
			{
				DeviceID:     "laptop",
				USD:          30,
				LastReportAt: laptopCoverT1, // >= t1, even though offline by t2
				amount:       Amount{Input: 30},
				lastUsageAt:  t1,
				buckets: []UsageBucket{
					{At: t1 / 1000, Input: 30},
				},
			},
		},
	}
	poolBehind := &Pool{
		Name:  "Gemini",
		Start: reset - weekMS,
		Reset: reset,
		Read:  t1,
	}
	usd, ok, grace := (*Server)(nil).alignedMemberUSDAtReadWithGrace("Ultra-Cross", poolBehind, memberHistorical, t1, freshMS)
	if !ok || grace || math.Abs(usd-100) > 1e-6 {
		t.Fatalf("alignedMemberUSDAtReadWithGrace(pool.Read < member.read, both cover t1) = (%v, %v, %v), want (100, true, false)",
			usd, ok, grace)
	}
}

func TestBuildMemberPostResetViewRespectsPolicyFreshWindow(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	reset := now.Add(3 * 24 * time.Hour).UnixMilli()
	floorMS := now.Add(-6 * time.Hour).UnixMilli()
	readMS := now.Add(-5 * time.Minute).UnixMilli()
	// Secondary device lags 90m behind readMS: > 45m default freshMS, <= 2h policy freshWindow(3600).
	laptopAt := readMS - int64(90*time.Minute/time.Millisecond)
	policyFresh := freshWindow(3600) // 2 hours
	used20 := 20.0
	used15 := 15.0

	memberKey := digest("alice@example.invalid")
	postBucketDesktop := readMS / 1000
	postBucketLaptop := laptopAt / 1000
	fullDevs := map[string]sample{
		"desktop": {
			At: readMS,
			Window: Window{
				Pool:   "Gemini",
				Read:   readMS,
				Reset:  reset,
				Used:   &used20,
				Last:   readMS,
				AtRead: 100,
				Amount: Amount{Input: 100},
				Buckets: []UsageBucket{
					{At: postBucketDesktop, Input: 100},
				},
			},
		},
		"laptop": {
			At: laptopAt,
			Window: Window{
				Pool:   "Gemini",
				Read:   laptopAt,
				Reset:  reset,
				Used:   &used15,
				Last:   laptopAt,
				AtRead: 30,
				Amount: Amount{Input: 30},
				Buckets: []UsageBucket{
					{At: postBucketLaptop, Input: 30},
				},
			},
		},
	}
	fullEntry := mergeDeviceSamplesWithFresh(fullDevs, policyFresh)

	book := &ledger{
		Current: period{
			Reset:        reset,
			CycleFloorMS: floorMS,
			Read:         readMS,
			Used:         used20,
			Entries: map[string]sample{
				memberKey: fullEntry,
			},
			DeviceEntries: map[string]map[string]sample{
				memberKey: fullDevs,
			},
		},
	}

	// With 2h policy fresh window, post-reset merge must NOT mark atReadUnaligned.
	_, postEntryPolicy, _, _ := book.buildMemberPostResetView(memberKey, fullDevs, fullEntry, 0, policyFresh)
	if postEntryPolicy.atReadUnaligned {
		t.Fatalf("buildMemberPostResetView with 2h policy fresh marked atReadUnaligned=true, want false")
	}
	if !postEntryPolicy.atReadGrace || math.Abs(postEntryPolicy.AtRead-130) > 1e-6 {
		t.Fatalf("buildMemberPostResetView with 2h policy fresh = (AtRead=%v, grace=%v), want (130, true)",
			postEntryPolicy.AtRead, postEntryPolicy.atReadGrace)
	}

	// With default 45m freshMS, the same 90m lag must be rejected as unaligned.
	_, postEntryDefault, _, _ := book.buildMemberPostResetView(memberKey, fullDevs, fullEntry, 0, freshMS)
	if !postEntryDefault.atReadUnaligned || postEntryDefault.AtRead != 0 {
		t.Fatalf("buildMemberPostResetView with 45m freshMS = (AtRead=%v, unaligned=%v), want (0, true)",
			postEntryDefault.AtRead, postEntryDefault.atReadUnaligned)
	}

	// Full reportWithFresh with 2h policyFresh should align pool.AtRead via grace and keep coverage complete.
	grp := &group{
		Name: "Ultra-PostResetFresh",
		Members: []memberSpec{
			{Name: "alice@example.invalid"},
		},
	}
	pool := book.reportWithFresh("Gemini", grp, now.UnixMilli(), policyFresh)
	if pool.Members[0].Coverage != "complete" {
		t.Fatalf("reportWithFresh with 2h policyFresh: coverage=%q reasons=%v, want complete",
			pool.Members[0].Coverage, pool.Members[0].Reasons)
	}
	if math.Abs(pool.AtRead-130) > 1e-6 || !pool.atReadGrace {
		t.Fatalf("reportWithFresh with 2h policyFresh: AtRead=%v grace=%v, want (130, true)",
			pool.AtRead, pool.atReadGrace)
	}
}

func TestFuseQuotaSnapshotsClearsMemberAtReadForAuditAndAlignment(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	reset := now.Add(3 * 24 * time.Hour).UnixMilli()
	oldReadMS := now.Add(-30 * time.Minute).UnixMilli()
	memberAtMS := now.Add(-15 * time.Minute).UnixMilli()
	snapReadMS := now.Add(-2 * time.Minute).UnixMilli() // strictly newer than memberAtMS -> QuotaBehindUsage == false
	used20 := 20.0
	used25 := 25.0

	// Member Bob had stale AtRead=10 from oldReadMS, then jumped to $100 at memberAtMS.
	// When an official snapshot advances pool.Read to snapReadMS (> memberAtMS),
	// QuotaBehindUsage is false, so populatePoolAlignment skips recomputing AtRead.
	// fuseQuotaSnapshots MUST zero pool.Members[i].AtRead so detectPrejoinPollution
	// evaluates Bob's full $100 against the new official 25% reading rather than old AtRead=10.
	rep := Report{
		Group: "Ultra-SnapAudit",
		Now:   now.UnixMilli(),
		Pools: []Pool{
			{
				Name:        "Gemini",
				Start:       reset - weekMS,
				Reset:       reset,
				Read:        oldReadMS,
				Used:        &used20,
				LastUsageAt: memberAtMS / 1000,
				AtRead:      10,
				atReadGrace: true,
				Estimate:    50,
				Total:       Amount{Input: 100},
				Members: []Member{
					{
						Name:        "bob@example.invalid",
						At:          memberAtMS,
						Coverage:    "complete",
						Amount:      Amount{Input: 100},
						AtRead:      10,
						read:        oldReadMS,
						atReadGrace: true,
					},
				},
			},
		},
	}

	fuseQuotaSnapshots(&rep, directory{}, map[string]QuotaSnapshot{
		"Gemini": {
			Family: "Ultra-SnapAudit",
			Pool:   "Gemini",
			Used:   &used25,
			Reset:  reset,
			Read:   snapReadMS,
			Source: "vps-gcp-agy",
		},
	})

	pool := &rep.Pools[0]
	if pool.Read != snapReadMS {
		t.Fatalf("expected pool.Read=%d, got %d", snapReadMS, pool.Read)
	}
	if pool.Members[0].AtRead != 0 || pool.Members[0].atReadGrace || pool.Members[0].read != 0 {
		t.Fatalf("fuseQuotaSnapshots did not clear member AtRead/atReadGrace/read: got (%v, %v, %d), want (0, false, 0)",
			pool.Members[0].AtRead, pool.Members[0].atReadGrace, pool.Members[0].read)
	}

	(*Server)(nil).populatePoolAlignment("Ultra-SnapAudit", pool)
	if pool.QuotaBehindUsage {
		t.Fatal("expected QuotaBehindUsage=false when snapReadMS > LastUsageAt")
	}
	if pool.Members[0].AtRead != 0 {
		t.Fatalf("expected member AtRead to stay 0 when QuotaBehindUsage=false, got %v", pool.Members[0].AtRead)
	}

	// With baselineEst=200 and pool.Used=25%, Bob's $100 implies 50% > 25%*1.15=28.75% -> Check A MUST fire.
	suspects := detectPrejoinPollution(
		pool.Members,
		pool.Start,
		pool.Reset,
		pool.Read,
		pool.Used,
		pool.QuotaBehindUsage,
		pool.Total.USD(),
		200,
		nil,
		nil,
		"owner@example.invalid",
	)
	if len(suspects) != 1 || suspects[0].Member != "bob@example.invalid" {
		t.Fatalf("detectPrejoinPollution after snapshot advance = %+v, want bob@example.invalid flagged", suspects)
	}

	// Also verify populatePoolAlignment clears stale member AtRead when alignment fails
	// under QuotaBehindUsage == true.
	afterSnapMS := snapReadMS + int64(5*time.Minute/time.Millisecond)
	offlineAt := snapReadMS - freshMS - int64(20*time.Minute/time.Millisecond)
	poolLag := &Pool{
		Name:        "Gemini",
		Start:       reset - weekMS,
		Reset:       reset,
		Read:        snapReadMS,
		Used:        &used25,
		LastUsageAt: afterSnapMS / 1000,
		Total:       Amount{Input: 120},
		Members: []Member{
			{
				Name:        "alice@example.invalid",
				At:          afterSnapMS,
				Coverage:    "partial",
				Amount:      Amount{Input: 120},
				AtRead:      77, // stale leftover from an earlier read
				read:        oldReadMS,
				atReadGrace: true,
				Devices: []MemberDeviceUsage{
					{
						DeviceID:     "desktop",
						USD:          100,
						LastReportAt: afterSnapMS,
						amount:       Amount{Input: 100},
						lastUsageAt:  afterSnapMS,
						buckets:      []UsageBucket{{At: snapReadMS / 1000, Input: 80}, {At: afterSnapMS / 1000, Input: 20}},
					},
					{
						DeviceID:     "laptop",
						USD:          20,
						LastReportAt: offlineAt,
						amount:       Amount{Input: 20},
						lastUsageAt:  offlineAt,
					},
				},
			},
		},
	}
	(*Server)(nil).populatePoolAlignment("Ultra-SnapAudit", poolLag)
	if !poolLag.QuotaBehindUsage {
		t.Fatal("expected poolLag.QuotaBehindUsage=true")
	}
	if poolLag.Members[0].AtRead != 0 || poolLag.Members[0].atReadGrace || poolLag.Members[0].read != 0 {
		t.Fatalf("populatePoolAlignment must clear stale member AtRead/atReadGrace/read on failure, got (%v, %v, %d)",
			poolLag.Members[0].AtRead, poolLag.Members[0].atReadGrace, poolLag.Members[0].read)
	}
	if poolLag.AtRead != 0 {
		t.Fatalf("populatePoolAlignment must keep pool.AtRead=0 on failure, got %v", poolLag.AtRead)
	}
}

func TestFuseQuotaSnapshotsRevertToMemberReadRecomputesFromHistory(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	reset := now.Add(3 * 24 * time.Hour).UnixMilli()
	snapReadMS := now.Add(-12 * time.Minute).UnixMilli()
	newerReadMS := now.Add(-2 * time.Minute).UnixMilli() // 10m ahead of snapReadMS (within officialFusionFreshWindowMS)
	used20 := 20.0
	used25 := 25.0

	// Official snapshot debounce reverts pool.Read from newerReadMS back to snapReadMS,
	// which happens to equal both single-device members' previous member.read while
	// member.At > snapReadMS. fuseQuotaSnapshots must zero member.read alongside AtRead
	// so alignedMemberUSDAtReadWithGrace does not short-circuit on member.read == readMS
	// with AtRead == 0, and instead recovers historical spend from buckets and Timeline.
	rep := Report{
		Group: "Ultra-SnapRevert",
		Now:   now.UnixMilli(),
		Pools: []Pool{
			{
				Name:        "Gemini",
				Start:       reset - weekMS,
				Reset:       reset,
				Read:        newerReadMS,
				Used:        &used20,
				LastUsageAt: newerReadMS / 1000,
				AtRead:      150,
				Estimate:    750,
				Total:       Amount{Input: 150},
				Members: []Member{
					{
						Name:        "alice@example.invalid",
						At:          newerReadMS,
						Coverage:    "complete",
						Amount:      Amount{Input: 100},
						AtRead:      60,
						read:        snapReadMS,
						atReadGrace: true,
						buckets: []UsageBucket{
							{At: snapReadMS / 1000, Input: 60},
							{At: newerReadMS / 1000, Input: 40},
						},
					},
					{
						Name:        "carol@example.invalid",
						At:          newerReadMS,
						Coverage:    "complete",
						Amount:      Amount{Input: 50},
						AtRead:      30,
						read:        snapReadMS,
						atReadGrace: true,
						Timeline: []MemberPoint{
							{At: snapReadMS, USD: 30},
							{At: newerReadMS, USD: 50},
						},
					},
				},
			},
		},
	}

	fuseQuotaSnapshots(&rep, directory{}, map[string]QuotaSnapshot{
		"Gemini": {
			Family: "Ultra-SnapRevert",
			Pool:   "Gemini",
			Used:   &used25,
			Reset:  reset,
			Read:   snapReadMS,
			Source: "vps-gcp-agy",
		},
	})

	pool := &rep.Pools[0]
	if pool.Read != snapReadMS {
		t.Fatalf("expected official debounce to revert pool.Read=%d, got %d", snapReadMS, pool.Read)
	}
	for i, m := range pool.Members {
		if m.AtRead != 0 || m.atReadGrace || m.read != 0 {
			t.Fatalf("member[%d] (%s) after fuseQuotaSnapshots: got AtRead=%v grace=%v read=%d, want (0, false, 0)",
				i, m.Name, m.AtRead, m.atReadGrace, m.read)
		}
	}

	(*Server)(nil).populatePoolAlignment("Ultra-SnapRevert", pool)
	if !pool.QuotaBehindUsage {
		t.Fatal("expected pool.QuotaBehindUsage=true after reverting pool.Read behind LastUsageAt")
	}
	if math.Abs(pool.Members[0].AtRead-60) > 1e-6 || pool.Members[0].read != snapReadMS || pool.Members[0].atReadGrace {
		t.Fatalf("bucket member after populatePoolAlignment: got AtRead=%v read=%d grace=%v, want (60, %d, false)",
			pool.Members[0].AtRead, pool.Members[0].read, pool.Members[0].atReadGrace, snapReadMS)
	}
	if math.Abs(pool.Members[1].AtRead-30) > 1e-6 || pool.Members[1].read != snapReadMS || pool.Members[1].atReadGrace {
		t.Fatalf("timeline member after populatePoolAlignment: got AtRead=%v read=%d grace=%v, want (30, %d, false)",
			pool.Members[1].AtRead, pool.Members[1].read, pool.Members[1].atReadGrace, snapReadMS)
	}
	if math.Abs(pool.AtRead-90) > 1e-6 {
		t.Fatalf("pool.AtRead after populatePoolAlignment = %v, want 90", pool.AtRead)
	}
}

func TestMemberDeviceUsageJSONExcludesAlignmentMetadata(t *testing.T) {
	dev := MemberDeviceUsage{
		DeviceID:     "desktop",
		Label:        "desktop",
		USD:          42.5,
		LastReportAt: 1700000000000,
		amount:       Amount{Input: 42.5},
		read:         1700000000000,
		atRead:       40.0,
		lastUsageAt:  1699999900000,
		buckets:      []UsageBucket{{At: 1700000000, Input: 42.5}},
		presenceOnly: true,
	}
	raw, err := json.Marshal(dev)
	if err != nil {
		t.Fatalf("json.Marshal(MemberDeviceUsage): %v", err)
	}
	s := string(raw)
	for _, forbidden := range []string{`"read"`, `"atRead"`, `"lastUsageAt"`, `"buckets"`, `"presenceOnly"`} {
		if strings.Contains(s, forbidden) {
			t.Fatalf("MemberDeviceUsage JSON leaked unexported field %s: %s", forbidden, s)
		}
	}
}

func TestAlignDevicesAtReadSkipsPresenceOnlyDevices(t *testing.T) {
	readMS := int64(1_700_000_000_000)
	fresh := int64(30 * time.Minute / time.Millisecond)

	usageOnly := []MemberDeviceUsage{
		{
			DeviceID:     "dev-a",
			USD:          60,
			LastReportAt: readMS + 5*60*1000,
			amount:       Amount{Input: 60},
			read:         readMS,
			atRead:       50,
		},
		{
			DeviceID:     "dev-b",
			USD:          25,
			LastReportAt: readMS - 5*60*1000,
			amount:       Amount{Input: 25},
			lastUsageAt:  readMS - 6*60*1000,
		},
	}

	wantUSD, wantOK, wantGrace := alignDevicesAtRead(usageOnly, readMS, fresh)
	if !wantOK || !wantGrace || math.Abs(wantUSD-75) > 1e-6 {
		t.Fatalf("baseline 2-device alignDevicesAtRead = (%v, %v, %v), want (75, true, true)", wantUSD, wantOK, wantGrace)
	}

	withPresence := append(append([]MemberDeviceUsage(nil), usageOnly...), MemberDeviceUsage{
		DeviceID:     "dev-idle",
		Label:        "Idle-Laptop",
		Online:       true,
		State:        "evidence",
		LastSeen:     readMS + 60_000,
		presenceOnly: true,
	})
	gotUSD, gotOK, gotGrace := alignDevicesAtRead(withPresence, readMS, fresh)
	if gotOK != wantOK || gotGrace != wantGrace || math.Abs(gotUSD-wantUSD) > 1e-6 {
		t.Fatalf("with presenceOnly device alignDevicesAtRead = (%v, %v, %v), want (%v, %v, %v)",
			gotUSD, gotOK, gotGrace, wantUSD, wantOK, wantGrace)
	}

	// All presenceOnly devices must return unaligned (0, false, false).
	allPresence := []MemberDeviceUsage{
		{DeviceID: "idle-1", Online: true, State: "evidence", presenceOnly: true},
		{DeviceID: "idle-2", Online: true, State: "sent", presenceOnly: true},
	}
	if usd, ok, grace := alignDevicesAtRead(allPresence, readMS, fresh); ok || grace || usd != 0 {
		t.Fatalf("all presenceOnly alignDevicesAtRead = (%v, %v, %v), want (0, false, false)", usd, ok, grace)
	}

	// Real usage device (presenceOnly: false) with LastReportAt <= 0 must still fail alignment.
	brokenUsage := append(append([]MemberDeviceUsage(nil), usageOnly...), MemberDeviceUsage{
		DeviceID:     "dev-broken",
		USD:          10,
		LastReportAt: 0,
		presenceOnly: false,
	})
	if usd, ok, grace := alignDevicesAtRead(brokenUsage, readMS, fresh); ok || grace || usd != 0 {
		t.Fatalf("broken usage device alignDevicesAtRead = (%v, %v, %v), want (0, false, false)", usd, ok, grace)
	}
}

func TestAlignedMemberUSDAtReadWithGraceSingleUsagePlusPresenceOnlyUsesSingleDeviceFallback(t *testing.T) {
	readMS := int64(1_700_000_000_000)
	laterMS := readMS + 10*60*1000
	fresh := int64(30 * time.Minute / time.Millisecond)

	pool := &Pool{
		Name:  "Gemini",
		Start: readMS - 24*60*60*1000,
		Reset: readMS + 6*24*60*60*1000,
		Read:  readMS,
	}

	// Single real usage device without buckets (relies on single-device Timeline fallback)
	// plus an injected presenceOnly secondary device.
	member := Member{
		Name:     "alice@example.invalid",
		At:       laterMS,
		Coverage: "complete",
		Amount:   Amount{Input: 80},
		Timeline: []MemberPoint{
			{At: readMS - 60_000, USD: 45},
			{At: laterMS, USD: 80},
		},
		Devices: []MemberDeviceUsage{
			{
				DeviceID:     "dev-main",
				USD:          80,
				LastReportAt: laterMS,
				amount:       Amount{Input: 80},
			},
			{
				DeviceID:     "dev-idle",
				Online:       true,
				State:        "evidence",
				LastSeen:     laterMS,
				presenceOnly: true,
			},
		},
	}

	usd, ok, grace := (*Server)(nil).alignedMemberUSDAtReadWithGrace("Ultra-Test", pool, member, readMS, fresh)
	if !ok || grace || math.Abs(usd-45) > 1e-6 {
		t.Fatalf("alignedMemberUSDAtReadWithGrace(1 usage + 1 presenceOnly) = (%v, %v, %v), want (45, true, false)", usd, ok, grace)
	}
}

func TestEnrichMemberMetricsSkipsPresenceOnlyDevicesInTokenSummary(t *testing.T) {
	nowMS := int64(1_700_000_000_000)
	used := 20.0
	pool := &Pool{
		Name:  "Gemini",
		Start: nowMS - 24*60*60*1000,
		Reset: nowMS + 6*24*60*60*1000,
		Read:  nowMS,
		Used:  &used,
		Total: Amount{Input: 100, InputTokens: 5_000_000},
		Members: []Member{{
			Name:     "alice@example.invalid",
			At:       nowMS,
			Coverage: "complete",
			Amount:   Amount{Input: 100, InputTokens: 5_000_000},
			Devices: []MemberDeviceUsage{
				{
					DeviceID:     "dev-main",
					USD:          100,
					LastReportAt: nowMS,
					amount:       Amount{Input: 100}, // no raw tokens -> estimated at device level
				},
				{
					DeviceID:     "dev-idle",
					Online:       true,
					State:        "evidence",
					LastSeen:     nowMS,
					presenceOnly: true,
				},
			},
		}},
	}

	(*Server)(nil).enrichMemberMetrics("Ultra-Tok", pool)
	m := pool.Members[0]
	// With only 1 real usage device, member-level exact tokens must NOT be overwritten
	// by the multi-device estimated token merge.
	if m.TotalTokens != 5_000_000 || m.EstimatedTokens {
		t.Fatalf("member tokens = (%d, estimated=%v), want (5000000, estimated=false)", m.TotalTokens, m.EstimatedTokens)
	}
	if m.Devices[1].TotalTokens != 0 || m.Devices[1].EstimatedTokens {
		t.Fatalf("presenceOnly device tokens = (%d, estimated=%v), want (0, false)", m.Devices[1].TotalTokens, m.Devices[1].EstimatedTokens)
	}
}
