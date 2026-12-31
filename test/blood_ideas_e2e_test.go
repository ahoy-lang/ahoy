package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runCompilerForTest(t *testing.T, compiler string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(compiler, args...)
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("running %s %v: %v", compiler, args, err)
		}
	}
	return string(out), code
}

func writeAhoyFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAssertTrapAndDbgDiagnosticsE2E(t *testing.T) {
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()

	assertFile := writeAhoyFile(t, dir, "assert_probe.ahoy", `@ main || do
    x: int = 5
    assert x is 6
$
`)
	out, code := runCompilerForTest(t, compiler, "-f", assertFile, "-r")
	if code == 0 {
		t.Fatalf("assert failure should exit non-zero:\n%s", out)
	}
	for _, want := range []string{
		"assertion failed at assert_probe.ahoy:3 in main: x is 6",
		"left: 5",
		"right: 6",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("assert output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "SIGABRT") {
		t.Errorf("assert should not abort through C assert:\n%s", out)
	}

	arithFile := writeAhoyFile(t, dir, "arith_probe.ahoy", `@ main || do
    x: int = 2147483647
    y: int = x + 1
    print(y)
$
`)
	out, code = runCompilerForTest(t, compiler, "-f", arithFile, "-r", "-checked-arith")
	if code == 0 {
		t.Fatalf("checked overflow should exit non-zero:\n%s", out)
	}
	for _, want := range []string{
		"RUNTIME ERROR: integer addition overflow or division by zero at arith_probe.ahoy:3",
		"left 2147483647",
		"right 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("checked-arith output missing %q:\n%s", want, out)
		}
	}

	dbgFile := writeAhoyFile(t, dir, "dbg_probe.ahoy", `@ main || do
    x: int = 5
    y: int = dbg(x + 1)
    print(y)
$
`)
	out, code = runCompilerForTest(t, compiler, "-f", dbgFile, "-r")
	if code != 0 {
		t.Fatalf("dbg program failed (%d):\n%s", code, out)
	}
	if !strings.Contains(out, "dbg_probe.ahoy:3: x + 1 = 6") {
		t.Errorf("dbg log missing from output:\n%s", out)
	}
	if !strings.Contains(out, "\n6\n") {
		t.Errorf("dbg should return the value so print still prints 6:\n%s", out)
	}
}

