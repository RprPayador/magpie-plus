package family

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestManagedMemberPolicy(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, token string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var data []byte
		if body != nil {
			data, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(data))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		out := httptest.NewRecorder()
		manager.ServeHTTP(out, req)
		return out
	}
	var admin AdminResult
	change := func(input AdminRequest) {
		t.Helper()
		input.Revision = admin.Revision
		out := request("POST", "/v1/admin", manager.key, input)
		if out.Code != 200 || decode(out.Body.Bytes(), &admin) != nil {
			t.Fatalf("%s returned %d", input.Action, out.Code)
		}
	}
	change(AdminRequest{Action: "list"})
	if admin.Policy.IntervalSeconds != 300 || !admin.Policy.AutoUpgrade {
		t.Fatalf("policy defaults: %+v", admin.Policy)
	}
	const alice = "alice@example.invalid"
	const bob = "bob@example.invalid"
	term := Term{Start: "2026-12-01", End: "2027-01-01", Product: "AGY 家庭组"}
	for _, person := range []struct {
		Group, Email, Client string
		ViewOnly             bool
	}{{"Home", alice, "agy", false}, {"Away", bob, "magpie", true}} {
		change(AdminRequest{Action: "create", Name: person.Group})
		change(AdminRequest{Action: "add", Email: person.Email, Source: "闲鱼", Intent: "待跟进",
			Term: term, Family: &person.Group, ViewOnly: &person.ViewOnly})
		program := []byte(person.Client + " executable fixture")
		release := updateRelease{Client: person.Client, Version: "0.4.5",
			Size: int64(len(program)), SHA256: digest(string(program)), Signature: strings.Repeat("b", 128)}
		raw, _ := json.Marshal(release)
		folder := filepath.Join(dir, "updates", person.Client)
		if os.MkdirAll(folder, 0700) != nil || os.WriteFile(filepath.Join(folder, "0.4.5.exe"), program, 0600) != nil ||
			os.WriteFile(filepath.Join(folder, "0.4.5.json"), raw, 0600) != nil {
			t.Fatal("write release fixture")
		}
	}
	enroll := func(email string) string {
		t.Helper()
		change(AdminRequest{Action: "invite", Email: email, History: true})
		secret := admin.Invite[:64]
		req := httptest.NewRequest("POST", "/v1/redeem", nil)
		req.Header.Set("Authorization", "Bearer "+identityTag(secret, email))
		req.Header.Set("X-Magpie-Family-History", "allow")
		out := httptest.NewRecorder()
		manager.ServeHTTP(out, req)
		var result redemption
		if out.Code != 200 || decode(out.Body.Bytes(), &result) != nil {
			t.Fatalf("redeem returned %d", out.Code)
		}
		if (result.Permit.HistoryFrom > 0) != (email == alice) {
			t.Fatal("backfill did not respect upload policy")
		}
		return result.Upload
	}
	aliceKey, bobKey := enroll(alice), enroll(bob)
	poll := func(key, client, version string) clientPolicy {
		t.Helper()
		out := request("POST", "/v1/policy", key, clientHello{Client: client, Version: version, State: "waiting"})
		var policy clientPolicy
		if out.Code != 200 || decode(out.Body.Bytes(), &policy) != nil {
			t.Fatalf("poll returned %d", out.Code)
		}
		if bytes.Contains(out.Body.Bytes(), []byte("@example.invalid")) || bytes.Contains(out.Body.Bytes(), []byte("Away")) {
			t.Fatal("policy leaked the customer ledger")
		}
		return policy
	}
	for _, person := range []struct {
		Key, Client string
		Upload      bool
	}{{aliceKey, "agy", true}, {bobKey, "magpie", false}} {
		policy := poll(person.Key, person.Client, "0.4.4")
		if policy.IntervalSeconds != 300 || policy.UploadAllowed != person.Upload ||
			policy.Update == nil || policy.Update.Client != person.Client || policy.Update.Version != "0.4.5" {
			t.Fatalf("wrong initial policy %s: %+v", person.Client, policy)
		}
		out := request("GET", "/v1/update", person.Key, nil)
		if out.Code != 200 || out.Body.String() != person.Client+" executable fixture" {
			t.Fatalf("wrong download for %s: %d", person.Client, out.Code)
		}
	}
	if out := request("POST", "/v1/usage", bobKey, NewSnapshot(time.Now())); out.Code != 403 {
		t.Fatal("exempt member reached upload")
	}
	if out := request("POST", "/v1/policy", aliceKey, map[string]string{"client": "agy", "version": "0.4.4", "state": "private contents"}); out.Code != 400 {
		t.Fatal("heartbeats accepted arbitrary user data")
	}
	auto := false
	change(AdminRequest{Action: "policy", IntervalSeconds: 120, AutoUpgrade: &auto})
	if got := poll(aliceKey, "agy", "0.4.4"); got.IntervalSeconds != 120 || got.Update != nil {
		t.Fatalf("administrator changes not applied: %+v", got)
	}
	change(AdminRequest{Action: "upgrade", Email: alice, Client: "agy", Version: "0.4.5"})
	if !admin.Clients[alice].UpgradePending || !admin.Clients[alice].ManualTarget || admin.Clients[alice].Version != "0.4.4" {
		t.Fatalf("admin did not see queued upgrade: %+v", admin.Clients[alice])
	}
	if poll(aliceKey, "agy", "0.4.4").Update == nil || poll(bobKey, "magpie", "0.4.4").Update != nil {
		t.Fatal("manual upgrade was not scoped to the chosen member")
	}
	if poll(aliceKey, "agy", "0.4.5").Update != nil {
		t.Fatal("installed release was offered again")
	}
	change(AdminRequest{Action: "list"})
	if entry := admin.Clients[alice]; entry.Version != "0.4.5" || entry.UpgradePending || entry.LastSeen <= 0 {
		t.Fatalf("upgrade result not visible: %+v", entry)
	}
	change(AdminRequest{Action: "revoke", Email: alice})
	if out := request("GET", "/v1/update", aliceKey, nil); out.Code != 401 {
		t.Fatal("revoked member could still download")
	}
}

