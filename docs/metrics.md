# Metrics

taiga serves Prometheus metrics at `GET /metrics` on a port of its own, `app.metrics_port` (env `TAIGA_APP_METRICS_PORT`), and not at all unless it's set.
It's apart from the API port so the frontend's `/api` proxy never reaches it, and it needs no sign-in: keep the port inside the cluster.

```yaml
app:
  port: "8080"
  metrics_port: "9464"
```

No metric has a per-user label. Label values are kinds, routes, states and outcomes, a fixed handful each; who did what stays in the log, and the request log labels each request by the same route pattern, never the URL (`docs/admin.md`).

## What's there

Go's runtime (`go_*`) and the process (`process_*`) come with the client library. The rest:

| Metric | Type | Labels | What |
| --- | --- | --- | --- |
| `taiga_http_request_duration_seconds` | histogram | `method`, `route`, `status` | Every API request. `method` is a standard one or `other`. `route` is chi's pattern (`/workouts/{id}`), never the path. A request turned away before its route is matched (a 401 from the auth middleware, a 404) is under its mount's wildcard (`/workouts/*`, `/*`) |
| `taiga_job_duration_seconds` | histogram | `kind`, `outcome` | Each job run; `outcome` is `done`, `retried` or `dead` |
| `taiga_jobs` | gauge | `kind`, `state` | The `jobs` table at the scrape, every kind and state given even at 0 |
| `taiga_jobs_oldest_due_seconds` | gauge | `kind` | How long the longest-waiting job of that kind that could run now has been due, a running one whose lease ran out counting from then; 0 when none is. One waiting out a retry's backoff, or one of a disabled account (`docs/admin.md`), isn't counted |
| `taiga_source_sync_duration_seconds` | histogram | `kind`, `outcome` | Each sync of a connection; `outcome` is `done`, `failed`, `needs_reconnect` (COROS ended the grant) or `superseded` (the user connected again, or disconnected, while it ran) |
| `taiga_source_activities_total` | counter | `kind`, `result` | What syncs did with the activities: `listed`, `imported`, `already_had`, `unreadable`, `waiting`, `detailed`, `matched` (see `models.SyncResult`) |
| `taiga_source_files_requested_total` | counter | `kind` | Files COROS issued links for, each counting against the day's limit |
| `taiga_source_daily_files_used` | gauge | `kind` | The busiest user's files in the last 24 hours, read at the scrape |
| `taiga_source_daily_files_limit` | gauge | `kind` | `models.SourceDailyFiles` (45) |
| `taiga_source_connections` | gauge | `kind`, `state` | Connections that are `ok`, `failing` (the last sync left an error) or `needs_reconnect` |
| `taiga_source_token_refreshes_total` | counter | `kind`, `outcome` | Every request for new tokens, before a sync and during one: `refreshed` or `failed` |
| `taiga_source_tool_available` | gauge | `kind`, `tool` | Whether the last sync's `tools/list` had each of the three tools taiga calls (`querySportRecords`, `queryActivityFitFileDownloadUrls`, `queryActivitySummary`): 1 or 0. Only those three are ever labelled; absent until a sync has run since the process started |
| `taiga_outbound_request_duration_seconds` | histogram | `destination`, `outcome` | Calls taiga makes elsewhere, timed to the response headers: `destination` is `coros`, `open-meteo` or `oidc:<provider name>`; `outcome` is `2xx`…`5xx`, or `error` when there was no response |
| `taiga_rate_limited_total` | counter | `limit` | Sign-in requests turned away with a 429 (`docs/rate-limits.md`): `limit` is `login_ip`, `login_email`, `device`, `device_token`, `refresh` or `oidc_login`. Absent until a limit has turned one away |
| `taiga_auth_attempts_total` | counter | `method`, `outcome` | Sign-in attempts, each also an `audit:` line (`docs/admin.md`, "The audit trail"): `method` is `password`, `oidc`, `device` or `refresh`; `outcome` is `success`, `failure` (wrong password, spent or unknown token or code, provider error, signup closed), `denied` (a disabled account signing in with a password, a provider or a device code, a CLI sign-in the user turned away; a disabled account's refresh is `failure`, since disabling deleted its sessions and its refresh token is as unknown as a revoked one) or `error`. A device poll still waiting isn't counted, nor a request a rate limit turned away (`taiga_rate_limited_total`). Absent until an attempt of that kind |
| `taiga_rate_limit_keys` | gauge | `limit` | Buckets each limit holds after its last request, at most `auth.rate_limits.max_keys`; idle ones are dropped as requests come |
| `taiga_filerepo_operation_duration_seconds` | histogram | `backend`, `op`, `outcome` | File repo `store`, `exists` and `fetch` (timed to opening the file), `ok` or `error`, on `local` or `s3` |
| `taiga_db_connections` | gauge | `state` | The pool's `in_use` and `idle` connections |
| `taiga_db_connections_max` | gauge | | The pool's limit |
| `taiga_db_waits_total`, `taiga_db_wait_seconds_total` | counter | | Acquires that had to wait for a connection, and how long they waited |
| `taiga_state_up` | gauge | | 1 when the scrape could read the queue and connections from the database, 0 when it couldn't (the rest of the scrape is still served) |

The gauges read at the scrape (`taiga_jobs`, `taiga_jobs_oldest_due_seconds`, `taiga_source_*` gauges) count across all users in a handful of indexed queries (`models.MetricsSnapshot`), bounded at 5 seconds.

## Alerts worth having

```promql
# Dead jobs: something failed five times, or couldn't succeed. GET /jobs?state=dead says which.
sum by (kind) (taiga_jobs{state="dead"}) > 0

# The queue isn't draining: a job has been due for 15 minutes. The worker polls every 2 seconds.
max by (kind) (taiga_jobs_oldest_due_seconds) > 900

# A connection needs the user to connect again.
sum(taiga_source_connections{state="needs_reconnect"}) > 0

# COROS has dropped or renamed a tool taiga calls: without the list or file tool every sync fails, without the figures tool they come without figures.
min by (tool) (taiga_source_tool_available) == 0
# The gauge only exists once a sync has run in this process, so alongside it, while sources are on:
absent(taiga_source_tool_available)

# The busiest user is close to COROS's daily limit.
max(taiga_source_daily_files_used / taiga_source_daily_files_limit) > 0.9

# Someone is guessing at sign-in: the backend's limits are turning requests away.
sum by (limit) (increase(taiga_rate_limited_total[15m])) > 20

# A burst of failed sign-ins, under the limits or not; the audit: lines (docs/admin.md) say from where.
sum by (method) (increase(taiga_auth_attempts_total{outcome="failure"}[15m])) > 20

# The database couldn't be read at the scrape.
taiga_state_up == 0
```
