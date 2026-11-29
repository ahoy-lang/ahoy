package ahoy

import "testing"

func TestStructDuplicateFieldRejected(t *testing.T) {
	_, errs := ParseLint(Tokenize(`program p
struct S:
  x: int
  x: int
$
@ main || do
  s: S = S{x: 1}
$
`))
	if !hasParseError(errs, "duplicate field 'x'") {
		t.Fatalf("missing duplicate-field diagnostic: %v", errs)
	}
}

func TestStructDuplicateGroupedFieldRejected(t *testing.T) {
	_, errs := ParseLint(Tokenize(`program p
struct S:
  (a, b): int
  b: int = 0
$
@ main || do
  s: S = S{a: 1, b: 2}
$
`))
	if !hasParseError(errs, "duplicate field 'b'") {
		t.Fatalf("missing grouped duplicate-field diagnostic: %v", errs)
	}
}

func TestNestedTypeMayOverrideParentField(t *testing.T) {
	_, errs := ParseLint(Tokenize(`program p
struct Base:
  x: int
  type Child:
    x: int = 0
$
@ main || do
  c: Base.Child = Base.Child{x: 1}
$
`))
	for _, err := range errs {
		if err.Severity == "error" {
			t.Fatalf("parent/child override should be allowed: %v", err)
		}
	}
}

func TestNestedTypeDuplicateFieldRejected(t *testing.T) {
	_, errs := ParseLint(Tokenize(`program p
struct Base:
  x: int
  type Child:
    y: int
    y: int
$
@ main || do
  c: Base.Child = Base.Child{y: 1}
$
`))
	if !hasParseError(errs, "Nested type 'Base.Child' has duplicate field 'y'") {
		t.Fatalf("missing nested duplicate-field diagnostic: %v", errs)
	}
}