func TestPolicyAcceptsStructuredQuotaDiagnosticStates(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, token string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var data []byte
		if body != nil {
			data, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(data))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		out := httptest.NewRecorder()
		manager.ServeHTTP(out, req)
		return out
	}
	var admin AdminResult
	change := func(input AdminRequest) {
		t.Helper()
		input.Revision = admin.Revision
		out := request("POST", "/v1/admin", manager.key, input)
		if out.Code != 200 || decode(out.Body.Bytes(), &admin) != nil {
			t.Fatalf("%s returned %d", input.Action, out.Code)
		}
	}
	change(AdminRequest{Action: "list"})
	const alice = "alice@example.invalid"
	groupName := "Home"
	viewOnly := false
	change(AdminRequest{Action: "create", Name: groupName})
	change(AdminRequest{Action: "add", Email: alice, Source: "闲鱼", Intent: "待跟进",
		Term: Term{Start: "2026-12-01", End: "2027-01-01", Product: "AGY 家庭组"}, Family: &groupName, ViewOnly: &viewOnly})
	change(AdminRequest{Action: "invite", Email: alice, History: true})
	secret := admin.Invite[:64]
	redeemReq := httptest.NewRequest("POST", "/v1/redeem", nil)
	redeemReq.Header.Set("Authorization", "Bearer "+identityTag(secret, alice))
	redeemOut := httptest.NewRecorder()
	manager.ServeHTTP(redeemOut, redeemReq)
	var res redemption
	if redeemOut.Code != 200 || decode(redeemOut.Body.Bytes(), &res) != nil {
		t.Fatalf("redeem returned %d", redeemOut.Code)
	}

	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAMILY_RELEASE_PUBLIC_KEY", hex.EncodeToString(pub))
	program := []byte("agy 0.4.8 signed test fixture")
	binHash := digest(string(program))
	relSig := hex.EncodeToString(ed25519.Sign(priv, releaseSignMessage("agy", "0.4.8", int64(len(program)), binHash)))
	relRaw, _ := json.Marshal(updateRelease{
		Client: "agy", Version: "0.4.8", Size: int64(len(program)), SHA256: binHash, Signature: relSig,
	})
	updDir := filepath.Join(dir, "updates", "agy")
	if os.MkdirAll(updDir, 0700) != nil ||
		os.WriteFile(filepath.Join(updDir, "0.4.8.exe"), program, 0600) != nil ||
		os.WriteFile(filepath.Join(updDir, "0.4.8.json"), relRaw, 0600) != nil {
		t.Fatal("write signed 0.4.8 release fixture")
	}
	manifestHash := digest("manifest-fixture-0.4.8")
	manifestSig := hex.EncodeToString(ed25519.Sign(priv, manifestSignMessage("agy", "0.4.8", binHash, manifestHash)))

	policyReq := func(state string) *httptest.ResponseRecorder {
		t.Helper()
		okVal := true
		data, _ := json.Marshal(clientHello{
			Client: "agy", Version: "0.4.8", State: state, BinaryHash: binHash, ManifestOK: &okVal,
		})
		req := httptest.NewRequest("POST", "/v1/policy", bytes.NewReader(data))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+res.Upload)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(hdrClientVersion, "0.4.8")
		req.Header.Set(hdrClientHash, binHash)
		req.Header.Set(hdrClientManifestHash, manifestHash)
		req.Header.Set(hdrClientManifestSig, manifestSig)
		out := httptest.NewRecorder()
		manager.ServeHTTP(out, req)
		return out
	}

	validCodes := []string{
		"quota:no_exe",
		"quota:timeout",
		"quota:exec_err",
		"quota:parse_err",
		"quota:email_mismatch",
		"quota:no_reset",
	}
	for _, code := range validCodes {
		out := policyReq(code)
		if out.Code != 200 {
			t.Fatalf("expected 200 for structured quota state %q, got %d", code, out.Code)
		}
		change(AdminRequest{Action: "list"})
		if got := admin.Clients[alice].State; got != code {
			t.Fatalf("expected recorded client state %q, got %q", code, got)
		}
	}

	for _, bad := range []string{"quota:", "quota:unknown", "quota:C:\\Users\\secret", "quota:a@b.com"} {
		out := policyReq(bad)
		if out.Code != 400 {
			t.Fatalf("expected 400 for rejected state %q, got %d", bad, out.Code)
		}
	}
}

