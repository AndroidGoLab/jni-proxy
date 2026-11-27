package jni_raw

import (
	"context"
	"testing"

	"github.com/AndroidGoLab/jni-proxy/handlestore"
	pb "github.com/AndroidGoLab/jni-proxy/proto/jni_raw"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestGetAppContextZeroHandleReturnsFailedPrecondition(t *testing.T) {
	_, err := (&Server{Handles: handlestore.New()}).GetAppContext(
		context.Background(),
		&pb.GetAppContextRequest{},
	)

	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

func TestGetAppContextMissingStoredHandleReturnsNotFound(t *testing.T) {
	handles := handlestore.New()
	ctx := handlestore.WithScope(context.Background(), handles.NewScope(nil))
	_, err := (&Server{
		AppContextHandle: 1,
		Handles:          handles,
	}).GetAppContext(ctx, &pb.GetAppContextRequest{})

	require.Error(t, err)
	assert.Equal(t, codes.NotFound, status.Code(err))
}
