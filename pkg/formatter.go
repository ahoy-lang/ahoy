package ahoy

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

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
//     the result fits within FormatOptions.LoopMaxWidth (120 columns by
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
	DefaultFormatLoopMaxWidth = 120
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
// 120-column lines for if/switch, loops, calls and signatures.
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
	source = joinRawGroupedConstantLines(source)
	lines := normaliseLines(source, options.Indent)
	lines = joinWrappedConditions(lines)
	lines = joinWrappedExpressions(lines)
	lines = splitInlineBranches(lines)
	lines = collapseOwnedBodyLines(lines)
	assignIndent(lines)
	lines = expandWideConditions(lines, options)
	lines = expandWideCaseLists(lines, options)
	lines = expandWideIsLists(lines, options)
	lines = splitWideInlineBodies(lines, options)
	lines = expandWideReturns(lines, options)
	lines = groupSignatureLines(lines)
	lines = groupStructFieldLines(lines, options)
	lines = groupLocalDeclarationLines(lines, options)
	lines = shortenObjectFields(lines)
	lines = stripEmptyBodyMarker(lines)
	lines = normaliseMultilineLiterals(lines)
	lines = expandWideLiterals(lines, options)
	lines = expandWideCalls(lines, options)
	lines = expandWideBinary(lines, options)
	lines = collapseSwitchArms(lines, options)
	lines = collapseBlocks(lines, options)
	lines = expandWideSignatures(lines, options)
	lines = expandWideStringAssignments(lines, options)
	lines = groupConstantLines(lines, options)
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
	// keepIndent/fixedIndent preserve an explicitly assigned continuation
	// indent (for example, properties of an expanded object literal).
	keepIndent  bool
	fixedIndent int
	// rawText holds the original text of a line touched by a block comment.
	// text carries a `?` marker so the existing passes treat it as a comment;
	// rendering writes rawText instead, leaving the comment verbatim.
	rawText string
}

// normaliseLines splits source into lines, expands tabs, strips trailing
// whitespace, normalises spacing and moves a trailing `$` into a marker.
func normaliseLines(source, indent string) []*fLine {
	raw := strings.Split(strings.ReplaceAll(source, "\r\n", "\n"), "\n")
	out := make([]*fLine, 0, len(raw))
	// A wrapped function signature spans several lines: the `|...|` opened
	// on a `@ name |` line closes on a later continuation. Remember that
	// state so colons in the continuation stay tight and its indent survives.
	sigParams := false
	sigDeclIndent := 0
	inBlock := false
	for _, line := range raw {
		line = strings.ReplaceAll(line, "\t", indent)
		line = strings.TrimRight(line, " ")
		wasInBlock := inBlock
		touches, nextInBlock := blockCommentLineState(line, inBlock)
		inBlock = nextInBlock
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
		// Block-comment lines are opaque: keep them exactly as written. The
		// internal `?` marker makes every later pass treat them as comments.
		if wasInBlock || touches {
			out = append(out, &fLine{
				text:         "?" + text,
				rawText:      line,
				sourceIndent: sourceIndent,
			})
			continue
		}
		inParams := sigParams
		if strings.HasPrefix(text, "@") {
			inParams = topLevelSignaturePipes(text) == 1
			sigParams = inParams
			if sigParams {
				sigDeclIndent = sourceIndent
			}
		} else if sigParams && topLevelSignaturePipes(text) > 0 {
			sigParams = false
		}
		selfClosing := false
		if text == "$" {
			out = append(out, &fLine{text: "$", closer: true, sourceIndent: sourceIndent})
			continue
		}
		if strings.HasSuffix(text, "$") {
			text = strings.TrimSpace(strings.TrimSuffix(text, "$"))
			selfClosing = true
		}
		text = normaliseSpacing(text, inParams)
		if text == "" {
			out = append(out, &fLine{blank: true})
			continue
		}
		f := &fLine{text: text, selfClosing: selfClosing, sourceIndent: sourceIndent}
		if inParams && !strings.HasPrefix(text, "@") {
			f.keepIndent = true
			f.fixedIndent = sigDeclIndent + 1
		}
		out = append(out, f)
	}
	return out
}

// normaliseSpacing rewrites the spacing of one line. String literals and
// comments are copied through untouched.
// markTypeAngles marks runes inside `<...>` type-argument spans such as
// dict<string,int> or Box[int]. Comparisons (`x > 5`) stay unmarked and get
// spaces. A `<` opens a type span when the word before it is a collection
// keyword or a capitalised type name.
func markTypeAngles(runes []rune) []bool {
	marked := make([]bool, len(runes))
	for i := 0; i < len(runes); i++ {
		switch runes[i] {
		case '"', '\'', '`':
			q := runes[i]
			i++
			for i < len(runes) && runes[i] != q {
				if runes[i] == '\\' {
					i++
				}
				i++
			}
			continue
		case '<':
			// Find the preceding word.
			j := i - 1
			for j >= 0 && runes[j] == ' ' {
				j--
			}
			end := j
			for j >= 0 && isWordRune(runes[j]) {
				j--
			}
			word := string(runes[j+1 : end+1])
			isTypeWord := word == "dict" || word == "array" || word == "buffer" || word == "view" ||
				(len(word) > 0 && word[0] >= 'A' && word[0] <= 'Z')
			if !isTypeWord {
				// `<"key": value>` dict literal: `<` has no left operand (or
				// follows a keyword like `return`), so it is not a comparison.
				prevOperand := false
				if end >= 0 {
					if word != "" {
						prevOperand = !keywordBeforeParen(word) && word != "return"
					} else {
						prevOperand = isOperandEnd(runes[end])
					}
				}
				if prevOperand {
					continue
				}
			}
			depth := 0
			k := i
			for ; k < len(runes); k++ {
				if runes[k] == '<' {
					depth++
				} else if runes[k] == '>' {
					depth--
					if depth == 0 {
						break
					}
				}
			}
			if depth == 0 {
				for m := i; m <= k && m < len(runes); m++ {
					marked[m] = true
				}
				i = k
			}
		}
	}
	return marked
}

// lastWordIn returns the trailing identifier word in a formatted expression,
// skipping spaces.
func lastWordIn(s string) string {
	i := len(s) - 1
	for i >= 0 && s[i] == ' ' {
		i--
	}
	end := i
	for i >= 0 && isWordRune(rune(s[i])) {
		i--
	}
	return s[i+1 : end+1]
}

// keywordBeforeParen reports whether a word before `(` needs a separating
// space (`if (x)`, `return (y)`) rather than tight call syntax (`f(x)`).
func keywordBeforeParen(word string) bool {
	switch word {
	case "if", "elif", "while", "until", "switch", "return", "and", "or",
		"not", "is", "in", "on", "to", "then", "do", "else", "defer",
		"assert", "guard", "loop":
		return true
	}
	return false
}

