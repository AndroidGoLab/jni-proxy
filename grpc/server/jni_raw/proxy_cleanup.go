package jni_raw

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/AndroidGoLab/jni"
	"github.com/AndroidGoLab/jni-proxy/handlestore"
	pb "github.com/AndroidGoLab/jni-proxy/proto/jni_raw"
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

// Get looks up handle on behalf of the fixed scope, borrowing it until
// that scope ends.
//
// Example: callbackResultFromResponse resolves a client's result handle.
func (s scopedHandleStore) Get(handle int64) *jni.Object {
	return s.HandleStore.Get(handle, s.scope)
}

// cleanupHandleStore resolves client handles and pins objects with
// references owned by the stream.
//
// Example: scopedHandleStore for the Proxy stream scope.
type cleanupHandleStore interface {
	// Put stores obj with a stream-owned reference and returns its handle.
	//
	// Example: pinning a cleanup's target object.
	Put(
		env *jni.Env,
		obj *jni.Object,
	) int64
	// Get resolves a handle, returning nil for an unknown one.
	//
	// Example: resolving RegisterCleanupRequest.object_handle.
	Get(handle int64) *jni.Object
}

// pinnedCleanup is a registered stream-end call whose object and object
// arguments are held by stream-owned references.
//
// Example: SensorManager.unregisterListener(proxy) registered by a client.
type pinnedCleanup struct {
	obj        *jni.Object
	methodID   jni.MethodID
	returnType pb.JType
	args       []jni.Value
}

// cleanupPinner pins the handles of RegisterCleanupRequests with
// stream-owned references, so a cleanup keeps working after the client
// releases its own handles. It is used inside one VM.Do callback.
//
// Example: cleanupPinner{env: env, handles: streamHandles}.cleanup(req).
type cleanupPinner struct {
	env     *jni.Env
	handles cleanupHandleStore
}

// pin resolves handle and returns a new stream-owned reference to its
// object, or an error for an unknown handle.
//
// Example: p.pin(req.GetObjectHandle()).
func (p cleanupPinner) pin(handle int64) (*jni.Object, error) {
	obj := p.handles.Get(handle)
	if obj == nil {
		return nil, fmt.Errorf("handle %d not found", handle)
	}
	return p.handles.Get(p.handles.Put(p.env, obj)), nil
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
			// TODO(go-belt): use go-belt's context logger with the repo-wide move.
			slog.WarnContext(ctx, "jni_raw: proxy stream cleanup failed", "index", i, "error", err)
		}
	}
}
