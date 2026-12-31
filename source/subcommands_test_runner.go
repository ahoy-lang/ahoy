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
	"strconv"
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
	case "check":
		os.Exit(runCheckCommand(args[1:]))
	case "fix":
		os.Exit(runFixCommand(args[1:]))
	case "fmt", "format":
		os.Exit(runFmtCommand(args[1:]))
	case "doc":
		os.Exit(runDocCommand(args[1:]))
	case "guide":
		os.Exit(runGuideCommand(args[1:]))
	case "new", "init":
		os.Exit(runNewCommand(args[1:]))
	case "version", "--version", "-version":
		printCompilerVersion()
		return true
	case "help", "--help", "-help", "-h":
		showHelp()
		return true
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
	HasExit     bool
	TimeoutMS   int
	Seeds       int
	HasSeeds    bool
	Skipped     bool
	SkipReason  string
	Tags        []string
	HasExpect   bool
	MayAssert   bool
}

var testDirectiveRe = regexp.MustCompile(`^\s*\?\s*(expect|expect-not|expect-line|expect-exit|timeout-ms|seeds|skip|tag)\s*:\s?(.*)$`)

// testAssertionRe recognizes the ways a test file can fail on its own besides
// output directives: the assert keyword, exit/panic calls, test helper calls
// (test_eq_*, et_ok, assert_*, expect_*, ...), and imports (a shared helper
// library generally does the asserting).
var testAssertionRe = regexp.MustCompile(`(?m)^\s*assert\b|\b(panic|exit)\s*\(|\b(?:[A-Za-z_][A-Za-z0-9_]*\.)?(?:assert|expect|check|verify|test_|et_)[A-Za-z0-9_]*\s*\(|^\s*import\b`)

func parseTestDirectives(path string) (testDirectiveSpec, error) {
	spec := testDirectiveSpec{ExitCode: 0, TimeoutMS: 30000, Seeds: 1}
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
			spec.HasExpect = true
		case "expect-not":
			spec.NotContains = append(spec.NotContains, value)
			spec.HasExpect = true
		case "expect-line":
			spec.Lines = append(spec.Lines, value)
			spec.HasExpect = true
		case "expect-exit":
			var code int
			if _, err := fmt.Sscanf(strings.TrimSpace(value), "%d", &code); err != nil {
				return spec, fmt.Errorf("invalid expect-exit directive %q", value)
			}
			spec.ExitCode = code
			spec.HasExit = true
			spec.HasExpect = true
		case "timeout-ms":
			var ms int
			if _, err := fmt.Sscanf(strings.TrimSpace(value), "%d", &ms); err != nil || ms <= 0 {
				return spec, fmt.Errorf("invalid timeout-ms directive %q", value)
			}
			spec.TimeoutMS = ms
		case "seeds":
			var n int
			if _, err := fmt.Sscanf(strings.TrimSpace(value), "%d", &n); err != nil || n < 1 {
				return spec, fmt.Errorf("invalid seeds directive %q (want a positive count)", value)
			}
			spec.Seeds = n
			spec.HasSeeds = true
		case "skip":
			spec.Skipped = true
			spec.SkipReason = strings.TrimSpace(value)
		case "tag":
			if tag := strings.TrimSpace(value); tag != "" {
				spec.Tags = append(spec.Tags, tag)
			}
		}
	}
	spec.MayAssert = testAssertionRe.Match(data)
	return spec, nil
}

type testCaseResult struct {
	Name     string   `json:"name"`
	Path     string   `json:"path"`
	Passed   bool     `json:"passed"`
	Skipped  bool     `json:"skipped,omitempty"`
	Seed     int      `json:"seed,omitempty"`
	Seeds    int      `json:"seeds,omitempty"`
	Tags     []string `json:"tags,omitempty"`
	Duration string   `json:"duration"`
	Message  string   `json:"message,omitempty"`
	Output   string   `json:"output,omitempty"`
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

// runTestSeed runs the compiled test binary once with AHOY_TEST_SEED=seed and
// checks its exit code and output directives. It returns the combined output
// and an empty failure string when the run passed.
func runTestSeed(bin, dir string, seed int, timeout time.Duration, spec testDirectiveSpec) (string, string) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	run := exec.CommandContext(ctx, bin)
	run.Dir = dir
	run.Env = append(os.Environ(), "AHOY_TEST_SEED="+strconv.Itoa(seed))
	var output bytes.Buffer
	run.Stdout = &output
	run.Stderr = &output
	runErr := run.Run()
	out := output.String()
	if ctx.Err() == context.DeadlineExceeded {
		return out, fmt.Sprintf("timed out after %s", timeout)
	}
	exitCode := 0
	if runErr != nil {
		if ee, ok := runErr.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			return out, runErr.Error()
		}
	}
	if exitCode != spec.ExitCode {
		return out, fmt.Sprintf("exit code %d, want %d", exitCode, spec.ExitCode)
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
		return out, strings.Join(failures, "; ")
	}
	return out, ""
}

