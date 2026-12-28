package family

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func seedOwnerCredentials(t *testing.T, homesDir, owner string) {
	t.Helper()
	credDir := filepath.Join(homesDir, OwnerHomeKey(owner), ".gemini", "antigravity-cli")
	if err := os.MkdirAll(credDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(credDir, "antigravity-oauth-token"), []byte("opaque-token"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestQuotaSnapshotAdvancesVPSCooldownAndPersistsHashedOwnerLastRun(t *testing.T) {
	dir := t.TempDir()
	homesDir := t.TempDir()
	const owner = "Owner-Alpha@Example.com"
	seedOwnerCredentials(t, homesDir, owner)

	curNow := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}

	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetNow(nowFn)

	strPtr := func(s string) *string { return &s }
	if _, err := manager.handle(AdminRequest{Action: "create", Name: "Fam-Alpha", OwnerEmail: strPtr(owner)}); err != nil {
		t.Fatal(err)
	}

	var runCalls atomic.Int32
	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:    "/fake/agy",
		HomesDir:  homesDir,
		Now:       nowFn,
		MinJitter: 0,
		MaxJitter: 0,
		Sleep:     func(context.Context, time.Duration) error { return nil },
		RunAgy: func(ctx context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error) {
			runCalls.Add(1)
			return []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.8,"reset_time":"2026-12-27T00:00:00Z"}]}]}}}`), nil
		},
	}, nil)
	manager.SetVPSRefresher(refresher)

	// Upload an official agy-live quota-snapshot via POST /v1/admin.
	used := 24.5
	snapReadMS := curNow.Add(-10 * time.Second).UnixMilli()
	if _, err := manager.handle(AdminRequest{
		Action: "quota-snapshot",
		QuotaSnapshots: []QuotaSnapshot{{
			Family: "Fam-Alpha",
			Pool:   "Gemini",
			Used:   &used,
			Reset:  curNow.Add(5 * 24 * time.Hour).UnixMilli(),
			Read:   snapReadMS,
			Source: "agy-live",
		}},
	}); err != nil {
		t.Fatalf("quota-snapshot failed: %v", err)
	}

	// Verify quota_refresh.json stores hashed ownerLastRun with zero plaintext PII.
	rawState, err := os.ReadFile(quotaRefreshPath(dir))
	if err != nil {
		t.Fatalf("read quota_refresh.json: %v", err)
	}
	if strings.Contains(strings.ToLower(string(rawState)), strings.ToLower(owner)) {
		t.Fatalf("quota_refresh.json leaked plaintext owner email: %s", string(rawState))
	}
	var persisted quotaRefreshState
	if err := json.Unmarshal(rawState, &persisted); err != nil {
		t.Fatalf("unmarshal quota_refresh.json: %v", err)
	}
	ownerHash := OwnerHomeKey(owner)
	if persisted.OwnerLastRun[ownerHash] != snapReadMS {
		t.Fatalf("ownerLastRun[%s] = %d, want %d", ownerHash, persisted.OwnerLastRun[ownerHash], snapReadMS)
	}

	// Immediate request-refresh must hit cooldown and NOT spawn VPS subprocess.
	if _, err := manager.handle(AdminRequest{Action: "request-refresh"}); err != nil {
		t.Fatalf("request-refresh failed: %v", err)
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if runCalls.Load() != 0 {
		t.Fatalf("request-refresh after agy-live quota-snapshot spawned VPS agy %d times, want 0", runCalls.Load())
	}

	// Immediate POST /v1/agent/refresh must return 429 cooldown_active and NOT spawn VPS subprocess.
	adminKey := manager.key
	reqBody, _ := json.Marshal(map[string]any{"family": "Fam-Alpha"})
	req := httptest.NewRequest(http.MethodPost, "/v1/agent/refresh", bytes.NewReader(reqBody))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Authorization", "Bearer "+adminKey)
	req.Header.Set("Content-Type", "application/json")
	rw := httptest.NewRecorder()
	manager.ServeHTTP(rw, req)
	if rw.Code != http.StatusTooManyRequests {
		t.Fatalf("POST /v1/agent/refresh status = %d, want 429; body=%s", rw.Code, rw.Body.String())
	}
	if runCalls.Load() != 0 {
		t.Fatalf("/v1/agent/refresh after quota-snapshot spawned VPS agy %d times, want 0", runCalls.Load())
	}

	// onUsageSaved and RunAutoRefreshSweep must also respect cooldown.
	manager.onUsageSaved("Fam-Alpha", 5.0, curNow.UnixMilli())
	sweep := manager.RunAutoRefreshSweep()
	if sweep.Queued != 0 {
		t.Fatalf("RunAutoRefreshSweep queued %d families during cooldown, want 0", sweep.Queued)
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if runCalls.Load() != 0 {
		t.Fatalf("usage/sweep after quota-snapshot spawned VPS agy %d times, want 0", runCalls.Load())
	}
}

func TestVPSRefresherHydratesCooldownAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	homesDir := t.TempDir()
	const owner = "restart-owner@example.com"
	seedOwnerCredentials(t, homesDir, owner)

	curNow := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}

	// Instance 1: runs one VPS refresh, persisting ownerLastRun to quota_refresh.json.
	manager1, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager1.SetNow(nowFn)
	strPtr := func(s string) *string { return &s }
	if _, err := manager1.handle(AdminRequest{Action: "create", Name: "Fam-R", OwnerEmail: strPtr(owner)}); err != nil {
		t.Fatal(err)
	}

	var calls1 atomic.Int32
	refresher1 := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:    "/fake/agy",
		HomesDir:  homesDir,
		Now:       nowFn,
		MinJitter: 0,
		MaxJitter: 0,
		Sleep:     func(context.Context, time.Duration) error { return nil },
		RunAgy: func(ctx context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error) {
			calls1.Add(1)
			return []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.75,"reset_time":"2026-12-27T00:00:00Z"}]}]}}}`), nil
		},
	}, nil)
	manager1.SetVPSRefresher(refresher1)

	if _, err := manager1.handle(AdminRequest{Action: "request-refresh"}); err != nil {
		t.Fatal(err)
	}
	if err := refresher1.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls1.Load() != 1 {
		t.Fatalf("instance 1 calls = %d, want 1", calls1.Load())
	}

	// Simulate server restart 1 minute later (still inside 3m manual cooldown).
	clockMu.Lock()
	curNow = curNow.Add(time.Minute)
	clockMu.Unlock()

	manager2, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager2.SetNow(nowFn)
	var calls2 atomic.Int32
	refresher2 := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:    "/fake/agy",
		HomesDir:  homesDir,
		Now:       nowFn,
		MinJitter: 0,
		MaxJitter: 0,
		Sleep:     func(context.Context, time.Duration) error { return nil },
		RunAgy: func(ctx context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error) {
			calls2.Add(1)
			return []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.70,"reset_time":"2026-12-27T00:00:00Z"}]}]}}}`), nil
		},
	}, nil)
	manager2.SetVPSRefresher(refresher2)

	st, queued := refresher2.Enqueue("Fam-R", owner, "manual", nil)
	if queued || !st.Cooldown {
		t.Fatalf("after restart within cooldown expected queued=false Cooldown=true, got queued=%v st=%+v", queued, st)
	}
	if err := refresher2.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls2.Load() != 0 {
		t.Fatalf("restarted refresher unexpectedly ran agy %d times during hydrated cooldown", calls2.Load())
	}

	// Advance past 3-minute cooldown -> now allowed to enqueue and execute.
	clockMu.Lock()
	curNow = curNow.Add(3 * time.Minute)
	clockMu.Unlock()

	_, queuedAfter := refresher2.Enqueue("Fam-R", owner, "manual", nil)
	if !queuedAfter {
		t.Fatal("expected enqueue to succeed after hydrated cooldown expired")
	}
	if err := refresher2.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls2.Load() != 1 {
		t.Fatalf("post-cooldown calls2 = %d, want 1", calls2.Load())
	}
}

func TestVPSRefresherAndManagedConcurrentLockOrderRaceFree(t *testing.T) {
	dir := t.TempDir()
	homesDir := t.TempDir()
	const owner = "concurrent-owner@example.com"
	seedOwnerCredentials(t, homesDir, owner)

	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	strPtr := func(s string) *string { return &s }
	if _, err := manager.handle(AdminRequest{Action: "create", Name: "Fam-C", OwnerEmail: strPtr(owner)}); err != nil {
		t.Fatal(err)
	}

	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:         "/fake/agy",
		HomesDir:       homesDir,
		ManualCooldown: 10 * time.Millisecond,
		UsageCooldown:  10 * time.Millisecond,
		MinJitter:      0,
		MaxJitter:      0,
		Sleep:          func(context.Context, time.Duration) error { return nil },
		RunAgy: func(ctx context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error) {
			time.Sleep(2 * time.Millisecond)
			return []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.8,"reset_time":"2026-12-27T00:00:00Z"}]}]}}}`), nil
		},
	}, nil)
	manager.SetVPSRefresher(refresher)

	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range 10 {
				now := time.Now()
				switch (id + j) % 4 {
				case 0:
					_, _ = manager.handle(AdminRequest{Action: "request-refresh"})
				case 1:
					u := float64(10 + j)
					_, _ = manager.handle(AdminRequest{
						Action: "quota-snapshot",
						QuotaSnapshots: []QuotaSnapshot{{
							Family: "Fam-C",
							Pool:   "Gemini",
							Used:   &u,
							Reset:  now.Add(5 * 24 * time.Hour).UnixMilli(),
							Read:   now.UnixMilli(),
							Source: "agy-live",
						}},
					})
				case 2:
					manager.onUsageSaved("Fam-C", 1.5, now.UnixMilli())
				case 3:
					_ = manager.RunAutoRefreshSweep()
				}
			}
		}(i)
	}
	wg.Wait()
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestVPSOnRefreshQueuedDoesNotBlockManagerReadLockAndLogsWriteError(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	owner := "queued-owner@example.com"
	if _, err := manager.handle(AdminRequest{Action: "create", Name: "Fam-Q", OwnerEmail: &owner}); err != nil {
		t.Fatal(err)
	}

	var logged atomic.Int32
	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:   "/fake/agy",
		HomesDir: t.TempDir(),
		Logf: func(format string, args ...any) {
			logged.Add(1)
		},
	}, nil)
	manager.SetVPSRefresher(refresher)

	// Hold manager.mu.RLock() while calling onVPSRefreshQueued: if it acquired
	// an exclusive manager.mu.Lock() during disk I/O, this would deadlock.
	manager.mu.RLock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		manager.onVPSRefreshQueued("Fam-Q", FamilyRefreshStatus{
			Mode:       "refreshing",
			Source:     vpsQuotaSource,
			Refreshing: true,
			Reason:     "manual",
		}, 1700000000000)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		manager.mu.RUnlock()
		t.Fatal("onVPSRefreshQueued blocked on manager.mu exclusive lock")
	}
	manager.mu.RUnlock()

	state, err := readQuotaRefreshState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if state.Families["Fam-Q"].RequestedAt != 1700000000000 {
		t.Fatalf("expected per-family RequestedAt=1700000000000, got %d", state.Families["Fam-Q"].RequestedAt)
	}

	// Point quota_refresh.json at a directory to force a write error and verify it is logged.
	if err := os.Remove(quotaRefreshPath(dir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(quotaRefreshPath(dir), 0700); err != nil {
		t.Fatal(err)
	}
	manager.onVPSRefreshQueued("Fam-Q", FamilyRefreshStatus{
		Mode:       "refreshing",
		Source:     vpsQuotaSource,
		Refreshing: true,
		Reason:     "manual",
	}, 1700000005000)
	if logged.Load() == 0 {
		t.Fatal("expected writeQuotaRefreshState failure in onVPSRefreshQueued to be logged")
	}
}
