package jni_raw

import (
	"context"
	"fmt"

	"github.com/AndroidGoLab/jni"
	"github.com/AndroidGoLab/jni-proxy/handlestore"
	pb "github.com/AndroidGoLab/jni-proxy/proto/jni_raw"
	"github.com/facebookincubator/go-belt"
	"github.com/facebookincubator/go-belt/tool/logger"
)

// scopedHandleStore stores new handles in one fixed scope, so they are
// released when that scope ends.
//
// Example: Proxy stores the proxy and callback-argument handles in its
// stream scope.
type scopedHandleStore struct {
	*handlestore.HandleStore
	scope *handlestore.Scope
}

// Put stores obj in the fixed scope.
//
// Example: argHandle := streamHandles.Put(env, arg).
func (s scopedHandleStore) Put(
	env *jni.Env,
	obj *jni.Object,
) int64 {
	return s.HandleStore.Put(env, obj, s.scope)
}

// PutLocal stores local, a local reference the caller owns, in the fixed
// scope and deletes local (handlestore.PutLocal).
//
// Example: proxyHandle := streamHandles.PutLocal(env, proxyObj).
func (s scopedHandleStore) PutLocal(
	env *jni.Env,
	local *jni.Object,
) int64 {
	return s.HandleStore.PutLocal(env, local, s.scope)
}

// Borrow looks up handle on behalf of the fixed scope, borrowing it until
// that scope is released.
//
// Example: a register_cleanup target stays valid until the stream ends.
func (s scopedHandleStore) Borrow(handle int64) *jni.Object {
	return s.HandleStore.Borrow(handle, s.scope)
}

// cleanupHandleStore resolves client handles into objects the stream
// borrows until it ends.
//
// Example: scopedHandleStore for the Proxy stream scope.
type cleanupHandleStore interface {
	// Borrow resolves a handle and borrows it for the stream, returning
	// nil for a handle that is not live.
	//
	// Example: resolving RegisterCleanupRequest.object_handle.
	Borrow(handle int64) *jni.Object
}

// pinnedCleanup is a registered stream-end call whose object and object
// arguments are borrowed by the stream until it ends.
//
// Example: SensorManager.unregisterListener(proxy) registered by a client.
type pinnedCleanup struct {
	obj        *jni.Object
	methodID   jni.MethodID
	returnType pb.JType
	args       []jni.Value
}

// cleanupPinner resolves the handles of RegisterCleanupRequests into
// objects borrowed by the stream until it ends, so a cleanup keeps working
// after the client releases its own handles.
//
// Example: cleanupPinner{handles: streamHandles}.cleanup(req).
type cleanupPinner struct {
	handles cleanupHandleStore
}

// pin resolves handle and returns its object, borrowed by the stream, or
// an error for a handle that is not live.
//
// Example: p.pin(req.GetObjectHandle()).
func (p cleanupPinner) pin(handle int64) (*jni.Object, error) {
	obj := p.handles.Borrow(handle)
	if obj == nil {
		return nil, fmt.Errorf("handle %d not found", handle)
	}
	return obj, nil
}

// cleanup validates req and pins its object and object arguments. A zero
// object-argument handle passes null.
//
// Example: the Proxy receive loop calls it for each register_cleanup.
func (p cleanupPinner) cleanup(req *pb.RegisterCleanupRequest) (*pinnedCleanup, error) {
	obj, err := p.pin(req.GetObjectHandle())
	if err != nil {
		return nil, fmt.Errorf("cleanup object: %w", err)
	}
	args := make([]jni.Value, len(req.GetArgs()))
	for i, a := range req.GetArgs() {
		l, ok := a.GetValue().(*pb.JValue_L)
		switch {
		case !ok:
			args[i] = jvalueFromProto(a)
		case l.L == 0:
			args[i] = jni.ObjectValue(nil)
		default:
			argObj, err := p.pin(l.L)
			if err != nil {
				return nil, fmt.Errorf("cleanup argument %d: %w", i, err)
			}
			args[i] = jni.ObjectValue(argObj)
		}
	}
	return &pinnedCleanup{
		obj:        obj,
		methodID:   methodID(req.GetMethodId()),
		returnType: req.GetReturnType(),
		args:       args,
	}, nil
}

// cleanupCaller invokes one pinned cleanup.
//
// Example: *Server calls the cleanup's Java method.
type cleanupCaller interface {
	// callCleanup invokes c on an attached env.
	//
	// Example: unregisterListener(proxy) when a Proxy stream ends.
	callCleanup(
		ctx context.Context,
		env *jni.Env,
		c *pinnedCleanup,
	) error
}

// callCleanup invokes c.obj.method(c.args...) like CallMethod does.
//
// Example: see cleanupCaller.
func (s *Server) callCleanup(
	ctx context.Context,
	env *jni.Env,
	c *pinnedCleanup,
) error {
	_, err := s.callMethod(ctx, env, c.obj, c.methodID, c.returnType, c.args)
	return err
}

// runStreamCleanups runs cleanups last registered first. No client is left
// to receive a failure, so each one is logged and the rest still run.
//
// Example: the Proxy stream calls it from a defer when the stream ends.
func runStreamCleanups(
	ctx context.Context,
	vm handlestore.EnvRunner,
	caller cleanupCaller,
	cleanups []*pinnedCleanup,
) {
	for i := len(cleanups) - 1; i >= 0; i-- {
		c := cleanups[i]
		if err := vm.Do(
			// runCleanup runs one cleanup on an attached thread.
			//
			// Example: called once per registered cleanup.
			func(env *jni.Env) error {
				return caller.callCleanup(ctx, env, c)
			},
		); err != nil {
			logCtx := belt.WithField(ctx, "index", i)
			logger.Warn(belt.WithField(logCtx, "error", err), "jni_raw: proxy stream cleanup failed")
		}
	}
}
