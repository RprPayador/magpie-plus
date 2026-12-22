package gui

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/family"
	familylocal "github.com/yetone/magpie/internal/family/local"
	"github.com/yetone/magpie/internal/proc"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/sessions"
	"github.com/yetone/magpie/internal/testenv"
	"github.com/yetone/magpie/internal/usage"
)

func nativeFamilyDB(t *testing.T, dir, session string, at time.Time, ids ...string) {
	nativeFamilyTimedDB(t, dir, session, at, 0, ids...)
}

func nativeFamilyTimedDB(t *testing.T, dir, session string, at time.Time, interval time.Duration, ids ...string) {
	t.Helper()
	store := filepath.Join(dir, "conversations")
	if err := os.MkdirAll(store, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(store, session+".db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE steps(idx INTEGER PRIMARY KEY, metadata BLOB)")
	exec("CREATE TABLE gen_metadata(idx INTEGER PRIMARY KEY, data BLOB)")
	field := func(num int, data []byte) []byte {
		tag := binary.AppendUvarint(nil, uint64(num<<3|2))
		return append(binary.AppendUvarint(tag, uint64(len(data))), data...)
	}
	exec("INSERT INTO gen_metadata VALUES(1,?)", field(1, field(19, []byte("gemini-4-neon-d"))))
	for index, id := range ids {
		usage := binary.AppendUvarint([]byte{16}, 100000)
		usage = binary.AppendUvarint(append(usage, 24), 30000)
		usage = binary.AppendUvarint(append(usage, 40), 1000000)
		usage = append(usage, field(11, []byte(id))...)
		data := field(1, binary.AppendUvarint([]byte{8}, uint64(at.Unix())))
		data = append(data, field(8, binary.AppendUvarint([]byte{8}, uint64(at.Unix()+1)))...)
		data = append(data, field(9, usage)...)
		data = append(data, field(20, []byte{24, 1})...)
		exec("INSERT INTO steps VALUES(?,?)", index, data)
		at = at.Add(interval)
	}
}

func nativeFamilyLog(t *testing.T, dir, file, account string, ids ...string) {
	t.Helper()
	const prefix = "I1212 09:05:22.330498   7340 "
	text := prefix + "server_oauth.go:215] applyAuthResult: email=" + account + ", authMethod=consumer, quotaProject=\r\n"
	for _, id := range ids {
		text += prefix + "http_helpers.go:92] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: trace-id ResponseID: " + id + "\r\n"
	}
	if err := os.MkdirAll(filepath.Join(dir, "log"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "log", file), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestFamilyNativeArtifact(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("ORCA_USER_DATA_PATH", filepath.Join(home, "orca"))
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")
	catalog.Reset()
	t.Cleanup(catalog.Reset)
	if err := os.MkdirAll(filepath.Dir(catalog.CachePath()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalog.CachePath(), []byte(`{"google":{"id":"google","models":{"gemini-4-neon":{"id":"gemini-4-neon","cost":{"input":3,"output":15,"cache_read":0.15}}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	const login = "family@example.invalid"
	const other = "private@example.invalid"
	const model = "gemini-4-neon"
	now := time.Now().Truncate(time.Second)
	start := now.Add(-2 * time.Hour)
	reset := start.Add(family.Week)
	when := start.Add(time.Hour)
	card := provider.SubscriptionQuota{Provider: "antigravity", User: login, ReadAt: &now, Windows: []provider.QuotaWindow{
		{Pool: "Gemini", Name: "7 days", Used: 20, ResetsAt: &reset},
		{Pool: "Gemini", Family: "Gemini", Model: model + "-xhigh"},
	}}
	var random [32]byte
	rand.Read(random[:])
	view := hex.EncodeToString(random[:])
	hash := sha256.Sum256([]byte(view))
	config := []byte(`[{"name":"晴空家庭","members":[{"name":"小林"}],"viewers":["` + hex.EncodeToString(hash[:]) + `"]}]`)
	dir := t.TempDir()
	var server atomic.Pointer[family.Server]
	var clock atomic.Int64
	clock.Store(start.Add(-time.Minute).UnixMilli())
	restart := func() {
		service, err := family.NewServer(config, dir)
		if err != nil {
			t.Fatal(err)
		}
		service.Now = func() time.Time { return time.UnixMilli(clock.Load()) }
		server.Store(service)
	}
	restart()
	var offline atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if offline.Load() {
			rw.WriteHeader(503)
			return
		}
		data, err := io.ReadAll(req.Body)
		metadata := data
		if req.URL.Path == "/v1/usage" {
			metadata = bytes.ReplaceAll(data, []byte(`"model":"`+model+`"`), nil)
		}
		if err != nil || bytes.Contains(data, []byte("@")) || bytes.Contains(metadata, []byte(model)) ||
			bytes.Contains(data, []byte("response-")) || bytes.Contains(data, []byte("private")) {
			t.Error("sensitive metadata in report")
		}
		req.Body = io.NopCloser(bytes.NewReader(data))
		server.Load().ServeHTTP(rw, req)
	}))
	defer srv.Close()
	invite, err := server.Load().Invite("晴空家庭", "小林", login, false)
	if err != nil || os.WriteFile(filepath.Join(home, ".magpie-family.json"), []byte(`{"server":"`+srv.URL+`","view":"`+view+`"}`), 0600) != nil ||
		family.Join(t.Context(), srv.URL, invite, login) != nil {
		t.Fatal("native enrollment")
	}
	clock.Store(now.Add(time.Minute).UnixMilli())
	var collected family.Window
	send := func(offset int) error {
		client, err := family.Load()
		if err != nil {
			t.Fatal(err)
		}
		at := now.Add(time.Duration(offset) * time.Second)
		permit, err := client.Check(t.Context(), login, at)
		if err != nil {
			return err
		}
		snap := familylocal.Collect(permit, login, at, []provider.SubscriptionQuota{card})
		if len(snap.Windows) != 1 {
			t.Fatal("missing native window")
		}
		collected = snap.Windows[0]
		return client.Upload(t.Context(), snap)
	}
	check := func(want float64) family.Pool {
		t.Helper()
		client, err := family.Load()
		if err != nil {
			t.Fatal(err)
		}
		report, err := client.Report(t.Context())
		if err != nil || len(report.Pools) != 1 || report.Pools[0].Total.Unpriced != 0 || math.Abs(report.Pools[0].Total.USD()-want) > 1e-9 {
			t.Fatalf("want $%.2f, got %+v, %v", want, report, err)
		}
		return report.Pools[0]
	}
	screen := func(stage string) {
		node := os.Getenv("MAGPIE_FAMILY_TEST_NODE")
		if node == "" {
			return
		}
		rand.Read(random[:])
		signIn := hex.EncodeToString(random[:])
		web := httptest.NewUnstartedServer(nil)
		port := strings.Split(web.Listener.Addr().String(), ":")[1]
		web.Config.Handler = webServed(port, signIn, "", nil, webPageHandler(t, webHost{func() {}}, nil))
		web.Start()
		defer web.Close()
		defer web.CloseClientConnections()
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		cmd := proc.CommandContext(ctx, node, "testdata/family.cjs", web.URL, stage)
		cmd.Stdin = strings.NewReader(`{"cookie":"` + signIn + `"}`)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", stage, err, output)
		}
	}
	cli := sessions.AgyDir()
	slot := func(chat string) string {
		sum := sha256.Sum256([]byte(chat))
		return filepath.Join(home, "orca", "agy-sessions", hex.EncodeToString(sum[:16]))
	}
	first, second := slot("first"), slot("second")
	const process = "acp-server-20261212_090522-331.log"
	const switched = "acp-server-20261212_100522-332.log"
	for _, dir := range []string{sessions.AntigravityAppDir(), filepath.Join(home, ".gemini", "antigravity-ide")} {
		nativeFamilyDB(t, dir, "unsupported", when, "response-desktop")
		nativeFamilyLog(t, dir, process, login, "response-desktop")
	}
	nativeFamilyDB(t, first, "same-session", when, "response-first", "response-private", "response-unknown", "response-duplicate", "response-wrong-slot")
	nativeFamilyLog(t, first, switched, other, "response-private", "response-duplicate")
	nativeFamilyLog(t, second, switched, login, "response-wrong-slot")
	if err := send(0); err != nil {
		t.Fatal(err)
	}
	check(0)
	screen("native-before")
	nativeFamilyLog(t, first, process, login, "response-first", "response-duplicate")
	nativeFamilyDB(t, first, "parent-copy", when, "response-first")
	nativeFamilyDB(t, second, "another-agent", when, "response-second")
	nativeFamilyLog(t, second, process, login, "response-second")
	nativeFamilyDB(t, cli, "terminal", when, "response-terminal")
	nativeFamilyLog(t, cli, "cli-20261212_090522.log", login, "response-terminal")
	off := func() bool { return true }
	previous := sessions.OwnOff.Swap(&off)
	blocked := sessions.VerifiedAgyCalls(start, now, login)
	sessions.OwnOff.Store(previous)
	if len(blocked) != 0 || len(sessions.VerifiedAgyCalls(when.Add(time.Second), now, login)) != 0 {
		t.Fatal("read disabled or pre-authorization calls")
	}
	if calls := sessions.VerifiedAgyCalls(start, now, other); len(calls) != 1 || calls[0].ResponseID != "response-private" {
		t.Fatal("same conversation attributed to a single account")
	}
	offline.Store(true)
	if send(1) == nil {
		t.Fatal("offline upload")
	}
	restart()
	offline.Store(false)
	for _, offset := range []int{2, 3} {
		if err := send(offset); err != nil {
			t.Fatal(err)
		}
		check(2.70)
	}
	if _, err := os.Stat(usage.Path()); !os.IsNotExist(err) {
		t.Fatal("expected an empty gateway ledger")
	}
	screen("native-after")
	usage.Append(usage.Record{Time: when, ClientIP: "127.0.0.1", Agent: "orchestrator", Provider: "agy-cli", ProviderAccount: login, Status: 200,
		ResponseID: "response-terminal", Model: model, Input: 100000, Output: 30000, CacheRead: 1000000})
	if err := send(4); err != nil {
		t.Fatal(err)
	}
	if pool := check(2.70); pool.Total.Overlap || pool.Total.Retained {
		t.Fatal("exact response ID should settle the overlap")
	}
	standalone := when.Add(15 * time.Minute)
	nativeFamilyDB(t, cli, "additional-call", standalone, "response-additional")
	nativeFamilyLog(t, cli, "cli-20261212_091522.log", login, "response-additional")
	row := usage.Record{Time: standalone, ClientIP: "127.0.0.1", Agent: "agy", Provider: "agy-cli", ProviderAccount: other, Status: 200,
		RouteID: 99, Model: model, Input: 100000, Output: 30000, CacheRead: 1000000}
	usage.Append(row)
	if err := send(5); err != nil {
		t.Fatal(err)
	}
	if check(3.60).Total.Overlap {
		t.Fatal("unrelated account caused a visible warning")
	}
	row.RouteID, row.ProviderAccount = 0, login
	usage.Append(row)
	usage.Append(row)
	if err := send(6); err != nil {
		t.Fatal(err)
	}
	if pool := check(3.60); !pool.Total.Overlap || pool.Total.Retained {
		t.Fatal("anonymous replays must not add dollars or silently disappear")
	}
	row.RouteID = 100
	usage.Append(row)
	if err := send(7); err != nil {
		t.Fatal(err)
	}
	if pool := check(3.60); !pool.Total.Overlap || !pool.Total.Incomplete || pool.Estimate <= 0 || pool.EstimateBasis == family.EstimateBasisAligned || pool.EstimateBias != family.EstimateBiasLow {
		t.Fatal("one-to-one without a shared ID was silently merged")
	}
	row.RouteID, row.Agent = 101, "orchestrator"
	usage.Append(row)
	nativeFamilyDB(t, second, "concurrent", standalone, "response-concurrent")
	nativeFamilyLog(t, second, "acp-server-20261212_091522-339.log", login, "response-concurrent")
	row.RouteID, row.ResponseID = 102, "response-independent"
	usage.Append(row)
	if err := send(8); err != nil {
		t.Fatal(err)
	}
	if pool := check(5.40); !pool.Total.Overlap || pool.Total.Retained {
		t.Fatal("concurrent candidates were silently paired")
	}
	screen("native-ambiguous")
	for _, dir := range []string{first, second} {
		if err := os.Rename(filepath.Join(dir, "log", process), filepath.Join(dir, "log", process+".old")); err != nil {
			t.Fatal(err)
		}
	}
	restart()
	if err := send(9); err != nil {
		t.Fatal(err)
	}
	if pool := check(5.40); math.Abs(collected.USD()-5.40) > 1e-9 || pool.Total.Retained {
		t.Fatal("verified-call ledger should preserve rotated logs without server retention")
	}
	// Clearing the local verified-call ledger simulates an older client / cleared cache:
	// local scan drops to $3.60 while the server still retains $5.40.
	if err := os.Remove(filepath.Join(home, "config", "magpie", "family-verified-calls.json")); err != nil {
		t.Fatal(err)
	}
	if err := send(10); err != nil {
		t.Fatal(err)
	}
	restart()
	if pool := check(5.40); math.Abs(collected.USD()-3.60) > 1e-9 || !pool.Total.Retained || !pool.Total.Incomplete || pool.Estimate <= 0 || pool.EstimateBasis == family.EstimateBasisAligned || pool.EstimateBias != family.EstimateBiasLow {
		t.Fatal("rotation replaced an accepted snapshot")
	}
	screen("native-retained")
	for _, dir := range []string{first, second} {
		path := filepath.Join(dir, "log", process)
		if err := os.Rename(path+".old", path); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	client, err := family.Load()
	if err != nil {
		t.Fatal(err)
	}
	var observer sessions.AgyDesktopObserver
	var events string
	base := when.Add(20 * time.Minute)
	const active = "auth_status_telemetry.go:58] [auth-status] rpc=has_auth_token has_token=true"
	const logout = "auth_status_telemetry.go:58] [auth-status] rpc=has_auth_token has_token=false"
	const response = "http_helpers.go:816] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: trace-id ResponseID: response-desktop-"
	observe := func(offset int, account, event string) {
		t.Helper()
		at := base.Add(time.Duration(offset) * time.Second)
		if event != "" {
			events += "ERROR: logging before google.Init: I" + at.Format("0102 15:04:05.000000") + "   618 " + event + "\r\n"
		}
		if os.WriteFile(filepath.Join(root, "app_storage.json"), []byte(`{"agy.onboarding.lastLoginUsername":"`+account+`"}`), 0600) != nil ||
			os.WriteFile(filepath.Join(root, "logs", "language_server.log"), []byte(events), 0600) != nil {
			t.Fatal("desktop fixture")
		}
		if err := observer.Observe(root, at.Add(2*time.Second), func(email string) bool {
			return email == account && client.LocalPermit(email, at)
		}); err != nil {
			t.Fatal(err)
		}
	}
	nativeFamilyTimedDB(t, sessions.AntigravityAppDir(), "one-chat", base, 10*time.Second,
		"response-desktop-first", "response-desktop-private", "response-desktop-back")
	offline.Store(true)
	observe(-5, login, active)
	observe(0, login, response+"first")
	observe(3, login, logout)
	observe(6, other, active)
	observe(10, other, response+"private")
	observe(13, other, logout)
	observe(16, login, active)
	observe(20, login, response+"back")
	observer = sessions.AgyDesktopObserver{}
	if err := os.Remove(filepath.Join(root, "logs", "language_server.log")); err != nil {
		t.Fatal(err)
	}
	if calls := sessions.VerifiedAgyCalls(base.Add(-time.Minute), now, login); len(calls) != 2 {
		t.Fatalf("expected two desktop calls in one conversation, got %d", len(calls))
	}
	offline.Store(false)
	restart()
	for _, offset := range []int{11, 12} {
		if err := send(offset); err != nil {
			t.Fatal(err)
		}
		if pool := check(7.20); !pool.Total.Retained || !pool.Total.Overlap || math.Abs(collected.USD()-7.20) > 1e-9 {
			t.Fatal("desktop replay lost coverage warnings or changed the local total")
		}
	}
	screen("native-desktop")
	t.Log("empty gateway $2.70 after outage and restart, exact replay $2.70, one possible collision $3.60, two concurrent collisions and a distinct response $5.40, rotated logs $3.60 retained $5.40")
}
