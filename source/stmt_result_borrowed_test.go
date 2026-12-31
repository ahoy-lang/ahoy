package main

import (
	"strings"
	"testing"

	"ahoy"
)

// Regression: a discarded strcpy() result aliases its destination buffer.
// The statement-level owned-temporary logic used to bind it to
// __stmt_result_N and free() it, corrupting the heap (double-free when the
// real owner was later freed). Only known-owned returns may be freed.
func TestStmtLevelStrcpyResultIsNotFreed(t *testing.T) {
	src := `program stmtborrow
import "string.h"
import "stdlib.h"
@ main || do
	buf: string = malloc(32)
	strcpy(buf, "hello")
	s: string = buf
	print(s)
	print(length(s))
	unsafe: free(buf)
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "stmtborrow.ahoy")
	header, files := generateC(ast, "stmtborrow.ahoy")
	out := buildUnityC(header, files)
	if strings.Contains(out, "free(__stmt_result_") && strings.Contains(out, "strcpy") {
		// The temp-free pattern must not wrap the strcpy call.
		if idx := strings.Index(out, "__stmt_result_"); idx >= 0 {
			seg := out[max(0, idx-200):min(len(out), idx+200)]
			if strings.Contains(seg, "strcpy") {
				t.Fatalf("strcpy result temp-freed (alias corruption):\n%s", seg)
			}
		}
	}
	got := runGeneratedC(t, out)
	if got != "hello\n5\n" {
		t.Fatalf("got %q, want hello/5", got)
	}
}
