package ahoy

import (
	"reflect"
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
