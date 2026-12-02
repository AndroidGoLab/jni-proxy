// Package jni_raw implements a gRPC server that exposes the raw JNI Env
// surface over gRPC. All JNI objects are referenced by int64 handles stored
// in the shared HandleStore. MethodIDs and FieldIDs are passed as int64
// values cast from their pointer representation.
package jni_raw

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf16"
	"unsafe"

	"github.com/AndroidGoLab/jni"
	"github.com/AndroidGoLab/jni-proxy/grpc/serverauth"
	"github.com/AndroidGoLab/jni-proxy/handlestore"
	"github.com/AndroidGoLab/jni-proxy/jnistatus"
	handlepb "github.com/AndroidGoLab/jni-proxy/proto/handlestore"
	pb "github.com/AndroidGoLab/jni-proxy/proto/jni_raw"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Server implements pb.JNIServiceServer.
//
// Example: &Server{VM: vm, Handles: handles, Authorizer: auth,
// HandleStoreService: handleStoreServer} registered with
// pb.RegisterJNIServiceServer.
type Server struct {
	pb.UnimplementedJNIServiceServer
	// VM attaches JNI envs; *jni.VM in production.
	VM      handlestore.EnvRunner
	Handles *handlestore.HandleStore
	// AppContextHandle is the HandleStore handle for the Android
	// application Context owned by the service. GetAppContext returns
	// caller-owned handles derived from this service-owned reference.
	AppContextHandle int64
	// AppClassLoader is an optional handle to the APK's ClassLoader.
	// When set, FindClass falls back to ClassLoader.loadClass() if the
	// JNI FindClass fails (native threads use BootClassLoader which
	// can't find APK classes).
	AppClassLoader int64
	// Authorizer checks each Batch operation against its own method's
	// grant, and CallMethodsOnElements' inner calls against the grants
	// of GetObjectArrayElement, CallMethod and GetStringUTFChars. Both
	// RPCs fail with FailedPrecondition when it is nil.
	Authorizer serverauth.Authorizer
	// HandleStoreService runs Batch release_handle operations.
	HandleStoreService handlepb.HandleStoreServiceServer
}

func (s *Server) withEnv(fn func(env *jni.Env) error) error {
	return s.VM.Do(fn)
}

// borrowObject looks up handle for the RPC that ctx belongs to and borrows
// it, so the object stays valid until that RPC's scope is released even
// if the handle is released meanwhile. Returns nil when handle is 0, when
// no live handle has that ID (never issued, released, or owned by a
// released scope such as an ended connection), or when the RPC's own scope
// is already released.
//
// Example: initElem = s.borrowObject(ctx, req.GetInitElement()).
func (s *Server) borrowObject(
	ctx context.Context,
	handle int64,
) *jni.Object {
	return s.Handles.Borrow(handle, handlestore.ScopeFrom(ctx))
}

// requireObject is borrowObject that reports a nil result as NotFound.
//
// Example: obj, err := s.requireObject(ctx, req.GetObjectHandle()).
func (s *Server) requireObject(
	ctx context.Context,
	handle int64,
) (*jni.Object, error) {
	obj := s.borrowObject(ctx, handle)
	if obj == nil {
		// TODO(released-handle-reason): give handles released by their scope a distinct
		// ErrorInfo reason so clients can tell them from never-issued ones.
		return nil, status.Errorf(codes.NotFound, "handle %d not found", handle)
	}
	return obj, nil
}

// requireClass retrieves a handle and casts it to *jni.Class.
// The caller is responsible for ensuring the handle refers to a JNI class object.
// Passing a non-class handle causes undefined JVM behavior.
//
// Example: cls, err := s.requireClass(ctx, req.GetClassHandle()).
func (s *Server) requireClass(
	ctx context.Context,
	handle int64,
) (*jni.Class, error) {
	obj, err := s.requireObject(ctx, handle)
	if err != nil {
		return nil, err
	}
	return (*jni.Class)(unsafe.Pointer(obj)), nil
}

// putLocal stores local, a local reference a JNI call just returned, in
// the handle scope of the RPC that ctx belongs to, then deletes local
// (handlestore.PutLocal): RPC threads stay attached, so a kept local
// reference would pin its object for the life of the thread. Objects that
// are not fresh local references, such as a borrowed handle's, go through
// Handles.Put instead.
//
// Example: handle = s.putLocal(ctx, env, &cls.Object) in FindClass.
func (s *Server) putLocal(
	ctx context.Context,
	env *jni.Env,
	local *jni.Object,
) int64 {
	return s.Handles.PutLocal(env, local, handlestore.ScopeFrom(ctx))
}

func methodID(id int64) jni.MethodID {
	return jni.MethodID(unsafe.Pointer(uintptr(id))) //nolint:govet // intentional int64↔JNI opaque pointer conversion
}

func fieldID(id int64) jni.FieldID {
	return jni.FieldID(unsafe.Pointer(uintptr(id))) //nolint:govet // intentional int64↔JNI opaque pointer conversion
}

func methodIDToInt64(id jni.MethodID) int64 {
	return int64(uintptr(unsafe.Pointer(id)))
}

func fieldIDToInt64(id jni.FieldID) int64 {
	return int64(uintptr(unsafe.Pointer(id)))
}

func jvalueFromProto(v *pb.JValue) jni.Value {
	switch val := v.GetValue().(type) {
	case *pb.JValue_Z:
		if val.Z {
			return jni.BooleanValue(1)
		}
		return jni.BooleanValue(0)
	case *pb.JValue_B:
		return jni.ByteValue(int8(val.B))
	case *pb.JValue_C:
		return jni.CharValue(uint16(val.C))
	case *pb.JValue_S:
		return jni.ShortValue(int16(val.S))
	case *pb.JValue_I:
		return jni.IntValue(val.I)
	case *pb.JValue_J:
		return jni.LongValue(val.J)
	case *pb.JValue_F:
		return jni.FloatValue(val.F)
	case *pb.JValue_D:
		return jni.DoubleValue(val.D)
	case *pb.JValue_L:
		return jni.ObjectValue(nil) // caller resolves handle
	default:
		return jni.IntValue(0)
	}
}

// jvaluesFromProto converts call arguments, resolving object handles for
// the RPC that ctx belongs to.
//
// Example: args := s.jvaluesFromProto(ctx, req.GetArgs()) in CallMethod.
func (s *Server) jvaluesFromProto(
	ctx context.Context,
	args []*pb.JValue,
) []jni.Value {
	vals := make([]jni.Value, len(args))
	for i, a := range args {
		if l, ok := a.GetValue().(*pb.JValue_L); ok {
			vals[i] = jni.ObjectValue(s.borrowObject(ctx, l.L))
		} else {
			vals[i] = jvalueFromProto(a)
		}
	}
	return vals
}

// ---- Version ----

