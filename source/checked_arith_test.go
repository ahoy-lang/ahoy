package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	ahoy "ahoy"
)

// Checked arithmetic corpus matrix (15.6): every supported integer width
// (int + i8/u8/i16/u16/i32/u32/i64/u64) x every operation (+ - * / %)
// exercises a successful in-range case, an overflow/range-failure case and
// zero-divisor cases. The same corpus runs twice:
//   - through `-checked-arith` (binary operators instrumented by type width)
//   - through the explicit checked_* builtins with the flag off
// Both surfaces use the same runtime helpers. A third check verifies the
// default unchecked build does not instrument operators and keeps unsigned
// wraparound.

type checkedMatrixWidth struct {
	name   string
	minStr string
	maxStr string
	// Explicit builtin name suffix: "" for plain int builtin names.
	builtinSuffix string
	signed        bool
}

func checkedMatrixWidthsForTest() []checkedMatrixWidth {
	return []checkedMatrixWidth{
		{name: "int", minStr: "-2147483648", maxStr: "2147483647", signed: true},
		{name: "i8", minStr: "-128", maxStr: "127", builtinSuffix: "_i8", signed: true},
		{name: "u8", minStr: "0", maxStr: "255", builtinSuffix: "_u8"},
		{name: "i16", minStr: "-32768", maxStr: "32767", builtinSuffix: "_i16", signed: true},
		{name: "u16", minStr: "0", maxStr: "65535", builtinSuffix: "_u16"},
		{name: "i32", minStr: "-2147483648", maxStr: "2147483647", builtinSuffix: "_i32", signed: true},
		{name: "u32", minStr: "0", maxStr: "4294967295", builtinSuffix: "_u32"},
		{name: "i64", minStr: "-9223372036854775808", maxStr: "9223372036854775807", builtinSuffix: "_i64", signed: true},
		{name: "u64", minStr: "0", maxStr: "18446744073709551615", builtinSuffix: "_u64"},
	}
}

type checkedMatrixCase struct {
	mode      string
	body      string
	want      string // exact stdout when wantFail is ""
	wantFail  string // substring expected on a nonzero exit
	expectErr bool
}

func checkedMatrixSource(explicit bool) (string, []checkedMatrixCase) {
	opSymbols := map[string]string{"add": "+", "sub": "-", "mul": "*", "div": "/", "mod": "%"}
	opWord := map[string]string{
		"add": "addition", "sub": "subtraction", "mul": "multiplication",
		"div": "division", "mod": "remainder",
	}
	var cases []checkedMatrixCase
	add := func(mode string, typ checkedMatrixWidth, exprA, exprB, op string, want string, failWord string) {
		var expr string
		if explicit {
			expr = "checked_" + op + typ.builtinSuffix + "(a, b)"
		} else {
			expr = "a " + opSymbols[op] + " b"
		}
		body := fmt.Sprintf("  a: %s = %s(%s)\n  b: %s = %s(%s)\n  r: %s = %s\n  print(r)\n",
			typ.name, typ.name, exprA, typ.name, typ.name, exprB, typ.name, expr)
		c := checkedMatrixCase{mode: mode, body: body}
		if failWord == "" {
			c.want = want
		} else {
			c.expectErr = true
			c.wantFail = "RUNTIME ERROR: integer " + failWord + " overflow or division by zero"
		}
		cases = append(cases, c)
	}
	for _, w := range checkedMatrixWidthsForTest() {
		// In-range cases that fit every width.
		add(w.name+"_add_safe", w, "7", "5", "add", "12", "")
		add(w.name+"_sub_safe", w, "7", "5", "sub", "2", "")
		add(w.name+"_mul_safe", w, "6", "7", "mul", "42", "")
		add(w.name+"_div_safe", w, "42", "6", "div", "7", "")
		add(w.name+"_mod_safe", w, "43", "6", "mod", "1", "")
		// Overflow / range failures.
		add(w.name+"_add_overflow", w, w.maxStr, "1", "add", "", opWord["add"])
		if w.signed {
			add(w.name+"_sub_overflow", w, w.minStr, "1", "sub", "", opWord["sub"])
			add(w.name+"_mul_overflow", w, w.maxStr, "2", "mul", "", opWord["mul"])
			add(w.name+"_div_overflow", w, w.minStr, "-1", "div", "", opWord["div"])
			add(w.name+"_mod_overflow", w, w.minStr, "-1", "mod", "", opWord["mod"])
		} else {
			add(w.name+"_sub_overflow", w, "0", "1", "sub", "", opWord["sub"])
			add(w.name+"_mul_overflow", w, w.maxStr, "2", "mul", "", opWord["mul"])
		}
		// Division/remainder by zero on every width.
		add(w.name+"_div_zero", w, "1", "0", "div", "", opWord["div"])
		add(w.name+"_mod_zero", w, "1", "0", "mod", "", opWord["mod"])
	}

	var b strings.Builder
	b.WriteString("program checked_matrix\n\n")
	for i, c := range cases {
		fmt.Fprintf(&b, "@ checked_case_%d || do\n%s$\n\n", i, c.body)
	}
	b.WriteString("@ main || do\n  m: string = argv(1)\n")
	for i, c := range cases {
		fmt.Fprintf(&b, "  if m is %q then checked_case_%d() $\n", c.mode, i)
	}
	b.WriteString("$\n")
	return b.String(), cases
}

