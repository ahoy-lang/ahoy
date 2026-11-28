package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The debug backend must be shipped for Windows too: ahoy -r uses the
// embedded TCC when no system compiler is installed, and isTCCValid used to
// reject the cache because tcc/windows/tcc.exe was missing.
func TestEmbeddedWindowsTCCAssets(t *testing.T) {
	for _, name := range []string{
		"tcc/windows/tcc.exe",
		"tcc/windows/x86_64-win32-tcc.exe",
	} {
		data, err := embeddedTCC.ReadFile(name)
		if err != nil {
			t.Fatalf("embedded asset %s missing: %v", name, err)
		}
		if len(data) < 2 || string(data[:2]) != "MZ" {
			t.Errorf("%s is not a Windows PE executable (bad magic)", name)
		}
	}
	for _, name := range []string{
		"tcc/windows/lib/libtcc1-32.a",
		"tcc/windows/lib/libtcc1-64.a",
	} {
		data, err := embeddedTCC.ReadFile(name)
		if err != nil {
			t.Fatalf("embedded asset %s missing: %v", name, err)
		}
		if !strings.HasPrefix(string(data), "!<arch>\n") {
			t.Errorf("%s is not an ar archive", name)
		}
	}
	// Headers and import definitions must still be embedded so -B works.
	if _, err := embeddedTCC.ReadFile("tcc/windows/include/stdio.h"); err != nil {
		t.Fatalf("embedded Windows header missing: %v", err)
	}
	if _, err := embeddedTCC.ReadFile("tcc/windows/lib/msvcrt.def"); err != nil {
		t.Fatalf("embedded Windows import definition missing: %v", err)
	}
}

func TestExtractTCCIncludesExecutables(t *testing.T) {
	dir := t.TempDir()
	if err := extractTCC(embeddedTCC, dir); err != nil {
		t.Fatal(err)
	}
	if !isTCCValid(dir) {
		t.Fatalf("extracted TCC is not valid for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	exe := filepath.Join(dir, "windows", "tcc.exe")
	fi, err := os.Stat(exe)
	if err != nil {
		t.Fatalf("tcc.exe not extracted: %v", err)
	}
	if runtime.GOOS != "windows" && fi.Mode()&0111 == 0 {
		t.Errorf("tcc.exe extracted without executable bit: %v", fi.Mode())
	}
}
