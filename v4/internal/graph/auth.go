package graph

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/vektah/gqlparser/v2/gqlerror"

	"github.com/vnukovmikhail/graphql-grpc-s3/v4/internal/platform/jwtauth"
	authv1 "github.com/vnukovmikhail/graphql-grpc-s3/v4/pkg/pb/proto/auth/v1"
)

type ctxKey struct{}

func AuthMiddleware(secret []byte) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
				if id, err := jwtauth.Parse(secret, strings.TrimSpace(token)); err == nil {
					r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, id))
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func userIDFromContext(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(ctxKey{}).(uuid.UUID)
	return id, ok
}

func requireUser(ctx context.Context) (uuid.UUID, error) {
	id, ok := userIDFromContext(ctx)
	if !ok {
		return uuid.Nil, &gqlerror.Error{
			Message:    "unauthenticated",
			Extensions: map[string]any{"code": "UNAUTHENTICATED"},
		}
	}
	return id, nil
}

func (r *Resolver) requireTotp(ctx context.Context, userID uuid.UUID) error {
	res, err := r.AuthClient.GetUser(ctx, &authv1.GetUserRequest{UserId: userID.String()})
	if err != nil {
		return err
	}
	if !res.GetUser().GetTotpEnabled() {
		return &gqlerror.Error{
			Message:    "two-factor authentication is required",
			Extensions: map[string]any{"code": "MFA_REQUIRED"},
		}
	}
	return nil
}
