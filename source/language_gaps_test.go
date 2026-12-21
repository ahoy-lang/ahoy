package main

import (
	"strings"
	"testing"

	ahoy "ahoy"
)

// Static heap state is the Ahoy replacement for C-header registries
// (xform.h, fidx.h, sidx.h, ...). The initializer is not a C constant, so
// codegen must emit the init-once guard and the accessor result must be
// classified as an alias: the caller must never free persistent storage.
func TestStaticHeapStateEmitsInitOnceAndBorrowedAccessor(t *testing.T) {
	src := `program p

@ registry || array[string] do
	static xs: array[string] = []
	return xs
$

@ use_registry || int do
	r: registry()
	r.push("x")
	return r.length
$

@ main || do
	n: use_registry()
	print(n)
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "test.ahoy")
	out := GenerateCWithFilename(ast, "test.ahoy")
	if !strings.Contains(out, "xs__ahoy_static_ready") {
		t.Fatalf("static heap declaration must use the init-once guard:\n%s", out)
	}
	if strings.Contains(out, "static AhoyArray* xs = ({") {
		t.Fatal("static heap declaration still has a non-constant C initializer")
	}
	if strings.Contains(out, "free(r)") {
		t.Fatal("static accessor result must be borrowed, not freed by the caller")
	}
}

// Builder, binary I/O and captured-process helpers are language runtime,
// not atoy glue. Check they emit the ahoy_std_* implementations on demand.
func TestBuilderBytesAndExecBuiltinsEmit(t *testing.T) {
	src := `program p

@ main || do
	sb: int = sb_new()
	sb_add(sb, "x")
	sb_add_int(sb, 1)
	sb_add_float(sb, 1.5)
	t: string = sb_text(sb)
	n: sb_length(sb)
	ok: sb_save(sb, "/tmp/x")
	bytes: array[int] = [1, 2, 3]
	w: fs_write_bytes("/tmp/x.bin", bytes)
	back: array[int] = fs_read_bytes("/tmp/x.bin")
	o: string = exec_capture("echo hi")
	q: string = shell_quote("a b")
	e: string = env_get("HOME")
	clipboard_set(t)
	print(t, n, ok, w, back.length, o, q, e)
	sb_free(sb)
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "test.ahoy")
	out := GenerateCWithFilename(ast, "test.ahoy")
	for _, want := range []string{
		"ahoy_std_sb_new",
		"ahoy_std_sb_add",
		"ahoy_std_sb_text",
		"ahoy_std_fs_read_bytes",
		"ahoy_std_fs_write_bytes",
		"ahoy_std_exec_capture",
		"ahoy_std_shell_quote",
		"ahoy_std_clipboard_set",
		"ahoy_std_env_get",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("generated C missing %s", want)
		}
	}
	if strings.Contains(out, "free(t)") {
		t.Error("sb_text returns the builder's live buffer and must not be freed")
	}
}

// Top-level variables are package globals: declared at file scope, exposed
// through main.h for multi-TU builds, initialized once at ahoy_main entry,
// and never auto-freed by a function that assigns them.
func TestPackageGlobalsEmitFileScopeAndSurviveFunctions(t *testing.T) {
	src := `program p

counter: int = 10
names: array[string] = []
greeting: string = "hi"
scores: dict<string,int> = {"a": 1}

@ bump || int do
	counter = counter + 1
	greeting = greeting + "!"
	names.push("x")
	scores["b"] = 2
	return counter
$

@ main || do
	n: bump()
	print(n, greeting, names.length, scores["b"])
$
`
	if _, errs := ahoy.ParseLint(ahoy.Tokenize(src)); len(errs) > 0 {
		for _, e := range errs {
			if e.Severity != "warning" {
				t.Fatalf("global lint error: %s (%d:%d)", e.Message, e.Line, e.Column)
			}
		}
	}
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "test.ahoy")
	out := GenerateCWithFilename(ast, "test.ahoy")
	for _, want := range []string{
		"int counter;",
		"counter__ahoy_global_ready",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("generated C missing %q", want)
		}
	}
	if strings.Contains(out, "free(names)") || strings.Contains(out, "free(greeting)") {
		t.Error("a function assigning a package global must not free it")
	}
}

// Byte/string round-trip builtins keep pak-style binary work in Ahoy.
func TestBytesToStringBuiltinsEmit(t *testing.T) {
	src := `program p
@ main || do
	b: array[int] = string_to_bytes("hi")
	s: string = bytes_to_string(b)
	print(s)
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "test.ahoy")
	out := GenerateCWithFilename(ast, "test.ahoy")
	if !strings.Contains(out, "ahoy_std_string_to_bytes") || !strings.Contains(out, "ahoy_std_bytes_to_string") {
		t.Fatal("byte/string helpers not emitted")
	}
}

// Persistent string state arrays (function-static and package-global) are
// mutable: their literal elements must be heap copies from birth, and pushes
// of borrowed strings must duplicate. Regression: typing into the editor's
// "filter properties" field freed the static "" initializer
// (munmap_chunk(): invalid pointer).
func TestStringStateArraysOwnHeapSlots(t *testing.T) {
	src := `program p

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

@ main || do
	g.push("g")
	gempty.push("e")
	s: state()
	p: pushed()
	print(g[0], gempty[0], s[0], p[0])
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "test.ahoy")
	out := GenerateCWithFilename(ast, "test.ahoy")
	for _, want := range []string{
		`g->data[0] = (intptr_t)strdup((char*)(intptr_t)g->data[0]);`,
		`a->data[0] = (intptr_t)strdup((char*)(intptr_t)a->data[0]);`,
		`ahoy_array_push(g, (intptr_t)strdup("g"), AHOY_TYPE_STRING);`,
		`ahoy_array_push(gempty, (intptr_t)strdup("e"), AHOY_TYPE_STRING);`,
		`ahoy_array_push(b, (intptr_t)strdup("x"), AHOY_TYPE_STRING);`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("generated C missing %q", want)
		}
	}
}
