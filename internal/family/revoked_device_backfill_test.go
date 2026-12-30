package family

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func newRevokedTestServer(t *testing.T, clock *time.Time, quotaLimitPct float64) (*Server, string, *group) {
	t.Helper()
	dir := t.TempDir()
	alice := memberSpec{
		Name:          "alice@example.invalid",
		QuotaLimitPct: quotaLimitPct,
	}
	bob := memberSpec{
		Name: "bob@example.invalid",
	}
	grpCfg := []group{{
		Name:    "Family-Revoke",
		Viewers: []string{digest("viewer-secret")},
		Members: []memberSpec{alice, bob},
	}}
	cfgBytes, err := json.Marshal(grpCfg)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	srv, err := NewServer(cfgBytes, dir)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	var clockMu sync.Mutex
	srv.Now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return *clock
	}
	return srv, dir, srv.groups["Family-Revoke"]
}

func redeemInviteCode(t *testing.T, srv *Server, code, login string, allowHistory bool) redemption {
	t.Helper()
	if len(code) != 80 {
		t.Fatalf("unexpected invite code length: %d", len(code))
	}
	secret := code[:64]
	proof := identityTag(secret, login)
	req := httptest.NewRequest(http.MethodPost, "/v1/redeem", nil)
	req.Header.Set("Authorization", "Bearer "+proof)
	if allowHistory {
		req.Header.Set("X-Magpie-Family-History", "allow")
	}
	rw := httptest.NewRecorder()
	srv.ServeHTTP(rw, req)
	if rw.Code != http.StatusOK {
		t.Fatalf("redeem failed: status=%d body=%s", rw.Code, rw.Body.String())
	}
	var out redemption
	if err := json.Unmarshal(rw.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal redemption: %v", err)
	}
	helloBody := []byte(`{"client":"magpie-plus","version":"0.4.20","state":"sent"}`)
	helloReq := httptest.NewRequest(http.MethodPost, "/v1/policy", bytes.NewReader(helloBody))
	helloReq.RemoteAddr = "127.0.0.1:12345"
	helloReq.Header.Set("Authorization", "Bearer "+out.Upload)
	helloReq.Header.Set("Content-Type", "application/json")
	helloRW := httptest.NewRecorder()
	srv.ServeHTTP(helloRW, helloReq)
	if helloRW.Code != http.StatusOK {
		t.Fatalf("policy hello failed: status=%d body=%s", helloRW.Code, helloRW.Body.String())
	}
	return out
}

func uploadSnapshotHTTP(t *testing.T, srv *Server, uploadToken string, snap Snapshot) {
	t.Helper()
	body, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Authorization", "Bearer "+uploadToken)
	req.Header.Set("Content-Type", "application/json")
	rw := httptest.NewRecorder()
	srv.ServeHTTP(rw, req)
	if rw.Code != http.StatusNoContent {
		t.Fatalf("upload failed: status=%d body=%s", rw.Code, rw.Body.String())
	}
}

func makeBucket(at time.Time, inUSD float64, inTok int64) UsageBucket {
	return UsageBucket{
		At:          at.Unix(),
		Input:       inUSD,
		InputTokens: inTok,
	}
}

func findMember(t *testing.T, pool Pool, name string) Member {
	t.Helper()
	for _, m := range pool.Members {
		if m.Name == name {
			return m
		}
	}
	t.Fatalf("member %q not found in pool %q", name, pool.Name)
	return Member{}
}

// Scenario A: Revoking a device without reissuing preserves 100% of its historical spend, tokens, and buckets.
func TestRevokedDeviceScenarioA_NoWipeoutWithoutReissue(t *testing.T) {
	base := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	clock := base
	reset := base.Add(Week).UnixMilli()
	srv, _, grp := newRevokedTestServer(t, &clock, 0)

	pid := personID(grp.Name, "alice@example.invalid")
	issued, err := srv.issueDeviceWithHistory(pid, "alice@example.invalid", false, true, 0, time.Hour, inviteModeAddDevice, "old-mac", false)
	if err != nil {
		t.Fatalf("issueDeviceWithHistory: %v", err)
	}
	red := redeemInviteCode(t, srv, issued.Code, "alice@example.invalid", true)

	clock = base.Add(2 * time.Hour) // 12:00
	used20 := 20.0
	b10 := makeBucket(base, 15, 1500)
	b11 := makeBucket(base.Add(time.Hour), 25, 2500)
	uploadSnapshotHTTP(t, srv, red.Upload, Snapshot{
		Basis: Basis,
		At:    clock.UnixMilli(),
		Windows: []Window{{
			Pool:    "Gemini",
			Codes:   []string{red.Permit.Code},
			Read:    clock.UnixMilli(),
			Reset:   reset,
			Used:    &used20,
			Last:    base.Add(90 * time.Minute).UnixMilli(),
			AtRead:  40,
			Buckets: []UsageBucket{b10, b11},
			Amount: Amount{
				Input:       40,
				InputTokens: 4000,
				Models:      []ModelAmount{{Model: "gemini-2.5-pro", Amount: Amount{Input: 40, InputTokens: 4000}}},
			},
		}},
	})

	// Revoke Alice's only device without issuing a replacement.
	clock = base.Add(2*time.Hour + 5*time.Minute)
	if _, err := srv.revokeDevice(pid, issued.DeviceID); err != nil {
		t.Fatalf("revokeDevice: %v", err)
	}

	// Verify ledger still holds the device with RevokedAt stamped and amounts intact.
	pools, err := srv.read(srv.path(grp.Name))
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	oldSample := pools["Gemini"].Current.DeviceEntries[digest("alice@example.invalid")][issued.DeviceID]
	if oldSample.RevokedAt != clock.UnixMilli() {
		t.Fatalf("oldSample.RevokedAt = %d, want %d", oldSample.RevokedAt, clock.UnixMilli())
	}
	if math.Abs(oldSample.USD()-40) > 1e-6 || oldSample.TotalTokens() != 4000 || len(oldSample.Buckets) != 2 {
		t.Fatalf("revoked device historical data altered: usd=%v tokens=%d buckets=%d", oldSample.USD(), oldSample.TotalTokens(), len(oldSample.Buckets))
	}

	// Report should preserve 100% of Alice's spend, tokens, and buckets.
	rep, err := srv.report(grp, clock)
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	alice := findMember(t, rep.Pools[0], "alice@example.invalid")
	if math.Abs(alice.USD()-40) > 1e-6 {
		t.Fatalf("alice USD = %v, want 40", alice.USD())
	}
	if alice.Amount.TotalTokens() != 4000 {
		t.Fatalf("alice TotalTokens = %d, want 4000", alice.Amount.TotalTokens())
	}
	if len(alice.buckets) != 2 {
		t.Fatalf("alice buckets len = %d, want 2", len(alice.buckets))
	}
}

