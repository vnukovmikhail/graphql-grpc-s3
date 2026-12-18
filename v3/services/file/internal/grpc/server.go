package grpcserver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/minio/minio-go/v7"
	authv1 "github.com/vnukovmikhail/graphql-grpc-s3/v3/pkg/pb/auth/v1"
	filev1 "github.com/vnukovmikhail/graphql-grpc-s3/v3/pkg/pb/file/v1"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type ctxKey string

const ownerIDContextKey ctxKey = "owner_id"

type FileServer struct {
	filev1.UnimplementedFileServiceServer
	db         *pgxpool.Pool
	mc         *minio.Client
	authClient authv1.AuthServiceClient
	bucket     string
	uploadTTL  time.Duration
	dlTTL      time.Duration
}

func NewFileServer(db *pgxpool.Pool, mc *minio.Client, authClient authv1.AuthServiceClient, bucket string) *FileServer {
	return &FileServer{
		db:         db,
		mc:         mc,
		authClient: authClient,
		bucket:     bucket,
		uploadTTL:  15 * time.Minute,
		dlTTL:      15 * time.Minute,
	}
}

func (s *FileServer) resolveOwnerID(ctx context.Context) (string, error) {
	if s.authClient == nil {
		return "", status.Error(codes.Internal, "auth client is not configured")
	}

	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return "", status.Error(codes.Unauthenticated, "missing metadata")
	}

	vals := md.Get("authorization")
	if len(vals) == 0 || strings.TrimSpace(vals[0]) == "" {
		return "", status.Error(codes.Unauthenticated, "missing authorization token")
	}

	resp, err := s.authClient.ValidateToken(ctx, &authv1.ValidateTokenRequest{
		AccessToken: strings.TrimSpace(vals[0]),
	})
	if err != nil {
		if st, ok := status.FromError(err); ok {
			if st.Code() == codes.Unauthenticated {
				return "", status.Error(codes.Unauthenticated, st.Message())
			}
		}
		return "", status.Errorf(codes.Internal, "validate token: %v", err)
	}

	userID := strings.TrimSpace(resp.GetUserId())
	if _, err := uuid.Parse(userID); err != nil {
		return "", status.Error(codes.Unauthenticated, "invalid user id in token")
	}

	return userID, nil
}

func (s *FileServer) UnaryAuthInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if strings.HasPrefix(info.FullMethod, "/grpc.reflection.") || info.FullMethod == filev1.FileService_ResolveShareLink_FullMethodName {
			return handler(ctx, req)
		}

		ownerID, err := s.resolveOwnerID(ctx)
		if err != nil {
			return nil, err
		}

		ctx = context.WithValue(ctx, ownerIDContextKey, ownerID)
		return handler(ctx, req)
	}
}

func (s *FileServer) StreamAuthInterceptor() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if strings.HasPrefix(info.FullMethod, "/grpc.reflection.") {
			return handler(srv, ss)
		}

		ownerID, err := s.resolveOwnerID(ss.Context())
		if err != nil {
			return err
		}

		wrapped := &wrappedServerStream{
			ServerStream: ss,
			ctx:          context.WithValue(ss.Context(), ownerIDContextKey, ownerID),
		}
		return handler(srv, wrapped)
	}
}

type wrappedServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (w *wrappedServerStream) Context() context.Context {
	return w.ctx
}

func ownerIDFromContext(ctx context.Context) (string, error) {
	val, ok := ctx.Value(ownerIDContextKey).(string)
	if !ok || strings.TrimSpace(val) == "" {
		return "", status.Error(codes.Unauthenticated, "unauthorized")
	}
	if _, err := uuid.Parse(val); err != nil {
		return "", status.Error(codes.Unauthenticated, "invalid owner id")
	}
	return val, nil
}

func objectKey(ownerID, fileID string) string {
	return ownerID + "/" + fileID
}

