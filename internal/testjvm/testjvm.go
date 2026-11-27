//go:build cgo && jvmtest

// Package testjvm starts one host JVM for tests that need real JNI. It is
// built only with the jvmtest tag (make test-jni) and needs jni.h and
// libjvm: pass the JDK's include and lib/server directories in CGO_CFLAGS
// and CGO_LDFLAGS.
package testjvm

// #cgo LDFLAGS: -ljvm
// #include <jni.h>
// #include <stdlib.h>
//
// static int createJVM(JavaVM **vm, char *option) {
//     JNIEnv *env;
//     JavaVMOption opts[1];
//     JavaVMInitArgs args;
//     opts[0].optionString = option;
//     opts[0].extraInfo = NULL;
//     args.version = JNI_VERSION_1_8;
//     args.ignoreUnrecognized = JNI_FALSE;
//     args.nOptions = 1;
//     args.options = opts;
//     return JNI_CreateJavaVM(vm, (void**)&env, &args);
// }
import "C"

import (
	"fmt"
	"sync"
	"unsafe"

	"github.com/AndroidGoLab/jni"
)

var (
	// once guards the process's only JVM: HotSpot allows one per process.
	once sync.Once
	// vm is the JVM once creates.
	vm *jni.VM
	// createErr is once's failure, returned to every caller.
	createErr error
)

// VM returns the process's host JVM, starting it with -Xcheck:jni on the
// first call, so a JNI misuse such as using a deleted reference aborts the
// test. Later calls return the same JVM.
//
// Example: vm, err := testjvm.VM(); err = vm.Do(func(env *jni.Env) error { ... }).
func VM() (*jni.VM, error) {
	once.Do(func() {
		opt := C.CString("-Xcheck:jni")
		defer C.free(unsafe.Pointer(opt))
		var cVM *C.JavaVM
		if rc := C.createJVM(&cVM, opt); rc != 0 {
			createErr = fmt.Errorf("JNI_CreateJavaVM: %d", rc)
			return
		}
		vm = jni.VMFromPtr(unsafe.Pointer(cVM))
	})
	return vm, createErr
}
