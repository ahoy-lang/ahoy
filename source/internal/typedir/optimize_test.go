package typedir

import (
	"strings"
	"testing"
)

// TestOptimizeFoldsAndPropagates checks that the optimization stage actually
// simplifies the IR and that simplification preserves program behaviour.
func TestOptimizeFoldsAndPropagates(t *testing.T) {
	src := `program fold

@ calc || int do
    x: int = 2 + 3 * 4
    y: int = x * 2
    return y - 7
$

@ main || do
    v: int = calc()
    print(v)
    if false then
        print("unreachable")
    $
    print("ok")
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	before, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	stats := Optimize(program)
	if stats.FoldedExprs == 0 || stats.PropagatedVars == 0 || stats.FoldedBranches == 0 {
		t.Fatalf("optimization did not fire: %+v", stats)
	}
	after, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) >= len(before) {
		t.Fatalf("optimized C did not shrink: before=%d after=%d", len(before), len(after))
	}
	if got := compileAndRun(t, after); got != "21\nok\n" {
		t.Fatalf("optimized output mismatch: %q", got)
	}
	// The stage is deterministic: repeating it finds no new folds.
	again := Optimize(program)
	if again.FoldedExprs != 0 || again.FoldedBranches != 0 {
		t.Fatalf("second optimization run was not stable: %+v", again)
	}
	afterAgain, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	if afterAgain != after {
		t.Fatal("second optimization run changed generated C")
	}
}

// TestOptimizePreservesShadowing verifies that copy propagation respects block
// scopes and that constant-branch folding keeps an explicit C scope.
func TestOptimizePreservesShadowing(t *testing.T) {
	src := `program shadow

@ main || do
    x: int = 1
    if true then
        x: int = 2
        print(x)
    $
    print(x)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	stats := Optimize(program)
	if stats.FoldedBranches == 0 {
		t.Fatalf("constant if was not folded: %+v", stats)
	}
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	if got := compileAndRun(t, c); got != "2\n1\n" {
		t.Fatalf("shadowing output mismatch: %q", got)
	}
}

// TestOptimizeDoesNotPropagateAddressTakenLocals guards against emitting `&5`
// for a constant local whose address is taken.
func TestOptimizeDoesNotPropagateAddressTakenLocals(t *testing.T) {
	src := `program addr

@ main || do
    x: int = 7
    p: int* = &x
    print(x)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c, "&v_x") {
		t.Fatalf("address-taken local was propagated away:\n%s", c)
	}
	if got := compileAndRun(t, c); got != "7\n" {
		t.Fatalf("address-taken output mismatch: %q", got)
	}
}

// TestOptimizeKeepsTrappingOperations ensures the folder never turns a
// runtime trap into a compile-time value.
func TestOptimizeKeepsTrappingOperations(t *testing.T) {
	zero := &Expr{Kind: ExprLiteral, Type: TypeInt, Value: "0"}
	ten := &Expr{Kind: ExprLiteral, Type: TypeInt, Value: "10"}
	min := &Expr{Kind: ExprLiteral, Type: TypeInt, Value: "-9223372036854775808"}
	minusOne := &Expr{Kind: ExprLiteral, Type: TypeInt, Value: "-1"}
	tooWide := &Expr{Kind: ExprLiteral, Type: TypeInt, Value: "64"}
	for _, tc := range []struct {
		name string
		expr *Expr
	}{
		{"divide by zero", &Expr{Kind: ExprBinary, Type: TypeInt, Value: "/", Args: []*Expr{ten, zero}}},
		{"modulo by zero", &Expr{Kind: ExprBinary, Type: TypeInt, Value: "%", Args: []*Expr{ten, zero}}},
		{"min divided by negative one", &Expr{Kind: ExprBinary, Type: TypeInt, Value: "/", Args: []*Expr{min, minusOne}}},
		{"oversized shift", &Expr{Kind: ExprBinary, Type: TypeInt, Value: "shl", Args: []*Expr{ten, tooWide}}},
	} {
		if got := foldBinary(tc.expr); got != nil {
			t.Errorf("%s was folded to %+v", tc.name, got)
		}
	}
	f32 := &Expr{Kind: ExprLiteral, Type: TypeF32, Value: "1.5"}
	if _, ok := constOf(f32); ok {
		t.Error("f32 literal must not be folded in float64 precision")
	}
}

// TestOptimizeDropsPureExpressionStatements checks DCE removes discarded pure
// arithmetic but keeps calls, which can have observable effects.
func TestSSAAnalysisAndNewPasses(t *testing.T) {
	src := `program ssa

@ f |x:int| int do
    a: int = x + 1
    b: int = x + 1
    flag: bool = x > 0
    c: int = 0
    if flag then
        c = 10
    $
    else
        c = 20
    $
    print(a, b, c)
    return c
$

@ main || do
    v: int = f(3)
    print(v)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	info := analyzeSSA(program.Functions[0])
	if len(info.blocks) < 4 {
		t.Fatalf("CFG has only %d blocks", len(info.blocks))
	}
	if !info.dominates(0, 0) {
		t.Fatal("dominator relation is not reflexive")
	}
	stats := Optimize(program)
	if stats.CSEExpressions == 0 {
		t.Fatalf("CSE did not fire: %+v", stats)
	}
	if stats.BranchSelects == 0 {
		t.Fatalf("if-to-select did not fire: %+v", stats)
	}
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	if got := compileAndRun(t, c); got != "4 4 10\n10\n" {
		t.Fatalf("SSA pass output = %q", got)
	}
}

func TestDeadStoreElimination(t *testing.T) {
	src := `program deadstore

@ f |x:int| int do
    y: int = x + 1
    y = x + 2
    return y
$

@ main || do
    v: int = f(3)
    print(v)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	stats := Optimize(program)
	if stats.DeadStores == 0 {
		t.Fatalf("no dead store removed: %+v", stats)
	}
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	if got := compileAndRun(t, c); got != "5\n" {
		t.Fatalf("output = %q", got)
	}
}

func TestOptimizeDropsPureExpressionStatements(t *testing.T) {
	src := `program dce

@ bump |x:int| int do
    return x + 1
$

@ main || do
    a: int = 3
    a + 4
    b: int = bump(a)
    print(b)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	stats := Optimize(program)
	if stats.RemovedStmts == 0 {
		t.Fatalf("pure statement was not removed: %+v", stats)
	}
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	if got := compileAndRun(t, c); got != "4\n" {
		t.Fatalf("DCE output mismatch: %q", got)
	}
}
