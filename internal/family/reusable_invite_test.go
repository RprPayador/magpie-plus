package family

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var reusableRedeemIPSeq atomic.Int32

func redeemWithHeaders(t *testing.T, handler http.Handler, code, email string, allowHistory bool) (int, redemption, http.Header) {
	t.Helper()
	proof := identityTag(code[:64], email)
	seq := reusableRedeemIPSeq.Add(1)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
	req.RemoteAddr = fmt.Sprintf("198.51.100.%d:50001", int(seq%250)+1)
	req.Header.Set("Authorization", "Bearer "+proof)
	if allowHistory {
		req.Header.Set("X-Magpie-Family-History", "allow")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var out redemption
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode redemption failed: %v (body=%s)", err, rec.Body.String())
		}
	}
	return rec.Code, out, rec.Header()
}

func TestReusableInviteReplaceMultiDeviceAndIndependentUploads(t *testing.T) {
	env := newAgentTestEnv(t)
	now := env.now()

	rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{"name": "Ultra-Reuse"}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create family failed: %d %s", rw.Code, rw.Body.String())
	}
	const email = "reuse-member@example.invalid"
	rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email": email, "salutation": "ReuseUser", "family": "Ultra-Reuse",
		"order": map[string]any{"start": "2026-12-21", "end": "2027-01-21", "fen": 19900, "product": "Ultra"},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create customer failed: %d %s", rw.Code, rw.Body.String())
	}
	env.bindClock()

	checkToken := func(token string) (int, http.Header) {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/check", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/vnd.magpie.family-report+json")
		req.Header.Set("X-Magpie-Family-Metrics", "1")
		rec := httptest.NewRecorder()
		env.manager.ServeHTTP(rec, req)
		return rec.Code, rec.Header()
	}

	// 1. Seed a pre-existing active device.
	rw, resp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId": "1", "deviceLabel": "旧电脑",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue old device failed: %d", rw.Code)
	}
	oldStatus, oldDev, _ := redeemWithHeaders(t, env.manager, resp["data"].(map[string]any)["inviteCode"].(string), email, false)
	if oldStatus != http.StatusOK {
		t.Fatalf("redeem old device failed: %d", oldStatus)
	}
	if code, _ := checkToken(oldDev.Upload); code != http.StatusOK {
		t.Fatalf("old device /v1/check got %d, want 200", code)
	}

	// 2. Issue reusable invite with mode="replace" and maxUses=5.
	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId": "1",
		"mode":       "replace",
		"maxUses":    5,
		"ttl":        "24h",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue reusable invite failed: %d %s", rw.Code, rw.Body.String())
	}
	invData := resp["data"].(map[string]any)
	reuseCode := invData["inviteCode"].(string)
	invDevID := invData["deviceId"].(string)
	if len(reuseCode) != 80 {
		t.Fatalf("inviteCode length = %d, want 80", len(reuseCode))
	}
	if int(invData["maxUses"].(float64)) != 5 || int(invData["uses"].(float64)) != 0 || int(invData["remainingUses"].(float64)) != 5 {
		t.Fatalf("unexpected reusable invite counts: %+v", invData)
	}
	if invData["mode"] != "replace" {
		t.Fatalf("mode = %v, want replace", invData["mode"])
	}

	// Pre-existing old device is immediately revoked at issue time.
	if code, _ := checkToken(oldDev.Upload); code != http.StatusUnauthorized {
		t.Fatalf("old device still active after mode=replace reusable invite: %d", code)
	}

	// Verify GET /v1/agent/customers and GET /v1/admin/reports render cleanly with 0 active + 1 pending reusable invite.
	rw, custResp := env.do(http.MethodGet, "/v1/agent/customers", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("GET /v1/agent/customers failed: %d", rw.Code)
	}
	c0 := custResp["data"].(map[string]any)["items"].([]any)[0].(map[string]any)
	if c0["access"].(map[string]any)["state"] != "pending" {
		t.Fatalf("expected access.state=pending, got %+v", c0["access"])
	}
	devs0 := c0["devices"].([]any)
	if len(devs0) != 1 {
		t.Fatalf("expected 1 pending device slot, got %d: %+v", len(devs0), devs0)
	}
	p0 := devs0[0].(map[string]any)
	if p0["state"] != "pending" || int(p0["maxUses"].(float64)) != 5 || int(p0["uses"].(float64)) != 0 || int(p0["remainingUses"].(float64)) != 5 {
		t.Fatalf("unexpected pending device view: %+v", p0)
	}

	// 3. Device 1 redeems the reusable invite.
	st1, dev1, hdr1 := redeemWithHeaders(t, env.manager, reuseCode, email, false)
	if st1 != http.StatusOK {
		t.Fatalf("device 1 redeem failed: %d", st1)
	}
	salt1 := hdr1.Get(hdrChallengeSalt)
	if !validHex(salt1, 64) {
		t.Fatalf("device 1 missing valid session salt: %q", salt1)
	}

	// Verify 1 active + 1 pending reusable invite in GET /v1/agent/customers.
	rw, custResp = env.do(http.MethodGet, "/v1/agent/customers", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("GET /v1/agent/customers after dev1 failed: %d", rw.Code)
	}
	c1 := custResp["data"].(map[string]any)["items"].([]any)[0].(map[string]any)
	if c1["access"].(map[string]any)["state"] != "active" {
		t.Fatalf("expected access.state=active after dev1 redeem, got %+v", c1["access"])
	}
	var pending1, active1 map[string]any
	for _, rawD := range c1["devices"].([]any) {
		d := rawD.(map[string]any)
		switch d["state"] {
		case "pending":
			pending1 = d
		case "active":
			active1 = d
		}
	}
	if pending1 == nil || active1 == nil {
		t.Fatalf("expected 1 pending + 1 active slot, got %+v", c1["devices"])
	}
	if int(pending1["uses"].(float64)) != 1 || int(pending1["remainingUses"].(float64)) != 4 || int(pending1["maxUses"].(float64)) != 5 {
		t.Fatalf("unexpected pending counts after dev1: %+v", pending1)
	}
	if active1["deviceId"] == invDevID || active1["label"] != "设备 1" {
		t.Fatalf("unexpected dev1 slot: id=%v (inv=%s) label=%v", active1["deviceId"], invDevID, active1["label"])
	}

	// 4. Device 2 redeems the EXACT SAME invite code.
	st2, dev2, hdr2 := redeemWithHeaders(t, env.manager, reuseCode, email, false)
	if st2 != http.StatusOK {
		t.Fatalf("device 2 redeem failed: %d", st2)
	}
	salt2 := hdr2.Get(hdrChallengeSalt)
	if !validHex(salt2, 64) {
		t.Fatalf("device 2 missing valid session salt: %q", salt2)
	}
	if dev2.Upload == dev1.Upload {
		t.Fatalf("device 2 reused device 1 upload token")
	}
	if salt2 == salt1 {
		t.Fatalf("device 2 reused device 1 session salt: %s", salt2)
	}

	// CRITICAL: Device 1 MUST NOT be revoked when Device 2 redeems the mode=replace reusable invite!
	c1Code, c1Hdr := checkToken(dev1.Upload)
	c2Code, c2Hdr := checkToken(dev2.Upload)
	if c1Code != http.StatusOK || c2Code != http.StatusOK {
		t.Fatalf("expected both dev1 and dev2 active, got dev1=%d dev2=%d", c1Code, c2Code)
	}
	if c1Hdr.Get("X-Magpie-Family-Device-Count") != "2" || c2Hdr.Get("X-Magpie-Family-Device-Count") != "2" {
		t.Fatalf("expected X-Magpie-Family-Device-Count=2 (active only), got dev1=%q dev2=%q",
			c1Hdr.Get("X-Magpie-Family-Device-Count"), c2Hdr.Get("X-Magpie-Family-Device-Count"))
	}

	// Inspect slots: 2 distinct active deviceIds with auto-numbered labels + 1 pending template (uses=2, remainingUses=3).
	rw, custResp = env.do(http.MethodGet, "/v1/agent/customers", nil, nil, true)
	c2 := custResp["data"].(map[string]any)["items"].([]any)[0].(map[string]any)
	var activeLabels []string
	activeIDs := map[string]bool{}
	var pending2 map[string]any
	for _, rawD := range c2["devices"].([]any) {
		d := rawD.(map[string]any)
		switch d["state"] {
		case "active":
			activeIDs[d["deviceId"].(string)] = true
			activeLabels = append(activeLabels, d["label"].(string))
		case "pending":
			pending2 = d
		}
	}
	slices.Sort(activeLabels)
	if len(activeIDs) != 2 || activeIDs[invDevID] {
		t.Fatalf("expected 2 distinct active deviceIds separate from invite %s, got %+v", invDevID, activeIDs)
	}
	if !slices.Equal(activeLabels, []string{"设备 1", "设备 2"}) {
		t.Fatalf("active labels = %v, want [设备 1 设备 2]", activeLabels)
	}
	if pending2 == nil || int(pending2["uses"].(float64)) != 2 || int(pending2["remainingUses"].(float64)) != 3 {
		t.Fatalf("unexpected pending template after dev2: %+v", pending2)
	}

	// 5. Independent usage uploads from Device 1 ($12.50) and Device 2 ($7.50) sum accurately to $20.00!
	reset := now.Add(4 * 24 * time.Hour)
	upload := func(dev redemption, inputUSD, outputUSD float64, inTok, outTok int64, used float64) {
		t.Helper()
		snap := Snapshot{
			Basis: Basis,
			At:    now.UnixMilli(),
			Windows: []Window{{
				Pool:   "Gemini",
				Codes:  []string{dev.Permit.Code},
				Read:   now.UnixMilli(),
				Reset:  reset.UnixMilli(),
				Used:   &used,
				Last:   now.UnixMilli(),
				AtRead: inputUSD + outputUSD,
				Amount: Amount{
					Input:        inputUSD,
					Output:       outputUSD,
					InputTokens:  inTok,
					OutputTokens: outTok,
					Incomplete:   true,
				},
			}},
		}
		raw, _ := json.Marshal(snap)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/usage", bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+dev.Upload)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		env.manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("upload failed: %d %s", rec.Code, rec.Body.String())
		}
	}
	upload(dev1, 5.0, 7.5, 40_000_000, 60_000_000, 10.0)
	upload(dev2, 2.5, 5.0, 20_000_000, 30_000_000, 15.0)

	// Verify /v1/admin/reports (with audit) renders cleanly with summed total and 2 devices (no pending invite ghost in usage devices).
	repReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3496/v1/admin/reports", nil)
	repReq.RemoteAddr = "127.0.0.1:50001"
	repReq.Header.Set("Authorization", "Bearer "+env.manager.key)
	repReq.Header.Set("Accept", auditMediaType)
	repRec := httptest.NewRecorder()
	env.manager.ServeHTTP(repRec, repReq)
	if repRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/admin/reports failed: %d", repRec.Code)
	}
	var reports AdminReports
	if err := json.Unmarshal(repRec.Body.Bytes(), &reports); err != nil {
		t.Fatalf("decode admin reports failed: %v", err)
	}
	if len(reports.Reports) != 1 || len(reports.Reports[0].Pools) != 1 {
		t.Fatalf("unexpected admin reports shape: %+v", reports)
	}
	m := reports.Reports[0].Pools[0].Members[0]
	if math.Abs(m.USD()-20.0) > 1e-6 || m.TotalTokens != 150_000_000 {
		t.Fatalf("summed usage mismatch: usd=%v tokens=%d (want 20.0, 150M)", m.USD(), m.TotalTokens)
	}
	if m.DeviceCount != 2 || len(m.Devices) != 2 {
		t.Fatalf("expected 2 reporting devices in admin report (pending invite excluded), got count=%d len=%d", m.DeviceCount, len(m.Devices))
	}

	// Verify POST /v1/admin list also exposes maxUses/uses/remainingUses on the pending slot.
	adminReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", strings.NewReader(`{"action":"list"}`))
	adminReq.RemoteAddr = "127.0.0.1:50001"
	adminReq.Header.Set("Authorization", "Bearer "+env.manager.key)
	adminReq.Header.Set("Content-Type", "application/json")
	adminReq.Header.Set("Accept", adminMediaType)
	adminRec := httptest.NewRecorder()
	env.manager.ServeHTTP(adminRec, adminReq)
	if adminRec.Code != http.StatusOK {
		t.Fatalf("POST /v1/admin list failed: %d", adminRec.Code)
	}
	var adminRes AdminResult
	if err := json.Unmarshal(adminRec.Body.Bytes(), &adminRes); err != nil {
		t.Fatalf("decode AdminResult failed: %v", err)
	}
	foundPending := false
	for _, ds := range adminRes.Devices[email] {
		if ds.State == "pending" {
			foundPending = true
			if ds.MaxUses != 5 || ds.Uses == nil || *ds.Uses != 2 || ds.RemainingUses == nil || *ds.RemainingUses != 3 {
				t.Fatalf("unexpected AdminDeviceStatus pending counts: %+v", ds)
			}
		}
	}
	if !foundPending {
		t.Fatalf("pending reusable invite missing from AdminResult.Devices: %+v", adminRes.Devices[email])
	}
}

