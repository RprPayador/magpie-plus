package family

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/testenv"
)

func TestFamilyInitialize(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	for _, members := range [][]string{nil, {"same", "same"}, {" "}} {
		if Initialize(dir, "https://family.example.invalid", "home", members) == nil {
			t.Fatal("invalid members accepted")
		}
	}
	members := []string{"one", "two"}
	if Initialize(dir, "http://family.example.invalid", "home", members) == nil {
		t.Fatal("cleartext remote address accepted")
	}
	if err := Initialize(dir, "https://family.example.invalid", "home", members); err != nil {
		t.Fatal(err)
	}
	if Initialize(dir, "https://family.example.invalid", "home", members) == nil {
		t.Fatal("existing configuration replaced")
	}
	config, err := os.ReadFile(filepath.Join(dir, "groups.json"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "viewer.json"))
	var viewer struct{ View, Upload string }
	if err != nil || json.Unmarshal(data, &viewer) != nil || !validHex(viewer.View, 64) || viewer.Upload != "" || bytes.Contains(config, []byte(viewer.View)) {
		t.Fatal("viewer secret isolation")
	}
	server, err := NewServer(config, filepath.Join(dir, "data"))
	if err != nil || len(server.people) != 2 || server.grants[digest(viewer.View)].group == nil {
		t.Fatal("invalid initial groups")
	}
}

