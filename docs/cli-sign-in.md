# Signing in from a CLI

A CLI such as `taco` signs in without ever seeing a password: it shows a short code, the user approves that code in a browser already signed in to taiga, and the CLI is given a session of its own.
It works however the account signs in, a provider or a password, and whether or not `auth.password_login` is on.
The shape is OAuth's device authorization grant (RFC 8628) with taiga as the authorization server; the design and its trade-offs are in M14 of [the roadmap archive](roadmap-archive.md).

## The flow

1. The CLI asks to sign in.

   ```sh
   curl -X POST https://taiga.example.com/api/auth/device -d '{"client_name":"laptop"}'
   ```

   ```json
   {
     "device_code": "…",
     "user_code": "WDJB-MJHT",
     "verification_uri": "https://taiga.example.com/#/device",
     "verification_uri_complete": "https://taiga.example.com/#/device?code=WDJB-MJHT",
     "expires_in": 600,
     "interval": 5
   }
   ```

   `client_name` is what the approval page calls it; it defaults to `taco`. The links are absolute when `auth.public_base_url` is set, and start at `/` otherwise.

2. It shows the user the link and the code, and polls every `interval` seconds:

   ```sh
   curl -X POST https://taiga.example.com/api/auth/device/token -d '{"device_code":"…"}'
   ```

   Until the user decides, the answer is `400` with `{"error": "…"}`:

   | `error` | |
   |---|---|
   | `authorization_pending` | Not approved yet; keep polling. |
   | `slow_down` | Polled sooner than `interval`; wait longer. |
   | `access_denied` | The user turned it away. Stop. |
   | `expired_token` | Ten minutes passed. Start again. |
   | `invalid_grant` | Not a device code taiga knows: never issued, or already used. |

   Polling far faster than `interval`, from one address across every device code, gets `429` with `Retry-After` instead (`docs/rate-limits.md`); wait that many seconds. `POST /auth/device`, `POST /auth/tokens/refresh` and password sign-in have limits of their own, answered the same way.

3. The user opens the link, signs in if they aren't, and sees the code and the client's name (`GET /auth/device/{user_code}`). Approving is `POST /auth/device/approve` with `{"user_code": "WDJB-MJHT"}`, denying `POST /auth/device/deny`; both need the user's token. The code is taken in either case, with or without the dash.

4. The next poll answers `200`:

   ```json
   { "token": "…", "refresh_token": "…", "expires_in": 7200 }
   ```

   `token` is the same two-hour token every other sign-in gets, sent as `Authorization: Bearer`. A device code is good for one grant.

5. When the token runs out, the CLI buys another:

   ```sh
   curl -X POST https://taiga.example.com/api/auth/tokens/refresh -d '{"refresh_token":"…"}'
   ```

   `200` with `{"token": "…", "refresh_token": "…", "expires_in": 7200}`, or `400` `invalid_grant` once the session is revoked or has lapsed, which means signing in again.

   **Every refresh rotates the refresh token**: the answer carries the next one, and the one sent is spent. Save the new one before using the token, and replace the old one in the same write (`taco` keeps it in `credentials.json`). A spent refresh token sent again is taken as a copy in someone else's hands: the answer is `invalid_grant`, and the whole session ends with it, the newest refresh token and every access token it bought included (refresh token rotation, OAuth 2.0 Security BCP §4.14). That is the same `400` whoever sent it, so the CLI with the real token finds out at its next refresh and signs in again.

   It means two processes sharing one session must not refresh at once with the same token: the second ends the session. A CLI that runs more than one at a time takes a lock around the refresh and re-reads the saved token inside it. A refresh whose answer never arrived (the network dropped it after the server rotated) ends the session the same way when it's retried with the old token.

## A token from the account page

A cron job on a box with no one to approve a code gets its session from the account page instead:

```sh
curl -X POST https://taiga.example.com/api/auth/sessions -H "Authorization: Bearer $TOKEN" \
  -d '{"name":"nightly export"}'
```

`201` with the session as `GET /auth/sessions` lists it, plus `refresh_token`:

```json
{ "id": 4, "name": "nightly export", "created_at": "…", "last_used_at": "…", "expires_at": "…", "read_only": true, "refresh_token": "…" }
```

- `name` is required, at most 64 characters after trimming; `400` otherwise.
- The refresh token is in this answer and nowhere else: it's stored as a SHA-256 hash like any session's. Put it on the box, and have the job buy its access token with `POST /auth/tokens/refresh` as in step 5.
- It lasts as any session does, 90 days unused, so a job that runs more often than that keeps it for good. Revoke it with `DELETE /auth/sessions/{id}`.
- `read_only` defaults to `true` (left out or `null`): the access tokens it buys carry a `read_only` claim, and the API answers `403` to anything they send but `GET`, `HEAD` and `OPTIONS`, so the job can read and export but not upload, delete, or make itself a token that can. A token that can write is the exception: ask for it with `"read_only": false`, and it can do whatever the user can, uploads included. Until 2026-12-25's decision the default was `false`; a session made before keeps what it was made with.

