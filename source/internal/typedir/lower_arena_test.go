package typedir

import "testing"

func TestExprArenaKeepsStableDistinctExpressions(t *testing.T) {
	b := &builder{}
	first := b.newExpr(Expr{Kind: ExprLiteral, Value: "first"})
	if first.Value != "first" {
		t.Fatal("arena expression lost its initial value")
	}

	// Force allocation of a second chunk and verify pointers from the first
	// chunk remain valid and distinct.
	seen := map[*Expr]bool{first: true}
	for i := 0; i < 2*exprChunkSize; i++ {
		value := string(rune('a' + i%26))
		expr := b.newExpr(Expr{Kind: ExprLiteral, Value: value})
		if seen[expr] {
			t.Fatalf("arena reused expression pointer at index %d", i)
		}
		seen[expr] = true
	}
	if first.Value != "first" {
		t.Fatalf("earlier arena expression was overwritten: %q", first.Value)
	}
	if len(b.exprChunks) < 2 {
		t.Fatalf("expected multiple arena chunks, got %d", len(b.exprChunks))
	}
}