func TestPolicyStateWhitelistAndAuditNormalization(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAMILY_RELEASE_PUBLIC_KEY", hex.EncodeToString(pub))

	request := func(method, path, token string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var data []byte
		if body != nil {
			data, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(data))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		out := httptest.NewRecorder()
		manager.ServeHTTP(out, req)
		return out
	}
	var admin AdminResult
	change := func(input AdminRequest) {
		t.Helper()
		input.Revision = admin.Revision
		out := request("POST", "/v1/admin", manager.key, input)
		if out.Code != 200 || decode(out.Body.Bytes(), &admin) != nil {
			t.Fatalf("%s returned %d", input.Action, out.Code)
		}
	}
	change(AdminRequest{Action: "list"})
	const alice = "alice@example.invalid"
	group := "Home"
	viewOnly := false
	change(AdminRequest{Action: "create", Name: group})
	change(AdminRequest{
		Action: "add", Email: alice, Source: "web", Intent: "active",
		Term: Term{Start: "2026-12-01", End: "2027-01-01", Product: "AGY"}, Family: &group, ViewOnly: &viewOnly,
	})
	change(AdminRequest{Action: "invite", Email: alice, History: true})
	secret := admin.Invite[:64]
	redeemReq := httptest.NewRequest("POST", "/v1/redeem", nil)
	redeemReq.Header.Set("Authorization", "Bearer "+identityTag(secret, alice))
	redeemOut := httptest.NewRecorder()
	manager.ServeHTTP(redeemOut, redeemReq)
	var res redemption
	if redeemOut.Code != 200 || decode(redeemOut.Body.Bytes(), &res) != nil {
		t.Fatalf("redeem returned %d", redeemOut.Code)
	}

	program := []byte("signed agy 0.4.20 fixture")
	binHash := digest(string(program))
	relSig := hex.EncodeToString(ed25519.Sign(priv, releaseSignMessage("agy", "0.4.20", int64(len(program)), binHash)))
	relRaw, _ := json.Marshal(updateRelease{
		Client: "agy", Version: "0.4.20", Size: int64(len(program)), SHA256: binHash, Signature: relSig,
	})
	updDir := filepath.Join(dir, "updates", "agy")
	if os.MkdirAll(updDir, 0700) != nil ||
		os.WriteFile(filepath.Join(updDir, "0.4.20.exe"), program, 0600) != nil ||
		os.WriteFile(filepath.Join(updDir, "0.4.20.json"), relRaw, 0600) != nil {
		t.Fatal("write signed 0.4.20 release fixture")
	}
	manifestHash := digest("manifest-fixture-0.4.20")
	manifestSig := hex.EncodeToString(ed25519.Sign(priv, manifestSignMessage("agy", "0.4.20", binHash, manifestHash)))

	rawPolicyReq := func(rawJSON []byte) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("POST", "/v1/policy", bytes.NewReader(rawJSON))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+res.Upload)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(hdrClientVersion, "0.4.20")
		req.Header.Set(hdrClientHash, binHash)
		req.Header.Set(hdrClientManifestHash, manifestHash)
		req.Header.Set(hdrClientManifestSig, manifestSig)
		out := httptest.NewRecorder()
		manager.ServeHTTP(out, req)
		return out
	}

	// 1. Accept proxy-env-blocked + valid audit with trimming, dedup, and blocking-first sorting.
	okVal := true
	validPayload, _ := json.Marshal(clientHello{
		Client: "agy", Version: "0.4.20", State: "proxy-env-blocked",
		BinaryHash: binHash, ManifestOK: &okVal,
		Audit: []string{
			" env-signin:GEMINI_API_KEY ",
			"wininet-proxy",
			"proxy-env:HTTPS_PROXY",
			"hosts-hijack:googleapis.com=loopback",
			"endpoint-override:CODE_ASSIST_ENDPOINT",
			"custom-ca:SSL_CERT_FILE",
			"wininet-proxy:127.0.0.1:7890",
			"proxy-env:HTTPS_PROXY",
		},
	})
	out := rawPolicyReq(validPayload)
	if out.Code != 200 {
		t.Fatalf("expected 200 for proxy-env-blocked with valid audit, got %d: %s", out.Code, out.Body.String())
	}
	wantAudit := []string{
		"endpoint-override:CODE_ASSIST_ENDPOINT",
		"hosts-hijack:googleapis.com=loopback",
		"custom-ca:SSL_CERT_FILE",
		"proxy-env:HTTPS_PROXY",
		"wininet-proxy",
		"wininet-proxy:127.0.0.1:7890",
		"env-signin:GEMINI_API_KEY",
	}
	change(AdminRequest{Action: "list"})
	if got := admin.Clients[alice].State; got != "proxy-env-blocked" {
		t.Fatalf("expected client state proxy-env-blocked, got %q", got)
	}
	if !slices.Equal(admin.Clients[alice].Audit, wantAudit) {
		t.Fatalf("client audit = %v, want %v", admin.Clients[alice].Audit, wantAudit)
	}
	if len(admin.Devices[alice]) != 1 || !slices.Equal(admin.Devices[alice][0].Audit, wantAudit) {
		t.Fatalf("device audit = %+v, want %v", admin.Devices[alice], wantAudit)
	}

	// 2. magpie-plus heartbeat must not overwrite device Audit.
	plusPayload, _ := json.Marshal(clientHello{Client: "magpie-plus", Version: "0.4.20", State: "sent"})
	if out := rawPolicyReq(plusPayload); out.Code != 200 {
		t.Fatalf("expected 200 for magpie-plus hello, got %d", out.Code)
	}
	change(AdminRequest{Action: "list"})
	if !slices.Equal(admin.Clients[alice].Audit, wantAudit) {
		t.Fatalf("magpie-plus overwrote device audit: got %v", admin.Clients[alice].Audit)
	}

	// 3. Accept rejected state.
	rejPayload, _ := json.Marshal(clientHello{
		Client: "agy", Version: "0.4.20", State: "rejected",
		BinaryHash: binHash, ManifestOK: &okVal,
	})
	if out := rawPolicyReq(rejPayload); out.Code != 200 {
		t.Fatalf("expected 200 for rejected state, got %d", out.Code)
	}
	change(AdminRequest{Action: "list"})
	if got := admin.Clients[alice].State; got != "rejected" {
		t.Fatalf("expected client state rejected, got %q", got)
	}
	if len(admin.Clients[alice].Audit) != 0 {
		t.Fatalf("expected cleared audit after heartbeat without audit, got %v", admin.Clients[alice].Audit)
	}

	// 4. Reject invalid audit entries with HTTP 400.
	tooMany := make([]string, 17)
	for i := range tooMany {
		tooMany[i] = "proxy-env:VAR"
	}
	badAudits := [][]string{
		{""},
		{"   "},
		{"unknown-prefix:FOO"},
		{"proxy-env:"},
		{"proxy-env:FOO\nBAR"},
		{"proxy-env:" + strings.Repeat("A", 90)},
		tooMany,
	}
	for _, bad := range badAudits {
		raw, _ := json.Marshal(clientHello{
			Client: "agy", Version: "0.4.20", State: "sent",
			BinaryHash: binHash, ManifestOK: &okVal, Audit: bad,
		})
		if out := rawPolicyReq(raw); out.Code != 400 {
			t.Fatalf("expected 400 for bad audit %v, got %d", bad, out.Code)
		}
	}

	// 5. Unknown JSON field still rejected by DisallowUnknownFields().
	if out := rawPolicyReq([]byte(`{"client":"agy","version":"0.4.20","state":"sent","unknownField":1}`)); out.Code != 400 {
		t.Fatalf("expected 400 for unknown field, got %d", out.Code)
	}

	// 6. Legacy v0.4.20 payload without audit succeeds and returns exact legacy clientPolicy fields.
	legacyRaw := []byte(`{"client":"agy","version":"0.4.20","state":"sent","binaryHash":"` + binHash + `","manifestOk":true}`)
	legacyOut := rawPolicyReq(legacyRaw)
	if legacyOut.Code != 200 {
		t.Fatalf("expected 200 for legacy v0.4.20 hello, got %d: %s", legacyOut.Code, legacyOut.Body.String())
	}
	type legacyClientPolicy struct {
		IntervalSeconds int            `json:"intervalSeconds"`
		UploadAllowed   bool           `json:"uploadAllowed"`
		Update          *updateRelease `json:"update,omitempty"`
	}
	var strictPolicy legacyClientPolicy
	if err := decode(legacyOut.Body.Bytes(), &strictPolicy); err != nil {
		t.Fatalf("legacy clientPolicy strict decode failed: %v body=%s", err, legacyOut.Body.String())
	}
	if strictPolicy.IntervalSeconds != 300 || !strictPolicy.UploadAllowed {
		t.Fatalf("unexpected legacy clientPolicy: %+v", strictPolicy)
	}
}

