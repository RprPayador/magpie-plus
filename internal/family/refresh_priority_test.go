package family

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestVPSRefresherManualPreemptsBackgroundAndPromotesPending(t *testing.T) {
	homesDir := t.TempDir()
	ownerA := "owner-a@example.invalid"
	ownerB := "owner-b@example.invalid"
	ownerC := "owner-c@example.invalid"
	ownerD := "owner-d@example.invalid"
	for _, owner := range []string{ownerA, ownerB, ownerC, ownerD} {
		writeFakeOwnerCred(t, homesDir, owner)
	}

	keyToFamily := map[string]string{
		OwnerHomeKey(ownerA): "Family-A",
		OwnerHomeKey(ownerB): "Family-B",
		OwnerHomeKey(ownerC): "Family-C",
		OwnerHomeKey(ownerD): "Family-D",
	}

	baseNow := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})

	var mu sync.Mutex
	var execOrder []string
	var sleeps []time.Duration

	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:    "/usr/local/bin/agy",
		HomesDir:  homesDir,
		MinJitter: 8 * time.Second,
		MaxJitter: 12 * time.Second,
		Now:       func() time.Time { return baseNow },
		RandInt63n: func(n int64) int64 {
			if n <= 1 {
				return 0
			}
			return n / 2 // 10s within [8s, 12s]
		},
		Sleep: func(ctx context.Context, d time.Duration) error {
			mu.Lock()
			sleeps = append(sleeps, d)
			mu.Unlock()
			return nil
		},
		RunAgy: func(ctx context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error) {
			fam := keyToFamily[filepath.Base(homeDir)]
			mu.Lock()
			execOrder = append(execOrder, fam)
			isFirst := len(execOrder) == 1
			mu.Unlock()
			if isFirst {
				close(firstStarted)
				<-releaseFirst
			}
			return []byte(sampleVPSAgyJSON), nil
		},
	}, nil)

	// Enqueue Family-A (starts executing immediately) and two background jobs (B, C).
	if _, queued := refresher.Enqueue("Family-A", ownerA, "auto_hourly", nil); !queued {
		t.Fatal("expected Family-A to enqueue")
	}
	<-firstStarted

	if _, queued := refresher.Enqueue("Family-B", ownerB, "auto_hourly", nil); !queued {
		t.Fatal("expected Family-B to enqueue in backgroundOrder")
	}
	if _, queued := refresher.Enqueue("Family-C", ownerC, "usage_event", nil); !queued {
		t.Fatal("expected Family-C to enqueue in backgroundOrder")
	}

	// Promote already-pending Family-C to manualOrder (must not duplicate).
	stC, queuedC := refresher.Enqueue("Family-C", ownerC, "manual", nil)
	if queuedC {
		t.Fatal("expected Family-C manual promotion not to report newly queued")
	}
	if !stC.Refreshing || stC.Reason != "manual" {
		t.Fatalf("expected promoted Family-C status reason=manual, got %+v", stC)
	}

	// Enqueue a brand-new manual refresh for Family-D while background B is still waiting.
	if _, queued := refresher.Enqueue("Family-D", ownerD, "manual", nil); !queued {
		t.Fatal("expected Family-D manual job to enqueue")
	}

	close(releaseFirst)
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	gotOrder := append([]string(nil), execOrder...)
	gotSleeps := append([]time.Duration(nil), sleeps...)
	mu.Unlock()

	// Family-A was already active; then manualOrder (C promoted, then D), then backgroundOrder (B).
	wantOrder := []string{"Family-A", "Family-C", "Family-D", "Family-B"}
	if !reflect.DeepEqual(gotOrder, wantOrder) {
		t.Fatalf("unexpected execution order: got %v, want %v", gotOrder, wantOrder)
	}
	if len(gotSleeps) != 3 {
		t.Fatalf("expected 3 inter-owner jitter sleeps, got %d (%v)", len(gotSleeps), gotSleeps)
	}
	for i, d := range gotSleeps {
		if d < 8*time.Second || d > 12*time.Second {
			t.Fatalf("sleep[%d]=%s outside [8s, 12s]", i, d)
		}
	}
}

