# Admins

The person running a deployment is an account with the admin role. The role gets them the `/admin/...` routes, which show counts, states and errors across every account. They never show anyone's workouts, tracks or files, and never their tokens.

## Making an admin

The API never grants the role, so the first admin is made from inside the deployment:

```bash
useradd -email you@example.com -admin        # a new account with the role
admin -grant you@example.com                 # an existing account
admin -revoke you@example.com
admin -list
admin -disable someone@example.com          # see "Disabling an account"
admin -enable someone@example.com
```

In the cluster: `kubectl -n taiga exec -it deploy/taiga-backend -- admin -grant you@example.com`.

For a deployment configured by env alone, `auth.admins` (`TAIGA_AUTH_ADMINS`, comma-separated) lists emails whose accounts hold the role too. A listed email only counts once the account's email is verified (made by `useradd`, an admin, a restore of such an account, or a provider that verified it), since open registration takes any email and anyone could register an admin's first. `admin -revoke` can't take the role from a listed account; take it off the list.

The role is read from the database on every admin request, not carried in the token, so revoking it works at once.

## The routes

All behind a JWT, and `404` for anyone without the role, so the surface doesn't show. Every request under `/admin`, let in or turned away, writes an `audit:` line with who made it, by user id, the route it asked for (the pattern, never the path's ids, the query or the email), the account it acted on and its outcome (see "The audit trail"). Every request, admin or not, gets one line from the request log: method, route pattern, status, duration and client IP (`GET /workouts/{id}/series 200 1.2ms client_ip=203.0.113.9`; the peer's address unless `app.trusted_proxies` lists it, `docs/public-exposure-design.md`), never the URL or its query (the OIDC callback's `code` and `state` are in it). A request turned away before its route matched logs the pattern as far as chi got (`GET /workouts/* 401`). An authenticated request is also logged at debug, by user id and token kind; no log line carries an email, a token or its claims. `GET /health` answers `unhealthy` without the database's error, which goes to the log.

- `GET /auth/me` (any signed-in user) - `{id, email, display_name, admin}`; `admin` tells the frontend whether to show the admin link, while the `404` is what keeps others out
- `GET /admin/deployment` - `{build: {version, commit, date}, processor_version, workouts_behind, accounts, workouts, files, files_without_workout, files_without_workout_by_reason: {reason: files}, migration_version, migration_dirty, features: {registration_open, password_login, oidc_providers, weather, sources, metrics}, queue: {jobs: [{kind, state, jobs}], oldest_due_seconds: {kind: s}, connections: [{kind, state, connections}]}}`.
  A reason is why the last attempt to make or rebuild the file's workout couldn't read it, as a fixed code, never the error's text: `unreadable` (not a FIT, TCX or Endomondo JSON file that decodes), `multi_session` (a multi-sport FIT file), `unsupported` (decodes, but no session or lap), `other` (no content), and `unknown` for a file with no reason recorded: one that failed before reasons were kept (it gets one when it's next tried), or whose workout was deleted without a failed rebuild.
  A file whose workout was deleted after its last rebuild failed keeps that rebuild's reason.
  The queue comes from the same snapshot the metrics port serves (`models.MetricsSnapshot`), so this page and Grafana never disagree. `build` is empty outside a Nix build
