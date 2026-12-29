package family

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type attestTestFixture struct {
	manager      *Managed
	now          time.Time
	pub          ed25519.PublicKey
	priv         ed25519.PrivateKey
	binHash      string
	manifestHash string
	manifestSig  string
	version      string
	revision     int
}

func newAttestTestFixture(t *testing.T) *attestTestFixture {
	t.Helper()
	dir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetReleasePublicKey(hex.EncodeToString(pub))

	ver := "0.4.21"
	rel := writeSignedReleaseFixture(t, dir, ver, []byte("official-agy-0.4.21-binary"), priv)
	mSum := sha256.Sum256([]byte("canonical-manifest-0.4.21"))
	mHash := hex.EncodeToString(mSum[:])
	mSig := hex.EncodeToString(ed25519.Sign(priv, manifestSignMessage("agy", ver, rel.SHA256, mHash)))

	f := &attestTestFixture{
		manager:      manager,
		now:          time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC),
		pub:          pub,
		priv:         priv,
		binHash:      rel.SHA256,
		manifestHash: mHash,
		manifestSig:  mSig,
		version:      ver,
	}
	f.adminCall(t, `{"action":"create","name":"Family-Attest","revision":0}`)
	f.revision = 1
	return f
}

func (f *attestTestFixture) adminCall(t *testing.T, body string) AdminResult {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:50001"
	req.Header.Set("Authorization", "Bearer "+f.manager.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", adminMediaType)
	rec := httptest.NewRecorder()
	f.manager.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin call %s failed: %d %s", body, rec.Code, rec.Body.String())
	}
	var out AdminResult
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if f.manager.service != nil {
		f.manager.service.Now = func() time.Time { return f.now }
	}
	f.revision = out.Revision
	return out
}

type attestedMemberClient struct {
	email       string
	uploadToken string
	permit      Permit
	nonce       string
	expiresAt   int64
	sessionSalt string
}

func (f *attestTestFixture) addAndRedeemMember(t *testing.T, email string, addDevice bool) *attestedMemberClient {
	t.Helper()
	if !addDevice {
		f.adminCall(t, `{"action":"add","email":"`+email+`","source":"direct","intent":"renew","revision":`+strconv.Itoa(f.revision)+`,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`)
	}
	modePart := ""
	if addDevice {
		modePart = `,"mode":"add_device","deviceLabel":"Laptop"`
	}
	inv := f.adminCall(t, `{"action":"invite","email":"`+email+`","revision":`+strconv.Itoa(f.revision)+modePart+`}`)

	proof := identityTag(inv.Invite[:64], email)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
	req.RemoteAddr = "127.0.0.1:50001"
	req.Header.Set("Authorization", "Bearer "+proof)
	req.Header.Set(edgeProxyHeader, edgeMemberProxy)
	req.Header.Set("X-Real-IP", "198.51.100.10")
	req.Header.Set("X-Forwarded-For", "198.51.100.10")
	rec := httptest.NewRecorder()
	f.manager.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("redeem(%s) got %d, want 200", email, rec.Code)
	}
	var redeemed redemption
	if err := decode(rec.Body.Bytes(), &redeemed); err != nil {
		t.Fatalf("strict decode redemption failed: %v", err)
	}
	c := &attestedMemberClient{
		email:       email,
		uploadToken: redeemed.Upload,
		permit:      redeemed.Permit,
	}
	c.captureHeaders(rec.Header())
	return c
}

func (c *attestedMemberClient) captureHeaders(h http.Header) {
	if n := strings.TrimSpace(h.Get(hdrChallenge)); n != "" {
		c.nonce = n
	}
	if expStr := strings.TrimSpace(h.Get(hdrChallengeExpires)); expStr != "" {
		if v, err := strconv.ParseInt(expStr, 10, 64); err == nil {
			c.expiresAt = v
		}
	}
	if s := strings.TrimSpace(h.Get(hdrChallengeSalt)); s != "" {
		c.sessionSalt = s
	}
}

