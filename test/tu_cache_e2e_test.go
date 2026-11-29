package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestPerTUCachedIncrementalRebuild checks that a one-file edit regenerates
// only that source file's translation unit while untouched TUs are reused.
func objectCacheField(out, field string) []string {
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "object cache:") {
			continue
		}
		marker := field + "=["
		start := strings.Index(line, marker)
		if start < 0 {
			continue
		}
		rest := line[start+len(marker):]
		end := strings.Index(rest, "]")
		if end < 0 {
			continue
		}
		values := strings.Fields(rest[:end])
		sort.Strings(values)
		return values
	}
	return nil
}

func sameNames(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// TestObjectCacheIncrementalRebuild checks that an unchanged translation unit
// skips C compilation on a one-file edit.
func TestObjectCacheIncrementalRebuild(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.ahoy")
	helperPath := filepath.Join(dir, "helper.ahoy")
	if err := os.WriteFile(mainPath, []byte(`program p
import "./helper.ahoy"
@ main || do
    v: int = helper_value()
    print(v)
$
`), 0o644); err != nil {
		t.Fatal(err)
	}
	writeHelper := func(value string) error {
		return os.WriteFile(helperPath, []byte("program p\n@ helper_value || int do\n    return "+value+"\n$\n"), 0o644)
	}
	if err := writeHelper("41"); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	build := func() string {
		t.Helper()
		cmd := exec.Command(compiler, "-f", mainPath, "-cache", "-debug-info", "-r", "-output-dir", outDir)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "AHOY_CODEGEN_TRACE=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("build failed: %v\n%s", err, out)
		}
		return string(out)
	}
	cold := build()
	if got := objectCacheField(cold, "compiled"); !sameNames(got, []string{"main.c", "main_helper.c", "main_main.c"}) {
		t.Fatalf("cold object cache compiled %v:\n%s", got, cold)
	}
	if err := writeHelper("42"); err != nil {
		t.Fatal(err)
	}
	incremental := build()
	if got := objectCacheField(incremental, "compiled"); !sameNames(got, []string{"main_helper.c"}) {
		t.Fatalf("incremental build compiled %v:\n%s", got, incremental)
	}
	if got := objectCacheField(incremental, "reused"); !sameNames(got, []string{"main.c", "main_main.c"}) {
		t.Fatalf("incremental build reused %v:\n%s", got, incremental)
	}
	if got := programOutput(incremental); got != "42\n" {
		t.Fatalf("output = %q", got)
	}
}

func TestPerTUCachedIncrementalRebuild(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.ahoy")
	helperPath := filepath.Join(dir, "helper.ahoy")
	if err := os.WriteFile(mainPath, []byte(`program p
import "./helper.ahoy"
@ main || do
    v: int = helper_value()
    print(v)
$
`), 0o644); err != nil {
		t.Fatal(err)
	}
	writeHelper := func(value string) error {
		return os.WriteFile(helperPath, []byte("program p\n@ helper_value || int do\n    return "+value+"\n$\n"), 0o644)
	}
	if err := writeHelper("41"); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	build := func() string {
		t.Helper()
		cmd := exec.Command(compiler, "-f", mainPath, "-cache", "-r", "-output-dir", outDir)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "AHOY_CODEGEN_TRACE=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("build failed: %v\n%s", err, out)
		}
		return string(out)
	}

	cold := build()
	if !strings.Contains(cold, "regenerated=[main.c main.h main_helper.c main_main.c]") {
		t.Fatalf("cold build did not populate every TU cache entry:\n%s", cold)
	}
	if got := programOutput(cold); got != "41\n" {
		t.Fatalf("cold output = %q", got)
	}

	if err := writeHelper("42"); err != nil {
		t.Fatal(err)
	}
	incremental := build()
	if !strings.Contains(incremental, "reused=[main_main.c] regenerated=[main.c main.h main_helper.c]") {
		t.Fatalf("one-file edit did not reuse the unchanged TU:\n%s", incremental)
	}
	if got := programOutput(incremental); got != "42\n" {
		t.Fatalf("incremental output = %q", got)
	}

	// A third identical build is served by the whole-program generated-C cache
	// and skips every per-file step.
	warm := build()
	if !strings.Contains(warm, "Reused cached C") && !strings.Contains(warm, "Reused cached build") {
		t.Fatalf("unchanged rebuild did not hit a cache:\n%s", warm)
	}
}