- `GET /admin/accounts` - `[{id, email, display_name, email_verified, admin, created_at, last_seen_at, disabled_at, password, identities, workouts, files, files_without_workout, cli_sessions}]`; `identities` is the issuers of the account's linked sign-ins, `last_seen_at` when a token was last issued for it (a sign-in or a CLI refresh; null before this was recorded), `disabled_at` when an admin disabled it (null while it can sign in), `files_without_workout` mostly files that couldn't be read
- `POST /admin/accounts` - `useradd` through the API, `{email, display_name, password}` (password at least 8 characters, display name defaulting to the email); the email counts as verified and the account is never an admin. `201`, `409` when an account has the email in any case
- `DELETE /admin/accounts/{id}/sessions` - End every session the account has, its browsers' sign-ins included: `{ended}`. Every token they issued stops working at once, since each request checks its session (`docs/cli-sign-in.md`, "Sessions")
- `POST /admin/accounts/{id}/disable` - Disable the account: `{id, disabled_at, ended_sessions}`. Its sessions end as `DELETE /admin/accounts/{id}/sessions` ends them, and nothing signs in to it until it's enabled again; its data stays. One already disabled keeps its first `disabled_at` (`ended_sessions` then counts any that raced it). `404` for an unknown account, `409` for the admin's own account or the last enabled admin (see "Disabling an account")
- `POST /admin/accounts/{id}/enable` - Let the account sign in again: `{id, disabled_at: null, ended_sessions: 0}`. The sessions disabling ended stay ended, so the user signs in afresh. `404` for an unknown account
- `GET /admin/jobs?state=&kind=&user_id=` - Every account's 200 newest jobs, each filter optional, each job with its account's `email`. Its `last_error`, a retried job's, and a connection's on `/admin/sources` have every quoted span replaced by `"…"`: that is how errors carry what came from outside, such as an excerpt of a COROS reply or a request URL with a workout's rounded location. The account itself still sees the whole error
- `POST /admin/jobs/{id}/retry` - Requeue any account's dead job; `409` unless it's dead, or while a newer job for the same work is queued or running (drop the dead one instead). The account's own `POST /jobs/{id}/retry` answers the same
- `DELETE /admin/jobs/{id}` - Drop a queued or dead job; `204`, `409` while it runs. Whatever queued it may queue it again (the hourly sweeps for syncs and weather, a boot for stale workouts)
- `POST /admin/reprocess` - `{"user_id": N}` queues reprocessing of one account's file-backed workouts, `{"user_id": null}` every account's; `202` with `{enqueued}`, `422` for an unknown account
- `GET /admin/sources` - `{connections, clients}`: every connection's state, `{id, user_id, email, kind, client_id, created_at, synced_through, last_synced_at, last_error, needs_reconnect, activities, files_today, files_limit}` (`files_today` against COROS's daily allowance), and the deployment's registrations with each source, `{id, kind, issuer, redirect_uri, created_at}`. Never the sealed credentials or the registration's secret

## Disabling an account

A disabled account keeps everything it has (workouts, files, stretches, routes, connected sources) but can't be used. Deleting an account and what it owns is separate work, not done yet.

- **Its tokens stop at once.** Disabling ends every session the account has, its browsers' sign-ins and CLI sessions alike, as `DELETE /admin/accounts/{id}/sessions` does. The token check also reads `users.disabled_at` with the session on every request (`models.CheckSession`, one lookup), so a sign-in that raced the disable is refused too. Every route that takes a token answers `401`.
- **Nothing signs it in again.** `POST /auth/tokens` answers `403` "this account is disabled", only once the password checks out, so a wrong password still gets a plain `401` and learns nothing. A provider sign-in lands on `#/login/callback?error=this account is disabled`. A refresh token gets `400` `invalid_grant`. A CLI approved before the disable and polling after gets `access_denied`.
- **Guard rails.** An admin can't disable their own account, and no one can disable the last enabled admin: an account `auth.admins` lists counts, and a disabled admin doesn't. Both are `409` with the reason. The actor's and the account's rows are locked in id order for the check, so two admins disabling each other at the same moment can't both succeed: the second finds itself disabled and gets `401`.
- **Enabling** clears `disabled_at`. The sessions disabling ended stay ended, so the user signs in again; its background work picks up (below).
- **Its background work pauses.** Every job of a disabled account waits where it is: the worker doesn't claim it (`ClaimJob`), so nothing calls COROS or the weather provider for it, nor reprocesses its workouts or regroups its routes. A sync or weather fetch claimed in the moment before the disable asks again before it calls out and finishes without calling; a sync already running asks before each list and each file, and stops at the first one after the disable, saving its cursor there and asking COROS nothing more. The same goes once the cursor is saved: the search of COROS's history for workouts uploaded by hand asks before each of its lists, and the fetch of COROS's own figures before each request, and both stop there, to pick up in the first sync after the account is enabled. A reprocess or route regrouping already running finishes, since it calls nothing outside. The hourly sweeps leave it out too, so a disabled account's backlog neither queues syncs nor uses up the weather sweep's hundred a source. Its waiting jobs aren't counted as late in `taiga_jobs_oldest_due_seconds`. Enabling resumes it all on its own: the waiting jobs run, the next sweep queues what's due, and the COROS sync catches up from where it got to (less its usual week), as after any gap. A COROS connection or provider link started before the disable and finished after it is refused ("this account is disabled") and connects nothing.

`admin -disable <email>` and `admin -enable <email>` do the same from inside the deployment, acting for no account, so only the last-admin rule applies there. A deployment's backup keeps `disabled_at`, and a restore keeps the account disabled (`docs/backup.md`).


## The audit trail

