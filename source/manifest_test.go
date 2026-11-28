package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadManifestAndValidate(t *testing.T) {
	dir := t.TempDir()
	dep := filepath.Join(dir, "vendor")
	if err := os.MkdirAll(dep, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"main.ahoy", "util.ahoy"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("program p\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dep, "ahoy.toml"), []byte("[package]\nname = \"mathlib\"\nversion = \"0.2.0\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	manifest := `[package]
name = "p"
version = "0.1.0"
edition = "2026-11"
sources = ["main.ahoy", "util.ahoy"]

[dependencies]
mathlib = "vendor@0.2.0"
`
	if err := os.WriteFile(filepath.Join(dir, "ahoy.toml"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}
	old := currentEdition
	currentEdition = "2026-11"
	defer func() { currentEdition = old }()

	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m == nil || m.Name != "p" || m.Version != "0.1.0" || m.Edition != "2026-11" {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	if len(m.Sources) != 2 || m.Sources[0] != "main.ahoy" {
		t.Fatalf("unexpected sources: %v", m.Sources)
	}
	if m.Dependencies["mathlib"] != "vendor@0.2.0" {
		t.Fatalf("unexpected dependencies: %v", m.Dependencies)
	}
	if err := m.Validate(dir, "p"); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
}

func TestManifestRejectsDependencyVersionMismatch(t *testing.T) {
	dir := t.TempDir()
	dep := filepath.Join(dir, "dep")
	if err := os.MkdirAll(dep, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dep, "ahoy.toml"), []byte("[package]\nname = \"dep\"\nversion = \"0.2.0\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	manifest := `[package]
name = "app"
edition = "2026-11"

[dependencies]
dep = "dep@0.3.0"
`
	if err := os.WriteFile(filepath.Join(dir, "ahoy.toml"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	err = m.Validate(dir, "app")
	if err == nil || !strings.Contains(err.Error(), "does not satisfy 0.3.0") {
		t.Fatalf("expected dependency version mismatch, got %v", err)
	}
}

func TestManifestRejectsEditionMismatchAndMissingDependency(t *testing.T) {
	dir := t.TempDir()
	manifest := `[package]
name = "p"
edition = "2027-05"

[dependencies]
missing = "../does-not-exist"
`
	if err := os.WriteFile(filepath.Join(dir, "ahoy.toml"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}
	old := currentEdition
	currentEdition = "2026-11"
	defer func() { currentEdition = old }()

	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(dir, "p"); err == nil || !strings.Contains(err.Error(), "edition") {
		t.Fatalf("expected edition mismatch, got %v", err)
	}
	m.Edition = "2026-11"
	if err := m.Validate(dir, "p"); err == nil || !strings.Contains(err.Error(), "dependency") {
		t.Fatalf("expected missing dependency error, got %v", err)
	}
}
