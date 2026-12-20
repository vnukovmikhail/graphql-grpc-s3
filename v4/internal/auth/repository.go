package auth

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/vnukovmikhail/graphql-grpc-s3/v4/internal/auth/db"
)

type PGRepository struct {
	pool *pgxpool.Pool
	q    *db.Queries
}

func NewPGRepository(pool *pgxpool.Pool) *PGRepository {
	return &PGRepository{pool: pool, q: db.New(pool)}
}

func (r *PGRepository) CreateUser(ctx context.Context, email, passwordHash, displayName string) (db.User, error) {
	u, err := r.q.CreateUser(ctx, db.CreateUserParams{
		Email:        email,
		PasswordHash: passwordHash,
		DisplayName:  displayName,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return db.User{}, ErrEmailTaken
		}
		return db.User{}, err
	}
	return u, nil
}

func (r *PGRepository) GetUserByEmail(ctx context.Context, email string) (db.User, error) {
	u, err := r.q.GetUserByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.User{}, ErrInvalidCredentials
	}
	return u, err
}

func (r *PGRepository) GetUserByID(ctx context.Context, id uuid.UUID) (db.User, error) {
	u, err := r.q.GetUserByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.User{}, ErrInvalidCredentials
	}
	return u, err
}

func (r *PGRepository) CreateRefreshToken(ctx context.Context, p db.CreateRefreshTokenParams) error {
	_, err := r.q.CreateRefreshToken(ctx, p)
	return err
}

func (r *PGRepository) GetRefreshTokenByHash(ctx context.Context, hash []byte) (db.RefreshToken, error) {
	t, err := r.q.GetRefreshTokenByHash(ctx, hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.RefreshToken{}, ErrInvalidCredentials
	}
	return t, err
}

func (r *PGRepository) RevokeRefreshToken(ctx context.Context, id uuid.UUID) error {
	_, err := r.q.RevokeRefreshToken(ctx, id)
	return err
}

func (r *PGRepository) RevokeAllUserTokens(ctx context.Context, userID uuid.UUID) error {
	return r.q.RevokeAllUserTokens(ctx, userID)
}

func (r *PGRepository) RotateRefreshToken(ctx context.Context, oldID uuid.UUID, p db.CreateRefreshTokenParams) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	q := r.q.WithTx(tx)

	n, err := q.RevokeRefreshToken(ctx, oldID)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrInvalidCredentials
	}
	if _, err := q.CreateRefreshToken(ctx, p); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