// Scenario B: Revoke + reissue with HistoryFrom on same machine (partial overlap & full overlap via mode=replace).
func TestRevokedDeviceScenarioB_SameMachineBackfillPartialAndFullOverlap(t *testing.T) {
	t.Run("partial_overlap_14_00", func(t *testing.T) {
		weekStart := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
		t10 := weekStart.Add(10 * time.Hour)
		t12 := weekStart.Add(12 * time.Hour)
		t14 := weekStart.Add(14 * time.Hour)
		t15 := weekStart.Add(15 * time.Hour)
		t16 := weekStart.Add(16 * time.Hour)
		t17 := weekStart.Add(17 * time.Hour)
		reset := weekStart.Add(Week).UnixMilli()

		// QuotaLimitPct = 35% on an ~$300 pool ($105 limit): true spend $75 (25%) is under limit,
		// whereas double-counted spend ($95 + skewed estimate) would inflate windowPct & bias.
		clock := weekStart
		srv, _, grp := newRevokedTestServer(t, &clock, 35)

		alicePID := personID(grp.Name, "alice@example.invalid")
		bobPID := personID(grp.Name, "bob@example.invalid")

		// Issue Alice's old device and Bob's device at weekStart so both have full-week coverage.
		aliceOld, err := srv.issueDeviceWithHistory(alicePID, "alice@example.invalid", false, false, 0, time.Hour, inviteModeAddDevice, "old-pc", false)
		if err != nil {
			t.Fatalf("issue alice old: %v", err)
		}
		aliceOldRed := redeemInviteCode(t, srv, aliceOld.Code, "alice@example.invalid", false)

		bobDev, err := srv.issueDeviceWithHistory(bobPID, "bob@example.invalid", false, false, 0, time.Hour, inviteModeAddDevice, "bob-pc", false)
		if err != nil {
			t.Fatalf("issue bob: %v", err)
		}
		bobRed := redeemInviteCode(t, srv, bobDev.Code, "bob@example.invalid", false)

		// At 16:00, Alice's old device reports 10:00-16:00 ($60 total: $40 in 10:00-14:00, $20 in 14:00-16:00).
		clock = t16
		used30 := 30.0
		uploadSnapshotHTTP(t, srv, aliceOldRed.Upload, Snapshot{
			Basis: Basis,
			At:    t16.UnixMilli(),
			Windows: []Window{{
				Pool:   "Gemini",
				Codes:  []string{aliceOldRed.Permit.Code},
				Read:   t16.UnixMilli(),
				Reset:  reset,
				Used:   &used30,
				Last:   t15.Add(20 * time.Minute).UnixMilli(),
				AtRead: 60,
				Buckets: []UsageBucket{
					makeBucket(t10, 20, 2000),
					makeBucket(t12, 20, 2000),
					makeBucket(t14, 10, 1000),
					makeBucket(t15, 10, 1000),
				},
				Amount: Amount{
					Input:       60,
					InputTokens: 6000,
					Models:      []ModelAmount{{Model: "gemini-2.5-pro", Amount: Amount{Input: 60, InputTokens: 6000}}},
				},
			}},
		})

		// Revoke Alice's old device at 16:01, then issue new device with HistoryFrom=14:00.
		clock = t16.Add(time.Minute)
		if _, err := srv.revokeDevice(alicePID, aliceOld.DeviceID); err != nil {
			t.Fatalf("revoke alice old: %v", err)
		}
		aliceNew, err := srv.issueDeviceWithHistory(alicePID, "alice@example.invalid", false, true, t14.UnixMilli(), time.Hour, inviteModeAddDevice, "new-pc", false)
		if err != nil {
			t.Fatalf("issue alice new: %v", err)
		}
		aliceNewRed := redeemInviteCode(t, srv, aliceNew.Code, "alice@example.invalid", true)
		if aliceNewRed.Permit.HistoryFrom != t14.UnixMilli() {
			t.Fatalf("new permit HistoryFrom = %d, want %d", aliceNewRed.Permit.HistoryFrom, t14.UnixMilli())
		}

		// Advance clock to 17:00 (> freshMS past old device's 16:00 report!).
		// New device uploads 14:00-17:00 ($20 overlapping + $15 new = $35).
		clock = t17
		used50 := 50.0
		uploadSnapshotHTTP(t, srv, aliceNewRed.Upload, Snapshot{
			Basis: Basis,
			At:    t17.UnixMilli(),
			Windows: []Window{{
				Pool:   "Gemini",
				Codes:  []string{aliceNewRed.Permit.Code},
				Read:   t17.UnixMilli(),
				Reset:  reset,
				Used:   &used50,
				Last:   t16.Add(45 * time.Minute).UnixMilli(),
				AtRead: 35,
				Buckets: []UsageBucket{
					makeBucket(t14, 10, 1000),
					makeBucket(t15, 10, 1000),
					makeBucket(t16, 15, 1500),
				},
				Amount: Amount{
					Input:       35,
					InputTokens: 3500,
					Incomplete:  true,
					Models:      []ModelAmount{{Model: "gemini-2.5-pro", Amount: Amount{Input: 35, InputTokens: 3500}}},
				},
			}},
		})

		// Bob also reports $75 at 17:00 (total pool true spend = $75 + $75 = $150 at 50% used -> $300 estimate).
		uploadSnapshotHTTP(t, srv, bobRed.Upload, Snapshot{
			Basis: Basis,
			At:    t17.UnixMilli(),
			Windows: []Window{{
				Pool:   "Gemini",
				Codes:  []string{bobRed.Permit.Code},
				Read:   t17.UnixMilli(),
				Reset:  reset,
				Used:   &used50,
				Last:   t16.Add(30 * time.Minute).UnixMilli(),
				AtRead: 75,
				Buckets: []UsageBucket{
					makeBucket(t10, 75, 7500),
				},
				Amount: Amount{Input: 75, InputTokens: 7500},
			}},
		})

		rep, err := srv.report(grp, t17.Add(5*time.Minute))
		if err != nil {
			t.Fatalf("report: %v", err)
		}
		pool := &rep.Pools[0]
		alice := findMember(t, *pool, "alice@example.invalid")

		// Zero double counting: $40 (10:00-14:00) + $35 (14:00-17:00) = $75.
		if math.Abs(alice.USD()-75) > 1e-6 {
			t.Fatalf("alice USD = %v, want 75 (partial overlap clipped)", alice.USD())
		}
		if alice.Amount.TotalTokens() != 7500 {
			t.Fatalf("alice TotalTokens = %d, want 7500", alice.Amount.TotalTokens())
		}
		if len(alice.buckets) != 5 {
			t.Fatalf("alice buckets len = %d, want 5 (10,12,14,15,16)", len(alice.buckets))
		}
		for _, b := range alice.buckets {
			if b.At == t14.Unix() && math.Abs(b.USD()-10) > 1e-6 {
				t.Fatalf("bucket 14:00 USD = %v, want 10 (no double counting)", b.USD())
			}
			if b.At == t15.Unix() && math.Abs(b.USD()-10) > 1e-6 {
				t.Fatalf("bucket 15:00 USD = %v, want 10 (no double counting)", b.USD())
			}
		}
		if alice.atReadUnaligned {
			t.Fatalf("alice.atReadUnaligned = true, want false")
		}
		if alice.Coverage != "complete" {
			t.Fatalf("alice.Coverage = %q (reasons=%v), want complete", alice.Coverage, alice.Reasons)
		}
		if math.Abs(pool.AtRead-150) > 1e-4 {
			t.Fatalf("pool.AtRead = %v, want 150", pool.AtRead)
		}
		if math.Abs(pool.Estimate-300) > 1e-2 {
			t.Fatalf("pool.Estimate = %v, want 300", pool.Estimate)
		}

		// Enrich metrics: verify no false EstimateBiasHigh or OverQuotaLimit.
		srv.enrichMemberMetrics(grp.Name, pool)
		alice = findMember(t, *pool, "alice@example.invalid")
		if pool.EstimateBias == EstimateBiasHigh {
			t.Fatalf("pool.EstimateBias = %q, want not %q", pool.EstimateBias, EstimateBiasHigh)
		}
		if alice.OverQuotaLimit {
			t.Fatalf("alice.OverQuotaLimit = true, want false (windowPct=%v)", alice.WindowPct)
		}

		// Verify raw DeviceEntries on disk were NOT physically deleted or mutated.
		pools, err := srv.read(srv.path(grp.Name))
		if err != nil {
			t.Fatalf("read ledger: %v", err)
		}
		rawOld := pools["Gemini"].Current.DeviceEntries[digest("alice@example.invalid")][aliceOld.DeviceID]
		if math.Abs(rawOld.USD()-60) > 1e-6 || rawOld.RevokedAt == 0 {
			t.Fatalf("raw old device record should remain intact for audit: usd=%v revokedAt=%d", rawOld.USD(), rawOld.RevokedAt)
		}
	})

	t.Run("full_overlap_mode_replace_10_00", func(t *testing.T) {
		weekStart := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
		t10 := weekStart.Add(10 * time.Hour)
		t14 := weekStart.Add(14 * time.Hour)
		t16 := weekStart.Add(16 * time.Hour)
		t17 := weekStart.Add(17 * time.Hour)
		reset := weekStart.Add(Week).UnixMilli()

		clock := weekStart
		srv, _, grp := newRevokedTestServer(t, &clock, 0)
		alicePID := personID(grp.Name, "alice@example.invalid")
		bobPID := personID(grp.Name, "bob@example.invalid")

		aliceOld, err := srv.issueDeviceWithHistory(alicePID, "alice@example.invalid", false, false, 0, time.Hour, inviteModeAddDevice, "old-pc", false)
		if err != nil {
			t.Fatalf("issue alice old: %v", err)
		}
		aliceOldRed := redeemInviteCode(t, srv, aliceOld.Code, "alice@example.invalid", false)

		bobDev, err := srv.issueDeviceWithHistory(bobPID, "bob@example.invalid", false, false, 0, time.Hour, inviteModeAddDevice, "bob-pc", false)
		if err != nil {
			t.Fatalf("issue bob: %v", err)
		}
		bobRed := redeemInviteCode(t, srv, bobDev.Code, "bob@example.invalid", false)

		clock = t16
		used20 := 20.0
		uploadSnapshotHTTP(t, srv, aliceOldRed.Upload, Snapshot{
			Basis: Basis,
			At:    t16.UnixMilli(),
			Windows: []Window{{
				Pool:   "Gemini",
				Codes:  []string{aliceOldRed.Permit.Code},
				Read:   t16.UnixMilli(),
				Reset:  reset,
				Used:   &used20,
				Last:   t14.Add(15 * time.Minute).UnixMilli(),
				AtRead: 60,
				Buckets: []UsageBucket{
					makeBucket(t10, 40, 4000),
					makeBucket(t14, 20, 2000),
				},
				Amount: Amount{
					Input:       60,
					InputTokens: 6000,
					Models:      []ModelAmount{{Model: "gemini-2.5-pro", Amount: Amount{Input: 60, InputTokens: 6000}}},
				},
			}},
		})

		// Replace via mode=replace with HistoryFrom=10:00 (full overlap).
		clock = t16.Add(2 * time.Minute)
		aliceNew, err := srv.issueDeviceWithHistory(alicePID, "alice@example.invalid", false, true, t10.UnixMilli(), time.Hour, inviteModeReplace, "replaced-pc", false)
		if err != nil {
			t.Fatalf("issue alice replace: %v", err)
		}
		aliceNewRed := redeemInviteCode(t, srv, aliceNew.Code, "alice@example.invalid", true)

		clock = t17
		used50 := 50.0
		uploadSnapshotHTTP(t, srv, aliceNewRed.Upload, Snapshot{
			Basis: Basis,
			At:    t17.UnixMilli(),
			Windows: []Window{{
				Pool:   "Gemini",
				Codes:  []string{aliceNewRed.Permit.Code},
				Read:   t17.UnixMilli(),
				Reset:  reset,
				Used:   &used50,
				Last:   t16.Add(45 * time.Minute).UnixMilli(),
				AtRead: 75,
				Buckets: []UsageBucket{
					makeBucket(t10, 40, 4000),
					makeBucket(t14, 20, 2000),
					makeBucket(t16, 15, 1500),
				},
				Amount: Amount{
					Input:       75,
					InputTokens: 7500,
					Incomplete:  true,
					Models:      []ModelAmount{{Model: "gemini-2.5-pro", Amount: Amount{Input: 75, InputTokens: 7500}}},
				},
			}},
		})
		uploadSnapshotHTTP(t, srv, bobRed.Upload, Snapshot{
			Basis: Basis,
			At:    t17.UnixMilli(),
			Windows: []Window{{
				Pool:    "Gemini",
				Codes:   []string{bobRed.Permit.Code},
				Read:    t17.UnixMilli(),
				Reset:   reset,
				Used:    &used50,
				Last:    t16.UnixMilli(),
				AtRead:  25,
				Buckets: []UsageBucket{makeBucket(t10, 25, 2500)},
				Amount:  Amount{Input: 25, InputTokens: 2500},
			}},
		})

		rep, err := srv.report(grp, t17.Add(5*time.Minute))
		if err != nil {
			t.Fatalf("report: %v", err)
		}
		pool := rep.Pools[0]
		alice := findMember(t, pool, "alice@example.invalid")
		if math.Abs(alice.USD()-75) > 1e-6 {
			t.Fatalf("alice USD = %v, want 75 (full overlap clipped)", alice.USD())
		}
		if alice.Amount.TotalTokens() != 7500 {
			t.Fatalf("alice TotalTokens = %d, want 7500", alice.Amount.TotalTokens())
		}
		if len(alice.Models) != 1 || math.Abs(alice.Models[0].USD()-75) > 1e-6 {
			t.Fatalf("alice Models = %+v, want single model with $75", alice.Models)
		}
		if alice.atReadUnaligned || alice.Coverage != "complete" {
			t.Fatalf("alice unaligned=%v coverage=%q reasons=%v, want false/complete", alice.atReadUnaligned, alice.Coverage, alice.Reasons)
		}
		if math.Abs(pool.AtRead-100) > 1e-4 || math.Abs(pool.Estimate-200) > 1e-2 {
			t.Fatalf("pool AtRead=%v Estimate=%v, want (100, 200)", pool.AtRead, pool.Estimate)
		}
	})
}

