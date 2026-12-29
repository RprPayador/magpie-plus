package provider

// agy's ACP server (`agy acp`), which an editor drives in place of agy's
// terminal: Orca keeps one running per chat between messages (`agy.exe
// acp --dangerously-skip-permissions`) and stops it itself only after 30
// idle minutes (nativeChatIdleStopMinutes), so a switch waiting for agy
// to quit waited for good (Yanzhongixuy on X, #8429). Like agy itself,
// a running ACP server keeps the account it read at its first session
// and renews that account's token into agy's sign-in, writing it back
// over a switch: agy 1.5.21 did so against a stand-in for Google, and a
// new one started on the switched sign-in loaded the old conversation
// (session/load) on the new account. So one that is idle is ended for a
// switch, and the editor starts it again for the next message:
//
//   - idle is no conversation written to for agyQuietBeforeQuit, as for
//     the Antigravity app: a turn keeps a conversation's -wal written to,
//     and an idle ACP server keeps none;
//   - only an ACP server on the user's own folder, whose conversations
//     are the ones looked at: one with --gemini-dir or --app-data-dir
//     (T3 Code's) is not, and nor is one without its log in
//     ~/.gemini/antigravity-cli/log (acp-server-<time>-<pid>.log, named
//     by its pid), as with GEMINI_HOME set elsewhere;
//   - only when nothing else of agy's runs but the app: an agy in a
//     terminal and the agy-cli plugin's still hold the switch back.
//
// The command line's switch still refuses (SwitchLogin): it says what to
// quit, and ends nothing.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yetone/magpie/internal/appdir"
	"github.com/yetone/magpie/internal/lazyre"
	"github.com/yetone/magpie/internal/proc"
)

// agyAcpEnd ends an ACP server (its children with it on Windows), and
// agyAcpGone is how long its end is waited for; a test stands in.
var (
	agyAcpEnd  = proc.End
	agyAcpGone = 10 * time.Second
)

// agyAcpEnded is when agyEndIdleAcp last ended one (Unix nanoseconds):
// a switch it is ended for and still refused (an editor that started it
// again at once) waits for the next full look, so agy's usage isn't read
// again every agyWaitEvery (agyAcpOnlyHolds).
var agyAcpEnded atomic.Int64

// agyAcpOnlyHolds says magpie's own switch waiting on r can be tried
// before the next full look: r is idle ACP servers alone, the app not
// running, and none was ended for a switch within loginSwitchEvery.
func agyAcpOnlyHolds(r AgyRunning) bool {
	return !r.App && time.Since(time.Unix(0, agyAcpEnded.Load())) >= loginSwitchEvery && agyAcpIdle(r)
}

// agyOrcaSlotRe matches Orca's 32-hex-digit chat slot directory names.
var agyOrcaSlotRe = lazyre.New(`^[0-9a-f]{32}$`)

