package family

import (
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

func saveAdminForTest(t *testing.T, manager *Managed, req AdminRequest) AdminResult {
	t.Helper()
	req.Revision = manager.book.Revision
	res, err := manager.handle(req)
	if err != nil {
		t.Fatalf("admin action %q failed: %v", req.Action, err)
	}
	return res
}

func fetchAdminReportsForTest(t *testing.T, manager *Managed) AdminReports {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/v1/admin/reports", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Authorization", "Bearer "+manager.key)
	req.Header.Set("Accept", auditMediaType)
	rw := httptest.NewRecorder()
	manager.ServeHTTP(rw, req)
	if rw.Code != http.StatusOK {
		t.Fatalf("GET /v1/admin/reports failed: status=%d body=%s", rw.Code, rw.Body.String())
	}
	var reps AdminReports
	if err := json.Unmarshal(rw.Body.Bytes(), &reps); err != nil {
		t.Fatalf("decode AdminReports failed: %v", err)
	}
	return reps
}

func TestVPSRefreshSeqGuardSharedOwnerPassResultsOutOfOrderQueued(t *testing.T) {
	dir := t.TempDir()
	homesDir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}

	nowVal := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)
	manager.SetNow(func() time.Time { return nowVal })

	owner := "shared-owner@example.com"
	writeFakeOwnerCred(t, homesDir, owner)

	for _, fam := range []string{"Fam-A", "Fam-B"} {
		f := fam
		saveAdminForTest(t, manager, AdminRequest{Action: "create", Name: f, OwnerEmail: &owner})
		saveAdminForTest(t, manager, AdminRequest{
			Action: "add",
			Family: &f,
			Email:  strings.ToLower(f) + "-member@example.invalid",
			Source: "web",
			Intent: "active",
			Term:   Term{Start: "2026-04-01", End: "2026-05-01", Fen: 1000},
		})
	}

	var agyCalls atomic.Int32
	var refresher *VPSRefresher
	var delayedQueued []func()

	refresher = NewVPSRefresher(VPSRefresherConfig{
		AgyBin:                  "/fake/agy",
		HomesDir:                homesDir,
		MinJitter:               0,
		MaxJitter:               0,
		AutoRefreshInterval:     1 * time.Hour,
		AutoRefreshFreshWindow:  50 * time.Minute,
		AutoRefreshStartupDelay: 0,
		Now:                     func() time.Time { return nowVal },
		Sleep:                   func(ctx context.Context, d time.Duration) error { return nil },
		RunAgy: func(ctx context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error) {
			agyCalls.Add(1)
			return []byte(sampleVPSAgyJSON), nil
		},
		// Defer OnQueued until after drain() has completed both Fam-A (RunAgy)
		// and Fam-B (zero-I/O passResults hit) and invoked onVPSRefreshDone.
		OnQueued: func(familyName string, status FamilyRefreshStatus, requestedAtMS int64) {
			delayedQueued = append(delayedQueued, func() {
				manager.onVPSRefreshQueued(familyName, status, requestedAtMS)
			})
		},
	}, manager.onVPSRefreshDone)
	manager.SetVPSRefresher(refresher)

	stats := manager.RunAutoRefreshSweep()
	if stats.Queued != 2 {
		t.Fatalf("expected 2 families queued, got %+v", stats)
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if agyCalls.Load() != 1 {
		t.Fatalf("expected 1 agy call shared via passResults, got %d", agyCalls.Load())
	}

	// Now replay the late OnQueued callbacks strictly AFTER onVPSRefreshDone.
	for _, fn := range delayedQueued {
		fn()
	}

	state, err := readQuotaRefreshState(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, fam := range []string{"Fam-A", "Fam-B"} {
		st, ok := state.Families[fam]
		if !ok {
			t.Fatalf("missing persisted status for %s", fam)
		}
		if st.Mode != "live-agy" || st.Refreshing || st.CompletedAt != nowVal.UnixMilli() {
			t.Fatalf("expected terminal live-agy for %s after late OnQueued, got %+v", fam, st)
		}
	}

	// Verify serveReports & enrichAdminReport expose terminal live-agy (not refreshing) for both families.
	reps := fetchAdminReportsForTest(t, manager)
	for _, fam := range []string{"Fam-A", "Fam-B"} {
		st, ok := reps.RefreshStatuses[fam]
		if !ok {
			t.Fatalf("missing report refresh status for %s", fam)
		}
		if st.Mode != "live-agy" || st.Refreshing || st.CompletedAt != nowVal.UnixMilli() {
			t.Fatalf("expected report terminal live-agy for %s, got %+v", fam, st)
		}
	}
}

func TestVPSRefreshSeqGuardMissingCredsFastFailBeforeQueued(t *testing.T) {
	dir := t.TempDir()
	homesDir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}

	nowVal := time.Date(2026, 4, 20, 12, 30, 0, 0, time.UTC)
	manager.SetNow(func() time.Time { return nowVal })

	ownerA := "blocker@example.com"
	ownerB := "ephemeral-cred@example.com"
	writeFakeOwnerCred(t, homesDir, ownerA)
	writeFakeOwnerCred(t, homesDir, ownerB)

	for _, item := range []struct {
		fam   string
		owner string
	}{{"Fam-Block", ownerA}, {"Fam-NoCred", ownerB}} {
		o := item.owner
		saveAdminForTest(t, manager, AdminRequest{Action: "create", Name: item.fam, OwnerEmail: &o})
	}

	blockerStarted := make(chan struct{})
	releaseBlocker := make(chan struct{})

	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:    "/fake/agy",
		HomesDir:  homesDir,
		MinJitter: 0,
		MaxJitter: 0,
		Now:       func() time.Time { return nowVal },
		Sleep:     func(ctx context.Context, d time.Duration) error { return nil },
		RunAgy: func(ctx context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error) {
			close(blockerStarted)
			<-releaseBlocker
			return []byte(sampleVPSAgyJSON), nil
		},
	}, manager.onVPSRefreshDone)
	manager.SetVPSRefresher(refresher)

	// Start Fam-Block so drain() is active and blocked on RunAgy.
	if _, queued := refresher.Enqueue("Fam-Block", ownerA, "manual", nil); !queued {
		t.Fatal("expected Fam-Block to enqueue")
	}
	<-blockerStarted

	// Enqueue Fam-NoCred while its credentials still exist, then remove its credentials
	// before releasing drain() so drain() hits the zero-I/O !HasCredentials path.
	stQueued, queued := refresher.Enqueue("Fam-NoCred", ownerB, "stale", nil)
	if !queued || stQueued.refreshSeq == 0 {
		t.Fatalf("expected Fam-NoCred to enqueue with positive seq, got queued=%v st=%+v", queued, stQueued)
	}
	credDir := filepath.Join(homesDir, OwnerHomeKey(ownerB))
	if err := os.RemoveAll(credDir); err != nil {
		t.Fatal(err)
	}
	close(releaseBlocker)
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Now invoke late onVPSRefreshQueuedStatus strictly AFTER drain() already called onVPSRefreshDone.
	effective, superseded := manager.onVPSRefreshQueuedStatus("Fam-NoCred", stQueued, nowVal.UnixMilli())
	if !superseded {
		t.Fatalf("expected late onVPSRefreshQueuedStatus to be superseded, got effective=%+v", effective)
	}
	if effective.Mode != "unauthenticated" || !effective.NeedsLogin || effective.Refreshing {
		t.Fatalf("expected terminal unauthenticated status from guard, got %+v", effective)
	}

	state, err := readQuotaRefreshState(dir)
	if err != nil {
		t.Fatal(err)
	}
	persisted := state.Families["Fam-NoCred"]
	if persisted.Mode != "unauthenticated" || !persisted.NeedsLogin || persisted.Refreshing {
		t.Fatalf("expected persisted unauthenticated status, got %+v", persisted)
	}

	// serveReports must also expose unauthenticated with Refreshing==false.
	reps := fetchAdminReportsForTest(t, manager)
	if got := reps.RefreshStatuses["Fam-NoCred"]; got.Mode != "unauthenticated" || got.Refreshing || !got.NeedsLogin {
		t.Fatalf("expected serveReports unauthenticated status, got %+v", got)
	}
}

