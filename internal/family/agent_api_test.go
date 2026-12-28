package family

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type agentTestEnv struct {
	t       *testing.T
	dir     string
	manager *Managed
	clock   atomic.Int64
}

func newAgentTestEnv(t *testing.T) *agentTestEnv {
	t.Helper()
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	env := &agentTestEnv{t: t, dir: dir, manager: manager}
	// Fixed deterministic clock: 2026-12-21 12:00:00 UTC
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	env.clock.Store(now.UnixMilli())
	return env
}

func (e *agentTestEnv) now() time.Time {
	return time.UnixMilli(e.clock.Load()).UTC()
}

func (e *agentTestEnv) bindClock() {
	e.manager.SetNow(e.now)
	if e.manager.service != nil {
		e.manager.service.Now = e.now
	}
}

func (e *agentTestEnv) do(method, path string, body any, headers map[string]string, withAuth bool) (*httptest.ResponseRecorder, map[string]any) {
	e.t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:3496"+path, reader)
	req.RemoteAddr = "127.0.0.1:12345"
	if withAuth {
		req.Header.Set("Authorization", "Bearer "+e.manager.key)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rw := httptest.NewRecorder()
	e.manager.ServeHTTP(rw, req)
	if strings.Contains(rw.Body.String(), e.manager.key) {
		e.t.Fatalf("admin key leaked in response to %s %s", method, path)
	}
	var parsed map[string]any
	if err := json.Unmarshal(rw.Body.Bytes(), &parsed); err != nil {
		e.t.Fatalf("non-JSON response (%d) for %s %s: %s", rw.Code, method, path, rw.Body.String())
	}
	return rw, parsed
}

func TestAgentAPIAuthAndSecurity(t *testing.T) {
	env := newAgentTestEnv(t)

	// Missing auth
	rw, resp := env.do(http.MethodGet, "/v1/agent/overview", nil, nil, false)
	if rw.Code != http.StatusUnauthorized || resp["ok"] != false || resp["error"].(map[string]any)["code"] != "unauthorized" {
		t.Fatalf("expected 401 unauthorized, got %d %v", rw.Code, resp)
	}
	if rw.Header().Get("Cache-Control") != "no-store" || rw.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing security headers: %v", rw.Header())
	}

	// Wrong token & viewer token
	for _, tok := range []string{"bad", viewerKey(env.manager.key), randomKey()} {
		rw, resp = env.do(http.MethodGet, "/v1/agent/overview", nil, map[string]string{"Authorization": "Bearer " + tok}, false)
		if rw.Code != http.StatusUnauthorized || resp["error"].(map[string]any)["code"] != "unauthorized" {
			t.Fatalf("wrong token %q accepted: %d %v", tok, rw.Code, resp)
		}
	}

	// Secret in query string rejected even with valid Authorization header
	for _, q := range []string{"?token=abc", "?key=abc", "?admin=1", "?foo=" + env.manager.key} {
		rw, resp = env.do(http.MethodGet, "/v1/agent/overview"+q, nil, nil, true)
		if rw.Code != http.StatusUnauthorized || resp["error"].(map[string]any)["code"] != "unauthorized" {
			t.Fatalf("query secret %q accepted: %d %v", q, rw.Code, resp)
		}
	}

	// Cross-origin Origin header rejected
	rw, resp = env.do(http.MethodGet, "/v1/agent/overview", nil, map[string]string{"Origin": "https://evil.invalid"}, true)
	if rw.Code != http.StatusForbidden || resp["error"].(map[string]any)["code"] != "unauthorized" {
		t.Fatalf("Origin header accepted: %d %v", rw.Code, resp)
	}

	// Unmanaged bare Server rejects /v1/agent/*
	bare, err := NewServer([]byte(`[{"name":"g","members":[{"name":"m"}],"viewers":["`+strings.Repeat("a", 64)+`"]}]`), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3496/v1/agent/overview", nil)
	rec := httptest.NewRecorder()
	bare.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"unauthorized"`) {
		t.Fatalf("bare server did not reject /v1/agent/overview properly: %d %s", rec.Code, rec.Body.String())
	}
}

func TestAgentAPIReadAggregationMaskingAndAlerts(t *testing.T) {
	env := newAgentTestEnv(t)
	now := env.now()

	// Seed two families with owners and capacities via Agent API
	rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{
		"name":       "Family-A",
		"owner":      "owner177@example.invalid",
		"capacities": map[string]float64{"Gemini": 1, "Claude & GPT": 1},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create Family-A failed: %d %s", rw.Code, rw.Body.String())
	}
	rw, _ = env.do(http.MethodPost, "/v1/agent/families", map[string]any{
		"name":       "Family-B",
		"owner":      "ownerdana@example.invalid",
		"capacities": map[string]float64{"Gemini": 20},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create Family-B failed: %d %s", rw.Code, rw.Body.String())
	}

	// 1. Active member in Family-A with soft limit (will exceed limit) and expiring in 3 days
	rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email":         "alice@example.invalid",
		"salutation":    "爱丽丝",
		"contact":       "wx_alice_9988",
		"source":        "微信",
		"intent":        "高",
		"note":          "VIP老客",
		"family":        "Family-A",
		"displayName":   "Alice",
		"quotaLimitPct": 40,
		"order": map[string]any{
			"start":    "2026-11-24",
			"end":      "2026-12-24",
			"fen":      9900,
			"costFen":  3000,
			"currency": "CNY",
			"paidAt":   "2026-11-24",
			"product":  "Pro月卡",
		},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create alice failed: %d %s", rw.Code, rw.Body.String())
	}

	// 2. Expired exempt customer in Family-B with pending order
	rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email":      "bob@example.invalid",
		"salutation": "鲍勃",
		"contact":    "qq_bob_1234",
		"source":     "闲鱼",
		"intent":     "待跟进",
		"family":     "Family-B",
		"exempt":     true,
		"order": map[string]any{
			"start":    "2026-11-10",
			"end":      "2026-12-10",
			"yuan":     120,
			"costYuan": 40,
			"status":   "pending",
			"product":  "Ultra拼车",
			"note":     "待核对转账",
		},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create bob failed: %d %s", rw.Code, rw.Body.String())
	}

	// 3. Unassigned customer (active)
	rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email":      "carol@example.invalid",
		"salutation": "卡罗尔",
		"source":     "朋友推荐",
		"intent":     "中",
		"order": map[string]any{
			"start":   "2026-12-15",
			"end":     "2027-01-15",
			"fen":     6800,
			"product": "Pro月卡",
		},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create carol failed: %d %s", rw.Code, rw.Body.String())
	}

	env.bindClock()

	// Issue invite and redeem 2 hours earlier so readMS (-25m) falls inside [permit.From, now]
	env.clock.Store(now.Add(-2 * time.Hour).UnixMilli())
	rw, invResp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId": "1",
		"backfill7d": true,
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue invite failed: %d %s", rw.Code, rw.Body.String())
	}
	inviteCode := invResp["data"].(map[string]any)["inviteCode"].(string)
	if len(inviteCode) != 80 {
		t.Fatalf("unexpected invite code length: %d", len(inviteCode))
	}

	// Redeem invite directly against server
	secret := inviteCode[:64]
	proof := identityTag(secret, "alice@example.invalid")
	redeemReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
	redeemReq.Header.Set("Authorization", "Bearer "+proof)
	redeemReq.Header.Set("X-Magpie-Family-History", "allow")
	redeemRec := httptest.NewRecorder()
	env.manager.ServeHTTP(redeemRec, redeemReq)
	if redeemRec.Code != http.StatusOK {
		t.Fatalf("redeem failed: %d", redeemRec.Code)
	}
	var redeemed redemption
	if err := json.Unmarshal(redeemRec.Body.Bytes(), &redeemed); err != nil {
		t.Fatal(err)
	}
	env.clock.Store(now.UnixMilli())

	// Upload a snapshot where alice used $40 at 50% pool used (windowPct=50% > 40% soft limit)
	// and last usage is 20 minutes after quota read (triggering quotaBehindUsage!)
	resetMS := now.Add(3 * 24 * time.Hour).UnixMilli()
	readMS := now.Add(-25 * time.Minute).UnixMilli()
	lastMS := now.Add(-5 * time.Minute).UnixMilli()
	usedPct := 50.0
	bucketAt := (now.Add(-30*time.Minute).Unix() / BucketSeconds) * BucketSeconds
	snapPayload := Snapshot{
		Basis: Basis,
		At:    now.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{redeemed.Permit.Code},
			Read:   readMS,
			Reset:  resetMS,
			Used:   &usedPct,
			Last:   lastMS,
			AtRead: 40,
			Buckets: []UsageBucket{{
				At:           bucketAt,
				Input:        20,
				Output:       15,
				Cache:        5,
				InputTokens:  1000000,
				OutputTokens: 500000,
				CacheTokens:  2000000,
			}},
			Amount: Amount{
				Input:        20,
				Output:       15,
				Cache:        5,
				InputTokens:  1000000,
				OutputTokens: 500000,
				CacheTokens:  2000000,
				Models: []ModelAmount{{
					Model: "gemini-4-neon",
					Amount: Amount{
						Input: 20, Output: 15, Cache: 5,
						InputTokens: 1000000, OutputTokens: 500000, CacheTokens: 2000000,
					},
				}},
			},
		}},
	}
	snapBytes, _ := json.Marshal(snapPayload)
	upReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/usage", bytes.NewReader(snapBytes))
	upReq.RemoteAddr = "127.0.0.1:50001"
	upReq.Header.Set("Authorization", "Bearer "+redeemed.Upload)
	upRec := httptest.NewRecorder()
	env.manager.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusNoContent {
		t.Fatalf("upload failed: %d", upRec.Code)
	}

	// Attach a VPS refresher with no credentials so unauthenticated owner alerts fire,
	// and confirm read endpoints NEVER call RunAgy.
	var agyCalls atomic.Int32
	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:   "/fake/agy",
		HomesDir: t.TempDir(),
		Now:      env.now,
		RunAgy: func(ctx context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error) {
			agyCalls.Add(1)
			return nil, nil
		},
	}, env.manager.onVPSRefreshDone)
	env.manager.SetVPSRefresher(refresher)

	revBeforeReads := env.manager.currentRevision()

	// 1) GET /v1/agent/overview
	rw, ovResp := env.do(http.MethodGet, "/v1/agent/overview?expiringDays=7", nil, nil, true)
	if rw.Code != http.StatusOK || ovResp["ok"] != true || ovResp["apiVersion"] != "v1" {
		t.Fatalf("overview failed: %d %v", rw.Code, ovResp)
	}
	ovData := ovResp["data"].(map[string]any)
	summary := ovData["summary"].(map[string]any)
	if int(summary["familyCount"].(float64)) != 2 ||
		int(summary["totalCustomers"].(float64)) != 3 ||
		int(summary["expiringSoonCount"].(float64)) != 1 ||
		int(summary["expiredCount"].(float64)) != 1 ||
		int(summary["overLimitCount"].(float64)) != 1 ||
		int(summary["behindUsageFamilies"].(float64)) != 1 ||
		int(summary["unauthenticatedOwners"].(float64)) != 2 {
		t.Fatalf("unexpected overview summary: %+v", summary)
	}
	if summary["weeklyTotalUSD"].(float64) < 39.99 || int64(summary["weeklyTotalTokens"].(float64)) != 3500000 {
		t.Fatalf("unexpected weekly totals: %+v", summary)
	}

	// 2) GET /v1/agent/customers with filters & mask=true
	rw, custResp := env.do(http.MethodGet, "/v1/agent/customers?family=Family-A&overLimit=true&mask=true", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("customers filter failed: %d %s", rw.Code, rw.Body.String())
	}
	if strings.Contains(rw.Body.String(), "alice@example.invalid") || strings.Contains(rw.Body.String(), "wx_alice_9988") {
		t.Fatalf("mask=true leaked raw email or contact: %s", rw.Body.String())
	}
	cData := custResp["data"].(map[string]any)
	cItems := cData["items"].([]any)
	if len(cItems) != 1 {
		t.Fatalf("expected 1 overLimit customer in Family-A, got %d", len(cItems))
	}
	aliceRow := cItems[0].(map[string]any)
	if aliceRow["overQuotaLimit"] != true || aliceRow["serviceStatus"] != "expiring" {
		t.Fatalf("unexpected alice row: %+v", aliceRow)
	}

	// Unassigned status filter
	rw, unResp := env.do(http.MethodGet, "/v1/agent/customers?status=unassigned", nil, nil, true)
	if rw.Code != http.StatusOK || len(unResp["data"].(map[string]any)["items"].([]any)) != 1 {
		t.Fatalf("unassigned filter failed: %d %v", rw.Code, unResp)
	}

	// Sort by spend desc + pagination
	rw, sortResp := env.do(http.MethodGet, "/v1/agent/customers?sort=spend&limit=1&offset=0", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("sort failed: %d", rw.Code)
	}
	topSpend := sortResp["data"].(map[string]any)["items"].([]any)[0].(map[string]any)
	if topSpend["email"] != "alice@example.invalid" {
		t.Fatalf("expected alice as top spender, got %v", topSpend["email"])
	}

	// 3) GET /v1/agent/customers/{id} by 1-based id, stableId, and email
	stableID := topSpend["stableId"].(string)
	for _, lookup := range []string{"1", stableID, "alice@example.invalid"} {
		rw, oneResp := env.do(http.MethodGet, "/v1/agent/customers/"+lookup, nil, nil, true)
		if rw.Code != http.StatusOK {
			t.Fatalf("customer lookup %q failed: %d %s", lookup, rw.Code, rw.Body.String())
		}
		custObj := oneResp["data"].(map[string]any)["customer"].(map[string]any)
		pools := custObj["usage"].(map[string]any)["pools"].([]any)
		if len(pools) != 1 {
			t.Fatalf("expected 1 pool for alice, got %d", len(pools))
		}
		p0 := pools[0].(map[string]any)
		if p0["timelineSource"] != "buckets" || len(p0["timeline"].([]any)) == 0 || len(p0["models"].([]any)) == 0 {
			t.Fatalf("expected timeline and models in 360 customer view, got %+v", p0)
		}
	}

	// 4) GET /v1/agent/families and /v1/agent/families/{name}
	rw, famsResp := env.do(http.MethodGet, "/v1/agent/families", nil, nil, true)
	if rw.Code != http.StatusOK || int(famsResp["data"].(map[string]any)["total"].(float64)) != 2 {
		t.Fatalf("families list failed: %d %v", rw.Code, famsResp)
	}
	rw, famResp := env.do(http.MethodGet, "/v1/agent/families/Family-A", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("family get failed: %d %s", rw.Code, rw.Body.String())
	}
	famObj := famResp["data"].(map[string]any)["family"].(map[string]any)
	if famObj["planLabel"] != "1× Pro" || int(famObj["emptySeats"].(float64)) != 4 {
		t.Fatalf("unexpected family detail: %+v", famObj)
	}
	rw, notFoundResp := env.do(http.MethodGet, "/v1/agent/families/NoSuchGroup", nil, nil, true)
	if rw.Code != http.StatusNotFound || notFoundResp["error"].(map[string]any)["code"] != "not_found" {
		t.Fatalf("expected 404 not_found, got %d %v", rw.Code, notFoundResp)
	}

	// 5) GET /v1/agent/finance
	rw, finResp := env.do(http.MethodGet, "/v1/agent/finance?currency=CNY", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("finance failed: %d %s", rw.Code, rw.Body.String())
	}
	finData := finResp["data"].(map[string]any)
	cny := finData["byCurrency"].(map[string]any)["CNY"].(map[string]any)
	// Paid orders: alice 9900 fen (cost 3000) + carol 6800 fen (cost 0); bob 12000 fen is pending (cost 4000)
	if int64(cny["revenueFen"].(float64)) != 16700 || int64(cny["costFen"].(float64)) != 7000 ||
		int64(cny["pendingFen"].(float64)) != 12000 || len(finData["pendingOrders"].([]any)) != 1 {
		t.Fatalf("unexpected finance aggregation: %+v", cny)
	}

	// 6) GET /v1/agent/alerts (also advance clock 25h to verify offline reporter alert)
	rw, alResp := env.do(http.MethodGet, "/v1/agent/alerts?expiringDays=7", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("alerts failed: %d", rw.Code)
	}
	alertItems := alResp["data"].(map[string]any)["items"].([]any)
	seenCodes := map[string]bool{}
	for _, rawItem := range alertItems {
		seenCodes[rawItem.(map[string]any)["code"].(string)] = true
	}
	for _, want := range []string{
		"customer_expired",
		"customer_expiring_soon",
		"member_over_quota_limit",
		"family_quota_behind_usage",
		"family_owner_unauthenticated",
		"family_empty_seats",
	} {
		if !seenCodes[want] {
			t.Fatalf("expected alert %q in %v", want, seenCodes)
		}
	}

	// 7) GET /v1/agent/schema
	rw, schResp := env.do(http.MethodGet, "/v1/agent/schema", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("schema failed: %d", rw.Code)
	}
	schData := schResp["data"].(map[string]any)
	if schData["openapi"] != "3.1.0" || len(schData["endpoints"].([]any)) < 16 {
		t.Fatalf("incomplete schema: %+v", schData)
	}

	// Confirm read endpoints caused zero side effects
	if env.manager.currentRevision() != revBeforeReads || agyCalls.Load() != 0 {
		t.Fatalf("read endpoints caused side effects: rev %d->%d, agyCalls=%d", revBeforeReads, env.manager.currentRevision(), agyCalls.Load())
	}
}

func TestAgentAPIWriteDryRunOptimisticLockIdempotencyAndCooldown(t *testing.T) {
	env := newAgentTestEnv(t)

	// Create family + customer
	rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{
		"name":       "Ultra-A",
		"owner":      "boss@example.invalid",
		"capacities": map[string]float64{"Gemini": 20},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create family failed: %d %s", rw.Code, rw.Body.String())
	}
	rw, createResp := env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email":      "u1@example.invalid",
		"salutation": "用户一",
		"family":     "Ultra-A",
		"order": map[string]any{
			"start":   "2026-12-01",
			"end":     "2027-01-01",
			"fen":     19900,
			"product": "Ultra月卡",
		},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create customer failed: %d %s", rw.Code, rw.Body.String())
	}
	orderID := createResp["data"].(map[string]any)["customer"].(map[string]any)["orderId"].(string)
	revBeforeDry := env.manager.currentRevision()
	rawBeforeDry, err := os.ReadFile(filepath.Join(env.dir, "customers.json"))
	if err != nil {
		t.Fatal(err)
	}

	// Dry-run across write endpoints must NEVER modify customers.json or revision
	dryCases := []struct {
		method string
		path   string
		body   map[string]any
	}{
		{http.MethodPost, "/v1/agent/families", map[string]any{"name": "DryFam", "dryRun": true}},
		{http.MethodPost, "/v1/agent/customers", map[string]any{"email": "dry@example.invalid", "dryRun": true, "order": map[string]any{"start": "2026-12-01", "end": "2027-01-01", "fen": 1000}}},
		{http.MethodPatch, "/v1/agent/customers/1", map[string]any{"salutation": "改名预演", "dryRun": true}},
		{http.MethodPost, "/v1/agent/customers/1/limit", map[string]any{"quotaLimitX": 2.5, "dryRun": true}},
		{http.MethodPost, "/v1/agent/customers/1/orders", map[string]any{"start": "2027-01-01", "end": "2027-02-01", "fen": 19900, "dryRun": true}},
		{http.MethodPatch, "/v1/agent/orders/" + orderID, map[string]any{"costFen": 5000, "dryRun": true}},
		{http.MethodPost, "/v1/agent/invites", map[string]any{"customerId": "1", "dryRun": true}},
	}
	for _, tc := range dryCases {
		rw, resp := env.do(tc.method, tc.path, tc.body, nil, true)
		if rw.Code != http.StatusOK || resp["data"].(map[string]any)["dryRun"] != true || resp["data"].(map[string]any)["wouldChange"] != true {
			t.Fatalf("dryRun %s %s failed: %d %v", tc.method, tc.path, rw.Code, resp)
		}
	}
	rawAfterDry, _ := os.ReadFile(filepath.Join(env.dir, "customers.json"))
	if env.manager.currentRevision() != revBeforeDry || !bytes.Equal(rawBeforeDry, rawAfterDry) {
		t.Fatalf("dryRun mutated persisted state! rev %d->%d", revBeforeDry, env.manager.currentRevision())
	}

	// Optimistic lock conflict (409 revision_conflict)
	rw, conflictResp := env.do(http.MethodPost, "/v1/agent/customers/1/limit", map[string]any{
		"quotaLimitX":      3,
		"expectedRevision": revBeforeDry + 99,
	}, nil, true)
	if rw.Code != http.StatusConflict || conflictResp["error"].(map[string]any)["code"] != "revision_conflict" {
		t.Fatalf("expected 409 revision_conflict, got %d %v", rw.Code, conflictResp)
	}

	// Idempotency replay (including with expectedRevision and across server reload!) + conflict
	idempPayload := map[string]any{
		"quotaLimitX":      2.5,
		"quotaLimitPct":    12.5,
		"expectedRevision": revBeforeDry,
	}
	rw1, resp1 := env.do(http.MethodPost, "/v1/agent/customers/1/limit", idempPayload, map[string]string{"Idempotency-Key": "lim-key-001"}, true)
	if rw1.Code != http.StatusOK || int(resp1["revision"].(float64)) != revBeforeDry+1 {
		t.Fatalf("first limit write failed: %d %v", rw1.Code, resp1)
	}
	// Replay same key + same payload (even though revision already moved!) -> must replay exact response
	rw2, resp2 := env.do(http.MethodPost, "/v1/agent/customers/1/limit", idempPayload, map[string]string{"Idempotency-Key": "lim-key-001"}, true)
	if rw2.Code != http.StatusOK || rw2.Header().Get("X-Idempotency-Replayed") != "true" ||
		int(resp2["revision"].(float64)) != revBeforeDry+1 || env.manager.currentRevision() != revBeforeDry+1 {
		t.Fatalf("idempotency replay failed: %d hdr=%q %v", rw2.Code, rw2.Header().Get("X-Idempotency-Replayed"), resp2)
	}
	// Same key + different payload -> 409 idempotency_conflict
	rw3, resp3 := env.do(http.MethodPost, "/v1/agent/customers/1/limit", map[string]any{"quotaLimitX": 9}, map[string]string{"Idempotency-Key": "lim-key-001"}, true)
	if rw3.Code != http.StatusConflict || resp3["error"].(map[string]any)["code"] != "idempotency_conflict" {
		t.Fatalf("expected 409 idempotency_conflict, got %d %v", rw3.Code, resp3)
	}
	// Reload Managed from disk and verify disk-backed 24h idempotency survives restart
	reloaded, err := NewManaged(env.dir)
	if err != nil {
		t.Fatal(err)
	}
	env.manager = reloaded
	rw4, _ := env.do(http.MethodPost, "/v1/agent/customers/1/limit", idempPayload, map[string]string{"Idempotency-Key": "lim-key-001"}, true)
	if rw4.Code != http.StatusOK || rw4.Header().Get("X-Idempotency-Replayed") != "true" {
		t.Fatalf("disk-persisted idempotency replay failed after reload: %d", rw4.Code)
	}

	// Clear limit
	rw, clearResp := env.do(http.MethodPost, "/v1/agent/customers/1/limit", map[string]any{"clear": true}, nil, true)
	if rw.Code != http.StatusOK || clearResp["data"].(map[string]any)["limit"].(map[string]any)["quotaLimitX"].(float64) != 0 {
		t.Fatalf("clear limit failed: %d %v", rw.Code, clearResp)
	}

	// PATCH customer incremental update
	rw, patchResp := env.do(http.MethodPatch, "/v1/agent/customers/1", map[string]any{
		"salutation": "用户一-更新",
		"note":       "增量备注",
	}, nil, true)
	if rw.Code != http.StatusOK || patchResp["data"].(map[string]any)["customer"].(map[string]any)["salutation"] != "用户一-更新" {
		t.Fatalf("patch customer failed: %d %v", rw.Code, patchResp)
	}

	// Renew order + overlap rejection + PATCH order
	rw, _ = env.do(http.MethodPost, "/v1/agent/customers/1/orders", map[string]any{
		"start":   "2026-12-15",
		"end":     "2027-01-15",
		"fen":     10000,
		"product": "重叠测试",
	}, nil, true)
	if rw.Code != http.StatusBadRequest {
		t.Fatalf("overlapping order should be rejected, got %d", rw.Code)
	}
	rw, addOrdResp := env.do(http.MethodPost, "/v1/agent/customers/1/orders", map[string]any{
		"start":    "2027-01-01",
		"end":      "2027-02-01",
		"fen":      19900,
		"costFen":  6000,
		"currency": "CNY",
		"paidAt":   "2026-12-21",
		"product":  "Ultra续费",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("add order failed: %d %s", rw.Code, rw.Body.String())
	}
	newOrdID := addOrdResp["data"].(map[string]any)["order"].(map[string]any)["orderId"].(string)
	rw, patchOrdResp := env.do(http.MethodPatch, "/v1/agent/orders/"+newOrdID, map[string]any{
		"costFen": 5500,
		"status":  "pending",
		"note":    "对账修正",
	}, nil, true)
	if rw.Code != http.StatusOK || int64(patchOrdResp["data"].(map[string]any)["order"].(map[string]any)["costFen"].(float64)) != 5500 {
		t.Fatalf("patch order failed: %d %v", rw.Code, patchOrdResp)
	}

	// Delete non-empty family rejected; create empty family then delete succeeds
	rw, _ = env.do(http.MethodDelete, "/v1/agent/families/Ultra-A", nil, nil, true)
	if rw.Code != http.StatusBadRequest {
		t.Fatalf("non-empty family delete should fail, got %d", rw.Code)
	}
	rw, _ = env.do(http.MethodPost, "/v1/agent/families", map[string]any{"name": "TempEmpty"}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create TempEmpty failed: %d", rw.Code)
	}
	rw, _ = env.do(http.MethodDelete, "/v1/agent/families/TempEmpty", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("delete TempEmpty failed: %d %s", rw.Code, rw.Body.String())
	}

	// Refresh cooldown guardrail (3-minute cooldown -> 429 cooldown_active)
	homesDir := t.TempDir()
	credDir := filepath.Join(homesDir, OwnerHomeKey("boss@example.invalid"), ".gemini", "antigravity-cli")
	if err := os.MkdirAll(credDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(credDir, "antigravity-oauth-token"), []byte("dummy-local-test"), 0600); err != nil {
		t.Fatal(err)
	}
	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:         "/fake/agy",
		HomesDir:       homesDir,
		ManualCooldown: 3 * time.Minute,
		MinJitter:      time.Millisecond,
		MaxJitter:      time.Millisecond,
		Now:            env.now,
		RunAgy: func(ctx context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error) {
			return []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.8,"reset_time":"2026-12-28T00:00:00Z"}]}]}}}`), nil
		},
	}, env.manager.onVPSRefreshDone)
	env.manager.SetVPSRefresher(refresher)

	rw, refResp1 := env.do(http.MethodPost, "/v1/agent/refresh", map[string]any{"family": "Ultra-A"}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("first refresh failed: %d %v", rw.Code, refResp1)
	}
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Immediate second refresh must hit 429 cooldown_active
	rw, refResp2 := env.do(http.MethodPost, "/v1/agent/refresh", map[string]any{"family": "Ultra-A"}, nil, true)
	if rw.Code != http.StatusTooManyRequests || refResp2["error"].(map[string]any)["code"] != "cooldown_active" {
		t.Fatalf("expected 429 cooldown_active, got %d %v", rw.Code, refResp2)
	}

	// Verify existing /v1/admin still works cleanly without regression
	adminBody, _ := json.Marshal(AdminRequest{Action: "list"})
	adminReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", bytes.NewReader(adminBody))
	adminReq.RemoteAddr = "127.0.0.1:12345"
	adminReq.Header.Set("Authorization", "Bearer "+env.manager.key)
	adminReq.Header.Set("Content-Type", "application/json")
	adminReq.Header.Set("Accept", adminMediaType)
	adminRec := httptest.NewRecorder()
	env.manager.ServeHTTP(adminRec, adminReq)
	if adminRec.Code != http.StatusOK {
		t.Fatalf("legacy /v1/admin broke: %d", adminRec.Code)
	}
	var adminOut AdminResult
	if err := decode(adminRec.Body.Bytes(), &adminOut); err != nil {
		t.Fatalf("AdminResult decode failed (DisallowUnknownFields regression): %v", err)
	}
	if len(adminOut.Customers) != 1 || len(adminOut.Customers[0].Terms) != 2 {
		t.Fatalf("unexpected AdminResult: %+v", adminOut)
	}
}

