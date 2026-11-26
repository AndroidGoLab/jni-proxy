// Package javaexception defines the gRPC wire contract that carries a Java
// exception thrown by a proxied JNI call from jni-proxy servers to clients.
//
// Servers attach ErrorInfo to the status; clients read it back with FromStatus
// instead of parsing status message text.
package javaexception

import (
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/status"
)

const (
	// Domain is the ErrorInfo domain of jni-proxy Java exceptions.
	Domain = "github.com/AndroidGoLab/jni-proxy"
	// Reason is the ErrorInfo reason of jni-proxy Java exceptions.
	Reason = "JAVA_EXCEPTION"
	// MetadataClassName is the ErrorInfo metadata key holding the
	// fully qualified Java exception class name.
	MetadataClassName = "className"
	// MetadataMessage is the ErrorInfo metadata key holding the
	// exception's getMessage() text.
	MetadataMessage = "message"
)

// Exception is a Java exception decoded from a gRPC status.
type Exception struct {
	ClassName string
	Message   string
}

// ErrorInfo builds the status detail describing a Java exception.
//
// Example: ErrorInfo("java.lang.SecurityException", "denied").
func ErrorInfo(className, message string) *errdetails.ErrorInfo {
	return &errdetails.ErrorInfo{
		Reason: Reason,
		Domain: Domain,
		Metadata: map[string]string{
			MetadataClassName: className,
			MetadataMessage:   message,
		},
	}
}

// FromStatus returns the Java exception carried by st, if any.
func FromStatus(st *status.Status) (Exception, bool) {
	if st == nil {
		return Exception{}, false
	}
	for _, detail := range st.Details() {
		info, ok := detail.(*errdetails.ErrorInfo)
		if !ok || info.GetDomain() != Domain || info.GetReason() != Reason {
			continue
		}
		return Exception{
			ClassName: info.GetMetadata()[MetadataClassName],
			Message:   info.GetMetadata()[MetadataMessage],
		}, true
	}
	return Exception{}, false
}
