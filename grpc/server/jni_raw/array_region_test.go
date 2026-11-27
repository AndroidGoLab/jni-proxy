package jni_raw

import (
	"testing"

	pb "github.com/AndroidGoLab/jni-proxy/proto/jni_raw"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPrimitiveArrayRegionValuesConvertsByteValues checks byte JValues become int8s.
//
// Example: B=-128 converts to int8(-128).
func TestPrimitiveArrayRegionValuesConvertsByteValues(t *testing.T) {
	values, err := newPrimitiveArrayRegionValues(pb.JType_BYTE, []*pb.JValue{
		{Value: &pb.JValue_B{B: 1}},
		{Value: &pb.JValue_B{B: -128}},
		{Value: &pb.JValue_B{B: -1}},
	})

	require.NoError(t, err)
	assert.Equal(t, []int8{1, -128, -1}, values.bytes)
}

// TestPrimitiveArrayRegionValuesRejectsMismatchedByteValue checks a type mismatch names the element.
//
// Example: an int JValue in a byte[] write fails at element 0.
func TestPrimitiveArrayRegionValuesRejectsMismatchedByteValue(t *testing.T) {
	values, err := newPrimitiveArrayRegionValues(pb.JType_BYTE, []*pb.JValue{
		{Value: &pb.JValue_I{I: 1}},
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "element 0")
	assert.Empty(t, values.bytes)
}

// TestPrimitiveArrayRegionBufferAllocatesRequestedLength checks the read buffer size.
//
// Example: a float[] region of 3 allocates three floats.
func TestPrimitiveArrayRegionBufferAllocatesRequestedLength(t *testing.T) {
	values, err := newPrimitiveArrayRegionBuffer(pb.JType_FLOAT, 3)

	require.NoError(t, err)
	assert.Len(t, values.floats, 3)
	assert.Equal(t, 3, values.len(pb.JType_FLOAT))
}

// TestPrimitiveArrayRegionBufferRejectsObjectType checks non-primitive element types fail.
//
// Example: JType_OBJECT is unsupported.
func TestPrimitiveArrayRegionBufferRejectsObjectType(t *testing.T) {
	_, err := newPrimitiveArrayRegionBuffer(pb.JType_OBJECT, 1)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported array element type")
}

// TestPrimitiveArrayRegionValuesRoundTripThroughJValues checks wire values survive buffer conversion.
//
// Example: F=9.81 round-trips as F=9.81.
func TestPrimitiveArrayRegionValuesRoundTripThroughJValues(t *testing.T) {
	cases := map[pb.JType][]*pb.JValue{
		pb.JType_BOOLEAN: {{Value: &pb.JValue_Z{Z: true}}, {Value: &pb.JValue_Z{Z: false}}},
		pb.JType_BYTE:    {{Value: &pb.JValue_B{B: -128}}, {Value: &pb.JValue_B{B: 127}}},
		pb.JType_CHAR:    {{Value: &pb.JValue_C{C: 65535}}},
		pb.JType_SHORT:   {{Value: &pb.JValue_S{S: -32768}}},
		pb.JType_INT:     {{Value: &pb.JValue_I{I: -7}}},
		pb.JType_LONG:    {{Value: &pb.JValue_J{J: 1 << 40}}},
		pb.JType_FLOAT:   {{Value: &pb.JValue_F{F: 9.81}}, {Value: &pb.JValue_F{F: -0.5}}},
		pb.JType_DOUBLE:  {{Value: &pb.JValue_D{D: 3.5}}},
	}
	for elementType, elements := range cases {
		// Subtest: one element type's values round-trip unchanged.
		//
		// Example: the FLOAT case checks 9.81 and -0.5.
		t.Run(elementType.String(), func(t *testing.T) {
			values, err := newPrimitiveArrayRegionValues(elementType, elements)
			require.NoError(t, err)

			got := values.jValues(elementType)

			require.Len(t, got, len(elements))
			for idx := range elements {
				assert.Equal(t, elements[idx].GetValue(), got[idx].GetValue())
			}
		})
	}
}

// TestCheckArrayRegionBounds checks region bounds, including int32 overflow.
//
// Example: [1, 4) exceeds a length-3 array.
func TestCheckArrayRegionBounds(t *testing.T) {
	require.NoError(t, checkArrayRegionBounds(0, 3, 3))
	require.NoError(t, checkArrayRegionBounds(3, 0, 3))
	require.Error(t, checkArrayRegionBounds(1, 3, 3))
	require.Error(t, checkArrayRegionBounds(1<<30, 1<<30, 3))
}

// TestPrimitiveArrayDescriptor checks the JNI array descriptor per element type.
//
// Example: JType_FLOAT maps to "[F".
func TestPrimitiveArrayDescriptor(t *testing.T) {
	for elementType, want := range map[pb.JType]string{
		pb.JType_BOOLEAN: "[Z",
		pb.JType_BYTE:    "[B",
		pb.JType_CHAR:    "[C",
		pb.JType_SHORT:   "[S",
		pb.JType_INT:     "[I",
		pb.JType_LONG:    "[J",
		pb.JType_FLOAT:   "[F",
		pb.JType_DOUBLE:  "[D",
	} {
		got, err := primitiveArrayDescriptor(elementType)
		require.NoError(t, err, elementType.String())
		assert.Equal(t, want, got, elementType.String())
	}

	_, err := primitiveArrayDescriptor(pb.JType_OBJECT)
	require.Error(t, err)
}
