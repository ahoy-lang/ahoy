package main

import (
	"fmt"
	"os"
	"path/filepath"

	ahoy "ahoy"

	"ahoy/source/internal/typedir"
)

func setTypedIRDefines(defines []string) { typedir.SetDefines(defines) }

// setTypedIRRuntimeOptions publishes the codegen flags that change typed-IR
// lowering, optimization or emission (dbg logging, checked arithmetic).
// Lowering/optimizing consume CheckedArith (constant ops must not fold away a
// trap); emission consumes both.
func setTypedIRRuntimeOptions() {
	typedir.SetRuntimeOptions(typedir.RuntimeOptions{
		Dbg:          !releaseCodegen,
		CheckedArith: checkedArithmetic,
	})
}

// typedIRCheckedFlagKey is folded into the lowered-IR and lower-cache keys so
// checked and unchecked runs never share a cached IR (constant folding and
// assert-driven NoFold differ).
func typedIRCheckedFlagKey() string {
	if checkedArithmetic {
		return "chk=1"
	}
	return "chk=0"
}

// Reload modes run their own codegen outside the main compile pipeline. These
// globals carry the backend choice and already-resolved inputs into those
// paths; they are written once at startup and read only while the mode runs.
var hotReloadUseTypedIR bool
var hotReloadDefines []string
var hotReloadPackageASTs []*ahoy.ASTNode

// buildTypedIRProgram is the lowering + optimization stage shared by the
// normal compiler path and the lowered-IR cache.
func buildTypedIRProgram(ast *ahoy.ASTNode, sourceFile string, packageASTs []*ahoy.ASTNode) (*typedir.Program, error) {
	return buildTypedIRProgramWithCache(ast, sourceFile, nil, packageASTs)
}

func typedIRLowerCache(program, context string, enabled bool) typedir.LowerCache {
	if !enabled {
		return nil
	}
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		base = os.TempDir()
	}
	dir := filepath.Join(base, "ahoy", "build", "typedir-lower", program+"-"+computeChecksum(context+"\x00"+typedIRCheckedFlagKey()))
	return typedir.NewDiskLowerCache(dir)
}

func buildTypedIRProgramWithCache(ast *ahoy.ASTNode, sourceFile string, cache typedir.LowerCache, packageASTs []*ahoy.ASTNode) (*typedir.Program, error) {
	setTypedIRRuntimeOptions()
	program, err := typedir.BuildWithCache(ast, sourceFile, cache, packageASTs...)
	if err != nil {
		return nil, err
	}
	// The SSA-style optimization stage runs on the verified IR before any
	// backend emits code. Every backend consumes the same folded program.
	typedir.Optimize(program)
	// Flush after optimization so the cache stores optimized bodies and the
	// next incremental build can skip the optimizer for unchanged functions.
	if cache != nil {
		if flusher, ok := cache.(interface{ Flush() }); ok {
			flusher.Flush()
		}
	}
	return program, nil
}

// typedIRFunctionCache returns the per-function C emission cache used by
// incremental builds. It is keyed by program identity and disabled without
// -cache.
func typedIRFunctionCache(program, context string, enabled bool) typedir.EmitterCache {
	if !enabled {
		return nil
	}
	// Defines and imported header contents affect lowering even when the
	// emitted preamble happens to stay identical; fold them into the cache
	// identity so a -D change can never serve stale function bodies.
	// Compiler identity guards against codegen/lowering changes that do not
	// change any source content.
	identity := ""
	if exe, err := os.Executable(); err == nil {
		if fi, err := os.Stat(exe); err == nil {
			identity = fmt.Sprintf(":%d:%d", fi.Size(), fi.ModTime().Unix()/60)
		}
	}
	program = program + "-" + computeChecksum(context+identity)
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		base = os.TempDir()
	}
	return typedir.NewDiskEmitterCache(filepath.Join(base, "ahoy", "build", "typedir-fn", program))
}

// emitTypedIRC emits the C11 translation unit from an already lowered and
// optimized typed-IR program.
func emitTypedIRC(program *typedir.Program) (string, map[string]string, error) {
	return emitTypedIRCWithCache(program, nil)
}

func emitTypedIRCWithCache(program *typedir.Program, cache typedir.EmitterCache) (string, map[string]string, error) {
	setTypedIRRuntimeOptions()
	c, err := typedir.EmitC11WithCache(program, cache)
	if err != nil {
		return "", nil, err
	}
	return "", map[string]string{"main.c": c}, nil
}

// generateTypedIRC is the separate experimental backend path. The legacy
// generateC function remains untouched and remains the default.
func generateTypedIRC(ast *ahoy.ASTNode, sourceFile string, packageASTs []*ahoy.ASTNode) (string, map[string]string, error) {
	program, err := buildTypedIRProgram(ast, sourceFile, packageASTs)
	if err != nil {
		return "", nil, err
	}
	return emitTypedIRC(program)
}
