package main

import (
	"context"
	"log"
	"net"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	authv1 "github.com/vnukovmikhail/graphql-grpc-s3/v3/pkg/pb/auth/v1"
	filev1 "github.com/vnukovmikhail/graphql-grpc-s3/v3/pkg/pb/file/v1"
	grpcserver "github.com/vnukovmikhail/graphql-grpc-s3/v3/services/file/internal/grpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/reflection"
)

func getEnv(fallback string, keys ...string) string {
	for _, k := range keys {
		if v, ok := os.LookupEnv(k); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return fallback
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	grpcAddr := getEnv(":5002", "FILE_GRPC_ADDR")
	pgDSN := getEnv("postgres://app:app@localhost:5432/files?sslmode=disable", "DATABASE_URL")

	rawEndpoint := getEnv("http://localhost:9000", "MINIO_ENDPOINT", "S3_ENDPOINT")
	accessKey := getEnv("minioadmin", "MINIO_ROOT_USER", "S3_ACCESS_KEY")
	secretKey := getEnv("minioadmin", "MINIO_ROOT_PASSWORD", "S3_SECRET_KEY")
	bucket := getEnv("files", "MINIO_BUCKET", "S3_BUCKET")

	endpointHost, secure, err := parseMinIOEndpoint(rawEndpoint)
	if err != nil {
		log.Fatalf("parse minio endpoint %q: %v", rawEndpoint, err)
	}

	dbPool, err := pgxpool.New(ctx, pgDSN)
	if err != nil {
		log.Fatalf("create pgx pool: %v", err)
	}
	defer dbPool.Close()

	pingCtx, cancelPing := context.WithTimeout(ctx, 5*time.Second)
	defer cancelPing()
	if err := dbPool.Ping(pingCtx); err != nil {
		log.Fatalf("ping postgres: %v", err)
	}

	mc, err := minio.New(endpointHost, &minio.Options{
		Creds:  credentials.NewStaticV4(accessKey, secretKey, ""),
		Secure: secure,
	})
	if err != nil {
		log.Fatalf("create minio client: %v", err)
	}

	exists, err := mc.BucketExists(pingCtx, bucket)
	if err != nil {
		log.Fatalf("check bucket %q: %v", bucket, err)
	}
	if !exists {
		log.Fatalf("bucket %q does not exist (check minio-init)", bucket)
	}

	lis, err := net.Listen("tcp", grpcAddr)
	if err != nil {
		log.Fatalf("listen on %s: %v", grpcAddr, err)
	}

	authAddr := getEnv("localhost:5001", "AUTH_GRPC_ADDR")

	authConn, err := grpc.NewClient(authAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatalf("connect to auth service at %s: %v", authAddr, err)
	}
	defer authConn.Close()

	authClient := authv1.NewAuthServiceClient(authConn)
	fileServer := grpcserver.NewFileServer(dbPool, mc, authClient, bucket)

	srv := grpc.NewServer(
		grpc.UnaryInterceptor(fileServer.UnaryAuthInterceptor()),
		grpc.StreamInterceptor(fileServer.StreamAuthInterceptor()),
	)
	filev1.RegisterFileServiceServer(srv, fileServer)
	reflection.Register(srv)

	go func() {
		<-ctx.Done()
		log.Println("shutting down file grpc server...")
		srv.GracefulStop()
	}()

	log.Printf("file grpc server listening on %s (minio=%s, bucket=%s)", grpcAddr, endpointHost, bucket)
	if err := srv.Serve(lis); err != nil {
		log.Fatalf("serve grpc: %v", err)
	}
}

func parseMinIOEndpoint(raw string) (host string, secure bool, err error) {
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false, err
	}
	return u.Host, u.Scheme == "https", nil
}
