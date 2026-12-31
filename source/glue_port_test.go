package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"ahoy"
)

// TestGluePortDifferential proves the glue helpers in
// atoy/engine/glue_port.ahoy behave identically to the C bodies they
// replaced in glue.h (copied verbatim below). The port is idiomatic
// Ahoy now: part of `program ahoy_engine` (picked up by directory
// imports, no explicit import), built on stdlib primitives
// (path_ends_with, fs_read_text, prefix, from_code), with the hash
// promoted to the stdlib as str_hash. Two documented divergences from
// C are not exercised here: append_char appends a codepoint (C: one
// byte; identical below 128) and backspace drops a codepoint (C: one
// byte). ahoy_str_is_cont/snap were deleted with no replacement.

const gluePortCReference = `#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <stdint.h>

static int ahoy_path_ends_with(const char* path, const char* suffix) {
    if (path == NULL || suffix == NULL) return 0;
    size_t lp = strlen(path), ls = strlen(suffix);
    if (ls > lp) return 0;
    return strcmp(path + (lp - ls), suffix) == 0;
}

static int ahoy_str_hash(const char* s) {
    unsigned int h = 2166136261u;
    if (!s) return 0;
    while (*s) {
        h ^= (unsigned char)*s++;
        h *= 16777619u;
    }
    return (int)(h & 0x7fffffffu);
}

static char* ahoy_str_append_char(const char* text, int ch) {
    const char* base = text ? text : "";
    size_t n = strlen(base);
    char* out = (char*)malloc(n + 2);
    memcpy(out, base, n);
    out[n] = (char)ch;
    out[n + 1] = '\0';
    return out;
}

static char* ahoy_str_backspace(const char* text) {
    const char* base = text ? text : "";
    size_t n = strlen(base);
    if (n == 0) return strdup("");
    char* out = (char*)malloc(n);
    memcpy(out, base, n - 1);
    out[n - 1] = '\0';
    return out;
}

static int ahoy_str_is_cont(const char* s, size_t i) {
    return ((unsigned char)s[i] & 0xC0) == 0x80;
}
static size_t ahoy_str_snap(const char* s, size_t n, size_t pos) {
    while (pos > 0 && pos < n && ahoy_str_is_cont(s, pos)) pos--;
    if (pos > n) pos = n;
    return pos;
}

static const char* ahoy_read_quiet(const char* path) {
    static char buf[512];
    FILE *f = NULL;
    size_t n = 0;
    if (path == NULL || path[0] == '\0') return "";
    f = fopen(path, "rb");
    if (!f) return "";
    n = fread(buf, 1, sizeof(buf) - 1, f);
    fclose(f);
    buf[n] = '\0';
    while (n > 0) {
        char c = buf[n-1];
        if (c != '\n' && c != '\r' && c != ' ' && c != '\t') break;
        buf[n-1] = '\0';
        n--;
    }
    return buf;
}

int main(void) {
    const char *inpath = getenv("GLUE_PORT_IN");
    printf("%d\n", ahoy_path_ends_with("assets/scene.pak", ".pak"));
    printf("%d\n", ahoy_path_ends_with("assets/scene.pak", ".png"));
    printf("%d\n", ahoy_path_ends_with("a", "abc"));
    printf("%d\n", ahoy_str_hash("hello"));
    printf("%d\n", ahoy_str_hash(""));
    printf("%d\n", ahoy_str_hash("scene:name:42"));
    char *a = ahoy_str_append_char("abc", 'd');
    printf("%s\n%zu\n", a, strlen(a));
    char *b = ahoy_str_backspace("abcd");
    printf("%s\n%zu\n", b, strlen(b));
    char *e = ahoy_str_backspace("");
    printf("%zu\n", strlen(e));
    const char *s2 = "a\xc3\xa9" "b";
    printf("%zu\n", strlen(s2));
    const char *q = ahoy_read_quiet(inpath);
    printf("%s\n%zu\n", q, strlen(q));
    const char *missing = ahoy_read_quiet("/nonexistent/glue_port_missing.txt");
    printf("%zu\n", strlen(missing));
    return 0;
}
`

const gluePortHarness = `
@ main || do
  inpath: string = getenv("GLUE_PORT_IN")
  print(ahoy_path_ends_with("assets/scene.pak", ".pak"))
  print(ahoy_path_ends_with("assets/scene.pak", ".png"))
  print(ahoy_path_ends_with("a", "abc"))
  print(str_hash("hello"))
  print(str_hash(""))
  print(str_hash("scene:name:42"))
  a: string = ahoy_str_append_char("abc", 100)
  print(a)
  print(length(a))
  b: string = ahoy_str_backspace("abcd")
  print(b)
  print(length(b))
  e: string = ahoy_str_backspace("")
  print(length(e))
  s2: string = "aéb"
  print(s2.byte_len())
  q: string = ahoy_read_quiet(inpath)
  print(q)
  print(length(q))
  missing: string = ahoy_read_quiet("/nonexistent/glue_port_missing.txt")
  print(length(missing))
$
`

