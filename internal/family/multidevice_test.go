package family

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMultiDeviceLegacyAccessAndLedgerCompatibility(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	reset := now.Add(4 * 24 * time.Hour)

	// 1. Seed customers.json with two members in Ultra-Legacy.
	book := directory{
		Name:     "Ultra-Legacy",
		Revision: 30,
		Families: []string{"Ultra-Legacy"},
		Customers: []Customer{
			{
				Email:      "member-a@example.invalid",
				Salutation: "MemberA",
				Alias:      "MemberA",
				Source:     "wechat",
				Intent:     "愿意续费",
				Family:     "Ultra-Legacy",
				Terms:      []Term{{Start: "2026-12-01", End: "2027-01-01", Fen: 19900, Product: "Ultra"}},
			},
			{
				Email:      "member-b@example.invalid",
				Salutation: "MemberB",
				Alias:      "MemberB",
				Source:     "wechat",
				Intent:     "待跟进",
				Family:     "Ultra-Legacy",
				Terms:      []Term{{Start: "2026-12-21", End: "2027-01-21", Fen: 19900, Product: "Ultra"}},
			},
		},
	}
	rawBook, err := json.Marshal(book)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "customers.json"), rawBook, 0600); err != nil {
		t.Fatal(err)
	}

	// 2. Write a LEGACY flat access.json (no "devices" key):
	//    - Member A: active upload token + heartbeat
	//    - Member B: live pending 12h invite (mirrors live pending invite preservation)
	tokenA := randomKey()
	saltA := randomKey()
	codeA := identityTag(saltA, "member-a@example.invalid")[:16]
	secretB := randomKey()
	proofB := identityTag(secretB, "member-b@example.invalid")
	saltB := digest(secretB)
	codeB := identityTag(saltB, "member-b@example.invalid")[:16]
	pidA := book.Customers[0].person().id("Ultra-Legacy")
	pidB := book.Customers[1].person().id("Ultra-Legacy")

	legacyAccess := map[string]any{
		pidA: map[string]any{
			"upload": digest(tokenA),
			"permit": map[string]any{
				"salt":        saltA,
				"code":        codeA,
				"from":        now.Add(-24 * time.Hour).UnixMilli(),
				"until":       now.Add(29 * 24 * time.Hour).UnixMilli(),
				"fullLedger":  false,
				"historyFrom": now.Add(-8 * 24 * time.Hour).UnixMilli(),
			},
			"client":   "agy",
			"version":  "0.4.5",
			"state":    "sent",
			"lastSeen": now.Add(-2 * time.Minute).UnixMilli(),
		},
		pidB: map[string]any{
			"exchange": digest(proofB),
			"expires":  now.Add(12 * time.Hour).UnixMilli(),
			"history":  true,
			"permit": map[string]any{
				"salt":       saltB,
				"code":       codeB,
				"from":       now.Add(-10 * time.Minute).UnixMilli(),
				"until":      now.Add(30 * 24 * time.Hour).UnixMilli(),
				"fullLedger": false,
			},
		},
	}
	rawAccess, err := json.Marshal(legacyAccess)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "access.json"), rawAccess, 0600); err != nil {
		t.Fatal(err)
	}

	// 3. Write a LEGACY weekly ledger JSON (no "DeviceEntries" key) with Member A's $203.50 / 662M tokens.
	usedVal := 42.0
	memberKeyA := digest("member-a@example.invalid")
	legacyLedger := map[string]any{
		"Gemini": map[string]any{
			"Current": map[string]any{
				"Reset": reset.UnixMilli(),
				"Entries": map[string]any{
					memberKeyA: map[string]any{
						"At":           now.Add(-5 * time.Minute).UnixMilli(),
						"pool":         "Gemini",
						"codes":        []string{codeA},
						"read":         now.Add(-5 * time.Minute).UnixMilli(),
						"reset":        reset.UnixMilli(),
						"used":         usedVal,
						"last":         now.Add(-6 * time.Minute).UnixMilli(),
						"atRead":       203.5,
						"input":        50.5,
						"output":       103.0,
						"cache":        50.0,
						"inputTokens":  int64(200_000_000),
						"outputTokens": int64(62_000_000),
						"cacheTokens":  int64(400_000_000),
					},
				},
				"FirstRead": now.Add(-5 * time.Minute).UnixMilli(),
				"Read":      now.Add(-5 * time.Minute).UnixMilli(),
				"Used":      usedVal,
			},
			"History": []any{},
		},
	}
	rawLedger, err := json.Marshal(legacyLedger)
	if err != nil {
		t.Fatal(err)
	}
	ledgerPath := filepath.Join(dir, digest(Basis+"\x00Ultra-Legacy")+".json")
	if err := os.WriteFile(ledgerPath, rawLedger, 0600); err != nil {
		t.Fatal(err)
	}

	// 4. Load Managed server and verify ZERO breakage of legacy token, pending invite, and ledger totals.
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatalf("NewManaged failed on legacy state: %v", err)
	}
	manager.service.Now = func() time.Time { return now }

	// Legacy token A authenticates on /v1/check.
	checkReq := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
	checkReq.RemoteAddr = "127.0.0.1:50001"
	checkReq.Header.Set("Authorization", "Bearer "+tokenA)
	checkReq.Header.Set("Accept", "application/vnd.magpie.family-report+json")
	checkReq.Header.Set("X-Magpie-Family-Metrics", "1")
	checkRec := httptest.NewRecorder()
	manager.ServeHTTP(checkRec, checkReq)
	if checkRec.Code != http.StatusOK {
		t.Fatalf("legacy tokenA /v1/check failed: %d %s", checkRec.Code, checkRec.Body.String())
	}
	if gotHdr := checkRec.Header().Get("X-Magpie-Family-Device-Count"); gotHdr != "1" {
		t.Fatalf("expected X-Magpie-Family-Device-Count=1, got %q", gotHdr)
	}
	var mRep memberReport
	if err := decode(checkRec.Body.Bytes(), &mRep); err != nil {
		t.Fatalf("decode memberReport failed: %v", err)
	}
	if len(mRep.Members) != 2 || len(mRep.Members[0].Usage) != 1 {
		t.Fatalf("unexpected member report: %+v", mRep)
	}
	if math.Abs(mRep.Members[0].Usage[0].USD()-203.5) > 1e-6 || mRep.Members[0].Usage[0].TotalTokens != 662_000_000 {
		t.Fatalf("legacy ledger totals drifted: usd=%v tokens=%d", mRep.Members[0].Usage[0].USD(), mRep.Members[0].Usage[0].TotalTokens)
	}

	// Legacy pending 12h invite for Member B still redeems cleanly at +11h!
	manager.service.Now = func() time.Time { return now.Add(11 * time.Hour) }
	redeemReq := httptest.NewRequest(http.MethodPost, "/v1/redeem", nil)
	redeemReq.Header.Set("Authorization", "Bearer "+proofB)
	redeemReq.Header.Set("X-Magpie-Family-History", "allow")
	redeemRec := httptest.NewRecorder()
	manager.ServeHTTP(redeemRec, redeemReq)
	if redeemRec.Code != http.StatusOK {
		t.Fatalf("legacy pending 12h invite failed to redeem at +11h: %d %s", redeemRec.Code, redeemRec.Body.String())
	}
	var redeemedB redemption
	if err := json.Unmarshal(redeemRec.Body.Bytes(), &redeemedB); err != nil || redeemedB.Upload == "" {
		t.Fatalf("invalid redemption payload: %v %s", err, redeemRec.Body.String())
	}
	// Replay of legacy invite fails.
	replayReq := httptest.NewRequest(http.MethodPost, "/v1/redeem", nil)
	replayReq.Header.Set("Authorization", "Bearer "+proofB)
	replayRec := httptest.NewRecorder()
	manager.ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusUnauthorized {
		t.Fatalf("legacy invite redeemed twice: %d", replayRec.Code)
	}

	// Legacy token A STILL uploads cleanly after Member B redeemed!
	manager.service.Now = func() time.Time { return now }
	usedAfter := 43.0
	snapA := Snapshot{
		Basis: Basis,
		At:    now.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{codeA},
			Read:   now.UnixMilli(),
			Reset:  reset.UnixMilli(),
			Used:   &usedAfter,
			Last:   now.Add(-1 * time.Minute).UnixMilli(),
			AtRead: 210.0,
			Amount: Amount{
				Input: 52.0, Output: 106.0, Cache: 52.0,
				InputTokens: 205_000_000, OutputTokens: 65_000_000, CacheTokens: 410_000_000,
				Incomplete: true,
			},
		}},
	}
	rawSnap, _ := json.Marshal(snapA)
	upReq := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(rawSnap))
	upReq.RemoteAddr = "127.0.0.1:50001"
	upReq.Header.Set("Authorization", "Bearer "+tokenA)
	upReq.Header.Set("Content-Type", "application/json")
	upRec := httptest.NewRecorder()
	manager.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusNoContent {
		t.Fatalf("legacy tokenA upload failed: %d", upRec.Code)
	}
}

