package sessions

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/appdir"
	"github.com/yetone/magpie/internal/filelock"
	"github.com/yetone/magpie/internal/lazyre"
	"github.com/yetone/magpie/internal/sqlitedb"
	"github.com/yetone/magpie/internal/steady"
)

const (
	verifiedCallsRetention = 14 * 24 * time.Hour
	verifiedCallsCap       = 100000
	verifiedLogBufBytes    = 64 << 10
	verifiedLogOverlap     = 64
)

// Scanning budgets and caps (package vars so unit tests can exercise limits
// with small fixtures).
var (
	maxVerifiedCLISessionDirs  = 256
	maxVerifiedConversationDBs = 512
	maxVerifiedDBBytes         = sqlitedb.DefaultMaxBytes
	maxVerifiedStepsRows       = 50000
	maxVerifiedGenMetaRow      = int64(32 << 20)
	maxVerifiedGenMetaTotal    = int64(64 << 20)
	maxVerifiedDBTimeout       = 10 * time.Second
	maxVerifiedLogBytes        = int64(64 << 20)
	maxVerifiedLogIDs          = 100000
)

type verifiedCallRecord struct {
	At         int64  `json:"at"`
	Model      string `json:"model"`
	Input      int    `json:"input"`
	Output     int    `json:"output"`
	CacheRead  int    `json:"cacheRead,omitempty"`
	CacheWrite int    `json:"cacheWrite,omitempty"`
	Reasoning  int    `json:"reasoning,omitempty"`
	Millis     int64  `json:"millis,omitempty"`
}

type verifiedCallsLedger struct {
	// Legacy single-account fields kept for transparent migration on read.
	Binding  string                                   `json:"binding,omitempty"`
	Calls    map[string]verifiedCallRecord            `json:"calls,omitempty"`
	Accounts map[string]map[string]verifiedCallRecord `json:"accounts,omitempty"`
}

func verifiedCallsPath() string {
	return filepath.Join(appdir.Config(), "family-verified-calls.json")
}

func verifiedCallsBinding(login string) string {
	sum := sha256.Sum256([]byte("family-verified-calls\x00" + strings.ToLower(strings.TrimSpace(login))))
	return hex.EncodeToString(sum[:])
}

var (
	agyProcessLog = lazyre.New(`^(?:acp-server-\d{8}_\d{6}-\d+|cli-\d{8}_\d{6})\.log$`)
	agyConsumer   = lazyre.New(`^I\d{4} \d\d:\d\d:\d\d\.\d+\s+\d+ server_oauth\.go:\d+\] applyAuthResult: email=([^,\s]+), authMethod=consumer, quotaProject=$`)
	agyDirect     = lazyre.New(`^I\d{4} \d\d:\d\d:\d\d\.\d+\s+\d+ http_helpers\.go:\d+\] URL: https://(?:daily-)?cloudcode-pa\.googleapis\.com/v1internal:(?:streamGenerateContent\?alt=sse|generateContent) Trace: [\w-]+ ResponseID: ([\w-]{12,128})$`)
)

func agyLogResponses(path, login string) ([]string, bool) {
	ids, valid, _ := scanAgyLog(path, login)
	return ids, valid
}

