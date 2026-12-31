package ahoy

import (
	"strings"
	"testing"
)

// exhaustiveWarnings returns only the new enum-exhaustiveness warnings, so
// unrelated diagnostics in a fixture cannot make a test pass or fail by accident.
func exhaustiveWarnings(src string) []string {
	old := StrictLint
	StrictLint = true
	defer func() { StrictLint = old }()
	_, errs := ParseLintWithPath(Tokenize(src), "test.ahoy")
	var out []string
	for _, e := range errs {
		if e.IsWarning() && strings.Contains(e.Message, "not exhaustive") {
			out = append(out, e.Message)
		}
	}
	return out
}

const exhaustiveEnumSrc = `program p

enum Direction:
	UP
	DOWN
	LEFT
	RIGHT
$

@ step |d:Direction| do
	switch d:
%s
	$
$
`

func wantExhaustiveWarning(t *testing.T, src string, want ...string) {
	t.Helper()
	got := exhaustiveWarnings(src)
	if len(got) != 1 {
		t.Fatalf("want exactly 1 exhaustiveness warning, got %d: %v", len(got), got)
	}
	for _, w := range want {
		if !strings.Contains(got[0], w) {
			t.Errorf("warning %q does not contain %q", got[0], w)
		}
	}
}

func wantNoExhaustiveWarning(t *testing.T, src string) {
	t.Helper()
	if got := exhaustiveWarnings(src); len(got) != 0 {
		t.Errorf("unexpected exhaustiveness warning(s): %v", got)
	}
}

// A case per member is exhaustive, however the members are spelled.
// The LSP parses syntax first and only then runs semantic checks with the
// whole program's names. `sum` must be recognised in the syntax pass too,
// otherwise editors report "sum not found" on every declaration.
func TestSumParsesInSyntaxOnlyPass(t *testing.T) {
	src := `program p

sum Message:
	TEXT|text:string|
	QUIT
$

@ main || do
	m: Message = Message.TEXT("hi")
	print("ok")
$
`
	tokens := Tokenize(src)
	ast, errs := ParseSyntaxWithPath(tokens, "test.ahoy")
	if ast == nil {
		t.Fatalf("no AST: %v", errs)
	}
	for _, e := range errs {
		if !e.IsWarning() {
			t.Errorf("syntax pass should not report semantic errors for sum, got: %s", e.Message)
		}
	}
}

func TestSwitchExhaustiveAllMembers(t *testing.T) {
	wantNoExhaustiveWarning(t, `program p

enum Direction:
	UP
	DOWN
$

@ step |d:Direction| do
	switch d:
		on .UP: print("up")
		on Direction.DOWN: print("down")
	$
$
`)
}

// The Odin-style case: a missing member is reported, with the enum and the
// member named so adding the case is mechanical.
func TestSwitchExhaustiveReportsMissingMember(t *testing.T) {
	wantExhaustiveWarning(t, `program p

enum Direction:
	UP
	DOWN
	LEFT
	RIGHT
$

@ step |d:Direction| do
	switch d:
		on .UP: print("up")
		on .LEFT: print("left")
		on .RIGHT: print("right")
	$
$
`, "Direction", "DOWN")
}

// '_:' is both catch-all and opt-out. No warning, even with one case.
func TestSwitchExhaustiveDefaultIsEscapeHatch(t *testing.T) {
	wantNoExhaustiveWarning(t, `program p

enum Direction:
	UP
	DOWN
$

@ step |d:Direction| do
	switch d:
		on .UP: print("up")
		_: print("other")
	$
$
`)
}

// A dispatch helper typed `int` instead of the enum still gets checked: the
// enum is inferred from the case labels. This is the common style in the repo.
func TestSwitchExhaustiveInfersEnumFromLabels(t *testing.T) {
	wantExhaustiveWarning(t, `program p

enum Kind:
	RECT
	LABEL
$

@ icon |kind:int| string do
	switch kind:
		on Kind.RECT: return "rect"
	$
$
`, "Kind", "LABEL")
}

// Coverage is by discriminant value, so an explicit value spelled as a number
// covers the member that owns it, and two names sharing a value need only one
// case.
func TestSwitchExhaustiveByValue(t *testing.T) {
	wantNoExhaustiveWarning(t, `program p

enum Status:
	0 PENDING
	1 ACTIVE
$

@ name |s:Status| string do
	switch s:
		on 0: return "pending"
		on .ACTIVE: return "active"
	$
$
`)

	wantNoExhaustiveWarning(t, `program p

enum Status:
	0 PENDING
	0 QUEUED
$

@ name |s:Status| string do
	switch s:
		on .PENDING: return "pending"
	$
$
`)
}

// Ranges are out of scope for v1; do not claim a member is missing when a
// range may cover it.
// Control for the value-based tests above: an actual missing member in an
// enum with explicit values must still be reported.
func TestSwitchExhaustiveExplicitValuesStillWarn(t *testing.T) {
	wantExhaustiveWarning(t, `program p

enum Status:
	0 PENDING
	1 ACTIVE
	2 DONE
$

@ name |s:Status| string do
	switch s:
		on .PENDING: return "pending"
		on 1: return "active"
	$
$
`, "Status", "DONE")
}

func TestSwitchExhaustiveSkipsRanges(t *testing.T) {
	wantNoExhaustiveWarning(t, `program p

enum Level:
	1 LOW
	2 MID
	3 HIGH
$

@ name |l:Level| string do
	switch l:
		on 1 to 3: return "any"
	$
$
`)
}

// Plain integer and string switches have no finite member universe.
func TestSwitchExhaustiveSkipsNonEnums(t *testing.T) {
	wantNoExhaustiveWarning(t, `program p

@ f |n:int| do
	switch n:
		on 1: print("one")
		on 2: print("two")
	$
$
`)
}

// Labels from two different enums are ambiguous: do not guess a universe.
func TestSwitchExhaustiveSkipsMixedLabels(t *testing.T) {
	wantNoExhaustiveWarning(t, `program p

enum A:
	ONE
	TWO
$

enum B:
	RED
	BLUE
$

@ f |n:int| do
	switch n:
		on A.ONE: print("one")
		on B.RED: print("red")
	$
$
`)
}

// A switch expression already requires a `_:` default, so the escape hatch is
// present and the new warning stays quiet there.
func TestSwitchExhaustiveQuietOnExpressionWithDefault(t *testing.T) {
	wantNoExhaustiveWarning(t, `program p

enum Color:
	RED
	GREEN
$

@ name |c:Color| string do
	return switch c:
		on .RED: return "red"
		_: return "other"
	$
$
`)
}

// Atoy's real shape: `enum:int NodeKind`, a struct field typed `int`, and
// labels that name the enum. The enum is recovered from the labels.
func TestSwitchExhaustiveBellShape(t *testing.T) {
	wantExhaustiveWarning(t, `program p

enum:int NodeKind:
	SPRITE
	LABEL
	RECT
$

struct Node:
	kind: int
$

@ (n Node) is_2d || bool do
	switch n.kind:
		on NodeKind.SPRITE: return true
		on NodeKind.LABEL: return true
	$
	return false
$
`, "NodeKind", "RECT")
}

func TestSwitchExhaustiveMemberAccessSubject(t *testing.T) {
	wantExhaustiveWarning(t, `program p

enum Kind:
	RECT
	LABEL
$

struct Node:
	kind: Kind
$

@ name |n:Node| do
	switch n.kind:
		on .RECT: print("rect")
	$
$
`, "Kind", "LABEL")
}
