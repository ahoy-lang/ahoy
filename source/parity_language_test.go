package main

import (
	"os/exec"
	"strings"
	"testing"

	ahoy "ahoy"
)

func runAhoyForTest(t *testing.T, src string) string {
	t.Helper()
	withoutArenaMarks(t)
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "parity.ahoy")
	header, files := generateC(ast, "parity.ahoy")
	exe := compileGeneratedUnity(t, buildUnityC(header, files))
	out, err := exec.Command(exe).CombinedOutput()
	if err != nil {
		t.Fatalf("program failed: %v\n%s", err, out)
	}
	return string(out)
}

func TestMultilineRawStringPreservesLiteralContent(t *testing.T) {
	// 15.5: backtick strings span lines without escape processing and keep
	// their interior whitespace/newlines.
	src := "program rawtest\n@ main || do\n" +
		"  a: raw_string = `first\nsecond`\n" +
		"  b: string = `line with \\n literal`\n" +
		"  print(a)\n" +
		"  print(a.length)\n" +
		"  print(b)\n" +
		"$\n"
	got := runAhoyForTest(t, src)
	want := "first\nsecond\n12\nline with \\n literal\n"
	if got != want {
		t.Fatalf("multiline raw output mismatch\n got: %q\nwant: %q", got, want)
	}
}

func TestUnicodeAndGraphemeAPIs(t *testing.T) {
	// 15.3: codepoint/grapheme indices, slicing, validation, Unicode casing
	// and 4-byte from_code.
	src := `program unitest
@ main || do
  s: string = "héllo😀"
  g: string = "é"
  flag: string = "🇫🇷"
  fam: string = "👨‍👩‍👧‍👦"
  print(s.length, s.codepoint_len(), s.grapheme_len())
  print(s.codepoint_at(1), from_code(s.codepoint_at(5)))
  print(s.codepoint_slice(1, 4), s.grapheme_at(1), s.reverse_graphemes())
  print(s.grapheme_slice(1, 3), g.grapheme_len(), flag.grapheme_len(), fam.grapheme_len())
  print(s.is_valid_utf8(), "HÉLLO ΚΌΣΜΟΣ ПРИВЕТ".lower_unicode(), "héllo".upper_unicode())
  gs: array[string] = g.graphemes()
  print(gs.length, gs[0])
$
`
	got := runAhoyForTest(t, src)
	want := "10 6 6\n" +
		"233 😀\n" +
		"éll é 😀olléh\n" +
		"él 1 1 1\n" +
		"1 héllo κόσμος привет HÉLLO\n" +
		"1 é\n"
	if got != want {
		t.Fatalf("unicode/grapheme output mismatch\n got: %q\nwant: %q", got, want)
	}
}