func normaliseSpacing(line string, inParams bool) string {
	if strings.HasPrefix(line, "?") {
		return line // a comment line is left exactly as written
	}

	code, comment := splitComment(line)
	if strings.HasPrefix(strings.TrimSpace(code), "@") {
		code = normaliseFunctionHeaderSpacing(code)
	}
	runes := []rune(code)
	angleType := markTypeAngles(runes)
	noSpaceNext := false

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
			if noSpaceNext {
				pendingSpace = false
				noSpaceNext = false
			}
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
		if noSpaceNext {
			pendingSpace = false
			noSpaceNext = false
		}

		switch ch {
		case '(':
			if pendingSpace || isOperandEnd(lastNonSpaceRune(&b)) {
				prevWord := lastWordIn(b.String())
				if isOperandEnd(lastNonSpaceRune(&b)) && !keywordBeforeParen(prevWord) {
					trimTrailingSpace(&b)
				} else if pendingSpace {
					ensureSpace()
				}
			}
			b.WriteRune('(')
			pendingSpace = false
			noSpaceNext = true
			continue

		case ')':
			trimTrailingSpace(&b)
			b.WriteRune(')')
			pendingSpace = false
			continue

		case ',':
			trimTrailingSpace(&b)
			b.WriteString(", ")
			pendingSpace = false
			continue

		case ':':
			// `::` is the constant declaration marker: no spaces either side.
			if i+1 < len(runes) && runes[i+1] == ':' {
				if strings.HasPrefix(trimmedCode, "@") && !strings.Contains(b.String(), "|") {
					// Legacy `@ name :: |params| ...` spelling: the `::` is
					// optional and no longer written in new code.
					i++
					continue
				}
				trimTrailingSpace(&b)
				b.WriteString("::")
				i++
				pendingSpace = false
				continue
			}
			// Parameter annotations are tight: |p0:int, p1:string|. This
			// applies to both `name: T` and grouped `(a, b): T` parameters,
			// but not to ordinary declarations outside the parameter list.
			if inParams || insideParameterList(runes, i) || insideLambdaParams(runes, i) || beforeTupleWalrus(runes, i) {
				trimTrailingSpace(&b)
				b.WriteString(":")
				for i+1 < len(runes) && runes[i+1] == ' ' {
					i++
				}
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
			// Two-character forms keep their own spelling. `==` is spaced
			// like a comparison (it is invalid Ahoy, but formatting must not
			// glue it to the operand: `x== 5` broke fixes that replace it).
			if i+1 < len(runes) && (runes[i+1] == '=' || runes[i+1] == '>') {
				trimTrailingSpace(&b)
				if runes[i+1] == '=' {
					ensureSpace()
				}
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

		// Shift operators `<<` / `>>` are one binary operator; handle them
		// before the single < > comparison spacing so they never split.
		if (ch == '<' || ch == '>') && !angleType[i] && i+1 < len(runes) && runes[i+1] == ch &&
			isOperandEnd(lastNonSpaceRune(&b)) {
			ensureSpace()
			b.WriteRune(ch)
			b.WriteRune(ch)
			b.WriteString(" ")
			i++
			pendingSpace = false
			continue
		}

		// Comparisons: space < and > when they sit between operands and are
		// not type-argument brackets. Dict/generic angle brackets are marked.
		if (ch == '<' || ch == '>') && !angleType[i] && isOperandEnd(lastNonSpaceRune(&b)) {
			ensureSpace()
			b.WriteRune(ch)
			if i+1 < len(runes) && runes[i+1] == '=' {
				b.WriteRune('=')
				i++
			}
			b.WriteString(" ")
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
		// A `*` immediately before the `]`/`>` closing a collection type
		// (`array[int*]`, `dict<string,int*>`) is a pointer-type suffix,
		// not multiplication. Spacing it produced `array[int * ]`.
		if ch == '*' && i+1 < len(runes) && (runes[i+1] == ']' || runes[i+1] == '>') {
			trimTrailingSpace(&b)
			b.WriteRune('*')
			pendingSpace = false
			continue
		}
		// `N*Type` in a return-type list is a count, not multiplication:
		// keep it tight so formatting is idempotent.
		if ch == '*' && insideReturnTypeRepeat(runes, i) {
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
		// Scientific exponent sign (`1.5e-32`): the +/- belongs to the
		// number token, not a binary operator — keep it tight or the
		// formatted output no longer lexes as one literal.
		if (ch == '-' || ch == '+') && !pendingSpace && i+1 < len(runes) &&
			runes[i+1] >= '0' && runes[i+1] <= '9' && endsWithExponentMarker(b.String()) {
			b.WriteRune(ch)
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
	// Formatting is also the migration path: old function/contract headers
	// ending in `:` and lambdas ending in `):` are rewritten to `do`.
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "@") || isContractMethodHeader(trimmed) || isContractSignatureLine(trimmed) {
		result = canonicaliseSignatureMarker(result)
		result = stripExplicitVoid(result)
		result = collapseReturnTypeRepetition(result)
	} else {
		result = canonicaliseLambdaMarker(result)
		result = canonicaliseTupleBinding(result)
		result = canonicaliseTupleOperator(result)
	}
	if comment == "" {
		return result
	}
	if result == "" {
		return comment
	}
	return result + " " + comment
}

// normaliseFunctionHeaderSpacing gives a function header the canonical
// `@ name |params| ret do` spelling even when the source wrote it tightly
// (`@name|params|do`). It only fixes the space after `@` and the two
// top-level parameter pipes; the normal spacing pass handles the rest.
//
// A header whose parameters contain function-typed parameters (`fn|...|`)
// carries extra pipes that the bounds scan cannot tell apart, so those keep
// their original pipe spelling and only gain the space after `@`.
func normaliseFunctionHeaderSpacing(text string) string {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "@") {
		return text
	}
	body := strings.TrimLeft(strings.TrimPrefix(trimmed, "@"), " \t")
	if body == "" {
		return "@"
	}
	if strings.Contains(body, "fn|") || strings.Contains(body, "fn |") {
		return "@ " + body
	}
	open, close, ok := signaturePipeBounds(body)
	if !ok {
		return "@ " + body
	}
	head := strings.TrimRight(body[:open], " \t")
	params := strings.TrimSpace(body[open+1 : close])
	tail := strings.TrimLeft(body[close+1:], " \t")
	out := "@ " + head + " |" + params + "|"
	if tail != "" {
		out += " " + tail
	}
	return out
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

// endsWithExponentMarker reports whether s ends with `<number>e` or
// `<number>E` (a scientific-notation literal scanned so far), so a
// following sign is part of the literal.
func endsWithExponentMarker(s string) bool {
	if len(s) < 2 {
		return false
	}
	if last := s[len(s)-1]; last != 'e' && last != 'E' {
		return false
	}
	i := len(s) - 2
	for i >= 0 && ((s[i] >= '0' && s[i] <= '9') || s[i] == '.' || s[i] == '_') {
		i--
	}
	// The digit run is the whole token: it must start at a boundary
	// (not inside an identifier like `x1e`) and contain a digit.
	if i == len(s)-2 {
		return false
	}
	if i >= 0 && isWordRune(rune(s[i])) {
		return false
	}
	return true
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

// insideParameterList reports whether the rune at pos sits between the two
// bars of a signature's parameter list. Nested `fn|...|` pipes and pipes
// inside parentheses are skipped so `|cb: fn|int| -> void, x: int|` still
// counts as one parameter list.
func insideParameterList(runes []rune, pos int) bool {
	inString := rune(0)
	depth := 0
	fnDepth := 0
	open, close := -1, -1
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
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case '|':
			if depth > 0 {
				continue
			}
			if fnDepth > 0 {
				fnDepth--
				continue
			}
			if previousWordIsFn(runes, i) {
				fnDepth++
				continue
			}
			if open < 0 {
				open = i
			} else {
				close = i
				i = len(runes)
			}
		}
	}
	return open >= 0 && close > open && pos > open && pos < close
}

// insideLambdaParams reports whether pos is inside a lambda parameter list,
// written `(x:int) do ...` or the deprecated `(x:int): ...`.
func insideLambdaParams(runes []rune, pos int) bool {
	for i := 0; i < len(runes); i++ {
		if runes[i] != '(' {
			continue
		}
		prev := i - 1
		for prev >= 0 && runes[prev] == ' ' {
			prev--
		}
		if prev < 0 || (runes[prev] != '=' && runes[prev] != '(') {
			continue
		}
		depth := 0
		close := -1
		for j := i; j < len(runes); j++ {
			if runes[j] == '(' {
				depth++
			} else if runes[j] == ')' {
				depth--
				if depth == 0 {
					close = j
					break
				}
			}
		}
		if close <= i || pos <= i || pos >= close {
			continue
		}
		j := close + 1
		for j < len(runes) && runes[j] == ' ' {
			j++
		}
		if j < len(runes) && runes[j] == ':' {
			return true
		}
		if j+1 < len(runes) && runes[j] == 'd' && runes[j+1] == 'o' {
			return true
		}
	}
	return false
}

// insideReturnTypeRepeat reports whether a `*` at pos is the count separator
// of `N*Type` in a function signature's return-type list.
func insideReturnTypeRepeat(runes []rune, pos int) bool {
	text := string(runes)
	close := signatureClosePipeIndex(text)
	if close < 0 || pos <= close {
		return false
	}
	end, _ := signatureEndIndex(text)
	if end < 0 || pos >= end {
		return false
	}
	j := pos - 1
	for j >= 0 && runes[j] == ' ' {
		j--
	}
	return j >= 0 && runes[j] >= '0' && runes[j] <= '9'
}

// isContractSignatureLine reports whether a line is a contract method
// signature written without a body marker, such as `open |x:int| void`.
// isContractSignature reports whether a line has the contract-method shape
// `name |params| [ret]`. Contract signatures have no `do`/`:` marker, so
// isContractMethodHeader does not recognize them.
func isContractSignature(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || strings.HasPrefix(trimmed, "@") || strings.HasPrefix(trimmed, "?") {
		return false
	}
	if strings.Contains(trimmed, "=") {
		return false
	}
	open := signatureOpenPipeIndex(trimmed)
	close := signatureClosePipeIndex(trimmed)
	if open <= 0 || close <= open {
		return false
	}
	name := strings.TrimSpace(trimmed[:open])
	if name == "" || strings.ContainsAny(name, " .()[]{}:,=") {
		return false
	}
	return true
}

func isContractSignatureLine(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || strings.HasPrefix(trimmed, "@") || strings.HasPrefix(trimmed, "?") {
		return false
	}
	close := signatureClosePipeIndex(trimmed)
	if close < 0 {
		return false
	}
	rest := strings.TrimLeft(string([]rune(trimmed)[close+1:]), " ")
	return strings.HasPrefix(rest, "void")
}

// stripExplicitVoid removes the redundant `void` from an `@` function header.
// Implicit void is canonical for definitions; `void` is still written in
// function *types* (`fn|int| -> void`), which this helper never touches.
func stripExplicitVoid(text string) string {
	close := signatureClosePipeIndex(text)
	if close < 0 {
		return text
	}
	rest := strings.TrimLeft(string([]rune(text)[close+1:]), " ")
	if !strings.HasPrefix(rest, "void") {
		return text
	}
	after := rest[len("void"):]
	if after != "" && !unicode.IsSpace([]rune(after)[0]) {
		return text
	}
	return string([]rune(text)[:close+1]) + " " + strings.TrimLeft(after, " ")
}

// collapseOwnedBodyLines joins a one-statement block body that already
// carries its own `$` onto its header before indentation is assigned:
//
//	if cond then
//	  stmt $
//
// becomes `if cond then stmt $`. Doing this before assignIndent keeps the
// following lines at the right level.
func collapseOwnedBodyLines(lines []*fLine) []*fLine {
	out := make([]*fLine, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if i+1 < len(lines) && !line.blank && !line.closer && !line.selfClosing &&
			blockHeaderKind(line.text) {
			body := lines[i+1]
			if body.selfClosing && !body.blank && !opensBlock(body.text) &&
				body.sourceIndent == line.sourceIndent+1 {
				joined := strings.TrimSpace(line.text) + " " + strings.TrimSpace(body.text)
				if len([]rune(joined)) <= callMaxWidth {
					out = append(out, &fLine{
						text: joined, indent: line.indent, selfClosing: true,
						sourceIndent: line.sourceIndent,
					})
					i++ // consume the body line
					continue
				}
			}
		}
		out = append(out, line)
	}
	return out
}

// alignConditionalHeaders pads the opening `if`/`#if` header so its condition
// starts at the same column as an `elif` branch: `if   cond` and `#if  cond`
// both line up with `elif cond`.
// blockHeaderKind reports whether a line is a control-flow block header that
// may carry its single statement on the same line.
func blockHeaderKind(text string) bool {
	trimmed := strings.TrimSpace(text)
	for _, prefix := range []string{"if ", "elif ", "else", "#if ", "#if(", "loop ", "while ", "until "} {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

// collapseReturnTypeRepetition shortens runs of identical return types in a
// function signature: `float, float, float` becomes `3*float`. It only looks
// between the parameter list's closing bar and the signature's body marker,
// so expression lists and parameter types are never touched.
func collapseReturnTypeRepetition(text string) string {
	close := signatureClosePipeIndex(text)
	if close < 0 {
		return text
	}
	end, _ := signatureEndIndex(text)
	if end < 0 || end <= close+1 {
		return text
	}
	runes := []rune(text)
	ret := string(runes[close+1 : end])
	// Function-type pipes contain commas that are not return separators.
	if strings.Contains(ret, "fn|") || strings.Contains(ret, "fn |") {
		return text
	}
	parts := splitTopLevel(ret, ',')
	if len(parts) < 2 {
		return text
	}
	collapsed := make([]string, 0, len(parts))
	for i := 0; i < len(parts); {
		j := i + 1
		for j < len(parts) && strings.TrimSpace(parts[j]) == strings.TrimSpace(parts[i]) {
			j++
		}
		typ := strings.TrimSpace(parts[i])
		if typ == "" {
			return text
		}
		if count := j - i; count > 1 {
			collapsed = append(collapsed, strconv.Itoa(count)+"*"+typ)
		} else {
			collapsed = append(collapsed, typ)
		}
		i = j
	}
	return string(runes[:close+1]) + " " + strings.Join(collapsed, ", ") + " " + string(runes[end:])
}

// canonicaliseTupleOperator rewrites the deprecated `a, b: x, y` and
// `a, b = x, y` tuple bindings to the canonical walrus form `a, b := x, y`.
// A single name (`x: 1`) or a comma inside brackets is left alone.
func canonicaliseTupleOperator(text string) string {
	trimmed := strings.TrimSpace(text)
	// Pipes delimit function headers and sum variants; braces/angles start
	// object and dict literals. None of these is a tuple binding.
	if strings.ContainsAny(trimmed, "|{<") {
		return text
	}
	// `if A, B then x = y` is a wrapped condition whose body follows
	// `then`; the `=` is a plain assignment, not a tuple binding.
	if findTopLevelKeyword(trimmed, "then") >= 0 || findTopLevelKeyword(trimmed, "do") >= 0 {
		return text
	}
	for _, prefix := range []string{"struct ", "struct:", "enum ", "enum:", "contract ", "sum ", "@",
		"on ", "if ", "elif ", "else", "#if ", "loop ", "switch ", "guard ", "return ", "_:", "case "} {
		if strings.HasPrefix(trimmed, prefix) {
			return text
		}
	}
	runes := []rune(text)
	depth := 0
	sawComma := false
	for i, ch := range runes {
		switch ch {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				sawComma = true
			}
		case ':', '=':
			if depth != 0 || !sawComma {
				continue
			}
			if ch == ':' && i == len(runes)-1 {
				// A trailing colon is a case label or a declaration prefix
				// (`on A, B:` wrapped onto its own line), not `a, b := ...`.
				continue
			}
			if i > 0 && runes[i-1] == ':' {
				continue // the second colon of `::`
			}
			if i+1 < len(runes) && (runes[i+1] == '=' || runes[i+1] == ':') {
				continue // `:=` or `::`
			}
			if ch == ':' {
				// `name: Type` is a tuple target annotation, not an operator.
				j := i + 1
				for j < len(runes) && runes[j] == ' ' {
					j++
				}
				if j < len(runes) && (runes[j] == '_' || runes[j] >= 'a' && runes[j] <= 'z' || runes[j] >= 'A' && runes[j] <= 'Z') {
					continue
				}
			}
			if ch == '=' && i > 0 && strings.ContainsRune("!<>+-*/%", runes[i-1]) {
				continue
			}
			return string(runes[:i]) + " := " + strings.TrimLeft(string(runes[i+1:]), " ")
		}
	}
	return text
}

// canonicaliseTupleBinding rewrites the deprecated positional tuple type
// list `a, b :(int, string) = f()` into typed names with the canonical
// walrus: `a:int, b:string := f()`.
func canonicaliseTupleBinding(text string) string {
	if findTopLevelKeyword(strings.TrimSpace(text), "then") >= 0 ||
		findTopLevelKeyword(strings.TrimSpace(text), "do") >= 0 {
		return text
	}
	idx := -1
	for i := 0; i < len(text); i++ {
		if text[i] != ':' {
			continue
		}
		j := i + 1
		for j < len(text) && text[j] == ' ' {
			j++
		}
		if j < len(text) && text[j] == '(' {
			idx = i
			break
		}
	}
	if idx < 0 {
		return text
	}
	j := idx + 1
	for j < len(text) && text[j] == ' ' {
		j++
	}
	rest := text[j+1:]
	close := strings.IndexByte(rest, ')')
	if close < 0 {
		return text
	}
	after := strings.TrimSpace(rest[close+1:])
	if !strings.HasPrefix(after, "=") || strings.HasPrefix(after, "==") {
		return text
	}
	rhs := strings.TrimSpace(strings.TrimPrefix(after, "="))
	if rhs == "" {
		return text
	}
	names := splitTopLevel(strings.TrimSpace(text[:idx]), ',')
	types := splitTopLevel(strings.TrimSpace(rest[:close]), ',')
	if len(names) == 0 || len(names) != len(types) {
		return text
	}
	parts := make([]string, 0, len(names))
	for i, name := range names {
		name, typ := strings.TrimSpace(name), strings.TrimSpace(types[i])
		if name == "" || typ == "" || strings.ContainsAny(name, ":=()[]{}") {
			return text
		}
		parts = append(parts, name+":"+typ)
	}
	return strings.Join(parts, ", ") + " := " + rhs
}

// canonicaliseSignatureMarker rewrites the deprecated trailing `:` of a
// function/contract header into `do`, preserving inline-body spacing.
func canonicaliseSignatureMarker(text string) string {
	idx, length := signatureEndIndex(text)
	if idx < 0 || length != 1 {
		return text
	}
	runes := []rune(text)
	before, after := "", ""
	if idx > 0 && runes[idx-1] != ' ' {
		before = " "
	}
	if idx+1 < len(runes) && runes[idx+1] != ' ' {
		after = " "
	}
	return string(runes[:idx]) + before + "do" + after + string(runes[idx+1:])
}

// canonicaliseLambdaMarker rewrites `(params): expr` into `(params) do expr`
// when the parenthesized group sits in a value position.
func canonicaliseLambdaMarker(text string) string {
	runes := []rune(text)
	for i := 0; i < len(runes); i++ {
		if runes[i] != '(' {
			continue
		}
		prev := i - 1
		for prev >= 0 && runes[prev] == ' ' {
			prev--
		}
		if prev < 0 || (runes[prev] != '=' && runes[prev] != '(') {
			continue
		}
		depth := 0
		close := -1
		for j := i; j < len(runes); j++ {
			if runes[j] == '(' {
				depth++
			} else if runes[j] == ')' {
				depth--
				if depth == 0 {
					close = j
					break
				}
			}
		}
		if close < 0 || close+1 >= len(runes) || runes[close+1] != ':' {
			continue
		}
		rest := string(runes[close+2:])
		if strings.TrimSpace(rest) == "" {
			continue
		}
		return string(runes[:close+1]) + " do " + strings.TrimLeft(rest, " ")
	}
	return text
}

// beforeTupleWalrus reports whether pos is a type annotation on the left of
// a tuple binding's `:=`. Tuple types are written tight, like parameter types.
func beforeTupleWalrus(runes []rune, pos int) bool {
	depth := 0
	for i := pos + 1; i < len(runes); i++ {
		switch runes[i] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		case ':':
			if depth == 0 && i+1 < len(runes) && runes[i+1] == '=' {
				return true
			}
		}
	}
	return false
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
			// `??` is the ternary operator, not a comment (the tokenizer
			// checks for it first too).
			if i+1 < len(runes) && runes[i+1] == '?' {
				i++
				continue
			}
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
var objectFieldShorthand = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)[[:space:]]*:[[:space:]]*([A-Za-z_][A-Za-z0-9_]*)$`)

func shortenObjectFieldProp(prop string) string {
	core := strings.TrimSpace(prop)
	m := objectFieldShorthand.FindStringSubmatch(core)
	if m == nil || m[1] != m[2] {
		return prop
	}
	return m[1]
}

// shortenObjectFields rewrites `Point{x: x, y: y}` to `Point{x, y}` when the
// field name and the value are the same identifier.
func shortenObjectFields(lines []*fLine) []*fLine {
	inLiteral := literalContinuations(lines)
	for i, line := range lines {
		if line.blank || line.closer {
			continue
		}
		text := line.text
		spans := lineLiterals(text)
		if len(spans) > 0 {
			for s := len(spans) - 1; s >= 0; s-- {
				span := spans[s]
				if span.open != '{' {
					continue // dict keys are not struct fields
				}
				props := splitTopLevel(text[span.start+1:span.end], ',')
				for j, prop := range props {
					props[j] = strings.TrimSpace(shortenObjectFieldProp(prop))
				}
				text = text[:span.start+1] + strings.Join(props, ", ") + text[span.end:]
			}
		} else if inLiteral[i] {
			// One property of a literal already spanning several lines.
			trimmed := strings.TrimSpace(text)
			comma := ""
			if strings.HasSuffix(trimmed, ",") {
				trimmed, comma = strings.TrimSuffix(trimmed, ","), ","
			}
			if m := objectFieldShorthand.FindStringSubmatch(trimmed); m != nil && m[1] == m[2] {
				text = strings.Repeat(" ", len(text)-len(strings.TrimLeft(text, " "))) + m[1] + comma
			}
		}
		line.text = text
	}
	return lines
}

// stripEmptyBodyMarker removes `do` from a function header whose body is
// empty, since the closing `$` already says everything there is to say.
// Both `@ f || void do $` and a header followed by a lone `$` are covered.
func stripEmptyBodyMarker(lines []*fLine) []*fLine {
	for i, line := range lines {
		if line.blank || !strings.HasPrefix(strings.TrimSpace(line.text), "@") {
			continue
		}
		text := strings.TrimRight(line.text, " ")
		if !strings.HasSuffix(text, " do") {
			continue
		}
		if !line.selfClosing && !(i+1 < len(lines) && lines[i+1].closer) {
			continue
		}
		// Only void (explicit or implicit) bodies may drop the marker. A
		// declared return type promises values, so keep `do` as a visible
		// signal that the empty body is a stub.
		end := len(text) - len(" do")
		bar := strings.LastIndexByte(text[:end], '|')
		if bar < 0 || bar >= end {
			continue
		}
		ret := strings.TrimSpace(text[bar+1 : end])
		if ret != "" && ret != "void" {
			continue
		}
		lines[i].text = strings.TrimSuffix(text, " do")
	}
	return lines
}

// literalContinuations marks lines that start inside a still-open object or
// dict literal. Their indentation comes from the source, not the block stack,
// so a literal expanded over several lines stays stable when formatted again.
func literalContinuations(lines []*fLine) []bool {
	res := make([]bool, len(lines))
	var stack []byte
	inString := byte(0)
	for li, line := range lines {
		res[li] = len(stack) > 0
		// Comments are prose, not code: an apostrophe ("container's") or an
		// unbalanced bracket in a `?` comment must not leak into the literal
		// stack and mark the following code lines as continuations.
		text, _ := splitComment(line.text)
		for i := 0; i < len(text); i++ {
			ch := text[i]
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
			if ch == '"' || ch == '`' || ch == '\'' {
				inString = ch
				continue
			}
			switch ch {
			case '(', '[', '{':
				var expected byte
				switch ch {
				case '(':
					expected = ')'
				case '[':
					expected = ']'
				case '{':
					expected = '}'
				}
				stack = append(stack, expected)
			case '<':
				j := i - 1
				for j >= 0 && text[j] == ' ' {
					j--
				}
				if j >= 0 && strings.ContainsRune("=(,[?:", rune(text[j])) {
					stack = append(stack, '>')
				}
			case ')', ']', '}', '>':
				if len(stack) > 0 && stack[len(stack)-1] == ch {
					stack = stack[:len(stack)-1]
				}
			}
		}
	}
	return res
}

func assignIndent(lines []*fLine) {
	var stack []fFrame
	// lastClosed remembers the block popped by the previous `$`. A branch
	// line immediately after it (allowing blank/comment lines) may continue
	// that same if/elif or when/else chain instead of belonging to an outer
	// construct. This matters for the per-branch `$` spelling used by Atoy:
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

	inLiteral := literalContinuations(lines)
	for idx, line := range lines {
		if line.blank {
			continue
		}
		if inLiteral[idx] {
			line.indent = line.sourceIndent
			continue
		}
		if line.keepIndent {
			line.indent = line.fixedIndent
			// A wrapped signature's last continuation still carries the body
			// marker; keep its assigned indent but open the block it declares.
			if !line.selfClosing && opensBlock(strings.TrimSpace(line.text)) {
				stack = append(stack, fFrame{kind: frameBlock, sourceIndent: line.sourceIndent})
			}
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

// splitInlineBranches moves the `elif`/`else` arms of an inline if-chain onto
// their own lines:
//
//	if a then f() elif b then g() else h() $
//
// becomes three lines. Newlines are whitespace to the parser, so this cannot
// change what the program means; it lets assignIndent treat each arm as a
// branch, which is what keeps the canonical `elif`-on-its-own-line style.
func splitInlineBranches(lines []*fLine) []*fLine {
	out := make([]*fLine, 0, len(lines))
	for _, line := range lines {
		if line.blank || line.closer || line.keepIndent {
			out = append(out, line)
			continue
		}
		code, comment := splitComment(line.text)
		trimmed := strings.TrimSpace(code)
		if !startsIfChain(trimmed) {
			out = append(out, line)
			continue
		}
		parts := splitAtInlineBranches(code)
		if len(parts) < 2 {
			out = append(out, line)
			continue
		}
		if comment != "" {
			parts[len(parts)-1] = strings.TrimSpace(parts[len(parts)-1]) + " " + comment
		}
		last := -1
		for _, part := range parts {
			text := strings.TrimSpace(part)
			if text == "" {
				continue
			}
			out = append(out, &fLine{text: text, sourceIndent: line.sourceIndent})
			last = len(out) - 1
		}
		if last >= 0 {
			out[last].selfClosing = line.selfClosing
		}
	}
	return out
}

// startsIfChain reports whether a line begins an if-chain arm whose later
// `elif`/`else` arms can be split onto their own lines.
func startsIfChain(trimmed string) bool {
	for _, prefix := range []string{"if ", "if(", "elif ", "elif(", "#if ", "#if("} {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

// splitAtInlineBranches cuts an if-chain at top-level `elif` / `else` words.
// Pipes, brackets and string literals are skipped so a branch keyword inside
// an argument or a string is not mistaken for an arm separator.
func splitAtInlineBranches(text string) []string {
	var cuts []int
	inString := byte(0)
	depth := 0
	seenThen := false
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
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		}
		if depth != 0 {
			continue
		}
		if keywordAt(text, i, "then") {
			seenThen = true
			i += len("then") - 1
			continue
		}
		if !seenThen {
			continue
		}
		if keywordAt(text, i, "elif") || keywordAt(text, i, "else") {
			cuts = append(cuts, i)
			if keywordAt(text, i, "else") {
				i += len("else") - 1
			} else {
				i += len("elif") - 1
			}
		}
	}
	if len(cuts) == 0 {
		return []string{text}
	}
	parts := make([]string, 0, len(cuts)+1)
	start := 0
	for _, cut := range cuts {
		parts = append(parts, strings.TrimSpace(text[start:cut]))
		start = cut
	}
	parts = append(parts, strings.TrimSpace(text[start:]))
	return parts
}

// keywordAt reports whether word starts at byte i with word boundaries on both
// sides.
func keywordAt(text string, i int, word string) bool {
	if i < 0 || i+len(word) > len(text) || text[i:i+len(word)] != word {
		return false
	}
	if i > 0 && isWordRune(rune(text[i-1])) {
		return false
	}
	if i+len(word) < len(text) && isWordRune(rune(text[i+len(word)])) {
		return false
	}
	return true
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
	return strings.HasPrefix(trimmed, "#if ") || strings.HasPrefix(trimmed, "#if(")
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
		return endsWithSignatureMarker(trimmed)
	}
	// Contract method default body: `note || string:` opens a block.
	if isContractMethodHeader(trimmed) {
		return true
	}
	// `sum Name:` opens a sum declaration block; a variable named
	// `sum` (`sum += x`) must not. Require the declaration shape.
	if strings.HasPrefix(trimmed, "sum ") {
		rest := strings.TrimSpace(trimmed[len("sum "):])
		i := 0
		for i < len(rest) && (rest[i] == '_' || (rest[i] >= 'a' && rest[i] <= 'z') || (rest[i] >= 'A' && rest[i] <= 'Z') || (rest[i] >= '0' && rest[i] <= '9')) {
			i++
		}
		if i > 0 {
			after := strings.TrimSpace(rest[i:])
			if strings.HasPrefix(after, ":") && !strings.HasPrefix(after, "::") {
				if strings.TrimSpace(after[1:]) == "" {
					return true
				}
				// Inline variants on the declaration line: complete.
				return false
			}
		}
	}
	for _, keyword := range []string{"struct ", "struct:", "enum ", "enum:", "type ", "#if ", "contract "} {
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
	if hasKeywordOutsideStrings(trimmed, "then") {
		return true
	}
	if idx := lastTopLevelKeywordIndexOutsideStrings(trimmed, "do"); idx >= 0 && !isLambdaBodyDo(trimmed, idx) {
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

// endsWithSignatureMarker reports whether a function header ends with the
// token that introduces its body: the canonical `do` or the deprecated `:`.
func endsWithSignatureMarker(text string) bool {
	idx, length := signatureEndIndex(text)
	return idx >= 0 && idx+length == len([]rune(strings.TrimRight(text, " ")))
}

// isContractMethodHeader reports whether a line is a contract method
// signature with a default body: `name |params| ret:` (or `... ret do`).
// It must not be a normal declaration (`x: fn|...| = ...`).
func isContractMethodHeader(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" || strings.HasPrefix(t, "@") || !endsWithSignatureMarker(t) {
		return false
	}
	if strings.Count(t, "|") < 2 {
		return false
	}
	// A variable declaration/assignment has `=` before the signature marker.
	if end, _ := signatureEndIndex(t); strings.Contains(t, "=") && strings.Index(t, "=") < end {
		return false
	}
	return true
}

// signatureEndIndex returns the rune index and length of the token that ends
// a function header: `do` (length 2) or the deprecated `:` (length 1).
// Markers inside strings, parameter lists, function-type `fn|...|` pipes and
// the `::` declaration marker are skipped. The second return value is 0 when
// no marker is found.
func signatureEndIndex(text string) (int, int) {
	runes := []rune(text)
	close := signatureClosePipeIndex(text)
	if close < 0 {
		return -1, 0
	}
	fnDepth := 0
	inString := rune(0)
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
				return i, 1
			}
		case 'd':
			if fnDepth == 0 && i+1 < len(runes) && runes[i+1] == 'o' &&
				(i == 0 || !isWordRune(runes[i-1])) &&
				(i+2 == len(runes) || !isWordRune(runes[i+2])) {
				return i, 2
			}
		}
	}
	return -1, 0
}

// signatureColonIndex returns the index of the deprecated colon that ends a
// function header, or -1 when the header uses `do`.
func signatureColonIndex(text string) int {
	idx, length := signatureEndIndex(text)
	if length == 1 {
		return idx
	}
	return -1
}

// signatureClosePipeIndex returns the rune index of the bar closing a
// function's parameter list, or -1 when there is none.
func signatureClosePipeIndex(text string) int {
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
	return close
}

// signatureOpenPipeIndex returns the rune index of the bar opening a
// function/contract parameter list, or -1.
func signatureOpenPipeIndex(text string) int {
	runes := []rune(text)
	inString := rune(0)
	paren, bracket, brace := 0, 0, 0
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
				return i
			}
		}
	}
	return -1
}

