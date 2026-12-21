package local

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/appdir"
	"github.com/yetone/magpie/internal/family"
	"github.com/yetone/magpie/internal/proc"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/steady"
)

type LocalAccountQuota struct {
	Email        string
	Pool         string
	Used         float64
	Reset        int64
	Read         int64
	SessionUsed  *float64
	SessionReset int64
	Source       string
}

type OrcaSyncResult struct {
	OK              bool     `json:"ok"`
	Synced          int      `json:"synced"`
	MatchedFamilies []string `json:"matchedFamilies"`
	SkippedFamilies []string `json:"skippedFamilies"`
	Source          string   `json:"source,omitempty"`
}

var runOrcaAccountList = func(ctx context.Context) ([]byte, error) {
	runCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	return proc.CommandContext(runCtx, "orca", "account", "list", "--json").Output()
}

var orcaReadingsFilePath = func() string {
	dir, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(dir) {
		return ""
	}
	return filepath.Join(dir, "orca", "orca-usage-readings.json")
}

type orcaAccountListPayload struct {
	OK     bool `json:"ok"`
	Result struct {
		RateLimits struct {
			Antigravity         *orcaRateLimit        `json:"antigravity"`
			AntigravityAccounts []orcaAccountSnapshot `json:"antigravityAccounts"`
		} `json:"rateLimits"`
		Antigravity struct {
			Accounts []struct {
				ID    string `json:"id"`
				Email string `json:"email"`
			} `json:"accounts"`
			CurrentAccount *struct {
				Email string `json:"email"`
			} `json:"currentAccount"`
		} `json:"antigravity"`
	} `json:"result"`
}

type orcaAccountSnapshot struct {
	AccountID  string         `json:"accountId"`
	Email      string         `json:"email"`
	Active     bool           `json:"active"`
	RateLimits *orcaRateLimit `json:"rateLimits"`
}

type orcaRateLimit struct {
	Status        string       `json:"status"`
	UpdatedAt     int64        `json:"updatedAt"`
	Session       *orcaWindow  `json:"session"`
	Weekly        *orcaWindow  `json:"weekly"`
	Buckets       []orcaBucket `json:"buckets"`
	UsageMetadata *struct {
		Account *struct {
			ID    string `json:"id"`
			Email string `json:"email"`
		} `json:"account"`
	} `json:"usageMetadata"`
}

type orcaWindow struct {
	UsedPercent   float64 `json:"usedPercent"`
	WindowMinutes int     `json:"windowMinutes"`
	ResetsAt      *int64  `json:"resetsAt"`
}

type orcaBucket struct {
	ID            string  `json:"id"`
	Group         string  `json:"group"`
	UsedPercent   float64 `json:"usedPercent"`
	WindowMinutes int     `json:"windowMinutes"`
	ResetsAt      *int64  `json:"resetsAt"`
}

func orcaBucketPoolAndKind(id, group string, windowMinutes int) (pool string, isSession bool) {
	lowerID := strings.ToLower(strings.TrimSpace(id))
	switch {
	case strings.Contains(lowerID, "gemini"):
		pool = "Gemini"
	case strings.Contains(lowerID, "3p") || strings.Contains(lowerID, "claude") || strings.Contains(lowerID, "gpt"):
		pool = "Claude & GPT"
	default:
		pool = family.NormalizePoolName(group)
	}
	isSession = strings.Contains(lowerID, "5h") || (windowMinutes > 0 && windowMinutes <= 600)
	return pool, isSession
}

