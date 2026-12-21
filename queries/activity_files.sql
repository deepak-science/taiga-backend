-- name: GetActivityFile :one
SELECT
  *
FROM
  activity_file
WHERE
  id = $1
  AND user_id = $2
LIMIT
  1;

-- name: ListActivityFilesByUser :many
SELECT
  *
FROM
  activity_file
WHERE
  user_id = $1
ORDER BY
  timestamp DESC;

-- name: CreateActivityFile :one
INSERT INTO
  activity_file (timestamp, file_repo_hash, user_id)
VALUES
  ($1, $2, $3)
ON CONFLICT (user_id, file_repo_hash) DO NOTHING
RETURNING
  *;

-- name: UpdateActivityFile :one
UPDATE activity_file
SET
  timestamp = $3,
  file_repo_hash = $4,
  updated_at = CURRENT_TIMESTAMP
WHERE
  id = $1
  AND user_id = $2
RETURNING
  *;

-- name: DeleteActivityFile :exec
DELETE FROM activity_file
WHERE
  id = $1
  AND user_id = $2;

-- name: GetActivityFileByHash :one
SELECT
  *
FROM
  activity_file
WHERE
  user_id = $1
  AND file_repo_hash = $2
ORDER BY
  id
LIMIT
  1;

-- name: ListActivityFilesWithoutWorkout :many
SELECT
  *
FROM
  activity_file
WHERE
  activity_file.user_id = $1
  AND NOT EXISTS (
    SELECT
      1
    FROM
      workouts
    WHERE
      workouts.activity_file_id = activity_file.id
  )
ORDER BY
  timestamp DESC;

-- name: SetActivityFileParseFailure :exec
-- Not updated_at: that's for what the user changed, and this is derived.
UPDATE activity_file
SET
  parse_failure = sqlc.narg(parse_failure)
WHERE
  id = sqlc.arg(id)
  AND user_id = sqlc.arg(user_id);
