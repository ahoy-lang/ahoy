package main

import (
	ahoy "ahoy"

	"ahoy/source/internal/typedir"
)

func setTypedIRDefines(defines []string) { typedir.SetDefines(defines) }

// generateTypedIRC is the separate experimental backend path. The legacy
// generateC function remains untouched and remains the default.
func generateTypedIRC(ast *ahoy.ASTNode, sourceFile string, packageASTs []*ahoy.ASTNode) (string, map[string]string, error) {
	program, err := typedir.Build(ast, sourceFile, packageASTs...)
	if err != nil {
		return "", nil, err
	}
	// SSA-style optimization runs on the verified IR before any backend emits
	// code. Both the C11 backend and future backends consume the same folded
	// program.
	typedir.Optimize(program)
	c, err := typedir.EmitC11(program)
	if err != nil {
		return "", nil, err
	}
	return "", map[string]string{"main.c": c}, nil
}
