package ahoy

import (
	"strings"
	"testing"
)

// `array[int*]` (pointer element type) must parse tight or spaced, in
// variable declarations and struct fields alike. The formatter used to
// rewrite it to `array[int * ]`, which then failed to parse at all.
func TestArrayOfPointerTypeParses(t *testing.T) {
	src := `program arrptr
struct Holder:
	ps: array[int*] = [null]
	qs: array[int *] = [null]
$
@ main || do
	a: array[int*] = [null]
	b: array[int *] = [null]
	print(1)
$
`
	_, errs := ParseLintWithPath(Tokenize(src), "arrptr.ahoy")
	for _, err := range errs {
		if err.IsWarning() {
			continue
		}
		t.Fatalf("array-of-pointer type rejected: %s (line %d)", err.Message, err.Line)
	}
}

// Cast elements in a global array initializer are not "function calls
// at global scope" — validateNoGlobalFunctionCalls used to flag every
// `u8(1)` element when a program was declared.
func TestGlobalArrayCastElementsAllowed(t *testing.T) {
	src := `program gcasts
alias mybyte: u8
table: array[mybyte] = [mybyte(1), u8(2), u8(3)]
@ main || do
	print(table[0])
$
`
	_, errs := ParseLintWithPath(Tokenize(src), "gcasts.ahoy")
	for _, err := range errs {
		if err.IsWarning() || strings.Contains(err.Message, "variables are not allowed in global scope") {
			continue
		}
		t.Fatalf("global cast elements rejected: %s (line %d)", err.Message, err.Line)
	}
}

func TestFormatterKeepsArrayPointerTypeTight(t *testing.T) {
	in := "@ f || do\n\ta: array[int*] = [null]\n\tprint(1)\n$\n"
	got := FormatSource(in)
	if strings.Contains(got, "int *") {
		t.Fatalf("formatter spaced the pointer suffix inside array[...]:\n%s", got)
	}
	// And the formatted output must still parse (idempotent + reparseable).
	_, errs := ParseLintWithPath(Tokenize(got), "fmt.ahoy")
	for _, err := range errs {
		if !err.IsWarning() {
			t.Fatalf("formatted output does not reparse: %s (line %d)\n%s", err.Message, err.Line, got)
		}
	}
}
