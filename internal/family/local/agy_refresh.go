package local

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/yetone/magpie/internal/family"
	"github.com/yetone/magpie/internal/proc"
	"github.com/yetone/magpie/internal/provider"
)

type FamilyRefreshItem struct {
	Family     string `json:"family"`
	Owner      string `json:"owner,omitempty"`
	Mode       string `json:"mode"`
	Source     string `json:"source,omitempty"`
	Pools      int    `json:"pools"`
	NeedsLogin bool   `json:"needsLogin,omitempty"`
	Message    string `json:"message,omitempty"`
}

type RefreshAllResult struct {
	OK              bool                `json:"ok"`
	Synced          int                 `json:"synced"`
	LiveCount       int                 `json:"liveCount"`
	CachedCount     int                 `json:"cachedCount"`
	NeedsLoginCount int                 `json:"needsLoginCount"`
	Families        []FamilyRefreshItem `json:"families"`
	CompletedAt     int64               `json:"completedAt,omitempty"`
	Message         string              `json:"message,omitempty"`
}

type ownerRefreshCall struct {
	done     chan struct{}
	items    []LocalAccountQuota
	signedIn bool
	reused   bool
	readAt   time.Time
	err      error
}

var ownerRefreshFlight struct {
	mu       sync.Mutex
	inFlight map[string]*ownerRefreshCall
}

func cloneLocalAccountQuotas(items []LocalAccountQuota) []LocalAccountQuota {
	if len(items) == 0 {
		return nil
	}
	out := make([]LocalAccountQuota, len(items))
	for i, item := range items {
		if item.SessionUsed != nil {
			v := *item.SessionUsed
			item.SessionUsed = &v
		}
		out[i] = item
	}
	return out
}

func freshLocalQuotasFromProvider(owner string, now time.Time) ([]LocalAccountQuota, time.Time, bool) {
	norm := strings.ToLower(strings.TrimSpace(owner))
	if norm == "" {
		return nil, time.Time{}, false
	}
	card, ok := provider.FreshAgyQuotaCard(norm, provider.LocalAgyManualCooldown, now)
	if !ok || card.Error != "" || len(card.Windows) == 0 {
		return nil, time.Time{}, false
	}
	var readAt time.Time
	if card.ReadAt != nil && !card.ReadAt.IsZero() {
		readAt = *card.ReadAt
	} else if card.AsOf != nil && !card.AsOf.IsZero() {
		readAt = *card.AsOf
	}
	if readAt.IsZero() || readAt.After(now) {
		return nil, time.Time{}, false
	}
	type poolAcc struct {
		hasWeekly    bool
		used         float64
		reset        int64
		sessionUsed  *float64
		sessionReset int64
	}
	byPool := map[string]*poolAcc{}
	getAcc := func(pool string) *poolAcc {
		acc := byPool[pool]
		if acc == nil {
			acc = &poolAcc{}
			byPool[pool] = acc
		}
		return acc
	}
	for _, w := range card.Windows {
		if !w.PoolWindow() || !w.HasMeasuredShare() {
			continue
		}
		pool := family.NormalizePoolName(w.Pool)
		if pool == "" {
			continue
		}
		span := provider.WindowSpan(w)
		var resetMS int64
		if w.ResetsAt != nil && !w.ResetsAt.IsZero() {
			resetMS = w.ResetsAt.UnixMilli()
		}
		acc := getAcc(pool)
		switch {
		case span == family.Week || strings.EqualFold(w.Name, "7 days"):
			acc.hasWeekly = true
			acc.used = w.Used
			acc.reset = resetMS
		case span == 5*time.Hour || strings.EqualFold(w.Name, "5 hours"):
			v := w.Used
			acc.sessionUsed = &v
			acc.sessionReset = resetMS
		}
	}
	readMS := readAt.UnixMilli()
	out := make([]LocalAccountQuota, 0, len(byPool))
	for _, pool := range []string{"Gemini", "Claude & GPT", "Claude", "GPT"} {
		acc := byPool[pool]
		if acc == nil || !acc.hasWeekly {
			continue
		}
		out = append(out, LocalAccountQuota{
			Email:        norm,
			Pool:         pool,
			Used:         acc.used,
			Reset:        acc.reset,
			Read:         readMS,
			SessionUsed:  acc.sessionUsed,
			SessionReset: acc.sessionReset,
			Source:       "agy-live",
		})
	}
	if len(out) == 0 {
		return nil, time.Time{}, false
	}
	return out, readAt, true
}

