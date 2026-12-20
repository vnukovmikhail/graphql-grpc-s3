package graph

import (
	"github.com/vnukovmikhail/graphql-grpc-s3/v4/internal/graph/model"
	authv1 "github.com/vnukovmikhail/graphql-grpc-s3/v4/pkg/pb/proto/auth/v1"
)

func toModelUser(u *authv1.User) *model.User {
	return &model.User{
		ID:          u.GetId(),
		Email:       u.GetEmail(),
		DisplayName: u.GetDisplayName(),
		TotpEnabled: u.GetTotpEnabled(),
		CreatedAt:   u.GetCreatedAt().AsTime(),
	}
}

func toModelTokens(t *authv1.TokenPair) *model.TokenPair {
	return &model.TokenPair{
		AccessToken:  t.GetAccessToken(),
		RefreshToken: t.GetRefreshToken(),
	}
}

func toAuthPayload(u *authv1.User, t *authv1.TokenPair) *model.AuthPayload {
	return &model.AuthPayload{
		User:   toModelUser(u),
		Tokens: toModelTokens(t),
	}
}
