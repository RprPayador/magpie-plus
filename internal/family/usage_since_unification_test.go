package family

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func TestApplyEarlyResetToLedgerRespectsUsageSinceWhenCycleFloorZero(t *testing.T) {
	resetMS := bjtTime(2026, 12, 27, 18, 0, 0).UnixMilli()
	floorMS := bjtTime(2026, 12, 25, 12, 0, 0).UnixMilli()
	joinMS := bjtTime(2026, 12, 25, 8, 0, 0).UnixMilli()
	lateJoinMS := bjtTime(2026, 12, 25, 12, 0, 0).UnixMilli() // == floorMS

	owner := "owner@example.invalid"
	newbie := "newbie@example.invalid"
	late := "late@example.invalid"

	groupSpec := &group{
		Name:  "Ultra-Test",
		Owner: owner,
		Members: []memberSpec{
			// Owner has OrderStartMS set, but remains exempt unless explicit UsageSince > 0.
			{Name: owner, Alias: "主号", OrderStartMS: joinMS, QuotaLimitX: 5},
			{Name: newbie, Alias: "新成员", OrderStartMS: joinMS, QuotaLimitX: 5},
			{Name: late, Alias: "重置后入组", OrderStartMS: lateJoinMS, QuotaLimitX: 5},
		},
	}

	preJoinBucket := UsageBucket{At: bjtTime(2026, 12, 25, 6, 0, 0).Unix(), Input: 80}
	postJoinPreResetBucket := UsageBucket{At: bjtTime(2026, 12, 25, 9, 0, 0).Unix(), Input: 20}
	postResetBucket := UsageBucket{At: bjtTime(2026, 12, 25, 13, 0, 0).Unix(), Input: 15}
	ownerPreBucket := UsageBucket{At: bjtTime(2026, 12, 25, 6, 0, 0).Unix(), Input: 100}
	latePreBucket := UsageBucket{At: bjtTime(2026, 12, 25, 10, 0, 0).Unix(), Input: 50}

	book := &ledger{
		Current: period{
			Reset:        resetMS,
			CycleFloorMS: 0, // Explicitly 0: first early reset in natural cycle.
			Read:         bjtTime(2026, 12, 25, 11, 50, 0).UnixMilli(),
			Used:         50,
			Entries: map[string]sample{
				digest(owner): {
					At: bjtTime(2026, 12, 25, 11, 50, 0).UnixMilli(),
					Window: Window{
						Pool:    "Gemini",
						Reset:   resetMS,
						Amount:  Amount{Input: 100},
						Buckets: []UsageBucket{ownerPreBucket},
					},
				},
				digest(newbie): {
					At: bjtTime(2026, 12, 25, 13, 10, 0).UnixMilli(),
					Window: Window{
						Pool:    "Gemini",
						Reset:   resetMS,
						Amount:  Amount{Input: 115},
						Buckets: []UsageBucket{preJoinBucket, postJoinPreResetBucket, postResetBucket},
					},
				},
				digest(late): {
					At: bjtTime(2026, 12, 25, 11, 50, 0).UnixMilli(),
					Window: Window{
						Pool:    "Gemini",
						Reset:   resetMS,
						Amount:  Amount{Input: 50},
						Buckets: []UsageBucket{latePreBucket},
					},
				},
			},
			DeviceEntries: map[string]map[string]sample{
				digest(owner): {
					"dev-owner": {
						At: bjtTime(2026, 12, 25, 11, 50, 0).UnixMilli(),
						Window: Window{
							Pool:    "Gemini",
							Reset:   resetMS,
							Amount:  Amount{Input: 100},
							Buckets: []UsageBucket{ownerPreBucket},
						},
					},
				},
				digest(newbie): {
					"dev-newbie": {
						At: bjtTime(2026, 12, 25, 13, 10, 0).UnixMilli(),
						Window: Window{
							Pool:    "Gemini",
							Reset:   resetMS,
							Amount:  Amount{Input: 115},
							Buckets: []UsageBucket{preJoinBucket, postJoinPreResetBucket, postResetBucket},
						},
					},
				},
				digest(late): {
					"dev-late": {
						At: bjtTime(2026, 12, 25, 11, 50, 0).UnixMilli(),
						Window: Window{
							Pool:    "Gemini",
							Reset:   resetMS,
							Amount:  Amount{Input: 50},
							Buckets: []UsageBucket{latePreBucket},
						},
					},
				},
			},
		},
	}

	ev := earlyResetEvent{
		FloorMS:        floorMS,
		PrevReadMS:     bjtTime(2026, 12, 25, 11, 50, 0).UnixMilli(),
		FirstLowReadMS: bjtTime(2026, 12, 25, 12, 10, 0).UnixMilli(),
		PrevUsed:       50,
		FirstLowUsed:   0,
	}
	if !book.applyEarlyResetToLedger(nil, "Ultra-Test", "Gemini", groupSpec, 20, ev) {
		t.Fatalf("expected applyEarlyResetToLedger to apply")
	}
	if len(book.History) != 1 {
		t.Fatalf("expected 1 archive entry, got %d", len(book.History))
	}
	past := book.History[0]

	// Owner must remain exempt from OrderStartMS truncation.
	if got := past.Entries[digest(owner)].USD(); math.Abs(got-100) > 1e-6 {
		t.Fatalf("owner archived USD = %v, want 100", got)
	}
	// Newbie must only include post-join pre-reset bucket ($20), excluding $80 pre-join.
	if got := past.Entries[digest(newbie)].USD(); math.Abs(got-20) > 1e-6 {
		t.Fatalf("newbie archived USD = %v, want 20", got)
	}
	if got := past.DeviceEntries[digest(newbie)]["dev-newbie"].USD(); math.Abs(got-20) > 1e-6 {
		t.Fatalf("newbie device archived USD = %v, want 20", got)
	}
	// Member joining at/after floorMS must not appear in the pre-reset archive.
	if _, exists := past.Entries[digest(late)]; exists {
		t.Fatalf("late member should not exist in pre-reset archive Entries")
	}
	// Estimate = (100 + 20) / 0.50 = 240.
	if math.Abs(past.Estimate-240) > 1e-6 {
		t.Fatalf("past.Estimate = %v, want 240", past.Estimate)
	}
	if len(past.Members) != 2 {
		t.Fatalf("past.Members len = %d, want 2 (%+v)", len(past.Members), past.Members)
	}
	if past.Members[0].Name != owner || math.Abs(past.Members[0].USD()-100) > 1e-6 {
		t.Fatalf("past.Members[0] = %+v, want owner $100", past.Members[0])
	}
	if past.Members[1].Name != newbie || math.Abs(past.Members[1].USD()-20) > 1e-6 {
		t.Fatalf("past.Members[1] = %+v, want newbie $20", past.Members[1])
	}
}

