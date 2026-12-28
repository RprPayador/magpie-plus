package provider

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/settings"
)

const realAgyUsageTSV = "" +
	"Gemini Models\tWeekly Limit Remaining\t97%\t2026-12-27T09:37:26Z\n" +
	"Gemini Models\tFive Hour Limit Remaining\t98%\t2026-12-20T19:37:26Z\n" +
	"Claude and GPT models\tWeekly Limit Remaining\t100%\t\n" +
	"Claude and GPT models\tFive Hour Limit Remaining\t100%\t\n"

const realAgyUsageJSON = `{"conversation_id":"","status":"SUCCESS","response":"Gemini Models\tWeekly Limit Remaining\t97%\t2026-12-27T09:37:26Z\nGemini Models\tFive Hour Limit Remaining\t98%\t2026-12-20T19:37:26Z\nClaude and GPT models\tWeekly Limit Remaining\t100%\t\nClaude and GPT models\tFive Hour Limit Remaining\t100%\t\n","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.9662105441093445,"reset_time":"2026-12-27T09:37:26Z"},{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":0.9810498952865601,"reset_time":"2026-12-20T19:37:26Z"}]},{"name":"Claude and GPT models","buckets":[{"id":"3p-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":1},{"id":"3p-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":1}]}]}}}`

func stubLocalAgyUsage(t *testing.T, bin string, execFn func(context.Context, string) ([]byte, error), nowFn func() time.Time) {
	t.Helper()
	oldLookup, oldExec, oldNow := localAgyUsageLookup, localAgyUsageExec, localAgyUsageNow
	resetLocalAgyUsageCache()
	localAgyUsageLookup = func() string { return bin }
	if execFn != nil {
		localAgyUsageExec = execFn
	}
	if nowFn != nil {
		localAgyUsageNow = nowFn
	}
	t.Cleanup(func() {
		localAgyUsageLookup, localAgyUsageExec, localAgyUsageNow = oldLookup, oldExec, oldNow
		resetLocalAgyUsageCache()
	})
}

func TestAgyLocalUsageParseTSV(t *testing.T) {
	now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	raw := realAgyUsageTSV + "Gemini 4 Argon\tWeekly Limit Remaining\t84%\t2026-12-27T09:37:26Z\n"
	ws, err := parseLocalAgyUsage([]byte("\xef\xbb\xbf"+raw), now)
	if err != nil {
		t.Fatalf("parseLocalAgyUsage: %v", err)
	}
	if len(ws) != 5 {
		t.Fatalf("got %d windows, want 5: %+v", len(ws), ws)
	}
	// Each pool puts 5 hours before 7 days, preserving group encounter order.
	type wantWin struct {
		pool     string
		name     string
		span     time.Duration
		used     float64
		hasReset bool
	}
	want := []wantWin{
		{"Gemini", "5 hours", 5 * time.Hour, 2, true},
		{"Gemini", "7 days", 7 * 24 * time.Hour, 3, true},
		{"Claude & GPT", "5 hours", 5 * time.Hour, 0, false},
		{"Claude & GPT", "7 days", 7 * 24 * time.Hour, 0, false},
		{"Gemini 4 Argon", "7 days", 7 * 24 * time.Hour, 16, true},
	}
	for i, exp := range want {
		w := ws[i]
		if w.Pool != exp.pool || w.Name != exp.name || w.Span != exp.span || w.Used != exp.used {
			t.Errorf("window[%d] = {Pool:%q Name:%q Span:%v Used:%v}, want %+v", i, w.Pool, w.Name, w.Span, w.Used, exp)
		}
		if !w.Aside || !w.PoolWindow() || w.Model != "" || w.Family != "" {
			t.Errorf("window[%d] must be canonical pool window (Aside=true, PoolWindow=true, Model/Family empty): %+v", i, w)
		}
		if exp.hasReset {
			if w.ResetsAt == nil || w.ResetSecs <= 0 {
				t.Errorf("window[%d] expected reset timestamp and positive ResetSecs: %+v", i, w)
			}
		} else if w.ResetsAt != nil || w.ResetSecs != 0 {
			t.Errorf("window[%d] expected nil reset: %+v", i, w)
		}
	}

	// Verify downstream magpie helpers treat these pure pool windows properly.
	pooled := PooledWindows(ws)
	if len(pooled) != 5 || pooled[0].Name != "Gemini · 5 hours" || pooled[1].Name != "Gemini · 7 days" ||
		pooled[2].Name != "Claude & GPT · 5 hours" || pooled[3].Name != "Claude & GPT · 7 days" {
		t.Fatalf("PooledWindows unexpected: %+v", pooled)
	}
	withPeriods := WithWindowPeriods([]SubscriptionQuota{{Provider: "antigravity", Windows: ws}})[0].Windows
	if withPeriods[0].Period != 18000 || withPeriods[1].Period != 604800 {
		t.Fatalf("WithWindowPeriods = %d, %d; want 18000, 604800", withPeriods[0].Period, withPeriods[1].Period)
	}
}

