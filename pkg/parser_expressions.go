package ahoy

import (
	"fmt"
	"strconv"
	"strings"
)

// Expression parsing: assignment, calls, operators and precedence.

// pointerTypeAhead reports whether the tokens after the current type name are
// a pointer suffix followed by `=`: `x: Ext* = &ext`. A multiplication is
// not a pointer type - `x: a * b` declares a value.
// `**` lexes as TOKEN_POWER (exponentiation), so `char** =` counts as two
// stars here too.
func (p *Parser) pointerTypeAhead() bool {
	i := 1
	for {
		t := p.peek(i).Type
		if t == TOKEN_MULTIPLY {
			i++
		} else if t == TOKEN_POWER {
			i++
		} else {
			break
		}
	}
	return p.peek(i).Type == TOKEN_EQUALS
}

func (p *Parser) parseAssignmentOrExpression() *ASTNode {
	// `static name: Type = value` — function-local persistent storage.
	// Consume the prefix here; every declaration return below is patched
	// with IsStatic before it leaves this function.
	isStatic := false
	if p.current().Type == TOKEN_STATIC {
		// Only a declaration can follow: `static x: ...`. A bare `static`
		// elsewhere is a parse error, not an identifier.
		isStatic = true
		p.advance()
		if p.LintMode {
			// `static x: T = v` is IDENT ASSIGN after the prefix; anything
			// else (`static x = v`, `static x.y: v`, `static ^p: v`) is
			// misuse — the declaration paths below re-report precisely,
			// this guards the early-return assignment paths above them.
			if !(p.current().Type == TOKEN_IDENTIFIER && p.pos+1 < len(p.tokens) &&
				(p.tokens[p.pos+1].Type == TOKEN_ASSIGN)) {
				// Defer the exact diagnostic to the declaration site when
				// it looks like one; otherwise flag it now.
				isDeclLike := p.current().Type == TOKEN_IDENTIFIER
				if !isDeclLike {
					p.recordErrorAtLine("`static` needs a declaration (`static x: Type = value`)", p.current().Line)
				}
			}
		}
	}
	// Check for unary expression assignment: ^ptr: value or &var: value
	if p.current().Type == TOKEN_CARET || p.current().Type == TOKEN_AMPERSAND {
		// Look ahead to see if this is an assignment pattern
		if p.pos+2 < len(p.tokens) &&
			p.tokens[p.pos+1].Type == TOKEN_IDENTIFIER &&
			p.tokens[p.pos+2].Type == TOKEN_ASSIGN {
			if isStatic && p.LintMode {
				p.recordErrorAtLine("`static` needs a declaration (`static x: Type = value`); cannot apply to `^`/`&` assignment", p.current().Line)
			}
			// Parse the unary expression
			target := p.parseUnaryExpression()
			p.expect(TOKEN_ASSIGN)
			value := p.parseExpression()

			return p.newNode(ASTNode{
				Type:     NODE_ASSIGNMENT,
				Children: []*ASTNode{target, value},
				Line:     target.Line,
			})
		}
	}

	// Check for object property assignment: obj{'prop'}: value
	if p.pos+2 < len(p.tokens) && p.tokens[p.pos+1].Type == TOKEN_LBRACE {
		// Check if this is obj{'prop'}: pattern
		savedPos := p.pos
		p.advance() // skip identifier
		p.advance() // skip {
		// Skip the accessor
		depth := 1
		for p.pos < len(p.tokens) && depth > 0 {
			if p.current().Type == TOKEN_LBRACE {
				depth++
			} else if p.current().Type == TOKEN_RBRACE {
				depth--
			}
			p.advance()
		}
		isAssignment := p.current().Type == TOKEN_ASSIGN
		p.pos = savedPos // restore position

		if isAssignment {
			// Parse as object property assignment
			target := p.parsePrimaryExpression() // This will parse obj{'prop'}
			p.expect(TOKEN_ASSIGN)
			value := p.parseExpression()

			// Convert to assignment node
			return p.newNode(ASTNode{
				Type:     NODE_ASSIGNMENT,
				Children: []*ASTNode{target, value},
				Line:     target.Line,
			})
		}
	}

	// Check for dict property assignment: dict<key>: value or dict<key> = value
	// Deprecated `<>` form — warns, use `dict["key"]` instead. Kept for
	// back-compat during migration.
	if p.pos+2 < len(p.tokens) && p.tokens[p.pos+1].Type == TOKEN_LANGLE {
		// Check if this is dict<key>: pattern
		savedPos := p.pos
		p.advance() // skip identifier
		p.advance() // skip <
		// Skip the accessor
		depth := 1
		for p.pos < len(p.tokens) && depth > 0 {
			if p.current().Type == TOKEN_LANGLE {
				depth++
			} else if p.current().Type == TOKEN_RANGLE {
				depth--
			} else if p.current().Type == TOKEN_NEWLINE {
				// The accessor and its separator are on one line: stop
				// here rather than scanning into the next statement and
				// mistaking a later '>' for the end of this one.
				break
			}
			p.advance()
		}
		// The separator can be a colon (d<"k">: v) or an equals sign
		// (d<"k"> = v): both mean "store into this entry".
		isAssignment := p.current().Type == TOKEN_ASSIGN || p.current().Type == TOKEN_EQUALS
		isColon := p.current().Type == TOKEN_ASSIGN
		p.pos = savedPos // restore position

		if isAssignment {
			// Parse as dict property assignment
			dictNameTok := p.tokens[savedPos]
			target := p.parsePrimaryExpression() // This will parse dict<key> (warns inside)
			if p.current().Type == TOKEN_EQUALS {
				p.advance() // consume the '='
			} else {
				p.expect(TOKEN_ASSIGN)
			}
			value := p.parseExpression()

			// `:` declares a new key, `=` updates an existing one.
			if p.LintMode && target.Type == NODE_DICT_ACCESS && len(target.Children) == 1 {
				p.checkDictKeyAssign(dictNameTok.Value, target.Children[0], isColon, target.Line)
			}

			// Convert to assignment node
			return p.newNode(ASTNode{
				Type:     NODE_ASSIGNMENT,
				Children: []*ASTNode{target, value},
				Line:     target.Line,
			})
		}
	}

	// Check for array index with member access assignment: arr[index].property: value
	// Also handles 2D array assignment: arr[i][j]: value
	// This must come BEFORE simple array index check to handle the more complex case first
	if p.pos+2 < len(p.tokens) && p.tokens[p.pos+1].Type == TOKEN_LBRACKET {
		savedPos := p.pos
		p.advance() // skip identifier
		p.advance() // skip [
		// Skip the index
		depth := 1
		for p.pos < len(p.tokens) && depth > 0 {
			if p.current().Type == TOKEN_LBRACKET {
				depth++
			} else if p.current().Type == TOKEN_RBRACKET {
				depth--
			}
			p.advance()
		}
		// Handle chained array access (2D arrays): arr[i][j]
		for p.current().Type == TOKEN_LBRACKET {
			p.advance() // skip [
			depth = 1
			for p.pos < len(p.tokens) && depth > 0 {
				if p.current().Type == TOKEN_LBRACKET {
					depth++
				} else if p.current().Type == TOKEN_RBRACKET {
					depth--
				}
				p.advance()
			}
		}
		// Now check if there's a dot followed by member access
		if p.current().Type == TOKEN_DOT {
			p.advance() // skip .
			// Skip the property name(s)
			for p.pos < len(p.tokens) && p.current().Type == TOKEN_IDENTIFIER {
				p.advance()
				if p.current().Type == TOKEN_DOT {
					p.advance() // skip next dot
				} else {
					break
				}
			}
			isAssignment := p.current().Type == TOKEN_ASSIGN || p.current().Type == TOKEN_EQUALS
			isCompoundAssignment := p.isCompoundAssignOp(p.current().Type)
			p.pos = savedPos // restore position

			if isAssignment || isCompoundAssignment {
				target := p.parsePrimaryExpression() // This will parse arr[index].property

				if isCompoundAssignment {
					// Handle +=, -=, *=, /=, %=
					opToken := p.current()
					p.advance() // consume compound operator
					value := p.parseExpression()

					// Convert to: target: target op value
					op := p.getCompoundAssignOp(opToken.Type)

					// Create a copy of target for the right side of the binary op
					targetCopy := p.copyASTNode(target)

					binaryOp := p.newNode(ASTNode{
						Type:     NODE_BINARY_OP,
						Value:    op,
						Children: []*ASTNode{targetCopy, value},
						Line:     target.Line,
					})

					return p.newNode(ASTNode{
						Type:     NODE_ASSIGNMENT,
						Children: []*ASTNode{target, binaryOp},
						Line:     target.Line,
					})
				} else {
					if p.current().Type == TOKEN_ASSIGN || p.current().Type == TOKEN_EQUALS {
						p.advance()
					} else {
						p.expect(TOKEN_ASSIGN)
					}
					value := p.parseExpression()

					return p.newNode(ASTNode{
						Type:     NODE_ASSIGNMENT,
						Children: []*ASTNode{target, value},
						Line:     target.Line,
					})
				}
			}
		}
		// If no dot found, check for simple array/dict assignment
		// `arr[i]: v` / `arr[i] = v` and `d["k"]: v` / `d["k"] = v` share
		// `[]` now; dict `:` declares a new key, `=` updates.
		isAssignment := p.current().Type == TOKEN_ASSIGN || p.current().Type == TOKEN_EQUALS
		isCompoundAssignment := p.isCompoundAssignOp(p.current().Type)
		p.pos = savedPos // restore position

		if isAssignment || isCompoundAssignment {
			dictNameTok := p.tokens[savedPos]
			target := p.parsePrimaryExpression() // This will parse arr[index] or d["key"]

			if isCompoundAssignment {
				// Handle +=, -=, *=, /=, %=
				opToken := p.current()
				p.advance() // consume compound operator
				value := p.parseExpression()

				// Convert to: target: target op value
				op := p.getCompoundAssignOp(opToken.Type)

				// Create a copy of target for the right side of the binary op
				targetCopy := p.copyASTNode(target)

				binaryOp := p.newNode(ASTNode{
					Type:     NODE_BINARY_OP,
					Value:    op,
					Children: []*ASTNode{targetCopy, value},
					Line:     target.Line,
				})

				return p.newNode(ASTNode{
					Type:     NODE_ASSIGNMENT,
					Children: []*ASTNode{target, binaryOp},
					Line:     target.Line,
				})
			} else {
				isColon := p.current().Type == TOKEN_ASSIGN
				if p.current().Type == TOKEN_ASSIGN || p.current().Type == TOKEN_EQUALS {
					p.advance()
				} else {
					p.expect(TOKEN_ASSIGN)
				}
				value := p.parseExpression()

				// `d["k"]: v` declares a new key, `d["k"] = v` updates.
				if p.LintMode && target.Type == NODE_DICT_ACCESS && len(target.Children) == 1 {
					p.checkDictKeyAssign(dictNameTok.Value, target.Children[0], isColon, target.Line)
				}

				return p.newNode(ASTNode{
					Type:     NODE_ASSIGNMENT,
					Children: []*ASTNode{target, value},
					Line:     target.Line,
				})
			}
		}
		p.pos = savedPos // restore position
	}

	// Check for member access assignment: obj.property: value or StructType.#static_field: value
	if p.pos+2 < len(p.tokens) && p.tokens[p.pos+1].Type == TOKEN_DOT {
		savedPos := p.pos
		p.advance() // skip identifier
		p.advance() // skip .
		// Skip optional # for static field access
		if p.current().Type == TOKEN_HASH {
			p.advance() // skip #
		}
		// Skip the property name(s)
		for p.pos < len(p.tokens) && p.current().Type == TOKEN_IDENTIFIER {
			p.advance()
			if p.current().Type == TOKEN_DOT {
				p.advance() // skip next dot
				// Skip optional # for chained static field access
				if p.current().Type == TOKEN_HASH {
					p.advance() // skip #
				}
			} else {
				break
			}
		}
		// Member-indexed assignment: obj.prop[idx]: value (buffer fields
		// etc.). Skip balanced brackets so the assign check below sees
		// past them; reads are unaffected (no assign follows).
		for p.current().Type == TOKEN_LBRACKET {
			p.advance() // skip [
			depth := 1
			for p.pos < len(p.tokens) && depth > 0 {
				if p.current().Type == TOKEN_LBRACKET {
					depth++
				} else if p.current().Type == TOKEN_RBRACKET {
					depth--
				}
				p.advance()
			}
		}
		isAssignment := p.current().Type == TOKEN_ASSIGN || p.current().Type == TOKEN_EQUALS
		isCompoundAssignment := p.isCompoundAssignOp(p.current().Type)
		p.pos = savedPos // restore position

		if isAssignment || isCompoundAssignment {
			target := p.parsePrimaryExpression() // This will parse obj.property or StructType.#field

			if isCompoundAssignment {
				// Handle +=, -=, *=, /=, %=
				opToken := p.current()
				p.advance() // consume compound operator
				value := p.parseExpression()

				// Convert to: target: target op value
				op := p.getCompoundAssignOp(opToken.Type)

				// Create a copy of target for the right side of the binary op
				targetCopy := p.copyASTNode(target)

				binaryOp := p.newNode(ASTNode{
					Type:     NODE_BINARY_OP,
					Value:    op,
					Children: []*ASTNode{targetCopy, value},
					Line:     target.Line,
				})

				// Validate property assignment in lint mode
				if p.LintMode && (target.Type == NODE_MEMBER_ACCESS || target.Type == NODE_STATIC_MEMBER_ACCESS) {
					p.validatePropertyAssignment(target, binaryOp, target.Line)
				}

				return p.newNode(ASTNode{
					Type:     NODE_ASSIGNMENT,
					Children: []*ASTNode{target, binaryOp},
					Line:     target.Line,
				})
			} else {
				if p.current().Type == TOKEN_ASSIGN || p.current().Type == TOKEN_EQUALS {
					p.advance()
				} else {
					p.expect(TOKEN_ASSIGN)
				}
				value := p.parseExpression()

				// Validate property assignment in lint mode
				if p.LintMode && (target.Type == NODE_MEMBER_ACCESS || target.Type == NODE_STATIC_MEMBER_ACCESS) {
					p.validatePropertyAssignment(target, value, target.Line)
				}

				return p.newNode(ASTNode{
					Type:     NODE_ASSIGNMENT,
					Children: []*ASTNode{target, value},
					Line:     target.Line,
				})
			}
		}
	}

	// OLD: dict property assignment (deprecated syntax, already handled above)
	// Check for dict property assignment: dict{"key"}: value - DEPRECATED
	if false && p.pos+2 < len(p.tokens) && p.tokens[p.pos+1].Type == TOKEN_LBRACE {
		savedPos := p.pos
		p.advance() // skip identifier
		p.advance() // skip {
		// Skip the key
		depth := 1
		for p.pos < len(p.tokens) && depth > 0 {
			if p.current().Type == TOKEN_LBRACE {
				depth++
			} else if p.current().Type == TOKEN_RBRACE {
				depth--
			}
			p.advance()
		}
		isAssignment := p.current().Type == TOKEN_ASSIGN
		p.pos = savedPos // restore position

		if isAssignment {
			target := p.parsePrimaryExpression() // This will parse dict{"key"}
			p.expect(TOKEN_ASSIGN)
			value := p.parseExpression()

			return p.newNode(ASTNode{
				Type:     NODE_ASSIGNMENT,
				Children: []*ASTNode{target, value},
				Line:     target.Line,
			})
		}
	}

	// Check for compound assignment: identifier +=/-=/*=/=/%= value
	if p.pos+1 < len(p.tokens) && p.isCompoundAssignOp(p.tokens[p.pos+1].Type) {
		name := p.expect(TOKEN_IDENTIFIER)
		line := name.Line
		opToken := p.current()
		p.advance() // consume compound operator
		value := p.parseExpression()

		// Convert to: identifier: identifier op value
		op := p.getCompoundAssignOp(opToken.Type)

		// Create identifier node for the right side of binary op
		identNode := p.newNode(ASTNode{
			Type:  NODE_IDENTIFIER,
			Value: name.Value,
			Line:  line,
		})

		// Create binary operation: identifier + value
		binaryOp := p.newNode(ASTNode{
			Type:     NODE_BINARY_OP,
			Value:    op,
			Children: []*ASTNode{identNode, value},
			Line:     line,
		})

		// Compound assignment is a reassignment - check variable exists in lint mode
		if p.LintMode {
			exists := false
			if _, ok := p.variableTypes[name.Value]; ok {
				exists = true
			}
			if !exists {
				if _, ok := p.declaredVars[name.Value]; ok {
					exists = true
				}
			}
			if !exists {
				if p.functionScope != nil {
					if _, ok := p.functionScope[name.Value]; ok {
						exists = true
					}
				}
			}
			if !exists {
				errMsg := fmt.Sprintf("Cannot reassign to undeclared variable '%s'. Use '=' or ':=' to declare first", name.Value)
				p.recordErrorAtLine(errMsg, line)
			}
		}

		// Create assignment: identifier: (identifier + value)
		return p.newNode(ASTNode{
			Type:     NODE_ASSIGNMENT,
			Value:    name.Value,           // Variable name goes in Value field
			Children: []*ASTNode{binaryOp}, // Binary op is the value being assigned
			Line:     line,
		})
	}

	// NEW SYNTAX: Check for `identifier = value` (reassignment) or `identifier := value` (tuple smart assign)
	if p.pos+1 < len(p.tokens) && (p.tokens[p.pos+1].Type == TOKEN_EQUALS || p.tokens[p.pos+1].Type == TOKEN_WALRUS) {
		name := p.expect(TOKEN_IDENTIFIER)
		line := name.Line
		varName := name.Value

		// Check if the variable name is in SCREAMING_SNAKE_CASE - if so, treat as constant
		if isScreamingSnakeCase(name.Value) {
			// Constants can use = or := syntax
			p.advance() // consume = or :=

			// In lint mode, check if constant is being redeclared
			if p.LintMode {
				if existingLine, exists := p.constants[name.Value]; exists {
					errMsg := fmt.Sprintf("Can't redeclare a constant declared on line %d", existingLine)
					p.recordError(errMsg)
				} else {
					p.constants[name.Value] = line
					// Track if constant is declared in main function
					if p.currentFunctionName == "main" {
						p.constantsInMain[name.Value] = true

						// Check if this constant was used earlier in main
						if usageLines, wasUsed := p.constantUsages[name.Value]; wasUsed {
							for _, usageLine := range usageLines {
								if usageLine < line {
									errMsg := fmt.Sprintf("use of const '%s' before its declared on line %d", name.Value, line)
									p.recordErrorAtLine(errMsg, usageLine)
								}
							}
						}
					}
				}
			}

			// Skip newlines before parsing value
			for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
				p.advance()
			}

			value := p.parseExpression()

			// In lint mode, track the constant's type
			if p.LintMode {
				inferredType := p.inferType(value)
				if inferredType != "unknown" {
					p.variableTypes[name.Value] = inferredType
				}
			}

			return p.newNode(ASTNode{
				Type:     NODE_CONSTANT_DECLARATION,
				Value:    name.Value,
				DataType: "", // No explicit type for = or :=
				Line:     line,
				Column:   name.Column,
				Children: []*ASTNode{value},
			})
		}

		// Check which operator we're consuming
		opToken := p.current()

		// '=' is for reassignment (not declaration)
		p.advance() // consume = or :=

		// Warn/Error if using := for single variable (should use : or :type=)
		if opToken.Type == TOKEN_WALRUS && p.LintMode {
			errMsg := "Can't use walrus ':=' without a type (for single var); use ':type=' for explicit type or ':' to declare or '=' to reassign"
			p.recordErrorAtLine(errMsg, line)
		}

		// '=' is reassignment - check if variable exists
		if opToken.Type == TOKEN_EQUALS {
			if p.LintMode {
				_, existsInFunc := p.functionScope[varName]
				_, existsLocal := p.declaredVars[varName]
				_, existsGlobal := p.globalVars[varName]
				if !existsGlobal && p.programNames != nil {
					existsGlobal = p.programNames[varName]
				}
				alreadyDeclared := existsInFunc || existsLocal || existsGlobal

				if !alreadyDeclared && varName != "_" {
					errMsg := fmt.Sprintf("Cannot assign to undeclared variable '%s'. Use ':' or '%s:type=' for an explicit type", varName, varName)
					p.recordErrorAtLine(errMsg, line)
				}

				// Type check for reassignment
				if alreadyDeclared {
					existingType := ""
					if t, ok := p.functionScope[varName]; ok {
						existingType = t
					} else if t, ok := p.variableTypes[varName]; ok {
						existingType = t
					}

					// Parse the value to check type compatibility
					for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
						p.advance()
					}
					value := p.parseExpression()
					inferredType := p.inferType(value)

					if existingType != "" && inferredType != "unknown" && !p.checkTypeCompatibility(existingType, inferredType, value) {
						errMsg := fmt.Sprintf("Type mismatch: can't reassign %s (type %s) with value of type %s", varName, existingType, inferredType)
						p.recordErrorAtLine(errMsg, line)
					}

					// Return reassignment node
					return p.newNode(ASTNode{
						Type:     NODE_ASSIGNMENT,
						Value:    name.Value,
						Children: []*ASTNode{value},
						Line:     line,
					})
				}
			}

			// If not in lint mode or variable doesn't exist, parse value and return reassignment node
			for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
				p.advance()
			}
			value := p.parseExpression()

			return p.newNode(ASTNode{
				Type:     NODE_ASSIGNMENT,
				Value:    name.Value,
				Children: []*ASTNode{value},
				Line:     line,
			})
		}

		// Skip newlines before parsing value
		for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
			p.advance()
		}

		value := p.parseDeclarationValue()

		// Record the declaration in every mode; see nameIsKnownVariable.
		p.recordKnownVar(name.Value)
		if !p.inFunctionBody && name.Value != "_" {
			p.globalVars[name.Value] = line
		}

		// In lint mode, infer and track the variable's type (but not for _ placeholder)
		if p.LintMode && name.Value != "_" {
			inferredType := p.inferType(value)
			if inferredType != "unknown" {
				p.variableTypes[name.Value] = inferredType
			}
		}

		if isStatic {
			if p.LintMode {
				p.recordErrorAtLine("`static` needs a declaration (`static x: Type = value`); this is not one", line)
			}
		}
		return p.newNode(ASTNode{
			Type:     NODE_VARIABLE_DECLARATION,
			Value:    name.Value,
			DataType: "", // Empty means type is inferred
			Line:     line,
			Column:   name.Column,
			IsStatic: isStatic,
			Children: []*ASTNode{value},
		})
	}

	if p.pos+1 < len(p.tokens) && p.tokens[p.pos+1].Type == TOKEN_ASSIGN {
		// Assignment with possible type annotation
		name := p.expect(TOKEN_IDENTIFIER)
		line := name.Line

		// Check if the variable name is in SCREAMING_SNAKE_CASE - if so, treat as constant
		if isScreamingSnakeCase(name.Value) {
			// Convert to constant declaration (same as MY_CONST::"value")
			p.expect(TOKEN_ASSIGN) // consume :

			// In lint mode, check if constant is being redeclared
			if p.LintMode {
				if existingLine, exists := p.constants[name.Value]; exists {
					errMsg := fmt.Sprintf("Can't redeclare a constant declared on line %d",
						existingLine)
					p.recordError(errMsg)
				} else {
					// Register this constant
					p.constants[name.Value] = line
					// Track if constant is declared in main function
					if p.currentFunctionName == "main" {
						p.constantsInMain[name.Value] = true

						// Check if this constant was used earlier in main
						if usageLines, wasUsed := p.constantUsages[name.Value]; wasUsed {
							for _, usageLine := range usageLines {
								if usageLine < line {
									errMsg := fmt.Sprintf("use of const '%s' before its declared on line %d", name.Value, line)
									p.recordErrorAtLine(errMsg, usageLine)
								}
							}
						}
					}
				}
			}

			// Check for type annotation (type=)
			var explicitType string
			if p.current().Type == TOKEN_INT_TYPE || p.current().Type == TOKEN_FLOAT_TYPE ||
				p.current().Type == TOKEN_STRING_TYPE || p.current().Type == TOKEN_BOOL_TYPE ||
				p.current().Type == TOKEN_DICT_TYPE || p.current().Type == TOKEN_ARRAY_TYPE ||
				p.current().Type == TOKEN_IDENTIFIER {

				possibleType := p.current().Value
				// Look ahead to see if there's an = after the type
				if p.peek(1).Type == TOKEN_EQUALS {
					explicitType = possibleType
					p.advance() // consume type
					p.advance() // consume =
				}
			}

			// Skip newlines before parsing value for multiline literals
			for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
				p.advance()
			}

			// Regular constant value
			value := p.parseExpression()

			// In lint mode, track the constant's type
			if p.LintMode {
				if explicitType != "" {
					resolvedType := p.resolveTypeAlias(explicitType)
					p.variableTypes[name.Value] = resolvedType
				} else {
					inferredType := p.inferType(value)
					if inferredType != "unknown" {
						p.variableTypes[name.Value] = inferredType
					}
				}
			}

			return p.newNode(ASTNode{
				Type:     NODE_CONSTANT_DECLARATION,
				Value:    name.Value,
				DataType: explicitType,
				Line:     line,
				Column:   name.Column,
				Children: []*ASTNode{value},
			})
		}

		p.expect(TOKEN_ASSIGN)

		// Skip newlines after colon for multiline expressions
		for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
			p.advance()
		}

		// NEW SYNTAX: ':' is ALWAYS a declaration
		// - var: value → declaration with inference
		// - var:type=value → declaration with explicit type
		var explicitType string
		isDeclaration := true

		// A function type annotation: f: fn|int|->int = (x:int): x * 2
		if p.current().Type == TOKEN_FN {
			explicitType = p.parseFunctionTypeString()
			if p.current().Type == TOKEN_EQUALS {
				p.advance()
			}
		} else if p.current().Type == TOKEN_INT_TYPE || p.current().Type == TOKEN_FLOAT_TYPE ||
			p.current().Type == TOKEN_STRING_TYPE || p.current().Type == TOKEN_BOOL_TYPE ||
			p.current().Type == TOKEN_CHAR_TYPE || p.current().Type == TOKEN_DICT_TYPE ||
			p.current().Type == TOKEN_ARRAY_TYPE ||
			p.current().Type == TOKEN_IDENTIFIER {

			// A cast opens with parens: int(5), string(n). Without this the
			// type keyword was taken as an annotation and the paren that
			// followed was left dangling.
			if (p.current().Type == TOKEN_INT_TYPE || p.current().Type == TOKEN_FLOAT_TYPE ||
				p.current().Type == TOKEN_CHAR_TYPE || p.current().Type == TOKEN_STRING_TYPE ||
				p.current().Type == TOKEN_BOOL_TYPE) &&
				(p.peek(1).Type == TOKEN_LPAREN) {
				// This is a cast, not a type annotation - treat as a declaration whose
				// type is inferred from the cast expression. isDeclaration is already
				// true, so just fall through.
			} else if p.current().Type == TOKEN_IDENTIFIER && p.peek(1).Type == TOKEN_LANGLE {
				// Check if this is a type annotation (Type<...>) or dict access (var<key>)
				// Types are capitalized, variables are lowercase
				// Exception: 'dict' is a type keyword even though lowercase
				identValue := p.current().Value
				isType := (len(identValue) > 0 && identValue[0] >= 'A' && identValue[0] <= 'Z') || identValue == "dict" || identValue == "array"

				if !isType {
					// This is a variable followed by <, not a type annotation
					// Fall through to parse as expression (dict access)
				} else {
					// This is a type annotation, continue with type parsing
					possibleType := p.current().Value

					// Handle type<...> syntax
					if p.peek(1).Type == TOKEN_EQUALS || p.peek(1).Type == TOKEN_LANGLE {
						// Non-collection types with = or <
						explicitType = possibleType
						isDeclaration = true
						p.advance() // consume type
						if p.current().Type == TOKEN_EQUALS {
							p.advance() // consume =
						}
						// If TOKEN_LANGLE, DON'T consume it - but we need to handle it specially below
					}
				}
			} else {
				// This might be a type annotation
				possibleType := p.current().Value

				// Namespace-qualified type: `h: combat.Hero = ...`. Only when
				// a declaration follows (a bare `x: obj.field` is a value).
				if p.peek(1).Type == TOKEN_DOT {
					save := p.pos
					dotted := p.parseDottedTypeName()
					if p.current().Type == TOKEN_EQUALS {
						explicitType = dotted
						isDeclaration = true
						p.advance() // consume =
					} else if p.current().Type == TOKEN_LANGLE && len(dotted) > 0 && dotted[0] >= 'A' && dotted[0] <= 'Z' {
						explicitType = dotted
						isDeclaration = true
					} else if p.current().Type == TOKEN_LBRACKET && len(dotted) > 0 && dotted[0] >= 'A' && dotted[0] <= 'Z' {
						// generic instantiation: combat.Box[int] (capitalised,
						// unlike the value `h.box.items[0]`)
						explicitType = p.parseGenericTypeSuffix(dotted)
						isDeclaration = true
						if p.current().Type == TOKEN_EQUALS {
							p.advance()
						}
					} else {
						// `n: v.length()` is an inferred declaration, not a
						// type: put the dotted chain back for the value parse.
						p.pos = save
					}
				} else if (p.current().Type == TOKEN_ARRAY_TYPE || p.current().Type == TOKEN_DICT_TYPE ||
					(p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "dict") ||
					(p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "buffer") ||
					(p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "view")) &&
					(p.peek(1).Type == TOKEN_LBRACKET || p.peek(1).Type == TOKEN_LANGLE) {
					baseType := possibleType
					isDict := p.current().Type == TOKEN_DICT_TYPE || p.current().Value == "dict"
					bracketType := p.peek(1).Type
					p.advance() // consume array/dict
					p.advance() // consume [ or <

					if isDict {
						// dict[key_type, value_type]= or dict<key_type, value_type>=
						keyType := p.parseComplexReturnType()
						if p.current().Type == TOKEN_COMMA {
							p.advance()
							valueType := p.parseComplexReturnType()
							endBracket := TOKEN_RBRACKET
							if bracketType == TOKEN_LANGLE {
								endBracket = TOKEN_RANGLE
							}
							// Handle dict<string,string>= case where >= is tokenized as GREATER_EQUAL
							if p.current().Type == endBracket {
								p.advance() // consume ] or >
								if bracketType == TOKEN_LANGLE {
									possibleType = fmt.Sprintf("%s<%s,%s>", baseType, keyType, valueType)
								} else {
									possibleType = fmt.Sprintf("%s[%s,%s]", baseType, keyType, valueType)
								}
								explicitType = possibleType
								isDeclaration = true
								// Expect = after typed collection
								if p.current().Type == TOKEN_EQUALS {
									p.advance() // consume =
								} else if p.current().Type == TOKEN_LANGLE {
									p.recordWarningAtLine("Missing '=' between dict type and value literal. Use: dict<...>= <...>", line, name.Column)
								}
							} else if bracketType == TOKEN_LANGLE && p.current().Type == TOKEN_GREATER_EQUAL {
								// Special case: dict<string,string>= where >= is tokenized as a single token
								// Treat >= as > followed by = in this context
								p.advance() // consume >=, which acts as both > and =
								possibleType = fmt.Sprintf("%s<%s,%s>", baseType, keyType, valueType)
								explicitType = possibleType
								isDeclaration = true
								// No need to consume = separately, it was part of >=
							}
						}
					} else {
						// array[element_type]= - supports arbitrarily nested
						// arrays like array[array[array[int]]] via recursion
						// on the element type.
						var readElem func() string
						readElem = func() string {
							if p.current().Value == "array" && p.peek(1).Type == TOKEN_LBRACKET {
								p.advance() // array
								p.advance() // [
								inner := readElem()
								p.expect(TOKEN_RBRACKET)
								return "array[" + inner + "]"
							}
							return p.parseComplexReturnType()
						}
						elementType := readElem()
						if p.current().Type == TOKEN_RBRACKET {
							p.advance() // consume ]
							possibleType = fmt.Sprintf("%s[%s]", baseType, elementType)
							explicitType = possibleType
							isDeclaration = true
							// Expect = after typed collection
							if p.current().Type == TOKEN_EQUALS {
								p.advance() // consume =
							} else if p.current().Type == TOKEN_LBRACKET {
								p.recordWarningAtLine("Missing '=' between array type and value literal. Use: array[...]= [...]", line, name.Column)
							}
						}
					}
					// After parsing typed collection, we're done with type annotation
				} else if p.peek(1).Type == TOKEN_LBRACKET && len(possibleType) > 0 &&
					possibleType[0] >= 'A' && possibleType[0] <= 'Z' {
					// Generic struct annotation: `b: Box[int] = ...`.
					p.advance() // consume type name
					explicitType = p.parseGenericTypeSuffix(possibleType)
					isDeclaration = true
					if p.current().Type == TOKEN_EQUALS {
						p.advance()
					}
				} else if p.peek(1).Type == TOKEN_EQUALS || p.peek(1).Type == TOKEN_LANGLE {
					// Non-collection types with = or <
					explicitType = possibleType
					isDeclaration = true
					p.advance() // consume type
					// A pointer type: `Ext*`.
					explicitType = p.parsePointerSuffix(explicitType)
					if p.current().Type == TOKEN_EQUALS {
						p.advance() // consume =
					}
					// If TOKEN_LANGLE, DON'T consume it - but we need to handle it specially below
				} else if (p.peek(1).Type == TOKEN_MULTIPLY || p.peek(1).Type == TOKEN_POWER) && p.pointerTypeAhead() {
					// A pointer type: `p: Ext* = &ext`. The type name is
					// followed by the pointer stars, then the value. A
					// multiplication is not a pointer type: `x: a * b`
					// declares a value.
					p.advance() // consume the type name
					explicitType = p.parsePointerSuffix(possibleType)
					isDeclaration = true
					if p.current().Type == TOKEN_EQUALS {
						p.advance() // consume =
					}
				}
			}
		}

		// Special handling: if we have explicitType and current token is LANGLE,
		// this is struct initialization like: name : type<...>
		// We need to parse it as identifier<...> pattern to preserve the type name
		// But NOT for dict types - those use <> for literals
		var value *ASTNode
		if explicitType != "" && p.current().Type == TOKEN_LANGLE && !strings.Contains(explicitType, "dict") {
			// Manually handle the object literal with type name (not dict)
			p.advance() // consume <

			// Check for empty <>
			if p.current().Type == TOKEN_RANGLE {
				p.advance()
				value = p.newNode(ASTNode{
					Type:     NODE_OBJECT_LITERAL,
					DataType: "object",
					Value:    explicitType, // Set the type name
					Children: []*ASTNode{},
					Line:     line,
				})
			} else if p.looksLikeObjectFields() {
				// Parse object literal with properties
				value = p.parseObjectLiteralRaw()
				if value.Type == NODE_OBJECT_LITERAL {
					value.Value = explicitType // Set the type name
					value.Line = line          // Set the line number
					if p.current().Type == TOKEN_DOT {
						value = p.parseMemberAccessChain(value)
					}
				}
			} else {
				// Parse as regular expression (fallback), or a result spawn.
				value = p.parseDeclarationValue()
			}
		} else {
			// Skip newlines before parsing value for multiline literals
			for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
				p.advance()
			}
			value = p.parseDeclarationValue()
		}

		// Type checking in lint mode
		if p.LintMode {
			varName := name.Value

			// Check function scope first, then global scope
			existingType := ""
			exists := false

			if p.functionScope != nil {
				if t, ok := p.functionScope[varName]; ok {
					existingType = t
					exists = true
				}
			}
			if !exists {
				if t, ok := p.variableTypes[varName]; ok {
					existingType = t
					exists = true
				}
			}
			// Also check declaredVars (for variables declared with = or :=)
			if !exists {
				if _, ok := p.declaredVars[varName]; ok {
					// Variable was declared, get its type
					if t, ok := p.variableTypes[varName]; ok {
						existingType = t
						exists = true
					} else {
						exists = true // Declared but type unknown
					}
				}
			}

			// NEW SYNTAX: Check if this is reassignment without declaration
			// (This shouldn't happen with ':' since isDeclaration is always true for ':')
			if !isDeclaration && !exists && varName != "_" {
				errMsg := fmt.Sprintf("Cannot assign to undeclared variable '%s'. Use ':' or '%s:type=' for an explicit type", varName, varName)
				p.recordErrorAtLine(errMsg, line)
			}

			if !isDeclaration && exists {
				// Reassignment - check type compatibility
				inferredType := p.inferType(value)

				// For struct types, normalize the comparison
				// existingType might be "typename" while inferredType is "struct:typename"
				expectedType := existingType
				if inferredType != "unknown" && strings.HasPrefix(inferredType, "struct:") {
					// If inferred type has struct: prefix but existing doesn't, add it
					if !strings.HasPrefix(expectedType, "struct:") {
						expectedType = "struct:" + expectedType
					}
				}

				if !p.checkTypeCompatibility(expectedType, inferredType, value) {
					errMsg := fmt.Sprintf("Type mismatch (line %d): can't use %s:%s as %s",
						line, varName, existingType, inferredType)
					p.recordError(errMsg)
				}
			} else if isDeclaration {
				// Declaration - store the type (clone-on-write first: the
				// target below may be the aliased branch map).
				p.ensureOwnScope()
				// If inside a function, store in function scope, otherwise global
				targetScope := p.variableTypes
				if p.inFunctionBody && p.functionScope != nil {
					targetScope = p.functionScope
				}

				// Check for redeclaration (but allow _ placeholder)
				if exists && varName != "_" {
					var errMsg string
					if existingLine, hasLine := p.declaredVars[varName]; hasLine {
						errMsg = fmt.Sprintf("Variable '%s' already declared on line %d; use '=' to update variable", varName, existingLine)
					} else {
						errMsg = fmt.Sprintf("Variable '%s' already declared; use '=' to update variable", varName)
					}
					if colon, ok := p.findAssignColon(line, name.Column); ok {
						p.Errors = append(p.Errors, ParseError{
							Message: errMsg,
							Line:    line,
							Column:  name.Column,
							Fix: &DiagnosticFix{Title: "Use '=' for reassignment", Edits: []DiagnosticEdit{{
								Line: colon.Line, Column: colon.Column, EndLine: colon.Line, EndColumn: colon.Column + 1, Text: "=",
							}}},
						})
					} else {
						p.recordErrorAtLine(errMsg, line)
					}
				}

				// Track in declaredVars for later reassignment checks (except for _ placeholder)
				if varName != "_" {
					p.ensureOwnScope()
					p.declaredVars[varName] = line
				}

				if explicitType != "" {
					if varName != "_" {
						targetScope[varName] = explicitType
					}
					typeErrorReported := false

					// A size_t/ptrdiff_t/i64 value cannot fit a 32-bit int.
					if isNarrowAhoyIntType(explicitType) {
						if inferred := p.inferType(value); isWideAhoyIntType(inferred) {
							p.recordErrorAtLine(fmt.Sprintf("Type mismatch (line %d): can't store %s in %s without an explicit %s(...) conversion", line, inferred, explicitType, explicitType), line)
							typeErrorReported = true
						}
					}

					// Validate bool type - don't allow 0 or 1 literal assignments
					if explicitType == "bool" && value.Type == NODE_NUMBER {
						if value.Value == "0" || value.Value == "1" {
							errMsg := fmt.Sprintf("Boolean variable '%s' should use 'true' or 'false', not '%s' (line %d)", varName, value.Value, line)
							p.recordError(errMsg)
							typeErrorReported = true
						}
					}

					// Distinct annotations check their initializer strictly:
					// a literal of the base kind converts, anything else needs
					// an explicit Name(value) conversion.
					if _, isDistinct := p.distinctTypes[explicitType]; isDistinct {
						inferredType := p.inferType(value)
						if !p.checkTypeCompatibility(explicitType, inferredType, value) {
							errMsg := fmt.Sprintf("Type mismatch (line %d): can't use %s as %s", line, inferredType, explicitType)
							p.recordError(errMsg)
							typeErrorReported = true
						}
					}

					// Track object literal properties
					if value.Type == NODE_OBJECT_LITERAL {
						p.trackObjectLiteralProperties(varName, value)
					}

					// Validate switch statement return types match explicit type
					if value.Type == NODE_SWITCH_STATEMENT {
						p.validateSwitchReturnTypesWithExpected(value, explicitType, line)
					}

					// Validate typed collections match
					if strings.HasPrefix(explicitType, "array[") || strings.HasPrefix(explicitType, "dict[") ||
						strings.HasPrefix(explicitType, "dict<") {
						inferredType := p.inferType(value)
						if !p.collectionTypeMatches(explicitType, inferredType) {
							errMsg := fmt.Sprintf("Type mismatch (line %d): expected %s but got %s", line, explicitType, inferredType)
							p.recordError(errMsg)
							typeErrorReported = true
						}
					}

					// General initializer check: every annotated declaration
					// (except char, whose single-character string slots are
					// validated separately) must agree with its value. Without
					// this, `x: int = "str"` passed lint and produced garbage
					// or a segfault at runtime.
					if !typeErrorReported && explicitType != "char" {
						inferredType := p.inferType(value)
						// Untyped/coarse inference (literals, untyped arrays)
						// is not a verdict; the specialized checks above own
						// arrays, dicts and object literals.
						// Integer-family spellings widen freely (and literal
						// ranges are checked above), so only compare across
						// genuinely different families (int vs float/string/
						// bool/struct/pointer).
						intFamily := isIntFamilyType(explicitType) && isIntFamilyType(inferredType)
						if !intFamily && inferredType != "" && inferredType != "unknown" &&
							inferredType != "array" && inferredType != "dict" && inferredType != "object" {
							expectedType := explicitType
							if strings.HasPrefix(inferredType, "struct:") && !strings.HasPrefix(expectedType, "struct:") {
								expectedType = "struct:" + expectedType
							}
							if !p.checkTypeCompatibility(expectedType, inferredType, value) {
								shown := strings.TrimPrefix(inferredType, "struct:")
								p.recordErrorAtLine(fmt.Sprintf("Type mismatch: cannot initialize '%s' (type %s) with value of type %s", varName, explicitType, shown), line)
							}
						}
					}
				} else {
					// Check if this is a switch expression without explicit type
					if value.Type == NODE_SWITCH_STATEMENT {
						errMsg := fmt.Sprintf("Switch expression variable '%s' requires explicit type", varName)
						p.recordErrorAtLine(errMsg, line)
					}

					// Infer type from value (except for _ placeholder)
					inferredType := p.inferType(value)
					if inferredType != "unknown" && varName != "_" {
						targetScope[varName] = inferredType

						// Track object literal properties
						if value.Type == NODE_OBJECT_LITERAL {
							p.trackObjectLiteralProperties(varName, value)
						}
					}
				}

				// Validate property assignment for struct reassignments
				if value.Type == NODE_MEMBER_ACCESS && len(value.Children) > 0 {
					// This is a property assignment like obj.prop: value
					// We'll handle this in the reassignment validation below
				}

				// Track array lengths for bounds checking
				if value.Type == NODE_ARRAY_LITERAL {
					p.arrayLengths[varName] = ArrayInfo{
						Length:  len(value.Children),
						IsKnown: true,
					}
				} else if value.Type == NODE_METHOD_CALL {
					// Track arrays created by methods
					p.trackArrayMethodLength(varName, value)
				}
			}
		}

		// Track dict keys for `: vs =` lint (d["k"]: new, d["k"] = update).
		if p.LintMode && value.Type == NODE_DICT_LITERAL {
			p.trackDictKeys(name.Value, value)
		}

		// Record the name in every mode; see nameIsKnownVariable. This is the main
		// declaration path (`name: value` and `name:type= value`), and it builds
		// its node through nodeType rather than a literal, so it is easy to miss.
		p.recordKnownVar(name.Value)
		if !p.inFunctionBody && isDeclaration && name.Value != "_" {
			p.globalVars[name.Value] = line
		}

		// Return appropriate node type based on whether this is declaration or reassignment
		nodeType := NODE_ASSIGNMENT
		if isDeclaration {
			nodeType = NODE_VARIABLE_DECLARATION
		}
		if isStatic && nodeType != NODE_VARIABLE_DECLARATION && p.LintMode {
			p.recordErrorAtLine("`static` needs a declaration (`static x: Type = value`); this is not one", line)
		}

		return p.newNode(ASTNode{
			Type:     nodeType,
			Value:    name.Value,
			DataType: explicitType,
			IsStatic: isStatic && nodeType == NODE_VARIABLE_DECLARATION,
			Children: []*ASTNode{value},
			Line:     line,
			Column:   name.Column,
		})
	}

	return p.parseExpression()
}

