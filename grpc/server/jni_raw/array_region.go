package jni_raw

import (
	"context"
	"fmt"
	"unsafe"

	"github.com/AndroidGoLab/jni"
	"github.com/AndroidGoLab/jni-proxy/jnistatus"
	pb "github.com/AndroidGoLab/jni-proxy/proto/jni_raw"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// primitiveArrayRegionValues holds the Go-side buffer of one primitive Java
// array region; exactly the slice matching the region's element type is set.
//
// Example: primitiveArrayRegionValues{floats: make([]float32, 3)} buffers a
// float[] region of three elements.
type primitiveArrayRegionValues struct {
	booleans []uint8
	bytes    []int8
	chars    []uint16
	shorts   []int16
	ints     []int32
	longs    []int64
	floats   []float32
	doubles  []float64
}

// len returns the number of buffered elements of elementType, or 0 for a
// non-primitive type.
//
// Example: values.len(pb.JType_FLOAT) is len(values.floats).
func (v primitiveArrayRegionValues) len(elementType pb.JType) int {
	switch elementType {
	case pb.JType_BOOLEAN:
		return len(v.booleans)
	case pb.JType_BYTE:
		return len(v.bytes)
	case pb.JType_CHAR:
		return len(v.chars)
	case pb.JType_SHORT:
		return len(v.shorts)
	case pb.JType_INT:
		return len(v.ints)
	case pb.JType_LONG:
		return len(v.longs)
	case pb.JType_FLOAT:
		return len(v.floats)
	case pb.JType_DOUBLE:
		return len(v.doubles)
	default:
		return 0
	}
}

// newPrimitiveArrayRegionValues converts wire JValues into a buffer for a
// SetArrayRegion write, rejecting values of another type or out of range.
//
// Example: newPrimitiveArrayRegionValues(pb.JType_BYTE, []*pb.JValue{{Value: &pb.JValue_B{B: -1}}})
// yields bytes == []int8{-1}.
func newPrimitiveArrayRegionValues(
	elementType pb.JType,
	elements []*pb.JValue,
) (primitiveArrayRegionValues, error) {
	var values primitiveArrayRegionValues

	switch elementType {
	case pb.JType_BOOLEAN:
		values.booleans = make([]uint8, len(elements))
		for idx, element := range elements {
			value, ok := element.GetValue().(*pb.JValue_Z)
			if !ok {
				return primitiveArrayRegionValues{}, arrayRegionValueError(idx, elementType)
			}
			if value.Z {
				values.booleans[idx] = 1
			}
		}
	case pb.JType_BYTE:
		values.bytes = make([]int8, len(elements))
		for idx, element := range elements {
			value, ok := element.GetValue().(*pb.JValue_B)
			if !ok {
				return primitiveArrayRegionValues{}, arrayRegionValueError(idx, elementType)
			}
			if value.B < -128 || value.B > 127 {
				return primitiveArrayRegionValues{}, fmt.Errorf("element %d for %s is out of byte range: %d", idx, elementType, value.B)
			}
			values.bytes[idx] = int8(value.B)
		}
	case pb.JType_CHAR:
		values.chars = make([]uint16, len(elements))
		for idx, element := range elements {
			value, ok := element.GetValue().(*pb.JValue_C)
			if !ok {
				return primitiveArrayRegionValues{}, arrayRegionValueError(idx, elementType)
			}
			if value.C > 65535 {
				return primitiveArrayRegionValues{}, fmt.Errorf("element %d for %s is out of char range: %d", idx, elementType, value.C)
			}
			values.chars[idx] = uint16(value.C)
		}
	case pb.JType_SHORT:
		values.shorts = make([]int16, len(elements))
		for idx, element := range elements {
			value, ok := element.GetValue().(*pb.JValue_S)
			if !ok {
				return primitiveArrayRegionValues{}, arrayRegionValueError(idx, elementType)
			}
			if value.S < -32768 || value.S > 32767 {
				return primitiveArrayRegionValues{}, fmt.Errorf("element %d for %s is out of short range: %d", idx, elementType, value.S)
			}
			values.shorts[idx] = int16(value.S)
		}
	case pb.JType_INT:
		values.ints = make([]int32, len(elements))
		for idx, element := range elements {
			value, ok := element.GetValue().(*pb.JValue_I)
			if !ok {
				return primitiveArrayRegionValues{}, arrayRegionValueError(idx, elementType)
			}
			values.ints[idx] = value.I
		}
	case pb.JType_LONG:
		values.longs = make([]int64, len(elements))
		for idx, element := range elements {
			value, ok := element.GetValue().(*pb.JValue_J)
			if !ok {
				return primitiveArrayRegionValues{}, arrayRegionValueError(idx, elementType)
			}
			values.longs[idx] = value.J
		}
	case pb.JType_FLOAT:
		values.floats = make([]float32, len(elements))
		for idx, element := range elements {
			value, ok := element.GetValue().(*pb.JValue_F)
			if !ok {
				return primitiveArrayRegionValues{}, arrayRegionValueError(idx, elementType)
			}
			values.floats[idx] = value.F
		}
	case pb.JType_DOUBLE:
		values.doubles = make([]float64, len(elements))
		for idx, element := range elements {
			value, ok := element.GetValue().(*pb.JValue_D)
			if !ok {
				return primitiveArrayRegionValues{}, arrayRegionValueError(idx, elementType)
			}
			values.doubles[idx] = value.D
		}
	default:
		return primitiveArrayRegionValues{}, fmt.Errorf("unsupported array element type %s", elementType)
	}

	return values, nil
}

// arrayRegionValueError reports that wire element idx is not of elementType.
//
// Example: arrayRegionValueError(0, pb.JType_BYTE) for an int JValue in a byte[] write.
func arrayRegionValueError(
	idx int,
	elementType pb.JType,
) error {
	return fmt.Errorf("element %d does not match array element type %s", idx, elementType)
}

// SetArrayRegion writes primitive elements into an array starting at start.
//
// Example: SetArrayRegion(ctx, &pb.SetArrayRegionRequest{ArrayHandle: h, ElementType: pb.JType_INT, Elements: vs}).
//
// TODO(array-type-check): check the array's element type (IsInstanceOf, as
// GetArrayRegion does) before writing; ART aborts the whole service on a
// wrong-typed handle.
func (s *Server) SetArrayRegion(
	ctx context.Context,
	req *pb.SetArrayRegionRequest,
) (*pb.SetArrayRegionResponse, error) {
	obj, err := s.requireObject(ctx, req.GetArrayHandle())
	if err != nil {
		return nil, err
	}
	if req.GetStart() < 0 {
		return nil, status.Errorf(codes.InvalidArgument, "start must be non-negative")
	}
	values, err := newPrimitiveArrayRegionValues(req.GetElementType(), req.GetElements())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%v", err)
	}
	if values.len(req.GetElementType()) == 0 {
		return &pb.SetArrayRegionResponse{}, nil
	}

	// The closure runs on the JNI thread and copies values into the array.
	//
	// Example: writes ints [1, 2] at start 0 of an int[].
	if err := s.withEnv(func(env *jni.Env) error {
		setPrimitiveArrayRegion(env, obj, req.GetStart(), req.GetElementType(), values)
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	return &pb.SetArrayRegionResponse{}, nil
}

// setPrimitiveArrayRegion copies a non-empty values buffer into the Java
// array obj at start with the Set<T>ArrayRegion matching elementType.
//
// Example: setPrimitiveArrayRegion(env, obj, 0, pb.JType_INT, values) writes values.ints.
func setPrimitiveArrayRegion(
	env *jni.Env,
	obj *jni.Object,
	start int32,
	elementType pb.JType,
	values primitiveArrayRegionValues,
) {
	switch elementType {
	case pb.JType_BOOLEAN:
		env.SetBooleanArrayRegion((*jni.BooleanArray)(unsafe.Pointer(obj)), start, int32(len(values.booleans)), unsafe.Pointer(&values.booleans[0]))
	case pb.JType_BYTE:
		env.SetByteArrayRegion((*jni.ByteArray)(unsafe.Pointer(obj)), start, int32(len(values.bytes)), unsafe.Pointer(&values.bytes[0]))
	case pb.JType_CHAR:
		env.SetCharArrayRegion((*jni.CharArray)(unsafe.Pointer(obj)), start, int32(len(values.chars)), unsafe.Pointer(&values.chars[0]))
	case pb.JType_SHORT:
		env.SetShortArrayRegion((*jni.ShortArray)(unsafe.Pointer(obj)), start, int32(len(values.shorts)), unsafe.Pointer(&values.shorts[0]))
	case pb.JType_INT:
		env.SetIntArrayRegion((*jni.IntArray)(unsafe.Pointer(obj)), start, int32(len(values.ints)), unsafe.Pointer(&values.ints[0]))
	case pb.JType_LONG:
		env.SetLongArrayRegion((*jni.LongArray)(unsafe.Pointer(obj)), start, int32(len(values.longs)), unsafe.Pointer(&values.longs[0]))
	case pb.JType_FLOAT:
		env.SetFloatArrayRegion((*jni.FloatArray)(unsafe.Pointer(obj)), start, int32(len(values.floats)), unsafe.Pointer(&values.floats[0]))
	case pb.JType_DOUBLE:
		env.SetDoubleArrayRegion((*jni.DoubleArray)(unsafe.Pointer(obj)), start, int32(len(values.doubles)), unsafe.Pointer(&values.doubles[0]))
	}
}

// primitiveArrayDescriptor returns the JNI class descriptor of a primitive
// array of elementType, used to check an array handle's type before a read.
//
// Example: primitiveArrayDescriptor(pb.JType_FLOAT) returns "[F".
func primitiveArrayDescriptor(elementType pb.JType) (string, error) {
	switch elementType {
	case pb.JType_BOOLEAN:
		return "[Z", nil
	case pb.JType_BYTE:
		return "[B", nil
	case pb.JType_CHAR:
		return "[C", nil
	case pb.JType_SHORT:
		return "[S", nil
	case pb.JType_INT:
		return "[I", nil
	case pb.JType_LONG:
		return "[J", nil
	case pb.JType_FLOAT:
		return "[F", nil
	case pb.JType_DOUBLE:
		return "[D", nil
	default:
		return "", fmt.Errorf("unsupported array element type %s", elementType)
	}
}

// newPrimitiveArrayRegionBuffer allocates a zeroed buffer of length elements
// of elementType for a GetArrayRegion read.
//
// Example: newPrimitiveArrayRegionBuffer(pb.JType_FLOAT, 3) sets floats to three zeros.
func newPrimitiveArrayRegionBuffer(
	elementType pb.JType,
	length int32,
) (primitiveArrayRegionValues, error) {
	var values primitiveArrayRegionValues
	switch elementType {
	case pb.JType_BOOLEAN:
		values.booleans = make([]uint8, length)
	case pb.JType_BYTE:
		values.bytes = make([]int8, length)
	case pb.JType_CHAR:
		values.chars = make([]uint16, length)
	case pb.JType_SHORT:
		values.shorts = make([]int16, length)
	case pb.JType_INT:
		values.ints = make([]int32, length)
	case pb.JType_LONG:
		values.longs = make([]int64, length)
	case pb.JType_FLOAT:
		values.floats = make([]float32, length)
	case pb.JType_DOUBLE:
		values.doubles = make([]float64, length)
	default:
		return primitiveArrayRegionValues{}, fmt.Errorf("unsupported array element type %s", elementType)
	}
	return values, nil
}

// jValues converts the buffered elements of elementType into wire JValues.
//
// Example: primitiveArrayRegionValues{floats: []float32{9.81}}.jValues(pb.JType_FLOAT)
// returns one JValue_F{F: 9.81}.
func (v primitiveArrayRegionValues) jValues(elementType pb.JType) []*pb.JValue {
	out := make([]*pb.JValue, 0, v.len(elementType))
	switch elementType {
	case pb.JType_BOOLEAN:
		for _, value := range v.booleans {
			out = append(out, &pb.JValue{Value: &pb.JValue_Z{Z: value != 0}})
		}
	case pb.JType_BYTE:
		for _, value := range v.bytes {
			out = append(out, &pb.JValue{Value: &pb.JValue_B{B: int32(value)}})
		}
	case pb.JType_CHAR:
		for _, value := range v.chars {
			out = append(out, &pb.JValue{Value: &pb.JValue_C{C: uint32(value)}})
		}
	case pb.JType_SHORT:
		for _, value := range v.shorts {
			out = append(out, &pb.JValue{Value: &pb.JValue_S{S: int32(value)}})
		}
	case pb.JType_INT:
		for _, value := range v.ints {
			out = append(out, &pb.JValue{Value: &pb.JValue_I{I: value}})
		}
	case pb.JType_LONG:
		for _, value := range v.longs {
			out = append(out, &pb.JValue{Value: &pb.JValue_J{J: value}})
		}
	case pb.JType_FLOAT:
		for _, value := range v.floats {
			out = append(out, &pb.JValue{Value: &pb.JValue_F{F: value}})
		}
	case pb.JType_DOUBLE:
		for _, value := range v.doubles {
			out = append(out, &pb.JValue{Value: &pb.JValue_D{D: value}})
		}
	}
	return out
}

// checkArrayRegionBounds reports whether [start, start+length) lies within
// an array of arrayLength elements, so JNI never raises
// ArrayIndexOutOfBoundsException for a region read.
//
// Example: checkArrayRegionBounds(0, 3, 3) is nil; checkArrayRegionBounds(1, 3, 3) is an error.
func checkArrayRegionBounds(
	start int32,
	length int32,
	arrayLength int32,
) error {
	if int64(start)+int64(length) > int64(arrayLength) {
		return fmt.Errorf("region [%d, %d) exceeds array length %d", start, int64(start)+int64(length), arrayLength)
	}
	return nil
}

// GetArrayRegion reads length primitive elements of an array from start.
// It checks that the handle is an array of the requested element type and
// that the region is in bounds before allocating the result buffer.
//
// Example: GetArrayRegion(ctx, &pb.GetArrayRegionRequest{ArrayHandle: h, ElementType: pb.JType_FLOAT, Length: 3})
// reads SensorEvent.values.
func (s *Server) GetArrayRegion(
	ctx context.Context,
	req *pb.GetArrayRegionRequest,
) (*pb.GetArrayRegionResponse, error) {
	obj, err := s.requireObject(ctx, req.GetArrayHandle())
	if err != nil {
		return nil, err
	}
	if req.GetStart() < 0 {
		return nil, status.Errorf(codes.InvalidArgument, "start must be non-negative")
	}
	if req.GetLength() < 0 {
		return nil, status.Errorf(codes.InvalidArgument, "length must be non-negative")
	}
	elementType := req.GetElementType()
	descriptor, err := primitiveArrayDescriptor(elementType)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%v", err)
	}

	var (
		values    primitiveArrayRegionValues
		rejectErr error
	)
	// The closure runs on the JNI thread: it checks the array type, then the
	// bounds, and only then allocates and reads. A request it rejects sets
	// rejectErr; a JNI failure returns an error.
	//
	// Example: a float[] handle with ElementType INT sets rejectErr to InvalidArgument.
	if err := s.withEnv(func(env *jni.Env) error {
		arrayClass, err := env.FindClass(descriptor)
		if err != nil {
			return fmt.Errorf("FindClass(%s): %w", descriptor, err)
		}
		isArray := env.IsInstanceOf(obj, arrayClass)
		env.DeleteLocalRef(&arrayClass.Object)
		if !isArray {
			rejectErr = status.Errorf(codes.InvalidArgument, "array handle is not a %s[]", elementType)
			return nil
		}

		arrayLength := env.GetArrayLength((*jni.Array)(unsafe.Pointer(obj)))
		if boundsErr := checkArrayRegionBounds(req.GetStart(), req.GetLength(), arrayLength); boundsErr != nil {
			rejectErr = status.Errorf(codes.OutOfRange, "%v", boundsErr)
			return nil
		}

		values, err = newPrimitiveArrayRegionBuffer(elementType, req.GetLength())
		if err != nil {
			return err
		}
		if req.GetLength() > 0 {
			getPrimitiveArrayRegion(env, obj, req.GetStart(), elementType, values)
		}
		return nil
	}); err != nil {
		return nil, jnistatus.FromError(err)
	}
	if rejectErr != nil {
		return nil, rejectErr
	}
	return &pb.GetArrayRegionResponse{Elements: values.jValues(elementType)}, nil
}

// getPrimitiveArrayRegion copies [start, start+len(buffer)) of the Java array
// obj into a non-empty values buffer with the Get<T>ArrayRegion matching
// elementType.
//
// Example: getPrimitiveArrayRegion(env, obj, 0, pb.JType_FLOAT, values) fills values.floats.
func getPrimitiveArrayRegion(
	env *jni.Env,
	obj *jni.Object,
	start int32,
	elementType pb.JType,
	values primitiveArrayRegionValues,
) {
	switch elementType {
	case pb.JType_BOOLEAN:
		env.GetBooleanArrayRegion((*jni.BooleanArray)(unsafe.Pointer(obj)), start, int32(len(values.booleans)), unsafe.Pointer(&values.booleans[0]))
	case pb.JType_BYTE:
		env.GetByteArrayRegion((*jni.ByteArray)(unsafe.Pointer(obj)), start, int32(len(values.bytes)), unsafe.Pointer(&values.bytes[0]))
	case pb.JType_CHAR:
		env.GetCharArrayRegion((*jni.CharArray)(unsafe.Pointer(obj)), start, int32(len(values.chars)), unsafe.Pointer(&values.chars[0]))
	case pb.JType_SHORT:
		env.GetShortArrayRegion((*jni.ShortArray)(unsafe.Pointer(obj)), start, int32(len(values.shorts)), unsafe.Pointer(&values.shorts[0]))
	case pb.JType_INT:
		env.GetIntArrayRegion((*jni.IntArray)(unsafe.Pointer(obj)), start, int32(len(values.ints)), unsafe.Pointer(&values.ints[0]))
	case pb.JType_LONG:
		env.GetLongArrayRegion((*jni.LongArray)(unsafe.Pointer(obj)), start, int32(len(values.longs)), unsafe.Pointer(&values.longs[0]))
	case pb.JType_FLOAT:
		env.GetFloatArrayRegion((*jni.FloatArray)(unsafe.Pointer(obj)), start, int32(len(values.floats)), unsafe.Pointer(&values.floats[0]))
	case pb.JType_DOUBLE:
		env.GetDoubleArrayRegion((*jni.DoubleArray)(unsafe.Pointer(obj)), start, int32(len(values.doubles)), unsafe.Pointer(&values.doubles[0]))
	}
}
