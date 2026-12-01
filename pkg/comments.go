package ahoy

import "strings"

// Ahoy has two comment forms:
//
//   - `?` starts a single-line comment (to the end of the line).
//   - `/? ... ?/` is a block comment. It may span lines and may appear in the
//     middle of a line, e.g. `print(x) /? explain ?/ print(y)`.
//
// The two scanners in this file share one rule set: delimiters inside string
// literals (including raw backtick strings) and inside single-line `?`
// comments are not recognised. Block comments do not nest.
const (
	blockCommentOpen  = "/?"
	blockCommentClose = "?/"
	// commentPadding stands in for one byte of block comment. It is whitespace
	// to the tokenizer but is not counted by its indentation scan.
	commentPadding = "\v"
)

// stripBlockComments replaces every block comment in input with vertical-tab
// placeholders, preserving newlines and column positions. The tokenizer treats
// the placeholder as whitespace but does not count it as indentation, so a
// comment at the start of an indented line cannot disturb the indent stack.
// An unterminated comment is reported with the line on which it opened.
func stripBlockComments(input string) (string, []ParseError) {
	var b strings.Builder
	b.Grow(len(input))
	var errs []ParseError

	inBlock := false
	blockStartLine := 1
	inString := byte(0)
	lineNum := 1
	atIndent := true

	for i := 0; i < len(input); {
		ch := input[i]

		if ch == '\n' {
			b.WriteByte('\n')
			lineNum++
			inString = 0
			atIndent = true
			i++
			continue
		}

		if inBlock {
			// Keep a continuation line's source indentation: the tokenizer
			// uses it for its indent stack. The comment text itself becomes
			// placeholders as usual.
			if atIndent && (ch == ' ' || ch == '\t') {
				b.WriteByte(ch)
				i++
				continue
			}
			atIndent = false
			if ch == blockCommentClose[0] && i+1 < len(input) && input[i+1] == blockCommentClose[1] {
				inBlock = false
				b.WriteString(commentPadding + commentPadding) // keep columns stable
				i += 2
				continue
			}
			b.WriteString(commentPadding)
			i++
			continue
		}

		if inString != 0 {
			b.WriteByte(ch)
			if ch == '\\' && i+1 < len(input) {
				b.WriteByte(input[i+1])
				i += 2
				continue
			}
			if ch == inString {
				inString = 0
			}
			i++
			continue
		}

		// `??` is the ternary operator, not a comment. Keep both bytes so a
		// block comment can follow it on the same line.
		if ch == '?' && i+1 < len(input) && input[i+1] == '?' {
			b.WriteString("??")
			i += 2
			continue
		}

		// A single-line comment swallows the rest of the line, including any
		// block-comment delimiters written inside it.
		if ch == '?' {
			for i < len(input) && input[i] != '\n' {
				b.WriteByte(input[i])
				i++
			}
			continue
		}

		if ch == blockCommentOpen[0] && i+1 < len(input) && input[i+1] == blockCommentOpen[1] {
			inBlock = true
			blockStartLine = lineNum
			atIndent = false
			b.WriteString(commentPadding + commentPadding)
			i += 2
			continue
		}

		if ch == '"' || ch == '\'' || ch == '`' {
			inString = ch
			b.WriteByte(ch)
			i++
			continue
		}

		b.WriteByte(ch)
		i++
	}

	if inBlock {
		errs = append(errs, ParseError{
			Message: "Unterminated block comment (/?)",
			Line:    blockStartLine,
			Column:  1,
		})
	}
	return b.String(), errs
}

// blockCommentLineState reports whether the line opens, closes, or continues a
// block comment, and returns the state at the end of the line. It is used by
// the formatter so comment text is never reformatted or mistaken for code.
func blockCommentLineState(line string, inBlock bool) (touches bool, inBlockAfter bool) {
	i := 0
	inString := byte(0)
	for i < len(line) {
		ch := line[i]
		if inBlock {
			touches = true
			if ch == blockCommentClose[0] && i+1 < len(line) && line[i+1] == blockCommentClose[1] {
				inBlock = false
				i += 2
				continue
			}
			i++
			continue
		}
		if inString != 0 {
			if ch == '\\' && i+1 < len(line) {
				i += 2
				continue
			}
			if ch == inString {
				inString = 0
			}
			i++
			continue
		}
		if ch == '?' && i+1 < len(line) && line[i+1] == '?' {
			i += 2 // ternary operator
			continue
		}
		if ch == '?' {
			break // single-line comment
		}
		if ch == blockCommentOpen[0] && i+1 < len(line) && line[i+1] == blockCommentOpen[1] {
			inBlock = true
			touches = true
			i += 2
			continue
		}
		if ch == '"' || ch == '\'' || ch == '`' {
			inString = ch
		}
		i++
	}
	return touches, inBlock
}
