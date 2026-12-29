package sqlitedb

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

const (
	// DefaultMaxBytes is the default maximum total bytes copied (.db + -wal)
	// or opened in read-only mode (256 MiB).
	DefaultMaxBytes int64 = 256 << 20
	// DefaultMaxAttempts is the default maximum number of snapshot copy
	// attempts when the source database fingerprint changes mid-copy.
	DefaultMaxAttempts = 3
	// DefaultRetryBackoff is the initial backoff before the second snapshot
	// attempt (50ms -> 150ms on the third attempt).
	DefaultRetryBackoff = 50 * time.Millisecond

	readOnlyPragmas = "_pragma=query_only(1)&_pragma=trusted_schema(0)&_pragma=busy_timeout(5000)"
)

var (
	// ErrNotRegular is returned when the database or a WAL sidecar is not a
	// regular file (e.g. a symlink, junction, directory, or device).
	ErrNotRegular = errors.New("sqlitedb: database path is not a regular file")
	// ErrTooLarge is returned when the database (or database + WAL) exceeds
	// the configured MaxBytes limit.
	ErrTooLarge = errors.New("sqlitedb: database exceeds maximum allowed size")

	// Package-private hooks for deterministic unit testing.
	statSnapshotFn = statSnapshot
	sleepFn        = time.Sleep
)

// WAL is which of the files SQLite keeps beside a WAL database are there:
// the WAL itself and its shared-memory index.
type WAL struct{ WAL, SHM bool }

// WALState is what is beside the database at path now.
func WALState(path string) WAL {
	_, werr := os.Stat(path + "-wal")
	_, serr := os.Stat(path + "-shm")
	return WAL{WAL: werr == nil, SHM: serr == nil}
}

// ReadOnlyOptions configures OpenReadOnlyWithOptions.
type ReadOnlyOptions struct {
	// StrictLstat enforces os.Lstat + Mode().IsRegular() checks on the database
	// and its sidecars. Note: source file copies and direct opens already check
	// os.Lstat + IsRegular(); StrictLstat is retained for explicit caller intent.
	StrictLstat bool
	// MaxBytes caps the maximum bytes of the database (and .db + -wal copy).
	// Values <= 0 default to DefaultMaxBytes (256 MiB).
	MaxBytes int64
	// MaxAttempts caps the snapshot copy attempts on fingerprint mismatch or
	// transient copy errors. Values <= 0 default to DefaultMaxAttempts (3).
	MaxAttempts int
	// RetryBackoff is the initial sleep before retry attempt 2, tripled on
	// subsequent retries (e.g. 50ms -> 150ms). Values <= 0 default to
	// DefaultRetryBackoff (50ms).
	RetryBackoff time.Duration
	// ForceSnapshot forces copying to an isolated temporary directory even
	// when wal.WAL is false.
	ForceSnapshot bool
}

type fileFingerprint struct {
	exists bool
	size   int64
	mod    int64
}

type snapshotFingerprint struct {
	db  fileFingerprint
	wal fileFingerprint
	shm fileFingerprint
}

func statSnapshot(path string) (snapshotFingerprint, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return snapshotFingerprint{}, err
	}
	if !info.Mode().IsRegular() {
		return snapshotFingerprint{}, ErrNotRegular
	}
	fp := snapshotFingerprint{
		db: fileFingerprint{
			exists: true,
			size:   info.Size(),
			mod:    info.ModTime().UnixNano(),
		},
	}
	for _, side := range []struct {
		suffix string
		target *fileFingerprint
	}{
		{suffix: "-wal", target: &fp.wal},
		{suffix: "-shm", target: &fp.shm},
	} {
		sideInfo, sideErr := os.Lstat(path + side.suffix)
		if sideErr != nil {
			if errors.Is(sideErr, os.ErrNotExist) {
				continue
			}
			return snapshotFingerprint{}, sideErr
		}
		if !sideInfo.Mode().IsRegular() {
			return snapshotFingerprint{}, ErrNotRegular
		}
		*side.target = fileFingerprint{
			exists: true,
			size:   sideInfo.Size(),
			mod:    sideInfo.ModTime().UnixNano(),
		}
	}
	return fp, nil
}

// OpenReadOnly opens another app's database so that nothing in its folder
// is written or added.
//
//   - no WAL: the app has no active WAL and everything is in the database
//     file; it is opened immutable with read-only PRAGMA guardrails.
//   - active WAL (whether -shm is present or missing): the database and its
//     optional -wal are copied to an isolated temporary folder (deliberately
//     skipping -shm to avoid Windows mandatory byte-range lock conflicts),
//     verified for pre/post-copy fingerprint consistency with retry backoff,
//     and opened with query_only(1) and trusted_schema(0).
//
// done closes it and removes any temporary copy.
func OpenReadOnly(path string, wal WAL) (db *sql.DB, done func(), err error) {
	return OpenReadOnlyWithOptions(path, wal, ReadOnlyOptions{})
}