func TestSingleFamilyAdminRefreshPerFamilyTimestampsAndServerTimeMs(t *testing.T) {
	env := newAgentTestEnv(t)
	homesDir := t.TempDir()
	ownerA := "owner-a@example.invalid"
	ownerB := "owner-b@example.invalid"
	writeFakeOwnerCred(t, homesDir, ownerA)
	writeFakeOwnerCred(t, homesDir, ownerB)

	var mu sync.Mutex
	var calledOwners []string
	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:         "/usr/local/bin/agy",
		HomesDir:       homesDir,
		ManualCooldown: 3 * time.Minute,
		UsageCooldown:  15 * time.Minute,
		MinJitter:      time.Millisecond,
		MaxJitter:      time.Millisecond,
		Now:            env.now,
		Sleep:          func(context.Context, time.Duration) error { return nil },
		RunAgy: func(ctx context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error) {
			mu.Lock()
			calledOwners = append(calledOwners, filepath.Base(homeDir))
			mu.Unlock()
			return []byte(sampleVPSAgyJSON), nil
		},
	}, nil)
	env.manager.SetVPSRefresher(refresher)
	env.bindClock()

	// Create two bound families and one unbound family.
	for _, tc := range []struct {
		name  string
		owner *string
	}{
		{"Family-A", &ownerA},
		{"Family-B", &ownerB},
		{"Family-Unbound", nil},
	} {
		rev := env.manager.currentRevision()
		if _, err := env.manager.handle(AdminRequest{
			Action:     "create",
			Revision:   rev,
			Name:       tc.name,
			OwnerEmail: tc.owner,
		}); err != nil {
			t.Fatalf("create %s: %v", tc.name, err)
		}
	}
	env.bindClock()

	postAdmin := func(reqBody AdminRequest) (*httptest.ResponseRecorder, AdminResult) {
		t.Helper()
		raw, err := json.Marshal(reqBody)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+env.manager.key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		rw := httptest.NewRecorder()
		env.manager.ServeHTTP(rw, req)
		var out AdminResult
		if rw.Code == http.StatusOK {
			if err := json.Unmarshal(rw.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode /v1/admin: %v", err)
			}
		}
		return rw, out
	}

	getReports := func() AdminReports {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3496/v1/admin/reports", nil)
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+env.manager.key)
		req.Header.Set("Accept", auditMediaType)
		rw := httptest.NewRecorder()
		env.manager.ServeHTTP(rw, req)
		if rw.Code != http.StatusOK {
			t.Fatalf("GET /v1/admin/reports status=%d body=%s", rw.Code, rw.Body.String())
		}
		var out AdminReports
		if err := json.Unmarshal(rw.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode /v1/admin/reports: %v", err)
		}
		return out
	}

	strPtr := func(s string) *string { return &s }

	// Validation: unknown family and unbound family are rejected with 400.
	if rw, _ := postAdmin(AdminRequest{Action: "request-refresh", Family: strPtr("No-Such-Family"), LedgerOnly: true}); rw.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown family, got %d: %s", rw.Code, rw.Body.String())
	}
	if rw, _ := postAdmin(AdminRequest{Action: "request-refresh", Family: strPtr("Family-Unbound"), LedgerOnly: true}); rw.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unbound family, got %d: %s", rw.Code, rw.Body.String())
	}

	// Step 0: Refresh Family-B at T0 so it has its own timestamps and fresh quota snapshot.
	t0 := env.now().UnixMilli()
	rwB0, resB0 := postAdmin(AdminRequest{Action: "request-refresh", Family: strPtr("Family-B"), LedgerOnly: true})
	if rwB0.Code != http.StatusOK {
		t.Fatalf("request-refresh Family-B at T0 failed: %d %s", rwB0.Code, rwB0.Body.String())
	}
	if resB0.ServerTimeMs != t0 {
		t.Fatalf("AdminResult.ServerTimeMs = %d, want %d", resB0.ServerTimeMs, t0)
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(calledOwners) != 1 || calledOwners[0] != OwnerHomeKey(ownerB) {
		t.Fatalf("expected only ownerB to be refreshed at T0, got %v", calledOwners)
	}
	mu.Unlock()

	// Step 1: Advance 5 minutes to T1 and refresh ONLY Family-A.
	env.clock.Add(int64(5 * time.Minute / time.Millisecond))
	t1 := env.now().UnixMilli()
	rwA, resA := postAdmin(AdminRequest{Action: "request-refresh", Family: strPtr("Family-A"), LedgerOnly: true})
	if rwA.Code != http.StatusOK {
		t.Fatalf("request-refresh Family-A failed: %d %s", rwA.Code, rwA.Body.String())
	}
	if resA.ServerTimeMs != t1 {
		t.Fatalf("AdminResult.ServerTimeMs = %d, want %d", resA.ServerTimeMs, t1)
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	if len(calledOwners) != 2 || calledOwners[1] != OwnerHomeKey(ownerA) {
		t.Fatalf("expected only ownerA to be refreshed at T1, got %v", calledOwners)
	}
	mu.Unlock()

	// Verify Family-A has T1 while Family-B retains its own T0 timestamps untouched.
	reps1 := getReports()
	if reps1.ServerTimeMs != t1 {
		t.Fatalf("AdminReports.ServerTimeMs = %d, want %d", reps1.ServerTimeMs, t1)
	}
	repByGroup := map[string]Report{}
	for _, r := range reps1.Reports {
		repByGroup[r.Group] = r
	}
	if repByGroup["Family-A"].RefreshRequestedAt != t1 || repByGroup["Family-A"].RefreshCompletedAt != t1 {
		t.Fatalf("unexpected Family-A timestamps: req=%d comp=%d want=%d",
			repByGroup["Family-A"].RefreshRequestedAt, repByGroup["Family-A"].RefreshCompletedAt, t1)
	}
	if repByGroup["Family-B"].RefreshRequestedAt != t0 || repByGroup["Family-B"].RefreshCompletedAt != t0 {
		t.Fatalf("Family-B timestamps were overwritten by Family-A: req=%d comp=%d want=%d",
			repByGroup["Family-B"].RefreshRequestedAt, repByGroup["Family-B"].RefreshCompletedAt, t0)
	}

	// Step 2: Advance clock by 5 minutes to T2 and refresh ONLY Family-B via /v1/agent/refresh.
	env.clock.Add(int64(5 * time.Minute / time.Millisecond))
	t2 := env.now().UnixMilli()
	rwAgentOK, parsedAgentOK := env.do(http.MethodPost, "/v1/agent/refresh", map[string]any{"family": "Family-B"}, nil, true)
	if rwAgentOK.Code != http.StatusOK {
		t.Fatalf("POST /v1/agent/refresh Family-B status=%d body=%s", rwAgentOK.Code, rwAgentOK.Body.String())
	}
	if gotSec, _ := parsedAgentOK["serverTime"].(float64); int64(gotSec) != env.now().Unix() {
		t.Fatalf("agentEnvelope.serverTime = %v, want %d (Unix seconds)", parsedAgentOK["serverTime"], env.now().Unix())
	}
	if gotMs, _ := parsedAgentOK["serverTimeMs"].(float64); int64(gotMs) != t2 {
		t.Fatalf("agentEnvelope.serverTimeMs = %v, want %d (Unix ms)", parsedAgentOK["serverTimeMs"], t2)
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Verify Family-A still has T1 and Family-B has T2 in both /v1/admin/reports and /v1/agent/families/{name}.
	reps2 := getReports()
	for _, r := range reps2.Reports {
		repByGroup[r.Group] = r
	}
	if repByGroup["Family-A"].RefreshRequestedAt != t1 || repByGroup["Family-A"].RefreshCompletedAt != t1 {
		t.Fatalf("Family-A timestamps overwritten by Family-B: req=%d comp=%d want=%d",
			repByGroup["Family-A"].RefreshRequestedAt, repByGroup["Family-A"].RefreshCompletedAt, t1)
	}
	if repByGroup["Family-B"].RefreshRequestedAt != t2 || repByGroup["Family-B"].RefreshCompletedAt != t2 {
		t.Fatalf("Family-B timestamps wrong: req=%d comp=%d want=%d",
			repByGroup["Family-B"].RefreshRequestedAt, repByGroup["Family-B"].RefreshCompletedAt, t2)
	}

	rwDetailA, detailA := env.do(http.MethodGet, "/v1/agent/families/Family-A", nil, nil, true)
	if rwDetailA.Code != http.StatusOK {
		t.Fatalf("GET /v1/agent/families/Family-A status=%d", rwDetailA.Code)
	}
	famA, _ := detailA["data"].(map[string]any)["family"].(map[string]any)
	if reqA, _ := famA["refreshRequestedAt"].(float64); int64(reqA) != t1 {
		t.Fatalf("agentFamilyDetail Family-A refreshRequestedAt = %v, want %d", famA["refreshRequestedAt"], t1)
	}
	if compA, _ := famA["refreshCompletedAt"].(float64); int64(compA) != t1 {
		t.Fatalf("agentFamilyDetail Family-A refreshCompletedAt = %v, want %d", famA["refreshCompletedAt"], t1)
	}

	rwDetailB, detailB := env.do(http.MethodGet, "/v1/agent/families/Family-B", nil, nil, true)
	if rwDetailB.Code != http.StatusOK {
		t.Fatalf("GET /v1/agent/families/Family-B status=%d", rwDetailB.Code)
	}
	famB, _ := detailB["data"].(map[string]any)["family"].(map[string]any)
	if reqB, _ := famB["refreshRequestedAt"].(float64); int64(reqB) != t2 {
		t.Fatalf("agentFamilyDetail Family-B refreshRequestedAt = %v, want %d", famB["refreshRequestedAt"], t2)
	}
	if compB, _ := famB["refreshCompletedAt"].(float64); int64(compB) != t2 {
		t.Fatalf("agentFamilyDetail Family-B refreshCompletedAt = %v, want %d", famB["refreshCompletedAt"], t2)
	}

	// Step 3: Immediately refresh Family-B again -> 429 cooldown_active with serverTime, serverTimeMs, and details.serverTimeMs.
	env.clock.Add(int64(30 * time.Second / time.Millisecond))
	t3 := env.now().UnixMilli()
	rwCool, parsedCool := env.do(http.MethodPost, "/v1/agent/refresh", map[string]any{"family": "Family-B"}, nil, true)
	if rwCool.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 cooldown_active, got %d: %s", rwCool.Code, rwCool.Body.String())
	}
	if gotSec, _ := parsedCool["serverTime"].(float64); int64(gotSec) != env.now().Unix() {
		t.Fatalf("429 serverTime = %v, want %d", parsedCool["serverTime"], env.now().Unix())
	}
	if gotMs, _ := parsedCool["serverTimeMs"].(float64); int64(gotMs) != t3 {
		t.Fatalf("429 serverTimeMs = %v, want %d", parsedCool["serverTimeMs"], t3)
	}
	errObj, _ := parsedCool["error"].(map[string]any)
	details, _ := errObj["details"].(map[string]any)
	if gotDetailMs, _ := details["serverTimeMs"].(float64); int64(gotDetailMs) != t3 {
		t.Fatalf("429 error.details.serverTimeMs = %v, want %d", details["serverTimeMs"], t3)
	}
	if gotCoolSec, _ := details["cooldownSeconds"].(float64); int64(gotCoolSec) != 150 {
		t.Fatalf("429 cooldownSeconds = %v, want 150", details["cooldownSeconds"])
	}
}
