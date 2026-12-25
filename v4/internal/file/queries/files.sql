-- name: CreateFile :one
INSERT INTO files (id, owner_id, filename, content_type, size_bytes, storage_key)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetFile :one
SELECT * FROM files WHERE id = $1 AND owner_id = $2;

-- name: GetFileByShareToken :one
SELECT * FROM files
WHERE share_token = sqlc.arg(token)::text
  AND (share_expires_at IS NULL OR share_expires_at > now());

-- name: ListFiles :many
SELECT * FROM files WHERE owner_id = $1
ORDER BY created_at DESC
LIMIT $2 OFFSET $3;

-- name: DeleteFile :one
DELETE FROM files WHERE id = $1 AND owner_id = $2
RETURNING storage_key;

-- name: SetShareLink :one
UPDATE files
SET share_token = sqlc.arg(token)::text,
    share_expires_at = sqlc.narg(expires_at)::timestamptz
WHERE id = sqlc.arg(id) AND owner_id = sqlc.arg(owner_id)
RETURNING *;

-- name: ClearShareLink :execrows
UPDATE files SET share_token = NULL, share_expires_at = NULL
WHERE id = $1 AND owner_id = $2;