// runOneAhoyTest compiles a test file once and runs it once per seed. The
// seed count comes from `? seeds: N` (default 1); seedFilter >= 0 runs just
// that seed and seedsOverride > 0 overrides the count. Each run gets
// AHOY_TEST_SEED in its environment; test_seed() returns it.
func runOneAhoyTest(exe, file string, spec testDirectiveSpec, verbose bool, seedFilter, seedsOverride int) testCaseResult {
	res := testCaseResult{Name: filepath.Base(file), Path: file, Tags: spec.Tags}
	start := time.Now()
	defer func() { res.Duration = time.Since(start).Round(time.Millisecond).String() }()

	tmp, err := os.MkdirTemp("", "ahoy-test-*")
	if err != nil {
		res.Message = err.Error()
		return res
	}
	defer os.RemoveAll(tmp)
	bin := filepath.Join(tmp, "testbin")
	// Tests build with overflow/division traps on and TEST defined, so a test
	// can use `#if TEST then` for test-only behavior without touching normal builds.
	compile := exec.Command(exe, "-f", file, "-no-run", "-quiet", "-output-dir", tmp, "-o", "testbin", "-checked-arith", "-D", "TEST")
	var compileOut bytes.Buffer
	compile.Stdout = &compileOut
	compile.Stderr = &compileOut
	if err := compile.Run(); err != nil {
		res.Message = "compile failed"
		res.Output = compileOut.String()
		return res
	}

	seedCount := spec.Seeds
	if seedCount < 1 {
		seedCount = 1
	}
	if seedsOverride > 0 {
		seedCount = seedsOverride
	}
	var seeds []int
	if seedFilter >= 0 {
		seeds = []int{seedFilter}
	} else if seedCount > 1 {
		seeds = make([]int, seedCount)
		for i := range seeds {
			seeds[i] = i
		}
	} else {
		seeds = []int{0}
	}
	res.Seeds = seedCount

	timeout := time.Duration(spec.TimeoutMS) * time.Millisecond
	lastOut := ""
	for _, seed := range seeds {
		out, failure := runTestSeed(bin, filepath.Dir(file), seed, timeout, spec)
		if failure != "" {
			res.Seed = seed
			res.Output = out
			if seedFilter >= 0 {
				res.Message = fmt.Sprintf("seed %d: %s", seed, failure)
			} else if len(seeds) > 1 {
				res.Message = fmt.Sprintf("seed %d/%d: %s", seed, seedCount, failure)
			} else {
				res.Message = failure
			}
			return res
		}
		lastOut = out
	}
	res.Passed = true
	res.Output = lastOut
	if verbose {
		res.Message = strings.TrimSpace(lastOut)
	}
	return res
}

func splitTags(s string) map[string]bool {
	out := map[string]bool{}
	for _, t := range strings.Split(s, ",") {
		if t = strings.TrimSpace(t); t != "" {
			out[t] = true
		}
	}
	return out
}

func hasAnyTag(tags []string, want map[string]bool) bool {
	for _, t := range tags {
		if want[t] {
			return true
		}
	}
	return false
}