func localQuotasToProviderWindows(items []LocalAccountQuota, readAt time.Time) []provider.QuotaWindow {
	out := make([]provider.QuotaWindow, 0, len(items)*2)
	for _, item := range items {
		if item.SessionUsed != nil {
			w := provider.QuotaWindow{
				Pool:  item.Pool,
				Name:  "5 hours",
				Span:  5 * time.Hour,
				Used:  *item.SessionUsed,
				Aside: true,
			}
			if item.SessionReset > 0 {
				t := time.UnixMilli(item.SessionReset)
				w.ResetsAt = &t
				w.ResetSecs = int64(max(t.Sub(readAt), 0) / time.Second)
			}
			out = append(out, w)
		}
		w := provider.QuotaWindow{
			Pool:  item.Pool,
			Name:  "7 days",
			Span:  family.Week,
			Used:  item.Used,
			Aside: true,
		}
		if item.Reset > 0 {
			t := time.UnixMilli(item.Reset)
			w.ResetsAt = &t
			w.ResetSecs = int64(max(t.Sub(readAt), 0) / time.Second)
		}
		out = append(out, w)
	}
	return out
}

func refreshOwnerQuota(ctx context.Context, owner string, now time.Time) ([]LocalAccountQuota, bool, bool, time.Time, error) {
	norm := strings.ToLower(strings.TrimSpace(owner))
	if items, readAt, ok := freshLocalQuotasFromProvider(norm, now); ok {
		provider.NoteAgyRefresh(norm, readAt)
		return items, true, true, readAt, nil
	}

	ownerRefreshFlight.mu.Lock()
	if call, ok := ownerRefreshFlight.inFlight[norm]; ok {
		ownerRefreshFlight.mu.Unlock()
		select {
		case <-call.done:
			return cloneLocalAccountQuotas(call.items), call.signedIn, call.reused, call.readAt, call.err
		case <-ctx.Done():
			return nil, false, false, time.Time{}, ctx.Err()
		}
	}
	call := &ownerRefreshCall{done: make(chan struct{})}
	if ownerRefreshFlight.inFlight == nil {
		ownerRefreshFlight.inFlight = map[string]*ownerRefreshCall{}
	}
	ownerRefreshFlight.inFlight[norm] = call
	ownerRefreshFlight.mu.Unlock()

	defer func() {
		ownerRefreshFlight.mu.Lock()
		delete(ownerRefreshFlight.inFlight, norm)
		close(call.done)
		ownerRefreshFlight.mu.Unlock()
	}()

	if items, readAt, ok := freshLocalQuotasFromProvider(norm, time.Now()); ok {
		provider.NoteAgyRefresh(norm, readAt)
		call.items = cloneLocalAccountQuotas(items)
		call.signedIn = true
		call.reused = true
		call.readAt = readAt
		return items, true, true, readAt, nil
	}

	liveItems, signedIn, liveErr := runIsolatedAgyUsage(ctx, norm)
	call.items = cloneLocalAccountQuotas(liveItems)
	call.signedIn = signedIn
	call.err = liveErr
	if signedIn && liveErr == nil && len(liveItems) > 0 {
		var newestMS int64
		for _, item := range liveItems {
			if item.Read > newestMS {
				newestMS = item.Read
			}
		}
		readAt := time.Now()
		if newestMS > 0 {
			readAt = time.UnixMilli(newestMS)
		}
		call.readAt = readAt
		provider.RecordAgyLiveQuota(norm, localQuotasToProviderWindows(liveItems, readAt), readAt)
	}
	return liveItems, signedIn, false, call.readAt, liveErr
}

