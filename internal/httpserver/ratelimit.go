package httpserver

import (
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/time/rate"

	"github.com/yourorg/checkin-api/internal/apperr"
)

// ErrRateLimited is returned with a Retry-After header.
var ErrRateLimited = apperr.New(http.StatusTooManyRequests, "RATE_LIMITED",
	"Too many requests. Try again later.")

// Limiter is a token bucket per key (client IP or user), kept in memory. It
// suits one API instance; with several, each enforces its own limit.
type Limiter struct {
	perMinute int
	idle      time.Duration // buckets unused this long are dropped
	now       func() time.Time

	mu        sync.Mutex
	buckets   map[string]*bucket
	lastSweep time.Time
}

type bucket struct {
	lim  *rate.Limiter
	seen time.Time
}

// NewLimiter allows perMinute requests a minute per key, with bursts up to
// perMinute. perMinute 0 turns the limiter off.
func NewLimiter(perMinute int) *Limiter {
	return &Limiter{perMinute: perMinute, idle: 10 * time.Minute, now: time.Now, buckets: map[string]*bucket{}}
}

// allow takes one token for key, or says how long to wait for one.
func (l *Limiter) allow(key string) (bool, time.Duration) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastSweep) > l.idle {
		for k, b := range l.buckets {
			if now.Sub(b.seen) > l.idle {
				delete(l.buckets, k)
			}
		}
		l.lastSweep = now
	}
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{lim: rate.NewLimiter(rate.Limit(float64(l.perMinute)/60), l.perMinute)}
		l.buckets[key] = b
	}
	b.seen = now
	r := b.lim.ReserveN(now, 1)
	if d := r.DelayFrom(now); d > 0 {
		r.CancelAt(now)
		return false, d
	}
	return true, 0
}

// Middleware limits requests by the key keyFn returns; an empty key isn't limited.
func (l *Limiter) Middleware(keyFn func(*gin.Context) string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if l.perMinute <= 0 {
			c.Next()
			return
		}
		key := keyFn(c)
		if key == "" {
			c.Next()
			return
		}
		if ok, wait := l.allow(key); !ok {
			c.Header("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
			apperr.Respond(c, ErrRateLimited)
			return
		}
		c.Next()
	}
}
