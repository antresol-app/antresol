//go:build (linux || darwin) && (amd64 || arm64)

// Package ort calls the ONNX Runtime C API (CPU) in a shared library loaded
// at run time, without cgo. Only the helper imports it, never the server.
//
// The C API is a struct of function pointers that only ever grows at its
// end, so the positions below hold for every runtime from apiVersion on.
package ort

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"github.com/ebitengine/purego"
)

// apiVersion is the OrtApi asked for (ONNX Runtime 1.17 and newer have it).
const apiVersion = 17

// Positions in OrtApi (onnxruntime_c_api.h).
const (
	fnGetErrorMessage               = 2
	fnCreateEnv                     = 3
	fnDisableTelemetryEvents        = 6
	fnCreateSession                 = 7
	fnRun                           = 9
	fnCreateSessionOptions          = 10
	fnDisableMemPattern             = 17
	fnSetIntraOpNumThreads          = 24
	fnSetInterOpNumThreads          = 25
	fnCreateTensorWithDataAsOrt     = 49
	fnGetTensorMutableData          = 51
	fnGetDimensionsCount            = 61
	fnGetDimensions                 = 62
	fnGetTensorTypeAndShape         = 65
	fnCreateCpuMemoryInfo           = 69
	fnReleaseStatus                 = 93
	fnReleaseSession                = 95
	fnReleaseValue                  = 96
	fnReleaseTensorTypeAndShapeInfo = 99
	fnReleaseSessionOptions         = 100
	fnAddSessionConfigEntry         = 130

	apiLen = 131

	typeFloat = 1
	typeInt64 = 7
)

// Runtime is a loaded library with its environment.
type Runtime struct {
	api     *[apiLen]uintptr
	env     uintptr
	mem     uintptr
	Version string
}

// ptr turns an address the library returned into a pointer (memory Go does
// not own; written so that go vet's unsafeptr check has nothing to doubt).
func ptr(addr uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&addr)) }

func goString(addr uintptr) string {
	if addr == 0 {
		return ""
	}
	p, n := (*byte)(ptr(addr)), 0
	for *(*byte)(unsafe.Add(unsafe.Pointer(p), n)) != 0 {
		n++
	}
	return string(unsafe.Slice(p, n))
}

func cString(s string) []byte { return append([]byte(s), 0) }

