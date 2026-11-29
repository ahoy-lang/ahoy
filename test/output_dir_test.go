package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Parallel target exports must be able to keep their generated C/header files
// apart. The executable remains in build/<target>, while -output-dir owns all
// generated sources.
func TestTargetBuildHonorsOutputDir(t *testing.T) {
	compiler := testCompilerPath(t)
	compiler, err := filepath.Abs(compiler)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "isolated.ahoy")
	if err := os.WriteFile(src, []byte(`program isolated
@ main || do
	print("isolated")
$
`), 0o644); err != nil {
		t.Fatal(err)
	}
	generated := filepath.Join(dir, "generated")
	cmd := exec.Command(compiler, "-f", src, "-target", "linux", "-release", "-single-tu", "-output-dir", generated)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("target build failed: %v\n%s", err, out)
	}
	for _, name := range []string{"main.h", "main.c", "isolated-linux.c"} {
		if _, err := os.Stat(filepath.Join(generated, name)); err != nil {
			t.Errorf("generated file %s was not written under -output-dir: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "output", "main.h")); !os.IsNotExist(err) {
		t.Errorf("build unexpectedly wrote shared output/main.h (err=%v)", err)
	}
	exe := filepath.Join(dir, "build", "linux", "isolated")
	out, err := exec.Command(exe).CombinedOutput()
	if err != nil {
		t.Fatalf("run target executable: %v\n%s", err, out)
	}
	if strings.TrimSpace(string(out)) != "isolated" {
		t.Fatalf("unexpected target output: %q", out)
	}
}