func TestAgyLocalUsageParseVariantsAndJSON(t *testing.T) {
	now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)

	variantText := strings.Join([]string{
		"Usage summary header line to ignore",
		"Gemini Models: Five Hour Limit Remaining: 98.5% (2026-12-20T19:37:26Z)",
		"Gemini Models  Weekly Limit Remaining  110%  2026-12-27T09:37:26Z",
		"Claude and GPT models | 5h Used | 12% | ",
		"Claude and GPT models | 14 day Limit Remaining | -5% | 2027-01-03T00:00:00Z",
		"Custom Pool\tMonthly Limit Remaining\t40%\t",
	}, "\n")
	ws, err := parseLocalAgyUsage([]byte(variantText), now)
	if err != nil {
		t.Fatalf("parseLocalAgyUsage variants: %v", err)
	}
	if len(ws) != 5 {
		t.Fatalf("got %d windows, want 5: %+v", len(ws), ws)
	}
	if ws[0].Pool != "Gemini" || ws[0].Name != "5 hours" || ws[0].Used != 1.5 || ws[0].ResetsAt == nil {
		t.Errorf("colon variant = %+v", ws[0])
	}
	if ws[1].Pool != "Gemini" || ws[1].Name != "7 days" || ws[1].Used != 0 {
		t.Errorf("clamped >100%% remaining = %+v", ws[1])
	}
	if ws[2].Pool != "Claude & GPT" || ws[2].Name != "5 hours" || ws[2].Used != 12 {
		t.Errorf("pipe 5h used variant = %+v", ws[2])
	}
	if ws[3].Pool != "Claude & GPT" || ws[3].Name != "14 days" || ws[3].Span != 14*24*time.Hour || ws[3].Used != 100 {
		t.Errorf("clamped <0%% remaining 14d = %+v", ws[3])
	}
	if ws[4].Pool != "Custom Pool" || ws[4].Name != "30 days" || ws[4].Span != 30*24*time.Hour || ws[4].Used != 60 {
		t.Errorf("monthly variant = %+v", ws[4])
	}

	jws, err := parseLocalAgyUsage([]byte(realAgyUsageJSON), now)
	if err != nil {
		t.Fatalf("parseLocalAgyUsage JSON: %v", err)
	}
	if len(jws) != 4 {
		t.Fatalf("JSON windows = %d, want 4: %+v", len(jws), jws)
	}
	if jws[0].Pool != "Gemini" || jws[0].Name != "5 hours" || jws[0].Used != 1.9 || jws[0].ResetsAt == nil {
		t.Errorf("JSON Gemini 5h = %+v", jws[0])
	}
	if jws[1].Pool != "Gemini" || jws[1].Name != "7 days" || jws[1].Used != 3.38 || jws[1].ResetsAt == nil {
		t.Errorf("JSON Gemini 7d = %+v", jws[1])
	}
	if jws[2].Pool != "Claude & GPT" || jws[2].Name != "5 hours" || jws[2].Used != 0 {
		t.Errorf("JSON Claude & GPT 5h = %+v", jws[2])
	}
}

