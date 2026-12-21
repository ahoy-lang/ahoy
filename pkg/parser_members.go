package ahoy

import (
	"fmt"
	"strings"
)

// Type inference and validation helpers used across the parser.

func (p *Parser) parseMemberAccessChain(object *ASTNode) *ASTNode {
	for p.current().Type == TOKEN_DOT {
		p.advance()

		// Check for static member access: .#field_name
		if p.current().Type == TOKEN_HASH {
			p.advance() // consume #
			member := p.expect(TOKEN_IDENTIFIER)
			p.validateStaticMemberAccess(object, member.Value, member.Line)

			// This is a static member access
			object = p.newNode(ASTNode{
				Type:     NODE_STATIC_MEMBER_ACCESS,
				Value:    member.Value,
				Line:     member.Line,
				Children: []*ASTNode{object},
				IsStatic: true,
			})
			// Index the static value before any next `.` member
			// (Type.#xs[0], Type.#rows[i].x).
			for p.current().Type == TOKEN_LBRACKET {
				p.advance()
				if slice, ok := p.tryParseStringSlice(object, object.Line); ok {
					object = slice
					continue
				}
				index := p.parseExpression()
				p.expect(TOKEN_RBRACKET)
				object = p.newNode(ASTNode{
					Type:     NODE_ARRAY_ACCESS,
					Value:    "",
					Children: []*ASTNode{object, index},
					Line:     object.Line,
				})
			}
			continue
		}

		// Allow 'type' keyword as a member name (special case for .type property)
		var member Token
		if p.current().Type == TOKEN_TYPE {
			// Only Value and Line of this synthetic token are used.
			member = Token{
				Value: "type",
				Line:  p.current().Line,
			}
			p.advance()
		} else if p.current().Type == TOKEN_ANY_TYPE {
			// 'any' is the type keyword, so `x.any` does not read as a member
			// access. It is also the name of the predicate builtin, and
			// `xs.any(predicate)` is how you ask an array a question, so the
			// name has to be usable here. Nothing else can follow a dot and
			// be the any-type: a declaration is `a: any`, not `a.any`.
			member = Token{
				Value: "any",
				Line:  p.current().Line,
			}
			p.advance()
		} else {
			member = p.expect(TOKEN_IDENTIFIER)
		}

		// Check if this is the special .type property first (before method call check)
		if member.Value == "type" {
			// This is a .type property access, not a method call
			object = p.newNode(ASTNode{
				Type:     NODE_TYPE_PROPERTY,
				Value:    "type",
				Line:     member.Line,
				Children: []*ASTNode{object},
			})
			continue // Don't process as method call
		}

		// Check if this is a method call: obj.name(args)
		// Calls use parens now; definitions keep |...|. A bare `.name`
		// with no `(` is member access.
		if p.current().Type == TOKEN_LPAREN {
			p.advance() // consume opening (

			// Increment depth for nested call handling (keeps zero-arg
			// auto-call from firing on bare names inside args)
			p.inFunctionCall++

			// Parse arguments (allow newlines for multiline calls)
			args := p.newNode(ASTNode{Type: NODE_BLOCK})
			for p.current().Type == TOKEN_NEWLINE {
				p.advance()
			}
			if p.current().Type != TOKEN_RPAREN {
				// Check if this is a lambda (param: expression)
				if p.isLambda() {
					lambda := p.parseLambda()
					args.Children = append(args.Children, lambda)
				} else {
					for {
						for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
							p.advance()
						}
						if p.current().Type == TOKEN_RPAREN || p.current().Type == TOKEN_EOF {
							break
						}
						arg := p.parseCallArgument()
						args.Children = append(args.Children, arg)

						for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
							p.advance()
						}
						if p.current().Type == TOKEN_COMMA {
							p.advance()
							continue
						}
						break
					}
				}
			}
			for p.current().Type == TOKEN_NEWLINE {
				p.advance()
			}
			p.expect(TOKEN_RPAREN)

			// Decrement depth
			p.inFunctionCall--

			recvType := p.methodReceiverType(object)
			object = p.newNode(ASTNode{
				Type:     NODE_METHOD_CALL,
				Value:    member.Value,
				Line:     member.Line,
				Children: []*ASTNode{object, args},
				// Record the receiver type now: parse-time scopes are
				// accurate, while check/generate-time maps have been reset.
			})
			object.SetRecvType(recvType)
		} else {
			// Check if this is the special .type property
			if member.Value == "type" {
				object = p.newNode(ASTNode{
					Type:     NODE_TYPE_PROPERTY,
					Value:    "type",
					Line:     member.Line,
					Children: []*ASTNode{object},
				})
			} else {
				// Simple member access - validate in lint mode
				if p.LintMode {
					p.validateMemberAccess(object, member.Value, member.Line)
				}

				object = p.newNode(ASTNode{
					Type:     NODE_MEMBER_ACCESS,
					Value:    member.Value,
					Line:     member.Line,
					Children: []*ASTNode{object},
				})
			}
		}

		// Indexing into whatever the member chain produced so far
		// (a.models[i], a.b[i].c): same node shape as chained array
		// access, so the generator shares that path.
		for p.current().Type == TOKEN_LBRACKET {
			p.advance()
			if slice, ok := p.tryParseStringSlice(object, object.Line); ok {
				object = slice
				continue
			}
			index := p.parseExpression()
			p.expect(TOKEN_RBRACKET)
			object = p.newNode(ASTNode{
				Type:     NODE_ARRAY_ACCESS,
				Value:    "",
				Children: []*ASTNode{object, index},
				Line:     object.Line,
			})
		}
	}

	// Check if this is a nested struct type instantiation (e.g., Card.Assassin{})
	if object.Type == NODE_MEMBER_ACCESS && p.current().Type == TOKEN_LBRACE {
		// Build the full type name from the member access chain
		fullTypeName := p.buildMemberAccessTypeName(object)

		// Check if this looks like a nested type instantiation pattern (Parent.Child{})
		// We accept it if:
		// 1. The full type name is known, OR
		// 2. The parent struct name is known (for multi-file packages), OR
		// 3. It matches the pattern of Identifier.Identifier{ (for multi-file packages where
		//    the parent struct is defined in another file)
		parentName := ""
		isNestedPattern := false
		if len(object.Children) > 0 && object.Children[0].Type == NODE_IDENTIFIER {
			parentName = object.Children[0].Value
			// Check if the pattern is Identifier.Identifier (not a.b.c or expression.field)
			// The child should be an identifier, and object.Value should be the nested type name
			if object.Value != "" {
				isNestedPattern = true
			}
		}
		// Nested namespaces: a.b.Type{...} is still a type instantiation when
		// the whole chain is identifiers and the final segment is a type name.
		if memberChainAllIdents(object) && object.Value != "" {
			if object.Value[0] >= 'A' && object.Value[0] <= 'Z' {
				isNestedPattern = true
			}
		}

		_, fullTypeExists := p.structs[fullTypeName]
		_, parentExists := p.structs[parentName]

		if fullTypeExists || parentExists || isNestedPattern {
			p.advance() // consume {

			// Skip any newlines/indents
			for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT {
				p.advance()
			}

			// Check for empty instantiation
			if p.current().Type == TOKEN_RBRACE {
				p.advance() // consume }
				obj := p.newNode(ASTNode{
					Type:     NODE_OBJECT_LITERAL,
					DataType: "object",
					Value:    fullTypeName, // Set the full type name
					Children: []*ASTNode{},
					Line:     object.Line,
				})
				return obj
			}

			// Check if this is object instantiation with properties
			if p.looksLikeObjectFields() {
				obj := p.parseObjectLiteralRaw()
				if obj.Type == NODE_OBJECT_LITERAL {
					obj.Value = fullTypeName
					if p.current().Type == TOKEN_DOT {
						return p.parseMemberAccessChain(obj)
					}
				}
				return obj
			}

			// Handle other cases - for now just parse as object literal
			obj := p.parseObjectLiteralRaw()
			if obj.Type == NODE_OBJECT_LITERAL {
				obj.Value = fullTypeName
				if p.current().Type == TOKEN_DOT {
					return p.parseMemberAccessChain(obj)
				}
			}
			return obj
		}
	}

	return object
}

