package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Debugger integration: a -debug-info build must expose Ahoy-level function
// names, source file/line mappings, and inspectable locals to gdb in batch
// mode. This checks the real gdb binary against a real compiled program, not
// just the presence of DWARF sections.
const gdbProbeSource = `program gdbprobe
@ compute |xs:array[int]| int do
    total: int = 0
    loop i:0 to xs.length do
        total = total + xs[i]
    $
    return total
$

@ main || do
    xs: array[int] = [10, 20, 30]
    answer: int = compute(xs)
    print(answer)
$
`

func TestGdbDebugInfoIntegration(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("gdb batch integration test is Linux-only")
	}
	gdb, err := exec.LookPath("gdb")
	if err != nil {
		t.Skipf("gdb unavailable: %v", err)
	}
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	source := filepath.Join(dir, "gdbprobe.ahoy")
	if err := os.WriteFile(source, []byte(gdbProbeSource), 0o644); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	build := exec.Command(compiler, "-f", source, "-debug-info", "-r", "-o", "gdbprobe", "-output-dir", outDir)
	build.Dir = dir
	buildOut, err := build.CombinedOutput()
	if err != nil {
		t.Fatalf("debug build failed: %v\n%s", err, buildOut)
	}
	exe := filepath.Join(outDir, "gdbprobe")

	args := []string{"-q", "-batch",
		"-ex", "break compute",
		"-ex", "run",
		"-ex", "next", // step past the declaration before reading the local
		"-ex", "bt 2",
		"-ex", "info locals",
		"-ex", "print total",
		"--args", exe,
	}
	out, err := exec.Command(gdb, args...).CombinedOutput()
	text := string(out)
	if err != nil {
		t.Fatalf("gdb batch failed: %v\n%s", err, text)
	}

	for _, want := range []string{
		"gdbprobe.ahoy, line", // breakpoint resolves to the Ahoy source
		"compute (xs=",        // Ahoy-level function name in the frame
		"gdbprobe.ahoy:",      // breakpoint frame source location
		"ahoy_main ()",        // caller frame is the Ahoy main
		"total =",             // local variable inspected
		"$1 =",                // explicit local read via `print`
	} {
		if !strings.Contains(text, want) {
			t.Errorf("gdb output missing %q:\n%s", want, text)
		}
	}
}
