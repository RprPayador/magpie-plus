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

	// Even if a proxied caller sends a magpie-plus policy hello first, proxied
	// headerless /v1/check and /v1/usage on an agy 0.4.8 slot MUST stay 403.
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
	if spoofRec.Code != http.StatusOK {
		t.Fatalf("setup spoof magpie-plus policy got %d, want 200", spoofRec.Code)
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

	if slot.IntegrityStatus != integrityStatusTampered {
		t.Fatalf("slot IntegrityStatus = %q, want %q", slot.IntegrityStatus, integrityStatusTampered)
	}
	if slot.IntegrityRejectCount != len(proxyCases)*2 {
		t.Fatalf("slot IntegrityRejectCount = %d, want %d", slot.IntegrityRejectCount, len(proxyCases)*2)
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