func runTestCommand(args []string) int {
	fs := flag.NewFlagSet("ahoy test", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	runFilter := fs.String("run", "", "regexp matched against test path/name")
	jobs := fs.Int("jobs", 1, "number of tests to run in parallel")
	verbose := fs.Bool("v", false, "show test output for passing tests")
	listOnly := fs.Bool("list", false, "list matching test files without running")
	jsonOut := fs.Bool("json", false, "print machine-readable JSON results")
	seedFilter := fs.Int("seed", -1, "run only this seed of a seeded test")
	seedsOverride := fs.Int("seeds", 0, "override the `? seeds:` count for every test")
	tagFlag := fs.String("tag", "", "comma-separated tags; only tests with one of these run")
	skipTagFlag := fs.String("skip-tag", "", "comma-separated tags to skip")
	exe, _ := os.Executable()
	if err := fs.Parse(reorderFlags(args, map[string]bool{
		"run": true, "jobs": true, "seed": true, "seeds": true, "tag": true, "skip-tag": true,
	})); err != nil {
		return 2
	}
	if *seedFilter < -1 {
		fmt.Fprintln(os.Stderr, "ahoy test: -seed must be 0 or greater")
		return 2
	}
	if *seedsOverride < 0 {
		fmt.Fprintln(os.Stderr, "ahoy test: -seeds must be 0 or greater")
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
	wantedTags := splitTags(*tagFlag)
	skippedTags := splitTags(*skipTagFlag)

	type testEntry struct {
		file string
		spec testDirectiveSpec
	}
	var selected []testEntry
	for _, file := range files {
		if filter != nil && !filter.MatchString(file) && !filter.MatchString(filepath.Base(file)) {
			continue
		}
		spec, err := parseTestDirectives(file)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ahoy test: %s: %v\n", file, err)
			return 2
		}
		if len(wantedTags) > 0 && !hasAnyTag(spec.Tags, wantedTags) {
			continue
		}
		if len(skippedTags) > 0 && hasAnyTag(spec.Tags, skippedTags) {
			continue
		}
		selected = append(selected, testEntry{file: file, spec: spec})
	}
	if *listOnly {
		for _, e := range selected {
			fmt.Println(e.file)
		}
		return 0
	}
	if len(selected) == 0 {
		// Exit 2 separates "nothing matched the filters" from a failed test (1).
		fmt.Fprintln(os.Stderr, "ahoy test: no test files matched (expected *_test.ahoy or *.test.ahoy; check the path and -run/-tag filters)")
		return 2
	}
	if *jobs < 1 {
		*jobs = 1
	}
	for _, e := range selected {
		if e.spec.Skipped || e.spec.HasExpect || e.spec.MayAssert {
			continue
		}
		fmt.Fprintf(os.Stderr, "ahoy test: warning: %s has no `? expect:` directive, assert, exit/panic or test-helper import; it can only fail by exiting non-zero\n", e.file)
	}
	results := make([]testCaseResult, len(selected))
	sem := make(chan struct{}, *jobs)
	var wg sync.WaitGroup
	for i := range selected {
		if selected[i].spec.Skipped {
			results[i] = testCaseResult{
				Name:    filepath.Base(selected[i].file),
				Path:    selected[i].file,
				Skipped: true,
				Message: selected[i].spec.SkipReason,
				Tags:    selected[i].spec.Tags,
			}
			continue
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = runOneAhoyTest(exe, selected[i].file, selected[i].spec, *verbose, *seedFilter, *seedsOverride)
		}(i)
	}
	wg.Wait()
	failed, skipped := 0, 0
	for _, r := range results {
		if r.Skipped {
			skipped++
			continue
		}
		if !r.Passed {
			failed++
		}
	}
	passed := len(results) - failed - skipped
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]interface{}{
			"total": len(results), "passed": passed, "failed": failed, "skipped": skipped, "results": results,
		})
	} else {
		for _, r := range results {
			status := "PASS"
			if r.Skipped {
				status = "SKIP"
			} else if !r.Passed {
				status = "FAIL"
			}
			if r.Duration != "" {
				fmt.Printf("%s %s (%s)\n", status, r.Name, r.Duration)
			} else {
				fmt.Printf("%s %s\n", status, r.Name)
			}
			if r.Skipped {
				if r.Message != "" {
					fmt.Printf("  %s\n", r.Message)
				}
				continue
			}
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
		fmt.Printf("\n%d passed, %d failed, %d skipped, %d total\n", passed, failed, skipped, len(results))
	}
	if failed > 0 {
		return 1
	}
	return 0
}
