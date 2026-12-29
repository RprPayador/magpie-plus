//go:build windows

package main

import (
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func createWindowsJunction(t *testing.T, link, target string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("cmd", "/C", "mklink", "/J", link, target)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("mklink /J %q %q failed: %v\n%s", link, target, err, out)
	}
	t.Cleanup(func() { _ = os.Remove(link) })
}

func TestWindowsJunctionRejectionAllLayers(t *testing.T) {
	globalStepDBCache.clear()
	dirs := testPaths(t)
	now := time.Now().Truncate(time.Second)
	since := now.Add(-time.Hour)
	at := now.Add(-10 * time.Minute)

	// Prepare a real target directory with valid CLI log and DB.
	secretDir := t.TempDir()
	writeCLILog(t, secretDir, account, "resp-junction-leak")
	makeStep(t, secretDir, "resp-junction-leak", at)

	// 1. Junction as Orca root via ORCA_USER_DATA.
	orcaJunction := filepath.Join(t.TempDir(), "orca-junction")
	createWindowsJunction(t, orcaJunction, secretDir)
	if isRegularDir(orcaJunction) {
		t.Fatalf("isRegularDir(%q) must return false for Windows Directory Junction", orcaJunction)
	}
	t.Setenv("ORCA_USER_DATA", orcaJunction)

	// 2. Junction as agy-sessions under roaming/orca.
	orcaReal := filepath.Join(dirs.roaming, "orca")
	createWindowsJunction(t, filepath.Join(orcaReal, "agy-sessions"), secretDir)

	// 3. Junction as slot/brain under ~/.gemini/sessions.
	sessSlot := filepath.Join(dirs.home, ".gemini", "sessions", "slot-junction-brain")
	writeCLILog(t, sessSlot, account, "resp-junction-brain")
	makeStep(t, sessSlot, "resp-junction-brain", at)
	createWindowsJunction(t, filepath.Join(sessSlot, "brain"), t.TempDir())

	// 4. Junction as log and conversations under ~/.gemini/antigravity-cli.
	cli := filepath.Join(dirs.home, ".gemini", "antigravity-cli")
	createWindowsJunction(t, filepath.Join(cli, "log"), filepath.Join(secretDir, "log"))
	createWindowsJunction(t, filepath.Join(cli, "conversations"), filepath.Join(secretDir, "conversations"))

	calls, _ := dirs.nativeWithDiag(t.Context(), scope{CLI: true}, account, since, now, nil)
	if len(calls) != 0 {
		t.Fatalf("expected all Windows Junction layers rejected, got %+v", calls)
	}

	// 5. Junction as desktop root must be rejected by desktopAccount and desktopWatch.
	desktopTarget := t.TempDir()
	fixture(t, filepath.Join(desktopTarget, "app_storage.json"), map[string]string{"agy.onboarding.lastLoginUsername": account})
	desktopJunction := filepath.Join(dirs.roaming, "Antigravity")
	createWindowsJunction(t, desktopJunction, desktopTarget)
	if got := desktopAccount(desktopJunction); got != "" {
		t.Fatalf("desktopAccount accepted Windows Junction: %q", got)
	}
}

func TestWindowsConcurrentWALActiveWriterNoLockViolation(t *testing.T) {
	globalStepDBCache.clear()
	now := time.Now().Truncate(time.Second)
	since := now.Add(-time.Hour)
	dbPath := filepath.Join(t.TempDir(), "conv-win-wal.db")

	writerDB, err := sql.Open("sqlite", dbPath+"?_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer writerDB.Close()
	initStepTables(t, writerDB)
	insertTestStep(t, writerDB, "resp-win-wal-1", "gemini-4-neon-d", now.Add(-10*time.Minute), now.Add(-10*time.Minute+time.Second), tokens{Input: 2000, Output: 400}, 0, true)

	// Hold an active write transaction open so SQLite maintains mandatory
	// byte-range locks on -shm while stepsWithDiag() copies .db + -wal.
	tx, err := writerDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO gen_metadata(idx,data) VALUES(?,?)", 1, protoField(1, protoField(19, []byte("gemini-4-carbon-d")))); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}

	got, diag, err := stepsWithDiag(t.Context(), dbPath, since, now, func(call) bool { return true })
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("stepsWithDiag failed under active Windows WAL lock: %v", err)
	}
	if diag.missingMeta != 0 || len(got) != 1 || got[0].ID != "resp-win-wal-1" {
		_ = tx.Rollback()
		t.Fatalf("unexpected result under active Windows WAL lock: got=%+v diag=%+v", got, diag)
	}

	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := writerDB.Close(); err != nil {
		t.Fatal(err)
	}

	// Simulate orphan WAL on Windows: delete -shm while keeping non-empty -wal.
	if err := os.Remove(dbPath + "-shm"); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	globalStepDBCache.clear()
	gotOrphan, _, err := steps(t.Context(), dbPath, since, now, func(call) bool { return true })
	if err != nil || len(gotOrphan) != 1 || gotOrphan[0].ID != "resp-win-wal-1" {
		t.Fatalf("Windows orphan WAL recovery failed: got=%+v err=%v", gotOrphan, err)
	}
}
