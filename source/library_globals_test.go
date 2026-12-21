package main

import (
	"testing"

	"ahoy"
)

// A library file (no `program`, no @ main) compiled on its own used to
// emit top-level variables as locals inside the synthesized main(), so
// functions referencing them failed C compilation ("undeclared
// identifier"). Variables referenced from function bodies are now
// promoted to file-scope globals with entry initialization.
func TestLibraryGlobalsVisibleToFunctions(t *testing.T) {
	src := `counter: int = 41
table: array[int] = [1, 2, 3]

@ get_it || int do
  counter += table[1]
  return counter
$

print(get_it())
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "libtest.ahoy")
	header, files := generateC(ast, "libtest.ahoy")
	got := runGeneratedC(t, buildUnityC(header, files))
	if got != "43\n" {
		t.Fatalf("got %q, want 43", got)
	}
}

// Top-level variables NOT referenced from any function keep
// top-level-program semantics: initializers run in source order
// interleaved with statements (a=5 must be visible to b's init).
func TestTopLevelInterleavingPreserved(t *testing.T) {
	src := `program scripttest
a: int = 1
a = 5
b: int = a
print(b)
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "scripttest.ahoy")
	header, files := generateC(ast, "scripttest.ahoy")
	got := runGeneratedC(t, buildUnityC(header, files))
	if got != "5\n" {
		t.Fatalf("got %q, want 5", got)
	}
}

// &arr[i][j] on 2D arrays (named and member bases) must address the
// inner row's slot, for both plain reads and pointer writes.
func TestNested2DSlotAddress(t *testing.T) {
	src := `program nested2dtest

struct Jpeg:
  dequant: array[array[u16]] = [[u16(0), u16(0), u16(0)], [u16(0), u16(0), u16(0)]]
  fast_ac: array[array[i16]] = [[i16(0), i16(0)], [i16(0), i16(0)]]
$

@ build |p:i16 *, v:int| do
  ptr_set_i16(p, 1, i16(v))
$

@ main || do
  z: Jpeg = Jpeg{}
  q: i16 * = &z.fast_ac[1][0]
  build(q, 77)
  z.dequant[1][2] = u16(9)
  a: int = int(ptr_i16_at(q, 1))
  b: int = int(z.dequant[1][2])
  print(a)
  print(b)
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "nested2d.ahoy")
	header, files := generateC(ast, "nested2d.ahoy")
	got := runGeneratedC(t, buildUnityC(header, files))
	if got != "77\n9\n" {
		t.Fatalf("got %q, want 77/9", got)
	}

	src2 := `program nested2dbtest
grid: array[array[int]] = [[1, 2], [3, 4]]
@ main || do
  p: int * = &grid[1][0]
  v: int = grid[1][1]
  print(v)
  print(int(^p))
$
`
	ast2 := ahoy.ParseWithPath(ahoy.Tokenize(src2), "nested2db.ahoy")
	h2, f2 := generateC(ast2, "nested2db.ahoy")
	got2 := runGeneratedC(t, buildUnityC(h2, f2))
	if got2 != "4\n3\n" {
		t.Fatalf("got %q, want 4/3", got2)
	}
}

// Function-pointer typedef aliases: declared values of alias fn type
// must be callable, and struct fields of alias fn type must hold
// AhoyFn values (not degrade to int).
func TestAliasFnTypeCalls(t *testing.T) {
	src := `program aliasfntest

alias binop: fn|int, int|->int

struct Ops:
  apply: binop = 0
$

@ add_it |a:int, b:int| int do
  return (a + b)
$

@ main || do
  f: binop = &add_it
  o: Ops = Ops{}
  o.apply = &add_it
  v: int = f(20, 22)
  w: int = o.apply(19, 23)
  print(v)
  print(w)
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "aliasfn.ahoy")
	header, files := generateC(ast, "aliasfn.ahoy")
	got := runGeneratedC(t, buildUnityC(header, files))
	if got != "42\n42\n" {
		t.Fatalf("got %q, want 42/42", got)
	}
}

// &arr[i] for struct-element arrays yields the boxed element pointer.
func TestStructArrayElemAddress(t *testing.T) {
	src := `program structelemaddr

struct Item:
  v: int = 0
$

@ bump |p:Item *| do
  p.v += 5
$

@ main || do
  items: array[Item] = [Item{v: 1}, Item{v: 2}]
  bump(&items[1])
  print(items[1].v)
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "structelem.ahoy")
	header, files := generateC(ast, "structelem.ahoy")
	got := runGeneratedC(t, buildUnityC(header, files))
	if got != "7\n" {
		t.Fatalf("got %q, want 7", got)
	}
}