// Bitwise operators must work inside call arguments (print(a & b)) and cast
// arguments, but the argument grammar deliberately stops short of comparisons
// so a `>` cannot be eaten. These words cannot be mistaken for the comma or the
// closing paren, so the three bitwise levels and shifts are safe to include.
// parseCallArgumentExpression parses one argument of a call.
//
// It used to be a second copy of the expression chain that stopped at the
// bitwise operators, so a comparison or a logical operator inside an
// argument list was a parse error: `print(x > 2)` did not parse, and so no
// lambda with a comparison in it parsed either. The main chain already
// handles every operator, so the argument uses it.
func (p *Parser) parseCallArgumentExpression() *ASTNode {
	return p.parseOrExpression()
}

func (p *Parser) parseArgBitwiseOr() *ASTNode {
	left := p.parseArgBitwiseXor()
	for (p.current().Type == TOKEN_BOR || p.current().Type == TOKEN_PIPE) &&
		(p.current().Type != TOKEN_PIPE || p.pipeIsBitwiseOr()) {
		op := p.current()
		p.advance()
		right := p.parseArgBitwiseXor()
		left = p.newNode(ASTNode{Type: NODE_BINARY_OP, Value: op.Value, Children: []*ASTNode{left, right}})
	}
	return left
}

func (p *Parser) parseArgBitwiseXor() *ASTNode {
	left := p.parseArgBitwiseAnd()
	for p.current().Type == TOKEN_BXOR {
		op := p.current()
		p.advance()
		right := p.parseArgBitwiseAnd()
		left = p.newNode(ASTNode{Type: NODE_BINARY_OP, Value: op.Value, Children: []*ASTNode{left, right}})
	}
	return left
}

