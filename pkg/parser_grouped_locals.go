package ahoy

import (
	"fmt"
	"strings"
)

// Grouped local declarations
//
// A group declares several locals with one shared type:
//
//	(wx, wy, ws = 1.0): float = 0.0
//
// The scalar is a textual base initializer: every name without its own value
// gets a copy, exactly as if the declarations had been written separately.
// Grouped locals never unpack multiple returns; tuple declaration remains the
// unpacking form.
//
// The parser expands the group into ordinary NODE_VARIABLE_DECLARATION
// children and wraps them in NODE_GROUPED_LOCAL_DECLARATION. Codegen and the
// checker treat the children as normal declarations, so ownership, scope and
// cleanup behavior stays identical to writing them one per line.

// looksLikeGroupedLocalDeclaration reports whether the current '(' starts a
// grouped local declaration rather than a parenthesized expression or lambda.
// It is deliberately conservative: the form must be `(names): type` and the
// type must end at `=` or the end of the statement.
func (p *Parser) looksLikeGroupedLocalDeclaration() bool {
	if p.current().Type != TOKEN_LPAREN {
		return false
	}
	close := p.matchingTokenParen(p.pos)
	if close < 0 || close+2 >= len(p.tokens) {
		return false
	}

	// The canonical grouped-local form has the type after the closing ')',
	// so a top-level colon inside the parentheses is the old inside-type
	// group (or a lambda parameter type), not this declaration.
	sawTopLevelEquals := false
	hasName := false
	depth := 0
	for i := p.pos + 1; i < close; i++ {
		switch p.tokens[i].Type {
		case TOKEN_LPAREN, TOKEN_LBRACKET, TOKEN_LBRACE:
			depth++
		case TOKEN_RPAREN, TOKEN_RBRACKET, TOKEN_RBRACE:
			if depth > 0 {
				depth--
			}
		case TOKEN_ASSIGN:
			if depth == 0 && !sawTopLevelEquals {
				return false
			}
		case TOKEN_EQUALS:
			if depth == 0 {
				sawTopLevelEquals = true
			}
		case TOKEN_IDENTIFIER:
			if depth == 0 {
				hasName = true
			}
		}
	}
	if !hasName {
		return false
	}

	if p.tokens[close+1].Type != TOKEN_ASSIGN {
		return false
	}
	typeStart := close + 2
	if !p.isTypeToken(p.tokens[typeStart].Type) {
		return false
	}
	p.normalizeTypeGreaterEqual(typeStart)
	end, ok := p.scanGroupedLocalTypeEnd(typeStart)
	if !ok {
		return false
	}
	switch p.tokens[end].Type {
	case TOKEN_EQUALS, TOKEN_NEWLINE, TOKEN_SEMICOLON, TOKEN_END, TOKEN_EOF,
		TOKEN_INDENT, TOKEN_DEDENT:
		return true
	}
	return false
}

// matchingTokenParen returns the index of the ')' matching the '(' at open.
func (p *Parser) matchingTokenParen(open int) int {
	depth := 0
	for i := open; i < len(p.tokens); i++ {
		switch p.tokens[i].Type {
		case TOKEN_LPAREN:
			depth++
		case TOKEN_RPAREN:
			depth--
			if depth == 0 {
				return i
			}
		case TOKEN_EOF:
			return -1
		}
	}
	return -1
}

// normalizeTypeGreaterEqual splits a `>=` token that closes a dict type into
// `>` and `=`. The lexer produces one token for `dict<string,string>=`; in a
// type position the `>` closes the generic and the `=` starts the initializer.
// The ordinary declaration parser handles the same spelling with lookahead;
// grouped locals work on a token stream and split it once.
func (p *Parser) normalizeTypeGreaterEqual(start int) {
	depth := 0
	for i := start; i < len(p.tokens); i++ {
		switch p.tokens[i].Type {
		case TOKEN_LANGLE:
			depth++
		case TOKEN_RANGLE:
			if depth > 0 {
				depth--
			}
		case TOKEN_GREATER_EQUAL:
			if depth == 0 {
				return
			}
			tok := p.tokens[i]
			gt := tok
			gt.Type = TOKEN_RANGLE
			gt.Value = ">"
			eq := tok
			eq.Type = TOKEN_EQUALS
			eq.Value = "="
			eq.Column = tok.Column + 1
			p.tokens[i] = gt
			p.tokens = append(p.tokens, Token{})
			copy(p.tokens[i+2:], p.tokens[i+1:])
			p.tokens[i+1] = eq
			return
		case TOKEN_NEWLINE, TOKEN_SEMICOLON, TOKEN_END, TOKEN_EOF:
			return
		}
	}
}

