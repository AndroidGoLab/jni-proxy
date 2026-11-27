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
// server borrows the global reference from the HandleStore.
//
// Every handle belongs to exactly one Scope created by this store.
// Releasing a scope releases every handle it still holds, so handles
// created for a connection, call or stream cannot outlive it. Every lookup
// is a borrow by the calling scope, including a lookup by the owner: the
// reference is deleted only once every borrowing scope is released, so
// releasing a handle never pulls a reference out from under a call still
// using it.
//
// HandleStore is safe for concurrent use.
//
// Example: jniservice creates one store with New and shares it between
// every gRPC service it registers.
type HandleStore struct {
	// mu guards every field below and every field of every Scope and
	// entry of this store.
	mu sync.Mutex
	// objects holds the live handles, the only ones Borrow can find.
	objects map[int64]*entry
	// released holds removed entries whose references stay alive until
	// their borrows are returned.
	released map[int64]*entry
	nextID   int64
	refs     javaRefs
	// service is the never-released scope returned by ServiceScope.
	service *Scope
}

// entry is a stored global reference, the scope that owns it and the
// number of unreleased scopes that borrowed it.
//
// Example: Release looks up the entry to delete the handle from its scope.
type entry struct {
	obj     *jni.Object
	scope   *Scope
	borrows int
}

// javaRefs creates and deletes JNI references.
//
// Example: production uses jniRefs; host tests count references without a
// JVM.
type javaRefs interface {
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
	// newLocalRef returns a local reference to obj, valid on env's thread
	// until the current native frame returns.
	//
	// Example: BorrowLocal hands a callback result to the JVM.
	newLocalRef(
		env *jni.Env,
		obj *jni.Object,
	) *jni.Object
	// deleteLocalRef deletes a local reference the caller owns.
	//
	// Example: PutLocal drops a JNI call's result once it is stored.
	deleteLocalRef(
		env *jni.Env,
		obj *jni.Object,
	)
}

// jniRefs creates and deletes references through the JNI env.
//
// Example: New uses jniRefs{}.
type jniRefs struct{}

// newGlobalRef calls env.NewGlobalRef.
//
// Example: see javaRefs.newGlobalRef.
func (jniRefs) newGlobalRef(
	env *jni.Env,
	obj *jni.Object,
) *jni.Object {
	return env.NewGlobalRef(obj)
}

// deleteGlobalRef calls env.DeleteGlobalRef.
//
// Example: see javaRefs.deleteGlobalRef.
func (jniRefs) deleteGlobalRef(
	env *jni.Env,
	obj *jni.Object,
) {
	env.DeleteGlobalRef(obj)
}

// newLocalRef calls env.NewLocalRef.
//
// Example: see javaRefs.newLocalRef.
func (jniRefs) newLocalRef(
	env *jni.Env,
	obj *jni.Object,
) *jni.Object {
	return env.NewLocalRef(obj)
}

// deleteLocalRef calls env.DeleteLocalRef.
//
// Example: see javaRefs.deleteLocalRef.
func (jniRefs) deleteLocalRef(
	env *jni.Env,
	obj *jni.Object,
) {
	env.DeleteLocalRef(obj)
}

// New creates a new empty HandleStore.
//
// Example: handles := handlestore.New() at service startup.
func New() *HandleStore {
	return newWithRefs(jniRefs{})
}

// newWithRefs creates an empty store whose references are managed by refs.
//
// Example: host tests pass a counting fake.
func newWithRefs(refs javaRefs) *HandleStore {
	return &HandleStore{
		objects:  make(map[int64]*entry),
		released: make(map[int64]*entry),
		refs:     refs,
		service:  &Scope{},
	}
}

// ServiceScope returns the scope for references that live as long as the
// service, such as the application Context and ClassLoader stored at
// startup. It is never released, so its borrows are never returned either:
// borrow only service-owned handles through it.
//
// Example: startup stores the app Context with
// handles.Put(env, ctxObj, handles.ServiceScope()).
func (s *HandleStore) ServiceScope() *Scope {
	return s.service
}

// NewScope creates an open scope. CommitScope moves the scope's handles to
// parent; a nil parent makes CommitScope release them.
//
// Example: the unary interceptor creates a call scope with
// handles.NewScope(connScope).
func (s *HandleStore) NewScope(parent *Scope) *Scope {
	return &Scope{parent: parent}
}

// Put creates a JNI global reference for obj owned by scope and returns an
// opaque int64 handle. The caller must be inside a VM.Do callback (env is
// required to create the global reference). Returns 0 if obj is nil or
// scope is already released; in the latter case the reference is deleted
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

// Adopt stores global, a JNI global reference the caller owns, under a new
// handle owned by scope without copying it: the store takes over deleting
// it. Use it for objects the typed jni wrappers return, which are already
// global references; Put would add a second one and leave the first
// undeleted. Returns 0 if global is nil, or if scope is already released,
// in which case global is deleted at once. A nil scope panics, like Put.
//
// Example: handle := handles.Adopt(env, result, handlestore.ScopeFrom(ctx)).
func (s *HandleStore) Adopt(
	env *jni.Env,
	global *jni.Object,
	scope *Scope,
) int64 {
	if scope == nil {
		panic("handlestore: Adopt without a scope")
	}
	if global == nil {
		return 0
	}
	id, ok := s.insert(global, scope)
	if !ok {
		s.refs.deleteGlobalRef(env, global)
		return 0
	}
	return id
}

