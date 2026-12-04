package main

import (
	"fmt"
	"os"
	"strings"

	"ahoy"
)

// cloneASTForSpecialization makes a deep copy of a function subtree. Generic
// functions are specialised by cloning their AST with concrete parameter
// types, so the ordinary code generator sees plain typed functions and needs
// no knowledge of generics.
func cloneASTForSpecialization(n *ahoy.ASTNode) *ahoy.ASTNode {
	if n == nil {
		return nil
	}
	c := *n
	// A shallow clone shares the extra record, so clearing generic metadata
	// on a clone would clear the declaration it came from.
	c.EnsureOwnExtra()
	c.Children = nil
	for _, ch := range n.Children {
		c.Children = append(c.Children, cloneASTForSpecialization(ch))
	}
	c.DefaultValue = cloneASTForSpecialization(n.DefaultValue)
	return &c
}

func genericParamCount(fn *ahoy.ASTNode) int {
	if fn == nil || fn.Type != ahoy.NODE_FUNCTION || len(fn.Children) == 0 {
		return 0
	}
	params := fn.Children[0]
	if params == nil || params.Type != ahoy.NODE_BLOCK {
		return 0
	}
	n := 0
	for _, p := range params.Children {
		if p != nil && p.Type == ahoy.NODE_IDENTIFIER && strings.HasPrefix(p.DataType, "generic") {
			n++
		} else {
			// Mixed generic/typed signatures are not supported yet.
			return 0
		}
	}
	return n
}

func genericNameFor(fn string, types []string) string {
	var b strings.Builder
	b.WriteString(fn)
	b.WriteString("__gen_")
	for i, t := range types {
		if i > 0 {
			b.WriteByte('_')
		}
		t = strings.TrimPrefix(t, "own ")
		t = strings.NewReplacer("[", "_", "]", "_", "<", "_", ">", "_", ",", "_", " ", "_", "*", "ptr").Replace(t)
		b.WriteString(t)
	}
	return b.String()
}

// basicLiteralType is a fallback for arguments whose static type is not yet
// known during the specialisation pass (for example a literal in a function
// whose locals have not been scanned). It covers the cases the language can
// infer without any symbol tables.
func basicLiteralType(n *ahoy.ASTNode) string {
	if n == nil {
		return ""
	}
	switch n.Type {
	case ahoy.NODE_NUMBER:
		if strings.Contains(n.Value, ".") {
			return "float"
		}
		return "int"
	case ahoy.NODE_STRING, ahoy.NODE_RAW_STRING, ahoy.NODE_F_STRING, ahoy.NODE_STRING_SLICE:
		return "string"
	case ahoy.NODE_BOOLEAN:
		return "bool"
	case ahoy.NODE_CHAR:
		return "char"
	case ahoy.NODE_ARRAY_LITERAL:
		if len(n.Children) > 0 {
			return "array[" + basicLiteralType(n.Children[0]) + "]"
		}
		return "array"
	case ahoy.NODE_DICT_LITERAL:
		return "dict"
	case ahoy.NODE_NULL_LITERAL:
		return ""
	}
	return ""
}

func genericSpecializationError(format string, args ...interface{}) {
	codegenFatalErrors++
	fmt.Fprintf(os.Stderr, "error: "+format+"\n", args...)
}

func usableSpecializationType(t string) bool {
	switch t {
	case "", "unknown", "generic", "any", "null", "void":
		return false
	}
	return true
}

// specializeImplicitGenerics replaces every function with implicit generic
// parameters by one concrete clone per distinct call-site type tuple. The
// clones are named <name>__gen_<types> and all calls are rewritten to them.
// programHasGenerics checks only declaration nodes, never function bodies.
// The parser records HasGenerics on generic functions, so a program with no
// generics costs a handful of pointer checks instead of a full AST walk.
func programHasGenerics(n *ahoy.ASTNode) bool {
	if n == nil {
		return false
	}
	if n.Type == ahoy.NODE_FUNCTION && n.HasGenerics {
		return true
	}
	for _, ch := range n.Children {
		if ch != nil && (ch.Type == ahoy.NODE_PROGRAM || ch.Type == ahoy.NODE_FUNCTION) {
			if programHasGenerics(ch) {
				return true
			}
		}
	}
	return false
}

