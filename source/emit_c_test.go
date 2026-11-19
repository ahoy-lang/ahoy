package main

import (
	"strings"
	"testing"
)

func TestBuildUnityCInlinesHeaderAndDedupes(t *testing.T) {
	header := "// main.h\n#ifndef AHOY_MAIN_H\n#define AHOY_MAIN_H\nint shared;\n#endif\n"
	files := map[string]string{
		"main.h":   header,
		"main.c":   "#include \"main.h\"\n\n#define AHOY_MAIN_TU 1\n#include <stdio.h>\nint main(void) { return shared; }\n",
		"main_a.c": "#include \"main.h\"\n#include <stdio.h>\n#define AHOY_MAIN_TU 1\nint a(void) { return 1; }\n",
	}
	got := buildUnityC(header, files)

	if !strings.HasPrefix(got, "// main.h") {
		preview := got
		if len(preview) > 120 {
			preview = preview[:120]
		}
		t.Fatalf("unity C should start with the inlined header, got:\n%s", preview)
	}
	if strings.Contains(got, `#include "main.h"`) {
		t.Fatal("unity C still includes main.h")
	}
	if n := strings.Count(got, "#include <stdio.h>"); n != 1 {
		t.Fatalf("duplicate includes not removed: got %d", n)
	}
	if n := strings.Count(got, "#define AHOY_MAIN_TU 1"); n != 1 {
		t.Fatalf("duplicate AHOY_MAIN_TU not removed: got %d", n)
	}
	if strings.Index(got, "int main(void)") > strings.Index(got, "int a(void)") {
		t.Fatal("main.c should be emitted before per-file TUs")
	}
}
