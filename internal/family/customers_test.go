package family

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/testenv"
)

func TestFamilyMemberEndpoint(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)
	manager, err := NewManaged(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	private := httptest.NewServer(manager)
	defer private.Close()
	makeCert := func() tls.Certificate {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		leaf := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
			IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		cert, err := x509.CreateCertificate(rand.Reader, leaf, leaf, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		return tls.Certificate{Certificate: [][]byte{cert}, PrivateKey: key}
	}
	identity := makeCert()
	public := httptest.NewUnstartedServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/v1/redeem" && req.URL.Path != "/v1/check" && req.URL.Path != "/v1/usage" {
			t.Error("private request reached member endpoint")
			rw.WriteHeader(403)
			return
		}
		manager.ServeHTTP(rw, req)
	}))
	public.TLS = &tls.Config{Certificates: []tls.Certificate{identity}}
	public.StartTLS()
	defer public.Close()
	const login = "member@example.invalid"
	pin := base64.RawURLEncoding.EncodeToString(identity.Certificate[0])
	owner := Client{base: private.URL, admin: manager.key, view: viewerKey(manager.key), memberURL: public.URL, memberCert: pin}
	if err := owner.save(filepath.Join(home, ".magpie-family.json")); err != nil {
		t.Fatal(err)
	}
	call := func(input AdminRequest) AdminResult {
		result, err := Admin(t.Context(), "", "", input)
		if err != nil {
			t.Fatal(input.Action, err)
		}
		return result
	}
	call(AdminRequest{Action: "create", Name: "home"})
	call(AdminRequest{Action: "add", Revision: 1, Email: login, Source: "微信", Intent: "待跟进", Term: Term{Start: "2026-12-01", End: "2027-01-01", Fen: 9900}})
	invite := AdminRequest{Action: "invite", Revision: 2, Email: login}
	address, code, _ := strings.Cut(call(invite).Invite, "#")
	if address != public.URL || !strings.HasSuffix(code, "."+pin) || strings.Contains(code, manager.key) {
		t.Fatal("unsafe member endpoint")
	}
	if err := Join(t.Context(), address, code, login); err != nil {
		t.Fatal(err)
	}
	if err := StopUploads(); err != nil {
		t.Fatal(err)
	}
	restored, err := Load()
	if err != nil || restored != owner {
		t.Fatal("private settings changed after owner enrollment")
	}
	address, code, _ = strings.Cut(call(invite).Invite, "#")
	testenv.SetHome(t, t.TempDir())
	secret, _, _ := strings.Cut(code, ".")
	wrong := base64.RawURLEncoding.EncodeToString(makeCert().Certificate[0])
	for _, bad := range []string{secret, secret + "." + wrong, secret + ".malformed"} {
		if Join(t.Context(), address, bad, login) == nil {
			t.Fatal("wrong certificate accepted")
		}
	}
	if Join(t.Context(), private.URL, code, login) == nil || Join(t.Context(), address, code, "other@example.invalid") == nil {
		t.Fatal("wrong endpoint or login accepted")
	}
	if err := Join(t.Context(), address, code, login); err != nil {
		t.Fatal(err)
	}
	member, err := Load()
	if err != nil || member.CanView() || member.CanAdmin() || !member.CanUpload() || member.cert != pin {
		t.Fatal("member access or trust not preserved")
	}
	if _, err := member.Check(t.Context(), login, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := member.Upload(t.Context(), NewSnapshot(time.Now())); err != nil {
		t.Fatal(err)
	}
	if Join(t.Context(), address, code, login) == nil {
		t.Fatal("invitation replay accepted")
	}
}