func TestReusableInviteMaxUsesAndGlobalFiveDeviceCap(t *testing.T) {
	env := newAgentTestEnv(t)

	rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{"name": "Ultra-Cap"}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create family failed: %d", rw.Code)
	}
	const email = "cap-member@example.invalid"
	rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email": email, "family": "Ultra-Cap",
		"order": map[string]any{"start": "2026-12-21", "end": "2027-01-21", "fen": 19900, "product": "Ultra"},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create customer failed: %d", rw.Code)
	}
	env.bindClock()

	// Part A: maxUses=2 enforces exact 2-use limit and removes exhausted template cleanly.
	rw, resp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId": "1", "maxUses": 2, "ttl": "2h",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue maxUses=2 failed: %d", rw.Code)
	}
	code2 := resp["data"].(map[string]any)["inviteCode"].(string)
	for i := 1; i <= 2; i++ {
		st, _, _ := redeemWithHeaders(t, env.manager, code2, email, false)
		if st != http.StatusOK {
			t.Fatalf("redeem %d of maxUses=2 failed: %d", i, st)
		}
	}
	if st, _, _ := redeemWithHeaders(t, env.manager, code2, email, false); st != http.StatusUnauthorized {
		t.Fatalf("3rd redeem of maxUses=2 got %d, want 401", st)
	}
	// Customer devices should contain ONLY the 2 active devices (exhausted template removed).
	rw, custResp := env.do(http.MethodGet, "/v1/agent/customers", nil, nil, true)
	devs := custResp["data"].(map[string]any)["items"].([]any)[0].(map[string]any)["devices"].([]any)
	if len(devs) != 2 {
		t.Fatalf("expected exactly 2 active devices after exhausting maxUses=2, got %d: %+v", len(devs), devs)
	}

	// Part B: Add 2 more devices (total 4 active), then issue add_device maxUses=5 -> 5th succeeds, 6th rejected!
	for i := 3; i <= 4; i++ {
		rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
			"customerId": "1", "mode": "add_device",
		}, nil, true)
		if rw.Code != http.StatusOK {
			t.Fatalf("issue single device %d failed: %d", i, rw.Code)
		}
		if st, _, _ := redeemWithHeaders(t, env.manager, resp["data"].(map[string]any)["inviteCode"].(string), email, false); st != http.StatusOK {
			t.Fatalf("redeem single device %d failed: %d", i, st)
		}
	}
	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId": "1", "mode": "add_device", "maxUses": 5, "ttl": "2h",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue add_device maxUses=5 with 4 active devices failed: %d %s", rw.Code, rw.Body.String())
	}
	codeCap := resp["data"].(map[string]any)["inviteCode"].(string)

	// 5th device succeeds!
	if st, _, _ := redeemWithHeaders(t, env.manager, codeCap, email, false); st != http.StatusOK {
		t.Fatalf("5th device redeem got %d, want 200", st)
	}
	// 6th device rejected cleanly with 401!
	if st, _, _ := redeemWithHeaders(t, env.manager, codeCap, email, false); st != http.StatusUnauthorized {
		t.Fatalf("6th device redeem beyond global cap got %d, want 401", st)
	}
	rw, custResp = env.do(http.MethodGet, "/v1/agent/customers", nil, nil, true)
	devs = custResp["data"].(map[string]any)["items"].([]any)[0].(map[string]any)["devices"].([]any)
	if len(devs) != maxDevicesPerUser {
		t.Fatalf("expected exactly %d active devices at cap, got %d", maxDevicesPerUser, len(devs))
	}

	// Part C: If 3 active + 1 pending single-use + 1 pending reusable(5), reaching 5 active via reusable blocks the old single-use invite too.
	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId": "1", "mode": "replace", "maxUses": 3, "ttl": "2h",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("reset to 3 devices failed: %d", rw.Code)
	}
	code3 := resp["data"].(map[string]any)["inviteCode"].(string)
	for i := 0; i < 3; i++ {
		if st, _, _ := redeemWithHeaders(t, env.manager, code3, email, false); st != http.StatusOK {
			t.Fatalf("redeem %d/3 failed: %d", i+1, st)
		}
	}
	rw, singleResp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId": "1", "mode": "add_device", "ttl": "2h",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue 4th pending single-use failed: %d", rw.Code)
	}
	staleSingleCode := singleResp["data"].(map[string]any)["inviteCode"].(string)
	rw, reuseResp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId": "1", "mode": "add_device", "maxUses": 5, "ttl": "2h",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue 5th pending reusable failed: %d", rw.Code)
	}
	fillCode := reuseResp["data"].(map[string]any)["inviteCode"].(string)
	// Redeem 4th and 5th via reusable invite -> hits global cap 5.
	for i := 4; i <= 5; i++ {
		if st, _, _ := redeemWithHeaders(t, env.manager, fillCode, email, false); st != http.StatusOK {
			t.Fatalf("fill redeem %d failed: %d", i, st)
		}
	}
	// Now the previously issued single-use pending invite MUST be rejected (401) because activeCount == 5!
	if st, _, _ := redeemWithHeaders(t, env.manager, staleSingleCode, email, false); st != http.StatusUnauthorized {
		t.Fatalf("single-use pending invite exceeded 5-device cap: got %d, want 401", st)
	}
}

