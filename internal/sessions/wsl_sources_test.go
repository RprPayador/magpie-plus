package sessions

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A copied Claude conversation can continue both in Windows and a WSL
// distro. Existing grouping keeps its native id; the row must disclose both
// origins instead of claiming that every file came from the first one.
func TestWSLCopiedSessionSources(t *testing.T) {
	home, _ := wslDistro(t)
	copyTree(t, "testdata/claude", os.Getenv("CLAUDE_CONFIG_DIR"))
	const id = "11111111-2222-3333-4444-555555555555"
	var found []Session
	for _, s := range List(0) {
		if s.Agent == "claude" && s.ID == id {
			found = append(found, s)
		}
		if s.Agent == "pi" && len(s.Sources) != 0 {
			t.Errorf("single-origin Pi has merged sources: %v", s.Sources)
		}
	}
	if len(found) != 1 {
		t.Fatalf("existing same-id grouping changed: %+v", found)
	}
	s := found[0]
	if !slices.Equal(s.Sources, []string{"", "Ubuntu"}) {
		t.Fatalf("merged origins %v, want native and Ubuntu", s.Sources)
	}
	if strings.HasPrefix(s.Path, home) != (s.WSL == "Ubuntu") {
		t.Errorf("native action source disagrees with path: %q %q", s.WSL, s.Path)
	}
	if !strings.Contains(s.Resume, id) {
		t.Errorf("resume lost native id: %s", s.Resume)
	}
	// A different native id remains a separate, single-origin session.
	dir := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "-work-local")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const other = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	body := `{"type":"user","sessionId":"` + other + `","cwd":"C:\\work\\local","timestamp":"2026-11-07T00:12:46Z","message":{"role":"user","content":"A distinct local conversation"}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, other+".jsonl"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	local := find(t, List(0), "claude", other)
	if local.WSL != "" || len(local.Sources) != 0 || local.ID != other {
		t.Errorf("distinct source changed: %+v", local)
	}
}
