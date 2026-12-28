package provider

import (
	"encoding/json"
	"os"
	"sync"
	"testing"
	"time"
)

func TestKeepLast(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	restart := func() {
		lastQuotas.Lock()
		lastQuotas.m, lastQuotas.loaded = nil, false
		lastQuotas.Unlock()
	}
	restart()
	defer restart()
	later := time.Now().Add(time.Hour)
	good := SubscriptionQuota{Provider: "claude", Name: "Claude Code", User: "A@x.com", Windows: []QuotaWindow{
		{Name: "5 hours", Used: 40, ResetsAt: &later, Span: 5 * time.Hour},
		{Name: "7 days · Opus", Used: 10, Model: "opus", Span: 7 * 24 * time.Hour},
	}}
	if q := keepLast(good, ""); q.AsOf != nil || q.Windows[0].Used != 40 {
		t.Fatalf("%+v", q)
	}
	restart() // what was read is on disk

	limited := SubscriptionQuota{Provider: "claude", Name: "Claude Code", User: "a@x.com", Windows: []QuotaWindow{},
		Error: errClaudeNotAsked.Error()}
	q := keepLast(limited, "")
	if q.Error != "" || q.AsOf == nil || len(q.Windows) != 2 || q.Windows[0].Used != 40 || q.Windows[1].Model != "opus" || q.Windows[0].Span != 5*time.Hour {
		t.Fatalf("not asked: %+v", q)
	}

	// the same through LoginUsage, which knows the user but not the name
	q = keepLast(SubscriptionQuota{Provider: "claude", Windows: []QuotaWindow{}, Error: "Too Many Requests"}, "a@x.com")
	if q.Error != "" || q.Name != "Claude Code" || q.Windows[0].Used != 40 {
		t.Fatalf("login: %+v", q)
	}

	// a sign-in gone bad is said, not covered up
	if q := keepLast(SubscriptionQuota{Provider: "claude", User: "a@x.com", Error: "Claude Code's sign-in has expired"}, ""); q.Error == "" {
		t.Fatalf("expired: %+v", q)
	}

	// a new reading is used at once
	good.Windows[0].Used = 70
	keepLast(good, "")
	if q := keepLast(limited, ""); q.Windows[0].Used != 70 {
		t.Fatalf("newer: %+v", q)
	}

	// a window that has reset since starts again from nothing
	past := time.Now().Add(-time.Minute)
	good.Windows[0].ResetsAt = &past
	keepLast(good, "")
	if q := keepLast(limited, ""); q.Windows[0].Used != 0 {
		t.Fatalf("reset: %+v", q)
	}
}

func TestKeepLastClinePluginErrorPreservesWindows(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	lastQuotas.Lock()
	lastQuotas.m, lastQuotas.loaded = nil, false
	lastQuotas.Unlock()
	defer func() {
		lastQuotas.Lock()
		lastQuotas.m, lastQuotas.loaded = nil, false
		lastQuotas.Unlock()
	}()
	reset := time.Now().Add(time.Hour)
	var q SubscriptionQuota
	// The plugin says the limits read failed while the rest of the account
	// read fine; a 404 is passing only through that sentence.
	for _, why := range []string{"ClinePass limits couldn't be read: HTTP 502", "ClinePass limits couldn't be read (HTTP 404: not found)"} {
		lastQuotas.Lock()
		lastQuotas.m, lastQuotas.loaded = nil, false
		lastQuotas.Unlock()
		good := SubscriptionQuota{Provider: "cline-plugin", User: "u", Windows: []QuotaWindow{{Name: "Weekly", Used: 80, ResetsAt: &reset}}}
		good = scopePluginWindows("cline", good)
		keepLast(good, "")
		lastQuotas.Lock()
		lastQuotas.m, lastQuotas.loaded = nil, false
		lastQuotas.Unlock()
		q = keepLast(SubscriptionQuota{Provider: "cline-plugin", User: "u", Error: why}, "")
		if q.Error != "" || len(q.Windows) != 1 || q.Windows[0].Used != 80 || q.Windows[0].Model != clinePassPrefix {
			t.Fatalf("%q dropped the last good windows: %+v", why, q)
		}
	}
	if used, _ := allowanceOf(q.Windows, time.Now()).For("cline-pass/mythomax-l2-13b", time.Now()); used != 80 {
		t.Fatalf("kept ClinePass window didn't count ClinePass model: %v", used)
	}
	if used, _ := allowanceOf(q.Windows, time.Now()).For("cline-free/deepseek-v4.1-flash", time.Now()); used != 0 {
		t.Fatalf("kept ClinePass window counts free model: %v", used)
	}
	if used, _ := allowanceOf(q.Windows, reset.Add(time.Minute)).For("cline-pass/mythomax-l2-13b", reset.Add(time.Minute)); used != 0 {
		t.Fatalf("kept ClinePass window didn't reset after ResetsAt: %v", used)
	}
}