Sign-ins, sessions, linked identities, export, import and every admin call each write one line to the log, `audit: ` and a JSON object (`internal/audit`):

```
audit: {"event":"sign_in","method":"password","outcome":"failure","http_method":"POST","route":"/auth/tokens","client_ip":"203.0.113.9"}
audit: {"event":"account_disable","outcome":"success","user_id":1,"target_user_id":7,"http_method":"POST","route":"/admin/accounts/{userid}/disable","status":200,"client_ip":"203.0.113.9"}
```

The fields are fixed, and none of them holds what a client sent: no email, password, token, refresh token, device or user code, claim, URL or query.

- `event`: `sign_in`, `register`, `session_create` (`POST /auth/sessions`), `session_revoke` (`DELETE /auth/sessions/{id}`), `sign_out` (`DELETE /auth/session`, or a CLI's `POST /auth/tokens/revoke`), `device_approve`, `device_deny`, `identity_link` (a provider's callback after linking), `identity_unlink`, `export`, `import`, and for every request under `/admin`, `admin`, or the call's own name where it has one: `account_create`, `sessions_end`, `account_disable`, `account_enable`
- `method`: for `sign_in`, `password`, `oidc` (with `provider`, the configured name), `device` (a CLI's poll that got its grant or ended the sign-in; one still waiting, `authorization_pending` or `slow_down`, writes nothing) or `refresh`
- `outcome`: `success`; `failure` (a wrong password, a spent or unknown refresh token or device code, a provider error, signup closed, an archive that won't read); `denied` (a disabled account signing in with a password, a provider or a device code, a CLI sign-in the user turned away, a non-admin under `/admin`, any `401` or `403`); `error` (the server failed, a handler panicked, or an export was cut off partway). A refresh for a disabled account is `failure`, not `denied`: disabling deletes its sessions, so its refresh token is as unknown as a revoked one, and the model can't tell the two apart
- `user_id`: the account acting or signing in, left out when it isn't known: a wrong password says nothing about whose account the email is, and a refresh token or `POST /auth/tokens/revoke` that fails names no one
- `target_user_id`: the account an admin call acted on; `session_id`: the session made, revoked or signed out of
- `http_method`, `route` (chi's pattern, as the request log has it; a non-admin turned away from `/admin` is under `/admin/*`, since the gate answers before the sub-router matches), `status` (for the lines written after the handler: every one but `sign_in` and `identity_link`), and `client_ip` (`clientip.FromRequest`, so the proxy's own until `app.trusted_proxies` lists it)

Each sign-in line also counts in `taiga_auth_attempts_total{method,outcome}` (`docs/metrics.md`), which has no per-user label: an alert watches the counter, and the lines say who. The admin command line (`admin -grant`, `-disable` and the rest) runs inside the deployment, not through the API, and writes no audit line. Lines go to the server's log with everything else, kept as long as it is; a table the account page can show ("recent sign-ins", ROADMAP M20 item 21) can follow.

## Failed, panicked and dead jobs

A job that fails is retried with backoff (30s, doubling) and goes `dead` on its fifth attempt, or at once for an error a retry can't fix (an unreadable file, a missing workout). Two failures that used to take the server down end the same way:

- A handler that panics (a parser on a bad file, in `process_workout`, `sync_source` or `detect_routes`) is caught by the worker and counted as a failed attempt. Its `last_error` starts `panic: ` with the panic value, then the stack from the panic site to the handler, a frame a line; the server log has the same once per attempt. It's retried like any failure, so a panic that repeats goes dead after five
- A job whose attempt never finishes, because the process crashed or was OOM-killed, keeps its lease until it runs out and is then claimed again. One already on its fifth attempt goes `dead` instead, with `last_error` "the last attempt never finished (...); earlier error: ..." keeping what the attempt before it reported, so input that kills the process can't loop it

Either shows up in `taco admin jobs` (`GET /admin/jobs?state=dead`) and in the account's own `/jobs`. Once the cause is fixed, `taco admin retry-job <id>` (`POST /admin/jobs/{id}/retry`) gives it five fresh attempts; `taco admin drop-job <id>` (`DELETE /admin/jobs/{id}`) drops it, for work that has nothing left to do or a newer job already covers.

## Not yet

- Opening or closing registration at runtime: the setting is only in config
- Deleting an account and everything it owns (files are shared by hash)
- Replacing the deployment's COROS registration
- Why a file couldn't be read: the reason isn't stored, so the accounts page only counts files without a workout
- Granting the role from an OIDC group or claim
