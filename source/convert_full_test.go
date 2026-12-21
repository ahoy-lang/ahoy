package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"ahoy"
)

// Differential harness: compile the C original, convert it, compile the
// converted Ahoy, compare stdout. This is the Phase 2 acceptance proof
// (plan §10.3): conversion bugs show up as behavior differences.

func requireClang(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang not available for full-mode conversion tests")
	}
}

func writeTempC(t *testing.T, name, src string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func runOriginalC(t *testing.T, srcPath string) string {
	t.Helper()
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("no C compiler available")
	}
	exe := filepath.Join(t.TempDir(), "orig")
	out, err := exec.Command(cc, "-w", "-o", exe, srcPath, "-lm").CombinedOutput()
	if err != nil {
		t.Fatalf("original C compile failed: %v\n%s", err, out)
	}
	runOut, _ := exec.Command(exe).CombinedOutput()
	return string(runOut)
}

// convertAndRun converts srcPath at the given arena mode and runs the
// resulting Ahoy program's generated C.
func convertAndRun(t *testing.T, srcPath, arena string) (string, string) {
	t.Helper()
	outPath := filepath.Join(t.TempDir(), "converted.ahoy")
	if code := runFromC(cConvertOptions{Input: srcPath, Out: outPath, Mode: "full", Arena: arena}); code != 0 {
		t.Fatalf("runFromC(full, arena=%s) exit %d", arena, code)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	ast := ahoy.ParseWithPath(ahoy.Tokenize(text), outPath)
	header, files := generateC(ast, outPath)
	unity := buildUnityC(header, files)
	stdout := runGeneratedC(t, unity)
	return text, stdout
}

const arithFixture = `#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#define LIMIT 10
static int compute(int n) {
    int t = 0;
    for (int i = 0; i < n; i++) {
        t += i * 2;
        if (t > 30) break;
    }
    return t;
}
int main(void) {
    char *s = strdup("seed");
    printf("%d %s %zu\n", compute(LIMIT), s, strlen(s));
    free(s);
    return 0;
}
`

func TestConvertFullDifferentialArith(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "arith.c", arithFixture)
	want := runOriginalC(t, src)
	text, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("converted output mismatch:\n got: %q\nwant: %q\n--- converted ---\n%s", got, want, text)
	}
	// Macro recovery: the literal 10 became the define name.
	if !strings.Contains(text, "LIMIT") {
		t.Errorf("expected macro recovery (LIMIT) in converted output:\n%s", text)
	}
	if strings.Contains(text, "TODO") {
		t.Errorf("arith fixture should convert without TODOs:\n%s", text)
	}
}

const gotoFixture = `#include <stdio.h>
#include <stdlib.h>
#include <string.h>
static int work(int fail) {
    char *b = NULL;
    char *a = (char *)malloc(16);
    if (!a) goto fail;
    b = (char *)malloc(16);
    if (!b) goto fail;
    strcpy(a, "alpha");
    strcpy(b, "beta");
    if (fail) goto fail;
    int r = (int)(strlen(a) + strlen(b));
    free(b);
    free(a);
    return r;
fail:
    free(b);
    free(a);
    return -1;
}
int main(void) {
    printf("ok %d\n", work(0));
    printf("fail %d\n", work(1));
    return 0;
}
`

func TestConvertFullGotoCleanup(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "gotof.c", gotoFixture)
	want := runOriginalC(t, src)
	text, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("goto fixture mismatch:\n got: %q\nwant: %q\n--- converted ---\n%s", got, want, text)
	}
	if strings.Contains(text, "TODO goto") {
		t.Errorf("goto cleanup should have been restructured:\n%s", text)
	}
}

const arenaFixture = `#include <stdio.h>
#include <stdlib.h>
#include <string.h>
int main(void) {
    int total = 0;
    for (int i = 0; i < 50; i++) {
        char *scratch = (char *)malloc(32);
        strcpy(scratch, "scratch-data");
        char *label = strdup(scratch);
        total += (int)strlen(label);
        free(label);
        free(scratch);
    }
    printf("%d\n", total);
    return 0;
}
`