func TestVPSRefreshSeqGuardSameMillisecondAndRestartFallback(t *testing.T) {
	dir := t.TempDir()
	homesDir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}

	var clockMu sync.Mutex
	nowVal := time.Date(2026, 4, 20, 13, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return nowVal
	}
	setNow := func(ts time.Time) {
		clockMu.Lock()
		nowVal = ts
		clockMu.Unlock()
	}
	manager.SetNow(getNow)

	owner := "frozen-clock@example.com"
	writeFakeOwnerCred(t, homesDir, owner)
	if _, err := manager.handle(AdminRequest{Action: "create", Name: "Fam-SameMS", OwnerEmail: &owner}); err != nil {
		t.Fatal(err)
	}

	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:    "/fake/agy",
		HomesDir:  homesDir,
		MinJitter: 0,
		MaxJitter: 0,
		Now:       getNow,
		Sleep:     func(ctx context.Context, d time.Duration) error { return nil },
		RunAgy: func(ctx context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error) {
			return []byte(sampleVPSAgyJSON), nil
		},
	}, manager.onVPSRefreshDone)
	manager.SetVPSRefresher(refresher)

	// 1. Frozen clock: Enqueue and drain complete in the exact same millisecond.
	stQueued, queued := refresher.Enqueue("Fam-SameMS", owner, "usage_event", nil)
	if !queued {
		t.Fatal("expected Fam-SameMS to enqueue")
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}

	t0MS := getNow().UnixMilli()
	// Late queued callback at the same millisecond (and even with a newer timestamp)
	// must be rejected by the monotonic sequence guard.
	effective, superseded := manager.onVPSRefreshQueuedStatus("Fam-SameMS", stQueued, t0MS+500)
	if !superseded || effective.Mode != "live-agy" || effective.Refreshing {
		t.Fatalf("expected seq guard to reject stale queued status even if requestedAtMS advanced, got superseded=%v eff=%+v", superseded, effective)
	}

	// 2. Simulate process restart (in-memory lastDoneSeq cleared, seq=0):
	// persisted prev.CompletedAt >= requestedAtMS && !prev.Refreshing && prev.Mode != "refreshing" must guard.
	manager.quotaStateMu.Lock()
	manager.lastDoneSeq = nil
	manager.quotaStateMu.Unlock()

	stNoSeq := FamilyRefreshStatus{
		Mode:       "refreshing",
		Source:     vpsQuotaSource,
		Refreshing: true,
		Reason:     "stale",
	}
	if eff, sup := manager.onVPSRefreshQueuedStatus("Fam-SameMS", stNoSeq, t0MS); !sup || eff.Mode != "live-agy" || eff.Refreshing {
		t.Fatalf("expected restart timestamp guard to reject same-ms queued callback, got superseded=%v eff=%+v", sup, eff)
	}
	if eff, sup := manager.onVPSRefreshQueuedStatus("Fam-SameMS", stNoSeq, t0MS-1000); !sup || eff.Mode != "live-agy" || eff.Refreshing {
		t.Fatalf("expected restart timestamp guard to reject older queued callback, got superseded=%v eff=%+v", sup, eff)
	}

	// 3. Monotonic CompletedAt in onVPSRefreshDone even if system clock steps backwards.
	setNow(getNow().Add(-5 * time.Second))
	manager.onVPSRefreshDone("Fam-SameMS", nil, FamilyRefreshStatus{
		Mode:       "live-agy",
		Source:     vpsQuotaSource,
		UpdatedAt:  t0MS,
		refreshSeq: stQueued.refreshSeq + 1,
	})
	state, err := readQuotaRefreshState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if state.Families["Fam-SameMS"].CompletedAt < t0MS || state.CompletedAt < t0MS {
		t.Fatalf("expected monotonic CompletedAt >= %d, got family=%d state=%d",
			t0MS, state.Families["Fam-SameMS"].CompletedAt, state.CompletedAt)
	}

	// 4. A genuinely newer refresh request (requestedAtMS > CompletedAt, higher seq) IS allowed.
	if eff, sup := manager.onVPSRefreshQueuedStatus("Fam-SameMS", stNoSeq, t0MS+1); sup || !eff.Refreshing || eff.Mode != "refreshing" {
		t.Fatalf("expected newer queued callback to persist refreshing state, got superseded=%v eff=%+v", sup, eff)
	}
}

