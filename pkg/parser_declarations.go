package ahoy

import (
	"fmt"
	"strconv"
	"strings"
)

// Declarations: functions, structs, enums, constants, aliases and member access.

func (p *Parser) parseEnumDeclaration() *ASTNode {
	startLine := p.current().Line
	// Expect 'enum' keyword
	p.expect(TOKEN_ENUM)

	// Check for enum type specifier: enum:type
	var enumType string
	if p.current().Type == TOKEN_ASSIGN {
		p.advance() // consume ':'
		// Parse the type
		if p.current().Type == TOKEN_INT_TYPE {
			enumType = "int"
			p.advance()
		} else if p.current().Type == TOKEN_STRING_TYPE {
			enumType = "string"
			p.advance()
		} else if p.current().Type == TOKEN_FLOAT_TYPE {
			enumType = "float"
			p.advance()
		} else if p.current().Type == TOKEN_BOOL_TYPE {
			enumType = "bool"
			p.advance()
		} else if p.current().Type == TOKEN_ARRAY_TYPE {
			enumType = "array"
			p.advance()
		} else if p.current().Type == TOKEN_DICT_TYPE {
			enumType = "dict"
			p.advance()
		} else if p.current().Type == TOKEN_IDENTIFIER {
			// Custom type
			enumType = p.current().Value
			p.advance()
		} else {
			errMsg := fmt.Sprintf("Expected type after 'enum:' at line %d", p.current().Line)
			if p.LintMode {
				p.recordError(errMsg)
				enumType = "int" // default
			} else {
				panic(errMsg)
			}
		}
	} else {
		// No type specified - leave empty for auto-detection
		enumType = ""
	}

	// Get the enum name
	var name Token
	if p.current().Type == TOKEN_IDENTIFIER {
		name = p.current()
		p.advance()
	} else {
		errMsg := fmt.Sprintf("Expected identifier for enum name at line %d", p.current().Line)
		if p.LintMode {
			p.recordError(errMsg)
			// Use a dummy name to continue parsing
			name = Token{Type: TOKEN_IDENTIFIER, Value: "error_enum", Line: p.current().Line}
		} else {
			panic(errMsg)
		}
	}

	// Expect ':' after enum name (optional for simple cases)
	if p.current().Type == TOKEN_ASSIGN {
		p.advance() // consume ':'
	}

	// Check if this is a one-line enum (no newline after name/colon)
	isOneLine := p.current().Type != TOKEN_NEWLINE && p.current().Type != TOKEN_INDENT

	if !isOneLine {
		p.skipNewlines()
		if p.current().Type == TOKEN_INDENT {
			p.advance()
		}
	}

	enum := p.newNode(ASTNode{
		Type:  NODE_ENUM_DECLARATION,
		Value: name.Value,
		Line:  name.Line,
	})
	enum.SetEnumType(enumType)

	// Parse enum members based on type
	for p.current().Type != TOKEN_END && p.current().Type != TOKEN_DEDENT && p.current().Type != TOKEN_EOF {
		// Skip any leading newlines
		p.skipNewlines()

		// Check if we've reached the end
		if p.current().Type == TOKEN_END || p.current().Type == TOKEN_DEDENT || p.current().Type == TOKEN_EOF {
			break
		}

		var valueNode *ASTNode
		var memberName string
		var isMutable bool

		// Parse value expression first (if present)
		// Value can be: number, string, bool, array, dict, color, vector2
		if p.current().Type == TOKEN_NUMBER {
			valueNode = p.newNode(ASTNode{
				Type:  NODE_NUMBER,
				Value: p.current().Value,
				Line:  p.current().Line,
			})
			p.advance()
		} else if p.current().Type == TOKEN_STRING {
			valueNode = p.newNode(ASTNode{
				Type:  NODE_STRING,
				Value: p.current().Value,
				Line:  p.current().Line,
			})
			p.advance()
		} else if p.current().Type == TOKEN_TRUE || p.current().Type == TOKEN_FALSE {
			valueNode = p.newNode(ASTNode{
				Type:  NODE_BOOLEAN,
				Value: p.current().Value,
				Line:  p.current().Line,
			})
			p.advance()
		} else if p.current().Type == TOKEN_LBRACKET {
			// Array literal
			valueNode = p.parseArrayLiteral()
		} else if p.current().Type == TOKEN_LBRACE {
			// Dict literal
			valueNode = p.parseDictLiteral()
		}
		// If no value was parsed, it will be auto-assigned (for int enums) or use default

		// Now parse the member name (required)
		if p.current().Type != TOKEN_IDENTIFIER {
			// No identifier found, might be end of enum
			break
		}
		memberTok := p.current()
		memberName = memberTok.Value
		p.advance()

		// Check for :mutable modifier
		if p.current().Type == TOKEN_ASSIGN {
			p.advance() // consume ':'
			if p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "mutable" {
				isMutable = true
				p.advance()
			} else {
				errMsg := fmt.Sprintf("Expected 'mutable' after ':' in enum member at line %d", p.current().Line)
				if p.LintMode {
					p.recordError(errMsg)
				}
			}
		}

		member := p.newNode(ASTNode{
			Type:      NODE_IDENTIFIER,
			Value:     memberName,
			IsMutable: isMutable,
			Line:      memberTok.Line,
			Column:    memberTok.Column,
			Children:  []*ASTNode{},
		})
		if valueNode != nil {
			member.Children = append(member.Children, valueNode)
		}
		enum.Children = append(enum.Children, member)

		// Skip optional delimiters (comma, semicolon, or newline)
		for p.current().Type == TOKEN_COMMA || p.current().Type == TOKEN_SEMICOLON || p.current().Type == TOKEN_NEWLINE {
			p.advance()
		}

		// Check for $ terminator
		if p.current().Type == TOKEN_END {
			break
		}

		// For one-line enums, stop at newline or EOF
		if isOneLine && (p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_EOF) {
			break
		}
	}

	if !isOneLine && p.current().Type == TOKEN_DEDENT {
		p.advance()
	}

	// Consume 'end' keyword ($) - now optional for one-line enums without explicit $
	if p.current().Type == TOKEN_END {
		p.advance()
	} else if !isOneLine {
		errMsg := fmt.Sprintf("Expected '$' to close enum at line %d", startLine)
		if p.LintMode {
			p.recordErrorAtLine(errMsg, startLine)
		} else {
			panic(errMsg)
		}
	}

	// Register enum definition in lint mode for validation
	if p.LintMode {
		members := make([]*ASTNode, len(enum.Children))
		copy(members, enum.Children)
		seen := make(map[string]bool, len(members))
		for _, m := range members {
			if m == nil || m.Value == "" {
				continue
			}
			if seen[m.Value] {
				p.Errors = append(p.Errors, ParseError{
					Message: fmt.Sprintf("Duplicate enum member '%s' in enum '%s'", m.Value, name.Value),
					Line:    m.Line,
					Column:  m.Column,
					Code:    "AH1029",
				})
			}
			seen[m.Value] = true
		}
		p.enums[name.Value] = &EnumDefinition{
			Name:    name.Value,
			Members: members,
			Line:    startLine,
		}
	}

	return enum
}

// Parse constant declaration (NAME :: value)
func (p *Parser) parseConstantDeclaration() *ASTNode {
	name := p.expect(TOKEN_IDENTIFIER)
	line := name.Line
	varName := name.Value
	p.expect(TOKEN_DOUBLE_COLON)

	// Check if this is a function declaration (has |) - this should use @ prefix
	if p.current().Type == TOKEN_PIPE {
		errMsg := fmt.Sprintf("Function declarations must use '@' prefix: @ %s :: |...", varName)
		if p.LintMode {
			p.recordErrorAtLine(errMsg, line)
			// Still parse it to continue checking for other errors
			return p.parseFunctionWithDoubleColon(name, nil, nil)
		} else {
			panic(errMsg)
		}
	}

	p.checkConstantName(name)

	// Check for type annotation (type=)
	var explicitType string
	if p.current().Type == TOKEN_INT_TYPE || p.current().Type == TOKEN_FLOAT_TYPE ||
		p.current().Type == TOKEN_STRING_TYPE || p.current().Type == TOKEN_BOOL_TYPE ||
		p.current().Type == TOKEN_CHAR_TYPE || p.current().Type == TOKEN_DICT_TYPE ||
		p.current().Type == TOKEN_ARRAY_TYPE ||
		p.current().Type == TOKEN_IDENTIFIER {

		// This might be a type annotation
		possibleType := p.current().Value

		// Look ahead to see if there's an = after the type
		if p.peek(1).Type == TOKEN_EQUALS {
			explicitType = possibleType
			p.advance() // consume type
			p.advance() // consume =
		}
	}

	// Regular constant
	value := p.parseExpression()
	p.recordConstantDeclaration(name, explicitType, value, line)

	return p.newNode(ASTNode{
		Type:     NODE_CONSTANT_DECLARATION,
		Value:    varName,
		DataType: explicitType,
		Line:     line,
		Column:   name.Column,
		Children: []*ASTNode{value},
	})
}

// Parse function declaration with @ prefix: @ name :: |params( type: body
func (p *Parser) parseFunctionDeclaration() *ASTNode {
	startLine := p.current().Line
	p.expect(TOKEN_AT) // consume @

	// Check for nested function definition
	if p.LintMode && p.functionDepth > 0 {
		errMsg := fmt.Sprintf("Function definitions cannot be nested inside other functions (line %d)", startLine)
		p.recordErrorAtLine(errMsg, startLine)
	}

	p.functionDepth++                    // Entering function definition
	defer func() { p.functionDepth-- }() // Exiting function definition

	// Go-style receiver: @ (recv Type) name )params( rettype:
	if p.current().Type == TOKEN_LPAREN {
		return p.parseMethodDeclaration()
	}

	name := p.expectDefName("function")

	// Associated function: @ Type.name )params( rettype:
	if p.current().Type == TOKEN_DOT {
		return p.parseAssociatedDeclaration(name)
	}

	// Double colon is now optional
	if p.current().Type == TOKEN_DOUBLE_COLON {
		p.advance()
	}

	result := p.parseFunctionWithDoubleColon(name, nil, nil)
	return result
}

// groupedParamGroup is one shared-type parameter group:
//
//	(name, text): string
//	(name, text): string = "bob"          ? broadcast
//	(name, text): string = ("bob", "eve") ? per-parameter
//
// Names expand into ordinary parameters, so AST, checker and codegen keep
// seeing one ASTNode per parameter.
type groupedParamGroup struct {
	names    []Token
	typ      string
	defaults []*ASTNode
}

// normalizeGenericType maps an identifier that names a declared function-level
// type variable (e.g. T in `@ f[T]`) onto the internal generic marker, keeping
// the variable name so the specializer can group repeated uses.
func (p *Parser) normalizeGenericType(t string) (string, string) {
	if len(p.genericVars) > 0 && p.genericVars[len(p.genericVars)-1][t] {
		return "generic", t
	}
	return t, ""
}

// parseGroupedParams parses a shared-type parameter group inside a function
// or contract signature. There is exactly one spelling:
//
//	(a, b): T
//
// The old inside-type form `(a, b: T)` is rejected. Defaults may be per-name
// (`(a = 1, b, c = 2): T`) and/or one scalar base after the type
// (`(a, b, c = 2): T = 3`). It leaves the cursor at the comma, pipe, or
// return-type colon.
// isParamNameToken reports whether tok can serve as a parameter name at
// this position: a word-like token (identifier or keyword spelling)
// followed by a parameter separator. Structural tokens (`(`, `$`, `@`,
// numbers, strings) never qualify.
func (p *Parser) isParamNameToken(tok Token, next TokenType) bool {
	switch next {
	case TOKEN_ASSIGN, TOKEN_COMMA, TOKEN_PIPE, TOKEN_EQUALS, TOKEN_RPAREN:
	default:
		return false
	}
	if tok.Value == "" {
		return false
	}
	for i, r := range tok.Value {
		isWord := r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (i > 0 && r >= '0' && r <= '9')
		if !isWord {
			return false
		}
	}
	return true
}

func (p *Parser) parseGroupedParams(allowDefaults bool) (groupedParamGroup, bool) {
	var group groupedParamGroup
	startLine := p.current().Line
	p.advance() // (
	p.skipSignatureWhitespace()

	legacyInsideType := false
	var perName []*ASTNode

	for p.current().Type != TOKEN_RPAREN && p.current().Type != TOKEN_EOF {
		if p.current().Type != TOKEN_IDENTIFIER && !p.isParamNameToken(p.current(), p.peek(1).Type) {
			msg := fmt.Sprintf("Expected a parameter name inside the group at line %d", p.current().Line)
			if p.LintMode {
				p.recordErrorAtLine(msg, p.current().Line)
				for p.current().Type != TOKEN_RPAREN && p.current().Type != TOKEN_EOF && p.current().Type != TOKEN_PIPE {
					p.advance()
				}
				if p.current().Type == TOKEN_RPAREN {
					p.advance()
				}
				return group, false
			}
			panic(msg)
		}
		group.names = append(group.names, p.current())
		p.advance()
		p.skipSignatureWhitespace()

		if p.current().Type == TOKEN_EQUALS {
			if !allowDefaults {
				msg := fmt.Sprintf("Contract parameters cannot have default values at line %d", startLine)
				if p.LintMode {
					p.recordErrorAtLine(msg, startLine)
					p.advance()
					_ = p.parseExpression()
					return group, false
				}
				panic(msg)
			}
			p.advance() // =
			p.skipSignatureWhitespace()
			value := p.parseExpression()
			perName = append(perName, value)
			p.skipSignatureWhitespace()
		} else {
			perName = append(perName, nil)
		}

		if p.current().Type == TOKEN_ASSIGN {
			msg := fmt.Sprintf("Grouped parameter type must follow the closing ')': write (a, b): T, not (a, b: T) at line %d", startLine)
			if p.LintMode {
				p.recordErrorAtLine(msg, startLine)
				p.advance()
				p.skipSignatureWhitespace()
				group.typ = p.parseGroupedParamType(startLine)
				p.skipSignatureWhitespace()
				legacyInsideType = true
				break
			}
			panic(msg)
		}
		if p.current().Type == TOKEN_COMMA {
			p.advance()
			p.skipSignatureWhitespace()
			continue
		}
		break
	}

	if len(group.names) == 0 {
		msg := fmt.Sprintf("Grouped parameters need at least one name at line %d", startLine)
		if p.LintMode {
			p.recordErrorAtLine(msg, startLine)
			return group, false
		}
		panic(msg)
	}
	if p.current().Type != TOKEN_RPAREN {
		msg := fmt.Sprintf("Expected ')' to close the parameter group at line %d", p.current().Line)
		if p.LintMode {
			p.recordErrorAtLine(msg, p.current().Line)
			return group, false
		}
		panic(msg)
	}
	p.advance()
	p.skipSignatureWhitespace()
	if legacyInsideType {
		return group, false
	}

	// Canonical outside form: (a, b): T
	if p.current().Type == TOKEN_ASSIGN {
		p.advance()
		p.skipSignatureWhitespace()
		group.typ = p.parseGroupedParamType(startLine)
		p.skipSignatureWhitespace()
	}
	if group.typ == "" {
		msg := fmt.Sprintf("Grouped parameters need a type: write (a, b): T at line %d", startLine)
		if p.LintMode {
			p.recordErrorAtLine(msg, startLine)
			group.typ = "any"
			return group, false
		}
		panic(msg)
	}

	if p.current().Type == TOKEN_EQUALS {
		if !allowDefaults {
			msg := fmt.Sprintf("Contract parameters cannot have default values at line %d", startLine)
			if p.LintMode {
				p.recordErrorAtLine(msg, startLine)
				p.advance()
				_ = p.parseExpression()
				return group, false
			}
			panic(msg)
		}
		p.advance()
		p.skipSignatureWhitespace()
		if p.current().Type == TOKEN_LPAREN {
			p.groupedTupleDefaultError(startLine, "parameters")
			return group, false
		}
		value := p.parseExpression()
		for len(perName) < len(group.names) {
			perName = append(perName, nil)
		}
		for i := range group.names {
			if perName[i] == nil {
				perName[i] = p.copyASTNode(value)
			}
		}
	}

	hasAnyDefault := false
	for _, value := range perName {
		if value != nil {
			hasAnyDefault = true
			break
		}
	}
	if hasAnyDefault {
		group.defaults = perName
	}
	return group, true
}

