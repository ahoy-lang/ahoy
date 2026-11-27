package ahoy

import "strings"

// Ahoy source formatter.
//
// The formatter has one canonical style, with three width limits:
//
//   - Indentation is two spaces per level. The `$` that closes a block sits at
//     the indentation of the line that opened it.
//   - A block whose body is a single line of code is written on one line
//     ("if x > 0 then print(x) $") when the resulting line fits within
//     FormatOptions.MaxWidth (120 columns by default). If it does not fit, the
//     body moves onto its own indented line.
//   - A loop whose body is a single line of code is written on one line when
//     the result fits within FormatOptions.LoopMaxWidth (100 columns by
//     default). The smaller default keeps loops visually distinct from ifs.
//   - A switch arm (`on ...:` / `_:`) with a single line body joins onto one
//     line when the result fits within FormatOptions.SwitchMaxWidth (120
//     columns by default). Switch arms carry no `$`.
//   - Blank lines are collapsed to at most one, with none at the start or end of
//     the file. Comments are preserved verbatim.
//   - Spacing is normalised: runs of spaces become one, a comma is followed by
//     one space, `=` and the unambiguous binary operators are surrounded by one
//     space, and a declaration's `:` is followed by one space (`x: 1`) unless a
//     type follows (`x:int= 1`).
//
// Formatting is idempotent: formatting already-formatted source returns it
// unchanged. Nothing here may change what a program means.

const (
	// DefaultFormatIndent is the canonical indentation unit.
	DefaultFormatIndent = "  "
	// DefaultFormatMaxWidth is the default column limit for inlined if/else,
	// function and other short blocks.
	DefaultFormatMaxWidth = 120
	// DefaultFormatLoopMaxWidth is the default column limit for inlined loops.
	DefaultFormatLoopMaxWidth = 100
	// DefaultFormatSwitchMaxWidth is the default column limit for inlined
	// switch arm bodies.
	DefaultFormatSwitchMaxWidth = 120
)

// FormatOptions controls the few style choices the formatter exposes. The zero
// value is not special: Use DefaultFormatOptions or let FormatSourceWithOptions
// fill unset fields with their defaults.
type FormatOptions struct {
	// Indent is written once per nesting level. Empty means two spaces.
	Indent string
	// MaxWidth is the maximum line length for an inlined non-loop block
	// (if/else, function bodies, and other short constructs).
	MaxWidth int
	// LoopMaxWidth is the maximum line length for an inlined loop body.
	LoopMaxWidth int
	// SwitchMaxWidth is the maximum line length for an inlined switch arm body.
	SwitchMaxWidth int
}

// DefaultFormatOptions returns the canonical style: two-space indentation,
// 120-column if/switch lines, and 100-column loop lines.
func DefaultFormatOptions() FormatOptions {
	return FormatOptions{
		Indent:         DefaultFormatIndent,
		MaxWidth:       DefaultFormatMaxWidth,
		LoopMaxWidth:   DefaultFormatLoopMaxWidth,
		SwitchMaxWidth: DefaultFormatSwitchMaxWidth,
	}
}

// withDefaults fills unset or invalid fields with their canonical default.
func (o FormatOptions) withDefaults() FormatOptions {
	if o.Indent == "" {
		o.Indent = DefaultFormatIndent
	}
	if o.MaxWidth <= 0 {
		o.MaxWidth = DefaultFormatMaxWidth
	}
	if o.LoopMaxWidth <= 0 {
		o.LoopMaxWidth = DefaultFormatLoopMaxWidth
	}
	if o.SwitchMaxWidth <= 0 {
		// An explicit general width also applies to switch arms; the canonical
		// default is 120 either way.
		o.SwitchMaxWidth = o.MaxWidth
	}
	return o
}

// FormatSource reformats source with the canonical default options.
func FormatSource(source string) string {
	return FormatSourceWithOptions(source, DefaultFormatOptions())
}

// FormatSourceWithOptions reformats source with the supplied options.
func FormatSourceWithOptions(source string, options FormatOptions) string {
	options = options.withDefaults()
	lines := normaliseLines(source, options.Indent)
	assignIndent(lines)
	lines = groupSignatureLines(lines)
	lines = groupStructFieldLines(lines, options)
	lines = groupLocalDeclarationLines(lines, options)
	lines = collapseSwitchArms(lines, options)
	lines = collapseBlocks(lines, options)
	return renderLines(lines, options.Indent)
}

// fLine is one logical line of the formatted output.
type fLine struct {
	// text is the content without indentation and without a trailing `$`.
	text string
	// indent is the nesting level.
	indent int
	blank  bool
	// closer marks the `$` that ends a block.
	closer bool
	// selfClosing marks a line that carried its own `$`, i.e. a block already
	// written on one line.
	selfClosing bool
	// sourceIndent is the input's indentation level. It is only used to end
	// indentation-scoped constructs that have no `$`, such as a nested struct
	// type (`type Assassin:`).
	sourceIndent int
}

// normaliseLines splits source into lines, expands tabs, strips trailing
// whitespace, normalises spacing and moves a trailing `$` into a marker.
func normaliseLines(source, indent string) []*fLine {
	raw := strings.Split(strings.ReplaceAll(source, "\r\n", "\n"), "\n")
	out := make([]*fLine, 0, len(raw))
	for _, line := range raw {
		line = strings.ReplaceAll(line, "\t", indent)
		line = strings.TrimRight(line, " ")
		if strings.TrimSpace(line) == "" {
			out = append(out, &fLine{blank: true})
			continue
		}

		sourceIndent := 0
		if len(indent) > 0 {
			leading := len(line) - len(strings.TrimLeft(line, " "))
			sourceIndent = leading / len(indent)
		}

		text := strings.TrimSpace(line)
		selfClosing := false
		if text == "$" {
			out = append(out, &fLine{text: "$", closer: true, sourceIndent: sourceIndent})
			continue
		}
		if strings.HasSuffix(text, "$") {
			text = strings.TrimSpace(strings.TrimSuffix(text, "$"))
			selfClosing = true
		}
		text = normaliseSpacing(text)
		if text == "" {
			out = append(out, &fLine{blank: true})
			continue
		}
		out = append(out, &fLine{text: text, selfClosing: selfClosing, sourceIndent: sourceIndent})
	}
	return out
}

