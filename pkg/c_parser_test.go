package ahoy

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// A C callback typedef followed by a trailing comment must still parse, and the
// parameter type has to be preserved: the code generator needs it to hand a raw
// C function pointer to that parameter.
func TestCallbackTypedefIsParsed(t *testing.T) {
	dir := t.TempDir()
	header := "typedef void (*LogCallback)(int level, const char *text);  // trailing comment\n" +
		"typedef unsigned char *(*LoadCallback)(const char *name, int *size);\n" +
		"void set_logger(LogCallback cb);\n"
	path := filepath.Join(dir, "callbacks.h")
	if err := os.WriteFile(path, []byte(header), 0644); err != nil {
		t.Fatal(err)
	}

	info, err := ParseCHeader(path)
	if err != nil {
		t.Fatal(err)
	}

	td, ok := info.FuncPtrTypedefs["LogCallback"]
	if !ok {
		t.Fatalf("callback typedef not parsed: %v", info.FuncPtrTypedefs)
	}
	if td.ReturnType != "void" || len(td.Parameters) != 2 {
		t.Errorf("LogCallback signature wrong: %+v", td)
	}
	if _, ok := info.FuncPtrTypedefs["LoadCallback"]; !ok {
		t.Errorf("pointer-returning callback typedef not parsed")
	}

	f := info.Functions["set_logger"]
	if f == nil || len(f.Parameters) != 1 || f.Parameters[0].Type != "LogCallback" {
		t.Errorf("callback parameter type not preserved: %+v", f)
	}
}

// A call split across two lines must not register its second line as a
// declaration: the argument list used to become the callee's return type,
// so every variable declared from that call carried the argument list as
// its type (real case: a two-line fprintf in bell's perf sidecar poisoned
// ahoy_vram_total_kb).
func TestMultilineCallIsNotADeclaration(t *testing.T) {
	dir := t.TempDir()
	header := "static int real_total_kb(void);\n" +
		"static void writer(const char* path) {\n" +
		"    FILE *f;\n" +
		"    f = fopen(path, \"w\");\n" +
		"    fprintf(f, \"{\\\"frames\\\":%ld}\\n\",\n" +
		"        frame_no, fps, real_total_kb());\n" +
		"    fclose(f);\n" +
		"}\n" +
		"static int real_total_kb(void) {\n" +
		"    return 42;\n" +
		"}\n"
	path := filepath.Join(dir, "multi.h")
	if err := os.WriteFile(path, []byte(header), 0644); err != nil {
		t.Fatal(err)
	}

	info, err := ParseCHeader(path)
	if err != nil {
		t.Fatal(err)
	}

	f, ok := info.Functions["real_total_kb"]
	if !ok {
		t.Fatalf("real declaration missing: %v", info.Functions)
	}
	if f.ReturnType != "int" {
		t.Errorf("return type poisoned by call fragment: %q", f.ReturnType)
	}
	if _, ok := info.Functions["frame_no"]; ok {
		t.Errorf("call fragment registered as function")
	}
}

// A continuation line of a multi-line statement whose first ")" comes
// before any "(" must be skipped, not sliced: it used to panic the parser
// with a backwards slice ([51:26]) and would otherwise register the
// trailing call as a function.
func TestContinuationFragmentWithCloseParenIsSkipped(t *testing.T) {
	dir := t.TempDir()
	header := "static int ok_fn(void);\n" +
		"static void frag_user(int slot) {\n" +
		"    if (!table[slot].pos () !table[slot].nrm ()\n" +
		"        !table[slot].tex) return commit(slot, data);\n" +
		"}\n"
	path := filepath.Join(dir, "frag.h")
	if err := os.WriteFile(path, []byte(header), 0644); err != nil {
		t.Fatal(err)
	}

	info, err := ParseCHeader(path)
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := info.Functions["ok_fn"]; !ok {
		t.Fatalf("real declaration missing: %v", info.Functions)
	}
	if _, ok := info.Functions["commit"]; ok {
		t.Errorf("continuation fragment registered as function")
	}
}

