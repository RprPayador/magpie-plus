package family

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	term := Term{Start: "2026-12-01", End: "2027-01-01", Fen: 9900, Product: "20x-Ultra-VIP"}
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
			"私密成本备注", "另一条订单备注", "9900", "20x-Ultra-VIP", `"fen"`,
			secretGroup, otherAlias,
			`"audit"`, `"observedX"`, `"explainedX"`, `"unknownX"`, `"signals"`, `"intervals"`, `"rates"`,
		} {
			if bytes.Contains(raw, []byte(forbidden)) {
				t.Fatalf("privacy violation: /v1/check metrics response leaked %q", forbidden)
			}
		}
	}
}