func TestReusableInviteExpiryAndSelectiveRevoke(t *testing.T) {
	env := newAgentTestEnv(t)
	now := env.now()

	rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{"name": "Ultra-Revoke"}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create family failed: %d", rw.Code)
	}
	const email = "revoke-member@example.invalid"
	rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email": email, "family": "Ultra-Revoke",
		"order": map[string]any{"start": "2026-12-21", "end": "2027-01-21", "fen": 19900, "product": "Ultra"},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create customer failed: %d", rw.Code)
	}
	env.bindClock()

	checkToken := func(token string) int {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/check", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		env.manager.ServeHTTP(rec, req)
		return rec.Code
	}

	// 1. Issue maxUses=5, ttl=1h; Device 1 redeems; then TTL expires.
	rw, resp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId": "1", "maxUses": 5, "ttl": "1h",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue failed: %d", rw.Code)
	}
	codeExp := resp["data"].(map[string]any)["inviteCode"].(string)
	st1, dev1, _ := redeemWithHeaders(t, env.manager, codeExp, email, false)
	if st1 != http.StatusOK {
		t.Fatalf("dev1 redeem failed: %d", st1)
	}

	// Advance clock past TTL (+61m).
	env.clock.Store(now.Add(61 * time.Minute).UnixMilli())
	if st2, _, _ := redeemWithHeaders(t, env.manager, codeExp, email, false); st2 != http.StatusUnauthorized {
		t.Fatalf("expired reusable invite still redeemed: %d", st2)
	}
	if checkToken(dev1.Upload) != http.StatusOK {
		t.Fatalf("dev1 should stay active after invite TTL expired")
	}
	// Expired partially-used template should not show as a ghost expired device.
	rw, custResp := env.do(http.MethodGet, "/v1/agent/customers", nil, nil, true)
	devs := custResp["data"].(map[string]any)["items"].([]any)[0].(map[string]any)["devices"].([]any)
	if len(devs) != 1 || devs[0].(map[string]any)["state"] != "active" {
		t.Fatalf("expected only active dev1 after partially-used invite expired, got %+v", devs)
	}

	// 2. Issue another reusable invite (add_device, maxUses=4, ttl=2h), redeem dev2, then revoke ONLY the invite deviceId!
	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId": "1", "mode": "add_device", "maxUses": 4, "ttl": "2h",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue second reusable invite failed: %d", rw.Code)
	}
	invID2 := resp["data"].(map[string]any)["deviceId"].(string)
	code2 := resp["data"].(map[string]any)["inviteCode"].(string)
	st2, dev2, _ := redeemWithHeaders(t, env.manager, code2, email, false)
	if st2 != http.StatusOK {
		t.Fatalf("dev2 redeem failed: %d", st2)
	}
	rw, revResp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"action": "revoke", "customerId": "1", "deviceId": invID2,
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("revoke reusable invite slot failed: %d %s", rw.Code, rw.Body.String())
	}
	if int(revResp["data"].(map[string]any)["remainingDeviceCount"].(float64)) != 2 {
		t.Fatalf("expected 2 remaining active devices after revoking invite slot, got %+v", revResp["data"])
	}
	// Further redeems of code2 MUST fail, while dev1 & dev2 stay active!
	if st3, _, _ := redeemWithHeaders(t, env.manager, code2, email, false); st3 != http.StatusUnauthorized {
		t.Fatalf("revoked reusable invite still redeemed: %d", st3)
	}
	if checkToken(dev1.Upload) != http.StatusOK || checkToken(dev2.Upload) != http.StatusOK {
		t.Fatalf("active devices were corrupted by invite-slot revoke: dev1=%d dev2=%d", checkToken(dev1.Upload), checkToken(dev2.Upload))
	}

	// 3. Full customer revoke invalidates all active devices AND any pending reusable invite.
	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId": "1", "mode": "add_device", "maxUses": 3, "ttl": "2h",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue third reusable invite failed: %d", rw.Code)
	}
	code3 := resp["data"].(map[string]any)["inviteCode"].(string)
	rw, _ = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"action": "revoke", "customerId": "1",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("full customer revoke failed: %d", rw.Code)
	}
	if checkToken(dev1.Upload) != http.StatusUnauthorized || checkToken(dev2.Upload) != http.StatusUnauthorized {
		t.Fatalf("full revoke left active devices alive")
	}
	if st, _, _ := redeemWithHeaders(t, env.manager, code3, email, false); st != http.StatusUnauthorized {
		t.Fatalf("full revoke left pending reusable invite alive: %d", st)
	}
}

