-- name: UpsertTotpSecret :execrows
INSERT INTO user_totp (user_id, secret_enc)
VALUES ($1, $2)
ON CONFLICT (user_id) DO UPDATE
SET secret_enc = EXCLUDED.secret_enc, last_used_step = 0, created_at = now()
WHERE user_totp.confirmed_at IS NULL;

-- name: GetTotp :one
SELECT * FROM user_totp WHERE user_id = $1;

-- name: ConfirmTotp :execrows
UPDATE user_totp SET confirmed_at = now()
WHERE user_id = $1 AND confirmed_at IS NULL;

-- name: MarkTotpStepUsed :execrows
UPDATE user_totp SET last_used_step = $2
WHERE user_id = $1 AND last_used_step < $2;

-- name: DeleteTotp :exec
DELETE FROM user_totp WHERE user_id = $1;

-- name: CreateRecoveryCode :exec
INSERT INTO totp_recovery_codes (user_id, code_hash) VALUES ($1, $2);

-- name: UseRecoveryCode :execrows
UPDATE totp_recovery_codes SET used_at = now()
WHERE user_id = $1 AND code_hash = $2 AND used_at IS NULL;

-- name: CountUnusedRecoveryCodes :one
SELECT count(*) FROM totp_recovery_codes
WHERE user_id = $1 AND used_at IS NULL;

-- name: DeleteRecoveryCodes :exec
DELETE FROM totp_recovery_codes WHERE user_id = $1;
