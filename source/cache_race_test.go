package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// TestBuildCacheConcurrentLoad guards the -cache directory-loading path. The
// package manager parses files on several goroutines; cache lookups and
// writes must use the same lock or Go's map runtime can panic with
// "concurrent map read and map write".
func TestBuildCacheConcurrentLoad(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 24; i++ {
		path := filepath.Join(dir, fmt.Sprintf("file%d.ahoy", i))
		src := fmt.Sprintf("program cache_race\n@ f%d || do\n  print(%d)\n$\n", i, i)
		if err := os.WriteFile(path, []byte(src), 0644); err != nil {
			t.Fatal(err)
		}
	}

	InitBuildCache(true)
	GetBuildCache().CacheDir = t.TempDir()
	GetBuildCache().SetProgramName("cache_race")
	t.Cleanup(func() {
		GetBuildCache().Clear()
		InitBuildCache(false)
	})

	pm := NewPackageManager(dir)
	pm.ValidateOnLoad = false
	var wg sync.WaitGroup
	for round := 0; round < 6; round++ {
		for i := 0; i < 24; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				path := filepath.Join(dir, fmt.Sprintf("file%d.ahoy", i))
				if _, err := pm.LoadFile(path); err != nil {
					t.Errorf("LoadFile(%s): %v", path, err)
				}
			}(i)
		}
	}
	wg.Wait()
}