func (p *Parser) parseArgBitwiseAnd() *ASTNode {
	left := p.parseShiftExpression()
	for p.current().Type == TOKEN_BAND || p.current().Type == TOKEN_AMPERSAND {
		op := p.current()
		p.advance()
		right := p.parseShiftExpression()
		left = p.newNode(ASTNode{Type: NODE_BINARY_OP, Value: op.Value, Children: []*ASTNode{left, right}})
	}
	return left
}

func (p *Parser) parseCallArgument() *ASTNode {
	// Single-parameter lambda in a call: f(x do x * 2). `do` cannot be a
	// named-argument separator, so this is unambiguous with the `x: value`
	// form below.
	if !p.inObjectLiteral && !p.inDictLiteral && !p.inArrayLiteral &&
		p.current().Type == TOKEN_IDENTIFIER && p.peek(1).Type == TOKEN_DO {
		return p.parseLambda()
	}

	// Check for named argument: name: value
	// Only parse as named arg if we're in a function call context
	// and not in an object/dict/array literal
	if !p.inObjectLiteral && !p.inDictLiteral && !p.inArrayLiteral &&
		p.current().Type == TOKEN_IDENTIFIER && p.peek(1).Type == TOKEN_ASSIGN {
		paramName := p.current().Value
		p.advance() // consume identifier
		p.advance() // consume :

		// Parse the value
		value := p.parseCallArgumentExpression()

		// Create a special node to represent named argument
		return p.newNode(ASTNode{
			Type:  NODE_BINARY_OP,
			Value: "named_arg",
			Children: []*ASTNode{
				{Type: NODE_IDENTIFIER, Value: paramName},
				value,
			},
		})
	}

	// Calls nest with parens now: print(len(items)). No speculation is
	// needed — `name(` always opens a call, `)` always closes one.

	// Parse an expression but stop at comma, paren, or comparison operators
	// Use parseCallArgumentExpression to avoid treating <> as comparisons; it
	// still accepts the word bitwise operators and shifts.
	arg := p.parseCallArgumentExpression()
	p.markEscapingArrayArgument(arg)
	return arg
}

