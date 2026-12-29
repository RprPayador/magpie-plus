package main

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func protoField(num int, raw []byte) []byte {
	tag := binary.AppendUvarint(nil, uint64(num<<3|2))
	return append(binary.AppendUvarint(tag, uint64(len(raw))), raw...)
}

func protoVarint(num int, value uint64) []byte {
	tag := binary.AppendUvarint(nil, uint64(num<<3))
	return binary.AppendUvarint(tag, value)
}

func initStepTables(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec("CREATE TABLE IF NOT EXISTS steps(idx INTEGER PRIMARY KEY, metadata BLOB)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE IF NOT EXISTS gen_metadata(idx INTEGER PRIMARY KEY, data BLOB)"); err != nil {
		t.Fatal(err)
	}
}

func insertTestStep(t *testing.T, db *sql.DB, id, model string, began, end time.Time, counts tokens, genIdx int, withGenMeta bool) {
	t.Helper()
	if withGenMeta {
		if _, err := db.Exec("INSERT OR REPLACE INTO gen_metadata(idx,data) VALUES(?,?)", genIdx, protoField(1, protoField(19, []byte(model)))); err != nil {
			t.Fatal(err)
		}
	}
	meta := protoVarint(2, uint64(counts.Input))
	meta = append(meta, protoVarint(3, uint64(counts.Output))...)
	meta = append(meta, protoVarint(4, uint64(counts.Write))...)
	meta = append(meta, protoVarint(5, uint64(counts.Read))...)
	meta = append(meta, protoField(11, []byte(id))...)
	raw := protoField(1, protoVarint(1, uint64(began.Unix())))
	raw = append(raw, protoField(8, protoVarint(1, uint64(end.Unix())))...)
	raw = append(raw, protoField(9, meta)...)
	loc := protoVarint(2, 1)
	if genIdx != 0 {
		loc = append(loc, protoVarint(3, uint64(genIdx))...)
	}
	raw = append(raw, protoField(20, loc)...)
	if _, err := db.Exec("INSERT INTO steps(metadata) VALUES(?)", raw); err != nil {
		t.Fatal(err)
	}
}

func writeCLILog(t *testing.T, dir, login string, ids ...string) {
	t.Helper()
	var sb strings.Builder
	sb.WriteString(strings.Replace(authentication, account, login, 1))
	for _, id := range ids {
		sb.WriteString(prefix + endpointLog + id + "\r\n")
	}
	fixture(t, filepath.Join(dir, "log", "acp-server-20261212_090522-7340.log"), sb.String())
}

func TestCLIDirsExpandedPathsAndDedup(t *testing.T) {
	globalStepDBCache.clear()
	dirs := testPaths(t)
	now := time.Now().Truncate(time.Second)
	since := now.Add(-time.Hour)
	at := now.Add(-10 * time.Minute)

	// 1. ~/.orca-dev/agy-sessions/<slot>
	orcaDevSlot := filepath.Join(dirs.home, ".orca-dev", "agy-sessions", "slot-dev")
	// 2. ORCA_USER_DATA (coexisting with ORCA_USER_DATA_PATH & ORCA_DEV_USER_DATA_PATH)
	customOrca := t.TempDir()
	t.Setenv("ORCA_USER_DATA", customOrca)
	orcaAgyChatACP := filepath.Join(customOrca, "antigravity-agy-chat", "antigravity-acp")
	orcaChatACP := filepath.Join(customOrca, "antigravity-chat", "antigravity-acp")
	orcaProfileCLI := filepath.Join(customOrca, "antigravity-profiles", "acct-42", "antigravity-cli")
	// Duplicate via ORCA_USER_DATA_PATH with trailing separator / different case on case-insensitive match
	t.Setenv("ORCA_USER_DATA_PATH", customOrca+string(os.PathSeparator))
	// Relative env path must be rejected by localPath()
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "relative/orca-dev")

	// 3. T3 Code via $T3CODE_HOME and ~/.t3
	t3Custom := t.TempDir()
	t.Setenv("T3CODE_HOME", t3Custom)
	t3CustomUserdata := filepath.Join(t3Custom, "userdata", "providers", "antigravity", "slot-1", "antigravity-acp")
	t3CustomDev := filepath.Join(t3Custom, "dev", "providers", "antigravity", "slot-2", "antigravity-acp")
	t3HomeUserdata := filepath.Join(dirs.home, ".t3", "userdata", "providers", "antigravity", "slot-3", "antigravity-acp")
	t3HomeDev := filepath.Join(dirs.home, ".t3", "dev", "providers", "antigravity", "slot-4", "antigravity-acp")

	// 4. ~/.gemini/sessions/<slot> with brain subdir
	geminiSession := filepath.Join(dirs.home, ".gemini", "sessions", "sess-1")
	if err := os.MkdirAll(filepath.Join(geminiSession, "brain"), 0700); err != nil {
		t.Fatal(err)
	}

	allExpected := []string{
		orcaDevSlot,
		orcaAgyChatACP,
		orcaChatACP,
		orcaProfileCLI,
		t3CustomUserdata,
		t3CustomDev,
		t3HomeUserdata,
		t3HomeDev,
		geminiSession,
	}
	for i, dir := range allExpected {
		id := "resp-expanded-path-" + strconv.Itoa(i)
		writeCLILog(t, dir, account, id)
		makeStep(t, dir, id, at)
	}

	gotDirs := dirs.cliDirs()
	for _, want := range allExpected {
		count := 0
		for _, item := range gotDirs {
			if pathEqual(item, want) {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("expected %q once in cliDirs(), got count=%d all=%v", want, count, gotDirs)
		}
	}

	calls, diag := dirs.nativeWithDiag(t.Context(), scope{CLI: true}, account, since, now, nil)
	if diag != (nativeDiag{}) {
		t.Fatalf("unexpected diagnostics: %+v", diag)
	}
	for i := range allExpected {
		id := "resp-expanded-path-" + strconv.Itoa(i)
		if _, ok := calls[id]; !ok {
			t.Fatalf("missing call %q from expanded paths, got %d calls", id, len(calls))
		}
	}
}

