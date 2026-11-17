package gateway

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/sessions"
	"github.com/yetone/magpie/internal/usage"
)

func TestLocalContextRoutesMergesAgentsAndDeduplicates(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	_ = provider.Path()

	now := time.Now().Local()
	day := now.Format(dayForm)
	ts := now.Add(-10 * time.Minute).UTC().Truncate(time.Second)

	if err := os.MkdirAll(HistoryDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	// Gateway route + usage record for codex with matching ResponseID must not be duplicated by LocalContextRoutesForDays.
	gwLine := `{"id":501,"time":"` + ts.Format(time.RFC3339) + `","agent":"codex","session":"codex-gw","model":"gpt-5.4","done":true,"status":200,"responseId":"resp-gw-1","usage":[{"input":2000,"output":200,"cache_read":8000}],"prompt":{"window":272000,"tokens":10000,"counted":true}}` + "\n"
	if err := os.WriteFile(filepath.Join(HistoryDir(), day+".jsonl"), []byte(gwLine), 0o600); err != nil {
		t.Fatal(err)
	}
	usage.Append(usage.Record{
		Time:       ts,
		Agent:      "codex",
		Session:    "codex-gw",
		Provider:   "openai",
		Model:      "gpt-5.4",
		Status:     200,
		ResponseID: "resp-gw-1",
		Input:      2000,
		Output:     200,
		CacheRead:  8000,
	})

	// Antigravity transcript.jsonl for conv-tr so duplicate DB call for conv-tr is skipped, while conv-db is kept.
	trDir := filepath.Join(sessions.AntigravityAppDir(), "brain", "conv-tr", ".system_generated", "logs")
	if err := os.MkdirAll(trDir, 0o700); err != nil {
		t.Fatal(err)
	}
	trBody := `{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"` + ts.Add(time.Minute).Format(time.RFC3339) + `","input_tokens":1500,"cache_read_tokens":20000,"output_tokens":300,"content":"hello"}` + "\n"
	if err := os.WriteFile(filepath.Join(trDir, "transcript.jsonl"), []byte(trBody), 0o600); err != nil {
		t.Fatal(err)
	}

	oldLogCalls := usage.LogCalls
	t.Cleanup(func() { usage.LogCalls = oldLogCalls })
	usage.LogCalls = func(time.Time) []sessions.Call {
		return []sessions.Call{
			// Gateway-matched codex call: should be excluded by usage.OwnDays.
			{
				Agent:      "codex",
				Session:    "codex-gw",
				ResponseID: "resp-gw-1",
				Time:       ts,
				Model:      "gpt-5.4",
				Tokens:     sessions.Tokens{Input: 2000, Output: 200, CacheRead: 8000},
			},
			// Non-gateway codex call: should appear.
			{
				Agent:      "codex",
				Session:    "codex-local",
				ResponseID: "resp-local-1",
				Time:       ts.Add(2 * time.Minute),
				Model:      "gpt-5.4",
				Tokens:     sessions.Tokens{Input: 3000, Output: 350, CacheRead: 9000},
			},
			// Claude Code local call with CacheWrite and [1m] requested model suffix.
			{
				Agent:     "claude",
				Session:   "cc-local",
				Time:      ts.Add(3 * time.Minute),
				Model:     "claude-opus-4-6",
				Requested: "claude-opus-4-6[1m]",
				Tokens:    sessions.Tokens{Input: 1200, Output: 400, CacheRead: 18000, CacheWrite: 5000},
			},
			// OpenCode credits-only call (0 prompt tokens): should be skipped.
			{
				Agent:   "opencode",
				Session: "oc-empty",
				Time:    ts.Add(4 * time.Minute),
				Model:   "kimi-k2.5",
			},
			// Antigravity call already covered by transcript.jsonl: should be deduplicated.
			{
				Agent:   "antigravity",
				Session: "conv-tr",
				Time:    ts.Add(time.Minute),
				Model:   "gemini-2.5-pro",
				Tokens:  sessions.Tokens{Input: 1500, Output: 300, CacheRead: 20000},
			},
			// Antigravity call with no transcript.jsonl: should fall back cleanly.
			{
				Agent:   "antigravity",
				Session: "conv-db-only",
				Time:    ts.Add(5 * time.Minute),
				Model:   "gemini-2.5-pro",
				Tokens:  sessions.Tokens{Input: 900, Output: 120, CacheRead: 4100},
			},
		}
	}

	routes, stamp := LocalContextRoutesForDays([]string{day})
	if stamp == "" {
		t.Fatal("expected non-empty stamp")
	}

	const jsMaxSafeInt int64 = 9_007_199_254_740_991
	byKey := map[string]Route{}
	for _, r := range routes {
		if r.ID <= 0 || r.ID > jsMaxSafeInt {
			t.Fatalf("route ID %d outside JS safe integer range", r.ID)
		}
		k := r.Agent + ":" + r.Session
		if _, dup := byKey[k]; dup {
			t.Fatalf("duplicate synthetic route for %s", k)
		}
		byKey[k] = r
	}

	if len(byKey) != 4 {
		t.Fatalf("got %d synthetic routes (%v), want 4 (antigravity:conv-tr, antigravity:conv-db-only, codex:codex-local, claude:cc-local)", len(byKey), byKey)
	}
	if _, ok := byKey["codex:codex-gw"]; ok {
		t.Fatalf("gateway-matched codex:codex-gw must not be emitted as local route")
	}
	if _, ok := byKey["opencode:oc-empty"]; ok {
		t.Fatalf("zero-token opencode call must be skipped")
	}
	cc := byKey["claude:cc-local"]
	if cc.Prompt == nil || cc.Prompt.Tokens != 24200 || cc.Usage[0].CacheWrite != 5000 {
		t.Fatalf("unexpected claude route prompt/usage: %+v %+v", cc.Prompt, cc.Usage)
	}
	if cc.Prompt.Window < 1_000_000 {
		t.Fatalf("expected [1m] window >= 1000000, got %d", cc.Prompt.Window)
	}

	shared := OwnRoutingDays(now.Add(-time.Hour), nil, nil)
	raw := string(shared[day])
	if !containsAll(raw, `"session":"codex-local"`, `"session":"cc-local"`, `"session":"conv-tr"`, `"session":"conv-db-only"`) {
		t.Fatalf("OwnRoutingDays missing local non-gateway sessions: %s", raw)
	}
}

func TestDownsampleLocalRoutesPreservesShapeAndCompaction(t *testing.T) {
	base := time.Now().Add(-3 * time.Hour)
	routes := make([]Route, 200)
	for i := range routes {
		toks := 10_000 + i*1000
		if i == 40 {
			toks = 190_000 // peak
		}
		if i == 89 {
			toks = 150_000 // pre-compaction
		}
		if i == 90 {
			toks = 30_000 // compaction drop (< 60% of 150k)
		}
		routes[i] = Route{
			ID:     int64(i + 1),
			Time:   base.Add(time.Duration(i) * time.Minute),
			Prompt: &Prompt{Tokens: toks, Window: 200_000, Counted: true},
		}
	}

	got := downsampleLocalRoutes(routes, localMaxDaySessionPoints)
	if len(got) != localMaxDaySessionPoints {
		t.Fatalf("len=%d, want %d", len(got), localMaxDaySessionPoints)
	}
	seenID := map[int64]bool{}
	for _, r := range got {
		seenID[r.ID] = true
	}
	for _, must := range []int64{1, 41, 90, 91, 153, 200} {
		if !seenID[must] {
			t.Fatalf("missing key turn ID %d after downsample", must)
		}
	}
}
