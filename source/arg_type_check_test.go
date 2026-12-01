package main

import (
	"testing"

	ahoy "ahoy"
)

// Call arguments are strictly typed: an int never silently becomes a float
// and vice versa (Go/Rust/Swift style). Explicit conversions stay legal.
func TestCallArgsRequireExactNumericTypes(t *testing.T) {
	src := `program strict
@ wants_int |x:int| void do
	print(x)
$
@ wants_float |x:float| void do
	print(x)
$
@ main || do
	wants_int(1.0)
	wants_float(1)
	wants_int(1)
	wants_float(1.0)
	wants_float(float(1))
$
`
	msgs := diagnosticsFor(src)
	wantError(t, msgs, "Parameter 'x' expects int but got float")
	wantError(t, msgs, "Parameter 'x' expects float but got int")
	if len(msgs) != 2 {
		t.Fatalf("expected exactly two numeric-argument errors, got %v", msgs)
	}
}

// A call to a function declared in another file of the same program must be
// checked against that function's signature too. Previously cross-file calls
// had no signature available and every argument was accepted.
func TestCrossFileCallArgsChecked(t *testing.T) {
	lib := `program strict
@ wants_float |x:float| void do
	print(x)
$
`
	libAST := ahoy.Parse(ahoy.Tokenize(lib))
	funcs := ahoy.CollectFunctions(libAST)
	caller := `program strict
@ main || do
	wants_float("bad")
$
`
	_, errs := ahoy.ParseLintWithPathInProgram(ahoy.Tokenize(caller), "caller.ahoy", []string{"wants_float"}, nil, funcs)
	msgs := fatalMessages(errs)
	wantError(t, msgs, "Parameter 'x' expects float but got string")
}

// Assignments keep their existing int->float rule; only call sites changed.
func TestAssignmentIntToFloatStillAllowed(t *testing.T) {
	src := `program strict
@ main || do
	x: float = 1
	print(x)
$
`
	if msgs := diagnosticsFor(src); len(msgs) != 0 {
		t.Fatalf("unexpected assignment errors: %v", msgs)
	}
}
