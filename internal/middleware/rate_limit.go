package middleware

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

type rateBucket struct {
	count   int
	resetAt time.Time
}

// RateLimiter enforces per-IP fixed-window request limits in memory.
type RateLimiter struct {
	mu          sync.Mutex
	buckets     map[string]*rateBucket
	maxRequests int
	window      time.Duration
	nowFn       func() time.Time
}

func NewRateLimiter(maxRequests int, window time.Duration) *RateLimiter {
	return &RateLimiter{
		buckets:     make(map[string]*rateBucket),
		maxRequests: maxRequests,
		window:      window,
		nowFn:       time.Now,
	}
}

// Middleware returns a Gin middleware that enforces the rate limit per client IP.
func (rl *RateLimiter) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if rl.maxRequests <= 0 || rl.window <= 0 {
			c.Next()
			return
		}

		ip := c.ClientIP()
		allowed, retryAfter := rl.allow(ip)
		if !allowed {
			seconds := max(int(retryAfter.Seconds()), 1)
			c.Header("Retry-After", strconv.Itoa(seconds))
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
				"error": "rate limit exceeded",
			})
			return
		}

		c.Next()
	}
}

func (rl *RateLimiter) allow(key string) (bool, time.Duration) {
	now := rl.nowFn()

	rl.mu.Lock()
	defer rl.mu.Unlock()

	// Prune expired buckets lazily when map grows to avoid unbounded memory usage.
	if len(rl.buckets) > 1024 {
		for k, b := range rl.buckets {
			if !now.Before(b.resetAt) {
				delete(rl.buckets, k)
			}
		}
	}

	b, exists := rl.buckets[key]
	if !exists || !now.Before(b.resetAt) {
		rl.buckets[key] = &rateBucket{
			count:   1,
			resetAt: now.Add(rl.window),
		}
		return true, 0
	}

	if b.count >= rl.maxRequests {
		return false, b.resetAt.Sub(now)
	}

	b.count++
	return true, 0
}