func TestAgentAPIAuditAndProxyEnvBlockedAlert(t *testing.T) {
	env := newAgentTestEnv(t)

	// Create family and customer.
	rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{"name": "Ultra-Audit"}, nil, true)
	if rw.Code != http.StatusCreated && rw.Code != http.StatusOK {
		t.Fatalf("create family failed: %d", rw.Code)
	}
	rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email":  "blocked@example.invalid",
		"family": "Ultra-Audit",
		"source": "web",
		"intent": "active",
		"term":   map[string]any{"start": "2026-12-01", "end": "2027-01-01", "fen": 9900},
	}, nil, true)
	if rw.Code != http.StatusCreated && rw.Code != http.StatusOK {
		t.Fatalf("add customer failed: %d", rw.Code)
	}
	env.bindClock()

	now := env.now()
	records, unlock, err := env.manager.service.lockAccess()
	if err != nil {
		t.Fatal(err)
	}
	id := env.manager.book.Customers[0].person().id("Ultra-Audit")
	permit := Permit{
		Salt:  strings.Repeat("a", 64),
		Code:  strings.Repeat("b", 16),
		From:  now.Add(-time.Hour).UnixMilli(),
		Until: now.Add(24 * time.Hour).UnixMilli(),
	}
	records[id] = authorization{
		Devices: []deviceAccess{
			{
				DeviceID: "dev-blocked", Label: "Workstation", Upload: "u-blocked", Permit: permit,
				Client: "agy", Version: "0.4.20", State: "proxy-env-blocked", LastSeen: now.UnixMilli(),
				Audit: []string{"endpoint-override:CODE_ASSIST_ENDPOINT", "proxy-env:HTTPS_PROXY"},
			},
		},
	}
	if err := env.manager.service.storeAccess(records); err != nil {
		unlock()
		t.Fatal(err)
	}
	unlock()

	// Verify /v1/agent/customers exposes client.audit and devices[0].audit.
	rw, custResp := env.do(http.MethodGet, "/v1/agent/customers", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("get customers failed: %d %v", rw.Code, custResp)
	}
	items := custResp["data"].(map[string]any)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected 1 customer, got %d", len(items))
	}
	c0 := items[0].(map[string]any)
	clientObj := c0["client"].(map[string]any)
	if clientObj["state"] != "proxy-env-blocked" {
		t.Fatalf("expected client.state proxy-env-blocked, got %v", clientObj["state"])
	}
	clientAudit := clientObj["audit"].([]any)
	if len(clientAudit) != 2 || clientAudit[0] != "endpoint-override:CODE_ASSIST_ENDPOINT" || clientAudit[1] != "proxy-env:HTTPS_PROXY" {
		t.Fatalf("unexpected client.audit: %v", clientAudit)
	}
	devs := c0["devices"].([]any)
	dev0 := devs[0].(map[string]any)
	if dev0["clientState"] != "proxy-env-blocked" {
		t.Fatalf("expected device clientState proxy-env-blocked, got %v", dev0["clientState"])
	}
	devAudit := dev0["audit"].([]any)
	if len(devAudit) != 2 || devAudit[0] != "endpoint-override:CODE_ASSIST_ENDPOINT" {
		t.Fatalf("unexpected device audit: %v", devAudit)
	}

	// Verify /v1/agent/alerts emits high-severity client_proxy_env_blocked alert.
	rw, alertResp := env.do(http.MethodGet, "/v1/agent/alerts", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("get alerts failed: %d %v", rw.Code, alertResp)
	}
	alertItems := alertResp["data"].(map[string]any)["items"].([]any)
	found := false
	for _, raw := range alertItems {
		a := raw.(map[string]any)
		if a["code"] == "client_proxy_env_blocked" {
			found = true
			if a["severity"] != "high" {
				t.Fatalf("expected high severity, got %v", a["severity"])
			}
			details := a["details"].(map[string]any)
			if details["deviceId"] != "dev-blocked" || details["clientState"] != "proxy-env-blocked" {
				t.Fatalf("unexpected alert details: %v", details)
			}
		}
	}
	if !found {
		t.Fatalf("expected client_proxy_env_blocked alert, got %v", alertItems)
	}
}

