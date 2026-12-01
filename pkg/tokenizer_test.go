package ahoy

import (
	"reflect"
	"strings"
	"testing"
)

func TestTokenizeLineBoundaries(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  []Token
	}{
		{name: "empty", input: "", want: []Token{{Type: TOKEN_EOF}}},
		{name: "blank", input: "\n", want: []Token{{Type: TOKEN_EOF}}},
		{name: "no trailing newline", input: "x", want: []Token{
			{Type: TOKEN_IDENTIFIER, Value: "x", Line: 1, Column: 1},
			{Type: TOKEN_NEWLINE, Line: 1},
			{Type: TOKEN_EOF},
		}},
		{name: "trailing newline", input: "x\n", want: []Token{
			{Type: TOKEN_IDENTIFIER, Value: "x", Line: 1, Column: 1},
			{Type: TOKEN_NEWLINE, Line: 1},
			{Type: TOKEN_EOF},
		}},
		{name: "trailing blank line", input: "x\n\n", want: []Token{
			{Type: TOKEN_IDENTIFIER, Value: "x", Line: 1, Column: 1},
			{Type: TOKEN_NEWLINE, Line: 1},
			{Type: TOKEN_EOF},
		}},
		{name: "leading blank line and CRLF", input: "\nx\r\n", want: []Token{
			{Type: TOKEN_IDENTIFIER, Value: "x", Line: 2, Column: 1},
			{Type: TOKEN_NEWLINE, Line: 2},
			{Type: TOKEN_EOF},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Tokenize(tt.input); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Tokenize(%q) = %#v; want %#v", tt.input, got, tt.want)
			}
		})
	}
}

func TestTokenizeBlockComments(t *testing.T) {
	t.Run("inline comment between tokens keeps columns", func(t *testing.T) {
		got := Tokenize("print(x) /? explain ?/ print(y)")
		var wants []Token
		for _, want := range []Token{
			{Type: TOKEN_PRINT, Value: "print", Line: 1, Column: 1},
			{Type: TOKEN_LPAREN, Value: "(", Line: 1, Column: 6},
			{Type: TOKEN_IDENTIFIER, Value: "x", Line: 1, Column: 7},
			{Type: TOKEN_RPAREN, Value: ")", Line: 1, Column: 8},
			{Type: TOKEN_PRINT, Value: "print", Line: 1, Column: 24},
			{Type: TOKEN_LPAREN, Value: "(", Line: 1, Column: 29},
			{Type: TOKEN_IDENTIFIER, Value: "y", Line: 1, Column: 30},
			{Type: TOKEN_RPAREN, Value: ")", Line: 1, Column: 31},
			{Type: TOKEN_NEWLINE, Line: 1},
			{Type: TOKEN_EOF},
		} {
			wants = append(wants, want)
		}
		if !reflect.DeepEqual(got, wants) {
			t.Fatalf("Tokenize() = %#v; want %#v", got, wants)
		}
	})

	t.Run("multiline comment does not affect indentation", func(t *testing.T) {
		src := "@ f || do\n  /? first line\n  second line ?/\n  print(x)\n$"
		var kinds []TokenType
		for _, tok := range Tokenize(src) {
			if tok.Type == TOKEN_INDENT || tok.Type == TOKEN_DEDENT {
				kinds = append(kinds, tok.Type)
			}
		}
		if len(kinds) != 2 || kinds[0] != TOKEN_INDENT || kinds[1] != TOKEN_DEDENT {
			t.Fatalf("expected one INDENT and one DEDENT, got %v", kinds)
		}
	})

	t.Run("question mark inside block comment is not a line comment", func(t *testing.T) {
		got := Tokenize("/? a ? b ?/ x")
		if len(got) != 3 || got[0].Type != TOKEN_IDENTIFIER || got[0].Value != "x" {
			t.Fatalf("expected x to survive the comment, got %#v", got)
		}
	})

	t.Run("delimiters inside strings are ignored", func(t *testing.T) {
		got := Tokenize(`print("/? not a comment ?/") ? real comment /? also ?/`)
		if len(got) != 6 || got[2].Type != TOKEN_STRING || got[2].Value != "/? not a comment ?/" {
			t.Fatalf("string was mangled: %#v", got)
		}
	})

	t.Run("trailing single-line comment hides delimiters", func(t *testing.T) {
		got := Tokenize("x ? /? not opened")
		if len(got) != 3 || got[0].Value != "x" {
			t.Fatalf("expected single-line comment to win, got %#v", got)
		}
	})

	t.Run("ternary operator before a block comment", func(t *testing.T) {
		got := Tokenize("x:int = ?? /? pick a ?/ 3 : 4")
		found := false
		for _, tok := range got {
			if tok.Type == TOKEN_TERNARY {
				found = true
			}
		}
		if !found {
			t.Fatalf("ternary should survive the following block comment, got %#v", got)
		}
	})

	t.Run("unterminated comment is diagnosed", func(t *testing.T) {
		_, errs := TokenizeWithDiagnostics("x\n/? never closed\ny")
		if len(errs) != 1 || errs[0].Line != 2 || !strings.Contains(errs[0].Message, "Unterminated") {
			t.Fatalf("expected one unterminated-comment error on line 2, got %#v", errs)
		}
	})
}