func TestReusableInvitePersistenceReloadAndLegacyAccess(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)

	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetNow(func() time.Time { return now })

	doAgent := func(m *Managed, method, path string, body any) (*httptest.ResponseRecorder, map[string]any) {
		t.Helper()
		var reader *bytes.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			reader = bytes.NewReader(raw)
		} else {
			reader = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, "http://127.0.0.1:3496"+path, reader)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+m.key)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, req)
		var parsed map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &parsed)
		return rec, parsed
	}

	rw, _ := doAgent(manager, http.MethodPost, "/v1/agent/families", map[string]any{"name": "Ultra-Persist"})
	if rw.Code != http.StatusOK {
		t.Fatalf("create family failed: %d", rw.Code)
	}
	const email = "persist@example.invalid"
	const legacyEmail = "legacy@example.invalid"
	for _, em := range []string{email, legacyEmail} {
		rw, _ = doAgent(manager, http.MethodPost, "/v1/agent/customers", map[string]any{
			"email": em, "family": "Ultra-Persist",
			"order": map[string]any{"start": "2026-12-21", "end": "2027-01-21", "fen": 19900, "product": "Ultra"},
		})
		if rw.Code != http.StatusOK {
			t.Fatalf("create customer %s failed: %d", em, rw.Code)
		}
	}

	// Issue maxUses=4 and redeem 1 device before restart.
	rw, resp := doAgent(manager, http.MethodPost, "/v1/agent/invites", map[string]any{
		"email": email, "maxUses": 4, "ttl": "12h",
	})
	if rw.Code != http.StatusOK {
		t.Fatalf("issue failed: %d", rw.Code)
	}
	reuseCode := resp["data"].(map[string]any)["inviteCode"].(string)
	st1, dev1, _ := redeemWithHeaders(t, manager, reuseCode, email, false)
	if st1 != http.StatusOK {
		t.Fatalf("dev1 redeem failed: %d", st1)
	}

	// Inject a legacy pending invite (no maxUses/uses fields) directly into access.json for legacyEmail.
	rawAccess, err := os.ReadFile(filepath.Join(dir, "access.json"))
	if err != nil {
		t.Fatal(err)
	}
	var diskRecords map[string]any
	if err := json.Unmarshal(rawAccess, &diskRecords); err != nil {
		t.Fatal(err)
	}
	legacySecret := randomKey()
	legacyProof := identityTag(legacySecret, legacyEmail)
	legacySalt := digest(legacySecret)
	legacyCode16 := identityTag(legacySalt, legacyEmail)[:16]
	legacyInvite := legacySecret + legacyCode16
	legacyPID := manager.book.Customers[1].person().id("Ultra-Persist")
	diskRecords[legacyPID] = map[string]any{
		"devices": []any{
			map[string]any{
				"deviceId": "dev_legacy01",
				"label":    "旧版单次码",
				"exchange": digest(legacyProof),
				"expires":  now.Add(2 * time.Hour).UnixMilli(),
				"issuedAt": now.UnixMilli(),
				"permit": map[string]any{
					"salt":       legacySalt,
					"code":       legacyCode16,
					"from":       now.UnixMilli(),
					"until":      now.Add(30 * 24 * time.Hour).UnixMilli(),
					"fullLedger": false,
				},
			},
		},
	}
	updatedAccess, _ := json.Marshal(diskRecords)
	if err := os.WriteFile(filepath.Join(dir, "access.json"), updatedAccess, 0600); err != nil {
		t.Fatal(err)
	}

	// Reload fresh Managed instance from disk (simulating restart).
	reloaded, err := NewManaged(dir)
	if err != nil {
		t.Fatalf("NewManaged reload failed: %v", err)
	}
	reloaded.SetNow(func() time.Time { return now.Add(5 * time.Minute) })

	// Verify maxUses=4, uses=1, remainingUses=3 survived reload.
	rw, custResp := doAgent(reloaded, http.MethodGet, "/v1/agent/customers", nil)
	if rw.Code != http.StatusOK {
		t.Fatalf("GET /v1/agent/customers after reload failed: %d", rw.Code)
	}
	var pendingFound bool
	for _, rawC := range custResp["data"].(map[string]any)["items"].([]any) {
		c := rawC.(map[string]any)
		if c["email"] != email {
			continue
		}
		for _, rawD := range c["devices"].([]any) {
			d := rawD.(map[string]any)
			if d["state"] == "pending" {
				pendingFound = true
				if int(d["maxUses"].(float64)) != 4 || int(d["uses"].(float64)) != 1 || int(d["remainingUses"].(float64)) != 3 {
					t.Fatalf("reloaded pending counts mismatch: %+v", d)
				}
			}
		}
	}
	if !pendingFound {
		t.Fatalf("pending reusable invite lost after reload")
	}

	// Redeem Device 2 after reload -> succeeds, and Device 1 stays active!
	st2, dev2, _ := redeemWithHeaders(t, reloaded, reuseCode, email, false)
	if st2 != http.StatusOK || dev2.Upload == dev1.Upload {
		t.Fatalf("post-reload dev2 redeem failed: status=%d", st2)
	}
	checkReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/check", nil)
	checkReq.RemoteAddr = "127.0.0.1:50001"
	checkReq.Header.Set("Authorization", "Bearer "+dev1.Upload)
	checkRec := httptest.NewRecorder()
	reloaded.ServeHTTP(checkRec, checkReq)
	if checkRec.Code != http.StatusOK {
		t.Fatalf("dev1 failed /v1/check after reload: %d", checkRec.Code)
	}

	// Legacy access.json invite without maxUses behaves identically to maxUses=1 (2nd redeem fails 401).
	if st, _, _ := redeemWithHeaders(t, reloaded, legacyInvite, legacyEmail, false); st != http.StatusOK {
		t.Fatalf("legacy invite 1st redeem failed: %d", st)
	}
	if st, _, _ := redeemWithHeaders(t, reloaded, legacyInvite, legacyEmail, false); st != http.StatusUnauthorized {
		t.Fatalf("legacy invite 2nd redeem got %d, want 401", st)
	}
}