// parseGroupedParamType parses the shared type of a grouped parameter,
// including the optional `own` ownership prefix.
func (p *Parser) parseGroupedParamType(line int) string {
	ownPrefix := ""
	if p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "own" {
		ownPrefix = "own "
		p.advance()
	}
	if !p.isTypeToken(p.current().Type) {
		msg := fmt.Sprintf("Grouped parameters need a type at line %d", line)
		if p.LintMode {
			p.recordErrorAtLine(msg, line)
			return "any"
		}
		panic(msg)
	}
	return ownPrefix + p.parseComplexReturnType()
}

// Parse function with :: syntax: name :: )params( type: body
// recvParam carries a Go-style receiver (@ (recv T) name), which becomes
// parameter zero; method describes a method/associated definition and is
// recorded on the AST node.
func (p *Parser) parseFunctionWithDoubleColon(name Token, recvParam *ASTNode, method *MethodInfo) *ASTNode {
	startLine := name.Line
	// Function-local name frame (restored on return): locals and params
	// recorded while parsing this body must not shadow zero-arg C calls
	// in functions parsed later.
	defer p.pushKnownVarFrame()()
	savedInSignature := p.inSignature
	p.inSignature = true
	defer func() { p.inSignature = savedInSignature }()
	fn := p.newNode(ASTNode{
		Type:   NODE_FUNCTION,
		Value:  name.Value,
		Line:   name.Line,
		Method: method,
	})

	// Optional function-level generic type parameters: @ name[T, U] |...|
	if p.current().Type == TOKEN_LBRACKET {
		names, constraints := p.parseGenericParamList()
		vars := map[string]bool{}
		for _, name := range names {
			vars[name] = true
		}
		fn.SetGenericParams(names, constraints)
		// Named generic functions always enter the specializer, even when
		// every parameter type is a composite containing T (array[T]).
		fn.HasGenerics = true
		p.genericVars = append(p.genericVars, vars)
		p.genericConstraints = append(p.genericConstraints, constraints)
		defer func() {
			p.genericVars = p.genericVars[:len(p.genericVars)-1]
			p.genericConstraints = p.genericConstraints[:len(p.genericConstraints)-1]
		}()
	}

	// A zero-parameter function still writes empty parameter pipes:
	// `@ main || do`. Without them the parser used to report "Expected '|'"
	// and cascade through the whole body; name the fix once instead and
	// recover with an empty parameter list.
	missingParamPipes := false
	switch p.current().Type {
	case TOKEN_PIPE:
		p.advance()
	case TOKEN_DO, TOKEN_ASSIGN, TOKEN_NEWLINE, TOKEN_VOID,
		TOKEN_INT_TYPE, TOKEN_FLOAT_TYPE, TOKEN_STRING_TYPE, TOKEN_BOOL_TYPE:
		missingParamPipes = true
		msg := fmt.Sprintf("function '%s' needs parameter pipes: write '@ %s || do' for no parameters, or '@ %s |a:int| do'", name.Value, name.Value, name.Value)
		if p.LintMode {
			p.recordErrorFix(msg, p.tokenInsertFix("|| ", "Add empty parameter pipes"))
		} else {
			panic(msg)
		}
	default:
		p.expect(TOKEN_PIPE)
	}
	// While the parameter list is open, `|` closes the signature rather than
	// acting as bitwise-or (a default value may still contain other operators).
	p.inSignature = true

	// Parameters
	params := p.newNode(ASTNode{Type: NODE_BLOCK})
	hasDefaultParam := false                // Track if we've seen a default parameter
	localParamNames := make(map[string]int) // Track params in THIS function only (name -> line)

	// Skip any newlines after opening pipe
	p.skipSignatureWhitespace()

	for !missingParamPipes && p.current().Type != TOKEN_PIPE && p.current().Type != TOKEN_EOF {
		// Skip newlines/indentation between parameters. A wrapped signature
		// continuation is indented, so the tokenizer emits INDENT/DEDENT here
		// too; skipping only NEWLINE broke a group that ended the previous
		// line (`(tint, tint2, amount):int,` then `(life, ...):float|`).
		p.skipSignatureWhitespace()

		// Check if we've reached the closing pipe
		if p.current().Type == TOKEN_PIPE {
			break
		}

		// Shared-type parameter group: (p0, p1, p2): float. Each name
		// becomes an ordinary parameter with its effective default.
		if p.current().Type == TOKEN_LPAREN {
			group, ok := p.parseGroupedParams(true)
			reportedDefaultOrder := false
			for i, groupName := range group.names {
				var defaultValue *ASTNode
				if i < len(group.defaults) {
					defaultValue = group.defaults[i]
				}
				if defaultValue != nil {
					hasDefaultParam = true
				} else if hasDefaultParam && !reportedDefaultOrder {
					msg := fmt.Sprintf("Required parameter '%s' cannot follow default parameters at line %d", groupName.Value, groupName.Line)
					if p.LintMode {
						p.recordErrorAtLine(msg, groupName.Line)
					} else {
						panic(msg)
					}
					reportedDefaultOrder = true
				}
				paramType, genericVar := p.normalizeGenericType(group.typ)
				param := p.newNode(ASTNode{
					Type:         NODE_IDENTIFIER,
					Value:        groupName.Value,
					DataType:     paramType,
					GenericVar:   genericVar,
					DefaultValue: defaultValue,
					Line:         groupName.Line,
					Column:       groupName.Column,
				})
				params.Children = append(params.Children, param)
				if p.LintMode {
					if _, exists := localParamNames[groupName.Value]; exists {
						p.recordErrorAtLine(fmt.Sprintf("parameter name '%s' declared twice; rename one of them", groupName.Value), groupName.Line)
					} else {
						localParamNames[groupName.Value] = groupName.Line
					}
					p.ensureOwnScope()
					if p.functionScope == nil {
						p.functionScope = make(map[string]string)
					}
					p.functionScope[groupName.Value] = group.typ
				}
			}
			if !ok {
				for p.current().Type != TOKEN_PIPE && p.current().Type != TOKEN_COMMA && p.current().Type != TOKEN_EOF {
					p.advance()
				}
				if p.current().Type == TOKEN_COMMA {
					p.advance()
				}
				continue
			}
			p.skipSignatureWhitespace()
			if p.current().Type == TOKEN_COMMA {
				p.advance()
				p.skipSignatureWhitespace()
			} else if p.current().Type != TOKEN_PIPE && p.current().Type != TOKEN_EOF {
				break
			}
			continue
		}

		// Safety check: if current token is not an identifier, break to avoid infinite loop.
		// Word-like keyword tokens are also accepted as parameter names
		// when a separator follows (`|array:int|`, `|on:int, x:int|`):
		// C signatures routinely name parameters after Ahoy keywords, and
		// the C converter emits them verbatim.
		if p.current().Type != TOKEN_IDENTIFIER && !p.isParamNameToken(p.current(), p.peek(1).Type) {
			break
		}

		paramName := p.current()
		p.advance()

		var paramType string
		var defaultValue *ASTNode

		// Check for optional type annotation (after colon)
		if p.current().Type == TOKEN_ASSIGN { // :
			p.advance()

			// Phase 3: `own` prefix marks taking ownership (caller moves, callee frees).
			ownPrefix := ""
			if p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "own" {
				ownPrefix = "own "
				p.advance()
			}
			// A missing or unrecognised type is an implicit generic
			// parameter: the concrete type is inferred at each call site and
			// the backend emits one specialised copy per type tuple.
			if p.isTypeToken(p.current().Type) {
				// Parse complex types like array[int] or dict<string,int>
				paramType = p.parseComplexReturnType()
				if ownPrefix != "" {
					paramType = ownPrefix + paramType
				}
			} else {
				paramType = "generic"
				if ownPrefix != "" {
					paramType = "own generic"
				}
			}
		} else {
			paramType = "generic"
		}

		// Check for default value (= expression)
		if p.current().Type == TOKEN_EQUALS {
			p.advance()
			hasDefaultParam = true

			// Parse the default value expression
			defaultValue = p.parseExpression()
		} else {
			// Non-default parameter after default parameter is an error
			if hasDefaultParam {
				errMsg := fmt.Sprintf("Non-default parameter '%s' cannot follow default parameters at line %d",
					paramName.Value, paramName.Line)
				if p.LintMode {
					p.recordError(errMsg)
				} else {
					panic(errMsg)
				}
			}
		}

		paramType, genericVar := p.normalizeGenericType(paramType)
		param := p.newNode(ASTNode{
			Type:         NODE_IDENTIFIER,
			Value:        paramName.Value,
			DataType:     paramType,
			GenericVar:   genericVar,
			DefaultValue: defaultValue,
			Line:         paramName.Line,
			Column:       paramName.Column,
		})
		params.Children = append(params.Children, param)

		// In lint mode, check for duplicate parameter names within THIS function
		if p.LintMode {
			// Check for duplicate in this function's parameter list
			if _, exists := localParamNames[paramName.Value]; exists {
				errMsg := fmt.Sprintf("parameter name '%s' declared twice; rename one of them", paramName.Value)
				p.recordErrorAtLine(errMsg, paramName.Line)
			} else {
				localParamNames[paramName.Value] = paramName.Line
			}

			// Also register in functionScope for type tracking
			// (ensure first: params of a nested function must not leak
			// into an aliased enclosing scope).
			p.ensureOwnScope()
			if p.functionScope == nil {
				p.functionScope = make(map[string]string)
			}
			p.functionScope[paramName.Value] = paramType
		}

		// Skip any newlines/indentation before comma or closing pipe
		for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
			p.advance()
		}

		if p.current().Type == TOKEN_COMMA {
			p.advance()
			// Skip any newlines/indentation after comma so signatures can
			// wrap across lines.
			for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
				p.advance()
			}
		} else if p.current().Type != TOKEN_PIPE && p.current().Type != TOKEN_EOF {
			// If we're not at a comma, pipe, or EOF, something is wrong - break to avoid infinite loop
			break
		}
	}
	if !missingParamPipes {
		p.expect(TOKEN_PIPE)
	}
	p.inSignature = false

	// Remember at parse time that this function needs monomorphization. The
	// backend can then skip the whole specialisation pass when a program has
	// no generic functions, instead of walking the AST just to find out.
	for _, param := range params.Children {
		if strings.HasPrefix(param.DataType, "generic") {
			fn.HasGenerics = true
			break
		}
	}

	// Go-style receiver: it becomes parameter zero, so the body, the scope
	// tracking and the signature registration below all treat it like any
	// other parameter.
	if recvParam != nil {
		params.Children = append([]*ASTNode{recvParam}, params.Children...)
		if p.LintMode {
			if _, exists := localParamNames[recvParam.Value]; exists {
				p.recordErrorAtLine(fmt.Sprintf("parameter name '%s' declared twice; rename one of them", recvParam.Value), recvParam.Line)
			} else {
				localParamNames[recvParam.Value] = recvParam.Line
			}
			p.ensureOwnScope()
			if p.functionScope == nil {
				p.functionScope = make(map[string]string)
			}
			p.functionScope[recvParam.Value] = recvParam.DataType
		}
	}

	// Parameters (including an unshifted receiver) read as variables,
	// never as same-named zero-arg C calls.
	p.recordKnownParams(params)

	// Return type (optional, can be multiple types separated by comma)
	var returnType string
	var returnTypesArray []string
	if p.current().Type != TOKEN_ASSIGN {
		// Check for 'infer' keyword. Inference was removed as a return type: the
		// LSP, the multi-return checks and every caller want to know exactly what
		// a function returns.
		if p.current().Type == TOKEN_INFER {
			// A generic function is specialised per call site, so its return
			// type can be inferred from each concrete body.
			hasGenericParam := false
			for _, param := range params.Children {
				if strings.HasPrefix(param.DataType, "generic") {
					hasGenericParam = true
					break
				}
			}
			if !hasGenericParam {
				p.recordError("Return type must be explicit: 'infer' is not allowed; write the type (e.g. int, string, void)")
			}
			returnType = "infer"
			p.advance()
		} else if p.current().Type == TOKEN_VOID {
			returnType = "void"
			p.advance()
		} else {
			// Return types, including `N*Type` repetition (e.g. `3*float`).
			returnTypes := p.parseReturnTypeList()

			// Join multiple return types with comma
			if len(returnTypes) > 0 {
				for i, rt := range returnTypes {
					normalized, gv := p.normalizeGenericType(rt)
					if gv != "" {
						returnTypes[i] = normalized
						fn.GenericVar = gv
					}
				}
				returnType = strings.Join(returnTypes, ",")
				returnTypesArray = returnTypes
			}
		}
	}

	// Foreign declaration: `@ name |params| ret extern` — signature only;
	// the definition lives in C. Codegen emits just a prototype, so a
	// converted header can bind a library without import-ing it (and
	// without shadowing its symbols with empty stubs).
	foreign := false
	if p.current().Type == TOKEN_EXTERN {
		foreign = true
		fn.SetForeign(true)
		p.advance()
		if p.current().Type == TOKEN_END {
			p.advance()
		}
		if p.current().Type == TOKEN_NEWLINE {
			p.advance()
		}
		if len(returnTypesArray) > 1 {
			p.recordErrorAtLine("extern functions cannot have multiple return types (the C signature would differ)", name.Line)
		}
		if returnType == "infer" {
			p.recordErrorAtLine("extern functions cannot use 'infer' return type", name.Line)
		}
	}
	var savedFunctionRet string
	var savedFunctionScope map[string]string
	var savedInFunctionBody bool
	var savedFunctionName string
	var savedDeclaredVars map[string]int
	var savedAliased bool
	var body *ASTNode
	if foreign {
		body = p.newNode(ASTNode{Type: NODE_BLOCK, Line: startLine})
	} else {
		// An empty body may omit the marker entirely: `@ f || void $`, including
		// when the `$` sits on the next line.
		if p.current().Type != TOKEN_END {
			lookahead := p.pos
			for lookahead < len(p.tokens) {
				t := p.tokens[lookahead].Type
				if t != TOKEN_NEWLINE && t != TOKEN_INDENT && t != TOKEN_DEDENT {
					break
				}
				lookahead++
			}
			if lookahead < len(p.tokens) && p.tokens[lookahead].Type == TOKEN_END {
				// A wrapped signature can put the closing `|` on an indented
				// continuation and the empty body's `$` on the next line; the
				// tokenizer emits NEWLINE/INDENT/DEDENT in between.
				p.skipSignatureWhitespace()
			} else {
				p.consumeSignatureBodyMarker("a function signature")
			}
		}

		// Skip newline after the signature marker
		if p.current().Type == TOKEN_NEWLINE {
			p.advance()
		}

		// Expect indent for function body
		if p.current().Type == TOKEN_INDENT {
			p.advance()
		}

		if p.LintMode {
			savedFunctionRet = p.currentFunctionRet
			savedFunctionScope = p.functionScope
			savedInFunctionBody = p.inFunctionBody
			savedFunctionName = p.currentFunctionName
			savedAliased = p.scopeAliased
			// Save and clear declaredVars for function scope
			savedDeclaredVars = p.declaredVars
			p.declaredVars = make(map[string]int)
			p.scopeAliased = false
			p.currentFunctionRet = returnType
			p.currentFunctionName = name.Value // Track current function name for recursion detection
			p.inFunctionBody = true            // Mark that we're inside function body
			// Create a COMPLETELY NEW function scope (don't copy from old one)
			// Parameters have already been added to functionScope before we get here,
			// so we need to extract just the current function's parameters and create a new scope
			currentParams := make(map[string]string)
			if params != nil {
				for _, paramNode := range params.Children {
					if paramNode != nil {
						currentParams[paramNode.Value] = paramNode.DataType
					}
				}
			}
			// Create new scope with only current function's parameters
			p.functionScope = currentParams
		}

		// Parse body (function with :: syntax always uses '$')
		p.inSignature = false
		p.blockDepth++ // Opening a multi-line block
		body = p.parseBlockUntilEnd("function", startLine)

		// Track the function-level `$` so a later surplus `$` can point back at
		// the extra `$` that closed the function early. A surplus `$` inside the
		// body closes the function itself (opens still balance), so the only
		// reliable signal is what follows: indented code after the close means
		// the body was cut short.
		if p.LintMode {
			closeLine := startLine
			if p.pos > 0 && p.pos-1 < len(p.tokens) && p.tokens[p.pos-1].Type == TOKEN_END {
				closeLine = p.tokens[p.pos-1].Line
			}
			p.lastFuncName = name.Value
			p.lastFuncStartLine = startLine
			p.lastFuncCloseLine = closeLine
			p.checkEarlyFunctionClose(name.Value, startLine, closeLine)
		}

	}
	// parseBlockUntilEnd already consumes the '$' token and decrements blockDepth

	// In lint mode, restore previous function context
	if p.LintMode {
		if !foreign {
			p.currentFunctionRet = savedFunctionRet
			p.functionScope = savedFunctionScope
			p.inFunctionBody = savedInFunctionBody
			p.currentFunctionName = savedFunctionName
			// Restore declaredVars
			p.declaredVars = savedDeclaredVars
			p.scopeAliased = savedAliased
		}

		// Register function signature for later validation
		paramInfos := []ParameterInfo{}
		if params != nil {
			for _, paramNode := range params.Children {
				if paramNode != nil {
					paramInfos = append(paramInfos, ParameterInfo{
						Name: paramNode.Value,
						Type: paramNode.DataType,
					})
				}
			}
		}

		returnTypesList := []string{}
		isInfer := false
		if returnType == "infer" {
			isInfer = true
		} else if returnType != "" && returnType != "void" {
			// Use the parsed array instead of splitting the string to preserve complex types
			returnTypesList = returnTypesArray
		}

		// Check for duplicate function declaration. A method shares the
		// global namespace under its mangled name, so this one check covers
		// duplicate methods, method-vs-free-function and method-vs-method
		// collisions alike.
		if existing, exists := p.functions[name.Value]; exists {
			errMsg := fmt.Sprintf("Redeclaration of function '%s' (previously declared at line %d)", name.Value, existing.Line)
			if method != nil {
				errMsg = fmt.Sprintf("Duplicate definition of '%s.%s' (previously declared at line %d)", method.Receiver, method.Name, existing.Line)
			}
			p.recordErrorAtLine(errMsg, name.Line)
		}
		// Check if name conflicts with struct
		if existing, exists := p.structs[name.Value]; exists {
			errMsg := fmt.Sprintf("Redeclaration of '%s' as function (previously declared as struct at line %d)", name.Value, existing.Line)
			p.recordErrorAtLine(errMsg, name.Line)
		}
		// Check if name conflicts with enum
		if existing, exists := p.enums[name.Value]; exists {
			errMsg := fmt.Sprintf("Redeclaration of '%s' as function (previously declared as enum at line %d)", name.Value, existing.Line)
			p.recordErrorAtLine(errMsg, name.Line)
		}
		// Check if name conflicts with constant
		if existingLine, exists := p.constants[name.Value]; exists {
			errMsg := fmt.Sprintf("Redeclaration of '%s' as function (previously declared as constant at line %d)", name.Value, existingLine)
			p.recordErrorAtLine(errMsg, name.Line)
		}

		p.functions[name.Value] = &FunctionSignature{
			Name:         name.Value,
			Parameters:   paramInfos,
			ReturnTypes:  returnTypesList,
			IsInfer:      isInfer,
			FunctionNode: fn,
			Line:         name.Line,
		}

		// Validate main function signature if program is declared
		if p.hasProgramDecl && name.Value == "main" {
			if len(paramInfos) > 0 {
				p.recordErrorAtLine("main function cannot have parameters when program is declared", name.Line)
			}
			if returnType != "void" && returnType != "" {
				p.recordErrorAtLine("main function must return void when program is declared", name.Line)
			}
		}
	}

	// Register zero-arg functions for O(1) lookup (must be outside LintMode block)
	// Count params from the parsed params node
	paramCount := 0
	if params != nil {
		paramCount = len(params.Children)
	}
	if paramCount == 0 {
		p.zeroArgFunctions[name.Value] = true
	}

	fn.Children = append(fn.Children, params)
	fn.Children = append(fn.Children, body)
	// Implicit void is still void: codegen uses the node type to know that
	// a call returns nothing (e.g. to discard statement-expression values).
	if returnType == "" {
		fn.DataType = "void"
	} else {
		fn.DataType = returnType
	}

	// Clear function scope after parsing function to prevent parameter names
	// from leaking into global scope
	if p.LintMode {
		p.functionScope = nil
	}

	return fn
}

