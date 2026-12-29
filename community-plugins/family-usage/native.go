//go:build windows

package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

const (
	cliLogBufBytes            = 128 << 10
	cliLogOverlap             = 64
	maxGenMetadataRow         = 33554432
	stepsMaxAttempts          = 3
	maxStepDBCacheEntries     = 512
	stepTempDirPrefix         = "agy-steps-"
	stepTempRemoveMaxAttempts = 5
	stepTempDirMaxAge         = 30 * time.Minute
	stepTempCleanupInterval   = 10 * time.Minute
)

// SQLite conversation and CLI log scanning budgets (variables so unit tests
// can exercise limits with small fixtures).
var (
	maxCLILogBytes           int64 = 64 << 20
	maxLogIDEntries                = 100000
	maxCLISessionDirs              = 256
	maxConversationDBFiles         = 512
	maxConversationDBBytes         = int64(256 << 20)
	maxConversationStepsRows       = 50000
	maxGenMetadataTotalBytes       = int64(64 << 20)
	maxConversationDBTimeout       = 10 * time.Second
	newConversationDBContext       = func(ctx context.Context) (context.Context, context.CancelFunc) {
		if maxConversationDBTimeout > 0 {
			return context.WithTimeout(ctx, maxConversationDBTimeout)
		}
		return ctx, func() {}
	}

	errStepDBTooLarge   = errors.New("step database exceeds snapshot size limit")
	errStepDBNotRegular = errors.New("step database path is not a regular file")
	statStepDBFn        = statStepDB
)

func isRegularDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0
}

