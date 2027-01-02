# taiga roadmap

The goal is seeing and comparing runs in a browser.
Pieces: this API, the browser frontend (`taiga-frontend`), and the `taco` CLI (`taiga-cliclient`) for scripting.

**Non-goals:** sharing and anything cross-user (friends, feeds, public profiles, leaderboards between users).
Each user's data is private to them, and every query stays scoped by `user_id`.
Multiple accounts exist only so more than one person can use the same deployment.

This file holds only what's left. What's been built, with the design notes and the looks at the data behind it, is in [docs/roadmap-archive.md](docs/roadmap-archive.md).
Milestones keep their numbers in both files, so "M13" means the same milestone in either.

**Done in full:** M1 (OIDC sign-in), M2 (upload hygiene), M3 (deploy), M4 (cleanup), M5 (reprocessing), M11 (time windows), M17 (metrics). Every other milestone below has its built part in the archive.

---

## M6 — Visualisations

- [ ] A self-hosted vector basemap (PMTiles + MapLibre): full control of the style, and the map's area kept away from a tile server.

### Series sampling: today, and upgrades for when they're needed

**Today.**
- `BuildSeries` keeps every Nth record (an even stride) so a workout has at most 2000 points, always keeping the last; nothing is averaged. At 1 record/s a one-hour run keeps every 2nd record, a marathon about every 7th.
- Values are rounded per column (time 0.1s, speed 0.001 m/s, altitude 0.1m, HR whole bpm, lat/long 6 decimals ≈ 10cm).
- Segments and workout totals use every record in the file; only graphs, the map and splits see the thinned series.
- The thinned series is stored (`workout_series`); full-resolution records are not, and the FIT file is reread only on reprocessing.
- The frontend plots the series as is: pace smoothed over a trailing 200m (gaps slower than 30 min/mi), splits interpolated at exact mile/km marks (good to about one stored point, a few seconds on a long run), elevation gain with 1m hysteresis, compare overlays resampled onto a shared distance grid.

**Upgrades, each with what would call for it.** Bumping `extractorVersion` rebuilds every workout from its file, so changing the method is cheap.
- [ ] **Peak-preserving downsampling** (LTTB, or min/max per bucket) instead of a plain stride, which can drop a short HR spike or sprint and makes the shape depend on where the stride falls. Needed for interval sessions, M7 HR zones and max HR read from the series, or zooming into a short stretch of a long run.
- [ ] **Shape-aware track simplification** (Douglas–Peucker / Visvalingam) for lat/long, keeping corners sharp with fewer points. M9 route matching resamples evenly by distance anyway, so this is only for drawing.
- [ ] **Detail on zoom:** keep a full-resolution (or second, denser) series and fetch a time window of it when the graph is zoomed. Only once second-by-second analysis is wanted; it costs storage roughly in proportion to recording rate.
- [ ] **Splits on the backend** from every record, stored like segments. Needed if splits appear where they must be exact (records pages, comparisons across runs, trends) or very long runs make the stride coarse.
- [ ] **Better elevation:** smoothing, or correction against a terrain model. This moves gain/loss more than sampling does; worth it when elevation numbers start to matter.

## M7 — Heart rate (lower priority)

Average, max and min HR per workout are stored (M16).

- [ ] A per-user max HR (and optionally resting HR) setting, defaulting to the highest HR seen across the user's workouts.
- [ ] Time in HR zones per workout, derived from that setting. Changing the setting enqueues stats jobs rather than reprocessing files.

## M8 — Automatic import

COROS syncs through its MCP server (`docs/sources.md`); Endomondo JSON and Google Fit TCX upload by hand.