// Scenario C: Revoke + reissue WITHOUT HistoryFrom preserves old device spend and restores alignment/coverage.
func TestRevokedDeviceScenarioC_ReissueWithoutHistoryFrom(t *testing.T) {
	weekStart := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	t10 := weekStart.Add(10 * time.Hour)
	t16 := weekStart.Add(16 * time.Hour)
	t18 := weekStart.Add(18 * time.Hour)
	reset := weekStart.Add(Week).UnixMilli()

	clock := weekStart
	srv, _, grp := newRevokedTestServer(t, &clock, 0)
	alicePID := personID(grp.Name, "alice@example.invalid")
	bobPID := personID(grp.Name, "bob@example.invalid")

	aliceOld, err := srv.issueDeviceWithHistory(alicePID, "alice@example.invalid", false, false, 0, time.Hour, inviteModeAddDevice, "old", false)
	if err != nil {
		t.Fatalf("issue alice old: %v", err)
	}
	aliceOldRed := redeemInviteCode(t, srv, aliceOld.Code, "alice@example.invalid", false)

	bobDev, err := srv.issueDeviceWithHistory(bobPID, "bob@example.invalid", false, false, 0, time.Hour, inviteModeAddDevice, "bob", false)
	if err != nil {
		t.Fatalf("issue bob: %v", err)
	}
	bobRed := redeemInviteCode(t, srv, bobDev.Code, "bob@example.invalid", false)

	clock = t16
	used20 := 20.0
	uploadSnapshotHTTP(t, srv, aliceOldRed.Upload, Snapshot{
		Basis: Basis,
		At:    t16.UnixMilli(),
		Windows: []Window{{
			Pool:    "Gemini",
			Codes:   []string{aliceOldRed.Permit.Code},
			Read:    t16.UnixMilli(),
			Reset:   reset,
			Used:    &used20,
			Last:    t10.Add(30 * time.Minute).UnixMilli(),
			AtRead:  40,
			Buckets: []UsageBucket{makeBucket(t10, 40, 4000)},
			Amount:  Amount{Input: 40, InputTokens: 4000},
		}},
	})

	// Revoke at 16:05 and reissue WITHOUT HistoryFrom.
	clock = t16.Add(5 * time.Minute)
	if _, err := srv.revokeDevice(alicePID, aliceOld.DeviceID); err != nil {
		t.Fatalf("revokeDevice: %v", err)
	}
	aliceNew, err := srv.issueDeviceWithHistory(alicePID, "alice@example.invalid", false, false, 0, time.Hour, inviteModeAddDevice, "new-no-history", false)
	if err != nil {
		t.Fatalf("issue alice new: %v", err)
	}
	aliceNewRed := redeemInviteCode(t, srv, aliceNew.Code, "alice@example.invalid", false)
	if aliceNewRed.Permit.HistoryFrom != 0 {
		t.Fatalf("expected HistoryFrom == 0, got %d", aliceNewRed.Permit.HistoryFrom)
	}

	// Upload at 18:00 (2 hours after old device's last report -> well beyond freshMS).
	clock = t18
	used50 := 50.0
	uploadSnapshotHTTP(t, srv, aliceNewRed.Upload, Snapshot{
		Basis: Basis,
		At:    t18.UnixMilli(),
		Windows: []Window{{
			Pool:    "Gemini",
			Codes:   []string{aliceNewRed.Permit.Code},
			Read:    t18.UnixMilli(),
			Reset:   reset,
			Used:    &used50,
			Last:    t18.Add(-15 * time.Minute).UnixMilli(),
			AtRead:  25,
			Buckets: []UsageBucket{makeBucket(t18.Add(-30*time.Minute), 25, 2500)},
			Amount:  Amount{Input: 25, InputTokens: 2500, Incomplete: true},
		}},
	})
	uploadSnapshotHTTP(t, srv, bobRed.Upload, Snapshot{
		Basis: Basis,
		At:    t18.UnixMilli(),
		Windows: []Window{{
			Pool:    "Gemini",
			Codes:   []string{bobRed.Permit.Code},
			Read:    t18.UnixMilli(),
			Reset:   reset,
			Used:    &used50,
			Last:    t18.Add(-10 * time.Minute).UnixMilli(),
			AtRead:  35,
			Buckets: []UsageBucket{makeBucket(t10, 35, 3500)},
			Amount:  Amount{Input: 35, InputTokens: 3500},
		}},
	})

	rep, err := srv.report(grp, t18.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	pool := rep.Pools[0]
	alice := findMember(t, pool, "alice@example.invalid")
	if math.Abs(alice.USD()-65) > 1e-6 {
		t.Fatalf("alice USD = %v, want 65 (40 old + 25 new)", alice.USD())
	}
	if alice.atReadUnaligned || alice.Coverage != "complete" {
		t.Fatalf("alice unaligned=%v coverage=%q reasons=%v, want false/complete", alice.atReadUnaligned, alice.Coverage, alice.Reasons)
	}
	if math.Abs(pool.AtRead-100) > 1e-4 || math.Abs(pool.Estimate-200) > 1e-2 {
		t.Fatalf("pool AtRead=%v Estimate=%v, want (100, 200)", pool.AtRead, pool.Estimate)
	}
}

// Scenario D: Cross-machine blank device issued with HistoryFrom has no overlapping buckets -> old spend preserved & aligned.
func TestRevokedDeviceScenarioD_CrossMachineBlankDeviceNoOverlap(t *testing.T) {
	weekStart := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	t10 := weekStart.Add(10 * time.Hour)
	t12 := weekStart.Add(12 * time.Hour)
	t16 := weekStart.Add(16 * time.Hour)
	t18 := weekStart.Add(18 * time.Hour)
	reset := weekStart.Add(Week).UnixMilli()

	clock := weekStart
	srv, _, grp := newRevokedTestServer(t, &clock, 0)
	alicePID := personID(grp.Name, "alice@example.invalid")
	bobPID := personID(grp.Name, "bob@example.invalid")

	aliceOld, err := srv.issueDeviceWithHistory(alicePID, "alice@example.invalid", false, false, 0, time.Hour, inviteModeAddDevice, "broken-laptop", false)
	if err != nil {
		t.Fatalf("issue alice old: %v", err)
	}
	aliceOldRed := redeemInviteCode(t, srv, aliceOld.Code, "alice@example.invalid", false)

	bobDev, err := srv.issueDeviceWithHistory(bobPID, "bob@example.invalid", false, false, 0, time.Hour, inviteModeAddDevice, "bob", false)
	if err != nil {
		t.Fatalf("issue bob: %v", err)
	}
	bobRed := redeemInviteCode(t, srv, bobDev.Code, "bob@example.invalid", false)

	clock = t12.Add(30 * time.Minute)
	used20 := 20.0
	uploadSnapshotHTTP(t, srv, aliceOldRed.Upload, Snapshot{
		Basis: Basis,
		At:    clock.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{aliceOldRed.Permit.Code},
			Read:   clock.UnixMilli(),
			Reset:  reset,
			Used:   &used20,
			Last:   t12.Add(15 * time.Minute).UnixMilli(),
			AtRead: 40,
			Buckets: []UsageBucket{
				makeBucket(t10, 20, 2000),
				makeBucket(t12, 20, 2000),
			},
			Amount: Amount{Input: 40, InputTokens: 4000},
		}},
	})

	// Revoke old broken laptop and issue new invite with HistoryFrom=10:00 on a brand-new blank machine.
	clock = t16
	if _, err := srv.revokeDevice(alicePID, aliceOld.DeviceID); err != nil {
		t.Fatalf("revokeDevice: %v", err)
	}
	aliceNew, err := srv.issueDeviceWithHistory(alicePID, "alice@example.invalid", false, true, t10.UnixMilli(), time.Hour, inviteModeAddDevice, "blank-laptop", false)
	if err != nil {
		t.Fatalf("issue alice new: %v", err)
	}
	aliceNewRed := redeemInviteCode(t, srv, aliceNew.Code, "alice@example.invalid", true)

	// New blank machine only has local usage at 17:30 (zero overlapping buckets with 10:00/12:00).
	clock = t18
	used50 := 50.0
	uploadSnapshotHTTP(t, srv, aliceNewRed.Upload, Snapshot{
		Basis: Basis,
		At:    t18.UnixMilli(),
		Windows: []Window{{
			Pool:    "Gemini",
			Codes:   []string{aliceNewRed.Permit.Code},
			Read:    t18.UnixMilli(),
			Reset:   reset,
			Used:    &used50,
			Last:    t18.Add(-15 * time.Minute).UnixMilli(),
			AtRead:  15,
			Buckets: []UsageBucket{makeBucket(t18.Add(-30*time.Minute), 15, 1500)},
			Amount:  Amount{Input: 15, InputTokens: 1500, Incomplete: true},
		}},
	})
	uploadSnapshotHTTP(t, srv, bobRed.Upload, Snapshot{
		Basis: Basis,
		At:    t18.UnixMilli(),
		Windows: []Window{{
			Pool:    "Gemini",
			Codes:   []string{bobRed.Permit.Code},
			Read:    t18.UnixMilli(),
			Reset:   reset,
			Used:    &used50,
			Last:    t18.Add(-10 * time.Minute).UnixMilli(),
			AtRead:  45,
			Buckets: []UsageBucket{makeBucket(t10, 45, 4500)},
			Amount:  Amount{Input: 45, InputTokens: 4500},
		}},
	})

	rep, err := srv.report(grp, t18.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	pool := rep.Pools[0]
	alice := findMember(t, pool, "alice@example.invalid")
	if math.Abs(alice.USD()-55) > 1e-6 {
		t.Fatalf("alice USD = %v, want 55 (old $40 must NOT be clipped when no bucket overlaps)", alice.USD())
	}
	if alice.atReadUnaligned {
		t.Fatalf("alice.atReadUnaligned = true, want false")
	}
	if math.Abs(pool.AtRead-100) > 1e-4 {
		t.Fatalf("pool.AtRead = %v, want 100", pool.AtRead)
	}
}

