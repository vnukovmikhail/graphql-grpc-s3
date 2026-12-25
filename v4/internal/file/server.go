package file

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/vnukovmikhail/graphql-grpc-s3/v4/internal/file/db"
	filev1 "github.com/vnukovmikhail/graphql-grpc-s3/v4/pkg/pb/proto/file/v1"
)

const chunkSize = 256 << 10 // 256 КиБ, с запасом под лимит сообщения gRPC в 4 МиБ

type FileServer struct {
	filev1.UnimplementedFileServiceServer
	svc *Service
}

func NewFileServer(svc *Service) *FileServer {
	return &FileServer{svc: svc}
}

func (s *FileServer) UploadFile(stream grpc.ClientStreamingServer[filev1.UploadFileRequest, filev1.UploadFileResponse]) error {
	first, err := stream.Recv()
	if err == io.EOF {
		return status.Error(codes.InvalidArgument, "meta is required")
	}
	if err != nil {
		return err
	}
	meta := first.GetMeta()
	if meta == nil {
		return status.Error(codes.InvalidArgument, "first message must contain meta")
	}
	ownerID, err := parseUUID(meta.GetUserId(), "user id")
	if err != nil {
		return err
	}

	pr, pw := io.Pipe()
	defer pr.Close()
	go func() {
		for {
			msg, err := stream.Recv()
			if err == io.EOF {
				pw.Close()
				return
			}
			if err != nil {
				pw.CloseWithError(err)
				return
			}
			chunk, ok := msg.GetPayload().(*filev1.UploadFileRequest_Chunk)
			if !ok {
				pw.CloseWithError(status.Error(codes.InvalidArgument, "only chunks are allowed after meta"))
				return
			}
			if _, err := pw.Write(chunk.Chunk); err != nil {
				return
			}
		}
	}()

	f, err := s.svc.Upload(stream.Context(), ownerID, meta.GetFilename(), meta.GetContentType(), pr)
	if err != nil {
		return toStatus(err)
	}
	return stream.SendAndClose(&filev1.UploadFileResponse{File: toProtoFile(f)})
}

func (s *FileServer) DownloadFile(req *filev1.DownloadFileRequest, stream grpc.ServerStreamingServer[filev1.DownloadFileResponse]) error {
	ownerID, err := parseUUID(req.GetUserId(), "user id")
	if err != nil {
		return err
	}
	fileID, err := parseUUID(req.GetFileId(), "file id")
	if err != nil {
		return err
	}

	f, body, err := s.svc.Open(stream.Context(), ownerID, fileID)
	if err != nil {
		return toStatus(err)
	}
	defer body.Close()

	return sendFile(stream, f, body)
}

func (s *FileServer) GetFile(ctx context.Context, req *filev1.GetFileRequest) (*filev1.GetFileResponse, error) {
	ownerID, err := parseUUID(req.GetUserId(), "user id")
	if err != nil {
		return nil, err
	}
	fileID, err := parseUUID(req.GetFileId(), "file id")
	if err != nil {
		return nil, err
	}
	f, err := s.svc.Get(ctx, ownerID, fileID)
	if err != nil {
		return nil, toStatus(err)
	}
	return &filev1.GetFileResponse{File: toProtoFile(f)}, nil
}

func (s *FileServer) ListFiles(ctx context.Context, req *filev1.ListFilesRequest) (*filev1.ListFilesResponse, error) {
	ownerID, err := parseUUID(req.GetUserId(), "user id")
	if err != nil {
		return nil, err
	}
	list, err := s.svc.List(ctx, ownerID, req.GetLimit(), req.GetOffset())
	if err != nil {
		return nil, toStatus(err)
	}
	out := make([]*filev1.File, 0, len(list))
	for _, f := range list {
		out = append(out, toProtoFile(f))
	}
	return &filev1.ListFilesResponse{Files: out}, nil
}