func TestVPSRefreshSeqGuardServeReportsBackfillsSupersededTerminalState(t *testing.T) {
	dir := t.TempDir()
	homesDir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}

	completedAt := time.Date(2026, 4, 20, 14, 0, 0, 0, time.UTC)
	reportNow := completedAt.Add(5 * time.Second)
	var clockMu sync.Mutex
	curNow := completedAt
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	setNow := func(ts time.Time) {
		clockMu.Lock()
		curNow = ts
		clockMu.Unlock()
	}
	manager.SetNow(getNow)

	owner := "serve-backfill@example.com"
	writeFakeOwnerCred(t, homesDir, owner)
	if _, err := manager.handle(AdminRequest{Action: "create", Name: "Fam-Backfill", OwnerEmail: &owner}); err != nil {
		t.Fatal(err)
	}

	// Advance manager.lastDoneSeq["Fam-Backfill"] to 1 via a real onVPSRefreshDone
	// completion (with no quota_snapshots yet, so serveReports sees newestReadAt==0
	// -> triggerReason="stale"). Advance clock past completedAt so backfill is driven
	// strictly by lastDoneSeq >= seq rather than timestamp comparison.
	manager.onVPSRefreshDone("Fam-Backfill", nil, FamilyRefreshStatus{
		Mode:        "live-agy",
		Source:      vpsQuotaSource,
		UpdatedAt:   completedAt.UnixMilli(),
		RequestedAt: completedAt.Add(-time.Second).UnixMilli(),
		CompletedAt: completedAt.UnixMilli(),
		Message:     "已通过 VPS 美区出口 (egress) 官方 AGY 直刷",
		refreshSeq:  1,
	})
	setNow(reportNow)

	releaseAgy := make(chan struct{})
	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:    "/fake/agy",
		HomesDir:  homesDir,
		MinJitter: 0,
		MaxJitter: 0,
		Now:       getNow,
		Sleep:     func(ctx context.Context, d time.Duration) error { return nil },
		RunAgy: func(ctx context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error) {
			<-releaseAgy
			return []byte(sampleVPSAgyJSON), nil
		},
	}, manager.onVPSRefreshDone)
	manager.SetVPSRefresher(refresher)

	// Fresh refresher assigns seq=1 on first Enqueue, which is <= lastDoneSeq(1),
	// so onVPSRefreshQueuedStatus returns superseded=true and serveReports must
	// backfill the terminal state instead of returning refreshing.
	reps := fetchAdminReportsForTest(t, manager)
	close(releaseAgy)
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}

	st := reps.RefreshStatuses["Fam-Backfill"]
	if st.Refreshing || st.Mode != "live-agy" || st.CompletedAt != completedAt.UnixMilli() {
		t.Fatalf("expected serveReports to backfill terminal status when superseded by seq, got %+v", st)
	}
	if len(reps.Reports) != 1 || reps.Reports[0].RefreshStatus == nil || reps.Reports[0].RefreshStatus.Refreshing {
		t.Fatalf("expected report.RefreshStatus to be terminal non-refreshing, got %+v", reps.Reports)
	}
	if reps.Reports[0].RefreshCompletedAt != completedAt.UnixMilli() {
		t.Fatalf("expected report.RefreshCompletedAt=%d, got %d", completedAt.UnixMilli(), reps.Reports[0].RefreshCompletedAt)
	}
}