// inferMemberAccessType infers the type of a member access chain
func (p *Parser) inferMemberAccessType(node *ASTNode) string {
	if node.Type == NODE_IDENTIFIER {
		if vtype, ok := p.variableTypes[node.Value]; ok {
			return vtype
		}
		return ""
	}

	if node.Type == NODE_MEMBER_ACCESS && len(node.Children) > 0 {
		// Get the type of the object being accessed
		objType := p.inferMemberAccessType(node.Children[0])
		if objType == "" {
			return ""
		}

		// Normalize struct type
		objType = strings.TrimPrefix(objType, "struct:")

		// Look up the field type in the struct
		if structDef, ok := p.structs[objType]; ok {
			memberName := node.Value
			for _, field := range structDef.Fields {
				if field.Name == memberName {
					return field.Type
				}
			}
		}

		// Check for built-in types with fields (Vector2/Color, exact C casing;
		// lowercase spellings still match so older code degrades gracefully)
		if objType == "vector2" || objType == "Vector2" {
			if node.Value == "x" || node.Value == "y" {
				return "float"
			}
		} else if objType == "color" || objType == "Color" {
			if node.Value == "r" || node.Value == "g" || node.Value == "b" || node.Value == "a" {
				return "int"
			}
		}
	}

	return ""
}

// staticAccessTypeName resolves the type-name side of `Type.#field` access.
// Only an identifier or a dotted nested-type path can name a struct; any
// other expression is an instance value and does not own static fields.
func (p *Parser) staticAccessTypeName(object *ASTNode) string {
	if object == nil {
		return ""
	}
	switch object.Type {
	case NODE_IDENTIFIER:
		return object.Value
	case NODE_MEMBER_ACCESS:
		return p.buildMemberAccessTypeName(object)
	}
	return ""
}

// validateStaticMemberAccess checks the target and field of a `#` access at
// parse time. The parser is the only place that still knows whether a name is
// a type or a variable, so an instance written with `#` gets a diagnostic
// here instead of falling through to codegen as a wrong C symbol.
func (p *Parser) validateStaticMemberAccess(object *ASTNode, fieldName string, line int) {
	if !p.LintMode || object == nil {
		return
	}

	typeName := p.staticAccessTypeName(object)
	if structDef, ok := p.structs[typeName]; ok {
		if strings.Contains(typeName, ".") {
			p.recordErrorAtLine(fmt.Sprintf("Static fields on nested struct types are not supported yet ('%s.#%s')", typeName, fieldName), line)
			return
		}
		field := p.getStructField(typeName, fieldName)
		if field == nil {
			p.recordErrorAtLine(fmt.Sprintf("Static field '%s' does not exist on struct '%s'", fieldName, structDef.Name), line)
			return
		}
		if !field.IsStatic {
			p.recordErrorAtLine(fmt.Sprintf("Field '%s' on struct '%s' is not static; write obj.%s instead", fieldName, structDef.Name, fieldName), line)
		}
		return
	}

	// A known variable (or a chain rooted at one) is an instance, not a type.
	root := object
	for root.Type == NODE_MEMBER_ACCESS && len(root.Children) > 0 {
		root = root.Children[0]
	}
	if root.Type == NODE_IDENTIFIER {
		if varType := p.inferType(root); varType != "" && varType != "unknown" {
			owner := strings.TrimPrefix(varType, "struct:")
			if owner == "" || owner == "object" {
				owner = "the struct type"
			}
			p.recordErrorAtLine(fmt.Sprintf("Cannot use '#' syntax on instance variable '%s' - use %s.#%s instead", root.Value, owner, fieldName), line)
			return
		}
	}

	// Unknown names may be structs declared after this expression; leave
	// them to whole-program validation rather than guessing.
	if typeName == "" {
		p.recordErrorAtLine("Static field access needs a struct type, e.g. Type.#field", line)
	}
}