func pathEqual(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func logIDs(path, login string) ([]string, bool) {
	ids, valid, _ := scanCLILog(path, login)
	return ids, valid
}

// scanCLILog scans a CLI server log and returns:
//   - ids: ResponseIDs observed in complete log lines
//   - valid: true only when the log is regular, complete, within size and entry
//     limits, and every applyAuthResult matches login before any ResponseID
//   - authConflict: true only when an explicit applyAuthResult line contradicts
//     login (foreign account, non-consumer authMethod, non-empty quotaProject,
//     or applyAuthResult hidden inside an overlong line). I/O errors,
//     unterminated EOF lines, file size caps, entry count caps, or missing auth
//     lines keep authConflict=false.
func scanCLILog(path, login string) (ids []string, valid bool, authConflict bool) {
	login = normalize(login)
	if login == "" {
		return nil, false, false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false, false
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, false, false
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, cliLogBufBytes)
	authenticated := false
	valid = true
	var scanned int64
	var overlap [cliLogOverlap]byte
	var bridge [cliLogOverlap * 2]byte
	for {
		line, err := reader.ReadSlice('\n')
		scanned += int64(len(line))
		if scanned > maxCLILogBytes {
			return ids, false, authConflict
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			if bytes.Contains(line, []byte("applyAuthResult:")) {
				valid = false
				authConflict = true
			}
			overlapLen := min(len(line), cliLogOverlap)
			copy(overlap[:overlapLen], line[len(line)-overlapLen:])
			for errors.Is(err, bufio.ErrBufferFull) {
				var chunk []byte
				chunk, err = reader.ReadSlice('\n')
				scanned += int64(len(chunk))
				if scanned > maxCLILogBytes {
					return ids, false, authConflict
				}
				if len(chunk) > 0 {
					headLen := min(len(chunk), cliLogOverlap)
					n := copy(bridge[:], overlap[:overlapLen])
					n += copy(bridge[n:], chunk[:headLen])
					if bytes.Contains(bridge[:n], []byte("applyAuthResult:")) || bytes.Contains(chunk, []byte("applyAuthResult:")) {
						valid = false
						authConflict = true
					}
					if len(chunk) >= cliLogOverlap {
						overlapLen = cliLogOverlap
						copy(overlap[:overlapLen], chunk[len(chunk)-cliLogOverlap:])
					} else {
						tailStart := max(0, n-cliLogOverlap)
						overlapLen = copy(overlap[:], bridge[tailStart:n])
					}
				}
			}
			if errors.Is(err, io.EOF) {
				return ids, false, authConflict
			}
			if err != nil {
				return ids, false, authConflict
			}
			continue
		}
		if errors.Is(err, io.EOF) {
			return ids, valid && authenticated && len(line) == 0, authConflict
		}
		if err != nil {
			return ids, false, authConflict
		}
		line = bytes.TrimRight(line, "\r\n")
		if bytes.Contains(line, []byte("applyAuthResult:")) {
			match := consumer().FindSubmatch(line)
			if match == nil || normalize(string(match[2])) != login {
				valid = false
				authConflict = true
			}
			authenticated = true
		} else if bytes.Contains(line, []byte(" ResponseID: ")) {
			if match := direct().FindSubmatch(line); match != nil {
				if len(ids) >= maxLogIDEntries {
					return ids, false, authConflict
				}
				valid = valid && authenticated
				ids = append(ids, string(match[3]))
			}
		}
	}
}

type desktopSource struct {
	dir  string
	root string
}

func (dirs paths) desktopSources() []desktopSource {
	return []desktopSource{
		{
			dir:  filepath.Join(dirs.home, ".gemini", "antigravity"),
			root: filepath.Join(dirs.roaming, "Antigravity"),
		},
		{
			dir:  filepath.Join(dirs.home, ".gemini", "antigravity-insiders"),
			root: filepath.Join(dirs.roaming, "Antigravity - Insiders"),
		},
	}
}

func slotLatestMod(dir string) time.Time {
	var latest time.Time
	for _, p := range []string{dir, filepath.Join(dir, "log"), filepath.Join(dir, "conversations")} {
		info, err := os.Lstat(p)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if info.ModTime().After(latest) {
			latest = info.ModTime()
		}
	}
	return latest
}

func (dirs paths) cliDirs() []string {
	all, _ := dirs.cliDirsWithDiag()
	return all
}

func (dirs paths) cliDirsWithDiag() ([]string, int) {
	var all []string
	addBase := func(dir string) {
		clean := filepath.Clean(dir)
		if !slices.ContainsFunc(all, func(other string) bool { return pathEqual(clean, other) }) {
			all = append(all, clean)
		}
	}
	var candidates []string
	addCandidate := func(slot string) {
		clean := filepath.Clean(slot)
		if slices.ContainsFunc(all, func(other string) bool { return pathEqual(clean, other) }) ||
			slices.ContainsFunc(candidates, func(other string) bool { return pathEqual(clean, other) }) {
			return
		}
		candidates = append(candidates, clean)
	}

	gemini := filepath.Join(dirs.home, ".gemini")
	if isRegularDir(gemini) {
		for _, name := range []string{"antigravity-cli", "antigravity-acp"} {
			p := filepath.Join(gemini, name)
			if isRegularDir(p) {
				addBase(p)
			}
		}
		if sessionsRoot := filepath.Join(gemini, "sessions"); isRegularDir(sessionsRoot) {
			entries, _ := os.ReadDir(sessionsRoot)
			for _, entry := range entries {
				slot := filepath.Join(sessionsRoot, entry.Name())
				if !isRegularDir(slot) || !isRegularDir(filepath.Join(slot, "brain")) {
					continue
				}
				addCandidate(slot)
			}
		}
	}

	var orcaBases []string
	for _, raw := range []string{
		filepath.Join(dirs.roaming, "orca"),
		filepath.Join(dirs.roaming, "Orca"),
		filepath.Join(dirs.roaming, "orca-dev"),
		filepath.Join(dirs.home, ".orca"),
		filepath.Join(dirs.home, ".orca-dev"),
		os.Getenv("ORCA_USER_DATA"),
		os.Getenv("ORCA_USER_DATA_PATH"),
		os.Getenv("ORCA_DEV_USER_DATA_PATH"),
	} {
		if !localPath(raw) {
			continue
		}
		base := filepath.Clean(raw)
		if !slices.ContainsFunc(orcaBases, func(other string) bool { return pathEqual(base, other) }) {
			orcaBases = append(orcaBases, base)
		}
	}
	for _, base := range orcaBases {
		if !isRegularDir(base) {
			continue
		}
		for _, parent := range []string{"antigravity-agy-chat", "antigravity-chat"} {
			parentDir := filepath.Join(base, parent)
			if !isRegularDir(parentDir) {
				continue
			}
			acpDir := filepath.Join(parentDir, "antigravity-acp")
			if isRegularDir(acpDir) {
				addBase(acpDir)
			}
		}
		if sessionsRoot := filepath.Join(base, "agy-sessions"); isRegularDir(sessionsRoot) {
			entries, _ := os.ReadDir(sessionsRoot)
			for _, entry := range entries {
				slot := filepath.Join(sessionsRoot, entry.Name())
				if !isRegularDir(slot) {
					continue
				}
				addCandidate(slot)
			}
		}
		if profilesRoot := filepath.Join(base, "antigravity-profiles"); isRegularDir(profilesRoot) {
			entries, _ := os.ReadDir(profilesRoot)
			for _, entry := range entries {
				profileDir := filepath.Join(profilesRoot, entry.Name())
				if !isRegularDir(profileDir) {
					continue
				}
				cliDir := filepath.Join(profileDir, "antigravity-cli")
				if isRegularDir(cliDir) {
					addCandidate(cliDir)
				}
			}
		}
	}

	var t3Bases []string
	for _, raw := range []string{os.Getenv("T3CODE_HOME"), filepath.Join(dirs.home, ".t3")} {
		if !localPath(raw) {
			continue
		}
		base := filepath.Clean(raw)
		if !slices.ContainsFunc(t3Bases, func(other string) bool { return pathEqual(base, other) }) {
			t3Bases = append(t3Bases, base)
		}
	}
	for _, t3Base := range t3Bases {
		if !isRegularDir(t3Base) {
			continue
		}
		for _, sub := range []string{"userdata", "dev"} {
			subDir := filepath.Join(t3Base, sub)
			if !isRegularDir(subDir) {
				continue
			}
			provDir := filepath.Join(subDir, "providers")
			if !isRegularDir(provDir) {
				continue
			}
			agyDir := filepath.Join(provDir, "antigravity")
			if !isRegularDir(agyDir) {
				continue
			}
			entries, _ := os.ReadDir(agyDir)
			for _, entry := range entries {
				acctDir := filepath.Join(agyDir, entry.Name())
				if !isRegularDir(acctDir) {
					continue
				}
				acpDir := filepath.Join(acctDir, "antigravity-acp")
				if isRegularDir(acpDir) {
					addCandidate(acpDir)
				}
			}
		}
	}

	type timedSlot struct {
		path string
		mod  time.Time
	}
	timed := make([]timedSlot, 0, len(candidates))
	for _, slot := range candidates {
		timed = append(timed, timedSlot{path: slot, mod: slotLatestMod(slot)})
	}
	slices.SortFunc(timed, func(a, b timedSlot) int {
		if !a.mod.Equal(b.mod) {
			if a.mod.After(b.mod) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.path, b.path)
	})

	limit := maxCLISessionDirs
	if limit < 0 {
		limit = 0
	}
	truncated := 0
	if len(all) > limit {
		truncated += len(all) - limit
		all = all[:limit]
	}
	for _, item := range timed {
		if len(all) >= limit {
			truncated++
			continue
		}
		all = append(all, item.path)
	}
	return all, truncated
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

type stepFileFingerprint struct {
	exists bool
	size   int64
	mod    int64
}

type stepDBFingerprint struct {
	db  stepFileFingerprint
	wal stepFileFingerprint
	shm stepFileFingerprint
}

type cachedStepRecord struct {
	row         call
	model       string
	missingMeta bool
}

type stepReadDiag struct {
	missingMeta          int
	stepsTruncated       bool
	genBudgetTruncated   bool
	snapshotInconsistent bool
}

type nativeDiag struct {
	stepsTruncated       int
	genBudgetTruncated   int
	snapshotInconsistent int
	missingMeta          int
	cliDirLimit          int
	dbLimit              int
	dbTimeout            int
	dbReadError          int
}

type stepDBCacheEntry struct {
	fp                 stepDBFingerprint
	records            []cachedStepRecord
	stepsTruncated     bool
	genBudgetTruncated bool
	lastUsed           time.Time
}

type stepDBCache struct {
	mu      sync.Mutex
	entries map[string]stepDBCacheEntry
}

var (
	globalStepDBCache   stepDBCache
	stepSnapshotCopies  atomic.Int64
	stepTempCleanupMu   sync.Mutex
	lastStepTempCleanup time.Time
)

func stepCacheKey(path string) string {
	clean := filepath.Clean(path)
	if runtime.GOOS == "windows" {
		return strings.ToLower(clean)
	}
	return clean
}

func (c *stepDBCache) get(key string, fp stepDBFingerprint) ([]cachedStepRecord, stepReadDiag, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		return nil, stepReadDiag{}, false
	}
	entry, ok := c.entries[key]
	if !ok || entry.fp != fp {
		return nil, stepReadDiag{}, false
	}
	entry.lastUsed = time.Now()
	c.entries[key] = entry
	return entry.records, stepReadDiag{
		stepsTruncated:     entry.stepsTruncated,
		genBudgetTruncated: entry.genBudgetTruncated,
	}, true
}

func (c *stepDBCache) put(key string, fp stepDBFingerprint, records []cachedStepRecord, diag stepReadDiag) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]stepDBCacheEntry)
	}
	now := time.Now()
	c.entries[key] = stepDBCacheEntry{
		fp:                 fp,
		records:            records,
		stepsTruncated:     diag.stepsTruncated,
		genBudgetTruncated: diag.genBudgetTruncated,
		lastUsed:           now,
	}
	if len(c.entries) <= maxStepDBCacheEntries {
		return
	}
	var oldestKey string
	var oldestAt time.Time
	for k, v := range c.entries {
		if k == key {
			continue
		}
		if oldestKey == "" || v.lastUsed.Before(oldestAt) {
			oldestKey = k
			oldestAt = v.lastUsed
		}
	}
	if oldestKey != "" {
		delete(c.entries, oldestKey)
	}
}

