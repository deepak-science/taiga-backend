package clientip_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/clientip"
)

func TestClientIP(t *testing.T) {
	cluster := []string{"10.42.0.0/16", "fd00:42::/48"}
	tests := []struct {
		name    string
		trusted []string
		peer    string
		xff     []string
		want    string
	}{
		{"empty config ignores the header", nil, "10.42.0.7:5555", []string{"203.0.113.9"}, "10.42.0.7"},
		{"no header", cluster, "10.42.0.7:5555", nil, "10.42.0.7"},
		{"untrusted peer with a spoofed header", cluster, "198.51.100.4:4000", []string{"10.42.0.9, 1.1.1.1"}, "198.51.100.4"},
		{"trusted peer, one hop", cluster, "10.42.0.7:5555", []string{"203.0.113.9"}, "203.0.113.9"},
		{"trusted peer with a chain takes the rightmost untrusted", cluster, "10.42.0.7:5555",
			[]string{"6.6.6.6, 203.0.113.9, 10.42.1.2, 10.42.0.8"}, "203.0.113.9"},
		{"several header lines are one list", cluster, "10.42.0.7:5555", []string{"6.6.6.6", "203.0.113.9", "10.42.0.8"}, "203.0.113.9"},
		{"every hop trusted falls back to the peer", cluster, "10.42.0.7:5555", []string{"10.42.3.3, 10.42.0.8"}, "10.42.0.7"},
		{"malformed entry falls back to the peer", cluster, "10.42.0.7:5555", []string{"203.0.113.9, not-an-ip"}, "10.42.0.7"},
		{"empty entry falls back to the peer", cluster, "10.42.0.7:5555", []string{"203.0.113.9,"}, "10.42.0.7"},
		{"garbage left of the client doesn't matter", cluster, "10.42.0.7:5555", []string{"<script>, 203.0.113.9"}, "203.0.113.9"},
		{"entry with a port", cluster, "10.42.0.7:5555", []string{"203.0.113.9:443"}, "203.0.113.9"},
		{"IPv6 peer and client", cluster, "[fd00:42::5]:8080", []string{"2001:db8::1, fd00:42::9"}, "2001:db8::1"},
		{"bracketed IPv6 entry with a port", cluster, "10.42.0.7:5555", []string{"[2001:db8::1]:443"}, "2001:db8::1"},
		{"untrusted IPv6 peer", cluster, "[2001:db8::66]:8080", []string{"203.0.113.9"}, "2001:db8::66"},
		{"IPv4-mapped peer counts as IPv4", cluster, "[::ffff:10.42.0.7]:5555", []string{"203.0.113.9"}, "203.0.113.9"},
		{"bare address in the config", []string{"10.42.0.7"}, "10.42.0.7:5555", []string{"203.0.113.9, 10.42.0.8"}, "10.42.0.8"},
		{"X-Real-IP is never read", cluster, "10.42.0.7:5555", nil, "10.42.0.7"},
		{"peer without a port", cluster, "198.51.100.4", nil, "198.51.100.4"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := clientip.New(tt.trusted)
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tt.peer
			req.Header.Set("X-Real-IP", "6.6.6.6")
			for _, v := range tt.xff {
				req.Header.Add("X-Forwarded-For", v)
			}
			assert.Equal(t, tt.want, r.ClientIP(req).String())
		})
	}
}

func TestUnreadablePeer(t *testing.T) {
	r, err := clientip.New([]string{"0.0.0.0/0"})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "@"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	assert.False(t, r.ClientIP(req).IsValid(), "an unreadable peer can't be trusted")

	var got string
	r.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) { got = clientip.FromRequest(req) })).
		ServeHTTP(httptest.NewRecorder(), req)
	assert.Equal(t, "-", got)
}

func TestNilResolverTrustsNothing(t *testing.T) {
	var r *clientip.Resolver
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.1:1"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	assert.Equal(t, "10.0.0.1", r.ClientIP(req).String())
}

func TestMiddlewarePutsTheIPInTheContext(t *testing.T) {
	r, err := clientip.New([]string{"10.0.0.0/8"})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.1:1"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")

	assert.Equal(t, "-", clientip.FromRequest(req), "outside the middleware")
	var got string
	r.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		ip, ok := clientip.FromContext(req.Context())
		assert.True(t, ok)
		got = ip.String()
	})).ServeHTTP(httptest.NewRecorder(), req)
	assert.Equal(t, "203.0.113.9", got)
}

func TestNewRejectsBadEntries(t *testing.T) {
	for _, s := range []string{"10.0.0.0/33", "not-a-cidr", "10.0.0.1/", "::ffff:10.0.0.0/104"} {
		_, err := clientip.New([]string{s})
		assert.Error(t, err, s)
	}
	r, err := clientip.New([]string{" 10.0.0.5/8 ", ""})
	require.NoError(t, err, "spaces and empty entries, as a comma-separated env var gives them, are fine; host bits are masked")
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.200.0.1:1"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	assert.Equal(t, "203.0.113.9", r.ClientIP(req).String())
}
