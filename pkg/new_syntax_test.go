package ahoy

import (
	"strings"
	"testing"
)

func TestStructLiteralFieldShorthand(t *testing.T) {
	src := `program p
struct P:
  x: int
  y: int
$

@ main || do
  x: int = 1
  p: P = P{x, y: 2}
  print(p.x, p.y)
$
`
	ast, errs := ParseLintWithPath(Tokenize(src), "test.ahoy")
	for _, e := range errs {
		if !e.IsWarning() {
			t.Fatalf("unexpected diagnostic: %s", e.Message)
		}
	}
	var obj *ASTNode
	var walk func(*ASTNode)
	walk = func(n *ASTNode) {
		if n == nil {
			return
		}
		if n.Type == NODE_OBJECT_LITERAL && n.Value == "P" {
			obj = n
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(ast)
	if obj == nil {
		t.Fatal("P literal not found")
	}
	if len(obj.Children) != 2 {
		t.Fatalf("literal has %d fields, want 2", len(obj.Children))
	}
	if obj.Children[0].Value != "x" || obj.Children[1].Value != "y" {
		t.Errorf("unexpected fields: %q, %q", obj.Children[0].Value, obj.Children[1].Value)
	}
}

func TestCallAndSignatureContinuation(t *testing.T) {
	src := `program p
@ f |a:int,
     b:int| void do
  print(a, b)
$

@ main || do
  f(1,
    2)
$
`
	ast, errs := ParseLintWithPath(Tokenize(src), "test.ahoy")
	for _, e := range errs {
		if !e.IsWarning() {
			t.Fatalf("unexpected diagnostic: %s", e.Message)
		}
	}
	if findNamedNode(ast, NODE_FUNCTION, "f") == nil {
		t.Fatal("function f not found")
	}
}

func TestStructUpdateSpreadParses(t *testing.T) {
	src := `program p
struct P:
  x: int
  y: int
$

@ main || do
  p: P = P{x: 1, y: 2}
  q: P = P{..p, y: 9}
  print(q.x, q.y)
$
`
	_, errs := ParseLintWithPath(Tokenize(src), "test.ahoy")
	for _, e := range errs {
		if !e.IsWarning() {
			t.Fatalf("unexpected diagnostic: %s", e.Message)
		}
	}
}

func TestFormatterShortensMatchingObjectFields(t *testing.T) {
	in := "@ f || do\n  x: int = 1\n  y: int = 2\n  p: P = P{x: x, y: y}\n$\n"
	got := FormatSource(in)
	if !strings.Contains(got, "P{x, y}") {
		t.Fatalf("matching fields were not shortened:\n%s", got)
	}
	if again := FormatSource(got); again != got {
		t.Errorf("formatting is not idempotent:\n%s\nsecond:\n%s", got, again)
	}
}

func TestFormatterWrapsLongCall(t *testing.T) {
	in := "@ f || do\n  draw_sprite(renderer, texture, x_position, y_position, width, height, tint_color, flip_flags, rotation)\n$\n"
	got := FormatSource(in)
	if !strings.Contains(got, "draw_sprite(renderer,") || !strings.Contains(got, "\n    rotation,") {
		t.Fatalf("long call was not wrapped:\n%s", got)
	}
	if again := FormatSource(got); again != got {
		t.Errorf("formatting is not idempotent:\n%s\nsecond:\n%s", got, again)
	}
}
