package typedir

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	ahoy "ahoy"
)

type countingLowerCache struct {
	entries      map[string]*Function
	skeletons    map[string]*lowerSkeleton
	stores       int
	hits         int
	skeletonHits int
}

func (c *countingLowerCache) LookupSkeleton(key string) (*lowerSkeleton, bool) {
	s, ok := c.skeletons[key]
	if ok {
		c.skeletonHits++
	}
	return s, ok
}

func (c *countingLowerCache) StoreSkeleton(key string, s *lowerSkeleton) {
	if c.skeletons == nil {
		c.skeletons = map[string]*lowerSkeleton{}
	}
	c.skeletons[key] = s
}

func newCountingLowerCache() *countingLowerCache {
	return &countingLowerCache{entries: map[string]*Function{}}
}

func (c *countingLowerCache) Lookup(key string) (*Function, bool) {
	fn, ok := c.entries[key]
	if ok {
		c.hits++
	}
	return fn, ok
}

func (c *countingLowerCache) Store(key string, fn *Function) {
	c.entries[key] = fn
	c.stores++
}

func parseWithFile(t *testing.T, src, path string) *ahoy.ASTNode {
	t.Helper()
	ast := ahoy.Parse(ahoy.Tokenize(src))
	for _, child := range ast.Children {
		child.File = path
	}
	return ast
}