func mapStatusToProto(dbStatus string) filev1.FileStatus {
	switch dbStatus {
	case "pending":
		return filev1.FileStatus_FILE_STATUS_PENDING
	case "ready":
		return filev1.FileStatus_FILE_STATUS_READY
	case "deleted":
		return filev1.FileStatus_FILE_STATUS_DELETED
	default:
		return filev1.FileStatus_FILE_STATUS_UNSPECIFIED
	}
}

func mapFileToProto(
	id, ownerID, name, mimeType string,
	sizeBytes int64,
	checksum string,
	dbStatus string,
	createdAt, updatedAt time.Time,
) *filev1.File {
	return &filev1.File{
		Id:             id,
		OwnerId:        ownerID,
		Name:           name,
		MimeType:       mimeType,
		SizeBytes:      sizeBytes,
		ChecksumSha256: checksum,
		Status:         mapStatusToProto(dbStatus),
		CreatedAt:      timestamppb.New(createdAt.UTC()),
		UpdatedAt:      timestamppb.New(updatedAt.UTC()),
	}
}

func (s *FileServer) CreateUpload(ctx context.Context, req *filev1.CreateUploadRequest) (*filev1.CreateUploadResponse, error) {
	ownerID, err := ownerIDFromContext(ctx)
	if err != nil {
		return nil, err
	}

	name := strings.TrimSpace(req.GetName())
	mimeType := strings.TrimSpace(req.GetMimeType())
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	sizeBytes := req.GetSizeBytes()
	checksum := strings.TrimSpace(req.GetChecksumSha256())

	if name == "" {
		return nil, status.Error(codes.InvalidArgument, "name is required")
	}
	if sizeBytes <= 0 {
		return nil, status.Error(codes.InvalidArgument, "size_bytes must be greater than 0")
	}

	fileID := uuid.NewString()
	s3Key := fmt.Sprintf("%s/%s", ownerID, fileID)

	presignedURL, err := s.mc.PresignedPutObject(ctx, s.bucket, s3Key, s.uploadTTL)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "presign put object: %v", err)
	}

	now := time.Now().UTC()
	expiresAt := now.Add(s.uploadTTL)

	var (
		createdAt time.Time
		updatedAt time.Time
	)

	err = s.db.QueryRow(ctx, `
		INSERT INTO files (id, owner_id, name, mime_type, size_bytes, checksum_sha256, status, s3_key, multipart_upload_id)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, 'pending', $7, '')
		RETURNING created_at, updated_at
	`, fileID, ownerID, name, mimeType, sizeBytes, checksum, s3Key).Scan(&createdAt, &updatedAt)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "insert pending file: %v", err)
	}

	f := mapFileToProto(fileID, ownerID, name, mimeType, sizeBytes, checksum, "pending", createdAt, updatedAt)

	return &filev1.CreateUploadResponse{
		File:          f,
		UploadUrl:     presignedURL.String(),
		PartSizeBytes: sizeBytes,
		UrlExpiresAt:  timestamppb.New(expiresAt),
	}, nil
}

func (s *FileServer) GetFile(ctx context.Context, req *filev1.GetFileRequest) (*filev1.GetFileResponse, error) {
	ownerID, err := ownerIDFromContext(ctx)
	if err != nil {
		return nil, err
	}

	fileID := strings.TrimSpace(req.GetFileId())
	if _, err := uuid.Parse(fileID); err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid file_id")
	}

	var (
		name      string
		mimeType  string
		sizeBytes int64
		checksum  string
		dbStatus  string
		createdAt time.Time
		updatedAt time.Time
	)

	err = s.db.QueryRow(ctx, `
		SELECT name, mime_type, size_bytes, checksum_sha256, status::text, created_at, updated_at
		FROM files
		WHERE id = $1::uuid AND owner_id = $2::uuid AND status != 'deleted'
	`, fileID, ownerID).Scan(&name, &mimeType, &sizeBytes, &checksum, &dbStatus, &createdAt, &updatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, status.Error(codes.NotFound, "file not found")
		}
		return nil, status.Errorf(codes.Internal, "get file: %v", err)
	}

	return &filev1.GetFileResponse{
		File: mapFileToProto(fileID, ownerID, name, mimeType, sizeBytes, checksum, dbStatus, createdAt, updatedAt),
	}, nil
}

