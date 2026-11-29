package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runAhoyInDir(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(compiler, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestRegistryLockWorkflowEndToEnd(t *testing.T) {
	dir := t.TempDir()
	regDir := filepath.Join(dir, "registry")
	pkgDir := filepath.Join(regDir, "util", "1.2.0")
	if err := os.MkdirAll(pkgDir, 0755); err != nil {
		t.Fatal(err)
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(pkgDir, "ahoy.toml"), "[package]\nname = \"util\"\nversion = \"1.2.0\"\n")
	write(filepath.Join(pkgDir, "util.ahoy"), "program util\n@ util || int do\n\treturn 1\n$\n")
	write(filepath.Join(dir, "main.ahoy"), "program app\n@ main || do\n\tprint(\"app\")\n$\n")
	write(filepath.Join(dir, "ahoy.toml"), "[package]\nname = \"app\"\nedition = \"2026-11\"\nsources = [\"main.ahoy\"]\n\n[dependencies]\nutil = \"registry:util@^1.2.0\"\n\n[registry]\nroot = \""+regDir+"\"\n")

	out, err := runAhoyInDir(t, dir, "-f", "main.ahoy", "-lock")
	if err != nil || !strings.Contains(out, "Wrote ") {
		t.Fatalf("registry lock generation failed: %v\n%s", err, out)
	}
	lockBytes, err := os.ReadFile(filepath.Join(dir, "ahoy.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(lockBytes), "source = \"registry\"") ||
		!strings.Contains(string(lockBytes), "registry = \"util\"") {
		t.Fatalf("lock missing registry source:\n%s", lockBytes)
	}
	out, err = runAhoyInDir(t, dir, "-f", "main.ahoy")
	if err != nil {
		t.Fatalf("build with registry lock failed: %v\n%s", err, out)
	}
	write(filepath.Join(pkgDir, "util.ahoy"), "program util\n@ util || int do\n\treturn 2\n$\n")
	out, err = runAhoyInDir(t, dir, "-f", "main.ahoy")
	if err == nil || !strings.Contains(out, "stale") {
		t.Fatalf("mutated registry package should fail: %v\n%s", err, out)
	}
}

func TestLockWorkflowEndToEnd(t *testing.T) {
	dir := t.TempDir()
	depDir := filepath.Join(dir, "vendor")
	if err := os.MkdirAll(depDir, 0755); err != nil {
		t.Fatal(err)
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "main.ahoy"), "program app\n@ main || do\n\tprint(\"app\")\n$\n")
	write(filepath.Join(dir, "ahoy.toml"), "[package]\nname = \"app\"\nedition = \"2026-11\"\nsources = [\"main.ahoy\"]\n\n[dependencies]\nmathlib = \"vendor@^0.2.0\"\n")
	write(filepath.Join(depDir, "ahoy.toml"), "[package]\nname = \"mathlib\"\nversion = \"0.2.0\"\n")
	write(filepath.Join(depDir, "util.ahoy"), "program mathlib\n@ util || int do\n\treturn 1\n$\n")

	// Fresh install: -lock creates a lock and a normal build accepts it.
	out, err := runAhoyInDir(t, dir, "-f", "main.ahoy", "-lock")
	if err != nil || !strings.Contains(out, "Wrote ") {
		t.Fatalf("lock generation failed: %v\n%s", err, out)
	}
	lockBytes, err := os.ReadFile(filepath.Join(dir, "ahoy.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(lockBytes), "version = \"0.2.0\"") || !strings.Contains(string(lockBytes), "checksum =") {
		t.Fatalf("lock missing resolved version/checksum:\n%s", lockBytes)
	}
	out, err = runAhoyInDir(t, dir, "-f", "main.ahoy")
	if err != nil {
		t.Fatalf("build with fresh lock failed: %v\n%s", err, out)
	}

	// Stale lock: changing dependency content must invalidate the build.
	write(filepath.Join(depDir, "util.ahoy"), "program mathlib\n@ util || int do\n\treturn 2\n$\n")
	out, err = runAhoyInDir(t, dir, "-f", "main.ahoy")
	if err == nil || !strings.Contains(out, "stale") {
		t.Fatalf("stale lock should fail: %v\n%s", err, out)
	}

	// Version mismatch: a range the locked/installed version cannot satisfy.
	write(filepath.Join(dir, "ahoy.toml"), "[package]\nname = \"app\"\nedition = \"2026-11\"\nsources = [\"main.ahoy\"]\n\n[dependencies]\nmathlib = \"vendor@^0.3.0\"\n")
	out, err = runAhoyInDir(t, dir, "-f", "main.ahoy")
	if err == nil || !strings.Contains(out, "does not satisfy") {
		t.Fatalf("version mismatch should fail: %v\n%s", err, out)
	}
}
