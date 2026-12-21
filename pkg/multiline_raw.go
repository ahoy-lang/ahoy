package ahoy

import "strings"

// Raw (backtick) strings are allowed to span physical source lines. The
// tokenizer below is line-oriented for speed, so before it runs we collapse
// each multiline raw literal onto its opening line and append the removed
// newline characters as blank trailing lines. That keeps every subsequent
// token's line number exactly where it was in the original file.
//
// Newlines inside the collapsed literal are encoded with an internal escape
// (0x01 0x01); a literal 0x01 byte is encoded as 0x01 0x00 so the transform is
// byte-for-byte lossless. decodeRawString reverses it when the token is built.
const (
	rawEscape     = 0x01
	rawEscNewline = 0x01
	rawEscLiteral = 0x00
)

func encodeRawStringContent(content string) (string, int) {
	var b strings.Builder
	b.Grow(len(content))
	removed := 0
	for i := 0; i < len(content); i++ {
		c := content[i]
		if c == '\r' && i+1 < len(content) && content[i+1] == '\n' {
			continue // normalize CRLF to the newline that follows
		}
		switch c {
		case '\n':
			b.WriteByte(rawEscape)
			b.WriteByte(rawEscNewline)
			removed++
		case rawEscape:
			b.WriteByte(rawEscape)
			b.WriteByte(rawEscLiteral)
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), removed
}

// decodeRawString reverses encodeRawStringContent. Single-line raw strings
// pass through encode/decode too, so every TOKEN_RAW_STRING value has one
// representation.
func decodeRawString(value string) string {
	if strings.IndexByte(value, rawEscape) < 0 {
		return value
	}
	var b strings.Builder
	b.Grow(len(value))
	for i := 0; i < len(value); i++ {
		if value[i] == rawEscape && i+1 < len(value) {
			switch value[i+1] {
			case rawEscNewline:
				b.WriteByte('\n')
				i++
				continue
			case rawEscLiteral:
				b.WriteByte(rawEscape)
				i++
				continue
			}
		}
		b.WriteByte(value[i])
	}
	return b.String()
}

// rewriteMultilineRawStrings is the preprocessing pass described above. It
// deliberately does not touch quoted strings, line comments or block comments.
func rewriteMultilineRawStrings(input string) string {
	if strings.IndexByte(input, '`') < 0 {
		return input
	}
	var b strings.Builder
	b.Grow(len(input) + 16)
	pendingNewlines := 0
	flushPending := func() {
		for ; pendingNewlines > 0; pendingNewlines-- {
			b.WriteByte('\n')
		}
	}

	for i := 0; i < len(input); {
		c := input[i]

		// Block comment: copy verbatim through its closing delimiter.
		if c == '/' && i+1 < len(input) && input[i+1] == '?' {
			end := strings.Index(input[i+2:], "?/")
			if end < 0 {
				b.WriteString(input[i:])
				return b.String()
			}
			stop := i + 2 + end + 2
			b.WriteString(input[i:stop])
			i = stop
			continue
		}

		// Line comment: copy through end of line (newline handled next loop).
		if c == '?' && !(i+1 < len(input) && input[i+1] == '?') {
			for i < len(input) && input[i] != '\n' {
				b.WriteByte(input[i])
				i++
			}
			continue
		}
		if c == '?' && i+1 < len(input) && input[i+1] == '?' {
			b.WriteString("??")
			i += 2
			continue
		}

		// Ordinary quoted string (also covers f-strings; the f prefix is just
		// the preceding byte and is copied normally).
		if c == '"' || c == '\'' {
			quote := c
			b.WriteByte(c)
			i++
			for i < len(input) {
				ch := input[i]
				b.WriteByte(ch)
				i++
				if ch == '\\' && i < len(input) {
					b.WriteByte(input[i])
					i++
					continue
				}
				if ch == quote {
					break
				}
			}
			continue
		}

		if c == '`' {
			endRel := strings.IndexByte(input[i+1:], '`')
			if endRel < 0 {
				// Unterminated: leave it for the tokenizer to handle per line.
				b.WriteByte(c)
				i++
				continue
			}
			content := input[i+1 : i+1+endRel]
			encoded, removed := encodeRawStringContent(content)
			b.WriteByte('`')
			b.WriteString(encoded)
			b.WriteByte('`')
			pendingNewlines += removed
			i = i + 1 + endRel + 1
			continue
		}

		if c == '\n' {
			b.WriteByte('\n')
			flushPending()
			i++
			continue
		}
		b.WriteByte(c)
		i++
	}
	flushPending()
	return b.String()
}