func TestAgyLocalBinaryLookup(t *testing.T) {
	if got := defaultLocalAgyBinary(); got != "" {
		t.Fatalf("defaultLocalAgyBinary must return empty under testing.Testing(), got %q", got)
	}
	noPath := func(string) (string, error) { return "", errors.New("not found") }
	winLocalAppData := filepath.Join("C:", "Users", "alice", "AppData", "Local")
	winExpected := filepath.Join(winLocalAppData, "agy", "bin", "agy.exe")
	if got := localAgyBinaryIn("windows", winLocalAppData, "", noPath, func(p string) bool { return p == winExpected }); got != winExpected {
		t.Errorf("windows LOCALAPPDATA fallback = %q, want %q", got, winExpected)
	}
	unixHome := filepath.Join("/", "home", "alice")
	unixExpected := filepath.Join(unixHome, ".local", "bin", "agy")
	if got := localAgyBinaryIn("linux", "", unixHome, noPath, func(p string) bool { return p == unixExpected }); got != unixExpected {
		t.Errorf("linux ~/.local/bin fallback = %q, want %q", got, unixExpected)
	}
	if got := localAgyBinaryIn("windows", winLocalAppData, "", func(string) (string, error) { return "/from/path/agy", nil }, func(string) bool { return false }); got != "/from/path/agy" {
		t.Errorf("PATH lookup = %q, want /from/path/agy", got)
	}
}

