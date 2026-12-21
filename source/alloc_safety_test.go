package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	ahoy "ahoy"
)

// runGeneratedCFailure is runGeneratedC for programs expected to exit
// nonzero: it returns combined output without failing the test on exit code.
func runGeneratedCFailure(t *testing.T, c string) string {
	t.Helper()
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("no C compiler available")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "prog.c")
	exe := filepath.Join(dir, "prog")
	if err := os.WriteFile(src, []byte(c), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(cc, "-w", "-o", exe, src, "-lm").CombinedOutput(); err != nil {
		t.Fatalf("C compile failed: %v\n%s", err, out)
	}
	out, _ := exec.Command(exe).CombinedOutput()
	return string(out)
}

// Phase 1: generated C carries checked allocation primitives and uses them
// for sizes derived from Ahoy values, instead of bare malloc/calloc.
func TestCheckedAllocationHelpersEmittedAndUsed(t *testing.T) {
	withoutArenaMarks(t)
	src := `program safe
@ main || do
	a: [1, 2]
	s: string = "x"
	b: buffer[f32] = buffer(4)
	a.push(3)
	s = s + "y"
	print(s)
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "safe.ahoy")
	header, files := generateC(ast, "safe.ahoy")
	c := buildUnityC(header, files)
	for _, want := range []string{
		"void ahoy_alloc_fail(const char* what)",
		"size_t ahoy_checked_mul(size_t a, size_t b)",
		"ahoy_checked_mul(n, elem)",
		"ahoy_checked_malloc(ahoy_checked_add(strlen(src), 1))",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("generated C missing %q", want)
		}
	}
	if strings.Contains(c, "malloc(strlen(src) + 1)") {
		t.Error("unchecked string allocation still present")
	}
	// The generated program must still compile and run.
	if got := runGeneratedC(t, c); !strings.Contains(got, "xy") {
		t.Errorf("unexpected program output %q", got)
	}
}

// Phase 2: a negative size computed at runtime aborts with a clear diagnostic
// rather than wrapping into a huge allocation.
func TestNegativeBufferSizeFailsLoud(t *testing.T) {
	src := `program safe
@ main || do
	n: int = 0 - 1
	b: buffer[int] = buffer_int(n)
	print(1)
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "safe.ahoy")
	header, files := generateC(ast, "safe.ahoy")
	c := buildUnityC(header, files)
	out := runGeneratedCFailure(t, c)
	if !strings.Contains(out, "RUNTIME ERROR: negative buffer size") {
		t.Fatalf("expected negative-size diagnostic, got %q", out)
	}
}

