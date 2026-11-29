package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Feature tests for non-owning views, struct-of-arrays containers, and
// contract + receiver-method generated callback tables. These use temporary files so the
// regular input/ corpus is unaffected.

func writeFeatureProgram(t *testing.T, name, src string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name+".ahoy")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func runFeatureProgram(t *testing.T, name, src string) string {
	t.Helper()
	compiler := testCompilerPath(t)
	path := writeFeatureProgram(t, name, src)
	out, err := compileAndRun(t, path, compiler)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return out
}

func TestNonOwningViewSlices(t *testing.T) {
	out := runFeatureProgram(t, "view_slices", `program view_slices

@ sum_view |v:view[int]| int do
    total: 0
    n: v.length()
    loop i:0 to n do
        total = total + v[i]
    $
    return total
$

@ main || do
    xs: array[int] = [10, 20, 30, 40, 50]
    v: view[int] = xs.view(1, 4)
    n: v.length()
    print(n)
    print(v[0])
    print(v[2])
    s: sum_view(v)
    print(s)
    v[0] = 99
    print(xs[1])
    sub: view[int] = v.view(1, 2)
    m: sub.length()
    print(m)
    print(sub[0])
$
`)
	want := "3\n20\n40\n90\n99\n1\n30\n"
	if out != want {
		t.Fatalf("view output mismatch\nwant:\n%q\ngot:\n%q", want, out)
	}
}

func TestStructSoaContainer(t *testing.T) {
	out := runFeatureProgram(t, "struct_soa", `program struct_soa

struct:soa Particle:
    x: float
    y: float
    vx: float
    vy: float
$

struct:soa Named:
    id: int
    label: string
    hp: int
$

@ main || do
    ps: Particle = Particle.new()
    ps.push(1.0, 2.0, 0.5, 0.25)
    ps.push(3.0, 4.0, -0.5, 0.75)
    n: ps.length()
    print(n)
    print(ps.x[0])
    print(ps.y[1])
    ps.x[1] = 99.0
    print(ps.x[1])
    ps.clear()
    m: ps.length()
    print(m)

    ns: Named = Named.new()
    ns.push(1, "alpha", 10)
    ns.push(2, "beta", 20)
    k: ns.length()
    print(k)
    print(ns.id[1])
    print(ns.label[0])
    print(ns.hp[1])
$
`)
	want := "2\n1\n4\n99\n0\n2\n2\nalpha\n20\n"
	if out != want {
		t.Fatalf("struct:soa output mismatch\nwant:\n%q\ngot:\n%q", want, out)
	}

	// Numeric columns must be flat growable columns, not boxed AhoyArray
	// elements. This is the performance contract.
	matches, _ := filepath.Glob(filepath.Join("output", "*.c"))
	var c strings.Builder
	for _, m := range matches {
		raw, err := os.ReadFile(m)
		if err == nil {
			c.Write(raw)
		}
	}
	for _, needle := range []string{"AhoyColF64", "AhoyColI32", "ahoy_col_f64_push", "ahoy_col_i32_push"} {
		if !strings.Contains(c.String(), needle) {
			t.Errorf("generated C does not contain flat column symbol %q", needle)
		}
	}
}

func TestContractsGenerateCallbackTable(t *testing.T) {
	out := runFeatureProgram(t, "contracts", `program contracts

contract Greeter:
    greet |name:string| string
    number || int
$

struct English:
    prefix: string
$

@ (self English) greet |name:string| string do
    return self.prefix + name
$
@ (self English) number || int do
    return 42
$

@ main || do
    e: English = English{prefix: "hi "}
    g: Greeter = Greeter.from(e)
    s: g.greet("bob")
    print(s)
    n: g.number()
    print(n)
$
`)
	want := "hi bob\n42\n"
	if out != want {
		t.Fatalf("contract table output mismatch\nwant:\n%q\ngot:\n%q", want, out)
	}

	cPath := filepath.Join("output", "contracts.c")
	raw, err := os.ReadFile(cPath)
	if err != nil {
		t.Fatalf("read generated C: %v", err)
	}
	c := string(raw)
	for _, needle := range []string{
		"Greeter_from_English",
		"__ahoy_contract_Greeter_English_greet",
		"__ahoy_contract_Greeter_English_number",
		"GreeterVTable",
		".vt = &",
	} {
		if !strings.Contains(c, needle) {
			t.Errorf("generated C does not contain %q", needle)
		}
	}
}

