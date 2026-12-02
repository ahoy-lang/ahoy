package typedir

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func compileAndRunLLVM(t *testing.T, ir string) (string, error) {
	t.Helper()
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang not available")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "program.ll")
	exe := filepath.Join(dir, "program")
	if err := os.WriteFile(source, []byte(ir), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(clang, "-O0", source, "-o", exe, "-lm")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clang failed: %v\n%s\nIR:\n%s", err, out, ir)
	}
	run := exec.Command(exe)
	out, err := run.CombinedOutput()
	return string(out), err
}

// TestLLVMBackendParityWithC11 compiles the same optimized typed IR through
// the LLVM IR backend and the C11 backend and compares observable output.
func TestLLVMBackendParityWithC11(t *testing.T) {
	src := `program llvm_parity

@ add |a:int, b:int| int do
    return a + b
$

@ classify |x:int| string do
    when x < 0 then
        return "negative"
    $
    elif x is 0 then
        return "zero"
    $
    else
        return "positive"
    $
$

@ main || do
    total: int = 0
    loop i: 0 to 5 do
        total = add(total, i)
    $
    print(total)
    print(classify(-2))
    print(classify(0))
    print(classify(3))
    flag: bool = total > 5 and true
    when flag then
        print("yes")
    $
    else
        print("no")
    $
    value: int = flag ?? 42 : 7
    print(value)
    print(1.5)
    print(true)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	want := compileAndRun(t, c)
	ir, err := EmitLLVMIR(program)
	if err != nil {
		t.Fatal(err)
	}
	got, err := compileAndRunLLVM(t, ir)
	if err != nil {
		t.Fatalf("LLVM program failed: %v (%q)", err, got)
	}
	if got != want {
		t.Fatalf("LLVM output %q, C11 output %q", got, want)
	}
}

// TestLLVMBackendDeferAndTuples checks the newly supported defer and
// multiple-return paths against the C11 backend's observable behaviour.
func TestLLVMBackendDeferAndTuples(t *testing.T) {
	src := `program llvm_more

@ divmod |a:int, b:int| int, int do
    defer print("cleanup")
    q: int = a / b
    r: int = a % b
    return q, r
$

@ main || do
    q: int = 0
    r: int = 0
    q, r = divmod(17, 5)
    print(q, r)
    divmod(9, 4)
    print(q, r)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	want := compileAndRun(t, c)
	ir, err := EmitLLVMIR(program)
	if err != nil {
		t.Fatal(err)
	}
	got, err := compileAndRunLLVM(t, ir)
	if err != nil {
		t.Fatalf("LLVM program failed: %v (%q)", err, got)
	}
	if got != want {
		t.Fatalf("LLVM output %q, C11 output %q", got, want)
	}
}

// TestLLVMBackendArrays checks array literal, indexing, length, push and
// printing against the C11 backend's observable output.
func TestLLVMBackendArrays(t *testing.T) {
	src := `program llvm_arrays

@ main || do
    xs: array[int] = [1, 2, 3]
    print(xs)
    print(xs.length())
    xs[0] = 9
    v: int = xs[0]
    print(v)
    xs.push(4)
    print(xs.length())
    print(xs)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	want := compileAndRun(t, c)
	ir, err := EmitLLVMIR(program)
	if err != nil {
		t.Fatal(err)
	}
	got, err := compileAndRunLLVM(t, ir)
	if err != nil {
		t.Fatalf("LLVM program failed: %v (%q)", err, got)
	}
	if got != want {
		t.Fatalf("LLVM output %q, C11 output %q", got, want)
	}
}

func TestLLVMBackendStructs(t *testing.T) {
	src := `program llvm_structs

struct P:
    x: int
    y: string
$

@ main || do
    p: P = P{x: 3, y: "ok"}
    print(p.x)
    print(p.y)
    p.x = 9
    v: int = p.x
    print(v)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	want := compileAndRun(t, c)
	ir, err := EmitLLVMIR(program)
	if err != nil {
		t.Fatal(err)
	}
	got, err := compileAndRunLLVM(t, ir)
	if err != nil {
		t.Fatalf("LLVM program failed: %v (%q)", err, got)
	}
	if got != want {
		t.Fatalf("LLVM output %q, C11 output %q", got, want)
	}
}

