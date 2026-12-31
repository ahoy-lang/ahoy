package main

import (
	"strings"
	"testing"
)

// These tests run with -show_leaks (AddressSanitizer + LeakSanitizer), so a
// double free, use-after-free or leak fails the run. They pin the ownership
// rules for rebinding (`a = b`) and string returns.

// TestRebindBufferInLoop: `a = b` inside a loop must not free b's storage on
// the next iteration. b frees the binding once at scope exit.
func TestRebindBufferInLoop(t *testing.T) {
	out, err := compileSource(t, `
@ f || void do
	a: buffer[f32] = buffer(4)
	b: buffer[f32] = buffer(4)
	loop i:0 to 4 do
		a = b
		a[i] = float(i)
	$
	print(a[3])
$
@ main || do
	f()
$
`, "-show_leaks", "-r")
	if err != nil {
		t.Fatalf("expected success, got %v\n%s", err, out)
	}
	if !strings.Contains(out, "\n3\n") {
		t.Fatalf("expected 3 in output:\n%s", out)
	}
}

// TestRebindArrayInLoop: arrays free their shell even when escape-marked, so
// after `a = b` the target must not also free it.
func TestRebindArrayInLoop(t *testing.T) {
	out, err := compileSource(t, `
@ f || void do
	a: array[int] = []
	b: array[int] = []
	loop i:0 to 3 do
		a = b
		a.push(i)
	$
	print("done")
$
@ main || do
	f()
$
`, "-show_leaks", "-r")
	if err != nil {
		t.Fatalf("expected success, got %v\n%s", err, out)
	}
	if !strings.Contains(out, "done") {
		t.Fatalf("expected done in output:\n%s", out)
	}
}

// TestSelfAssignmentNoOp: `a = a` must neither free the binding nor mark it
// escaping (either would corrupt or leak the only reference).
func TestSelfAssignmentNoOp(t *testing.T) {
	out, err := compileSource(t, `
@ f || void do
	a: buffer[f32] = buffer(8)
	a = a
	a[0] = 1.0
	print(a[0])
$
@ main || do
	f()
$
`, "-show_leaks", "-r")
	if err != nil {
		t.Fatalf("expected success, got %v\n%s", err, out)
	}
	if !strings.Contains(out, "\n1\n") {
		t.Fatalf("expected 1 in output:\n%s", out)
	}
}

// TestRebindParameterStaysBorrowed: assigning a parameter to a local must not
// make the local free the caller's buffer.
func TestRebindParameterStaysBorrowed(t *testing.T) {
	out, err := compileSource(t, `
@ borrow |b:buffer[f32]| void do
	a: buffer[f32] = buffer(4)
	a = b
	a[0] = 9.0
	print(a[0])
$
@ main || do
	o: buffer[f32] = buffer(2)
	borrow(o)
	print(o[0])
$
`, "-show_leaks", "-r")
	if err != nil {
		t.Fatalf("expected success, got %v\n%s", err, out)
	}
	if strings.Count(out, "9") < 2 {
		t.Fatalf("expected both reads to be 9:\n%s", out)
	}
}

// TestRebindEmitsConditionalFree: the rebind free must be guarded by an
// ownership comparison, not emitted unconditionally.
func TestRebindEmitsConditionalFree(t *testing.T) {
	c := emitUnity(t, `
@ f || void do
	a: buffer[f32] = buffer(4)
	b: buffer[f32] = buffer(4)
	a = b
	a[0] = 1.0
	print(a[0])
$
@ main || do
	f()
$
`)
	if !strings.Contains(c, "__ahoy_old_") || !strings.Contains(c, "!= ") {
		t.Fatalf("expected a conditional rebind free in generated C:\n%s", c)
	}
}

// TestReturnLocalStringTransfers: returning a local heap string transfers the
// allocation instead of duplicating it and leaking the original.
func TestReturnLocalStringTransfers(t *testing.T) {
	out, err := compileSource(t, `
@ make |i:int| string do
	s: f"x{i}"
	return s
$
@ main || do
	total: int = 0
	loop i:0 to 5000 do
		s: string = make(i)
		total = total + length(s)
	$
	print(total)
$
`, "-show_leaks", "-r")
	if err != nil {
		t.Fatalf("expected success, got %v\n%s", err, out)
	}
	if !strings.Contains(out, "23890") {
		t.Fatalf("expected total 23890 in output:\n%s", out)
	}
}

