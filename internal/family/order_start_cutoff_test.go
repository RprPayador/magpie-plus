package family

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOrderStartEffectiveUsageSinceRules(t *testing.T) {
	shStart := time.Date(2026, 12, 22, 0, 0, 0, 0, businessTZ).UnixMilli()
	exactMS := time.Date(2026, 12, 22, 21, 24, 0, 0, businessTZ).UnixMilli()
	laterMS := time.Date(2026, 12, 22, 22, 30, 0, 0, businessTZ).UnixMilli()
	earlierMS := time.Date(2026, 12, 22, 10, 0, 0, 0, businessTZ).UnixMilli()
	novMS := time.Date(2026, 11, 15, 0, 0, 0, 0, businessTZ).UnixMilli()

	// 1. Date-only Start parsed as Asia/Shanghai 00:00:00.
	if got := effectiveUsageSinceFor("m@example.invalid", "owner@example.invalid", 0, []Term{{Start: "2026-12-22", End: "2027-01-22"}}); got != shStart {
		t.Fatalf("date-only Start: got %d, want %d", got, shStart)
	}

	// 2. Exact StartAt overrides date-only midnight.
	if got := effectiveUsageSinceFor("m@example.invalid", "owner@example.invalid", 0, []Term{{Start: "2026-12-22", StartAt: exactMS, End: "2027-01-22"}}); got != exactMS {
		t.Fatalf("exact StartAt: got %d, want %d", got, exactMS)
	}

	// 3. Explicit usageSince vs StartAt takes max (strictest wins).
	if got := effectiveUsageSinceFor("m@example.invalid", "owner@example.invalid", laterMS, []Term{{Start: "2026-12-22", StartAt: exactMS, End: "2027-01-22"}}); got != laterMS {
		t.Fatalf("explicit later than StartAt: got %d, want %d", got, laterMS)
	}
	if got := effectiveUsageSinceFor("m@example.invalid", "owner@example.invalid", earlierMS, []Term{{Start: "2026-12-22", StartAt: exactMS, End: "2027-01-22"}}); got != exactMS {
		t.Fatalf("StartAt later than explicit: got %d, want %d", got, exactMS)
	}

	// 4. Returning/renewing member keeps earliest valid order start (never truncates current week).
	terms := []Term{
		{Start: "2026-11-15", End: "2026-12-15"},
		{Start: "2026-12-22", StartAt: exactMS, End: "2027-01-22"},
	}
	if got := effectiveUsageSinceFor("m@example.invalid", "owner@example.invalid", 0, terms); got != novMS {
		t.Fatalf("renewal member: got %d, want earliest %d", got, novMS)
	}

	// 5. Refunded / cancelled / void orders are skipped.
	skippedTerms := []Term{
		{Start: "2026-11-01", End: "2026-12-01", Status: "refunded"},
		{Start: "2026-11-10", End: "2026-12-10", Status: "cancelled"},
		{Start: "2026-12-01", End: "2026-12-20", Status: "void"},
		{Start: "2026-12-22", StartAt: exactMS, End: "2027-01-22", Status: "paid"},
	}
	if got := effectiveUsageSinceFor("m@example.invalid", "owner@example.invalid", 0, skippedTerms); got != exactMS {
		t.Fatalf("skip invalid statuses: got %d, want %d", got, exactMS)
	}

	// 6. Family owner is exempt from order-start truncation unless explicit usageSince > 0.
	if got := effectiveUsageSinceFor("OWNER@example.invalid", "owner@example.invalid", 0, []Term{{Start: "2026-12-22", StartAt: exactMS, End: "2027-01-22"}}); got != 0 {
		t.Fatalf("owner exempt: got %d, want 0", got)
	}
	if got := effectiveUsageSinceFor("owner@example.invalid", "owner@example.invalid", laterMS, []Term{{Start: "2026-12-22", StartAt: exactMS, End: "2027-01-22"}}); got != laterMS {
		t.Fatalf("owner explicit usageSince: got %d, want %d", got, laterMS)
	}
}

