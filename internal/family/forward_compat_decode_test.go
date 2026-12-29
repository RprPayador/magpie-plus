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
	"testing"
	"time"
)

func TestDecodeForwardCompatValidation(t *testing.T) {
	type sampleStruct struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
		Inner struct {
			Flag bool `json:"flag"`
		} `json:"inner"`
	}

	payloadWithUnknowns := []byte(`{"name":"alpha","count":3,"futureTop":"v2","inner":{"flag":true,"futureNested":{"k":1}}}`)

	// Strict decode must continue rejecting unknown fields.
	var strictOut sampleStruct
	if err := decode(payloadWithUnknowns, &strictOut); err == nil {
		t.Fatalf("expected strict decode to reject unknown fields")
	}

	// Forward-compatible decode must ignore unknown fields and populate known ones.
	var compatOut sampleStruct
	if err := decodeForwardCompat(payloadWithUnknowns, &compatOut); err != nil {
		t.Fatalf("decodeForwardCompat failed on unknown fields: %v", err)
	}
	if compatOut.Name != "alpha" || compatOut.Count != 3 || !compatOut.Inner.Flag {
		t.Fatalf("unexpected decoded struct: %+v", compatOut)
	}

	// decodeForwardCompat must still enforce UTF-8, single JSON value, and valid JSON syntax.
	invalidCases := []struct {
		name string
		raw  []byte
	}{
		{name: "invalid utf8", raw: []byte{0xff, 0xfe, '{', '}'}},
		{name: "trailing second json object", raw: []byte(`{"name":"a"}{"name":"b"}`)},
		{name: "trailing number", raw: []byte(`{"name":"a"} 123`)},
		{name: "empty input", raw: []byte("")},
		{name: "malformed json", raw: []byte(`{"name":`)},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			var out sampleStruct
			if err := decodeForwardCompat(tc.raw, &out); err == nil {
				t.Fatalf("expected decodeForwardCompat to reject %s", tc.name)
			}
		})
	}
}

