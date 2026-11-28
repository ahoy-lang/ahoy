package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"ahoy"
)

func TestCHeaderCacheVerifiesContentWhenStampIsPreserved(t *testing.T) {
	bc := NewBuildCache(true)
	bc.CacheDir = t.TempDir()
	path := filepath.Join(t.TempDir(), "api.h")
	if err := os.WriteFile(path, []byte("int before(void);\n"), 0644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	bc.CacheCHeader(path, &ahoy.CHeaderInfo{
		Functions: map[string]*ahoy.CFunction{"before": {Name: "before"}},
	})
	if _, ok := bc.GetCachedCHeader(path); !ok {
		t.Fatal("fresh header cache entry did not hit")
	}

	// Same length and timestamp, different content: size/mtime alone would
	// incorrectly reuse the old signature.
	if err := os.WriteFile(path, []byte("int after_(void);\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if _, ok := bc.GetCachedCHeader(path); ok {
		t.Fatal("stale C header cache entry was served")
	}
}

func TestFastRunFileStampsDetectChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "main.ahoy")
	if err := os.WriteFile(path, []byte("print(1)\n"), 0644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stamp := fastRunFileStamp{Path: path, ModTime: info.ModTime().UnixNano(), Size: info.Size(), Checksum: computeChecksum("print(1)\n")}
	if !fastRunStampsMatch([]fastRunFileStamp{stamp}) {
		t.Fatal("unchanged file did not match")
	}
	if err := os.WriteFile(path, []byte("print(2)\n"), 0644); err != nil {
		t.Fatal(err)
	}
	later := info.ModTime().Add(time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if fastRunStampsMatch([]fastRunFileStamp{stamp}) {
		t.Fatal("changed source did not invalidate fast-run manifest")
	}
}
