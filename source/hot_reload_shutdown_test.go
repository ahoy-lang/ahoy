package main

import (
	"strings"
	"testing"

	ahoy "ahoy"
)

// TestHotReloadRuntimeShutdown verifies that hot-reload modules export the
// generated runtime shutdown and that the host resolves it from the old
// library and calls it before swapping builds (and at normal shutdown).
func TestHotReloadRuntimeShutdown(t *testing.T) {
	src := `program reload_shutdown

@ sq |n:int| int do
	return n * n
$

@ chunk |s:int, e:int, out:array[int]| void do
	loop i:s to e do out[i] = i * 2 $
$

@ main || do
	p: pool = jobs(2)
	out: array[int] = []
	loop i:0 to 16 do out.push(0) $
	p.parloop(0, 16, &chunk, out)
	r: ahoy sq(5)
	print(r)
	p.stop()
$
`
	ast := ahoy.Parse(ahoy.Tokenize(src))
	library, host := GenerateCWithHotReload(ast, "reload_shutdown.ahoy", false, "")
	if !strings.Contains(library, "void ahoy_runtime_shutdown(void) {") {
		t.Fatal("hot-reload library is missing ahoy_runtime_shutdown")
	}
	if !strings.Contains(library, "__attribute__((visibility(\"default\")))\nvoid ahoy_runtime_shutdown(void) {") {
		t.Fatal("hot-reload library does not export ahoy_runtime_shutdown")
	}
	if !strings.Contains(host, `dlsym(handle, "ahoy_runtime_shutdown")`) {
		t.Fatal("hot-reload host does not resolve ahoy_runtime_shutdown")
	}
	callIdx := strings.Index(host, "g_lib.runtime_shutdown();")
	swapIdx := strings.Index(host, "g_lib.handle = handle;")
	if callIdx < 0 || swapIdx < 0 {
		t.Fatalf("host missing shutdown call (%d) or handle swap (%d)", callIdx, swapIdx)
	}
	if callIdx > swapIdx {
		t.Fatal("host calls old runtime shutdown only after swapping handles")
	}
}
