package typedir

import (
	"fmt"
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

func TestArraysLowerAndEmitPortableC11(t *testing.T) {
	src := `program arrays
@ sum |xs:array[int]| int:
	total: int = 0
	loop i: 0 to xs.length() do
		total = total + xs[i]
	$
	return total
$

@ main ||:
	xs: array[int] = [1, 2, 3]
	print(xs)
	n: int = xs.length()
	print(n)
	xs.push(4)
	print(xs)
	xs[1] = 9
	print(xs[1], xs)
	s: int = sum(xs)
	print(s)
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
	want := "[1, 2, 3]\n3\n[1, 2, 3, 4]\n9 [1, 9, 3, 4]\n17\n"
	if got := compileAndRun(t, c); got != want {
		t.Fatalf("array output mismatch: got %q, want %q", got, want)
	}
}

func TestArrayBoundsFailureReportsRuntimeRange(t *testing.T) {
	src := `program p
@ main ||:
	xs: array[int] = [1, 2, 3]
	bad: int = xs[7]
	print(bad)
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
	gcc, err := exec.LookPath("gcc")
	if err != nil {
		t.Skip("gcc not available")
	}
	dir := t.TempDir()
	cPath := filepath.Join(dir, "main.c")
	exe := filepath.Join(dir, "main")
	if err := os.WriteFile(cPath, []byte(c), 0644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(gcc, "-std=c11", "-pedantic-errors", "-Wall", "-Wextra", "-Werror", cPath, "-lm", "-o", exe).CombinedOutput(); err != nil {
		t.Fatalf("strict C11 compile failed: %v\n%s", err, out)
	}
	out, err := exec.Command(exe).CombinedOutput()
	if err == nil {
		t.Fatalf("out-of-bounds access should fail: %s", out)
	}
	text := string(out)
	for _, want := range []string{"RUNTIME ERROR: Array bounds violation", "Index: 7", "Valid range: 0 to 2"} {
		if !strings.Contains(text, want) {
			t.Errorf("bounds report missing %q:\n%s", want, text)
		}
	}
}

func TestStringConcatAndFStrings(t *testing.T) {
	src := `program strings
@ main ||:
	i: int = 3
	f: float = 1.5
	b: bool = true
	a: string = "ahoy"
	c: string = a + "!"
	s: string = f"i={i} f={f} b={b} a={a}"
	t: string = f"math {i + 2} plain"
	print(c, s, t, "x" + "y")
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
	want := "ahoy! i=3 f=1.500000 b=1 a=ahoy math 5 plain xy\n"
	if got := compileAndRun(t, c); got != want {
		t.Fatalf("string output mismatch: got %q, want %q", got, want)
	}
}

func TestStructLiteralsAndFieldWrites(t *testing.T) {
	src := `program structs
struct Point:
	x: int
	y: int
$

@ main ||:
	p: Point = Point{x: 1, y: 2}
	print(p.x, p.y)
	p.x = 5
	print(p.x)
	q: Point = Point{y: p.x, x: p.y}
	print(q.x, q.y)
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
	want := "1 2\n5\n2 5\n"
	if got := compileAndRun(t, c); got != want {
		t.Fatalf("struct output mismatch: got %q, want %q", got, want)
	}
}

func TestChainedStructFieldReadWrite(t *testing.T) {
	src := `program chains
struct Inner:
	x: int
$

struct Outer:
	child: Inner
$

@ main ||:
	o: Outer = Outer{child: Inner{x: 1}}
	print(o.child.x)
	o.child.x = 5
	print(o.child.x)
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
	if got := compileAndRun(t, c); got != "1\n5\n" {
		t.Fatalf("chained field output mismatch: got %q", got)
	}
}

func TestDefaultAndNamedArguments(t *testing.T) {
	src := `program params
@ add |a:int, b:int = 5, c:int = 7| int:
	return a + b + c
$

@ main ||:
	x: int = add(1)
	y: int = add(1, c: 2)
	z: int = add(c: 3, a: 1, b: 4)
	print(x, y, z)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	if program.Functions[0].Params[1].Default == nil || program.Functions[0].Params[2].Default == nil {
		t.Fatal("defaults were not lowered onto the IR parameters")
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
	if got := compileAndRun(t, c); got != "13 8 8\n" {
		t.Fatalf("default/named argument output mismatch: got %q", got)
	}
}

func TestArgumentBindingErrors(t *testing.T) {
	missing := `program p
@ take |a:int, b:int| int:
	return a + b
$
@ main ||:
	x: int = take(1)
$
`
	if _, err := lowerForTest(t, missing); err == nil || !strings.Contains(err.Error(), "requires argument") {
		t.Fatalf("expected missing-argument error, got %v", err)
	}
	duplicate := `program p
@ take |a:int, b:int = 2| int:
	return a + b
$
@ main ||:
	x: int = take(a: 1, a: 3)
$
`
	if _, err := lowerForTest(t, duplicate); err == nil || !strings.Contains(err.Error(), "duplicate named argument") {
		t.Fatalf("expected duplicate-named-argument error, got %v", err)
	}
}

func TestSwitchAndDefer(t *testing.T) {
	src := `program switchdefer
@ classify |x:int| int:
	defer print("cleanup")
	switch x:
		on 1: return 10
		on 2: return 20
		_: return 0
	$
	return -1
$

@ main ||:
	a: int = classify(1)
	b: int = classify(7)
	print(a, b)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	if len(program.Functions[0].Defers) != 1 {
		t.Fatalf("expected one defer in classify, got %d", len(program.Functions[0].Defers))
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
	if got := compileAndRun(t, c); got != "cleanup\n10 0\n" {
		t.Fatalf("switch/defer output mismatch: got %q", got)
	}
}

func TestDeferAtFunctionTail(t *testing.T) {
	src := `program defertail
@ work ||:
	defer print("cleanup")
	print("work")
$

@ main ||:
	work()
	work()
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
	if got := compileAndRun(t, c); got != "work\ncleanup\nwork\ncleanup\n" {
		t.Fatalf("tail defer output mismatch: got %q", got)
	}
}

func TestMultipleReturnValuesAndTupleAssignment(t *testing.T) {
	src := `program tuples
@ divmod |a:int, b:int| int, int:
	q: int = a / b
	r: int = a % b
	return q, r
$

@ main ||:
	q: int = 0
	r: int = 0
	q, r = divmod(17, 5)
	print(q, r)
	divmod(9, 4)
	print(q, r)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	if !program.Functions[0].Result.IsTuple() {
		t.Fatalf("expected tuple result, got %s", program.Functions[0].Result)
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
	if got := compileAndRun(t, c); got != "3 2\n3 2\n" {
		t.Fatalf("tuple output mismatch: got %q", got)
	}
}

func TestGlobalsAndStaticLocals(t *testing.T) {
	src := `program globals
seed: int = 10
offset: int = seed + 5

@ bump || int:
	static hits: int = 0
	hits = hits + 1
	seed = seed + hits
	return seed + offset
$

@ main ||:
	a: int = bump()
	b: int = bump()
	print(seed)
	print(a, b)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	if len(program.Globals) != 2 || len(program.Statics) != 1 {
		t.Fatalf("expected two globals and one static, got %d/%d", len(program.Globals), len(program.Statics))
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
	if got := compileAndRun(t, c); got != "13\n26 28\n" {
		t.Fatalf("global/static output mismatch: got %q", got)
	}
}

func TestCrashReportNamesAhoyLocation(t *testing.T) {
	src := `program crashloc
@ main ||:
	a: int = 10
	b: int = 0
	c: int = a / b
	print(c)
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
	gcc, err := exec.LookPath("gcc")
	if err != nil {
		t.Skip("gcc not available")
	}
	dir := t.TempDir()
	cPath := filepath.Join(dir, "main.c")
	exe := filepath.Join(dir, "main")
	if err := os.WriteFile(cPath, []byte(c), 0644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(gcc, "-std=c11", "-pedantic-errors", "-Wall", "-Wextra", "-Werror", cPath, "-lm", "-o", exe).CombinedOutput(); err != nil {
		t.Fatalf("strict C11 compile failed: %v\n%s", err, out)
	}
	out, err := exec.Command(exe).CombinedOutput()
	if err == nil {
		t.Fatalf("divide by zero should crash: %s", out)
	}
	text := string(out)
	for _, want := range []string{
		"Ahoy Program Crashed (SIGFPE)",
		"Location: test.ahoy:5 in main",
		"Fault: integer division by zero",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("crash report missing %q:\n%s", want, text)
		}
	}
}

func TestDictLiteralKeyedAccessAndLength(t *testing.T) {
	src := `program dicts
@ main ||:
	d: dict[string, int] = {"a": 1, "b": 2}
	print(d)
	x: int = d["a"]
	print(x)
	d["c"]: 3
	n: int = d.length
	print(n)
	print(d)
	d["b"] = 7
	print(d["b"])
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
	want := "{\"a\": 1, \"b\": 2}\n1\n3\n{\"a\": 1, \"b\": 2, \"c\": 3}\n7\n"
	if got := compileAndRun(t, c); got != want {
		t.Fatalf("dict output mismatch: got %q, want %q", got, want)
	}
}

func TestBoundedWaitTimeoutStrictC11(t *testing.T) {
	src := `program timeout
@ slow |xs:array[int]| void:
	sleep(300)
	xs[0] = 7
$

@ main ||:
	xs: array[int] = [0]
	ahoy slow(xs)
	ahoy_wait(50)
	print(xs[0])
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
	gcc, err := exec.LookPath("gcc")
	if err != nil {
		t.Skip("gcc not available")
	}
	dir := t.TempDir()
	cPath := filepath.Join(dir, "main.c")
	exe := filepath.Join(dir, "main")
	if err := os.WriteFile(cPath, []byte(c), 0644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(gcc, "-std=c11", "-pedantic-errors", "-Wall", "-Wextra", "-Werror", cPath, "-lm", "-o", exe).CombinedOutput(); err != nil {
		t.Fatalf("strict C11 compile failed: %v\n%s", err, out)
	}
	out, err := exec.Command(exe).CombinedOutput()
	if err == nil {
		t.Fatalf("bounded wait timeout should exit nonzero: %s", out)
	}
	want := "\nFATAL: task group timed out after 50 ms (ahoy_wait at test.ahoy:10)\n" +
		"  1 task(s) still outstanding; group cancelled\n" +
		"    running 'slow' (spawned at test.ahoy:9)\n"
	if string(out) != want {
		t.Fatalf("timeout report mismatch:\ngot:  %q\nwant: %q", out, want)
	}
}

func TestTaskGroupReport(t *testing.T) {
	src := `program tasksreport
@ slow |xs:array[int]| void:
	total: int = 0
	loop i:0 to 50000000 do
		total += i & 1
	$
	xs[0] = total
$

@ main ||:
	xs: array[int] = [0]
	ahoy slow(xs)
	before: string = ahoy_tasks()
	print(before)
	ahoy_wait(1000)
	after: string = ahoy_tasks()
	print(after)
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
	want := "group: 1 outstanding, failed=0 cancelled=0\n  queued  'slow' (spawned at test.ahoy:12)\ngroup: 0 outstanding, failed=0 cancelled=0\n"
	if got := compileAndRun(t, c); got != want {
		t.Fatalf("task report mismatch:\ngot:  %q\nwant: %q", got, want)
	}
}

func TestInterproceduralReturnAlias(t *testing.T) {
	src := `program interalias
@ share |xs:array[int]| array[int]:
	return xs
$

@ bump |xs:array[int]| void:
	xs[0] = xs[0] + 1
$

@ main ||:
	a: array[int] = [0]
	b: array[int] = share(a)
	ahoy bump(b)
	print(a[0])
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
	if got := compileAndRun(t, c); got != "1\n" {
		t.Fatalf("interprocedural alias output mismatch: got %q", got)
	}
}

func TestHeapFieldAliasNestedGraph(t *testing.T) {
	src := `program heapgraph
struct Box:
	items: array[int]
$

@ bump |xs:array[int]| void:
	xs[0] = xs[0] + 1
$

@ nested |b:Box| void:
	ahoy bump(b.items)
	ahoy_wait(1000)
$

@ main ||:
	xs: array[int] = [0]
	b: Box = Box{items: xs}
	other: array[int] = [5]
	ahoy bump(other)
	ahoy nested(b)
	ahoy_wait(1000)
	print(xs[0], other[0])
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
	if got := compileAndRun(t, c); got != "1 6\n" {
		t.Fatalf("heap field alias graph output mismatch: got %q", got)
	}
}

func TestFieldPathRootAutojoin(t *testing.T) {
	src := `program fieldroot
struct Inner:
	value: int
$

struct Holder:
	child: Inner
$

@ bump |hs:array[Holder], v:int| void:
	hs[0].child.value = hs[0].child.value + v
$

@ main ||:
	hs: array[Holder] = [Holder{child: Inner{value: 1}}]
	ahoy bump(hs, 5)
	print(hs[0].child.value)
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
	if got := compileAndRun(t, c); got != "6\n" {
		t.Fatalf("field-path root output mismatch: got %q", got)
	}
}

func TestNestedTaskGraphAndRootAutojoin(t *testing.T) {
	src := `program graph
@ fill |a:array[int], v:int| void:
	a[0] = v
$

@ nested |a:array[int]| void:
	ahoy fill(a, 7)
	ahoy_wait(1000)
$

@ main ||:
	a: array[int] = [0]
	b: array[int] = [0]
	ahoy fill(a, 1)
	ahoy fill(b, 2)
	ahoy nested(a)
	print(a[0], b[0])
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
	if !strings.Contains(c, "pthread_create") || !strings.Contains(c, "ahoy_task_self_pending") {
		t.Fatalf("multi-worker task runtime was not emitted:\n%s", c)
	}
	for _, forbidden := range []string{"({", "__typeof__", "= {}"} {
		if strings.Contains(c, forbidden) {
			t.Fatalf("generated C contains non-C11 construct %q:\n%s", forbidden, c)
		}
	}
	if got := compileAndRun(t, c); got != "7 2\n" {
		t.Fatalf("nested task graph output mismatch: got %q", got)
	}
}

func TestSpawnRootAutojoin(t *testing.T) {
	src := `program autowait
@ fill |a:array[int]| void:
	a[0] = 42
$

@ main ||:
	a: array[int] = [0]
	ahoy fill(a)
	print(a[0])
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
	if got := compileAndRun(t, c); got != "42\n" {
		t.Fatalf("root autojoin output mismatch: got %q", got)
	}
}

func TestSpawnHandoffRunsOnWorker(t *testing.T) {
	src := `program handoff
@ fill |a:array[int]| void:
	a[0] = 42
$

@ main ||:
	a: array[int] = [0]
	ahoy fill(a)
	ahoy_wait(1000)
	print(a[0])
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
	if !strings.Contains(c, "pthread_create") || !strings.Contains(c, "ahoy_task_submit") {
		t.Fatalf("spawn was not emitted with a real worker path:\n%s", c)
	}
	for _, forbidden := range []string{"({", "__typeof__", "= {}"} {
		if strings.Contains(c, forbidden) {
			t.Fatalf("generated C contains non-C11 construct %q:\n%s", forbidden, c)
		}
	}
	if got := compileAndRun(t, c); got != "42\n" {
		t.Fatalf("spawn handoff output mismatch: got %q", got)
	}
}

func TestImportedCStruct(t *testing.T) {
	headerDir := t.TempDir()
	header := filepath.Join(headerDir, "pair.h")
	if err := os.WriteFile(header, []byte(
		"#ifndef PAIR_H\n#define PAIR_H\n"+
			"typedef struct Pair { int a; int b; } Pair;\n"+
			"static int pair_sum(Pair p);\n"+
			"static int pair_sum(Pair p) { return p.a + p.b; }\n#endif\n"), 0644); err != nil {
		t.Fatal(err)
	}
	src := fmt.Sprintf(`program cstruct
import %q

@ main ||:
	p: Pair = Pair{}
	p.a = 2
	p.b = 3
	n: int = pair_sum(p)
	print(n)
$
`, header)
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	if len(program.CStructs) != 1 || program.CStructs[0].CType != "struct Pair" {
		t.Fatalf("C struct was not collected: %+v", program.CStructs)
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
	if got := compileAndRun(t, c); got != "5\n" {
		t.Fatalf("C struct output mismatch: got %q", got)
	}
}

func TestPolymorphicContractDispatch(t *testing.T) {
	src := `program poly
contract Greeter:
	greet |name:string| string
$

struct English:
	tag: int
$

struct French:
	tag: int
$

@ (g English) greet |name:string| string:
	return "hi " + name
$

@ (g French) greet |name:string| string:
	return "salut " + name
$

@ main ||:
	g: Greeter = Greeter.from(English{tag: 1})
	a: string = g.greet("x")
	print(a)
	g = Greeter.from(French{tag: 2})
	b: string = g.greet("y")
	print(b)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	if len(program.Contracts) != 1 || len(program.Contracts[0].Implementations) != 2 {
		t.Fatalf("contract implementations were not collected: %+v", program.Contracts)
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
	if got := compileAndRun(t, c); got != "hi x\nsalut y\n" {
		t.Fatalf("polymorphic contract output mismatch: got %q", got)
	}
}

func TestSpawnAndTaskCount(t *testing.T) {
	src := `program tasks
@ twice |x:int| int:
	return x * 2
$

@ main ||:
	r: ahoy twice(4)
	n: int = ahoy_task_count()
	print(r, n)
	ahoy_wait(1000)
	m: int = ahoy_task_count()
	print(m)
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
	if got := compileAndRun(t, c); got != "8 1\n0\n" {
		t.Fatalf("spawn output mismatch: got %q", got)
	}
}

func TestCImportCalls(t *testing.T) {
	headerDir := t.TempDir()
	header := filepath.Join(headerDir, "mathutils.h")
	if err := os.WriteFile(header, []byte(
		"#ifndef MATHUTILS_H\n#define MATHUTILS_H\n"+
			"static int twice(int x);\n"+
			"static int twice(int x) { return x * 2; }\n#endif\n"), 0644); err != nil {
		t.Fatal(err)
	}
	src := fmt.Sprintf(`program cimports
import %q

@ main ||:
	n: int = twice(3)
	print(n)
$
`, header)
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	if len(program.Imports) != 1 || !program.Functions[0].External {
		t.Fatalf("import/external function was not collected: imports=%v funcs=%+v", program.Imports, program.Functions)
	}
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c, "#include \""+header+"\"") {
		t.Fatalf("generated C is missing the import include:\n%s", c)
	}
	if got := compileAndRun(t, c); got != "6\n" {
		t.Fatalf("C import output mismatch: got %q", got)
	}
}

func TestSoAColumns(t *testing.T) {
	src := `program soa
struct:soa P:
	x: int
	y: int
$

@ main ||:
	ps: P = P.new()
	ps.push(1, 2)
	ps.push(3, 4)
	n: int = ps.length()
	print(n, ps.x[0], ps.y[1])
	ps.x[0] = 7
	print(ps.x[0])
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	if len(program.Structs) != 1 || !program.Structs[0].IsSoa {
		t.Fatalf("SoA struct was not collected: %+v", program.Structs)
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
	if got := compileAndRun(t, c); got != "2 1 4\n7\n" {
		t.Fatalf("SoA output mismatch: got %q", got)
	}
}

func TestReflectEnumMetadata(t *testing.T) {
	src := `program refl
enum Color:
	red
	green
	blue
$

@ main ||:
	n: int = reflect.member_count(Color)
	s: string = reflect.member_name(Color, 1)
	print(n, s)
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
	if got := compileAndRun(t, c); got != "3 green\n" {
		t.Fatalf("reflect output mismatch: got %q", got)
	}
}

func TestCastCalls(t *testing.T) {
	src := `program casts
@ main ||:
	n: int = int("42")
	s: string = string(n)
	print(n, s)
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
	if got := compileAndRun(t, c); got != "42 42\n" {
		t.Fatalf("cast output mismatch: got %q", got)
	}
}

func TestStringSplitAndTrim(t *testing.T) {
	src := `program splittrim
@ main ||:
	parts: array[string] = " a,b,c ".strip().split(",")
	print(parts[0], parts[2])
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
	if got := compileAndRun(t, c); got != "a c\n" {
		t.Fatalf("split/trim output mismatch: got %q", got)
	}
}

func TestImportedPackageFunctionsVisible(t *testing.T) {
	lib := ahoy.Parse(ahoy.Tokenize(`program lib
@ helper || int:
	return 1
$
`))
	mainAST := ahoy.Parse(ahoy.Tokenize(`program main
@ main ||:
	n: int = helper()
	print(n)
$
`))
	program, err := Build(mainAST, "main.ahoy", lib)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, fn := range program.Functions {
		if fn.Name == "helper" {
			found = true
		}
	}
	if !found {
		t.Fatalf("imported function was not registered: %+v", program.Functions)
	}
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c, "ahoy_user_helper") {
		t.Fatal("imported function missing from generated C")
	}
}

func TestFunctionReferenceThunk(t *testing.T) {
	task := &Function{Name: "task", Result: TypeVoid, Position: Position{File: "test.ahoy", Line: 1}}
	main := &Function{Name: "main", Result: TypeVoid, Position: Position{File: "test.ahoy", Line: 4}}
	main.Body = []Stmt{{
		Kind: StmtDecl, Name: "f", Type: CStructType("AhoyFn", "AhoyFn"),
		Expr: &Expr{Kind: ExprFuncRef, Type: CStructType("AhoyFn", "AhoyFn"),
			Value: "task", Position: Position{File: "test.ahoy", Line: 5}},
		Position: Position{File: "test.ahoy", Line: 5},
	}}
	program := &Program{SourceFile: "test.ahoy", Functions: []*Function{task, main}, Main: main}
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c, "AhoyFn __ahoy_t0 = ((AhoyFn){ (void(*)(void))ahoy_user_task, NULL });") {
		t.Fatalf("function reference thunk missing:\n%s", c)
	}
}

func TestPartialObjectsAndStringHelpers(t *testing.T) {
	src := `program helpers
struct Pair:
	a: int
	b: string
$

@ main ||:
	p: Pair = Pair{a: 2}
	s: string = "n=" + p.a
	xs: array[int] = [1, 2, 3]
	xs.pop()
	xs.clear()
	print(s, p.b.lower(), xs.length())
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
	if got := compileAndRun(t, c); got != "n=2  0\n" {
		t.Fatalf("helper output mismatch: got %q", got)
	}
}

func TestIsListSugar(t *testing.T) {
	src := `program islist
@ main ||:
	x: int = 2
	if x is 1, 2, 3 then
		print("yes")
	$
	if x is 7, 8 then
		print("no")
	$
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
	if got := compileAndRun(t, c); got != "yes\n" {
		t.Fatalf("is-list output mismatch: got %q", got)
	}
}

func TestPredicatesAndDictIteration(t *testing.T) {
	src := `program predicates
@ main ||:
	xs: array[int] = [1, 2, 3, 4]
	a: bool = xs.all(x: x > 0)
	f: array[int] = xs.filter(x: x > 2)
	c: int = xs.count_if(x: x > 2)
	i: int = xs.find_index(x: x is 3)
	v: int = xs.find(x: x is 4)
	d: {"k": 7}
	loop key, val in d do
		print(key, val)
	$
	print(a, f, c, i, v)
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
	if got := compileAndRun(t, c); got != "k 7\n1 [3, 4] 2 2 4\n" {
		t.Fatalf("predicate/dict output mismatch: got %q", got)
	}
}

func TestContainerIteration(t *testing.T) {
	src := `program iteration
@ main ||:
	xs: array[int] = [1, 2, 3]
	total: int = 0
	loop x in xs do
		total = total + x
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
	if got := compileAndRun(t, c); got != "6\n" {
		t.Fatalf("iteration output mismatch: got %q", got)
	}
}

func TestBuffersAndViews(t *testing.T) {
	src := `program containers
@ main ||:
	b: buffer[int] = buffer_int(3)
	b[0] = 7
	b[1] = 9
	n: int = len(b)
	print(b[0], n)
	xs: array[int] = [1, 2, 3, 4]
	v: view[int] = xs.view(1, 3)
	m: int = v.length()
	print(v[0], m)
	v[0] = 42
	print(xs[1])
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
	if got := compileAndRun(t, c); got != "7 3\n2 2\n42\n" {
		t.Fatalf("buffer/view output mismatch: got %q", got)
	}
}

func TestMethodsAndContractDispatch(t *testing.T) {
	src := `program dispatch
contract Greeter:
	greet |name:string| string
$

struct English:
	tag: int
$

@ (g English) greet |name:string| string:
	return "hi " + name
$

@ (g English) tag_value || int:
	return g.tag
$

@ main ||:
	e: English = English{tag: 7}
	n: int = e.tag_value()
	print(n)
	g: Greeter = Greeter.from(e)
	s: string = g.greet("x")
	print(s)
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
	if got := compileAndRun(t, c); got != "7\nhi x\n" {
		t.Fatalf("method/contract output mismatch: got %q", got)
	}
}

func TestLambdaCallbacksAndFunctionValues(t *testing.T) {
	src := `program lambdas
@ main ||:
	xs: array[int] = [1, 2, 3]
	ys: array[int] = xs.map(x: x * 2)
	print(ys)
	has: bool = xs.any(x: x is 2)
	print(has)
	base: int = 10
	f: fn|int|->int = (x:int): x + base
	n: int = f(2)
	print(n)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	if len(program.Lambdas) != 1 || program.Lambdas[0].Result != TypeInt {
		t.Fatalf("function-value lambda was not collected: %+v", program.Lambdas)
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
	if got := compileAndRun(t, c); got != "[2, 4, 6]\n1\n12\n" {
		t.Fatalf("lambda output mismatch: got %q", got)
	}
}

func TestSumVariants(t *testing.T) {
	src := `program sums
sum Shape:
	None
	Circle|radius: float|
	Rect|w: float, h: float|
$

@ main ||:
	s: Shape = Shape.Circle(2.5)
	print(s.kind)
	print(s.radius)
	t: Shape = Shape.None()
	print(t.kind)
	r: Shape = Shape.Rect(3.0, 4.0)
	print(r.w, r.h)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	if len(program.Sums) != 1 || len(program.Sums[0].Variants) != 3 {
		t.Fatalf("sum was not collected: %+v", program.Sums)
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
	if got := compileAndRun(t, c); got != "1\n2.5\n0\n3 4\n" {
		t.Fatalf("sum output mismatch: got %q", got)
	}
}

func TestEnumConstantsAndComparisons(t *testing.T) {
	src := `program enums
enum Color:
	red
	green
	blue
$

@ main ||:
	c: int = Color.green
	print(c)
	print(Color.blue)
	if c is Color.green then
		print("green")
	$
	if c is Color.blue then
		print("blue")
	$
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	if len(program.Enums) != 1 || len(program.Enums[0].Members) != 3 {
		t.Fatalf("enum was not collected: %+v", program.Enums)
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
	if got := compileAndRun(t, c); got != "1\n2\ngreen\n" {
		t.Fatalf("enum output mismatch: got %q", got)
	}
}

func TestMissingDictionaryKeysPrintEmpty(t *testing.T) {
	src := `program missing
@ main ||:
	d: dict[string, int] = {"a": 1}
	e: int = d["missing"]
	print("E:", e)
	print("E1:", e + 1)
	print("D:", d["nope"])
	s: dict[string, string] = {"a": "x"}
	t: string = s["missing"]
	print("T:", t)
	print("TL:", t + "!")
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
	want := "E: 0\nE1: 1\nD: \nT: \nTL: !\n"
	if got := compileAndRun(t, c); got != want {
		t.Fatalf("missing-key output mismatch: got %q, want %q", got, want)
	}
}

func TestUnsupportedDictMethodFailsExplicitly(t *testing.T) {
	_, err := lowerForTest(t, `program p
@ main ||:
	d: dict[string, int] = {"a": 1}
	d.push("x")
$
`)
	if err == nil || !strings.Contains(err.Error(), "dict") {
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

func TestFunctionPointerParameters(t *testing.T) {
	src := `program fnptr
@ identity |x:int| int:
	return x
$
@ twice |x:int| int:
	return x * 2
$
@ apply |f:fn|int| -> int, x:int| int:
	return f(x)
$
@ main ||:
	print(apply(&identity, 7), apply(&twice, 7))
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
	if got := compileAndRun(t, c); got != "7 14\n" {
		t.Fatalf("function pointer output mismatch: got %q", got)
	}
}

func TestSwitchExpressions(t *testing.T) {
	src := `program switchexpr
@ main ||:
	name: string = "b"
	v: int = switch name:
		on "a": 1
		on "b": 2
		_: 0
	$
	n: int = 3
	w: int = switch n:
		on 1, 2: 10
		on 3: 20
		_: 0
	$
	print(v, w)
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
	if got := compileAndRun(t, c); got != "2 20\n" {
		t.Fatalf("switch expression output mismatch: got %q", got)
	}
}

func TestStringByteAndSliceHelpers(t *testing.T) {
	src := `program strhelpers
@ main ||:
	s: string = "abc"
	print(s.byte_len(), s.byte_at(1), s.utf8_len())
	parts: array[string] = s.split(",")
	print(parts[0])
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
	if got := compileAndRun(t, c); got != "3 98 3\nabc\n" {
		t.Fatalf("string helper output mismatch: got %q", got)
	}
}

func TestTupleDeclarationAndAssignment(t *testing.T) {
	src := `program tuples
@ pair || int, int:
	return 1, 2
$
@ main ||:
	a, b := pair()
	print(a, b)
	c, d := 3, 5
	print(c, d)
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
	if got := compileAndRun(t, c); got != "1 2\n3 5\n" {
		t.Fatalf("tuple output mismatch: got %q", got)
	}
}

func TestHotReloadLoopHook(t *testing.T) {
	src := `program hook
@ main || do
    loop i: 0 to 2 do
        print(i)
    $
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
	if !strings.Contains(c, "#ifdef AHOY_HOT_RELOAD") ||
		!strings.Contains(c, "if (ahoy_check_reload()) break;") {
		t.Fatal("typed C did not emit a hot-reload loop hook")
	}
	// The hook must be inert in ordinary builds.
	if got := compileAndRun(t, c); got != "0\n1\n" {
		t.Fatalf("output with reload hooks compiled out = %q", got)
	}
}

func TestDoFunctionBodies(t *testing.T) {
	src := `program dobody
@ add |a:int, b:int| int do
	return a + b
$
@ main || do
	print(add(2, 3))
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
	if got := compileAndRun(t, c); got != "5\n" {
		t.Fatalf("do-body output mismatch: got %q", got)
	}
}

func TestWhenElseBranchAndStructContainers(t *testing.T) {
	src := `program whenelse
struct Holder:
	items: array[int]
$

@ main ||:
	h: Holder = Holder{}
	print(h.items.length)
	#if NOT_DEFINED then
		print(99)
	else
		h.items.push(7)
	$
	print(h.items[0])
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
	if got := compileAndRun(t, c); got != "0\n7\n" {
		t.Fatalf("when-else/struct-container output mismatch: got %q", got)
	}
}
