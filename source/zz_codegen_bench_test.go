package main

import (
	"os"
	"path/filepath"
	"testing"

	"ahoy"
)

func loadEditorCodegenAST(tb testing.TB) (*ahoy.ASTNode, string) {
	tb.Helper()
	abs, err := filepath.Abs("../../bell/editor/main.ahoy")
	if err != nil {
		tb.Skip(err)
	}
	if _, err := os.Stat(abs); err != nil {
		tb.Skip("bell/editor not present:", err)
	}

	pm := NewPackageManager(filepath.Dir(abs))
	pm.ValidateOnLoad = false
	pkg, err := pm.LoadPackageFromFile(abs)
	if err != nil {
		tb.Fatal(err)
	}
	imports, err := resolveImports(pkg, pm, abs)
	if err != nil {
		tb.Fatal(err)
	}
	return MergeWithImports(pkg, imports), abs
}

// TestParallelCodegenEditor exercises the parallel function-body path on a
// real multi-file program. Used under -race to keep worker snapshots honest.
func TestParallelCodegenEditor(t *testing.T) {
	ast, abs := loadEditorCodegenAST(t)
	_, files := generateC(ast, abs)
	if files["main.c"] == "" {
		t.Fatal("parallel codegen produced no main.c")
	}
	if len(files) < 10 {
		t.Fatalf("parallel codegen produced only %d files", len(files))
	}
}

// BenchmarkGenerateCEditor measures the full Ahoy -> C codegen step on the
// Bell editor program (28 files) without parsing, linting, or C compilation.
// It skips when the sibling bell checkout is not present.
func BenchmarkGenerateCEditor(b *testing.B) {
	ast, abs := loadEditorCodegenAST(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		generateC(ast, abs)
	}
}
