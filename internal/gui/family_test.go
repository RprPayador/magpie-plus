package gui

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	"github.com/yetone/magpie/internal/settings"
	"github.com/yetone/magpie/internal/testenv"
	"github.com/yetone/magpie/internal/usage"
)

func TestFamilySetupConsent(t *testing.T) {
	home := sandboxHome(t)
	if err := settings.SetSessionReads(func(*settings.SessionReads) *settings.SessionReads {
		return &settings.SessionReads{Agents: map[string]bool{"codex": true}}
	}); err != nil {
		t.Fatal(err)
	}
	sessions.Reset()
	t.Cleanup(sessions.Reset)
	service, err := family.NewServer([]byte(`[{"name":"family","members":[{"name":"guest"}],"viewers":["`+strings.Repeat("1", 64)+`"]}]`), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(service)
	defer server.Close()
	previousLogin, previousTray, previousSet := familyLogin, familyTray, setFamilyTray
	t.Cleanup(func() { familyLogin, familyTray, setFamilyTray = previousLogin, previousTray, previousSet })
	const login = "guest@example.invalid"
	familyLogin = func() string { return login }
	tray, available := false, true
	familyTray = func() (bool, bool) { return tray, available }
	setFamilyTray = func(on bool) error { tray = on; return nil }
	invite, err := service.Invite("family", "guest", login, false)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	familyArtifact(mux, false)
	window := ownWindow(noFramedAPI(mux))
	post := func(path, body string, expected int) string {
		t.Helper()
		req := httptest.NewRequest("POST", "http://wails.localhost/api/artifacts/family/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://wails.localhost")
		answer := httptest.NewRecorder()
		window.ServeHTTP(answer, req)
		if answer.Code != expected || strings.Contains(answer.Body.String(), login) || strings.Contains(answer.Body.String(), invite) {
			t.Fatalf("unexpected %s response, code %d", path, answer.Code)
		}
		return answer.Body.String()
	}
	body := `{"server":"` + server.URL + `","invite":"` + invite + `","options":{"desktop":true,"tray":true}}`
	post("join", body, 403)
	if _, err := os.Stat(filepath.Join(home, ".magpie-family.json")); !os.IsNotExist(err) || tray || sessions.Reads("antigravity") {
		t.Fatal("changed settings or consumed invite before consent")
	}
	body = strings.Replace(body, "{", `{"consent":true,`, 1)
	familyLogin = func() string { return "other@example.invalid" }
	post("join", body, 403)
	familyLogin = func() string { return login }
	if !strings.Contains(post("join", body, 200), `"configured":true`) || !tray || !sessions.Reads("antigravity") ||
		sessions.Reads("agy") || !sessions.Reads("codex") || sessions.Reads("claude") {
		t.Fatal("enrollment did not preserve the chosen permissions")
	}
	if !strings.Contains(post("manage", `{"action":"status"}`, 200), `"matched":true`) {
		t.Fatal("missing local verification")
	}
	available = false
	post("manage", `{"action":"configure","options":{"tray":false}}`, 409)
	if !tray {
		t.Fatal("changed another installation's tray")
	}
	available = true
	post("manage", `{"action":"configure","options":{"cli":true,"tray":false}}`, 200)
	if tray || !sessions.Reads("agy") || !sessions.Reads("antigravity") || sessions.Reads("claude") {
		t.Fatal("could not add CLI consent independently")
	}
	post("manage", `{"action":"stop"}`, 200)
	post("manage", `{"action":"configure","options":{"tray":true}}`, 409)
	if tray || !strings.Contains(post("manage", `{"action":"status"}`, 200), `"uploading":false`) {
		t.Fatal("stop did not take effect")
	}
}

func TestFamilyExistingWeb(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)
	dir := t.TempDir()
	manager, err := family.NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(manager)
	defer server.Close()
	keyBytes, err := os.ReadFile(filepath.Join(dir, "admin.key"))
	if err != nil {
		t.Fatal(err)
	}
	admin := string(keyBytes)
	view := sha256.Sum256([]byte("family-view:" + admin))
	const origin = "http://192.0.2.10:7863"
	const peer = "192.0.2.10"
	const cookie = "test-magpie-web-cookie"
	config := map[string]string{"server": server.URL, "admin": admin, "view": hex.EncodeToString(view[:])}
	save := func() {
		data, err := json.Marshal(config)
		if err != nil || os.WriteFile(filepath.Join(home, ".magpie-family.json"), data, 0600) != nil {
			t.Fatal("settings")
		}
	}
	save()
	mux := http.NewServeMux()
	artifactRoutes(mux, true)
	handler := webServed("3430", cookie, "", nil, mux)
	request := func(path, body, fault string) *httptest.ResponseRecorder {
		method := http.MethodGet
		if body != "" {
			method = http.MethodPost
		}
		req := httptest.NewRequest(method, origin+"/api/artifacts"+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:43210"
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Real-IP", peer)
		req.Header.Set("X-Forwarded-For", peer)
		if fault != "anonymous" {
			req.AddCookie(&http.Cookie{Name: "magpie_web_3430", Value: cookie})
		}
		switch fault {
		case "remote":
			req.RemoteAddr = "203.0.113.8:3210"
		case "untrusted":
			req.Header.Set("X-Real-IP", "203.0.113.8")
		case "forwarded":
			req.Header.Set("X-Forwarded-For", peer+", 203.0.113.8")
		case "duplicate":
			req.Header.Add("X-Real-IP", peer)
		case "host":
			req.Host = "other.invalid"
		case "origin":
			req.Header.Set("Origin", "https://other.invalid")
		case "missing":
			req.Header.Del("Origin")
		case "cross":
			req.Header.Set("Sec-Fetch-Site", "cross-site")
		}
		rw := httptest.NewRecorder()
		handler.ServeHTTP(rw, req)
		if strings.Contains(rw.Body.String(), admin) || strings.Contains(rw.Body.String(), config["view"]) {
			t.Fatal("private credential exposed")
		}
		return rw
	}
	const list = `{"request":{"action":"list"}}`
	for _, action := range []string{"status", "configure", "refresh", "sync"} {
		if request("/family/manage", `{"action":"`+action+`"}`, "").Code != 403 {
			t.Fatalf("proxy accepted local %s", action)
		}
	}
	if request("/family/admin", list, "").Code != 403 {
		t.Fatal("unconfigured proxy gained access")
	}
	config["webOrigin"], config["webPeer"] = origin, peer
	save()
	entry := request("", "", "").Body.String()
	if !strings.Contains(entry, `"family":true`) || !strings.Contains(entry, `"familyAdmin":true`) || strings.Contains(entry, "familyJoin") {
		t.Fatalf("owner entry missing or allows enrollment: %s", entry)
	}
	if res := request("/family/admin", list, ""); res.Code != 200 || !strings.Contains(res.Body.String(), `"revision":0`) {
		t.Fatalf("owner desk: %d", res.Code)
	}
	if res := request("/family/agent/overview", "", ""); res.Code != 200 || !strings.Contains(res.Body.String(), `"apiVersion":"v1"`) {
		t.Fatalf("owner agent overview proxy: %d %s", res.Code, res.Body.String())
	}
	if res := request("/family/agent/overview?token=bad", "", ""); res.Code != 401 {
		t.Fatalf("agent proxy accepted secret in query: %d", res.Code)
	}
	if res := request("/family", "", "missing"); res.Code != 200 || !strings.Contains(res.Body.String(), "创建家庭组") {
		t.Fatalf("owner setup: %d", res.Code)
	}
	for _, fault := range []string{"anonymous", "remote", "untrusted", "forwarded", "duplicate", "host", "origin", "cross", "missing"} {
		if res := request("/family/admin", list, fault); res.Code != 401 && res.Code != 403 {
			t.Fatalf("desk accepted %s: %d", fault, res.Code)
		}
		if fault != "missing" && request("/family/agent/overview", "", fault).Code == 200 {
			t.Fatalf("agent proxy accepted %s", fault)
		}
		if fault != "missing" && request("/family", "", fault).Code == 200 {
			t.Fatalf("report accepted %s", fault)
		}
	}
	for path, body := range map[string]string{
		"/family/manage": `{"action":"stop"}`, "/family/join": `{}`,
		"/family/sync-orca-quotas": `{}`,
		"/family/admin?extra=1":    list, "/family/admin": `{"server":"https://evil.invalid","key":"another","request":{"action":"list"}}`,
	} {
		if res := request(path, body, ""); res.Code != 403 {
			t.Fatalf("proxy accepted %s: %d", path, res.Code)
		}
	}
	delete(config, "admin")
	save()
	if request("/family/admin", list, "").Code != 403 || request("/family/agent/overview", "", "").Code != 403 || request("/family/refresh-all-quotas", "{}", "").Code != 403 || strings.Contains(request("", "", "").Body.String(), `"familyAdmin":true`) {
		t.Fatal("viewer gained administration")
	}
}

func TestFamilyRefreshAllQuotasUsesVPSOnly(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)
	dir := t.TempDir()
	homesDir := t.TempDir()
	manager, err := family.NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}

	var vpsCalls atomic.Int32
	owner := "owner1@example.invalid"
	refresher := family.NewVPSRefresher(family.VPSRefresherConfig{
		AgyBin:         "agy",
		HomesDir:       homesDir,
		ManualCooldown: 3 * time.Minute,
		UsageCooldown:  15 * time.Minute,
		MinJitter:      time.Millisecond,
		MaxJitter:      time.Millisecond,
		RunAgy: func(ctx context.Context, bin, homeDir, httpProxy, socksProxy string) ([]byte, error) {
			vpsCalls.Add(1)
			return []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.62,"reset_time":"2026-12-28T08:00:00Z"}]}]}}}`), nil
		},
	}, nil)
	manager.SetVPSRefresher(refresher)

	srv := httptest.NewServer(manager)
	defer srv.Close()

	keyBytes, err := os.ReadFile(filepath.Join(dir, "admin.key"))
	if err != nil {
		t.Fatal(err)
	}
	adminKey := string(keyBytes)
	viewHash := sha256.Sum256([]byte("family-view:" + adminKey))
	writeConfig := func(serverURL string) {
		t.Helper()
		cfg, _ := json.Marshal(map[string]string{
			"server": serverURL,
			"admin":  adminKey,
			"view":   hex.EncodeToString(viewHash[:]),
		})
		if err := os.WriteFile(filepath.Join(home, ".magpie-family.json"), cfg, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig(srv.URL)

	ownerCopy := owner
	if _, err := family.Admin(t.Context(), "", "", family.AdminRequest{
		Action:     "create",
		Name:       "Family-A",
		OwnerEmail: &ownerCopy,
	}); err != nil {
		t.Fatal(err)
	}

	prevHasLocal := familylocal.HasLocalQuotaSources
	prevWait := familyRefreshWaitWindow
	prevPoll := familyRefreshPollInterval
	t.Cleanup(func() {
		familylocal.HasLocalQuotaSources = prevHasLocal
		familyRefreshWaitWindow = prevWait
		familyRefreshPollInterval = prevPoll
	})
	var localSourceCalls atomic.Int32
	familylocal.HasLocalQuotaSources = func() bool {
		localSourceCalls.Add(1)
		return true
	}
	familyRefreshWaitWindow = 2 * time.Second
	familyRefreshPollInterval = 20 * time.Millisecond

	mux := http.NewServeMux()
	familyArtifact(mux, false)
	window := ownWindow(noFramedAPI(mux))
	postLocal := func(path string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://wails.localhost/api/artifacts/family/"+path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://wails.localhost")
		rw := httptest.NewRecorder()
		window.ServeHTTP(rw, req)
		if rw.Code != http.StatusOK {
			t.Fatalf("%s returned status %d: %s", path, rw.Code, rw.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rw.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s invalid json %q: %v", path, rw.Body.String(), err)
		}
		return out
	}

	// 1. Unauthenticated on VPS: must return unauthenticated guidance immediately
	// without falling back to local WSL/Orca RefreshAllQuotas.
	unauthRes := postLocal("refresh-all-quotas")
	if unauthRes["ok"] != true || unauthRes["vps"] != true || unauthRes["unauthenticated"] != true {
		t.Fatalf("expected VPS unauthenticated response, got %+v", unauthRes)
	}
	if localSourceCalls.Load() != 0 || vpsCalls.Load() != 0 {
		t.Fatalf("expected zero local/vps calls when unauthenticated, got local=%d vps=%d", localSourceCalls.Load(), vpsCalls.Load())
	}

	// 2. Provision owner credential on VPS: refresh-all-quotas executes through
	// server-side VPSRefresher and completes without touching local sources.
	credDir := filepath.Join(homesDir, family.OwnerHomeKey(owner), ".gemini", "antigravity-cli")
	if err := os.MkdirAll(credDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(credDir, "antigravity-oauth-token"), []byte(`{"token":"ok"}`), 0600); err != nil {
		t.Fatal(err)
	}
	liveRes := postLocal("refresh-all-quotas")
	if err := refresher.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if liveRes["ok"] != true || liveRes["vps"] != true || liveRes["completed"] != true {
		t.Fatalf("expected completed VPS refresh response, got %+v", liveRes)
	}
	if vpsCalls.Load() != 1 || localSourceCalls.Load() != 0 {
		t.Fatalf("expected 1 VPS call and 0 local calls, got vps=%d local=%d", vpsCalls.Load(), localSourceCalls.Load())
	}

	// 3. Immediate second click hits VPS anti-risk cooldown with zero local fallback.
	coolRes := postLocal("refresh-all-quotas")
	if coolRes["ok"] != true || coolRes["vps"] != true || coolRes["cooldown"] != true {
		t.Fatalf("expected VPS cooldown response, got %+v", coolRes)
	}
	if vpsCalls.Load() != 1 || localSourceCalls.Load() != 0 {
		t.Fatalf("expected cooldown to avoid extra calls, got vps=%d local=%d", vpsCalls.Load(), localSourceCalls.Load())
	}

	// 4. Upstream server failure returns clean VPS error without local WSL/Orca fallback.
	srv.Close()
	failRes := postLocal("refresh-all-quotas")
	if failRes["ok"] != false || failRes["failed"] != true || failRes["vps"] != true {
		t.Fatalf("expected clean VPS failure without local fallback, got %+v", failRes)
	}
	if localSourceCalls.Load() != 0 {
		t.Fatalf("upstream failure must not fall back to local RefreshAllQuotas, localCalls=%d", localSourceCalls.Load())
	}
}

func TestFamilyArtifact(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)
	t.Setenv("ORCA_USER_DATA_PATH", "")
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	catalog.Reset()
	t.Cleanup(catalog.Reset)
	if err := os.MkdirAll(filepath.Dir(catalog.CachePath()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalog.CachePath(), []byte(`{"anthropic":{"id":"anthropic","models":{"claude-sonnet-4-6":{"id":"claude-sonnet-4-6","cost":{"input":3,"output":15,"cache_read":0.3}}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	key := func() string {
		var raw [32]byte
		rand.Read(raw[:])
		return hex.EncodeToString(raw[:])
	}
	hash := func(value string) string {
		sum := sha256.Sum256([]byte(value))
		return hex.EncodeToString(sum[:])
	}
	viewer, empty := key(), key()
	config := `[{"name":"晴空家庭","members":[{"name":"小林"},{"name":"阿澄"}],"viewers":["` + hash(viewer) + `"]},
		{"name":"海风家庭","members":[{"name":"小禾"}],"viewers":["` + hash(empty) + `"]}]`
	service, err := family.NewServer([]byte(config), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var clock atomic.Int64
	service.Now = func() time.Time { return time.UnixMilli(clock.Load()) }
	srv := httptest.NewServer(service)
	defer srv.Close()
	bindings := map[string]string{}
	load := func(upload, view string) family.Client {
		data, _ := json.Marshal(map[string]string{"server": srv.URL, "upload": upload, "view": view, "binding": bindings[upload]})
		if err := os.WriteFile(filepath.Join(home, ".magpie-family.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
		client, err := family.Load()
		if err != nil {
			t.Fatal(err)
		}
		return client
	}
	now := time.Now().Truncate(time.Second)
	normal := now.Add(-4 * time.Hour)
	early := now.Add(-90 * time.Minute)
	former := normal.Add(family.Week)
	current := early.Add(family.Week)
	logins := []string{"owner@example.invalid", "guest@example.invalid"}
	var uploads []string
	clock.Store(normal.Add(-8 * 24 * time.Hour).UnixMilli())
	for index, name := range []string{"小林", "阿澄"} {
		invite, err := service.Invite("晴空家庭", name, logins[index], true)
		if err != nil || family.Join(t.Context(), srv.URL, invite, logins[index]) != nil {
			t.Fatal("could not redeem invitation")
		}
		raw, err := os.ReadFile(filepath.Join(home, ".magpie-family.json"))
		var config struct{ Upload, Binding string }
		if err != nil || json.Unmarshal(raw, &config) != nil || config.Upload == "" {
			t.Fatal("no upload grant")
		}
		uploads = append(uploads, config.Upload)
		bindings[config.Upload] = config.Binding
	}
	owner, guest := uploads[0], uploads[1]
	clock.Store(now.Add(10 * time.Second).UnixMilli())
	oldLogin := familyLogin
	familyLogin = func() string { return "join@example.invalid" }
	t.Cleanup(func() { familyLogin = oldLogin })
	const pool = "Claude & GPT"
	line := provider.QuotaWindow{Name: "7 days", Pool: pool}
	points := []provider.QuotaPoint{
		{At: normal.Add(-time.Minute), ResetsAt: &normal, Left: 5},
		{At: early.Add(-time.Minute), ResetsAt: &former, Left: 10},
	}
	history, _ := json.Marshal(map[string]map[string][]provider.QuotaPoint{
		"agy-cli|" + logins[0]: {line.LineName(): points},
		"agy-cli|" + logins[1]: {line.LineName(): points},
	})
	if err := provider.MergeQuotaHistory(history, now); err != nil {
		t.Fatal(err)
	}
	oldCalls := usage.LogCalls
	t.Cleanup(func() { usage.LogCalls = oldCalls })
	const model = "claude-sonnet-4-6"
	if err := usage.KeepShared(usage.SharedDay{Computer: "aaaabbbbccccdddd", Name: "foreign", Day: now.Local().Format(time.DateOnly), Calls: []usage.SharedCall{{Record: usage.Record{Time: now, Input: 999999, Provider: "agy-cli", Model: model}}}}); err != nil {
		t.Fatal(err)
	}
	for _, record := range []usage.Record{
		{Time: now, Source: usage.SourceReported, Input: 900000},
		{Time: now, Via: "forwarded", Input: 900000},
		{Time: now, Device: "other-device", Input: 900000},
		{Time: now, Rejected: true, Input: 900000},
	} {
		record.Provider, record.Model = "agy-cli", model
		usage.Append(record)
	}
	usage.Append(usage.Record{Time: now, Agent: "agy", Provider: "claude", Model: model, Input: 900000})
	var latest []family.Snapshot
	for index, token := range []string{owner, guest} {
		client := load(token, "")
		login := logins[index]
		permit, err := client.Check(t.Context(), login, now)
		if err != nil {
			t.Fatal(err)
		}
		calls := []sessions.Call{
			{Time: now, Agent: "claude", Model: model, Tokens: sessions.Tokens{Input: 900000}},
			{Time: now, Agent: "agy", Upstream: "other", Model: model, Tokens: sessions.Tokens{Input: 900000}},
		}
		add := func(at time.Time, weight int) {
			record := usage.Record{Time: at, ClientIP: "127.0.0.1", Agent: []string{"agy", "orchestrator"}[index], Provider: "agy-cli", ProviderAccount: login,
				Status: 200, RouteID: int64(1000*index + len(calls)), Model: model, Input: 10000 * weight, Output: 3000 * weight, CacheRead: 50000 * weight}
			usage.Append(record)
			usage.Append(record)
			calls = append(calls, sessions.Call{Time: at, Agent: []string{"agy", "antigravity"}[index], Session: "private-session", Model: model, Reasoning: 1500, Tokens: sessions.Tokens{Input: 10000 * weight, Output: 3000 * weight, CacheRead: 50000 * weight}})
		}
		add(normal.Add(-family.Week-time.Hour), 1)
		add(normal.Add(-time.Hour), 100)
		add(normal, 20)
		add(early.Add(-time.Millisecond), 10)
		for call := range 38 {
			add(early.Add(time.Duration(call)*time.Minute), 2-index)
		}
		if index == 1 {
			usage.Append(usage.Record{Time: now.Add(-10 * time.Minute), ClientIP: "::1", Agent: "agy", Provider: "agy-cli", ProviderAccount: login,
				Model: "unpriced-model", Status: 200, RouteID: 5000, Input: 20000})
			calls = append(calls, sessions.Call{Time: now.Add(-10 * time.Minute), Agent: "agy", Model: "unpriced-model", Tokens: sessions.Tokens{Input: 20000}})
		}
		usage.LogCalls = func(time.Time) []sessions.Call { return calls }
		read := now.Add(time.Duration(index-2) * time.Minute)
		reset := now.Add(3 * time.Hour)
		cards := []provider.SubscriptionQuota{
			{Provider: "agy-cli", User: login, ReadAt: &read, Windows: []provider.QuotaWindow{
				{Name: "private", Model: model, Family: "Claude", Pool: pool},
				{Name: "private", Model: "unpriced-model", Family: "Gemini", Pool: "Gemini"},
				{Name: "5 hours", Pool: pool, Aside: true, Used: float64(30 + index*60), ResetsAt: &reset},
				{Name: "7 days", Pool: pool, Aside: true, Used: float64(58 + index*2), ResetsAt: &current},
				{Name: "7 days", Pool: "Gemini", Aside: true, Used: 20, ResetsAt: &former},
				{Name: "private", Text: true},
			}},
			{Provider: "agy-cli", User: "private-remote", From: "remote", Windows: []provider.QuotaWindow{{Name: "Weekly", Used: 100}}},
			{Provider: "codex", User: "private-other", Windows: []provider.QuotaWindow{{Name: "Weekly", Used: 100}}},
		}
		for _, stage := range []struct {
			read, end time.Time
			used      float64
		}{{normal.Add(-time.Minute), normal, 95}, {early.Add(-time.Minute), former, 90}} {
			previous := cards[0]
			previous.ReadAt = &stage.read
			previous.Windows = []provider.QuotaWindow{cards[0].Windows[0], {Name: "7 days", Pool: pool, Aside: true, Used: stage.used, ResetsAt: &stage.end}}
			snap := familylocal.Collect(permit, login, stage.read, []provider.SubscriptionQuota{previous})
			if err := client.Upload(t.Context(), snap); err != nil {
				t.Fatal(err)
			}
		}
		cards = append(cards, cards[0])
		snap := familylocal.Collect(permit, login, now, cards)
		data, _ := json.Marshal(snap)
		if bytes.Contains(data, []byte("private")) || len(snap.Windows) != 2 || len(snap.Windows[0].Codes) != 1 || snap.Windows[1].Unpriced != index ||
			len(snap.Windows[0].Models) == 0 || snap.Windows[0].Models[0].Model != model ||
			(index == 1 && (len(snap.Windows[1].Models) != 1 || snap.Windows[1].Models[0].Model != "unpriced-model" || snap.Windows[1].Models[0].Unpriced != 1)) {
			t.Fatalf("unexpected local snapshot: %d windows (%+v)", len(snap.Windows), snap.Windows)
		}
		if math.Abs(snap.Windows[0].USD()-3.42*float64(2-index)) > 1e-9 || len(snap.Windows[0].Previous) != 2 || math.Abs(snap.Windows[0].Previous[0].USD()-2.70) > 1e-9 {
			t.Fatalf("incorrect window amounts %+v", snap.Windows)
		}
		latest = append(latest, snap)
	}
	for index, token := range []string{owner, guest} {
		client := load(token, "")
		for range 2 {
			if err := client.Upload(t.Context(), latest[index]); err != nil {
				t.Fatal(err)
			}
		}
	}
	usage.LogCalls = oldCalls
	result, err := load("", viewer).Report(t.Context())
	if err != nil || len(result.Pools) != 2 {
		t.Fatalf("missing pools %v", err)
	}
	shared := result.Pools[0]
	if math.Abs(shared.Total.USD()-10.26) > 1e-9 || math.Abs(shared.Estimate-17.1) > 1e-9 || len(shared.History) != 2 ||
		math.Abs(shared.History[0].USD()-5.4) > 1e-9 || math.Abs(shared.History[1].USD()-18) > 1e-9 || shared.History[0].Incomplete || shared.History[1].Incomplete ||
		result.Pools[1].Reason != "unpriced" {
		t.Fatalf("incorrect shared report %+v", result)
	}
	t.Logf("same-pool $%.2f at %.0f%% = $%.2f, previous $%.2f and $%.2f", shared.Total.USD(), *shared.Used, shared.Estimate, shared.History[0].USD(), shared.History[1].USD())
	signIn := key()
	page := webPageHandler(t, webHost{func() {}}, nil)
	web := httptest.NewUnstartedServer(nil)
	port := strings.Split(web.Listener.Addr().String(), ":")[1]
	web.Config.Handler = webServed(port, signIn, "", nil, page)
	web.Start()
	defer web.Close()
	defer web.CloseClientConnections()
	address, _ := url.Parse(web.URL)
	request := func(path, remote, origin string, signed bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", web.URL+path, nil)
		req.Host = address.Host
		req.RemoteAddr = remote
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		if signed {
			req.AddCookie(&http.Cookie{Name: "magpie_web_" + port, Value: signIn})
		}
		rw := httptest.NewRecorder()
		web.Config.Handler.ServeHTTP(rw, req)
		return rw
	}
	const route = "/api/artifacts/family"
	const loopback = "127.0.0.1:45678"
	assertDenied := func(rw *httptest.ResponseRecorder) {
		t.Helper()
		if rw.Code != 401 && rw.Code != 403 {
			t.Fatalf("unexpected status %d", rw.Code)
		}
	}
	load(guest, "")
	assertDenied(request(route, loopback, web.URL, true))
	load(owner, viewer)
	assertDenied(request(route, loopback, web.URL, false))
	assertDenied(request(route, loopback, "null", true))
	assertDenied(request(route, "198.51.100.8:45678", web.URL, true))
	native := http.NewServeMux()
	familyArtifact(native, false)
	nativeRequest := func(handler http.Handler, origin string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "http://wails.localhost"+route, nil)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		rw := httptest.NewRecorder()
		handler.ServeHTTP(rw, req)
		return rw
	}
	assertDenied(nativeRequest(native, "http://wails.localhost"))
	window := ownWindow(noFramedAPI(native))
	assertDenied(nativeRequest(window, "null"))
	if result := nativeRequest(window, "http://wails.localhost"); result.Code != http.StatusOK || !strings.Contains(result.Body.String(), "晴空家庭") {
		t.Fatalf("native window route failed, status %d", result.Code)
	}
	if result := request("/api/artifacts?recent=3", loopback, web.URL, true); strings.Contains(result.Body.String(), `"family"`) {
		t.Fatal("family in tray")
	}
	if result := request("/api/artifacts", loopback, web.URL, true); !strings.Contains(result.Body.String(), `"family":true`) {
		t.Fatalf("no family entry, status %d", result.Code)
	}
	rw := request(route, loopback, web.URL, true)
	if rw.Code != 200 || !strings.Contains(rw.Body.String(), "晴空家庭") || strings.Contains(rw.Body.String(), "海风家庭") || strings.Contains(rw.Body.String(), "private") {
		t.Fatalf("wrong family report, status %d", rw.Code)
	}
	for _, secret := range []string{owner, guest, viewer, empty, signIn} {
		if strings.Contains(rw.Body.String(), secret) {
			t.Fatal("secret in page")
		}
	}
	if node := os.Getenv("MAGPIE_FAMILY_TEST_NODE"); node != "" {
		if os.Getenv("MAGPIE_FAMILY_DESK") != "" {
			dir := t.TempDir()
			manager, err := family.NewManaged(dir)
			if err != nil {
				t.Fatal(err)
			}
			desk := httptest.NewServer(manager)
			defer desk.Close()
			secret, err := os.ReadFile(filepath.Join(dir, "admin.key"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(home, ".magpie-family.json")); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			cmd := proc.CommandContext(ctx, node, "testdata/family.cjs", web.URL, "desk")
			payload, _ := json.Marshal(map[string]string{"cookie": signIn, "server": desk.URL, "invite": string(secret)})
			cmd.Stdin = bytes.NewReader(payload)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("desk: %v\n%s", err, output)
			}
			t.Logf("%s", output)
			return
		}
		for _, state := range []struct{ name, view string }{{"dashboard", viewer}, {"empty", empty}, {"denied", guest}, {"conflict", viewer}, {"recovered", viewer}, {"join", empty}} {
			var invite string
			if state.name == "join" {
				invite, err = service.Invite("海风家庭", "小禾", familyLogin(), false)
				if err != nil {
					t.Fatal(err)
				}
			}
			if state.name == "recovered" {
				for step, use := range []float64{80, 0, 20} {
					for index, token := range uploads {
						snap := latest[index]
						snap.At += int64(step + 2)
						window := &snap.Windows[0]
						window.Read = snap.At
						total := []float64{80, 80, 100}[step] * []float64{.6, .4}[index]
						window.Input, window.Output, window.Cache, window.AtRead = total/3, total/2, total/6, total
						*window.Used = use
						if err := load(token, "").Upload(t.Context(), snap); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			if state.name == "conflict" {
				for index, token := range []string{owner, guest} {
					snap := latest[index]
					snap.At++
					window := &snap.Windows[0]
					window.Read = now.UnixMilli()
					window.Input, window.Output, window.Cache, window.AtRead = 2, 3, 1, 6
					*window.Used = float64(65 + index*10)
					if err := load(token, "").Upload(t.Context(), snap); err != nil {
						t.Fatal(err)
					}
				}
			}
			load("", state.view)
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			cmd := proc.CommandContext(ctx, node, "testdata/family.cjs", web.URL, state.name)
			payload, _ := json.Marshal(map[string]string{"cookie": signIn, "invite": invite, "server": srv.URL})
			cmd.Stdin = bytes.NewReader(payload)
			output, err := cmd.CombinedOutput()
			cancel()
			if err != nil {
				t.Fatalf("browser %s: %v\n%s", state.name, err, output)
			}
			t.Logf("%s", output)
			if state.name == "join" {
				joined, err := family.Load()
				if err != nil || joined.CanUpload() || !joined.CanView() {
					t.Fatal("stop retained the uploader or removed viewer")
				}
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
		cmd := proc.CommandContext(ctx, node, "testdata/family-dashboard.cjs")
		output, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("browser family-dashboard: %v\n%s", err, output)
		}
		t.Logf("%s", output)
	}
}

func TestFamilyFrontendNodeSuites(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node executable not found in PATH; skipping zero-dependency frontend JS syntax and logic tests")
	}
	suites := []struct {
		name string
		file string
	}{
		{name: "syntax", file: filepath.Join("testdata", "family-syntax.test.cjs")},
		{name: "family-logic", file: filepath.Join("testdata", "family-logic.test.cjs")},
		{name: "plugin-logic", file: filepath.Join("..", "..", "community-plugins", "family-usage", "panel.logic.test.cjs")},
	}
	for _, suite := range suites {
		t.Run(suite.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			cmd := proc.CommandContext(ctx, node, "--test", suite.file)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s (%s) failed: %v\n%s", suite.name, suite.file, err, output)
			}
		})
	}
}

func TestFamilyPageAlwaysRendersEstimateWithBiasMeta(t *testing.T) {
	if strings.Contains(familyPage, "待计价估值") {
		t.Fatal("family.html must never fall back to blank '待计价估值'")
	}
	for _, want := range []string{
		"暂无历史估值",
		"estimateBasis",
		"estimateBias",
		"estimateNote",
		"est-bias-pill",
		"est-bias-pill.danger",
		"estimate_anomaly",
		"prejoin_pollution",
		"unpriced_gap",
		"audit-banner",
		"family:theme",
		`"gemini-4-carbon": [10, 50, 0.5]`,
		`"gemini-4-helium": [1.5, 7.5, 0.075]`,
		`"gemini-4-hydrogen": [1.5, 7.5, 0.075]`,
		`"gemini-4-argon": [4, 20, 0.2]`,
	} {
		if !strings.Contains(familyPage, want) {
			t.Fatalf("family.html missing expected symbol %q", want)
		}
	}
	for _, forbidden := range []string{
		"carbon-temp-note",
		"calcPoolCarbonTemp",
		"calcMemberCarbonTemp",
	} {
		if strings.Contains(familyPage, forbidden) {
			t.Fatalf("family.html still contains removed temporary carbon counter symbol %q", forbidden)
		}
	}
}

func TestFamilyPagePreservesDataAndScrollOnTransientError(t *testing.T) {
	for _, want := range []string{
		"isValidReportPayload",
		"hasValidData",
		"family:report-update-error",
		"openDrawerByGroup",
		"selectedPoolByGroup",
		"memberFilterByGroup",
		"trendModeByGroup",
		"preserveScroll",
		"restoreScrollInstant",
		"renderErrorEmpty",
	} {
		if !strings.Contains(familyPage, want) {
			t.Fatalf("family.html missing resilience symbol %q", want)
		}
	}
	artifactsJS, err := os.ReadFile(filepath.Join("assets", "plugins", "library", "artifacts.js"))
	if err != nil {
		t.Fatal(err)
	}
	js := string(artifactsJS)
	for _, want := range []string{
		"isValidFamilyReport",
		"softUpdateFamilyReport",
		"familyPollFlight",
		"familyReportSeq",
		"family:report-update-error",
	} {
		if !strings.Contains(js, want) {
			t.Fatalf("artifacts.js missing resilience symbol %q", want)
		}
	}
	// Verify __REPORT__ escapes closing script sequences when embedded in family.html.
	if strings.Contains(familyPage, "if (payload.error === \"denied\") emptyState") {
		t.Fatal("family.html should route errors through renderErrorEmpty")
	}
	// Ensure family.html embeds valid escaping in family.go
	familyGo, err := os.ReadFile("family.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(familyGo), `strings.ReplaceAll(string(data), "</", `+"`<\\/`)") {
		t.Fatal("family.go must escape </ in embedded JSON report")
	}
}

func TestFamilyClipboardProxyAndCommandEscaping(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("node is needed to validate family.html and artifacts.js: ", err)
	}

	// 1. Validate CSS on .vps-auth-cmd code no longer truncates with ellipsis.
	cssStart := strings.Index(familyPage, ".vps-auth-cmd code {")
	if cssStart < 0 {
		t.Fatal("family.html missing .vps-auth-cmd code rule")
	}
	cssEnd := strings.Index(familyPage[cssStart:], "}")
	if cssEnd < 0 {
		t.Fatal("unterminated .vps-auth-cmd code CSS rule")
	}
	cmdCodeCSS := familyPage[cssStart : cssStart+cssEnd+1]
	for _, forbidden := range []string{"text-overflow: ellipsis", "overflow: hidden", "white-space: nowrap"} {
		if strings.Contains(cmdCodeCSS, forbidden) {
			t.Fatalf(".vps-auth-cmd code must not contain %q, got:\n%s", forbidden, cmdCodeCSS)
		}
	}

	// 2. Validate inline <script> syntax in family.html and artifacts.js via node --check.
	scriptTag := "<script>"
	sIdx := strings.Index(familyPage, scriptTag)
	eIdx := strings.LastIndex(familyPage, "</script>")
	if sIdx < 0 || eIdx <= sIdx {
		t.Fatal("could not locate inline <script> in family.html")
	}
	inlineJS := familyPage[sIdx+len(scriptTag) : eIdx]
	checkJS := strings.ReplaceAll(inlineJS, "__REPORT__", "{}")
	tmpDir := t.TempDir()
	familyJSPath := filepath.Join(tmpDir, "family_inline.js")
	if err := os.WriteFile(familyJSPath, []byte(checkJS), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, "--check", familyJSPath).CombinedOutput(); err != nil {
		t.Fatalf("family.html inline script syntax error: %v\n%s", err, out)
	}
	artifactsPath := filepath.Join("assets", "plugins", "library", "artifacts.js")
	if out, err := exec.Command(node, "--check", artifactsPath).CombinedOutput(); err != nil {
		t.Fatalf("artifacts.js syntax error: %v\n%s", err, out)
	}

	// 3. Verify #familyDesk .fd-copy includes synchronous execCommand fallback and selection preservation.
	artifactsBytes, err := os.ReadFile(artifactsPath)
	if err != nil {
		t.Fatal(err)
	}
	artifactsSrc := string(artifactsBytes)
	fdIdx := strings.Index(artifactsSrc, `find(".fd-copy").onclick`)
	if fdIdx < 0 {
		t.Fatal("artifacts.js missing .fd-copy click handler")
	}
	fdBlock := artifactsSrc[fdIdx:min(len(artifactsSrc), fdIdx+900)]
	for _, want := range []string{`document.execCommand("copy")`, "code.select()", "Ctrl+C"} {
		if !strings.Contains(fdBlock, want) {
			t.Fatalf(".fd-copy handler missing %q", want)
		}
	}
	// Ensure #artFrame keeps sandbox="allow-scripts" without weakening isolation.
	if !strings.Contains(artifactsSrc, `f.setAttribute("sandbox", "allow-scripts")`) {
		t.Fatal("artifacts.js must keep #artFrame sandbox=\"allow-scripts\"")
	}

	// 4. Behavioral Node test: extract vpsLoginCmd, copyText/fallbackCopy/showCopyFeedback/copyViaParent,
	//    and artifacts.js saveCapacity family:copy handler, and verify all runtime semantics.
	harness := `
const fs = require("fs");
const assert = require("assert");
const vm = require("vm");
const cp = require("child_process");

const familyJS = fs.readFileSync(process.argv[2], "utf8");
const artifactsJS = fs.readFileSync(process.argv[3], "utf8");
const isUnix = process.argv[4] === "unix";

function extractSlice(src, startMarker, endMarker) {
  const s = src.indexOf(startMarker);
  assert.ok(s >= 0, "missing start marker: " + startMarker);
  const e = src.indexOf(endMarker, s);
  assert.ok(e > s, "missing end marker: " + endMarker);
  return src.slice(s, e);
}

// --- Part A: vpsLoginCmd escaping & control-char stripping ---
const vpsLoginSrc = extractSlice(familyJS, "function vpsLoginCmd(owner)", "function vpsRefreshBadge(report)");
const vpsCtx = vm.createContext({});
vm.runInContext(vpsLoginSrc, vpsCtx);
const { vpsLoginCmd } = vpsCtx;

assert.strictEqual(vpsLoginCmd("owner@example.com"), "family-owner-login -Email 'owner@example.com'");
assert.strictEqual(vpsLoginCmd("  owner+tag@example.com  "), "family-owner-login -Email 'owner+tag@example.com'");
assert.strictEqual(vpsLoginCmd("a\r\nb\x00@example.com"), "family-owner-login -Email 'ab@example.com'");
assert.strictEqual(vpsLoginCmd(""), "");
assert.strictEqual(vpsLoginCmd("\r\n\t\x00  "), "");

const malicious = [
  "a' ; touch /tmp/pwned ; echo '",
  "owner@example.com; whoami",
  "owner@example.com | cat /etc/passwd",
  "$(id)",
  "` + "`id`" + `",
  "foo bar baz",
  "a'b'c\nrm -rf /",
];
for (const payload of malicious) {
  const cmd = vpsLoginCmd(payload);
  assert.ok(cmd.startsWith("family-owner-login -Email '") && cmd.endsWith("'"), "must be single-quoted: " + cmd);
  assert.ok(!/[\r\n\x00]/.test(cmd), "must not contain control chars: " + cmd);
  if (isUnix) {
    // Verify POSIX /bin/sh parses the command into exactly 2 args with zero command execution.
    const binDir = fs.mkdtempSync(require("path").join(require("os").tmpdir(), "fam-cmd-"));
    const stubPath = require("path").join(binDir, "family-owner-login");
    fs.writeFileSync(stubPath, '#!/bin/sh\nprintf "ARGC=%d\\nARG1=%s\\nARG2=%s\\n" "$#" "$1" "$2"\n', { mode: 0o700 });
    try {
      const out = cp.execFileSync("/bin/sh", ["-c", cmd], {
        encoding: "utf8",
        env: { ...process.env, PATH: binDir + ":" + (process.env.PATH || "") },
      });
      assert.ok(out.startsWith("ARGC=2\nARG1=-Email\nARG2="), "unexpected sh tokenization for " + payload + ": " + out);
    } finally {
      fs.rmSync(binDir, { recursive: true, force: true });
    }
  }
}

// --- Part B: copyText, fallbackCopy, showCopyFeedback rapid-click & parent proxy ---
const copySrc = extractSlice(familyJS, "const copyTimers = new WeakMap();", "/* ---- Capacity & Member Limit Editors + Parent Bridge ---- */");
const msgHandlerStart = familyJS.indexOf('window.addEventListener("message", event => {');
const msgHandlerEnd = familyJS.indexOf('if (event.data.type === "family:theme")', msgHandlerStart);
assert.ok(msgHandlerStart >= 0 && msgHandlerEnd > msgHandlerStart, "missing family:copy-result handler");
const msgCopyBlock = familyJS.slice(msgHandlerStart, msgHandlerEnd) + "});";

async function testFamilyCopy() {
  let execResult = false;
  let clipboardImpl = null;
  let messageListener = null;
  let postedToParent = [];
  let timers = [];
  let nextTimerId = 1;

  const fakeParent = {
    postMessage(msg, target) {
      postedToParent.push({ msg, target });
    },
  };
  const ctxObj = {
    Map, WeakMap, Promise, Boolean, String,
    navigator: { get clipboard() { return clipboardImpl; } },
    document: {
      createElement() {
        return {
          value: "",
          style: {},
          setAttribute() {},
          focus() {},
          select() {},
          setSelectionRange() {},
          remove() {},
        };
      },
      body: { append() {} },
      execCommand(cmd) {
        assert.strictEqual(cmd, "copy");
        return execResult;
      },
    },
    setTimeout(fn, ms) {
      const id = nextTimerId++;
      timers.push({ id, fn, ms, cleared: false });
      return id;
    },
    clearTimeout(id) {
      const t = timers.find(x => x.id === id);
      if (t) t.cleared = true;
    },
    addEventListener(ev, fn) {
      if (ev === "message") messageListener = fn;
    },
  };
  ctxObj.window = ctxObj;
  ctxObj.parent = ctxObj; // standalone initially
  const ctx = vm.createContext(ctxObj);
  vm.runInContext(copySrc + "\n" + msgCopyBlock, ctx);

  function makeBtn(label) {
    return { textContent: label, title: "", dataset: {} };
  }

  // 1. Standalone: execCommand returns false -> must NOT claim "已复制"
  execResult = false;
  let btn = makeBtn("复制");
  let ok = await ctx.copyText("hello", btn);
  assert.strictEqual(ok, false);
  assert.strictEqual(btn.textContent, "复制失败，请手动选中复制");
  assert.strictEqual(btn.dataset.origLabel, "复制");

  // 2. Standalone: execCommand returns true + rapid double click within 1.4s restores origLabel
  execResult = true;
  btn = makeBtn("复制");
  timers = [];
  assert.strictEqual(await ctx.copyText("hello", btn), true);
  assert.strictEqual(btn.textContent, "已复制");
  assert.strictEqual(btn.dataset.origLabel, "复制");
  const firstTimer = timers[timers.length - 1];
  // Second click before first timer fires:
  assert.strictEqual(await ctx.copyText("hello", btn), true);
  assert.strictEqual(firstTimer.cleared, true, "rapid click must clear previous timer");
  assert.strictEqual(btn.dataset.origLabel, "复制", "rapid click must not overwrite origLabel");
  assert.strictEqual(btn.textContent, "已复制");
  // Fire latest timer -> restores original label
  timers[timers.length - 1].fn();
  assert.strictEqual(btn.textContent, "复制");

  // 3. Embedded iframe: routes via family:copy -> family:copy-result (ok: true)
  ctxObj.parent = fakeParent;
  postedToParent = [];
  timers = [];
  btn = makeBtn("复制");
  const p1 = ctx.copyText("cmd-1", btn);
  assert.strictEqual(postedToParent.length, 1);
  assert.strictEqual(postedToParent[0].msg.type, "family:copy");
  assert.strictEqual(postedToParent[0].msg.text, "cmd-1");
  messageListener({ source: fakeParent, data: { type: "family:copy-result", id: postedToParent[0].msg.id, ok: true } });
  assert.strictEqual(await p1, true);
  assert.strictEqual(btn.textContent, "已复制");

  // 4. Embedded iframe: parent returns ok: false and local fallback returns false -> failure hint
  execResult = false;
  postedToParent = [];
  btn = makeBtn("复制");
  const p2 = ctx.copyText("cmd-2", btn);
  assert.strictEqual(postedToParent.length, 1);
  messageListener({ source: fakeParent, data: { type: "family:copy-result", id: postedToParent[0].msg.id, ok: false } });
  assert.strictEqual(await p2, false);
  assert.strictEqual(btn.textContent, "复制失败，请手动选中复制");

  // 5. Embedded iframe: parent timeout gracefully degrades without hanging
  execResult = false;
  postedToParent = [];
  timers = [];
  btn = makeBtn("复制");
  const p3 = ctx.copyText("cmd-3", btn);
  assert.strictEqual(postedToParent.length, 1);
  // Trigger copyViaParent timeout timer
  const timeoutTimer = timers.find(t => !t.cleared && t.ms === 800);
  assert.ok(timeoutTimer, "expected 800ms timeout timer");
  timeoutTimer.fn();
  assert.strictEqual(await p3, false);
  assert.strictEqual(btn.textContent, "复制失败，请手动选中复制");
}

// --- Part C: artifacts.js saveCapacity family:copy origin/source validation ---
const hostCopySrc = extractSlice(artifactsJS, "  const MAX_FAMILY_COPY_LEN = 4096;", '    if (event.data?.type === "family:refresh")');

async function testHostProxy() {
  let replies = [];
  let clipboardWrites = [];
  let clipboardShouldFail = false;
  let execCopyResult = true;
  const familyObj = { id: "builtin:family" };
  const frameWin = {
    postMessage(msg, target) {
      replies.push({ msg, target });
    },
  };
  const fakeFrame = { isConnected: true, contentWindow: frameWin };
  const hostCtxObj = {
    Boolean, String,
    main: {
      isConnected: true,
      hidden: false,
      querySelector(sel) {
        return sel === "#artStage > #artFrame[sandbox][srcdoc]" ? fakeFrame : null;
      },
    },
    family: familyObj,
    activeItem: () => familyObj,
    navigator: {
      clipboard: {
        async writeText(t) {
          if (clipboardShouldFail) throw new Error("denied");
          clipboardWrites.push(t);
        },
      },
    },
    document: {
      createElement() {
        return {
          value: "",
          style: {},
          setAttribute() {},
          focus() {},
          select() {},
          setSelectionRange() {},
          remove() {},
        };
      },
      body: { append() {} },
      execCommand() { return execCopyResult; },
    },
  };
  const hostCtx = vm.createContext(hostCtxObj);
  vm.runInContext(hostCopySrc + "\n  }\n  globalThis.saveCapacity = saveCapacity;", hostCtx);

  // Wrong origin -> ignored
  await hostCtx.saveCapacity({ origin: "https://evil.example", source: frameWin, data: { type: "family:copy", id: 1, text: "abc" } });
  assert.strictEqual(replies.length, 0);
  assert.strictEqual(clipboardWrites.length, 0);

  // Wrong source -> ignored
  await hostCtx.saveCapacity({ origin: "null", source: {}, data: { type: "family:copy", id: 2, text: "abc" } });
  assert.strictEqual(replies.length, 0);
  assert.strictEqual(clipboardWrites.length, 0);

  // Overlong text -> rejected with ok: false
  await hostCtx.saveCapacity({ origin: "null", source: frameWin, data: { type: "family:copy", id: 3, text: "x".repeat(5000) } });
  assert.deepStrictEqual({ ...replies[0].msg }, { type: "family:copy-result", id: 3, ok: false });
  assert.strictEqual(clipboardWrites.length, 0);

  // Valid request with clipboard.writeText succeeding
  replies = [];
  await hostCtx.saveCapacity({ origin: "null", source: frameWin, data: { type: "family:copy", id: 4, text: "family-owner-login -Email 'a@b.com'" } });
  assert.deepStrictEqual(clipboardWrites, ["family-owner-login -Email 'a@b.com'"]);
  assert.deepStrictEqual({ ...replies[0].msg }, { type: "family:copy-result", id: 4, ok: true });

  // Clipboard rejects, hostExecCopy falls back and returns real boolean (true then false)
  clipboardShouldFail = true;
  execCopyResult = true;
  replies = [];
  await hostCtx.saveCapacity({ origin: "null", source: frameWin, data: { type: "family:copy", id: 5, text: "fallback-ok" } });
  assert.deepStrictEqual({ ...replies[0].msg }, { type: "family:copy-result", id: 5, ok: true });

  execCopyResult = false;
  replies = [];
  await hostCtx.saveCapacity({ origin: "null", source: frameWin, data: { type: "family:copy", id: 6, text: "fallback-fail" } });
  assert.deepStrictEqual({ ...replies[0].msg }, { type: "family:copy-result", id: 6, ok: false });
}

Promise.resolve()
  .then(testFamilyCopy)
  .then(testHostProxy)
  .then(() => { console.log("OK"); })
  .catch(err => { console.error(err); process.exit(1); });
`
	harnessPath := filepath.Join(tmpDir, "family_clipboard_test.cjs")
	if err := os.WriteFile(harnessPath, []byte(harness), 0o600); err != nil {
		t.Fatal(err)
	}
	platformFlag := "unix"
	if runtime.GOOS == "windows" {
		platformFlag = "windows"
	}
	out, err := exec.Command(node, harnessPath, familyJSPath, artifactsPath, platformFlag).CombinedOutput()
	if err != nil {
		t.Fatalf("family clipboard/command regression harness failed: %v\n%s", err, out)
	}
}

func TestFamilyMultiSlotManageAndStatus(t *testing.T) {
	home := sandboxHome(t)
	_ = home
	dir := t.TempDir()
	manager, err := family.NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(manager)
	defer srv.Close()

	adminKeyBytes, err := os.ReadFile(filepath.Join(dir, "admin.key"))
	if err != nil {
		t.Fatal(err)
	}
	adminKey := string(adminKeyBytes)

	res, err := family.Admin(t.Context(), srv.URL, adminKey, family.AdminRequest{Action: "list"})
	if err != nil {
		t.Fatal(err)
	}
	fam1, fam2 := "Family-Alpha", "Family-Beta"
	res, err = family.Admin(t.Context(), "", "", family.AdminRequest{Action: "create", Revision: res.Revision, Name: fam1})
	if err != nil {
		t.Fatal(err)
	}
	res, err = family.Admin(t.Context(), "", "", family.AdminRequest{Action: "create", Revision: res.Revision, Name: fam2})
	if err != nil {
		t.Fatal(err)
	}
	const (
		loginA = "alpha-main@example.invalid"
		loginB = "beta-second@example.invalid"
		loginC = "gamma-unbound@example.invalid"
	)
	res, err = family.Admin(t.Context(), "", "", family.AdminRequest{
		Action: "add", Revision: res.Revision, Email: loginA, Family: &fam1,
		Source: "self", Intent: "active", Term: family.Term{Start: "2026-12-01", End: "2027-01-01", Fen: 100},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err = family.Admin(t.Context(), "", "", family.AdminRequest{
		Action: "add", Revision: res.Revision, Email: loginB, Family: &fam2,
		Source: "self", Intent: "active", Term: family.Term{Start: "2026-12-01", End: "2027-01-01", Fen: 100},
	})
	if err != nil {
		t.Fatal(err)
	}
	invA, err := family.Admin(t.Context(), "", "", family.AdminRequest{Action: "invite", Revision: res.Revision, Email: loginA})
	if err != nil {
		t.Fatal(err)
	}
	invB, err := family.Admin(t.Context(), "", "", family.AdminRequest{Action: "invite", Revision: invA.Revision, Email: loginB})
	if err != nil {
		t.Fatal(err)
	}
	_, codeA, _ := strings.Cut(invA.Invite, "#")
	_, codeB, _ := strings.Cut(invB.Invite, "#")

	prevLogin := familyLogin
	t.Cleanup(func() { familyLogin = prevLogin })
	currentLogin := loginA
	familyLogin = func() string { return currentLogin }

	mux := http.NewServeMux()
	familyArtifact(mux, false)
	window := ownWindow(noFramedAPI(mux))

	callAPI := func(method, path, body string, wantCode int) string {
		t.Helper()
		req := httptest.NewRequest(method, "http://wails.localhost/api/artifacts/family"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://wails.localhost")
		rw := httptest.NewRecorder()
		window.ServeHTTP(rw, req)
		if rw.Code != wantCode {
			t.Fatalf("%s %s status=%d want=%d body=%s", method, path, rw.Code, wantCode, rw.Body.String())
		}
		if path != "" {
			for _, rawEmail := range []string{loginA, loginB, loginC} {
				if strings.Contains(rw.Body.String(), rawEmail) {
					t.Fatalf("%s %s leaked raw login %q", method, path, rawEmail)
				}
			}
		}
		return rw.Body.String()
	}

	// 1. Join account A
	callAPI(http.MethodPost, "/join", `{"server":"`+srv.URL+`","invite":"`+codeA+`","consent":true,"options":{}}`, http.StatusOK)

	// 2. Switch to account B and join B without overwriting A
	currentLogin = loginB
	callAPI(http.MethodPost, "/join", `{"server":"`+srv.URL+`","invite":"`+codeB+`","consent":true,"options":{}}`, http.StatusOK)

	// 3. Status while logged in as B shows 2 slots: B active, A standby
	var st struct {
		SignedIn      bool             `json:"signedIn"`
		ActiveBinding string           `json:"activeBinding"`
		ActiveAccount string           `json:"activeAccount"`
		Uploading     bool             `json:"uploading"`
		Matched       bool             `json:"matched"`
		SlotCount     int              `json:"slotCount"`
		Slots         []familySlotView `json:"slots"`
		Sync          struct {
			State string `json:"state"`
		} `json:"sync"`
	}
	rawSt := callAPI(http.MethodPost, "/manage", `{"action":"status"}`, http.StatusOK)
	if err := json.Unmarshal([]byte(rawSt), &st); err != nil {
		t.Fatal(err)
	}
	if !st.SignedIn || !st.Uploading || !st.Matched || st.SlotCount != 2 || len(st.Slots) != 2 {
		t.Fatalf("unexpected dual status for B: %+v", st)
	}
	if st.ActiveBinding != family.LoginBinding(loginB) || st.ActiveAccount == "" {
		t.Fatalf("missing active identity metadata: %+v", st)
	}
	if st.Slots[0].Binding != family.LoginBinding(loginB) || st.Slots[0].State != "active" ||
		st.Slots[1].Binding != family.LoginBinding(loginA) || st.Slots[1].State != "standby" {
		t.Fatalf("unexpected slot ordering/states: %+v", st.Slots)
	}

	// 4. Switch to unbound account C -> matched=false, sync.state=identity, both A & B standby, sync=denied
	currentLogin = loginC
	rawStC := callAPI(http.MethodPost, "/manage", `{"action":"status"}`, http.StatusOK)
	st = struct {
		SignedIn      bool             `json:"signedIn"`
		ActiveBinding string           `json:"activeBinding"`
		ActiveAccount string           `json:"activeAccount"`
		Uploading     bool             `json:"uploading"`
		Matched       bool             `json:"matched"`
		SlotCount     int              `json:"slotCount"`
		Slots         []familySlotView `json:"slots"`
		Sync          struct {
			State string `json:"state"`
		} `json:"sync"`
	}{}
	if err := json.Unmarshal([]byte(rawStC), &st); err != nil {
		t.Fatal(err)
	}
	if !st.SignedIn || !st.Uploading || st.Matched || st.Sync.State != "identity" || len(st.Slots) != 2 {
		t.Fatalf("unexpected unbound status for C: %+v", st)
	}
	for _, s := range st.Slots {
		if s.State != "standby" || s.Active || s.Matched {
			t.Fatalf("expected standby slot for unbound C, got %+v", s)
		}
	}
	if syncRes := callAPI(http.MethodPost, "/manage", `{"action":"sync"}`, http.StatusOK); !strings.Contains(syncRes, `"state":"denied"`) {
		t.Fatalf("expected denied sync for unbound C, got %s", syncRes)
	}

	// 5. GET /api/artifacts/family locally returns both families (admin intact) AND localStatus with 2 slots.
	rawFam := callAPI(http.MethodGet, "", "", http.StatusOK)
	if !strings.Contains(rawFam, "Family-Alpha") || !strings.Contains(rawFam, "Family-Beta") || !strings.Contains(rawFam, `"localStatus"`) {
		t.Fatalf("GET /api/artifacts/family missing admin families or localStatus")
	}

	// 6. Unbind ONLY slot A -> slot B stays, admin stays!
	callAPI(http.MethodPost, "/manage", `{"action":"stop","binding":"`+family.LoginBinding(loginA)+`"}`, http.StatusOK)
	currentLogin = loginB
	rawAfter := callAPI(http.MethodPost, "/manage", `{"action":"status"}`, http.StatusOK)
	if !strings.Contains(rawAfter, `"slotCount":1`) || !strings.Contains(rawAfter, `"matched":true`) || strings.Contains(rawAfter, family.LoginBinding(loginA)) {
		t.Fatalf("single-slot unbind did not preserve slot B only: %s", rawAfter)
	}
	loaded, err := family.Load()
	if err != nil || !loaded.CanAdmin() || !loaded.CanView() || len(loaded.Slots()) != 1 {
		t.Fatalf("single-slot unbind damaged admin/view: %+v err=%v", loaded, err)
	}
}
