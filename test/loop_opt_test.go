package main

import (
	"strings"
	"testing"
)

// emitUnity runs the front end + C codegen and returns the unity C source.
func emitUnity(t *testing.T, src string) string {
	t.Helper()
	out, err := compileSource(t, src, "-emit-c")
	if err != nil {
		t.Fatalf("C emission failed: %v\n%s", err, out)
	}
	return out
}

// loopBodyContaining returns the C block of the last `for (...)` that starts
// before needle and contains it, using brace matching (bodies may nest).
func loopBodyContaining(t *testing.T, c, needle string) string {
	t.Helper()
	idx := strings.Index(c, needle)
	if idx < 0 {
		t.Fatalf("generated C does not contain %q", needle)
	}
	start := strings.LastIndex(c[:idx], "for (")
	if start < 0 {
		t.Fatalf("no enclosing for-loop before %q", needle)
	}
	open := strings.Index(c[start:], "{")
	if open < 0 {
		t.Fatalf("malformed loop before %q", needle)
	}
	open += start
	depth := 0
	for i := open; i < len(c); i++ {
		switch c[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return c[open : i+1]
			}
		}
	}
	t.Fatalf("unterminated loop body before %q", needle)
	return ""
}

// TestLoopRangeGuardHidesPerElementCheck: a counted loop whose only buffer
// accesses are buf[i] is guarded once and the body carries no per-element
// bounds check, no per-iteration arena watermark and no volatile crash-store.
func TestLoopRangeGuardHidesPerElementCheck(t *testing.T) {
	c := emitUnity(t, `
@ main || do
	a: buffer[f32] = buffer(64)
	loop i:0 to 64 do
		a[i] = 1.0
	$
	print(a[0])
$
`)
	if !strings.Contains(c, "loop range exceeds buffer bounds") {
		t.Fatalf("expected a hoisted range guard in generated C")
	}
	body := loopBodyContaining(t, c, "a->data[i] = (float)(1.0)")
	if strings.Contains(body, "Buffer bounds violation") {
		t.Fatalf("per-element bounds check survived the hoisted guard:\n%s", body)
	}
	if strings.Contains(body, "ahoy_arena_mark") {
		t.Fatalf("per-iteration arena watermark emitted for an allocation-free loop:\n%s", body)
	}
	if strings.Contains(body, "__ahoy_file =") {
		t.Fatalf("per-statement crash-location store emitted inside a loop:\n%s", body)
	}
}

// TestLoopGuardKeepsChecksForOtherIndexes: buf[i] is guarded, buf[j] is not
// proven and must keep its own check.
func TestLoopGuardKeepsChecksForOtherIndexes(t *testing.T) {
	c := emitUnity(t, `
@ main || do
	a: buffer[f32] = buffer(64)
	j: int = 10
	loop i:0 to 8 do
		a[i] = 1.0
		a[j] = 2.0
	$
	print(a[0])
$
`)
	body := loopBodyContaining(t, c, "intptr_t __idx = j; AhoyBufferF32* __b = a;")
	if !strings.Contains(body, "Buffer bounds violation") {
		t.Fatalf("expected the unchecked-index store to keep its bounds check:\n%s", body)
	}
}

// TestLoopGuardDisabledByBufferReassignment: `a = b` inside the body means the
// guard cannot prove `a` still has the guarded length, so every access keeps
// its own check. (Only codegen is inspected here: buffer rebinding itself has
// a pre-existing ownership bug, tracked separately.)
func TestLoopGuardDisabledByBufferReassignment(t *testing.T) {
	c := emitUnity(t, `
@ main || do
	a: buffer[f32] = buffer(64)
	b: buffer[f32] = buffer(64)
	loop i:0 to 8 do
		a = b
		a[i] = 1.0
	$
	print(a[0])
$
`)
	if strings.Contains(c, "loop range exceeds buffer bounds") {
		t.Fatalf("guard emitted even though the body rebinds the buffer:\n%s", c)
	}
	body := loopBodyContaining(t, c, "__b->data[__idx] = (float)(1.0)")
	if !strings.Contains(body, "Buffer bounds violation") {
		t.Fatalf("expected the per-element check after a buffer rebind:\n%s", body)
	}
}

