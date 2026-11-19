package ahoy

// CollectStructs builds the program-wide struct table from parsed files.
//
// A multi-file package is parsed one file at a time, so a checker running on
// one file only knows the structs that file declared. Method declarations and
// function-valued field calls (Node.ready(...)) need the receiver/field type,
// which may live in a sibling file. The program lint pass seeds every file's
// checker with this table so cross-file methods and callback fields resolve
// the same way free functions already do via DeclaredNames.
func CollectStructs(roots ...*ASTNode) map[string]*StructDefinition {
	p := newParser(nil, "", true)
	var walk func(n *ASTNode)
	walk = func(n *ASTNode) {
		if n == nil {
			return
		}
		if n.Type == NODE_STRUCT_DECLARATION {
			p.storeStructDefinition(n, n.Line)
			return
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	for _, r := range roots {
		walk(r)
	}
	return p.structs
}

// CollectEnums is the enum twin of CollectStructs: methods can attach to an
// enum, and a method declared in a sibling file has to see the enum's members
// to validate.
func CollectEnums(roots ...*ASTNode) map[string]*EnumDefinition {
	out := map[string]*EnumDefinition{}
	var walk func(n *ASTNode)
	walk = func(n *ASTNode) {
		if n == nil {
			return
		}
		if n.Type == NODE_ENUM_DECLARATION {
			members := make([]*ASTNode, len(n.Children))
			copy(members, n.Children)
			out[n.Value] = &EnumDefinition{Name: n.Value, Members: members, Line: n.Line}
			return
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	for _, r := range roots {
		walk(r)
	}
	return out
}