func TestFStringFormatSpecsLegacy(t *testing.T) {
	// 15.4: float precision/width/alignment/fill/sign, grouping, integer
	// bases/zero padding and string precision.
	src := `program fspectest
@ main || do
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
	got := runAhoyForTest(t, src)
	want := "[3.14] [    3.14] [3.14    ] [  3.14  ] [-12.5]\n" +
		"[1,234,567] [0x12d687] [0x0012d687] [100101101011010000111] [01234567] [18446744073709551615]\n" +
		"[hé] [   héllo] [*héllo**] [173] [A]\n"
	if got != want {
		t.Fatalf("f-string format spec output mismatch\n got: %q\nwant: %q", got, want)
	}
}

func TestGenericsAndFunctionTypeContainers(t *testing.T) {
	// 15.2: composite generic parameters, nested generic returns, generic
	// method args, named function type alias arrays and raw fn|..|->..| arrays.
	src := `program gentest
@ first[T] |xs:array[T]| T do
  return xs[0]
$
@ wrap[T] |x:T| array[T] do
  out: array[T] = [x]
  return out
$
@ to_f |v:int| float do
  return float(v)
$
@ map_first[T,U] |xs:array[T], f:fn|T|->U| U do
  return f(xs[0])
$
@ scale[T: numeric] |x:T, k:float| float do
  return float(x) * k
$
alias Callback: fn|int|->int
@ inc |x:int| int do
  return x + 1
$
@ main || do
  xs: array[int] = [4, 5, 6]
  ys: array[string] = ["a", "b"]
  print(first(xs), first(ys))
  zs: array[int] = wrap(7)
  print(zs[0])
  print(first(wrap("z")))
  print(map_first(xs, &to_f), scale(9, 1.5), scale(2.5, 2.0))
  cbs: array[Callback] = []
  cbs.push(&inc)
  cb: Callback = cbs[0]
  cbs2: array[fn|int|->int] = [&inc, &inc]
  g: fn|int|->int = cbs2[0]
  print(cbs.length, cb(41), g(7), cbs2.length)
$
`
	got := runAhoyForTest(t, src)
	want := "4 a\n7\nz\n4 13.5 5\n1 42 8 2\n"
	if got != want {
		t.Fatalf("generics/function-container output mismatch\n got: %q\nwant: %q", got, want)
	}
}

func TestConcurrencyChannelsAtomicsMutex(t *testing.T) {
	// 15.7: bounded channel send/recv/close, Atomic add/CAS, Mutex lock/unlock
	// across spawned tasks.
	src := `program conctest
@ produce |c:Channel| void do
  loop i:0 to 200 do
    channel_send(c, i)
  $
  channel_close(c)
$
@ add_worker |a:Atomic, m:Mutex| void do
  loop i:0 to 1000 do
    mutex_lock(m)
    atomic_add(a, 1)
    mutex_unlock(m)
  $
$
@ main || do
  c: Channel = channel_new(8)
  sum: i64 = 0
  ahoy produce(c)
  loop i:0 to 200 do
    sum = sum + channel_recv(c)
  $
  print(sum, channel_is_closed(c))
  a: Atomic = atomic_new(0)
  m: Mutex = mutex_new()
  ahoy add_worker(a, m)
  ahoy add_worker(a, m)
  ahoy_wait()
  print(atomic_load(a), atomic_compare_exchange(a, 2000, 7), atomic_load(a))
  channel_free(c)
  atomic_free(a)
  mutex_free(m)
$
`
	got := runAhoyForTest(t, src)
	want := "19900 1\n2000 1 7\n"
	if got != want {
		t.Fatalf("concurrency output mismatch\n got: %q\nwant: %q", got, want)
	}
}

func TestErrorHandlingConventionEnforced(t *testing.T) {
	// 15.1: the checker keeps enforcing the documented contract: only an
	// `error` second return is fallible, ok must be null (not ""), and a
	// named error result must be checked before return.
	badEmpty := `@ f || string, error do
  return "", ""
$
@ main || do
  print("x")
$
`
	if msgs := diagnosticsFor(badEmpty); len(msgs) == 0 {
		t.Fatal("expected empty-string ok error to be rejected")
	} else if !strings.Contains(strings.Join(msgs, "\n"), "empty string") &&
		!strings.Contains(strings.Join(msgs, "\n"), "null") {
		t.Fatalf("unexpected empty-ok diagnostic: %v", msgs)
	}
	unchecked := `@ f || string, error do
  return "data", null
$
@ main || do
  s: string = ""
  e: error = null
  s, e := f()
  print(s)
$
`
	found := false
	for _, m := range diagnosticsFor(unchecked) {
		if strings.Contains(m, "Unchecked error") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected unchecked error diagnostic")
	}
	// Plain (value, string) pairs are not fallible and stay unchecked.
	plain := `@ pair || string, string do
  return "a", "b"
$
@ main || do
  a: string = ""
  b: string = ""
  a, b := pair()
  print(a, b)
$
`
	if msgs := diagnosticsFor(plain); len(msgs) != 0 {
		t.Fatalf("plain (string, string) must not be enforced as error, got %v", msgs)
	}
}
