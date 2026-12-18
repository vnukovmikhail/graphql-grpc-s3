package grpcserver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	authv1 "github.com/vnukovmikhail/graphql-grpc-s3/v3/pkg/pb/auth/v1"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type AuthServer struct {
	authv1.UnimplementedAuthServiceServer
	db         *pgxpool.Pool
	rdb        *redis.Client
	jwtSecret  []byte
	accessTTL  time.Duration
	refreshTTL time.Duration
}

func NewAuthServer(db *pgxpool.Pool, rdb *redis.Client, jwtSecret string) *AuthServer {
	return &AuthServer{
		db:         db,
		rdb:        rdb,
		jwtSecret:  []byte(jwtSecret),
		accessTTL:  15 * time.Minute,
		refreshTTL: 7 * 24 * time.Hour,
	}
}

func (s *AuthServer) signAccessToken(userID string, now, exp time.Time) (string, error) {
	claims := jwt.MapClaims{
		"sub": userID,
		"iat": now.Unix(),
		"exp": exp.Unix(),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(s.jwtSecret)
}

func generateRandomToken(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (s *AuthServer) Register(ctx context.Context, req *authv1.RegisterRequest) (*authv1.RegisterResponse, error) {
	email := strings.ToLower(strings.TrimSpace(req.GetEmail()))
	password := req.GetPassword()
	displayName := strings.TrimSpace(req.GetDisplayName())

	if email == "" || len(password) < 6 {
		return nil, status.Error(codes.InvalidArgument, "email is required and password must be at least 6 chars")
	}

	hashBytes, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "hash password: %v", err)
	}

	rawRefresh, err := generateRandomToken(32)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "generate refresh token: %v", err)
	}
	refreshSum := sha256.Sum256([]byte(rawRefresh))

	now := time.Now().UTC()
	accessExp := now.Add(s.accessTTL)
	refreshExp := now.Add(s.refreshTTL)

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "begin tx: %v", err)
	}
	defer tx.Rollback(ctx)

	var (
		userID    string
		createdAt time.Time
	)
	err = tx.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, display_name)
		VALUES ($1, $2, $3)
		RETURNING id::text, created_at
	`, email, string(hashBytes), displayName).Scan(&userID, &createdAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, status.Error(codes.AlreadyExists, "user with this email already exists")
		}
		return nil, status.Errorf(codes.Internal, "insert user: %v", err)
	}

	var tokenID string
	err = tx.QueryRow(ctx, `
		INSERT INTO refresh_tokens (user_id, token_hash, expires_at)
		VALUES ($1::uuid, $2, $3)
		RETURNING id::text
	`, userID, refreshSum[:], refreshExp).Scan(&tokenID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "insert refresh token: %v", err)
	}

	accessToken, err := s.signAccessToken(userID, now, accessExp)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "sign access token: %v", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, status.Errorf(codes.Internal, "commit tx: %v", err)
	}

	// Кладём сессию в Redis с TTL до истечения refresh-токена
	if s.rdb != nil {
		sessionKey := fmt.Sprintf("auth:refresh:%x", refreshSum[:])
		if err := s.rdb.Set(ctx, sessionKey, userID, s.refreshTTL).Err(); err != nil {
			return nil, status.Errorf(codes.Internal, "save session in redis: %v", err)
		}
	}

	return &authv1.RegisterResponse{
		User: &authv1.User{
			Id:          userID,
			Email:       email,
			DisplayName: displayName,
			CreatedAt:   timestamppb.New(createdAt.UTC()),
		},
		Tokens: &authv1.TokenPair{
			AccessToken:      accessToken,
			RefreshToken:     rawRefresh,
			AccessExpiresAt:  timestamppb.New(accessExp),
			RefreshExpiresAt: timestamppb.New(refreshExp),
		},
	}, nil
}

func (s *AuthServer) Login(ctx context.Context, req *authv1.LoginRequest) (*authv1.LoginResponse, error) {
	email := strings.ToLower(strings.TrimSpace(req.GetEmail()))
	password := req.GetPassword()

	if email == "" || password == "" {
		return nil, status.Error(codes.InvalidArgument, "email and password are required")
	}

	var (
		userID       string
		passwordHash string
		displayName  string
		createdAt    time.Time
	)

	err := s.db.QueryRow(ctx, `
		SELECT id::text, password_hash, display_name, created_at
		FROM users
		WHERE lower(email) = $1
	`, email).Scan(&userID, &passwordHash, &displayName, &createdAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, status.Error(codes.Unauthenticated, "invalid email or password")
		}
		return nil, status.Errorf(codes.Internal, "query user: %v", err)
	}

	if err := bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(password)); err != nil {
		return nil, status.Error(codes.Unauthenticated, "invalid email or password")
	}

	rawRefresh, err := generateRandomToken(32)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "generate refresh token: %v", err)
	}
	refreshSum := sha256.Sum256([]byte(rawRefresh))

	now := time.Now().UTC()
	accessExp := now.Add(s.accessTTL)
	refreshExp := now.Add(s.refreshTTL)

	var tokenID string
	err = s.db.QueryRow(ctx, `
		INSERT INTO refresh_tokens (user_id, token_hash, expires_at)
		VALUES ($1::uuid, $2, $3)
		RETURNING id::text
	`, userID, refreshSum[:], refreshExp).Scan(&tokenID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "insert refresh token: %v", err)
	}

	accessToken, err := s.signAccessToken(userID, now, accessExp)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "sign access token: %v", err)
	}

	if s.rdb != nil {
		sessionKey := fmt.Sprintf("auth:refresh:%x", refreshSum[:])
		if err := s.rdb.Set(ctx, sessionKey, userID, s.refreshTTL).Err(); err != nil {
			return nil, status.Errorf(codes.Internal, "save session in redis: %v", err)
		}
	}

	return &authv1.LoginResponse{
		User: &authv1.User{
			Id:          userID,
			Email:       email,
			DisplayName: displayName,
			CreatedAt:   timestamppb.New(createdAt.UTC()),
		},
		Tokens: &authv1.TokenPair{
			AccessToken:      accessToken,
			RefreshToken:     rawRefresh,
			AccessExpiresAt:  timestamppb.New(accessExp),
			RefreshExpiresAt: timestamppb.New(refreshExp),
		},
	}, nil
}

func (s *AuthServer) RefreshToken(ctx context.Context, req *authv1.RefreshTokenRequest) (*authv1.RefreshTokenResponse, error) {
	rawRefresh := strings.TrimSpace(req.GetRefreshToken())
	if rawRefresh == "" {
		return nil, status.Error(codes.InvalidArgument, "refresh_token is required")
	}

	oldSum := sha256.Sum256([]byte(rawRefresh))
	now := time.Now().UTC()

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "begin tx: %v", err)
	}
	defer tx.Rollback(ctx)

	var (
		tokenID   string
		userID    string
		expiresAt time.Time
		revokedAt *time.Time
	)

	err = tx.QueryRow(ctx, `
		SELECT id::text, user_id::text, expires_at, revoked_at
		FROM refresh_tokens
		WHERE token_hash = $1
		FOR UPDATE
	`, oldSum[:]).Scan(&tokenID, &userID, &expiresAt, &revokedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, status.Error(codes.Unauthenticated, "invalid refresh token")
		}
		return nil, status.Errorf(codes.Internal, "query refresh token: %v", err)
	}

	// Если токен уже отозван — отзываем все активные сессии пользователя и отклоняем запрос
	if revokedAt != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE refresh_tokens
			SET revoked_at = $1
			WHERE user_id = $2::uuid AND revoked_at IS NULL
		`, now, userID); err != nil {
			return nil, status.Errorf(codes.Internal, "revoke user tokens: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, status.Errorf(codes.Internal, "commit revoke tx: %v", err)
		}
		return nil, status.Error(codes.Unauthenticated, "refresh token has been revoked")
	}

	if !expiresAt.After(now) {
		return nil, status.Error(codes.Unauthenticated, "refresh token expired")
	}

	// Помечаем текущий refresh-токен отозванным
	if _, err := tx.Exec(ctx, `
		UPDATE refresh_tokens
		SET revoked_at = $1
		WHERE id = $2::uuid
	`, now, tokenID); err != nil {
		return nil, status.Errorf(codes.Internal, "mark refresh token revoked: %v", err)
	}

	// Генерируем новую пару токенов (ротация)
	newRawRefresh, err := generateRandomToken(32)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "generate refresh token: %v", err)
	}
	newSum := sha256.Sum256([]byte(newRawRefresh))

	accessExp := now.Add(s.accessTTL)
	refreshExp := now.Add(s.refreshTTL)

	var newTokenID string
	err = tx.QueryRow(ctx, `
		INSERT INTO refresh_tokens (user_id, token_hash, expires_at)
		VALUES ($1::uuid, $2, $3)
		RETURNING id::text
	`, userID, newSum[:], refreshExp).Scan(&newTokenID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "insert new refresh token: %v", err)
	}

	accessToken, err := s.signAccessToken(userID, now, accessExp)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "sign access token: %v", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, status.Errorf(codes.Internal, "commit refresh tx: %v", err)
	}

	if s.rdb != nil {
		oldKey := fmt.Sprintf("auth:refresh:%x", oldSum[:])
		newKey := fmt.Sprintf("auth:refresh:%x", newSum[:])

		pipe := s.rdb.Pipeline()
		pipe.Del(ctx, oldKey)
		pipe.Set(ctx, newKey, userID, s.refreshTTL)
		if _, err := pipe.Exec(ctx); err != nil {
			return nil, status.Errorf(codes.Internal, "update session in redis: %v", err)
		}
	}

	return &authv1.RefreshTokenResponse{
		Tokens: &authv1.TokenPair{
			AccessToken:      accessToken,
			RefreshToken:     newRawRefresh,
			AccessExpiresAt:  timestamppb.New(accessExp),
			RefreshExpiresAt: timestamppb.New(refreshExp),
		},
	}, nil
}