func TestGluePortDifferential(t *testing.T) {
	// Locate the port file (atoy/engine/glue_port.ahoy).
	var portPath string
	for _, cand := range []string{
		"../atoy/engine/glue_port.ahoy",
		"../../atoy/engine/glue_port.ahoy",
	} {
		if _, err := os.Stat(cand); err == nil {
			portPath = cand
			break
		}
	}
	if portPath == "" {
		t.Skip("glue_port.ahoy not found in this checkout")
	}
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("no C compiler available")
	}
	dir := t.TempDir()
	inPath := filepath.Join(dir, "in.txt")
	os.WriteFile(inPath, []byte("hello\n world  \n\n"), 0644)

	// C reference.
	refSrc := filepath.Join(dir, "ref.c")
	os.WriteFile(refSrc, []byte(gluePortCReference), 0644)
	refExe := filepath.Join(dir, "ref")
	if out, err := exec.Command(cc, "-w", "-o", refExe, refSrc, "-lm").CombinedOutput(); err != nil {
		t.Fatalf("ref compile: %v\n%s", err, out)
	}
	runRef := exec.Command(refExe)
	runRef.Env = append(os.Environ(), "GLUE_PORT_IN="+inPath)
	refBytes, _ := runRef.CombinedOutput()

	// Ahoy port harness.
	portText, err := os.ReadFile(portPath)
	if err != nil {
		t.Fatal(err)
	}
	portStr := string(portText)

	// The port must stay idiomatic Ahoy: it is part of the engine
	// program and built on stdlib primitives, so no C spellings
	// (malloc/memcpy/strdup/size_t/raw-pointer returns) may creep back.
	for _, cism := range []string{"malloc", "memcpy", "strdup", "size_t", "ptr_u8", "ptr_set", "u8 *", "import \""} {
		if strings.Contains(portStr, cism) {
			t.Fatalf("glue_port.ahoy contains C-ism %q; use the stdlib Ahoy spelling", cism)
		}
	}
	if !strings.HasPrefix(portStr, "program ahoy_engine") {
		t.Fatalf("glue_port.ahoy must start with `program ahoy_engine` so directory imports pick it up")
	}

	// Lint the port standalone: every name it calls must resolve
	// (stdlib builtins included) with no C headers imported.
	{
		toks := ahoy.Tokenize(portStr)
		past := ahoy.ParseWithPath(toks, portPath)
		names := ahoy.DeclaredNames(past)
		_, errs := ahoy.ParseLintWithPathInProgram(toks, portPath, names, nil)
		if msgs := fatalMessages(errs); len(msgs) > 0 {
			t.Fatalf("glue_port.ahoy does not lint clean: %v", msgs)
		}
	}

	// Embed the port bodies (without its program header) in the test program.
	body := portStr
	if nl := strings.IndexByte(body, '\n'); nl >= 0 {
		body = body[nl+1:]
	}
	hd := t.TempDir()
	src := "program glueporttest\n\n" + body + gluePortHarness
	srcPath := filepath.Join(hd, "main.ahoy")
	os.WriteFile(srcPath, []byte(src), 0644)
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), srcPath)
	header, files := generateC(ast, srcPath)
	unity := buildUnityC(header, files)
	// runGeneratedC does not set env; write a tiny runner instead.
	cPath := filepath.Join(hd, "main.c")
	os.WriteFile(cPath, []byte(unity), 0644)
	exe := filepath.Join(hd, "main")
	if out, err := exec.Command(cc, "-w", "-o", exe, cPath, "-lm").CombinedOutput(); err != nil {
		t.Fatalf("port compile: %v\n%s", err, out)
	}
	run := exec.Command(exe)
	run.Env = append(os.Environ(), "GLUE_PORT_IN="+inPath)
	gotBytes, _ := run.CombinedOutput()

	if string(gotBytes) != string(refBytes) {
		t.Fatalf("glue port mismatch:\n got: %q\nwant: %q", string(gotBytes), string(refBytes))
	}
	if !strings.Contains(string(gotBytes), "hello") {
		t.Fatalf("unexpected output shape: %q", string(gotBytes))
	}
}
