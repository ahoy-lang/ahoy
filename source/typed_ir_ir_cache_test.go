package main

import (
	"path/filepath"
	"testing"

	ahoy "ahoy"
)

func TestTypedIRLoweredProgramCacheRoundTrip(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "main.ahoy")
	src := `program p

@ main || do
    x: int = 2 + 3 * 4
    print(x)
$
`
	packages := []*Package{{Name: "p", Files: []PackageFile{{Path: path, Content: src}}}}
	original, err := buildTypedIRProgram(ahoy.Parse(ahoy.Tokenize(src)), path, nil)
	if err != nil {
		t.Fatal(err)
	}
	key := typedIRCacheKey(packages, []string{"DEMO_SHOT"})
	if err := saveTypedIRProgram("ir-cache-test", key, original); err != nil {
		t.Fatal(err)
	}
	loaded, ok := loadTypedIRProgram("ir-cache-test", key)
	if !ok {
		t.Fatal("lowered typed IR cache miss after save")
	}
	want, _, err := emitTypedIRC(original)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := emitTypedIRC(loaded)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatal("cache round trip changed generated C")
	}
	if _, ok := loadTypedIRProgram("ir-cache-test", "missing-key"); ok {
		t.Fatal("unexpected hit for unknown cache key")
	}
	// Defines and source contents invalidate the IR; codegen flags do not
	// appear in this key at all (the generated-C cache still covers them).
	if other := typedIRCacheKey(packages, []string{"PLAY"}); other == key {
		t.Fatal("-D defines missing from lowered IR cache key")
	}
	packages[0].Files[0].Content = src + "\n# changed\n"
	if other := typedIRCacheKey(packages, []string{"DEMO_SHOT"}); other == key {
		t.Fatal("source content missing from lowered IR cache key")
	}
}