func (c *stepDBCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = nil
}

func statStepDB(path string) (stepDBFingerprint, time.Time, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return stepDBFingerprint{}, time.Time{}, err
	}
	if !info.Mode().IsRegular() {
		return stepDBFingerprint{}, time.Time{}, errStepDBNotRegular
	}
	fp := stepDBFingerprint{
		db: stepFileFingerprint{
			exists: true,
			size:   info.Size(),
			mod:    info.ModTime().UnixNano(),
		},
	}
	latestMod := info.ModTime()
	for _, side := range []struct {
		suffix string
		target *stepFileFingerprint
	}{
		{suffix: "-wal", target: &fp.wal},
		{suffix: "-shm", target: &fp.shm},
	} {
		sidecar, sideErr := os.Lstat(path + side.suffix)
		if sideErr != nil {
			if errors.Is(sideErr, os.ErrNotExist) {
				continue
			}
			return stepDBFingerprint{}, time.Time{}, sideErr
		}
		if !sidecar.Mode().IsRegular() {
			return stepDBFingerprint{}, time.Time{}, errStepDBNotRegular
		}
		*side.target = stepFileFingerprint{
			exists: true,
			size:   sidecar.Size(),
			mod:    sidecar.ModTime().UnixNano(),
		}
		if sidecar.ModTime().After(latestMod) {
			latestMod = sidecar.ModTime()
		}
	}
	return fp, latestMod, nil
}

