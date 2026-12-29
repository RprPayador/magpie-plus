package family

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func readSlotsFromDisk(t *testing.T, dir string) []deviceAccess {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "access.json"))
	if err != nil {
		t.Fatalf("read access.json: %v", err)
	}
	var records map[string]authorization
	if err := json.Unmarshal(raw, &records); err != nil {
		t.Fatalf("unmarshal access.json: %v", err)
	}
	var out []deviceAccess
	for _, rec := range records {
		out = append(out, rec.slots()...)
	}
	return out
}

func findSlotByToken(t *testing.T, dir, uploadToken string) deviceAccess {
	t.Helper()
	wantHash := digest(uploadToken)
	for _, slot := range readSlotsFromDisk(t, dir) {
		if slot.Upload == wantHash {
			return slot
		}
	}
	t.Fatalf("slot not found in access.json for upload token")
	return deviceAccess{}
}

func TestAttestV1RatchetPersistsAndBlocksStrippedHeaders(t *testing.T) {
	t.Run("policy handshake persists ratchet across restart and blocks stripped headers on all routes", func(t *testing.T) {
		f := newAttestTestFixture(t)
		dir := f.manager.dir
		c := f.addAndRedeemMember(t, "ratchet@example.invalid", false)

		// 1. A 409 challenge-required retry must NOT set the ratchet.
		emptyNonce := ""
		req409 := f.buildAttestRequest(c, http.MethodPost, "/v1/policy", f.policyBody(), f.now, &emptyNonce, nil)
		rec409 := httptest.NewRecorder()
		f.manager.ServeHTTP(rec409, req409)
		if rec409.Code != http.StatusConflict || rec409.Header().Get(hdrIntegrityResult) != integrityChallengeRequired {
			t.Fatalf("missing-nonce /v1/policy got %d/%q, want 409/challenge-required", rec409.Code, rec409.Header().Get(hdrIntegrityResult))
		}
		if slot := findSlotByToken(t, dir, c.uploadToken); slot.IntegrityAttestVersion != "" {
			t.Fatalf("409 challenge-required must not set ratchet, got %q", slot.IntegrityAttestVersion)
		}
		c.captureHeaders(rec409.Header())

		// 2. A tampered attest-v1 signature must NOT set the ratchet.
		badSigReq := f.buildAttestRequest(c, http.MethodPost, "/v1/policy", f.policyBody(), f.now, nil, map[string]string{
			hdrAttestSig: strings.Repeat("0", 64),
		})
		badSigRec := httptest.NewRecorder()
		f.manager.ServeHTTP(badSigRec, badSigReq)
		if badSigRec.Code != http.StatusForbidden || badSigRec.Header().Get(hdrIntegrityResult) != "rejected" {
			t.Fatalf("bad-sig /v1/policy got %d/%q, want 403/rejected", badSigRec.Code, badSigRec.Header().Get(hdrIntegrityResult))
		}
		if slot := findSlotByToken(t, dir, c.uploadToken); slot.IntegrityAttestVersion != "" {
			t.Fatalf("failed attest-v1 must not set ratchet, got %q", slot.IntegrityAttestVersion)
		}

		// 3. Complete valid attest-v1 handshake on /v1/policy (409 consumed-nonce retry -> 200).
		polRec, _ := f.doAttestWithRetry(c, http.MethodPost, "/v1/policy", f.policyBody(), nil)
		if polRec.Code != http.StatusOK {
			t.Fatalf("valid attest-v1 /v1/policy got %d, want 200", polRec.Code)
		}
		slot := findSlotByToken(t, dir, c.uploadToken)
		if slot.IntegrityAttestVersion != attestProtocolVersion {
			t.Fatalf("slot IntegrityAttestVersion = %q, want %q", slot.IntegrityAttestVersion, attestProtocolVersion)
		}
		if slot.IntegrityStatus != integrityStatusVerified {
			t.Fatalf("slot IntegrityStatus = %q, want verified", slot.IntegrityStatus)
		}

		// 4. Simulate server restart by creating a new Managed instance on the same directory.
		restarted, err := NewManaged(dir)
		if err != nil {
			t.Fatalf("NewManaged restart failed: %v", err)
		}
		restarted.SetReleasePublicKey(hex.EncodeToString(f.pub))
		restarted.SetNow(func() time.Time { return f.now })
		f.manager = restarted

		// 5. Strip ALL 5 X-Magpie-Attest-* headers on /v1/policy, /v1/check, and /v1/usage.
		// All three must return 403 + X-Magpie-Integrity: rejected and increment IntegrityRejectCount.
		stripHeaders := func(req *http.Request) {
			req.Header.Del(hdrAttestVersion)
			req.Header.Del(hdrAttestTimestamp)
			req.Header.Del(hdrAttestNonce)
			req.Header.Del(hdrAttestBodySHA256)
			req.Header.Del(hdrAttestSig)
		}
		initialRejects := findSlotByToken(t, dir, c.uploadToken).IntegrityRejectCount

		// 5a. /v1/policy with stripped attest headers
		reqPol := f.buildAttestRequest(c, http.MethodPost, "/v1/policy", f.policyBody(), f.now, nil, nil)
		stripHeaders(reqPol)
		recPol := httptest.NewRecorder()
		f.manager.ServeHTTP(recPol, reqPol)
		if recPol.Code != http.StatusForbidden || recPol.Header().Get(hdrIntegrityResult) != "rejected" {
			t.Fatalf("stripped /v1/policy got %d/%q, want 403/rejected", recPol.Code, recPol.Header().Get(hdrIntegrityResult))
		}

		// 5b. /v1/check with stripped attest headers
		reqChk := f.buildAttestRequest(c, http.MethodPost, "/v1/check", nil, f.now, nil, nil)
		stripHeaders(reqChk)
		recChk := httptest.NewRecorder()
		f.manager.ServeHTTP(recChk, reqChk)
		if recChk.Code != http.StatusForbidden || recChk.Header().Get(hdrIntegrityResult) != "rejected" {
			t.Fatalf("stripped /v1/check got %d/%q, want 403/rejected", recChk.Code, recChk.Header().Get(hdrIntegrityResult))
		}

		// 5c. /v1/usage with stripped attest headers
		snapRaw, _ := json.Marshal(makeIntegrityTestSnapshot(f.now, c.permit))
		reqUsg := f.buildAttestRequest(c, http.MethodPost, "/v1/usage", snapRaw, f.now, nil, nil)
		stripHeaders(reqUsg)
		recUsg := httptest.NewRecorder()
		f.manager.ServeHTTP(recUsg, reqUsg)
		if recUsg.Code != http.StatusForbidden || recUsg.Header().Get(hdrIntegrityResult) != "rejected" {
			t.Fatalf("stripped /v1/usage got %d/%q, want 403/rejected", recUsg.Code, recUsg.Header().Get(hdrIntegrityResult))
		}

		// Verify slot state: tampered, reject count += 3, ratchet preserved.
		afterStrip := findSlotByToken(t, dir, c.uploadToken)
		if afterStrip.IntegrityStatus != integrityStatusTampered {
			t.Fatalf("after stripped requests IntegrityStatus = %q, want tampered", afterStrip.IntegrityStatus)
		}
		if afterStrip.IntegrityRejectCount != initialRejects+3 {
			t.Fatalf("after stripped requests IntegrityRejectCount = %d, want %d", afterStrip.IntegrityRejectCount, initialRejects+3)
		}
		if afterStrip.IntegrityAttestVersion != attestProtocolVersion {
			t.Fatalf("ratchet must not be cleared on tamper, got %q", afterStrip.IntegrityAttestVersion)
		}

		// 5d. Non-loopback magpie-plus spoofing on ratcheted slot is also rejected.
		spoofBody, _ := json.Marshal(clientHello{Client: "magpie-plus", Version: "0.2.1", State: "sent"})
		reqSpoof := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/policy", bytes.NewReader(spoofBody))
		reqSpoof.RemoteAddr = "127.0.0.1:50001"
		reqSpoof.Header.Set("Authorization", "Bearer "+c.uploadToken)
		reqSpoof.Header.Set("Content-Type", "application/json")
		reqSpoof.Header.Set(edgeProxyHeader, edgeMemberProxy)
		reqSpoof.Header.Set("X-Real-IP", "198.51.100.10")
		reqSpoof.Header.Set("X-Forwarded-For", "198.51.100.10")
		recSpoof := httptest.NewRecorder()
		f.manager.ServeHTTP(recSpoof, reqSpoof)
		if recSpoof.Code != http.StatusForbidden || recSpoof.Header().Get(hdrIntegrityResult) != "rejected" {
			t.Fatalf("spoofed magpie-plus on ratcheted slot got %d/%q, want 403/rejected", recSpoof.Code, recSpoof.Header().Get(hdrIntegrityResult))
		}

		// 6. A valid attest-v1 request recovers IntegrityStatus to verified while keeping ratchet.
		recRecover, _ := f.doAttestWithRetry(c, http.MethodPost, "/v1/usage", snapRaw, nil)
		if recRecover.Code != http.StatusNoContent {
			t.Fatalf("valid attest-v1 /v1/usage recovery got %d, want 204", recRecover.Code)
		}
		recovered := findSlotByToken(t, dir, c.uploadToken)
		if recovered.IntegrityStatus != integrityStatusVerified || recovered.IntegrityAttestVersion != attestProtocolVersion {
			t.Fatalf("recovered slot = status:%q attest:%q, want verified/v1", recovered.IntegrityStatus, recovered.IntegrityAttestVersion)
		}
	})

	t.Run("first attest-v1 on /v1/check or /v1/usage also persists ratchet", func(t *testing.T) {
		for _, route := range []string{"/v1/check", "/v1/usage"} {
			t.Run(route, func(t *testing.T) {
				f := newAttestTestFixture(t)
				dir := f.manager.dir
				c := f.addAndRedeemMember(t, "route@example.invalid", false)

				// First establish static verified status on /v1/policy (no attest headers, like pre-upgrade 0.4.21).
				staticPol := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/policy", bytes.NewReader(f.policyBody()))
				staticPol.RemoteAddr = "127.0.0.1:50001"
				staticPol.Header.Set("Authorization", "Bearer "+c.uploadToken)
				staticPol.Header.Set("Content-Type", "application/json")
				staticPol.Header.Set(edgeProxyHeader, edgeMemberProxy)
				staticPol.Header.Set("X-Real-IP", "198.51.100.10")
				staticPol.Header.Set("X-Forwarded-For", "198.51.100.10")
				staticPol.Header.Set(hdrClientVersion, f.version)
				staticPol.Header.Set(hdrClientHash, f.binHash)
				staticPol.Header.Set(hdrClientManifestHash, f.manifestHash)
				staticPol.Header.Set(hdrClientManifestSig, f.manifestSig)
				polRec := httptest.NewRecorder()
				f.manager.ServeHTTP(polRec, staticPol)
				if polRec.Code != http.StatusOK {
					t.Fatalf("static /v1/policy got %d, want 200", polRec.Code)
				}
				c.captureHeaders(polRec.Header())
				if slot := findSlotByToken(t, dir, c.uploadToken); slot.IntegrityAttestVersion != "" {
					t.Fatalf("static /v1/policy must not set ratchet, got %q", slot.IntegrityAttestVersion)
				}

				// Now send the first attest-v1 request on /v1/check or /v1/usage.
				var body []byte
				wantCode := http.StatusOK
				if route == "/v1/usage" {
					body, _ = json.Marshal(makeIntegrityTestSnapshot(f.now, c.permit))
					wantCode = http.StatusNoContent
				}
				rec, _ := f.doAttestWithRetry(c, http.MethodPost, route, body, nil)
				if rec.Code != wantCode {
					t.Fatalf("attest-v1 %s got %d, want %d", route, rec.Code, wantCode)
				}
				slot := findSlotByToken(t, dir, c.uploadToken)
				if slot.IntegrityAttestVersion != attestProtocolVersion {
					t.Fatalf("slot IntegrityAttestVersion after %s = %q, want %q", route, slot.IntegrityAttestVersion, attestProtocolVersion)
				}
			})
		}
	})
}