// scanAgyLog scans a CLI/ACP server log and returns:
//   - ids: ResponseIDs observed in complete log lines (capped at maxVerifiedLogIDs)
//   - valid: true only when the log is regular, within size/count limits, and
//     every applyAuthResult matches login before any ResponseID
//   - authConflict: true when an explicit applyAuthResult line contradicts
//     login (foreign account, non-consumer authMethod, non-empty quotaProject,
//     or an applyAuthResult marker inside an overlong line).
func scanAgyLog(path, login string) (ids []string, valid bool, authConflict bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false, false
	}
	stream, err := os.Open(path)
	if err != nil {
		return nil, false, false
	}
	defer stream.Close()
	reader := bufio.NewReaderSize(stream, verifiedLogBufBytes)
	authenticated := false
	valid = true
	var scanned int64
	var overlap [verifiedLogOverlap]byte
	var bridge [verifiedLogOverlap * 2]byte
	authMarker := []byte("applyAuthResult:")
	respMarker := []byte(" ResponseID: ")
	for {
		line, err := reader.ReadSlice('\n')
		scanned += int64(len(line))
		if scanned > maxVerifiedLogBytes {
			return ids, false, authConflict
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			if bytes.Contains(line, authMarker) {
				valid = false
				authConflict = true
			}
			overlapLen := min(len(line), verifiedLogOverlap)
			copy(overlap[:overlapLen], line[len(line)-overlapLen:])
			for errors.Is(err, bufio.ErrBufferFull) {
				var chunk []byte
				chunk, err = reader.ReadSlice('\n')
				scanned += int64(len(chunk))
				if scanned > maxVerifiedLogBytes {
					return ids, false, authConflict
				}
				if len(chunk) > 0 {
					headLen := min(len(chunk), verifiedLogOverlap)
					n := copy(bridge[:], overlap[:overlapLen])
					n += copy(bridge[n:], chunk[:headLen])
					if bytes.Contains(bridge[:n], authMarker) || bytes.Contains(chunk, authMarker) {
						valid = false
						authConflict = true
					}
					if len(chunk) >= verifiedLogOverlap {
						overlapLen = verifiedLogOverlap
						copy(overlap[:overlapLen], chunk[len(chunk)-verifiedLogOverlap:])
					} else {
						tailStart := max(0, n-verifiedLogOverlap)
						overlapLen = copy(overlap[:], bridge[tailStart:n])
					}
				}
			}
			if errors.Is(err, io.EOF) {
				return ids, authenticated && valid, authConflict
			}
			if err != nil {
				return ids, false, authConflict
			}
			continue
		}
		if errors.Is(err, io.EOF) {
			return ids, authenticated && valid, authConflict
		}
		if err != nil {
			return ids, false, authConflict
		}
		line = bytes.TrimRight(line, "\r\n")
		if bytes.Contains(line, authMarker) {
			match := agyConsumer.FindSubmatch(line)
			if match == nil || !strings.EqualFold(string(match[1]), login) {
				valid = false
				authConflict = true
			}
			authenticated = true
		} else if bytes.Contains(line, respMarker) {
			if match := agyDirect.FindSubmatch(line); match != nil {
				if len(ids) >= maxVerifiedLogIDs {
					return ids, false, authConflict
				}
				valid = valid && authenticated
				ids = append(ids, string(match[1]))
			}
		}
	}
}

func statVerifiedDB(path string) (wal sqlitedb.WAL, latestMod time.Time, ok bool) {
	dbInfo, err := os.Lstat(path)
	if err != nil || !dbInfo.Mode().IsRegular() {
		return sqlitedb.WAL{}, time.Time{}, false
	}
	latestMod = dbInfo.ModTime()
	if walInfo, walErr := os.Lstat(path + "-wal"); walErr == nil {
		if !walInfo.Mode().IsRegular() {
			return sqlitedb.WAL{}, time.Time{}, false
		}
		if walInfo.Size() > 0 {
			wal.WAL = true
		}
		if walInfo.ModTime().After(latestMod) {
			latestMod = walInfo.ModTime()
		}
	} else if !errors.Is(walErr, os.ErrNotExist) {
		return sqlitedb.WAL{}, time.Time{}, false
	}
	if shmInfo, shmErr := os.Lstat(path + "-shm"); shmErr == nil {
		if !shmInfo.Mode().IsRegular() {
			return sqlitedb.WAL{}, time.Time{}, false
		}
		wal.SHM = true
		if shmInfo.ModTime().After(latestMod) {
			latestMod = shmInfo.ModTime()
		}
	} else if !errors.Is(shmErr, os.ErrNotExist) {
		return sqlitedb.WAL{}, time.Time{}, false
	}
	return wal, latestMod, true
}

