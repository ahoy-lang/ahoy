package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// compileSource writes src to a temp .ahoy file and runs the compiler.
func compileSource(t *testing.T, src string, extraArgs ...string) (string, error) {
	return compileSourceEnv(t, src, nil, extraArgs...)
}

func compileSourceEnv(t *testing.T, src string, env []string, extraArgs ...string) (string, error) {
	t.Helper()
	compiler := testCompilerPath(t)
	absCompiler, err := filepath.Abs(compiler)
	if err != nil {
		t.Fatalf("resolving compiler: %v", err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "concurrency_case.ahoy")
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatalf("writing case: %v", err)
	}
	args := append([]string{"-f", file}, extraArgs...)
	cmd := exec.Command(absCompiler, args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func expectCompileError(t *testing.T, name, src, want string) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		out, err := compileSource(t, src)
		if err == nil {
			t.Fatalf("expected a compile error, got success\noutput:\n%s", out)
		}
		if !strings.Contains(out, want) {
			t.Fatalf("expected diagnostic containing %q, got:\n%s", want, out)
		}
	})
}

// TestConcurrencyRejectsSharedMutableState is the safety contract: code the
// compiler cannot prove race-free must not compile.
func TestConcurrencyRejectsSharedMutableState(t *testing.T) {
	expectCompileError(t, "aliased_call_arguments", `
@ fill |a:array[int]| void do
	a[0] = 1
$
@ work |a:array[int], b:array[int]| void do
	ahoy fill(a)
	ahoy fill(b)
$
@ main || do
	x: array[int] = []
	x.push(0)
	work(x, x)
	print(x[0])
$
`, "alias 'x'")

	expectCompileError(t, "aliased_spawn_arguments", `
@ fill |a:array[int]| void do
	a[0] = 1
$
@ work |a:array[int], b:array[int]| void do
	ahoy fill(a)
	ahoy fill(b)
$
@ main || do
	x: array[int] = []
	x.push(0)
	ahoy work(x, x)
	ahoy_wait()
	print(x[0])
$
`, "alias 'x'")

	expectCompileError(t, "result_spawn_void", `
@ f || void do
	print("x")
$
@ main || do
	r: ahoy f()
	print(r)
$
`, "needs exactly one return value")

	expectCompileError(t, "result_spawn_bad_type", `
@ f || int do
	return 1
$
@ main || do
	r: float = ahoy f()
	print(r)
$
`, "is float but 'f' returns int")

	expectCompileError(t, "result_spawn_static", `
@ f || int do
	return 1
$
@ main || do
	static r: ahoy f()
	print(r)
$
`, "cannot be static")

	expectCompileError(t, "task_writes_static_field", `
struct Counter:
	#count: int = 0
$
@ bump || void do
	Counter.#count = Counter.#count + 1
$
@ main || do
	ahoy bump()
	ahoy_wait()
	print(Counter.#count)
$
`, "writes global")

	// A spawn target must be a named Ahoy function, not a builtin.
	expectCompileError(t, "spawn_builtin", `
@ main || do
	a: array[int] = []
	ahoy sqrt(4.0)
	ahoy_wait()
$
`, "builtin or C function")
}