func TestViewFieldAndReturn(t *testing.T) {
	out := runFeatureProgram(t, "view_fields", `program view_fields

struct Holder:
    v: view[int]
$

@ first_two |xs:array[int]| view[int] do
    return xs.view(0, 2)
$

@ main || do
    xs: array[int] = [10, 20, 30]
    h: Holder = Holder{v: xs.view(0, 2)}
    h.v[0] = 77
    a: h.v[0]
    print(a)
    print(xs[0])
    v: view[int] = first_two(xs)
    n: v.length()
    print(n)
    print(v[1])
$
`)
	want := "77\n77\n2\n20\n"
	if out != want {
		t.Fatalf("view field/return output mismatch\nwant:\n%q\ngot:\n%q", want, out)
	}
}

// TestSoaViewStaleAfterGrowth verifies the generation-checked view path: a view
// made before a column realloc must fail with a clear diagnostic instead of
// reading freed memory.
func TestSoaViewStaleAfterGrowth(t *testing.T) {
	full := `program soa_stale_view

struct:soa P:
    x: float
$

@ main || do
    p: P = P.new()
    p.x.push(7.0)
    v: view[float] = p.x.view(0, 1)
    loop i:0 to 64 do
        p.x.push(float(i))
    $
    print(v[0])
$
`
	path := writeFeatureProgram(t, "soa_stale_view", full)
	_, err := compileAndRun(t, path, testCompilerPath(t))
	if err == nil {
		t.Fatal("expected stale-view runtime error, got success")
	}
	if !strings.Contains(err.Error(), "View is stale: backing storage was reallocated") {
		t.Fatalf("missing stale-view diagnostic: %v", err)
	}
}

func TestSoaColumnAPI(t *testing.T) {
	out := runFeatureProgram(t, "soa_column_api", `program soa_column_api

struct:soa P:
    x: float
    y: int
$

@ main || do
    p: P = P.new()
    p.x.push(1.5)
    p.x.push(2.5)
    p.y.push(10)
    n: p.x.length()
    print(n)
    print(p.x[1])
    print(p.y[0])
$
`)
	want := "2\n2.5\n10\n"
	if out != want {
		t.Fatalf("column API output mismatch\nwant:\n%q\ngot:\n%q", want, out)
	}
}

func TestSoaFlatStringAndStructColumns(t *testing.T) {
	out := runFeatureProgram(t, "soa_flat_mixed", `program soa_flat_mixed

struct Point:
    x: float
    y: float
$

struct:soa Body:
    name: string
    pos: Point
    hp: int
    mass: float
$

@ main || do
    b: Body = Body.new()
    b.push("alpha", Point{x: 1.0, y: 2.0}, 10, 1.5)
    b.push("beta", Point{x: 3.0, y: 4.0}, 20, 2.5)
    print(b.name[0])
    print(b.pos[1].x)
    print(b.hp[1])
    print(b.mass[0])
    b.pos[0] = Point{x: 7.0, y: 8.0}
    print(b.pos[0].x)
    b.clear()
    b.push("gamma", Point{x: 0.0, y: 0.0}, 1, 0.5)
    print(b.name[0])
    n: b.length()
    print(n)
    b.destroy()
    n2: b.length()
    print(n2)
$
`)
	want := "alpha\n3\n20\n1.5\n7\ngamma\n1\n0\n"
	if out != want {
		t.Fatalf("flat string/struct column output mismatch\nwant:\n%q\ngot:\n%q", want, out)
	}
	raw, err := os.ReadFile(filepath.Join("output", "soa_flat_mixed.c"))
	if err != nil {
		t.Fatalf("read generated C: %v", err)
	}
	c := string(raw)
	for _, needle := range []string{"AhoyColStr", "AhoyCol_Point", "ahoy_col_str_push", "ahoy_col_Point_push", "ahoy_soa_Body_destroy"} {
		if !strings.Contains(c, needle) {
			t.Errorf("generated C does not contain %q", needle)
		}
	}
}

