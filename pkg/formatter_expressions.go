package ahoy

import "strings"

// joinWrappedExpressions reverses expandWideBinary on input that is already
// wrapped: a line ending in `+`/`-`/`and`/`or` continues on the next line.
// Without this a second format pass would treat the continuation as a new
// statement and indent it at the wrong level.
func joinWrappedExpressions(lines []*fLine) []*fLine {
	out := make([]*fLine, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if line.blank || line.closer || line.keepIndent {
			out = append(out, line)
			continue
		}
		joined := line.text
		j := i
		for endsWithContinuationOperator(joined) && j+1 < len(lines) {
			next := lines[j+1]
			if next.blank || next.closer {
				break
			}
			nextCode, nextComment := splitComment(next.text)
			joined += " " + strings.TrimSpace(nextCode)
			if nextComment != "" {
				joined += " " + nextComment
			}
			j++
		}
		if j == i {
			out = append(out, line)
			continue
		}
		out = append(out, &fLine{
			text:         joined,
			sourceIndent: line.sourceIndent,
			selfClosing:  lines[j].selfClosing,
		})
		i = j
	}
	return out
}

// endsWithContinuationOperator reports whether a line's last token is a
// binary operator that makes the next physical line a continuation.
func endsWithContinuationOperator(text string) bool {
	code, _ := splitComment(text)
	code = strings.TrimSpace(code)
	if code == "" {
		return false
	}
	last := code[len(code)-1]
	if last == '+' || last == '-' {
		// `++`/`--` and `+=`/`-=` are not continuations.
		if len(code) >= 2 && code[len(code)-2] == last {
			return false
		}
		return true
	}
	return keywordAt(code, len(code)-3, "and") || keywordAt(code, len(code)-2, "or")
}

// expandWideReturns packs a long `return a, b, c` across lines at its
// top-level commas. The parser accepts newlines after a comma in a return
// list, so this is presentation only.
func expandWideReturns(lines []*fLine, options FormatOptions) []*fLine {
	out := make([]*fLine, 0, len(lines))
	for _, line := range lines {
		if line.blank || line.closer || line.keepIndent {
			out = append(out, line)
			continue
		}
		code, comment := splitComment(line.text)
		trimmed := strings.TrimSpace(code)
		if !strings.HasPrefix(trimmed, "return ") ||
			renderedWidth(code, line.indent, options) <= options.MaxWidth {
			out = append(out, line)
			continue
		}
		values := splitTopLevel(strings.TrimSpace(trimmed[len("return "):]), ',')
		if len(values) < 2 {
			out = append(out, line)
			continue
		}
		base := line.indent
		lineIndent := base
		current := "return " + strings.TrimSpace(values[0])
		for i := 1; i < len(values); i++ {
			candidate := current + ", " + strings.TrimSpace(values[i])
			if renderedWidth(candidate, lineIndent, options) <= options.MaxWidth {
				current = candidate
				continue
			}
			current += ","
			out = append(out, &fLine{text: current, indent: lineIndent, keepIndent: true, fixedIndent: lineIndent})
			lineIndent = base + 1
			current = strings.TrimSpace(values[i])
		}
		last := &fLine{text: current, indent: lineIndent, keepIndent: true, fixedIndent: lineIndent, selfClosing: line.selfClosing}
		if comment != "" {
			last.text += " " + comment
		}
		out = append(out, last)
	}
	return out
}

// splitWideInlineBodies moves a long `if cond then body` body onto its own
// line. The condition wrapper has already broken the condition; this handles
// the remaining `then <body>` tail.
func splitWideInlineBodies(lines []*fLine, options FormatOptions) []*fLine {
	out := make([]*fLine, 0, len(lines))
	for _, line := range lines {
		if line.blank || line.closer {
			out = append(out, line)
			continue
		}
		code, comment := splitComment(line.text)
		if renderedWidth(code, line.indent, options) <= options.MaxWidth {
			out = append(out, line)
			continue
		}
		term := -1
		termWord := ""
		for _, word := range []string{"then", "do"} {
			if idx := findTopLevelKeyword(code, word); idx >= 0 && (term < 0 || idx < term) {
				term = idx
				termWord = word
			}
		}
		if term < 0 {
			out = append(out, line)
			continue
		}
		header := strings.TrimSpace(code[:term+len(termWord)])
		body := strings.TrimSpace(code[term+len(termWord):])
		if body == "" {
			out = append(out, line)
			continue
		}
		out = append(out, &fLine{text: header, indent: line.indent, keepIndent: true, fixedIndent: line.indent})
		bodyLine := &fLine{text: body, indent: line.indent + 1, keepIndent: true, fixedIndent: line.indent + 1}
		if comment != "" {
			bodyLine.text += " " + comment
		}
		out = append(out, bodyLine)
		if line.selfClosing {
			out = append(out, &fLine{text: "$", indent: line.indent, closer: true})
		}
	}
	return out
}

