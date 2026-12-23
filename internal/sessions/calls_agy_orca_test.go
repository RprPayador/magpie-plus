package sessions

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
)

func orcaUserDataForTest(home, appData string) string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "orca")
	case "windows":
		return filepath.Join(appData, "orca")
	default:
		return filepath.Join(home, ".config", "orca")
	}
}

// Orca 1.4.297+ runs each Antigravity CLI (agy) ACP session with its own
// --app-data-dir under <orcaUserData>/agy-sessions/<slot> (or
// ~/.gemini/sessions/<slot> on Windows when userData and ~/.gemini sit on
// different drives). Calls, Sessions, Context turns, Found and Dirs must all
// discover conversations stored in those slots.
func TestAgyCallsInOrca(t *testing.T) {
	const slot = "95b685d11ca07f13bd6c2a7d31fa22e9"
	const convID = "f8dd5efd-4ce8-499e-8359-ac13b3b2dd03"

	for _, c := range []struct {
		name  string
		setup func(t *testing.T, home, appData, dir string) (slotDir, wantRoot string)
	}{
		{
			name: "default orca userData",
			setup: func(t *testing.T, home, appData, _ string) (string, string) {
				root := filepath.Join(orcaUserDataForTest(home, appData), "agy-sessions")
				return filepath.Join(root, slot), root
			},
		},
		{
			name: "ORCA_USER_DATA_PATH override",
			setup: func(t *testing.T, _, _, dir string) (string, string) {
				custom := filepath.Join(dir, "custom-orca-data")
				t.Setenv("ORCA_USER_DATA_PATH", custom)
				root := filepath.Join(custom, "agy-sessions")
				return filepath.Join(root, slot), root
			},
		},
		{
			name: "headless orcad ~/.orca/agy-sessions",
			setup: func(t *testing.T, home, _, _ string) (string, string) {
				root := filepath.Join(home, ".orca", "agy-sessions")
				return filepath.Join(root, slot), root
			},
		},
		{
			name: "cross-drive gemini sessions fallback",
			setup: func(t *testing.T, home, _, _ string) (string, string) {
				root := filepath.Join(home, ".gemini", "sessions")
				return filepath.Join(root, slot), root
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			claude, _ := setup(t)
			dir := filepath.Dir(claude)
			home := filepath.Join(dir, "home")
			appData := filepath.Join(dir, "appdata")
			slotDir, wantRoot := c.setup(t, home, appData, dir)
			copyTree(t, "testdata/agy-t3", slotDir)
			Reset()

			var got []Call
			for _, call := range Calls(time.Time{}) {
				if call.Agent == "agy" {
					got = append(got, call)
				}
			}
			if len(got) != 1 {
				t.Fatalf("want 1 agy call from Orca slot, got %d: %+v", len(got), got)
			}
			at, _ := time.Parse(time.RFC3339, "2026-11-19T01:06:24Z")
			want := Tokens{Input: 1034, CacheRead: 200, Output: 56}
			if g := got[0]; !g.Time.Equal(at) || g.Session != convID || g.Tokens != want {
				t.Errorf("call = %v %s %+v, want %v %s %+v", g.Time, g.Session, g.Tokens, at, convID, want)
			}

			// Found() discovers agy from Orca's slots alone.
			if !slices.Contains(Found(), "agy") {
				t.Errorf("Found() = %v, want agy", Found())
			}

			// Dirs() lists the Orca agy-sessions root once, not each slot hash.
			dirs := Dirs()
			if !slices.ContainsFunc(dirs, func(d string) bool { return sameDir(d, wantRoot) }) {
				t.Errorf("Dirs() = %v, want root %s", dirs, wantRoot)
			}
			if slices.ContainsFunc(dirs, func(d string) bool { return sameDir(d, slotDir) }) {
				t.Errorf("Dirs() should list root %s rather than slot %s", wantRoot, slotDir)
			}

			// Sessions list includes Orca agy conversations read-only with no bare resume.
			s := find(t, List(0), "agy", convID)
			if !s.ReadOnly || s.Resume != "" {
				t.Errorf("Orca agy session ReadOnly=%v Resume=%q, want true and empty", s.ReadOnly, s.Resume)
			}

			// Request content lookup works for Orca agy calls.
			if content, err := ContentOf(got[0]); err != nil || len(content.Input)+len(content.Output) == 0 {
				t.Errorf("ContentOf(orca agy call): err=%v input=%d output=%d", err, len(content.Input), len(content.Output))
			}

			// Context turns read Orca slots under agent "agy", not "antigravity".
			now := time.Now().UTC().Truncate(time.Second)
			day := now.Local().Format("2006-01-02")
			ts := now.Format(time.RFC3339)
			fresh := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","created_at":"` + ts + `","content":"<USER_REQUEST>\nCheck Orca slot\n</USER_REQUEST>"}` + "\n" +
				`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","created_at":"` + ts + `","input_tokens":500,"cache_read_tokens":100,"output_tokens":40,"content":"OK"}` + "\n"
			trPath := filepath.Join(slotDir, "brain", convID, ".system_generated", "logs", "transcript_full.jsonl")
			if err := os.WriteFile(trPath, []byte(fresh), 0o644); err != nil {
				t.Fatal(err)
			}
			turns, stamp := AgyContextTurnsForDays([]string{day})
			if stamp == "" || len(turns) != 1 {
				t.Fatalf("AgyContextTurnsForDays: turns=%d stamp=%q, want 1", len(turns), stamp)
			}
			if turns[0].Agent != "agy" || turns[0].ConvID != convID || turns[0].Input != 500 {
				t.Errorf("context turn = %+v, want agent=agy convID=%s input=500", turns[0], convID)
			}
		})
	}
}

