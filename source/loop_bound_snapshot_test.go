package main

import (
	"strings"
	"testing"

	ahoy "ahoy"
)

// withoutArenaMarks matches the CLI default used by `-emit-c`/`-r`: the Go
// test harness otherwise enables arena marks, whose cleanup currently frees
// arena-backed array storage after a push (unrelated to loop bounds).
func withoutArenaMarks(t *testing.T) {
	t.Helper()
	old, oldRouting := arenaMarksEnabled, arenaRoutingLevel
	arenaMarksEnabled = false
	arenaRoutingLevel = "off"
	t.Cleanup(func() {
		arenaMarksEnabled = old
		arenaRoutingLevel = oldRouting
	})
}

// `loop i:0 to expr do` snapshots expr once. A body that appends to the array
// named by expr must not extend the loop: the new elements wait for the next
// pass. This is the fix for the engine freeze where scene-tile spawning kept
// growing the node list inside the same traversal.
func TestRangeLoopSnapshotsUpperBound(t *testing.T) {
	withoutArenaMarks(t)
	src := `program snap
@ main || do
	items: [1, 2]
	loop i:0 to items.length do
		print(i)
		when items.length < 4 then
			items.push(9)
		$
	$
$
`
	c := generateForTest(t, src)
	if !strings.Contains(c, "int __ahoy_hi_") || !strings.Contains(c, "= items->length;") {
		t.Fatalf("range loop did not snapshot its upper bound:\n%s", mainBody(c))
	}
	if strings.Contains(c, "i < items->length") {
		t.Fatalf("range loop condition still re-reads items->length:\n%s", mainBody(c))
	}

	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "snap.ahoy")
	header, files := generateC(ast, "snap.ahoy")
	got := runGeneratedC(t, buildUnityC(header, files))
	if want := "0\n1\n"; got != want {
		t.Fatalf("stdout mismatch\n got: %q\nwant: %q", got, want)
	}
}

// `loop v in arr do` snapshots arr.length once for the same reason.
func TestForInArrayLoopSnapshotsLength(t *testing.T) {
	withoutArenaMarks(t)
	src := `program snap
@ main || do
	items: [1, 2]
	loop v in items do
		print(v)
		when items.length < 5 then
			items.push(9)
		$
	$
$
`
	c := generateForTest(t, src)
	if !strings.Contains(c, "size_t __ahoy_len_") || !strings.Contains(c, "= items->length;") {
		t.Fatalf("for-in loop did not snapshot the array length:\n%s", mainBody(c))
	}
	if strings.Contains(c, "< items->length") {
		t.Fatalf("for-in loop condition still re-reads items->length:\n%s", mainBody(c))
	}

	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "snap.ahoy")
	header, files := generateC(ast, "snap.ahoy")
	got := runGeneratedC(t, buildUnityC(header, files))
	if want := "1\n2\n"; got != want {
		t.Fatalf("stdout mismatch\n got: %q\nwant: %q", got, want)
	}
}

// A dynamic bound is still available explicitly: `loop while i < arr.length`.
func TestWhileLoopKeepsDynamicBound(t *testing.T) {
	withoutArenaMarks(t)
	src := `program snap
@ main || do
	items: [1, 2]
	i: int = 0
	loop while i < items.length do
		print(i)
		when items.length < 4 then
			items.push(9)
		$
		i += 1
	$
$
`
	c := generateForTest(t, src)
	if !strings.Contains(c, "while ((i < items->length))") {
		t.Fatalf("while loop lost its dynamic condition:\n%s", mainBody(c))
	}

	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "snap.ahoy")
	header, files := generateC(ast, "snap.ahoy")
	got := runGeneratedC(t, buildUnityC(header, files))
	if want := "0\n1\n2\n3\n"; got != want {
		t.Fatalf("stdout mismatch\n got: %q\nwant: %q", got, want)
	}
}
