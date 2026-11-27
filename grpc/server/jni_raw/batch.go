package jni_raw

import (
	"context"
	"fmt"

	"github.com/AndroidGoLab/jni-proxy/handlestore"
	handlepb "github.com/AndroidGoLab/jni-proxy/proto/handlestore"
	pb "github.com/AndroidGoLab/jni-proxy/proto/jni_raw"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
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
	Authorize(
		ctx context.Context,
		fullMethod string,
	) error
}

// batchService names the gRPC service whose handler runs an operation.
//
// Example: release_handle routes to batchServiceHandleStore.
type batchService int

const (
	// batchServiceJNI routes to the JNIService handlers of Server itself.
	//
	// Example: call_method.
	batchServiceJNI batchService = iota
	// batchServiceHandleStore routes to Server.HandleStoreService.
	//
	// Example: release_handle.
	batchServiceHandleStore
)

// batchRoute is everything Batch needs to run one kind of operation, all
// taken from the generated descriptors so no list is kept by hand.
//
// Example: the route of call_method has fullMethod
// "/jni_raw.JNIService/CallMethod" and handler
// _JNIService_CallMethod_Handler.
type batchRoute struct {
	// fullMethod is the standalone call's name, checked by Authorizer.
	fullMethod string
	// service selects the server the handler is called on.
	service batchService
	// handler is the generated unary handler of the standalone call.
	handler grpc.MethodHandler
	// resultField is the BatchResult field holding the response.
	resultField protoreflect.FieldDescriptor
}

// batchRoutes maps each BatchOperation oneof field number to its route.
//
// Example: batchRoutes[opField.Number()].fullMethod.
var batchRoutes = mustBatchRoutes()

// batchOperationOneof is BatchOperation's op oneof.
//
// Example: op.ProtoReflect().WhichOneof(batchOperationOneof).
var batchOperationOneof = (&pb.BatchOperation{}).ProtoReflect().Descriptor().Oneofs().ByName("op")

// mustBatchRoutes builds batchRoutes and panics on a proto that breaks the
// Batch contract, a build defect no caller could handle.
//
// Example: var batchRoutes = mustBatchRoutes().
func mustBatchRoutes() map[protoreflect.FieldNumber]batchRoute {
	routes, err := buildBatchRoutes()
	if err != nil {
		panic(fmt.Sprintf("jni_raw: %v", err))
	}
	return routes
}

// batchMethod is a unary method an operation can name, found by its
// request type, plus whether a BatchOperation field already maps to it.
//
// Example: methods[CallMethodRequest] holds CallMethod's route.
type batchMethod struct {
	// route is the method's route, without its result field yet.
	route batchRoute
	// desc is the method's descriptor.
	desc protoreflect.MethodDescriptor
	// mapped is set once a BatchOperation field maps to the method.
	mapped bool
}

// batchServiceSource pairs a service's file descriptor with its generated
// grpc.ServiceDesc and the server that runs its handlers.
//
// Example: {pb.File_proto_jni_raw_jni_raw_proto, &pb.JNIService_ServiceDesc, batchServiceJNI}.
type batchServiceSource struct {
	// file holds the service's proto descriptor.
	file protoreflect.FileDescriptor
	// desc is the generated service description with the handlers.
	desc *grpc.ServiceDesc
	// service selects the server the handlers run on.
	service batchService
}

// buildBatchRoutes pairs every BatchOperation field with the one unary
// method of JNIService or HandleStoreService taking that field's message,
// and with the BatchResult field of the same name holding that method's
// response. It fails unless every unary method except Batch is covered
// exactly once and every field maps to exactly one method.
//
// Example: routes, err := buildBatchRoutes().
func buildBatchRoutes() (map[protoreflect.FieldNumber]batchRoute, error) {
	methods := map[protoreflect.FullName]*batchMethod{}
	for _, src := range []batchServiceSource{
		{pb.File_proto_jni_raw_jni_raw_proto, &pb.JNIService_ServiceDesc, batchServiceJNI},
		{handlepb.File_proto_handlestore_handlestore_proto, &handlepb.HandleStoreService_ServiceDesc, batchServiceHandleStore},
	} {
		if err := indexUnaryMethods(methods, src); err != nil {
			return nil, err
		}
	}
	routes, err := mapBatchFields(methods)
	if err != nil {
		return nil, err
	}
	for _, m := range methods {
		if !m.mapped {
			return nil, fmt.Errorf("%s has no batch operation", m.desc.FullName())
		}
	}
	return routes, nil
}

