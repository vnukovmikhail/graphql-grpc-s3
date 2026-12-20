package auth

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/vnukovmikhail/graphql-grpc-s3/v4/internal/auth/db"
)

func (r *PGRepository) inTx(ctx context.Context, fn func(q *db.Queries) error) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if err := fn(r.q.WithTx(tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func markStep(ctx context.Context, q *db.Queries, userID uuid.UUID, step int64) error {
	n, err := q.MarkTotpStepUsed(ctx, db.MarkTotpStepUsedParams{UserID: userID, LastUsedStep: step})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrInvalidCode
	}
	return nil
}

func replaceCodes(ctx context.Context, q *db.Queries, userID uuid.UUID, hashes [][]byte) error {
	if err := q.DeleteRecoveryCodes(ctx, userID); err != nil {
		return err
	}
	for _, h := range hashes {
		if err := q.CreateRecoveryCode(ctx, db.CreateRecoveryCodeParams{UserID: userID, CodeHash: h}); err != nil {
			return err
		}
	}
	return nil
}

func (r *PGRepository) GetTotp(ctx context.Context, userID uuid.UUID) (db.UserTotp, error) {
	t, err := r.q.GetTotp(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.UserTotp{}, ErrTotpNotSetup
	}
	return t, err
}

func (r *PGRepository) SaveTotpSecret(ctx context.Context, userID uuid.UUID, enc []byte) error {
	n, err := r.q.UpsertTotpSecret(ctx, db.UpsertTotpSecretParams{UserID: userID, SecretEnc: enc})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrTotpAlreadyEnabled
	}
	return nil
}

func (r *PGRepository) MarkTotpStepUsed(ctx context.Context, userID uuid.UUID, step int64) error {
	return markStep(ctx, r.q, userID, step)
}

func (r *PGRepository) ConfirmTotp(ctx context.Context, userID uuid.UUID, step int64, hashes [][]byte) error {
	return r.inTx(ctx, func(q *db.Queries) error {
		if err := markStep(ctx, q, userID, step); err != nil {
			return err
		}
		n, err := q.ConfirmTotp(ctx, userID)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrTotpAlreadyEnabled
		}
		return replaceCodes(ctx, q, userID, hashes)
	})
}

func (r *PGRepository) ReplaceRecoveryCodes(ctx context.Context, userID uuid.UUID, step int64, hashes [][]byte) error {
	return r.inTx(ctx, func(q *db.Queries) error {
		if err := markStep(ctx, q, userID, step); err != nil {
			return err
		}
		return replaceCodes(ctx, q, userID, hashes)
	})
}

func (r *PGRepository) DisableTotp(ctx context.Context, userID uuid.UUID, step int64) error {
	return r.inTx(ctx, func(q *db.Queries) error {
		if err := markStep(ctx, q, userID, step); err != nil {
			return err
		}
		if err := q.DeleteRecoveryCodes(ctx, userID); err != nil {
			return err
		}
		return q.DeleteTotp(ctx, userID)
	})
}

func (r *PGRepository) UseRecoveryCode(ctx context.Context, userID uuid.UUID, hash []byte) error {
	n, err := r.q.UseRecoveryCode(ctx, db.UseRecoveryCodeParams{UserID: userID, CodeHash: hash})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrInvalidCode
	}
	return nil
}

func (r *PGRepository) CountUnusedRecoveryCodes(ctx context.Context, userID uuid.UUID) (int, error) {
	n, err := r.q.CountUnusedRecoveryCodes(ctx, userID)
	return int(n), err
}
