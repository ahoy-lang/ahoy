package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// maybeRunSubcommand handles the command-style entry points that sit in front
// of the flag-based compiler CLI: `ahoy test`, `ahoy repl`, `ahoy dap`, and
// the lockfile signing helpers. It returns true when the process is done.
func maybeRunSubcommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "test":
		os.Exit(runTestCommand(args[1:]))
	case "repl":
		os.Exit(runReplCommand(args[1:]))
	case "dap":
		os.Exit(runDAPCommand(args[1:]))
	case "keygen":
		os.Exit(runKeygenCommand(args[1:]))
	case "sign-lock":
		os.Exit(runSignLockCommand(args[1:]))
	case "verify-lock":
		os.Exit(runVerifyLockCommand(args[1:]))
	}
	return false
}

// testDirective is one `? expect...:` comment parsed from a test source file.
type testDirectiveSpec struct {
	Contains    []string
	NotContains []string
	Lines       []string
	ExitCode    int
	TimeoutMS   int
}

var testDirectiveRe = regexp.MustCompile(`^\s*\?\s*(expect|expect-not|expect-line|expect-exit|timeout-ms)\s*:\s?(.*)$`)

func parseTestDirectives(path string) (testDirectiveSpec, error) {
	spec := testDirectiveSpec{ExitCode: 0, TimeoutMS: 30000}
	data, err := os.ReadFile(path)
	if err != nil {
		return spec, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		m := testDirectiveRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		value := strings.TrimRight(m[2], "\r")
		switch m[1] {
		case "expect":
			spec.Contains = append(spec.Contains, value)
		case "expect-not":
			spec.NotContains = append(spec.NotContains, value)
		case "expect-line":
			spec.Lines = append(spec.Lines, value)
		case "expect-exit":
			var code int
			if _, err := fmt.Sscanf(strings.TrimSpace(value), "%d", &code); err != nil {
				return spec, fmt.Errorf("invalid expect-exit directive %q", value)
			}
			spec.ExitCode = code
		case "timeout-ms":
			var ms int
			if _, err := fmt.Sscanf(strings.TrimSpace(value), "%d", &ms); err != nil || ms <= 0 {
				return spec, fmt.Errorf("invalid timeout-ms directive %q", value)
			}
			spec.TimeoutMS = ms
		}
	}
	return spec, nil
}

type testCaseResult struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Passed   bool   `json:"passed"`
	Duration string `json:"duration"`
	Message  string `json:"message,omitempty"`
	Output   string `json:"output,omitempty"`
}

func discoverTestFiles(roots []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, root := range roots {
		info, err := os.Stat(root)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			abs, _ := filepath.Abs(root)
			if !seen[abs] {
				seen[abs] = true
				out = append(out, abs)
			}
			continue
		}
		err = filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				name := d.Name()
				if path != root && (strings.HasPrefix(name, ".") || name == "output" || name == "build" ||
					name == "repos" || name == "node_modules" || name == "target") {
					return filepath.SkipDir
				}
				return nil
			}
			name := d.Name()
			if strings.HasSuffix(name, "_test.ahoy") || strings.HasSuffix(name, ".test.ahoy") {
				abs, _ := filepath.Abs(path)
				if !seen[abs] {
					seen[abs] = true
					out = append(out, abs)
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(out)
	return out, nil
}

func runOneAhoyTest(exe, file string, spec testDirectiveSpec, verbose bool) testCaseResult {
	res := testCaseResult{Name: filepath.Base(file), Path: file}
	start := time.Now()
	defer func() { res.Duration = time.Since(start).Round(time.Millisecond).String() }()

	tmp, err := os.MkdirTemp("", "ahoy-test-*")
	if err != nil {
		res.Message = err.Error()
		return res
	}
	defer os.RemoveAll(tmp)
	bin := filepath.Join(tmp, "testbin")
	compile := exec.Command(exe, "-f", file, "-no-run", "-quiet", "-output-dir", tmp, "-o", "testbin")
	var compileOut bytes.Buffer
	compile.Stdout = &compileOut
	compile.Stderr = &compileOut
	if err := compile.Run(); err != nil {
		res.Message = "compile failed"
		res.Output = compileOut.String()
		return res
	}
	timeout := time.Duration(spec.TimeoutMS) * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	run := exec.CommandContext(ctx, bin)
	run.Dir = filepath.Dir(file)
	var output bytes.Buffer
	run.Stdout = &output
	run.Stderr = &output
	runErr := run.Run()
	if ctx.Err() == context.DeadlineExceeded {
		res.Message = fmt.Sprintf("timed out after %s", timeout)
		res.Output = output.String()
		return res
	}
	exitCode := 0
	if runErr != nil {
		if ee, ok := runErr.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			res.Message = runErr.Error()
			res.Output = output.String()
			return res
		}
	}
	out := output.String()
	res.Output = out
	if exitCode != spec.ExitCode {
		res.Message = fmt.Sprintf("exit code %d, want %d", exitCode, spec.ExitCode)
		return res
	}
	failures := []string{}
	for _, want := range spec.Contains {
		if !strings.Contains(out, want) {
			failures = append(failures, fmt.Sprintf("output missing %q", want))
		}
	}
	for _, bad := range spec.NotContains {
		if strings.Contains(out, bad) {
			failures = append(failures, fmt.Sprintf("output unexpectedly contains %q", bad))
		}
	}
	lines := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	lineSet := map[string]bool{}
	for _, l := range lines {
		lineSet[strings.TrimRight(l, "\r")] = true
	}
	for _, want := range spec.Lines {
		if !lineSet[want] {
			failures = append(failures, fmt.Sprintf("output missing line %q", want))
		}
	}
	if len(failures) > 0 {
		res.Message = strings.Join(failures, "; ")
		return res
	}
	res.Passed = true
	if verbose {
		res.Message = strings.TrimSpace(out)
	}
	return res
}

