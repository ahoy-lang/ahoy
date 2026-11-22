package ahoy

import (
	"strings"
	"testing"
)

func sumLintErrors(src string) []ParseError {
	_, errs := ParseLintWithPath(Tokenize(src), "test.ahoy")
	return errs
}

func hasSumError(errs []ParseError, needle string) bool {
	for _, e := range errs {
		if strings.Contains(e.Message, needle) {
			return true
		}
	}
	return false
}

func TestSumDuplicateVariantReported(t *testing.T) {
	errs := sumLintErrors(`program p
sum M:
	A(x: int)
	A(y: int)
$
@ main ||:
	print("x")
$
`)
	if !hasSumError(errs, "Duplicate variant 'A'") {
		t.Fatalf("duplicate variant not reported: %v", errs)
	}
}

func TestSumNameCollisionsReported(t *testing.T) {
	errs := sumLintErrors(`program p
struct M:
	x: int
$
sum M:
	A(y: int)
$
@ main ||:
	print("x")
$
`)
	if !hasSumError(errs, "conflicts with existing struct 'M'") {
		t.Fatalf("sum/struct collision not reported: %v", errs)
	}

	errs = sumLintErrors(`program p
enum MKind:
	A
$
sum M:
	A(y: int)
$
@ main ||:
	print("x")
$
`)
	if !hasSumError(errs, "conflicts with existing enum 'MKind'") {
		t.Fatalf("sum tag collision not reported: %v", errs)
	}
}

func TestSumDuplicatePayloadFieldReported(t *testing.T) {
	errs := sumLintErrors(`program p
sum M:
	A|value: string|
	B|value: int|
$
@ main ||:
	print("x")
$
`)
	if !hasSumError(errs, "reuses field 'value' with different types") {
		t.Fatalf("conflicting payload field type not reported: %v", errs)
	}
}

func TestSumSharedPayloadFieldSameTypeAllowed(t *testing.T) {
	errs := sumLintErrors(`program p
sum M:
	A|value: string|
	B|value: string|
$
@ main ||:
	print("x")
$
`)
	for _, e := range errs {
		if strings.Contains(e.Message, "reuses field") || strings.Contains(e.Message, "Duplicate field") {
			t.Fatalf("same-type shared field should be allowed: %v", errs)
		}
	}
}

func TestSumDirectRecursivePayloadReported(t *testing.T) {
	errs := sumLintErrors(`program p
sum Tree:
	Node|left: Tree|
$
@ main ||:
	print("x")
$
`)
	if !hasSumError(errs, "infinite size") {
		t.Fatalf("direct recursive payload not reported: %v", errs)
	}
}

func TestUnionDeclarationPointsAtSum(t *testing.T) {
	errs := sumLintErrors(`program p
union Number:
	int, float
$
@ main ||:
	print("x")
$
`)
	if !hasSumError(errs, "`union` type declarations were removed") {
		t.Fatalf("union migration error not reported: %v", errs)
	}
}

func TestSumZeroVariantRequiresCallParens(t *testing.T) {
	errs := sumLintErrors(`program p
sum M:
	A
$
@ main ||:
	m: M = M.A
	print(m.kind)
$
`)
	if !hasSumError(errs, "must be called with parentheses") {
		t.Fatalf("bare zero-payload constructor not reported: %v", errs)
	}
}

func TestSumTagAssignmentWarns(t *testing.T) {
	errs := sumLintErrors(`program p
sum M:
	A
	B
$
@ main ||:
	m: M = M.A()
	m.kind = MKind.B
	print(m.kind)
$
`)
	if !hasSumError(errs, "assigning the tag of sum 'M' directly") {
		t.Fatalf("tag assignment warning missing: %v", errs)
	}
}

func TestSumDuplicateFieldInVariantReported(t *testing.T) {
	errs := sumLintErrors(`program p
sum M:
	A|x: int, x: int|
$
@ main ||:
	print("x")
$
`)
	if !hasSumError(errs, "declares field 'x' more than once") {
		t.Fatalf("duplicate field in variant not reported: %v", errs)
	}
}

func TestSumReservedKindFieldReported(t *testing.T) {
	errs := sumLintErrors(`program p
sum M:
	A|kind: int|
$
@ main ||:
	print("x")
$
`)
	if !hasSumError(errs, "cannot use field name 'kind'") {
		t.Fatalf("reserved kind field not reported: %v", errs)
	}
}
