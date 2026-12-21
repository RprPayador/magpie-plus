package family

import (
	"context"
	"encoding/json"
	"math"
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

const sampleVPSAgyJSON = `{
  "status": "SUCCESS",
  "command": {
    "name": "usage",
    "data": {
      "groups": [
        {
          "name": "Gemini",
          "buckets": [
            {
              "id": "gemini-5h",
              "name": "5 hours",
              "window": "5h",
              "remaining_fraction": 0.9583,
              "reset_time": "2026-12-21T05:30:00Z"
            },
            {
              "id": "gemini-weekly",
              "name": "7 days",
              "window": "weekly",
              "remaining_fraction": 0.9611,
              "reset_time": "2026-12-27T09:37:26Z"
            },
            {
              "id": "gemini-disabled",
              "name": "7 days",
              "window": "weekly",
              "remaining_fraction": 0.1,
              "disabled": true
            }
          ]
        },
        {
          "name": "Claude & GPT",
          "buckets": [
            {
              "id": "3p-5h",
              "name": "5 hours",
              "window": "5h",
              "remaining_fraction": 1.0,
              "reset_time": ""
            },
            {
              "id": "3p-weekly",
              "name": "7 days",
              "window": "weekly",
              "remaining_fraction": 0.875,
              "reset_time": "2026-12-27T09:37:26Z"
            }
          ]
        }
      ]
    }
  }
}`

func writeFakeOwnerCred(t *testing.T, homesDir, email string) {
	t.Helper()
	credDir := filepath.Join(homesDir, OwnerHomeKey(email), ".gemini", "antigravity-cli")
	if err := os.MkdirAll(credDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(credDir, "antigravity-oauth-token"), []byte("opaque-test-token"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestParseVPSAgyUsageJSONExactFloats(t *testing.T) {
	now := time.Date(2026, 12, 21, 0, 30, 0, 0, time.UTC)
	snaps, err := ParseVPSAgyUsageJSON("Family-A", []byte("notice: header line\n"+sampleVPSAgyJSON), now)
	if err != nil {
		t.Fatalf("ParseVPSAgyUsageJSON failed: %v", err)
	}
	if len(snaps) != 2 {
		t.Fatalf("want 2 pools, got %d: %+v", len(snaps), snaps)
	}
	gem := snaps[0]
	if gem.Family != "Family-A" || gem.Pool != "Gemini" || gem.Source != "vps-gcp-agy" {
		t.Fatalf("unexpected Gemini metadata: %+v", gem)
	}
	if gem.Used == nil || math.Abs(*gem.Used-3.89) > 1e-6 {
		t.Fatalf("Gemini weekly used want 3.89, got %v", gem.Used)
	}
	if gem.SessionUsed == nil || math.Abs(*gem.SessionUsed-4.17) > 1e-6 {
		t.Fatalf("Gemini 5h used want 4.17, got %v", gem.SessionUsed)
	}
	if gem.Read != now.UnixMilli() || gem.Reset <= 0 || gem.SessionReset <= 0 {
		t.Fatalf("unexpected timestamps on Gemini: read=%d reset=%d sReset=%d", gem.Read, gem.Reset, gem.SessionReset)
	}
	cg := snaps[1]
	if cg.Pool != "Claude & GPT" || cg.Used == nil || math.Abs(*cg.Used-12.5) > 1e-6 {
		t.Fatalf("unexpected Claude & GPT snapshot: %+v", cg)
	}
}

func TestVPSRefresherUnauthenticatedCooldownAndSerialJitter(t *testing.T) {
	homesDir := t.TempDir()
	ownerA := "owner-a@example.invalid"
	ownerB := "owner-b@example.invalid"
	ownerNoCred := "unauth@example.invalid"
	writeFakeOwnerCred(t, homesDir, ownerA)
	writeFakeOwnerCred(t, homesDir, ownerB)

	currentNow := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return currentNow
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		currentNow = currentNow.Add(d)
		nowMu.Unlock()
	}

	var calls atomic.Int32
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var sleepMu sync.Mutex
	var recordedSleeps []time.Duration
	var callOrder []string
	var orderMu sync.Mutex

	var doneMu sync.Mutex
	doneStatuses := map[string]FamilyRefreshStatus{}

	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:     "/usr/local/bin/agy",
		HomesDir:   homesDir,
		HTTPProxy:  "http://127.0.0.1:10820",
		SocksProxy: "socks5://127.0.0.1:10819",
		Now:        getNow,
		Sleep: func(_ context.Context, d time.Duration) error {
			sleepMu.Lock()
			recordedSleeps = append(recordedSleeps, d)
			sleepMu.Unlock()
			return nil
		},
		RunAgy: func(_ context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error) {
			if httpProxy != "http://127.0.0.1:10820" || socksProxy != "socks5://127.0.0.1:10819" {
				t.Errorf("unexpected proxy env: http=%q socks=%q", httpProxy, socksProxy)
			}
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
			calls.Add(1)
			orderMu.Lock()
			callOrder = append(callOrder, filepath.Base(homeDir))
			orderMu.Unlock()
			inFlight.Add(-1)
			return []byte(sampleVPSAgyJSON), nil
		},
	}, func(fam string, snaps []QuotaSnapshot, status FamilyRefreshStatus) {
		doneMu.Lock()
		doneStatuses[fam] = status
		doneMu.Unlock()
	})

	// 1. Unauthenticated owner must be skipped immediately without calling agy.
	stUnauth, queued := refresher.Enqueue("Fam-NoCred", ownerNoCred, "manual", nil)
	if queued || stUnauth.Mode != "unauthenticated" || !stUnauth.NeedsLogin ||
		!strings.Contains(stUnauth.Message, `family-owner-login -Email `+ownerNoCred) {
		t.Fatalf("unexpected unauthenticated status: queued=%v st=%+v", queued, stUnauth)
	}
	if calls.Load() != 0 {
		t.Fatalf("unauthenticated owner invoked agy %d times", calls.Load())
	}

	// 2. Two authenticated owners enqueued together must run serially (maxInFlight == 1)
	//    with random jitter strictly inside [8s, 12s].
	stA, qA := refresher.Enqueue("Fam-A", ownerA, "manual", nil)
	stB, qB := refresher.Enqueue("Fam-B", ownerB, "manual", nil)
	if !qA || !qB || !stA.Refreshing || !stB.Refreshing {
		t.Fatalf("expected both owners queued: qA=%v qB=%v stA=%+v stB=%+v", qA, qB, stA, stB)
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("want 2 agy calls, got %d", calls.Load())
	}
	if maxInFlight.Load() != 1 {
		t.Fatalf("single-flight violated: maxInFlight=%d", maxInFlight.Load())
	}
	sleepMu.Lock()
	sleeps := append([]time.Duration(nil), recordedSleeps...)
	sleepMu.Unlock()
	if len(sleeps) != 1 || sleeps[0] < 8*time.Second || sleeps[0] > 12*time.Second {
		t.Fatalf("expected 1 jitter sleep in [8s,12s], got %v", sleeps)
	}
	doneMu.Lock()
	if doneStatuses["Fam-A"].Mode != "live-agy" || doneStatuses["Fam-A"].Source != "vps-gcp-agy" {
		t.Fatalf("unexpected Fam-A done status: %+v", doneStatuses["Fam-A"])
	}
	doneMu.Unlock()

	// 3. Manual cooldown (3m = 180s): re-trigger at +60s must return cooldown and NOT call agy.
	advance(60 * time.Second)
	stCool, qCool := refresher.Enqueue("Fam-A", ownerA, "manual", &FamilyRefreshStatus{Mode: "live-agy", Source: "vps-gcp-agy"})
	if qCool || !stCool.Cooldown || stCool.CooldownUntil <= getNow().UnixMilli() {
		t.Fatalf("expected cooldown status at +60s: queued=%v st=%+v", qCool, stCool)
	}
	if calls.Load() != 2 {
		t.Fatalf("cooldown failed to suppress agy call: calls=%d", calls.Load())
	}

	// 4. After 3m (+121s more => 181s total), manual trigger succeeds again.
	advance(121 * time.Second)
	_, qAfter := refresher.Enqueue("Fam-A", ownerA, "manual", nil)
	if !qAfter {
		t.Fatal("expected manual trigger allowed after 3m cooldown")
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Fatalf("want 3 agy calls after cooldown expiry, got %d", calls.Load())
	}

	// 5. Usage-event cooldown (15m = 900s): blocked at +5m, allowed at +15m1s.
	advance(5 * time.Minute)
	stUsageCool, qUsageCool := refresher.Enqueue("Fam-A", ownerA, "usage_event", nil)
	if qUsageCool || !stUsageCool.Cooldown {
		t.Fatalf("usage_event should be in 15m cooldown at +5m: queued=%v st=%+v", qUsageCool, stUsageCool)
	}
	advance(10*time.Minute + time.Second)
	_, qUsageOk := refresher.Enqueue("Fam-A", ownerA, "usage_event", nil)
	if !qUsageOk {
		t.Fatal("usage_event should be allowed after 15m cooldown")
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 4 {
		t.Fatalf("want 4 agy calls after 15m usage_event cooldown, got %d", calls.Load())
	}
}

func TestBehindUsageAntiMisalignedDivisionAndLazyTriggers(t *testing.T) {
	dir := t.TempDir()
	homesDir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}

	owner := "owner@example.invalid"
	fam := "Family-A"
	saveAdmin := func(req AdminRequest) AdminResult {
		t.Helper()
		req.Revision = manager.book.Revision
		res, err := manager.handle(req)
		if err != nil {
			t.Fatal(req.Action, err)
		}
		return res
	}
	saveAdmin(AdminRequest{Action: "create", Name: fam, OwnerEmail: strPtr(owner)})
	saveAdmin(AdminRequest{
		Action: "add", Email: "alice@example.invalid", Family: &fam,
		Source: "web", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01"},
	})

	baseTime := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	curTime := baseTime
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	setClock := func(ts time.Time) {
		clockMu.Lock()
		curTime = ts
		clockMu.Unlock()
	}
	manager.service.Now = nowFn

	resetMS := baseTime.Add(3 * 24 * time.Hour).UnixMilli()
	startMS := resetMS - weekMS
	aliceAccess := grant{group: manager.service.groups[fam], writer: "alice@example.invalid"}

	// At T0 (10:00): Alice has spent $20, official quota is 20% used => true full window = $100.
	t0MS := baseTime.UnixMilli()
	used20 := 20.0
	w1 := Window{
		Pool:   "Gemini",
		Codes:  []string{"0123456789abcdef"},
		Read:   t0MS,
		Reset:  resetMS,
		Used:   &used20,
		Last:   t0MS,
		AtRead: 20.0,
		Amount: Amount{Input: 10, Output: 6, Cache: 4, Models: []ModelAmount{{Model: "gemini-4-neon", Amount: Amount{Input: 10, Output: 6, Cache: 4}}}},
	}
	if err := manager.service.save(aliceAccess, Snapshot{Basis: Basis, At: t0MS, Windows: []Window{w1}}, startMS); err != nil {
		t.Fatal(err)
	}

	// At T0 + 25m (10:25): Alice spends another $20 (total $40), while official quota reading is STILL T0 (20%)!
	// Because QuotaReadAt = 10:00 and LastUsageAt = 10:25 (lag = 1500s > 60s), QuotaBehindUsage MUST be true.
	t1 := baseTime.Add(25 * time.Minute)
	setClock(t1)
	t1MS := t1.UnixMilli()
	w2 := Window{
		Pool:   "Gemini",
		Codes:  []string{"0123456789abcdef"},
		Read:   t0MS, // stale official quota timestamp!
		Reset:  resetMS,
		Used:   &used20,
		Last:   t1MS,
		AtRead: 20.0, // aligned spend as of Read (T0)
		Amount: Amount{Input: 20, Output: 12, Cache: 8, Models: []ModelAmount{{Model: "gemini-4-neon", Amount: Amount{Input: 20, Output: 12, Cache: 8}}}},
	}
	if err := manager.service.save(aliceAccess, Snapshot{Basis: Basis, At: t1MS, Windows: []Window{w2}}, startMS); err != nil {
		t.Fatal(err)
	}

	// Attach VPS refresher BEFORE signing in owner => reports must show unauthenticated and never invoke agy.
	var agyCalls atomic.Int32
	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:   "/usr/local/bin/agy",
		HomesDir: homesDir,
		Now:      nowFn,
		Sleep:    func(context.Context, time.Duration) error { return nil },
		RunAgy: func(context.Context, string, string, string, string) ([]byte, error) {
			agyCalls.Add(1)
			return []byte(sampleVPSAgyJSON), nil
		},
	}, manager.onVPSRefreshDone)
	manager.SetVPSRefresher(refresher)

	srv := httptest.NewServer(manager)
	defer srv.Close()
	client := Client{base: srv.URL, admin: manager.key, view: viewerKey(manager.key)}

	reps, err := client.Reports(t.Context())
	if err != nil || len(reps.Reports) != 1 || len(reps.Reports[0].Pools) != 1 {
		t.Fatalf("unexpected reports: %v %+v", err, reps)
	}
	pool := reps.Reports[0].Pools[0]

	// Verify Layer 1 metadata & anti-misaligned division.
	if !pool.QuotaBehindUsage || pool.QuotaReadAt != baseTime.Unix() || pool.LastUsageAt != t1.Unix() || pool.QuotaLagSeconds != 1500 {
		t.Fatalf("unexpected alignment fields: behind=%v readAt=%d lastUsageAt=%d lag=%d",
			pool.QuotaBehindUsage, pool.QuotaReadAt, pool.LastUsageAt, pool.QuotaLagSeconds)
	}
	if pool.QuotaSource != "member" {
		t.Fatalf("expected quotaSource=member, got %q", pool.QuotaSource)
	}
	// Full window MUST be $20 / 0.20 = $100 (NOT $40 / 0.20 = $200!), so Alice ($40) WindowPct MUST be 40% (NOT 20%)!
	alice := pool.Members[0]
	if alice.WindowPct == nil || math.Abs(*alice.WindowPct-40.0) > 0.2 {
		t.Fatalf("anti-misaligned division failed: alice WindowPct want 40%%, got %+v (atRead=%v estimate=%v)",
			alice.WindowPct, pool.AtRead, pool.Estimate)
	}
	// Unauthenticated owner must report unauthenticated in both report.RefreshStatus and reps.RefreshStatuses.
	if reps.RefreshStatuses[fam].Mode != "unauthenticated" || agyCalls.Load() != 0 {
		t.Fatalf("expected unauthenticated with 0 agy calls, got status=%+v calls=%d", reps.RefreshStatuses[fam], agyCalls.Load())
	}

	// Verify Case B: when QuotaBehindUsage == true and AtRead == 0 (no aligned point), resolveFullWindowUSD refuses division!
	poolNoAtRead := Pool{
		Name:             "Gemini",
		Used:             floatPtr(20),
		QuotaReadAt:      baseTime.Unix(),
		LastUsageAt:      t1.Unix(),
		QuotaBehindUsage: true,
		QuotaLagSeconds:  1500,
		Total:            Amount{Input: 20, Output: 12, Cache: 8},
	}
	if fullUSD, basis := resolveFullWindowUSD(&poolNoAtRead); fullUSD != 0 || basis != "" {
		t.Fatalf("expected 0 when behind usage without AtRead, got %v (%q)", fullUSD, basis)
	}

	// Now sign in owner on VPS => GET /v1/admin/reports detects QuotaBehindUsage and triggers non-blocking behind_usage refresh!
	writeFakeOwnerCred(t, homesDir, owner)
	reps2, err := client.Reports(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if reps2.RefreshStatuses[fam].Reason != "behind_usage" || !reps2.RefreshStatuses[fam].Refreshing {
		t.Fatalf("expected non-blocking behind_usage refresh trigger, got %+v", reps2.RefreshStatuses[fam])
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if agyCalls.Load() != 1 {
		t.Fatalf("expected 1 agy call after behind_usage trigger, got %d", agyCalls.Load())
	}

	// After VPS refresh finishes at t1, quota_snapshots has vps-gcp-agy at t1 => QuotaBehindUsage is now false!
	reps3, err := client.Reports(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p3 := reps3.Reports[0].Pools[0]
	if p3.QuotaBehindUsage || p3.QuotaSource != "vps-gcp-agy" {
		t.Fatalf("expected aligned vps-gcp-agy pool after refresh, got behind=%v src=%q", p3.QuotaBehindUsage, p3.QuotaSource)
	}
	// Reading fresh report must NOT trigger another agy call.
	if agyCalls.Load() != 1 {
		t.Fatalf("fresh report should not re-trigger agy: calls=%d", agyCalls.Load())
	}

	// Advance 35 minutes (>30m stale threshold) => GET /v1/admin/reports triggers lazy "stale" refresh!
	setClock(t1.Add(35 * time.Minute))
	reps4, err := client.Reports(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if reps4.RefreshStatuses[fam].Reason != "stale" || !reps4.RefreshStatuses[fam].Refreshing {
		t.Fatalf("expected stale lazy refresh trigger after 35m, got %+v", reps4.RefreshStatuses[fam])
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if agyCalls.Load() != 2 {
		t.Fatalf("expected 2 agy calls after stale trigger, got %d", agyCalls.Load())
	}

	// Member new usage event (deltaUSD > 0) within 15m cooldown must NOT trigger; after 15m DOES trigger!
	t2 := nowFn().Add(5 * time.Minute)
	setClock(t2)
	w3 := w2
	w3.Last = t2.UnixMilli()
	w3.Input += 5.0
	if err := manager.service.save(aliceAccess, Snapshot{Basis: Basis, At: t2.UnixMilli(), Windows: []Window{w3}}, startMS); err != nil {
		t.Fatal(err)
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if agyCalls.Load() != 2 {
		t.Fatalf("usage event within 15m cooldown should not trigger agy: calls=%d", agyCalls.Load())
	}

	t3 := nowFn().Add(11 * time.Minute) // total 16m since last run
	setClock(t3)
	w4 := w3
	w4.Last = t3.UnixMilli()
	w4.Input += 5.0
	if err := manager.service.save(aliceAccess, Snapshot{Basis: Basis, At: t3.UnixMilli(), Windows: []Window{w4}}, startMS); err != nil {
		t.Fatal(err)
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if agyCalls.Load() != 3 {
		t.Fatalf("usage event after 15m cooldown should trigger agy: calls=%d", agyCalls.Load())
	}

	// Verify POST /v1/admin request-refresh works and returns refreshStatuses.
	reqBody := `{"action":"request-refresh","ledgerOnly":true}`
	req := httptest.NewRequest(http.MethodPost, srv.URL+"/v1/admin", strings.NewReader(reqBody))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Authorization", "Bearer "+manager.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", adminMediaType)
	rw := httptest.NewRecorder()
	manager.ServeHTTP(rw, req)
	if rw.Code != http.StatusOK {
		t.Fatalf("request-refresh status %d", rw.Code)
	}
	var adminRes AdminResult
	if err := json.Unmarshal(rw.Body.Bytes(), &adminRes); err != nil {
		t.Fatal(err)
	}
	if st, ok := adminRes.RefreshStatuses[fam]; !ok || !st.Cooldown {
		t.Fatalf("expected cooldown status in request-refresh AdminResult, got %+v", adminRes.RefreshStatuses)
	}

	// Legacy memberReport (/v1/check) remains backward compatible without new Pool alignment keys.
	mr, err := manager.service.memberReport(aliceAccess, nowFn(), false)
	if err != nil {
		t.Fatal(err)
	}
	rawMR, err := json.Marshal(mr)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawMR), "quotaBehindUsage") || strings.Contains(string(rawMR), "refreshStatuses") {
		t.Fatalf("legacy memberReport leaked new admin fields: %s", string(rawMR))
	}
}
