-- What a session is for: 'cli', a CLI or an account-page token with a refresh token, or 'browser', one sign-in in a browser.
-- A browser session has no refresh token (its token_hash is of a secret never handed out) and lasts as long as its one access token.
-- Every access token names its session (the sid claim), and the token check turns it away once the row is gone.
ALTER TABLE cli_sessions
ADD COLUMN kind TEXT NOT NULL DEFAULT 'cli';

-- Refresh tokens a session has rotated away from: presenting one again means it was copied, and ends the session.
CREATE TABLE cli_session_rotated_tokens (
  -- SHA-256 of the old refresh token, in hex.
  token_hash TEXT PRIMARY KEY,
  session_id INTEGER NOT NULL REFERENCES cli_sessions (id) ON DELETE CASCADE,
  rotated_at TIMESTAMP WITH TIME ZONE NOT NULL
);

CREATE INDEX idx_cli_session_rotated_tokens_session_id ON cli_session_rotated_tokens (session_id);