// normaliseSpacing rewrites the spacing of one line. String literals and
// comments are copied through untouched.
func normaliseSpacing(line string) string {
	if strings.HasPrefix(line, "?") {
		return line // a comment line is left exactly as written
	}

	code, comment := splitComment(line)
	runes := []rune(code)

	// A loop counter is written without a space after its colon: loop i:0 to 9.
	counterColon := strings.HasPrefix(strings.TrimSpace(code), "loop ")
	// struct:soa / struct:json / enum:int keep the mode colon tight.
	tightModeColon := strings.HasPrefix(strings.TrimSpace(code), "struct:") ||
		strings.HasPrefix(strings.TrimSpace(code), "enum:")
	// Pointer receiver headers keep `Type*` tight: @ (self Type*) name ...
	receiverHeader := strings.HasPrefix(strings.TrimSpace(code), "@ (")
	// An inline struct/enum declaration formats its members exactly like the
	// same fields on separate lines: `struct P: x: int, y: int`.
	trimmedCode := strings.TrimSpace(code)
	inlineDeclaration := (strings.HasPrefix(trimmedCode, "struct ") ||
		strings.HasPrefix(trimmedCode, "struct:") ||
		strings.HasPrefix(trimmedCode, "enum ") ||
		strings.HasPrefix(trimmedCode, "enum:")) && declarationHasInlineBody(trimmedCode)
	// Grouped struct fields read better with a space after the declaration
	// colon: `(a, b): string`. Without this they would match the ordinary
	// `x:int` type-annotation rule at end of line.
	groupedFieldDeclaration := strings.HasPrefix(trimmedCode, "(") && strings.Contains(trimmedCode, "):")

	var b strings.Builder
	b.Grow(len(line) + 8)
	pendingSpace := false
	// inTypeAnnotation is set while a `name:type` declaration is being written,
	// so the `=` that follows it keeps the canonical tight spelling
	// (name:type= value) instead of becoming `name:type = value`.
	inTypeAnnotation := false

	ensureSpace := func() {
		if b.Len() > 0 {
			s := b.String()
			if s[len(s)-1] != ' ' {
				b.WriteString(" ")
			}
		}
	}

	for i := 0; i < len(runes); i++ {
		ch := runes[i]

		// Copy string literals verbatim.
		if ch == '"' || ch == '`' || ch == '\'' {
			if pendingSpace {
				ensureSpace()
				pendingSpace = false
			}
			i = copyStringLiteral(&b, runes, i)
			continue
		}

		if ch == ' ' {
			pendingSpace = true
			continue
		}

		switch ch {
		case ',':
			trimTrailingSpace(&b)
			b.WriteString(", ")
			pendingSpace = false
			continue

		case ':':
			// `::` is the declaration marker: no spaces either side.
			if i+1 < len(runes) && runes[i+1] == ':' {
				trimTrailingSpace(&b)
				b.WriteString("::")
				i++
				pendingSpace = false
				continue
			}
			// `:=` is the walrus operator, spaced like an assignment.
			if i+1 < len(runes) && runes[i+1] == '=' {
				trimTrailingSpace(&b)
				b.WriteString(" := ")
				i++
				pendingSpace = false
				continue
			}
			trimTrailingSpace(&b)
			b.WriteString(":")
			if tightModeColon {
				for i+1 < len(runes) && runes[i+1] == ' ' {
					i++
				}
				pendingSpace = false
				continue
			}
			inTypeAnnotation = !counterColon && !inlineDeclaration && !groupedFieldDeclaration && isTypeAnnotationStart(runes[i+1:])
			if !inTypeAnnotation && !counterColon {
				b.WriteString(" ")
			}
			pendingSpace = false
			continue

		case '=':
			if inTypeAnnotation {
				// name:type= value - no space before the equals.
				b.WriteString("= ")
				inTypeAnnotation = false
				pendingSpace = false
				continue
			}
			// Two-character forms keep their own spelling.
			if i+1 < len(runes) && (runes[i+1] == '=' || runes[i+1] == '>') {
				trimTrailingSpace(&b)
				b.WriteString("=")
				b.WriteRune(runes[i+1])
				b.WriteString(" ")
				i++
				pendingSpace = false
				continue
			}
			if i > 0 && strings.ContainsRune("!<>:+-*/", runes[i-1]) {
				b.WriteString("=")
				pendingSpace = false
				continue
			}
			trimTrailingSpace(&b)
			b.WriteString(" = ")
			pendingSpace = false
			continue
		}

		// A binary operator gets one space on each side when a left operand
		// precedes it; otherwise it is unary or part of a pointer type. A
		// compound assignment keeps its operator and equals together.
		if ch == '*' && receiverHeader {
			trimTrailingSpace(&b)
			b.WriteRune('*')
			pendingSpace = false
			continue
		}
		// `**` is exponentiation, one binary operator, not two `*` tokens.
		if ch == '*' && i+1 < len(runes) && runes[i+1] == '*' && isOperandEnd(lastNonSpaceRune(&b)) {
			ensureSpace()
			b.WriteString("**")
			if i+2 < len(runes) && runes[i+2] == '=' {
				b.WriteString("= ")
				i += 2
			} else {
				b.WriteString(" ")
				i++
			}
			pendingSpace = false
			continue
		}
		if isBinaryOperatorCandidate(ch) && isOperandEnd(lastNonSpaceRune(&b)) {
			ensureSpace()
			b.WriteRune(ch)
			if i+1 < len(runes) && runes[i+1] == '=' {
				b.WriteString("= ")
				i++
			} else {
				b.WriteString(" ")
			}
			pendingSpace = false
			continue
		}

		if pendingSpace {
			ensureSpace()
			pendingSpace = false
		}
		b.WriteRune(ch)
	}

	result := strings.TrimRight(b.String(), " ")
	if comment == "" {
		return result
	}
	if result == "" {
		return comment
	}
	return result + " " + comment
}

// isBinaryOperatorCandidate reports whether ch is an operator worth spacing.
// `<` and `>` are excluded: they also delimit dicts and generic types.
func isBinaryOperatorCandidate(ch rune) bool {
	switch ch {
	case '+', '-', '*', '/', '%':
		return true
	}
	return false
}

// isOperandEnd reports whether ch can end an operand, so an operator after it is
// binary rather than unary or part of a pointer type.
func isOperandEnd(ch rune) bool {
	if ch == ')' || ch == ']' || ch == '}' {
		return true
	}
	if ch >= '0' && ch <= '9' {
		return true
	}
	return isWordRune(ch)
}

func lastNonSpaceRune(b *strings.Builder) rune {
	s := b.String()
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] != ' ' {
			return rune(s[i])
		}
	}
	return 0
}

func trimTrailingSpace(b *strings.Builder) {
	s := strings.TrimRight(b.String(), " ")
	b.Reset()
	b.WriteString(s)
}

// isTypeAnnotationStart reports whether the text right after a declaration's
// colon begins a type annotation, in which case no space is inserted.
func isTypeAnnotationStart(rest []rune) bool {
	// Spaces between the type and its = / [ / < are allowed, which is what makes
	// `x:int = 5` and `x:int= 5` format to the same thing.
	followedByTypeMarker := func(from int) bool {
		j := from
		for j < len(rest) && rest[j] == ' ' {
			j++
		}
		if j >= len(rest) {
			return true // a bare type at end of line is still an annotation
		}
		switch rest[j] {
		case '=', '[', '<':
			return true
		}
		return false
	}

	for _, word := range []string{"int", "float", "string", "bool", "char", "array", "dict", "raw_string"} {
		wordRunes := []rune(word)
		if len(rest) < len(wordRunes) || string(rest[:len(wordRunes)]) != word {
			continue
		}
		return followedByTypeMarker(len(wordRunes))
	}

	// A capitalised identifier followed by = or [ or < is a struct type.
	if len(rest) > 0 && rest[0] >= 'A' && rest[0] <= 'Z' {
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case '=', '[', '<':
				return true
			case ' ':
				return followedByTypeMarker(i)
			}
		}
	}
	return false
}

// copyStringLiteral copies a string literal starting at runes[start] and returns
// the index of its closing quote.
func copyStringLiteral(b *strings.Builder, runes []rune, start int) int {
	quote := runes[start]
	b.WriteRune(quote)
	for i := start + 1; i < len(runes); i++ {
		b.WriteRune(runes[i])
		if runes[i] == '\\' && i+1 < len(runes) {
			b.WriteRune(runes[i+1])
			i++
			continue
		}
		if runes[i] == quote {
			return i
		}
	}
	return len(runes) - 1
}

