//go:build windows

package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

type tokens struct {
	Input  int64 `json:"in"`
	Output int64 `json:"out"`
	Write  int64 `json:"cache_write"`
	Read   int64 `json:"cache_read"`
	Hour   int64 `json:"cache_write_1h"`
}

func (counts tokens) valid() bool {
	return min(counts.Input, counts.Output, counts.Read, counts.Write, counts.Hour) >= 0 &&
		max(counts.Input, counts.Output, counts.Read, counts.Write) <= 1<<31 && counts.Hour <= counts.Write &&
		counts.Input+counts.Output+counts.Read+counts.Write > 0
}

type call struct {
	tokens
	ID         string    `json:"response_id"`
	Model      string    `json:"model"`
	At         time.Time `json:"t"`
	Began, End time.Time `json:"-"`
	Overlap    bool      `json:"-"`
}

func lazyPattern(pattern string) func() *regexp.Regexp {
	return sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(pattern) })
}

var (
	processName      = lazyPattern(`^(?:acp-server-\d{8}_\d{6}-\d+|cli-\d{8}_\d{6})\.log$`)
	consumer         = lazyPattern(`^I\d{4} \d\d:\d\d:\d\d\.\d+\s+(\d+) server_oauth\.go:\d+\] applyAuthResult: email=([^,\s]+), authMethod=consumer, quotaProject=$`)
	direct           = lazyPattern(`^I(\d{4} \d\d:\d\d:\d\d\.\d+)\s+(\d+) http_helpers\.go:\d+\] URL: https://(?:daily-)?cloudcode-pa\.googleapis\.com/v1internal:(?:streamGenerateContent\?alt=sse|generateContent) Trace: [\w-]+ ResponseID: ([\w-]{12,128})$`)
	deployment       = lazyPattern(`^(gemini-.+)-[a-z]$`)
	effort           = lazyPattern(`-(?:extra-high|extra-low|minimal|low|medium|high|xhigh|none|thinking)$`)
	geminiExperiment = lazyPattern(`^(gemini-.+)-(?:control|treatment|baseline|canary|experiment|shadow|variant)(?:-[a-z0-9]+)?$`)
	displayParen     = lazyPattern(`\s*\([^)]*\)\s*$`)
	spaceGaps        = lazyPattern(`[\s_]+`)
	claudeDot        = lazyPattern(`^(claude-[a-z]+-\d+)\.(\d+.*)$`)
)

var agyRoleAliases = map[string]string{
	"gemini-pro-orchestrator":        "gemini-4-carbon",
	"gemini-pro-orchestrator-carbon": "gemini-4-carbon",
	"gemini-pro-orchestrator-argon":  "gemini-4-argon",
	"gemini-pro-orchestrator-g1-pro": "gemini-4-argon",
	"gemini-pro-orchestrator-neon":   "gemini-4-neon",
	"gemini-pro-orchestrator-helium": "gemini-4-helium",
	"gemini-flash-worker-agy":        "gemini-4-hydrogen",
}

var agyDisplayRoleAliases = map[string]string{
	"orchestrator (carbon)": "gemini-4-carbon",
	"orchestrator (argon)":  "gemini-4-argon",
	"orchestrator (neon)":   "gemini-4-neon",
	"orchestrator (helium)": "gemini-4-helium",
	"gemini flash":          "gemini-4-hydrogen",
}

var agyCanonicalAliases = map[string]string{
	"gemini-neon":                   "gemini-4-neon",
	"gemini-carbon":                 "gemini-4-carbon",
	"gemini-argon":                  "gemini-4-argon",
	"gemini-helium":                 "gemini-4-helium",
	"gemini-hydrogen":               "gemini-4-hydrogen",
	"gemini-3.1-pro":                "gemini-3.1-pro-preview",
	"gemini-3-pro":                  "gemini-3.1-pro-preview",
	"gemini-3-flash":                "gemini-3-flash-preview",
	"gemini-3.1-flash-lite-preview": "gemini-3.1-flash-lite",
	"gemini-3-flash-agent":          "gemini-3.5-flash",
}

func familyID(model string) string {
	s := normalize(model)
	if s == "" {
		return ""
	}
	if mapped, ok := agyDisplayRoleAliases[s]; ok {
		return mapped
	}
	for _, prefix := range []string{"antigravity/", "agy-cli/", "agy-cli-plugin/", "google/", "anthropic/", "openai/"} {
		if after, ok := strings.CutPrefix(s, prefix); ok && after != "" {
			s = after
			break
		}
	}
	if strings.ContainsAny(s, " ()") {
		cleaned := strings.TrimSpace(displayParen().ReplaceAllString(s, ""))
		if mapped, ok := agyDisplayRoleAliases[cleaned]; ok {
			return mapped
		}
		if strings.HasPrefix(cleaned, "gemini ") || strings.HasPrefix(cleaned, "claude ") || strings.HasPrefix(cleaned, "gpt-") || strings.HasPrefix(cleaned, "gpt ") {
			s = spaceGaps().ReplaceAllString(cleaned, "-")
		}
	}
	if strings.HasPrefix(s, "claude-") {
		for claudeDot().MatchString(s) {
			s = claudeDot().ReplaceAllString(s, "$1-$2")
		}
	}
	s = deployment().ReplaceAllString(s, "$1")
	for range 6 {
		before := s
		s = effort().ReplaceAllString(s, "")
		if strings.HasPrefix(s, "gemini-") {
			s = strings.TrimSuffix(s, "-tiered")
			s = strings.TrimSuffix(s, "-trial")
			s = geminiExperiment().ReplaceAllString(s, "$1")
		}
		if s == before {
			break
		}
	}
	if mapped, ok := agyRoleAliases[s]; ok {
		s = mapped
	}
	if mapped, ok := agyCanonicalAliases[s]; ok {
		s = mapped
	}
	return s
}

