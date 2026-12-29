package family

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetReleasePublicKey(hex.EncodeToString(pub))
	for _, person := range []struct {
		Group, Email, Client string
		ViewOnly             bool
	}{{"Home", alice, "agy", false}, {"Away", bob, "magpie", true}} {
		change(AdminRequest{Action: "create", Name: person.Group})
		change(AdminRequest{Action: "add", Email: person.Email, Source: "闲鱼", Intent: "待跟进",
			Term: term, Family: &person.Group, ViewOnly: &person.ViewOnly})
		folder := filepath.Join(dir, "updates", person.Client)
		if os.MkdirAll(folder, 0700) != nil {
			t.Fatal("mkdir updates")
		}
		if person.Client == "agy" {
			v044 := []byte("agy 0.4.4 executable fixture")
			sha044 := digest(string(v044))
			rel044 := updateRelease{
				Client:    person.Client,
				Version:   "0.4.4",
				Size:      int64(len(v044)),
				SHA256:    sha044,
				Signature: hex.EncodeToString(ed25519.Sign(priv, releaseSignMessage(person.Client, "0.4.4", int64(len(v044)), sha044))),
			}
			raw044, _ := json.Marshal(rel044)
			if os.WriteFile(filepath.Join(folder, "0.4.4.exe"), v044, 0600) != nil ||
				os.WriteFile(filepath.Join(folder, "0.4.4.json"), raw044, 0600) != nil {
				t.Fatal("write 0.4.4 release fixture")
			}
		}
		program := []byte(person.Client + " executable fixture")
		sha045 := digest(string(program))
		release := updateRelease{Client: person.Client, Version: "0.4.5",
			Size: int64(len(program)), SHA256: sha045,
			Signature: hex.EncodeToString(ed25519.Sign(priv, releaseSignMessage(person.Client, "0.4.5", int64(len(program)), sha045)))}
		raw, _ := json.Marshal(release)
		if os.WriteFile(filepath.Join(folder, "0.4.5.exe"), program, 0600) != nil ||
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

	seedRaceReleases(t, manager, dir, "0.4.4")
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

func TestPerMemberAutoUpgradePolicy(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetReleasePublicKey(hex.EncodeToString(pub))

	// Publish signed official agy 0.4.21 (current) and 0.4.22 (newer) + magpie 1.2.6 / 1.2.7 fixtures.
	writeRelease := func(client, ver string, body []byte) (string, string, string) {
		t.Helper()
		binHash := digest(string(body))
		sig := hex.EncodeToString(ed25519.Sign(priv, releaseSignMessage(client, ver, int64(len(body)), binHash)))
		rel := updateRelease{Client: client, Version: ver, Size: int64(len(body)), SHA256: binHash, Signature: sig}
		raw, _ := json.Marshal(rel)
		updDir := filepath.Join(dir, "updates", client)
		if os.MkdirAll(updDir, 0700) != nil ||
			os.WriteFile(filepath.Join(updDir, ver+".exe"), body, 0600) != nil ||
			os.WriteFile(filepath.Join(updDir, ver+".json"), raw, 0600) != nil {
			t.Fatalf("write release %s %s", client, ver)
		}
		mHash := digest("manifest-" + client + "-" + ver)
		mSig := hex.EncodeToString(ed25519.Sign(priv, manifestSignMessage(client, ver, binHash, mHash)))
		return binHash, mHash, mSig
	}
	agy21Hash, agy21MHash, agy21MSig := writeRelease("agy", "0.4.21", []byte("signed agy 0.4.21 fixture"))
	writeRelease("agy", "0.4.22", []byte("signed agy 0.4.22 fixture"))
	writeRelease("magpie", "1.2.6", []byte("signed magpie 1.2.6 fixture"))
	writeRelease("magpie", "1.2.7", []byte("signed magpie 1.2.7 fixture"))

	adminReq := func(input AdminRequest, wantCode int) AdminResult {
		t.Helper()
		data, _ := json.Marshal(input)
		req := httptest.NewRequest("POST", "/v1/admin", bytes.NewReader(data))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		out := httptest.NewRecorder()
		manager.ServeHTTP(out, req)
		if out.Code != wantCode {
			t.Fatalf("admin %s returned %d (want %d): %s", input.Action, out.Code, wantCode, out.Body.String())
		}
		var res AdminResult
		if wantCode == 200 && decode(out.Body.Bytes(), &res) != nil {
			t.Fatalf("decode admin %s failed: %s", input.Action, out.Body.String())
		}
		return res
	}

	const (
		memberOff = "member-off@example.invalid"
		memberDef = "member-default@example.invalid"
		memberOn  = "member-explicit-on@example.invalid"
	)
	fam := "Home"
	viewOnly := false
	term := Term{Start: "2026-12-01", End: "2027-01-01", Fen: 9900, Product: "AGY 家庭组"}
	sal := "测试称呼"
	contact := "wx_test"
	alias := "测试昵称"
	limX := 2.5

	admin := adminReq(AdminRequest{Action: "list"}, 200)
	admin = adminReq(AdminRequest{Action: "create", Revision: admin.Revision, Name: fam}, 200)
	// Add three customers: all omit autoUpgrade initially -> default nil -> effective ON.
	admin = adminReq(AdminRequest{
		Action: "add", Revision: admin.Revision, Email: memberOff,
		Salutation: &sal, Contact: &contact, Alias: &alias, Source: "微信", Intent: "愿意续费", Note: "保留备注",
		Family: &fam, ViewOnly: &viewOnly, QuotaLimitX: &limX, Term: term,
	}, 200)
	admin = adminReq(AdminRequest{
		Action: "add", Revision: admin.Revision, Email: memberDef,
		Source: "微信", Intent: "待跟进", Family: &fam, ViewOnly: &viewOnly, Term: term,
	}, 200)
	explicitTrue := true
	admin = adminReq(AdminRequest{
		Action: "add", Revision: admin.Revision, Email: memberOn,
		Source: "闲鱼", Intent: "待跟进", Family: &fam, ViewOnly: &viewOnly, AutoUpgrade: &explicitTrue, Term: term,
	}, 200)

	// Default nil inherits global ON (true).
	if !admin.EffectiveAutoUpgrade[memberOff] || !admin.EffectiveAutoUpgrade[memberDef] || !admin.EffectiveAutoUpgrade[memberOn] {
		t.Fatalf("expected all members effectiveAutoUpgrade=true initially: %+v", admin.EffectiveAutoUpgrade)
	}
	if admin.Customers[0].AutoUpgrade != nil || admin.Customers[1].AutoUpgrade != nil {
		t.Fatalf("expected omitted autoUpgrade to stay nil: %+v %+v", admin.Customers[0].AutoUpgrade, admin.Customers[1].AutoUpgrade)
	}
	if admin.Customers[2].AutoUpgrade == nil || !*admin.Customers[2].AutoUpgrade {
		t.Fatalf("expected explicit true to persist: %+v", admin.Customers[2].AutoUpgrade)
	}

	// Enroll memberOff on TWO devices (multi-device) and memberDef + memberOn on one device each.
	enroll := func(email, label string, allowNative bool) string {
		t.Helper()
		admin = adminReq(AdminRequest{
			Action: "invite", Revision: admin.Revision, Email: email,
			Mode: "add_device", DeviceLabel: label, AllowNativeRemote: allowNative,
		}, 200)
		secret := admin.Invite[:64]
		req := httptest.NewRequest("POST", "/v1/redeem", nil)
		req.Header.Set("Authorization", "Bearer "+identityTag(secret, email))
		out := httptest.NewRecorder()
		manager.ServeHTTP(out, req)
		var res redemption
		if out.Code != 200 || decode(out.Body.Bytes(), &res) != nil {
			t.Fatalf("redeem %s/%s failed: %d", email, label, out.Code)
		}
		return res.Upload
	}
	offDev1 := enroll(memberOff, "PC-1", false)
	offDev2 := enroll(memberOff, "PC-2", true)
	defDev := enroll(memberDef, "PC-Def", false)
	onDev := enroll(memberOn, "PC-On", false)

	pollAgy21 := func(token string) (int, []byte, clientPolicy) {
		t.Helper()
		okVal := true
		data, _ := json.Marshal(clientHello{
			Client: "agy", Version: "0.4.21", State: "sent", BinaryHash: agy21Hash, ManifestOK: &okVal,
		})
		req := httptest.NewRequest("POST", "/v1/policy", bytes.NewReader(data))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(hdrClientVersion, "0.4.21")
		req.Header.Set(hdrClientHash, agy21Hash)
		req.Header.Set(hdrClientManifestHash, agy21MHash)
		req.Header.Set(hdrClientManifestSig, agy21MSig)
		out := httptest.NewRecorder()
		manager.ServeHTTP(out, req)
		var pol clientPolicy
		if out.Code == 200 {
			if err := decode(out.Body.Bytes(), &pol); err != nil {
				t.Fatalf("strict decode of /v1/policy failed: %v body=%s", err, out.Body.String())
			}
		}
		return out.Code, out.Body.Bytes(), pol
	}

	pollMagpie126 := func(token string) (int, clientPolicy) {
		t.Helper()
		data, _ := json.Marshal(clientHello{Client: "magpie", Version: "1.2.6", State: "sent"})
		req := httptest.NewRequest("POST", "/v1/policy", bytes.NewReader(data))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		manager.ServeHTTP(out, req)
		var pol clientPolicy
		if out.Code == 200 {
			if err := decode(out.Body.Bytes(), &pol); err != nil {
				t.Fatalf("strict decode of magpie /v1/policy failed: %v", err)
			}
		}
		return out.Code, pol
	}

	getUpdate := func(token string) int {
		t.Helper()
		req := httptest.NewRequest("GET", "/v1/update", nil)
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+token)
		out := httptest.NewRecorder()
		manager.ServeHTTP(out, req)
		return out.Code
	}

	// Initially, ALL members (including both devices of memberOff) receive silent auto-upgrade offers.
	if code, _, pol := pollAgy21(offDev1); code != 200 || pol.Update == nil || pol.Update.Version != "0.4.22" {
		t.Fatalf("memberOff dev1 initial poll expected 0.4.22 offer, got code=%d pol=%+v", code, pol)
	}
	if code, pol := pollMagpie126(offDev2); code != 200 || pol.Update == nil || pol.Update.Version != "1.2.7" {
		t.Fatalf("memberOff dev2 initial poll expected 1.2.7 offer, got code=%d pol=%+v", code, pol)
	}
	if code, _, pol := pollAgy21(defDev); code != 200 || pol.Update == nil || pol.Update.Version != "0.4.22" {
		t.Fatalf("memberDef initial poll expected 0.4.22 offer, got code=%d pol=%+v", code, pol)
	}
	if code, _, pol := pollAgy21(onDev); code != 200 || pol.Update == nil || pol.Update.Version != "0.4.22" {
		t.Fatalf("memberOn initial poll expected 0.4.22 offer, got code=%d pol=%+v", code, pol)
	}

	// Turn OFF silent auto-upgrade specifically for memberOff using set-member-auto-upgrade.
	falseVal := false
	admin = adminReq(AdminRequest{
		Action: "set-member-auto-upgrade", Revision: admin.Revision, Email: memberOff, AutoUpgrade: &falseVal,
	}, 200)
	if admin.EffectiveAutoUpgrade[memberOff] || !admin.EffectiveAutoUpgrade[memberDef] || !admin.EffectiveAutoUpgrade[memberOn] {
		t.Fatalf("unexpected effectiveAutoUpgrade after disabling memberOff: %+v", admin.EffectiveAutoUpgrade)
	}
	// Verify zero other fields were lost on memberOff.
	c0 := admin.Customers[0]
	if c0.Salutation != sal || c0.Contact != contact || c0.Alias != alias || c0.Source != "微信" ||
		c0.Intent != "愿意续费" || c0.Note != "保留备注" || c0.QuotaLimitX != limX || len(c0.Terms) != 1 {
		t.Fatalf("set-member-auto-upgrade lost other customer fields: %+v", c0)
	}
	if c0.AutoUpgrade == nil || *c0.AutoUpgrade {
		t.Fatalf("expected memberOff AutoUpgrade=false, got %+v", c0.AutoUpgrade)
	}

	// Reload from disk to confirm persistence and legacy compatibility.
	reloaded, err := NewManaged(dir)
	if err != nil {
		t.Fatalf("reload NewManaged failed: %v", err)
	}
	reloaded.SetReleasePublicKey(hex.EncodeToString(pub))
	manager = reloaded

	// Both devices of memberOff must have Update suppressed in /v1/policy AND /v1/update returns 404.
	code1, raw1, pol1 := pollAgy21(offDev1)
	if code1 != 200 || pol1.Update != nil || pol1.IntervalSeconds != 300 || !pol1.UploadAllowed {
		t.Fatalf("memberOff dev1 expected suppressed Update, got code=%d pol=%+v body=%s", code1, pol1, string(raw1))
	}
	// Strict legacy decoder (no unknown fields) must still accept the non-attest response.
	type legacyPolicy struct {
		IntervalSeconds int            `json:"intervalSeconds"`
		UploadAllowed   bool           `json:"uploadAllowed"`
		Update          *updateRelease `json:"update,omitempty"`
	}
	var strictPol legacyPolicy
	if err := decode(raw1, &strictPol); err != nil || strictPol.Update != nil {
		t.Fatalf("strict legacy decode failed or had update: err=%v pol=%+v body=%s", err, strictPol, string(raw1))
	}
	if updCode := getUpdate(offDev1); updCode != 404 {
		t.Fatalf("memberOff dev1 GET /v1/update expected 404, got %d", updCode)
	}
	// Extended client (X-Magpie-Manual-Upgrade: 1, matching agy-usage 4598cee) receives
	// autoUpgrade=false + targetVersion="0.4.22" while update stays omitted (nil).
	okValTrue := true
	manBody, _ := json.Marshal(clientHello{
		Client: "agy", Version: "0.4.21", State: "sent", BinaryHash: agy21Hash, ManifestOK: &okValTrue,
	})
	manReq := httptest.NewRequest("POST", "/v1/policy", bytes.NewReader(manBody))
	manReq.RemoteAddr = "127.0.0.1:12345"
	manReq.Header.Set("Authorization", "Bearer "+offDev1)
	manReq.Header.Set("Content-Type", "application/json")
	manReq.Header.Set(hdrClientVersion, "0.4.21")
	manReq.Header.Set(hdrClientHash, agy21Hash)
	manReq.Header.Set(hdrClientManifestHash, agy21MHash)
	manReq.Header.Set(hdrClientManifestSig, agy21MSig)
	manReq.Header.Set(hdrManualUpgrade, "1")
	manOut := httptest.NewRecorder()
	manager.ServeHTTP(manOut, manReq)
	var manPol clientPolicy
	if manOut.Code != 200 || decode(manOut.Body.Bytes(), &manPol) != nil {
		t.Fatalf("manual-upgrade header /v1/policy failed: %d %s", manOut.Code, manOut.Body.String())
	}
	if manPol.Update != nil || manPol.AutoUpgrade == nil || *manPol.AutoUpgrade || manPol.TargetVersion != "0.4.22" {
		t.Fatalf("expected autoUpgrade=false, targetVersion=0.4.22, update=nil for memberOff, got %+v", manPol)
	}
	// Same header for memberDef (autoUpgrade inherited ON) receives autoUpgrade=true, targetVersion=0.4.22, update!=nil.
	manReqDef := httptest.NewRequest("POST", "/v1/policy", bytes.NewReader(manBody))
	manReqDef.RemoteAddr = "127.0.0.1:12345"
	manReqDef.Header.Set("Authorization", "Bearer "+defDev)
	manReqDef.Header.Set("Content-Type", "application/json")
	manReqDef.Header.Set(hdrClientVersion, "0.4.21")
	manReqDef.Header.Set(hdrClientHash, agy21Hash)
	manReqDef.Header.Set(hdrClientManifestHash, agy21MHash)
	manReqDef.Header.Set(hdrClientManifestSig, agy21MSig)
	manReqDef.Header.Set(hdrManualUpgrade, "1")
	manOutDef := httptest.NewRecorder()
	manager.ServeHTTP(manOutDef, manReqDef)
	var manPolDef clientPolicy
	if manOutDef.Code != 200 || decode(manOutDef.Body.Bytes(), &manPolDef) != nil {
		t.Fatalf("manual-upgrade header /v1/policy for memberDef failed: %d %s", manOutDef.Code, manOutDef.Body.String())
	}
	if manPolDef.Update == nil || manPolDef.Update.Version != "0.4.22" || manPolDef.AutoUpgrade == nil || !*manPolDef.AutoUpgrade || manPolDef.TargetVersion != "0.4.22" {
		t.Fatalf("expected autoUpgrade=true, targetVersion=0.4.22, update=0.4.22 for memberDef, got %+v", manPolDef)
	}
	if code2, pol2 := pollMagpie126(offDev2); code2 != 200 || pol2.Update != nil {
		t.Fatalf("memberOff dev2 expected suppressed Update, got code=%d pol=%+v", code2, pol2)
	}
	if updCode := getUpdate(offDev2); updCode != 404 {
		t.Fatalf("memberOff dev2 GET /v1/update expected 404, got %d", updCode)
	}

	// Other members MUST continue receiving silent auto-upgrade offers normally.
	if code, _, pol := pollAgy21(defDev); code != 200 || pol.Update == nil || pol.Update.Version != "0.4.22" {
		t.Fatalf("memberDef should still receive 0.4.22 offer, got code=%d pol=%+v", code, pol)
	}
	if updCode := getUpdate(defDev); updCode != 200 {
		t.Fatalf("memberDef GET /v1/update expected 200, got %d", updCode)
	}

	// Integrity invariant check: tampered hash on memberOff still hard-rejected with 403.
	badHash := strings.Repeat("f", 64)
	badPayload, _ := json.Marshal(clientHello{Client: "agy", Version: "0.4.21", State: "sent", BinaryHash: badHash})
	badReq := httptest.NewRequest("POST", "/v1/policy", bytes.NewReader(badPayload))
	badReq.RemoteAddr = "127.0.0.1:12345"
	badReq.Header.Set("Authorization", "Bearer "+offDev1)
	badReq.Header.Set("Content-Type", "application/json")
	badReq.Header.Set(hdrClientVersion, "0.4.21")
	badReq.Header.Set(hdrClientHash, badHash)
	badOut := httptest.NewRecorder()
	manager.ServeHTTP(badOut, badReq)
	if badOut.Code != 403 || badOut.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("tampered hash on memberOff expected 403 rejected, got %d hdr=%q", badOut.Code, badOut.Header().Get(hdrIntegrityResult))
	}
	// Restore verified status with valid official 0.4.21 hello.
	if code, _, pol := pollAgy21(offDev1); code != 200 || pol.Update != nil {
		t.Fatalf("verified recovery on memberOff failed: code=%d pol=%+v", code, pol)
	}

	// Admin status shows Available (0.4.22) but TargetVersion="" and UpgradePending=false for memberOff.
	admin = adminReq(AdminRequest{Action: "list"}, 200)
	if cl := admin.Clients[memberOff]; cl.Available != "0.4.22" || cl.TargetVersion != "" || cl.UpgradePending {
		t.Fatalf("unexpected admin client status for memberOff: %+v", cl)
	}
	for _, dev := range admin.Devices[memberOff] {
		if dev.TargetVersion != "" || dev.UpgradePending {
			t.Fatalf("unexpected device upgrade pending for memberOff: %+v", dev)
		}
	}
	if cl := admin.Clients[memberDef]; cl.TargetVersion != "0.4.22" || !cl.UpgradePending {
		t.Fatalf("expected memberDef to remain UpgradePending=true, got %+v", cl)
	}

	// Explicit manual upgrade STILL works even when silent auto-upgrade is disabled for memberOff.
	admin = adminReq(AdminRequest{
		Action: "upgrade", Revision: admin.Revision, Email: memberOff, Client: "agy", Version: "0.4.22",
	}, 200)
	if cl := admin.Clients[memberOff]; !cl.ManualTarget || !cl.UpgradePending || cl.TargetVersion != "0.4.22" {
		t.Fatalf("manual upgrade not queued for memberOff: %+v", cl)
	}
	if code, _, pol := pollAgy21(offDev1); code != 200 || pol.Update == nil || pol.Update.Version != "0.4.22" {
		t.Fatalf("manual upgrade not delivered to memberOff dev1: code=%d pol=%+v", code, pol)
	}
	if updCode := getUpdate(offDev1); updCode != 200 {
		t.Fatalf("manual upgrade GET /v1/update expected 200, got %d", updCode)
	}
	// Cancel manual upgrade -> suppressed again.
	admin = adminReq(AdminRequest{Action: "cancel-upgrade", Revision: admin.Revision, Email: memberOff}, 200)
	if code, _, pol := pollAgy21(offDev1); code != 200 || pol.Update != nil {
		t.Fatalf("cancelled manual upgrade still offered: code=%d pol=%+v", code, pol)
	}

	// Profile edit without autoUpgrade preserves memberOff's AutoUpgrade=false.
	newNote := "更新后的备注"
	admin = adminReq(AdminRequest{
		Action: "profile", Revision: admin.Revision, Email: memberOff,
		Source: "微信", Intent: "愿意续费", Note: newNote,
	}, 200)
	if admin.Customers[0].AutoUpgrade == nil || *admin.Customers[0].AutoUpgrade || admin.Customers[0].Note != newNote {
		t.Fatalf("profile save without autoUpgrade lost memberOff setting: %+v", admin.Customers[0])
	}

	// Turning global autoUpgrade OFF disables nil-default memberDef, while explicit-true memberOn stays ON.
	globalOff := false
	admin = adminReq(AdminRequest{Action: "policy", Revision: admin.Revision, AutoUpgrade: &globalOff}, 200)
	if admin.EffectiveAutoUpgrade[memberDef] || admin.EffectiveAutoUpgrade[memberOff] || !admin.EffectiveAutoUpgrade[memberOn] {
		t.Fatalf("unexpected effectiveAutoUpgrade with global OFF: %+v", admin.EffectiveAutoUpgrade)
	}
	if code, _, pol := pollAgy21(defDev); code != 200 || pol.Update != nil {
		t.Fatalf("memberDef (nil) should inherit global OFF, got code=%d pol=%+v", code, pol)
	}
	if code, _, pol := pollAgy21(onDev); code != 200 || pol.Update == nil || pol.Update.Version != "0.4.22" {
		t.Fatalf("memberOn (explicit true) should stay enabled when global OFF, got code=%d pol=%+v", code, pol)
	}

	// Turn global back ON and clear memberOff override -> inherits global ON again.
	globalOn := true
	admin = adminReq(AdminRequest{Action: "policy", Revision: admin.Revision, AutoUpgrade: &globalOn}, 200)
	admin = adminReq(AdminRequest{
		Action: "set-member-auto-upgrade", Revision: admin.Revision, Email: memberOff, ClearAutoUpgrade: true,
	}, 200)
	if admin.Customers[0].AutoUpgrade != nil || !admin.EffectiveAutoUpgrade[memberOff] {
		t.Fatalf("clearAutoUpgrade did not reset memberOff to inherit ON: cust=%+v eff=%+v", admin.Customers[0].AutoUpgrade, admin.EffectiveAutoUpgrade)
	}
	if code, _, pol := pollAgy21(offDev1); code != 200 || pol.Update == nil || pol.Update.Version != "0.4.22" {
		t.Fatalf("memberOff after clearing override should receive 0.4.22 offer, got code=%d pol=%+v", code, pol)
	}

	// Conflicting AutoUpgrade + ClearAutoUpgrade must be rejected.
	adminReq(AdminRequest{
		Action: "set-member-auto-upgrade", Revision: admin.Revision, Email: memberOff,
		AutoUpgrade: &falseVal, ClearAutoUpgrade: true,
	}, 409)
}

