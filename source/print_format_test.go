package main

import (
	"strings"
	"testing"

	ahoy "ahoy"
)

// A printed string is data, never a printf format string. A stray '%' must
// print literally instead of consuming a phantom argument.
func TestPrintLiteralPercentIsSafe(t *testing.T) {
	src := `program fmt
@ main || do
	print("100% done")
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "fmt.ahoy")
	header, files := generateC(ast, "fmt.ahoy")
	c := buildUnityC(header, files)
	if !strings.Contains(c, `printf("%s\n", "100% done")`) {
		t.Fatalf("literal string was still used as a format string:\n%s", c)
	}
	if got := runGeneratedC(t, c); got != "100% done\n" {
		t.Fatalf("unexpected output %q", got)
	}
}

// When a format string is used with arguments, the C conversion comes from
// the argument's inferred type, not from the letter the user wrote.
func TestPrintFormatSpecifierDerivedFromType(t *testing.T) {
	src := `program fmt
@ main || do
	print("val=%d", "x")
	print("a=%v b=%d", 1, 2)
	print("%s", 5)
	print("x=%d")
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "fmt.ahoy")
	header, files := generateC(ast, "fmt.ahoy")
	c := buildUnityC(header, files)
	if !strings.Contains(c, `printf("val=%s\n", "x")`) {
		t.Fatalf("string argument still used with %%d:\n%s", c)
	}
	if got := runGeneratedC(t, c); got != "val=x\na=1 b=2\n5\nx=%d\n" {
		t.Fatalf("unexpected output %q", got)
	}
}

// %% inside a format string prints one literal percent and does not consume
// an argument.
func TestPrintEscapedPercentDoesNotConsumeArgument(t *testing.T) {
	src := `program fmt
@ main || do
	print("50%% ok", 7)
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "fmt.ahoy")
	header, files := generateC(ast, "fmt.ahoy")
	if got := runGeneratedC(t, buildUnityC(header, files)); got != "50% ok\n" {
		t.Fatalf("unexpected output %q", got)
	}
}
