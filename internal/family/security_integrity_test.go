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

func writeSignedReleaseFixture(t *testing.T, dir, version string, payload []byte, priv ed25519.PrivateKey) updateRelease {
	t.Helper()
	agyDir := filepath.Join(dir, "updates", "agy")
	if err := os.MkdirAll(agyDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agyDir, version+".exe"), payload, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sum[:])
	msg := releaseSignMessage("agy", version, int64(len(payload)), sumHex)
	sigHex := hex.EncodeToString(ed25519.Sign(priv, msg))
	rel := updateRelease{
		Client:    "agy",
		Version:   version,
		SHA256:    sumHex,
		Size:      int64(len(payload)),
		Signature: sigHex,
	}
	raw, err := json.Marshal(rel)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agyDir, version+".json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return rel
}

func TestDirectLoopbackGuard(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Seed a family and one member so /v1/report goes through Server.serve too.
	doAdmin := func(addr string, headers map[string]string, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", strings.NewReader(body))
		req.RemoteAddr = addr
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		return rec
	}

	if rec := doAdmin("127.0.0.1:50001", nil, `{"action":"create","name":"Family-A","revision":0}`); rec.Code != 200 {
		t.Fatalf("direct loopback create failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doAdmin("127.0.0.1:50001", nil, `{"action":"add","email":"alice@example.invalid","source":"direct","intent":"renew","revision":1,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`); rec.Code != 200 {
		t.Fatalf("direct loopback add failed: %d %s", rec.Code, rec.Body.String())
	}

	proxyCases := []struct {
		name    string
		addr    string
		headers map[string]string
	}{
		{"non_loopback_ipv4", "203.0.113.9:44321", nil},
		{"non_loopback_ipv6", "[2001:db8::1]:44321", nil},
		{"x_forwarded_for", "127.0.0.1:50001", map[string]string{"X-Forwarded-For": "203.0.113.9"}},
		{"x_real_ip", "127.0.0.1:50001", map[string]string{"X-Real-IP": "203.0.113.9"}},
		{"forwarded", "127.0.0.1:50001", map[string]string{"Forwarded": "for=203.0.113.9"}},
		{"x_forwarded_host", "127.0.0.1:50001", map[string]string{"X-Forwarded-Host": "example.invalid"}},
		{"x_forwarded_proto", "127.0.0.1:50001", map[string]string{"X-Forwarded-Proto": "https"}},
		{"via", "127.0.0.1:50001", map[string]string{"Via": "1.1 nginx"}},
		{"x_magpie_edge", "127.0.0.1:50001", map[string]string{"X-Magpie-Edge": "member-proxy"}},
	}

	endpoints := []struct {
		method string
		path   string
		token  string
		body   string
	}{
		{http.MethodPost, "/v1/admin", manager.key, `{"action":"list"}`},
		{http.MethodGet, "/v1/admin/reports", manager.key, ""},
		{http.MethodGet, "/v1/agent/overview", manager.key, ""},
		{http.MethodGet, "/v1/report", viewerKey(manager.key), ""},
	}

	for _, ep := range endpoints {
		// Verify direct loopback succeeds.
		okReq := httptest.NewRequest(ep.method, "http://127.0.0.1:3496"+ep.path, strings.NewReader(ep.body))
		okReq.RemoteAddr = "127.0.0.1:50001"
		okReq.Header.Set("Authorization", "Bearer "+ep.token)
		if ep.body != "" {
			okReq.Header.Set("Content-Type", "application/json")
			okReq.Header.Set("Accept", adminMediaType)
		}
		okRec := httptest.NewRecorder()
		manager.ServeHTTP(okRec, okReq)
		if okRec.Code != http.StatusOK {
			t.Fatalf("direct loopback %s %s got %d, want 200", ep.method, ep.path, okRec.Code)
		}

		// Verify every non-loopback or proxied request is rejected with 403 even with valid token.
		for _, tc := range proxyCases {
			req := httptest.NewRequest(ep.method, "http://127.0.0.1:3496"+ep.path, strings.NewReader(ep.body))
			req.RemoteAddr = tc.addr
			req.Header.Set("Authorization", "Bearer "+ep.token)
			if ep.body != "" {
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", adminMediaType)
			}
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			manager.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s %s case %s: got %d, want 403 (body=%s)", ep.method, ep.path, tc.name, rec.Code, rec.Body.String())
			}
		}
	}
}

