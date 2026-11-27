package main

import (
	"fmt"
	"time"

	handlepb "github.com/AndroidGoLab/jni-proxy/proto/handlestore"
	ospb "github.com/AndroidGoLab/jni-proxy/proto/os"
	"github.com/spf13/cobra"
)

// handleChurnCalls is the --calls flag of `debug handle-churn`.
var handleChurnCalls int

// debugCmd groups commands that check the service's own behaviour rather
// than call an Android API.
//
// Example: jnicli debug handle-churn --calls 500.
var debugCmd = &cobra.Command{
	Use:   "debug",
	Short: "Service self-checks",
}

// handleChurnResult is what `debug handle-churn` prints.
//
// Example: {"calls":500,"distinct_handles":500,"null_results":0,"release_failures":0,"elapsed":"1.2s"}.
type handleChurnResult struct {
	Calls           int    `json:"calls"`
	DistinctHandles int    `json:"distinct_handles"`
	NullResults     int    `json:"null_results"`
	ReleaseFailures int    `json:"release_failures"`
	Elapsed         string `json:"elapsed"`
}

// debugHandleChurnCmd repeatedly gets an object handle from a generated
// server and releases it, so the service's JNI global-reference count can
// be compared before and after (e.g. with `kill -3` on the service): it
// must not grow with --calls. It uses the cheapest object-returning
// generated RPC, VibratorManager.getDefaultVibrator.
//
// Example: jnicli --profile pixel8pro debug handle-churn --calls 500.
var debugHandleChurnCmd = &cobra.Command{
	Use:   "handle-churn",
	Short: "Get and release a generated-server object handle --calls times",
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := requestContext(cmd)
		defer cancel()
		vibrators := ospb.NewVibratorManagerServiceClient(grpcConn)
		handles := handlepb.NewHandleStoreServiceClient(grpcConn)

		res := handleChurnResult{Calls: handleChurnCalls}
		seen := make(map[int64]struct{}, handleChurnCalls)
		start := time.Now()
		for range handleChurnCalls {
			resp, err := vibrators.GetDefaultVibrator(ctx, &ospb.GetDefaultVibratorRequest{})
			if err != nil {
				return fmt.Errorf("GetDefaultVibrator: %w", err)
			}
			handle := resp.GetResult()
			if handle == 0 {
				res.NullResults++
				continue
			}
			seen[handle] = struct{}{}
			if _, err := handles.ReleaseHandle(ctx, &handlepb.ReleaseHandleRequest{Handle: handle}); err != nil {
				res.ReleaseFailures++
			}
		}
		res.DistinctHandles = len(seen)
		res.Elapsed = time.Since(start).Round(time.Millisecond).String()
		return printResult(res)
	},
}

// init registers `debug handle-churn` and its flag.
//
// Example: runs at program start.
func init() {
	debugHandleChurnCmd.Flags().IntVar(&handleChurnCalls, "calls", 200, "number of get-and-release round trips")
	debugCmd.AddCommand(debugHandleChurnCmd)
	rootCmd.AddCommand(debugCmd)
}
