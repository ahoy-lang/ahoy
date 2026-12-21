package ahoy

import "testing"

// `extern` foreign declarations parse (signature only, no body), and
// type-keyword parameter names (`array`, `string`) are accepted.
func TestForeignDeclarationsParse(t *testing.T) {
	src := "program ftest\n" +
		"@ add2 |a:int, b:int| int extern\n" +
		"@ release_arr |array:intptr_t, i:int| extern\n" +
		"@ named_str |string:string| int extern\n" +
		"@ main || do\n\tr: int = add2(1, 2)\n\tprint(r)\n$\n"
	_, errs := ParseLintWithPath(Tokenize(src), "ftest.ahoy")
	for _, e := range errs {
		if !e.IsWarning() {
			t.Fatalf("foreign program should lint clean, got: %s (line %d)", e.Message, e.Line)
		}
	}
	ast, _ := ParseLintWithPath(Tokenize(src), "ftest.ahoy")
	found := map[string]bool{}
	var walk func(n *ASTNode)
	walk = func(n *ASTNode) {
		if n == nil {
			return
		}
		if n.Type == NODE_FUNCTION && n.IsForeign() {
			found[n.Value] = true
		}
		for _, ch := range n.Children {
			walk(ch)
		}
	}
	walk(ast)
	for _, want := range []string{"add2", "release_arr", "named_str"} {
		if !found[want] {
			t.Errorf("foreign function %s not marked foreign (found %v)", want, found)
		}
	}
}