// Phase 4: -checked-arith traps int overflow instead of wrapping silently.
func TestCheckedArithmeticMode(t *testing.T) {
	old := checkedArithmetic
	checkedArithmetic = true
	t.Cleanup(func() { checkedArithmetic = old })

	src := `program safe
@ main || do
	i: int = 2147483647
	i = i + 1
	print(i)
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "safe.ahoy")
	header, files := generateC(ast, "safe.ahoy")
	c := buildUnityC(header, files)
	if !strings.Contains(c, "ahoy_checked_iadd(") {
		t.Fatal("checked arithmetic did not emit a checked add")
	}
	out := runGeneratedCFailure(t, c)
	if !strings.Contains(out, "RUNTIME ERROR: integer addition overflow") {
		t.Fatalf("expected overflow trap, got %q", out)
	}

	// Without the flag the same program keeps C wraparound semantics.
	checkedArithmetic = false
	ast = ahoy.ParseWithPath(ahoy.Tokenize(src), "safe.ahoy")
	header, files = generateC(ast, "safe.ahoy")
	plain := buildUnityC(header, files)
	// The helper definition/prototype is always present; only call sites are
	// gated by the flag.
	if strings.Count(plain, "ahoy_checked_iadd(") >= strings.Count(c, "ahoy_checked_iadd(") {
		t.Fatal("default build emitted checked arithmetic call sites")
	}
}

// Phase 3: constant arithmetic that overflows the target type is rejected at
// compile time; full-width u64 literals remain valid.
func TestConstantOverflowRejected(t *testing.T) {
	src := `program safe
@ main || do
	x: int = 2147483647 * 2
	y: u32 = 4294967295 * 2
	z: int = 2147483648
	b: buffer[f32] = buffer(2147483647 * 2)
	print(x)
$
`
	msgs := diagnosticsFor(src)
	if len(msgs) != 4 {
		t.Fatalf("expected four overflow errors, got %v", msgs)
	}
	want := []string{
		"overflows int", "overflows u32", "overflows int", "buffer size constant expression overflows",
	}
	for i, w := range want {
		if !strings.Contains(msgs[i], w) {
			t.Errorf("diagnostic %d = %q, want substring %q", i, msgs[i], w)
		}
	}
}

// Huge identical-row nested defaults (converted fixed tables like
// float[256][256][2]) collapse to one template row cloned at runtime
// (ahoy_array_filled_clone) instead of megabytes of compound-literal
// C. Cloned rows are independent shells with re-boxed float slots:
// writes to one cell must not leak into sibling rows.
func TestNestedIdenticalDefaultCloned(t *testing.T) {
	withoutArenaMarks(t)
	row := "[f32(0.0), f32(0.0)]"
	mid := "[" + strings.Repeat(row+", ", 15) + row + "]"
	outer := "[" + strings.Repeat(mid+", ", 15) + mid + "]"
	src := "program safe\n\nstruct Buf:\n  z: array[array[array[f32]]] = " + outer + "\n$\n\n@ main || do\n  b: Buf = Buf{}\n  b.z[1][2][0] = f32(3.5)\n  b.z[1][2][1] = f32(4.5)\n  b.z[2][2][0] = f32(9.0)\n  print(b.z[1][2][0])\n  print(b.z[1][2][1])\n  print(b.z[2][2][0])\n  print(b.z[1][3][0])\n  print(b.z[3][2][0])\n$\n"
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "safe.ahoy")
	header, files := generateC(ast, "safe.ahoy")
	c := buildUnityC(header, files)
	if !strings.Contains(c, "ahoy_array_filled_clone") {
		t.Error("generated C missing ahoy_array_filled_clone for nested identical default")
	}
	if len(c) > 300_000 {
		t.Errorf("generated C unexpectedly large for cloned default: %d bytes", len(c))
	}
	got := runGeneratedC(t, c)
	want := "3.500000\n4.500000\n9.000000\n0.000000\n0.000000\n"
	if got != want {
		t.Errorf("cloned default aliasing: got %q want %q", got, want)
	}
}

// Float-expression pushes into array[f32] must box as floats: binary
// type promotion recognized only float/double spellings, so
// (a + b) / f32(2.0) over f32 vars inferred int and stored the raw
// truncated value into float slots (pop_float then dereferenced the
// integer bit pattern — stb_truetype's tessellation stack crashed).
func TestF32ExpressionPushBoxesFloat(t *testing.T) {
	withoutArenaMarks(t)
	src := `program safe
@ main || do
	s: array[f32] = []
	a: f32 = f32(561.0)
	b: f32 = f32(495.0)
	s.push(a)
	s.push(((a + b) / f32(2.0)))
	s.push((a * f32(1.5)))
	print(s.pop())
	print(s.pop())
	print(s.pop())
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "safe.ahoy")
	header, files := generateC(ast, "safe.ahoy")
	c := buildUnityC(header, files)
	got := runGeneratedC(t, c)
	want := "841.500000\n528.000000\n561.000000\n"
	if got != want {
		t.Errorf("f32 push boxing: got %q want %q", got, want)
	}
}

func TestFullWidthUint64LiteralAccepted(t *testing.T) {
	src := `program safe
@ main || do
	u: u64 = 18446744073709551615
	i: i64 = 3000000000
	print(u)
	print(i)
$
`
	if msgs := diagnosticsFor(src); len(msgs) != 0 {
		t.Fatalf("unexpected diagnostics: %v", msgs)
	}
}