func TestFamilyEmptyManagedReport(t *testing.T) {
	manager, err := NewManaged(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(manager)
	defer server.Close()
	client := Client{base: server.URL, view: viewerKey(manager.key)}
	for _, name := range []string{"", "home"} {
		if name != "" {
			if _, err := manager.handle(AdminRequest{Action: "create", Name: name}); err != nil {
				t.Fatal(err)
			}
		}
		report, err := client.Report(t.Context())
		if err != nil || report.Group != name || report.Pools == nil || len(report.Pools) != 0 {
			t.Fatalf("empty group %q should show setup, got %v", name, err)
		}
		for _, value := range []string{"", manager.key, randomKey()} {
			if _, err := (Client{base: server.URL, view: value}).Report(t.Context()); err == nil {
				t.Fatal("report opened with wrong credentials")
			}
		}
		for _, bad := range []string{"method", "query", "origin", "duplicate", "path"} {
			req := httptest.NewRequest(http.MethodGet, "/v1/report", nil)
			req.Header.Set("Authorization", "Bearer "+client.view)
			switch bad {
			case "method":
				req.Method = http.MethodPost
			case "query":
				req.URL.RawQuery = "admin=1"
			case "origin":
				req.Header.Set("Origin", "https://foreign.invalid")
			case "duplicate":
				req.Header.Add("Authorization", "Bearer "+client.view)
			case "path":
				req.URL.Path = "/v1/admin"
			}
			rw := httptest.NewRecorder()
			manager.ServeHTTP(rw, req)
			if rw.Code != http.StatusForbidden {
				t.Fatalf("%s accepted", bad)
			}
		}
	}
}

func TestFamilyDesk(t *testing.T) {
	testenv.SetHome(t, t.TempDir())
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(manager)
	defer server.Close()
	call := func(input AdminRequest, success bool) AdminResult {
		t.Helper()
		result, err := Admin(t.Context(), "", "", input)
		if success != (err == nil) {
			t.Fatalf("unexpected %s result %v", input.Action, err)
		}
		return result
	}
	list := AdminRequest{Action: "list"}
	call(list, false)
	if _, err := Admin(t.Context(), server.URL, viewerKey(manager.key), list); err == nil {
		t.Fatal("viewer managed customers")
	}
	if _, err := Admin(t.Context(), server.URL, manager.key, list); err != nil {
		t.Fatal(err)
	}
	call(AdminRequest{Action: "create", Name: "home"}, true)
	input := AdminRequest{Action: "add", Revision: 1, Email: "Member@Example.invalid", Source: "微信", Intent: "待跟进", Term: Term{Start: "2026-12-01", End: "2027-01-01", Fen: 9988}}
	call(input, true)
	input.Revision = 2
	input.Email = strings.ToLower(input.Email)
	call(input, false)
	input.Action = "renew"
	call(input, false)
	input.Term = Term{Start: "2027-01-01", End: "2027-02-01", Fen: 5600}
	call(input, true)
	input.Action = "edit"
	call(input, false)
	input.Revision = 3
	input.Source = "闲鱼"
	input.Note = "仅管理员可见"
	call(input, true)
	restored, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	result, err := restored.handle(list)
	if err != nil || len(result.Customers) != 1 || len(result.Customers[0].Terms) != 2 || result.Customers[0].Terms[0].Fen != 9988 || result.Customers[0].Source != "闲鱼" {
		t.Fatal("order history or edits lost")
	}
	input.Action = "invite"
	input.Revision = 4
	code := strings.TrimPrefix(call(input, true).Invite, server.URL+"#")
	if Join(t.Context(), server.URL, code, "private@example.invalid") == nil {
		t.Fatal("wrong account")
	}
	if err := Join(t.Context(), server.URL, code, input.Email); err != nil {
		t.Fatal(err)
	}
	client, err := Load()
	if err != nil || !client.CanView() || !client.CanUpload() {
		t.Fatal("combined roles lost")
	}
	if result := call(list, true); result.Access[input.Email] != "active" || result.Until[input.Email] <= time.Now().UnixMilli() {
		t.Fatal("missing granted status")
	}
	input.Action = "revoke"
	call(input, true)
	if _, err := client.Check(t.Context(), input.Email, time.Now()); err == nil {
		t.Fatal("revocation ignored")
	}
	if err := StopUploads(); err != nil {
		t.Fatal(err)
	}
	call(list, true)
}

func TestFamilyAdminLedgerExcludesUsage(t *testing.T) {
	manager, err := NewManaged(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.handle(AdminRequest{Action: "create", Name: "home"}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.handle(AdminRequest{
		Action: "add", Revision: manager.book.Revision, Email: "member@example.invalid",
		Source: "web", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01"},
	}); err != nil {
		t.Fatal(err)
	}
	stored, err := os.ReadFile(filepath.Join(manager.dir, "customers.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"usage"`, `"reported"`, `"incomplete"`} {
		if strings.Contains(string(stored), field) {
			t.Fatalf("ledger storage contains %s: %s", field, stored)
		}
	}
	result, err := manager.handle(AdminRequest{Action: "list"})
	if err != nil {
		t.Fatal(err)
	}
	extended, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := json.Marshal(result.legacy())
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range [][]byte{extended, legacy} {
		for _, field := range []string{`"usage"`, `"reported"`, `"incomplete"`} {
			if strings.Contains(string(body), field) {
				t.Fatalf("ledger response contains %s: %s", field, body)
			}
		}
	}
}

func TestAdminMultiDeviceAuditAggregation(t *testing.T) {
	manager, err := NewManaged(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()

	group := "Home"
	email := "multi@example.invalid"
	if _, err := manager.handle(AdminRequest{Action: "create", Name: group}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.handle(AdminRequest{
		Action: "add", Revision: manager.book.Revision, Email: email,
		Source: "web", Intent: "active", Family: &group,
		Term: Term{Start: "2026-12-01", End: "2027-01-01"},
	}); err != nil {
		t.Fatal(err)
	}
	manager.service.Now = func() time.Time { return now }

	records, unlock, err := manager.service.lockAccess()
	if err != nil {
		t.Fatal(err)
	}
	id := manager.book.Customers[0].person().id(group)
	permit := Permit{
		Salt:  strings.Repeat("a", 64),
		Code:  strings.Repeat("b", 16),
		From:  now.Add(-time.Hour).UnixMilli(),
		Until: now.Add(24 * time.Hour).UnixMilli(),
	}
	records[id] = authorization{
		Devices: []deviceAccess{
			{
				DeviceID: "dev-1", Label: "Desk", Upload: "u1", Permit: permit,
				Client: "agy", Version: "0.4.20", State: "sent", LastSeen: now.UnixMilli(),
				Audit: []string{"proxy-env:HTTPS_PROXY", "custom-ca:SSL_CERT_FILE"},
			},
			{
				DeviceID: "dev-2", Label: "Laptop", Upload: "u2", Permit: permit,
				Client: "agy", Version: "0.4.20", State: "proxy-env-blocked", LastSeen: now.UnixMilli(),
				Audit: []string{"proxy-env:HTTPS_PROXY", "endpoint-override:CODE_ASSIST_ENDPOINT"},
			},
			{
				DeviceID: "dev-revoked", Label: "Old", Upload: "u3", Permit: permit, Revoked: true,
				Client: "agy", Version: "0.4.20", State: "proxy-env-blocked", LastSeen: now.UnixMilli(),
				Audit: []string{"hosts-hijack:googleapis.com=loopback"},
			},
		},
	}
	if err := manager.service.storeAccess(records); err != nil {
		unlock()
		t.Fatal(err)
	}
	unlock()

	result, err := manager.handle(AdminRequest{Action: "list"})
	if err != nil {
		t.Fatal(err)
	}
	wantAgg := []string{
		"endpoint-override:CODE_ASSIST_ENDPOINT",
		"custom-ca:SSL_CERT_FILE",
		"proxy-env:HTTPS_PROXY",
	}
	if !slices.Equal(result.Clients[email].Audit, wantAgg) {
		t.Fatalf("Clients[%s].Audit = %v, want %v", email, result.Clients[email].Audit, wantAgg)
	}
	devs := result.Devices[email]
	if len(devs) != 2 {
		t.Fatalf("expected 2 non-revoked devices, got %d", len(devs))
	}
	if !slices.Equal(devs[0].Audit, []string{"proxy-env:HTTPS_PROXY", "custom-ca:SSL_CERT_FILE"}) {
		t.Fatalf("dev-1 audit = %v", devs[0].Audit)
	}
	if devs[1].ClientState != "proxy-env-blocked" || !slices.Equal(devs[1].Audit, []string{"proxy-env:HTTPS_PROXY", "endpoint-override:CODE_ASSIST_ENDPOINT"}) {
		t.Fatalf("dev-2 state/audit = %q %v", devs[1].ClientState, devs[1].Audit)
	}
}

func TestAdminReportsNonAuditPopulatesJoinContextAndMatchesAuditEstimate(t *testing.T) {
	manager, err := NewManaged(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	adminCall := func(req AdminRequest) AdminResult {
		t.Helper()
		if req.Action != "list" {
			req.Revision = manager.book.Revision
		}
		res, err := manager.handle(req)
		if err != nil {
			t.Fatalf("admin %s failed: %v", req.Action, err)
		}
		return res
	}

	const groupName = "NonAudit-Join"
	ownerEmail := "owner@example.invalid"
	lateEmail := "late@example.invalid"
	adminCall(AdminRequest{Action: "create", Name: groupName, OwnerEmail: &ownerEmail})
	term := Term{Start: "2026-12-01", End: "2027-01-01", Fen: 20000, Product: "20x-Ultra"}
	fam := groupName
	for _, m := range []struct{ email, alias string }{
		{ownerEmail, "Owner"},
		{lateEmail, "Late"},
	} {
		alias := m.alias
		adminCall(AdminRequest{
			Action: "add",
			Email:  m.email,
			Source: "self",
			Intent: "active",
			Family: &fam,
			Alias:  &alias,
			Term:   term,
		})
	}

	srv := httptest.NewServer(manager)
	defer srv.Close()

	cycleStart := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cycleReset := cycleStart.Add(Week)
	joinAt := cycleStart.Add(36 * time.Hour)
	clock := cycleStart.Add(10 * time.Minute)
	manager.service.Now = func() time.Time { return clock }

	redeem := func(email string) redemption {
		t.Helper()
		inv := adminCall(AdminRequest{Action: "invite", Email: email, History: true}).Invite
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/redeem", nil)
		req.Header.Set("Authorization", "Bearer "+identityTag(inv[:64], email))
		req.Header.Set("X-Magpie-Family-History", "allow")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out redemption
		if res.StatusCode != http.StatusOK || json.NewDecoder(res.Body).Decode(&out) != nil {
			t.Fatalf("redeem %s failed: status=%d", email, res.StatusCode)
		}
		return out
	}

	upload := func(token string, snap Snapshot) {
		t.Helper()
		raw, _ := json.Marshal(snap)
		req := httptest.NewRequest(http.MethodPost, "/v1/usage", strings.NewReader(string(raw)))
		req.RemoteAddr = "127.0.0.1:50002"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("upload failed: status=%d body=%s", rec.Code, rec.Body.String())
		}
	}

	ownerCred := redeem(ownerEmail)
	for step := 1; step <= 6; step++ {
		clock = cycleStart.Add(time.Duration(step*4) * time.Hour)
		usd := float64(step) * 40.0
		used := float64(step) * 2.0 // $2,000 steady baseline
		s := weekly(clock, cycleReset, used, usd)
		s.Windows[0].Codes = []string{ownerCred.Permit.Code}
		upload(ownerCred.Upload, s)
	}

	// Late member joins mid-cycle and uploads pre-join 30m buckets ($320 pre-join + $20 post-join)
	// with a slightly lagged quota read so Check A is skipped and Check B via pool.memberJoinAt is exercised.
	clock = joinAt
	lateCred := redeem(lateEmail)
	clock = joinAt.Add(20 * time.Minute)
	usedNow := 12.5
	readAt := joinAt.Add(10 * time.Minute)
	lateSnap := Snapshot{
		Basis: Basis,
		At:    clock.UnixMilli(),
		Windows: []Window{{
			Pool:  "Gemini",
			Codes: []string{lateCred.Permit.Code},
			Read:  readAt.UnixMilli(),
			Reset: cycleReset.UnixMilli(),
			Used:  &usedNow,
			Last:  clock.UnixMilli(),
			Buckets: []UsageBucket{
				{At: cycleStart.Add(2 * time.Hour).Unix(), Input: 200, Output: 120},
				{At: joinAt.Unix(), Input: 15, Output: 5},
			},
			Amount: Amount{Input: 215, Output: 125},
		}},
	}
	upload(lateCred.Upload, lateSnap)

	fetchReports := func(withAudit bool) AdminReports {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/admin/reports", nil)
		req.RemoteAddr = "127.0.0.1:41001"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		if withAudit {
			req.Header.Set("Accept", auditMediaType)
		}
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("/v1/admin/reports (withAudit=%v) failed: %d %s", withAudit, rec.Code, rec.Body.String())
		}
		var out AdminReports
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode admin reports: %v", err)
		}
		return out
	}

	nonAudit := fetchReports(false)
	withAudit := fetchReports(true)
	if len(nonAudit.Reports) != 1 || len(nonAudit.Reports[0].Pools) != 1 {
		t.Fatalf("unexpected non-audit reports: %+v", nonAudit)
	}
	if len(withAudit.Reports) != 1 || len(withAudit.Reports[0].Pools) != 1 {
		t.Fatalf("unexpected audit reports: %+v", withAudit)
	}

	nonAuditPool := nonAudit.Reports[0].Pools[0]
	auditPool := withAudit.Reports[0].Pools[0]
	if nonAuditPool.Audit != nil {
		t.Fatalf("expected nil Audit in non-audit response, got %+v", nonAuditPool.Audit)
	}
	if nonAuditPool.Estimate != auditPool.Estimate {
		t.Fatalf("non-audit Estimate=%.2f != audit Estimate=%.2f", nonAuditPool.Estimate, auditPool.Estimate)
	}
	if nonAuditPool.EstimateBias != EstimateBiasHigh || nonAuditPool.EstimateBias != auditPool.EstimateBias {
		t.Fatalf("expected non-audit EstimateBias=%q matching audit=%q, got nonAudit=%q (note=%q) auditNote=%q",
			EstimateBiasHigh, auditPool.EstimateBias, nonAuditPool.EstimateBias, nonAuditPool.EstimateNote, auditPool.EstimateNote)
	}
	if !strings.Contains(nonAuditPool.EstimateNote, "旧账") {
		t.Fatalf("expected non-audit EstimateNote to report pre-join old spend via memberJoinAt Check B, got %q (auditNote=%q)",
			nonAuditPool.EstimateNote, auditPool.EstimateNote)
	}
}

func TestQuotaSnapshotPropagatesRecordOfficialQuotaError(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var logs []string
	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:   "/bin/true",
		HomesDir: t.TempDir(),
		Logf: func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		},
	}, nil)
	manager.SetVPSRefresher(refresher)

	const fam = "Fam-SnapErr"
	if _, err := manager.handle(AdminRequest{Action: "create", Name: fam, Revision: manager.book.Revision}); err != nil {
		t.Fatal(err)
	}
	// Replace the official quota history file path with a directory to force recordOfficialQuota failure.
	badPath := officialQuotaPath(dir, fam, "Gemini")
	if err := os.Mkdir(badPath, 0700); err != nil {
		t.Fatal(err)
	}

	resetMS := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC).UnixMilli()
	_, err = manager.handle(AdminRequest{
		Action: "quota-snapshot",
		QuotaSnapshots: []QuotaSnapshot{{
			Family: fam,
			Pool:   "Gemini",
			Used:   new(18.5),
			Reset:  resetMS,
			Read:   resetMS - int64(time.Hour/time.Millisecond),
			Source: vpsQuotaSource,
		}},
	})
	if err == nil {
		t.Fatalf("expected quota-snapshot to return error when recordOfficialQuota fails")
	}
	mu.Lock()
	joined := strings.Join(logs, "\n")
	mu.Unlock()
	if !strings.Contains(joined, fam) || !strings.Contains(joined, "Gemini") {
		t.Fatalf("expected warning log containing family and pool name, got %q", joined)
	}
}

