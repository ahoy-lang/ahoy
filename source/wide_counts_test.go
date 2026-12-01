package main

import (
	"strings"
	"testing"

	ahoy "ahoy"
)

// Container counts and indices are pointer-sized in emitted C. This is the
// compiler-side half of removing the 2^31-element ceiling; the public `int`
// type stays 32-bit for C ABI compatibility.
func TestWideContainerCountsEmitted(t *testing.T) {
	src := `program wide
@ main || do
	a: array = [1, 2]
	a.push(3)
	d: dict = {"x": 1}
	v: view[int] = a.view(0, 2)
	print(a.length)
	print(d.length)
	print(v.length)
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "wide.ahoy")
	header, files := generateC(ast, "wide.ahoy")
	c := buildUnityC(header, files)
	for _, want := range []string{
		"typedef struct { AhoyArray* arr; void* col; void** data_ptr; int* gen_ptr; int generation; void* data; int kind; intptr_t start; size_t length; } AhoyView;",
		"struct AhoyArray {\n    intptr_t* data;\n    AhoyValueType* types;\n    size_t length;\n    size_t capacity;",
		"typedef struct HashMap {\n    HashMapEntry** buckets;\n    size_t size;\n    size_t capacity;",
		"void ahoy_bounds_fail(const char* file, int line, const char* message, const char* label, const char* name, intptr_t idx, size_t len)",
		"intptr_t ahoy_array_slot(struct AhoyArray* arr, intptr_t idx,",
		"printf(\"%zu\\n\", a->length);",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("generated C missing %q", want)
		}
	}
	// ptrdiff_t in a generated prototype breaks the sea backend's C parser.
	if strings.Contains(c, "ptrdiff_t") {
		t.Error("generated C still uses ptrdiff_t")
	}
}