func TestClientResponsesForwardCompatDecode(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()
	login := "member@example.invalid"
	salt := strings.Repeat("a", 64)
	code := identityTag(salt, login)[:16]
	permit := Permit{
		Salt:  salt,
		Code:  code,
		From:  nowMS - int64(time.Hour/time.Millisecond),
		Until: nowMS + int64(24*time.Hour/time.Millisecond),
	}
	uploadToken := strings.Repeat("1", 64)
	adminKey := strings.Repeat("2", 64)
	viewKey := viewerKey(adminKey)

	// Isolate ~/.magpie-family.json so checkSlot permit caching never touches real home.
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/check":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"salt":               permit.Salt,
				"code":               permit.Code,
				"from":               permit.From,
				"until":              permit.Until,
				"futureCheckFlag":    true,
				"futureCheckPayload": map[string]any{"version": 99},
			})
		case "/v1/redeem":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"upload":           uploadToken,
				"permit":           permit,
				"futureRedeemMeta": "v2-extra",
			})
		case "/v1/policy":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"intervalSeconds":   120,
				"uploadAllowed":     true,
				"autoUpgrade":       true,
				"futurePolicyField": "ignored-safely",
			})
		case "/v1/report":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"basis": Basis,
				"group": "Alpha",
				"now":   nowMS,
				"pools": []map[string]any{
					{
						"name": "Gemini",
						"members": []map[string]any{
							{
								"name":             "alice",
								"codes":            []string{code},
								"amount":           map[string]any{"usd": 1.25},
								"futureMemberAttr": "new-v2",
							},
						},
						"futurePoolAttr": 42,
					},
				},
				"futureReportBanner": "future-server-field",
			})
		case "/v1/admin/reports":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"reports": []map[string]any{
					{
						"basis":           Basis,
						"group":           "Alpha",
						"now":             nowMS,
						"pools":           []any{},
						"futureItemField": true,
					},
				},
				"futureAdminReportsField": "ignored",
			})
		case "/v1/admin":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"families":            []string{"Alpha"},
				"autoUpgrade":         true,
				"allowNativeRemote":   true,
				"futureAdminResponse": map[string]any{"experimental": true},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := Client{
		base:    srv.URL,
		upload:  uploadToken,
		binding: permit.binding(),
		permit:  permit,
		view:    viewKey,
		admin:   adminKey,
	}
	ctx := context.Background()

	// 1. /v1/check via Client.Check -> exchangeAt
	gotPermit, err := client.Check(ctx, login, now)
	if err != nil {
		t.Fatalf("Client.Check failed on response with unknown fields: %v", err)
	}
	if gotPermit.Code != permit.Code || gotPermit.Salt != permit.Salt {
		t.Fatalf("unexpected permit decoded: %+v", gotPermit)
	}

	// 1b. /v1/redeem via exchangeAt
	var redeemed struct {
		Upload string `json:"upload"`
		Permit Permit `json:"permit"`
	}
	if err := client.exchangeAt(ctx, srv.URL, "", "/v1/redeem", uploadToken, &redeemed); err != nil {
		t.Fatalf("exchangeAt(/v1/redeem) failed on response with unknown fields: %v", err)
	}
	if redeemed.Upload != uploadToken || redeemed.Permit.Code != permit.Code {
		t.Fatalf("unexpected redeem result: %+v", redeemed)
	}

	// 2. /v1/policy via Client.Policy -> policySlot
	gotPolicy, err := client.Policy(ctx, "magpie-plus", "1.0.0", "ok")
	if err != nil {
		t.Fatalf("Client.Policy failed on response with unknown fields: %v", err)
	}
	if gotPolicy.IntervalSeconds != 120 || !gotPolicy.UploadAllowed {
		t.Fatalf("unexpected policy decoded: %+v", gotPolicy)
	}

	// 3. /v1/report via Client.Report
	gotReport, err := client.Report(ctx)
	if err != nil {
		t.Fatalf("Client.Report failed on response with unknown fields: %v", err)
	}
	if gotReport.Group != "Alpha" || len(gotReport.Pools) != 1 || gotReport.Pools[0].Name != "Gemini" {
		t.Fatalf("unexpected report decoded: %+v", gotReport)
	}

	// 4. /v1/admin/reports via Client.Reports
	gotReports, err := client.Reports(ctx)
	if err != nil {
		t.Fatalf("Client.Reports failed on response with unknown fields: %v", err)
	}
	if len(gotReports.Reports) != 1 || gotReports.Reports[0].Group != "Alpha" {
		t.Fatalf("unexpected admin reports decoded: %+v", gotReports)
	}

	// 5. /v1/admin via Admin()
	gotAdmin, err := Admin(ctx, srv.URL, adminKey, AdminRequest{Action: "list"})
	if err != nil {
		t.Fatalf("Admin failed on response with unknown fields: %v", err)
	}
	if len(gotAdmin.Families) != 1 || gotAdmin.Families[0] != "Alpha" {
		t.Fatalf("unexpected admin result decoded: %+v", gotAdmin)
	}

	// Post-decode business boundary validations must remain enforced even with forward-compat decoding.
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/policy":
			// IntervalSeconds=1 is below minSyncSeconds.
			_ = json.NewEncoder(w).Encode(map[string]any{"intervalSeconds": 1, "future": true})
		case "/v1/report":
			// Wrong Basis must still be rejected.
			_ = json.NewEncoder(w).Encode(map[string]any{"basis": "wrong-basis", "group": "Alpha", "pools": []any{}, "future": true})
		case "/v1/admin/reports":
			// Missing reports slice must still be rejected.
			_ = json.NewEncoder(w).Encode(map[string]any{"future": true})
		}
	}))
	defer badSrv.Close()

	badClient := client
	badClient.base = badSrv.URL
	if _, err := badClient.Policy(ctx, "magpie-plus", "1.0.0", "ok"); err == nil {
		t.Fatalf("expected Client.Policy to reject out-of-range IntervalSeconds")
	}
	if _, err := badClient.Report(ctx); err == nil {
		t.Fatalf("expected Client.Report to reject wrong Basis")
	}
	if _, err := badClient.Reports(ctx); err == nil {
		t.Fatalf("expected Client.Reports to reject nil Reports")
	}
}

