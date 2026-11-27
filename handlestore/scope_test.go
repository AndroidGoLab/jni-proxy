package handlestore

import (
	"context"
	"errors"
	"testing"

	"github.com/AndroidGoLab/jni"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
)

// countingRefs tracks live fake global references without a JVM.
type countingRefs struct {
	live          map[*jni.Object]struct{}
	deleted       int
	locals        int
	deletedLocals []*jni.Object
}

func (r *countingRefs) newGlobalRef(_ *jni.Env, _ *jni.Object) *jni.Object {
	ref := &jni.Object{}
	if r.live == nil {
		r.live = make(map[*jni.Object]struct{})
	}
	r.live[ref] = struct{}{}
	return ref
}

func (r *countingRefs) deleteGlobalRef(_ *jni.Env, obj *jni.Object) {
	if _, ok := r.live[obj]; !ok {
		panic("delete of unknown or already deleted global ref")
	}
	delete(r.live, obj)
	r.deleted++
}

func (r *countingRefs) newLocalRef(_ *jni.Env, obj *jni.Object) *jni.Object {
	if _, ok := r.live[obj]; !ok {
		panic("local ref to a deleted global ref")
	}
	r.locals++
	return &jni.Object{}
}

func (r *countingRefs) deleteLocalRef(_ *jni.Env, obj *jni.Object) {
	r.deletedLocals = append(r.deletedLocals, obj)
}

func TestPutLocalDeletesTheLocalAfterStoring(t *testing.T) {
	store, refs := newTestStore()
	scope := store.NewScope(nil)
	local := &jni.Object{}

	h := store.PutLocal(nil, local, scope)

	require.NotZero(t, h)
	assert.Equal(t, []*jni.Object{local}, refs.deletedLocals)
	require.NotNil(t, store.Borrow(h, scope))
	assert.Len(t, refs.live, 1)
}

func TestPutLocalIntoReleasedScopeStillDeletesTheLocal(t *testing.T) {
	store, refs := newTestStore()
	scope := store.NewScope(nil)
	store.ReleaseScope(nil, scope)
	local := &jni.Object{}

	h := store.PutLocal(nil, local, scope)

	assert.Zero(t, h)
	assert.Equal(t, []*jni.Object{local}, refs.deletedLocals)
	assert.Empty(t, refs.live)
}

func TestPutLocalNilDeletesNothing(t *testing.T) {
	store, refs := newTestStore()

	assert.Zero(t, store.PutLocal(nil, nil, store.NewScope(nil)))
	assert.Empty(t, refs.deletedLocals)
}

func TestAdoptTakesOverTheGlobalWithoutCopying(t *testing.T) {
	store, refs := newTestStore()
	scope := store.NewScope(nil)
	global := refs.newGlobalRef(nil, &jni.Object{}) // as a typed wrapper returns it

	h := store.Adopt(nil, global, scope)

	require.NotZero(t, h)
	assert.Same(t, global, store.Borrow(h, scope))
	assert.Len(t, refs.live, 1)
	store.ReleaseScope(nil, scope)
	assert.Empty(t, refs.live)
	assert.Equal(t, 1, refs.deleted)
}

func TestAdoptIntoReleasedScopeDeletesTheGlobal(t *testing.T) {
	store, refs := newTestStore()
	scope := store.NewScope(nil)
	store.ReleaseScope(nil, scope)
	global := refs.newGlobalRef(nil, &jni.Object{})

	assert.Zero(t, store.Adopt(nil, global, scope))
	assert.Empty(t, refs.live)
}

// directRunner runs fn without a JVM.
type directRunner struct{}

func (directRunner) Do(fn func(env *jni.Env) error) error {
	return fn(nil)
}

// failingRunner fails without running fn.
type failingRunner struct{ err error }

func (r failingRunner) Do(func(env *jni.Env) error) error {
	return r.err
}

func newTestStore() (*HandleStore, *countingRefs) {
	refs := &countingRefs{}
	return newWithRefs(refs), refs
}

// has reports whether Borrow could still find handle, without borrowing it.
func has(store *HandleStore, handle int64) bool {
	store.mu.Lock()
	defer store.mu.Unlock()
	_, ok := store.objects[handle]
	return ok
}

