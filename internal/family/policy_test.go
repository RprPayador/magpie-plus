package family

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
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