func TestSoaColumnViews(t *testing.T) {
	out := runFeatureProgram(t, "soa_column_views", `program soa_column_views

struct Point:
    x: float
    y: float
$

struct:soa Body:
    name: string
    pos: Point
    hp: int
    mass: float
$

@ main || do
    b: Body = Body.new()
    b.push("alpha", Point{x: 1.0, y: 2.0}, 10, 1.5)
    b.push("beta", Point{x: 3.0, y: 4.0}, 20, 2.5)

    m: view[float] = b.mass.view(0, 2)
    sn: m.length()
    print(sn)
    m[0] = 9.5
    print(b.mass[0])

    h: view[int] = b.hp.view(1, 2)
    print(h[0])
    h[0] = 42
    print(b.hp[1])

    s: view[string] = b.name.view(0, 2)
    print(s[1])

    pv: view[Point] = b.pos.view(0, 2)
    print(pv[0].y)
    pv[1] = Point{x: 5.0, y: 6.0}
    print(b.pos[1].x)

    sub: view[float] = m.view(1, 2)
    subn: sub.length()
    print(subn)
    sub[0] = 7.25
    print(b.mass[1])
    b.destroy()
$
`)
	want := "2\n9.5\n20\n42\nbeta\n2\n5\n1\n7.25\n"
	if out != want {
		t.Fatalf("column view output mismatch\nwant:\n%q\ngot:\n%q", want, out)
	}
	var c strings.Builder
	for _, name := range []string{"soa_column_views.c", "main_soa_column_views.c", "main.h"} {
		raw, err := os.ReadFile(filepath.Join("output", name))
		if err != nil {
			t.Fatalf("read generated %s: %v", name, err)
		}
		c.Write(raw)
	}
	for _, needle := range []string{"AHOY_VIEW_F64", "AHOY_VIEW_I32", "AHOY_VIEW_STR", "AHOY_VIEW_STRUCT"} {
		if !strings.Contains(c.String(), needle) {
			t.Errorf("generated C does not contain view kind %q", needle)
		}
	}
}

func TestSoaAutofreeAndDestroy(t *testing.T) {
	out := runFeatureProgram(t, "soa_autofree", `program soa_autofree

struct:soa Particle:
    x: float
    name: string
$

@ make || do
    p: Particle = Particle.new()
    p.push(1.5, "hi")
    p.push(2.5, "there")
    print(p.name[1])
$

@ main || do
    make()
    loop i:0 to 2 do
        q: Particle = Particle.new()
        q.push(float(i), "loop")
        print(q.x[0])
    $
    r: Particle = Particle.new()
    r.push(9.0, "manual")
    r.destroy()
    rn: r.length()
    print(rn)
    print("done")
$
`)
	want := "there\n0\n1\n0\ndone\n"
	if out != want {
		t.Fatalf("autofree output mismatch\nwant:\n%q\ngot:\n%q", want, out)
	}
	raw, err := os.ReadFile(filepath.Join("output", "main_soa_autofree.c"))
	if err != nil {
		t.Fatalf("read generated C: %v", err)
	}
	c := string(raw)
	if got := strings.Count(c, "ahoy_soa_Particle_destroy(&p);"); got != 1 {
		t.Errorf("function-end autofree count = %d, want 1", got)
	}
	if got := strings.Count(c, "ahoy_soa_Particle_destroy(&q);"); got != 1 {
		t.Errorf("loop-scope autofree count = %d, want 1", got)
	}
	if got := strings.Count(c, "ahoy_soa_Particle_destroy(&(r));"); got != 1 {
		t.Errorf("manual destroy count = %d, want 1", got)
	}
}