func (f *attestTestFixture) buildAttestRequest(c *attestedMemberClient, method, path string, body []byte, ts time.Time, nonceOverride *string, extra map[string]string) *http.Request {
	nonce := c.nonce
	if nonceOverride != nil {
		nonce = *nonceOverride
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:3496"+path, bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:50001"
	req.Header.Set("Authorization", "Bearer "+c.uploadToken)
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set(edgeProxyHeader, edgeMemberProxy)
	req.Header.Set("X-Real-IP", "198.51.100.10")
	req.Header.Set("X-Forwarded-For", "198.51.100.10")
	req.Header.Set(hdrClientVersion, f.version)
	req.Header.Set(hdrClientHash, f.binHash)
	req.Header.Set(hdrClientManifestHash, f.manifestHash)
	req.Header.Set(hdrClientManifestSig, f.manifestSig)

	tsSec := ts.Unix()
	bodyHash := bodySHA256Hex(body)
	key := deriveDeviceAttestKey(c.uploadToken, c.permit, f.binHash, f.manifestHash, c.sessionSalt)
	canonical := attestCanonicalString(method, path, tsSec, nonce, f.binHash, f.manifestHash, bodyHash)
	sigHex := hex.EncodeToString(computeAttestHMAC(key, canonical))

	req.Header.Set(hdrAttestVersion, attestProtocolVersion)
	req.Header.Set(hdrAttestTimestamp, strconv.FormatInt(tsSec, 10))
	if nonce != "" {
		req.Header.Set(hdrAttestNonce, nonce)
	}
	req.Header.Set(hdrAttestBodySHA256, bodyHash)
	req.Header.Set(hdrAttestSig, sigHex)
	for k, v := range extra {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	return req
}

func (f *attestTestFixture) doAttestWithRetry(c *attestedMemberClient, method, path string, body []byte, extra map[string]string) (*httptest.ResponseRecorder, int) {
	attempts := 0
	for range 2 {
		attempts++
		req := f.buildAttestRequest(c, method, path, body, f.now, nil, extra)
		c.nonce = "" // client consumes cached nonce on send, matching agy-family-usage takeChallenge
		rec := httptest.NewRecorder()
		f.manager.ServeHTTP(rec, req)
		c.captureHeaders(rec.Header())
		if rec.Code == http.StatusConflict {
			hdr := strings.ToLower(strings.TrimSpace(rec.Header().Get(hdrIntegrityResult)))
			if hdr == integrityChallengeExpired || hdr == integrityChallengeRequired {
				continue
			}
		}
		return rec, attempts
	}
	return nil, attempts
}

func (f *attestTestFixture) policyBody() []byte {
	okTrue := true
	raw, _ := json.Marshal(clientHello{
		Client:     "agy",
		Version:    f.version,
		State:      "sent",
		BinaryHash: f.binHash,
		ManifestOK: &okTrue,
	})
	return raw
}

func TestAttestV1EndToEndRollingChallenge(t *testing.T) {
	f := newAttestTestFixture(t)
	c := f.addAndRedeemMember(t, "alice@example.invalid", false)

	if !validHex(c.nonce, 64) {
		t.Fatalf("redeem did not issue 64-hex challenge nonce: %q", c.nonce)
	}
	if !validHex(c.sessionSalt, 64) {
		t.Fatalf("redeem did not issue 64-hex session salt: %q", c.sessionSalt)
	}
	if c.expiresAt != f.now.Add(defaultChallengeTTL).Unix() {
		t.Fatalf("redeem challenge expires = %d, want %d", c.expiresAt, f.now.Add(defaultChallengeTTL).Unix())
	}
	redeemNonce := c.nonce
	redeemSalt := c.sessionSalt

	// 1. /v1/policy using the nonce & salt from /v1/redeem (single round-trip, no 409).
	polRec, attempts := f.doAttestWithRetry(c, http.MethodPost, "/v1/policy", f.policyBody(), nil)
	if polRec.Code != http.StatusOK || attempts != 1 {
		t.Fatalf("/v1/policy got code=%d attempts=%d, want 200/1", polRec.Code, attempts)
	}
	var pol clientPolicy
	if err := decode(polRec.Body.Bytes(), &pol); err != nil {
		t.Fatalf("decode /v1/policy failed: %v", err)
	}
	if pol.Challenge == "" || pol.Challenge == redeemNonce {
		t.Fatalf("/v1/policy did not roll challenge: got %q, prev %q", pol.Challenge, redeemNonce)
	}
	if pol.Challenge != polRec.Header().Get(hdrChallenge) {
		t.Fatalf("/v1/policy JSON challenge %q != header %q", pol.Challenge, polRec.Header().Get(hdrChallenge))
	}
	if pol.ChallengeExpiresAt != f.now.Add(defaultChallengeTTL).Unix() {
		t.Fatalf("/v1/policy JSON challengeExpiresAt = %d, want %d", pol.ChallengeExpiresAt, f.now.Add(defaultChallengeTTL).Unix())
	}
	if pol.ChallengeKeySalt != redeemSalt || polRec.Header().Get(hdrChallengeSalt) != redeemSalt {
		t.Fatalf("/v1/policy session salt mismatch: json=%q hdr=%q want=%q", pol.ChallengeKeySalt, polRec.Header().Get(hdrChallengeSalt), redeemSalt)
	}

	// 2. /v1/check (permit) using empty body SHA-256 and rolling challenge from /v1/policy.
	const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if got := bodySHA256Hex(nil); got != emptySHA256 {
		t.Fatalf("bodySHA256Hex(nil) = %q, want %q", got, emptySHA256)
	}
	prevNonce := c.nonce
	chkRec, attempts := f.doAttestWithRetry(c, http.MethodPost, "/v1/check", nil, nil)
	if chkRec.Code != http.StatusOK || attempts != 1 {
		t.Fatalf("/v1/check got code=%d attempts=%d, want 200/1", chkRec.Code, attempts)
	}
	var gotPermit Permit
	if err := decode(chkRec.Body.Bytes(), &gotPermit); err != nil {
		t.Fatalf("strict decode /v1/check permit failed: %v", err)
	}
	if c.nonce == "" || c.nonce == prevNonce {
		t.Fatalf("/v1/check did not roll challenge header")
	}

	// 3. /v1/check (member report media type) using rolling challenge from previous /v1/check.
	prevNonce = c.nonce
	repRec, attempts := f.doAttestWithRetry(c, http.MethodPost, "/v1/check", nil, map[string]string{
		"Accept": "application/vnd.magpie.family-report+json",
	})
	if repRec.Code != http.StatusOK || attempts != 1 {
		t.Fatalf("/v1/check report got code=%d attempts=%d, want 200/1", repRec.Code, attempts)
	}
	if c.nonce == "" || c.nonce == prevNonce {
		t.Fatalf("/v1/check report did not roll challenge header")
	}

	// 4. /v1/usage using rolling challenge from /v1/check report.
	prevNonce = c.nonce
	snapBytes, _ := json.Marshal(makeIntegrityTestSnapshot(f.now, c.permit))
	useRec, attempts := f.doAttestWithRetry(c, http.MethodPost, "/v1/usage", snapBytes, nil)
	if useRec.Code != http.StatusNoContent || attempts != 1 {
		t.Fatalf("/v1/usage got code=%d attempts=%d, want 204/1", useRec.Code, attempts)
	}
	if c.nonce == "" || c.nonce == prevNonce {
		t.Fatalf("/v1/usage did not roll challenge header")
	}
}

func TestAttestV1ReplayAndCrossSlotBinding(t *testing.T) {
	f := newAttestTestFixture(t)
	aliceDev1 := f.addAndRedeemMember(t, "alice@example.invalid", false)
	aliceDev2 := f.addAndRedeemMember(t, "alice@example.invalid", true)
	bob := f.addAndRedeemMember(t, "bob@example.invalid", false)

	// 1. Replay of the same nonce returns 409 Conflict + challenge-expired + fresh challenge headers.
	reusedNonce := aliceDev1.nonce
	req1 := f.buildAttestRequest(aliceDev1, http.MethodPost, "/v1/policy", f.policyBody(), f.now, &reusedNonce, nil)
	rec1 := httptest.NewRecorder()
	f.manager.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first use of nonce got %d, want 200", rec1.Code)
	}

	req2 := f.buildAttestRequest(aliceDev1, http.MethodPost, "/v1/policy", f.policyBody(), f.now, &reusedNonce, nil)
	rec2 := httptest.NewRecorder()
	f.manager.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusConflict {
		t.Fatalf("replay of nonce got %d, want 409", rec2.Code)
	}
	if got := rec2.Header().Get(hdrIntegrityResult); got != integrityChallengeExpired {
		t.Fatalf("replay X-Magpie-Integrity = %q, want %q", got, integrityChallengeExpired)
	}
	if !validHex(rec2.Header().Get(hdrChallenge), 64) || rec2.Header().Get(hdrChallenge) == reusedNonce {
		t.Fatalf("replay did not issue fresh challenge header: %q", rec2.Header().Get(hdrChallenge))
	}
	if rec2.Header().Get(hdrChallengeExpires) == "" {
		t.Fatalf("replay missing %s header", hdrChallengeExpires)
	}

	// 2. Concurrent replay race: only 1 of 8 goroutines using the same nonce may succeed.
	raceNonce := rec2.Header().Get(hdrChallenge)
	var okCount, conflictCount atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := f.buildAttestRequest(aliceDev1, http.MethodPost, "/v1/check", nil, f.now, &raceNonce, nil)
			rec := httptest.NewRecorder()
			f.manager.ServeHTTP(rec, req)
			switch rec.Code {
			case http.StatusOK:
				okCount.Add(1)
			case http.StatusConflict:
				conflictCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if okCount.Load() != 1 || conflictCount.Load() != 7 {
		t.Fatalf("concurrent replay got ok=%d conflict=%d, want 1/7", okCount.Load(), conflictCount.Load())
	}

	// 3. Cross-device reuse (aliceDev2 using aliceDev1's fresh nonce) -> 403 rejected.
	aliceFreshNonce := rec1.Header().Get(hdrChallenge)
	if !validHex(aliceFreshNonce, 64) {
		t.Fatalf("missing fresh challenge from rec1")
	}
	crossDevReq := f.buildAttestRequest(aliceDev2, http.MethodPost, "/v1/check", nil, f.now, &aliceFreshNonce, nil)
	crossDevRec := httptest.NewRecorder()
	f.manager.ServeHTTP(crossDevRec, crossDevReq)
	if crossDevRec.Code != http.StatusForbidden || crossDevRec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("cross-device nonce reuse got %d/%q, want 403/rejected", crossDevRec.Code, crossDevRec.Header().Get(hdrIntegrityResult))
	}

	// 4. Cross-member reuse (bob using aliceDev1's nonce) -> 403 rejected.
	crossMemberReq := f.buildAttestRequest(bob, http.MethodPost, "/v1/check", nil, f.now, &aliceFreshNonce, nil)
	crossMemberRec := httptest.NewRecorder()
	f.manager.ServeHTTP(crossMemberRec, crossMemberReq)
	if crossMemberRec.Code != http.StatusForbidden || crossMemberRec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("cross-member nonce reuse got %d/%q, want 403/rejected", crossMemberRec.Code, crossMemberRec.Header().Get(hdrIntegrityResult))
	}

	// 5. Legitimate owner (aliceDev1) can still consume her own nonce after rejected cross-slot attempts.
	ownerReq := f.buildAttestRequest(aliceDev1, http.MethodPost, "/v1/check", nil, f.now, &aliceFreshNonce, nil)
	ownerRec := httptest.NewRecorder()
	f.manager.ServeHTTP(ownerRec, ownerReq)
	if ownerRec.Code != http.StatusOK {
		t.Fatalf("owner after cross-slot probe got %d, want 200", ownerRec.Code)
	}
}