// checkEarlyFunctionClose emits a single precise diagnostic when the `$` that
// closed @funcName was a surplus `$` inside the body: the code that follows
// is still indented as if inside the function. Without this, the rest of the
// body parses at global scope and produces a cascade of `Variable not
// declared / not allowed at global scope` errors. Top-level declarations
// (@func, struct/enum/...) and EOF after the close are fine.
func (p *Parser) checkEarlyFunctionClose(funcName string, startLine, closeLine int) {
	j := p.pos
	for j < len(p.tokens) {
		t := p.tokens[j].Type
		if t == TOKEN_NEWLINE || t == TOKEN_SEMICOLON || t == TOKEN_INDENT || t == TOKEN_DEDENT {
			j++
			continue
		}
		break
	}
	if j >= len(p.tokens) {
		return
	}
	next := p.tokens[j]
	if next.Type == TOKEN_EOF {
		return
	}
	switch next.Type {
	case TOKEN_AT, TOKEN_STRUCT, TOKEN_ENUM, TOKEN_ALIAS, TOKEN_DISTINCT,
		TOKEN_IMPORT, TOKEN_PROGRAM, TOKEN_END:
		return
	}
	indent := p.sourceLineIndent(next.Line)
	if indent < 0 {
		return
	}
	if indent > 0 {
		p.recordErrorAtLine(fmt.Sprintf("extra $ at line %d closes @%s early (function opened at line %d); code at line %d is indented as if still inside the function — remove the surplus $", closeLine, funcName, startLine, next.Line), closeLine)
	}
}

// Parse tuple assignment (a, b : c, d) or tuple declaration (a, b = c, d)
// parseTupleMemberType consumes one member type inside a tuple type list
// (the :(t1, t2) in `a, b :(t1, t2) = f()`) and returns its full text,
// including an optional balanced [...] group (array[int],
// dict[string,int], buffer[f32], ...). Commas inside brackets do not split
// the member list. Every branch advances, so no input can spin here: a
// composite member used to leave the list loop with no progress and hang
// the parser forever (the early array multi-return hang).
func (p *Parser) parseTupleMemberType() string {
	typ := p.current().Value
	p.advance()
	if p.current().Type != TOKEN_LBRACKET {
		return typ
	}
	typ += "["
	p.advance()
	depth := 1
	for depth > 0 {
		t := p.current()
		if t.Type == TOKEN_EOF {
			p.recordError(fmt.Sprintf("Unterminated type brackets at line %d", t.Line))
			break
		}
		if t.Type == TOKEN_LBRACKET {
			depth++
			typ += "["
			p.advance()
			continue
		}
		if t.Type == TOKEN_RBRACKET {
			depth--
			if depth == 0 {
				p.advance()
				break
			}
			typ += "]"
			p.advance()
			continue
		}
		if t.Type == TOKEN_COMMA {
			typ += ","
			p.advance()
			continue
		}
		typ += t.Value
		p.advance()
	}
	typ += "]"
	return typ
}

// looksLikeTupleBinding reports whether a statement starting with `(` is a
// tuple binding such as `(a, b):float, ok:bool := f()`, rather than a grouped
// local declaration (`(a, b):float = 0.0`) or a parenthesized expression.
func (p *Parser) looksLikeTupleBinding() bool {
	if p.current().Type != TOKEN_LPAREN {
		return false
	}
	saved := p.pos
	defer func() { p.pos = saved }()
	close := p.matchingTokenParen(p.pos)
	if close < 0 {
		return false
	}
	depth := 0
	for i := close + 1; i < len(p.tokens); i++ {
		switch p.tokens[i].Type {
		case TOKEN_NEWLINE, TOKEN_SEMICOLON, TOKEN_END, TOKEN_EOF:
			return false
		case TOKEN_WALRUS:
			return true
		case TOKEN_EQUALS, TOKEN_ASSIGN:
			// `:` followed by a type is fine (`(a, b):float := ...`), but a
			// bare `=` here is a grouped-local initializer.
			if p.tokens[i].Type == TOKEN_EQUALS {
				return false
			}
		case TOKEN_LPAREN, TOKEN_LBRACKET, TOKEN_LBRACE:
			depth++
		case TOKEN_RPAREN, TOKEN_RBRACKET, TOKEN_RBRACE:
			if depth > 0 {
				depth--
			}
		}
	}
	return false
}

// looksLikeTypedTupleBinding reports whether `name: Type, ... := ...` is a
// tuple binding rather than an ordinary typed declaration.
func (p *Parser) looksLikeTypedTupleBinding() bool {
	if p.current().Type != TOKEN_IDENTIFIER || p.peek(1).Type != TOKEN_ASSIGN {
		return false
	}
	if p.peek(2).Type == TOKEN_LPAREN || !p.isTypeToken(p.peek(2).Type) {
		return false // the deprecated `a, b :(int,int)=` form
	}
	saved := p.pos
	defer func() { p.pos = saved }()
	depth := 0
	sawComma := false
	for i := p.pos; i < len(p.tokens); i++ {
		switch p.tokens[i].Type {
		case TOKEN_NEWLINE, TOKEN_SEMICOLON, TOKEN_END, TOKEN_EOF:
			return false
		case TOKEN_COMMA:
			if depth == 0 {
				sawComma = true
			}
		case TOKEN_WALRUS:
			// `a:int, b:int :=` is a tuple binding. A single typed name with
			// `:= switch` also comes here so it gets a targeted diagnostic
			// instead of failing on the type keyword.
			if sawComma {
				return true
			}
			for j := i + 1; j < len(p.tokens); j++ {
				if p.tokens[j].Type == TOKEN_SWITCH {
					return true
				}
				if p.tokens[j].Type == TOKEN_NEWLINE || p.tokens[j].Type == TOKEN_SEMICOLON || p.tokens[j].Type == TOKEN_EOF {
					break
				}
			}
			return false
		case TOKEN_EQUALS, TOKEN_DOT:
			return false
		case TOKEN_LPAREN, TOKEN_LBRACKET, TOKEN_LBRACE:
			depth++
		case TOKEN_RPAREN, TOKEN_RBRACKET, TOKEN_RBRACE:
			if depth > 0 {
				depth--
			}
		}
	}
	return false
}

