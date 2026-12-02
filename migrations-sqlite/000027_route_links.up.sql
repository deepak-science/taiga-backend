-- Routes of different sports over the same ground (a loop both walked and run), rebuilt by every route detection; one row each way.
-- Routes stay per sport, so times are only compared within one.
CREATE TABLE route_links (
  route_id INTEGER NOT NULL REFERENCES routes (id) ON DELETE CASCADE,
  linked_route_id INTEGER NOT NULL REFERENCES routes (id) ON DELETE CASCADE,
  user_id INTEGER NOT NULL REFERENCES users (id),
  PRIMARY KEY (route_id, linked_route_id)
);

CREATE INDEX idx_route_links_user_id ON route_links (user_id);

-- Regroup every user with routes once, so their links are there without waiting for a workout to change; one pending detection per user (idx_jobs_pending).
INSERT INTO
  jobs (user_id, kind, run_at)
SELECT DISTINCT
  routes.user_id,
  'detect_routes',
  CURRENT_TIMESTAMP
FROM
  routes
WHERE
  NOT EXISTS (
    SELECT
      1
    FROM
      jobs
    WHERE
      jobs.user_id = routes.user_id
      AND jobs.kind = 'detect_routes'
      AND jobs.state IN ('queued', 'running')
  );
