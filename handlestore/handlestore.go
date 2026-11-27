package handlestore

import (
	"sync"

	"github.com/AndroidGoLab/jni"
)

// HandleStore maps opaque int64 handles to JNI global references, allowing
// Java objects to be referenced across gRPC RPC boundaries.
//
// When a server-side RPC returns a JNI object, it stores the object as a
// global reference in the HandleStore and returns the int64 handle to the
// client. When the client later passes that handle in another RPC, the
// server retrieves the global reference from the HandleStore.
//
// Every handle belongs to exactly one Scope created by this store.
// Releasing a scope releases every handle it still holds, so handles
// created for a connection, call or stream cannot outlive it. A scope that
// looks up another scope's handle borrows it: the reference is deleted
// only once every borrowing scope has settled, so releasing a handle never
// pulls a reference out from under a call still using it.
//
// HandleStore is safe for concurrent use.
//
// Example: jniservice creates one store with New and shares it between
// every gRPC service it registers.
type HandleStore struct {
	// mu guards every field below and every field of every Scope and
	// entry of this store.
	mu sync.Mutex
	// objects holds the live handles, the only ones Get can find.
	objects map[int64]*entry
	// released holds removed entries whose references stay alive until
	// their borrows are returned.
	released map[int64]*entry
	nextID   int64
	refs     globalRefs
	// service is the never-released scope returned by ServiceScope.
	service *Scope
}

// entry is a stored global reference, the scope that owns it and the
// number of other unsettled scopes that borrowed it.
//
// Example: Release looks up the entry to delete the handle from its scope.
type entry struct {
	obj     *jni.Object
	scope   *Scope
	borrows int
}

// globalRefs creates and deletes JNI global references.
//
// Example: production uses jniGlobalRefs; host tests count references
// without a JVM.
type globalRefs interface {
	// newGlobalRef returns a new global reference to obj.
	//
	// Example: Put pins a handler's local reference.
	newGlobalRef(
		env *jni.Env,
		obj *jni.Object,
	) *jni.Object
	// deleteGlobalRef deletes a reference returned by newGlobalRef.
	//
	// Example: ReleaseScope deletes each reference its scope held.
	deleteGlobalRef(
		env *jni.Env,
		obj *jni.Object,
	)
}

// jniGlobalRefs creates and deletes global references through the JNI env.
//
// Example: New uses jniGlobalRefs{}.
type jniGlobalRefs struct{}

// newGlobalRef calls env.NewGlobalRef.
//
// Example: see globalRefs.newGlobalRef.
func (jniGlobalRefs) newGlobalRef(
	env *jni.Env,
	obj *jni.Object,
) *jni.Object {
	return env.NewGlobalRef(obj)
}

// deleteGlobalRef calls env.DeleteGlobalRef.
//
// Example: see globalRefs.deleteGlobalRef.
func (jniGlobalRefs) deleteGlobalRef(
	env *jni.Env,
	obj *jni.Object,
) {
	env.DeleteGlobalRef(obj)
}

// New creates a new empty HandleStore.
//
// Example: handles := handlestore.New() at service startup.
func New() *HandleStore {
	return newWithRefs(jniGlobalRefs{})
}

// newWithRefs creates an empty store whose references are managed by refs.
//
// Example: host tests pass a counting fake.
func newWithRefs(refs globalRefs) *HandleStore {
	return &HandleStore{
		objects:  make(map[int64]*entry),
		released: make(map[int64]*entry),
		refs:     refs,
		service:  &Scope{},
	}
}

// ServiceScope returns the scope for references that live as long as the
// service, such as the application Context and ClassLoader stored at
// startup. It is never released.
//
// Example: startup stores the app Context with
// handles.Put(env, ctxObj, handles.ServiceScope()).
func (s *HandleStore) ServiceScope() *Scope {
	return s.service
}

