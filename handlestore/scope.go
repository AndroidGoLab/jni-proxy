package handlestore

import "context"

// Scope owns a set of handles that are released together.
//
// Scopes nest: a connection scope owns handles returned by committed unary
// calls; a call or stream scope is its child. The handle set and closed
// flag are guarded by the mutex of the HandleStore the scope is used with.
//
// Example: a unary call's handles move to its connection scope when the
// call succeeds and are released with the connection.
type Scope struct {
	parent  *Scope
	handles map[int64]struct{}
	closed  bool
}

// ServiceScope owns handles that live as long as the service, such as the
// application Context and ClassLoader stored at startup. It is never
// released.
var ServiceScope = NewScope(nil)

// NewScope creates an open scope. CommitScope moves its handles to parent;
// a nil parent makes CommitScope release them.
func NewScope(parent *Scope) *Scope {
	return &Scope{parent: parent}
}

func (s *Scope) add(handle int64) {
	if s.handles == nil {
		s.handles = make(map[int64]struct{})
	}
	s.handles[handle] = struct{}{}
}

type scopeKey struct{}

// WithScope returns a context that carries scope.
func WithScope(ctx context.Context, scope *Scope) context.Context {
	return context.WithValue(ctx, scopeKey{}, scope)
}

// ScopeFrom returns the scope carried by ctx. Every RPC served by
// jniservice carries one; a missing scope is a wiring bug, so ScopeFrom
// panics instead of silently creating handles nobody releases.
func ScopeFrom(ctx context.Context) *Scope {
	scope, ok := ctx.Value(scopeKey{}).(*Scope)
	if !ok {
		panic("handlestore: context carries no handle scope")
	}
	return scope
}
