package jni_raw

import (
	"context"
	"errors"
	"testing"

	"github.com/AndroidGoLab/jni"
	pb "github.com/AndroidGoLab/jni-proxy/proto/jni_raw"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// directEnvRunner runs fn without a JVM.
type directEnvRunner struct{}

func (directEnvRunner) Do(fn func(env *jni.Env) error) error {
	return fn(nil)
}

// recordingCleanupCaller records the order of cleanup calls and fails the
// ones listed in fail.
type recordingCleanupCaller struct {
	order []*pinnedCleanup
	fail  *pinnedCleanup
}

func (r *recordingCleanupCaller) callCleanup(_ context.Context, _ *jni.Env, c *pinnedCleanup) error {
	r.order = append(r.order, c)
	if c == r.fail {
		return errors.New("unregister failed")
	}
	return nil
}

func TestCleanupPinnerPinsObjectAndObjectArgs(t *testing.T) {
	obj := newTestJNIObject(1)
	arg := newTestJNIObject(2)
	handles := &recordingCallbackHandleStore{
		objects:     map[int64]*jni.Object{10: obj, 20: arg},
		nextHandles: []int64{11, 21},
	}

	c, err := cleanupPinner{handles: handles}.cleanup(&pb.RegisterCleanupRequest{
		ObjectHandle: 10,
		MethodId:     7,
		ReturnType:   pb.JType_VOID,
		Args: []*pb.JValue{
			{Value: &pb.JValue_L{L: 20}},
			{Value: &pb.JValue_L{L: 0}},
			{Value: &pb.JValue_I{I: 5}},
		},
	})

	require.NoError(t, err)
	assert.Equal(t, []int64{11, 21}, handles.putHandles)
	// The client may now release its own handles; the pins stay.
	delete(handles.objects, 10)
	delete(handles.objects, 20)
	assert.Same(t, obj, c.obj)
	require.Len(t, c.args, 3)
	assert.Equal(t, pb.JType_VOID, c.returnType)
}

func TestCleanupPinnerRejectsUnknownObjectHandle(t *testing.T) {
	handles := &recordingCallbackHandleStore{}

	_, err := cleanupPinner{handles: handles}.cleanup(&pb.RegisterCleanupRequest{ObjectHandle: 99})

	require.ErrorContains(t, err, "handle 99 not found")
	assert.Empty(t, handles.putHandles)
}

func TestCleanupPinnerRejectsUnknownArgHandle(t *testing.T) {
	handles := &recordingCallbackHandleStore{
		objects: map[int64]*jni.Object{10: newTestJNIObject(1)},
	}

	_, err := cleanupPinner{handles: handles}.cleanup(&pb.RegisterCleanupRequest{
		ObjectHandle: 10,
		Args:         []*pb.JValue{{Value: &pb.JValue_L{L: 42}}},
	})

	require.ErrorContains(t, err, "cleanup argument 0")
}

func TestRunStreamCleanupsRunsLastFirstAndContinuesAfterFailure(t *testing.T) {
	first := &pinnedCleanup{}
	second := &pinnedCleanup{}
	third := &pinnedCleanup{}
	caller := &recordingCleanupCaller{fail: third}

	runStreamCleanups(context.Background(), directEnvRunner{}, caller, []*pinnedCleanup{first, second, third})

	assert.Equal(t, []*pinnedCleanup{third, second, first}, caller.order)
}
