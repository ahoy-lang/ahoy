package main

import (
	"strings"
	"testing"

	ahoy "ahoy"
)

func TestTypedIRBridgeKeepsLegacyPathSeparate(t *testing.T) {
	src := `program p

@ twice |x:int| int do
	return x * 2
$

@ main || do
	n: int = twice(21)
	print(n)
$
`
	ast := ahoy.Parse(ahoy.Tokenize(src))
	header, files, err := generateTypedIRC(ast, "test.ahoy", nil)
	if err != nil {
		t.Fatal(err)
	}
	if header != "" {
		t.Fatalf("typed-IR backend should be self-contained, got header %q", header)
	}
	if len(files) != 1 || files["main.c"] == "" {
		t.Fatalf("typed-IR backend should emit one main.c, got %v", files)
	}
	c := files["main.c"]
	if strings.Contains(c, "({") || strings.Contains(c, "__typeof__") {
		t.Fatalf("typed-IR emitted non-C11 constructs:\n%s", c)
	}
	if !strings.Contains(c, "int main(void)") || !strings.Contains(c, "ahoy_user_main();") {
		t.Fatalf("typed-IR C entry point missing:\n%s", c)
	}
}

func TestTypedIRFastRunCacheIsEligibleAndBackendSeparated(t *testing.T) {
	typed := fastRunFlags{Inc: true, Run: true, TypedIR: true}
	legacy := fastRunFlags{Inc: true, Run: true}
	if !typed.eligible() || !legacy.eligible() {
		t.Fatal("both backends should support warm executable reuse")
	}
	if fastRunCacheKey(typed) == fastRunCacheKey(legacy) {
		t.Fatal("typed-IR and legacy fast-run cache identities must differ")
	}
}
