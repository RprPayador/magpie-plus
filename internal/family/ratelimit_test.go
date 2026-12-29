package family

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRateLimiterPreservesBlockedKeysUnderFlood(t *testing.T) {
	rl := newRateLimiter()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	// Pre-block one IP in each of member-auth, admin-auth, and redeem.
	blockedMemberIP := "198.51.100.1"
	for range memberAuthFailLimitPerMin {
		rl.recordFailure(rateScopeMemberAuth, blockedMemberIP, now)
	}
	if !rl.isBlocked(rateScopeMemberAuth, blockedMemberIP, memberAuthFailLimitPerMin, now) {
		t.Fatalf("expected %s to be blocked in %s", blockedMemberIP, rateScopeMemberAuth)
	}

	blockedAdminIP := "198.51.100.2"
	for range adminAuthFailLimitPerMin {
		rl.recordFailure(rateScopeAdminAuth, blockedAdminIP, now)
	}
	if !rl.isBlocked(rateScopeAdminAuth, blockedAdminIP, adminAuthFailLimitPerMin, now) {
		t.Fatalf("expected %s to be blocked in %s", blockedAdminIP, rateScopeAdminAuth)
	}

	blockedRedeemIP := "198.51.100.3"
	for range redeemRateLimitPerMin {
		if !rl.allowAndRecord(rateScopeRedeem, blockedRedeemIP, redeemRateLimitPerMin, now) {
			t.Fatalf("unexpected early block on redeem")
		}
	}
	if rl.allowAndRecord(rateScopeRedeem, blockedRedeemIP, redeemRateLimitPerMin, now) {
		t.Fatalf("expected %s to be blocked in %s", blockedRedeemIP, rateScopeRedeem)
	}

	// Flood each scope with > rateLimitMaxKeys (2048) distinct single-hit IPs.
	floodCount := rateLimitMaxKeys + 1000
	for i := range floodCount {
		ip := fmt.Sprintf("203.0.%d.%d", (i>>8)&0xff, i&0xff)
		ts := now.Add(time.Duration(i) * time.Millisecond)
		rl.recordFailure(rateScopeMemberAuth, ip, ts)
		rl.recordFailure(rateScopeAdminAuth, ip, ts)
		rl.allowAndRecord(rateScopeRedeem, ip, redeemRateLimitPerMin, ts)
	}

	checkTime := now.Add(10 * time.Second)
	if !rl.isBlocked(rateScopeMemberAuth, blockedMemberIP, memberAuthFailLimitPerMin, checkTime) {
		t.Fatalf("blocked IP %s was evicted from %s during flood", blockedMemberIP, rateScopeMemberAuth)
	}
	if !rl.isBlocked(rateScopeAdminAuth, blockedAdminIP, adminAuthFailLimitPerMin, checkTime) {
		t.Fatalf("blocked IP %s was evicted from %s during flood", blockedAdminIP, rateScopeAdminAuth)
	}
	if rl.allowAndRecord(rateScopeRedeem, blockedRedeemIP, redeemRateLimitPerMin, checkTime) {
		t.Fatalf("blocked IP %s was evicted from %s during flood", blockedRedeemIP, rateScopeRedeem)
	}

	// Verify per-scope capacity cap is respected.
	rl.mu.Lock()
	for _, scope := range []string{rateScopeMemberAuth, rateScopeAdminAuth, rateScopeRedeem} {
		if got := len(rl.scopes[scope]); got > rateLimitMaxKeys {
			rl.mu.Unlock()
			t.Fatalf("scope %s exceeded rateLimitMaxKeys: got %d, max %d", scope, got, rateLimitMaxKeys)
		}
	}
	rl.mu.Unlock()
}

func TestRateLimiterScopeIsolationMemberAPIFlood(t *testing.T) {
	rl := newRateLimiter()
	rl.maxKeys = 32
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	// Record partial (unblocked) and blocked entries in admin-auth and member-auth.
	rl.recordFailure(rateScopeAdminAuth, "198.51.100.10", now)
	for range adminAuthFailLimitPerMin {
		rl.recordFailure(rateScopeAdminAuth, "198.51.100.11", now)
	}
	rl.recordFailure(rateScopeMemberAuth, "198.51.100.20", now)
	for range memberAuthFailLimitPerMin {
		rl.recordFailure(rateScopeMemberAuth, "198.51.100.21", now)
	}

	// Flood member-api well past maxKeys.
	for i := range 200 {
		rl.allowAndRecord(rateScopeMemberAPI, fmt.Sprintf("tok-%d", i), memberAPIRateLimitPerMin, now.Add(time.Duration(i)*time.Millisecond))
	}

	// admin-auth and member-auth buckets must be completely unaffected.
	rl.mu.Lock()
	adminCount := len(rl.scopes[rateScopeAdminAuth])
	memberAuthCount := len(rl.scopes[rateScopeMemberAuth])
	memberAPICount := len(rl.scopes[rateScopeMemberAPI])
	rl.mu.Unlock()

	if adminCount != 2 {
		t.Fatalf("admin-auth bucket count = %d, want 2 (affected by member-api flood)", adminCount)
	}
	if memberAuthCount != 2 {
		t.Fatalf("member-auth bucket count = %d, want 2 (affected by member-api flood)", memberAuthCount)
	}
	if memberAPICount > rl.maxKeys {
		t.Fatalf("member-api bucket count = %d, want <= %d", memberAPICount, rl.maxKeys)
	}
	if !rl.isBlocked(rateScopeAdminAuth, "198.51.100.11", adminAuthFailLimitPerMin, now.Add(time.Second)) {
		t.Fatalf("admin-auth blocked IP lost after member-api flood")
	}
	if !rl.isBlocked(rateScopeMemberAuth, "198.51.100.21", memberAuthFailLimitPerMin, now.Add(time.Second)) {
		t.Fatalf("member-auth blocked IP lost after member-api flood")
	}
}

