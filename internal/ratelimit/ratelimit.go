// Package ratelimit holds in-memory token buckets for the sign-in endpoints (docs/public-exposure-design.md, "Rate limiting and quotas").
//
// Each key (a client IP, a hashed email) has a bucket of Burst tokens, refilled one every Every; a request takes one, and with none left it's turned away until the next arrives.
// Buckets live in one process and reset on restart, which is enough for one replica.
// Memory is bounded: a bucket idle long enough to have refilled is the same as none and is dropped,
// and past MaxKeys the least recently used bucket goes, which only ever forgives that key early.
package ratelimit

import (
	"container/list"
	"math"
	"sync"
	"time"

	"gitea.deepak.science/deepak/taiga/internal/metrics"
)

// Limit is one bucket's shape: Burst requests at once, then one every Every.
type Limit struct {
	Burst int
	Every time.Duration
}

type bucket struct {
	key    string
	tokens float64
	last   time.Time
}

// Limiter is a set of buckets of one Limit, one per key. A nil Limiter allows everything.
type Limiter struct {
	name    string
	limit   Limit
	maxKeys int
	now     func() time.Time

	mu   sync.Mutex
	keys map[string]*list.Element
	// lru is most recently used first, so the idle buckets are all at the back.
	lru *list.List
}

// New makes a Limiter; name labels its metrics (taiga_rate_limited_total, taiga_rate_limit_keys).
// A limit with no burst or no interval, or no room for keys, is a programming error: config.Load refuses such settings.
func New(name string, limit Limit, maxKeys int) *Limiter {
	if limit.Burst < 1 || limit.Every <= 0 || maxKeys < 1 {
		panic("ratelimit: a limit needs a burst, an interval and room for at least one key")
	}
	return &Limiter{name: name, limit: limit, maxKeys: maxKeys, now: time.Now, keys: map[string]*list.Element{}, lru: list.New()}
}

// Name is the label its metrics carry.
func (l *Limiter) Name() string {
	if l == nil {
		return ""
	}
	return l.name
}

// Allow takes a token from key's bucket. With none left it reports false and how long until one is back.
func (l *Limiter) Allow(key string) (bool, time.Duration) {
	if l == nil {
		return true, 0
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	defer func() { metrics.RateLimitKeys(l.name, l.lru.Len()) }()

	l.dropIdle(now)
	var b *bucket
	if e, ok := l.keys[key]; ok {
		b = e.Value.(*bucket)
		l.lru.MoveToFront(e)
		b.tokens = math.Min(float64(l.limit.Burst), b.tokens+float64(now.Sub(b.last))/float64(l.limit.Every))
		b.last = now
	} else {
		for l.lru.Len() >= l.maxKeys {
			l.remove(l.lru.Back())
		}
		b = &bucket{key: key, tokens: float64(l.limit.Burst), last: now}
		l.keys[key] = l.lru.PushFront(b)
	}
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	metrics.RateLimited(l.name)
	return false, time.Duration((1 - b.tokens) * float64(l.limit.Every))
}

// dropIdle forgets buckets untouched for long enough to have filled up again, oldest first.
func (l *Limiter) dropIdle(now time.Time) {
	full := time.Duration(l.limit.Burst) * l.limit.Every
	for e := l.lru.Back(); e != nil; e = l.lru.Back() {
		if now.Sub(e.Value.(*bucket).last) < full {
			return
		}
		l.remove(e)
	}
}

func (l *Limiter) remove(e *list.Element) {
	delete(l.keys, e.Value.(*bucket).key)
	l.lru.Remove(e)
}

// Len is how many buckets it holds.
func (l *Limiter) Len() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lru.Len()
}

// RetryAfter is d as a Retry-After header's whole seconds, rounded up and at least 1.
func RetryAfter(d time.Duration) int {
	return max(1, int(math.Ceil(d.Seconds())))
}
