package main

import (
	"context"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	authv1 "github.com/vnukovmikhail/graphql-grpc-s3/v3/pkg/pb/auth/v1"
	grpcserver "github.com/vnukovmikhail/graphql-grpc-s3/v3/services/auth/internal/grpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/reflection"
)

func getEnv(key, fallback string) string {
	if val, ok := os.LookupEnv(key); ok && val != "" {
		return val
	}
	return fallback
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	grpcAddr := getEnv("AUTH_GRPC_ADDR", ":5001")
	pgDSN := getEnv("DATABASE_URL", "postgres://app:app@localhost:5432/files?sslmode=disable")
	redisAddr := getEnv("REDIS_ADDR", "localhost:6379")
	jwtSecret := getEnv("JWT_SECRET", "dev-secret-change-me")

	// 1. PostgreSQL pool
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

	// 2. Redis client
	rdb := redis.NewClient(&redis.Options{
		Addr: redisAddr,
	})
	defer func() {
		if err := rdb.Close(); err != nil {
			log.Printf("close redis client: %v", err)
		}
	}()

	if err := rdb.Ping(pingCtx).Err(); err != nil {
		log.Fatalf("ping redis: %v", err)
	}

	// 3. gRPC server
	lis, err := net.Listen("tcp", grpcAddr)
	if err != nil {
		log.Fatalf("listen on %s: %v", grpcAddr, err)
	}

	srv := grpc.NewServer()
	authServer := grpcserver.NewAuthServer(dbPool, rdb, jwtSecret)
	authv1.RegisterAuthServiceServer(srv, authServer)
	reflection.Register(srv)

	go func() {
		<-ctx.Done()
		log.Println("shutting down auth grpc server...")
		srv.GracefulStop()
	}()

	log.Printf("auth grpc server listening on %s", grpcAddr)
	if err := srv.Serve(lis); err != nil {
		log.Fatalf("serve grpc: %v", err)
	}
}
