package family

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCustomInviteTTL(t *testing.T) {
	env := newAgentTestEnv(t)
	now := env.now()

	// Seed a family and a customer.
	rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{
		"name": "Ultra-TTL",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create family failed: %d %s", rw.Code, rw.Body.String())
	}
	const email = "member-ttl@example.invalid"
	rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email":      email,
		"salutation": "TestMember",
		"family":     "Ultra-TTL",
		"order": map[string]any{
			"start":   "2026-12-21",
			"end":     "2027-01-21",
			"fen":     19900,
			"product": "Ultra月卡",
		},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create customer failed: %d %s", rw.Code, rw.Body.String())
	}
	env.bindClock()

	redeemSeq := 1
	redeem := func(code, login string) *httptest.ResponseRecorder {
		t.Helper()
		redeemSeq++
		secret := code[:64]
		proof := identityTag(secret, login)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("X-Magpie-Edge", "member-proxy")
		req.Header.Set("X-Real-IP", fmt.Sprintf("198.51.100.%d", redeemSeq))
		req.Header.Set("Authorization", "Bearer "+proof)
		req.Header.Set("X-Magpie-Family-History", "allow")
		rec := httptest.NewRecorder()
		env.manager.ServeHTTP(rec, req)
		return rec
	}

	adminCall := func(payload map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+env.manager.key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		rec := httptest.NewRecorder()
		env.manager.ServeHTTP(rec, req)
		return rec
	}

	// 1. GET /v1/agent/schema documents ttl and ttlMinutes on /v1/agent/invites.
	rw, schResp := env.do(http.MethodGet, "/v1/agent/schema", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("schema failed: %d", rw.Code)
	}
	foundInvitesSchema := false
	for _, rawEp := range schResp["data"].(map[string]any)["endpoints"].([]any) {
		ep := rawEp.(map[string]any)
		if ep["path"] == "/v1/agent/invites" {
			foundInvitesSchema = true
			rb := ep["requestBody"].(map[string]any)
			if _, ok := rb["ttl"]; !ok {
				t.Fatalf("schema missing ttl field on /v1/agent/invites: %+v", rb)
			}
			if _, ok := rb["ttlMinutes"]; !ok {
				t.Fatalf("schema missing ttlMinutes field on /v1/agent/invites: %+v", rb)
			}
		}
	}
	if !foundInvitesSchema {
		t.Fatal("/v1/agent/invites not found in schema")
	}

	// 2. Dry-run with custom ttl: "12h" and ttlMinutes: 720 writes nothing and previews ~12h expiry.
	accessPath := filepath.Join(env.dir, "access.json")
	if _, err := os.Stat(accessPath); !os.IsNotExist(err) {
		t.Fatalf("expected no access.json before dryRun, err=%v", err)
	}
	for _, body := range []map[string]any{
		{"customerId": "1", "backfill7d": true, "ttl": "12h", "dryRun": true},
		{"customerId": "1", "backfill7d": true, "ttlMinutes": 720, "dryRun": true},
		{"customerId": "1", "backfill7d": true, "ttl": "12h", "ttlMinutes": 720, "dryRun": true},
	} {
		rw, resp := env.do(http.MethodPost, "/v1/agent/invites", body, nil, true)
		if rw.Code != http.StatusOK || resp["ok"] != true {
			t.Fatalf("dryRun %+v failed: %d %v", body, rw.Code, resp)
		}
		data := resp["data"].(map[string]any)
		if data["dryRun"] != true || data["wouldChange"] != true {
			t.Fatalf("unexpected dryRun envelope: %+v", data)
		}
		wantExp := now.Add(12 * time.Hour).UnixMilli()
		for _, section := range []string{"diff", "preview"} {
			m := data[section].(map[string]any)
			if int64(m["expiresAt"].(float64)) != wantExp {
				t.Fatalf("dryRun %s expiresAt=%v, want %d", section, m["expiresAt"], wantExp)
			}
			if int(m["ttlMinutes"].(float64)) != 720 || int(m["ttlSeconds"].(float64)) != 43200 {
				t.Fatalf("dryRun %s ttl mismatch: %+v", section, m)
			}
		}
	}
	if _, err := os.Stat(accessPath); !os.IsNotExist(err) {
		t.Fatalf("dryRun must not create access.json, err=%v", err)
	}

	// 3. Invalid TTL values rejected with 400 validation_error on BOTH endpoints.
	invalidPayloads := []map[string]any{
		{"ttl": "4m"},
		{"ttl": "4m59s"},
		{"ttl": "73h"},
		{"ttl": "72h1s"},
		{"ttl": "0s"},
		{"ttl": "-10m"},
		{"ttl": "not-a-duration"},
		{"ttlMinutes": -1},
		{"ttlMinutes": 4},
		{"ttlMinutes": 4321},
		{"ttl": "12h", "ttlMinutes": 60},
		{"ttl": "12h", "ttlMinutes": -5},
		{"ttl": "bad", "ttlMinutes": 720},
	}
	for _, extra := range invalidPayloads {
		agentBody := map[string]any{"customerId": "1"}
		for k, v := range extra {
			agentBody[k] = v
		}
		rw, resp := env.do(http.MethodPost, "/v1/agent/invites", agentBody, nil, true)
		if rw.Code != http.StatusBadRequest || resp["error"].(map[string]any)["code"] != "validation_error" {
			t.Fatalf("agent invalid TTL %+v: got %d %v, want 400 validation_error", extra, rw.Code, resp)
		}

		adminBody := map[string]any{"action": "invite", "revision": env.manager.currentRevision(), "email": email}
		for k, v := range extra {
			adminBody[k] = v
		}
		rec := adminCall(adminBody)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"validation_error"`) {
			t.Fatalf("admin invalid TTL %+v: got %d %s, want 400 validation_error", extra, rec.Code, rec.Body.String())
		}
	}

	// Revoke with TTL must also return 400 validation_error.
	rw, resp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"action":     "revoke",
		"customerId": "1",
		"ttl":        "12h",
	}, nil, true)
	if rw.Code != http.StatusBadRequest || resp["error"].(map[string]any)["code"] != "validation_error" {
		t.Fatalf("revoke with ttl should fail validation_error, got %d %v", rw.Code, resp)
	}

	// 4. Default omitted TTL (and 0 / "") -> 15m expiry on /v1/agent/invites.
	for _, body := range []map[string]any{
		{"customerId": "1"},
		{"customerId": "1", "ttl": "", "ttlMinutes": 0},
	} {
		rw, resp = env.do(http.MethodPost, "/v1/agent/invites", body, nil, true)
		if rw.Code != http.StatusOK {
			t.Fatalf("default issue %+v failed: %d %s", body, rw.Code, rw.Body.String())
		}
		data := resp["data"].(map[string]any)
		if int(data["ttlMinutes"].(float64)) != 15 || int(data["ttlSeconds"].(float64)) != 900 ||
			int64(data["expiresAt"].(float64)) != now.Add(15*time.Minute).UnixMilli() {
			t.Fatalf("unexpected default invite metadata: %+v", data)
		}
		defaultCode := data["inviteCode"].(string)
		// Expired at +15m
		env.clock.Store(now.Add(15 * time.Minute).UnixMilli())
		if rec := redeem(defaultCode, email); rec.Code != http.StatusUnauthorized {
			t.Fatalf("default invite redeemed at +15m: %d", rec.Code)
		}
		env.clock.Store(now.UnixMilli())
	}

	// 5. Boundary valid TTLs: 5m and 72h on /v1/agent/invites.
	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{"customerId": "1", "ttl": "5m"}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("5m issue failed: %d %s", rw.Code, rw.Body.String())
	}
	data5m := resp["data"].(map[string]any)
	if int(data5m["ttlMinutes"].(float64)) != 5 || int(data5m["ttlSeconds"].(float64)) != 300 ||
		int64(data5m["expiresAt"].(float64)) != now.Add(5*time.Minute).UnixMilli() {
		t.Fatalf("unexpected 5m metadata: %+v", data5m)
	}
	code5m := data5m["inviteCode"].(string)
	env.clock.Store(now.Add(5 * time.Minute).UnixMilli())
	if rec := redeem(code5m, email); rec.Code != http.StatusUnauthorized {
		t.Fatalf("5m invite redeemed at +5m: %d", rec.Code)
	}
	env.clock.Store(now.UnixMilli())

	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{"customerId": "1", "ttl": "72h"}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("72h issue failed: %d %s", rw.Code, rw.Body.String())
	}
	data72h := resp["data"].(map[string]any)
	if int(data72h["ttlMinutes"].(float64)) != 4320 || int(data72h["ttlSeconds"].(float64)) != 259200 ||
		int64(data72h["expiresAt"].(float64)) != now.Add(72*time.Hour).UnixMilli() {
		t.Fatalf("unexpected 72h metadata: %+v", data72h)
	}
	code72h := data72h["inviteCode"].(string)
	// Expired at +72h
	env.clock.Store(now.Add(72 * time.Hour).UnixMilli())
	if rec := redeem(code72h, email); rec.Code != http.StatusUnauthorized {
		t.Fatalf("72h invite redeemed at +72h: %d", rec.Code)
	}
	// Still valid at +71h59m
	env.clock.Store(now.Add(71*time.Hour + 59*time.Minute).UnixMilli())
	if rec := redeem(code72h, email); rec.Code != http.StatusOK {
		t.Fatalf("72h invite failed at +71h59m: %d", rec.Code)
	}
	env.clock.Store(now.UnixMilli())

	// 6. Live custom 12h invite via /v1/agent/invites (ttl: "12h"):
	//    - Works after 11h59m (well past default 15m)
	//    - Strictly bound to customer email (wrong email fails)
	//    - Strictly single-use (second redeem fails)
	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId": "1",
		"backfill7d": true,
		"ttl":        "12h",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("12h issue failed: %d %s", rw.Code, rw.Body.String())
	}
	data12h := resp["data"].(map[string]any)
	if int(data12h["ttlMinutes"].(float64)) != 720 || int(data12h["ttlSeconds"].(float64)) != 43200 ||
		int64(data12h["expiresAt"].(float64)) != now.Add(12*time.Hour).UnixMilli() {
		t.Fatalf("unexpected 12h metadata: %+v", data12h)
	}
	code12h := data12h["inviteCode"].(string)

	env.clock.Store(now.Add(11*time.Hour + 59*time.Minute).UnixMilli())
	// Wrong email must be rejected
	if rec := redeem(code12h, "intruder@example.invalid"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong email accepted on 12h invite: %d", rec.Code)
	}
	// Correct email succeeds within 12h window
	if rec := redeem(code12h, email); rec.Code != http.StatusOK {
		t.Fatalf("correct email failed on 12h invite at +11h59m: %d", rec.Code)
	}
	// Second redemption (single-use check) must fail
	if rec := redeem(code12h, email); rec.Code != http.StatusUnauthorized {
		t.Fatalf("12h invite redeemed twice: %d", rec.Code)
	}
	env.clock.Store(now.UnixMilli())

	// 7. POST /v1/admin default invite remains strictly backward-compatible with old AdminResult
	//    (no extra expiresAt/ttlMinutes keys when TTL is omitted), while custom TTL includes them.
	recDefault := adminCall(map[string]any{
		"action":   "invite",
		"revision": env.manager.currentRevision(),
		"email":    email,
	})
	if recDefault.Code != http.StatusOK {
		t.Fatalf("admin default invite failed: %d %s", recDefault.Code, recDefault.Body.String())
	}
	var rawDefault map[string]any
	if err := json.Unmarshal(recDefault.Body.Bytes(), &rawDefault); err != nil {
		t.Fatal(err)
	}
	if _, hasExp := rawDefault["expiresAt"]; hasExp {
		t.Fatalf("default /v1/admin invite should omit expiresAt for old client DisallowUnknownFields compatibility: %v", rawDefault)
	}
	if _, hasTTL := rawDefault["ttlMinutes"]; hasTTL {
		t.Fatalf("default /v1/admin invite should omit ttlMinutes for old client DisallowUnknownFields compatibility: %v", rawDefault)
	}

	// POST /v1/admin with custom ttlMinutes: 720 returns expiresAt & ttlMinutes and lasts 12h.
	recCustom := adminCall(map[string]any{
		"action":     "invite",
		"revision":   env.manager.currentRevision(),
		"email":      email,
		"ttlMinutes": 720,
		"history":    true,
	})
	if recCustom.Code != http.StatusOK {
		t.Fatalf("admin custom 12h invite failed: %d %s", recCustom.Code, recCustom.Body.String())
	}
	var adminRes AdminResult
	if err := decode(recCustom.Body.Bytes(), &adminRes); err != nil {
		t.Fatalf("admin custom decode failed: %v", err)
	}
	if adminRes.TTLMinutes != 720 || adminRes.ExpiresAt != now.Add(12*time.Hour).UnixMilli() || len(adminRes.Invite) != 80 {
		t.Fatalf("unexpected admin custom invite result: ttlMinutes=%d expiresAt=%d inviteLen=%d", adminRes.TTLMinutes, adminRes.ExpiresAt, len(adminRes.Invite))
	}
	env.clock.Store(now.Add(11 * time.Hour).UnixMilli())
	if rec := redeem(adminRes.Invite, "wrong@example.invalid"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("admin custom invite accepted wrong email: %d", rec.Code)
	}
	if rec := redeem(adminRes.Invite, email); rec.Code != http.StatusOK {
		t.Fatalf("admin custom invite failed at +11h: %d", rec.Code)
	}
	if rec := redeem(adminRes.Invite, email); rec.Code != http.StatusUnauthorized {
		t.Fatalf("admin custom invite redeemed twice: %d", rec.Code)
	}
}
