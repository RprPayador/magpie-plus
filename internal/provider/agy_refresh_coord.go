package provider

import (
	"context"
	"strings"
	"sync"
	"time"
)

// LocalAgyManualCooldown is the minimum per-account cooldown window between
// external `agy usage` invocations across personal usage refresh, local family
// sync, and local batch refresh.
const LocalAgyManualCooldown = localAgyUsageTTL

type agyInFlightCall struct {
	done    chan struct{}
	windows []QuotaWindow
	readAt  time.Time
	asOf    *time.Time
	err     error
}

var agyRefreshCoord struct {
	mu       sync.Mutex
	lastRun  map[string]time.Time
	inFlight map[string]*agyInFlightCall
}

func normalizeAgyAccount(user string) string {
	return strings.ToLower(strings.TrimSpace(user))
}

// ResetAgyRefreshCoordinatorForTest clears in-memory per-account cooldown,
// singleflight, local cache, and auto-read tracking state for deterministic tests.
func ResetAgyRefreshCoordinatorForTest() {
	agyRefreshCoord.mu.Lock()
	agyRefreshCoord.lastRun = nil
	agyRefreshCoord.inFlight = nil
	agyRefreshCoord.mu.Unlock()

	resetLocalAgyUsageCache()

	agyAuto.Lock()
	agyAuto.tried = nil
	agyAuto.failed = nil
	agyAuto.busy = false
	agyAuto.Unlock()
}

// NoteAgyRefresh monotonically advances the unified per-account cooldown
// timestamp and aligns agyAuto.tried so automatic reads respect the same window.
func NoteAgyRefresh(user string, readAt time.Time) {
	key := normalizeAgyAccount(user)
	if key == "" || readAt.IsZero() {
		return
	}
	agyRefreshCoord.mu.Lock()
	if agyRefreshCoord.lastRun == nil {
		agyRefreshCoord.lastRun = map[string]time.Time{}
	}
	if readAt.After(agyRefreshCoord.lastRun[key]) {
		agyRefreshCoord.lastRun[key] = readAt
	}
	agyRefreshCoord.mu.Unlock()
	agyAutoAsked(key, readAt)
}

func coordLastRun(key string) time.Time {
	agyRefreshCoord.mu.Lock()
	defer agyRefreshCoord.mu.Unlock()
	return agyRefreshCoord.lastRun[key]
}

// FreshAgyQuotaCard returns the newest Antigravity reading for user from either
// the in-memory localAgyCache or quotas.json if its timestamp is within window
// of now (and not in the future).
func FreshAgyQuotaCard(user string, window time.Duration, now time.Time) (SubscriptionQuota, bool) {
	key := normalizeAgyAccount(user)
	if key == "" || window <= 0 {
		return SubscriptionQuota{}, false
	}
	var best SubscriptionQuota
	var bestAt time.Time
	found := false

	localAgyCache.mu.Lock()
	if entry, ok := localAgyCache.byUser[key]; ok && !entry.at.IsZero() && !entry.at.After(now) && now.Sub(entry.at) < window && len(entry.windows) > 0 {
		t := entry.at
		best = SubscriptionQuota{
			Provider: "antigravity",
			Name:     "Antigravity",
			User:     key,
			ReadAt:   &t,
			AsOf:     &t,
			Windows:  cloneLocalAgyWindows(entry.windows, now),
		}
		bestAt = entry.at
		found = true
	}
	localAgyCache.mu.Unlock()

	if card, cardAt, ok := freshDiskAgyCard(key, window, now); ok {
		if !found || cardAt.After(bestAt) {
			best = card
			bestAt = cardAt
			found = true
		}
	}
	return best, found
}

// freshDiskAgyCard returns the freshest persisted Antigravity/agy-cli card from
// quotas.json whose ReadAt/AsOf is within window of now.
func freshDiskAgyCard(normUser string, window time.Duration, now time.Time) (SubscriptionQuota, time.Time, bool) {
	if normUser == "" || window <= 0 {
		return SubscriptionQuota{}, time.Time{}, false
	}
	var best SubscriptionQuota
	var bestAt time.Time
	found := false

	lastQuotas.Lock()
	lastQuotas.load()
	for _, id := range []string{"antigravity", "agy-cli", "agy-cli-plugin"} {
		card, ok := lastQuotas.reported(id + "/" + normUser)
		if !ok || card.Error != "" || len(card.Windows) == 0 {
			continue
		}
		if card.From != "" || card.ProxyEnabled != nil || card.ProxyFrom != "" || card.GatewayKey != nil {
			continue
		}
		at := time.Time{}
		if card.ReadAt != nil && !card.ReadAt.IsZero() {
			at = *card.ReadAt
		} else if card.AsOf != nil && !card.AsOf.IsZero() {
			at = *card.AsOf
		}
		if at.IsZero() || at.After(now) || now.Sub(at) >= window {
			continue
		}
		if !found || at.After(bestAt) {
			card.Windows = cloneLocalAgyWindows(card.Windows, now)
			if card.ReadAt == nil {
				t := at
				card.ReadAt = &t
			}
			best = card
			bestAt = at
			found = true
		}
	}
	lastQuotas.Unlock()
	return best, bestAt, found
}