func TestArchiveSummaryEnforcesEffSinceOnEarlyReset(t *testing.T) {
	startMS := bjtTime(2026, 12, 20, 18, 0, 0).UnixMilli()
	endMS := bjtTime(2026, 12, 25, 12, 0, 0).UnixMilli()
	resetMS := bjtTime(2026, 12, 27, 18, 0, 0).UnixMilli()

	owner := "owner@example.invalid"
	newbie := "newbie@example.invalid"

	groupSpec := &group{
		Name:  "Ultra-Test",
		Owner: owner,
		Members: []memberSpec{
			{Name: owner, Alias: "主号", OrderStartMS: endMS},
			{Name: newbie, Alias: "新成员", OrderStartMS: endMS},
		},
	}

	past := archive{
		Start:    startMS,
		End:      endMS,
		Reset:    resetMS,
		Reason:   earlyResetReason,
		PrevUsed: 50,
		Estimate: 300,
		Entries: map[string]sample{
			digest(owner):  {Window: Window{Amount: Amount{Input: 100}}},
			digest(newbie): {Window: Window{Amount: Amount{Input: 50}}},
		},
	}
	// Simulate an older snapshot that already materialized past.Members before OrderStartMS was set.
	past.Members = buildArchiveMembers(past, &group{
		Name:  "Ultra-Test",
		Owner: owner,
		Members: []memberSpec{
			{Name: owner, Alias: "主号"},
			{Name: newbie, Alias: "新成员"},
		},
	}, 20, past.Estimate)

	closed := past.summary(groupSpec)
	if math.Abs(closed.USD()-100) > 1e-6 {
		t.Fatalf("closed.USD() = %v, want 100", closed.USD())
	}
	if len(closed.Members) != 1 || closed.Members[0].Name != owner || math.Abs(closed.Members[0].USD()-100) > 1e-6 {
		t.Fatalf("closed.Members = %+v, want only owner $100", closed.Members)
	}
	if closed.Members[0].SharePct == nil || math.Abs(*closed.Members[0].SharePct-100) > 1e-6 {
		t.Fatalf("owner SharePct = %v, want 100", closed.Members[0].SharePct)
	}
	if math.Abs(closed.Estimate-200) > 1e-6 {
		t.Fatalf("closed.Estimate = %v, want 200", closed.Estimate)
	}
}