func TestOnVPSRefreshDoneLogsErrorsWithoutBlockingOtherPools(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var logs []string
	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:   "/bin/true",
		HomesDir: t.TempDir(),
		Logf: func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		},
	}, nil)
	manager.SetVPSRefresher(refresher)

	const fam = "Fam-DoneErr"
	if _, err := manager.handle(AdminRequest{Action: "create", Name: fam, Revision: manager.book.Revision}); err != nil {
		t.Fatal(err)
	}

	// Block quota_snapshots.json, quota_refresh.json, and Gemini official history with directories,
	// while leaving "Claude & GPT" official history writable.
	for _, p := range []string{
		quotaSnapshotsPath(dir),
		quotaRefreshPath(dir),
		officialQuotaPath(dir, fam, "Gemini"),
	} {
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
	}

	resetMS := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC).UnixMilli()
	readMS := resetMS - int64(time.Hour/time.Millisecond)
	manager.onVPSRefreshDone(fam, []QuotaSnapshot{
		{Family: fam, Pool: "Gemini", Used: new(20.0), Reset: resetMS, Read: readMS, Source: vpsQuotaSource},
		{Family: fam, Pool: "Claude & GPT", Used: new(35.0), Reset: resetMS, Read: readMS, Source: vpsQuotaSource},
	}, FamilyRefreshStatus{Mode: "live-agy", Source: vpsQuotaSource})

	// Claude & GPT official history must still be persisted despite Gemini and snapshot/state failures.
	claudeRaw, err := os.ReadFile(officialQuotaPath(dir, fam, "Claude & GPT"))
	if err != nil || len(claudeRaw) == 0 {
		t.Fatalf("expected Claude & GPT official quota history to persist, err=%v len=%d", err, len(claudeRaw))
	}

	mu.Lock()
	joined := strings.Join(logs, "\n")
	mu.Unlock()
	for _, want := range []string{
		"read quota snapshots",
		"record official quota history for " + fam + "/Gemini",
		"read quota refresh state",
		"persist vps refresh completion",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected log containing %q, got:\n%s", want, joined)
		}
	}
}

