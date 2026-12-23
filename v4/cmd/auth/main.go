package main

import (
	"context"
	"encoding/base64"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/grpc/reflection"

	authsvc "github.com/vnukovmikhail/graphql-grpc-s3/v4/internal/auth"
	authv1 "github.com/vnukovmikhail/graphql-grpc-s3/v4/pkg/pb/proto/auth/v1"
)

func main() {
	_ = godotenv.Load()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		log.Fatal("DATABASE_URL is not set")
	}
	secret := os.Getenv("JWT_SECRET")
	if len(secret) < 32 {
		log.Fatal("JWT_SECRET must be at least 32 characters")
	}
	accessTTL, err := time.ParseDuration(os.Getenv("ACCESS_TTL"))
	if err != nil {
		log.Fatalf("ACCESS_TTL: %v", err)
	}
	refreshTTL, err := time.ParseDuration(os.Getenv("REFRESH_TTL"))
	if err != nil {
		log.Fatalf("REFRESH_TTL: %v", err)
	}

	rawKey := os.Getenv("TOTP_ENC_KEY")
	totpKey, err := base64.StdEncoding.DecodeString(rawKey)
	if err != nil || len(totpKey) != 32 {
		log.Fatal("TOTP_ENC_KEY must be base64 of 32 bytes (openssl rand -base64 32)")
	}

	rdb := redis.NewClient(&redis.Options{Addr: os.Getenv("REDIS_ADDR")})
	defer rdb.Close()
	if err := rdb.Ping(ctx).Err(); err != nil {
		log.Fatalf("ping redis: %v", err)
	}

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		log.Fatalf("create pgx pool: %v", err)
	}
	defer pool.Close()

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		log.Fatalf("ping postgres: %v", err)
	}

	repo := authsvc.NewPGRepository(pool)
	svc := authsvc.NewService(repo, authsvc.NewLimiter(rdb), authsvc.Config{
		JWTSecret:  []byte(secret),
		AccessTTL:  accessTTL,
		RefreshTTL: refreshTTL,
		TOTPKey:    totpKey,
		Issuer:     "graphql-grpc-s3",
	})
	authServer := authsvc.NewAuthServer(svc)

	addr := os.Getenv("AUTH_GRPC_ADDR")
	if addr == "" {
		addr = ":50001"
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("listen on %s: %v", addr, err)
	}

	srv := grpc.NewServer()
	authv1.RegisterAuthServiceServer(srv, authServer)
	// NOTE: only for development
	reflection.Register(srv)

	go func() {
		<-ctx.Done()
		log.Print("shutting down auth grpc server")
		srv.GracefulStop()
	}()

	log.Printf("auth grpc server listening on %s", addr)
	if err := srv.Serve(lis); err != nil {
		log.Fatalf("serve grpc: %v", err)
	}
}