func TestReusableInviteDefaultSingleUseAndValidation(t *testing.T) {
	env := newAgentTestEnv(t)

	rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{"name": "Ultra-Val"}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create family failed: %d", rw.Code)
	}
	const email = "val@example.invalid"
	rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email": email, "family": "Ultra-Val",
		"order": map[string]any{"start": "2026-12-21", "end": "2027-01-21", "fen": 19900, "product": "Ultra"},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create customer failed: %d", rw.Code)
	}
	env.bindClock()

	// 1. Validation rejections on /v1/agent/invites
	badPayloads := []map[string]any{
		{"customerId": "1", "maxUses": -1},
		{"customerId": "1", "maxUses": 6},
		{"customerId": "1", "maxUses": 6, "dryRun": true},
		{"action": "revoke", "customerId": "1", "maxUses": 2},
		{"action": "revoke", "customerId": "1", "maxUses": -1},
	}
	for idx, payload := range badPayloads {
		rw, resp := env.do(http.MethodPost, "/v1/agent/invites", payload, nil, true)
		if rw.Code != http.StatusBadRequest || resp["error"].(map[string]any)["code"] != "validation_error" {
			t.Fatalf("badPayload[%d] (%v): got status=%d resp=%+v, want 400 validation_error", idx, payload, rw.Code, resp)
		}
	}

	// 2. Validation rejections on /v1/admin
	adminCall := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+env.manager.key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		rec := httptest.NewRecorder()
		env.manager.ServeHTTP(rec, req)
		return rec
	}
	rev := strconv.Itoa(env.manager.book.Revision)
	for _, body := range []string{
		`{"action":"invite","email":"` + email + `","revision":` + rev + `,"maxUses":-1}`,
		`{"action":"invite","email":"` + email + `","revision":` + rev + `,"maxUses":6}`,
		`{"action":"revoke","email":"` + email + `","revision":` + rev + `,"maxUses":2}`,
	} {
		rec := adminCall(body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("/v1/admin bad body %s: got %d (%s), want 400", body, rec.Code, rec.Body.String())
		}
	}

	// 3. dryRun with maxUses=5 returns preview without mutating access.json
	rw, dryResp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"action": "issue", "email": email, "mode": "add_device", "maxUses": 5, "ttl": "24h", "dryRun": true,
	}, nil, true)
	if rw.Code != http.StatusOK || dryResp["ok"] != true {
		t.Fatalf("dryRun failed: %d %+v", rw.Code, dryResp)
	}
	preview := dryResp["data"].(map[string]any)["preview"].(map[string]any)
	if int(preview["maxUses"].(float64)) != 5 || int(preview["uses"].(float64)) != 0 || int(preview["remainingUses"].(float64)) != 5 {
		t.Fatalf("unexpected dryRun preview: %+v", preview)
	}
	if _, err := os.Stat(filepath.Join(env.dir, "access.json")); !os.IsNotExist(err) {
		t.Fatalf("dryRun should not create access.json, err=%v", err)
	}

	// 4. Default maxUses omitted behaves 100% identically to single-use (2nd redeem fails 401)
	rw, resp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId":     "1",
		"idempotencyKey": "idem-maxuses-test",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("default single-use issue failed: %d", rw.Code)
	}
	d := resp["data"].(map[string]any)
	if int(d["maxUses"].(float64)) != 1 || int(d["remainingUses"].(float64)) != 1 {
		t.Fatalf("expected default maxUses=1, got %+v", d)
	}
	code1 := d["inviteCode"].(string)
	if st, _, _ := redeemWithHeaders(t, env.manager, code1, email, false); st != http.StatusOK {
		t.Fatalf("single-use 1st redeem failed: %d", st)
	}
	if st, _, _ := redeemWithHeaders(t, env.manager, code1, email, false); st != http.StatusUnauthorized {
		t.Fatalf("single-use 2nd redeem got %d, want 401", st)
	}

	// 5. Idempotency conflict when same key is sent with different maxUses
	rw, conflictResp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId":     "1",
		"maxUses":        5,
		"idempotencyKey": "idem-maxuses-test",
	}, nil, true)
	if rw.Code != http.StatusConflict || conflictResp["error"].(map[string]any)["code"] != "idempotency_conflict" {
		t.Fatalf("expected 409 idempotency_conflict for differing maxUses, got %d %+v", rw.Code, conflictResp)
	}
}