func TestAttestV1TamperingRejected(t *testing.T) {
	f := newAttestTestFixture(t)
	c := f.addAndRedeemMember(t, "alice@example.invalid", false)

	// First complete /v1/policy so slot is verified.
	polRec, _ := f.doAttestWithRetry(c, http.MethodPost, "/v1/policy", f.policyBody(), nil)
	if polRec.Code != http.StatusOK {
		t.Fatalf("initial /v1/policy failed: %d", polRec.Code)
	}

	// 1. Modify raw /v1/usage body after signing -> 403 rejected.
	snapBytes, _ := json.Marshal(makeIntegrityTestSnapshot(f.now, c.permit))
	tamperedSnap := bytes.Replace(snapBytes, []byte(`"Gemini"`), []byte(`"Claude"`), 1)
	nonce1 := c.nonce
	req := f.buildAttestRequest(c, http.MethodPost, "/v1/usage", snapBytes, f.now, &nonce1, nil)
	// Replace body with tampered bytes while keeping original signature & body-sha256 headers.
	reqTampered := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/usage", bytes.NewReader(tamperedSnap))
	reqTampered.RemoteAddr = req.RemoteAddr
	reqTampered.Header = req.Header.Clone()
	rec := httptest.NewRecorder()
	f.manager.ServeHTTP(rec, reqTampered)
	if rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("tampered /v1/usage body got %d/%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}

	// 2. Modify raw /v1/policy body after signing -> 403 rejected.
	polRaw := f.policyBody()
	tamperedPol := bytes.Replace(polRaw, []byte(`"sent"`), []byte(`"waiting"`), 1)
	reqPol := f.buildAttestRequest(c, http.MethodPost, "/v1/policy", polRaw, f.now, &nonce1, nil)
	reqPolTampered := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/policy", bytes.NewReader(tamperedPol))
	reqPolTampered.RemoteAddr = reqPol.RemoteAddr
	reqPolTampered.Header = reqPol.Header.Clone()
	recPol := httptest.NewRecorder()
	f.manager.ServeHTTP(recPol, reqPolTampered)
	if recPol.Code != http.StatusForbidden || recPol.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("tampered /v1/policy body got %d/%q, want 403/rejected", recPol.Code, recPol.Header().Get(hdrIntegrityResult))
	}

	// 3. Tampered X-Magpie-Attest-Body-SHA256 header -> 403 rejected.
	recBadHash := httptest.NewRecorder()
	f.manager.ServeHTTP(recBadHash, f.buildAttestRequest(c, http.MethodPost, "/v1/check", nil, f.now, &nonce1, map[string]string{
		hdrAttestBodySHA256: strings.Repeat("0", 64),
	}))
	if recBadHash.Code != http.StatusForbidden || recBadHash.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("tampered body-sha256 got %d/%q, want 403/rejected", recBadHash.Code, recBadHash.Header().Get(hdrIntegrityResult))
	}

	// 4. Forged X-Magpie-Attest-Sig with valid nonce -> 403 rejected (and consumes nonce).
	recBadSig := httptest.NewRecorder()
	f.manager.ServeHTTP(recBadSig, f.buildAttestRequest(c, http.MethodPost, "/v1/check", nil, f.now, &nonce1, map[string]string{
		hdrAttestSig: strings.Repeat("f", 64),
	}))
	if recBadSig.Code != http.StatusForbidden || recBadSig.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("forged sig got %d/%q, want 403/rejected", recBadSig.Code, recBadSig.Header().Get(hdrIntegrityResult))
	}

	// 5. Unexpected X-Magpie-Attest-Version -> 403 rejected.
	recBadVer := httptest.NewRecorder()
	f.manager.ServeHTTP(recBadVer, f.buildAttestRequest(c, http.MethodPost, "/v1/check", nil, f.now, &nonce1, map[string]string{
		hdrAttestVersion: "v2",
	}))
	if recBadVer.Code != http.StatusForbidden || recBadVer.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("unexpected attest version got %d/%q, want 403/rejected", recBadVer.Code, recBadVer.Header().Get(hdrIntegrityResult))
	}
}