func TestPostCommitCleanupLogsFailuresWithoutFailingCommittedAction(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var logs []string
	refresher := NewVPSRefresher(VPSRefresherConfig{
		AgyBin:   "/bin/true",
		HomesDir: t.TempDir(),
		Logf: func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		},
	}, nil)
	manager.SetVPSRefresher(refresher)

	// Create two families so we can delete one via admin handle and another via agent API.
	for _, fam := range []string{"Fam-Del-Admin", "Fam-Del-Agent"} {
		if _, err := manager.handle(AdminRequest{Action: "create", Name: fam, Revision: manager.book.Revision}); err != nil {
			t.Fatal(err)
		}
	}

	// Make quota_snapshots.json, quota_refresh.json, and non-empty official quota dirs fail cleanup.
	for _, p := range []string{quotaSnapshotsPath(dir), quotaRefreshPath(dir)} {
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, fam := range []string{"Fam-Del-Admin", "Fam-Del-Agent"} {
		d := officialQuotaPath(dir, fam, "Gemini")
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "keep"), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	// 1) Admin delete family succeeds (customers.json committed) while logging cleanup warnings.
	if _, err := manager.handle(AdminRequest{Action: "delete-family", Name: "Fam-Del-Admin", Revision: manager.book.Revision}); err != nil {
		t.Fatalf("expected admin delete-family to succeed after commit, got %v", err)
	}

	// 2) Agent API delete family succeeds (HTTP 200) while logging cleanup warnings.
	req := httptest.NewRequest(http.MethodDelete, "/v1/agent/families/Fam-Del-Agent", bytes.NewReader([]byte(`{}`)))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+manager.key)
	rw := httptest.NewRecorder()
	manager.handleAgentDeleteFamily(rw, req, "Fam-Del-Agent")
	if rw.Code != http.StatusOK {
		t.Fatalf("expected agent delete family HTTP 200 after commit, got %d: %s", rw.Code, rw.Body.String())
	}

	mu.Lock()
	joined := strings.Join(logs, "\n")
	mu.Unlock()
	for _, want := range []string{
		"post-commit readQuotaSnapshots for deleted family Fam-Del-Admin",
		"post-commit removeOfficialQuotaFiles for deleted family Fam-Del-Admin",
		"post-commit readQuotaRefreshState for deleted family Fam-Del-Admin",
		"agent delete family readQuotaSnapshots for family Fam-Del-Agent",
		"agent delete family removeOfficialQuotaFiles for family Fam-Del-Agent",
		"agent delete family readQuotaRefreshState for family Fam-Del-Agent",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected cleanup warning log %q, got:\n%s", want, joined)
		}
	}
}
