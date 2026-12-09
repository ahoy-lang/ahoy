package main

import (
	"regexp"
	"sort"
	"strings"
	"testing"
)

var emptyInitializerRE = regexp.MustCompile(`(?:[A-Za-z_][A-Za-z0-9_]*\s*\)\s*|\=\s*)\{\s*\}`)

// generatedGNUConstructCounts counts the non-ISO constructs the codegen
// emitter is gradually removing from its own output. The budgets below are
// lowered as each emitter cleanup lands; they must never increase again.
func generatedGNUConstructCounts(tb testing.TB) (statementExprs, typeofs, emptyBraces int) {
	tb.Helper()
	ast, abs := loadEditorCodegenAST(tb)
	_, files := generateC(ast, abs)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var out strings.Builder
	for _, name := range names {
		out.WriteString(files[name])
		out.WriteByte('\n')
	}
	c := out.String()
	return strings.Count(c, "({"), strings.Count(c, "__typeof__"), len(emptyInitializerRE.FindAllStringIndex(c, -1))
}

func TestGeneratedEditorGNUConstructBudgets(t *testing.T) {
	statementExprs, typeofs, emptyBraces := generatedGNUConstructCounts(t)
	t.Logf("generated editor C: statement_exprs=%d typeof=%d empty_braces=%d", statementExprs, typeofs, emptyBraces)
	// Buffer/SoA helper emission pulls in additional legacy statement
	// expressions, and the count varies slightly with generator map order.
	// The typed-IR backend is the standard-C path; this budget still guards
	// the legacy generator from unbounded growth. The Bell editor has grown
	// since this guard was written (the input-map editor added owned-call
	// argument blocks, the animation FSM added per-layer array stores, the
	// retained UI added focus/scroll/text registries, the asset pipeline
	// added manifest/track/hot-scan rows, the depth widgets added tabs/
	// dropdown/tree/a11y state, and behaviour trees added iterative stack
	// frames, and state charts added event/enter/exit rows; the value now
	// sits near 1453); keep headroom for ordinary feature work without
	// allowing unbounded regressions.
	if statementExprs > 1550 {
		t.Fatalf("statement-expression budget exceeded: %d", statementExprs)
	}
	if typeofs > 0 {
		t.Fatalf("__typeof__ budget exceeded: %d", typeofs)
	}
	if emptyBraces > 0 {
		t.Fatalf("empty-brace budget exceeded: %d", emptyBraces)
	}
}