// markEscapingArrayArgument forgets the tracked length of an array handed to a
// call. Arrays are pointers, so a callee may push into it (assets_drain_text
// fills its out array), and the bounds check would then report valid literal
// reads as out of bounds. Losing a check is quiet; a false error stops the
// build.
func (p *Parser) markEscapingArrayArgument(arg *ASTNode) {
	if arg == nil || arg.Type != NODE_IDENTIFIER {
		return
	}
	if _, tracked := p.arrayLengths[arg.Value]; tracked {
		p.arrayLengths[arg.Value] = ArrayInfo{IsKnown: false}
	}
}

// canStartExpression reports whether a token can be the first token of an
// expression. It disambiguates a pipe that opens a nested or method call from a
// pipe that closes the enclosing call: an opening pipe is always followed by an
// argument (or by another pipe, for an empty argument list), while a closing
// pipe is followed by whatever comes after the call - a newline, `$`, `then`,
// an operator, a comma, or a closing bracket.
func canStartExpression(t TokenType) bool {
	switch t {
	case TOKEN_NOT, TOKEN_MINUS, TOKEN_CARET, TOKEN_AMPERSAND, TOKEN_BNOT,
		TOKEN_NUMBER, TOKEN_STRING, TOKEN_RAW_STRING, TOKEN_F_STRING, TOKEN_CHAR,
		TOKEN_TRUE, TOKEN_FALSE, TOKEN_NULL, TOKEN_IDENTIFIER,
		TOKEN_LBRACE, TOKEN_LANGLE, TOKEN_LBRACKET, TOKEN_LPAREN,
		TOKEN_SWITCH, TOKEN_INT_TYPE, TOKEN_FLOAT_TYPE, TOKEN_CHAR_TYPE,
		TOKEN_STRING_TYPE:
		return true
	}
	return false
}

