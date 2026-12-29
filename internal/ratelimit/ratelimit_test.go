package ratelimit_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"gitea.deepak.science/deepak/taiga/internal/ratelimit"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }
func newLimiter(burst int, every time.Duration, maxKeys int) (*ratelimit.Limiter, *clock) {
	c := &clock{t: time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)}
	l := ratelimit.New("test", ratelimit.Limit{Burst: burst, Every: every}, maxKeys)
	ratelimit.SetClock(l, c.now)
	return l, c
}

func TestBurstThenRefill(t *testing.T) {
	l, c := newLimiter(3, 10*time.Second, 100)
	for i := range 3 {
		ok, _ := l.Allow("a")
		assert.True(t, ok, "request %d is within the burst", i+1)
	}
	ok, wait := l.Allow("a")
	assert.False(t, ok, "the burst is spent")
	assert.Equal(t, 10*time.Second, wait)

	c.advance(4 * time.Second)
	ok, wait = l.Allow("a")
	assert.False(t, ok)
	assert.Equal(t, 6*time.Second, wait, "a turned-away request costs nothing")

	c.advance(6 * time.Second)
	ok, _ = l.Allow("a")
	assert.True(t, ok, "one token back")
	ok, _ = l.Allow("a")
	assert.False(t, ok, "and only one")
}

func TestKeysAreApart(t *testing.T) {
	l, _ := newLimiter(1, time.Minute, 100)
	ok, _ := l.Allow("a")
	assert.True(t, ok)
	ok, _ = l.Allow("a")
	assert.False(t, ok)
	ok, _ = l.Allow("b")
	assert.True(t, ok, "a's empty bucket is a's alone")
}

func TestIdleBucketsAreDropped(t *testing.T) {
	l, c := newLimiter(2, time.Second, 100)
	for i := range 50 {
		l.Allow(fmt.Sprint(i))
	}
	assert.Equal(t, 50, l.Len())

	c.advance(time.Second)
	l.Allow("fresh")
	assert.Equal(t, 51, l.Len(), "not yet refilled, so still held")

	c.advance(time.Second)
	l.Allow("fresh")
	assert.Equal(t, 1, l.Len(), "the 50 have refilled, which is the same as no bucket")
}

func TestMaxKeysDropsTheLeastRecentlyUsed(t *testing.T) {
	l, _ := newLimiter(1, time.Hour, 3)
	for _, k := range []string{"a", "b", "c"} {
		l.Allow(k)
	}
	l.Allow("a") // a is now the most recent; b the least
	l.Allow("d")
	assert.Equal(t, 3, l.Len())

	ok, _ := l.Allow("a")
	assert.False(t, ok, "a was kept")
	ok, _ = l.Allow("b")
	assert.True(t, ok, "b was dropped, so it starts again full")
	assert.Equal(t, 3, l.Len())
}

func TestNilAllowsEverything(t *testing.T) {
	var l *ratelimit.Limiter
	ok, _ := l.Allow("a")
	assert.True(t, ok)
	assert.Equal(t, 0, l.Len())
}

func TestRetryAfter(t *testing.T) {
	assert.Equal(t, 1, ratelimit.RetryAfter(0))
	assert.Equal(t, 1, ratelimit.RetryAfter(300*time.Millisecond))
	assert.Equal(t, 2, ratelimit.RetryAfter(1001*time.Millisecond))
	assert.Equal(t, 60, ratelimit.RetryAfter(time.Minute))
}
