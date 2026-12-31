package ahoy

import "strings"

// tokensText reconstructs readable Ahoy source from a contiguous token range.
// It is used for runtime diagnostics that show the user's expression (an
// assert condition, a dbg argument). Whitespace and comments are not in the
// token stream, so spacing is rebuilt with a small set of rules; string
// literals get their delimiters back.
func tokensText(tokens []Token) string {
	var b strings.Builder
	var prev Token
	havePrev := false
	for _, t := range tokens {
		switch t.Type {
		case TOKEN_NEWLINE, TOKEN_INDENT, TOKEN_DEDENT, TOKEN_SEMICOLON, TOKEN_EOF:
			continue
		}
		text := tokenSourceText(t)
		if text == "" {
			continue
		}
		if havePrev && tokenSpaceBetween(prev, t) {
			b.WriteByte(' ')
		}
		b.WriteString(text)
		prev = t
		havePrev = true
	}
	return b.String()
}

func tokenSourceText(t Token) string {
	switch t.Type {
	case TOKEN_STRING:
		return `"` + t.Value + `"`
	case TOKEN_F_STRING:
		return `f"` + t.Value + `"`
	case TOKEN_RAW_STRING:
		return "`" + t.Value + "`"
	case TOKEN_CHAR:
		return `'` + t.Value + `'`
	}
	return t.Value
}

func tokenSpaceBetween(prev, cur Token) bool {
	// No space after an opener or member dot.
	switch prev.Type {
	case TOKEN_LPAREN, TOKEN_LBRACKET, TOKEN_DOT, TOKEN_AT, TOKEN_HASH:
		return false
	}
	// No space before closers, commas or a member dot.
	switch cur.Type {
	case TOKEN_RPAREN, TOKEN_RBRACKET, TOKEN_COMMA, TOKEN_DOT:
		return false
	}
	// Calls and indexing attach to the callee/receiver, but a paren after a
	// keyword/operator (`not (x)`, `is (y)`) keeps its space.
	if cur.Type == TOKEN_LPAREN || cur.Type == TOKEN_LBRACKET {
		switch prev.Type {
		case TOKEN_IDENTIFIER, TOKEN_RPAREN, TOKEN_RBRACKET, TOKEN_STRING,
			TOKEN_STRING_TYPE, TOKEN_INT_TYPE, TOKEN_FLOAT_TYPE, TOKEN_BOOL_TYPE:
			return false
		}
		return true
	}
	return true
}