func (s *FileServer) ListFiles(ctx context.Context, req *filev1.ListFilesRequest) (*filev1.ListFilesResponse, error) {
	ownerID, err := ownerIDFromContext(ctx)
	if err != nil {
		return nil, err
	}

	pageSize := int(req.GetPageSize())
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}

	offset := 0
	if tok := strings.TrimSpace(req.GetPageToken()); tok != "" {
		parsed, err := strconv.Atoi(tok)
		if err != nil || parsed < 0 {
			return nil, status.Error(codes.InvalidArgument, "invalid page_token")
		}
		offset = parsed
	}

	nameQuery := strings.TrimSpace(req.GetNameQuery())

	rows, err := s.db.Query(ctx, `
		SELECT id::text, name, mime_type, size_bytes, checksum_sha256, status::text, created_at, updated_at
		FROM files
		WHERE owner_id = $1::uuid
		  AND status != 'deleted'
		  AND ($2 = '' OR name ILIKE '%' || $2 || '%')
		ORDER BY created_at DESC
		LIMIT $3 OFFSET $4
	`, ownerID, nameQuery, pageSize, offset)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list files: %v", err)
	}
	defer rows.Close()

	var files []*filev1.File
	for rows.Next() {
		var (
			id, name, mimeType, checksum, dbStatus string
			sizeBytes                              int64
			createdAt, updatedAt                   time.Time
		)
		if err := rows.Scan(&id, &name, &mimeType, &sizeBytes, &checksum, &dbStatus, &createdAt, &updatedAt); err != nil {
			return nil, status.Errorf(codes.Internal, "scan file row: %v", err)
		}
		files = append(files, mapFileToProto(id, ownerID, name, mimeType, sizeBytes, checksum, dbStatus, createdAt, updatedAt))
	}
	if err := rows.Err(); err != nil {
		return nil, status.Errorf(codes.Internal, "iterate file rows: %v", err)
	}

	var nextToken string
	if len(files) == pageSize {
		nextToken = strconv.Itoa(offset + pageSize)
	}

	return &filev1.ListFilesResponse{
		Files:         files,
		NextPageToken: nextToken,
	}, nil
}

func (s *FileServer) RenameFile(ctx context.Context, req *filev1.RenameFileRequest) (*filev1.RenameFileResponse, error) {
	ownerID, err := ownerIDFromContext(ctx)
	if err != nil {
		return nil, err
	}

	fileID := strings.TrimSpace(req.GetFileId())
	if _, err := uuid.Parse(fileID); err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid file_id")
	}

	newName := strings.TrimSpace(req.GetName())
	if newName == "" {
		return nil, status.Error(codes.InvalidArgument, "name is required")
	}

	var (
		mimeType  string
		sizeBytes int64
		checksum  string
		dbStatus  string
		createdAt time.Time
		updatedAt time.Time
	)

	err = s.db.QueryRow(ctx, `
		UPDATE files
		SET name = $3, updated_at = NOW()
		WHERE id = $1::uuid AND owner_id = $2::uuid AND status != 'deleted'
		RETURNING mime_type, size_bytes, checksum_sha256, status::text, created_at, updated_at
	`, fileID, ownerID, newName).Scan(&mimeType, &sizeBytes, &checksum, &dbStatus, &createdAt, &updatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, status.Error(codes.NotFound, "file not found")
		}
		return nil, status.Errorf(codes.Internal, "rename file: %v", err)
	}

	return &filev1.RenameFileResponse{
		File: mapFileToProto(fileID, ownerID, newName, mimeType, sizeBytes, checksum, dbStatus, createdAt, updatedAt),
	}, nil
}

