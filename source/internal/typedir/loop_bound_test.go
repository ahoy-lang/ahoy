package typedir

import "testing"

// Cross-backend regression: `loop i:0 to expr` and `loop v in arr` evaluate
// their upper bound once. A body that appends to the iterated array must not
// extend the current traversal; newly appended elements wait for the next
// pass. `loop while` remains the explicit dynamic form.
const loopBoundSnapshotSrc = `program snap

@ main || do
	items: [1, 2]
	loop i:0 to items.length do
		print(i)
		when items.length < 4 then
			items.push(9)
		$
	$
	loop v in items do
		print(v)
		when items.length < 6 then
			items.push(8)
		$
	$
$
`

const loopBoundDynamicSrc = `program snap

@ main || do
	items: [1, 2]
	i: int = 0
	loop while i < items.length do
		print(i)
		when items.length < 4 then
			items.push(9)
		$
		i += 1
	$
$
`

func emitAndRunAll(t *testing.T, src string) (c11, llvm, wasm string) {
	t.Helper()
	p, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(p)

	code, err := EmitC11(p)
	if err != nil {
		t.Fatal(err)
	}
	c11 = compileAndRun(t, code)

	ir, err := EmitLLVMIR(p)
	if err != nil {
		t.Fatal(err)
	}
	llvm, err = compileAndRunLLVM(t, ir)
	if err != nil {
		t.Fatal(err)
	}

	binary, err := EmitWASM(p)
	if err != nil {
		t.Fatal(err)
	}
	wasm, err = runWASM(t, binary)
	if err != nil {
		t.Fatal(err)
	}
	return
}

func TestLoopBoundsSnapshottedAcrossBackends(t *testing.T) {
	c11, llvm, wasm := emitAndRunAll(t, loopBoundSnapshotSrc)
	const want = "0\n1\n1\n2\n9\n9\n"
	if c11 != want {
		t.Errorf("C11 snapshot output %q, want %q", c11, want)
	}
	if llvm != want {
		t.Errorf("LLVM snapshot output %q, want %q", llvm, want)
	}
	if wasm != want {
		t.Errorf("WASM snapshot output %q, want %q", wasm, want)
	}
}

func TestWhileLoopStaysDynamicAcrossBackends(t *testing.T) {
	c11, llvm, wasm := emitAndRunAll(t, loopBoundDynamicSrc)
	const want = "0\n1\n2\n3\n"
	if c11 != want {
		t.Errorf("C11 while output %q, want %q", c11, want)
	}
	if llvm != want {
		t.Errorf("LLVM while output %q, want %q", llvm, want)
	}
	if wasm != want {
		t.Errorf("WASM while output %q, want %q", wasm, want)
	}
}