// Scenario E: Two active devices spending concurrently in the same 30-minute bucket are summed in full (zero dedup).
func TestRevokedDeviceScenarioE_ActiveMultiDeviceNeverDeduped(t *testing.T) {
	t14 := time.Date(2026, 12, 22, 14, 0, 0, 0, time.UTC)
	t15 := t14.Add(time.Hour)
	reset := t14.Add(5 * 24 * time.Hour).UnixMilli()
	used40 := 40.0

	devA := sample{
		At: t15.UnixMilli(),
		Window: Window{
			Pool:    "Gemini",
			Read:    t15.UnixMilli(),
			Reset:   reset,
			Used:    &used40,
			Last:    t14.Add(15 * time.Minute).UnixMilli(),
			AtRead:  20,
			Buckets: []UsageBucket{makeBucket(t14, 20, 2000)},
			Amount:  Amount{Input: 20, InputTokens: 2000},
		},
	}
	devB := sample{
		At:           t15.UnixMilli(),
		BackfillFrom: t14.UnixMilli(), // Even with BackfillFrom > 0, active devices must NEVER dedup against each other.
		Window: Window{
			Pool:    "Gemini",
			Read:    t15.UnixMilli(),
			Reset:   reset,
			Used:    &used40,
			Last:    t14.Add(20 * time.Minute).UnixMilli(),
			AtRead:  15,
			Buckets: []UsageBucket{makeBucket(t14, 15, 1500)},
			Amount:  Amount{Input: 15, InputTokens: 1500},
		},
	}

	merged := mergeDeviceSamplesWithFresh(map[string]sample{
		"dev-a": devA,
		"dev-b": devB,
	}, freshMS)
	if math.Abs(merged.USD()-35) > 1e-6 {
		t.Fatalf("merged USD = %v, want 35 (active devices must sum)", merged.USD())
	}
	if merged.TotalTokens() != 3500 {
		t.Fatalf("merged TotalTokens = %d, want 3500", merged.TotalTokens())
	}
	if len(merged.Buckets) != 1 || math.Abs(merged.Buckets[0].USD()-35) > 1e-6 {
		t.Fatalf("merged Buckets = %+v, want single 14:00 bucket with $35", merged.Buckets)
	}
	if merged.atReadUnaligned || math.Abs(merged.AtRead-35) > 1e-6 {
		t.Fatalf("merged AtRead=%v unaligned=%v, want (35, false)", merged.AtRead, merged.atReadUnaligned)
	}
}