// buildMemberAccessTypeName builds a full type name from a member access chain
// e.g., for Card.Assassin it returns "Card.Assassin"
// memberChainAllIdents reports whether a member chain is only identifiers
// (outer.inner.Hero) rather than an expression (obj.field.sub).
func memberChainAllIdents(node *ASTNode) bool {
	if node == nil {
		return false
	}
	if node.Type == NODE_IDENTIFIER {
		return true
	}
	if node.Type == NODE_MEMBER_ACCESS && len(node.Children) > 0 {
		return memberChainAllIdents(node.Children[0])
	}
	return false
}

func (p *Parser) buildMemberAccessTypeName(node *ASTNode) string {
	if node.Type == NODE_IDENTIFIER {
		return node.Value
	}

	if node.Type == NODE_MEMBER_ACCESS && len(node.Children) > 0 {
		parentName := p.buildMemberAccessTypeName(node.Children[0])
		return parentName + "." + node.Value
	}

	return ""
}

// Validate member access for struct types and object literals
func (p *Parser) validateMemberAccess(object *ASTNode, memberName string, line int) {
	// Get the type of the object
	objectType := ""
	varName := ""

	if object.Type == NODE_IDENTIFIER {
		varName = object.Value
		if vtype, ok := p.variableTypes[varName]; ok {
			objectType = vtype
		}

		// Check if it's an enum
		if enumDef, isEnum := p.enums[varName]; isEnum {
			// Validate enum member
			found := false
			for _, member := range enumDef.Members {
				if member.Value == memberName {
					found = true
					break
				}
			}
			if !found {
				errMsg := fmt.Sprintf("Field '%s' does not exist on enum '%s' (line %d)",
					memberName, varName, line)
				p.recordError(errMsg)
			}
			return
		}
	} else if object.Type == NODE_MEMBER_ACCESS {
		// For chained access like obj.field1.field2, resolve the intermediate type
		objectType = p.inferMemberAccessType(object)
	} else if object.Type == NODE_OBJECT_LITERAL {
		objectType = "object_literal"
		// For object literals, check if this is a known variable
		// We'll handle this when the literal is assigned to a variable
	}

	if objectType == "" {
		return // Can't validate without type info
	}

	// Normalize struct type
	objectType = strings.TrimPrefix(objectType, "struct:")

	// Check for built-in types with fields (Vector2/Color, exact C casing;
	// lowercase spellings still match so older code degrades gracefully)
	if objectType == "vector2" || objectType == "Vector2" {
		if memberName != "x" && memberName != "y" {
			errMsg := fmt.Sprintf("Property not found: '%s' does not exist on type 'vector2' (line %d)",
				memberName, line)
			p.recordError(errMsg)
		}
		return
	} else if objectType == "color" || objectType == "Color" {
		if memberName != "r" && memberName != "g" && memberName != "b" && memberName != "a" {
			errMsg := fmt.Sprintf("Property not found: '%s' does not exist on type 'color' (line %d)",
				memberName, line)
			p.recordError(errMsg)
		}
		return
	}

	// Check if it's a struct type
	if structDef, ok := p.structs[objectType]; ok {
		if !p.structHasField(objectType, memberName) {
			errMsg := fmt.Sprintf("Property not found: '%s' does not exist on type '%s' (line %d)",
				memberName, structDef.Name, line)
			p.recordError(errMsg)
		}
	} else if objectType == "object_literal" || strings.HasPrefix(objectType, "object") {
		// For object literals, check if the property was defined in the literal
		if props, ok := p.objectLiterals[varName]; ok {
			if !props[memberName] {
				errMsg := fmt.Sprintf("Property not found: '%s' does not exist on object literal (line %d)",
					memberName, line)
				p.recordError(errMsg)
			}
		}
	}
}

// Parse array literal with brackets [...]
func (p *Parser) parseArrayLiteralBracket() *ASTNode {
	p.expect(TOKEN_LBRACKET)

	array := p.newNode(ASTNode{
		Type:     NODE_ARRAY_LITERAL,
		DataType: "array",
	})

	p.inArrayLiteral = true

	// Skip leading newlines/indents for multiline arrays
	for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT {
		p.advance()
	}

	for p.current().Type != TOKEN_RBRACKET {
		// Skip newlines/indents before element
		for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
			p.advance()
		}

		// Check if we've reached the closing bracket after whitespace
		if p.current().Type == TOKEN_RBRACKET {
			break
		}

		element := p.parseExpression()
		array.Children = append(array.Children, element)

		// Skip trailing whitespace after element
		for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
			p.advance()
		}

		if p.current().Type == TOKEN_COMMA {
			p.advance()
			// Skip whitespace after comma
			for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
				p.advance()
			}
		} else if p.current().Type == TOKEN_SEMICOLON {
			// Also allow semicolon as delimiter in arrays
			p.advance()
			// Skip whitespace after semicolon
			for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
				p.advance()
			}
		} else if p.current().Type != TOKEN_RBRACKET {
			break
		}
	}

	p.inArrayLiteral = false
	p.expect(TOKEN_RBRACKET)

	// Infer element type from array contents if all elements have the same type
	if len(array.Children) > 0 {
		firstType := p.inferType(array.Children[0])
		allSameType := true

		for i := 1; i < len(array.Children); i++ {
			elemType := p.inferType(array.Children[i])
			if elemType != firstType {
				allSameType = false
				break
			}
		}

		if allSameType && firstType != "" && firstType != "unknown" {
			array.DataType = "array[" + firstType + "]"
		}
	}

	// Check for member access after array literal
	if p.current().Type == TOKEN_DOT {
		return p.parseMemberAccessChain(array)
	}

	return array
}

// Check if the current position is a lambda expression (param: expr)
func (p *Parser) isLambda() bool {
	// Look ahead for pattern: IDENTIFIER ASSIGN expression or (params): expression
	saved := p.pos

	// Check for parenthesized lambda: (param1, param2) do expression,
	// including typed parameters such as (x:int) do expression.
	if p.current().Type == TOKEN_LPAREN {
		p.pos = saved
		return p.looksLikeLambda()
	}

	// Check for single-param lambda: param do expression (or legacy param: expression)
	if p.pos+1 < len(p.tokens) {
		p.advance()
		isLambdaSyntax := p.current().Type == TOKEN_ASSIGN || p.current().Type == TOKEN_DO
		p.pos = saved
		return isLambdaSyntax
	}

	p.pos = saved
	return false
}

