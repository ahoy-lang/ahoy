package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	ahoy "ahoy"
)

func runGeneratedProgram(t *testing.T, src, filename string) (string, error) {
	t.Helper()
	withoutArenaMarks(t)
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), filename)
	header, files := generateC(ast, filename)
	exe := compileGeneratedUnity(t, buildUnityC(header, files))
	out, err := exec.Command(exe).CombinedOutput()
	return string(out), err
}

func TestAssertFailureReportsSourceLocationAndOperands(t *testing.T) {
	src := `@ main || do
    x: int = 5
    assert x is 6
$
`
	out, err := runGeneratedProgram(t, src, "assert_demo.ahoy")
	if err == nil {
		t.Fatalf("expected assertion failure, got success:\n%s", out)
	}
	for _, want := range []string{
		"RUNTIME ERROR: assertion failed at assert_demo.ahoy:3 in main: x is 6",
		"left: 5",
		"right: 6",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("assert output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "SIGABRT") || strings.Contains(out, "Assertion `") {
		t.Errorf("assert should not go through the C assert macro:\n%s", out)
	}

	strSrc := `@ main || do
    s: string = "hello"
    assert s is "world"
$
`
	out, err = runGeneratedProgram(t, strSrc, "assert_str.ahoy")
	if err == nil {
		t.Fatalf("expected string assertion failure:\n%s", out)
	}
	for _, want := range []string{`s is "world"`, "left: hello", "right: world"} {
		if !strings.Contains(out, want) {
			t.Errorf("string assert output missing %q:\n%s", want, out)
		}
	}
}

func TestAssertFailureJSONRecord(t *testing.T) {
	t.Setenv("AHOY_CRASH_JSON", "1")
	src := `@ main || do
    x: int = 5
    assert x is 6
$
`
	out, _ := runGeneratedProgram(t, src, "assert_json.ahoy")
	if !strings.Contains(out, `"event":"assert"`) ||
		!strings.Contains(out, `"file":"assert_json.ahoy"`) ||
		!strings.Contains(out, `"expression":"x is 6"`) {
		t.Fatalf("assert JSON record missing:\n%s", out)
	}
}

func TestCheckedArithReportsLocationAndOperands(t *testing.T) {
	old := checkedArithmetic
	checkedArithmetic = true
	t.Cleanup(func() { checkedArithmetic = old })

	src := `@ main || do
    x: int = 2147483647
    y: int = x + 1
    print(y)
$
`
	out, err := runGeneratedProgram(t, src, "arith_demo.ahoy")
	if err == nil {
		t.Fatalf("expected checked arithmetic failure:\n%s", out)
	}
	for _, want := range []string{
		"RUNTIME ERROR: integer addition overflow or division by zero at arith_demo.ahoy:3",
		"left 2147483647",
		"right 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("checked-arith output missing %q:\n%s", want, out)
		}
	}
}

func TestDbgReturnsValueAndLogsSource(t *testing.T) {
	src := `@ main || do
    x: int = 5
    y: int = dbg(x + 1)
    print(y)
$
`
	out, err := runGeneratedProgram(t, src, "dbg_demo.ahoy")
	if err != nil {
		t.Fatalf("dbg program failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "dbg_demo.ahoy:3: x + 1 = 6") {
		t.Errorf("dbg log missing:\n%s", out)
	}
	if !strings.HasSuffix(strings.TrimSpace(out), "6") {
		t.Errorf("dbg should return the value and keep stdout output last:\n%s", out)
	}
}

func TestDbgSilentInRelease(t *testing.T) {
	old := releaseCodegen
	releaseCodegen = true
	t.Cleanup(func() { releaseCodegen = old })

	src := `@ main || do
    x: int = 5
    y: int = dbg(x + 1)
    print(y)
$
`
	out, err := runGeneratedProgram(t, src, "dbg_release.ahoy")
	if err != nil {
		t.Fatalf("dbg program failed: %v\n%s", err, out)
	}
	if strings.Contains(out, "x + 1 =") {
		t.Errorf("dbg must be silent in release:\n%s", out)
	}
	if strings.TrimSpace(out) != "6" {
		t.Errorf("release dbg output = %q, want 6", out)
	}
}

func TestTestSeedBuiltinReadsEnvironment(t *testing.T) {
	src := `@ main || do
    print(test_seed())
$
`
	t.Setenv("AHOY_TEST_SEED", "7")
	out, err := runGeneratedProgram(t, src, "seed_demo.ahoy")
	if err != nil {
		t.Fatalf("test_seed program failed: %v\n%s", err, out)
	}
	if strings.TrimSpace(out) != "7" {
		t.Errorf("test_seed() = %q, want 7", strings.TrimSpace(out))
	}
	t.Setenv("AHOY_TEST_SEED", "")
	out, err = runGeneratedProgram(t, src, "seed_demo.ahoy")
	if err != nil {
		t.Fatalf("test_seed program failed: %v\n%s", err, out)
	}
	if strings.TrimSpace(out) != "0" {
		t.Errorf("test_seed() with empty env = %q, want 0", strings.TrimSpace(out))
	}
}

func TestParseTestDirectivesSeedsSkipTagAndAssertions(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	spec, err := parseTestDirectives(write("a_test.ahoy", `program a_test
? seeds: 8
? skip: not ready
? tag: slow
? tag: ui
? expect: hello
? expect-exit: 0
? timeout-ms: 500
@ main || do
  print("hello")
$
`))
	if err != nil {
		t.Fatal(err)
	}
	if spec.Seeds != 8 || !spec.HasSeeds || !spec.Skipped || spec.SkipReason != "not ready" {
		t.Fatalf("seeds/skip not parsed: %+v", spec)
	}
	if len(spec.Tags) != 2 || spec.Tags[0] != "slow" || spec.Tags[1] != "ui" {
		t.Fatalf("tags not parsed: %+v", spec.Tags)
	}
	if !spec.HasExpect || !spec.HasExit || spec.ExitCode != 0 || spec.TimeoutMS != 500 {
		t.Fatalf("expect/timeout not parsed: %+v", spec)
	}
	plain, err := parseTestDirectives(write("plain_test.ahoy", "program plain_test\n@ main || do\n  print(\"hi\")\n$\n"))
	if err != nil {
		t.Fatal(err)
	}
	if plain.Seeds != 1 || plain.HasExpect || plain.MayAssert || plain.Skipped {
		t.Fatalf("plain test should have no expectations/assert detection: %+v", plain)
	}

	assertFile, err := parseTestDirectives(write("assert_test.ahoy", "program assert_test\n@ main || do\n  assert true\n$\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !assertFile.MayAssert {
		t.Fatalf("assert keyword not detected")
	}

	importFile, err := parseTestDirectives(write("helper_test.ahoy", "program helper_test\nimport \"helpers.ahoy\"\n@ main || do\n  check_it()\n$\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !importFile.MayAssert {
		t.Fatalf("import should count as a possible assertion mechanism")
	}

	for _, bad := range []string{"? seeds: 0", "? seeds: many", "? timeout-ms: 0"} {
		p := write("bad_test.ahoy", "program bad_test\n"+bad+"\n@ main || do\n  print(1)\n$\n")
		if _, err := parseTestDirectives(p); err == nil {
			t.Errorf("directive %q should be rejected", bad)
		}
	}
}
