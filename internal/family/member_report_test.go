package family

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestFamilyManagedGroupsAndMemberReports(t *testing.T) {
	dir := t.TempDir()
	const legacy = `{"name":"Existing","revision":3,"customers":[{"email":"alpha@example.invalid","source":"referral","intent":"active","note":"private order","terms":[{"start":"2026-12-01","end":"2027-01-01","fen":4500}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "customers.json"), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	admin := func(request AdminRequest) AdminResult {
		t.Helper()
		if request.Action != "list" {
			request.Revision = manager.book.Revision
		}
		result, err := manager.handle(request)
		if err != nil {
			t.Fatalf("%s: %v", request.Action, err)
		}
		return result
	}
	old := admin(AdminRequest{Action: "list"})
	if len(old.Families) != 1 || old.Customers[0].Family != "Existing" || old.Customers[0].Terms[0].Fen != 4500 ||
		old.Customers[0].Terms[0].Product != "" || old.Revision != 3 {
		t.Fatal("legacy membership or billing migrated incorrectly")
	}
	admin(AdminRequest{Action: "create", Name: "Separate"})
	familyName, unassigned, nickname, waive := "Separate", "", "Guest", true
	salutation, contact := "private salutation", "private contact"
	term := Term{Start: "2026-12-01", End: "2027-01-01", Fen: 1000, Product: "Web only"}
	add := AdminRequest{Action: "add", Email: "beta@example.invalid", Source: "referral", Intent: "active",
		Note: "private order", Family: &familyName, Term: term, Alias: &nickname, ViewOnly: &waive,
		Salutation: &salutation, Contact: &contact}
	admin(add)
	add.Email, add.Family = "ungrouped@example.invalid", &unassigned
	admin(add)
	add.Email, add.Family, add.Alias, add.ViewOnly = "gamma@example.invalid", &familyName, nil, nil
	admin(add)
	read := admin(AdminRequest{Action: "list"})
	if len(read.Families) != 2 || len(read.Customers) != 4 || read.Customers[1].Terms[0].Product != "Web only" || read.Customers[2].Family != "" {
		t.Fatal("separate groups, product and unassigned order missing")
	}
	beta := AdminRequest{Action: "renew", Email: "beta@example.invalid", Source: "referral", Intent: "active",
		Term: Term{Start: term.End, End: "2027-02-01", Fen: 2000}, LedgerOnly: true}
	admin(beta)
	beta.Action, beta.OrderStart, beta.Term = "edit", term.Start, term
	beta.Term.Fen = 900
	admin(beta)
	beta.Action, beta.OrderStart, beta.Term, beta.Contact = "profile", "", Term{}, &contact
	profile := admin(beta).Customers[1]
	if profile.Salutation != salutation || profile.Contact != contact || len(profile.Terms) != 2 ||
		profile.Terms[0].Fen != 900 || profile.Terms[1].Fen != 2000 {
		t.Fatal("profile and individual orders were not saved independently")
	}

	server := httptest.NewServer(manager)
	defer server.Close()
	call := func(method, path, bearer, accept string, input []byte, history bool) (int, http.Header, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, bytes.NewReader(input))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Accept", accept)
		if history {
			req.Header.Set("X-Magpie-Family-History", "allow")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, res.Header, data
	}
	enroll := func(email string, history bool) redemption {
		t.Helper()
		invite := admin(AdminRequest{Action: "invite", Email: email, History: true}).Invite
		code, _, data := call("POST", "/v1/redeem", identityTag(invite[:64], email), "", nil, history)
		var member redemption
		if code != 200 || json.Unmarshal(data, &member) != nil {
			t.Fatalf("enrollment failed with status %d", code)
		}
		return member
	}
	owner := enroll("alpha@example.invalid", true)
	viewer := enroll("beta@example.invalid", true)
	if owner.Permit.HistoryFrom != owner.Permit.From-weekMS || viewer.Permit.HistoryFrom != 0 {
		t.Fatal("history consent or view-only policy escaped its scope")
	}
	gamma := enroll("gamma@example.invalid", false)
	if gamma.Permit.HistoryFrom != 0 {
		t.Fatal("history was authorized without client consent")
	}
	now := time.Now().UnixMilli()
	used := 40.0
	window := Window{Pool: "Gemini", Read: now, Reset: now + weekMS/2, Last: owner.Permit.From - 5,
		Used: &used, Codes: []string{owner.Permit.Code}, AtRead: .3, Amount: Amount{Input: .3, Incomplete: true}}
	body, err := json.Marshal(Snapshot{Basis: Basis, At: now, Windows: []Window{window}})
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := call("POST", "/v1/usage", owner.Upload, "", body, false); code != 204 {
		t.Fatalf("eligible historical snapshot rejected: %d", code)
	}
	const reportType = "application/vnd.magpie.family-report+json"
	admin(AdminRequest{Action: "capacity", Name: "Existing", Pool: "Gemini", CapacityX: new(20.0)})
	for _, client := range []redemption{owner, viewer} {
		req := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+client.Upload)
		req.Header.Set("Accept", reportType)
		req.Header.Set("X-Magpie-Family-Limits", "1")
		recorder := httptest.NewRecorder()
		manager.ServeHTTP(recorder, req)
		var result memberReport
		if recorder.Code != 200 || decode(recorder.Body.Bytes(), &result) != nil {
			t.Fatal("extended member report unavailable")
		}
		if client.Upload == owner.Upload {
			if limit := result.Limits["Gemini"]; limit.Reset != window.Reset || limit.CapacityX != 20 {
				t.Fatal("family capacity or reset missing")
			}
			if len(result.Pools) != 1 || result.Pools[0].Audit == nil || result.Pools[0].Audit.Status == "" {
				t.Fatal("family audit missing from extended member report")
			}
		} else if len(result.Limits) != 0 {
			t.Fatal("family capacity leaked to another group")
		}
	}
	check := func(member redemption) memberReport {
		t.Helper()
		code, headers, data := call("POST", "/v1/check", member.Upload, reportType, nil, false)
		var report memberReport
		if code != 200 || headers.Get("Content-Type") != reportType || json.Unmarshal(data, &report) != nil {
			t.Fatalf("group report unavailable: %d", code)
		}
		for _, private := range []string{"example.invalid", "private order", "Web only", salutation, contact, owner.Permit.Code, "customers", "fen", `"limits"`} {
			if bytes.Contains(data, []byte(private)) {
				t.Fatal("private ledger data exposed")
			}
		}
		return report
	}
	if report := check(owner); report.Group != "Existing" || len(report.Members) != 1 || len(report.Members[0].Usage) != 1 ||
		report.Members[0].Usage[0].Input != .3 || !report.Members[0].You || !report.UploadAllowed ||
		len(report.Pools) != 1 || report.Pools[0].Audit != nil {
		t.Fatal("wrong report for the uploading group")
	}
	if report := check(viewer); report.Group != "Separate" || len(report.Members) != 2 || report.UploadAllowed ||
		report.Members[0].Name != "Guest" || !report.Members[0].You || !report.Members[0].ViewOnly || len(report.Pools) != 0 {
		t.Fatal("wrong report for the view-only group")
	}
	for _, path := range []string{"/v1/check", "/v1/usage"} {
		if code, headers, _ := call("POST", path, viewer.Upload, "", nil, false); code != 403 || headers.Get("X-Magpie-Family-Mode") != "view-only" {
			t.Fatal("view-only credential reached the upload path")
		}
	}
	for _, attack := range []string{"/v1/report", "/v1/admin/reports", "/v1/check?group=Existing"} {
		if code, _, _ := call("GET", attack, viewer.Upload, reportType, nil, false); code == 200 {
			t.Fatal("view-only credential escaped its own group")
		}
	}
	if code, _, _ := call("POST", "/v1/admin", viewer.Upload, "", nil, false); code == 200 {
		t.Fatal("member authorizes administration")
	}
	now = time.Now().UnixMilli()
	window.Read, window.Last, window.Codes = now, now, []string{gamma.Permit.Code}
	window.Input, window.AtRead = 1.2, 1.2
	body, err = json.Marshal(Snapshot{Basis: Basis, At: now, Windows: []Window{window}})
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := call("POST", "/v1/usage", gamma.Upload, "", body, false); code != 204 {
		t.Fatalf("second group's snapshot rejected: %d", code)
	}
	code, _, data := call("GET", "/v1/admin/reports", manager.key, "", nil, false)
	var all AdminReports
	if code != 200 || json.Unmarshal(data, &all) != nil || len(all.Reports) != 2 ||
		all.Reports[0].Group != "Existing" || all.Reports[1].Group != "Separate" ||
		len(all.Reports[0].Pools) != 1 || all.Reports[0].Pools[0].Total.USD() != .3 ||
		len(all.Reports[1].Pools) != 1 || all.Reports[1].Pools[0].Total.USD() != 1.2 ||
		bytes.Contains(data, []byte(contact)) || bytes.Contains(data, []byte(salutation)) || bytes.Contains(data, []byte("private order")) {
		t.Fatal("administrator did not receive separate family reports free of ledger details")
	}
	if code, _, _ = call("GET", "/v1/admin/reports", viewerKey(manager.key), "", nil, false); code != 403 {
		t.Fatal("single-group viewer received all reports")
	}
	if report := check(viewer); len(report.Pools) != 1 || len(report.Members[1].Usage) != 1 || report.Members[1].Usage[0].Input != 1.2 {
		t.Fatal("member did not receive the second group's own amount")
	}
	admin(AdminRequest{Action: "revoke", Email: "beta@example.invalid"})
	if code, _, _ := call("POST", "/v1/check", viewer.Upload, reportType, nil, false); code != 401 {
		t.Fatal("revocation did not block reads")
	}
	inFamily := "Existing"
	move := AdminRequest{Action: "edit", Email: "gamma@example.invalid", Source: "referral", Intent: "active", Term: term, Family: &inFamily}
	admin(move)
	move.Family = &familyName
	admin(move)
	if code, _, _ := call("POST", "/v1/check", gamma.Upload, reportType, nil, false); code != 401 {
		t.Fatal("moving back restored a superseded membership")
	}
	reopened, err := NewManaged(dir)
	if err != nil || !strings.EqualFold(reopened.book.Customers[3].Family, "Separate") || reopened.book.Customers[3].Membership == "" {
		t.Fatal("moved membership not persisted")
	}
}

func TestMemberReportMetricsHeaderAndPrivacy(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	admin := func(request AdminRequest) AdminResult {
		t.Helper()
		if request.Action != "list" {
			request.Revision = manager.book.Revision
		}
		result, err := manager.handle(request)
		if err != nil {
			t.Fatalf("%s: %v", request.Action, err)
		}
		return result
	}

	admin(AdminRequest{Action: "create", Name: "UltraGroup"})
	admin(AdminRequest{Action: "create", Name: "SecretOtherGroup"})
	ultra, secretGroup := "UltraGroup", "SecretOtherGroup"
	aliasA, aliasB := "林尘", "苏砚"
	salA, contactA := "私密称呼-林先生", "contact_secret_13800138000"
	salB, contactB := "私密称呼-苏女士", "13900139000"
	const sentinelFen = int64(87654321)
	term := Term{Start: "2026-12-01", End: "2027-01-01", Fen: sentinelFen, Product: "20x-Ultra-VIP"}
	admin(AdminRequest{
		Action: "add", Email: "linchen@example.invalid", Source: "wechat", Intent: "active",
		Note: "私密成本备注", Family: &ultra, Alias: &aliasA, Salutation: &salA, Contact: &contactA, Term: term,
	})
	admin(AdminRequest{
		Action: "add", Email: "suyan@example.invalid", Source: "referral", Intent: "active",
		Note: "另一条订单备注", Family: &ultra, Alias: &aliasB, Salutation: &salB, Contact: &contactB, Term: term,
	})
	otherAlias := "跨组成员"
	admin(AdminRequest{
		Action: "add", Email: "other@example.invalid", Source: "referral", Intent: "active",
		Note: "他组订单", Family: &secretGroup, Alias: &otherAlias, Term: term,
	})
	ownerEmail := "owner-secret@example.invalid"
	admin(AdminRequest{Action: "family-owner", Name: ultra, OwnerEmail: &ownerEmail})
	admin(AdminRequest{Action: "capacity", Name: ultra, Pool: "Gemini", CapacityX: new(20.0)})
	admin(AdminRequest{Action: "set-member-limit", Email: "linchen@example.invalid", QuotaLimitX: new(4.0)})

	server := httptest.NewServer(manager)
	defer server.Close()

	enroll := func(email string) redemption {
		t.Helper()
		invite := admin(AdminRequest{Action: "invite", Email: email, History: true}).Invite
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/v1/redeem", nil)
		req.Header.Set("Authorization", "Bearer "+identityTag(invite[:64], email))
		req.Header.Set("X-Magpie-Family-History", "allow")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out redemption
		if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&out) != nil {
			t.Fatalf("redeem %s failed: %d", email, res.StatusCode)
		}
		return out
	}

	lin := enroll("linchen@example.invalid")
	su := enroll("suyan@example.invalid")

	// Advance server clock 10 minutes past permit.From so upload.Read >= permit.From
	// while latest usage (At/Last) can be ahead of quota snapshot Read for lag checks.
	baseTime := time.UnixMilli(lin.Permit.From).Add(10 * time.Minute).Truncate(time.Second)
	manager.service.Now = func() time.Time { return baseTime }

	nowMS := baseTime.UnixMilli()
	resetMS := baseTime.Add(3 * 24 * time.Hour).UnixMilli()
	startMS := resetMS - weekMS
	b1 := (startMS/1000 + 3600) - ((startMS/1000 + 3600) % BucketSeconds)
	b2 := (nowMS/1000 - 3600) - ((nowMS/1000 - 3600) % BucketSeconds)
	readMS := max(lin.Permit.From, su.Permit.From)

	upload := func(member redemption, used float64, readAt int64, inUSD, outUSD, cacheUSD float64, inTok, outTok, cacheTok int64, buckets []UsageBucket) {
		t.Helper()
		snap := Snapshot{
			Basis: Basis,
			At:    nowMS,
			Windows: []Window{{
				Pool:    "Gemini",
				Codes:   []string{member.Permit.Code},
				Read:    readAt,
				Reset:   resetMS,
				Used:    &used,
				Last:    nowMS - 1000,
				AtRead:  inUSD + outUSD + cacheUSD,
				Buckets: buckets,
				Amount: Amount{
					Input:        inUSD,
					Output:       outUSD,
					Cache:        cacheUSD,
					InputTokens:  inTok,
					OutputTokens: outTok,
					CacheTokens:  cacheTok,
					Models: []ModelAmount{{
						Model: "gemini-4-neon",
						Amount: Amount{
							Input:        inUSD,
							Output:       outUSD,
							Cache:        cacheUSD,
							InputTokens:  inTok,
							OutputTokens: outTok,
							CacheTokens:  cacheTok,
						},
					}},
				},
			}},
		}
		raw, _ := json.Marshal(snap)
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/v1/usage", bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+member.Upload)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 204 {
			t.Fatalf("upload failed: %d", res.StatusCode)
		}
	}

	upload(lin, 45.0, readMS, 12, 18, 5, 4_000_000, 1_200_000, 33_000_000, []UsageBucket{
		{At: b1, Input: 5, Output: 7, Cache: 2, InputTokens: 1_500_000, OutputTokens: 500_000, CacheTokens: 13_000_000},
		{At: b2, Input: 7, Output: 11, Cache: 3, InputTokens: 2_500_000, OutputTokens: 700_000, CacheTokens: 20_000_000},
	})
	upload(su, 45.0, readMS, 4, 6, 2, 1_300_000, 400_000, 13_000_000, []UsageBucket{
		{At: b2, Input: 4, Output: 6, Cache: 2, InputTokens: 1_300_000, OutputTokens: 400_000, CacheTokens: 13_000_000},
	})

	// Push a VPS snapshot whose Read is 1s newer than upload readMS (so it fuses as vps-gcp-agy)
	// yet still ~10 minutes behind nowMS (so QuotaBehindUsage and QuotaLagSeconds are populated),
	// plus an untriggered Claude & GPT pool (used=0, reset=0) to verify untriggered pools surface under metrics.
	snapRead := readMS + 1000
	snapUsed := 45.0
	zeroUsed := 0.0
	admin(AdminRequest{
		Action: "quota-snapshot",
		QuotaSnapshots: []QuotaSnapshot{
			{
				Family: ultra,
				Pool:   "Gemini",
				Used:   &snapUsed,
				Reset:  resetMS,
				Read:   snapRead,
				Source: "vps-gcp-agy",
			},
			{
				Family:      ultra,
				Pool:        "Claude & GPT",
				Used:        &zeroUsed,
				SessionUsed: &zeroUsed,
				Reset:       0,
				Read:        snapRead,
				Source:      "vps-gcp-agy",
			},
		},
	})
	admin(AdminRequest{Action: "capacity", Name: ultra, Pool: "Claude & GPT", CapacityX: new(20.0)})

	const reportType = "application/vnd.magpie.family-report+json"

	// 1. Legacy client (NO X-Magpie-Family-Metrics) MUST decode under strict legacy schema with zero unknown fields.
	type legacyAmount struct {
		Input      float64 `json:"input"`
		Output     float64 `json:"output"`
		Cache      float64 `json:"cache"`
		Unpriced   int     `json:"unpriced"`
		Incomplete bool    `json:"incomplete,omitempty"`
		Overlap    bool    `json:"overlap,omitempty"`
		Retained   bool    `json:"retained,omitempty"`
		Models     []struct {
			Model      string  `json:"model"`
			Input      float64 `json:"input"`
			Output     float64 `json:"output"`
			Cache      float64 `json:"cache"`
			Unpriced   int     `json:"unpriced"`
			Incomplete bool    `json:"incomplete,omitempty"`
			Overlap    bool    `json:"overlap,omitempty"`
			Retained   bool    `json:"retained,omitempty"`
		} `json:"models,omitempty"`
	}
	type legacyReport struct {
		Group         string `json:"group"`
		Now           int64  `json:"now"`
		UploadAllowed bool   `json:"uploadAllowed"`
		Pools         []struct {
			Name  string      `json:"name"`
			Used  *float64    `json:"used,omitempty"`
			Read  int64       `json:"read"`
			Reset int64       `json:"reset"`
			Audit *QuotaAudit `json:"audit,omitempty"`
		} `json:"pools"`
		Members []struct {
			Name     string `json:"name"`
			You      bool   `json:"you,omitempty"`
			ViewOnly bool   `json:"viewOnly,omitempty"`
			Usage    []struct {
				Pool string `json:"pool"`
				At   int64  `json:"at"`
				legacyAmount
			} `json:"usage"`
		} `json:"members"`
		Limits map[string]memberLimit `json:"limits,omitempty"`
	}

	for _, withLimits := range []bool{false, true} {
		req := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+lin.Upload)
		req.Header.Set("Accept", reportType)
		if withLimits {
			req.Header.Set("X-Magpie-Family-Limits", "1")
		}
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("legacy check (limits=%v) status %d", withLimits, rec.Code)
		}
		var legacy legacyReport
		if err := decode(rec.Body.Bytes(), &legacy); err != nil {
			t.Fatalf("legacy strict decode failed (limits=%v): %v\nbody=%s", withLimits, err, rec.Body.String())
		}
	}

	// 2. New client WITH X-Magpie-Family-Metrics: 1 (both alone and alongside X-Magpie-Family-Limits: 1).
	for _, alsoLimits := range []bool{false, true} {
		req := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+lin.Upload)
		req.Header.Set("Accept", reportType)
		req.Header.Set("X-Magpie-Family-Metrics", "1")
		if alsoLimits {
			req.Header.Set("X-Magpie-Family-Limits", "1")
		}
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("metrics check (alsoLimits=%v) status %d", alsoLimits, rec.Code)
		}
		raw := rec.Body.Bytes()
		var got memberReport
		if err := decode(raw, &got); err != nil {
			t.Fatalf("metrics decode failed: %v\nbody=%s", err, string(raw))
		}
		if got.Group != ultra || len(got.Pools) != 2 {
			t.Fatalf("unexpected metrics header report: %+v", got)
		}
		pool := got.Pools[0]
		if pool.Name != "Gemini" || pool.CapacityX != 20 || pool.Audit != nil || len(pool.UsageTimeline) == 0 || pool.QuotaSource == "" {
			t.Fatalf("missing metrics fields or audit leaked: %+v", pool)
		}
		if !pool.QuotaBehindUsage || pool.QuotaLagSeconds <= 0 {
			t.Fatalf("expected quotaBehindUsage lag metadata, got behind=%v lag=%d", pool.QuotaBehindUsage, pool.QuotaLagSeconds)
		}
		if pool.AtRead <= 0 || pool.Estimate <= 0 {
			t.Fatalf("expected fallback estimate from atRead under metrics, got atRead=%v estimate=%v", pool.AtRead, pool.Estimate)
		}
		if got.Limits["Gemini"].CapacityX != 20 || got.Limits["Gemini"].Estimate != pool.Estimate {
			t.Fatalf("missing limits map or estimate in metrics response: %+v", got.Limits)
		}
		untriggered := got.Pools[1]
		if untriggered.Name != "Claude & GPT" || untriggered.Reset != 0 || untriggered.Used == nil || *untriggered.Used != 0 ||
			untriggered.SessionUsed == nil || *untriggered.SessionUsed != 0 || untriggered.CapacityX != 20 {
			t.Fatalf("expected untriggered Claude & GPT pool under metrics, got: %+v", untriggered)
		}
		if len(got.Members) != 2 || got.Members[0].Name != aliasA || !got.Members[0].You || got.Members[1].Name != aliasB {
			t.Fatalf("unexpected member display names: %+v", got.Members)
		}
		linUse := got.Members[0].Usage[0]
		if linUse.TotalTokens != 38_200_000 || linUse.EstimatedTokens || linUse.TimelineSource != "buckets" || len(linUse.Timeline) < 2 {
			t.Fatalf("missing rich member metrics: %+v", linUse)
		}
		if linUse.WindowPct == nil || *linUse.WindowPct <= 0 || linUse.SharePct == nil || *linUse.SharePct <= 0 {
			t.Fatalf("missing windowPct/sharePct: %+v", linUse)
		}
		if linUse.QuotaLimitX != 4 || linUse.QuotaLimitPct != 20 || linUse.QuotaLimitUsedPct == nil || !linUse.OverQuotaLimit {
			t.Fatalf("expected soft limit 4x / 20%% and overQuotaLimit=true, got: %+v", linUse)
		}

		// Strict privacy check: NEVER expose emails, contacts, salutations, prices/orders, other groups, or audit fields.
		for _, forbidden := range []string{
			"@", "example.invalid", "linchen", "suyan", "owner-secret",
			salA, salB, contactA, contactB, "13800138000", "13900139000",
			"私密成本备注", "另一条订单备注", strconv.FormatInt(sentinelFen, 10), "20x-Ultra-VIP", `"fen"`,
			secretGroup, otherAlias,
			`"audit"`, `"observedX"`, `"explainedX"`, `"unknownX"`, `"signals"`, `"intervals"`, `"rates"`,
		} {
			if bytes.Contains(raw, []byte(forbidden)) {
				t.Fatalf("privacy violation: /v1/check metrics response leaked %q", forbidden)
			}
		}
		if err := checkNoSensitiveJSON(raw, sensitiveMemberReportJSONKeys, sentinelFen); err != nil {
			t.Fatalf("privacy violation in /v1/check metrics JSON: %v", err)
		}
	}
}

var sensitiveMemberReportJSONKeys = map[string]struct{}{
	"fen":        {},
	"costFen":    {},
	"terms":      {},
	"orders":     {},
	"email":      {},
	"contact":    {},
	"salutation": {},
	"note":       {},
	"audit":      {},
	"observedX":  {},
	"explainedX": {},
	"unknownX":   {},
	"signals":    {},
	"intervals":  {},
	"rates":      {},
}

func checkNoSensitiveJSON(raw []byte, forbiddenKeys map[string]struct{}, sentinelFen int64) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return fmt.Errorf("decode json: %w", err)
	}
	sentinelStr := strconv.FormatInt(sentinelFen, 10)
	var walk func(node any, path string) error
	walk = func(node any, path string) error {
		switch v := node.(type) {
		case map[string]any:
			for k, child := range v {
				childPath := path + "." + k
				if _, bad := forbiddenKeys[k]; bad {
					return fmt.Errorf("leaked forbidden key %q at %s", k, childPath)
				}
				if err := walk(child, childPath); err != nil {
					return err
				}
			}
		case []any:
			for i, child := range v {
				if err := walk(child, fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
		case json.Number:
			if v.String() == sentinelStr {
				return fmt.Errorf("leaked sentinel amount %s at %s", sentinelStr, path)
			}
			if n, err := v.Int64(); err == nil && n == sentinelFen {
				return fmt.Errorf("leaked sentinel amount %d at %s", sentinelFen, path)
			}
			if f, err := v.Float64(); err == nil && f == float64(sentinelFen) {
				return fmt.Errorf("leaked sentinel amount %v at %s", v, path)
			}
		}
		return nil
	}
	return walk(root, "$")
}

func TestCheckNoSensitiveJSON(t *testing.T) {
	const sentinelFen = int64(87654321)

	// Timestamp containing "9900" (e.g. 1798299000000) and larger numbers containing sentinel substring must pass.
	clean := []byte(`{"group":"UltraGroup","pools":[{"name":"Gemini","usageTimeline":[{"at":1798299000000,"used":45},{"at":1876543210000,"used":46}]}]}`)
	if err := checkNoSensitiveJSON(clean, sensitiveMemberReportJSONKeys, sentinelFen); err != nil {
		t.Fatalf("clean metrics JSON unexpectedly failed: %v", err)
	}

	// Leaked forbidden keys (top-level or nested) must be caught.
	for _, payload := range []string{
		`{"group":"UltraGroup","orders":[{"amount":1}]}`,
		`{"group":"UltraGroup","pools":[{"name":"Gemini","audit":{"status":"ok"}}]}`,
		`{"group":"UltraGroup","members":[{"name":"林尘","email":"a@b.c"}]}`,
		`{"group":"UltraGroup","members":[{"name":"林尘","costFen":100}]}`,
	} {
		if err := checkNoSensitiveJSON([]byte(payload), sensitiveMemberReportJSONKeys, sentinelFen); err == nil {
			t.Fatalf("expected forbidden key error for payload %s", payload)
		}
	}

	// Exact sentinel amount as integer or float must be caught.
	for _, payload := range []string{
		`{"group":"UltraGroup","pools":[{"amount":87654321}]}`,
		`{"group":"UltraGroup","pools":[{"amount":87654321.0}]}`,
	} {
		if err := checkNoSensitiveJSON([]byte(payload), sensitiveMemberReportJSONKeys, sentinelFen); err == nil {
			t.Fatalf("expected sentinel amount error for payload %s", payload)
		}
	}
}

func TestMemberReportRecoveredReferenceEstimateWhenAtReadZero(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	const groupName = "Ultra-Recovered"
	const ownerEmail = "owner@example.invalid"
	const reportType = "application/vnd.magpie.family-report+json"

	adminCall := func(body map[string]any) AdminResult {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/v1/admin", bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("admin %v failed (%d): %s", body["action"], rec.Code, rec.Body.String())
		}
		var res AdminResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		return res
	}

	res := adminCall(map[string]any{"action": "create", "name": groupName, "ownerEmail": ownerEmail})
	res = adminCall(map[string]any{
		"action": "add", "revision": res.Revision, "family": groupName,
		"email": ownerEmail, "alias": "主人", "source": "self", "intent": "active",
		"term": map[string]any{"start": "2026-12-01", "end": "2027-01-01", "fen": 100, "product": "20x-Ultra"},
	})
	res = adminCall(map[string]any{
		"action": "capacity", "revision": res.Revision, "name": groupName, "pool": "Gemini", "capacityX": 20,
	})
	inv := adminCall(map[string]any{"action": "invite", "revision": res.Revision, "email": ownerEmail, "history": true})

	srv := httptest.NewServer(manager)
	defer srv.Close()
	redeemReq, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/redeem", nil)
	redeemReq.Header.Set("Authorization", "Bearer "+identityTag(inv.Invite[:64], ownerEmail))
	redeemReq.Header.Set("X-Magpie-Family-History", "allow")
	redeemRes, err := http.DefaultClient.Do(redeemReq)
	if err != nil {
		t.Fatal(err)
	}
	var cred redemption
	if redeemRes.StatusCode != 200 || json.NewDecoder(redeemRes.Body).Decode(&cred) != nil {
		redeemRes.Body.Close()
		t.Fatalf("redeem failed: %d", redeemRes.StatusCode)
	}
	redeemRes.Body.Close()

	base := time.UnixMilli(cred.Permit.From).Add(10 * time.Minute).Truncate(time.Second)
	now := base
	manager.service.Now = func() time.Time { return now }
	reset := base.Add(72 * time.Hour)

	// First upload at 20% used ($200), then quota recovers to 16% used ($338.56).
	now = base.Add(10 * time.Minute)
	snap1 := weekly(now, reset, 20, 200)
	snap1.Windows[0].Codes = []string{cred.Permit.Code}
	raw1, _ := json.Marshal(snap1)
	req1 := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(raw1))
	req1.RemoteAddr = "127.0.0.1:50001"
	req1.Header.Set("Authorization", "Bearer "+cred.Upload)
	req1.Header.Set("Content-Type", "application/json")
	rec1 := httptest.NewRecorder()
	manager.ServeHTTP(rec1, req1)
	if rec1.Code != 204 {
		t.Fatalf("upload 1 failed: %d", rec1.Code)
	}

	now = base.Add(20 * time.Minute)
	snap2 := weekly(now, reset, 16, 338.56)
	snap2.Windows[0].Codes = []string{cred.Permit.Code}
	snap2.Windows[0].Recovered = true
	raw2, _ := json.Marshal(snap2)
	req2 := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(raw2))
	req2.RemoteAddr = "127.0.0.1:50001"
	req2.Header.Set("Authorization", "Bearer "+cred.Upload)
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	manager.ServeHTTP(rec2, req2)
	if rec2.Code != 204 {
		t.Fatalf("upload 2 failed: %d", rec2.Code)
	}

	// Push fresh vps-gcp-agy snapshot AFTER snap2.Read so fuseQuotaSnapshots clears pool.AtRead to 0
	// while QuotaBehindUsage == false (read is fresher than last usage!).
	now = base.Add(25 * time.Minute)
	used16 := 16.0
	adminCall(map[string]any{
		"action": "quota-snapshot",
		"quotaSnapshots": []QuotaSnapshot{{
			Family: groupName,
			Pool:   "Gemini",
			Used:   &used16,
			Reset:  reset.UnixMilli(),
			Read:   now.UnixMilli(),
			Source: "vps-gcp-agy",
		}},
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
	req.RemoteAddr = "127.0.0.1:50001"
	req.Header.Set("Authorization", "Bearer "+cred.Upload)
	req.Header.Set("Accept", reportType)
	req.Header.Set("X-Magpie-Family-Metrics", "1")
	req.Header.Set("X-Magpie-Family-Limits", "1")
	rec := httptest.NewRecorder()
	manager.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("metrics check failed: %d %s", rec.Code, rec.Body.String())
	}
	var got memberReport
	if err := decode(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if len(got.Pools) != 1 {
		t.Fatalf("expected 1 pool, got %+v", got.Pools)
	}
	pool := got.Pools[0]
	// $338.56 / 0.16 = $2116.00 even though pool.AtRead == 0 and Reason == "recovered"!
	if pool.AtRead != 0 || pool.QuotaBehindUsage {
		t.Fatalf("expected AtRead==0 and QuotaBehindUsage==false on fresh vps-gcp-agy read, got atRead=%v behind=%v",
			pool.AtRead, pool.QuotaBehindUsage)
	}
	if pool.Estimate != 2116 {
		t.Fatalf("expected recovered reference estimate 2116, got %v", pool.Estimate)
	}
	if got.Limits["Gemini"].Estimate != 2116 {
		t.Fatalf("expected limits estimate 2116, got %+v", got.Limits)
	}

	// Verify resolveFullWindowUSD refuses noisy division when reason=="recovered" and used < 1%.
	tinyUsed := 0.5
	tinyPool := Pool{Reason: "recovered", Used: &tinyUsed, Total: Amount{Input: 338.56}}
	if fw, _ := resolveFullWindowUSD(&tinyPool); fw != 0 {
		t.Fatalf("expected 0 estimate when recovered and used < 1%%, got %v", fw)
	}
}

func TestMemberReportAgyUsage0412StrictDecode(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	admin := func(req AdminRequest) AdminResult {
		t.Helper()
		if req.Action != "list" {
			req.Revision = manager.book.Revision
		}
		res, err := manager.handle(req)
		if err != nil {
			t.Fatalf("admin %s: %v", req.Action, err)
		}
		return res
	}

	const groupName = "Ultra-Compat"
	const reportType = "application/vnd.magpie.family-report+json"
	fam := groupName
	aliasA, aliasB := "成员甲", "成员乙"
	term := Term{Start: "2026-12-01", End: "2027-01-01", Fen: 9900, Product: "20x-Ultra"}
	admin(AdminRequest{Action: "create", Name: groupName})
	admin(AdminRequest{Action: "add", Email: "alpha@example.invalid", Source: "self", Intent: "active", Family: &fam, Alias: &aliasA, Term: term})
	admin(AdminRequest{Action: "add", Email: "beta@example.invalid", Source: "self", Intent: "active", Family: &fam, Alias: &aliasB, Term: term})
	admin(AdminRequest{Action: "capacity", Name: groupName, Pool: "Gemini", CapacityX: new(20.0)})
	admin(AdminRequest{Action: "set-member-limit", Email: "alpha@example.invalid", QuotaLimitX: new(4.0)})

	srv := httptest.NewServer(manager)
	defer srv.Close()

	inv := admin(AdminRequest{Action: "invite", Email: "alpha@example.invalid", History: true}).Invite
	redeemReq, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/redeem", nil)
	redeemReq.Header.Set("Authorization", "Bearer "+identityTag(inv[:64], "alpha@example.invalid"))
	redeemReq.Header.Set("X-Magpie-Family-History", "allow")
	redeemRes, err := http.DefaultClient.Do(redeemReq)
	if err != nil {
		t.Fatal(err)
	}
	var cred redemption
	if redeemRes.StatusCode != http.StatusOK || json.NewDecoder(redeemRes.Body).Decode(&cred) != nil {
		redeemRes.Body.Close()
		t.Fatalf("redeem failed: %d", redeemRes.StatusCode)
	}
	redeemRes.Body.Close()

	base := time.UnixMilli(cred.Permit.From).Add(10 * time.Minute).Truncate(time.Second)
	manager.service.Now = func() time.Time { return base }
	reset := base.Add(72 * time.Hour)

	// Upload a recovered snapshot so estimate > 0 and estimateBasis/estimateBias/estimateNote are all populated.
	snap := weekly(base, reset, 20, 380)
	snap.Windows[0].Codes = []string{cred.Permit.Code}
	snap.Windows[0].Recovered = true
	rawSnap, _ := json.Marshal(snap)
	upReq := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(rawSnap))
	upReq.RemoteAddr = "127.0.0.1:50001"
	upReq.Header.Set("Authorization", "Bearer "+cred.Upload)
	upReq.Header.Set("Content-Type", "application/json")
	upRec := httptest.NewRecorder()
	manager.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusNoContent {
		t.Fatalf("upload failed: %d", upRec.Code)
	}

	// Exact agy-usage 0.4.12 protocol.go wire types: memberPool includes estimateBasis/estimateBias/estimateNote,
	// whereas memberLimit ONLY defines reset, capacityX, estimate.
	type agy0412Amount struct {
		Input        float64 `json:"input"`
		Output       float64 `json:"output"`
		Cache        float64 `json:"cache"`
		InputTokens  int64   `json:"inputTokens,omitempty"`
		OutputTokens int64   `json:"outputTokens,omitempty"`
		CacheTokens  int64   `json:"cacheTokens,omitempty"`
		Unpriced     int     `json:"unpriced"`
		Incomplete   bool    `json:"incomplete"`
		Overlap      bool    `json:"overlap,omitempty"`
		Models       []struct {
			Model        string  `json:"model"`
			Input        float64 `json:"input"`
			Output       float64 `json:"output"`
			Cache        float64 `json:"cache"`
			InputTokens  int64   `json:"inputTokens,omitempty"`
			OutputTokens int64   `json:"outputTokens,omitempty"`
			CacheTokens  int64   `json:"cacheTokens,omitempty"`
			Unpriced     int     `json:"unpriced"`
			Incomplete   bool    `json:"incomplete"`
			Overlap      bool    `json:"overlap,omitempty"`
		} `json:"models,omitempty"`
	}
	type agy0412MemberLimit struct {
		Reset     int64   `json:"reset"`
		CapacityX float64 `json:"capacityX,omitempty"`
		Estimate  float64 `json:"estimate,omitempty"`
	}
	type agy0412MemberPool struct {
		Name             string             `json:"name"`
		Start            int64              `json:"start,omitempty"`
		Used             *float64           `json:"used,omitempty"`
		SessionUsed      *float64           `json:"sessionUsed,omitempty"`
		SessionReset     int64              `json:"sessionReset,omitempty"`
		Read             int64              `json:"read"`
		Reset            int64              `json:"reset"`
		CapacityX        float64            `json:"capacityX,omitempty"`
		Estimate         float64            `json:"estimate,omitempty"`
		EstimateBasis    string             `json:"estimateBasis,omitempty"`
		EstimateBias     string             `json:"estimateBias,omitempty"`
		EstimateNote     string             `json:"estimateNote,omitempty"`
		AtRead           float64            `json:"atRead,omitempty"`
		Reason           string             `json:"reason,omitempty"`
		Recovered        bool               `json:"recovered,omitempty"`
		QuotaSource      string             `json:"quotaSource,omitempty"`
		QuotaReadAt      int64              `json:"quotaReadAt,omitempty"`
		LastUsageAt      int64              `json:"lastUsageAt,omitempty"`
		QuotaBehindUsage bool               `json:"quotaBehindUsage,omitempty"`
		QuotaLagSeconds  int64              `json:"quotaLagSeconds,omitempty"`
		Observations     []QuotaObservation `json:"observations,omitempty"`
		UsageTimeline    []MemberPoint      `json:"usageTimeline,omitempty"`
		Audit            *QuotaAudit        `json:"audit,omitempty"`
	}
	type agy0412MemberUse struct {
		Pool              string        `json:"pool"`
		At                int64         `json:"at"`
		Retained          bool          `json:"retained,omitempty"`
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
		agy0412Amount
	}
	type agy0412MemberRow struct {
		Name          string             `json:"name"`
		You           bool               `json:"you,omitempty"`
		ViewOnly      bool               `json:"viewOnly,omitempty"`
		QuotaLimitX   float64            `json:"quotaLimitX,omitempty"`
		QuotaLimitPct float64            `json:"quotaLimitPct,omitempty"`
		Usage         []agy0412MemberUse `json:"usage"`
	}
	type agy0412Report struct {
		Group         string                        `json:"group"`
		Now           int64                         `json:"now"`
		UploadAllowed bool                          `json:"uploadAllowed"`
		Pools         []agy0412MemberPool           `json:"pools"`
		Members       []agy0412MemberRow            `json:"members"`
		Limits        map[string]agy0412MemberLimit `json:"limits,omitempty"`
	}

	// 1. agy-usage 0.4.12 sends Accept + X-Magpie-Family-Metrics: 1 + X-Magpie-Family-Estimate-Meta: 1
	// and decodes with DisallowUnknownFields().
	req := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
	req.RemoteAddr = "127.0.0.1:50001"
	req.Header.Set("Authorization", "Bearer "+cred.Upload)
	req.Header.Set("Accept", reportType)
	req.Header.Set("X-Magpie-Family-Metrics", "1")
	req.Header.Set(hdrEstimateMeta, "1")
	rec := httptest.NewRecorder()
	manager.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("0.4.12 /v1/check status=%d body=%s", rec.Code, rec.Body.String())
	}

	dec := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
	dec.DisallowUnknownFields()
	var got agy0412Report
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("agy-usage 0.4.12 DisallowUnknownFields decode failed: %v\nbody=%s", err, rec.Body.String())
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		t.Fatalf("unexpected trailing JSON data: %v", err)
	}
	if got.Group != groupName || len(got.Pools) != 1 {
		t.Fatalf("unexpected decoded 0.4.12 report: %+v", got)
	}
	pool := got.Pools[0]
	if pool.Estimate <= 0 || pool.EstimateBasis == "" || pool.EstimateBias == "" || pool.EstimateNote == "" {
		t.Fatalf("expected pool estimate and metadata in 0.4.12 report, got: %+v", pool)
	}
	if lim := got.Limits["Gemini"]; lim.Reset != reset.UnixMilli() || lim.CapacityX != 20 || lim.Estimate != pool.Estimate {
		t.Fatalf("unexpected limits entry in 0.4.12 report: %+v", got.Limits)
	}

	// 2. Legacy agy-usage 0.4.6-0.4.11 (without X-Magpie-Family-Estimate-Meta) still omits all 3 metadata fields.
	legacyReq := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
	legacyReq.RemoteAddr = "127.0.0.1:50001"
	legacyReq.Header.Set("Authorization", "Bearer "+cred.Upload)
	legacyReq.Header.Set("Accept", reportType)
	legacyReq.Header.Set("X-Magpie-Family-Metrics", "1")
	legacyRec := httptest.NewRecorder()
	manager.ServeHTTP(legacyRec, legacyReq)
	if legacyRec.Code != http.StatusOK {
		t.Fatalf("legacy /v1/check status=%d", legacyRec.Code)
	}
	for _, forbidden := range []string{`"estimateBasis"`, `"estimateBias"`, `"estimateNote"`} {
		if bytes.Contains(legacyRec.Body.Bytes(), []byte(forbidden)) {
			t.Fatalf("legacy 0.4.6-0.4.11 response unexpectedly included %s", forbidden)
		}
	}
}

func TestMemberReportEarlyResetHeaderGatingAndLegacyStrictDecode(t *testing.T) {
	dir := t.TempDir()
	resetTime := bjtTime(2026, 12, 27, 17, 37, 26)
	resetMS := resetTime.UnixMilli()
	preTime := bjtTime(2026, 12, 25, 7, 24, 47).UnixMilli()
	postTime := bjtTime(2026, 12, 25, 9, 51, 59)
	postMS := postTime.UnixMilli()

	ownerEmail := "owner-er@example.invalid"
	preOnlyEmail := "preonly-er@example.invalid"
	cfg := []group{{
		Name:    "EarlyReset-Member",
		Owner:   ownerEmail,
		Viewers: []string{digest(strings.Repeat("v", 64))},
		Members: []memberSpec{
			{Name: ownerEmail, Alias: "主号"},
			{Name: preOnlyEmail, Alias: "仅重置前"},
		},
	}}
	cfgBytes, _ := json.Marshal(cfg)
	srv, err := NewServer(cfgBytes, dir)
	if err != nil {
		t.Fatal(err)
	}
	srv.capacities = map[string]map[string]float64{
		"EarlyReset-Member": {"Gemini": 20},
	}
	srv.Now = func() time.Time { return postTime }

	// Seed active upload token for owner so /v1/check authenticates via HTTP.
	uploadToken := strings.Repeat("e", 64)
	permit := Permit{
		Salt:  strings.Repeat("1", 64),
		Code:  strings.Repeat("2", 16),
		From:  resetTime.Add(-Week).UnixMilli(),
		Until: resetTime.Add(Week).UnixMilli(),
	}
	ownerID := cfg[0].Members[0].id("EarlyReset-Member")
	if err := srv.storeAccess(map[string]authorization{
		ownerID: {Upload: digest(uploadToken), Permit: permit},
	}); err != nil {
		t.Fatal(err)
	}

	// Pre-reset uploads (owner has explicit tokens; preOnly has USD without tokens so preResetEstimatedTokens=true).
	ownerPre := UsageBucket{
		At:    bjtTime(2026, 12, 25, 7, 0, 0).Unix(),
		Input: 300, Output: 100, Cache: 0,
		InputTokens: 600000, OutputTokens: 200000, CacheTokens: 100000,
	}
	preOnlyBucket := UsageBucket{
		At:    bjtTime(2026, 12, 25, 5, 30, 0).Unix(),
		Input: 120, Output: 80, Cache: 0,
	}
	ownerPost := UsageBucket{
		At:    bjtTime(2026, 12, 25, 9, 0, 0).Unix(),
		Input: 60, Output: 40, Cache: 0,
		InputTokens: 100000, OutputTokens: 50000, CacheTokens: 25000,
	}
	saveWin := func(member string, at int64, w Window) {
		t.Helper()
		if err := srv.save(grant{group: &cfg[0], writer: member}, Snapshot{Basis: Basis, At: at, Windows: []Window{w}}, resetMS-weekMS); err != nil {
			t.Fatalf("save %s failed: %v", member, err)
		}
	}
	saveWin(ownerEmail, preTime, Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: preTime, Reset: resetMS, Used: testFloatPtr(40.0),
		Last: preTime - 1000, AtRead: 400.0, Buckets: []UsageBucket{ownerPre},
		Amount: Amount{
			Input: 300, Output: 100, Cache: 0,
			InputTokens: 600000, OutputTokens: 200000, CacheTokens: 100000,
			Models: []ModelAmount{{Model: "gemini-2.5-pro", Amount: Amount{Input: 300, Output: 100}}},
		},
	})
	saveWin(preOnlyEmail, preTime, Window{
		Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: preTime, Reset: resetMS, Used: testFloatPtr(40.0),
		Last: preTime - 2000, AtRead: 200.0, Buckets: []UsageBucket{preOnlyBucket},
		Amount: Amount{Input: 120, Output: 80, Cache: 0},
	})

	// Record official quota samples showing an early reset (40% -> 0% -> 10% with same natural reset).
	writeOfficialSamples(t, dir, "EarlyReset-Member", "Gemini", []officialQuotaSample{
		{Read: bjtTime(2026, 12, 25, 7, 15, 0).UnixMilli(), Reset: resetMS, Used: 40.0},
		{Read: bjtTime(2026, 12, 25, 8, 0, 0).UnixMilli(), Reset: resetMS, Used: 0.0},
		{Read: postMS, Reset: resetMS, Used: 10.0},
	})

	// Post-reset upload only from owner (preOnlyEmail has NO post-reset activity).
	saveWin(ownerEmail, postMS, Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: postMS, Reset: resetMS, Used: testFloatPtr(10.0),
		Last: postMS - 1000, AtRead: 100.0, Buckets: []UsageBucket{ownerPre, ownerPost},
		Amount: Amount{
			Input: 360, Output: 140, Cache: 0,
			InputTokens: 700000, OutputTokens: 250000, CacheTokens: 125000,
		},
	})

	const reportType = "application/vnd.magpie.family-report+json"
	doCheck := func(headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
		req.RemoteAddr = "127.0.0.1:50002"
		req.Header.Set("Authorization", "Bearer "+uploadToken)
		req.Header.Set("Accept", reportType)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("/v1/check status=%d body=%s", rec.Code, rec.Body.String())
		}
		return rec
	}

	// 1. With X-Magpie-Family-Early-Reset: 1 + Metrics + Estimate-Meta: returns all early-reset fields & pre-reset-only member.
	earlyRec := doCheck(map[string]string{
		"X-Magpie-Family-Metrics": "1",
		hdrEstimateMeta:           "1",
		hdrEarlyReset:             "1",
	})
	bodyStr := earlyRec.Body.String()
	if strings.Contains(bodyStr, ownerEmail) || strings.Contains(bodyStr, preOnlyEmail) {
		t.Fatalf("member report leaked real member email: %s", bodyStr)
	}
	var got memberReport
	if err := json.Unmarshal(earlyRec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal early reset report: %v", err)
	}
	if len(got.Pools) != 1 {
		t.Fatalf("expected 1 pool, got %d", len(got.Pools))
	}
	pool := got.Pools[0]
	if pool.CycleStart <= 0 || pool.EarlyResetCount != 1 || pool.EarlyResetAt <= 0 || len(pool.EarlyResets) != 1 {
		t.Fatalf("missing early reset metadata on memberPool: %+v", pool)
	}
	if len(pool.CycleObservations) == 0 || len(pool.CycleUsageTimeline) == 0 {
		t.Fatalf("expected non-empty cycleObservations (%d) and cycleUsageTimeline (%d)", len(pool.CycleObservations), len(pool.CycleUsageTimeline))
	}
	// Estimate & Limits stay anchored to post-reset single pool ($100 / 10% = $1000), not full cycle ($700 / 10% = $7000).
	if pool.Estimate <= 0 || pool.Estimate > 2000 {
		t.Fatalf("expected single-pool estimate (~1000), got %.2f", pool.Estimate)
	}
	if lim := got.Limits["Gemini"]; lim.Estimate != pool.Estimate {
		t.Fatalf("limits estimate %.2f != pool estimate %.2f", lim.Estimate, pool.Estimate)
	}

	byAlias := map[string]memberRow{}
	for _, m := range got.Members {
		byAlias[m.Name] = m
	}
	ownerRow := byAlias["主号"]
	if len(ownerRow.Usage) != 1 {
		t.Fatalf("expected 1 usage for owner, got %+v", ownerRow.Usage)
	}
	ownerUse := ownerRow.Usage[0]
	if ownerUse.PreReset == nil || ownerUse.PreReset.USD() < 399.9 || ownerUse.PreResetTokens != 900000 || len(ownerUse.CycleTimeline) == 0 {
		t.Fatalf("owner usage missing preReset details: %+v", ownerUse)
	}
	preOnlyRow := byAlias["仅重置前"]
	if len(preOnlyRow.Usage) != 1 {
		t.Fatalf("pre-reset-only member must be preserved when early reset header is set, got %+v", preOnlyRow.Usage)
	}
	preOnlyUse := preOnlyRow.Usage[0]
	if preOnlyUse.PreReset == nil || preOnlyUse.PreReset.USD() < 199.9 || preOnlyUse.PreResetTokens <= 0 || !preOnlyUse.PreResetEstimatedTokens || len(preOnlyUse.CycleTimeline) == 0 {
		t.Fatalf("pre-reset-only member missing archived usage/tokens/timeline: %+v", preOnlyUse)
	}

	// 2. Without X-Magpie-Family-Early-Reset (legacy agy-usage 0.4.12): omits all 10 new fields and passes DisallowUnknownFields.
	legacyRec := doCheck(map[string]string{
		"X-Magpie-Family-Metrics": "1",
		hdrEstimateMeta:           "1",
	})
	forbiddenFields := []string{
		`"cycleStart"`, `"earlyResetCount"`, `"earlyResetAt"`, `"earlyResets"`,
		`"cycleObservations"`, `"cycleUsageTimeline"`,
		`"preReset"`, `"preResetTokens"`, `"preResetEstimatedTokens"`, `"cycleTimeline"`,
	}
	for _, field := range forbiddenFields {
		if bytes.Contains(legacyRec.Body.Bytes(), []byte(field)) {
			t.Fatalf("legacy response without %s unexpectedly included %s", hdrEarlyReset, field)
		}
	}
	type legacyMemberPool struct {
		Name             string             `json:"name"`
		Start            int64              `json:"start,omitempty"`
		Used             *float64           `json:"used,omitempty"`
		SessionUsed      *float64           `json:"sessionUsed,omitempty"`
		SessionReset     int64              `json:"sessionReset,omitempty"`
		Read             int64              `json:"read"`
		Reset            int64              `json:"reset"`
		CapacityX        float64            `json:"capacityX,omitempty"`
		Estimate         float64            `json:"estimate,omitempty"`
		EstimateBasis    string             `json:"estimateBasis,omitempty"`
		EstimateBias     string             `json:"estimateBias,omitempty"`
		EstimateNote     string             `json:"estimateNote,omitempty"`
		AtRead           float64            `json:"atRead,omitempty"`
		QuotaSource      string             `json:"quotaSource,omitempty"`
		QuotaReadAt      int64              `json:"quotaReadAt,omitempty"`
		LastUsageAt      int64              `json:"lastUsageAt,omitempty"`
		QuotaBehindUsage bool               `json:"quotaBehindUsage,omitempty"`
		QuotaLagSeconds  int64              `json:"quotaLagSeconds,omitempty"`
		Observations     []QuotaObservation `json:"observations,omitempty"`
		UsageTimeline    []MemberPoint      `json:"usageTimeline,omitempty"`
		Audit            *QuotaAudit        `json:"audit,omitempty"`
	}
	type legacyMemberUse struct {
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
		DeviceCount       int           `json:"deviceCount,omitempty"`
		Amount
	}
	type legacyMemberRow struct {
		Name          string            `json:"name"`
		You           bool              `json:"you,omitempty"`
		ViewOnly      bool              `json:"viewOnly,omitempty"`
		QuotaLimitX   float64           `json:"quotaLimitX,omitempty"`
		QuotaLimitPct float64           `json:"quotaLimitPct,omitempty"`
		DeviceCount   int               `json:"deviceCount,omitempty"`
		Usage         []legacyMemberUse `json:"usage"`
	}
	type legacyReport struct {
		Group         string                 `json:"group"`
		Now           int64                  `json:"now"`
		UploadAllowed bool                   `json:"uploadAllowed"`
		Pools         []legacyMemberPool     `json:"pools"`
		Members       []legacyMemberRow      `json:"members"`
		Limits        map[string]memberLimit `json:"limits,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(legacyRec.Body.Bytes()))
	dec.DisallowUnknownFields()
	var legacyGot legacyReport
	if err := dec.Decode(&legacyGot); err != nil {
		t.Fatalf("legacy DisallowUnknownFields decode failed: %v\nbody=%s", err, legacyRec.Body.String())
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		t.Fatalf("unexpected trailing JSON data: %v", err)
	}
	for _, m := range legacyGot.Members {
		if m.Name == "仅重置前" {
			for _, u := range m.Usage {
				if u.USD() != 0 {
					t.Fatalf("legacy response should not include archived pre-reset USD in post-reset usage, got %+v", u)
				}
			}
		}
	}

	// 3. With X-Magpie-Family-Early-Reset: 1 but WITHOUT X-Magpie-Family-Metrics: 1: must omit all early-reset fields.
	noMetricsRec := doCheck(map[string]string{
		hdrEarlyReset: "1",
	})
	for _, field := range forbiddenFields {
		if bytes.Contains(noMetricsRec.Body.Bytes(), []byte(field)) {
			t.Fatalf("response without metrics header unexpectedly included %s", field)
		}
	}
}