func TestAgyLocalUsageBypassesPrivateAPIAndHonorsCacheAndForceRefresh(t *testing.T) {
	vendor := &fakeGoogle{
		load:   `{"cloudaicompanionProject":"aicode-consumers"}`,
		models: `{"models":{"gemini-3.1-pro-high":{"quotaInfo":{"remainingFraction":1.0}}}}`,
	}
	googleSandbox(t, vendor)

	curNow := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	var runs atomic.Int32
	stubLocalAgyUsage(t, "/fake/agy", func(ctx context.Context, bin string) ([]byte, error) {
		n := runs.Add(1)
		if n == 1 {
			return []byte(realAgyUsageTSV), nil
		}
		return []byte("Gemini Models\tWeekly Limit Remaining\t91%\t2026-12-27T09:37:26Z\nGemini Models\tFive Hour Limit Remaining\t85%\t2026-12-20T19:37:26Z\nClaude and GPT models\tWeekly Limit Remaining\t95%\t\nClaude and GPT models\tFive Hour Limit Remaining\t90%\t\n"), nil
	}, func() time.Time { return curNow })

	app, _ := googleAppOf("antigravity")
	g := googleAccount{
		app:      app,
		user:     "owner@example.com",
		auth:     googleAuth{AccessToken: "tok", RefreshToken: "rt", Expiry: time.Now().Add(time.Hour).UnixMilli()},
		localAgy: true,
	}

	// First background read runs agy usage once and makes zero Google HTTP calls.
	q1 := g.quota(t.Context(), "")
	if q1.Error != "" || len(q1.Windows) != 4 {
		t.Fatalf("first read = %+v", q1)
	}
	if q1.Windows[0].Pool != "Gemini" || q1.Windows[0].Name != "5 hours" || q1.Windows[0].Used != 2 {
		t.Fatalf("first read Gemini 5h = %+v", q1.Windows[0])
	}
	if q1.Windows[1].Pool != "Gemini" || q1.Windows[1].Name != "7 days" || q1.Windows[1].Used != 3 {
		t.Fatalf("first read Gemini 7d = %+v", q1.Windows[1])
	}
	if runs.Load() != 1 {
		t.Fatalf("runs = %d, want 1", runs.Load())
	}
	vendor.mu.Lock()
	httpCalls := len(vendor.heads)
	vendor.mu.Unlock()
	if httpCalls != 0 {
		t.Fatalf("expected zero private Google HTTP calls when local agy is available, got %d (%v)", httpCalls, vendor.heads)
	}

	// Background poll within 3 minutes reuses memory cache and updates ResetSecs.
	curNow = curNow.Add(time.Minute)
	q2 := g.quota(t.Context(), "")
	if runs.Load() != 1 {
		t.Fatalf("cached poll ran agy again: runs=%d", runs.Load())
	}
	if q2.ReadAt == nil || !q2.ReadAt.Equal(time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)) {
		t.Fatalf("cached poll ReadAt = %v, want original read time", q2.ReadAt)
	}
	if q2.Windows[0].ResetSecs != q1.Windows[0].ResetSecs-60 {
		t.Fatalf("cached ResetSecs = %d, want %d", q2.Windows[0].ResetSecs, q1.Windows[0].ResetSecs-60)
	}

	// User clicks card refresh button (Asked(ctx)) within 3-minute cooldown -> reuses cached reading and aligns agyAuto.tried!
	q3 := g.quota(Asked(t.Context()), "")
	if runs.Load() != 1 {
		t.Fatalf("manual Asked refresh within cooldown ran agy usage: runs=%d, want 1", runs.Load())
	}
	if q3.ReadAt == nil || !q3.ReadAt.Equal(time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)) {
		t.Fatalf("cooldown Asked refresh ReadAt = %v, want original read time", q3.ReadAt)
	}
	if q3.AsOf == nil || !q3.AsOf.Equal(time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)) {
		t.Fatalf("cooldown Asked refresh AsOf = %v, want original read time", q3.AsOf)
	}
	agyAuto.Lock()
	triedAt := agyAuto.tried[strings.ToLower(g.user)]
	agyAuto.Unlock()
	if !triedAt.Equal(time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)) {
		t.Fatalf("agyAuto.tried = %v, want %v", triedAt, time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC))
	}

	// Single-card RefreshUsage context within cooldown also reuses cached reading.
	cardCtx := context.WithValue(t.Context(), cardRefreshKey{}, cardRefresh{provider: "antigravity", user: g.user})
	_ = g.quota(cardCtx, "")
	if runs.Load() != 1 {
		t.Fatalf("cardRefreshKey within cooldown ran agy usage: runs=%d, want 1", runs.Load())
	}

	// Once 3-minute cooldown expires, manual Asked refresh runs agy usage and picks up new values.
	curNow = curNow.Add(localAgyUsageTTL + time.Second)
	q4 := g.quota(Asked(t.Context()), "")
	if runs.Load() != 2 {
		t.Fatalf("post-cooldown Asked refresh did not run agy usage: runs=%d, want 2", runs.Load())
	}
	if q4.Windows[0].Used != 15 || q4.Windows[1].Used != 9 {
		t.Fatalf("post-cooldown manual refresh did not pick up new values: %+v", q4.Windows)
	}

	// Background poll after TTL expires (3m) runs agy usage again.
	curNow = curNow.Add(localAgyUsageTTL + time.Second)
	_ = g.quota(t.Context(), "")
	if runs.Load() != 3 {
		t.Fatalf("post-TTL poll did not re-run agy usage: runs=%d, want 3", runs.Load())
	}
}

