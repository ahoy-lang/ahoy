package ahoy

import (
	"fmt"
	"strings"
)

// Grouped constant declarations
//
// A group declares several constants with one shared type:
//
//	(HEART_ICON_SIZE = 32, ARROW_ICON_SIZE = 40, HEART_ICON_SIZE_HAND = 16)::int
//	(HEART_ICON_SIZE = 32, ARROW_ICON_SIZE = 40, HEART_ICON_SIZE_HAND, ARROW_ICON_SIZE_HAND)::int = 16
//
// The scalar after the type is a textual base initializer: every name without
// its own value gets a copy, while an explicit `NAME = value` wins. The parser
// expands the group into ordinary NODE_CONSTANT_DECLARATION children wrapped in
// NODE_GROUPED_CONSTANT_DECLARATION, so constant folding, getters, hot reload
// and duplicate checks stay identical to writing the declarations separately.

// looksLikeGroupedConstantDeclaration reports whether the current '(' starts a
// grouped constant rather than a parenthesized expression or lambda. The `::`
// after the closing ')' is unique to the constant form, so the check only needs
// to confirm that the group has at least one name.
func (p *Parser) looksLikeGroupedConstantDeclaration() bool {
	if p.current().Type != TOKEN_LPAREN {
		return false
	}
	close := p.matchingTokenParen(p.pos)
	if close < 0 || close+1 >= len(p.tokens) {
		return false
	}
	if p.tokens[close+1].Type != TOKEN_DOUBLE_COLON {
		return false
	}

	depth := 0
	hasName := false
	for i := p.pos + 1; i < close; i++ {
		switch p.tokens[i].Type {
		case TOKEN_LPAREN, TOKEN_LBRACKET, TOKEN_LBRACE:
			depth++
		case TOKEN_RPAREN, TOKEN_RBRACKET, TOKEN_RBRACE:
			if depth > 0 {
				depth--
			}
		case TOKEN_IDENTIFIER:
			if depth == 0 {
				hasName = true
			}
		}
	}
	return hasName
}

