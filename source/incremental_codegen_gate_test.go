package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ahoy"
	"ahoy/source/internal/typedir"
)

// Self-contained stand-in for the multi-file editor program. The editor
// fixture used by TestEditorCodegenBudget lives in the separate bell checkout,
// so CI skips that test. This fixture is generated in a temp dir and exercises
// the same lower-cache / optimize / per-function-C-cache path on every build,
// which lets CI catch a regression in incremental codegen.

func writeIncrementalFixture(t *testing.T, dir string) string {
	t.Helper()
	const files = 12
	const funcsPerFile = 30
	mainPath := filepath.Join(dir, "main.ahoy")
	var mainSrc strings.Builder
	mainSrc.WriteString("program incrcache\n\n")
	for f := 0; f < files; f++ {
		var src strings.Builder
		src.WriteString("program incrcache\n\n")
		for i := 0; i < funcsPerFile; i++ {
			fmt.Fprintf(&src, "@ f%d_%d |a:int| int do\n", f, i)
			fmt.Fprintf(&src, "    x: int = a + %d\n", i+1)
			fmt.Fprintf(&src, "    when x > 3 then return x $\n")
			src.WriteString("    return 0\n$\n\n")
		}
		name := fmt.Sprintf("part%d.ahoy", f)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&mainSrc, "@ call%d || do\n    print(f%d_0(1))\n$\n\n", f, f)
	}
	mainSrc.WriteString("@ main || do\n")
	for f := 0; f < files; f++ {
		fmt.Fprintf(&mainSrc, "    call%d()\n", f)
	}
	mainSrc.WriteString("$\n")
	if err := os.WriteFile(mainPath, []byte(mainSrc.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return mainPath
}

func loadIncrementalInputs(t *testing.T, mainPath string) (*ahoy.ASTNode, []*ahoy.ASTNode) {
	t.Helper()
	pm := NewPackageManager(filepath.Dir(mainPath))
	pm.ValidateOnLoad = false
	pkg, err := pm.LoadPackageFromFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	imports, err := resolveImports(pkg, pm, mainPath)
	if err != nil {
		t.Fatal(err)
	}
	var packageASTs []*ahoy.ASTNode
	for _, imported := range collectPackages(pkg, imports) {
		for _, file := range imported.Files {
			if file.AST != nil {
				packageASTs = append(packageASTs, file.AST)
			}
		}
	}
	return MergeWithImports(pkg, imports), packageASTs
}

type countedLowerCache struct {
	*typedir.DiskLowerCache
	hits, stores int
}

func (c *countedLowerCache) Lookup(key string) (*typedir.Function, bool) {
	fn, ok := c.DiskLowerCache.Lookup(key)
	if ok {
		c.hits++
	}
	return fn, ok
}

func (c *countedLowerCache) Store(key string, fn *typedir.Function) {
	c.stores++
	c.DiskLowerCache.Store(key, fn)
}

type countedEmitterCache struct {
	*typedir.DiskEmitterCache
	hits, stores int
}

func (c *countedEmitterCache) Lookup(key string) (string, int, bool) {
	text, temps, ok := c.DiskEmitterCache.Lookup(key)
	if ok {
		c.hits++
	}
	return text, temps, ok
}

func (c *countedEmitterCache) Store(key, text string, temps int) {
	c.stores++
	c.DiskEmitterCache.Store(key, text, temps)
}

func incrementalCodegen(t *testing.T, ast *ahoy.ASTNode, mainPath string, packageASTs []*ahoy.ASTNode, lower typedir.LowerCache, emit typedir.EmitterCache) string {
	t.Helper()
	program, err := typedir.BuildWithCache(ast, mainPath, lower, packageASTs...)
	if err != nil {
		t.Fatal(err)
	}
	typedir.Optimize(program)
	if flusher, ok := lower.(interface{ Flush() }); ok {
		flusher.Flush()
	}
	c, err := typedir.EmitC11WithCache(program, emit)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestIncrementalCodegenBudget(t *testing.T) {
	if os.Getenv("AHOY_SKIP_PERF_GUARD") != "" {
		t.Skip("performance guard disabled")
	}
	const editBudget = 600 * time.Millisecond

	dir := t.TempDir()
	mainPath := writeIncrementalFixture(t, dir)
	cacheDir := filepath.Join(dir, "cache")
	// Fresh instances for each build: a real incremental compile is a new
	// process, so reusing the same objects here would hide a broken Flush.
	newCaches := func() (*countedLowerCache, *countedEmitterCache) {
		return &countedLowerCache{
			DiskLowerCache: typedir.NewDiskLowerCache(filepath.Join(cacheDir, "lower")),
		}, &countedEmitterCache{
			DiskEmitterCache: typedir.NewDiskEmitterCache(filepath.Join(cacheDir, "emit")),
		}
	}
	lower, emit := newCaches()

	typedir.SetDefines([]string{"DEMO_SHOT"})
	ast, packageASTs := loadIncrementalInputs(t, mainPath)
	incrementalCodegen(t, ast, mainPath, packageASTs, lower, emit)

	// A one-line comment edit must reuse every unchanged function body and its
	// emitted C, while still producing exactly the same C as a full rebuild.
	src, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainPath, append(src, []byte("\n? one-line edit\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	ast, packageASTs = loadIncrementalInputs(t, mainPath)
	lower, emit = newCaches() // must reload everything from disk

	start := time.Now()
	got := incrementalCodegen(t, ast, mainPath, packageASTs, lower, emit)
	editTime := time.Since(start)

	wantAst, wantPackages := loadIncrementalInputs(t, mainPath)
	want := incrementalCodegen(t, wantAst, mainPath, wantPackages, nil, nil)
	if got != want {
		t.Fatal("incremental edit changed generated C")
	}
	if lower.hits < 300 || emit.hits < 300 {
		t.Fatalf("edit did not reuse cached functions: lower hits=%d emit hits=%d", lower.hits, emit.hits)
	}
	if editTime > editBudget {
		t.Fatalf("incremental codegen regressed: %s (budget %s)", editTime, editBudget)
	}
	t.Logf("incremental edit: %s, lower hits=%d emit hits=%d, %d bytes of C",
		editTime, lower.hits, emit.hits, len(got))
}