// TestLLVMBackendRejectsUnsupportedIR checks that features outside the LLVM
// scalar subset fail explicitly instead of being silently miscompiled.
func TestLLVMBackendFilterFind(t *testing.T) {
	src := `program llvm_filter
@ main || do
 xs: array[int] = [1, 2, 3]
 ys: array[int] = xs.filter(x do x > 1)
 print(ys)
 z: int = xs.find(x do x > 1)
 print(z)
$
`
	p, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(p)
	c11, err := EmitC11(p)
	if err != nil {
		t.Fatal(err)
	}
	want := compileAndRun(t, c11)
	ir, err := EmitLLVMIR(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := compileAndRunLLVM(t, ir)
	if err != nil || got != want {
		t.Fatalf("LLVM filter/find %q (%v), C11 %q", got, err, want)
	}
}

func TestLLVMBackendPredicates(t *testing.T) {
	src := `program llvm_pred
@ main || do
 xs: array[int] = [1, 2, 3]
 a: bool = xs.all(x do x > 0)
 b: bool = xs.any(x do x > 2)
 c: int = xs.count_if(x do x > 1)
 print(a, b, c)
$
`
	p, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(p)
	c11, err := EmitC11(p)
	if err != nil {
		t.Fatal(err)
	}
	want := compileAndRun(t, c11)
	ir, err := EmitLLVMIR(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := compileAndRunLLVM(t, ir)
	if err != nil || got != want {
		t.Fatalf("LLVM predicates %q (%v), C11 %q", got, err, want)
	}
}

func TestLLVMBackendLiveViewWrites(t *testing.T) {
	src := `program llvm_liveview
@ main || do
 xs: array[int] = [1, 2, 3]
 v: view[int] = xs.view(0, 3)
 v[0] = 9
 print(xs[0])
$
`
	p, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(p)
	c11, err := EmitC11(p)
	if err != nil {
		t.Fatal(err)
	}
	want := compileAndRun(t, c11)
	ir, err := EmitLLVMIR(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := compileAndRunLLVM(t, ir)
	if err != nil || got != want {
		t.Fatalf("LLVM live view %q (%v), C11 %q", got, err, want)
	}
}

func TestLLVMBackendViews(t *testing.T) {
	src := `program llvm_view
@ main || do
 xs: array[int] = [1, 2, 3]
 v: view[int] = xs.view(1, 3)
 print(v.length())
 print(v[0])
$
`
	p, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(p)
	c, err := EmitC11(p)
	if err != nil {
		t.Fatal(err)
	}
	want := compileAndRun(t, c)
	ir, err := EmitLLVMIR(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := compileAndRunLLVM(t, ir)
	if err != nil || got != want {
		t.Fatalf("LLVM view %q (%v), C11 %q", got, err, want)
	}
}

func TestLLVMBackendBuffers(t *testing.T) {
	src := `program llvm_buffer

@ main || do
    b: buffer[int] = buffer(3)
    print(b.length())
    b[0] = 7
    print(b[0])
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	want := compileAndRun(t, c)
	ir, err := EmitLLVMIR(program)
	if err != nil {
		t.Fatal(err)
	}
	got, err := compileAndRunLLVM(t, ir)
	if err != nil || got != want {
		t.Fatalf("LLVM buffer output %q (%v), C11 %q", got, err, want)
	}
}

func TestLLVMBackendForIn(t *testing.T) {
	src := `program llvm_forin

@ main || do
    xs: array[int] = [1, 2, 3]
    loop x in xs do
        print(x)
    $
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	want := compileAndRun(t, c)
	ir, err := EmitLLVMIR(program)
	if err != nil {
		t.Fatal(err)
	}
	got, err := compileAndRunLLVM(t, ir)
	if err != nil || got != want {
		t.Fatalf("LLVM for-in output %q (%v), C11 %q", got, err, want)
	}
}

func TestLLVMBackendDicts(t *testing.T) {
	src := `program llvm_dicts

@ main || do
    d: dict[string, int] = {"a": 1, "b": 2}
    print(d["a"])
    d["a"] = 9
    print(d["a"])
    print(d.length)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	want := compileAndRun(t, c)
	ir, err := EmitLLVMIR(program)
	if err != nil {
		t.Fatal(err)
	}
	got, err := compileAndRunLLVM(t, ir)
	if err != nil {
		t.Fatalf("LLVM program failed: %v (%q)", err, got)
	}
	if got != want {
		t.Fatalf("LLVM output %q, C11 output %q", got, want)
	}
}

func TestLLVMBackendBoolDict(t *testing.T) {
	src := `program llvm_booldict

@ main || do
    d: dict[string, bool] = {"a": true}
    print(d["a"])
    d["a"] = false
    print(d["a"])
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	want := compileAndRun(t, c)
	ir, err := EmitLLVMIR(program)
	if err != nil {
		t.Fatal(err)
	}
	got, err := compileAndRunLLVM(t, ir)
	if err != nil || got != want {
		t.Fatalf("LLVM bool dict output %q (%v), C11 %q", got, err, want)
	}
}

func TestLLVMBackendDebugMetadata(t *testing.T) {
	src := `program llvm_dbg

@ main || do
    print(7)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	ir, err := EmitLLVMIR(program)
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{
		"!llvm.dbg.cu", "!DISubprogram", "!DILocation", ", !dbg !",
		"@__ahoy_file", "@__ahoy_line", "@__ahoy_func", "ahoy_setup_signal_handlers",
	} {
		if !strings.Contains(ir, needle) {
			t.Fatalf("LLVM IR is missing %s", needle)
		}
	}
	if _, err := compileAndRunLLVM(t, ir); err != nil {
		t.Fatalf("IR with debug metadata failed to compile: %v", err)
	}
}

func TestLLVMBackendRejectsUnsupportedIR(t *testing.T) {
	src := `program llvm_unsupported

@ main || do
    xs: array[int] = [1, 2]
    ys: array[int] = xs.map(x do x + 1)
    print(ys[0])
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	if _, err := EmitLLVMIR(program); err == nil {
		t.Fatal("expected an explicit LLVM backend error for map")
	} else if !strings.Contains(err.Error(), "does not support") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestBackendRegistry(t *testing.T) {
	for _, name := range []string{"c11", "llvm-ir", "llvm"} {
		backend, err := BackendByName(name)
		if err != nil || backend == nil {
			t.Fatalf("BackendByName(%q): %v", name, err)
		}
	}
	if _, err := BackendByName("nope"); err == nil {
		t.Fatal("unknown backend name should fail")
	}
	c11, _ := BackendByName("c11")
	llvm, _ := BackendByName("llvm-ir")
	if c11.Name() != "c11" || llvm.Name() != "llvm-ir" {
		t.Fatalf("unexpected backend names: %q %q", c11.Name(), llvm.Name())
	}
}