func TestDiskStateFilesForwardCompatRollback(t *testing.T) {
	nowMS := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC).UnixMilli()
	resetMS := nowMS + int64(24*time.Hour/time.Millisecond)
	adminKey := strings.Repeat("a", 64)
	viewHash := digest("family-view:" + adminKey)
	writerHash := digest("writer-secret")
	sha := strings.Repeat("b", 64)
	sig := strings.Repeat("c", 128)

	// 1. customers.json (NewManaged reload with N-version unknown fields)
	t.Run("customers.json", func(t *testing.T) {
		dir := t.TempDir()
		mgr, err := NewManaged(dir)
		if err != nil {
			t.Fatalf("NewManaged init failed: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/admin", strings.NewReader(`{"action":"create","name":"Alpha"}`))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+mgr.key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		rec := httptest.NewRecorder()
		mgr.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("create family failed: %d %s", rec.Code, rec.Body.String())
		}
		// Inject N-version unknown fields into persisted customers.json and reload.
		custPath := filepath.Join(dir, "customers.json")
		raw, err := os.ReadFile(custPath)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		doc["autoUpgrade"] = true
		doc["allowNativeRemote"] = true
		doc["futureDirectoryVersion"] = 99
		mutated, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(custPath, mutated, 0600); err != nil {
			t.Fatal(err)
		}
		reloaded, err := NewManaged(dir)
		if err != nil {
			t.Fatalf("NewManaged failed to load customers.json with unknown fields: %v", err)
		}
		if len(reloaded.book.Families) != 1 || reloaded.book.Families[0] != "Alpha" {
			t.Fatalf("unexpected families loaded: %+v", reloaded.book.Families)
		}
	})

	// 2. access.json (lockAccess with N-version unknown fields)
	t.Run("access.json", func(t *testing.T) {
		dir := t.TempDir()
		srv := &Server{dir: dir}
		accessJSON := `{
			"entry1": {
				"id": "id1",
				"member": "alice",
				"futureAuthField": "v2-token-meta"
			}
		}`
		if err := os.WriteFile(filepath.Join(dir, "access.json"), []byte(accessJSON), 0600); err != nil {
			t.Fatal(err)
		}
		records, unlock, err := srv.lockAccess()
		if err != nil {
			t.Fatalf("lockAccess failed on access.json with unknown fields: %v", err)
		}
		defer unlock()
		if len(records) != 1 {
			t.Fatalf("expected 1 access record, got %d", len(records))
		}
	})

	// 3. quota_refresh.json (readQuotaRefreshState)
	t.Run("quota_refresh.json", func(t *testing.T) {
		dir := t.TempDir()
		refreshJSON := `{
			"ownerLastRun": {"owner@example.invalid": 1700000000000},
			"futureRefreshMeta": {"backoff": 30}
		}`
		if err := os.WriteFile(quotaRefreshPath(dir), []byte(refreshJSON), 0600); err != nil {
			t.Fatal(err)
		}
		state, err := readQuotaRefreshState(dir)
		if err != nil {
			t.Fatalf("readQuotaRefreshState failed with unknown fields: %v", err)
		}
		if state.OwnerLastRun["owner@example.invalid"] != 1700000000000 {
			t.Fatalf("unexpected refresh state: %+v", state)
		}
	})

	// 4. quota_snapshots.json (readQuotaSnapshots)
	t.Run("quota_snapshots.json", func(t *testing.T) {
		dir := t.TempDir()
		snapsJSON := `{
			"Alpha": {
				"Gemini": {
					"family": "Alpha",
					"pool": "Gemini",
					"used": 25.5,
					"reset": 1700000000000,
					"read": 1699999000000,
					"source": "vps",
					"futureSnapField": "v2"
				}
			}
		}`
		if err := os.WriteFile(quotaSnapshotsPath(dir), []byte(snapsJSON), 0600); err != nil {
			t.Fatal(err)
		}
		store, err := readQuotaSnapshots(dir)
		if err != nil {
			t.Fatalf("readQuotaSnapshots failed with unknown fields: %v", err)
		}
		if store["Alpha"]["Gemini"].Used == nil || *store["Alpha"]["Gemini"].Used != 25.5 {
			t.Fatalf("unexpected snapshot store: %+v", store)
		}
	})

	// 5. groups.json (NewServer)
	t.Run("groups.json", func(t *testing.T) {
		dir := t.TempDir()
		groupsJSON := `[{
			"name": "Alpha",
			"viewers": ["` + viewHash + `"],
			"members": [{"name": "alice", "token": "` + writerHash + `", "futureMemberField": 1}],
			"futureGroupField": "v2"
		}]`
		srv, err := NewServer([]byte(groupsJSON), dir)
		if err != nil {
			t.Fatalf("NewServer failed on groups.json with unknown fields: %v", err)
		}
		if srv.groups["Alpha"] == nil {
			t.Fatalf("expected group Alpha to be loaded")
		}
	})

	// 6. ledger file (Server.read)
	t.Run("ledger file", func(t *testing.T) {
		dir := t.TempDir()
		srv := &Server{dir: dir}
		ledgerPath := srv.path("Alpha")
		ledgerJSON := `{
			"Gemini": {
				"current": {
					"reset": ` + jsonNumber(resetMS) + `,
					"entries": {
						"alice": {
							"pool": "Gemini",
							"reset": ` + jsonNumber(resetMS) + `,
							"at": ` + jsonNumber(nowMS) + `,
							"futureSampleField": "v2"
						}
					},
					"futureCycleField": true
				},
				"futureLedgerField": "v2"
			}
		}`
		if err := os.WriteFile(ledgerPath, []byte(ledgerJSON), 0600); err != nil {
			t.Fatal(err)
		}
		pools, err := srv.read(ledgerPath)
		if err != nil {
			t.Fatalf("srv.read failed on ledger with unknown fields: %v", err)
		}
		if pools["Gemini"] == nil || pools["Gemini"].Current.Entries["alice"].At != nowMS {
			t.Fatalf("unexpected ledger loaded: %+v", pools)
		}
	})

	// 7 & 8. policy.json and updates/<client>/*.json (Server.readPolicy)
	t.Run("policy.json and update descriptor", func(t *testing.T) {
		dir := t.TempDir()
		srv := &Server{dir: dir}
		policyJSON := `{
			"intervalSeconds": 180,
			"autoUpgrade": true,
			"selected": {"agy": "1.2.3"},
			"targets": {},
			"futurePolicyConfig": {"rolloutPct": 50}
		}`
		if err := os.WriteFile(filepath.Join(dir, "policy.json"), []byte(policyJSON), 0600); err != nil {
			t.Fatal(err)
		}
		updateDir := filepath.Join(dir, "updates", "agy")
		if err := os.MkdirAll(updateDir, 0700); err != nil {
			t.Fatal(err)
		}
		binBytes := []byte("fake-binary-content")
		if err := os.WriteFile(filepath.Join(updateDir, updateBinaryFile("1.2.3", defaultUpdatePlatform)), binBytes, 0600); err != nil {
			t.Fatal(err)
		}
		descJSON := `{
			"client": "agy",
			"version": "1.2.3",
			"platform": "` + defaultUpdatePlatform + `",
			"sha256": "` + sha + `",
			"signature": "` + sig + `",
			"size": ` + jsonNumber(int64(len(binBytes))) + `,
			"futureDescriptorField": "v2-notes"
		}`
		if err := os.WriteFile(filepath.Join(updateDir, "1.2.3.json"), []byte(descJSON), 0600); err != nil {
			t.Fatal(err)
		}
		pol, err := srv.readPolicy()
		if err != nil {
			t.Fatalf("srv.readPolicy failed with unknown fields: %v", err)
		}
		if pol.IntervalSeconds != 180 || len(pol.releasesByPlatform["agy"][defaultUpdatePlatform]) != 1 {
			t.Fatalf("unexpected policy loaded: interval=%d releases=%+v", pol.IntervalSeconds, pol.releasesByPlatform)
		}
	})

	// 9. ~/.magpie-family.json (Load)
	t.Run("local client config ~/.magpie-family.json", func(t *testing.T) {
		tmpHome := t.TempDir()
		t.Setenv("HOME", tmpHome)
		t.Setenv("USERPROFILE", tmpHome)
		cfgJSON := `{
			"server": "https://family.example.invalid",
			"view": "` + viewHash + `",
			"futureLocalSetting": true
		}`
		if err := os.WriteFile(filepath.Join(tmpHome, ".magpie-family.json"), []byte(cfgJSON), 0600); err != nil {
			t.Fatal(err)
		}
		c, err := Load()
		if err != nil {
			t.Fatalf("Load failed on ~/.magpie-family.json with unknown fields: %v", err)
		}
		if !c.CanView() || c.BaseServer() != "https://family.example.invalid" {
			t.Fatalf("unexpected loaded client: %+v", c)
		}
	})
}