func agyVerifiedSteps(path string, accepts func(agAppCall) bool, start, now time.Time) []Call {
	wal, latestMod, ok := statVerifiedDB(path)
	if !ok || latestMod.Before(start) {
		return nil
	}
	db, done, err := sqlitedb.OpenReadOnlyWithOptions(path, wal, sqlitedb.ReadOnlyOptions{
		StrictLstat: true,
		MaxBytes:    maxVerifiedDBBytes,
	})
	if err != nil {
		return nil
	}
	defer done()

	ctx := context.Background()
	var cancel context.CancelFunc = func() {}
	if maxVerifiedDBTimeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, maxVerifiedDBTimeout)
	}
	defer cancel()

	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil
	}
	defer tx.Rollback()

	rowLimit := maxVerifiedStepsRows
	if rowLimit <= 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx,
		"SELECT idx, metadata FROM steps WHERE length(metadata) BETWEEN 1 AND 1048576 ORDER BY idx DESC LIMIT ?",
		rowLimit+1,
	)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var steps []agAppCall
	byResponse := map[string]int{}
	scannedRows := 0
	for rows.Next() {
		if ctx.Err() != nil {
			return nil
		}
		if scannedRows >= rowLimit {
			break
		}
		scannedRows++
		var idx int64
		var b []byte
		if rows.Scan(&idx, &b) != nil {
			continue
		}
		c, gen, ok := agAppStep(b)
		if !ok {
			continue
		}
		c.step, c.generator = idx, gen
		if i, seen := byResponse[c.response]; seen && c.response != "" {
			prior := &steps[i]
			if !c.began.IsZero() && (prior.began.IsZero() || c.began.Before(prior.began)) {
				prior.began = c.began
			}
			if !c.first.IsZero() {
				prior.first = c.first
			}
			continue
		}
		if c.response != "" {
			byResponse[c.response] = len(steps)
		}
		steps = append(steps, c)
	}
	if rows.Err() != nil || ctx.Err() != nil {
		return nil
	}

	// Process newest generations first so hitting the gen_metadata byte budget
	// retains the most recent calls rather than dropping them.
	slices.SortFunc(steps, func(a, b agAppCall) int {
		if diff := cmp.Compare(b.generator, a.generator); diff != 0 {
			return diff
		}
		if !a.at.Equal(b.at) {
			if b.at.Before(a.at) {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.response, a.response)
	})

	var calls []Call
	var genBytes int64
	for _, step := range steps {
		if ctx.Err() != nil {
			return nil
		}
		if !accepts(step) || step.began.Before(start) || step.at.After(now) ||
			step.completed.Before(step.at) || step.completed.After(now) ||
			min(step.tokens.Input, step.tokens.Output, step.tokens.CacheRead, step.tokens.CacheWrite) < 0 {
			continue
		}
		remaining := maxVerifiedGenMetaTotal - genBytes
		if remaining <= 0 {
			break
		}
		rowCap := min(maxVerifiedGenMetaRow, remaining)
		var raw []byte
		if err := tx.QueryRowContext(ctx,
			"SELECT data FROM gen_metadata WHERE idx = ? AND length(data) <= ?",
			step.generator, rowCap,
		).Scan(&raw); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			continue
		}
		genBytes += int64(len(raw))
		if genBytes > maxVerifiedGenMetaTotal {
			break
		}
		if served := agAppModel(raw); served != "" {
			calls = append(calls, Call{
				Agent: "agy", Time: step.at, Model: served, Tokens: step.tokens,
				ResponseID: step.response, Reasoning: step.reasoning,
				Millis: timesFrom(step.at, step.first, step.completed).millis,
			})
		}
	}
	return calls
}

func t3AgyDirsStrict() []string {
	home, err := appdir.Home()
	if err != nil {
		return nil
	}
	base := appdir.T3Code(home)
	if base == "" || !isRegularDir(base) {
		return nil
	}
	var out []string
	for _, state := range []string{"userdata", "dev"} {
		stateDir := filepath.Join(base, state)
		if !isRegularDir(stateDir) {
			continue
		}
		provDir := filepath.Join(stateDir, "providers")
		if !isRegularDir(provDir) {
			continue
		}
		root := filepath.Join(provDir, "antigravity")
		if !isRegularDir(root) {
			continue
		}
		entries, _ := os.ReadDir(root)
		for _, e := range entries {
			if !e.IsDir() || e.Type()&os.ModeSymlink != 0 {
				continue
			}
			instDir := filepath.Join(root, e.Name())
			if !isRegularDir(instDir) {
				continue
			}
			acpDir := filepath.Join(instDir, "antigravity-acp")
			if isRegularDir(acpDir) {
				out = append(out, acpDir)
			}
		}
	}
	return out
}

