package typedir

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	ahoy "ahoy"
)

// compileStrictC compiles generated typed-IR C with the same strict flags the
// typed-IR test suite uses (ISO C11, all warnings as errors) and returns the
// executable path.
func compileStrictC(t *testing.T, c string) string {
	t.Helper()
	gcc, err := exec.LookPath("gcc")
	if err != nil {
		t.Skip("gcc not available")
	}
	dir := t.TempDir()
	cPath := filepath.Join(dir, "main.c")
	exePath := filepath.Join(dir, "main")
	if err := os.WriteFile(cPath, []byte(c), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gcc, "-std=c11", "-pedantic-errors", "-Wall", "-Wextra", "-Werror", cPath, "-lm", "-o", exePath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("strict C11 compile failed: %v\n%s\n--- C ---\n%s", err, out, c)
	}
	return exePath
}

func runStrictC(t *testing.T, c string, env ...string) (string, error) {
	t.Helper()
	exe := compileStrictC(t, c)
	cmd := exec.Command(exe)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func lowerOptimizedForTest(t *testing.T, src string) (*Program, string) {
	t.Helper()
	ast := ahoy.Parse(ahoy.Tokenize(src))
	program, err := Build(ast, "test.ahoy")
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	return program, c
}

func withRuntimeOptions(t *testing.T, opts RuntimeOptions) {
	t.Helper()
	saved := CurrentRuntimeOptions()
	SetRuntimeOptions(opts)
	t.Cleanup(func() { SetRuntimeOptions(saved) })
}

func TestTypedIRAssertReportsSourceAndOperands(t *testing.T) {
	src := `program p
@ main || do
    x: int = 5
    assert x is 6
$
`
	withRuntimeOptions(t, RuntimeOptions{Dbg: true})
	_, c := lowerOptimizedForTest(t, src)
	if strings.Contains(c, "assert(") || strings.Contains(c, "assert.h") {
		t.Fatalf("assert must not use the C assert macro:\n%s", c)
	}
	out, err := runStrictC(t, c)
	if err == nil {
		t.Fatalf("expected assertion failure:\n%s", out)
	}
	for _, want := range []string{
		"RUNTIME ERROR: assertion failed at test.ahoy:4 in main: x is 6",
		"left: 5",
		"right: 6",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("assert output missing %q:\n%s", want, out)
		}
	}

	// A runtime value (not optimizer-foldable) gets the same treatment.
	runtimeSrc := `program p
@ main || do
    x: int = test_seed()
    assert x is 6
$
`
	_, c = lowerOptimizedForTest(t, runtimeSrc)
	out, err = runStrictC(t, c, "AHOY_TEST_SEED=5")
	if err == nil {
		t.Fatalf("expected assertion failure:\n%s", out)
	}
	for _, want := range []string{"left: 5", "right: 6"} {
		if !strings.Contains(out, want) {
			t.Errorf("runtime assert output missing %q:\n%s", want, out)
		}
	}
}

func TestTypedIRAssertStringAndTextForms(t *testing.T) {
	src := `program p
@ main || do
    s: string = "hello"
    assert s is "world"
$
`
	withRuntimeOptions(t, RuntimeOptions{Dbg: true})
	_, c := lowerOptimizedForTest(t, src)
	out, err := runStrictC(t, c)
	if err == nil {
		t.Fatalf("expected assertion failure:\n%s", out)
	}
	for _, want := range []string{`s is "world"`, "left: hello", "right: world"} {
		if !strings.Contains(out, want) {
			t.Errorf("string assert output missing %q:\n%s", want, out)
		}
	}

	textOnly := `program p
@ main || do
    x: int = 5
    assert x > 0 and x < 3
$
`
	_, c = lowerOptimizedForTest(t, textOnly)
	out, err = runStrictC(t, c)
	if err == nil {
		t.Fatalf("expected assertion failure:\n%s", out)
	}
	if !strings.Contains(out, "assertion failed at test.ahoy:4 in main: x > 0 and x < 3") {
		t.Errorf("text-only assert message missing:\n%s", out)
	}
	if strings.Contains(out, "left:") {
		t.Errorf("non-comparison assert should not print operands:\n%s", out)
	}
}

