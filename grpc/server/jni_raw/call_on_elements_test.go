package jni_raw

import (
	"context"
	"errors"
	"testing"

	"github.com/AndroidGoLab/jni"
	"github.com/AndroidGoLab/jni-proxy/javaexception"
	handlepb "github.com/AndroidGoLab/jni-proxy/proto/handlestore"
	pb "github.com/AndroidGoLab/jni-proxy/proto/jni_raw"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// fakeElement is one array element of fakeElementJNI.
type fakeElement struct {
	uid   int32
	name  *string // nil: getName returns null
	throw error   // returned by every call on this element
}

// fakeElementJNI serves elementJNI from a slice without a JVM and tracks
// every local reference it hands out (class, elements, Strings) until it
// gets it back.
type fakeElementJNI struct {
	notArray   bool
	elements   []*fakeElement // nil entry: a null element
	elementErr map[int32]error
	objects    map[*jni.Object]*fakeElement
	texts      map[*jni.Object]string
	live       map[*jni.Object]bool
	calls      int
	onElement  func(index int32)
}

const (
	fakeGetUid  int64 = 1
	fakeGetName int64 = 2
)

func newFakeElementJNI(elements ...*fakeElement) *fakeElementJNI {
	return &fakeElementJNI{
		elements: elements,
		objects:  map[*jni.Object]*fakeElement{},
		texts:    map[*jni.Object]string{},
		live:     map[*jni.Object]bool{},
	}
}

func (f *fakeElementJNI) objectArrayClass() (*jni.Object, error) {
	cls := &jni.Object{}
	f.live[cls] = true
	return cls, nil
}

func (f *fakeElementJNI) isInstanceOf(_ *jni.Object, cls *jni.Object) bool {
	if !f.live[cls] {
		panic("isInstanceOf with a deleted class")
	}
	return !f.notArray
}

func (f *fakeElementJNI) arrayLength(*jni.Object) int32 { return int32(len(f.elements)) }

func (f *fakeElementJNI) element(_ *jni.Object, index int32) (*jni.Object, error) {
	if f.onElement != nil {
		f.onElement(index)
	}
	if err := f.elementErr[index]; err != nil {
		return nil, err
	}
	e := f.elements[index]
	if e == nil {
		return nil, nil
	}
	obj := &jni.Object{}
	f.objects[obj] = e
	f.live[obj] = true
	return obj, nil
}

func (f *fakeElementJNI) callPrimitive(
	obj *jni.Object,
	mid jni.MethodID,
	_ pb.JType,
	_ []jni.Value,
) (*pb.JValue, error) {
	f.calls++
	e := f.objects[obj]
	if !f.live[obj] {
		panic("call on a deleted element")
	}
	if e.throw != nil {
		return nil, e.throw
	}
	if methodIDToInt64(mid) != fakeGetUid {
		return nil, errors.New("unexpected method")
	}
	return &pb.JValue{Value: &pb.JValue_I{I: e.uid}}, nil
}

func (f *fakeElementJNI) callObject(
	obj *jni.Object,
	_ jni.MethodID,
	_ []jni.Value,
) (*jni.Object, error) {
	f.calls++
	e := f.objects[obj]
	if !f.live[obj] {
		panic("call on a deleted element")
	}
	if e.throw != nil {
		return nil, e.throw
	}
	if e.name == nil {
		return nil, nil
	}
	str := &jni.Object{}
	f.texts[str] = *e.name
	f.live[str] = true
	return str, nil
}

func (f *fakeElementJNI) stringText(str *jni.Object) (string, error) {
	if !f.live[str] {
		panic("stringText on a deleted String")
	}
	return f.texts[str], nil
}

func (f *fakeElementJNI) deleteLocal(obj *jni.Object) {
	if !f.live[obj] {
		panic("delete of an unknown or deleted local reference")
	}
	delete(f.live, obj)
}

func strp(s string) *string { return &s }

// uidAndNameCalls returns a request's calls: getUid as INT, getName as text.
func uidAndNameCalls() []*pb.ElementCall {
	return []*pb.ElementCall{
		{MethodId: fakeGetUid, ReturnType: pb.JType_INT},
		{MethodId: fakeGetName, ReturnType: pb.JType_OBJECT, StringText: true},
	}
}

func runFake(
	ctx context.Context,
	f *fakeElementJNI,
	req *pb.CallMethodsOnElementsRequest,
) (*pb.CallMethodsOnElementsResponse, error) {
	return runCallsOnElements(ctx, f, &jni.Object{}, req, make([][]jni.Value, len(req.GetCalls())))
}

func TestCallMethodsOnElementsReturnsColumnsAndDeletesEveryLocal(t *testing.T) {
	thrown := &jni.JavaException{ClassName: "java.lang.IllegalStateException", Message: "gone"}
	f := newFakeElementJNI(
		&fakeElement{uid: 10, name: strp("com.a")},
		nil,
		&fakeElement{uid: 12},
		&fakeElement{throw: thrown},
		&fakeElement{uid: 14, name: strp("com.e")},
	)

	resp, err := runFake(context.Background(), f, &pb.CallMethodsOnElementsRequest{
		Start: 0, Length: 5, Calls: uidAndNameCalls(),
	})

	require.NoError(t, err)
	require.Len(t, resp.GetColumns(), 2)
	uids, names := resp.GetColumns()[0].GetCells(), resp.GetColumns()[1].GetCells()
	require.Len(t, uids, 5)
	require.Len(t, names, 5)
	assert.Equal(t, int32(10), uids[0].GetValue().GetI())
	assert.Equal(t, "com.a", names[0].GetText())
	assert.Equal(t, []int32{1}, resp.GetNullElements())
	assert.Nil(t, uids[1].GetResult())
	assert.Nil(t, names[1].GetResult())
	assert.Equal(t, int32(12), uids[2].GetValue().GetI())
	assert.Equal(t, &pb.JValue_L{L: 0}, names[2].GetValue().GetValue(), "a null String is {l: 0}")
	for _, cell := range []*pb.ElementCell{uids[3], names[3]} {
		st := status.FromProto(cell.GetError())
		assert.Equal(t, codes.Internal, st.Code())
		ex, ok := javaexception.FromStatus(st)
		require.True(t, ok)
		assert.Equal(t, "java.lang.IllegalStateException", ex.ClassName)
	}
	assert.Equal(t, int32(14), uids[4].GetValue().GetI())
	assert.Equal(t, "com.e", names[4].GetText())
	assert.Empty(t, f.live, "every element's local reference is deleted")
}

func TestCallMethodsOnElementsHonoursTheRange(t *testing.T) {
	f := newFakeElementJNI(&fakeElement{uid: 1}, &fakeElement{uid: 2}, &fakeElement{uid: 3})

	resp, err := runFake(context.Background(), f, &pb.CallMethodsOnElementsRequest{
		Start: 1, Length: 2, Calls: uidAndNameCalls()[:1],
	})

	require.NoError(t, err)
	cells := resp.GetColumns()[0].GetCells()
	require.Len(t, cells, 2)
	assert.Equal(t, int32(2), cells[0].GetValue().GetI())
	assert.Equal(t, int32(3), cells[1].GetValue().GetI())
}

func TestCallMethodsOnElementsElementFailureFillsItsRow(t *testing.T) {
	f := newFakeElementJNI(&fakeElement{uid: 1}, &fakeElement{uid: 2})
	f.elementErr = map[int32]error{0: errors.New("array store")}

	resp, err := runFake(context.Background(), f, &pb.CallMethodsOnElementsRequest{
		Length: 2, Calls: uidAndNameCalls(),
	})

	require.NoError(t, err)
	for c := range 2 {
		assert.Equal(t, int32(codes.Internal), resp.GetColumns()[c].GetCells()[0].GetError().GetCode())
	}
	assert.Equal(t, int32(2), resp.GetColumns()[0].GetCells()[1].GetValue().GetI())
	assert.NotSame(t, resp.GetColumns()[0].GetCells()[0], resp.GetColumns()[1].GetCells()[0], "each column owns its cell")
}

func TestCallMethodsOnElementsRejectsBadArrays(t *testing.T) {
	notArray := newFakeElementJNI(&fakeElement{})
	notArray.notArray = true
	_, err := runFake(context.Background(), notArray, &pb.CallMethodsOnElementsRequest{Length: 1, Calls: uidAndNameCalls()})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Empty(t, notArray.live, "the array class is deleted on rejection too")

	short := newFakeElementJNI(&fakeElement{}, &fakeElement{})
	_, err = runFake(context.Background(), short, &pb.CallMethodsOnElementsRequest{Start: 1, Length: 2, Calls: uidAndNameCalls()})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Zero(t, short.calls)
}

func TestCallMethodsOnElementsCancelledMidwayReturnsContextStatus(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := newFakeElementJNI(&fakeElement{uid: 1}, &fakeElement{uid: 2}, &fakeElement{uid: 3})
	f.onElement = func(index int32) {
		if index == 1 {
			cancel()
		}
	}

	resp, err := runFake(ctx, f, &pb.CallMethodsOnElementsRequest{Length: 3, Calls: uidAndNameCalls()[:1]})

	assert.Nil(t, resp)
	assert.Equal(t, codes.Canceled, status.Code(err))
	assert.Empty(t, f.live)
	assert.Equal(t, 2, f.calls, "the element read when cancel hit still completes; no later one starts")
}

func TestCallMethodsOnElementsRejectsInvalidRequestsBeforeAuthorizing(t *testing.T) {
	cases := map[string]*pb.CallMethodsOnElementsRequest{
		"no calls":        {Length: 1},
		"negative start":  {Start: -1, Length: 1, Calls: uidAndNameCalls()},
		"negative length": {Length: -1, Calls: uidAndNameCalls()},
		"object no text":  {Length: 1, Calls: []*pb.ElementCall{{ReturnType: pb.JType_OBJECT}}},
		"text not object": {Length: 1, Calls: []*pb.ElementCall{{ReturnType: pb.JType_INT, StringText: true}}},
		"unknown type":    {Length: 1, Calls: []*pb.ElementCall{{ReturnType: pb.JType(99)}}},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			auth := &countingAuthorizer{calls: map[string]int{}}
			s, ctx := newBatchServer(auth, &recordingHandleStoreService{})

			_, err := s.CallMethodsOnElements(ctx, req)

			assert.Equal(t, codes.InvalidArgument, status.Code(err))
			assert.Empty(t, auth.calls)
		})
	}
}

