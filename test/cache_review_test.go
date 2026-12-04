package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runCompilerInDir(t *testing.T, compiler, dir string, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(compiler, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestFastRunCacheRoundTrip(t *testing.T) {
	compiler := testCompilerPath(t)
	absCompiler, err := filepath.Abs(compiler)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cache := filepath.Join(dir, "cache")
	src := filepath.Join(dir, "main.ahoy")
	if err := os.WriteFile(src, []byte("program cachetrip\n@ main || do\n  print(\"cached\")\n$\n"), 0644); err != nil {
		t.Fatal(err)
	}
	env := []string{"XDG_CACHE_HOME=" + cache}

	first, err := runCompilerInDir(t, absCompiler, dir, env, "-f", "main.ahoy", "-cache", "-r")
	if err != nil {
		t.Fatalf("first cached run failed: %v\n%s", err, first)
	}
	second, err := runCompilerInDir(t, absCompiler, dir, env, "-f", "main.ahoy", "-cache", "-r")
	if err != nil {
		t.Fatalf("second cached run failed: %v\n%s", err, second)
	}
	if !strings.Contains(second, "Reused cached build (inputs unchanged)") {
		t.Fatalf("fast-run cache did not reuse the executable:\n%s", second)
	}
	if !strings.Contains(second, "cached") {
		t.Fatalf("cached executable did not run:\n%s", second)
	}
}

func TestCacheInvalidatesCallTarget(t *testing.T) {
	compiler := testCompilerPath(t)
	absCompiler, err := filepath.Abs(compiler)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	env := []string{"XDG_CACHE_HOME=" + filepath.Join(dir, "cache")}
	if err := os.WriteFile(filepath.Join(dir, "main.ahoy"), []byte(`
program cachecall
@ foo || do
  print("foo-entry")
$
@ main || do
  print("main-entry")
$
`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := runCompilerInDir(t, absCompiler, dir, env, "-f", "main.ahoy", "-cache", "-r"); err != nil {
		t.Fatal(err)
	}
	out, err := runCompilerInDir(t, absCompiler, dir, env, "-f", "main.ahoy", "-cache", "-r", "-call", "foo")
	if err != nil {
		t.Fatalf("-call build failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "foo-entry") || strings.Contains(out, "main-entry") {
		t.Fatalf("cached -call ran the wrong entry point:\n%s", out)
	}
	out, err = runCompilerInDir(t, absCompiler, dir, env, "-f", "main.ahoy", "-cache", "-r", "-call", "does_not_exist")
	if err == nil || !strings.Contains(out, "no declared function") {
		t.Fatalf("cached -call accepted an unknown function (err=%v):\n%s", err, out)
	}
}

func TestCacheInvalidatesCheckedArith(t *testing.T) {
	compiler := testCompilerPath(t)
	absCompiler, err := filepath.Abs(compiler)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	env := []string{"XDG_CACHE_HOME=" + filepath.Join(dir, "cache")}
	if err := os.WriteFile(filepath.Join(dir, "main.ahoy"), []byte(`
program cachearith
@ main || do
  a: int = 2147483647
  b: int = 1
  c: int = a + b
  print(c)
$
`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := runCompilerInDir(t, absCompiler, dir, env, "-f", "main.ahoy", "-cache", "-no-run"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCompilerInDir(t, absCompiler, dir, env, "-f", "main.ahoy", "-cache", "-no-run", "-checked-arith"); err != nil {
		t.Fatal(err)
	}
	cfile := filepath.Join(dir, "output", "main_unity.c")
	body, err := os.ReadFile(cfile)
	if err != nil {
		t.Fatalf("reading generated C: %v", err)
	}
	if !strings.Contains(string(body), "ahoy_checked_iadd") {
		t.Fatalf("checked-arith cache ignored the flag; generated C has no checked add:\n%s", body)
	}
}

func TestCacheInvalidatesDebugInfo(t *testing.T) {
	if _, err := exec.LookPath("readelf"); err != nil {
		t.Skip("readelf not available")
	}
	compiler := testCompilerPath(t)
	absCompiler, err := filepath.Abs(compiler)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	env := []string{"XDG_CACHE_HOME=" + filepath.Join(dir, "cache")}
	if err := os.WriteFile(filepath.Join(dir, "main.ahoy"), []byte("program cachedbg\n@ main || do\n  print(\"dbg\")\n$\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := runCompilerInDir(t, absCompiler, dir, env, "-f", "main.ahoy", "-cache", "-no-run"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCompilerInDir(t, absCompiler, dir, env, "-f", "main.ahoy", "-cache", "-no-run", "-debug-info"); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("readelf", "-S", filepath.Join(dir, "output", "main")).CombinedOutput()
	if err != nil {
		t.Fatalf("readelf: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), ".debug_info") {
		t.Fatalf("debug-info cache did not rebuild with DWARF:\n%s", out)
	}
}
