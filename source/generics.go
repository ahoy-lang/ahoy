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

// genericTemplateForParam returns the type expression with generic variables
// left symbolic. Named generic direct parameters are stored as DataType
// "generic" plus GenericVar; composite parameters keep their spelling
// (array[T], dict[string,T], Box[T], fn|T|->T). Implicit untyped parameters
// receive a synthetic variable so they share the same inference path.
func genericTemplateForParam(p *ahoy.ASTNode, index int) string {
	if p == nil {
		return ""
	}
	if p.GenericVar != "" {
		return p.GenericVar
	}
	if strings.HasPrefix(p.DataType, "generic") && !strings.ContainsAny(p.DataType, "[<|") {
		if p.DataType == "generic" {
			return fmt.Sprintf("__G%d", index)
		}
		// own generic
		return fmt.Sprintf("__G%d", index)
	}
	return strings.TrimPrefix(p.DataType, "own ")
}

// genericVarNamesFor returns the ordered variables a call specialization is
// keyed by. Named [T, U] declarations use declaration order; implicit generic
// parameters use synthetic names in parameter order.
func genericVarNamesFor(fn *ahoy.ASTNode) []string {
	if fn == nil || fn.Type != ahoy.NODE_FUNCTION || len(fn.Children) == 0 || fn.Children[0] == nil {
		return nil
	}
	if named := fn.GenericParams(); len(named) > 0 {
		// Include any additional untyped parameters not covered by the
		// declaration so mixed signatures still specialize correctly.
		out := append([]string(nil), named...)
		seen := map[string]bool{}
		for _, v := range out {
			seen[v] = true
		}
		for i, p := range fn.Children[0].Children {
			if p == nil {
				continue
			}
			if gv := p.GenericVar; gv != "" {
				if !seen[gv] {
					out = append(out, gv)
					seen[gv] = true
				}
				continue
			}
			if p.DataType == "generic" || p.DataType == "own generic" {
				syn := fmt.Sprintf("__G%d", i)
				if !seen[syn] {
					out = append(out, syn)
					seen[syn] = true
				}
			}
		}
		return out
	}
	var out []string
	for i, p := range fn.Children[0].Children {
		if p == nil {
			continue
		}
		if p.GenericVar != "" {
			out = append(out, p.GenericVar)
			continue
		}
		if strings.HasPrefix(p.DataType, "generic") {
			out = append(out, fmt.Sprintf("__G%d", i))
		}
	}
	return out
}