func removeDirWithRetry(dir string, removeFn func(string) error, sleepFn func(time.Duration), maxAttempts int) error {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	var lastErr error
	backoff := 20 * time.Millisecond
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 && sleepFn != nil {
			sleepFn(backoff)
			backoff *= 2
		}
		err := removeFn(dir)
		if err == nil || errors.Is(err, os.ErrNotExist) {
			return nil
		}
		lastErr = err
	}
	return lastErr
}

func removeStepTempDir(dir string) error {
	return removeDirWithRetry(dir, os.RemoveAll, time.Sleep, stepTempRemoveMaxAttempts)
}

func cleanupStaleStepTempDirs(baseDir string, now time.Time, maxAge time.Duration) int {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, stepTempDirPrefix) {
			continue
		}
		fullPath := filepath.Join(baseDir, name)
		info, statErr := os.Lstat(fullPath)
		if statErr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if now.Sub(info.ModTime()) < maxAge {
			continue
		}
		if removeStepTempDir(fullPath) == nil {
			removed++
		}
	}
	return removed
}

func maybeCleanupStaleStepTempDirs(now time.Time) {
	stepTempCleanupMu.Lock()
	if !lastStepTempCleanup.IsZero() && now.Sub(lastStepTempCleanup) < stepTempCleanupInterval {
		stepTempCleanupMu.Unlock()
		return
	}
	lastStepTempCleanup = now
	stepTempCleanupMu.Unlock()
	cleanupStaleStepTempDirs(os.TempDir(), now, stepTempDirMaxAge)
}