func TestReusableInviteHistoryFromAllowNativeRemoteAndCustomLabel(t *testing.T) {
	env := newAgentTestEnv(t)
	now := env.now()

	rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{"name": "Ultra-Opts"}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create family failed: %d", rw.Code)
	}
	const email = "opts@example.invalid"
	rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email": email, "family": "Ultra-Opts",
		"order": map[string]any{"start": "2026-12-01", "end": "2027-01-31", "fen": 19900, "product": "Ultra"},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create customer failed: %d", rw.Code)
	}
	env.bindClock()

	explicitHist := now.Add(-48 * time.Hour).UnixMilli()
	rw, resp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId":        "1",
		"maxUses":           3,
		"deviceLabel":       "办公电脑",
		"historyFrom":       explicitHist,
		"allowNativeRemote": true,
		"ttl":               "12h",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue with options failed: %d %s", rw.Code, rw.Body.String())
	}
	code := resp["data"].(map[string]any)["inviteCode"].(string)

	st1, dev1, _ := redeemWithHeaders(t, env.manager, code, email, true)
	st2, dev2, _ := redeemWithHeaders(t, env.manager, code, email, true)
	if st1 != http.StatusOK || st2 != http.StatusOK {
		t.Fatalf("redeems failed: st1=%d st2=%d", st1, st2)
	}
	if dev1.Permit.HistoryFrom != explicitHist || dev2.Permit.HistoryFrom != explicitHist {
		t.Fatalf("HistoryFrom not honored on both devices: dev1=%d dev2=%d want=%d",
			dev1.Permit.HistoryFrom, dev2.Permit.HistoryFrom, explicitHist)
	}

	// Inspect access.json to verify AllowNativeRemote=true and collision-free labels on both minted devices.
	records, unlock, err := env.manager.service.lockAccess()
	if err != nil {
		t.Fatal(err)
	}
	pid := env.manager.book.Customers[0].person().id("Ultra-Opts")
	slots := records[pid].slots()
	unlock()

	var activeLabels []string
	for _, s := range slots {
		if !s.isActive(now) {
			continue
		}
		if !s.AllowNativeRemote {
			t.Fatalf("active slot %s lost AllowNativeRemote=true", s.DeviceID)
		}
		activeLabels = append(activeLabels, s.Label)
	}
	slices.Sort(activeLabels)
	if !slices.Equal(activeLabels, []string{"办公电脑", "办公电脑 2"}) {
		t.Fatalf("custom labels = %v, want [办公电脑 办公电脑 2]", activeLabels)
	}
}

