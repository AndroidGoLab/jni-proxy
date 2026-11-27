package handlestore

import (
	"context"

	"github.com/AndroidGoLab/jni"
	pb "github.com/AndroidGoLab/jni-proxy/proto/handlestore"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Server implements the HandleStoreService gRPC server.
type Server struct {
	pb.UnimplementedHandleStoreServiceServer
	VM      *jni.VM
	Handles *HandleStore
}

// ReleaseHandle releases a handle before its owning scope ends. The
// handle is removed from the store under the store's lock, so no later
// lookup finds it; its global reference is deleted outside the lock, and
// only once no unreleased scope still borrows it.
//
// Example: a client calls ReleaseHandle for each handle it is done with.
func (s *Server) ReleaseHandle(_ context.Context, req *pb.ReleaseHandleRequest) (*pb.ReleaseHandleResponse, error) {
	handle := req.GetHandle()
	if handle == 0 {
		return &pb.ReleaseHandleResponse{}, nil
	}
	if err := s.VM.Do(func(env *jni.Env) error {
		s.Handles.Release(env, handle)
		return nil
	}); err != nil {
		return nil, status.Errorf(codes.Internal, "release handle: %v", err)
	}
	return &pb.ReleaseHandleResponse{}, nil
}