func TestScrubMemberUsageSinceCrossBoundaryAndArchiveRebuild(t *testing.T) {
	startMS := bjtTime(2026, 12, 20, 18, 0, 0).UnixMilli()
	joinMS := bjtTime(2026, 12, 23, 12, 0, 0).UnixMilli()
	endMS := bjtTime(2026, 12, 25, 12, 0, 0).UnixMilli()
	resetMS := bjtTime(2026, 12, 27, 18, 0, 0).UnixMilli()

	owner := "owner@example.invalid"
	newbie := "newbie@example.invalid"
	groupSpec := &group{
		Name:  "Ultra-Test",
		Owner: owner,
		Members: []memberSpec{
			{Name: owner, Alias: "主号"},
			{Name: newbie, Alias: "新成员", OrderStartMS: joinMS},
		},
	}

	t.Run("bucketed cross-boundary archive clips and rebuilds members and estimate", func(t *testing.T) {
		preB := UsageBucket{At: bjtTime(2026, 12, 22, 10, 0, 0).Unix(), Input: 80}
		postB := UsageBucket{At: bjtTime(2026, 12, 24, 10, 0, 0).Unix(), Input: 20}
		past := archive{
			Start:    startMS,
			End:      endMS,
			Reset:    resetMS,
			Reason:   earlyResetReason,
			PrevUsed: 50,
			Estimate: 400,
			Entries: map[string]sample{
				digest(owner):  {Window: Window{Reset: resetMS, Amount: Amount{Input: 100}}},
				digest(newbie): {Window: Window{Reset: resetMS, Amount: Amount{Input: 100}, Buckets: []UsageBucket{preB, postB}}},
			},
			DeviceEntries: map[string]map[string]sample{
				digest(owner):  {"dev-o": {Window: Window{Reset: resetMS, Amount: Amount{Input: 100}}}},
				digest(newbie): {"dev-n": {Window: Window{Reset: resetMS, Amount: Amount{Input: 100}, Buckets: []UsageBucket{preB, postB}}}},
			},
		}
		past.Members = buildArchiveMembers(past, groupSpec, 20, past.Estimate)
		book := &ledger{Current: newPeriod(resetMS), History: []archive{past}}

		if !book.scrubMemberUsageSinceWithGroup(digest(newbie), joinMS, groupSpec, 20) {
			t.Fatalf("expected scrubMemberUsageSinceWithGroup to report changes")
		}
		got := book.History[0]
		if usd := got.Entries[digest(newbie)].USD(); math.Abs(usd-20) > 1e-6 {
			t.Fatalf("clipped Entries USD = %v, want 20", usd)
		}
		if usd := got.DeviceEntries[digest(newbie)]["dev-n"].USD(); math.Abs(usd-20) > 1e-6 {
			t.Fatalf("clipped DeviceEntries USD = %v, want 20", usd)
		}
		if math.Abs(got.Estimate-240) > 1e-6 {
			t.Fatalf("rebuilt past.Estimate = %v, want 240", got.Estimate)
		}
		if len(got.Members) != 2 {
			t.Fatalf("rebuilt past.Members len = %d, want 2", len(got.Members))
		}
		if got.Members[1].Name != newbie || math.Abs(got.Members[1].USD()-20) > 1e-6 {
			t.Fatalf("rebuilt newbie member = %+v, want $20", got.Members[1])
		}
	})

	t.Run("bucketless cross-boundary archive drops unproven total and marks incomplete", func(t *testing.T) {
		past := archive{
			Start:    startMS,
			End:      endMS,
			Reset:    resetMS,
			PrevUsed: 50,
			Estimate: 360,
			Entries: map[string]sample{
				digest(owner):  {Window: Window{Reset: resetMS, Amount: Amount{Input: 100}}},
				digest(newbie): {Window: Window{Reset: resetMS, CoverageFrom: startMS, Amount: Amount{Input: 80}}},
			},
		}
		past.Members = buildArchiveMembers(past, groupSpec, 20, past.Estimate)
		book := &ledger{Current: newPeriod(resetMS), History: []archive{past}}

		if !book.scrubMemberUsageSinceWithGroup(digest(newbie), joinMS, groupSpec, 20) {
			t.Fatalf("expected scrubMemberUsageSinceWithGroup to drop unproven bucketless total")
		}
		got := book.History[0]
		if _, exists := got.Entries[digest(newbie)]; exists {
			t.Fatalf("unproven bucketless member should be removed from past.Entries")
		}
		if math.Abs(got.Estimate-200) > 1e-6 {
			t.Fatalf("rebuilt past.Estimate = %v, want 200", got.Estimate)
		}
		if len(got.Members) != 1 || got.Members[0].Name != owner {
			t.Fatalf("rebuilt past.Members = %+v, want only owner", got.Members)
		}
		closed := got.summary(groupSpec)
		if !closed.Incomplete {
			t.Fatalf("expected closed.Incomplete=true after dropping unproven cross-boundary total")
		}
		if math.Abs(closed.USD()-100) > 1e-6 {
			t.Fatalf("closed.USD() = %v, want 100 (owner preserved)", closed.USD())
		}
	})
}