func generateShareToken(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (s *FileServer) CreateShareLink(ctx context.Context, req *filev1.CreateShareLinkRequest) (*filev1.CreateShareLinkResponse, error) {
	ownerID, err := ownerIDFromContext(ctx)
	if err != nil {
		return nil, err
	}

	fileID := strings.TrimSpace(req.GetFileId())
	if _, err := uuid.Parse(fileID); err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid file_id")
	}

	var dbStatus string
	err = s.db.QueryRow(ctx, `
		SELECT status::text
		FROM files
		WHERE id = $1::uuid AND owner_id = $2::uuid
	`, fileID, ownerID).Scan(&dbStatus)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, status.Error(codes.NotFound, "file not found")
		}
		return nil, status.Errorf(codes.Internal, "query file: %v", err)
	}
	if dbStatus != "ready" {
		return nil, status.Error(codes.FailedPrecondition, "file is not ready")
	}

	token, err := generateShareToken(24)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "generate share token: %v", err)
	}

	var expiresAt *time.Time
	if req.GetExpiresAt() != nil {
		t := req.GetExpiresAt().AsTime().UTC()
		if !t.After(time.Now().UTC()) {
			return nil, status.Error(codes.InvalidArgument, "expires_at must be in the future")
		}
		expiresAt = &t
	}

	maxDownloads := req.GetMaxDownloads()
	if maxDownloads < 0 {
		return nil, status.Error(codes.InvalidArgument, "max_downloads cannot be negative")
	}

	var passwordHash string
	hasPassword := false
	if pw := req.GetPassword(); pw != "" {
		h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "hash share password: %v", err)
		}
		passwordHash = string(h)
		hasPassword = true
	}

	var (
		linkID        string
		downloadCount int32
		createdAt     time.Time
	)

	err = s.db.QueryRow(ctx, `
		INSERT INTO share_links (file_id, token, password_hash, expires_at, max_downloads)
		VALUES ($1::uuid, $2, $3, $4, $5)
		RETURNING id::text, download_count, created_at
	`, fileID, token, passwordHash, expiresAt, maxDownloads).Scan(&linkID, &downloadCount, &createdAt)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "insert share link: %v", err)
	}

	var expProto *timestamppb.Timestamp
	if expiresAt != nil {
		expProto = timestamppb.New(*expiresAt)
	}

	return &filev1.CreateShareLinkResponse{
		Link: &filev1.ShareLink{
			Id:            linkID,
			FileId:        fileID,
			Token:         token,
			ExpiresAt:     expProto,
			MaxDownloads:  maxDownloads,
			DownloadCount: downloadCount,
			HasPassword:   hasPassword,
			CreatedAt:     timestamppb.New(createdAt.UTC()),
		},
	}, nil
}

func (s *FileServer) RevokeShareLink(ctx context.Context, req *filev1.RevokeShareLinkRequest) (*filev1.RevokeShareLinkResponse, error) {
	ownerID, err := ownerIDFromContext(ctx)
	if err != nil {
		return nil, err
	}

	linkID := strings.TrimSpace(req.GetLinkId())
	if _, err := uuid.Parse(linkID); err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid link_id")
	}

	cmdTag, err := s.db.Exec(ctx, `
		DELETE FROM share_links sl
		USING files f
		WHERE sl.id = $1::uuid
		  AND sl.file_id = f.id
		  AND f.owner_id = $2::uuid
	`, linkID, ownerID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "revoke share link: %v", err)
	}
	if cmdTag.RowsAffected() == 0 {
		return nil, status.Error(codes.NotFound, "share link not found")
	}

	return &filev1.RevokeShareLinkResponse{}, nil
}