// looksLikeLambda reports whether the current '(' opens a lambda parameter
// list followed by `do` (canonical) or ':' (deprecated) - (x) do ...,
// (a, b) do ..., (x:int) do ...
func (p *Parser) looksLikeLambda() bool {
	if p.current().Type != TOKEN_LPAREN {
		return false
	}
	saved := p.pos
	defer func() { p.pos = saved }()

	p.advance() // (
	// Zero-argument lambda: () do expression
	if p.current().Type == TOKEN_RPAREN {
		p.advance()
		return p.current().Type == TOKEN_ASSIGN || p.current().Type == TOKEN_DO
	}
	for {
		if p.current().Type != TOKEN_IDENTIFIER {
			return false
		}
		p.advance()

		// Optional parameter type
		if p.current().Type == TOKEN_ASSIGN {
			p.advance() // :
			if !p.isTypeToken(p.current().Type) {
				return false
			}
			// Skip a possibly complex type, including fn|...| -> ret
			// (and legacy fn|...| -> ret). Pipes inside fn|...| must not
			// end the skip, and commas inside them must not split params.
			depth := 0
			inFnPipe := false
			for p.current().Type != TOKEN_EOF {
				t := p.current().Type
				if t == TOKEN_FN {
					p.advance()
					if p.current().Type == TOKEN_PIPE {
						inFnPipe = true
						p.advance()
						continue
					} else if p.current().Type == TOKEN_LPAREN {
						depth++
						p.advance()
						continue
					}
					continue
				}
				if inFnPipe {
					if t == TOKEN_PIPE {
						inFnPipe = false
					}
					p.advance()
					continue
				}
				if t == TOKEN_RPAREN && depth == 0 {
					break
				}
				if t == TOKEN_COMMA && depth == 0 {
					break
				}
				if t == TOKEN_LPAREN {
					depth++
				} else if t == TOKEN_RPAREN {
					depth--
				}
				p.advance()
			}
		}

		if p.current().Type == TOKEN_COMMA {
			p.advance()
			continue
		}
		break
	}

	if p.current().Type != TOKEN_RPAREN {
		return false
	}
	p.advance()
	return p.current().Type == TOKEN_ASSIGN || p.current().Type == TOKEN_DO
}

// Parse lambda expression: (param1, param2) do expression (or the deprecated
// `(param1, param2): expression`), and the single-parameter forms.
func (p *Parser) parseLambda() *ASTNode {
	startLine := p.current().Line
	params := []*ASTNode{}

	// Check for multi-parameter lambda with parentheses
	if p.current().Type == TOKEN_LPAREN {
		p.advance() // consume (

		// Parse parameters, each with an optional ": type" annotation
		for p.current().Type != TOKEN_RPAREN && p.current().Type != TOKEN_EOF {
			param := p.expect(TOKEN_IDENTIFIER)
			paramType := ""
			if p.current().Type == TOKEN_ASSIGN {
				p.advance() // :
				if p.isTypeToken(p.current().Type) {
					paramType = p.parseComplexReturnType()
				}
			}
			params = append(params, p.newNode(ASTNode{
				Type:     NODE_IDENTIFIER,
				Value:    param.Value,
				DataType: paramType,
				Line:     param.Line,
			}))

			if p.current().Type == TOKEN_COMMA {
				p.advance()
			} else if p.current().Type != TOKEN_RPAREN {
				break
			}
		}

		p.expect(TOKEN_RPAREN)
	} else {
		// Single parameter (no parentheses)
		param := p.expect(TOKEN_IDENTIFIER)
		params = append(params, p.newNode(ASTNode{
			Type:  NODE_IDENTIFIER,
			Value: param.Value,
			Line:  param.Line,
		}))
	}

	// `do` introduces the body; the old trailing `:` is deprecated.
	p.consumeSignatureBodyMarker("lambda parameters")

	// Parse expression until we hit PIPE
	expr := p.parseLambdaBody()

	// Create lambda node with parameters as children followed by body
	lambda := p.newNode(ASTNode{
		Type:  NODE_LAMBDA,
		Value: fmt.Sprintf("%d", len(params)), // Store param count in Value
		Line:  startLine,
	})

	// Add parameters and body as children
	lambda.Children = append(lambda.Children, params...)
	lambda.Children = append(lambda.Children, expr)

	return lambda
}

// Parse lambda body - stops at PIPE
func (p *Parser) parseLambdaBody() *ASTNode {
	// Increment depth to allow nested function calls
	p.inFunctionCall++

	expr := p.parseOrExpression()

	p.inFunctionCall--
	return expr
}

// lookupVariableType looks up the type of a variable in the current scope
func (p *Parser) lookupVariableType(varName string) string {
	// Check function scope first if we're in a function
	if p.inFunctionBody && p.functionScope != nil {
		if varType, ok := p.functionScope[varName]; ok {
			return varType
		}
	}
	// Check global scope
	if varType, ok := p.variableTypes[varName]; ok {
		return varType
	}
	return ""
}

// nameIsKnownVariable reports whether a name currently resolves to a variable
// rather than to a function or a type. It is what disambiguates a zero-argument
// call from a variable reference inside an argument list, where both have the
// same token shape.
func (p *Parser) nameIsKnownVariable(name string) bool {
	for i := len(p.knownVarScopes) - 1; i >= 0; i-- {
		if p.knownVarScopes[i][name] {
			return true
		}
	}
	for i := len(p.loopVarScopes) - 1; i >= 0; i-- {
		if _, ok := p.loopVarScopes[i][name]; ok {
			return true
		}
	}
	if p.functionScope != nil {
		if _, ok := p.functionScope[name]; ok {
			return true
		}
	}
	for i := len(p.functionScopeStack) - 1; i >= 0; i-- {
		if _, ok := p.functionScopeStack[i][name]; ok {
			return true
		}
	}
	if _, ok := p.variableTypes[name]; ok {
		return true
	}
	return false
}