// scanGroupedLocalTypeEnd returns the index just past a plausible type that
// starts at start. It is only a lookahead/type-extent scanner: the tokens are
// reconstructed into the canonical type spelling below. Types may contain
// primitives, user type names, array/dict/buffer/view brackets, function
// pipes and pointer stars.
func (p *Parser) scanGroupedLocalTypeEnd(start int) (int, bool) {
	if start >= len(p.tokens) || !p.isTypeToken(p.tokens[start].Type) {
		return start, false
	}
	i := start
	bracket := 0 // [ ] and < > nesting
	paren := 0   // legacy fn(...) parameters
	inFn := false
	saw := false
	prev := TOKEN_EOF

	for i < len(p.tokens) {
		t := p.tokens[i].Type

		if bracket == 0 && paren == 0 {
			switch t {
			case TOKEN_EQUALS, TOKEN_NEWLINE, TOKEN_SEMICOLON, TOKEN_END,
				TOKEN_EOF, TOKEN_INDENT, TOKEN_DEDENT:
				return i, saw
			}
		}

		switch t {
		case TOKEN_FN:
			inFn = true
		case TOKEN_LBRACKET:
			if bracket == 0 && paren == 0 {
				if i == start {
					return i, false
				}
				prevValue := p.tokens[i-1].Value
				if prevValue != "array" && prevValue != "dict" &&
					prevValue != "buffer" && prevValue != "view" {
					return i, false
				}
			}
			bracket++
		case TOKEN_RBRACKET:
			if bracket == 0 {
				return i, false
			}
			bracket--
		case TOKEN_LANGLE:
			if bracket == 0 && paren == 0 {
				if i == start || p.tokens[i-1].Value != "dict" {
					return i, false
				}
			}
			bracket++
		case TOKEN_RANGLE:
			if prev == TOKEN_MINUS {
				// -> return type of a function type
				break
			}
			if bracket == 0 {
				return i, false
			}
			bracket--
		case TOKEN_GREATER:
			if prev != TOKEN_MINUS {
				return i, false
			}
		case TOKEN_LPAREN:
			if !inFn {
				return i, false
			}
			paren++
		case TOKEN_RPAREN:
			if paren == 0 {
				return i, false
			}
			paren--
		case TOKEN_PIPE:
			if !inFn {
				return i, false
			}
		case TOKEN_MINUS:
			if !inFn || i+1 >= len(p.tokens) {
				return i, false
			}
			next := p.tokens[i+1].Type
			if next != TOKEN_GREATER && next != TOKEN_RANGLE {
				return i, false
			}
		case TOKEN_MULTIPLY, TOKEN_POWER:
			// Pointer stars only at the end of the type.
			j := i + 1
			for j < len(p.tokens) &&
				(p.tokens[j].Type == TOKEN_MULTIPLY || p.tokens[j].Type == TOKEN_POWER) {
				j++
			}
			if j < len(p.tokens) {
				switch p.tokens[j].Type {
				case TOKEN_EQUALS, TOKEN_NEWLINE, TOKEN_SEMICOLON, TOKEN_END,
					TOKEN_EOF, TOKEN_INDENT, TOKEN_DEDENT:
				default:
					return i, false
				}
			}
			i = j - 1
		case TOKEN_COMMA:
			if bracket == 0 && paren == 0 {
				return i, false
			}
		case TOKEN_IDENTIFIER, TOKEN_INT_TYPE, TOKEN_FLOAT_TYPE,
			TOKEN_STRING_TYPE, TOKEN_BOOL_TYPE, TOKEN_CHAR_TYPE,
			TOKEN_DICT_TYPE, TOKEN_ARRAY_TYPE, TOKEN_ANY_TYPE, TOKEN_VOID:
			// ordinary type tokens
		default:
			return i, false
		}

		saw = true
		prev = t
		i++
	}
	return i, false
}

// reconstructGroupedLocalType builds the canonical type spelling from the
// tokens [start,end). It is equivalent to the parser's type spellings for the
// common forms: primitives, identifiers, array/dict/buffer/view brackets,
// fn|...|->... and pointer stars.
func (p *Parser) reconstructGroupedLocalType(start, end int) string {
	var b strings.Builder
	for i := start; i < end; i++ {
		tok := p.tokens[i]
		switch tok.Type {
		case TOKEN_MINUS:
			// The only '-' in a type is the fn return arrow.
			b.WriteString("->")
			if i+1 < end {
				i++
			}
		case TOKEN_COMMA:
			b.WriteString(",")
		default:
			b.WriteString(tok.Value)
		}
	}
	typ := b.String()
	if strings.HasPrefix(typ, "fn") {
		if params, ret, ok := ParseFunctionType(typ); ok {
			typ = FormatFunctionType(params, ret)
		}
	}
	return typ
}