func extractOrcaRateLimit(email string, rl *orcaRateLimit, source string) []LocalAccountQuota {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || rl == nil || rl.Status != "ok" || rl.UpdatedAt <= 0 {
		return nil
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
	for _, b := range rl.Buckets {
		pool, isSession := orcaBucketPoolAndKind(b.ID, b.Group, b.WindowMinutes)
		if pool == "" {
			continue
		}
		acc := getAcc(pool)
		var reset int64
		if b.ResetsAt != nil && *b.ResetsAt > 0 {
			reset = *b.ResetsAt
		}
		if isSession {
			v := b.UsedPercent
			acc.sessionUsed = &v
			acc.sessionReset = reset
		} else {
			acc.hasWeekly = true
			acc.used = b.UsedPercent
			acc.reset = reset
		}
	}
	if len(byPool) == 0 && rl.Weekly != nil {
		acc := getAcc("Gemini")
		acc.hasWeekly = true
		acc.used = rl.Weekly.UsedPercent
		if rl.Weekly.ResetsAt != nil && *rl.Weekly.ResetsAt > 0 {
			acc.reset = *rl.Weekly.ResetsAt
		}
		if rl.Session != nil {
			v := rl.Session.UsedPercent
			acc.sessionUsed = &v
			if rl.Session.ResetsAt != nil && *rl.Session.ResetsAt > 0 {
				acc.sessionReset = *rl.Session.ResetsAt
			}
		}
	}
	out := make([]LocalAccountQuota, 0, len(byPool))
	for _, pool := range slices.Sorted(maps.Keys(byPool)) {
		acc := byPool[pool]
		if !acc.hasWeekly {
			continue
		}
		out = append(out, LocalAccountQuota{
			Email:        email,
			Pool:         pool,
			Used:         acc.used,
			Reset:        acc.reset,
			Read:         rl.UpdatedAt,
			SessionUsed:  acc.sessionUsed,
			SessionReset: acc.sessionReset,
			Source:       source,
		})
	}
	return out
}

func parseOrcaAccountList(raw []byte) ([]LocalAccountQuota, map[string]string, error) {
	var payload orcaAccountListPayload
	if err := json.Unmarshal(raw, &payload); err != nil || !payload.OK {
		return nil, nil, errors.New("invalid orca account list output")
	}
	idEmails := map[string]string{}
	for _, acc := range payload.Result.Antigravity.Accounts {
		if acc.ID != "" && acc.Email != "" {
			idEmails[acc.ID] = strings.ToLower(strings.TrimSpace(acc.Email))
		}
	}
	merged := map[string]LocalAccountQuota{}
	add := func(items []LocalAccountQuota) {
		for _, item := range items {
			key := item.Email + "\x00" + item.Pool
			if prev, exists := merged[key]; exists && prev.Read > item.Read {
				continue
			}
			merged[key] = item
		}
	}
	for _, acc := range payload.Result.RateLimits.AntigravityAccounts {
		if acc.AccountID != "" && acc.Email != "" {
			idEmails[acc.AccountID] = strings.ToLower(strings.TrimSpace(acc.Email))
		}
		add(extractOrcaRateLimit(acc.Email, acc.RateLimits, "orca"))
	}
	if active := payload.Result.RateLimits.Antigravity; active != nil {
		email := ""
		if active.UsageMetadata != nil && active.UsageMetadata.Account != nil {
			email = active.UsageMetadata.Account.Email
		}
		if email == "" && payload.Result.Antigravity.CurrentAccount != nil {
			email = payload.Result.Antigravity.CurrentAccount.Email
		}
		add(extractOrcaRateLimit(email, active, "orca"))
	}
	out := make([]LocalAccountQuota, 0, len(merged))
	for _, k := range slices.Sorted(maps.Keys(merged)) {
		out = append(out, merged[k])
	}
	return out, idEmails, nil
}

func orcaAccountEmailCachePath() string {
	home, err := appdir.Home()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".magpie-orca-accounts.json")
}

func saveOrcaAccountEmails(idEmails map[string]string) {
	path := orcaAccountEmailCachePath()
	if path == "" || len(idEmails) == 0 {
		return
	}
	raw, err := json.Marshal(idEmails)
	if err != nil {
		return
	}
	_ = steady.WriteFile(path, raw, 0600)
}

func loadOrcaAccountEmails() map[string]string {
	path := orcaAccountEmailCachePath()
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out map[string]string
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out
}

func parseOrcaReadingsFile(raw []byte, idEmails map[string]string) []LocalAccountQuota {
	if len(idEmails) == 0 {
		return nil
	}
	var doc struct {
		Version int `json:"version"`
		Series  map[string]struct {
			WindowMinutes int         `json:"windowMinutes"`
			Points        [][]float64 `json:"points"`
		} `json:"series"`
	}
	// Points have nullable 3rd element ([ts, used, reset|null]), decode with []*float64
	var rawDoc struct {
		Series map[string]struct {
			WindowMinutes int          `json:"windowMinutes"`
			Points        [][]*float64 `json:"points"`
		} `json:"series"`
	}
	_ = doc
	if json.Unmarshal(raw, &rawDoc) != nil {
		return nil
	}
	type poolAcc struct {
		email        string
		pool         string
		hasWeekly    bool
		used         float64
		reset        int64
		read         int64
		sessionUsed  *float64
		sessionReset int64
	}
	byKey := map[string]*poolAcc{}
	for key, series := range rawDoc.Series {
		parts := strings.Split(key, "|")
		if len(parts) != 4 || parts[0] != "local" || parts[1] != "antigravity" || len(series.Points) == 0 {
			continue
		}
		accountID, bucketID := parts[2], parts[3]
		email := idEmails[accountID]
		if email == "" {
			continue
		}
		last := series.Points[len(series.Points)-1]
		if len(last) < 2 || last[0] == nil || last[1] == nil {
			continue
		}
		tsMS := int64(*last[0]) * 1000
		used := *last[1]
		var resetMS int64
		if len(last) >= 3 && last[2] != nil && *last[2] > 0 {
			resetMS = int64(*last[2]) * 1000
		}
		pool, isSession := orcaBucketPoolAndKind(bucketID, "", series.WindowMinutes)
		if pool == "" {
			continue
		}
		accKey := email + "\x00" + pool
		acc := byKey[accKey]
		if acc == nil {
			acc = &poolAcc{email: email, pool: pool}
			byKey[accKey] = acc
		}
		if isSession {
			v := used
			acc.sessionUsed = &v
			acc.sessionReset = resetMS
			if tsMS > acc.read {
				acc.read = tsMS
			}
		} else {
			acc.hasWeekly = true
			acc.used = used
			acc.reset = resetMS
			if tsMS > acc.read {
				acc.read = tsMS
			}
		}
	}
	out := make([]LocalAccountQuota, 0, len(byKey))
	for _, k := range slices.Sorted(maps.Keys(byKey)) {
		acc := byKey[k]
		if !acc.hasWeekly || acc.read <= 0 {
			continue
		}
		out = append(out, LocalAccountQuota{
			Email:        acc.email,
			Pool:         acc.pool,
			Used:         acc.used,
			Reset:        acc.reset,
			Read:         acc.read,
			SessionUsed:  acc.sessionUsed,
			SessionReset: acc.sessionReset,
			Source:       "orca",
		})
	}
	return out
}

