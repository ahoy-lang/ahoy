package ahoy

import (
	"os"
	"path/filepath"
	"testing"
)

// Simple literal #defines are captured for the header converter; function-like
// macros and expression bodies are not (they become TODO notes downstream).
func TestParseDefineCapturesSimpleLiterals(t *testing.T) {
	dir := t.TempDir()
	header := "#define MAX_SIZE 1024\n" +
		"#define HEX_MASK 0xFF // trailing comment\n" +
		"#define NEG_ONE -1\n" +
		"#define PI_FLOAT 3.25\n" +
		"#define GREETING \"hi // not a comment\"\n" +
		"#define PAREN_NUM (42)\n" +
		"#define FNLIKE(x) ((x) + 1)\n" +
		"#define EXPR_VAL (1 << 4)\n" +
		"#define EMPTY_VAL\n"
	path := filepath.Join(dir, "defs.h")
	if err := os.WriteFile(path, []byte(header), 0644); err != nil {
		t.Fatal(err)
	}
	info, err := ParseCHeader(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"MAX_SIZE", "HEX_MASK", "NEG_ONE", "PI_FLOAT", "GREETING", "PAREN_NUM"} {
		if info.Defines[want] == nil {
			t.Errorf("define %s not captured: %v", want, info.Defines)
		}
	}
	for _, unwanted := range []string{"FNLIKE", "EXPR_VAL", "EMPTY_VAL"} {
		if info.Defines[unwanted] != nil {
			t.Errorf("define %s should not be captured as a simple literal", unwanted)
		}
	}
	if d := info.Defines["GREETING"]; d != nil && d.Value != `"hi // not a comment"` {
		t.Errorf("string define value mangled: %q", d.Value)
	}
}

// Enum constant expressions fold: shifts, refs to earlier members, char
// literals and negatives. Unprovable members stay out of Values (sequential).
func TestEnumConstFolding(t *testing.T) {
	dir := t.TempDir()
	header := "typedef enum {\n" +
		"    E_A = 1 << 4,\n" +
		"    E_B,\n" +
		"    E_C = E_B | 0x2,\n" +
		"    E_D = -5,\n" +
		"    E_E = 'a',\n" +
		"    E_F = SOME_UNDEFINED_THING,\n" +
		"    E_G\n" +
		"} Mode;\n"
	path := filepath.Join(dir, "enums.h")
	if err := os.WriteFile(path, []byte(header), 0644); err != nil {
		t.Fatal(err)
	}
	info, err := ParseCHeader(path)
	if err != nil {
		t.Fatal(err)
	}
	e := info.Enums["Mode"]
	if e == nil {
		t.Fatalf("enum Mode not parsed: %v", info.Enums)
	}
	want := map[string]int{"E_A": 16, "E_B": 17, "E_C": 19, "E_D": -5, "E_E": 97}
	for name, v := range want {
		if e.Values[name] != v {
			t.Errorf("%s = %d, want %d (values=%v)", name, e.Values[name], v, e.Values)
		}
	}
	if _, ok := e.Values["E_F"]; ok {
		t.Errorf("E_F (unprovable) should not have a folded value: %v", e.Values)
	}
	if _, ok := e.Values["E_G"]; ok {
		t.Errorf("E_G follows an unprovable member; sequencer must not invent a value: %v", e.Values)
	}
}

// Variadic declarations record Variadic and do not gain a phantom `...`
// parameter; array params keep their bare name.
func TestVariadicAndArrayParams(t *testing.T) {
	dir := t.TempDir()
	header := "static int logf(const char* fmt, ...);\n" +
		"static void fill_buf(char* buf[4], int n);\n"
	path := filepath.Join(dir, "var.h")
	if err := os.WriteFile(path, []byte(header), 0644); err != nil {
		t.Fatal(err)
	}
	info, err := ParseCHeader(path)
	if err != nil {
		t.Fatal(err)
	}
	lf := info.Functions["logf"]
	if lf == nil || !lf.Variadic {
		t.Fatalf("logf not parsed as variadic: %+v", lf)
	}
	if len(lf.Parameters) != 1 {
		t.Errorf("logf params = %v, want just fmt", lf.Parameters)
	}
	fb := info.Functions["fill_buf"]
	if fb == nil || len(fb.Parameters) != 2 || fb.Parameters[0].Name != "buf" {
		t.Errorf("fill_buf params wrong: %+v", fb)
	}
}