func TestLowerCachePerSourceReuse(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.ahoy")
	helperPath := filepath.Join(dir, "helper.ahoy")
	extraPath := filepath.Join(dir, "extra.ahoy")
	writeSources := func(helperBody string) {
		if err := os.WriteFile(mainPath, []byte(`program p
import "helper.ahoy"
@ main || do
    v: int = helper()
    w: int = extra()
    print(v, w)
$
`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(helperPath, []byte("program p\n@ helper || int do\n    return "+helperBody+"\n$\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(extraPath, []byte("program p\n@ extra || int do\n    return 7\n$\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeSources("41")
	mainSrc := "program p\nimport \"helper.ahoy\"\n@ main || do\n    v: int = helper()\n    w: int = extra()\n    print(v, w)\n$\n"
	mainAST := parseWithFile(t, mainSrc, mainPath)
	helperAST := parseWithFile(t, "program p\n@ helper || int do\n    return 41\n$\n", helperPath)
	extraAST := parseWithFile(t, "program p\n@ extra || int do\n    return 7\n$\n", extraPath)
	// Call-free function bodies in separate files are cacheable; main calls
	// other functions and is always re-lowered so external registration stays
	// consistent.
	combined := &ahoy.ASTNode{Children: append(append(mainAST.Children, helperAST.Children[1:]...), extraAST.Children[1:]...)}

	cache := newCountingLowerCache()
	if _, err := BuildWithCache(combined, mainPath, cache); err != nil {
		t.Fatal(err)
	}
	if cache.stores != 2 || cache.hits != 0 {
		t.Fatalf("cold lowering = %+v", cache)
	}
	cache.stores, cache.hits = 0, 0
	warm, err := BuildWithCache(combined, mainPath, cache)
	if err != nil {
		t.Fatal(err)
	}
	if warm.CachedBodies != 2 {
		t.Fatalf("warm build reported %d cached bodies, want 2", warm.CachedBodies)
	}
	if cache.hits != 2 || cache.stores != 0 {
		t.Fatalf("warm lowering = %+v", cache)
	}

	// Change only the helper body on disk: its function must re-lower while
	// main's function body is reused.
	writeSources("42")
	helperAST = parseWithFile(t, "program p\n@ helper || int do\n    return 42\n$\n", helperPath)
	combined = &ahoy.ASTNode{Children: append(append(mainAST.Children, helperAST.Children[1:]...), extraAST.Children[1:]...)}
	cache.stores, cache.hits = 0, 0
	program, err := BuildWithCache(combined, mainPath, cache)
	if err != nil {
		t.Fatal(err)
	}
	if cache.stores != 1 || cache.hits != 1 {
		t.Fatalf("one-file edit = %+v", cache)
	}
	if program.CachedBodies != 1 {
		t.Fatalf("one-file edit reported %d cached bodies, want 1", program.CachedBodies)
	}
	for _, fn := range program.Functions {
		if fn.Name == "helper" && len(fn.Body) > 0 {
			if lit := fn.Body[len(fn.Body)-1].Expr; lit == nil || lit.Value != "42" {
				t.Fatalf("helper was not re-lowered: %+v", lit)
			}
		}
	}
}

func assertSkeletonDeclarations(t *testing.T, program *Program) {
	t.Helper()
	foundInner := false
	for _, def := range program.Structs {
		if def.Name == "Inner" {
			foundInner = true
		}
	}
	if !foundInner || len(program.Enums) != 1 ||
		len(program.Sums) != 1 || len(program.Contracts) != 1 {
		t.Fatalf("declaration tables lost on skeleton hit: structs=%d enums=%d sums=%d contracts=%d",
			len(program.Structs), len(program.Enums), len(program.Sums), len(program.Contracts))
	}
	if len(program.CStructs) == 0 || len(program.Globals) < 2 || len(program.Functions) != 3 {
		t.Fatalf("header/global/function tables lost on skeleton hit: cstructs=%d globals=%d funcs=%d",
			len(program.CStructs), len(program.Globals), len(program.Functions))
	}
	var main *Function
	for _, fn := range program.Functions {
		if fn.Name == "main" {
			main = fn
		}
	}
	if main == nil || len(main.Body) == 0 {
		t.Fatal("function bodies were not lowered after skeleton restore")
	}
}

func TestPreScanSkeletonCache(t *testing.T) {
	dir := t.TempDir()
	headerPath := filepath.Join(dir, "types.h")
	if err := os.WriteFile(headerPath, []byte("typedef struct { int x; } Point;\nint header_add(int a, int b);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(dir, "main.ahoy")
	src := fmt.Sprintf(`program p
import %q

enum Color:
 red
 green
$

struct Inner:
 value: int
$

sum Shape:
 None
 Circle|radius:int|
$

@ (i Inner) read || int do
 return i.value
$

contract Reader:
 read || int
$

seed: int = 2
limit: int = 5

@ helper || int do
 return seed
$

@ main || do
 v: int = helper()
 print(v)
$
`, headerPath)
	if err := os.WriteFile(mainPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	ast := parseWithFile(t, src, mainPath)

	scanCount := 0
	oldHook := declarationScanHook
	declarationScanHook = func() { scanCount++ }
	defer func() { declarationScanHook = oldHook }()

	cache := newCountingLowerCache()
	program, err := BuildWithCache(ast, mainPath, cache)
	if err != nil {
		t.Fatal(err)
	}
	if scanCount != 1 {
		t.Fatalf("cold build ran %d declaration scans, want 1", scanCount)
	}
	if cache.skeletonHits != 0 || len(cache.skeletons) != 1 {
		t.Fatalf("cold skeleton cache = %+v", cache)
	}
	assertSkeletonDeclarations(t, program)

	// Warm build: identical declarations must skip every pre-scan.
	program, err = BuildWithCache(ast, mainPath, cache)
	if err != nil {
		t.Fatal(err)
	}
	if scanCount != 1 {
		t.Fatalf("warm build re-ran declaration scans: %d", scanCount)
	}
	if cache.skeletonHits != 1 {
		t.Fatalf("skeleton was not reused: %+v", cache)
	}
	assertSkeletonDeclarations(t, program)

	// A one-file body edit must still hit the skeleton and re-lower only that body.
	edited := fmt.Sprintf(`program p
import %q

enum Color:
 red
 green
$

struct Inner:
 value: int
$

sum Shape:
 None
 Circle|radius:int|
$

@ (i Inner) read || int do
 return i.value
$

contract Reader:
 read || int
$

seed: int = 2
limit: int = 5

@ helper || int do
 return 42
$

@ main || do
 v: int = helper()
 print(v)
$
`, headerPath)
	if err := os.WriteFile(mainPath, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	editedAST := parseWithFile(t, edited, mainPath)
	program, err = BuildWithCache(editedAST, mainPath, cache)
	if err != nil {
		t.Fatal(err)
	}
	if scanCount != 1 {
		t.Fatalf("one-file edit re-ran declaration scans: %d", scanCount)
	}
	if cache.skeletonHits != 2 {
		t.Fatalf("one-file edit missed the skeleton: %+v", cache)
	}
	assertSkeletonDeclarations(t, program)
	for _, fn := range program.Functions {
		if fn.Name == "helper" {
			if len(fn.Body) == 0 || fn.Body[len(fn.Body)-1].Expr == nil ||
				fn.Body[len(fn.Body)-1].Expr.Value != "42" {
				t.Fatalf("edited helper body was not re-lowered: %+v", fn.Body)
			}
		}
	}
}

func TestDiskLowerCacheRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "lowercache")
	cache := NewDiskLowerCache(dir)
	fn := &Function{Name: "f", Result: TypeInt}
	cache.Store("group|entry", fn)
	cache.Flush()
	cache = NewDiskLowerCache(dir)
	if got, ok := cache.Lookup("group|entry"); !ok || got.Name != "f" {
		t.Fatalf("disk round trip failed: %+v %v", got, ok)
	}
}

func TestLowerCachePreservesBodyExtras(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.ahoy")
	src := `program extras
@ f || int do
 static hits: int = 0
 hits = hits + 1
 base: int = hits + 1
 callback: fn|int|->int = (x:int): x + base
 y: int = switch base:
   on 2: callback(3)
   _: 0
 $
 return y
$

@ main || do
 print(f(), f())
$
`
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	ast := parseWithFile(t, src, path)

	uncached, err := BuildWithCache(ast, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := EmitC11(uncached)
	if err != nil {
		t.Fatal(err)
	}
	if len(uncached.Lambdas) == 0 || len(uncached.Statics) == 0 || len(uncached.SwitchExprs) == 0 {
		t.Fatalf("test source did not generate body extras: lambdas=%d statics=%d switches=%d",
			len(uncached.Lambdas), len(uncached.Statics), len(uncached.SwitchExprs))
	}

	cache := newCountingLowerCache()
	cold, err := BuildWithCache(ast, path, cache)
	if err != nil {
		t.Fatal(err)
	}
	warm, err := BuildWithCache(ast, path, cache)
	if err != nil {
		t.Fatal(err)
	}
	if cache.hits == 0 {
		t.Fatal("function bodies were not reused on the warm build")
	}
	first, err := EmitC11(cold)
	if err != nil {
		t.Fatal(err)
	}
	second, err := EmitC11(warm)
	if err != nil {
		t.Fatal(err)
	}
	if first != plain || second != plain {
		t.Fatalf("body cache changed emitted C: cold=%d warm=%d uncached=%d", len(first), len(second), len(plain))
	}
}

func TestCachedBodiesAreOptimized(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.ahoy")
	src := `program cachedopt
@ helper || int do
 return 41
$

@ main || do
 v: int = helper()
 print(v)
$
`
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	ast := parseWithFile(t, src, path)
	cache := newCountingLowerCache()
	cold, err := BuildWithCache(ast, path, cache)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(cold)
	for _, fn := range cold.Functions {
		if !fn.Optimized {
			t.Fatalf("cold function %s was not marked optimized", fn.Name)
		}
	}

	warm, err := BuildWithCache(ast, path, cache)
	if err != nil {
		t.Fatal(err)
	}
	for _, fn := range warm.Functions {
		if fn.Name == "helper" && !fn.Optimized {
			t.Fatal("cached body lost its optimized marker")
		}
	}
	// Re-optimizing a cached, already-optimized function must be a no-op.
	if stats := Optimize(warm); stats != (OptimizeStats{}) {
		t.Fatalf("optimizer redid work on cached bodies: %+v", stats)
	}
}