func TestQuotaHistoryCorruptAndUnknownFirstLinePreservesHistory(t *testing.T) {
	resetMS := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC).UnixMilli()
	t1 := resetMS - int64(3*time.Hour/time.Millisecond)
	t2 := resetMS - int64(2*time.Hour/time.Millisecond)
	t3 := resetMS - int64(1*time.Hour/time.Millisecond)

	t.Run("recordOfficialQuota preserves history when first line has unknown fields", func(t *testing.T) {
		dir := t.TempDir()
		path := officialQuotaPath(dir, "Alpha", "Gemini")
		existing := `{"pool":"Gemini","reset":` + jsonNumber(resetMS) + `,"read":` + jsonNumber(t2) + `,"used":20,"source":"vps","futureField":"v2"}` + "\n" +
			`{"pool":"Gemini","reset":` + jsonNumber(resetMS) + `,"read":` + jsonNumber(t1) + `,"used":10,"source":"vps"}` + "\n"
		if err := os.WriteFile(path, []byte(existing), 0600); err != nil {
			t.Fatal(err)
		}
		logs := captureFamilyLogs(t, func() {
			if err := recordOfficialQuota(dir, QuotaSnapshot{
				Family: "Alpha",
				Pool:   "Gemini",
				Used:   new(30.0),
				Reset:  resetMS,
				Read:   t3,
				Source: vpsQuotaSource,
			}); err != nil {
				t.Fatalf("recordOfficialQuota failed: %v", err)
			}
		})
		if strings.TrimSpace(logs) != "" {
			t.Fatalf("expected no warning log for forward-compat unknown field, got %q", logs)
		}
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := bytes.Split(bytes.TrimRight(after, "\n"), []byte{'\n'})
		if len(lines) != 3 {
			t.Fatalf("expected 3 preserved lines, got %d:\n%s", len(lines), string(after))
		}
	})

	t.Run("recordOfficialQuota skips corrupt first line with warning and preserves subsequent valid history", func(t *testing.T) {
		dir := t.TempDir()
		path := officialQuotaPath(dir, "Alpha", "Gemini")
		existing := "{corrupt-first-line\n" +
			`{"pool":"Gemini","reset":` + jsonNumber(resetMS) + `,"read":` + jsonNumber(t2) + `,"used":20,"source":"vps"}` + "\n" +
			`{"pool":"Gemini","reset":` + jsonNumber(resetMS) + `,"read":` + jsonNumber(t1) + `,"used":10,"source":"vps"}` + "\n"
		if err := os.WriteFile(path, []byte(existing), 0600); err != nil {
			t.Fatal(err)
		}
		logs := captureFamilyLogs(t, func() {
			if err := recordOfficialQuota(dir, QuotaSnapshot{
				Family: "Alpha",
				Pool:   "Gemini",
				Used:   new(30.0),
				Reset:  resetMS,
				Read:   t3,
				Source: vpsQuotaSource,
			}); err != nil {
				t.Fatalf("recordOfficialQuota failed: %v", err)
			}
		})
		if !strings.Contains(logs, "corrupt leading line") || !strings.Contains(logs, "Alpha") {
			t.Fatalf("expected corrupt-line warning log, got %q", logs)
		}
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := bytes.Split(bytes.TrimRight(after, "\n"), []byte{'\n'})
		if len(lines) != 3 {
			t.Fatalf("expected 3 valid lines (new + 2 preserved), got %d:\n%s", len(lines), string(after))
		}
		var newest, second, third officialQuotaSample
		if err := json.Unmarshal(lines[0], &newest); err != nil || newest.Read != t3 || newest.Used != 30 {
			t.Fatalf("unexpected newest line: %+v err=%v", newest, err)
		}
		if err := json.Unmarshal(lines[1], &second); err != nil || second.Read != t2 || second.Used != 20 {
			t.Fatalf("second line was not preserved: %+v err=%v", second, err)
		}
		if err := json.Unmarshal(lines[2], &third); err != nil || third.Read != t1 || third.Used != 10 {
			t.Fatalf("third line was not preserved: %+v err=%v", third, err)
		}
	})

	t.Run("recordQuota preserves history when first line has unknown fields", func(t *testing.T) {
		dir := t.TempDir()
		srv := &Server{dir: dir}
		path := srv.quotaPath("Alpha", "alice@example.invalid", "Gemini")
		existing := `{"pool":"Gemini","reset":` + jsonNumber(resetMS) + `,"at":` + jsonNumber(t2) + `,"used":20,"futureSampleField":"v2"}` + "\n" +
			`{"pool":"Gemini","reset":` + jsonNumber(resetMS) + `,"at":` + jsonNumber(t1) + `,"used":10}` + "\n"
		if err := os.WriteFile(path, []byte(existing), 0600); err != nil {
			t.Fatal(err)
		}
		if err := srv.recordQuota("Alpha", "alice@example.invalid", sample{
			At:     t3,
			Window: Window{Pool: "Gemini", Reset: resetMS, Used: new(30.0)},
		}); err != nil {
			t.Fatalf("recordQuota failed: %v", err)
		}
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := bytes.Split(bytes.TrimRight(after, "\n"), []byte{'\n'})
		if len(lines) != 3 {
			t.Fatalf("expected 3 preserved lines, got %d:\n%s", len(lines), string(after))
		}
	})

	t.Run("recordQuota skips corrupt first line with warning without leaking member PII", func(t *testing.T) {
		dir := t.TempDir()
		srv := &Server{dir: dir}
		memberEmail := "secret-member@example.invalid"
		path := srv.quotaPath("Alpha", memberEmail, "Gemini")
		existing := "{not-json\n" +
			`{"pool":"Gemini","reset":` + jsonNumber(resetMS) + `,"at":` + jsonNumber(t2) + `,"used":20}` + "\n" +
			`{"pool":"Gemini","reset":` + jsonNumber(resetMS) + `,"at":` + jsonNumber(t1) + `,"used":10}` + "\n"
		if err := os.WriteFile(path, []byte(existing), 0600); err != nil {
			t.Fatal(err)
		}
		logs := captureFamilyLogs(t, func() {
			if err := srv.recordQuota("Alpha", memberEmail, sample{
				At:     t3,
				Window: Window{Pool: "Gemini", Reset: resetMS, Used: new(30.0)},
			}); err != nil {
				t.Fatalf("recordQuota failed: %v", err)
			}
		})
		if !strings.Contains(logs, "corrupt leading line") || !strings.Contains(logs, "Alpha") {
			t.Fatalf("expected corrupt-line warning log, got %q", logs)
		}
		if strings.Contains(logs, memberEmail) {
			t.Fatalf("warning log must not contain plaintext member email PII: %q", logs)
		}
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := bytes.Split(bytes.TrimRight(after, "\n"), []byte{'\n'})
		if len(lines) != 3 {
			t.Fatalf("expected 3 valid lines (new + 2 preserved), got %d:\n%s", len(lines), string(after))
		}
		var newest, second, third sample
		if err := json.Unmarshal(lines[0], &newest); err != nil || newest.At != t3 {
			t.Fatalf("unexpected newest sample: %+v err=%v", newest, err)
		}
		if err := json.Unmarshal(lines[1], &second); err != nil || second.At != t2 {
			t.Fatalf("second sample was not preserved: %+v err=%v", second, err)
		}
		if err := json.Unmarshal(lines[2], &third); err != nil || third.At != t1 {
			t.Fatalf("third sample was not preserved: %+v err=%v", third, err)
		}
	})
}

