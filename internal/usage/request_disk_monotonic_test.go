package usage

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/sessions"
	"github.com/yetone/magpie/internal/settings"
)

func TestDiskEntryKnownMatchesReadDiskEntry(t *testing.T) {
	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.Local)
	for _, tc := range []struct {
		name      string
		forwarded bool
		empty     bool
	}{
		{"local_non_empty", false, false},
		{"forwarded_non_empty", true, false},
		{"local_empty", false, true},
		{"forwarded_empty", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &rowChunk{
				Source: sessions.CallSource{
					Path:     filepath.Join(t.TempDir(), tc.name+".jsonl"),
					Key:      "agy:test-" + tc.name,
					Agent:    "agy",
					Size:     4096,
					Modified: now.Add(-time.Hour),
				},
			}
			if !tc.empty {
				r := Row{
					Record: Record{
						Time:   now.Add(-30 * time.Minute),
						Agent:  "agy",
						Model:  "gemini-4-neon",
						Input:  1000,
						Output: 100,
						Status: 200,
					},
					Source: "log",
				}
				if tc.forwarded {
					r.Via = "peer-a"
				}
				c.add(r, "agy:test:1", 0, false)
			} else {
				c.forwarded = tc.forwarded
				c.Archive = []byte{0x01} // non-empty archive placeholder for empty chunk
			}
			raw := diskEntry(nil, c)
			if len(raw) == 0 {
				t.Fatal("diskEntry returned empty bytes")
			}
			gotChunk, err := readDiskEntry(raw)
			if err != nil {
				t.Fatalf("readDiskEntry: %v", err)
			}
			path, known, ok := diskEntryKnown(raw)
			if !ok {
				t.Fatal("diskEntryKnown returned ok=false")
			}
			if string(path) != gotChunk.Source.Path {
				t.Fatalf("path=%q, want %q", path, gotChunk.Source.Path)
			}
			if known.size != gotChunk.Source.Size || known.modified != gotChunk.Source.Modified.UnixNano() {
				t.Fatalf("size/mod=%+v, want size=%d mod=%d", known, gotChunk.Source.Size, gotChunk.Source.Modified.UnixNano())
			}
			wantLatest := int64(0)
			if !gotChunk.Latest.IsZero() {
				wantLatest = gotChunk.Latest.UnixNano()
			}
			if known.latest != wantLatest {
				t.Fatalf("latest=%d, want %d (forwarded=%v)", known.latest, wantLatest, tc.forwarded)
			}
			if !tc.empty && known.latest == 0 {
				t.Fatalf("non-empty chunk decoded latest=0")
			}
			if size, mod, arch, ok := diskEntryArchive(raw); !ok || size != gotChunk.Source.Size || mod != gotChunk.Source.Modified.UnixNano() || len(arch) == 0 {
				t.Fatalf("diskEntryArchive mismatch: ok=%v size=%d mod=%d len=%d", ok, size, mod, len(arch))
			}
		})
	}

	t.Run("corrupt_non_empty_zero_latest_fails_open", func(t *testing.T) {
		var b []byte
		for _, s := range []string{"/tmp/bad.jsonl", "agy:bad", "agy"} {
			b = appendDiskString(b, s)
		}
		b = binary.AppendUvarint(b, 1234) // size
		b = binary.AppendUvarint(b, uint64(now.UnixNano()))
		b = binary.AppendUvarint(b, 5) // count > 0
		b = binary.AppendUvarint(b, 0) // forwarded
		b = binary.AppendUvarint(b, 0) // corrupt latest == 0!
		if _, _, ok := diskEntryKnown(b); ok {
			t.Fatal("expected diskEntryKnown to reject count>0 with latest==0")
		}
	})
}

