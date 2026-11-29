package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSemverSatisfies(t *testing.T) {
	cases := []struct {
		version    string
		constraint string
		want       bool
	}{
		{"0.2.0", "^0.2.0", true},
		{"0.2.9", "^0.2.0", true},
		{"0.3.0", "^0.2.0", false},
		{"1.4.2", "^1.2.0", true},
		{"2.0.0", "^1.2.0", false},
		{"1.2.9", "~1.2.0", true},
		{"1.3.0", "~1.2.0", false},
		{"1.5.0", ">=1.0.0 <2.0.0", true},
		{"2.1.0", ">=1.0.0 <2.0.0", false},
		{"0.2.1", "0.2.1", true},
		{"0.9.9", "*", true},
		{"0.2", "^0.2.0", false},
	}
	for _, tc := range cases {
		if got := semverSatisfies(tc.version, tc.constraint); got != tc.want {
			t.Errorf("semverSatisfies(%q, %q) = %v, want %v", tc.version, tc.constraint, got, tc.want)
		}
	}
}

func TestLockWorkflowFreshStaleAndMismatch(t *testing.T) {
	dir := t.TempDir()
	depDir := filepath.Join(dir, "vendor")
	if err := os.MkdirAll(depDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(depDir, "ahoy.toml"), []byte("[package]\nname = \"mathlib\"\nversion = \"0.2.0\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(depDir, "util.ahoy"), []byte("program mathlib\n@ util || int do\n\treturn 1\n$\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ahoy.toml"), []byte("[package]\nname = \"app\"\nedition = \"2026-11\"\n\n[dependencies]\nmathlib = \"vendor@^0.2.0\"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	manifest, err := LoadManifest(dir)
	if err != nil || manifest == nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	lockPath := filepath.Join(dir, "ahoy.lock")
	lock, err := loadLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateLock(dir, manifest, lock); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("fresh install without lock should fail: %v", err)
	}

	lock, err = resolveLock(dir, manifest)
	if err != nil {
		t.Fatalf("resolveLock: %v", err)
	}
	if lock.Dependencies["mathlib"].Version != "0.2.0" {
		t.Fatalf("resolved wrong version: %+v", lock.Dependencies)
	}
	if err := writeLock(lockPath, lock); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateLock(dir, manifest, loaded); err != nil {
		t.Fatalf("fresh lock rejected: %v", err)
	}

	// Stale content: same path/version but a different source checksum.
	if err := os.WriteFile(filepath.Join(depDir, "util.ahoy"), []byte("program mathlib\n@ util || int do\n\treturn 2\n$\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := validateLock(dir, manifest, loaded); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("stale lock content should fail: %v", err)
	}

	// Version mismatch: lock no longer satisfies the manifest range.
	loaded.Dependencies["mathlib"] = LockedDependency{Path: "vendor", Version: "0.3.0", Checksum: loaded.Dependencies["mathlib"].Checksum}
	if err := validateLock(dir, manifest, loaded); err == nil || !strings.Contains(err.Error(), "does not satisfy") {
		t.Fatalf("version mismatch should fail: %v", err)
	}
}
