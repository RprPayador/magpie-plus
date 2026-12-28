package provider

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalAgyForceRefreshHonorsCooldownAndReusesDiskQuotas(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ForgetKeptCardsForTest()
	ResetAgyRefreshCoordinatorForTest()
	t.Cleanup(func() {
		ForgetKeptCardsForTest()
		ResetAgyRefreshCoordinatorForTest()
	})

	baseNow := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)
	readAt := baseNow.Add(-45 * time.Second)
	resetAt := baseNow.Add(5 * 24 * time.Hour)

	const user = "Owner@Example.COM"
	ok := RecordAgyLiveQuota(user, []QuotaWindow{
		{Pool: "Gemini", Name: "5 hours", Span: 5 * time.Hour, Used: 12, ResetsAt: &resetAt, Aside: true},
		{Pool: "Gemini", Name: "7 days", Span: 7 * 24 * time.Hour, Used: 34, ResetsAt: &resetAt, Aside: true},
	}, readAt)
	if !ok {
		t.Fatal("RecordAgyLiveQuota returned false")
	}

	// Clear in-memory caches so readLocalAgyUsage must load the fresh reading from quotas.json.
	ResetAgyRefreshCoordinatorForTest()

	var runs atomic.Int32
	stubLocalAgyUsage(t, "/fake/agy", func(ctx context.Context, bin string) ([]byte, error) {
		runs.Add(1)
		return []byte(realAgyUsageTSV), nil
	}, func() time.Time { return baseNow })

	app, _ := googleAppOf("antigravity")
	g := googleAccount{app: app, user: " " + user + " ", localAgy: true}

	q := g.quota(Asked(t.Context()), "")
	if q.Error != "" || len(q.Windows) != 2 {
		t.Fatalf("unexpected quota: %+v", q)
	}
	if runs.Load() != 0 {
		t.Fatalf("expected 0 agy usage runs when quotas.json has fresh reading, got %d", runs.Load())
	}
	if q.ReadAt == nil || !q.ReadAt.Equal(readAt) {
		t.Fatalf("ReadAt = %v, want %v", q.ReadAt, readAt)
	}
	if q.AsOf == nil || !q.AsOf.Equal(readAt) {
		t.Fatalf("AsOf = %v, want %v", q.AsOf, readAt)
	}
	if q.Windows[1].Used != 34 {
		t.Fatalf("Windows[1].Used = %v, want 34", q.Windows[1].Used)
	}

	agyAuto.Lock()
	tried := agyAuto.tried["owner@example.com"]
	agyAuto.Unlock()
	if !tried.Equal(readAt) {
		t.Fatalf("agyAuto.tried = %v, want %v", tried, readAt)
	}
}

func TestLocalAgySingleflightDeduplicatesConcurrentCallers(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ForgetKeptCardsForTest()
	ResetAgyRefreshCoordinatorForTest()
	t.Cleanup(func() {
		ForgetKeptCardsForTest()
		ResetAgyRefreshCoordinatorForTest()
	})

	curNow := time.Date(2026, 12, 20, 17, 0, 0, 0, time.UTC)
	var runs atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})

	stubLocalAgyUsage(t, "/fake/agy", func(ctx context.Context, bin string) ([]byte, error) {
		runs.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		return []byte(realAgyUsageTSV), nil
	}, func() time.Time { return curNow })

	app, _ := googleAppOf("antigravity")
	variants := []string{
		"owner@example.com",
		"Owner@Example.com",
		" OWNER@EXAMPLE.COM ",
	}

	const n = 12
	results := make([]SubscriptionQuota, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			g := googleAccount{app: app, user: variants[i%len(variants)], localAgy: true}
			ctx := t.Context()
			if i%2 == 0 {
				ctx = Asked(ctx)
			}
			results[i] = g.quota(ctx, "")
		}(i)
	}

	<-started
	time.Sleep(25 * time.Millisecond)
	close(release)
	wg.Wait()

	if got := runs.Load(); got != 1 {
		t.Fatalf("singleflight failed: agy usage ran %d times, want 1", got)
	}
	for i, q := range results {
		if q.Error != "" || len(q.Windows) != 4 {
			t.Fatalf("caller %d got unexpected quota: %+v", i, q)
		}
		if q.ReadAt == nil || !q.ReadAt.Equal(curNow) {
			t.Fatalf("caller %d ReadAt = %v, want %v", i, q.ReadAt, curNow)
		}
	}
}

func TestQuotasJSONFileLockAndMonotonicRecordAgyLiveQuota(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ForgetKeptCardsForTest()
	ResetAgyRefreshCoordinatorForTest()
	t.Cleanup(func() {
		ForgetKeptCardsForTest()
		ResetAgyRefreshCoordinatorForTest()
	})

	const user = "locktest@example.invalid"
	now := time.Now().Truncate(time.Second)
	reset := now.Add(7 * 24 * time.Hour)

	newestAt := now.Add(-10 * time.Second)
	olderAt := now.Add(-2 * time.Minute)

	if !RecordAgyLiveQuota(user, []QuotaWindow{
		{Pool: "Gemini", Name: "7 days", Span: 7 * 24 * time.Hour, Used: 55, ResetsAt: &reset, Aside: true},
	}, newestAt) {
		t.Fatal("initial RecordAgyLiveQuota failed")
	}

	// Verify lock file was created alongside quotas.json.
	if _, err := os.Stat(lastQuotasPath() + ".lock"); err != nil {
		t.Fatalf("expected quotas.json.lock to exist: %v", err)
	}

	// Older ReadAt must NOT roll back newer persisted reading.
	if RecordAgyLiveQuota(user, []QuotaWindow{
		{Pool: "Gemini", Name: "7 days", Span: 7 * 24 * time.Hour, Used: 10, ResetsAt: &reset, Aside: true},
	}, olderAt) {
		t.Fatal("stale RecordAgyLiveQuota unexpectedly overwrote newer reading")
	}

	// Concurrent writers and readers must keep quotas.json valid and monotonic.
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				at := newestAt.Add(time.Duration(i) * time.Millisecond)
				if id%2 == 0 {
					RecordAgyLiveQuota(user, []QuotaWindow{
						{Pool: "Gemini", Name: "7 days", Span: 7 * 24 * time.Hour, Used: float64(55 + i), ResetsAt: &reset, Aside: true},
					}, at)
				} else {
					_ = CachedAgyCards(user, now.Add(time.Minute))
				}
			}
		}(g)
	}
	wg.Wait()

	raw, err := os.ReadFile(lastQuotasPath())
	if err != nil {
		t.Fatalf("read quotas.json: %v", err)
	}
	var parsed map[string]lastQuota
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("quotas.json corrupted after concurrent writes: %v", err)
	}
	cards := CachedAgyCards(user, now.Add(time.Minute))
	if len(cards) != 1 || cards[0].Windows[0].Used < 55 {
		t.Fatalf("unexpected final card: %+v", cards)
	}
}
