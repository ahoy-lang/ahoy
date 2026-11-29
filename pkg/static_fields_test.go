package ahoy

import "testing"

func TestStaticFieldAccessLintClean(t *testing.T) {
	_, errs := ParseLint(Tokenize(`program p
struct S:
  (#total, #created): int = 0
  id: int = 0
$
@ main || do
  s: S = S{id: 1}
  S.#total : 2
  print(S.#total, s.id)
$
`))
	if len(errs) != 0 {
		t.Fatalf("unexpected diagnostics: %v", errs)
	}
}

func TestStaticFieldInstanceReadRejected(t *testing.T) {
	_, errs := ParseLint(Tokenize(`program p
struct S:
  #total: int = 0
$
@ main || do
  s: S = S{}
  print(s.#total)
$
`))
	if !hasParseError(errs, "Cannot use '#' syntax on instance variable 's'") {
		t.Fatalf("missing instance-read diagnostic: %v", errs)
	}
}

func TestStaticFieldUnknownRejected(t *testing.T) {
	_, errs := ParseLint(Tokenize(`program p
struct S:
  #total: int = 0
$
@ main || do
  S.#missing : 1
$
`))
	if !hasParseError(errs, "Static field 'missing' does not exist on struct 'S'") {
		t.Fatalf("missing unknown-field diagnostic: %v", errs)
	}
}

func TestStaticFieldRequiresStaticMarker(t *testing.T) {
	_, errs := ParseLint(Tokenize(`program p
struct S:
  id: int = 0
$
@ main || do
  S.#id : 1
$
`))
	if !hasParseError(errs, "Field 'id' on struct 'S' is not static") {
		t.Fatalf("missing non-static-field diagnostic: %v", errs)
	}
}

func TestStaticFieldConstAssignmentRejected(t *testing.T) {
	_, errs := ParseLint(Tokenize(`program p
struct S:
  #MAX: int = 5
$
@ main || do
  S.#MAX : 9
$
`))
	if !hasParseError(errs, "Cannot assign to const static property 'S.#MAX'") {
		t.Fatalf("missing const-static diagnostic: %v", errs)
	}
}

func TestStaticFieldAssignmentTypeChecked(t *testing.T) {
	_, errs := ParseLint(Tokenize(`program p
struct S:
  #total: int = 0
$
@ main || do
  S.#total : "not an int"
$
`))
	if !hasParseError(errs, "static field 'S.#total' is int but got string") {
		t.Fatalf("missing static type diagnostic: %v", errs)
	}
}

func TestStaticFieldSoARejected(t *testing.T) {
	_, errs := ParseLint(Tokenize(`program p
struct:soa S:
  #count: int = 0
  x: float
$
@ main || do
  s: S = S{}
$
`))
	if !hasParseError(errs, "struct:soa 'S' does not support static field 'count'") {
		t.Fatalf("missing SoA static diagnostic: %v", errs)
	}
}

func TestNestedStaticFieldRejected(t *testing.T) {
	_, errs := ParseLint(Tokenize(`program p
struct S:
  type Child:
    #total: int = 0
$
@ main || do
  x: int = 1
$
`))
	if !hasParseError(errs, "Static fields are not supported in nested types") {
		t.Fatalf("missing nested static diagnostic: %v", errs)
	}
}

func TestNestedGroupedStaticFieldRejected(t *testing.T) {
	_, errs := ParseLint(Tokenize(`program p
struct S:
  type Child:
    (#total, local): int = 0
$
@ main || do
  x: int = 1
$
`))
	if !hasParseError(errs, "Static fields are not supported in nested types") {
		t.Fatalf("missing nested grouped static diagnostic: %v", errs)
	}
}
