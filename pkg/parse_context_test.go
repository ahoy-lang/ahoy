package ahoy

import (
	"context"
	"strings"
	"testing"
)

func TestParseSyntaxContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ast, diagnostics := ParseSyntaxWithPathContext(ctx, Tokenize("program p\n@ main || do\n$\n"), "cancel.ahoy")
	if ast != nil {
		t.Fatal("cancelled parse returned an AST")
	}
	if len(diagnostics) == 0 || !strings.Contains(diagnostics[len(diagnostics)-1].Message, "cancelled") {
		t.Fatalf("cancellation diagnostic missing: %v", diagnostics)
	}
}

func TestParseLintContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ast, diagnostics := ParseLintWithPathContext(ctx, Tokenize("program p\n@ main || do\n$\n"), "cancel.ahoy")
	if ast != nil {
		t.Fatal("cancelled lint parse returned an AST")
	}
	if len(diagnostics) == 0 || !strings.Contains(diagnostics[len(diagnostics)-1].Message, "cancelled") {
		t.Fatalf("cancellation diagnostic missing: %v", diagnostics)
	}
}
