package typedir

import (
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
	if _, err := BuildWithCache(combined, mainPath, cache); err != nil {
		t.Fatal(err)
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
	for _, fn := range program.Functions {
		if fn.Name == "helper" && len(fn.Body) > 0 {
			if lit := fn.Body[len(fn.Body)-1].Expr; lit == nil || lit.Value != "42" {
				t.Fatalf("helper was not re-lowered: %+v", lit)
			}
		}
	}
}

func TestPreScanSkeletonCache(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.ahoy")
	helperPath := filepath.Join(dir, "helper.ahoy")
	if err := os.WriteFile(mainPath, []byte("program p\n@ main || do\n v: int = helper()\n print(v)\n$\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helperPath, []byte("program p\n@ helper || int do\n return 41\n$\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainAST := parseWithFile(t, "program p\n@ main || do\n v: int = helper()\n print(v)\n$\n", mainPath)
	helperAST := parseWithFile(t, "program p\n@ helper || int do\n return 41\n$\n", helperPath)
	combined := &ahoy.ASTNode{Children: append(mainAST.Children, helperAST.Children[1:]...)}

	cache := newCountingLowerCache()
	if _, err := BuildWithCache(combined, mainPath, cache); err != nil {
		t.Fatal(err)
	}
	if cache.skeletonHits != 0 || len(cache.skeletons) != 1 {
		t.Fatalf("cold pre-scan cache = %+v", cache)
	}
	if _, err := BuildWithCache(combined, mainPath, cache); err != nil {
		t.Fatal(err)
	}
	if cache.skeletonHits != 1 {
		t.Fatalf("pre-scan skeleton was not reused: %+v", cache)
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
