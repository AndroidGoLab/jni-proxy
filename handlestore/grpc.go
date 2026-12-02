package handlestore

import (
	"context"

	"github.com/AndroidGoLab/jni"
	"github.com/facebookincubator/go-belt"
	"github.com/facebookincubator/go-belt/tool/logger"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
)

// EnvRunner runs fn with a JNI env attached to the current thread.
// *jni.VM implements it.
//
// Example: the scope interceptors settle scopes through vm.Do.
type EnvRunner interface {
	// Do calls fn with an attached env and returns its error.
	//
	// Example: vm.Do(func(env *jni.Env) error { ...; return nil }).
	Do(fn func(env *jni.Env) error) error
}

// ConnScopeHandler is a gRPC stats.Handler that gives every connection a
// root scope and releases it when the connection ends.
//
// It must be installed together with UnaryScopeInterceptor and
// StreamScopeInterceptor on the same server and HandleStore: the
// interceptors create their call and stream scopes under the connection
// scope it adds, and ScopeFrom panics in any RPC served without them.
// gRPC cancels the connection's streams and reports ConnEnd without
// waiting for running handlers. The connection scope is released at once:
// a handler's later lookups of its handles return nil, while the objects
// it already borrowed stay valid until its own call or stream scope is
// released.
//
// Example: grpc.StatsHandler(&handlestore.ConnScopeHandler{VM: vm, Handles: handles}).
type ConnScopeHandler struct {
	VM      EnvRunner
	Handles *HandleStore
}

var _ stats.Handler = (*ConnScopeHandler)(nil)

// TagConn attaches a new connection scope to the connection's context,
// from which every stream context of that connection derives.
//
// Example: gRPC calls it once per accepted transport.
func (h *ConnScopeHandler) TagConn(
	ctx context.Context,
	_ *stats.ConnTagInfo,
) context.Context {
	return WithScope(ctx, h.Handles.NewScope(nil))
}

// HandleConn releases the connection scope on ConnEnd.
//
// Example: a client disconnect releases every handle its committed calls
// returned.
func (h *ConnScopeHandler) HandleConn(
	ctx context.Context,
	s stats.ConnStats,
) {
	if _, ok := s.(*stats.ConnEnd); !ok {
		return
	}
	scope := ScopeFrom(ctx)
	if err := h.VM.Do(
		// releaseConn releases the connection scope on an attached thread.
		//
		// Example: run once per ended connection.
		func(env *jni.Env) error {
			h.Handles.ReleaseScope(env, scope)
			return nil
		},
	); err != nil {
		logger.Warn(belt.WithField(ctx, "error", err), "handlestore: release connection scope")
	}
}

// TagRPC returns ctx unchanged; call scopes are created by the interceptors.
//
// Example: gRPC calls it once per RPC.
func (h *ConnScopeHandler) TagRPC(
	ctx context.Context,
	_ *stats.RPCTagInfo,
) context.Context {
	return ctx
}

// HandleRPC ignores per-RPC stats.
//
// Example: gRPC calls it for every RPC event.
func (h *ConnScopeHandler) HandleRPC(
	context.Context,
	stats.RPCStats,
) {
}

// UnaryScopeInterceptor gives each unary call its own scope, child of the
// connection scope set by ConnScopeHandler, which must be installed on the
// same server (ScopeFrom panics otherwise).
//
// A call whose context is already done is refused. After the handler, a
// call that failed or whose client gave up has its handles released and
// returns its error (the context's status for a cancelled call); a
// successful call's handles are committed to the connection scope.
//
// Example: grpc.ChainUnaryInterceptor(looper, handlestore.UnaryScopeInterceptor(vm, handles), auth).
func UnaryScopeInterceptor(
	vm EnvRunner,
	handles *HandleStore,
) grpc.UnaryServerInterceptor {
	// scopeCall runs one unary handler inside its own call scope.
	//
	// Example: gRPC invokes it for every unary RPC.
	return func(
		ctx context.Context,
		req any,
		_ *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		return RunCallScope(ctx, vm, handles, req, handler)
	}
}

// RunCallScope runs handler in a new call scope, child of the scope ctx
// carries, with UnaryScopeInterceptor's rules: a done ctx is refused; a
// failed or cancelled call has its handles released and returns its error
// (the context's status when cancelled); a successful call's handles are
// committed to the parent scope.
//
// Example: a batch RPC runs each of its ops through RunCallScope so every
// op gets the same handle lifetime as a standalone call.
func RunCallScope(
	ctx context.Context,
	vm EnvRunner,
	handles *HandleStore,
	req any,
	handler grpc.UnaryHandler,
) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	scope := handles.NewScope(ScopeFrom(ctx))
	resp, err := handler(WithScope(ctx, scope), req)
	// Read once: the same value decides both the settle and the reply,
	// so a committed call is never answered as cancelled.
	ctxErr := ctx.Err()
	keep := err == nil && ctxErr == nil
	if doErr := vm.Do(
		// settleCall commits or releases the call scope.
		//
		// Example: run once per finished call.
		func(env *jni.Env) error {
			if keep {
				handles.CommitScope(env, scope)
			} else {
				handles.ReleaseScope(env, scope)
			}
			return nil
		},
	); doErr != nil {
		if err != nil {
			logger.Warn(belt.WithField(ctx, "error", doErr), "handlestore: release call scope")
			return nil, err
		}
		return nil, status.Errorf(codes.Internal, "settle call handles: %v", doErr)
	}
	if err != nil {
		return nil, err
	}
	if ctxErr != nil {
		return nil, status.FromContextError(ctxErr).Err()
	}
	return resp, nil
}

// StreamScopeInterceptor gives each stream its own scope, child of the
// connection scope set by ConnScopeHandler, which must be installed on the
// same server (ScopeFrom panics otherwise). The stream scope is released
// when the handler returns.
//
// Example: grpc.ChainStreamInterceptor(looper, handlestore.StreamScopeInterceptor(vm, handles), auth).
func StreamScopeInterceptor(
	vm EnvRunner,
	handles *HandleStore,
) grpc.StreamServerInterceptor {
	// scopeStream runs one stream handler inside its own stream scope.
	//
	// Example: gRPC invokes it for every streaming RPC.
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
		scope := handles.NewScope(ScopeFrom(ctx))
		err := handler(srv, &scopedStream{ServerStream: ss, ctx: WithScope(ctx, scope)})
		if doErr := vm.Do(
			// releaseStream releases the stream scope.
			//
			// Example: run once per finished stream.
			func(env *jni.Env) error {
				handles.ReleaseScope(env, scope)
				return nil
			},
		); doErr != nil {
			if err != nil {
				logger.Warn(belt.WithField(ctx, "error", doErr), "handlestore: release stream scope")
				return err
			}
			return status.Errorf(codes.Internal, "release stream handles: %v", doErr)
		}
		return err
	}
}

// scopedStream overrides the stream context to carry the stream scope.
//
// Example: StreamScopeInterceptor wraps the server stream it passes on.
type scopedStream struct {
	grpc.ServerStream
	ctx context.Context
}

// Context returns the stream context carrying the stream scope.
//
// Example: handlers call handlestore.ScopeFrom(stream.Context()).
func (s *scopedStream) Context() context.Context {
	return s.ctx
}