func TestOrderStartThreeLayerProtectionAndZeroDropFastPath(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}

	cycleStart := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	cycleReset := cycleStart.Add(Week)
	joinDate := "2026-12-22"
	joinStartMidnight := time.Date(2026, 12, 22, 0, 0, 0, 0, businessTZ)
	joinExact := time.Date(2026, 12, 22, 21, 24, 0, 0, businessTZ)
	clock := joinExact.Add(10 * time.Minute) // 2026-12-22 21:34 +08:00

	agentDo := func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:41234"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// Create family with owner
	code, resp := agentDo(http.MethodPost, "/v1/agent/families", map[string]any{
		"name":       "Ultra-Test",
		"owner":      "owner@example.invalid",
		"capacities": map[string]float64{"Gemini": 20},
	})
	if code != http.StatusOK || resp["ok"] != true {
		t.Fatalf("create family failed: %d %+v", code, resp)
	}

	// Add owner with order starting Dec 22 (owner must still be exempt & get 7d backfill)
	code, resp = agentDo(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email":  "owner@example.invalid",
		"family": "Ultra-Test",
		"alias":  "owner",
		"order":  map[string]any{"start": joinDate, "end": "2027-01-22", "fen": 0, "product": "自用"},
	})
	if code != http.StatusOK {
		t.Fatalf("create owner failed: %d %+v", code, resp)
	}
	if eff, _ := resp["data"].(map[string]any)["customer"].(map[string]any)["effectiveUsageSince"].(float64); eff != 0 {
		t.Fatalf("owner effectiveUsageSince should be 0, got %v", eff)
	}

	// Add brand-new member (date-only Start = 2026-12-22, NO startAt yet)
	code, resp = agentDo(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email":  "newbie@example.invalid",
		"family": "Ultra-Test",
		"alias":  "newbie",
		"order":  map[string]any{"start": joinDate, "end": "2027-01-22", "fen": 20000, "product": "AGY 家庭组"},
	})
	if code != http.StatusOK {
		t.Fatalf("create newbie failed: %d %+v", code, resp)
	}
	newbieCust := resp["data"].(map[string]any)["customer"].(map[string]any)
	newbieOrderID := newbieCust["orderId"].(string)
	if int64(newbieCust["effectiveUsageSince"].(float64)) != joinStartMidnight.UnixMilli() {
		t.Fatalf("newbie date-only effectiveUsageSince mismatch: got %v want %d", newbieCust["effectiveUsageSince"], joinStartMidnight.UnixMilli())
	}

	// Add returning/old member (first order 2026-11-15, renewal 2026-12-22)
	code, resp = agentDo(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email":  "veteran@example.invalid",
		"family": "Ultra-Test",
		"alias":  "veteran",
		"order":  map[string]any{"start": "2026-11-15", "end": "2026-12-15", "fen": 20000, "product": "AGY 家庭组"},
	})
	if code != http.StatusOK {
		t.Fatalf("create veteran failed: %d %+v", code, resp)
	}
	code, resp = agentDo(http.MethodPost, "/v1/agent/customers/3/orders", map[string]any{
		"start": "2026-12-15", "end": "2027-01-15", "fen": 20000, "product": "AGY 家庭组",
	})
	if code != http.StatusOK {
		t.Fatalf("renew veteran failed: %d %+v", code, resp)
	}

	manager.service.Now = func() time.Time { return clock }

	issueAndRedeem := func(email string, backfill bool) redemption {
		t.Helper()
		c, r := agentDo(http.MethodPost, "/v1/agent/invites", map[string]any{
			"email":      email,
			"backfill7d": backfill,
		})
		if c != http.StatusOK {
			t.Fatalf("invite %s failed: %d %+v", email, c, r)
		}
		invCode := r["data"].(map[string]any)["inviteCode"].(string)
		req := httptest.NewRequest(http.MethodPost, "/v1/redeem", nil)
		req.Header.Set("Authorization", "Bearer "+identityTag(invCode[:64], email))
		if backfill {
			req.Header.Set("X-Magpie-Family-History", "allow")
		}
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

	// Layer 1a: Owner STILL gets 7-day backfill.
	ownerCred := issueAndRedeem("owner@example.invalid", true)
	if ownerCred.Permit.HistoryFrom != ownerCred.Permit.From-weekMS {
		t.Fatalf("owner should retain 7d backfill: got %d want %d", ownerCred.Permit.HistoryFrom, ownerCred.Permit.From-weekMS)
	}

	// Layer 1b: Brand-new member does NOT backfill 7 days (even when backfill7d=true!).
	newbieCred := issueAndRedeem("newbie@example.invalid", true)
	if newbieCred.Permit.HistoryFrom != 0 || newbieCred.Permit.UsageFrom() != newbieCred.Permit.From {
		t.Fatalf("newbie first permit must NOT backfill before issuedAt: historyFrom=%d from=%d", newbieCred.Permit.HistoryFrom, newbieCred.Permit.From)
	}

	// Layer 1c: Date-only new member adding 2nd device stays clamped to >= 1st device issuedAt (not 00:00 or -7d).
	dev1IssuedAt := newbieCred.Permit.From
	clock = clock.Add(12 * time.Hour)
	newbieDev2 := issueAndRedeem("newbie@example.invalid", true)
	if newbieDev2.Permit.HistoryFrom != dev1IssuedAt {
		t.Fatalf("newbie dev2 (date-only order) should clamp historyFrom to dev1 issuedAt (%d), got %d", dev1IssuedAt, newbieDev2.Permit.HistoryFrom)
	}

	// Layer 1d: Veteran member (older order 2026-11-15) keeps 7d backfill.
	vetCred := issueAndRedeem("veteran@example.invalid", true)
	if vetCred.Permit.HistoryFrom != vetCred.Permit.From-weekMS {
		t.Fatalf("veteran should retain 7d backfill: got %d want %d", vetCred.Permit.HistoryFrom, vetCred.Permit.From-weekMS)
	}

	// Snapshot access.json bytes before any order edit/scrub.
	accessBefore, err := os.ReadFile(filepath.Join(dir, "access.json"))
	if err != nil {
		t.Fatal(err)
	}

	upload := func(token string, snap Snapshot) {
		t.Helper()
		raw, _ := json.Marshal(snap)
		req := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("upload failed: %d %s", rec.Code, rec.Body.String())
		}
	}

	// Veteran uploads usage from Dec 20 (early in week) — renewal on Dec 15 MUST NOT clip it!
	usedNow := 20.0
	vetBucketAt := cycleStart.Add(2 * time.Hour).Unix()
	upload(vetCred.Upload, Snapshot{
		Basis: Basis,
		At:    clock.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{vetCred.Permit.Code},
			Read:   clock.UnixMilli(),
			Reset:  cycleReset.UnixMilli(),
			Used:   &usedNow,
			Last:   vetBucketAt * 1000,
			AtRead: 50.0,
			Buckets: []UsageBucket{{
				At: vetBucketAt, Input: 30, Output: 20, InputTokens: 10000, OutputTokens: 2000,
			}},
			Amount: Amount{
				Input: 30, Output: 20, InputTokens: 10000, OutputTokens: 2000,
				Incomplete: true,
				Models:     []ModelAmount{{Model: "gemini-4-neon", Amount: Amount{Input: 30, Output: 20}}},
			},
		}},
	})

	// Newbie dev2 uploads a bucket at 2026-12-22 10:00 (after midnight, BEFORE 21:24 exact startAt)
	// AND a bucket at 2026-12-22 22:00 (AFTER both 21:24 exact startAt and dev1 issuedAt 21:34).
	preExactBucket := time.Date(2026, 12, 22, 10, 0, 0, 0, businessTZ).Unix()
	postExactBucket := time.Date(2026, 12, 22, 22, 0, 0, 0, businessTZ).Unix()
	upload(newbieDev2.Upload, Snapshot{
		Basis: Basis,
		At:    clock.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{newbieDev2.Permit.Code},
			Read:   clock.UnixMilli(),
			Reset:  cycleReset.UnixMilli(),
			Used:   &usedNow,
			Last:   postExactBucket * 1000,
			AtRead: 101.5,
			Buckets: []UsageBucket{
				{At: preExactBucket, Input: 60, Output: 40, InputTokens: 20000, OutputTokens: 4000},
				{At: postExactBucket, Input: 1.0, Output: 0.5, InputTokens: 1000, OutputTokens: 200},
			},
			Amount: Amount{
				Input: 61.0, Output: 40.5, InputTokens: 21000, OutputTokens: 4200,
				Incomplete: true,
				Models:     []ModelAmount{{Model: "gemini-4-neon", Amount: Amount{Input: 61.0, Output: 40.5}}},
			},
		}},
	})

	// Layer 2: PATCH order startAt to 2026-12-22 21:24 +08:00 -> auto-scrubs 10:00 bucket immediately!
	code, resp = agentDo(http.MethodPatch, "/v1/agent/orders/"+newbieOrderID, map[string]any{
		"startAt": joinExact.UnixMilli(),
	})
	if code != http.StatusOK || resp["ok"] != true {
		t.Fatalf("PATCH order startAt failed: %d %+v", code, resp)
	}
	patchData := resp["data"].(map[string]any)
	if patchData["scrubbed"] != true {
		t.Fatalf("expected scrubbed=true when advancing order startAt, got %+v", patchData)
	}
	if int64(patchData["effectiveUsageSince"].(float64)) != joinExact.UnixMilli() {
		t.Fatalf("unexpected effectiveUsageSince after PATCH order: %+v", patchData)
	}

	// Verify access.json is completely untouched.
	accessAfter, err := os.ReadFile(filepath.Join(dir, "access.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(accessBefore, accessAfter) {
		t.Fatal("PATCH order startAt MUST NOT modify access.json!")
	}

	// Verify admin report: newbie = $1.50 (10:00 bucket scrubbed), veteran = $50.00 (NOT truncated).
	fetchReport := func() Report {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/admin/reports", nil)
		req.RemoteAddr = "127.0.0.1:41235"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Accept", auditMediaType)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("admin reports failed: %d", rec.Code)
		}
		var out AdminReports
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Reports[0]
	}

	rep := fetchReport()
	findMember := func(email string) Member {
		for _, m := range rep.Pools[0].Members {
			if m.Name == email {
				return m
			}
		}
		t.Fatalf("member %s not found", email)
		return Member{}
	}
	newbieM := findMember("newbie@example.invalid")
	vetM := findMember("veteran@example.invalid")
	if math.Abs(newbieM.USD()-1.50) > 1e-4 {
		t.Fatalf("expected newbie USD=1.50 after startAt scrub, got %.4f", newbieM.USD())
	}
	if newbieM.EffectiveUsageSince != joinExact.UnixMilli() {
		t.Fatalf("expected admin report effectiveUsageSince=%d, got %d", joinExact.UnixMilli(), newbieM.EffectiveUsageSince)
	}
	if math.Abs(vetM.USD()-50.0) > 1e-4 {
		t.Fatalf("veteran renewal MUST NOT truncate existing usage: got %.4f", vetM.USD())
	}

	// Anti-rebound: heartbeat still carrying 10:00 bucket does NOT bounce back!
	clock = clock.Add(5 * time.Minute)
	upload(newbieDev2.Upload, Snapshot{
		Basis: Basis,
		At:    clock.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{newbieDev2.Permit.Code},
			Read:   clock.UnixMilli(),
			Reset:  cycleReset.UnixMilli(),
			Used:   &usedNow,
			Last:   postExactBucket * 1000,
			AtRead: 102.0,
			Buckets: []UsageBucket{
				{At: preExactBucket, Input: 60, Output: 40, InputTokens: 20000, OutputTokens: 4000},
				{At: postExactBucket, Input: 1.5, Output: 0.5, InputTokens: 1500, OutputTokens: 200},
			},
			Amount: Amount{
				Input: 61.5, Output: 40.5, InputTokens: 21500, OutputTokens: 4200,
				Incomplete: true,
				Models:     []ModelAmount{{Model: "gemini-4-neon", Amount: Amount{Input: 61.5, Output: 40.5}}},
			},
		}},
	})
	rep = fetchReport()
	if got := findMember("newbie@example.invalid").USD(); math.Abs(got-2.0) > 1e-4 {
		t.Fatalf("anti-rebound failed: expected newbie USD=2.00, got %.4f", got)
	}

	// Clearing startAt=0 via PATCH order falls back to Start date 00:00.
	code, resp = agentDo(http.MethodPatch, "/v1/agent/orders/"+newbieOrderID, map[string]any{
		"startAt": 0,
	})
	if code != http.StatusOK {
		t.Fatalf("clear startAt=0 failed: %d %+v", code, resp)
	}
	if int64(resp["data"].(map[string]any)["effectiveUsageSince"].(float64)) != joinStartMidnight.UnixMilli() {
		t.Fatalf("expected fallback to Start midnight after clearing startAt: %+v", resp["data"])
	}

	// Admin API POST /v1/admin edit with startAt sets and scrubs properly too.
	startAtVal := joinExact.UnixMilli()
	adminRes, err := manager.handle(AdminRequest{
		Action:     "edit",
		Revision:   manager.book.Revision,
		Email:      "newbie@example.invalid",
		Source:     "未指定",
		Intent:     "待跟进",
		OrderStart: joinDate,
		StartAt:    &startAtVal,
		Term:       Term{Start: joinDate, End: "2027-01-22", Fen: 20000, Product: "AGY 家庭组"},
	})
	if err != nil {
		t.Fatalf("admin edit startAt failed: %v", err)
	}
	if adminRes.EffectiveUsageSince["newbie@example.invalid"] != joinExact.UnixMilli() {
		t.Fatalf("admin result effectiveUsageSince mismatch: %+v", adminRes.EffectiveUsageSince)
	}

	// Layer 3: Strict DisallowUnknownFields check on memberReport (0.4.12 and legacy).
	for _, meta := range []bool{false, true} {
		req := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+ownerCred.Upload)
		req.Header.Set("Accept", "application/vnd.magpie.family-report+json")
		req.Header.Set("X-Magpie-Family-Limits", "1")
		if meta {
			req.Header.Set("X-Magpie-Family-Metrics", "1")
			req.Header.Set(hdrEstimateMeta, "1")
		}
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("/v1/check failed: %d", rec.Code)
		}
		if strings.Contains(rec.Body.String(), "effectiveUsageSince") {
			t.Fatalf("member /v1/check must NOT expose effectiveUsageSince: %s", rec.Body.String())
		}
		dec := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
		dec.DisallowUnknownFields()
		var mr memberReport
		if err := dec.Decode(&mr); err != nil {
			t.Fatalf("memberReport strict decode failed: %v", err)
		}
		if err := dec.Decode(new(any)); err != io.EOF {
			t.Fatalf("trailing JSON in memberReport: %v", err)
		}
	}
}