// Scenario F: Legacy self-healing without revokedAt, early reset (CycleFloorMS > 0), and cross-week archive.summary.
func TestRevokedDeviceScenarioF_LegacySelfHealEarlyResetAndArchive(t *testing.T) {
	t.Run("legacy_self_heal_via_access_json", func(t *testing.T) {
		weekStart := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
		t10 := weekStart.Add(10 * time.Hour)
		t16 := weekStart.Add(16 * time.Hour)
		reset := weekStart.Add(Week).UnixMilli()

		clock := weekStart
		srv, _, grp := newRevokedTestServer(t, &clock, 0)
		alicePID := personID(grp.Name, "alice@example.invalid")
		bobPID := personID(grp.Name, "bob@example.invalid")

		// Only aliceNew and bobDev exist in access.json; dev_legacy_old was revoked pre-upgrade (no RevokedAt in ledger).
		aliceNew, err := srv.issueDeviceWithHistory(alicePID, "alice@example.invalid", false, false, 0, time.Hour, inviteModeAddDevice, "active-pc", false)
		if err != nil {
			t.Fatalf("issue aliceNew: %v", err)
		}
		_ = redeemInviteCode(t, srv, aliceNew.Code, "alice@example.invalid", false)

		bobDev, err := srv.issueDeviceWithHistory(bobPID, "bob@example.invalid", false, false, 0, time.Hour, inviteModeAddDevice, "bob-pc", false)
		if err != nil {
			t.Fatalf("issue bobDev: %v", err)
		}
		_ = redeemInviteCode(t, srv, bobDev.Code, "bob@example.invalid", false)

		used50 := 50.0
		aliceKey := digest("alice@example.invalid")
		bobKey := digest("bob@example.invalid")
		legacyOld := sample{
			At: t10.UnixMilli(), // 6 hours stale! RevokedAt == 0 (pre-upgrade ledger).
			Window: Window{
				Pool:    "Gemini",
				Read:    t10.UnixMilli(),
				Reset:   reset,
				Used:    &used50,
				Last:    t10.UnixMilli(),
				AtRead:  30,
				Buckets: []UsageBucket{makeBucket(t10, 30, 3000)},
				Amount:  Amount{Input: 30, InputTokens: 3000},
			},
		}
		activeNew := sample{
			At: t16.UnixMilli(),
			Window: Window{
				Pool:    "Gemini",
				Read:    t16.UnixMilli(),
				Reset:   reset,
				Used:    &used50,
				Last:    t16.UnixMilli(),
				AtRead:  20,
				Buckets: []UsageBucket{makeBucket(t16, 20, 2000)},
				Amount:  Amount{Input: 20, InputTokens: 2000},
			},
		}
		bobSample := sample{
			At: t16.UnixMilli(),
			Window: Window{
				Pool:    "Gemini",
				Read:    t16.UnixMilli(),
				Reset:   reset,
				Used:    &used50,
				Last:    t16.UnixMilli(),
				AtRead:  50,
				Buckets: []UsageBucket{makeBucket(t16, 50, 5000)},
				Amount:  Amount{Input: 50, InputTokens: 5000},
			},
		}
		book := &ledger{
			Current: period{
				Reset: reset,
				Read:  t16.UnixMilli(),
				Used:  used50,
				Entries: map[string]sample{
					aliceKey: mergeDeviceSamples(map[string]sample{"dev_legacy_old": legacyOld, aliceNew.DeviceID: activeNew}),
					bobKey:   bobSample,
				},
				DeviceEntries: map[string]map[string]sample{
					aliceKey: {"dev_legacy_old": legacyOld, aliceNew.DeviceID: activeNew},
					bobKey:   {bobDev.DeviceID: bobSample},
				},
			},
		}
		rawLedger, err := json.Marshal(map[string]*ledger{"Gemini": book})
		if err != nil {
			t.Fatalf("marshal ledger: %v", err)
		}
		if err := os.WriteFile(srv.path(grp.Name), rawLedger, 0600); err != nil {
			t.Fatalf("write ledger: %v", err)
		}

		// Server.report must self-heal via access.json snapshot without RevokedAt in ledger.
		rep, err := srv.report(grp, t16.Add(5*time.Minute))
		if err != nil {
			t.Fatalf("report: %v", err)
		}
		pool := rep.Pools[0]
		alice := findMember(t, pool, "alice@example.invalid")
		if alice.atReadUnaligned {
			t.Fatalf("legacy revoked device should self-heal: atReadUnaligned=true")
		}
		if alice.Coverage != "complete" {
			t.Fatalf("legacy revoked device coverage=%q reasons=%v, want complete", alice.Coverage, alice.Reasons)
		}
		if math.Abs(pool.AtRead-100) > 1e-4 || math.Abs(pool.Estimate-200) > 1e-2 {
			t.Fatalf("pool AtRead=%v Estimate=%v, want (100, 200)", pool.AtRead, pool.Estimate)
		}
	})

	t.Run("early_reset_post_reset_view_and_cross_week_archive", func(t *testing.T) {
		weekStart := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
		floorTime := weekStart.Add(8 * time.Hour)
		t10 := weekStart.Add(10 * time.Hour)
		t14 := weekStart.Add(14 * time.Hour)
		t16 := weekStart.Add(16 * time.Hour)
		reset := weekStart.Add(Week).UnixMilli()
		nextReset := weekStart.Add(2 * Week).UnixMilli()
		used40 := 40.0
		used10 := 10.0

		aliceKey := digest("alice@example.invalid")
		oldDev := sample{
			At:        t14.Add(30 * time.Minute).UnixMilli(),
			RevokedAt: t15Time(t14).UnixMilli(),
			Window: Window{
				Pool:   "Gemini",
				Read:   t14.Add(30 * time.Minute).UnixMilli(),
				Reset:  reset,
				Used:   &used40,
				Last:   t14.Add(20 * time.Minute).UnixMilli(),
				AtRead: 60,
				Buckets: []UsageBucket{
					makeBucket(weekStart.Add(2*time.Hour), 10, 1000), // pre-reset
					makeBucket(t10, 30, 3000),                        // post-reset, before backfill
					makeBucket(t14, 20, 2000),                        // post-reset, overlapped by backfill
				},
				Amount: Amount{Input: 60, InputTokens: 6000},
			},
		}
		newDev := sample{
			At:           t16.UnixMilli(),
			BackfillFrom: t14.UnixMilli(),
			Window: Window{
				Pool:   "Gemini",
				Read:   t16.UnixMilli(),
				Reset:  reset,
				Used:   &used40,
				Last:   t16.Add(-10 * time.Minute).UnixMilli(),
				AtRead: 35,
				Buckets: []UsageBucket{
					makeBucket(t14, 20, 2000), // overlaps oldDev
					makeBucket(t16.Add(-30*time.Minute), 15, 1500),
				},
				Amount: Amount{Input: 35, InputTokens: 3500},
			},
		}
		devs := map[string]sample{"old": oldDev, "new": newDev}
		book := &ledger{
			Current: period{
				Reset:        reset,
				CycleFloorMS: floorTime.UnixMilli(),
				Read:         t16.UnixMilli(),
				Used:         used40,
				Entries:      map[string]sample{aliceKey: mergeDeviceSamples(devs)},
				DeviceEntries: map[string]map[string]sample{
					aliceKey: devs,
				},
			},
		}

		// Verify buildMemberPostResetView has zero double-counting: 30 (t10) + 20 (t14) + 15 (t15:30) = 65.
		_, postEntry, _, _ := book.buildMemberPostResetView(aliceKey, devs, mergeDeviceSamples(devs), 0, freshMS)
		if math.Abs(postEntry.USD()-65) > 1e-6 {
			t.Fatalf("postEntry USD = %v, want 65", postEntry.USD())
		}
		if postEntry.atReadUnaligned {
			t.Fatalf("postEntry.atReadUnaligned = true, want false")
		}

		// Verify cross-week advanceWithGroup + archive.summary has zero double-counting (65 post-reset).
		grp := &group{
			Name:    "Family-Archive",
			Members: []memberSpec{{Name: "alice@example.invalid"}},
		}
		next := newPeriod(nextReset)
		next.putDevice(aliceKey, "new", weekStart.Add(Week+time.Hour).UnixMilli(), Window{
			Pool:   "Gemini",
			Read:   weekStart.Add(Week + time.Hour).UnixMilli(),
			Reset:  nextReset,
			Used:   &used10,
			Last:   weekStart.Add(Week + 30*time.Minute).UnixMilli(),
			AtRead: 5,
			Amount: Amount{Input: 5},
		})
		book.advanceWithGroup(next, grp)
		if len(book.History) == 0 {
			t.Fatalf("expected archived week in book.History")
		}
		closed := book.History[0].summary(grp)
		if math.Abs(closed.USD()-65) > 1e-6 {
			t.Fatalf("archived closed.USD() = %v, want 65 (no double-counting)", closed.USD())
		}
	})
}

func t15Time(t14 time.Time) time.Time {
	return t14.Add(time.Hour)
}

