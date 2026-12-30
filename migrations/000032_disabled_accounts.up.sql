-- When an admin disabled the account; null while it's enabled.
-- The token check reads it with the session, so a disabled account's tokens stop at once, and no sign-in starts a session for it.
ALTER TABLE users
ADD COLUMN disabled_at TIMESTAMP WITH TIME ZONE;