// NewScope creates an open scope. A non-nil parent counts it as an open
// child until it is released or committed, and defers its own release
// until then. CommitScope moves the scope's handles to parent; a nil
// parent makes CommitScope release them.
//
// Example: the unary interceptor creates a call scope with
// handles.NewScope(connScope).
func (s *HandleStore) NewScope(parent *Scope) *Scope {
	s.mu.Lock()
	defer s.mu.Unlock()
	if parent != nil {
		parent.children++
	}
	return &Scope{parent: parent}
}

// Put creates a JNI global reference for obj owned by scope and returns an
// opaque int64 handle. The caller must be inside a VM.Do callback (env is
// required to create the global reference). Returns 0 if obj is nil or
// scope is no longer open; in the latter case the reference is deleted
// immediately because nobody can release it later. A nil scope panics: it
// is a wiring bug with no error channel to report it.
//
// Example: handle := handles.Put(env, obj, handlestore.ScopeFrom(ctx)).
func (s *HandleStore) Put(
	env *jni.Env,
	obj *jni.Object,
	scope *Scope,
) int64 {
	if scope == nil {
		panic("handlestore: Put without a scope")
	}
	if obj == nil {
		return 0
	}
	globalRef := s.refs.newGlobalRef(env, obj)
	id, ok := s.insert(globalRef, scope)
	if !ok {
		s.refs.deleteGlobalRef(env, globalRef)
		return 0
	}
	return id
}

// insert stores obj under a new handle owned by scope, unless scope is no
// longer open.
//
// Example: Put calls insert after creating the global reference.
func (s *HandleStore) insert(
	obj *jni.Object,
	scope *Scope,
) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if scope.state != scopeOpen {
		return 0, false
	}
	s.nextID++
	id := s.nextID
	s.objects[id] = &entry{obj: obj, scope: scope}
	scope.add(id)
	return id, true
}

// Get retrieves the JNI global reference for the given handle on behalf of
// scope, the scope of the calling RPC. When the handle belongs to another
// scope, scope borrows it: the reference stays valid until scope settles
// even if its owner releases it first. Returns nil if the handle is 0,
// unknown or already released, or if scope has already settled. A nil
// scope panics, like Put.
//
// Example: obj := handles.Get(req.GetObjectHandle(), handlestore.ScopeFrom(ctx)).
func (s *HandleStore) Get(
	handle int64,
	scope *Scope,
) *jni.Object {
	if scope == nil {
		panic("handlestore: Get without a scope")
	}
	if handle == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.objects[handle]
	if !ok || scope.state == scopeReleased {
		return nil
	}
	if e.scope != scope {
		e.borrows++
		scope.borrowed = append(scope.borrowed, handle)
	}
	return e.obj
}

// Release deletes the JNI global reference for the given handle, removes
// it from the store and from its scope. A reference still borrowed by an
// unsettled scope is deleted when the last borrower settles. The caller
// must be inside a VM.Do callback. Does nothing if the handle is 0 or not
// found.
//
// Example: the ReleaseHandle RPC calls handles.Release(env, handle).
func (s *HandleStore) Release(
	env *jni.Env,
	handle int64,
) {
	if handle == 0 {
		return
	}
	s.deleteRefs(env, s.remove(handle))
}

// remove atomically deletes a handle from the map and its scope and
// returns its reference if nobody borrows it.
//
// Example: Release deletes the returned reference outside the lock.
func (s *HandleStore) remove(handle int64) []*jni.Object {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.objects[handle]
	if !ok {
		return nil
	}
	delete(e.scope.handles, handle)
	return s.dropLocked(handle, e, nil)
}

// dropLocked removes a live handle from objects and appends its reference
// to objs, or parks it in released while it is borrowed. The caller holds
// s.mu.
//
// Example: finalizeLocked drops every handle of a released scope.
func (s *HandleStore) dropLocked(
	handle int64,
	e *entry,
	objs []*jni.Object,
) []*jni.Object {
	delete(s.objects, handle)
	if e.borrows > 0 {
		s.released[handle] = e
		return objs
	}
	return append(objs, e.obj)
}