## Sessions

Each approved sign-in is a session, named after the client; a token from the account page is one too, named as asked.

- `GET /auth/sessions` lists the user's: `{id, name, created_at, last_used_at, expires_at, read_only}`.
- `DELETE /auth/sessions/{id}` revokes one. Its access token stops working at once: every token carries its session as a `sid` claim, and every request checks that the session is still there (one lookup by primary key, not cached). Its refresh token is refused from then on too.
- `POST /auth/tokens/revoke` with `{"refresh_token": "…"}` is the CLI signing itself out; `204` whether or not the token was still good.
- `DELETE /auth/session`, with the token, ends the session that token belongs to: a browser's sign-out, or a CLI's with only its access token at hand. `204`.
- A browser's sign-in (a password or a provider) is a session too, of kind `browser`, so signing out, an admin's `DELETE /admin/accounts/{id}/sessions` and, once it's built, disabling an account (ROADMAP M20 item 9) stop its token at once. It has no refresh token and lasts as long as its one access token, two hours; it isn't listed by `GET /auth/sessions`, which shows only CLI sessions and account-page tokens.
- A session lapses after 90 days without a refresh; each refresh starts the 90 days again.

## What's kept, and what isn't

- The device code and the refresh token are stored only as SHA-256 hashes; the CLI holds the only copies. A refresh token rotated away from is kept as a hash too (`cli_session_rotated_tokens`), to tell its reuse from a token never issued, until its session ends or 90 days have passed. The user code is stored as it is: it's short-lived and worth nothing without a signed-in user to approve it.
- A sign-in nobody approves is deleted when it runs out. About a hundred may be waiting at once (`429` past that), since asking for one takes no credentials; requests arriving together can run a few over.
- Approving a code signs that CLI in as you. Only approve a sign-in you started, on a terminal showing the same code: the link someone sends you is theirs, not yours.

## Deploying revocable tokens (signs every browser out once)

**The deploy that brings in the `sid` claim signs every browser out once.** Since then every access token names its session (`sid`), and a token without one is turned away with a `401`, as an expired one is. The same deploy takes the tokens' issuer and audience from config instead of `app.environment`:

| | Before | Now |
|---|---|---|
| Issuer (`iss`) | `taiga-<environment>` | `tokens.issuer`, else `auth.public_base_url` (trailing `/` dropped), else `taiga` |
| Audience (`aud`) | `taiga-<environment>-users` | `tokens.audience`, else `taiga` |

Env: `TAIGA_TOKENS_ISSUER`, `TAIGA_TOKENS_AUDIENCE`. Two deployments sharing a keypair should differ in one of them; with `auth.public_base_url` set (OIDC needs it anyway) they do by default. Changing either later signs everyone out again.

What happens to the tokens already out:

- **Browsers**: each access token in `localStorage` gets a `401` on its next call, and the user has to sign in again. Nothing is lost but the sign-in.
- **CLI sessions and account-page tokens survive.** Refresh tokens are random strings checked against `cli_sessions`, not JWTs, and their rows are kept. A client that refreshes on a `401` carries on with a token that has a `sid`; one that refreshes only near expiry fails its calls for at most the two hours its old token had left. From the first refresh on, its refresh token rotates (step 5), so a client that doesn't save the new refresh token is signed out at its second refresh: that's the change `taco` has to make (ROADMAP M20 item 15).
- **Update `taco` first.** A client that keeps sending its first refresh token, as `taco` did before it saved the rotated one, has its session ended at its second refresh. `taco` with rotation still works against a backend without it (an answer with no `refresh_token` keeps the old one), so release it before this deploys.
- Nothing needs running: migration 000031 adds the session kind and the rotated-token table, and the deploy does the rest.

## Deploying the token rename

Access tokens were issued as `trygo-<environment>` (issuer) and `trygo-<environment>-users` (audience) until M4 renamed them to `taiga-…`; since M20 item 8 the names come from config (above).
The first deploy with the rename turned every access token already out away with a `401`, as it would an expired one: each browser signed in once more.
Refresh tokens are random strings, not JWTs, so CLI sessions and account-page tokens survived it: a client that refreshes on a `401` carried on, and one that only refreshes near expiry failed its calls for at most the two hours its token had left.
