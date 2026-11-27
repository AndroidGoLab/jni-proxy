//go:build cgo && jvmtest

package jni_raw

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/AndroidGoLab/jni"
	"github.com/AndroidGoLab/jni-proxy/grpc/server/acl"
	"github.com/AndroidGoLab/jni-proxy/handlestore"
	"github.com/AndroidGoLab/jni-proxy/internal/testjvm"
	pb "github.com/AndroidGoLab/jni-proxy/proto/jni_raw"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// benchBatchOps is the number of operations in one benchmarked Batch, the
// size of a per-UID getters stage on a large device.
const benchBatchOps = 10_000

// allowAll grants every method, so the benchmark measures the Batch path
// without an ACL store; BenchmarkACLIsMethodAllowed measures that apart.
type allowAll struct{}

// Authorize grants fullMethod.
func (allowAll) Authorize(context.Context, string) error { return nil }

// BenchmarkBatchCallMethod runs a Batch of benchBatchOps CallMethod
// operations calling String.length() on one stored String, through the
// real HandleStore and RunCallScope, and marshals each response as gRPC
// would. The loop runs inside one vm.Do, as the looper interceptor keeps
// the RPC thread attached. Run with -cpuprofile to split the per-op cost.
func BenchmarkBatchCallMethod(b *testing.B) {
	vm, err := testjvm.VM()
	require.NoError(b, err)
	handles := handlestore.New()
	conn := handles.NewScope(nil)
	ctx := handlestore.WithScope(context.Background(), conn)
	s := &Server{VM: vm, Handles: handles, Authorizer: allowAll{}}

	require.NoError(b, vm.Do(func(env *jni.Env) error {
		str, err := env.NewStringUTF("benchmark")
		require.NoError(b, err)
		strHandle := handles.PutLocal(env, &str.Object, conn)
		cls, err := env.FindClass("java/lang/String")
		require.NoError(b, err)
		lengthMID, err := env.GetMethodID(cls, "length", "()I")
		require.NoError(b, err)
		env.DeleteLocalRef(&cls.Object)

		ops := make([]*pb.BatchOperation, benchBatchOps)
		for i := range ops {
			ops[i] = &pb.BatchOperation{Op: &pb.BatchOperation_CallMethod{CallMethod: &pb.CallMethodRequest{
				ObjectHandle: strHandle,
				MethodId:     methodIDToInt64(lengthMID),
				ReturnType:   pb.JType_INT,
			}}}
		}
		req := &pb.BatchRequest{Operations: ops}

		b.ResetTimer()
		for b.Loop() {
			resp, err := s.Batch(ctx, req)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := proto.Marshal(resp); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(b.Elapsed().Microseconds())/float64(b.N*benchBatchOps), "µs/batch-op")
		return nil
	}))
}

// BenchmarkACLIsMethodAllowed measures one standalone RPC's ACL check: a
// SQLite query over a client's 31 grants, as on the device.
func BenchmarkACLIsMethodAllowed(b *testing.B) {
	store, err := acl.OpenStore(filepath.Join(b.TempDir(), "acl.db"))
	require.NoError(b, err)
	b.Cleanup(func() { _ = store.Close() })
	require.NoError(b, store.RegisterClient("client", "certificate", "fingerprint"))
	for i := range 30 {
		require.NoError(b, store.Grant("client", fmt.Sprintf("/svc.Service%d/Method", i), "bench"))
	}
	require.NoError(b, store.Grant("client", pb.JNIService_CallMethod_FullMethodName, "bench"))

	for b.Loop() {
		allowed, err := store.IsMethodAllowed("client", pb.JNIService_CallMethod_FullMethodName)
		if err != nil || !allowed {
			b.Fatal(allowed, err)
		}
	}
}