func antigravityProfilesDirsStrict() []string {
	home, err := appdir.Home()
	if err != nil {
		return nil
	}
	var profileRoots []string
	gemini := filepath.Join(home, ".gemini")
	if isRegularDir(gemini) {
		if r := filepath.Join(gemini, "antigravity-profiles"); isRegularDir(r) {
			profileRoots = append(profileRoots, r)
		}
	}
	for _, orcaBase := range appdir.OrcaDirsStrict(home) {
		if !isRegularDir(orcaBase) {
			continue
		}
		if r := filepath.Join(orcaBase, "antigravity-profiles"); isRegularDir(r) {
			profileRoots = append(profileRoots, r)
		}
	}
	var out []string
	addIfDir := func(d string) {
		if isRegularDir(d) && (isRegularDir(filepath.Join(d, "conversations")) || isRegularDir(filepath.Join(d, "log"))) {
			out = append(out, d)
		}
	}
	for _, root := range profileRoots {
		entries, _ := os.ReadDir(root)
		for _, e := range entries {
			if !e.IsDir() || e.Type()&os.ModeSymlink != 0 {
				continue
			}
			prof := filepath.Join(root, e.Name())
			if !isRegularDir(prof) {
				continue
			}
			addIfDir(prof)
			addIfDir(filepath.Join(prof, "antigravity-acp"))
			addIfDir(filepath.Join(prof, "antigravity-cli"))
			if h := filepath.Join(prof, "home"); isRegularDir(h) {
				addIfDir(h)
				if g := filepath.Join(h, ".gemini"); isRegularDir(g) {
					addIfDir(filepath.Join(g, "antigravity-cli"))
					addIfDir(filepath.Join(g, "antigravity-acp"))
				}
			}
		}
	}
	return out
}

func dirActivityModTime(dir string) time.Time {
	var latest time.Time
	for _, p := range []string{dir, filepath.Join(dir, "log"), filepath.Join(dir, "conversations")} {
		if info, err := os.Lstat(p); err == nil && info.IsDir() && info.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0 {
			if info.ModTime().After(latest) {
				latest = info.ModTime()
			}
		}
	}
	return latest
}

func verifiedCLISessionDirs() []string {
	var candidates []string
	add := func(d string) {
		if d == "" || !isRegularDir(d) {
			return
		}
		if !slices.ContainsFunc(candidates, func(prev string) bool { return sameDir(prev, d) }) {
			candidates = append(candidates, d)
		}
	}
	if home, err := appdir.Home(); err == nil {
		gemini := filepath.Join(home, ".gemini")
		if isRegularDir(gemini) {
			add(AgyDir())
			add(agyAcpDir())
		}
	}
	for _, d := range orcaAgyDirsStrict() {
		add(d)
	}
	for _, d := range t3AgyDirsStrict() {
		add(d)
	}
	for _, d := range antigravityProfilesDirsStrict() {
		add(d)
	}

	if maxVerifiedCLISessionDirs > 0 && len(candidates) > maxVerifiedCLISessionDirs {
		type rankedDir struct {
			dir string
			mod time.Time
		}
		ranked := make([]rankedDir, len(candidates))
		for i, d := range candidates {
			ranked[i] = rankedDir{dir: d, mod: dirActivityModTime(d)}
		}
		slices.SortFunc(ranked, func(a, b rankedDir) int {
			if !a.mod.Equal(b.mod) {
				if b.mod.Before(a.mod) {
					return -1
				}
				return 1
			}
			return cmp.Compare(a.dir, b.dir)
		})
		candidates = candidates[:maxVerifiedCLISessionDirs]
		for i := range candidates {
			candidates[i] = ranked[i].dir
		}
	}
	return candidates
}

