package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/AndroidGoLab/jni"
	"github.com/AndroidGoLab/jni-proxy/handlestore"
	"github.com/facebookincubator/go-belt"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

type cleanupLoggingEnv struct{ err error }

func (e cleanupLoggingEnv) Do(run func(*jni.Env) error) error {
	if e.err != nil {
		return e.err
	}
	return run(nil)
}

type cleanupLoggingHealth struct {
	healthpb.UnimplementedHealthServer
}

func (cleanupLoggingHealth) Check(_ context.Context, req *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	if req.Service == "unavailable" {
		return nil, status.Error(codes.Unavailable, "fixture handler error")
	}
	return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
}

func (cleanupLoggingHealth) Watch(*healthpb.HealthCheckRequest, healthpb.Health_WatchServer) error {
	return status.Error(codes.Unavailable, "fixture handler error")
}

type cleanupLoggingStats struct {
	stats.Handler
	ended chan struct{}
}

func (h cleanupLoggingStats) TagConn(ctx context.Context, info *stats.ConnTagInfo) context.Context {
	return belt.WithField(h.Handler.TagConn(ctx, info), "fixture", "transport")
}

func (h cleanupLoggingStats) HandleConn(ctx context.Context, event stats.ConnStats) {
	h.Handler.HandleConn(ctx, event)
	if _, ok := event.(*stats.ConnEnd); ok {
		close(h.ended)
	}
}

func TestCleanupWarningsFollowGRPCConnection(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"success", "original handler errors and connection release", "settlement error only"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			var output bytes.Buffer
			var vm cleanupLoggingEnv
			if name != "success" {
				vm.err = errors.New("fixture settlement failure")
			}
			handles := handlestore.New()
			statsHandler := cleanupLoggingStats{
				Handler: newCleanupLoggingStats(&output, &handlestore.ConnScopeHandler{VM: vm, Handles: handles}),
				ended:   make(chan struct{}),
			}
			server := grpc.NewServer(
				grpc.StatsHandler(statsHandler),
				grpc.UnaryInterceptor(handlestore.UnaryScopeInterceptor(vm, handles)),
				grpc.StreamInterceptor(handlestore.StreamScopeInterceptor(vm, handles)),
			)
			healthpb.RegisterHealthServer(server, cleanupLoggingHealth{})
			listener := bufconn.Listen(1 << 16)
			served := make(chan error, 1)
			go func() { served <- server.Serve(listener) }()
			t.Cleanup(func() {
				server.Stop()
				if err := <-served; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
					t.Error(err)
				}
			})
			conn, err := grpc.NewClient("passthrough:///cleanup-logging",
				grpc.WithTransportCredentials(insecure.NewCredentials()),
				grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
					return listener.DialContext(ctx)
				}),
			)
			require.NoError(t, err)
			defer conn.Close()
			client := healthpb.NewHealthClient(conn)
			var messages []string
			switch name {
			case "success":
				resp, err := client.Check(ctx, &healthpb.HealthCheckRequest{})
				require.NoError(t, err)
				require.Equal(t, healthpb.HealthCheckResponse_SERVING, resp.Status)
			case "original handler errors and connection release":
				_, err := client.Check(ctx, &healthpb.HealthCheckRequest{Service: "unavailable"})
				require.Equal(t, status.Error(codes.Unavailable, "fixture handler error"), err)
				stream, err := client.Watch(ctx, &healthpb.HealthCheckRequest{})
				require.NoError(t, err)
				_, err = stream.Recv()
				require.Equal(t, status.Error(codes.Unavailable, "fixture handler error"), err)
				messages = []string{"release call scope", "release stream scope", "release connection scope"}
			case "settlement error only":
				_, err := client.Check(ctx, &healthpb.HealthCheckRequest{})
				require.Equal(t, codes.Internal, status.Code(err))
				require.Contains(t, status.Convert(err).Message(), "fixture settlement failure")
				messages = []string{"release connection scope"}
			}
			require.NoError(t, conn.Close())
			select {
			case <-statsHandler.ended:
			case <-ctx.Done():
				t.Fatal("connection cleanup did not finish:", ctx.Err())
			}
			var lines []string
			if output.Len() != 0 {
				lines = strings.Split(strings.TrimSpace(output.String()), "\n")
			}
			require.Len(t, lines, len(messages), output.String())
			for i, message := range messages {
				require.Contains(t, lines[i], `msg="handlestore: `+message+`"`)
				require.Contains(t, lines[i], `level=warning`)
				require.Contains(t, lines[i], `error="fixture settlement failure"`)
				require.Contains(t, lines[i], `fixture=transport`)
				require.NotContains(t, lines[i], `func=`)
				require.NotContains(t, lines[i], `file=`)
			}
		})
	}
}
