package jni_raw

import (
	"context"
	"fmt"
	"unsafe"

	"github.com/AndroidGoLab/jni"
	"github.com/AndroidGoLab/jni-proxy/jnistatus"
	pb "github.com/AndroidGoLab/jni-proxy/proto/jni_raw"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// objectArrayDescriptor is the JNI class name every reference array is an
// instance of.
//
// Example: env.FindClass(objectArrayDescriptor).
const objectArrayDescriptor = "[Ljava/lang/Object;"

// elementJNI is the JNI work CallMethodsOnElements does, so its loop can be
// tested without a JVM. Every local reference it hands out (the array
// class, each element, each String result) comes back through deleteLocal,
// so a wrapper can count them. envElementJNI is the production one.
//
// Example: runCallsOnElements(ctx, envElementJNI{env: env}, arr, req, args).
type elementJNI interface {
	// objectArrayClass returns a local reference to the class every
	// reference array is an instance of.
	//
	// Example: cls, err := j.objectArrayClass().
	objectArrayClass() (*jni.Object, error)
	// isInstanceOf reports whether obj is an instance of cls.
	//
	// Example: ok := j.isInstanceOf(arr, cls).
	isInstanceOf(
		obj *jni.Object,
		cls *jni.Object,
	) bool
	// arrayLength returns the length of the array obj.
	//
	// Example: n := j.arrayLength(obj).
	arrayLength(obj *jni.Object) int32
	// element returns a local reference to arr[index], nil for a null element.
	//
	// Example: elem, err := j.element(arr, 3).
	element(
		arr *jni.Object,
		index int32,
	) (*jni.Object, error)
	// callPrimitive calls a VOID or primitive method, as CallMethod does.
	//
	// Example: v, err := j.callPrimitive(elem, mid, pb.JType_INT, nil).
	callPrimitive(
		obj *jni.Object,
		mid jni.MethodID,
		retType pb.JType,
		args []jni.Value,
	) (*pb.JValue, error)
	// callObject calls an object-returning method and returns its result
	// as a local reference, nil for a Java null.
	//
	// Example: str, err := j.callObject(elem, mid, nil).
	callObject(
		obj *jni.Object,
		mid jni.MethodID,
		args []jni.Value,
	) (*jni.Object, error)
	// stringText reads a String's text as GetStringUTFChars does.
	//
	// Example: text, err := j.stringText(str).
	stringText(str *jni.Object) (string, error)
	// deleteLocal deletes a local reference this interface returned.
	//
	// Example: j.deleteLocal(elem).
	deleteLocal(obj *jni.Object)
}

// envElementJNI does elementJNI's work through a JNI env.
//
// Example: envElementJNI{env: env}.
type envElementJNI struct {
	// env is the calling thread's JNI env.
	env *jni.Env
}

// objectArrayClass calls FindClass(objectArrayDescriptor).
//
// Example: see elementJNI.objectArrayClass.
func (j envElementJNI) objectArrayClass() (*jni.Object, error) {
	cls, err := j.env.FindClass(objectArrayDescriptor)
	if err != nil {
		return nil, fmt.Errorf("FindClass(%s): %w", objectArrayDescriptor, err)
	}
	return &cls.Object, nil
}

// isInstanceOf calls IsInstanceOf.
//
// Example: see elementJNI.isInstanceOf.
func (j envElementJNI) isInstanceOf(
	obj *jni.Object,
	cls *jni.Object,
) bool {
	return j.env.IsInstanceOf(obj, (*jni.Class)(unsafe.Pointer(cls)))
}

// arrayLength calls GetArrayLength.
//
// Example: see elementJNI.arrayLength.
func (j envElementJNI) arrayLength(obj *jni.Object) int32 {
	return j.env.GetArrayLength((*jni.Array)(unsafe.Pointer(obj)))
}

// element calls GetObjectArrayElement.
//
// Example: see elementJNI.element.
func (j envElementJNI) element(
	arr *jni.Object,
	index int32,
) (*jni.Object, error) {
	elem, err := j.env.GetObjectArrayElement((*jni.ObjectArray)(unsafe.Pointer(arr)), index)
	if err != nil || elem == nil || elem.Ref() == 0 {
		return nil, err
	}
	return elem, nil
}

// callPrimitive calls callPrimitiveMethod.
//
// Example: see elementJNI.callPrimitive.
func (j envElementJNI) callPrimitive(
	obj *jni.Object,
	mid jni.MethodID,
	retType pb.JType,
	args []jni.Value,
) (*pb.JValue, error) {
	return callPrimitiveMethod(j.env, obj, mid, retType, args)
}

// callObject calls CallObjectMethod.
//
// Example: see elementJNI.callObject.
func (j envElementJNI) callObject(
	obj *jni.Object,
	mid jni.MethodID,
	args []jni.Value,
) (*jni.Object, error) {
	v, err := j.env.CallObjectMethod(obj, mid, args...)
	if err != nil || v == nil || v.Ref() == 0 {
		return nil, err
	}
	return v, nil
}

// stringText calls javaStringText.
//
// Example: see elementJNI.stringText.
func (j envElementJNI) stringText(str *jni.Object) (string, error) {
	return javaStringText(j.env, (*jni.String)(unsafe.Pointer(str)))
}

// deleteLocal calls DeleteLocalRef.
//
// Example: see elementJNI.deleteLocal.
func (j envElementJNI) deleteLocal(obj *jni.Object) {
	j.env.DeleteLocalRef(obj)
}

// CallMethodsOnElements calls each requested instance method on every
// element of an Object[] range and returns one column per call; see the
// proto for the contract. Besides its own grant (checked by the
// interceptor, or by Batch's route) it needs GetObjectArrayElement,
// CallMethod and, for string_text calls, GetStringUTFChars, all checked
// before any JNI work. It creates no handles.
//
// Example: CallMethodsOnElements(ctx, &pb.CallMethodsOnElementsRequest{ArrayHandle: h, Length: n,
// Calls: []*pb.ElementCall{{MethodId: getUid, ReturnType: pb.JType_INT}}}).
func (s *Server) CallMethodsOnElements(
	ctx context.Context,
	req *pb.CallMethodsOnElementsRequest,
) (*pb.CallMethodsOnElementsResponse, error) {
	if s.Authorizer == nil {
		return nil, status.Error(codes.FailedPrecondition, "authorizer is not available")
	}
	if err := checkCallsOnElementsRequest(req); err != nil {
		return nil, err
	}
	for _, method := range callsOnElementsGrants(req) {
		if err := s.Authorizer.Authorize(ctx, method); err != nil {
			return nil, err
		}
	}
	arr, err := s.requireObject(ctx, req.GetArrayHandle())
	if err != nil {
		return nil, err
	}
	args := make([][]jni.Value, len(req.GetCalls()))
	for i, call := range req.GetCalls() {
		args[i] = s.jvaluesFromProto(ctx, call.GetArgs())
	}
	var resp *pb.CallMethodsOnElementsResponse
	if err := s.withEnv(func(env *jni.Env) error {
		var runErr error
		resp, runErr = runCallsOnElements(ctx, envElementJNI{env: env}, arr, req, args)
		return runErr
	}); err != nil {
		if _, ok := status.FromError(err); ok {
			return nil, err
		}
		return nil, jnistatus.FromError(err)
	}
	return resp, nil
}

// checkCallsOnElementsRequest rejects a request whose shape is invalid,
// before any authorization or JNI work.
//
// Example: an empty calls list is InvalidArgument.
func checkCallsOnElementsRequest(req *pb.CallMethodsOnElementsRequest) error {
	switch {
	case len(req.GetCalls()) == 0:
		return status.Error(codes.InvalidArgument, "calls must not be empty")
	case req.GetStart() < 0:
		return status.Error(codes.InvalidArgument, "start must be non-negative")
	case req.GetLength() < 0:
		return status.Error(codes.InvalidArgument, "length must be non-negative")
	}
	for i, call := range req.GetCalls() {
		if _, known := pb.JType_name[int32(call.GetReturnType())]; !known {
			return status.Errorf(codes.InvalidArgument, "call %d: unknown return_type %d", i, call.GetReturnType())
		}
		isObject := call.GetReturnType() == pb.JType_OBJECT
		switch {
		case isObject && !call.GetStringText():
			return status.Errorf(codes.InvalidArgument, "call %d: OBJECT results need string_text", i)
		case !isObject && call.GetStringText():
			return status.Errorf(codes.InvalidArgument, "call %d: string_text needs return_type OBJECT", i)
		}
	}
	return nil
}

// callsOnElementsGrants lists the methods whose grants req's work needs on
// top of CallMethodsOnElements' own.
//
// Example: a request with a string_text call needs all three.
func callsOnElementsGrants(req *pb.CallMethodsOnElementsRequest) []string {
	methods := []string{
		pb.JNIService_GetObjectArrayElement_FullMethodName,
		pb.JNIService_CallMethod_FullMethodName,
	}
	for _, call := range req.GetCalls() {
		if call.GetStringText() {
			return append(methods, pb.JNIService_GetStringUTFChars_FullMethodName)
		}
	}
	return methods
}

// runCallsOnElements checks that arr is an Object[] covering the range,
// then fills the columns element by element. args holds each call's
// arguments. A rejected array or range is returned as an InvalidArgument
// status; a done ctx stops the loop with ctx's status. Every local
// reference it gets from j is deleted through j before the next element is
// read.
//
// Example: resp, err := runCallsOnElements(ctx, envElementJNI{env: env}, arr, req, args).
func runCallsOnElements(
	ctx context.Context,
	j elementJNI,
	arr *jni.Object,
	req *pb.CallMethodsOnElementsRequest,
	args [][]jni.Value,
) (*pb.CallMethodsOnElementsResponse, error) {
	cls, err := j.objectArrayClass()
	if err != nil {
		return nil, err
	}
	isArray := j.isInstanceOf(arr, cls)
	j.deleteLocal(cls)
	if !isArray {
		return nil, status.Error(codes.InvalidArgument, "array handle is not an Object[]")
	}
	if err := checkArrayRegionBounds(req.GetStart(), req.GetLength(), j.arrayLength(arr)); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%v", err)
	}

	calls := req.GetCalls()
	resp := &pb.CallMethodsOnElementsResponse{Columns: make([]*pb.ElementColumn, len(calls))}
	for c := range calls {
		resp.Columns[c] = &pb.ElementColumn{Cells: make([]*pb.ElementCell, req.GetLength())}
	}
	for offset := range req.GetLength() {
		if err := ctx.Err(); err != nil {
			return nil, status.FromContextError(err).Err()
		}
		elem, err := j.element(arr, req.GetStart()+offset)
		switch {
		case err != nil:
			for c := range calls {
				resp.Columns[c].Cells[offset] = elementCellError(err)
			}
		case elem == nil:
			resp.NullElements = append(resp.NullElements, offset)
			for c := range calls {
				resp.Columns[c].Cells[offset] = &pb.ElementCell{}
			}
		default:
			for c, call := range calls {
				resp.Columns[c].Cells[offset] = callOnElement(j, elem, call, args[c])
			}
			j.deleteLocal(elem)
		}
	}
	return resp, nil
}

