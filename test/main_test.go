package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testCompilerPath returns the path of the test compiler, rebuilding it when the
// compiler sources are newer than the binary.
//
// The rebuild has to run inside the source module: this test package is its
// own module, so `go build ../source` fails with "directory ../source outside
// main module". A stale binary is worse than a missing one - it silently
// tests the previous compiler, and the failure reads as a language
// regression rather than as a stale build.
func testCompilerPath(t *testing.T) string {
	t.Helper()
	binPath := "./ahoy-bin"
	binAbs, err := filepath.Abs(binPath)
	if err != nil {
		t.Fatalf("resolving %s: %v", binPath, err)
	}
	srcDir, err := filepath.Abs("../source")
	if err != nil {
		t.Fatalf("resolving ../source: %v", err)
	}
	// The language core lives in ../pkg (the source module replaces `ahoy`
	// with it), so a change there has to count as stale too.
	pkgDir, err := filepath.Abs("../pkg")
	if err != nil {
		t.Fatalf("resolving ../pkg: %v", err)
	}
	newest := time.Time{}
	for _, dir := range []string{srcDir, pkgDir} {
		err = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || !strings.HasSuffix(p, ".go") {
				return nil
			}
			if info.ModTime().After(newest) {
				newest = info.ModTime()
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walking %s: %v", dir, err)
		}
	}
	if fi, err := os.Stat(binAbs); err == nil && fi.ModTime().After(newest) {
		return binPath
	}
	cmd := exec.Command("go", "build", "-o", binAbs, ".")
	cmd.Dir = srcDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Failed to build compiler: %v\n%s", err, out)
	}
	return binPath
}

// TestLinting runs the compiler's lint flag on all test files to catch linting errors
func TestLinting(t *testing.T) {
	compilerPath := testCompilerPath(t)

	// Discover all .ahoy files in input directory
	files, err := filepath.Glob("input/*.ahoy")
	if err != nil {
		t.Fatalf("Failed to read input directory: %v", err)
	}

	hasErrors := false
	var allDiagnostics []string

	for _, file := range files {
		// Run lint command
		cmd := exec.Command(compilerPath, "-lint", "-f", file)
		var output bytes.Buffer
		cmd.Stdout = &output
		cmd.Stderr = &output

		err := cmd.Run()

		// Lint errors will cause non-zero exit code
		if err != nil {
			hasErrors = true
			baseName := filepath.Base(file)
			allDiagnostics = append(allDiagnostics, fmt.Sprintf("\n%s:", baseName))
			// Parse output for error messages
			lines := strings.Split(strings.TrimSpace(output.String()), "\n")
			for _, line := range lines {
				if strings.Contains(line, "error") || strings.Contains(line, "Line") {
					allDiagnostics = append(allDiagnostics, fmt.Sprintf("  %s", line))
				}
			}
		}
	}

	if hasErrors {
		t.Errorf("Linting errors found in test files:%s", strings.Join(allDiagnostics, "\n"))
	}
}

// TestLSPDiagnostics runs LSP validation on all test files to catch semantic errors
func TestLSPDiagnostics(t *testing.T) {
	lspPath := "../../ahoy-lsp/ahoy-lsp"
	if _, err := os.Stat(lspPath); os.IsNotExist(err) {
		t.Skip("LSP server not found, skipping LSP diagnostics tests")
	}

	// Discover all .ahoy files in input directory
	files, err := filepath.Glob("input/*.ahoy")
	if err != nil {
		t.Fatalf("Failed to read input directory: %v", err)
	}

	hasErrors := false
	var allDiagnostics []string

	for _, file := range files {
		// Get absolute path for LSP
		absPath, err := filepath.Abs(file)
		if err != nil {
			t.Logf("Warning: Failed to get absolute path for %s: %v", file, err)
			continue
		}

		// Run LSP validate command
		cmd := exec.Command(lspPath, "--validate", absPath)
		var output bytes.Buffer
		cmd.Stdout = &output
		cmd.Stderr = &output

		err = cmd.Run()

		// LSP validation errors will cause non-zero exit code
		if err != nil {
			outputStr := output.String()
			// Filter out debug messages only
			var errorLines []string
			for _, line := range strings.Split(outputStr, "\n") {
				// Skip debug messages
				if strings.HasPrefix(line, "[ahoy-lsp]") {
					continue
				}
				// Skip empty lines
				if strings.TrimSpace(line) == "" {
					continue
				}
				errorLines = append(errorLines, line)
			}

			if len(errorLines) > 0 {
				hasErrors = true
				baseName := filepath.Base(file)
				allDiagnostics = append(allDiagnostics, fmt.Sprintf("\n%s:", baseName))
				for _, line := range errorLines {
					allDiagnostics = append(allDiagnostics, fmt.Sprintf("  %s", line))
				}
			}
		}
	}

	if hasErrors {
		t.Errorf("LSP diagnostic errors found in test files:%s", strings.Join(allDiagnostics, "\n"))
	}
}

