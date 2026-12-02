package jni_raw

import (
	"context"
	"fmt"
	"net"
	"testing"

	"github.com/AndroidGoLab/jni"
	"github.com/AndroidGoLab/jni-proxy/grpc/serverauth"
	"github.com/AndroidGoLab/jni-proxy/handlestore"
	"github.com/AndroidGoLab/jni-proxy/javaexception"
	"github.com/AndroidGoLab/jni-proxy/jnistatus"
	handlepb "github.com/AndroidGoLab/jni-proxy/proto/handlestore"
	pb "github.com/AndroidGoLab/jni-proxy/proto/jni_raw"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
)

// directRunner runs fn without a JVM.
type directRunner struct{}

// Do calls fn with a nil env.
func (directRunner) Do(fn func(env *jni.Env) error) error {
	return fn(nil)
}

// denyingAuthorizer grants every method except those in denied.
type denyingAuthorizer struct {
	denied map[string]bool
}

// Authorize returns PermissionDenied for a denied method.
func (a denyingAuthorizer) Authorize(_ context.Context, fullMethod string) error {
	if a.denied[fullMethod] {
		return status.Errorf(codes.PermissionDenied, "not authorized for %s", fullMethod)
	}
	return nil
}

// recordingHandleStoreService records ReleaseHandle calls and their call
// scopes, failing or cancelling on chosen handles.
type recordingHandleStoreService struct {
	handlepb.UnimplementedHandleStoreServiceServer
	calls    []int64
	scopes   []*handlestore.Scope
	errs     map[int64]error
	cancelOn int64
	cancel   context.CancelFunc
}

// ReleaseHandle records the call, then fails or cancels as configured.
func (f *recordingHandleStoreService) ReleaseHandle(
	ctx context.Context,
	req *handlepb.ReleaseHandleRequest,
) (*handlepb.ReleaseHandleResponse, error) {
	f.calls = append(f.calls, req.GetHandle())
	f.scopes = append(f.scopes, handlestore.ScopeFrom(ctx))
	if req.GetHandle() == f.cancelOn && f.cancel != nil {
		f.cancel()
	}
	if err := f.errs[req.GetHandle()]; err != nil {
		return nil, err
	}
	return &handlepb.ReleaseHandleResponse{}, nil
}

// newBatchServer returns a Server with fakes and a context carrying a
// connection scope, as the interceptors provide.
func newBatchServer(
	auth serverauth.Authorizer,
	release *recordingHandleStoreService,
) (*Server, context.Context) {
	handles := handlestore.New()
	s := &Server{
		VM:                 directRunner{},
		Handles:            handles,
		Authorizer:         auth,
		HandleStoreService: release,
	}
	return s, handlestore.WithScope(context.Background(), handles.NewScope(nil))
}

// releaseOp returns a ReleaseHandle batch operation for handle.
func releaseOp(handle int64) *pb.BatchOperation {
	return &pb.BatchOperation{Op: &pb.BatchOperation_ReleaseHandle{
		ReleaseHandle: &handlepb.ReleaseHandleRequest{Handle: handle},
	}}
}

func TestBatchDeniedOperationGetsPermissionDeniedAndSkipsHandler(t *testing.T) {
	release := &recordingHandleStoreService{}
	s, ctx := newBatchServer(denyingAuthorizer{denied: map[string]bool{
		handlepb.HandleStoreService_ReleaseHandle_FullMethodName: true,
	}}, release)

	resp, err := s.Batch(ctx, &pb.BatchRequest{Operations: []*pb.BatchOperation{
		{Op: &pb.BatchOperation_DeleteGlobalRef{DeleteGlobalRef: &pb.DeleteGlobalRefRequest{}}},
		releaseOp(7),
	}})

	require.NoError(t, err)
	require.Len(t, resp.GetResults(), 2)
	assert.NotNil(t, resp.GetResults()[0].GetDeleteGlobalRef())
	assert.Equal(t, int32(codes.PermissionDenied), resp.GetResults()[1].GetError().GetCode())
	assert.Empty(t, release.calls)
}

