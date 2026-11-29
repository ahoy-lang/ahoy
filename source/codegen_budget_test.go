package main

import (
	"os"
	"testing"
	"time"

	"ahoy/source/internal/typedir"
)

// Performance guard for the 28-file Bell editor codegen path. Thresholds are
// deliberately generous (roughly 2-3x the observed baseline) so a loaded CI
// machine does not produce false failures, while a real regression such as
// adding an O(n^2) pass is still caught.
//
// Set AHOY_SKIP_PERF_GUARD=1 to skip on intentionally slow or constrained hosts.
func TestEditorCodegenBudget(t *testing.T) {
	if os.Getenv("AHOY_SKIP_PERF_GUARD") != "" {
		t.Skip("performance guard disabled")
	}
	const typedBudget = 600 * time.Millisecond
	const legacyBudget = 350 * time.Millisecond

	typed := testing.Benchmark(func(b *testing.B) {
		ast, abs, packageASTs := loadEditorCodegenInputs(b)
		typedir.SetDefines([]string{"DEMO_SHOT"})
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			program, err := typedir.Build(ast, abs, packageASTs...)
			if err != nil {
				b.Fatal(err)
			}
			typedir.Optimize(program)
			if _, err := typedir.EmitC11(program); err != nil {
				b.Fatal(err)
			}
		}
	})
	if got := time.Duration(typed.NsPerOp()); got > typedBudget {
		t.Fatalf("typed editor codegen regressed: %s (budget %s)", got, typedBudget)
	}
	t.Logf("typed editor codegen: %s", time.Duration(typed.NsPerOp()))

	legacy := testing.Benchmark(func(b *testing.B) {
		ast, abs := loadEditorCodegenAST(b)
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			generateC(ast, abs)
		}
	})
	if got := time.Duration(legacy.NsPerOp()); got > legacyBudget {
		t.Fatalf("legacy editor codegen regressed: %s (budget %s)", got, legacyBudget)
	}
	t.Logf("legacy editor codegen: %s", time.Duration(legacy.NsPerOp()))
}