// Lock hierarchy & concurrency race test: revokeDevice, issueDeviceWithHistory (mode=replace),
// saveDeviceWithBackfill, and Server.report running concurrently must never deadlock or race.
func TestRevokedDeviceConcurrencyNoDeadlockOrRace(t *testing.T) {
	base := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	reset := base.Add(5 * 24 * time.Hour).UnixMilli()
	dir := t.TempDir()
	grpCfg := []group{{
		Name:    "Family-Race",
		Viewers: []string{digest("viewer-race")},
		Members: []memberSpec{{Name: "alice@example.invalid"}},
	}}
	cfgBytes, _ := json.Marshal(grpCfg)
	srv, err := NewServer(cfgBytes, dir)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srv.Now = func() time.Time { return base }
	grp := srv.groups["Family-Race"]
	pid := personID(grp.Name, "alice@example.invalid")

	// Seed an initial device and ledger entry.
	initIssued, err := srv.issueDeviceWithHistory(pid, "alice@example.invalid", false, false, 0, time.Hour, inviteModeAddDevice, "init", false)
	if err != nil {
		t.Fatalf("initial issue: %v", err)
	}
	initRed := redeemInviteCode(t, srv, initIssued.Code, "alice@example.invalid", false)
	used15 := 15.0
	if err := srv.saveDeviceWithBackfill(grant{group: grp, writer: "alice@example.invalid"}, initIssued.DeviceID, Snapshot{
		Basis: Basis,
		At:    base.UnixMilli(),
		Windows: []Window{{
			Pool:    "Gemini",
			Codes:   []string{initRed.Permit.Code},
			Read:    base.UnixMilli(),
			Reset:   reset,
			Used:    &used15,
			Last:    base.UnixMilli(),
			AtRead:  10,
			Buckets: []UsageBucket{makeBucket(base.Add(-time.Hour), 10, 1000)},
			Amount:  Amount{Input: 10, InputTokens: 1000},
		}},
	}, base.Add(-2*time.Hour).UnixMilli(), 0); err != nil {
		t.Fatalf("initial saveDeviceWithBackfill: %v", err)
	}

	var wg sync.WaitGroup
	// Goroutine 1: repeated mode=replace issue (access.json.lock -> release -> ledgerMu.Lock).
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 20 {
			_, _ = srv.issueDeviceWithHistory(pid, "alice@example.invalid", false, true, base.Add(-2*time.Hour).UnixMilli(), time.Hour, inviteModeReplace, "r", false)
			if i%3 == 0 {
				_, _ = srv.revokeDevice(pid, "")
			}
		}
	}()

	// Goroutine 2: repeated saves with BackfillFrom (ledgerMu.Lock).
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 20 {
			at := base.Add(time.Duration(i+1) * time.Second).UnixMilli()
			_ = srv.saveDeviceWithBackfill(grant{group: grp, writer: "alice@example.invalid"}, "dev_concurrent", Snapshot{
				Basis: Basis,
				At:    at,
				Windows: []Window{{
					Pool:    "Gemini",
					Codes:   []string{initRed.Permit.Code},
					Read:    at,
					Reset:   reset,
					Used:    &used15,
					Last:    at,
					AtRead:  10 + float64(i),
					Buckets: []UsageBucket{makeBucket(base.Add(-time.Hour), 10+float64(i), 1000)},
					Amount:  Amount{Input: 10 + float64(i), InputTokens: 1000},
				}},
			}, base.Add(-2*time.Hour).UnixMilli(), base.Add(-2*time.Hour).UnixMilli())
		}
	}()

	// Goroutine 3: repeated Server.report (readActiveDeviceIDs -> ledgerMu.RLock).
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 30 {
			if _, repErr := srv.report(grp, base.Add(time.Minute)); repErr != nil {
				t.Errorf("concurrent report failed: %v", repErr)
			}
		}
	}()

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("deadlock detected in concurrent revoke/issue/save/report test")
	}

	// Verify access.json is still readable or cleanly absent after concurrent ops.
	if raw, readErr := os.ReadFile(filepath.Join(dir, "access.json")); readErr == nil {
		var recs map[string]authorization
		if err := json.Unmarshal(raw, &recs); err != nil {
			t.Fatalf("access.json corrupted: %v", err)
		}
	}
}

// Adversarial test: replace + backfill with a tiny single overlapping bucket must NOT wipe out
// old device spend or falsely bridge CoverageFrom.
func TestRevokedDeviceAdversarialTinyBucketCannotWipeout(t *testing.T) {
	weekStart := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	t14 := weekStart.Add(14 * time.Hour)
	t15 := weekStart.Add(15 * time.Hour)
	t16 := weekStart.Add(16 * time.Hour)
	t17 := weekStart.Add(17 * time.Hour)
	reset := weekStart.Add(Week).UnixMilli()

	clock := weekStart
	srv, _, grp := newRevokedTestServer(t, &clock, 0)
	alicePID := personID(grp.Name, "alice@example.invalid")

	aliceOld, err := srv.issueDeviceWithHistory(alicePID, "alice@example.invalid", false, false, 0, time.Hour, inviteModeAddDevice, "old-pc", false)
	if err != nil {
		t.Fatalf("issue alice old: %v", err)
	}
	aliceOldRed := redeemInviteCode(t, srv, aliceOld.Code, "alice@example.invalid", false)

	clock = t16
	used40 := 40.0
	uploadSnapshotHTTP(t, srv, aliceOldRed.Upload, Snapshot{
		Basis: Basis,
		At:    t16.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{aliceOldRed.Permit.Code},
			Read:   t16.UnixMilli(),
			Reset:  reset,
			Used:   &used40,
			Last:   t15.Add(20 * time.Minute).UnixMilli(),
			AtRead: 200,
			Buckets: []UsageBucket{
				makeBucket(t14, 100, 10000),
				makeBucket(t15, 100, 10000),
			},
			Amount: Amount{
				Input:       200,
				InputTokens: 20000,
				Models:      []ModelAmount{{Model: "gemini-2.5-pro", Amount: Amount{Input: 200, InputTokens: 20000}}},
			},
		}},
	})

	// Replace with HistoryFrom=14:00, then upload only a tiny $0.01 / 1-token bucket at 15:00.
	clock = t16.Add(time.Minute)
	aliceNew, err := srv.issueDeviceWithHistory(alicePID, "alice@example.invalid", false, true, t14.UnixMilli(), time.Hour, inviteModeReplace, "new-pc", false)
	if err != nil {
		t.Fatalf("issue alice replace: %v", err)
	}
	aliceNewRed := redeemInviteCode(t, srv, aliceNew.Code, "alice@example.invalid", true)

	clock = t17
	uploadSnapshotHTTP(t, srv, aliceNewRed.Upload, Snapshot{
		Basis: Basis,
		At:    t17.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{aliceNewRed.Permit.Code},
			Read:   t17.UnixMilli(),
			Reset:  reset,
			Used:   &used40,
			Last:   t15.Add(10 * time.Minute).UnixMilli(),
			AtRead: 0.01,
			Buckets: []UsageBucket{
				makeBucket(t15, 0.01, 1),
			},
			Amount: Amount{
				Input:       0.01,
				InputTokens: 1,
				Incomplete:  true,
			},
		}},
	})

	rep, err := srv.report(grp, t17.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	alice := findMember(t, rep.Pools[0], "alice@example.invalid")
	if math.Abs(alice.USD()-200) > 1e-6 {
		t.Fatalf("alice USD = %v, want 200 (tiny bucket must not wipe out historical spend)", alice.USD())
	}
	if alice.Amount.TotalTokens() != 20000 {
		t.Fatalf("alice TotalTokens = %d, want 20000", alice.Amount.TotalTokens())
	}
	if len(alice.buckets) != 2 {
		t.Fatalf("alice buckets len = %d, want 2 (14:00 and 15:00)", len(alice.buckets))
	}
	for _, b := range alice.buckets {
		if b.At == t14.Unix() && (math.Abs(b.USD()-100) > 1e-6 || b.TotalTokens() != 10000) {
			t.Fatalf("bucket 14:00 = ($%v, %d tok), want ($100, 10000 tok)", b.USD(), b.TotalTokens())
		}
		if b.At == t15.Unix() && (math.Abs(b.USD()-100) > 1e-6 || b.TotalTokens() != 10000) {
			t.Fatalf("bucket 15:00 = ($%v, %d tok), want ($100, 10000 tok)", b.USD(), b.TotalTokens())
		}
	}
	if alice.Coverage == "complete" {
		t.Fatalf("alice.Coverage = %q, want incomplete (CoverageFrom must not be bridged when backfill has uncovered residual)", alice.Coverage)
	}

	// Verify mergeDeviceSamplesWithFresh also preserves CoverageFrom and Incomplete on the new device.
	pools, err := srv.read(srv.path(grp.Name))
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	rawDevs := pools["Gemini"].Current.DeviceEntries[digest("alice@example.invalid")]
	deduped := dedupRevokedOverlapDevices(rawDevs)
	if deduped[aliceNew.DeviceID].CoverageFrom != t14.UnixMilli() {
		t.Fatalf("new device CoverageFrom = %d, want %d (must not be bridged)", deduped[aliceNew.DeviceID].CoverageFrom, t14.UnixMilli())
	}
	merged := mergeDeviceSamplesWithFresh(rawDevs, freshMS)
	if merged.CoverageFrom != t14.UnixMilli() || !merged.Incomplete {
		t.Fatalf("merged CoverageFrom=%d Incomplete=%v, want (%d, true)", merged.CoverageFrom, merged.Incomplete, t14.UnixMilli())
	}
}

