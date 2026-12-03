package sessions

import (
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
)

// The workspace URIs and empty child title reproduce the Windows report:
// a main conversation and its image-generator run both name two folders.
func TestAntigravityWorkspaceChildren(t *testing.T) {
	for _, insiders := range []bool{false, true} {
		t.Run(map[bool]string{false: "stable", true: "insiders"}[insiders], func(t *testing.T) {
			claude, _ := setup(t)
			home := filepath.Join(filepath.Dir(claude), "home")
			const parent = "883a1853-825f-48cd-baea-d615ece15d9c"
			const child = "6a8ade99-4772-42a3-92c1-650fdfc17292"
			for _, id := range []string{parent, child} {
				antigravityFixture(t, home, id)
			}
			dir := filepath.Join(home, ".gemini", "antigravity")
			prefix := ""
			if insiders {
				next := filepath.Join(home, ".gemini", "antigravity-insiders")
				if err := os.Rename(dir, next); err != nil {
					t.Fatal(err)
				}
				dir, prefix = next, "insiders-"
			}
			db, err := sql.Open("sqlite", filepath.Join(dir, "conversation_summaries.db")+"?_pragma=journal_mode(WAL)")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(antigravitySummariesSchema); err != nil {
				t.Fatal(err)
			}
			for _, row := range []struct{ id, title, parent, agent string }{
				{parent, "AlbumShare", "", ""}, {child, "", parent, "image-generator"},
			} {
				_, err := db.Exec(`INSERT INTO conversation_summaries
     (conversation_id,title,preview,last_modified_time,workspace_uris,last_user_input_time,parent_conversation_id,agent_name,project_id)
     VALUES (?,?,'','2026-11-07 00:12:46+00:00',?,'2026-11-07 00:12:43+00:00',?,?,'album-project')`,
					row.id, row.title, `["file:///d%3A/temp","file:///d%3A/album%20share"]`, row.parent, row.agent)
				if err != nil {
					t.Fatal(err)
				}
			}
			ss := List(0)
			p, c := find(t, ss, "antigravity", prefix+parent), find(t, ss, "antigravity", prefix+child)
			want := []string{agyFolder("file:///d%3A/temp", runtime.GOOS), agyFolder("file:///d%3A/album%20share", runtime.GOOS)}
			for _, s := range []Session{p, c} {
				if !slices.Equal(s.Workspaces, want) || s.Cwd != want[0] {
					t.Errorf("workspaces %+v cwd %q, want %+v with first cwd", s.Workspaces, s.Cwd, want)
				}
			}
			if c.Title != "image-generator" || c.Role != "subagent" || c.ParentSession != prefix+parent {
				t.Errorf("child title=%q role=%q parent=%q", c.Title, c.Role, c.ParentSession)
			}
			if p.ParentSession != "" || p.Role != "" {
				t.Errorf("main marked as child: %+v", p)
			}
			// Nesting is display metadata: each conversation's row shows its own
			// tokens, but a call written in both databases under one vendor
			// response is counted once in usage (antigravityCallID).
			if p.Tokens.zero() || p.Tokens != c.Tokens {
				t.Errorf("parent/child accounting differs: %+v %+v", p.Tokens, c.Tokens)
			}
			var sum Tokens
			var n int
			for _, call := range Calls(time.Time{}) {
				if call.Agent == "antigravity" {
					sum.add(call.Tokens)
					n++
				}
			}
			if n != 4 || sum != p.Tokens {
				t.Errorf("calls=%d tokens=%+v want 4 and %+v", n, sum, p.Tokens)
			}
			// Metadata-only changes must replace an already listed child even if
			// its conversation database has not changed.
			if _, err := db.Exec(`UPDATE conversation_summaries SET agent_name='reviewer', workspace_uris='["file:///d%3A/temp","file:///d%3A/other"]' WHERE conversation_id=?`, child); err != nil {
				t.Fatal(err)
			}
			c = find(t, List(0), "antigravity", prefix+child)
			if c.Title != "reviewer" || len(c.Workspaces) != 2 || c.Workspaces[1] != agyFolder("file:///d%3A/other", runtime.GOOS) {
				t.Errorf("stale metadata: %+v", c)
			}
		})
	}
}

func TestAgyOptionalSummaryColumns(t *testing.T) {
	for _, extra := range []string{"", ",preview TEXT", ",agent_name TEXT,parent_conversation_id TEXT,project_id TEXT"} {
		t.Run(extra, func(t *testing.T) {
			db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "summary.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`CREATE TABLE conversation_summaries(conversation_id TEXT,title TEXT,workspace_uris TEXT,last_modified_time TEXT` + extra + `)`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO conversation_summaries(conversation_id,title,workspace_uris,last_modified_time) VALUES ('old','Old title','["https://example.com/not-local","file:///work/a","file:///work/b","file:///work/a"]','2026-11-07 00:12:46+00:00')`); err != nil {
				t.Fatal(err)
			}
			rows, ok := agyRows(db)
			s := rows["old"]
			if !ok || s.Title != "Old title" || len(s.Workspaces) != 2 || s.Cwd != agyFolder("file:///work/a", runtime.GOOS) || s.Parent != "" {
				t.Errorf("legacy summary lost: %+v ok=%v", s, ok)
			}
		})
	}
}

// The CLI shares summary metadata with the app, including conversations
// whose only available content is their summary row.
func TestAgyRowOnlyChildIdentity(t *testing.T) {
	dir := putAgy(t)
	const id = "6a8ade99-4772-42a3-92c1-650fdfc17292"
	db, err := sql.Open("sqlite", filepath.Join(dir, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// The recorded CLI fixture predates these columns. Add only the optional
	// child metadata to exercise that intermediate schema too.
	for _, column := range []string{"parent_conversation_id", "agent_name"} {
		rows, err := db.Query("SELECT * FROM conversation_summaries LIMIT 0")
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		rows.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(columns, column) {
			if _, err := db.Exec("ALTER TABLE conversation_summaries ADD COLUMN " + column + " TEXT"); err != nil {
				t.Fatal(err)
			}
		}
	}
	_, err = db.Exec(`INSERT INTO conversation_summaries(conversation_id,title,preview,workspace_uris,last_modified_time,last_user_input_time,parent_conversation_id,agent_name)
 VALUES (?,'','','["file:///work/a","file:///work/b"]','2026-11-07 00:12:46+00:00','2026-11-07 00:12:43+00:00',?,'self')`, id, agyTwoTurns)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "conversations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "conversations", id+".db"), []byte("not read for row-only metadata"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A CLI subagent is filed under the conversation that started it
	// (agyFold): the row-only child is its parent's subagent, its
	// agent_name the subagent's kind, not a conversation of its own.
	ss := List(0)
	for _, s := range ss {
		if s.Agent == "agy" && s.ID == id {
			t.Fatalf("row-only CLI child listed on its own: %+v", s)
		}
	}
	parent := find(t, ss, "agy", agyTwoTurns)
	var sub *Subagent
	for i := range parent.Subagents {
		if parent.Subagents[i].ID == id {
			sub = &parent.Subagents[i]
		}
	}
	if sub == nil || sub.Kind != "self" {
		t.Fatalf("row-only child not folded as a self subagent: %+v", parent.Subagents)
	}
}
