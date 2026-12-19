package provider

import (
	"context"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/proc"
	"github.com/yetone/magpie/internal/settings"
)

func AgyProcessIDs(ctx context.Context, desktop, cli bool) ([]int, error) {
	var ids []int
	for _, target := range []struct {
		enabled bool
		prefix  string
		kind    string
	}{{desktop, "antigravity", "app"}, {cli, "agy", "agy"}} {
		if !target.enabled {
			continue
		}
		processes, err := proc.List(ctx, target.prefix)
		if err != nil {
			return nil, err
		}
		for _, process := range processes {
			if agyProcKind(process.Args) == target.kind {
				ids = append(ids, process.PID)
			}
		}
	}
	slices.Sort(ids)
	return ids, nil
}

func CachedAgyCards(login string, now time.Time) []SubscriptionQuota {
	if login == "" || settings.AccountDiscoveryOff() {
		return nil
	}
	var cards []SubscriptionQuota
	lastQuotas.Lock()
	defer lastQuotas.Unlock()
	lastQuotas.load()
	for _, id := range []string{"antigravity", "agy-cli", "agy-cli-plugin"} {
		card, ok := lastQuotas.reported(id + "/" + strings.ToLower(login))
		if !ok || card.Provider != id || !strings.EqualFold(card.User, login) || card.From != "" ||
			card.ProxyEnabled != nil || card.ProxyFrom != "" || card.GatewayKey != nil || card.AsOf.After(now) {
			continue
		}
		cards = append(cards, card)
	}
	return cards
}

func (window QuotaWindow) HasMeasuredShare() bool {
	return !window.noShare && !window.Text && !window.Unlimited && window.Balance == nil && window.Used >= 0 && window.Used <= 100
}

func ActiveAgyLogin() string {
	if settings.AccountDiscoveryOff() {
		return ""
	}
	for _, key := range agyEnvSignIns {
		if os.Getenv(key) != "" {
			return ""
		}
	}
	store, err := antigravityKeyringHere()
	if err != nil {
		return ""
	}
	raw, err := store.Read()
	if err != nil {
		return ""
	}
	login, err := agyParse(raw)
	if err != nil || strings.TrimSpace(login.refreshToken()) == "" {
		return ""
	}
	email := strings.ToLower(strings.TrimSpace(login.Email))
	if login.IDToken != "" && !strings.EqualFold(claimString(jwtClaims(login.IDToken), "email"), email) {
		return ""
	}
	return email
}