// looksLikeTupleSwitchBinding reports whether the line is a tuple binding
// whose right-hand side is a switch expression. It is used so `a:int, b:int =
// switch ...` gets a targeted "use :=" error instead of failing later on the
// second type keyword.
func (p *Parser) looksLikeTupleSwitchBinding() bool {
	if p.current().Type != TOKEN_IDENTIFIER && p.current().Type != TOKEN_LPAREN {
		return false
	}
	saved := p.pos
	defer func() { p.pos = saved }()
	depth := 0
	sawComma := false
	for i := p.pos; i < len(p.tokens); i++ {
		switch p.tokens[i].Type {
		case TOKEN_NEWLINE, TOKEN_SEMICOLON, TOKEN_END, TOKEN_EOF:
			return false
		case TOKEN_LPAREN, TOKEN_LBRACKET, TOKEN_LBRACE:
			depth++
		case TOKEN_RPAREN, TOKEN_RBRACKET, TOKEN_RBRACE:
			if depth > 0 {
				depth--
			}
		case TOKEN_COMMA:
			if depth == 0 {
				sawComma = true
			}
		case TOKEN_SWITCH:
			return depth == 0 && sawComma
		}
	}
	return false
}

// looksLikeTupleType reports whether the `: Type` at the current position is
// a type annotation on a tuple target rather than the assignment colon. A
// member access such as `err: std.read_json()` must stay an expression.
func (p *Parser) looksLikeTupleType() bool {
	if p.current().Type != TOKEN_ASSIGN || p.peek(1).Type == TOKEN_LPAREN || !p.isTypeToken(p.peek(1).Type) {
		return false
	}
	depth := 0
	for i := p.pos + 2; i < len(p.tokens); i++ {
		switch p.tokens[i].Type {
		case TOKEN_DOT:
			return false
		case TOKEN_LBRACKET, TOKEN_LANGLE, TOKEN_LPAREN:
			depth++
		case TOKEN_RBRACKET, TOKEN_RANGLE, TOKEN_RPAREN:
			if depth > 0 {
				depth--
			}
		case TOKEN_COMMA, TOKEN_WALRUS, TOKEN_EQUALS, TOKEN_NEWLINE,
			TOKEN_SEMICOLON, TOKEN_END, TOKEN_EOF, TOKEN_INDENT, TOKEN_DEDENT:
			if depth == 0 {
				return true
			}
		}
	}
	return false
}

// parseTupleTargets parses the left-hand side of a tuple binding. Each target
// is `name`, `name: Type`, or a shared-type group `(a, b, c): Type`. Types are
// optional; when omitted they are inferred from the right-hand side.
func (p *Parser) parseTupleTargets() *ASTNode {
	targets := p.newNode(ASTNode{Type: NODE_BLOCK})

	for {
		oldPos := p.pos
		if p.current().Type == TOKEN_LPAREN {
			p.advance() // (
			names := []Token{}
			for p.current().Type != TOKEN_RPAREN && p.current().Type != TOKEN_EOF {
				if p.current().Type != TOKEN_IDENTIFIER {
					break
				}
				names = append(names, p.expect(TOKEN_IDENTIFIER))
				if p.current().Type == TOKEN_COMMA {
					p.advance()
				}
			}
			p.expect(TOKEN_RPAREN)
			typ := ""
			if p.looksLikeTupleType() {
				p.advance()
				typ = p.parseComplexReturnType()
			}
			for _, name := range names {
				targets.Children = append(targets.Children, p.newNode(ASTNode{
					Type: NODE_IDENTIFIER, Value: name.Value, DataType: typ,
					Line: name.Line, Column: name.Column,
				}))
			}
		} else {
			name := p.expect(TOKEN_IDENTIFIER)
			typ := ""
			if p.looksLikeTupleType() {
				p.advance()
				typ = p.parseComplexReturnType()
			}
			targets.Children = append(targets.Children, p.newNode(ASTNode{
				Type: NODE_IDENTIFIER, Value: name.Value, DataType: typ,
				Line: name.Line, Column: name.Column,
			}))
		}

		if p.current().Type == TOKEN_COMMA {
			p.advance()
			continue
		}
		if p.pos == oldPos {
			break
		}
		break
	}
	return targets
}

// maxReturnRepeat bounds `N*Type` expansion so a malformed count cannot
// allocate an unbounded return-type list.
const maxReturnRepeat = 256

// parseReturnTypeList parses a comma-separated list of return types. A count
// prefix `N*Type` (e.g. `3*float`) expands into N copies of Type at parse
// time, so the checker and codegen only ever see ordinary return types.
func (p *Parser) parseReturnTypeList() []string {
	var types []string
	for {
		if p.current().Type == TOKEN_NUMBER && p.peek(1).Type == TOKEN_MULTIPLY &&
			p.isTypeToken(p.peek(2).Type) {
			n, err := strconv.Atoi(p.current().Value)
			if err != nil || n <= 0 {
				break
			}
			if n > maxReturnRepeat {
				p.recordErrorAtLine(fmt.Sprintf("return type count %d exceeds the maximum of %d", n, maxReturnRepeat), p.current().Line)
				n = maxReturnRepeat
			}
			p.advance() // count
			p.advance() // *
			typ := p.parseComplexReturnType()
			for i := 0; i < n; i++ {
				types = append(types, typ)
			}
		} else if p.isTypeToken(p.current().Type) {
			types = append(types, p.parseComplexReturnType())
		} else {
			break
		}
		if p.current().Type == TOKEN_COMMA {
			p.advance()
			for p.current().Type == TOKEN_NEWLINE {
				p.advance()
			}
			continue
		}
		break
	}
	return types
}

func (p *Parser) parseTupleAssignment() *ASTNode {
	// Parse left side: names, per-name types, and shared-type groups.
	line := p.current().Line
	leftSide := p.parseTupleTargets()

	// Determine assignment type
	assignOp := p.current().Type
	isWalrus := (assignOp == TOKEN_WALRUS)

	// A switch RHS has one binding operator per result count. Diagnose the
	// wrong operator up front, before the `:`/`=` branches produce a second,
	// less helpful "undeclared variable" error.
	switchRHS := false
	for j := p.pos + 1; j < len(p.tokens); j++ {
		if p.tokens[j].Type == TOKEN_SWITCH {
			switchRHS = true
			break
		}
		if p.tokens[j].Type == TOKEN_NEWLINE || p.tokens[j].Type == TOKEN_SEMICOLON ||
			p.tokens[j].Type == TOKEN_END || p.tokens[j].Type == TOKEN_EOF {
			break
		}
	}
	switchOpError := false
	if switchRHS {
		if len(leftSide.Children) > 1 && !isWalrus {
			p.recordErrorAtLine("multiple return values from a switch need ':=' (write `a:int, b:int := switch ...`)", line)
			switchOpError = true
		} else if len(leftSide.Children) == 1 && isWalrus {
			p.recordErrorAtLine("a single return value from a switch uses '=' (write `a:int= switch ...`)", line)
			switchOpError = true
		}
	}

	// Check for typed tuple declaration: :(type, type)=
	if assignOp == TOKEN_ASSIGN && p.peek(1).Type == TOKEN_LPAREN {
		p.recordWarningAtLine("positional tuple types `:(int, int)=` are deprecated; write typed names instead, e.g. `a:int, b:int := f()`", line, 1)
		// This is :(type1, type2)= syntax - parse types
		p.advance() // consume :
		p.advance() // consume (

		typeIndex := 0
		for p.current().Type != TOKEN_RPAREN && p.current().Type != TOKEN_EOF {
			// Parse type (composite member types keep their [...] group)
			if p.current().Type == TOKEN_INT_TYPE || p.current().Type == TOKEN_FLOAT_TYPE ||
				p.current().Type == TOKEN_STRING_TYPE || p.current().Type == TOKEN_BOOL_TYPE ||
				p.current().Type == TOKEN_CHAR_TYPE || p.current().Type == TOKEN_DICT_TYPE ||
				p.current().Type == TOKEN_ARRAY_TYPE ||
				p.current().Type == TOKEN_IDENTIFIER {

				fullType := p.parseTupleMemberType()
				if typeIndex < len(leftSide.Children) {
					leftSide.Children[typeIndex].DataType = fullType
				}
				typeIndex++
			} else if p.current().Type != TOKEN_RPAREN && p.current().Type != TOKEN_EOF {
				// Unknown token inside the list: skip it so a malformed
				// member can never stall the loop; the checker reports it.
				p.advance()
			}

			if p.current().Type == TOKEN_COMMA {
				p.advance()
			}
		}
		p.expect(TOKEN_RPAREN)

		// Now expect =
		if p.current().Type == TOKEN_EQUALS {
			p.advance()
		} else {
			p.recordError(fmt.Sprintf("Expected '=' after type specification at line %d", p.current().Line))
		}

		// In lint mode, track new variable declarations
		if p.LintMode {
			for _, idNode := range leftSide.Children {
				varName := idNode.Value
				// Skip _ placeholder - it's not a real variable
				if varName == "_" {
					continue
				}
				if existingLine, exists := p.declaredVars[varName]; exists {
					errMsg := fmt.Sprintf("Variable '%s' already declared on line %d; use '=' to update variable", varName, existingLine)
					p.recordErrorAtLine(errMsg, line)
				} else {
					p.ensureOwnScope()
					p.declaredVars[varName] = line
				}
			}
		}
	} else if assignOp == TOKEN_ASSIGN || assignOp == TOKEN_EQUALS || assignOp == TOKEN_WALRUS {
		if assignOp != TOKEN_WALRUS {
			p.recordWarningAtLine(fmt.Sprintf("tuple bindings must use ':='; the '%s' form is deprecated", tokenTypeName(assignOp)), line, 1)
		}
		p.advance() // consume :, =, or :=

		// Check for typed tuple after = or := (shouldn't happen but handle for completeness)
		if p.current().Type == TOKEN_LPAREN {
			p.recordWarningAtLine("positional tuple types `:(int, int)=` are deprecated; write typed names instead, e.g. `a:int, b:int := f()`", line, 1)
			// This is :(type1, type2)= syntax - parse types
			p.advance() // consume (
			typeIndex := 0
			for p.current().Type != TOKEN_RPAREN && p.current().Type != TOKEN_EOF {
				// Parse type (composite member types keep their [...] group)
				if p.current().Type == TOKEN_INT_TYPE || p.current().Type == TOKEN_FLOAT_TYPE ||
					p.current().Type == TOKEN_STRING_TYPE || p.current().Type == TOKEN_BOOL_TYPE ||
					p.current().Type == TOKEN_CHAR_TYPE || p.current().Type == TOKEN_DICT_TYPE ||
					p.current().Type == TOKEN_ARRAY_TYPE ||
					p.current().Type == TOKEN_IDENTIFIER {

					fullType := p.parseTupleMemberType()
					if typeIndex < len(leftSide.Children) {
						leftSide.Children[typeIndex].DataType = fullType
					}
					typeIndex++
				} else if p.current().Type != TOKEN_RPAREN && p.current().Type != TOKEN_EOF {
					// Unknown token inside the list: skip it so a malformed
					// member can never stall the loop; the checker reports it.
					p.advance()
				}

				if p.current().Type == TOKEN_COMMA {
					p.advance()
				}
			}
			p.expect(TOKEN_RPAREN)

			// Now expect =
			if p.current().Type == TOKEN_EQUALS {
				p.advance()
			}
		} else if isWalrus {
			// := for tuples: smart declare-or-reassign
			// For each variable, check if it exists, and declare if not
			// Store existing types for validation later
			if p.LintMode {
				for _, idNode := range leftSide.Children {
					varName := idNode.Value
					// Skip _ placeholder
					if varName == "_" {
						continue
					}
					exists := false
					var existingType string

					// Check function scope
					if p.functionScope != nil {
						if vType, ok := p.functionScope[varName]; ok {
							exists = true
							existingType = vType
						}
					}
					// Check global scope
					if !exists {
						if vType, ok := p.variableTypes[varName]; ok {
							exists = true
							existingType = vType
						}
					}
					// Check declaredVars
					if !exists {
						if _, ok := p.declaredVars[varName]; ok {
							exists = true
							// Try to get type
							if vType, ok := p.variableTypes[varName]; ok {
								existingType = vType
							} else if p.functionScope != nil {
								if vType, ok := p.functionScope[varName]; ok {
									existingType = vType
								}
							}
						}
					}

					// If doesn't exist, declare it
					if !exists {
						p.ensureOwnScope()
						p.declaredVars[varName] = line
					}
					// Store existing type for validation (if reassigning)
					if exists && existingType != "" {
						idNode.DataType = existingType
					}
				}
			}
		} else if assignOp == TOKEN_ASSIGN {
			// : for tuples: pure declaration
			// In lint mode, track new variable declarations
			if p.LintMode {
				for _, idNode := range leftSide.Children {
					varName := idNode.Value
					// Skip _ placeholder
					if varName == "_" {
						continue
					}
					if existingLine, exists := p.declaredVars[varName]; exists {
						errMsg := fmt.Sprintf("Variable '%s' already declared on line %d; use '=' to update variable", varName, existingLine)
						p.recordErrorAtLine(errMsg, line)
					} else {
						p.ensureOwnScope()
						p.declaredVars[varName] = line
					}
				}
			}
		} else {
			// = for tuples: pure reassignment
			// In lint mode, check that all variables exist
			if p.LintMode {
				for _, idNode := range leftSide.Children {
					varName := idNode.Value
					// Skip _ placeholder - it's always allowed
					if varName == "_" {
						continue
					}
					exists := false

					// Check function scope
					if p.functionScope != nil {
						if _, ok := p.functionScope[varName]; ok {
							exists = true
						}
					}
					// Check global scope
					if !exists {
						if _, ok := p.variableTypes[varName]; ok {
							exists = true
						}
					}
					// Check declaredVars
					if !exists {
						if _, ok := p.declaredVars[varName]; ok {
							exists = true
						}
					}

					if !exists && !switchOpError {
						errMsg := "Can't assign to undeclared variable; use walrus ':=' for tuple bindings (declare-or-reassign)."
						p.recordErrorAtLine(errMsg, line)
					}
				}
			}
		}
	} else {
		p.recordError(fmt.Sprintf("Expected '=', ':=', or ':' in tuple assignment at line %d", line))
		return nil
	}

	// Parse right side (expressions)
	// Use parsePrimaryExpression to avoid triggering assignment checks in parseExpression
	rightSide := p.newNode(ASTNode{Type: NODE_BLOCK})

	for {
		oldPos := p.pos
		var expr *ASTNode

		// Directly parse primary expression to avoid assignment parsing issues
		expr = p.parsePrimaryExpression()

		rightSide.Children = append(rightSide.Children, expr)

		if p.current().Type == TOKEN_COMMA {
			p.advance()
		} else {
			break
		}

		// Safety check
		if p.pos == oldPos {
			break
		}
	}

	// Validate tuple assignment in lint mode
	if p.LintMode {
		// Check if any left-side variable lacks explicit type when right side is switch
		if len(rightSide.Children) == 1 && rightSide.Children[0].Type == NODE_SWITCH_STATEMENT {
			hasAllTypes := true
			for _, target := range leftSide.Children {
				if target.DataType == "" {
					hasAllTypes = false
					break
				}
			}
			if !hasAllTypes {
				errMsg := fmt.Sprintf("Tuple binding from switch requires explicit types (e.g. `a:int, b:string :=`) at line %d", line)
				p.recordError(errMsg)
			}
		}

		p.validateTupleAssignment(leftSide, rightSide, line)
	}

	return p.newNode(ASTNode{
		Type:     NODE_TUPLE_ASSIGNMENT,
		Line:     line,
		Children: []*ASTNode{leftSide, rightSide},
	})
}