// TestConsolidatedFiles tests all consolidated test files
func TestConsolidatedFiles(t *testing.T) {
	compilerPath := testCompilerPath(t)

	// Discover all .ahoy files in input directory
	files, err := filepath.Glob("input/*.ahoy")
	if err != nil {
		t.Fatalf("Failed to read input directory: %v", err)
	}

	for _, file := range files {
		// Extract test name from file
		baseName := filepath.Base(file)
		testName := strings.TrimSuffix(baseName, ".ahoy")
		testName = strings.ReplaceAll(testName, "_", " ")
		testName = strings.Title(testName) + " Test"

		t.Run(testName, func(t *testing.T) {
			output, err := compileAndRun(t, file, compilerPath)
			if err != nil {
				t.Fatalf("Failed to compile and run: %v", err)
			}

			// Extract the expected array from the last line of output
			lines := strings.Split(strings.TrimSpace(output), "\n")
			if len(lines) == 0 {
				t.Fatalf("No output generated")
			}

			// The last line should be the expected array
			expectedArrayLine := lines[len(lines)-1]

			// Parse the expected array - it should be in format ["val1", "val2", ...]
			if !strings.HasPrefix(expectedArrayLine, "[") || !strings.HasSuffix(expectedArrayLine, "]") {
				t.Fatalf("Last line is not an array format: %s", expectedArrayLine)
			}

			// Extract expected values from the array
			// Simple parsing: split by ", " after removing brackets and quotes
			arrayContent := strings.TrimPrefix(expectedArrayLine, "[")
			arrayContent = strings.TrimSuffix(arrayContent, "]")

			if arrayContent == "" {
				// Empty expected array - just verify we got some output
				if len(lines) < 1 {
					t.Fatalf("Expected some output but got none")
				}
				return
			}

			// Parse expected values
			expectedValues := parseArrayContent(arrayContent)

			// Get all output lines except the last one (which is the expected array)
			actualOutput := lines[:len(lines)-1]

			// Validate output count matches expected count
			if len(actualOutput) != len(expectedValues) {
				t.Errorf("Output count mismatch:")
				t.Errorf("  Expected %d output lines", len(expectedValues))
				t.Errorf("  Got %d output lines", len(actualOutput))
				if len(expectedValues) > 0 && len(expectedValues) <= 10 {
					t.Errorf("  Expected values: %v", expectedValues)
				}
				if len(actualOutput) > 0 && len(actualOutput) <= 10 {
					t.Errorf("  Actual output: %v", actualOutput)
				}
			}

			// Verify each expected value appears in the actual output
			for i, expected := range expectedValues {
				if i >= len(actualOutput) {
					t.Errorf("Expected value #%d '%s' but only got %d output lines", i+1, expected, len(actualOutput))
					continue
				}

				actual := strings.TrimSpace(actualOutput[i])

				// For exact match comparison
				if actual != expected {
					t.Errorf("Line %d: expected '%s', got '%s'", i+1, expected, actual)
				}
			}

			// Check we don't have extra output lines
			if len(actualOutput) > len(expectedValues) {
				t.Errorf("Got %d output lines but only expected %d", len(actualOutput), len(expectedValues))
				t.Errorf("Extra lines: %v", actualOutput[len(expectedValues):])
			}
		})
	}
}