func TestLastQuotasReloadsExternalDiskUpdates(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ForgetKeptCardsForTest()
	t.Cleanup(ForgetKeptCardsForTest)

	now := time.Now().Truncate(time.Second)
	oldAt := now.Add(-24 * time.Hour)
	oldReset := now.Add(-time.Hour)
	newAt := now.Add(-10 * time.Second)
	newReset := now.Add(7 * 24 * time.Hour)

	const login = "member@example.invalid"
	const key = "antigravity/" + login

	// 1. Seed an old reading (simulating a long-running tray process started yesterday).
	oldCard := SubscriptionQuota{
		Provider: "antigravity",
		Name:     "Antigravity",
		User:     login,
		ReadAt:   &oldAt,
		Windows: []QuotaWindow{
			{Name: "7 days", Pool: "Gemini", Used: 66.27, ResetsAt: &oldReset, Span: 7 * 24 * time.Hour, Aside: true},
		},
	}
	disk := map[string]lastQuota{
		key: {
			At:    oldAt,
			Q:     oldCard,
			Spans: []lastWindow{{Span: 7 * 24 * time.Hour, Aside: true}},
		},
	}
	raw, err := json.Marshal(disk)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(lastQuotasPath()[:len(lastQuotasPath())-len("quotas.json")], 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(lastQuotasPath(), raw); err != nil {
		t.Fatal(err)
	}

	// First read loads quotas.json into memory (lastQuotas.loaded = true).
	cards := CachedAgyCards(login, now)
	if len(cards) != 1 || cards[0].Windows[0].Used != 66.27 || !cards[0].AsOf.Equal(oldAt) {
		t.Fatalf("unexpected initial card: %+v", cards)
	}

	// 2. Simulate an external process (`magpie quota antigravity`) updating quotas.json on disk.
	freshCard := SubscriptionQuota{
		Provider: "antigravity",
		Name:     "Antigravity",
		User:     login,
		ReadAt:   &newAt,
		Windows: []QuotaWindow{
			{Name: "7 days", Pool: "Gemini", Used: 4.9, ResetsAt: &newReset, Span: 7 * 24 * time.Hour, Aside: true},
		},
	}
	disk[key] = lastQuota{
		At:    newAt,
		Q:     freshCard,
		Spans: []lastWindow{{Span: 7 * 24 * time.Hour, Aside: true}},
	}
	raw2, err := json.Marshal(disk)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(lastQuotasPath(), raw2); err != nil {
		t.Fatal(err)
	}

	// CachedAgyCards must reload quotas.json and surface the fresh reading.
	cards = CachedAgyCards(login, now)
	if len(cards) != 1 || cards[0].Windows[0].Used != 4.9 || !cards[0].AsOf.Equal(newAt) {
		t.Fatalf("did not reload external disk update: %+v", cards)
	}

	// 3. Same-tick / same-size external overwrite (change 4.9 -> 5.1 with identical length).
	newerAt := now.Add(-5 * time.Second)
	freshCard2 := freshCard
	freshCard2.ReadAt = &newerAt
	freshCard2.Windows = []QuotaWindow{
		{Name: "7 days", Pool: "Gemini", Used: 5.1, ResetsAt: &newReset, Span: 7 * 24 * time.Hour, Aside: true},
	}
	disk[key] = lastQuota{
		At:    newerAt,
		Q:     freshCard2,
		Spans: []lastWindow{{Span: 7 * 24 * time.Hour, Aside: true}},
	}
	raw3, err := json.Marshal(disk)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(lastQuotasPath(), raw3); err != nil {
		t.Fatal(err)
	}
	cards = CachedAgyCards(login, now)
	if len(cards) != 1 || cards[0].Windows[0].Used != 5.1 || !cards[0].AsOf.Equal(newerAt) {
		t.Fatalf("did not reload same-tick/same-size disk update: %+v", cards)
	}

	// 4. Stale disk snapshot must NOT clobber a newer in-memory reading.
	staleAt := now.Add(-2 * time.Hour)
	staleCard := oldCard
	staleCard.ReadAt = &staleAt
	staleDisk := map[string]lastQuota{
		key: {
			At:    staleAt,
			Q:     staleCard,
			Spans: []lastWindow{{Span: 7 * 24 * time.Hour, Aside: true}},
		},
	}
	rawStale, _ := json.Marshal(staleDisk)
	if err := writeFileAtomic(lastQuotasPath(), rawStale); err != nil {
		t.Fatal(err)
	}
	cards = CachedAgyCards(login, now)
	if len(cards) != 1 || cards[0].Windows[0].Used != 5.1 || !cards[0].AsOf.Equal(newerAt) {
		t.Fatalf("stale disk snapshot overwrote newer in-memory reading: %+v", cards)
	}

	// 5. Corrupt disk file must NOT wipe existing in-memory readings.
	if err := os.WriteFile(lastQuotasPath(), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	cards = CachedAgyCards(login, now)
	if len(cards) != 1 || cards[0].Windows[0].Used != 5.1 {
		t.Fatalf("corrupt quotas.json wiped in-memory reading: %+v", cards)
	}
}

func TestLastQuotasConcurrentReloadAndKeepLast(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ForgetKeptCardsForTest()
	t.Cleanup(ForgetKeptCardsForTest)

	const login = "race@example.invalid"
	now := time.Now()
	reset := now.Add(7 * 24 * time.Hour)
	seed := SubscriptionQuota{
		Provider: "antigravity",
		Name:     "Antigravity",
		User:     login,
		ReadAt:   &now,
		Windows:  []QuotaWindow{{Name: "7 days", Pool: "Gemini", Used: 1, ResetsAt: &reset, Span: 7 * 24 * time.Hour, Aside: true}},
	}
	keepLast(seed, login)

	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range 25 {
				at := time.Now()
				q := SubscriptionQuota{
					Provider: "antigravity",
					Name:     "Antigravity",
					User:     login,
					ReadAt:   &at,
					Windows:  []QuotaWindow{{Name: "7 days", Pool: "Gemini", Used: float64(id*25 + j + 1), ResetsAt: &reset, Span: 7 * 24 * time.Hour, Aside: true}},
				}
				if j%2 == 0 {
					keepLast(q, login)
				} else {
					_ = CachedAgyCards(login, time.Now().Add(time.Minute))
				}
			}
		}(i)
	}
	wg.Wait()
	cards := CachedAgyCards(login, time.Now().Add(time.Minute))
	if len(cards) != 1 || len(cards[0].Windows) != 1 {
		t.Fatalf("unexpected final card after concurrent access: %+v", cards)
	}
}

