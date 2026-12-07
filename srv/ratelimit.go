package srv

// Password guessing throttle. Each client address gets a small bucket of
// failed attempts that refills slowly; an empty bucket answers 429 before
// the password is even checked. Only failures spend tokens, so a correct
// password is never slowed down unless the bucket is already empty.
//
// The key is the TCP peer address, never a forwarded-for header (which a
// client can forge). Behind a reverse proxy every client shares one
// bucket: that throttles guessing globally, and the admin waits at most
// one refill interval.

import (
	"net"
	"net/http"
	"sync"
	"time"
)

type attemptLimiter struct {
	mu      sync.Mutex
	burst   float64
	every   time.Duration // one token back per interval
	buckets map[string]*attemptBucket
	now     func() time.Time
}

type attemptBucket struct {
	tokens float64
	at     time.Time
}

func newAttemptLimiter(burst int, every time.Duration) *attemptLimiter {
	return &attemptLimiter{
		burst: float64(burst), every: every,
		buckets: map[string]*attemptBucket{}, now: time.Now,
	}
}

// refill brings a bucket up to date; callers hold mu.
func (l *attemptLimiter) refill(b *attemptBucket, now time.Time) {
	b.tokens = min(l.burst, b.tokens+float64(now.Sub(b.at))/float64(l.every))
	b.at = now
}

// allow reports whether key may try now, and if not, how long to wait.
func (l *attemptLimiter) allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[key]
	if !ok {
		return true, 0
	}
	l.refill(b, l.now())
	if b.tokens >= 1 {
		return true, 0
	}
	return false, time.Duration((1 - b.tokens) * float64(l.every))
}

// fail spends one token for key.
func (l *attemptLimiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= 10000 {
			l.prune(now)
		}
		b = &attemptBucket{tokens: l.burst, at: now}
		l.buckets[key] = b
	}
	l.refill(b, now)
	b.tokens = max(0, b.tokens-1)
}

// prune drops buckets that have refilled completely; callers hold mu.
func (l *attemptLimiter) prune(now time.Time) {
	for k, b := range l.buckets {
		if l.refill(b, now); b.tokens >= l.burst {
			delete(l.buckets, k)
		}
	}
}

// clientKey is the request's TCP peer address without the port.
func clientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
