package auth

import (
	"context"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	authv1 "github.com/vnukovmikhail/graphql-grpc-s3/v4/pkg/pb/proto/auth/v1"
)

func parseUserID(s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, status.Error(codes.InvalidArgument, "invalid user id")
	}
	return id, nil
}

func toAuthSuccess(res *AuthResult, totpEnabled bool) *authv1.AuthSuccess {
	return &authv1.AuthSuccess{
		User:   toProtoUser(res.User, totpEnabled),
		Tokens: toProtoTokens(res.Tokens),
	}
}

func (s *AuthServer) VerifyTotp(ctx context.Context, req *authv1.VerifyTotpRequest) (*authv1.VerifyTotpResponse, error) {
	res, err := s.svc.VerifyTotp(ctx, req.GetMfaToken(), req.GetCode())
	if err != nil {
		return nil, toStatus(err)
	}
	return &authv1.VerifyTotpResponse{Result: toAuthSuccess(res, true)}, nil
}

func (s *AuthServer) VerifyRecoveryCode(ctx context.Context, req *authv1.VerifyRecoveryCodeRequest) (*authv1.VerifyRecoveryCodeResponse, error) {
	res, remaining, err := s.svc.VerifyRecoveryCode(ctx, req.GetMfaToken(), req.GetCode())
	if err != nil {
		return nil, toStatus(err)
	}
	return &authv1.VerifyRecoveryCodeResponse{
		Result:         toAuthSuccess(res, true),
		RemainingCodes: int32(remaining),
	}, nil
}

func (s *AuthServer) TotpSetupStart(ctx context.Context, req *authv1.TotpSetupStartRequest) (*authv1.TotpSetupStartResponse, error) {
	id, err := parseUserID(req.GetUserId())
	if err != nil {
		return nil, err
	}
	setup, err := s.svc.TotpSetupStart(ctx, id)
	if err != nil {
		return nil, toStatus(err)
	}
	return &authv1.TotpSetupStartResponse{Secret: setup.Secret, OtpauthUrl: setup.URL}, nil
}

func (s *AuthServer) TotpSetupConfirm(ctx context.Context, req *authv1.TotpSetupConfirmRequest) (*authv1.TotpSetupConfirmResponse, error) {
	id, err := parseUserID(req.GetUserId())
	if err != nil {
		return nil, err
	}
	list, err := s.svc.TotpSetupConfirm(ctx, id, req.GetCode())
	if err != nil {
		return nil, toStatus(err)
	}
	return &authv1.TotpSetupConfirmResponse{RecoveryCodes: list}, nil
}

func (s *AuthServer) TotpDisable(ctx context.Context, req *authv1.TotpDisableRequest) (*authv1.TotpDisableResponse, error) {
	id, err := parseUserID(req.GetUserId())
	if err != nil {
		return nil, err
	}
	if err := s.svc.TotpDisable(ctx, id, req.GetPassword(), req.GetCode()); err != nil {
		return nil, toStatus(err)
	}
	return &authv1.TotpDisableResponse{}, nil
}

func (s *AuthServer) RegenerateRecoveryCodes(ctx context.Context, req *authv1.RegenerateRecoveryCodesRequest) (*authv1.RegenerateRecoveryCodesResponse, error) {
	id, err := parseUserID(req.GetUserId())
	if err != nil {
		return nil, err
	}
	codes, err := s.svc.RegenerateRecoveryCodes(ctx, id, req.GetCode())
	if err != nil {
		return nil, toStatus(err)
	}
	return &authv1.RegenerateRecoveryCodesResponse{RecoveryCodes: codes}, nil
}
