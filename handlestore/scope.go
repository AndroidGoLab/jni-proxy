package handlestore

import "context"

// scopeState is the lifecycle of a Scope: open, then closed (no new
// handles; release deferred while children are open), then released.
//
// Example: ReleaseScope moves an open scope with no children straight
// through closed to released.
type scopeState int

const (
	// scopeOpen accepts Puts and borrows.
	scopeOpen scopeState = iota
	// scopeClosed rejects Puts and waits for its open children.
	scopeClosed
	// scopeReleased has dropped its handles and returned its borrows.
	scopeReleased
)

// Scope owns a set of handles that are released together.
//
// Scopes nest: a connection scope owns handles returned by committed unary
// calls; a call or stream scope is its child. A scope whose children are
// still open defers deleting its references until the last child settles,
// so a handler running after its connection ended keeps the handles it
// already looked up. A scope also records the handles of other scopes it
// looked up (borrowed) and returns them when it settles. All fields are
// guarded by the mutex of the HandleStore that created the scope.
//
// Example: a unary call's handles move to its connection scope when the
// call succeeds and are released with the connection.
type Scope struct {
	parent  *Scope
	handles map[int64]struct{}
	// borrowed lists the other scopes' handles Get returned to this scope,
	// once per Get.
	borrowed []int64
	state    scopeState
	// children counts child scopes not yet released.
	children int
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

// close moves an open scope to closed; closed and released scopes keep
// their state. The caller holds the store mutex.
//
// Example: ReleaseScope and CommitScope close the scope first.
func (s *Scope) close() {
	if s.state == scopeOpen {
		s.state = scopeClosed
	}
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
