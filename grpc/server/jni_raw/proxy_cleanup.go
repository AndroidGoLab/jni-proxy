package jni_raw

import (
	"fmt"
	"log/slog"

	"github.com/AndroidGoLab/jni"
	"github.com/AndroidGoLab/jni-proxy/handlestore"
	pb "github.com/AndroidGoLab/jni-proxy/proto/jni_raw"
)

// scopedHandleStore stores new handles in one fixed scope, e.g. a Proxy
// stream's scope, so they are released when that stream ends.
type scopedHandleStore struct {
	*handlestore.HandleStore
	scope *handlestore.Scope
}

// Put stores obj in the fixed scope.
func (s scopedHandleStore) Put(env *jni.Env, obj *jni.Object) int64 {
	return s.HandleStore.PutScoped(env, obj, s.scope)
}

// cleanupHandleStore resolves client handles and pins objects with
// references owned by the stream.
type cleanupHandleStore interface {
	Put(env *jni.Env, obj *jni.Object) int64
	Get(handle int64) *jni.Object
}

// pinnedCleanup is a registered stream-end call whose object and object
// arguments are held by stream-owned references.
type pinnedCleanup struct {
	obj        *jni.Object
	methodID   jni.MethodID
	returnType pb.JType
	args       []jni.Value
}

// pinCleanup validates req and pins its object and object arguments in
// handles, so the cleanup keeps working after the client releases its own
// handles. A zero object-argument handle passes null.
func pinCleanup(
	env *jni.Env,
	handles cleanupHandleStore,
	req *pb.RegisterCleanupRequest,
) (*pinnedCleanup, error) {
	pin := func(handle int64) (*jni.Object, error) {
		obj := handles.Get(handle)
		if obj == nil {
			return nil, fmt.Errorf("handle %d not found", handle)
		}
		return handles.Get(handles.Put(env, obj)), nil
	}
	obj, err := pin(req.GetObjectHandle())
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
			argObj, err := pin(l.L)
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

// runStreamCleanups runs cleanups last registered first. No client is left
// to receive a failure, so each one is logged and the rest still run.
func runStreamCleanups(
	vm handlestore.EnvRunner,
	cleanups []*pinnedCleanup,
	call func(env *jni.Env, c *pinnedCleanup) error,
) {
	for i := len(cleanups) - 1; i >= 0; i-- {
		c := cleanups[i]
		if err := vm.Do(func(env *jni.Env) error {
			return call(env, c)
		}); err != nil {
			slog.Warn("jni_raw: proxy stream cleanup failed", "index", i, "error", err)
		}
	}
}
