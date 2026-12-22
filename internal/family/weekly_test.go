package family

import (
	"encoding/json"
	"math"
	"net/http/httptest"
	"testing"
	"time"
)

func TestFamilyRetainsConfirmedSnapshots(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	reset := now.Add(time.Hour)
	var people group
	if err := decode([]byte(`{"members":[{"name":"one"}]}`), &people); err != nil {
		t.Fatal(err)
	}
	book := ledger{Current: newPeriod(reset.UnixMilli())}
	accept := func(snap Snapshot) Pool {
		t.Helper()
		if !snap.valid() {
			t.Fatal("invalid snapshot")
		}
		book.accept(digest("one"), snap.At, snap.Windows[0])
		data, err := json.Marshal(book)
		book = ledger{}
		if err != nil || decode(data, &book) != nil {
			t.Fatal("ledger restart")
		}
		return book.report("Gemini", &people, snap.At)
	}
	first := weekly(now, reset, 30, 9)
	first.Windows[0].Amount = Amount{Input: 3, Output: 5, Cache: 1}
	if pool := accept(first); pool.Estimate != 30 {
		t.Fatal("missing initial estimate")
	}
	withExempt := group{Members: []memberSpec{{Name: "one"}, {Name: "two", ViewOnly: true}}}
	if pool := book.report("Gemini", &withExempt, first.At); pool.Estimate != 0 || pool.Reason != "coverage" ||
		pool.Used == nil || *pool.Used != 30 || pool.Total.USD() != 9 {
		t.Fatal("unreported usage must preclude extrapolation without hiding measured quota")
	}
	for index, dollars := range []float64{6, 0, 6, 9, 11} {
		next := weekly(now.Add(time.Duration(index+1)*time.Minute), reset, 31, dollars)
		pool := accept(next)
		if pool.Total.USD() != max(9, dollars) || !pool.Total.Incomplete || !pool.Total.Retained || pool.Reason != "coverage" || pool.Estimate != 0 {
			t.Fatalf("retention %+v", pool)
		}
		if dollars < 9 && (pool.Total.Input != 3 || pool.Total.Output != 5 || pool.Total.Cache != 1) {
			t.Fatal("combined unrelated component maxima")
		}
	}
	for index, amount := range []float64{0, 4, 12, 1} {
		current := weekly(reset.Add(time.Duration(index+1)*time.Minute), reset.Add(Week), 10, 2)
		current.Windows[0].Previous = []Closed{{Start: reset.Add(-Week).UnixMilli(), End: reset.UnixMilli(), Amount: Amount{Input: amount}}}
		pool := accept(current)
		want := 11.0
		if index >= 2 {
			want = 12
		}
		if pool.Total.USD() != 2 || pool.Total.Retained || len(pool.History) != 1 || pool.History[0].USD() != want ||
			!pool.History[0].Incomplete || !pool.History[0].Retained {
			t.Fatalf("archive or rollover %+v", pool)
		}
	}
}

func TestFamilyClearsRetentionAfterCompleteRescan(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	reset := now.Add(time.Hour)
	people := group{Members: []memberSpec{{Name: "one"}}}
	book := ledger{Current: newPeriod(reset.UnixMilli())}
	writer := digest("one")
	confirmed := weekly(now, reset, 40, 9)
	confirmed.Windows[0].Amount = Amount{Input: 3, Output: 5, Cache: 1}
	book.accept(writer, confirmed.At, confirmed.Windows[0])

	lower := weekly(now.Add(time.Minute), reset, 41, 6)
	book.accept(writer, lower.At, lower.Windows[0])
	if pool := book.report("Gemini", &people, lower.At); !pool.Total.Retained {
		t.Fatalf("lower snapshot replaced the confirmed usage: %+v", pool)
	}

	rescan := weekly(now.Add(2*time.Minute), reset, 41, 9)
	rescan.Windows[0].Last = confirmed.Windows[0].Last
	rescan.Windows[0].Amount = confirmed.Windows[0].Amount
	rescan.Windows[0].Unpriced = 1
	book.accept(writer, rescan.At, rescan.Windows[0])
	if pool := book.report("Gemini", &people, rescan.At); !pool.Total.Retained {
		t.Fatalf("unpriced snapshot cleared retained usage: %+v", pool)
	}

	rescan.At += time.Minute.Milliseconds()
	rescan.Windows[0].Read = rescan.At
	rescan.Windows[0].Unpriced = 0
	book.accept(writer, rescan.At, rescan.Windows[0])
	pool := book.report("Gemini", &people, rescan.At)
	if pool.Coverage != "complete" || pool.Total.Retained || pool.Total.USD() != 9 || pool.Estimate <= 0 {
		t.Fatalf("complete rescan failed to restore coverage and the estimate: %+v", pool)
	}
}