func TestClipWindowUsageSinceZeroDropFastPath(t *testing.T) {
	cutoff := time.Date(2026, 12, 22, 21, 24, 0, 0, businessTZ).UnixMilli()
	cleanBucketAt := time.Date(2026, 12, 22, 21, 30, 0, 0, businessTZ).Unix()
	reset := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC).UnixMilli()
	used := 12.0

	win := Window{
		Pool:   "Gemini",
		Codes:  []string{"0123456789abcdef"},
		Read:   cutoff + 30*60*1000,
		Reset:  reset,
		Used:   &used,
		Last:   cleanBucketAt * 1000,
		AtRead: 25.0,
		Buckets: []UsageBucket{
			{At: cleanBucketAt, Input: 15, Output: 8, Cache: 2, InputTokens: 5000, OutputTokens: 1000, CacheTokens: 3000},
		},
		Amount: Amount{
			Input: 15, Output: 8, Cache: 2, InputTokens: 5000, OutputTokens: 1000, CacheTokens: 3000,
			Incomplete: false,
			Models: []ModelAmount{
				{Model: "gemini-4-neon", Amount: Amount{Input: 10, Output: 5, Cache: 1}},
				{Model: "gemini-4-carbon", Amount: Amount{Input: 5, Output: 3, Cache: 1}},
			},
		},
	}

	got, clipped := clipWindowUsageSince(win, cutoff)
	if clipped {
		t.Fatal("expected clipped=false on zero-drop fast path")
	}
	if got.Incomplete {
		t.Fatal("expected Incomplete=false when zero buckets were dropped")
	}
	if len(got.Models) != 2 || got.Models[0].Model != "gemini-4-neon" || got.Models[1].Model != "gemini-4-carbon" {
		t.Fatalf("expected models[] fully preserved on zero-drop fast path, got %+v", got.Models)
	}
}

