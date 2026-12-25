package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"strconv"

	"github.com/99designs/gqlgen/graphql"
	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/handler/extension"
	"github.com/99designs/gqlgen/graphql/handler/lru"
	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/99designs/gqlgen/graphql/playground"
	"github.com/joho/godotenv"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/vnukovmikhail/graphql-grpc-s3/v4/internal/graph"
	authv1 "github.com/vnukovmikhail/graphql-grpc-s3/v4/pkg/pb/proto/auth/v1"
	filev1 "github.com/vnukovmikhail/graphql-grpc-s3/v4/pkg/pb/proto/file/v1"
)

const defaultPort = "8080"

func main() {
	_ = godotenv.Load()

	port := os.Getenv("PORT")
	if port == "" {
		port = defaultPort
	}

	secret := os.Getenv("JWT_SECRET")
	if len(secret) < 32 {
		log.Fatal("JWT_SECRET must be at least 32 characters")
	}

	maxSize, err := strconv.ParseInt(mustEnv("MAX_FILE_SIZE"), 10, 64)
	if err != nil || maxSize <= 0 {
		log.Fatal("MAX_FILE_SIZE must be a positive number of bytes")
	}

	// NOTE: this is not last version of initialization AuthClient
	authConn, err := grpc.NewClient(mustEnv("AUTH_GRPC_ADDR"), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatalf("dial auth grpc: %v", err)
	}
	defer authConn.Close()
	authClient := authv1.NewAuthServiceClient(authConn)

	fileConn, err := grpc.NewClient(mustEnv("FILE_GRPC_ADDR"),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatalf("file client: %v", err)
	}
	defer fileConn.Close()
	fileClient := filev1.NewFileServiceClient(fileConn)

	srv := handler.New(graph.NewExecutableSchema(graph.Config{Resolvers: &graph.Resolver{
		AuthClient: authClient,
		FileClient: fileClient,
	}}))

	srv.AddTransport(transport.Options{})
	srv.AddTransport(transport.GET{})
	srv.AddTransport(transport.POST{})
	srv.AddTransport(transport.MultipartForm{
		MaxUploadSize: maxSize + (1 << 20),
		MaxMemory:     32 << 20,
	})

	srv.SetQueryCache(lru.New[*ast.QueryDocument](1000))

	srv.Use(extension.Introspection{})
	srv.Use(extension.AutomaticPersistedQuery{
		Cache: lru.New[string](100),
	})

	srv.SetErrorPresenter(func(ctx context.Context, err error) *gqlerror.Error {
		gqlErr := graphql.DefaultErrorPresenter(ctx, err)
		var se interface{ GRPCStatus() *status.Status }
		if errors.As(err, &se) {
			st := se.GRPCStatus()
			gqlErr.Message = st.Message()
			gqlErr.Extensions = map[string]any{"code": st.Code().String()}
		}
		return gqlErr
	})

	auth := graph.AuthMiddleware([]byte(secret))
	dl := &graph.Downloader{Client: fileClient}

	http.Handle("/", playground.Handler("GraphQL playground", "/query"))
	http.Handle("/query", auth(srv))
	http.Handle("GET /files/{id}", auth(http.HandlerFunc(dl.Owner)))
	http.Handle("GET /s/{token}", http.HandlerFunc(dl.Public))

	log.Printf("connect to http://localhost:%s/ for GraphQL playground", port)
	log.Fatal(http.ListenAndServe(":"+port, nil))
}

func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Fatalf("%s is not set", key)
	}
	return v
}
