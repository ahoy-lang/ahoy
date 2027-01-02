package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestObjectCacheKeyInputs(t *testing.T) {
	base := objectCacheKey("prog", "legacy", "/usr/bin/gcc", []string{"-O0"}, nil, "int f(void){}")
	for name, other := range map[string]string{
		"content": objectCacheKey("prog", "legacy", "/usr/bin/gcc", []string{"-O0"}, nil, "int f(void){return 1;}"),
		"flags":   objectCacheKey("prog", "legacy", "/usr/bin/gcc", []string{"-O3"}, nil, "int f(void){}"),
		"defines": objectCacheKey("prog", "legacy", "/usr/bin/gcc", []string{"-O0"}, []string{"DEMO_SHOT"}, "int f(void){}"),
		"backend": objectCacheKey("prog", "typed-ir", "/usr/bin/gcc", []string{"-O0"}, nil, "int f(void){}"),
		"program": objectCacheKey("other", "legacy", "/usr/bin/gcc", []string{"-O0"}, nil, "int f(void){}"),
	} {
		if other == base {
			t.Errorf("%s change did not invalidate the object key", name)
		}
	}
	if again := objectCacheKey("prog", "legacy", "/usr/bin/gcc", []string{"-O0"}, nil, "int f(void){}"); again != base {
		t.Fatal("object cache key is not deterministic")
	}
}

func TestPruneObjectCacheBoundsEntries(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", base)
	t.Setenv("HOME", base)
	prog, backend := "pruneprog", "legacy"
	root := objectCacheBaseDir(prog, backend)
	keep := make([]string, 0)
	for i := 0; i < 6; i++ {
		key := fmt.Sprintf("keep%d", i)
		keep = append(keep, key)
		if err := os.MkdirAll(objectCacheDir(prog, backend, key), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 20; i++ {
		key := fmt.Sprintf("old%02d", i)
		dir := objectCacheDir(prog, backend, key)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		// Give older entries distinct, increasing mtimes so pruning is deterministic.
		mt := time.Unix(int64(1000+i), 0)
		if err := os.Chtimes(dir, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	pruneObjectCache(prog, backend, keep)
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	// 6 protected + at most 8 extra previous entries.
	if len(entries) > 14 {
		t.Fatalf("object cache not bounded: %d entries", len(entries))
	}
	for _, k := range keep {
		if _, err := os.Stat(objectCacheDir(prog, backend, k)); err != nil {
			t.Fatalf("protected object key %s was pruned: %v", k, err)
		}
	}
}

// Parallel object-cache compile: multiple TUs compile concurrently, link in
// source order, and a second build reuses every unchanged object; editing one
// TU compiles only that unit.
func TestCompileObjectsIncrementallyParallelAndReuse(t *testing.T) {
	gcc, err := exec.LookPath("gcc")
	if err != nil {
		t.Skip("gcc not installed")
	}
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("HOME", cache)
	dir := t.TempDir()
	c1 := filepath.Join(dir, "a.c")
	c2 := filepath.Join(dir, "b.c")
	c3 := filepath.Join(dir, "c.c")
	write := func(path, body string) {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(c1, "int a(void) { return 20; }\n")
	write(c2, "int b(void) { return 20; }\n")
	write(c3, "int a(void); int b(void); int main(void) { return a() + b() - 40; }\n")
	sources := []string{c1, c2, c3}
	exe := filepath.Join(dir, "prog")
	program := fmt.Sprintf("objcache_parallel_%d", time.Now().UnixNano())
	baseArgs := []string{"-O0"}
	extraArgs := []string{"-lm"}
	handled, report, err := compileObjectsIncrementally(gcc, baseArgs, extraArgs, sources, exe, program, "legacy", nil, true)
	if err != nil || !handled {
		t.Fatalf("first compile: handled=%v err=%v", handled, err)
	}
	if len(report.Compiled) != 3 || len(report.Reused) != 0 {
		t.Fatalf("first compile report compiled=%v reused=%v", report.Compiled, report.Reused)
	}
	if _, err := os.Stat(exe); err != nil {
		t.Fatalf("executable missing after link: %v", err)
	}
	handled, report, err = compileObjectsIncrementally(gcc, baseArgs, extraArgs, sources, exe, program, "legacy", nil, true)
	if err != nil || !handled {
		t.Fatalf("second compile: handled=%v err=%v", handled, err)
	}
	if len(report.Compiled) != 0 || len(report.Reused) != 3 {
		t.Fatalf("second compile should reuse all objects: compiled=%v reused=%v", report.Compiled, report.Reused)
	}
	write(c1, "int a(void) { return 21; }\n")
	write(c3, "int a(void); int b(void); int main(void) { return a() + b() - 41; }\n")
	handled, report, err = compileObjectsIncrementally(gcc, baseArgs, extraArgs, sources, exe, program, "legacy", nil, true)
	if err != nil || !handled {
		t.Fatalf("third compile: handled=%v err=%v", handled, err)
	}
	if len(report.Compiled) != 2 || len(report.Reused) != 1 {
		t.Fatalf("edit should compile 2 units and reuse 1: compiled=%v reused=%v", report.Compiled, report.Reused)
	}
	if report.Reused[0] != "b.c" {
		t.Fatalf("unchanged b.c should be reused, got %v", report.Reused)
	}
	if out, err := exec.Command(exe).CombinedOutput(); err != nil {
		t.Fatalf("linked program failed: %v (%s)", err, out)
	}
}