func (s *AuthServer) Logout(ctx context.Context, req *authv1.LogoutRequest) (*authv1.LogoutResponse, error) {
	rawRefresh := strings.TrimSpace(req.GetRefreshToken())
	if rawRefresh == "" {
		return nil, status.Error(codes.InvalidArgument, "refresh_token is required")
	}

	tokenSum := sha256.Sum256([]byte(rawRefresh))
	now := time.Now().UTC()

	// Помечаем токен отозванным в Postgres, если он ещё не отозван
	_, err := s.db.Exec(ctx, `
		UPDATE refresh_tokens
		SET revoked_at = COALESCE(revoked_at, $1)
		WHERE token_hash = $2
	`, now, tokenSum[:])
	if err != nil {
		return nil, status.Errorf(codes.Internal, "revoke refresh token: %v", err)
	}

	// Удаляем активную сессию из Redis
	if s.rdb != nil {
		sessionKey := fmt.Sprintf("auth:refresh:%x", tokenSum[:])
		if err := s.rdb.Del(ctx, sessionKey).Err(); err != nil {
			return nil, status.Errorf(codes.Internal, "delete session from redis: %v", err)
		}
	}

	return &authv1.LogoutResponse{}, nil
}

func (s *AuthServer) ValidateToken(ctx context.Context, req *authv1.ValidateTokenRequest) (*authv1.ValidateTokenResponse, error) {
	rawToken := strings.TrimSpace(req.GetAccessToken())
	if rawToken == "" {
		return nil, status.Error(codes.Unauthenticated, "access_token is required")
	}

	// Удобно принимать как чистый JWT, так и строку вида "Bearer <token>"
	tokenStr := strings.TrimSpace(strings.TrimPrefix(rawToken, "Bearer "))

	claims := jwt.MapClaims{}
	parsed, err := jwt.ParseWithClaims(tokenStr, claims, func(token *jwt.Token) (any, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok || token.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return s.jwtSecret, nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
	if err != nil || !parsed.Valid {
		return nil, status.Error(codes.Unauthenticated, "invalid or expired access token")
	}

	userID, ok := claims["sub"].(string)
	if !ok || strings.TrimSpace(userID) == "" {
		return nil, status.Error(codes.Unauthenticated, "token subject is missing")
	}

	expTime, err := claims.GetExpirationTime()
	if err != nil || expTime == nil {
		return nil, status.Error(codes.Unauthenticated, "token expiration is missing")
	}

	// Опциональная проверка блэклиста в Redis, если решишь класть туда отозванные access-токены
	if s.rdb != nil {
		revokedKey := fmt.Sprintf("auth:revoked_access:%x", sha256.Sum256([]byte(tokenStr)))
		exists, err := s.rdb.Exists(ctx, revokedKey).Result()
		if err != nil {
			return nil, status.Errorf(codes.Internal, "check revoked token in redis: %v", err)
		}
		if exists > 0 {
			return nil, status.Error(codes.Unauthenticated, "access token has been revoked")
		}
	}

	return &authv1.ValidateTokenResponse{
		UserId:    userID,
		ExpiresAt: timestamppb.New(expTime.Time.UTC()),
	}, nil
}

func (s *AuthServer) GetMe(ctx context.Context, req *authv1.GetMeRequest) (*authv1.GetMeResponse, error) {
	userID := strings.TrimSpace(req.GetUserId())
	if userID == "" {
		return nil, status.Error(codes.InvalidArgument, "user_id is required")
	}

	if _, err := uuid.Parse(userID); err != nil {
		return nil, status.Error(codes.InvalidArgument, "user_id must be a valid UUID")
	}

	var (
		id          string
		email       string
		displayName string
		createdAt   time.Time
	)

	err := s.db.QueryRow(ctx, `
		SELECT id::text, email, display_name, created_at
		FROM users
		WHERE id = $1::uuid
	`, userID).Scan(&id, &email, &displayName, &createdAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, status.Error(codes.NotFound, "user not found")
		}
		return nil, status.Errorf(codes.Internal, "query user by id: %v", err)
	}

	return &authv1.GetMeResponse{
		User: &authv1.User{
			Id:          id,
			Email:       email,
			DisplayName: displayName,
			CreatedAt:   timestamppb.New(createdAt.UTC()),
		},
	}, nil
}