// splitComment separates a line into its code and its trailing comment. A `?`
// starts a comment only outside a string literal.
func splitComment(line string) (code, comment string) {
	runes := []rune(line)
	inString := rune(0)
	for i := 0; i < len(runes); i++ {
		ch := runes[i]
		if inString != 0 {
			if ch == '\\' {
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
		case '?':
			return strings.TrimRight(string(runes[:i]), " "), strings.TrimSpace(string(runes[i:]))
		}
	}
	return line, ""
}

// frameKind distinguishes the three ways a construct affects indentation.
type frameKind int

const (
	// frameBlock is a construct closed by its own `$`.
	frameBlock frameKind = iota
	// frameIf is a block whose branches (anif/elseif/else) share its single `$`.
	frameIf
	// frameWhen is a when/else chain: like frameIf, its branches share the
	// same closer, but the `$` before `else` pops the when frame and the
	// else body gets its own frame.
	frameWhen
	// frameCase is a switch case: it indents its body but is closed by the next
	// case or by the switch's `$`, never by a `$` of its own.
	frameCase
	// frameStruct is a struct body. It is a normal `$` block, but tracking it
	// separately lets a nested `type Name:` scope end on dedent instead of
	// demanding a `$` the language does not use for nested types.
	frameStruct
	// frameNestedType is `type Name:` inside a struct. Its body is
	// indentation-scoped; no `$` closes it.
	frameNestedType
)

type fFrame struct {
	kind         frameKind
	sourceIndent int
}

// assignIndent gives every line a nesting level. A line that already carries its
// own `$` is complete and does not open a block.
func assignIndent(lines []*fLine) {
	var stack []fFrame
	// lastClosed remembers the block popped by the previous `$`. A branch
	// line immediately after it (allowing blank/comment lines) may continue
	// that same if/elif or when/else chain instead of belonging to an outer
	// construct. This matters for the per-branch `$` spelling used by Bell:
	//
	//   elif cond then
	//     body
	//   $
	//   elif other then
	//
	// and for when/else, where the `$` before `else` closes the when frame.
	var lastClosed fFrame
	hasLastClosed := false

	closeCases := func() {
		for len(stack) > 0 && stack[len(stack)-1].kind == frameCase {
			stack = stack[:len(stack)-1]
		}
	}
	hasStruct := func() bool {
		for _, frame := range stack {
			if frame.kind == frameStruct {
				return true
			}
		}
		return false
	}

	for _, line := range lines {
		if line.blank {
			continue
		}
		trimmed := strings.TrimSpace(line.text)

		// A full-line comment is never syntax. In particular, a comment
		// that shows example code can end in `:` or contain `$`; taking
		// those as block markers indented everything after the comment.
		if strings.HasPrefix(trimmed, "?") {
			line.indent = len(stack)
			continue
		}

		branch := isIfBranch(trimmed)
		if !line.closer && !branch {
			hasLastClosed = false
		}

		// Nested struct types end by dedent, not `$`.
		for len(stack) > 0 && stack[len(stack)-1].kind == frameNestedType &&
			line.sourceIndent <= stack[len(stack)-1].sourceIndent {
			stack = stack[:len(stack)-1]
		}

		if line.closer {
			closeCases()
			if len(stack) > 0 {
				lastClosed = stack[len(stack)-1]
				hasLastClosed = true
				stack = stack[:len(stack)-1]
			}
			line.indent = len(stack)
			continue
		}

		// A branch of an if-chain sits at the level of its `if` and reuses that
		// frame, so it neither indents nor pushes. A branch that carries its
		// own `$` (the canonical one-line `else stmt $`) does close the chain.
		if branch {
			closeCases()

			// `when COND then ... $ else ... $` is not an if-chain. The `$`
			// before `else` popped the when frame; a following else at the
			// same source level owns a new body frame at the when's level.
			if isElseBranch(trimmed) && hasLastClosed &&
				lastClosed.kind == frameWhen && lastClosed.sourceIndent == line.sourceIndent {
				line.indent = len(stack)
				hasLastClosed = false
				if line.selfClosing || !opensBlock(trimmed) {
					continue
				}
				stack = append(stack, fFrame{kind: frameBlock, sourceIndent: line.sourceIndent})
				continue
			}

			// An elif/else after a per-branch `$` continues the chain that
			// the closer popped. Re-open it when it is not shadowed by an
			// outer if at the same source level (unindented code).
			if hasLastClosed && lastClosed.kind == frameIf &&
				lastClosed.sourceIndent == line.sourceIndent &&
				!hasEnclosingIfAtSourceIndent(stack, lastClosed.sourceIndent) {
				stack = append(stack, lastClosed)
				hasLastClosed = false
			}

			// Fallback for a when whose `$` before else was not seen.
			if isElseBranch(trimmed) && (len(stack) == 0 || stack[len(stack)-1].kind != frameIf) {
				line.indent = len(stack)
				if line.selfClosing || !opensBlock(trimmed) {
					continue
				}
				stack = append(stack, fFrame{kind: frameBlock, sourceIndent: line.sourceIndent})
				continue
			}
			line.indent = len(stack) - 1
			if line.indent < 0 {
				line.indent = 0
			}
			if line.selfClosing && len(stack) > 0 && stack[len(stack)-1].kind == frameIf {
				lastClosed = stack[len(stack)-1]
				hasLastClosed = true
				stack = stack[:len(stack)-1]
			}
			continue
		}

		// A switch case indents its body without owning a `$`.
		if isCaseLabel(trimmed) {
			closeCases()
			line.indent = len(stack)
			if !line.selfClosing && !hasCaseBody(trimmed) {
				stack = append(stack, fFrame{kind: frameCase, sourceIndent: line.sourceIndent})
			}
			continue
		}

		line.indent = len(stack)
		if line.selfClosing {
			// A fully inline if/when branch can be followed by another
			// branch. Remember what it was so the branch handler can
			// re-open the chain.
			switch {
			case isIfHeader(trimmed):
				lastClosed = fFrame{kind: frameIf, sourceIndent: line.sourceIndent}
				hasLastClosed = true
			case isWhenHeader(trimmed):
				lastClosed = fFrame{kind: frameWhen, sourceIndent: line.sourceIndent}
				hasLastClosed = true
			}
			continue
		}
		if !opensBlock(trimmed) {
			continue
		}
		kind := frameBlock
		switch {
		case isIfHeader(trimmed):
			kind = frameIf
		case isWhenHeader(trimmed):
			kind = frameWhen
		case isStructHeaderText(trimmed):
			kind = frameStruct
		case isNestedTypeHeader(trimmed) && hasStruct():
			kind = frameNestedType
		}
		stack = append(stack, fFrame{kind: kind, sourceIndent: line.sourceIndent})
	}
}

// hasEnclosingIfAtSourceIndent reports whether any open if frame has the same
// source indentation. In unindented code an `elif` after a `$` could belong to
// either the inner or the outer if; preferring the outer frame preserves the
// existing nested-else behavior.
func hasEnclosingIfAtSourceIndent(stack []fFrame, sourceIndent int) bool {
	for i := 0; i < len(stack); i++ {
		if stack[i].kind == frameIf && stack[i].sourceIndent == sourceIndent {
			return true
		}
	}
	return false
}

// isStructHeaderText reports whether a line starts a struct body. One-line
// structs do not end with ':' and do not open a block.
func isStructHeaderText(trimmed string) bool {
	if !strings.HasSuffix(trimmed, ":") {
		return false
	}
	return strings.HasPrefix(trimmed, "struct ") ||
		strings.HasPrefix(trimmed, "struct:soa ") ||
		strings.HasPrefix(trimmed, "struct:json ")
}

func isNestedTypeHeader(trimmed string) bool {
	return strings.HasPrefix(trimmed, "type ") && strings.HasSuffix(trimmed, ":")
}

// isIfBranch reports whether a line continues an if-chain.
func isIfBranch(trimmed string) bool {
	if trimmed == "else" {
		return true
	}
	for _, prefix := range []string{"else ", "elif ", "elif(", "elseif ", "anif "} {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

// isElseBranch reports whether a line is an `else` arm. It is used to tell an
// if-chain's else from a `when` statement's else, which follows a `$` and owns
// its own block.
func isElseBranch(trimmed string) bool {
	return trimmed == "else" || strings.HasPrefix(trimmed, "else ")
}

// isIfHeader reports whether a line starts an if-chain.
func isIfHeader(trimmed string) bool {
	if strings.HasPrefix(trimmed, "guard ") || strings.HasPrefix(trimmed, "guard(") {
		return true
	}
	return strings.HasPrefix(trimmed, "if ") || strings.HasPrefix(trimmed, "if(")
}

// isCaseLabel reports whether a line is a `switch` case label.
// isWhenHeader reports whether a line opens a `when` block. A when/else
// chain uses the same single-closer shape as if/else, so it shares frameIf.
func isWhenHeader(trimmed string) bool {
	return strings.HasPrefix(trimmed, "when ") || strings.HasPrefix(trimmed, "when(")
}

func isCaseLabel(trimmed string) bool {
	if strings.HasPrefix(trimmed, "on ") || strings.HasPrefix(trimmed, "on(") {
		return true
	}
	return trimmed == "_:" || strings.HasPrefix(trimmed, "_: ")
}

// hasCaseBody reports whether a case label carries its body on the same line.
func hasCaseBody(trimmed string) bool {
	_, _, ok := splitCaseBody(trimmed)
	return ok
}

// splitCaseBody splits an inline switch arm (`on ...: stmt` or `_: stmt`)
// into its label (including the colon) and body. It reports false when the
// line is not a switch arm or already has its body on the next line. Colons
// inside strings and the `::` declaration marker are ignored.
func splitCaseBody(text string) (label, body string, ok bool) {
	trimmed := strings.TrimSpace(text)
	if !isCaseLabel(trimmed) {
		return "", "", false
	}

	code, comment := splitComment(trimmed)
	runes := []rune(code)
	inString := rune(0)
	for i := 0; i < len(runes); i++ {
		ch := runes[i]
		if inString != 0 {
			if ch == '\\' {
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
		case ':':
			if i+1 < len(runes) && runes[i+1] == ':' {
				i++ // the `::` marker is not the arm separator
				continue
			}
			body = strings.TrimSpace(string(runes[i+1:]))
			if comment != "" {
				if body == "" {
					body = comment
				} else {
					body += " " + comment
				}
			}
			if body == "" {
				return "", "", false
			}
			return strings.TrimSpace(string(runes[:i+1])), body, true
		}
	}
	return "", "", false
}

// opensBlock reports whether a line starts a block that a `$` must close. A line
// that carries an inline body (`if x then print|y|`) still opens one.
func opensBlock(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || trimmed == "$" || strings.HasPrefix(trimmed, "?") {
		return false
	}
	if strings.HasPrefix(trimmed, "@") {
		return endsWithSignatureColon(trimmed)
	}
	// Contract method default body: `note || string:` opens a block.
	if isContractMethodHeader(trimmed) {
		return true
	}
	for _, keyword := range []string{"struct ", "struct:", "enum ", "enum:", "type ", "when ", "contract ", "sum "} {
		if strings.HasPrefix(trimmed, keyword) {
			// `type Name = T` is an alias/contract-local type, not a block;
			// only nested declarations `type Name:` open one.
			if keyword == "type " && !strings.HasSuffix(strings.TrimSpace(trimmed), ":") {
				continue
			}
			// `enum Kind: A, B` and `struct P: x:int, y:int` are complete
			// inline declarations with no `$`; they must not indent what
			// follows them.
			if (keyword == "struct " || keyword == "struct:" || keyword == "enum " || keyword == "enum:") &&
				declarationHasInlineBody(trimmed) {
				continue
			}
			return true
		}
	}
	// A guard opens its `else` block the same way `if` does.
	// (`guard C else` carries no `then`/`do`, so the keyword check
	// below would miss it.)
	if strings.HasPrefix(trimmed, "guard ") || strings.HasPrefix(trimmed, "guard(") {
		return true
	}
	// `switch` may be preceded by an assignment: x:string= switch expr:
	if hasKeywordOutsideStrings(trimmed, "switch") {
		return true
	}
	if hasKeywordOutsideStrings(trimmed, "then") || hasKeywordOutsideStrings(trimmed, "do") {
		return true
	}
	return isIfBranch(trimmed)
}

// declarationHasInlineBody reports whether a struct/enum declaration carries
// its members on the declaration line (`enum Kind: A, B`, `struct P: x:int`).
// Such a declaration is complete without a `$`, so it does not open a block.
func declarationHasInlineBody(text string) bool {
	code, _ := splitComment(text)
	runes := []rune(code)
	lastColon := -1
	inString := rune(0)
	for i := 0; i < len(runes); i++ {
		ch := runes[i]
		if inString != 0 {
			if ch == '\\' {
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
		case ':':
			if i+1 < len(runes) && runes[i+1] == ':' {
				i++
				continue
			}
			lastColon = i
		}
	}
	if lastColon < 0 {
		return false
	}
	return strings.TrimSpace(string(runes[lastColon+1:])) != ""
}

// endsWithSignatureColon reports whether a function header ends with the colon
// that introduces its body.
func endsWithSignatureColon(text string) bool {
	idx := signatureColonIndex(text)
	return idx >= 0 && idx == len([]rune(strings.TrimRight(text, " ")))-1
}

// isContractMethodHeader reports whether a line is a contract method
// signature with a default body: `name |params| ret:`. It must not be a
// normal declaration (`x: fn|...| = ...`), which does not end in the colon.
func isContractMethodHeader(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" || strings.HasPrefix(t, "@") || !endsWithSignatureColon(t) {
		return false
	}
	if strings.Count(t, "|") < 2 {
		return false
	}
	// A variable declaration/assignment has `=` before the final colon.
	if i := strings.Index(t, "="); i >= 0 && i < signatureColonIndex(t) {
		return false
	}
	return true
}

// signatureColonIndex returns the index of the colon that ends a function
// header: the first colon after the parameter list's closing bar. Colons
// inside the parameter list, function-type `fn|...|` pipes, strings and the
// `::` declaration marker are skipped.
func signatureColonIndex(text string) int {
	runes := []rune(text)
	inString := rune(0)
	paren, bracket, brace := 0, 0, 0

	open := -1
	for i := 0; i < len(runes); i++ {
		ch := runes[i]
		if inString != 0 {
			if ch == '\\' {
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
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		case '{':
			brace++
		case '}':
			if brace > 0 {
				brace--
			}
		case '|':
			if paren == 0 && bracket == 0 && brace == 0 {
				open = i
				i = len(runes)
			}
		}
	}
	if open < 0 {
		return -1
	}

	fnDepth := 0
	close := -1
	inString = 0
	for i := open + 1; i < len(runes); i++ {
		ch := runes[i]
		if inString != 0 {
			if ch == '\\' {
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
		case '|':
			if previousWordIsFn(runes, i) {
				fnDepth++
			} else if fnDepth > 0 {
				fnDepth--
			} else {
				close = i
				i = len(runes)
			}
		}
	}
	if close < 0 {
		return -1
	}

	fnDepth = 0
	inString = 0
	for i := close + 1; i < len(runes); i++ {
		ch := runes[i]
		if inString != 0 {
			if ch == '\\' {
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
		case '|':
			if previousWordIsFn(runes, i) {
				fnDepth++
			} else if fnDepth > 0 {
				fnDepth--
			}
		case ':':
			if i+1 < len(runes) && runes[i+1] == ':' {
				i++ // the `::` marker is not a signature colon
				continue
			}
			if fnDepth == 0 {
				return i
			}
		}
	}
	return -1
}

func previousWordIsFn(runes []rune, pipe int) bool {
	j := pipe - 1
	for j >= 0 && runes[j] == ' ' {
		j--
	}
	end := j + 1
	for j >= 0 && isWordRune(runes[j]) {
		j--
	}
	return string(runes[j+1:end]) == "fn"
}

// hasKeywordOutsideStrings reports whether word appears in text as a whole word,
// outside any string literal or comment.
func hasKeywordOutsideStrings(text, word string) bool {
	return lastKeywordIndexOutsideStrings(text, word) >= 0
}

func lastKeywordIndexOutsideStrings(text, word string) int {
	code, _ := splitComment(text)
	runes := []rune(code)
	wordRunes := []rune(word)
	inString := rune(0)
	last := -1
	for i := 0; i+len(wordRunes) <= len(runes); i++ {
		ch := runes[i]
		if inString != 0 {
			if ch == '\\' {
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
			continue
		}
		if string(runes[i:i+len(wordRunes)]) != word {
			continue
		}
		before := i == 0 || !isWordRune(runes[i-1])
		after := i+len(wordRunes) >= len(runes) || !isWordRune(runes[i+len(wordRunes)])
		if before && after {
			last = i
		}
	}
	return last
}

func isWordRune(ch rune) bool {
	return ch == '_' || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')
}

// startsDeclaration reports whether a body line begins with a variable
// declaration (`name: ...`). Joining one onto an arm header is deliberately
// avoided: `on 5: x:int = ...` is parsed differently enough across the
// grammar's recovery paths that the expanded form is the safe canonical one.
// A struct literal such as `return Foo{x: 1}` does not start with a
// declaration, so those bodies can still be inlined.
func startsDeclaration(text string) bool {
	code, _ := splitComment(text)
	runes := []rune(strings.TrimSpace(code))
	if len(runes) == 0 || !isWordStartRune(runes[0]) {
		return false
	}
	i := 1
	for i < len(runes) && isWordRune(runes[i]) {
		i++
	}
	for i < len(runes) && runes[i] == ' ' {
		i++
	}
	return i < len(runes) && runes[i] == ':'
}

func isWordStartRune(ch rune) bool {
	return ch == '_' || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
}

// collapseSwitchArms joins a switch arm header (`on ...:` or `_:`) with
// its single simple body line when the joined line fits within the switch
// width. Arms carry no `$` closer, so collapseBlocks cannot see them; this
// pass runs first. A body that opens a block, holds a comment, holds a
// declaration colon, or is followed by a second body line stays expanded.
// Joining is pure concatenation, so an already joined arm never matches
// again: the pass is idempotent.
func collapseSwitchArms(lines []*fLine, options FormatOptions) []*fLine {
	isArmHeader := func(text string) bool {
		trimmed := strings.TrimSpace(text)
		if !strings.HasSuffix(trimmed, ":") {
			return false
		}
		if strings.HasPrefix(trimmed, "on ") {
			return true
		}
		return trimmed == "_:"
	}
	out := make([]*fLine, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		line := lines[i]

		// An arm that is already inline but exceeds the width expands, so a
		// long arm has exactly the same shape whether it arrived inline or
		// expanded.
		if label, bodyText, ok := splitCaseBody(line.text); ok {
			joined := strings.Repeat(options.Indent, line.indent) + line.text
			if len(joined) > options.SwitchMaxWidth {
				out = append(out, &fLine{text: label, indent: line.indent})
				out = append(out, &fLine{text: bodyText, indent: line.indent + 1})
				continue
			}
			out = append(out, line)
			continue
		}

		if !isArmHeader(line.text) || i+1 >= len(lines) {
			out = append(out, line)
			continue
		}
		body := lines[i+1]
		if body.blank || body.closer || body.indent != line.indent+1 ||
			opensBlock(body.text) || isArmHeader(body.text) ||
			strings.Contains(body.text, "?") || startsDeclaration(body.text) {
			out = append(out, line)
			continue
		}
		// A second body line means a multi-statement arm: leave it alone.
		if i+2 < len(lines) {
			next := lines[i+2]
			if !next.blank && !next.closer && next.indent == line.indent+1 && !isArmHeader(next.text) {
				out = append(out, line)
				continue
			}
		}
		header := strings.TrimSpace(line.text)
		bodyText := strings.TrimSpace(body.text)
		joined := strings.Repeat(options.Indent, line.indent) + header + " " + bodyText
		if len(joined) > options.SwitchMaxWidth {
			out = append(out, line)
			continue
		}
		out = append(out, &fLine{text: header + " " + bodyText, indent: line.indent})
		i++
	}
	return out
}

// collapseBlocks joins a short single-statement block onto one line and expands
// one that does not fit. Loops may be joined when they fit within their own
// width limit; the parser accepts a `$` on the same line as a one-line loop.
func collapseBlocks(lines []*fLine, options FormatOptions) []*fLine {
	out := make([]*fLine, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		line := lines[i]

		// A block already written on one line: keep it if it fits, otherwise
		// give the body its own line.
		if line.selfClosing {
			header, body := splitHeaderBody(line.text)
			joined := strings.Repeat(options.Indent, line.indent) + header
			if body != "" {
				joined += " " + body
			}
			joined += " $"
			if len(joined) <= options.maxWidthFor(header) || body == "" {
				line.text = strings.TrimSpace(header+" "+body) + " $"
				out = append(out, line)
				continue
			}
			out = append(out, &fLine{text: header, indent: line.indent})
			out = append(out, &fLine{text: body, indent: line.indent + 1})
			out = append(out, &fLine{text: "$", indent: line.indent, closer: true})
			continue
		}

		// A block whose body is a single line, closed by its own `$`.
		if !line.blank && !line.closer && opensBlock(line.text) {
			bodyIdx := i + 1
			if bodyIdx < len(lines) && !lines[bodyIdx].blank && !lines[bodyIdx].closer {
				closeIdx := bodyIdx + 1
				if closeIdx < len(lines) && lines[closeIdx].closer &&
					!lines[bodyIdx].selfClosing &&
					lines[bodyIdx].indent == line.indent+1 &&
					!opensBlock(lines[bodyIdx].text) {
					header, inlineBody := splitHeaderBody(line.text)
					body := inlineBody
					if body == "" {
						body = lines[bodyIdx].text
					}
					if canCollapse(header) && body != "" && !strings.Contains(body, "?") {
						joined := strings.Repeat(options.Indent, line.indent) + header + " " + body + " $"
						if len(joined) <= options.maxWidthFor(header) {
							out = append(out, &fLine{text: header + " " + body + " $", indent: line.indent, selfClosing: true})
							i = closeIdx
							continue
						}
					}
					out = append(out, &fLine{text: header, indent: line.indent})
					out = append(out, &fLine{text: body, indent: line.indent + 1})
					out = append(out, &fLine{text: "$", indent: line.indent, closer: true})
					i = closeIdx
					continue
				}
			}
		}

		out = append(out, line)
	}
	return out
}

// canCollapse reports whether a construct may be written on one line with its
// body, closed by a `$` on that line.
//
// A function is only joined when it declares a concrete return type: the parser
// accepts `int: return a $` but rejects `void: print|a| $` and, with parameters,
// an implicit `|a:int|: print|a| $`. Those keep their `$` on its own line.
// Loops are allowed; their line is measured against LoopMaxWidth.
func canCollapse(header string) bool {
	trimmed := strings.TrimSpace(header)
	if strings.HasPrefix(trimmed, "@") {
		return isConcreteReturnType(functionReturnType(trimmed))
	}
	if isContractMethodHeader(trimmed) {
		return false
	}
	for _, keyword := range []string{"struct ", "struct:", "enum ", "enum:", "type ", "switch ", "on ", "when ", "contract ", "sum "} {
		if strings.HasPrefix(trimmed, keyword) {
			return false
		}
	}
	return true
}

// isLoopHeader reports whether a block is a loop, which has its own width
// limit so loops stay visually distinct from if statements.
func isLoopHeader(header string) bool {
	trimmed := strings.TrimSpace(header)
	for _, keyword := range []string{"loop ", "while ", "until "} {
		if strings.HasPrefix(trimmed, keyword) {
			return true
		}
	}
	return false
}

// maxWidthFor returns the column limit that applies to a joined block header.
func (o FormatOptions) maxWidthFor(header string) int {
	if isLoopHeader(header) {
		return o.LoopMaxWidth
	}
	return o.MaxWidth
}

// functionReturnType returns the declared return type of a function header, or
// "" when none is written.
func functionReturnType(header string) string {
	runes := []rune(header)
	open := -1
	for i, ch := range runes {
		if ch == '|' {
			open = i
			break
		}
	}
	if open < 0 {
		return ""
	}
	closeBar := -1
	for i := open + 1; i < len(runes); i++ {
		if runes[i] == '|' {
			closeBar = i
			break
		}
	}
	if closeBar < 0 {
		return ""
	}
	end := signatureColonIndex(header)
	if end < 0 || end <= closeBar {
		return ""
	}
	return strings.TrimSpace(string(runes[closeBar+1 : end]))
}

// isConcreteReturnType reports whether a declared return type can follow an
// inline body on the same line as the function's `$`.
func isConcreteReturnType(returnType string) bool {
	switch returnType {
	case "", "void", "infer":
		return false
	}
	return true
}

// splitHeaderBody splits "if x then stmt" into "if x then" and "stmt", and a
// function header with an inline body at its signature colon.
func splitHeaderBody(text string) (header, body string) {
	trimmed := strings.TrimSpace(text)

	if strings.HasPrefix(trimmed, "@") {
		if idx := signatureColonIndex(trimmed); idx >= 0 {
			runes := []rune(trimmed)
			return strings.TrimSpace(string(runes[:idx+1])), strings.TrimSpace(string(runes[idx+1:]))
		}
		return trimmed, ""
	}

	if idx := lastKeywordIndexOutsideStrings(trimmed, "then"); idx >= 0 {
		runes := []rune(trimmed)
		return strings.TrimSpace(string(runes[:idx+len("then")])), strings.TrimSpace(string(runes[idx+len("then"):]))
	}
	if idx := lastKeywordIndexOutsideStrings(trimmed, "do"); idx >= 0 {
		runes := []rune(trimmed)
		return strings.TrimSpace(string(runes[:idx+len("do")])), strings.TrimSpace(string(runes[idx+len("do"):]))
	}
	if strings.HasPrefix(trimmed, "else ") {
		return "else", strings.TrimSpace(trimmed[len("else"):])
	}
	return trimmed, ""
}

// renderLines joins the lines, collapsing blank runs and trimming the ends.
func renderLines(lines []*fLine, indent string) string {
	var b strings.Builder
	blankPending := false
	wroteAny := false

	for _, line := range lines {
		if line.blank {
			if wroteAny {
				blankPending = true
			}
			continue
		}
		// A blank line directly before a `$` reads as a mistake, so drop it.
		if blankPending && !line.closer {
			b.WriteString("\n")
		}
		blankPending = false
		b.WriteString(strings.Repeat(indent, line.indent))
		b.WriteString(strings.TrimRight(line.text, " "))
		b.WriteString("\n")
		wroteAny = true
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// Declaration grouping
// ---------------------------------------------------------------------------

// groupSignatureLines canonicalises shared-type parameter groups and groups
// adjacent same-type parameters in function and contract signatures.
func groupSignatureLines(lines []*fLine) []*fLine {
	type contractFrame struct{ indent int }
	var contracts []contractFrame

	for _, line := range lines {
		if line.blank || line.closer {
			continue
		}
		trimmed := strings.TrimSpace(line.text)
		for len(contracts) > 0 && line.indent <= contracts[len(contracts)-1].indent {
			contracts = contracts[:len(contracts)-1]
		}
		if strings.HasPrefix(trimmed, "contract ") && strings.HasSuffix(trimmed, ":") {
			contracts = append(contracts, contractFrame{indent: line.indent})
		}
		if strings.HasPrefix(trimmed, "@") {
			line.text = groupSignatureText(line.text)
			continue
		}
		if len(contracts) > 0 && line.indent == contracts[len(contracts)-1].indent+1 {
			line.text = groupSignatureText(line.text)
		}
	}
	return lines
}

// groupSignatureText rewrites only the `|...|` part of a signature. Any line
// it cannot parse confidently is returned unchanged.
func groupSignatureText(text string) string {
	trimmed := strings.TrimSpace(text)
	// Function types contain their own `fn|...|` pipe pair. Grouping those
	// correctly needs a full type parser; leave the signature alone rather
	// than mis-splitting it.
	if strings.Contains(trimmed, "fn|") || strings.Contains(trimmed, "fn |") {
		return text
	}

	open, close, ok := signaturePipeBounds(text)
	if !ok || close <= open+1 {
		return text
	}
	paramsText := text[open+1 : close]
	if strings.TrimSpace(paramsText) == "" {
		return text
	}

	parts := splitTopLevel(paramsText, ',')
	params := make([]formatParamGroup, 0, len(parts))
	for _, part := range parts {
		group, ok := parseFormatParam(part)
		if !ok {
			return text
		}
		params = append(params, group)
	}

	grouped := groupFormatParams(params)
	rewrite := false
	for _, group := range grouped {
		if len(group.names) > 1 || group.defaults != nil {
			rewrite = true
			break
		}
	}
	if !rewrite {
		return text
	}

	rendered := make([]string, 0, len(grouped))
	for _, group := range grouped {
		rendered = append(rendered, formatParamGroupText(group))
	}
	return text[:open+1] + strings.Join(rendered, ", ") + text[close:]
}

type formatParamGroup struct {
	names    []string
	typ      string
	defaults []string // nil, or one value per name ("" means no default)
}

func parseFormatParam(text string) (formatParamGroup, bool) {
	var group formatParamGroup
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return group, false
	}

	if strings.HasPrefix(trimmed, "(") {
		close := matchingParen(trimmed, 0)
		if close < 0 {
			return group, false
		}
		inner := trimmed[1:close]
		after := strings.TrimSpace(trimmed[close+1:])

		var typ, def string
		var defaults []string

		if idx := findTopLevelColon(inner); idx >= 0 {
			// Legacy inside form: (a, b: T)
			namesPart := inner[:idx]
			typ = strings.TrimSpace(inner[idx+1:])
			if after != "" {
				if !strings.HasPrefix(after, "=") {
					return group, false
				}
				def = strings.TrimSpace(after[1:])
			}
			for _, name := range splitTopLevel(namesPart, ',') {
				name = strings.TrimSpace(name)
				if !isFormatIdentifier(name) {
					return group, false
				}
				group.names = append(group.names, name)
			}
			var ok bool
			defaults, ok = parseFormatDefaults(def, len(group.names))
			if !ok {
				return group, false
			}
		} else {
			// Canonical outside form: (a, b): T, optionally
			// (a = 1, b = 2): T.
			parts := splitTopLevel(inner, ',')
			hasAnyDefault := false
			for _, part := range parts {
				name, value, hasDefault := splitParamNameDefault(part)
				if !isFormatIdentifier(name) {
					return group, false
				}
				group.names = append(group.names, name)
				if hasDefault {
					hasAnyDefault = true
					defaults = append(defaults, value)
				} else {
					defaults = append(defaults, "")
				}
			}
			if len(group.names) == 0 {
				return group, false
			}
			if !hasAnyDefault {
				defaults = nil
			}
			if !strings.HasPrefix(after, ":") {
				return group, false
			}
			typ, def = splitTypeDefault(strings.TrimSpace(after[1:]))
			baseDefaults, ok := parseFormatDefaults(def, len(group.names))
			if !ok {
				return group, false
			}
			if defaults == nil {
				defaults = baseDefaults
			} else if baseDefaults != nil {
				for i := range defaults {
					if defaults[i] == "" {
						defaults[i] = baseDefaults[i]
					}
				}
			}
		}
		if strings.TrimSpace(typ) == "" || len(group.names) == 0 {
			return group, false
		}
		group.typ = strings.TrimSpace(typ)
		group.defaults = defaults
		return group, true
	}

	idx := findTopLevelColon(trimmed)
	if idx <= 0 {
		return group, false
	}
	name := strings.TrimSpace(trimmed[:idx])
	if !isFormatIdentifier(name) {
		return group, false
	}
	typ, def := splitTypeDefault(strings.TrimSpace(trimmed[idx+1:]))
	if typ == "" {
		return group, false
	}
	defaults, ok := parseFormatDefaults(def, 1)
	if !ok {
		return group, false
	}
	return formatParamGroup{names: []string{name}, typ: typ, defaults: defaults}, true
}

func splitParamNameDefault(part string) (name, value string, hasDefault bool) {
	part = strings.TrimSpace(part)
	if idx := findTopLevelEquals(part); idx >= 0 {
		return strings.TrimSpace(part[:idx]), strings.TrimSpace(part[idx+1:]), true
	}
	return part, "", false
}

func parseFormatDefaults(def string, count int) ([]string, bool) {
	def = strings.TrimSpace(def)
	if def == "" {
		return nil, true
	}
	if strings.HasPrefix(def, "(") && strings.HasSuffix(def, ")") {
		inner := def[1 : len(def)-1]
		parts := splitTopLevel(inner, ',')
		if len(parts) == count {
			values := make([]string, len(parts))
			for i, part := range parts {
				values[i] = strings.TrimSpace(part)
			}
			return values, true
		}
		if count == 1 && len(parts) == 1 {
			return []string{def}, true
		}
		return nil, false
	}
	values := make([]string, count)
	for i := range values {
		values[i] = def
	}
	return values, true
}

func groupFormatParams(params []formatParamGroup) []formatParamGroup {
	var out []formatParamGroup
	for _, group := range params {
		if len(out) == 0 || out[len(out)-1].typ != group.typ {
			out = append(out, group)
			continue
		}
		last := &out[len(out)-1]
		oldCount := len(last.names)
		last.names = append(last.names, group.names...)
		if last.defaults != nil || group.defaults != nil {
			for len(last.defaults) < oldCount {
				last.defaults = append(last.defaults, "")
			}
			for _, value := range group.defaults {
				last.defaults = append(last.defaults, value)
			}
			for len(last.defaults) < len(last.names) {
				last.defaults = append(last.defaults, "")
			}
		}
	}
	return out
}

func formatParamGroupText(group formatParamGroup) string {
	if len(group.names) > 1 {
		return formatGroupedNames(group.names, group.defaults, group.typ)
	}
	text := group.names[0] + ": " + group.typ
	if len(group.defaults) > 0 && group.defaults[0] != "" {
		text += " = " + group.defaults[0]
	}
	return text
}

// formatGroupedNames renders a shared-type group with the canonical default
// shape:
//
//	no defaults             -> (a, b, c): T
//	every default equal     -> (a, b, c): T = v
//	some names lack default -> (a = 1, b, c = 2): T
//	all defaults, a shared  -> (a, b, c = 2): T = 3
//	all defaults, distinct  -> (a = 1, b = 42, c = 69): T
func formatGroupedNames(names, defaults []string, typ string) string {
	anyDefault := false
	allDefault := true
	for i := range names {
		if i < len(defaults) && defaults[i] != "" {
			anyDefault = true
		} else {
			allDefault = false
		}
	}

	if !anyDefault {
		return "(" + strings.Join(names, ", ") + "): " + typ
	}
	if !allDefault {
		parts := make([]string, len(names))
		for i, name := range names {
			if i < len(defaults) && defaults[i] != "" {
				parts[i] = name + " = " + defaults[i]
			} else {
				parts[i] = name
			}
		}
		return "(" + strings.Join(parts, ", ") + "): " + typ
	}

	allSame := true
	for _, value := range defaults[:len(names)] {
		if value != defaults[0] {
			allSame = false
			break
		}
	}
	if allSame {
		return "(" + strings.Join(names, ", ") + "): " + typ + " = " + defaults[0]
	}

	base, count := mostCommonDefault(defaults[:len(names)])
	if count >= 2 {
		parts := make([]string, len(names))
		for i, name := range names {
			if defaults[i] == base {
				parts[i] = name
			} else {
				parts[i] = name + " = " + defaults[i]
			}
		}
		return "(" + strings.Join(parts, ", ") + "): " + typ + " = " + base
	}

	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = name + " = " + defaults[i]
	}
	return "(" + strings.Join(parts, ", ") + "): " + typ
}

// mostCommonDefault returns the most frequent default value. Ties keep the
// value that appeared first, so formatting is deterministic.
func mostCommonDefault(defaults []string) (string, int) {
	bestValue := ""
	bestCount := 0
	for _, value := range defaults {
		count := 0
		for _, other := range defaults {
			if other == value {
				count++
			}
		}
		if count > bestCount {
			bestValue = value
			bestCount = count
		}
	}
	return bestValue, bestCount
}

func signaturePipeBounds(text string) (int, int, bool) {
	paren, bracket, brace := 0, 0, 0
	inString := byte(0)
	open := -1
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
		switch ch {
		case '"', '`', '\'':
			inString = ch
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		case '{':
			brace++
		case '}':
			if brace > 0 {
				brace--
			}
		case '|':
			if paren == 0 && bracket == 0 && brace == 0 {
				if open < 0 {
					open = i
				} else {
					return open, i, true
				}
			}
		}
	}
	return -1, -1, false
}

func matchingParen(text string, open int) int {
	depth := 0
	inString := byte(0)
	for i := open; i < len(text); i++ {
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
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// splitTopLevel splits on sep outside strings and (), [], {}, <> groups.
// Angle brackets stop being structural once a top-level `=` is seen, so a
// default comparison like `a < b` does not confuse the splitter.
func splitTopLevel(text string, sep byte) []string {
	var parts []string
	start := 0
	paren, bracket, brace, angle := 0, 0, 0, 0
	seenEquals := false
	inString := byte(0)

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
		switch ch {
		case '"', '`', '\'':
			inString = ch
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		case '{':
			brace++
		case '}':
			if brace > 0 {
				brace--
			}
		case '<':
			if !seenEquals {
				angle++
			}
		case '>':
			if !seenEquals && angle > 0 {
				angle--
			}
		case '=':
			if paren == 0 && bracket == 0 && brace == 0 && angle == 0 {
				seenEquals = true
			}
		default:
			if ch == sep && paren == 0 && bracket == 0 && brace == 0 && angle == 0 {
				parts = append(parts, text[start:i])
				start = i + 1
				seenEquals = false
			}
		}
	}
	parts = append(parts, text[start:])
	return parts
}

func findTopLevelColon(text string) int {
	paren, bracket, brace := 0, 0, 0
	inString := byte(0)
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
		switch ch {
		case '"', '`', '\'':
			inString = ch
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		case '{':
			brace++
		case '}':
			if brace > 0 {
				brace--
			}
		case ':':
			if paren == 0 && bracket == 0 && brace == 0 {
				return i
			}
		}
	}
	return -1
}

func splitTypeDefault(rest string) (string, string) {
	rest = strings.TrimSpace(rest)
	if idx := findTopLevelEquals(rest); idx >= 0 {
		return strings.TrimSpace(rest[:idx]), strings.TrimSpace(rest[idx+1:])
	}
	return rest, ""
}

func findTopLevelEquals(text string) int {
	paren, bracket, brace, angle := 0, 0, 0, 0
	inString := byte(0)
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
		switch ch {
		case '"', '`', '\'':
			inString = ch
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		case '{':
			brace++
		case '}':
			if brace > 0 {
				brace--
			}
		case '<':
			angle++
		case '>':
			if angle > 0 {
				angle--
			}
		case '=':
			if paren == 0 && bracket == 0 && brace == 0 && angle == 0 {
				return i
			}
		}
	}
	return -1
}

func isFormatIdentifier(text string) bool {
	if text == "" {
		return false
	}
	for i, ch := range text {
		if i == 0 {
			if !isWordStartRune(ch) {
				return false
			}
			continue
		}
		if !isWordRune(ch) {
			return false
		}
	}
	return true
}

type formatStructField struct {
	name     string
	typ      string
	def      string
	original string
	static   bool
}

// groupStructFieldLines groups adjacent same-type fields in multiline struct
// bodies. One-line structs, struct:json and nested types are left alone.
func groupStructFieldLines(lines []*fLine, options FormatOptions) []*fLine {
	out := make([]*fLine, 0, len(lines))
	for i := 0; i < len(lines); {
		line := lines[i]
		out = append(out, line)
		if !isStructHeaderLine(line) {
			i++
			continue
		}
		j := i + 1
		for j < len(lines) {
			if !lines[j].blank && lines[j].indent <= line.indent {
				break
			}
			j++
		}
		block := lines[i+1 : j]
		if !strings.Contains(strings.TrimSpace(line.text), "struct:json") {
			block = groupStructFieldBlock(block, line.indent+1, options)
		}
		out = append(out, block...)
		i = j
	}
	return out
}

// groupLocalDeclarationLines canonicalises grouped local declarations and
// collapses the safe subset of adjacent same-type declarations.
//
// Locals are more context-sensitive than struct fields: a run of declarations
// can be a flat vector or a matrix, and the formatter cannot tell which. The
// automatic rule is therefore narrow: every initializer must be the same
// simple value (a literal or a plain name/field path). Mixed or computed
// values stay separate unless the author grouped them by hand. Manual groups
// are always preserved and canonicalised.
func groupLocalDeclarationLines(lines []*fLine, options FormatOptions) []*fLine {
	inStruct := structBlockLineMask(lines)
	out := make([]*fLine, 0, len(lines))

	for i := 0; i < len(lines); {
		line := lines[i]
		if line.blank || line.closer || line.selfClosing || line.indent == 0 || inStruct[i] {
			out = append(out, line)
			i++
			continue
		}

		// A group already written by hand: normalise spacing and the
		// scalar/per-name default shape, but never expand it.
		if strings.HasPrefix(strings.TrimSpace(line.text), "(") {
			if canonical, ok := canonicalGroupedLocalLine(line); ok {
				out = append(out, canonical)
			} else {
				out = append(out, line)
			}
			i++
			continue
		}

		fields := make([]formatStructField, 0, 4)
		j := i
		for j < len(lines) {
			next := lines[j]
			if next.blank || next.closer || next.selfClosing ||
				next.indent != line.indent || inStruct[j] {
				break
			}
			field, ok := parsePlainStructField(next.text)
			if !ok || field.def == "" || !isSimpleLocalInitializer(field.def) {
				break
			}
			if len(fields) > 0 && field.typ != fields[0].typ {
				break
			}
			fields = append(fields, field)
			j++
		}

		if len(fields) >= 2 {
			// Decide for the whole contiguous same-type run. Skipping a
			// run that cannot be grouped (mixed values or too wide) keeps
			// the pass idempotent: a suffix must not become groupable on
			// the next format just because an earlier line stayed put.
			if allFieldsSameDef(fields) && localDeclarationGroupFits(fields, line.indent, options) {
				out = append(out, &fLine{text: renderStructGroupText(fields), indent: line.indent})
			} else {
				out = append(out, lines[i:j]...)
			}
			i = j
			continue
		}

		out = append(out, line)
		i++
	}
	return out
}

// structBlockLineMask marks lines that belong to a struct body. Struct fields
// have their own grouping pass and struct:json members must not be touched.
func structBlockLineMask(lines []*fLine) []bool {
	mask := make([]bool, len(lines))
	for i, line := range lines {
		if !isStructHeaderLine(line) {
			continue
		}
		for j := i + 1; j < len(lines); j++ {
			if !lines[j].blank && lines[j].indent <= line.indent {
				break
			}
			mask[j] = true
		}
	}
	return mask
}

func allFieldsSameDef(fields []formatStructField) bool {
	if len(fields) == 0 {
		return false
	}
	for _, field := range fields[1:] {
		if field.def != fields[0].def {
			return false
		}
	}
	return true
}

func localDeclarationGroupFits(fields []formatStructField, indent int, options FormatOptions) bool {
	line := strings.Repeat(options.Indent, indent) + renderStructGroupText(fields)
	return len(line) <= options.MaxWidth
}

// canonicalGroupedLocalLine parses a hand-written `(a, b = 1): T = 0` line and
// renders the canonical spelling. It returns false for anything that is not a
// valid local group (lambdas, old inside-type groups, tuple defaults, and
// missing initializers), leaving the line for the parser to diagnose.
func canonicalGroupedLocalLine(line *fLine) (*fLine, bool) {
	code, comment := splitComment(line.text)
	code = strings.TrimSpace(code)
	for strings.HasSuffix(code, ";") || strings.HasSuffix(code, ",") {
		code = strings.TrimSpace(code[:len(code)-1])
	}
	if !strings.HasPrefix(code, "(") {
		return nil, false
	}
	close := matchingParen(code, 0)
	if close < 0 {
		return nil, false
	}
	inner := code[1:close]
	if findTopLevelColon(inner) >= 0 {
		return nil, false // old inside-type group
	}
	after := strings.TrimSpace(code[close+1:])
	if !strings.HasPrefix(after, ":") {
		return nil, false
	}
	typeAndRest := strings.TrimSpace(after[1:])
	if eq := findTopLevelEquals(typeAndRest); eq >= 0 {
		def := strings.TrimSpace(typeAndRest[eq+1:])
		if strings.HasPrefix(def, "(") {
			return nil, false // tuple default
		}
	}
	group, ok := parseFormatParam(code)
	if !ok || len(group.names) == 0 || group.defaults == nil {
		return nil, false
	}
	for _, def := range group.defaults {
		if strings.TrimSpace(def) == "" {
			return nil, false // locals must be initialized
		}
	}
	if !isPlausibleFormatType(group.typ) {
		return nil, false
	}

	var text string
	if len(group.names) == 1 {
		text = group.names[0] + ": " + group.typ + " = " + group.defaults[0]
	} else {
		text = formatGroupedNames(group.names, group.defaults, group.typ)
	}
	if comment != "" {
		text += " " + comment
	}
	return &fLine{text: text, indent: line.indent}, true
}

// isPlausibleFormatType rejects the expression bodies that look like a type
// after `(names):` in a lambda. It is intentionally permissive about type
// syntax; the parser remains the authority.
func isPlausibleFormatType(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	for _, r := range text {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '_', r == '[', r == ']', r == '<', r == '>', r == ',',
			r == ' ', r == '*', r == '|', r == '-', r == '(', r == ')':
		default:
			return false
		}
	}
	return true
}

// isSimpleLocalInitializer limits automatic grouping to values whose copy
// behavior is obvious: literals and plain name/field paths. Calls, arithmetic,
// ternaries, indexing and aggregate literals stay on their own lines.
func isSimpleLocalInitializer(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	switch value {
	case "true", "false", "nil", "null":
		return true
	}
	if isQuotedFormatLiteral(value) {
		return true
	}
	if isSimpleNumericLiteral(value) {
		return true
	}
	return isDottedFormatName(value)
}

func isQuotedFormatLiteral(value string) bool {
	if len(value) < 2 {
		return false
	}
	first, last := value[0], value[len(value)-1]
	return (first == '"' || first == '\'' || first == '`') && first == last
}

func isSimpleNumericLiteral(value string) bool {
	if value == "" {
		return false
	}
	if value[0] == '+' || value[0] == '-' {
		value = value[1:]
	}
	if value == "" {
		return false
	}
	// Radix-prefixed integers: 0x1f, 0b101, 0o17.
	if len(value) > 2 && value[0] == '0' {
		switch value[1] {
		case 'x', 'X':
			for _, r := range value[2:] {
				if !isHexRune(r) && r != '_' {
					return false
				}
			}
			return true
		case 'b', 'B':
			for _, r := range value[2:] {
				if (r != '0' && r != '1') && r != '_' {
					return false
				}
			}
			return true
		case 'o', 'O':
			for _, r := range value[2:] {
				if (r < '0' || r > '7') && r != '_' {
					return false
				}
			}
			return true
		}
	}
	// Decimal with an optional fraction and exponent.
	sawDigit := false
	sawDot := false
	sawExp := false
	for i := 0; i < len(value); i++ {
		r := value[i]
		switch {
		case r >= '0' && r <= '9':
			sawDigit = true
		case r == '_':
		case r == '.' && !sawDot && !sawExp:
			sawDot = true
		case (r == 'e' || r == 'E') && sawDigit && !sawExp:
			sawExp = true
			if i+1 < len(value) && (value[i+1] == '+' || value[i+1] == '-') {
				i++
			}
		default:
			return false
		}
	}
	return sawDigit
}

func isHexRune(r rune) bool {
	return (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
}

func isDottedFormatName(value string) bool {
	if value == "" {
		return false
	}
	parts := strings.Split(value, ".")
	for _, part := range parts {
		if part == "" {
			return false
		}
		for i, r := range part {
			if i == 0 {
				if !isWordStartRune(r) {
					return false
				}
				continue
			}
			if !isWordRune(r) {
				return false
			}
		}
	}
	return true
}

func isStructHeaderLine(line *fLine) bool {
	if line == nil || line.blank || line.closer {
		return false
	}
	trimmed := strings.TrimSpace(line.text)
	if !strings.HasSuffix(trimmed, ":") {
		return false
	}
	return strings.HasPrefix(trimmed, "struct ") ||
		strings.HasPrefix(trimmed, "struct:soa ") ||
		strings.HasPrefix(trimmed, "struct:json ")
}

func groupStructFieldBlock(block []*fLine, fieldIndent int, options FormatOptions) []*fLine {
	out := make([]*fLine, 0, len(block))
	var pending []formatStructField

	flush := func() {
		if len(pending) == 0 {
			return
		}
		if len(pending) == 1 {
			out = append(out, &fLine{text: pending[0].original, indent: fieldIndent})
		} else {
			out = append(out, &fLine{text: renderStructGroupText(pending), indent: fieldIndent})
		}
		pending = nil
	}

	addField := func(field formatStructField) {
		if len(pending) > 0 {
			last := pending[len(pending)-1]
			compatible := last.typ == field.typ && last.static == field.static
			if !compatible {
				flush()
			} else if !structGroupFits(append(append([]formatStructField(nil), pending...), field), fieldIndent, options) {
				flush()
			}
		}
		pending = append(pending, field)
	}

	for _, line := range block {
		if line.blank || line.closer || line.indent != fieldIndent {
			flush()
			out = append(out, line)
			continue
		}

		// A grouped field already on one line is expanded back into its
		// individual fields and merged with adjacent same-type fields, so
		// every equivalent spelling converges on the same output.
		if trimmed := strings.TrimSpace(line.text); strings.HasPrefix(trimmed, "(") {
			code, comment := splitComment(trimmed)
			code = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(code), ","))
			group, statics, ok := parseStructGroup(code)
			if !ok {
				flush()
				out = append(out, line)
				continue
			}
			if comment != "" {
				// A trailing comment belongs to the whole line; keep it
				// attached to this group and do not merge across it.
				flush()
				display := group
				display.names = applyStaticMarkers(group.names, statics)
				text := formatParamGroupText(display) + " " + comment
				out = append(out, &fLine{text: text, indent: line.indent})
				continue
			}
			for i, name := range group.names {
				def := ""
				if i < len(group.defaults) {
					def = group.defaults[i]
				}
				original := name + ": " + group.typ
				if def != "" {
					original += " = " + def
				}
				isStatic := i < len(statics) && statics[i]
				if isStatic {
					original = "#" + original
				}
				addField(formatStructField{name: name, typ: group.typ, def: def, original: original, static: isStatic})
			}
			continue
		}

		field, ok := parsePlainStructField(line.text)
		if !ok {
			flush()
			out = append(out, line)
			continue
		}
		addField(field)
	}
	flush()
	return out
}

func parsePlainStructField(text string) (formatStructField, bool) {
	var field formatStructField
	trimmed := strings.TrimSpace(text)
	code, comment := splitComment(trimmed)
	if comment != "" {
		return field, false
	}
	code = strings.TrimSpace(code)
	isStatic := false
	if strings.HasPrefix(code, "#") {
		isStatic = true
		code = strings.TrimSpace(code[1:])
	}
	if code == "" || strings.HasPrefix(code, "(") ||
		strings.HasPrefix(code, "type ") {
		return field, false
	}
	for strings.HasSuffix(code, ",") || strings.HasSuffix(code, ";") {
		code = strings.TrimSpace(code[:len(code)-1])
	}
	idx := findTopLevelColon(code)
	if idx <= 0 {
		return field, false
	}
	name := strings.TrimSpace(code[:idx])
	if !isFormatIdentifier(name) {
		return field, false
	}
	typ, def := splitTypeDefault(strings.TrimSpace(code[idx+1:]))
	if typ == "" {
		return field, false
	}
	return formatStructField{name: name, typ: typ, def: def, original: trimmed, static: isStatic}, true
}

// parseStructGroup parses a one-line grouped struct field, returning the
// shared type/defaults plus the static marker for each name. `#` belongs to
// the individual name in the source, so it is stripped before the generic
// parameter parser runs and re-applied when the group is rendered.
func parseStructGroup(text string) (formatParamGroup, []bool, bool) {
	var group formatParamGroup
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "(") {
		return group, nil, false
	}
	close := matchingParen(trimmed, 0)
	if close < 0 {
		return group, nil, false
	}
	parts := splitTopLevel(trimmed[1:close], ',')
	statics := make([]bool, 0, len(parts))
	rebuilt := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		isStatic := false
		if strings.HasPrefix(part, "#") {
			isStatic = true
			part = strings.TrimSpace(part[1:])
		}
		statics = append(statics, isStatic)
		rebuilt = append(rebuilt, part)
	}
	cleaned := "(" + strings.Join(rebuilt, ", ") + ")" + strings.TrimSpace(trimmed[close+1:])
	group, ok := parseFormatParam(cleaned)
	if !ok || len(group.names) != len(statics) {
		return group, nil, false
	}
	return group, statics, true
}

// applyStaticMarkers prefixes each name whose grouped field was declared with
// a leading `#`.
func applyStaticMarkers(names []string, statics []bool) []string {
	out := make([]string, len(names))
	for i, name := range names {
		if i < len(statics) && statics[i] {
			out[i] = "#" + name
		} else {
			out[i] = name
		}
	}
	return out
}

func renderStructGroupText(fields []formatStructField) string {
	names := make([]string, len(fields))
	defaults := make([]string, len(fields))
	for i, field := range fields {
		if field.static {
			names[i] = "#" + field.name
		} else {
			names[i] = field.name
		}
		defaults[i] = field.def
	}
	return formatGroupedNames(names, defaults, fields[0].typ)
}

func structGroupFits(fields []formatStructField, indent int, options FormatOptions) bool {
	if len(fields) < 2 {
		return true
	}
	line := strings.Repeat(options.Indent, indent) + renderStructGroupText(fields)
	return len(line) <= options.MaxWidth
}
