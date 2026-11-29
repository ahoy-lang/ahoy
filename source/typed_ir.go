package main

import (
	ahoy "ahoy"

	"ahoy/source/internal/typedir"
)

func setTypedIRDefines(defines []string) { typedir.SetDefines(defines) }

// buildTypedIRProgram is the lowering + optimization stage shared by the
// normal compiler path and the lowered-IR cache.
func buildTypedIRProgram(ast *ahoy.ASTNode, sourceFile string, packageASTs []*ahoy.ASTNode) (*typedir.Program, error) {
	program, err := typedir.Build(ast, sourceFile, packageASTs...)
	if err != nil {
		return nil, err
	}
	// The SSA-style optimization stage runs on the verified IR before any
	// backend emits code. Every backend consumes the same folded program.
	typedir.Optimize(program)
	return program, nil
}

// emitTypedIRC emits the C11 translation unit from an already lowered and
// optimized typed-IR program.
func emitTypedIRC(program *typedir.Program) (string, map[string]string, error) {
	c, err := typedir.EmitC11(program)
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