func copyStepFile(src, dst string, remaining *int64, optional bool) (retryable bool, err error) {
	info, err := os.Lstat(src)
	if err != nil {
		if optional && errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return !errors.Is(err, os.ErrNotExist), err
	}
	if !info.Mode().IsRegular() {
		return false, errStepDBNotRegular
	}
	if info.Size() > *remaining {
		return false, errStepDBTooLarge
	}
	in, err := os.Open(src)
	if err != nil {
		if optional && errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return true, err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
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
		return false, errStepDBTooLarge
	}
	*remaining -= n
	return false, nil
}

func readStepRecordsOnce(ctx context.Context, path string) ([]cachedStepRecord, stepDBFingerprint, stepReadDiag, bool, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, stepDBFingerprint{}, stepReadDiag{}, false, false, err
	}
	maybeCleanupStaleStepTempDirs(time.Now())

	beforeFP, _, err := statStepDBFn(path)
	if err != nil {
		retryable := !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errStepDBNotRegular)
		return nil, stepDBFingerprint{}, stepReadDiag{}, false, retryable, err
	}
	if beforeFP.db.size > maxConversationDBBytes {
		return nil, stepDBFingerprint{}, stepReadDiag{}, false, false, errStepDBTooLarge
	}

	tmpDir, err := os.MkdirTemp("", stepTempDirPrefix)
	if err != nil {
		return nil, stepDBFingerprint{}, stepReadDiag{}, false, false, err
	}
	defer func() {
		_ = removeStepTempDir(tmpDir)
	}()

	stepSnapshotCopies.Add(1)
	remaining := maxConversationDBBytes
	snapDB := filepath.Join(tmpDir, "conv.db")
	if retryable, err := copyStepFile(path, snapDB, &remaining, false); err != nil {
		return nil, stepDBFingerprint{}, stepReadDiag{}, false, retryable, err
	}
	// Skip copying the WAL-index sidecar ("-shm"): on Windows, SQLite holds
	// mandatory byte-range locks (ERROR_LOCK_VIOLATION) on -shm during active
	// writes, while opening the isolated .db + -wal snapshot automatically
	// rebuilds a fresh -shm index inside tmpDir.
	if err := ctx.Err(); err != nil {
		return nil, stepDBFingerprint{}, stepReadDiag{}, false, false, err
	}
	if retryable, err := copyStepFile(path+"-wal", snapDB+"-wal", &remaining, true); err != nil {
		return nil, stepDBFingerprint{}, stepReadDiag{}, false, retryable, err
	}
	if err := ctx.Err(); err != nil {
		return nil, stepDBFingerprint{}, stepReadDiag{}, false, false, err
	}

	afterFP, _, afterErr := statStepDBFn(path)
	consistent := afterErr == nil && afterFP == beforeFP

	dbCtx, cancel := newConversationDBContext(ctx)
	defer cancel()
	if err := dbCtx.Err(); err != nil {
		return nil, stepDBFingerprint{}, stepReadDiag{}, false, false, err
	}

	dsn := url.URL{
		Scheme:   "file",
		Path:     "/" + strings.TrimPrefix(filepath.ToSlash(snapDB), "/"),
		RawQuery: "mode=rw&_pragma=busy_timeout(5000)&_pragma=trusted_schema(0)&_pragma=query_only(1)",
	}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, stepDBFingerprint{}, stepReadDiag{}, false, true, err
	}
	defer db.Close()

	tx, err := db.BeginTx(dbCtx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, stepDBFingerprint{}, stepReadDiag{}, false, dbCtx.Err() == nil, err
	}
	defer tx.Rollback()

	var diag stepReadDiag
	rowLimit := maxConversationStepsRows
	if rowLimit <= 0 {
		diag.stepsTruncated = true
		return nil, afterFP, diag, consistent, false, nil
	}
	// Query newest rows first (DESC) with rowLimit+1 so we preserve the latest
	// calls and detect truncation explicitly when the table exceeds rowLimit.
	rows, err := tx.QueryContext(dbCtx, "SELECT metadata FROM steps WHERE length(metadata) BETWEEN 1 AND 1048576 ORDER BY idx DESC LIMIT ?", rowLimit+1)
	if err != nil {
		return nil, stepDBFingerprint{}, stepReadDiag{}, false, dbCtx.Err() == nil, err
	}
	defer rows.Close()

	type record struct {
		row call
		gen int64
	}
	final := map[string]record{}
	scannedRows := 0
	for rows.Next() {
		if dbCtx.Err() != nil {
			return nil, stepDBFingerprint{}, stepReadDiag{}, false, false, dbCtx.Err()
		}
		if scannedRows >= rowLimit {
			diag.stepsTruncated = true
			break
		}
		scannedRows++
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, stepDBFingerprint{}, stepReadDiag{}, false, dbCtx.Err() == nil, err
		}
		row, gen, ok := step(raw)
		if !ok {
			continue
		}
		// Because we iterate newest-to-oldest, the first seen row for a given
		// response ID holds the final tokens/End/gen, while earlier rows only
		// move Began backwards to the earliest step timestamp.
		if prior, exists := final[row.ID]; exists {
			if row.Began.Before(prior.row.Began) {
				prior.row.Began = row.Began
				final[row.ID] = prior
			}
			continue
		}
		final[row.ID] = record{row, gen}
	}
	if err := rows.Err(); err != nil {
		return nil, stepDBFingerprint{}, stepReadDiag{}, false, dbCtx.Err() == nil, err
	}
	if dbCtx.Err() != nil {
		return nil, stepDBFingerprint{}, stepReadDiag{}, false, false, dbCtx.Err()
	}

	ordered := make([]record, 0, len(final))
	for _, last := range final {
		ordered = append(ordered, last)
	}
	// Process newest generations first so hitting the gen_metadata byte budget
	// retains the most recent calls rather than dropping them.
	slices.SortFunc(ordered, func(a, b record) int {
		if c := cmp.Compare(b.gen, a.gen); c != 0 {
			return c
		}
		if !a.row.At.Equal(b.row.At) {
			if b.row.At.Before(a.row.At) {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.row.ID, a.row.ID)
	})

	records := make([]cachedStepRecord, 0, len(ordered))
	var genBytes int64
	for _, last := range ordered {
		if dbCtx.Err() != nil {
			return nil, stepDBFingerprint{}, stepReadDiag{}, false, false, dbCtx.Err()
		}
		row := last.row
		if last.gen < 0 || row.At.Before(row.Began) || row.End.Before(row.At) {
			continue
		}
		remaining := maxGenMetadataTotalBytes - genBytes
		if remaining <= 0 {
			diag.genBudgetTruncated = true
			break
		}
		rowCap := min(int64(maxGenMetadataRow), remaining)
		var raw []byte
		if err := tx.QueryRowContext(dbCtx, "SELECT data FROM gen_metadata WHERE idx = ? AND length(data) <= ?", last.gen, rowCap).Scan(&raw); err != nil {
			if dbCtx.Err() != nil {
				return nil, stepDBFingerprint{}, stepReadDiag{}, false, false, dbCtx.Err()
			}
			if rowCap < int64(maxGenMetadataRow) {
				diag.genBudgetTruncated = true
			} else {
				records = append(records, cachedStepRecord{row: row, missingMeta: true})
			}
			continue
		}
		genBytes += int64(len(raw))
		if genBytes > maxGenMetadataTotalBytes {
			diag.genBudgetTruncated = true
			break
		}
		records = append(records, cachedStepRecord{
			row:   row,
			model: servedModel(raw),
		})
	}
	if err := dbCtx.Err(); err != nil {
		return nil, stepDBFingerprint{}, stepReadDiag{}, false, false, err
	}
	return records, afterFP, diag, consistent, false, nil
}

