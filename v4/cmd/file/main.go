package main

import (
	"context"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/joho/godotenv"
	"google.golang.org/grpc"
	"google.golang.org/grpc/reflection"

	"github.com/vnukovmikhail/graphql-grpc-s3/v4/internal/file"
	filev1 "github.com/vnukovmikhail/graphql-grpc-s3/v4/pkg/pb/proto/file/v1"
)

func main() {
	_ = godotenv.Load()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	store, err := file.NewStorage(ctx, file.StorageConfig{
		Endpoint:  mustEnv("RUSTFS_ENDPOINT"),
		AccessKey: mustEnv("RUSTFS_ACCESS_KEY"),
		SecretKey: mustEnv("RUSTFS_SECRET_KEY"),
		Bucket:    mustEnv("RUSTFS_BUCKET"),
		Region:    "us-east-1",
		UseSSL:    false,
	})
	if err != nil {
		log.Fatalf("connect storage: %v", err)
	}
	_ = store
	log.Print("storage ready")

	addr := os.Getenv("FILE_GRPC_ADDR")
	if addr == "" {
		addr = ":50002"
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("listen on %s: %v", addr, err)
	}

	srv := grpc.NewServer()
	filev1.RegisterFileServiceServer(srv, file.NewFileServer())
	// NOTE: only for development
	reflection.Register(srv)

	go func() {
		<-ctx.Done()
		log.Print("shutting down file grpc server")
		srv.GracefulStop()
	}()

	log.Printf("file grpc server listening on %s", addr)
	if err := srv.Serve(lis); err != nil {
		log.Fatalf("serve grpc: %v", err)
	}
}

func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Fatalf("%s is not set", key)
	}
	return v
}