// tryParseNestedCall parses `name(args)` as a call while the parser is inside
// another call's argument list, so that print(len(items)) works.
//
// A nested call is accepted only when its own closing pipe is immediately
// followed by another pipe, which can then only be the enclosing call's closing
// pipe. Anything else is rolled back - position and any diagnostics recorded
// while trying - so `print(x)` still parses as a plain identifier argument.
func (p *Parser) tryParseNestedCall(name Token) (result *ASTNode) {
	savedPos := p.pos
	savedErrors := len(p.Errors)

	// This is speculation: the pipe after the name may open a nested call or
	// it may close the enclosing one. Whatever happens below has to be undone
	// when the guess is wrong - including a panic, which is how the
	// code-generation parser reports a token that cannot start an argument
	// (`if foo(bar) then`, `foo(bar) + 1`). Without the recover those inputs
	// aborted the whole parse instead of rolling back to `bar` being a plain
	// identifier argument.
	savedInFunctionCall := p.inFunctionCall
	savedInArrayLiteral := p.inArrayLiteral
	savedInObjectLiteral := p.inObjectLiteral
	savedInDictLiteral := p.inDictLiteral
	savedBlockDepth := p.blockDepth
	savedFunctionDepth := p.functionDepth
	savedLoopVarScopes := len(p.loopVarScopes)
	defer func() {
		if r := recover(); r != nil {
			p.pos = savedPos
			p.Errors = p.Errors[:savedErrors]
			p.inFunctionCall = savedInFunctionCall
			p.inArrayLiteral = savedInArrayLiteral
			p.inObjectLiteral = savedInObjectLiteral
			p.inDictLiteral = savedInDictLiteral
			p.blockDepth = savedBlockDepth
			p.functionDepth = savedFunctionDepth
			if len(p.loopVarScopes) > savedLoopVarScopes {
				p.loopVarScopes = p.loopVarScopes[:savedLoopVarScopes]
			}
			result = nil
		}
	}()

	// The caller's current token is the callee name; step past it and past the
	// opening pipe, so the loop below sees the first argument.
	p.advance() // consume the identifier
	p.advance() // consume the opening pipe

	call := p.newNode(ASTNode{
		Type:   NODE_CALL,
		Value:  name.Value,
		Line:   name.Line,
		Column: name.Column,
	})

	// An opening pipe is followed by an argument, or by the nested call's own
	// closing pipe. When the token after it cannot start an expression, the
	// pipe belonged to the enclosing call - `if foo(bar) then`, `foo(bar) + 1`,
	// `print(arr.length) $` - and this is not a nested call after all.
	if p.current().Type != TOKEN_PIPE && !canStartExpression(p.current().Type) {
		p.pos = savedPos
		p.Errors = p.Errors[:savedErrors]
		return nil
	}

	p.inFunctionCall++
	for p.current().Type != TOKEN_PIPE && p.current().Type != TOKEN_EOF &&
		p.current().Type != TOKEN_NEWLINE {
		arg := p.parseCallArgument()
		if arg == nil {
			break
		}
		call.Children = append(call.Children, arg)
		if p.current().Type == TOKEN_COMMA {
			p.advance()
			continue
		}
		break
	}
	p.inFunctionCall--

	// With arguments the shape is unambiguous: the nested call's closing pipe
	// must be followed either by the enclosing call's closing pipe
	// (print(len(items))) or by a comma, when it is one of several arguments
	// (print(greet)name(, count)).
	if len(call.Children) > 0 {
		if p.current().Type == TOKEN_PIPE &&
			(p.peek(1).Type == TOKEN_PIPE || p.peek(1).Type == TOKEN_COMMA) {
			p.advance() // consume the nested call's closing pipe
			return call
		}
	} else if p.current().Type == TOKEN_PIPE && !p.nameIsKnownVariable(name.Value) {
		// Zero arguments: `name()` has exactly the same token shape as a plain
		// identifier argument followed by the enclosing call's closing pipe
		// (print(x)), so the name has to decide. A variable wins - in
		// print(len(items)) the two pipes belong to len and print, not to
		// items() - while anything that is not a variable is the call.
		p.advance()
		return call
	}

	// Not a nested call after all: the pipe belonged to the enclosing call.
	p.pos = savedPos
	p.Errors = p.Errors[:savedErrors]
	return nil
}

