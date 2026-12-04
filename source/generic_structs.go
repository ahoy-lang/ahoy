package main

import (
	"strings"

	"ahoy"
)

// Generic structs are monomorphized before codegen, the same way generic
// functions are. Only explicitly annotated uses (`Box[int]`) and object
// literals assigned to those annotations are specialized today; generic
// methods whose receiver is `Box[T]` are cloned for every concrete tuple.
func (gen *CodeGenerator) specializeGenericStructs(ast *ahoy.ASTNode) {
	defs := map[string]*ahoy.ASTNode{}
	var collectDefs func(*ahoy.ASTNode)
	collectDefs = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_STRUCT_DECLARATION && len(n.GenericParams()) > 0 {
			defs[n.Value] = n
		}
		for _, c := range n.Children {
			collectDefs(c)
		}
	}
	collectDefs(ast)
	if len(defs) == 0 {
		return
	}

	genericNames := map[string]bool{}
	for _, def := range defs {
		for _, name := range def.GenericParams() {
			genericNames[name] = true
		}
	}
	var collectGenericNames func(*ahoy.ASTNode)
	collectGenericNames = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_FUNCTION {
			for _, name := range n.GenericParams() {
				genericNames[name] = true
			}
		}
		for _, c := range n.Children {
			collectGenericNames(c)
		}
	}
	collectGenericNames(ast)

	uses := map[string]map[string][]string{}
	specOfBase := map[string]string{} // base -> last specialized spelling (for one-use literals)
	record := func(t string) string {
		t = strings.TrimSpace(strings.TrimPrefix(t, "own "))
		open := strings.IndexByte(t, '[')
		if open <= 0 || !strings.HasSuffix(t, "]") {
			return t
		}
		base := t[:open]
		def := defs[base]
		if def == nil {
			return t
		}
		args := splitGenericArgs(t[open+1 : len(t)-1])
		if len(args) == 0 {
			return t
		}
		for _, a := range args {
			if genericNames[a] {
				// A declaration/receiver still uses a type variable; it is
				// not a concrete monomorphization yet.
				return t
			}
		}
		if !constraintsAllow(def, args) {
			return t // error already reported
		}
		key := strings.Join(args, ",")
		if uses[base] == nil {
			uses[base] = map[string][]string{}
		}
		uses[base][key] = args
		spec := genericNameFor(base, args)
		specOfBase[base] = spec
		return spec
	}

	var walk func(*ahoy.ASTNode)
	walk = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		n.DataType = record(n.DataType)
		if n.Type == ahoy.NODE_VARIABLE_DECLARATION && len(n.Children) > 0 {
			child := n.Children[0]
			if child != nil && child.Type == ahoy.NODE_OBJECT_LITERAL {
				if defs[child.Value] != nil {
					if spec := specOfBase[child.Value]; spec != "" {
						child.Value = spec
					}
				}
			}
		}
		if n.Type == ahoy.NODE_OBJECT_LITERAL {
			if defs[n.Value] != nil {
				if spec := specOfBase[n.Value]; spec != "" {
					n.Value = spec
				}
			}
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(ast)
	// Params and return types may not carry a DataType via the generic walk
	// order above (the function node itself does, and params are children), so
	// the recursive walk already visited them.

	clones := map[string]map[string]*ahoy.ASTNode{}
	specDefs := map[string]*ahoy.ASTNode{}
	methodClones := map[*ahoy.ASTNode][]*ahoy.ASTNode{}
	genericMethods := map[*ahoy.ASTNode]bool{}

	// Repeatedly expand nested generic uses (`Box[Box[int]>`) until no new
	// concrete tuples appear.
	for {
		progress := false
		for base, def := range defs {
			for key, args := range uses[base] {
				if clones[base] != nil && clones[base][key] != nil {
					continue
				}
				progress = true
				clone := cloneASTForSpecialization(def)
				clone.Value = genericNameFor(base, args)
				clone.SetGenericParams(nil, nil)
				subst := map[string]string{}
				params := def.GenericParams()

				for i, name := range params {
					if i < len(args) {
						subst[name] = args[i]
					}
				}
				var fix func(*ahoy.ASTNode)
				fix = func(n *ahoy.ASTNode) {
					if n == nil {
						return
					}
					n.DataType = record(substituteGenericType(n.DataType, subst))
					if n.Type == ahoy.NODE_OBJECT_LITERAL {
						if defs[n.Value] != nil {
							if spec := specOfBase[n.Value]; spec != "" {
								n.Value = spec
							}
						}
					}
					for _, c := range n.Children {
						fix(c)
					}
				}
				fix(clone)
				if clones[base] == nil {
					clones[base] = map[string]*ahoy.ASTNode{}
				}
				clones[base][key] = clone
				specDefs[clone.Value] = clone
			}
		}
		if !progress {
			break
		}
	}

	// Nested constructor literals need their field's concrete type:
	// `Nested{inner: Box{value: 5}}` must make the inner literal Box[int].
	var fixObject func(n *ahoy.ASTNode, typeName string)
	fixObject = func(n *ahoy.ASTNode, typeName string) {
		if n == nil || n.Type != ahoy.NODE_OBJECT_LITERAL {
			return
		}
		def := specDefs[typeName]
		if def == nil {
			return
		}
		for _, prop := range n.Children {
			if prop == nil || prop.Type != ahoy.NODE_OBJECT_PROPERTY || len(prop.Children) == 0 {
				continue
			}
			child := prop.Children[0]
			var fieldType string
			for _, f := range def.Children {
				if f != nil && f.Value == prop.Value {
					fieldType = f.DataType
					break
				}
			}
			if child.Type == ahoy.NODE_OBJECT_LITERAL {
				if fieldType != "" && (defs[child.Value] != nil || specDefs[child.Value] != nil) {
					child.Value = fieldType
				}
				fixObject(child, child.Value)
			}
		}
	}
	var fixObjects func(*ahoy.ASTNode)
	fixObjects = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_VARIABLE_DECLARATION && len(n.Children) > 0 &&
			n.Children[0] != nil && n.Children[0].Type == ahoy.NODE_OBJECT_LITERAL {
			fixObject(n.Children[0], n.DataType)
			if specDefs[n.DataType] != nil {
				n.Children[0].Value = n.DataType
			}
		}
		if n.Type == ahoy.NODE_OBJECT_LITERAL {
			if specDefs[n.Value] != nil {
				fixObject(n, n.Value)
			}
		}
		for _, c := range n.Children {
			fixObjects(c)
		}
	}
	fixObjects(ast)

	// Clone generic methods for every concrete receiver tuple. Only methods
	// whose receiver base is a generic struct are touched.
	var collectMethods func(*ahoy.ASTNode)
	collectMethods = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_FUNCTION && n.Method != nil {
			if base := genericBaseOf(n.Method.Receiver, defs); base != "" {
				genericMethods[n] = true
				for key, args := range uses[base] {
					clone := cloneASTForSpecialization(n)
					subst := map[string]string{}
					for i, name := range defs[base].GenericParams() {
						if i < len(args) {
							subst[name] = args[i]
						}
					}
					var fix func(*ahoy.ASTNode)
					fix = func(x *ahoy.ASTNode) {
						if x == nil {
							return
						}
						x.DataType = record(substituteGenericType(x.DataType, subst))
						for _, c := range x.Children {
							fix(c)
						}
					}
					fix(clone)
					recv := genericNameFor(base, args)
					mi := *n.Method
					mi.Receiver = recv
					clone.Method = &mi
					clone.Value = ahoy.MangleMethodName(recv, n.Method.Name)
					methodClones[n] = append(methodClones[n], clone)
					_ = key
				}
			}
		}
		for _, c := range n.Children {
			collectMethods(c)
		}
	}
	collectMethods(ast)

	var replace func(*ahoy.ASTNode) []*ahoy.ASTNode
	replace = func(n *ahoy.ASTNode) []*ahoy.ASTNode {
		if n == nil {
			return nil
		}
		if n.Type == ahoy.NODE_STRUCT_DECLARATION {
			if _, generic := defs[n.Value]; generic {
				var out []*ahoy.ASTNode
				for _, key := range sortedMapKeys(clones[n.Value]) {
					out = append(out, clones[n.Value][key])
				}
				return out
			}
		}
		if n.Type == ahoy.NODE_FUNCTION && genericMethods[n] {
			return methodClones[n]
		}
		out := make([]*ahoy.ASTNode, 0, len(n.Children))
		for _, c := range n.Children {
			out = append(out, replace(c)...)
		}
		n.Children = out
		return []*ahoy.ASTNode{n}
	}
	replace(ast)
}