func TestAttestV1RatchetCompatibilityAndExemptions(t *testing.T) {
	f := newAttestTestFixture(t)
	dir := f.manager.dir

	// Publish signed v0.4.20 release alongside v0.4.21.
	rel0420 := writeSignedReleaseFixture(t, dir, "0.4.20", []byte("official-agy-0.4.20-binary"), f.priv)
	mSum0420 := sha256.Sum256([]byte("canonical-manifest-0.4.20"))
	mHash0420 := hex.EncodeToString(mSum0420[:])
	mSig0420 := hex.EncodeToString(ed25519.Sign(f.priv, manifestSignMessage("agy", "0.4.20", rel0420.SHA256, mHash0420)))

	// Member with two device slots: Device A (attest-v1) and Device B (static v0.4.20).
	devA := f.addAndRedeemMember(t, "multi@example.invalid", false)
	devB := f.addAndRedeemMember(t, "multi@example.invalid", true)

	// 1. Device A completes attest-v1 on /v1/policy -> ratcheted.
	if rec, _ := f.doAttestWithRetry(devA, http.MethodPost, "/v1/policy", f.policyBody(), nil); rec.Code != http.StatusOK {
		t.Fatalf("devA attest-v1 /v1/policy got %d, want 200", rec.Code)
	}
	if slotA := findSlotByToken(t, dir, devA.uploadToken); slotA.IntegrityAttestVersion != attestProtocolVersion {
		t.Fatalf("devA ratchet = %q, want v1", slotA.IntegrityAttestVersion)
	}

	// 2. Device B (static v0.4.20, never enabled attest-v1) works across /v1/policy, /v1/check, /v1/usage.
	postStatic0420 := func(token, path string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496"+path, bytes.NewReader(body))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+token)
		if len(body) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set(edgeProxyHeader, edgeMemberProxy)
		req.Header.Set("X-Real-IP", "198.51.100.20")
		req.Header.Set("X-Forwarded-For", "198.51.100.20")
		req.Header.Set(hdrClientVersion, "0.4.20")
		req.Header.Set(hdrClientHash, rel0420.SHA256)
		req.Header.Set(hdrClientManifestHash, mHash0420)
		req.Header.Set(hdrClientManifestSig, mSig0420)
		rec := httptest.NewRecorder()
		f.manager.ServeHTTP(rec, req)
		return rec
	}
	okTrue := true
	hello0420, _ := json.Marshal(clientHello{
		Client:     "agy",
		Version:    "0.4.20",
		State:      "sent",
		BinaryHash: rel0420.SHA256,
		ManifestOK: &okTrue,
	})
	if rec := postStatic0420(devB.uploadToken, "/v1/policy", hello0420); rec.Code != http.StatusOK {
		t.Fatalf("devB static v0.4.20 /v1/policy got %d, want 200", rec.Code)
	}
	if rec := postStatic0420(devB.uploadToken, "/v1/check", nil); rec.Code != http.StatusOK {
		t.Fatalf("devB static v0.4.20 /v1/check got %d, want 200", rec.Code)
	}
	snapB, _ := json.Marshal(makeIntegrityTestSnapshot(f.now, devB.permit))
	if rec := postStatic0420(devB.uploadToken, "/v1/usage", snapB); rec.Code != http.StatusNoContent {
		t.Fatalf("devB static v0.4.20 /v1/usage got %d, want 204", rec.Code)
	}
	if slotB := findSlotByToken(t, dir, devB.uploadToken); slotB.IntegrityAttestVersion != "" || slotB.IntegrityStatus != integrityStatusVerified {
		t.Fatalf("devB slot = status:%q attest:%q, want verified/empty", slotB.IntegrityStatus, slotB.IntegrityAttestVersion)
	}

	// 3. Shared slot: direct-loopback magpie-plus on Device A's ratcheted slot succeeds without polluting slot state.
	plusHello, _ := json.Marshal(clientHello{Client: "magpie-plus", Version: "0.2.1", State: "sent"})
	reqPlusPol := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/policy", bytes.NewReader(plusHello))
	reqPlusPol.RemoteAddr = "127.0.0.1:50001"
	reqPlusPol.Header.Set("Authorization", "Bearer "+devA.uploadToken)
	reqPlusPol.Header.Set("Content-Type", "application/json")
	recPlusPol := httptest.NewRecorder()
	f.manager.ServeHTTP(recPlusPol, reqPlusPol)
	if recPlusPol.Code != http.StatusOK {
		t.Fatalf("direct-loopback magpie-plus /v1/policy on ratcheted slot got %d, want 200", recPlusPol.Code)
	}

	reqPlusChk := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/check", nil)
	reqPlusChk.RemoteAddr = "127.0.0.1:50001"
	reqPlusChk.Header.Set("Authorization", "Bearer "+devA.uploadToken)
	recPlusChk := httptest.NewRecorder()
	f.manager.ServeHTTP(recPlusChk, reqPlusChk)
	if recPlusChk.Code != http.StatusOK {
		t.Fatalf("direct-loopback headerless /v1/check on ratcheted slot got %d, want 200", recPlusChk.Code)
	}

	snapA, _ := json.Marshal(makeIntegrityTestSnapshot(f.now, devA.permit))
	reqPlusUsg := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/usage", bytes.NewReader(snapA))
	reqPlusUsg.RemoteAddr = "127.0.0.1:50001"
	reqPlusUsg.Header.Set("Authorization", "Bearer "+devA.uploadToken)
	reqPlusUsg.Header.Set("Content-Type", "application/json")
	recPlusUsg := httptest.NewRecorder()
	f.manager.ServeHTTP(recPlusUsg, reqPlusUsg)
	if recPlusUsg.Code != http.StatusNoContent {
		t.Fatalf("direct-loopback headerless /v1/usage on ratcheted slot got %d, want 204", recPlusUsg.Code)
	}

	slotAAfterPlus := findSlotByToken(t, dir, devA.uploadToken)
	if slotAAfterPlus.IntegrityStatus != integrityStatusVerified || slotAAfterPlus.IntegrityAttestVersion != attestProtocolVersion || slotAAfterPlus.IntegrityRejectCount != 0 {
		t.Fatalf("direct-loopback magpie-plus polluted ratcheted slot: %+v", slotAAfterPlus)
	}
	if slotAAfterPlus.PlusVersion != "0.2.1" {
		t.Fatalf("direct-loopback magpie-plus PlusVersion = %q, want 0.2.1", slotAAfterPlus.PlusVersion)
	}

	// 4. Direct-loopback agy request stripping attest headers on ratcheted Device A IS rejected (not native exempt).
	reqDirectAgy := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/policy", bytes.NewReader(f.policyBody()))
	reqDirectAgy.RemoteAddr = "127.0.0.1:50001"
	reqDirectAgy.Header.Set("Authorization", "Bearer "+devA.uploadToken)
	reqDirectAgy.Header.Set("Content-Type", "application/json")
	reqDirectAgy.Header.Set(hdrClientVersion, f.version)
	reqDirectAgy.Header.Set(hdrClientHash, f.binHash)
	reqDirectAgy.Header.Set(hdrClientManifestHash, f.manifestHash)
	reqDirectAgy.Header.Set(hdrClientManifestSig, f.manifestSig)
	recDirectAgy := httptest.NewRecorder()
	f.manager.ServeHTTP(recDirectAgy, reqDirectAgy)
	if recDirectAgy.Code != http.StatusForbidden || recDirectAgy.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("direct-loopback stripped agy /v1/policy on ratcheted slot got %d/%q, want 403/rejected", recDirectAgy.Code, recDirectAgy.Header().Get(hdrIntegrityResult))
	}

	// 5. Admin revoke + replace creates a fresh unratcheted slot.
	invReplace := f.adminCall(t, `{"action":"invite","email":"multi@example.invalid","mode":"replace","revision":`+strconv.Itoa(f.revision)+`}`)
	proofRep := identityTag(invReplace.Invite[:64], "multi@example.invalid")
	reqRep := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
	reqRep.RemoteAddr = "127.0.0.1:50001"
	reqRep.Header.Set("Authorization", "Bearer "+proofRep)
	recRep := httptest.NewRecorder()
	f.manager.ServeHTTP(recRep, reqRep)
	if recRep.Code != http.StatusOK {
		t.Fatalf("replace redeem got %d, want 200", recRep.Code)
	}
	var repRedeem redemption
	if err := decode(recRep.Body.Bytes(), &repRedeem); err != nil {
		t.Fatal(err)
	}
	if rec := postStatic0420(repRedeem.Upload, "/v1/policy", hello0420); rec.Code != http.StatusOK {
		t.Fatalf("fresh replaced slot static v0.4.20 /v1/policy got %d, want 200", rec.Code)
	}
	if slotRep := findSlotByToken(t, dir, repRedeem.Upload); slotRep.IntegrityAttestVersion != "" {
		t.Fatalf("fresh replaced slot should not inherit ratchet, got %q", slotRep.IntegrityAttestVersion)
	}

	// 6. Non-loopback native magpie slot (AllowNativeRemote: true) remains exempt.
	f.adminCall(t, `{"action":"add","email":"native@example.invalid","source":"direct","intent":"renew","revision":`+strconv.Itoa(f.revision)+`,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`)
	invNative := f.adminCall(t, `{"action":"invite","email":"native@example.invalid","allowNativeRemote":true,"revision":`+strconv.Itoa(f.revision)+`}`)
	proofNat := identityTag(invNative.Invite[:64], "native@example.invalid")
	reqNatRedeem := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
	reqNatRedeem.RemoteAddr = "127.0.0.1:50001"
	reqNatRedeem.Header.Set("Authorization", "Bearer "+proofNat)
	recNatRedeem := httptest.NewRecorder()
	f.manager.ServeHTTP(recNatRedeem, reqNatRedeem)
	if recNatRedeem.Code != http.StatusOK {
		t.Fatalf("native redeem got %d, want 200", recNatRedeem.Code)
	}
	var natRedeem redemption
	if err := decode(recNatRedeem.Body.Bytes(), &natRedeem); err != nil {
		t.Fatal(err)
	}
	natHello, _ := json.Marshal(clientHello{Client: "magpie", Version: "1.2.5", State: "sent"})
	reqNatPol := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/policy", bytes.NewReader(natHello))
	reqNatPol.RemoteAddr = "127.0.0.1:50001"
	reqNatPol.Header.Set("Authorization", "Bearer "+natRedeem.Upload)
	reqNatPol.Header.Set("Content-Type", "application/json")
	reqNatPol.Header.Set(edgeProxyHeader, edgeMemberProxy)
	reqNatPol.Header.Set("X-Real-IP", "198.51.100.30")
	reqNatPol.Header.Set("X-Forwarded-For", "198.51.100.30")
	recNatPol := httptest.NewRecorder()
	f.manager.ServeHTTP(recNatPol, reqNatPol)
	if recNatPol.Code != http.StatusOK {
		t.Fatalf("non-loopback native magpie /v1/policy got %d, want 200", recNatPol.Code)
	}
}