// Load loads the first of paths that opens.
func Load(paths ...string) (*Runtime, error) {
	var lib uintptr
	var errs []error
	for _, p := range paths {
		h, err := purego.Dlopen(p, purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err == nil {
			lib = h
			break
		}
		errs = append(errs, err)
	}
	if lib == 0 {
		return nil, errors.Join(append([]error{errors.New("cannot load ONNX Runtime")}, errs...)...)
	}
	sym, err := purego.Dlsym(lib, "OrtGetApiBase")
	if err != nil {
		return nil, fmt.Errorf("not an ONNX Runtime library: %w", err)
	}
	base, _, _ := purego.SyscallN(sym)
	// OrtApiBase: GetApi, GetVersionString
	fns := (*[2]uintptr)(ptr(base))
	ver, _, _ := purego.SyscallN(fns[1])
	api, _, _ := purego.SyscallN(fns[0], apiVersion)
	if api == 0 {
		return nil, fmt.Errorf("ONNX Runtime %s is too old", goString(ver))
	}
	r := &Runtime{api: (*[apiLen]uintptr)(ptr(api)), Version: goString(ver)}
	name := cString("antresol")
	env := new(uintptr)
	const logError = 3
	if err := r.status(purego.SyscallN(r.api[fnCreateEnv], logError, uintptr(unsafe.Pointer(&name[0])), uintptr(unsafe.Pointer(env)))); err != nil {
		return nil, err
	}
	r.env = *env
	if err := r.status(purego.SyscallN(r.api[fnDisableTelemetryEvents], r.env)); err != nil {
		return nil, err
	}
	mem := new(uintptr)
	// OrtDeviceAllocator, OrtMemTypeDefault
	if err := r.status(purego.SyscallN(r.api[fnCreateCpuMemoryInfo], 0, 0, uintptr(unsafe.Pointer(mem)))); err != nil {
		return nil, err
	}
	r.mem = *mem
	return r, nil
}

// status turns a returned OrtStatus* into an error.
func (r *Runtime) status(st, _, _ uintptr) error {
	if st == 0 {
		return nil
	}
	msg, _, _ := purego.SyscallN(r.api[fnGetErrorMessage], st)
	err := errors.New("onnxruntime: " + goString(msg))
	purego.SyscallN(r.api[fnReleaseStatus], st)
	return err
}

// Session is a loaded model.
type Session struct {
	r *Runtime
	s uintptr
}

// Open loads the model at path to compute on threads threads.
func (r *Runtime) Open(path string, threads int) (*Session, error) {
	opts := new(uintptr)
	if err := r.status(purego.SyscallN(r.api[fnCreateSessionOptions], uintptr(unsafe.Pointer(opts)))); err != nil {
		return nil, err
	}
	defer purego.SyscallN(r.api[fnReleaseSessionOptions], *opts)
	if err := r.status(purego.SyscallN(r.api[fnSetIntraOpNumThreads], *opts, uintptr(threads))); err != nil {
		return nil, err
	}
	if err := r.status(purego.SyscallN(r.api[fnSetInterOpNumThreads], *opts, 1)); err != nil {
		return nil, err
	}
	// the memory planned per shape is held on top of the arena: without it
	// the speech model peaks 0.2 GB lower at the same speed
	if err := r.status(purego.SyscallN(r.api[fnDisableMemPattern], *opts)); err != nil {
		return nil, err
	}
	// idle threads sleep rather than spin: this is background work
	key, val := cString("session.intra_op.allow_spinning"), cString("0")
	if err := r.status(purego.SyscallN(r.api[fnAddSessionConfigEntry], *opts, uintptr(unsafe.Pointer(&key[0])), uintptr(unsafe.Pointer(&val[0])))); err != nil {
		return nil, err
	}
	p := cString(path)
	s := new(uintptr)
	if err := r.status(purego.SyscallN(r.api[fnCreateSession], r.env, uintptr(unsafe.Pointer(&p[0])), *opts, uintptr(unsafe.Pointer(s)))); err != nil {
		return nil, err
	}
	return &Session{r: r, s: *s}, nil
}

// Close frees the model.
func (s *Session) Close() { purego.SyscallN(s.r.api[fnReleaseSession], s.s) }

// Tensor is an input or an output: Float or Int64 data in Shape.
type Tensor struct {
	Name  string
	Shape []int64
	Float []float32
	Int64 []int64
}

// Run computes the one float output named output from inputs; the returned
// tensor is Go's own memory.
func (s *Session) Run(inputs []Tensor, output string) (Tensor, error) {
	r := s.r
	var pin runtime.Pinner
	defer pin.Unpin()
	names := make([]*byte, len(inputs))
	values := make([]uintptr, len(inputs))
	defer func() {
		for _, v := range values {
			if v != 0 {
				purego.SyscallN(r.api[fnReleaseValue], v)
			}
		}
	}()
	for i, in := range inputs {
		names[i] = &cString(in.Name)[0]
		pin.Pin(names[i])
		var data unsafe.Pointer
		var n, size, typ int
		if in.Int64 != nil {
			data, n, size, typ = unsafe.Pointer(&in.Int64[0]), len(in.Int64), 8, typeInt64
		} else {
			data, n, size, typ = unsafe.Pointer(&in.Float[0]), len(in.Float), 4, typeFloat
		}
		want := int64(1)
		for _, d := range in.Shape {
			want *= d
		}
		if want != int64(n) {
			return Tensor{}, fmt.Errorf("onnxruntime: input %s: %d values for shape %v", in.Name, n, in.Shape)
		}
		// the value borrows data until it is released
		pin.Pin(data)
		v := new(uintptr)
		if err := r.status(purego.SyscallN(r.api[fnCreateTensorWithDataAsOrt], r.mem, uintptr(data), uintptr(n*size),
			uintptr(unsafe.Pointer(&in.Shape[0])), uintptr(len(in.Shape)), uintptr(typ), uintptr(unsafe.Pointer(v)))); err != nil {
			return Tensor{}, err
		}
		values[i] = *v
	}
	outName := &cString(output)[0]
	pin.Pin(outName)
	outNames := []*byte{outName}
	out := []uintptr{0}
	if err := r.status(purego.SyscallN(r.api[fnRun], s.s, 0,
		uintptr(unsafe.Pointer(&names[0])), uintptr(unsafe.Pointer(&values[0])), uintptr(len(inputs)),
		uintptr(unsafe.Pointer(&outNames[0])), 1, uintptr(unsafe.Pointer(&out[0])))); err != nil {
		return Tensor{}, err
	}
	defer purego.SyscallN(r.api[fnReleaseValue], out[0])

	info := new(uintptr)
	if err := r.status(purego.SyscallN(r.api[fnGetTensorTypeAndShape], out[0], uintptr(unsafe.Pointer(info)))); err != nil {
		return Tensor{}, err
	}
	defer purego.SyscallN(r.api[fnReleaseTensorTypeAndShapeInfo], *info)
	dims := new(uintptr)
	if err := r.status(purego.SyscallN(r.api[fnGetDimensionsCount], *info, uintptr(unsafe.Pointer(dims)))); err != nil {
		return Tensor{}, err
	}
	res := Tensor{Name: output, Shape: make([]int64, *dims)}
	if *dims > 0 {
		if err := r.status(purego.SyscallN(r.api[fnGetDimensions], *info, uintptr(unsafe.Pointer(&res.Shape[0])), *dims)); err != nil {
			return Tensor{}, err
		}
	}
	n := 1
	for _, d := range res.Shape {
		n *= int(d)
	}
	data := new(uintptr)
	if err := r.status(purego.SyscallN(r.api[fnGetTensorMutableData], out[0], uintptr(unsafe.Pointer(data)))); err != nil {
		return Tensor{}, err
	}
	res.Float = make([]float32, n)
	copy(res.Float, unsafe.Slice((*float32)(ptr(*data)), n))
	runtime.KeepAlive(inputs)
	return res, nil
}