func TestPolicyContentTypeParsing(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	adminReq := func(input AdminRequest) AdminResult {
		t.Helper()
		data, _ := json.Marshal(input)
		req := httptest.NewRequest("POST", "/v1/admin", bytes.NewReader(data))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		out := httptest.NewRecorder()
		manager.ServeHTTP(out, req)
		var result AdminResult
		if out.Code != 200 || decode(out.Body.Bytes(), &result) != nil {
			t.Fatalf("admin %s returned %d", input.Action, out.Code)
		}
		return result
	}
	admin := adminReq(AdminRequest{Action: "list"})
	const alice = "alice@example.invalid"
	groupName := "Home"
	viewOnly := false
	admin = adminReq(AdminRequest{Action: "create", Revision: admin.Revision, Name: groupName})
	admin = adminReq(AdminRequest{
		Action:   "add",
		Revision: admin.Revision,
		Email:    alice,
		Source:   "闲鱼",
		Intent:   "待跟进",
		Term:     Term{Start: "2026-12-01", End: "2027-01-01", Product: "AGY 家庭组"},
		Family:   &groupName,
		ViewOnly: &viewOnly,
	})
	admin = adminReq(AdminRequest{Action: "invite", Revision: admin.Revision, Email: alice, History: true})
	secret := admin.Invite[:64]
	redeemReq := httptest.NewRequest("POST", "/v1/redeem", nil)
	redeemReq.Header.Set("Authorization", "Bearer "+identityTag(secret, alice))
	redeemOut := httptest.NewRecorder()
	manager.ServeHTTP(redeemOut, redeemReq)
	var res redemption
	if redeemOut.Code != 200 || decode(redeemOut.Body.Bytes(), &res) != nil {
		t.Fatalf("redeem returned %d", redeemOut.Code)
	}

	payload, _ := json.Marshal(clientHello{Client: "agy", Version: "0.4.4", State: "waiting"})
	cases := []struct {
		name        string
		contentType string
		wantStatus  int
	}{
		{name: "exact application/json", contentType: "application/json", wantStatus: 200},
		{name: "with charset=utf-8", contentType: "application/json; charset=utf-8", wantStatus: 200},
		{name: "uppercase media type", contentType: "APPLICATION/JSON", wantStatus: 200},
		{name: "mixed case with charset", contentType: "Application/Json; Charset=UTF-8", wantStatus: 200},
		{name: "reject text/plain", contentType: "text/plain", wantStatus: 400},
		{name: "reject text/plain with charset", contentType: "text/plain; charset=utf-8", wantStatus: 400},
		{name: "reject malformed Content-Type", contentType: "application/json; charset=", wantStatus: 400},
		{name: "reject empty Content-Type", contentType: "", wantStatus: 400},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/v1/policy", bytes.NewReader(payload))
			req.RemoteAddr = "127.0.0.1:12345"
			req.Header.Set("Authorization", "Bearer "+res.Upload)
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			out := httptest.NewRecorder()
			manager.ServeHTTP(out, req)
			if out.Code != tc.wantStatus {
				t.Fatalf("Content-Type %q: status %d, want %d", tc.contentType, out.Code, tc.wantStatus)
			}
		})
	}
}