// PutLocal stores local, a local reference the caller owns (typically a
// JNI call's result), like Put, then deletes local, so the handle's global
// reference is the only one left. A thread attached for good, like the
// service's RPC threads, frees local references only when it detaches,
// so each one kept would pin its object. Returns what Put returns; local
// is deleted either way.
//
// Example: handle := handles.PutLocal(env, result, handlestore.ScopeFrom(ctx)).
func (s *HandleStore) PutLocal(
	env *jni.Env,
	local *jni.Object,
	scope *Scope,
) int64 {
	handle := s.Put(env, local, scope)
	if local != nil {
		s.refs.deleteLocalRef(env, local)
	}
	return handle
}

// insert stores obj under a new handle owned by scope, unless scope is
// released.
//
// Example: Put calls insert after creating the global reference.
func (s *HandleStore) insert(
	obj *jni.Object,
	scope *Scope,
) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if scope.released {
		return 0, false
	}
	s.nextID++
	id := s.nextID
	s.objects[id] = &entry{obj: obj, scope: scope}
	scope.add(id)
	return id, true
}

// Borrow returns the JNI global reference for handle and records that
// scope, the scope of the calling RPC, uses it: the reference stays valid
// until scope is released, even if the handle is released first. A scope
// borrows each handle at most once. Returns nil when handle is 0, when no
// live handle has that ID (never issued, released, or owned by a released
// scope), or when scope itself is already released. A nil scope panics,
// like Put.
//
// Example: obj := handles.Borrow(req.GetObjectHandle(), handlestore.ScopeFrom(ctx)).
func (s *HandleStore) Borrow(
	handle int64,
	scope *Scope,
) *jni.Object {
	if scope == nil {
		panic("handlestore: Borrow without a scope")
	}
	if handle == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.objects[handle]
	if !ok || scope.released {
		return nil
	}
	if _, dup := scope.borrowed[handle]; !dup {
		if scope.borrowed == nil {
			scope.borrowed = make(map[int64]struct{})
		}
		scope.borrowed[handle] = struct{}{}
		e.borrows++
	}
	return e.obj
}

// BorrowLocal returns a new local reference to handle's object, borrowed
// only for the duration of the call: the borrow is taken in a scope of its
// own and returned before BorrowLocal returns, so the handle stays
// releasable by its owner. The caller must be inside a VM.Do callback (or
// a native callback) on env's thread. Returns nil when handle is 0 or no
// live handle has that ID.
//
// Example: a Proxy callback converts the client's result handle into the
// return value it hands to the JVM.
func (s *HandleStore) BorrowLocal(
	env *jni.Env,
	handle int64,
) *jni.Object {
	call := s.NewScope(nil)
	defer s.ReleaseScope(env, call)
	obj := s.Borrow(handle, call)
	if obj == nil {
		return nil
	}
	return s.refs.newLocalRef(env, obj)
}

// Release deletes the JNI global reference for the given handle, removes
// it from the store and from its scope. A reference still borrowed by an
// unreleased scope is deleted when the last borrower is released. The
// caller must be inside a VM.Do callback. Does nothing if the handle is 0
// or not found.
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
// Example: releaseLocked drops every handle of a released scope.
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

// ReleaseScope releases scope: later Puts into it return 0 and later
// Borrows through it return nil, its handles are dropped, and its borrows
// are returned. A dropped reference still borrowed elsewhere is deleted
// when its last borrower is released. The caller must be inside a VM.Do
// callback.
//
// Example: ConnScopeHandler calls ReleaseScope on ConnEnd.
func (s *HandleStore) ReleaseScope(
	env *jni.Env,
	scope *Scope,
) {
	s.deleteRefs(env, s.releaseScope(scope))
}

// releaseScope releases scope under the lock and returns the references
// to delete.
//
// Example: ReleaseScope deletes the returned references outside the lock.
func (s *HandleStore) releaseScope(scope *Scope) []*jni.Object {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.releaseLocked(scope)
}

// CommitScope moves scope's handles to its parent, so they live as long as
// the parent does, then releases scope (returning its borrows). When there
// is no parent or the parent is released, the handles are released
// instead. The caller must be inside a VM.Do callback.
//
// Example: the unary interceptor commits a successful call's scope.
func (s *HandleStore) CommitScope(
	env *jni.Env,
	scope *Scope,
) {
	s.deleteRefs(env, s.commitScope(scope))
}

// commitScope moves scope's handles to an open parent and releases scope
// under the lock, returning the references to delete.
//
// Example: CommitScope deletes the returned references outside the lock.
func (s *HandleStore) commitScope(scope *Scope) []*jni.Object {
	s.mu.Lock()
	defer s.mu.Unlock()
	if parent := scope.parent; parent != nil && !parent.released && !scope.released {
		for id := range scope.handles {
			s.objects[id].scope = parent
			parent.add(id)
		}
		scope.handles = nil
	}
	return s.releaseLocked(scope)
}

// releaseLocked marks scope released, drops its handles and returns its
// borrows, returning the references nobody uses any more. Releasing an
// already released scope does nothing. The caller holds s.mu.
//
// Example: releasing a stream scope frees the proxy handle unless a call
// still borrows it.
func (s *HandleStore) releaseLocked(scope *Scope) []*jni.Object {
	if scope.released {
		return nil
	}
	scope.released = true
	var objs []*jni.Object
	for id := range scope.handles {
		objs = s.dropLocked(id, s.objects[id], objs)
	}
	scope.handles = nil
	for id := range scope.borrowed {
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
// Example: ReleaseScope passes the references releaseLocked detached.
func (s *HandleStore) deleteRefs(
	env *jni.Env,
	objs []*jni.Object,
) {
	for _, obj := range objs {
		s.refs.deleteGlobalRef(env, obj)
	}
}

// Len returns the number of handles Borrow can still find.
//
// Example: tests compare Len before and after a session.
func (s *HandleStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.objects)
}
