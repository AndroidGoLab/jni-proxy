package jni_raw

import (
	"context"

	"github.com/AndroidGoLab/jni-proxy/handlestore"
	handlepb "github.com/AndroidGoLab/jni-proxy/proto/handlestore"
	pb "github.com/AndroidGoLab/jni-proxy/proto/jni_raw"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Authorizer checks whether the caller may invoke fullMethod; Batch asks it
// about every operation. grpc/server.ACLAuth implements it; it is declared
// here so jni_raw does not depend on every generated server.
//
// Example: server.ACLAuth{Store: aclStore}.
type Authorizer interface {
	// Authorize returns nil when the caller of ctx may call fullMethod,
	// else the status to return (PermissionDenied for a missing grant).
	//
	// Example: auth.Authorize(ctx, pb.JNIService_CallMethod_FullMethodName).
	Authorize(ctx context.Context, fullMethod string) error
}

// Batch runs req's operations in order, each exactly as its standalone
// unary call after the interceptors: authorized by Authorizer under that
// method's own name, then run by the same handler in its own call scope
// (handlestore.RunCallScope), so a failed or denied operation leaves no
// handles behind. Every operation gets a result, and a failure does not
// stop later ones. Once ctx is done, Batch stops and returns ctx's status.
//
// Example: Batch([get_string_utf_chars{string_handle: h}, release_handle{handle: h}]).
func (s *Server) Batch(
	ctx context.Context,
	req *pb.BatchRequest,
) (*pb.BatchResponse, error) {
	ops := req.GetOperations()
	if len(ops) == 0 {
		return nil, status.Error(codes.InvalidArgument, "batch has no operations")
	}
	if s.Authorizer == nil {
		return nil, status.Error(codes.FailedPrecondition, "batch authorizer is not available")
	}
	if s.VM == nil || s.Handles == nil {
		return nil, status.Error(codes.FailedPrecondition, "JNI VM or handle store is not available")
	}
	results := make([]*pb.BatchResult, 0, len(ops))
	for _, op := range ops {
		if err := ctx.Err(); err != nil {
			return nil, status.FromContextError(err).Err()
		}
		results = append(results, s.runBatchOperation(ctx, op))
	}
	return &pb.BatchResponse{Results: results}, nil
}

// runBatchOperation authorizes and runs one operation, turning any error
// into the operation's error result with its status details intact.
//
// Example: s.runBatchOperation(ctx, &pb.BatchOperation{Op: &pb.BatchOperation_CallMethod{...}}).
func (s *Server) runBatchOperation(
	ctx context.Context,
	op *pb.BatchOperation,
) *pb.BatchResult {
	fullMethod, err := batchOperationMethod(op)
	if err == nil {
		err = s.Authorizer.Authorize(ctx, fullMethod)
	}
	if err != nil {
		return batchError(err)
	}
	resp, err := handlestore.RunCallScope(ctx, s.VM, s.Handles, op, s.dispatchBatchOperation)
	if err != nil {
		return batchError(err)
	}
	return resp.(*pb.BatchResult)
}

// batchError wraps err's gRPC status as an operation's result.
//
// Example: batchError(status.Error(codes.PermissionDenied, "denied")).
func batchError(err error) *pb.BatchResult {
	return &pb.BatchResult{Result: &pb.BatchResult_Error{Error: status.Convert(err).Proto()}}
}

// batchOperationMethod returns the full gRPC method name of op's
// standalone call, which its grant is checked against.
//
// Example: batchOperationMethod(callMethodOp) == "/jni_raw.JNIService/CallMethod".
func batchOperationMethod(op *pb.BatchOperation) (string, error) {
	switch op.GetOp().(type) {
	case *pb.BatchOperation_ReleaseHandle:
		return handlepb.HandleStoreService_ReleaseHandle_FullMethodName, nil
	case *pb.BatchOperation_GetVersion:
		return pb.JNIService_GetVersion_FullMethodName, nil
	case *pb.BatchOperation_FindClass:
		return pb.JNIService_FindClass_FullMethodName, nil
	case *pb.BatchOperation_GetSuperclass:
		return pb.JNIService_GetSuperclass_FullMethodName, nil
	case *pb.BatchOperation_IsAssignableFrom:
		return pb.JNIService_IsAssignableFrom_FullMethodName, nil
	case *pb.BatchOperation_AllocObject:
		return pb.JNIService_AllocObject_FullMethodName, nil
	case *pb.BatchOperation_NewObject:
		return pb.JNIService_NewObject_FullMethodName, nil
	case *pb.BatchOperation_GetObjectClass:
		return pb.JNIService_GetObjectClass_FullMethodName, nil
	case *pb.BatchOperation_IsInstanceOf:
		return pb.JNIService_IsInstanceOf_FullMethodName, nil
	case *pb.BatchOperation_IsSameObject:
		return pb.JNIService_IsSameObject_FullMethodName, nil
	case *pb.BatchOperation_GetObjectRefType:
		return pb.JNIService_GetObjectRefType_FullMethodName, nil
	case *pb.BatchOperation_GetMethodId:
		return pb.JNIService_GetMethodID_FullMethodName, nil
	case *pb.BatchOperation_GetStaticMethodId:
		return pb.JNIService_GetStaticMethodID_FullMethodName, nil
	case *pb.BatchOperation_GetFieldId:
		return pb.JNIService_GetFieldID_FullMethodName, nil
	case *pb.BatchOperation_GetStaticFieldId:
		return pb.JNIService_GetStaticFieldID_FullMethodName, nil
	case *pb.BatchOperation_CallMethod:
		return pb.JNIService_CallMethod_FullMethodName, nil
	case *pb.BatchOperation_CallStaticMethod:
		return pb.JNIService_CallStaticMethod_FullMethodName, nil
	case *pb.BatchOperation_CallNonvirtualMethod:
		return pb.JNIService_CallNonvirtualMethod_FullMethodName, nil
	case *pb.BatchOperation_GetField:
		return pb.JNIService_GetField_FullMethodName, nil
	case *pb.BatchOperation_SetField:
		return pb.JNIService_SetField_FullMethodName, nil
	case *pb.BatchOperation_GetStaticField:
		return pb.JNIService_GetStaticField_FullMethodName, nil
	case *pb.BatchOperation_SetStaticField:
		return pb.JNIService_SetStaticField_FullMethodName, nil
	case *pb.BatchOperation_NewStringUtf:
		return pb.JNIService_NewStringUTF_FullMethodName, nil
	case *pb.BatchOperation_GetStringUtfChars:
		return pb.JNIService_GetStringUTFChars_FullMethodName, nil
	case *pb.BatchOperation_GetStringLength:
		return pb.JNIService_GetStringLength_FullMethodName, nil
	case *pb.BatchOperation_NewPrimitiveArray:
		return pb.JNIService_NewPrimitiveArray_FullMethodName, nil
	case *pb.BatchOperation_NewObjectArray:
		return pb.JNIService_NewObjectArray_FullMethodName, nil
	case *pb.BatchOperation_GetArrayLength:
		return pb.JNIService_GetArrayLength_FullMethodName, nil
	case *pb.BatchOperation_GetObjectArrayElement:
		return pb.JNIService_GetObjectArrayElement_FullMethodName, nil
	case *pb.BatchOperation_SetObjectArrayElement:
		return pb.JNIService_SetObjectArrayElement_FullMethodName, nil
	case *pb.BatchOperation_GetArrayRegion:
		return pb.JNIService_GetArrayRegion_FullMethodName, nil
	case *pb.BatchOperation_SetArrayRegion:
		return pb.JNIService_SetArrayRegion_FullMethodName, nil
	case *pb.BatchOperation_GetByteArrayData:
		return pb.JNIService_GetByteArrayData_FullMethodName, nil
	case *pb.BatchOperation_NewGlobalRef:
		return pb.JNIService_NewGlobalRef_FullMethodName, nil
	case *pb.BatchOperation_DeleteGlobalRef:
		return pb.JNIService_DeleteGlobalRef_FullMethodName, nil
	case *pb.BatchOperation_NewLocalRef:
		return pb.JNIService_NewLocalRef_FullMethodName, nil
	case *pb.BatchOperation_DeleteLocalRef:
		return pb.JNIService_DeleteLocalRef_FullMethodName, nil
	case *pb.BatchOperation_NewWeakGlobalRef:
		return pb.JNIService_NewWeakGlobalRef_FullMethodName, nil
	case *pb.BatchOperation_DeleteWeakGlobalRef:
		return pb.JNIService_DeleteWeakGlobalRef_FullMethodName, nil
	case *pb.BatchOperation_ExceptionCheck:
		return pb.JNIService_ExceptionCheck_FullMethodName, nil
	case *pb.BatchOperation_ExceptionClear:
		return pb.JNIService_ExceptionClear_FullMethodName, nil
	case *pb.BatchOperation_ExceptionDescribe:
		return pb.JNIService_ExceptionDescribe_FullMethodName, nil
	case *pb.BatchOperation_ExceptionOccurred:
		return pb.JNIService_ExceptionOccurred_FullMethodName, nil
	case *pb.BatchOperation_Throw:
		return pb.JNIService_Throw_FullMethodName, nil
	case *pb.BatchOperation_ThrowNew:
		return pb.JNIService_ThrowNew_FullMethodName, nil
	case *pb.BatchOperation_MonitorEnter:
		return pb.JNIService_MonitorEnter_FullMethodName, nil
	case *pb.BatchOperation_MonitorExit:
		return pb.JNIService_MonitorExit_FullMethodName, nil
	case *pb.BatchOperation_PushLocalFrame:
		return pb.JNIService_PushLocalFrame_FullMethodName, nil
	case *pb.BatchOperation_PopLocalFrame:
		return pb.JNIService_PopLocalFrame_FullMethodName, nil
	case *pb.BatchOperation_EnsureLocalCapacity:
		return pb.JNIService_EnsureLocalCapacity_FullMethodName, nil
	case *pb.BatchOperation_FromReflectedMethod:
		return pb.JNIService_FromReflectedMethod_FullMethodName, nil
	case *pb.BatchOperation_FromReflectedField:
		return pb.JNIService_FromReflectedField_FullMethodName, nil
	case *pb.BatchOperation_ToReflectedMethod:
		return pb.JNIService_ToReflectedMethod_FullMethodName, nil
	case *pb.BatchOperation_ToReflectedField:
		return pb.JNIService_ToReflectedField_FullMethodName, nil
	case *pb.BatchOperation_GetAppContext:
		return pb.JNIService_GetAppContext_FullMethodName, nil
	default:
		return "", status.Errorf(codes.InvalidArgument, "unknown batch operation %T", op.GetOp())
	}
}

// dispatchBatchOperation is the grpc.UnaryHandler RunCallScope runs for one
// operation: it calls the operation's standalone handler and wraps the
// response in the result field of the same name.
//
// Example: handlestore.RunCallScope(ctx, s.VM, s.Handles, op, s.dispatchBatchOperation).
func (s *Server) dispatchBatchOperation(
	ctx context.Context,
	req any,
) (any, error) {
	op, ok := req.(*pb.BatchOperation)
	if !ok {
		return nil, status.Errorf(codes.Internal, "batch dispatch got %T", req)
	}
	switch o := op.GetOp().(type) {
	case *pb.BatchOperation_ReleaseHandle:
		if s.HandleStoreService == nil {
			return nil, status.Error(codes.FailedPrecondition, "handle store service is not available")
		}
		resp, err := s.HandleStoreService.ReleaseHandle(ctx, o.ReleaseHandle)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_ReleaseHandle{ReleaseHandle: resp}}, nil
	case *pb.BatchOperation_GetVersion:
		resp, err := s.GetVersion(ctx, o.GetVersion)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_GetVersion{GetVersion: resp}}, nil
	case *pb.BatchOperation_FindClass:
		resp, err := s.FindClass(ctx, o.FindClass)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_FindClass{FindClass: resp}}, nil
	case *pb.BatchOperation_GetSuperclass:
		resp, err := s.GetSuperclass(ctx, o.GetSuperclass)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_GetSuperclass{GetSuperclass: resp}}, nil
	case *pb.BatchOperation_IsAssignableFrom:
		resp, err := s.IsAssignableFrom(ctx, o.IsAssignableFrom)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_IsAssignableFrom{IsAssignableFrom: resp}}, nil
	case *pb.BatchOperation_AllocObject:
		resp, err := s.AllocObject(ctx, o.AllocObject)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_AllocObject{AllocObject: resp}}, nil
	case *pb.BatchOperation_NewObject:
		resp, err := s.NewObject(ctx, o.NewObject)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_NewObject{NewObject: resp}}, nil
	case *pb.BatchOperation_GetObjectClass:
		resp, err := s.GetObjectClass(ctx, o.GetObjectClass)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_GetObjectClass{GetObjectClass: resp}}, nil
	case *pb.BatchOperation_IsInstanceOf:
		resp, err := s.IsInstanceOf(ctx, o.IsInstanceOf)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_IsInstanceOf{IsInstanceOf: resp}}, nil
	case *pb.BatchOperation_IsSameObject:
		resp, err := s.IsSameObject(ctx, o.IsSameObject)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_IsSameObject{IsSameObject: resp}}, nil
	case *pb.BatchOperation_GetObjectRefType:
		resp, err := s.GetObjectRefType(ctx, o.GetObjectRefType)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_GetObjectRefType{GetObjectRefType: resp}}, nil
	case *pb.BatchOperation_GetMethodId:
		resp, err := s.GetMethodID(ctx, o.GetMethodId)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_GetMethodId{GetMethodId: resp}}, nil
	case *pb.BatchOperation_GetStaticMethodId:
		resp, err := s.GetStaticMethodID(ctx, o.GetStaticMethodId)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_GetStaticMethodId{GetStaticMethodId: resp}}, nil
	case *pb.BatchOperation_GetFieldId:
		resp, err := s.GetFieldID(ctx, o.GetFieldId)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_GetFieldId{GetFieldId: resp}}, nil
	case *pb.BatchOperation_GetStaticFieldId:
		resp, err := s.GetStaticFieldID(ctx, o.GetStaticFieldId)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_GetStaticFieldId{GetStaticFieldId: resp}}, nil
	case *pb.BatchOperation_CallMethod:
		resp, err := s.CallMethod(ctx, o.CallMethod)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_CallMethod{CallMethod: resp}}, nil
	case *pb.BatchOperation_CallStaticMethod:
		resp, err := s.CallStaticMethod(ctx, o.CallStaticMethod)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_CallStaticMethod{CallStaticMethod: resp}}, nil
	case *pb.BatchOperation_CallNonvirtualMethod:
		resp, err := s.CallNonvirtualMethod(ctx, o.CallNonvirtualMethod)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_CallNonvirtualMethod{CallNonvirtualMethod: resp}}, nil
	case *pb.BatchOperation_GetField:
		resp, err := s.GetField(ctx, o.GetField)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_GetField{GetField: resp}}, nil
	case *pb.BatchOperation_SetField:
		resp, err := s.SetField(ctx, o.SetField)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_SetField{SetField: resp}}, nil
	case *pb.BatchOperation_GetStaticField:
		resp, err := s.GetStaticField(ctx, o.GetStaticField)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_GetStaticField{GetStaticField: resp}}, nil
	case *pb.BatchOperation_SetStaticField:
		resp, err := s.SetStaticField(ctx, o.SetStaticField)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_SetStaticField{SetStaticField: resp}}, nil
	case *pb.BatchOperation_NewStringUtf:
		resp, err := s.NewStringUTF(ctx, o.NewStringUtf)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_NewStringUtf{NewStringUtf: resp}}, nil
	case *pb.BatchOperation_GetStringUtfChars:
		resp, err := s.GetStringUTFChars(ctx, o.GetStringUtfChars)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_GetStringUtfChars{GetStringUtfChars: resp}}, nil
	case *pb.BatchOperation_GetStringLength:
		resp, err := s.GetStringLength(ctx, o.GetStringLength)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_GetStringLength{GetStringLength: resp}}, nil
	case *pb.BatchOperation_NewPrimitiveArray:
		resp, err := s.NewPrimitiveArray(ctx, o.NewPrimitiveArray)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_NewPrimitiveArray{NewPrimitiveArray: resp}}, nil
	case *pb.BatchOperation_NewObjectArray:
		resp, err := s.NewObjectArray(ctx, o.NewObjectArray)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_NewObjectArray{NewObjectArray: resp}}, nil
	case *pb.BatchOperation_GetArrayLength:
		resp, err := s.GetArrayLength(ctx, o.GetArrayLength)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_GetArrayLength{GetArrayLength: resp}}, nil
	case *pb.BatchOperation_GetObjectArrayElement:
		resp, err := s.GetObjectArrayElement(ctx, o.GetObjectArrayElement)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_GetObjectArrayElement{GetObjectArrayElement: resp}}, nil
	case *pb.BatchOperation_SetObjectArrayElement:
		resp, err := s.SetObjectArrayElement(ctx, o.SetObjectArrayElement)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_SetObjectArrayElement{SetObjectArrayElement: resp}}, nil
	case *pb.BatchOperation_GetArrayRegion:
		resp, err := s.GetArrayRegion(ctx, o.GetArrayRegion)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_GetArrayRegion{GetArrayRegion: resp}}, nil
	case *pb.BatchOperation_SetArrayRegion:
		resp, err := s.SetArrayRegion(ctx, o.SetArrayRegion)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_SetArrayRegion{SetArrayRegion: resp}}, nil
	case *pb.BatchOperation_GetByteArrayData:
		resp, err := s.GetByteArrayData(ctx, o.GetByteArrayData)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_GetByteArrayData{GetByteArrayData: resp}}, nil
	case *pb.BatchOperation_NewGlobalRef:
		resp, err := s.NewGlobalRef(ctx, o.NewGlobalRef)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_NewGlobalRef{NewGlobalRef: resp}}, nil
	case *pb.BatchOperation_DeleteGlobalRef:
		resp, err := s.DeleteGlobalRef(ctx, o.DeleteGlobalRef)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_DeleteGlobalRef{DeleteGlobalRef: resp}}, nil
	case *pb.BatchOperation_NewLocalRef:
		resp, err := s.NewLocalRef(ctx, o.NewLocalRef)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_NewLocalRef{NewLocalRef: resp}}, nil
	case *pb.BatchOperation_DeleteLocalRef:
		resp, err := s.DeleteLocalRef(ctx, o.DeleteLocalRef)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_DeleteLocalRef{DeleteLocalRef: resp}}, nil
	case *pb.BatchOperation_NewWeakGlobalRef:
		resp, err := s.NewWeakGlobalRef(ctx, o.NewWeakGlobalRef)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_NewWeakGlobalRef{NewWeakGlobalRef: resp}}, nil
	case *pb.BatchOperation_DeleteWeakGlobalRef:
		resp, err := s.DeleteWeakGlobalRef(ctx, o.DeleteWeakGlobalRef)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_DeleteWeakGlobalRef{DeleteWeakGlobalRef: resp}}, nil
	case *pb.BatchOperation_ExceptionCheck:
		resp, err := s.ExceptionCheck(ctx, o.ExceptionCheck)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_ExceptionCheck{ExceptionCheck: resp}}, nil
	case *pb.BatchOperation_ExceptionClear:
		resp, err := s.ExceptionClear(ctx, o.ExceptionClear)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_ExceptionClear{ExceptionClear: resp}}, nil
	case *pb.BatchOperation_ExceptionDescribe:
		resp, err := s.ExceptionDescribe(ctx, o.ExceptionDescribe)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_ExceptionDescribe{ExceptionDescribe: resp}}, nil
	case *pb.BatchOperation_ExceptionOccurred:
		resp, err := s.ExceptionOccurred(ctx, o.ExceptionOccurred)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_ExceptionOccurred{ExceptionOccurred: resp}}, nil
	case *pb.BatchOperation_Throw:
		resp, err := s.Throw(ctx, o.Throw)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_Throw{Throw: resp}}, nil
	case *pb.BatchOperation_ThrowNew:
		resp, err := s.ThrowNew(ctx, o.ThrowNew)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_ThrowNew{ThrowNew: resp}}, nil
	case *pb.BatchOperation_MonitorEnter:
		resp, err := s.MonitorEnter(ctx, o.MonitorEnter)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_MonitorEnter{MonitorEnter: resp}}, nil
	case *pb.BatchOperation_MonitorExit:
		resp, err := s.MonitorExit(ctx, o.MonitorExit)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_MonitorExit{MonitorExit: resp}}, nil
	case *pb.BatchOperation_PushLocalFrame:
		resp, err := s.PushLocalFrame(ctx, o.PushLocalFrame)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_PushLocalFrame{PushLocalFrame: resp}}, nil
	case *pb.BatchOperation_PopLocalFrame:
		resp, err := s.PopLocalFrame(ctx, o.PopLocalFrame)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_PopLocalFrame{PopLocalFrame: resp}}, nil
	case *pb.BatchOperation_EnsureLocalCapacity:
		resp, err := s.EnsureLocalCapacity(ctx, o.EnsureLocalCapacity)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_EnsureLocalCapacity{EnsureLocalCapacity: resp}}, nil
	case *pb.BatchOperation_FromReflectedMethod:
		resp, err := s.FromReflectedMethod(ctx, o.FromReflectedMethod)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_FromReflectedMethod{FromReflectedMethod: resp}}, nil
	case *pb.BatchOperation_FromReflectedField:
		resp, err := s.FromReflectedField(ctx, o.FromReflectedField)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_FromReflectedField{FromReflectedField: resp}}, nil
	case *pb.BatchOperation_ToReflectedMethod:
		resp, err := s.ToReflectedMethod(ctx, o.ToReflectedMethod)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_ToReflectedMethod{ToReflectedMethod: resp}}, nil
	case *pb.BatchOperation_ToReflectedField:
		resp, err := s.ToReflectedField(ctx, o.ToReflectedField)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_ToReflectedField{ToReflectedField: resp}}, nil
	case *pb.BatchOperation_GetAppContext:
		resp, err := s.GetAppContext(ctx, o.GetAppContext)
		if err != nil {
			return nil, err
		}
		return &pb.BatchResult{Result: &pb.BatchResult_GetAppContext{GetAppContext: resp}}, nil
	default:
		return nil, status.Errorf(codes.Internal, "batch dispatch: unhandled operation %T", op.GetOp())
	}
}