func TestTypedIRDbgReturnsValueAndLogsToStderr(t *testing.T) {
	src := `program p
@ main || do
    x: int = 5
    y: int = dbg(x + 1)
    dbg(x)
    print(y)
$
`
	withRuntimeOptions(t, RuntimeOptions{Dbg: true})
	_, c := lowerOptimizedForTest(t, src)
	out, err := runStrictC(t, c)
	if err != nil {
		t.Fatalf("dbg program failed: %v\n%s", err, out)
	}
	for _, want := range []string{
		"test.ahoy:4: x + 1 = 6",
		"test.ahoy:5: x = 5",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("dbg output missing %q:\n%s", want, out)
		}
	}
	if !strings.HasSuffix(strings.TrimSpace(out), "6") {
		t.Errorf("dbg should return the value so print(y) still prints 6:\n%s", out)
	}

	// Release: dbg is silent and only evaluates its argument.
	withRuntimeOptions(t, RuntimeOptions{Dbg: false})
	_, c = lowerOptimizedForTest(t, src)
	out, err = runStrictC(t, c)
	if err != nil {
		t.Fatalf("release dbg program failed: %v\n%s", err, out)
	}
	if strings.Contains(out, " = ") {
		t.Errorf("dbg must be silent when Dbg is off:\n%s", out)
	}
	if strings.TrimSpace(out) != "6" {
		t.Errorf("release dbg output = %q, want 6", out)
	}
}

func TestTypedIRTestSeedBuiltin(t *testing.T) {
	src := `program p
@ main || do
    print(test_seed())
$
`
	withRuntimeOptions(t, RuntimeOptions{Dbg: true})
	_, c := lowerOptimizedForTest(t, src)
	out, err := runStrictC(t, c, "AHOY_TEST_SEED=9")
	if err != nil {
		t.Fatalf("test_seed program failed: %v\n%s", err, out)
	}
	if strings.TrimSpace(out) != "9" {
		t.Errorf("test_seed() = %q, want 9", strings.TrimSpace(out))
	}
	out, err = runStrictC(t, c, "AHOY_TEST_SEED=")
	if err != nil {
		t.Fatalf("test_seed program failed: %v\n%s", err, out)
	}
	if strings.TrimSpace(out) != "0" {
		t.Errorf("test_seed() with empty env = %q, want 0", strings.TrimSpace(out))
	}
}

func TestTypedIRCheckedArithmeticTrapsAndPasses(t *testing.T) {
	overflowSrc := `program p
@ main || do
    x: int = 2147483647
    y: int = x + 1
    print(y)
$
`
	withRuntimeOptions(t, RuntimeOptions{Dbg: true, CheckedArith: true})
	_, c := lowerOptimizedForTest(t, overflowSrc)
	if !strings.Contains(c, "ahoy_ti_ched_add_int") {
		t.Fatalf("checked arithmetic helper not emitted:\n%s", c)
	}
	out, err := runStrictC(t, c)
	if err == nil {
		t.Fatalf("checked overflow should fail:\n%s", out)
	}
	for _, want := range []string{
		"RUNTIME ERROR: integer addition overflow or division by zero at test.ahoy:4",
		"left 2147483647",
		"right 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("checked overflow output missing %q:\n%s", want, out)
		}
	}

	// Unsigned 64-bit overflow also traps (exercises the u64 helper body).
	u64Src := `program p
@ main || do
    x: u64 = 18446744073709551615
    y: u64 = x + 1
    print(y)
$
`
	_, c = lowerOptimizedForTest(t, u64Src)
	out, err = runStrictC(t, c)
	if err == nil {
		t.Fatalf("u64 overflow should fail:\n%s", out)
	}
	if !strings.Contains(out, "left 18446744073709551615") || !strings.Contains(out, "right 1") {
		t.Errorf("u64 overflow operands missing:\n%s", out)
	}

	// In-range arithmetic still works under checked mode.
	okSrc := `program p
@ main || do
    x: int = 2
    y: int = x + 3
    print(y)
$
`
	_, c = lowerOptimizedForTest(t, okSrc)
	out, err = runStrictC(t, c)
	if err != nil {
		t.Fatalf("in-range checked arithmetic failed: %v\n%s", err, out)
	}
	if strings.TrimSpace(out) != "5" {
		t.Errorf("checked arithmetic result = %q, want 5", strings.TrimSpace(out))
	}

	// Without the flag the same program wraps like the legacy backend.
	withRuntimeOptions(t, RuntimeOptions{Dbg: true, CheckedArith: false})
	_, c = lowerOptimizedForTest(t, overflowSrc)
	out, err = runStrictC(t, c)
	if err != nil {
		t.Fatalf("unchecked overflow should run: %v\n%s", err, out)
	}
	if strings.TrimSpace(out) != "-2147483648" {
		t.Errorf("unchecked overflow output = %q, want -2147483648", strings.TrimSpace(out))
	}
}