func TestEmptyAllowlistLegacyFailsClosed503(t *testing.T) {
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
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	rev := 0
	adminCall := func(body string) AdminResult {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("admin call %s failed: %d %s", body, rec.Code, rec.Body.String())
		}
		var out AdminResult
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if manager.service != nil {
			manager.service.Now = func() time.Time { return now }
		}
		rev = out.Revision
		return out
	}

	adminCall(`{"action":"create","name":"Family-EmptyAllowlist","revision":0}`)
	adminCall(`{"action":"add","email":"legacy1@example.invalid","source":"direct","intent":"renew","revision":` + strconv.Itoa(rev) + `,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`)
	adminCall(`{"action":"add","email":"legacy2@example.invalid","source":"direct","intent":"renew","revision":` + strconv.Itoa(rev) + `,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`)

	redeem := func(email string) redemption {
		t.Helper()
		inv := adminCall(`{"action":"invite","email":"` + email + `","revision":` + strconv.Itoa(rev) + `}`)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+identityTag(inv.Invite[:64], email))
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("redeem %s got %d", email, rec.Code)
		}
		var out redemption
		if err := decode(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// Member 1: exercises Branch 2 (explicit < 0.4.6 version without hash headers).
	r1 := redeem("legacy1@example.invalid")
	// Member 2: pre-seeded with Client="agy", Version="0.4.5" in access.json to exercise Branch 1 (headerless /v1/check & /v1/usage).
	r2 := redeem("legacy2@example.invalid")
	{
		records, unlock, err := manager.service.lockAccess()
		if err != nil {
			t.Fatal(err)
		}
		wantHash := digest(r2.Upload)
		for id, rec := range records {
			slots := rec.slots()
			for i := range slots {
				if slots[i].Upload == wantHash {
					slots[i].Client = "agy"
					slots[i].Version = "0.4.5"
					rec.setDevices(slots)
					records[id] = rec
				}
			}
		}
		if err := manager.service.storeAccess(records); err != nil {
			unlock()
			t.Fatal(err)
		}
		unlock()
	}

	assert503Transitioning := func(label string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: got status %d, want 503", label, rec.Code)
		}
		if got := rec.Header().Get(hdrIntegrityResult); got != "transitioning" {
			t.Fatalf("%s: X-Magpie-Integrity = %q, want transitioning", label, got)
		}
		if got := rec.Header().Get("Retry-After"); got != "5" {
			t.Fatalf("%s: Retry-After = %q, want 5", label, got)
		}
	}

	postProxied := func(token, path string, body []byte, hdrs map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496"+path, bytes.NewReader(body))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+token)
		if len(body) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set(edgeProxyHeader, edgeMemberProxy)
		req.Header.Set("X-Real-IP", "198.51.100.55")
		req.Header.Set("X-Forwarded-For", "198.51.100.55")
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		return rec
	}

	// Allowlist is currently EMPTY (updates/agy has no signed releases).
	// Branch 2: explicit < 0.4.6 version without hash headers.
	hello045, _ := json.Marshal(clientHello{Client: "agy", Version: "0.4.5", State: "sent"})
	assert503Transitioning("branch2 /v1/policy", postProxied(r1.Upload, "/v1/policy", hello045, nil))
	assert503Transitioning("branch2 /v1/check", postProxied(r1.Upload, "/v1/check", nil, map[string]string{hdrClientVersion: "0.4.5"}))
	snap1, _ := json.Marshal(makeIntegrityTestSnapshot(now, r1.Permit))
	assert503Transitioning("branch2 /v1/usage", postProxied(r1.Upload, "/v1/usage", snap1, map[string]string{hdrClientVersion: "0.4.5"}))

	if s1 := findSlotByToken(t, dir, r1.Upload); s1.IntegrityStatus != "" || s1.IntegrityRejectCount != 0 {
		t.Fatalf("empty allowlist must not pollute slot1: %+v", s1)
	}

	// Branch 1: headerless /v1/check and /v1/usage on a pre-existing agy 0.4.5 slot.
	assert503Transitioning("branch1 /v1/check", postProxied(r2.Upload, "/v1/check", nil, nil))
	snap2, _ := json.Marshal(makeIntegrityTestSnapshot(now, r2.Permit))
	assert503Transitioning("branch1 /v1/usage", postProxied(r2.Upload, "/v1/usage", snap2, nil))

	if s2 := findSlotByToken(t, dir, r2.Upload); s2.IntegrityStatus != "" || s2.IntegrityRejectCount != 0 {
		t.Fatalf("empty allowlist must not pollute slot2: %+v", s2)
	}

	// Populate signed 0.4.5 release for windows-amd64.
	_ = writeSignedReleaseFixture(t, dir, "0.4.5", []byte("official-agy-0.4.5-bin"), priv)

	// Target platform with no signed releases (darwin-arm64) still fails closed with 503 transitioning.
	assert503Transitioning("darwin-arm64 empty platform /v1/policy", postProxied(r1.Upload, "/v1/policy", hello045, map[string]string{hdrClientPlatform: "darwin-arm64"}))

	// Now windows-amd64 retries succeed cleanly as legacy without any tampered state.
	if rec := postProxied(r1.Upload, "/v1/policy", hello045, nil); rec.Code != http.StatusOK {
		t.Fatalf("recovered branch2 /v1/policy got %d, want 200", rec.Code)
	}
	if rec := postProxied(r1.Upload, "/v1/usage", snap1, map[string]string{hdrClientVersion: "0.4.5"}); rec.Code != http.StatusNoContent {
		t.Fatalf("recovered branch2 /v1/usage got %d, want 204", rec.Code)
	}
	if rec := postProxied(r2.Upload, "/v1/check", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("recovered branch1 /v1/check got %d, want 200", rec.Code)
	}
	if rec := postProxied(r2.Upload, "/v1/usage", snap2, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("recovered branch1 /v1/usage got %d, want 204", rec.Code)
	}
	for label, tok := range map[string]string{"slot1": r1.Upload, "slot2": r2.Upload} {
		s := findSlotByToken(t, dir, tok)
		if s.IntegrityStatus != integrityStatusLegacy || s.IntegrityRejectCount != 0 {
			t.Fatalf("%s after recovery = status:%q rejects:%d, want legacy/0", label, s.IntegrityStatus, s.IntegrityRejectCount)
		}
	}
}