func filterStepRecords(records []cachedStepRecord, since, now time.Time, accept func(call) bool) ([]call, int) {
	var calls []call
	var missingMeta int
	for _, rec := range records {
		row := rec.row
		if row.Began.Before(since) || row.At.Before(row.Began) || row.End.Before(row.At) || row.End.After(now) || !accept(row) {
			continue
		}
		if rec.missingMeta {
			missingMeta++
			continue
		}
		if rec.model != "" {
			row.Model = rec.model
			calls = append(calls, row)
		}
	}
	return calls, missingMeta
}

func steps(ctx context.Context, path string, since, now time.Time, accept func(call) bool) ([]call, int, error) {
	calls, diag, err := stepsWithDiag(ctx, path, since, now, accept)
	return calls, diag.missingMeta, err
}

func stepsWithDiag(ctx context.Context, path string, since, now time.Time, accept func(call) bool) ([]call, stepReadDiag, error) {
	if err := ctx.Err(); err != nil {
		return nil, stepReadDiag{}, err
	}
	fp, latestMod, err := statStepDBFn(path)
	if err != nil {
		return nil, stepReadDiag{}, err
	}
	if latestMod.Before(since) {
		return nil, stepReadDiag{}, nil
	}

	type acceptKey struct {
		id         string
		began, end int64
	}
	acceptMemo := make(map[acceptKey]bool)
	checkAccept := func(row call) bool {
		key := acceptKey{id: row.ID, began: row.Began.UnixNano(), end: row.End.UnixNano()}
		if ok, seen := acceptMemo[key]; seen {
			return ok
		}
		ok := accept(row)
		acceptMemo[key] = ok
		return ok
	}

	cacheKey := stepCacheKey(path)
	if cached, cachedDiag, ok := globalStepDBCache.get(cacheKey, fp); ok {
		calls, missingMeta := filterStepRecords(cached, since, now, checkAccept)
		if missingMeta == 0 {
			cachedDiag.missingMeta = 0
			return calls, cachedDiag, nil
		}
	}

	var lastErr error
	backoff := 50 * time.Millisecond
	for attempt := 0; attempt < stepsMaxAttempts; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, stepReadDiag{}, ctx.Err()
			case <-timer.C:
			}
			backoff *= 3
		}
		records, snapFP, diag, consistent, retryable, err := readStepRecordsOnce(ctx, path)
		if err != nil {
			lastErr = err
			if !retryable || ctx.Err() != nil {
				return nil, stepReadDiag{}, lastErr
			}
			continue
		}
		if !consistent && attempt < stepsMaxAttempts-1 && ctx.Err() == nil {
			continue
		}
		if !consistent {
			diag.snapshotInconsistent = true
		}
		calls, missingMeta := filterStepRecords(records, since, now, checkAccept)
		diag.missingMeta = missingMeta
		if missingMeta > 0 && attempt < stepsMaxAttempts-1 && ctx.Err() == nil {
			continue
		}
		if consistent && missingMeta == 0 {
			globalStepDBCache.put(cacheKey, snapFP, records, diag)
		}
		return calls, diag, nil
	}
	return nil, stepReadDiag{}, lastErr
}