// recordKnownVar notes that a name is a declared variable. Unlike declaredVars
// and functionScope, which are only maintained while linting, this is recorded
// in every mode: code generation also needs to tell a variable reference from a
// zero-argument call while it builds the AST.
func (p *Parser) recordKnownVar(name string) {
	if name == "" || name == "_" {
		return
	}
	if len(p.knownVarScopes) == 0 {
		p.knownVarScopes = append(p.knownVarScopes, make(map[string]bool))
	}
	p.knownVarScopes[len(p.knownVarScopes)-1][name] = true
}

// pushKnownVarFrame opens a function-local name frame and returns its pop
// function (use as `defer p.pushKnownVarFrame()()`). Lookups walk the frames
// from the top, so the body sees globals and enclosing names while names
// recorded inside it vanish on pop. A frame is empty, so entering a function
// no longer copies every enclosing name.
func (p *Parser) pushKnownVarFrame() func() {
	p.knownVarScopes = append(p.knownVarScopes, make(map[string]bool))
	return func() {
		p.knownVarScopes = p.knownVarScopes[:len(p.knownVarScopes)-1]
	}
}

// recordKnownParams records a function's parameter names as variables so
// a bare use reads the parameter instead of a same-named zero-arg C
// function (same rule as locals).
func (p *Parser) recordKnownParams(params *ASTNode) {
	if params == nil {
		return
	}
	for _, paramNode := range params.Children {
		if paramNode != nil && paramNode.Value != "" {
			p.recordKnownVar(paramNode.Value)
		}
	}
}

// resolveTypeAlias expands user aliases (`alias byte2: u8`) wherever they
// appear in a type spelling: bare, behind `struct:`, in pointer, array[...],
// dict[..] positions. Unknown and builtin names pass through unchanged.
// Bounded so a cyclic alias table cannot loop.
func (p *Parser) resolveTypeAlias(typeName string) string {
	t := typeName
	for iter := 0; iter < 32; iter++ {
		trimmed := strings.TrimSpace(t)
		if base, isAlias := p.typeAliases[trimmed]; isAlias {
			t = base
			continue
		}
		if rest, ok := strings.CutPrefix(trimmed, "struct:"); ok {
			if inner := p.resolveTypeAlias(rest); inner != rest {
				return "struct:" + inner
			}
			return t
		}
		if strings.HasSuffix(trimmed, "*") {
			elem := strings.TrimSpace(strings.TrimSuffix(trimmed, "*"))
			if inner := p.resolveTypeAlias(elem); inner != elem {
				return inner + " *"
			}
			return t
		}
		if base, args := splitCollectionType(trimmed); (base == "array" || base == "dict" || base == "view") && args != "" {
			parts := splitTypeArgs(args)
			changed := false
			for i, part := range parts {
				part = strings.TrimSpace(part)
				if resolved := p.resolveTypeAlias(part); resolved != part {
					parts[i] = resolved
					changed = true
				}
			}
			if changed {
				return base + "[" + strings.Join(parts, ",") + "]"
			}
			return t
		}
		return t
	}
	return t
}

