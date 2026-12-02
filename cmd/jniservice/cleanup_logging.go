package main

import (
	"context"
	"io"

	"github.com/AndroidGoLab/jni-proxy/handlestore"
	"github.com/facebookincubator/go-belt"
	"github.com/facebookincubator/go-belt/tool/logger"
	beltlogrus "github.com/facebookincubator/go-belt/tool/logger/implementation/logrus"
	"github.com/facebookincubator/go-belt/tool/logger/types"
	"github.com/sirupsen/logrus"
	"google.golang.org/grpc/stats"
)

// cleanupLoggingStatsHandler keeps the service tools at the connection boundary
// so both RPC cleanup and connection teardown can log from their own contexts.
//
// Example: install it with grpc.StatsHandler alongside the scope interceptors.
type cleanupLoggingStatsHandler struct {
	*handlestore.ConnScopeHandler
	tools *belt.Belt
}

// newCleanupLoggingStats binds a private logger to the selected service writer.
// The Info threshold and absence of caller metadata match the prior warnings.
//
// Example: call with os.Stderr after APK mode has selected its log file.
func newCleanupLoggingStats(
	output io.Writer,
	scopes *handlestore.ConnScopeHandler,
) *cleanupLoggingStatsHandler {
	sink := logrus.New()
	sink.SetOutput(output)
	sink.SetLevel(logrus.InfoLevel)
	sink.SetFormatter(&logrus.TextFormatter{DisableColors: true})
	tools := logger.BeltWithLogger(belt.New(), beltlogrus.New(sink, types.OptionGetCallerFunc(nil)))
	return &cleanupLoggingStatsHandler{ConnScopeHandler: scopes, tools: tools}
}

// TagConn seeds the transport context before the scope handler adds its root
// scope. gRPC derives both connection events and server RPCs from that context.
//
// Example: ConnEnd can still log after the last RPC has returned.
func (h *cleanupLoggingStatsHandler) TagConn(
	ctx context.Context,
	info *stats.ConnTagInfo,
) context.Context {
	return h.ConnScopeHandler.TagConn(belt.CtxWithBelt(ctx, h.tools), info)
}