func TestAcceptDeviceWithSinceRejectsCrossBoundaryPreviousAndAdvanceClips(t *testing.T) {
	prevStart := bjtTime(2026, 12, 13, 18, 0, 0).UnixMilli()
	prevEnd := bjtTime(2026, 12, 20, 18, 0, 0).UnixMilli()
	curReset := bjtTime(2026, 12, 27, 18, 0, 0).UnixMilli()
	nextReset := bjtTime(2027, 1, 3, 18, 0, 0).UnixMilli()
	joinMS := bjtTime(2026, 12, 17, 12, 0, 0).UnixMilli()

	owner := "owner@example.invalid"
	newbie := "newbie@example.invalid"
	newbieKey := digest(newbie)

	book := &ledger{
		Current: newPeriod(curReset),
		History: []archive{{
			Start:   prevStart,
			End:     prevEnd,
			Reset:   prevEnd,
			Entries: map[string]sample{},
		}},
	}
	at := bjtTime(2026, 12, 21, 10, 0, 0).UnixMilli()
	used := 10.0
	win := Window{
		Pool:   "Gemini",
		Reset:  curReset,
		Read:   at,
		Used:   &used,
		Amount: Amount{Input: 10},
		Previous: []Closed{{
			Start:  prevStart,
			End:    prevEnd,
			Amount: Amount{Input: 75},
		}},
	}
	book.acceptDeviceWithSince(newbieKey, "dev-1", at, win, joinMS)
	if _, polluted := book.History[0].Entries[newbieKey]; polluted {
		t.Fatalf("cross-boundary bucketless window.Previous must not pollute book.History")
	}

	// Verify cycleClosingEstimateWithGroup and advanceWithGroup enforce memberEffectiveUsageSince.
	curJoinMS := bjtTime(2026, 12, 23, 12, 0, 0).UnixMilli()
	groupSpec := &group{
		Name:  "Ultra-Test",
		Owner: owner,
		Members: []memberSpec{
			{Name: owner, Alias: "主号"},
			{Name: newbie, Alias: "新成员", OrderStartMS: curJoinMS},
		},
	}
	preB := UsageBucket{At: bjtTime(2026, 12, 22, 10, 0, 0).Unix(), Input: 80}
	postB := UsageBucket{At: bjtTime(2026, 12, 24, 10, 0, 0).Unix(), Input: 20}
	readMS := bjtTime(2026, 12, 26, 10, 0, 0).UnixMilli()
	book2 := &ledger{
		Current: period{
			Reset: curReset,
			Read:  readMS,
			Used:  50,
			Entries: map[string]sample{
				digest(owner):  {At: readMS, Window: Window{Reset: curReset, Read: readMS, Last: readMS - 1000, AtRead: 100, Amount: Amount{Input: 100}}},
				digest(newbie): {At: readMS, Window: Window{Reset: curReset, Read: readMS, Last: readMS - 1000, AtRead: 100, Amount: Amount{Input: 100}, Buckets: []UsageBucket{preB, postB}}},
			},
		},
	}
	if est := cycleClosingEstimateWithGroup(book2.Current, groupSpec); math.Abs(est-240) > 1e-6 {
		t.Fatalf("cycleClosingEstimateWithGroup = %v, want 240", est)
	}
	next := newPeriod(nextReset)
	book2.advanceWithGroup(next, groupSpec)
	if len(book2.History) != 1 {
		t.Fatalf("expected 1 archived cycle after advance, got %d", len(book2.History))
	}
	if usd := book2.History[0].Entries[newbieKey].USD(); math.Abs(usd-20) > 1e-6 {
		t.Fatalf("archived newbie USD = %v, want 20", usd)
	}
	if math.Abs(book2.History[0].Estimate-240) > 1e-6 {
		t.Fatalf("archived Estimate = %v, want 240", book2.History[0].Estimate)
	}
}