func VerifiedAgyCalls(start, now time.Time, login string) []Call {
	if !strings.Contains(login, "@") || (!Reads("agy") && !Reads("antigravity")) {
		return nil
	}
	owners := map[string]string{}
	conflicted := map[string]bool{}
	var dirs []string
	if Reads("agy") {
		dirs = verifiedCLISessionDirs()
	}
	for _, dir := range dirs {
		logDir := filepath.Join(dir, "log")
		if !isRegularDir(logDir) {
			continue
		}
		files, _ := os.ReadDir(logDir)
		for _, file := range files {
			if !file.Type().IsRegular() || !agyProcessLog.MatchString(file.Name()) {
				continue
			}
			info, err := file.Info()
			if err != nil || info.ModTime().Before(start) {
				continue
			}
			ids, own, authConflict := scanAgyLog(filepath.Join(logDir, file.Name()), login)
			for _, id := range ids {
				if authConflict {
					owners[id] = ""
					if id != "" {
						conflicted[id] = true
					}
					continue
				}
				if !own {
					owners[id] = ""
					continue
				}
				if prev, found := owners[id]; found && prev != dir {
					owners[id] = ""
					if prev != "" && id != "" {
						conflicted[id] = true
					}
				} else {
					owners[id] = dir
				}
			}
		}
	}
	byDir := map[string]map[string]bool{}
	for id, dir := range owners {
		if dir != "" {
			if byDir[dir] == nil {
				byDir[dir] = map[string]bool{}
			}
			byDir[dir][id] = true
		}
	}
	seen := map[string]int{}
	var calls []Call
	desktopDirs := map[string]bool{}
	var ledger desktopLedger
	if Reads("antigravity") {
		ledger, _ = readDesktopLedger()
		if len(ledger) > 0 {
			for _, d := range []string{AntigravityAppDir(), AntigravityInsidersDir()} {
				if !isRegularDir(d) {
					continue
				}
				desktopDirs[d] = true
				if !slices.ContainsFunc(dirs, func(prev string) bool { return sameDir(prev, d) }) {
					dirs = append(dirs, d)
				}
			}
		}
	}

	type dbCandidate struct {
		dir       string
		path      string
		mod       time.Time
		isDesktop bool
	}
	var dbCandidates []dbCandidate
	for _, dir := range dirs {
		isDesktop := desktopDirs[dir]
		if !isDesktop && len(byDir[dir]) == 0 {
			continue
		}
		store := filepath.Join(dir, "conversations")
		if !isRegularDir(store) {
			continue
		}
		files, _ := os.ReadDir(store)
		for _, file := range files {
			if !file.Type().IsRegular() || filepath.Ext(file.Name()) != ".db" {
				continue
			}
			dbPath := filepath.Join(store, file.Name())
			_, latestMod, ok := statVerifiedDB(dbPath)
			if !ok {
				continue
			}
			dbCandidates = append(dbCandidates, dbCandidate{
				dir:       dir,
				path:      dbPath,
				mod:       latestMod,
				isDesktop: isDesktop,
			})
		}
	}

	if maxVerifiedConversationDBs > 0 && len(dbCandidates) > maxVerifiedConversationDBs {
		slices.SortFunc(dbCandidates, func(a, b dbCandidate) int {
			if !a.mod.Equal(b.mod) {
				if b.mod.Before(a.mod) {
					return -1
				}
				return 1
			}
			return cmp.Compare(a.path, b.path)
		})
		dbCandidates = dbCandidates[:maxVerifiedConversationDBs]
	}

	for _, cand := range dbCandidates {
		dir := cand.dir
		isDesktop := cand.isDesktop
		accepts := func(step agAppCall) bool {
			if isDesktop {
				owner, logged := owners[step.response]
				return (!logged || owner != "") && ledger.accepts(step, login)
			}
			return byDir[dir][step.response]
		}
		for _, call := range agyVerifiedSteps(cand.path, accepts, start, now) {
			if index, found := seen[call.ResponseID]; found {
				previous := &calls[index]
				if previous.Tokens != call.Tokens || previous.Model != call.Model || !previous.Time.Equal(call.Time) {
					previous.Model = ""
					conflicted[call.ResponseID] = true
				}
				continue
			}
			seen[call.ResponseID] = len(calls)
			calls = append(calls, call)
		}
	}
	live := slices.DeleteFunc(calls, func(call Call) bool { return call.Model == "" })
	return syncVerifiedCallsLedger(live, conflicted, start, now, login)
}