func logIDs(path, login string) ([]string, bool) {
	file, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, 128<<10)
	var ids []string
	authenticated, valid := false, true
	for {
		line, err := reader.ReadSlice('\n')
		if err == io.EOF {
			return ids, valid && authenticated && len(line) == 0
		}
		if err != nil {
			return ids, false
		}
		line = bytes.TrimRight(line, "\r\n")
		if bytes.Contains(line, []byte("applyAuthResult:")) {
			match := consumer().FindSubmatch(line)
			valid = valid && !authenticated && match != nil && normalize(string(match[2])) == login
			authenticated = true
		} else if bytes.Contains(line, []byte(" ResponseID: ")) {
			if match := direct().FindSubmatch(line); match != nil {
				valid = valid && authenticated
				ids = append(ids, string(match[3]))
			}
		}
	}
}

func (dirs paths) cliDirs() []string {
	gemini := filepath.Join(dirs.home, ".gemini")
	all := []string{filepath.Join(gemini, "antigravity-cli"), filepath.Join(gemini, "antigravity-acp")}
	roots := []string{filepath.Join(gemini, "sessions")}
	for _, base := range []string{filepath.Join(dirs.roaming, "orca"), filepath.Join(dirs.roaming, "Orca"), filepath.Join(dirs.roaming, "orca-dev"), filepath.Join(dirs.home, ".orca"), os.Getenv("ORCA_USER_DATA_PATH"), os.Getenv("ORCA_DEV_USER_DATA_PATH")} {
		if localPath(base) {
			roots = append(roots, filepath.Join(base, "agy-sessions"))
		}
	}
	for index, root := range roots {
		entries, _ := os.ReadDir(root)
		for _, entry := range entries {
			if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			slot := filepath.Join(root, entry.Name())
			if index == 0 {
				info, err := os.Stat(filepath.Join(slot, "brain"))
				if err != nil || !info.IsDir() {
					continue
				}
			}
			if !slices.ContainsFunc(all, func(other string) bool { return strings.EqualFold(slot, other) }) {
				all = append(all, slot)
			}
		}
	}
	return all
}

func walk(raw []byte, visit func(int, uint64, []byte)) bool {
	for len(raw) > 0 {
		tag, count := binary.Uvarint(raw)
		if count <= 0 || tag>>3 == 0 {
			return false
		}
		field := int(tag >> 3)
		raw = raw[count:]
		switch tag & 7 {
		case 0, 2:
			value, size := binary.Uvarint(raw)
			if size <= 0 {
				return false
			}
			raw = raw[size:]
			if tag&7 == 0 {
				visit(field, value, nil)
			} else {
				if value > uint64(len(raw)) {
					return false
				}
				visit(field, 0, raw[:value])
				raw = raw[value:]
			}
		case 1, 5:
			size := 8
			if tag&7 == 5 {
				size = 4
			}
			if len(raw) < size {
				return false
			}
			raw = raw[size:]
		default:
			return false
		}
	}
	return true
}

func timestamp(raw []byte) time.Time {
	var seconds, nanos uint64
	ok := walk(raw, func(field int, value uint64, data []byte) {
		if field == 1 {
			seconds = value
		}
		if field == 2 {
			nanos = value
		}
	})
	if !ok || seconds == 0 || seconds > 1<<40 || nanos >= 1e9 {
		return time.Time{}
	}
	return time.Unix(int64(seconds), int64(nanos))
}

func step(raw []byte) (call, int64, bool) {
	var row call
	generator := int64(-1)
	valid := true
	ok := walk(raw, func(field int, value uint64, data []byte) {
		switch field {
		case 1:
			row.At = timestamp(data)
			row.Began = row.At
		case 8:
			row.End = timestamp(data)
		case 9:
			valid = valid && walk(data, func(key int, num uint64, part []byte) {
				switch key {
				case 2:
					row.Input = int64(num)
				case 3:
					row.Output = int64(num)
				case 4:
					row.Write = int64(num)
				case 5:
					row.Read = int64(num)
				case 11:
					row.ID = string(part)
				}
			})
		case 20:
			if data == nil {
				valid = false
				return
			}
			if generator < 0 {
				generator = 0
			}
			valid = valid && walk(data, func(key int, num uint64, part []byte) {
				if key == 3 && part == nil {
					generator = int64(num)
				}
			})
		}
	})
	return row, generator, ok && valid && !row.At.IsZero() && row.ID != "" && row.tokens.valid()
}

