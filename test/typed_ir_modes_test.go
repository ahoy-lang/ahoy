package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const typedIRSeaProgram = `program sea_mode

@ main || do
    x: int = 6 * 7
    print(x)
$
`

func seaCompilerAvailable(t *testing.T) {
	t.Helper()
	if path := os.Getenv("SEA_BIN"); path != "" {
		if _, err := os.Stat(path); err == nil {
			return
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory to locate sea compiler")
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "ccompiler")); err != nil {
		t.Skip("sea compiler is not installed")
	}
}

func TestTypedIRSeaBackendRuns(t *testing.T) {
	seaCompilerAvailable(t)
	dir := t.TempDir()
	source := filepath.Join(dir, "sea_mode.ahoy")
	if err := os.WriteFile(source, []byte(typedIRSeaProgram), 0o644); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(compiler, "-f", source, "-typed-ir", "-sea", "-r", "-o", "sea_mode", "-output-dir", outDir, "-quiet")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("-typed-ir -sea failed: %v\n%s", err, out)
	}
	if got := programOutput(string(out)); got != "42\n" {
		t.Fatalf("sea output = %q, want 42", got)
	}
}

// TestTypedIRReleaseDefineLowering covers the RELEASE-only `pool.stop()` path
// that previously made `-typed-ir -release` fail on the Bell editor.
func TestTypedIRReleaseDefineLowering(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "release_mode.ahoy")
	if err := os.WriteFile(source, []byte(`program release_mode

@ main || do
    #when RELEASE then
        p: pool = jobs(2)
        p.stop()
        print("release stopped")
    $
    #else
        print("debug")
    $
$
`), 0o644); err != nil {
		t.Fatal(err)
	}
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(compiler, "-f", source, "-typed-ir", "-release", "-r", "-quiet")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("-typed-ir -release failed: %v\n%s", err, out)
	}
	if got := programOutput(string(out)); got != "release stopped\n" {
		t.Fatalf("release output = %q", got)
	}
}

func TestTypedIRWASMBackendRuns(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "wasm_mode.ahoy")
	if err := os.WriteFile(source, []byte(`program wasm_mode

@ main || do
    x: int = 6 * 7
    print(x)
    print("wasm cli")
$
`), 0o644); err != nil {
		t.Fatal(err)
	}
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(compiler, "-f", source, "-typed-ir", "-typed-ir-backend=wasm", "-r", "-quiet")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("-typed-ir-backend=wasm failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "42") || !strings.Contains(string(out), "wasm cli") {
		t.Fatalf("WASM output = %q", out)
	}
}

func TestTypedIRSeaRejectsImportedHeaders(t *testing.T) {
	seaCompilerAvailable(t)
	dir := t.TempDir()
	source := filepath.Join(dir, "sea_import.ahoy")
	if err := os.WriteFile(source, []byte(`program sea_import
import "stdio.h"
@ main || do
    print(1)
$
`), 0o644); err != nil {
		t.Fatal(err)
	}
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(compiler, "-f", source, "-typed-ir", "-sea", "-r", "-quiet")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected an explicit sea incompatibility error:\n%s", out)
	}
	if !strings.Contains(string(out), "-sea cannot parse this program") {
		t.Fatalf("unexpected sea diagnostic: %s", out)
	}
}

func TestTypedIRLLVMBackendRejectsSea(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "llvm_sea.ahoy")
	if err := os.WriteFile(source, []byte(typedIRSeaProgram), 0o644); err != nil {
		t.Fatal(err)
	}
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(compiler, "-f", source, "-typed-ir", "-typed-ir-backend=llvm-ir", "-sea", "-r")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("LLVM backend accepted -sea:\n%s", out)
	}
	if !strings.Contains(string(out), "cannot be combined") {
		t.Fatalf("unexpected diagnostic: %s", out)
	}
}