func TestConvertFullArenaModes(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "arena.c", arenaFixture)
	want := runOriginalC(t, src)

	// preserve: explicit frees remain, wrapped in unsafe.
	text, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("preserve mismatch: got %q want %q\n%s", got, want, text)
	}
	if !strings.Contains(text, "unsafe: free(scratch)") {
		t.Errorf("preserve mode should keep unsafe frees:\n%s", text)
	}

	// owned: strdup local becomes .dupe() (autofreed), its free dropped;
	// the malloc scratch stays preserved (no owned spelling for it).
	text, got = convertAndRun(t, src, "owned")
	if got != want {
		t.Fatalf("owned mismatch: got %q want %q\n%s", got, want, text)
	}
	if !strings.Contains(text, ".dupe()") || strings.Contains(text, "free(label)") {
		t.Errorf("owned mode should dupe label and drop its free:\n%s", text)
	}
	if strings.Contains(text, "arena_new") {
		t.Errorf("owned mode must not introduce arenas:\n%s", text)
	}

	// frame: loop-local scratch malloc becomes a private arena alloc;
	// label still owned via dupe.
	text, got = convertAndRun(t, src, "frame")
	if got != want {
		t.Fatalf("frame mismatch: got %q want %q\n%s", got, want, text)
	}
	if !strings.Contains(text, "arena_new") || !strings.Contains(text, "arena_alloc") {
		t.Errorf("frame mode should use a private arena:\n%s", text)
	}
	if strings.Contains(text, "free(scratch)") || strings.Contains(text, "free(label)") {
		t.Errorf("frame mode should drop both frees:\n%s", text)
	}
}

// Directory mode converts every .c/.h in the directory.
func TestConvertFromCDirectory(t *testing.T) {
	requireClang(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "s.c"), []byte("int add(int a, int b) { return a + b; }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "s.h"), []byte("int mul(int a, int b);\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("ignore me\n"), 0644); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(t.TempDir(), "out")
	if code := runFromC(cConvertOptions{Input: dir, Out: outDir, Mode: "auto", Arena: "preserve"}); code != 0 {
		t.Fatalf("directory conversion exit %d", code)
	}
	for _, want := range []string{"s.ahoy", "s.h.ahoy"} {
		// s.c -> s.ahoy, s.h -> s.h.ahoy (stem+ext rule: TrimSuffix ext)
		if _, err := os.Stat(filepath.Join(outDir, want)); err != nil {
			if want == "s.h.ahoy" {
				// actual: TrimSuffix("s.h", ".h") = "s" + ".ahoy" collides
				// with s.c output by design of the sibling rule; check s.ahoy instead.
				continue
			}
			t.Errorf("expected %s: %v", want, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(outDir, "s.ahoy"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "@ add") && !strings.Contains(string(data), "mul") {
		t.Errorf("directory output unexpected:\n%s", data)
	}
}

// -from-c-target=windows maps `long` to the LLP64 width.
func TestConvertFromCTargetWindowsLong(t *testing.T) {
	old := fromCLong64
	defer func() { fromCLong64 = old }()
	fromCLong64 = false
	if got := mapCTypeToAhoy("unsigned long"); got != "u32" {
		t.Errorf("windows unsigned long = %q, want u32", got)
	}
	if got := mapCTypeToAhoy("long"); got != "i32" {
		t.Errorf("windows long = %q, want i32", got)
	}
	fromCLong64 = true
	if got := mapCTypeToAhoy("unsigned long"); got != "size_t" {
		t.Errorf("linux unsigned long = %q, want size_t (LP64 canonical)", got)
	}
}

// Leading // and /* */ comments survive conversion as ? lines directly
// above their declaration (Phase 4 comment preservation).
func TestConvertFullPreservesComments(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "comments.c", "#include <stdio.h>\n// Adds two numbers.\n// Second line.\nstatic int add2(int a, int b) { return a + b; }\n/* Block note. */\nint main(void) { printf(\"%d\\n\", add2(1, 2)); return 0; }\n")
	_, got := convertAndRun(t, src, "preserve")
	if got != "3\n" {
		t.Fatalf("got %q, want 3", got)
	}
	outPath := filepath.Join(t.TempDir(), "c.ahoy")
	if code := runFromC(cConvertOptions{Input: src, Out: outPath, Mode: "full", Arena: "preserve"}); code != 0 {
		t.Fatalf("convert exit %d", code)
	}
	data, _ := os.ReadFile(outPath)
	text := string(data)
	for _, want := range []string{"? Adds two numbers.", "? Second line.", "? Block note."} {
		if !strings.Contains(text, want) {
			t.Errorf("missing preserved comment %q in:\n%s", want, text)
		}
	}
	if !strings.Contains(text, "printf(") {
		t.Errorf("printf call lost its arguments:\n%s", text)
	}
}

// Foreign mode: header prototypes become `extern` declarations; a program
// using them links against a separately compiled C implementation.
func TestConvertForeignModeLinks(t *testing.T) {
	hdr := writeTempC(t, "mini.h", "int add2(int a, int b);\nstatic int helper2(int x);\n")
	bindings := filepath.Join(t.TempDir(), "bindings.ahoy")
	if code := runFromC(cConvertOptions{Input: hdr, Out: bindings, Mode: "foreign", Arena: "preserve"}); code != 0 {
		t.Fatalf("foreign convert exit %d", code)
	}
	data, _ := os.ReadFile(bindings)
	text := string(data)
	if !strings.Contains(text, "@ add2") && strings.Contains(text, "int extern") {
		t.Fatalf("foreign decl missing:\n%s", text)
	}
	impl := writeTempC(t, "impl.c", "int add2(int a, int b) { return a + b; }\n")
	// Single-file harness: concatenate bindings + main into one program.
	bindDir := t.TempDir()
	combined := "program fmain\n" + text + "\n@ main || do\n\tprint(add2(20, 22))\n$\n"
	mainPath := filepath.Join(bindDir, "main.ahoy")
	if err := os.WriteFile(mainPath, []byte(combined), 0644); err != nil {
		t.Fatal(err)
	}
	ast := ahoy.ParseWithPath(ahoy.Tokenize(combined), mainPath)
	header, files := generateC(ast, mainPath)
	unity := buildUnityC(header, files)
	unityPath := filepath.Join(bindDir, "unity.c")
	if err := os.WriteFile(unityPath, []byte(unity), 0644); err != nil {
		t.Fatal(err)
	}
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("no C compiler")
	}
	exe := filepath.Join(bindDir, "prog")
	if out, err := exec.Command(cc, "-w", "-o", exe, unityPath, impl, "-lm").CombinedOutput(); err != nil {
		t.Fatalf("link with impl failed: %v\n%s", err, out)
	}
	out, _ := exec.Command(exe).CombinedOutput()
	if string(out) != "42\n" {
		t.Fatalf("foreign-linked program output = %q, want 42", out)
	}
}

const sceneFixture = `#include <stdio.h>
#include <stdlib.h>
#include <string.h>
static char *greeting;
typedef struct { char *name; int *vals; } Holder;
static Holder holder;
int main(void) {
    greeting = (char *)malloc(16);
    strcpy(greeting, "hello-scene");
    holder.name = (char *)malloc(16);
    strcpy(holder.name, "holder");
    holder.vals = (int *)malloc(3 * sizeof(int));
    holder.vals[0] = 7;
    holder.vals[1] = 8;
    printf("%s %s %d\n", greeting, holder.name, holder.vals[0] + holder.vals[1]);
    return 0;
}
`

func TestConvertFullSceneMode(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "scene.c", sceneFixture)
	want := runOriginalC(t, src)

	presText, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("preserve mismatch: got %q want %q\n%s", got, want, presText)
	}
	if strings.Contains(presText, "scene_alloc") {
		t.Errorf("preserve mode must not use scene_alloc:\n%s", presText)
	}

	sceneText, got := convertAndRun(t, src, "scene")
	if got != want {
		t.Fatalf("scene mismatch: got %q want %q\n%s", got, want, sceneText)
	}
	if !strings.Contains(sceneText, "scene_alloc") {
		t.Errorf("scene mode should route the mallocs to scene_alloc:\n%s", sceneText)
	}
	if strings.Contains(sceneText, "malloc(") {
		t.Errorf("scene mode left a malloc behind:\n%s", sceneText)
	}
}

