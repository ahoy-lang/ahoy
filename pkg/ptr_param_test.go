package ahoy

import "testing"

// Pointer-suffixed types in parameter/return/grouped positions parse with
// or without a space before `*` (the C converter emits `T *`; the
// formatter also spaces it). Previously the signature truncated at `*`.
func TestPointerTypesInSignatures(t *testing.T) {
	src := "program ptrsig\n" +
		"struct Pt:\n\tx: int = 0\n$\n" +
		"@ get_x |p:Pt *| int do\n\treturn p.x\n$\n" +
		"@ get_y |p:Pt*| int do\n\treturn p.x\n$\n" +
		"@ sum3 |(a, b, c):int *| int do\n\treturn ^a\n$\n" +
		"@ ident |p:int *| int* do\n\treturn p\n$\n" +
		"@ main || do\n\tp: Pt = Pt{x: 1}\n\tprint(get_x(&p))\n\tprint(get_y(&p))\n$\n"
	_, errs := ParseLintWithPath(Tokenize(src), "ptrsig.ahoy")
	for _, e := range errs {
		if e.Message == "Function 'get_x' is not defined" || e.Message == "Function 'get_y' is not defined" {
			t.Fatalf("pointer-param function lost in parse: %s", e.Message)
		}
	}
}