func (gen *CodeGenerator) specializeImplicitGenerics(ast *ahoy.ASTNode) {
	if !programHasGenerics(ast) {
		return
	}

	functions := map[string]*ahoy.ASTNode{}
	var collectFunctions func(*ahoy.ASTNode)
	collectFunctions = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_FUNCTION && genericParamCount(n) > 0 {
			functions[n.Value] = n
		}
		for _, ch := range n.Children {
			collectFunctions(ch)
		}
	}
	collectFunctions(ast)
	if len(functions) == 0 {
		return
	}

	// Local variable types, used to resolve identifier arguments while
	// inferring a call's type tuple.
	localVars := map[string]map[string]string{"": {}}
	var collectLocals func(*ahoy.ASTNode, string)
	collectLocals = func(n *ahoy.ASTNode, current string) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_FUNCTION {
			current = n.Value
			if _, ok := localVars[current]; !ok {
				localVars[current] = map[string]string{}
			}
		}
		if n.Type == ahoy.NODE_VARIABLE_DECLARATION || n.Type == ahoy.NODE_ASSIGNMENT {
			t := strings.TrimSpace(n.DataType)
			if !usableSpecializationType(t) && len(n.Children) > 0 {
				saved := gen.functionVars
				gen.functionVars = localVars[current]
				t = gen.inferType(n.Children[0])
				gen.functionVars = saved
				if !usableSpecializationType(t) {
					t = basicLiteralType(n.Children[0])
				}
			}
			if usableSpecializationType(t) {
				localVars[current][n.Value] = t
			}
		}
		for _, ch := range n.Children {
			collectLocals(ch, current)
		}
	}
	collectLocals(ast, "")

	// Find concrete type tuples at each call site and rewrite calls.
	tuples := map[string][]string{}
	var rewriteCalls func(*ahoy.ASTNode, string)
	rewriteCalls = func(n *ahoy.ASTNode, current string) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_FUNCTION {
			current = n.Value
		}
		if n.Type == ahoy.NODE_CALL {
			if fn, ok := functions[n.Value]; ok {
				count := genericParamCount(fn)
				if len(n.Children) == count {
					types := make([]string, count)
					ok := true
					saved := gen.functionVars
					if vars, exists := localVars[current]; exists {
						gen.functionVars = vars
					}
					varTypes := map[string]string{}
					params := fn.Children[0].Children
					for i, arg := range n.Children {
						t := gen.inferType(arg)
						if !usableSpecializationType(t) {
							t = basicLiteralType(arg)
						}
						if !usableSpecializationType(t) {
							ok = false
							break
						}
						// Repeated uses of the same [T] must agree.
						if gv := params[i].GenericVar; gv != "" {
							if seen, exists := varTypes[gv]; exists && seen != t {
								genericSpecializationError("generic type variable '%s' used with both '%s' and '%s' at line %d", gv, seen, t, n.Line)
								ok = false
								break
							}
							varTypes[gv] = t
						}
						types[i] = t
					}
					gen.functionVars = saved
					if ok {
						// Function-level constraints: [T: numeric] etc.
						for gv, allowed := range fn.GenericConstraints() {
							concrete := varTypes[gv]
							if concrete == "" {
								continue
							}
							matched := false
							for _, a := range allowed {
								if constraintMatches(a, concrete) {
									matched = true
									break
								}
							}
							if !matched {
								genericSpecializationError("generic parameter '%s' of '%s' does not allow type '%s' (allowed: %s)", gv, fn.Value, concrete, strings.Join(allowed, ", "))
								ok = false
								break
							}
						}
					}
					if ok {
						key := strings.Join(types, ",")
						tuples[n.Value+"|"+key] = types
						n.Value = genericNameFor(n.Value, types)
					} else {
						genericSpecializationError("cannot infer generic type for call to '%s' (line %d); pass a value with a known type", n.Value, n.Line)
					}
				}
			}
		}
		for _, ch := range n.Children {
			rewriteCalls(ch, current)
		}
	}
	rewriteCalls(ast, "")

	// Build one clone per tuple, with concrete parameter types and renamed
	// self-calls (recursion uses the same specialisation).
	clones := map[string][]*ahoy.ASTNode{}
	for name, fn := range functions {
		for key, types := range tuples {
			parts := strings.SplitN(key, "|", 2)
			if len(parts) != 2 || parts[0] != name {
				continue
			}
			clone := cloneASTForSpecialization(fn)
			clone.Value = genericNameFor(name, types)
			clone.HasGenerics = false
			params := clone.Children[0]
			for i, p := range params.Children {
				p.DataType = strings.TrimPrefix(types[i], "own ")
				p.GenericVar = ""
			}
			if gv := clone.GenericVar; gv != "" {
				for i, p := range fn.Children[0].Children {
					if p.GenericVar == gv && i < len(types) {
						clone.DataType = strings.TrimPrefix(types[i], "own ")
						clone.GenericVar = ""
						break
					}
				}
			}
			var renameSelf func(*ahoy.ASTNode)
			renameSelf = func(n *ahoy.ASTNode) {
				if n == nil {
					return
				}
				if n.Type == ahoy.NODE_CALL && n.Value == name {
					n.Value = clone.Value
				}
				for _, ch := range n.Children {
					renameSelf(ch)
				}
			}
			renameSelf(clone)
			clones[name] = append(clones[name], clone)
		}
	}

	// Replace the original generic functions with their clones. An unused
	// generic function has no clones and is simply dropped.
	var replace func(n *ahoy.ASTNode) []*ahoy.ASTNode
	replace = func(n *ahoy.ASTNode) []*ahoy.ASTNode {
		if n == nil {
			return nil
		}
		if n.Type == ahoy.NODE_FUNCTION {
			if cs, ok := clones[n.Value]; ok {
				return cs
			}
			if _, isGeneric := functions[n.Value]; isGeneric {
				return nil
			}
			return []*ahoy.ASTNode{n}
		}
		out := make([]*ahoy.ASTNode, 0, len(n.Children))
		for _, ch := range n.Children {
			out = append(out, replace(ch)...)
		}
		n.Children = out
		return []*ahoy.ASTNode{n}
	}
	replace(ast)
}