// OwnerHomeKey returns the stable 16-hex directory key for a family owner's
// isolated official Linux/WSL agy home directory.
func OwnerHomeKey(email string) string {
	norm := strings.ToLower(strings.TrimSpace(email))
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:8])
}

type agyUsageCLIOutput struct {
	Status  string `json:"status"`
	Command struct {
		Name string `json:"name"`
		Data struct {
			Groups []struct {
				Name    string `json:"name"`
				Buckets []struct {
					ID                string  `json:"id"`
					Name              string  `json:"name"`
					Window            string  `json:"window"`
					RemainingFraction float64 `json:"remaining_fraction"`
					ResetTime         string  `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

// ParseAgyUsageJSON parses the official `agy usage --output-format json` stdout
// into non-sensitive numeric LocalAccountQuota entries.
func ParseAgyUsageJSON(email string, raw []byte, readAt time.Time) ([]LocalAccountQuota, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return nil, errors.New("missing owner email")
	}
	trimmed := bytes.TrimSpace(raw)
	if idx := bytes.IndexByte(trimmed, '{'); idx > 0 {
		trimmed = trimmed[idx:]
	}
	var payload agyUsageCLIOutput
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return nil, err
	}
	if !strings.EqualFold(payload.Status, "SUCCESS") && len(payload.Command.Data.Groups) == 0 {
		return nil, errors.New("agy usage did not succeed")
	}
	readMS := readAt.UnixMilli()
	type poolAcc struct {
		hasWeekly    bool
		used         float64
		reset        int64
		sessionUsed  *float64
		sessionReset int64
	}
	byPool := map[string]*poolAcc{}
	getAcc := func(pool string) *poolAcc {
		acc := byPool[pool]
		if acc == nil {
			acc = &poolAcc{}
			byPool[pool] = acc
		}
		return acc
	}
	parseReset := func(s string) int64 {
		s = strings.TrimSpace(s)
		if s == "" {
			return 0
		}
		parsed, err := time.Parse(time.RFC3339, s)
		if err != nil || parsed.Year() <= 1971 {
			return 0
		}
		return parsed.UnixMilli()
	}
	clampUsed := func(remaining float64) float64 {
		if math.IsNaN(remaining) || math.IsInf(remaining, 0) {
			return 0
		}
		rem := math.Max(0, math.Min(1, remaining))
		used := (1 - rem) * 100
		return math.Round(used*100) / 100
	}
	for _, grp := range payload.Command.Data.Groups {
		for _, b := range grp.Buckets {
			pool, isSession := orcaBucketPoolAndKind(b.ID, grp.Name, 0)
			if pool == "" {
				continue
			}
			win := strings.ToLower(strings.TrimSpace(b.Window))
			if win == "5h" {
				isSession = true
			} else if win == "weekly" {
				isSession = false
			}
			acc := getAcc(pool)
			used := clampUsed(b.RemainingFraction)
			resetMS := parseReset(b.ResetTime)
			if isSession {
				v := used
				acc.sessionUsed = &v
				acc.sessionReset = resetMS
			} else {
				acc.hasWeekly = true
				acc.used = used
				acc.reset = resetMS
			}
		}
	}
	out := make([]LocalAccountQuota, 0, len(byPool))
	for _, pool := range []string{"Gemini", "Claude & GPT", "Claude", "GPT"} {
		acc := byPool[pool]
		if acc == nil || !acc.hasWeekly {
			continue
		}
		out = append(out, LocalAccountQuota{
			Email:        email,
			Pool:         pool,
			Used:         acc.used,
			Reset:        acc.reset,
			Read:         readMS,
			SessionUsed:  acc.sessionUsed,
			SessionReset: acc.sessionReset,
			Source:       "agy-live",
		})
	}
	if len(out) == 0 {
		return nil, ErrNoQuota
	}
	return out, nil
}

func wslDistroName() string {
	if v := strings.TrimSpace(os.Getenv("MAGPIE_FAMILY_WSL_DISTRO")); v != "" {
		return v
	}
	return "Ubuntu-22.04"
}

// runIsolatedAgyUsage runs official Linux/WSL `agy usage --output-format json`
// inside the owner's isolated $HOME (~/.local/state/magpie-family-homes/<hash>).
// It NEVER reads or writes Windows Credential Manager, NEVER switches Orca's
// active account, and NEVER calls any proxy or gateway.
// Returns (quotas, signedIn, err).
var runIsolatedAgyUsage = defaultRunIsolatedAgyUsage

func defaultRunIsolatedAgyUsage(ctx context.Context, email string) ([]LocalAccountQuota, bool, error) {
	key := OwnerHomeKey(email)
	switch runtime.GOOS {
	case "windows":
		if _, err := exec.LookPath("wsl.exe"); err != nil {
			return nil, false, nil
		}
		distro := wslDistroName()
		runCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		// Shell script runs strictly inside WSL using isolated HOME; checks for
		// official agy token file before invoking official `agy usage --output-format json`.
		script := fmt.Sprintf(
			`iso="$HOME/.local/state/magpie-family-homes/%s"; `+
				`if [ ! -f "$iso/.gemini/antigravity-cli/antigravity-oauth-token" ] && [ ! -f "$iso/.gemini/antigravity-cli/antigravity-oauth-token-unified" ]; then exit 42; fi; `+
				`bin="$(command -v agy 2>/dev/null || true)"; `+
				`if [ -z "$bin" ] && [ -x "$HOME/.local/bin/agy" ]; then bin="$HOME/.local/bin/agy"; fi; `+
				`if [ -z "$bin" ]; then exit 43; fi; `+
				`env -u DBUS_SESSION_BUS_ADDRESS HOME="$iso" XDG_CONFIG_HOME="$iso/.config" XDG_DATA_HOME="$iso/.local/share" "$bin" usage --output-format json`,
			key,
		)
		cmd := proc.CommandContext(runCtx, "wsl.exe", "-d", distro, "--", "bash", "-c", script)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) && (exitErr.ExitCode() == 42 || exitErr.ExitCode() == 43) {
				return nil, false, nil
			}
			if bytes.Contains(stderr.Bytes(), []byte("Please sign in")) {
				return nil, false, nil
			}
			return nil, true, err
		}
		items, parseErr := ParseAgyUsageJSON(email, stdout.Bytes(), time.Now())
		if parseErr != nil {
			return nil, true, parseErr
		}
		return items, true, nil
	case "linux":
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return nil, false, nil
		}
		iso := filepath.Join(home, ".local", "state", "magpie-family-homes", key)
		tok := filepath.Join(iso, ".gemini", "antigravity-cli", "antigravity-oauth-token")
		if _, err1 := os.Stat(tok); err1 != nil {
			if _, err2 := os.Stat(tok + "-unified"); err2 != nil {
				return nil, false, nil
			}
		}
		bin, err := exec.LookPath("agy")
		if err != nil {
			candidate := filepath.Join(home, ".local", "bin", "agy")
			if _, statErr := os.Stat(candidate); statErr != nil {
				return nil, false, nil
			}
			bin = candidate
		}
		runCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		cmd := proc.CommandContext(runCtx, bin, "usage", "--output-format", "json")
		env := make([]string, 0, len(os.Environ())+3)
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "DBUS_SESSION_BUS_ADDRESS=") ||
				strings.HasPrefix(kv, "XDG_CONFIG_HOME=") || strings.HasPrefix(kv, "XDG_DATA_HOME=") {
				continue
			}
			env = append(env, kv)
		}
		env = append(env, "HOME="+iso, "XDG_CONFIG_HOME="+filepath.Join(iso, ".config"), "XDG_DATA_HOME="+filepath.Join(iso, ".local", "share"))
		cmd.Env = env
		out, err := cmd.Output()
		if err != nil {
			return nil, true, err
		}
		items, parseErr := ParseAgyUsageJSON(email, out, time.Now())
		if parseErr != nil {
			return nil, true, parseErr
		}
		return items, true, nil
	default:
		return nil, false, nil
	}
}

// HasLocalQuotaSources reports whether this computer has any official local
// quota reader (Orca CLI/readings or local/WSL official agy). A headless VPS
// returns false so it never consumes remote refresh requests meant for the PC.
var HasLocalQuotaSources = defaultHasLocalQuotaSources

func defaultHasLocalQuotaSources() bool {
	if _, err := exec.LookPath("orca"); err == nil {
		return true
	}
	if p := orcaReadingsFilePath(); p != "" {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	if runtime.GOOS == "windows" {
		if _, err := exec.LookPath("wsl.exe"); err == nil {
			return true
		}
	}
	if runtime.GOOS == "linux" {
		if _, err := exec.LookPath("agy"); err == nil {
			return true
		}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if _, err := os.Stat(filepath.Join(home, ".local", "state", "magpie-family-homes")); err == nil {
				return true
			}
		}
	}
	return false
}

// RefreshAllQuotas refreshes every bound family owner's quota using official
// isolated `agy usage --output-format json` first and falling back gracefully
// to local official Orca readings when an owner has not yet completed the
// one-time isolated official sign-in. Only numeric quota snapshots and status
// summaries are uploaded to the family-usage server.
func RefreshAllQuotas(ctx context.Context) (RefreshAllResult, error) {
	result := RefreshAllResult{Families: []FamilyRefreshItem{}}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if !HasLocalQuotaSources() {
		return result, ErrNoQuota
	}
	client, err := family.Load()
	if err != nil || !client.CanAdmin() {
		return result, family.ErrDenied
	}
	book, err := family.Admin(ctx, "", "", family.AdminRequest{Action: "list", LedgerOnly: true})
	if err != nil {
		return result, err
	}
	fallbackReadings, _, _ := ReadLocalQuotas(ctx)
	byEmail := map[string][]LocalAccountQuota{}
	for _, item := range fallbackReadings {
		k := strings.ToLower(strings.TrimSpace(item.Email))
		byEmail[k] = append(byEmail[k], item)
	}

	nowMS := time.Now().UnixMilli()
	var snapshots []family.QuotaSnapshot
	statuses := map[string]family.FamilyRefreshStatus{}

	for _, fam := range book.Families {
		owner := strings.ToLower(strings.TrimSpace(book.Owners[fam]))
		if owner == "" {
			result.Families = append(result.Families, FamilyRefreshItem{
				Family:  fam,
				Mode:    "no-owner",
				Message: "未绑定主号邮箱",
			})
			continue
		}
		liveItems, signedIn, reused, readAt, liveErr := refreshOwnerQuota(ctx, owner, time.Now())
		if signedIn && liveErr == nil && len(liveItems) > 0 {
			for _, item := range liveItems {
				used := item.Used
				snapshots = append(snapshots, family.QuotaSnapshot{
					Family:       fam,
					Pool:         item.Pool,
					Used:         &used,
					Reset:        item.Reset,
					Read:         item.Read,
					SessionUsed:  item.SessionUsed,
					SessionReset: item.SessionReset,
					Source:       "agy-live",
				})
			}
			msg := "已通过隔离官方 AGY 实时刷新"
			updatedAt := nowMS
			cooldown := false
			var cooldownUntil int64
			if reused {
				msg = "防风控冷却期内复用本地新鲜官方读数"
				if !readAt.IsZero() {
					updatedAt = readAt.UnixMilli()
					cooldown = true
					cooldownUntil = readAt.Add(provider.LocalAgyManualCooldown).UnixMilli()
				}
			}
			statuses[fam] = family.FamilyRefreshStatus{
				Mode:          "live-agy",
				Source:        "agy-live",
				UpdatedAt:     updatedAt,
				Cooldown:      cooldown,
				CooldownUntil: cooldownUntil,
				Message:       msg,
			}
			result.LiveCount++
			result.Families = append(result.Families, FamilyRefreshItem{
				Family:  fam,
				Owner:   owner,
				Mode:    "live-agy",
				Source:  "agy-live",
				Pools:   len(liveItems),
				Message: msg,
			})
			continue
		}

		cached := byEmail[owner]
		if len(cached) > 0 {
			var newest int64
			src := cached[0].Source
			if src == "" {
				src = "orca"
			}
			for _, item := range cached {
				if item.Read > newest {
					newest = item.Read
				}
				used := item.Used
				snapshots = append(snapshots, family.QuotaSnapshot{
					Family:       fam,
					Pool:         item.Pool,
					Used:         &used,
					Reset:        item.Reset,
					Read:         item.Read,
					SessionUsed:  item.SessionUsed,
					SessionReset: item.SessionReset,
					Source:       item.Source,
				})
			}
			msg := "暂用 Orca 缓存（待执行一次本机官方隔离登录）"
			if signedIn && liveErr != nil {
				msg = "官方隔离刷新失败，暂用 Orca 缓存"
			}
			needsLogin := !signedIn
			statuses[fam] = family.FamilyRefreshStatus{
				Mode:       "orca-cache",
				Source:     src,
				UpdatedAt:  newest,
				NeedsLogin: needsLogin,
				Message:    msg,
			}
			result.CachedCount++
			if needsLogin {
				result.NeedsLoginCount++
			}
			result.Families = append(result.Families, FamilyRefreshItem{
				Family:     fam,
				Owner:      owner,
				Mode:       "orca-cache",
				Source:     src,
				Pools:      len(cached),
				NeedsLogin: needsLogin,
				Message:    msg,
			})
			continue
		}

		msg := "待执行一次本机官方隔离登录以启用实时刷新"
		mode := "needs-login"
		if signedIn && liveErr != nil {
			msg = "官方隔离刷新失败且无 Orca 缓存"
			mode = "error"
		}
		statuses[fam] = family.FamilyRefreshStatus{
			Mode:       mode,
			UpdatedAt:  nowMS,
			NeedsLogin: !signedIn,
			Message:    msg,
		}
		if !signedIn {
			result.NeedsLoginCount++
		}
		result.Families = append(result.Families, FamilyRefreshItem{
			Family:     fam,
			Owner:      owner,
			Mode:       mode,
			NeedsLogin: !signedIn,
			Message:    msg,
		})
	}

	if len(snapshots) == 0 && len(statuses) == 0 {
		result.OK = true
		result.Message = "暂无绑定主号的家庭组"
		return result, nil
	}
	if _, err := family.Admin(ctx, "", "", family.AdminRequest{
		Action:          "quota-snapshot",
		LedgerOnly:      true,
		QuotaSnapshots:  snapshots,
		RefreshStatuses: statuses,
	}); err != nil {
		return result, err
	}
	result.OK = true
	result.Synced = len(snapshots)
	result.CompletedAt = nowMS
	total := result.LiveCount + result.CachedCount
	parts := []string{}
	if result.LiveCount > 0 {
		parts = append(parts, fmt.Sprintf("%d 组官方 AGY 直刷", result.LiveCount))
	}
	if result.CachedCount > 0 {
		parts = append(parts, fmt.Sprintf("%d 组 Orca 读数", result.CachedCount))
	}
	if len(parts) > 0 {
		result.Message = fmt.Sprintf("已同步 %d/%d 家庭（%s）", total, len(book.Families), strings.Join(parts, " · "))
	} else {
		result.Message = "待执行本机官方隔离登录"
	}
	slices.SortFunc(result.Families, func(a, b FamilyRefreshItem) int {
		return strings.Compare(a.Family, b.Family)
	})
	return result, nil
}
