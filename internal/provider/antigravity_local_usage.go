package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/appdir"
	"github.com/yetone/magpie/internal/lazyre"
	"github.com/yetone/magpie/internal/proc"
)

// Local Antigravity quota reading via the official `agy usage` CLI subcommand.
// Google's private fetchAvailableModels / retrieveUserQuotaSummary endpoints
// can report synthetic 0% per-model windows and omit the 7-day buckets for
// desktop Antigravity accounts, whereas `agy usage` returns the authoritative
// 5-hour and 7-day pool readings without sending OAuth tokens to private APIs.

const (
	localAgyUsageTimeout = 15 * time.Second
	localAgyUsageTTL     = 3 * time.Minute
)

var (
	localAgyUsageLookup = defaultLocalAgyBinary
	localAgyUsageExec   = defaultRunLocalAgyUsage
	localAgyUsageNow    = time.Now
)

var (
	localAgyPctRe     = lazyre.New(`(-?\d+(?:\.\d+)?)\s*%`)
	localAgySpanRe    = lazyre.New(`(?i)\b(\d+)\s*(hours?|hrs?|h|days?|d|weeks?|wks?|w)\b`)
	localAgyMultiSpRe = lazyre.New(`\s{2,}`)
	localAgyRFC3339Re = lazyre.New(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
	localAgySuffixRe  = lazyre.New(`(?i)\s*\b(limit\s+remaining|remaining|limit)\s*$`)
	localAgySignOutRe = lazyre.New(`(?i)please sign in|not signed in|not logged in|login required|unauthenticated|authentication required`)
)

type localAgyCacheEntry struct {
	windows []QuotaWindow
	at      time.Time
}

var localAgyCache struct {
	mu     sync.Mutex
	byUser map[string]localAgyCacheEntry
}

func resetLocalAgyUsageCache() {
	localAgyCache.mu.Lock()
	localAgyCache.byUser = nil
	localAgyCache.mu.Unlock()
	agyRefreshCoord.mu.Lock()
	agyRefreshCoord.lastRun = nil
	agyRefreshCoord.inFlight = nil
	agyRefreshCoord.mu.Unlock()
}

// defaultLocalAgyBinary finds the official `agy` binary on PATH or in its
// standard per-user install location. Returns "" during tests unless a test
// injects localAgyUsageLookup.
func defaultLocalAgyBinary() string {
	if testing.Testing() {
		return ""
	}
	home, _ := os.UserHomeDir()
	return localAgyBinaryIn(runtime.GOOS, appdir.Getenv("LOCALAPPDATA"), home, exec.LookPath, regularFileExists)
}

func regularFileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func localAgyBinaryIn(goos, localAppData, home string, lookPath func(string) (string, error), exists func(string) bool) string {
	if lookPath != nil {
		if bin, err := lookPath("agy"); err == nil && strings.TrimSpace(bin) != "" {
			return bin
		}
	}
	var candidates []string
	if goos == "windows" {
		if localAppData != "" {
			candidates = append(candidates, filepath.Join(localAppData, "agy", "bin", "agy.exe"))
		}
		if home != "" {
			candidates = append(candidates, filepath.Join(home, "AppData", "Local", "agy", "bin", "agy.exe"))
		}
	} else if home != "" {
		candidates = append(candidates, filepath.Join(home, ".local", "bin", "agy"))
	}
	for _, c := range candidates {
		if exists(c) {
			return c
		}
	}
	return ""
}

// defaultRunLocalAgyUsage executes `<agy> usage --output-format json` via
// proc.CommandContext to obtain exact floating-point remaining_fraction values
// (falling back to plain `<agy> usage` when an older CLI does not support JSON
// output). proc.CommandContext sets CREATE_NO_WINDOW on Windows GUI builds so
// no console window flashes and kills the child tree cleanly on timeout.
func defaultRunLocalAgyUsage(ctx context.Context, bin string) ([]byte, error) {
	out, err := runLocalAgyUsageCmd(ctx, bin, "usage", "--output-format", "json")
	if err == nil {
		if trimmed := bytes.TrimSpace(bytes.TrimPrefix(out, []byte("\xef\xbb\xbf"))); len(trimmed) > 0 && trimmed[0] == '{' {
			return out, nil
		}
	} else if ctx.Err() != nil || localAgySignOutRe.MatchString(err.Error()) {
		return nil, err
	}
	return runLocalAgyUsageCmd(ctx, bin, "usage")
}

func runLocalAgyUsageCmd(ctx context.Context, bin string, args ...string) ([]byte, error) {
	runCtx, cancel := context.WithTimeout(ctx, localAgyUsageTimeout)
	defer cancel()
	cmd := proc.CommandContext(runCtx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		if len(detail) > 240 {
			detail = detail[:240] + "…"
		}
		if detail != "" {
			return nil, fmt.Errorf("%w: %s", err, detail)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

// localAgyUsageQuota populates a local desktop Antigravity account's card from
// the official `agy usage` CLI when installed. Returns handled=false when no
// local `agy` executable is available so callers can fall back cleanly.
func (g googleAccount) localAgyUsageQuota(ctx context.Context, q SubscriptionQuota) (SubscriptionQuota, bool) {
	bin := localAgyUsageLookup()
	if bin == "" {
		return q, false
	}
	if holding(ctx) {
		q.Error = errNotAsked.Error()
		return q, true
	}
	force := localAgyForceRefresh(ctx)
	ws, readAt, asOf, err := readLocalAgyUsage(ctx, bin, g.user, force)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			q.Error = fmt.Sprintf("Antigravity: agy usage timed out (%v)", err)
		} else if localAgySignOutRe.MatchString(err.Error()) {
			q.Error = fmt.Sprintf("Antigravity: %v", err)
		} else {
			// Include "asked again in a minute" so keepLast retains the prior
			// good reading with AsOf/ReadError instead of blanking the card.
			q.Error = fmt.Sprintf("Antigravity: agy usage failed (%v); asked again in a minute", err)
		}
		return q, true
	}
	q.Windows = ws
	if !readAt.IsZero() {
		t := readAt
		q.ReadAt = &t
	}
	if asOf != nil && !asOf.IsZero() {
		t := *asOf
		q.AsOf = &t
	}
	return q, true
}

func localAgyForceRefresh(ctx context.Context) bool {
	if wasAsked(ctx) {
		return true
	}
	r, ok := refreshing(ctx)
	return ok && r.provider == "antigravity"
}

func readLocalAgyUsage(ctx context.Context, bin, user string, force bool) ([]QuotaWindow, time.Time, *time.Time, error) {
	key := normalizeAgyAccount(user)
	now := localAgyUsageNow()
	// Both background polls and force refreshes honor the 3-minute per-account
	// manual cooldown window, reusing fresh memory or quotas.json readings and
	// aligning agyAuto.tried so automatic reads stay synchronized.
	if card, ok := FreshAgyQuotaCard(key, localAgyUsageTTL, now); ok {
		readAt := now
		if card.ReadAt != nil && !card.ReadAt.IsZero() {
			readAt = *card.ReadAt
		} else if card.AsOf != nil && !card.AsOf.IsZero() {
			readAt = *card.AsOf
		}
		NoteAgyRefresh(key, readAt)
		return cloneLocalAgyWindows(card.Windows, now), readAt, card.AsOf, nil
	}
	_ = force
	return doLocalAgySingleflight(ctx, key, now, func(runCtx context.Context) ([]QuotaWindow, time.Time, error) {
		raw, err := localAgyUsageExec(runCtx, bin)
		if err != nil {
			return nil, time.Time{}, err
		}
		readAt := localAgyUsageNow()
		ws, err := parseLocalAgyUsage(raw, readAt)
		if err != nil {
			return nil, time.Time{}, err
		}
		return ws, readAt, nil
	})
}

func cloneLocalAgyWindows(ws []QuotaWindow, now time.Time) []QuotaWindow {
	out := make([]QuotaWindow, len(ws))
	for i, w := range ws {
		if w.ResetsAt != nil {
			t := *w.ResetsAt
			w.ResetsAt = &t
			w.ResetSecs = int64(max(t.Sub(now), 0) / time.Second)
		}
		out[i] = w
	}
	return out
}

// parseLocalAgyUsage parses output from official `agy usage` (standard TSV lines,
// space/colon/pipe variants, or JSON payload from `--output-format json`) into
// canonical Antigravity pool QuotaWindows ordered by pool and ascending span.
func parseLocalAgyUsage(raw []byte, now time.Time) ([]QuotaWindow, error) {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))
	if len(trimmed) == 0 {
		return nil, errors.New("empty agy usage output")
	}
	if trimmed[0] == '{' {
		if ws, ok, err := parseLocalAgyUsageJSON(trimmed, now); ok {
			return ws, err
		}
	}
	return parseLocalAgyUsageLines(string(trimmed), now)
}

