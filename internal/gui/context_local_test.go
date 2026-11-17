package gui

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/sessions"
	"github.com/yetone/magpie/internal/usage"
)

func TestContextAPIShowsAllLocalNonGatewayAgents(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	_ = provider.Path()

	mux := keptMux(t)
	ctxKept.Lock()
	ctxKept.days, ctxKept.key = map[string]ctxDay{}, ""
	ctxKept.Unlock()

	now := time.Now().Local()
	day := now.Format("2006-01-02")
	dir := gateway.HistoryDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	gwTime := now.Add(-20 * time.Minute).UTC().Truncate(time.Second)
	gwLine := `{"id":801,"time":"` + gwTime.Format(time.RFC3339) + `","agent":"claude","session":"gw-cc","model":"claude-sonnet-4-6","done":true,"status":200,"requestId":"req-gw-1","usage":[{"input":2000,"output":250,"cache_read":12000,"cache_write":1000}],"prompt":{"window":200000,"tokens":15000,"counted":true,"parts":[{"kind":"chat","tokens":15000}]}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, day+".jsonl"), []byte(gwLine), 0o600); err != nil {
		t.Fatal(err)
	}
	usage.Append(usage.Record{
		Time:       gwTime,
		Agent:      "claude",
		Session:    "gw-cc",
		Provider:   "anthropic",
		Model:      "claude-sonnet-4-6",
		Status:     200,
		RequestID:  "req-gw-1",
		Input:      2000,
		Output:     250,
		CacheRead:  12000,
		CacheWrite: 1000,
	})

	oldLogCalls := usage.LogCalls
	t.Cleanup(func() { usage.LogCalls = oldLogCalls })
	usage.LogCalls = func(time.Time) []sessions.Call {
		return []sessions.Call{
			// Same call as gateway route above (matching RequestID): must NOT double count.
			{
				Agent:     "claude",
				Session:   "gw-cc",
				RequestID: "req-gw-1",
				Time:      gwTime,
				Model:     "claude-sonnet-4-6",
				Tokens:    sessions.Tokens{Input: 2000, Output: 250, CacheRead: 12000, CacheWrite: 1000},
			},
			// Non-gateway Kimi local session.
			{
				Agent:   "kimi",
				Session: "kimi-s1",
				Time:    gwTime.Add(2 * time.Minute),
				Model:   "kimi-k2.5",
				Tokens:  sessions.Tokens{Input: 4000, Output: 300, CacheRead: 16000},
			},
			// Non-gateway Codex local session.
			{
				Agent:      "codex",
				Session:    "codex-s1",
				ResponseID: "resp-local-codex",
				Time:       gwTime.Add(4 * time.Minute),
				Model:      "gpt-5.4",
				Tokens:     sessions.Tokens{Input: 5000, Output: 400, CacheRead: 15000},
			},
		}
	}

	var got ctxJSON
	getJSON(t, mux, "/api/context?days=2", &got)

	agents := map[string]ctxAgent{}
	for _, a := range got.Agents {
		agents[a.Agent] = a
	}
	if claude, ok := agents["claude"]; !ok || claude.Requests != 1 {
		t.Fatalf("claude agent=%+v (ok=%v), want exactly 1 gateway request without duplicate", claude, ok)
	}
	if kimi, ok := agents["kimi"]; !ok || kimi.Requests != 1 || kimi.Median != 20000 {
		t.Fatalf("kimi agent=%+v (ok=%v), want 1 local request median 20000", kimi, ok)
	}
	if codex, ok := agents["codex"]; !ok || codex.Requests != 1 || codex.Median != 20000 {
		t.Fatalf("codex agent=%+v (ok=%v), want 1 local request median 20000", codex, ok)
	}
}
