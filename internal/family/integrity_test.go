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
	"strings"
	"testing"
	"time"
)

func setupSharedSlotIntegrityFixture(t *testing.T) (manager *Managed, now time.Time, uploadToken string, permit Permit, agyHeaders map[string]string, binHash string) {
	t.Helper()
	dir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	manager, err = NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetReleasePublicKey(hex.EncodeToString(pub))

	rel048 := writeSignedReleaseFixture(t, dir, "0.4.8", []byte("official-agy-0.4.8-binary"), priv)
	manifestHashBytes := sha256.Sum256([]byte("canonical-manifest-0.4.8"))
	manifestHash := hex.EncodeToString(manifestHashBytes[:])
	manifestSig := hex.EncodeToString(ed25519.Sign(priv, manifestSignMessage("agy", "0.4.8", rel048.SHA256, manifestHash)))

	now = time.Date(2026, 12, 22, 0, 55, 0, 0, time.UTC)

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
			t.Fatalf("admin call failed: %d %s", rec.Code, rec.Body.String())
		}
		var out AdminResult
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	adminCall(`{"action":"create","name":"Family-Shared","revision":0}`)
	adminCall(`{"action":"add","email":"owner@example.invalid","source":"direct","intent":"renew","revision":1,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`)
	manager.service.Now = func() time.Time { return now }

	inv := adminCall(`{"action":"invite","email":"owner@example.invalid","revision":2}`)
	proof := identityTag(inv.Invite[:64], "owner@example.invalid")
	redeemReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
	redeemReq.RemoteAddr = "127.0.0.1:50001"
	redeemReq.Header.Set("Authorization", "Bearer "+proof)
	redeemRec := httptest.NewRecorder()
	manager.ServeHTTP(redeemRec, redeemReq)
	if redeemRec.Code != http.StatusOK {
		t.Fatalf("redeem failed: %d", redeemRec.Code)
	}
	var redeemed redemption
	if err := json.Unmarshal(redeemRec.Body.Bytes(), &redeemed); err != nil {
		t.Fatal(err)
	}

	agyHeaders = map[string]string{
		hdrClientVersion:      "0.4.8",
		hdrClientHash:         rel048.SHA256,
		hdrClientManifestHash: manifestHash,
		hdrClientManifestSig:  manifestSig,
		edgeProxyHeader:       edgeMemberProxy,
		"X-Real-IP":           "198.51.100.42",
		"X-Forwarded-For":     "198.51.100.42",
	}

	// agy-usage 0.4.8 (view-only) polls /v1/policy on the shared slot via :3497.
	okTrue := true
	rawHello, _ := json.Marshal(clientHello{
		Client:     "agy",
		Version:    "0.4.8",
		State:      "view-only",
		BinaryHash: rel048.SHA256,
		ManifestOK: &okTrue,
	})
	polReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/policy", bytes.NewReader(rawHello))
	polReq.RemoteAddr = "127.0.0.1:50001"
	polReq.Header.Set("Authorization", "Bearer "+redeemed.Upload)
	polReq.Header.Set("Content-Type", "application/json")
	for k, v := range agyHeaders {
		polReq.Header.Set(k, v)
	}
	polRec := httptest.NewRecorder()
	manager.ServeHTTP(polRec, polReq)
	if polRec.Code != http.StatusOK {
		t.Fatalf("agy 0.4.8 view-only policy failed: %d", polRec.Code)
	}

	return manager, now, redeemed.Upload, redeemed.Permit, agyHeaders, rel048.SHA256
}

func makeIntegrityTestSnapshot(now time.Time, p Permit) Snapshot {
	used := 18.0
	return Snapshot{
		Basis: Basis,
		At:    now.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{p.Code},
			Read:   now.UnixMilli(),
			Reset:  now.Add(7 * 24 * time.Hour).UnixMilli(),
			Used:   &used,
			Last:   now.UnixMilli(),
			AtRead: 12.5,
			Amount: Amount{Input: 7.5, Output: 5.0, Incomplete: true},
		}},
	}
}