func TestAttestV1ChallengeRetryAndClockSkew(t *testing.T) {
	f := newAttestTestFixture(t)
	c := f.addAndRedeemMember(t, "alice@example.invalid", false)

	// 1. Missing nonce on /v1/policy -> 409 challenge-required -> automatic retry succeeds.
	c.nonce = ""
	emptyNonce := ""
	firstReq := f.buildAttestRequest(c, http.MethodPost, "/v1/policy", f.policyBody(), f.now, &emptyNonce, nil)
	firstRec := httptest.NewRecorder()
	f.manager.ServeHTTP(firstRec, firstReq)
	if firstRec.Code != http.StatusConflict || firstRec.Header().Get(hdrIntegrityResult) != integrityChallengeRequired {
		t.Fatalf("missing nonce got %d/%q, want 409/%q", firstRec.Code, firstRec.Header().Get(hdrIntegrityResult), integrityChallengeRequired)
	}
	if !validHex(firstRec.Header().Get(hdrChallenge), 64) {
		t.Fatalf("409 challenge-required missing fresh challenge header")
	}
	c.captureHeaders(firstRec.Header())
	retryRec, attempts := f.doAttestWithRetry(c, http.MethodPost, "/v1/policy", f.policyBody(), nil)
	if retryRec.Code != http.StatusOK || attempts != 1 {
		t.Fatalf("retry after challenge-required got %d attempts=%d, want 200/1", retryRec.Code, attempts)
	}

	// 2. Expired nonce (> 300s TTL) -> 409 challenge-expired -> automatic retry succeeds.
	f.now = f.now.Add(defaultChallengeTTL + time.Second)
	expRec, attempts := f.doAttestWithRetry(c, http.MethodPost, "/v1/check", nil, nil)
	if expRec.Code != http.StatusOK || attempts != 2 {
		t.Fatalf("expired nonce auto-retry got code=%d attempts=%d, want 200/2", expRec.Code, attempts)
	}

	// 3. Clock skew beyond 120s -> 409 challenge-expired + fresh challenge -> retry with synced clock succeeds.
	skewedTS := f.now.Add(180 * time.Second)
	skewNonce := c.nonce
	skewReq := f.buildAttestRequest(c, http.MethodPost, "/v1/check", nil, skewedTS, &skewNonce, nil)
	skewRec := httptest.NewRecorder()
	f.manager.ServeHTTP(skewRec, skewReq)
	if skewRec.Code != http.StatusConflict || skewRec.Header().Get(hdrIntegrityResult) != integrityChallengeExpired {
		t.Fatalf("clock skew > 120s got %d/%q, want 409/%q", skewRec.Code, skewRec.Header().Get(hdrIntegrityResult), integrityChallengeExpired)
	}
	c.captureHeaders(skewRec.Header())
	syncedRec, attempts := f.doAttestWithRetry(c, http.MethodPost, "/v1/check", nil, nil)
	if syncedRec.Code != http.StatusOK || attempts != 1 {
		t.Fatalf("retry after clock skew got code=%d attempts=%d, want 200/1", syncedRec.Code, attempts)
	}

	// 4. Server restart (in-memory challengeStore cleared) -> 409 challenge-expired with new salt -> retry succeeds.
	f.manager.challenges = newChallengeStore()
	f.manager.service.challenges = f.manager.challenges
	snapBytes, _ := json.Marshal(makeIntegrityTestSnapshot(f.now, c.permit))
	restartRec, attempts := f.doAttestWithRetry(c, http.MethodPost, "/v1/usage", snapBytes, nil)
	if restartRec.Code != http.StatusNoContent || attempts != 2 {
		t.Fatalf("server restart recovery got code=%d attempts=%d, want 204/2", restartRec.Code, attempts)
	}

	// Verify 409 challenge retries never marked the slot as tampered or incremented IntegrityRejectCount.
	records, unlock, err := f.manager.service.lockAccess()
	if err != nil {
		t.Fatal(err)
	}
	slot := records[personID("Family-Attest", "alice@example.invalid")].slots()[0]
	unlock()
	if slot.IntegrityStatus != integrityStatusVerified || slot.IntegrityRejectCount != 0 {
		t.Fatalf("slot integrity polluted by 409 retries: status=%q rejectCount=%d", slot.IntegrityStatus, slot.IntegrityRejectCount)
	}
}

func TestAttestV1LegacyAndBuiltinCompatibility(t *testing.T) {
	f := newAttestTestFixture(t)
	c := f.addAndRedeemMember(t, "legacy@example.invalid", false)

	// Legacy v0.4.20 client strict structs (no challenge fields in /v1/policy).
	type legacyClientPolicy struct {
		IntervalSeconds int            `json:"intervalSeconds"`
		UploadAllowed   bool           `json:"uploadAllowed"`
		Update          *updateRelease `json:"update,omitempty"`
	}

	// 1. Legacy v0.4.20 client calls /v1/policy without X-Magpie-Attest-Version.
	polReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/policy", bytes.NewReader(f.policyBody()))
	polReq.RemoteAddr = "127.0.0.1:50001"
	polReq.Header.Set("Authorization", "Bearer "+c.uploadToken)
	polReq.Header.Set("Content-Type", "application/json")
	polReq.Header.Set(edgeProxyHeader, edgeMemberProxy)
	polReq.Header.Set("X-Real-IP", "198.51.100.20")
	polReq.Header.Set("X-Forwarded-For", "198.51.100.20")
	polReq.Header.Set(hdrClientVersion, f.version)
	polReq.Header.Set(hdrClientHash, f.binHash)
	polReq.Header.Set(hdrClientManifestHash, f.manifestHash)
	polReq.Header.Set(hdrClientManifestSig, f.manifestSig)
	polRec := httptest.NewRecorder()
	f.manager.ServeHTTP(polRec, polReq)
	if polRec.Code != http.StatusOK {
		t.Fatalf("legacy /v1/policy got %d, want 200", polRec.Code)
	}
	var legacyPol legacyClientPolicy
	if err := decode(polRec.Body.Bytes(), &legacyPol); err != nil {
		t.Fatalf("legacy strict decode /v1/policy failed (unknown JSON fields leaked): %v (body=%s)", err, polRec.Body.String())
	}
	if !validHex(polRec.Header().Get(hdrChallenge), 64) {
		t.Fatalf("legacy /v1/policy should still receive challenge header")
	}

	// 2. Legacy /v1/check & /v1/usage without X-Magpie-Attest-Version succeed with strict decode.
	chkReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/check", nil)
	chkReq.RemoteAddr = "127.0.0.1:50001"
	chkReq.Header.Set("Authorization", "Bearer "+c.uploadToken)
	chkReq.Header.Set(edgeProxyHeader, edgeMemberProxy)
	chkReq.Header.Set("X-Real-IP", "198.51.100.20")
	chkReq.Header.Set("X-Forwarded-For", "198.51.100.20")
	chkReq.Header.Set(hdrClientVersion, f.version)
	chkReq.Header.Set(hdrClientHash, f.binHash)
	chkReq.Header.Set(hdrClientManifestHash, f.manifestHash)
	chkReq.Header.Set(hdrClientManifestSig, f.manifestSig)
	chkRec := httptest.NewRecorder()
	f.manager.ServeHTTP(chkRec, chkReq)
	if chkRec.Code != http.StatusOK {
		t.Fatalf("legacy /v1/check got %d, want 200", chkRec.Code)
	}
	var p Permit
	if err := decode(chkRec.Body.Bytes(), &p); err != nil {
		t.Fatalf("legacy strict decode /v1/check failed: %v", err)
	}

	snapBytes, _ := json.Marshal(makeIntegrityTestSnapshot(f.now, c.permit))
	useReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/usage", bytes.NewReader(snapBytes))
	useReq.RemoteAddr = "127.0.0.1:50001"
	useReq.Header.Set("Authorization", "Bearer "+c.uploadToken)
	useReq.Header.Set("Content-Type", "application/json")
	useReq.Header.Set(edgeProxyHeader, edgeMemberProxy)
	useReq.Header.Set("X-Real-IP", "198.51.100.20")
	useReq.Header.Set("X-Forwarded-For", "198.51.100.20")
	useReq.Header.Set(hdrClientVersion, f.version)
	useReq.Header.Set(hdrClientHash, f.binHash)
	useReq.Header.Set(hdrClientManifestHash, f.manifestHash)
	useReq.Header.Set(hdrClientManifestSig, f.manifestSig)
	useRec := httptest.NewRecorder()
	f.manager.ServeHTTP(useRec, useReq)
	if useRec.Code != http.StatusNoContent {
		t.Fatalf("legacy /v1/usage got %d, want 204", useRec.Code)
	}

	// 3. Built-in magpie-plus Client over direct loopback succeeds end-to-end.
	srv := httptest.NewServer(f.manager)
	defer srv.Close()
	builtin := Client{
		base:    srv.URL,
		upload:  c.uploadToken,
		binding: c.permit.binding(),
		permit:  c.permit,
	}
	ctx := context.Background()
	if mp, err := builtin.Policy(ctx, "magpie-plus", "0.1.5322", "sent"); err != nil || mp.IntervalSeconds < minSyncSeconds {
		t.Fatalf("built-in Client.Policy failed: mp=%+v err=%v", mp, err)
	}
	if _, err := builtin.Check(ctx, "legacy@example.invalid", f.now); err != nil {
		t.Fatalf("built-in Client.Check failed: %v", err)
	}
	if err := builtin.Upload(ctx, makeIntegrityTestSnapshot(f.now, c.permit)); err != nil {
		t.Fatalf("built-in Client.Upload failed: %v", err)
	}
}

