package ahoy

import "testing"

// Scientific-notation literals and multi-star sizeof types: the C
// converter emits both spellings verbatim from C sources
// (`1.00000002e-32`, `sizeof(unsigned char **)`).
func TestExponentLiteralAndSizeofDoublePointerParse(t *testing.T) {
	src := "program szexp\n" +
		"@ main || do\n" +
		"\ta: f32 = 1.00000002e-32\n" +
		"\tb: f32 = 2.5E10\n" +
		"\tc: int = sizeof(u8**)\n" +
		"\td: int = sizeof(u8 **)\n" +
		"\te: int = sizeof(u8* **)\n" +
		"\tprint(a + b)\n" +
		"\tprint(c + d + e)\n" +
		"$\n"
	_, errs := ParseLintWithPath(Tokenize(src), "szexp.ahoy")
	for _, e := range errs {
		if !e.IsWarning() {
			t.Fatalf("exponent/sizeof** program should lint clean, got: %s (line %d)", e.Message, e.Line)
		}
	}
	// The formatter must not split the exponent sign off the literal.
	formatted := FormatSource(src)
	for _, want := range []string{"1.00000002e-32", "2.5E10"} {
		found := false
		for _, tok := range []string{want} {
			if len(formatted) >= len(tok) {
				for i := 0; i+len(tok) <= len(formatted); i++ {
					if formatted[i:i+len(tok)] == tok {
						found = true
						break
					}
				}
			}
		}
		if !found {
			t.Fatalf("formatter split exponent literal %q:\n%s", want, formatted)
		}
	}
}

// Pointer alias RHS parses (`alias ModelAnimPose: Transform*`):
// header mirrors carry pointer typedefs whose RHS the alias parser
// previously rejected at the star.
func TestPointerAliasParses(t *testing.T) {
	src := "program palias\n" +
		"struct Transform:\n\tx: int = 0\n$\n" +
		"alias ModelAnimPose: Transform*\n" +
		"alias PoseArray: array[Transform*]\n" +
		"@ main || do\n" +
		"\tp: ModelAnimPose = null\n" +
		"\tprint(p is null)\n" +
		"$\n"
	_, errs := ParseLintWithPath(Tokenize(src), "palias.ahoy")
	for _, e := range errs {
		if !e.IsWarning() {
			t.Fatalf("pointer-alias program should lint clean, got: %s (line %d)", e.Message, e.Line)
		}
	}
}

// sizeof(T)/sizeof(expr) parses in both forms; defer unsafe: parses.
func TestSizeofAndDeferUnsafeParse(t *testing.T) {
	src := "program sz\n" +
		"struct Pt:\n\tx: int = 0\n$\n" +
		"@ main || do\n" +
		"\ta: int = sizeof(int)\n" +
		"\tb: int = sizeof(Pt)\n" +
		"\tc: int = sizeof(u8*)\n" +
		"\tn: int = 7\n" +
		"\td: int = sizeof(n)\n" +
		"\tp: intptr_t = malloc(sizeof(Pt))\n" +
		"\tdefer unsafe: free(p)\n" +
		"\tq: intptr_t = realloc(p, 32)\n" +
		"\tp = q\n" +
		"$\n"
	_, errs := ParseLintWithPath(Tokenize(src), "sz.ahoy")
	for _, e := range errs {
		if !e.IsWarning() {
			t.Fatalf("sizeof/defer-unsafe program should lint clean, got: %s (line %d)", e.Message, e.Line)
		}
	}
}
