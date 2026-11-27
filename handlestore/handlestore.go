package handlestore

import (
	"sync"
	"sync/atomic"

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
// created for a connection, call or stream cannot outlive it.
//
// HandleStore is safe for concurrent use.
//
// Example: jniservice creates one store with New and shares it between
// every gRPC service it registers.
type HandleStore struct {
	// mu guards objects and every field of every Scope of this store.
	mu      sync.Mutex
	objects map[int64]entry
	nextID  atomic.Int64
	refs    globalRefs
	// service is the never-released scope returned by ServiceScope.
	service *Scope
}

// entry is a stored global reference and the scope that owns it.
//
// Example: Release looks up the entry to delete the handle from its scope.
type entry struct {
	obj   *jni.Object
	scope *Scope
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
		objects: make(map[int64]entry),
		refs:    refs,
		service: &Scope{},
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
// scope is already closed; in the latter case the reference is deleted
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

// insert stores obj under a new handle owned by scope, unless scope is
// closed.
//
// Example: Put calls insert after creating the global reference.
func (s *HandleStore) insert(
	obj *jni.Object,
	scope *Scope,
) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if scope.closed {
		return 0, false
	}
	id := s.nextID.Add(1)
	s.objects[id] = entry{obj: obj, scope: scope}
	scope.add(id)
	return id, true
}

// Get retrieves the JNI global reference for the given handle. Returns nil
// if the handle is invalid or 0 (the zero handle represents nil).
//
// Example: obj := handles.Get(req.GetObjectHandle()).
func (s *HandleStore) Get(handle int64) *jni.Object {
	if handle == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.objects[handle].obj
}

// Release deletes the JNI global reference for the given handle, removes
// it from the store and from its scope. The caller must be inside a VM.Do
// callback. Does nothing if the handle is 0 or not found.
//
// Example: the ReleaseHandle RPC calls handles.Release(env, handle).
func (s *HandleStore) Release(
	env *jni.Env,
	handle int64,
) {
	if handle == 0 {
		return
	}
	obj := s.remove(handle)
	if obj != nil {
		s.refs.deleteGlobalRef(env, obj)
	}
}

// remove atomically deletes a handle from the map and its scope and
// returns the object.
//
// Example: Release deletes the returned reference outside the lock.
func (s *HandleStore) remove(handle int64) *jni.Object {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.objects[handle]
	if !ok {
		return nil
	}
	delete(s.objects, handle)
	delete(e.scope.handles, handle)
	return e.obj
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
	scope.closed = true
	return s.finalizeLocked(scope)
}

// CommitScope closes scope and moves its handles to its parent, so they
// live as long as the parent does. When there is no parent or the parent
// is already closed, the handles are released instead. The caller must be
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
	scope.closed = true
	if parent := scope.parent; parent != nil && !parent.closed {
		for id := range scope.handles {
			s.objects[id] = entry{obj: s.objects[id].obj, scope: parent}
			parent.add(id)
		}
		scope.handles = nil
	}
	return s.finalizeLocked(scope)
}

// finalizeLocked releases a closed scope that has no open children: it
// detaches its handles, returning their references, and settles it as a
// child of its parent, finalizing the parent too when that leaves a
// closed parent without open children. It does nothing for a scope with
// open children or one already released. The caller holds s.mu.
//
// Example: releasing the last call scope of an ended connection releases
// the connection scope as well.
func (s *HandleStore) finalizeLocked(scope *Scope) []*jni.Object {
	var objs []*jni.Object
	for scope != nil && scope.closed && scope.children == 0 && !scope.released {
		scope.released = true
		for id := range scope.handles {
			objs = append(objs, s.objects[id].obj)
			delete(s.objects, id)
		}
		scope.handles = nil
		parent := scope.parent
		if parent != nil {
			parent.children--
		}
		scope = parent
	}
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

// Len returns the number of active handles.
//
// Example: tests compare Len before and after a session.
func (s *HandleStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.objects)
}