func TestMemberReportPresenceHeaderAndPrivacy(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	twoMinAgo := now.Add(-2 * time.Minute).UnixMilli()
	threeHrsAgo := now.Add(-3 * time.Hour).UnixMilli()

	dir := t.TempDir()
	cfg := []group{{
		Name:    "Ultra-Presence",
		Owner:   "alice@secret-domain.invalid",
		Viewers: []string{digest(strings.Repeat("v", 64))},
		Members: []memberSpec{
			{Name: "alice@secret-domain.invalid", Alias: "成员甲"},
			{Name: "bob@secret-domain.invalid", Alias: "成员乙"},
			{Name: "carol@secret-domain.invalid", Alias: "成员丙"},
			{Name: "dave@secret-domain.invalid", Alias: "成员丁"},
		},
	}}
	cfgBytes, _ := json.Marshal(cfg)
	srv, err := NewServer(cfgBytes, dir)
	if err != nil {
		t.Fatal(err)
	}
	srv.capacities = map[string]map[string]float64{"Ultra-Presence": {"Gemini": 20}}
	srv.Now = func() time.Time { return now }
	permit := Permit{
		Salt:  strings.Repeat("1", 64),
		Code:  strings.Repeat("2", 16),
		From:  now.Add(-24 * time.Hour).UnixMilli(),
		Until: now.Add(24 * time.Hour).UnixMilli(),
	}
	aliceToken := strings.Repeat("a", 64)
	records := map[string]authorization{
		(memberSpec{Name: "alice@secret-domain.invalid"}).id("Ultra-Presence"): {
			Devices: []deviceAccess{{
				DeviceID:    "dev-alice-secret-host",
				Label:       "Alice-Workstation",
				Upload:      digest(aliceToken),
				Permit:      permit,
				PlusVersion: "1.0.0",
				PlusState:   "sent",
				PlusSeen:    twoMinAgo,
			}},
		},
		(memberSpec{Name: "bob@secret-domain.invalid"}).id("Ultra-Presence"): {
			Devices: []deviceAccess{{
				DeviceID: "dev-bob-secret-host",
				Label:    "Bob-Workstation",
				Upload:   randomKey(),
				Permit:   permit,
				Client:   "agy-usage",
				Version:  "0.4.99-secret",
				State:    "evidence",
				LastSeen: twoMinAgo,
			}},
		},
		(memberSpec{Name: "carol@secret-domain.invalid"}).id("Ultra-Presence"): {
			Devices: []deviceAccess{{
				DeviceID: "dev-carol-secret-host",
				Label:    "Carol-Workstation",
				Upload:   randomKey(),
				Permit:   permit,
				Client:   "agy-usage",
				Version:  "0.4.99-secret",
				State:    "sent",
				LastSeen: threeHrsAgo,
			}},
		},
		(memberSpec{Name: "dave@secret-domain.invalid"}).id("Ultra-Presence"): {
			Devices: []deviceAccess{{
				DeviceID: "dev-dave-secret-host",
				Label:    "Dave-Workstation",
				Upload:   randomKey(),
				Permit:   permit,
				Client:   "agy-usage",
				Version:  "0.4.99-secret",
				State:    "proxy-env-blocked",
				LastSeen: twoMinAgo,
			}},
		},
	}
	if err := srv.storeAccess(records); err != nil {
		t.Fatal(err)
	}

	doCheck := func(headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
		req.Header.Set("Authorization", "Bearer "+aliceToken)
		req.Header.Set("Accept", "application/vnd.magpie.family-report+json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /v1/check status = %d, want 200; body=%s", rec.Code, rec.Body.String())
		}
		return rec
	}

	// 1. Legacy client without X-Magpie-Family-Presence must decode strictly without presence keys.
	legacyRec := doCheck(map[string]string{
		"X-Magpie-Family-Metrics": "1",
	})
	for _, forbidden := range []string{`"online"`, `"lastSeen"`, `"clientState"`} {
		if bytes.Contains(legacyRec.Body.Bytes(), []byte(forbidden)) {
			t.Fatalf("legacy /v1/check response unexpectedly contained %s: %s", forbidden, legacyRec.Body.String())
		}
	}
	type legacyMemberRow struct {
		Name          string        `json:"name"`
		You           bool          `json:"you,omitempty"`
		ViewOnly      bool          `json:"viewOnly,omitempty"`
		QuotaLimitX   float64       `json:"quotaLimitX,omitempty"`
		QuotaLimitPct float64       `json:"quotaLimitPct,omitempty"`
		DeviceCount   int           `json:"deviceCount,omitempty"`
		Usage         []memberUsage `json:"usage"`
	}
	type legacyReport struct {
		Group         string                 `json:"group"`
		Now           int64                  `json:"now"`
		UploadAllowed bool                   `json:"uploadAllowed"`
		Pools         []memberPool           `json:"pools"`
		Members       []legacyMemberRow      `json:"members"`
		Limits        map[string]memberLimit `json:"limits,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(legacyRec.Body.Bytes()))
	dec.DisallowUnknownFields()
	var legacyGot legacyReport
	if err := dec.Decode(&legacyGot); err != nil {
		t.Fatalf("legacy DisallowUnknownFields decode failed: %v\nbody=%s", err, legacyRec.Body.String())
	}

	// 2. Client with X-Magpie-Family-Metrics: 1 + X-Magpie-Family-Presence: 1 gets sanitized presence tuple and zero PII.
	presRec := doCheck(map[string]string{
		"X-Magpie-Family-Metrics": "1",
		hdrPresence:               "1",
	})
	rawBody := presRec.Body.String()
	for _, pii := range []string{
		"secret-domain.invalid",
		"dev-alice-secret-host",
		"dev-bob-secret-host",
		"Alice-Workstation",
		"0.4.99-secret",
		"proxy-env-blocked",
	} {
		if strings.Contains(rawBody, pii) {
			t.Fatalf("/v1/check presence response leaked PII/raw diagnostic %q: %s", pii, rawBody)
		}
	}
	var got memberReport
	if err := json.Unmarshal(presRec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal presence report: %v", err)
	}
	if len(got.Members) != 4 {
		t.Fatalf("members len = %d, want 4", len(got.Members))
	}
	// 成员甲: online/sent -> online=true, clientState="online"
	if got.Members[0].Online == nil || !*got.Members[0].Online || got.Members[0].LastSeen != twoMinAgo || got.Members[0].ClientState != "online" {
		t.Fatalf("member 0 presence = %+v, want online=true lastSeen=%d clientState=online", got.Members[0], twoMinAgo)
	}
	// 成员乙: online/evidence -> online=true, clientState="evidence"
	if got.Members[1].Online == nil || !*got.Members[1].Online || got.Members[1].LastSeen != twoMinAgo || got.Members[1].ClientState != "evidence" {
		t.Fatalf("member 1 presence = %+v, want online=true lastSeen=%d clientState=evidence", got.Members[1], twoMinAgo)
	}
	// 成员丙: stale 3h ago -> online=false, clientState="offline"
	if got.Members[2].Online == nil || *got.Members[2].Online || got.Members[2].LastSeen != threeHrsAgo || got.Members[2].ClientState != "offline" {
		t.Fatalf("member 2 presence = %+v, want online=false lastSeen=%d clientState=offline", got.Members[2], threeHrsAgo)
	}
	// 成员丁: online/non-whitelisted proxy-env-blocked -> sanitized to "online"
	if got.Members[3].Online == nil || !*got.Members[3].Online || got.Members[3].LastSeen != twoMinAgo || got.Members[3].ClientState != "online" {
		t.Fatalf("member 3 presence = %+v, want online=true lastSeen=%d clientState=online", got.Members[3], twoMinAgo)
	}
}