// Parse alias declaration: alias name: type
func (p *Parser) parseAliasDeclaration() *ASTNode {
	startLine := p.current().Line
	p.expect(TOKEN_ALIAS)

	name := p.expect(TOKEN_IDENTIFIER)
	p.expect(TOKEN_ASSIGN) // :

	// Parse the type being aliased. parseComplexReturnType covers function
	// types, array[...] / dict<...>, generic instantiations, dotted names
	// and pointer suffixes uniformly, including array[fn|...|->...].
	var aliasedType string
	if p.isTypeToken(p.current().Type) || p.current().Type == TOKEN_FN {
		aliasedType = p.parseComplexReturnType()
	} else {
		errMsg := fmt.Sprintf("Expected type after 'alias %s:' at line %d", name.Value, startLine)
		if p.LintMode {
			p.recordError(errMsg)
			aliasedType = "int" // default
		} else {
			panic(errMsg)
		}
	}

	// Register the alias in the type system
	if p.typeAliases == nil {
		p.typeAliases = make(map[string]string)
	}
	p.typeAliases[name.Value] = aliasedType

	return p.newNode(ASTNode{
		Type:     NODE_ALIAS_DECLARATION,
		Value:    name.Value,
		DataType: aliasedType,
		Line:     startLine,
	})
}

// Parse distinct declaration: distinct Name: basetype $
// A newtype with the base's layout but strict checking: only the same
// distinct name (or a literal of the base kind, or an explicit Name(x)
// conversion) flows into it. v1 bases are plain builtin/named types
// (no array[...] nesting).
func (p *Parser) parseDistinctDeclaration() *ASTNode {
	startLine := p.current().Line
	p.expect(TOKEN_DISTINCT)

	name := p.expect(TOKEN_IDENTIFIER)
	p.expect(TOKEN_ASSIGN) // :

	baseType := ""
	if p.current().Type == TOKEN_INT_TYPE || p.current().Type == TOKEN_FLOAT_TYPE ||
		p.current().Type == TOKEN_STRING_TYPE || p.current().Type == TOKEN_BOOL_TYPE ||
		p.current().Type == TOKEN_CHAR_TYPE || p.current().Type == TOKEN_IDENTIFIER {
		baseType = p.current().Value
		p.advance()
	} else {
		errMsg := fmt.Sprintf("Expected base type after 'distinct %s:' at line %d", name.Value, startLine)
		if p.LintMode {
			p.recordError(errMsg)
			baseType = "int" // default
		} else {
			panic(errMsg)
		}
	}

	// Register the distinct type (name -> base)
	if p.distinctTypes == nil {
		p.distinctTypes = make(map[string]string)
	}
	p.distinctTypes[name.Value] = baseType

	return p.newNode(ASTNode{
		Type:     NODE_DISTINCT_DECLARATION,
		Value:    name.Value,
		DataType: baseType,
		Line:     startLine,
	})
}

// Parse struct declaration
func (p *Parser) parseJsonStructDeclaration() *ASTNode {
	// Parse struct:json name:
	firstToken := p.current()

	if firstToken.Type == TOKEN_STRUCT {
		// struct:json syntax
		p.expect(TOKEN_STRUCT)     // "struct"
		p.expect(TOKEN_ASSIGN)     // ":"
		p.expect(TOKEN_IDENTIFIER) // "json"

		// Now parse the struct name and body
		var name Token
		if p.current().Type == TOKEN_IDENTIFIER {
			name = p.current()
			p.advance()
		} else {
			name = p.expect(TOKEN_IDENTIFIER)
		}
		p.expect(TOKEN_ASSIGN)

		struc := p.newNode(ASTNode{
			Type:     NODE_STRUCT_DECLARATION,
			Value:    name.Value,
			Line:     name.Line,
			DataType: "json", // Mark this as a JSON struct
		})

		// Parse struct fields (same as regular struct)
		p.skipNewlines()
		if p.current().Type == TOKEN_INDENT {
			p.advance()
		}

		// Parse fields with field field:type syntax
		for p.current().Type == TOKEN_IDENTIFIER || p.current().Type == TOKEN_NUMBER {
			fieldName := p.current()
			p.advance()

			// Expect the field name again (JSON mapping)
			if p.current().Type == TOKEN_IDENTIFIER && p.current().Value == fieldName.Value {
				p.advance() // Consume duplicate name
			}

			// Expect : and type
			p.expect(TOKEN_ASSIGN)
			fieldType := p.current().Value
			p.advance()

			field := p.newNode(ASTNode{
				Type:     NODE_IDENTIFIER,
				Value:    fieldName.Value,
				DataType: fieldType,
				Line:     fieldName.Line,
			})
			struc.Children = append(struc.Children, field)

			// Skip optional delimiters
			for p.current().Type == TOKEN_COMMA || p.current().Type == TOKEN_SEMICOLON || p.current().Type == TOKEN_NEWLINE {
				p.advance()
			}

			if p.current().Type == TOKEN_DEDENT {
				p.advance()
				break
			}
		}

		// Consume $ if present
		if p.current().Type == TOKEN_END {
			p.advance()
		}

		return struc
	}

	return nil
}

// isReservedFieldKeyword reports whether tt is a keyword that cannot be used
// as a struct field name. Builtin type names (int, float, string, ...) are
// allowed as field names and are excluded; everything else that the tokenizer
// produces as a keyword (if/then/loop/when/import/struct/enum/type/...) is
// reserved.
func isReservedFieldKeyword(tt TokenType) bool {
	switch tt {
	case TOKEN_IF, TOKEN_ELSE, TOKEN_ELIF, TOKEN_ELSEIF, TOKEN_ANIF, TOKEN_SWITCH,
		TOKEN_LOOP, TOKEN_IN, TOKEN_TO, TOKEN_TILL, TOKEN_WHILE, TOKEN_UNTIL,
		TOKEN_FUNC, TOKEN_FN, TOKEN_RETURN, TOKEN_IMPORT, TOKEN_PROGRAM,
		TOKEN_WHEN, TOKEN_AHOY, TOKEN_PRINT, TOKEN_LOG, TOKEN_PANIC,
		TOKEN_IS, TOKEN_NOT, TOKEN_OR, TOKEN_AND, TOKEN_THEN, TOKEN_ON,
		TOKEN_TRUE, TOKEN_FALSE, TOKEN_NULL, TOKEN_ENUM, TOKEN_STRUCT, TOKEN_TYPE,
		TOKEN_ALIAS, TOKEN_DISTINCT, TOKEN_CONTRACT, TOKEN_DO, TOKEN_HALT,
		TOKEN_NEXT, TOKEN_GOTO, TOKEN_ASSERT, TOKEN_DEFER, TOKEN_INFER,
		TOKEN_VOID, TOKEN_ANY_TYPE,
		TOKEN_BAND, TOKEN_BOR, TOKEN_BXOR, TOKEN_BNOT, TOKEN_SHL, TOKEN_SHR:
		return true
	}
	return false
}

// reservedFieldMessage returns the helpful diagnostic for a reserved struct
// field name. `type` gets a concrete suggestion because it is the common
// real-world case (input bindings, AST nodes); everything else gets a generic
// rename hint.
func reservedFieldMessage(name string) string {
	if name == "type" {
		return "field name 'type' is reserved, use 'kind' or 'binding_type' instead"
	}
	return fmt.Sprintf("field name '%s' is reserved, rename it (e.g. '%s_' or '%s_field')", name, name, name)
}

// parseReservedStructField consumes a `keyword: type [= default]` field where
// the field name is a reserved keyword. It assumes the current token is the
// reserved keyword and peek(1) is ':'. It records the helpful diagnostic and
// returns the field node so parsing can continue without a cascade.
func (p *Parser) parseReservedStructField() *ASTNode {
	tok := p.current()
	msg := reservedFieldMessage(tok.Value)
	if p.LintMode {
		p.recordErrorAtLine(msg, tok.Line)
	} else {
		panic(msg + fmt.Sprintf(" at line %d", tok.Line))
	}
	fieldName := tok.Value
	fieldLine := tok.Line
	p.advance() // consume reserved keyword
	p.advance() // consume ':'

	fieldType, defaultValue := p.parseStructFieldTypeAfterColon()

	// Skip optional delimiters
	for p.current().Type == TOKEN_COMMA || p.current().Type == TOKEN_SEMICOLON || p.current().Type == TOKEN_NEWLINE {
		p.advance()
	}

	return p.newNode(ASTNode{
		Type:         NODE_IDENTIFIER,
		Value:        fieldName,
		DataType:     fieldType,
		Line:         fieldLine,
		DefaultValue: defaultValue,
	})
}

// parsePointerSuffix consumes a `*` suffix on a struct field type and returns
// the pointer type. A struct field that holds a reference to another struct
// no longer copies it, which is what makes a component-style layout (a small
// core plus per-kind components) expressible at all. The C side already
// maps `Ext*` to `Ext*`.
// checkBufferElem rejects buffer element spellings with no lane. A
// buffer[u8] (or any other future spelling) used to parse and then
// silently store as float32; an explicit error beats quiet loss.
func (p *Parser) checkBufferElem(elem string) {
	if elem == "f32" || elem == "int" {
		return
	}
	if p.LintMode {
		p.recordError(fmt.Sprintf("Unknown buffer type 'buffer[%s]'; write buffer[f32] or buffer[int]", elem))
	} else {
		panic(fmt.Sprintf("Unknown buffer type 'buffer[%s]'; write buffer[f32] or buffer[int] (line %d)", elem, p.current().Line))
	}
}

func (p *Parser) parsePointerSuffix(fieldType string) string {
	// `**` lexes as POWER: `char**` is two stars, not exponentiation.
	// Alternating runs (`char* + **`, `char** **`) are possible with
	// spaces, so drain both token kinds until neither remains.
	for p.current().Type == TOKEN_MULTIPLY || p.current().Type == TOKEN_POWER {
		if p.current().Type == TOKEN_POWER {
			fieldType += "**"
		} else {
			fieldType += "*"
		}
		p.advance()
	}
	return fieldType
}

// parseStructFieldTypeAfterColon parses the type (and optional `= default`)
// after the ':' of a struct field. The colon is already consumed.
func (p *Parser) parseStructFieldTypeAfterColon() (string, *ASTNode) {
	fieldType, ok := p.parseStructFieldType()
	if !ok {
		msg := "Expected a type after ':'"
		if p.LintMode {
			p.recordError(msg)
		} else {
			panic(fmt.Sprintf("%s at line %d", msg, p.current().Line))
		}
		fieldType = "int"
	}

	var defaultValue *ASTNode
	if p.current().Type == TOKEN_EQUALS {
		p.advance() // consume =
		defaultValue = p.parseStructFieldDefaultValue(fieldType)
	}
	return fieldType, defaultValue
}

// parseStructFieldType parses one struct field type without consuming a
// following `= default`. It reports false when the current token cannot start
// a type; callers turn that into a targeted missing-type diagnostic.
func (p *Parser) parseStructFieldType() (string, bool) {
	var fieldType string

	switch p.current().Type {
	case TOKEN_FN:
		fieldType = p.parseFunctionTypeString()
	case TOKEN_ARRAY_TYPE:
		fieldType = "array"
		p.advance()
		if p.current().Type == TOKEN_LBRACKET {
			p.advance() // consume [
			element := p.parseComplexReturnType()
			fieldType += "[" + element + "]"
			p.expect(TOKEN_RBRACKET)
		}
	case TOKEN_DICT_TYPE:
		fieldType = "dict"
		p.advance()
		if p.current().Type == TOKEN_LANGLE {
			p.advance() // consume <
			keyType := p.parseComplexReturnType()
			valType := ""
			if p.current().Type == TOKEN_COMMA {
				p.advance()
				valType = p.parseComplexReturnType()
			}
			fieldType += "<" + keyType
			if valType != "" {
				fieldType += "," + valType
			}
			p.expect(TOKEN_RANGLE)
			fieldType += ">"
		}
	case TOKEN_IDENTIFIER:
		switch {
		case p.current().Value == "view" && p.peek(1).Type == TOKEN_LBRACKET:
			// Non-owning view field: view[int] / view[string].
			p.advance() // view
			p.advance() // [
			elem := p.current().Value
			p.advance()
			p.expect(TOKEN_RBRACKET)
			fieldType = fmt.Sprintf("view[%s]", elem)
		case p.current().Value == "buffer" && p.peek(1).Type == TOKEN_LBRACKET:
			// Flat buffer field: buffer[f32] or buffer[int].
			fieldType = "buffer"
			p.advance()
			p.advance() // [
			p.checkBufferElem(p.current().Value)
			if p.current().Type == TOKEN_ARRAY_TYPE || p.current().Type == TOKEN_DICT_TYPE {
				// Nested collection element type (`array[array[T]]`).
				inner, _ := p.parseStructFieldType()
				fieldType += "[" + inner + "]"
			} else {
				elem := p.parseComplexReturnType()
				fieldType += "[" + elem + "]"
			}
			p.expect(TOKEN_RBRACKET)
		default:
			fieldType = p.current().Value
			p.advance()
			if p.current().Type == TOKEN_LBRACKET {
				fieldType = p.parseGenericTypeSuffix(fieldType)
			}
		}
	case TOKEN_INT_TYPE, TOKEN_FLOAT_TYPE, TOKEN_STRING_TYPE,
		TOKEN_BOOL_TYPE, TOKEN_CHAR_TYPE, TOKEN_ANY_TYPE:
		fieldType = p.current().Value
		p.advance()
	default:
		return "", false
	}

	fieldType = p.parsePointerSuffix(fieldType)
	return fieldType, true
}

