package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// programOutput extracts only the lines the compiled program printed from an
// `ahoy -r` transcript, ignoring compiler timing and banner lines.
func programOutput(transcript string) string {
	lines := strings.Split(strings.ReplaceAll(transcript, "\r\n", "\n"), "\n")
	start, end := -1, -1
	for i, line := range lines {
		if strings.TrimSpace(line) != "==================" {
			continue
		}
		if start < 0 {
			start = i + 1
		} else {
			end = i
			break
		}
	}
	if start < 0 || end < start {
		return transcript
	}
	program := strings.Join(lines[start:end], "\n")
	return strings.TrimRight(program, "\n") + "\n"
}

func runBackend(t *testing.T, dir, source, name string, typedIR bool) string {
	t.Helper()
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, name+"-out")
	if err := os.MkdirAll(outDir, 0755); err != nil {
		t.Fatal(err)
	}
	args := []string{"-f", filepath.Join(dir, source), "-r", "-o", name, "-output-dir", outDir}
	if typedIR {
		args = append(args, "-typed-ir")
	}
	cmd := exec.Command(compiler, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s failed: %v\n%s", strings.Join(args, " "), err, out)
	}
	return programOutput(string(out))
}

func TestTypedIRArrayParityWithCodegen(t *testing.T) {
	dir := t.TempDir()
	source := "parity.ahoy"
	src := `program parity
@ sum |xs:array[int]| int do
	total: int = 0
	loop i: 0 to xs.length() do
		total = total + xs[i]
	$
	return total
$

@ main || do
	xs: array[int] = [1, 2, 3]
	print(xs)
	nl: xs.length()
	n: int = int(nl)
	print(n)
	xs.push(4)
	print(xs)
	xs[1] = 9
	print(xs[1], xs)
	s: int = sum(xs)
	print(s)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy", false)
	typed := runBackend(t, dir, source, "typed", true)
	want := "[1, 2, 3]\n3\n[1, 2, 3, 4]\n9 [1, 9, 3, 4]\n17\n"
	if legacy != want {
		t.Fatalf("legacy output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIREmptyLiteralAndArrayReturnParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_ret.ahoy"
	src := `program parity_ret
@ make |n:int| array[int] do
	xs: array[int] = []
	loop i: 0 to n do
		xs.push(i)
	$
	return xs
$

@ main || do
	ys: array[int] = make(3)
	print(ys)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_ret", false)
	typed := runBackend(t, dir, source, "typed_ret", true)
	if legacy != "[0, 1, 2]\n" || typed != legacy {
		t.Fatalf("array return parity failed:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRStringInterpolationParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_strings.ahoy"
	src := `program parity_strings
@ main || do
	i: int = 3
	f: float = 1.5
	b: bool = true
	a: string = "ahoy"
	c: string = a + "!"
	s: string = f"i={i} f={f} b={b} a={a}"
	t: string = f"math {i + 2} plain"
	print(c)
	print(s)
	print(t)
	print("x" + "y")
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_strings", false)
	typed := runBackend(t, dir, source, "typed_strings", true)
	want := "ahoy!\ni=3 f=1.500000 b=1 a=ahoy\nmath 5 plain\nxy\n"
	if legacy != want {
		t.Fatalf("legacy string output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR string output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRStructParityWithCodegen(t *testing.T) {
	dir := t.TempDir()
	source := "parity_struct.ahoy"
	src := `program parity_struct
struct Point:
	x: int
	y: int
$

@ main || do
	p: Point = Point{x: 1, y: 2}
	print(p.x, p.y)
	p.x = 5
	print(p.x)
	q: Point = Point{y: p.x, x: p.y}
	print(q.x, q.y)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_struct", false)
	typed := runBackend(t, dir, source, "typed_struct", true)
	want := "1 2\n5\n2 5\n"
	if legacy != want {
		t.Fatalf("legacy struct output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR struct output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func runBackendArgs(t *testing.T, dir, source, name string, typedIR bool, extra ...string) (string, error) {
	t.Helper()
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, name+"-out")
	if err := os.MkdirAll(outDir, 0755); err != nil {
		t.Fatal(err)
	}
	args := []string{"-f", filepath.Join(dir, source), "-r", "-o", name, "-output-dir", outDir}
	args = append(args, extra...)
	if typedIR {
		args = append(args, "-typed-ir")
	}
	cmd := exec.Command(compiler, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func runBackendAllowError(t *testing.T, dir, source, name string, typedIR bool) string {
	t.Helper()
	out, _ := runBackendArgs(t, dir, source, name, typedIR, "-strict=false")
	return programOutput(out)
}

func TestTypedIRChainedFieldParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_chain.ahoy"
	src := `program parity_chain
struct Inner:
	x: int
$

struct Outer:
	child: Inner
$

@ main || do
	o: Outer = Outer{child: Inner{x: 1}}
	print(o.child.x)
	o.child.x = 5
	print(o.child.x)
	q: Outer = Outer{child: Inner{x: 9}}
	q.child.x = q.child.x + o.child.x
	print(q.child.x)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_chain", false)
	typed := runBackend(t, dir, source, "typed_chain", true)
	want := "1\n5\n14\n"
	if legacy != want {
		t.Fatalf("legacy chained output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR chained output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRDefaultAndNamedArgumentParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_params.ahoy"
	src := `program parity_params
@ add |a:int, b:int = 5, c:int = 7| int do
	return a + b + c
$

@ main || do
	x: int = add(1)
	y: int = add(1, c: 2)
	z: int = add(c: 3, a: 1, b: 4)
	print(x, y, z)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_params", false)
	typed := runBackend(t, dir, source, "typed_params", true)
	want := "13 8 8\n"
	if legacy != want {
		t.Fatalf("legacy default/named output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR default/named output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRSwitchAndDeferParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_switch.ahoy"
	src := `program parity_switch
@ classify |x:int| int do
	defer print("cleanup")
	switch x:
		on 1: return 10
		on 2: return 20
		_: return 0
	$
	return -1
$

@ work || do
	defer print("cleanup")
	print("work")
$

@ main || do
	a: int = classify(1)
	b: int = classify(7)
	print(a, b)
	work()
	work()
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_switch", false)
	typed := runBackend(t, dir, source, "typed_switch", true)
	want := "cleanup\n10 0\nwork\ncleanup\nwork\ncleanup\n"
	if legacy != want {
		t.Fatalf("legacy switch/defer output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR switch/defer output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRMultipleReturnParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_tuples.ahoy"
	src := `program parity_tuples
@ divmod |a:int, b:int| int, int do
	q: int = a / b
	r: int = a % b
	return q, r
$

@ main || do
	q: int = 0
	r: int = 0
	q, r = divmod(17, 5)
	print(q, r)
	divmod(9, 4)
	print(q, r)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_tuples", false)
	typed := runBackend(t, dir, source, "typed_tuples", true)
	want := "3 2\n3 2\n"
	if legacy != want {
		t.Fatalf("legacy tuple output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR tuple output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRGlobalAndStaticParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_globals.ahoy"
	src := `program parity_globals
seed: int = 10
offset: int = seed + 5

@ bump || int do
	static hits: int = 0
	hits = hits + 1
	seed = seed + hits
	return seed + offset
$

@ main || do
	a: int = bump()
	b: int = bump()
	print(seed)
	print(a, b)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_globals", false)
	typed := runBackend(t, dir, source, "typed_globals", true)
	want := "13\n26 28\n"
	if legacy != want {
		t.Fatalf("legacy global output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR global output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRCrashReportParity(t *testing.T) {
	dir := t.TempDir()
	source := "crashloc.ahoy"
	src := `program crashloc
@ main || do
	a: int = 10
	b: int = 0
	c: int = a / b
	print(c)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackendAllowError(t, dir, source, "legacy_crash", false)
	typed := runBackendAllowError(t, dir, source, "typed_crash", true)
	if typed != legacy {
		t.Fatalf("typed-IR crash report drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
	for _, want := range []string{
		"Ahoy Program Crashed (SIGFPE)",
		"crashloc.ahoy:5 in main",
		"Fault: integer division by zero",
	} {
		if !strings.Contains(typed, want) {
			t.Errorf("crash report missing %q:\n%s", want, typed)
		}
	}
}

func TestTypedIRBoundedWaitTimeoutParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_timeout.ahoy"
	src := `program parity_timeout
@ slow |xs:array[int]| void do
	sleep(300)
	xs[0] = 7
$

@ main || do
	xs: array[int] = [0]
	ahoy slow(xs)
	ahoy_wait(50)
	print(xs[0])
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacyOut, legacyErr := runBackendArgs(t, dir, source, "legacy_timeout", false)
	typedOut, typedErr := runBackendArgs(t, dir, source, "typed_timeout", true)
	if legacyErr == nil || typedErr == nil {
		t.Fatalf("both backends should fail on wait timeout:\nlegacy err=%v out=%q\ntyped err=%v out=%q",
			legacyErr, legacyOut, typedErr, typedOut)
	}
	extract := func(text string) string {
		i := strings.Index(text, "FATAL:")
		if i < 0 {
			return text
		}
		return text[i:]
	}
	if extract(legacyOut) != extract(typedOut) {
		t.Fatalf("timeout report drifted:\nlegacy: %q\ntyped:  %q", extract(legacyOut), extract(typedOut))
	}
}

func TestTypedIRTaskGroupReportParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_tasks.ahoy"
	src := `program parity_tasks
@ slow |xs:array[int]| void do
	total: int = 0
	loop i:0 to 50000000 do
		total += i & 1
	$
	xs[0] = total
$

@ main || do
	xs: array[int] = [0]
	ahoy slow(xs)
	before: string = ahoy_tasks()
	print(before)
	ahoy_wait(1000)
	after: string = ahoy_tasks()
	print(after)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_tasks", false)
	typed := runBackend(t, dir, source, "typed_tasks", true)
	if typed != legacy {
		t.Fatalf("task group report drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
	if !strings.Contains(legacy, "group: 1 outstanding") || !strings.Contains(legacy, "'slow'") {
		t.Fatalf("legacy report shape changed: %q", legacy)
	}
}

func TestTypedIRCalleeCreatedAliasParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_callee_alias.ahoy"
	src := `program parity_callee_alias
@ set |dst:array[int], src:array[int]| void do
	dst = src
$
@ bump |xs:array[int]| void do
	xs[0] = xs[0] + 1
$
@ main || do
	a: array[int] = [0]
	b: array[int] = [5]
	set(a, b)
	ahoy bump(a)
	print(b[0])
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_callee_alias", false)
	typed := runBackend(t, dir, source, "typed_callee_alias", true)
	if legacy != "5\n" || typed != legacy {
		t.Fatalf("callee-created alias parity failed:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRInterproceduralAliasParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_interalias.ahoy"
	src := `program parity_interalias
@ share |xs:array[int]| array[int] do
	return xs
$

@ bump |xs:array[int]| void do
	xs[0] = xs[0] + 1
$

@ main || do
	a: array[int] = [0]
	b: array[int] = share(a)
	ahoy bump(b)
	print(a[0])
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_interalias", false)
	typed := runBackend(t, dir, source, "typed_interalias", true)
	want := "1\n"
	if legacy != want || typed != legacy {
		t.Fatalf("interprocedural alias parity failed:\nlegacy: %q\ntyped:  %q\nwant:   %q", legacy, typed, want)
	}
}

func TestTypedIRHeapFieldAliasGraphParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_heapgraph.ahoy"
	src := `program parity_heapgraph
struct Box:
	items: array[int]
$

@ bump |xs:array[int]| void do
	xs[0] = xs[0] + 1
$

@ nested |b:Box| void do
	ahoy bump(b.items)
	ahoy_wait(1000)
$

@ main || do
	xs: array[int] = [0]
	b: Box = Box{items: xs}
	other: array[int] = [5]
	ahoy bump(other)
	ahoy nested(b)
	ahoy_wait(1000)
	print(xs[0], other[0])
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_heapgraph", false)
	typed := runBackend(t, dir, source, "typed_heapgraph", true)
	want := "1 6\n"
	if legacy != want || typed != legacy {
		t.Fatalf("heap field alias graph parity failed:\nlegacy: %q\ntyped:  %q\nwant:   %q", legacy, typed, want)
	}
}

func TestTypedIRLargeTaskGraphParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_many.ahoy"
	src := `program parity_many
@ bump |xs:array[int]| void do
	xs[0] = xs[0] + 1
$

@ main || do
	xs: array[int] = [0]
	loop i:0 to 20 do
		ahoy bump(xs)
	$
	ahoy_wait(5000)
	print(xs[0])
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_many", false)
	typed := runBackend(t, dir, source, "typed_many", true)
	want := "20\n"
	if legacy != want || typed != legacy {
		t.Fatalf("large task graph parity failed:\nlegacy: %q\ntyped:  %q\nwant:   %q", legacy, typed, want)
	}
}

func TestTypedIRFieldPathTaskGraphParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_fieldgraph.ahoy"
	src := `program parity_fieldgraph
struct Inner:
	value: int
$

struct Holder:
	child: Inner
$

@ bump |hs:array[Holder], v:int| void do
	hs[0].child.value = hs[0].child.value + v
$

@ bump_int |xs:array[int], v:int| void do
	xs[0] = xs[0] + v
$

@ nested |hs:array[Holder]| void do
	ahoy bump(hs, 3)
	ahoy_wait(1000)
$

@ main || do
	hs: array[Holder] = [Holder{child: Inner{value: 1}}]
	xs: array[int] = [10]
	ahoy bump(hs, 5)
	ahoy bump_int(xs, 2)
	ahoy nested(hs)
	ahoy_wait(1000)
	print(hs[0].child.value, xs[0])
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_fieldgraph", false)
	typed := runBackend(t, dir, source, "typed_fieldgraph", true)
	want := "9 12\n"
	if legacy != want || typed != legacy {
		t.Fatalf("field-path task graph parity failed:\nlegacy: %q\ntyped:  %q\nwant:   %q", legacy, typed, want)
	}
}

func TestTypedIRAliasRootParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_alias_root.ahoy"
	src := `program parity_alias_root
@ bump |xs:array[int], v:int| void do
	xs[0] = xs[0] + v
$

@ main || do
	xs: array[int] = [1]
	same: array[int] = xs
	ahoy bump(same, 5)
	a: int = xs[0]
	print(a)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_alias_root", false)
	typed := runBackend(t, dir, source, "typed_alias_root", true)
	want := "6\n"
	if legacy != want || typed != legacy {
		t.Fatalf("alias root parity failed:\nlegacy: %q\ntyped:  %q\nwant:   %q", legacy, typed, want)
	}
}

func TestTypedIRRepresentativeProgramParity(t *testing.T) {
	dir := t.TempDir()
	header := filepath.Join(dir, "util.h")
	if err := os.WriteFile(header, []byte(
		"#ifndef UTIL_H\n#define UTIL_H\n"+
			"static int add1(int x);\n"+
			"static int add1(int x) { return x + 1; }\n#endif\n"), 0644); err != nil {
		t.Fatal(err)
	}
	source := "parity_mixed.ahoy"
	src := fmt.Sprintf(`program parity_mixed
import %q

@ bump |xs:array[int], v:int| void do
	xs[0] = xs[0] + v
$

@ nested |xs:array[int]| void do
	ahoy bump(xs, 3)
	ahoy_wait(1000)
$

@ main || do
	xs: array[int] = [1]
	same: array[int] = xs
	ys: array[int] = [10]
	ahoy bump(same, 5)
	ahoy bump(ys, 2)
	ahoy nested(xs)
	ahoy_wait(1000)
	a: int = xs[0]
	b: int = ys[0]
	n: int = add1(a)
	d: dict[string, int] = {"k": a}
	v: view[int] = xs.view(0, 1)
	print(a, b, n, d["k"], v[0])
$
`, header)
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_mixed", false)
	typed := runBackend(t, dir, source, "typed_mixed", true)
	want := "9 12 10 9 9\n"
	if legacy != want || typed != legacy {
		t.Fatalf("representative program parity failed:\nlegacy: %q\ntyped:  %q\nwant:   %q", legacy, typed, want)
	}
}

func TestTypedIRTaskGraphParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_graph.ahoy"
	src := `program parity_graph
@ fill |a:array[int], v:int| void do
	a[0] = v
$

@ nested |a:array[int]| void do
	ahoy fill(a, 7)
	ahoy_wait(1000)
$

@ main || do
	a: array[int] = [0]
	b: array[int] = [0]
	ahoy fill(a, 1)
	ahoy fill(b, 2)
	ahoy nested(a)
	ahoy_wait(1000)
	x: int = a[0]
	y: int = b[0]
	print(x, y)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_graph", false)
	typed := runBackend(t, dir, source, "typed_graph", true)
	want := "7 2\n"
	if legacy != want {
		t.Fatalf("legacy task graph output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR task graph drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRSpawnAutojoinParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_autojoin.ahoy"
	src := `program parity_autojoin
@ fill |a:array[int]| void do
	a[0] = 42
$

@ main || do
	a: array[int] = [0]
	ahoy fill(a)
	print(a[0])
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_autojoin", false)
	typed := runBackend(t, dir, source, "typed_autojoin", true)
	want := "42\n"
	if legacy != want {
		t.Fatalf("legacy autojoin output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR autojoin drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRSpawnHandoffParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_handoff.ahoy"
	src := `program parity_handoff
@ fill |a:array[int]| void do
	a[0] = 42
$

@ main || do
	a: array[int] = [0]
	ahoy fill(a)
	n: int = ahoy_task_count()
	print(n)
	ahoy_wait(1000)
	print(a[0])
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_handoff", false)
	typed := runBackend(t, dir, source, "typed_handoff", true)
	want := "1\n42\n"
	if legacy != want {
		t.Fatalf("legacy spawn handoff output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR spawn handoff drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRPrintViewShapeParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_printview.ahoy"
	src := `program parity_printview
@ main || do
	xs: array[int] = [1, 2, 3]
	v: view[int] = xs.view(0, 2)
	print(v)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackendAllowError(t, dir, source, "legacy_printview", false)
	typed := runBackendAllowError(t, dir, source, "typed_printview", true)
	integer := regexp.MustCompile(`^-?[0-9]+\n$`)
	if !integer.MatchString(legacy) || !integer.MatchString(typed) {
		t.Fatalf("print(view) shape drifted:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRBufferViewIterationRejectedParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_baditer.ahoy"
	src := `program parity_baditer
@ main || do
	xs: array[int] = [1, 2, 3]
	v: view[int] = xs.view(0, 2)
	loop x in v do
		print(x)
	$
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacyOut, legacyErr := runBackendArgs(t, dir, source, "legacy_baditer", false)
	typedOut, typedErr := runBackendArgs(t, dir, source, "typed_baditer", true)
	if legacyErr == nil || typedErr == nil {
		t.Fatalf("both backends should reject view iteration:\nlegacy err=%v out=%q\ntyped err=%v out=%q",
			legacyErr, legacyOut, typedErr, typedOut)
	}
}

func TestTypedIRGotoParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_goto.ahoy"
	src := `program parity_goto
@ main || do
	i: int = 0
	again:
		i = i + 1
	$
	if i < 3 then
		goto again
	$
	print(i)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacyOut, legacyErr := runBackendArgs(t, dir, source, "legacy_goto", false)
	typedOut, typedErr := runBackendArgs(t, dir, source, "typed_goto", true)
	if legacyErr == nil || typedErr == nil {
		t.Fatalf("both backends should reject goto in checked builds:\nlegacy err=%v out=%q\ntyped err=%v out=%q",
			legacyErr, legacyOut, typedErr, typedOut)
	}
	for _, want := range []string{"labels are not supported", "goto is not supported"} {
		if !strings.Contains(legacyOut, want) || !strings.Contains(typedOut, want) {
			t.Errorf("diagnostic %q missing:\nlegacy: %q\ntyped:  %q", want, legacyOut, typedOut)
		}
	}
	legacyNoSem, legacyErr := runBackendArgs(t, dir, source, "legacy_goto_ns", false, "-no_semantics")
	typedNoSem, typedErr := runBackendArgs(t, dir, source, "typed_goto_ns", true, "-no_semantics")
	if legacyErr != nil || typedErr != nil {
		t.Fatalf("both backends should accept goto with -no_semantics:\nlegacy err=%v out=%q\ntyped err=%v out=%q",
			legacyErr, legacyNoSem, typedErr, typedNoSem)
	}
	if programOutput(legacyNoSem) != programOutput(typedNoSem) {
		t.Fatalf("goto output drifted:\nlegacy: %q\ntyped:  %q",
			programOutput(legacyNoSem), programOutput(typedNoSem))
	}
}

func TestTypedIRCStructParity(t *testing.T) {
	dir := t.TempDir()
	header := filepath.Join(dir, "pair.h")
	if err := os.WriteFile(header, []byte(
		"#ifndef PAIR_H\n#define PAIR_H\n"+
			"typedef struct Pair { int a; int b; } Pair;\n"+
			"static int pair_sum(Pair p);\n"+
			"static int pair_sum(Pair p) { return p.a + p.b; }\n#endif\n"), 0644); err != nil {
		t.Fatal(err)
	}
	source := "parity_cstruct.ahoy"
	src := fmt.Sprintf(`program parity_cstruct
import %q

@ main || do
	p: Pair = Pair{}
	p.a = 2
	p.b = 3
	n: int = pair_sum(p)
	print(n)
$
`, header)
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_cstruct", false)
	typed := runBackend(t, dir, source, "typed_cstruct", true)
	want := "5\n"
	if legacy != want {
		t.Fatalf("legacy C struct output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR C struct output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRPolymorphicContractParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_poly.ahoy"
	src := `program parity_poly
contract Greeter:
	greet |name:string| string
$

struct English:
	tag: int
$

struct French:
	tag: int
$

@ (g English) greet |name:string| string do
	return "hi " + name
$

@ (g French) greet |name:string| string do
	return "salut " + name
$

@ main || do
	g: Greeter = Greeter.from(English{tag: 1})
	a: string = g.greet("x")
	print(a)
	g = Greeter.from(French{tag: 2})
	b: string = g.greet("y")
	print(b)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_poly", false)
	typed := runBackend(t, dir, source, "typed_poly", true)
	want := "hi x\nsalut y\n"
	if legacy != want {
		t.Fatalf("legacy polymorphic output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR polymorphic output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRSpawnParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_spawn.ahoy"
	src := `program parity_spawn
@ twice |x:int| int do
	return x * 2
$

@ main || do
	r: ahoy twice(4)
	n: int = ahoy_task_count()
	print(r, n)
	ahoy_wait(1000)
	m: int = ahoy_task_count()
	print(m)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_spawn", false)
	typed := runBackend(t, dir, source, "typed_spawn", true)
	want := "8 1\n0\n"
	if legacy != want {
		t.Fatalf("legacy spawn output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR spawn output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRImportParity(t *testing.T) {
	dir := t.TempDir()
	header := filepath.Join(dir, "mathutils.h")
	if err := os.WriteFile(header, []byte(
		"#ifndef MATHUTILS_H\n#define MATHUTILS_H\n"+
			"static int twice(int x);\n"+
			"static int twice(int x) { return x * 2; }\n#endif\n"), 0644); err != nil {
		t.Fatal(err)
	}
	source := "parity_import.ahoy"
	src := fmt.Sprintf(`program parity_import
import %q

@ main || do
	n: int = twice(3)
	print(n)
$
`, header)
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_import", false)
	typed := runBackend(t, dir, source, "typed_import", true)
	want := "6\n"
	if legacy != want {
		t.Fatalf("legacy import output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR import output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRSoAParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_soa.ahoy"
	src := `program parity_soa
struct:soa P:
	x: int
	y: int
$

@ main || do
	ps: P = P.new()
	ps.push(1, 2)
	ps.push(3, 4)
	nl: ps.length()
	n: int = int(nl)
	print(n, ps.x[0], ps.y[1])
	ps.x[0] = 7
	print(ps.x[0])
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_soa", false)
	typed := runBackend(t, dir, source, "typed_soa", true)
	want := "2 1 4\n7\n"
	if legacy != want {
		t.Fatalf("legacy SoA output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR SoA output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRPartialObjectAndHelpersParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_helpers.ahoy"
	src := `program parity_helpers
struct Pair:
	a: int
	b: string
$

@ main || do
	p: Pair = Pair{a: 2, b: ""}
	s: string = f"n={p.a}"
	xs: array[int] = [1, 2, 3]
	xs.pop()
	xs.clear()
	u: string = p.b.upper()
	nl: xs.length()
	n: int = int(nl)
	print(s, u, n)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_helpers", false)
	typed := runBackend(t, dir, source, "typed_helpers", true)
	want := "n=2  0\n"
	if legacy != want || typed != legacy {
		t.Fatalf("partial object helper parity failed:\nlegacy: %q\ntyped:  %q\nwant:   %q", legacy, typed, want)
	}
}

func TestTypedIRIsListParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_islist.ahoy"
	src := `program parity_islist
@ main || do
	x: int = 2
	if x is 1, 2, 3 then
		print("one")
	$
	if x is 7, 8 then
		print("two")
	$
	y: string = "b"
	if y is "a", "b", "c" then
		print("three")
	$
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_islist", false)
	typed := runBackend(t, dir, source, "typed_islist", true)
	want := "one\nthree\n"
	if legacy != want || typed != legacy {
		t.Fatalf("is-list parity failed:\nlegacy: %q\ntyped:  %q\nwant:   %q", legacy, typed, want)
	}
}

func TestTypedIRPredicatesAndDictIterationParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_predicates.ahoy"
	src := `program parity_predicates
@ main || do
	xs: array[int] = [1, 2, 3, 4]
	a: bool = xs.all(x do x > 0)
	f: array[int] = xs.filter(x do x > 2)
	c: int = xs.count_if(x do x > 2)
	i: int = xs.find_index(x do x is 3)
	v: int = xs.find(x do x is 4)
	none: int = xs.find_index(x do x is 99)
	d: {"k": 7}
	loop key, val in d do
		print(key, val)
	$
	print(a, f, c, i, v, none)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_predicates", false)
	typed := runBackend(t, dir, source, "typed_predicates", true)
	want := "k 7\n1 [3, 4] 2 2 4 -1\n"
	if legacy != want || typed != legacy {
		t.Fatalf("predicate/dict parity failed:\nlegacy: %q\ntyped:  %q\nwant:   %q", legacy, typed, want)
	}
}

func TestTypedIRIterationParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_iter.ahoy"
	src := `program parity_iter
@ main || do
	xs: array[int] = [2, 4, 6]
	total: int = 0
	loop x in xs do
		total = total + x
	$
	print(total)
	words: array[string] = ["a", "b"]
	loop w in words do
		print(w)
	$
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_iter", false)
	typed := runBackend(t, dir, source, "typed_iter", true)
	want := "12\na\nb\n"
	if legacy != want {
		t.Fatalf("legacy iteration output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR iteration output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRBufferAndViewParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_buffer.ahoy"
	src := `program parity_buffer
@ main || do
	b: buffer[int] = buffer_int(3)
	b[0] = 7
	b[1] = 9
	nl: length(b)
	n: int = int(nl)
	print(b[0], n)
	xs: array[int] = [1, 2, 3, 4]
	v: view[int] = xs.view(1, 3)
	ml: v.length()
	m: int = int(ml)
	print(v[0], m)
	v[0] = 42
	print(xs[1])
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_buffer", false)
	typed := runBackend(t, dir, source, "typed_buffer", true)
	want := "7 3\n2 2\n42\n"
	if legacy != want {
		t.Fatalf("legacy buffer/view output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR buffer/view output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRMethodsAndContractParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_methods.ahoy"
	src := `program parity_methods
contract Greeter:
	greet |name:string| string
$

struct English:
	tag: int
$

@ (g English) greet |name:string| string do
	return "hi " + name
$

@ (g English) tag_value || int do
	return g.tag
$

@ main || do
	e: English = English{tag: 7}
	n: int = e.tag_value()
	print(n)
	g: Greeter = Greeter.from(e)
	s: string = g.greet("x")
	print(s)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_methods", false)
	typed := runBackend(t, dir, source, "typed_methods", true)
	want := "7\nhi x\n"
	if legacy != want {
		t.Fatalf("legacy method/contract output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR method/contract output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRLambdaParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_lambda.ahoy"
	src := `program parity_lambda
@ main || do
	xs: array[int] = [1, 2, 3]
	ys: array[int] = xs.map(x do x * 2)
	print(ys)
	has: bool = xs.any(x do x is 2)
	print(has)
	none: bool = xs.any(x do x > 9)
	print(none)
	base: int = 10
	f: fn|int|->int = (x:int) do x + base
	n: int = f(2)
	print(n)
	m: int = f(5)
	print(m)
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_lambda", false)
	typed := runBackend(t, dir, source, "typed_lambda", true)
	want := "[2, 4, 6]\n1\n0\n12\n15\n"
	if legacy != want {
		t.Fatalf("legacy lambda output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR lambda output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRSumParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_sum.ahoy"
	src := `program parity_sum
sum Shape:
	None
	Circle|radius:float|
	Rect|w:float, h:float|
$

@ main || do
	s: Shape = Shape.Circle(2.5)
	print(s.kind)
	print(s.radius)
	t: Shape = Shape.None()
	print(t.kind)
	r: Shape = Shape.Rect(3.0, 4.0)
	print(r.w, r.h)
	if r.kind is 2 then
		print("rect")
	$
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_sum", false)
	typed := runBackend(t, dir, source, "typed_sum", true)
	want := "1\n2.5\n0\n3 4\nrect\n"
	if legacy != want {
		t.Fatalf("legacy sum output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR sum output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIREnumParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_enum.ahoy"
	src := `program parity_enum
enum Color:
	red
	green
	blue
$

@ main || do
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
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_enum", false)
	typed := runBackend(t, dir, source, "typed_enum", true)
	want := "1\n2\ngreen\n"
	if legacy != want {
		t.Fatalf("legacy enum output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR enum output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRMissingKeyParity(t *testing.T) {
	dir := t.TempDir()
	source := "parity_missing.ahoy"
	src := `program parity_missing
@ main || do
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
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_missing", false)
	typed := runBackend(t, dir, source, "typed_missing", true)
	want := "E: 0\nE1: 1\nD: \nT: \nTL: !\n"
	if legacy != want {
		t.Fatalf("legacy missing-key output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR missing-key output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRDictParityWithCodegen(t *testing.T) {
	dir := t.TempDir()
	source := "parity_dict.ahoy"
	src := `program parity_dict
@ main || do
	d: dict[string, int] = {"a": 1, "b": 2}
	print(d)
	x: int = d["a"]
	print(x)
	d["c"]: 3
	nl: d.length
	n: int = int(nl)
	print(n)
	print(d)
	d["b"] = 7
	print(d["b"])
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_dict", false)
	typed := runBackend(t, dir, source, "typed_dict", true)
	want := "{\"a\": 1, \"b\": 2}\n1\n3\n{\"a\": 1, \"b\": 2, \"c\": 3}\n7\n"
	if legacy != want {
		t.Fatalf("legacy dict output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR dict output drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}

func TestTypedIRStringArrayParityWithCodegen(t *testing.T) {
	dir := t.TempDir()
	source := "parity_str.ahoy"
	src := `program parity_str
@ main || do
	words: array[string] = ["ahoy", "atoy"]
	print(words)
	words.push("typed")
	print(words)
	words[0] = "ir"
	print(words[0])
$
`
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_str", false)
	typed := runBackend(t, dir, source, "typed_str", true)
	want := "[\"ahoy\", \"atoy\"]\n[\"ahoy\", \"atoy\", \"typed\"]\nir\n"
	if legacy != want {
		t.Fatalf("legacy string-array output changed: got %q, want %q", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR string arrays drifted from codegen:\nlegacy: %q\ntyped:  %q", legacy, typed)
	}
}