func TestStreamReleaseKeepsHandleBorrowedByOpenCall(t *testing.T) {
	store, refs := newTestStore()
	conn := store.NewScope(nil)
	stream := store.NewScope(conn)
	h := store.Put(nil, &jni.Object{}, stream)
	call := store.NewScope(conn)
	require.NotNil(t, store.Borrow(h, call))

	store.ReleaseScope(nil, stream)

	// The call still uses the object: the reference must survive, but no
	// new lookup may find the released handle.
	assert.Len(t, refs.live, 1)
	assert.False(t, has(store, h))
	assert.Nil(t, store.Borrow(h, store.NewScope(conn)))

	store.CommitScope(nil, call)

	assert.Empty(t, refs.live)
}

func TestReleaseHandleKeepsReferenceBorrowedByOwner(t *testing.T) {
	store, refs := newTestStore()
	scope := store.NewScope(nil)
	h := store.Put(nil, &jni.Object{}, scope)
	require.NotNil(t, store.Borrow(h, scope))

	// The owner looked the handle up, then the client released it
	// (ReleaseHandle racing the call that uses it).
	store.Release(nil, h)
	assert.Len(t, refs.live, 1)

	store.ReleaseScope(nil, scope)
	assert.Empty(t, refs.live)
}

func TestRepeatedBorrowCountsOnce(t *testing.T) {
	store, refs := newTestStore()
	conn := store.NewScope(nil)
	h := store.Put(nil, &jni.Object{}, conn)
	call := store.NewScope(conn)
	store.Borrow(h, call)
	store.Borrow(h, call)

	store.mu.Lock()
	borrows := store.objects[h].borrows
	store.mu.Unlock()
	assert.Equal(t, 1, borrows)

	store.Release(nil, h)
	store.ReleaseScope(nil, call)
	assert.Empty(t, refs.live)
	assert.Equal(t, 1, refs.deleted)
}

func TestBorrowLocalReturnsBorrowBeforeReturning(t *testing.T) {
	store, refs := newTestStore()
	conn := store.NewScope(nil)
	var handles []int64
	for range 3 {
		handles = append(handles, store.Put(nil, &jni.Object{}, conn))
	}

	for _, h := range handles {
		require.NotNil(t, store.BorrowLocal(nil, h))
		store.Release(nil, h)
	}

	// No borrow outlives BorrowLocal, so the released results are gone.
	assert.Empty(t, refs.live)
	assert.Equal(t, 3, refs.locals)
}

func TestBorrowFromReleasedScopeReturnsNil(t *testing.T) {
	store, _ := newTestStore()
	owner := store.NewScope(nil)
	h := store.Put(nil, &jni.Object{}, owner)
	late := store.NewScope(nil)
	store.ReleaseScope(nil, late)

	assert.Nil(t, store.Borrow(h, late))
}

func TestCommitScopeMovesHandlesToParent(t *testing.T) {
	store, refs := newTestStore()
	conn := store.NewScope(nil)
	call := store.NewScope(conn)
	h := store.Put(nil, &jni.Object{}, call)

	store.CommitScope(nil, call)

	assert.True(t, has(store, h))
	assert.Len(t, refs.live, 1)
	store.ReleaseScope(nil, conn)
	assert.False(t, has(store, h))
	assert.Empty(t, refs.live)
	assert.Zero(t, store.Len())
}

func TestReleaseScopeDeletesOnlyItsHandles(t *testing.T) {
	store, refs := newTestStore()
	conn := store.NewScope(nil)
	call := store.NewScope(conn)
	kept := store.Put(nil, &jni.Object{}, conn)
	dropped := store.Put(nil, &jni.Object{}, call)

	store.ReleaseScope(nil, call)

	assert.True(t, has(store, kept))
	assert.False(t, has(store, dropped))
	assert.Len(t, refs.live, 1)
}

func TestReleaseScopeTwiceDeletesOnce(t *testing.T) {
	store, refs := newTestStore()
	conn := store.NewScope(nil)
	store.Put(nil, &jni.Object{}, conn)

	store.ReleaseScope(nil, conn)
	store.ReleaseScope(nil, conn)

	assert.Equal(t, 1, refs.deleted)
}

