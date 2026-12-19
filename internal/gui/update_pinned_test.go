package gui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/yetone/magpie/internal/update"
)

// A customized build (update.Pinned) never asks the feed, by any of the
// ways a check starts: a click, the clock, a restart, or the release
// notes' recheck. Its version row says so, and nothing it may have staged
// is installed.
func TestPinnedBuildAsksNoFeed(t *testing.T) {
	sandboxHome(t)
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		http.Error(w, "no feed here", http.StatusInternalServerError)
	}))
	defer srv.Close()
	t.Setenv("MAGPIE_UPDATE_FEED", srv.URL)
	was := update.Pinned
	update.Pinned = true
	defer func() { update.Pinned = was }()

	old := Version
	Version = "v0.1.5322-plus.family.rc4"
	defer func() { Version = old }()
	exe, err := update.Executable()
	if err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(t.TempDir(), "staged")
	os.WriteFile(staged, []byte("an upstream release"), 0o755)
	u := &updater{exe: exe, staged: staged, state: "ready", latest: &update.Release{Version: "0.1.11"}}
	u.self, _ = os.Stat(exe)

	u.check()
	u.checkByClock()
	u.recheck(true)
	u.freshen()
	if asset, state := u.PushAsset(); asset != "" || state.State != "unsupported" {
		t.Fatalf("pinned build accepted a remote push: %q %+v", asset, state)
	}
	if err := u.TakePush(t.Context(), nil); err == nil {
		t.Fatal("pinned build installed a pushed update")
	}
	if result := u.updateAsked("0.1.9999"); result.State != "unsupported" || result.Why != "source" {
		t.Fatalf("remote update request on pinned build: %+v", result)
	}
	if n := asked.Load(); n != 0 {
		t.Fatalf("the feed was asked %d times", n)
	}
	j := u.json()
	if j.State != "source" || !j.Pinned || j.Latest != "" {
		t.Fatalf("%+v", j)
	}
	if u.install(true) {
		t.Error("a staged upstream release was installed")
	}
	if _, err := os.Stat(exe); err != nil {
		t.Errorf("the running program went: %v", err)
	}
}