func TestReusableInviteConcurrentRedeemAtomic(t *testing.T) {
	env := newAgentTestEnv(t)

	rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{"name": "Ultra-Conc"}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create family failed: %d", rw.Code)
	}
	const email = "conc@example.invalid"
	rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email": email, "family": "Ultra-Conc",
		"order": map[string]any{"start": "2026-12-21", "end": "2027-01-21", "fen": 19900, "product": "Ultra"},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create customer failed: %d", rw.Code)
	}
	env.bindClock()

	rw, resp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId": "1", "maxUses": 3, "ttl": "1h",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue failed: %d", rw.Code)
	}
	code := resp["data"].(map[string]any)["inviteCode"].(string)
	proof := identityTag(code[:64], email)

	const workers = 10
	start := make(chan struct{})
	var okCount, unauthCount, otherCount atomic.Int32
	var mu sync.Mutex
	tokens := map[string]bool{}
	salts := map[string]bool{}
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
			req.RemoteAddr = fmt.Sprintf("198.51.100.%d:50001", idx+1)
			req.Header.Set("Authorization", "Bearer "+proof)
			rec := httptest.NewRecorder()
			env.manager.ServeHTTP(rec, req)
			switch rec.Code {
			case http.StatusOK:
				okCount.Add(1)
				var r redemption
				if err := json.Unmarshal(rec.Body.Bytes(), &r); err == nil {
					mu.Lock()
					tokens[r.Upload] = true
					salts[rec.Header().Get(hdrChallengeSalt)] = true
					mu.Unlock()
				}
			case http.StatusUnauthorized:
				unauthCount.Add(1)
			default:
				otherCount.Add(1)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if okCount.Load() != 3 || unauthCount.Load() != 7 || otherCount.Load() != 0 {
		t.Fatalf("concurrent redeem counts: ok=%d unauth=%d other=%d (want 3, 7, 0)",
			okCount.Load(), unauthCount.Load(), otherCount.Load())
	}
	if len(tokens) != 3 || len(salts) != 3 {
		t.Fatalf("expected 3 unique tokens & salts, got tokens=%d salts=%d", len(tokens), len(salts))
	}
}

