package main

import (
	"os"
	"path/filepath"
	"testing"

	ahoy "ahoy"
)

func TestTypedIRCodegenCacheIdentity(t *testing.T) {
	oldDefines := buildDefines
	defer func() { buildDefines = oldDefines }()

	path := filepath.Join(t.TempDir(), "main.ahoy")
	packages := []*Package{{Name: "p", Files: []PackageFile{{Path: path, Content: "program p\n"}}}}
	buildDefines = defineList{"DEMO_SHOT"}
	legacyKey := codegenCacheKey(packages, path, "", false, false, false)
	typedKey := typedIRCodegenCacheKey(packages, path, "", false, false, false)
	if legacyKey == typedKey {
		t.Fatal("typed-IR and legacy generated-C cache identities must differ")
	}

	buildDefines = defineList{"PLAY"}
	if got := typedIRCodegenCacheKey(packages, path, "", false, false, false); got == typedKey {
		t.Fatal("-D defines missing from typed-IR generated-C cache key")
	}

	buildDefines = defineList{"DEMO_SHOT"}
	packages[0].Files[0].Content = "program p\n# changed\n"
	if got := typedIRCodegenCacheKey(packages, path, "", false, false, false); got == typedKey {
		t.Fatal("source content missing from typed-IR generated-C cache key")
	}
}

func TestTypedIRCodegenCacheKeyReadsHeaderContent(t *testing.T) {
	oldDefines := buildDefines
	defer func() { buildDefines = oldDefines }()
	buildDefines = nil

	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.ahoy")
	headerPath := filepath.Join(dir, "api.h")
	if err := os.WriteFile(headerPath, []byte("int before(void);\n"), 0644); err != nil {
		t.Fatal(err)
	}
	packages := []*Package{{Name: "p", Files: []PackageFile{{
		Path: mainPath, Content: "program p\n",
		AST: &ahoy.ASTNode{Children: []*ahoy.ASTNode{{
			Type: ahoy.NODE_IMPORT_STATEMENT, Value: "api.h", File: mainPath,
		}}},
	}}}}
	key := typedIRCodegenCacheKey(packages, mainPath, "", false, false, false)
	info, err := os.Stat(headerPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(headerPath, []byte("int after_(void);\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(headerPath, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if got := typedIRCodegenCacheKey(packages, mainPath, "", false, false, false); got == key {
		t.Fatal("same-size/same-mtime C header edit did not invalidate typed-IR C cache")
	}
}

func TestTypedIRCodegenCacheRoundTripKeepsBackendsSeparate(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	program := "typed-cache-test"
	legacyKey := "legacy-key"
	typedKey := "typed-key"
	saveCodegenCache(program, legacyKey, "legacy header", map[string]string{"main.c": "legacy C"})
	saveCodegenCache(program, typedKey, "", map[string]string{"main.c": "typed C"})

	header, files, ok := loadCodegenCache(program, legacyKey)
	if !ok || header != "legacy header" || files["main.c"] != "legacy C" {
		t.Fatalf("legacy cache round trip failed: header=%q files=%v ok=%v", header, files, ok)
	}
	header, files, ok = loadCodegenCache(program, typedKey)
	if !ok || header != "" || files["main.c"] != "typed C" {
		t.Fatalf("typed-IR cache round trip failed: header=%q files=%v ok=%v", header, files, ok)
	}
}