// TestConcurrencyRaceBuild runs a safe concurrent program under TSan. It also
// proves the generated C runtime is race-clean under the detector.
func TestConcurrencyRaceBuild(t *testing.T) {
	if _, err := exec.LookPath("gcc"); err != nil {
		t.Skip("gcc not available")
	}
	// Probe libtsan before spending a compile cycle.
	probeDir := t.TempDir()
	probe := filepath.Join(probeDir, "tsan.c")
	if err := os.WriteFile(probe, []byte("int main(void){return 0;}\n"), 0o644); err != nil {
		t.Fatalf("writing probe: %v", err)
	}
	probeOut := filepath.Join(probeDir, "tsan")
	if out, err := exec.Command("gcc", "-fsanitize=thread", probe, "-o", probeOut).CombinedOutput(); err != nil {
		t.Skipf("ThreadSanitizer unavailable: %v\n%s", err, out)
	}

	cases := []struct {
		fixture string
		want    []string
	}{
		{"input/go_spawn_basics.ahoy", []string{"6225", "51225"}},
		{"input/go_spawn_handoff.ahoy", []string{"11"}},
		{"input/go_spawn_chain.ahoy", []string{"111"}},
		{"input/go_spawn_autowait.ahoy", []string{"42"}},
		{"input/go_spawn_result.ahoy", []string{"50", "51"}},
		{"input/go_spawn_result_array.ahoy", []string{"4950"}},
		{"input/go_spawn_result_strarray.ahoy", []string{"beta"}},
		{"input/go_spawn_per_wait.ahoy", []string{"7", "1"}},
		{"input/go_spawn_count.ahoy", []string{"1", "0", "81"}},
	}
	for _, tc := range cases {
		src, err := os.ReadFile(tc.fixture)
		if err != nil {
			t.Fatalf("reading fixture: %v", err)
		}
		out, err := compileSource(t, string(src), "-race", "-r")
		if err != nil {
			if strings.Contains(out, "unexpected memory mapping") {
				t.Skip("ThreadSanitizer cannot map memory in this environment")
			}
			t.Fatalf("race build/run failed for %s: %v\n%s", tc.fixture, err, out)
		}
		if strings.Contains(out, "ThreadSanitizer") {
			t.Fatalf("ThreadSanitizer reported a race for %s:\n%s", tc.fixture, out)
		}
		for _, want := range tc.want {
			if !strings.Contains(out, want) {
				t.Fatalf("race output for %s missing %q:\n%s", tc.fixture, want, out)
			}
		}
	}
}

// TestConcurrencySeaRuntime runs the Ahoy task fixtures through the sea
// backend. sea has no ELF TLS, so the generated header routes arena slots
// through pthread keys; this test is the regression guard for that path and
// for the internal hand-off graph under sea.
func TestConcurrencySeaRuntime(t *testing.T) {
	candidates := []string{os.Getenv("SEA_BIN"), "../ahoy-sea-compiler/ccompiler", "../../ahoy-sea-compiler/ccompiler"}
	sea := ""
	for _, c := range candidates {
		if c == "" {
			continue
		}
		abs, err := filepath.Abs(c)
		if err != nil {
			continue
		}
		if fi, err := os.Stat(abs); err == nil && !fi.IsDir() && fi.Mode()&0111 != 0 {
			sea = abs
			break
		}
	}
	if sea == "" {
		t.Skip("sea compiler (ccompiler) not available")
	}
	cases := []struct {
		fixture string
		want    []string
	}{
		{"input/go_spawn_basics.ahoy", []string{"6225", "51225"}},
		{"input/go_spawn_handoff.ahoy", []string{"11"}},
		{"input/go_spawn_autowait.ahoy", []string{"42"}},
		{"input/go_spawn_strings.ahoy", []string{"3160"}},
		{"input/go_spawn_result.ahoy", []string{"50", "51"}},
		{"input/go_spawn_result_array.ahoy", []string{"4950"}},
		{"input/go_spawn_result_string.ahoy", []string{"5"}},
		{"input/go_spawn_result_strarray.ahoy", []string{"beta"}},
		{"input/go_spawn_per_wait.ahoy", []string{"7", "1"}},
		{"input/go_spawn_count.ahoy", []string{"1", "0", "81"}},
		{"input/go_spawn_retry.ahoy", []string{"1"}},
	}
	for _, tc := range cases {
		src, err := os.ReadFile(tc.fixture)
		if err != nil {
			t.Fatalf("reading fixture: %v", err)
		}
		out, err := compileSourceEnv(t, string(src), []string{"SEA_BIN=" + sea}, "-sea", "-r")
		if err != nil {
			t.Fatalf("sea build/run failed for %s: %v\n%s", tc.fixture, err, out)
		}
		if strings.Contains(out, "Compilation error") || strings.Contains(out, "Error compiling C code") {
			t.Fatalf("sea rejected %s:\n%s", tc.fixture, out)
		}
		for _, want := range tc.want {
			if !strings.Contains(out, want) {
				t.Fatalf("sea output for %s missing %q:\n%s", tc.fixture, want, out)
			}
		}
	}
}

