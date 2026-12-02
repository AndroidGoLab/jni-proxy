package jni_raw

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/AndroidGoLab/jni"
	pb "github.com/AndroidGoLab/jni-proxy/proto/jni_raw"
	"github.com/facebookincubator/go-belt"
	"github.com/facebookincubator/go-belt/tool/logger"
	beltlogrus "github.com/facebookincubator/go-belt/tool/logger/implementation/logrus"
	"github.com/facebookincubator/go-belt/tool/logger/types"
	"github.com/sirupsen/logrus"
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

func TestCleanupPinnerBorrowsObjectAndObjectArgs(t *testing.T) {
	obj := newTestJNIObject(1)
	arg := newTestJNIObject(2)
	handles := &recordingCallbackHandleStore{
		objects: map[int64]*jni.Object{10: obj, 20: arg},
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
	// Borrowed by the stream, not copied: the client's later release of
	// 10 and 20 leaves the references alive until the stream ends.
	assert.Equal(t, []int64{10, 20}, handles.borrowed)
	assert.Empty(t, handles.putHandles)
	assert.Same(t, obj, c.obj)
	require.Len(t, c.args, 3)
	assert.Equal(t, pb.JType_VOID, c.returnType)
}

func TestCleanupPinnerRejectsUnknownObjectHandle(t *testing.T) {
	handles := &recordingCallbackHandleStore{}

	_, err := cleanupPinner{handles: handles}.cleanup(&pb.RegisterCleanupRequest{ObjectHandle: 99})

	require.ErrorContains(t, err, "handle 99 not found")
	assert.Empty(t, handles.borrowed)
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
	t.Parallel()

	var output bytes.Buffer
	sink := logrus.New()
	sink.SetOutput(&output)
	ctx := belt.CtxWithBelt(t.Context(), logger.BeltWithLogger(belt.New(), beltlogrus.New(sink, types.OptionGetCallerFunc(nil))))
	ctx = belt.WithField(ctx, "fixture", "cleanup")

	first := &pinnedCleanup{}
	second := &pinnedCleanup{}
	third := &pinnedCleanup{}
	caller := &recordingCleanupCaller{fail: third}

	runStreamCleanups(ctx, directEnvRunner{}, caller, []*pinnedCleanup{first, second, third})

	require.Len(t, caller.order, 3)
	assert.Same(t, third, caller.order[0])
	assert.Same(t, second, caller.order[1])
	assert.Same(t, first, caller.order[2])
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	require.Len(t, lines, 1, output.String())
	assert.Contains(t, lines[0], `msg="jni_raw: proxy stream cleanup failed"`)
	assert.Contains(t, lines[0], "level=warning")
	assert.Contains(t, lines[0], `error="unregister failed"`)
	assert.Contains(t, lines[0], "index=2")
	assert.Contains(t, lines[0], "fixture=cleanup")
}
