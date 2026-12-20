package auth

import (
	"context"
	"errors"
	"net/mail"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/vnukovmikhail/graphql-grpc-s3/v4/internal/auth/db"
	"github.com/vnukovmikhail/graphql-grpc-s3/v4/internal/platform/jwtauth"
)

type Repository interface {
	CreateUser(ctx context.Context, email, passwordHash, displayName string) (db.User, error)
	GetUserByEmail(ctx context.Context, email string) (db.User, error)
	GetUserByID(ctx context.Context, id uuid.UUID) (db.User, error)

	CreateRefreshToken(ctx context.Context, p db.CreateRefreshTokenParams) error
	GetRefreshTokenByHash(ctx context.Context, hash []byte) (db.RefreshToken, error)
	RotateRefreshToken(ctx context.Context, oldID uuid.UUID, p db.CreateRefreshTokenParams) error
	RevokeRefreshToken(ctx context.Context, id uuid.UUID) error
	RevokeAllUserTokens(ctx context.Context, userID uuid.UUID) error

	GetTotp(ctx context.Context, userID uuid.UUID) (db.UserTotp, error)
	SaveTotpSecret(ctx context.Context, userID uuid.UUID, enc []byte) error
	MarkTotpStepUsed(ctx context.Context, userID uuid.UUID, step int64) error
	ConfirmTotp(ctx context.Context, userID uuid.UUID, step int64, hashes [][]byte) error
	ReplaceRecoveryCodes(ctx context.Context, userID uuid.UUID, step int64, hashes [][]byte) error
	DisableTotp(ctx context.Context, userID uuid.UUID, step int64) error
	UseRecoveryCode(ctx context.Context, userID uuid.UUID, hash []byte) error
	CountUnusedRecoveryCodes(ctx context.Context, userID uuid.UUID) (int, error)
}

type Config struct {
	JWTSecret  []byte
	AccessTTL  time.Duration
	RefreshTTL time.Duration
	TOTPKey    []byte
	Issuer     string
}

type Service struct {
	repo    Repository
	limiter *Limiter
	cfg     Config
}

func NewService(repo Repository, limiter *Limiter, cfg Config) *Service {
	return &Service{repo: repo, limiter: limiter, cfg: cfg}
}

type TokenPair struct {
	AccessToken      string
	RefreshToken     string
	AccessExpiresAt  time.Time
	RefreshExpiresAt time.Time
}

type MFAChallenge struct {
	Token     string
	ExpiresAt time.Time
}

type AuthResult struct {
	User   db.User
	Tokens *TokenPair
	MFA    *MFAChallenge
}

type RegisterParams struct {
	Email       string
	Password    string
	DisplayName string
}

type LoginParams struct {
	Email    string
	Password string
}

var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("dummy-password"), bcrypt.DefaultCost)

func normalizeEmail(e string) string {
	return strings.ToLower(strings.TrimSpace(e))
}

func (s *Service) Register(ctx context.Context, p RegisterParams) (*AuthResult, error) {
	email := normalizeEmail(p.Email)
	if _, err := mail.ParseAddress(email); err != nil {
		return nil, ErrInvalidArgument
	}
	if len(p.Password) < 8 || len(p.Password) > 72 {
		return nil, ErrInvalidArgument
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(p.Password), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}

	user, err := s.repo.CreateUser(ctx, email, string(hash), strings.TrimSpace(p.DisplayName))
	if err != nil {
		return nil, err
	}
	return s.issue(ctx, user)
}

func (s *Service) Login(ctx context.Context, p LoginParams) (*AuthResult, error) {
	user, err := s.repo.GetUserByEmail(ctx, normalizeEmail(p.Email))
	if err != nil {
		if errors.Is(err, ErrInvalidCredentials) {
			_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(p.Password))
		}
		return nil, err
	}
	if bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(p.Password)) != nil {
		return nil, ErrInvalidCredentials
	}

	t, err := s.repo.GetTotp(ctx, user.ID)
	switch {
	case err == nil && t.ConfirmedAt != nil:
		token, exp, err := jwtauth.SignMFA(s.cfg.JWTSecret, user.ID, mfaTTL)
		if err != nil {
			return nil, err
		}
		return &AuthResult{User: user, MFA: &MFAChallenge{Token: token, ExpiresAt: exp}}, nil
	case err != nil && !errors.Is(err, ErrTotpNotSetup):
		return nil, err
	}
	return s.issue(ctx, user)
}

func (s *Service) Refresh(ctx context.Context, raw string) (*TokenPair, error) {
	old, err := s.repo.GetRefreshTokenByHash(ctx, HashRefresh(raw))
	if err != nil {
		return nil, err
	}

	if old.RevokedAt != nil {
		_ = s.repo.RevokeAllUserTokens(ctx, old.UserID)
		return nil, ErrInvalidCredentials
	}
	if time.Now().After(old.ExpiresAt) {
		return nil, ErrInvalidCredentials
	}

	pair, params, err := s.newTokenPair(old.UserID)
	if err != nil {
		return nil, err
	}
	if err := s.repo.RotateRefreshToken(ctx, old.ID, params); err != nil {
		return nil, err
	}
	return pair, nil
}

func (s *Service) Logout(ctx context.Context, raw string) error {
	t, err := s.repo.GetRefreshTokenByHash(ctx, HashRefresh(raw))
	if err != nil {
		if errors.Is(err, ErrInvalidCredentials) {
			return nil
		}
		return err
	}
	return s.repo.RevokeRefreshToken(ctx, t.ID)
}

func (s *Service) LogoutAll(ctx context.Context, userID uuid.UUID) error {
	return s.repo.RevokeAllUserTokens(ctx, userID)
}

func (s *Service) GetUser(ctx context.Context, id uuid.UUID) (db.User, bool, error) {
	u, err := s.repo.GetUserByID(ctx, id)
	if err != nil {
		return db.User{}, false, err
	}
	enabled, err := s.TotpEnabled(ctx, id)
	return u, enabled, err
}

func (s *Service) issue(ctx context.Context, user db.User) (*AuthResult, error) {
	pair, params, err := s.newTokenPair(user.ID)
	if err != nil {
		return nil, err
	}
	if err := s.repo.CreateRefreshToken(ctx, params); err != nil {
		return nil, err
	}
	return &AuthResult{User: user, Tokens: pair}, nil
}

func (s *Service) newTokenPair(userID uuid.UUID) (*TokenPair, db.CreateRefreshTokenParams, error) {
	access, accessExp, err := jwtauth.Sign(s.cfg.JWTSecret, userID, s.cfg.AccessTTL)
	if err != nil {
		return nil, db.CreateRefreshTokenParams{}, err
	}
	raw, hash, err := NewRefresh()
	if err != nil {
		return nil, db.CreateRefreshTokenParams{}, err
	}
	refreshExp := time.Now().Add(s.cfg.RefreshTTL)

	return &TokenPair{
			AccessToken:      access,
			RefreshToken:     raw,
			AccessExpiresAt:  accessExp,
			RefreshExpiresAt: refreshExp,
		}, db.CreateRefreshTokenParams{
			UserID:    userID,
			TokenHash: hash,
			ExpiresAt: refreshExp,
		}, nil
}
