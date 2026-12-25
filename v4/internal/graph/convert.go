package graph

import (
	"github.com/vnukovmikhail/graphql-grpc-s3/v4/internal/graph/model"
	authv1 "github.com/vnukovmikhail/graphql-grpc-s3/v4/pkg/pb/proto/auth/v1"
	filev1 "github.com/vnukovmikhail/graphql-grpc-s3/v4/pkg/pb/proto/file/v1"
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

func toModelFile(f *filev1.File) *model.File {
	out := &model.File{
		ID:          f.GetId(),
		Filename:    f.GetFilename(),
		ContentType: f.GetContentType(),
		SizeBytes:   int32(f.GetSizeBytes()),
		CreatedAt:   f.GetCreatedAt().AsTime(),
	}
	if token := f.GetShareToken(); token != "" {
		out.ShareToken = &token
	}
	if exp := f.GetShareExpiresAt(); exp != nil {
		expiresAt := exp.AsTime()
		out.ShareExpiresAt = &expiresAt
	}
	return out
}
