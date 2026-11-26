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
// Every handle belongs to exactly one Scope. Releasing a scope releases
// every handle it still holds, so handles created for a connection, call
// or stream cannot outlive it.
//
// HandleStore is safe for concurrent use.
type HandleStore struct {
	// mu guards objects and the handle sets and closed flags of every
	// Scope used with this store.
	mu      sync.Mutex
	objects map[int64]entry
	nextID  atomic.Int64
	refs    globalRefs
}

// entry is a stored global reference and the scope that owns it.
type entry struct {
	obj   *jni.Object
	scope *Scope
}

// globalRefs creates and deletes JNI global references.
//
// Example: production uses jniGlobalRefs; host tests count references
// without a JVM.
type globalRefs interface {
	newGlobalRef(env *jni.Env, obj *jni.Object) *jni.Object
	deleteGlobalRef(env *jni.Env, obj *jni.Object)
}

// jniGlobalRefs creates and deletes global references through the JNI env.
type jniGlobalRefs struct{}

func (jniGlobalRefs) newGlobalRef(env *jni.Env, obj *jni.Object) *jni.Object {
	return env.NewGlobalRef(obj)
}

func (jniGlobalRefs) deleteGlobalRef(env *jni.Env, obj *jni.Object) {
	env.DeleteGlobalRef(obj)
}

// New creates a new empty HandleStore.
func New() *HandleStore {
	return newWithRefs(jniGlobalRefs{})
}

func newWithRefs(refs globalRefs) *HandleStore {
	return &HandleStore{
		objects: make(map[int64]entry),
		refs:    refs,
	}
}

// Put stores obj in ServiceScope.
//
// Deprecated: transitional until every caller passes its request scope;
// use PutScoped.
func (s *HandleStore) Put(env *jni.Env, obj *jni.Object) int64 {
	return s.PutScoped(env, obj, ServiceScope)
}

// PutScoped creates a JNI global reference for obj owned by scope and returns an
// opaque int64 handle. The caller must be inside a VM.Do callback (env is
// required to create the global reference). Returns 0 if obj is nil or
// scope is already closed; in the latter case the reference is deleted
// immediately because nobody can release it later.
func (s *HandleStore) PutScoped(env *jni.Env, obj *jni.Object, scope *Scope) int64 {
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

func (s *HandleStore) insert(obj *jni.Object, scope *Scope) (int64, bool) {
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
func (s *HandleStore) Release(env *jni.Env, handle int64) {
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

// ReleaseScope closes scope and releases every handle it holds. Later Puts
// into scope return 0. The caller must be inside a VM.Do callback.
func (s *HandleStore) ReleaseScope(env *jni.Env, scope *Scope) {
	for _, obj := range s.closeScope(scope) {
		s.refs.deleteGlobalRef(env, obj)
	}
}

// closeScope marks scope closed and detaches its handles from the store.
func (s *HandleStore) closeScope(scope *Scope) []*jni.Object {
	s.mu.Lock()
	defer s.mu.Unlock()
	scope.closed = true
	objs := make([]*jni.Object, 0, len(scope.handles))
	for id := range scope.handles {
		objs = append(objs, s.objects[id].obj)
		delete(s.objects, id)
	}
	scope.handles = nil
	return objs
}

// CommitScope closes scope and moves its handles to its parent, so they
// live as long as the parent does. When there is no parent or the parent
// is already closed, the handles are released instead. The caller must be
// inside a VM.Do callback.
func (s *HandleStore) CommitScope(env *jni.Env, scope *Scope) {
	if s.moveToParent(scope) {
		return
	}
	s.ReleaseScope(env, scope)
}

func (s *HandleStore) moveToParent(scope *Scope) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	parent := scope.parent
	if parent == nil || parent.closed {
		return false
	}
	scope.closed = true
	for id := range scope.handles {
		s.objects[id] = entry{obj: s.objects[id].obj, scope: parent}
		parent.add(id)
	}
	scope.handles = nil
	return true
}

// Len returns the number of active handles.
func (s *HandleStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.objects)
}
