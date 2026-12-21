package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustCompileSource(t *testing.T, src string, want ...string) string {
	t.Helper()
	out, err := compileSource(t, src, "-r")
	if err != nil {
		t.Fatalf("compile/run failed: %v\n%s", err, out)
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Fatalf("output missing %q:\n%s", w, out)
		}
	}
	return out
}

func TestDictGetRemoveDelete(t *testing.T) {
	mustCompileSource(t, `
@ main || do
  d: dict<string,int> = <"zero": 0, "one": 1>
  print(d.has("zero"))
  print(d.get("zero", -1))
  print(d.get("missing", -7))
  print(d.remove("one"))
  print(d.has("one"))
  print(d.delete("zero"))
  print(d.size())
  e: dict<string,string> = <"a": "A">
  print(e.get("a", "?"))
  print(e.get("z", "?"))
  print(e.keys())
  print(e.values())
$
`, "1\n", "0\n", "-7\n", "\n1\n", "1\n", "0\n", "A\n", "?\n", "[\"a\"]", "[\"A\"]")
}

func TestDictKeysValuesRelease(t *testing.T) {
	out, err := compileSource(t, `
@ main || do
  d: dict<string,int> = <"zero": 0, "one": 1>
  ks: array[string] = d.keys()
  print(ks.length)
  print(d.get("zero", -1))
  print(d.has("zero"))
  d.remove("one")
  print(d.keys())
$
`, "-release", "-r")
	if err != nil {
		t.Fatalf("release build failed: %v\n%s", err, out)
	}
	for _, want := range []string{"2\n", "0\n", "1\n", "[\"zero\"]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("release output missing %q:\n%s", want, out)
		}
	}
}

func TestGenericStructsAndCollections(t *testing.T) {
	mustCompileSource(t, `
struct Box[T]:
  value:T
$
struct Pair[K, V]:
  key:K
  value:V
$
struct Queue[T]:
  items:array[T]
$
struct Nested[T]:
  inner:Box[T]
$
@ (q Queue[T]) push |v:T| void do
  q.items.push(v)
$
@ (q Queue[T]) size || int do
  return q.items.length
$
@ main || do
  b: Box[string] = Box{value: "hi"}
  p: Pair[string,int] = Pair{key: "a", value: 7}
  q: Queue[int] = Queue{items: []}
  n: Nested[int] = Nested{inner: Box{value: 5}}
  q.push(3)
  q.push(4)
  print(b.value)
  print(p.key)
  print(p.value)
  print(q.size())
  print(q.items[1])
  print(n.inner.value)
$
`, "hi\n", "a\n", "7\n", "2\n", "4\n", "5\n")
}

func TestGenericMutualRecursion(t *testing.T) {
	mustCompileSource(t, `
@ even[T: numeric] |n:T| bool do
  if n <= 0 then return true $
  return odd(n - 1)
$
@ odd[T: numeric] |n:T| bool do
  if n <= 0 then return false $
  return even(n - 1)
$
@ main || do
  print(even(4))
  print(odd(4))
  print(even(3))
$
`, "1\n0\n0\n")
}

func TestGenericConstraintDiagnostic(t *testing.T) {
	out, err := compileSource(t, `
struct Nums[T: numeric]:
  value:T
$
@ main || do
  z: Nums[string] = Nums{value: "x"}
  print(z.value)
$
`)
	if err == nil || !strings.Contains(out, "does not allow type") {
		t.Fatalf("expected constraint diagnostic, got err=%v:\n%s", err, out)
	}
	out, err = compileSource(t, `
@ twice[T: numeric] |x:T| T do
  return x + x
$
@ main || do
  print(twice("x"))
$
`)
	if err == nil || !strings.Contains(out, "generic parameter 'T' of 'twice' does not allow type 'string'") {
		t.Fatalf("expected function constraint diagnostic, got err=%v:\n%s", err, out)
	}
	mustCompileSource(t, `
@ twice[T: int|float] |x:T| T do
  return x + x
$
@ main || do
  print(twice(3))
  print(twice(1.5))
$
`, "6\n", "3\n")
}

