package sqlitedb

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func createWALDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA wal_autocheckpoint=0",
		"CREATE TABLE items(id INTEGER PRIMARY KEY, val TEXT)",
		"INSERT INTO items VALUES(1, 'from-wal')",
	} {
		if _, err := db.Exec(q); err != nil {
			db.Close()
			t.Fatalf("%s: %v", q, err)
		}
	}
	return db
}

func TestOpenReadOnlyActiveWALUsesIsolatedSnapshotAndPragmas(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "active.db")
	writer := createWALDB(t, path)
	defer writer.Close()

	wal := WALState(path)
	if !wal.WAL || !wal.SHM {
		t.Fatalf("expected active WAL with both -wal and -shm, got %+v", wal)
	}

	db, done, err := OpenReadOnly(path, wal)
	if err != nil {
		t.Fatalf("OpenReadOnly(active WAL): %v", err)
	}
	defer done()

	// Verify we are reading from an isolated temp snapshot, not the live DB.
	var seq int
	var name, file string
	if err := db.QueryRow("PRAGMA database_list").Scan(&seq, &name, &file); err != nil {
		t.Fatalf("PRAGMA database_list: %v", err)
	}
	if filepath.Clean(file) == filepath.Clean(path) {
		t.Fatalf("active WAL opened live DB directly instead of temp snapshot: %s", file)
	}
	if !strings.Contains(filepath.Base(filepath.Dir(file)), "magpie-sqlite-") {
		t.Fatalf("expected temp snapshot dir, got %s", file)
	}

	// Verify data written only to -wal is readable.
	var got string
	if err := db.QueryRow("SELECT val FROM items WHERE id = 1").Scan(&got); err != nil || got != "from-wal" {
		t.Fatalf("SELECT val = %q, %v; want from-wal", got, err)
	}

	// Verify query_only(1) and trusted_schema(0) PRAGMAs are active.
	var queryOnly, trustedSchema int
	if err := db.QueryRow("PRAGMA query_only").Scan(&queryOnly); err != nil || queryOnly != 1 {
		t.Fatalf("PRAGMA query_only = %d, %v; want 1", queryOnly, err)
	}
	if err := db.QueryRow("PRAGMA trusted_schema").Scan(&trustedSchema); err != nil || trustedSchema != 0 {
		t.Fatalf("PRAGMA trusted_schema = %d, %v; want 0", trustedSchema, err)
	}
	if _, err := db.Exec("INSERT INTO items VALUES(2, 'nope')"); err == nil {
		t.Fatal("expected INSERT to fail under query_only(1)")
	}

	// Verify done() removes the temporary snapshot directory.
	snapDir := filepath.Dir(file)
	done()
	if _, err := os.Stat(snapDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temp snapshot dir %s was not cleaned up: %v", snapDir, err)
	}
}

func TestOpenReadOnlyWALWithoutSHM(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "orphaned.db")
	writer := createWALDB(t, path)
	// Copy .db and -wal into a second dir without -shm to simulate a crashed writer.
	orphanDir := t.TempDir()
	orphanDB := filepath.Join(orphanDir, "orphaned.db")
	rem := DefaultMaxBytes
	if _, err := copyFileLimited(path, orphanDB, &rem, false); err != nil {
		writer.Close()
		t.Fatal(err)
	}
	if _, err := copyFileLimited(path+"-wal", orphanDB+"-wal", &rem, false); err != nil {
		writer.Close()
		t.Fatal(err)
	}
	writer.Close()

	wal := WALState(orphanDB)
	if !wal.WAL || wal.SHM {
		t.Fatalf("expected WAL=true SHM=false, got %+v", wal)
	}
	db, done, err := OpenReadOnly(orphanDB, wal)
	if err != nil {
		t.Fatalf("OpenReadOnly(WAL without SHM): %v", err)
	}
	defer done()

	var got string
	if err := db.QueryRow("SELECT val FROM items WHERE id = 1").Scan(&got); err != nil || got != "from-wal" {
		t.Fatalf("SELECT val = %q, %v; want from-wal", got, err)
	}
	// Source folder must still have no -shm file created.
	if _, err := os.Stat(orphanDB + "-shm"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source folder gained -shm: %v", err)
	}
}

