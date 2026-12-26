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
	"github.com/yetone/magpie/internal/steady"
)

const (
	verifiedCallsRetention = 14 * 24 * time.Hour
	verifiedCallsCap       = 100000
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
	stream, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer stream.Close()
	reader := bufio.NewReaderSize(stream, 64<<10)
	var ids []string
	authenticated, valid := false, true
	for {
		line, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			if bytes.Contains(line, []byte("server_oauth.go:")) && bytes.Contains(line, []byte("applyAuthResult:")) {
				valid = false
			}
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = reader.ReadSlice('\n')
			}
			if err == io.EOF {
				return ids, authenticated && valid
			}
			if err != nil {
				return ids, false
			}
			continue
		}
		if err == io.EOF {
			return ids, authenticated && valid
		}
		if err != nil {
			return ids, false
		}
		line = bytes.TrimRight(line, "\r\n")
		if bytes.Contains(line, []byte("applyAuthResult:")) {
			match := agyConsumer.FindStringSubmatch(string(line))
			valid = valid && match != nil && strings.EqualFold(match[1], login)
			authenticated = true
		} else if bytes.Contains(line, []byte(" ResponseID: ")) {
			if match := agyDirect.FindStringSubmatch(string(line)); match != nil {
				valid = valid && authenticated
				ids = append(ids, match[1])
			}
		}
	}
}

func agyVerifiedSteps(path string, accepts func(agAppCall) bool, start, now time.Time) []Call {
	options := "mode=ro&immutable=1"
	walInfo, walErr := os.Lstat(path + "-wal")
	if walErr == nil && walInfo.Size() > 0 {
		shared, err := os.Lstat(path + "-shm")
		if !walInfo.Mode().IsRegular() || err != nil || !shared.Mode().IsRegular() {
			return nil
		}
		options = "mode=ro"
	} else if walErr != nil && !errors.Is(walErr, os.ErrNotExist) {
		return nil
	} else {
		dbInfo, err := os.Stat(path)
		if err != nil {
			return nil
		}
		latestMod := dbInfo.ModTime()
		if walErr == nil && walInfo.Mode().IsRegular() && walInfo.ModTime().After(latestMod) {
			latestMod = walInfo.ModTime()
		}
		if shmInfo, shmErr := os.Lstat(path + "-shm"); shmErr == nil && shmInfo.Mode().IsRegular() && shmInfo.ModTime().After(latestMod) {
			latestMod = shmInfo.ModTime()
		}
		if latestMod.Before(start) {
			return nil
		}
	}
	db, err := openSQLite(path, options)
	if err != nil {
		return nil
	}
	defer db.Close()
	tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil
	}
	defer tx.Rollback()
	steps, err := antigravitySteps(tx)
	if err != nil {
		return nil
	}
	model, err := tx.Prepare("SELECT data FROM gen_metadata WHERE idx = ?")
	if err != nil {
		return nil
	}
	defer model.Close()
	var calls []Call
	for _, step := range steps {
		if !accepts(step) || step.began.Before(start) || step.at.After(now) ||
			step.completed.Before(step.at) || step.completed.After(now) ||
			min(step.tokens.Input, step.tokens.Output, step.tokens.CacheRead, step.tokens.CacheWrite) < 0 {
			continue
		}
		var raw []byte
		if model.QueryRow(step.generator).Scan(&raw) != nil {
			continue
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

func VerifiedAgyCalls(start, now time.Time, login string) []Call {
	if !strings.Contains(login, "@") || (!Reads("agy") && !Reads("antigravity")) {
		return nil
	}
	owners := map[string]string{}
	var dirs []string
	if Reads("agy") {
		dirs = append([]string{AgyDir()}, orcaAgyDirs()...)
	}
	for _, dir := range dirs {
		logDir := filepath.Join(dir, "log")
		files, _ := os.ReadDir(logDir)
		for _, file := range files {
			if !file.Type().IsRegular() || !agyProcessLog.MatchString(file.Name()) {
				continue
			}
			info, err := file.Info()
			if err != nil || info.ModTime().Before(start) {
				continue
			}
			ids, own := agyLogResponses(filepath.Join(logDir, file.Name()), login)
			for _, id := range ids {
				if prev, found := owners[id]; !own || found && prev != dir {
					owners[id] = ""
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
	conflicted := map[string]bool{}
	var calls []Call
	desktop := AntigravityAppDir()
	var ledger desktopLedger
	if Reads("antigravity") {
		ledger, _ = readDesktopLedger()
		if len(ledger) > 0 {
			dirs = append(dirs, desktop)
		}
	}
	for _, dir := range dirs {
		if dir != desktop && len(byDir[dir]) == 0 {
			continue
		}
		accepts := func(step agAppCall) bool {
			if dir == desktop {
				owner, logged := owners[step.response]
				return (!logged || owner != "") && ledger.accepts(step, login)
			}
			return byDir[dir][step.response]
		}
		store := filepath.Join(dir, "conversations")
		files, _ := os.ReadDir(store)
		for _, file := range files {
			if !file.Type().IsRegular() || filepath.Ext(file.Name()) != ".db" {
				continue
			}
			for _, call := range agyVerifiedSteps(filepath.Join(store, file.Name()), accepts, start, now) {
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
			if id == "" || rec.At < cutoff || rec.Model == "" || min(rec.Input, rec.Output, rec.CacheRead, rec.CacheWrite) < 0 {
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
		if c.ResponseID == "" || c.Model == "" {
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