// AgyCooldownActive reports whether user has a recorded refresh or fresh
// Antigravity reading within window of now, returning the newest timestamp.
func AgyCooldownActive(user string, window time.Duration, now time.Time) (time.Time, bool) {
	key := normalizeAgyAccount(user)
	if key == "" || window <= 0 {
		return time.Time{}, false
	}
	var newest time.Time
	consider := func(at time.Time) {
		if !at.IsZero() && !at.After(now) && at.After(newest) {
			newest = at
		}
	}

	consider(coordLastRun(key))

	localAgyCache.mu.Lock()
	if entry, ok := localAgyCache.byUser[key]; ok {
		consider(entry.at)
	}
	localAgyCache.mu.Unlock()

	if _, diskAt, ok := freshDiskAgyCard(key, window, now); ok {
		consider(diskAt)
	}

	if !newest.IsZero() && now.Sub(newest) < window {
		return newest, true
	}
	return newest, false
}

// RecordAgyLiveQuota monotonically writes a fresh official agy-live reading
// into quotas.json (protected by quotas.json.lock), updates localAgyCache, and
// advances the unified per-account cooldown & agyAuto.tried state.
func RecordAgyLiveQuota(user string, windows []QuotaWindow, readAt time.Time) bool {
	key := normalizeAgyAccount(user)
	if key == "" || len(windows) == 0 || readAt.IsZero() {
		return false
	}
	t := readAt
	cloned := cloneLocalAgyWindows(windows, readAt)
	q := SubscriptionQuota{
		Provider: "antigravity",
		Name:     "Antigravity",
		User:     key,
		ReadAt:   &t,
		Windows:  cloned,
	}

	written := recordQuotaMonotonic("antigravity/"+key, q, readAt)

	localAgyCache.mu.Lock()
	if localAgyCache.byUser == nil {
		localAgyCache.byUser = map[string]localAgyCacheEntry{}
	}
	if prev, ok := localAgyCache.byUser[key]; !ok || !prev.at.After(readAt) {
		localAgyCache.byUser[key] = localAgyCacheEntry{
			windows: cloneLocalAgyWindows(cloned, readAt),
			at:      readAt,
		}
	}
	localAgyCache.mu.Unlock()

	NoteAgyRefresh(key, readAt)
	return written
}

func doLocalAgySingleflight(ctx context.Context, key string, now time.Time, execFn func(context.Context) ([]QuotaWindow, time.Time, error)) ([]QuotaWindow, time.Time, *time.Time, error) {
	agyRefreshCoord.mu.Lock()
	if call, ok := agyRefreshCoord.inFlight[key]; ok {
		agyRefreshCoord.mu.Unlock()
		select {
		case <-call.done:
			if call.err != nil {
				return nil, time.Time{}, nil, call.err
			}
			var asOf *time.Time
			if call.asOf != nil {
				t := *call.asOf
				asOf = &t
			}
			return cloneLocalAgyWindows(call.windows, localAgyUsageNow()), call.readAt, asOf, nil
		case <-ctx.Done():
			return nil, time.Time{}, nil, ctx.Err()
		}
	}

	if last := agyRefreshCoord.lastRun[key]; !last.IsZero() && !last.After(now) && now.Sub(last) < localAgyUsageTTL {
		agyRefreshCoord.mu.Unlock()
		if card, ok := FreshAgyQuotaCard(key, localAgyUsageTTL, now); ok {
			readAt := last
			if card.ReadAt != nil {
				readAt = *card.ReadAt
			} else if card.AsOf != nil {
				readAt = *card.AsOf
			}
			NoteAgyRefresh(key, readAt)
			return cloneLocalAgyWindows(card.Windows, now), readAt, card.AsOf, nil
		}
		agyRefreshCoord.mu.Lock()
		if call, ok := agyRefreshCoord.inFlight[key]; ok {
			agyRefreshCoord.mu.Unlock()
			select {
			case <-call.done:
				if call.err != nil {
					return nil, time.Time{}, nil, call.err
				}
				var asOf *time.Time
				if call.asOf != nil {
					t := *call.asOf
					asOf = &t
				}
				return cloneLocalAgyWindows(call.windows, localAgyUsageNow()), call.readAt, asOf, nil
			case <-ctx.Done():
				return nil, time.Time{}, nil, ctx.Err()
			}
		}
	}

	call := &agyInFlightCall{done: make(chan struct{})}
	if agyRefreshCoord.inFlight == nil {
		agyRefreshCoord.inFlight = map[string]*agyInFlightCall{}
	}
	agyRefreshCoord.inFlight[key] = call
	agyRefreshCoord.mu.Unlock()

	ws, readAt, err := execFn(ctx)
	if err == nil {
		localAgyCache.mu.Lock()
		if localAgyCache.byUser == nil {
			localAgyCache.byUser = map[string]localAgyCacheEntry{}
		}
		localAgyCache.byUser[key] = localAgyCacheEntry{
			windows: cloneLocalAgyWindows(ws, readAt),
			at:      readAt,
		}
		localAgyCache.mu.Unlock()
		NoteAgyRefresh(key, readAt)
		call.windows = cloneLocalAgyWindows(ws, readAt)
		call.readAt = readAt
	} else {
		call.err = err
	}

	agyRefreshCoord.mu.Lock()
	delete(agyRefreshCoord.inFlight, key)
	close(call.done)
	agyRefreshCoord.mu.Unlock()

	if err != nil {
		return nil, time.Time{}, nil, err
	}
	return cloneLocalAgyWindows(ws, readAt), readAt, nil, nil
}
