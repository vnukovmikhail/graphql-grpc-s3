package file

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/vnukovmikhail/graphql-grpc-s3/v4/internal/file/db"
)

type Repository interface {
	CreateFile(ctx context.Context, p db.CreateFileParams) (db.File, error)
	GetFile(ctx context.Context, id, ownerID uuid.UUID) (db.File, error)
	ListFiles(ctx context.Context, ownerID uuid.UUID, limit, offset int32) ([]db.File, error)
	DeleteFile(ctx context.Context, id, ownerID uuid.UUID) (string, error)
	SetShareLink(ctx context.Context, id, ownerID uuid.UUID, token string, expiresAt *time.Time) (db.File, error)
	ClearShareLink(ctx context.Context, id, ownerID uuid.UUID) error
	GetFileByShareToken(ctx context.Context, token string) (db.File, error)
}

type ObjectStore interface {
	Put(ctx context.Context, key string, r io.Reader, contentType string) (int64, error)
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
}

type Service struct {
	repo    Repository
	store   ObjectStore
	maxSize int64
}

func NewService(repo Repository, store ObjectStore, maxSize int64) *Service {
	return &Service{repo: repo, store: store, maxSize: maxSize}
}

type limitReader struct {
	r        io.Reader
	left     int64
	exceeded bool
}

func (l *limitReader) Read(p []byte) (int, error) {
	if l.exceeded {
		return 0, ErrTooLarge
	}
	n, err := l.r.Read(p)
	if int64(n) > l.left {
		l.exceeded = true
		return 0, ErrTooLarge
	}
	l.left -= int64(n)
	return n, err
}

func (s *Service) Upload(ctx context.Context, ownerID uuid.UUID, filename, contentType string, body io.Reader) (db.File, error) {
	filename = sanitizeFilename(filename)
	if filename == "" {
		return db.File{}, ErrInvalidArgument
	}

	fileID := uuid.New()
	key := ownerID.String() + "/" + fileID.String()

	lim := &limitReader{r: body, left: s.maxSize}
	br := bufio.NewReader(lim)
	contentType = resolveContentType(contentType, br)

	size, err := s.store.Put(ctx, key, br, contentType)
	if err != nil {
		if lim.exceeded {
			return db.File{}, ErrTooLarge
		}
		return db.File{}, err
	}

	f, err := s.repo.CreateFile(ctx, db.CreateFileParams{
		ID:          fileID,
		OwnerID:     ownerID,
		Filename:    filename,
		ContentType: contentType,
		SizeBytes:   size,
		StorageKey:  key,
	})
	if err != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = s.store.Delete(cctx, key)
		return db.File{}, err
	}
	return f, nil
}

func (s *Service) Open(ctx context.Context, ownerID, fileID uuid.UUID) (db.File, io.ReadCloser, error) {
	f, err := s.repo.GetFile(ctx, fileID, ownerID)
	if err != nil {
		return db.File{}, nil, err
	}
	body, err := s.store.Get(ctx, f.StorageKey)
	if err != nil {
		return db.File{}, nil, err
	}
	return f, body, nil
}

func (s *Service) Get(ctx context.Context, ownerID, fileID uuid.UUID) (db.File, error) {
	return s.repo.GetFile(ctx, fileID, ownerID)
}

func (s *Service) List(ctx context.Context, ownerID uuid.UUID, limit, offset int32) ([]db.File, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	return s.repo.ListFiles(ctx, ownerID, limit, offset)
}

func (s *Service) Delete(ctx context.Context, ownerID, fileID uuid.UUID) error {
	key, err := s.repo.DeleteFile(ctx, fileID, ownerID)
	if err != nil {
		return err
	}
	if err := s.store.Delete(ctx, key); err != nil {
		slog.Error("delete object", "key", key, "err", err)
	}
	return nil
}

func resolveContentType(declared string, br *bufio.Reader) string {
	if mt, _, err := mime.ParseMediaType(declared); err == nil && mt != "" {
		return mt
	}
	head, _ := br.Peek(512)
	return http.DetectContentType(head)
}

func sanitizeFilename(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = path.Base(name)
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || name == "/" {
		return ""
	}
	if utf8.RuneCountInString(name) > 255 {
		name = string([]rune(name)[:255])
	}
	return name
}

const maxShareTTL = 365 * 24 * time.Hour

func (s *Service) CreateShareLink(ctx context.Context, ownerID, fileID uuid.UUID, ttl time.Duration) (db.File, error) {
	if ttl < 0 || ttl > maxShareTTL {
		return db.File{}, ErrInvalidArgument
	}
	token, err := newShareToken()
	if err != nil {
		return db.File{}, err
	}
	var expiresAt *time.Time
	if ttl > 0 {
		t := time.Now().Add(ttl)
		expiresAt = &t
	}
	return s.repo.SetShareLink(ctx, fileID, ownerID, token, expiresAt)
}

func (s *Service) RevokeShareLink(ctx context.Context, ownerID, fileID uuid.UUID) error {
	return s.repo.ClearShareLink(ctx, fileID, ownerID)
}

func (s *Service) OpenByToken(ctx context.Context, token string) (db.File, io.ReadCloser, error) {
	if token == "" {
		return db.File{}, nil, ErrNotFound
	}
	f, err := s.repo.GetFileByShareToken(ctx, token)
	if err != nil {
		return db.File{}, nil, err
	}
	body, err := s.store.Get(ctx, f.StorageKey)
	if err != nil {
		return db.File{}, nil, err
	}
	return f, body, nil
}

func newShareToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