func sortedMapKeys(m map[string]*ahoy.ASTNode) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// Keep deterministic output without pulling sort into every caller.
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

func genericBaseOf(t string, defs map[string]*ahoy.ASTNode) string {
	t = strings.TrimSpace(strings.TrimPrefix(t, "own "))
	open := strings.IndexByte(t, '[')
	if open <= 0 || !strings.HasSuffix(t, "]") {
		return ""
	}
	if defs[t[:open]] == nil {
		return ""
	}
	return t[:open]
}

func splitGenericArgs(s string) []string {
	var out []string
	start, depth := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '[', '<':
			depth++
		case ']', '>':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	if v := strings.TrimSpace(s[start:]); v != "" {
		out = append(out, v)
	}
	return out
}

func substituteGenericType(t string, subst map[string]string) string {
	if len(subst) == 0 || t == "" {
		return t
	}
	var b strings.Builder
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
			word := t[i:j]
			if repl, ok := subst[word]; ok {
				b.WriteString(repl)
			} else {
				b.WriteString(word)
			}
			i = j
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func constraintsAllow(def *ahoy.ASTNode, args []string) bool {
	cons := def.GenericConstraints()
	if len(cons) == 0 {
		return true
	}
	params := def.GenericParams()
	for i, arg := range args {
		if i >= len(params) {
			break
		}
		allowed := cons[params[i]]
		if len(allowed) == 0 {
			continue
		}
		ok := false
		for _, a := range allowed {
			if constraintMatches(a, arg) {
				ok = true
				break
			}
		}
		if !ok {
			genericSpecializationError("generic parameter '%s' of '%s' does not allow type '%s' (allowed: %s)", params[i], def.Value, arg, strings.Join(allowed, ", "))
			return false
		}
	}
	return true
}

func constraintMatches(allowed, concrete string) bool {
	concrete = strings.TrimSpace(strings.TrimPrefix(concrete, "own "))
	switch allowed {
	case "any", "generic":
		return true
	case "numeric", "number":
		switch concrete {
		case "int", "float", "double", "f32", "i8", "u8", "i16", "u16", "i32", "u32", "i64", "u64", "intptr_t", "uintptr_t", "size_t":
			return true
		}
		return false
	case "integer", "int":
		switch concrete {
		case "int", "i8", "u8", "i16", "u16", "i32", "u32", "i64", "u64", "intptr_t", "uintptr_t", "size_t":
			return true
		}
		return false
	case "string", "error":
		return concrete == "string" || concrete == "error" || concrete == "char*"
	}
	return allowed == concrete
}

func (gen *CodeGenerator) checkGenericFunctionShapes(ast *ahoy.ASTNode) {
	if ast == nil {
		return
	}
	if ast.Type == ahoy.NODE_FUNCTION {
		params := []*ahoy.ASTNode{}
		if len(ast.Children) > 0 && ast.Children[0] != nil {
			params = ast.Children[0].Children
		}
		declared := ast.GenericParams()
		hasGeneric := len(declared) > 0
		for _, p := range params {
			if p != nil && strings.HasPrefix(p.DataType, "generic") {
				hasGeneric = true
				break
			}
		}
		if hasGeneric {
			for _, p := range params {
				if p != nil && p.DefaultValue != nil {
					genericSpecializationError("generic function '%s' has a default parameter '%s'; default arguments are not supported in generic specializations yet", ast.Value, p.Value)
				}
				if len(declared) > 0 && p != nil && p.DataType != "" && !strings.HasPrefix(p.DataType, "generic") {
					genericSpecializationError("generic function '%s' mixes generic and typed parameters (%s: %s); this is not supported yet", ast.Value, p.Value, p.DataType)
				}
			}
		}
	}
	for _, c := range ast.Children {
		gen.checkGenericFunctionShapes(c)
	}
}