func TestMixedGenericAndDefaultDiagnostics(t *testing.T) {
	// Generic and concrete parameters may be mixed; the generic argument is
	// specialized while the typed parameter stays as declared.
	out, err := compileSource(t, `
@ pick[T] |x:T, factor:float| T do
  return x
$
@ main || do
  print(pick(3, 2.0), pick("ok", 2.0))
$
`, "-r")
	if err != nil || !strings.Contains(out, "3 ok") {
		t.Fatalf("mixed generic/typed parameters should compile and run, got err=%v:\n%s", err, out)
	}
	out, err = compileSource(t, `
@ add |a, b=1| infer do
  return a + b
$
@ main || do
  print(add(2))
$
`)
	if err == nil || !strings.Contains(out, "default parameter") {
		t.Fatalf("expected default-parameter diagnostic, got err=%v:\n%s", err, out)
	}
}

func TestArraySortByIndexFind(t *testing.T) {
	mustCompileSource(t, `
@ main || do
  xs: [3, 1, 2]
  print(xs.index_of(2))
  print(xs.index_of(9))
  fs: [1.5, 3.5, 2.5]
  print(fs.index_of(3.5))
  print(fs.sort_by(x do x))
  ss: array[string] = ["b", "a", "c"]
  print(ss.index_of("b"))
  print(ss.find("c"))
  print(xs.sort_by(x do -x))
$
`, "2\n", "-1\n", "1\n", "[1.500000, 2.500000, 3.500000]", "0\n", "c\n", "[3, 2, 1]")
}

func TestSortByStructField(t *testing.T) {
	mustCompileSource(t, `
struct Item:
  hp:int
  name:string
$
@ main || do
  xs: array[Item] = [Item{hp: 3, name: "c"}, Item{hp: 1, name: "a"}, Item{hp: 2, name: "b"}]
  xs.sort_by(it do it.hp)
  loop x in xs do
    print(x.name)
  $
$
`, "a\n", "b\n", "c\n")
}

func TestLoopStep(t *testing.T) {
	mustCompileSource(t, `
@ main || do
  loop i:0 to 10 step:2 do
    print(i)
  $
  loop j:9 to 0 step:-3 do
    print(j)
  $
$
`, "0\n2\n4\n6\n8\n", "9\n6\n3\n")
}

func TestLoopStepZeroIsDiagnosed(t *testing.T) {
	out, err := compileSource(t, `
@ main || do
  loop i:0 to 5 step:0 do
    print(i)
  $
$
`, "-r")
	if err == nil || !strings.Contains(out, "loop step is zero") {
		t.Fatalf("zero step was not diagnosed (err=%v):\n%s", err, out)
	}
}

func TestPrintMethodAndCallResults(t *testing.T) {
	mustCompileSource(t, `
@ id |s:string| string do
  return s
$
@ main || do
  h: string = "abc"
  print(h.upper())
  print(id("xy"))
  print(id("q").upper())
$
`, "ABC\n", "xy\n", "Q\n")
}

func TestStringEmptyNeedleAndPad(t *testing.T) {
	mustCompileSource(t, `
@ main || do
  print("abc".replace("", "-"))
  print("abc".count(""))
  print("42".lpad(5, ""))
  print("42".rpad(5, ""))
  print("42".pad(6, ""))
  print("42".lpad(5, "0"))
  print("42".rpad(5, "0"))
  print("42".pad(6, "*"))
  xs: array[string] = "a,b".split(",")
  print(xs.length)
$
`, "abc\n0\n42\n42\n42\n", "00042\n", "42000\n", "**42**\n", "2\n")
}

func TestRecursivePrintFormatter(t *testing.T) {
	mustCompileSource(t, `
@ main || do
  print([3000000000])
  print([[1, 2], [3, 4]])
  print([true, false])
  d: dict<string,int> = <"zero": 0, "big": 3000000000>
  print(d)
  s: array[string] = ["a", "q"]
  print(s)
$
`, "[3000000000]", "[[1, 2], [3, 4]]", "[1, 0]", "{\"zero\": 0, \"big\": 3000000000}", "[\"a\", \"q\"]")
}