func (s *FileServer) ListShareLinks(ctx context.Context, req *filev1.ListShareLinksRequest) (*filev1.ListShareLinksResponse, error) {
	ownerID, err := ownerIDFromContext(ctx)
	if err != nil {
		return nil, err
	}

	fileID := strings.TrimSpace(req.GetFileId())
	if _, err := uuid.Parse(fileID); err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid file_id")
	}

	rows, err := s.db.Query(ctx, `
		SELECT sl.id::text, sl.token, sl.expires_at, sl.max_downloads, sl.download_count, (sl.password_hash != ''), sl.created_at
		FROM share_links sl
		JOIN files f ON f.id = sl.file_id
		WHERE sl.file_id = $1::uuid AND f.owner_id = $2::uuid
		ORDER BY sl.created_at DESC
	`, fileID, ownerID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list share links: %v", err)
	}
	defer rows.Close()

	var links []*filev1.ShareLink
	for rows.Next() {
		var (
			id, token     string
			expiresAt     *time.Time
			maxDownloads  int32
			downloadCount int32
			hasPassword   bool
			createdAt     time.Time
		)
		if err := rows.Scan(&id, &token, &expiresAt, &maxDownloads, &downloadCount, &hasPassword, &createdAt); err != nil {
			return nil, status.Errorf(codes.Internal, "scan share link: %v", err)
		}
		var expProto *timestamppb.Timestamp
		if expiresAt != nil {
			expProto = timestamppb.New(expiresAt.UTC())
		}
		links = append(links, &filev1.ShareLink{
			Id:            id,
			FileId:        fileID,
			Token:         token,
			ExpiresAt:     expProto,
			MaxDownloads:  maxDownloads,
			DownloadCount: downloadCount,
			HasPassword:   hasPassword,
			CreatedAt:     timestamppb.New(createdAt.UTC()),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, status.Errorf(codes.Internal, "iterate share links: %v", err)
	}

	return &filev1.ListShareLinksResponse{Links: links}, nil
}

func (s *FileServer) ResolveShareLink(ctx context.Context, req *filev1.ResolveShareLinkRequest) (*filev1.ResolveShareLinkResponse, error) {
	token := strings.TrimSpace(req.GetToken())
	if token == "" {
		return nil, status.Error(codes.InvalidArgument, "token is required")
	}

	now := time.Now().UTC()

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "begin tx: %v", err)
	}
	defer tx.Rollback(ctx)

	var (
		linkID        string
		fileID        string
		passwordHash  string
		expiresAt     *time.Time
		maxDownloads  int32
		downloadCount int32
		ownerID       string
		name          string
		mimeType      string
		sizeBytes     int64
		checksum      string
		dbStatus      string
		s3Key         string
		createdAt     time.Time
		updatedAt     time.Time
	)

	err = tx.QueryRow(ctx, `
		SELECT
			sl.id::text, sl.file_id::text, sl.password_hash, sl.expires_at, sl.max_downloads, sl.download_count,
			f.owner_id::text, f.name, f.mime_type, f.size_bytes, f.checksum_sha256, f.status::text, f.s3_key, f.created_at, f.updated_at
		FROM share_links sl
		JOIN files f ON f.id = sl.file_id
		WHERE sl.token = $1
		FOR UPDATE OF sl
	`, token).Scan(
		&linkID, &fileID, &passwordHash, &expiresAt, &maxDownloads, &downloadCount,
		&ownerID, &name, &mimeType, &sizeBytes, &checksum, &dbStatus, &s3Key, &createdAt, &updatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, status.Error(codes.NotFound, "share link not found")
		}
		return nil, status.Errorf(codes.Internal, "query share link: %v", err)
	}

	if dbStatus != "ready" {
		return nil, status.Error(codes.FailedPrecondition, "file is not available")
	}
	if expiresAt != nil && !expiresAt.After(now) {
		return nil, status.Error(codes.FailedPrecondition, "share link expired")
	}
	if maxDownloads > 0 && downloadCount >= maxDownloads {
		return nil, status.Error(codes.ResourceExhausted, "download limit reached")
	}
	if passwordHash != "" {
		if err := bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(req.GetPassword())); err != nil {
			return nil, status.Error(codes.PermissionDenied, "invalid share link password")
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE share_links
		SET download_count = download_count + 1
		WHERE id = $1::uuid
	`, linkID); err != nil {
		return nil, status.Errorf(codes.Internal, "increment download count: %v", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, status.Errorf(codes.Internal, "commit resolve share link: %v", err)
	}

	if s3Key == "" {
		s3Key = objectKey(ownerID, fileID)
	}
	presignedURL, err := s.mc.PresignedGetObject(ctx, s.bucket, s3Key, s.dlTTL, nil)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "presign download url: %v", err)
	}

	return &filev1.ResolveShareLinkResponse{
		File:         mapFileToProto(fileID, ownerID, name, mimeType, sizeBytes, checksum, dbStatus, createdAt, updatedAt),
		DownloadUrl:  presignedURL.String(),
		UrlExpiresAt: timestamppb.New(now.Add(s.dlTTL)),
	}, nil
}

func (s *FileServer) UploadFile(stream filev1.FileService_UploadFileServer) error {
	ctx := stream.Context()
	ownerID, err := ownerIDFromContext(ctx)
	if err != nil {
		return err
	}

	firstReq, err := stream.Recv()
	if err != nil {
		return status.Errorf(codes.InvalidArgument, "receive metadata: %v", err)
	}
	meta := firstReq.GetMetadata()
	if meta == nil {
		return status.Error(codes.InvalidArgument, "first message must contain metadata")
	}

	name := strings.TrimSpace(meta.GetName())
	if name == "" {
		return status.Error(codes.InvalidArgument, "metadata.name is required")
	}
	if meta.GetSizeBytes() < 0 {
		return status.Error(codes.InvalidArgument, "metadata.size_bytes cannot be negative")
	}

	mimeType := strings.TrimSpace(meta.GetMimeType())
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	fileID := uuid.NewString()
	s3Key := fmt.Sprintf("%s/%s", ownerID, fileID)

	var createdAt time.Time
	err = s.db.QueryRow(ctx, `
		INSERT INTO files (id, owner_id, name, mime_type, size_bytes, checksum_sha256, status, s3_key, multipart_upload_id)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, '', 'pending', $6, '')
		RETURNING created_at
	`, fileID, ownerID, name, mimeType, meta.GetSizeBytes(), s3Key).Scan(&createdAt)
	if err != nil {
		return status.Errorf(codes.Internal, "insert pending file: %v", err)
	}

	markFailed := func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = s.db.Exec(cleanupCtx, `
			UPDATE files SET status = 'deleted', updated_at = NOW()
			WHERE id = $1::uuid AND owner_id = $2::uuid AND status = 'pending'
		`, fileID, ownerID)
		_ = s.mc.RemoveObject(cleanupCtx, s.bucket, s3Key, minio.RemoveObjectOptions{})
	}

	pr, pw := io.Pipe()
	hasher := sha256.New()
	var totalBytes int64
	var uploadErr error

	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		_, uploadErr = s.mc.PutObject(ctx, s.bucket, s3Key, pr, -1, minio.PutObjectOptions{
			ContentType: mimeType,
		})
		if uploadErr != nil {
			_ = pr.CloseWithError(uploadErr)
		}
	}()

	for {
		msg, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			_ = pw.CloseWithError(err)
			<-doneCh
			markFailed()
			if st, ok := status.FromError(err); ok {
				return st.Err()
			}
			return status.Errorf(codes.Internal, "receive chunk: %v", err)
		}
		chunk := msg.GetChunk()
		if len(chunk) == 0 {
			continue
		}
		if _, err := pw.Write(chunk); err != nil {
			_ = pw.CloseWithError(err)
			<-doneCh
			markFailed()
			return status.Errorf(codes.Internal, "write chunk to pipe: %v", err)
		}
		_, _ = hasher.Write(chunk)
		totalBytes += int64(len(chunk))
	}

	_ = pw.Close()
	<-doneCh

	if uploadErr != nil {
		markFailed()
		return status.Errorf(codes.Internal, "upload object to minio: %v", uploadErr)
	}

	checksumHex := hex.EncodeToString(hasher.Sum(nil))
	var updatedAt time.Time
	err = s.db.QueryRow(ctx, `
		UPDATE files
		SET status = 'ready', size_bytes = $3, checksum_sha256 = $4, updated_at = NOW()
		WHERE id = $1::uuid AND owner_id = $2::uuid
		RETURNING updated_at
	`, fileID, ownerID, totalBytes, checksumHex).Scan(&updatedAt)
	if err != nil {
		markFailed()
		return status.Errorf(codes.Internal, "finalize file record: %v", err)
	}

	return stream.SendAndClose(&filev1.UploadFileResponse{
		File: mapFileToProto(fileID, ownerID, name, mimeType, totalBytes, checksumHex, "ready", createdAt, updatedAt),
	})
}

func (s *FileServer) CompleteUpload(ctx context.Context, req *filev1.CompleteUploadRequest) (*filev1.CompleteUploadResponse, error) {
	ownerID, err := ownerIDFromContext(ctx)
	if err != nil {
		return nil, err
	}

	fileID := strings.TrimSpace(req.GetFileId())
	if _, err := uuid.Parse(fileID); err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid file_id")
	}

	var (
		name      string
		mimeType  string
		sizeBytes int64
		checksum  string
		dbStatus  string
		s3Key     string
		createdAt time.Time
	)

	err = s.db.QueryRow(ctx, `
		SELECT name, mime_type, size_bytes, checksum_sha256, status::text, s3_key, created_at
		FROM files
		WHERE id = $1::uuid AND owner_id = $2::uuid
	`, fileID, ownerID).Scan(&name, &mimeType, &sizeBytes, &checksum, &dbStatus, &s3Key, &createdAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, status.Error(codes.NotFound, "file not found")
		}
		return nil, status.Errorf(codes.Internal, "query file: %v", err)
	}

	if dbStatus == "deleted" {
		return nil, status.Error(codes.FailedPrecondition, "file is deleted")
	}

	info, err := s.mc.StatObject(ctx, s.bucket, s3Key, minio.StatObjectOptions{})
	if err != nil {
		return nil, status.Errorf(codes.FailedPrecondition, "object not uploaded yet: %v", err)
	}

	actualSize := info.Size
	if info.ContentType != "" {
		mimeType = info.ContentType
	}

	var updatedAt time.Time
	err = s.db.QueryRow(ctx, `
		UPDATE files
		SET status = 'ready', size_bytes = $3, mime_type = $4, updated_at = NOW()
		WHERE id = $1::uuid AND owner_id = $2::uuid
		RETURNING updated_at
	`, fileID, ownerID, actualSize, mimeType).Scan(&updatedAt)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "mark file ready: %v", err)
	}

	return &filev1.CompleteUploadResponse{
		File: mapFileToProto(fileID, ownerID, name, mimeType, actualSize, checksum, "ready", createdAt, updatedAt),
	}, nil
}

func (s *FileServer) AbortUpload(ctx context.Context, req *filev1.AbortUploadRequest) (*filev1.AbortUploadResponse, error) {
	ownerID, err := ownerIDFromContext(ctx)
	if err != nil {
		return nil, err
	}

	fileID := strings.TrimSpace(req.GetFileId())
	if _, err := uuid.Parse(fileID); err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid file_id")
	}

	var s3Key string
	err = s.db.QueryRow(ctx, `
		UPDATE files
		SET status = 'deleted', updated_at = NOW()
		WHERE id = $1::uuid AND owner_id = $2::uuid AND status = 'pending'
		RETURNING s3_key
	`, fileID, ownerID).Scan(&s3Key)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, status.Error(codes.NotFound, "pending upload not found")
		}
		return nil, status.Errorf(codes.Internal, "abort upload in db: %v", err)
	}

	_ = s.mc.RemoveObject(ctx, s.bucket, s3Key, minio.RemoveObjectOptions{})

	return &filev1.AbortUploadResponse{}, nil
}

func (s *FileServer) DeleteFile(ctx context.Context, req *filev1.DeleteFileRequest) (*filev1.DeleteFileResponse, error) {
	ownerID, err := ownerIDFromContext(ctx)
	if err != nil {
		return nil, err
	}

	fileID := strings.TrimSpace(req.GetFileId())
	if _, err := uuid.Parse(fileID); err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid file_id")
	}

	var s3Key string
	err = s.db.QueryRow(ctx, `
		UPDATE files
		SET status = 'deleted', updated_at = NOW()
		WHERE id = $1::uuid AND owner_id = $2::uuid AND status != 'deleted'
		RETURNING s3_key
	`, fileID, ownerID).Scan(&s3Key)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, status.Error(codes.NotFound, "file not found")
		}
		return nil, status.Errorf(codes.Internal, "delete file: %v", err)
	}

	_ = s.mc.RemoveObject(ctx, s.bucket, s3Key, minio.RemoveObjectOptions{})

	return &filev1.DeleteFileResponse{}, nil
}

func (s *FileServer) GetDownloadUrl(ctx context.Context, req *filev1.GetDownloadUrlRequest) (*filev1.GetDownloadUrlResponse, error) {
	ownerID, err := ownerIDFromContext(ctx)
	if err != nil {
		return nil, err
	}

	fileID := strings.TrimSpace(req.GetFileId())
	if _, err := uuid.Parse(fileID); err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid file_id")
	}

	var (
		name     string
		dbStatus string
		s3Key    string
	)

	err = s.db.QueryRow(ctx, `
		SELECT name, status::text, s3_key
		FROM files
		WHERE id = $1::uuid AND owner_id = $2::uuid
	`, fileID, ownerID).Scan(&name, &dbStatus, &s3Key)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, status.Error(codes.NotFound, "file not found")
		}
		return nil, status.Errorf(codes.Internal, "query file for download: %v", err)
	}

	if dbStatus != "ready" {
		return nil, status.Error(codes.FailedPrecondition, "file is not ready for download")
	}

	reqParams := make(url.Values)
	if req.GetAsAttachment() {
		safeName := strings.ReplaceAll(name, `"`, "_")
		reqParams.Set("response-content-disposition", fmt.Sprintf(`attachment; filename="%s"`, safeName))
	}

	presignedURL, err := s.mc.PresignedGetObject(ctx, s.bucket, s3Key, s.dlTTL, reqParams)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "presign get object: %v", err)
	}

	return &filev1.GetDownloadUrlResponse{
		Url:       presignedURL.String(),
		ExpiresAt: timestamppb.New(time.Now().UTC().Add(s.dlTTL)),
	}, nil
}

