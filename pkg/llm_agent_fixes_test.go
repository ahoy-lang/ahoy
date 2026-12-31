package ahoy

import (
	"strings"
	"testing"
)

func lintErrors(src string) []ParseError {
	tokens, lexErr := TokenizeWithDiagnostics(src)
	_, errs := ParseLintWithPath(tokens, "probe.ahoy")
	all := append(append([]ParseError(nil), lexErr...), errs...)
	var out []ParseError
	for _, e := range all {
		if !e.IsWarning() {
			out = append(out, e)
		}
	}
	return out
}

// Every common foreign spelling must produce exactly one targeted diagnostic
// naming the Ahoy replacement. Cascades were what made LLM repair loops slow.
func TestForeignSyntaxProducesOneTargetedError(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
		code string
	}{
		{"== operator", "@ main || do\n    x: 5\n    if x == 5 then print(\"ok\") $\n$\n", "use 'is'", "AH1001"},
		{"!= operator", "@ main || do\n    x: 5\n    if x != 5 then print(\"ok\") $\n$\n", "use 'is not'", "AH1002"},
		{"&& operator", "@ main || do\n    x: 5\n    if x > 1 && x < 10 then print(\"ok\") $\n$\n", "use 'and'", "AH1003"},
		{"|| operator", "@ main || do\n    x: 5\n    if x > 1 || x < 0 then print(\"ok\") $\n$\n", "use 'or'", ""},
		{"for loop", "@ main || do\n    for i in range(3) do\n        print(i)\n    $\n$\n", "loop i:0 to n", "AH1013"},
		{"while statement", "@ main || do\n    while x < 3 do\n        print(1)\n    $\n$\n", "loop while", "AH1013"},
		{"def function", "def greet(name):\n    print(name)\n\n@ main || do\n    print(1)\n$\n", "@ name |params|", "AH1013"},
		{"else if", "@ main || do\n    x: 1\n    if x is 0 then\n        print(\"zero\")\n    else if x is 1 then\n        print(\"one\")\n    $\n$\n", "elif", "AH1011"},
		{"main without pipes", "@ main do\n    print(1)\n$\n", "@ main || do", "AH1010"},
		{"hash comment", "# a comment\n@ main || do\n    print(1)\n$\n", "comments start with '?'", "AH1005"},
		{"slash comment", "@ main || do\n    // a comment\n    print(1)\n$\n", "comments start with '?'", "AH1004"},
		{"when keyword", "@ main || do\n    when FLAG then\n        print(1)\n    $\n$\n", "#if", "AH1014"},
		{"brace block", "@ main || do\n    if true {\n        print(1)\n    }\n$\n", "then ... $", "AH1012"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := lintErrors(tc.src)
			if len(errs) != 1 {
				t.Fatalf("want exactly 1 error, got %d: %v", len(errs), errs)
			}
			e := errs[0]
			if !strings.Contains(e.Message, tc.want) {
				t.Fatalf("message %q does not contain %q", e.Message, tc.want)
			}
			if tc.code != "" && e.Code != tc.code {
				t.Fatalf("code = %q, want %q (message %q)", e.Code, tc.code, e.Message)
			}
			if e.Line <= 0 || e.Column <= 0 {
				t.Fatalf("diagnostic position invalid: line=%d col=%d", e.Line, e.Column)
			}
		})
	}
}

func TestLintCatchesDeclarationAndMemberTypeErrors(t *testing.T) {
	cases := []struct {
		name string
		src  string
		code string
	}{
		{"annotated declaration", "@ main || do\n    x: int = \"str\"\n    print(x)\n$\n", "AH1020"},
		{"missing struct field", "struct P:\n    x: float\n$\n@ main || do\n    p: P = P{x: 1.0}\n    print(p.z)\n$\n", "AH1023"},
		{"method on scalar", "@ main || do\n    x: 1\n    x.nope()\n$\n", "AH1024"},
		{"enum duplicate", "enum E:\n    A\n    A\n$\n@ main || do\n    print(E.A)\n$\n", "AH1029"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := lintErrors(tc.src)
			if len(errs) == 0 {
				t.Fatalf("expected %s error, got none", tc.code)
			}
			found := false
			for _, e := range errs {
				if e.Code == tc.code {
					found = true
				}
			}
			if !found {
				t.Fatalf("no %s in %v", tc.code, errs)
			}
		})
	}
}