func TestFamilyInvitation(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)
	config := []byte(`[{"name":"home","members":[{"name":"one"},{"name":"two"}]}]`)
	dir := t.TempDir()
	server, err := NewServer(config, dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	var clock atomic.Int64
	clock.Store(now.UnixMilli())
	server.Now = func() time.Time { return time.UnixMilli(clock.Load()) }
	srv := httptest.NewServer(server)
	defer srv.Close()
	const login = "member@example.invalid"
	issue := func() string {
		code, err := server.Invite("home", "one", login, false)
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	reject := func(code, email string) {
		t.Helper()
		if Join(t.Context(), srv.URL, code, email) == nil {
			t.Fatal("unauthorized redemption")
		}
	}
	if _, err := server.Invite("away", "one", login, false); err == nil {
		t.Fatal("invented group")
	}
	old := issue()
	now = now.Add(16 * time.Minute)
	clock.Store(now.UnixMilli())
	reject(old, login)
	withdrawn := issue()
	if err := server.Revoke("home", "one"); err != nil {
		t.Fatal(err)
	}
	reject(withdrawn, login)
	code := issue()
	if _, err := server.Invite("home", "two", login, false); err == nil {
		t.Fatal("same account invited twice")
	}
	reject(code, "private@example.invalid")
	reject(code, "")
	reject(code[:64]+identityTag(digest(code[:64]), "private@example.invalid")[:16], "private@example.invalid")
	if err := Join(t.Context(), srv.URL, code, login); err != nil {
		t.Fatal(err)
	}
	reject(code, login)
	client, err := Load()
	if err != nil || !client.CanUpload() || client.CanView() {
		t.Fatal("wrong grant")
	}
	if !client.LocalPermit(login, now) || client.LocalPermit("private@example.invalid", now) || client.LocalPermit(login, now.Add(31*24*time.Hour)) {
		t.Fatal("offline permit not bound to the authorized identity and period")
	}
	permit, err := client.Check(t.Context(), login, now)
	if err != nil || permit.FullLedger {
		t.Fatal("missing grant or implicit coverage")
	}
	if _, err := client.Check(t.Context(), "private@example.invalid", now); err == nil {
		t.Fatal("wrong account")
	}
	snap := weekly(now, now.Add(time.Hour), 10, 2)
	snap.Windows[0].Incomplete = true
	if err := client.Upload(t.Context(), snap); err == nil {
		t.Fatal("accepted foreign account tag")
	}
	snap.Windows[0].Codes = []string{permit.Code}
	if err := client.Upload(t.Context(), snap); err != nil {
		t.Fatal(err)
	}
	snap.Windows[0].Incomplete = false
	if err := client.Upload(t.Context(), snap); err == nil {
		t.Fatal("accepted unverified coverage")
	}
	snap.Windows[0].Incomplete = true
	stored, err := os.ReadFile(filepath.Join(dir, "access.json"))
	if err != nil || bytes.Contains(stored, []byte(login)) || bytes.Contains(stored, []byte(client.upload)) || bytes.Contains(stored, []byte(code[:64])) {
		t.Fatal("private data persisted")
	}
	local, err := os.ReadFile(filepath.Join(home, ".magpie-family.json"))
	if err != nil || !json.Valid(local) || bytes.Contains(local, []byte(login)) || bytes.Contains(local, []byte(code[:64])) {
		t.Fatal("unsafe local config")
	}
	if err := server.Revoke("home", "one"); err != nil {
		t.Fatal(err)
	}
	if err := client.Upload(t.Context(), snap); err == nil {
		t.Fatal("revoked upload")
	}
	if _, err := client.Check(t.Context(), login, now); err != ErrDenied {
		t.Fatal("revocation not detected")
	}
	if cached, err := Load(); err != nil || cached.LocalPermit(login, now) {
		t.Fatal("revoked desktop grant still active")
	}
	now = now.Add(2 * time.Minute)
	clock.Store(now.UnixMilli())
	code = issue()
	if err := Join(t.Context(), srv.URL, code, login); err != nil {
		t.Fatal(err)
	}
	client, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(31 * 24 * time.Hour)
	clock.Store(now.UnixMilli())
	if _, err := client.Check(t.Context(), login, now); err == nil {
		t.Fatal("expired membership")
	}
}

func TestExplicitHistoryFromInviteAndRedeem(t *testing.T) {
	env := newAgentTestEnv(t)
	// Fixed deterministic time: 2026-12-25 13:30:00 +08:00
	baseNow := time.Date(2026, 12, 25, 13, 30, 0, 0, businessTZ)
	env.clock.Store(baseNow.UnixMilli())

	// Seed family with owner, veteran member (order started 2026-11-15), and new member (order started 2026-12-25 00:00 +08:00).
	rw, resp := env.do(http.MethodPost, "/v1/agent/families", map[string]any{
		"name":  "Ultra-Exact",
		"owner": "owner@example.invalid",
	}, nil, true)
	if rw.Code != http.StatusOK || resp["ok"] != true {
		t.Fatalf("create family failed: %d %+v", rw.Code, resp)
	}
	const (
		veteranEmail = "veteran@example.invalid"
		newbieEmail  = "newbie@example.invalid"
		inplaceEmail = "inplace@example.invalid"
	)
	for _, cust := range []map[string]any{
		{
			"email":  veteranEmail,
			"family": "Ultra-Exact",
			"alias":  "vet",
			"order":  map[string]any{"start": "2026-11-15", "end": "2027-01-15", "fen": 20000, "product": "AGY 家庭组"},
		},
		{
			"email":  newbieEmail,
			"family": "Ultra-Exact",
			"alias":  "new",
			"order":  map[string]any{"start": "2026-12-25", "end": "2027-01-25", "fen": 20000, "product": "AGY 家庭组"},
		},
		{
			"email":  inplaceEmail,
			"family": "Ultra-Exact",
			"alias":  "inp",
			"order":  map[string]any{"start": "2026-11-20", "end": "2027-01-20", "fen": 20000, "product": "AGY 家庭组"},
		},
	} {
		rw, resp = env.do(http.MethodPost, "/v1/agent/customers", cust, nil, true)
		if rw.Code != http.StatusOK || resp["ok"] != true {
			t.Fatalf("create customer %v failed: %d %+v", cust["email"], rw.Code, resp)
		}
	}
	env.bindClock()

	redeem := func(code, email string, allowHistory bool) redemption {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+identityTag(code[:64], email))
		if allowHistory {
			req.Header.Set("X-Magpie-Family-History", "allow")
		}
		rec := httptest.NewRecorder()
		env.manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("redeem %s (allowHistory=%v) failed: %d %s", email, allowHistory, rec.Code, rec.Body.String())
		}
		var out redemption
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	readAccess := func() map[string]authorization {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(env.dir, "access.json"))
		if err != nil {
			t.Fatal(err)
		}
		var records map[string]authorization
		if err := json.Unmarshal(raw, &records); err != nil {
			t.Fatal(err)
		}
		return records
	}

	// (e-0) GET /v1/agent/schema documents historyFrom on /v1/agent/invites.
	rw, schResp := env.do(http.MethodGet, "/v1/agent/schema", nil, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("schema failed: %d", rw.Code)
	}
	foundHistoryFrom := false
	for _, rawEp := range schResp["data"].(map[string]any)["endpoints"].([]any) {
		ep := rawEp.(map[string]any)
		if ep["path"] == "/v1/agent/invites" {
			rb := ep["requestBody"].(map[string]any)
			if _, ok := rb["historyFrom"]; ok {
				foundHistoryFrom = true
			}
		}
	}
	if !foundHistoryFrom {
		t.Fatal("schema missing historyFrom field on /v1/agent/invites")
	}

	// (e-1) Out-of-range and invalid historyFrom validation checks -> 400 validation_error.
	exactDisconnect := time.Date(2026, 12, 25, 13, 1, 32, 0, businessTZ).UnixMilli()
	for _, bad := range []struct {
		name string
		body map[string]any
	}{
		{"negative", map[string]any{"email": veteranEmail, "historyFrom": -1}},
		{"seconds_not_ms", map[string]any{"email": veteranEmail, "historyFrom": exactDisconnect / 1000}},
		{"older_than_7d", map[string]any{"email": veteranEmail, "historyFrom": baseNow.UnixMilli() - weekMS - 1}},
		{"equal_to_now", map[string]any{"email": veteranEmail, "historyFrom": baseNow.UnixMilli()}},
		{"future", map[string]any{"email": veteranEmail, "historyFrom": baseNow.UnixMilli() + 60_000}},
		{"revoke_with_historyFrom", map[string]any{"action": "revoke", "email": veteranEmail, "historyFrom": exactDisconnect}},
	} {
		rw, resp = env.do(http.MethodPost, "/v1/agent/invites", bad.body, nil, true)
		if rw.Code != http.StatusBadRequest || resp["error"].(map[string]any)["code"] != "validation_error" {
			t.Fatalf("case %s: expected 400 validation_error, got %d %+v", bad.name, rw.Code, resp)
		}
	}

	// (e-2) dryRun with valid historyFrom does not write access.json and previews historyFrom.
	accessPath := filepath.Join(env.dir, "access.json")
	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"email":       veteranEmail,
		"historyFrom": exactDisconnect,
		"ttl":         "24h",
		"dryRun":      true,
	}, nil, true)
	if rw.Code != http.StatusOK || resp["ok"] != true {
		t.Fatalf("dryRun failed: %d %+v", rw.Code, resp)
	}
	if _, err := os.Stat(accessPath); !os.IsNotExist(err) {
		t.Fatalf("dryRun should not write access.json, err=%v", err)
	}
	dryData := resp["data"].(map[string]any)
	for _, section := range []string{"diff", "preview"} {
		gotHF := int64(dryData[section].(map[string]any)["historyFrom"].(float64))
		if gotHF != exactDisconnect {
			t.Fatalf("dryRun %s historyFrom: got %d want %d", section, gotHF, exactDisconnect)
		}
	}

	// (a) Issue with explicitHistoryFrom via /v1/agent/invites (with idempotencyKey):
	// veteran member would normally backfill 7d, but explicitHistoryFrom pins Permit.HistoryFrom exactly!
	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"email":          veteranEmail,
		"historyFrom":    exactDisconnect,
		"ttl":            "24h",
		"idempotencyKey": "exact-hf-vet-1",
	}, nil, true)
	if rw.Code != http.StatusOK || resp["ok"] != true {
		t.Fatalf("issue veteran failed: %d %+v", rw.Code, resp)
	}
	vetData := resp["data"].(map[string]any)
	if gotHF := int64(vetData["historyFrom"].(float64)); gotHF != exactDisconnect {
		t.Fatalf("issue response historyFrom: got %d want %d", gotHF, exactDisconnect)
	}
	vetCode := vetData["inviteCode"].(string)

	// Idempotency check: same key with different historyFrom -> 409 idempotency_conflict.
	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"email":          veteranEmail,
		"historyFrom":    exactDisconnect + 60_000,
		"ttl":            "24h",
		"idempotencyKey": "exact-hf-vet-1",
	}, nil, true)
	if rw.Code != http.StatusConflict || resp["error"].(map[string]any)["code"] != "idempotency_conflict" {
		t.Fatalf("expected 409 idempotency_conflict for different historyFrom, got %d %+v", rw.Code, resp)
	}

	// Advance 5 minutes and redeem with history=true -> exact Permit.HistoryFrom == exactDisconnect.
	env.clock.Store(baseNow.Add(5 * time.Minute).UnixMilli())
	vetRedeem := redeem(vetCode, veteranEmail, true)
	if vetRedeem.Permit.HistoryFrom != exactDisconnect {
		t.Fatalf("veteran Permit.HistoryFrom: got %d want exact %d (permit.From=%d)", vetRedeem.Permit.HistoryFrom, exactDisconnect, vetRedeem.Permit.From)
	}
	if !vetRedeem.Permit.active(env.now()) {
		t.Fatalf("veteran permit not active after redeem: %+v", vetRedeem.Permit)
	}
	// Verify slot.History and slot.ExplicitHistoryFrom are cleared after redeem.
	for _, rec := range readAccess() {
		for _, slot := range rec.slots() {
			if slot.RedeemedAt > 0 && (slot.History || slot.ExplicitHistoryFrom != 0) {
				t.Fatalf("redeemed slot did not clear history/explicitHistoryFrom: %+v", slot)
			}
		}
	}

	// (b) Client redeems with history=false -> Permit.HistoryFrom MUST be 0 (never triggers client denied).
	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"email":       veteranEmail,
		"mode":        "add_device",
		"historyFrom": exactDisconnect,
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue veteran dev2 failed: %d %+v", rw.Code, resp)
	}
	vetDev2Code := resp["data"].(map[string]any)["inviteCode"].(string)
	vetDev2Redeem := redeem(vetDev2Code, veteranEmail, false)
	if vetDev2Redeem.Permit.HistoryFrom != 0 {
		t.Fatalf("redeem with history=false must return HistoryFrom=0, got %d", vetDev2Redeem.Permit.HistoryFrom)
	}
	if !vetDev2Redeem.Permit.active(env.now()) {
		t.Fatalf("veteran dev2 permit not active: %+v", vetDev2Redeem.Permit)
	}

	// (c) Non-owner passing explicitHistoryFrom earlier than effectiveUsageSince is clamped to effectiveUsageSince.
	newbieStartMS := time.Date(2026, 12, 25, 0, 0, 0, 0, businessTZ).UnixMilli()
	beforeOrderStart := time.Date(2026, 12, 24, 12, 0, 0, 0, businessTZ).UnixMilli()
	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"email":       newbieEmail,
		"historyFrom": beforeOrderStart,
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue newbie with earlier historyFrom failed: %d %+v", rw.Code, resp)
	}
	newbieData := resp["data"].(map[string]any)
	if gotHF := int64(newbieData["historyFrom"].(float64)); gotHF != newbieStartMS {
		t.Fatalf("newbie historyFrom should be clamped to effectiveUsageSince (%d), got %d", newbieStartMS, gotHF)
	}
	newbieCode := newbieData["inviteCode"].(string)
	newbieRedeem := redeem(newbieCode, newbieEmail, true)
	if newbieRedeem.Permit.HistoryFrom != newbieStartMS {
		t.Fatalf("newbie Permit.HistoryFrom should be clamped to %d, got %d", newbieStartMS, newbieRedeem.Permit.HistoryFrom)
	}

	// (d) In-place upgrade of an already-issued pending slot in access.json:
	// issue a normal invite without explicitHistoryFrom, patch access.json in-place
	// (leaving exchange/permit/expires untouched), then redeem with the EXACT SAME original invite code.
	rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"email":      inplaceEmail,
		"backfill7d": false,
		"ttl":        "24h",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue inplace failed: %d %+v", rw.Code, resp)
	}
	inplaceOrigCode := resp["data"].(map[string]any)["inviteCode"].(string)
	inplaceDevID := resp["data"].(map[string]any)["deviceId"].(string)
	exactInplaceFrom := time.Date(2026, 12, 25, 13, 3, 21, 0, businessTZ).UnixMilli()

	// Patch access.json in-place (preserving exchange, expires, permit byte-for-byte).
	records := readAccess()
	patched := false
	for pid, rec := range records {
		slots := rec.slots()
		for i := range slots {
			if slots[i].DeviceID == inplaceDevID && slots[i].Exchange != "" && slots[i].RedeemedAt == 0 {
				slots[i].History = true
				slots[i].ExplicitHistoryFrom = exactInplaceFrom
				rec.setDevices(slots)
				records[pid] = rec
				patched = true
			}
		}
	}
	if !patched {
		t.Fatalf("failed to find pending slot %s in access.json", inplaceDevID)
	}
	patchedRaw, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(accessPath, patchedRaw, 0600); err != nil {
		t.Fatal(err)
	}

	// Redeem with the ORIGINAL invite code after 10 minutes -> succeeds with exact HistoryFrom!
	env.clock.Store(baseNow.Add(15 * time.Minute).UnixMilli())
	inplaceRedeem := redeem(inplaceOrigCode, inplaceEmail, true)
	if inplaceRedeem.Permit.HistoryFrom != exactInplaceFrom {
		t.Fatalf("in-place patched slot Permit.HistoryFrom: got %d want %d", inplaceRedeem.Permit.HistoryFrom, exactInplaceFrom)
	}
	if !inplaceRedeem.Permit.active(env.now()) {
		t.Fatalf("in-place patched permit not active: %+v", inplaceRedeem.Permit)
	}

	// Verify /v1/check and /v1/usage work cleanly with the exact HistoryFrom permit.
	checkReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/check", nil)
	checkReq.RemoteAddr = "127.0.0.1:50001"
	checkReq.Header.Set("Authorization", "Bearer "+inplaceRedeem.Upload)
	checkRec := httptest.NewRecorder()
	env.manager.ServeHTTP(checkRec, checkReq)
	if checkRec.Code != http.StatusOK {
		t.Fatalf("/v1/check failed: %d", checkRec.Code)
	}
	var checkedPermit Permit
	if err := json.Unmarshal(checkRec.Body.Bytes(), &checkedPermit); err != nil {
		t.Fatal(err)
	}
	if checkedPermit.HistoryFrom != exactInplaceFrom {
		t.Fatalf("/v1/check returned wrong HistoryFrom: got %d want %d", checkedPermit.HistoryFrom, exactInplaceFrom)
	}

	used := 5.0
	bucketAt := time.Date(2026, 12, 25, 13, 10, 0, 0, businessTZ).Unix()
	snapRaw, _ := json.Marshal(Snapshot{
		Basis: Basis,
		At:    env.now().UnixMilli(),
		Windows: []Window{{
			Pool:    "Gemini",
			Codes:   []string{inplaceRedeem.Permit.Code},
			Read:    env.now().UnixMilli(),
			Reset:   env.now().Add(5 * 24 * time.Hour).UnixMilli(),
			Used:    &used,
			Last:    bucketAt * 1000,
			AtRead:  1.25,
			Buckets: []UsageBucket{{At: bucketAt, Input: 1.0, Output: 0.25}},
			Amount:  Amount{Input: 1.0, Output: 0.25, Incomplete: true},
		}},
	})
	upReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/usage", bytes.NewReader(snapRaw))
	upReq.RemoteAddr = "127.0.0.1:50001"
	upReq.Header.Set("Authorization", "Bearer "+inplaceRedeem.Upload)
	upReq.Header.Set("Content-Type", "application/json")
	upRec := httptest.NewRecorder()
	env.manager.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusNoContent {
		t.Fatalf("/v1/usage with exact HistoryFrom failed: %d %s", upRec.Code, upRec.Body.String())
	}
}

