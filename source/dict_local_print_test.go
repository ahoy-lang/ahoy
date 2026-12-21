package main

import (
	"strings"
	"testing"

	ahoy "ahoy"
)

// A local copied out of a dict must print its own value, not re-read the
// source dict. Regression for the dictSourcedVars identifier special case in
// print: it ignored dict mutations and later assignments to the local.
func TestDictLocalPrintDoesNotReReadSourceDict(t *testing.T) {
	src := `program p
@ main || do
	d: dict<string, int> = {"a": 1}
	z: int = d["a"]
	d["a"] = 42
	print("z=", z)
	z = 5
	print("z=", z)
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "test.ahoy")
	out := GenerateCWithFilename(ast, "test.ahoy")
	if strings.Contains(out, "format_dict_value(d, \"a\")") {
		t.Fatalf("local copy printed by re-reading the dict:\n%s", out)
	}
	if !strings.Contains(out, "printf(\"%s %d\\n\", \"z=\", z)") {
		t.Fatalf("expected printf to use the local variable directly:\n%s", out)
	}
}