// splitSignatureParams splits a parameter list at commas that are outside
// brackets and outside `fn|...|` function types.
func splitSignatureParams(text string) []string {
	var parts []string
	start := 0
	paren, bracket, brace := 0, 0, 0
	fnDepth := 0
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
		case '|':
			if paren == 0 && bracket == 0 && brace == 0 {
				if fnDepth > 0 {
					fnDepth--
				} else if previousWordIsFnBytes(text, i) {
					fnDepth++
				}
			}
		case ',':
			if paren == 0 && bracket == 0 && brace == 0 && fnDepth == 0 {
				parts = append(parts, text[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, text[start:])
	return parts
}

func previousWordIsFnBytes(text string, pipe int) bool {
	j := pipe - 1
	for j >= 0 && (text[j] == ' ' || text[j] == '\t') {
		j--
	}
	if j < 1 {
		return false
	}
	return text[j-1] == 'f' && text[j] == 'n' && (j-2 < 0 || !isWordByte(text[j-2]))
}

// topLevelSignaturePipes counts the declaration's parameter pipes on a line,
// ignoring pipes inside strings, brackets and fn|...| function types. One pipe
// means an unclosed parameter list (the signature wraps onto later lines).
func topLevelSignaturePipes(line string) int {
	runes := []rune(line)
	inString := rune(0)
	depth, fnDepth, count := 0, 0, 0
	for i, ch := range runes {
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
		case '(', '[':
			depth++
		case ')', ']':
			if depth > 0 {
				depth--
			}
		case '|':
			if depth > 0 {
				continue
			}
			if fnDepth > 0 {
				fnDepth--
				continue
			}
			if previousWordIsFn(runes, i) {
				fnDepth++
				continue
			}
			count++
		}
	}
	return count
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

// isLambdaBodyDo reports whether the top-level `do` at rune index idx
// introduces a lambda body rather than a block. A lambda value is always
// written after an initializer: `f: fn|int| -> int = (x) do x + 1`.
func isLambdaBodyDo(text string, idx int) bool {
	code, _ := splitComment(text)
	runes := []rune(code)
	for i := 0; i < idx && i < len(runes); i++ {
		if isAssignmentEquals(runes, i) {
			return true
		}
	}
	return false
}

// isAssignmentEquals reports whether the '=' at i is an assignment operator
// rather than part of a comparison or compound operator. `<=`, `>=`, `==`,
// `!=`, `+=` etc. must not make a `do` look like a lambda body: a condition
// loop such as `loop while n <= 999 do` still opens an indented block.
func isAssignmentEquals(runes []rune, i int) bool {
	if i < 0 || i >= len(runes) || runes[i] != '=' {
		return false
	}
	if i+1 < len(runes) && runes[i+1] == '=' {
		return false
	}
	if i > 0 && strings.ContainsRune("=!<>+-*/%&|^", runes[i-1]) {
		return false
	}
	return true
}

// hasTopLevelKeywordOutsideStrings is like hasKeywordOutsideStrings, but it
// ignores occurrences inside parentheses or brackets. A lambda's `do` in call
// arguments (`map((x:int) do x * 2)`) is not a block opener.
func hasTopLevelKeywordOutsideStrings(text, word string) bool {
	return lastTopLevelKeywordIndexOutsideStrings(text, word) >= 0
}

func lastTopLevelKeywordIndexOutsideStrings(text, word string) int {
	code, _ := splitComment(text)
	runes := []rune(code)
	wordRunes := []rune(word)
	inString := rune(0)
	depth := 0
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
		case '(', '[':
			depth++
			continue
		case ')', ']':
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth != 0 || string(runes[i:i+len(wordRunes)]) != word {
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
		if body.blank || body.closer || body.rawText != "" || body.indent != line.indent+1 ||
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
			if bodyIdx < len(lines) && !lines[bodyIdx].blank && !lines[bodyIdx].closer &&
				lines[bodyIdx].rawText == "" {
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
		// One-line function bodies are fine for void and implicit-void
		// functions too (`@ f || do print(x) $`), so only the width limit
		// decides whether the body joins the header.
		return true
	}
	if isContractMethodHeader(trimmed) {
		return false
	}
	for _, keyword := range []string{"struct ", "struct:", "enum ", "enum:", "type ", "switch ", "on ", "#if ", "contract ", "sum "} {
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
	if isLoopHeader(header) || strings.HasPrefix(strings.TrimSpace(header), "@") {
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
	end, _ := signatureEndIndex(header)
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
		if idx, length := signatureEndIndex(trimmed); idx >= 0 {
			runes := []rune(trimmed)
			return strings.TrimSpace(string(runes[:idx+length])), strings.TrimSpace(string(runes[idx+length:]))
		}
		return trimmed, ""
	}

	if idx := lastKeywordIndexOutsideStrings(trimmed, "then"); idx >= 0 {
		runes := []rune(trimmed)
		return strings.TrimSpace(string(runes[:idx+len("then")])), strings.TrimSpace(string(runes[idx+len("then"):]))
	}
	if idx := lastTopLevelKeywordIndexOutsideStrings(trimmed, "do"); idx >= 0 && !isLambdaBodyDo(trimmed, idx) {
		runes := []rune(trimmed)
		return strings.TrimSpace(string(runes[:idx+len("do")])), strings.TrimSpace(string(runes[idx+len("do"):]))
	}
	if strings.HasPrefix(trimmed, "else ") {
		return "else", strings.TrimSpace(trimmed[len("else"):])
	}
	return trimmed, ""
}

const (
	// literalMaxProps is the property count past which an object/dict
	// literal is written one property per line.
	literalMaxProps = 6
	// literalMaxWidth is the line width past which a literal is expanded.
	literalMaxWidth = 120
	// callMaxWidth is the line width past which a call/array is wrapped.
	callMaxWidth = 120
)

type literalSpan struct {
	start, end  int
	open, close byte
	props       []string
}

// matchingDelimiter returns the index of the delimiter closing the one at
// start, tracking nested brackets and string literals.
func matchingDelimiter(text string, start int, open, close byte) int {
	stack := []byte{close}
	inString := byte(0)
	for i := start + 1; i < len(text); i++ {
		ch := text[i]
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
		if ch == '"' || ch == '`' || ch == '\'' {
			inString = ch
			continue
		}
		switch ch {
		case '(', '[', '{', '<':
			var expected byte
			switch ch {
			case '(':
				expected = ')'
			case '[':
				expected = ']'
			case '{':
				expected = '}'
			case '<':
				expected = '>'
			}
			stack = append(stack, expected)
		case ')', ']', '}', '>':
			if len(stack) > 0 && stack[len(stack)-1] == ch {
				stack = stack[:len(stack)-1]
				if len(stack) == 0 {
					return i
				}
			}
		}
	}
	return -1
}

// lineLiterals finds the top-level object (`{...}`) and dict (`<...>`)
// literals on a line, in source order.
func lineLiterals(text string) []literalSpan {
	var spans []literalSpan
	inString := byte(0)
	for i := 0; i < len(text); i++ {
		ch := text[i]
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
		if ch == '"' || ch == '`' || ch == '\'' {
			inString = ch
			continue
		}
		var close byte
		if ch == '{' {
			close = '}'
		} else if ch == '<' {
			// `<` is also a comparison and a type bracket. Only treat it as
			// a dict literal in value position.
			j := i - 1
			for j >= 0 && text[j] == ' ' {
				j--
			}
			if j < 0 || !strings.ContainsRune("=(,[?:", rune(text[j])) {
				continue
			}
			close = '>'
		} else {
			continue
		}
		end := matchingDelimiter(text, i, ch, close)
		if end < 0 {
			continue
		}
		props := splitTopLevel(strings.TrimSpace(text[i+1:end]), ',')
		kept := make([]string, 0, len(props))
		for _, prop := range props {
			if strings.TrimSpace(prop) != "" {
				kept = append(kept, strings.TrimSpace(prop))
			}
		}
		spans = append(spans, literalSpan{
			start: i, end: end, open: ch, close: close, props: kept,
		})
		i = end // nested literals stay part of their parent
	}
	return spans
}

// expandWideLiterals writes object and dict literals with many properties (or
// on an over-long line) one property per line. Nested literals are expanded
// recursively, so a long return of several literals stays readable.
func expandWideLiterals(lines []*fLine, options FormatOptions) []*fLine {
	out := make([]*fLine, 0, len(lines))
	for _, line := range lines {
		out = append(out, expandLineLiterals(line, options, 0, false)...)
	}
	return out
}

// findUnclosedLiteral reports the first object/dict literal on the line whose
// closing delimiter is not on that line.
func findUnclosedLiteral(code string) (start int, open, close byte) {
	inString := byte(0)
	for i := 0; i < len(code); i++ {
		ch := code[i]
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
		if ch == '"' || ch == '`' || ch == '\'' {
			inString = ch
			continue
		}
		var cl byte
		if ch == '{' {
			cl = '}'
		} else if ch == '<' {
			j := i - 1
			for j >= 0 && code[j] == ' ' {
				j--
			}
			if j < 0 || !strings.ContainsRune("=(,[?:", rune(code[j])) {
				continue
			}
			cl = '>'
		} else {
			continue
		}
		if matchingDelimiter(code, i, ch, cl) < 0 {
			return i, ch, cl
		}
	}
	return -1, 0, 0
}

// mergeMultilineLiteral joins a literal spanning several lines into one
// logical line, so the normal expansion pass can rewrite it canonically.
func mergeMultilineLiteral(lines []*fLine, startLine, start int, open, close byte) (*fLine, int, bool) {
	stack := []byte{close}
	inString := byte(0)
	innerParts := []string{}
	prefix := lines[startLine].text[:start]
	for li := startLine; li < len(lines); li++ {
		text := lines[li].text
		begin := 0
		if li == startLine {
			begin = start + 1
		}
		partEnd := len(text)
		for i := begin; i < len(text); i++ {
			ch := text[i]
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
			if ch == '"' || ch == '`' || ch == '\'' {
				inString = ch
				continue
			}
			switch ch {
			case '(', '[', '{', '<':
				var expected byte
				switch ch {
				case '(':
					expected = ')'
				case '[':
					expected = ']'
				case '{':
					expected = '}'
				case '<':
					expected = '>'
				}
				stack = append(stack, expected)
			case ')', ']', '}', '>':
				if len(stack) > 0 && stack[len(stack)-1] == ch {
					stack = stack[:len(stack)-1]
					if len(stack) == 0 {
						innerParts = append(innerParts, text[begin:i])
						merged := prefix + string(open) +
							strings.Join(cleanLiteralProps(strings.Join(innerParts, " ")), ", ") +
							string(close) + text[i+1:]
						return &fLine{
							text: merged, indent: lines[startLine].indent,
							selfClosing: lines[li].selfClosing, closer: lines[li].closer,
						}, li, true
					}
				}
			}
		}
		innerParts = append(innerParts, text[begin:partEnd])
	}
	return nil, -1, false
}

func cleanLiteralProps(inner string) []string {
	raw := splitTopLevel(strings.TrimSpace(inner), ',')
	props := make([]string, 0, len(raw))
	for _, prop := range raw {
		if strings.TrimSpace(prop) != "" {
			props = append(props, strings.TrimSpace(prop))
		}
	}
	return props
}

// normaliseMultilineLiterals canonicalizes literals that were already written
// across lines, instead of leaving their ad-hoc indentation untouched.
func normaliseMultilineLiterals(lines []*fLine) []*fLine {
	out := make([]*fLine, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if line.blank || line.closer {
			out = append(out, line)
			continue
		}
		code, _ := splitComment(line.text)
		if strings.Contains(code, " then ") {
			out = append(out, line)
			continue
		}
		start, open, close := findUnclosedLiteral(code)
		if start < 0 {
			out = append(out, line)
			continue
		}
		merged, endLine, ok := mergeMultilineLiteral(lines, i, start, open, close)
		if !ok {
			out = append(out, line)
			continue
		}
		out = append(out, expandLineLiterals(merged, DefaultFormatOptions(), 0, true)...)
		i = endLine
	}
	return out
}

func expandLineLiterals(line *fLine, options FormatOptions, depth int, force bool) []*fLine {
	if line.blank || line.closer || depth > 8 {
		return []*fLine{line}
	}
	code, comment := splitComment(line.text)
	// An inline `if ... then body $` already carries its own `$`; expanding
	// its literal would split the body across lines and break that shape.
	if strings.Contains(code, " then ") {
		return []*fLine{line}
	}
	spans := lineLiterals(code)
	if len(spans) == 0 {
		return []*fLine{line}
	}
	wide := renderedWidth(code, line.indent, options) > literalMaxWidth
	for _, span := range spans {
		if len(span.props) > literalMaxProps {
			wide = true
		}
	}
	if !wide && !force {
		return []*fLine{line}
	}

	// Expand every literal on the line once any of them is wide, so a
	// multi-value return doesn't mix one-line and multi-line literals.
	out := make([]*fLine, 0, len(spans)*4)
	cursor := 0
	for _, span := range spans {
		prefix := code[cursor:span.start]
		openText := prefix + string(span.open)
		if len(out) == 0 {
			out = append(out, &fLine{text: openText, indent: line.indent})
		} else {
			out[len(out)-1].text += openText
		}
		for _, prop := range span.props {
			out = append(out, &fLine{
				text: prop + ",", indent: line.indent + 1,
				fixedIndent: line.indent + 1, keepIndent: true,
			})
		}
		out = append(out, &fLine{text: string(span.close), indent: line.indent})
		cursor = span.end + 1
	}
	if suffix := code[cursor:]; suffix != "" && len(out) > 0 {
		out[len(out)-1].text += suffix
	}
	if comment != "" && len(out) > 0 {
		out[len(out)-1].text += " " + comment
	}
	if len(out) > 0 {
		out[len(out)-1].selfClosing = line.selfClosing
	}
	return out
}

// firstWideCall finds the first call `(...)` or array literal `[...]` on a
// long line that should be split at its top-level commas.
func firstWideCall(text string, maxWidth int) (start, end int, open, close byte, parts []string) {
	if len([]rune(text)) <= maxWidth {
		return -1, -1, 0, 0, nil
	}
	inString := byte(0)
	for i := 0; i < len(text); i++ {
		ch := text[i]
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
		if ch == '"' || ch == '`' || ch == '\'' {
			inString = ch
			continue
		}
		var cl byte
		if ch == '(' || ch == '[' {
			j := i - 1
			for j >= 0 && text[j] == ' ' {
				j--
			}
			prevIsCallee := j >= 0 && (isWordByte(text[j]) || text[j] == ')' || text[j] == ']')
			prevIsValue := j >= 0 && strings.ContainsRune("=,:[?", rune(text[j]))
			if !prevIsCallee && !(ch == '[' && prevIsValue) {
				continue
			}
			cl = ')'
			if ch == '[' {
				cl = ']'
			}
			end = matchingDelimiter(text, i, ch, cl)
			if end < 0 || end == i+1 {
				continue
			}
			parts = splitTopLevel(text[i+1:end], ',')
			kept := make([]string, 0, len(parts))
			for _, part := range parts {
				if strings.TrimSpace(part) != "" {
					kept = append(kept, strings.TrimSpace(part))
				}
			}
			if len(kept) < 2 {
				continue
			}
			return i, end, ch, cl, kept
		}
	}
	return -1, -1, 0, 0, nil
}

func isWordByte(ch byte) bool {
	return ch == '_' || ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9'
}

// expandWideCalls writes long call arguments one per line, using the
// parser's trailing-comma continuation rule.
func expandWideCalls(lines []*fLine, options FormatOptions) []*fLine {
	out := make([]*fLine, 0, len(lines))
	for _, line := range lines {
		if line.blank || line.closer {
			out = append(out, line)
			continue
		}
		code, comment := splitComment(line.text)
		if strings.Contains(code, " then ") {
			out = append(out, line)
			continue
		}
		start, end, open, close, parts := firstWideCall(code, callMaxWidth-line.indent*len(options.Indent))
		if start < 0 {
			out = append(out, line)
			continue
		}
		prefix := code[:start]
		suffix := code[end+1:]
		out = append(out, &fLine{text: prefix + string(open), indent: line.indent})

		// Pack as many arguments as fit on each continuation line instead
		// of spending one line per argument. The last group gets no trailing
		// comma: `f(x is 1,)` makes the parser read the comma as an is-list
		// separator ("expected a value after ',' in the match list").
		width := callMaxWidth - (line.indent+1)*len(options.Indent)
		if width < 20 {
			width = 20
		}
		var groups [][]string
		group := make([]string, 0, 4)
		for _, part := range parts {
			candidate := strings.Join(append(append([]string(nil), group...), part), ", ")
			if len([]rune(candidate))+1 > width && len(group) > 0 {
				groups = append(groups, group)
				group = nil
				candidate = part
			}
			group = append(group, part)
		}
		if len(group) > 0 {
			groups = append(groups, group)
		}
		for gi, g := range groups {
			text := strings.Join(g, ", ")
			if gi < len(groups)-1 {
				text += ","
			}
			out = append(out, &fLine{
				text: text, indent: line.indent + 1,
				fixedIndent: line.indent + 1, keepIndent: true,
			})
		}

		last := &fLine{text: string(close) + suffix, indent: line.indent, selfClosing: line.selfClosing}
		if comment != "" {
			last.text += " " + comment
		}
		out = append(out, last)
	}
	return out
}

// expandWideSignatures wraps a function declaration whose parameter pipe makes
// the line wider than MaxWidth. The break is made on a top-level comma, so a
// grouped parameter such as `(a, b):T` stays together on one continuation
// line. The parser accepts newlines inside `|...|`, so the result round-trips.
func expandWideSignatures(lines []*fLine, options FormatOptions) []*fLine {
	out := make([]*fLine, 0, len(lines))
	for _, line := range lines {
		if line.blank || line.closer || line.keepIndent {
			out = append(out, line)
			continue
		}
		code, comment := splitComment(line.text)
		trimmed := strings.TrimSpace(code)
		// @ functions and contract method signatures share the same
		// `name |params| ret` shape. Function-typed parameters (`fn|...|`)
		// are kept intact by splitSignatureParams.
		if !strings.HasPrefix(trimmed, "@") && !isContractSignature(trimmed) {
			out = append(out, line)
			continue
		}
		total := len([]rune(code)) + line.indent*len(options.Indent)
		if comment != "" {
			total += 1 + len([]rune(comment))
		}
		if total <= options.MaxWidth {
			out = append(out, line)
			continue
		}
		open := signatureOpenPipeIndex(code)
		close := signatureClosePipeIndex(code)
		if open < 0 || close <= open+1 {
			out = append(out, line)
			continue
		}
		parts := splitSignatureParams(code[open+1 : close])
		// A single grouped parameter can itself be wider than a line
		// (`(a, b, ...):array[string]`). Split its names into subparts; the
		// packer joins them with commas exactly as the group spelling does.
		groupBudget := options.MaxWidth - (line.indent+1)*len(options.Indent) - 8
		if groupBudget < 20 {
			groupBudget = 20
		}
		expanded := make([]string, 0, len(parts))
		for _, part := range parts {
			part = strings.TrimSpace(part)
			expanded = append(expanded, splitLongGroupedPart(part, groupBudget)...)
		}
		parts = expanded
		if len(parts) < 2 {
			out = append(out, line)
			continue
		}
		prefix, suffix := code[:open+1], code[close:]

		// Reserve room for the closing pipe and body marker, which only the
		// last group carries.
		suffixWidth := len([]rune(suffix))
		firstBudget := options.MaxWidth - line.indent*len(options.Indent) - len([]rune(prefix)) - suffixWidth
		contBudget := options.MaxWidth - (line.indent+1)*len(options.Indent) - suffixWidth
		if firstBudget < 20 {
			firstBudget = 20
		}
		if contBudget < 20 {
			contBudget = 20
		}
		groups := make([][]string, 0, 2)
		cur := []string{}
		curLen, budget := 0, firstBudget
		for _, part := range parts {
			add := len([]rune(part))
			if len(cur) > 0 {
				add += 2 // ", "
			}
			if len(cur) > 0 && curLen+add > budget {
				groups = append(groups, cur)
				cur, curLen, budget = nil, 0, contBudget
				add = len([]rune(part))
			}
			cur = append(cur, part)
			curLen += add
		}
		if len(cur) > 0 {
			groups = append(groups, cur)
		}
		if len(groups) < 2 {
			out = append(out, line)
			continue
		}
		for i, group := range groups {
			text := strings.Join(group, ", ")
			if i == 0 {
				text = prefix + text
			}
			if i < len(groups)-1 {
				text += ","
			} else {
				text += suffix
				if comment != "" {
					text += " " + comment
				}
			}
			wrapped := &fLine{text: text, indent: line.indent, selfClosing: line.selfClosing}
			if i > 0 {
				wrapped.indent = line.indent + 1
				// Keep each continuation at its assigned level: later passes
				// must not re-indent or re-wrap it.
				wrapped.keepIndent = true
				wrapped.fixedIndent = wrapped.indent
			}
			out = append(out, wrapped)
		}
	}
	return out
}

// splitLongGroupedPart splits `(a, b, c): T` into ["(a", "b", "c): T"] when
// the group alone is wider than budget. The parser accepts newlines inside a
// grouped parameter list, so the packer can break between the subparts.
func splitLongGroupedPart(part string, budget int) []string {
	if len([]rune(part)) <= budget || !strings.HasPrefix(part, "(") {
		return []string{part}
	}
	close := matchingParen(part, 0)
	if close < 0 {
		return []string{part}
	}
	names := splitTopLevel(part[1:close], ',')
	if len(names) < 2 {
		return []string{part}
	}
	out := make([]string, 0, len(names))
	for i, name := range names {
		name = strings.TrimSpace(name)
		if i == 0 {
			name = "(" + name
		}
		if i == len(names)-1 {
			name += part[close:]
		}
		out = append(out, name)
	}
	return out
}

// expandWideStringAssignments wraps an over-long string declaration. Ahoy
// tokenizes line by line, so a quoted literal cannot span physical lines and
// multi-line expressions are not accepted either. The only way to keep the
// exact string value while staying within MaxWidth is to build it with `+=`
// statements, split at the literal's own `\n` boundaries:
//
//	body: "line one\nline two\n"
//
// becomes
//
//	body: "line one\n"
//	body += "line two\n"
//
// Only simple assignments to an identifier are rewritten; anything else is
// left alone rather than risk changing the program's meaning.
func expandWideStringAssignments(lines []*fLine, options FormatOptions) []*fLine {
	out := make([]*fLine, 0, len(lines))
	for _, line := range lines {
		if line.blank || line.closer || line.selfClosing || line.keepIndent {
			out = append(out, line)
			continue
		}
		code, comment := splitComment(line.text)
		if len([]rune(code))+line.indent*len(options.Indent) <= options.MaxWidth {
			out = append(out, line)
			continue
		}
		q := strings.IndexByte(code, '"')
		if q <= 0 || !strings.HasSuffix(code, "\"") ||
			(q > 1 && code[q-1] == 'f' && !isWordByte(code[q-2])) {
			// f-strings and literals followed by other code cannot be split.
			out = append(out, line)
			continue
		}
		inner := code[q+1 : len(code)-1]
		chunks := splitStringAtNewlines(inner)
		if len(chunks) < 2 {
			out = append(out, line)
			continue
		}
		lhs := strings.TrimSpace(code[:q])
		name := lhs
		if i := strings.IndexByte(lhs, ':'); i >= 0 {
			name = strings.TrimSpace(lhs[:i])
		}
		eq := strings.IndexByte(lhs, '=')
		if eq >= 0 {
			name = strings.TrimSpace(lhs[:eq])
		}
		if !isFormatIdentifier(name) {
			out = append(out, line)
			continue
		}
		firstPrefix := strings.TrimSuffix(lhs, ":") + ": "
		if eq >= 0 {
			firstPrefix = strings.TrimSpace(lhs[:eq+1]) + " "
		}

		width := options.MaxWidth - line.indent*len(options.Indent)
		if width < 20 {
			width = 20
		}
		grouped := make([]string, 0, 2)
		cur := ""
		flush := func() {
			if cur != "" {
				grouped = append(grouped, cur)
				cur = ""
			}
		}
		for _, chunk := range chunks {
			candidate := cur + chunk
			lineLen := len([]rune(name + " += \"" + candidate + "\""))
			if cur != "" && lineLen > width {
				flush()
				candidate = chunk
			}
			cur = candidate
		}
		flush()
		if len(grouped) < 2 {
			out = append(out, line)
			continue
		}
		for i, group := range grouped {
			text := name + " += \"" + group + "\""
			if i == 0 {
				text = firstPrefix + "\"" + group + "\""
			}
			if i == len(grouped)-1 && comment != "" {
				text += " " + comment
			}
			out = append(out, &fLine{text: text, indent: line.indent, sourceIndent: line.sourceIndent})
		}
	}
	return out
}

// splitStringAtNewlines splits a quoted string's source text after each real
// `\n` escape. Escaped backslashes (`\\n`) are left alone.
func splitStringAtNewlines(inner string) []string {
	var chunks []string
	start := 0
	for i := 0; i < len(inner); i++ {
		if inner[i] != '\\' {
			continue
		}
		if i+1 < len(inner) && inner[i+1] == 'n' {
			chunks = append(chunks, inner[start:i+2])
			start = i + 2
			i++
			continue
		}
		i++ // skip the escaped character
	}
	if start < len(inner) {
		chunks = append(chunks, inner[start:])
	}
	return chunks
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
		if line.rawText != "" {
			// A block-comment line is preserved verbatim, including its own
			// indentation; adding line.indent would double it.
			b.WriteString(strings.TrimRight(line.rawText, " "))
		} else {
			b.WriteString(strings.Repeat(indent, line.indent))
			b.WriteString(strings.TrimRight(line.text, " "))
		}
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
		rendered = append(rendered, formatParamGroupText(group, true))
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

func formatParamGroupText(group formatParamGroup, tight bool) string {
	if len(group.names) > 1 {
		return formatGroupedNames(group.names, group.defaults, group.typ, tight)
	}
	colon := ": "
	if tight {
		colon = ":"
	}
	text := group.names[0] + colon + group.typ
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
func formatGroupedNames(names, defaults []string, typ string, tight bool) string {
	return formatGroupedNamesWith(names, defaults, typ, ":", !tight)
}

// formatGroupedNamesWith renders a shared-type group for either a declaration
// (`(...) : T` for parameters/fields/locals) or a constant (`(...)::T`).
func formatGroupedNamesWith(names, defaults []string, typ, marker string, spaceAfter bool) string {
	closeDecl := func() string {
		if spaceAfter {
			return marker + " " + typ
		}
		return marker + typ
	}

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
		return "(" + strings.Join(names, ", ") + ")" + closeDecl()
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
		return "(" + strings.Join(parts, ", ") + ")" + closeDecl()
	}

	allSame := true
	for _, value := range defaults[:len(names)] {
		if value != defaults[0] {
			allSame = false
			break
		}
	}
	if allSame {
		return "(" + strings.Join(names, ", ") + ")" + closeDecl() + " = " + defaults[0]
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
		return "(" + strings.Join(parts, ", ") + ")" + closeDecl() + " = " + base
	}

	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = name + " = " + defaults[i]
	}
	return "(" + strings.Join(parts, ", ") + ")" + closeDecl()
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
	comment  string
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
		text = group.names[0] + ":" + group.typ + " = " + group.defaults[0]
	} else {
		text = formatGroupedNames(group.names, group.defaults, group.typ, false)
	}
	if comment != "" {
		text += " " + comment
	}
	return &fLine{text: text, indent: line.indent}, true
}

// parsePlainConstant parses a single explicit constant line such as
// `NAME::int = 32`. It only accepts the canonical explicit form, so ordinary
// variables, function headers, and constants without a type stay separate.
func parsePlainConstant(text string) (formatStructField, bool) {
	var field formatStructField
	code, comment := splitComment(text)
	code = strings.TrimSpace(code)
	for strings.HasSuffix(code, ";") || strings.HasSuffix(code, ",") {
		code = strings.TrimSpace(code[:len(code)-1])
	}
	idx := strings.Index(code, "::")
	if idx <= 0 || strings.HasPrefix(code, "(") {
		return field, false
	}
	name := strings.TrimSpace(code[:idx])
	if !isFormatIdentifier(name) {
		return field, false
	}
	typ, def := splitTypeDefault(strings.TrimSpace(code[idx+2:]))
	if typ == "" || def == "" || !isPlausibleFormatType(typ) {
		return field, false
	}
	// A top-level comma means the value is an `is` list (or a tuple); putting
	// it in a group would split the value at that comma.
	if len(splitTopLevel(def, ',')) > 1 {
		return field, false
	}
	return formatStructField{
		name: name, typ: typ, def: def, original: strings.TrimSpace(text), comment: comment,
	}, true
}

// canonicalGroupedConstantLine parses a hand-written
// `(A = 1, B)::int = 2` line and renders the canonical spelling. It returns
// false for anything that is not a complete constant group, leaving malformed
// input for the parser to diagnose.
func canonicalGroupedConstantLine(line *fLine) (*fLine, bool) {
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
	after := strings.TrimSpace(code[close+1:])
	if !strings.HasPrefix(after, "::") {
		return nil, false
	}
	typ, def := splitTypeDefault(strings.TrimSpace(after[2:]))
	if typ == "" || !isPlausibleFormatType(typ) {
		return nil, false
	}

	inner := code[1:close]
	parts := splitTopLevel(inner, ',')
	names := make([]string, 0, len(parts))
	defaults := make([]string, 0, len(parts))
	for _, part := range parts {
		name, value, hasDefault := splitParamNameDefault(part)
		if !isFormatIdentifier(name) {
			return nil, false
		}
		names = append(names, name)
		if hasDefault {
			defaults = append(defaults, value)
		} else {
			defaults = append(defaults, "")
		}
	}
	if len(names) == 0 {
		return nil, false
	}

	baseDefaults, ok := parseFormatDefaults(def, len(names))
	if !ok {
		return nil, false
	}
	if baseDefaults != nil {
		for i := range defaults {
			if defaults[i] == "" {
				defaults[i] = baseDefaults[i]
			}
		}
	}
	for _, value := range defaults {
		if strings.TrimSpace(value) == "" {
			return nil, false // constants always need a value
		}
	}

	var text string
	if len(names) == 1 {
		text = names[0] + "::" + typ + " = " + defaults[0]
	} else {
		text = formatGroupedNamesWith(names, defaults, typ, "::", false)
	}
	if comment != "" {
		text += " " + comment
	}
	return &fLine{text: text, indent: line.indent}, true
}

// groupConstantLines canonicalises grouped constants, collapses adjacent
// same-type constants into one group, and wraps groups at MaxWidth. A trailing
// comment on a name is hoisted above the group so it is not lost.
func groupConstantLines(lines []*fLine, options FormatOptions) []*fLine {
	inStruct := structBlockLineMask(lines)
	out := make([]*fLine, 0, len(lines))

	for i := 0; i < len(lines); {
		line := lines[i]
		if line.blank || line.closer || line.selfClosing || line.keepIndent || inStruct[i] {
			out = append(out, line)
			i++
			continue
		}

		if strings.HasPrefix(strings.TrimSpace(line.text), "(") {
			if canonical, ok := canonicalGroupedConstantLine(line); ok {
				out = append(out, wrapGroupedConstantLine(canonical, options)...)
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
			if next.blank || next.closer || next.selfClosing || next.keepIndent ||
				next.indent != line.indent || inStruct[j] {
				break
			}
			field, ok := parsePlainConstant(next.text)
			if !ok {
				break
			}
			if len(fields) > 0 && field.typ != fields[0].typ {
				break
			}
			fields = append(fields, field)
			j++
		}

		if len(fields) >= 2 {
			// A trailing comment belongs to one name, but a grouped line has
			// no place to attach it. Hoist comments above the group in source
			// order; the names keep that same order inside the parentheses.
			for _, field := range fields {
				if field.comment != "" {
					out = append(out, &fLine{text: field.comment, indent: line.indent})
				}
			}
			names := make([]string, len(fields))
			defaults := make([]string, len(fields))
			for k, field := range fields {
				names[k] = field.name
				defaults[k] = field.def
			}
			text := formatGroupedNamesWith(names, defaults, fields[0].typ, "::", false)
			out = append(out, wrapGroupedConstantLine(&fLine{text: text, indent: line.indent}, options)...)
			i = j
			continue
		}

		out = append(out, line)
		i++
	}
	return out
}

// wrapGroupedConstantLine keeps a wide constant group under MaxWidth by
// breaking between entries inside the parentheses. The parser accepts
// newlines inside a group, so the group and its shared type/default survive.
func wrapGroupedConstantLine(line *fLine, options FormatOptions) []*fLine {
	code, comment := splitComment(line.text)
	code = strings.TrimSpace(code)
	if renderedWidth(code, line.indent, options) <= options.MaxWidth {
		return []*fLine{line}
	}
	if !strings.HasPrefix(code, "(") {
		return []*fLine{line}
	}
	close := matchingParen(code, 0)
	if close < 0 {
		return []*fLine{line}
	}
	inner := code[1:close]
	suffix := code[close+1:]
	parts := splitTopLevel(inner, ',')
	if len(parts) < 2 {
		return []*fLine{line}
	}

	firstIndent := line.indent
	contIndent := line.indent + 1
	// Reserve the closing suffix on the final continuation line so it never
	// pushes that line past the width limit by itself.
	suffixWidth := len([]rune(suffix))
	if comment != "" {
		suffixWidth += 1 + len([]rune(comment))
	}
	firstBudget := options.MaxWidth - firstIndent*len(options.Indent) - 1 - suffixWidth
	contBudget := options.MaxWidth - contIndent*len(options.Indent) - suffixWidth
	if firstBudget < 20 {
		firstBudget = 20
	}
	if contBudget < 20 {
		contBudget = 20
	}

	type packedLine struct {
		text   string
		indent int
	}
	packed := make([]packedLine, 0, 2)
	current := ""
	budget := firstBudget
	for _, part := range parts {
		part = strings.TrimSpace(part)
		add := part
		if current != "" {
			add = ", " + part
		}
		if current != "" && len([]rune(current))+len([]rune(add)) > budget {
			packed = append(packed, packedLine{text: current + ",", indent: firstIndent})
			if len(packed) == 1 {
				firstIndent = contIndent
			}
			current = part
			budget = contBudget
			continue
		}
		current += add
	}
	if current != "" {
		packed = append(packed, packedLine{text: current, indent: firstIndent})
	}
	if len(packed) < 2 {
		return []*fLine{line}
	}

	out := make([]*fLine, 0, len(packed))
	for i, p := range packed {
		text := p.text
		if i == 0 {
			text = "(" + text
		}
		if i == len(packed)-1 {
			text += ")" + suffix
			if comment != "" {
				text += " " + comment
			}
		}
		wrapped := &fLine{text: text, indent: p.indent}
		if i > 0 {
			wrapped.keepIndent = true
			wrapped.fixedIndent = p.indent
		}
		out = append(out, wrapped)
	}
	return out
}

// joinRawGroupedConstantLines rejoins a constant group that was wrapped inside
// its parentheses before spacing normalisation. Joining afterwards would let
// the tuple-binding pass see comma-separated `NAME = value` fragments as a
// tuple assignment and rewrite `=` to `:=`.
func joinRawGroupedConstantLines(source string) string {
	lines := strings.Split(source, "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		code, comment := splitComment(trimmed)
		code = strings.TrimSpace(code)
		if comment != "" || !strings.HasPrefix(code, "(") || parenBalanceText(code) <= 0 {
			out = append(out, line)
			i++
			continue
		}

		balance := parenBalanceText(code)
		joined := code
		j := i
		ok := true
		for balance > 0 && j+1 < len(lines) {
			nextCode, nextComment := splitComment(strings.TrimSpace(lines[j+1]))
			if nextComment != "" {
				ok = false
				break
			}
			joined += " " + strings.TrimSpace(nextCode)
			balance += parenBalanceText(nextCode)
			j++
		}
		if !ok || balance != 0 || !isGroupedConstantText(joined) {
			out = append(out, line)
			i++
			continue
		}
		leading := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		out = append(out, leading+joined)
		i = j + 1
	}
	return strings.Join(out, "\n")
}

// isGroupedConstantText reports whether text starts with a parenthesised name
// group followed by `::`.
func isGroupedConstantText(text string) bool {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "(") {
		return false
	}
	close := matchingParen(text, 0)
	if close < 0 {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(text[close+1:]), "::")
}

// parenBalanceText returns the '(' depth of a line, ignoring parentheses inside
// string literals.
func parenBalanceText(text string) int {
	depth := 0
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
			depth++
		case ')':
			depth--
		}
	}
	return depth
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
				text := formatParamGroupText(display, false) + " " + comment
				out = append(out, &fLine{text: text, indent: line.indent})
				continue
			}
			for i, name := range group.names {
				def := ""
				if i < len(group.defaults) {
					def = group.defaults[i]
				}
				original := name + ":" + group.typ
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
	field.comment = formatInlineCommentText(comment)
	if field.comment == "" && comment != "" {
		// The comment cannot survive as an inline block comment (it
		// contains the ?/ closer), so leave the field on its own line
		// rather than dropping documentation.
		return formatStructField{}, false
	}
	return formatStructField{name: name, typ: typ, def: def, original: trimmed, comment: field.comment, static: isStatic}, true
}

// formatInlineCommentText converts a trailing `? comment` into the text for
// an inline `/? comment ?/` block. It returns "" when there is no comment
// or when the text cannot be wrapped safely.
func formatInlineCommentText(comment string) string {
	comment = strings.TrimSpace(comment)
	if comment == "" {
		return ""
	}
	text := strings.TrimSpace(strings.TrimPrefix(comment, "?"))
	if text == "" || strings.Contains(text, "?/") {
		return ""
	}
	return text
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
		name := field.name
		if field.static {
			name = "#" + name
		}
		// A trailing `? comment` on a split field becomes an inline block
		// comment on the joined line, so grouping never drops docs. The
		// tokenizer strips block comments before parsing, so the joined
		// line still parses as a plain group.
		if field.comment != "" {
			name += " /? " + field.comment + " ?/"
		}
		names[i] = name
		defaults[i] = field.def
	}
	return formatGroupedNames(names, defaults, fields[0].typ, false)
}

func structGroupFits(fields []formatStructField, indent int, options FormatOptions) bool {
	if len(fields) < 2 {
		return true
	}
	line := strings.Repeat(options.Indent, indent) + renderStructGroupText(fields)
	return len(line) <= options.MaxWidth
}
