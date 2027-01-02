package main

import (
	"strings"
	"testing"

	ahoy "ahoy"
)

// The flags namespace is a Go-style flag package: declare, parse once, read
// by name. Parse state lives in C helper globals, not Ahoy globals, so tool
// code stays compatible with Ahoy's task ownership rules.
func TestFlagsStdlibGeneratesAndRuns(t *testing.T) {
	src := `program flags

@ main || do
	flags.str("input", "default.txt", "input file")
	flags.integer("count", 2, "how many")
	flags.boolean("verbose", false, "verbose output")
	flags.number("scale", 1.5, "scale")
	ok: bool = flags.parse()
	print(ok)
	input: string = flags.get_str("input")
	print(input)
	count: int = flags.get_int("count")
	print(count)
	verbose: bool = flags.get_bool("verbose")
	print(verbose)
	scale: float = flags.get_float("scale")
	print(scale)
	n: int = flags.narg()
	print(n)
	first: string = flags.arg(0)
	print(first)
	rest: array[string] = flags.args()
	print(rest)
	u: string = flags.usage()
	print(u)
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "flags.ahoy")
	header, files := generateC(ast, "flags.ahoy")
	out := buildUnityC(header, files)
	for _, want := range []string{
		"int ahoy_std_flags_parse(void) {",
		"void ahoy_std_flags_str(const char* name, const char* def, const char* usage) {",
		"char* ahoy_std_flags_get_str(const char* name) {",
		"AhoyArray* ahoy_std_flags_args(void) {",
		"AhoyStdFlagsState* ahoy_std_flags_state(void) {",
		"pthread_key_create(&ahoy_std_flags_key",
		"flag provided but not defined",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("generated C missing %q", want)
		}
	}

	got := runGeneratedC(t, out, "--input=notes.txt", "-count", "5", "-verbose", "-scale", "2.75", "alpha", "beta")
	wantPrefix := "1\nnotes.txt\n5\n1\n2.75\n2\nalpha\n[\"alpha\", \"beta\"]\nUsage: ./prog [flags] [arguments]\n"
	if !strings.HasPrefix(got, wantPrefix) {
		t.Fatalf("stdout mismatch\n got: %q\nwant prefix: %q", got, wantPrefix)
	}
	if !strings.Contains(got, "-input: input file") || !strings.Contains(got, "-verbose: verbose output") {
		t.Error("usage text missing declared flags")
	}
}
