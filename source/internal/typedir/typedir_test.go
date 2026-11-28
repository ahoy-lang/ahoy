package typedir

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	ahoy "ahoy"
)

func lowerForTest(t *testing.T, src string) (*Program, error) {
	t.Helper()
	ast := ahoy.Parse(ahoy.Tokenize(src))
	return Build(ast, "test.ahoy")
}

func TestLowerAndEmitScalarProgram(t *testing.T) {
	src := `program sample

@ add |a:int, b:int| int:
	return a + b
$

@ classify |x:int| string:
	if x < 0 then
		return "negative"
	$
	elif x is 0 then
		return "zero"
	$
	else
		return "positive"
	$
$

@ main ||:
	total: int = 0
	loop i: 0 to 5 do
		total = total + add(i, 1)
	$
	if total > 10 then
		print("big")
	$
	else
		print(classify(total))
	$
	print(total)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"({", "__typeof__", "= {}"} {
		if strings.Contains(c, forbidden) {
			t.Fatalf("generated C contains non-C11 construct %q:\n%s", forbidden, c)
		}
	}
	if got := compileAndRun(t, c); got != "big\n15\n" {
		t.Fatalf("output mismatch: got %q", got)
	}
}

func TestShortCircuitPreservesEvaluation(t *testing.T) {
	src := `program p

@ bump |x:int| int:
	return x + 1
$

@ main ||:
	n: int = 0
	if false and bump(n) > 0 then
		print("bad")
	$
	if true or bump(n) > 0 then
		print("ok")
	$
	print(n)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	if got := compileAndRun(t, c); got != "ok\n0\n" {
		t.Fatalf("short-circuit output mismatch: got %q", got)
	}
}

func TestStringEqualityAndTernary(t *testing.T) {
	src := `program p

@ main ||:
	a: string = "ahoy"
	b: string = "ahoy"
	same: bool = a is b
	n: int = same ?? 7 : 9
	print(n, a is not "other")
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	if got := compileAndRun(t, c); got != "7 1\n" {
		t.Fatalf("output mismatch: got %q", got)
	}
}

func TestFixedWidthScalarTypes(t *testing.T) {
	src := `program p

@ main ||:
	a: i64 = 3000000000
	b: u32 = 4000000000
	c: f32 = 1.5
	d: char = 'A'
	print(a, b, c, d)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	if got := compileAndRun(t, c); got != "3000000000 4000000000 1.5 A\n" {
		t.Fatalf("fixed-width output mismatch: got %q", got)
	}
}

func TestRecursionAndWhile(t *testing.T) {
	src := `program p

@ fact |n:int| int:
	if n <= 1 then
		return 1
	$
	return n * fact(n - 1)
$

@ main ||:
	n: int = 5
	loop while n > 0 do
		print(n)
		n = n - 1
	$
	print(fact(5))
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	if got := compileAndRun(t, c); got != "5\n4\n3\n2\n1\n120\n" {
		t.Fatalf("output mismatch: got %q", got)
	}
}

func TestUntilHaltAndNext(t *testing.T) {
	src := `program p

@ main ||:
	i: int = 0
	loop until i is 3 do
		i = i + 1
	$
	loop j: 0 to 5 do
		if j is 2 then
			next
		$
		if j is 4 then
			halt
		$
		print(j)
	$
	print(i)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	if got := compileAndRun(t, c); got != "0\n1\n3\n3\n" {
		t.Fatalf("loop-control output mismatch: got %q", got)
	}
}

func TestBlockScopingAndShadowing(t *testing.T) {
	src := `program p

@ main ||:
	x: int = 1
	if true then
		x: int = 9
		print(x)
	$
	print(x)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	if got := compileAndRun(t, c); got != "9\n1\n" {
		t.Fatalf("scope output mismatch: got %q", got)
	}
}

func TestUnsupportedArrayFailsExplicitly(t *testing.T) {
	_, err := lowerForTest(t, `program p
@ main ||:
	xs: array[int] = [1, 2]
$
`)
	if err == nil || !strings.Contains(err.Error(), "does not support") {
		t.Fatalf("expected explicit unsupported error, got %v", err)
	}
}

func TestCallTypeMismatchFailsExplicitly(t *testing.T) {
	_, err := lowerForTest(t, `program p
@ take |x:int| int:
	return x
$
@ main ||:
	s: string = "hello"
	n: int = take(s)
$
`)
	if err == nil || !strings.Contains(err.Error(), "expects int, got string") {
		t.Fatalf("expected argument type error, got %v", err)
	}
}

func TestVerifyRejectsMalformedExpression(t *testing.T) {
	main := &Function{
		Name: "main", Result: TypeVoid,
		Body: []Stmt{{Kind: StmtExpr, Expr: &Expr{
			Kind: ExprBinary, Type: TypeInt, Value: "+",
			Args: []*Expr{{Kind: ExprLiteral, Type: TypeInt, Value: "1"}},
		}}},
	}
	program := &Program{Main: main, Functions: []*Function{main}}
	if err := program.Verify(); err == nil || !strings.Contains(err.Error(), "needs 2 operands") {
		t.Fatalf("expected malformed-expression error, got %v", err)
	}
}

func compileAndRun(t *testing.T, c string) string {
	t.Helper()
	gcc, err := exec.LookPath("gcc")
	if err != nil {
		t.Skip("gcc not available")
	}
	dir := t.TempDir()
	cPath := filepath.Join(dir, "main.c")
	exePath := filepath.Join(dir, "main")
	if err := os.WriteFile(cPath, []byte(c), 0644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gcc, "-std=c11", "-pedantic-errors", "-Wall", "-Wextra", "-Werror", cPath, "-lm", "-o", exePath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("strict C11 compile failed: %v\n%s\n--- C ---\n%s", err, out, c)
	}
	out, err := exec.Command(exePath).CombinedOutput()
	if err != nil {
		t.Fatalf("run failed: %v\n%s", err, out)
	}
	return string(out)
}
