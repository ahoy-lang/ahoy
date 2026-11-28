package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFastRunFlagsRejectRaceBuilds(t *testing.T) {
	base := fastRunFlags{Inc: true, Run: true}
	if !base.eligible() {
		t.Fatal("ordinary cached run should be eligible")
	}
	base.Race = true
	if base.eligible() {
		t.Fatal("race build must not reuse a non-race cached executable")
	}
}

func TestFastRunStampsDetectContentChangeWithSameMtimeAndSize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "input.ahoy")
	if err := os.WriteFile(path, []byte("print(\"one\")\n"), 0644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stamp := fastRunFileStamp{
		Path:     path,
		ModTime:  info.ModTime().UnixNano(),
		Size:     info.Size(),
		Checksum: computeChecksum("print(\"one\")\n"),
	}
	if !fastRunStampsMatch([]fastRunFileStamp{stamp}) {
		t.Fatal("unchanged file must match its stamp")
	}
	if err := os.WriteFile(path, []byte("print(\"two\")\n"), 0644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Unix(0, stamp.ModTime)
	if err := os.Chtimes(path, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if fastRunStampsMatch([]fastRunFileStamp{stamp}) {
		t.Fatal("same-size, same-mtime edit must not match a cached executable")
	}
}

func TestShowLeaksDebugSelectsSanitizerCompiler(t *testing.T) {
	if _, err := os.Stat("/usr/bin/gcc"); err != nil {
		t.Skip("gcc not available")
	}
	compiler, args, _, err := findCompiler(false, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(filepath.Base(compiler), "tcc") {
		t.Fatalf("-show_leaks selected TCC: %s", compiler)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "-fsanitize=address") {
		t.Fatalf("-show_leaks args lack AddressSanitizer: %s", joined)
	}
}

func TestDebugInfoSelectsDWARFCompiler(t *testing.T) {
	old := debugInfo
	debugInfo = true
	defer func() { debugInfo = old }()
	compiler, args, _, err := findCompiler(false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(filepath.Base(compiler), "tcc") {
		t.Fatalf("-debug-info selected TCC: %s", compiler)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"-g", "-O0", "-fno-omit-frame-pointer"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("-debug-info args lack %s: %s", want, joined)
		}
	}
}

func TestEditionDefine(t *testing.T) {
	for edition, want := range map[string]string{
		"legacy":  "AHOY_EDITION_LEGACY",
		"2026-11": "AHOY_EDITION_2026_11",
	} {
		got, err := editionDefine(edition)
		if err != nil || got != want {
			t.Fatalf("editionDefine(%q) = %q, %v; want %q", edition, got, err, want)
		}
	}
	for _, edition := range []string{"", "2026-13", "2026-1", "2030-01", "main"} {
		if _, err := editionDefine(edition); err == nil {
			t.Fatalf("editionDefine(%q) unexpectedly accepted", edition)
		}
	}
}

func TestFastRunOutputHonorsOutputDir(t *testing.T) {
	dir, name := fastRunOutput("games/demo/main.ahoy", "demo", "build/custom")
	if dir != "build/custom" || name != "demo" {
		t.Fatalf("fastRunOutput = %q, %q; want build/custom, demo", dir, name)
	}
	dir, name = fastRunOutput("games/demo/main.ahoy", "", "")
	if dir != "output" || name != "main" {
		t.Fatalf("default fastRunOutput = %q, %q; want output, main", dir, name)
	}
}

func TestFastRunCacheKeyIncludesOutputAndBackendModes(t *testing.T) {
	base := fastRunFlags{SourceFile: "main.ahoy", OutputName: "main", Sea: true}
	key := fastRunCacheKey(base)

	withOutputDir := base
	withOutputDir.OutputDir = "build/other"
	if got := fastRunCacheKey(withOutputDir); got == key {
		t.Fatal("output directory missing from fast-run cache key")
	}

	withTokenPass := base
	withTokenPass.TokenPass = true
	if got := fastRunCacheKey(withTokenPass); got == key {
		t.Fatal("Sea token-pass mode missing from fast-run cache key")
	}

	t.Setenv("AHOY_SEA_SP", "0")
	if got := fastRunCacheKey(base); got == key {
		t.Fatal("Sea backend environment missing from fast-run cache key")
	}
}
