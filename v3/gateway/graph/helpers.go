package graph

import (
	"time"

	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/vnukovmikhail/graphql-grpc-s3/v3/gateway/graph/model"
	authv1 "github.com/vnukovmikhail/graphql-grpc-s3/v3/pkg/pb/auth/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func grpcErr(err error) error {
	if err == nil {
		return nil
	}
	st, ok := status.FromError(err)
	if !ok {
		return err
	}

	var code string
	switch st.Code() {
	case codes.Unauthenticated:
		code = "UNAUTHENTICATED"
	case codes.PermissionDenied:
		code = "FORBIDDEN"
	case codes.NotFound:
		code = "NOT_FOUND"
	case codes.InvalidArgument:
		code = "BAD_USER_INPUT"
	case codes.AlreadyExists:
		code = "CONFLICT"
	case codes.FailedPrecondition:
		code = "FAILED_PRECONDITION"
	case codes.ResourceExhausted:
		code = "RESOURCE_EXHAUSTED"
	default:
		code = "INTERNAL_SERVER_ERROR"
	}

	return &gqlerror.Error{
		Message: st.Message(),
		Extensions: map[string]any{
			"code":      code,
			"grpc_code": st.Code().String(),
		},
	}
}

func mapUser(u *authv1.User) *model.User {
	if u == nil {
		return nil
	}
	var createdAt string
	if u.GetCreatedAt() != nil {
		createdAt = u.GetCreatedAt().AsTime().UTC().Format(time.RFC3339)
	}
	return &model.User{
		ID:          u.GetId(),
		Email:       u.GetEmail(),
		DisplayName: u.GetDisplayName(),
		CreatedAt:   createdAt,
	}
}

func mapTokens(t *authv1.TokenPair) *model.TokenPair {
	if t == nil {
		return nil
	}

	var accessExp, refreshExp string
	if ts := t.GetAccessExpiresAt(); ts != nil {
		accessExp = ts.AsTime().UTC().Format(time.RFC3339)
	}
	if ts := t.GetRefreshExpiresAt(); ts != nil {
		refreshExp = ts.AsTime().UTC().Format(time.RFC3339)
	}

	return &model.TokenPair{
		AccessToken:      t.GetAccessToken(),
		RefreshToken:     t.GetRefreshToken(),
		AccessExpiresAt:  accessExp,
		RefreshExpiresAt: refreshExp,
	}
}