// splitAgyArgs tokenizes a process command line tail, honoring single and
// double quotes (including flag="value with spaces") without stripping
// Windows path backslashes.
func splitAgyArgs(rest string) []string {
	var out []string
	var cur strings.Builder
	inQuote := byte(0)
	hasToken := false
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if inQuote != 0 {
			if c == inQuote {
				inQuote = 0
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		switch c {
		case '"', '\'':
			inQuote = c
			hasToken = true
		case ' ', '\t', '\r', '\n':
			if hasToken {
				out = append(out, cur.String())
				cur.Reset()
				hasToken = false
			}
		default:
			cur.WriteByte(c)
			hasToken = true
		}
	}
	if hasToken {
		out = append(out, cur.String())
	}
	return out
}

func agyToSlash(goos, p string) string {
	if goos == "windows" {
		return strings.ReplaceAll(p, `\`, "/")
	}
	return p
}

func agyIsAbsPath(goos, p string) bool {
	if goos == "windows" {
		s := agyToSlash(goos, p)
		if strings.HasPrefix(s, "//") {
			return true
		}
		return len(s) >= 3 && ((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')) && s[1] == ':' && s[2] == '/'
	}
	return strings.HasPrefix(p, "/")
}

func agyCleanPath(goos, p string) string {
	if goos == "windows" {
		s := agyToSlash(goos, p)
		unc := strings.HasPrefix(s, "//")
		c := path.Clean(s)
		if unc && !strings.HasPrefix(c, "//") {
			c = "/" + c
		}
		return strings.ReplaceAll(c, "/", `\`)
	}
	return path.Clean(p)
}

func agyJoinPath(goos string, elems ...string) string {
	if goos == "windows" {
		parts := make([]string, 0, len(elems))
		for _, e := range elems {
			if e != "" {
				parts = append(parts, agyToSlash(goos, e))
			}
		}
		return agyCleanPath(goos, strings.Join(parts, "/"))
	}
	return path.Join(elems...)
}

func agyDirPath(goos, p string) string {
	if goos == "windows" {
		s := agyToSlash(goos, p)
		unc := strings.HasPrefix(s, "//")
		d := path.Dir(s)
		if unc && !strings.HasPrefix(d, "//") {
			d = "/" + d
		}
		return strings.ReplaceAll(d, "/", `\`)
	}
	return path.Dir(p)
}

func agyBasePath(goos, p string) string {
	if goos == "windows" {
		return path.Base(agyToSlash(goos, p))
	}
	return path.Base(p)
}

// agyResolvePath resolves symlinks on the longest existing prefix of p
// so symlinked homes (e.g. /var -> /private/var on macOS) compare equal
// even when leaf directories do not exist yet.
func agyResolvePath(p string) string {
	clean := filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(r)
	}
	var tail []string
	cur := clean
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				r = filepath.Join(r, tail[i])
			}
			return filepath.Clean(r)
		}
	}
}

func agySamePath(goos, a, b string) bool {
	if goos == runtime.GOOS {
		a = agyResolvePath(a)
		b = agyResolvePath(b)
	}
	if goos == "windows" {
		return strings.EqualFold(agyToSlash(goos, agyCleanPath(goos, a)), agyToSlash(goos, agyCleanPath(goos, b)))
	}
	return agyCleanPath(goos, a) == agyCleanPath(goos, b)
}

// agyOrcaSlotRootsOn returns the trusted Orca host Google slot roots for goos:
// <orcaDir>/agy-sessions for each appdir.OrcaDirsOn entry, plus
// <home>/.gemini/sessions on Windows for cross-drive fallback.
func agyOrcaSlotRootsOn(goos, home, appData, xdgConfig string) []string {
	var out []string
	add := func(p string) {
		p = agyCleanPath(goos, p)
		if p == "" || p == "." {
			return
		}
		for _, prev := range out {
			if agySamePath(goos, prev, p) {
				return
			}
		}
		out = append(out, p)
	}
	for _, d := range appdir.OrcaDirsOn(goos, home, appData, xdgConfig) {
		if goos != "windows" {
			// appdir.OrcaDirsOn joins with host filepath.Join, which emits '\'
			// on Windows hosts even when targeting darwin/linux.
			d = strings.ReplaceAll(d, `\`, "/")
		}
		add(agyJoinPath(goos, d, "agy-sessions"))
	}
	if goos == "windows" && home != "" {
		add(agyJoinPath(goos, home, ".gemini", "sessions"))
	}
	return out
}

func agyOrcaSlotRoots(home string) []string {
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return nil
		}
	}
	return agyOrcaSlotRootsOn(runtime.GOOS, home, appdir.Getenv("APPDATA"), appdir.Getenv("XDG_CONFIG_HOME"))
}

// agyAcpTarget resolves the data directory of a host-account agy ACP server
// command line. Classic `agy acp` without directory flags maps to
// ~/.gemini/antigravity-cli; parameterized `agy acp` must strictly match a
// trusted Orca host Google account slot (fail-closed for T3 Code isolated
// profiles, Orca non-Google homes, and naming/discovery temp homes).
func agyAcpTarget(args string) (dataDir string, ok bool) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", false
	}
	return agyAcpTargetOn(args, runtime.GOOS, home, appdir.Getenv("APPDATA"), appdir.Getenv("XDG_CONFIG_HOME"))
}

func agyAcpTargetOn(args, goos, home, appData, xdgConfig string) (dataDir string, ok bool) {
	if home == "" || agyProcKind(args) != "agy" {
		return "", false
	}
	_, _, rest := agyCommand(args)
	tokens := splitAgyArgs(rest)
	sub := ""
	var geminiDir, appDataDir string
	var hasGeminiDir, hasAppDataDir bool
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if strings.HasPrefix(tok, "-") {
			flagPart := strings.TrimPrefix(tok, "-")
			if strings.HasPrefix(tok, "--") {
				flagPart = strings.TrimPrefix(tok, "--")
			}
			name, val, hasEq := strings.Cut(flagPart, "=")
			norm := strings.ReplaceAll(name, "_", "-")
			if norm == "gemini-dir" || norm == "app-data-dir" {
				if !hasEq {
					if i+1 >= len(tokens) {
						return "", false
					}
					i++
					val = tokens[i]
				}
				if norm == "gemini-dir" {
					hasGeminiDir = true
					geminiDir = val
				} else {
					hasAppDataDir = true
					appDataDir = val
				}
			}
			continue
		}
		if sub == "" {
			sub = tok
		}
	}
	if sub != "acp" {
		return "", false
	}
	if !hasGeminiDir && !hasAppDataDir {
		return agyJoinPath(goos, home, ".gemini", "antigravity-cli"), true
	}
	if !hasGeminiDir || !hasAppDataDir || geminiDir == "" || appDataDir == "" {
		return "", false
	}
	wantGemini := agyJoinPath(goos, home, ".gemini")
	if !agySamePath(goos, geminiDir, wantGemini) {
		return "", false
	}
	var target string
	if agyIsAbsPath(goos, appDataDir) {
		target = agyCleanPath(goos, appDataDir)
	} else {
		target = agyJoinPath(goos, geminiDir, appDataDir)
	}
	if !agyOrcaSlotRe.MatchString(agyBasePath(goos, target)) {
		return "", false
	}
	parent := agyDirPath(goos, target)
	for _, root := range agyOrcaSlotRootsOn(goos, home, appData, xdgConfig) {
		if agySamePath(goos, parent, root) {
			return target, true
		}
	}
	return "", false
}

func agyAcpDataDirs(r AgyRunning) []string {
	if len(r.AcpDirs) == 0 {
		return nil
	}
	var dirs []string
	for _, pid := range r.Acp {
		if d := r.AcpDirs[pid]; d != "" && !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// agyAcpIdle says r is ACP servers of agy's own alone, beside the app at
// most, each with its log in its bound data folder, and no conversation
// written to within agyQuietBeforeQuit: ending them cuts no turn short.
func agyAcpIdle(r AgyRunning) bool {
	if len(r.Plugin) > 0 || len(r.PIDs) == 0 || len(r.Acp) != len(r.PIDs) {
		return false
	}
	extraDirs := agyAcpDataDirs(r)
	// a turn that ended in a quota refusal wrote its conversation just
	// now, and is over (agyAcpRefused); the app's own turns are another's
	if agyTurnWithinDirs(agyQuietBeforeQuit, extraDirs) != "" && (r.App || !agyAcpRefused(r.Acp, r.AcpDirs)) {
		return false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	defaultDataDir := filepath.Join(home, ".gemini", "antigravity-cli")
	dirEntries := map[string][]os.DirEntry{}
	for _, pid := range r.Acp {
		dataDir := r.AcpDirs[pid]
		if dataDir == "" {
			dataDir = defaultDataDir
		}
		logDir := filepath.Join(dataDir, "log")
		es, ok := dirEntries[logDir]
		if !ok {
			var rerr error
			es, rerr = os.ReadDir(logDir)
			if rerr != nil {
				return false
			}
			dirEntries[logDir] = es
		}
		end := fmt.Sprintf("-%d.log", pid)
		if !slices.ContainsFunc(es, func(e os.DirEntry) bool {
			return strings.HasPrefix(e.Name(), "acp-server-") && strings.HasSuffix(e.Name(), end)
		}) {
			return false
		}
	}
	return true
}

// agyEndIdleAcp ends r's ACP servers for the switch to to when they are
// idle (agyAcpIdle), and answers once they are gone: true, for the
// switch to be tried again, false when they weren't idle or didn't end.
func agyEndIdleAcp(ctx context.Context, r AgyRunning, to string) bool {
	if !agyAcpIdle(r) {
		return false
	}
	agyAcpEnded.Store(time.Now().UnixNano())
	for _, pid := range r.Acp {
		if err := agyAcpEnd(pid); err != nil {
			log.Printf("agy: ending agy's idle ACP server (pid %d) for the switch to %s: %v", pid, to, err)
			return false
		}
	}
	log.Printf("agy: ended agy's idle ACP server (pid %s) for the switch to %s; the editor that runs it starts it again on %s for its next message", strings.Trim(fmt.Sprint(r.Acp), "[]"), to, to)
	deadline := time.Now().Add(agyAcpGone)
	for {
		now, err := agyRunningNow(ctx)
		if err == nil && !slices.ContainsFunc(r.Acp, func(pid int) bool { return slices.Contains(now.PIDs, pid) }) {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// A quota refusal agy's ACP server logs (#8384, #8429): agy 1.5.21 writes
// a turn's end on a used-up quota as
//
//	E1201 16:11:07.474350     253 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 95h50m36s.: RESOURCE_EXHAUSTED (code 429): …
//
// in its log, after "applyAuthResult: email=…" for the account it runs
// on, and each prompt it is sent as "ACP Request received:
// session/prompt". Orca shows the refusal and stops, so the account is
// spent now, not at the next reading of its usage (loginSwitchEvery
// away), and the turn is over: the server is idle until its next prompt
// (agyAcpRefused). "Individual" is the Gemini models' quota, "Third-party"
// the Claude and GPT models' (routing.go's antigravityPoolQuota). A bare
// "Resource has been exhausted" is a refusal of the request, not a quota,
// and counts for nothing.
var (
	agyQuotaLine  = lazyre.New(`(?i)\bagent executor error:.*\b429\b.*?\b(individual|third-party) quota reached\b`)
	agyQuotaReset = lazyre.New(`(?i)\bresets in ((?:\d+h)?(?:\d+m)?(?:\d+(?:\.\d+)?s)?)`)
	agyAuthLine   = lazyre.New(`\bapplyAuthResult: email=([^,\s]+)`)
	agyGlogTime   = lazyre.New(`^[IWEF](\d{4} \d{2}:\d{2}:\d{2}(?:\.\d+)?)\s`)
)

const agyPromptLine = "ACP Request received: session/prompt"

// agyAcpLog is what one ACP server's log has said, read as it grows.
type agyAcpLog struct {
	off  int64
	pid  int
	as   string // the account it last signed in as
	turn bool   // a prompt came after its last refusal
	// its last prompt, when its line tells
	prompt time.Time
	// its last quota refusal: when, on which account, which quota, and
	// until when it says
	quota  time.Time
	quotaA string
	kind   string
	until  time.Time
}

var agyAcpLogs = struct {
	sync.Mutex
	m map[string]*agyAcpLog
}{m: map[string]*agyAcpLog{}}

// agyAcpLogDir is where agy's ACP servers on the user's own folder log.
func agyAcpLogDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli", "log")
}

// agyAcpTail is how much of a log first seen is read: its start, for the
// account, and its end.
const (
	agyAcpHead = 64 << 10
	agyAcpTail = 1 << 20
)

// agyGlogAt is when a glog line was written, in local time, which names
// no year: the latest one not past now.
func agyGlogAt(line string, now time.Time) (time.Time, bool) {
	m := agyGlogTime.FindStringSubmatch(line)
	if m == nil {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation("0102 15:04:05.999999999", m[1], time.Local)
	if err != nil {
		return time.Time{}, false
	}
	t = time.Date(now.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.Local)
	if t.After(now.Add(24 * time.Hour)) {
		t = t.AddDate(-1, 0, 0)
	}
	return t, true
}

// read takes in a log's whole lines, in order.
func (l *agyAcpLog) read(b []byte, now time.Time) {
	for _, line := range strings.Split(string(b), "\n") {
		switch {
		case strings.Contains(line, "applyAuthResult: email="):
			if m := agyAuthLine.FindStringSubmatch(line); m != nil {
				l.as = m[1]
			}
		case strings.Contains(line, agyPromptLine):
			l.turn = true
			if at, ok := agyGlogAt(line, now); ok {
				l.prompt = at
			}
		case strings.Contains(line, "quota reached"):
			m := agyQuotaLine.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			at, ok := agyGlogAt(line, now)
			if !ok {
				continue
			}
			l.turn = false
			l.quota, l.quotaA, l.kind = at, l.as, strings.ToLower(m[1])
			l.until = at.Add(loginSwitchEvery) // it doesn't say: until the next reading
			if r := agyQuotaReset.FindStringSubmatch(line); r != nil && r[1] != "" {
				if d, err := time.ParseDuration(r[1]); err == nil && d > 0 {
					l.until = at.Add(d)
				}
			}
		}
	}
}

// agyAcpLogDirs returns the default ACP log directory plus <slot>/log for
// every 32-hex slot under trusted Orca slot roots.
func agyAcpLogDirs() []string {
	var dirs []string
	add := func(d string) {
		if d == "" {
			return
		}
		d = filepath.Clean(d)
		for _, prev := range dirs {
			if agySamePath(runtime.GOOS, prev, d) {
				return
			}
		}
		dirs = append(dirs, d)
	}
	add(agyAcpLogDir())
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return dirs
	}
	for _, root := range agyOrcaSlotRoots(home) {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !agyOrcaSlotRe.MatchString(e.Name()) {
				continue
			}
			slotDir := filepath.Join(root, e.Name())
			if !e.IsDir() {
				if fi, serr := os.Stat(slotDir); serr != nil || !fi.IsDir() {
					continue
				}
			}
			add(filepath.Join(slotDir, "log"))
		}
	}
	return dirs
}

// agyAcpScan reads what agy's ACP servers' logs have added since the last
// scan: a log is read once, then only as it grows. One untouched for a
// day is let go.
func agyAcpScan() {
	dirs := agyAcpLogDirs()
	now := time.Now()
	agyAcpLogs.Lock()
	defer agyAcpLogs.Unlock()
	seen := map[string]bool{}
	for _, dir := range dirs {
		es, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range es {
			name := e.Name()
			if !strings.HasPrefix(name, "acp-server-") || !strings.HasSuffix(name, ".log") {
				continue
			}
			fi, err := e.Info()
			if err != nil || now.Sub(fi.ModTime()) > 24*time.Hour {
				continue
			}
			p := filepath.Join(dir, name)
			seen[p] = true
			l := agyAcpLogs.m[p]
			if l != nil && fi.Size() == l.off {
				continue
			}
			if l == nil || fi.Size() < l.off { // new, or written anew
				l = &agyAcpLog{}
				if i := strings.LastIndexByte(strings.TrimSuffix(name, ".log"), '-'); i >= 0 {
					l.pid, _ = strconv.Atoi(strings.TrimSuffix(name, ".log")[i+1:])
				}
				agyAcpLogs.m[p] = l
			}
			l.scan(p, fi.Size(), now)
		}
	}
	for p := range agyAcpLogs.m {
		if !seen[p] {
			delete(agyAcpLogs.m, p)
		}
	}
}

// scan reads p from where it was left, up to its last whole line. A
// long log first seen is read at its start, for the account, and its
// last agyAcpTail from the first whole line there.
func (l *agyAcpLog) scan(p string, size int64, now time.Time) {
	f, err := os.Open(p)
	if err != nil {
		return
	}
	defer f.Close()
	midLine := false
	if l.off == 0 && size > agyAcpHead+agyAcpTail {
		head := make([]byte, agyAcpHead)
		n, _ := io.ReadFull(f, head)
		if i := bytes.LastIndexByte(head[:n], '\n'); i >= 0 {
			l.read(head[:i], now)
		}
		l.off, midLine = size-agyAcpTail, true
	}
	if _, err := f.Seek(l.off, io.SeekStart); err != nil {
		return
	}
	b, err := io.ReadAll(io.LimitReader(f, size-l.off))
	if err != nil {
		return
	}
	if midLine {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			return
		}
		b, l.off = b[i+1:], l.off+int64(i+1)
	}
	end := bytes.LastIndexByte(b, '\n')
	if end < 0 {
		return
	}
	l.read(b[:end], now)
	l.off += int64(end + 1)
}

// agyQuotaSpent says agy's ACP server logged a quota refusal for email
// since since (the last switch), whose quota hasn't reset yet: kind is
// "individual" or "third-party".
func agyQuotaSpent(email string, since, now time.Time) (kind string, ok bool) {
	agyAcpScan()
	agyAcpLogs.Lock()
	defer agyAcpLogs.Unlock()
	var at time.Time
	for _, l := range agyAcpLogs.m {
		if l.quota.After(since) && l.quota.After(at) && now.Before(l.until) && l.quotaA != "" && strings.EqualFold(l.quotaA, email) {
			at, kind, ok = l.quota, l.kind, true
		}
	}
	return kind, ok
}

// agyQuotaNewest is the latest quota refusal any ACP server logged with a
// parsed account email.
func agyQuotaNewest() time.Time {
	agyAcpScan()
	agyAcpLogs.Lock()
	defer agyAcpLogs.Unlock()
	var at time.Time
	for _, l := range agyAcpLogs.m {
		if l.quotaA != "" && l.quota.After(at) {
			at = l.quota
		}
	}
	return at
}

// agyQuotaPools is the pool of q a refusal of kind's quota is about: the
// most used of the Gemini pools for "individual", of the others for
// "third-party"; nil when q has none.
func agyQuotaPools(q SubscriptionQuota, kind string) []string {
	best, used := "", -1.0
	for _, w := range q.Windows {
		if w.Pool == "" || w.Model != "" || w.Family != "" || w.Text {
			continue
		}
		if strings.HasPrefix(strings.ToLower(w.Pool), "gemini") != (kind == "individual") {
			continue
		}
		if w.Used > used {
			best, used = w.Pool, w.Used
		}
	}
	if best == "" {
		return nil
	}
	return []string{best}
}

// agyAcpRefused says each of pids' last turn, as its bound log tells, ended in
// a quota refusal for the active account since the last switch, with no prompt
// since and no conversation written to past agyQuotaSettle after it: it is
// idle, though the refused turn wrote its conversation within
// agyQuietBeforeQuit.
func agyAcpRefused(pids []int, acpDirs map[int]string) bool {
	if len(pids) == 0 {
		return false
	}
	agyAcpScan()
	since := AgySwitchedAt()
	active, _, err := AgyOnHeld()
	if err != nil {
		return false
	}
	agyAcpLogs.Lock()
	var last time.Time
	for _, pid := range pids {
		wantLogDir := ""
		if d := acpDirs[pid]; d != "" {
			wantLogDir = filepath.Join(d, "log")
		}
		found := false
		for p, l := range agyAcpLogs.m {
			if l.pid != pid || l.quota.IsZero() || l.turn || l.quotaA == "" {
				continue
			}
			if wantLogDir != "" && !agySamePath(runtime.GOOS, filepath.Dir(p), wantLogDir) {
				continue
			}
			if !since.IsZero() && !l.quota.After(since) {
				continue
			}
			if active != "" && !strings.EqualFold(l.quotaA, active) {
				continue
			}
			found = true
			if l.quota.After(last) {
				last = l.quota
			}
			break
		}
		if !found {
			agyAcpLogs.Unlock()
			return false
		}
	}
	agyAcpLogs.Unlock()
	var extraDirs []string
	for _, pid := range pids {
		if d := acpDirs[pid]; d != "" && !slices.Contains(extraDirs, d) {
			extraDirs = append(extraDirs, d)
		}
	}
	return agyTurnWithinDirs(time.Since(last.Add(agyQuotaSettle)), extraDirs) == ""
}

// agyTurnRefused says the turn agy last wrote a conversation for, in the
// user's folder or in homes, ended in a quota refusal for the active account
// since the last switch: the newest one any ACP server logged, with no prompt
// to any since, and no conversation written to past agyQuotaSettle after it.
// The turn check (agyTurnUnderWay) holds a switch back for agyBusyWindow after
// a turn; one refused is over, and its account spent.
func agyTurnRefused(homes ...string) bool {
	agyAcpScan()
	since := AgySwitchedAt()
	active, _, err := AgyOnHeld()
	if err != nil {
		return false
	}
	agyAcpLogs.Lock()
	var last time.Time
	for _, l := range agyAcpLogs.m {
		if l.quotaA == "" || (!since.IsZero() && !l.quota.After(since)) {
			continue
		}
		if active != "" && !strings.EqualFold(l.quotaA, active) {
			continue
		}
		if l.quota.After(last) {
			last = l.quota
		}
	}
	for _, l := range agyAcpLogs.m {
		if active != "" && l.as != "" && !strings.EqualFold(l.as, active) {
			continue
		}
		if l.prompt.After(last) || l.turn && l.prompt.IsZero() {
			last = time.Time{}
		}
	}
	agyAcpLogs.Unlock()
	return !last.IsZero() && agyTurnWithin(time.Since(last.Add(agyQuotaSettle)), homes...) == ""
}

// agyQuotaSettle is how long after a refusal its turn may still write
// its conversation: a prompt sent since is a turn of its own.
var agyQuotaSettle = 10 * time.Second
