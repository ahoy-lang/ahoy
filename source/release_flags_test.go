package main

import (
	"runtime"
	"testing"
)

func TestReleaseArchArgs(t *testing.T) {
	t.Setenv("AHOY_LTO", "")
	t.Setenv("AHOY_MARCH", "none")
	if got := releaseArchArgs(); len(got) != 0 {
		t.Fatalf("LTO must be opt-in (default should return no flags), got %v", got)
	}
	t.Setenv("AHOY_LTO", "0")
	if got := releaseArchArgs(); len(got) != 0 {
		t.Fatalf("opt-out should return no flags, got %v", got)
	}

	t.Setenv("AHOY_LTO", "1")
	t.Setenv("AHOY_MARCH", "x86-64-v3")
	got := releaseArchArgs()
	hasLTO := false
	hasMarch := false
	for _, f := range got {
		if f == "-flto=auto" {
			hasLTO = true
		}
		if f == "-march=x86-64-v3" {
			hasMarch = true
		}
	}
	if !hasLTO {
		t.Fatalf("AHOY_LTO=1 should enable -flto=auto, got %v", got)
	}
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" && !hasMarch {
		t.Fatalf("AHOY_MARCH should be forwarded, got %v", got)
	}
}
