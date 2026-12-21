package typedir

import "testing"

// 15.4: the typed-IR C11 backend supports the same f-string format specs as
// the legacy generator (float precision/width/alignment/fill/sign, integer
// grouping/bases/zero padding and string precision/alignment).
func TestFStringFormatSpecsC11(t *testing.T) {
	src := `program fspec

@ main ||:
	x: float = 3.14159
	y: float = -12.5
	n: int = 1234567
	u: u64 = 18446744073709551615
	s: string = "héllo"
	print(f"[{x:.2f}] [{x:8.2f}] [{x:<8.2f}] [{x:^8.2f}] [{y:+.1f}]")
	print(f"[{n:,d}] [{n:#x}] [{n:#010x}] [{n:b}] [{n:08d}] [{u}]")
	print(f"[{s:.2}] [{s:>8}] [{s:*^8}] [{123:o}] [{65:c}]")
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	want := "[3.14] [    3.14] [3.14    ] [  3.14  ] [-12.5]\n" +
		"[1,234,567] [0x12d687] [0x0012d687] [100101101011010000111] [01234567] [18446744073709551615]\n" +
		"[hé] [   héllo] [*héllo**] [173] [A]\n"
	if got := compileAndRun(t, c); got != want {
		t.Fatalf("typed-IR format spec output mismatch\n got: %q\nwant: %q", got, want)
	}
}
