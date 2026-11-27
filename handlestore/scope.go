package handlestore

import "context"

// Scope owns a set of handles that are released together, and records the
// handles it borrowed.
//
// A connection scope owns handles returned by committed unary calls; a
// call or stream scope commits to it or is released on its own. Releasing
// a scope drops its handles at once (later lookups find nothing), but a
// reference another scope borrowed is deleted only once that scope is
// released, so a handler still running after its connection ended keeps
// the objects it already looked up. All fields are guarded by the mutex of
// the HandleStore that created the scope.
//
// Example: a unary call's handles move to its connection scope when the
// call succeeds and are released with the connection.
type Scope struct {
	// parent is the scope CommitScope moves handles to; nil for a root.
	parent  *Scope
	handles map[int64]struct{}
	// borrowed holds every handle Borrow returned to this scope, once.
	borrowed map[int64]struct{}
	// released rejects new Puts and Borrows; set once by ReleaseScope or
	// CommitScope.
	released bool
}

// add records handle as owned by s. The caller holds the store mutex.
//
// Example: insert calls add after storing a new global reference.
func (s *Scope) add(handle int64) {
	if s.handles == nil {
		s.handles = make(map[int64]struct{})
	}
	s.handles[handle] = struct{}{}
}

// scopeKey is the context key under which WithScope stores a *Scope.
//
// Example: ScopeFrom reads ctx.Value(scopeKey{}).
type scopeKey struct{}

// WithScope returns a context that carries scope.
//
// Example: the scope interceptors pass WithScope(ctx, callScope) to the
// handler.
func WithScope(
	ctx context.Context,
	scope *Scope,
) context.Context {
	return context.WithValue(ctx, scopeKey{}, scope)
}

// ScopeFrom returns the scope carried by ctx. It panics when ctx carries
// none: every RPC served with ConnScopeHandler and the scope interceptors
// installed carries one, so a missing scope is a wiring bug, not a state to
// recover from by creating handles nobody releases.
//
// Example: a handler stores its result with
// Handles.Put(env, obj, handlestore.ScopeFrom(ctx)).
func ScopeFrom(ctx context.Context) *Scope {
	scope, ok := ctx.Value(scopeKey{}).(*Scope)
	if !ok {
		panic("handlestore: context carries no handle scope; install ConnScopeHandler and the scope interceptors")
	}
	return scope
}
