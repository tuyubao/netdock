package subscription

import (
	"sync"
	"time"
)

// RateLimiter is a bounded in-memory fixed-window limiter. It is deliberately
// process-local: the public subscription endpoint has no external state.
type RateLimiter struct {
	mu      sync.Mutex
	max     int
	window  time.Duration
	maxKeys int
	now     func() time.Time
	buckets map[string]*rateBucket
}

type rateBucket struct {
	start time.Time
	count int
}

// NewRateLimiter returns a limiter. maxKeys bounds memory when clients rotate
// keys to attack the map.
func NewRateLimiter(max int, window time.Duration, maxKeys int) *RateLimiter {
	if max <= 0 {
		max = 30
	}
	if window <= 0 {
		window = time.Minute
	}
	if maxKeys <= 0 {
		maxKeys = 10000
	}
	return &RateLimiter{max: max, window: window, maxKeys: maxKeys, now: time.Now,
		buckets: map[string]*rateBucket{}}
}

// Allow records one attempt and reports whether the key is within the limit.
func (l *RateLimiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	bucket := l.buckets[key]
	if bucket == nil || now.Sub(bucket.start) >= l.window {
		if bucket == nil && len(l.buckets) >= l.maxKeys {
			l.evict(now)
		}
		l.buckets[key] = &rateBucket{start: now, count: 1}
		return true
	}
	if bucket.count >= l.max {
		return false
	}
	bucket.count++
	return true
}

// evict removes expired buckets; when every bucket is live it drops one
// arbitrary entry so memory stays bounded. Dropping an entry only grants a
// fresh window, never more than the configured maximum.
func (l *RateLimiter) evict(now time.Time) {
	for key, bucket := range l.buckets {
		if now.Sub(bucket.start) >= l.window {
			delete(l.buckets, key)
		}
	}
	if len(l.buckets) >= l.maxKeys {
		for key := range l.buckets {
			delete(l.buckets, key)
			break
		}
	}
}