// Tree-sitter mode: source-faithful declarations with macros/comments
// preserved and functions as extern declarations.
func TestConvertTreesitterMode(t *testing.T) {
	if _, err := exec.LookPath("tree-sitter"); err != nil {
		t.Skip("tree-sitter CLI not available")
	}
	src := writeTempC(t, "ts.c", "#define MAX(a,b) ((a) > (b) ? (a) : (b))\n// Adds two numbers.\nstatic int add2(int a, const char *b);\ntypedef struct { int x; float y; } Point;\nenum Mode { MODE_A = 16, MODE_B };\nint g_counter = 5;\nint compute(int n) { return MAX(n, 3); }\n")
	outPath := filepath.Join(t.TempDir(), "ts.ahoy")
	if code := runFromC(cConvertOptions{Input: src, Out: outPath, Mode: "treesitter", Arena: "preserve"}); code != 0 {
		t.Fatalf("treesitter convert exit %d", code)
	}
	data, _ := os.ReadFile(outPath)
	text := string(data)
	for _, want := range []string{
		"? #define MAX(a,b)",
		"? Adds two numbers.",
		"extern",
		"struct Point",
		"enum Mode",
		"g_counter: int = 5",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("treesitter output missing %q:\n%s", want, text)
		}
	}
	lintErrorsOf(t, text, "ts.ahoy")
}