type localAgyUsageJSON struct {
	Status   string `json:"status"`
	Response string `json:"response"`
	Command  struct {
		Data struct {
			Groups []struct {
				Name    string `json:"name"`
				Buckets []struct {
					ID                string   `json:"id"`
					Name              string   `json:"name"`
					Window            string   `json:"window"`
					RemainingFraction *float64 `json:"remaining_fraction"`
					ResetTime         string   `json:"reset_time"`
					Disabled          bool     `json:"disabled"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

func parseLocalAgyUsageJSON(raw []byte, now time.Time) ([]QuotaWindow, bool, error) {
	var payload localAgyUsageJSON
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, false, nil
	}
	if len(payload.Command.Data.Groups) == 0 {
		if strings.TrimSpace(payload.Response) != "" {
			ws, err := parseLocalAgyUsageLines(payload.Response, now)
			return ws, true, err
		}
		return nil, true, errors.New("agy usage JSON contained no quota groups")
	}
	var collected []QuotaWindow
	for _, grp := range payload.Command.Data.Groups {
		pool := poolName(grp.Name)
		if pool == "" {
			continue
		}
		for _, b := range grp.Buckets {
			if b.Disabled {
				continue
			}
			label := b.Window
			if label == "" {
				label = b.Name
			}
			if label == "" {
				label = b.ID
			}
			winName, span := parseLocalAgyWindowSpan(label)
			if winName == "" && b.Name != "" {
				winName, span = parseLocalAgyWindowSpan(b.Name)
			}
			if winName == "" {
				continue
			}
			used := 100.0
			if b.RemainingFraction != nil {
				rem := *b.RemainingFraction
				if !math.IsNaN(rem) && !math.IsInf(rem, 0) {
					used = clampLocalAgyPercent((1 - rem) * 100)
				}
			}
			w := QuotaWindow{
				Pool:  pool,
				Name:  winName,
				Span:  span,
				Used:  used,
				Aside: true,
			}
			if t, ok := parseLocalAgyReset(b.ResetTime); ok {
				w.ResetsAt = &t
				w.ResetSecs = int64(max(t.Sub(now), 0) / time.Second)
			}
			collected = append(collected, w)
		}
	}
	ws := finalizeLocalAgyWindows(collected)
	if len(ws) == 0 {
		return nil, true, errors.New("agy usage JSON contained no valid quota windows")
	}
	return ws, true, nil
}

func parseLocalAgyUsageLines(text string, now time.Time) ([]QuotaWindow, error) {
	var collected []QuotaWindow
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(rawLine, "\r"))
		if line == "" {
			continue
		}
		if w, ok := parseLocalAgyUsageLine(line, now); ok {
			collected = append(collected, w)
		}
	}
	ws := finalizeLocalAgyWindows(collected)
	if len(ws) == 0 {
		return nil, errors.New("no quota windows found in agy usage output")
	}
	return ws, nil
}

func parseLocalAgyUsageLine(line string, now time.Time) (QuotaWindow, bool) {
	var groupRaw, labelRaw, pctRaw, resetRaw string
	switch {
	case strings.Contains(line, "\t"):
		cols := strings.Split(line, "\t")
		if len(cols) < 3 {
			return QuotaWindow{}, false
		}
		groupRaw = strings.TrimSpace(cols[0])
		labelRaw = strings.TrimSpace(cols[1])
		pctRaw = strings.TrimSpace(cols[2])
		if len(cols) >= 4 {
			resetRaw = strings.TrimSpace(cols[3])
		}
	case strings.Contains(line, "|"):
		cols := strings.Split(line, "|")
		if len(cols) < 3 {
			return QuotaWindow{}, false
		}
		groupRaw = strings.TrimSpace(cols[0])
		labelRaw = strings.TrimSpace(cols[1])
		pctRaw = strings.TrimSpace(cols[2])
		if len(cols) >= 4 {
			resetRaw = strings.TrimSpace(cols[3])
		}
	default:
		// Support multi-space columns or colon-delimited variants such as:
		// "Gemini Models: Five Hour Limit Remaining: 98% (2026-12-20T19:37:26Z)"
		var ok bool
		groupRaw, labelRaw, pctRaw, resetRaw, ok = splitLocalAgyVariantLine(line)
		if !ok {
			return QuotaWindow{}, false
		}
	}
	pool := poolName(groupRaw)
	if pool == "" {
		return QuotaWindow{}, false
	}
	winName, span := parseLocalAgyWindowSpan(labelRaw)
	if winName == "" {
		return QuotaWindow{}, false
	}
	pct, ok := parseLocalAgyPct(pctRaw)
	if !ok {
		return QuotaWindow{}, false
	}
	used := clampLocalAgyPercent(100 - pct)
	combined := strings.ToLower(labelRaw + " " + pctRaw)
	if strings.Contains(combined, "used") && !strings.Contains(combined, "remaining") {
		used = clampLocalAgyPercent(pct)
	}
	w := QuotaWindow{
		Pool:  pool,
		Name:  winName,
		Span:  span,
		Used:  used,
		Aside: true,
	}
	if resetRaw == "" {
		resetRaw = pctRaw
	}
	if t, ok := parseLocalAgyReset(resetRaw); ok {
		w.ResetsAt = &t
		w.ResetSecs = int64(max(t.Sub(now), 0) / time.Second)
	}
	return w, true
}

func splitLocalAgyVariantLine(line string) (group, label, pct, reset string, ok bool) {
	if cols := localAgyMultiSpRe.Split(line, -1); len(cols) >= 3 && localAgyPctRe.MatchString(cols[2]) {
		group, label, pct = strings.TrimSpace(cols[0]), strings.TrimSpace(cols[1]), strings.TrimSpace(cols[2])
		if len(cols) >= 4 {
			reset = strings.TrimSpace(cols[3])
		}
		return group, label, pct, reset, true
	}
	// Extract RFC3339 timestamp first so colons inside the timestamp don't split fields.
	work := line
	if ts := localAgyRFC3339Re.FindString(work); ts != "" {
		reset = ts
		work = strings.Replace(work, ts, "", 1)
	}
	parts := strings.Split(work, ":")
	if len(parts) < 3 {
		return "", "", "", "", false
	}
	group = strings.TrimSpace(parts[0])
	label = strings.TrimSpace(parts[1])
	pct = strings.TrimSpace(strings.Join(parts[2:], ":"))
	if !localAgyPctRe.MatchString(pct) {
		return "", "", "", "", false
	}
	return group, label, pct, reset, true
}

func parseLocalAgyPct(s string) (float64, bool) {
	m := localAgyPctRe.FindStringSubmatch(s)
	if len(m) < 2 {
		return 0, false
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

func clampLocalAgyPercent(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	v = max(0, min(100, v))
	return math.Round(v*100) / 100
}

func parseLocalAgyReset(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if ts := localAgyRFC3339Re.FindString(s); ts != "" {
		s = ts
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || t.Year() <= 1971 {
		return time.Time{}, false
	}
	return t, true
}

func parseLocalAgyWindowSpan(label string) (string, time.Duration) {
	raw := strings.TrimSpace(label)
	if raw == "" {
		return "", 0
	}
	low := strings.ToLower(raw)
	switch {
	case strings.Contains(low, "five hour") || strings.Contains(low, "5-hour") || strings.Contains(low, "5 hour") || low == "5h":
		return "5 hours", 5 * time.Hour
	case strings.Contains(low, "weekly") || strings.Contains(low, "seven day") || strings.Contains(low, "7-day") || strings.Contains(low, "7 day") || low == "7d" || low == "week":
		return "7 days", 7 * 24 * time.Hour
	case strings.Contains(low, "daily") || strings.Contains(low, "24-hour") || strings.Contains(low, "24 hour") || low == "24h" || low == "1d" || low == "day":
		return "1 day", 24 * time.Hour
	case strings.Contains(low, "monthly") || strings.Contains(low, "month") || low == "30d":
		return "30 days", 30 * 24 * time.Hour
	}
	if m := localAgySpanRe.FindStringSubmatch(low); len(m) == 3 {
		n, err := strconv.Atoi(m[1])
		if err == nil && n > 0 {
			switch m[2][0] {
			case 'h':
				unit := "hours"
				if n == 1 {
					unit = "hour"
				}
				return fmt.Sprintf("%d %s", n, unit), time.Duration(n) * time.Hour
			case 'd':
				unit := "days"
				if n == 1 {
					unit = "day"
				}
				return fmt.Sprintf("%d %s", n, unit), time.Duration(n) * 24 * time.Hour
			case 'w':
				days := n * 7
				return fmt.Sprintf("%d days", days), time.Duration(days) * 24 * time.Hour
			}
		}
	}
	cleaned := strings.TrimSpace(localAgySuffixRe.ReplaceAllString(raw, ""))
	if cleaned == "" {
		cleaned = raw
	}
	return cleaned, 0
}

// finalizeLocalAgyWindows preserves group encounter order, deduplicates windows
// within each pool, and orders each pool's windows by ascending span (5 hours
// before 7 days, unknown spans last).
func finalizeLocalAgyWindows(in []QuotaWindow) []QuotaWindow {
	if len(in) == 0 {
		return nil
	}
	var order []string
	byPool := map[string][]QuotaWindow{}
	for _, w := range in {
		if _, seen := byPool[w.Pool]; !seen {
			order = append(order, w.Pool)
		}
		list := byPool[w.Pool]
		if idx := slices.IndexFunc(list, func(x QuotaWindow) bool {
			return x.Name == w.Name && x.Span == w.Span
		}); idx >= 0 {
			list[idx] = w
		} else {
			list = append(list, w)
		}
		byPool[w.Pool] = list
	}
	out := make([]QuotaWindow, 0, len(in))
	for _, pool := range order {
		list := byPool[pool]
		slices.SortStableFunc(list, func(a, b QuotaWindow) int {
			switch {
			case a.Span == b.Span:
				return 0
			case a.Span <= 0:
				return 1
			case b.Span <= 0:
				return -1
			case a.Span < b.Span:
				return -1
			default:
				return 1
			}
		})
		out = append(out, list...)
	}
	return out
}
