// Package clientip works out which address a request came from, for the request log and, later, rate limits and the audit trail.
//
// The peer's address is the client's unless the peer is a proxy listed in app.trusted_proxies.
// Then it's the rightmost X-Forwarded-For entry that isn't itself a trusted proxy: each proxy appends the address it was reached from,
// so everything left of the first untrusted entry was written by someone who could have lied.
// X-Real-IP, and X-Forwarded-For from a peer that isn't trusted, are never read, so a client can't name its own address.
package clientip

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
)

// Resolver knows which proxies are trusted. Its zero value, or one with no proxies, trusts none.
type Resolver struct {
	trusted []netip.Prefix
}

// New parses app.trusted_proxies: CIDRs, or bare addresses meaning just that one.
func New(proxies []string) (*Resolver, error) {
	r := &Resolver{}
	for _, s := range proxies {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		var p netip.Prefix
		if strings.Contains(s, "/") {
			var err error
			if p, err = netip.ParsePrefix(s); err != nil {
				return nil, fmt.Errorf("app.trusted_proxies: %q is not a CIDR: %w", s, err)
			}
		} else {
			a, err := netip.ParseAddr(s)
			if err != nil {
				return nil, fmt.Errorf("app.trusted_proxies: %q is not a CIDR or an address: %w", s, err)
			}
			a = a.Unmap()
			p = netip.PrefixFrom(a, a.BitLen())
		}
		if p.Addr().Is4In6() {
			// ::ffff:10.0.0.0/104 would never match, since addresses are unmapped before they're checked.
			return nil, fmt.Errorf("app.trusted_proxies: %q is an IPv4-mapped prefix; write it as IPv4", s)
		}
		r.trusted = append(r.trusted, p.Masked())
	}
	return r, nil
}

func (r *Resolver) isTrusted(a netip.Addr) bool {
	if r == nil {
		return false
	}
	for _, p := range r.trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// ClientIP is the address req came from, as the package comment has it; the zero Addr when not even the peer's address can be read.
func (r *Resolver) ClientIP(req *http.Request) netip.Addr {
	peer, ok := parse(req.RemoteAddr)
	if !ok || !r.isTrusted(peer) {
		return peer
	}
	values := req.Header.Values("X-Forwarded-For")
	if len(values) == 0 {
		return peer
	}
	// Several header lines are one list, in order.
	entries := strings.Split(strings.Join(values, ","), ",")
	for i := len(entries) - 1; i >= 0; i-- {
		a, ok := parse(entries[i])
		if !ok {
			// A trusted proxy wrote something we can't read: nothing left of it can be placed, so fall back to the proxy itself.
			return peer
		}
		if !r.isTrusted(a) {
			return a
		}
	}
	// Every hop is a proxy of ours, e.g. a request from inside the cluster.
	return peer
}

// parse reads an address, with or without a port (RemoteAddr has one; some proxies write one into X-Forwarded-For).
func parse(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.Addr{}, false
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		ap, err := netip.ParseAddrPort(s)
		if err != nil {
			return netip.Addr{}, false
		}
		a = ap.Addr()
	}
	// A zone names an interface on the proxy, which says nothing about the client; ::ffff:1.2.3.4 is 1.2.3.4.
	return a.WithZone("").Unmap(), true
}

type contextKey struct{}

// Middleware puts each request's client IP in its context, for FromContext and FromRequest.
func (r *Resolver) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ip := r.ClientIP(req)
		next.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), contextKey{}, ip)))
	})
}

// FromContext is the client IP Middleware found; false outside it, or when the peer's address couldn't be read.
func FromContext(ctx context.Context) (netip.Addr, bool) {
	ip, ok := ctx.Value(contextKey{}).(netip.Addr)
	return ip, ok && ip.IsValid()
}

// FromRequest is FromContext's address as text, "-" when there's none: what a log line or a rate limiter's key needs.
func FromRequest(req *http.Request) string {
	if ip, ok := FromContext(req.Context()); ok {
		return ip.String()
	}
	return "-"
}