func runTestCommand(args []string) int {
	fs := flag.NewFlagSet("ahoy test", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	runFilter := fs.String("run", "", "regexp matched against test path/name")
	jobs := fs.Int("jobs", 1, "number of tests to run in parallel")
	verbose := fs.Bool("v", false, "show test output for passing tests")
	listOnly := fs.Bool("list", false, "list matching test files without running")
	jsonOut := fs.Bool("json", false, "print machine-readable JSON results")
	exe, _ := os.Executable()
	if err := fs.Parse(args); err != nil {
		return 2
	}
	roots := fs.Args()
	if len(roots) == 0 {
		roots = []string{"."}
	}
	files, err := discoverTestFiles(roots)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ahoy test: %v\n", err)
		return 2
	}
	var filter *regexp.Regexp
	if *runFilter != "" {
		filter, err = regexp.Compile(*runFilter)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ahoy test: invalid -run regexp: %v\n", err)
			return 2
		}
	}
	var selected []string
	for _, file := range files {
		if filter != nil && !filter.MatchString(file) && !filter.MatchString(filepath.Base(file)) {
			continue
		}
		selected = append(selected, file)
	}
	if *listOnly {
		for _, f := range selected {
			fmt.Println(f)
		}
		return 0
	}
	if len(selected) == 0 {
		fmt.Fprintln(os.Stderr, "ahoy test: no test files found (expected *_test.ahoy or *.test.ahoy)")
		return 1
	}
	if *jobs < 1 {
		*jobs = 1
	}
	specs := make([]testDirectiveSpec, len(selected))
	for i, f := range selected {
		spec, err := parseTestDirectives(f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ahoy test: %s: %v\n", f, err)
			return 2
		}
		specs[i] = spec
	}
	results := make([]testCaseResult, len(selected))
	sem := make(chan struct{}, *jobs)
	var wg sync.WaitGroup
	for i := range selected {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = runOneAhoyTest(exe, selected[i], specs[i], *verbose)
		}(i)
	}
	wg.Wait()
	failed := 0
	for _, r := range results {
		if !r.Passed {
			failed++
		}
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]interface{}{
			"total": len(results), "passed": len(results) - failed, "failed": failed, "results": results,
		})
	} else {
		for _, r := range results {
			status := "PASS"
			if !r.Passed {
				status = "FAIL"
			}
			fmt.Printf("%s %s (%s)\n", status, r.Name, r.Duration)
			if !r.Passed {
				if r.Message != "" {
					fmt.Printf("  %s\n", r.Message)
				}
				if r.Output != "" {
					for _, line := range strings.Split(strings.TrimRight(r.Output, "\n"), "\n") {
						fmt.Printf("    %s\n", line)
					}
				}
			} else if *verbose && r.Message != "" {
				for _, line := range strings.Split(r.Message, "\n") {
					fmt.Printf("  %s\n", line)
				}
			}
		}
		fmt.Printf("\n%d passed, %d failed, %d total\n", len(results)-failed, failed, len(results))
	}
	if failed > 0 {
		return 1
	}
	return 0
}