func TestAntigravityInsidersDesktopAndController(t *testing.T) {
	globalStepDBCache.clear()
	dirs := testPaths(t)
	now := time.Now().Truncate(time.Second)
	since := now.Add(-time.Hour)
	callAt := now.Add(-10 * time.Second)

	insidersRoot := filepath.Join(dirs.roaming, "Antigravity - Insiders")
	insidersDir := filepath.Join(dirs.home, ".gemini", "antigravity-insiders")
	fixture(t, filepath.Join(insidersRoot, "app_storage.json"), map[string]string{"agy.onboarding.lastLoginUsername": account})

	const activeLine = "auth_status_telemetry.go:58] [auth-status] rpc=get_auth_status valid=true"
	t0 := callAt.Add(-4 * time.Second)
	t1 := callAt
	log1 := "ERROR: logging before google.Init: I" + t0.Format("0102 15:04:05.000000") + "   7340 " + activeLine + "\n"
	log2 := log1 + "ERROR: logging before google.Init: I" + t1.Format("0102 15:04:05.000000") + "   7340 " + endpointLog + "response-insiders-1\n"

	var watch desktopWatch
	ledger := evidence{}
	fixture(t, filepath.Join(insidersRoot, "logs", "language_server.log"), log1)
	watch.sample(insidersRoot, account, t0.Add(time.Second), ledger)
	fixture(t, filepath.Join(insidersRoot, "logs", "language_server.log"), log2)
	if !watch.sample(insidersRoot, account, t1.Add(2*time.Second), ledger) {
		t.Fatal("expected Insiders desktopWatch to record response-insiders-1")
	}

	makeStep(t, insidersDir, "response-insiders-1", callAt)
	calls, diag := dirs.nativeWithDiag(t.Context(), scope{Desktop: true}, account, since, now, ledger)
	if diag != (nativeDiag{}) {
		t.Fatalf("unexpected diagnostics: %+v", diag)
	}
	if _, ok := calls["response-insiders-1"]; !ok {
		t.Fatalf("expected Antigravity Insiders desktop call to be collected, got %+v", calls)
	}
}

