package family

import (
	"net/http"
	"sync"
	"time"
)

const (
	redeemRateLimitPerMin     = 5
	memberAuthFailLimitPerMin = 20
	adminAuthFailLimitPerMin  = 10
	memberAPIRateLimitPerMin  = 60
	rateLimitWindow           = time.Minute
	rateLimitMaxKeys          = 2048

	rateScopeRedeem     = "redeem"
	rateScopeMemberAuth = "member-auth"
	rateScopeAdminAuth  = "admin-auth"
	rateScopeMemberAPI  = "member-api"
)

type rateBucket struct {
	stamps     []int64
	lastSeenMS int64
	blocked    bool
	limit      int
}

type rateLimiter struct {
	mu      sync.Mutex
	maxKeys int
	scopes  map[string]map[string]*rateBucket
}

func newRateLimiter() *rateLimiter {
	return &rateLimiter{
		maxKeys: rateLimitMaxKeys,
		scopes:  make(map[string]map[string]*rateBucket),
	}
}

func scopeDefaultLimit(scope string) int {
	switch scope {
	case rateScopeRedeem:
		return redeemRateLimitPerMin
	case rateScopeMemberAuth:
		return memberAuthFailLimitPerMin
	case rateScopeAdminAuth:
		return adminAuthFailLimitPerMin
	case rateScopeMemberAPI:
		return memberAPIRateLimitPerMin
	default:
		return 0
	}
}

func (rl *rateLimiter) effectiveMaxKeysLocked() int {
	if rl.maxKeys <= 0 {
		return rateLimitMaxKeys
	}
	return rl.maxKeys
}

func (rl *rateLimiter) scopeBucketsLocked(scope string) map[string]*rateBucket {
	if rl.scopes == nil {
		rl.scopes = make(map[string]map[string]*rateBucket)
	}
	buckets := rl.scopes[scope]
	if buckets == nil {
		buckets = make(map[string]*rateBucket)
		rl.scopes[scope] = buckets
	}
	return buckets
}

func (rl *rateLimiter) pruneLocked(b *rateBucket, cutoffMS int64, fallbackLimit int) {
	if len(b.stamps) > 0 {
		keep := 0
		for _, ts := range b.stamps {
			if ts > cutoffMS {
				b.stamps[keep] = ts
				keep++
			}
		}
		b.stamps = b.stamps[:keep]
	}
	lim := b.limit
	if lim <= 0 {
		lim = fallbackLimit
	}
	b.blocked = lim > 0 && len(b.stamps) >= lim
}

func rateBucketEvictBefore(keyA string, a *rateBucket, keyB string, b *rateBucket) bool {
	if a.blocked != b.blocked {
		return !a.blocked
	}
	if len(a.stamps) != len(b.stamps) {
		return len(a.stamps) < len(b.stamps)
	}
	if a.lastSeenMS != b.lastSeenMS {
		return a.lastSeenMS < b.lastSeenMS
	}
	return keyA < keyB
}

func (rl *rateLimiter) sweepScopeLocked(scope, incomingKey string, cutoffMS int64, fallbackLimit int) {
	buckets := rl.scopes[scope]
	if len(buckets) == 0 {
		return
	}
	maxKeys := rl.effectiveMaxKeysLocked()
	if _, exists := buckets[incomingKey]; exists && len(buckets) <= maxKeys {
		return
	}
	if len(buckets) < maxKeys {
		return
	}
	// First prune all expired entries in this scope.
	for k, b := range buckets {
		rl.pruneLocked(b, cutoffMS, fallbackLimit)
		if len(b.stamps) == 0 {
			delete(buckets, k)
		}
	}
	if _, exists := buckets[incomingKey]; exists && len(buckets) <= maxKeys {
		return
	}
	// If still at capacity, deterministically evict unblocked, lowest-hit,
	// oldest-active keys first so active blocked keys are preserved.
	for len(buckets) >= maxKeys {
		var victimKey string
		var victimBucket *rateBucket
		for k, b := range buckets {
			if victimBucket == nil || rateBucketEvictBefore(k, b, victimKey, victimBucket) {
				victimKey = k
				victimBucket = b
			}
		}
		if victimBucket == nil {
			break
		}
		delete(buckets, victimKey)
	}
}

// allowAndRecord checks whether key is within limit/min in scope and records this hit.
func (rl *rateLimiter) allowAndRecord(scope, key string, limit int, now time.Time) bool {
	if rl == nil || limit <= 0 {
		return true
	}
	nowMS := now.UnixMilli()
	cutoffMS := now.Add(-rateLimitWindow).UnixMilli()

	rl.mu.Lock()
	defer rl.mu.Unlock()
	buckets := rl.scopeBucketsLocked(scope)
	rl.sweepScopeLocked(scope, key, cutoffMS, limit)
	b := buckets[key]
	if b == nil {
		b = &rateBucket{limit: limit}
		buckets[key] = b
	} else if limit > 0 {
		b.limit = limit
	}
	rl.pruneLocked(b, cutoffMS, limit)
	if len(b.stamps) >= limit {
		b.blocked = true
		b.lastSeenMS = nowMS
		return false
	}
	b.stamps = append(b.stamps, nowMS)
	b.lastSeenMS = nowMS
	b.blocked = len(b.stamps) >= limit
	return true
}

// isBlocked checks whether key has already reached limit/min in scope without recording.
func (rl *rateLimiter) isBlocked(scope, key string, limit int, now time.Time) bool {
	if rl == nil || limit <= 0 {
		return false
	}
	nowMS := now.UnixMilli()
	cutoffMS := now.Add(-rateLimitWindow).UnixMilli()

	rl.mu.Lock()
	defer rl.mu.Unlock()
	buckets := rl.scopes[scope]
	if len(buckets) == 0 {
		return false
	}
	b := buckets[key]
	if b == nil {
		return false
	}
	b.limit = limit
	rl.pruneLocked(b, cutoffMS, limit)
	if len(b.stamps) == 0 {
		delete(buckets, key)
		return false
	}
	if b.blocked {
		b.lastSeenMS = nowMS
	}
	return b.blocked
}

// recordFailure records an authentication failure against scope+key.
func (rl *rateLimiter) recordFailure(scope, key string, now time.Time) {
	if rl == nil {
		return
	}
	nowMS := now.UnixMilli()
	cutoffMS := now.Add(-rateLimitWindow).UnixMilli()
	fallbackLimit := scopeDefaultLimit(scope)

	rl.mu.Lock()
	defer rl.mu.Unlock()
	buckets := rl.scopeBucketsLocked(scope)
	rl.sweepScopeLocked(scope, key, cutoffMS, fallbackLimit)
	b := buckets[key]
	if b == nil {
		b = &rateBucket{limit: fallbackLimit}
		buckets[key] = b
	} else if b.limit <= 0 && fallbackLimit > 0 {
		b.limit = fallbackLimit
	}
	rl.pruneLocked(b, cutoffMS, fallbackLimit)
	b.stamps = append(b.stamps, nowMS)
	b.lastSeenMS = nowMS
	lim := b.limit
	if lim <= 0 {
		lim = fallbackLimit
	}
	b.blocked = lim > 0 && len(b.stamps) >= lim
}

func writeRateLimited(rw http.ResponseWriter) {
	rw.Header().Set("Retry-After", "60")
	rw.WriteHeader(http.StatusTooManyRequests)
}