func TestCommitScopeIntoReleasedParentReleases(t *testing.T) {
	store, refs := newTestStore()
	conn := store.NewScope(nil)
	call := store.NewScope(conn)
	h := store.Put(nil, &jni.Object{}, call)
	store.ReleaseScope(nil, conn)

	store.CommitScope(nil, call)

	assert.False(t, has(store, h))
	assert.Empty(t, refs.live)
}

func TestPutIntoReleasedScopeDeletesReference(t *testing.T) {
	store, refs := newTestStore()
	scope := store.NewScope(nil)
	store.ReleaseScope(nil, scope)

	h := store.Put(nil, &jni.Object{}, scope)

	assert.Zero(t, h)
	assert.Empty(t, refs.live)
	assert.Equal(t, 1, refs.deleted)
}

func TestReleaseRemovesHandleFromScope(t *testing.T) {
	store, refs := newTestStore()
	scope := store.NewScope(nil)
	h := store.Put(nil, &jni.Object{}, scope)

	store.Release(nil, h)
	store.ReleaseScope(nil, scope)

	assert.Equal(t, 1, refs.deleted)
	assert.Empty(t, refs.live)
}

func TestPutNilObjectReturnsZero(t *testing.T) {
	store, refs := newTestStore()

	assert.Zero(t, store.Put(nil, nil, store.NewScope(nil)))
	assert.Empty(t, refs.live)
}

func TestPutWithoutScopePanics(t *testing.T) {
	store, _ := newTestStore()

	assert.Panics(t, func() { store.Put(nil, &jni.Object{}, nil) })
}

func TestStoresDoNotShareServiceScope(t *testing.T) {
	a, _ := newTestStore()
	b, _ := newTestStore()

	assert.NotSame(t, a.ServiceScope(), b.ServiceScope())
	assert.NotZero(t, a.Put(nil, &jni.Object{}, a.ServiceScope()))
}

func TestScopeFromWithoutScopePanics(t *testing.T) {
	assert.Panics(t, func() { ScopeFrom(context.Background()) })
}

func TestUnaryScopeInterceptorRefusesDoneContext(t *testing.T) {
	store, _ := newTestStore()
	ctx, cancel := context.WithCancel(WithScope(context.Background(), store.NewScope(nil)))
	cancel()
	called := false

	_, err := UnaryScopeInterceptor(directRunner{}, store)(ctx, nil, &grpc.UnaryServerInfo{},
		func(context.Context, any) (any, error) {
			called = true
			return nil, nil
		})

	assert.False(t, called)
	assert.Equal(t, codes.Canceled, status.Code(err))
}

func TestUnaryScopeInterceptorCommitsSuccessfulCall(t *testing.T) {
	store, refs := newTestStore()
	conn := store.NewScope(nil)
	var h int64

	resp, err := UnaryScopeInterceptor(directRunner{}, store)(WithScope(context.Background(), conn), nil,
		&grpc.UnaryServerInfo{},
		func(ctx context.Context, _ any) (any, error) {
			require.NotSame(t, conn, ScopeFrom(ctx))
			h = store.Put(nil, &jni.Object{}, ScopeFrom(ctx))
			return "ok", nil
		})

	require.NoError(t, err)
	assert.Equal(t, "ok", resp)
	assert.True(t, has(store, h))
	store.ReleaseScope(nil, conn)
	assert.Empty(t, refs.live)
}

func TestUnaryScopeInterceptorReleasesFailedCall(t *testing.T) {
	store, refs := newTestStore()
	handlerErr := errors.New("boom")

	_, err := UnaryScopeInterceptor(directRunner{}, store)(
		WithScope(context.Background(), store.NewScope(nil)), nil, &grpc.UnaryServerInfo{},
		func(ctx context.Context, _ any) (any, error) {
			store.Put(nil, &jni.Object{}, ScopeFrom(ctx))
			return nil, handlerErr
		})

	assert.ErrorIs(t, err, handlerErr)
	assert.Empty(t, refs.live)
}

func TestUnaryScopeInterceptorCancelledMidwayReleasesAndReportsCancel(t *testing.T) {
	store, refs := newTestStore()
	ctx, cancel := context.WithCancel(WithScope(context.Background(), store.NewScope(nil)))
	defer cancel()

	resp, err := UnaryScopeInterceptor(directRunner{}, store)(ctx, nil, &grpc.UnaryServerInfo{},
		func(ctx context.Context, _ any) (any, error) {
			store.Put(nil, &jni.Object{}, ScopeFrom(ctx))
			cancel()
			return "released handles", nil
		})

	assert.Nil(t, resp)
	assert.Equal(t, codes.Canceled, status.Code(err))
	assert.Empty(t, refs.live)
}

