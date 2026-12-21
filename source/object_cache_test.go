package main

import (
	"fmt"
	"os"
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
