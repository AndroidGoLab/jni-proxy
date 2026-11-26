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
	live    map[*jni.Object]struct{}
	deleted int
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

// directRunner runs fn without a JVM.
type directRunner struct{}

func (directRunner) Do(fn func(env *jni.Env) error) error {
	return fn(nil)
}

func newTestStore() (*HandleStore, *countingRefs) {
	refs := &countingRefs{}
	return newWithRefs(refs), refs
}

func TestCommitScopeMovesHandlesToParent(t *testing.T) {
	store, refs := newTestStore()
	conn := NewScope(nil)
	call := NewScope(conn)
	h := store.PutScoped(nil, &jni.Object{}, call)

	store.CommitScope(nil, call)

	assert.NotNil(t, store.Get(h))
	assert.Len(t, refs.live, 1)
	store.ReleaseScope(nil, conn)
	assert.Nil(t, store.Get(h))
	assert.Empty(t, refs.live)
	assert.Zero(t, store.Len())
}

func TestReleaseScopeDeletesOnlyItsHandles(t *testing.T) {
	store, refs := newTestStore()
	conn := NewScope(nil)
	call := NewScope(conn)
	kept := store.PutScoped(nil, &jni.Object{}, conn)
	dropped := store.PutScoped(nil, &jni.Object{}, call)

	store.ReleaseScope(nil, call)

	assert.NotNil(t, store.Get(kept))
	assert.Nil(t, store.Get(dropped))
	assert.Len(t, refs.live, 1)
}

func TestCommitScopeIntoClosedParentReleases(t *testing.T) {
	store, refs := newTestStore()
	conn := NewScope(nil)
	call := NewScope(conn)
	h := store.PutScoped(nil, &jni.Object{}, call)
	store.ReleaseScope(nil, conn)

	store.CommitScope(nil, call)

	assert.Nil(t, store.Get(h))
	assert.Empty(t, refs.live)
}

func TestPutIntoClosedScopeDeletesReference(t *testing.T) {
	store, refs := newTestStore()
	scope := NewScope(nil)
	store.ReleaseScope(nil, scope)

	h := store.PutScoped(nil, &jni.Object{}, scope)

	assert.Zero(t, h)
	assert.Empty(t, refs.live)
	assert.Equal(t, 1, refs.deleted)
}

func TestReleaseRemovesHandleFromScope(t *testing.T) {
	store, refs := newTestStore()
	scope := NewScope(nil)
	h := store.PutScoped(nil, &jni.Object{}, scope)

	store.Release(nil, h)
	store.ReleaseScope(nil, scope)

	assert.Equal(t, 1, refs.deleted)
	assert.Empty(t, refs.live)
}

func TestPutNilObjectReturnsZero(t *testing.T) {
	store, refs := newTestStore()

	assert.Zero(t, store.PutScoped(nil, nil, NewScope(nil)))
	assert.Empty(t, refs.live)
}

func TestPutWithoutScopePanics(t *testing.T) {
	store, _ := newTestStore()

	assert.Panics(t, func() { store.PutScoped(nil, &jni.Object{}, nil) })
}

func TestScopeFromWithoutScopePanics(t *testing.T) {
	assert.Panics(t, func() { ScopeFrom(context.Background()) })
}

func TestUnaryScopeInterceptorRefusesDoneContext(t *testing.T) {
	store, _ := newTestStore()
	ctx, cancel := context.WithCancel(WithScope(context.Background(), NewScope(nil)))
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
	conn := NewScope(nil)
	var h int64

	_, err := UnaryScopeInterceptor(directRunner{}, store)(WithScope(context.Background(), conn), nil,
		&grpc.UnaryServerInfo{},
		func(ctx context.Context, _ any) (any, error) {
			require.NotSame(t, conn, ScopeFrom(ctx))
			h = store.PutScoped(nil, &jni.Object{}, ScopeFrom(ctx))
			return nil, nil
		})

	require.NoError(t, err)
	assert.NotNil(t, store.Get(h))
	store.ReleaseScope(nil, conn)
	assert.Empty(t, refs.live)
}

func TestUnaryScopeInterceptorReleasesFailedCall(t *testing.T) {
	store, refs := newTestStore()
	handlerErr := errors.New("boom")

	_, err := UnaryScopeInterceptor(directRunner{}, store)(
		WithScope(context.Background(), NewScope(nil)), nil, &grpc.UnaryServerInfo{},
		func(ctx context.Context, _ any) (any, error) {
			store.PutScoped(nil, &jni.Object{}, ScopeFrom(ctx))
			return nil, handlerErr
		})

	assert.ErrorIs(t, err, handlerErr)
	assert.Empty(t, refs.live)
}

func TestUnaryScopeInterceptorReleasesCallCancelledMidway(t *testing.T) {
	store, refs := newTestStore()
	ctx, cancel := context.WithCancel(WithScope(context.Background(), NewScope(nil)))
	defer cancel()

	_, err := UnaryScopeInterceptor(directRunner{}, store)(ctx, nil, &grpc.UnaryServerInfo{},
		func(ctx context.Context, _ any) (any, error) {
			store.PutScoped(nil, &jni.Object{}, ScopeFrom(ctx))
			cancel()
			return nil, nil
		})

	require.NoError(t, err)
	assert.Empty(t, refs.live)
}

type fakeServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *fakeServerStream) Context() context.Context { return s.ctx }

func TestStreamScopeInterceptorReleasesOnReturn(t *testing.T) {
	store, refs := newTestStore()
	conn := NewScope(nil)
	connHandle := store.PutScoped(nil, &jni.Object{}, conn)

	err := StreamScopeInterceptor(directRunner{}, store)(nil,
		&fakeServerStream{ctx: WithScope(context.Background(), conn)},
		&grpc.StreamServerInfo{},
		func(_ any, ss grpc.ServerStream) error {
			require.NotSame(t, conn, ScopeFrom(ss.Context()))
			store.PutScoped(nil, &jni.Object{}, ScopeFrom(ss.Context()))
			return nil
		})

	require.NoError(t, err)
	assert.Len(t, refs.live, 1)
	assert.NotNil(t, store.Get(connHandle))
}

func TestConnScopeHandlerReleasesConnectionOnEnd(t *testing.T) {
	store, refs := newTestStore()
	h := &ConnScopeHandler{VM: directRunner{}, Handles: store}
	ctx := h.TagConn(context.Background(), &stats.ConnTagInfo{})
	store.PutScoped(nil, &jni.Object{}, ScopeFrom(ctx))

	h.HandleConn(ctx, &stats.ConnBegin{})
	assert.Len(t, refs.live, 1)
	h.HandleConn(ctx, &stats.ConnEnd{})

	assert.Empty(t, refs.live)
	assert.Zero(t, store.PutScoped(nil, &jni.Object{}, ScopeFrom(ctx)))
}
