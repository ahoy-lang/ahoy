package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	ahoy "ahoy"
)

// The generated program must carry the real C main arguments into Ahoy's
// globals before any user code runs, and argv(i) must hand out borrowed
// strings (no free, so the process's own argv memory stays intact).
func TestCommandLineStdlibGeneratesAndRuns(t *testing.T) {
	src := `program cli

@ main || do
	n: int = argc()
	print(n)
	i: int = 0
	loop while i < argc() do
		a: string = argv(i)
		print(a)
		b: string = os.argv(i)
		print(b)
		i += 1
	$
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "cli.ahoy")
	header, files := generateC(ast, "cli.ahoy")
	out := buildUnityC(header, files)
	for _, want := range []string{
		"extern int __ahoy_argc;",
		"extern char** __ahoy_argv;",
		"int main(int argc, char** argv) {",
		"__ahoy_argc = argc;",
		"__ahoy_argv = argv;",
		"int ahoy_std_argc(void) { return __ahoy_argc; }",
		"char* ahoy_std_argv(int i) {",
		"return s ? s : \"\";",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("generated C missing %q", want)
		}
	}
	// A runtime free of argv's borrowed storage would crash this program;
	// runGeneratedC below is the real check. Here just verify no per-call
	// strdup/freeric wrapper was inserted in the generated main.
	got := runGeneratedC(t, out, "alpha", "beta")
	want := "3\n./prog\n./prog\nalpha\nalpha\nbeta\nbeta\n"
	if got != want {
		t.Fatalf("stdout mismatch\n got: %q\nwant: %q", got, want)
	}
}

// Arena handles are integers and allocations are pointer-sized. Marks give
// scope-style rewinds, and the compiler arena (slot 0) survives destroy().
func TestCompilerArenaStdlibGeneratesAndRuns(t *testing.T) {
	src := `program arenas

@ main || do
	h: int = compiler_arena()
	p: intptr_t = arena_alloc(h, 64)
	ptr_set_i32(p, 0, 42)
	v: int = ptr_i32_at(p, 0)
	print(v)
	m: int = arena.mark(h)
	p2: intptr_t = arena.alloc(h, 64)
	ptr_set_i32(p2, 0, 7)
	v2: int = ptr_i32_at(p2, 0)
	print(v2)
	arena.rewind(h, m)
	p3: intptr_t = arena.alloc(h, 64)
	ptr_set_i32(p3, 0, 99)
	v3: int = ptr_i32_at(p3, 0)
	print(v3)
	hw: int = arena.high_water(h)
	print(hw)
	arena.reset(h)
	hw2: int = arena.high_water(h)
	print(hw2)
	arena.destroy(h)
	private: int = arena.new(1024)
	q: intptr_t = arena.calloc(private, 8, 1)
	b: int = ptr_u8_at(q, 7)
	print(b)
	arena.destroy(private)
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "arenas.ahoy")
	header, files := generateC(ast, "arenas.ahoy")
	out := buildUnityC(header, files)
	for _, want := range []string{
		"int ahoy_std_compiler_arena(void) {",
		"int ahoy_std_arena_new(int block_size) {",
		"intptr_t ahoy_std_arena_alloc(int h, int size) {",
		"intptr_t ahoy_std_arena_calloc(int h, int n, int size) {",
		"int ahoy_std_arena_mark(int h) {",
		"void ahoy_std_arena_rewind(int h, int mark) {",
		"void ahoy_std_arena_reset(int h)",
		"intptr_t p = ahoy_std_arena_alloc(h, 64);",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("generated C missing %q", want)
		}
	}

	got := runGeneratedC(t, out)
	want := "42\n7\n99\n128\n128\n0\n"
	if got != want {
		t.Fatalf("stdout mismatch\n got: %q\nwant: %q", got, want)
	}
}

// runGeneratedC compiles a standalone generated unity TU and runs it with
// two extra arguments. Skipped when no C compiler is available.
func runGeneratedC(t *testing.T, c string, extraArgs ...string) string {
	t.Helper()
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("no C compiler available")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "prog.c")
	exe := filepath.Join(dir, "prog")
	if err := os.WriteFile(src, []byte(c), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(cc, "-w", "-o", exe, src, "-lm")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("C compile failed: %v\n%s", err, out)
	}
	cmd = exec.Command(exe, extraArgs...)
	cmd.Dir = dir
	cmd.Args[0] = "./prog" // stable argv[0] across temp directories
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("program failed: %v\n%s", err, out)
	}
	if runtime.GOOS == "windows" {
		return strings.ReplaceAll(string(out), "prog.exe", "./prog")
	}
	return string(out)
}