func servedModel(raw []byte) string {
	var names [23]string
	valid := true
	ok := walk(raw, func(field int, value uint64, data []byte) {
		if field != 1 {
			return
		}
		valid = valid && walk(data, func(key int, num uint64, part []byte) {
			if (key == 19 || key == 21 || key == 22) && len(part) <= 200 {
				names[key] = normalize(string(part))
			}
		})
	})
	if !ok || !valid {
		return ""
	}
	for _, id := range names {
		if id != "" {
			return deployment().ReplaceAllString(id, "$1")
		}
	}
	return ""
}

func steps(ctx context.Context, path string, since, now time.Time, accept func(call) bool) []call {
	flags := "mode=ro&immutable=1"
	if wal, err := os.Lstat(path + "-wal"); err == nil && wal.Size() > 0 {
		shared, err := os.Lstat(path + "-shm")
		if err != nil || !wal.Mode().IsRegular() || !shared.Mode().IsRegular() {
			return nil
		}
		flags = "mode=ro"
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil
	} else if info, err := os.Stat(path); err != nil || info.ModTime().Before(since) {
		return nil
	}
	dsn := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(path), RawQuery: flags + "&_pragma=query_only(1)&_pragma=trusted_schema(0)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT metadata FROM steps WHERE length(metadata) BETWEEN 1 AND 1048576 ORDER BY idx")
	if err != nil {
		return nil
	}
	defer rows.Close()
	type record struct {
		row call
		gen int64
	}
	final := map[string]record{}
	for rows.Next() {
		var raw []byte
		if rows.Scan(&raw) != nil {
			return nil
		}
		row, gen, ok := step(raw)
		if !ok {
			continue
		}
		if prior, exists := final[row.ID]; exists {
			row.Began = prior.row.Began
		}
		final[row.ID] = record{row, gen}
	}
	if rows.Err() != nil {
		return nil
	}
	var calls []call
	for _, last := range final {
		row := last.row
		if last.gen < 0 || row.Began.Before(since) || row.At.Before(row.Began) || row.End.Before(row.At) || row.End.After(now) || !accept(row) {
			continue
		}
		var raw []byte
		if tx.QueryRowContext(ctx, "SELECT data FROM gen_metadata WHERE idx = ? AND length(data) <= 33554432", last.gen).Scan(&raw) != nil {
			continue
		}
		if row.Model = servedModel(raw); row.Model != "" {
			calls = append(calls, row)
		}
	}
	return calls
}

func (dirs paths) native(ctx context.Context, selected scope, login string, since, now time.Time, ledger evidence) map[string]call {
	owners := map[string]string{}
	var sources []string
	if selected.CLI {
		sources = dirs.cliDirs()
	}
	for _, dir := range sources {
		folder := filepath.Join(dir, "log")
		logs, _ := os.ReadDir(folder)
		for _, file := range logs {
			if ctx.Err() != nil {
				return nil
			}
			if !file.Type().IsRegular() || !processName().MatchString(file.Name()) {
				continue
			}
			info, err := file.Info()
			if err != nil || info.ModTime().Before(since) {
				continue
			}
			ids, valid := logIDs(filepath.Join(folder, file.Name()), login)
			for _, id := range ids {
				if owner, exists := owners[id]; !valid || exists && owner != dir {
					owners[id] = ""
				} else {
					owners[id] = dir
				}
			}
		}
	}
	desktop := filepath.Join(dirs.home, ".gemini", "antigravity")
	wanted := map[string]bool{}
	for _, owner := range owners {
		wanted[owner] = true
	}
	if selected.Desktop && len(ledger) > 0 {
		sources = append(sources, desktop)
		wanted[desktop] = true
	}
	found := map[string]call{}
	for _, dir := range sources {
		if !wanted[dir] {
			continue
		}
		accept := func(row call) bool {
			owner, exists := owners[row.ID]
			if dir == desktop {
				return (!exists || owner != "") && ledger.accepts(row)
			}
			return owner == dir
		}
		folder := filepath.Join(dir, "conversations")
		files, _ := os.ReadDir(folder)
		for _, file := range files {
			if ctx.Err() != nil {
				return nil
			}
			if !file.Type().IsRegular() || !strings.HasSuffix(file.Name(), ".db") {
				continue
			}
			for _, row := range steps(ctx, filepath.Join(folder, file.Name()), since, now, accept) {
				if prior, ok := found[row.ID]; ok && (prior.Model != row.Model || prior.tokens != row.tokens || !prior.At.Equal(row.At)) {
					row.Model = ""
				}
				found[row.ID] = row
			}
		}
	}
	for id, row := range found {
		if row.Model == "" {
			delete(found, id)
		}
	}
	return found
}