func TestFamilyWeeklyTransitions(t *testing.T) {
	dir := t.TempDir()
	first, second, view := temporaryToken(), temporaryToken(), temporaryToken()
	config := []byte(`[{"name":"home","viewers":["` + digest(view) + `"],"members":[{"name":"one"},{"name":"two"}]}]`)
	testWriters(t, config, dir, map[string]string{personID("home", "one"): first, personID("home", "two"): second})
	var srv *httptest.Server
	restart := func() {
		if srv != nil {
			srv.Close()
		}
		handler, err := NewServer(config, dir)
		if err != nil {
			t.Fatal(err)
		}
		srv = httptest.NewServer(handler)
		t.Cleanup(srv.Close)
	}
	restart()
	send := func(key string, snap Snapshot) {
		t.Helper()
		if err := (Client{base: srv.URL, upload: key}).Upload(t.Context(), snap); err != nil {
			t.Fatal(err)
		}
	}
	get := func() Pool {
		t.Helper()
		report, err := (Client{base: srv.URL, view: view}).Report(t.Context())
		if err != nil || len(report.Pools) != 1 {
			t.Fatalf("missing report %v", err)
		}
		return report.Pools[0]
	}
	reset := time.Now().Truncate(time.Millisecond).Add(-36 * time.Minute)
	next := reset.Add(Week)
	for index, key := range []string{first, second} {
		send(key, weekly(reset.Add(-time.Minute), reset, 95, float64(index+1)))
	}
	if pool := get(); pool.Reason != "expired" || len(pool.History) != 1 || pool.History[0].USD() != 3 {
		t.Fatalf("expired %+v", pool)
	}
	for index, key := range []string{first, second} {
		snap := weekly(reset.Add(2*time.Minute), next, 65, float64(index+3))
		snap.Windows[0].Previous = []Closed{{Start: reset.Add(-Week).UnixMilli(), End: reset.UnixMilli(), Amount: Amount{Input: float64(index + 2)}}}
		send(key, snap)
		send(key, snap)
	}
	if pool := get(); pool.Total.USD() != 7 || len(pool.History) != 1 || pool.History[0].USD() != 5 || pool.History[0].Incomplete {
		t.Fatalf("weekly %+v", pool)
	}
	send(first, weekly(reset.Add(3*time.Minute), next, 62, 3))
	send(second, weekly(reset.Add(4*time.Minute), next, 12, 4))
	if pool := get(); pool.Reason != "recovered" || pool.Total.USD() != 7 || pool.Estimate <= 0 || pool.EstimateBasis != EstimateBasisLiveAtRead || pool.EstimateBias != EstimateBiasHigh || len(pool.History) != 1 {
		t.Fatalf("unconfirmed drop %+v", pool)
	}
	send(second, weekly(reset.Add(6*time.Minute), next, 68, 4))
	send(first, weekly(reset.Add(5*time.Minute), next, 66, 3))
	if pool := get(); pool.Total.USD() != 7 || len(pool.History) != 1 || pool.Reason == "boundary" {
		t.Fatalf("noise %+v", pool)
	}
	early := reset.Add(12 * time.Minute)
	changed := early.Add(Week)
	after := func(index int) Snapshot {
		snap := weekly(early.Add(time.Duration(2+index)*time.Minute), changed, float64(18+2*index), float64(2-index))
		snap.Windows[0].Previous = []Closed{{Start: reset.UnixMilli(), End: early.UnixMilli(), Amount: Amount{Input: float64(5 + index)}}}
		snap.Windows[0].Last = early.UnixMilli()
		snap.At = early.Add(5 * time.Minute).UnixMilli()
		return snap
	}
	send(first, after(0))
	send(first, after(0))
	restart()
	if pool := get(); pool.Reason != "boundary" || len(pool.History) != 1 {
		t.Fatalf("premature transition %+v", pool)
	}
	send(second, after(1))
	send(second, weekly(early.Add(-time.Minute), next, 70, 900))
	send(first, after(0))
	restart()
	pool := get()
	if pool.Start != early.UnixMilli() || pool.Total.USD() != 3 || pool.Estimate != 15 || len(pool.History) != 2 ||
		pool.History[0].End != early.UnixMilli() || pool.History[0].USD() != 11 || pool.History[0].Incomplete || pool.History[1].USD() != 5 {
		t.Fatalf("early reset, late upload or restart %+v", pool)
	}
	t.Log("normal close $5, early close $11, shared $3 at 20% = $15 after replay and restart")
}

