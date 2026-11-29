package typedir

import (
	"reflect"
	"testing"
)

func TestAppendSimpleFormat(t *testing.T) {
	got, ok := appendSimpleFormat(nil, "%s %% %d %s", []any{"value", 42, []byte("bytes")})
	if !ok || string(got) != "value % 42 bytes" {
		t.Fatalf("simple format mismatch: got %q ok=%v", got, ok)
	}
	if _, ok := appendSimpleFormat(nil, "%v", []any{42}); ok {
		t.Fatal("unsupported format verb must use fmt fallback")
	}
	if _, ok := appendSimpleFormat(nil, "%s", []any{42}); ok {
		t.Fatal("unsupported argument type must use fmt fallback")
	}
	if _, ok := appendSimpleFormat(nil, "%d", []any{1, 2}); ok {
		t.Fatal("extra arguments must use fmt fallback")
	}
}

func TestProgramAnalysisCoversNestedTypesAndNestedStatements(t *testing.T) {
	fnType := FuncType([]Type{ArrayType(TypeInt)}, DictType(TypeString, TypeFloat))
	viewType := Type("view[struct:Item]")
	call := &Expr{Kind: ExprCall, Type: TypeInt, Value: "work"}
	program := &Program{
		Functions: []*Function{{
			Name: "main", Result: TypeVoid,
			Body: []Stmt{{
				Kind: StmtSwitch,
				Cases: []SwitchCase{{
					Body: []Stmt{{
						Kind: StmtDefer,
						Body: []Stmt{{
							Kind: StmtExpr,
							Expr: &Expr{Kind: ExprSpawn, Type: TypeVoid, Args: []*Expr{call}},
						}},
					}},
				}},
			}},
		}},
		Globals: []*GlobalVar{{
			Name: "callback", Type: fnType,
			Init: &Expr{Kind: ExprCall, Type: fnType, Value: "jobs"},
		}},
		Statics: []*StaticVar{{Name: "items", Function: "main", Type: viewType}},
	}
	analysis := analyzeProgram(program)
	if !analysis.needJobs {
		t.Fatal("job call in a global initializer was not found")
	}
	if !reflect.DeepEqual(analysis.spawnCalls, []*Expr{call}) {
		t.Fatalf("spawn calls in nested switch/defer bodies were not found: %v", analysis.spawnCalls)
	}
	for _, typ := range []Type{ArrayType(TypeInt), DictType(TypeString, TypeFloat), viewType, fnType} {
		found := false
		for _, got := range append(append(analysis.arrays, analysis.dicts...), append(analysis.views, analysis.funcTypes...)...) {
			if got == typ {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("single analysis pass missed support type %s", typ)
		}
	}
}

func TestSwitchExpressionCapturesAreDeterministic(t *testing.T) {
	src := `program captures
@ main || do
	z: int = 3
	a: int = 2
	v: int = switch z:
		on 3: a + z
		_: 0
	$
	print(v)
$
`
	var first string
	for i := 0; i < 12; i++ {
		program, err := lowerForTest(t, src)
		if err != nil {
			t.Fatal(err)
		}
		if len(program.SwitchExprs) != 1 {
			t.Fatalf("expected one switch-expression helper, got %d", len(program.SwitchExprs))
		}
		var names []string
		for _, captured := range program.SwitchExprs[0].Captured {
			names = append(names, captured.Name)
		}
		if !reflect.DeepEqual(names, []string{"a", "z"}) {
			t.Fatalf("capture order is not deterministic: %v", names)
		}
		c, err := EmitC11(program)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = c
		} else if c != first {
			t.Fatal("identical source generated different C")
		}
	}
}