func TestCallMethodsOnElementsChecksEachInnerGrant(t *testing.T) {
	for _, denied := range []string{
		pb.JNIService_GetObjectArrayElement_FullMethodName,
		pb.JNIService_CallMethod_FullMethodName,
		pb.JNIService_GetStringUTFChars_FullMethodName,
	} {
		t.Run(denied, func(t *testing.T) {
			auth := &countingAuthorizer{calls: map[string]int{}, denied: map[string]bool{denied: true}}
			s, ctx := newBatchServer(auth, &recordingHandleStoreService{})

			// Array handle 999 does not exist: reaching the lookup would
			// be NotFound, so PermissionDenied proves no work started.
			_, err := s.CallMethodsOnElements(ctx, &pb.CallMethodsOnElementsRequest{
				ArrayHandle: 999, Length: 1, Calls: uidAndNameCalls(),
			})

			assert.Equal(t, codes.PermissionDenied, status.Code(err))
			assert.Equal(t, 1, auth.calls[denied])
		})
	}
}

func TestCallMethodsOnElementsWithoutStringTextNeedsNoStringGrant(t *testing.T) {
	assert.NotContains(t,
		callsOnElementsGrants(&pb.CallMethodsOnElementsRequest{Calls: uidAndNameCalls()[:1]}),
		pb.JNIService_GetStringUTFChars_FullMethodName)
}

