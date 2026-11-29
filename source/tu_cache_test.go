package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func tuTestPackages(t *testing.T) ([]*Package, string, string) {
	t.Helper()
	dir := t.TempDir()
	a := filepath.Join(dir, "alpha.ahoy")
	b := filepath.Join(dir, "beta.ahoy")
	packages := []*Package{{Name: "p", Files: []PackageFile{
		{Path: a, Content: "program p\n@ a || do $\n"},
		{Path: b, Content: "@ b || do $\n"},
	}}}
	return packages, a, b
}

func TestTUCachePerSourceKeys(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	packages, _, _ := tuTestPackages(t)
	header := "shared header\n"
	keyA := tuCacheKey("prog", "legacy", "main_alpha.c", tuDependencyPackages("main_alpha.c", packages), nil, header, "", false, false, false)
	keyB := tuCacheKey("prog", "legacy", "main_beta.c", tuDependencyPackages("main_beta.c", packages), nil, header, "", false, false, false)
	if keyA == keyB {
		t.Fatal("per-source TU keys must differ")
	}
	if err := saveTUCachedFile("prog", "legacy", keyA, "body A v1"); err != nil {
		t.Fatal(err)
	}
	if err := saveTUCachedFile("prog", "legacy", keyB, "body B v1"); err != nil {
		t.Fatal(err)
	}
	bodyB := filepath.Join(tuCacheDir("prog", "legacy", keyB), "body.c")
	before, err := os.Stat(bodyB)
	if err != nil {
		t.Fatal(err)
	}

	// A one-file edit changes only that TU's key.
	packages[0].Files[0].Content += "? edited\n"
	keyA2 := tuCacheKey("prog", "legacy", "main_alpha.c", tuDependencyPackages("main_alpha.c", packages), nil, header, "", false, false, false)
	keyB2 := tuCacheKey("prog", "legacy", "main_beta.c", tuDependencyPackages("main_beta.c", packages), nil, header, "", false, false, false)
	if keyA2 == keyA {
		t.Fatal("editing alpha.ahoy did not invalidate its TU key")
	}
	if keyB2 != keyB {
		t.Fatal("editing alpha.ahoy invalidated beta's TU key")
	}
	if got, ok := loadTUCachedFile("prog", "legacy", keyB2); !ok || got != "body B v1" {
		t.Fatalf("beta cache was not reusable: %q %v", got, ok)
	}
	if err := saveTUCachedFile("prog", "legacy", keyA2, "body A v2"); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(bodyB)
	if err != nil {
		t.Fatal(err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("unchanged TU cache entry was rewritten")
	}
	if got, ok := loadTUCachedFile("prog", "legacy", keyA2); !ok || got != "body A v2" {
		t.Fatalf("edited TU was not regenerated: %q %v", got, ok)
	}
}

func TestTUCacheSelectiveReuse(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	packages, _, _ := tuTestPackages(t)
	header := "main.h content\n"
	files := map[string]string{
		"main.c":       "shared runtime",
		"main.h":       header,
		"main_alpha.c": "alpha v1",
		"main_beta.c":  "beta v1",
	}
	first := reuseTUCachedFiles("prog", "legacy", files, packages, nil, header, "", false, false, false)
	if len(first.Reused) != 0 || len(first.Regenerated) != 4 {
		t.Fatalf("cold cache report = %+v", first)
	}

	// Identical inputs reuse every translation unit.
	secondFiles := map[string]string{
		"main.c":       "shared runtime",
		"main.h":       header,
		"main_alpha.c": "alpha v1",
		"main_beta.c":  "beta v1",
	}
	second := reuseTUCachedFiles("prog", "legacy", secondFiles, packages, nil, header, "", false, false, false)
	if len(second.Reused) != 4 || len(second.Regenerated) != 0 {
		t.Fatalf("warm cache report = %+v", second)
	}

	// Change one source file: only its per-file TU regenerates. The shared
	// main.c/main.h legitimately depend on every source and must refresh too.
	packages[0].Files[0].Content += "? one-line change\n"
	thirdFiles := map[string]string{
		"main.c":       "shared runtime",
		"main.h":       header,
		"main_alpha.c": "alpha v1",
		"main_beta.c":  "beta v1",
	}
	third := reuseTUCachedFiles("prog", "legacy", thirdFiles, packages, nil, header, "", false, false, false)
	if strings.Join(third.Regenerated, ",") != "main.c,main.h,main_alpha.c" {
		t.Fatalf("unexpected regeneration set: %+v", third)
	}
	if strings.Join(third.Reused, ",") != "main_beta.c" {
		t.Fatalf("unexpected reuse set: %+v", third)
	}
	if thirdFiles["main_alpha.c"] != "alpha v1" {
		t.Fatal("cache should provide the previously generated alpha body on a hit")
	}
}

func TestTUCacheIdentityGuards(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	packages, _, _ := tuTestPackages(t)
	base := tuCacheKey("prog", "legacy", "main_alpha.c", tuDependencyPackages("main_alpha.c", packages),
		nil, "header", "", false, false, false)
	for name, other := range map[string]string{
		"backend": tuCacheKey("prog", "typed-ir", "main_alpha.c", tuDependencyPackages("main_alpha.c", packages), nil, "header", "", false, false, false),
		"defines": tuCacheKey("prog", "legacy", "main_alpha.c", tuDependencyPackages("main_alpha.c", packages), []string{"DEMO_SHOT"}, "header", "", false, false, false),
		"header":  tuCacheKey("prog", "legacy", "main_alpha.c", tuDependencyPackages("main_alpha.c", packages), nil, "changed header", "", false, false, false),
		"target":  tuCacheKey("prog", "legacy", "main_alpha.c", tuDependencyPackages("main_alpha.c", packages), nil, "header", "windows", false, false, false),
		"flags":   tuCacheKey("prog", "legacy", "main_alpha.c", tuDependencyPackages("main_alpha.c", packages), nil, "header", "", true, false, false),
	} {
		if other == base {
			t.Errorf("%s change did not invalidate the TU key", name)
		}
	}
	if err := saveTUCachedFile("prog", "legacy", base, "legacy body"); err != nil {
		t.Fatal(err)
	}
	typedKey := tuCacheKey("prog", "typed-ir", "main_alpha.c", tuDependencyPackages("main_alpha.c", packages), nil, "header", "", false, false, false)
	if got, ok := loadTUCachedFile("prog", "typed-ir", typedKey); ok {
		t.Fatalf("typed backend served a legacy TU: %q", got)
	}
}
