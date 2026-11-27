//go:build cgo && jvmtest

package jni_raw

import (
	"context"
	"fmt"
	"testing"
	"unicode/utf16"

	"github.com/AndroidGoLab/jni"
	"github.com/AndroidGoLab/jni-proxy/internal/testjvm"
	"github.com/AndroidGoLab/jni-proxy/javaexception"
	pb "github.com/AndroidGoLab/jni-proxy/proto/jni_raw"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// jvmElementCount is large enough that a leak of even one local per
// element would stand out in the counting wrapper (live and peak).
const jvmElementCount = 1500

// newJavaString makes a java.lang.String from UTF-16, so it can hold
// supplementary characters NewStringUTF's modified UTF-8 cannot express.
func newJavaString(
	t *testing.T,
	env *jni.Env,
	s string,
) *jni.String {
	if s == "" {
		str, err := env.NewStringUTF("")
		require.NoError(t, err)
		return str
	}
	str, err := env.NewString(utf16.Encode([]rune(s)))
	require.NoError(t, err)
	return str
}

// liveElements wraps an elementJNI and counts every local reference it
// hands out (array class, elements, String results) until it gets it back.
type liveElements struct {
	elementJNI
	live int
	peak int
}

// took counts obj as live when it is a reference.
func (l *liveElements) took(obj *jni.Object) {
	if obj != nil {
		l.live++
		l.peak = max(l.peak, l.live)
	}
}

func (l *liveElements) objectArrayClass() (*jni.Object, error) {
	cls, err := l.elementJNI.objectArrayClass()
	l.took(cls)
	return cls, err
}

func (l *liveElements) element(
	arr *jni.Object,
	index int32,
) (*jni.Object, error) {
	elem, err := l.elementJNI.element(arr, index)
	l.took(elem)
	return elem, err
}

func (l *liveElements) callObject(
	obj *jni.Object,
	mid jni.MethodID,
	args []jni.Value,
) (*jni.Object, error) {
	str, err := l.elementJNI.callObject(obj, mid, args)
	l.took(str)
	return str, err
}

func (l *liveElements) deleteLocal(obj *jni.Object) {
	l.live--
	l.elementJNI.deleteLocal(obj)
}

func TestCallMethodsOnElementsOnHostJVM(t *testing.T) {
	vm, err := testjvm.VM()
	require.NoError(t, err)

	err = vm.Do(func(env *jni.Env) error {
		strCls, err := env.FindClass("java/lang/String")
		require.NoError(t, err)
		defer env.DeleteLocalRef(&strCls.Object)
		arr, err := env.NewObjectArray(jvmElementCount, strCls, nil)
		require.NoError(t, err)
		defer env.DeleteLocalRef(&arr.Object)
		want := make([]string, jvmElementCount)
		for i := range int32(jvmElementCount) {
			switch {
			case i%7 == 3:
				want[i] = "ab" // too short for charAt(4): throws
			case i%11 == 5:
				continue // null element
			default:
				want[i] = fmt.Sprintf("e%04d😀", i)
			}
			str := newJavaString(t, env, want[i])
			require.NoError(t, env.SetObjectArrayElement(arr, i, &str.Object))
			env.DeleteLocalRef(&str.Object)
		}

		lengthMID, err := env.GetMethodID(strCls, "length", "()I")
		require.NoError(t, err)
		charAtMID, err := env.GetMethodID(strCls, "charAt", "(I)C")
		require.NoError(t, err)
		toStringMID, err := env.GetMethodID(strCls, "toString", "()Ljava/lang/String;")
		require.NoError(t, err)
		req := &pb.CallMethodsOnElementsRequest{
			Length: jvmElementCount,
			Calls: []*pb.ElementCall{
				{MethodId: methodIDToInt64(lengthMID), ReturnType: pb.JType_INT},
				{MethodId: methodIDToInt64(charAtMID), ReturnType: pb.JType_CHAR},
				{MethodId: methodIDToInt64(toStringMID), ReturnType: pb.JType_OBJECT, StringText: true},
			},
		}
		args := [][]jni.Value{nil, {jni.IntValue(4)}, nil}

		// The loop runs inside one native frame, as a service RPC does:
		// every local it does not delete stays live until the frame ends.
		// HotSpot does not enforce the local capacity, so the counting
		// wrapper is the leak check: every local the seam hands out must
		// come back through deleteLocal. That envElementJNI.deleteLocal
		// really calls DeleteLocalRef is checked by reading it, not here.
		// -Xcheck:jni aborts on any use of a deleted reference.
		counted := &liveElements{elementJNI: envElementJNI{env: env}}
		resp, err := runCallsOnElements(context.Background(), counted, &arr.Object, req, args)
		require.NoError(t, err)
		_, marshalErr := proto.Marshal(resp)
		require.NoError(t, marshalErr, "supplementary characters must be valid UTF-8")

		lengths, chars, texts := resp.GetColumns()[0].GetCells(), resp.GetColumns()[1].GetCells(), resp.GetColumns()[2].GetCells()
		var nulls []int32
		for i := range int32(jvmElementCount) {
			switch {
			case i%11 == 5 && i%7 != 3:
				nulls = append(nulls, i)
				assert.Nil(t, texts[i].GetResult(), "null element %d", i)
			case i%7 == 3:
				assert.Equal(t, int32(2), lengths[i].GetValue().GetI())
				st := status.FromProto(chars[i].GetError())
				assert.Equal(t, codes.Internal, st.Code())
				ex, ok := javaexception.FromStatus(st)
				require.True(t, ok, "element %d keeps the exception detail", i)
				assert.Equal(t, "java.lang.StringIndexOutOfBoundsException", ex.ClassName)
				assert.Equal(t, "ab", texts[i].GetText())
			default:
				assert.Equal(t, int32(len(utf16.Encode([]rune(want[i])))), lengths[i].GetValue().GetI())
				assert.Equal(t, uint32('0'+i%10), chars[i].GetValue().GetC())
				assert.Equal(t, want[i], texts[i].GetText(), "element %d", i)
			}
		}
		assert.Equal(t, nulls, resp.GetNullElements())

		assert.Zero(t, counted.live, "every local the seam hands out is deleted")
		assert.Equal(t, 2, counted.peak, "at most an element and its String are live at once")
		return nil
	})
	require.NoError(t, err)
}

func TestJavaStringTextKeepsSupplementaryCharacters(t *testing.T) {
	vm, err := testjvm.VM()
	require.NoError(t, err)

	require.NoError(t, vm.Do(func(env *jni.Env) error {
		for _, want := range []string{"", "plain", "a😀b", "日本", "a\x00b"} {
			str := newJavaString(t, env, want)
			got, err := javaStringText(env, str)
			env.DeleteLocalRef(&str.Object)
			require.NoError(t, err)
			assert.Equal(t, want, got)
		}
		// A lone high surrogate has no UTF-8 form: it becomes U+FFFD.
		lone, err := env.NewString([]uint16{'a', 0xD83D, 'b'})
		require.NoError(t, err)
		got, err := javaStringText(env, lone)
		env.DeleteLocalRef(&lone.Object)
		require.NoError(t, err)
		assert.Equal(t, "a\uFFFDb", got)
		return nil
	}))
}