- [ ] COROS promises nothing about its replies, and reworded the FIT tools' five days before the first run against it (`docs/sources.md`, "How much of this will hold"). The terms are still unread.
- [ ] **Watching COROS's tool surface.** In December 2026 it dropped `getActivityDetail` (now `queryActivitySummary`), and the only sign was a vague `Unknown tool` and, after 3 hours, the homelab's `TaigaSourceFailing`. Built in taiga (`docs/sources.md`, "Watching the tools"); the alert is left, and is a proxmox-homelab change, not this repo's.
  - [x] Each sync checks `tools/list` for the three tools taiga calls, and fails naming the one that's gone (`coros.ErrToolMissing`); a missing figures tool only costs the figures and goes in `last_error`, since that's all its other failures cost.
  - [x] `taiga_source_tool_available{kind, tool}` (1 or 0, the three names only).
  - [ ] A homelab alert on it that fires within the hour (`min by (tool) (taiga_source_tool_available) == 0`, in `docs/metrics.md`), and on `absent(taiga_source_tool_available)` while sources are on, since the gauge only exists once a sync has run in the process: proxmox-homelab#306, open. Its `TaigaSourceToolsUnknown` would fire falsely if `TAIGA_SOURCES_COROS_ENABLED` is turned off while connections remain: `taiga_source_connections` counts them from the database either way, and with sources off no sync runs to set the gauge. Nothing exported says whether sources are on, so the rule can't tell; its description says to check the setting.
  - [x] A logged line whenever one of the three tools' input schemas hashes differently, as a record of when COROS changed it (in memory, so each start logs a baseline).
  - Same tool, new wording isn't caught by these: that's a parse failure, which logs the reply whole.
