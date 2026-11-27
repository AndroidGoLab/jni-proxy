// Package jnistatus converts errors from JNI calls into gRPC statuses that
// carry a thrown Java exception as a structured detail, so clients can
// classify it without parsing message text. It is the single server-side
// producer of the javaexception wire contract, used by the jni_raw server
// and every grpcgen-generated server.
package jnistatus

import (
	"errors"

	"github.com/AndroidGoLab/jni"
	"github.com/AndroidGoLab/jni-proxy/javaexception"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// FromError converts an error from a JNI call into a codes.Internal status
// whose message is err.Error(). A *jni.JavaException anywhere in the chain
// is attached as a javaexception.ErrorInfo detail.
//
// Example: return nil, jnistatus.FromError(fmt.Errorf("FindClass: %w", err)).
func FromError(err error) error {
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