// parseArrayContent parses the content of an array string (without brackets)
// Handles quoted strings and preserves escapes
func parseArrayContent(content string) []string {
	var values []string
	var current strings.Builder
	inQuotes := false
	escaped := false

	for i := 0; i < len(content); i++ {
		ch := content[i]

		if escaped {
			current.WriteByte(ch)
			escaped = false
			continue
		}

		if ch == '\\' {
			current.WriteByte(ch)
			escaped = true
			continue
		}

		if ch == '"' {
			inQuotes = !inQuotes
			current.WriteByte(ch)
			continue
		}

		if !inQuotes && ch == ',' {
			// End of value
			val := strings.TrimSpace(current.String())
			// Remove surrounding quotes if present
			val = strings.Trim(val, "\"")
			values = append(values, val)
			current.Reset()
			// Skip following space
			if i+1 < len(content) && content[i+1] == ' ' {
				i++
			}
			continue
		}

		current.WriteByte(ch)
	}

	// Add the last value
	if current.Len() > 0 {
		val := strings.TrimSpace(current.String())
		val = strings.Trim(val, "\"")
		values = append(values, val)
	}

	return values
}

// compileAndRun compiles an Ahoy file using the compiler and returns output
func compileAndRun(t *testing.T, ahoyFile string, compilerPath string) (string, error) {
	baseName := strings.TrimSuffix(filepath.Base(ahoyFile), ".ahoy")
	outputDir := "output"
	os.MkdirAll(outputDir, 0755)
	// Clean stale artifacts for this test to avoid cross-test contamination.
	os.Remove(filepath.Join(outputDir, baseName+".c"))
	os.Remove(filepath.Join(outputDir, baseName))
	os.Remove(filepath.Join(outputDir, "main.h"))
	if matches, _ := filepath.Glob(filepath.Join(outputDir, "main_*.c")); matches != nil {
		for _, m := range matches {
			os.Remove(m)
		}
	}
	if matches, _ := filepath.Glob(filepath.Join(outputDir, "main_*.h")); matches != nil {
		for _, m := range matches {
			os.Remove(m)
		}
	}

	cFile := filepath.Join(outputDir, baseName+".c")
	executable := filepath.Join(outputDir, baseName)

	// Compile with ahoy-compiler
	cmd := exec.Command(compilerPath, "-f", ahoyFile)
	var compileErr bytes.Buffer
	cmd.Stderr = &compileErr
	cmd.Stdout = &compileErr
	err := cmd.Run()
	if err != nil {
		return "", fmt.Errorf("ahoy compilation failed: %v\n%s", err, compileErr.String())
	}

	// Check if C file includes raylib
	cFileContent, err := os.ReadFile(cFile)
	if err != nil {
		return "", fmt.Errorf("failed to read C file: %v", err)
	}

	// Compile all generated TUs (main.c + main_<slug>.c).
	cFiles := []string{cFile}
	if matches, _ := filepath.Glob(filepath.Join(outputDir, "main_*.c")); len(matches) > 0 {
		cFiles = append(cFiles, matches...)
	}

	// Build compile command with appropriate flags
	compileArgs := []string{"-o", executable}
	compileArgs = append(compileArgs, cFiles...)

	// If raylib is included, add raylib linking
	if strings.Contains(string(cFileContent), "raylib.h") {
		compileArgs = append(compileArgs, "-I../repos/raylib/src", "-L../repos/raylib/src", "-lraylib", "-lGL", "-lm", "-lpthread", "-ldl", "-lrt", "-lX11")
	} else {
		// Spawned tasks use pthreads; the compiler's -r path always links
		// them too. Without -lpthread the task runtime intermittently loses
		// updates on glibc builds.
		compileArgs = append(compileArgs, "-lm", "-lpthread")
	}

	// Spawned tasks need a compiler with thread-local storage: TCC has none
	// and corrupts per-worker arenas, which made spawn timing tests flaky.
	cc := testCCompiler()
	if strings.Contains(string(cFileContent), "ahoy_task_submit") ||
		strings.Contains(string(cFileContent), "pthread_create") {
		if gccPath, err := exec.LookPath("gcc"); err == nil {
			cc = gccPath
			compileArgs = append([]string{"-O0",
				"-Wno-parentheses-equality", "-Wno-unused-function",
				"-Wno-unused-variable", "-Wno-incompatible-pointer-types-discards-qualifiers",
				"-Wno-unused-but-set-variable"}, compileArgs...)
		}
	}

	// Compile C code (cached across runs; see build_cache_test.go).
	if _, err := compileCached(executable, cFiles, compileArgs, cc); err != nil {
		return "", fmt.Errorf("C compilation failed: %v", err)
	}

	// Run executable
	cmd = exec.Command(executable)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	err = cmd.Run()
	if err != nil {
		return "", fmt.Errorf("execution failed: %v\n%s", err, output.String())
	}

	return output.String(), nil
}
