package ahoy

import "testing"

func TestStructLiteralRequiresFieldsWithoutDefaults(t *testing.T) {
	_, errs := ParseLint(Tokenize(`program p
struct S:
  name: string
  n: int = 0
$
@ main || do
  s: S = S{}
$
`))
	if !hasParseError(errs, "missing required field 'name'") {
		t.Fatalf("missing required-field diagnostic: %v", errs)
	}
}

func TestStructLiteralAllDefaultedIsValid(t *testing.T) {
	_, errs := ParseLint(Tokenize(`program p
struct S:
  name: string = ""
  n: int = 0
$
@ main || do
  s: S = S{}
$
`))
	for _, err := range errs {
		if err.Severity == "error" {
			t.Fatalf("unexpected error: %v", err)
		}
	}
}

func TestStructLiteralGroupedRequiredField(t *testing.T) {
	_, errs := ParseLint(Tokenize(`program p
struct S:
  (a, b): int
  c: int = 0
$
@ main || do
  s: S = S{a: 1}
$
`))
	if !hasParseError(errs, "missing required field 'b'") {
		t.Fatalf("missing grouped required-field diagnostic: %v", errs)
	}
}
