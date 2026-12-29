//go:build windows

package main

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
	"time"
)

type interval struct{ From, At, Until int64 }
type evidence map[string]interval

func (ledger evidence) accepts(row call) bool {
	record, ok := ledger[digest(row.ID)]
	return ok && record.From > 0 && record.From <= row.Began.UnixNano() && row.Began.UnixNano() <= record.At &&
		record.At <= row.End.UnixNano() && row.End.UnixNano() <= record.Until
}

type desktopWatch struct {
	last, from time.Time
	file       os.FileInfo
	length     int
	prefix     [32]byte
	pending    map[string]bool
}

func desktopAccount(root string) string {
	if !isRegularDir(root) {
		return ""
	}
	var state struct {
		Email string `json:"agy.onboarding.lastLoginUsername"`
	}
	if !readJSON(filepath.Join(root, "app_storage.json"), 8<<20, &state) {
		return ""
	}
	return normalize(state.Email)
}

func (watch *desktopWatch) sample(root, login string, now time.Time, ledger evidence) bool {
	if !isRegularDir(root) || !isRegularDir(filepath.Join(root, "logs")) {
		*watch = desktopWatch{}
		return false
	}
	path := filepath.Join(root, "logs", "language_server.log")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || login == "" || desktopAccount(root) != login {
		*watch = desktopWatch{}
		return false
	}
	sameFile := watch.file != nil && os.SameFile(watch.file, info)
	continuous := sameFile && now.After(watch.last) && now.Sub(watch.last) <= 8*time.Second
	added := false
	if !continuous || watch.file.Size() != info.Size() || !watch.file.ModTime().Equal(info.ModTime()) {
		data, err := readFile(path, 64<<20)
		if err != nil || len(data) == 0 || data[len(data)-1] != '\n' || desktopAccount(root) != login {
			*watch = desktopWatch{}
			return false
		}
		continuous = continuous && len(data) >= watch.length && sha256.Sum256(data[:watch.length]) == watch.prefix
		lines := data
		if continuous {
			lines = data[watch.length:]
		}
		active := continuous
		for line := range bytes.Lines(lines) {
			if bytes.Contains(line, []byte("[auth-login]")) || bytes.Contains(line, []byte("[auth-status]")) || bytes.Contains(line, []byte("applyAuthResult:")) {
				line = bytes.TrimSpace(line)
				continuous = false
				active = bytes.Contains(line, []byte(" auth_status_telemetry.go:")) && (bytes.HasSuffix(line, []byte(" rpc=has_auth_token has_token=true")) || bytes.HasSuffix(line, []byte(" rpc=get_auth_status valid=true")))
			}
		}
		if !active {
			*watch = desktopWatch{}
			return false
		}
		watch.file, watch.length, watch.prefix = info, len(data), sha256.Sum256(data)
		if !continuous {
			watch.from, watch.last, watch.pending = now, now, map[string]bool{}
			return false
		}
		for line := range bytes.Lines(lines) {
			match := direct().FindSubmatch(bytes.TrimSpace(bytes.TrimPrefix(line, []byte("ERROR: logging before google.Init: "))))
			if match == nil {
				continue
			}
			at, err := time.ParseInLocation("20060102 15:04:05.999999999", now.Format("2006")+string(match[1]), now.Location())
			if at.After(now.AddDate(0, 6, 0)) {
				at = at.AddDate(-1, 0, 0)
			}
			if err != nil || at.Before(watch.from) || at.After(now) {
				continue
			}
			key := digest(string(match[3]))
			entry := interval{watch.from.UnixNano(), at.UnixNano(), now.UnixNano()}
			if old, seen := ledger[key]; seen && old.At != entry.At {
				entry = interval{}
			}
			ledger[key] = entry
			watch.pending[key] = true
			added = true
		}
	}
	watch.last = now
	for key := range watch.pending {
		record := ledger[key]
		if now.Sub(time.Unix(0, record.At)) > 30*time.Minute {
			delete(watch.pending, key)
			continue
		}
		record.Until = now.UnixNano()
		ledger[key] = record
	}
	return added
}