func TestStepsOrphanWALRecoveryAndThreeFileLatestMod(t *testing.T) {
	globalStepDBCache.clear()
	now := time.Now().Truncate(time.Second)
	since := now.Add(-time.Hour)

	srcDir := t.TempDir()
	srcDB := filepath.Join(srcDir, "live.db")
	db, err := sql.Open("sqlite", srcDB+"?_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	initStepTables(t, db)
	insertTestStep(t, db, "resp-orphan-wal-01", "gemini-4-neon-d", now.Add(-10*time.Minute), now.Add(-10*time.Minute+time.Second), tokens{Input: 4000, Output: 800}, 0, true)

	// Copy only .db and -wal (omit -shm) while WAL frames are uncheckpointed.
	orphanDir := filepath.Join(t.TempDir(), "conversations")
	if err := os.MkdirAll(orphanDir, 0700); err != nil {
		db.Close()
		t.Fatal(err)
	}
	orphanDB := filepath.Join(orphanDir, "conv-orphan.db")
	for _, suffix := range []string{"", "-wal"} {
		data, readErr := os.ReadFile(srcDB + suffix)
		if readErr != nil {
			db.Close()
			t.Fatal(readErr)
		}
		if writeErr := os.WriteFile(orphanDB+suffix, data, 0600); writeErr != nil {
			db.Close()
			t.Fatal(writeErr)
		}
	}
	db.Close()

	got, missingMeta, err := steps(t.Context(), orphanDB, since, now, func(call) bool { return true })
	if err != nil || missingMeta != 0 || len(got) != 1 || got[0].ID != "resp-orphan-wal-01" {
		t.Fatalf("orphan WAL recovery failed: got=%+v missing=%d err=%v", got, missingMeta, err)
	}
	if _, err := os.Lstat(orphanDB + "-shm"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("steps() must not create -shm in source dir, err=%v", err)
	}

	// Verify 3-file latestMod: stale .db + 0-byte stale -wal + fresh -shm must NOT be skipped.
	freshDir := t.TempDir()
	freshDB := filepath.Join(freshDir, "conv-shm-fresh.db")
	fdb, err := sql.Open("sqlite", freshDB)
	if err != nil {
		t.Fatal(err)
	}
	initStepTables(t, fdb)
	insertTestStep(t, fdb, "resp-shm-fresh-01", "gemini-4-neon-d", now.Add(-5*time.Minute), now.Add(-5*time.Minute+time.Second), tokens{Input: 1000, Output: 200}, 0, true)
	fdb.Close()

	oldTime := since.Add(-2 * time.Hour)
	if err := os.WriteFile(freshDB+"-wal", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(freshDB+"-shm", []byte("shm-marker"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(freshDB, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(freshDB+"-wal", oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(freshDB+"-shm", now, now); err != nil {
		t.Fatal(err)
	}

	_, latestMod, err := statStepDB(freshDB)
	if err != nil || latestMod.Before(since) {
		t.Fatalf("expected latestMod from fresh -shm >= since, got latestMod=%v err=%v", latestMod, err)
	}
	gotFresh, _, err := steps(t.Context(), freshDB, since, now, func(call) bool { return true })
	if err != nil || len(gotFresh) != 1 || gotFresh[0].ID != "resp-shm-fresh-01" {
		t.Fatalf("expected DB with 0-byte -wal and fresh -shm to be scanned, got=%+v err=%v", gotFresh, err)
	}

	// Unreadable -shm on Unix must be skipped without error.
	if runtime.GOOS != "windows" {
		globalStepDBCache.clear()
		if err := os.Chmod(freshDB+"-shm", 0000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(freshDB+"-shm", 0600) })
		gotSkipSHM, _, err := steps(t.Context(), freshDB, since, now, func(call) bool { return true })
		if err != nil || len(gotSkipSHM) != 1 {
			t.Fatalf("steps() should not open/copy -shm, got=%+v err=%v", gotSkipSHM, err)
		}
	}
}

func TestStepsConcurrentWALWrites(t *testing.T) {
	globalStepDBCache.clear()
	now := time.Now().Truncate(time.Second)
	since := now.Add(-time.Hour)
	dbPath := filepath.Join(t.TempDir(), "conv-concurrent.db")

	writerDB, err := sql.Open("sqlite", dbPath+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer writerDB.Close()
	initStepTables(t, writerDB)
	insertTestStep(t, writerDB, "resp-concurrent-0", "gemini-4-neon-d", now.Add(-20*time.Minute), now.Add(-20*time.Minute+time.Second), tokens{Input: 1000, Output: 200}, 0, true)

	const totalWrites = 15
	var wg sync.WaitGroup
	errCh := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 1; i <= totalWrites; i++ {
			id := "resp-concurrent-" + strconv.Itoa(i)
			callAt := now.Add(-15*time.Minute + time.Duration(i)*time.Second)
			if _, err := writerDB.Exec("INSERT INTO gen_metadata(idx,data) VALUES(?,?)", i, protoField(1, protoField(19, []byte("gemini-4-carbon-d")))); err != nil {
				errCh <- err
				return
			}
			meta := append(protoVarint(2, 500), protoVarint(3, 100)...)
			meta = append(meta, protoField(11, []byte(id))...)
			raw := protoField(1, protoVarint(1, uint64(callAt.Unix())))
			raw = append(raw, protoField(8, protoVarint(1, uint64(callAt.Add(time.Second).Unix())))...)
			raw = append(raw, protoField(9, meta)...)
			raw = append(raw, protoField(20, append(protoVarint(2, 1), protoVarint(3, uint64(i))...))...)
			if _, err := writerDB.Exec("INSERT INTO steps(metadata) VALUES(?)", raw); err != nil {
				errCh <- err
				return
			}
			if i%5 == 0 {
				if _, err := writerDB.Exec("PRAGMA wal_checkpoint(PASSIVE)"); err != nil {
					errCh <- err
					return
				}
			}
			time.Sleep(3 * time.Millisecond)
		}
	}()

	for i := 0; i < 10; i++ {
		got, missingMeta, readErr := steps(t.Context(), dbPath, since, now, func(call) bool { return true })
		if readErr != nil || missingMeta != 0 {
			t.Fatalf("scan %d failed during concurrent writes: missing=%d err=%v", i, missingMeta, readErr)
		}
		if !slices.ContainsFunc(got, func(c call) bool { return c.ID == "resp-concurrent-0" }) {
			t.Fatalf("scan %d missing initial call", i)
		}
		time.Sleep(3 * time.Millisecond)
	}

	wg.Wait()
	select {
	case err := <-errCh:
		t.Fatalf("concurrent writer failed: %v", err)
	default:
	}

	got, missingMeta, err := steps(t.Context(), dbPath, since, now, func(call) bool { return true })
	if err != nil || missingMeta != 0 || len(got) != totalWrites+1 {
		t.Fatalf("expected %d calls after concurrent writes, got len=%d missing=%d err=%v", totalWrites+1, len(got), missingMeta, err)
	}
}

func TestStepsFingerprintMismatchRetriesAndSkipsCache(t *testing.T) {
	globalStepDBCache.clear()
	now := time.Now().Truncate(time.Second)
	since := now.Add(-time.Hour)
	dirs := testPaths(t)
	cli := filepath.Join(dirs.home, ".gemini", "antigravity-cli")
	writeCLILog(t, cli, account, "resp-inconsistent-1")
	makeStep(t, cli, "resp-inconsistent-1", now.Add(-10*time.Minute))
	dbPath := filepath.Join(cli, "conversations", "test.db")

	var statCalls int64
	origStat := statStepDBFn
	t.Cleanup(func() { statStepDBFn = origStat })
	statStepDBFn = func(path string) (stepDBFingerprint, time.Time, error) {
		fp, latestMod, err := origStat(path)
		if err == nil && filepath.Clean(path) == filepath.Clean(dbPath) {
			statCalls++
			fp.wal.mod += statCalls
		}
		return fp, latestMod, err
	}

	beforeCopies := stepSnapshotCopies.Load()
	got, readDiag, err := stepsWithDiag(t.Context(), dbPath, since, now, func(call) bool { return true })
	if err != nil || !readDiag.snapshotInconsistent || len(got) != 1 {
		t.Fatalf("expected inconsistent diag with 1 call, got len=%d diag=%+v err=%v", len(got), readDiag, err)
	}
	if copies := stepSnapshotCopies.Load() - beforeCopies; copies != stepsMaxAttempts {
		t.Fatalf("expected %d snapshot copy attempts, got %d", stepsMaxAttempts, copies)
	}
	globalStepDBCache.mu.Lock()
	_, cached := globalStepDBCache.entries[stepCacheKey(dbPath)]
	globalStepDBCache.mu.Unlock()
	if cached {
		t.Fatal("inconsistent snapshot must not be cached")
	}

	calls, ndiag := dirs.nativeWithDiag(t.Context(), scope{CLI: true}, account, since, now, nil)
	if len(calls) != 1 || ndiag.snapshotInconsistent != 1 {
		t.Fatalf("expected nativeWithDiag snapshotInconsistent=1 with 1 call, got len=%d diag=%+v", len(calls), ndiag)
	}
}

func TestStepsCacheHitAndInvalidation(t *testing.T) {
	globalStepDBCache.clear()
	now := time.Now().Truncate(time.Second)
	since := now.Add(-time.Hour)
	dbPath := filepath.Join(t.TempDir(), "conv-cache.db")

	db, err := sql.Open("sqlite", dbPath+"?_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	initStepTables(t, db)
	insertTestStep(t, db, "resp-cache-1", "gemini-4-neon-d", now.Add(-20*time.Minute), now.Add(-20*time.Minute+time.Second), tokens{Input: 1000, Output: 200}, 0, true)

	before := stepSnapshotCopies.Load()
	got, _, err := steps(t.Context(), dbPath, since, now, func(call) bool { return true })
	if err != nil || len(got) != 1 {
		t.Fatalf("cold scan failed: got=%+v err=%v", got, err)
	}
	afterCold := stepSnapshotCopies.Load()
	if afterCold-before != 1 {
		t.Fatalf("expected 1 copy on cold scan, got %d", afterCold-before)
	}

	gotCached, _, err := steps(t.Context(), dbPath, since, now, func(call) bool { return true })
	if err != nil || len(gotCached) != 1 {
		t.Fatalf("cached scan failed: got=%+v err=%v", gotCached, err)
	}
	if stepSnapshotCopies.Load() != afterCold {
		t.Fatal("expected cache hit with 0 snapshot copies")
	}

	insertTestStep(t, db, "resp-cache-2", "gemini-4-carbon-d", now.Add(-10*time.Minute), now.Add(-10*time.Minute+time.Second), tokens{Input: 2000, Output: 400}, 1, true)
	gotUpdated, _, err := steps(t.Context(), dbPath, since, now, func(call) bool { return true })
	if err != nil || len(gotUpdated) != 2 {
		t.Fatalf("post-write scan failed: got=%+v err=%v", gotUpdated, err)
	}
	if stepSnapshotCopies.Load()-afterCold != 1 {
		t.Fatal("expected 1 snapshot copy after WAL modification")
	}
}

func TestStepsRowLimitAndReverseBeganMerge(t *testing.T) {
	globalStepDBCache.clear()
	origLimit := maxConversationStepsRows
	maxConversationStepsRows = 3
	t.Cleanup(func() { maxConversationStepsRows = origLimit })

	now := time.Now().Truncate(time.Second)
	since := now.Add(-time.Hour)
	dbPath := filepath.Join(t.TempDir(), "conv-rows.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	initStepTables(t, db)
	// Row 1 (oldest, dropped by LIMIT 3 DESC)
	insertTestStep(t, db, "resp-old-dropped", "gemini-4-neon-d", now.Add(-40*time.Minute), now.Add(-40*time.Minute+time.Second), tokens{Input: 100, Output: 10}, 0, true)
	// Row 2 & 3 (same ID: earlier Began + later final tokens/End)
	beganEarly := now.Add(-20 * time.Minute)
	beganLate := now.Add(-19 * time.Minute)
	endLate := now.Add(-18 * time.Minute)
	insertTestStep(t, db, "resp-merged", "gemini-4-neon-d", beganEarly, beganEarly.Add(time.Second), tokens{Input: 100, Output: 10}, 1, true)
	insertTestStep(t, db, "resp-merged", "gemini-4-carbon-d", beganLate, endLate, tokens{Input: 500, Output: 90}, 2, true)
	// Row 4 (newest)
	insertTestStep(t, db, "resp-newest", "gemini-4-helium-d", now.Add(-5*time.Minute), now.Add(-5*time.Minute+time.Second), tokens{Input: 300, Output: 50}, 3, true)
	db.Close()

	got, diag, err := stepsWithDiag(t.Context(), dbPath, since, now, func(call) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if !diag.stepsTruncated {
		t.Fatalf("expected stepsTruncated=true, got %+v", diag)
	}
	byID := map[string]call{}
	for _, c := range got {
		byID[c.ID] = c
	}
	if _, dropped := byID["resp-old-dropped"]; dropped {
		t.Fatal("oldest row should have been truncated")
	}
	if _, ok := byID["resp-newest"]; !ok {
		t.Fatal("newest row must be retained")
	}
	merged, ok := byID["resp-merged"]
	if !ok {
		t.Fatal("merged row missing")
	}
	if !merged.Began.Equal(beganEarly) || !merged.End.Equal(endLate) || merged.Input != 500 || merged.Model != "gemini-4-carbon" {
		t.Fatalf("reverse merge failed: got %+v (want Began=%v End=%v Input=500 Model=gemini-4-carbon)", merged, beganEarly, endLate)
	}
}

func TestGenMetadataBudgetAndDBTimeout(t *testing.T) {
	globalStepDBCache.clear()
	now := time.Now().Truncate(time.Second)
	since := now.Add(-time.Hour)
	dirs := testPaths(t)
	cli := filepath.Join(dirs.home, ".gemini", "antigravity-cli")
	writeCLILog(t, cli, account, "resp-gen-old", "resp-gen-new")

	dbPath := filepath.Join(cli, "conversations", "budget.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	initStepTables(t, db)
	insertTestStep(t, db, "resp-gen-old", "gemini-4-neon-d", now.Add(-20*time.Minute), now.Add(-20*time.Minute+time.Second), tokens{Input: 100, Output: 20}, 0, true)
	insertTestStep(t, db, "resp-gen-new", "gemini-4-carbon-d", now.Add(-10*time.Minute), now.Add(-10*time.Minute+time.Second), tokens{Input: 200, Output: 40}, 1, true)
	db.Close()

	// Budget big enough for 1 gen_metadata row (~22 bytes) but not 2.
	origBudget := maxGenMetadataTotalBytes
	maxGenMetadataTotalBytes = 30
	t.Cleanup(func() { maxGenMetadataTotalBytes = origBudget })

	calls, diag := dirs.nativeWithDiag(t.Context(), scope{CLI: true}, account, since, now, nil)
	if diag.genBudgetTruncated != 1 {
		t.Fatalf("expected genBudgetTruncated=1, got %+v", diag)
	}
	if _, ok := calls["resp-gen-new"]; !ok {
		t.Fatalf("newest generation must be retained under gen_metadata budget, got %+v", calls)
	}
	if _, ok := calls["resp-gen-old"]; ok {
		t.Fatalf("older generation should have been dropped by gen_metadata budget, got %+v", calls)
	}

	// Single-DB timeout propagation.
	globalStepDBCache.clear()
	maxGenMetadataTotalBytes = origBudget
	origCtxFn := newConversationDBContext
	newConversationDBContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
		return context.WithDeadline(ctx, time.Now().Add(-time.Second))
	}
	t.Cleanup(func() { newConversationDBContext = origCtxFn })

	_, timeoutDiag := dirs.nativeWithDiag(t.Context(), scope{CLI: true}, account, since, now, nil)
	if timeoutDiag.dbTimeout != 1 {
		t.Fatalf("expected dbTimeout=1, got %+v", timeoutDiag)
	}
}

func TestCLIDirAndDBLimitMtimePrioritization(t *testing.T) {
	globalStepDBCache.clear()
	now := time.Now().Truncate(time.Second)
	since := now.Add(-time.Hour)

	// 1. Slot limit prioritization by mtime DESC.
	origSlotLimit := maxCLISessionDirs
	maxCLISessionDirs = 2
	t.Cleanup(func() { maxCLISessionDirs = origSlotLimit })

	dirs := testPaths(t)
	sessRoot := filepath.Join(dirs.roaming, "orca", "agy-sessions")
	for i := 0; i < 4; i++ {
		slot := filepath.Join(sessRoot, "slot-"+strconv.Itoa(i))
		if err := os.MkdirAll(slot, 0700); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(time.Duration(i-4) * time.Minute)
		if err := os.Chtimes(slot, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	gotSlots, truncatedSlots := dirs.cliDirsWithDiag()
	if truncatedSlots != 2 || len(gotSlots) != 2 {
		t.Fatalf("expected 2 kept and 2 truncated slots, got len=%d truncated=%d slots=%v", len(gotSlots), truncatedSlots, gotSlots)
	}
	if filepath.Base(gotSlots[0]) != "slot-3" || filepath.Base(gotSlots[1]) != "slot-2" {
		t.Fatalf("expected newest slots [slot-3, slot-2], got %v", gotSlots)
	}

	// 2. DB limit prioritization by mtime DESC.
	maxCLISessionDirs = origSlotLimit
	origDBLimit := maxConversationDBFiles
	maxConversationDBFiles = 2
	t.Cleanup(func() { maxConversationDBFiles = origDBLimit })

	dirs2 := testPaths(t)
	cli := filepath.Join(dirs2.home, ".gemini", "antigravity-cli")
	writeCLILog(t, cli, account, "resp-db-limit-0", "resp-db-limit-1", "resp-db-limit-2", "resp-db-limit-3")
	convDir := filepath.Join(cli, "conversations")
	if err := os.MkdirAll(convDir, 0700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		p := filepath.Join(convDir, "conv-"+strconv.Itoa(i)+".db")
		db, err := sql.Open("sqlite", p)
		if err != nil {
			t.Fatal(err)
		}
		initStepTables(t, db)
		insertTestStep(t, db, "resp-db-limit-"+strconv.Itoa(i), "gemini-4-neon-d", now.Add(-10*time.Minute), now.Add(-10*time.Minute+time.Second), tokens{Input: 1000, Output: 200}, 0, true)
		db.Close()
		mt := now.Add(time.Duration(i-4) * time.Minute)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	calls, diag := dirs2.nativeWithDiag(t.Context(), scope{CLI: true}, account, since, now, nil)
	if diag.dbLimit != 2 || len(calls) != 2 {
		t.Fatalf("expected dbLimit=2 and 2 newest calls, got len=%d diag=%+v", len(calls), diag)
	}
	if _, ok := calls["resp-db-limit-3"]; !ok {
		t.Fatalf("expected newest DB resp-db-limit-3 retained, got %+v", calls)
	}
	if _, ok := calls["resp-db-limit-2"]; !ok {
		t.Fatalf("expected second newest DB resp-db-limit-2 retained, got %+v", calls)
	}
}

func TestScanCLILogOverlongCrossChunkAndAuthConflictEviction(t *testing.T) {
	globalStepDBCache.clear()
	path := filepath.Join(t.TempDir(), "overlong.log")

	// Place "applyAuthResult:" so it straddles the exact 128 KiB buffer boundary.
	padLen := cliLogBufBytes - len("applyAuth")
	overlongInject := strings.Repeat("x", padLen) + "applyAuthResult: email=b@example.invalid, authMethod=consumer, quotaProject=\n"
	content := authentication + prefix + endpointLog + "resp-cross-chunk-1\n" + overlongInject
	fixture(t, path, content)

	ids, valid, conflict := scanCLILog(path, account)
	if valid || !conflict || len(ids) != 1 || ids[0] != "resp-cross-chunk-1" {
		t.Fatalf("expected cross-chunk applyAuthResult: to set valid=false conflict=true, got ids=%v valid=%v conflict=%v", ids, valid, conflict)
	}

	// Verify nativeWithDiag evicts a ResponseID when another log triggers authConflict.
	dirs := testPaths(t)
	now := time.Now().Truncate(time.Second)
	since := now.Add(-time.Hour)
	cli := filepath.Join(dirs.home, ".gemini", "antigravity-cli")
	slot := filepath.Join(dirs.roaming, "orca", "agy-sessions", "slot-conflict")
	writeCLILog(t, cli, account, "resp-evicted-1", "resp-clean-1")
	fixture(t, filepath.Join(slot, "log", "acp-server-20261212_090522-7340.log"),
		authentication+prefix+endpointLog+"resp-evicted-1\n"+overlongInject)
	makeStep(t, cli, "resp-evicted-1", now.Add(-10*time.Minute))
	// Add resp-clean-1 in a second DB so it remains.
	db, err := sql.Open("sqlite", filepath.Join(cli, "conversations", "clean.db"))
	if err != nil {
		t.Fatal(err)
	}
	initStepTables(t, db)
	insertTestStep(t, db, "resp-clean-1", "gemini-4-neon-d", now.Add(-9*time.Minute), now.Add(-9*time.Minute+time.Second), tokens{Input: 1000, Output: 200}, 0, true)
	db.Close()

	calls, _ := dirs.nativeWithDiag(t.Context(), scope{CLI: true}, account, since, now, nil)
	if _, ok := calls["resp-evicted-1"]; ok {
		t.Fatal("resp-evicted-1 should have been evicted by authConflict")
	}
	if _, ok := calls["resp-clean-1"]; !ok {
		t.Fatal("resp-clean-1 should remain collected")
	}

	// Verify maxLogIDEntries and maxCLILogBytes reject without setting authConflict.
	origMaxEntries := maxLogIDEntries
	maxLogIDEntries = 1
	t.Cleanup(func() { maxLogIDEntries = origMaxEntries })
	fixture(t, path, authentication+prefix+endpointLog+"resp-cap-000001\n"+prefix+endpointLog+"resp-cap-000002\n")
	if _, valid, conflict := scanCLILog(path, account); valid || conflict {
		t.Fatalf("entry limit should set valid=false conflict=false, got valid=%v conflict=%v", valid, conflict)
	}
	maxLogIDEntries = origMaxEntries

	origMaxBytes := maxCLILogBytes
	maxCLILogBytes = 128
	t.Cleanup(func() { maxCLILogBytes = origMaxBytes })
	fixture(t, path, authentication+prefix+endpointLog+"resp-size-00001\n")
	if _, valid, conflict := scanCLILog(path, account); valid || conflict {
		t.Fatalf("size limit should set valid=false conflict=false, got valid=%v conflict=%v", valid, conflict)
	}
}

func TestSymlinkRejectionAllLayers(t *testing.T) {
	globalStepDBCache.clear()
	target := t.TempDir()
	probe := filepath.Join(t.TempDir(), "probe-link")
	if err := os.Symlink(target, probe); err != nil {
		t.Skipf("os.Symlink unavailable on this platform/user: %v", err)
	}

	dirs := testPaths(t)
	now := time.Now().Truncate(time.Second)
	since := now.Add(-time.Hour)
	at := now.Add(-10 * time.Minute)

	// Prepare a real target directory containing valid log + DB.
	secretDir := t.TempDir()
	writeCLILog(t, secretDir, account, "resp-symlink-leak")
	makeStep(t, secretDir, "resp-symlink-leak", at)

	// 1. Symlinked Orca root via ORCA_USER_DATA
	linkOrca := filepath.Join(t.TempDir(), "orca-link")
	if err := os.Symlink(secretDir, linkOrca); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ORCA_USER_DATA", linkOrca)

	// 2. Symlinked agy-sessions
	orcaReal := filepath.Join(dirs.roaming, "orca")
	if err := os.MkdirAll(orcaReal, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretDir, filepath.Join(orcaReal, "agy-sessions")); err != nil {
		t.Fatal(err)
	}

	// 3. Symlinked slot/brain under ~/.gemini/sessions
	sessSlot := filepath.Join(dirs.home, ".gemini", "sessions", "sess-link-brain")
	writeCLILog(t, sessSlot, account, "resp-symlink-brain")
	makeStep(t, sessSlot, "resp-symlink-brain", at)
	if err := os.Symlink(target, filepath.Join(sessSlot, "brain")); err != nil {
		t.Fatal(err)
	}

	// 4. Symlinked log dir, conversations dir, log file, and .db/-wal/-shm files
	cli := filepath.Join(dirs.home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(cli, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(secretDir, "log"), filepath.Join(cli, "log")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(secretDir, "conversations"), filepath.Join(cli, "conversations")); err != nil {
		t.Fatal(err)
	}

	calls, _ := dirs.nativeWithDiag(t.Context(), scope{CLI: true}, account, since, now, nil)
	if len(calls) != 0 {
		t.Fatalf("expected all symlinked layers rejected, got %+v", calls)
	}

	// 5. Direct symlink checks for scanCLILog and statStepDB (.db, -wal, -shm).
	linkLog := filepath.Join(t.TempDir(), "cli-20261212_090522.log")
	if err := os.Symlink(filepath.Join(secretDir, "log", "acp-server-20261212_090522-7340.log"), linkLog); err != nil {
		t.Fatal(err)
	}
	if ids, valid, _ := scanCLILog(linkLog, account); valid || len(ids) != 0 {
		t.Fatalf("symlinked log file accepted: ids=%v valid=%v", ids, valid)
	}

	linkDB := filepath.Join(t.TempDir(), "sym.db")
	if err := os.Symlink(filepath.Join(secretDir, "conversations", "test.db"), linkDB); err != nil {
		t.Fatal(err)
	}
	if _, _, err := statStepDB(linkDB); !errors.Is(err, errStepDBNotRegular) {
		t.Fatalf("expected errStepDBNotRegular for symlinked .db, got %v", err)
	}

	realDBDir := t.TempDir()
	realDB := filepath.Join(realDBDir, "real.db")
	if err := os.WriteFile(realDB, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(secretDir, "conversations", "test.db"), realDB+"-wal"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := statStepDB(realDB); !errors.Is(err, errStepDBNotRegular) {
		t.Fatalf("expected errStepDBNotRegular for symlinked -wal, got %v", err)
	}
	_ = os.Remove(realDB + "-wal")
	if err := os.Symlink(filepath.Join(secretDir, "conversations", "test.db"), realDB+"-shm"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := statStepDB(realDB); !errors.Is(err, errStepDBNotRegular) {
		t.Fatalf("expected errStepDBNotRegular for symlinked -shm, got %v", err)
	}
}

func TestRemoveStepTempDirRetryAndStaleCleanup(t *testing.T) {
	var attempts int
	var sleeps []time.Duration
	err := removeDirWithRetry("dummy", func(string) error {
		attempts++
		if attempts < 3 {
			return errors.New("sharing violation")
		}
		return nil
	}, func(d time.Duration) {
		sleeps = append(sleeps, d)
	}, 5)
	if err != nil || attempts != 3 || len(sleeps) != 2 || sleeps[0] != 20*time.Millisecond || sleeps[1] != 40*time.Millisecond {
		t.Fatalf("unexpected retry behavior: err=%v attempts=%d sleeps=%v", err, attempts, sleeps)
	}

	now := time.Now()
	baseDir := t.TempDir()
	expired := filepath.Join(baseDir, stepTempDirPrefix+"expired")
	fresh := filepath.Join(baseDir, stepTempDirPrefix+"fresh")
	unrelated := filepath.Join(baseDir, "other-expired")
	for _, d := range []string{expired, fresh, unrelated} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	oldTime := now.Add(-2 * time.Hour)
	_ = os.Chtimes(expired, oldTime, oldTime)
	_ = os.Chtimes(unrelated, oldTime, oldTime)

	removed := cleanupStaleStepTempDirs(baseDir, now, stepTempDirMaxAge)
	if removed != 1 {
		t.Fatalf("expected 1 stale temp dir removed, got %d", removed)
	}
	if _, err := os.Lstat(expired); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected expired dir removed, err=%v", err)
	}
	if _, err := os.Lstat(fresh); err != nil {
		t.Fatalf("expected fresh dir kept, err=%v", err)
	}
	if _, err := os.Lstat(unrelated); err != nil {
		t.Fatalf("expected unrelated dir kept, err=%v", err)
	}
}