func TestDiagnosticsCarryFixesAndAbsoluteColumns(t *testing.T) {
	src := "@ main || do\n    x: 5\n    if x == 5 then\n        print(\"ok\")\n    $\n$\n"
	errs := lintErrors(src)
	if len(errs) == 0 || errs[0].Fix == nil || len(errs[0].Fix.Edits) == 0 {
		t.Fatalf("expected a fix on the == diagnostic, got %+v", errs)
	}
	ed := errs[0].Fix.Edits[0]
	if ed.Line != 3 || ed.Column != 10 || ed.Text != "is" {
		t.Fatalf("unexpected fix edit: %+v", ed)
	}
	// `@ main do` gets an insertion fix adding the empty parameter pipes.
	errs = lintErrors("@ main do\n    print(1)\n$\n")
	if len(errs) == 0 || errs[0].Fix == nil || len(errs[0].Fix.Edits) == 0 || !strings.Contains(errs[0].Fix.Edits[0].Text, "||") {
		t.Fatalf("expected missing-pipes fix, got %+v", errs)
	}
}

func TestUnusedAndUnreachableWarnings(t *testing.T) {
	src := "@ main || do\n    a: 1\n    b: 2\n    print(b)\n    return\n    print(\"dead\")\n$\n"
	old := StrictLint
	StrictLint = true
	defer func() { StrictLint = old }()
	_, errs := ParseLintWithPath(Tokenize(src), "warn.ahoy")
	var unused, unreachable bool
	for _, e := range errs {
		if !e.IsWarning() {
			continue
		}
		if strings.Contains(e.Message, "never used") && strings.Contains(e.Message, "'a'") {
			unused = true
			if e.Code != "AH2001" {
				t.Errorf("unused code = %q", e.Code)
			}
		}
		if strings.Contains(e.Message, "Unreachable code") {
			unreachable = true
		}
	}
	if !unused || !unreachable {
		t.Fatalf("missing warnings: unused=%v unreachable=%v errs=%v", unused, unreachable, errs)
	}
}

func TestAdvisoryWarningsAreOptIn(t *testing.T) {
	src := "@ main || do\n    a: 1\n    print(\"ok\")\n$\n"
	old := StrictLint
	defer func() { StrictLint = old }()

	StrictLint = false
	_, errs := ParseLintWithPath(Tokenize(src), "warn.ahoy")
	for _, e := range errs {
		if e.IsWarning() {
			t.Fatalf("warnings must be off by default (StrictLint=false), got %+v", e)
		}
	}

	StrictLint = true
	_, errs = ParseLintWithPath(Tokenize(src), "warn.ahoy")
	found := false
	for _, e := range errs {
		if e.IsWarning() && strings.Contains(e.Message, "never used") && strings.Contains(e.Message, "'a'") {
			found = true
		}
	}
	if !found {
		t.Fatalf("StrictLint=true must report the unused-variable warning, got %v", errs)
	}
}

func TestNoZeroZeroDiagnostics(t *testing.T) {
	src := "@ main do\n    for i in range(3) do\n        print(i)\n    $\n$\n"
	_, errs := ParseLintWithPath(Tokenize(src), "zero.ahoy")
	if len(errs) == 0 {
		t.Fatal("expected parse errors")
	}
	for _, e := range errs {
		if e.Line <= 0 {
			t.Fatalf("diagnostic at line %d: %q", e.Line, e.Message)
		}
	}
}

func TestRemovedAliasesAreErrors(t *testing.T) {
	cases := []struct {
		src  string
		want string
	}{
		{"@ main || do\n    s: \"abc\"\n    print(len(s))\n$\n", "length"},
		{"@ main || do\n    s: \"abc\"\n    t: s.dup()\n    print(t)\n$\n", "dupe"},
		{"@ main || do\n    ahoy(\"hi\")\n$\n", "print(...)"},
	}
	for _, tc := range cases {
		errs := lintErrors(tc.src)
		found := false
		for _, e := range errs {
			if strings.Contains(e.Message, tc.want) {
				found = true
			}
		}
		if !found {
			t.Errorf("src %q: expected an error mentioning %q, got %v", tc.src, tc.want, errs)
		}
	}
}

// Compile-time #if arms gate declarations and may declare the same name.
func TestTopLevelWhenGatesDeclarations(t *testing.T) {
	src := `#if FOO then
VAL:: int = 1
@ helper || int do
    return 7
$
else
VAL:: int = 2
$
@ main || do
    #if FOO then
        print(VAL, helper())
    $
$
`
	ast, errs := ParseLintWithPath(Tokenize(src), "gate.ahoy")
	if ast == nil {
		t.Fatalf("no ast: %v", errs)
	}
	for _, e := range errs {
		if !e.IsWarning() {
			t.Fatalf("unexpected error: %s", e.Message)
		}
	}
}