func TestSoaRawLiteralLazyColumns(t *testing.T) {
	out := runFeatureProgram(t, "soa_raw", `program soa_raw

struct:soa P:
    x: int
    y: int
$

@ main || do
    p: P = P{}
    n0: p.length()
    print(n0)
    p.clear()
    m0: p.length()
    print(m0)
    p.push(1, 2)
    n1: p.length()
    print(n1)
    print(p.y[0])
$
`)
	want := "0\n0\n1\n2\n"
	if out != want {
		t.Fatalf("raw struct:soa output mismatch\nwant:\n%q\ngot:\n%q", want, out)
	}
}

func TestContractsTwoImplsAddressOf(t *testing.T) {
	out := runFeatureProgram(t, "contracts_two", `program contracts_two

contract C:
    value || int
    ping || void
$

struct A:
    n: int
$

struct B:
    n: int
$

@ (self A) value || int do
    return self.n
$
@ (self B) value || int do
    return self.n * 10
$
@ (self A) ping || void do
    print("A")
$
@ (self B) ping || void do
    print("B")
$

@ main || do
    a: A = A{n: 3}
    b: B = B{n: 4}
    ca: C = C.from(&a)
    cb: C = C.from(b)
    x: ca.value()
    y: cb.value()
    print(x)
    print(y)
    ca.ping()
    cb.ping()
$
`)
	want := "3\n40\nA\nB\n"
	if out != want {
		t.Fatalf("two-backend contract output mismatch\nwant:\n%q\ngot:\n%q", want, out)
	}
}

func lintFeatureProgram(t *testing.T, name, src string) (string, error) {
	t.Helper()
	compiler := testCompilerPath(t)
	path := writeFeatureProgram(t, name, src)
	var out bytes.Buffer
	cmd := exec.Command(compiler, "-lint", "-f", path)
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}

func TestGroupedParameters(t *testing.T) {
	out := runFeatureProgram(t, "grouped_params", `program grouped_params

contract Agree:
    total |(a, b, c):int| int
    paint |(x, y):float, tint:int| void
$

struct Adder:
    bias: int
$

@ (self Adder) total |(a, b, c):int| int do
    return self.bias + a + b + c
$

@ (self Adder) paint |(x, y):float, tint:int| void do
    print(x + y)
    print(tint)
$

@ add3 |(a, b, c):int| int do
    return a + b + c
$

@ blend |(x, y):float, n:int| float do
    return (x + y) * float(n)
$

@ main || do
    s: add3(1, 2, 3)
    print(s)
    b: blend(1.5, 2.5, 3)
    print(b)

    a: Adder = Adder{bias: 10}
    c: Agree = Agree.from(a)
    t: c.total(1, 2, 3)
    print(t)
    c.paint(0.5, 0.25, 7)
$
`)
	want := "6\n12\n16\n0.75\n7\n"
	if out != want {
		t.Fatalf("grouped parameter output mismatch\nwant:\n%q\ngot:\n%q", want, out)
	}
}

func TestGroupedParametersRejectInsideType(t *testing.T) {
	out, err := lintFeatureProgram(t, "grouped_params_inside_type", `program grouped_params_inside_type

@ draw |(p0, p1:float), tint:int| void do
    print(p0)
$

@ main || do
    draw(0.0, 0.0, 1)
$
`)
	if err == nil {
		t.Fatalf("expected lint failure for inside-type group; output:\n%s", out)
	}
	if !strings.Contains(out, "must follow the closing ')'") {
		t.Fatalf("expected inside-type diagnostic, got:\n%s", out)
	}
}

func TestGroupedParametersRequireType(t *testing.T) {
	out, err := lintFeatureProgram(t, "grouped_params_no_type", `program grouped_params_no_type

@ add |(a, b)| int do
    return a + b
$

@ main || do
    x: add(1, 2)
    print(x)
$
`)
	if err == nil {
		t.Fatalf("expected lint failure for untyped parameter group; output:\n%s", out)
	}
	if !strings.Contains(out, "Grouped parameters need a type") {
		t.Fatalf("expected grouped-parameter type diagnostic, got:\n%s", out)
	}
}