func TestOwnerChangeScrubsFormerOwner(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}

	owner := "former@example.invalid"
	fam := "Ultra-Owner"
	_, err = manager.handle(AdminRequest{Action: "create", Name: fam, OwnerEmail: &owner})
	if err != nil {
		t.Fatal(err)
	}
	startAt := time.Date(2026, 12, 22, 21, 24, 0, 0, businessTZ).UnixMilli()
	_, err = manager.handle(AdminRequest{
		Action:   "add",
		Revision: manager.book.Revision,
		Email:    owner,
		Source:   "self",
		Intent:   "active",
		Family:   &fam,
		Term:     Term{Start: "2026-12-22", StartAt: startAt, End: "2027-01-22", Fen: 0, Product: "自用"},
	})
	if err != nil {
		t.Fatal(err)
	}

	cycleStart := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	cycleReset := cycleStart.Add(Week)
	clock := time.Date(2026, 12, 22, 22, 0, 0, 0, businessTZ)
	manager.service.Now = func() time.Time { return clock }

	inv, err := manager.handle(AdminRequest{Action: "invite", Revision: manager.book.Revision, Email: owner, History: true})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/redeem", nil)
	req.Header.Set("Authorization", "Bearer "+identityTag(inv.Invite[:64], owner))
	req.Header.Set("X-Magpie-Family-History", "allow")
	rec := httptest.NewRecorder()
	manager.ServeHTTP(rec, req)
	var cred redemption
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &cred) != nil {
		t.Fatalf("redeem failed: %d", rec.Code)
	}

	used := 15.0
	preBucket := time.Date(2026, 12, 22, 10, 0, 0, 0, businessTZ).Unix()
	postBucket := time.Date(2026, 12, 22, 21, 30, 0, 0, businessTZ).Unix()
	raw, _ := json.Marshal(Snapshot{
		Basis: Basis,
		At:    clock.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{cred.Permit.Code},
			Read:   clock.UnixMilli(),
			Reset:  cycleReset.UnixMilli(),
			Used:   &used,
			Last:   postBucket * 1000,
			AtRead: 55.0,
			Buckets: []UsageBucket{
				{At: preBucket, Input: 50},
				{At: postBucket, Input: 5},
			},
			Amount: Amount{Input: 55},
		}},
	})
	up := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(raw))
	up.RemoteAddr = "127.0.0.1:50001"
	up.Header.Set("Authorization", "Bearer "+cred.Upload)
	up.Header.Set("Content-Type", "application/json")
	upRec := httptest.NewRecorder()
	manager.ServeHTTP(upRec, up)
	if upRec.Code != http.StatusNoContent {
		t.Fatalf("upload failed: %d", upRec.Code)
	}

	// While owner, full $55 is kept.
	rep, err := manager.service.report(manager.service.groups[fam], clock)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(rep.Pools[0].Members[0].USD()-55.0) > 1e-4 {
		t.Fatalf("owner should retain full $55, got %.2f", rep.Pools[0].Members[0].USD())
	}

	// Transfer ownership away -> former owner is scrubbed down to $5!
	newOwner := "newowner@example.invalid"
	_, err = manager.handle(AdminRequest{Action: "family-owner", Revision: manager.book.Revision, Name: fam, OwnerEmail: &newOwner})
	if err != nil {
		t.Fatal(err)
	}
	rep, err = manager.service.report(manager.service.groups[fam], clock)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(rep.Pools[0].Members[0].USD()-5.0) > 1e-4 {
		t.Fatalf("former owner should be scrubbed to $5, got %.2f", rep.Pools[0].Members[0].USD())
	}
}