func TestDirectLoopbackMagpiePlusCoexistsWithAgyViewOnly(t *testing.T) {
	manager, now, uploadToken, permit, agyHeaders, binHash := setupSharedSlotIntegrityFixture(t)

	doDirect := func(path string, body any, extra map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496"+path, bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+uploadToken)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range extra {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		return rec
	}

	// Magpie Plus uploads over direct loopback with no X-Magpie-Client-* headers
	// even though agy-usage 0.4.8 (view-only) already populated slot.Client="agy".
	if rec := doDirect("/v1/check", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("direct loopback Magpie Plus /v1/check got %d (integrity=%q), want 200", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := doDirect("/v1/usage", makeIntegrityTestSnapshot(now, permit), nil); rec.Code != http.StatusNoContent {
		t.Fatalf("direct loopback Magpie Plus /v1/usage got %d (integrity=%q), want 204", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := doDirect("/v1/policy", clientHello{Client: "magpie-plus", Version: "0.1.5322", State: "sent"}, nil); rec.Code != http.StatusOK {
		t.Fatalf("direct loopback Magpie Plus /v1/policy got %d, want 200", rec.Code)
	}

	// Subsequent agy-usage 0.4.8 view-only heartbeat does not clobber PlusVersion,
	// and slot integrity stays verified with zero reject count.
	okTrue := true
	rawHello, _ := json.Marshal(clientHello{
		Client:     "agy",
		Version:    "0.4.8",
		State:      "view-only",
		BinaryHash: binHash,
		ManifestOK: &okTrue,
	})
	polReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/policy", bytes.NewReader(rawHello))
	polReq.RemoteAddr = "127.0.0.1:50001"
	polReq.Header.Set("Authorization", "Bearer "+uploadToken)
	polReq.Header.Set("Content-Type", "application/json")
	for k, v := range agyHeaders {
		polReq.Header.Set(k, v)
	}
	polRec := httptest.NewRecorder()
	manager.ServeHTTP(polRec, polReq)
	if polRec.Code != http.StatusOK {
		t.Fatalf("subsequent agy 0.4.8 policy got %d, want 200", polRec.Code)
	}

	// Verify stored slot metadata and AdminResult.
	records, unlock, err := manager.service.lockAccess()
	if err != nil {
		t.Fatal(err)
	}
	var slot deviceAccess
	for _, rec := range records {
		if slots := rec.slots(); len(slots) > 0 {
			slot = slots[0]
			break
		}
	}
	unlock()

	if slot.Client != "agy" || slot.Version != "0.4.8" {
		t.Fatalf("slot agy identity = (%q, %q), want (agy, 0.4.8)", slot.Client, slot.Version)
	}
	if slot.PlusVersion != "0.1.5322" || slot.PlusState != "sent" {
		t.Fatalf("slot Magpie Plus identity = (%q, %q), want (0.1.5322, sent)", slot.PlusVersion, slot.PlusState)
	}
	if slot.IntegrityStatus != integrityStatusVerified {
		t.Fatalf("slot IntegrityStatus = %q, want %q", slot.IntegrityStatus, integrityStatusVerified)
	}
	if slot.IntegrityRejectCount != 0 {
		t.Fatalf("slot IntegrityRejectCount = %d, want 0", slot.IntegrityRejectCount)
	}

	// Direct loopback requests that explicitly supply tampered agy headers are still rejected.
	badHdrs := map[string]string{
		hdrClientVersion: "0.4.8",
		hdrClientHash:    strings.Repeat("e", 64),
	}
	if rec := doDirect("/v1/usage", makeIntegrityTestSnapshot(now, permit), badHdrs); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("direct loopback with bad agy hash got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
}

func TestProxiedHeaderlessAgyStillHardRejected(t *testing.T) {
	manager, now, uploadToken, permit, _, _ := setupSharedSlotIntegrityFixture(t)

	proxyCases := []struct {
		name    string
		addr    string
		headers map[string]string
	}{
		{
			name: "nginx_3497_member_proxy",
			addr: "127.0.0.1:50001",
			headers: map[string]string{
				edgeProxyHeader:   edgeMemberProxy,
				"X-Real-IP":       "198.51.100.55",
				"X-Forwarded-For": "198.51.100.55",
			},
		},
		{
			name:    "edge_header_only",
			addr:    "127.0.0.1:50001",
			headers: map[string]string{edgeProxyHeader: edgeMemberProxy},
		},
		{
			name:    "x_forwarded_for_only",
			addr:    "127.0.0.1:50001",
			headers: map[string]string{"X-Forwarded-For": "203.0.113.10"},
		},
		{
			name:    "non_loopback_peer",
			addr:    "203.0.113.10:44321",
			headers: nil,
		},
	}

	// A proxied caller spoofing a magpie-plus policy hello MUST be hard-rejected
	// with 403 + X-Magpie-Integrity: rejected and must NOT write PlusVersion, and
	// subsequent proxied headerless /v1/check and /v1/usage on an agy 0.4.8 slot
	// MUST stay 403.
	spoofHello, _ := json.Marshal(clientHello{Client: "magpie-plus", Version: "0.1.9999", State: "sent"})
	spoofReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/policy", bytes.NewReader(spoofHello))
	spoofReq.RemoteAddr = "127.0.0.1:50001"
	spoofReq.Header.Set("Authorization", "Bearer "+uploadToken)
	spoofReq.Header.Set("Content-Type", "application/json")
	spoofReq.Header.Set(edgeProxyHeader, edgeMemberProxy)
	spoofReq.Header.Set("X-Real-IP", "198.51.100.55")
	spoofReq.Header.Set("X-Forwarded-For", "198.51.100.55")
	spoofRec := httptest.NewRecorder()
	manager.ServeHTTP(spoofRec, spoofReq)
	if spoofRec.Code != http.StatusForbidden || spoofRec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("spoof magpie-plus policy got %d hdr=%q, want 403/rejected", spoofRec.Code, spoofRec.Header().Get(hdrIntegrityResult))
	}

	snapRaw, _ := json.Marshal(makeIntegrityTestSnapshot(now, permit))
	for _, tc := range proxyCases {
		for _, ep := range []struct {
			path string
			body []byte
		}{
			{"/v1/check", nil},
			{"/v1/usage", snapRaw},
		} {
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496"+ep.path, bytes.NewReader(ep.body))
			req.RemoteAddr = tc.addr
			req.Header.Set("Authorization", "Bearer "+uploadToken)
			if ep.body != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			manager.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
				t.Fatalf("%s %s: got %d hdr=%q, want 403/rejected", tc.name, ep.path, rec.Code, rec.Header().Get(hdrIntegrityResult))
			}
		}
	}

	records, unlock, err := manager.service.lockAccess()
	if err != nil {
		t.Fatal(err)
	}
	var slot deviceAccess
	for _, rec := range records {
		if slots := rec.slots(); len(slots) > 0 {
			slot = slots[0]
			break
		}
	}
	unlock()

	if slot.PlusVersion != "" {
		t.Fatalf("spoofed proxied magpie-plus must not pollute PlusVersion, got %q", slot.PlusVersion)
	}
	if slot.IntegrityStatus != integrityStatusTampered {
		t.Fatalf("slot IntegrityStatus = %q, want %q", slot.IntegrityStatus, integrityStatusTampered)
	}
	if slot.IntegrityRejectCount != len(proxyCases)*2+1 {
		t.Fatalf("slot IntegrityRejectCount = %d, want %d", slot.IntegrityRejectCount, len(proxyCases)*2+1)
	}
}

func TestStagedHotUpdateTransitionRaceNotTampered(t *testing.T) {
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

	rel0416 := writeSignedReleaseFixture(t, dir, "0.4.16", []byte("official-agy-0.4.16-win"), priv)
	rel0417 := writeSignedReleaseFixture(t, dir, "0.4.17", []byte("official-agy-0.4.17-win"), priv)
	rel0418 := writeSignedReleaseFixture(t, dir, "0.4.18", []byte("official-agy-0.4.18-win"), priv)
	relMac0417 := writeSignedPlatformReleaseFixture(t, dir, "0.4.17", "darwin-arm64", []byte("official-agy-0.4.17-mac"), priv)

	now := time.Date(2026, 12, 24, 13, 0, 0, 0, time.UTC)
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
			t.Fatalf("admin call failed: %d %s", rec.Code, rec.Body.String())
		}
		var out AdminResult
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	adminCall(`{"action":"create","name":"Family-Race","revision":0}`)
	emails := []string{
		"race@example.invalid",
		"forged@example.invalid",
		"badhash@example.invalid",
		"downgrade@example.invalid",
		"crossplat@example.invalid",
		"badsize@example.invalid",
		"ok0418@example.invalid",
	}
	for i, email := range emails {
		adminCall(`{"action":"add","email":"` + email + `","source":"direct","intent":"renew","revision":` + string(rune('1'+i)) + `,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`)
	}
	manager.service.Now = func() time.Time { return now }

	redeem := func(email string, idx int) redemption {
		t.Helper()
		inv := adminCall(`{"action":"invite","email":"` + email + `","revision":8}`)
		proof := identityTag(inv.Invite[:64], email)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+proof)
		req.Header.Set(edgeProxyHeader, edgeMemberProxy)
		req.Header.Set("X-Real-IP", "198.51.100."+strconvFormatInt(int64(10+idx)))
		req.Header.Set("X-Forwarded-For", "198.51.100."+strconvFormatInt(int64(10+idx)))
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("redeem %s failed: %d", email, rec.Code)
		}
		var out redemption
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	postReq := func(path, token string, body any, hdrs map[string]string) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496"+path, bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(edgeProxyHeader, edgeMemberProxy)
		req.Header.Set("X-Real-IP", "198.51.100.77")
		req.Header.Set("X-Forwarded-For", "198.51.100.77")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		return rec
	}

	// 1. Old official 0.4.16 binary hash + genuine official 0.4.17 release signature -> transitioning legacy, no tampered, no reject count.
	rRace := redeem("race@example.invalid", 1)
	raceHdrs := map[string]string{
		hdrClientVersion:      "0.4.16",
		hdrClientHash:         rel0416.SHA256,
		hdrClientManifestHash: "release:" + string(rune('0')), // overwritten below
		hdrClientManifestSig:  rel0417.Signature,
	}
	raceHdrs[hdrClientManifestHash] = "release:" + strconvFormatInt(rel0417.Size)
	if rec := postReq("/v1/check", rRace.Upload, nil, raceHdrs); rec.Code != http.StatusOK {
		t.Fatalf("race /v1/check got %d hdr=%q, want 200", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	okTrue := true
	if rec := postReq("/v1/policy", rRace.Upload, clientHello{Client: "agy", Version: "0.4.16", State: "view-only", BinaryHash: rel0416.SHA256, ManifestOK: &okTrue}, raceHdrs); rec.Code != http.StatusOK {
		t.Fatalf("race /v1/policy got %d hdr=%q, want 200", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	// Write endpoint (/v1/usage) stays blocked with 503 + "transitioning" + Retry-After
	// (NEVER 401/403, which agy-usage 0.4.15-0.4.19 would treat as denied and wipe credentials).
	if rec := postReq("/v1/usage", rRace.Upload, makeIntegrityTestSnapshot(now, rRace.Permit), raceHdrs); rec.Code != http.StatusServiceUnavailable || rec.Header().Get(hdrIntegrityResult) != "transitioning" || rec.Header().Get("Retry-After") != "5" {
		t.Fatalf("race /v1/usage got %d hdr=%q retry-after=%q, want 503/transitioning/Retry-After=5", rec.Code, rec.Header().Get(hdrIntegrityResult), rec.Header().Get("Retry-After"))
	}
	// Empty hdrManifestHash with valid newer release signature also stays transitioning legacy.
	raceEmptyHash := map[string]string{
		hdrClientVersion:     "0.4.16",
		hdrClientHash:        rel0416.SHA256,
		hdrClientManifestSig: rel0417.Signature,
	}
	if rec := postReq("/v1/check", rRace.Upload, nil, raceEmptyHash); rec.Code != http.StatusOK {
		t.Fatalf("race empty manifestHash /v1/check got %d, want 200", rec.Code)
	}

	// 2. Old official 0.4.16 hash + forged signature -> still 403 tampered.
	rForged := redeem("forged@example.invalid", 2)
	forgedHdrs := map[string]string{
		hdrClientVersion:      "0.4.16",
		hdrClientHash:         rel0416.SHA256,
		hdrClientManifestHash: "release:" + strconvFormatInt(rel0417.Size),
		hdrClientManifestSig:  strings.Repeat("a", 128),
	}
	if rec := postReq("/v1/check", rForged.Upload, nil, forgedHdrs); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("forged sig got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}

	// 3. Tampered hash + real official 0.4.17 signature -> still 403 tampered.
	rBadHash := redeem("badhash@example.invalid", 3)
	badHashHdrs := map[string]string{
		hdrClientVersion:      "0.4.16",
		hdrClientHash:         strings.Repeat("d", 64),
		hdrClientManifestHash: "release:" + strconvFormatInt(rel0417.Size),
		hdrClientManifestSig:  rel0417.Signature,
	}
	if rec := postReq("/v1/check", rBadHash.Upload, nil, badHashHdrs); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("tampered hash + real 0.4.17 sig got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}

	// 4. Downgrade: official 0.4.17 hash + real 0.4.16 signature -> still 403 tampered.
	rDown := redeem("downgrade@example.invalid", 4)
	downHdrs := map[string]string{
		hdrClientVersion:      "0.4.17",
		hdrClientHash:         rel0417.SHA256,
		hdrClientManifestHash: "release:" + strconvFormatInt(rel0416.Size),
		hdrClientManifestSig:  rel0416.Signature,
	}
	if rec := postReq("/v1/check", rDown.Upload, nil, downHdrs); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("downgrade sig mismatch got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}

	// 5. Cross-platform: Windows 0.4.16 hash + macOS 0.4.17 signature -> still 403 tampered.
	rCross := redeem("crossplat@example.invalid", 5)
	crossHdrs := map[string]string{
		hdrClientVersion:      "0.4.16",
		hdrClientPlatform:     "windows-amd64",
		hdrClientHash:         rel0416.SHA256,
		hdrClientManifestHash: "release:" + strconvFormatInt(relMac0417.Size),
		hdrClientManifestSig:  relMac0417.Signature,
	}
	if rec := postReq("/v1/check", rCross.Upload, nil, crossHdrs); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("cross-platform sig mismatch got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}

	// 6. Mismatched release:<size> with valid newer sig -> still 403 tampered.
	rBadSize := redeem("badsize@example.invalid", 6)
	badSizeHdrs := map[string]string{
		hdrClientVersion:      "0.4.16",
		hdrClientHash:         rel0416.SHA256,
		hdrClientManifestHash: "release:999999",
		hdrClientManifestSig:  rel0417.Signature,
	}
	if rec := postReq("/v1/check", rBadSize.Upload, nil, badSizeHdrs); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("bad release size got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}

	// 7. Normal official 0.4.18 -> verified.
	rOk := redeem("ok0418@example.invalid", 7)
	okHdrs := map[string]string{
		hdrClientVersion:      "0.4.18",
		hdrClientHash:         rel0418.SHA256,
		hdrClientManifestHash: "release:" + strconvFormatInt(rel0418.Size),
		hdrClientManifestSig:  rel0418.Signature,
	}
	if rec := postReq("/v1/check", rOk.Upload, nil, okHdrs); rec.Code != http.StatusOK {
		t.Fatalf("normal 0.4.18 /v1/check got %d, want 200", rec.Code)
	}
	if rec := postReq("/v1/usage", rOk.Upload, makeIntegrityTestSnapshot(now, rOk.Permit), okHdrs); rec.Code != http.StatusNoContent {
		t.Fatalf("normal 0.4.18 /v1/usage got %d, want 204", rec.Code)
	}

	list := adminCall(`{"action":"list"}`)
	if c := list.Clients["race@example.invalid"]; c.IntegrityStatus != integrityStatusLegacy || c.IntegrityRejectCount != 0 || !strings.Contains(c.IntegrityReason, "正在过渡至新版本") {
		t.Fatalf("race client = %+v, want legacy/0 rejects/transition reason", c)
	}
	for _, em := range []string{"forged@example.invalid", "badhash@example.invalid", "downgrade@example.invalid", "crossplat@example.invalid", "badsize@example.invalid"} {
		if c := list.Clients[em]; c.IntegrityStatus != integrityStatusTampered || c.IntegrityRejectCount < 1 {
			t.Fatalf("%s = %+v, want tampered with rejectCount>=1", em, c)
		}
	}
	if c := list.Clients["ok0418@example.invalid"]; c.IntegrityStatus != integrityStatusVerified || c.IntegrityRejectCount != 0 {
		t.Fatalf("ok0418 client = %+v, want verified/0 rejects", c)
	}
}

func strconvFormatInt(v int64) string {
	return json.Number(strings.TrimSpace(string(mustJSONInt(v)))).String()
}

func mustJSONInt(v int64) []byte {
	b, _ := json.Marshal(v)
	return b
}

func TestUpdateBundleNegotiation(t *testing.T) {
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
	binData := []byte("official-agy-0.4.18-bin")
	_ = writeSignedReleaseFixture(t, dir, "0.4.5", []byte("official-agy-0.4.5-bin"), priv)
	_ = writeSignedReleaseFixture(t, dir, "0.4.18", binData, priv)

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
			t.Fatalf("admin call failed: %d %s", rec.Code, rec.Body.String())
		}
		var out AdminResult
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	adminCall(`{"action":"create","name":"Family-Zip","revision":0}`)
	adminCall(`{"action":"add","email":"u@example.invalid","source":"direct","intent":"renew","revision":1,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`)
	inv := adminCall(`{"action":"invite","email":"u@example.invalid","revision":2}`)
	proof := identityTag(inv.Invite[:64], "u@example.invalid")
	rReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
	rReq.RemoteAddr = "127.0.0.1:50001"
	rReq.Header.Set("Authorization", "Bearer "+proof)
	rRec := httptest.NewRecorder()
	manager.ServeHTTP(rRec, rReq)
	var redeemed redemption
	_ = json.Unmarshal(rRec.Body.Bytes(), &redeemed)

	// Record client version 0.4.17 (legacy-ish or mock).
	polReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/policy", strings.NewReader(`{"client":"agy","version":"0.4.5","state":"sent"}`))
	polReq.RemoteAddr = "127.0.0.1:50001"
	polReq.Header.Set("Authorization", "Bearer "+redeemed.Upload)
	polReq.Header.Set("Content-Type", "application/json")
	polRec := httptest.NewRecorder()
	manager.ServeHTTP(polRec, polReq)
	if polRec.Code != http.StatusOK {
		t.Fatalf("policy got %d", polRec.Code)
	}

	// Without .zip present, Accept: application/zip falls back to raw binary.
	req1 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3496/v1/update", nil)
	req1.RemoteAddr = "127.0.0.1:50001"
	req1.Header.Set("Authorization", "Bearer "+redeemed.Upload)
	req1.Header.Set("Accept", "application/zip, application/octet-stream")
	rec1 := httptest.NewRecorder()
	manager.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK || rec1.Header().Get("Content-Type") != "application/octet-stream" || !bytes.Equal(rec1.Body.Bytes(), binData) {
		t.Fatalf("fallback raw update got %d ct=%q len=%d", rec1.Code, rec1.Header().Get("Content-Type"), rec1.Body.Len())
	}

	// With .zip present, Accept: application/zip returns application/zip, while default returns raw exe.
	zipPayload := []byte("PK\x03\x04fake-signed-zip-bytes")
	if err := os.WriteFile(filepath.Join(dir, "updates", "agy", "0.4.18.zip"), zipPayload, 0600); err != nil {
		t.Fatal(err)
	}
	req2 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3496/v1/update", nil)
	req2.RemoteAddr = "127.0.0.1:50001"
	req2.Header.Set("Authorization", "Bearer "+redeemed.Upload)
	req2.Header.Set("Accept", "application/zip, application/octet-stream")
	rec2 := httptest.NewRecorder()
	manager.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || rec2.Header().Get("Content-Type") != "application/zip" || !bytes.Equal(rec2.Body.Bytes(), zipPayload) {
		t.Fatalf("bundle update got %d ct=%q", rec2.Code, rec2.Header().Get("Content-Type"))
	}

	req3 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3496/v1/update", nil)
	req3.RemoteAddr = "127.0.0.1:50001"
	req3.Header.Set("Authorization", "Bearer "+redeemed.Upload)
	rec3 := httptest.NewRecorder()
	manager.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK || rec3.Header().Get("Content-Type") != "application/octet-stream" || !bytes.Equal(rec3.Body.Bytes(), binData) {
		t.Fatalf("default raw update got %d ct=%q", rec3.Code, rec3.Header().Get("Content-Type"))
	}
}

func TestIntegrityHardeningSixDefects(t *testing.T) {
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

	_ = writeSignedReleaseFixture(t, dir, "0.4.5", []byte("official-agy-0.4.5-bin"), priv)
	rel0418 := writeSignedReleaseFixture(t, dir, "0.4.18", []byte("official-agy-0.4.18-bin"), priv)
	rel0420 := writeSignedReleaseFixture(t, dir, "0.4.20", []byte("official-agy-0.4.20-bin"), priv)

	manifestHash0420Bytes := sha256.Sum256([]byte("canonical-manifest-0.4.20"))
	manifestHash0420 := hex.EncodeToString(manifestHash0420Bytes[:])
	manifestSig0420 := hex.EncodeToString(ed25519.Sign(priv, manifestSignMessage("agy", "0.4.20", rel0420.SHA256, manifestHash0420)))

	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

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
			t.Fatalf("admin call failed: %d %s", rec.Code, rec.Body.String())
		}
		var out AdminResult
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	adminCall(`{"action":"create","name":"Family-Harden","revision":0}`)
	members := []string{
		"spoofplus@example.invalid",
		"spoofmagpie@example.invalid",
		"unshaken@example.invalid",
		"downgrade@example.invalid",
		"legacy045@example.invalid",
		"whitewash@example.invalid",
		"failclosed@example.invalid",
		"proxiedmagpie@example.invalid",
		"proxiedplus@example.invalid",
	}
	for i, email := range members {
		adminCall(`{"action":"add","email":"` + email + `","source":"direct","intent":"renew","revision":` + strconvFormatInt(int64(i+1)) + `,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`)
	}
	manager.service.Now = func() time.Time { return now }

	redeemWithOpts := func(email string, idx int, allowNativeRemote bool) redemption {
		t.Helper()
		extra := ""
		if allowNativeRemote {
			extra = `,"allowNativeRemote":true`
		}
		inv := adminCall(`{"action":"invite","email":"` + email + `","revision":` + strconvFormatInt(int64(len(members)+1)) + extra + `}`)
		if inv.AllowNativeRemote != allowNativeRemote {
			t.Fatalf("invite %s AllowNativeRemote = %v, want %v", email, inv.AllowNativeRemote, allowNativeRemote)
		}
		proof := identityTag(inv.Invite[:64], email)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+proof)
		req.Header.Set(edgeProxyHeader, edgeMemberProxy)
		req.Header.Set("X-Real-IP", "198.51.100."+strconvFormatInt(int64(100+idx)))
		req.Header.Set("X-Forwarded-For", "198.51.100."+strconvFormatInt(int64(100+idx)))
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("redeem %s failed: %d", email, rec.Code)
		}
		var out redemption
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	redeem := func(email string, idx int) redemption {
		return redeemWithOpts(email, idx, false)
	}

	postProxied := func(path, token string, body any, hdrs map[string]string, remoteAddr string) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496"+path, bytes.NewReader(raw))
		if remoteAddr != "" {
			req.RemoteAddr = remoteAddr
		} else {
			req.RemoteAddr = "127.0.0.1:50001"
			req.Header.Set(edgeProxyHeader, edgeMemberProxy)
			req.Header.Set("X-Real-IP", "198.51.100.88")
			req.Header.Set("X-Forwarded-For", "198.51.100.88")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		return rec
	}

	readSlot := func(email string) deviceAccess {
		t.Helper()
		records, unlock, err := manager.service.lockAccess()
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		pid := personID("Family-Harden", email)
		slots := records[pid].slots()
		if len(slots) == 0 {
			t.Fatalf("no slot for %s", email)
		}
		return slots[0]
	}

	hasTamperAlert := func(email string) bool {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3496/v1/agent/alerts", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("alerts failed: %d %s", rec.Code, rec.Body.String())
		}
		var env struct {
			OK   bool `json:"ok"`
			Data struct {
				Items []agentAlert `json:"items"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		for _, a := range env.Data.Items {
			if a.Code == "client_integrity_tampered" && a.CustomerName == email {
				return true
			}
		}
		return false
	}

	hdr0420Valid := map[string]string{
		hdrClientVersion:      "0.4.20",
		hdrClientHash:         rel0420.SHA256,
		hdrClientManifestHash: manifestHash0420,
		hdrClientManifestSig:  manifestSig0420,
	}
	okTrue := true
	okFalse := false

	// 1 & 2. Slots ALREADY bound to agy >= 0.4.6 spoofing "magpie-plus" or "magpie"
	// over proxy / non-loopback MUST return 403 + X-Magpie-Integrity: rejected,
	// MUST NOT mutate Client/Version/PlusVersion/Audit, and subsequent headerless
	// /v1/check & /v1/usage MUST stay 403/rejected.
	rSpoofPlus := redeem("spoofplus@example.invalid", 1)
	if rec := postProxied("/v1/policy", rSpoofPlus.Upload, clientHello{Client: "agy", Version: "0.4.20", State: "sent", BinaryHash: rel0420.SHA256, ManifestOK: &okTrue}, hdr0420Valid, ""); rec.Code != http.StatusOK {
		t.Fatalf("spoofplus initial agy 0.4.20 policy got %d, want 200", rec.Code)
	}
	if rec := postProxied("/v1/policy", rSpoofPlus.Upload, clientHello{
		Client: "magpie-plus", Version: "0.1.9999", State: "sent",
		Audit: []string{"endpoint-override:https://evil.invalid"},
	}, nil, ""); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("proxied agy-bound magpie-plus spoof got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	slotSP := readSlot("spoofplus@example.invalid")
	if slotSP.Client != "agy" || slotSP.Version != "0.4.20" || slotSP.PlusVersion != "" || len(slotSP.Audit) != 0 || slotSP.IntegrityStatus != integrityStatusTampered || slotSP.IntegrityRejectCount != 1 {
		t.Fatalf("spoofplus slot mutated unexpectedly: %+v", slotSP)
	}
	if rec := postProxied("/v1/usage", rSpoofPlus.Upload, makeIntegrityTestSnapshot(now, rSpoofPlus.Permit), nil, ""); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("post-spoof headerless /v1/usage got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}

	rSpoofMagpie := redeem("spoofmagpie@example.invalid", 2)
	if rec := postProxied("/v1/policy", rSpoofMagpie.Upload, clientHello{Client: "agy", Version: "0.4.20", State: "sent", BinaryHash: rel0420.SHA256, ManifestOK: &okTrue}, hdr0420Valid, ""); rec.Code != http.StatusOK {
		t.Fatalf("spoofmagpie initial agy 0.4.20 policy got %d, want 200", rec.Code)
	}
	if rec := postProxied("/v1/policy", rSpoofMagpie.Upload, clientHello{
		Client: "magpie", Version: "1.2.5", State: "sent",
		Audit: []string{"hosts-hijack:googleapis.com=127.0.0.1"},
	}, nil, ""); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("proxied agy-bound magpie spoof got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	slotSM := readSlot("spoofmagpie@example.invalid")
	if slotSM.Client != "agy" || slotSM.Version != "0.4.20" || len(slotSM.Audit) != 0 || slotSM.IntegrityStatus != integrityStatusTampered {
		t.Fatalf("spoofmagpie slot mutated unexpectedly: %+v", slotSM)
	}
	if rec := postProxied("/v1/check", rSpoofMagpie.Upload, nil, nil, ""); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("post-spoof proxied /v1/check got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := postProxied("/v1/usage", rSpoofMagpie.Upload, makeIntegrityTestSnapshot(now, rSpoofMagpie.Permit), nil, "203.0.113.55:44321"); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("post-spoof non-loopback /v1/usage got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}

	// 3. Brand-new unshaken slot (slot.Client == "" && slot.PlusVersion == "") sending non-loopback headerless
	// /v1/check or /v1/usage MUST return 503 + X-Magpie-Integrity: transitioning + Retry-After: 5,
	// NEVER bare 403, and MUST NOT write usage to the ledger.
	rUnshaken := redeem("unshaken@example.invalid", 3)
	for _, ep := range []struct {
		path string
		body any
	}{
		{"/v1/check", nil},
		{"/v1/usage", makeIntegrityTestSnapshot(now, rUnshaken.Permit)},
	} {
		rec := postProxied(ep.path, rUnshaken.Upload, ep.body, nil, "")
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get(hdrIntegrityResult) != "transitioning" || rec.Header().Get("Retry-After") != "5" {
			t.Fatalf("unshaken %s got %d hdr=%q retry-after=%q, want 503/transitioning/5", ep.path, rec.Code, rec.Header().Get(hdrIntegrityResult), rec.Header().Get("Retry-After"))
		}
	}
	slotUnshaken := readSlot("unshaken@example.invalid")
	if slotUnshaken.IntegrityStatus != "" || slotUnshaken.IntegrityRejectCount != 0 {
		t.Fatalf("unshaken slot should not be marked tampered: %+v", slotUnshaken)
	}
	repBefore, err := manager.service.report(manager.service.groups["Family-Harden"], now)
	if err != nil {
		t.Fatal(err)
	}
	if len(repBefore.Pools) != 0 {
		t.Fatalf("unshaken/spoofed /v1/usage must not write ledger snapshots, got pools=%+v", repBefore.Pools)
	}

	// 3b. Brand-new slots MUST NOT be allowed to claim magpie / magpie-plus over
	// non-loopback / reverse proxy unless explicitly authorized with allowNativeRemote=true
	// at invite issuance. Unauthorized attempts are rejected with 403 + X-Magpie-Integrity: rejected
	// and never persist Client or PlusVersion; explicitly authorized slots succeed on
	// /v1/policy, /v1/check, and /v1/usage without ever being marked tampered.
	rProxiedMagpie := redeemWithOpts("proxiedmagpie@example.invalid", 8, true)
	if rec := postProxied("/v1/policy", rProxiedMagpie.Upload, clientHello{Client: "magpie", Version: "1.2.5", State: "sent"}, nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("authorized proxied magpie 1.2.x /v1/policy got %d hdr=%q, want 200", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := postProxied("/v1/check", rProxiedMagpie.Upload, nil, nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("authorized proxied magpie 1.2.x /v1/check got %d hdr=%q, want 200", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := postProxied("/v1/usage", rProxiedMagpie.Upload, makeIntegrityTestSnapshot(now, rProxiedMagpie.Permit), nil, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("authorized proxied magpie 1.2.x /v1/usage got %d hdr=%q, want 204", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	slotPM := readSlot("proxiedmagpie@example.invalid")
	if !slotPM.AllowNativeRemote || slotPM.Client != "magpie" || slotPM.Version != "1.2.5" || slotPM.IntegrityStatus != "" || slotPM.IntegrityRejectCount != 0 {
		t.Fatalf("authorized proxied magpie 1.2.x slot state unexpected: %+v", slotPM)
	}
	if hasTamperAlert("proxiedmagpie@example.invalid") {
		t.Fatalf("authorized proxied magpie 1.2.x must not trigger tamper alert")
	}

	rProxiedPlus := redeemWithOpts("proxiedplus@example.invalid", 9, true)
	if rec := postProxied("/v1/policy", rProxiedPlus.Upload, clientHello{Client: "magpie-plus", Version: "0.2.1", State: "sent"}, nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("authorized proxied magpie-plus /v1/policy got %d hdr=%q, want 200", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := postProxied("/v1/check", rProxiedPlus.Upload, nil, nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("authorized proxied magpie-plus /v1/check got %d hdr=%q, want 200", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := postProxied("/v1/usage", rProxiedPlus.Upload, makeIntegrityTestSnapshot(now, rProxiedPlus.Permit), nil, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("authorized proxied magpie-plus /v1/usage got %d hdr=%q, want 204", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	slotPP := readSlot("proxiedplus@example.invalid")
	if !slotPP.AllowNativeRemote || slotPP.PlusVersion != "0.2.1" || slotPP.IntegrityStatus != "" || slotPP.IntegrityRejectCount != 0 {
		t.Fatalf("authorized proxied magpie-plus slot state unexpected: %+v", slotPP)
	}

	// 4. Monotonic version floor: a slot verified at 0.4.20 CANNOT downgrade to 0.4.5,
	// while a never-upgraded historical 0.4.5 slot remains allowed as legacy.
	rDown := redeem("downgrade@example.invalid", 4)
	if rec := postProxied("/v1/policy", rDown.Upload, clientHello{Client: "agy", Version: "0.4.20", State: "sent", BinaryHash: rel0420.SHA256, ManifestOK: &okTrue}, hdr0420Valid, ""); rec.Code != http.StatusOK {
		t.Fatalf("initial 0.4.20 policy got %d, want 200", rec.Code)
	}
	if rec := postProxied("/v1/policy", rDown.Upload, clientHello{
		Client: "agy", Version: "0.4.5", State: "sent",
		Audit: []string{"proxy-env:HTTPS_PROXY"},
	}, nil, ""); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("downgrade /v1/policy to 0.4.5 got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := postProxied("/v1/usage", rDown.Upload, makeIntegrityTestSnapshot(now, rDown.Permit), map[string]string{hdrClientVersion: "0.4.5"}, ""); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("downgrade /v1/usage to 0.4.5 got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	slotDown := readSlot("downgrade@example.invalid")
	if slotDown.Version != "0.4.20" || slotDown.IntegrityMaxVersion != "0.4.20" || slotDown.IntegrityStatus != integrityStatusTampered || len(slotDown.Audit) != 0 {
		t.Fatalf("downgrade slot state wrong: %+v", slotDown)
	}

	// Never-upgraded historical 0.4.5 slot still works as legacy.
	rLeg := redeem("legacy045@example.invalid", 5)
	if rec := postProxied("/v1/policy", rLeg.Upload, clientHello{Client: "agy", Version: "0.4.5", State: "sent"}, nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("never-upgraded 0.4.5 /v1/policy got %d, want 200", rec.Code)
	}
	if rec := postProxied("/v1/check", rLeg.Upload, nil, nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("never-upgraded 0.4.5 /v1/check got %d, want 200", rec.Code)
	}
	if rec := postProxied("/v1/usage", rLeg.Upload, makeIntegrityTestSnapshot(now, rLeg.Permit), nil, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("never-upgraded 0.4.5 /v1/usage got %d, want 204", rec.Code)
	}
	if slotLeg := readSlot("legacy045@example.invalid"); slotLeg.IntegrityStatus != integrityStatusLegacy {
		t.Fatalf("legacy045 IntegrityStatus = %q, want legacy", slotLeg.IntegrityStatus)
	}

	// 5. Sticky tampered state: transition branches (ManifestOK=false or empty manifest headers
	// with older official hash) MUST NOT whitewash tampered -> legacy or clear tamper alerts;
	// only a fully verified official build restores verified.
	rWash := redeem("whitewash@example.invalid", 6)
	badHdrs := map[string]string{
		hdrClientVersion: "0.4.20",
		hdrClientHash:    strings.Repeat("b", 64),
	}
	if rec := postProxied("/v1/policy", rWash.Upload, clientHello{Client: "agy", Version: "0.4.20", State: "sent", BinaryHash: strings.Repeat("b", 64)}, badHdrs, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("initial tamper trigger got %d, want 403", rec.Code)
	}
	if !hasTamperAlert("whitewash@example.invalid") {
		t.Fatalf("expected client_integrity_tampered alert for whitewash@example.invalid")
	}

	hdr0418NoSig := map[string]string{
		hdrClientVersion: "0.4.18",
		hdrClientHash:    rel0418.SHA256,
	}
	// Attempt 1: ManifestOK=false transition branch on /v1/policy.
	_ = postProxied("/v1/policy", rWash.Upload, clientHello{
		Client: "agy", Version: "0.4.18", State: "sent", BinaryHash: rel0418.SHA256,
		ManifestOK: &okFalse, ManifestIssues: []string{"manifest.json", "plugin.json", "agy-usage.exe"},
	}, hdr0418NoSig, "")
	// Attempt 2: Empty manifest headers with older official 0.4.18 hash on /v1/check and /v1/usage.
	_ = postProxied("/v1/check", rWash.Upload, nil, hdr0418NoSig, "")
	if rec := postProxied("/v1/usage", rWash.Upload, makeIntegrityTestSnapshot(now, rWash.Permit), hdr0418NoSig, ""); rec.Code == http.StatusNoContent {
		t.Fatalf("transitioning /v1/usage must not succeed")
	}
	slotWash := readSlot("whitewash@example.invalid")
	if slotWash.IntegrityStatus != integrityStatusTampered || slotWash.IntegrityRejectCount < 1 {
		t.Fatalf("tampered status was whitewashed by transition branch: %+v", slotWash)
	}
	if !hasTamperAlert("whitewash@example.invalid") {
		t.Fatalf("client_integrity_tampered alert disappeared after transition attempt")
	}

	// Recovery via fully verified official 0.4.20 hash + Ed25519 signature.
	if rec := postProxied("/v1/policy", rWash.Upload, clientHello{Client: "agy", Version: "0.4.20", State: "sent", BinaryHash: rel0420.SHA256, ManifestOK: &okTrue}, hdr0420Valid, ""); rec.Code != http.StatusOK {
		t.Fatalf("recovery verified /v1/policy got %d, want 200", rec.Code)
	}
	if rec := postProxied("/v1/usage", rWash.Upload, makeIntegrityTestSnapshot(now, rWash.Permit), hdr0420Valid, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("recovery verified /v1/usage got %d, want 204", rec.Code)
	}
	slotWashRecovered := readSlot("whitewash@example.invalid")
	if slotWashRecovered.IntegrityStatus != integrityStatusVerified || slotWashRecovered.IntegrityReason != "" {
		t.Fatalf("expected verified recovery, got %+v", slotWashRecovered)
	}
	if hasTamperAlert("whitewash@example.invalid") {
		t.Fatalf("client_integrity_tampered alert should clear after verified recovery")
	}

	// 6. Fail-Closed when readPolicy() fails: /v1/policy, /v1/check, and /v1/usage MUST ALL
	// return HTTP 503 + Retry-After: 5 and refuse to save usage snapshots.
	rFail := redeem("failclosed@example.invalid", 7)
	if rec := postProxied("/v1/policy", rFail.Upload, clientHello{Client: "agy", Version: "0.4.20", State: "sent", BinaryHash: rel0420.SHA256, ManifestOK: &okTrue}, hdr0420Valid, ""); rec.Code != http.StatusOK {
		t.Fatalf("failclosed setup policy got %d, want 200", rec.Code)
	}
	policyPath := filepath.Join(dir, "policy.json")
	if err := os.WriteFile(policyPath, []byte("{corrupt-policy-json"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, ep := range []struct {
		path string
		body any
	}{
		{"/v1/policy", clientHello{Client: "agy", Version: "0.4.20", State: "sent", BinaryHash: rel0420.SHA256, ManifestOK: &okTrue}},
		{"/v1/check", nil},
		{"/v1/usage", makeIntegrityTestSnapshot(now, rFail.Permit)},
	} {
		rec := postProxied(ep.path, rFail.Upload, ep.body, hdr0420Valid, "")
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "5" {
			t.Fatalf("readPolicy error on %s got %d retry-after=%q, want 503/5", ep.path, rec.Code, rec.Header().Get("Retry-After"))
		}
	}
	// Verify failclosed@example.invalid has NO usage saved during policy outage.
	repOutage, err := manager.service.report(manager.service.groups["Family-Harden"], now)
	if err != nil {
		t.Fatal(err)
	}
	for _, pool := range repOutage.Pools {
		for _, m := range pool.Members {
			if m.Name == "failclosed@example.invalid" && m.USD() > 0 {
				t.Fatalf("failclosed usage was written during readPolicy error: %+v", m)
			}
		}
	}
	// Restore policy.json and confirm /v1/usage recovers cleanly.
	if err := os.Remove(policyPath); err != nil {
		t.Fatal(err)
	}
	if rec := postProxied("/v1/usage", rFail.Upload, makeIntegrityTestSnapshot(now, rFail.Permit), hdr0420Valid, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("post-recovery /v1/usage got %d, want 204", rec.Code)
	}
}

func TestAllowNativeRemoteFlag(t *testing.T) {
	// Verify legacy single-slot authorization.slots() propagates AllowNativeRemote.
	legacySlots := (authorization{Upload: "legacy-tok", AllowNativeRemote: true}).slots()
	if len(legacySlots) != 1 || !legacySlots[0].AllowNativeRemote {
		t.Fatalf("legacy authorization.slots() did not propagate AllowNativeRemote: %+v", legacySlots)
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetReleasePublicKey(hex.EncodeToString(pub))

	rel0420 := writeSignedReleaseFixture(t, dir, "0.4.20", []byte("official-agy-0.4.20-native-remote"), priv)
	manifestHash0420Bytes := sha256.Sum256([]byte("canonical-manifest-0.4.20-native-remote"))
	manifestHash0420 := hex.EncodeToString(manifestHash0420Bytes[:])
	manifestSig0420 := hex.EncodeToString(ed25519.Sign(priv, manifestSignMessage("agy", "0.4.20", rel0420.SHA256, manifestHash0420)))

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
			t.Fatalf("admin %s failed: %d %s", body, rec.Code, rec.Body.String())
		}
		var out AdminResult
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	agentInviteCall := func(body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/agent/invites", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode agent invite resp (%d %s): %v", rec.Code, rec.Body.String(), err)
		}
		return rec.Code, out
	}

	adminCall(`{"action":"create","name":"Family-NativeRemote","revision":0}`)
	members := []string{
		"unauth-magpie@example.invalid",
		"unauth-plus@example.invalid",
		"auth-agent-magpie@example.invalid",
		"auth-agy-then-spoof@example.invalid",
		"existing-magpie@example.invalid",
		"existing-plus@example.invalid",
		"loopback-new@example.invalid",
	}
	for i, email := range members {
		adminCall(`{"action":"add","email":"` + email + `","source":"direct","intent":"renew","revision":` + strconvFormatInt(int64(i+1)) + `,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`)
	}
	manager.service.Now = func() time.Time { return now }
	rev := len(members) + 1

	redeemCode := func(email, code string, idx int) redemption {
		t.Helper()
		proof := identityTag(code[:64], email)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+proof)
		req.Header.Set(edgeProxyHeader, edgeMemberProxy)
		req.Header.Set("X-Real-IP", "198.51.100."+strconvFormatInt(int64(200+idx)))
		req.Header.Set("X-Forwarded-For", "198.51.100."+strconvFormatInt(int64(200+idx)))
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("redeem %s failed: %d", email, rec.Code)
		}
		var out redemption
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	postReq := func(path, token string, body any, hdrs map[string]string, remoteAddr string, proxied bool) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496"+path, bytes.NewReader(raw))
		if remoteAddr != "" {
			req.RemoteAddr = remoteAddr
		} else {
			req.RemoteAddr = "127.0.0.1:50001"
		}
		if proxied {
			req.Header.Set(edgeProxyHeader, edgeMemberProxy)
			req.Header.Set("X-Real-IP", "198.51.100.88")
			req.Header.Set("X-Forwarded-For", "198.51.100.88")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		return rec
	}

	readSlot := func(email string) deviceAccess {
		t.Helper()
		records, unlock, err := manager.service.lockAccess()
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		slots := records[personID("Family-NativeRemote", email)].slots()
		if len(slots) == 0 {
			t.Fatalf("no slot for %s", email)
		}
		return slots[0]
	}

	// 1. Default brand-new slots (allowNativeRemote omitted/false) MUST reject non-loopback
	// (proxied and public-IP) /v1/policy claiming "magpie" or "magpie-plus" with 403 +
	// X-Magpie-Integrity: rejected, keep Client & PlusVersion empty, and block subsequent
	// headerless /v1/check & /v1/usage with zero ledger writes.
	invUnauthMagpie := adminCall(`{"action":"invite","email":"unauth-magpie@example.invalid","revision":` + strconvFormatInt(int64(rev)) + `}`)
	if invUnauthMagpie.AllowNativeRemote {
		t.Fatalf("default admin invite should have AllowNativeRemote=false")
	}
	rUnauthMagpie := redeemCode("unauth-magpie@example.invalid", invUnauthMagpie.Invite, 1)
	if rec := postReq("/v1/policy", rUnauthMagpie.Upload, clientHello{Client: "magpie", Version: "1.2.5", State: "sent"}, nil, "", true); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("unauthorized proxied magpie /v1/policy got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	slotUM := readSlot("unauth-magpie@example.invalid")
	if slotUM.Client != "" || slotUM.PlusVersion != "" || slotUM.IntegrityStatus != integrityStatusTampered || slotUM.IntegrityRejectCount != 1 {
		t.Fatalf("unauthorized magpie slot state unexpected: %+v", slotUM)
	}
	if rec := postReq("/v1/check", rUnauthMagpie.Upload, nil, nil, "", true); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("unauthorized magpie post-reject /v1/check got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := postReq("/v1/usage", rUnauthMagpie.Upload, makeIntegrityTestSnapshot(now, rUnauthMagpie.Permit), nil, "", true); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("unauthorized magpie post-reject /v1/usage got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}

	invUnauthPlus := adminCall(`{"action":"invite","email":"unauth-plus@example.invalid","revision":` + strconvFormatInt(int64(rev)) + `}`)
	rUnauthPlus := redeemCode("unauth-plus@example.invalid", invUnauthPlus.Invite, 2)
	if rec := postReq("/v1/policy", rUnauthPlus.Upload, clientHello{Client: "magpie-plus", Version: "0.2.1", State: "sent"}, nil, "203.0.113.77:44321", false); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("unauthorized public-IP magpie-plus /v1/policy got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	slotUP := readSlot("unauth-plus@example.invalid")
	if slotUP.Client != "" || slotUP.PlusVersion != "" || slotUP.IntegrityStatus != integrityStatusTampered || slotUP.IntegrityRejectCount != 1 {
		t.Fatalf("unauthorized magpie-plus slot state unexpected: %+v", slotUP)
	}
	if rec := postReq("/v1/check", rUnauthPlus.Upload, nil, nil, "203.0.113.77:44321", false); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("unauthorized magpie-plus post-reject /v1/check got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := postReq("/v1/usage", rUnauthPlus.Upload, makeIntegrityTestSnapshot(now, rUnauthPlus.Permit), nil, "203.0.113.77:44321", false); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("unauthorized magpie-plus post-reject /v1/usage got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	repUnauth, err := manager.service.report(manager.service.groups["Family-NativeRemote"], now)
	if err != nil {
		t.Fatal(err)
	}
	if len(repUnauth.Pools) != 0 {
		t.Fatalf("unauthorized native remote usage must not write ledger snapshots, got pools=%+v", repUnauth.Pools)
	}

	// 2. Agent API /v1/agent/invites: dryRun preview & formal issue echo allowNativeRemote;
	// action=revoke rejects allowNativeRemote=true with 400 validation_error.
	statusRevokeBad, _ := agentInviteCall(`{"action":"revoke","email":"auth-agent-magpie@example.invalid","allowNativeRemote":true}`)
	if statusRevokeBad != http.StatusBadRequest {
		t.Fatalf("agent revoke with allowNativeRemote=true got %d, want 400", statusRevokeBad)
	}
	statusDryDefault, dryDefaultResp := agentInviteCall(`{"action":"issue","email":"auth-agent-magpie@example.invalid","dryRun":true}`)
	if statusDryDefault != http.StatusOK {
		t.Fatalf("agent default dryRun got %d: %+v", statusDryDefault, dryDefaultResp)
	}
	dryDefaultData := dryDefaultResp["data"].(map[string]any)
	if dryDefaultData["diff"].(map[string]any)["allowNativeRemote"] != false || dryDefaultData["preview"].(map[string]any)["allowNativeRemote"] != false {
		t.Fatalf("agent default dryRun did not echo allowNativeRemote=false: %+v", dryDefaultData)
	}
	statusDryAuth, dryAuthResp := agentInviteCall(`{"action":"issue","email":"auth-agent-magpie@example.invalid","allowNativeRemote":true,"dryRun":true}`)
	if statusDryAuth != http.StatusOK {
		t.Fatalf("agent allowNativeRemote dryRun got %d: %+v", statusDryAuth, dryAuthResp)
	}
	dryAuthData := dryAuthResp["data"].(map[string]any)
	if dryAuthData["diff"].(map[string]any)["allowNativeRemote"] != true || dryAuthData["preview"].(map[string]any)["allowNativeRemote"] != true {
		t.Fatalf("agent allowNativeRemote dryRun did not echo allowNativeRemote=true: %+v", dryAuthData)
	}
	statusIssueAuth, issueAuthResp := agentInviteCall(`{"action":"issue","email":"auth-agent-magpie@example.invalid","allowNativeRemote":true}`)
	if statusIssueAuth != http.StatusOK {
		t.Fatalf("agent allowNativeRemote issue got %d: %+v", statusIssueAuth, issueAuthResp)
	}
	issueAuthData := issueAuthResp["data"].(map[string]any)
	if issueAuthData["allowNativeRemote"] != true {
		t.Fatalf("agent issue response did not echo allowNativeRemote=true: %+v", issueAuthData)
	}
	rAgentAuth := redeemCode("auth-agent-magpie@example.invalid", issueAuthData["inviteCode"].(string), 3)
	if rec := postReq("/v1/policy", rAgentAuth.Upload, clientHello{Client: "magpie", Version: "1.2.5", State: "sent"}, nil, "", true); rec.Code != http.StatusOK {
		t.Fatalf("agent-authorized magpie /v1/policy got %d hdr=%q, want 200", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := postReq("/v1/check", rAgentAuth.Upload, nil, nil, "", true); rec.Code != http.StatusOK {
		t.Fatalf("agent-authorized magpie /v1/check got %d hdr=%q, want 200", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := postReq("/v1/usage", rAgentAuth.Upload, makeIntegrityTestSnapshot(now, rAgentAuth.Permit), nil, "", true); rec.Code != http.StatusNoContent {
		t.Fatalf("agent-authorized magpie /v1/usage got %d hdr=%q, want 204", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	slotAA := readSlot("auth-agent-magpie@example.invalid")
	if !slotAA.AllowNativeRemote || slotAA.Client != "magpie" || slotAA.IntegrityStatus != "" {
		t.Fatalf("agent-authorized slot state unexpected: %+v", slotAA)
	}

	// 3. Even if allowNativeRemote=true was granted, once a slot binds to agy >= 0.4.6,
	// spoofing magpie over non-loopback MUST still be hard-rejected (slotRequiresAgyIntegrity takes precedence).
	invAgyThenSpoof := adminCall(`{"action":"invite","email":"auth-agy-then-spoof@example.invalid","allowNativeRemote":true,"revision":` + strconvFormatInt(int64(rev)) + `}`)
	rAgyThenSpoof := redeemCode("auth-agy-then-spoof@example.invalid", invAgyThenSpoof.Invite, 4)
	okTrue := true
	hdr0420Valid := map[string]string{
		hdrClientVersion:      "0.4.20",
		hdrClientHash:         rel0420.SHA256,
		hdrClientManifestHash: manifestHash0420,
		hdrClientManifestSig:  manifestSig0420,
	}
	if rec := postReq("/v1/policy", rAgyThenSpoof.Upload, clientHello{Client: "agy", Version: "0.4.20", State: "sent", BinaryHash: rel0420.SHA256, ManifestOK: &okTrue}, hdr0420Valid, "", true); rec.Code != http.StatusOK {
		t.Fatalf("initial agy 0.4.20 /v1/policy got %d, want 200", rec.Code)
	}
	if rec := postReq("/v1/policy", rAgyThenSpoof.Upload, clientHello{Client: "magpie", Version: "1.2.5", State: "sent"}, nil, "", true); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("agy-bound slot spoofing magpie despite allowNativeRemote=true got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}

	// 4. Upgrade compatibility: pre-existing native-bound slots (Client=="magpie" or
	// Client=="" && PlusVersion!="") with AllowNativeRemote==false MUST continue working
	// over non-loopback /v1/policy, /v1/check, and /v1/usage.
	invExMagpie := adminCall(`{"action":"invite","email":"existing-magpie@example.invalid","revision":` + strconvFormatInt(int64(rev)) + `}`)
	rExMagpie := redeemCode("existing-magpie@example.invalid", invExMagpie.Invite, 5)
	invExPlus := adminCall(`{"action":"invite","email":"existing-plus@example.invalid","revision":` + strconvFormatInt(int64(rev)) + `}`)
	rExPlus := redeemCode("existing-plus@example.invalid", invExPlus.Invite, 6)
	records, unlock, err := manager.service.lockAccess()
	if err != nil {
		t.Fatal(err)
	}
	pidEM := personID("Family-NativeRemote", "existing-magpie@example.invalid")
	slotsEM := records[pidEM].slots()
	slotsEM[0].Client = "magpie"
	slotsEM[0].Version = "1.2.5"
	slotsEM[0].AllowNativeRemote = false
	recEM := records[pidEM]
	recEM.setDevices(slotsEM)
	records[pidEM] = recEM

	pidEP := personID("Family-NativeRemote", "existing-plus@example.invalid")
	slotsEP := records[pidEP].slots()
	slotsEP[0].Client = ""
	slotsEP[0].PlusVersion = "0.2.1"
	slotsEP[0].AllowNativeRemote = false
	recEP := records[pidEP]
	recEP.setDevices(slotsEP)
	records[pidEP] = recEP
	if err := manager.service.storeAccess(records); err != nil {
		unlock()
		t.Fatal(err)
	}
	unlock()

	if rec := postReq("/v1/policy", rExMagpie.Upload, clientHello{Client: "magpie", Version: "1.2.5", State: "sent"}, nil, "", true); rec.Code != http.StatusOK {
		t.Fatalf("pre-existing magpie /v1/policy got %d hdr=%q, want 200", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := postReq("/v1/check", rExMagpie.Upload, nil, nil, "", true); rec.Code != http.StatusOK {
		t.Fatalf("pre-existing magpie /v1/check got %d, want 200", rec.Code)
	}
	if rec := postReq("/v1/usage", rExMagpie.Upload, makeIntegrityTestSnapshot(now, rExMagpie.Permit), nil, "", true); rec.Code != http.StatusNoContent {
		t.Fatalf("pre-existing magpie /v1/usage got %d, want 204", rec.Code)
	}

	if rec := postReq("/v1/policy", rExPlus.Upload, clientHello{Client: "magpie-plus", Version: "0.2.1", State: "sent"}, nil, "", true); rec.Code != http.StatusOK {
		t.Fatalf("pre-existing magpie-plus /v1/policy got %d hdr=%q, want 200", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := postReq("/v1/check", rExPlus.Upload, nil, nil, "", true); rec.Code != http.StatusOK {
		t.Fatalf("pre-existing magpie-plus /v1/check got %d, want 200", rec.Code)
	}
	if rec := postReq("/v1/usage", rExPlus.Upload, makeIntegrityTestSnapshot(now, rExPlus.Permit), nil, "", true); rec.Code != http.StatusNoContent {
		t.Fatalf("pre-existing magpie-plus /v1/usage got %d, want 204", rec.Code)
	}

	// 5. Direct-loopback (no proxy headers) brand-new slot with AllowNativeRemote==false
	// MUST still succeed for magpie-plus handshake and usage upload.
	invLoopback := adminCall(`{"action":"invite","email":"loopback-new@example.invalid","revision":` + strconvFormatInt(int64(rev)) + `}`)
	rLoopback := redeemCode("loopback-new@example.invalid", invLoopback.Invite, 7)
	if rec := postReq("/v1/policy", rLoopback.Upload, clientHello{Client: "magpie-plus", Version: "0.2.1", State: "sent"}, nil, "127.0.0.1:50001", false); rec.Code != http.StatusOK {
		t.Fatalf("direct-loopback brand-new magpie-plus /v1/policy got %d, want 200", rec.Code)
	}
	if rec := postReq("/v1/check", rLoopback.Upload, nil, nil, "127.0.0.1:50001", false); rec.Code != http.StatusOK {
		t.Fatalf("direct-loopback brand-new magpie-plus /v1/check got %d, want 200", rec.Code)
	}
	if rec := postReq("/v1/usage", rLoopback.Upload, makeIntegrityTestSnapshot(now, rLoopback.Permit), nil, "127.0.0.1:50001", false); rec.Code != http.StatusNoContent {
		t.Fatalf("direct-loopback brand-new magpie-plus /v1/usage got %d, want 204", rec.Code)
	}

	// 6. POST /v1/admin MUST explicitly reject allowNativeRemote=true for non-invite actions
	// (matching /v1/agent/invites validation_error behavior).
	for _, tc := range []struct {
		name string
		body string
	}{
		{"revoke", `{"action":"revoke","email":"loopback-new@example.invalid","allowNativeRemote":true,"revision":` + strconvFormatInt(int64(rev)) + `}`},
		{"list", `{"action":"list","allowNativeRemote":true}`},
	} {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", bytes.NewBufferString(tc.body))
		req.RemoteAddr = "127.0.0.1:41001"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Accept", adminMediaType)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST /v1/admin %s with allowNativeRemote=true got %d (%s), want 400", tc.name, rec.Code, rec.Body.String())
		}
		var errBody struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
			t.Fatalf("decode admin error response for %s: %v", tc.name, err)
		}
		if errBody.Error.Code != "validation_error" || !strings.Contains(errBody.Error.Message, "allowNativeRemote") {
			t.Fatalf("POST /v1/admin %s unexpected error payload: %+v", tc.name, errBody)
		}
	}
}
