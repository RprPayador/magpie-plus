package local

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/family"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/usage"
)

var (
	ErrNoQuota      = errors.New("family: no eligible weekly allowance")
	ErrPartialQuota = errors.New("family: one or more weekly allowances expired")
)

func send(ctx context.Context, client family.Client, now time.Time, identity func() string, cards func(string, time.Time) []provider.SubscriptionQuota) error {
	login := identity()
	if login == "" {
		return family.ErrDenied
	}
	permit, err := client.Check(ctx, login, now)
	if err != nil {
		return err
	}
	snap, hasExpiredPool := collectDetailed(permit, login, now, cards(login, now))
	if len(snap.Windows) == 0 {
		return ErrNoQuota
	}
	fresh, err := client.Check(ctx, identity(), now)
	if err != nil {
		return err
	}
	if fresh != permit || !permit.Matches(identity(), now) {
		return family.ErrDenied
	}
	if err := client.UploadIfEnrolled(ctx, snap); err != nil {
		return err
	}
	if hasExpiredPool {
		return ErrPartialQuota
	}
	return nil
}

// cardsNeedAutoRefresh reports whether the cached AGY cards for login are
// missing, older than maxAge, or contain any weekly pool window whose reset
// boundary has already passed (!now.Before(reset)).
func cardsNeedAutoRefresh(cards []provider.SubscriptionQuota, login string, since, now time.Time, maxAge time.Duration) bool {
	if login == "" {
		return false
	}
	var best *provider.SubscriptionQuota
	var bestRead time.Time
	for i := range cards {
		card := cards[i]
		if card.Error != "" || card.From != "" || card.GatewayKey != nil || !strings.EqualFold(card.User, login) {
			continue
		}
		readAt := card.ReadAt
		if card.AsOf != nil {
			readAt = card.AsOf
		}
		if readAt == nil || readAt.IsZero() || readAt.After(now) || readAt.Before(since) {
			continue
		}
		if best == nil || readAt.After(bestRead) {
			c := card
			c.Windows = slices.Clone(card.Windows)
			best = &c
			bestRead = *readAt
		} else if readAt.Equal(bestRead) {
			best.Windows = append(best.Windows, card.Windows...)
		}
	}
	if best == nil {
		return true
	}
	if maxAge > 0 && now.Sub(bestRead) > maxAge {
		return true
	}
	hasEligible := false
	for _, quota := range best.Windows {
		if !quota.PoolWindow() || provider.WindowSpan(quota) != family.Week || !quota.HasMeasuredShare() {
			continue
		}
		start, reset, ok := quota.Bounds(bestRead)
		if !ok || start.After(bestRead) {
			continue
		}
		if !now.Before(reset) {
			return true
		}
		hasEligible = true
	}
	return !hasEligible
}

func poolID(name string) string {
	switch name {
	case "Gemini", "Claude & GPT", "Claude", "GPT":
		return name
	}
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(name))))
	return hex.EncodeToString(sum[:8])
}

func sum(costs []usage.AgyCost, pool string, start, end, read int64) (family.Amount, float64, int64) {
	total, cut, last, _ := sumWithBuckets(costs, pool, start, end, read, false)
	return total, cut, last
}

