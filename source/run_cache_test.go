package main

import (
	"testing"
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