func TestBatchJavaExceptionKeepsDetailAndRunsLaterOperations(t *testing.T) {
	release := &recordingHandleStoreService{errs: map[int64]error{
		1: jnistatus.FromError(fmt.Errorf("release: %w",
			&jni.JavaException{ClassName: "java.lang.SecurityException", Message: "denied"})),
	}}
	s, ctx := newBatchServer(denyingAuthorizer{}, release)

	resp, err := s.Batch(ctx, &pb.BatchRequest{Operations: []*pb.BatchOperation{releaseOp(1), releaseOp(2)}})

	require.NoError(t, err)
	require.Len(t, resp.GetResults(), 2)
	st := status.FromProto(resp.GetResults()[0].GetError())
	assert.Equal(t, codes.Internal, st.Code())
	ex, ok := javaexception.FromStatus(st)
	require.True(t, ok)
	assert.Equal(t, "java.lang.SecurityException", ex.ClassName)
	assert.NotNil(t, resp.GetResults()[1].GetReleaseHandle())
	assert.Equal(t, []int64{1, 2}, release.calls)
}

func TestBatchCancelledMidwayReturnsContextStatus(t *testing.T) {
	release := &recordingHandleStoreService{cancelOn: 1}
	s, ctx := newBatchServer(denyingAuthorizer{}, release)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	release.cancel = cancel

	resp, err := s.Batch(ctx, &pb.BatchRequest{Operations: []*pb.BatchOperation{releaseOp(1), releaseOp(2)}})

	assert.Nil(t, resp)
	assert.Equal(t, codes.Canceled, status.Code(err))
	assert.Equal(t, []int64{1}, release.calls)
}

func TestBatchRunsEachOperationInItsOwnCallScope(t *testing.T) {
	release := &recordingHandleStoreService{errs: map[int64]error{
		1: status.Error(codes.Internal, "boom"),
	}}
	s, ctx := newBatchServer(denyingAuthorizer{}, release)

	_, err := s.Batch(ctx, &pb.BatchRequest{Operations: []*pb.BatchOperation{releaseOp(1), releaseOp(2)}})

	require.NoError(t, err)
	require.Len(t, release.scopes, 2)
	batchScope := handlestore.ScopeFrom(ctx)
	assert.NotSame(t, batchScope, release.scopes[0])
	assert.NotSame(t, batchScope, release.scopes[1])
	assert.NotSame(t, release.scopes[0], release.scopes[1])
	assert.Zero(t, s.Handles.Len())
}

func TestBatchResultsEqualStandaloneCalls(t *testing.T) {
	s, ctx := newBatchServer(denyingAuthorizer{}, &recordingHandleStoreService{})
	deleteZero := &pb.DeleteGlobalRefRequest{}
	deleteUnknown := &pb.DeleteGlobalRefRequest{RefHandle: 123}
	unknownString := &pb.GetStringUTFCharsRequest{StringHandle: 999}
	appContext := &pb.GetAppContextRequest{}

	resp, err := s.Batch(ctx, &pb.BatchRequest{Operations: []*pb.BatchOperation{
		{Op: &pb.BatchOperation_DeleteGlobalRef{DeleteGlobalRef: deleteZero}},
		{Op: &pb.BatchOperation_DeleteGlobalRef{DeleteGlobalRef: deleteUnknown}},
		{Op: &pb.BatchOperation_GetStringUtfChars{GetStringUtfChars: unknownString}},
		{Op: &pb.BatchOperation_GetAppContext{GetAppContext: appContext}},
	}})
	require.NoError(t, err)
	require.Len(t, resp.GetResults(), 4)

	want0, err0 := s.DeleteGlobalRef(ctx, deleteZero)
	require.NoError(t, err0)
	assert.True(t, proto.Equal(want0, resp.GetResults()[0].GetDeleteGlobalRef()))
	want1, err1 := s.DeleteGlobalRef(ctx, deleteUnknown)
	require.NoError(t, err1)
	assert.True(t, proto.Equal(want1, resp.GetResults()[1].GetDeleteGlobalRef()))
	_, err2 := s.GetStringUTFChars(ctx, unknownString)
	require.Error(t, err2)
	assert.True(t, proto.Equal(status.Convert(err2).Proto(), resp.GetResults()[2].GetError()))
	_, err3 := s.GetAppContext(ctx, appContext)
	require.Error(t, err3)
	assert.True(t, proto.Equal(status.Convert(err3).Proto(), resp.GetResults()[3].GetError()))
}

func TestBatchRejectsEmptyBatchAndUnsetOperation(t *testing.T) {
	s, ctx := newBatchServer(denyingAuthorizer{}, &recordingHandleStoreService{})

	_, err := s.Batch(ctx, &pb.BatchRequest{})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	resp, err := s.Batch(ctx, &pb.BatchRequest{Operations: []*pb.BatchOperation{{}, releaseOp(0)}})
	require.NoError(t, err)
	require.Len(t, resp.GetResults(), 2)
	assert.Equal(t, int32(codes.InvalidArgument), resp.GetResults()[0].GetError().GetCode())
	assert.NotNil(t, resp.GetResults()[1].GetReleaseHandle())
}

