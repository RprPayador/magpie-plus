package local

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/family"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/sessions"
	"github.com/yetone/magpie/internal/settings"
	"github.com/yetone/magpie/internal/testenv"
)

func setupEnrolledFamilyServer(t *testing.T, login string, issuedAt time.Time, onPolicy func(state string)) (*family.Server, *httptest.Server, string) {
	t.Helper()
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	view := hex.EncodeToString(random[:])
	viewSum := sha256.Sum256([]byte(view))
	service, err := family.NewServer([]byte(`[{"name":"Ultra-Test","members":[{"name":"owner"}],"viewers":["`+hex.EncodeToString(viewSum[:])+`"]}]`), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var liveClock atomic.Bool
	service.Now = func() time.Time {
		if liveClock.Load() {
			return time.Now()
		}
		return issuedAt
	}
	invite, err := service.Invite("Ultra-Test", "owner", login, true)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/policy" && req.Body != nil && onPolicy != nil {
			raw, _ := io.ReadAll(req.Body)
			req.Body = io.NopCloser(bytes.NewReader(raw))
			var hello struct {
				State string `json:"state"`
			}
			if json.Unmarshal(raw, &hello) == nil {
				onPolicy(hello.State)
			}
		}
		service.ServeHTTP(rw, req)
	}))
	t.Cleanup(srv.Close)

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".magpie-family.json"), []byte(`{"server":"`+srv.URL+`","view":"`+view+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := family.Join(t.Context(), srv.URL, invite, login); err != nil {
		t.Fatal(err)
	}
	liveClock.Store(true)
	return service, srv, view
}

func TestPartialPoolExpiryTriggersAutoRefreshAndRecoversGemini(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg-config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "xdg-cache"))
	t.Setenv("ORCA_USER_DATA_PATH", "")
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")
	catalog.Reset()
	t.Cleanup(catalog.Reset)
	resetAutoRefreshForTest()
	t.Cleanup(resetAutoRefreshForTest)

	const login = "owner@example.invalid"
	now := time.Now().Truncate(time.Second)
	issuedAt := now.Add(-48 * time.Hour)

	var lastPolicyState atomic.Value
	setupEnrolledFamilyServer(t, login, issuedAt, func(st string) {
		lastPolicyState.Store(st)
	})

	// Record a gemini-4-carbon call after the expired Gemini reset point.
	// 100k in ($1.00) + 10k out ($0.50) = $1.50
	cliDir := sessions.AgyDir()
	writeNativeDualCall(t, cliDir, "conv-carbon.db", "cli-20261227_183000.log", login, "gemini-4-carbon", "resp-carbon-post-reset-1", now.Add(-5*time.Minute), 100_000, 10_000)

	// Frozen card: read 26h ago (still after issuedAt), Gemini 7d expired 1h ago,
	// Claude & GPT 7d still valid for 3 days.
	staleRead := now.Add(-26 * time.Hour)
	expiredGeminiReset := now.Add(-time.Hour)
	validClaudeReset := now.Add(3 * 24 * time.Hour)
	freshGeminiReset := expiredGeminiReset.Add(family.Week)

	var refreshed atomic.Bool
	cards := func(user string, at time.Time) []provider.SubscriptionQuota {
		if !refreshed.Load() {
			return []provider.SubscriptionQuota{{
				Provider: "antigravity",
				User:     user,
				ReadAt:   &staleRead,
				Windows: []provider.QuotaWindow{
					{Name: "7 days", Pool: "Gemini", Used: 66.27, ResetsAt: &expiredGeminiReset, Span: family.Week, Aside: true},
					{Name: "7 days", Pool: "Claude & GPT", Used: 100, ResetsAt: &validClaudeReset, Span: family.Week, Aside: true},
				},
			}}
		}
		freshRead := time.Now().Truncate(time.Second)
		return []provider.SubscriptionQuota{{
			Provider: "antigravity",
			User:     user,
			ReadAt:   &freshRead,
			Windows: []provider.QuotaWindow{
				{Name: "7 days", Pool: "Gemini", Used: 4.9, ResetsAt: &freshGeminiReset, Span: family.Week, Aside: true},
				{Name: "7 days", Pool: "Claude & GPT", Used: 100, ResetsAt: &validClaudeReset, Span: family.Week, Aside: true},
			},
		}}
	}

	identity := func() string { return login }

	// Subcase 1: Without refresh (or if refresh fails), Gemini is expired while Claude & GPT is valid.
	// Must NOT silently report "sent": must return ErrPartialQuota and record state="quota".
	err := syncUsageWith(t.Context(), identity, cards, nil, nil)
	if err != ErrPartialQuota {
		t.Fatalf("expected ErrPartialQuota when Gemini expired and Claude & GPT valid, got %v", err)
	}
	client, err := family.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st := StatusFor(client, login); st.State != "quota" {
		t.Fatalf("expected local sync state=quota on partial expiry, got %+v", st)
	}
	if got, _ := lastPolicyState.Load().(string); got != "quota" {
		t.Fatalf("expected /v1/policy state=quota on partial expiry, got %q", got)
	}

	// Subcase 2: With autoRefresh enabled, syncUsageWith detects the expired Gemini pool,
	// refreshes once, uploads BOTH Gemini (including gemini-4-carbon $1.50) and Claude & GPT,
	// and transitions state to "sent".
	var refreshCalls atomic.Int32
	err = syncUsageWith(t.Context(), identity, cards, nil, func(u string) {
		if u != login {
			t.Errorf("autoRefresh got wrong user %q", u)
		}
		refreshCalls.Add(1)
		refreshed.Store(true)
	})
	if err != nil {
		t.Fatalf("expected nil after auto-refresh recovery, got %v", err)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 autoRefresh call, got %d", got)
	}
	if st := StatusFor(client, login); st.State != "sent" {
		t.Fatalf("expected state=sent after recovery, got %+v", st)
	}
	if got, _ := lastPolicyState.Load().(string); got != "sent" {
		t.Fatalf("expected /v1/policy state=sent after recovery, got %q", got)
	}

	// Verify server report now contains Gemini pool with gemini-4-carbon ($1.50).
	report, err := client.Report(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var foundGemini bool
	for _, pool := range report.Pools {
		if pool.Name == "Gemini" {
			foundGemini = true
			if math.Abs(pool.Total.USD()-1.50) > 1e-4 {
				t.Fatalf("Gemini total USD = %.4f, want 1.50", pool.Total.USD())
			}
			if len(pool.Total.Models) != 1 || pool.Total.Models[0].Model != "gemini-4-carbon" {
				t.Fatalf("expected gemini-4-carbon in Gemini models, got %+v", pool.Total.Models)
			}
		}
	}
	if !foundGemini {
		t.Fatalf("Gemini pool missing from server report after auto-refresh: %+v", report.Pools)
	}
}