func TestTestRunnerSeedsSkipTagsE2E(t *testing.T) {
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeAhoyFile(t, dir, "seeded_test.ahoy", `program seeded_test
? seeds: 4
@ main || do
  s: test_seed()
  print("seed=", s)
  assert s < 2
$
`)
	writeAhoyFile(t, dir, "skip_test.ahoy", `program skip_test
? skip: not ready
? expect: nope
@ main || do
  print("should not run")
$
`)
	writeAhoyFile(t, dir, "tagged_test.ahoy", `program tagged_test
? tag: slow
? expect: tagged ok
@ main || do
  print("tagged ok")
$
`)
	writeAhoyFile(t, dir, "plain_test.ahoy", `program plain_test
@ main || do
  print("I do nothing")
$
`)
	writeAhoyFile(t, dir, "ovf_test.ahoy", `program ovf_test
? expect: -2147483648
@ main || do
  x: int = 2147483647
  y: int = x + 1
  print(y)
$
`)
	writeAhoyFile(t, dir, "testflag_test.ahoy", `program testflag_test
? expect: TEST ON
@ main || do
  #if TEST then
    print("TEST ON")
  else
    print("TEST OFF")
  $
$
`)

	out, code := runCompilerForTest(t, compiler, "test", dir, "-run", "seeded")
	if code != 1 {
		t.Fatalf("seeded failure should exit 1, got %d:\n%s", code, out)
	}
	for _, want := range []string{"FAIL seeded_test.ahoy", "seed 2/4", "assertion failed at seeded_test.ahoy:6"} {
		if !strings.Contains(out, want) {
			t.Errorf("seeded failure output missing %q:\n%s", want, out)
		}
	}

	out, code = runCompilerForTest(t, compiler, "test", dir, "-run", "seeded", "-seed", "1")
	if code != 0 || !strings.Contains(out, "1 passed, 0 failed") {
		t.Errorf("-seed 1 should pass:\n%s", out)
	}
	out, code = runCompilerForTest(t, compiler, "test", dir, "-run", "seeded", "-seeds", "1")
	if code != 0 {
		t.Errorf("-seeds 1 should override the directive and pass:\n%s", out)
	}

	out, code = runCompilerForTest(t, compiler, "test", dir, "-run", "tagged", "-tag", "slow")
	if code != 0 {
		t.Errorf("-tag slow should select tagged_test:\n%s", out)
	}
	out, code = runCompilerForTest(t, compiler, "test", dir, "-run", "tagged", "-skip-tag", "slow")
	if code != 2 || !strings.Contains(out, "no test files matched") {
		t.Errorf("-skip-tag should leave nothing and exit 2, got %d:\n%s", code, out)
	}

	out, code = runCompilerForTest(t, compiler, "test", dir, "-run", "skip")
	if code != 0 {
		t.Errorf("all-skipped run should exit 0, got %d:\n%s", code, out)
	}
	for _, want := range []string{"SKIP skip_test.ahoy", "not ready", "0 passed, 0 failed, 1 skipped"} {
		if !strings.Contains(out, want) {
			t.Errorf("skip output missing %q:\n%s", want, out)
		}
	}

	out, code = runCompilerForTest(t, compiler, "test", dir, "-run", "skip", "-json")
	if code != 0 {
		t.Errorf("json skip run failed:\n%s", out)
	}
	var report struct {
		Skipped int `json:"skipped"`
		Total   int `json:"total"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("test -json output is not JSON: %v\n%s", err, out)
	}
	if report.Skipped != 1 || report.Total != 1 {
		t.Errorf("json summary = %+v, want skipped 1 total 1", report)
	}

	out, code = runCompilerForTest(t, compiler, "test", dir, "-run", "plain")
	if code != 0 {
		t.Errorf("plain run should pass:\n%s", out)
	}
	if !strings.Contains(out, "warning:") || !strings.Contains(out, "no `? expect:` directive") {
		t.Errorf("assertless warning missing:\n%s", out)
	}

	out, code = runCompilerForTest(t, compiler, "test", dir, "-run", "ovf")
	if code != 1 || !strings.Contains(out, "RUNTIME ERROR: integer addition overflow or division by zero at ovf_test.ahoy") {
		t.Errorf("tests should compile with -checked-arith, got %d:\n%s", code, out)
	}

	// The test file expects "TEST ON" from `#if TEST then`, so a pass means
	// the test runner defined TEST for the compile.
	out, code = runCompilerForTest(t, compiler, "test", dir, "-run", "testflag")
	if code != 0 {
		t.Errorf("ahoy test should define TEST for #if, got %d:\n%s", code, out)
	}

	out, code = runCompilerForTest(t, compiler, "test", dir, "-run", "does_not_exist")
	if code != 2 || !strings.Contains(out, "no test files matched") {
		t.Errorf("a filter matching nothing should exit 2, got %d:\n%s", code, out)
	}
}

// The typed-IR backend is an alternate code generator; the diagnostics and
// builtins added for the top review ideas must behave the same there.
func TestTypedIRBackendParityE2E(t *testing.T) {
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()

	assertFile := writeAhoyFile(t, dir, "assert_probe.ahoy", `@ main || do
    x: int = 5
    assert x is 6
$
`)
	out, code := runCompilerForTest(t, compiler, "-f", assertFile, "-r", "-typed-ir")
	if code == 0 {
		t.Fatalf("typed-IR assert failure should exit non-zero:\n%s", out)
	}
	for _, want := range []string{
		"assertion failed at assert_probe.ahoy:3 in main: x is 6",
		"left: 5",
		"right: 6",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("typed-IR assert output missing %q:\n%s", want, out)
		}
	}

	arithFile := writeAhoyFile(t, dir, "arith_probe.ahoy", `@ main || do
    x: int = 2147483647
    y: int = x + 1
    print(y)
$
`)
	out, code = runCompilerForTest(t, compiler, "-f", arithFile, "-r", "-typed-ir", "-checked-arith")
	if code == 0 {
		t.Fatalf("typed-IR checked overflow should exit non-zero:\n%s", out)
	}
	for _, want := range []string{
		"RUNTIME ERROR: integer addition overflow or division by zero at arith_probe.ahoy:3",
		"left 2147483647",
		"right 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("typed-IR checked-arith output missing %q:\n%s", want, out)
		}
	}

	dbgFile := writeAhoyFile(t, dir, "dbg_probe.ahoy", `@ main || do
    x: int = 5
    y: int = dbg(x + 1)
    print(y)
$
`)
	out, code = runCompilerForTest(t, compiler, "-f", dbgFile, "-r", "-typed-ir")
	if code != 0 {
		t.Fatalf("typed-IR dbg program failed (%d):\n%s", code, out)
	}
	if !strings.Contains(out, "dbg_probe.ahoy:3: x + 1 = 6") || !strings.Contains(out, "\n6\n") {
		t.Errorf("typed-IR dbg output missing log or value:\n%s", out)
	}
	out, code = runCompilerForTest(t, compiler, "-f", dbgFile, "-r", "-typed-ir", "-release")
	if code != 0 {
		t.Errorf("typed-IR release dbg program failed (%d):\n%s", code, out)
	} else if strings.Contains(out, "x + 1 =") {
		t.Errorf("dbg must be silent in typed-IR release builds:\n%s", out)
	}

	seedFile := writeAhoyFile(t, dir, "seed_probe.ahoy", `@ main || do
    print(test_seed())
$
`)
	t.Setenv("AHOY_TEST_SEED", "7")
	out, code = runCompilerForTest(t, compiler, "-f", seedFile, "-r", "-typed-ir")
	if code != 0 || !strings.Contains(out, "\n7\n") {
		t.Errorf("typed-IR test_seed failed (%d):\n%s", code, out)
	}
}