func TestAgentAPIPerMemberAutoUpgrade(t *testing.T) {
	env := newAgentTestEnv(t)

	// Seed a family and two customers: c1 (default nil -> ON), c2 (explicit autoUpgrade=false).
	rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{
		"name": "Family-Auto",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create family failed: %d %s", rw.Code, rw.Body.String())
	}

	rw, create1 := env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email":      "default-on@example.invalid",
		"salutation": "默认开启",
		"family":     "Family-Auto",
		"order":      map[string]any{"start": "2026-12-01", "end": "2027-01-01", "fen": 9900, "product": "AGY 家庭组"},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create c1 failed: %d %s", rw.Code, rw.Body.String())
	}
	c1Data := create1["data"].(map[string]any)["customer"].(map[string]any)
	if c1Data["effectiveAutoUpgrade"] != true {
		t.Fatalf("expected c1 effectiveAutoUpgrade=true, got %v", c1Data)
	}
	if _, exists := c1Data["autoUpgrade"]; exists {
		t.Fatalf("expected omitted autoUpgrade on c1 when unset, got %v", c1Data["autoUpgrade"])
	}

	// Dry-run create with autoUpgrade=false must not mutate state.
	revBefore := int(create1["revision"].(float64))
	rw, dryCreate := env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email":       "auto-off-member@example.invalid",
		"salutation":  "关闭升级成员",
		"family":      "Family-Auto",
		"autoUpgrade": false,
		"dryRun":      true,
		"order":       map[string]any{"start": "2026-12-01", "end": "2027-01-01", "fen": 9900, "product": "AGY 家庭组"},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("dryRun create c2 failed: %d %s", rw.Code, rw.Body.String())
	}
	dryPrev := dryCreate["data"].(map[string]any)["preview"].(map[string]any)
	if dryPrev["autoUpgrade"] != false || dryPrev["effectiveAutoUpgrade"] != false {
		t.Fatalf("unexpected dryRun create preview: %v", dryPrev)
	}
	if env.manager.currentRevision() != revBefore {
		t.Fatalf("dryRun mutated revision: %d != %d", env.manager.currentRevision(), revBefore)
	}

	// Real create c2 with autoUpgrade=false.
	rw, create2 := env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email":            "auto-off-member@example.invalid",
		"salutation":       "关闭升级成员",
		"family":           "Family-Auto",
		"autoUpgrade":      false,
		"expectedRevision": revBefore,
		"idempotencyKey":   "create-auto-off-member",
		"order":            map[string]any{"start": "2026-12-01", "end": "2027-01-01", "fen": 9900, "product": "AGY 家庭组"},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create c2 failed: %d %s", rw.Code, rw.Body.String())
	}
	revAfterCreate := int(create2["revision"].(float64))

	// GET /v1/agent/customers, filter ?autoUpgrade=false and ?autoUpgrade=true.
	rw, listOff := env.do(http.MethodGet, "/v1/agent/customers?autoUpgrade=false", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("list autoUpgrade=false failed: %d %s", rw.Code, rw.Body.String())
	}
	offItems := listOff["data"].(map[string]any)["items"].([]any)
	if len(offItems) != 1 || offItems[0].(map[string]any)["email"] != "auto-off-member@example.invalid" ||
		offItems[0].(map[string]any)["autoUpgrade"] != false || offItems[0].(map[string]any)["effectiveAutoUpgrade"] != false {
		t.Fatalf("unexpected autoUpgrade=false list: %v", offItems)
	}

	rw, listOn := env.do(http.MethodGet, "/v1/agent/customers?autoUpgrade=true", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("list autoUpgrade=true failed: %d %s", rw.Code, rw.Body.String())
	}
	onItems := listOn["data"].(map[string]any)["items"].([]any)
	if len(onItems) != 1 || onItems[0].(map[string]any)["email"] != "default-on@example.invalid" ||
		onItems[0].(map[string]any)["effectiveAutoUpgrade"] != true {
		t.Fatalf("unexpected autoUpgrade=true list: %v", onItems)
	}

	// GET /v1/agent/customers/{id}
	rw, getC2 := env.do(http.MethodGet, "/v1/agent/customers/2", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("get customer 2 failed: %d", rw.Code)
	}
	c2View := getC2["data"].(map[string]any)["customer"].(map[string]any)
	if c2View["autoUpgrade"] != false || c2View["effectiveAutoUpgrade"] != false {
		t.Fatalf("unexpected GET /customers/2 autoUpgrade: %v", c2View)
	}

	// GET /v1/agent/overview
	rw, overview := env.do(http.MethodGet, "/v1/agent/overview?mask=true", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("overview failed: %d", rw.Code)
	}
	ovData := overview["data"].(map[string]any)
	ovSum := ovData["summary"].(map[string]any)
	if int(ovSum["autoUpgradeDisabledCount"].(float64)) != 1 {
		t.Fatalf("expected summary.autoUpgradeDisabledCount=1, got %v", ovSum)
	}
	ovUpd := ovData["updates"].(map[string]any)
	overrides := ovUpd["memberOverrides"].([]any)
	if len(overrides) != 1 {
		t.Fatalf("expected 1 memberOverride in overview.updates, got %v", overrides)
	}
	ov0 := overrides[0].(map[string]any)
	if ov0["id"] != "2" || ov0["autoUpgrade"] != false || ov0["effectiveAutoUpgrade"] != false {
		t.Fatalf("unexpected overview memberOverride: %v", ov0)
	}

	// GET /v1/agent/families and /v1/agent/families/{name}
	rw, famDetail := env.do(http.MethodGet, "/v1/agent/families/Family-Auto", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("get family failed: %d", rw.Code)
	}
	famMembers := famDetail["data"].(map[string]any)["family"].(map[string]any)["members"].([]any)
	if len(famMembers) != 2 {
		t.Fatalf("expected 2 family members, got %d", len(famMembers))
	}
	if famMembers[0].(map[string]any)["effectiveAutoUpgrade"] != true ||
		famMembers[1].(map[string]any)["autoUpgrade"] != false ||
		famMembers[1].(map[string]any)["effectiveAutoUpgrade"] != false {
		t.Fatalf("unexpected family member autoUpgrade fields: %v", famMembers)
	}

	// GET /v1/agent/schema documents autoUpgrade
	rw, _ = env.do(http.MethodGet, "/v1/agent/schema", nil, nil, true)
	if rw.Code != http.StatusOK || !strings.Contains(rw.Body.String(), `"autoUpgrade"`) {
		t.Fatalf("schema missing autoUpgrade documentation: %d %s", rw.Code, rw.Body.String())
	}

	// PATCH dryRun preview on customer 1 -> autoUpgrade=false
	rw, dryPatch := env.do(http.MethodPatch, "/v1/agent/customers/1", map[string]any{
		"autoUpgrade":      false,
		"expectedRevision": revAfterCreate,
		"dryRun":           true,
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("dryRun patch failed: %d %s", rw.Code, rw.Body.String())
	}
	dpData := dryPatch["data"].(map[string]any)
	if dpData["wouldChange"] != true || dpData["preview"].(map[string]any)["effectiveAutoUpgrade"] != false {
		t.Fatalf("unexpected dryRun patch response: %v", dpData)
	}
	if env.manager.currentRevision() != revAfterCreate {
		t.Fatalf("dryRun patch mutated revision")
	}

	// Optimistic lock conflict on wrong expectedRevision
	rw, conflictResp := env.do(http.MethodPatch, "/v1/agent/customers/1", map[string]any{
		"autoUpgrade":      false,
		"expectedRevision": revAfterCreate - 1,
	}, nil, true)
	if rw.Code != http.StatusConflict || conflictResp["error"].(map[string]any)["code"] != "revision_conflict" {
		t.Fatalf("expected 409 revision_conflict, got %d %v", rw.Code, conflictResp)
	}

	// Invalid type for autoUpgrade -> 400 validation_error
	rw, badType := env.do(http.MethodPatch, "/v1/agent/customers/1", map[string]any{
		"autoUpgrade": "false",
	}, nil, true)
	if rw.Code != http.StatusBadRequest || badType["error"].(map[string]any)["code"] != "validation_error" {
		t.Fatalf("expected 400 validation_error for string autoUpgrade, got %d %v", rw.Code, badType)
	}

	// Real PATCH with expectedRevision + idempotencyKey
	rw, patch1 := env.do(http.MethodPatch, "/v1/agent/customers/1", map[string]any{
		"autoUpgrade":      false,
		"expectedRevision": revAfterCreate,
		"idempotencyKey":   "patch-c1-auto-off",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("patch c1 failed: %d %s", rw.Code, rw.Body.String())
	}
	revAfterPatch1 := int(patch1["revision"].(float64))
	if revAfterPatch1 != revAfterCreate+1 {
		t.Fatalf("expected revision %d, got %d", revAfterCreate+1, revAfterPatch1)
	}

	// Idempotent replay with same key + payload succeeds with X-Idempotency-Replayed: true
	rw, _ = env.do(http.MethodPatch, "/v1/agent/customers/1", map[string]any{
		"autoUpgrade":      false,
		"expectedRevision": revAfterCreate,
		"idempotencyKey":   "patch-c1-auto-off",
	}, nil, true)
	if rw.Code != http.StatusOK || rw.Header().Get("X-Idempotency-Replayed") != "true" {
		t.Fatalf("expected idempotent replay, got %d hdr=%q", rw.Code, rw.Header().Get("X-Idempotency-Replayed"))
	}

	// Same idempotencyKey with different autoUpgrade payload -> 409 idempotency_conflict
	rw, idempConflict := env.do(http.MethodPatch, "/v1/agent/customers/1", map[string]any{
		"autoUpgrade":      true,
		"expectedRevision": revAfterCreate,
		"idempotencyKey":   "patch-c1-auto-off",
	}, nil, true)
	if rw.Code != http.StatusConflict || idempConflict["error"].(map[string]any)["code"] != "idempotency_conflict" {
		t.Fatalf("expected 409 idempotency_conflict, got %d %v", rw.Code, idempConflict)
	}

	// Patching another field without autoUpgrade preserves autoUpgrade=false
	rw, patchNote := env.do(http.MethodPatch, "/v1/agent/customers/1", map[string]any{
		"note": "仅改备注",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("patch note failed: %d", rw.Code)
	}
	pnCust := patchNote["data"].(map[string]any)["customer"].(map[string]any)
	if pnCust["autoUpgrade"] != false || pnCust["effectiveAutoUpgrade"] != false {
		t.Fatalf("patching note lost autoUpgrade=false: %v", pnCust)
	}

	// Clearing autoUpgrade via explicit null restores inherit-global (nil -> effectiveAutoUpgrade=true)
	rw, patchClear := env.do(http.MethodPatch, "/v1/agent/customers/1", map[string]any{
		"autoUpgrade": nil,
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("patch autoUpgrade=null failed: %d %s", rw.Code, rw.Body.String())
	}
	pcCust := patchClear["data"].(map[string]any)["customer"].(map[string]any)
	if _, exists := pcCust["autoUpgrade"]; exists {
		t.Fatalf("expected autoUpgrade omitted after clearing with null, got %v", pcCust["autoUpgrade"])
	}
	if pcCust["effectiveAutoUpgrade"] != true {
		t.Fatalf("expected effectiveAutoUpgrade=true after clearing with null, got %v", pcCust)
	}

	// Verify /v1/admin/reports with auditMediaType exposes per-member autoUpgrade=false while /v1/report does not.
	// Seed a quota snapshot so Family-Auto has a pool with members in reports.
	nowMS := env.now().UnixMilli()
	used := 10.0
	adminSnap := AdminRequest{
		Action: "quota-snapshot",
		QuotaSnapshots: []QuotaSnapshot{{
			Family: "Family-Auto",
			Pool:   "Gemini",
			Used:   &used,
			Read:   nowMS,
			Reset:  nowMS + weekMS,
			Source: "agy-live",
		}},
	}
	snapBytes, _ := json.Marshal(adminSnap)
	snapReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", bytes.NewReader(snapBytes))
	snapReq.RemoteAddr = "127.0.0.1:12345"
	snapReq.Header.Set("Authorization", "Bearer "+env.manager.key)
	snapReq.Header.Set("Content-Type", "application/json")
	snapReq.Header.Set("Accept", adminMediaType)
	snapRec := httptest.NewRecorder()
	env.manager.ServeHTTP(snapRec, snapReq)
	if snapRec.Code != http.StatusOK {
		t.Fatalf("quota-snapshot failed: %d", snapRec.Code)
	}

	repReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3496/v1/admin/reports", nil)
	repReq.RemoteAddr = "127.0.0.1:12345"
	repReq.Header.Set("Authorization", "Bearer "+env.manager.key)
	repReq.Header.Set("Accept", auditMediaType)
	repRec := httptest.NewRecorder()
	env.manager.ServeHTTP(repRec, repReq)
	if repRec.Code != http.StatusOK {
		t.Fatalf("admin reports failed: %d", repRec.Code)
	}
	var adminReports AdminReports
	if err := json.Unmarshal(repRec.Body.Bytes(), &adminReports); err != nil {
		t.Fatal(err)
	}
	foundAutoOff := false
	for _, r := range adminReports.Reports {
		for _, p := range r.Pools {
			for _, m := range p.Members {
				if m.Name == "auto-off-member@example.invalid" {
					foundAutoOff = true
					if m.AutoUpgrade == nil || *m.AutoUpgrade || m.EffectiveAutoUpgrade == nil || *m.EffectiveAutoUpgrade {
						t.Fatalf("admin report member missing autoUpgrade=false: %+v", m)
					}
				}
			}
		}
	}
	if !foundAutoOff {
		t.Fatalf("auto-off member not found in admin reports: %+v", adminReports.Reports)
	}
}