// TestConcurrencyWindowsRuntime cross-compiles a spawn program with MinGW and
// runs it under Wine when both are available. This is the Windows half of the
// "same runtime on Windows and Linux" requirement: pthreads become
// CRITICAL_SECTION/CONDITION_VARIABLE/CreateThread and TlsAlloc, while the
// generated Ahoy code is unchanged.
//
// It is opt-in because each case pays a MinGW compile plus a Wine startup
// (~5s each, ~28s total). Enable it with AHOY_TEST_WINDOWS=1 in CI when the
// Windows runtime path actually changes.
func TestConcurrencyWindowsRuntime(t *testing.T) {
	if os.Getenv("AHOY_TEST_WINDOWS") == "" {
		t.Skip("set AHOY_TEST_WINDOWS=1 to run the Windows/Wine cross-compile tests")
	}
	mingw, err := exec.LookPath("x86_64-w64-mingw32-gcc")
	if err != nil {
		t.Skip("MinGW cross compiler not available")
	}
	wine, err := exec.LookPath("wine")
	if err != nil {
		if w, werr := exec.LookPath("wine64"); werr == nil {
			wine = w
		} else {
			t.Skip("Wine not available")
		}
	}
	compiler := testCompilerPath(t)
	absCompiler, err := filepath.Abs(compiler)
	if err != nil {
		t.Fatalf("resolving compiler: %v", err)
	}
	cases := []struct {
		fixture string
		want    []string
	}{
		{"input/go_spawn_basics.ahoy", []string{"6225", "51225"}},
		{"input/go_spawn_result.ahoy", []string{"50", "51"}},
		{"input/go_spawn_result_array.ahoy", []string{"4950"}},
		{"input/go_spawn_result_string.ahoy", []string{"5"}},
		{"input/go_spawn_result_strarray.ahoy", []string{"beta"}},
	}
	for _, tc := range cases {
		t.Run(filepath.Base(tc.fixture), func(t *testing.T) {
			src, err := os.ReadFile(tc.fixture)
			if err != nil {
				t.Fatalf("reading fixture: %v", err)
			}
			dir := t.TempDir()
			file := filepath.Join(dir, "win_spawn.ahoy")
			if err := os.WriteFile(file, src, 0o644); err != nil {
				t.Fatalf("writing fixture: %v", err)
			}
			gen := exec.Command(absCompiler, "-f", file)
			gen.Dir = dir
			if out, err := gen.CombinedOutput(); err != nil {
				t.Fatalf("C generation failed: %v\n%s", err, out)
			}
			// main.c holds the shared runtime; main_<slug>.c holds the program.
			mainC := filepath.Join(dir, "output", "main.c")
			sources := []string{mainC}
			if matches, _ := filepath.Glob(filepath.Join(dir, "output", "main_*.c")); len(matches) > 0 {
				sources = append(sources, matches...)
			}
			if _, err := os.Stat(mainC); err != nil {
				t.Fatalf("missing generated main.c in %s", dir)
			}
			exe := filepath.Join(dir, "win_spawn.exe")
			args := append([]string{"-O0", "-o", exe}, sources...)
			args = append(args, "-lm")
			if out, err := exec.Command(mingw, args...).CombinedOutput(); err != nil {
				t.Fatalf("MinGW build failed: %v\n%s", err, out)
			}
			out, err := exec.Command(wine, exe).CombinedOutput()
			if err != nil {
				t.Fatalf("Wine run failed: %v\n%s", err, out)
			}
			text := string(out)
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Fatalf("Windows run missing %q:\n%s", want, text)
				}
			}
		})
	}
}

