package ahoy

import (
	"strings"
	"testing"
)

func lintWarnings(src string) []ParseError {
	old := StrictLint
	StrictLint = true
	defer func() { StrictLint = old }()
	tokens, lexErr := TokenizeWithDiagnostics(src)
	_, errs := ParseLintWithPath(tokens, "probe.ahoy")
	all := append(append([]ParseError(nil), lexErr...), errs...)
	var out []ParseError
	for _, e := range all {
		if e.IsWarning() {
			out = append(out, e)
		}
	}
	return out
}

func hasWarning(warnings []ParseError, substrings ...string) bool {
	for _, w := range warnings {
		ok := true
		for _, s := range substrings {
			if !strings.Contains(w.Message, s) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func TestViewMutationWhileLiveWarns(t *testing.T) {
	src := `@ main || do
    a: array[int] = [1, 2, 3]
    v: view[int] = a.view(0, 2)
    a.push(4)
    print(v[0])
$
`
	warnings := lintWarnings(src)
	if !hasWarning(warnings, "still read", "'v'", "push") {
		t.Fatalf("expected stale-view warning, got %v", warnings)
	}
}

func TestViewReadBeforeMutationDoesNotWarn(t *testing.T) {
	src := `@ main || do
    a: array[int] = [1, 2, 3]
    v: view[int] = a.view(0, 2)
    print(v[0])
    a.push(4)
    print(a.length)
$
`
	if warnings := lintWarnings(src); hasWarning(warnings, "still read") {
		t.Fatalf("view is dead before the mutation; unexpected warning: %v", warnings)
	}
}

func TestViewReadAsMutationArgumentDoesNotWarn(t *testing.T) {
	src := `@ main || do
    a: array[int] = [1, 2, 3]
    v: view[int] = a.view(0, 2)
    a.push(v[0])
    print(a.length)
$
`
	if warnings := lintWarnings(src); hasWarning(warnings, "still read") {
		t.Fatalf("view read before the push takes effect; unexpected warning: %v", warnings)
	}
}

func TestViewMutationOfSiblingFieldDoesNotWarn(t *testing.T) {
	src := `struct Holder:
    a: array[int]
    b: array[int]
$
@ main || do
    h: Holder = Holder{a: [1, 2], b: [3, 4]}
    v: view[int] = h.a.view(0, 1)
    h.b.push(5)
    print(v[0])
$
`
	if warnings := lintWarnings(src); hasWarning(warnings, "still read") {
		t.Fatalf("mutating sibling field must not be flagged: %v", warnings)
	}
}

func TestViewReturnWarnings(t *testing.T) {
	paramSrc := `@ first |xs: array[int]| view[int] do
    return xs.view(0, 1)
$
@ main || do
    a: array[int] = [1, 2]
    print(first(a)[0])
$
`
	if warnings := lintWarnings(paramSrc); !hasWarning(warnings, "returning a view of parameter 'xs'") {
		t.Fatalf("expected parameter-view return warning, got %v", warnings)
	}
	localSrc := `@ make || view[int] do
    a: array[int] = [1, 2, 3]
    return a.view(0, 1)
$
@ main || do
    print(make()[0])
$
`
	if warnings := lintWarnings(localSrc); !hasWarning(warnings, "returning a view of local 'a'") {
		t.Fatalf("expected local-view return warning, got %v", warnings)
	}
}

func TestViewSafetyIsWarningOnly(t *testing.T) {
	src := `@ main || do
    a: array[int] = [1, 2, 3]
    v: view[int] = a.view(0, 2)
    a.push(4)
    print(v[0])
$
`
	if errs := lintErrors(src); len(errs) != 0 {
		t.Fatalf("view safety must not produce errors, got %v", errs)
	}
}

// A source-text capture test: assert conditions and dbg arguments keep their
// Ahoy spelling for runtime diagnostics.
func findNodes(node *ASTNode, want NodeType, out *[]*ASTNode) {
	if node == nil {
		return
	}
	if node.Type == want {
		*out = append(*out, node)
	}
	for _, ch := range node.Children {
		findNodes(ch, want, out)
	}
}

func TestAssertAndDbgCaptureSourceText(t *testing.T) {
	src := `@ main || do
    x: int = 5
    assert x is 6
    y: int = dbg(x + 2)
    print(y)
$
`
	ast := ParseWithPath(Tokenize(src), "probe.ahoy")
	var asserts []*ASTNode
	findNodes(ast, NODE_ASSERT_STATEMENT, &asserts)
	if len(asserts) != 1 || asserts[0].SourceText != "x is 6" {
		t.Fatalf("assert source text = %q, want %q", asserts[0].SourceText, "x is 6")
	}
	var calls []*ASTNode
	findNodes(ast, NODE_CALL, &calls)
	foundDbg := false
	for _, call := range calls {
		if call.Value == "dbg" {
			foundDbg = true
			if call.SourceText != "x + 2" {
				t.Fatalf("dbg source text = %q, want %q", call.SourceText, "x + 2")
			}
		}
	}
	if !foundDbg {
		t.Fatal("dbg call not found in AST")
	}
}

func TestDbgAndTestSeedBuiltinChecking(t *testing.T) {
	if errs := lintErrors("@ main || do\n    dbg()\n$\n"); len(errs) == 0 || !strings.Contains(errs[0].Message, "dbg takes exactly one argument") {
		t.Fatalf("dbg arity not checked: %v", errs)
	}
	if errs := lintErrors("@ main || do\n    test_seed(1)\n$\n"); len(errs) == 0 || !strings.Contains(errs[0].Message, "test_seed takes no arguments") {
		t.Fatalf("test_seed arity not checked: %v", errs)
	}
	ok := `@ main || do
    x: int = 5
    y: int = dbg(x + 1)
    s: int = test_seed()
    print(y, s)
$
`
	if errs := lintErrors(ok); len(errs) != 0 {
		t.Fatalf("valid dbg/test_seed program rejected: %v", errs)
	}
}