func TestSoaPushArityDiagnostic(t *testing.T) {
	out, err := lintFeatureProgram(t, "soa_arity", `program soa_arity

struct:soa P:
    x: int
    y: int
$

@ main || do
    p: P = P.new()
    p.push(1)
$
`)
	if err == nil {
		t.Fatalf("expected lint failure for wrong struct:soa push arity; output:\n%s", out)
	}
	if !strings.Contains(out, "push expects 2 value(s), got 1") {
		t.Fatalf("expected arity diagnostic, got:\n%s", out)
	}
}

func TestContractCallArityDiagnostic(t *testing.T) {
	out, err := lintFeatureProgram(t, "contract_arity", `program contract_arity

contract Greeter:
    greet |name:string| string
$

struct English:
    prefix: string
$

@ (self English) greet |name:string| string do
    return self.prefix + name
$

@ main || do
    e: English = English{prefix: "hi "}
    g: Greeter = Greeter.from(e)
    s: g.greet()
    print(s)
$
`)
	if err == nil {
		t.Fatalf("expected lint failure for contract call arity; output:\n%s", out)
	}
	if !strings.Contains(out, "expects 1 argument(s), got 0") {
		t.Fatalf("expected call arity diagnostic, got:\n%s", out)
	}
}

func TestContractSignatureMismatchDiagnostic(t *testing.T) {
	out, err := lintFeatureProgram(t, "contract_mismatch", `program contract_mismatch

contract C:
    f |x:string| int
$

struct S:
    n: int
$

@ (self S) f |x:int| int do
    return self.n
$

@ main || do
    s: S = S{n: 1}
    c: C = C.from(s)
    print(s.n)
$
`)
	if err == nil {
		t.Fatalf("expected lint failure for contract signature mismatch; output:\n%s", out)
	}
	if !strings.Contains(out, "contract 'C' requires string") {
		t.Fatalf("expected signature diagnostic, got:\n%s", out)
	}
}

func TestContractFromObjectLiteral(t *testing.T) {
	out := runFeatureProgram(t, "contract_literal", `program contract_literal

contract Greeter:
    greet |name:string| string
$

struct English:
    prefix: string
$

@ (self English) greet |name:string| string do
    return self.prefix + name
$

@ main || do
    g: Greeter = Greeter.from(English{prefix: "hi "})
    s: g.greet("bob")
    print(s)
$
`)
	if out != "hi bob\n" {
		t.Fatalf("contract object-literal output = %q", out)
	}
}

