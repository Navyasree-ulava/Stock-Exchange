package api

import (
	"sync"
	"time"
)

// limiter is a token bucket per key: each key may do burst things at once,
// and earns back rate per second.
type limiter struct {
	rate, burst float64
	mu          sync.Mutex
	buckets     map[string]*bucket
	cleaned     time.Time
}

type bucket struct {
	tokens float64
	at     time.Time
}

func newLimiter(rate, burst float64) *limiter {
	return &limiter{rate: rate, burst: burst, buckets: map[string]*bucket{}, cleaned: time.Now()}
}

// allow takes one token. A nil limiter allows everything.
func (l *limiter) allow(key string) bool {
	if l == nil {
		return true
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	// A bucket that has had time to refill is the same as no bucket.
	if refill := time.Duration(l.burst / l.rate * float64(time.Second)); now.Sub(l.cleaned) > max(refill, time.Minute) {
		l.cleaned = now
		for k, b := range l.buckets {
			if now.Sub(b.at) > refill {
				delete(l.buckets, k)
			}
		}
	}
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.burst, at: now}
		l.buckets[key] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.at).Seconds()*l.rate)
	b.at = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
