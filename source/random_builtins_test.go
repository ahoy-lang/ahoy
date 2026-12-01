package main

import (
	"strings"
	"testing"

	ahoy "ahoy"
)

// randi/randf are first-class Ahoy builtins: randi takes int bounds, randf
// takes float bounds, so neither needs a cast at the call site.
func TestRandomBuiltins(t *testing.T) {
	src := `program random
@ main || do
	i: int = randi(3, 3)
	f: float = randf(1.5, 1.5)
	print(i)
	print(f)
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "random.ahoy")
	header, files := generateC(ast, "random.ahoy")
	c := buildUnityC(header, files)
	for _, want := range []string{
		"int ahoy_rand_range(int lo, int hi)",
		"double ahoy_rand_float(double lo, double hi)",
		"ahoy_rand_range(3, 3)",
		"ahoy_rand_float(1.5, 1.5)",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("generated C missing %q", want)
		}
	}
	if got := runGeneratedC(t, c); got != "3\n1.5\n" {
		t.Fatalf("unexpected output %q", got)
	}
}
