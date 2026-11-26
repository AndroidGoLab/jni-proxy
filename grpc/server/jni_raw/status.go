package jni_raw

import (
	"errors"

	"github.com/AndroidGoLab/jni"
	"github.com/AndroidGoLab/jni-proxy/javaexception"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// jniStatus converts an error from a JNI call into a codes.Internal status.
// A *jni.JavaException anywhere in the chain is attached as a
// javaexception.ErrorInfo detail; the message text is err.Error() either way.
func jniStatus(err error) error {
	st := status.New(codes.Internal, err.Error())
	var je *jni.JavaException
	if !errors.As(err, &je) {
		return st.Err()
	}
	withDetails, detailErr := st.WithDetails(javaexception.ErrorInfo(je.ClassName, je.Message))
	if detailErr != nil {
		panic(detailErr) // ErrorInfo always marshals.
	}
	return withDetails.Err()
}
