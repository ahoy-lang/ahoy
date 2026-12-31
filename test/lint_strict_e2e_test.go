package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// Advisory lint warnings are opt-in via -strict so editors and normal builds
// only show real errors unless the user asks for strict lint.
func TestStrictLintWarningsAreOptInE2E(t *testing.T) {
	compiler, err := filepath.Abs(testCompilerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	src := writeAhoyFile(t, dir, "warn_probe.ahoy", `@ main || do
    extra: int = 1
    print("ok")
$
`)

	// Default: no warning output.
	out, code := runCompilerForTest(t, compiler, "-f", src, "-lint")
	if code != 0 {
		t.Fatalf("plain lint of a warning-only file should exit 0, got %d:\n%s", code, out)
	}
	for _, unwanted := range []string{"never used", "warning:"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("default lint must not report warnings (%q present):\n%s", unwanted, out)
		}
	}

	// -strict opts in without failing the build.
	out, code = runCompilerForTest(t, compiler, "-f", src, "-lint", "-strict")
	if code != 0 {
		t.Fatalf("-strict lint should not fail on warnings alone, got %d:\n%s", code, out)
	}
	for _, want := range []string{"warning:", "Variable 'extra' is declared but never used"} {
		if !strings.Contains(out, want) {
			t.Errorf("-strict lint output missing %q:\n%s", want, out)
		}
	}

	// -Werror implies strict warnings and fails on them.
	out, code = runCompilerForTest(t, compiler, "-f", src, "-lint", "-Werror")
	if code == 0 {
		t.Fatalf("-Werror should exit non-zero on a warning:\n%s", out)
	}
	if !strings.Contains(out, "Variable 'extra' is declared but never used") {
		t.Errorf("-Werror output missing the warning:\n%s", out)
	}

	// Legacy diagnostics JSON stays an empty array by default and carries the
	// warning when -strict is passed.
	out, code = runCompilerForTest(t, compiler, "-f", src, "-lint", "-diagnostics-json")
	if code != 0 || strings.TrimSpace(out) != "[]" {
		t.Errorf("default -diagnostics-json = code %d, output %q; want 0 and []", code, strings.TrimSpace(out))
	}
	out, code = runCompilerForTest(t, compiler, "-f", src, "-lint", "-strict", "-diagnostics-json")
	if code != 0 {
		t.Fatalf("-strict -diagnostics-json exit = %d:\n%s", code, out)
	}
	var legacy []struct {
		Severity string `json:"severity"`
		Code     string `json:"code"`
		Message  string `json:"message"`
	}
	if err := json.Unmarshal([]byte(out), &legacy); err != nil {
		t.Fatalf("decoding diagnostics JSON: %v\n%s", err, out)
	}
	found := false
	for _, d := range legacy {
		if d.Severity == "warning" && d.Code == "AH2001" && strings.Contains(d.Message, "never used") {
			found = true
		}
	}
	if !found {
		t.Errorf("-strict diagnostics JSON missing AH2001 warning: %s", out)
	}

	// ahoy check --json: silent by default, warnings + exit 1 with --strict.
	out, code = runCompilerForTest(t, compiler, "check", src, "--json")
	if code != 0 {
		t.Fatalf("check --json of warning-only file exit = %d:\n%s", code, out)
	}
	var report struct {
		Summary struct {
			Errors   int `json:"errors"`
			Warnings int `json:"warnings"`
		} `json:"summary"`
		Diagnostics []struct {
			Severity string `json:"severity"`
			Code     string `json:"code"`
			Message  string `json:"message"`
		} `json:"diagnostics"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("decoding check --json: %v\n%s", err, out)
	}
	if report.Summary.Errors != 0 || report.Summary.Warnings != 0 || len(report.Diagnostics) != 0 {
		t.Errorf("default check must be error-only, got %s", out)
	}

	out, code = runCompilerForTest(t, compiler, "check", src, "--json", "--strict")
	if code == 0 {
		t.Fatalf("check --strict should exit non-zero on warnings:\n%s", out)
	}
	report.Summary.Warnings, report.Diagnostics = 0, nil
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("decoding check --strict --json: %v\n%s", err, out)
	}
	if report.Summary.Warnings != 1 || len(report.Diagnostics) != 1 ||
		report.Diagnostics[0].Severity != "warning" || report.Diagnostics[0].Code != "AH2001" {
		t.Errorf("check --strict JSON summary/diagnostics unexpected: %s", out)
	}
}