// validateTupleAssignment validates that tuple assignment types match
func (p *Parser) validateTupleAssignment(leftSide, rightSide *ASTNode, line int) {
	if leftSide == nil || rightSide == nil {
		return
	}

	// Check if this is a simple tuple swap (a, b : b, a)
	// where right side contains only identifiers
	if len(leftSide.Children) == len(rightSide.Children) {
		isSimpleSwap := true
		for _, rightExpr := range rightSide.Children {
			if rightExpr.Type != NODE_IDENTIFIER {
				isSimpleSwap = false
				break
			}
		}

		if isSimpleSwap {
			// Validate that types match for swap
			for i, leftVar := range leftSide.Children {
				if i >= len(rightSide.Children) {
					break
				}
				rightVar := rightSide.Children[i]

				// Get or infer types
				leftType := leftVar.DataType
				if leftType == "" {
					leftType = p.lookupVariableType(leftVar.Value)
				}

				rightType := rightVar.DataType
				if rightType == "" {
					rightType = p.lookupVariableType(rightVar.Value)
				}

				// Both must have known types for validation
				if leftType != "" && rightType != "" {
					if !p.checkTypeCompatibility(leftType, rightType) {
						errMsg := fmt.Sprintf("Tuple swap type mismatch at position %d: '%s' is type %s but '%s' is type %s",
							i+1, leftVar.Value, leftType, rightVar.Value, rightType)
						p.recordError(errMsg)
					}
				}

				// Register/update variable type with inferred type from right side
				varType := leftType
				if varType == "" {
					varType = rightType
				}
				if varType != "" {
					// Clone-on-write: targetScope may be the aliased branch map.
					p.ensureOwnScope()
					targetScope := p.variableTypes
					if p.inFunctionBody && p.functionScope != nil {
						targetScope = p.functionScope
					}
					targetScope[leftVar.Value] = varType
				}
			}
			return
		}
	}

	// Check if right side is a single switch statement returning tuples
	if len(rightSide.Children) == 1 && rightSide.Children[0].Type == NODE_SWITCH_STATEMENT {
		switchNode := rightSide.Children[0]
		expectedCount := len(leftSide.Children)

		// Validate all cases return the expected number of values
		for i := 1; i < len(switchNode.Children); i++ {
			caseNode := switchNode.Children[i]
			if caseNode.Type == NODE_SWITCH_CASE && len(caseNode.Children) > 1 {
				caseLine := caseNode.Line
				if caseLine == 0 {
					caseLine = line
				}

				caseBody := caseNode.Children[1]

				// Determine actual count: BLOCK means tuple, anything else is single value
				actualCount := 1
				if caseBody.Type == NODE_BLOCK {
					actualCount = len(caseBody.Children)
				}

				if actualCount != expectedCount {
					errMsg := fmt.Sprintf("Expected %d return values but got %d",
						expectedCount, actualCount)
					p.recordErrorAtLine(errMsg, caseLine)
					continue // Skip type validation if count mismatch
				}

				// Validate types if explicit types are provided
				if caseBody.Type == NODE_BLOCK {
					for j, expr := range caseBody.Children {
						if j < len(leftSide.Children) && leftSide.Children[j].DataType != "" {
							expectedType := leftSide.Children[j].DataType
							actualType := p.inferType(expr)
							if !p.checkTypeCompatibility(expectedType, actualType) {
								errMsg := fmt.Sprintf("Tuple position %d expects type %s but got %s",
									j+1, expectedType, actualType)
								p.recordErrorAtLine(errMsg, caseLine)
							}
						}
					}
				} else if expectedCount > 1 {
					// Single expression but multiple expected - handle type check for position 1
					if leftSide.Children[0].DataType != "" {
						expectedType := leftSide.Children[0].DataType
						actualType := p.inferType(caseBody)
						if !p.checkTypeCompatibility(expectedType, actualType) {
							errMsg := fmt.Sprintf("Tuple position 1 expects type %s but got %s (missing %d values)",
								expectedType, actualType, expectedCount-1)
							p.recordErrorAtLine(errMsg, caseLine)
						}
					}
				}
			}
		}

		// Register variables with their declared types
		for _, leftVar := range leftSide.Children {
			if leftVar.DataType != "" {
				p.ensureOwnScope()
				targetScope := p.variableTypes
				if p.inFunctionBody && p.functionScope != nil {
					targetScope = p.functionScope
				}
				targetScope[leftVar.Value] = leftVar.DataType
			}
		}
		return
	}

	// Check if right side is a single function call
	if len(rightSide.Children) == 1 && rightSide.Children[0].Type == NODE_CALL {
		callNode := rightSide.Children[0]
		funcName := callNode.Value

		// Look up function signature
		funcSig := p.functions[funcName]
		if funcSig == nil {
			// Function not found, try to register variables anyway
			for _, leftVar := range leftSide.Children {
				p.ensureOwnScope()
				targetScope := p.variableTypes
				if p.inFunctionBody && p.functionScope != nil {
					targetScope = p.functionScope
				}
				if leftVar.DataType != "" {
					targetScope[leftVar.Value] = leftVar.DataType
				}
			}
			return
		}

		// Get argument types from the call
		argTypes := []string{}
		for _, arg := range callNode.Children {
			argTypes = append(argTypes, p.inferType(arg))
		}

		// Determine actual return types
		returnTypes := []string{}

		if funcSig.IsInfer {
			// Infer return types from function with inferred return
			returnTypes = p.inferReturnTypesFromFunction(funcSig, argTypes)
		} else if len(funcSig.ReturnTypes) > 0 {
			// Use declared return types, but substitute generic parameters
			returnTypes = p.substituteGenericTypes(funcSig, argTypes)
		}

		// Validate count matches
		expectedCount := len(leftSide.Children)
		actualCount := len(returnTypes)

		// If function signature is found but returnTypes is empty, determine actual count
		if actualCount == 0 && funcSig != nil && !funcSig.IsInfer {
			// Check the function's DataType to see if it's void or single return
			// If the function node exists, check its DataType
			if funcSig.FunctionNode != nil {
				funcReturnType := funcSig.FunctionNode.DataType
				if funcReturnType == "void" || funcReturnType == "" {
					// Void function - returns 0 values
					actualCount = 0
				} else {
					// Single return function
					actualCount = 1
				}
			} else {
				// Fallback: assume single return if not void
				actualCount = 1
			}
		}

		if expectedCount != actualCount {
			var errMsg string
			if actualCount == 0 {
				errMsg = fmt.Sprintf("returning more return values than expected; expected void got %d return value(s)", expectedCount)
			} else {
				errMsg = fmt.Sprintf("expected %d return value(s) got %d value(s)", actualCount, expectedCount)
			}
			p.recordError(errMsg)
			return
		}

		// Validate and register each variable
		for i, leftVar := range leftSide.Children {
			if i >= len(returnTypes) {
				break
			}

			// Skip _ placeholder
			if leftVar.Value == "_" {
				continue
			}

			expectedType := leftVar.DataType
			actualType := returnTypes[i]

			// If left side has type annotation (from existing variable or explicit type), validate it matches
			if expectedType != "" && actualType != "" {
				if !p.checkTypeCompatibility(expectedType, actualType) {
					errMsg := fmt.Sprintf("Tuple assignment type mismatch at position %d: variable '%s' declared as %s cannot be reassigned as %s",
						i+1, leftVar.Value, expectedType, actualType)
					p.recordError(errMsg)
				}
			}

			// Register variable with its type
			varType := expectedType
			if varType == "" {
				varType = actualType
			}

			// Store in appropriate scope
			p.ensureOwnScope()
			targetScope := p.variableTypes
			if p.inFunctionBody && p.functionScope != nil {
				targetScope = p.functionScope
			}
			targetScope[leftVar.Value] = varType
		}
	}
}

// substituteGenericTypes substitutes generic/any parameter types with actual argument types
func (p *Parser) substituteGenericTypes(funcSig *FunctionSignature, argTypes []string) []string {
	// Create a map of parameter name to actual type
	genericSubstitutions := make(map[string]string)

	for i, param := range funcSig.Parameters {
		if i < len(argTypes) {
			if param.Type == "generic" || param.Type == "any" || param.Type == "" {
				genericSubstitutions[param.Name] = argTypes[i]
			}
		}
	}

	// Substitute in return types
	result := make([]string, len(funcSig.ReturnTypes))
	for i, retType := range funcSig.ReturnTypes {
		// Check if this return type is a parameter name (generic/any)
		if actualType, ok := genericSubstitutions[retType]; ok {
			result[i] = actualType
		} else {
			result[i] = retType
		}
	}

	return result
}

// inferReturnTypesFromFunction infers return types from a function with "infer" return type
func (p *Parser) inferReturnTypesFromFunction(funcSig *FunctionSignature, argTypes []string) []string {
	if funcSig.FunctionNode == nil || len(funcSig.FunctionNode.Children) < 2 {
		return []string{}
	}

	// Create substitutions for generic/any parameters
	genericSubstitutions := make(map[string]string)
	for i, param := range funcSig.Parameters {
		if i < len(argTypes) {
			if param.Type == "generic" || param.Type == "any" || param.Type == "" {
				genericSubstitutions[param.Name] = argTypes[i]
			} else {
				genericSubstitutions[param.Name] = param.Type
			}
		}
	}

	// Find return statements in function body
	body := funcSig.FunctionNode.Children[1]
	returnTypes := p.findReturnTypes(body, genericSubstitutions)

	return returnTypes
}

