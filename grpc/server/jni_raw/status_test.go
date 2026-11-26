package jni_raw

import (
	"errors"
	"fmt"
	"testing"

	"github.com/AndroidGoLab/jni"
	"github.com/AndroidGoLab/jni-proxy/javaexception"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestJNIStatusAttachesWrappedJavaException(t *testing.T) {
	err := fmt.Errorf("FindClass: %w", &jni.JavaException{ClassName: "java.lang.SecurityException", Message: "denied"})

	st := status.Convert(jniStatus(err))

	assert.Equal(t, codes.Internal, st.Code())
	assert.Equal(t, err.Error(), st.Message())
	got, ok := javaexception.FromStatus(st)
	require.True(t, ok)
	assert.Equal(t, javaexception.Exception{ClassName: "java.lang.SecurityException", Message: "denied"}, got)
}

func TestJNIStatusWithoutJavaExceptionHasNoDetail(t *testing.T) {
	st := status.Convert(jniStatus(errors.New("vm detached")))

	assert.Equal(t, codes.Internal, st.Code())
	assert.Equal(t, "vm detached", st.Message())
	_, ok := javaexception.FromStatus(st)
	assert.False(t, ok)
}