func TestReusableInviteClientJoinWireCompatibility(t *testing.T) {
	env := newAgentTestEnv(t)
	now := env.now()

	rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{"name": "Ultra-Wire"}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create family failed: %d", rw.Code)
	}
	const email = "wire@example.invalid"
	rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email": email, "family": "Ultra-Wire",
		"order": map[string]any{"start": "2026-12-21", "end": "2027-01-21", "fen": 19900, "product": "Ultra"},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create customer failed: %d", rw.Code)
	}
	env.bindClock()

	rw, resp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId": "1", "maxUses": 2, "ttl": "1h",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue failed: %d", rw.Code)
	}
	code := resp["data"].(map[string]any)["inviteCode"].(string)

	httpSrv := httptest.NewServer(env.manager)
	t.Cleanup(httpSrv.Close)

	joinInSandbox := func() string {
		t.Helper()
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
		if err := Join(t.Context(), httpSrv.URL, code, email); err != nil {
			t.Fatalf("family.Join failed: %v", err)
		}
		client, err := Load()
		if err != nil {
			t.Fatalf("family.Load failed: %v", err)
		}
		slots := client.Slots()
		if len(slots) != 1 || !slots[0].LocalPermit(email, now) {
			t.Fatalf("unexpected client slots after Join: %+v", slots)
		}
		return slots[0].Upload
	}

	tok1 := joinInSandbox()
	tok2 := joinInSandbox()
	if tok1 == "" || tok2 == "" || tok1 == tok2 {
		t.Fatalf("expected 2 distinct tokens from family.Join, got %q and %q", tok1, tok2)
	}

	// 3rd Join fails cleanly (maxUses=2 exhausted).
	home3 := t.TempDir()
	t.Setenv("HOME", home3)
	t.Setenv("USERPROFILE", home3)
	t.Setenv("APPDATA", filepath.Join(home3, "AppData", "Roaming"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home3, ".config"))
	if err := Join(t.Context(), httpSrv.URL, code, email); err == nil {
		t.Fatalf("expected 3rd family.Join to fail after maxUses=2 exhausted")
	}
}
