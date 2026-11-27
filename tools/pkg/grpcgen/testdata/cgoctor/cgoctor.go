// Package cgoctor declares a constructible type only in a cgo file, as
// typed jni packages may; grpcgen must see it even when the generator
// itself runs with CGO_ENABLED=0.
package cgoctor

// #include <stdlib.h>
import "C"

// Widget is a struct only a cgo file declares.
//
// Example: w, _ := NewWidget().
type Widget struct{}

// NewWidget constructs a Widget.
//
// Example: w, err := NewWidget().
func NewWidget() (*Widget, error) { return &Widget{}, nil }
