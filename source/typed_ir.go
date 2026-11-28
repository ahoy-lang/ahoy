package main

import (
	ahoy "ahoy"

	"ahoy/source/internal/typedir"
)

// generateTypedIRC is the separate experimental backend path. The legacy
// generateC function remains untouched and remains the default.
func generateTypedIRC(ast *ahoy.ASTNode, sourceFile string) (string, map[string]string, error) {
	program, err := typedir.Build(ast, sourceFile)
	if err != nil {
		return "", nil, err
	}
	c, err := typedir.EmitC11(program)
	if err != nil {
		return "", nil, err
	}
	return "", map[string]string{"main.c": c}, nil
}