// callOnElement runs one call on one element and returns its cell.
//
// Example: cell := callOnElement(j, elem, &pb.ElementCall{MethodId: m, ReturnType: pb.JType_INT}, nil).
func callOnElement(
	j elementJNI,
	elem *jni.Object,
	call *pb.ElementCall,
	args []jni.Value,
) *pb.ElementCell {
	mid := methodID(call.GetMethodId())
	if !call.GetStringText() {
		v, err := j.callPrimitive(elem, mid, call.GetReturnType(), args)
		if err != nil {
			return elementCellError(err)
		}
		return &pb.ElementCell{Result: &pb.ElementCell_Value{Value: v}}
	}
	str, err := j.callObject(elem, mid, args)
	switch {
	case err != nil:
		return elementCellError(err)
	case str == nil:
		return &pb.ElementCell{Result: &pb.ElementCell_Value{Value: &pb.JValue{Value: &pb.JValue_L{L: 0}}}}
	}
	text, err := j.stringText(str)
	j.deleteLocal(str)
	if err != nil {
		return elementCellError(err)
	}
	return &pb.ElementCell{Result: &pb.ElementCell_Text{Text: text}}
}

// elementCellError returns the cell for a failed JNI step, with the status
// CallMethod would return, Java exception details included.
//
// Example: elementCellError(&jni.JavaException{ClassName: "java.lang.IllegalStateException"}).
func elementCellError(err error) *pb.ElementCell {
	return &pb.ElementCell{Result: &pb.ElementCell_Error{Error: status.Convert(jnistatus.FromError(err)).Proto()}}
}