func TestJSONRoundTrip(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.json")
	if err := os.WriteFile(in, []byte(`{"name":"a\nb","n":3.5,"ok":true,"arr":[1,"x",null],"u":"\u00e9"}`), 0644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out.json")
	src := fmt.Sprintf(`
@ main || do
  j: json = null
  err: error = null
  j, err := read_json("%s")
  if err then
    print(err)
    return
  $
  print(j)
  e: error = write_json("%s", j)
  if e then
    print(e)
    return
  $
  print("written")
$
`, in, out)
	mustCompileSource(t, src, `"name":"a\nb"`, `"n":3.5`, `"u":"é"`, "written")
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("reading round-trip output: %v", err)
	}
	if !strings.Contains(string(got), `"name":"a\nb"`) {
		t.Fatalf("round-trip JSON lost escaping: %s", got)
	}
}

func TestJSONRejectsMalformedInput(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"a": }`), 0644); err != nil {
		t.Fatal(err)
	}
	out, err := compileSource(t, fmt.Sprintf(`
@ main || do
  j: json = null
  e: error = null
  j, e := read_json("%s")
  if e then print(e) $
$
`, bad), "-r")
	if err != nil {
		t.Fatalf("compile/run failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "expected number") {
		t.Fatalf("malformed JSON did not report a parse error:\n%s", out)
	}
}

func TestASanContainerOwnership(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"slice_dupe_float", `
@ main || do
  xs: array[float] = [1.500000, 2.500000, 3.500000]
  ys: array[float] = xs.slice(0, 2)
  zs: array[float] = xs.dupe()
  print(ys[0] + zs[0])
$
`},
		{"filter_fill_insert_float", `
@ main || do
  xs: array[float] = [1.5, 2.5]
  ys: array[float] = xs.filter(x do x > 1.0)
  xs.fill(2.5, 3)
  xs.insert(1, 4.5)
  print(ys.length + xs.length)
$
`},
		{"string_slice_fill_insert", `
@ main || do
  xs: array[string] = ["a", "b", "c"]
  ys: array[string] = xs.slice(0, 2)
  zs: array[string] = xs.dupe()
  xs.fill("z", 2)
  xs.insert(0, "q")
  print(ys.length + zs.length + xs.length)
$
`},
		{"mutation_leaks", `
@ main || do
  xs: array[string] = ["a", "b", "c"]
  xs.remove(1)
  xs.clear()
  d: dict<string,string> = <"a": "A", "b": "B">
  d.clear()
  ys: array[string] = ["x", "y"]
  y: string = ys.pop()
  print(y)
  print(xs.length)
$
`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := compileSource(t, tc.src, "-show_leaks", "-r")
			if err != nil {
				t.Fatalf("ASan run failed: %v\n%s", err, out)
			}
			if strings.Contains(out, "AddressSanitizer") || strings.Contains(out, "LeakSanitizer") {
				t.Fatalf("ASan reported an error:\n%s", out)
			}
		})
	}
}

func TestGroupedConstants(t *testing.T) {
	mustCompileSource(t, `
(A = 1, B, C = 3)::int = 2
(D, E)::float = 1.5
@ main || do
  print(A, B, C, D, E)
$
`, "1 2 3 1.5 1.5")
}

func TestGroupedConstantsTypedIR(t *testing.T) {
	out, err := compileSource(t, `
(A = 1, B, C = 3)::int = 2
@ main || do
  print(A, B, C)
$
`, "-r", "-typed-ir")
	if err != nil {
		t.Fatalf("typed-IR compile/run failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "1 2 3") {
		t.Fatalf("typed-IR grouped constants output missing values:\n%s", out)
	}
}

func TestGroupedConstantLowercaseDiagnostic(t *testing.T) {
	out, err := compileSource(t, `
my_const::int= 102
@ main || do
  print(my_const)
$
`)
	if err == nil || !strings.Contains(out, "must be SCREAMING_SNAKE_CASE") {
		t.Fatalf("expected lowercase-constant diagnostic (err=%v):\n%s", err, out)
	}
}
