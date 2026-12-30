-- name: EnqueueStaleWorkouts :execrows
-- Every user's file-backed workouts not built by the current processor; one already queued is skipped by idx_jobs_pending.
INSERT INTO
  jobs (user_id, kind, workout_id, run_at)
SELECT
  user_id,
  'process_workout',
  id,
  $2
FROM
  workouts
WHERE
  activity_file_id IS NOT NULL
  AND processor_version <> $1
ON CONFLICT DO NOTHING;

-- name: EnqueueUserWorkouts :execrows
INSERT INTO
  jobs (user_id, kind, workout_id, run_at)
SELECT
  user_id,
  'process_workout',
  id,
  $2
FROM
  workouts
WHERE
  activity_file_id IS NOT NULL
  AND workouts.user_id = $1
ON CONFLICT DO NOTHING;

-- name: ClaimJob :one
-- The outer state check makes a lost race claim nothing (postgres re-checks it after waiting on the row lock), so no SKIP LOCKED and the same SQL runs on sqlite.
-- A disabled account's jobs wait where they are, and run once it's enabled again.
UPDATE jobs
SET
  state = 'running',
  attempts = attempts + 1,
  lease_until = sqlc.arg(lease_until),
  updated_at = sqlc.arg(now)
WHERE
  id = (
    SELECT
      id
    FROM
      jobs AS due
    WHERE
      (
        (
          state = 'queued'
          AND run_at <= sqlc.arg(now)
        )
        OR (
          state = 'running'
          AND lease_until < sqlc.arg(now)
          AND due.attempts < sqlc.arg(max_attempts)
        )
      )
      AND NOT EXISTS (
        SELECT
          1
        FROM
          users
        WHERE
          users.id = due.user_id
          AND users.disabled_at IS NOT NULL
      )
    ORDER BY
      run_at,
      id
    LIMIT
      1
  )
  AND (
    state = 'queued'
    OR (
      lease_until < sqlc.arg(now)
      AND attempts < sqlc.arg(max_attempts)
    )
  )
RETURNING
  *;

-- name: KillExhaustedLeases :many
-- A running job whose lease ran out with no attempts left took its worker down (a crash or an OOM kill) every time, so it goes dead rather than round again.
UPDATE jobs
SET
  state = 'dead',
  lease_until = NULL,
  last_error = 'the last attempt never finished (the worker crashed, was killed, or ran past the lease); earlier error: ' || COALESCE(last_error, 'none'),
  updated_at = sqlc.arg(now)
WHERE
  state = 'running'
  AND lease_until < sqlc.arg(now)
  AND attempts >= sqlc.arg(max_attempts)
RETURNING
  *;

-- name: FinishJob :exec
UPDATE jobs
SET
  state = 'done',
  lease_until = NULL,
  last_error = NULL,
  updated_at = $2
WHERE
  id = $1;

-- name: RetryJobLater :exec
UPDATE jobs
SET
  state = 'queued',
  run_at = $2,
  lease_until = NULL,
  last_error = $3,
  updated_at = $4
WHERE
  id = $1;

-- name: KillJob :exec
UPDATE jobs
SET
  state = 'dead',
  lease_until = NULL,
  last_error = $2,
  updated_at = $3
WHERE
  id = $1;

-- name: RequeueDeadJob :one
UPDATE jobs
SET
  state = 'queued',
  attempts = 0,
  run_at = $3,
  updated_at = $3
WHERE
  jobs.id = $1
  AND jobs.user_id = $2
  AND jobs.state = 'dead'
  -- idx_jobs_pending allows one queued or running job per kind and workout, and a newer one may have been queued since this one died.
  AND NOT EXISTS (
    SELECT
      1
    FROM
      jobs AS pending
    WHERE
      pending.kind = jobs.kind
      AND pending.user_id = jobs.user_id
      AND COALESCE(pending.workout_id, 0) = COALESCE(jobs.workout_id, 0)
      AND pending.state IN ('queued', 'running')
  )
RETURNING
  *;

-- name: GetJob :one
SELECT
  *
FROM
  jobs
WHERE
  id = $1
  AND user_id = $2;

-- name: ListJobsByUser :many
SELECT
  *
FROM
  jobs
WHERE
  user_id = $1
ORDER BY
  id DESC
LIMIT
  $2;

-- name: ListJobsByUserAndState :many
SELECT
  *
FROM
  jobs
WHERE
  user_id = $1
  AND state = $2
ORDER BY
  id DESC
LIMIT
  $3;

-- name: DeleteJobsByWorkout :exec
DELETE FROM jobs
WHERE
  workout_id = $1
  AND user_id = $2;

-- name: DeleteDoneJobsBefore :execrows
DELETE FROM jobs
WHERE
  state = 'done'
  AND updated_at < $1;

-- name: EnqueueProcessWorkout :exec
INSERT INTO
  jobs (user_id, kind, workout_id, run_at)
VALUES
  ($1, 'process_workout', $2, $3)
ON CONFLICT DO NOTHING;

-- name: CountJobsByKindAndState :many
-- For metrics: every user's jobs, never broken down by user.
SELECT
  kind,
  state,
  COUNT(*) AS jobs
FROM
  jobs
GROUP BY
  kind,
  state;

-- name: OldestDueJob :one
-- When the longest-waiting job of a kind that could run now became due; one waiting out a retry's backoff isn't late, nor one waiting for its account to be enabled.
SELECT
  run_at
FROM
  jobs
WHERE
  kind = $1
  AND state = 'queued'
  AND run_at <= $2
  AND NOT EXISTS (
    SELECT
      1
    FROM
      users
    WHERE
      users.id = jobs.user_id
      AND users.disabled_at IS NOT NULL
  )
ORDER BY
  run_at
LIMIT
  1;

-- name: OldestExpiredLease :one
-- When the longest-lapsed lease of a running job of a kind ran out; ClaimJob takes such a job again, so it's as due as a queued one, unless its account is disabled.
SELECT
  lease_until
FROM
  jobs
WHERE
  kind = $1
  AND state = 'running'
  AND lease_until < $2
  AND NOT EXISTS (
    SELECT
      1
    FROM
      users
    WHERE
      users.id = jobs.user_id
      AND users.disabled_at IS NOT NULL
  )
ORDER BY
  lease_until
LIMIT
  1;