func syncVerifiedCallsLedger(live []Call, conflicted map[string]bool, start, now time.Time, login string) []Call {
	path := verifiedCallsPath()
	unlock, held := filelock.Lock(path+".lock", filelock.Wait)
	if !held {
		return live
	}
	defer unlock()

	binding := verifiedCallsBinding(login)
	var ledger verifiedCallsLedger
	existed := false
	data, err := os.ReadFile(path)
	if err == nil {
		if json.Unmarshal(data, &ledger) != nil {
			return live
		}
		existed = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return live
	}

	changed := false
	if !existed {
		ledger = verifiedCallsLedger{Accounts: map[string]map[string]verifiedCallRecord{}}
	} else {
		if ledger.Accounts == nil {
			ledger.Accounts = map[string]map[string]verifiedCallRecord{}
		}
		if ledger.Binding != "" || len(ledger.Calls) > 0 {
			if ledger.Binding != "" && len(ledger.Calls) > 0 {
				dst := ledger.Accounts[ledger.Binding]
				if dst == nil {
					dst = make(map[string]verifiedCallRecord, len(ledger.Calls))
				}
				for id, rec := range ledger.Calls {
					if _, exists := dst[id]; !exists {
						dst[id] = rec
					}
				}
				ledger.Accounts[ledger.Binding] = dst
			}
			ledger.Binding = ""
			ledger.Calls = nil
			changed = true
		}
	}

	acctCalls := ledger.Accounts[binding]

	liveByID := make(map[string]bool, len(live))
	for _, c := range live {
		if c.ResponseID != "" {
			liveByID[c.ResponseID] = true
		}
	}

	merged := make([]Call, len(live), len(live)+len(acctCalls))
	copy(merged, live)
	if len(acctCalls) > 0 {
		startNano := start.UnixNano()
		nowNano := now.UnixNano()
		for id, rec := range acctCalls {
			if id == "" || liveByID[id] || conflicted[id] || rec.Model == "" {
				continue
			}
			if rec.At < startNano || rec.At > nowNano {
				continue
			}
			if min(rec.Input, rec.Output, rec.CacheRead, rec.CacheWrite) < 0 {
				continue
			}
			toks := Tokens{
				Input:      rec.Input,
				Output:     rec.Output,
				CacheRead:  rec.CacheRead,
				CacheWrite: rec.CacheWrite,
			}
			if toks.zero() {
				continue
			}
			merged = append(merged, Call{
				Agent:      "agy",
				Time:       time.Unix(0, rec.At),
				Model:      rec.Model,
				Tokens:     toks,
				ResponseID: id,
				Reasoning:  rec.Reasoning,
				Millis:     rec.Millis,
			})
		}
	}

	cutoff := now.Add(-verifiedCallsRetention).UnixNano()
	for acctKey, callsMap := range ledger.Accounts {
		if acctKey == "" {
			delete(ledger.Accounts, acctKey)
			changed = true
			continue
		}
		for id, rec := range callsMap {
			if id == "" || (acctKey == binding && conflicted[id]) || rec.At < cutoff || rec.Model == "" || min(rec.Input, rec.Output, rec.CacheRead, rec.CacheWrite) < 0 {
				delete(callsMap, id)
				changed = true
			}
		}
		if len(callsMap) == 0 {
			delete(ledger.Accounts, acctKey)
			changed = true
		}
	}
	acctCalls = ledger.Accounts[binding]
	for _, c := range live {
		if c.ResponseID == "" || c.Model == "" || conflicted[c.ResponseID] {
			continue
		}
		at := c.Time.UnixNano()
		if at < cutoff {
			continue
		}
		rec := verifiedCallRecord{
			At:         at,
			Model:      c.Model,
			Input:      c.Tokens.Input,
			Output:     c.Tokens.Output,
			CacheRead:  c.Tokens.CacheRead,
			CacheWrite: c.Tokens.CacheWrite,
			Reasoning:  c.Reasoning,
			Millis:     c.Millis,
		}
		if acctCalls == nil {
			acctCalls = map[string]verifiedCallRecord{}
			ledger.Accounts[binding] = acctCalls
		}
		if old, ok := acctCalls[c.ResponseID]; !ok || old != rec {
			acctCalls[c.ResponseID] = rec
			changed = true
		}
	}
	if len(acctCalls) > verifiedCallsCap {
		type entry struct {
			id string
			at int64
		}
		entries := make([]entry, 0, len(acctCalls))
		for id, rec := range acctCalls {
			entries = append(entries, entry{id: id, at: rec.At})
		}
		slices.SortFunc(entries, func(a, b entry) int {
			if diff := cmp.Compare(a.at, b.at); diff != 0 {
				return diff
			}
			return cmp.Compare(a.id, b.id)
		})
		for _, e := range entries[:len(entries)-verifiedCallsCap] {
			delete(acctCalls, e.id)
		}
		changed = true
	}
	if changed && (existed || len(ledger.Accounts) > 0) {
		if encoded, err := json.Marshal(ledger); err == nil {
			_ = steady.WriteFile(path, encoded, 0600)
		}
	}

	slices.SortFunc(merged, func(a, b Call) int {
		if diff := a.Time.Compare(b.Time); diff != 0 {
			return diff
		}
		return cmp.Compare(a.ResponseID, b.ResponseID)
	})
	return merged
}