// missingStructFieldType reports the old `bname, state: string` mistake
// instead of silently treating `bname` as an int field.
func (p *Parser) missingStructFieldType(name Token) {
	msg := fmt.Sprintf("struct field '%s' has no type; write '%s: T' or group fields as '(%s, other): T'", name.Value, name.Value, name.Value)
	if p.current().Type == TOKEN_COMMA {
		msg = fmt.Sprintf("struct field '%s' has no type; did you mean a group such as '(%s, other): T'?", name.Value, name.Value)
	}
	if p.LintMode {
		p.recordErrorAtLine(msg, name.Line)
		return
	}
	panic(msg + fmt.Sprintf(" (line %d)", name.Line))
}

// skipGroupedFieldWhitespace crosses wrapped indentation inside a multi-line
// grouped field such as (a, b,
//
//	c): T.
func (p *Parser) skipGroupedFieldWhitespace() {
	for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT || p.current().Type == TOKEN_SEMICOLON {
		p.advance()
	}
}

// parseGroupedStructFields parses a shared-type field group inside a struct
// body and expands it into one ordinary field node per name. Defaults may be
// per-name ((a = 1, b, c = 2): T) and/or one scalar base after the type.
func (p *Parser) parseGroupedStructFields() []*ASTNode {
	startLine := p.current().Line
	p.advance() // (

	var names []Token
	var statics []bool
	var perName []*ASTNode

	for p.current().Type != TOKEN_RPAREN && p.current().Type != TOKEN_EOF {
		p.skipGroupedFieldWhitespace()
		if p.current().Type == TOKEN_RPAREN {
			break
		}
		// A grouped field may be static: (#shared, #counter): int. The
		// marker is per name, so a group can mix static and instance
		// storage when that is genuinely what the author wants.
		isStatic := false
		if p.current().Type == TOKEN_HASH {
			isStatic = true
			p.advance()
			p.skipGroupedFieldWhitespace()
		}
		if p.current().Type != TOKEN_IDENTIFIER {
			msg := fmt.Sprintf("Expected a struct field name inside the group at line %d", p.current().Line)
			if p.LintMode {
				p.recordErrorAtLine(msg, p.current().Line)
				for p.current().Type != TOKEN_RPAREN && p.current().Type != TOKEN_EOF {
					p.advance()
				}
				break
			}
			panic(msg)
		}
		names = append(names, p.current())
		statics = append(statics, isStatic)
		p.advance()
		p.skipGroupedFieldWhitespace()

		if p.current().Type == TOKEN_EQUALS {
			p.advance() // =
			p.skipGroupedFieldWhitespace()
			value := p.parseExpression()
			if value == nil {
				msg := fmt.Sprintf("Expected a default value for '%s' at line %d", names[len(names)-1].Value, names[len(names)-1].Line)
				if p.LintMode {
					p.recordErrorAtLine(msg, names[len(names)-1].Line)
				} else {
					panic(msg)
				}
			}
			perName = append(perName, value)
			p.skipGroupedFieldWhitespace()
		} else {
			perName = append(perName, nil)
		}

		if p.current().Type == TOKEN_COMMA {
			p.advance()
			continue
		}
		break
	}

	if len(names) == 0 {
		msg := fmt.Sprintf("Grouped struct fields need at least one name at line %d", startLine)
		if p.LintMode {
			p.recordErrorAtLine(msg, startLine)
		} else {
			panic(msg)
		}
	}
	if p.current().Type != TOKEN_RPAREN {
		msg := fmt.Sprintf("Expected ')' to close grouped struct fields at line %d", startLine)
		if p.LintMode {
			p.recordErrorAtLine(msg, startLine)
			return nil
		}
		panic(msg)
	}
	p.advance()
	p.skipGroupedFieldWhitespace()
	if p.current().Type != TOKEN_ASSIGN {
		msg := fmt.Sprintf("Expected ':' after grouped struct fields at line %d", startLine)
		if p.LintMode {
			p.recordErrorAtLine(msg, startLine)
			return nil
		}
		panic(msg)
	}
	p.advance() // :
	p.skipGroupedFieldWhitespace()

	fieldType, ok := p.parseStructFieldType()
	if !ok {
		msg := fmt.Sprintf("Grouped struct fields need a type after ':' at line %d", startLine)
		if p.LintMode {
			p.recordErrorAtLine(msg, startLine)
			fieldType = "int"
		} else {
			panic(msg)
		}
	}
	p.skipGroupedFieldWhitespace()

	var scalarDefault *ASTNode
	if p.current().Type == TOKEN_EQUALS {
		p.advance() // =
		p.skipGroupedFieldWhitespace()
		if p.current().Type == TOKEN_LPAREN {
			p.groupedTupleDefaultError(startLine, "struct fields")
		} else {
			scalarDefault = p.parseStructFieldDefaultValue(fieldType)
			if scalarDefault == nil {
				msg := fmt.Sprintf("Expected a default value for grouped struct fields at line %d", startLine)
				if p.LintMode {
					p.recordErrorAtLine(msg, p.current().Line)
				} else {
					panic(msg)
				}
			}
		}
	}

	if scalarDefault != nil {
		for len(perName) < len(names) {
			perName = append(perName, nil)
		}
		for i := range names {
			if perName[i] == nil {
				perName[i] = p.copyASTNode(scalarDefault)
			}
		}
	}

	fields := make([]*ASTNode, 0, len(names))
	for i, name := range names {
		var defaultValue *ASTNode
		if i < len(perName) {
			defaultValue = perName[i]
		}
		fields = append(fields, p.newNode(ASTNode{
			Type:         NODE_IDENTIFIER,
			Value:        name.Value,
			DataType:     fieldType,
			Line:         name.Line,
			DefaultValue: defaultValue,
			IsStatic:     statics[i],
			IsConst:      isScreamingSnakeCase(name.Value),
		}))
	}
	return fields
}

// groupedTupleDefaultError rejects the removed `= (v1, v2, ...)` group
// default and points at the per-name spelling.
func (p *Parser) groupedTupleDefaultError(line int, what string) {
	msg := fmt.Sprintf("Tuple defaults for grouped %s were removed; write one default per name instead, e.g. (a = 1, b = 2): T at line %d", what, line)
	if p.LintMode {
		p.recordErrorAtLine(msg, line)
		p.skipBalancedParens()
		return
	}
	panic(msg)
}

func (p *Parser) skipBalancedParens() {
	if p.current().Type != TOKEN_LPAREN {
		return
	}
	depth := 0
	for p.current().Type != TOKEN_EOF {
		switch p.current().Type {
		case TOKEN_LPAREN:
			depth++
		case TOKEN_RPAREN:
			depth--
			if depth == 0 {
				p.advance()
				return
			}
		}
		p.advance()
	}
}

// parseStructFieldDefaultValue parses a struct field `= default` value.
func (p *Parser) parseStructFieldDefaultValue(fieldType string) *ASTNode {
	switch {
	case p.current().Type == TOKEN_AMPERSAND && p.peek(1).Type == TOKEN_IDENTIFIER:
		ampLine := p.current().Line
		p.advance() // &
		fnName := p.current().Value
		p.advance() // name
		return p.newNode(ASTNode{
			Type:  NODE_UNARY_OP,
			Value: "&",
			Line:  ampLine,
			Children: []*ASTNode{{
				Type:  NODE_IDENTIFIER,
				Value: fnName,
				Line:  ampLine,
			}},
		})
	case p.current().Type == TOKEN_NUMBER:
		n := p.newNode(ASTNode{Type: NODE_NUMBER, Value: p.current().Value, Line: p.current().Line})
		p.advance()
		return n
	case p.current().Type == TOKEN_TRUE || p.current().Type == TOKEN_FALSE:
		n := p.newNode(ASTNode{Type: NODE_BOOLEAN, Value: p.current().Value, Line: p.current().Line})
		p.advance()
		return n
	case p.current().Type == TOKEN_MINUS && p.peek(1).Type == TOKEN_NUMBER:
		line := p.current().Line
		p.advance() // consume minus
		n := p.newNode(ASTNode{Type: NODE_NUMBER, Value: "-" + p.current().Value, Line: line})
		p.advance()
		return n
	case p.current().Type == TOKEN_IDENTIFIER && p.peek(1).Type == TOKEN_LBRACE:
		typeName := p.current().Value
		p.advance() // consume type name
		p.advance() // consume {
		def := p.parseObjectLiteral()
		def.Value = typeName
		return def
	case p.current().Type == TOKEN_LBRACE:
		p.advance() // consume {
		def := p.parseObjectLiteral()
		def.Value = fieldType
		return def
	case p.current().Type == TOKEN_LANGLE:
		return p.parseDictLiteral()
	case p.current().Type == TOKEN_STRING:
		n := p.newNode(ASTNode{Type: NODE_STRING, Value: p.current().Value, Line: p.current().Line})
		p.advance()
		return n
	case p.current().Type == TOKEN_CHAR:
		n := p.newNode(ASTNode{Type: NODE_CHAR, Value: p.current().Value, Line: p.current().Line})
		p.advance()
		return n
	case p.current().Type == TOKEN_NULL:
		n := p.newNode(ASTNode{Type: NODE_NULL_LITERAL, Value: "null", Line: p.current().Line})
		p.advance()
		return n
	case p.current().Type == TOKEN_IDENTIFIER:
		// Constant/enum/global defaults such as `int = TINT_WHITE`.
		n := p.newNode(ASTNode{Type: NODE_IDENTIFIER, Value: p.current().Value, Line: p.current().Line})
		p.advance()
		return n
	case p.current().Type == TOKEN_LBRACKET:
		return p.parseArrayLiteralBracket()
	}
	return nil
}

// expectDefName reads a definition name (function, method, struct). A type
// keyword in name position (`double`, `string`, ...) used to fail with
// "Expected identifier, got type 'float'", naming the wrong thing —
// `double` lexes as a float-type token. Name the reserved word instead.
func (p *Parser) expectDefName(what string) Token {
	if t := p.current(); t.Type != TOKEN_IDENTIFIER {
		word := t.Value
		if word == "" {
			word = tokenTypeName(t.Type)
		}
		extra := ""
		if t.Type == TOKEN_FLOAT_TYPE {
			extra = " (this includes the C spelling 'double')"
		}
		errMsg := fmt.Sprintf("'%s' is a reserved word and cannot name a %s%s; choose another name", word, what, extra)
		if p.LintMode {
			p.recordError(errMsg)
			p.advance()
			return Token{Type: TOKEN_IDENTIFIER, Value: "__invalid_name__", Line: t.Line, Column: t.Column}
		}
		panic(errMsg)
	}
	return p.expect(TOKEN_IDENTIFIER)
}

// rejectNestedStaticField reports a `#` field inside a nested type. The
// nested-type code generator models every parent field as part of the child
// layout, so a static field there would silently stop being shared.
func (p *Parser) rejectNestedStaticField(field *ASTNode) {
	if field == nil || !field.IsStatic {
		return
	}
	msg := fmt.Sprintf("Static fields are not supported in nested types (field '%s') at line %d; declare it on a top-level struct", field.Value, field.Line)
	if p.LintMode {
		p.recordErrorAtLine(msg, field.Line)
		field.IsStatic = false
		return
	}
	panic(msg)
}

// validateStructFieldDuplicates rejects a repeated field name in one struct
// body. Nested types may override a parent field (that is their purpose), but
// a name repeated inside the same scope would generate two C members with the
// same name and is always a mistake.
func (p *Parser) validateStructFieldDuplicates(struc *ASTNode) {
	if struc == nil {
		return
	}
	check := func(scope string, fields []*ASTNode) {
		first := make(map[string]int, len(fields))
		for _, field := range fields {
			if field == nil || field.Type != NODE_IDENTIFIER {
				continue
			}
			if line, exists := first[field.Value]; exists {
				msg := fmt.Sprintf("%s has duplicate field '%s' (first declared at line %d)", scope, field.Value, line)
				if p.LintMode {
					p.recordErrorAtLine(msg, field.Line)
				} else {
					panic(fmt.Sprintf("%s (line %d)", msg, field.Line))
				}
				continue
			}
			first[field.Value] = field.Line
		}
	}

	check(fmt.Sprintf("Struct '%s'", struc.Value), struc.Children)
	for _, child := range struc.Children {
		if child != nil && child.Type == NODE_TYPE {
			check(fmt.Sprintf("Nested type '%s.%s'", struc.Value, child.Value), child.Children)
		}
	}
}