// parseGroupedConstantDeclaration parses `(A = 1, B, C = 3)::int = 2` and
// expands it into ordinary constant declarations wrapped in
// NODE_GROUPED_CONSTANT_DECLARATION.
func (p *Parser) parseGroupedConstantDeclaration() *ASTNode {
	startLine := p.current().Line
	startColumn := p.current().Column

	p.advance() // (

	var names []Token
	var perName []*ASTNode

	for p.current().Type != TOKEN_RPAREN && p.current().Type != TOKEN_EOF {
		p.skipGroupedConstantWhitespace()
		if p.current().Type == TOKEN_RPAREN {
			break
		}
		if p.current().Type != TOKEN_IDENTIFIER {
			p.groupedConstantError(
				fmt.Sprintf("Expected a constant name inside the group at line %d", p.current().Line),
				p.current().Line,
			)
			p.skipGroupedLocalToParen()
			break
		}
		name := p.current()
		p.advance()
		p.skipGroupedConstantWhitespace()

		var value *ASTNode
		if p.current().Type == TOKEN_EQUALS {
			p.advance() // =
			p.skipGroupedConstantWhitespace()
			value = p.parseDeclarationValue()
			if value == nil {
				p.groupedConstantError(
					fmt.Sprintf("Expected a value for constant '%s' at line %d", name.Value, name.Line),
					name.Line,
				)
			}
			p.skipGroupedConstantWhitespace()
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
		p.groupedConstantError(
			fmt.Sprintf("Grouped constant declarations need at least one name at line %d", startLine),
			startLine,
		)
	}

	if p.current().Type != TOKEN_RPAREN {
		p.groupedConstantError(
			fmt.Sprintf("Expected ')' to close the grouped constant declaration at line %d", startLine),
			startLine,
		)
		p.skipGroupedLocalToParen()
	}
	if p.current().Type == TOKEN_RPAREN {
		p.advance()
	}
	p.skipGroupedConstantWhitespace()

	if p.current().Type != TOKEN_DOUBLE_COLON {
		p.groupedConstantError(
			fmt.Sprintf("Expected '::' after grouped constant names at line %d", startLine),
			startLine,
		)
		return p.newNode(ASTNode{Type: NODE_GROUPED_CONSTANT_DECLARATION, Line: startLine, Column: startColumn})
	}
	p.advance() // ::
	p.skipGroupedConstantWhitespace()

	typeStart := p.pos
	p.normalizeTypeGreaterEqual(typeStart)
	typeEnd, ok := p.scanGroupedLocalTypeEnd(typeStart)
	if !ok {
		p.groupedConstantError(
			fmt.Sprintf("Grouped constant declarations need a type after '::' at line %d", startLine),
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
	if groupedConstantContainerType(groupType) {
		p.groupedConstantError(
			fmt.Sprintf("Grouped constants support scalar types (int, float, string, bool, char); %q is a container — declare it as a variable instead", groupType),
			startLine,
		)
	}
	p.pos = typeEnd
	p.skipGroupedConstantWhitespace()

	var scalar *ASTNode
	if p.current().Type == TOKEN_EQUALS {
		p.advance() // =
		p.skipGroupedConstantWhitespace()
		scalar = p.parseDeclarationValue()
		if scalar == nil {
			p.groupedConstantError(
				fmt.Sprintf("Expected a value after '=' at line %d", startLine),
				startLine,
			)
		}
		p.skipGroupedConstantWhitespace()
	}

	// Constants always need a value. The group scalar is the shared base;
	// an explicit per-name value overrides it.
	if scalar != nil {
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
		Type:     NODE_GROUPED_CONSTANT_DECLARATION,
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
			p.groupedConstantError(
				fmt.Sprintf("Grouped constant declarations must use named constants; '_' is not allowed at line %d", name.Line),
				name.Line,
			)
			continue
		}
		if firstLine, exists := seen[name.Value]; exists {
			p.groupedConstantError(
				fmt.Sprintf("Constant '%s' is listed twice in the grouped declaration (first at line %d)", name.Value, firstLine),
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
			p.groupedConstantError(
				fmt.Sprintf("Constant '%s' has no value. Add '%s = ...' or give the group a base value, e.g. (%s, ...)::%s = ...", name.Value, name.Value, name.Value, groupType),
				name.Line,
			)
			value = p.newNode(ASTNode{Type: NODE_NULL_LITERAL, Value: "null", Line: name.Line})
		}
		p.checkConstantName(name)
		p.recordConstantDeclaration(name, groupType, value, startLine)
		group.Children = append(group.Children, p.newNode(ASTNode{
			Type:     NODE_CONSTANT_DECLARATION,
			Value:    name.Value,
			DataType: groupType,
			Line:     name.Line,
			Column:   name.Column,
			Children: []*ASTNode{value},
		}))
	}

	return group
}

// checkConstantName keeps explicit `::` constants in SCREAMING_SNAKE_CASE.
// The case convention is how Ahoy already distinguishes constants from
// variables (implicit `NAME = value` constants work the same way), so a
// lowercase name with `::` is a mistake rather than a second spelling.
func (p *Parser) checkConstantName(name Token) {
	if isScreamingSnakeCase(name.Value) {
		return
	}
	if !p.LintMode {
		return
	}
	suggestion := strings.ToUpper(name.Value)
	p.recordErrorAtLine(
		fmt.Sprintf("Constant '%s' must be SCREAMING_SNAKE_CASE (for example '%s')", name.Value, suggestion),
		name.Line,
	)
}

// recordConstantDeclaration mirrors the declaration half of the ordinary
// `NAME::type= value` path for parser-time scope and type bookkeeping.
func (p *Parser) recordConstantDeclaration(name Token, explicitType string, value *ASTNode, line int) {
	if !p.LintMode {
		return
	}

	if existingLine, exists := p.constants[name.Value]; exists {
		p.recordErrorAtLine(
			fmt.Sprintf("Can't redeclare a constant declared on line %d", existingLine),
			line,
		)
	} else {
		p.constants[name.Value] = line
		if p.currentFunctionName == "main" {
			p.constantsInMain[name.Value] = true
			if usageLines, wasUsed := p.constantUsages[name.Value]; wasUsed {
				for _, usageLine := range usageLines {
					if usageLine < line {
						p.recordErrorAtLine(
							fmt.Sprintf("use of const '%s' before its declared on line %d", name.Value, line),
							usageLine,
						)
					}
				}
			}
		}
	}

	if explicitType != "" {
		p.variableTypes[name.Value] = p.resolveTypeAlias(explicitType)
		return
	}
	if value != nil {
		if inferredType := p.inferType(value); inferredType != "unknown" {
			p.variableTypes[name.Value] = inferredType
		}
	}
}

// groupedConstantContainerType reports whether a grouped constant type is a
// container. Constants are emitted as global scalar getters; containers would
// need owning initializers that the constant path does not support.
func groupedConstantContainerType(typ string) bool {
	typ = strings.TrimSpace(typ)
	for _, prefix := range []string{"array[", "dict<", "dict[", "buffer[", "view[", "soa_col["} {
		if strings.HasPrefix(typ, prefix) {
			return true
		}
	}
	return strings.Contains(typ, "fn") || typ == "array" || typ == "dict"
}

// skipGroupedConstantWhitespace skips layout tokens inside a multi-line
// group. Wrapped groups start continuation lines with an INDENT token, so
// skipping only NEWLINE would reject a formatter-produced group.
func (p *Parser) skipGroupedConstantWhitespace() {
	for {
		switch p.current().Type {
		case TOKEN_NEWLINE, TOKEN_SEMICOLON, TOKEN_INDENT, TOKEN_DEDENT:
			p.advance()
		default:
			return
		}
	}
}

// groupedConstantError records a lint-mode diagnostic or panics in normal parse
// mode, matching the rest of the declaration parser.
func (p *Parser) groupedConstantError(message string, line int) {
	if p.LintMode {
		p.recordErrorAtLine(message, line)
		return
	}
	panic(fmt.Sprintf("%s (line %d)", message, line))
}