func TestContractsAcrossProgramFiles(t *testing.T) {
	compiler := testCompilerPath(t)
	dir := t.TempDir()
	files := map[string]string{
		"model.ahoy": `program crossfile
struct S:
    n: int
$
`,
		"contract.ahoy": `program crossfile
contract C:
    value || int
$
`,
		"methods.ahoy": `program crossfile
@ (self S) value || int do
    return self.n
$
`,
		"main.ahoy": `program crossfile
@ main || do
    s: S = S{n: 9}
    c: C = C.from(s)
    v: c.value()
    print(v)
$
`,
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	out, err := compileAndRun(t, filepath.Join(dir, "main.ahoy"), compiler)
	if err != nil {
		t.Fatalf("cross-file contract: %v", err)
	}
	if out != "9\n" {
		t.Fatalf("cross-file contract output = %q, want %q", out, "9\n")
	}
}

func TestContractMissingMethodIsDiagnostic(t *testing.T) {
	compiler := testCompilerPath(t)
	path := writeFeatureProgram(t, "contract_missing", `program contract_missing

contract Greeter:
    greet |name:string| string
    number || int
$

struct English:
    prefix: string
$

@ (self English) greet |name:string| string do
    return self.prefix + name
$

@ main || do
    e: English = English{prefix: "hi "}
    g: Greeter = Greeter.from(e)
    print(e.prefix)
$
`)
	var out bytes.Buffer
	cmd := exec.Command(compiler, "-lint", "-f", path)
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err == nil {
		t.Fatalf("expected lint failure for missing contract method; output:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "missing receiver method 'number'") {
		t.Fatalf("expected missing-method diagnostic, got:\n%s", out.String())
	}
}

func TestContractPointerReceiverMutates(t *testing.T) {
	out := runFeatureProgram(t, "contract_pointer_receiver", `program contract_pointer_receiver

struct Counter:
    n: int
$

@ (c Counter*) inc || void do
    c.n = c.n + 1
$

@ (c Counter*) value || int do
    return c.n
$

contract Countable:
    inc || void
    value || int
$

@ main || do
    c: Counter = Counter{n: 10}
    c.inc()
    print(c.n)
    k: Countable = Countable.from(c)
    k.inc()
    v: k.value()
    print(v)
    print(c.n)
$
`)
	if out != "11\n12\n12\n" {
		t.Fatalf("pointer receiver output = %q", out)
	}
}

func TestContractDefaultMethodAndOverride(t *testing.T) {
	out := runFeatureProgram(t, "contract_defaults", `program contract_defaults

contract Greeter:
    greet |name:string| string
    note || string:
        return "default"
    $
    loud || string:
        return self.note() + "!"
    $
$

struct Plain:
    unused: int
$

struct Custom:
    unused: int
$

@ (self Plain) greet |name:string| string do
    return name
$

@ (self Custom) greet |name:string| string do
    return name
$

@ (self Custom) note || string do
    return "custom"
$

@ main || do
    p: Greeter = Greeter.from(Plain{unused: 0})
    a: p.note()
    b: p.loud()
    print(a)
    print(b)
    c: Greeter = Greeter.from(Custom{unused: 0})
    d: c.note()
    e: c.loud()
    print(d)
    print(e)
$
`)
	if out != "default\ndefault!\ncustom\ncustom!\n" {
		t.Fatalf("default method output = %q", out)
	}
}

func TestContractTableNestedInStructAndSum(t *testing.T) {
	out := runFeatureProgram(t, "contract_nested_table", `program contract_nested_table

contract Greeter:
    greet |name:string| string
$

struct English:
    prefix: string
$

struct Holder:
    g: Greeter
$

sum MaybeGreeter:
    SOME|g:Greeter|
    NONE
$

@ (e English) greet |name:string| string do
    return e.prefix + name
$

@ main || do
    e: English = English{prefix: "hi "}
    g: Greeter = Greeter.from(e)
    h: Holder = Holder{g: g}
    a: h.g.greet("bob")
    print(a)
    m: MaybeGreeter = MaybeGreeter.SOME(g)
    b: m.g.greet("ann")
    print(b)
$
`)
	if out != "hi bob\nhi ann\n" {
		t.Fatalf("nested contract table output = %q", out)
	}
}

func TestContractTableIsVTablePlusEnv(t *testing.T) {
	compiler := testCompilerPath(t)
	path := writeFeatureProgram(t, "contract_vtable", `program contract_vtable

contract Greeter:
    greet |name:string| string
$

struct English:
    prefix: string
$

@ (e English) greet |name:string| string do
    return e.prefix + name
$

@ main || do
    e: English = English{prefix: "hi "}
    g: Greeter = Greeter.from(e)
    s: g.greet("bob")
    print(s)
$
`)
	if _, err := compileAndRun(t, path, compiler); err != nil {
		t.Fatalf("contract vtable program: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join("output", "main.h"))
	if err != nil {
		t.Fatalf("read generated header: %v", err)
	}
	h := string(raw)
	for _, needle := range []string{
		"typedef struct GreeterVTable {",
		"const GreeterVTable* vt;",
		"void* env;",
	} {
		if !strings.Contains(h, needle) {
			t.Fatalf("contract table is not {vtable, env}; missing %q:\n%s", needle, h)
		}
	}
}

func TestSumAggregatePayloadAndDestroy(t *testing.T) {
	out := runFeatureProgram(t, "sum_aggregate_destroy", `program sum_aggregate_destroy

struct S:
    x: int
$

sum Msg:
    TEXT|text:string|
    DATA|data:array[int], count:int|
    STRUCT|s:S|
    QUIT
$

@ main || do
    a: Msg = Msg.STRUCT(S{x: 7})
    switch a.kind:
        on .TEXT: print("text")
        on .DATA: print("data")
        on .STRUCT:
            x: a.s.x
            print(x)
        on .QUIT: print("quit")
    $
    b: Msg = Msg.DATA([1, 2, 3], 3)
    b.destroy()
    print(b.kind)
$
`)
	if out != "7\n1\n" {
		t.Fatalf("sum aggregate/destroy output = %q", out)
	}
}

func TestSumNarrowingRejectsInactivePayload(t *testing.T) {
	out, err := lintFeatureProgram(t, "sum_narrowing", `program sum_narrowing

sum Msg:
    TEXT|text:string|
    DATA|data:array[int]|
$

@ describe |m:Msg| string do
    switch m.kind:
        on .TEXT: return m.text
        on .DATA: return m.text
    $
    return "?"
$

@ main || do
    m: Msg = Msg.TEXT("x")
    s: describe(m)
    print(s)
$
`)
	if err == nil {
		t.Fatalf("inactive payload read was accepted:\n%s", out)
	}
	if !strings.Contains(out, "is not part of variant 'DATA'") {
		t.Fatalf("missing narrowing diagnostic:\n%s", out)
	}
}

func TestSumExhaustivenessIsErrorEvenWithDefault(t *testing.T) {
	out, err := lintFeatureProgram(t, "sum_exhaustive_error", `program sum_exhaustive_error

sum Msg:
    TEXT|text:string|
    DATA|data:array[int]|
    QUIT
$

@ describe |m:Msg| string do
    switch m.kind:
        on .TEXT: return m.text
        _: return "other"
    $
    return "?"
$

@ main || do
    m: Msg = Msg.QUIT()
    s: describe(m)
    print(s)
$
`)
	if err == nil {
		t.Fatalf("incomplete sum switch was accepted:\n%s", out)
	}
	if !strings.Contains(out, "switch over sum 'Msg' is not exhaustive") {
		t.Fatalf("missing sum exhaustiveness error:\n%s", out)
	}
}

func TestExhaustiveSwitchExpressionWithoutDefault(t *testing.T) {
	out := runFeatureProgram(t, "exhaustive_switch_expr", `program exhaustive_switch_expr

sum Msg:
    TEXT|text:string|
    DATA|data:array[int]|
    QUIT
$

@ describe |m:Msg| string do
    s: string = switch m.kind:
        on .TEXT: m.text
        on .DATA: "data"
        on .QUIT: "quit"
    $
    return s
$

@ main || do
    m: Msg = Msg.TEXT("hello")
    s: describe(m)
    print(s)
$
`)
	if out != "hello\n" {
		t.Fatalf("exhaustive switch expression output = %q", out)
	}
}

func TestContractTableReturnEscapeRejected(t *testing.T) {
	out, err := lintFeatureProgram(t, "contract_escape", `program contract_escape

contract Greeter:
    greet |name:string| string
$

struct English:
    prefix: string
$

@ (e English) greet |name:string| string do
    return e.prefix + name
$

@ make || Greeter do
    e: English = English{prefix: "hi "}
    return Greeter.from(e)
$

@ main || do
    g: Greeter = make()
    s: g.greet("bob")
    print(s)
$
`)
	if err == nil {
		t.Fatalf("escaping contract table was accepted:\n%s", out)
	}
	if !strings.Contains(out, "would outlive its receiver") {
		t.Fatalf("missing escape diagnostic:\n%s", out)
	}
}

func TestSumPayloadBindings(t *testing.T) {
	out := runFeatureProgram(t, "sum_bindings", `program sum_bindings

sum Msg:
    TEXT|text:string|
    DATA|data:array[int], count:int|
    QUIT
$

@ main || do
    m: Msg = Msg.DATA([10, 20, 30], 3)
    switch m.kind:
        on .TEXT(text):
            print(text)
        on .DATA(data, count):
            print(count)
            print(data[0])
        on .QUIT:
            print("quit")
    $
    n: Msg = Msg.TEXT("  hi  ")
    switch n.kind:
        on .TEXT(text):
            s: text.strip()
            print(s)
        on .DATA(data, count):
            print(count)
        on .QUIT:
            print("quit")
    $
$
`)
	if out != "3\n10\nhi\n" {
		t.Fatalf("sum binding output = %q", out)
	}
}

func TestSumBindingArityDiagnostic(t *testing.T) {
	out, err := lintFeatureProgram(t, "sum_binding_arity", `program sum_binding_arity

sum Msg:
    DATA|data:array[int], count:int|
    QUIT
$

@ main || do
    m: Msg = Msg.DATA([1], 1)
    switch m.kind:
        on .DATA(data):
            print(data[0])
        on .QUIT:
            print("quit")
    $
$
`)
	if err == nil {
		t.Fatalf("wrong binding arity was accepted:\n%s", out)
	}
	if !strings.Contains(out, "2 payload field(s), but 1 binding(s)") {
		t.Fatalf("missing binding arity diagnostic:\n%s", out)
	}
}

func TestStructDestroyFreesContainers(t *testing.T) {
	out := runFeatureProgram(t, "struct_destroy", `program struct_destroy

struct Inner:
    nums: array[int]
$

struct Outer:
    label: string
    inner: Inner
    xs: array[int]
    names: dict
$

@ main || do
    o: Outer = Outer{label: "top", inner: Inner{nums: [1, 2]}, xs: [3, 4], names: {"a": "b"}}
    o.destroy()
    print(o.label)
    print(o.xs is null)
    print(o.inner.nums is null)
$
`)
	if out != "top\n1\n1\n" {
		t.Fatalf("struct destroy output = %q", out)
	}
}

func TestContractComposition(t *testing.T) {
	out := runFeatureProgram(t, "contract_compose", `program contract_compose

MAX_WIDTH:: int = 1920

contract Draw:
    draw_rect |x:float| void
$

contract Window:
    open || void
    close || void
$

contract Renderer:
    Draw, Window
    clear || void
$

struct Backend:
    unused: int
$

@ (self Backend) draw_rect |x:float| void do
    print(x)
$

@ (self Backend) open || void do
    print("open")
$

@ (self Backend) close || void do
    print("close")
$

@ (self Backend) clear || void do
    print("clear")
$

@ main || do
    w: int = MAX_WIDTH
    print(w)
    r: Renderer = Renderer.from(Backend{unused: 0})
    r.open()
    r.draw_rect(1.5)
    r.clear()
    r.close()
$
`)
	want := "1920\nopen\n1.5\nclear\nclose\n"
	if out != want {
		t.Fatalf("composition output = %q, want %q", out, want)
	}
}

func TestContractTypeAliasAndMultiReturn(t *testing.T) {
	out := runFeatureProgram(t, "contract_alias_multi", `program contract_alias_multi

contract Store:
    type Item = string
    get || Item
    pair |x:int| int, Item
$

struct MemoryStore:
    v: string
$

@ (self MemoryStore*) get || string do
    return self.v
$

@ (self MemoryStore*) pair |x:int| int, string do
    return x, self.v
$

@ main || do
    s: MemoryStore = MemoryStore{v: "value"}
    st: Store = Store.from(s)
    v: st.get()
    print(v)
    a, b := st.pair(7)
    print(a)
    print(b)
$
`)
	if out != "value\n7\nvalue\n" {
		t.Fatalf("alias/multi-return output = %q", out)
	}
}
