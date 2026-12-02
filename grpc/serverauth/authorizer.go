// Package serverauth defines the authorization decision shared by gRPC server call paths.
package serverauth

import "context"

// Authorizer decides whether the caller in a context may invoke a gRPC method.
// Transport interceptors and compound RPCs own when to ask for that decision.
//
// Example: a Batch checks each distinct operation method with its service authorizer.
type Authorizer interface {
	// Authorize returns nil for an allowed invocation or the status for a denial or check failure.
	//
	// Example: auth.Authorize(ctx, info.FullMethod) checks a unary call.
	Authorize(
		ctx context.Context,
		fullMethod string,
	) error
}