func TestRateLimiterDeterministicEvictionOrder(t *testing.T) {
	rl := newRateLimiter()
	rl.maxKeys = 3
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	// Key A: 1 hit at t+0 (unblocked, lowest hits, oldest -> should be evicted first)
	rl.allowAndRecord(rateScopeRedeem, "ip-a", redeemRateLimitPerMin, now)
	// Key B: 2 hits at t+1s, t+2s (unblocked, higher hits)
	rl.allowAndRecord(rateScopeRedeem, "ip-b", redeemRateLimitPerMin, now.Add(time.Second))
	rl.allowAndRecord(rateScopeRedeem, "ip-b", redeemRateLimitPerMin, now.Add(2*time.Second))
	// Key C: 5 hits at t+0 (blocked)
	for range redeemRateLimitPerMin {
		rl.allowAndRecord(rateScopeRedeem, "ip-c", redeemRateLimitPerMin, now)
	}

	// Inserting Key D must evict Key A (1 hit, oldest), preserving B and blocked C.
	rl.allowAndRecord(rateScopeRedeem, "ip-d", redeemRateLimitPerMin, now.Add(3*time.Second))

	rl.mu.Lock()
	_, hasA := rl.scopes[rateScopeRedeem]["ip-a"]
	_, hasB := rl.scopes[rateScopeRedeem]["ip-b"]
	_, hasC := rl.scopes[rateScopeRedeem]["ip-c"]
	_, hasD := rl.scopes[rateScopeRedeem]["ip-d"]
	rl.mu.Unlock()

	if hasA {
		t.Fatalf("expected ip-a (lowest hit, oldest unblocked) to be evicted")
	}
	if !hasB || !hasC || !hasD {
		t.Fatalf("expected ip-b, ip-c, ip-d to remain; got B=%v C=%v D=%v", hasB, hasC, hasD)
	}
}