func TestCallMethodsOnElementsWithoutAuthorizerFailsPrecondition(t *testing.T) {
	_, err := (&Server{}).CallMethodsOnElements(context.Background(), &pb.CallMethodsOnElementsRequest{Calls: uidAndNameCalls()})
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

func TestBatchRoutesCallMethodsOnElementsAndKeepsLaterOperations(t *testing.T) {
	auth := &countingAuthorizer{
		calls:  map[string]int{},
		denied: map[string]bool{pb.JNIService_CallMethod_FullMethodName: true},
	}
	release := &recordingHandleStoreService{}
	s, ctx := newBatchServer(auth, release)

	resp, err := s.Batch(ctx, &pb.BatchRequest{Operations: []*pb.BatchOperation{
		{Op: &pb.BatchOperation_CallMethodsOnElements{CallMethodsOnElements: &pb.CallMethodsOnElementsRequest{
			ArrayHandle: 9, Length: 1, Calls: uidAndNameCalls(),
		}}},
		releaseOp(9),
	}})

	require.NoError(t, err)
	require.Len(t, resp.GetResults(), 2)
	assert.Equal(t, 1, auth.calls[pb.JNIService_CallMethodsOnElements_FullMethodName], "the route checks the RPC's own grant")
	assert.Equal(t, int32(codes.PermissionDenied), resp.GetResults()[0].GetError().GetCode())
	assert.NotNil(t, resp.GetResults()[1].GetReleaseHandle())
	assert.Equal(t, []int64{9}, release.calls)
	assert.Equal(t, 1, auth.calls[handlepb.HandleStoreService_ReleaseHandle_FullMethodName])
}
