package main

import (
	"os"
	"path/filepath"
	"testing"

	"ahoy"
	"ahoy/source/internal/typedir"
)

func loadEditorCodegenInputs(tb testing.TB) (*ahoy.ASTNode, string, []*ahoy.ASTNode) {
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
	var packageASTs []*ahoy.ASTNode
	for _, imported := range collectPackages(pkg, imports) {
		for _, file := range imported.Files {
			if file.AST != nil {
				packageASTs = append(packageASTs, file.AST)
			}
		}
	}
	return MergeWithImports(pkg, imports), abs, packageASTs
}

func loadEditorCodegenAST(tb testing.TB) (*ahoy.ASTNode, string) {
	ast, abs, _ := loadEditorCodegenInputs(tb)
	return ast, abs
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

// BenchmarkGenerateTypedIRCEditor measures the complete cold typed-IR path on
// the same 28-file Bell editor program, excluding parsing, linting and C
// compilation just like BenchmarkGenerateCEditor.
func BenchmarkGenerateTypedIRCEditor(b *testing.B) {
	ast, abs, packageASTs := loadEditorCodegenInputs(b)
	typedir.SetDefines([]string{"DEMO_SHOT"})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		program, err := typedir.Build(ast, abs, packageASTs...)
		if err != nil {
			b.Fatal(err)
		}
		// The optimization stage is part of the production typed-IR pipeline.
		typedir.Optimize(program)
		c, err := typedir.EmitC11(program)
		if err != nil {
			b.Fatal(err)
		}
		if c == "" {
			b.Fatal("typed IR generated empty C")
		}
	}
}

func BenchmarkEmitTypedIRCEditor(b *testing.B) {
	ast, abs, packageASTs := loadEditorCodegenInputs(b)
	typedir.SetDefines([]string{"DEMO_SHOT"})
	program, err := typedir.Build(ast, abs, packageASTs...)
	if err != nil {
		b.Fatal(err)
	}
	typedir.Optimize(program)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := typedir.EmitC11(program); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkEmitTypedIRCEditorCached measures the function-level emission cache
// on the full 28-file editor program.
func BenchmarkEmitTypedIRCEditorCached(b *testing.B) {
	ast, abs, packageASTs := loadEditorCodegenInputs(b)
	typedir.SetDefines([]string{"DEMO_SHOT"})
	program, err := typedir.Build(ast, abs, packageASTs...)
	if err != nil {
		b.Fatal(err)
	}
	typedir.Optimize(program)
	cache := typedir.NewDiskEmitterCache(filepath.Join(b.TempDir(), "fncache"))
	if _, err := typedir.EmitC11WithCache(program, cache); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := typedir.EmitC11WithCache(program, cache); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkTypedIROptimizeEditor isolates the steady-state cost of the
// optimization traversal on a fully lowered 28-file program.
func BenchmarkTypedIROptimizeEditor(b *testing.B) {
	ast, abs, packageASTs := loadEditorCodegenInputs(b)
	typedir.SetDefines([]string{"DEMO_SHOT"})
	program, err := typedir.Build(ast, abs, packageASTs...)
	if err != nil {
		b.Fatal(err)
	}
	// Warm the program once so the benchmark measures a stable traversal.
	typedir.Optimize(program)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		typedir.Optimize(program)
	}
}
