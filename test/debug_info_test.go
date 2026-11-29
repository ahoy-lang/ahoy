package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A debug build should carry DWARF for gdb/lldb, and a runtime bounds failure
// should report the Ahoy source file and line it came from. Both are user-visible
// parts of source-level debugging, so they are verified together here.
const debugProbeSource = `program dbgprobe
@ deep |xs:array[int], i:int| int do
    v: int = xs[i]
    return v
$

@ main || do
    xs: array[int] = [1, 2, 3]
    bad: int = deep(xs, 9)
    print(bad)
$
`

func buildDebugProbe(t *testing.T) (string, string) {
	t.Helper()
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "dbgprobe.ahoy")
	if err := os.WriteFile(source, []byte(debugProbeSource), 0o644); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(compiler, "-f", source, "-debug-info", "-r", "-o", "dbgprobe", "-output-dir", outDir)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	text := string(out)
	// The probe deliberately indexes out of bounds, so a non-zero exit is
	// expected; a compiler failure is not.
	if strings.Contains(text, "compilation aborted") || strings.Contains(text, "error(s) found") {
		t.Fatalf("debug probe did not compile:\n%s", text)
	}
	return filepath.Join(outDir, "dbgprobe"), text
}

func TestDebugInfoEmitsDWARF(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("readelf-based DWARF check is Linux-only")
	}
	readelf, err := exec.LookPath("readelf")
	if err != nil {
		t.Skipf("readelf unavailable: %v", err)
	}
	exe, _ := buildDebugProbe(t)

	sections, err := exec.Command(readelf, "-S", exe).CombinedOutput()
	if err != nil {
		t.Fatalf("readelf -S: %v\n%s", err, sections)
	}
	for _, section := range []string{".debug_info", ".debug_line"} {
		if !strings.Contains(string(sections), section) {
			t.Errorf("debug build is missing %s section:\n%s", section, sections)
		}
	}

	// #line mappings put the Ahoy source in the DWARF line table's directory
	// list; --debug-dump=info only names the generated C translation unit.
	lines, err := exec.Command(readelf, "--debug-dump=rawline", exe).CombinedOutput()
	if err != nil {
		t.Fatalf("readelf --debug-dump=rawline: %v\n%s", err, lines)
	}
	if !strings.Contains(string(lines), "dbgprobe.ahoy") {
		t.Errorf("DWARF line table does not reference the Ahoy source file")
	}
}

func TestDebugBuildReportsAhoySourceLocation(t *testing.T) {
	_, out := buildDebugProbe(t)
	for _, want := range []string{
		"RUNTIME ERROR: Array bounds violation",
		"dbgprobe.ahoy",
		"Line: 3",
		"Array: xs",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("runtime report missing %q:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "File: ") {
		t.Errorf("runtime report has no File field:\n%s", out)
	}
}