func TestFamilyCommonCutoff(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	end := now.Add(time.Hour)
	var people group
	if err := decode([]byte(`{"members":[{"name":"one"},{"name":"two"}]}`), &people); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, reason string
		change       func(*Snapshot, *Snapshot)
		estimate     float64
	}{
		{"aligned", "", func(one, two *Snapshot) {}, 10},
		{"postRead", "", func(one, two *Snapshot) { two.Windows[0].Input = 90; two.Windows[0].Last = two.At }, 10},
		{"differentCutoffs", "cutoff", func(one, two *Snapshot) { one.At = one.Windows[0].Read }, 0},
		{"conflicting", "conflict", func(one, two *Snapshot) { one.Windows[0].Read = two.Windows[0].Read }, 0},
		{"backwards", "recovered", func(one, two *Snapshot) { *one.Windows[0].Used = 81 }, 0},
		{"unknownPrice", "unpriced", func(one, two *Snapshot) { one.Windows[0].Unpriced++ }, 0},
		{"incomplete", "coverage", func(one, two *Snapshot) { two.Windows[0].Incomplete = true }, 0},
		{"stale", "stale", func(one, two *Snapshot) {
			for _, snap := range []*Snapshot{one, two} {
				snap.Windows[0].Read -= 3600000
				snap.Windows[0].Last -= 3600000
			}
		}, 0},
		{"zero", "low", func(one, two *Snapshot) { *one.Windows[0].Used = 0; *two.Windows[0].Used = 0 }, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			one, two := weekly(now.Add(-2*time.Minute), end, 55, 4), weekly(now.Add(-time.Minute), end, 60, 2)
			one.At, two.At = now.UnixMilli(), now.UnixMilli()
			test.change(&one, &two)
			book := ledger{Current: newPeriod(end.UnixMilli())}
			for index, snap := range []Snapshot{one, two} {
				if !snap.valid() {
					t.Fatal("invalid fixture")
				}
				book.accept(digest(people.Members[index].Name), snap.At, snap.Windows[0])
			}
			pool := book.report("Gemini", &people, now.UnixMilli())
			if pool.Reason != test.reason || pool.Estimate != test.estimate {
				t.Fatalf("wrong estimate %+v", pool)
			}
		})
	}
}

func TestFamilyRetainsFourClosedWeeks(t *testing.T) {
	now := time.Now()
	book := ledger{Current: newPeriod(now.Add(Week).UnixMilli())}
	for index := range 7 {
		start := now.Add(time.Duration(index) * Week)
		snap := weekly(start, start.Add(Week), 10, float64(index))
		book.accept("one", snap.At, snap.Windows[0])
	}
	if len(book.History) != 4 || book.History[3].Start != now.Add(2*Week).UnixMilli() {
		t.Fatal("retention")
	}
}

