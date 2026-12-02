package typedir

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const wasmRunner = `
const fs = require('fs');
const bytes = fs.readFileSync(process.argv[2]);
const out = [];
const imports = { env: {
  print_i32: (v) => out.push(String(v)),
  print_f64: (v) => out.push(String(v)),
  print_bool: (v) => out.push(v ? "true" : "false"),
  print_str: (ptr, len) => out.push(new TextDecoder().decode(new Uint8Array(memory.buffer, ptr, len))),
  ahoy_crash: (ptr, len) => {
    const mem = inst.exports.memory.buffer;
    const text = (p, l) => new TextDecoder().decode(new Uint8Array(mem, p, l));
    let where = "";
    if (inst.exports.__ahoy_loc !== undefined && inst.exports.__ahoy_loc_table !== undefined) {
      const dv = new DataView(mem);
      const base = inst.exports.__ahoy_loc_table.value + inst.exports.__ahoy_loc.value * 20;
      where = " at " + text(dv.getInt32(base, true), dv.getInt32(base + 4, true)) +
              ":" + dv.getInt32(base + 8, true) +
              " in " + text(dv.getInt32(base + 12, true), dv.getInt32(base + 16, true));
    }
    throw new Error("WASM crash: " + text(ptr, len) + where);
  }
}};
const mod = new WebAssembly.Module(bytes);
const inst = new WebAssembly.Instance(mod, imports);
const memory = inst.exports.memory;
inst.exports.main();
process.stdout.write(out.join("\n") + "\n");
`

func runWASM(t *testing.T, wasm []byte) (string, error) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	dir := t.TempDir()
	wasmPath := filepath.Join(dir, "program.wasm")
	jsPath := filepath.Join(dir, "run.js")
	if err := os.WriteFile(wasmPath, wasm, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsPath, []byte(wasmRunner), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, jsPath, wasmPath).CombinedOutput()
	return string(out), err
}