func TestUnaryScopeInterceptorKeepsHandlerErrorWhenSettleFails(t *testing.T) {
	store, _ := newTestStore()
	handlerErr := status.Error(codes.PermissionDenied, "java.lang.SecurityException")

	_, err := UnaryScopeInterceptor(failingRunner{err: errors.New("attach")}, store)(
		WithScope(context.Background(), store.NewScope(nil)), nil, &grpc.UnaryServerInfo{},
		func(context.Context, any) (any, error) {
			return nil, handlerErr
		})

	assert.Equal(t, handlerErr, err)
}

type fakeServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *fakeServerStream) Context() context.Context { return s.ctx }

func TestStreamScopeInterceptorReleasesOnReturn(t *testing.T) {
	store, refs := newTestStore()
	conn := store.NewScope(nil)
	connHandle := store.Put(nil, &jni.Object{}, conn)

	err := StreamScopeInterceptor(directRunner{}, store)(nil,
		&fakeServerStream{ctx: WithScope(context.Background(), conn)},
		&grpc.StreamServerInfo{},
		func(_ any, ss grpc.ServerStream) error {
			require.NotSame(t, conn, ScopeFrom(ss.Context()))
			store.Put(nil, &jni.Object{}, ScopeFrom(ss.Context()))
			return nil
		})

	require.NoError(t, err)
	assert.Len(t, refs.live, 1)
	assert.True(t, has(store, connHandle))
}

func TestConnScopeHandlerReleasesConnectionOnEnd(t *testing.T) {
	store, refs := newTestStore()
	h := &ConnScopeHandler{VM: directRunner{}, Handles: store}
	ctx := h.TagConn(context.Background(), &stats.ConnTagInfo{})
	store.Put(nil, &jni.Object{}, ScopeFrom(ctx))

	h.HandleConn(ctx, &stats.ConnBegin{})
	assert.Len(t, refs.live, 1)
	h.HandleConn(ctx, &stats.ConnEnd{})

	assert.Empty(t, refs.live)
	assert.Zero(t, store.Put(nil, &jni.Object{}, ScopeFrom(ctx)))
}

func TestLookupAfterConnEndReturnsNil(t *testing.T) {
	store, refs := newTestStore()
	h := &ConnScopeHandler{VM: directRunner{}, Handles: store}
	connCtx := h.TagConn(context.Background(), &stats.ConnTagInfo{})
	connHandle := store.Put(nil, &jni.Object{}, ScopeFrom(connCtx))

	_, err := UnaryScopeInterceptor(directRunner{}, store)(connCtx, nil, &grpc.UnaryServerInfo{},
		func(ctx context.Context, _ any) (any, error) {
			h.HandleConn(connCtx, &stats.ConnEnd{})
			assert.Nil(t, store.Borrow(connHandle, ScopeFrom(ctx)))
			return nil, nil
		})

	require.NoError(t, err)
	assert.Empty(t, refs.live)
}

func TestHandleBorrowedBeforeConnEndSurvivesUntilCallSettles(t *testing.T) {
	store, refs := newTestStore()
	h := &ConnScopeHandler{VM: directRunner{}, Handles: store}
	connCtx := h.TagConn(context.Background(), &stats.ConnTagInfo{})
	connHandle := store.Put(nil, &jni.Object{}, ScopeFrom(connCtx))

	_, err := UnaryScopeInterceptor(directRunner{}, store)(connCtx, nil, &grpc.UnaryServerInfo{},
		func(ctx context.Context, _ any) (any, error) {
			require.NotNil(t, store.Borrow(connHandle, ScopeFrom(ctx)))
			h.HandleConn(connCtx, &stats.ConnEnd{})
			// Still referenced by the running call.
			assert.Len(t, refs.live, 1)
			store.Put(nil, &jni.Object{}, ScopeFrom(ctx))
			return nil, nil
		})

	require.NoError(t, err)
	assert.Empty(t, refs.live)
	assert.Zero(t, store.Len())
}
