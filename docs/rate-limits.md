# Rate limits on sign-in

The endpoints anyone can call to sign in have token buckets in the backend (`internal/ratelimit`), so guessing a password, a device code or a refresh token is slow, and a flood of them is turned away before any bcrypt.
They're the backend's half of the rate limiting in `docs/public-exposure-design.md` ("Rate limiting and quotas"); the edge's half (Traefik or Cloudflare, per IP, against floods) is the homelab's.

| Endpoint | Keyed by | Limit (config key) | Default |
| --- | --- | --- | --- |
| `POST /auth/tokens` | client IP | `login_ip` | 10 at once, then one a minute |
| `POST /auth/tokens` | email | `login_email` | 5 at once, then one every 2 minutes |
| `POST /auth/device` | client IP | `device` | 5 at once, then one a minute |
| `POST /auth/device/token` | client IP | `device_token` | 30 at once, then one every 2 seconds |
| `POST /auth/tokens/refresh` | client IP | `refresh` | 30 at once, then one every 10 seconds |
| `GET /auth/oidc/{provider}/login` | client IP | `oidc_login` | 10 at once, then one every 30 seconds |

Every request the limits let through costs a token, whether it then succeeds or not; one they turn away costs none. The bucket is checked before the handler does any work, so a turned-away request costs no bcrypt or database query.
The email's bucket is checked after the IP's, once the body is read, so a sign-in from many addresses at one account is held to the email's rate.
The email is lowercased and trimmed and only its SHA-256 is kept as the key; it's never logged.

The defaults leave room for a person and a CLI: `taco login` polls `/auth/device/token` every 5 seconds (`interval`), and a household behind one NAT address shares each IP bucket.

## The answer

`429 Too Many Requests`, with `Retry-After` in whole seconds until the bucket has a token again (rounded up, at least 1), `Cache-Control: no-store`, and a plain-text reason:

```
HTTP/1.1 429 Too Many Requests
Retry-After: 87
Content-Type: text/plain; charset=utf-8

too many attempts; try again in 87 seconds
```

`/auth/device/token` keeps its own `slow_down` (a `400`, as RFC 8628 has it) for a CLI polling one device code too fast; the `429` is per IP, across every code.
`POST /auth/device` can also answer `429` without `Retry-After` when about a hundred sign-ins are already waiting (`maxDeviceAuthorizations`), which is a cap on rows, not a rate.

The request log has the `429` with the route and `client_ip=`, and `taiga_rate_limited_total{limit}` counts them (`docs/metrics.md`).

## The client IP

The IP is `clientip.FromRequest`'s (`internal/clientip`), so behind a proxy it's only the client's when `app.trusted_proxies` lists the proxy (`docs/public-exposure-design.md`, section 3).
Without it every request seems to come from the proxy, and all of them share one bucket: a few wrong passwords from anyone would hold everyone's sign-in for a minute.
Set `app.trusted_proxies` before relying on the limits.

## Memory

Buckets are in memory, one process's: they reset on a restart, and two replicas would each have their own, which is acceptable for one replica.
A bucket idle long enough to have filled again (`burst × every`) is the same as none and is dropped on the next request to that limit.
Past `max_keys` buckets in one limit the least recently used is dropped, which only lets that key start again early; `taiga_rate_limit_keys{limit}` says how full each is.
At the default 10,000 keys a limit holds at most a few MB.

## Configuration

```yaml
auth:
  rate_limits:
    enabled: true        # false turns every limit off
    max_keys: 10000      # buckets per limit
    login_ip:     {burst: 10, every: 1m}
    login_email:  {burst: 5,  every: 2m}
    device:       {burst: 5,  every: 1m}
    device_token: {burst: 30, every: 2s}
    refresh:      {burst: 30, every: 10s}
    oidc_login:   {burst: 10, every: 30s}
```

From env, each is `TAIGA_AUTH_RATE_LIMITS_<LIMIT>_BURST` and `..._EVERY` (a Go duration, `90s`, `5m`), with `TAIGA_AUTH_RATE_LIMITS_ENABLED` and `TAIGA_AUTH_RATE_LIMITS_MAX_KEYS`.
A burst under 1, an interval that isn't positive or `max_keys` under 1 stops the boot while the limits are on.

## What it doesn't cover

- The per-email limit lets anyone hold one account's password sign-in for a few minutes by guessing at it. Signing in with a provider, a CLI session or an already-signed-in browser still works.
- `POST /auth/register`, which is closed in the homelab (M20 item 22 if it's ever opened), and the OIDC callback, which needs the state cookie `login` set.
- Anything signed in: quotas are M20 item 17.