func TestToDiskRetainsExistingUnlistedEntries(t *testing.T) {
	pageHome(t)
	now := holdClock(t, time.Date(2026, 12, 21, 14, 0, 0, 0, time.Local))
	dir := t.TempDir()
	existing := filepath.Join(dir, "existing.jsonl")
	deleted := filepath.Join(dir, "deleted.jsonl")
	if err := os.WriteFile(existing, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(deleted, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	makeChunk := func(path string) *rowChunk {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		c := &rowChunk{
			Source: sessions.CallSource{Path: path, Key: "agy:" + filepath.Base(path), Agent: "agy", Size: fi.Size(), Modified: fi.ModTime()},
		}
		c.add(Row{Record: Record{Time: now.Add(-time.Hour), Agent: "agy", Model: "m", Input: 100, Output: 10}, Source: "log"}, "m:"+path, 0, false)
		return c.pack()
	}

	root, meta := "test-root", "test-meta"
	initial := map[string]*rowChunk{
		existing: makeChunk(existing),
		deleted:  makeChunk(deleted),
	}
	if err := toDisk(root, meta, initial, map[string]bool{existing: true, deleted: true}); err != nil {
		t.Fatal(err)
	}
	// Delete one file on disk, keep the other on disk, then simulate a partial
	// discovery scan (empty `on`) writing a save.
	if err := os.Remove(deleted); err != nil {
		t.Fatal(err)
	}
	if err := toDisk(root, meta, map[string]*rowChunk{}, map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	known := readDiskKnown(root, meta)
	if _, ok := known[existing]; !ok {
		t.Fatalf("existing file omitted from partial scan was dropped from requests-v1.bin")
	}
	if _, ok := known[deleted]; ok {
		t.Fatalf("confirmed-deleted file should have been dropped from requests-v1.bin")
	}
}

func TestPageDiskWriteSkipsDegenerateZero(t *testing.T) {
	pageHome(t)
	now := holdClock(t, time.Date(2026, 12, 21, 14, 0, 0, 0, time.Local))
	cut := time.Date(now.Year(), now.Month(), now.Day()-heatRecent, 0, 0, 0, 0, now.Location())
	since := cut.AddDate(0, 0, -5)
	pass := &cellPass{names: true}
	f := Filter{Agent: "agy"}
	scope := pageScopeOf(time.Time{}, f, pass)

	if err := pageDiskWriteScoped("key-good", scope, cut, since, &chunkPart{kept: 42}); err != nil {
		t.Fatal(err)
	}
	// Degenerate kept=0 write under the same scope must be skipped.
	if err := pageDiskWriteScoped("key-zero", scope, cut, since, &chunkPart{kept: 0}); err != nil {
		t.Fatal(err)
	}
	if _, _, found := pageDiskRead("key-zero"); found {
		t.Fatal("degenerate kept=0 entry should not have been written to page-v1.json")
	}
	if part, _, found := pageDiskRead("key-good"); !found || part.kept != 42 {
		t.Fatalf("previous non-empty entry lost: found=%v part=%+v", found, part)
	}

	// After an explicit user clear advances usageCleared, scope changes and
	// kept=0 is allowed.
	if err := settings.ClearUsage("", "", now); err != nil {
		t.Fatal(err)
	}
	readCleared()
	scopeAfterClear := pageScopeOf(time.Time{}, f, pass)
	if scopeAfterClear == scope {
		t.Fatal("expected pageScopeOf to change after ClearUsage")
	}
	if err := pageDiskWriteScoped("key-zero-cleared", scopeAfterClear, cut, since, &chunkPart{kept: 0}); err != nil {
		t.Fatal(err)
	}
	if _, _, found := pageDiskRead("key-zero-cleared"); !found {
		t.Fatal("kept=0 after ClearUsage should be persisted")
	}
}

func TestAgyMultiSlotCodexAndKeptMonotonicRetention(t *testing.T) {
	pageHome(t)
	least := requestDiskLeast
	requestDiskLeast = 1
	t.Cleanup(func() { requestDiskLeast = least })

	orcaData := filepath.Join(t.TempDir(), "orca-data")
	t.Setenv("ORCA_USER_DATA_PATH", orcaData)

	now := holdClock(t, time.Date(2026, 12, 21, 16, 0, 0, 0, time.Local))
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())

	writeAgySlot := func(slotHex, convID string, at time.Time, steps [][3]int) string {
		t.Helper()
		p := filepath.Join(orcaData, "agy-sessions", slotHex, "brain", convID, ".system_generated", "logs", "transcript_full.jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		var data []byte
		for idx, st := range steps {
			line, _ := json.Marshal(map[string]any{
				"step_index":        idx + 1,
				"source":            "MODEL",
				"type":              "PLANNER_RESPONSE",
				"status":            "DONE",
				"created_at":        at.Add(time.Duration(idx) * time.Minute).UTC().Format(time.RFC3339),
				"input_tokens":      st[0],
				"cache_read_tokens": st[1],
				"output_tokens":     st[2],
			})
			data = append(data, line...)
			data = append(data, '\n')
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// 1. Two settled Orca AGY slots from yesterday (inside 24h & 7d) + one settled
	//    from earlier today (idle > 2h) + one active today (idle 10m).
	slotY1 := writeAgySlot("000000000000000000000000000000a1", "agy-y1", todayStart.Add(-4*time.Hour), [][3]int{{1000, 200, 50}, {1200, 300, 60}})
	slotY2 := writeAgySlot("000000000000000000000000000000a2", "agy-y2", todayStart.Add(-3*time.Hour), [][3]int{{800, 100, 40}})
	slotT1 := writeAgySlot("000000000000000000000000000000a3", "agy-t1", todayStart.Add(2*time.Hour), [][3]int{{900, 150, 45}, {950, 200, 55}})
	_ = writeAgySlot("000000000000000000000000000000a4", "agy-live", now.Add(-10*time.Minute), [][3]int{{500, 50, 25}})

	// 2. One settled direct Codex rollout from earlier today (idle > 2h).
	codexAt := todayStart.Add(3 * time.Hour)
	codexPath := filepath.Join(sessions.CodexDir(), "sessions", "2026", "12", "21", "rollout-2026-12-21T03-00-00-cx1.jsonl")
	writeCodexCall(t, codexPath, "cx1", "native-cx1", `"cli"`, "resp-cx1", "gpt-6.3-astra", "high", codexAt, 2000, 120)
	if err := os.Chtimes(codexPath, codexAt, codexAt); err != nil {
		t.Fatal(err)
	}

	// Expected counts:
	// - AGY total (24h / 7d / 30d / All): 2 + 1 + 2 + 1 = 6 calls
	// - AGY today: 2 (slotT1) + 1 (agy-live) = 3 calls
	// - Codex total (today / 24h / 7d / 30d / All): 1 call
	// - Combined: today=4, 24h=7, 7d=7, 30d=7, all=7
	last24, _ := LastOf(24 * time.Hour)

	assertExact := func(stage string) {
		t.Helper()
		for _, tc := range []struct {
			name   string
			period Period
			agent  string
			want   int
		}{
			{"all_total", All, "", 7},
			{"month_total", Month, "", 7},
			{"week_total", Week, "", 7},
			{"24h_total", last24, "", 7},
			{"today_total", Today, "", 4},
			{"24h_agy", last24, "agy", 6},
			{"today_agy", Today, "agy", 3},
			{"7d_agy", Week, "agy", 6},
			{"today_codex", Today, "codex", 1},
		} {
			p := QueryPage(tc.period, Filter{Agent: tc.agent}, 0, 100)
			if p.Total != tc.want {
				t.Fatalf("%s [%s]: total=%d, want %d", stage, tc.name, p.Total, tc.want)
			}
		}
		if got := len(sessions.Calls(time.Time{})); got != 7 {
			t.Fatalf("%s sessions.Calls(All): got %d, want 7 (zero double-counting)", stage, got)
		}
	}

	// Stage 1: Initial cold build populates requests-v1.bin AND monotonically
	// checkpoints settled sessions into kept-calls.
	assertExact("cold")
	requestDiskSaves.Wait()

	keptAgy := filepath.Join(settings.Dir(), "kept-calls", "agy", "2026-12.json")
	keptCodex := filepath.Join(settings.Dir(), "kept-calls", "codex", "2026-12.json")
	fiAgy1, err := os.Stat(keptAgy)
	if err != nil {
		t.Fatalf("expected monotonic kept-calls file %s: %v", keptAgy, err)
	}
	if _, err := os.Stat(keptCodex); err != nil {
		t.Fatalf("expected monotonic kept-calls file %s: %v", keptCodex, err)
	}

	// Stage 2: ForgetPages + sessions.Reset + trim(0) — reloads diskKnown from
	// requests-v1.bin; must keep 100% of sessions with zero drops and zero
	// double-counting.
	ForgetPages()
	sessions.Reset()
	assertExact("after_forget_and_diskKnown_reload")

	// Low-churn check: repeated query must not rewrite unchanged kept-calls file.
	fiAgy2, err := os.Stat(keptAgy)
	if err != nil {
		t.Fatal(err)
	}
	if !fiAgy2.ModTime().Equal(fiAgy1.ModTime()) || fiAgy2.Size() != fiAgy1.Size() {
		t.Fatalf("kept-calls file churned on unchanged re-read: before=(%d,%v) after=(%d,%v)",
			fiAgy1.Size(), fiAgy1.ModTime(), fiAgy2.Size(), fiAgy2.ModTime())
	}

	// Stage 3: Remove settled AGY slotY1, slotY2, slotT1 AND settled codexPath
	// AND wipe calls-v15 shards (so keepGone cannot rescue them) to prove
	// monotonic kept-calls preserves 100% of historical calls!
	savedY1, _ := os.ReadFile(slotY1)
	if err := os.Remove(slotY1); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(slotY2); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(slotT1); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(codexPath); err != nil {
		t.Fatal(err)
	}
	_ = os.RemoveAll(filepath.Join(filepath.Dir(sessions.CachePath()), "calls-v15"))
	ForgetPages()
	sessions.Reset()
	assertExact("after_live_files_removed")

	// Stage 4: Restore slotY1 back onto disk — must NOT double-count!
	if err := os.WriteFile(slotY1, savedY1, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(slotY1, todayStart.Add(-4*time.Hour), todayStart.Add(-4*time.Hour)); err != nil {
		t.Fatal(err)
	}
	ForgetPages()
	sessions.Reset()
	assertExact("after_live_file_restored")
}
