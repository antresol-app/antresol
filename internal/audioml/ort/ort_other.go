//go:build !((linux || darwin) && (amd64 || arm64))

package ort

import "errors"

// Runtime is not available on this platform.
type Runtime struct{ Version string }

// Session is a loaded model.
type Session struct{}

// Tensor is an input or an output.
type Tensor struct {
	Name  string
	Shape []int64
	Float []float32
	Int64 []int64
}

var errPlatform = errors.New("ONNX Runtime is not supported on this platform")

// Load fails here.
func Load(...string) (*Runtime, error) { return nil, errPlatform }

// Open fails here.
func (*Runtime) Open(string, int) (*Session, error) { return nil, errPlatform }

// Run fails here.
func (*Session) Run([]Tensor, string) (Tensor, error) { return Tensor{}, errPlatform }

// Close does nothing.
func (*Session) Close() {}