// parseGroupedLocalDeclaration parses `(a, b = 1): T = 0` and expands it into
// ordinary variable declarations wrapped in NODE_GROUPED_LOCAL_DECLARATION.
func (p *Parser) parseGroupedLocalDeclaration() *ASTNode {
	startLine := p.current().Line
	startColumn := p.current().Column
	if p.functionDepth == 0 {
		p.groupedLocalError("Grouped local declarations are only allowed inside a function", startLine)
	}

	p.advance() // (

	var names []Token
	var perName []*ASTNode

	for p.current().Type != TOKEN_RPAREN && p.current().Type != TOKEN_EOF {
		p.skipNewlines()
		if p.current().Type == TOKEN_RPAREN {
			break
		}
		if p.current().Type != TOKEN_IDENTIFIER {
			p.groupedLocalError(
				fmt.Sprintf("Expected a variable name inside the group at line %d", p.current().Line),
				p.current().Line,
			)
			p.skipGroupedLocalToParen()
			break
		}
		name := p.current()
		p.advance()
		p.skipNewlines()

		var value *ASTNode
		if p.current().Type == TOKEN_EQUALS {
			p.advance() // =
			p.skipNewlines()
			value = p.parseDeclarationValue()
			if value == nil {
				p.groupedLocalError(
					fmt.Sprintf("Expected an initializer for '%s' at line %d", name.Value, name.Line),
					name.Line,
				)
			}
			p.skipNewlines()
		}

		names = append(names, name)
		perName = append(perName, value)

		if p.current().Type == TOKEN_COMMA {
			p.advance()
			continue
		}
		break
	}

	if len(names) == 0 {
		p.groupedLocalError(
			fmt.Sprintf("Grouped local declarations need at least one name at line %d", startLine),
			startLine,
		)
	}

	if p.current().Type != TOKEN_RPAREN {
		p.groupedLocalError(
			fmt.Sprintf("Expected ')' to close the grouped local declaration at line %d", startLine),
			startLine,
		)
		p.skipGroupedLocalToParen()
	}
	if p.current().Type == TOKEN_RPAREN {
		p.advance()
	}
	p.skipNewlines()

	if p.current().Type != TOKEN_ASSIGN {
		p.groupedLocalError(
			fmt.Sprintf("Expected ':' after grouped local names at line %d", startLine),
			startLine,
		)
		return p.newNode(ASTNode{Type: NODE_GROUPED_LOCAL_DECLARATION, Line: startLine, Column: startColumn})
	}
	p.advance() // :
	p.skipNewlines()

	typeStart := p.pos
	p.normalizeTypeGreaterEqual(typeStart)
	typeEnd, ok := p.scanGroupedLocalTypeEnd(typeStart)
	if !ok {
		p.groupedLocalError(
			fmt.Sprintf("Grouped local declarations need a type after ':' at line %d", startLine),
			startLine,
		)
		// Recover to the end of the statement and fall back to int so later
		// declarations still get a usable type.
		for p.current().Type != TOKEN_NEWLINE && p.current().Type != TOKEN_SEMICOLON &&
			p.current().Type != TOKEN_END && p.current().Type != TOKEN_EOF {
			p.advance()
		}
		typeEnd = p.pos
	}
	groupType := "int"
	if typeEnd > typeStart {
		groupType = p.reconstructGroupedLocalType(typeStart, typeEnd)
	}
	p.pos = typeEnd
	p.skipNewlines()

	var scalar *ASTNode
	if p.current().Type == TOKEN_EQUALS {
		p.advance() // =
		p.skipNewlines()
		if p.current().Type == TOKEN_LPAREN {
			p.groupedLocalError(
				fmt.Sprintf("Tuple initializers are not supported for grouped local declarations at line %d; write one value per name, e.g. (a = 1, b = 2): T", startLine),
				startLine,
			)
			p.skipBalancedParens()
		} else {
			scalar = p.parseDeclarationValue()
			if scalar == nil {
				p.groupedLocalError(
					fmt.Sprintf("Expected an initializer after '=' at line %d", startLine),
					startLine,
				)
			}
		}
		p.skipNewlines()
	}

	// Every name must end up initialized. Locals do not get implicit zero
	// values: the group scalar is the explicit shared base.
	if scalar == nil {
		for i, name := range names {
			if i >= len(perName) || perName[i] == nil {
				p.groupedLocalError(
					fmt.Sprintf("Local variable '%s' has no initializer. Add '%s = ...' or give the group a base value, e.g. (%s, ...): %s = ...", name.Value, name.Value, name.Value, groupType),
					name.Line,
				)
			}
		}
	} else {
		for len(perName) < len(names) {
			perName = append(perName, nil)
		}
		for i := range names {
			if perName[i] == nil {
				perName[i] = p.copyASTNode(scalar)
			}
		}
	}

	group := p.newNode(ASTNode{
		Type:     NODE_GROUPED_LOCAL_DECLARATION,
		DataType: groupType,
		Line:     startLine,
		Column:   startColumn,
	})
	if scalar != nil {
		group.SetGroupedScalar(true)
	}

	seen := make(map[string]int, len(names))
	for i, name := range names {
		if name.Value == "_" {
			p.groupedLocalError(
				fmt.Sprintf("Grouped local declarations must use named variables; '_' is not allowed at line %d", name.Line),
				name.Line,
			)
			continue
		}
		if firstLine, exists := seen[name.Value]; exists {
			p.groupedLocalError(
				fmt.Sprintf("Variable '%s' is listed twice in the grouped declaration (first at line %d)", name.Value, firstLine),
				name.Line,
			)
			continue
		}
		seen[name.Value] = name.Line

		var value *ASTNode
		if i < len(perName) {
			value = perName[i]
		}
		if value == nil {
			// The missing-initializer diagnostic above already fired.
			value = p.newNode(ASTNode{Type: NODE_NUMBER, Value: "0", Line: name.Line})
		}
		p.registerGroupedLocal(name, groupType, value, startLine)
		group.Children = append(group.Children, p.newNode(ASTNode{
			Type:     NODE_VARIABLE_DECLARATION,
			Value:    name.Value,
			DataType: groupType,
			Line:     name.Line,
			Column:   name.Column,
			Children: []*ASTNode{value},
		}))
	}

	return group
}