func (dirs paths) native(ctx context.Context, selected scope, login string, since, now time.Time, ledger evidence) map[string]call {
	found, _ := dirs.nativeWithDiag(ctx, selected, login, since, now, ledger)
	return found
}

func (dirs paths) nativeWithDiag(ctx context.Context, selected scope, login string, since, now time.Time, ledger evidence) (map[string]call, nativeDiag) {
	var diag nativeDiag
	owners := map[string]string{}
	rejectedIDs := map[string]bool{}
	var sources []string
	if selected.CLI {
		sources, diag.cliDirLimit = dirs.cliDirsWithDiag()
	}
	for _, dir := range sources {
		if !isRegularDir(dir) {
			continue
		}
		folder := filepath.Join(dir, "log")
		if !isRegularDir(folder) {
			continue
		}
		logs, _ := os.ReadDir(folder)
		for _, file := range logs {
			if ctx.Err() != nil {
				return nil, diag
			}
			if !file.Type().IsRegular() || !processName().MatchString(file.Name()) {
				continue
			}
			info, err := file.Info()
			if err != nil || info.ModTime().Before(since) {
				continue
			}
			ids, valid, authConflict := scanCLILog(filepath.Join(folder, file.Name()), login)
			for _, id := range ids {
				if authConflict {
					owners[id] = ""
					if id != "" {
						rejectedIDs[id] = true
					}
					continue
				}
				if !valid {
					owners[id] = ""
					continue
				}
				if owner, exists := owners[id]; exists && owner != dir {
					owners[id] = ""
					if owner != "" && id != "" {
						rejectedIDs[id] = true
					}
				} else {
					owners[id] = dir
				}
			}
		}
	}
	wanted := map[string]bool{}
	for _, owner := range owners {
		if owner != "" {
			wanted[owner] = true
		}
	}
	desktopDirs := map[string]bool{}
	if selected.Desktop && len(ledger) > 0 {
		for _, src := range dirs.desktopSources() {
			clean := filepath.Clean(src.dir)
			if !isRegularDir(clean) {
				continue
			}
			if !slices.ContainsFunc(sources, func(other string) bool { return pathEqual(clean, other) }) {
				sources = append(sources, clean)
			}
			desktopDirs[clean] = true
			wanted[clean] = true
		}
	}

	type dbCandidate struct {
		dir       string
		isDesktop bool
		path      string
		mod       time.Time
	}
	var dbCandidates []dbCandidate
	for _, dir := range sources {
		if !wanted[dir] || !isRegularDir(dir) {
			continue
		}
		folder := filepath.Join(dir, "conversations")
		if !isRegularDir(folder) {
			continue
		}
		files, _ := os.ReadDir(folder)
		isDesktop := desktopDirs[dir]
		for _, file := range files {
			if ctx.Err() != nil {
				return nil, diag
			}
			if !file.Type().IsRegular() || !strings.HasSuffix(file.Name(), ".db") {
				continue
			}
			dbPath := filepath.Join(folder, file.Name())
			_, latestMod, err := statStepDBFn(dbPath)
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errStepDBNotRegular) {
					diag.dbReadError++
				}
				continue
			}
			if latestMod.Before(since) {
				continue
			}
			dbCandidates = append(dbCandidates, dbCandidate{
				dir:       dir,
				isDesktop: isDesktop,
				path:      dbPath,
				mod:       latestMod,
			})
		}
	}

	slices.SortFunc(dbCandidates, func(a, b dbCandidate) int {
		if !a.mod.Equal(b.mod) {
			if a.mod.After(b.mod) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.path, b.path)
	})
	dbLimit := maxConversationDBFiles
	if dbLimit < 0 {
		dbLimit = 0
	}
	if len(dbCandidates) > dbLimit {
		diag.dbLimit += len(dbCandidates) - dbLimit
		dbCandidates = dbCandidates[:dbLimit]
	}

	found := map[string]call{}
	for _, cand := range dbCandidates {
		if ctx.Err() != nil {
			return nil, diag
		}
		dir := cand.dir
		isDesktop := cand.isDesktop
		accept := func(row call) bool {
			if rejectedIDs[row.ID] {
				return false
			}
			owner, exists := owners[row.ID]
			if isDesktop {
				return (!exists || owner != "") && ledger.accepts(row)
			}
			return owner == dir
		}
		rows, readDiag, err := stepsWithDiag(ctx, cand.path, since, now, accept)
		if err != nil {
			if ctx.Err() != nil {
				return nil, diag
			}
			if errors.Is(err, context.DeadlineExceeded) {
				diag.dbTimeout++
			} else if !errors.Is(err, errStepDBNotRegular) {
				diag.dbReadError++
			}
			continue
		}
		diag.missingMeta += readDiag.missingMeta
		if readDiag.stepsTruncated {
			diag.stepsTruncated++
		}
		if readDiag.genBudgetTruncated {
			diag.genBudgetTruncated++
		}
		if readDiag.snapshotInconsistent {
			diag.snapshotInconsistent++
		}
		for _, row := range rows {
			if prior, ok := found[row.ID]; ok && (prior.Model != row.Model || prior.tokens != row.tokens || !prior.At.Equal(row.At)) {
				row.Model = ""
				if row.ID != "" {
					rejectedIDs[row.ID] = true
				}
			}
			found[row.ID] = row
		}
	}
	for id, row := range found {
		if row.Model == "" || rejectedIDs[id] {
			delete(found, id)
		}
	}
	return found, diag
}
