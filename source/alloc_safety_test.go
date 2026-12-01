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