func TestChallengeStoreTTLCapAndCapacity(t *testing.T) {
	cs := newChallengeStore()
	cs.ttl = 10 * time.Minute // exceeds 300s cap
	cs.maxEntries = 4
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	first := cs.issue("acc1", "dev1", now, true)
	if !validHex(first.nonce, 64) || !validHex(first.sessionSalt, 64) {
		t.Fatalf("invalid issued challenge: %+v", first)
	}
	if first.expiresAt.Sub(now) > maxChallengeTTL {
		t.Fatalf("TTL not capped at 300s: got %v", first.expiresAt.Sub(now))
	}

	// Fill beyond capacity and verify old entries are evicted cleanly.
	for i := 1; i <= 6; i++ {
		cs.issue("acc1", "dev1", now.Add(time.Duration(i)*time.Second), false)
	}
	cs.mu.Lock()
	count := len(cs.entries)
	cs.mu.Unlock()
	if count > cs.maxEntries {
		t.Fatalf("challengeStore exceeded maxEntries: got %d, max %d", count, cs.maxEntries)
	}

	// Verify HMAC formula matches agy-family-usage reference test vector.
	token := strings.Repeat("ab", 32)
	p := Permit{Salt: "salt-1", Code: "code-1"}
	key := deriveDeviceAttestKey(token, p, "ABCD", "release:100", "sess-salt")
	rawTok, _ := hex.DecodeString(token)
	refMac := hmac.New(sha256.New, rawTok)
	refMac.Write([]byte("agy-family-usage/device-session-key/v1\nsalt-1\ncode-1\nabcd\nrelease:100\nsess-salt\n"))
	if !hmac.Equal(key, refMac.Sum(nil)) {
		t.Fatalf("deriveDeviceAttestKey does not match protocol reference vector")
	}
}

func TestAttestV1StatelessSaltBeyond2048Slots(t *testing.T) {
	f := newAttestTestFixture(t)
	alice := f.addAndRedeemMember(t, "alice@example.invalid", false)

	// Complete initial /v1/policy so alice's slot is verified.
	polRec, attempts := f.doAttestWithRetry(alice, http.MethodPost, "/v1/policy", f.policyBody(), nil)
	if polRec.Code != http.StatusOK || attempts != 1 {
		t.Fatalf("initial /v1/policy got code=%d attempts=%d, want 200/1", polRec.Code, attempts)
	}
	initialSalt := alice.sessionSalt
	if !validHex(initialSalt, 64) {
		t.Fatalf("initial sessionSalt invalid: %q", initialSalt)
	}

	// Simulate 3000 distinct (accessID, deviceID) slots triggering challenge issuance
	// (exceeding the old defaultMaxSessionSalts=2048 cap).
	otherStore := newChallengeStore()
	seenSalts := make(map[string]struct{}, 3000)
	for i := range 3000 {
		accID := "acc-stress-" + strconv.Itoa(i)
		devID := "dev-stress-" + strconv.Itoa(i)
		issuedFalse := f.manager.service.issueChallenge(accID, devID, f.now, false)
		if !validHex(issuedFalse.sessionSalt, 64) {
			t.Fatalf("slot %d ensureSalt=false returned invalid salt %q", i, issuedFalse.sessionSalt)
		}
		if i < 16 {
			// Spot-check determinism across ensureSalt=true/false and distinctness across store restarts.
			issuedTrue := f.manager.service.issueChallenge(accID, devID, f.now, true)
			if issuedTrue.sessionSalt != issuedFalse.sessionSalt {
				t.Fatalf("slot %d salt not deterministic: %q != %q", i, issuedTrue.sessionSalt, issuedFalse.sessionSalt)
			}
			if otherSalt := otherStore.deriveSessionSalt(accID, devID); otherSalt == issuedFalse.sessionSalt {
				t.Fatalf("slot %d salt collided across independent challengeStore instances", i)
			}
		}
		seenSalts[issuedFalse.sessionSalt] = struct{}{}
	}
	if len(seenSalts) != 3000 {
		t.Fatalf("expected 3000 distinct derived salts, got %d", len(seenSalts))
	}

	// Earliest registered active device (alice) continues /v1/check (permit & report) and /v1/usage
	// without any salt eviction, 403 tampered, or IntegrityRejectCount increment.
	chkPermitRec, attempts := f.doAttestWithRetry(alice, http.MethodPost, "/v1/check", nil, nil)
	if chkPermitRec.Code != http.StatusOK || attempts != 1 {
		t.Fatalf("/v1/check permit after 3000 slots got code=%d attempts=%d, want 200/1", chkPermitRec.Code, attempts)
	}
	if gotSalt := chkPermitRec.Header().Get(hdrChallengeSalt); gotSalt != initialSalt {
		t.Fatalf("/v1/check permit salt = %q, want %q", gotSalt, initialSalt)
	}

	chkReportRec, attempts := f.doAttestWithRetry(alice, http.MethodPost, "/v1/check", nil, map[string]string{
		"Accept": "application/vnd.magpie.family-report+json",
	})
	if chkReportRec.Code != http.StatusOK || attempts != 1 {
		t.Fatalf("/v1/check report after 3000 slots got code=%d attempts=%d, want 200/1", chkReportRec.Code, attempts)
	}
	if gotSalt := chkReportRec.Header().Get(hdrChallengeSalt); gotSalt != initialSalt {
		t.Fatalf("/v1/check report salt = %q, want %q", gotSalt, initialSalt)
	}

	snapBytes, _ := json.Marshal(makeIntegrityTestSnapshot(f.now, alice.permit))
	useRec, attempts := f.doAttestWithRetry(alice, http.MethodPost, "/v1/usage", snapBytes, nil)
	if useRec.Code != http.StatusNoContent || attempts != 1 {
		t.Fatalf("/v1/usage after 3000 slots got code=%d attempts=%d, want 204/1", useRec.Code, attempts)
	}
	if gotSalt := useRec.Header().Get(hdrChallengeSalt); gotSalt != initialSalt {
		t.Fatalf("/v1/usage salt = %q, want %q", gotSalt, initialSalt)
	}

	records, unlock, err := f.manager.service.lockAccess()
	if err != nil {
		t.Fatal(err)
	}
	slot := records[personID("Family-Attest", "alice@example.invalid")].slots()[0]
	unlock()
	if slot.IntegrityStatus != integrityStatusVerified || slot.IntegrityRejectCount != 0 {
		t.Fatalf("alice slot integrity polluted after 3000 slots: status=%q rejectCount=%d", slot.IntegrityStatus, slot.IntegrityRejectCount)
	}
}

