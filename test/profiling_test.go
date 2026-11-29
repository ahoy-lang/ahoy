package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestCPUProfileFlag verifies the opt-in -profile path: gcc -pg build, run,
// and a gprof flat report naming the hot Ahoy function. Skips on machines
// without gcc/gprof.
func TestCPUProfileFlag(t *testing.T) {
	if _, err := exec.LookPath("gcc"); err != nil {
		t.Skip("gcc not installed")
	}
	if _, err := exec.LookPath("gprof"); err != nil {
		t.Skip("gprof not installed")
	}
	compiler := testCompilerPath(t)
	if abs, err := filepath.Abs(compiler); err == nil {
		compiler = abs
	}
	dir := t.TempDir()
	src := `program profile_case

@ busy |n:int| int do
	total: 0
	loop i:0 to n do
		total = total + (i * 3) % 7
	$
	return total
$

@ main || do
	total: 0
	loop r:0 to 8 do
		total = total + busy(1200000)
	$
	print(total)
$
`
	path := filepath.Join(dir, "profile_case.ahoy")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(compiler, "-f", path, "-profile", "-profile-top", "8")
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("-profile failed: %v\n%s", err, out.String())
	}
	text := out.String()
	if !strings.Contains(text, "CPU profile (gprof flat") {
		t.Fatalf("missing profile header:\n%s", text)
	}
	if !strings.Contains(text, "busy") {
		t.Fatalf("profile did not name the hot Ahoy function:\n%s", text)
	}
	if _, err := os.Stat(filepath.Join(dir, "output", "profile_case.gprof.txt")); err != nil {
		t.Fatalf("full gprof report missing: %v", err)
	}
}
