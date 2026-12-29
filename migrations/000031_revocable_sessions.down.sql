DROP TABLE IF EXISTS cli_session_rotated_tokens;

-- Browser sessions have no refresh token to fall back on.
DELETE FROM cli_sessions
WHERE
  kind = 'browser';

ALTER TABLE cli_sessions
DROP COLUMN kind;