// Normal partial local logs replacement: old device has 10:00, 12:00, 14:00, 15:00;
// new device with HistoryFrom=14:00 only recovered 15:00 (same amount) + 16:00 (new spend).
func TestRevokedDevicePartialLocalLogsReplacement(t *testing.T) {
	weekStart := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	t10 := weekStart.Add(10 * time.Hour)
	t12 := weekStart.Add(12 * time.Hour)
	t14 := weekStart.Add(14 * time.Hour)
	t15 := weekStart.Add(15 * time.Hour)
	t16 := weekStart.Add(16 * time.Hour)
	t17 := weekStart.Add(17 * time.Hour)
	reset := weekStart.Add(Week).UnixMilli()

	clock := weekStart
	srv, _, grp := newRevokedTestServer(t, &clock, 0)
	alicePID := personID(grp.Name, "alice@example.invalid")
	bobPID := personID(grp.Name, "bob@example.invalid")

	aliceOld, err := srv.issueDeviceWithHistory(alicePID, "alice@example.invalid", false, false, 0, time.Hour, inviteModeAddDevice, "old-pc", false)
	if err != nil {
		t.Fatalf("issue alice old: %v", err)
	}
	aliceOldRed := redeemInviteCode(t, srv, aliceOld.Code, "alice@example.invalid", false)

	bobDev, err := srv.issueDeviceWithHistory(bobPID, "bob@example.invalid", false, false, 0, time.Hour, inviteModeAddDevice, "bob-pc", false)
	if err != nil {
		t.Fatalf("issue bob: %v", err)
	}
	bobRed := redeemInviteCode(t, srv, bobDev.Code, "bob@example.invalid", false)

	clock = t16
	used30 := 30.0
	uploadSnapshotHTTP(t, srv, aliceOldRed.Upload, Snapshot{
		Basis: Basis,
		At:    t16.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{aliceOldRed.Permit.Code},
			Read:   t16.UnixMilli(),
			Reset:  reset,
			Used:   &used30,
			Last:   t15.Add(20 * time.Minute).UnixMilli(),
			AtRead: 60,
			Buckets: []UsageBucket{
				makeBucket(t10, 20, 2000),
				makeBucket(t12, 20, 2000),
				makeBucket(t14, 10, 1000),
				makeBucket(t15, 10, 1000),
			},
			Amount: Amount{Input: 60, InputTokens: 6000},
		}},
	})

	clock = t16.Add(time.Minute)
	if _, err := srv.revokeDevice(alicePID, aliceOld.DeviceID); err != nil {
		t.Fatalf("revoke alice old: %v", err)
	}
	aliceNew, err := srv.issueDeviceWithHistory(alicePID, "alice@example.invalid", false, true, t14.UnixMilli(), time.Hour, inviteModeAddDevice, "new-pc", false)
	if err != nil {
		t.Fatalf("issue alice new: %v", err)
	}
	aliceNewRed := redeemInviteCode(t, srv, aliceNew.Code, "alice@example.invalid", true)

	// New device only has 15:00 ($10, overlapping) and 16:00 ($15, new); 14:00 log is missing locally.
	clock = t17
	used50 := 50.0
	uploadSnapshotHTTP(t, srv, aliceNewRed.Upload, Snapshot{
		Basis: Basis,
		At:    t17.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{aliceNewRed.Permit.Code},
			Read:   t17.UnixMilli(),
			Reset:  reset,
			Used:   &used50,
			Last:   t16.Add(45 * time.Minute).UnixMilli(),
			AtRead: 25,
			Buckets: []UsageBucket{
				makeBucket(t15, 10, 1000),
				makeBucket(t16, 15, 1500),
			},
			Amount: Amount{Input: 25, InputTokens: 2500, Incomplete: true},
		}},
	})
	uploadSnapshotHTTP(t, srv, bobRed.Upload, Snapshot{
		Basis: Basis,
		At:    t17.UnixMilli(),
		Windows: []Window{{
			Pool:    "Gemini",
			Codes:   []string{bobRed.Permit.Code},
			Read:    t17.UnixMilli(),
			Reset:   reset,
			Used:    &used50,
			Last:    t16.Add(30 * time.Minute).UnixMilli(),
			AtRead:  75,
			Buckets: []UsageBucket{makeBucket(t10, 75, 7500)},
			Amount:  Amount{Input: 75, InputTokens: 7500},
		}},
	})

	rep, err := srv.report(grp, t17.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	pool := rep.Pools[0]
	alice := findMember(t, pool, "alice@example.invalid")
	// 10:00 ($20) + 12:00 ($20) + 14:00 ($10 preserved) + 15:00 ($10 deduped) + 16:00 ($15 new) = $75.
	if math.Abs(alice.USD()-75) > 1e-6 {
		t.Fatalf("alice USD = %v, want 75", alice.USD())
	}
	if alice.Amount.TotalTokens() != 7500 {
		t.Fatalf("alice TotalTokens = %d, want 7500", alice.Amount.TotalTokens())
	}
	if len(alice.buckets) != 5 {
		t.Fatalf("alice buckets len = %d, want 5 (10,12,14,15,16)", len(alice.buckets))
	}
	for _, b := range alice.buckets {
		if b.At == t14.Unix() && (math.Abs(b.USD()-10) > 1e-6 || b.TotalTokens() != 1000) {
			t.Fatalf("bucket 14:00 = ($%v, %d tok), want ($10, 1000 tok) preserved", b.USD(), b.TotalTokens())
		}
		if b.At == t15.Unix() && (math.Abs(b.USD()-10) > 1e-6 || b.TotalTokens() != 1000) {
			t.Fatalf("bucket 15:00 = ($%v, %d tok), want ($10, 1000 tok) deduped", b.USD(), b.TotalTokens())
		}
	}
	if alice.atReadUnaligned {
		t.Fatalf("alice.atReadUnaligned = true, want false")
	}
	if math.Abs(pool.AtRead-150) > 1e-4 {
		t.Fatalf("pool.AtRead = %v, want 150", pool.AtRead)
	}
	if alice.Coverage == "complete" {
		t.Fatalf("alice.Coverage = %q, want incomplete because 14:00 was missing on backfill device", alice.Coverage)
	}
}