// dialBatchServer serves s behind the production scope interceptor and an
// auth check by full method name, as grpc/server.UnaryAuthInterceptor does,
// over an in-memory connection.
func dialBatchServer(
	t *testing.T,
	s *Server,
	auth serverauth.Authorizer,
) pb.JNIServiceClient {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer(
		grpc.ChainUnaryInterceptor(
			handlestore.UnaryScopeInterceptor(directRunner{}, s.Handles),
			// checkAuth authorizes the call under its full method name.
			func(
				ctx context.Context,
				req any,
				info *grpc.UnaryServerInfo,
				handler grpc.UnaryHandler,
			) (any, error) {
				if err := auth.Authorize(ctx, info.FullMethod); err != nil {
					return nil, err
				}
				return handler(ctx, req)
			},
		),
		grpc.StatsHandler(&handlestore.ConnScopeHandler{VM: directRunner{}, Handles: s.Handles}),
	)
	pb.RegisterJNIServiceServer(srv, s)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return pb.NewJNIServiceClient(conn)
}

func TestBatchCallNeedsItsOwnGrant(t *testing.T) {
	release := &recordingHandleStoreService{}
	noBatch := denyingAuthorizer{denied: map[string]bool{pb.JNIService_Batch_FullMethodName: true}}
	s, _ := newBatchServer(noBatch, release)
	client := dialBatchServer(t, s, noBatch)
	req := &pb.BatchRequest{Operations: []*pb.BatchOperation{releaseOp(5)}}

	_, err := client.Batch(context.Background(), req)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Empty(t, release.calls)

	s.Authorizer = denyingAuthorizer{}
	granted := dialBatchServer(t, s, denyingAuthorizer{})
	resp, err := granted.Batch(context.Background(), req)
	require.NoError(t, err)
	require.Len(t, resp.GetResults(), 1)
	assert.Equal(t, []int64{5}, release.calls)
}

// countingAuthorizer counts Authorize calls per method and denies the
// methods in denied.
type countingAuthorizer struct {
	calls  map[string]int
	denied map[string]bool
}

// Authorize counts the call, then denies a denied method.
func (a *countingAuthorizer) Authorize(
	_ context.Context,
	fullMethod string,
) error {
	a.calls[fullMethod]++
	if a.denied[fullMethod] {
		return status.Errorf(codes.PermissionDenied, "not authorized for %s", fullMethod)
	}
	return nil
}

func TestBatchAuthorizesEachMethodOncePerBatch(t *testing.T) {
	auth := &countingAuthorizer{
		calls:  map[string]int{},
		denied: map[string]bool{handlepb.HandleStoreService_ReleaseHandle_FullMethodName: true},
	}
	release := &recordingHandleStoreService{}
	s, ctx := newBatchServer(auth, release)
	deleteZero := &pb.BatchOperation{Op: &pb.BatchOperation_DeleteGlobalRef{DeleteGlobalRef: &pb.DeleteGlobalRefRequest{}}}

	resp, err := s.Batch(ctx, &pb.BatchRequest{Operations: []*pb.BatchOperation{
		releaseOp(1), deleteZero, releaseOp(2), deleteZero, releaseOp(3),
	}})

	require.NoError(t, err)
	assert.Equal(t, map[string]int{
		handlepb.HandleStoreService_ReleaseHandle_FullMethodName: 1,
		pb.JNIService_DeleteGlobalRef_FullMethodName:             1,
	}, auth.calls)
	require.Len(t, resp.GetResults(), 5)
	for _, i := range []int{0, 2, 4} {
		assert.Equal(t, int32(codes.PermissionDenied), resp.GetResults()[i].GetError().GetCode())
	}
	for _, i := range []int{1, 3} {
		assert.NotNil(t, resp.GetResults()[i].GetDeleteGlobalRef())
	}
	assert.Empty(t, release.calls)

	_, err = s.Batch(ctx, &pb.BatchRequest{Operations: []*pb.BatchOperation{deleteZero}})
	require.NoError(t, err)
	assert.Equal(t, 2, auth.calls[pb.JNIService_DeleteGlobalRef_FullMethodName])
}
