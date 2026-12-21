package family

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAmountTokensAndLegacyPayloadCompat(t *testing.T) {
	// Legacy payload without token fields must decode cleanly and validate.
	legacyJSON := `{"basis":"agy-bound-week-usd-v3","at":1800000000000,"windows":[{"pool":"Gemini","codes":["0123456789abcdef"],"read":1800000000000,"reset":1800300000000,"used":25,"last":1800000000000,"atRead":12.5,"input":6.0,"output":4.5,"cache":2.0,"unpriced":0,"models":[{"model":"gemini-4-neon","input":6.0,"output":4.5,"cache":2.0,"unpriced":0}]}]}`
	var snap Snapshot
	if err := decode([]byte(legacyJSON), &snap); err != nil {
		t.Fatalf("legacy payload decode failed: %v", err)
	}
	if !snap.valid() {
		t.Fatal("legacy payload failed validation")
	}
	if snap.Windows[0].TotalTokens() != 0 {
		t.Fatalf("expected 0 tokens for legacy payload, got %d", snap.Windows[0].TotalTokens())
	}

	// Token aggregation via addModel and add.
	var total Amount
	a := Amount{Input: 3.0, Output: 1.5, Cache: 0.15, InputTokens: 1_000_000, OutputTokens: 100_000, CacheTokens: 1_000_000}
	b := Amount{Input: 1.5, Output: 0.75, Cache: 0.075, InputTokens: 500_000, OutputTokens: 50_000, CacheTokens: 500_000}
	a.addModel("gemini-4-neon", a)
	b.addModel("gemini-4-neon", b)
	total.add(a)
	total.add(b)
	if total.InputTokens != 1_500_000 || total.OutputTokens != 150_000 || total.CacheTokens != 1_500_000 || total.TotalTokens() != 3_150_000 {
		t.Fatalf("unexpected aggregated tokens: %+v", total)
	}
	if len(total.Models) != 1 || total.Models[0].TotalTokens() != 3_150_000 {
		t.Fatalf("unexpected model tokens: %+v", total.Models)
	}
	if !total.valid() {
		t.Fatal("valid token amount rejected")
	}
	bad := total
	bad.InputTokens = -1
	if bad.valid() {
		t.Fatal("negative tokens accepted")
	}
}

func TestResolveAmountTokensExactAndEstimated(t *testing.T) {
	// Historical sample without tokens: exact reverse pricing for gemini-4-neon ($3/$15/$0.15 per 1M).
	hist := Amount{
		Input:  15.445203,
		Output: 6.395595,
		Cache:  16.1286435,
		Models: []ModelAmount{{
			Model:  "gemini-4-neon",
			Amount: Amount{Input: 15.445203, Output: 6.395595, Cache: 16.1286435},
		}},
	}
	inT, outT, cacheT, totalT, est := resolveAmountTokens(hist, "Gemini")
	if !est {
		t.Fatal("expected estimated=true for historical sample without tokens")
	}
	if inT != 5_148_401 || outT != 426_373 || cacheT != 107_524_290 || totalT != inT+outT+cacheT {
		t.Fatalf("unexpected estimated tokens: in=%d out=%d cache=%d total=%d", inT, outT, cacheT, totalT)
	}

	// Real tokens must be returned verbatim with estimated=false.
	real := hist
	real.InputTokens = 5_000_000
	real.OutputTokens = 400_000
	real.CacheTokens = 100_000_000
	inT, outT, cacheT, totalT, est = resolveAmountTokens(real, "Gemini")
	if est || inT != 5_000_000 || outT != 400_000 || cacheT != 100_000_000 || totalT != 105_400_000 {
		t.Fatalf("unexpected real tokens: est=%v in=%d out=%d cache=%d total=%d", est, inT, outT, cacheT, totalT)
	}
}