func compileGeneratedUnity(t *testing.T, c string) string {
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
	if out, err := exec.Command(cc, "-w", "-pthread", "-o", exe, src, "-lm").CombinedOutput(); err != nil {
		t.Fatalf("C compile failed: %v\n%s", err, out)
	}
	return exe
}

func runMatrixBinary(t *testing.T, exe, mode string) (string, error) {
	t.Helper()
	out, err := exec.Command(exe, mode).CombinedOutput()
	return string(out), err
}

func runCheckedMatrix(t *testing.T, explicit bool) {
	t.Helper()
	src, cases := checkedMatrixSource(explicit)
	old := checkedArithmetic
	checkedArithmetic = !explicit
	t.Cleanup(func() { checkedArithmetic = old })
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "checked_matrix.ahoy")
	header, files := generateC(ast, "checked_matrix.ahoy")
	c := buildUnityC(header, files)
	exe := compileGeneratedUnity(t, c)

	for _, cse := range cases {
		out, err := runMatrixBinary(t, exe, cse.mode)
		if cse.expectErr {
			if err == nil {
				t.Errorf("%s: expected failure, got output %q", cse.mode, out)
				continue
			}
			if !strings.Contains(out, cse.wantFail) {
				t.Errorf("%s: expected %q, got %q", cse.mode, cse.wantFail, out)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: unexpected failure: %v\n%s", cse.mode, err, out)
			continue
		}
		if got := strings.TrimSpace(out); got != cse.want {
			t.Errorf("%s: got %q, want %q", cse.mode, got, cse.want)
		}
	}
}

func TestCheckedArithmeticCorpusMatrix(t *testing.T) {
	if testing.Short() {
		t.Skip("corpus matrix compiles and runs two generated C programs")
	}
	t.Run("flag", func(t *testing.T) { runCheckedMatrix(t, false) })
	t.Run("explicit_builtins", func(t *testing.T) { runCheckedMatrix(t, true) })
}

// Default builds keep unchecked C semantics: no operator instrumentation and
// unsigned arithmetic wraps at the declared width. The explicit builtins
// still trap in the same default build.
func TestCheckedArithmeticDefaultsAndExplicitBuiltins(t *testing.T) {
	withoutArenaMarks(t)
	src := `program default_math
@ main || do
  a: u8 = u8(250)
  b: u8 = u8(10)
  c: u8 = a + b
  print(c)
$
`
	old := checkedArithmetic
	checkedArithmetic = false
	t.Cleanup(func() { checkedArithmetic = old })
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "default_math.ahoy")
	header, files := generateC(ast, "default_math.ahoy")
	out := buildUnityC(header, files)
	if strings.Contains(out, "ahoy_checked_add_u8(_ca") {
		t.Fatal("default build instrumented u8 operator")
	}
	exe := compileGeneratedUnity(t, out)
	got, err := runMatrixBinary(t, exe, "")
	if err != nil {
		t.Fatalf("default wrapping program failed: %v\n%s", err, got)
	}
	if strings.TrimSpace(got) != "4" {
		t.Fatalf("default unsigned wraparound: got %q, want 4", strings.TrimSpace(got))
	}

	// Explicit builtins trap even with -checked-arith off.
	src = `program explicit_math
@ main || do
  a: u8 = u8(250)
  b: u8 = u8(10)
  print(checked_add_u8(a, b))
$
`
	ast = ahoy.ParseWithPath(ahoy.Tokenize(src), "explicit_math.ahoy")
	header, files = generateC(ast, "explicit_math.ahoy")
	out = buildUnityC(header, files)
	exe = compileGeneratedUnity(t, out)
	got, err = runMatrixBinary(t, exe, "")
	if err == nil {
		t.Fatalf("explicit checked_add_u8 should trap, got %q", got)
	}
	if !strings.Contains(got, "RUNTIME ERROR: integer addition overflow or division by zero") {
		t.Fatalf("unexpected explicit trap output: %q", got)
	}
}

// The generated header prototypes and main-TU implementations cover every
// width/op helper name used by both mechanisms.
func TestCheckedArithmeticHelpersEmittedForAllWidths(t *testing.T) {
	withoutArenaMarks(t)
	src := `program helpers

@ main || do
  print("ok")
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "helpers.ahoy")
	header, files := generateC(ast, "helpers.ahoy")
	if strings.Contains(header, "ahoy_arith_fail") == false {
		t.Fatal("checked arithmetic runtime declaration missing from header")
	}
	impl := buildUnityC(header, files)
	for _, w := range checkedWidths {
		for _, op := range checkedOps {
			name := checkedHelperName(w.name, op)
			if !strings.Contains(header, name+"(") {
				t.Errorf("header missing prototype for %s", name)
			}
			if !strings.Contains(impl, name+"(") {
				t.Errorf("implementation missing %s", name)
			}
		}
	}
	for _, op := range checkedOps {
		if !strings.Contains(header, checkedIntHelpers[op]+"(") {
			t.Errorf("header missing legacy int helper %s", checkedIntHelpers[op])
		}
	}
}
