package ahoy

import "testing"

// Bitwise operators deliberately do NOT follow C's precedence: they bind
// tighter than comparisons, and shifts bind tighter than addition. These
// tests pin the parse tree so a future refactor cannot silently restore the
// C behaviour (`flags & MASK is 0` -> `flags & (MASK is 0)`).
func TestBitwisePrecedence(t *testing.T) {
	tests := []struct {
		name  string
		expr  string
		outer string
		inner string
	}{
		{"and before comparison", "1 & 2 is 0", "is", "&"},
		{"or before comparison", "1 | 2 is 3", "is", "|"},
		{"xor before comparison", "1 ~ 2 is 3", "is", "~"},
		// Arithmetic keeps its usual C/Python/Rust precedence over shifts;
		// only the bitwise-vs-comparison ordering is changed here.
		{"addition before shift", "1 << 2 + 3", "<<", "+"},
		{"shift before comparison", "1 << 2 is 4", "is", "<<"},
		{"and before or", "1 & 2 | 4", "|", "&"},
		{"and binds tighter than xor", "1 & 2 ~ 4", "~", "&"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := "program p\n@ main || do\n  x:int = " + tt.expr + "\n$\n"
			ast := Parse(Tokenize(src))
			var init *ASTNode
			var walk func(*ASTNode)
			walk = func(n *ASTNode) {
				if n == nil {
					return
				}
				if n.Type == NODE_VARIABLE_DECLARATION && len(n.Children) > 0 {
					init = n.Children[len(n.Children)-1]
				}
				for _, c := range n.Children {
					walk(c)
				}
			}
			walk(ast)
			if init == nil || init.Type != NODE_BINARY_OP || init.Value != tt.outer {
				t.Fatalf("outer operator of %q = %#v, want %q", tt.expr, init, tt.outer)
			}
			foundInner := false
			for _, child := range init.Children {
				if child != nil && child.Type == NODE_BINARY_OP && child.Value == tt.inner {
					foundInner = true
				}
			}
			if !foundInner {
				t.Fatalf("inner operator of %q not found in %#v, want %q", tt.expr, init.Children, tt.inner)
			}
		})
	}
}

func TestBitwiseSymbolsTokenize(t *testing.T) {
	got := Tokenize("x:int = !1 ~ 2 & 3 | 4 << 5 >> 6")
	want := []TokenType{
		TOKEN_IDENTIFIER, TOKEN_ASSIGN, TOKEN_INT_TYPE, TOKEN_EQUALS,
		TOKEN_BNOT, TOKEN_NUMBER, TOKEN_BXOR, TOKEN_NUMBER,
		TOKEN_AMPERSAND, TOKEN_NUMBER, TOKEN_PIPE, TOKEN_NUMBER,
		TOKEN_SHL, TOKEN_NUMBER, TOKEN_SHR, TOKEN_NUMBER,
		TOKEN_NEWLINE, TOKEN_EOF,
	}
	if len(got) != len(want) {
		t.Fatalf("got %d tokens, want %d: %#v", len(got), len(want), got)
	}
	for i, tok := range got {
		if tok.Type != want[i] {
			t.Fatalf("token %d = %v, want %v", i, tok.Type, want[i])
		}
	}
}