// TestConcurrencyScopeCleanupASan catches use-after-free when a spawn lives
// inside a loop body with a loop-local owned array. The compiler joins at the
// end of that block before freeing, so ASan must stay quiet.
func TestConcurrencyScopeCleanupASan(t *testing.T) {
	if _, err := exec.LookPath("gcc"); err != nil {
		t.Skip("gcc not available")
	}
	probeDir := t.TempDir()
	probe := filepath.Join(probeDir, "asan.c")
	if err := os.WriteFile(probe, []byte("int main(void){return 0;}\n"), 0o644); err != nil {
		t.Fatalf("writing probe: %v", err)
	}
	if out, err := exec.Command("gcc", "-fsanitize=address", probe, "-o", filepath.Join(probeDir, "asan")).CombinedOutput(); err != nil {
		t.Skipf("AddressSanitizer unavailable: %v\n%s", err, out)
	}
	for _, tc := range []struct {
		fixture string
		want    []string
	}{
		{"input/go_spawn_scope.ahoy", []string{"100", "200", "300", "400"}},
		{"input/go_spawn_strings.ahoy", []string{"3160"}},
		{"input/go_spawn_handoff.ahoy", []string{"11"}},
		{"input/go_spawn_chain.ahoy", []string{"111"}},
		{"input/go_spawn_result_array.ahoy", []string{"4950"}},
		{"input/go_spawn_result_string.ahoy", []string{"5"}},
		{"input/go_spawn_result_strarray.ahoy", []string{"beta"}},
		{"input/go_spawn_per_wait.ahoy", []string{"7", "1"}},
		{"input/go_spawn_count.ahoy", []string{"1", "0", "81"}},
	} {
		src, err := os.ReadFile(tc.fixture)
		if err != nil {
			t.Fatalf("reading fixture: %v", err)
		}
		out, err := compileSource(t, string(src), "-show_leaks", "-r")
		if err != nil {
			t.Fatalf("ASan build/run failed for %s: %v\n%s", tc.fixture, err, out)
		}
		if strings.Contains(out, "AddressSanitizer") {
			t.Fatalf("ASan reported a memory error for %s:\n%s", tc.fixture, out)
		}
		for _, want := range tc.want {
			if !strings.Contains(out, want) {
				t.Fatalf("ASan run output for %s missing %q:\n%s", tc.fixture, want, out)
			}
		}
	}
}

// TestConcurrencyAutoJoinOnParentWrite: a parent write to an array a task is
// reading inserts a join before the write. The task sees the old value, the
// parent's write happens after it, and no explicit wait is required.
func TestConcurrencyAutoJoinOnParentWrite(t *testing.T) {
	src := `
@ peek |a:array[int], out:array[int]| void do
	sleep(1)
	out[0] = a[0]
$
@ main || do
	a: array[int] = []
	out: array[int] = []
	a.push(0)
	out.push(99)
	ahoy peek(a, out)
	a[0] = 9
	print(out[0])
	print(a[0])
$
`
	out, err := compileSource(t, src, "-r")
	if err != nil {
		t.Fatalf("expected success, got %v\n%s", err, out)
	}
	if !strings.Contains(out, "0\n9") {
		t.Fatalf("expected task to read 0 before the parent write, got:\n%s", out)
	}
}

// TestConcurrencyExplicitWaitAllowsReuse documents the escape hatch: after
// ahoy_wait() the parent may read and write values the task owned.
func TestConcurrencyExplicitWaitAllowsReuse(t *testing.T) {
	src := `
@ fill |a:array[int]| void do
	a[0] = 41
$
@ main || do
	a: array[int] = []
	a.push(0)
	ahoy fill(a)
	ahoy_wait()
	a[0] = a[0] + 1
	print(a[0])
$
`
	out, err := compileSource(t, src, "-r")
	if err != nil {
		t.Fatalf("expected success, got %v\n%s", err, out)
	}
	if !strings.Contains(out, "42") {
		t.Fatalf("expected 42 in output:\n%s", out)
	}
}