func TestFamilyResetEvidence(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	reset := now.Add(2 * time.Hour)
	shifted := now.Add(time.Minute + Week)
	book := ledger{Current: newPeriod(reset.UnixMilli())}
	send := func(minute int, end time.Time, share float64) {
		stamp := now.Add(time.Duration(minute) * time.Minute)
		snap := weekly(stamp, end, share, 2)
		book.accept("one", snap.At, snap.Windows[0])
	}
	send(0, reset, 70)
	send(2, shifted, 10)
	send(2, shifted, 10)
	send(3, reset, 71)
	send(2, shifted, 10)
	if book.Pending != nil || len(book.History) != 0 {
		t.Fatal("single shifted reading or replay reset the pool")
	}
	send(4, reset, 10)
	send(10, reset, 11)
	send(20, reset, 75)
	pool := book.report("Claude", &group{}, now.Add(20*time.Minute).UnixMilli())
	if pool.Reason != "recovered" || pool.Start != reset.Add(-Week).UnixMilli() || len(pool.History) != 0 {
		t.Fatal("fixed deadline refill lost uncertainty")
	}
	early := now.Add(22*time.Minute + Week)
	send(23, early, 6)
	send(25, early, 8)
	send(27, early, 9)
	if len(book.History) != 0 {
		t.Fatal("cut without independent confirmation")
	}
	send(29, early, 10)
	send(30, reset, 76)
	if len(book.History) != 1 || book.History[0].Uncertain || book.Current.Reset != early.UnixMilli() {
		t.Fatal("wrong or duplicated reset")
	}
}

func TestFamilySameDeadline(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	reset := now.Add(time.Hour)
	var people group
	if err := decode([]byte(`{"members":[{"name":"one"},{"name":"two"}]}`), &people); err != nil {
		t.Fatal(err)
	}
	book := ledger{Current: newPeriod(reset.UnixMilli())}
	send := func(minute int, end time.Time, used, total float64) {
		for index, name := range []string{"one", "two"} {
			snap := weekly(now.Add(time.Duration(minute)*time.Minute), end, used, total*[]float64{.6, .4}[index])
			book.accept(digest(name), snap.At, snap.Windows[0])
		}
	}
	send(0, reset, 80, 80)
	send(1, reset, 0, 80)
	data, err := json.Marshal(book)
	if err != nil {
		t.Fatal(err)
	}
	book = ledger{}
	if err := decode(data, &book); err != nil {
		t.Fatal(err)
	}
	send(2, reset, 20, 100)
	send(2, reset, 20, 100)
	send(1, reset, 0, 80)
	check := func(total float64, share float64) {
		t.Helper()
		pool := book.report("Claude", &people, now.Add(15*time.Minute).UnixMilli())
		if pool.Reason != "recovered" || pool.Total.USD() != total || pool.Used == nil || *pool.Used != share ||
			len(pool.History) != 0 || pool.Estimate != 0 || len(pool.Members) != 2 || pool.Members[0].USD() != total*.6 {
			t.Fatalf("recovery %+v", pool)
		}
	}
	check(100, 20)
	send(3, reset, 15, 100)
	send(4, reset, 30, 120)
	send(5, reset, 10, 120)
	send(6, reset, 15, 130)
	check(130, 15)
	send(7, reset.Add(time.Minute), 16, 131)
	send(8, reset.Add(-time.Minute), 17, 132)
	send(9, reset, 18, 135)
	check(135, 18)
	t.Log("80% -> 0% -> 20% = $100 ($60 + $40), partial recoveries $130, clock corrections $135, no rollover or estimate")
}

func TestFamilyFreshnessFollowsSyncInterval(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	reset := now.Add(time.Hour)
	var people group
	if err := decode([]byte(`{"members":[{"name":"one"}]}`), &people); err != nil {
		t.Fatal(err)
	}
	book := ledger{Current: newPeriod(reset.UnixMilli())}
	snap := weekly(now.Add(-55*time.Minute), reset, 60, 5)
	book.accept(digest("one"), snap.At, snap.Windows[0])
	if pool := book.reportWithFresh("Gemini", &people, now.UnixMilli(), freshWindow(60)); pool.Reason != "stale" || pool.Members[0].Coverage != "stale" {
		t.Fatalf("short interval did not mark stale: %+v", pool)
	}
	if pool := book.reportWithFresh("Gemini", &people, now.UnixMilli(), freshWindow(3600)); pool.Reason == "stale" || pool.Members[0].Coverage == "stale" || pool.Estimate == 0 {
		t.Fatalf("long interval marked stale: %+v", pool)
	}
}