func TestRateLimitingAndInviteIdempotencyTTL(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	callAdmin := func(body string, key string, addr string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", strings.NewReader(body))
		req.RemoteAddr = addr
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		return rec
	}

	if rec := callAdmin(`{"action":"create","name":"Family-RL","revision":0}`, manager.key, "127.0.0.1:50001"); rec.Code != 200 {
		t.Fatalf("create failed: %d", rec.Code)
	}
	if rec := callAdmin(`{"action":"add","email":"bob@example.invalid","source":"direct","intent":"renew","revision":1,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`, manager.key, "127.0.0.1:50001"); rec.Code != 200 {
		t.Fatalf("add failed: %d", rec.Code)
	}
	manager.service.Now = func() time.Time { return now }

	// 1. /v1/redeem limit: 5/min per proxied X-Real-IP, 6th -> 429 Retry-After: 60.
	bogusTok := strings.Repeat("a", 64)
	for i := 0; i < 5; i++ {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("X-Magpie-Edge", "member-proxy")
		req.Header.Set("X-Real-IP", "198.51.100.10")
		req.Header.Set("Authorization", "Bearer "+bogusTok)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("redeem attempt %d got %d, want 401", i+1, rec.Code)
		}
	}
	req6 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
	req6.RemoteAddr = "127.0.0.1:50001"
	req6.Header.Set("X-Magpie-Edge", "member-proxy")
	req6.Header.Set("X-Real-IP", "198.51.100.10")
	req6.Header.Set("Authorization", "Bearer "+bogusTok)
	rec6 := httptest.NewRecorder()
	manager.ServeHTTP(rec6, req6)
	if rec6.Code != http.StatusTooManyRequests || rec6.Header().Get("Retry-After") != "60" {
		t.Fatalf("6th redeem got %d Retry-After=%q, want 429/60", rec6.Code, rec6.Header().Get("Retry-After"))
	}
	// Distinct IP is not blocked.
	reqOther := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
	reqOther.RemoteAddr = "127.0.0.1:50001"
	reqOther.Header.Set("X-Magpie-Edge", "member-proxy")
	reqOther.Header.Set("X-Real-IP", "198.51.100.11")
	reqOther.Header.Set("Authorization", "Bearer "+bogusTok)
	recOther := httptest.NewRecorder()
	manager.ServeHTTP(recOther, reqOther)
	if recOther.Code != http.StatusUnauthorized {
		t.Fatalf("distinct IP redeem got %d, want 401", recOther.Code)
	}

	// 2. Member failed-auth limit: 20/min -> 21st returns 429 before lockAccess.
	for i := 0; i < 20; i++ {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/check", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("X-Magpie-Edge", "member-proxy")
		req.Header.Set("X-Real-IP", "198.51.100.20")
		req.Header.Set("Authorization", "Bearer "+bogusTok)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("member auth fail %d got %d, want 401", i+1, rec.Code)
		}
	}
	req21 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/usage", bytes.NewReader([]byte(`{}`)))
	req21.RemoteAddr = "127.0.0.1:50001"
	req21.Header.Set("X-Magpie-Edge", "member-proxy")
	req21.Header.Set("X-Real-IP", "198.51.100.20")
	req21.Header.Set("Authorization", "Bearer "+bogusTok)
	rec21 := httptest.NewRecorder()
	manager.ServeHTTP(rec21, req21)
	if rec21.Code != http.StatusTooManyRequests {
		t.Fatalf("21st member req got %d, want 429", rec21.Code)
	}

	// 3. Invite idempotency TTL is capped to invite TTL (15m default, not 24h)
	//    and <= 24h when custom TTL is 72h.
	issueViaAgent := func(idempKey string, extra string) {
		body := `{"action":"issue","customerId":"1","idempotencyKey":"` + idempKey + `"` + extra + `}`
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/agent/invites", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("agent invite (%s) failed: %d %s", idempKey, rec.Code, rec.Body.String())
		}
	}
	issueViaAgent("inv-15m", "")
	issueViaAgent("inv-72h", `,"ttl":"72h"`)
	rawIdemp, err := os.ReadFile(agentIdempotencyPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	var idempRecs []agentIdempotencyRecord
	if err := json.Unmarshal(rawIdemp, &idempRecs); err != nil {
		t.Fatal(err)
	}
	byKey := map[string]agentIdempotencyRecord{}
	for _, r := range idempRecs {
		byKey[r.Key] = r
	}
	if got := byKey["inv-15m"].ExpiresAt - byKey["inv-15m"].CreatedAt; got != 900 {
		t.Fatalf("default 15m invite idempotency TTL = %ds, want 900s", got)
	}
	if got := byKey["inv-72h"].ExpiresAt - byKey["inv-72h"].CreatedAt; got != int64(agentIdempotencyTTL/time.Second) {
		t.Fatalf("72h invite idempotency TTL = %ds, want capped 86400s", got)
	}

	// 4. Admin invalid bearer rate limit: 10/min -> 11th returns 429.
	for i := 0; i < 10; i++ {
		rec := callAdmin(`{"action":"list"}`, bogusTok, "127.0.0.1:50002")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("admin bad auth %d got %d, want 403", i+1, rec.Code)
		}
	}
	rec11 := callAdmin(`{"action":"list"}`, bogusTok, "127.0.0.1:50002")
	if rec11.Code != http.StatusTooManyRequests {
		t.Fatalf("11th admin bad auth got %d, want 429", rec11.Code)
	}
}