// expandWideBinary splits an over-long arithmetic expression at `+`/`-`,
// leaving the operator at the end of the line. The parser treats a newline
// after a binary operator as whitespace, so the expression continues.
func expandWideBinary(lines []*fLine, options FormatOptions) []*fLine {
	out := make([]*fLine, 0, len(lines))
	for _, line := range lines {
		if line.blank || line.closer {
			out = append(out, line)
			continue
		}
		code, comment := splitComment(line.text)
		if renderedWidth(code, line.indent, options) <= options.MaxWidth {
			out = append(out, line)
			continue
		}
		remaining := code
		indent := line.indent
		split := false
		for {
			avail := options.MaxWidth - indent*len(options.Indent)
			pos, opLen := lastBinaryOperator(remaining, avail)
			if pos < 0 {
				break
			}
			left := strings.TrimSpace(remaining[:pos+opLen])
			right := strings.TrimSpace(remaining[pos+opLen:])
			if left == "" || right == "" {
				break
			}
			out = append(out, &fLine{text: left, indent: indent, keepIndent: true, fixedIndent: indent})
			indent++
			remaining = right
			split = true
			if renderedWidth(remaining, indent, options) <= options.MaxWidth {
				break
			}
		}
		if !split {
			out = append(out, line)
			continue
		}
		last := &fLine{text: remaining, indent: indent, keepIndent: true, fixedIndent: indent, selfClosing: line.selfClosing}
		if comment != "" {
			last.text += " " + comment
		}
		out = append(out, last)
	}
	return out
}

// lastBinaryOperator returns the last splittable binary operator before
// limit: `+`, `-`, `<=`, `>=`, `and` or `or`. Unary signs, `++`/`--`,
// `+=`/`-=`, `->` and `=>` are skipped.
func lastBinaryOperator(text string, limit int) (int, int) {
	inString := byte(0)
	best, bestLen := -1, 0
	for i := 0; i < len(text); i++ {
		ch := text[i]
		if inString != 0 {
			if ch == '\\' && i+1 < len(text) {
				i++
				continue
			}
			if ch == inString {
				inString = 0
			}
			continue
		}
		if ch == '"' || ch == '`' || ch == '\'' {
			inString = ch
			continue
		}
		if keywordAt(text, i, "and") || keywordAt(text, i, "or") {
			word := "and"
			if text[i] == 'o' {
				word = "or"
			}
			if i < limit {
				best, bestLen = i, len(word)
			}
			i += len(word) - 1
			continue
		}
		opLen := 0
		if ch == '+' || ch == '-' {
			if i > 0 && text[i-1] == ch {
				i++
				continue
			}
			if i+1 < len(text) && (text[i+1] == '=' || text[i+1] == '>') {
				continue
			}
			prev := i - 1
			for prev >= 0 && text[prev] == ' ' {
				prev--
			}
			if prev < 0 || strings.ContainsRune("(,[{=:+-*/%<>!&|", rune(text[prev])) {
				continue
			}
			opLen = 1
		} else if ch == '<' && i+1 < len(text) && text[i+1] == '=' {
			opLen = 2
		} else if ch == '>' && i+1 < len(text) && text[i+1] == '=' {
			opLen = 2
		}
		if opLen == 0 {
			continue
		}
		if i < limit {
			best, bestLen = i, opLen
		}
	}
	return best, bestLen
}

// expandWideIsLists wraps an `is`/`is not` value list that appears outside a
// conditional header (assignments, returns, and clauses of a split
// condition). The parser accepts newlines after an is-list comma.
func expandWideIsLists(lines []*fLine, options FormatOptions) []*fLine {
	out := make([]*fLine, 0, len(lines))
	for _, line := range lines {
		if line.blank || line.closer {
			out = append(out, line)
			continue
		}
		code, comment := splitComment(line.text)
		trimmed := strings.TrimSpace(code)
		if renderedWidth(code, line.indent, options) <= options.MaxWidth ||
			strings.HasPrefix(trimmed, "@") || isContractSignature(trimmed) {
			out = append(out, line)
			continue
		}
		body := trimmed
		suffix := ""
		if idx := findTopLevelKeyword(body, "then"); idx >= 0 {
			suffix = strings.TrimSpace(body[idx:])
			body = strings.TrimSpace(body[:idx])
		}
		head, items, ok := splitIsList(body)
		if !ok {
			out = append(out, line)
			continue
		}
		wrapped := packIsList("", head, items, suffix, line.indent, options)
		last := wrapped[len(wrapped)-1]
		last.selfClosing = line.selfClosing
		if comment != "" {
			last.text += " " + comment
		}
		out = append(out, wrapped...)
	}
	return out
}