func sumWithBuckets(costs []usage.AgyCost, pool string, start, end, read int64, withBuckets bool) (family.Amount, float64, int64, []family.UsageBucket) {
	var total, cut family.Amount
	var last int64
	var byBucket map[int64]family.UsageBucket
	if withBuckets {
		byBucket = map[int64]family.UsageBucket{}
	}
	for _, cost := range costs {
		at := cost.Time.UnixMilli()
		if at < start || at >= end {
			continue
		}
		if cost.Pool == "" {
			total.Overlap = true
		}
		if cost.Pool != pool {
			continue
		}
		last = max(last, at)
		total.Overlap = total.Overlap || cost.Uncertain || cost.Overlap
		if cost.Unpriced {
			total.Unpriced++
		}
		total.Input += cost.Input
		total.Output += cost.Output
		total.Cache += cost.Cache
		total.InputTokens += cost.InputTokens
		total.OutputTokens += cost.OutputTokens
		total.CacheTokens += cost.CacheTokens
		if withBuckets {
			sec := cost.Time.Unix()
			if sec > 0 {
				bAt := sec - (sec % family.BucketSeconds)
				b := byBucket[bAt]
				b.At = bAt
				b.Input += cost.Input
				b.Output += cost.Output
				b.Cache += cost.Cache
				b.InputTokens += cost.InputTokens
				b.OutputTokens += cost.OutputTokens
				b.CacheTokens += cost.CacheTokens
				byBucket[bAt] = b
			}
		}
		part := family.Amount{
			Input:        cost.Input,
			Output:       cost.Output,
			Cache:        cost.Cache,
			InputTokens:  cost.InputTokens,
			OutputTokens: cost.OutputTokens,
			CacheTokens:  cost.CacheTokens,
			Unpriced:     boolInt(cost.Unpriced),
		}
		part.Incomplete = cost.Uncertain || cost.Overlap
		modelName := strings.TrimSpace(cost.Model)
		if modelName == "" && cost.Unpriced {
			modelName = "unknown"
		}
		total.Models = appendModel(total.Models, modelName, part)
		if at <= read {
			cut.Input += cost.Input
			cut.Output += cost.Output
			cut.Cache += cost.Cache
			cut.InputTokens += cost.InputTokens
			cut.OutputTokens += cost.OutputTokens
			cut.CacheTokens += cost.CacheTokens
			cut.Models = appendModel(cut.Models, modelName, part)
		}
	}
	total.Incomplete = total.Overlap
	var buckets []family.UsageBucket
	if len(byBucket) > 0 {
		buckets = make([]family.UsageBucket, 0, len(byBucket))
		for _, b := range byBucket {
			if b.USD() > 0 || b.TotalTokens() > 0 {
				buckets = append(buckets, b)
			}
		}
		slices.SortFunc(buckets, func(left, right family.UsageBucket) int {
			return cmp.Compare(left.At, right.At)
		})
	}
	return total, cut.USD(), last, buckets
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func appendModel(models []family.ModelAmount, name string, part family.Amount) []family.ModelAmount {
	if name == "" || part.USD() == 0 && part.TotalTokens() == 0 && part.Unpriced == 0 {
		return models
	}
	for index := range models {
		if models[index].Model == name {
			models[index].Input += part.Input
			models[index].Output += part.Output
			models[index].Cache += part.Cache
			models[index].InputTokens += part.InputTokens
			models[index].OutputTokens += part.OutputTokens
			models[index].CacheTokens += part.CacheTokens
			models[index].Unpriced += part.Unpriced
			models[index].Incomplete = models[index].Incomplete || part.Incomplete
			models[index].Overlap = models[index].Overlap || part.Overlap
			return models
		}
	}
	return append(models, family.ModelAmount{Model: name, Amount: part})
}

func previousStart(histories []provider.QuotaHistory, card provider.SubscriptionQuota, quota provider.QuotaWindow, start time.Time) time.Time {
	for _, history := range histories {
		if history.Provider != card.Provider || !strings.EqualFold(history.User, card.User) {
			continue
		}
		for _, line := range history.Lines {
			if line.Name != quota.LineName() {
				continue
			}
			for _, point := range slices.Backward(line.Points) {
				if !point.At.Before(start) || point.ResetsAt == nil || point.ResetsAt.Before(start) {
					continue
				}
				before := point.ResetsAt.Add(-family.Week)
				if !before.After(point.At) && point.At.Before(*point.ResetsAt) {
					return before
				}
			}
		}
	}
	return time.Time{}
}

func recovered(histories []provider.QuotaHistory, card provider.SubscriptionQuota, quota provider.QuotaWindow, reset, since time.Time) bool {
	for _, history := range histories {
		if history.Provider != card.Provider || !strings.EqualFold(history.User, card.User) {
			continue
		}
		for _, line := range history.Lines {
			if line.Name != quota.LineName() {
				continue
			}
			left := 100.0
			for _, point := range line.Points {
				if point.ResetsAt == nil || point.ResetsAt.Unix() != reset.Unix() || point.At.Before(since) || point.At.Before(reset.Add(-family.Week)) || point.At.After(*card.ReadAt) {
					continue
				}
				if point.Left > left+1e-6 {
					return true
				}
				left = point.Left
			}
			return 100-quota.Used > left+.005
		}
	}
	return false
}

func Collect(permit family.Permit, login string, now time.Time, cards []provider.SubscriptionQuota) family.Snapshot {
	snap, _ := collectDetailed(permit, login, now, cards)
	return snap
}

func collectDetailed(permit family.Permit, login string, now time.Time, cards []provider.SubscriptionQuota) (family.Snapshot, bool) {
	snap := family.NewSnapshot(now)
	if len(cards) == 0 || !permit.Matches(login, now) {
		return snap, false
	}
	snap.Binding = family.LoginBinding(login)
	snap.PermitBinding = permit.Binding()
	since := time.UnixMilli(permit.UsageFrom())
	costs, local := usage.OwnAgyUsage(since, now, cards, login)
	histories := provider.QuotaHistories(since, "", login)
	windows := map[string]family.Window{}
	expiredPools := map[string]bool{}
	for _, card := range local {
		if card.Error != "" || card.ReadAt == nil || card.ReadAt.Before(since) {
			continue
		}
		code := permit.Code
		read := card.ReadAt.UnixMilli()
		for _, quota := range card.Windows {
			if !quota.PoolWindow() || provider.WindowSpan(quota) != family.Week || !quota.HasMeasuredShare() {
				continue
			}
			start, reset, ok := quota.Bounds(*card.ReadAt)
			if !ok || start.After(*card.ReadAt) {
				continue
			}
			if !now.Before(reset) {
				expiredPools[quota.Pool] = true
				continue
			}
			name := quota.Pool
			entry, exists := windows[name]
			if !slices.Contains(entry.Codes, code) {
				entry.Codes = append(entry.Codes, code)
			}
			if exists && (entry.Reset != reset.UnixMilli() || entry.Read == read && *entry.Used != quota.Used ||
				entry.Read < read && *entry.Used > quota.Used+5 || entry.Read > read && quota.Used > *entry.Used+5) {
				entry.Conflict = true
			}
			if read > entry.Read {
				entry.Pool, entry.Read, entry.Reset, entry.Used = poolID(name), read, reset.UnixMilli(), &quota.Used
				entry.Recovered = recovered(histories, card, quota, reset, since)
				entry.Amount, entry.AtRead, entry.Last, entry.Buckets = sumWithBuckets(costs, name, start.UnixMilli(), snap.At+1, read, true)
				entry.Incomplete = entry.Incomplete || start.Before(since)
				entry.Previous = nil
				for end := start; len(entry.Previous) < 4; {
					previous := previousStart(histories, card, quota, end)
					if previous.Before(since) || !previous.Before(end) {
						break
					}
					amount, _, _ := sum(costs, name, previous.UnixMilli(), end.UnixMilli(), 0)
					entry.Previous = append(entry.Previous, family.Closed{Start: previous.UnixMilli(), End: end.UnixMilli(), Amount: amount})
					end = previous
				}
			}
			windows[name] = entry
		}
	}
	for _, name := range slices.Sorted(maps.Keys(windows)) {
		snap.Windows = append(snap.Windows, windows[name])
	}
	hasExpiredPool := false
	for name := range expiredPools {
		if _, covered := windows[name]; !covered {
			hasExpiredPool = true
			break
		}
	}
	return snap, hasExpiredPool
}