func TestOpenReadOnlyRejectsSymlinkAndOversizedFile(t *testing.T) {
	dir := t.TempDir()
	realDB := filepath.Join(dir, "real.db")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(realDB))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE t(x TEXT); INSERT INTO t VALUES('ok')"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()

	// Oversized check on direct non-WAL open.
	if _, done, err := OpenReadOnlyWithOptions(realDB, WAL{}, ReadOnlyOptions{MaxBytes: 16}); !errors.Is(err, ErrTooLarge) {
		if done != nil {
			done()
		}
		t.Fatalf("expected ErrTooLarge on non-WAL open, got %v", err)
	}
	// Oversized check on snapshot open.
	if _, done, err := OpenReadOnlyWithOptions(realDB, WAL{WAL: true}, ReadOnlyOptions{MaxBytes: 16}); !errors.Is(err, ErrTooLarge) {
		if done != nil {
			done()
		}
		t.Fatalf("expected ErrTooLarge on snapshot open, got %v", err)
	}

	// Symlink check on both direct and snapshot open.
	linkDB := filepath.Join(dir, "link.db")
	if err := os.Symlink(realDB, linkDB); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, done, err := OpenReadOnlyWithOptions(linkDB, WAL{}, ReadOnlyOptions{StrictLstat: true}); !errors.Is(err, ErrNotRegular) {
		if done != nil {
			done()
		}
		t.Fatalf("expected ErrNotRegular for symlinked DB (direct), got %v", err)
	}
	if _, done, err := OpenReadOnlyWithOptions(linkDB, WAL{WAL: true}, ReadOnlyOptions{StrictLstat: true}); !errors.Is(err, ErrNotRegular) {
		if done != nil {
			done()
		}
		t.Fatalf("expected ErrNotRegular for symlinked DB (snapshot), got %v", err)
	}
}

func TestOpenReadOnlyRetriesOnFingerprintMismatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "retry.db")
	writer := createWALDB(t, path)
	defer writer.Close()

	origStat := statSnapshotFn
	origSleep := sleepFn
	t.Cleanup(func() {
		statSnapshotFn = origStat
		sleepFn = origSleep
	})

	calls := 0
	var sleeps []time.Duration
	sleepFn = func(d time.Duration) {
		sleeps = append(sleeps, d)
	}
	statSnapshotFn = func(p string) (snapshotFingerprint, error) {
		calls++
		fp, err := origStat(p)
		if err != nil {
			return fp, err
		}
		// Force mismatch on attempt 1 (calls 1 & 2) and attempt 2 (calls 3 & 4),
		// then stabilize on attempt 3 (calls 5 & 6).
		if calls == 2 || calls == 4 {
			fp.wal.size += int64(calls)
		}
		return fp, nil
	}

	db, done, err := OpenReadOnlyWithOptions(path, WALState(path), ReadOnlyOptions{
		MaxAttempts:  3,
		RetryBackoff: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("OpenReadOnlyWithOptions after retries: %v", err)
	}
	defer done()

	if calls != 6 {
		t.Fatalf("expected 6 stat calls across 3 attempts, got %d", calls)
	}
	if len(sleeps) != 2 || sleeps[0] != 50*time.Millisecond || sleeps[1] != 150*time.Millisecond {
		t.Fatalf("unexpected retry backoffs: %v, want [50ms 150ms]", sleeps)
	}
	var got string
	if err := db.QueryRow("SELECT val FROM items WHERE id = 1").Scan(&got); err != nil || got != "from-wal" {
		t.Fatalf("SELECT val = %q, %v; want from-wal", got, err)
	}
}
