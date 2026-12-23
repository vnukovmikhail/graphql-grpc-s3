package file

import filev1 "github.com/vnukovmikhail/graphql-grpc-s3/v4/pkg/pb/proto/file/v1"

type FileServer struct {
	filev1.UnimplementedFileServiceServer
}

func NewFileServer() *FileServer {
	return &FileServer{}
}