// OpenReadOnlyWithOptions opens a SQLite database in read-only mode with the
// given snapshot, size, retry, and strict Lstat options.
func OpenReadOnlyWithOptions(path string, wal WAL, opts ReadOnlyOptions) (db *sql.DB, done func(), err error) {
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	maxAttempts := opts.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = DefaultMaxAttempts
	}
	backoff := opts.RetryBackoff
	if backoff <= 0 {
		backoff = DefaultRetryBackoff
	}

	if !wal.WAL && !opts.ForceSnapshot {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, nil, fmt.Errorf("can't open %s: %w", path, ErrNotRegular)
		}
		if info.Size() > maxBytes {
			return nil, nil, fmt.Errorf("can't open %s: %w", path, ErrTooLarge)
		}
		dsn := sqliteFileURI(path, "mode=ro&immutable=1&"+readOnlyPragmas)
		db, err := sql.Open("sqlite", dsn)
		if err != nil {
			return nil, nil, err
		}
		if err := db.Ping(); err != nil {
			db.Close()
			return nil, nil, fmt.Errorf("can't open %s: %w", path, err)
		}
		return db, func() { db.Close() }, nil
	}

	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			sleepFn(backoff)
			backoff *= 3
		}

		beforeFP, statErr := statSnapshotFn(path)
		if statErr != nil {
			lastErr = statErr
			if errors.Is(statErr, os.ErrNotExist) || errors.Is(statErr, ErrNotRegular) {
				return nil, nil, fmt.Errorf("can't open %s: %w", path, statErr)
			}
			continue
		}
		if beforeFP.db.size > maxBytes {
			return nil, nil, fmt.Errorf("can't open %s: %w", path, ErrTooLarge)
		}

		tmp, mkErr := os.MkdirTemp("", "magpie-sqlite-")
		if mkErr != nil {
			return nil, nil, mkErr
		}
		rm := func() { removeTempDir(tmp) }

		remaining := maxBytes
		snapDB := filepath.Join(tmp, filepath.Base(path))
		if retryable, copyErr := copyFileLimited(path, snapDB, &remaining, false); copyErr != nil {
			rm()
			lastErr = fmt.Errorf("can't copy %s to read it: %w", path, copyErr)
			if !retryable {
				return nil, nil, lastErr
			}
			continue
		}
		// Skip copying the WAL-index sidecar ("-shm"): on Windows, SQLite holds
		// mandatory byte-range locks on -shm during active writes, while opening
		// the isolated .db + -wal snapshot automatically rebuilds a fresh -shm
		// inside tmp.
		if retryable, copyErr := copyFileLimited(path+"-wal", snapDB+"-wal", &remaining, true); copyErr != nil {
			rm()
			lastErr = fmt.Errorf("can't copy %s to read it: %w", path, copyErr)
			if !retryable {
				return nil, nil, lastErr
			}
			continue
		}

		afterFP, afterErr := statSnapshotFn(path)
		consistent := afterErr == nil && afterFP == beforeFP
		if !consistent {
			if afterErr != nil && (errors.Is(afterErr, os.ErrNotExist) || errors.Is(afterErr, ErrNotRegular)) {
				rm()
				return nil, nil, fmt.Errorf("can't open %s: %w", path, afterErr)
			}
			if attempt < maxAttempts-1 {
				rm()
				if afterErr != nil {
					lastErr = afterErr
				} else {
					lastErr = errors.New("sqlitedb: source database changed during snapshot copy")
				}
				continue
			}
		}

		// Open the isolated snapshot with mode=rw so SQLite can recover -wal
		// and build a fresh -shm inside tmp, while query_only(1) and
		// trusted_schema(0) prevent any SQL writes or unsafe schema triggers.
		dsn := sqliteFileURI(snapDB, "mode=rw&"+readOnlyPragmas)
		db, openErr := sql.Open("sqlite", dsn)
		if openErr != nil {
			rm()
			lastErr = openErr
			continue
		}
		if pingErr := db.Ping(); pingErr != nil {
			db.Close()
			rm()
			lastErr = fmt.Errorf("can't open %s: %w", path, pingErr)
			continue
		}
		return db, func() { db.Close(); rm() }, nil
	}
	return nil, nil, lastErr
}

func sqliteFileURI(path, rawQuery string) string {
	p := filepath.ToSlash(path)
	if len(p) >= 2 && p[1] == ':' {
		p = "/" + p
	}
	u := url.URL{Scheme: "file", Path: p, RawQuery: rawQuery}
	return u.String()
}

func copyFileLimited(from, to string, remaining *int64, optional bool) (retryable bool, err error) {
	info, err := os.Lstat(from)
	if err != nil {
		if optional && errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return !errors.Is(err, os.ErrNotExist), err
	}
	if !info.Mode().IsRegular() {
		return false, ErrNotRegular
	}
	if info.Size() > *remaining {
		return false, ErrTooLarge
	}
	in, err := os.Open(from)
	if err != nil {
		if optional && errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return true, err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false, err
	}
	n, copyErr := io.Copy(out, io.LimitReader(in, *remaining+1))
	closeErr := out.Close()
	if copyErr != nil {
		return true, copyErr
	}
	if closeErr != nil {
		return false, closeErr
	}
	if n > *remaining {
		return false, ErrTooLarge
	}
	*remaining -= n
	return false, nil
}

func removeTempDir(dir string) {
	backoff := 20 * time.Millisecond
	for attempt := 0; attempt < 5; attempt++ {
		if attempt > 0 {
			time.Sleep(backoff)
			backoff *= 2
		}
		if err := os.RemoveAll(dir); err == nil || errors.Is(err, os.ErrNotExist) {
			return
		}
	}
}