func TestClientIntegrityPolicy(t *testing.T) {
	dir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetReleasePublicKey(pubHex)

	// Publish signed official releases: legacy 0.4.5 and current 0.4.6.
	rel045 := writeSignedReleaseFixture(t, dir, "0.4.5", []byte("official-agy-0.4.5-binary"), priv)
	rel046 := writeSignedReleaseFixture(t, dir, "0.4.6", []byte("official-agy-0.4.6-binary"), priv)
	_ = rel045

	manifestHash046Bytes := sha256.Sum256([]byte("canonical-manifest-0.4.6"))
	manifestHash046 := hex.EncodeToString(manifestHash046Bytes[:])
	manifestSig046 := hex.EncodeToString(ed25519.Sign(priv, manifestSignMessage("agy", "0.4.6", rel046.SHA256, manifestHash046)))

	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)

	adminCall := func(body string) AdminResult {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("admin call failed: %d %s", rec.Code, rec.Body.String())
		}
		var out AdminResult
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	adminCall(`{"action":"create","name":"Family-Int","revision":0}`)
	adminCall(`{"action":"add","email":"verified@example.invalid","source":"direct","intent":"renew","revision":1,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`)
	adminCall(`{"action":"add","email":"legacy@example.invalid","source":"direct","intent":"renew","revision":2,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`)
	adminCall(`{"action":"add","email":"tampered@example.invalid","source":"direct","intent":"renew","revision":3,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`)
	adminCall(`{"action":"add","email":"plus@example.invalid","source":"direct","intent":"renew","revision":4,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`)
	manager.service.Now = func() time.Time { return now }

	redeemUser := func(email, label string, rev int, ip string) redemption {
		t.Helper()
		res := adminCall(`{"action":"invite","email":"` + email + `","deviceLabel":"` + label + `","revision":` + string(rune('0'+rev)) + `}`)
		proof := identityTag(res.Invite[:64], email)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("X-Magpie-Edge", "member-proxy")
		req.Header.Set("X-Real-IP", ip)
		req.Header.Set("Authorization", "Bearer "+proof)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("redeem %s failed: %d", email, rec.Code)
		}
		var out redemption
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	rVerified := redeemUser("verified@example.invalid", "Win-Official", 5, "198.51.100.31")
	rLegacy := redeemUser("legacy@example.invalid", "Win-Legacy", 5, "198.51.100.32")
	rTampered := redeemUser("tampered@example.invalid", "Win-Tampered", 5, "198.51.100.33")
	rPlus := redeemUser("plus@example.invalid", "Plus-Desktop", 5, "198.51.100.34")

	postJSON := func(path, token string, body any, headers map[string]string) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496"+path, bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		return rec
	}

	makeSnap := func(p Permit) Snapshot {
		used := 10.0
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
				AtRead: 5.0,
				Amount: Amount{Input: 3.0, Output: 2.0, Incomplete: true},
			}},
		}
	}

	// 1. Official signed 0.4.6 -> 200 on /v1/policy, 200 on /v1/check, 204 on /v1/usage, status = verified.
	okHdrs := map[string]string{
		hdrClientVersion:      "0.4.6",
		hdrClientHash:         rel046.SHA256,
		hdrClientManifestHash: manifestHash046,
		hdrClientManifestSig:  manifestSig046,
	}
	okTrue := true
	if rec := postJSON("/v1/policy", rVerified.Upload, clientHello{Client: "agy", Version: "0.4.6", State: "sent", BinaryHash: rel046.SHA256, ManifestOK: &okTrue}, okHdrs); rec.Code != 200 {
		t.Fatalf("official 0.4.6 policy got %d, want 200", rec.Code)
	}
	if rec := postJSON("/v1/check", rVerified.Upload, nil, okHdrs); rec.Code != 200 {
		t.Fatalf("official 0.4.6 check got %d, want 200", rec.Code)
	}
	if rec := postJSON("/v1/usage", rVerified.Upload, makeSnap(rVerified.Permit), okHdrs); rec.Code != http.StatusNoContent {
		t.Fatalf("official 0.4.6 usage got %d, want 204", rec.Code)
	}

	// 2. Historical official legacy 0.4.5 (no hash headers) -> 200/204, status = legacy.
	if rec := postJSON("/v1/policy", rLegacy.Upload, clientHello{Client: "agy", Version: "0.4.5", State: "sent"}, nil); rec.Code != 200 {
		t.Fatalf("legacy 0.4.5 policy got %d, want 200", rec.Code)
	}
	if rec := postJSON("/v1/usage", rLegacy.Upload, makeSnap(rLegacy.Permit), nil); rec.Code != http.StatusNoContent {
		t.Fatalf("legacy 0.4.5 usage got %d, want 204", rec.Code)
	}

	// 3. Tampered / unofficial 0.4.6 -> HARD REJECT 403 + X-Magpie-Integrity: rejected + persisted tampered!
	badHash := strings.Repeat("f", 64)
	badHdrs := map[string]string{
		hdrClientVersion:      "0.4.6",
		hdrClientHash:         badHash,
		hdrClientManifestHash: manifestHash046,
		hdrClientManifestSig:  manifestSig046,
	}
	if rec := postJSON("/v1/policy", rTampered.Upload, clientHello{Client: "agy", Version: "0.4.6", State: "sent", BinaryHash: badHash}, badHdrs); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("tampered 0.4.6 policy got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := postJSON("/v1/usage", rTampered.Upload, makeSnap(rTampered.Permit), badHdrs); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("tampered 0.4.6 usage got %d hdr=%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	// Missing headers claiming 0.4.6 also rejected.
	if rec := postJSON("/v1/policy", rTampered.Upload, clientHello{Client: "agy", Version: "0.4.6", State: "sent"}, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("0.4.6 without hash headers got %d, want 403", rec.Code)
	}
	// Modified local plugin file (manifestOk=false) even with valid binary hash also rejected.
	okFalse := false
	if rec := postJSON("/v1/policy", rTampered.Upload, clientHello{Client: "agy", Version: "0.4.6", State: "sent", BinaryHash: rel046.SHA256, ManifestOK: &okFalse, ManifestIssues: []string{"hooks.json"}}, okHdrs); rec.Code != http.StatusForbidden {
		t.Fatalf("manifestOk=false got %d, want 403", rec.Code)
	}

	// 4. magpie-plus built-in desktop uploader is exempt.
	if rec := postJSON("/v1/policy", rPlus.Upload, clientHello{Client: "magpie-plus", Version: "0.1.6651", State: "sent"}, nil); rec.Code != 200 {
		t.Fatalf("magpie-plus policy got %d, want 200", rec.Code)
	}
	if rec := postJSON("/v1/usage", rPlus.Upload, makeSnap(rPlus.Permit), nil); rec.Code != http.StatusNoContent {
		t.Fatalf("magpie-plus usage got %d, want 204", rec.Code)
	}

	// 5. Verify AdminResult, AdminReports, and /v1/agent/alerts reflect exact statuses.
	list := adminCall(`{"action":"list"}`)
	if got := list.Clients["verified@example.invalid"].IntegrityStatus; got != integrityStatusVerified {
		t.Fatalf("verified client IntegrityStatus = %q, want verified", got)
	}
	if got := list.Clients["legacy@example.invalid"].IntegrityStatus; got != integrityStatusLegacy {
		t.Fatalf("legacy client IntegrityStatus = %q, want legacy", got)
	}
	if got := list.Clients["tampered@example.invalid"].IntegrityStatus; got != integrityStatusTampered {
		t.Fatalf("tampered client IntegrityStatus = %q, want tampered", got)
	}
	if got := list.Clients["tampered@example.invalid"].IntegrityRejectCount; got < 4 {
		t.Fatalf("tampered client IntegrityRejectCount = %d, want >= 4", got)
	}
	if got := list.Clients["plus@example.invalid"].IntegrityStatus; got != "" {
		t.Fatalf("magpie-plus IntegrityStatus = %q, want empty (exempt)", got)
	}

	// Verify /v1/agent/alerts emits high-severity client_integrity_tampered ONLY for tampered@.
	alertReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3496/v1/agent/alerts", nil)
	alertReq.RemoteAddr = "127.0.0.1:50001"
	alertReq.Header.Set("Authorization", "Bearer "+manager.key)
	alertRec := httptest.NewRecorder()
	manager.ServeHTTP(alertRec, alertReq)
	if alertRec.Code != 200 {
		t.Fatalf("agent alerts failed: %d %s", alertRec.Code, alertRec.Body.String())
	}
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Items []agentAlert `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(alertRec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	tamperAlerts := 0
	for _, a := range env.Data.Items {
		if a.Code == "client_integrity_tampered" {
			if a.Severity != "high" {
				t.Fatalf("tamper alert severity = %q, want high", a.Severity)
			}
			tamperAlerts++
		}
	}
	if tamperAlerts != 1 {
		t.Fatalf("expected exactly 1 client_integrity_tampered alert, got %d (items=%+v)", tamperAlerts, env.Data.Items)
	}
}
