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
