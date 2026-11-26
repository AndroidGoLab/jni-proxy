package jni_raw

import (
	"testing"

	pb "github.com/AndroidGoLab/jni-proxy/proto/jni_raw"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrimitiveArrayRegionValuesConvertsByteValues(t *testing.T) {
	values, err := newPrimitiveArrayRegionValues(pb.JType_BYTE, []*pb.JValue{
		{Value: &pb.JValue_B{B: 1}},
		{Value: &pb.JValue_B{B: -128}},
		{Value: &pb.JValue_B{B: -1}},
	})

	require.NoError(t, err)
	assert.Equal(t, []int8{1, -128, -1}, values.bytes)
}

func TestPrimitiveArrayRegionValuesRejectsMismatchedByteValue(t *testing.T) {
	values, err := newPrimitiveArrayRegionValues(pb.JType_BYTE, []*pb.JValue{
		{Value: &pb.JValue_I{I: 1}},
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "element 0")
	assert.Empty(t, values.bytes)
}

func TestPrimitiveArrayRegionBufferAllocatesRequestedLength(t *testing.T) {
	values, err := newPrimitiveArrayRegionBuffer(pb.JType_FLOAT, 3)

	require.NoError(t, err)
	assert.Len(t, values.floats, 3)
	assert.Equal(t, 3, values.len(pb.JType_FLOAT))
}

func TestPrimitiveArrayRegionBufferRejectsObjectType(t *testing.T) {
	_, err := newPrimitiveArrayRegionBuffer(pb.JType_OBJECT, 1)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported array element type")
}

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

func TestCheckArrayRegionBounds(t *testing.T) {
	require.NoError(t, checkArrayRegionBounds(0, 3, 3))
	require.NoError(t, checkArrayRegionBounds(3, 0, 3))
	require.Error(t, checkArrayRegionBounds(1, 3, 3))
	require.Error(t, checkArrayRegionBounds(1<<30, 1<<30, 3))
}