// TestReturnParameterStringDuplicates: a parameter is owned by the caller, so
// returning it must duplicate (the caller frees both its parameter and the
// result independently).
func TestReturnParameterStringDuplicates(t *testing.T) {
	out, err := compileSource(t, `
@ from_param |p:string| string do
	s: string = p
	return s
$
@ main || do
	a: string = from_param("hello")
	b: string = from_param("world")
	print(a)
	print(b)
$
`, "-show_leaks", "-r")
	if err != nil {
		t.Fatalf("expected success, got %v\n%s", err, out)
	}
	if !strings.Contains(out, "hello") || !strings.Contains(out, "world") {
		t.Fatalf("expected both returns in output:\n%s", out)
	}
}

// TestReturnAliasedLocalTransfers: `s: t; return s` transfers the allocation;
// the escape analysis protects t so it is not freed under the caller.
func TestReturnAliasedLocalTransfers(t *testing.T) {
	out, err := compileSource(t, `
@ make || string do
	t: string = "hi"
	s: string = t
	return s
$
@ main || do
	a: string = make()
	print(a)
$
`, "-show_leaks", "-r")
	if err != nil {
		t.Fatalf("expected success, got %v\n%s", err, out)
	}
	if !strings.Contains(out, "hi") {
		t.Fatalf("expected hi in output:\n%s", out)
	}
}

// TestRebindStringInLoop: string assignment aliases at the C level, so a
// repeated `s = t` must not free t's allocation on the second iteration.
func TestRebindStringInLoop(t *testing.T) {
	out, err := compileSource(t, `
@ f || void do
	s: string = "a"
	t: string = "b"
	loop i:0 to 3 do
		s = t
	$
	print(s)
$
@ main || do
	f()
$
`, "-show_leaks", "-r")
	if err != nil {
		t.Fatalf("expected success, got %v\n%s", err, out)
	}
	if !strings.Contains(out, "\nb\n") {
		t.Fatalf("expected b in output:\n%s", out)
	}
}

// TestRebindStringParameterStaysBorrowed: `s = p` over a parameter must not
// make s free the caller's string.
func TestRebindStringParameterStaysBorrowed(t *testing.T) {
	out, err := compileSource(t, `
@ f |p:string| void do
	s: string = "a"
	s = p
	print(s)
$
@ main || do
	o: string = "caller"
	f(o)
	print(o)
$
`, "-show_leaks", "-r")
	if err != nil {
		t.Fatalf("expected success, got %v\n%s", err, out)
	}
	if strings.Count(out, "caller") < 2 {
		t.Fatalf("expected both reads to be caller:\n%s", out)
	}
}

// TestPersistentStringArrayEdits: static and global array[string] literals
// own heap slots, so string-method element stores may free the old value.
// Regression: editor "filter properties" state (static [""]) crashed with
// "munmap_chunk(): invalid pointer" on the first typed character.
func TestPersistentStringArrayEdits(t *testing.T) {
	out, err := compileSource(t, `
g: array[string] = [""]
gempty: array[string] = []

@ state || array[string] do
	static a: array[string] = [""]
	return a
$

@ pushed || array[string] do
	static b: array[string] = []
	b.push("x")
	return b
$

@ insert |text: array[string], ch: int| void do
	text[0] = text[0].insert_at(0, ch)
	text[0] = text[0].insert_at(text[0].byte_len(), ch)
$

@ main || do
	s: array[string] = state()
	insert(s, 65)
	print(s[0])
	p: array[string] = pushed()
	insert(p, 66)
	print(p[0])
	insert(g, 67)
	print(g[0])
	gempty.push("x")
	insert(gempty, 68)
	print(gempty[0])
$
`, "-show_leaks", "-r")
	if err != nil {
		t.Fatalf("expected success, got %v\n%s", err, out)
	}
	for _, want := range []string{"\nAA\n", "\nBxB\n", "\nCC\n", "\nDxD\n"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in output:\n%s", want, out)
		}
	}
}
