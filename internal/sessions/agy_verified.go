package sessions

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/lazyre"
)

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
		if err == io.EOF {
			return ids, authenticated && valid
		}
		if err != nil {
			return ids, false
		}
		line = bytes.TrimRight(line, "\r\n")
		if bytes.Contains(line, []byte("applyAuthResult:")) {
			match := agyConsumer.FindStringSubmatch(string(line))
			valid = valid && !authenticated && match != nil && strings.EqualFold(match[1], login)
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
	if info, err := os.Lstat(path + "-wal"); err == nil && info.Size() > 0 {
		shared, err := os.Lstat(path + "-shm")
		if !info.Mode().IsRegular() || err != nil || !shared.Mode().IsRegular() {
			return nil
		}
		options = "mode=ro"
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil
	} else if info, err := os.Stat(path); err != nil || info.ModTime().Before(start) {
		return nil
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
	if !strings.Contains(login, "@") {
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
					}
					continue
				}
				seen[call.ResponseID] = len(calls)
				calls = append(calls, call)
			}
		}
	}
	return slices.DeleteFunc(calls, func(call Call) bool { return call.Model == "" })
}
