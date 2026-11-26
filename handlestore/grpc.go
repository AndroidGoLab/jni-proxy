package handlestore

import (
	"context"
	"log/slog"

	"github.com/AndroidGoLab/jni"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
)

// EnvRunner runs fn with a JNI env attached to the current thread.
// *jni.VM implements it.
type EnvRunner interface {
	Do(fn func(env *jni.Env) error) error
}

// ConnScopeHandler is a gRPC stats.Handler that gives every connection a
// root scope and releases it when the connection ends.
//
// A handler still running after ConnEnd finds the scope closed; its later
// Puts return 0 and its committed call scopes are released.
type ConnScopeHandler struct {
	VM      EnvRunner
	Handles *HandleStore
}

var _ stats.Handler = (*ConnScopeHandler)(nil)

// TagConn attaches a new connection scope to the connection's context,
// from which every stream context of that connection derives.
func (h *ConnScopeHandler) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	return WithScope(ctx, NewScope(nil))
}

// HandleConn releases the connection scope on ConnEnd.
func (h *ConnScopeHandler) HandleConn(ctx context.Context, s stats.ConnStats) {
	if _, ok := s.(*stats.ConnEnd); !ok {
		return
	}
	scope := ScopeFrom(ctx)
	if err := h.VM.Do(func(env *jni.Env) error {
		h.Handles.ReleaseScope(env, scope)
		return nil
	}); err != nil {
		slog.Warn("handlestore: release connection scope", "error", err)
	}
}

// TagRPC returns ctx unchanged; call scopes are created by the interceptors.
func (h *ConnScopeHandler) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context {
	return ctx
}

// HandleRPC ignores per-RPC stats.
func (h *ConnScopeHandler) HandleRPC(context.Context, stats.RPCStats) {}

// UnaryScopeInterceptor gives each unary call its own scope, child of the
// connection scope set by ConnScopeHandler.
//
// A call whose context is already done is refused. After the handler,
// the call's handles are released if it failed or its client gave up, and
// otherwise committed to the connection scope.
func UnaryScopeInterceptor(vm EnvRunner, handles *HandleStore) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		_ *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		if err := ctx.Err(); err != nil {
			return nil, status.FromContextError(err).Err()
		}
		scope := NewScope(ScopeFrom(ctx))
		resp, err := handler(WithScope(ctx, scope), req)
		keep := err == nil && ctx.Err() == nil
		if doErr := vm.Do(func(env *jni.Env) error {
			if keep {
				handles.CommitScope(env, scope)
			} else {
				handles.ReleaseScope(env, scope)
			}
			return nil
		}); doErr != nil {
			return nil, status.Errorf(codes.Internal, "settle call handles: %v", doErr)
		}
		return resp, err
	}
}

// StreamScopeInterceptor gives each stream its own scope, child of the
// connection scope, and releases it when the handler returns.
func StreamScopeInterceptor(vm EnvRunner, handles *HandleStore) grpc.StreamServerInterceptor {
	return func(
		srv any,
		ss grpc.ServerStream,
		_ *grpc.StreamServerInfo,
		handler grpc.StreamHandler,
	) error {
		ctx := ss.Context()
		if err := ctx.Err(); err != nil {
			return status.FromContextError(err).Err()
		}
		scope := NewScope(ScopeFrom(ctx))
		err := handler(srv, &scopedStream{ServerStream: ss, ctx: WithScope(ctx, scope)})
		if doErr := vm.Do(func(env *jni.Env) error {
			handles.ReleaseScope(env, scope)
			return nil
		}); doErr != nil {
			if err != nil {
				slog.Warn("handlestore: release stream scope", "error", doErr)
				return err
			}
			return status.Errorf(codes.Internal, "release stream handles: %v", doErr)
		}
		return err
	}
}

// scopedStream overrides the stream context to carry the stream scope.
type scopedStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *scopedStream) Context() context.Context {
	return s.ctx
}
