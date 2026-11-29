package typedir

import "fmt"

// Backend is the contract every typed-IR emitter implements. Backends consume
// the same lowered, optimized and verified Program; adding one never requires
// changing lowering.
type Backend interface {
	Name() string
	Emit(*Program) ([]byte, error)
}

// C11Backend emits the portable ISO C11 translation unit.
type C11Backend struct{}

func (C11Backend) Name() string { return "c11" }

func (C11Backend) Emit(program *Program) ([]byte, error) {
	c, err := EmitC11(program)
	return []byte(c), err
}

// LLVMIRBackend emits textual LLVM IR for the scalar subset of the typed IR.
type LLVMIRBackend struct{}

func (LLVMIRBackend) Name() string { return "llvm-ir" }

func (LLVMIRBackend) Emit(program *Program) ([]byte, error) {
	ir, err := EmitLLVMIR(program)
	return []byte(ir), err
}

// WASMBackend emits an executable WebAssembly binary for the scalar subset.
type WASMBackend struct{}

func (WASMBackend) Name() string { return "wasm" }

func (WASMBackend) Emit(program *Program) ([]byte, error) { return EmitWASM(program) }

// BackendByName resolves a backend from its CLI name.
func BackendByName(name string) (Backend, error) {
	switch name {
	case "c11", "":
		return C11Backend{}, nil
	case "llvm-ir", "llvm":
		return LLVMIRBackend{}, nil
	case "wasm", "wasm-ir":
		return WASMBackend{}, nil
	default:
		return nil, fmt.Errorf("unknown typed-IR backend %q (available: c11, llvm-ir)", name)
	}
}