func (p *Parser) parseBlock() *ASTNode {
	block := p.newNode(ASTNode{Type: NODE_BLOCK})

	for p.current().Type != TOKEN_DEDENT && p.current().Type != TOKEN_EOF {
		if p.current().Type == TOKEN_NEWLINE {
			p.advance()
			continue
		}
		oldPos := p.pos
		stmt := p.parseStatement()
		if stmt != nil {
			block.Children = append(block.Children, stmt)
		}
		if p.pos == oldPos && p.current().Type != TOKEN_EOF {
			p.advance()
		}
	}

	if p.current().Type == TOKEN_DEDENT {
		p.advance()
	}

	return block
}

// parseBlockUntilEnd parses statements until encountering '$' keyword
func (p *Parser) parseBlockUntilEnd(constructName string, startLine int) *ASTNode {
	block := p.newNode(ASTNode{Type: NODE_BLOCK})

	// Remember the depth when entering - if it decreases, a nested $#N closed us
	entryDepth := p.blockDepth
	// Remember the unclosed-block error count: if it grew by the time we
	// hit EOF, an inner frame already named the unclosed region.
	entryUnclosedErrors := p.unclosedBlockErrors

	maxIterations := 10000 // Safety limit to prevent infinite loops
	iterations := 0
	// pendingDedent remembers DEDENTs skipped between statements: indentation
	// is cosmetic (only `$` closes a block), so a statement after a dedent
	// still belongs here. minIndent is the running statement-indent minimum
	// backing that warning (see trackBlockIndent).
	pendingDedent := false
	minIndent := -1

	for p.current().Type != TOKEN_END && p.current().Type != TOKEN_EOF {
		// Check if a nested $#N closed this block
		if p.blockDepth < entryDepth {
			// This block was closed by a nested $#N
			return block
		}

		// Stop if we encounter else/elif (for if and when statements).
		// Only when the else is at this block's own level: an else one
		// level up belongs to an outer if, and taking it here would
		// leave the outer block one `$` short.
		if constructName == "if" || constructName == "elif" || constructName == "#if" {
			bareBranch := (p.current().Type == TOKEN_ELSE || p.current().Type == TOKEN_ELIF) &&
				p.current().Indent == p.constructIndent
			hashedBranch := p.current().Type == TOKEN_HASH &&
				(p.peek(1).Type == TOKEN_ELSE || p.peek(1).Type == TOKEN_ELIF) &&
				p.current().Indent == p.constructIndent
			if bareBranch || hashedBranch {
				p.blockDepth--
				return block
			}
		}

		iterations++
		if iterations > maxIterations {
			errMsg := fmt.Sprintf("Parser safety limit reached while parsing %s at line %d - possible infinite loop", constructName, startLine)
			if p.LintMode {
				p.recordError(errMsg)
			} else {
				panic(errMsg)
			}
			break
		}

		// Save position to detect if we're stuck
		oldPos := p.pos

		if p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_DEDENT {
			if p.current().Type == TOKEN_DEDENT {
				pendingDedent = true
			}
			p.advance()
			continue
		}
		// An INDENT mid-block means the next statement sits deeper than
		// the current depth. A block-opening keyword legitimately
		// starts a nested block here and parses as before; anything
		// else is an over-indented simple statement. Indentation is
		// cosmetic (only `$` closes a block), so it still belongs to
		// THIS block: warn plainly and parse it here instead of
		// failing later with a bare "Unexpected token indent".
		if p.current().Type == TOKEN_INDENT {
			stmtLine2 := p.current().Line
			j := p.pos
			for j < len(p.tokens) && p.tokens[j].Type == TOKEN_INDENT {
				j++
			}
			opensBlock := false
			silent := false
			if j < len(p.tokens) {
				switch p.tokens[j].Type {
				case TOKEN_IF, TOKEN_LOOP, TOKEN_WHILE, TOKEN_SWITCH, TOKEN_FUNC,
					TOKEN_STRUCT, TOKEN_ENUM, TOKEN_ALIAS, TOKEN_WHEN:
					opensBlock = true
				case TOKEN_NEWLINE, TOKEN_END, TOKEN_EOF, TOKEN_DEDENT:
					silent = true
				}
			}
			if !opensBlock && !silent && minIndent >= 0 {
				indent := p.sourceLineIndent(stmtLine2)
				col := indent + 1
				if col < 1 {
					col = 1
				}
				p.recordWarningAtLine(fmt.Sprintf("indentation is cosmetic in Ahoy (only '$' closes a block): this statement is indented deeper but still belongs to the '%s' block; run `ahoy fmt` to align it, or move '$' up if it should be outside", constructName), stmtLine2, col)
			}
			for p.current().Type == TOKEN_INDENT {
				p.advance()
			}
			continue
		}
		stmtLine := p.current().Line
		stmt := p.parseStatement()
		if stmt != nil {
			block.Children = append(block.Children, stmt)
			p.trackBlockIndent(constructName, pendingDedent, stmtLine, &minIndent)
		}
		pendingDedent = false

		// Safety check: if position hasn't advanced, force advance to prevent infinite loop
		if p.pos == oldPos && p.current().Type != TOKEN_EOF {
			p.advance()
		}
	}

	if p.current().Type == TOKEN_END {
		token := p.current()
		p.advance() // consume 'end'

		// Decrement blockDepth for this block closure
		p.blockDepth--

		// Handle $#N syntax - this TOKEN_END closes this block, but may close additional parent blocks
		if strings.HasPrefix(token.Value, "$#") {
			countStr := strings.TrimPrefix(token.Value, "$#")
			count, err := strconv.Atoi(countStr)

			// Validate $#N syntax
			if err != nil || count <= 0 {
				if p.LintMode {
					p.Errors = append(p.Errors, ParseError{
						Message: fmt.Sprintf("Invalid $# syntax: %s (must be positive integer)", token.Value),
						Line:    token.Line,
						Column:  token.Column,
					})
				}
			} else if count > p.blockDepth+1 { // +1 because we already decremented once
				if p.LintMode {
					p.Errors = append(p.Errors, ParseError{
						Message: fmt.Sprintf("Cannot close %d blocks, only %d block(s) open", count, p.blockDepth+1),
						Line:    token.Line,
						Column:  token.Column,
					})
				}
			}

			if err == nil && count > 1 {
				// This $ closed the current block (already decremented above)
				// Need to close count-1 more blocks
				p.blockDepth -= (count - 1)

				// Pop additional loop var scopes
				for i := 1; i < count && len(p.loopVarScopes) > 0; i++ {
					if p.blockDepth >= 0 && len(p.loopVarScopes) > p.blockDepth {
						p.loopVarScopes = p.loopVarScopes[:len(p.loopVarScopes)-1]
					} else if len(p.loopVarScopes) > 0 {
						p.loopVarScopes = p.loopVarScopes[:len(p.loopVarScopes)-1]
					}
				}
			}
		}
	} else {
		// EOF with this block still open. If an inner block already
		// reported the unclosed region (its frame hit EOF first and
		// named its own opener), stay silent: every ancestor piling on
		// with its own opener only buries the true site, which is
		// always the innermost report.
		if p.unclosedBlockErrors > entryUnclosedErrors {
			return block
		}
		p.unclosedBlockErrors++
		errMsg := fmt.Sprintf("Expected '$' to close %s at line %d", constructName, startLine)
		if p.LintMode {
			p.recordErrorAtLine(errMsg, startLine)
		} else {
			panic(errMsg)
		}
	}

	return block
}

