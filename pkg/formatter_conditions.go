package ahoy

import "strings"

// joinWrappedConditions reverses expandWideConditions on input that is
// already wrapped. Without it a second format pass would see the first
// physical line (no `then`) as an ordinary statement and indent the body
// under the last continuation line.
func joinWrappedConditions(lines []*fLine) []*fLine {
	out := make([]*fLine, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if line.blank || line.closer || line.keepIndent {
			out = append(out, line)
			continue
		}
		code, comment := splitComment(line.text)
		trimmed := strings.TrimSpace(code)
		terminator := conditionTerminatorFor(trimmed)
		if comment != "" || terminator == "" || findTopLevelKeyword(trimmed, terminator) >= 0 {
			out = append(out, line)
			continue
		}
		joined := trimmed
		j := i + 1
		found := false
		for ; j < len(lines); j++ {
			next := lines[j]
			if next.blank || next.closer {
				break
			}
			nextCode, nextComment := splitComment(next.text)
			joined += " " + strings.TrimSpace(nextCode)
			if nextComment != "" {
				joined += " " + nextComment
			}
			if findTopLevelKeyword(strings.TrimSpace(nextCode), terminator) >= 0 {
				found = true
				break
			}
		}
		if !found {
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

// conditionTerminatorFor returns the word that ends a conditional header, or
// "" when the line does not start one.
func conditionTerminatorFor(text string) string {
	trimmed := strings.TrimSpace(text)
	switch {
	case strings.HasPrefix(trimmed, "when "), strings.HasPrefix(trimmed, "when("),
		strings.HasPrefix(trimmed, "elif "), strings.HasPrefix(trimmed, "elif("),
		strings.HasPrefix(trimmed, "#when "), strings.HasPrefix(trimmed, "#when("),
		strings.HasPrefix(trimmed, "#elif "), strings.HasPrefix(trimmed, "#elif("):
		return "then"
	case strings.HasPrefix(trimmed, "while "), strings.HasPrefix(trimmed, "until "),
		strings.HasPrefix(trimmed, "loop "):
		return "do"
	case strings.HasPrefix(trimmed, "guard "):
		return "else"
	}
	return ""
}

// expandWideConditions wraps a condition that does not fit in the configured
// width. Conditions are broken at top-level `and`/`or` operators, and an
// `is`/`is not` value list is packed across lines at its commas. Newlines are
// whitespace to the parser, so the result is the same token stream.
//
// The canonical shape puts the operator at the start of each continuation:
//
//	if child.parent is id
//	  and child.visible
//	  and child.kind is not NodeKind.dead then
//
// `then`/`do`/`else` stays on the last condition line. Keeping it there means
// collapseBlocks never mistakes a bare `then` line for the whole header.
func expandWideConditions(lines []*fLine, options FormatOptions) []*fLine {
	out := make([]*fLine, 0, len(lines))
	for _, line := range lines {
		if line.blank || line.closer {
			out = append(out, line)
			continue
		}
		code, comment := splitComment(line.text)
		prefix, cond, suffix, ok := splitConditionHeader(code)
		if !ok || cond == "" {
			out = append(out, line)
			continue
		}
		if renderedWidth(code, line.indent, options) <= options.MaxWidth {
			out = append(out, line)
			continue
		}
		wrapped := wrapCondition(prefix, cond, suffix, line.indent, options)
		if len(wrapped) < 2 {
			out = append(out, line)
			continue
		}
		last := wrapped[len(wrapped)-1]
		last.selfClosing = line.selfClosing
		if comment != "" {
			last.text += " " + comment
		}
		out = append(out, wrapped...)
	}
	return out
}

// splitConditionHeader separates `when cond then body` into the keyword prefix,
// the condition, and the terminator (including any inline body). It returns
// false for lines that are not conditional headers.
func splitConditionHeader(text string) (prefix, cond, suffix string, ok bool) {
	trimmed := strings.TrimSpace(text)
	var keyword, terminator string
	switch {
	case strings.HasPrefix(trimmed, "when "), strings.HasPrefix(trimmed, "when("):
		keyword, terminator = "when", "then"
	case strings.HasPrefix(trimmed, "elif "), strings.HasPrefix(trimmed, "elif("):
		keyword, terminator = "elif", "then"
	case strings.HasPrefix(trimmed, "while "):
		keyword, terminator = "while", "do"
	case strings.HasPrefix(trimmed, "until "):
		keyword, terminator = "until", "do"
	case strings.HasPrefix(trimmed, "guard "):
		keyword, terminator = "guard", "else"
	case strings.HasPrefix(trimmed, "#when "), strings.HasPrefix(trimmed, "#when("):
		keyword, terminator = "#when", "then"
	case strings.HasPrefix(trimmed, "#elif "), strings.HasPrefix(trimmed, "#elif("):
		keyword, terminator = "#elif", "then"
	case strings.HasPrefix(trimmed, "loop "):
		// `loop while cond do`; a counted loop (`loop i:0 to 9 do`) has no
		// and/or/is and is left alone by wrapCondition.
		keyword, terminator = "loop", "do"
	default:
		return "", "", "", false
	}
	rest := strings.TrimSpace(trimmed[len(keyword):])
	term := findTopLevelKeyword(rest, terminator)
	if term < 0 {
		return "", "", "", false
	}
	cond = strings.TrimSpace(rest[:term])
	suffix = strings.TrimSpace(rest[term:])
	if cond == "" || suffix == "" {
		return "", "", "", false
	}
	return keyword + " ", cond, suffix, true
}

// findTopLevelKeyword returns the byte index of word at bracket depth zero
// (outside strings), or -1.
func findTopLevelKeyword(text, word string) int {
	inString := byte(0)
	depth := 0
	for i := 0; i+len(word) <= len(text); i++ {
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
		switch ch {
		case '"', '`', '\'':
			inString = ch
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		}
		if depth == 0 && keywordAt(text, i, word) {
			return i
		}
	}
	return -1
}

// condOp is one `and`/`or` between condition clauses. depth is the bracket
// nesting at the operator, so an operator inside `not (...)` indents one
// level further than the top-level chain.
type condOp struct {
	text  string
	depth int
}

// splitBoolClauses splits a condition at `and`/`or` words, including inside
// parenthesized groups. The packer only breaks at an inner operator when the
// group does not fit, so `(a or b)` stays on one line when it can.
func splitBoolClauses(cond string) (clauses []string, ops []condOp) {
	start := 0
	inString := byte(0)
	depth := 0
	for i := 0; i < len(cond); i++ {
		ch := cond[i]
		if inString != 0 {
			if ch == '\\' && i+1 < len(cond) {
				i++
				continue
			}
			if ch == inString {
				inString = 0
			}
			continue
		}
		switch ch {
		case '"', '`', '\'':
			inString = ch
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		}
		op := ""
		if keywordAt(cond, i, "and") {
			op = "and"
		} else if keywordAt(cond, i, "or") {
			op = "or"
		}
		if op == "" {
			continue
		}
		clauses = append(clauses, strings.TrimSpace(cond[start:i]))
		ops = append(ops, condOp{text: op, depth: depth})
		i += len(op) - 1
		start = i + 1
	}
	clauses = append(clauses, strings.TrimSpace(cond[start:]))
	return clauses, ops
}

// splitIsList recognizes `x is A, B, C` and `x is not A, B` and returns the
// head (`x is ` / `x is not `) plus the value list. It reports false when the
// clause has no top-level `is` or fewer than two values.
func splitIsList(clause string) (head string, items []string, ok bool) {
	idx := findTopLevelKeyword(clause, "is")
	if idx < 0 {
		return "", nil, false
	}
	head = strings.TrimRight(clause[:idx], " \t") + " is"
	rest := strings.TrimSpace(clause[idx+len("is"):])
	if strings.HasPrefix(rest, "not ") {
		head += " not"
		rest = strings.TrimSpace(rest[len("not"):])
	}
	if rest == "" {
		return "", nil, false
	}
	parts := splitTopLevel(rest, ',')
	if len(parts) < 2 {
		return "", nil, false
	}
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
		if parts[i] == "" {
			return "", nil, false
		}
	}
	return head + " ", parts, true
}

// wrapCondition builds the wrapped lines for one conditional header.
func wrapCondition(prefix, cond, suffix string, indent int, options FormatOptions) []*fLine {
	clauses, ops := splitBoolClauses(cond)
	if len(clauses) == 1 {
		if head, items, ok := splitIsList(clauses[0]); ok {
			return packIsList(prefix, head, items, suffix, indent, options)
		}
		return nil
	}
	// A clause can itself be a long `is` list; pack it when it does not fit
	// on its own continuation line.
	base := indent
	lineIndent := base
	var out []*fLine
	appendLine := func(text string, at int) {
		out = append(out, &fLine{text: text, indent: at, keepIndent: true, fixedIndent: at})
	}
	current := prefix + clauses[0]
	for i := 1; i < len(clauses); i++ {
		op := ops[i-1]
		piece := op.text + " " + clauses[i]
		candidate := current + " " + piece
		reserve := 0
		if i == len(clauses)-1 {
			reserve = 1 + len([]rune(suffix)) // space + then/do/else...
		}
		if renderedWidth(candidate, lineIndent, options)+reserve <= options.MaxWidth {
			current = candidate
			continue
		}
		appendLine(current, lineIndent)
		// Keep every continuation one level in. Indenting a parenthesized
		// group deeper than the body makes the parser warn that the body is
		// shallower than the header; a fixed continuation level is calmer.
		lineIndent = base + 1
		current = piece
	}
	current += " " + suffix
	appendLine(current, lineIndent)
	return out
}

// packIsList packs `prefix + head + item, item, ...` across lines, breaking
// after commas. The first line keeps the header indent; continuations sit one
// level in.
func packIsList(prefix, head string, items []string, suffix string, indent int, options FormatOptions) []*fLine {
	base := indent
	lineIndent := base
	var out []*fLine
	// A colon-terminated list (`on A, B:`) keeps the colon tight; a keyword
	// suffix (`then`, `do`, `else`) gets a separating space.
	sep := 1
	if suffix == "" || strings.HasPrefix(suffix, ":") {
		sep = 0
	}
	current := prefix + head + items[0]
	for i := 1; i < len(items); i++ {
		candidate := current + ", " + items[i]
		// A flushed line gains a trailing comma; the last line gains the
		// suffix instead. Reserve whichever applies so both stay in width.
		reserve := 1
		if i == len(items)-1 {
			reserve = sep + len([]rune(suffix))
		}
		if renderedWidth(candidate, lineIndent, options)+reserve <= options.MaxWidth {
			current = candidate
			continue
		}
		current += ","
		out = append(out, &fLine{text: current, indent: lineIndent, keepIndent: true, fixedIndent: lineIndent})
		lineIndent = base + 1
		current = items[i]
	}
	if sep == 0 {
		current += suffix
	} else {
		current += " " + suffix
	}
	out = append(out, &fLine{text: current, indent: lineIndent, keepIndent: true, fixedIndent: lineIndent})
	return out
}

// expandWideCaseLists wraps a long `on A, B, C:` switch arm at its commas.
// Switch labels are whitespace-insensitive, so the continuation is safe.
func expandWideCaseLists(lines []*fLine, options FormatOptions) []*fLine {
	out := make([]*fLine, 0, len(lines))
	for _, line := range lines {
		if line.blank || line.closer || line.keepIndent {
			out = append(out, line)
			continue
		}
		code, comment := splitComment(line.text)
		trimmed := strings.TrimSpace(code)
		if !strings.HasPrefix(trimmed, "on ") || !strings.HasSuffix(trimmed, ":") {
			out = append(out, line)
			continue
		}
		if renderedWidth(code, line.indent, options) <= options.MaxWidth {
			out = append(out, line)
			continue
		}
		list := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(trimmed, "on "), ":"))
		parts := splitTopLevel(list, ',')
		if len(parts) < 2 {
			out = append(out, line)
			continue
		}
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		wrapped := packIsList("on ", "", parts, ":", line.indent, options)
		if len(wrapped) > 0 {
			wrapped[len(wrapped)-1].selfClosing = line.selfClosing
			if comment != "" {
				wrapped[len(wrapped)-1].text += " " + comment
			}
		}
		out = append(out, wrapped...)
	}
	return out
}

// renderedWidth is the line's width including its indentation.
func renderedWidth(text string, indent int, options FormatOptions) int {
	return indent*len(options.Indent) + len([]rune(text))
}
