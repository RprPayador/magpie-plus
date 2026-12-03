package gateway

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	for _, id := range []string{"codex-local", "cc-local", "conv-tr", "conv-db-only"} {
		if !strings.Contains(raw, `"session":"`+id+`"`) {
			t.Fatalf("OwnRoutingDays missing local session %q: %s", id, raw)
		}
	}
}

func TestLocalContextDownsampleRoutesPreservesShapeAndCompaction(t *testing.T) {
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

func TestAgyContextTranscriptFullMultiPartPromptAndCheckpoint(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	_ = provider.Path()

	oldLogCalls := usage.LogCalls
	t.Cleanup(func() { usage.LogCalls = oldLogCalls })
	usage.LogCalls = func(time.Time) []sessions.Call { return nil }

	now := time.Now().Local()
	day := now.Format(dayForm)
	ts := now.Add(-15 * time.Minute).UTC().Truncate(time.Second)

	logsDir := filepath.Join(sessions.AntigravityAppDir(), "brain", "conv-full-1", ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}

	fullLines := strings.Join([]string{
		fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":%q,"content":"<USER_REQUEST>Inspect main.go and list files</USER_REQUEST>"}`, ts.Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":%q,"input_tokens":18000,"cache_read_tokens":0,"output_tokens":150,"thinking":"checking main","tool_calls":[{"name":"read_file","args":{"AbsolutePath":"C:\\proj\\main.go"}},{"name":"run_command","args":{"CommandLine":"ls -la"}},{"name":"call_mcp_tool","args":{"ServerName":"magpie-memory","ToolName":"memory_search"}}]}`, ts.Add(10*time.Second).Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":2,"type":"GENERIC","created_at":%q,"content":%q}`, ts.Add(12*time.Second).Format(time.RFC3339), strings.Repeat("package main\n", 120)),
		fmt.Sprintf(`{"step_index":3,"type":"GENERIC","created_at":%q,"content":"file1\nfile2\nfile3"}`, ts.Add(13*time.Second).Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":4,"type":"GENERIC","created_at":%q,"content":"memory hit"}`, ts.Add(14*time.Second).Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":5,"type":"PLANNER_RESPONSE","created_at":%q,"input_tokens":3000,"cache_read_tokens":20000,"output_tokens":120,"tool_calls":[{"name":"run_command","args":{"CommandLine":"git status"}}]}`, ts.Add(20*time.Second).Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":6,"type":"GENERIC","created_at":%q,"content":"clean tree output here"}`, ts.Add(22*time.Second).Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":7,"type":"PLANNER_RESPONSE","created_at":%q,"input_tokens":2500,"cache_read_tokens":23000,"output_tokens":90}`, ts.Add(30*time.Second).Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":8,"type":"CHECKPOINT","created_at":%q,"content":"Compacted summary of earlier inspection"}`, ts.Add(40*time.Second).Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":9,"type":"USER_INPUT","created_at":%q,"content":"<USER_REQUEST>Continue</USER_REQUEST>"}`, ts.Add(50*time.Second).Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":10,"type":"PLANNER_RESPONSE","created_at":%q,"input_tokens":4000,"cache_read_tokens":12000,"output_tokens":80}`, ts.Add(60*time.Second).Format(time.RFC3339)),
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(logsDir, "transcript_full.jsonl"), []byte(fullLines), 0o600); err != nil {
		t.Fatal(err)
	}

	routes, _ := LocalContextRoutesForDays([]string{day})
	if len(routes) != 4 {
		t.Fatalf("got %d routes, want 4", len(routes))
	}

	partSum := func(p *Prompt) int {
		s := 0
		for _, pt := range p.Parts {
			s += pt.Tokens
		}
		return s
	}
	byKind := func(p *Prompt) map[string]PromptPart {
		m := map[string]PromptPart{}
		for _, pt := range p.Parts {
			m[pt.Kind] = pt
		}
		return m
	}

	// Step 7 (index 2): before checkpoint, must include system, tools(mcp), files, results(N=2), and numeric turn "1".
	pre := routes[2]
	if pre.Prompt == nil || pre.Prompt.Tokens != 25500 || partSum(pre.Prompt) != pre.Prompt.Tokens {
		t.Fatalf("pre-checkpoint prompt mismatch: %+v sum=%d", pre.Prompt, partSum(pre.Prompt))
	}
	pm := byKind(pre.Prompt)
	for _, want := range []string{PartSystem, PartTools, PartFiles, PartResults, PartChat} {
		if pm[want].Tokens <= 0 {
			t.Fatalf("expected non-zero %s part in pre-checkpoint prompt: %+v", want, pre.Prompt.Parts)
		}
	}
	hasMCP := false
	for _, it := range pm[PartTools].Items {
		if it.Tag == "mcp" && it.Name == "magpie-memory" {
			hasMCP = true
		}
	}
	if !hasMCP {
		t.Fatalf("expected mcp tool item magpie-memory in %+v", pm[PartTools].Items)
	}
	hasMainFile := false
	for _, it := range pm[PartFiles].Items {
		if strings.HasSuffix(it.Name, "C:/proj/main.go") {
			hasMainFile = true
		}
	}
	if !hasMainFile {
		t.Fatalf("expected C:/proj/main.go in files: %+v", pm[PartFiles].Items)
	}
	hasRunCmd2 := false
	for _, it := range pm[PartResults].Items {
		if it.Name == "run_command" && it.N == 2 {
			hasRunCmd2 = true
		}
	}
	if !hasRunCmd2 {
		t.Fatalf("expected run_command N=2 in results: %+v", pm[PartResults].Items)
	}
	if pm[PartChat].Items[0].Name != "1" {
		t.Fatalf("expected numeric turn item name \"1\", got %q", pm[PartChat].Items[0].Name)
	}

	// Step 10 (index 3): after checkpoint, must include context_summary in PartMemory and clear old files.
	post := routes[3]
	postMap := byKind(post.Prompt)
	if postMap[PartMemory].Tokens <= 0 || postMap[PartFiles].Tokens != 0 || partSum(post.Prompt) != post.Prompt.Tokens {
		t.Fatalf("post-checkpoint parts invalid: mem=%+v files=%+v total=%d", postMap[PartMemory], postMap[PartFiles], partSum(post.Prompt))
	}

	// Verify WriteSharedRouting cleans stale .jsonl.gz sibling file.
	gzStale := filepath.Join(HistoryDir(), day+sharedRoutingPrefix+"abcdef0123456789.jsonl.gz")
	if err := os.MkdirAll(HistoryDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gzStale, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteSharedRouting("abcdef0123456789", day, []byte(`{"id":1,"done":true}`+"\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(gzStale); !os.IsNotExist(err) {
		t.Fatalf("expected stale .jsonl.gz removed, stat err=%v", err)
	}
}

func TestLocalContextCodexRolloutMultiPartBreakdown(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	_ = provider.Path()

	now := time.Now().Local()
	day := now.Format(dayForm)
	ts := now.Add(-10 * time.Minute).UTC().Truncate(time.Second)

	rolloutPath := filepath.Join(home, "codex-rollout.jsonl")
	rolloutLines := strings.Join([]string{
		`{"type":"session_meta","payload":{"id":"codex-local-bd"}}`,
		`{"type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>cwd /work/app</environment_context>"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions for /work/app\n\nFollow rules."}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Please read prompt.go and run tests."}]}}`,
		`{"type":"response_item","payload":{"type":"function_call","name":"exec_command","arguments":"{\"cmd\":\"cat /work/app/prompt.go\"}"}}`,
		`{"type":"response_item","payload":{"type":"function_call_output","output":"package gateway // prompt.go content here"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Done reading prompt.go."}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(rolloutPath, []byte(rolloutLines), 0o600); err != nil {
		t.Fatal(err)
	}

	oldLogCalls := usage.LogCalls
	t.Cleanup(func() { usage.LogCalls = oldLogCalls })
	usage.LogCalls = func(time.Time) []sessions.Call {
		return []sessions.Call{
			{
				Agent:      "codex",
				Session:    "codex-local-bd",
				File:       rolloutPath,
				ResponseID: "resp-codex-1",
				Time:       ts,
				Model:      "gpt-5.4",
				Tokens:     sessions.Tokens{Input: 3000, Output: 100, CacheRead: 12000},
			},
			{
				Agent:      "codex",
				Session:    "codex-local-bd",
				File:       rolloutPath,
				ResponseID: "resp-codex-2",
				Time:       ts.Add(time.Minute),
				Model:      "gpt-5.4",
				Tokens:     sessions.Tokens{Input: 2500, Output: 120, CacheRead: 15500},
			},
		}
	}

	routes, _ := LocalContextRoutesForDays([]string{day})
	if len(routes) != 2 {
		t.Fatalf("got %d routes, want 2", len(routes))
	}
	second := routes[1]
	if second.Prompt == nil || second.Prompt.Tokens != 18000 {
		t.Fatalf("unexpected second prompt: %+v", second.Prompt)
	}
	byKind := map[string]PromptPart{}
	sum := 0
	for _, pt := range second.Prompt.Parts {
		byKind[pt.Kind] = pt
		sum += pt.Tokens
	}
	if sum != second.Prompt.Tokens {
		t.Fatalf("parts sum=%d != prompt.Tokens=%d", sum, second.Prompt.Tokens)
	}
	for _, want := range []string{PartSystem, PartTools, PartMemory, PartFiles, PartChat} {
		if byKind[want].Tokens <= 0 {
			t.Fatalf("missing %s part in codex breakdown: %+v", want, second.Prompt.Parts)
		}
	}
}