func TestGuideCommandE2E(t *testing.T) {
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	out, code := runCompilerForTest(t, compiler, "guide")
	if code != 0 {
		t.Fatalf("ahoy guide failed (%d):\n%s", code, out)
	}
	llms, err := os.ReadFile(filepath.Join("..", "..", "llms.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if out != string(llms) {
		t.Errorf("ahoy guide does not print llms.txt (embedded copy stale?)\nlen(out)=%d len(llms)=%d", len(out), len(llms))
	}

	out, code = runCompilerForTest(t, compiler, "guide", "--list")
	if code != 0 || !strings.Contains(out, "quickstart") || !strings.Contains(out, "errors") {
		t.Errorf("ahoy guide --list missing topics (%d):\n%s", code, out)
	}
	out, code = runCompilerForTest(t, compiler, "guide", "errors")
	if code != 0 {
		t.Fatalf("ahoy guide errors failed (%d):\n%s", code, out)
	}
	errDoc, err := os.ReadFile(filepath.Join("..", "docs", "ERROR_HANDLING.md"))
	if err != nil {
		t.Fatal(err)
	}
	if out != string(errDoc) {
		t.Errorf("ahoy guide errors does not match docs/ERROR_HANDLING.md")
	}

	out, code = runCompilerForTest(t, compiler, "guide", "definitely-not-a-topic")
	if code != 2 || !strings.Contains(out, "unknown topic") {
		t.Errorf("unknown topic should exit 2 with a message, got %d:\n%s", code, out)
	}
}