// TestConcurrencyFailureDiagnostics pins the failure contract: a task that
// hits a fatal error reports the task, its spawn site and the failing line,
// cancels the rest of the group, and exits non-zero. A bounded join that
// misses its deadline reports the tasks still running instead of hanging.
// (The language has no try/catch, so failure aborts the process by design.)
func TestConcurrencyFailureDiagnostics(t *testing.T) {
	cases := []struct {
		name        string
		src         string
		want        []string
		maxDuration time.Duration
	}{
		{
			name: "panic_in_task",
			src: `
@ boom |n:int| int do
	panic("task exploded")
	return n
$
@ spin |ms:int| int do
	start: clock_ms()
	deadline: start + 5000.0
	loop while clock_ms() < deadline do
	$
	return 1
$
@ main || do
	a: ahoy spin(5000)
	r: ahoy boom(1)
	print(r)
$
`,
			want: []string{
				"PANIC: task exploded",
				"FATAL: task 'boom' failed",
				"spawned at concurrency_case.ahoy",
				"failed at  concurrency_case.ahoy",
				"group aborted; 1 other task(s) cancelled",
			},
		},
		{
			name: "bounds_error_in_task",
			src: `
@ bad |a:array[int]| int do
	return a[3]
$
@ main || do
	a: array[int] = []
	a.push(1)
	r: ahoy bad(a)
	print(r)
$
`,
			want: []string{
				"RUNTIME ERROR: Array bounds violation",
				"FATAL: task 'bad' failed",
				"spawned at concurrency_case.ahoy",
			},
		},
		{
			name: "bounded_join_times_out",
			src: `
@ spin |ms:int| int do
	start: clock_ms()
	deadline: start + 5000.0
	loop while clock_ms() < deadline do
	$
	return 1
$
@ main || do
	r: ahoy spin(5000)
	ahoy_wait(50)
	print(r)
$
`,
			want: []string{
				"FATAL: task group timed out after 50 ms",
				"1 task(s) still outstanding; group cancelled",
				"running 'spin'",
			},
			maxDuration: 3 * time.Second,
		},
		{
			name: "parloop_retry_gives_up",
			src: `
@ bad |start:int, end:int| bool do
	return false
$
@ main || do
	p: jobs(2)
	ok: p.parloop_retry(0, 10, &bad, 2)
	print(ok)
$
`,
			want: []string{
				"parloop_retry gave up after 2 attempt(s)",
				"chunk [0,5) still failing",
				"chunk [5,10) still failing",
				"\n0\n",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			out, err := compileSource(t, tc.src, "-r")
			elapsed := time.Since(start)
			// Failure and timeout abort the process; parloop_retry reports
			// through its return value and keeps running.
			expectFail := tc.name != "parloop_retry_gives_up"
			if expectFail && err == nil {
				t.Fatalf("expected a non-zero exit after the diagnostic, got success:\n%s", out)
			}
			if !expectFail && err != nil {
				t.Fatalf("expected success, got %v\n%s", err, out)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Fatalf("missing %q in output:\n%s", want, out)
				}
			}
			if tc.maxDuration > 0 && elapsed > tc.maxDuration {
				t.Fatalf("took %v, expected under %v (the deadline must not wait for the task)", elapsed, tc.maxDuration)
			}
		})
	}
}

// TestConcurrencyTaskSnapshot checks the ahoy_tasks()/ahoy_task_count()
// introspection path against a live group.
func TestConcurrencyTaskSnapshot(t *testing.T) {
	src := `
@ slow |n:int| int do
	start: clock_ms()
	deadline: start + 800.0
	loop while clock_ms() < deadline do
	$
	return n
$
@ main || do
	r: ahoy slow(7)
	n: ahoy_task_count()
	print(n)
	t: ahoy_tasks()
	print(t)
	ahoy_wait(5000)
	u: ahoy_tasks()
	print(u)
	m: ahoy_task_count()
	print(m)
	print(r)
$
`
	out, err := compileSource(t, src, "-r")
	if err != nil {
		t.Fatalf("expected success, got %v\n%s", err, out)
	}
	for _, want := range []string{
		"\n1\n",
		"group: 1 outstanding, failed=0 cancelled=0",
		"'slow' (spawned at concurrency_case.ahoy",
		"group: 0 outstanding, failed=0 cancelled=0",
		"\n0\n7\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in output:\n%s", want, out)
		}
	}
}

// TestConcurrencyParforRetryContract: a retry chunk must report a status;
// a void chunk is a compile error rather than a chunk that always "succeeds".
func TestConcurrencyParforRetryContract(t *testing.T) {
	expectCompileError(t, "parloop_retry_void_chunk", `
@ bad |start:int, end:int| void do
	print(start)
$
@ main || do
	p: jobs(1)
	ok: p.parloop_retry(0, 10, &bad, 2)
	print(ok)
$
`, "must return bool")
}