func TestAgyLocalUsageErrorKeepsPriorReadingAndHonorsHeldRead(t *testing.T) {
	vendor := &fakeGoogle{
		load:   `{"cloudaicompanionProject":"aicode-consumers"}`,
		models: `{"models":{"gemini-3.1-pro-high":{"quotaInfo":{"remainingFraction":1.0}}}}`,
	}
	googleSandbox(t, vendor)

	now := time.Now().UTC().Truncate(time.Second)
	futureReset := now.Add(5 * 24 * time.Hour).Format(time.RFC3339)
	futureTSV := strings.ReplaceAll(realAgyUsageTSV, "2026-12-27T09:37:26Z", futureReset)
	failNext := false
	var runs atomic.Int32
	stubLocalAgyUsage(t, "/fake/agy", func(ctx context.Context, bin string) ([]byte, error) {
		runs.Add(1)
		if failNext {
			return nil, context.DeadlineExceeded
		}
		return []byte(futureTSV), nil
	}, func() time.Time { return now })

	app, _ := googleAppOf("antigravity")
	g := googleAccount{app: app, user: "owner@example.com", localAgy: true}

	good := keepReading(t.Context(), readNow(g.quota(t.Context(), "")), g.user)
	if good.Error != "" || len(good.Windows) != 4 || good.Windows[1].Used != 3 {
		t.Fatalf("initial reading failed: %+v", good)
	}

	// Transient timeout after cooldown expires preserves last good reading via keepLast with AsOf + ReadError.
	now = now.Add(localAgyUsageTTL + time.Second)
	failNext = true
	degraded := keepReading(Asked(t.Context()), readNow(g.quota(Asked(t.Context()), "")), g.user)
	if degraded.Error != "" {
		t.Fatalf("expected keepLast to preserve prior reading, got Error=%q", degraded.Error)
	}
	if degraded.AsOf == nil || degraded.ReadError == "" || len(degraded.Windows) != 4 || degraded.Windows[1].Used != 3 {
		t.Fatalf("expected preserved windows with AsOf and ReadError, got %+v", degraded)
	}

	// Verify "When I ask" mode holds unasked reads without invoking agy.
	failNext = false
	if err := settings.Save(settings.Settings{QuotaReads: "asked"}); err != nil {
		t.Fatal(err)
	}
	before := runs.Load()
	held := keepReading(t.Context(), readNow(g.quota(t.Context(), "")), g.user)
	if runs.Load() != before {
		t.Fatalf("held read invoked agy usage (%d -> %d)", before, runs.Load())
	}
	if !held.ReadDeferred || len(held.Windows) != 4 {
		t.Fatalf("expected deferred kept reading, got %+v", held)
	}
}

func TestAgyLocalUsageNonLocalAccountStillUsesExistingPath(t *testing.T) {
	vendor := &fakeGoogle{
		load:   `{"cloudaicompanionProject":"p1"}`,
		models: `{"models":{"gemini-3.1-pro-high":{"quotaInfo":{"remainingFraction":0.6}}}}`,
	}
	googleSandbox(t, vendor)
	var runs atomic.Int32
	stubLocalAgyUsage(t, "/fake/agy", func(ctx context.Context, bin string) ([]byte, error) {
		runs.Add(1)
		return []byte(realAgyUsageTSV), nil
	}, time.Now)

	app, _ := googleAppOf("antigravity")
	nonLocal := googleAccount{
		app:      app,
		user:     "saved@example.test",
		auth:     googleAuth{AccessToken: "tok", RefreshToken: "rt", Expiry: time.Now().Add(time.Hour).UnixMilli()},
		localAgy: false,
	}
	q := nonLocal.quota(t.Context(), "")
	if runs.Load() != 0 {
		t.Fatalf("non-localAgy account should not invoke local agy usage")
	}
	if q.Error != "" || len(q.Windows) != 1 || q.Windows[0].Used != 40 {
		t.Fatalf("non-localAgy quota = %+v", q)
	}
}

func TestAgyLocalUsageConcurrentReadsRaceFree(t *testing.T) {
	stubLocalAgyUsage(t, "/fake/agy", func(ctx context.Context, bin string) ([]byte, error) {
		time.Sleep(5 * time.Millisecond)
		return []byte(realAgyUsageTSV), nil
	}, time.Now)

	app, _ := googleAppOf("antigravity")
	g := googleAccount{app: app, user: "race@example.test", localAgy: true}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx := t.Context()
			if i%2 == 0 {
				ctx = Asked(ctx)
			}
			q := g.quota(ctx, "")
			if q.Error != "" || len(q.Windows) != 4 {
				t.Errorf("concurrent read %d failed: %+v", i, q)
			}
		}(i)
	}
	wg.Wait()
}