- [ ] Pickleball arrives as FIT sport `racket`, so it is named "Madison evening racket"; `sportNouns` has no better word for it.
- [ ] **History.** A new connection starts a week back, since older runs are already here from exports and each file asked for counts against the 50 a day. To backfill a fresh account: walk back in windows, and match on start time first so a run already held costs no request.
- [ ] **Which sports.** Everything comes across, as an export does. A per-connection list of sport codes (100–103 running, 900 walking) would keep the rest out.
- [ ] Endomondo notes (`message`, on 52 of 405 workouts) aren't kept; workouts have nowhere to put them yet.
- [ ] **Jittery runs, the frontend half.** A jittery Google Fit run placed on a route (`jitter_route_id`, `jitter_route_miles`) counts in totals at the route's length, and the workout page shows the route's distance and the pace along it (taiga-frontend#68). Not shown yet: map-matched splits as estimates. Those need a backend endpoint of their own: the API gives only `jitter_route_id` and `jitter_route_miles`, not where each fix falls along the route (the archive's look at map-matching has how close that gets).

## M9 — Routes

- [ ] **Cross-sport routes**, if the link turns out to be wanted everywhere: one route per piece of ground with its figures split by sport. The trade-offs against linking are in the archive.
- [ ] **Variations.**
  - Small detours (a block around construction, GPS drift) fall inside the tolerance and still match.
  - Extensions (the usual loop plus an extra mile) cover most of the route but add length: match them as a variant of the route, flagged, and keep them out of the route's total-time comparison. Today they fail the length check and become a route of their own.
  - Truly different runs become their own route. Partial overlap between routes is what stretches (M13) would handle.
- [ ] **A coarse index** (the set of ~150m grid cells a track passes through, compared by overlap) to find candidate routes without comparing against every route's first run. Not needed at hundreds of runs: most pairs fail the endpoint check.

## M10 — Corrections

- [ ] Other fields the file got wrong, as more override columns applied the same way, once there's a case for one.

## M12 — Workout names

- [x] `taco workouts` shows the name (taiga-cliclient#64).
- [ ] **A sub-sport correction** beside the sport one: a corrected sport keeps the file's sub-sport, so an `indoor_walking` file corrected to a run is still "Indoor walk", and a strength session corrected to a run is still "Strength workout" (only the run and ride nouns give way to a corrected sport). A title fixes the name; a sub-sport correction would fix it at its root, and would also decide whether the workout is scored (a treadmill run isn't), so it's the larger change.
- [ ] **More than time of day**, later and only while still deterministic: the route's name ("Saturday morning Lake loop"). With nearly every run in one town the place stops telling runs apart, which is when the route's name would earn its spot.
- [ ] Endomondo files state no zone, so its sessions without GPS (119 of 405 in the export) have only a noun. The user's other workouts around that date would say where they were.

## M13 — Stretches

The three looks at the data behind stretches and walking breaks are in the archive.

- [ ] **Slack at a stretch's start.** A stretch that starts at a junction only matches runs arriving the way its source did: cut from Regent Street's corner, Whitney Way gets 40 of its 78 passes, and all 78 once it starts 50m on. The frontend should say so, or the start should be given some slack along the stretch.
- [ ] **Walking per workout outside the series:** no break count or run-only pace in the workout list.
- [ ] **Places walked versus run.** Across runs, the same ground walked again and again is a pattern: a hill that's always walked, a warm-up block. Bin the ground into cells along the tracks and compare how often each is walked or run, drawn on a map. Those places are also candidate stretches, found without drawing them; so are the shared pieces of overlapping routes.
- [ ] **Suggested stretches**: the candidates of the second look (shared pieces of routes, climbs) offered for naming. Not built; they repeat each other too much yet.
- [ ] **Frontend:** picking a range by dragging on the graph, which still zooms.
- [ ] A stretch's line drawn on the route's map, which needs its points in the route's answer.
- [ ] **Sparse GPS** (from review of the first pass). Matching goes point by point, so it needs fixes close together: a straight track matches itself with fixes up to 40m apart and fails at 60m. Two causes, one weakness:
  - a record may only advance 80m along the stretch (the guard against jumping to a later part of a stretch that doubles back), so fixes further apart than that fall behind and drop off it;
  - an end is only reached by a fix near it, so an end crossed between two distant fixes is missed.
  - The watch's runs are 20m apart at worst (a marathon thinned to 2000 points), so nothing recorded so far is affected. It would show across a GPS dropout or on a sparse phone recording. When that's seen: fill in points between distant fixes before matching, as `BuildTrack` already does for routes, with a cap so a long dropout isn't bridged; simpler than scaling the lookahead and testing segments for crossings.
- [ ] Not handled: a stretch's efforts aren't rebuilt if matching changes without `extractorVersion` moving, and on PostgreSQL a workout processed in the same instant a stretch is made can miss it until it's next reprocessed.

## M14 — Signing in from `taco`

- [x] **A token made on the account page.** `POST /auth/sessions` makes a named session without the device dance, for a cron job on a box with no one to approve it; its refresh token is shown once, and it's listed and revoked with the others (`docs/cli-sign-in.md`). It only reads by default, or with `"read_only": false` can upload too (the default flipped for item 20).
- Open questions:
  - How long an unused session lasts: built as 90 days, started again by each refresh.
  - Whether a signed-in `taco` should be able to approve another machine's login (`taco approve WDJB-MJHT`), for setting up a second box from the first without a browser.

## M15 — Weather

The backend half is built (`docs/weather.md`); the archive has how the sources compared against weather stations.

- [ ] **Using it**, which is the point:
  - Filter and group by conditions: best 5k above 25°C, this route on cold days. Filtering is in the backend: `?min_temperature_c=`, `?max_temperature_c=`, `?min_wind_speed_mps=` and `?max_wind_speed_mps=` on `GET /workouts`, `GET /segments/{name}/best`, `GET /routes` and `GET /routes/{id}`, over the list's weather summary (`docs/weather.md`, "Filtering by it"). Left: the frontend's controls (in the viewer's units, converted to °C and m/s), `taco` flags, and grouping (totals or bests by temperature band), which the filter can build band by band until a grouped endpoint is worth having.
  - Headwind and tailwind along the track: the wind against each piece of the run's heading, which matters for an out-and-back and for a stretch run one way.
  - A temperature-adjusted pace, so a summer run and a winter one can be compared. There are published adjustments by dew point; whether one fits these runs is something the data can answer first (pace against dew point on the same route, walking taken out).
- Open questions:
  - Whether the dew point can be trusted on hot afternoons in dry country, where the second look found ERA5 far too humid. That is where a heat adjustment would lean on it.
  - Where the units live: the API speaks miles today, so Fahrenheit and mph would match, but the stored values should be metric. The weather endpoints and their filters are metric, named with their units (`temperature_c`, `wind_speed_mps`), and a client converts.

## M16 — More from each workout

- [ ] **Cadence off foot.** A sport that isn't a run or walk keeps the file's count as revolutions, so the frontend shows a gym or racket session's cadence as "22 rpm", when the watch was counting one foot's strides there too. Decide per sport what the count is (steps, revolutions, or nothing worth showing), in `Figures.Counted` and the series' cadence column, and label it to match.
- [ ] **Other sources.** See what the Endomondo JSON, Google Fit's TCX and a Garmin FIT have that corresponds (heart rate summaries, ascent, calories, laps, running dynamics), and read it into the same fields.
- [ ] **Later: daily fitness** from COROS, a row per user and day, which is a new kind of data here: the fitness assessment (VO2max, running level, threshold pace, race predictions) and training load first. The predictions set against actual best efforts is the picture worth having. Recovery, sleep, HRV and stress only if taiga is to be a health log too.
- [ ] **Later: form over a long run.** With ground contact time in the series, show it rising as a run goes on, and compare that across runs.

## M18 — Admins

- [ ] **Later, from the provider:** an OIDC group or claim (authentik's groups) that grants the role at sign-in, per provider, off by default.
- [ ] **Registration at runtime:** needs the setting kept in the database, not only in config. Disabling an account is done in the backend (M20 item 9, archived; the `#/admin` button is left). Deleting an account and everything it owns is its own piece of work: files are shared by hash.
- [ ] **Replacing the deployment's registration with COROS.**
- [x] **Why files failed to parse,** as counts by reason. By user is done; the reason is stored on the file (`parse_failure`) and counted on `GET /admin/deployment`.
- [x] **A job can't take the server down:** a handler's panic is a failed attempt, and a job whose attempts keep killing the process goes dead at the attempt limit instead of being claimed forever (`docs/admin.md`, "Failed, panicked and dead jobs").

## M19 — Export, import and backups

- [ ] `taco import`.

### Before an upgrade

A dependency bump can break things nothing tests for (sql-formatter changing migration layout, a FIT library reading a field differently, a driver change), and migrations run by themselves on boot (`db.auto_migrate_up`). So a deploy should be undoable from its own backup:

- [ ] **Rehearse risky ones:** for a bump that touches parsing, the database driver or migrations, restore the latest backup into the dev stack, run the new image against it, reprocess, and diff what the old and new images derive from the same files (workouts, totals, best efforts, routes). Then "reprocessing changed every workout's distance" shows up on the dev stack, not as a surprise on the real one.
- [ ] Keep bumps small enough to tell what broke: Go modules, the flake and the formatter in separate commits, so a bisect lands on one of them.

## M20 — Public exposure

The design is docs/public-exposure-design.md. Phases 0–2 come before any public name; phase 3 can follow.

### Phase 0 — whatever is decided

- [x] 1. **Stop poison jobs crash-looping the server** (backend, S–M). The paths are `process_workout`, `sync_source` and `detect_routes`. Done under M18 (`docs/admin.md`, "Failed, panicked and dead jobs"): the worker recovers a panic into a failed attempt (`runRecovering`), and `ClaimJob` marks a lapsed lease on its last attempt dead (`KillExhaustedLeases`).
- [x] 2. **Cap uploads in the backend** (backend, S). Done: `POST /activity_files` is capped in the backend (`MaxBytesReader` at `app.max_upload_bytes`, 32MiB by default, answering 413 with a plain reason; e4924c2), so the limit depends on neither nginx nor Cloudflare's 100MB edge cap; and `ReadActivityFile` reads through an `io.LimitReader` at `workouts.MaxActivityFileBytes` (64MiB, the import's per-file cap) as defence in depth, turning a larger file away as unreadable.
- [x] 3. **Quieter logs** (backend, S). `internal/tokens` logs only the user id, at debug, never the email, claims or path (9898c0d and after). Each request is logged by its own middleware (`internal/server/requestlog.go`), not chi's `middleware.Logger`: method, route pattern (`metrics.Route`, the metrics' label), status and duration, never the URL or query. The `/admin` gate's own line is gone: item 10's `audit:` line (archived) replaced it. `GET /health` says "unhealthy" and logs the error's text instead (`internal/routes/health.go`).
- [x] 4. **Dependabot triage** (backend, S). Close #4, #6 and #25 (superseded); review the rest; add `govulncheck` to `nix flake check`. #4, #6 and #25 are closed and no other Dependabot PR is open (2026-12-25). `govulncheck` runs as `just vuln` (`nix run .#vuln`) and a CI step, not in `nix flake check`: it needs the vulnerability database and the module sources, which the sandbox can't fetch. Its first run found six standard library vulnerabilities in the pinned nixpkgs' Go 1.27.4 (GO-2026-7037, -7038, -7039, -7049, -7051, -7052), all fixed in 1.27.5; nixpkgs is bumped to 2026-12-24's unstable, which has it, and the CI step fails the build on a finding (2026-12-25).
- [x] 5. **A route-wide isolation test** (backend, S–M). From `chi.Walk`, call every mounted route as user B with user A's ids and expect 404. Done: `TestEveryRouteKeepsUsersApart` (`internal/routes/isolation_test.go`, `docs/testing.md`); a route it hasn't classified fails it. It found `DELETE /workouts/{id}` and `DELETE /activity_files/{id}` answering 204 to another user's id (deleting nothing), now 404.

### Phase 1 — before a public name

- [ ] 6. **The client's real IP** (backend + homelab, M; before 10; the homelab half is what lets the sign-in limits, item 7, tell clients apart). `app.trusted_proxies` CIDRs, rightmost untrusted `X-Forwarded-For`; Traefik's public entrypoint trusts no forwarded headers (or, for Cloudflare, only cloudflared's).
  - [x] Backend: `app.trusted_proxies` and `internal/clientip`, the request log's `client_ip=`; `clientip.FromRequest` for 7 and 10.
  - [ ] Homelab (proxmox-homelab): Traefik's entrypoint trust (none on `public`, cloudflared's only on `web`) and `TAIGA_APP_TRUSTED_PROXIES` set to the pod network.
- [ ] 9. **Disabling an account** (frontend, S). The backend half is done (archived): `POST /admin/accounts/{id}/disable` and `/enable`, and `disabled_at` on `GET /admin/accounts` (`docs/admin.md`, "Disabling an account"). Left: a Disable / Enable button per account on `#/admin`, none on the admin's own row, showing the `409`'s reason (their own account, the last enabled admin).
- [ ] 11. **Security headers** (frontend, S–M). CSP, HSTS, nosniff, `Referrer-Policy: no-referrer`, `Permissions-Policy`, `server_tokens off` in nginx; `Cache-Control: no-store` on `/api/`. Checked in a browser with the map and graphs.
- [x] 12. **A backup before every deploy** (homelab, M). Done: proxmox-homelab#296 (2026-12-23), ticked out of M19 into `docs/roadmap-archive.md` (68ea06e).

### Phase 2 — the cutover

- [ ] 13. **The public route** (homelab, M; after 1–12). A public IngressRoute on `web` behind the Cloudflare Tunnel (path B) excluding `/api/admin` and `/api/import` (Cloudflare's free plan caps bodies at 100MB; import stays on the internal name), with Traefik `rateLimit`, `inFlightReq` and body-size middlewares; the DNS record; the authentik client's redirect URI and `TAIGA_AUTH_PUBLIC_BASE_URL` moved to the new name.
- [ ] 14. **Alerts for a public service** (homelab, S–M; with 13). 5xx rate, failed sign-in bursts (`taiga_rate_limited_total` and `taiga_auth_attempts_total{outcome="failure"}`, `docs/metrics.md`), edge 429s, restarts and OOMKills, and the blackbox probe that the internal names and `/api/admin` stay unreachable from outside.
- [ ] 15. **`taco` on the public name** (taco, S; after 13). `taco init <public name>`; honour `Retry-After` on the sign-in endpoints' 429 (`docs/rate-limits.md`); **before the backend's item 8 deploys**, save the rotated refresh token on every refresh and serialise refreshes across processes (a spent one ends the session; queued as a taiga-cliclient task), and say so when the server signed it out (item 8, archived; `docs/cli-sign-in.md`).
- [ ] 16. **The frontend on a 429** (frontend, S). Say to wait, not "failed": the sign-in endpoints' 429 carries `Retry-After` (`docs/rate-limits.md`).

### Phase 3 — after

- [ ] 17. **Quotas** (backend, M). Files and bytes per user a day, jobs queued, `POST /workouts/reprocess` at most hourly.
- [ ] 18. **Fuzz the readers** (backend, M). Native fuzz targets for FIT, TCX and Endomondo, seeded from `testsupport`; a subprocess with rlimits only if they find memory blowups a size cap can't stop.
- [ ] 19. **Separate keys** (backend + homelab, M). `sources.key_path` for the sealing key, and a `kid` with a second verification key, so the JWT key can rotate without reconnecting COROS or signing everyone out.
- [ ] 20. **M14's cron token** (backend + frontend + taco, M). Named, expiring, read-only by default, listed and revoked with the CLI sessions. The backend has a first cut ahead of 8: named, listed and revoked with the CLI sessions, read-only unless made with `"read_only": false` (decided 2026-12-25; `docs/cli-sign-in.md`), but no expiry of its own. The frontend and taco still need to follow the flipped default; the expiry is still to settle before exposure.
- [ ] 21. **Recent sign-ins on the account page** (backend + frontend, S; item 10's audit lines are in the log only, so this needs a table).
- [ ] 22. **Password policy for open registration** (backend, S). Minimum length on `POST /auth/register`, a taken email as 409; only if registration is ever opened.

## Later

- **Repository settings in Terraform.** Master here only takes pull requests (the `default-branch` ruleset), so `just release` can't push, and `seal` works only because the release app is on the ruleset's bypass list (`Integration`, `always`; set by hand 2026-11-22). taiga-frontend has no ruleset at all, so the two have already drifted apart.
  - A root in proxmox-homelab's `iac-live` (beside `github-oidc`, which already has the `deepak-science` GitHub provider), with `drift-ci` catching hand edits: import the backend's `default-branch` and Copilot rulesets, give the frontend the same, and put the release app on both bypass lists by its App ID.
  - Once the frontend has the ruleset, its local `just release` stops working too: both release through `seal`, or a release PR as with #117.
- **Branch images for taiga-dev.** Both repos' CI builds the image on every branch but publishes only from master and tags, so trying an unmerged branch on taiga-dev means building the image locally and pushing it to ghcr by hand (which the auto-mode classifier won't do).
  - The reason given when publishing stopped (taiga-frontend `1c7ea4f`, 2026-11-20) was that the homelab only deploys release and `master-<sha>` images; taiga-dev came three days later (proxmox-homelab#33), and is where a branch image is wanted.
  - Publish `<branch>-<sha>` from pull requests (same-repo only, so a fork's PR can't push), and prune branch tags a while after their PR closes, since every push adds one.
- **Faster CI.** A branch run takes about 2 minutes with the dependency cache restored. What's left:
  - Run formatting, lint and tests as parallel jobs, so a formatting failure reports in seconds.
- **`taco` catches up with the API:** the writes (corrections, cutting or renaming a stretch, reprocessing), routes, totals, and files that failed to parse.
- **`taco` with more than one server.** The credentials are already kept per backend, so a named profile (`--profile test`) is the config's half of that.