func TestWASMBackendRunsScalarProgram(t *testing.T) {
	src := `program wasm_probe

@ add |a:int, b:int| int do
    return a + b
$

@ main || do
    x: int = 6 * 7
    print(x)
    y: int = add(x, 1)
    print(y)
    loop i: 0 to 3 do
        print(i)
    $
    when x > 10 then
        print(1)
    $
    else
        print(0)
    $
    print(true)
    print("wasm strings")
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	wasm, err := EmitWASM(program)
	if err != nil {
		t.Fatal(err)
	}
	if len(wasm) < 8 || string(wasm[:4]) != "\x00asm" {
		t.Fatal("emitted module is not a WASM binary")
	}
	got, err := runWASM(t, wasm)
	if err != nil {
		t.Fatalf("node failed: %v (%q)", err, got)
	}
	want := "42\n43\n0\n1\n2\n1\ntrue\nwasm strings\n"
	if got != want {
		t.Fatalf("WASM output %q, want %q", got, want)
	}
}

func TestWASMBackendFilterFind(t *testing.T) {
	src := `program wasm_filter
@ main || do
 xs: array[int] = [1, 2, 3]
 ys: array[int] = xs.filter(x do x > 1)
 print(ys.length())
 z: int = xs.find(x do x > 1)
 print(z)
$
`
	p, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(p)
	m, err := EmitWASM(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := runWASM(t, m)
	if err != nil || got != "2\n2\n" {
		t.Fatalf("WASM filter/find = %q (%v)", got, err)
	}
}

func TestWASMBackendPredicates(t *testing.T) {
	src := `program wasm_pred
@ main || do
 xs: array[int] = [1, 2, 3]
 print(xs.all(x do x > 0))
 print(xs.any(x do x > 2))
 print(xs.count_if(x do x > 1))
$
`
	p, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(p)
	m, err := EmitWASM(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := runWASM(t, m)
	if err != nil || got != "true\ntrue\n2\n" {
		t.Fatalf("WASM predicates = %q (%v)", got, err)
	}
}

func TestWASMBackendLiveViewWrites(t *testing.T) {
	src := `program wasm_liveview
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
	m, err := EmitWASM(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := runWASM(t, m)
	if err != nil || got != "9\n" {
		t.Fatalf("WASM live view = %q (%v)", got, err)
	}
}

func TestWASMBackendViews(t *testing.T) {
	src := `program wasm_view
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
	m, err := EmitWASM(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := runWASM(t, m)
	if err != nil || got != "2\n2\n" {
		t.Fatalf("WASM view = %q (%v)", got, err)
	}
}

func TestWASMBackendBuffers(t *testing.T) {
	src := `program wasm_buffer
@ main || do
 b: buffer[int] = buffer(3)
 print(b.length())
 b[0] = 7
 print(b[0])
$
`
	p, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(p)
	m, err := EmitWASM(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := runWASM(t, m)
	if err != nil || got != "3\n7\n" {
		t.Fatalf("WASM buffer = %q (%v)", got, err)
	}
}

func TestWASMBackendStringArrays(t *testing.T) {
	src := `program wasm_strarr

@ main || do
    xs: array[string] = ["a", "b"]
    print(xs)
    print(xs[0])
    xs[0] = "z"
    print(xs[0])
$
`
	p, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(p)
	m, err := EmitWASM(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := runWASM(t, m)
	if err != nil {
		t.Fatalf("node: %v (%q)", err, got)
	}
	if !strings.Contains(got, "a") || !strings.Contains(got, "b") || !strings.Contains(got, "z") {
		t.Fatalf("WASM string array = %q", got)
	}
}

func TestWASMBackendFloatArrays(t *testing.T) {
	src := `program wasm_floats

@ main || do
    xs: array[float] = [1.5, 2.5]
    print(xs)
    xs[0] = 3.5
    print(xs[0])
$
`
	p, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(p)
	m, err := EmitWASM(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := runWASM(t, m)
	// The host runner logs each print call on its own line; the values and
	// order are what matter for this backend subset test.
	if err != nil || got != "[\n1.5\n, \n2.5\n]\n\n3.5\n" {
		t.Fatalf("WASM float array = %q (%v)", got, err)
	}
}

func TestWASMBackendForIn(t *testing.T) {
	src := `program wasm_forin
@ main || do
 xs: array[int] = [1, 2, 3]
 loop x in xs do print(x) $
$
`
	p, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(p)
	m, err := EmitWASM(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := runWASM(t, m)
	if err != nil || got != "1\n2\n3\n" {
		t.Fatalf("WASM for-in = %q (%v)", got, err)
	}
}

func TestWASMBackendBoundsCrash(t *testing.T) {
	src := `program wasm_oob
@ main || do
    xs: array[int] = [1]
    print(xs[4])
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	module, err := EmitWASM(program)
	if err != nil {
		t.Fatal(err)
	}
	out, err := runWASM(t, module)
	if err == nil || !strings.Contains(out+err.Error(), "array bounds violation") {
		t.Fatalf("expected WASM bounds crash, got %q (%v)", out, err)
	}
	// The C11 backend reports the exact Ahoy statement through
	// __ahoy_file/__ahoy_line/__ahoy_func. The WASM table must carry the same
	// attribution so host crash reports are equally useful.
	if !strings.Contains(out+err.Error(), "test.ahoy:4 in main") {
		t.Fatalf("WASM crash did not carry the Ahoy location: %q (%v)", out, err)
	}
}

func TestWASMBackendStringVariables(t *testing.T) {
	src := `program wasm_strings

@ main || do
    s: string = "hello"
    print(s)
    t: string = s + " world"
    print(t)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	module, err := EmitWASM(program)
	if err != nil {
		t.Fatal(err)
	}
	got, err := runWASM(t, module)
	if err != nil {
		t.Fatalf("node failed: %v (%q)", err, got)
	}
	if got != "hello\nhello world\n" {
		t.Fatalf("WASM string output = %q", got)
	}
}

func TestWASMBackendStructs(t *testing.T) {
	src := `program wasm_structs

struct P:
    x: int
    y: int
$

@ main || do
    p: P = P{x: 3, y: 4}
    print(p.x)
    print(p.y)
    p.x = 9
    print(p.x)
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	module, err := EmitWASM(program)
	if err != nil {
		t.Fatal(err)
	}
	got, err := runWASM(t, module)
	if err != nil {
		t.Fatalf("node failed: %v (%q)", err, got)
	}
	if got != "3\n4\n9\n" {
		t.Fatalf("WASM struct output = %q", got)
	}
}

func TestWASMBackendDicts(t *testing.T) {
	src := `program wasm_dicts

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
	module, err := EmitWASM(program)
	if err != nil {
		t.Fatal(err)
	}
	got, err := runWASM(t, module)
	if err != nil {
		t.Fatalf("node failed: %v (%q)", err, got)
	}
	if got != "1\n9\n2\n" {
		t.Fatalf("WASM dict output = %q", got)
	}
}

func TestWASMBackendArrays(t *testing.T) {
	src := `program wasm_arrays

@ main || do
    xs: array[int] = [1, 2, 3]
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
	module, err := EmitWASM(program)
	if err != nil {
		t.Fatal(err)
	}
	got, err := runWASM(t, module)
	if err != nil {
		t.Fatalf("node failed: %v (%q)", err, got)
	}
	for _, needle := range []string{"3", "9", "4", "[", "]"} {
		if !strings.Contains(got, needle) {
			t.Fatalf("WASM output %q missing %q", got, needle)
		}
	}
}

func TestWASMBackendRejectsUnsupportedIR(t *testing.T) {
	src := `program wasm_unsupported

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
	if _, err := EmitWASM(program); err == nil {
		t.Fatal("expected an explicit WASM backend error for map")
	} else if !strings.Contains(err.Error(), "does not support") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestWASMBackendRegistry(t *testing.T) {
	backend, err := BackendByName("wasm")
	if err != nil || backend.Name() != "wasm" {
		t.Fatalf("BackendByName(wasm): %v %v", backend, err)
	}
}

func TestWASMBackendCrashLocationNamesHelper(t *testing.T) {
	src := `program wasm_oob_helper
@ fetch |i:int| int do
    xs: array[int] = [1]
    return xs[i]
$

@ main || do
    print(fetch(4))
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	module, err := EmitWASM(program)
	if err != nil {
		t.Fatal(err)
	}
	out, err := runWASM(t, module)
	if err == nil || !strings.Contains(out+err.Error(), "test.ahoy:4 in fetch") {
		t.Fatalf("WASM helper crash location = %q (%v)", out, err)
	}
}