func TestVPSRefreshSeqGuardNewerSeqNotSupersededByTimestamp(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 4, 20, 14, 10, 0, 0, time.UTC)
	manager.SetNow(func() time.Time { return t0 })

	owner := "seq-not-superseded@example.com"
	if _, err := manager.handle(AdminRequest{Action: "create", Name: "Fam-Seq", OwnerEmail: &owner}); err != nil {
		t.Fatal(err)
	}

	// Complete seq=1 at t0.
	manager.onVPSRefreshDone("Fam-Seq", nil, FamilyRefreshStatus{
		Mode:        "live-agy",
		Source:      vpsQuotaSource,
		UpdatedAt:   t0.UnixMilli(),
		CompletedAt: t0.UnixMilli(),
		refreshSeq:  1,
	})

	// Case 1: seq=2 > lastDoneSeq(1) in the exact same millisecond (prev.CompletedAt == requestedAtMS).
	eff, superseded := manager.onVPSRefreshQueuedStatus("Fam-Seq", FamilyRefreshStatus{
		Mode:        "refreshing",
		Source:      vpsQuotaSource,
		Refreshing:  true,
		RequestedAt: t0.UnixMilli(),
		Reason:      "stale",
		refreshSeq:  2,
	}, t0.UnixMilli())
	if superseded || !eff.Refreshing || eff.Mode != "refreshing" || eff.RequestedAt != t0.UnixMilli() {
		t.Fatalf("same-ms seq=2 must not be superseded: superseded=%v eff=%+v", superseded, eff)
	}
	state, err := readQuotaRefreshState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !state.Families["Fam-Seq"].Refreshing || state.Families["Fam-Seq"].Mode != "refreshing" {
		t.Fatalf("same-ms seq=2 must persist refreshing state, got %+v", state.Families["Fam-Seq"])
	}

	// Complete seq=2 at t0+10s, then simulate clock rollback where seq=3 is requested at t0 (< prev.CompletedAt).
	tFuture := t0.Add(10 * time.Second)
	manager.SetNow(func() time.Time { return tFuture })
	manager.onVPSRefreshDone("Fam-Seq", nil, FamilyRefreshStatus{
		Mode:        "live-agy",
		Source:      vpsQuotaSource,
		UpdatedAt:   tFuture.UnixMilli(),
		CompletedAt: tFuture.UnixMilli(),
		refreshSeq:  2,
	})

	manager.SetNow(func() time.Time { return t0 })
	eff, superseded = manager.onVPSRefreshQueuedStatus("Fam-Seq", FamilyRefreshStatus{
		Mode:        "refreshing",
		Source:      vpsQuotaSource,
		Refreshing:  true,
		RequestedAt: t0.UnixMilli(),
		Reason:      "stale",
		refreshSeq:  3,
	}, t0.UnixMilli())
	if superseded || !eff.Refreshing || eff.Mode != "refreshing" || eff.RequestedAt != t0.UnixMilli() {
		t.Fatalf("clock-rollback seq=3 must not be superseded: superseded=%v eff=%+v", superseded, eff)
	}
	state, err = readQuotaRefreshState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !state.Families["Fam-Seq"].Refreshing || state.Families["Fam-Seq"].Mode != "refreshing" {
		t.Fatalf("clock-rollback seq=3 must persist refreshing state, got %+v", state.Families["Fam-Seq"])
	}
}