func TestJoinHonorsHistoryFromHeader(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)

	manager, err := NewManaged(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	var clock atomic.Int64
	clock.Store(now.UnixMilli())

	var redeemHeaders []string
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/redeem" {
			redeemHeaders = append(redeemHeaders, req.Header.Get("X-Magpie-Family-History"))
		}
		manager.ServeHTTP(rw, req)
	}))
	defer srv.Close()

	fam := "Ultra-History"
	owner := "owner@example.invalid"
	memberBackfill := "backfill@example.invalid"
	memberNormal := "normal@example.invalid"

	res, err := manager.handle(AdminRequest{Action: "create", Name: fam, OwnerEmail: &owner})
	if err != nil {
		t.Fatalf("create family: %v", err)
	}
	orderStart := now.Add(-10 * 24 * time.Hour).UTC().Format("2006-01-02")
	orderEnd := now.Add(20 * 24 * time.Hour).UTC().Format("2006-01-02")
	for _, email := range []string{owner, memberBackfill, memberNormal} {
		res, err = manager.handle(AdminRequest{
			Action: "add", Revision: res.Revision, Email: email, Family: &fam,
			Source: "self", Intent: "active",
			Term: Term{Start: orderStart, End: orderEnd, Fen: 100},
		})
		if err != nil {
			t.Fatalf("add %s: %v", email, err)
		}
	}
	manager.service.Now = func() time.Time { return time.UnixMilli(clock.Load()) }

	// 1. ExplicitHistoryFrom invite redeemed via native Join() preserves exact HistoryFrom.
	explicitFrom := now.Add(-9*time.Hour - 30*time.Minute).UnixMilli()
	ownerPID := personID(fam, owner)
	issuedExplicit, err := manager.service.issueDeviceWithHistory(ownerPID, owner, false, false, explicitFrom, 2*time.Hour, inviteModeAddDevice, "tablet-linux", true)
	if err != nil {
		t.Fatalf("issueDeviceWithHistory explicit: %v", err)
	}
	if err := Join(t.Context(), srv.URL, issuedExplicit.Code, owner); err != nil {
		t.Fatalf("Join explicit historyFrom failed: %v", err)
	}
	client, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	slotExplicit, ok := client.SlotForLogin(owner)
	if !ok {
		t.Fatal("missing owner slot after Join")
	}
	if slotExplicit.Permit.HistoryFrom != explicitFrom {
		t.Fatalf("explicit Permit.HistoryFrom = %d, want %d", slotExplicit.Permit.HistoryFrom, explicitFrom)
	}
	if slotExplicit.Permit.UsageFrom() != explicitFrom {
		t.Fatalf("explicit Permit.UsageFrom() = %d, want %d", slotExplicit.Permit.UsageFrom(), explicitFrom)
	}
	if !client.LocalPermit(owner, now) {
		t.Fatal("explicit history permit should satisfy LocalPermit")
	}
	checked, err := client.Check(t.Context(), owner, now)
	if err != nil || checked.HistoryFrom != explicitFrom {
		t.Fatalf("Check after Join explicit: permit=%+v err=%v", checked, err)
	}

	// 2. History: true (backfill7d) invite redeemed via native Join() preserves server-computed HistoryFrom.
	backfillPID := personID(fam, memberBackfill)
	issuedBackfill, err := manager.service.issueDeviceWithHistory(backfillPID, memberBackfill, false, true, 0, 2*time.Hour, inviteModeAddDevice, "laptop", true)
	if err != nil {
		t.Fatalf("issueDeviceWithHistory backfill7d: %v", err)
	}
	if err := Join(t.Context(), srv.URL, issuedBackfill.Code, memberBackfill); err != nil {
		t.Fatalf("Join backfill7d failed: %v", err)
	}
	client, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	slotBackfill, ok := client.SlotForLogin(memberBackfill)
	if !ok {
		t.Fatal("missing backfill slot after Join")
	}
	if slotBackfill.Permit.HistoryFrom <= 0 || slotBackfill.Permit.HistoryFrom >= slotBackfill.Permit.From {
		t.Fatalf("backfill7d Permit.HistoryFrom = %d (from=%d), want in (0, from)", slotBackfill.Permit.HistoryFrom, slotBackfill.Permit.From)
	}
	if slotBackfill.Permit.UsageFrom() != slotBackfill.Permit.HistoryFrom {
		t.Fatalf("backfill7d Permit.UsageFrom() = %d, want %d", slotBackfill.Permit.UsageFrom(), slotBackfill.Permit.HistoryFrom)
	}
	if !client.LocalPermit(memberBackfill, now) {
		t.Fatal("backfill7d permit should satisfy LocalPermit")
	}

	// 3. Normal invite without history still keeps Permit.HistoryFrom == 0 (server remains authoritative).
	normalPID := personID(fam, memberNormal)
	issuedNormal, err := manager.service.issueDeviceWithHistory(normalPID, memberNormal, false, false, 0, 2*time.Hour, inviteModeAddDevice, "desktop", true)
	if err != nil {
		t.Fatalf("issueDeviceWithHistory normal: %v", err)
	}
	if err := Join(t.Context(), srv.URL, issuedNormal.Code, memberNormal); err != nil {
		t.Fatalf("Join normal failed: %v", err)
	}
	client, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	slotNormal, ok := client.SlotForLogin(memberNormal)
	if !ok {
		t.Fatal("missing normal slot after Join")
	}
	if slotNormal.Permit.HistoryFrom != 0 {
		t.Fatalf("normal Permit.HistoryFrom = %d, want 0", slotNormal.Permit.HistoryFrom)
	}
	if slotNormal.Permit.UsageFrom() != slotNormal.Permit.From {
		t.Fatalf("normal Permit.UsageFrom() = %d, want %d", slotNormal.Permit.UsageFrom(), slotNormal.Permit.From)
	}

	if len(redeemHeaders) != 3 {
		t.Fatalf("expected 3 /v1/redeem calls, got %d", len(redeemHeaders))
	}
	for i, hdr := range redeemHeaders {
		if hdr != "allow" {
			t.Fatalf("redeem call %d X-Magpie-Family-History = %q, want %q", i, hdr, "allow")
		}
	}

	// 4. Malformed out-of-range HistoryFrom returned by an untrusted server is rejected by Join().
	badSecret := randomKey()
	badSalt := digest(badSecret)
	badLogin := "malformed@example.invalid"
	badCode := identityTag(badSalt, badLogin)[:16]
	badSrv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(redemption{
			Upload: randomKey(),
			Permit: Permit{
				Salt:        badSalt,
				Code:        badCode,
				From:        now.UnixMilli(),
				Until:       now.Add(24 * time.Hour).UnixMilli(),
				HistoryFrom: now.UnixMilli() - weekMS - 1,
			},
		})
	}))
	defer badSrv.Close()
	if err := Join(t.Context(), badSrv.URL, badSecret+badCode, badLogin); err != ErrDenied {
		t.Fatalf("Join with out-of-range HistoryFrom = %v, want ErrDenied", err)
	}
}
