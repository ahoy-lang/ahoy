package main

import (
	"fmt"
	"sort"
	"strings"

	"ahoy"
)

// callTargetMain replaces the program's executable top level with a synthetic
// `@ main` that calls one declared function. Declarations are kept so the
// target (and anything it uses) is still generated; only top-level statements
// are dropped, since those belong to the original program's entry point.
func callTargetMain(ast *ahoy.ASTNode, target *ahoy.ASTNode) {
	kept := make([]*ahoy.ASTNode, 0, len(ast.Children)+1)
	for _, child := range ast.Children {
		if child == nil {
			continue
		}
		if child.Type == ahoy.NODE_FUNCTION && child.Value == "main" {
			continue
		}
		switch child.Type {
		case ahoy.NODE_FUNCTION,
			ahoy.NODE_VARIABLE_DECLARATION,
			ahoy.NODE_CONSTANT_DECLARATION,
			ahoy.NODE_GROUPED_CONSTANT_DECLARATION,
			ahoy.NODE_STRUCT_DECLARATION,
			ahoy.NODE_ENUM_DECLARATION,
			ahoy.NODE_SUM_DECLARATION,
			ahoy.NODE_ALIAS_DECLARATION,
			ahoy.NODE_DISTINCT_DECLARATION,
			ahoy.NODE_CONTRACT_DECLARATION,
			ahoy.NODE_PROGRAM_DECLARATION,
			ahoy.NODE_IMPORT_STATEMENT:
			kept = append(kept, child)
		}
	}

	call := &ahoy.ASTNode{
		Type:   ahoy.NODE_CALL,
		Value:  target.Value,
		Line:   target.Line,
		Column: target.Column,
		File:   target.File,
	}
	params := &ahoy.ASTNode{Type: ahoy.NODE_BLOCK, Line: target.Line, File: target.File}
	body := &ahoy.ASTNode{
		Type:     ahoy.NODE_BLOCK,
		Children: []*ahoy.ASTNode{call},
		Line:     target.Line,
		File:     target.File,
	}
	main := &ahoy.ASTNode{
		Type:     ahoy.NODE_FUNCTION,
		Value:    "main",
		Children: []*ahoy.ASTNode{params, body},
		Line:     target.Line,
		Column:   target.Column,
		File:     target.File,
	}
	ast.Children = append(kept, main)
}

// selectCallTarget resolves -call to a declared free function. Methods need a
// receiver and functions with required parameters need arguments, so those
// are rejected with a clear message rather than generating invalid code.
func selectCallTarget(ast *ahoy.ASTNode, name string) (*ahoy.ASTNode, error) {
	functions := ahoy.CollectFunctions(ast)
	signature, ok := functions[name]
	if !ok {
		names := make([]string, 0, len(functions))
		for candidate := range functions {
			names = append(names, candidate)
		}
		sort.Strings(names)
		return nil, fmt.Errorf("-call %q: no declared function with that name (declared: %s)",
			name, strings.Join(names, ", "))
	}
	fn := signature.FunctionNode
	if fn == nil || len(fn.Children) == 0 {
		return nil, fmt.Errorf("-call %q: function has no parameter list", name)
	}
	params := fn.Children[0]
	for _, param := range params.Children {
		if param == nil {
			continue
		}
		if param.DefaultValue == nil {
			return nil, fmt.Errorf("-call %q: function requires parameters; only no-argument functions can be run from an editor run button", name)
		}
	}
	return fn, nil
}
