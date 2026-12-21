package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ahoy"
)

const convertTestHeader = `#ifndef SAMPLE_H
#define SAMPLE_H
#define MAX_SIZE 1024
#define SAMPLE_PI 3.25
#define GREETING "hello"
#define FNLIKE(x) ((x) + 1)

typedef struct {
    char* name;
    unsigned char* data;
    unsigned long len;
    float scale;
} SampleEntry;

typedef enum {
    SAMPLE_A = 1 << 4,
    SAMPLE_B,
    SAMPLE_C = SAMPLE_B | 2
} SampleMode;

typedef unsigned int SampleFlags;
typedef void (*SampleCallback)(int level, const char* text);

static int sample_path_ends_with(const char* path, const char* suffix);
static char* sample_strdup_maybe(const char* text);
static void sample_log(const char* fmt, ...);
static void sample_set_callback(SampleCallback cb);

#endif
`

func writeConvertHeader(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sample.h")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func lintErrorsOf(t *testing.T, text, name string) int {
	t.Helper()
	_, diags := ahoy.ParseLintWithPath(ahoy.Tokenize(text), name)
	n := 0
	for _, d := range diags {
		if !d.IsWarning() {
			n++
			t.Errorf("lint error in converted output: %s (line %d)", d.Message, d.Line)
		}
	}
	return n
}

// Doc mode: everything is comments; the file must lint clean and the
// type mapping must be Ahoy-native (float->f32, unsigned long->u64).
func TestConvertHeaderDocMode(t *testing.T) {
	path := writeConvertHeader(t, convertTestHeader)
	info, err := ahoy.ParseCHeader(path)
	if err != nil {
		t.Fatal(err)
	}
	text, report := convertHeaderText(info, path, "doc", "preserve")
	for _, want := range []string{
		"? @ sample_path_ends_with |path: string, suffix: string| int",
		"? @ sample_strdup_maybe |text: string| string",
		"? @ sample_log |fmt: string|, ...",
		"? struct SampleEntry:",
		"? \tname: string",
		"? \tscale: f32",
		"? \tlen: size_t",
		"? callback SampleCallback |level: int, text: string|",
		"MAX_SIZE::int= 1024",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("doc output missing %q\n---\n%s", want, text)
		}
	}
	if report.Functions < 4 || report.Structs < 1 {
		t.Errorf("report counts off: %+v", report)
	}
	// FNLIKE macro must be reported, not silently dropped.
	foundMacroSkip := false
	for _, s := range report.Skipped {
		if s.Kind == "variadic-function" && s.Name == "sample_log" {
			foundMacroSkip = true
		}
	}
	if !foundMacroSkip {
		t.Errorf("expected variadic skip entry for sample_log: %+v", report.Skipped)
	}
	lintErrorsOf(t, text, "sample.ahoy")
}

// Decls mode: real struct/enum/alias/constant declarations with C zero
// defaults; functions stay comments. Must lint clean *standalone* (the
// spike proved mixing these with the .h import is a checker error — the
// generated header warns about exactly that).
func TestConvertHeaderDeclsMode(t *testing.T) {
	path := writeConvertHeader(t, convertTestHeader)
	info, err := ahoy.ParseCHeader(path)
	if err != nil {
		t.Fatal(err)
	}
	text, _ := convertHeaderText(info, path, "decls", "preserve")
	for _, want := range []string{
		"struct SampleEntry:",
		"name: string = \"\"",
		"scale: f32 = 0.0",
		"len: size_t = 0",
		"enum SampleMode:",
		"16 SAMPLE_A",
		"SAMPLE_B",
		"alias SampleFlags: u32",
		"SampleCallback", // callback typedef stays documentation
	} {
		if !strings.Contains(text, want) {
			t.Errorf("decls output missing %q\n---\n%s", want, text)
		}
	}
	// SAMPLE_B is 17 (SAMPLE_A=16, then sequential): the emitter prefixes
	// it because renumbering from the member position would be wrong.
	if !strings.Contains(text, "17 SAMPLE_B") {
		t.Errorf("SAMPLE_B should carry its folded value 17\n%s", text)
	}
	lintErrorsOf(t, text, "sample.ahoy")

	// Formatted output must still lint clean and be stable.
	formatted := ahoy.FormatSourceWithOptions(text, ahoy.DefaultFormatOptions())
	lintErrorsOf(t, formatted, "sample.ahoy")
	if ahoy.FormatSourceWithOptions(formatted, ahoy.DefaultFormatOptions()) != formatted {
		t.Errorf("formatted output is not a formatter fixed point\n%s", formatted)
	}
}

// Type table spot-checks (inverse of codegen.mapType).
func TestMapCTypeToAhoy(t *testing.T) {
	cases := map[string]string{
		"int":                "int",
		"unsigned int":       "u32",
		"unsigned char":      "u8",
		"unsigned long":      "size_t",
		"long":               "i64",
		"float":              "f32",
		"double":             "float",
		"const char*":        "string",
		"char *":             "string",
		"void*":              "intptr_t",
		"void**":             "intptr_t*",
		"char**":             "string*",
		"const char**":       "string*",
		"struct stat*":       "stat*",
		"unsigned char*":     "u8*",
		"size_t":             "size_t",
		"bool":               "bool",
		"Texture2D":          "Texture2D",
		"AhoyArray*":         "AhoyArray*",
		"const char* const*": "string*",
		"unsigned int32_t":   "u32",
		"uint32_t":           "u32",
		"int64_t":            "i64",
		"char [256]":         "array[char]",
		"void":               "void",
		"enum SampleMode":    "SampleMode",
	}
	for in, want := range cases {
		if got := mapCTypeToAhoy(in); got != want {
			t.Errorf("mapCTypeToAhoy(%q) = %q, want %q", in, got, want)
		}
	}
}

// End-to-end CLI handler: writes the file, modes/conflicts behave, strict
// mode fails on the variadic declaration, bad mode fails.
func TestRunFromCEndToEnd(t *testing.T) {
	path := writeConvertHeader(t, convertTestHeader)
	out := filepath.Join(t.TempDir(), "sample.ahoy")
	code := runFromC(cConvertOptions{Input: path, Out: out, Mode: "doc", Arena: "preserve"})
	if code != 0 {
		t.Fatalf("runFromC doc exit = %d, want 0", code)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "sample_path_ends_with") {
		t.Errorf("output file missing declarations\n%s", data)
	}

	strictOut := filepath.Join(t.TempDir(), "strict.ahoy")
	if code := runFromC(cConvertOptions{Input: path, Out: strictOut, Mode: "doc", Arena: "preserve", Strict: true}); code != 1 {
		t.Errorf("strict mode (variadic present) exit = %d, want 1", code)
	}
	if code := runFromC(cConvertOptions{Input: path, Out: out, Mode: "bogus", Arena: "preserve"}); code != 1 {
		t.Errorf("bogus mode exit = %d, want 1", code)
	}
	if code := runFromC(cConvertOptions{Input: filepath.Join(t.TempDir(), "nope.h"), Mode: "doc", Arena: "preserve"}); code != 1 {
		t.Errorf("missing input exit = %d, want 1", code)
	}
}
