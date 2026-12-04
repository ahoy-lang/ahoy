package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ahoy"
)

// Generic functions must produce one specialised C body per call-site type
// tuple, not a single intptr_t body.
func TestGenericSpecializesPerTypeTuple(t *testing.T) {
	src := `@ add |a, b| infer do
  return a + b
$
@ main || do
  x: add(1, 2)
  y: add(1.5, 2.5)
  print(x)
  print(y)
$
`
	_, files := generateC(ahoy.Parse(ahoy.Tokenize(src)), "generic.ahoy")
	c := files["main.c"]
	if !strings.Contains(c, "add__gen_int_int") || !strings.Contains(c, "add__gen_float_float") {
		t.Fatalf("expected one C body per argument type tuple, got:\n%s", c[:min(len(c), 2000)])
	}
}

// The print helpers must grow their buffers; a fixed 4096-byte buffer
// overflows on a large os.open_file() array or a dictionary with many rows.
func TestPrintHelpersUseGrowableBuffers(t *testing.T) {
	src := `@ main || do
  a: [1, 2, 3]
  d: <"a": 1, "b": 2>
  print(a)
  print(d)
$
`
	_, files := generateC(ahoy.Parse(ahoy.Tokenize(src)), "prints.ahoy")
	c := files["main.c"]
	if !strings.Contains(c, "ahoy_fmt_array") || !strings.Contains(c, "ahoy_fmt_dict") {
		t.Fatal("print helpers must use the recursive type-aware formatter")
	}
	if strings.Contains(c, "malloc(4096)") {
		t.Fatal("print helpers must not use a fixed 4096-byte buffer")
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// Generic metadata must survive the gob file cache. ASTNodeExtra is
// unexported and therefore not serialized, so GenericMeta is the exported
// carrier that keeps monomorphization working after a cache hit.
func TestGenericMetadataSurvivesFileCache(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "generic_cache.ahoy")
	src := "program generic_cache\nstruct Box[T]:\n  value:T\n$\n@ main || do\n  b: Box[int] = Box{value: 1}\n  print(b.value)\n$\n"
	if err := os.WriteFile(path, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	InitBuildCache(true)
	GetBuildCache().CacheDir = t.TempDir()
	GetBuildCache().SetProgramName("generic_cache_test")
	t.Cleanup(func() { InitBuildCache(false) })

	pm := NewPackageManager(dir)
	pm.ValidateOnLoad = false
	if _, err := pm.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	pm2 := NewPackageManager(dir)
	pm2.ValidateOnLoad = false
	pf, err := pm2.LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	var walk func(*ahoy.ASTNode)
	walk = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_STRUCT_DECLARATION && n.Value == "Box" {
			found = len(n.GenericParams()) == 1 && n.GenericParams()[0] == "T"
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(pf.AST)
	if !found {
		t.Fatal("cached AST lost the generic parameter list")
	}
}
