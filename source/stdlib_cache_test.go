package main

import (
	"strings"
	"testing"
)

// The C reference must carry the real implementations of on-demand
// builtins, not just the StdlibFunc.Code bodies. The LSP uses it for F12.
func TestGenerateStdlibCFileIncludesOnDemandBodies(t *testing.T) {
	c := generateStdlibCFile()
	for _, want := range []string{
		" * @ array_push |arr:array, value:generic| array do", // registry method
		"AhoyArray* ahoy_array_push(AhoyArray* arr,",
		" * @ fs_list || do", // codegen-emitted helper
		"AhoyArray* ahoy_std_fs_list(const char* dir) {",
		" * @ arena_alloc || do",
		"intptr_t ahoy_std_arena_alloc(int h, int size) {",
		" * @ flags_parse || do",
		"int ahoy_std_flags_parse(void) {",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("C stdlib reference missing %q", want)
		}
	}
}