func TestAttestV1RenewalHeadersIncludeConsistentSalt(t *testing.T) {
	f := newAttestTestFixture(t)
	c := f.addAndRedeemMember(t, "renew@example.invalid", false)

	polRec, attempts := f.doAttestWithRetry(c, http.MethodPost, "/v1/policy", f.policyBody(), nil)
	if polRec.Code != http.StatusOK || attempts != 1 {
		t.Fatalf("/v1/policy got code=%d attempts=%d, want 200/1", polRec.Code, attempts)
	}
	expectedSalt := c.sessionSalt
	if !validHex(expectedSalt, 64) {
		t.Fatalf("expected 64-hex salt, got %q", expectedSalt)
	}

	snapBytes, _ := json.Marshal(makeIntegrityTestSnapshot(f.now, c.permit))
	steps := []struct {
		name     string
		path     string
		body     []byte
		extra    map[string]string
		wantCode int
	}{
		{name: "check-permit-1", path: "/v1/check", wantCode: http.StatusOK},
		{name: "check-report-1", path: "/v1/check", extra: map[string]string{"Accept": "application/vnd.magpie.family-report+json"}, wantCode: http.StatusOK},
		{name: "usage-1", path: "/v1/usage", body: snapBytes, wantCode: http.StatusNoContent},
		{name: "check-permit-2", path: "/v1/check", wantCode: http.StatusOK},
		{name: "usage-2", path: "/v1/usage", body: snapBytes, wantCode: http.StatusNoContent},
	}
	for _, step := range steps {
		prevNonce := c.nonce
		rec, tries := f.doAttestWithRetry(c, http.MethodPost, step.path, step.body, step.extra)
		if rec.Code != step.wantCode || tries != 1 {
			t.Fatalf("%s got code=%d attempts=%d, want %d/1", step.name, rec.Code, tries, step.wantCode)
		}
		if gotNonce := rec.Header().Get(hdrChallenge); !validHex(gotNonce, 64) || gotNonce == prevNonce {
			t.Fatalf("%s did not roll challenge header: got=%q prev=%q", step.name, gotNonce, prevNonce)
		}
		if gotSalt := rec.Header().Get(hdrChallengeSalt); gotSalt != expectedSalt {
			t.Fatalf("%s %s = %q, want %q", step.name, hdrChallengeSalt, gotSalt, expectedSalt)
		}
	}

	// Simulate process restart (new challengeStore with fresh random saltSecret).
	f.manager.challenges = newChallengeStore()
	f.manager.service.challenges = f.manager.challenges
	restartRec, tries := f.doAttestWithRetry(c, http.MethodPost, "/v1/usage", snapBytes, nil)
	if restartRec.Code != http.StatusNoContent || tries != 2 {
		t.Fatalf("post-restart /v1/usage got code=%d attempts=%d, want 204/2", restartRec.Code, tries)
	}
	if !validHex(c.sessionSalt, 64) || c.sessionSalt == expectedSalt {
		t.Fatalf("post-restart salt did not rotate to a fresh 64-hex value: old=%q new=%q", expectedSalt, c.sessionSalt)
	}
}