func TestAuthenticatedMemberAPIRateLimitIsolationAndFastPath(t *testing.T) {
	f := newAttestTestFixture(t)
	// Same NAT IP shared by:
	// 1. aliceDev1 (abusive device hammering /v1/policy, /v1/check, /v1/usage)
	// 2. aliceDev2 (second normal device of the same member)
	// 3. bob (another normal member)
	// 4. legacyClient (legacy client without attest-v1 headers)
	aliceDev1 := f.addAndRedeemMember(t, "alice@example.invalid", false)
	aliceDev2 := f.addAndRedeemMember(t, "alice@example.invalid", true)
	bob := f.addAndRedeemMember(t, "bob@example.invalid", false)
	legacyClient := f.addAndRedeemMember(t, "legacy@example.invalid", false)

	// Complete initial /v1/policy for aliceDev2 and bob so they hold verified slots and fresh nonces.
	if rec, tries := f.doAttestWithRetry(aliceDev2, http.MethodPost, "/v1/policy", f.policyBody(), nil); rec.Code != http.StatusOK || tries != 1 {
		t.Fatalf("aliceDev2 initial /v1/policy got %d/%d, want 200/1", rec.Code, tries)
	}
	if rec, tries := f.doAttestWithRetry(bob, http.MethodPost, "/v1/policy", f.policyBody(), nil); rec.Code != http.StatusOK || tries != 1 {
		t.Fatalf("bob initial /v1/policy got %d/%d, want 200/1", rec.Code, tries)
	}

	// Hammer /v1/policy, /v1/check, /v1/usage with aliceDev1 up to memberAPIRateLimitPerMin (60).
	snapBytes, _ := json.Marshal(makeIntegrityTestSnapshot(f.now, aliceDev1.permit))
	for i := range memberAPIRateLimitPerMin {
		var rec *httptest.ResponseRecorder
		var tries int
		switch i % 3 {
		case 0:
			rec, tries = f.doAttestWithRetry(aliceDev1, http.MethodPost, "/v1/policy", f.policyBody(), nil)
			if rec.Code != http.StatusOK || tries != 1 {
				t.Fatalf("aliceDev1 request %d (/v1/policy) got %d/%d, want 200/1", i+1, rec.Code, tries)
			}
		case 1:
			rec, tries = f.doAttestWithRetry(aliceDev1, http.MethodPost, "/v1/check", nil, nil)
			if rec.Code != http.StatusOK || tries != 1 {
				t.Fatalf("aliceDev1 request %d (/v1/check) got %d/%d, want 200/1", i+1, rec.Code, tries)
			}
		case 2:
			rec, tries = f.doAttestWithRetry(aliceDev1, http.MethodPost, "/v1/usage", snapBytes, nil)
			if rec.Code != http.StatusNoContent || tries != 1 {
				t.Fatalf("aliceDev1 request %d (/v1/usage) got %d/%d, want 204/1", i+1, rec.Code, tries)
			}
		}
	}

	// 61st request from aliceDev1 on /v1/policy, /v1/check, /v1/usage must return 429 + Retry-After: 60.
	for _, tc := range []struct {
		path string
		body []byte
	}{
		{path: "/v1/policy", body: f.policyBody()},
		{path: "/v1/check", body: nil},
		{path: "/v1/usage", body: snapBytes},
	} {
		req := f.buildAttestRequest(aliceDev1, http.MethodPost, tc.path, tc.body, f.now, nil, nil)
		rec := httptest.NewRecorder()
		f.manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "60" {
			t.Fatalf("rate-limited aliceDev1 %s got %d Retry-After=%q, want 429/60", tc.path, rec.Code, rec.Header().Get("Retry-After"))
		}
	}

	// Verify fast-path rejects rate-limited tokenHash BEFORE acquiring access.json.lock.
	_, unlock, err := f.manager.service.lockAccess()
	if err != nil {
		t.Fatalf("lockAccess failed: %v", err)
	}
	done := make(chan int, 1)
	go func() {
		req := f.buildAttestRequest(aliceDev1, http.MethodPost, "/v1/check", nil, f.now, nil, nil)
		rec := httptest.NewRecorder()
		f.manager.ServeHTTP(rec, req)
		done <- rec.Code
	}()
	select {
	case code := <-done:
		if code != http.StatusTooManyRequests {
			unlock()
			t.Fatalf("fast-path while access.json.lock held got %d, want 429", code)
		}
	case <-time.After(2 * time.Second):
		unlock()
		t.Fatalf("rate-limited request blocked waiting for access.json.lock instead of fast-pathing")
	}
	unlock()

	// Same-member second device (aliceDev2) sharing the same NAT IP still succeeds on first try.
	aliceDev2Snap, _ := json.Marshal(makeIntegrityTestSnapshot(f.now, aliceDev2.permit))
	if rec, tries := f.doAttestWithRetry(aliceDev2, http.MethodPost, "/v1/usage", aliceDev2Snap, nil); rec.Code != http.StatusNoContent || tries != 1 {
		t.Fatalf("aliceDev2 on same NAT IP got %d/%d, want 204/1", rec.Code, tries)
	}

	// Another member (bob) sharing the same NAT IP still succeeds on first try.
	bobSnap, _ := json.Marshal(makeIntegrityTestSnapshot(f.now, bob.permit))
	if rec, tries := f.doAttestWithRetry(bob, http.MethodPost, "/v1/usage", bobSnap, nil); rec.Code != http.StatusNoContent || tries != 1 {
		t.Fatalf("bob on same NAT IP got %d/%d, want 204/1", rec.Code, tries)
	}

	// Legacy client (no attest-v1 headers) sharing the same NAT IP polling at normal frequency still succeeds.
	legacyReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/policy", bytes.NewReader(f.policyBody()))
	legacyReq.RemoteAddr = "127.0.0.1:50001"
	legacyReq.Header.Set("Authorization", "Bearer "+legacyClient.uploadToken)
	legacyReq.Header.Set("Content-Type", "application/json")
	legacyReq.Header.Set(edgeProxyHeader, edgeMemberProxy)
	legacyReq.Header.Set("X-Real-IP", "198.51.100.10")
	legacyReq.Header.Set("X-Forwarded-For", "198.51.100.10")
	legacyReq.Header.Set(hdrClientVersion, f.version)
	legacyReq.Header.Set(hdrClientHash, f.binHash)
	legacyReq.Header.Set(hdrClientManifestHash, f.manifestHash)
	legacyReq.Header.Set(hdrClientManifestSig, f.manifestSig)
	legacyRec := httptest.NewRecorder()
	f.manager.ServeHTTP(legacyRec, legacyReq)
	if legacyRec.Code != http.StatusOK {
		t.Fatalf("legacy client on same NAT IP got %d, want 200", legacyRec.Code)
	}

	// After the 1-minute window passes, aliceDev1 recovers cleanly.
	f.now = f.now.Add(rateLimitWindow + time.Second)
	if rec, tries := f.doAttestWithRetry(aliceDev1, http.MethodPost, "/v1/policy", f.policyBody(), nil); rec.Code != http.StatusOK || tries != 1 {
		t.Fatalf("aliceDev1 after rate limit window got %d/%d, want 200/1", rec.Code, tries)
	}
}