// Idempotency and cross-restart archive test: repeated dedup calls, nested mergeDeviceSamplesWithFresh,
// advanceWithGroup, and applyEarlyResetToLedger must produce zero drift after JSON round-trip.
func TestRevokedDeviceDedupIdempotencyAndCrossRestartArchive(t *testing.T) {
	weekStart := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	t14 := weekStart.Add(14 * time.Hour)
	t15 := weekStart.Add(15 * time.Hour)
	t16 := weekStart.Add(16 * time.Hour)
	t17 := weekStart.Add(17 * time.Hour)
	reset := weekStart.Add(Week).UnixMilli()
	nextReset := weekStart.Add(2 * Week).UnixMilli()
	used40 := 40.0
	used10 := 10.0
	aliceKey := digest("alice@example.invalid")
	grp := &group{
		Name:    "Family-Idempotent",
		Members: []memberSpec{{Name: "alice@example.invalid"}},
	}

	makeDevs := func() map[string]sample {
		oldDev := sample{
			At:        t15.Add(30 * time.Minute).UnixMilli(),
			RevokedAt: t16.UnixMilli(),
			Window: Window{
				Pool:   "Gemini",
				Read:   t15.Add(30 * time.Minute).UnixMilli(),
				Reset:  reset,
				Used:   &used40,
				Last:   t15.Add(20 * time.Minute).UnixMilli(),
				AtRead: 200,
				Buckets: []UsageBucket{
					makeBucket(t14, 100, 10000),
					makeBucket(t15, 100, 10000),
				},
				Amount: Amount{Input: 200, InputTokens: 20000},
			},
		}
		newDev := sample{
			At:           t17.UnixMilli(),
			BackfillFrom: t14.UnixMilli(),
			Window: Window{
				Pool:         "Gemini",
				Read:         t17.UnixMilli(),
				Reset:        reset,
				Used:         &used40,
				Last:         t16.Add(30 * time.Minute).UnixMilli(),
				AtRead:       15.01,
				CoverageFrom: t14.UnixMilli(),
				Buckets: []UsageBucket{
					makeBucket(t15, 0.01, 1), // partial overlap with oldDev
					makeBucket(t16, 15, 1500),
				},
				Amount: Amount{Input: 15.01, InputTokens: 1501, Incomplete: true},
			},
		}
		return map[string]sample{"old": oldDev, "new": newDev}
	}

	t.Run("repeated_dedup_and_nested_merge", func(t *testing.T) {
		devs := makeDevs()
		once := dedupRevokedOverlapDevices(devs)
		twice := dedupRevokedOverlapDevices(once)
		if math.Abs(once["old"].USD()-twice["old"].USD()) > 1e-9 || once["old"].TotalTokens() != twice["old"].TotalTokens() {
			t.Fatalf("second dedup mutated old device: once=($%v,%d) twice=($%v,%d)", once["old"].USD(), once["old"].TotalTokens(), twice["old"].USD(), twice["old"].TotalTokens())
		}
		m1 := mergeDeviceSamplesWithFresh(devs, freshMS)
		m2 := mergeDeviceSamplesWithFresh(once, freshMS)
		if math.Abs(m1.USD()-215) > 1e-6 || math.Abs(m2.USD()-215) > 1e-6 {
			t.Fatalf("merged USD m1=%v m2=%v, want 215", m1.USD(), m2.USD())
		}
		if m1.TotalTokens() != 21500 || m2.TotalTokens() != 21500 {
			t.Fatalf("merged tokens m1=%d m2=%d, want 21500", m1.TotalTokens(), m2.TotalTokens())
		}
	})

	t.Run("advanceWithGroup_cross_restart_zero_drift", func(t *testing.T) {
		devs := makeDevs()
		book := &ledger{
			Current: period{
				Reset:         reset,
				Read:          t17.UnixMilli(),
				Used:          used40,
				Entries:       map[string]sample{aliceKey: mergeDeviceSamples(devs)},
				DeviceEntries: map[string]map[string]sample{aliceKey: devs},
			},
		}
		next := newPeriod(nextReset)
		next.putDevice(aliceKey, "new", weekStart.Add(Week+time.Hour).UnixMilli(), Window{
			Pool:   "Gemini",
			Read:   weekStart.Add(Week + time.Hour).UnixMilli(),
			Reset:  nextReset,
			Used:   &used10,
			Last:   weekStart.Add(Week + 30*time.Minute).UnixMilli(),
			AtRead: 5,
			Amount: Amount{Input: 5},
		})
		book.advanceWithGroup(next, grp)
		if len(book.History) == 0 {
			t.Fatalf("expected archived week")
		}
		beforeRestart := book.History[0].summary(grp)
		if math.Abs(beforeRestart.USD()-215) > 1e-6 {
			t.Fatalf("beforeRestart USD = %v, want 215", beforeRestart.USD())
		}
		// Raw DeviceEntries in archive must stay un-deducted ($200 on old device).
		if math.Abs(book.History[0].DeviceEntries[aliceKey]["old"].USD()-200) > 1e-6 {
			t.Fatalf("archive DeviceEntries[old] USD = %v, want 200 (raw audit record)", book.History[0].DeviceEntries[aliceKey]["old"].USD())
		}

		// Simulate service restart via JSON marshal + unmarshal.
		raw, err := json.Marshal(book.History[0])
		if err != nil {
			t.Fatalf("marshal archive: %v", err)
		}
		var reloaded archive
		if err := json.Unmarshal(raw, &reloaded); err != nil {
			t.Fatalf("unmarshal archive: %v", err)
		}
		afterRestart := reloaded.summary(grp)
		if math.Abs(afterRestart.USD()-beforeRestart.USD()) > 1e-9 || afterRestart.TotalTokens() != beforeRestart.TotalTokens() {
			t.Fatalf("cross-restart drift: before=($%v,%d) after=($%v,%d)", beforeRestart.USD(), beforeRestart.TotalTokens(), afterRestart.USD(), afterRestart.TotalTokens())
		}
	})

	t.Run("applyEarlyResetToLedger_cross_restart_zero_drift", func(t *testing.T) {
		clock := t17
		srv, _, grpSrv := newRevokedTestServer(t, &clock, 0)
		devs := makeDevs()
		book := &ledger{
			Current: period{
				Reset:         reset,
				Read:          t17.UnixMilli(),
				Used:          used40,
				Entries:       map[string]sample{aliceKey: mergeDeviceSamples(devs)},
				DeviceEntries: map[string]map[string]sample{aliceKey: devs},
			},
		}
		ev := earlyResetEvent{
			FloorMS:    t16.UnixMilli(),
			PrevUsed:   40,
			PrevReadMS: t15.Add(30 * time.Minute).UnixMilli(),
		}
		if !book.applyEarlyResetToLedger(srv, grpSrv.Name, "Gemini", grpSrv, 0, ev) {
			t.Fatalf("applyEarlyResetToLedger returned false")
		}
		if len(book.History) == 0 {
			t.Fatalf("expected early-reset archive")
		}
		beforeRestart := book.History[0].summary(grpSrv)
		// Pre-reset (< 16:00): 14:00 ($100) + 15:00 ($99.99 old + $0.01 new) = $200.
		if math.Abs(beforeRestart.USD()-200) > 1e-6 {
			t.Fatalf("early reset beforeRestart USD = %v, want 200", beforeRestart.USD())
		}
		if math.Abs(book.History[0].DeviceEntries[aliceKey]["old"].USD()-200) > 1e-6 {
			t.Fatalf("early reset archive DeviceEntries[old] USD = %v, want 200 (raw audit record)", book.History[0].DeviceEntries[aliceKey]["old"].USD())
		}

		raw, err := json.Marshal(book.History[0])
		if err != nil {
			t.Fatalf("marshal early-reset archive: %v", err)
		}
		var reloaded archive
		if err := json.Unmarshal(raw, &reloaded); err != nil {
			t.Fatalf("unmarshal early-reset archive: %v", err)
		}
		afterRestart := reloaded.summary(grpSrv)
		if math.Abs(afterRestart.USD()-beforeRestart.USD()) > 1e-9 || afterRestart.TotalTokens() != beforeRestart.TotalTokens() {
			t.Fatalf("early reset cross-restart drift: before=($%v,%d) after=($%v,%d)", beforeRestart.USD(), beforeRestart.TotalTokens(), afterRestart.USD(), afterRestart.TotalTokens())
		}
	})
}

// Multiple active backfill devices overlapping the same revoked device in the same bucket:
// old device deduction must never exceed its original bucket amount, and merged total must be >= max(old, new1, new2).
func TestRevokedDeviceMultipleBackfillDevicesSameBucket(t *testing.T) {
	t14 := time.Date(2026, 12, 22, 14, 0, 0, 0, time.UTC)
	t15 := t14.Add(time.Hour)
	t16 := t14.Add(2 * time.Hour)
	reset := t14.Add(5 * 24 * time.Hour).UnixMilli()
	used40 := 40.0

	oldDev := sample{
		At:        t15.Add(30 * time.Minute).UnixMilli(),
		RevokedAt: t15.Add(45 * time.Minute).UnixMilli(),
		Window: Window{
			Pool:   "Gemini",
			Read:   t15.Add(30 * time.Minute).UnixMilli(),
			Reset:  reset,
			Used:   &used40,
			Last:   t15.Add(20 * time.Minute).UnixMilli(),
			AtRead: 60,
			Buckets: []UsageBucket{
				makeBucket(t14, 30, 3000),
				makeBucket(t15, 30, 3000),
			},
			Amount: Amount{Input: 60, InputTokens: 6000},
		},
	}
	newDev1 := sample{
		At:           t16.UnixMilli(),
		BackfillFrom: t14.UnixMilli(),
		Window: Window{
			Pool:   "Gemini",
			Read:   t16.UnixMilli(),
			Reset:  reset,
			Used:   &used40,
			Last:   t15.Add(20 * time.Minute).UnixMilli(),
			AtRead: 25,
			Buckets: []UsageBucket{
				makeBucket(t14, 20, 2000), // combined with newDev2 ($25) = $45 > old ($30)
				makeBucket(t15, 5, 500),   // combined with newDev2 ($10) = $15 < old ($30)
			},
			Amount: Amount{Input: 25, InputTokens: 2500},
		},
	}
	newDev2 := sample{
		At:           t16.UnixMilli(),
		BackfillFrom: t14.UnixMilli(),
		Window: Window{
			Pool:   "Gemini",
			Read:   t16.UnixMilli(),
			Reset:  reset,
			Used:   &used40,
			Last:   t15.Add(20 * time.Minute).UnixMilli(),
			AtRead: 35,
			Buckets: []UsageBucket{
				makeBucket(t14, 25, 2500),
				makeBucket(t15, 10, 1000),
			},
			Amount: Amount{Input: 35, InputTokens: 3500},
		},
	}

	devs := map[string]sample{"old": oldDev, "new-1": newDev1, "new-2": newDev2}
	deduped := dedupRevokedOverlapDevices(devs)
	// Old device 14:00 ($30 - $45 clamped to $0, removed), 15:00 ($30 - $15 = $15).
	if math.Abs(deduped["old"].USD()-15) > 1e-6 || deduped["old"].TotalTokens() != 1500 {
		t.Fatalf("deduped old = ($%v, %d tok), want ($15, 1500 tok)", deduped["old"].USD(), deduped["old"].TotalTokens())
	}
	merged := mergeDeviceSamplesWithFresh(devs, freshMS)
	// 14:00 = $45 ($20+$25, >= max(30,20,25)), 15:00 = $30 ($15+$5+$10, >= max(30,5,10)) => total $75.
	if math.Abs(merged.USD()-75) > 1e-6 || merged.TotalTokens() != 7500 {
		t.Fatalf("merged = ($%v, %d tok), want ($75, 7500 tok)", merged.USD(), merged.TotalTokens())
	}
	for _, b := range merged.Buckets {
		if b.At == t14.Unix() && math.Abs(b.USD()-45) > 1e-6 {
			t.Fatalf("merged 14:00 bucket = %v, want 45", b.USD())
		}
		if b.At == t15.Unix() && math.Abs(b.USD()-30) > 1e-6 {
			t.Fatalf("merged 15:00 bucket = %v, want 30", b.USD())
		}
	}
}
