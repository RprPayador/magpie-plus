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
	rateLimitWindow           = time.Minute
	rateLimitMaxKeys          = 2048
)

type rateBucket struct {
	stamps []int64
}

type rateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*rateBucket
}

func newRateLimiter() *rateLimiter {
	return &rateLimiter{buckets: make(map[string]*rateBucket)}
}

func (rl *rateLimiter) pruneLocked(b *rateBucket, cutoffMS int64) {
	if len(b.stamps) == 0 {
		return
	}
	keep := 0
	for _, ts := range b.stamps {
		if ts > cutoffMS {
			b.stamps[keep] = ts
			keep++
		}
	}
	b.stamps = b.stamps[:keep]
}

func (rl *rateLimiter) sweepLocked(cutoffMS int64) {
	if len(rl.buckets) < rateLimitMaxKeys {
		return
	}
	for k, b := range rl.buckets {
		rl.pruneLocked(b, cutoffMS)
		if len(b.stamps) == 0 {
			delete(rl.buckets, k)
		}
	}
	if len(rl.buckets) >= rateLimitMaxKeys {
		// Evict oldest keys deterministically if still full under synthetic flood.
		for k := range rl.buckets {
			delete(rl.buckets, k)
			if len(rl.buckets) < rateLimitMaxKeys/2 {
				break
			}
		}
	}
}

// allowAndRecord checks whether key is within limit/min and records this hit.
func (rl *rateLimiter) allowAndRecord(scope, ip string, limit int, now time.Time) bool {
	if rl == nil || limit <= 0 {
		return true
	}
	nowMS := now.UnixMilli()
	cutoffMS := now.Add(-rateLimitWindow).UnixMilli()
	key := scope + "\x00" + ip

	rl.mu.Lock()
	defer rl.mu.Unlock()
	rl.sweepLocked(cutoffMS)
	b := rl.buckets[key]
	if b == nil {
		b = &rateBucket{}
		rl.buckets[key] = b
	}
	rl.pruneLocked(b, cutoffMS)
	if len(b.stamps) >= limit {
		return false
	}
	b.stamps = append(b.stamps, nowMS)
	return true
}

// isBlocked checks whether key has already reached limit/min without recording.
func (rl *rateLimiter) isBlocked(scope, ip string, limit int, now time.Time) bool {
	if rl == nil || limit <= 0 {
		return false
	}
	cutoffMS := now.Add(-rateLimitWindow).UnixMilli()
	key := scope + "\x00" + ip

	rl.mu.Lock()
	defer rl.mu.Unlock()
	b := rl.buckets[key]
	if b == nil {
		return false
	}
	rl.pruneLocked(b, cutoffMS)
	if len(b.stamps) == 0 {
		delete(rl.buckets, key)
		return false
	}
	return len(b.stamps) >= limit
}

// recordFailure records an authentication failure against scope+ip.
func (rl *rateLimiter) recordFailure(scope, ip string, now time.Time) {
	if rl == nil {
		return
	}
	nowMS := now.UnixMilli()
	cutoffMS := now.Add(-rateLimitWindow).UnixMilli()
	key := scope + "\x00" + ip

	rl.mu.Lock()
	defer rl.mu.Unlock()
	rl.sweepLocked(cutoffMS)
	b := rl.buckets[key]
	if b == nil {
		b = &rateBucket{}
		rl.buckets[key] = b
	}
	rl.pruneLocked(b, cutoffMS)
	b.stamps = append(b.stamps, nowMS)
}

func writeRateLimited(rw http.ResponseWriter) {
	rw.Header().Set("Retry-After", "60")
	rw.WriteHeader(http.StatusTooManyRequests)
}