func TestMemberMetricsQuotaHistoryRespectsUsageSinceAndPreReset(t *testing.T) {
	dir := t.TempDir()
	cycleStart := bjtTime(2026, 12, 20, 18, 0, 0).UnixMilli()
	resetMS := bjtTime(2026, 12, 27, 18, 0, 0).UnixMilli()
	joinMS := bjtTime(2026, 12, 23, 12, 0, 0).UnixMilli()
	preReadMS := bjtTime(2026, 12, 22, 10, 0, 0).UnixMilli()
	postReadMS := bjtTime(2026, 12, 24, 10, 0, 0).UnixMilli()

	owner := "owner@example.invalid"
	newbie := "newbie@example.invalid"
	cfg := []group{{
		Name:    "Ultra-Test",
		Owner:   owner,
		Viewers: []string{digest(strings.Repeat("v", 64))},
		Members: []memberSpec{
			{Name: owner, Alias: "主号"},
			{Name: newbie, Alias: "新成员", OrderStartMS: joinMS},
		},
	}}
	cfgBytes, _ := json.Marshal(cfg)
	srv, err := NewServer(cfgBytes, dir)
	if err != nil {
		t.Fatal(err)
	}

	// Write both pre-join and post-join records into newbie's raw quota-*.jsonl.
	if err := srv.recordQuota("Ultra-Test", newbie, sample{
		At: preReadMS,
		Window: Window{
			Pool:   "Gemini",
			Reset:  resetMS,
			Read:   preReadMS,
			Last:   preReadMS - 1000,
			Used:   testFloatPtr(30),
			AtRead: 90,
			Amount: Amount{Input: 90},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.recordQuota("Ultra-Test", newbie, sample{
		At: postReadMS,
		Window: Window{
			Pool:   "Gemini",
			Reset:  resetMS,
			Read:   postReadMS,
			Last:   postReadMS - 1000,
			Used:   testFloatPtr(10),
			AtRead: 20,
			Amount: Amount{Input: 20},
		},
	}); err != nil {
		t.Fatal(err)
	}

	pool := &Pool{
		Name:  "Gemini",
		Start: cycleStart,
		Reset: resetMS,
		Members: []Member{
			{
				Name:   newbie,
				At:     postReadMS + int64(time.Hour/time.Millisecond),
				Amount: Amount{Input: 20},
			},
		},
	}

	// 1. alignedMemberUSDAtRead must ignore pre-join record before joinMS.
	if usd, found := srv.alignedMemberUSDAtRead("Ultra-Test", pool, pool.Members[0], preReadMS); found || usd != 0 {
		t.Fatalf("alignedMemberUSDAtRead before joinMS = (%v, %v), want (0, false)", usd, found)
	}
	if usd, found := srv.alignedMemberUSDAtRead("Ultra-Test", pool, pool.Members[0], postReadMS); !found || math.Abs(usd-20) > 1e-6 {
		t.Fatalf("alignedMemberUSDAtRead after joinMS = (%v, %v), want (20, true)", usd, found)
	}

	// 2. cycleHistoryEstimate must ignore pre-join record ($90 at 30%) and use post-join ($20 at 10% -> $200).
	if est := srv.cycleHistoryEstimate("Ultra-Test", pool); math.Abs(est-200) > 1e-6 {
		t.Fatalf("cycleHistoryEstimate = %v, want 200", est)
	}

	// 3. memberTimeline must ignore pre-join record before joinMS.
	pts := srv.memberTimeline("Ultra-Test", pool, pool.Members[0], pool.Members[0].Amount, 200)
	for _, pt := range pts {
		if pt.At == preReadMS || pt.USD > 20.01 {
			t.Fatalf("memberTimeline leaked pre-join point: %+v", pt)
		}
	}

	// 4. cycleHistoryEstimate on an early-reset cycle must deduct preResetUSD from unclipped raw logs.
	floorMS := bjtTime(2026, 12, 25, 12, 0, 0).UnixMilli()
	postER1 := bjtTime(2026, 12, 25, 13, 0, 0).UnixMilli()
	postER2 := bjtTime(2026, 12, 25, 14, 0, 0).UnixMilli()
	if err := srv.recordQuota("Ultra-Test", owner, sample{
		At: postER1,
		Window: Window{
			Pool:   "Gemini",
			Reset:  resetMS,
			Read:   postER1,
			Last:   postER1 - 1000,
			Used:   testFloatPtr(2),
			AtRead: 110, // unclipped: $100 pre-reset + $10 post-reset
			Amount: Amount{Input: 110},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.recordQuota("Ultra-Test", owner, sample{
		At: postER2,
		Window: Window{
			Pool:   "Gemini",
			Reset:  resetMS,
			Read:   postER2,
			Last:   postER2 - 1000,
			Used:   testFloatPtr(4),
			AtRead: 120, // unclipped: $100 pre-reset + $20 post-reset
			Amount: Amount{Input: 120},
		},
	}); err != nil {
		t.Fatal(err)
	}
	erPool := &Pool{
		Name:              "Gemini",
		Start:             floorMS,
		Reset:             resetMS,
		earlyResetFloorMS: floorMS,
		Members: []Member{
			{
				Name:     owner,
				At:       postER2,
				Amount:   Amount{Input: 20},
				PreReset: &Amount{Input: 100},
			},
		},
	}
	if est := srv.cycleHistoryEstimate("Ultra-Test", erPool); math.Abs(est-500) > 1e-6 {
		t.Fatalf("early-reset cycleHistoryEstimate = %v, want 500 (post-reset $20 / 4%%)", est)
	}
}

func TestNaturalArchivePreservesUsageSinceAcrossScrub(t *testing.T) {
	curStart := bjtTime(2026, 12, 20, 18, 0, 0).UnixMilli()
	joinMS := bjtTime(2026, 12, 23, 12, 0, 0).UnixMilli()
	curReset := bjtTime(2026, 12, 27, 18, 0, 0).UnixMilli()
	nextReset := bjtTime(2027, 1, 3, 18, 0, 0).UnixMilli()

	owner := "owner@example.invalid"
	newbie := "newbie@example.invalid"
	ownerKey := digest(owner)
	newbieKey := digest(newbie)

	groupSpec := &group{
		Name:  "Ultra-Test",
		Owner: owner,
		Members: []memberSpec{
			{Name: owner, Alias: "主号"},
			{Name: newbie, Alias: "新成员", OrderStartMS: joinMS},
		},
	}

	t.Run("mid-week joiner natural archive survives same or earlier scrub without zeroing or Incomplete", func(t *testing.T) {
		preB := UsageBucket{At: bjtTime(2026, 12, 22, 10, 0, 0).Unix(), Input: 80}
		postB1 := UsageBucket{At: bjtTime(2026, 12, 24, 10, 0, 0).Unix(), Input: 12}
		postB2 := UsageBucket{At: bjtTime(2026, 12, 25, 10, 0, 0).Unix(), Input: 8}

		// Multi-device newbie: dev-a has buckets (with pre-join + post-join spend),
		// dev-b is bucketless post-join spend; both reported at curReset (== past.End).
		book := &ledger{
			Current: period{
				Reset: curReset,
				Read:  curReset,
				Used:  50,
				Entries: map[string]sample{
					ownerKey: {
						At:     curReset,
						Window: Window{Reset: curReset, Read: curReset, Last: curReset - 1000, AtRead: 100, Amount: Amount{Input: 100}},
					},
					newbieKey: {
						At: curReset,
						Window: Window{
							Reset:   curReset,
							Read:    curReset,
							Last:    curReset - 1000,
							AtRead:  130,
							Amount:  Amount{Input: 130},
							Buckets: []UsageBucket{preB, postB1, postB2},
						},
					},
				},
				DeviceEntries: map[string]map[string]sample{
					ownerKey: {
						"dev-o": {
							At:     curReset,
							Window: Window{Reset: curReset, Read: curReset, Last: curReset - 1000, AtRead: 100, Amount: Amount{Input: 100}},
						},
					},
					newbieKey: {
						"dev-a": {
							At: curReset,
							Window: Window{
								Reset:   curReset,
								Read:    curReset,
								Last:    curReset - 1000,
								AtRead:  100,
								Amount:  Amount{Input: 100},
								Buckets: []UsageBucket{preB, postB1, postB2},
							},
						},
						"dev-b": {
							At: curReset,
							Window: Window{
								Reset:  curReset,
								Read:   curReset,
								Last:   curReset - 1000,
								AtRead: 30,
								Amount: Amount{Input: 30},
							},
						},
					},
				},
			},
		}

		book.advanceWithGroup(newPeriod(nextReset), groupSpec)
		if len(book.History) != 1 {
			t.Fatalf("expected 1 archived cycle, got %d", len(book.History))
		}
		archived := book.History[0]
		if archived.Start != curStart || archived.End != curReset {
			t.Fatalf("archived bounds = [%d, %d], want [%d, %d]", archived.Start, archived.End, curStart, curReset)
		}
		if got := archived.Entries[newbieKey].USD(); math.Abs(got-50) > 1e-6 {
			t.Fatalf("archived newbie USD = %v, want 50 (dev-a $20 + dev-b $30)", got)
		}
		if got := archived.DeviceEntries[newbieKey]["dev-a"].CoverageFrom; got < joinMS {
			t.Fatalf("archived dev-a CoverageFrom = %d, want >= %d", got, joinMS)
		}
		if got := archived.DeviceEntries[newbieKey]["dev-b"].CoverageFrom; got < joinMS {
			t.Fatalf("archived dev-b CoverageFrom = %d, want >= %d", got, joinMS)
		}
		if len(archived.DeviceEntries[newbieKey]["dev-a"].Buckets) != 2 {
			t.Fatalf("archived dev-a Buckets len = %d, want 2", len(archived.DeviceEntries[newbieKey]["dev-a"].Buckets))
		}
		// Reset dev-a Incomplete (set during pre-join clip because Reset-weekMS < joinMS)
		// to isolate whether scrubMemberUsageSinceWithGroup falsely flags Incomplete.
		devA := book.History[0].DeviceEntries[newbieKey]["dev-a"]
		devA.Incomplete = false
		book.History[0].DeviceEntries[newbieKey]["dev-a"] = devA
		book.History[0].Entries[newbieKey] = mergeDeviceSamples(book.History[0].DeviceEntries[newbieKey])

		// Scrub with identical usageSince must be a no-op and preserve USD & Incomplete=false.
		if book.scrubMemberUsageSinceWithGroup(newbieKey, joinMS, groupSpec, 20) {
			t.Fatalf("expected scrub with same usageSince to report no changes")
		}
		if got := book.History[0].Entries[newbieKey].USD(); math.Abs(got-50) > 1e-6 {
			t.Fatalf("after same-usageSince scrub newbie USD = %v, want 50", got)
		}
		if book.History[0].Entries[newbieKey].Incomplete {
			t.Fatalf("after same-usageSince scrub newbie Entry must not be marked Incomplete")
		}

		// Scrub with an earlier (smaller) usageSince must also preserve USD & Incomplete=false.
		earlierSince := joinMS - int64(2*time.Hour/time.Millisecond)
		if book.scrubMemberUsageSinceWithGroup(newbieKey, earlierSince, groupSpec, 20) {
			t.Fatalf("expected scrub with earlier usageSince to report no changes")
		}
		if got := book.History[0].Entries[newbieKey].USD(); math.Abs(got-50) > 1e-6 {
			t.Fatalf("after earlier-usageSince scrub newbie USD = %v, want 50", got)
		}
		if book.History[0].Entries[newbieKey].Incomplete {
			t.Fatalf("after earlier-usageSince scrub newbie Entry must not be marked Incomplete")
		}
		if closed := book.History[0].summary(groupSpec); closed.Incomplete {
			t.Fatalf("archive summary must not be marked Incomplete")
		}

		// Advancing usageSince later into the week clips dev-a's preserved buckets ($12 dropped, $8 kept)
		// and drops bucketless dev-b whose explicit CoverageFrom (joinMS) is earlier than the new cutoff.
		laterSince := bjtTime(2026, 12, 24, 18, 0, 0).UnixMilli()
		if !book.scrubMemberUsageSinceWithGroup(newbieKey, laterSince, groupSpec, 20) {
			t.Fatalf("expected scrub with later usageSince to clip/drop cross-boundary devices")
		}
		if got := book.History[0].Entries[newbieKey].USD(); math.Abs(got-8) > 1e-6 {
			t.Fatalf("after later-usageSince scrub newbie USD = %v, want 8", got)
		}
		if !book.History[0].Entries[newbieKey].Incomplete {
			t.Fatalf("after dropping unproven bucketless dev-b, merged Entry should be marked Incomplete")
		}
	})

	t.Run("legacy bucketless natural archive with omitted CoverageFrom=0 is preserved conservatively", func(t *testing.T) {
		past := archive{
			Start:    curStart,
			End:      curReset,
			Reset:    curReset,
			PrevUsed: 50,
			Estimate: 300,
			Entries: map[string]sample{
				ownerKey:  {At: curReset, Window: Window{Amount: Amount{Input: 100}}},
				newbieKey: {At: curReset, Window: Window{Amount: Amount{Input: 50}}},
			},
			DeviceEntries: map[string]map[string]sample{
				ownerKey: {"dev-o": {At: curReset, Window: Window{Amount: Amount{Input: 100}}}},
				newbieKey: {
					"dev-a": {At: curReset, Window: Window{Amount: Amount{Input: 20}}},
					"dev-b": {At: curReset, Window: Window{Amount: Amount{Input: 30}}},
				},
			},
		}
		book := &ledger{Current: newPeriod(nextReset), History: []archive{past}}

		if book.scrubMemberUsageSinceWithGroup(newbieKey, joinMS, groupSpec, 20) {
			t.Fatalf("legacy bucketless archive with CoverageFrom=0 must not be wiped by scrub")
		}
		if got := book.History[0].Entries[newbieKey].USD(); math.Abs(got-50) > 1e-6 {
			t.Fatalf("legacy archived newbie USD = %v, want 50", got)
		}
		if book.History[0].Entries[newbieKey].Incomplete {
			t.Fatalf("legacy archived multi-device newbie must not be falsely marked Incomplete")
		}
	})
}