func TestFamilyBucketLevelMonotonicMergePreservesDeletedSession(t *testing.T) {
	now := time.Now().Truncate(time.Hour)
	reset := now.Add(48 * time.Hour)
	people := group{Members: []memberSpec{{Name: "owner"}}}
	book := ledger{Current: newPeriod(reset.UnixMilli())}
	writer := digest("owner")

	b1At := now.Add(-3 * time.Hour).Unix()
	b2At := now.Add(-2 * time.Hour).Unix()
	b3At := now.Add(-30 * time.Minute).Unix()
	b1At -= b1At % BucketSeconds
	b2At -= b2At % BucketSeconds
	b3At -= b3At % BucketSeconds

	// 1. Initial upload: $332.64 = b1 ($3.23) + b2 ($329.41).
	snap1 := weekly(now.Add(-time.Hour), reset, 15, 332.64)
	snap1.Windows[0].Amount = Amount{
		Input: 101.00, Output: 202.00, Cache: 29.64,
		InputTokens: 1_100_000, OutputTokens: 2_100_000, CacheTokens: 5_500_000,
	}
	snap1.Windows[0].AtRead = 332.64
	snap1.Windows[0].Buckets = []UsageBucket{
		{At: b1At, Input: 1.00, Output: 2.00, Cache: 0.23, InputTokens: 100_000, OutputTokens: 100_000, CacheTokens: 500_000},
		{At: b2At, Input: 100.00, Output: 200.00, Cache: 29.41, InputTokens: 1_000_000, OutputTokens: 2_000_000, CacheTokens: 5_000_000},
	}
	if !snap1.valid() {
		t.Fatal("snap1 invalid")
	}
	book.accept(writer, snap1.At, snap1.Windows[0])

	// 2. Deleted b1 ($3.23) + new spend in b3 ($3.57) => client sends $332.98 (> $332.64!).
	// Bucket-level monotonic merge MUST preserve exact $3.23 => $336.21 (NOT $332.98!).
	snap2 := weekly(now.Add(-20*time.Minute), reset, 16, 332.98)
	snap2.Windows[0].Amount = Amount{
		Input: 101.07, Output: 202.00, Cache: 29.91,
		InputTokens: 1_150_000, OutputTokens: 2_120_000, CacheTokens: 5_200_000,
	}
	snap2.Windows[0].AtRead = 332.98
	snap2.Windows[0].Buckets = []UsageBucket{
		{At: b2At, Input: 100.00, Output: 200.00, Cache: 29.41, InputTokens: 1_000_000, OutputTokens: 2_000_000, CacheTokens: 5_000_000},
		{At: b3At, Input: 1.07, Output: 2.00, Cache: 0.50, InputTokens: 150_000, OutputTokens: 120_000, CacheTokens: 200_000},
	}
	if !snap2.valid() {
		t.Fatal("snap2 invalid")
	}
	book.accept(writer, snap2.At, snap2.Windows[0])

	pool2 := book.report("Gemini", &people, snap2.At)
	if math.Abs(pool2.Total.USD()-336.21) > 1e-6 {
		t.Fatalf("bucket merge lost deleted spend: got $%.4f, want $336.2100", pool2.Total.USD())
	}
	if !pool2.Total.Retained || !pool2.Total.Incomplete {
		t.Fatalf("expected Retained=true while holding deleted bucket, got %+v", pool2.Total)
	}
	if math.Abs(pool2.AtRead-336.21) > 1e-6 {
		t.Fatalf("expected AtRead=$336.21, got %.4f", pool2.AtRead)
	}
	if len(book.Current.Entries[writer].Buckets) != 3 {
		t.Fatalf("expected 3 merged buckets, got %d", len(book.Current.Entries[writer].Buckets))
	}

	// 3. Subsequent upload still missing b1 with +$1.00 in b3 => $337.21 (zero double counting!).
	snap3 := weekly(now.Add(-10*time.Minute), reset, 16.5, 333.98)
	snap3.Windows[0].Amount = Amount{
		Input: 101.07, Output: 203.00, Cache: 29.91,
		InputTokens: 1_150_000, OutputTokens: 2_200_000, CacheTokens: 5_200_000,
	}
	snap3.Windows[0].AtRead = 333.98
	snap3.Windows[0].Buckets = []UsageBucket{
		{At: b2At, Input: 100.00, Output: 200.00, Cache: 29.41, InputTokens: 1_000_000, OutputTokens: 2_000_000, CacheTokens: 5_000_000},
		{At: b3At, Input: 1.07, Output: 3.00, Cache: 0.50, InputTokens: 150_000, OutputTokens: 200_000, CacheTokens: 200_000},
	}
	book.accept(writer, snap3.At, snap3.Windows[0])

	pool3 := book.report("Gemini", &people, snap3.At)
	if math.Abs(pool3.Total.USD()-337.21) > 1e-6 {
		t.Fatalf("subsequent upload double-counted or lost spend: got $%.4f, want $337.2100", pool3.Total.USD())
	}
	if !pool3.Total.Retained {
		t.Fatalf("expected Retained=true while deleted bucket b1 is still held by server")
	}
}

