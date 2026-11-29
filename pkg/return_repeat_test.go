package ahoy

import "testing"

func TestRepeatedReturnTypesExpand(t *testing.T) {
	src := `program p
@ three || 3*float do
    return 1.0, 2.0, 3.0
$

@ mixed || int, 2*bool, string do
    return 1, true, false, "ok"
$
`
	ast, errs := ParseLintWithPath(Tokenize(src), "test.ahoy")
	for _, e := range errs {
		if !e.IsWarning() {
			t.Fatalf("unexpected diagnostic: %s", e.Message)
		}
	}
	three := findNamedNode(ast, NODE_FUNCTION, "three")
	if three == nil {
		t.Fatal("function three not found")
	}
	if three.DataType != "float,float,float" {
		t.Errorf("three return types = %q, want %q", three.DataType, "float,float,float")
	}
	mixed := findNamedNode(ast, NODE_FUNCTION, "mixed")
	if mixed == nil {
		t.Fatal("function mixed not found")
	}
	if mixed.DataType != "int,bool,bool,string" {
		t.Errorf("mixed return types = %q, want %q", mixed.DataType, "int,bool,bool,string")
	}
}

func TestFormatterCollapsesRepeatedReturnTypes(t *testing.T) {
	in := "@ f || float, float, float do\nreturn 1.0, 2.0, 3.0 $\n"
	want := "@ f || 3*float do\n  return 1.0, 2.0, 3.0 $\n"
	got := FormatSource(in)
	if got != want {
		t.Errorf("formatted =\n%s\nwant\n%s", got, want)
	}
	if again := FormatSource(got); again != got {
		t.Errorf("formatting is not idempotent:\n%s\nsecond pass:\n%s", got, again)
	}
}

func TestFormatterDoesNotCollapseParameterTypes(t *testing.T) {
	in := "@ f |a: float, b: float| float do\nreturn a + b $\n"
	want := "@ f |(a, b):float| float do\n  return a + b $\n"
	if got := FormatSource(in); got != want {
		t.Errorf("formatted =\n%s\nwant\n%s", got, want)
	}
}
