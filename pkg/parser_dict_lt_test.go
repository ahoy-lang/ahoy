package ahoy

import "testing"

// Regression: `row < (h >> 1)` was misparsed as deprecated dict access
// `row<...>` (the first `>` of `>>` closed the "dict access"), so any
// `<` comparison whose right operand is parenthesized and contains a
// `>`/shift failed to parse. The C converter emits this shape constantly.
func TestLessThanParenShiftParses(t *testing.T) {
	src := "program ltshift\n" +
		"@ main || do\n" +
		"\th: int = 8\n" +
		"\trow: int = 0\n" +
		"\tloop while (row < (h >> 1)) do\n" +
		"\t\trow += 1\n" +
		"\t$\n" +
		"\tx: bool = (row < (h >> 1))\n" +
		"\tprint(row)\n" +
		"$\n"
	_, errs := ParseLintWithPath(Tokenize(src), "ltshift.ahoy")
	for _, e := range errs {
		if !e.IsWarning() {
			t.Fatalf("`<` comparison with parenthesized shift should lint clean, got: %s (line %d)", e.Message, e.Line)
		}
	}
}
