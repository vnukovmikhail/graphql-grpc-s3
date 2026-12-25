package file

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/vnukovmikhail/graphql-grpc-s3/v4/internal/file/db"
)

type PGRepository struct {
	q *db.Queries
}

func NewPGRepository(pool *pgxpool.Pool) *PGRepository {
	return &PGRepository{q: db.New(pool)}
}

func (r *PGRepository) CreateFile(ctx context.Context, p db.CreateFileParams) (db.File, error) {
	return r.q.CreateFile(ctx, p)
}

func (r *PGRepository) GetFile(ctx context.Context, id, ownerID uuid.UUID) (db.File, error) {
	f, err := r.q.GetFile(ctx, db.GetFileParams{ID: id, OwnerID: ownerID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.File{}, ErrNotFound
	}
	return f, err
}

func (r *PGRepository) ListFiles(ctx context.Context, ownerID uuid.UUID, limit, offset int32) ([]db.File, error) {
	return r.q.ListFiles(ctx, db.ListFilesParams{OwnerID: ownerID, Limit: limit, Offset: offset})
}

func (r *PGRepository) DeleteFile(ctx context.Context, id, ownerID uuid.UUID) (string, error) {
	key, err := r.q.DeleteFile(ctx, db.DeleteFileParams{ID: id, OwnerID: ownerID})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return key, err
}

func (r *PGRepository) SetShareLink(ctx context.Context, id, ownerID uuid.UUID, token string, expiresAt *time.Time) (db.File, error) {
	f, err := r.q.SetShareLink(ctx, db.SetShareLinkParams{
		ID:        id,
		OwnerID:   ownerID,
		Token:     token,
		ExpiresAt: expiresAt,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.File{}, ErrNotFound
	}
	return f, err
}

func (r *PGRepository) ClearShareLink(ctx context.Context, id, ownerID uuid.UUID) error {
	n, err := r.q.ClearShareLink(ctx, db.ClearShareLinkParams{ID: id, OwnerID: ownerID})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *PGRepository) GetFileByShareToken(ctx context.Context, token string) (db.File, error) {
	f, err := r.q.GetFileByShareToken(ctx, token)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.File{}, ErrNotFound
	}
	return f, err
}