func ReadLocalQuotas(ctx context.Context) ([]LocalAccountQuota, string, error) {
	merged := map[string]LocalAccountQuota{}
	add := func(items []LocalAccountQuota) {
		for _, item := range items {
			key := item.Email + "\x00" + item.Pool
			if prev, exists := merged[key]; exists && prev.Read > item.Read {
				continue
			}
			merged[key] = item
		}
	}
	source := ""
	if raw, err := runOrcaAccountList(ctx); err == nil {
		if items, idEmails, parseErr := parseOrcaAccountList(raw); parseErr == nil {
			saveOrcaAccountEmails(idEmails)
			add(items)
			if len(items) > 0 {
				source = "orca"
			}
		}
	}
	if len(merged) == 0 {
		if path := orcaReadingsFilePath(); path != "" {
			if raw, err := os.ReadFile(path); err == nil {
				items := parseOrcaReadingsFile(raw, loadOrcaAccountEmails())
				add(items)
				if len(items) > 0 {
					source = "orca-cache"
				}
			}
		}
	}
	// Supplement with Magpie's own official local agy-cli cached cards if newer
	if login := provider.ActiveAgyLogin(); login != "" {
		now := time.Now()
		for _, card := range provider.CachedAgyCards(login, now) {
			if card.Error != "" || card.ReadAt == nil || !strings.EqualFold(card.User, login) {
				continue
			}
			readMS := card.ReadAt.UnixMilli()
			for _, w := range card.Windows {
				if !w.PoolWindow() || provider.WindowSpan(w) != family.Week || !w.HasMeasuredShare() {
					continue
				}
				_, reset, ok := w.Bounds(*card.ReadAt)
				if !ok {
					continue
				}
				pool := family.NormalizePoolName(w.Pool)
				if pool == "" {
					continue
				}
				item := LocalAccountQuota{
					Email:  strings.ToLower(strings.TrimSpace(login)),
					Pool:   pool,
					Used:   w.Used,
					Reset:  reset.UnixMilli(),
					Read:   readMS,
					Source: "agy-cli",
				}
				key := item.Email + "\x00" + item.Pool
				if prev, exists := merged[key]; !exists || item.Read > prev.Read {
					if exists && prev.SessionUsed != nil {
						item.SessionUsed = prev.SessionUsed
						item.SessionReset = prev.SessionReset
					}
					merged[key] = item
					if source == "" {
						source = "agy-cli"
					}
				}
			}
		}
	}
	if len(merged) == 0 {
		return nil, "", ErrNoQuota
	}
	out := make([]LocalAccountQuota, 0, len(merged))
	for _, k := range slices.Sorted(maps.Keys(merged)) {
		out = append(out, merged[k])
	}
	return out, source, nil
}

func SyncOrcaQuotas(ctx context.Context) (OrcaSyncResult, error) {
	result := OrcaSyncResult{MatchedFamilies: []string{}, SkippedFamilies: []string{}}
	client, err := family.Load()
	if err != nil || !client.CanAdmin() {
		return result, family.ErrDenied
	}
	book, err := family.Admin(ctx, "", "", family.AdminRequest{Action: "list", LedgerOnly: true})
	if err != nil {
		return result, err
	}
	readings, source, err := ReadLocalQuotas(ctx)
	if err != nil {
		return result, err
	}
	result.Source = source
	byEmail := map[string][]LocalAccountQuota{}
	for _, item := range readings {
		byEmail[strings.ToLower(item.Email)] = append(byEmail[strings.ToLower(item.Email)], item)
	}
	var snapshots []family.QuotaSnapshot
	for _, fam := range book.Families {
		owner := strings.ToLower(strings.TrimSpace(book.Owners[fam]))
		if owner == "" {
			result.SkippedFamilies = append(result.SkippedFamilies, fam)
			continue
		}
		items := byEmail[owner]
		if len(items) == 0 {
			result.SkippedFamilies = append(result.SkippedFamilies, fam)
			continue
		}
		result.MatchedFamilies = append(result.MatchedFamilies, fam)
		for _, item := range items {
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
	}
	if len(snapshots) == 0 {
		result.OK = true
		return result, nil
	}
	if _, err := family.Admin(ctx, "", "", family.AdminRequest{
		Action:         "quota-snapshot",
		LedgerOnly:     true,
		QuotaSnapshots: snapshots,
	}); err != nil {
		return result, err
	}
	result.OK = true
	result.Synced = len(snapshots)
	return result, nil
}