func TestFamilyRecoveredDoesNotTrapRetainedPermanently(t *testing.T) {
	now := time.Now().Truncate(time.Hour)
	reset := now.Add(48 * time.Hour)
	people := group{Members: []memberSpec{{Name: "owner"}}}
	book := ledger{Current: newPeriod(reset.UnixMilli())}
	writer := digest("owner")

	b1At := now.Add(-3 * time.Hour).Unix()
	b2At := now.Add(-1 * time.Hour).Unix()
	b1At -= b1At % BucketSeconds
	b2At -= b2At % BucketSeconds

	// 1. Initial upload with quota=20%, spend=$100 in b1.
	snap1 := weekly(now.Add(-2*time.Hour), reset, 20, 100)
	snap1.Windows[0].Buckets = []UsageBucket{{At: b1At, Input: 100}}
	book.accept(writer, snap1.At, snap1.Windows[0])

	// 2. Temporary dip in spend ($90) + quota recovers to 15% => Retained=true, Recovered=true.
	snap2 := weekly(now.Add(-90*time.Minute), reset, 15, 90)
	snap2.Windows[0].Recovered = true
	snap2.Windows[0].Buckets = []UsageBucket{{At: b1At, Input: 90}}
	book.accept(writer, snap2.At, snap2.Windows[0])
	if pool := book.report("Gemini", &people, snap2.At); !pool.Total.Retained || pool.Reason != "recovered" {
		t.Fatalf("expected Retained=true and Reason=recovered after dip, got %+v", pool)
	}

	// 3. Complete upload arrives with intact b1 ($100) + new b2 ($20) while Recovered=true.
	// Recovered must NOT trap Retained=true permanently!
	snap3 := weekly(now.Add(-30*time.Minute), reset, 16, 120)
	snap3.Windows[0].Recovered = true
	snap3.Windows[0].Buckets = []UsageBucket{
		{At: b1At, Input: 100},
		{At: b2At, Input: 20},
	}
	book.accept(writer, snap3.At, snap3.Windows[0])
	pool3 := book.report("Gemini", &people, snap3.At)
	if pool3.Total.Retained || pool3.Total.Incomplete || pool3.Coverage != "complete" {
		t.Fatalf("Recovered permanently trapped Retained/Coverage: retained=%v incomplete=%v coverage=%q reasons=%v",
			pool3.Total.Retained, pool3.Total.Incomplete, pool3.Coverage, pool3.Members[0].Reasons)
	}
	if pool3.Reason != "recovered" || math.Abs(pool3.Total.USD()-120) > 1e-6 {
		t.Fatalf("unexpected pool state after clearing retained: %+v", pool3)
	}
}
