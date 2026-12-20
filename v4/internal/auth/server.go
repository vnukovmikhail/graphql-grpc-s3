package auth

import (
	"context"
	"errors"
	"log/slog"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/vnukovmikhail/graphql-grpc-s3/v4/internal/auth/db"
	authv1 "github.com/vnukovmikhail/graphql-grpc-s3/v4/pkg/pb/proto/auth/v1"
)

type AuthServer struct {
	authv1.UnimplementedAuthServiceServer
	svc *Service
}

func NewAuthServer(svc *Service) *AuthServer {
	return &AuthServer{svc: svc}
}

func (s *AuthServer) Register(ctx context.Context, req *authv1.RegisterRequest) (*authv1.RegisterResponse, error) {
	res, err := s.svc.Register(ctx, RegisterParams{
		Email:       req.GetEmail(),
		Password:    req.GetPassword(),
		DisplayName: req.GetDisplayName(),
	})
	if err != nil {
		return nil, toStatus(err)
	}
	return &authv1.RegisterResponse{
		User:   toProtoUser(res.User, false),
		Tokens: toProtoTokens(res.Tokens),
	}, nil
}

func (s *AuthServer) Login(ctx context.Context, req *authv1.LoginRequest) (*authv1.LoginResponse, error) {
	res, err := s.svc.Login(ctx, LoginParams{
		Email:    req.GetEmail(),
		Password: req.GetPassword(),
	})
	if err != nil {
		return nil, toStatus(err)
	}
	if res.MFA != nil {
		return &authv1.LoginResponse{
			Result: &authv1.LoginResponse_MfaChallenge{
				MfaChallenge: &authv1.MfaChallenge{
					MfaToken:  res.MFA.Token,
					ExpiresAt: timestamppb.New(res.MFA.ExpiresAt),
				},
			},
		}, nil
	}
	return &authv1.LoginResponse{
		Result: &authv1.LoginResponse_Success{Success: toAuthSuccess(res, false)},
	}, nil
}

func (s *AuthServer) RefreshToken(ctx context.Context, req *authv1.RefreshTokenRequest) (*authv1.RefreshTokenResponse, error) {
	pair, err := s.svc.Refresh(ctx, req.GetRefreshToken())
	if err != nil {
		return nil, toStatus(err)
	}
	return &authv1.RefreshTokenResponse{Tokens: toProtoTokens(pair)}, nil
}

func (s *AuthServer) Logout(ctx context.Context, req *authv1.LogoutRequest) (*authv1.LogoutResponse, error) {
	if err := s.svc.Logout(ctx, req.GetRefreshToken()); err != nil {
		return nil, toStatus(err)
	}
	return &authv1.LogoutResponse{}, nil
}

func (s *AuthServer) LogoutAll(ctx context.Context, req *authv1.LogoutAllRequest) (*authv1.LogoutAllResponse, error) {
	id, err := uuid.Parse(req.GetUserId())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid user id")
	}
	if err := s.svc.LogoutAll(ctx, id); err != nil {
		return nil, toStatus(err)
	}
	return &authv1.LogoutAllResponse{}, nil
}

func (s *AuthServer) GetUser(ctx context.Context, req *authv1.GetUserRequest) (*authv1.GetUserResponse, error) {
	id, err := parseUserID(req.GetUserId())
	if err != nil {
		return nil, err
	}
	u, enabled, err := s.svc.GetUser(ctx, id)
	if err != nil {
		return nil, toStatus(err)
	}
	return &authv1.GetUserResponse{User: toProtoUser(u, enabled)}, nil
}

func toProtoUser(u db.User, totpEnabled bool) *authv1.User {
	return &authv1.User{
		Id:          u.ID.String(),
		Email:       u.Email,
		DisplayName: u.DisplayName,
		TotpEnabled: totpEnabled,
		CreatedAt:   timestamppb.New(u.CreatedAt),
	}
}

func toProtoTokens(t *TokenPair) *authv1.TokenPair {
	return &authv1.TokenPair{
		AccessToken:      t.AccessToken,
		RefreshToken:     t.RefreshToken,
		AccessExpiresAt:  timestamppb.New(t.AccessExpiresAt),
		RefreshExpiresAt: timestamppb.New(t.RefreshExpiresAt),
	}
}

func toStatus(err error) error {
	switch {
	case errors.Is(err, ErrInvalidArgument), errors.Is(err, ErrInvalidCode):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, ErrEmailTaken):
		return status.Error(codes.AlreadyExists, err.Error())
	case errors.Is(err, ErrInvalidCredentials):
		return status.Error(codes.Unauthenticated, err.Error())
	case errors.Is(err, ErrTotpNotSetup), errors.Is(err, ErrTotpAlreadyEnabled):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrTooManyAttempts):
		return status.Error(codes.ResourceExhausted, err.Error())
	default:
		slog.Error("internal error", "err", err)
		return status.Error(codes.Internal, "internal error")
	}
}
