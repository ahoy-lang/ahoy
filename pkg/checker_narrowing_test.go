package ahoy

import (
	"strings"
	"testing"
)

func narrowingErrors(src string) []string {
	_, errs := ParseLintWithPath(Tokenize(src), "narrow.ahoy")
	var out []string
	for _, e := range errs {
		if strings.Contains(strings.ToLower(e.Message), "error") || strings.Contains(e.Message, "Type mismatch") {
			out = append(out, e.Message)
		}
	}
	return out
}

// A pointer-sized value from C must not silently become a 32-bit int. This
// was the classic truncation bug: size_t/intptr_t arrivals were stored in
// `int` locals with no diagnostic at all.
func TestWideToNarrowDeclarationRejected(t *testing.T) {
	src := `program narrow
@ main || do
	a: size_t = 3
	b: int = a
$
`
	got := narrowingErrors(src)
	if len(got) == 0 || !strings.Contains(got[0], "can't store size_t in int") {
		t.Fatalf("want a narrowing diagnostic, got %v", got)
	}
}

func TestExplicitNarrowingAndWideningAllowed(t *testing.T) {
	src := `program narrow
@ main || do
	a: size_t = 3
	b: int = int(a)
	c: u64 = a
	d: size_t = a
	print(b)
	print(c)
	print(d)
$
`
	if got := narrowingErrors(src); len(got) != 0 {
		t.Fatalf("explicit conversion / widening unexpectedly rejected: %v", got)
	}
}

func TestArrayLengthIsWide(t *testing.T) {
	src := `program narrow
@ main || do
	a: array = [1, 2, 3]
	n: int = a.length
$
`
	got := narrowingErrors(src)
	if len(got) == 0 || !strings.Contains(got[0], "can't store size_t in int") {
		t.Fatalf("array length should be pointer-sized, got %v", got)
	}
	src = `program narrow
@ main || do
	a: array = [1, 2, 3]
	n: size_t = a.length
$
`
	if got := narrowingErrors(src); len(got) != 0 {
		t.Fatalf("size_t length assignment unexpectedly rejected: %v", got)
	}
}