// registerGroupedLocal mirrors the declaration half of the ordinary
// `name: type = value` path for parser-time scope bookkeeping.
func (p *Parser) registerGroupedLocal(name Token, typ string, value *ASTNode, line int) {
	p.recordKnownVar(name.Value)
	if !p.LintMode {
		return
	}

	p.ensureOwnScope()
	targetScope := p.variableTypes
	if p.inFunctionBody && p.functionScope != nil {
		targetScope = p.functionScope
	}

	if existingLine, exists := p.declaredVars[name.Value]; exists {
		p.recordErrorAtLine(
			fmt.Sprintf("Variable '%s' already declared on line %d; use '=' to update variable", name.Value, existingLine),
			line,
		)
	}
	p.declaredVars[name.Value] = name.Line
	targetScope[name.Value] = typ

	if typ == "bool" && value != nil && value.Type == NODE_NUMBER &&
		(value.Value == "0" || value.Value == "1") {
		p.recordErrorAtLine(
			fmt.Sprintf("Boolean variable '%s' should use 'true' or 'false', not '%s' (line %d)", name.Value, value.Value, line),
			line,
		)
	}

	if _, isDistinct := p.distinctTypes[typ]; isDistinct && value != nil {
		inferredType := p.inferType(value)
		if !p.checkTypeCompatibility(typ, inferredType, value) {
			p.recordErrorAtLine(
				fmt.Sprintf("Type mismatch (line %d): can't use %s as %s", line, inferredType, typ),
				line,
			)
		}
	}

	if strings.HasPrefix(typ, "array[") || strings.HasPrefix(typ, "dict[") ||
		strings.HasPrefix(typ, "dict<") {
		if value != nil {
			inferredType := p.inferType(value)
			if !p.collectionTypeMatches(typ, inferredType) {
				p.recordErrorAtLine(
					fmt.Sprintf("Type mismatch (line %d): expected %s but got %s", line, typ, inferredType),
					line,
				)
			}
		}
	}

	if value != nil {
		if value.Type == NODE_OBJECT_LITERAL {
			p.trackObjectLiteralProperties(name.Value, value)
		}
		if value.Type == NODE_SWITCH_STATEMENT {
			p.validateSwitchReturnTypesWithExpected(value, typ, line)
		}
		if value.Type == NODE_ARRAY_LITERAL {
			p.arrayLengths[name.Value] = ArrayInfo{Length: len(value.Children), IsKnown: true}
		} else if value.Type == NODE_METHOD_CALL {
			p.trackArrayMethodLength(name.Value, value)
		}
	}
}

// groupedLocalError records a lint-mode diagnostic or panics in normal parse
// mode, matching the rest of the declaration parser.
func (p *Parser) groupedLocalError(message string, line int) {
	if p.LintMode {
		p.recordErrorAtLine(message, line)
		return
	}
	panic(fmt.Sprintf("%s (line %d)", message, line))
}

// skipGroupedLocalToParen advances to the closing ')' (or the end of the
// statement) so a malformed group cannot stall the parser.
func (p *Parser) skipGroupedLocalToParen() {
	depth := 0
	for p.current().Type != TOKEN_EOF {
		switch p.current().Type {
		case TOKEN_LPAREN:
			depth++
		case TOKEN_RPAREN:
			if depth == 0 {
				return
			}
			depth--
		case TOKEN_NEWLINE, TOKEN_SEMICOLON, TOKEN_END:
			if depth == 0 {
				return
			}
		}
		p.advance()
	}
}