func (p *Parser) parseStructDeclaration() *ASTNode {
	startLine := p.current().Line
	p.expect(TOKEN_STRUCT)

	// struct:soa Name: declares a struct-of-arrays container: every field
	// becomes a column (array[T]) and a generated .new()/.push()/.length()
	// API treats the struct as a collection of rows.
	soa := false
	packed := false
	if p.current().Type == TOKEN_ASSIGN {
		p.advance() // ':'
		mode := p.expect(TOKEN_IDENTIFIER)
		switch mode.Value {
		case "soa":
			soa = true
		case "packed":
			packed = true
		default:
			errMsg := fmt.Sprintf("Unknown struct mode 'struct:%s' at line %d; only struct:json, struct:soa and struct:packed are supported", mode.Value, mode.Line)
			if p.LintMode {
				p.recordErrorAtLine(errMsg, mode.Line)
			} else {
				panic(errMsg)
			}
		}
	}

	var name Token
	if p.current().Type == TOKEN_IDENTIFIER {
		name = p.current()
		p.advance()
	} else {
		name = p.expectDefName("struct")
	}
	var genericVars []string
	var genericConstraints map[string][]string
	if p.current().Type == TOKEN_LBRACKET {
		genericVars, genericConstraints = p.parseGenericParamList()
	}
	p.expect(TOKEN_ASSIGN)

	// Check if this is a one-line struct (no newline after colon)
	isOneLine := p.current().Type != TOKEN_NEWLINE && p.current().Type != TOKEN_INDENT

	if !isOneLine {
		p.skipNewlines()
		if p.current().Type == TOKEN_INDENT {
			p.advance()
		}
	}

	struc := p.newNode(ASTNode{
		Type:  NODE_STRUCT_DECLARATION,
		Value: name.Value,
		Line:  name.Line,
	})
	if len(genericVars) > 0 {
		struc.SetGenericParams(genericVars, genericConstraints)
	}

	// Parse struct fields
	// A comment line is emitted as a NEWLINE token, and the loop condition below
	// only matches a field start, so a comment as the first line of a struct
	// ended the body before any field was read.
	for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT {
		p.advance()
	}
	for p.current().Type == TOKEN_IDENTIFIER || p.current().Type == TOKEN_TYPE ||
		p.current().Type == TOKEN_HASH || p.current().Type == TOKEN_LPAREN ||
		p.current().Type == TOKEN_INT_TYPE || p.current().Type == TOKEN_FLOAT_TYPE ||
		p.current().Type == TOKEN_STRING_TYPE || p.current().Type == TOKEN_CHAR_TYPE ||
		p.current().Type == TOKEN_BOOL_TYPE || p.current().Type == TOKEN_DICT_TYPE ||
		p.current().Type == TOKEN_ARRAY_TYPE || isReservedFieldKeyword(p.current().Type) {
		// A field named `type` (e.g. `type: int`) is not a nested type
		// declaration: `type NAME:` opens a nested type, `type:` is a field
		// using the reserved word. The same applies to any other reserved
		// keyword followed by ':'.
		if p.current().Type == TOKEN_TYPE && p.peek(1).Type == TOKEN_ASSIGN {
			struc.Children = append(struc.Children, p.parseReservedStructField())
			if !isOneLine {
				p.skipNewlines()
			}
			continue
		}
		if isReservedFieldKeyword(p.current().Type) && p.current().Type != TOKEN_TYPE {
			if p.peek(1).Type == TOKEN_ASSIGN {
				struc.Children = append(struc.Children, p.parseReservedStructField())
				if !isOneLine {
					p.skipNewlines()
				}
				continue
			}
			// Reserved word not followed by ':' ends the struct body.
			break
		}
		if p.current().Type == TOKEN_TYPE {
			// Nested type (e.g., "type smoke_particle:")
			p.advance() // consume 'type'
			typeName := p.expect(TOKEN_IDENTIFIER)
			p.expect(TOKEN_ASSIGN)

			// Create nested type node
			nestedType := p.newNode(ASTNode{
				Type:  NODE_TYPE,
				Value: typeName.Value,
				Line:  typeName.Line,
			})

			p.skipNewlines()
			if p.current().Type == TOKEN_INDENT {
				p.advance()

				// Parse fields of nested type
				for p.current().Type != TOKEN_EOF {
					if p.current().Type == TOKEN_NEWLINE {
						p.advance()
						continue
					}

					// If we encounter a DEDENT, check if there are more fields after it
					if p.current().Type == TOKEN_DEDENT {
						p.advance()
						// If next token is not a field starter, we're done with this type
						if p.current().Type != TOKEN_IDENTIFIER &&
							p.current().Type != TOKEN_INT_TYPE && p.current().Type != TOKEN_FLOAT_TYPE &&
							p.current().Type != TOKEN_STRING_TYPE && p.current().Type != TOKEN_CHAR_TYPE &&
							p.current().Type != TOKEN_BOOL_TYPE && p.current().Type != TOKEN_DICT_TYPE &&
							p.current().Type != TOKEN_ARRAY_TYPE && p.current().Type != TOKEN_HASH {
							break
						}
						continue
					}

					// If we encounter another 'type' keyword, we're done with this nested type
					// unless it is `type:` — a field using the reserved word.
					if p.current().Type == TOKEN_TYPE {
						if p.peek(1).Type == TOKEN_ASSIGN {
							nestedType.Children = append(nestedType.Children, p.parseReservedStructField())
							continue
						}
						break
					}

					if p.current().Type == TOKEN_LPAREN {
						grouped := p.parseGroupedStructFields()
						for _, field := range grouped {
							if field.IsStatic {
								p.rejectNestedStaticField(field)
							}
						}
						nestedType.Children = append(nestedType.Children, grouped...)
						for p.current().Type == TOKEN_COMMA || p.current().Type == TOKEN_SEMICOLON || p.current().Type == TOKEN_NEWLINE {
							p.advance()
						}
						continue
					}

					if p.current().Type == TOKEN_HASH {
						msg := fmt.Sprintf("Static fields are not supported in nested types at line %d; declare the static field on a top-level struct", p.current().Line)
						if p.LintMode {
							p.recordErrorAtLine(msg, p.current().Line)
						} else {
							panic(msg)
						}
						p.advance()
					}

					if p.current().Type == TOKEN_IDENTIFIER ||
						p.current().Type == TOKEN_INT_TYPE || p.current().Type == TOKEN_FLOAT_TYPE ||
						p.current().Type == TOKEN_STRING_TYPE || p.current().Type == TOKEN_CHAR_TYPE ||
						p.current().Type == TOKEN_BOOL_TYPE || p.current().Type == TOKEN_DICT_TYPE ||
						p.current().Type == TOKEN_ARRAY_TYPE {

						// Get field name (could be identifier or type keyword used as name)
						var fieldName Token
						if p.current().Type == TOKEN_IDENTIFIER ||
							p.current().Type == TOKEN_INT_TYPE || p.current().Type == TOKEN_FLOAT_TYPE ||
							p.current().Type == TOKEN_STRING_TYPE || p.current().Type == TOKEN_CHAR_TYPE ||
							p.current().Type == TOKEN_BOOL_TYPE || p.current().Type == TOKEN_DICT_TYPE ||
							p.current().Type == TOKEN_ARRAY_TYPE {
							fieldName = p.current()
							p.advance()
						} else {
							fieldName = p.expect(TOKEN_IDENTIFIER)
						}

						// Check if type is provided (field: type) or use default type
						fieldType := ""
						var defaultValue *ASTNode

						if p.current().Type == TOKEN_ASSIGN {
							p.advance() // consume :

							// Get type - handle array[type] and dict<key,val> syntax
							if p.current().Type == TOKEN_FN {
								fieldType = p.parseFunctionTypeString()
							} else if p.current().Type == TOKEN_ARRAY_TYPE {
								fieldType = "array"
								p.advance()
								if p.current().Type == TOKEN_LBRACKET {
									p.advance() // consume [
									if p.current().Type == TOKEN_ARRAY_TYPE || p.current().Type == TOKEN_DICT_TYPE {
										// Nested collection element type (`array[array[T]]`).
										inner, _ := p.parseStructFieldType()
										fieldType += "[" + inner + "]"
									} else {
										elem := p.parseComplexReturnType()
										fieldType += "[" + elem + "]"
									}
									p.expect(TOKEN_RBRACKET)
								}
							} else if p.current().Type == TOKEN_DICT_TYPE {
								fieldType = "dict"
								p.advance()
								if p.current().Type == TOKEN_LANGLE {
									p.advance() // consume <
									keyType := p.parseComplexReturnType()
									valType := ""
									if p.current().Type == TOKEN_COMMA {
										p.advance()
										valType = p.parseComplexReturnType()
									}
									fieldType += "<" + keyType
									if valType != "" {
										fieldType += "," + valType
									}
									p.expect(TOKEN_RANGLE)
									fieldType += ">"
								}
							} else {
								fieldType = p.current().Value
								if p.current().Type == TOKEN_IDENTIFIER ||
									p.current().Type == TOKEN_INT_TYPE ||
									p.current().Type == TOKEN_FLOAT_TYPE ||
									p.current().Type == TOKEN_STRING_TYPE ||
									p.current().Type == TOKEN_BOOL_TYPE {
									p.advance()
									if p.current().Type == TOKEN_LBRACKET {
										fieldType = p.parseGenericTypeSuffix(fieldType)
									}
								}
								fieldType = p.parsePointerSuffix(fieldType)
							}

							// Check for = and default value
							if p.current().Type == TOKEN_EQUALS {
								p.advance() // consume =
								defaultValue = p.parseStructFieldDefaultValue(fieldType)
							}
						} else {
							p.missingStructFieldType(fieldName)
							fieldType = "int"
						}

						field := p.newNode(ASTNode{
							Type:         NODE_IDENTIFIER,
							Value:        fieldName.Value,
							DataType:     fieldType,
							Line:         fieldName.Line,
							DefaultValue: defaultValue,
						})
						nestedType.Children = append(nestedType.Children, field)

						// Skip optional delimiters (comma, semicolon, or newline)
						for p.current().Type == TOKEN_COMMA || p.current().Type == TOKEN_SEMICOLON || p.current().Type == TOKEN_NEWLINE {
							p.advance()
						}
					} else if isReservedFieldKeyword(p.current().Type) && p.peek(1).Type == TOKEN_ASSIGN {
						nestedType.Children = append(nestedType.Children, p.parseReservedStructField())
					} else {
						// Unknown token, skip to avoid infinite loop
						p.advance()
					}
				}
			}

			struc.Children = append(struc.Children, nestedType)
		} else if p.current().Type == TOKEN_LPAREN {
			// Grouped fields: (a, b, c): T [= default]
			struc.Children = append(struc.Children, p.parseGroupedStructFields()...)
		} else {
			// Regular field - check for optional # prefix (static property) before field name
			isStatic := false

			// Check for # prefix (static property) before field name
			if p.current().Type == TOKEN_HASH {
				isStatic = true
				p.advance() // consume #
			}

			// Get field name (could be identifier or type keyword used as name)
			var fieldName Token
			if p.current().Type == TOKEN_IDENTIFIER ||
				p.current().Type == TOKEN_INT_TYPE || p.current().Type == TOKEN_FLOAT_TYPE ||
				p.current().Type == TOKEN_STRING_TYPE || p.current().Type == TOKEN_CHAR_TYPE ||
				p.current().Type == TOKEN_BOOL_TYPE || p.current().Type == TOKEN_DICT_TYPE ||
				p.current().Type == TOKEN_ARRAY_TYPE {
				fieldName = p.current()
				p.advance()
			} else {
				fieldName = p.expect(TOKEN_IDENTIFIER)
			}

			// Check if type is provided (field: type) or use default type
			fieldType := ""
			var defaultValue *ASTNode

			if p.current().Type == TOKEN_ASSIGN {
				p.advance() // consume :

				// Get type - handle array[type] and dict<key,val> syntax
				if p.current().Type == TOKEN_FN {
					fieldType = p.parseFunctionTypeString()
				} else if p.current().Type == TOKEN_ARRAY_TYPE {
					fieldType = "array"
					p.advance()
					if p.current().Type == TOKEN_LBRACKET {
						p.advance() // consume [
						if p.current().Type == TOKEN_ARRAY_TYPE || p.current().Type == TOKEN_DICT_TYPE {
							// Nested collection element type (`array[array[T]]`).
							inner, _ := p.parseStructFieldType()
							fieldType += "[" + inner + "]"
						} else {
							elem := p.parseComplexReturnType()
							fieldType += "[" + elem + "]"
						}
						p.expect(TOKEN_RBRACKET)
					}
				} else if p.current().Type == TOKEN_DICT_TYPE {
					fieldType = "dict"
					p.advance()
					if p.current().Type == TOKEN_LANGLE {
						p.advance() // consume <
						keyType := p.parseComplexReturnType()
						valType := ""
						if p.current().Type == TOKEN_COMMA {
							p.advance()
							valType = p.parseComplexReturnType()
						}
						fieldType += "<" + keyType
						if valType != "" {
							fieldType += "," + valType
						}
						p.expect(TOKEN_RANGLE)
						fieldType += ">"
					}
				} else if p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "buffer" {
					// Flat buffer field: buffer[f32] or buffer[int].
					fieldType = "buffer"
					p.advance()
					if p.current().Type == TOKEN_LBRACKET {
						p.advance() // consume [
						p.checkBufferElem(p.current().Value)
						if p.current().Type == TOKEN_ARRAY_TYPE || p.current().Type == TOKEN_DICT_TYPE {
							// Nested collection element type (`array[array[T]]`).
							inner, _ := p.parseStructFieldType()
							fieldType += "[" + inner + "]"
						} else {
							elem := p.parseComplexReturnType()
							fieldType += "[" + elem + "]"
						}
						p.expect(TOKEN_RBRACKET)
					}
				} else if p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "view" && p.peek(1).Type == TOKEN_LBRACKET {
					// Non-owning view field: view[int] / view[string].
					p.advance() // view
					p.advance() // [
					elem := p.current().Value
					p.advance()
					p.expect(TOKEN_RBRACKET)
					fieldType = fmt.Sprintf("view[%s]", elem)
				} else {
					fieldType = p.current().Value
					if p.current().Type == TOKEN_IDENTIFIER ||
						p.current().Type == TOKEN_INT_TYPE ||
						p.current().Type == TOKEN_FLOAT_TYPE ||
						p.current().Type == TOKEN_STRING_TYPE ||
						p.current().Type == TOKEN_BOOL_TYPE ||
						p.current().Type == TOKEN_CHAR_TYPE {
						p.advance()
						if p.current().Type == TOKEN_LBRACKET {
							fieldType = p.parseGenericTypeSuffix(fieldType)
						}
					}
					fieldType = p.parsePointerSuffix(fieldType)
				}

				// Check for = and default value
				if p.current().Type == TOKEN_EQUALS {
					p.advance() // consume =
					defaultValue = p.parseStructFieldDefaultValue(fieldType)
				}
			} else {
				p.missingStructFieldType(fieldName)
				fieldType = "int"
			}

			// Check if field name is SCREAMING_SNAKE_CASE (const property)
			isConst := isScreamingSnakeCase(fieldName.Value)

			field := p.newNode(ASTNode{
				Type:         NODE_IDENTIFIER,
				Value:        fieldName.Value,
				DataType:     fieldType,
				Line:         fieldName.Line,
				DefaultValue: defaultValue,
				IsStatic:     isStatic,
				IsConst:      isConst,
			})
			struc.Children = append(struc.Children, field)
		}

		// Skip optional delimiters (comma, semicolon, or newline)
		for p.current().Type == TOKEN_COMMA || p.current().Type == TOKEN_SEMICOLON || p.current().Type == TOKEN_NEWLINE {
			p.advance()
		}

		// Check for $ terminator (allows inline $ for structs)
		if p.current().Type == TOKEN_END {
			break
		}

		// For one-line structs, stop at newline or EOF
		if isOneLine && (p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_EOF) {
			break
		}

		if !isOneLine {
			p.skipNewlines()
		}
	}

	// Consume all dedents (may be multiple from nested types)
	if !isOneLine {
		for p.current().Type == TOKEN_DEDENT {
			p.advance()
		}
	}

	// Consume 'end' keyword ($) - now optional for one-line structs without explicit $
	if p.current().Type == TOKEN_END {
		p.advance()
	} else if !isOneLine {
		errMsg := fmt.Sprintf("Expected '$' to close struct at line %d", startLine)
		if p.LintMode {
			p.recordErrorAtLine(errMsg, startLine)
		} else {
			panic(errMsg)
		}
	}

	p.validateStructFieldDuplicates(struc)

	// struct:soa turns each field into a column. A field is the element
	// type (x: float); the generated struct stores x: array[float]. An
	// explicit array field is left alone so a column of columns is still
	// representable. Nested types are not supported in v1.
	if soa {
		struc.DataType = "soa"
		for _, field := range struc.Children {
			if field.Type != NODE_IDENTIFIER {
				errMsg := fmt.Sprintf("struct:soa '%s' does not support nested types; declare a separate struct", name.Value)
				if p.LintMode {
					p.recordErrorAtLine(errMsg, field.Line)
				} else {
					panic(errMsg)
				}
				continue
			}
			if field.IsStatic {
				errMsg := fmt.Sprintf("struct:soa '%s' does not support static field '%s'", name.Value, field.Value)
				if p.LintMode {
					p.recordErrorAtLine(errMsg, field.Line)
				} else {
					panic(errMsg)
				}
				// Recover as an ordinary column so the rest of the checker
				// sees the field the way the SoA layout will.
				field.IsStatic = false
			}
			if strings.HasPrefix(field.DataType, "array[") {
				errMsg := fmt.Sprintf("struct:soa '%s' field '%s' is already an array; v1 columns must be scalar (one field per property)", name.Value, field.Value)
				if p.LintMode {
					p.recordErrorAtLine(errMsg, field.Line)
				} else {
					panic(errMsg)
				}
				continue
			}
			// Every scalar field becomes a flat column. Numeric columns
			// store raw numbers, string columns store owned char* pieces,
			// and user-struct columns store values contiguously. Types the
			// parser cannot resolve yet (a struct declared later, or a C
			// type) start as a boxed array and are promoted by
			// finalizeSoaColumns once the whole program is known.
			switch field.DataType {
			case "float":
				field.DataType = "soa_col[f64]"
			case "f32":
				field.DataType = "soa_col[f32]"
			case "int", "bool", "char", "i32", "u32":
				field.DataType = "soa_col[" + field.DataType + "]"
			case "string":
				field.DataType = "soa_col[string]"
			default:
				if p.structs[field.DataType] != nil {
					field.DataType = "soa_col[" + field.DataType + "]"
				} else {
					field.DataType = "array[" + field.DataType + "]"
				}
			}
			// Array fields cannot carry scalar defaults.
			field.DefaultValue = nil
		}
		if p.soaStructs == nil {
			p.soaStructs = make(map[string]bool)
		}
		p.soaStructs[name.Value] = true
	}

	// struct:packed keeps row semantics but promises the struct is plain
	// old data: every field is a scalar, so an array[Name] can store the
	// rows contiguously instead of boxing each one. The marker is explicit;
	// normal structs keep the boxed/tagged array layout.
	if packed {
		struc.DataType = "packed"
		for _, field := range struc.Children {
			if field.Type != NODE_IDENTIFIER {
				errMsg := fmt.Sprintf("struct:packed '%s' does not support nested types; declare a separate packed struct", name.Value)
				if p.LintMode {
					p.recordErrorAtLine(errMsg, field.Line)
				} else {
					panic(errMsg)
				}
				continue
			}
			if !isPackedFieldType(field.DataType) {
				errMsg := fmt.Sprintf("struct:packed '%s' field '%s' has type '%s'; packed rows may contain only int/float/bool/char and fixed-width numeric fields", name.Value, field.Value, field.DataType)
				if p.LintMode {
					p.recordErrorAtLine(errMsg, field.Line)
				} else {
					panic(errMsg)
				}
			}
		}
	}

	// Store struct definition for type checking (needed for nested type instantiation like Card.Assassin{})
	p.storeStructDefinition(struc, startLine)

	return struc
}