// If Orca migrates or copies a conversation UUID from ~/.gemini/antigravity-cli
// into an Orca agy-sessions slot, magpie must count and list the fresher copy
// once rather than double-counting both files.
func TestAgyDedupeAcrossCliAndOrcaSlot(t *testing.T) {
	claude, _ := setup(t)
	dir := filepath.Dir(claude)
	home := filepath.Join(dir, "home")
	appData := filepath.Join(dir, "appdata")

	const convID = "f8dd5efd-4ce8-499e-8359-ac13b3b2dd03"
	cliDir := filepath.Join(home, ".gemini", "antigravity-cli")
	slotDir := orcaAgySlot(orcaUserDataForTest(home, appData), "duplicate-session")
	copyTree(t, "testdata/agy-t3", cliDir)
	copyTree(t, "testdata/agy-t3", slotDir)

	// Make the Orca slot copy newer with an extra model turn.
	cliTr := filepath.Join(cliDir, "brain", convID, ".system_generated", "logs", "transcript_full.jsonl")
	slotTr := filepath.Join(slotDir, "brain", convID, ".system_generated", "logs", "transcript_full.jsonl")
	b, err := os.ReadFile(slotTr)
	if err != nil {
		t.Fatal(err)
	}
	extra := `{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-19T01:07:00Z","input_tokens":400,"cache_read_tokens":50,"output_tokens":20,"content":"Second turn."}` + "\n"
	if err := os.WriteFile(slotTr, append(b, extra...), 0o644); err != nil {
		t.Fatal(err)
	}
	older := time.Now().Add(-10 * time.Minute)
	newer := time.Now().Add(-1 * time.Minute)
	_ = os.Chtimes(cliTr, older, older)
	_ = os.Chtimes(slotTr, newer, newer)
	Reset()

	var calls []Call
	for _, c := range Calls(time.Time{}) {
		if c.Agent == "agy" {
			calls = append(calls, c)
		}
	}
	if len(calls) != 2 {
		t.Fatalf("want 2 deduplicated calls from fresher Orca copy, got %d: %+v", len(calls), calls)
	}
	if n := count(List(0), "agy"); n != 1 {
		t.Fatalf("want 1 deduplicated agy session, got %d", n)
	}
}
