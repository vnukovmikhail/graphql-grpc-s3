package graph

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/vektah/gqlparser/v2/gqlerror"

	"github.com/vnukovmikhail/graphql-grpc-s3/v4/internal/platform/jwtauth"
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