// indexUnaryMethods adds src's unary methods, except Batch, to methods,
// keyed by request type, with their generated handlers.
//
// Example: indexUnaryMethods(methods, jniServiceSource).
func indexUnaryMethods(
	methods map[protoreflect.FullName]*batchMethod,
	src batchServiceSource,
) error {
	handlers := make(map[string]grpc.MethodHandler, len(src.desc.Methods))
	for _, m := range src.desc.Methods {
		handlers[m.MethodName] = m.Handler
	}
	sd := src.file.Services().ByName(protoreflect.FullName(src.desc.ServiceName).Name())
	if sd == nil {
		return fmt.Errorf("service %s has no descriptor", src.desc.ServiceName)
	}
	for i := range sd.Methods().Len() {
		md := sd.Methods().Get(i)
		fullMethod := "/" + src.desc.ServiceName + "/" + string(md.Name())
		if md.IsStreamingClient() || md.IsStreamingServer() || fullMethod == pb.JNIService_Batch_FullMethodName {
			continue
		}
		handler, ok := handlers[string(md.Name())]
		if !ok {
			return fmt.Errorf("%s has no generated handler", md.FullName())
		}
		if _, dup := methods[md.Input().FullName()]; dup {
			return fmt.Errorf("%s shares its request type with another method", md.FullName())
		}
		methods[md.Input().FullName()] = &batchMethod{
			route: batchRoute{
				fullMethod: fullMethod,
				service:    src.service,
				handler:    handler,
			},
			desc: md,
		}
	}
	return nil
}

// mapBatchFields maps each BatchOperation field to the method taking its
// message and to the BatchResult field of the same name, marking each
// method it uses as mapped.
//
// Example: routes, err := mapBatchFields(methods).
func mapBatchFields(
	methods map[protoreflect.FullName]*batchMethod,
) (map[protoreflect.FieldNumber]batchRoute, error) {
	resultFields := (&pb.BatchResult{}).ProtoReflect().Descriptor().Fields()
	opFields := batchOperationOneof.Fields()
	routes := make(map[protoreflect.FieldNumber]batchRoute, opFields.Len())
	for i := range opFields.Len() {
		f := opFields.Get(i)
		m, ok := methods[f.Message().FullName()]
		if !ok {
			return nil, fmt.Errorf("operation %s takes %s, which no unary method takes", f.Name(), f.Message().FullName())
		}
		if m.mapped {
			return nil, fmt.Errorf("operation %s repeats %s", f.Name(), m.desc.FullName())
		}
		rf := resultFields.ByName(f.Name())
		if rf == nil || rf.Message() == nil || rf.Message().FullName() != m.desc.Output().FullName() {
			return nil, fmt.Errorf("result %s must hold %s", f.Name(), m.desc.Output().FullName())
		}
		m.mapped = true
		route := m.route
		route.resultField = rf
		routes[f.Number()] = route
	}
	return routes, nil
}

// Batch runs req's operations in order, each exactly as its standalone
// unary call after the interceptors: authorized under that method's own
// name, then run by the same generated handler in its own call scope
// (handlestore.RunCallScope), so a failed or denied operation leaves no
// handles behind. Each distinct operation method is authorized once per
// batch and the decision applies to all its operations, so a grant change
// made mid-batch takes effect from the next call. Grants an operation
// checks itself, such as CallMethodsOnElements' inner grants, are checked
// on every such operation, not memoized. Every operation gets a
// result, and a failure does not stop later ones. Once ctx is done, Batch
// stops and returns ctx's status.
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
	decisions := make(map[protoreflect.FieldNumber]error, len(batchRoutes))
	for _, op := range ops {
		if err := ctx.Err(); err != nil {
			return nil, status.FromContextError(err).Err()
		}
		results = append(results, s.runBatchOperation(ctx, decisions, op))
	}
	return &pb.BatchResponse{Results: results}, nil
}

