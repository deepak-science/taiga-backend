package routes

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gitea.deepak.science/deepak/taiga/internal/clientip"
	"gitea.deepak.science/deepak/taiga/internal/ratelimit"
)

// SignInLimits are the token buckets on the sign-in endpoints (docs/rate-limits.md); a nil one doesn't limit.
type SignInLimits struct {
	// POST /auth/tokens, by client IP and by email.
	LoginIP, LoginEmail *ratelimit.Limiter
	// POST /auth/device, by client IP.
	Device *ratelimit.Limiter
	// POST /auth/device/token, by client IP.
	DeviceToken *ratelimit.Limiter
	// POST /auth/tokens/refresh, by client IP.
	Refresh *ratelimit.Limiter
	// GET /auth/oidc/{provider}/login, by client IP.
	OIDCLogin *ratelimit.Limiter
}

// WithSignInLimits rate-limits the sign-in endpoints; without it nothing is limited.
func WithSignInLimits(l SignInLimits) Option {
	return func(o *options) { o.limits = l }
}

// limitByIP turns a request away once its client IP's bucket in l is empty.
// The IP is clientip's, so behind a proxy app.trusted_proxies decides whose address it is; outside clientip.Middleware every request shares the "-" bucket.
func limitByIP(l *ratelimit.Limiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if l == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ok, wait := l.Allow(clientip.FromRequest(r)); !ok {
				tooManyRequests(w, wait)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// allowEmail takes a token from the email's bucket, answering 429 and reporting false when there's none.
// The key is a hash of the email as sign-in matches it, so the limiter never holds the address itself and every key is the same size.
func allowEmail(w http.ResponseWriter, l *ratelimit.Limiter, email string) bool {
	if l == nil {
		return true
	}
	key := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email))))
	if ok, wait := l.Allow(string(key[:])); !ok {
		tooManyRequests(w, wait)
		return false
	}
	return true
}

// tooManyRequests is the 429 every limit answers, saying in Retry-After when a token is back. It's logged by the request log alone, with the client IP and never an email.
func tooManyRequests(w http.ResponseWriter, wait time.Duration) {
	seconds := ratelimit.RetryAfter(wait)
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, fmt.Sprintf("too many attempts; try again in %d seconds", seconds), http.StatusTooManyRequests)
}