func (s *FileServer) DownloadFile(req *filev1.DownloadFileRequest, stream filev1.FileService_DownloadFileServer) error {
	ctx := stream.Context()
	ownerID, err := ownerIDFromContext(ctx)
	if err != nil {
		return err
	}

	fileID := strings.TrimSpace(req.GetFileId())
	if _, err := uuid.Parse(fileID); err != nil {
		return status.Error(codes.InvalidArgument, "invalid file_id")
	}

	var (
		dbStatus string
		s3Key    string
	)
	err = s.db.QueryRow(ctx, `
		SELECT status::text, s3_key
		FROM files
		WHERE id = $1::uuid AND owner_id = $2::uuid
	`, fileID, ownerID).Scan(&dbStatus, &s3Key)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return status.Error(codes.NotFound, "file not found")
		}
		return status.Errorf(codes.Internal, "query file: %v", err)
	}
	if dbStatus != "ready" {
		return status.Error(codes.FailedPrecondition, "file is not ready")
	}

	obj, err := s.mc.GetObject(ctx, s.bucket, s3Key, minio.GetObjectOptions{})
	if err != nil {
		return status.Errorf(codes.Internal, "get object from minio: %v", err)
	}
	defer obj.Close()

	buf := make([]byte, 64*1024)
	for {
		n, readErr := obj.Read(buf)
		if n > 0 {
			chunkCopy := make([]byte, n)
			copy(chunkCopy, buf[:n])
			if sendErr := stream.Send(&filev1.DownloadFileResponse{Chunk: chunkCopy}); sendErr != nil {
				return sendErr
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return status.Errorf(codes.Internal, "read object stream: %v", readErr)
		}
	}

	return nil
}
