package gui

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/sessions"
	"github.com/yetone/magpie/internal/usage"
)

func TestContextLocalAPIShowsAllNonGatewayAgents(t *testing.T) {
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

func TestContextLocalFairAgentSessionFloor(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	_ = provider.Path()

	mux := keptMux(t)
	ctxKept.Lock()
	ctxKept.days, ctxKept.key = map[string]ctxDay{}, ""
	ctxKept.Unlock()

	oldLogCalls := usage.LogCalls
	t.Cleanup(func() { usage.LogCalls = oldLogCalls })
	usage.LogCalls = func(time.Time) []sessions.Call { return nil }

	now := time.Now().Local()
	day := now.Format("2006-01-02")
	dir := gateway.HistoryDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	var buf []byte
	id := int64(1000)
	addRoute := func(agent, session string, at time.Time) {
		id++
		line := fmt.Sprintf(`{"id":%d,"time":%q,"agent":%q,"session":%q,"model":"m1","done":true,"status":200,"usage":[{"input":1000,"output":50,"cache_read":9000}],"prompt":{"window":200000,"tokens":10000,"counted":true,"parts":[{"kind":"chat","tokens":10000}]}}`,
			id, at.UTC().Truncate(time.Second).Format(time.RFC3339), agent, session)
		buf = append(buf, line...)
		buf = append(buf, '\n')
	}

	// Older pi and codex sessions (2 days ago) must still survive even when 130 newer Operit sessions exist.
	oldBase := now.Add(-36 * time.Hour)
	for i := 0; i < 2; i++ {
		addRoute("pi", fmt.Sprintf("pi-s-%d", i), oldBase.Add(time.Duration(i)*time.Minute))
		addRoute("codex", fmt.Sprintf("codex-s-%d", i), oldBase.Add(time.Duration(i)*time.Minute))
	}
	for i := 0; i < 130; i++ {
		addRoute("Operit", fmt.Sprintf("op-s-%d", i), now.Add(-time.Duration(130-i)*time.Minute))
	}
	if err := os.WriteFile(filepath.Join(dir, day+".jsonl"), buf, 0o600); err != nil {
		t.Fatal(err)
	}

	var got ctxJSON
	getJSON(t, mux, "/api/context?days=7", &got)

	if len(got.Sessions) != ctxSessions {
		t.Fatalf("len(sessions)=%d, want %d", len(got.Sessions), ctxSessions)
	}
	counts := map[string]int{}
	for i, s := range got.Sessions {
		counts[s.Agent]++
		if i > 0 && got.Sessions[i].Last.After(got.Sessions[i-1].Last) {
			t.Fatalf("sessions not sorted newest-first at index %d", i)
		}
	}
	if counts["pi"] != 2 || counts["codex"] != 2 || counts["Operit"] == 0 {
		t.Fatalf("expected pi=2 codex=2 Operit>0 in top %d sessions, got %v", ctxSessions, counts)
	}
}
