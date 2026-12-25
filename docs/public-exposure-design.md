# Exposing taiga to the public internet

**Status: accepted 2026-12-25, exposure path B (Cloudflare Tunnel).** Asked for on 2026-12-22. The work list in section 5 is now M20 in `ROADMAP.md`; open questions 2 and 4–7 are still open (section 6).

### Decisions (Deepak, 2026-12-25)

1. **The exposure path is B, Cloudflare Tunnel (orange), as the main ingress.** Cloudflare may see GPS tracks and heart rate in the clear (open question 3).
2. **The cron token (item 20, M14) is read-only by default** (open question 8). A token that can upload is the exception the user asks for.
3. **Hourly weather readings are kept as built** (`docs/weather.md`): the hourly sweep and what's stored per workout and source stay as they are.

Item 1 was already done under M18 (`docs/admin.md`, "Failed, panicked and dead jobs"). M4's token prefix rename (`trygo-` to `taiga-`, #178) is merged; item 8's issuer and audience from config is still item 8's.

What taiga (this API, `taiga-frontend`, the `taco` CLI) would need before it can be reached from the public internet, rather than from the LAN and the tailnet as today.
Every claim about what exists cites the file it was read from; paths in `proxmox-homelab` and `taiga-frontend` are in those repos.

bommalata's own public name has a separate design (deepak-science/bommalata#475, `docs/public-access-design.md`). Nothing here depends on it; it couldn't be read for this pass. The one point they may share is the exposure path for the homelab as a whole (section 4), so whichever lands first sets the pattern for the other.

---

## 1. How taiga is reached today

**Path.** `taiga.i.hruday.me` is a Pi-hole local DNS record pointing at Traefik's internal VIP, 192.168.1.80 (`docs/taiga.md`). The IngressRoute lists only the `internal` entrypoint (`k8s-manifests/taiga/08-ingressroute.yaml`), which serves the LAN and the tailnet. There's no public DNS record.
Everything goes to the frontend's nginx, which serves the bundle and proxies `/api/` to the backend Service with the prefix stripped (`flake.nix` in taiga-frontend, `nginxTemplateFor`). The backend is never ingressed directly (`k8s-manifests/taiga/04-backend-deployment.yaml`).

**TLS.** Traefik terminates with a real certificate from `certResolver: default` by DNS-01, so there's no inbound need for an HTTP-01 challenge. From Traefik to nginx to the backend it's plain HTTP in the pod network. The backend reaches CNPG with `sslmode=require`, encrypted but unverified (`04-backend-deployment.yaml`).

**The boundary has been tested.** `docs/traefik-public-entrypoint.md` records that until 2026-12-07 the router's WAN:443 forward landed on the same entrypoint as the internal names, so `taiga-dev.i.hruday.me` answered 200 to anyone sending that SNI to the WAN IP. That's fixed now: public routes must list the `public` entrypoint (192.168.1.83, `externalTrafficPolicy: Local`), and internal ones never do. The same doc says the router forward was then *removed* (06:05), so the only grey-public path was audiobookshelf's, and it's unclear whether the forward was restored afterwards (open question 2). The "blackbox probe that fails if an internal name answers through the WAN IP" is still open there.

**Other public paths in the homelab.** A Cloudflare Tunnel routes `deepak.science` and `*.deepak.science` to Traefik's `web` entrypoint (`iac-live/cloudflare/tunnel.tf`); a new orange name needs only an IngressRoute (`terraform.tfvars.example`). authentik, the OIDC provider taiga uses, is already public that way (`docs/traefik-public-entrypoint.md`, "Orange" row), so moving taiga out wouldn't break sign-in.

**Outbound.** The backend calls authentik (discovery at boot, token exchange), COROS's MCP server (`TAIGA_SOURCES_COROS_ENABLED`) and Open-Meteo (`TAIGA_WEATHER_PROVIDER`). There's no egress NetworkPolicy, and Flannel wouldn't enforce one (`k8s-manifests/nextcloud/02-redis.yaml`, `k8s-manifests/authentik/MIGRATION.md`).

### What that bakes in

What keeps strangers out today is the network: being on the LAN or the tailnet. The app's own controls were never the outer wall, and some of them assume they aren't:

- **Nobody unknown can reach the login.** There's no rate limit anywhere: not in the backend's middleware (`internal/server/server.go`: Logger, metrics, Recoverer, RequestID, a 30s timeout), not in nginx, not on the IngressRoute. `POST /auth/tokens` runs bcrypt at cost 11 for any caller (`internal/models/auth.go`, `hashPassword`), on a pod requesting 25m of CPU.
- **The client's IP doesn't matter.** The backend has no `RealIP` middleware and no trusted-proxy setting; `r.RemoteAddr` is always nginx's pod. nginx appends `X-Forwarded-For`, but the `internal` entrypoint's Service is `Cluster`, so even Traefik sees only the Flannel address (`docs/traefik-public-entrypoint.md`). Per-client limits and logs have nothing to key on.
- **nginx is the upload limit.** `client_max_body_size 32m` is set in nginx. The backend's `ParseMultipartForm(32 << 20)` (`internal/routes/activity_files.go`) only sets how much is held in memory, with the rest spooled to a temp file, and there's no `MaxBytesReader` on the upload. `workouts.ReadActivityFile` then reads the whole file into memory with `io.ReadAll` (`internal/workouts/read.go`) in a pod limited to 512Mi.
- **Logs are for one operator.** `tokens.Authenticator` logs every request's user id and email, `EncodeUser` logs the whole claim set, and `UserTokenFromContext` prints the token struct (`internal/tokens/tokens.go`). chi's `middleware.Logger` logs every full URL, query strings included (the OIDC callback's `code` and `state`), and the `/admin` gate logs the admin's email and the full `RequestURI`, query included, on every call (`internal/routes/admin.go`, `adminOnly`).
- **Admins reach `/admin` from the same name.** The `/admin` routes answer `404` without the role and log each call (`internal/routes/admin.go`, `docs/admin.md`), which is a sound gate. But on a public name it would be reachable by any stolen admin token from anywhere.
- **The household is the whole user base.** Registration is closed (`TAIGA_AUTH_REGISTRATION: closed`), the authentik application is limited to the `household` group (`docs/taiga.md`, "Signing in with authentik"), and new accounts come from `useradd`.

## 2. Threat model

### Who uses it

| Who | How they sign in | What they hold |
|---|---|---|
| Household member, browser | authentik (`household` group) through OIDC, or a password from `useradd` | A 2-hour JWT (`tokens.Lifetime`) in `localStorage` (`src/auth.ts` in taiga-frontend). There's no cookie session. |
| Household member, `taco` | Device flow approved in the browser (`docs/cli-sign-in.md`), or `taco login --email` | A refresh token for a `cli_sessions` row that lasts 90 days unused, restarted by each refresh and never rotated (`models.CLISessionTTL`, `RefreshCLISession`), plus 2-hour JWTs. Kept in `~/.config/taco/credentials.json`, mode 0600 (taiga-cliclient `credentials.py`). |
| Admin | Any of the above, plus `users.is_admin` or a verified email in `auth.admins` | `/admin/*`, read from the database on each request (`docs/admin.md`). |
| A cron job (M14) | A token made on the account page (`POST /auth/sessions`) | A long-lived `cli_sessions` credential on a machine nobody watches, the same 90 days unused as any session; upload-and-read unless made `read_only`. |

The JWT carries only `id` and `email` and is checked by signature, expiry, issuer and audience (`DecodeTokenString`, `internal/tokens/tokens.go`); the M4 rename in item 8 depends on those last two. Nothing in it ties it to a session, so revoking a CLI session (`DELETE /auth/sessions/{id}`, `DELETE /admin/accounts/{id}/sessions`) leaves that session's last access token working for up to two hours, as `docs/admin.md` already says.

### What's held

- **Activity files**: FIT, TCX and Endomondo JSON, stored by SHA-256 (`internal/filerepo`). Each has a GPS track at full resolution, heart rate, and timestamps.
- **What's derived from them**: tracks resampled every 20m (`workout_tracks`), series (`workout_series`), routes, stretches, and `place` and `timezone` per workout (`internal/places`). Routes are clusters of runs with shared starts and ends, which in practice is **where the user lives**, and the start times say when they leave it.
- **Third-party grants**: COROS refresh tokens and the client registration, sealed with AES-256-GCM under a key derived from the JWT signing key (`internal/sources`, `internal/secretbox`).
- **Accounts**: emails, bcrypt hashes, linked identities (issuer, subject, email at link).
- **Weather** (each workout's start rounded to 0.1°) and COROS's own figures.

A token for an account gets all of it in one request: `GET /export` streams every file and document (`docs/backup.md`). Taking a token is the same as taking the data.

### Abuse cases that matter, most likely first

1. **Credential stuffing and password guessing** against `POST /auth/tokens`. It's mitigated in part: an unknown email costs the same bcrypt as a wrong password and gets the same answer (`VerifyUserByEmailPassword`), so it's no enumeration oracle. Nothing limits the rate, though, and each guess costs the pod about 100ms of CPU. With `auth.password_login: false` the endpoint answers `403` and the risk moves to authentik (open question 4).
2. **Token theft.**
   - From the browser: the JWT sits in `localStorage`, so any XSS takes it. The frontend builds the DOM with `h()` and never `innerHTML` (`src/dom.ts`; nothing in `src/` sets `innerHTML`), which is the main defence. There's no CSP behind it.
   - From logs: today they hold emails and claims but not the tokens. The OIDC token goes to the frontend in the fragment (`oidcCallback`), which isn't sent to servers or logged.
   - From `taco`: a refresh token copied off a laptop works for 90 days from anywhere, and since it doesn't rotate, nobody can tell the copy from the original.
3. **Upload abuse**, by an account holder or a stolen token:
   - Size: 32MB at nginx, unbounded at the backend for `POST /activity_files` (above). That's the only path without a backend cap: a COROS download is read through `io.LimitReader` and turned away past 32MB (`maxFileBytes`, `internal/coros/coros.go`), and an import's files are capped at 64MB each (`maxImportFileBytes`).
   - Decompression bombs: none of the readers decompress (`ReadActivityFile` sniffs FIT, `[` or `<`), and Go's `encoding/xml` expands no external entities, so there's no zip or billion-laughs path today. An import is a plain tar whose entries are capped (`maxImportFileBytes` 64MB, documents 32MB, 2GB in all; `internal/routes/import.go`).
   - Parser crashes: a file uploaded and parsed through `POST /workouts/from-activity-file/{id}` panics under chi's `Recoverer`, makes no workout and queues no job. But **the job worker recovers no panic** (`internal/jobs/worker.go`; there's no `recover()` anywhere under `internal/` or `cmd/`), and three job kinds can meet a poison input:
     - `process_workout`: reprocessing a file that parsed before, e.g. after a library bump;
     - `sync_source`: a COROS file parsed in the job;
     - `detect_routes`: over stored tracks, after every new workout.

     A panic in any of them takes down the whole server.
   - The loop that follows is unbounded, not capped at `MaxAttempts`. `ClaimJob` (`queries/jobs.sql`) takes back a `running` job whose lease lapsed without looking at `attempts`, and the `MaxAttempts` check in `RunOnce` is never reached when the process dies. So the job is claimed again every five minutes, forever. An OOMKill at the 512Mi limit loops the same way, and `recover` can't catch that.
   - Volume: no per-user quota on files, bytes or jobs. `POST /workouts/reprocess` queues every workout an account has, as often as it's asked.
4. **Denial of service.** One replica, `Recreate`, 512Mi (`04-backend-deployment.yaml`), so an OOM is an outage. Unauthenticated `POST /auth/device` writes a row and is capped at about 100 waiting (`maxDeviceAuthorizations`): a flood can't fill the database, but while it lasts, real `taco login`s get `429`. Login's bcrypt is the cheapest CPU burn. `/export` and `/import` are exempt from the 30s timeout and hold a connection for as long as they run.
5. **Enumeration.**
   - Ids are sequential `int32`s. Every query is scoped by `user_id` (ROADMAP, "Non-goals"), so another user's id gives `404`. Many route tests check that (`internal/routes/export_test.go`, `sources_test.go`, `segments_test.go`, `route_groups_test.go` and others), but no single sweep covers every route, so a new route that forgets the scope would get through.
   - `/admin` answers `404` without the role, so its existence doesn't show.
   - Device user codes are 8 letters out of 20 (about 2.6×10¹⁰), live 10 minutes, and are looked up only with a JWT (`internal/models/device.go`).
   - `GET /health` returns the database error's text when unhealthy (`internal/routes/health.go`), which can name internal hosts.
6. **Scraping.** Nothing is public by design (ROADMAP, "Non-goals": no sharing, no public profiles), so the only scraping is a stolen token's, covered in 2.

Out of scope here: a compromised node, cluster or NAS, and a malicious admin. The nightly backup holds password hashes and sits on NAS2 (`docs/taiga.md`, "Backups").

## 3. Gaps by area

Each gap says what exists, what's missing, and whether it **blocks** exposure or can follow it.

### Authentication and sessions

- **Cookie flags.** The only cookies are the OIDC and COROS flow cookies: HttpOnly, SameSite=Lax, scoped to the callback path, `Secure` when the callback URL is https (`internal/oidc/oidc.go`, `internal/sources/sources.go`). That's fine as it is.
- **CSRF.** The API authenticates by `Authorization: Bearer` alone, which a cross-site form can't send, so classic CSRF doesn't apply. Login CSRF on the OIDC callback is stopped by the state, nonce and PKCE verifier kept in the flow cookie. Nothing needs doing, but it's worth a test that no route ever accepts a cookie as auth.
- **Token lifetime and revocation.** **Blocks.** A JWT can't be revoked before it expires (above), and refresh tokens don't rotate. Proposed:
  - a `sid` claim on tokens bought with a refresh token, checked against `cli_sessions` on each request (one indexed lookup; `/admin` already reads the database per request), so a revoked session's tokens stop working at once;
  - rotate the refresh token on every refresh and treat reuse of an old one as theft, revoking the session (OAuth 2.0 Security BCP, §4.14);
  - keep browser tokens at 2 hours with no refresh, as now.
- **Issuer and audience.** M4 renamed them from `trygo-<environment>` to `taiga-<environment>` and `taiga-<environment>-users` (`tokens.Issuer`, `tokens.Audience`), still built from `app.environment`. Taking them from config (issuer from `auth.public_base_url`, audience `taiga`) can go with `sid`, which signs everyone out anyway. taiga-dev uses its own keypair (`docs/taiga.md`), so neither change needs to separate the two.
- **Password policy.** `POST /admin/accounts` requires at least 8 characters (`minPasswordLength`, `internal/routes/admin.go`). `POST /auth/register` checks only that there's an email (`models.CreateUser`), and a taken email comes back as `500`. Registration is closed, so this doesn't block, but it needs fixing before it's ever opened.
- **M14 cron token.** Before exposure, it would be one more long-lived secret usable from anywhere. Build it after rotation and `sid`, as a named, scoped (read-only by default) `cli_sessions` row with an expiry the user picks, listed and revoked with the other sessions.
- **Disabling an account** (M18, "Disabling an account"): with `sid`, the token check reads state, which is what this item was waiting on. It's the incident-response lever and **should block**: without it, the only way to stop a compromised account is `kubectl exec`.

### Authorization

- **Per-user isolation.** Every handler gets the user from `tokens.UserTokenFromContext` and every model call takes it. Jobs act for their owner (`worker.run`: `user := &tokens.UserToken{ID: job.UserID}`). Proposed: one table-driven test that signs in as user B and calls every route chi has mounted with user A's ids, expecting `404`, generated from `chi.Walk` so a new route can't skip it. **Blocks**: it's cheap, and it's the property everything else rests on.
- **The `/admin` API off the public path.** **Blocks.** Keep `/api/admin` reachable only on the `internal` entrypoint: the public IngressRoute matches `Host(...) && !PathPrefix("/api/admin")`, and the internal one keeps everything. `#/admin` in the frontend then works on the LAN or tailnet only, which is where the runbook's `kubectl exec` lines already assume the admin is. The backend's `404` stays as the second gate. `GET /auth/me` stays public, since the nav reads it.
- **Import and export.** Both are the user's own data, but they're the heaviest calls, and import needs a 2GB body and a 30-minute read (`location = /api/import` in nginx). Keep them public only on a path that can carry that (section 4).

### Rate limiting and quotas

- **Rate limiting.** **Blocks.** In two layers:
  - at the edge (Traefik `rateLimit` and `inFlightReq` middlewares on the public IngressRoute, or Cloudflare's rules), per client IP, against floods;
  - in the backend, against guessing, on `POST /auth/tokens` (per IP and per email), `POST /auth/device` (per IP), `POST /auth/device/token` (the `slow_down` it already sends), `POST /auth/tokens/refresh`, and `GET /auth/oidc/{provider}/login`. An in-memory token bucket is enough for one replica; it resets on restart, which is acceptable. A per-email limit needs no IP, so it can come first.
- **Quotas.** Can follow. Per user: files and bytes a day (the COROS sync already counts its own in `source_file_requests`), jobs queued, `POST /workouts/reprocess` at most once an hour. The admin page shows usage per account already (`GET /admin/accounts`).

### Uploads and parser isolation

- **Body cap in the backend.** **Blocks.** `http.MaxBytesReader(w, r.Body, 32<<20)` on `POST /activity_files`, so the limit doesn't depend on nginx. It's the only path without one: COROS downloads and imports are capped already. An `io.LimitReader` in `ReadActivityFile` would be defence in depth only.
- **Panic recovery in the worker, and a bound on lapsed leases.** **Blocks** (and is worth doing now).
  - A `recover` in `Worker.run` that turns a panic into a permanent error (`dead`, with the stack in the log), so a poison file kills its job, not the server.
  - An OOMKill can't be recovered, so a job whose lease lapsed with `attempts >= MaxAttempts` should go `dead` instead of being claimed again, either in `ClaimJob` or in a sweep just before it.
- **Fuzzing.** Go native fuzz targets for `ReadFitFile`, `ReadTCXFile` and `ReadEndomondoFile`, seeded with `testsupport.EncodeFIT` and the test files, run for a while in CI. That finds the panics and the inputs that allocate without bound.
- **Isolation beyond that.** Running the parse in a subprocess with `rlimit`s (memory, CPU seconds) is the strong form. It's an L, and only worth it if fuzzing finds memory blowups that a size cap doesn't stop. Not proposed for the first round.

### Security headers and CORS

- **CORS.** Wildcard CORS is on only in development (`if cfg.App.IsDevelopment()`, `internal/server/server.go`), and production is same-origin through nginx. Nothing needed; a test pinning "no `Access-Control-Allow-Origin` in production" would keep it so.
- **Frontend headers** (nginx in taiga-frontend's `flake.nix`, which sets none today). **Blocks**:
  - `Content-Security-Policy: default-src 'self'; img-src 'self' data: https://*.tile.openstreetmap.org; style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'`. The OSM host and `unsafe-inline` for styles (uPlot and Leaflet set inline styles) need checking in a browser.
  - `Strict-Transport-Security` (start at a day, then a year).
  - `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer` (the callback's fragment holds a token for a moment, and `#/device?code=` a code), `Permissions-Policy` denying what the app never uses.
  - `server_tokens off`.
- **API headers.** `nosniff` and `Cache-Control: no-store` on everything under `/api` (today only `writeSecretJSON` in `internal/routes/device.go` sets `no-store`; `POST /auth/tokens` doesn't use it). Can be set in nginx's `/api/` location.

### Request logging and audit trail

- **Stop logging what isn't needed.** **Blocks.** Drop the per-request email and claim logging in `internal/tokens/tokens.go` and the `Println` in `UserTokenFromContext`. Replace chi's `middleware.Logger` with one that logs the route pattern, not the URL, and never the query: the metrics middleware already labels by pattern (`docs/metrics.md`). The `/admin` gate's line (`internal/routes/admin.go`) logs the email and the query too; item 10's `audit:` line replaces it.
- **An audit trail.** **Blocks, small version first.** Structured log lines (`audit:` prefix, JSON) for sign-in success and failure (method, account id if known, client IP), token and session issued, refreshed and revoked, identity linked and unlinked, export, import, and every admin call. That replaces the `/admin` gate's own log line, which carries the email and the query. Plus counters (`taiga_auth_attempts_total{method,outcome}`) for alerting, with no per-user label (`docs/metrics.md`'s rule). A table that users can see ("recent sign-ins" on the account page) can follow.

### Secrets

- The JWT keypair is a Terraform-managed Secret (`iac-live/homelab-apps/taiga`). The OIDC flow-cookie key and the sources' sealing key are both **derived from the JWT private key** (`internal/server/server.go`; `sources.New`). One leaked key gives forged tokens, forged flow cookies and the COROS grants together, and rotating it forces every COROS connection to reconnect (the comment in `server.go` says so).
- Proposed, can follow: a separate `sources.key_path` for the sealing key, and a key id (`kid`) with a second verification key, so the JWT key can rotate without signing everyone out at once.
- The authentik client secret is a file (`client_secret_file`), which is right. The backup tar holds bcrypt hashes on NAS2 in a root-only directory (`docs/taiga.md`), unchanged by exposure.

### TLS

- The edge has a real certificate either way. Inside the cluster it's plain HTTP from Traefik to nginx to the backend, which is the norm here and unchanged by exposure.
- With Cloudflare Tunnel, Cloudflare terminates TLS and sees every request in the clear: tokens, GPS tracks, exports (section 4).
- HSTS goes with the frontend headers above.

### Trusted proxy and the client's real IP

**Blocks rate limiting and the audit trail.**

- A backend setting, `app.trusted_proxies` (CIDRs, default empty). The client IP is the rightmost `X-Forwarded-For` entry not in that list, else `RemoteAddr`. Never chi's `middleware.RealIP`, which trusts whatever the client sends.
- nginx: keep `proxy_add_x_forwarded_for`.
- The edge must set it truthfully:
  - grey public: `traefik-public` uses `externalTrafficPolicy: Local`, so Traefik sees the visitor's address (`docs/traefik-public-entrypoint.md`). Its `forwardedHeaders.trustedIPs` must be empty on `public`, so a client can't inject one.
  - Cloudflare: Traefik's `web` entrypoint trusts forwarded headers from the cloudflared pods only, and the backend reads `CF-Connecting-IP` through the same rule.

### Backups before exposure (M19)

- A nightly `cmd/backup` runs, keeps 28, and alerts when stale (`k8s-manifests/taiga/12-backup-cronjob.yaml`, `TaigaBackupStale` in `10-alerts.yaml`). taiga-dev restores the newest one on every start, so restores are rehearsed (`docs/taiga.md`).
- Missing: **a backup before every deploy** (M19, "Before an upgrade"), and any copy off NAS2 (open question 6). Exposure makes a bad deploy or a compromised account more likely, and the pre-deploy backup is the undo for both. **Blocks**: it's already on the roadmap, and exposure is when it starts to matter.

### Monitoring and alerting

- What exists: Prometheus metrics by route pattern, jobs, syncs and outbound calls (`docs/metrics.md`). The **Taiga** Grafana dashboard. Alerts for dead jobs, a queue not draining, a COROS reconnect, metrics absent and a stale backup (`10-alerts.yaml`).
- Missing, **blocks**:
  - a 5xx rate alert;
  - a burst of failed sign-ins (from the new counter);
  - 429s at the edge;
  - pod restarts and OOMKills of `taiga-backend`;
  - the blackbox probe from `docs/traefik-public-entrypoint.md`'s "Left", extended to check from outside that `/api/admin/deployment` answers 404 and an internal name doesn't answer at all.

### Dependency hygiene

There are 12 open Dependabot PRs (`gh pr list`, 2026-12-22):

- #4, #6 and #25 (s3 1.97.3, pgx 5.9.2, modernc sqlite 1.52.0, from April to June) are **superseded**: `go.mod` already has pgx v5.13.0 and modernc.org/sqlite v1.63.0. Close them.
- #142–#145 (aws-sdk, MCP go-sdk 1.9.0), #133 (create-github-app-token) and #150–#153 (nixpkgs, hanko, gomod2nix, treefmt-nix) are current and waiting on review.

Proposed: close the stale three now, and from exposure on, merge Dependabot PRs within a week while keeping M19's "small bumps" rule. Add `govulncheck` to `nix flake check` so a known-vulnerable module fails CI rather than waiting on a human. The frontend's Dependabot already covers npm, nix and Actions (taiga-frontend `.github/dependabot.yml`); its open PRs weren't listed in this pass, but the same merge rule applies, with `npm audit` in its checks.

## 4. Options for the exposure path

The question is how far out the household needs to reach taiga. Each option below is costed against the gaps in section 3.

### A. Stay on the tailnet; expose nothing

Household members away from home use Tailscale, as the homelab already does for remote access (proxmox-homelab ROADMAP, "Tailscale remote access off the Home Assistant box").

- **For:** no new surface; none of section 3 blocks anything, though the worker recovery, body cap and log fixes are worth doing anyway. `taco` works from anywhere on the tailnet.
- **Against:** every device needs Tailscale, which rules out a borrowed machine. COROS's OAuth callback is a browser redirect, so it works on the tailnet too; nothing else needs inbound reach.
- **A "public read-only slice"** (a shared route or workout page) would be the only reason to go public without the rest, but it's an explicit non-goal (ROADMAP: no sharing, no public profiles). Unless that changes, this option is "A" alone.

### B. Cloudflare Tunnel (orange)

`taiga.deepak.science` through the existing tunnel: a Traefik IngressRoute on `web` and no DNS or Terraform change (`iac-live/cloudflare`).

- **For:** no inbound port, and the home IP stays hidden. Cloudflare's edge rate limits and bot filtering come in front of section 3's backend limits. Same pattern as gitea, nextcloud and authentik, so nothing new to operate.
- **Against:**
  - Cloudflare terminates TLS and sees all traffic, including tokens and every GPS track and export, in the clear. For health and location data that's a real trust decision (open question 3; accepted 2026-12-25).
  - The free plan caps request bodies at 100MB, so `POST /import` over 100MB fails at the edge. Keep import on the internal name (`location = /api/import` stays, and the public route excludes it) or chunk it later. Uploads through `POST /activity_files` (32MB, `app.max_upload_bytes`) are well under it.
  - The backend must not rely on Cloudflare enforcing any size limit: a request can reach Traefik from inside the cluster or the tailnet, and the edge's cap is Cloudflare's to change. That's why item 2 (the backend's own cap) still blocks exposure.
  - Client IPs come from `CF-Connecting-IP`, which needs the trusted-proxy chain above.
- **Cloudflare Access in front** (authentik as its IdP) would add a second wall, but it means signing in twice in the browser, and `taco`'s device flow and refresh would need Access service tokens. It breaks M14's cron token outright. Not recommended.

### C. Router port-forward to `traefik-public` (grey)

WAN:443 to 192.168.1.83, the IngressRoute on `public` only, a grey A record in `iac-live/cloudflare/direct-dns.tf`, as for audiobookshelf.

- **For:** TLS ends at home, and no third party sees the data. The real client IP comes through (`Local` policy). No body cap but our own, so `/import` can stay public.
- **Against:**
  - The home IP is in public DNS. No edge filtering, so all rate limiting is Traefik's and the backend's.
  - It shares one forward with audiobookshelf, and the 2026-12-07 Longhorn exposure shows what a mistake on that entrypoint costs.
  - It needs the blackbox probe before, not after.

### D. A hybrid

B or C for the user-facing API and the bundle, with `/api/admin` (and, for B, `/api/import`) kept on the internal name. This is what section 3 assumes either way; it's a property of both, not an option of its own.

### Recommendation

Stay on **A** until there's a concrete need the tailnet can't meet (open question 1). Do section 5's phase 0 regardless, since it fixes real bugs.

If the need is real, go with **C**: GPS tracks, home locations and heart rate are the data a third-party TLS terminator would see in full, and C already exists for audiobookshelf. The cost is doing all of phase 1 in the backend and at Traefik, with no edge in front.

**B** is the right call if hiding the home IP and having edge rate limiting matter more than Cloudflare seeing the traffic. Either way the work list is the same apart from item 13.

**Decided 2026-12-25: B.** Deepak accepted Cloudflare seeing the data in the clear, so the public route goes through the tunnel and `/api/import` stays on the internal name.

## 5. Proposed work list

In ROADMAP form, as a new milestone; it's in `ROADMAP.md` as M20 since 2026-12-25, which is now the copy to keep current. Sizes: **S** is under half a day, **M** a day or two, **L** several days. Phase 0 is worth doing whatever is decided; phases 1 and 2 block exposure; phase 3 can follow.

```markdown
## M20 — Public exposure

The design is docs/public-exposure-design.md. Phases 0–2 come before any public name; phase 3 can follow.

### Phase 0 — whatever is decided

- [x] 1. **Stop poison jobs crash-looping the server** (backend, S–M). The paths are `process_workout`, `sync_source` and `detect_routes`. Done under M18 (`docs/admin.md`, "Failed, panicked and dead jobs"): the worker recovers a panic into a failed attempt (`runRecovering`), and `ClaimJob` marks a lapsed lease on its last attempt dead (`KillExhaustedLeases`).
  - A `recover` in `Worker.run` makes a panicking job `dead`, with its stack logged.
  - A job whose lease lapsed with `attempts >= MaxAttempts` goes `dead` rather than being claimed again, in `ClaimJob` or a sweep before it. That also ends the loop an OOMKill makes.
- [ ] 2. **Cap uploads in the backend** (backend, S). `MaxBytesReader` at 32MB on `POST /activity_files`, the one path without a backend cap, so the limit doesn't depend on nginx or on Cloudflare's 100MB edge cap. An `io.LimitReader` in `ReadActivityFile` as defence in depth.
- [ ] 3. **Quieter logs** (backend, S). Stop logging emails and claims per request (`internal/tokens`), and the admin's email and query in the `/admin` gate until item 10's `audit:` line replaces it; log the route pattern without the query instead of chi's `Logger`; `GET /health` says "unhealthy" without the error's text.
- [ ] 4. **Dependabot triage** (backend, S). Close #4, #6 and #25 (superseded); review the rest; add `govulncheck` to `nix flake check`.
- [ ] 5. **A route-wide isolation test** (backend, S–M). From `chi.Walk`, call every mounted route as user B with user A's ids and expect 404.

### Phase 1 — before a public name

- [ ] 6. **The client's real IP** (backend + homelab, M; before 7, 10). `app.trusted_proxies` CIDRs, rightmost untrusted `X-Forwarded-For`; Traefik's public entrypoint trusts no forwarded headers (or, for Cloudflare, only cloudflared's).
- [ ] 7. **Rate limits on sign-in** (backend, M; after 6). Token buckets on `POST /auth/tokens` (per IP and per email), `/auth/device`, `/auth/device/token`, `/auth/tokens/refresh` and the OIDC login, answering 429 with `Retry-After`.
- [ ] 8. **Revocable tokens** (backend, M). A `sid` claim checked against `cli_sessions`; refresh tokens rotated on every use, with reuse revoking the session; issuer and audience from config, not `taiga-<environment>` (M4 did the rename). Signs everyone out once.
- [ ] 9. **Disabling an account** (backend + frontend, M; after 8). M18's item: an admin flag the token check reads, and a button on `#/admin`.
- [ ] 10. **An audit trail** (backend, M; after 6). `audit:` JSON lines for sign-ins, sessions, identities, export, import and admin calls, with the client IP; `taiga_auth_attempts_total{method,outcome}`.
- [ ] 11. **Security headers** (frontend, S–M). CSP, HSTS, nosniff, `Referrer-Policy: no-referrer`, `Permissions-Policy`, `server_tokens off` in nginx; `Cache-Control: no-store` on `/api/`. Checked in a browser with the map and graphs.
- [ ] 12. **A backup before every deploy** (homelab, M). M19's item, now a prerequisite.

### Phase 2 — the cutover

- [ ] 13. **The public route** (homelab, M; after 1–12). A public IngressRoute on `web` behind the Cloudflare Tunnel (path B) excluding `/api/admin` and `/api/import` (Cloudflare's free plan caps bodies at 100MB; import stays on the internal name), with Traefik `rateLimit`, `inFlightReq` and body-size middlewares; the DNS record; the authentik client's redirect URI and `TAIGA_AUTH_PUBLIC_BASE_URL` moved to the new name.
- [ ] 14. **Alerts for a public service** (homelab, S–M; with 13). 5xx rate, failed sign-in bursts, edge 429s, restarts and OOMKills, and the blackbox probe that the internal names and `/api/admin` stay unreachable from outside.
- [ ] 15. **`taco` on the public name** (taco, S; after 7, 13). `taco init <public name>`; honour `Retry-After` on a 429; say so when the server signed it out (item 8).
- [ ] 16. **The frontend on a 429** (frontend, S; after 7). Say to wait, not "failed".

### Phase 3 — after

- [ ] 17. **Quotas** (backend, M). Files and bytes per user a day, jobs queued, `POST /workouts/reprocess` at most hourly.
- [ ] 18. **Fuzz the readers** (backend, M). Native fuzz targets for FIT, TCX and Endomondo, seeded from `testsupport`; a subprocess with rlimits only if they find memory blowups a size cap can't stop.
- [ ] 19. **Separate keys** (backend + homelab, M). `sources.key_path` for the sealing key, and a `kid` with a second verification key, so the JWT key can rotate without reconnecting COROS or signing everyone out.
- [ ] 20. **M14's cron token** (backend + frontend + taco, M; after 8). Named, expiring, read-only by default, listed and revoked with the CLI sessions. The backend has a first cut ahead of 8: named, listed and revoked with the CLI sessions, with an optional `read_only`, but upload-and-read by default and no expiry of its own (`docs/cli-sign-in.md`). Read-only by default was decided on 2026-12-25, so the backend's default flips; the expiry is still to settle before exposure.
- [ ] 21. **Recent sign-ins on the account page** (backend + frontend, S; after 10).
- [ ] 22. **Password policy for open registration** (backend, S). Minimum length on `POST /auth/register`, a taken email as 409; only if registration is ever opened.
```

The dependencies, as a graph: 6 → 7 → 15, 16; 6 → 10 → 21; 8 → 9, 20; 1–12 → 13 → 14, 15.
If the answer to open question 1 is "stay on the tailnet", phase 0 still stands, plus 8 (it's M4 anyway) and 12 (it's M19 anyway).

## 6. Open questions for Deepak

1. **Why go public, and for whom?** Household members away from home without Tailscale, a phone, a borrowed machine, someone outside the household? The answer picks between A and B/C, and whether registration stays closed. *Going public through B was decided 2026-12-25; registration stays as configured.*
2. **Is the router's WAN:443 forward back?** (Moot for B, which needs no forward; still open.) `docs/traefik-public-entrypoint.md` ends with it removed (2026-12-07 06:05) and audiobookshelf as the only grey route. If it's still off, option C means turning it on again.
3. **Is Cloudflare allowed to see GPS tracks and heart rate in the clear?** It decides B against C. *Answered 2026-12-25: yes; the path is B.*
4. **Passwords on the public name?** With `auth.password_login: false`, sign-in is authentik's alone and credential stuffing moves there (authentik has its own lockout). `useradd` accounts would then need authentik linked first.
5. **Should admin work from outside at all?** This proposes `/api/admin` on the internal name only.
6. **Backups off NAS2?** The nightly tars and Longhorn's backups both live at home. Does exposure change how much an offsite copy matters?
7. **One name or two?** `TAIGA_AUTH_PUBLIC_BASE_URL` is a single value: the OIDC callback, the frontend redirects and COROS's redirect URI all come from it. COROS registrations are rows of `source_clients`, keyed by `(kind, issuer, redirect_uri)` (`queries/sources.sql`), so a new name registers a new client the first time someone connects. Keeping `taiga.i.hruday.me` working beside a public name needs that setting to become a list, or the internal name to redirect to the public one.
8. **The cron token's scope.** Should it be read-only (`taco workouts` in a report) or able to upload (a watch sync script)? That decides whether item 20 needs scopes at all. *Answered 2026-12-25: read-only by default.*
