package main

import (
	"os"
	"path/filepath"
	"testing"

	ahoy "ahoy"
)

// The per-function C cache directory must survive body-only edits: functionIRKey
// already folds each source file's hash and the emitted preamble into every
// entry. Hashing all sources into the directory would discard the entire cache
// on every edit and re-emit every function.
func TestEmitterContextFingerprintSkipsSourceContents(t *testing.T) {
	dir := t.TempDir()
	header := filepath.Join(dir, "api.h")
	if err := os.WriteFile(header, []byte("int f(void);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "main.ahoy")
	ast := &ahoy.ASTNode{Children: []*ahoy.ASTNode{{
		Type: ahoy.NODE_IMPORT_STATEMENT, Value: header, File: source,
	}}}
	packages := []*Package{{Name: "p", Files: []PackageFile{{
		Path: source, Content: "program p\n", AST: ast,
	}}}}

	base := emitterContextFingerprint(packages, []string{"DEMO_SHOT"})
	if base == "" {
		t.Fatal("empty emitter context fingerprint")
	}
	// A body-only edit changes the validation fingerprint but must not change
	// the emitter cache directory.
	edited := []*Package{{Name: "p", Files: []PackageFile{{
		Path: source, Content: "program p\n# a new comment\n", AST: ast,
	}}}}
	if got := emitterContextFingerprint(edited, []string{"DEMO_SHOT"}); got != base {
		t.Fatal("source edit invalidated the emitter cache directory")
	}
	if got := validationFingerprint(edited, []string{"DEMO_SHOT"}); got == validationFingerprint(packages, []string{"DEMO_SHOT"}) {
		t.Fatal("validation fingerprint unexpectedly ignored a source edit")
	}
	// Defines do affect emitted C and must change the directory.
	if got := emitterContextFingerprint(packages, []string{"PLAY"}); got == base {
		t.Fatal("-D defines missing from emitter cache identity")
	}
	// Header contents can change declarations used by a body without changing
	// that body's own source file.
	if err := os.WriteFile(header, []byte("long f(void);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := emitterContextFingerprint(packages, []string{"DEMO_SHOT"}); got == base {
		t.Fatal("header content missing from emitter cache identity")
	}
}
