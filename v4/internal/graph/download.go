package graph

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	filev1 "github.com/vnukovmikhail/graphql-grpc-s3/v4/pkg/pb/proto/file/v1"
)

const uploadChunkSize = 256 << 10

type Downloader struct {
	Client filev1.FileServiceClient
}

func (d *Downloader) Owner(w http.ResponseWriter, r *http.Request) {
	userID, ok := userIDFromContext(r.Context())
	if !ok {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	stream, err := d.Client.DownloadFile(r.Context(), &filev1.DownloadFileRequest{
		UserId: userID.String(),
		FileId: r.PathValue("id"),
	})
	if err != nil {
		writeGRPCError(w, err)
		return
	}
	serveStream(w, stream)
}

func (d *Downloader) Public(w http.ResponseWriter, r *http.Request) {
	stream, err := d.Client.DownloadByToken(r.Context(), &filev1.DownloadByTokenRequest{
		Token: r.PathValue("token"),
	})
	if err != nil {
		writeGRPCError(w, err)
		return
	}
	serveStream(w, stream)
}

type downloadStream interface {
	Recv() (*filev1.DownloadFileResponse, error)
}

func serveStream(w http.ResponseWriter, stream downloadStream) {
	first, err := stream.Recv()
	if err != nil {
		writeGRPCError(w, err)
		return
	}
	info := first.GetInfo()
	if info == nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	h := w.Header()
	h.Set("Content-Type", info.GetContentType())
	h.Set("Content-Length", strconv.FormatInt(info.GetSizeBytes(), 10))
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": info.GetFilename()}))
	h.Set("X-Content-Type-Options", "nosniff")

	for {
		msg, err := stream.Recv()
		if err == io.EOF {
			return
		}
		if err != nil {
			return
		}
		if _, err := w.Write(msg.GetChunk()); err != nil {
			return
		}
	}
}

func writeGRPCError(w http.ResponseWriter, err error) {
	if errors.Is(err, io.EOF) {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	switch status.Code(err) {
	case codes.NotFound:
		http.Error(w, "not found", http.StatusNotFound)
	case codes.InvalidArgument:
		http.Error(w, "bad request", http.StatusBadRequest)
	case codes.Unauthenticated:
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
	case codes.Canceled:
	default:
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}
