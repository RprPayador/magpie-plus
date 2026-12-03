package sessions

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAgyContextTurnsReadsTranscriptAndTitle(t *testing.T) {
	base := t.TempDir()
	convID := "11111111-2222-3333-4444-555555555555"
	logDir := filepath.Join(base, "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(base, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE conversation_summaries(conversation_id TEXT PRIMARY KEY, title TEXT, preview TEXT, workspace_uris TEXT, last_modified_time TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, 'My Test AGY Talk', 'preview', '[]', '2026-11-17 08:00:00+00:00')`, convID); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	now := time.Now().UTC().Truncate(time.Second)
	day := now.Local().Format("2006-01-02")
	ts := now.Format(time.RFC3339)
	lines := `{"step_index":0,"type":"USER_INPUT","created_at":"` + ts + `","content":"<USER_REQUEST>\nHello AGY\n</USER_REQUEST>"}` + "\n" +
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"` + ts + `","input_tokens":12000,"cache_read_tokens":48000,"output_tokens":320,"content":"Done checking."}` + "\n"
	if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

	turns, stamp := agyContextTurnsIn([]string{base}, []string{day}, "windows")
	if stamp == "" || len(turns) != 1 {
		t.Fatalf("turns=%d stamp=%q, want 1 turn and non-empty stamp", len(turns), stamp)
	}
	if turns[0].Title != "My Test AGY Talk" || turns[0].Input != 12000 || turns[0].CacheRead != 48000 || turns[0].Breakdown.UserTurns != 1 {
		t.Fatalf("unexpected turn: %+v", turns[0])
	}
}
