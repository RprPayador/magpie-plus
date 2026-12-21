package family

import (
	"bytes"
	"encoding/json"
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