// findReturnTypes finds return statement types in a function body
func (p *Parser) findReturnTypes(node *ASTNode, substitutions map[string]string) []string {
	if node == nil {
		return []string{}
	}

	if node.Type == NODE_RETURN_STATEMENT {
		// Found a return statement - infer types of returned expressions
		types := []string{}
		for _, child := range node.Children {
			typ := p.inferTypeWithSubstitutions(child, substitutions)
			types = append(types, typ)
		}
		return types
	}

	// Recursively search children
	for _, child := range node.Children {
		types := p.findReturnTypes(child, substitutions)
		if len(types) > 0 {
			return types
		}
	}

	return []string{}
}

// inferTypeWithSubstitutions infers type with generic parameter substitutions
func (p *Parser) inferTypeWithSubstitutions(node *ASTNode, substitutions map[string]string) string {
	if node == nil {
		return "unknown"
	}

	// If this is an identifier, check if it's a parameter with a substitution
	if node.Type == NODE_IDENTIFIER {
		if actualType, ok := substitutions[node.Value]; ok {
			return actualType
		}
	}

	// Otherwise use normal type inference
	return p.inferType(node)
}

// splitReturnTypes splits a comma-separated list of return types, handling nested commas in dict<k,v>
func splitReturnTypes(typeStr string) []string {
	if typeStr == "" {
		return []string{}
	}

	var types []string
	var current strings.Builder
	depth := 0 // Track nesting level in <> or []

	for i := 0; i < len(typeStr); i++ {
		ch := typeStr[i]
		switch ch {
		case '<', '[':
			depth++
			current.WriteByte(ch)
		case '>', ']':
			depth--
			current.WriteByte(ch)
		case ',':
			if depth == 0 {
				// Top-level comma, split here
				types = append(types, strings.TrimSpace(current.String()))
				current.Reset()
			} else {
				// Nested comma, keep it
				current.WriteByte(ch)
			}
		default:
			current.WriteByte(ch)
		}
	}

	// Add the last type
	if current.Len() > 0 {
		types = append(types, strings.TrimSpace(current.String()))
	}

	return types
}

// isTypeToken checks if the given token type represents a type
func (p *Parser) isTypeToken(tokenType TokenType) bool {
	return tokenType == TOKEN_INT_TYPE || tokenType == TOKEN_FLOAT_TYPE ||
		tokenType == TOKEN_STRING_TYPE || tokenType == TOKEN_BOOL_TYPE ||
		tokenType == TOKEN_CHAR_TYPE || tokenType == TOKEN_DICT_TYPE ||
		tokenType == TOKEN_ARRAY_TYPE ||
		tokenType == TOKEN_ANY_TYPE || tokenType == TOKEN_IDENTIFIER ||
		tokenType == TOKEN_FN
}

// parseFunctionTypeString parses `fn|int, string| -> int` and returns the
// canonical type string `fn|int,string|->int`. The current token is 'fn'.
// Legacy `fn|int|->int` is still accepted for back-compat and normalises to
// the pipe form.
func (p *Parser) parseFunctionTypeString() string {
	p.expect(TOKEN_FN)
	// Legacy paren form: fn|int,string|->ret
	if p.current().Type == TOKEN_LPAREN {
		p.advance() // consume (
		params := []string{}
		for p.current().Type != TOKEN_RPAREN && p.current().Type != TOKEN_EOF {
			if !p.isTypeToken(p.current().Type) {
				break
			}
			params = append(params, p.parseComplexReturnType())
			if p.current().Type == TOKEN_COMMA {
				p.advance()
				continue
			}
			break
		}
		p.expect(TOKEN_RPAREN)
		ret := "void"
		if p.current().Type == TOKEN_MINUS &&
			(p.peek(1).Type == TOKEN_GREATER || p.peek(1).Type == TOKEN_RANGLE) {
			p.advance() // -
			p.advance() // >
			if p.current().Type == TOKEN_VOID {
				p.advance()
			} else if p.isTypeToken(p.current().Type) {
				ret = p.parseComplexReturnType()
			}
		}
		return FormatFunctionType(params, ret)
	}
	p.expect(TOKEN_PIPE)

	params := []string{}
	for p.current().Type != TOKEN_PIPE && p.current().Type != TOKEN_EOF {
		if !p.isTypeToken(p.current().Type) {
			break
		}
		params = append(params, p.parseComplexReturnType())
		if p.current().Type == TOKEN_COMMA {
			p.advance()
			continue
		}
		break
	}
	p.expect(TOKEN_PIPE)

	ret := "void"
	// '>' is TOKEN_RANGLE: the tokenizer uses the bracket token for both
	// comparison and dict access.
	if p.current().Type == TOKEN_MINUS &&
		(p.peek(1).Type == TOKEN_GREATER || p.peek(1).Type == TOKEN_RANGLE) {
		p.advance() // -
		p.advance() // >
		if p.current().Type == TOKEN_VOID {
			p.advance()
		} else if p.isTypeToken(p.current().Type) {
			ret = p.parseComplexReturnType()
		}
	}

	return FormatFunctionType(params, ret)
}

// parseComplexReturnType parses a return type that may include complex types like array[int] or dict<string,int>
// parseDottedTypeName reads an identifier with optional `.member` segments
// (a namespace-qualified type such as `combat.Hero`) and advances past it.
func (p *Parser) parseDottedTypeName() string {
	if p.current().Type != TOKEN_IDENTIFIER {
		name := p.current().Value
		p.advance()
		return name
	}
	name := p.current().Value
	p.advance()
	for p.current().Type == TOKEN_DOT && p.peek(1).Type == TOKEN_IDENTIFIER {
		p.advance() // .
		name = name + "." + p.current().Value
		p.advance()
	}
	return name
}