func TestVPSRefreshSeqGuardServeReportsPreservesEnqueueTimeAndRefreshing(t *testing.T) {
	base := time.Date(2026, 4, 20, 14, 20, 0, 0, time.UTC)

	tests := []struct {
		name           string
		entryNow       time.Time
		prevCompleted  time.Time
		enqueueNow     time.Time
		expectedReqAtM int64
	}{
		{
			name:           "prev completed during report computation window",
			entryNow:       base,
			prevCompleted:  base.Add(2 * time.Second),
			enqueueNow:     base.Add(5 * time.Second),
			expectedReqAtM: base.Add(5 * time.Second).UnixMilli(),
		},
		{
			name:           "same millisecond completion",
			entryNow:       base,
			prevCompleted:  base,
			enqueueNow:     base,
			expectedReqAtM: base.UnixMilli(),
		},
		{
			name:           "clock rollback past prev CompletedAt",
			entryNow:       base,
			prevCompleted:  base.Add(10 * time.Second),
			enqueueNow:     base.Add(1 * time.Second),
			expectedReqAtM: base.Add(1 * time.Second).UnixMilli(),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			homesDir := t.TempDir()
			manager, err := NewManaged(dir)
			if err != nil {
				t.Fatal(err)
			}

			var clockMu sync.Mutex
			mgrNow := tc.prevCompleted
			manager.SetNow(func() time.Time {
				clockMu.Lock()
				defer clockMu.Unlock()
				return mgrNow
			})

			owner := "serve-preserve@example.com"
			writeFakeOwnerCred(t, homesDir, owner)
			if _, err := manager.handle(AdminRequest{Action: "create", Name: "Fam-Preserve", OwnerEmail: &owner}); err != nil {
				t.Fatal(err)
			}

			// Simulate a prior terminal state completed at tc.prevCompleted with lastDoneSeq=0
			// (or any lastDoneSeq < next refresher seq=1).
			if err := writeQuotaRefreshState(dir, quotaRefreshState{
				CompletedAt: tc.prevCompleted.UnixMilli(),
				Families: map[string]FamilyRefreshStatus{
					"Fam-Preserve": {
						Mode:        "live-agy",
						Source:      vpsQuotaSource,
						UpdatedAt:   tc.prevCompleted.UnixMilli(),
						CompletedAt: tc.prevCompleted.UnixMilli(),
						Message:     "已通过 VPS 美区出口 (egress) 官方 AGY 直刷",
					},
				},
			}); err != nil {
				t.Fatal(err)
			}

			// Set manager entry clock to tc.entryNow while refresher enqueue clock is tc.enqueueNow.
			clockMu.Lock()
			mgrNow = tc.entryNow
			clockMu.Unlock()

			releaseAgy := make(chan struct{})
			refresher := NewVPSRefresher(VPSRefresherConfig{
				AgyBin:    "/fake/agy",
				HomesDir:  homesDir,
				MinJitter: 0,
				MaxJitter: 0,
				Now:       func() time.Time { return tc.enqueueNow },
				Sleep:     func(ctx context.Context, d time.Duration) error { return nil },
				RunAgy: func(ctx context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error) {
					<-releaseAgy
					return []byte(sampleVPSAgyJSON), nil
				},
			}, manager.onVPSRefreshDone)
			manager.SetVPSRefresher(refresher)

			reps := fetchAdminReportsForTest(t, manager)

			st := reps.RefreshStatuses["Fam-Preserve"]
			if !st.Refreshing || st.Mode != "refreshing" {
				close(releaseAgy)
				_ = refresher.WaitIdle(t.Context())
				t.Fatalf("expected serveReports to return refreshing status, got %+v", st)
			}
			if st.RequestedAt != tc.expectedReqAtM {
				close(releaseAgy)
				_ = refresher.WaitIdle(t.Context())
				t.Fatalf("expected RefreshStatuses RequestedAt=%d (actual enqueue time), got %d", tc.expectedReqAtM, st.RequestedAt)
			}
			if len(reps.Reports) != 1 || reps.Reports[0].RefreshStatus == nil || !reps.Reports[0].RefreshStatus.Refreshing {
				close(releaseAgy)
				_ = refresher.WaitIdle(t.Context())
				t.Fatalf("expected report.RefreshStatus to be refreshing, got %+v", reps.Reports)
			}
			if reps.Reports[0].RefreshRequestedAt != tc.expectedReqAtM {
				close(releaseAgy)
				_ = refresher.WaitIdle(t.Context())
				t.Fatalf("expected report.RefreshRequestedAt=%d, got %d", tc.expectedReqAtM, reps.Reports[0].RefreshRequestedAt)
			}

			persisted, err := readQuotaRefreshState(dir)
			if err != nil {
				close(releaseAgy)
				_ = refresher.WaitIdle(t.Context())
				t.Fatal(err)
			}
			if pSt := persisted.Families["Fam-Preserve"]; !pSt.Refreshing || pSt.Mode != "refreshing" || pSt.RequestedAt != tc.expectedReqAtM {
				close(releaseAgy)
				_ = refresher.WaitIdle(t.Context())
				t.Fatalf("expected persisted refreshing state with RequestedAt=%d, got %+v", tc.expectedReqAtM, pSt)
			}

			close(releaseAgy)
			if err := refresher.WaitIdle(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestVPSStatusOverlayDoesNotInheritStaleRefreshingWhenIdle(t *testing.T) {
	nowVal := time.Date(2026, 4, 20, 15, 0, 0, 0, time.UTC)
	owner := "overlay-owner@example.com"
	lastRun := nowVal.Add(-30 * time.Second)

	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:         "/fake/agy",
		HomesDir:       t.TempDir(),
		ManualCooldown: 3 * time.Minute,
		Now:            func() time.Time { return nowVal },
	}, nil)
	refresher.HydrateLastRun(map[string]int64{
		OwnerHomeKey(owner): lastRun.UnixMilli(),
	})

	// Legacy persisted refreshing status while queue is completely idle.
	staleRefreshing := &FamilyRefreshStatus{
		Mode:        "refreshing",
		Source:      vpsQuotaSource,
		Refreshing:  true,
		RequestedAt: lastRun.Add(-5 * time.Second).UnixMilli(),
		CompletedAt: lastRun.UnixMilli(),
		Message:     "正在经 VPS 美区出口刷新官方额度…",
	}
	overlay, ok := refresher.StatusOverlay("Fam-Idle", owner, staleRefreshing, nowVal)
	if !ok {
		t.Fatal("expected cooldown overlay to be active")
	}
	if overlay.Mode == "refreshing" || overlay.Refreshing {
		t.Fatalf("StatusOverlay must not inherit stale refreshing mode when queue is idle, got %+v", overlay)
	}
	if overlay.Mode != "live-agy" || !overlay.Cooldown || overlay.CompletedAt != staleRefreshing.CompletedAt {
		t.Fatalf("expected cooldown live-agy overlay preserving CompletedAt, got %+v", overlay)
	}

	// Non-refreshing terminal mode (e.g. error) must still be preserved during cooldown.
	errStatus := &FamilyRefreshStatus{
		Mode:        "error",
		Source:      vpsQuotaSource,
		UpdatedAt:   lastRun.UnixMilli(),
		CompletedAt: lastRun.UnixMilli(),
		Message:     "VPS 官方直刷失败：timeout",
	}
	overlayErr, ok := refresher.StatusOverlay("Fam-Idle", owner, errStatus, nowVal)
	if !ok || overlayErr.Mode != "error" || overlayErr.Refreshing || !overlayErr.Cooldown {
		t.Fatalf("expected non-refreshing error mode to remain preserved in cooldown overlay, got ok=%v st=%+v", ok, overlayErr)
	}
}

func TestVPSRefreshNormalSlowPathsShowRefreshingThenTerminal(t *testing.T) {
	dir := t.TempDir()
	homesDir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}

	var clockMu sync.Mutex
	nowVal := time.Date(2026, 4, 20, 16, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return nowVal
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		nowVal = nowVal.Add(d)
		clockMu.Unlock()
	}
	manager.SetNow(getNow)

	owner := "slow-owner@example.com"
	writeFakeOwnerCred(t, homesDir, owner)
	famSlow := "Fam-Slow"
	saveAdminForTest(t, manager, AdminRequest{Action: "create", Name: famSlow, OwnerEmail: &owner})
	saveAdminForTest(t, manager, AdminRequest{
		Action: "add",
		Family: &famSlow,
		Email:  "member@example.invalid",
		Source: "web",
		Intent: "active",
		Term:   Term{Start: "2026-04-01", End: "2026-05-01", Fen: 1000},
	})

	var gateMu sync.Mutex
	startedCh := make(chan struct{}, 1)
	releaseCh := make(chan struct{})
	resetGate := func() {
		gateMu.Lock()
		startedCh = make(chan struct{}, 1)
		releaseCh = make(chan struct{})
		gateMu.Unlock()
	}
	releaseGate := func() {
		gateMu.Lock()
		ch := releaseCh
		gateMu.Unlock()
		close(ch)
	}
	waitStarted := func() {
		gateMu.Lock()
		ch := startedCh
		gateMu.Unlock()
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for RunAgy to start")
		}
	}

	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:                  "/fake/agy",
		HomesDir:                homesDir,
		MinJitter:               0,
		MaxJitter:               0,
		ManualCooldown:          3 * time.Minute,
		UsageCooldown:           15 * time.Minute,
		StaleAfter:              30 * time.Minute,
		AutoRefreshInterval:     1 * time.Hour,
		AutoRefreshFreshWindow:  50 * time.Minute,
		AutoRefreshStartupDelay: 0,
		Now:                     getNow,
		Sleep:                   func(ctx context.Context, d time.Duration) error { return nil },
		RunAgy: func(ctx context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error) {
			gateMu.Lock()
			sCh := startedCh
			rCh := releaseCh
			gateMu.Unlock()
			select {
			case sCh <- struct{}{}:
			default:
			}
			<-rCh
			return []byte(sampleVPSAgyJSON), nil
		},
	}, manager.onVPSRefreshDone)
	manager.SetVPSRefresher(refresher)

	assertPersisted := func(wantMode string, wantRefreshing bool, label string) {
		t.Helper()
		state, err := readQuotaRefreshState(dir)
		if err != nil {
			t.Fatal(err)
		}
		st := state.Families["Fam-Slow"]
		if st.Mode != wantMode || st.Refreshing != wantRefreshing {
			t.Fatalf("%s: want mode=%q refreshing=%v, got %+v", label, wantMode, wantRefreshing, st)
		}
	}

	// Path 1: serveReports (async stale)
	resetGate()
	reps := fetchAdminReportsForTest(t, manager)
	if !reps.RefreshStatuses["Fam-Slow"].Refreshing || reps.RefreshStatuses["Fam-Slow"].Mode != "refreshing" {
		t.Fatalf("serveReports: expected refreshing while in-flight, got %+v", reps.RefreshStatuses["Fam-Slow"])
	}
	waitStarted()
	assertPersisted("refreshing", true, "serveReports in-flight")
	releaseGate()
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertPersisted("live-agy", false, "serveReports done")

	// Path 2: onUsageSaved (async usage_event)
	advance(20 * time.Minute)
	resetGate()
	manager.onUsageSaved("Fam-Slow", 1.25, getNow().UnixMilli())
	waitStarted()
	assertPersisted("refreshing", true, "onUsageSaved in-flight")
	releaseGate()
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertPersisted("live-agy", false, "onUsageSaved done")

	// Path 3: RunAutoRefreshSweep (async auto_hourly)
	advance(65 * time.Minute)
	resetGate()
	stats := manager.RunAutoRefreshSweep()
	if stats.Queued != 1 {
		t.Fatalf("RunAutoRefreshSweep: expected 1 queued, got %+v", stats)
	}
	waitStarted()
	assertPersisted("refreshing", true, "RunAutoRefreshSweep in-flight")
	releaseGate()
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertPersisted("live-agy", false, "RunAutoRefreshSweep done")

	// Path 4: manual customers.go (POST /v1/admin action=request-refresh)
	advance(5 * time.Minute)
	resetGate()
	res := saveAdminForTest(t, manager, AdminRequest{Action: "request-refresh", Family: &famSlow})
	if !res.RefreshStatuses["Fam-Slow"].Refreshing || res.RefreshStatuses["Fam-Slow"].Mode != "refreshing" {
		t.Fatalf("manual admin request-refresh: expected refreshing, got %+v", res.RefreshStatuses["Fam-Slow"])
	}
	waitStarted()
	assertPersisted("refreshing", true, "manual admin in-flight")
	releaseGate()
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertPersisted("live-agy", false, "manual admin done")

	// Path 5: manual agent_api.go (POST /v1/agent/refresh)
	advance(5 * time.Minute)
	resetGate()
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/agent/refresh", strings.NewReader(`{"family":"Fam-Slow"}`))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Authorization", "Bearer "+manager.key)
	req.Header.Set("Content-Type", "application/json")
	rw := httptest.NewRecorder()
	manager.ServeHTTP(rw, req)
	if rw.Code != http.StatusOK {
		t.Fatalf("POST /v1/agent/refresh failed: status=%d body=%s", rw.Code, rw.Body.String())
	}
	waitStarted()
	assertPersisted("refreshing", true, "manual agent in-flight")
	releaseGate()
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertPersisted("live-agy", false, "manual agent done")
}