func TestAttestV1EmptySessionSaltReturns409WithoutTampering(t *testing.T) {
	f := newAttestTestFixture(t)
	c := f.addAndRedeemMember(t, "emptysalt@example.invalid", false)

	polRec, attempts := f.doAttestWithRetry(c, http.MethodPost, "/v1/policy", f.policyBody(), nil)
	if polRec.Code != http.StatusOK || attempts != 1 {
		t.Fatalf("initial /v1/policy got code=%d attempts=%d, want 200/1", polRec.Code, attempts)
	}
	accessID := personID("Family-Attest", "emptysalt@example.invalid")
	initRecords, initUnlock, err := f.manager.service.lockAccess()
	if err != nil {
		t.Fatal(err)
	}
	deviceID := initRecords[accessID].slots()[0].DeviceID
	initUnlock()

	// 1. Inject an unconsumed challengeEntry with empty sessionSalt and verify /v1/check returns 409 + valid new salt.
	injectedNonce1 := randomChallengeHex()
	f.manager.challenges.mu.Lock()
	f.manager.challenges.entries[injectedNonce1] = &challengeEntry{
		accessID:    accessID,
		deviceID:    normalizeChallengeDeviceID(deviceID),
		sessionSalt: "",
		expiresAt:   f.now.Add(defaultChallengeTTL),
		used:        false,
	}
	f.manager.challenges.mu.Unlock()

	req1 := f.buildAttestRequest(c, http.MethodPost, "/v1/check", nil, f.now, &injectedNonce1, nil)
	rec1 := httptest.NewRecorder()
	f.manager.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusConflict {
		t.Fatalf("empty-salt challenge got HTTP %d, want 409", rec1.Code)
	}
	if got := rec1.Header().Get(hdrIntegrityResult); got != integrityChallengeExpired {
		t.Fatalf("empty-salt X-Magpie-Integrity = %q, want %q", got, integrityChallengeExpired)
	}
	if gotChallenge := rec1.Header().Get(hdrChallenge); !validHex(gotChallenge, 64) || gotChallenge == injectedNonce1 {
		t.Fatalf("empty-salt 409 missing fresh challenge header: %q", gotChallenge)
	}
	if gotSalt := rec1.Header().Get(hdrChallengeSalt); !validHex(gotSalt, 64) {
		t.Fatalf("empty-salt 409 missing valid %s header: %q", hdrChallengeSalt, gotSalt)
	}

	// Retrying with the newly issued challenge + salt succeeds cleanly.
	c.captureHeaders(rec1.Header())
	retryRec, attempts := f.doAttestWithRetry(c, http.MethodPost, "/v1/check", nil, nil)
	if retryRec.Code != http.StatusOK || attempts != 1 {
		t.Fatalf("retry after empty-salt 409 got code=%d attempts=%d, want 200/1", retryRec.Code, attempts)
	}

	// 2. Inject another empty-salt entry and verify automatic retry on /v1/usage succeeds in 2 attempts.
	injectedNonce2 := randomChallengeHex()
	f.manager.challenges.mu.Lock()
	f.manager.challenges.entries[injectedNonce2] = &challengeEntry{
		accessID:    accessID,
		deviceID:    normalizeChallengeDeviceID(deviceID),
		sessionSalt: "   ",
		expiresAt:   f.now.Add(defaultChallengeTTL),
		used:        false,
	}
	f.manager.challenges.mu.Unlock()

	c.nonce = injectedNonce2
	snapBytes, _ := json.Marshal(makeIntegrityTestSnapshot(f.now, c.permit))
	useRec, attempts := f.doAttestWithRetry(c, http.MethodPost, "/v1/usage", snapBytes, nil)
	if useRec.Code != http.StatusNoContent || attempts != 2 {
		t.Fatalf("auto-retry on empty-salt /v1/usage got code=%d attempts=%d, want 204/2", useRec.Code, attempts)
	}

	// Confirm the device slot was never marked tampered or had IntegrityRejectCount incremented.
	records, unlock, err := f.manager.service.lockAccess()
	if err != nil {
		t.Fatal(err)
	}
	slot := records[accessID].slots()[0]
	unlock()
	if slot.IntegrityStatus != integrityStatusVerified || slot.IntegrityRejectCount != 0 {
		t.Fatalf("slot integrity polluted by empty-salt 409: status=%q rejectCount=%d", slot.IntegrityStatus, slot.IntegrityRejectCount)
	}
}

type errBodyReader struct {
	prefix []byte
	err    error
}

func (r *errBodyReader) Read(p []byte) (int, error) {
	if len(r.prefix) > 0 {
		n := copy(p, r.prefix)
		r.prefix = r.prefix[n:]
		return n, nil
	}
	return 0, r.err
}

func TestAttestV1UsageUploadErrorsBeforeIntegrity(t *testing.T) {
	f := newAttestTestFixture(t)
	c := f.addAndRedeemMember(t, "oversized@example.invalid", false)

	// Complete initial /v1/policy handshake so the slot is verified and active.
	polRec, attempts := f.doAttestWithRetry(c, http.MethodPost, "/v1/policy", f.policyBody(), nil)
	if polRec.Code != http.StatusOK || attempts != 1 {
		t.Fatalf("/v1/policy got code=%d attempts=%d, want 200/1", polRec.Code, attempts)
	}

	assertSlotUntampered := func(label string) {
		t.Helper()
		records, unlock, err := f.manager.service.lockAccess()
		if err != nil {
			t.Fatal(err)
		}
		slot := records[personID("Family-Attest", "oversized@example.invalid")].slots()[0]
		unlock()
		if slot.IntegrityStatus == integrityStatusTampered || slot.IntegrityStatus != integrityStatusVerified {
			t.Fatalf("%s: slot IntegrityStatus = %q, want %q (not tampered)", label, slot.IntegrityStatus, integrityStatusVerified)
		}
		if slot.IntegrityRejectCount != 0 {
			t.Fatalf("%s: slot IntegrityRejectCount = %d, want 0", label, slot.IntegrityRejectCount)
		}
	}

	oversizedBody := bytes.Repeat([]byte("a"), 256<<10+1)

	// 1. Explicit Content-Length > 256 KiB returns 413 without triggering integrity rejection.
	reqLen := f.buildAttestRequest(c, http.MethodPost, "/v1/usage", oversizedBody, f.now, nil, nil)
	if reqLen.ContentLength != int64(len(oversizedBody)) {
		t.Fatalf("expected explicit ContentLength %d, got %d", len(oversizedBody), reqLen.ContentLength)
	}
	recLen := httptest.NewRecorder()
	f.manager.ServeHTTP(recLen, reqLen)
	if recLen.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("explicit oversized /v1/usage got %d, want 413", recLen.Code)
	}
	if recLen.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("explicit oversized /v1/usage missing Cache-Control: no-store, got %q", recLen.Header().Get("Cache-Control"))
	}
	if got := recLen.Header().Get(hdrIntegrityResult); got != "" {
		t.Fatalf("explicit oversized /v1/usage unexpectedly set %s=%q", hdrIntegrityResult, got)
	}
	assertSlotUntampered("explicit Content-Length oversized")

	// 2. Chunked (unknown Content-Length == -1) body > 256 KiB triggers *http.MaxBytesError and returns 413.
	reqChunked := f.buildAttestRequest(c, http.MethodPost, "/v1/usage", oversizedBody, f.now, nil, nil)
	reqChunked.Body = io.NopCloser(struct{ io.Reader }{bytes.NewReader(oversizedBody)})
	reqChunked.ContentLength = -1
	recChunked := httptest.NewRecorder()
	f.manager.ServeHTTP(recChunked, reqChunked)
	if recChunked.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("chunked oversized /v1/usage got %d, want 413", recChunked.Code)
	}
	if recChunked.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("chunked oversized /v1/usage missing Cache-Control: no-store, got %q", recChunked.Header().Get("Cache-Control"))
	}
	if got := recChunked.Header().Get(hdrIntegrityResult); got != "" {
		t.Fatalf("chunked oversized /v1/usage unexpectedly set %s=%q", hdrIntegrityResult, got)
	}
	assertSlotUntampered("chunked oversized")

	// 3. Request body I/O read failure returns 400 without polluting device integrity state.
	validSnapBytes, err := json.Marshal(makeIntegrityTestSnapshot(f.now, c.permit))
	if err != nil {
		t.Fatal(err)
	}
	reqIO := f.buildAttestRequest(c, http.MethodPost, "/v1/usage", validSnapBytes, f.now, nil, nil)
	reqIO.Body = io.NopCloser(&errBodyReader{prefix: []byte(`{"basis":`), err: errors.New("connection reset by peer")})
	reqIO.ContentLength = -1
	recIO := httptest.NewRecorder()
	f.manager.ServeHTTP(recIO, reqIO)
	if recIO.Code != http.StatusBadRequest {
		t.Fatalf("I/O error /v1/usage got %d, want 400", recIO.Code)
	}
	if recIO.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("I/O error /v1/usage missing Cache-Control: no-store, got %q", recIO.Header().Get("Cache-Control"))
	}
	if got := recIO.Header().Get(hdrIntegrityResult); got != "" {
		t.Fatalf("I/O error /v1/usage unexpectedly set %s=%q", hdrIntegrityResult, got)
	}
	assertSlotUntampered("I/O error")

	// 4. Subsequent normal attested /v1/usage upload still succeeds with 204.
	okRec, okAttempts := f.doAttestWithRetry(c, http.MethodPost, "/v1/usage", validSnapBytes, nil)
	if okRec.Code != http.StatusNoContent || okAttempts != 1 {
		t.Fatalf("subsequent normal /v1/usage got code=%d attempts=%d, want 204/1", okRec.Code, okAttempts)
	}
	assertSlotUntampered("subsequent normal upload")

	// 5. Unauthenticated oversized /v1/usage still returns 401 before upload status.
	for _, tc := range []struct {
		name string
		auth string
	}{
		{name: "missing auth", auth: ""},
		{name: "unknown 64-hex token", auth: "Bearer " + temporaryToken()},
	} {
		reqUnauth := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/usage", bytes.NewReader(oversizedBody))
		reqUnauth.RemoteAddr = "127.0.0.1:50001"
		reqUnauth.Header.Set(edgeProxyHeader, edgeMemberProxy)
		reqUnauth.Header.Set("X-Real-IP", "198.51.100.30")
		reqUnauth.Header.Set("X-Forwarded-For", "198.51.100.30")
		if tc.auth != "" {
			reqUnauth.Header.Set("Authorization", tc.auth)
		}
		recUnauth := httptest.NewRecorder()
		f.manager.ServeHTTP(recUnauth, reqUnauth)
		if recUnauth.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated oversized /v1/usage (%s) got %d, want 401", tc.name, recUnauth.Code)
		}
		if recUnauth.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unauthenticated oversized /v1/usage (%s) missing Cache-Control: no-store", tc.name)
		}
	}
}