func (p *Parser) parseComplexReturnType() string {
	// Function types: fn|int,string|->void
	if p.current().Type == TOKEN_FN {
		return p.parseFunctionTypeString()
	}

	typeTok := p.current()
	baseType := p.parseDottedTypeName()

	// `any` used to mean "generic value". That is now spelled by an omitted
	// parameter type or `[T]`. Keep the word as a deprecated alias for the
	// raw pointer-sized slot so low-level code keeps compiling.
	if baseType == "any" {
		p.recordWarningAtLine("'any' is deprecated and now means a raw intptr_t slot; omit the parameter type (or use [T]) for a generic", typeTok.Line, typeTok.Column)
		return "intptr_t"
	}

	// Check for view[type] syntax - a non-owning window into an array.
	// `view` stays a contextual type name (it is also a common variable
	// name), so only `view[` in type position is consumed here.
	if baseType == "view" && p.current().Type == TOKEN_LBRACKET {
		p.advance() // consume [
		elementType := p.parsePointerSuffix(p.parseDottedTypeName())
		p.expect(TOKEN_RBRACKET)
		return p.parsePointerSuffix(fmt.Sprintf("view[%s]", elementType))
	}

	// Check for array[type] syntax - supports nested arrays and function
	// element types: array[array[int]], array[fn|int|->int], array[Box[T]].
	if baseType == "array" && p.current().Type == TOKEN_LBRACKET {
		p.advance() // consume [
		elementType := p.parseComplexReturnType()
		p.expect(TOKEN_RBRACKET)
		return p.parsePointerSuffix(fmt.Sprintf("array[%s]", elementType))
	}

	// Check for buffer[f32] syntax (flat POD buffer; f32 only for now).
	if baseType == "buffer" && p.current().Type == TOKEN_LBRACKET {
		p.advance() // consume [
		elementType := p.parsePointerSuffix(p.parseDottedTypeName())
		p.expect(TOKEN_RBRACKET)
		return p.parsePointerSuffix(fmt.Sprintf("buffer[%s]", elementType))
	}

	// Check for dict<key,value> or dict[key,value] syntax
	if baseType == "dict" && (p.current().Type == TOKEN_LANGLE || p.current().Type == TOKEN_LBRACKET) {
		bracketType := p.current().Type
		p.advance() // consume < or [
		keyType := p.parseComplexReturnType()
		p.expect(TOKEN_COMMA)
		valueType := p.parseComplexReturnType()
		if bracketType == TOKEN_LANGLE {
			p.expect(TOKEN_RANGLE)
			return p.parsePointerSuffix(fmt.Sprintf("dict<%s,%s>", keyType, valueType))
		} else {
			p.expect(TOKEN_RBRACKET)
			return p.parsePointerSuffix(fmt.Sprintf("dict[%s,%s]", keyType, valueType))
		}
	}

	// Generic struct type: Box[int], Pair[K, V], Box[Box[int]]. These are
	// monomorphized by the code generator; the parser only records the
	// concrete spelling.
	if p.current().Type == TOKEN_LBRACKET {
		return p.parsePointerSuffix(p.parseGenericTypeSuffix(baseType))
	}

	// Pointer suffix (`int*`, `Node *`): tokens ignore spacing, so this
	// accepts both spellings. Without it a pointer-typed parameter or
	// return truncated the signature at the `*` (the C converter emits
	// C-shaped `T *` types; the formatter also spaces them).
	return p.parsePointerSuffix(baseType)
}

// parseGenericParamList parses `[T, U: int|float]` after a function or struct
// name. Constraint lists are optional; the current token is '['.
func (p *Parser) parseGenericParamList() ([]string, map[string][]string) {
	var vars []string
	constraints := map[string][]string{}
	p.expect(TOKEN_LBRACKET)
	for p.current().Type != TOKEN_RBRACKET && p.current().Type != TOKEN_EOF {
		if p.current().Type != TOKEN_IDENTIFIER {
			p.advance()
			continue
		}
		name := p.current().Value
		p.advance()
		vars = append(vars, name)
		if p.current().Type == TOKEN_ASSIGN {
			p.advance() // :
			var allowed []string
			for p.current().Type != TOKEN_COMMA && p.current().Type != TOKEN_RBRACKET && p.current().Type != TOKEN_EOF {
				if p.current().Type == TOKEN_PIPE || p.current().Type == TOKEN_BOR {
					p.advance()
					continue
				}
				if p.isTypeToken(p.current().Type) {
					allowed = append(allowed, p.current().Value)
					p.advance()
					continue
				}
				break
			}
			if len(allowed) > 0 {
				constraints[name] = allowed
			}
		}
		if p.current().Type == TOKEN_COMMA {
			p.advance()
			continue
		}
		break
	}
	p.expect(TOKEN_RBRACKET)
	return vars, constraints
}

// parseGenericTypeSuffix parses the type arguments after a generic type name.
func (p *Parser) parseGenericTypeSuffix(base string) string {
	p.expect(TOKEN_LBRACKET)
	var args []string
	for p.current().Type != TOKEN_RBRACKET && p.current().Type != TOKEN_EOF {
		if !p.isTypeToken(p.current().Type) {
			break
		}
		args = append(args, p.parseComplexReturnType())
		if p.current().Type == TOKEN_COMMA {
			p.advance()
			continue
		}
		break
	}
	p.expect(TOKEN_RBRACKET)
	return base + "[" + strings.Join(args, ",") + "]"
}

// isScreamingSnakeCase checks if a string is in SCREAMING_SNAKE_CASE format
// (all uppercase with underscores, at least one uppercase letter)
func isScreamingSnakeCase(s string) bool {
	if len(s) == 0 {
		return false
	}

	hasUpper := false
	for _, ch := range s {
		if ch >= 'a' && ch <= 'z' {
			// Has lowercase letter - not screaming snake case
			return false
		}
		if ch >= 'A' && ch <= 'Z' {
			hasUpper = true
		}
		// Allow underscores, digits, and uppercase letters
		if !((ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_') {
			return false
		}
	}

	// Must have at least one uppercase letter to be considered screaming snake case
	return hasUpper
}