func genericParamCount(fn *ahoy.ASTNode) int {
	return len(genericVarNamesFor(fn))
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

// programHasGenerics checks only declaration nodes, never function bodies.
// The parser records HasGenerics on generic functions, so a program with no
// generics costs a handful of pointer checks instead of a full AST walk.
func programHasGenerics(n *ahoy.ASTNode) bool {
	if n == nil {
		return false
	}
	if n.Type == ahoy.NODE_FUNCTION && (n.HasGenerics || len(n.GenericParams()) > 0) {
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

// typeTemplateMentionsVar reports whether t contains any of vars as a whole
// identifier. It is used to skip concrete parameters during unification.
func typeTemplateMentionsVar(t string, vars map[string]bool) bool {
	for i := 0; i < len(t); {
		c := t[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' {
			j := i + 1
			for j < len(t) {
				d := t[j]
				if (d >= 'a' && d <= 'z') || (d >= 'A' && d <= 'Z') || (d >= '0' && d <= '9') || d == '_' {
					j++
					continue
				}
				break
			}
			if vars[t[i:j]] {
				return true
			}
			i = j
			continue
		}
		i++
	}
	return false
}

// unifyGenericTemplate matches a symbolic parameter type against a concrete
// argument type, binding T/U/K/V. Composite containers (array[T], dict[K,V],
// Box[T], fn|T|->U) unify structurally.
func unifyGenericTemplate(template, actual string, vars map[string]bool, subst map[string]string) bool {
	template = strings.TrimPrefix(strings.TrimSpace(template), "own ")
	actual = strings.TrimPrefix(strings.TrimSpace(actual), "own ")
	if template == "" || actual == "" {
		return false
	}
	if vars[template] {
		if seen, ok := subst[template]; ok {
			return seen == actual || seen == "array" || actual == "array"
		}
		subst[template] = actual
		return true
	}
	if !typeTemplateMentionsVar(template, vars) {
		return true // concrete parameter: checker owns compatibility
	}
	// Function types: fn|T,int|->U.
	if strings.HasPrefix(template, "fn|") || strings.HasPrefix(template, "fn(") {
		tparams, tret, tok := ahoy.ParseFunctionType(template)
		aparams, aret, aok := ahoy.ParseFunctionType(actual)
		if !tok || !aok || len(tparams) != len(aparams) {
			return false
		}
		for i := range tparams {
			if !unifyGenericTemplate(tparams[i], aparams[i], vars, subst) {
				return false
			}
		}
		return unifyGenericTemplate(tret, aret, vars, subst)
	}
	// Generic / collection suffix: base[args] or base<args>.
	open := strings.IndexAny(template, "[<")
	if open <= 0 {
		return false
	}
	closeCh := byte(']')
	if template[open] == '<' {
		closeCh = '>'
	}
	if template[len(template)-1] != closeCh {
		return false
	}
	base := template[:open]
	actualBase := actual
	if strings.HasPrefix(actualBase, "struct:") {
		actualBase = strings.TrimPrefix(actualBase, "struct:")
	}
	if !strings.HasPrefix(actualBase, base) {
		return false
	}
	aopen := strings.IndexAny(actualBase, "[<")
	if aopen <= 0 {
		return false
	}
	if actualBase[len(actualBase)-1] != closeCh {
		return false
	}
	targs := splitGenericArgs(template[open+1 : len(template)-1])
	aargs := splitGenericArgs(actualBase[aopen+1 : len(actualBase)-1])
	if len(targs) != len(aargs) {
		return false
	}
	for i := range targs {
		if !unifyGenericTemplate(targs[i], aargs[i], vars, subst) {
			return false
		}
	}
	return true
}

// specializeImplicitGenerics replaces every function with generic parameters
// by one concrete clone per distinct call-site type substitution. The clones
// are named <name>__gen_<types> and all calls are rewritten to them.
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
		if n.Type == ahoy.NODE_FUNCTION && (genericParamCount(n) > 0 || len(n.GenericParams()) > 0) {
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
	// Every declared function, used to type `&fn` arguments before the
	// ordinary signature scan runs (the specializer executes before it).
	declFns := map[string]*ahoy.ASTNode{}
	var collectDecls func(*ahoy.ASTNode)
	collectDecls = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_FUNCTION {
			declFns[n.Value] = n
		}
		for _, ch := range n.Children {
			collectDecls(ch)
		}
	}
	collectDecls(ast)
	functionTypeForDecl := func(fn *ahoy.ASTNode) string {
		if fn == nil || len(fn.Children) == 0 || fn.Children[0] == nil {
			return ""
		}
		params := []string{}
		for i, p := range fn.Children[0].Children {
			if p == nil {
				continue
			}
			pt := genericTemplateForParam(p, i)
			if pt == "" || pt == "generic" || pt == "own generic" {
				pt = "any"
			}
			params = append(params, pt)
		}
		ret := fn.DataType
		if fn.GenericVar != "" {
			ret = fn.GenericVar
		}
		if ret == "" || ret == "infer" {
			ret = "int"
		}
		return ahoy.FormatFunctionType(params, ret)
	}
	inferArgType := func(arg *ahoy.ASTNode) string {
		if arg == nil {
			return ""
		}
		if arg.Type == ahoy.NODE_CALL && gen.genericCallTypes != nil {
			if t, ok := gen.genericCallTypes[arg]; ok && t != "" {
				return t
			}
		}
		if arg.Type == ahoy.NODE_UNARY_OP && arg.Value == "&" && len(arg.Children) == 1 &&
			arg.Children[0] != nil && arg.Children[0].Type == ahoy.NODE_IDENTIFIER {
			if fn, ok := declFns[arg.Children[0].Value]; ok {
				if ft := functionTypeForDecl(fn); ft != "" {
					return ft
				}
			}
		}
		t := gen.inferType(arg)
		if !usableSpecializationType(t) {
			t = basicLiteralType(arg)
		}
		return t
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

	// Find concrete type substitutions at each call site and rewrite calls.
	tuples := map[string][]string{}
	var rewriteCalls func(*ahoy.ASTNode, string)
	rewriteCalls = func(n *ahoy.ASTNode, current string) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_FUNCTION {
			current = n.Value
		}
		// Specialize inner calls first so an outer generic call sees their
		// concrete return types (first(wrap("z"))).
		for _, ch := range n.Children {
			rewriteCalls(ch, current)
		}
		if n.Type == ahoy.NODE_CALL {
			if fn, ok := functions[n.Value]; ok {
				gvars := genericVarNamesFor(fn)
				params := fn.Children[0].Children
				if len(gvars) > 0 && len(n.Children) == len(params) {
					vars := map[string]bool{}
					for _, v := range gvars {
						vars[v] = true
					}
					subst := map[string]string{}
					ok := true
					saved := gen.functionVars
					if varsForCall, exists := localVars[current]; exists {
						gen.functionVars = varsForCall
					}
					for i, arg := range n.Children {
						template := genericTemplateForParam(params[i], i)
						if !typeTemplateMentionsVar(template, vars) {
							continue
						}
						t := inferArgType(arg)
						if !usableSpecializationType(t) {
							genericSpecializationError("cannot infer generic type for parameter %d of call to '%s' (line %d); pass a value with a known type or annotate the argument", i+1, n.Value, n.Line)
							ok = false
							break
						}
						if !unifyGenericTemplate(template, t, vars, subst) {
							genericSpecializationError("generic parameter of '%s' cannot be inferred from argument %d (type '%s', parameter '%s') at line %d", n.Value, i+1, t, template, n.Line)
							ok = false
							break
						}
					}
					gen.functionVars = saved
					if ok {
						types := make([]string, len(gvars))
						for i, gv := range gvars {
							concrete := subst[gv]
							if concrete == "" {
								genericSpecializationError("generic parameter '%s' of '%s' was not used by any argument at line %d", gv, n.Value, n.Line)
								ok = false
								break
							}
							types[i] = strings.TrimPrefix(concrete, "own ")
						}
						if ok {
							for gv, allowed := range fn.GenericConstraints() {
								concrete, bound := subst[gv]
								if !bound {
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
							// Record the specialized return type for enclosing
							// generic call inference and other earlier passes.
							ret := fn.DataType
							if fn.GenericVar != "" {
								ret = fn.GenericVar
							}
							if ret != "" && ret != "infer" && ret != "generic" {
								ret = substituteGenericType(ret, subst)
								if ret != "" && ret != "generic" {
									if gen.genericCallTypes == nil {
										gen.genericCallTypes = map[*ahoy.ASTNode]string{}
									}
									gen.genericCallTypes[n] = ret
								}
							}
							key := strings.Join(types, ",")
							tuples[n.Value+"|"+key] = types
							n.Value = genericNameFor(n.Value, types)
						}
					}
				}
			}
		}
	}
	rewriteCalls(ast, "")

	// Build one clone per tuple, substituting every occurrence of a type
	// variable in parameter/local/return annotations.
	clones := map[string][]*ahoy.ASTNode{}
	for name, fn := range functions {
		gvars := genericVarNamesFor(fn)
		for key, types := range tuples {
			parts := strings.SplitN(key, "|", 2)
			if len(parts) != 2 || parts[0] != name {
				continue
			}
			subst := map[string]string{}
			for i, gv := range gvars {
				if i < len(types) {
					subst[gv] = types[i]
				}
			}
			clone := cloneASTForSpecialization(fn)
			clone.Value = genericNameFor(name, types)
			clone.HasGenerics = false
			clone.SetGenericParams(nil, nil)
			// The call arguments were already rewritten for this tuple; only
			// recursion inside the body still needs the self-call rename.
			var fix func(*ahoy.ASTNode)
			fix = func(n *ahoy.ASTNode) {
				if n == nil {
					return
				}
				if n.GenericVar != "" {
					if repl, ok := subst[n.GenericVar]; ok {
						n.DataType = repl
					}
					n.GenericVar = ""
				}
				if n.DataType != "" {
					n.DataType = substituteGenericType(n.DataType, subst)
				}
				for _, ch := range n.Children {
					fix(ch)
				}
				fix(n.DefaultValue)
			}
			fix(clone)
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
