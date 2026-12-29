package family

import (
	"context"
	"encoding/json"
	"errors"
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

	// Verify Case B: when QuotaBehindUsage == true and AtRead == 0 (no aligned point),
	// Tier 3 (live_total) still computes a full-window estimate and flags bias=high ("可能偏高 · 额度落后于用量").
	poolNoAtRead := Pool{
		Name:             "Gemini",
		Used:             floatPtr(20),
		Coverage:         "complete",
		QuotaReadAt:      baseTime.Unix(),
		LastUsageAt:      t1.Unix(),
		QuotaBehindUsage: true,
		QuotaLagSeconds:  1500,
		Total:            Amount{Input: 20, Output: 12, Cache: 8},
	}
	resNoAtRead := (*Server)(nil).resolvePoolEstimateLocal(fam, &poolNoAtRead)
	if resNoAtRead.Value != 200 || resNoAtRead.Basis != EstimateBasisLiveTotal || resNoAtRead.Bias != EstimateBiasHigh || resNoAtRead.Note != "可能偏高 · 额度落后于用量" {
		t.Fatalf("expected Tier 3 live_total estimate 200 with bias=high when behind usage without AtRead, got %+v", resNoAtRead)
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

func TestVPSAutoRefreshEnvConfig(t *testing.T) {
	homesDir := t.TempDir()
	t.Setenv("AGY_BIN", "/usr/local/bin/agy")
	t.Setenv("AGY_HOMES_DIR", homesDir)

	// 1. Defaults: 1h interval, 50m fresh window.
	t.Setenv("FAMILY_VPS_AUTO_REFRESH_INTERVAL", "")
	t.Setenv("FAMILY_VPS_AUTO_REFRESH_FRESH_WINDOW", "")
	r := NewVPSRefresherFromEnv(nil)
	if r == nil || r.cfg.AutoRefreshDisabled || r.cfg.AutoRefreshInterval != time.Hour || r.cfg.AutoRefreshFreshWindow != 50*time.Minute {
		t.Fatalf("unexpected default auto-refresh config: %+v", r.cfg)
	}
	info := r.AutoRefreshInfo()
	if !info.VPSEnabled || !info.Enabled || info.IntervalSeconds != 3600 || info.FreshWindowSeconds != 3000 || info.Strategy != "hourly-lazy-dedup" {
		t.Fatalf("unexpected AutoRefreshInfo: %+v", info)
	}

	// 2. Minimum clamp: 5m -> 15m interval, derived fresh window = 5m (interval - 10m).
	t.Setenv("FAMILY_VPS_AUTO_REFRESH_INTERVAL", "5m")
	t.Setenv("FAMILY_VPS_AUTO_REFRESH_FRESH_WINDOW", "")
	rClamp := NewVPSRefresherFromEnv(nil)
	if rClamp.cfg.AutoRefreshDisabled || rClamp.cfg.AutoRefreshInterval != 15*time.Minute || rClamp.cfg.AutoRefreshFreshWindow != 5*time.Minute {
		t.Fatalf("expected 15m clamp with 5m fresh window, got interval=%s fresh=%s disabled=%v",
			rClamp.cfg.AutoRefreshInterval, rClamp.cfg.AutoRefreshFreshWindow, rClamp.cfg.AutoRefreshDisabled)
	}

	// 3. Explicit custom fresh window preserved.
	t.Setenv("FAMILY_VPS_AUTO_REFRESH_INTERVAL", "2h")
	t.Setenv("FAMILY_VPS_AUTO_REFRESH_FRESH_WINDOW", "40m")
	rCustom := NewVPSRefresherFromEnv(nil)
	if rCustom.cfg.AutoRefreshInterval != 2*time.Hour || rCustom.cfg.AutoRefreshFreshWindow != 40*time.Minute {
		t.Fatalf("custom env override not respected: interval=%s fresh=%s",
			rCustom.cfg.AutoRefreshInterval, rCustom.cfg.AutoRefreshFreshWindow)
	}

	// 4. Disabled when set to 0.
	t.Setenv("FAMILY_VPS_AUTO_REFRESH_INTERVAL", "0")
	rOff := NewVPSRefresherFromEnv(nil)
	if !rOff.cfg.AutoRefreshDisabled || rOff.cfg.AutoRefreshInterval != 0 {
		t.Fatalf("expected disabled when interval=0, got %+v", rOff.cfg)
	}
	if rOff.StartAutoRefresh(t.Context(), func() []VPSAutoRefreshCandidate { return nil }) {
		t.Fatal("StartAutoRefresh must return false when disabled")
	}
	if offInfo := rOff.AutoRefreshInfo(); offInfo.Enabled || offInfo.Strategy != "on-demand-only" {
		t.Fatalf("unexpected disabled info: %+v", offInfo)
	}
}

func TestVPSHourlyAutoRefreshLazyDedupAndBackoff(t *testing.T) {
	dir := t.TempDir()
	homesDir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}

	ownerFresh := "fresh@example.invalid"
	ownerIdle := "idle@example.invalid"
	ownerStale2 := "stale2@example.invalid"
	ownerUnauth := "unauth@example.invalid"
	ownerEmpty := "empty@example.invalid"
	ownerFlaky := "flaky@example.invalid"
	for _, em := range []string{ownerFresh, ownerIdle, ownerStale2, ownerEmpty, ownerFlaky} {
		writeFakeOwnerCred(t, homesDir, em)
	}

	saveAdmin := func(req AdminRequest) {
		t.Helper()
		req.Revision = manager.book.Revision
		if _, err := manager.handle(req); err != nil {
			t.Fatal(req.Action, err)
		}
	}
	addCustomer := func(fam, email string) {
		t.Helper()
		f := fam
		saveAdmin(AdminRequest{
			Action: "add", Email: email, Family: &f,
			Source: "web", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01", Fen: 5000},
		})
	}

	saveAdmin(AdminRequest{Action: "create", Name: "Fam-Fresh", OwnerEmail: strPtr(ownerFresh)})
	addCustomer("Fam-Fresh", "m1@example.invalid")

	saveAdmin(AdminRequest{Action: "create", Name: "Fam-StaleIdle", OwnerEmail: strPtr(ownerIdle)})
	addCustomer("Fam-StaleIdle", "m2@example.invalid")

	saveAdmin(AdminRequest{Action: "create", Name: "Fam-Stale2", OwnerEmail: strPtr(ownerStale2)})
	addCustomer("Fam-Stale2", "m3@example.invalid")

	saveAdmin(AdminRequest{Action: "create", Name: "Fam-Unauth", OwnerEmail: strPtr(ownerUnauth)})
	addCustomer("Fam-Unauth", "m4@example.invalid")

	// Fam-Empty has authenticated owner but ZERO customers and ZERO active usage.
	saveAdmin(AdminRequest{Action: "create", Name: "Fam-Empty", OwnerEmail: strPtr(ownerEmpty)})

	baseTime := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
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

	// Seed Fam-Fresh with a live vps-gcp-agy snapshot 30m ago (< 50m fresh window).
	// Seed Fam-StaleIdle with a live vps-gcp-agy snapshot 55m ago (>= 50m fresh window) and NO new usage (quotaBehindUsage=false).
	resetMS := baseTime.Add(5 * 24 * time.Hour).UnixMilli()
	used10 := 10.0
	used20 := 20.0
	seedStore := mergeQuotaSnapshots(quotaSnapshotStore{}, []QuotaSnapshot{
		{Family: "Fam-Fresh", Pool: "Gemini", Used: &used10, Reset: resetMS, Read: baseTime.Add(-30 * time.Minute).UnixMilli(), Source: vpsQuotaSource},
		{Family: "Fam-StaleIdle", Pool: "Gemini", Used: &used20, Reset: resetMS, Read: baseTime.Add(-55 * time.Minute).UnixMilli(), Source: vpsQuotaSource},
	})
	if err := writeQuotaSnapshots(dir, seedStore); err != nil {
		t.Fatal(err)
	}

	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var callMu sync.Mutex
	calledHomes := map[string]int{}
	failHomes := map[string]bool{}
	var sleepMu sync.Mutex
	var jitterSleeps []time.Duration

	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:                 "/usr/local/bin/agy",
		HomesDir:               homesDir,
		AutoRefreshInterval:    time.Hour,
		AutoRefreshFreshWindow: 50 * time.Minute,
		Now:                    nowFn,
		Sleep: func(_ context.Context, d time.Duration) error {
			sleepMu.Lock()
			jitterSleeps = append(jitterSleeps, d)
			sleepMu.Unlock()
			return nil
		},
		RunAgy: func(_ context.Context, _ string, homeDir, _, _ string) ([]byte, error) {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(10 * time.Millisecond)
			key := filepath.Base(homeDir)
			callMu.Lock()
			calledHomes[key]++
			shouldFail := failHomes[key]
			callMu.Unlock()
			inFlight.Add(-1)
			if shouldFail {
				return nil, context.DeadlineExceeded
			}
			return []byte(sampleVPSAgyJSON), nil
		},
	}, manager.onVPSRefreshDone)
	manager.SetVPSRefresher(refresher)

	// Sweep 1 at baseTime:
	// - Fam-Fresh (30m old < 50m): skipped_fresh
	// - Fam-Unauth: skipped_unauth
	// - Fam-Empty: skipped_idle
	// - Fam-StaleIdle (55m old >= 50m, idle) & Fam-Stale2 (never read): queued & executed serially!
	stats := manager.RunAutoRefreshSweep()
	if stats.Evaluated != 5 || stats.Queued != 2 || stats.SkippedFresh != 1 ||
		stats.SkippedUnauthenticated != 1 || stats.SkippedInactive != 1 || stats.SkippedBusyOrBackoff != 0 {
		t.Fatalf("unexpected sweep 1 stats: %+v", stats)
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if maxInFlight.Load() != 1 {
		t.Fatalf("expected serial execution (maxInFlight=1), got %d", maxInFlight.Load())
	}
	sleepMu.Lock()
	sleeps := append([]time.Duration(nil), jitterSleeps...)
	sleepMu.Unlock()
	if len(sleeps) != 1 || sleeps[0] < 8*time.Second || sleeps[0] > 12*time.Second {
		t.Fatalf("expected 1 serial stagger sleep in [8s,12s], got %v", sleeps)
	}
	callMu.Lock()
	if calledHomes[OwnerHomeKey(ownerFresh)] != 0 ||
		calledHomes[OwnerHomeKey(ownerUnauth)] != 0 ||
		calledHomes[OwnerHomeKey(ownerEmpty)] != 0 ||
		calledHomes[OwnerHomeKey(ownerIdle)] != 1 ||
		calledHomes[OwnerHomeKey(ownerStale2)] != 1 {
		t.Fatalf("unexpected call counts after sweep 1: %+v", calledHomes)
	}
	callMu.Unlock()

	// Sweep 2 at +10m: Fam-Fresh is 40m old (<50m), Fam-StaleIdle & Fam-Stale2 are 10m old (<50m) => ALL fresh!
	setClock(baseTime.Add(10 * time.Minute))
	stats2 := manager.RunAutoRefreshSweep()
	if stats2.Queued != 0 || stats2.SkippedFresh != 3 {
		t.Fatalf("expected all 3 active authed families skipped as fresh, got %+v", stats2)
	}

	// Verify failure backoff: add Fam-Flaky whose agy call fails.
	saveAdmin(AdminRequest{Action: "create", Name: "Fam-Flaky", OwnerEmail: strPtr(ownerFlaky)})
	addCustomer("Fam-Flaky", "m5@example.invalid")
	callMu.Lock()
	failHomes[OwnerHomeKey(ownerFlaky)] = true
	callMu.Unlock()

	// Advance to +25m: Fam-Fresh is now 55m old (>=50m), Fam-Flaky has no live read => both queued.
	setClock(baseTime.Add(25 * time.Minute))
	stats3 := manager.RunAutoRefreshSweep()
	if stats3.Queued != 2 {
		t.Fatalf("expected Fam-Fresh and Fam-Flaky queued at +25m, got %+v", stats3)
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Fam-Flaky failed once -> backed off for 1h30m (skips next +1h sweep!).
	// Advance +1h from +25m => +1h25m (Fam-Flaky failed 1h ago, still inside 1h30m backoff!).
	setClock(baseTime.Add(85 * time.Minute))
	stats4 := manager.RunAutoRefreshSweep()
	if stats4.SkippedBusyOrBackoff != 1 {
		t.Fatalf("expected Fam-Flaky skipped by failure backoff at +1h, got %+v", stats4)
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	callMu.Lock()
	flakyCallsBefore := calledHomes[OwnerHomeKey(ownerFlaky)]
	callMu.Unlock()
	if flakyCallsBefore != 1 {
		t.Fatalf("backed-off owner should not have been retried at +1h: calls=%d", flakyCallsBefore)
	}

	// Advance past 1h30m backoff (+2h from failure => +145m total) and heal Fam-Flaky => retries & clears backoff!
	callMu.Lock()
	failHomes[OwnerHomeKey(ownerFlaky)] = false
	callMu.Unlock()
	setClock(baseTime.Add(145 * time.Minute))
	stats5 := manager.RunAutoRefreshSweep()
	if stats5.SkippedBusyOrBackoff != 0 || stats5.Queued < 1 {
		t.Fatalf("expected Fam-Flaky retried after backoff expiry, got %+v", stats5)
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	callMu.Lock()
	flakyCallsAfter := calledHomes[OwnerHomeKey(ownerFlaky)]
	callMu.Unlock()
	if flakyCallsAfter != 2 {
		t.Fatalf("expected Fam-Flaky retried once after backoff, got %d", flakyCallsAfter)
	}
}

func TestVPSHourlyOfficialObservationsAndOverview(t *testing.T) {
	dir := t.TempDir()
	homesDir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}

	owner := "owner@example.invalid"
	fam := "Family-Obs"
	writeFakeOwnerCred(t, homesDir, owner)

	saveAdmin := func(req AdminRequest) {
		t.Helper()
		req.Revision = manager.book.Revision
		if _, err := manager.handle(req); err != nil {
			t.Fatal(req.Action, err)
		}
	}
	saveAdmin(AdminRequest{Action: "create", Name: fam, OwnerEmail: strPtr(owner)})
	saveAdmin(AdminRequest{
		Action: "add", Email: "alice@example.invalid", Family: &fam,
		Source: "web", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01", Fen: 9900},
	})

	baseTime := time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC)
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

	// Simulate 3 hourly official readings:
	// Hour 0: 3.89% used, Hour 1: STILL 3.89% used (unchanged!), Hour 2: 15.0% used (drifted during idle!)
	var callIdx atomic.Int32
	jsonWithRem := func(rem string) []byte {
		return []byte(strings.Replace(sampleVPSAgyJSON, `"remaining_fraction": 0.9611`, `"remaining_fraction": `+rem, 1))
	}

	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:                 "/usr/local/bin/agy",
		HomesDir:               homesDir,
		AutoRefreshInterval:    time.Hour,
		AutoRefreshFreshWindow: 50 * time.Minute,
		Now:                    nowFn,
		Sleep:                  func(context.Context, time.Duration) error { return nil },
		RunAgy: func(context.Context, string, string, string, string) ([]byte, error) {
			idx := callIdx.Add(1)
			switch idx {
			case 1, 2:
				return jsonWithRem("0.9611"), nil // 3.89% used twice across two hours
			default:
				return jsonWithRem("0.8500"), nil // 15.0% used on hour 2
			}
		},
	}, manager.onVPSRefreshDone)
	manager.SetVPSRefresher(refresher)

	for hour := 0; hour < 3; hour++ {
		setClock(baseTime.Add(time.Duration(hour) * time.Hour))
		st := manager.RunAutoRefreshSweep()
		if st.Queued != 1 {
			t.Fatalf("hour %d expected queued=1, got %+v", hour, st)
		}
		if err := refresher.WaitIdle(t.Context()); err != nil {
			t.Fatal(err)
		}
	}

	// Verify quota-official-*.jsonl recorded all 3 hourly observations with zero PII.
	obsPath := officialQuotaPath(dir, fam, "Gemini")
	rawJSONL, err := os.ReadFile(obsPath)
	if err != nil {
		t.Fatalf("expected official history file %s: %v", obsPath, err)
	}
	if lines := strings.Count(string(rawJSONL), "\n"); lines != 3 {
		t.Fatalf("expected 3 hourly official lines (including unchanged used%%), got %d:\n%s", lines, string(rawJSONL))
	}
	if strings.Contains(string(rawJSONL), "example.invalid") {
		t.Fatalf("official history leaked email PII: %s", string(rawJSONL))
	}

	// Verify strict DisallowUnknownFields Client.Reports() succeeds and exposes all 3 official observations!
	srv := httptest.NewServer(manager)
	defer srv.Close()
	client := Client{base: srv.URL, admin: manager.key, view: viewerKey(manager.key)}
	reps, err := client.Reports(t.Context())
	if err != nil || len(reps.Reports) != 1 {
		t.Fatalf("strict Client.Reports failed: %v", err)
	}
	var gemPool *Pool
	for i := range reps.Reports[0].Pools {
		if reps.Reports[0].Pools[i].Name == "Gemini" {
			gemPool = &reps.Reports[0].Pools[i]
			break
		}
	}
	if gemPool == nil || len(gemPool.Observations) != 3 {
		t.Fatalf("expected 3 Gemini observations in strict report, got %+v", gemPool)
	}
	if math.Abs(gemPool.Observations[0].Used-3.89) > 1e-4 ||
		math.Abs(gemPool.Observations[1].Used-3.89) > 1e-4 ||
		math.Abs(gemPool.Observations[2].Used-15.0) > 1e-4 {
		t.Fatalf("unexpected official observation series: %+v", gemPool.Observations)
	}

	// Verify /v1/agent/overview exposes autoRefresh cadence & sweep metadata cleanly.
	req := httptest.NewRequest(http.MethodGet, srv.URL+"/v1/agent/overview", nil)
	req.RemoteAddr = "127.0.0.1:45678"
	req.Header.Set("Authorization", "Bearer "+manager.key)
	rw := httptest.NewRecorder()
	manager.ServeHTTP(rw, req)
	if rw.Code != http.StatusOK {
		t.Fatalf("overview status %d: %s", rw.Code, rw.Body.String())
	}
	var ov struct {
		OK   bool `json:"ok"`
		Data struct {
			AutoRefresh VPSAutoRefreshInfo `json:"autoRefresh"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rw.Body.Bytes(), &ov); err != nil || !ov.OK {
		t.Fatalf("unmarshal overview failed: %v", err)
	}
	ar := ov.Data.AutoRefresh
	if !ar.VPSEnabled || !ar.Enabled || ar.IntervalSeconds != 3600 || ar.FreshWindowSeconds != 3000 ||
		ar.Strategy != "hourly-lazy-dedup" || ar.Evaluated != 1 || ar.Queued != 1 {
		t.Fatalf("unexpected overview autoRefresh metadata: %+v", ar)
	}
}

func TestVPSAutoRefreshLoopContextCancellation(t *testing.T) {
	dir := t.TempDir()
	homesDir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	owner := "loop@example.invalid"
	fam := "Fam-Loop"
	writeFakeOwnerCred(t, homesDir, owner)
	reqCreate := AdminRequest{Action: "create", Name: fam, OwnerEmail: strPtr(owner), Revision: manager.book.Revision}
	if _, err := manager.handle(reqCreate); err != nil {
		t.Fatal(err)
	}
	reqAdd := AdminRequest{
		Action: "add", Email: "member@example.invalid", Family: &fam,
		Source: "web", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01", Fen: 1000},
		Revision: manager.book.Revision,
	}
	if _, err := manager.handle(reqAdd); err != nil {
		t.Fatal(err)
	}

	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	manager.service.Now = nowFn

	tickCh := make(chan struct{})
	sleepHit := make(chan time.Duration, 4)
	var agyCalls atomic.Int32

	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:                 "/usr/local/bin/agy",
		HomesDir:               homesDir,
		AutoRefreshInterval:    time.Hour,
		AutoRefreshFreshWindow: 50 * time.Minute,
		Now:                    nowFn,
		Sleep: func(ctx context.Context, d time.Duration) error {
			select {
			case sleepHit <- d:
			default:
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-tickCh:
				return nil
			}
		},
		RunAgy: func(context.Context, string, string, string, string) ([]byte, error) {
			agyCalls.Add(1)
			return []byte(sampleVPSAgyJSON), nil
		},
	}, manager.onVPSRefreshDone)
	manager.SetVPSRefresher(refresher)

	ctx, cancel := context.WithCancel(t.Context())
	if !manager.StartAutoRefresh(ctx) {
		t.Fatal("StartAutoRefresh returned false")
	}
	// Starting twice must be a no-op.
	if manager.StartAutoRefresh(ctx) {
		t.Fatal("second StartAutoRefresh should be a no-op")
	}

	// First sweep runs immediately (startupDelay=0) and enters Sleep(1h).
	select {
	case d := <-sleepHit:
		if d != time.Hour {
			t.Fatalf("expected 1h loop sleep, got %s", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first auto-refresh loop sleep")
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if agyCalls.Load() != 1 {
		t.Fatalf("want 1 agy call after startup sweep, got %d", agyCalls.Load())
	}

	// Advance clock by 1h and trigger next tick => second sweep runs!
	clockMu.Lock()
	curTime = curTime.Add(time.Hour)
	clockMu.Unlock()
	tickCh <- struct{}{}

	select {
	case d := <-sleepHit:
		if d != time.Hour {
			t.Fatalf("expected second 1h loop sleep, got %s", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for second auto-refresh loop sleep")
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if agyCalls.Load() != 2 {
		t.Fatalf("want 2 agy calls after hourly tick, got %d", agyCalls.Load())
	}

	// Cancel context => goroutine must exit cleanly without leak.
	cancel()
	waitCtx, waitCancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer waitCancel()
	if err := manager.WaitAutoRefreshStopped(waitCtx); err != nil {
		t.Fatalf("auto-refresh loop did not stop cleanly on cancel: %v", err)
	}
	if info := manager.autoRefreshInfo(); info.Running {
		t.Fatalf("expected Running=false after shutdown, got %+v", info)
	}
}

func TestVPSRefresherDrainKeepsActiveUntilOnDoneReturns(t *testing.T) {
	homesDir := t.TempDir()
	owner := "block-owner@example.invalid"
	writeFakeOwnerCred(t, homesDir, owner)

	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	onDoneEntered := make(chan struct{})
	releaseOnDone := make(chan struct{})

	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:   "/usr/local/bin/agy",
		HomesDir: homesDir,
		Now:      func() time.Time { return now },
		Sleep:    func(context.Context, time.Duration) error { return nil },
		RunAgy: func(context.Context, string, string, string, string) ([]byte, error) {
			return []byte(sampleVPSAgyJSON), nil
		},
	}, func(fam string, snaps []QuotaSnapshot, status FamilyRefreshStatus) {
		close(onDoneEntered)
		<-releaseOnDone
	})

	st, queued := refresher.Enqueue("Fam-Block", owner, "manual", nil)
	if !queued || !st.Refreshing || st.Cooldown {
		t.Fatalf("expected initial enqueue to be refreshing, got queued=%v st=%+v", queued, st)
	}

	select {
	case <-onDoneEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for onDone to start")
	}

	// While onDone is blocked persisting to disk, concurrent Enqueue and StatusOverlay
	// must consistently report Refreshing=true and never Cooldown=true.
	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			enqSt, enqQueued := refresher.Enqueue("Fam-Block", owner, "behind_usage", nil)
			if enqQueued || !enqSt.Refreshing || enqSt.Cooldown {
				errCh <- errors.New("concurrent Enqueue during onDone did not stay refreshing")
			}
		}()
		go func() {
			defer wg.Done()
			ovSt, ok := refresher.StatusOverlay("Fam-Block", owner, nil, now)
			if !ok || !ovSt.Refreshing || ovSt.Cooldown {
				errCh <- errors.New("concurrent StatusOverlay during onDone did not stay refreshing")
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	close(releaseOnDone)
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}

	refresher.mu.Lock()
	activeLen := len(refresher.active)
	refresher.mu.Unlock()
	if activeLen != 0 {
		t.Fatalf("expected r.active to be empty after onDone returned, got %d", activeLen)
	}

	ovAfter, ok := refresher.StatusOverlay("Fam-Block", owner, nil, now)
	if !ok || ovAfter.Refreshing || !ovAfter.Cooldown {
		t.Fatalf("expected cooldown overlay after onDone completed, got ok=%v st=%+v", ok, ovAfter)
	}
}

func TestVPSRefresherSharedOwnerPassResultsIsolatesReasonAndMessage(t *testing.T) {
	homesDir := t.TempDir()
	owner := "shared-owner@example.invalid"
	writeFakeOwnerCred(t, homesDir, owner)

	curNow := time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}

	var calls atomic.Int32
	gateEntered := make(chan struct{})
	gateRelease := make(chan struct{})
	var gateOnce sync.Once

	var doneMu sync.Mutex
	doneStatuses := map[string]FamilyRefreshStatus{}

	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:      "/usr/local/bin/agy",
		HomesDir:    homesDir,
		EgressLabel: "US-West",
		Now:         getNow,
		Sleep:       func(context.Context, time.Duration) error { return nil },
		RunAgy: func(context.Context, string, string, string, string) ([]byte, error) {
			calls.Add(1)
			gateOnce.Do(func() {
				close(gateEntered)
				<-gateRelease
			})
			return []byte(sampleVPSAgyJSON), nil
		},
	}, func(fam string, snaps []QuotaSnapshot, status FamilyRefreshStatus) {
		doneMu.Lock()
		doneStatuses[fam] = status
		doneMu.Unlock()
	})

	// Pass 1: Fam-Manual enters RunAgy first; enqueue Fam-Hourly while pass 1 is in flight
	// so Fam-Hourly reuses passResults[owner] within the same drain pass.
	if _, q := refresher.Enqueue("Fam-Manual", owner, "manual", nil); !q {
		t.Fatal("expected Fam-Manual to be queued")
	}
	select {
	case <-gateEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for RunAgy to start")
	}
	// Bypass lastRun check by advancing clock or enqueuing before RunAgy? Note lastRun was set right before RunAgy,
	// so temporarily advance clock past UsageCooldown (15m) so Fam-Hourly & Fam-Behind can join the same pass.
	nowMu.Lock()
	curNow = curNow.Add(16 * time.Minute)
	nowMu.Unlock()

	if _, q := refresher.Enqueue("Fam-Hourly", owner, "auto_hourly", nil); !q {
		t.Fatal("expected Fam-Hourly to be queued in same drain pass")
	}
	if _, q := refresher.Enqueue("Fam-Behind", owner, "behind_usage", nil); !q {
		t.Fatal("expected Fam-Behind to be queued in same drain pass")
	}
	close(gateRelease)

	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 agy call via passResults reuse, got %d", calls.Load())
	}

	doneMu.Lock()
	stManual := doneStatuses["Fam-Manual"]
	stHourly := doneStatuses["Fam-Hourly"]
	stBehind := doneStatuses["Fam-Behind"]
	doneMu.Unlock()

	wantNormalMsg := "已通过 VPS 美区出口 (US-West) 官方 AGY 直刷"
	wantHourlyMsg := "每小时自动巡检：已通过 VPS 美区出口 (US-West) 官方 AGY 直刷"

	if stManual.Mode != "live-agy" || stManual.Reason != "manual" || stManual.Message != wantNormalMsg {
		t.Fatalf("unexpected Fam-Manual status: %+v", stManual)
	}
	if stHourly.Mode != "live-agy" || stHourly.Reason != "auto_hourly" || stHourly.Message != wantHourlyMsg {
		t.Fatalf("unexpected Fam-Hourly status: %+v", stHourly)
	}
	if stBehind.Mode != "live-agy" || stBehind.Reason != "behind_usage" || stBehind.Message != wantNormalMsg {
		t.Fatalf("unexpected Fam-Behind status: %+v", stBehind)
	}
}

func TestParseVPSAgyUsageJSONContract(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	raw := []byte("\xef\xbb\xbfnotice: preamble\n" + `{
  "status": "SUCCESS",
  "command": {
    "name": "usage",
    "data": {
      "groups": [
        {
          "name": "Gemini Models",
          "buckets": [
            {
              "id": "gemini-5h",
              "window": "5h",
              "reset_time": "2026-12-29T17:00:00Z"
            },
            {
              "id": "gemini-weekly",
              "window": "weekly",
              "remaining_fraction": 0.9662105441093445,
              "reset_time": "2027-01-05T00:00:00Z"
            },
            {
              "id": "gemini-weekly-disabled",
              "window": "weekly",
              "remaining_fraction": 0.1,
              "disabled": true
            }
          ]
        },
        {
          "name": "Claude and GPT models",
          "buckets": [
            {
              "id": "3p-weekly",
              "window": "7d",
              "remaining_fraction": 0,
              "reset_time": "2027-01-05T00:00:00Z"
            }
          ]
        },
        {
          "name": "Claude",
          "buckets": [
            {
              "id": "claude-weekly",
              "window": "weekly",
              "reset_time": "2027-01-05T00:00:00Z"
            }
          ]
        }
      ]
    }
  }
}`)

	snaps, err := ParseVPSAgyUsageJSON("Fam-Contract", raw, now)
	if err != nil {
		t.Fatalf("ParseVPSAgyUsageJSON failed: %v", err)
	}
	if len(snaps) != 2 {
		t.Fatalf("want 2 pools (Claude missing remaining_fraction must be skipped), got %d: %+v", len(snaps), snaps)
	}

	gem := snaps[0]
	if gem.Pool != "Gemini" || gem.Used == nil || *gem.Used != 3.3789 {
		t.Fatalf("expected Gemini 4-decimal used=3.3789, got %+v", gem)
	}
	if gem.SessionUsed != nil {
		t.Fatalf("expected missing remaining_fraction 5h bucket to be skipped, got SessionUsed=%v", *gem.SessionUsed)
	}

	cg := snaps[1]
	if cg.Pool != "Claude & GPT" || cg.Used == nil || *cg.Used != 100 {
		t.Fatalf("expected explicit remaining_fraction=0 to produce used=100, got %+v", cg)
	}

	// Payload with only disabled or omitted remaining_fraction weekly buckets must error without fabricating 100%.
	noValid := []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini","buckets":[{"id":"gemini-weekly","window":"weekly"},{"id":"gemini-disabled","window":"weekly","remaining_fraction":0.5,"disabled":true}]}]}}}`)
	if _, err := ParseVPSAgyUsageJSON("Fam-Empty", noValid, now); !errors.Is(err, ErrNoValidAgyQuotaPools) {
		t.Fatalf("expected ErrNoValidAgyQuotaPools, got %v", err)
	}
}