func TestInboundRequestsStillRejectUnknownFields(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManaged(dir)
	if err != nil {
		t.Fatalf("NewManaged failed: %v", err)
	}
	adminKey := mgr.key

	// Create a family and invite a member so we have valid auth tokens for /v1/usage and /v1/policy.
	adminReq := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/admin", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+adminKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		rec := httptest.NewRecorder()
		mgr.ServeHTTP(rec, req)
		return rec
	}
	createRec := adminReq(`{"action":"create","name":"Alpha"}`)
	if createRec.Code != http.StatusOK {
		t.Fatalf("create family failed: %d %s", createRec.Code, createRec.Body.String())
	}
	var createRes AdminResult
	if err := json.Unmarshal(createRec.Body.Bytes(), &createRes); err != nil {
		t.Fatalf("decode create result: %v", err)
	}
	addBody, _ := json.Marshal(AdminRequest{
		Action:   "add",
		Revision: createRes.Revision,
		Email:    "alice@example.invalid",
		Source:   "闲鱼",
		Intent:   "待跟进",
		Term:     Term{Start: "2026-12-01", End: "2027-01-01", Product: "AGY 家庭组"},
		Family:   new("Alpha"),
	})
	addRec := adminReq(string(addBody))
	if addRec.Code != http.StatusOK {
		t.Fatalf("add member failed: %d %s", addRec.Code, addRec.Body.String())
	}
	var addRes AdminResult
	if err := json.Unmarshal(addRec.Body.Bytes(), &addRes); err != nil || len(addRes.Customers) != 1 {
		t.Fatalf("decode add result: %+v err=%v", addRes, err)
	}
	invBody, _ := json.Marshal(AdminRequest{
		Action:   "invite",
		Revision: addRes.Revision,
		Email:    "alice@example.invalid",
	})
	invRec := adminReq(string(invBody))
	if invRec.Code != http.StatusOK {
		t.Fatalf("invite failed: %d %s", invRec.Code, invRec.Body.String())
	}
	var invRes AdminResult
	if err := json.Unmarshal(invRec.Body.Bytes(), &invRes); err != nil || invRes.Invite == "" {
		t.Fatalf("unexpected invite result: %+v err=%v", invRes, err)
	}
	redeemReq := httptest.NewRequest(http.MethodPost, "/v1/redeem", nil)
	redeemReq.RemoteAddr = "127.0.0.1:12345"
	redeemReq.Header.Set("Authorization", "Bearer "+identityTag(invRes.Invite[:64], "alice@example.invalid"))
	redeemRec := httptest.NewRecorder()
	mgr.ServeHTTP(redeemRec, redeemReq)
	if redeemRec.Code != http.StatusOK {
		t.Fatalf("redeem failed: %d %s", redeemRec.Code, redeemRec.Body.String())
	}
	var redeemed struct {
		Upload string `json:"upload"`
	}
	if err := json.Unmarshal(redeemRec.Body.Bytes(), &redeemed); err != nil || redeemed.Upload == "" {
		t.Fatalf("unexpected redeem body: %s err=%v", redeemRec.Body.String(), err)
	}

	// 1. B-class: /v1/admin with unknown field -> 400
	if rec := adminReq(`{"action":"list","unknownField":true}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 for /v1/admin with unknown field, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 2. B-class: /v1/policy with unknown field -> 400
	polReq := httptest.NewRequest(http.MethodPost, "/v1/policy", strings.NewReader(`{"client":"magpie-plus","version":"1.0.0","state":"ok","unknownField":1}`))
	polReq.RemoteAddr = "127.0.0.1:12345"
	polReq.Header.Set("Authorization", "Bearer "+redeemed.Upload)
	polRec := httptest.NewRecorder()
	mgr.ServeHTTP(polRec, polReq)
	if polRec.Code != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 for /v1/policy with unknown field, got %d (%s)", polRec.Code, polRec.Body.String())
	}

	// 3. B-class: /v1/usage with unknown field -> 400
	usageReq := httptest.NewRequest(http.MethodPost, "/v1/usage", strings.NewReader(`{"basis":"`+Basis+`","windows":[],"unknownField":"x"}`))
	usageReq.RemoteAddr = "127.0.0.1:12345"
	usageReq.Header.Set("Authorization", "Bearer "+redeemed.Upload)
	usageRec := httptest.NewRecorder()
	mgr.ServeHTTP(usageRec, usageReq)
	if usageRec.Code != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 for /v1/usage with unknown field, got %d (%s)", usageRec.Code, usageRec.Body.String())
	}

	// 4. B-class: /v1/agent/families with unknown field -> 400
	agentReq := httptest.NewRequest(http.MethodPost, "/v1/agent/families", strings.NewReader(`{"name":"Beta","unknownField":true}`))
	agentReq.RemoteAddr = "127.0.0.1:12345"
	agentReq.Header.Set("Authorization", "Bearer "+adminKey)
	agentReq.Header.Set("Content-Type", "application/json")
	agentRec := httptest.NewRecorder()
	mgr.ServeHTTP(agentRec, agentReq)
	if agentRec.Code != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 for /v1/agent/families with unknown field, got %d (%s)", agentRec.Code, agentRec.Body.String())
	}
}

func jsonNumber(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
