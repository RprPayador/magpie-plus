package sessions

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/appdir"
	"github.com/yetone/magpie/internal/filelock"
	"github.com/yetone/magpie/internal/steady"
)

type desktopResponse struct {
	Owner           string
	From, At, Until int64
}

type desktopLedger map[string]desktopResponse

func desktopKey(value string) string {
	hash := sha256.Sum256([]byte(value))
	return hex.EncodeToString(hash[:])
}

func desktopLedgerPath() string {
	return filepath.Join(appdir.Config(), "family-desktop.json")
}

func readDesktopLedger() (desktopLedger, error) {
	ledger := desktopLedger{}
	data, err := os.ReadFile(desktopLedgerPath())
	if errors.Is(err, os.ErrNotExist) {
		return ledger, nil
	}
	if err != nil || json.Unmarshal(data, &ledger) != nil || ledger == nil {
		return nil, errors.New("cannot read family desktop records")
	}
	return ledger, nil
}

func (ledger desktopLedger) accepts(step agAppCall, login string) bool {
	key := desktopKey(step.response)
	record, ok := ledger[key]
	return ok && record.Owner == desktopKey(key+strings.ToLower(login)) &&
		step.began.UnixNano() >= record.From && step.began.UnixNano() <= record.At &&
		step.completed.UnixNano() >= record.At && step.completed.UnixNano() <= record.Until
}

type AgyDesktopObserver struct {
	login            string
	from, last       time.Time
	saved            time.Time
	length           int
	prefix           [32]byte
	storage, logInfo os.FileInfo
	pending          desktopLedger
}

func desktopLogin(root string) string {
	var state struct {
		Email string `json:"agy.onboarding.lastLoginUsername"`
	}
	data, err := os.ReadFile(filepath.Join(root, "app_storage.json"))
	if err != nil || json.Unmarshal(data, &state) != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(state.Email))
}

func (observer *AgyDesktopObserver) Observe(root string, now time.Time, authorized func(string) bool) error {
	if root == "" || !Reads("antigravity") {
		*observer = AgyDesktopObserver{}
		return nil
	}
	path := filepath.Join(root, "logs", "language_server.log")
	info, err := os.Stat(path)
	storage, stateErr := os.Stat(filepath.Join(root, "app_storage.json"))
	if err != nil || stateErr != nil || !info.Mode().IsRegular() || !storage.Mode().IsRegular() {
		*observer = AgyDesktopObserver{}
		return nil
	}
	same := func(before, after os.FileInfo) bool {
		return before != nil && os.SameFile(before, after) && before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
	}
	login := observer.login
	if !same(observer.storage, storage) {
		login = desktopLogin(root)
	}
	if login == "" || !authorized(login) {
		*observer = AgyDesktopObserver{}
		return nil
	}
	continuous := observer.login == login && now.After(observer.last) && now.Sub(observer.last) <= 8*time.Second
	if continuous && same(observer.logInfo, info) && same(observer.storage, storage) {
		observer.last = now
		return observer.flush(now, false)
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 || data[len(data)-1] != '\n' || desktopLogin(root) != login {
		*observer = AgyDesktopObserver{}
		return nil
	}
	continuous = continuous && os.SameFile(observer.logInfo, info) && len(data) >= observer.length &&
		sha256.Sum256(data[:observer.length]) == observer.prefix
	lines := data
	if continuous {
		lines = data[observer.length:]
	}
	active := continuous
	for raw := range bytes.Lines(lines) {
		line := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("ERROR: logging before google.Init: ")))
		if bytes.Contains(line, []byte("[auth-login]")) || bytes.Contains(line, []byte("applyAuthResult:")) ||
			bytes.Contains(line, []byte("[auth-status]")) {
			active = bytes.Contains(line, []byte(" auth_status_telemetry.go:")) &&
				(bytes.HasSuffix(line, []byte(" rpc=has_auth_token has_token=true")) ||
					bytes.HasSuffix(line, []byte(" rpc=get_auth_status valid=true")))
			continuous = false
		}
	}
	if !active {
		err := observer.flush(observer.last, true)
		*observer = AgyDesktopObserver{}
		return err
	}
	if !continuous && len(observer.pending) != 0 {
		if err := observer.flush(observer.last, true); err != nil {
			*observer = AgyDesktopObserver{}
			return err
		}
	}
	observer.storage, observer.logInfo = storage, info
	observer.length, observer.prefix, observer.last = len(data), sha256.Sum256(data), now
	if !continuous {
		observer.login, observer.from, observer.pending = login, now, desktopLedger{}
		return nil
	}
	added := false
	for raw := range bytes.Lines(lines) {
		line := strings.TrimSpace(strings.TrimPrefix(string(raw), "ERROR: logging before google.Init: "))
		match := agyDirect.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		fields := strings.Fields(line)
		at, err := time.ParseInLocation("20060102 15:04:05.999999999", now.Format("2006")+fields[0][1:]+" "+fields[1], now.Location())
		if at.After(now.AddDate(0, 6, 0)) {
			at = at.AddDate(-1, 0, 0)
		}
		if err != nil || at.Before(observer.from) || at.After(now) {
			continue
		}
		key := desktopKey(match[1])
		observer.pending[key] = desktopResponse{Owner: desktopKey(key + login), From: observer.from.UnixNano(), At: at.UnixNano()}
		added = true
	}
	return observer.flush(now, added)
}

func (observer *AgyDesktopObserver) Flush() error {
	return observer.flush(observer.last, true)
}

func (observer *AgyDesktopObserver) flush(now time.Time, added bool) error {
	if len(observer.pending) == 0 || !added && now.Sub(observer.saved) < 30*time.Second {
		return nil
	}
	unlock, held := filelock.Lock(desktopLedgerPath()+".lock", filelock.Wait)
	if !held {
		return errors.New("family desktop records busy")
	}
	defer unlock()
	ledger, err := readDesktopLedger()
	if err != nil {
		return err
	}
	for key, record := range ledger {
		if record.At < now.Add(-30*24*time.Hour).UnixNano() {
			delete(ledger, key)
		}
	}
	for key, record := range observer.pending {
		record.Until = now.UnixNano()
		if old, found := ledger[key]; found {
			if old.Owner != record.Owner || old.At != record.At {
				record.Owner = ""
			}
			record.Until = max(record.Until, old.Until)
		}
		ledger[key] = record
	}
	encoded, err := json.Marshal(ledger)
	if err != nil {
		return err
	}
	if err := steady.WriteFile(desktopLedgerPath(), encoded, 0600); err != nil {
		return err
	}
	observer.saved = now
	for key, record := range observer.pending {
		if now.Sub(time.Unix(0, record.At)) >= 30*time.Minute {
			delete(observer.pending, key)
		}
	}
	return nil
}
