-- name: CreateDeviceAuthorization :one
INSERT INTO
  device_authorizations (
    device_code_hash,
    user_code,
    client_name,
    created_at,
    expires_at
  )
VALUES
  ($1, $2, $3, $4, $5)
RETURNING
  *;

-- name: CountDeviceAuthorizations :one
SELECT
  COUNT(*)
FROM
  device_authorizations;

-- name: DeleteExpiredDeviceAuthorizations :exec
DELETE FROM device_authorizations
WHERE
  expires_at <= $1;

-- name: GetDeviceAuthorizationByHash :one
SELECT
  *
FROM
  device_authorizations
WHERE
  device_code_hash = $1;

-- name: GetPendingDeviceAuthorization :one
-- What the approval page shows: one nobody has decided yet and that hasn't run out.
SELECT
  *
FROM
  device_authorizations
WHERE
  user_code = $1
  AND user_id IS NULL
  AND denied = FALSE
  AND expires_at > $2;

-- name: TouchDeviceAuthorization :exec
UPDATE device_authorizations
SET
  last_polled_at = $2
WHERE
  id = $1;

-- name: ApproveDeviceAuthorization :execrows
UPDATE device_authorizations
SET
  user_id = $3
WHERE
  user_code = $1
  AND user_id IS NULL
  AND denied = FALSE
  AND expires_at > $2;

-- name: DenyDeviceAuthorization :execrows
UPDATE device_authorizations
SET
  denied = TRUE
WHERE
  user_code = $1
  AND user_id IS NULL
  AND denied = FALSE
  AND expires_at > $2;

-- name: DeleteDeviceAuthorization :execrows
DELETE FROM device_authorizations
WHERE
  id = $1;

-- name: CreateCliSession :one
INSERT INTO
  cli_sessions (
    user_id,
    name,
    token_hash,
    created_at,
    last_used_at,
    expires_at,
    read_only,
    kind
  )
VALUES
  ($1, $2, $3, $4, $4, $5, $6, $7)
RETURNING
  *;

-- name: GetCliSessionByHash :one
SELECT
  *
FROM
  cli_sessions
WHERE
  token_hash = $1;

-- name: RotateCliSession :execrows
-- A refresh: the new token's hash replaces the old one, which must still be the session's, so two refreshes racing with one token can't both win.
UPDATE cli_sessions
SET
  token_hash = sqlc.arg(new_hash),
  last_used_at = sqlc.arg(now),
  expires_at = sqlc.arg(expires_at)
WHERE
  id = sqlc.arg(id)
  AND token_hash = sqlc.arg(old_hash);

-- name: CreateRotatedCliToken :exec
INSERT INTO
  cli_session_rotated_tokens (token_hash, session_id, rotated_at)
VALUES
  ($1, $2, $3);

-- name: GetRotatedCliToken :one
SELECT
  *
FROM
  cli_session_rotated_tokens
WHERE
  token_hash = $1;

-- name: DeleteCliSessionByID :exec
DELETE FROM cli_sessions
WHERE
  id = $1;

-- name: GetLiveSession :one
-- The token check, on every authenticated request: by primary key, so one indexed lookup, with whether an admin has disabled the account.
SELECT
  cli_sessions.user_id,
  cli_sessions.read_only,
  cli_sessions.expires_at,
  users.disabled_at
FROM
  cli_sessions
  JOIN users ON users.id = cli_sessions.user_id
WHERE
  cli_sessions.id = $1;

-- name: ListCliSessionsByUser :many
-- Browser sessions aren't listed: there's one per sign-in, and each lasts only as long as its token.
SELECT
  *
FROM
  cli_sessions
WHERE
  user_id = $1
  AND kind = 'cli'
ORDER BY
  last_used_at DESC,
  id DESC;

-- name: DeleteCliSession :execrows
DELETE FROM cli_sessions
WHERE
  id = $1
  AND user_id = $2;

-- name: DeleteCliSessionByHash :exec
DELETE FROM cli_sessions
WHERE
  token_hash = $1;

-- name: DeleteLapsedCliSessions :exec
DELETE FROM cli_sessions
WHERE
  expires_at <= $1;

-- name: DeleteStaleRotatedCliTokens :exec
-- Old refresh tokens of sessions that are gone (SQLite runs without foreign keys, so nothing cascades there), or rotated so long ago that the session would have lapsed.
DELETE FROM cli_session_rotated_tokens
WHERE
  rotated_at <= $1
  OR session_id NOT IN (
    SELECT
      id
    FROM
      cli_sessions
  );