func TestManualTargetPolicyContract(t *testing.T) {
	f := newAttestTestFixture(t)
	writeSignedReleaseFixture(t, f.manager.dir, "0.4.22", []byte("official-agy-0.4.22-binary"), f.priv)

	memberEmail := "targeted@example.invalid"
	client := f.addAndRedeemMember(t, memberEmail, false)

	// Initial attest-v1 poll registers the device at agy 0.4.21.
	rec, _ := f.doAttestWithRetry(client, http.MethodPost, "/v1/policy", f.policyBody(), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("initial /v1/policy failed: %d %s", rec.Code, rec.Body.String())
	}

	// Disable silent auto-upgrade for this member, then push a one-time targeted upgrade to 0.4.22.
	f.adminCall(t, `{"action":"set-member-auto-upgrade","email":"`+memberEmail+`","autoUpgrade":false,"revision":`+strconv.Itoa(f.revision)+`}`)
	f.adminCall(t, `{"action":"upgrade","email":"`+memberEmail+`","client":"agy","version":"0.4.22","revision":`+strconv.Itoa(f.revision)+`}`)

	// 1. Client with X-Magpie-Attest-Version: v1 + X-Magpie-Manual-Target: 1 receives
	// autoUpgrade:false, manualTarget:true, targetVersion:"0.4.22", and signed update.
	rec, _ = f.doAttestWithRetry(client, http.MethodPost, "/v1/policy", f.policyBody(), map[string]string{
		hdrManualTarget: "1",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("attested manualTarget /v1/policy failed: %d %s", rec.Code, rec.Body.String())
	}
	var pol clientPolicy
	if err := decode(rec.Body.Bytes(), &pol); err != nil {
		t.Fatalf("strict decode of manualTarget /v1/policy failed: %v body=%s", err, rec.Body.String())
	}
	if pol.AutoUpgrade == nil || *pol.AutoUpgrade {
		t.Fatalf("expected autoUpgrade=false, got %+v", pol.AutoUpgrade)
	}
	if !pol.ManualTarget {
		t.Fatalf("expected manualTarget=true, got body=%s", rec.Body.String())
	}
	if pol.Update == nil || pol.Update.Version != "0.4.22" || pol.TargetVersion != "0.4.22" {
		t.Fatalf("expected update and targetVersion 0.4.22, got %+v", pol)
	}

	// 2. Client with X-Magpie-Attest-Version: v1 but WITHOUT X-Magpie-Manual-Target MUST NOT
	// receive the manualTarget key so older strict DisallowUnknownFields decoders continue working.
	recNoCap, _ := f.doAttestWithRetry(client, http.MethodPost, "/v1/policy", f.policyBody(), nil)
	if recNoCap.Code != http.StatusOK {
		t.Fatalf("attested without manualTarget cap failed: %d %s", recNoCap.Code, recNoCap.Body.String())
	}
	if strings.Contains(recNoCap.Body.String(), "manualTarget") {
		t.Fatalf("expected manualTarget omitted without %s header, got body=%s", hdrManualTarget, recNoCap.Body.String())
	}
	type strictPreManualTargetPolicy struct {
		IntervalSeconds    int            `json:"intervalSeconds"`
		UploadAllowed      bool           `json:"uploadAllowed"`
		AutoUpgrade        *bool          `json:"autoUpgrade,omitempty"`
		TargetVersion      string         `json:"targetVersion,omitempty"`
		Update             *updateRelease `json:"update,omitempty"`
		Challenge          string         `json:"challenge,omitempty"`
		ChallengeExpiresAt int64          `json:"challengeExpiresAt,omitempty"`
		ChallengeKeySalt   string         `json:"challengeKeySalt,omitempty"`
	}
	var prePol strictPreManualTargetPolicy
	if err := decode(recNoCap.Body.Bytes(), &prePol); err != nil {
		t.Fatalf("strict DisallowUnknownFields decode failed without capability header: %v body=%s", err, recNoCap.Body.String())
	}
	if prePol.AutoUpgrade == nil || *prePol.AutoUpgrade || prePol.Update == nil || prePol.Update.Version != "0.4.22" {
		t.Fatalf("unexpected pre-capability policy: %+v", prePol)
	}

	// 3. Cancel targeted upgrade -> manualTarget is omitted and update is nil even with capability header.
	f.adminCall(t, `{"action":"cancel-upgrade","email":"`+memberEmail+`","revision":`+strconv.Itoa(f.revision)+`}`)
	recCancelled, _ := f.doAttestWithRetry(client, http.MethodPost, "/v1/policy", f.policyBody(), map[string]string{
		hdrManualTarget: "1",
	})
	if recCancelled.Code != http.StatusOK {
		t.Fatalf("cancelled /v1/policy failed: %d %s", recCancelled.Code, recCancelled.Body.String())
	}
	if strings.Contains(recCancelled.Body.String(), "manualTarget") {
		t.Fatalf("expected manualTarget omitted after cancel-upgrade, got body=%s", recCancelled.Body.String())
	}
	var cancelledPol clientPolicy
	if err := decode(recCancelled.Body.Bytes(), &cancelledPol); err != nil {
		t.Fatalf("decode cancelled policy failed: %v body=%s", err, recCancelled.Body.String())
	}
	if cancelledPol.ManualTarget || cancelledPol.Update != nil || cancelledPol.AutoUpgrade == nil || *cancelledPol.AutoUpgrade {
		t.Fatalf("unexpected policy after cancel-upgrade: %+v", cancelledPol)
	}
}