func TestMultiDeviceLifecycleAndCapAndRevoke(t *testing.T) {
	env := newAgentTestEnv(t)
	now := env.now()

	rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{"name": "Ultra-Multi"}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create family failed: %d", rw.Code)
	}
	rw, _ = env.do(http.MethodPost, "/v1/agent/families", map[string]any{"name": "Ultra-Other"}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create second family failed: %d", rw.Code)
	}
	const email = "multi-user@example.invalid"
	rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email": email, "salutation": "MultiUser", "family": "Ultra-Multi",
		"order": map[string]any{"start": "2026-12-21", "end": "2027-01-21", "fen": 19900, "product": "Ultra"},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create customer failed: %d %s", rw.Code, rw.Body.String())
	}
	env.bindClock()

	redeem := func(code string) redemption {
		t.Helper()
		proof := identityTag(code[:64], email)
		req := httptest.NewRequest(http.MethodPost, "/v1/redeem", nil)
		req.Header.Set("Authorization", "Bearer "+proof)
		req.Header.Set("X-Magpie-Family-History", "allow")
		rec := httptest.NewRecorder()
		env.manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("redeem failed: %d %s", rec.Code, rec.Body.String())
		}
		var out redemption
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	checkToken := func(token string) int {
		req := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		env.manager.ServeHTTP(rec, req)
		return rec.Code
	}

	// 1. Issue & redeem Device 1 ("主力机")
	rw, resp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId":  "1",
		"deviceLabel": "主力机",
		"ttl":         "12h",
		"backfill7d":  true,
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue dev1 failed: %d %s", rw.Code, rw.Body.String())
	}
	d1Data := resp["data"].(map[string]any)
	dev1ID := d1Data["deviceId"].(string)
	if d1Data["deviceLabel"] != "主力机" || int(d1Data["ttlMinutes"].(float64)) != 720 || !strings.HasPrefix(dev1ID, "dev_") {
		t.Fatalf("unexpected dev1 invite metadata: %+v", d1Data)
	}
	dev1 := redeem(d1Data["inviteCode"].(string))

	// 2. Default invite (no mode passed) when active device exists -> defaults to add_device & preserves Device 1!
	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId":  "1",
		"deviceLabel": "公司电脑",
		"ttlMinutes":  60,
		"backfill7d":  true,
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue dev2 failed: %d %s", rw.Code, rw.Body.String())
	}
	d2Data := resp["data"].(map[string]any)
	dev2ID := d2Data["deviceId"].(string)
	if d2Data["mode"] != "add_device" || d2Data["deviceLabel"] != "公司电脑" || int(d2Data["activeDeviceCount"].(float64)) != 1 || int(d2Data["ttlMinutes"].(float64)) != 60 {
		t.Fatalf("unexpected dev2 invite metadata: %+v", d2Data)
	}
	dev2 := redeem(d2Data["inviteCode"].(string))
	if checkToken(dev1.Upload) != http.StatusOK || checkToken(dev2.Upload) != http.StatusOK {
		t.Fatalf("both dev1 and dev2 must remain active: dev1=%d dev2=%d", checkToken(dev1.Upload), checkToken(dev2.Upload))
	}

	// 3. Issue 3 more pending invites (dev3, dev4, dev5) to hit cap 5; 6th invite must fail 400 validation_error (both dryRun and live).
	for i := 3; i <= 5; i++ {
		rw, _ = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
			"customerId": "1",
			"mode":       "add_device",
			"ttl":        "10m",
		}, nil, true)
		if rw.Code != http.StatusOK {
			t.Fatalf("issue dev%d failed: %d %s", i, rw.Code, rw.Body.String())
		}
	}
	for _, dry := range []bool{true, false} {
		rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
			"customerId": "1",
			"mode":       "add_device",
			"dryRun":     dry,
		}, nil, true)
		if rw.Code != http.StatusBadRequest || resp["error"].(map[string]any)["code"] != "validation_error" {
			t.Fatalf("cap 5 not enforced (dryRun=%v): %d %v", dry, rw.Code, resp)
		}
	}

	// 4. Advance clock by 11 minutes: the 3 pending 10m invites expire and are pruned automatically, allowing a new invite!
	env.clock.Store(now.Add(11 * time.Minute).UnixMilli())
	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId":  "1",
		"mode":        "add_device",
		"deviceLabel": "家里台式机",
		"dryRun":      true,
	}, nil, true)
	if rw.Code != http.StatusOK || resp["ok"] != true {
		t.Fatalf("expected expired pending invites to be pruned on dryRun: %d %v", rw.Code, resp)
	}
	if int(resp["data"].(map[string]any)["preview"].(map[string]any)["activeDeviceCount"].(float64)) != 2 {
		t.Fatalf("expected 2 active devices after pruning expired pending invites: %+v", resp["data"])
	}

	// 5. Per-device revoke kicks ONLY Device 2; Device 1 stays active!
	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"action":     "revoke",
		"customerId": "1",
		"deviceId":   dev2ID,
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("per-device revoke failed: %d %s", rw.Code, rw.Body.String())
	}
	if resp["data"].(map[string]any)["revokedAll"] != false || resp["data"].(map[string]any)["deviceId"] != dev2ID {
		t.Fatalf("unexpected per-device revoke response: %+v", resp["data"])
	}
	if checkToken(dev2.Upload) != http.StatusUnauthorized {
		t.Fatalf("revoked dev2 still authorized")
	}
	if checkToken(dev1.Upload) != http.StatusOK {
		t.Fatalf("dev1 was kicked by per-device revoke of dev2")
	}

	// 6. mode: "replace" kicks ALL existing devices and issues 1 fresh invite.
	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId":  "1",
		"mode":        "replace",
		"deviceLabel": "新主力机",
		"ttl":         "2h",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("replace invite failed: %d %s", rw.Code, rw.Body.String())
	}
	if checkToken(dev1.Upload) != http.StatusUnauthorized {
		t.Fatalf("replace mode did not revoke existing dev1")
	}
	devNew1 := redeem(resp["data"].(map[string]any)["inviteCode"].(string))
	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId":  "1",
		"mode":        "add_device",
		"deviceLabel": "新笔记本",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("add_device after replace failed: %d", rw.Code)
	}
	devNew2 := redeem(resp["data"].(map[string]any)["inviteCode"].(string))
	if checkToken(devNew1.Upload) != http.StatusOK || checkToken(devNew2.Upload) != http.StatusOK {
		t.Fatalf("both new devices should be active")
	}

	// 7. Changing customer's family revokes ALL devices automatically!
	rw, _ = env.do(http.MethodPatch, "/v1/agent/customers/1", map[string]any{
		"family": "Ultra-Other",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("move family failed: %d %s", rw.Code, rw.Body.String())
	}
	if checkToken(devNew1.Upload) != http.StatusUnauthorized || checkToken(devNew2.Upload) != http.StatusUnauthorized {
		t.Fatalf("changing family must revoke all devices: d1=%d d2=%d", checkToken(devNew1.Upload), checkToken(devNew2.Upload))
	}
}

