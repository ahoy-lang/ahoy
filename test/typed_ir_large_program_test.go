package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// A larger representative program: imports, enums, structs, a contract, SoA,
// sums, globals/statics, default/named arguments, containers, views, and a
// nested/independent spawn graph with aliased roots. Both backends must agree
// on the complete output, not just isolated snippets.
func TestTypedIRLargeProgramParity(t *testing.T) {
	dir := t.TempDir()
	header := filepath.Join(dir, "util.h")
	if err := os.WriteFile(header, []byte(
		"#ifndef UTIL_H\n#define UTIL_H\n"+
			"static int add1(int x);\n"+
			"static int add1(int x) { return x + 1; }\n#endif\n"), 0644); err != nil {
		t.Fatal(err)
	}
	source := "parity_big.ahoy"
	src := fmt.Sprintf(`program parity_big
import %q

enum Color:
	red
	green
	blue
$

struct Inner:
	value: int
$

struct Holder:
	child: Inner
	tag: string
$

struct:soa P:
	x: float
	y: float
$

sum Shape:
	None
	Circle|radius:int|
$

@ bump |xs:array[int], v:int| void do
	xs[0] = xs[0] + v
$

@ nested |xs:array[int]| void do
	ahoy bump(xs, 3)
	ahoy_wait(1000)
$

@ (h Holder) read || int do
	return h.child.value
$

contract Reader:
	read || int
$

@ sum3 |a:int, b:int = 5, c:int = 7| int do
	return a + b + c
$

seed: int = 2

@ counter || int do
	static hits: int = 0
	hits = hits + 1
	return hits
$

@ main || do
	h: Holder = Holder{child: Inner{value: seed}, tag: "h"}
	xs: array[int] = [1]
	shared: array[int] = xs
	ahoy bump(shared, 5)
	ahoy bump(xs, 2)
	ahoy nested(xs)
	ahoy_wait(1000)
	a: int = xs[0]
	t: int = h.read()
	r: Reader = Reader.from(h)
	z: int = r.read()
	n: int = sum3(1, c: 2)
	k1: int = counter()
	k2: int = counter()
	d: dict[string, int] = {"key": a}
	v: view[int] = xs.view(0, 1)
	ps: P = P.new()
	ps.push(1.0, 2.0)
	s: Shape = Shape.Circle(3)
	extra: int = add1(a)
	print(a, t, z, n, k1, k2, d["key"], v[0], ps.x[0], s.kind, extra)
	print(Color.blue)
$
`, header)
	if err := os.WriteFile(filepath.Join(dir, source), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := runBackend(t, dir, source, "legacy_big", false)
	typed := runBackend(t, dir, source, "typed_big", true)
	want := "11 2 2 8 1 2 11 11 1 1 12\n2\n"
	if legacy != want {
		t.Fatalf("legacy large program output changed:\n%s\nwant:\n%s", legacy, want)
	}
	if typed != legacy {
		t.Fatalf("typed-IR large program drifted from codegen:\nlegacy:\n%s\ntyped:\n%s", legacy, typed)
	}
}
