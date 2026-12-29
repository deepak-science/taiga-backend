package routes_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/clientip"
	"gitea.deepak.science/deepak/taiga/internal/models"
	"gitea.deepak.science/deepak/taiga/internal/ratelimit"
	"gitea.deepak.science/deepak/taiga/internal/routes"
)

// limitedAPI serves the API with every sign-in limit at burst, never refilling within a test,
// behind clientip.Middleware trusting the loopback, so each request names its client IP in X-Forwarded-For.
func limitedAPI(t *testing.T, burst int, m models.Model) *httptest.Server {
	t.Helper()
	limit := func(name string) *ratelimit.Limiter {
		return ratelimit.New(name, ratelimit.Limit{Burst: burst, Every: time.Hour}, 100)
	}
	resolver, err := clientip.New([]string{"127.0.0.1", "::1"})
	require.NoError(t, err)
	srv := httptest.NewServer(resolver.Middleware(routes.New(m, &mockToker{}, getTestFileRepo(), routes.WithSignInLimits(routes.SignInLimits{
		LoginIP:     limit("login_ip"),
		LoginEmail:  limit("login_email"),
		Device:      limit("device"),
		DeviceToken: limit("device_token"),
		Refresh:     limit("refresh"),
		OIDCLogin:   limit("oidc_login"),
	}))))
	t.Cleanup(srv.Close)
	return srv
}

type limitedCall struct {
	status     int
	retryAfter string
}

func callAs(t *testing.T, srv *httptest.Server, ip, method, path, body string) limitedCall {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-For", ip)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	return limitedCall{status: resp.StatusCode, retryAfter: resp.Header.Get("Retry-After")}
}

func TestSignInEndpointsAreRateLimitedByIP(t *testing.T) {
	for _, c := range []struct {
		method, path, body string
		// What the request gets while there are tokens: none of them need to succeed to cost one.
		before int
	}{
		{http.MethodPost, "/auth/tokens", `{"email":"nobody@example.com","password":"guess"}`, http.StatusUnauthorized},
		{http.MethodPost, "/auth/device", ``, http.StatusOK},
		{http.MethodPost, "/auth/device/token", `{"device_code":"nope"}`, http.StatusBadRequest},
		{http.MethodPost, "/auth/tokens/refresh", `{"refresh_token":"nope"}`, http.StatusBadRequest},
		{http.MethodGet, "/auth/oidc/nope/login", ``, http.StatusNotFound},
	} {
		t.Run(c.method+" "+c.path, func(t *testing.T) {
			srv := limitedAPI(t, 2, migratedModel(t))
			body := func(i int) string {
				// A different email each time, so only the IP's bucket is at stake.
				return strings.Replace(c.body, "nobody@", "nobody"+strconv.Itoa(i)+"@", 1)
			}
			for i := range 2 {
				assert.Equal(t, c.before, callAs(t, srv, "203.0.113.1", c.method, c.path, body(i)).status, "request %d is within the burst", i+1)
			}

			limited := callAs(t, srv, "203.0.113.1", c.method, c.path, body(2))
			assert.Equal(t, http.StatusTooManyRequests, limited.status)
			seconds, err := strconv.Atoi(limited.retryAfter)
			require.NoError(t, err, "Retry-After is whole seconds: %q", limited.retryAfter)
			assert.InDelta(t, time.Hour.Seconds(), seconds, 5, "a token is back in an hour")

			other := callAs(t, srv, "198.51.100.7", c.method, c.path, body(3))
			assert.Equal(t, c.before, other.status, "one IP's lockout leaves another alone")
			assert.Empty(t, other.retryAfter)
		})
	}
}

func TestLoginIsRateLimitedByEmail(t *testing.T) {
	m := migratedModel(t)
	_, err := m.CreateUser(t.Context(), &models.CreateUserRequest{Email: "a@example.com", DisplayName: "A", Password: "password123"})
	require.NoError(t, err)
	srv := limitedAPI(t, 2, m)

	guess := `{"email":"a@example.com","password":"wrong"}`
	assert.Equal(t, http.StatusUnauthorized, callAs(t, srv, "203.0.113.1", http.MethodPost, "/auth/tokens", guess).status)
	assert.Equal(t, http.StatusUnauthorized, callAs(t, srv, "203.0.113.2", http.MethodPost, "/auth/tokens", guess).status)

	// A third address, with its own IP tokens left, still meets the email's empty bucket, whatever case the email is in.
	limited := callAs(t, srv, "203.0.113.3", http.MethodPost, "/auth/tokens", `{"email":" A@Example.com","password":"password123"}`)
	assert.Equal(t, http.StatusTooManyRequests, limited.status)
	assert.NotEmpty(t, limited.retryAfter)

	assert.Equal(t, http.StatusUnauthorized, callAs(t, srv, "203.0.113.3", http.MethodPost, "/auth/tokens", `{"email":"b@example.com","password":"wrong"}`).status,
		"another email is unaffected")
}

func TestNoSignInLimitsUnlessSet(t *testing.T) {
	srv := httptest.NewServer(routes.New(migratedModel(t), &mockToker{}, getTestFileRepo()))
	t.Cleanup(srv.Close)
	for range 20 {
		assert.Equal(t, http.StatusBadRequest, callAs(t, srv, "203.0.113.1", http.MethodPost, "/auth/tokens/refresh", `{"refresh_token":"nope"}`).status)
	}
}