// runBatchOperation authorizes and runs one operation and returns its
// result: the response in the field of the same name, or the error's
// status with its details intact. decisions holds this batch's
// authorization outcome per route; a route's first operation fills it.
//
// Example: s.runBatchOperation(ctx, decisions, &pb.BatchOperation{Op: &pb.BatchOperation_CallMethod{...}}).
//
// TODO(batch-per-op-cost): the per-op path below is too slow for jnictl's
// target of a default run in at most 17 s on a 2,390-UID device; that
// target is waived for now by the user. Measured on a Pixel 8 Pro over
// loopback (acceptance accept/6.0): 15.8–17.5 s per run in total, of which
// getBatteryUsageStats is a fixed 13.7 s; the per-UID getters stage costs
// about 61 µs per Batch op (aggregate; 2,390-op CallMethod batches
// 106–139 µs/op, 9,560-op batches 40–42 µs/op). Profile split of that
// per-op cost: Go allocation and scheduling 34%, kernel 19%, reflection
// 16%, protobuf 15%, ART/JNI 5%, SQLite (ACL) 2.5%, locks under 1%.
// Selected fixes, not yet
// implemented: a process-wide ACL grant cache invalidated by watching
// acl.db; Batch handing each op's request to its handler directly instead
// of the protoreflect copy in batchCall.decode; and cutting the per-op
// allocations (call scope, response wrapping).
func (s *Server) runBatchOperation(
	ctx context.Context,
	decisions map[protoreflect.FieldNumber]error,
	op *pb.BatchOperation,
) *pb.BatchResult {
	field := op.ProtoReflect().WhichOneof(batchOperationOneof)
	if field == nil {
		return batchError(status.Error(codes.InvalidArgument, "batch operation has no request set"))
	}
	route := batchRoutes[field.Number()]
	authErr, decided := decisions[field.Number()]
	if !decided {
		authErr = s.Authorizer.Authorize(ctx, route.fullMethod)
		decisions[field.Number()] = authErr
	}
	if authErr != nil {
		return batchError(authErr)
	}
	var srv any
	switch route.service {
	case batchServiceJNI:
		srv = s
	case batchServiceHandleStore:
		if s.HandleStoreService == nil {
			return batchError(status.Error(codes.FailedPrecondition, "handle store service is not available"))
		}
		srv = s.HandleStoreService
	default:
		return batchError(status.Errorf(codes.Internal, "batch route has unknown service %d", route.service))
	}
	call := batchCall{
		srv:     srv,
		handler: route.handler,
		request: op.ProtoReflect().Get(field).Message(),
	}
	resp, err := handlestore.RunCallScope(ctx, s.VM, s.Handles, nil, call.run)
	if err != nil {
		return batchError(err)
	}
	msg, ok := resp.(proto.Message)
	if !ok {
		return batchError(status.Errorf(codes.Internal, "%s returned %T", route.fullMethod, resp))
	}
	result := &pb.BatchResult{}
	result.ProtoReflect().Set(route.resultField, protoreflect.ValueOfMessage(msg.ProtoReflect()))
	return result
}

// batchCall is one operation ready to run through its generated handler.
//
// Example: batchCall{srv: s, handler: route.handler, request: req}.run(ctx, nil).
type batchCall struct {
	// srv is the server the handler is called on.
	srv any
	// handler is the generated unary handler of the standalone call.
	handler grpc.MethodHandler
	// request is the operation's request message.
	request protoreflect.Message
}

// run is the grpc.UnaryHandler RunCallScope calls: it invokes the
// generated handler, without interceptors, decoding into the handler's
// fresh request by a shallow copy of the operation's request.
//
// Example: handlestore.RunCallScope(ctx, s.VM, s.Handles, nil, call.run).
func (c batchCall) run(
	ctx context.Context,
	_ any,
) (any, error) {
	return c.handler(c.srv, ctx, c.decode, nil)
}

// decode copies the operation's request into in field by field, sharing
// nested values instead of deep-copying them.
//
// Example: the generated handler calls dec(in) before the server method.
func (c batchCall) decode(in any) error {
	dst, ok := in.(proto.Message)
	if !ok || dst.ProtoReflect().Descriptor() != c.request.Descriptor() {
		return status.Errorf(codes.Internal, "batch decode into %T", in)
	}
	m := dst.ProtoReflect()
	c.request.Range(
		// copyField sets one populated field on the handler's request.
		//
		// Example: called once per set field of the operation's request.
		func(
			fd protoreflect.FieldDescriptor,
			v protoreflect.Value,
		) bool {
			m.Set(fd, v)
			return true
		},
	)
	return nil
}

// batchError wraps err's gRPC status as an operation's result.
//
// Example: batchError(status.Error(codes.PermissionDenied, "denied")).
func batchError(err error) *pb.BatchResult {
	return &pb.BatchResult{Result: &pb.BatchResult_Error{Error: status.Convert(err).Proto()}}
}
