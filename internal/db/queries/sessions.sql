-- name: CreateSession :one
INSERT INTO sessions (
    id,
    token_hash,
    active_profile_id,
    unlocked_profiles_json,
    created_at,
    last_seen_at,
    expires_at,
    user_agent,
    ip_addr
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetSessionByTokenHash :one
SELECT *
FROM sessions
WHERE token_hash = ?;

-- name: GetSessionByID :one
SELECT *
FROM sessions
WHERE id = ?;

-- name: UpdateSessionActivity :exec
UPDATE sessions
SET last_seen_at = ?,
    expires_at = ?
WHERE id = ?;

-- name: UpdateSessionActiveProfile :exec
UPDATE sessions
SET active_profile_id = ?,
    unlocked_profiles_json = ?,
    last_seen_at = ?
WHERE id = ?;

-- name: ClearActiveProfileForOtherSessions :exec
UPDATE sessions
SET active_profile_id = NULL
WHERE active_profile_id = ? AND id <> ?;

-- name: DeleteSession :exec
DELETE FROM sessions
WHERE id = ?;

-- name: DeleteOtherSessions :exec
DELETE FROM sessions
WHERE id <> ?;

-- name: DeleteExpiredSessions :exec
DELETE FROM sessions
WHERE expires_at <= ?;
