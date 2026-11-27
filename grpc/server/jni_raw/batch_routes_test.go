package jni_raw

import (
	"context"
	"regexp"
	"strings"
	"testing"

	handlepb "github.com/AndroidGoLab/jni-proxy/proto/handlestore"
	pb "github.com/AndroidGoLab/jni-proxy/proto/jni_raw"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// recordingAuthorizer denies every call and records the method names asked.
type recordingAuthorizer struct {
	asked []string
}

// Authorize records fullMethod and denies it.
func (a *recordingAuthorizer) Authorize(
	_ context.Context,
	fullMethod string,
) error {
	a.asked = append(a.asked, fullMethod)
	return status.Error(codes.PermissionDenied, "denied")
}

// snakeCase converts a Go/proto method name to its proto field spelling,
// the naming rule the BatchOperation fields follow.
func snakeCase(name string) string {
	s := regexp.MustCompile(`([A-Z]+)([A-Z][a-z])`).ReplaceAllString(name, "${1}_${2}")
	s = regexp.MustCompile(`([a-z0-9])([A-Z])`).ReplaceAllString(s, "${1}_${2}")
	return strings.ToLower(s)
}

func TestBatchRoutesCoverEveryUnaryMethodExceptBatchOnce(t *testing.T) {
	want := map[string]bool{}
	for _, m := range pb.JNIService_ServiceDesc.Methods {
		full := "/" + pb.JNIService_ServiceDesc.ServiceName + "/" + m.MethodName
		if full != pb.JNIService_Batch_FullMethodName {
			want[full] = true
		}
	}
	for _, m := range handlepb.HandleStoreService_ServiceDesc.Methods {
		want["/"+handlepb.HandleStoreService_ServiceDesc.ServiceName+"/"+m.MethodName] = true
	}

	got := map[string]int{}
	for _, r := range batchRoutes {
		got[r.fullMethod]++
	}

	require.Len(t, got, len(want))
	for full := range want {
		assert.Equal(t, 1, got[full], full)
	}
}

func TestBatchOperationsAuthorizeUnderTheirOwnMethod(t *testing.T) {
	auth := &recordingAuthorizer{}
	s, ctx := newBatchServer(auth, &recordingHandleStoreService{})
	fields := batchOperationOneof.Fields()
	ops := make([]*pb.BatchOperation, 0, fields.Len())
	wantMethods := make([]string, 0, fields.Len())
	for i := range fields.Len() {
		f := fields.Get(i)
		op := &pb.BatchOperation{}
		m := op.ProtoReflect()
		m.Set(f, protoreflect.ValueOfMessage(m.NewField(f).Message()))
		ops = append(ops, op)
		service := pb.JNIService_ServiceDesc.ServiceName
		if f.Message().ParentFile().Package() == "handlestore" {
			service = handlepb.HandleStoreService_ServiceDesc.ServiceName
		}
		wantMethods = append(wantMethods, service+"/"+string(f.Name()))
	}

	resp, err := s.Batch(ctx, &pb.BatchRequest{Operations: ops})

	require.NoError(t, err)
	require.Len(t, resp.GetResults(), len(ops))
	require.Len(t, auth.asked, len(ops))
	for i, asked := range auth.asked {
		slash := strings.LastIndex(asked, "/")
		assert.Equal(t, wantMethods[i], asked[1:slash]+"/"+snakeCase(asked[slash+1:]))
		assert.Equal(t, int32(codes.PermissionDenied), resp.GetResults()[i].GetError().GetCode())
	}
}