func TestMemberTimelineWindowPctAndDownsample(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	save := func(input AdminRequest) {
		t.Helper()
		input.Revision = manager.book.Revision
		if _, err := manager.handle(input); err != nil {
			t.Fatal(input.Action, err)
		}
	}
	fam := "Pro-Team"
	save(AdminRequest{Action: "create", Name: fam})
	save(AdminRequest{Action: "add", Email: "alice@example.invalid", Family: &fam,
		Source: "web", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01"}})
	save(AdminRequest{Action: "add", Email: "bob@example.invalid", Family: &fam,
		Source: "web", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01"}})
	viewOnly := true
	save(AdminRequest{Action: "add", Email: "guest@example.invalid", Family: &fam, ViewOnly: &viewOnly,
		Source: "web", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01"}})

	now := time.Unix(1800000000, 0)
	reset := now.Add(3 * 24 * time.Hour).UnixMilli()
	start := reset - weekMS
	service := manager.service
	service.Now = func() time.Time { return now }

	// Write 120 samples for Alice (with several spikes) to exercise <=96 downsampling and real tokens.
	aliceAccess := grant{group: service.groups[fam], writer: "alice@example.invalid"}
	cum := 0.0
	for i := 0; i < 120; i++ {
		if i == 10 || i == 45 || i == 90 || i == 119 {
			cum += 10.0
		}
		stamp := start + int64(i+1)*20*60*1000
		used := math.Min(60.0, cum*1.0+10.0)
		w := Window{
			Pool:   "Gemini",
			Read:   stamp,
			Reset:  reset,
			Used:   &used,
			Codes:  []string{"0123456789abcdef"},
			AtRead: cum,
		}
		if cum > 0 {
			w.Last = stamp
			w.Input = cum * 0.5
			w.Output = cum * 0.2
			w.Cache = cum * 0.3
			w.InputTokens = int64(cum * 200_000)
			w.OutputTokens = int64(cum * 20_000)
			w.CacheTokens = int64(cum * 1_500_000)
			w.addModel("gemini-4-neon", Amount{
				Input: w.Input, Output: w.Output, Cache: w.Cache,
				InputTokens: w.InputTokens, OutputTokens: w.OutputTokens, CacheTokens: w.CacheTokens,
			})
		}
		snap := Snapshot{Basis: Basis, At: stamp, Windows: []Window{w}}
		if err := service.save(aliceAccess, snap, start); err != nil {
			t.Fatal(err)
		}
	}

	// Write 1 legacy sample for Bob (without tokens) to exercise [start/0, current] synthesis & token estimation.
	bobAccess := grant{group: service.groups[fam], writer: "bob@example.invalid"}
	bobStamp := start + 120*20*60*1000
	bobUsed := 50.0
	bobWin := Window{
		Pool:   "Gemini",
		Read:   bobStamp,
		Reset:  reset,
		Used:   &bobUsed,
		Codes:  []string{"abcdef0123456789"},
		Last:   bobStamp,
		AtRead: 10.0,
		Amount: Amount{
			Input:  6.0,
			Output: 3.0,
			Cache:  1.0,
			Models: []ModelAmount{{Model: "gemini-4-neon", Amount: Amount{Input: 6.0, Output: 3.0, Cache: 1.0}}},
		},
	}
	if err := service.save(bobAccess, Snapshot{Basis: Basis, At: bobStamp, Windows: []Window{bobWin}}, start); err != nil {
		t.Fatal(err)
	}

	// Set clock shortly after latest upload so pool has fresh readings.
	service.Now = func() time.Time { return time.UnixMilli(bobStamp + 60_000) }

	host := httptest.NewServer(manager)
	defer host.Close()
	client := Client{base: host.URL, admin: manager.key, view: viewerKey(manager.key)}
	reports, err := client.Reports(t.Context())
	if err != nil || len(reports.Reports) != 1 || len(reports.Reports[0].Pools) != 1 {
		t.Fatalf("unexpected reports: %v %+v", err, reports)
	}
	pool := reports.Reports[0].Pools[0]
	var alice, bob, guest *Member
	for i := range pool.Members {
		switch pool.Members[i].Name {
		case "alice@example.invalid":
			alice = &pool.Members[i]
		case "bob@example.invalid":
			bob = &pool.Members[i]
		case "guest@example.invalid":
			guest = &pool.Members[i]
		}
	}
	if alice == nil || bob == nil || guest == nil {
		t.Fatalf("missing members: %+v", pool.Members)
	}

	// Alice: $40 out of $50 total at 50% used => fullWindowUSD = $100 => WindowPct = 40%, SharePct = 80%, real tokens.
	if alice.WindowPct == nil || math.Abs(*alice.WindowPct-40.0) > 0.2 {
		t.Fatalf("alice windowPct want ~40, got %+v (basis=%s)", alice.WindowPct, alice.WindowPctBasis)
	}
	if alice.SharePct == nil || math.Abs(*alice.SharePct-80.0) > 0.1 {
		t.Fatalf("alice sharePct want 80, got %+v", alice.SharePct)
	}
	if alice.EstimatedTokens || alice.TotalTokens == 0 {
		t.Fatalf("alice should have real tokens, got total=%d est=%v", alice.TotalTokens, alice.EstimatedTokens)
	}
	if len(alice.Timeline) == 0 || len(alice.Timeline) > maxMemberTimelinePoints {
		t.Fatalf("alice timeline length out of bounds: %d", len(alice.Timeline))
	}
	lastPt := alice.Timeline[len(alice.Timeline)-1]
	if lastPt.WindowPct == nil || math.Abs(*lastPt.WindowPct-*alice.WindowPct) > 0.05 {
		t.Fatalf("alice timeline tail windowPct %v != member windowPct %v", lastPt.WindowPct, alice.WindowPct)
	}

	// Bob: $10 out of $50 total at 50% used => WindowPct = 10%, SharePct = 20%, estimated tokens, synthesized [start/0, current].
	if bob.WindowPct == nil || math.Abs(*bob.WindowPct-10.0) > 0.2 {
		t.Fatalf("bob windowPct want ~10, got %+v", bob.WindowPct)
	}
	if !bob.EstimatedTokens || bob.TotalTokens == 0 {
		t.Fatalf("bob should have estimated tokens, got total=%d est=%v", bob.TotalTokens, bob.EstimatedTokens)
	}
	if len(bob.Timeline) != 2 || bob.Timeline[0].At != start || bob.Timeline[0].USD != 0 || math.Abs(bob.Timeline[1].USD-10.0) > 1e-4 {
		t.Fatalf("bob synthesized timeline mismatch: %+v", bob.Timeline)
	}

	// Exempt guest should have no timeline or windowPct.
	if guest.WindowPct != nil || len(guest.Timeline) != 0 {
		t.Fatalf("exempt guest should not have metrics: %+v", guest)
	}

	// Member report (/v1/check for agy-usage 0.4.1) must strip token fields for strict backward compat.
	mr, err := service.memberReport(aliceAccess, time.UnixMilli(bobStamp+60_000), false)
	if err != nil {
		t.Fatal(err)
	}
	rawMR, err := json.Marshal(mr)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawMR, []byte("inputTokens")) || bytes.Contains(rawMR, []byte("outputTokens")) || bytes.Contains(rawMR, []byte("cacheTokens")) {
		t.Fatalf("memberReport leaked token fields to legacy strict clients: %s", string(rawMR))
	}

	// Legacy /v1/admin/reports without audit Accept header must NOT include new member timeline/windowPct.
	legacyReq := httptest.NewRequest(http.MethodGet, "/v1/admin/reports", nil)
	legacyReq.RemoteAddr = "127.0.0.1:12345"
	legacyReq.Header.Set("Authorization", "Bearer "+manager.key)
	legacyRes := httptest.NewRecorder()
	manager.ServeHTTP(legacyRes, legacyReq)
	if legacyRes.Code != 200 || bytes.Contains(legacyRes.Body.Bytes(), []byte(`"timeline"`)) || bytes.Contains(legacyRes.Body.Bytes(), []byte(`"windowPct"`)) {
		t.Fatalf("legacy admin reports included new fields: code=%d", legacyRes.Code)
	}
}

func TestUsageBucketsValidationAndPersistence(t *testing.T) {
	now := time.Unix(1800000000, 0)
	reset := now.Add(3 * 24 * time.Hour).UnixMilli()
	start := reset - weekMS
	// Choose a bucket that starts on a 30-min boundary inside [start-1800s, now].
	b1At := (start / 1000) - ((start / 1000) % BucketSeconds)
	b2At := b1At + 4*BucketSeconds
	used := 25.0
	baseSnap := func(buckets []UsageBucket) Snapshot {
		return Snapshot{
			Basis: Basis,
			At:    now.UnixMilli(),
			Windows: []Window{{
				Pool:    "Gemini",
				Codes:   []string{"0123456789abcdef"},
				Read:    now.UnixMilli(),
				Reset:   reset,
				Used:    &used,
				Last:    now.UnixMilli(),
				AtRead:  15.0,
				Buckets: buckets,
				Amount: Amount{
					Input: 6.0, Output: 6.0, Cache: 3.0,
					InputTokens: 2_000_000, OutputTokens: 400_000, CacheTokens: 20_000_000,
				},
			}},
		}
	}

	validBuckets := []UsageBucket{
		{At: b1At, Input: 2.0, Output: 2.0, Cache: 1.0, InputTokens: 600_000, OutputTokens: 130_000, CacheTokens: 6_000_000},
		{At: b2At, Input: 4.0, Output: 4.0, Cache: 2.0, InputTokens: 1_400_000, OutputTokens: 270_000, CacheTokens: 14_000_000},
	}
	if !baseSnap(validBuckets).valid() {
		t.Fatal("valid 30-min buckets rejected")
	}

	// Reject negative values.
	if baseSnap([]UsageBucket{{At: b1At, Input: -1.0}}).valid() {
		t.Fatal("negative bucket USD accepted")
	}
	if baseSnap([]UsageBucket{{At: b1At, Input: 1.0, InputTokens: -5}}).valid() {
		t.Fatal("negative bucket tokens accepted")
	}
	// Reject unsorted or duplicate timestamps.
	if baseSnap([]UsageBucket{{At: b2At, Input: 1.0}, {At: b1At, Input: 1.0}}).valid() {
		t.Fatal("unsorted buckets accepted")
	}
	if baseSnap([]UsageBucket{{At: b1At, Input: 1.0}, {At: b1At, Input: 1.0}}).valid() {
		t.Fatal("duplicate bucket timestamps accepted")
	}
	// Reject > maxWindowBuckets.
	tooMany := make([]UsageBucket, maxWindowBuckets+1)
	for i := range tooMany {
		tooMany[i] = UsageBucket{At: b1At + int64(i)*60, Input: 0.001}
	}
	if baseSnap(tooMany).valid() {
		t.Fatal("over-limit bucket array accepted")
	}
	// Reject bucket sum exceeding window USD.
	if baseSnap([]UsageBucket{{At: b1At, Input: 20.0}}).valid() {
		t.Fatal("bucket sum exceeding window USD accepted")
	}
	// Reject bucket outside cycle / future.
	if baseSnap([]UsageBucket{{At: now.Unix() + 3600, Input: 1.0}}).valid() {
		t.Fatal("future bucket accepted")
	}

	// Verify ledger persistence retains buckets while quota JSONL strips buckets.
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	fam := "Bucket-Lab"
	if _, err := manager.handle(AdminRequest{Action: "create", Name: fam, Revision: 0}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.handle(AdminRequest{
		Action: "add", Email: "member@example.invalid", Family: &fam,
		Source: "web", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01"},
		Revision: manager.book.Revision,
	}); err != nil {
		t.Fatal(err)
	}
	service := manager.service
	service.Now = func() time.Time { return now }
	access := grant{group: service.groups[fam], writer: "member@example.invalid"}
	if err := service.save(access, baseSnap(validBuckets), start); err != nil {
		t.Fatal(err)
	}
	rawJSONL, err := readQuotaHistory(service.quotaPath(fam, "member@example.invalid", "Gemini"))
	if err != nil || bytes.Contains(rawJSONL, []byte(`"buckets"`)) {
		t.Fatalf("quota JSONL should not bloat with buckets: err=%v", err)
	}
	// Legacy upload without buckets shortly after should preserve previously persisted buckets.
	later := now.Add(2 * time.Minute)
	legacySnap := baseSnap(nil)
	legacySnap.At = later.UnixMilli()
	legacySnap.Windows[0].Read = later.UnixMilli()
	legacySnap.Windows[0].Last = later.UnixMilli()
	if err := service.save(access, legacySnap, start); err != nil {
		t.Fatal(err)
	}
	rep, err := service.report(service.groups[fam], later)
	if err != nil || len(rep.Pools) != 1 || len(rep.Pools[0].Members[0].buckets) != 2 {
		t.Fatalf("expected persisted buckets to survive legacy upload: %+v", rep)
	}
}

func TestBucketTimelineSynthesisAndGroupAggregation(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	save := func(input AdminRequest) {
		t.Helper()
		input.Revision = manager.book.Revision
		if _, err := manager.handle(input); err != nil {
			t.Fatal(input.Action, err)
		}
	}
	fam := "Ultra-Group"
	save(AdminRequest{Action: "create", Name: fam})
	save(AdminRequest{Action: "add", Email: "bucketed@example.invalid", Family: &fam,
		Source: "web", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01"}})
	save(AdminRequest{Action: "add", Email: "legacy@example.invalid", Family: &fam,
		Source: "web", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01"}})

	now := time.Unix(1800000000, 0)
	// Align cycleStart neatly to 30m boundary for crisp assertions.
	cycleStartSec := (now.Add(-4*24*time.Hour).Unix() / BucketSeconds) * BucketSeconds
	cycleStart := cycleStartSec * 1000
	cycleReset := cycleStart + weekMS
	service := manager.service
	service.Now = func() time.Time { return now }

	// Single upload mid-cycle with 3 bursts separated by long overnight sleep gaps.
	b1 := cycleStartSec + 6*3600  // day 0 +6h
	b2 := cycleStartSec + 30*3600 // day 1 +6h (24h gap -> flat sleep plateau)
	b3 := cycleStartSec + 72*3600 // day 3 (42h gap -> flat sleep plateau)
	used := 30.0
	bucketSnap := Snapshot{
		Basis: Basis,
		At:    now.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{"0123456789abcdef"},
			Read:   now.UnixMilli(),
			Reset:  cycleReset,
			Used:   &used,
			Last:   (b3 + 600) * 1000,
			AtRead: 60.0,
			Buckets: []UsageBucket{
				{At: b1, Input: 5, Output: 10, Cache: 5, InputTokens: 1_000_000, OutputTokens: 500_000, CacheTokens: 10_000_000},
				{At: b2, Input: 5, Output: 10, Cache: 5, InputTokens: 1_000_000, OutputTokens: 500_000, CacheTokens: 10_000_000},
				{At: b3, Input: 5, Output: 10, Cache: 5, InputTokens: 1_000_000, OutputTokens: 500_000, CacheTokens: 10_000_000},
			},
			Amount: Amount{
				Input: 15, Output: 30, Cache: 15,
				InputTokens: 3_000_000, OutputTokens: 1_500_000, CacheTokens: 30_000_000,
			},
		}},
	}
	if !bucketSnap.valid() {
		t.Fatal("bucket snapshot invalid")
	}
	bucketAccess := grant{group: service.groups[fam], writer: "bucketed@example.invalid"}
	if err := service.save(bucketAccess, bucketSnap, cycleStart); err != nil {
		t.Fatal(err)
	}

	// Legacy member without buckets falls back smoothly to samples timeline.
	legacyAccess := grant{group: service.groups[fam], writer: "legacy@example.invalid"}
	legacySnap := Snapshot{
		Basis: Basis,
		At:    now.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{"abcdef0123456789"},
			Read:   now.UnixMilli(),
			Reset:  cycleReset,
			Used:   &used,
			Last:   now.UnixMilli() - 60_000,
			AtRead: 30.0,
			Amount: Amount{Input: 10, Output: 15, Cache: 5},
		}},
	}
	if err := service.save(legacyAccess, legacySnap, cycleStart); err != nil {
		t.Fatal(err)
	}

	host := httptest.NewServer(manager)
	defer host.Close()
	client := Client{base: host.URL, admin: manager.key, view: viewerKey(manager.key)}
	reps, err := client.Reports(t.Context())
	if err != nil || len(reps.Reports) != 1 || len(reps.Reports[0].Pools) != 1 {
		t.Fatalf("unexpected reports: %v", err)
	}
	pool := reps.Reports[0].Pools[0]
	if len(pool.UsageTimeline) < 6 {
		t.Fatalf("expected group usageTimeline synthesized from buckets, got %d points", len(pool.UsageTimeline))
	}

	var bucketedM, legacyM *Member
	for i := range pool.Members {
		switch pool.Members[i].Name {
		case "bucketed@example.invalid":
			bucketedM = &pool.Members[i]
		case "legacy@example.invalid":
			legacyM = &pool.Members[i]
		}
	}
	if bucketedM == nil || legacyM == nil {
		t.Fatal("missing members")
	}
	if bucketedM.TimelineSource != "buckets" {
		t.Fatalf("want timelineSource=buckets, got %q", bucketedM.TimelineSource)
	}
	// Verify anchor at cycleStart=$0, flat plateau hold before b1 ($0), step to $20 at b1+30m,
	// flat plateau hold at $20 before b2, step to $40, flat hold before b3, step to $60, tail hold to now!
	tl := bucketedM.Timeline
	if len(tl) < 7 || tl[0].At != cycleStart || tl[0].USD != 0 {
		t.Fatalf("unexpected bucket timeline start: %+v", tl)
	}
	if tl[1].At != b1*1000 || tl[1].USD != 0 || tl[1].DeltaUSD != 0 {
		t.Fatalf("expected flat $0 plateau up to first bucket start (zero diagonal lead-in), got %+v", tl[1])
	}
	if math.Abs(tl[2].USD-20.0) > 1e-4 || math.Abs(tl[2].DeltaUSD-20.0) > 1e-4 || tl[2].TotalTokens != 11_500_000 {
		t.Fatalf("unexpected first bucket point: %+v", tl[2])
	}
	if tl[3].At != b2*1000 || math.Abs(tl[3].USD-20.0) > 1e-4 || tl[3].DeltaUSD != 0 {
		t.Fatalf("expected flat sleep plateau at $20 before b2, got %+v", tl[3])
	}
	if math.Abs(tl[len(tl)-1].USD-60.0) > 1e-4 || tl[len(tl)-1].TotalTokens != 34_500_000 {
		t.Fatalf("unexpected final bucket point: %+v", tl[len(tl)-1])
	}

	// Legacy member gracefully falls back to samples.
	if legacyM.TimelineSource != "samples" || len(legacyM.Timeline) != 2 {
		t.Fatalf("legacy member fallback failed: source=%q len=%d", legacyM.TimelineSource, len(legacyM.Timeline))
	}

	// /v1/check memberReport must never leak buckets or timeline fields to old strict clients.
	mr, err := service.memberReport(bucketAccess, now, false)
	if err != nil {
		t.Fatal(err)
	}
	rawMR, err := json.Marshal(mr)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{`"buckets"`, `"timeline"`, `"usageTimeline"`, `"quotaLimitX"`, `"quotaLimitPct"`} {
		if bytes.Contains(rawMR, []byte(forbidden)) {
			t.Fatalf("memberReport leaked %s to legacy strict clients: %s", forbidden, string(rawMR))
		}
	}
}

func TestCustomerSoftQuotaLimitsProAndUltra(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	save := func(input AdminRequest) {
		t.Helper()
		input.Revision = manager.book.Revision
		if _, err := manager.handle(input); err != nil {
			t.Fatal(input.Action, err)
		}
	}

	// Group 1: 1x Pro
	pro := "Family-A"
	save(AdminRequest{Action: "create", Name: pro})
	proCap := 1.0
	save(AdminRequest{Action: "capacity", Name: pro, Pool: "Gemini", CapacityX: &proCap})
	limHalf := 0.5
	save(AdminRequest{Action: "add", Email: "p1@example.invalid", Family: &pro, QuotaLimitX: &limHalf,
		Source: "web", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01"}})
	limOne := 1.0
	save(AdminRequest{Action: "add", Email: "p2@example.invalid", Family: &pro, QuotaLimitX: &limOne,
		Source: "web", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01"}})

	// Group 2: 20x Ultra
	ultra := "Ultra-20"
	save(AdminRequest{Action: "create", Name: ultra})
	ultraCap := 20.0
	save(AdminRequest{Action: "capacity", Name: ultra, Pool: "Gemini", CapacityX: &ultraCap})
	lim4x := 4.0
	save(AdminRequest{Action: "add", Email: "u1@example.invalid", Family: &ultra, QuotaLimitX: &lim4x,
		Source: "web", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01"}})
	lim25Pct := 25.0
	save(AdminRequest{Action: "add", Email: "u2@example.invalid", Family: &ultra, QuotaLimitPct: &lim25Pct,
		Source: "web", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01"}})
	exempt := true
	lim2x := 2.0
	save(AdminRequest{Action: "add", Email: "u3@example.invalid", Family: &ultra, ViewOnly: &exempt, QuotaLimitX: &lim2x,
		Source: "web", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01"}})

	// Test set-member-limit validation and mutation.
	badPct := 105.0
	if _, err := manager.handle(AdminRequest{Action: "set-member-limit", Email: "u2@example.invalid", QuotaLimitPct: &badPct, Revision: manager.book.Revision}); err == nil {
		t.Fatal("accepted quotaLimitPct > 100")
	}
	newPct := 30.0
	zero := 0.0
	save(AdminRequest{Action: "set-member-limit", Email: "u2@example.invalid", QuotaLimitX: &zero, QuotaLimitPct: &newPct})

	// Reload from disk to verify persistence in customers.json.
	reloaded, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1800000000, 0)
	reset := now.Add(2 * 24 * time.Hour).UnixMilli()
	start := reset - weekMS
	reloaded.service.Now = func() time.Time { return now }

	// Upload usage in Family-A: pool used=80%, p1=$60 (60% of window -> over 50% limit!), p2=$20 (20% -> under 100% limit).
	proUsed := 80.0
	if err := reloaded.service.save(grant{group: reloaded.service.groups[pro], writer: "p1@example.invalid"}, Snapshot{
		Basis: Basis, At: now.UnixMilli(),
		Windows: []Window{{Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: now.UnixMilli(), Reset: reset, Used: &proUsed, Last: now.UnixMilli(), AtRead: 60, Amount: Amount{Input: 30, Output: 20, Cache: 10}}},
	}, start); err != nil {
		t.Fatal(err)
	}
	if err := reloaded.service.save(grant{group: reloaded.service.groups[pro], writer: "p2@example.invalid"}, Snapshot{
		Basis: Basis, At: now.UnixMilli(),
		Windows: []Window{{Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: now.UnixMilli(), Reset: reset, Used: &proUsed, Last: now.UnixMilli(), AtRead: 20, Amount: Amount{Input: 10, Output: 8, Cache: 2}}},
	}, start); err != nil {
		t.Fatal(err)
	}

	// Upload usage in Ultra-20: pool used=40%, u1=$250 (25% of window -> over 4x/20% limit!), u2=$150 (15% -> 50% of 30% limit).
	ultraUsed := 40.0
	if err := reloaded.service.save(grant{group: reloaded.service.groups[ultra], writer: "u1@example.invalid"}, Snapshot{
		Basis: Basis, At: now.UnixMilli(),
		Windows: []Window{{Pool: "Gemini", Codes: []string{"3333333333333333"}, Read: now.UnixMilli(), Reset: reset, Used: &ultraUsed, Last: now.UnixMilli(), AtRead: 250, Amount: Amount{Input: 100, Output: 100, Cache: 50}}},
	}, start); err != nil {
		t.Fatal(err)
	}
	if err := reloaded.service.save(grant{group: reloaded.service.groups[ultra], writer: "u2@example.invalid"}, Snapshot{
		Basis: Basis, At: now.UnixMilli(),
		Windows: []Window{{Pool: "Gemini", Codes: []string{"4444444444444444"}, Read: now.UnixMilli(), Reset: reset, Used: &ultraUsed, Last: now.UnixMilli(), AtRead: 150, Amount: Amount{Input: 60, Output: 60, Cache: 30}}},
	}, start); err != nil {
		t.Fatal(err)
	}

	host := httptest.NewServer(reloaded)
	defer host.Close()
	client := Client{base: host.URL, admin: reloaded.key, view: viewerKey(reloaded.key)}
	reps, err := client.Reports(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Member{}
	for _, r := range reps.Reports {
		for _, p := range r.Pools {
			for _, m := range p.Members {
				byName[m.Name] = m
			}
		}
	}

	p1 := byName["p1@example.invalid"]
	if p1.QuotaLimitX != 0.5 || math.Abs(p1.QuotaLimitPct-50) > 0.01 || !p1.OverQuotaLimit || p1.QuotaLimitUsedPct == nil || math.Abs(*p1.QuotaLimitUsedPct-120) > 0.5 {
		t.Fatalf("pro p1 soft limit mismatch: %+v", p1)
	}
	p2 := byName["p2@example.invalid"]
	if p2.QuotaLimitX != 1.0 || math.Abs(p2.QuotaLimitPct-100) > 0.01 || p2.OverQuotaLimit || p2.QuotaLimitUsedPct == nil || math.Abs(*p2.QuotaLimitUsedPct-20) > 0.5 {
		t.Fatalf("pro p2 soft limit mismatch: %+v", p2)
	}
	u1 := byName["u1@example.invalid"]
	if u1.QuotaLimitX != 4.0 || math.Abs(u1.QuotaLimitPct-20) > 0.01 || !u1.OverQuotaLimit || u1.QuotaLimitUsedPct == nil || math.Abs(*u1.QuotaLimitUsedPct-125) > 0.5 {
		t.Fatalf("ultra u1 soft limit mismatch: %+v", u1)
	}
	u2 := byName["u2@example.invalid"]
	if u2.QuotaLimitX != 0 || math.Abs(u2.QuotaLimitPct-30) > 0.01 || u2.OverQuotaLimit || u2.QuotaLimitUsedPct == nil || math.Abs(*u2.QuotaLimitUsedPct-50) > 0.5 {
		t.Fatalf("ultra u2 soft limit mismatch: %+v", u2)
	}
	u3 := byName["u3@example.invalid"]
	if u3.QuotaLimitX != 2.0 || math.Abs(u3.QuotaLimitPct-10) > 0.01 {
		t.Fatalf("ultra exempt u3 soft limit should resolve pct=10: %+v", u3)
	}
}