func TestChallengeStorePerSlotQuotaIsolatesOtherDevices(t *testing.T) {
	cs := newChallengeStore()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	// Pre-issue active nonces for two normal devices.
	victim1 := cs.issue("acc-normal-1", "dev-1", now, true)
	victim2 := cs.issue("acc-normal-2", "dev-2", now.Add(time.Second), true)

	// Single abusive (accessID, deviceID) issues 5000 challenges rapidly.
	var lastAbuser issuedChallenge
	for i := range 5000 {
		lastAbuser = cs.issue("acc-abuser", "dev-spam", now.Add(time.Duration(i+2)*time.Millisecond), false)
	}

	cs.mu.Lock()
	abuserCount := 0
	totalCount := len(cs.entries)
	for _, entry := range cs.entries {
		if entry.accessID == "acc-abuser" && entry.deviceID == "dev-spam" {
			abuserCount++
		}
	}
	cs.mu.Unlock()

	if abuserCount != defaultMaxChallengesPerSlot {
		t.Fatalf("abuser slot count = %d, want %d", abuserCount, defaultMaxChallengesPerSlot)
	}
	if totalCount != defaultMaxChallengesPerSlot+2 {
		t.Fatalf("total challengeStore entries = %d, want %d", totalCount, defaultMaxChallengesPerSlot+2)
	}

	// Both normal devices' pre-issued active nonces must still consume cleanly.
	if res, salt := cs.consume(victim1.nonce, "acc-normal-1", "dev-1", now.Add(10*time.Second)); res != challengeConsumeOK || salt != victim1.sessionSalt {
		t.Fatalf("normal device 1 consume got (%v, %q), want (OK, %q)", res, salt, victim1.sessionSalt)
	}
	if res, salt := cs.consume(victim2.nonce, "acc-normal-2", "dev-2", now.Add(10*time.Second)); res != challengeConsumeOK || salt != victim2.sessionSalt {
		t.Fatalf("normal device 2 consume got (%v, %q), want (OK, %q)", res, salt, victim2.sessionSalt)
	}
	// The abuser's most recent nonce is still valid.
	if res, _ := cs.consume(lastAbuser.nonce, "acc-abuser", "dev-spam", now.Add(10*time.Second)); res != challengeConsumeOK {
		t.Fatalf("abuser latest nonce consume got %v, want OK", res)
	}
}

func TestChallengeStoreGlobalEvictionTargetsHeaviestSlotsFirst(t *testing.T) {
	cs := newChallengeStore()
	cs.maxEntries = 10
	cs.maxPerSlot = 4
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	// Two normal devices each hold 1 active nonce with the EARLIEST expiresAt.
	normal1 := cs.issue("acc-normal-1", "dev-1", now, true)
	normal2 := cs.issue("acc-normal-2", "dev-2", now.Add(time.Second), true)

	// Multi-device abusive member fills remaining 8 global slots across 2 devices (4 each)
	// with later expiresAt timestamps.
	for i := range 4 {
		cs.issue("acc-abuser", "dev-a", now.Add(time.Duration(10+i)*time.Second), false)
	}
	for i := range 4 {
		cs.issue("acc-abuser", "dev-b", now.Add(time.Duration(20+i)*time.Second), false)
	}

	// Now issue 4 more challenges from new devices, forcing global eviction multiple times.
	for i := range 4 {
		cs.issue("acc-extra", "dev-extra-"+strconv.Itoa(i), now.Add(time.Duration(30+i)*time.Second), false)
	}

	cs.mu.Lock()
	total := len(cs.entries)
	cs.mu.Unlock()
	if total > cs.maxEntries {
		t.Fatalf("challengeStore exceeded maxEntries: got %d, max %d", total, cs.maxEntries)
	}

	// Single-nonce normal devices MUST NOT have been evicted even though they had the earliest expiresAt.
	if res, salt := cs.consume(normal1.nonce, "acc-normal-1", "dev-1", now.Add(40*time.Second)); res != challengeConsumeOK || salt != normal1.sessionSalt {
		t.Fatalf("normal1 evicted under global pressure: res=%v salt=%q", res, salt)
	}
	if res, salt := cs.consume(normal2.nonce, "acc-normal-2", "dev-2", now.Add(40*time.Second)); res != challengeConsumeOK || salt != normal2.sessionSalt {
		t.Fatalf("normal2 evicted under global pressure: res=%v salt=%q", res, salt)
	}
}
