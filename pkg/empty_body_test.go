package ahoy

import (
	"strings"
	"testing"
)

func TestEmptyFunctionBodyMayOmitDo(t *testing.T) {
	src := `program p
@ one || void $
@ two || void
$

@ main || do
  one()
  two()
$
`
	ast, errs := ParseLintWithPath(Tokenize(src), "test.ahoy")
	for _, e := range errs {
		if !e.IsWarning() {
			t.Fatalf("unexpected diagnostic: %s", e.Message)
		}
	}
	for _, name := range []string{"one", "two"} {
		if findNamedNode(ast, NODE_FUNCTION, name) == nil {
			t.Errorf("function %s not found", name)
		}
	}
}

func TestFormatterRemovesDoFromEmptyBody(t *testing.T) {
	in := "@ f || void do $\n@ g || void do\n$\n@ h || void do\n  print(\"hi\")\n$\n@ stub || int do $\n"
	got := FormatSource(in)
	if !strings.Contains(got, "@ f || void $") {
		t.Errorf("one-line empty body kept do:\n%s", got)
	}
	if !strings.Contains(got, "@ g || void\n$") {
		t.Errorf("multi-line empty body kept do:\n%s", got)
	}
	if !strings.Contains(got, "@ h || void do") {
		t.Errorf("non-empty body lost do:\n%s", got)
	}
	if !strings.Contains(got, "@ stub || int do $") {
		t.Errorf("non-void stub lost do:\n%s", got)
	}
	if again := FormatSource(got); again != got {
		t.Errorf("formatting is not idempotent:\n%s\nsecond:\n%s", got, again)
	}
}
