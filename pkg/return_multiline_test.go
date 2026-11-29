package ahoy

import (
	"strings"
	"testing"
)

func TestReturnContinuesAfterTrailingComma(t *testing.T) {
	src := `program p
struct V:
  x: int
  y: int
$

@ pair || V, V do
  return V{x: 1, y: 2},
         V{x: 3, y: 4}
$
`
	ast, errs := ParseLintWithPath(Tokenize(src), "test.ahoy")
	for _, e := range errs {
		if !e.IsWarning() {
			t.Fatalf("unexpected diagnostic: %s", e.Message)
		}
	}
	fn := findNamedNode(ast, NODE_FUNCTION, "pair")
	if fn == nil {
		t.Fatal("function pair not found")
	}
	var ret *ASTNode
	var walk func(*ASTNode)
	walk = func(n *ASTNode) {
		if n == nil {
			return
		}
		if n.Type == NODE_RETURN_STATEMENT {
			ret = n
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(fn)
	if ret == nil {
		t.Fatal("return statement not found")
	}
	if len(ret.Children) != 2 {
		t.Errorf("return has %d values, want 2", len(ret.Children))
	}
}

func TestFormatterExpandsWideObjectLiteral(t *testing.T) {
	src := "@ f || do\n  r: R{m00: 1, m01: 2, m02: 3, m10: 4, m11: 5, m12: 6, m20: 7}\n$\n"
	got := FormatSource(src)
	if !strings.Contains(got, "m01: 2,") || !strings.Contains(got, "\n    m01: 2,") {
		t.Fatalf("object literal was not expanded:\n%s", got)
	}
	if again := FormatSource(got); again != got {
		t.Errorf("formatting is not idempotent:\n%s\nsecond:\n%s", got, again)
	}
}

func TestFormatterExpandsWideDictLiteral(t *testing.T) {
	src := "@ f || do\n  d: <\"a\": 1, \"b\": 2, \"c\": 3, \"d\": 4, \"e\": 5, \"f\": 6, \"g\": 7>\n$\n"
	got := FormatSource(src)
	if !strings.Contains(got, "\n    \"b\": 2,") {
		t.Fatalf("dict literal was not expanded:\n%s", got)
	}
	if again := FormatSource(got); again != got {
		t.Errorf("formatting is not idempotent:\n%s\nsecond:\n%s", got, again)
	}
}