func (s *Server) GetVersion(_ context.Context, _ *pb.GetVersionRequest) (*pb.GetVersionResponse, error) {
	var version int32
	if err := s.withEnv(func(env *jni.Env) error {
		version = env.GetVersion()
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.GetVersionResponse{Version: version}, nil
}

// ---- App Context ----

// GetAppContext returns a fresh global reference handle for the Android
// application Context, owned by the calling RPC's scope: it lives until the
// caller releases it or its connection ends.
//
// Example: jnictl's Session.AppContext calls GetAppContext once and adopts
// the returned handle.
func (s *Server) GetAppContext(
	ctx context.Context,
	_ *pb.GetAppContextRequest,
) (*pb.GetAppContextResponse, error) {
	if s.AppContextHandle == 0 {
		return nil, status.Error(codes.FailedPrecondition, "app context not available")
	}
	obj := s.borrowObject(ctx, s.AppContextHandle)
	if obj == nil {
		return nil, status.Errorf(codes.NotFound, "app context handle %d not found", s.AppContextHandle)
	}
	var handle int64
	if err := s.withEnv(func(env *jni.Env) error {
		// obj is borrowed from the store, not a local reference.
		handle = s.Handles.Put(env, obj, handlestore.ScopeFrom(ctx))
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(fmt.Errorf("GetAppContext: %w", err))
	}
	return &pb.GetAppContextResponse{ContextHandle: handle}, nil
}

// ---- Class ----

// FindClass serves JNIService.FindClass: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.FindClass(ctx, &pb.FindClassRequest{...}).
func (s *Server) FindClass(
	ctx context.Context,
	req *pb.FindClassRequest,
) (*pb.FindClassResponse, error) {
	var handle int64
	if err := s.withEnv(func(env *jni.Env) error {
		cls, err := env.FindClass(req.GetName())
		if err == nil {
			handle = s.putLocal(ctx, env, &cls.Object)
			return nil
		}

		// Fallback: native threads use BootClassLoader which can't find APK
		// classes. Use the stored AppClassLoader (if available) to retry via
		// ClassLoader.loadClass(). The class name uses dots, not slashes.
		if s.AppClassLoader == 0 {
			return err
		}
		env.ExceptionClear()

		clObj := s.borrowObject(ctx, s.AppClassLoader)
		if clObj == nil {
			return err
		}

		clCls, findErr := env.FindClass("java/lang/ClassLoader")
		if findErr != nil {
			return err
		}
		defer env.DeleteLocalRef(&clCls.Object)
		loadMID, findErr := env.GetMethodID(clCls, "loadClass", "(Ljava/lang/String;)Ljava/lang/Class;")
		if findErr != nil {
			return err
		}

		// Convert JNI name (e.g. "center/dx/jni/jniservice/CameraCapture")
		// to Java name (e.g. "center.dx.jni.jniservice.CameraCapture").
		javaName := strings.ReplaceAll(req.GetName(), "/", ".")
		nameStr, findErr := env.NewStringUTF(javaName)
		if findErr != nil {
			return err
		}
		defer env.DeleteLocalRef(&nameStr.Object)

		classObj, findErr := env.CallObjectMethod(clObj, loadMID, jni.ObjectValue(&nameStr.Object))
		if findErr != nil {
			return findErr
		}
		if classObj == nil || classObj.Ref() == 0 {
			return err
		}

		handle = s.putLocal(ctx, env, classObj)
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(fmt.Errorf("FindClass: %w", err))
	}
	return &pb.FindClassResponse{ClassHandle: handle}, nil
}

// GetSuperclass serves JNIService.GetSuperclass: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.GetSuperclass(ctx, &pb.GetSuperclassRequest{...}).
func (s *Server) GetSuperclass(
	ctx context.Context,
	req *pb.GetSuperclassRequest,
) (*pb.GetSuperclassResponse, error) {
	cls, err := s.requireClass(ctx, req.GetClassHandle())
	if err != nil {
		return nil, err
	}
	var handle int64
	if err := s.withEnv(func(env *jni.Env) error {
		super := env.GetSuperclass(cls)
		if super != nil {
			handle = s.putLocal(ctx, env, &super.Object)
		}
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.GetSuperclassResponse{ClassHandle: handle}, nil
}

// IsAssignableFrom serves JNIService.IsAssignableFrom: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.IsAssignableFrom(ctx, &pb.IsAssignableFromRequest{...}).
func (s *Server) IsAssignableFrom(
	ctx context.Context,
	req *pb.IsAssignableFromRequest,
) (*pb.IsAssignableFromResponse, error) {
	c1, err := s.requireClass(ctx, req.GetClass1())
	if err != nil {
		return nil, err
	}
	c2, err := s.requireClass(ctx, req.GetClass2())
	if err != nil {
		return nil, err
	}
	var result bool
	if err := s.withEnv(func(env *jni.Env) error {
		result = env.IsAssignableFrom(c1, c2)
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.IsAssignableFromResponse{Result: result}, nil
}

// ---- Object ----

// AllocObject serves JNIService.AllocObject: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.AllocObject(ctx, &pb.AllocObjectRequest{...}).
func (s *Server) AllocObject(
	ctx context.Context,
	req *pb.AllocObjectRequest,
) (*pb.AllocObjectResponse, error) {
	cls, err := s.requireClass(ctx, req.GetClassHandle())
	if err != nil {
		return nil, err
	}
	var handle int64
	if err := s.withEnv(func(env *jni.Env) error {
		obj, err := env.AllocObject(cls)
		if err != nil {
			return err
		}
		handle = s.putLocal(ctx, env, obj)
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.AllocObjectResponse{ObjectHandle: handle}, nil
}

// NewObject serves JNIService.NewObject: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.NewObject(ctx, &pb.NewObjectRequest{...}).
func (s *Server) NewObject(
	ctx context.Context,
	req *pb.NewObjectRequest,
) (*pb.NewObjectResponse, error) {
	cls, err := s.requireClass(ctx, req.GetClassHandle())
	if err != nil {
		return nil, err
	}
	var handle int64
	if err := s.withEnv(func(env *jni.Env) error {
		args := s.jvaluesFromProto(ctx, req.GetArgs())
		obj, err := env.NewObject(cls, methodID(req.GetMethodId()), args...)
		if err != nil {
			return err
		}
		handle = s.putLocal(ctx, env, obj)
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.NewObjectResponse{ObjectHandle: handle}, nil
}

// GetObjectClass serves JNIService.GetObjectClass: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.GetObjectClass(ctx, &pb.GetObjectClassRequest{...}).
func (s *Server) GetObjectClass(
	ctx context.Context,
	req *pb.GetObjectClassRequest,
) (*pb.GetObjectClassResponse, error) {
	obj, err := s.requireObject(ctx, req.GetObjectHandle())
	if err != nil {
		return nil, err
	}
	var handle int64
	if err := s.withEnv(func(env *jni.Env) error {
		cls := env.GetObjectClass(obj)
		handle = s.putLocal(ctx, env, &cls.Object)
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.GetObjectClassResponse{ClassHandle: handle}, nil
}

// IsInstanceOf serves JNIService.IsInstanceOf: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.IsInstanceOf(ctx, &pb.IsInstanceOfRequest{...}).
func (s *Server) IsInstanceOf(
	ctx context.Context,
	req *pb.IsInstanceOfRequest,
) (*pb.IsInstanceOfResponse, error) {
	obj, err := s.requireObject(ctx, req.GetObjectHandle())
	if err != nil {
		return nil, err
	}
	cls, err := s.requireClass(ctx, req.GetClassHandle())
	if err != nil {
		return nil, err
	}
	var result bool
	if err := s.withEnv(func(env *jni.Env) error {
		result = env.IsInstanceOf(obj, cls)
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.IsInstanceOfResponse{Result: result}, nil
}

// IsSameObject serves JNIService.IsSameObject: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.IsSameObject(ctx, &pb.IsSameObjectRequest{...}).
func (s *Server) IsSameObject(
	ctx context.Context,
	req *pb.IsSameObjectRequest,
) (*pb.IsSameObjectResponse, error) {
	o1, err := s.requireObject(ctx, req.GetObject1())
	if err != nil {
		return nil, err
	}
	o2, err := s.requireObject(ctx, req.GetObject2())
	if err != nil {
		return nil, err
	}
	var result bool
	if err := s.withEnv(func(env *jni.Env) error {
		result = env.IsSameObject(o1, o2)
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.IsSameObjectResponse{Result: result}, nil
}

// GetObjectRefType serves JNIService.GetObjectRefType: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.GetObjectRefType(ctx, &pb.GetObjectRefTypeRequest{...}).
func (s *Server) GetObjectRefType(
	ctx context.Context,
	req *pb.GetObjectRefTypeRequest,
) (*pb.GetObjectRefTypeResponse, error) {
	obj, err := s.requireObject(ctx, req.GetObjectHandle())
	if err != nil {
		return nil, err
	}
	var refType int32
	if err := s.withEnv(func(env *jni.Env) error {
		refType = int32(env.GetObjectRefType(obj))
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.GetObjectRefTypeResponse{RefType: refType}, nil
}

func (s *Server) DeleteGlobalRef(_ context.Context, req *pb.DeleteGlobalRefRequest) (*pb.DeleteGlobalRefResponse, error) {
	handle := req.GetRefHandle()
	if handle == 0 {
		return &pb.DeleteGlobalRefResponse{}, nil
	}
	if s.VM == nil {
		return nil, status.Error(codes.FailedPrecondition, "JNI VM is not available")
	}
	if s.Handles == nil {
		return nil, status.Error(codes.FailedPrecondition, "handle store is not available")
	}

	if err := s.withEnv(func(env *jni.Env) error {
		s.Handles.Release(env, handle)
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(fmt.Errorf("DeleteGlobalRef: %w", err))
	}

	return &pb.DeleteGlobalRefResponse{}, nil
}

// ---- Method/Field ID lookup ----

// GetMethodID serves JNIService.GetMethodID: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.GetMethodID(ctx, &pb.GetMethodIDRequest{...}).
func (s *Server) GetMethodID(
	ctx context.Context,
	req *pb.GetMethodIDRequest,
) (*pb.GetMethodIDResponse, error) {
	cls, err := s.requireClass(ctx, req.GetClassHandle())
	if err != nil {
		return nil, err
	}
	var id int64
	if err := s.withEnv(func(env *jni.Env) error {
		mid, err := env.GetMethodID(cls, req.GetName(), req.GetSig())
		if err != nil {
			return err
		}
		id = methodIDToInt64(mid)
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.GetMethodIDResponse{MethodId: id}, nil
}

// GetStaticMethodID serves JNIService.GetStaticMethodID: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.GetStaticMethodID(ctx, &pb.GetStaticMethodIDRequest{...}).
func (s *Server) GetStaticMethodID(
	ctx context.Context,
	req *pb.GetStaticMethodIDRequest,
) (*pb.GetStaticMethodIDResponse, error) {
	cls, err := s.requireClass(ctx, req.GetClassHandle())
	if err != nil {
		return nil, err
	}
	var id int64
	if err := s.withEnv(func(env *jni.Env) error {
		mid, err := env.GetStaticMethodID(cls, req.GetName(), req.GetSig())
		if err != nil {
			return err
		}
		id = methodIDToInt64(mid)
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.GetStaticMethodIDResponse{MethodId: id}, nil
}

// GetFieldID serves JNIService.GetFieldID: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.GetFieldID(ctx, &pb.GetFieldIDRequest{...}).
func (s *Server) GetFieldID(
	ctx context.Context,
	req *pb.GetFieldIDRequest,
) (*pb.GetFieldIDResponse, error) {
	cls, err := s.requireClass(ctx, req.GetClassHandle())
	if err != nil {
		return nil, err
	}
	var id int64
	if err := s.withEnv(func(env *jni.Env) error {
		fid, err := env.GetFieldID(cls, req.GetName(), req.GetSig())
		if err != nil {
			return err
		}
		id = fieldIDToInt64(fid)
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.GetFieldIDResponse{FieldId: id}, nil
}

// GetStaticFieldID serves JNIService.GetStaticFieldID: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.GetStaticFieldID(ctx, &pb.GetStaticFieldIDRequest{...}).
func (s *Server) GetStaticFieldID(
	ctx context.Context,
	req *pb.GetStaticFieldIDRequest,
) (*pb.GetStaticFieldIDResponse, error) {
	cls, err := s.requireClass(ctx, req.GetClassHandle())
	if err != nil {
		return nil, err
	}
	var id int64
	if err := s.withEnv(func(env *jni.Env) error {
		fid, err := env.GetStaticFieldID(cls, req.GetName(), req.GetSig())
		if err != nil {
			return err
		}
		id = fieldIDToInt64(fid)
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.GetStaticFieldIDResponse{FieldId: id}, nil
}

// ---- Method calls ----

// CallMethod serves JNIService.CallMethod: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.CallMethod(ctx, &pb.CallMethodRequest{...}).
func (s *Server) CallMethod(
	ctx context.Context,
	req *pb.CallMethodRequest,
) (*pb.CallMethodResponse, error) {
	obj, err := s.requireObject(ctx, req.GetObjectHandle())
	if err != nil {
		return nil, err
	}
	var result *pb.JValue
	if err := s.withEnv(func(env *jni.Env) error {
		mid := methodID(req.GetMethodId())
		args := s.jvaluesFromProto(ctx, req.GetArgs())
		var err error
		result, err = s.callMethod(ctx, env, obj, mid, req.GetReturnType(), args)
		return err
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.CallMethodResponse{Result: result}, nil
}

// CallStaticMethod serves JNIService.CallStaticMethod: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.CallStaticMethod(ctx, &pb.CallStaticMethodRequest{...}).
func (s *Server) CallStaticMethod(
	ctx context.Context,
	req *pb.CallStaticMethodRequest,
) (*pb.CallStaticMethodResponse, error) {
	cls, err := s.requireClass(ctx, req.GetClassHandle())
	if err != nil {
		return nil, err
	}
	var result *pb.JValue
	if err := s.withEnv(func(env *jni.Env) error {
		mid := methodID(req.GetMethodId())
		args := s.jvaluesFromProto(ctx, req.GetArgs())
		var err error
		result, err = s.callStaticMethod(ctx, env, cls, mid, req.GetReturnType(), args)
		return err
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.CallStaticMethodResponse{Result: result}, nil
}

// CallNonvirtualMethod serves JNIService.CallNonvirtualMethod: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.CallNonvirtualMethod(ctx, &pb.CallNonvirtualMethodRequest{...}).
func (s *Server) CallNonvirtualMethod(
	ctx context.Context,
	req *pb.CallNonvirtualMethodRequest,
) (*pb.CallNonvirtualMethodResponse, error) {
	obj, err := s.requireObject(ctx, req.GetObjectHandle())
	if err != nil {
		return nil, err
	}
	cls, err := s.requireClass(ctx, req.GetClassHandle())
	if err != nil {
		return nil, err
	}
	var result *pb.JValue
	if err := s.withEnv(func(env *jni.Env) error {
		mid := methodID(req.GetMethodId())
		args := s.jvaluesFromProto(ctx, req.GetArgs())
		var err error
		result, err = s.callNonvirtualMethod(ctx, env, obj, cls, mid, req.GetReturnType(), args)
		return err
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.CallNonvirtualMethodResponse{Result: result}, nil
}

// callMethod calls the instance method mid on obj and converts its result:
// an object result becomes a handle in ctx's call scope, any other type
// goes through callPrimitiveMethod.
//
// Example: result, err := s.callMethod(ctx, env, obj, mid, pb.JType_INT, nil).
func (s *Server) callMethod(
	ctx context.Context,
	env *jni.Env,
	obj *jni.Object,
	mid jni.MethodID,
	retType pb.JType,
	args []jni.Value,
) (*pb.JValue, error) {
	if retType != pb.JType_OBJECT {
		return callPrimitiveMethod(env, obj, mid, retType, args)
	}
	v, err := env.CallObjectMethod(obj, mid, args...)
	if err != nil {
		return nil, err
	}
	var h int64
	if v != nil && v.Ref() != 0 {
		h = s.putLocal(ctx, env, v)
	}
	return &pb.JValue{Value: &pb.JValue_L{L: h}}, nil
}

// callPrimitiveMethod calls the instance method mid on obj for a VOID or
// primitive retType and returns the result as a JValue (nil for VOID).
// OBJECT and unknown types are errors: their results need a handle or text.
//
// Example: v, err := callPrimitiveMethod(env, obj, mid, pb.JType_DOUBLE, nil).
func callPrimitiveMethod(
	env *jni.Env,
	obj *jni.Object,
	mid jni.MethodID,
	retType pb.JType,
	args []jni.Value,
) (*pb.JValue, error) {
	switch retType {
	case pb.JType_VOID:
		return nil, env.CallVoidMethod(obj, mid, args...)
	case pb.JType_BOOLEAN:
		v, err := env.CallBooleanMethod(obj, mid, args...)
		return &pb.JValue{Value: &pb.JValue_Z{Z: v != 0}}, err
	case pb.JType_BYTE:
		v, err := env.CallByteMethod(obj, mid, args...)
		return &pb.JValue{Value: &pb.JValue_B{B: int32(v)}}, err
	case pb.JType_CHAR:
		v, err := env.CallCharMethod(obj, mid, args...)
		return &pb.JValue{Value: &pb.JValue_C{C: uint32(v)}}, err
	case pb.JType_SHORT:
		v, err := env.CallShortMethod(obj, mid, args...)
		return &pb.JValue{Value: &pb.JValue_S{S: int32(v)}}, err
	case pb.JType_INT:
		v, err := env.CallIntMethod(obj, mid, args...)
		return &pb.JValue{Value: &pb.JValue_I{I: v}}, err
	case pb.JType_LONG:
		v, err := env.CallLongMethod(obj, mid, args...)
		return &pb.JValue{Value: &pb.JValue_J{J: v}}, err
	case pb.JType_FLOAT:
		v, err := env.CallFloatMethod(obj, mid, args...)
		return &pb.JValue{Value: &pb.JValue_F{F: v}}, err
	case pb.JType_DOUBLE:
		v, err := env.CallDoubleMethod(obj, mid, args...)
		return &pb.JValue{Value: &pb.JValue_D{D: v}}, err
	default:
		return nil, fmt.Errorf("unknown return type: %v", retType)
	}
}

func (s *Server) callStaticMethod(
	ctx context.Context,
	env *jni.Env,
	cls *jni.Class,
	mid jni.MethodID,
	retType pb.JType,
	args []jni.Value,
) (*pb.JValue, error) {
	switch retType {
	case pb.JType_VOID:
		return nil, env.CallStaticVoidMethod(cls, mid, args...)
	case pb.JType_BOOLEAN:
		v, err := env.CallStaticBooleanMethod(cls, mid, args...)
		return &pb.JValue{Value: &pb.JValue_Z{Z: v != 0}}, err
	case pb.JType_BYTE:
		v, err := env.CallStaticByteMethod(cls, mid, args...)
		return &pb.JValue{Value: &pb.JValue_B{B: int32(v)}}, err
	case pb.JType_CHAR:
		v, err := env.CallStaticCharMethod(cls, mid, args...)
		return &pb.JValue{Value: &pb.JValue_C{C: uint32(v)}}, err
	case pb.JType_SHORT:
		v, err := env.CallStaticShortMethod(cls, mid, args...)
		return &pb.JValue{Value: &pb.JValue_S{S: int32(v)}}, err
	case pb.JType_INT:
		v, err := env.CallStaticIntMethod(cls, mid, args...)
		return &pb.JValue{Value: &pb.JValue_I{I: v}}, err
	case pb.JType_LONG:
		v, err := env.CallStaticLongMethod(cls, mid, args...)
		return &pb.JValue{Value: &pb.JValue_J{J: v}}, err
	case pb.JType_FLOAT:
		v, err := env.CallStaticFloatMethod(cls, mid, args...)
		return &pb.JValue{Value: &pb.JValue_F{F: v}}, err
	case pb.JType_DOUBLE:
		v, err := env.CallStaticDoubleMethod(cls, mid, args...)
		return &pb.JValue{Value: &pb.JValue_D{D: v}}, err
	case pb.JType_OBJECT:
		v, err := env.CallStaticObjectMethod(cls, mid, args...)
		if err != nil {
			return nil, err
		}
		var h int64
		if v != nil && v.Ref() != 0 {
			h = s.putLocal(ctx, env, v)
		}
		return &pb.JValue{Value: &pb.JValue_L{L: h}}, nil
	default:
		return nil, fmt.Errorf("unknown return type: %v", retType)
	}
}

func (s *Server) callNonvirtualMethod(
	ctx context.Context,
	env *jni.Env,
	obj *jni.Object,
	cls *jni.Class,
	mid jni.MethodID,
	retType pb.JType,
	args []jni.Value,
) (*pb.JValue, error) {
	switch retType {
	case pb.JType_VOID:
		return nil, env.CallNonvirtualVoidMethod(obj, cls, mid, args...)
	case pb.JType_BOOLEAN:
		v, err := env.CallNonvirtualBooleanMethod(obj, cls, mid, args...)
		return &pb.JValue{Value: &pb.JValue_Z{Z: v != 0}}, err
	case pb.JType_BYTE:
		v, err := env.CallNonvirtualByteMethod(obj, cls, mid, args...)
		return &pb.JValue{Value: &pb.JValue_B{B: int32(v)}}, err
	case pb.JType_CHAR:
		v, err := env.CallNonvirtualCharMethod(obj, cls, mid, args...)
		return &pb.JValue{Value: &pb.JValue_C{C: uint32(v)}}, err
	case pb.JType_SHORT:
		v, err := env.CallNonvirtualShortMethod(obj, cls, mid, args...)
		return &pb.JValue{Value: &pb.JValue_S{S: int32(v)}}, err
	case pb.JType_INT:
		v, err := env.CallNonvirtualIntMethod(obj, cls, mid, args...)
		return &pb.JValue{Value: &pb.JValue_I{I: v}}, err
	case pb.JType_LONG:
		v, err := env.CallNonvirtualLongMethod(obj, cls, mid, args...)
		return &pb.JValue{Value: &pb.JValue_J{J: v}}, err
	case pb.JType_FLOAT:
		v, err := env.CallNonvirtualFloatMethod(obj, cls, mid, args...)
		return &pb.JValue{Value: &pb.JValue_F{F: v}}, err
	case pb.JType_DOUBLE:
		v, err := env.CallNonvirtualDoubleMethod(obj, cls, mid, args...)
		return &pb.JValue{Value: &pb.JValue_D{D: v}}, err
	case pb.JType_OBJECT:
		v, err := env.CallNonvirtualObjectMethod(obj, cls, mid, args...)
		if err != nil {
			return nil, err
		}
		var h int64
		if v != nil && v.Ref() != 0 {
			h = s.putLocal(ctx, env, v)
		}
		return &pb.JValue{Value: &pb.JValue_L{L: h}}, nil
	default:
		return nil, fmt.Errorf("unknown return type: %v", retType)
	}
}

// ---- String ----

// NewStringUTF serves JNIService.NewStringUTF: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.NewStringUTF(ctx, &pb.NewStringUTFRequest{...}).
func (s *Server) NewStringUTF(
	ctx context.Context,
	req *pb.NewStringUTFRequest,
) (*pb.NewStringUTFResponse, error) {
	var handle int64
	if err := s.withEnv(func(env *jni.Env) error {
		str, err := env.NewStringUTF(req.GetValue())
		if err != nil {
			return err
		}
		handle = s.putLocal(ctx, env, &str.Object)
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.NewStringUTFResponse{StringHandle: handle}, nil
}

// GetStringUTFChars serves JNIService.GetStringUTFChars: it returns the
// String's text as standard UTF-8 read from its UTF-16 chars
// (javaStringText), not JNI's modified UTF-8, so a supplementary
// character comes back intact and a lone surrogate as U+FFFD.
//
// Example: client.GetStringUTFChars(ctx, &pb.GetStringUTFCharsRequest{...}).
func (s *Server) GetStringUTFChars(
	ctx context.Context,
	req *pb.GetStringUTFCharsRequest,
) (*pb.GetStringUTFCharsResponse, error) {
	obj, err := s.requireObject(ctx, req.GetStringHandle())
	if err != nil {
		return nil, err
	}
	var value string
	if err := s.withEnv(func(env *jni.Env) error {
		var textErr error
		value, textErr = javaStringText(env, (*jni.String)(unsafe.Pointer(obj)))
		return textErr
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.GetStringUTFCharsResponse{Value: value}, nil
}

// javaStringText returns str's text as standard UTF-8. It reads the
// UTF-16 chars rather than JNI's modified UTF-8, which encodes a
// supplementary character (e.g. an emoji) as two 3-byte surrogates and NUL
// as two bytes: invalid UTF-8 that fails proto3 marshalling of a string
// field. NUL comes back as a 0 byte; a lone surrogate, which no UTF-8 can
// encode, becomes U+FFFD.
//
// Example: text, err := javaStringText(env, str) gives "a😀" for that Java String.
func javaStringText(
	env *jni.Env,
	str *jni.String,
) (string, error) {
	n := env.GetStringLength(str)
	if n == 0 {
		return "", nil
	}
	chars := make([]uint16, n)
	if err := env.GetStringRegion(str, 0, n, chars); err != nil {
		return "", err
	}
	return string(utf16.Decode(chars)), nil
}

// GetStringLength serves JNIService.GetStringLength: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.GetStringLength(ctx, &pb.GetStringLengthRequest{...}).
func (s *Server) GetStringLength(
	ctx context.Context,
	req *pb.GetStringLengthRequest,
) (*pb.GetStringLengthResponse, error) {
	obj, err := s.requireObject(ctx, req.GetStringHandle())
	if err != nil {
		return nil, err
	}
	var length int32
	if err := s.withEnv(func(env *jni.Env) error {
		str := (*jni.String)(unsafe.Pointer(obj))
		length = env.GetStringLength(str)
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.GetStringLengthResponse{Length: length}, nil
}

// ---- Exception handling ----

func (s *Server) ExceptionCheck(_ context.Context, _ *pb.ExceptionCheckRequest) (*pb.ExceptionCheckResponse, error) {
	var has bool
	if err := s.withEnv(func(env *jni.Env) error {
		has = env.ExceptionCheck()
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.ExceptionCheckResponse{HasException: has}, nil
}

func (s *Server) ExceptionClear(_ context.Context, _ *pb.ExceptionClearRequest) (*pb.ExceptionClearResponse, error) {
	if err := s.withEnv(func(env *jni.Env) error {
		env.ExceptionClear()
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.ExceptionClearResponse{}, nil
}

func (s *Server) ExceptionDescribe(_ context.Context, _ *pb.ExceptionDescribeRequest) (*pb.ExceptionDescribeResponse, error) {
	if err := s.withEnv(func(env *jni.Env) error {
		env.ExceptionDescribe()
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.ExceptionDescribeResponse{}, nil
}

// ExceptionOccurred serves JNIService.ExceptionOccurred: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.ExceptionOccurred(ctx, &pb.ExceptionOccurredRequest{...}).
func (s *Server) ExceptionOccurred(
	ctx context.Context,
	_ *pb.ExceptionOccurredRequest,
) (*pb.ExceptionOccurredResponse, error) {
	var handle int64
	if err := s.withEnv(func(env *jni.Env) error {
		t := env.ExceptionOccurred()
		if t != nil {
			handle = s.putLocal(ctx, env, &t.Object)
		}
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.ExceptionOccurredResponse{ThrowableHandle: handle}, nil
}

// Throw serves JNIService.Throw: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.Throw(ctx, &pb.ThrowRequest{...}).
func (s *Server) Throw(
	ctx context.Context,
	req *pb.ThrowRequest,
) (*pb.ThrowResponse, error) {
	obj, err := s.requireObject(ctx, req.GetThrowableHandle())
	if err != nil {
		return nil, err
	}
	if err := s.withEnv(func(env *jni.Env) error {
		return env.Throw((*jni.Throwable)(unsafe.Pointer(obj)))
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.ThrowResponse{}, nil
}

// ThrowNew serves JNIService.ThrowNew: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.ThrowNew(ctx, &pb.ThrowNewRequest{...}).
func (s *Server) ThrowNew(
	ctx context.Context,
	req *pb.ThrowNewRequest,
) (*pb.ThrowNewResponse, error) {
	cls, err := s.requireClass(ctx, req.GetClassHandle())
	if err != nil {
		return nil, err
	}
	if err := s.withEnv(func(env *jni.Env) error {
		return env.ThrowNew(cls, req.GetMessage())
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.ThrowNewResponse{}, nil
}

// ---- Monitor ----

// MonitorEnter serves JNIService.MonitorEnter: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.MonitorEnter(ctx, &pb.MonitorEnterRequest{...}).
func (s *Server) MonitorEnter(
	ctx context.Context,
	req *pb.MonitorEnterRequest,
) (*pb.MonitorEnterResponse, error) {
	obj, err := s.requireObject(ctx, req.GetObjectHandle())
	if err != nil {
		return nil, err
	}
	if err := s.withEnv(func(env *jni.Env) error {
		return env.MonitorEnter(obj)
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.MonitorEnterResponse{}, nil
}

// MonitorExit serves JNIService.MonitorExit: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.MonitorExit(ctx, &pb.MonitorExitRequest{...}).
func (s *Server) MonitorExit(
	ctx context.Context,
	req *pb.MonitorExitRequest,
) (*pb.MonitorExitResponse, error) {
	obj, err := s.requireObject(ctx, req.GetObjectHandle())
	if err != nil {
		return nil, err
	}
	if err := s.withEnv(func(env *jni.Env) error {
		return env.MonitorExit(obj)
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.MonitorExitResponse{}, nil
}

// ---- Local frame ----

func (s *Server) PushLocalFrame(_ context.Context, req *pb.PushLocalFrameRequest) (*pb.PushLocalFrameResponse, error) {
	if err := s.withEnv(func(env *jni.Env) error {
		return env.PushLocalFrame(req.GetCapacity())
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.PushLocalFrameResponse{}, nil
}

// PopLocalFrame serves JNIService.PopLocalFrame: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.PopLocalFrame(ctx, &pb.PopLocalFrameRequest{...}).
func (s *Server) PopLocalFrame(
	ctx context.Context,
	req *pb.PopLocalFrameRequest,
) (*pb.PopLocalFrameResponse, error) {
	var handle int64
	if err := s.withEnv(func(env *jni.Env) error {
		result := env.PopLocalFrame(s.borrowObject(ctx, req.GetResultHandle()))
		if result != nil {
			handle = s.putLocal(ctx, env, result)
		}
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.PopLocalFrameResponse{ResultHandle: handle}, nil
}

func (s *Server) EnsureLocalCapacity(_ context.Context, req *pb.EnsureLocalCapacityRequest) (*pb.EnsureLocalCapacityResponse, error) {
	if err := s.withEnv(func(env *jni.Env) error {
		return env.EnsureLocalCapacity(req.GetCapacity())
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.EnsureLocalCapacityResponse{}, nil
}

// ---- Reflection ----

// FromReflectedMethod serves JNIService.FromReflectedMethod: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.FromReflectedMethod(ctx, &pb.FromReflectedMethodRequest{...}).
func (s *Server) FromReflectedMethod(
	ctx context.Context,
	req *pb.FromReflectedMethodRequest,
) (*pb.FromReflectedMethodResponse, error) {
	obj, err := s.requireObject(ctx, req.GetMethodObject())
	if err != nil {
		return nil, err
	}
	var id int64
	if err := s.withEnv(func(env *jni.Env) error {
		mid := env.FromReflectedMethod(obj)
		id = methodIDToInt64(mid)
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.FromReflectedMethodResponse{MethodId: id}, nil
}

// FromReflectedField serves JNIService.FromReflectedField: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.FromReflectedField(ctx, &pb.FromReflectedFieldRequest{...}).
func (s *Server) FromReflectedField(
	ctx context.Context,
	req *pb.FromReflectedFieldRequest,
) (*pb.FromReflectedFieldResponse, error) {
	obj, err := s.requireObject(ctx, req.GetFieldObject())
	if err != nil {
		return nil, err
	}
	var id int64
	if err := s.withEnv(func(env *jni.Env) error {
		fid := env.FromReflectedField(obj)
		id = fieldIDToInt64(fid)
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.FromReflectedFieldResponse{FieldId: id}, nil
}

// ToReflectedMethod serves JNIService.ToReflectedMethod: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.ToReflectedMethod(ctx, &pb.ToReflectedMethodRequest{...}).
func (s *Server) ToReflectedMethod(
	ctx context.Context,
	req *pb.ToReflectedMethodRequest,
) (*pb.ToReflectedMethodResponse, error) {
	cls, err := s.requireClass(ctx, req.GetClassHandle())
	if err != nil {
		return nil, err
	}
	var handle int64
	if err := s.withEnv(func(env *jni.Env) error {
		obj := env.ToReflectedMethod(cls, methodID(req.GetMethodId()), req.GetIsStatic())
		if obj != nil {
			handle = s.putLocal(ctx, env, obj)
		}
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.ToReflectedMethodResponse{MethodObject: handle}, nil
}

// ToReflectedField serves JNIService.ToReflectedField: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.ToReflectedField(ctx, &pb.ToReflectedFieldRequest{...}).
func (s *Server) ToReflectedField(
	ctx context.Context,
	req *pb.ToReflectedFieldRequest,
) (*pb.ToReflectedFieldResponse, error) {
	cls, err := s.requireClass(ctx, req.GetClassHandle())
	if err != nil {
		return nil, err
	}
	var handle int64
	if err := s.withEnv(func(env *jni.Env) error {
		obj := env.ToReflectedField(cls, fieldID(req.GetFieldId()), req.GetIsStatic())
		if obj != nil {
			handle = s.putLocal(ctx, env, obj)
		}
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.ToReflectedFieldResponse{FieldObject: handle}, nil
}

// ---- Array operations ----

// TODO(array-type-check): check the handle is an array (IsInstanceOf) before
// GetArrayLength; ART aborts the whole service on a non-array handle.
//
// GetArrayLength serves JNIService.GetArrayLength: the JNIEnv operation
// of the same name on a borrowed array handle.
//
// Example: client.GetArrayLength(ctx, &pb.GetArrayLengthRequest{ArrayHandle: h}).
func (s *Server) GetArrayLength(
	ctx context.Context,
	req *pb.GetArrayLengthRequest,
) (*pb.GetArrayLengthResponse, error) {
	obj, err := s.requireObject(ctx, req.GetArrayHandle())
	if err != nil {
		return nil, err
	}
	var length int32
	if err := s.withEnv(func(env *jni.Env) error {
		length = env.GetArrayLength((*jni.Array)(unsafe.Pointer(obj)))
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.GetArrayLengthResponse{Length: length}, nil
}

// NewObjectArray serves JNIService.NewObjectArray: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.NewObjectArray(ctx, &pb.NewObjectArrayRequest{...}).
func (s *Server) NewObjectArray(
	ctx context.Context,
	req *pb.NewObjectArrayRequest,
) (*pb.NewObjectArrayResponse, error) {
	cls, err := s.requireClass(ctx, req.GetClassHandle())
	if err != nil {
		return nil, err
	}
	var handle int64
	if err := s.withEnv(func(env *jni.Env) error {
		var initElem *jni.Object
		if req.GetInitElement() != 0 {
			initElem = s.borrowObject(ctx, req.GetInitElement())
		}
		arr, err := env.NewObjectArray(req.GetLength(), cls, initElem)
		if err != nil {
			return err
		}
		handle = s.putLocal(ctx, env, &arr.Object)
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.NewObjectArrayResponse{ArrayHandle: handle}, nil
}

// GetObjectArrayElement serves JNIService.GetObjectArrayElement: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.GetObjectArrayElement(ctx, &pb.GetObjectArrayElementRequest{...}).
func (s *Server) GetObjectArrayElement(
	ctx context.Context,
	req *pb.GetObjectArrayElementRequest,
) (*pb.GetObjectArrayElementResponse, error) {
	obj, err := s.requireObject(ctx, req.GetArrayHandle())
	if err != nil {
		return nil, err
	}
	var handle int64
	if err := s.withEnv(func(env *jni.Env) error {
		arr := (*jni.ObjectArray)(unsafe.Pointer(obj))
		elem, err := env.GetObjectArrayElement(arr, req.GetIndex())
		if err != nil {
			return err
		}
		if elem != nil && elem.Ref() != 0 {
			handle = s.putLocal(ctx, env, elem)
		}
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.GetObjectArrayElementResponse{ElementHandle: handle}, nil
}

// SetObjectArrayElement serves JNIService.SetObjectArrayElement: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.SetObjectArrayElement(ctx, &pb.SetObjectArrayElementRequest{...}).
func (s *Server) SetObjectArrayElement(
	ctx context.Context,
	req *pb.SetObjectArrayElementRequest,
) (*pb.SetObjectArrayElementResponse, error) {
	obj, err := s.requireObject(ctx, req.GetArrayHandle())
	if err != nil {
		return nil, err
	}
	if err := s.withEnv(func(env *jni.Env) error {
		arr := (*jni.ObjectArray)(unsafe.Pointer(obj))
		var elem *jni.Object
		if req.GetElementHandle() != 0 {
			elem = s.borrowObject(ctx, req.GetElementHandle())
		}
		return env.SetObjectArrayElement(arr, req.GetIndex(), elem)
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.SetObjectArrayElementResponse{}, nil
}

// NewPrimitiveArray serves JNIService.NewPrimitiveArray: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.NewPrimitiveArray(ctx, &pb.NewPrimitiveArrayRequest{...}).
func (s *Server) NewPrimitiveArray(
	ctx context.Context,
	req *pb.NewPrimitiveArrayRequest,
) (*pb.NewPrimitiveArrayResponse, error) {
	var handle int64
	if err := s.withEnv(func(env *jni.Env) error {
		switch req.GetElementType() {
		case pb.JType_BOOLEAN:
			arr := env.NewBooleanArray(req.GetLength())
			handle = s.putLocal(ctx, env, &arr.Object)
		case pb.JType_BYTE:
			arr := env.NewByteArray(req.GetLength())
			handle = s.putLocal(ctx, env, &arr.Object)
		case pb.JType_CHAR:
			arr := env.NewCharArray(req.GetLength())
			handle = s.putLocal(ctx, env, &arr.Object)
		case pb.JType_SHORT:
			arr := env.NewShortArray(req.GetLength())
			handle = s.putLocal(ctx, env, &arr.Object)
		case pb.JType_INT:
			arr := env.NewIntArray(req.GetLength())
			handle = s.putLocal(ctx, env, &arr.Object)
		case pb.JType_LONG:
			arr := env.NewLongArray(req.GetLength())
			handle = s.putLocal(ctx, env, &arr.Object)
		case pb.JType_FLOAT:
			arr := env.NewFloatArray(req.GetLength())
			handle = s.putLocal(ctx, env, &arr.Object)
		case pb.JType_DOUBLE:
			arr := env.NewDoubleArray(req.GetLength())
			handle = s.putLocal(ctx, env, &arr.Object)
		default:
			return fmt.Errorf("unsupported element type: %v", req.GetElementType())
		}
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.NewPrimitiveArrayResponse{ArrayHandle: handle}, nil
}

// ---- Bulk byte array transfer ----

// TODO(array-type-check): check the handle is a byte[] (IsInstanceOf) before reading;
// ART aborts the whole service on a wrong-typed handle.
//
// GetByteArrayData serves JNIService.GetByteArrayData: it copies a
// borrowed byte[] handle's contents into the response.
//
// Example: client.GetByteArrayData(ctx, &pb.GetByteArrayDataRequest{ArrayHandle: h}).
func (s *Server) GetByteArrayData(
	ctx context.Context,
	req *pb.GetByteArrayDataRequest,
) (*pb.GetByteArrayDataResponse, error) {
	obj, err := s.requireObject(ctx, req.GetArrayHandle())
	if err != nil {
		return nil, err
	}
	var data []byte
	if err := s.withEnv(func(env *jni.Env) error {
		arr := (*jni.Array)(unsafe.Pointer(obj))
		byteArr := (*jni.ByteArray)(unsafe.Pointer(obj))
		length := env.GetArrayLength(arr)
		data = make([]byte, length)
		if length > 0 {
			env.GetByteArrayRegion(byteArr, 0, length, unsafe.Pointer(&data[0]))
		}
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.GetByteArrayDataResponse{Data: data}, nil
}

// ---- Field access ----

// GetField serves JNIService.GetField: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.GetField(ctx, &pb.GetFieldValueRequest{...}).
func (s *Server) GetField(
	ctx context.Context,
	req *pb.GetFieldValueRequest,
) (*pb.GetFieldValueResponse, error) {
	obj, err := s.requireObject(ctx, req.GetObjectHandle())
	if err != nil {
		return nil, err
	}
	var result *pb.JValue
	if err := s.withEnv(func(env *jni.Env) error {
		fid := fieldID(req.GetFieldId())
		var err error
		result, err = s.getFieldValue(ctx, env, obj, fid, req.GetFieldType())
		return err
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.GetFieldValueResponse{Result: result}, nil
}

// SetField serves JNIService.SetField: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.SetField(ctx, &pb.SetFieldValueRequest{...}).
func (s *Server) SetField(
	ctx context.Context,
	req *pb.SetFieldValueRequest,
) (*pb.SetFieldValueResponse, error) {
	obj, err := s.requireObject(ctx, req.GetObjectHandle())
	if err != nil {
		return nil, err
	}
	val := req.GetValue()
	if val == nil || val.GetValue() == nil {
		return nil, status.Errorf(codes.InvalidArgument, "value must not be nil")
	}
	if err := s.withEnv(func(env *jni.Env) error {
		fid := fieldID(req.GetFieldId())
		return s.setFieldValue(ctx, env, obj, fid, val)
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.SetFieldValueResponse{}, nil
}

// GetStaticField serves JNIService.GetStaticField: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.GetStaticField(ctx, &pb.GetStaticFieldValueRequest{...}).
func (s *Server) GetStaticField(
	ctx context.Context,
	req *pb.GetStaticFieldValueRequest,
) (*pb.GetStaticFieldValueResponse, error) {
	cls, err := s.requireClass(ctx, req.GetClassHandle())
	if err != nil {
		return nil, err
	}
	var result *pb.JValue
	if err := s.withEnv(func(env *jni.Env) error {
		fid := fieldID(req.GetFieldId())
		var err error
		result, err = s.getStaticFieldValue(ctx, env, cls, fid, req.GetFieldType())
		return err
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.GetStaticFieldValueResponse{Result: result}, nil
}

// SetStaticField serves JNIService.SetStaticField: the JNIEnv operation of the same
// name, with request object handles borrowed by the call and any
// returned object stored in the call scope.
//
// Example: client.SetStaticField(ctx, &pb.SetStaticFieldValueRequest{...}).
func (s *Server) SetStaticField(
	ctx context.Context,
	req *pb.SetStaticFieldValueRequest,
) (*pb.SetStaticFieldValueResponse, error) {
	cls, err := s.requireClass(ctx, req.GetClassHandle())
	if err != nil {
		return nil, err
	}
	val := req.GetValue()
	if val == nil || val.GetValue() == nil {
		return nil, status.Errorf(codes.InvalidArgument, "value must not be nil")
	}
	if err := s.withEnv(func(env *jni.Env) error {
		fid := fieldID(req.GetFieldId())
		return s.setStaticFieldValue(ctx, env, cls, fid, val)
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.SetStaticFieldValueResponse{}, nil
}

func (s *Server) getFieldValue(
	ctx context.Context,
	env *jni.Env,
	obj *jni.Object,
	fid jni.FieldID,
	fieldType pb.JType,
) (*pb.JValue, error) {
	switch fieldType {
	case pb.JType_BOOLEAN:
		return &pb.JValue{Value: &pb.JValue_Z{Z: env.GetBooleanField(obj, fid) != 0}}, nil
	case pb.JType_BYTE:
		return &pb.JValue{Value: &pb.JValue_B{B: int32(env.GetByteField(obj, fid))}}, nil
	case pb.JType_CHAR:
		return &pb.JValue{Value: &pb.JValue_C{C: uint32(env.GetCharField(obj, fid))}}, nil
	case pb.JType_SHORT:
		return &pb.JValue{Value: &pb.JValue_S{S: int32(env.GetShortField(obj, fid))}}, nil
	case pb.JType_INT:
		return &pb.JValue{Value: &pb.JValue_I{I: env.GetIntField(obj, fid)}}, nil
	case pb.JType_LONG:
		return &pb.JValue{Value: &pb.JValue_J{J: env.GetLongField(obj, fid)}}, nil
	case pb.JType_FLOAT:
		return &pb.JValue{Value: &pb.JValue_F{F: env.GetFloatField(obj, fid)}}, nil
	case pb.JType_DOUBLE:
		return &pb.JValue{Value: &pb.JValue_D{D: env.GetDoubleField(obj, fid)}}, nil
	case pb.JType_OBJECT:
		v := env.GetObjectField(obj, fid)
		var h int64
		if v != nil && v.Ref() != 0 {
			h = s.putLocal(ctx, env, v)
		}
		return &pb.JValue{Value: &pb.JValue_L{L: h}}, nil
	default:
		return nil, fmt.Errorf("unknown field type: %v", fieldType)
	}
}

// setFieldValue sets obj's instance field fid to val, borrowing an object
// value's handle for the call.
//
// Example: SetField calls it inside withEnv.
func (s *Server) setFieldValue(
	ctx context.Context,
	env *jni.Env,
	obj *jni.Object,
	fid jni.FieldID,
	val *pb.JValue,
) error {
	if val == nil || val.GetValue() == nil {
		return fmt.Errorf("value must not be nil")
	}
	switch v := val.GetValue().(type) {
	case *pb.JValue_Z:
		var b uint8
		if v.Z {
			b = 1
		}
		env.SetBooleanField(obj, fid, b)
	case *pb.JValue_B:
		env.SetByteField(obj, fid, int8(v.B))
	case *pb.JValue_C:
		env.SetCharField(obj, fid, uint16(v.C))
	case *pb.JValue_S:
		env.SetShortField(obj, fid, int16(v.S))
	case *pb.JValue_I:
		env.SetIntField(obj, fid, v.I)
	case *pb.JValue_J:
		env.SetLongField(obj, fid, v.J)
	case *pb.JValue_F:
		env.SetFloatField(obj, fid, v.F)
	case *pb.JValue_D:
		env.SetDoubleField(obj, fid, v.D)
	case *pb.JValue_L:
		env.SetObjectField(obj, fid, s.borrowObject(ctx, v.L))
	}
	return nil
}

func (s *Server) getStaticFieldValue(
	ctx context.Context,
	env *jni.Env,
	cls *jni.Class,
	fid jni.FieldID,
	fieldType pb.JType,
) (*pb.JValue, error) {
	switch fieldType {
	case pb.JType_BOOLEAN:
		return &pb.JValue{Value: &pb.JValue_Z{Z: env.GetStaticBooleanField(cls, fid) != 0}}, nil
	case pb.JType_BYTE:
		return &pb.JValue{Value: &pb.JValue_B{B: int32(env.GetStaticByteField(cls, fid))}}, nil
	case pb.JType_CHAR:
		return &pb.JValue{Value: &pb.JValue_C{C: uint32(env.GetStaticCharField(cls, fid))}}, nil
	case pb.JType_SHORT:
		return &pb.JValue{Value: &pb.JValue_S{S: int32(env.GetStaticShortField(cls, fid))}}, nil
	case pb.JType_INT:
		return &pb.JValue{Value: &pb.JValue_I{I: env.GetStaticIntField(cls, fid)}}, nil
	case pb.JType_LONG:
		return &pb.JValue{Value: &pb.JValue_J{J: env.GetStaticLongField(cls, fid)}}, nil
	case pb.JType_FLOAT:
		return &pb.JValue{Value: &pb.JValue_F{F: env.GetStaticFloatField(cls, fid)}}, nil
	case pb.JType_DOUBLE:
		return &pb.JValue{Value: &pb.JValue_D{D: env.GetStaticDoubleField(cls, fid)}}, nil
	case pb.JType_OBJECT:
		v := env.GetStaticObjectField(cls, fid)
		var h int64
		if v != nil && v.Ref() != 0 {
			h = s.putLocal(ctx, env, v)
		}
		return &pb.JValue{Value: &pb.JValue_L{L: h}}, nil
	default:
		return nil, fmt.Errorf("unknown field type: %v", fieldType)
	}
}

// setStaticFieldValue sets cls's static field fid to val, borrowing an
// object value's handle for the call.
//
// Example: SetStaticField calls it inside withEnv.
func (s *Server) setStaticFieldValue(
	ctx context.Context,
	env *jni.Env,
	cls *jni.Class,
	fid jni.FieldID,
	val *pb.JValue,
) error {
	if val == nil || val.GetValue() == nil {
		return fmt.Errorf("value must not be nil")
	}
	switch v := val.GetValue().(type) {
	case *pb.JValue_Z:
		var b uint8
		if v.Z {
			b = 1
		}
		env.SetStaticBooleanField(cls, fid, b)
	case *pb.JValue_B:
		env.SetStaticByteField(cls, fid, int8(v.B))
	case *pb.JValue_C:
		env.SetStaticCharField(cls, fid, uint16(v.C))
	case *pb.JValue_S:
		env.SetStaticShortField(cls, fid, int16(v.S))
	case *pb.JValue_I:
		env.SetStaticIntField(cls, fid, v.I)
	case *pb.JValue_J:
		env.SetStaticLongField(cls, fid, v.J)
	case *pb.JValue_F:
		env.SetStaticFloatField(cls, fid, v.F)
	case *pb.JValue_D:
		env.SetStaticDoubleField(cls, fid, v.D)
	case *pb.JValue_L:
		env.SetStaticObjectField(cls, fid, s.borrowObject(ctx, v.L))
	}
	return nil
}
