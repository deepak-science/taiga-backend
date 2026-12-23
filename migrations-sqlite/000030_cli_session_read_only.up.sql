-- A session that may only read: its access tokens carry read_only, and the token check turns away anything but GET, HEAD and OPTIONS.
ALTER TABLE cli_sessions
ADD COLUMN read_only BOOLEAN NOT NULL DEFAULT FALSE;