func TestMultiDeviceConcurrentMergingAndAntiRollback(t *testing.T) {
	env := newAgentTestEnv(t)
	now := env.now()
	reset := now.Add(4 * 24 * time.Hour)
	cycleStart := reset.Add(-Week)

	rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{
		"name":       "Ultra-Merge",
		"capacities": map[string]float64{"Gemini": 20},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create family failed: %d", rw.Code)
	}
	const email = "dual-pc@example.invalid"
	rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email": email, "salutation": "双机用户", "displayName": "双机用户", "family": "Ultra-Merge",
		"order": map[string]any{"start": "2026-12-01", "end": "2027-01-21", "fen": 19900, "product": "Ultra"},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create customer failed: %d", rw.Code)
	}
	env.bindClock()
	seedRaceReleases(t, env.manager, env.dir, "0.4.5")

	issueAndRedeem := func(label string) (string, redemption) {
		t.Helper()
		rw, resp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
			"customerId":  "1",
			"deviceLabel": label,
			"backfill7d":  true,
		}, nil, true)
		if rw.Code != http.StatusOK {
			t.Fatalf("issue %s failed: %d %s", label, rw.Code, rw.Body.String())
		}
		data := resp["data"].(map[string]any)
		code := data["inviteCode"].(string)
		devID := data["deviceId"].(string)
		req := httptest.NewRequest(http.MethodPost, "/v1/redeem", nil)
		req.Header.Set("Authorization", "Bearer "+identityTag(code[:64], email))
		req.Header.Set("X-Magpie-Family-History", "allow")
		rec := httptest.NewRecorder()
		env.manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("redeem %s failed: %d", label, rec.Code)
		}
		var out redemption
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return devID, out
	}

	devAID, devA := issueAndRedeem("主力机")
	devBID, devB := issueAndRedeem("笔记本")

	// Advance clock 10 minutes past permit.From so uploads have clean Read >= From.
	tNow := now.Add(10 * time.Minute)
	env.clock.Store(tNow.UnixMilli())

	// Send /v1/policy heartbeats from both devices.
	sendPolicy := func(token, client, version, state string) {
		t.Helper()
		raw, _ := json.Marshal(clientHello{Client: client, Version: version, State: state})
		req := httptest.NewRequest(http.MethodPost, "/v1/policy", bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		env.manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("policy heartbeat failed: %d", rec.Code)
		}
	}
	sendPolicy(devA.Upload, "agy", "0.4.5", "sent")
	sendPolicy(devB.Upload, "magpie", "1.2.5", "sent")

	// Aligned 30-min bucket timestamps inside the current cycle.
	baseSec := (cycleStart.Unix() + 3600) - ((cycleStart.Unix() + 3600) % BucketSeconds)
	t1 := baseSec
	t2 := baseSec + BucketSeconds
	t3 := baseSec + 2*BucketSeconds

	upload := func(dev redemption, at time.Time, used float64, amt Amount, buckets []UsageBucket) {
		t.Helper()
		amt.Incomplete = true
		snap := Snapshot{
			Basis: Basis,
			At:    at.UnixMilli(),
			Windows: []Window{{
				Pool:    "Gemini",
				Codes:   []string{dev.Permit.Code},
				Read:    at.UnixMilli(),
				Reset:   reset.UnixMilli(),
				Used:    &used,
				Last:    at.Add(-time.Second).UnixMilli(),
				AtRead:  amt.USD(),
				Buckets: buckets,
				Amount:  amt,
			}},
		}
		raw, _ := json.Marshal(snap)
		req := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+dev.Upload)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		env.manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("upload failed: %d", rec.Code)
		}
	}

	// Device A: $80 / 200M tok / buckets T1($30) + T2($50) / models gemini-4-neon($60) + claude-opus-4-6($20)
	amtA := Amount{
		Input: 30, Output: 40, Cache: 10,
		InputTokens: 100_000_000, OutputTokens: 50_000_000, CacheTokens: 50_000_000,
		Models: []ModelAmount{
			{Model: "gemini-4-neon", Amount: Amount{Input: 20, Output: 30, Cache: 10, InputTokens: 70_000_000, OutputTokens: 35_000_000, CacheTokens: 45_000_000}},
			{Model: "claude-opus-4-6", Amount: Amount{Input: 10, Output: 10, Cache: 0, InputTokens: 30_000_000, OutputTokens: 15_000_000, CacheTokens: 5_000_000}},
		},
	}
	bucketsA := []UsageBucket{
		{At: t1, Input: 10, Output: 15, Cache: 5, InputTokens: 40_000_000, OutputTokens: 20_000_000, CacheTokens: 20_000_000},
		{At: t2, Input: 20, Output: 25, Cache: 5, InputTokens: 60_000_000, OutputTokens: 30_000_000, CacheTokens: 30_000_000},
	}

	// Device B: $50 / 120M tok / buckets T2($20) + T3($30) / models gemini-4-neon($30) + gpt-6.3-astra($20)
	amtB := Amount{
		Input: 15, Output: 25, Cache: 10,
		InputTokens: 60_000_000, OutputTokens: 30_000_000, CacheTokens: 30_000_000,
		Models: []ModelAmount{
			{Model: "gemini-4-neon", Amount: Amount{Input: 10, Output: 15, Cache: 5, InputTokens: 40_000_000, OutputTokens: 20_000_000, CacheTokens: 20_000_000}},
			{Model: "gpt-6.3-astra", Amount: Amount{Input: 5, Output: 10, Cache: 5, InputTokens: 20_000_000, OutputTokens: 10_000_000, CacheTokens: 10_000_000}},
		},
	}
	bucketsB := []UsageBucket{
		{At: t2, Input: 5, Output: 10, Cache: 5, InputTokens: 20_000_000, OutputTokens: 10_000_000, CacheTokens: 10_000_000},
		{At: t3, Input: 10, Output: 15, Cache: 5, InputTokens: 40_000_000, OutputTokens: 20_000_000, CacheTokens: 20_000_000},
	}

	// Upload Device A at tNow, and Device B at tNow-5s (earlier timestamp than Device A must STILL be accepted!).
	upload(devA, tNow, 25.0, amtA, bucketsA)
	upload(devB, tNow.Add(-5*time.Second), 25.0, amtB, bucketsB)

	getAdminReport := func() Member {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/admin/reports", nil)
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+env.manager.key)
		req.Header.Set("Accept", auditMediaType)
		rec := httptest.NewRecorder()
		env.manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("admin reports failed: %d", rec.Code)
		}
		var reps AdminReports
		if err := json.Unmarshal(rec.Body.Bytes(), &reps); err != nil {
			t.Fatal(err)
		}
		return reps.Reports[0].Pools[0].Members[0]
	}

	m := getAdminReport()
	if math.Abs(m.USD()-130.0) > 1e-6 || math.Abs(m.Input-45.0) > 1e-6 || math.Abs(m.Output-65.0) > 1e-6 || math.Abs(m.Cache-20.0) > 1e-6 {
		t.Fatalf("merged USD mismatch: got $%.2f (in=%.2f out=%.2f cache=%.2f), want $130 (45/65/20)", m.USD(), m.Input, m.Output, m.Cache)
	}
	if m.TotalTokens != 320_000_000 || m.EstimatedTokens {
		t.Fatalf("merged tokens mismatch: got %d (est=%v), want 320000000 (est=false)", m.TotalTokens, m.EstimatedTokens)
	}
	if m.DeviceCount != 2 || len(m.Devices) != 2 {
		t.Fatalf("expected 2 merged devices, got count=%d len=%d", m.DeviceCount, len(m.Devices))
	}
	if m.Devices[0].DeviceID != devAID || m.Devices[0].Label != "主力机" || math.Abs(m.Devices[0].USD-80.0) > 1e-6 || m.Devices[0].TotalTokens != 200_000_000 || !m.Devices[0].Online || m.Devices[0].Client != "agy" || m.Devices[0].Version != "0.4.5" {
		t.Fatalf("unexpected device A breakdown: %+v", m.Devices[0])
	}
	if m.Devices[1].DeviceID != devBID || m.Devices[1].Label != "笔记本" || math.Abs(m.Devices[1].USD-50.0) > 1e-6 || m.Devices[1].TotalTokens != 120_000_000 || !m.Devices[1].Online || m.Devices[1].Client != "magpie" || m.Devices[1].Version != "1.2.5" {
		t.Fatalf("unexpected device B breakdown: %+v", m.Devices[1])
	}

	// Verify models merged accurately across both devices.
	modelUSD := map[string]float64{}
	for _, mod := range m.Models {
		modelUSD[mod.Model] = mod.USD()
	}
	if math.Abs(modelUSD["gemini-4-neon"]-90.0) > 1e-6 || math.Abs(modelUSD["claude-opus-4-6"]-20.0) > 1e-6 || math.Abs(modelUSD["gpt-6.3-astra"]-20.0) > 1e-6 {
		t.Fatalf("merged models mismatch: %+v", modelUSD)
	}

	// Verify overlapping bucket T2 ($50 + $20 = $70) summed accurately in timeline.
	if m.TimelineSource != "buckets" || len(m.Timeline) < 4 {
		t.Fatalf("expected bucket timeline, got source=%q len=%d", m.TimelineSource, len(m.Timeline))
	}
	t2EndMS := (t2 + BucketSeconds) * 1000
	foundT2 := false
	for _, pt := range m.Timeline {
		if pt.At == t2EndMS {
			foundT2 = true
			if math.Abs(pt.DeltaUSD-70.0) > 1e-4 || math.Abs(pt.USD-100.0) > 1e-4 {
				t.Fatalf("overlapping bucket T2 wrong: delta=%.4f cum=%.4f (want delta=70 cum=100)", pt.DeltaUSD, pt.USD)
			}
		}
	}
	if !foundT2 {
		t.Fatalf("T2 point not found in merged timeline: %+v", m.Timeline)
	}

	// Retry on Device A (newer timestamp, same $80) must NOT double-count!
	tRetry := tNow.Add(1 * time.Minute)
	env.clock.Store(tRetry.UnixMilli())
	upload(devA, tRetry, 25.0, amtA, bucketsA)
	m = getAdminReport()
	if math.Abs(m.USD()-130.0) > 1e-6 || m.TotalTokens != 320_000_000 {
		t.Fatalf("retry on Device A double-counted: usd=%.2f tokens=%d", m.USD(), m.TotalTokens)
	}

	// Rollback on Device A ($80 -> $60) retains Device A's $80 without losing Device B's $50!
	tDrop := tNow.Add(2 * time.Minute)
	env.clock.Store(tDrop.UnixMilli())
	amtADrop := Amount{Input: 20, Output: 30, Cache: 10, InputTokens: 80_000_000, OutputTokens: 40_000_000, CacheTokens: 40_000_000}
	upload(devA, tDrop, 26.0, amtADrop, nil)
	m = getAdminReport()
	if math.Abs(m.USD()-130.0) > 1e-6 || !m.Retained || m.TotalTokens != 320_000_000 {
		t.Fatalf("rollback protection failed: usd=%.2f retained=%v tokens=%d", m.USD(), m.Retained, m.TotalTokens)
	}

	// Verify strict agy-usage 0.4.5 compatibility on POST /v1/check (X-Magpie-Family-Metrics: 1)
	// AND verify JSON deviceCount with X-Magpie-Family-Devices: 1!
	type agy045Amount struct {
		Input        float64 `json:"input"`
		Output       float64 `json:"output"`
		Cache        float64 `json:"cache"`
		InputTokens  int64   `json:"inputTokens,omitempty"`
		OutputTokens int64   `json:"outputTokens,omitempty"`
		CacheTokens  int64   `json:"cacheTokens,omitempty"`
		Unpriced     int     `json:"unpriced"`
		Incomplete   bool    `json:"incomplete,omitempty"`
		Overlap      bool    `json:"overlap,omitempty"`
		Retained     bool    `json:"retained,omitempty"`
		Models       []struct {
			Model        string  `json:"model"`
			Input        float64 `json:"input"`
			Output       float64 `json:"output"`
			Cache        float64 `json:"cache"`
			InputTokens  int64   `json:"inputTokens,omitempty"`
			OutputTokens int64   `json:"outputTokens,omitempty"`
			CacheTokens  int64   `json:"cacheTokens,omitempty"`
			Unpriced     int     `json:"unpriced"`
			Incomplete   bool    `json:"incomplete,omitempty"`
			Overlap      bool    `json:"overlap,omitempty"`
			Retained     bool    `json:"retained,omitempty"`
		} `json:"models,omitempty"`
	}
	type agy045Report struct {
		Group         string                 `json:"group"`
		Now           int64                  `json:"now"`
		UploadAllowed bool                   `json:"uploadAllowed"`
		Pools         []memberPool           `json:"pools"`
		Limits        map[string]memberLimit `json:"limits,omitempty"`
		Members       []struct {
			Name          string  `json:"name"`
			You           bool    `json:"you,omitempty"`
			ViewOnly      bool    `json:"viewOnly,omitempty"`
			QuotaLimitX   float64 `json:"quotaLimitX,omitempty"`
			QuotaLimitPct float64 `json:"quotaLimitPct,omitempty"`
			Usage         []struct {
				Pool              string        `json:"pool"`
				At                int64         `json:"at"`
				TotalTokens       int64         `json:"totalTokens,omitempty"`
				EstimatedTokens   bool          `json:"estimatedTokens,omitempty"`
				WindowPct         *float64      `json:"windowPct,omitempty"`
				WindowPctBasis    string        `json:"windowPctBasis,omitempty"`
				SharePct          *float64      `json:"sharePct,omitempty"`
				TimelineSource    string        `json:"timelineSource,omitempty"`
				Timeline          []MemberPoint `json:"timeline,omitempty"`
				QuotaLimitX       float64       `json:"quotaLimitX,omitempty"`
				QuotaLimitPct     float64       `json:"quotaLimitPct,omitempty"`
				QuotaLimitUsedPct *float64      `json:"quotaLimitUsedPct,omitempty"`
				OverQuotaLimit    bool          `json:"overQuotaLimit,omitempty"`
				agy045Amount
			} `json:"usage"`
		} `json:"members"`
	}

	checkReq := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
	checkReq.RemoteAddr = "127.0.0.1:50001"
	checkReq.Header.Set("Authorization", "Bearer "+devA.Upload)
	checkReq.Header.Set("Accept", "application/vnd.magpie.family-report+json")
	checkReq.Header.Set("X-Magpie-Family-Metrics", "1")
	checkReq.Header.Set("X-Magpie-Family-Limits", "1")
	checkRec := httptest.NewRecorder()
	env.manager.ServeHTTP(checkRec, checkReq)
	if checkRec.Code != http.StatusOK {
		t.Fatalf("agy-usage 0.4.5 /v1/check failed: %d", checkRec.Code)
	}
	if checkRec.Header().Get("X-Magpie-Family-Device-Count") != "2" {
		t.Fatalf("expected X-Magpie-Family-Device-Count=2, got %q", checkRec.Header().Get("X-Magpie-Family-Device-Count"))
	}
	var strict045 agy045Report
	if err := decode(checkRec.Body.Bytes(), &strict045); err != nil {
		t.Fatalf("agy-usage 0.4.5 strict DisallowUnknownFields decode FAILED: %v\nbody=%s", err, checkRec.Body.String())
	}
	if len(strict045.Members[0].Usage) != 1 || strict045.Members[0].Usage[0].TotalTokens != 320_000_000 {
		t.Fatalf("agy-usage 0.4.5 did not receive merged totals: %+v", strict045.Members[0])
	}

	// Extended check with X-Magpie-Family-Devices: 1 includes JSON deviceCount.
	extReq := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
	extReq.RemoteAddr = "127.0.0.1:50001"
	extReq.Header.Set("Authorization", "Bearer "+devB.Upload)
	extReq.Header.Set("Accept", "application/vnd.magpie.family-report+json")
	extReq.Header.Set("X-Magpie-Family-Metrics", "1")
	extReq.Header.Set("X-Magpie-Family-Devices", "1")
	extRec := httptest.NewRecorder()
	env.manager.ServeHTTP(extRec, extReq)
	if extRec.Code != http.StatusOK {
		t.Fatalf("extended /v1/check failed: %d", extRec.Code)
	}
	var extRep memberReport
	if err := decode(extRec.Body.Bytes(), &extRep); err != nil {
		t.Fatalf("extended memberReport decode failed: %v", err)
	}
	if extRep.Members[0].DeviceCount != 2 || extRep.Members[0].Usage[0].DeviceCount != 2 {
		t.Fatalf("expected JSON deviceCount=2, got row=%d usage=%d", extRep.Members[0].DeviceCount, extRep.Members[0].Usage[0].DeviceCount)
	}
	// Privacy check: no emails, secrets, or device labels leaked on member /v1/check.
	for _, secret := range []string{email, devA.Upload, devB.Upload, devA.Permit.Code, devB.Permit.Code, "主力机", "笔记本"} {
		if bytes.Contains(extRec.Body.Bytes(), []byte(secret)) {
			t.Fatalf("/v1/check leaked %q", secret)
		}
	}

	// Verify GET /v1/agent/customers and GET /v1/agent/families expose deviceCount & devices[] + backward-compat access/client.
	rw, custResp := env.do(http.MethodGet, "/v1/agent/customers/1", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("GET /v1/agent/customers/1 failed: %d", rw.Code)
	}
	cust := custResp["data"].(map[string]any)["customer"].(map[string]any)
	if int(cust["deviceCount"].(float64)) != 2 {
		t.Fatalf("expected customer deviceCount=2, got %v", cust["deviceCount"])
	}
	if cust["access"].(map[string]any)["state"] != "active" || cust["client"] == nil {
		t.Fatalf("backward-compat access/client missing: access=%v client=%v", cust["access"], cust["client"])
	}
	devs := cust["devices"].([]any)
	if len(devs) != 2 {
		t.Fatalf("expected 2 devices in customer view, got %d", len(devs))
	}
	rawCustBytes, _ := json.Marshal(cust)
	for _, forbidden := range []string{devA.Upload, devB.Upload, digest(devA.Upload), digest(devB.Upload)} {
		if bytes.Contains(rawCustBytes, []byte(forbidden)) {
			t.Fatalf("agent customer response leaked upload token/hash %q", forbidden)
		}
	}

	rw, famResp := env.do(http.MethodGet, "/v1/agent/families/Ultra-Merge", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("GET /v1/agent/families/Ultra-Merge failed: %d", rw.Code)
	}
	famMember := famResp["data"].(map[string]any)["family"].(map[string]any)["members"].([]any)[0].(map[string]any)
	if int(famMember["deviceCount"].(float64)) != 2 || len(famMember["devices"].([]any)) != 2 {
		t.Fatalf("expected 2 devices in family member view: %+v", famMember)
	}
}
