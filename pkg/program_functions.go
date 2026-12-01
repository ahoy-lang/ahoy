package ahoy

// CollectFunctions walks roots and returns user-defined free functions keyed
// by their declared name. Methods are excluded: they are registered under
// mangled names by CollectMethods. The result lets a file of a multi-file
// program validate calls to functions declared in its sibling files — without
// it, checkArguments has no signature to check against and silently accepts
// every argument list.
func CollectFunctions(roots ...*ASTNode) map[string]*FunctionSignature {
	out := map[string]*FunctionSignature{}
	var walk func(n *ASTNode)
	walk = func(n *ASTNode) {
		if n == nil {
			return
		}
		if n.Type == NODE_FUNCTION && n.Method == nil {
			out[n.Value] = signatureOfFunctionNode(n)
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