// Store struct definition for later validation
func (p *Parser) storeStructDefinition(struc *ASTNode, startLine int) {
	structName := struc.Value

	// Check for duplicate struct declaration
	if existing, exists := p.structs[structName]; exists {
		errMsg := fmt.Sprintf("Redeclaration of struct '%s' (previously declared at line %d)", structName, existing.Line)
		p.recordErrorAtLine(errMsg, startLine)
	}
	// Check if name conflicts with enum
	if existing, exists := p.enums[structName]; exists {
		errMsg := fmt.Sprintf("Redeclaration of '%s' as struct (previously declared as enum at line %d)", structName, existing.Line)
		p.recordErrorAtLine(errMsg, startLine)
	}
	// Check if name conflicts with function
	if existing, exists := p.functions[structName]; exists {
		errMsg := fmt.Sprintf("Redeclaration of '%s' as struct (previously declared as function at line %d)", structName, existing.Line)
		p.recordErrorAtLine(errMsg, startLine)
	}
	// Check if name conflicts with constant
	if existingLine, exists := p.constants[structName]; exists {
		errMsg := fmt.Sprintf("Redeclaration of '%s' as struct (previously declared as constant at line %d)", structName, existingLine)
		p.recordErrorAtLine(errMsg, startLine)
	}

	structDef := &StructDefinition{
		Name:       structName,
		Fields:     []StructField{},
		Line:       startLine,
		IsContract: struc.DataType == "contract",
		IsSum:      struc.DataType == "sum",
	}

	// Process all fields and nested types
	for _, child := range struc.Children {
		if child.Type == NODE_TYPE {
			// This is a nested type
			nestedName := child.Value
			fullNestedName := structName + "." + nestedName // Full name like Card.Assassin
			nestedDef := &StructDefinition{
				Name:   fullNestedName,
				Parent: structName, // Track parent struct
				Fields: []StructField{},
				Line:   child.Line,
			}

			// Build a set of field names defined in the nested type (for override detection)
			nestedFieldNames := make(map[string]bool)
			for _, field := range child.Children {
				nestedFieldNames[field.Value] = true
			}

			// Add parent struct fields to nested type (skip those overridden)
			for _, field := range structDef.Fields {
				if nestedFieldNames[field.Name] {
					continue // Skip overridden fields
				}
				nestedDef.Fields = append(nestedDef.Fields, field)
			}

			// Add nested type fields
			for _, field := range child.Children {
				nestedDef.Fields = append(nestedDef.Fields, StructField{
					Name:         field.Value,
					Type:         field.DataType,
					DefaultValue: field.DefaultValue,
					IsStatic:     field.IsStatic,
					IsConst:      field.IsConst,
					IsDefault:    field.IsDefault,
				})
			}

			// Register nested type with full name (Card.Assassin)
			p.structs[fullNestedName] = nestedDef
			// Also register with short name for backward compatibility
			p.structs[nestedName] = nestedDef
		} else {
			// Regular field
			structDef.Fields = append(structDef.Fields, StructField{
				Name:         child.Value,
				Type:         child.DataType,
				DefaultValue: child.DefaultValue,
				IsStatic:     child.IsStatic,
				IsConst:      child.IsConst,
				IsDefault:    child.IsDefault,
			})
		}
	}

	p.structs[structName] = structDef
}

// Track object literal properties for validation
func (p *Parser) trackObjectLiteralProperties(varName string, object *ASTNode) {
	if object.Type != NODE_OBJECT_LITERAL {
		return
	}

	props := make(map[string]bool)
	for _, prop := range object.Children {
		if prop.Type == NODE_OBJECT_PROPERTY {
			props[prop.Value] = true
		}
	}
	p.objectLiterals[varName] = props
}

// Validate property assignment
func (p *Parser) validatePropertyAssignment(target *ASTNode, value *ASTNode, line int) {
	// Handle static member access assignments (StructType.#field).
	// Target/type/field checks are reported by validateStaticMemberAccess
	// when the member chain is parsed; this pass adds the write-specific
	// rules: no const writes and a type check for the new value.
	if target.Type == NODE_STATIC_MEMBER_ACCESS {
		if len(target.Children) == 0 {
			return
		}
		typeName := p.staticAccessTypeName(target.Children[0])
		structDef, ok := p.structs[typeName]
		if !ok {
			return
		}
		field := p.getStructField(typeName, target.Value)
		if field == nil || !field.IsStatic {
			return
		}
		if field.IsConst {
			p.recordErrorAtLine(fmt.Sprintf("Cannot assign to const static property '%s.#%s' - SCREAMING_SNAKE_CASE properties are immutable", structDef.Name, target.Value), line)
			return
		}
		valueType := p.inferType(value)
		if valueType != "unknown" && !p.checkTypeCompatibility(field.Type, valueType) {
			p.recordErrorAtLine(fmt.Sprintf("Type mismatch: static field '%s.#%s' is %s but got %s", structDef.Name, target.Value, field.Type, valueType), line)
		}
		return
	}

	if target.Type != NODE_MEMBER_ACCESS || len(target.Children) == 0 {
		return
	}

	// For nested access like obj.position.x, we need to walk the chain
	// and validate each level
	current := target
	var accessChain []string

	// Build the access chain from right to left
	for current.Type == NODE_MEMBER_ACCESS {
		accessChain = append([]string{current.Value}, accessChain...)
		if len(current.Children) > 0 {
			current = current.Children[0]
		} else {
			break
		}
	}

	// Get the root variable
	varName := ""
	objectType := ""
	if current.Type == NODE_IDENTIFIER {
		varName = current.Value
		if vtype, ok := p.variableTypes[varName]; ok {
			objectType = vtype
		}
	}

	if objectType == "" {
		return
	}

	// Normalize struct type
	objectType = strings.TrimPrefix(objectType, "struct:")

	// Walk through each property in the chain
	for i, propName := range accessChain {
		isLastProp := i == len(accessChain)-1

		// Check if it's an object literal
		if objectType == "object" || objectType == "object_literal" {
			if props, ok := p.objectLiterals[varName]; ok {
				if !props[propName] {
					if isLastProp {
						errMsg := fmt.Sprintf("object literal can't have new properties added at runtime (line %d)", line)
						p.recordError(errMsg)
					}
					return
				}
			}
			// For object literals, we can't check nested types
			return
		}

		// Check if it's a struct type
		if structDef, ok := p.structs[objectType]; ok {
			if !p.structHasField(objectType, propName) {
				errMsg := fmt.Sprintf("Property not found: '%s' does not exist on type '%s' (line %d)",
					propName, structDef.Name, line)
				p.recordError(errMsg)
				return
			}

			// Get the type of this property for next iteration
			propType := p.getStructFieldType(objectType, propName)

			if isLastProp {
				// Check if this property is static
				field := p.getStructField(objectType, propName)
				if field != nil && field.IsStatic {
					errMsg := fmt.Sprintf("Cannot assign to static property '%s' via instance - use %s.#%s : value syntax instead (line %d)",
						propName, objectType, propName, line)
					p.recordError(errMsg)
					return
				}

				// Check if this property is const (SCREAMING_SNAKE_CASE)
				if field != nil && field.IsConst {
					errMsg := fmt.Sprintf("Cannot assign to const property '%s' - SCREAMING_SNAKE_CASE properties are immutable (line %d)",
						propName, line)
					p.recordError(errMsg)
					return
				}

				// Validate type compatibility for the final assignment
				valueType := p.inferType(value)
				if !p.checkTypeCompatibility(propType, valueType) {
					errMsg := fmt.Sprintf("Type mismatch: %s:%s cannot be assigned %s value (line %d)",
						propName, propType, valueType, line)
					p.recordError(errMsg)
				}
			} else {
				// Move to the next level in the chain
				objectType = propType
			}
		} else {
			// Unknown type, can't validate further
			return
		}
	}
}

// Get all fields for a struct type (including parent fields)
func (p *Parser) getStructFields(typeName string) []StructField {
	if structDef, ok := p.structs[typeName]; ok {
		return structDef.Fields
	}
	return nil
}

// Check if a struct has a field
func (p *Parser) structHasField(typeName, fieldName string) bool {
	fields := p.getStructFields(typeName)
	for _, field := range fields {
		if field.Name == fieldName {
			return true
		}
	}
	return false
}

// Get the full field info from struct
func (p *Parser) getStructField(typeName, fieldName string) *StructField {
	fields := p.getStructFields(typeName)
	for i := range fields {
		if fields[i].Name == fieldName {
			return &fields[i]
		}
	}
	return nil
}

// Get field type from struct
func (p *Parser) getStructFieldType(typeName, fieldName string) string {
	fields := p.getStructFields(typeName)
	for _, field := range fields {
		if field.Name == fieldName {
			return field.Type
		}
	}
	return ""
}

// Parse member access chain (obj.prop or obj.method() or StructType.#static_field)

// isPackedFieldType lists the scalar layouts allowed in struct:packed.
// Strings, arrays, dicts, nested structs and pointers would need per-element
// ownership and are rejected at declaration time.
func isPackedFieldType(t string) bool {
	switch strings.TrimSpace(t) {
	case "int", "float", "double", "bool", "char", "byte",
		"i8", "u8", "i16", "u16", "i32", "u32", "i64", "u64",
		"f32", "f64", "intptr_t", "uintptr_t", "size_t":
		return true
	}
	return false
}
