package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/usage"
)

// Orca runs the user's own Codex and Claude Code, and other agents
// (Antigravity CLI) that name themselves. Codex takes Orca's app-server
// clientInfo, orca_desktop, for its originator and User-Agent, so Orca's
// Codex turns were drawn as Orca in Routing and Usage, beside agy as
// itself, and Codex was nowhere (HeavenZhi on X). They are Codex's, as
// T3 Code's are. LobeHub ("lobehub-desktop") and Kettu ("Kettu"), which
// run Codex beside Claude Code and others, are the same. The headers are the ones
// codex-cli 0.172.0's `codex app-server` sent to a capturing server when
// initialized with each app's clientInfo (Orca's {"orca_desktop", "Orca",
// "0.0.0"}, LobeHub's {"lobehub-desktop", "LobeHub Desktop", …},
// Kettu's {"Kettu", "Kettu", …}). The
// Claude Code Orca runs (CLAUDE_CODE_ENTRYPOINT orca) stays Claude Code's,
// and each app's name without Codex's turn headers stays the app's.
func TestOrcaCodexIsCodex(t *testing.T) {
	setHome(t, t.TempDir())
	f := &fake{t: t, reply: sse(
		`data: {"type":"response.created","response":{"id":"r1","model":"m1"}}`,
		`data: {"type":"response.completed","response":{"id":"r1","output":[],"usage":{"input_tokens":5,"output_tokens":2}}}`)}
	setup(t, provider.Responses, f)
	const (
		orca    = "orca_desktop/0.172.0 (Mac OS 26.2.0; arm64) ghostty (orca_desktop; 0.0.0)"
		lobe    = "lobehub-desktop/0.172.0 (Mac OS 26.2.0; arm64) ghostty (lobehub-desktop; 2.1.40)"
		lobeOwn = "lobehub/2.1.40"
		kettu   = "Kettu/0.172.0 (Mac OS 26.2.0; arm64) ghostty (Kettu; 0.1.10)"
		claude  = "claude-cli/2.1.300 (external, orca)"
	)
	turn := map[string]string{
		"X-Codex-Window-Id":     "01a23b57-1bc6-7802-9bc0-bdb6123427f8:0",
		"X-Codex-Turn-Metadata": `{"session_id":"01a23b57-1bc6-7802-9bc0-bdb6123427f8","thread_id":"01a23b57-1bc6-7802-9bc0-bdb6123427f8","agent_name":"/root","turn_id":"01a23b57-1c38-7613-9655-9d54875c3c18","window_id":"01a23b57-1bc6-7802-9bc0-bdb6123427f8:0","request_kind":"turn","model":"m1"}`,
	}
	for i, c := range []struct {
		name, ua, originator string
		codexTurn            bool
		want                 string
	}{
		{"orca's codex", orca, "orca_desktop", true, "codex"},
		{"orca's originator only", "", "orca_desktop", true, "codex"},
		{"lobehub's codex", lobe, "lobehub-desktop", true, "codex"},
		{"kettu's codex", kettu, "Kettu", true, "codex"},
		{"orca's claude code", claude, "", false, usage.AgentOf(claude)},
		{"orca's name without codex's turn", orca, "orca_desktop", false, usage.AgentOf(orca)},
		{"lobehub's own chat", lobeOwn, "", false, usage.AgentOf(lobeOwn)},
		{"kettu's name without codex's turn", kettu, "Kettu", false, usage.AgentOf(kettu)},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"fake/m1","stream":true,"input":"hi"}`))
		req.Header.Set("Authorization", "Bearer "+Token)
		req.Header.Set("User-Agent", c.ua)
		if c.originator != "" {
			req.Header.Set("Originator", c.originator)
		}
		if c.codexTurn {
			for k, v := range turn {
				req.Header.Set(k, v)
			}
		}
		New().Handler().ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", c.name, rec.Code, rec.Body.String())
		}
		var got []usage.Record
		for range 100 {
			if got = usage.Load(time.Time{}); len(got) > i {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if len(got) <= i || got[i].Agent != c.want {
			var agent string
			if len(got) > i {
				agent = got[i].Agent
			}
			t.Fatalf("%s: recorded as %q, want %q", c.name, agent, c.want)
		}
	}
	for _, ua := range []string{orca, lobe, lobeOwn, kettu, claude} {
		if a := usage.AgentOf(ua); a == "codex" {
			t.Fatalf("%q alone reads as %q: the test can't tell the cases apart", ua, a)
		}
	}
}

// TestOrcaCodexHostIsNamed: the Routing page names the app that ran a
// Codex turn under its own name (#8590), Orca, LobeHub and Kettu too.
func TestOrcaCodexHostIsNamed(t *testing.T) {
	for ua, want := range map[string]string{
		"orca_desktop/0.172.0 (Mac OS 26.2.0; arm64) ghostty (orca_desktop; 0.0.0)":        "orca",
		"lobehub-desktop/0.172.0 (Mac OS 26.2.0; arm64) ghostty (lobehub-desktop; 2.1.40)": "lobehub",
		"Kettu/0.172.0 (Mac OS 26.2.0; arm64) ghostty (Kettu; 0.1.10)":                     "kettu",
	} {
		h := http.Header{}
		h.Set("User-Agent", ua)
		if got := codexHostOf(h); got != "" {
			t.Errorf("%s without codex's turn headers: host %q, want none", ua, got)
		}
		h.Set("X-Codex-Window-Id", "01a23b57-1bc6-7802-9bc0-bdb6123427f8:0")
		if got := codexHostOf(h); got != want {
			t.Errorf("%s: host %q, want %q", ua, got, want)
		}
	}
}

func TestOrcaCodexWebSocketIsCodex(t *testing.T) {
	fresh(t)
	up := &respUp{}
	sockUp(t, up)
	_, ts := sockServer(t)

	const orcaUA = "orca_desktop/0.172.0 (Mac OS 26.2.0; arm64) ghostty (orca_desktop; 0.0.0)"
	// Case 1: turn metadata arrives inside client_metadata on the WebSocket frame
	c1, _, err := dialSock(t, ts, "/v1/responses", http.Header{
		"Authorization": {"Bearer " + Token},
		"User-Agent":    {orcaUA},
		"Originator":    {"orca_desktop"},
	})
	if err != nil {
		t.Fatalf("dial case 1: %v", err)
	}
	c1.turn(`{"type":"response.create","model":"fake/m1","input":"hi","client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"s1\",\"turn_id\":\"t1\"}","x-codex-window-id":"s1:0"}}`)

	// Case 2: Codex WebSocket handshake header (responses_websockets) without turn metadata
	c2, _, err := dialSock(t, ts, "/v1/responses", http.Header{
		"Authorization": {"Bearer " + Token},
		"User-Agent":    {orcaUA},
		"Originator":    {"orca_desktop"},
		"Openai-Beta":   {"responses_websockets=2026-02-06"},
	})
	if err != nil {
		t.Fatalf("dial case 2: %v", err)
	}
	c2.turn(`{"type":"response.create","model":"fake/m1","input":"hi again"}`)

	var got []usage.Record
	for range 100 {
		if got = usage.Load(time.Time{}); len(got) >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(got) < 2 {
		t.Fatalf("got %d usage records, want 2", len(got))
	}
	for i, rec := range got[:2] {
		if rec.Agent != "codex" {
			t.Errorf("ws turn %d recorded agent=%q, want %q", i, rec.Agent, "codex")
		}
	}
}