// TestLoopWithAllocationKeepsArenaMark: an allocating loop body (f-string)
// must run inside the frame bump arena, which is created at function entry and
// destroyed at exit. The old per-iteration watermark was replaced by that
// frame-level lifecycle.
func TestLoopWithAllocationKeepsArenaMark(t *testing.T) {
	c := emitUnity(t, `
@ main || do
	total: int = 0
	loop i:0 to 100 do
		s: f"x{i}"
		total = total + len(s)
	$
	print(total)
$
`)
	body := loopBodyContaining(t, c, "total = (total + strlen(s))")
	if !strings.Contains(body, "ahoy_arena_sprintf(__ahoy_frame_arena") {
		t.Fatalf("allocating loop body does not use the frame arena:\n%s", body)
	}
	if !strings.Contains(c, "__ahoy_frame_arena = ahoy_arena_new") ||
		!strings.Contains(c, "ahoy_arena_destroy(__ahoy_frame_arena)") {
		t.Fatal("frame bump arena is not created/destroyed around the function")
	}
}

// TestLoopRangeGuardAborts: a range that exceeds the buffer aborts once, at
// the loop head, naming the buffer and the range.
func TestLoopRangeGuardAborts(t *testing.T) {
	out, err := compileSource(t, `
@ main || do
	a: buffer[f32] = buffer(4)
	loop i:0 to 6 do
		a[i] = 1.0
	$
	print("unreachable")
$
`, "-r")
	if err == nil {
		t.Fatalf("expected the range guard to abort, got success:\n%s", out)
	}
	for _, want := range []string{
		"RUNTIME ERROR: loop range exceeds buffer bounds",
		"Buffer: a",
		"Loop range: [0, 6)",
		"Buffer length: 4",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in output:\n%s", want, out)
		}
	}
}

// TestLoopGuardAllowsPartialUse: a loop over a prefix of a larger buffer is
// fine, and guarded accesses return the right values.
func TestLoopGuardAllowsPartialUse(t *testing.T) {
	out, err := compileSource(t, `
@ main || do
	a: buffer[f32] = buffer(100)
	loop i:0 to 10 do
		a[i] = float(i)
	$
	loop i:0 to 10 do
		a[i] = a[i] + 1.0
	$
	print(a[9])
$
`, "-r")
	if err != nil {
		t.Fatalf("expected success, got %v\n%s", err, out)
	}
	if !strings.Contains(out, "10") {
		t.Fatalf("expected 10 in output:\n%s", out)
	}
}

// TestLoopGuardEarlyExit: halt/return from a guarded loop still restores the
// enclosing arena (no mark was taken for the loop).
func TestLoopGuardEarlyExit(t *testing.T) {
	out, err := compileSource(t, `
@ first |n:int| int do
	a: buffer[f32] = buffer(n)
	loop i:0 to n do
		a[i] = 1.0
	$
	acc: int = 0
	loop i:0 to n do
		when i is 4 then
			halt
		$
		acc = acc + int(a[i])
	$
	return acc
$
@ main || do
	v: int = first(10)
	print(v)
$
`, "-show_leaks", "-r")
	if err != nil {
		t.Fatalf("expected success, got %v\n%s", err, out)
	}
	if !strings.Contains(out, "\n4\n") {
		t.Fatalf("expected 4 in output:\n%s", out)
	}
}

// TestLoopGuardSkippedForConditionalBody: an access inside `if` may run for
// only a sub-range, so a [lo,hi) guard would reject valid programs (a
// 10-iteration loop touching a 4-element buffer only under `if i < 4`).
// Such bodies keep per-element checks and must still run.
func TestLoopGuardSkippedForConditionalBody(t *testing.T) {
	src := `
@ main || do
	a: buffer[f32] = buffer(4)
	loop i:0 to 10 do
		when i < 4 then
			a[i] = 1.0
		$
	$
	print(a[3])
$
`
	if c := emitUnity(t, src); strings.Contains(c, "loop range exceeds buffer bounds") {
		t.Fatalf("guard emitted for a conditional body (false positives):\n%s", c)
	}
	out, err := compileSource(t, src, "-r")
	if err != nil {
		t.Fatalf("expected success, got %v\n%s", err, out)
	}
	if !strings.Contains(out, "\n1\n") {
		t.Fatalf("expected 1 in output:\n%s", out)
	}
}

// TestLoopGuardSkippedAfterHalt: a `halt` before the access also makes the
// executed index set a strict prefix; the guard must not run.
func TestLoopGuardSkippedAfterHalt(t *testing.T) {
	src := `
@ main || do
	a: buffer[f32] = buffer(6)
	loop i:0 to 10 do
		when i is 4 then
			halt
		$
		a[i] = 1.0
	$
	print(a[3])
$
`
	if c := emitUnity(t, src); strings.Contains(c, "loop range exceeds buffer bounds") {
		t.Fatalf("guard emitted for a body with an early halt (false positives):\n%s", c)
	}
	out, err := compileSource(t, src, "-r")
	if err != nil {
		t.Fatalf("expected success, got %v\n%s", err, out)
	}
	if !strings.Contains(out, "\n1\n") {
		t.Fatalf("expected 1 in output:\n%s", out)
	}
}