func TestKeepLastReadAtMonotonicScopedToAgyProviders(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ForgetKeptCardsForTest()
	t.Cleanup(ForgetKeptCardsForTest)

	now := time.Now().Truncate(time.Second)
	newerAt := now
	olderAt := now.Add(-5 * time.Minute)
	reset := now.Add(5 * time.Hour)

	for _, prov := range []string{"antigravity", "agy-cli", "agy-cli-plugin"} {
		user := prov + "@example.invalid"
		newer := SubscriptionQuota{
			Provider: prov,
			Name:     prov,
			User:     user,
			ReadAt:   &newerAt,
			Windows:  []QuotaWindow{{Name: "7 days", Pool: "Gemini", Used: 42, ResetsAt: &reset, Span: 7 * 24 * time.Hour, Aside: true}},
		}
		older := SubscriptionQuota{
			Provider: prov,
			Name:     prov,
			User:     user,
			ReadAt:   &olderAt,
			Windows:  []QuotaWindow{{Name: "7 days", Pool: "Gemini", Used: 10, ResetsAt: &reset, Span: 7 * 24 * time.Hour, Aside: true}},
		}
		keepLast(newer, user)
		got := keepLast(older, user)
		if got.ReadAt == nil || !got.ReadAt.Equal(newerAt) || len(got.Windows) != 1 || got.Windows[0].Used != 42 {
			t.Fatalf("%s: older ReadAt overwrote newer reading: got %+v", prov, got)
		}
	}

	// Non-Antigravity providers (e.g. claude) must preserve re-read semantics and
	// not be blocked by ReadAt monotonicity when an older ReadAt is passed.
	claudeUser := "claude@example.invalid"
	claudeNewer := SubscriptionQuota{
		Provider: "claude",
		Name:     "Claude",
		User:     claudeUser,
		ReadAt:   &newerAt,
		Windows:  []QuotaWindow{{Name: "5 hours", Used: 25, ResetsAt: &reset, Span: 5 * time.Hour}},
	}
	claudeOlder := SubscriptionQuota{
		Provider: "claude",
		Name:     "Claude",
		User:     claudeUser,
		ReadAt:   &olderAt,
		Windows:  []QuotaWindow{{Name: "5 hours", Used: 10, ResetsAt: &reset, Span: 5 * time.Hour}},
	}
	keepLast(claudeNewer, claudeUser)
	got := keepLast(claudeOlder, claudeUser)
	if got.ReadAt == nil || !got.ReadAt.Equal(olderAt) || len(got.Windows) != 1 || got.Windows[0].Used != 10 {
		t.Fatalf("claude: keepLast unexpectedly blocked older ReadAt replacement: got %+v", got)
	}
}