func (p *Parser) parseExpression() *ASTNode {
	return p.parseTernaryExpression()
}

func (p *Parser) parseTernaryExpression() *ASTNode {
	// Parse the condition
	condition := p.parseOrExpression()

	// Check for ?? operator
	if p.current().Type == TOKEN_TERNARY {
		p.advance() // consume ??

		// Parse the true branch
		trueBranch := p.parseOrExpression()

		// Expect : before false branch
		if p.current().Type != TOKEN_ASSIGN {
			if !p.LintMode {
				panic(fmt.Sprintf("Expected ':' after ternary true branch at line %d", p.current().Line))
			}
			p.recordError("Expected ':' after ternary true branch")
			return condition
		}
		p.advance() // consume :

		// Parse the false branch (do NOT allow nested ternaries)
		falseBranch := p.parseOrExpression()

		// Check for nested/daisy-chained ternary (second ?? in false branch)
		if p.current().Type == TOKEN_TERNARY {
			if !p.LintMode {
				panic(fmt.Sprintf("Daisy chained/nested ternaries are not allowed in ahoy at line %d ; use inline switch e.g (row:int=switch rot:on 0: -1; on 2: 1; _: 0;$)", p.current().Line))
			}
			p.recordError("Daisy chained/nested ternaries are not allowed in ahoy; consider inline switch (row:int=switch rot:on 0: -1; on 2: 1; _: 0;$) ")
			return condition
		}

		return p.newNode(ASTNode{
			Type:     NODE_TERNARY,
			Children: []*ASTNode{condition, trueBranch, falseBranch},
			Line:     condition.Line,
		})
	}

	return condition
}

func (p *Parser) parseExpressionContinuation(leftNode *ASTNode) *ASTNode {
	// Continue parsing from the given left node through the expression hierarchy
	// This is used when we've already consumed an identifier in loop parsing
	left := leftNode

	// Check for relational operators that might follow
	for p.current().Type == TOKEN_LANGLE || p.current().Type == TOKEN_RANGLE ||
		p.current().Type == TOKEN_LESS_EQUAL || p.current().Type == TOKEN_GREATER_EQUAL ||
		p.current().Type == TOKEN_IS {
		op := p.current()
		p.advance()
		right := p.parseBitwiseOrExpression()
		left = p.newNode(ASTNode{
			Type:     NODE_BINARY_OP,
			Value:    op.Value,
			Children: []*ASTNode{left, right},
		})
	}

	// Removed comparison words error clearly, then parse as the symbol so
	// only one diagnostic fires.
	if p.current().Type == TOKEN_IDENTIFIER {
		if sym := removedCmpOp(p.current().Value); sym != "" {
			if !p.LintMode {
				panic(fmt.Sprintf("`%s` was removed; write `%s` instead (line %d)", p.current().Value, sym, p.current().Line))
			}
			p.recordError(fmt.Sprintf("`%s` was removed; write `%s` instead", p.current().Value, sym))
			p.advance()
			right := p.parseBitwiseOrExpression()
			left = p.newNode(ASTNode{
				Type:     NODE_BINARY_OP,
				Value:    sym,
				Children: []*ASTNode{left, right},
			})
		}
	}

	return left
}

func (p *Parser) parseOrExpression() *ASTNode {
	left := p.parseAndExpression()

	for {
		p.skipConditionWhitespace()
		// `||` is not an Ahoy operator (the keyword is `or`, and `|` is
		// bitwise-or). It tokenizes as two pipes because `||` is also the
		// empty function-parameter list. In expression position, recover as
		// `or` with one targeted diagnostic. Only true expression positions
		// qualify: inside a signature a pipe closes the parameter list.
		foreignOr := p.current().Type == TOKEN_PIPE && p.peek(1).Type == TOKEN_PIPE &&
			p.peek(1).Line == p.current().Line &&
			(!p.inSignature || p.exprParenDepth > 0 || p.inFunctionCall > 0 ||
				p.inArrayLiteral || p.inObjectLiteral || p.inDictLiteral)
		if p.current().Type != TOKEN_OR && !foreignOr {
			break
		}
		var op Token
		if foreignOr {
			msg := "Ahoy has no '||'; use 'or' for booleans (or '|' for integers)"
			if !p.LintMode {
				panic(msg)
			}
			p.recordError(msg)
			op = Token{Type: TOKEN_OR, Value: "or", Line: p.current().Line, Column: p.current().Column}
			p.advance()
			p.advance()
		} else {
			op = p.current()
			p.advance()
		}
		p.skipSignatureWhitespace()
		right := p.parseAndExpression()
		left = p.newNode(ASTNode{
			Type:     NODE_BINARY_OP,
			Value:    op.Value,
			Line:     op.Line,
			Column:   op.Column,
			Children: []*ASTNode{left, right},
		})
	}

	return left
}

func (p *Parser) parseAndExpression() *ASTNode {
	left := p.parseEqualityExpression()

	for {
		p.skipConditionWhitespace()
		if p.current().Type != TOKEN_AND {
			break
		}
		op := p.current()
		p.advance()
		p.skipSignatureWhitespace()
		right := p.parseEqualityExpression()
		left = p.newNode(ASTNode{
			Type:     NODE_BINARY_OP,
			Value:    op.Value,
			Children: []*ASTNode{left, right},
		})
	}

	return left
}

// Bitwise operators bind TIGHTER than comparisons, unlike C. So
// `flags & MASK is 0` means `(flags & MASK) is 0`, never
// `flags & (MASK is 0)`. The order is | < ~ < &, matching C's relative order
// among the bitwise operators but moved above equality/relational.
//
// `|` also delimits parameter lists and lambdas. In expression position it is
// an infix operator only when the following token can start an expression; a
// closing pipe (followed by `do`, a comma, `$`, ...) stays a delimiter.
func (p *Parser) parseBitwiseOrExpression() *ASTNode {
	left := p.parseBitwiseXorExpression()
	for (p.current().Type == TOKEN_BOR || p.current().Type == TOKEN_PIPE) &&
		(p.current().Type != TOKEN_PIPE || p.pipeIsBitwiseOr()) &&
		canStartExpression(p.peek(1).Type) {
		op := p.current()
		p.advance()
		right := p.parseBitwiseXorExpression()
		left = p.newNode(ASTNode{Type: NODE_BINARY_OP, Value: op.Value, Children: []*ASTNode{left, right}})
	}
	return left
}

// pipeIsBitwiseOr distinguishes `a | b` from a signature's closing pipe.
// Inside a parameter list or return type a bare `|` is the delimiter; a
// parenthesized default `(a | b)` or a call argument still gets the operator.
func (p *Parser) pipeIsBitwiseOr() bool {
	if p.current().Type != TOKEN_PIPE {
		return false
	}
	if !p.inSignature {
		return true
	}
	return p.exprParenDepth > 0 || p.inFunctionCall > 0 ||
		p.inArrayLiteral || p.inObjectLiteral || p.inDictLiteral
}

func (p *Parser) parseBitwiseXorExpression() *ASTNode {
	left := p.parseBitwiseAndExpression()
	for p.current().Type == TOKEN_BXOR {
		op := p.current()
		p.advance()
		right := p.parseBitwiseAndExpression()
		left = p.newNode(ASTNode{Type: NODE_BINARY_OP, Value: op.Value, Children: []*ASTNode{left, right}})
	}
	return left
}

func (p *Parser) parseBitwiseAndExpression() *ASTNode {
	left := p.parseShiftExpression()
	// Binary `&` is bitwise-and; unary `&` (address-of) is handled one level
	// down in parseUnaryExpression. Position decides, just as in C.
	for p.current().Type == TOKEN_BAND || p.current().Type == TOKEN_AMPERSAND {
		op := p.current()
		p.advance()
		right := p.parseShiftExpression()
		left = p.newNode(ASTNode{Type: NODE_BINARY_OP, Value: op.Value, Children: []*ASTNode{left, right}})
	}
	return left
}

func (p *Parser) parseEqualityExpression() *ASTNode {
	left := p.parseRelationalExpression()

	// Equality is spelled `x is y`; its negation is `x is not y`. The older
	// `x not is y` is rejected: the words are consumed so parsing can
	// continue, but it no longer compiles.
	for {
		p.skipConditionWhitespace()
		if p.current().Type != TOKEN_IS &&
			!(p.current().Type == TOKEN_NOT && p.peek(1).Type == TOKEN_IS) {
			break
		}

		wrongSpelling := p.current().Type == TOKEN_NOT
		if wrongSpelling {
			if !p.LintMode {
				panic(fmt.Sprintf("use 'is not' instead of 'not is' (line %d)", p.current().Line))
			}
			p.recordError("use 'is not' instead of 'not is'")
			p.advance() // 'not'
		}

		op := p.current() // 'is'
		p.advance()

		// Check for "is not" pattern
		isNegated := wrongSpelling
		if p.current().Type == TOKEN_NOT {
			isNegated = true
			p.advance()
		}

		right := p.parseRelationalExpression()

		// Comma sugar for repeated comparisons against the same subject:
		//   x is A, B      ->  x is A or x is B
		//   x is not A, B  ->  x is not A and x is not B  (none of)
		// Inside array/object/dict literals the comma already separates
		// elements, so the sugar is off there and `[x is A, B]` stays two
		// elements.
		p.skipConditionWhitespace()
		if p.current().Type == TOKEN_COMMA &&
			!p.inArrayLiteral && !p.inObjectLiteral && !p.inDictLiteral {
			values := []*ASTNode{right}
			for p.current().Type == TOKEN_COMMA {
				comma := p.current()
				p.advance()
				// A wrapped `is` list puts the next value on the following
				// line; the comma is part of the list, not a statement end.
				p.skipSignatureWhitespace()
				if !canStartExpression(p.current().Type) {
					p.recordErrorAtLine("expected a value after ',' in the match list", comma.Line)
					break
				}
				values = append(values, p.parseRelationalExpression())
			}
			listValue := op.Value
			if isNegated {
				listValue = "is not"
			}
			left = p.newNode(ASTNode{
				Type:     NODE_IS_LIST,
				Value:    listValue,
				Children: append([]*ASTNode{left}, values...),
				Line:     left.Line,
				Column:   left.Column,
			})
			continue
		}

		comparison := p.newNode(ASTNode{
			Type:     NODE_BINARY_OP,
			Value:    op.Value,
			Children: []*ASTNode{left, right},
		})

		// If "is not", wrap in NOT node
		if isNegated {
			left = p.newNode(ASTNode{
				Type:     NODE_UNARY_OP,
				Value:    "not",
				Children: []*ASTNode{comparison},
			})
		} else {
			left = comparison
		}
	}

	return left
}