func (s *FileServer) DeleteFile(ctx context.Context, req *filev1.DeleteFileRequest) (*filev1.DeleteFileResponse, error) {
	ownerID, err := parseUUID(req.GetUserId(), "user id")
	if err != nil {
		return nil, err
	}
	fileID, err := parseUUID(req.GetFileId(), "file id")
	if err != nil {
		return nil, err
	}
	if err := s.svc.Delete(ctx, ownerID, fileID); err != nil {
		return nil, toStatus(err)
	}
	return &filev1.DeleteFileResponse{}, nil
}

func (s *FileServer) CreateShareLink(ctx context.Context, req *filev1.CreateShareLinkRequest) (*filev1.CreateShareLinkResponse, error) {
	ownerID, err := parseUUID(req.GetUserId(), "user id")
	if err != nil {
		return nil, err
	}
	fileID, err := parseUUID(req.GetFileId(), "file id")
	if err != nil {
		return nil, err
	}
	ttl := time.Duration(req.GetTtlSeconds()) * time.Second
	f, err := s.svc.CreateShareLink(ctx, ownerID, fileID, ttl)
	if err != nil {
		return nil, toStatus(err)
	}
	return &filev1.CreateShareLinkResponse{File: toProtoFile(f)}, nil
}

func (s *FileServer) RevokeShareLink(ctx context.Context, req *filev1.RevokeShareLinkRequest) (*filev1.RevokeShareLinkResponse, error) {
	ownerID, err := parseUUID(req.GetUserId(), "user id")
	if err != nil {
		return nil, err
	}
	fileID, err := parseUUID(req.GetFileId(), "file id")
	if err != nil {
		return nil, err
	}
	if err := s.svc.RevokeShareLink(ctx, ownerID, fileID); err != nil {
		return nil, toStatus(err)
	}
	return &filev1.RevokeShareLinkResponse{}, nil
}

func (s *FileServer) DownloadByToken(req *filev1.DownloadByTokenRequest, stream grpc.ServerStreamingServer[filev1.DownloadFileResponse]) error {
	f, body, err := s.svc.OpenByToken(stream.Context(), req.GetToken())
	if err != nil {
		return toStatus(err)
	}
	defer body.Close()

	return sendFile(stream, f, body)
}

func sendFile(stream grpc.ServerStreamingServer[filev1.DownloadFileResponse], f db.File, body io.Reader) error {
	if err := stream.Send(&filev1.DownloadFileResponse{
		Payload: &filev1.DownloadFileResponse_Info{Info: toProtoFile(f)},
	}); err != nil {
		return err
	}

	buf := make([]byte, chunkSize)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			if err := stream.Send(&filev1.DownloadFileResponse{
				Payload: &filev1.DownloadFileResponse_Chunk{Chunk: buf[:n]},
			}); err != nil {
				return err
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return toStatus(err)
		}
	}
}

func parseUUID(s, what string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, status.Errorf(codes.InvalidArgument, "invalid %s", what)
	}
	return id, nil
}

func toProtoFile(f db.File) *filev1.File {
	out := &filev1.File{
		Id:          f.ID.String(),
		Filename:    f.Filename,
		ContentType: f.ContentType,
		SizeBytes:   f.SizeBytes,
		CreatedAt:   timestamppb.New(f.CreatedAt),
	}
	if f.ShareToken != nil {
		out.ShareToken = *f.ShareToken
	}
	if f.ShareExpiresAt != nil {
		out.ShareExpiresAt = timestamppb.New(*f.ShareExpiresAt)
	}
	return out
}

func toStatus(err error) error {
	switch {
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, "file not found")
	case errors.Is(err, ErrInvalidArgument):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, ErrTooLarge):
		return status.Error(codes.InvalidArgument, err.Error())
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	if errors.Is(err, context.Canceled) {
		return status.Error(codes.Canceled, "canceled")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return status.Error(codes.DeadlineExceeded, "deadline exceeded")
	}
	// внутренние ошибки наружу не отдаём, только в лог
	slog.Error("internal error", "err", err)
	return status.Error(codes.Internal, "internal error")
}