func TestAutoRefreshCooldownAndPrivacyBoundaries(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg-config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "xdg-cache"))
	resetAutoRefreshForTest()
	t.Cleanup(resetAutoRefreshForTest)

	const login = "bound@example.invalid"
	const unbound = "other@example.invalid"
	now := time.Now().Truncate(time.Second)
	issuedAt := now.Add(-48 * time.Hour)
	setupEnrolledFamilyServer(t, login, issuedAt, nil)

	expired := now.Add(-time.Minute)
	validReset := now.Add(3 * 24 * time.Hour)
	expiredRead := now.Add(-2 * time.Minute)
	expiredCards := func(user string, at time.Time) []provider.SubscriptionQuota {
		return []provider.SubscriptionQuota{{
			Provider: "antigravity",
			User:     user,
			ReadAt:   &expiredRead,
			Windows: []provider.QuotaWindow{
				{Name: "7 days", Pool: "Gemini", Used: 10, ResetsAt: &expired, Span: family.Week, Aside: true},
				{Name: "7 days", Pool: "Claude & GPT", Used: 100, ResetsAt: &validReset, Span: family.Week, Aside: true},
			},
		}}
	}

	// 1. Unbound account must fail closed with ErrDenied and never call autoRefresh.
	var refreshCalls atomic.Int32
	if err := syncUsageWith(t.Context(), func() string { return unbound }, expiredCards, nil, func(string) {
		refreshCalls.Add(1)
	}); err != family.ErrDenied {
		t.Fatalf("unbound account: got %v, want ErrDenied", err)
	}
	if refreshCalls.Load() != 0 {
		t.Fatalf("unbound account triggered autoRefresh %d times", refreshCalls.Load())
	}

	// 2. When QuotaReads == "asked", background autoRefresh must be skipped.
	cfgPath := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "magpie", "settings.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	rawAsked, _ := json.Marshal(settings.Settings{QuotaReads: "asked"})
	if err := os.WriteFile(cfgPath, rawAsked, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syncUsageWith(t.Context(), func() string { return login }, expiredCards, nil, func(string) {
		refreshCalls.Add(1)
	}); err != ErrPartialQuota {
		t.Fatalf("asked mode: got %v, want ErrPartialQuota", err)
	}
	if refreshCalls.Load() != 0 {
		t.Fatalf("QuotaReads=asked triggered background autoRefresh %d times", refreshCalls.Load())
	}

	// Restore default QuotaReads ("").
	rawDefault, _ := json.Marshal(settings.Settings{})
	if err := os.WriteFile(cfgPath, rawDefault, 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Cooldown: first expired sync triggers autoRefresh once; immediate retry within 5m does NOT re-trigger.
	if err := syncUsageWith(t.Context(), func() string { return login }, expiredCards, nil, func(string) {
		refreshCalls.Add(1)
	}); err != ErrPartialQuota {
		t.Fatalf("first expired sync: got %v, want ErrPartialQuota", err)
	}
	if err := syncUsageWith(t.Context(), func() string { return login }, expiredCards, nil, func(string) {
		refreshCalls.Add(1)
	}); err != ErrPartialQuota {
		t.Fatalf("second expired sync during cooldown: got %v, want ErrPartialQuota", err)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("cooldown broken: expected 1 autoRefresh call, got %d", got)
	}

	// 4. Fresh card (< 15m old, no expired pools) never triggers autoRefresh.
	resetAutoRefreshForTest()
	freshRead := time.Now().Add(-time.Minute)
	freshCards := func(user string, at time.Time) []provider.SubscriptionQuota {
		return []provider.SubscriptionQuota{{
			Provider: "antigravity",
			User:     user,
			ReadAt:   &freshRead,
			Windows: []provider.QuotaWindow{
				{Name: "7 days", Pool: "Gemini", Used: 5, ResetsAt: &validReset, Span: family.Week, Aside: true},
				{Name: "7 days", Pool: "Claude & GPT", Used: 100, ResetsAt: &validReset, Span: family.Week, Aside: true},
			},
		}}
	}
	if err := syncUsageWith(t.Context(), func() string { return login }, freshCards, nil, func(string) {
		refreshCalls.Add(1)
	}); err != nil {
		t.Fatalf("fresh sync failed: %v", err)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("fresh card triggered unnecessary autoRefresh (calls=%d)", got)
	}

	// 5. Stale card (> 15m old, even if not expired) triggers autoRefresh once.
	staleRead := time.Now().Add(-20 * time.Minute)
	staleCards := func(user string, at time.Time) []provider.SubscriptionQuota {
		return []provider.SubscriptionQuota{{
			Provider: "antigravity",
			User:     user,
			ReadAt:   &staleRead,
			Windows: []provider.QuotaWindow{
				{Name: "7 days", Pool: "Gemini", Used: 5, ResetsAt: &validReset, Span: family.Week, Aside: true},
			},
		}}
	}
	if !cardsNeedAutoRefresh(staleCards(login, time.Now()), login, issuedAt, time.Now(), autoRefreshMaxAge) {
		t.Fatal("cardsNeedAutoRefresh did not flag 20m-old card as stale")
	}
	if err := syncUsageWith(t.Context(), func() string { return login }, staleCards, nil, func(string) {
		refreshCalls.Add(1)
	}); err != nil {
		t.Fatalf("stale sync failed: %v", err)
	}
	if got := refreshCalls.Load(); got != 2 {
		t.Fatalf("expected stale card to trigger autoRefresh (calls=%d, want 2)", got)
	}
}

func TestClientVersionSemverParsing(t *testing.T) {
	orig := Version
	t.Cleanup(func() { Version = orig })

	cases := []struct {
		in   string
		want string
	}{
		{"v0.1.7570", "0.1.7570"},
		{"v0.1.7570+plus.abc1234", "0.1.7570"},
		{"0.1.5322+plus.cec2ea4.clean.20261227", "0.1.5322"},
		{"v0.1.5322-plus.family.rc4", "0.1.5322"},
		{"cec2ea4ca", "0.0.0"},
		{"4e67e6fe8", "0.0.0"},
		{"dev", "0.0.0"},
		{"", "0.0.0"},
	}
	for _, tc := range cases {
		Version = tc.in
		if got := clientVersion(); got != tc.want {
			t.Errorf("clientVersion(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