// Package loading parses many files concurrently. A cold header parse must be
// shared, rather than every worker reading and parsing the same header before
// the cache is populated.
func TestParseCHeaderConcurrentColdParseIsShared(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shared.h")
	var src strings.Builder
	for i := 0; i < 2000; i++ {
		fmt.Fprintf(&src, "int shared_%d(int value);\n", i)
	}
	if err := os.WriteFile(path, []byte(src.String()), 0644); err != nil {
		t.Fatal(err)
	}

	const workers = 16
	start := make(chan struct{})
	results := make([]*CHeaderInfo, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			results[idx], errs[idx] = ParseCHeader(path)
		}(i)
	}
	close(start)
	wg.Wait()

	for i := range results {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if results[i] == nil || results[i] != results[0] {
			t.Fatalf("worker %d did not share the cold parse result", i)
		}
	}
}

func TestParseCHeaderCacheInvalidatesOnChange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "changing.h")
	if err := os.WriteFile(path, []byte("int before(void);\n"), 0644); err != nil {
		t.Fatal(err)
	}
	first, err := ParseCHeader(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("int after_(void);\n"), 0644); err != nil {
		t.Fatal(err)
	}
	later := info.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	second, err := ParseCHeader(path)
	if err != nil {
		t.Fatal(err)
	}
	if first == second || second.Functions["after_"] == nil || second.Functions["before"] != nil {
		t.Fatalf("header cache did not invalidate: %+v", second.Functions)
	}
}

func TestMergeCHeaderGlobalPreservesPrecedenceAndInputs(t *testing.T) {
	a := &CHeaderInfo{
		Functions: map[string]*CFunction{
			"shared": {Name: "shared", ReturnType: "int"},
			"first":  {Name: "first", ReturnType: "int"},
		},
		Enums:           map[string]*CEnum{"first_enum": {Name: "first_enum"}},
		Defines:         map[string]*CDefine{"FIRST": {Name: "FIRST", Value: "1"}},
		Structs:         map[string]*CStruct{"First": {Name: "First"}},
		FuncPtrTypedefs: map[string]*CFuncPtrTypedef{"FirstCallback": {Name: "FirstCallback"}},
		Typedefs:        map[string]*CTypedef{"FirstAlias": {AliasName: "FirstAlias"}},
	}
	b := &CHeaderInfo{
		Functions: map[string]*CFunction{
			"shared": {Name: "shared", ReturnType: "void"},
			"second": {Name: "second", ReturnType: "int"},
		},
		Enums:           map[string]*CEnum{"second_enum": {Name: "second_enum"}},
		Defines:         map[string]*CDefine{"SECOND": {Name: "SECOND", Value: "2"}},
		Structs:         map[string]*CStruct{"Second": {Name: "Second"}},
		FuncPtrTypedefs: map[string]*CFuncPtrTypedef{"SecondCallback": {Name: "SecondCallback"}},
		Typedefs:        map[string]*CTypedef{"SecondAlias": {AliasName: "SecondAlias"}},
	}

	prefix := mergeCHeaderGlobal(nil, a)
	merged := mergeCHeaderGlobal(prefix, b)
	if merged.Functions["shared"].ReturnType != "void" || merged.Functions["first"] == nil || merged.Functions["second"] == nil {
		t.Fatalf("function precedence wrong: %+v", merged.Functions)
	}
	if merged.Enums["first_enum"] == nil || merged.Enums["second_enum"] == nil ||
		merged.Defines["FIRST"] == nil || merged.Defines["SECOND"] == nil ||
		merged.Structs["First"] == nil || merged.Structs["Second"] == nil ||
		merged.FuncPtrTypedefs["FirstCallback"] == nil || merged.FuncPtrTypedefs["SecondCallback"] == nil {
		t.Fatalf("global merge dropped symbols: %+v", merged)
	}
	if merged.Typedefs != nil {
		t.Fatalf("global merge changed historical plain-typedef behavior: %+v", merged.Typedefs)
	}
	if a.Functions["shared"].ReturnType != "int" || b.Functions["shared"].ReturnType != "void" {
		t.Fatal("merge mutated an input header")
	}
	if prefix.Functions["second"] != nil || len(prefix.Functions) != 2 {
		t.Fatal("merge mutated the shared first-header view")
	}
}
