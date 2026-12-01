-- name: CreateProfile :one
INSERT INTO profiles (id, name, kind, pin_hash, preferences_json, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetProfile :one
SELECT *
FROM profiles
WHERE id = ?;

-- name: GetProfileByName :one
SELECT *
FROM profiles
WHERE name = ?;

-- name: ListProfiles :many
SELECT *
FROM profiles
ORDER BY created_at ASC, name ASC;

-- name: UpdateProfile :one
UPDATE profiles
SET name = ?,
    pin_hash = ?,
    preferences_json = ?,
    updated_at = ?
WHERE id = ?
RETURNING *;

-- name: DeleteProfile :exec
DELETE FROM profiles
WHERE id = ?;

-- name: AddProfileMember :exec
INSERT OR IGNORE INTO profile_members (household_profile_id, member_profile_id)
VALUES (?, ?);

-- name: RemoveProfileMember :exec
DELETE FROM profile_members
WHERE household_profile_id = ? AND member_profile_id = ?;

-- name: ClearProfileMembers :exec
DELETE FROM profile_members
WHERE household_profile_id = ?;

-- name: ListProfileMembers :many
SELECT p.*
FROM profiles p
INNER JOIN profile_members pm ON pm.member_profile_id = p.id
WHERE pm.household_profile_id = ?
ORDER BY p.name ASC;

-- name: ListAllProfileMembers :many
SELECT household_profile_id, member_profile_id
FROM profile_members
ORDER BY household_profile_id ASC, member_profile_id ASC;