// ReleaseScope closes scope, so later Puts into it return 0, and releases
// every handle it holds. While child scopes are still open the release is
// deferred until the last one settles; releasing the last child of a
// closed parent then releases the parent too. The caller must be inside a
// VM.Do callback.
//
// Example: ConnScopeHandler calls ReleaseScope on ConnEnd.
func (s *HandleStore) ReleaseScope(
	env *jni.Env,
	scope *Scope,
) {
	s.deleteRefs(env, s.closeAndFinalize(scope))
}

// closeAndFinalize closes scope and detaches whatever its finalization
// releases.
//
// Example: ReleaseScope deletes the returned references outside the lock.
func (s *HandleStore) closeAndFinalize(scope *Scope) []*jni.Object {
	s.mu.Lock()
	defer s.mu.Unlock()
	scope.close()
	return s.finalizeLocked(scope)
}

// CommitScope closes scope and moves its handles to its parent, so they
// live as long as the parent does. When there is no parent or the parent
// is no longer open, the handles are released instead. The caller must be
// inside a VM.Do callback.
//
// Example: the unary interceptor commits a successful call's scope.
func (s *HandleStore) CommitScope(
	env *jni.Env,
	scope *Scope,
) {
	s.deleteRefs(env, s.commitAndFinalize(scope))
}

// commitAndFinalize closes scope, moves its handles to an open parent and
// detaches whatever its finalization releases.
//
// Example: CommitScope deletes the returned references outside the lock.
func (s *HandleStore) commitAndFinalize(scope *Scope) []*jni.Object {
	s.mu.Lock()
	defer s.mu.Unlock()
	scope.close()
	if parent := scope.parent; parent != nil && parent.state == scopeOpen {
		for id := range scope.handles {
			s.objects[id].scope = parent
			parent.add(id)
		}
		scope.handles = nil
	}
	return s.finalizeLocked(scope)
}

// finalizeLocked releases a closed scope that has no open children: it
// drops its handles, returns its borrows, and settles it as a child of its
// parent, finalizing the parent too when that leaves a closed parent
// without open children. It returns the references nobody uses any more.
// It does nothing for a scope with open children or one already released.
// The caller holds s.mu.
//
// Example: releasing the last call scope of an ended connection releases
// the connection scope as well.
func (s *HandleStore) finalizeLocked(scope *Scope) []*jni.Object {
	var objs []*jni.Object
	for scope != nil && scope.state == scopeClosed && scope.children == 0 {
		scope.state = scopeReleased
		for id := range scope.handles {
			objs = s.dropLocked(id, s.objects[id], objs)
		}
		scope.handles = nil
		objs = s.returnBorrowsLocked(scope, objs)
		parent := scope.parent
		if parent != nil {
			parent.children--
		}
		scope = parent
	}
	return objs
}

// returnBorrowsLocked returns every borrow scope holds and appends the
// references of released entries whose last borrow that was. The caller
// holds s.mu.
//
// Example: a unary call that read a Proxy-stream handle frees it when the
// call settles after the stream ended.
func (s *HandleStore) returnBorrowsLocked(
	scope *Scope,
	objs []*jni.Object,
) []*jni.Object {
	for _, id := range scope.borrowed {
		if e, ok := s.objects[id]; ok {
			e.borrows--
			continue
		}
		e := s.released[id]
		e.borrows--
		if e.borrows == 0 {
			delete(s.released, id)
			objs = append(objs, e.obj)
		}
	}
	scope.borrowed = nil
	return objs
}

// deleteRefs deletes each reference in objs.
//
// Example: ReleaseScope passes the references finalization detached.
func (s *HandleStore) deleteRefs(
	env *jni.Env,
	objs []*jni.Object,
) {
	for _, obj := range objs {
		s.refs.deleteGlobalRef(env, obj)
	}
}

// Len returns the number of handles Get can still find.
//
// Example: tests compare Len before and after a session.
func (s *HandleStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.objects)
}
