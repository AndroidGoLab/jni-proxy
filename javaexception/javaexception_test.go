package javaexception

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestFromStatusRoundTripsErrorInfo checks ErrorInfo survives a status round trip.
//
// Example: SecurityException/"denied" decodes back unchanged.
func TestFromStatusRoundTripsErrorInfo(t *testing.T) {
	st, err := status.New(codes.Internal, "boom").WithDetails(ErrorInfo("java.lang.SecurityException", "denied"))
	require.NoError(t, err)

	got, ok := FromStatus(status.Convert(st.Err()))

	require.True(t, ok)
	assert.Equal(t, Exception{ClassName: "java.lang.SecurityException", Message: "denied"}, got)
}

// TestFromStatusIgnoresForeignErrorInfo checks other domains are not decoded.
//
// Example: domain example.com yields ok=false.
func TestFromStatusIgnoresForeignErrorInfo(t *testing.T) {
	st, err := status.New(codes.Internal, "boom").WithDetails(&errdetails.ErrorInfo{Reason: Reason, Domain: "example.com"})
	require.NoError(t, err)

	_, ok := FromStatus(st)

	assert.False(t, ok)
}

// TestFromStatusWithoutDetails checks statuses without details and nil.
//
// Example: a plain Internal status yields ok=false.
func TestFromStatusWithoutDetails(t *testing.T) {
	_, ok := FromStatus(status.New(codes.Internal, "boom"))
	assert.False(t, ok)

	_, ok = FromStatus(nil)
	assert.False(t, ok)
}