func (p *Parser) parseRelationalExpression() *ASTNode {
	left := p.parseBitwiseOrExpression()

	for p.current().Type == TOKEN_LANGLE || p.current().Type == TOKEN_RANGLE ||
		p.current().Type == TOKEN_LESS_EQUAL || p.current().Type == TOKEN_GREATER_EQUAL {

		// Check if this is dict access (identifier<"key">) instead of comparison
		if p.current().Type == TOKEN_LANGLE && left.Type == NODE_IDENTIFIER {
			// Lookahead to determine if this is dict access or comparison
			nextToken := p.peek(1)
			peek2 := p.peek(2)

			isDictAccess := false
			if nextToken.Type == TOKEN_STRING && peek2.Type == TOKEN_RANGLE {
				// dict<"key"> pattern
				isDictAccess = true
			} else if nextToken.Type == TOKEN_IDENTIFIER && peek2.Type == TOKEN_RANGLE {
				// dict<varKey> pattern
				isDictAccess = true
			} else if (nextToken.Type == TOKEN_STRING || nextToken.Type == TOKEN_IDENTIFIER) && peek2.Type == TOKEN_ASSIGN {
				// Special type or dict literal: <key: value>
				isDictAccess = true
			}

			if isDictAccess {
				// Parse as dict access, not comparison — deprecated `<>` form.
				p.recordWarningAtLine(fmt.Sprintf("dict access with <> is deprecated, use %s[\"key\"] instead of %s<\"key\">", left.Value, left.Value), left.Line, 1)
				p.advance() // consume <

				// Parse dict access: dict<key>
				key := p.parseCallArgument()
				p.expect(TOKEN_RANGLE)

				left = p.newNode(ASTNode{
					Type:     NODE_DICT_ACCESS,
					Value:    left.Value,
					Children: []*ASTNode{key},
					Line:     left.Line,
				})

				// Continue to check for more operations
				continue
			}
		}

		// A '>' is a comparison only when an expression can follow it. When
		// it cannot, the '>' closes an angle-bracket construct: the '>' of a
		// dict literal (<"k": 1>) or of a dict access (d<"k">). The parse
		// that opened the bracket expects that '>' and consumes it.
		if p.current().Type == TOKEN_RANGLE && !canStartExpression(p.peek(1).Type) {
			break
		}

		op := p.current()
		p.advance()
		p.skipSignatureWhitespace()
		right := p.parseBitwiseOrExpression()
		left = p.newNode(ASTNode{
			Type:     NODE_BINARY_OP,
			Value:    op.Value,
			Children: []*ASTNode{left, right},
		})
	}

	// Removed comparison words error clearly, then parse as the symbol so
	// only one diagnostic fires.
	if p.current().Type == TOKEN_IDENTIFIER {
		if sym := removedCmpOp(p.current().Value); sym != "" {
			if !p.LintMode {
				panic(fmt.Sprintf("`%s` was removed; write `%s` instead (line %d)", p.current().Value, sym, p.current().Line))
			}
			p.recordError(fmt.Sprintf("`%s` was removed; write `%s` instead", p.current().Value, sym))
			p.advance()
			right := p.parseBitwiseOrExpression()
			left = p.newNode(ASTNode{
				Type:     NODE_BINARY_OP,
				Value:    sym,
				Children: []*ASTNode{left, right},
			})
		}
	}

	return left
}

// C precedence: shifts bind tighter than relational operators and looser
// than addition, so `x << 1 + 2` is `x << (1 + 2)`.
func (p *Parser) parseShiftExpression() *ASTNode {
	left := p.parseAdditiveExpression()
	for p.current().Type == TOKEN_SHL || p.current().Type == TOKEN_SHR {
		op := p.current()
		p.advance()
		right := p.parseAdditiveExpression()
		left = p.newNode(ASTNode{Type: NODE_BINARY_OP, Value: op.Value, Children: []*ASTNode{left, right}})
	}
	return left
}

// Symbol equivalent of a removed comparison word (less_than etc. were
// removed; only symbols remain). Empty when name is not one.
func removedCmpOp(name string) string {
	switch name {
	case "less_than", "lesser_than", "lesser":
		return "<"
	case "less_equal", "lesser_equal", "less_than_or_equal", "lesser_than_or_equal":
		return "<="
	case "greater_than", "greater":
		return ">"
	case "greater_equal", "greater_than_or_equal", "greater_or_equal":
		return ">="
	}
	return ""
}

// Symbol equivalent of a removed arithmetic word operator (plus/minus/
// times/div/mod were removed; only symbols remain). Empty when name
// is not one.
func removedWordOp(name string) string {
	switch name {
	case "plus":
		return "+"
	case "minus":
		return "-"
	case "times":
		return "*"
	case "div":
		return "/"
	case "mod":
		return "%"
	}
	return ""
}

func (p *Parser) parseAdditiveExpression() *ASTNode {
	left := p.parseMultiplicativeExpression()

	for p.current().Type == TOKEN_PLUS || p.current().Type == TOKEN_MINUS {
		op := p.current()
		p.advance()
		// A line ending in a binary operator continues on the next line.
		p.skipSignatureWhitespace()
		right := p.parseMultiplicativeExpression()
		left = p.newNode(ASTNode{
			Type:     NODE_BINARY_OP,
			Value:    op.Value,
			Children: []*ASTNode{left, right},
		})
	}

	// Removed word operators error clearly, then parse as the symbol so
	// only one diagnostic fires.
	if p.current().Type == TOKEN_IDENTIFIER {
		if sym := removedWordOp(p.current().Value); sym == "+" || sym == "-" {
			if !p.LintMode {
				panic(fmt.Sprintf("`%s` was removed; write `%s` instead (line %d)", p.current().Value, sym, p.current().Line))
			}
			p.recordError(fmt.Sprintf("`%s` was removed; write `%s` instead", p.current().Value, sym))
			p.advance()
			right := p.parseMultiplicativeExpression()
			left = p.newNode(ASTNode{
				Type:     NODE_BINARY_OP,
				Value:    sym,
				Children: []*ASTNode{left, right},
			})
		}
	}

	return left
}

func (p *Parser) parseMultiplicativeExpression() *ASTNode {
	left := p.parsePowerExpression()

	for p.current().Type == TOKEN_MULTIPLY || p.current().Type == TOKEN_DIVIDE ||
		p.current().Type == TOKEN_MODULO {
		op := p.current()
		p.advance()
		right := p.parsePowerExpression()
		left = p.newNode(ASTNode{
			Type:     NODE_BINARY_OP,
			Value:    op.Value,
			Children: []*ASTNode{left, right},
		})
	}

	// Removed word operators error clearly, then parse as the symbol so
	// only one diagnostic fires.
	if p.current().Type == TOKEN_IDENTIFIER {
		if sym := removedWordOp(p.current().Value); sym == "*" || sym == "/" || sym == "%" {
			if !p.LintMode {
				panic(fmt.Sprintf("`%s` was removed; write `%s` instead (line %d)", p.current().Value, sym, p.current().Line))
			}
			p.recordError(fmt.Sprintf("`%s` was removed; write `%s` instead", p.current().Value, sym))
			p.advance()
			right := p.parsePowerExpression()
			left = p.newNode(ASTNode{
				Type:     NODE_BINARY_OP,
				Value:    sym,
				Children: []*ASTNode{left, right},
			})
		}
	}

	return left
}

func (p *Parser) parsePowerExpression() *ASTNode {
	left := p.parseUnaryExpression()

	// Power operator is right-associative (2 ** 3 ** 2 = 2 ** 9 = 512)
	for p.current().Type == TOKEN_POWER {
		op := p.current()
		p.advance()
		right := p.parsePowerExpression() // Right-associative recursion
		left = p.newNode(ASTNode{
			Type:     NODE_BINARY_OP,
			Value:    "pow", // Normalize to "pow" for code generation
			Children: []*ASTNode{left, right},
		})
		_ = op // Suppress unused warning
	}

	// Removed `pow` word errors clearly, then parses as `**` (right-assoc)
	// so only one diagnostic fires.
	if p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "pow" {
		if !p.LintMode {
			panic(fmt.Sprintf("`pow` was removed; write `**` instead (line %d)", p.current().Line))
		}
		p.recordError("`pow` was removed; write `**` instead")
		p.advance()
		right := p.parsePowerExpression() // Right-associative recursion
		left = p.newNode(ASTNode{
			Type:     NODE_BINARY_OP,
			Value:    "pow",
			Children: []*ASTNode{left, right},
		})
	}

	return left
}

func (p *Parser) parseUnaryExpression() *ASTNode {
	if p.current().Type == TOKEN_NOT || p.current().Type == TOKEN_MINUS ||
		p.current().Type == TOKEN_CARET || p.current().Type == TOKEN_AMPERSAND ||
		p.current().Type == TOKEN_BNOT {
		op := p.current()
		p.advance()
		// `&name` is a function reference, not the result of calling name:
		// a zero-argument function must not be auto-called under &. That
		// produced `&hello()` and the C compiler rejected it as an lvalue.
		savedFuncRef := p.inFunctionReference
		if op.Type == TOKEN_AMPERSAND {
			p.inFunctionReference = true
		}
		expr := p.parseUnaryExpression()
		p.inFunctionReference = savedFuncRef
		return p.newNode(ASTNode{
			Type:     NODE_UNARY_OP,
			Value:    op.Value,
			Children: []*ASTNode{expr},
		})
	}
	// `%name` is unique-name scene access (atoy): a bare `%` stays the
	// modulo operator, which the binary layer owns. `%` glued to an
	// identifier (`%player`, also `%player` after `(`/`,`/`|`/newline) can
	// only appear where a unary expression starts, so there is no
	// ambiguity with `a % b` or `a %- 1`.
	if p.current().Type == TOKEN_MODULO && p.peek(1).Type == TOKEN_IDENTIFIER {
		pct := p.current()
		p.advance()
		name := p.current()
		p.advance()
		return p.newNode(ASTNode{
			Type:   NODE_UNIQUE_ACCESS,
			Value:  name.Value,
			Line:   pct.Line,
			Column: pct.Column,
		})
	}

	return p.parsePrimaryExpression()
}
