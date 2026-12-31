package ahoy

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
)

// Statement parsing: blocks, control flow, loops and imports.

func (p *Parser) parseStatement() *ASTNode {
	// `sum` is a contextual keyword: only `sum Name:` starts a variant type.
	// A bare `sum(...)` call or a method named `sum` keeps working.
	// `private` marks the next declaration as namespace-private (soft keyword;
	// only at top level and only before a declaration).
	if !p.inFunctionBody && p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "private" {
		nxt := p.peek(1)
		isDecl := nxt.Type == TOKEN_AT || nxt.Type == TOKEN_FUNC || nxt.Type == TOKEN_STRUCT || nxt.Type == TOKEN_ENUM ||
			nxt.Type == TOKEN_ALIAS || nxt.Type == TOKEN_DISTINCT || nxt.Type == TOKEN_CONTRACT
		if nxt.Type == TOKEN_IDENTIFIER {
			if nxt.Value == "sum" || p.peek(2).Type == TOKEN_DOUBLE_COLON {
				isDecl = true
			}
		}
		if isDecl {
			p.advance() // private
			inner := p.parseStatement()
			if inner != nil {
				inner.SetPrivate(true)
			}
			return inner
		}
	}
	if p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "sum" &&
		p.peek(1).Type == TOKEN_IDENTIFIER && p.peek(2).Type == TOKEN_LBRACKET {
		msg := "generic sums are not supported; declare a concrete sum without type parameters"
		if p.LintMode {
			p.recordErrorAtLine(msg, p.current().Line)
			// Skip the declaration body to avoid a cascade on `[T]`.
			for p.current().Type != TOKEN_EOF && p.current().Type != TOKEN_END {
				p.advance()
			}
			if p.current().Type == TOKEN_END {
				p.advance()
			}
			return p.newNode(ASTNode{Type: NODE_BLOCK, Line: p.current().Line})
		}
		panic(msg)
	}
	if p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "sum" &&
		p.peek(1).Type == TOKEN_IDENTIFIER && p.peek(2).Type == TOKEN_ASSIGN {
		return p.parseSumDeclaration()
	}
	// The old TypeScript-style `union Name: A, B` declaration is gone.
	// Point at the replacement instead of reporting `union` as an undefined
	// variable and then a cascade of type-keyword errors.
	if p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "union" &&
		p.peek(1).Type == TOKEN_IDENTIFIER && p.peek(2).Type == TOKEN_ASSIGN {
		errMsg := "`union` type declarations were removed; declare a sum type instead: sum Name: VARIANT|field: type| ... $"
		if p.LintMode {
			p.recordErrorAtLine(errMsg, p.current().Line)
		} else {
			panic(errMsg)
		}
	}
	switch p.current().Type {
	case TOKEN_PROGRAM:
		return p.parseProgramDeclaration()
	case TOKEN_ENUM:
		return p.parseEnumDeclaration()
	case TOKEN_STRUCT:
		// Check for struct:json syntax
		if p.peek(1).Type == TOKEN_ASSIGN && p.peek(2).Value == "json" {
			return p.parseJsonStructDeclaration()
		}
		return p.parseStructDeclaration()
	case TOKEN_ALIAS:
		return p.parseAliasDeclaration()
	case TOKEN_DISTINCT:
		return p.parseDistinctDeclaration()
	case TOKEN_CONTRACT:
		return p.parseContractDeclaration()

	case TOKEN_FUNC:
		return p.parseFunction()
	case TOKEN_IF:
		return p.parseIfStatement()
	case TOKEN_GUARD:
		return p.parseGuardStatement()
	case TOKEN_SWITCH:
		return p.parseSwitchStatement()
	case TOKEN_WHILE:
		p.recordForeignConstruct("`while` is not a loop keyword in Ahoy; write `loop while COND do ... $`")
		return p.newNode(ASTNode{Type: NODE_BLOCK, Line: p.current().Line})
	case TOKEN_FN:
		if p.peek(1).Type == TOKEN_IDENTIFIER || p.peek(1).Type == TOKEN_LPAREN {
			p.recordForeignConstruct("functions are declared as `@ name |params| ret do ... $` (no `fn` keyword)")
			return p.newNode(ASTNode{Type: NODE_BLOCK, Line: p.current().Line})
		}
		stmt := p.parseAssignmentOrExpression()
		p.trackStatementArrayMutation(stmt)
		return stmt
	case TOKEN_LOOP:
		return p.parseLoop()
	case TOKEN_WHEN:
		return p.parseWhenStatement()
	case TOKEN_HASH:
		if p.peek(1).Type == TOKEN_WHEN {
			p.advance()
			return p.parseWhenStatement()
		}
		if p.peek(1).Type == TOKEN_IF_REMOVED {
			msg := "`#when` is not Ahoy syntax; use `#if NAME then ... $`"
			if p.LintMode {
				p.recordErrorFix(msg, p.tokenReplaceFix(5, "#if", "Use '#if'"))
				p.skipForeignConstruct()
			} else {
				panic(msg)
			}
			return nil
		}
		if p.peek(1).Type == TOKEN_ELIF || p.peek(1).Type == TOKEN_ELSE {
			p.recordError("`elif` and `else` in a `#if` chain are written without `#`")
			for p.current().Type != TOKEN_NEWLINE && p.current().Type != TOKEN_END && p.current().Type != TOKEN_EOF {
				p.advance()
			}
			return nil
		}
		return p.parseAssignmentOrExpression()
	case TOKEN_IF_REMOVED:
		msg := "`when` is not Ahoy syntax; use `#if NAME then ... $` for compile-time flags or `if` for a constant condition"
		if p.LintMode {
			p.recordErrorFix(msg, p.tokenReplaceFix(4, "#if", "Use '#if'"))
			p.skipForeignConstruct()
		} else {
			panic(msg)
		}
		return nil
	case TOKEN_AHOY:
		return p.parseAhoyStatement()

	case TOKEN_PRINT:
		return p.parsePrintStatement()
	case TOKEN_LOG:
		return p.parseLogStatement()
	case TOKEN_PANIC:
		return p.parsePanicStatement()
	case TOKEN_RETURN:
		return p.parseReturnStatement()
	case TOKEN_HALT:
		p.advance()
		return p.newNode(ASTNode{Type: NODE_HALT, Line: p.current().Line})
	case TOKEN_NEXT:
		p.advance()
		return p.newNode(ASTNode{Type: NODE_NEXT, Line: p.current().Line})
	case TOKEN_GOTO:
		// goto was removed: unstructured jumps bypass scope cleanup, so
		// they leak heap locals (out) or run uninitialized ones (in).
		// Loops with halt/next, if-chains, switch and early return cover
		// every structured use.
		p.recordError("goto is not supported; use loop/when/halt/next, switch, or early return")
		p.advance()
		if p.current().Type == TOKEN_IDENTIFIER {
			p.advance()
		}
		return nil
	case TOKEN_END:
		// Handle $ block terminator
		token := p.current()
		p.advance() // Consume the TOKEN_END

		// Check for $#N syntax
		if strings.HasPrefix(token.Value, "$#") {
			countStr := strings.TrimPrefix(token.Value, "$#")
			count, err := strconv.Atoi(countStr)
			if err != nil || count <= 0 {
				if p.LintMode {
					p.Errors = append(p.Errors, ParseError{
						Message: fmt.Sprintf("Invalid $# syntax: %s", token.Value),
						Line:    token.Line,
						Column:  token.Column,
					})
				}
			} else if count > p.blockDepth {
				if p.LintMode {
					p.Errors = append(p.Errors, ParseError{
						Message: fmt.Sprintf("Cannot close %d blocks, only %d block(s) open", count, p.blockDepth),
						Line:    token.Line,
						Column:  token.Column,
					})
				}
			} else {
				// Decrease block depth by count
				p.blockDepth -= count
			}
		} else {
			// Regular $ terminator
			if p.blockDepth <= 0 {
				if p.LintMode {
					msg := "Superfluous $ - no block to close"
					if p.lastFuncName != "" {
						msg = fmt.Sprintf("Superfluous $ - no block to close (possibly an earlier extra $ closed @%s early at line %d; only '$' closes a block)", p.lastFuncName, p.lastFuncCloseLine)
					}
					p.Errors = append(p.Errors, ParseError{
						Message: msg,
						Line:    token.Line,
						Column:  token.Column,
					})
				}
			} else {
				p.blockDepth--
				// Pop loop variable scope if we're closing a loop block
				if len(p.loopVarScopes) > p.blockDepth {
					p.loopVarScopes = p.loopVarScopes[:len(p.loopVarScopes)-1]
				}
			}
		}
		return nil
	case TOKEN_ASSERT:
		return p.parseAssertStatement()
	case TOKEN_DEFER:
		return p.parseDeferStatement()
	case TOKEN_UNSAFE:
		return p.parseUnsafeStatement()
	case TOKEN_IMPORT:
		return p.parseImportStatement()
	case TOKEN_AT:
		return p.parseFunctionDeclaration()
	case TOKEN_LPAREN:
		// A statement starting with '(' is normally a parenthesized
		// expression or lambda. The declaration forms are the tuple binding
		// `(a, b): Type, c: Type := f()`, the grouped local
		// `(a, b): Type = value`, and the grouped constant
		// `(A = 1, B)::int = 2`.
		if p.looksLikeGroupedConstantDeclaration() {
			return p.parseGroupedConstantDeclaration()
		}
		if p.looksLikeTupleBinding() {
			return p.parseTupleAssignment()
		}
		if p.looksLikeGroupedLocalDeclaration() {
			return p.parseGroupedLocalDeclaration()
		}
		stmt := p.parseAssignmentOrExpression()
		p.trackStatementArrayMutation(stmt)
		if p.LintMode && p.hasProgramDecl && !p.inFunctionBody && stmt != nil {
			p.validateNoGlobalFunctionCalls(stmt)
		}
		return stmt
	case TOKEN_IDENTIFIER:
		// Common foreign keywords get one targeted error and the whole
		// foreign-shaped block is skipped, so a model migrating from
		// Python/C/JS sees one actionable diagnostic instead of a cascade.
		if p.current().Value == "for" && p.peek(1).Type == TOKEN_IDENTIFIER {
			p.recordForeignConstruct("Ahoy has no `for` loop; write `loop i:0 to n do ... $` or `loop x in xs do ... $`")
			return p.newNode(ASTNode{Type: NODE_BLOCK, Line: p.current().Line})
		}
		if (p.current().Value == "def" || p.current().Value == "func" || p.current().Value == "function") &&
			p.peek(1).Type == TOKEN_IDENTIFIER {
			p.recordForeignConstruct("functions are declared as `@ name |params| ret do ... $`")
			return p.newNode(ASTNode{Type: NODE_BLOCK, Line: p.current().Line})
		}
		// `pass if` was the transitional spelling; it now points at
		// `guard`. `pass` itself stays an ordinary identifier.
		if p.current().Value == "pass" && p.peek(1).Type == TOKEN_IF {
			msg := "`pass if` was removed; write `guard COND else ...` instead"
			if p.LintMode {
				p.recordError(msg)
			} else {
				panic(msg)
			}
			// Skip the rest of the line so parsing resumes cleanly on
			// the next statement instead of spinning on `pass`.
			for p.current().Type != TOKEN_NEWLINE && p.current().Type != TOKEN_END && p.current().Type != TOKEN_EOF {
				p.advance()
			}
			return nil
		}
		// File-level namespace declaration: `namespace combat` scopes the
		// top-level functions declared below it in this file. Soft keyword:
		// only at top level and only when followed by a plain identifier.
		if p.current().Value == "namespace" && p.peek(1).Type == TOKEN_IDENTIFIER && !p.inFunctionBody {
			return p.parseNamespaceDeclaration()
		}
		// Check for constant declaration (name ::)
		nextType := p.peek(1).Type
		if nextType == TOKEN_DOUBLE_COLON {
			return p.parseConstantDeclaration()
		}
		// Check for walrus operator (name :=) - inferred type assignment
		if nextType == TOKEN_WALRUS {
			return p.parseWalrusAssignment()
		}
		// Tuple bindings: name, name := ..., name: Type, other: Type := ...,
		// or shared-type groups (a, b): Type, c: Type := ...
		if nextType == TOKEN_COMMA || p.looksLikeTypedTupleBinding() || p.looksLikeTupleSwitchBinding() {
			return p.parseTupleAssignment()
		}
		// Labels were removed with goto (see TOKEN_GOTO): parse the block
		// for recovery so the rest of the file still checks, then drop it.
		if nextType == TOKEN_ASSIGN {
			nextToken := p.peek(1)
			if nextToken.Value == ":" {
				// Check if followed by newline/indent (label) or expression (ternary/assignment)
				afterColon := p.peek(2).Type
				if afterColon == TOKEN_NEWLINE || afterColon == TOKEN_INDENT {
					p.recordError("labels are not supported; use loop/when/halt/next, switch, or early return")
					p.parseLabelDeclaration()
					return nil
				}
			}
		}
		stmt := p.parseAssignmentOrExpression()
		p.trackStatementArrayMutation(stmt)
		// Validate no function calls at global scope when program is declared
		if p.LintMode && p.hasProgramDecl && !p.inFunctionBody && stmt != nil {
			p.validateNoGlobalFunctionCalls(stmt)
		}
		return stmt
	case TOKEN_CARET, TOKEN_AMPERSAND:
		// Could be unary expression assignment like ^ptr: value
		return p.parseAssignmentOrExpression()
	case TOKEN_NEWLINE, TOKEN_SEMICOLON:
		p.advance()
		return nil
	default:
		stmt := p.parseAssignmentOrExpression()
		p.trackStatementArrayMutation(stmt)
		return stmt
	}
}

// `namespace name` at file top level: the declarations below it become
// members of `name`, reachable from other files as `name.member`.
func (p *Parser) parseNamespaceDeclaration() *ASTNode {
	p.advance() // namespace
	start := p.current()
	if start.Type != TOKEN_IDENTIFIER {
		p.expect(TOKEN_IDENTIFIER)
		return nil
	}
	// Nested namespace: `namespace outer.inner`.
	name := p.parseDottedTypeName()
	return p.newNode(ASTNode{
		Type:   NODE_NAMESPACE_DECLARATION,
		Value:  name,
		Line:   start.Line,
		Column: start.Column,
	})
}

func (p *Parser) parseFunction() *ASTNode {
	p.expect(TOKEN_FUNC)
	name := p.expect(TOKEN_IDENTIFIER)

	// Function-local name frame (restored on return): see
	// pushKnownVarFrame.
	defer p.pushKnownVarFrame()()

	fn := p.newNode(ASTNode{
		Type:  NODE_FUNCTION,
		Value: name.Value,
		Line:  name.Line,
	})

	// Check for pipe-based syntax |params( or space-separated params
	params := p.newNode(ASTNode{Type: NODE_BLOCK})

	if p.current().Type == TOKEN_PIPE {
		// Old syntax: func name )param1 type1, param2 type2( then
		p.advance()

		// Skip any newlines after opening pipe
		for p.current().Type == TOKEN_NEWLINE {
			p.advance()
		}

		for p.current().Type != TOKEN_PIPE && p.current().Type != TOKEN_EOF {
			// Skip newlines between parameters
			for p.current().Type == TOKEN_NEWLINE {
				p.advance()
			}

			// Check if we've reached the closing pipe
			if p.current().Type == TOKEN_PIPE {
				break
			}

			paramName := p.expect(TOKEN_IDENTIFIER)
			var paramType string

			// Check for type annotation
			if p.current().Type == TOKEN_INT_TYPE || p.current().Type == TOKEN_FLOAT_TYPE ||
				p.current().Type == TOKEN_STRING_TYPE || p.current().Type == TOKEN_BOOL_TYPE {
				paramType = p.current().Value
				p.advance()
			}

			param := p.newNode(ASTNode{
				Type:     NODE_IDENTIFIER,
				Value:    paramName.Value,
				DataType: paramType,
			})
			params.Children = append(params.Children, param)

			// Skip any newlines before comma or closing pipe
			for p.current().Type == TOKEN_NEWLINE {
				p.advance()
			}

			if p.current().Type == TOKEN_COMMA {
				p.advance()
				// Skip any newlines after comma
				for p.current().Type == TOKEN_NEWLINE {
					p.advance()
				}
			}
		}
		p.expect(TOKEN_PIPE)
	} else {
		// New syntax: func name param1 type1 param2 type2 do
		for p.current().Type == TOKEN_IDENTIFIER {
			paramName := p.current()
			p.advance()

			var paramType string
			// Check for type annotation
			if p.current().Type == TOKEN_INT_TYPE || p.current().Type == TOKEN_FLOAT_TYPE ||
				p.current().Type == TOKEN_STRING_TYPE || p.current().Type == TOKEN_BOOL_TYPE ||
				p.current().Type == TOKEN_DICT_TYPE || p.current().Type == TOKEN_ARRAY_TYPE ||
				p.current().Type == TOKEN_DICT_TYPE || p.current().Type == TOKEN_ARRAY_TYPE ||
				p.current().Type == TOKEN_IDENTIFIER {
				paramType = p.current().Value
				p.advance()
			}

			param := p.newNode(ASTNode{
				Type:     NODE_IDENTIFIER,
				Value:    paramName.Value,
				DataType: paramType,
			})
			params.Children = append(params.Children, param)
		}
	}

	// Return type (optional, using -> syntax)
	var returnType string
	if p.current().Type == TOKEN_MINUS {
		// Check for -> (minus followed by greater)
		if p.peek(1).Type == TOKEN_GREATER {
			p.advance() // skip -
			p.advance() // skip >
			if p.current().Type == TOKEN_INT_TYPE || p.current().Type == TOKEN_FLOAT_TYPE ||
				p.current().Type == TOKEN_STRING_TYPE || p.current().Type == TOKEN_BOOL_TYPE ||
				p.current().Type == TOKEN_DICT_TYPE || p.current().Type == TOKEN_ARRAY_TYPE ||
				p.current().Type == TOKEN_DICT_TYPE || p.current().Type == TOKEN_ARRAY_TYPE ||
				p.current().Type == TOKEN_IDENTIFIER {
				returnType = p.current().Value
				p.advance()
			}
		}
	}

	// Accept either 'then' or 'do'
	if p.current().Type == TOKEN_THEN {
		p.advance()
	} else if p.current().Type == TOKEN_DO {
		p.advance()
	} else {
		current := p.current()
		errMsg := fmt.Sprintf("Expected 'then' or 'do' in function, got %s at line %d:%d",
			tokenTypeName(current.Type), current.Line, current.Column)
		if p.LintMode {
			p.recordError(errMsg)
		} else {
			panic(errMsg)
		}
	}

	// Skip optional whitespace/indent after keyword
	p.skipWhitespace()

	// Parameters read as variables, never as same-named zero-arg C calls.
	p.recordKnownParams(params)

	// Parse body
	var body *ASTNode
	if p.current().Type == TOKEN_NEWLINE {
		p.advance()
		if p.current().Type == TOKEN_INDENT {
			p.advance()
		}
		entryUnclosedErrors := p.unclosedBlockErrors
		body = p.parseBlock()

		// Consume 'end' keyword for multi-line functions
		if p.current().Type == TOKEN_END {
			p.advance()
		} else if p.unclosedBlockErrors > entryUnclosedErrors {
			// An inner block already reported the unclosed region;
			// stay silent instead of blaming the function line.
		} else {
			p.unclosedBlockErrors++
			errMsg := fmt.Sprintf("Expected '$' to close function at line %d", p.current().Line)
			if p.LintMode {
				p.recordError(errMsg)
			} else {
				panic(errMsg)
			}
		}
	} else {
		// Inline function body
		body = p.newNode(ASTNode{Type: NODE_BLOCK})
		stmt := p.parseStatement()
		if stmt != nil {
			body.Children = append(body.Children, stmt)
		}
	}

	fn.Children = append(fn.Children, params)
	fn.Children = append(fn.Children, body)
	fn.DataType = returnType

	return fn
}

// ensureOwnScope clones aliased branch maps on first declaration (LintMode
// only; a no-op otherwise). Branch entries alias the enclosing maps instead
// of copying them, so a branch that declares nothing costs no copies — this
// keeps big flat scopes from exploding parse time and memory (previously
// every if/else arm copied every in-scope variable). Sibling isolation is
// preserved: writes land in the clone, and each exit restores the saved maps.
func (p *Parser) ensureOwnScope() {
	if !p.LintMode || !p.scopeAliased {
		return
	}
	owned := make(map[string]int, len(p.declaredVars))
	for k, v := range p.declaredVars {
		owned[k] = v
	}
	p.declaredVars = owned
	if p.functionScope != nil {
		ownedTypes := make(map[string]string, len(p.functionScope))
		for k, v := range p.functionScope {
			ownedTypes[k] = v
		}
		p.functionScope = ownedTypes
	}
	p.scopeAliased = false
}

func (p *Parser) parseIfStatement() *ASTNode {
	startLine := p.current().Line
	// The indentation of the `if` itself. A block is closed by `$`, not by
	// indentation, so the level of an `else`/`elif` is what says which `if`
	// it belongs to: an `else` at a different level belongs to an outer
	// `if`, and the inner one must not claim it.
	ifIndent := p.current().Indent
	p.expect(TOKEN_IF)

	var condition *ASTNode

	// Conditions test names; they never bind them. A declaration in a
	// condition cannot compile anyway — name the fix instead of
	// cascading. Recover with a dummy condition and parse the real arms
	// so one error is reported instead of a cascade.
	declBroken := false
	if snippet := p.condDeclAttempt(); snippet != "" {
		errMsg := fmt.Sprintf("`if` conditions cannot declare or assign (%s); bind it first (`user: ...`), then test the name", snippet)
		if p.LintMode {
			p.recordError(errMsg)
			// Recover with a dummy condition and parse the real
			// arms, so one error is reported instead of a cascade.
			condition = p.newNode(ASTNode{Type: NODE_BOOLEAN, Value: "false", Line: p.current().Line})
			p.skipToThen(ifIndent)
			declBroken = true
		} else {
			panic(errMsg)
		}
	}

	if !declBroken {
		// Check for "is i not" error pattern (starts with IS)
		if p.current().Type == TOKEN_IS {
			p.recordError("expected is not got is i not")
			// Consume tokens to recover
			p.advance() // consume is
			if p.current().Type == TOKEN_IDENTIFIER {
				p.advance() // consume identifier
			}
			if p.current().Type == TOKEN_NOT {
				p.advance() // consume not
			}
			// Create dummy condition to continue parsing
			condition = p.newNode(ASTNode{Type: NODE_BOOLEAN, Value: "false"})
		} else {
			condition = p.parseConditionExpression()
		}
	} // end if !declBroken: failed declaration check recovers above

	// Only accept 'then' for if statements - or `pass`, which marks an
	// empty then-arm (a pass-through check: `if C pass else B $` is
	// exactly `if not C then B $`, so the condition inverts here and
	// the `else` arm below becomes the whole statement).
	passThrough := false
	if p.current().Type == TOKEN_THEN {
		p.advance()
	} else if p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "pass" && p.peek(1).Type == TOKEN_ELSE {
		p.advance() // consume pass
		condition = p.newNode(ASTNode{Type: NODE_UNARY_OP, Value: "not", Children: []*ASTNode{condition}, Line: startLine})
		passThrough = true
	} else if p.current().Type == TOKEN_LBRACE {
		// C/JS-style brace block after `if COND { ... }`: say the Ahoy
		// spelling once and skip the balanced block.
		msg := "Ahoy blocks use `then ... $`, not `{ }` braces; write `if COND then ... $`"
		if p.LintMode {
			p.recordError(msg)
		} else {
			panic(msg)
		}
		p.skipBalancedBraces()
		return p.newNode(ASTNode{Type: NODE_IF_STATEMENT, Line: startLine, Children: []*ASTNode{condition, p.newNode(ASTNode{Type: NODE_BLOCK, Line: p.current().Line})}})
	} else {
		current := p.current()
		errMsg := fmt.Sprintf("Expected 'then', got %s at line %d:%d",
			tokenTypeName(current.Type), current.Line, current.Column)
		if p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "pass" {
			errMsg += " (for a guard, write 'guard COND else ...')"
		}
		if p.LintMode {
			p.recordError(errMsg)
		} else {
			panic(errMsg)
		}
	}

	var savedVars map[string]int
	var savedFVars map[string]string
	var savedAliased bool
	sawElse := false
	var ifBody *ASTNode

	// The pass-through form (`if C pass else ...`) has no then-arm:
	// skip straight to the `else` below, which becomes the whole
	// statement. Otherwise parse the then-arm as before.
	if !passThrough {
		// Both inline and multiline now require $ to close
		// Skip optional newlines after then/do/colon
		for p.current().Type == TOKEN_NEWLINE {
			p.advance()
		}

		// Branch scopes alias the enclosing maps (no copies here); each arm
		// below re-arms the alias on entry and restores the saved triple on
		// exit, and ensureOwnScope clones on first declaration inside an arm.
		// A quirk below is preserved on purpose: after an else arm, functionScope
		// keeps the else arm's map while declaredVars is restored, matching the
		// old copy-based behavior exactly.
		if p.LintMode {
			savedVars = p.declaredVars
			savedFVars = p.functionScope
			savedAliased = p.scopeAliased
			p.scopeAliased = true
		}

		p.skipWhitespace()
		p.blockDepth++ // Opening a block (inline or multiline)

		// The if arm runs on the aliased parent maps (set above).
		// The block stops at an else/elif at this if's own level.
		savedConstructIndent := p.constructIndent
		p.constructIndent = ifIndent
		ifBody = p.parseBlockUntilEnd("if", startLine)
		p.constructIndent = savedConstructIndent

		// Restore the saved triple after the if arm so elseif/else and the code
		// after the statement see the parent maps, never the arm's declares.
		if p.LintMode {
			p.declaredVars = savedVars
			p.functionScope = savedFVars
			p.scopeAliased = savedAliased
		}

	} // end if !passThrough (then-arm)

	ifStmt := p.newNode(ASTNode{
		Type:     NODE_IF_STATEMENT,
		Children: []*ASTNode{condition},
	})

	// The pass-through form has no then-arm: the `else` below is the
	// whole statement, already inverted above. Mark it as a guard so
	// the checker can enforce the diverging-`else` contract (a plain
	// `if not C then B` stays legal with any body).
	if !passThrough {
		ifStmt.Children = append(ifStmt.Children, ifBody)
	} else {
		ifStmt.Value = "if-pass"
	}

	// Skip any newlines, semicolons, or dedents before checking for elif
	for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_DEDENT || p.current().Type == TOKEN_SEMICOLON {
		p.advance()
	}

	// No `elif` on a guard: with no then-arm the elif condition would
	// land where a body belongs and miscompile. (Zero atoy/test sites
	// use it; a second test wants its own `if`.)
	if passThrough && (p.current().Type == TOKEN_ELIF ||
		(p.current().Type == TOKEN_IDENTIFIER && (p.current().Value == "elseif" || p.current().Value == "anif"))) &&
		p.current().Indent == ifIndent {
		errMsg := "`when ... pass` takes no `elif`; write a separate `when` for the next test"
		if p.LintMode {
			p.recordError(errMsg)
			// Skip the rejected arm so the guard's own `else`
			// still parses: one error, not a cascade.
			p.skipToGuardElse(ifIndent)
		} else {
			panic(errMsg)
		}
		for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_DEDENT || p.current().Type == TOKEN_SEMICOLON {
			p.advance()
		}
	}

	// Handle elif chains (`elseif` and `anif` were removed: use `elif`).
	// An `elif` belongs to this if only when it is at the same level: one
	// that follows a nested if belongs to the outer if. Guards never take
	// `elif` (rejected above), so the loop is plain-`if` only.
	for !passThrough && (p.current().Type == TOKEN_ELIF ||
		(p.current().Type == TOKEN_IDENTIFIER && (p.current().Value == "elseif" || p.current().Value == "anif"))) &&
		p.current().Indent == ifIndent {
		if p.current().Type == TOKEN_IDENTIFIER {
			if !p.LintMode {
				panic(fmt.Sprintf("`%s` was removed; write `elif` instead (line %d)", p.current().Value, p.current().Line))
			}
			p.recordError(fmt.Sprintf("`%s` was removed; write `elif` instead", p.current().Value))
		}
		p.advance()
		elseifCondition := p.parseConditionExpression()

		// Only accept 'then' for elif
		if p.current().Type == TOKEN_THEN {
			p.advance()
		} else {
			current := p.current()
			errMsg := fmt.Sprintf("Expected 'then', got %s at line %d:%d",
				tokenTypeName(current.Type), current.Line, current.Column)
			if p.LintMode {
				p.recordError(errMsg)
			} else {
				panic(errMsg)
			}
		}

		// Both inline and multiline now require $ to close
		// Skip optional newlines after then
		for p.current().Type == TOKEN_NEWLINE {
			p.advance()
		}

		p.skipWhitespace()
		p.blockDepth++ // Opening a block (inline or multiline)

		// The elif arm re-arms the alias on the restored parent maps.
		if p.LintMode {
			savedVars = p.declaredVars
			savedFVars = p.functionScope
			savedAliased = p.scopeAliased
			p.scopeAliased = true
		}
		savedConstructIndent := p.constructIndent
		p.constructIndent = ifIndent
		elseifBody := p.parseBlockUntilEnd("elif", startLine)
		p.constructIndent = savedConstructIndent

		// Restore the saved triple after the elif arm.
		if p.LintMode {
			p.declaredVars = savedVars
			p.functionScope = savedFVars
			p.scopeAliased = savedAliased
		}

		// Add elif as another condition-body pair
		ifStmt.Children = append(ifStmt.Children, elseifCondition, elseifBody)

		// Skip any newlines, semicolons, or dedents before checking for next elif
		for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_DEDENT || p.current().Type == TOKEN_SEMICOLON {
			p.advance()
		}
	}

	// Handle else (bare `else`, closed by `$` like every other block).
	// `else then` and `else:` were removed: one way to open the block.
	// The else belongs to this if only when it is at the same level. A block
	// is closed by `$`, not by indentation, so without this the innermost
	// if would claim an else that belongs to an outer if - and the block
	// counting would then be off by one.
	if p.current().Type == TOKEN_ELSE && p.current().Indent == ifIndent {
		elseLine := p.current().Line
		p.advance()

		if p.current().Type == TOKEN_IF && p.current().Line == elseLine {
			// `else if` is not an Ahoy spelling. It means exactly `elif`,
			// so recover by parsing this arm as another condition/body
			// pair and report just the one spelling error.
			if p.LintMode {
				p.recordErrorFix("Ahoy has no `else if`; write `elif COND then ... $`", p.tokenReplaceFix(2, "elif", "Use 'elif'"))
			} else {
				panic("Ahoy has no `else if`; write `elif COND then ... $`")
			}
			p.advance() // consume `if`
			elseifCondition := p.parseConditionExpression()
			if p.current().Type == TOKEN_THEN {
				p.advance()
			} else if p.LintMode {
				p.recordError(fmt.Sprintf("Expected 'then', got %s at line %d:%d",
					tokenTypeName(p.current().Type), p.current().Line, p.current().Column))
			}
			for p.current().Type == TOKEN_NEWLINE {
				p.advance()
			}
			p.skipWhitespace()
			p.blockDepth++
			sawElse = true
			if p.LintMode {
				savedVars = p.declaredVars
				savedFVars = p.functionScope
				savedAliased = p.scopeAliased
				p.scopeAliased = true
			}
			elseifBody := p.parseBlockUntilEnd("elif", startLine)
			ifStmt.Children = append(ifStmt.Children, elseifCondition, elseifBody)
		} else {
			if p.current().Type == TOKEN_ASSIGN || p.current().Type == TOKEN_THEN {
				p.elseWordError()
				p.advance()
			}

			// Both inline and multiline now require $ to close
			// Skip optional newlines after else
			for p.current().Type == TOKEN_NEWLINE {
				p.advance()
			}

			p.skipWhitespace()
			p.blockDepth++ // Opening a block (inline or multiline)

			// The else arm re-arms the alias on the restored parent maps.
			sawElse = true
			if p.LintMode {
				savedVars = p.declaredVars
				savedFVars = p.functionScope
				savedAliased = p.scopeAliased
				p.scopeAliased = true
			}
			elseBody := p.parseBlockUntilEnd("else", startLine)

			ifStmt.Children = append(ifStmt.Children, elseBody)
		}
	}

	// Restore parent scope after all branches. functionScope keeps the else
	// arm's map when there was one (as before); otherwise it is restored.
	if p.LintMode {
		p.declaredVars = savedVars
		if !sawElse {
			p.functionScope = savedFVars
		}
		p.scopeAliased = savedAliased
	}
	// Note: parseBlockUntilEnd already consumes the $ and decrements blockDepth

	return ifStmt
}

// condDeclAttempt scans the rest of the line for declaration/assignment
// tokens that can never appear in a condition: `:=` anywhere, or `=` /
// `:` outside pipe spans and brackets. Slices (`s[1:2]`), dict literals,
// lambdas and named arguments (`f(x=1)`) all live inside those spans; a
// bare ternary `:` with no `=` after it is left alone. It returns the
// offending spelling for the diagnostic, or "" when the line is clean.
// Single-line only: a condition split across lines skips the check and
// parses as before.
func (p *Parser) condDeclAttempt() string {
	depth := 0
	pipes := 0
	for i := p.pos; i < len(p.tokens); i++ {
		t := p.tokens[i]
		switch t.Type {
		case TOKEN_NEWLINE, TOKEN_END, TOKEN_EOF:
			return ""
		case TOKEN_ELSE, TOKEN_THEN:
			// The condition ends where its statement continues:
			// anything after the guard's `else` / the plain `if`'s
			// `then` belongs to a body, not the condition.
			if depth == 0 && pipes%2 == 0 {
				return ""
			}
		case TOKEN_WALRUS:
			return "`:=`"
		case TOKEN_LPAREN, TOKEN_LBRACKET, TOKEN_LBRACE:
			depth++
		case TOKEN_RPAREN, TOKEN_RBRACKET, TOKEN_RBRACE:
			if depth > 0 {
				depth--
			}
		case TOKEN_PIPE:
			pipes++
		case TOKEN_EQUALS:
			// `=` never appears in an expression outside named
			// arguments (`f(x=1)`), which live inside pipes.
			// (`==` does not exist; equality is `is`.)
			if depth == 0 && pipes%2 == 0 {
				return "`=`"
			}
		case TOKEN_ASSIGN:
			// Single `:` outside pipes/brackets is a declaration
			// colon only when a value follows (`name: Type = ...`).
			if depth == 0 && pipes%2 == 0 && p.lineHasEquals(i+1) {
				return "`:`"
			}
		}
	}
	return ""
}

// lineHasEquals reports whether a `=` follows later on the same line at
// the same nesting level, which is what makes a bare `:` a declaration
// rather than a ternary or typo. Stops at the line/block end and at the
// statement keywords that bound a condition (`else` for guards, `then`
// for plain `if`s).
func (p *Parser) lineHasEquals(from int) bool {
	depth := 0
	pipes := 0
	for i := from; i < len(p.tokens); i++ {
		t := p.tokens[i]
		switch t.Type {
		case TOKEN_NEWLINE, TOKEN_END, TOKEN_EOF:
			return false
		case TOKEN_ELSE, TOKEN_THEN:
			if depth == 0 && pipes%2 == 0 {
				return false
			}
		case TOKEN_LPAREN, TOKEN_LBRACKET, TOKEN_LBRACE:
			depth++
		case TOKEN_RPAREN, TOKEN_RBRACKET, TOKEN_RBRACE:
			if depth > 0 {
				depth--
			}
		case TOKEN_PIPE:
			pipes++
		case TOKEN_EQUALS:
			if depth == 0 && pipes%2 == 0 {
				return true
			}
		}
	}
	return false
}

// parseGuardStatement parses the leading guard:
// `guard COND else BODY $` — exactly `if not COND then BODY $`
// (desugared the same way, so the checker, narrowing and codegen never
// see a new construct). The `else` is required, must diverge (return,
// halt or next) and there is no `then` and no `elif`: a guard states one
// condition and does not chain.
func (p *Parser) parseGuardStatement() *ASTNode {
	startLine := p.current().Line
	// The indentation of the `guard` itself: a block is closed by `$`,
	// not by indentation, so an `else` at a different level belongs to
	// an outer `if` — same one-level rule as parseIfStatement.
	guardIndent := p.current().Indent
	p.advance() // consume guard

	var condition *ASTNode

	// Guards test names; they never bind them. Assignment in a condition
	// cannot compile anyway — name the fix instead of cascading.
	declBroken := false
	if snippet := p.condDeclAttempt(); snippet != "" {
		errMsg := fmt.Sprintf("`guard` conditions cannot declare or assign (%s); bind it first (`user: ...`), then test the name", snippet)
		if p.LintMode {
			p.recordError(errMsg)
		} else {
			panic(errMsg)
		}
		if p.LintMode {
			// Recover with a dummy condition and parse the real
			// body, so one error is reported instead of a cascade.
			condition = p.newNode(ASTNode{Type: NODE_UNARY_OP, Value: "not", Children: []*ASTNode{
				{Type: NODE_BOOLEAN, Value: "false", Line: startLine},
			}, Line: startLine})
			p.skipToGuardElse(guardIndent)
			declBroken = true
		}
	}

	if !declBroken {
		// Same recovery as parseIfStatement for the "is i not" typo.
		if p.current().Type == TOKEN_IS {
			p.recordError("expected is not got is i not")
			p.advance() // consume is
			if p.current().Type == TOKEN_IDENTIFIER {
				p.advance() // consume identifier
			}
			if p.current().Type == TOKEN_NOT {
				p.advance() // consume not
			}
			// Create dummy condition to continue parsing
			condition = p.newNode(ASTNode{Type: NODE_BOOLEAN, Value: "false"})
		} else {
			condition = p.parseConditionExpression()
		}
		condition = p.newNode(ASTNode{Type: NODE_UNARY_OP, Value: "not", Children: []*ASTNode{condition}, Line: startLine})

		// No `then`: `guard` and `then` mix the two spellings.
		if p.current().Type == TOKEN_THEN {
			errMsg := fmt.Sprintf("`guard` takes no `then`; write `guard COND else ...` instead (line %d)", p.current().Line)
			if p.LintMode {
				p.recordError(errMsg)
			} else {
				panic(errMsg)
			}
			p.advance()
		}

		// Both inline and multiline now require $ to close.
		// Skip optional newlines, semicolons, or dedents before the `else`.
		for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_SEMICOLON || p.current().Type == TOKEN_DEDENT {
			p.advance()
		}

		// No `elif`: a guard is one condition plus its diverging else.
		// (The old `if C pass elif ...` form parsed but miscompiled: with
		// no then-arm the elif condition lands where a body belongs.)
		if p.current().Type == TOKEN_ELIF ||
			(p.current().Type == TOKEN_IDENTIFIER && (p.current().Value == "elseif" || p.current().Value == "anif")) {
			errMsg := "`guard` takes no `elif`; write a separate `when` for the next test"
			if p.LintMode {
				p.recordError(errMsg)
				// Skip the rejected arm so the guard's own `else`
				// still parses: one error, not a cascade.
				p.skipToGuardElse(guardIndent)
			} else {
				panic(errMsg)
			}
			for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_SEMICOLON || p.current().Type == TOKEN_DEDENT {
				p.advance()
			}
		} // end no-`elif`: a guard states one condition and does not chain
	} // end if !declBroken: failed declaration check recovers above

	if p.current().Type != TOKEN_ELSE || p.current().Indent != guardIndent {
		current := p.current()
		errMsg := fmt.Sprintf("Expected 'else', got %s at line %d:%d (a guard reads `guard COND else ...`)",
			tokenTypeName(current.Type), current.Line, current.Column)
		if p.LintMode {
			p.recordError(errMsg)
			return p.newNode(ASTNode{
				Type:     NODE_IF_STATEMENT,
				Children: []*ASTNode{condition, p.newNode(ASTNode{Type: NODE_BLOCK})},
			})
		}
		panic(errMsg)
	}
	p.advance() // consume else

	if p.current().Type == TOKEN_ASSIGN || p.current().Type == TOKEN_THEN {
		p.elseWordError()
		p.advance()
	}

	// Both inline and multiline now require $ to close.
	// Skip optional newlines after else.
	for p.current().Type == TOKEN_NEWLINE {
		p.advance()
	}

	p.skipWhitespace()
	p.blockDepth++ // Opening a block (inline or multiline)

	var savedVars map[string]int
	var savedAliased bool
	if p.LintMode {
		savedVars = p.declaredVars
		savedAliased = p.scopeAliased
		p.scopeAliased = true
	}
	elseBody := p.parseBlockUntilEnd("else", startLine)

	// Restore the parent scope but keep the else arm's map in
	// functionScope — exactly what parseIfStatement does when an
	// `else` is present (it restores declaredVars only), so both
	// spellings check identically.
	if p.LintMode {
		p.declaredVars = savedVars
		p.scopeAliased = savedAliased
	}

	return p.newNode(ASTNode{
		Type:     NODE_IF_STATEMENT,
		Value:    "guard",
		Children: []*ASTNode{condition, elseBody},
	})
}

// skipToThen advances to the plain-`if`'s own `then` (same level), so a
// rejected declaration in the condition reports one error instead of a
// cascade. Stops at newline, `$` or EOF when there is no `then`.
func (p *Parser) skipToThen(levelIndent int) {
	for {
		t := p.current().Type
		if t == TOKEN_EOF || t == TOKEN_NEWLINE || t == TOKEN_END {
			return
		}
		if t == TOKEN_THEN && p.current().Indent == levelIndent {
			return
		}
		p.advance()
	}
}

// skipToGuardElse advances past a rejected `elif` arm to the guard's own
// `else` (same level), so a stray arm reports one error instead of a
// cascade. Stops at newline, `$` or EOF when there is no `else`.
func (p *Parser) skipToGuardElse(levelIndent int) {
	for {
		t := p.current().Type
		if t == TOKEN_EOF || t == TOKEN_NEWLINE || t == TOKEN_END {
			return
		}
		if t == TOKEN_ELSE && p.current().Indent == levelIndent {
			return
		}
		p.advance()
	}
}

// isKnownCaseConstant reports whether name resolves to a plain constant or
// C header symbol (define, struct, typedef, function, enum type or member),
// all of which are legal bare `on` values in a switch.
func (p *Parser) isKnownCaseConstant(name string) bool {
	if _, ok := p.constants[name]; ok {
		return true
	}
	return p.isCHeaderSymbol(name)
}

// isEnumMemberName reports whether name is a member of a known user-defined
// enum or an enum from an imported C header.
func (p *Parser) isEnumMemberName(name string) bool {
	for _, enum := range p.enums {
		if enum == nil {
			continue
		}
		for _, m := range enum.Members {
			if m != nil && m.Value == name {
				return true
			}
		}
	}
	headers := make([]*CHeaderInfo, 0, len(p.cHeaders)+1)
	if p.cHeaderGlobal != nil {
		headers = append(headers, p.cHeaderGlobal)
	}
	for _, h := range p.cHeaders {
		if h != nil {
			headers = append(headers, h)
		}
	}
	for _, h := range headers {
		for _, enum := range h.Enums {
			if _, ok := enum.Values[name]; ok {
				return true
			}
		}
	}
	return false
}

func (p *Parser) parseSwitchStatement() *ASTNode {
	startLine := p.current().Line
	// If an inner block reports the unclosed region first, the switch
	// frame stays silent instead of piling on with its own opener.
	entryUnclosedErrors := p.unclosedBlockErrors
	p.expect(TOKEN_SWITCH)
	expr := p.parseExpression()

	// Expect ':' after switch expression
	if p.current().Type == TOKEN_ASSIGN { // colon
		p.advance()
	} else {
		errMsg := fmt.Sprintf("Expected ':' after switch expression at line %d", p.current().Line)
		if p.LintMode {
			p.recordError(errMsg)
		} else {
			panic(errMsg)
		}
	}

	// Expect and consume indent after switch keyword
	p.skipNewlines()
	if p.current().Type == TOKEN_INDENT {
		p.advance()
	}

	switchStmt := p.newNode(ASTNode{
		Type:     NODE_SWITCH_STATEMENT,
		Children: []*ASTNode{expr}, // First child is the switch expression
	})

	// All switch cases alias the enclosing maps (no copies here); each case
	// below re-arms the alias on entry and restores the saved triple on
	// exit, so parallel cases stay isolated (same-variable names allowed).
	var savedVars map[string]int
	var savedFVars map[string]string
	var savedAliased bool
	if p.LintMode {
		savedVars = p.declaredVars
		savedFVars = p.functionScope
		savedAliased = p.scopeAliased
		p.scopeAliased = true
	}

	// Parse cases: each case starts with 'on' keyword (except default case with '_')
	maxSwitchIterations := 10000 // Safety limit
	switchIterations := 0
	for {
		switchIterations++
		if switchIterations > maxSwitchIterations {
			errMsg := fmt.Sprintf("Parser safety limit reached while parsing switch cases at line %d - possible infinite loop", startLine)
			if p.LintMode {
				p.recordError(errMsg)
			} else {
				panic(errMsg)
			}
			break
		}

		// Skip newlines, semicolons, indents, and dedents (indentation is cosmetic in switch)
		for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_SEMICOLON ||
			p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
			p.advance()
		}

		// Check for end of switch
		if p.current().Type == TOKEN_END || p.current().Type == TOKEN_EOF {
			break
		}

		// Check if we have 'on' keyword or '_' for default case
		isDefaultCase := false
		if p.current().Type == TOKEN_ON {
			p.advance() // consume 'on'
		} else if p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "_" {
			isDefaultCase = true
		} else if p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "case" {
			// `case` is not an Ahoy keyword: switch bodies start with `on`.
			// Report the fix here (the parser would otherwise bail with a
			// confusing "expected '$'" message), then recover by treating
			// the token as the label so the rest of the switch still parses.
			p.recordError("Use 'on' instead of 'case' in a switch (e.g. 'on 1: print(\"one\")')")
			p.advance() // consume 'case'
		} else {
			// No more cases to parse
			break
		}

		// Parse case values - could be single, list (with commas), or range (with 'to')
		caseValues := []*ASTNode{}

		if !isDefaultCase {
			for {
				// A wrapped `on` list puts each group on its own line; the
				// case list is whitespace-insensitive like a signature.
				p.skipSignatureWhitespace()
				// Parse single case value
				var caseValue *ASTNode
				// Allow a leading '-' on a case value (e.g. `on -1:`) so
				// negative literals work as case labels.
				neg := false
				if p.current().Type == TOKEN_MINUS {
					neg = true
					p.advance()
				}
				if p.current().Type == TOKEN_NUMBER {
					tok := p.current()
					p.advance()
					val := tok.Value
					if neg {
						val = "-" + val
					}
					caseValue = p.newNode(ASTNode{
						Type:  NODE_NUMBER,
						Value: val,
					})
				} else if p.current().Type == TOKEN_CHAR {
					tok := p.current()
					p.advance()
					caseValue = p.newNode(ASTNode{
						Type:  NODE_CHAR,
						Value: tok.Value,
					})
				} else if p.current().Type == TOKEN_STRING {
					tok := p.current()
					p.advance()
					caseValue = p.newNode(ASTNode{
						Type:  NODE_STRING,
						Value: tok.Value,
					})
				} else if p.current().Type == TOKEN_DOT {
					// New syntax: .MEMBER (dot-prefixed enum member)
					p.advance() // consume .
					if p.current().Type == TOKEN_IDENTIFIER {
						member := p.current()
						p.advance()
						// Create a special node to indicate this is a dot-prefixed enum member
						// The codegen will need to infer the enum type from context
						caseValue = p.newNode(ASTNode{
							Type:  NODE_IDENTIFIER,
							Value: "." + member.Value, // Store with dot prefix to indicate it's enum member
						})
					} else {
						// Malformed - skip
						break
					}
				} else if p.current().Type == TOKEN_IDENTIFIER {
					tok := p.current()
					p.advance()

					// Check if this is enum.MEMBER syntax
					if p.current().Type == TOKEN_DOT {
						p.advance() // consume .
						if p.current().Type == TOKEN_IDENTIFIER {
							member := p.current()
							p.advance()
							// Create member access node
							// Structure: Value = member name, Children[0] = object (enum name)
							caseValue = p.newNode(ASTNode{
								Type:  NODE_MEMBER_ACCESS,
								Value: member.Value, // member name
								Children: []*ASTNode{
									{
										Type:  NODE_IDENTIFIER,
										Value: tok.Value, // enum name
									},
								},
							})
						} else {
							// Malformed - just use the enum name
							caseValue = p.newNode(ASTNode{
								Type:  NODE_IDENTIFIER,
								Value: tok.Value,
							})
						}
					} else {
						// Just an identifier without prefix. Bare user-enum
						// members must be prefixed (EnumName.M or .M), but
						// SCREAMING_SNAKE names are also plain int constants
						// (TINT_RED etc.) and C #defines, which are valid
						// bare case values — only flag names that actually
						// resolve to an enum member. Anything else is left
						// for the checker (undeclared names error there).
						caseValue = p.newNode(ASTNode{
							Type:  NODE_IDENTIFIER,
							Value: tok.Value,
						})

						// In lint mode, report error for bare enum members
						if p.LintMode {
							if isScreamingSnakeCase(tok.Value) &&
								!p.isKnownCaseConstant(tok.Value) &&
								p.isEnumMemberName(tok.Value) {
								p.recordErrorAtLine(fmt.Sprintf("Enum member '%s' must be prefixed with enum name (e.g., EnumName.%s) or dot (e.g., .%s)", tok.Value, tok.Value, tok.Value), tok.Line)
							}
						}
					}
				} else {
					// Unexpected token - break out to avoid infinite loop
					break
				}

				caseValues = append(caseValues, caseValue)

				// Check for range ('to' keyword) or multiple values (',')
				if p.current().Type == TOKEN_TO {
					// This is a range: 'a' to 'z'
					p.advance()
					var endValue *ASTNode
					if p.current().Type == TOKEN_NUMBER {
						tok := p.current()
						p.advance()
						endValue = p.newNode(ASTNode{
							Type:  NODE_NUMBER,
							Value: tok.Value,
						})
					} else if p.current().Type == TOKEN_CHAR {
						tok := p.current()
						p.advance()
						endValue = p.newNode(ASTNode{
							Type:  NODE_CHAR,
							Value: tok.Value,
						})
					} else if p.current().Type == TOKEN_STRING {
						// Single-quoted values tokenize as strings (the tokenizer
						// no longer produces CHAR), and range starts already
						// accept them - so must range ends (`on 'a' to 'z':`).
						tok := p.current()
						p.advance()
						endValue = p.newNode(ASTNode{
							Type:  NODE_STRING,
							Value: tok.Value,
						})
					} else {
						errMsg := fmt.Sprintf("Expected end value for range at line %d", p.current().Line)
						if p.LintMode {
							p.recordError(errMsg)
							// Create a dummy node to continue parsing
							endValue = p.newNode(ASTNode{
								Type:  NODE_NUMBER,
								Value: "0",
							})
						} else {
							panic(errMsg)
						}
					}

					// Create range node
					rangeNode := p.newNode(ASTNode{
						Type:     NODE_SWITCH_CASE_RANGE,
						Children: []*ASTNode{caseValue, endValue},
					})
					caseValues = []*ASTNode{rangeNode}
					break
				} else if p.current().Type == TOKEN_COMMA {
					// Multiple values: 'A','B','C'. A newline after the
					// comma is whitespace so long lists can wrap.
					p.advance()
					p.skipSignatureWhitespace()
					continue
				} else {
					// Single value or end of value list
					break
				}
			}
		} else {
			// Default case with '_'
			tok := p.current()
			p.advance()
			caseValues = append(caseValues, p.newNode(ASTNode{
				Type:  NODE_IDENTIFIER,
				Value: tok.Value,
			}))
		}

		// Optional payload bindings for a single variant label:
		// `on .DATA(data, count):`. The checker validates names/arity against
		// the variant and codegen aliases the fields into case locals.
		var caseBindings []string
		if len(caseValues) == 1 && p.current().Type == TOKEN_LPAREN {
			p.advance()
			for p.current().Type != TOKEN_RPAREN && p.current().Type != TOKEN_EOF {
				if p.current().Type == TOKEN_COMMA {
					p.advance()
					continue
				}
				if p.current().Type != TOKEN_IDENTIFIER {
					errMsg := fmt.Sprintf("Expected a binding name in sum case at line %d", p.current().Line)
					if p.LintMode {
						p.recordError(errMsg)
						p.advance()
						continue
					}
					panic(errMsg)
				}
				caseBindings = append(caseBindings, p.current().Value)
				p.advance()
			}
			if p.current().Type == TOKEN_RPAREN {
				p.advance()
			} else if p.LintMode {
				p.recordError(fmt.Sprintf("Expected ')' after sum case bindings at line %d", p.current().Line))
			}
		}

		caseLine := p.current().Line // Track line number for error reporting
		p.expect(TOKEN_ASSIGN)       // Expect :

		// Skip optional whitespace/indent after colon
		p.skipWhitespace()

		// Skip whitespace/newlines after colon - indentation is cosmetic
		for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT {
			p.advance()
		}

		// Parse case body - could be multiple statements or single expression
		var caseBody *ASTNode

		// Each case re-arms the alias on the restored parent maps.
		if p.LintMode {
			savedVars = p.declaredVars
			savedFVars = p.functionScope
			savedAliased = p.scopeAliased
			p.scopeAliased = true
		}

		// Check if we're starting a new case immediately (empty case).
		// `case` is included so a misspelled label ends the previous body
		// and reaches the case-start check, which reports the fix.
		if p.current().Type == TOKEN_ON || (p.current().Type == TOKEN_IDENTIFIER && (p.current().Value == "_" || p.current().Value == "case")) ||
			p.current().Type == TOKEN_END || p.current().Type == TOKEN_DEDENT {
			// Empty case body
			caseBody = p.newNode(ASTNode{Type: NODE_BLOCK})
		} else {
			// Parse statements/expressions until we hit next case or end
			statements := []*ASTNode{}
			// Same dedent rule as $-blocks: a statement after a dedent is
			// still in this case until the next `on`/`_`/`$`.
			pendingDedent := false
			caseMinIndent := -1

			for {
				// Skip cosmetic tokens (including semicolons for inline case statements)
				for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT ||
					p.current().Type == TOKEN_DEDENT || p.current().Type == TOKEN_SEMICOLON {
					if p.current().Type == TOKEN_DEDENT {
						pendingDedent = true
					}
					p.advance()
				}

				// Check for end of case (`case` reaches the start-of-case
				// check, which explains that the keyword is `on`).
				if p.current().Type == TOKEN_ON || (p.current().Type == TOKEN_IDENTIFIER && (p.current().Value == "_" || p.current().Value == "case")) ||
					p.current().Type == TOKEN_END || p.current().Type == TOKEN_EOF {
					break
				}

				stmtLine := p.current().Line
				// Parse one statement/expression
				var stmt *ASTNode
				switch p.current().Type {
				case TOKEN_AHOY:
					stmt = p.parseAhoyStatement()
				case TOKEN_PRINT:
					stmt = p.parsePrintStatement()
				case TOKEN_LOG:
					stmt = p.parseLogStatement()
				case TOKEN_PANIC:
					stmt = p.parsePanicStatement()
				case TOKEN_RETURN:
					stmt = p.parseReturnStatement()
				case TOKEN_IF:
					stmt = p.parseIfStatement()
				case TOKEN_ASSERT:
					stmt = p.parseAssertStatement()
				case TOKEN_UNSAFE:
					stmt = p.parseUnsafeStatement()
				case TOKEN_DEFER:
					stmt = p.parseDeferStatement()
				case TOKEN_GUARD:
					stmt = p.parseGuardStatement()
				case TOKEN_SWITCH:
					stmt = p.parseSwitchStatement()
				case TOKEN_LOOP:
					stmt = p.parseLoop()
				case TOKEN_HALT:
					// halt/next directly in a case body: halt exits the
					// enclosing loop (via a compiler-generated jump past it
					// when a switch boundary intervenes — plain `break`
					// would only exit the switch); next continues it.
					p.advance()
					stmt = p.newNode(ASTNode{Type: NODE_HALT, Line: stmtLine})
				case TOKEN_NEXT:
					p.advance()
					stmt = p.newNode(ASTNode{Type: NODE_NEXT, Line: stmtLine})
				case TOKEN_LPAREN:
					// Tuple binding, grouped local declaration, or grouped
					// constant declaration inside a switch arm.
					if p.looksLikeGroupedConstantDeclaration() {
						stmt = p.parseGroupedConstantDeclaration()
					} else if p.looksLikeTupleBinding() {
						stmt = p.parseTupleAssignment()
					} else if p.looksLikeGroupedLocalDeclaration() {
						stmt = p.parseGroupedLocalDeclaration()
					} else {
						stmt = p.parseAssignmentOrExpression()
					}
				case TOKEN_IDENTIFIER:
					// `pass if` was the transitional spelling; point at
					// `guard`. Anything else starting with an identifier
					// could be assignment or expression.
					if p.current().Value == "pass" && p.peek(1).Type == TOKEN_IF {
						msg := "`pass if` was removed; write `guard COND else ...` instead"
						if p.LintMode {
							p.recordError(msg)
						} else {
							panic(msg)
						}
						stmt = nil
						for p.current().Type != TOKEN_NEWLINE && p.current().Type != TOKEN_END && p.current().Type != TOKEN_EOF {
							p.advance()
						}
					} else if p.peek(1).Type == TOKEN_COMMA {
						// Tuple assignment/reassignment inside a switch arm:
						// r, g, b = v, t, p
						stmt = p.parseTupleAssignment()
					} else {
						stmt = p.parseAssignmentOrExpression()
					}
				default:
					// Try to parse as expression (potentially tuple)
					stmt = p.parseSwitchCaseExpression()
				}

				// Append statement and check for end of case
				if stmt != nil {
					statements = append(statements, stmt)
					p.trackBlockIndent("switch", pendingDedent, stmtLine, &caseMinIndent)
					pendingDedent = false

					// Skip trailing cosmetic tokens (including semicolons)
					for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_DEDENT || p.current().Type == TOKEN_SEMICOLON {
						if p.current().Type == TOKEN_DEDENT {
							pendingDedent = true
						}
						p.advance()
					}

					// Check if we're at the end of this case
					if p.current().Type == TOKEN_ON || (p.current().Type == TOKEN_IDENTIFIER && (p.current().Value == "_" || p.current().Value == "case")) ||
						p.current().Type == TOKEN_END || p.current().Type == TOKEN_EOF {
						break
					}
				} else {
					break
				}
			}

			// If multiple statements, wrap in block; otherwise return single statement
			if len(statements) > 1 {
				caseBody = p.newNode(ASTNode{
					Type:     NODE_BLOCK,
					Children: statements,
					Line:     caseLine,
				})
			} else if len(statements) == 1 {
				caseBody = statements[0]
			} else {
				caseBody = p.newNode(ASTNode{Type: NODE_BLOCK})
			}
		}

		// Restore the saved triple after the case body (for next case).
		if p.LintMode {
			p.declaredVars = savedVars
			p.functionScope = savedFVars
			p.scopeAliased = savedAliased
		}

		// Create case node with line number for error reporting
		var caseNode *ASTNode
		if len(caseValues) == 1 {
			caseNode = p.newNode(ASTNode{
				Type:     NODE_SWITCH_CASE,
				Children: []*ASTNode{caseValues[0], caseBody},
				Line:     caseLine,
			})
			caseNode.SetBindings(caseBindings)
		} else {
			// Multiple case values
			listNode := p.newNode(ASTNode{
				Type:     NODE_SWITCH_CASE_LIST,
				Children: caseValues,
			})
			caseNode = p.newNode(ASTNode{
				Type:     NODE_SWITCH_CASE,
				Children: []*ASTNode{listNode, caseBody},
				Line:     caseLine,
			})
		}

		switchStmt.Children = append(switchStmt.Children, caseNode)

		// Skip newlines between cases
		for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_SEMICOLON {
			p.advance()
		}
		// Continue to next case
	}

	// Consume final dedent and '$' to close switch statement
	if p.current().Type == TOKEN_DEDENT {
		p.advance()
	}
	if p.current().Type == TOKEN_END {
		p.advance()
	} else if p.unclosedBlockErrors > entryUnclosedErrors {
		// An inner block already reported the unclosed region (its frame
		// hit EOF first and named its own opener); stay silent instead
		// of blaming the switch line.
	} else {
		p.unclosedBlockErrors++
		errMsg := fmt.Sprintf("Expected '$' to close switch statement at line %d", startLine)
		if p.LintMode {
			p.recordError(errMsg)
		} else {
			panic(errMsg)
		}
	}

	return switchStmt
}

// validateSwitchReturnTypes checks that all cases in a switch return compatible types
func (p *Parser) validateSwitchReturnTypes(switchStmt *ASTNode, line int) {
	p.validateSwitchReturnTypesWithExpected(switchStmt, "", line)
}

// validateSwitchReturnTypesWithExpected checks switch return types against an expected type
func (p *Parser) validateSwitchReturnTypesWithExpected(switchStmt *ASTNode, expectedType string, line int) {
	if switchStmt == nil || len(switchStmt.Children) < 2 {
		return // Need at least expression + one case
	}

	// Get all case bodies with their line numbers (skip first child which is the switch expression)
	type caseInfo struct {
		typeName string
		line     int
	}
	var cases []caseInfo

	for i := 1; i < len(switchStmt.Children); i++ {
		caseNode := switchStmt.Children[i]
		if caseNode.Type != NODE_SWITCH_CASE || len(caseNode.Children) < 2 {
			continue
		}

		// The last child is the body
		body := caseNode.Children[len(caseNode.Children)-1]
		bodyType := p.inferCaseBodyType(body)
		caseLine := caseNode.Line
		if caseLine == 0 {
			caseLine = line // Fallback to switch line
		}
		cases = append(cases, caseInfo{typeName: bodyType, line: caseLine})
	}

	if len(cases) == 0 {
		return // No cases to validate
	}

	// If we have an expected type, validate each case against it
	if expectedType != "" {
		for _, caseData := range cases {
			if caseData.typeName == "void" {
				errMsg := fmt.Sprintf("Returns void but expected type '%s'", expectedType)
				p.recordErrorAtLine(errMsg, caseData.line)
			} else if !p.checkTypeCompatibility(expectedType, caseData.typeName) {
				errMsg := fmt.Sprintf("Returns type '%s' but expected type '%s'", caseData.typeName, expectedType)
				p.recordErrorAtLine(errMsg, caseData.line)
			}
		}
		return
	}

	// Otherwise, check if all types are compatible with each other
	firstType := cases[0].typeName
	for _, caseData := range cases {
		if caseData.typeName == "void" {
			errMsg := fmt.Sprintf("Returns void - switch expressions must return values")
			p.recordErrorAtLine(errMsg, caseData.line)
		} else if firstType != "unknown" && caseData.typeName != "unknown" && firstType != caseData.typeName {
			// Allow int to float promotion
			if !((firstType == "float" && caseData.typeName == "int") || (firstType == "int" && caseData.typeName == "float")) {
				errMsg := fmt.Sprintf("Returns type '%s' but other cases return '%s' - all cases must return the same type", caseData.typeName, firstType)
				p.recordErrorAtLine(errMsg, caseData.line)
			}
		}
	}
}

// parseSwitchCaseExpression parses a switch case body, supporting tuple expressions
func (p *Parser) parseSwitchCaseExpression() *ASTNode {
	// Parse first expression
	firstExpr := p.parseExpression()

	// Check if there's a comma (tuple expression)
	if p.current().Type == TOKEN_COMMA {
		// This is a tuple expression
		tupleNode := p.newNode(ASTNode{
			Type:     NODE_BLOCK, // Use BLOCK to hold multiple expressions
			Children: []*ASTNode{firstExpr},
		})

		for p.current().Type == TOKEN_COMMA {
			p.advance() // consume comma

			// Check for newline (end of case) or other terminators
			if p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_DEDENT ||
				p.current().Type == TOKEN_ON || p.current().Type == TOKEN_END ||
				(p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "_") {
				break
			}

			expr := p.parseExpression()
			tupleNode.Children = append(tupleNode.Children, expr)
		}

		return tupleNode
	}

	return firstExpr
}

// parseSwitchCaseBlock parses a multi-line switch case body
func (p *Parser) parseSwitchCaseBlock(startLine int) *ASTNode {
	block := p.newNode(ASTNode{Type: NODE_BLOCK, Line: startLine})

	const maxIterations = 10000
	iterations := 0

	for {
		iterations++
		if iterations > maxIterations {
			errMsg := fmt.Sprintf("Parser safety limit reached while parsing switch case at line %d", startLine)
			if p.LintMode {
				p.recordError(errMsg)
			} else {
				panic(errMsg)
			}
			break
		}

		// Check for end of case body
		if p.current().Type == TOKEN_DEDENT || p.current().Type == TOKEN_ON ||
			(p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "_") ||
			p.current().Type == TOKEN_END || p.current().Type == TOKEN_EOF {
			break
		}

		// Skip newlines and indents (indentation is cosmetic in switch bodies)
		if p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT {
			p.advance()
			continue
		}

		// Parse statement and guarantee forward progress on malformed input.
		oldPos := p.pos
		stmt := p.parseStatement()
		if stmt != nil {
			block.Children = append(block.Children, stmt)
		}
		if p.pos == oldPos && p.current().Type != TOKEN_EOF {
			p.advance()
		}
	}

	// Don't consume dedent here - let main switch loop handle it
	return block
}

// inferSwitchReturnType infers the return type of a switch statement from its cases
func (p *Parser) inferSwitchReturnType(switchStmt *ASTNode) string {
	if switchStmt == nil || len(switchStmt.Children) < 2 {
		return "unknown"
	}

	// Get the type of the first case
	for i := 1; i < len(switchStmt.Children); i++ {
		caseNode := switchStmt.Children[i]
		if caseNode.Type != NODE_SWITCH_CASE || len(caseNode.Children) < 2 {
			continue
		}

		body := caseNode.Children[len(caseNode.Children)-1]
		bodyType := p.inferCaseBodyType(body)
		if bodyType != "unknown" && bodyType != "void" {
			return bodyType
		}
	}

	return "unknown"
}

// inferCaseBodyType infers the type returned by a case body
func (p *Parser) inferCaseBodyType(body *ASTNode) string {
	if body == nil {
		return "unknown"
	}

	switch body.Type {
	case NODE_BLOCK:
		// For multi-line blocks, infer from last statement
		if len(body.Children) == 0 {
			return "void"
		}
		// Check if all statements are void (like multiple prints)
		allVoid := true
		for _, stmt := range body.Children {
			stmtType := p.inferCaseBodyType(stmt)
			if stmtType != "void" {
				allVoid = false
				break
			}
		}
		if allVoid {
			return "void"
		}
		// Return type of last statement
		return p.inferCaseBodyType(body.Children[len(body.Children)-1])
	case NODE_CALL:
		// Check for built-in functions that return void
		if body.Value == "print" || body.Value == "ahoy" {
			return "void"
		}
		// Check if it's a known function
		if funcSig, ok := p.functions[body.Value]; ok {
			if len(funcSig.ReturnTypes) == 0 {
				return "void"
			}
			if len(funcSig.ReturnTypes) > 0 {
				return funcSig.ReturnTypes[0]
			}
		}
		return p.inferType(body)
	case NODE_SWITCH_STATEMENT:
		// For nested switches, infer the return type from its cases
		return p.inferSwitchReturnType(body)
	case NODE_IF_STATEMENT, NODE_WHILE_LOOP, NODE_FOR_LOOP:
		// These statements don't return values
		return "void"
	default:
		return p.inferType(body)
	}
}

// `:` never opens a loop block: only `do` does. Records the error but
// consumes the colon so the body still parses and only one diagnostic fires.
func (p *Parser) loopColonError() {
	if !p.LintMode {
		panic(fmt.Sprintf("`:` does not open a loop block; write `do` instead (line %d)", p.current().Line))
	}
	p.recordError("`:` does not open a loop block; write `do` instead")
}

// elseWordError: `else` opens its block directly. `else then` and `else:`
// were removed; there is one way to write it, not three.
func (p *Parser) elseWordError() {
	if !p.LintMode {
		panic(fmt.Sprintf("`else` takes no `then` or `:`; write `else` and the block instead (line %d)", p.current().Line))
	}
	p.recordError("`else` takes no `then` or `:`; write `else` and the block instead")
}

func (p *Parser) parseLoop() *ASTNode {
	startLine := p.current().Line
	p.expect(TOKEN_LOOP)

	var loopVar *Token = nil

	// Check for optional loop variable: loop i ...
	if p.current().Type == TOKEN_IDENTIFIER {
		ident := p.current()
		loopVar = &ident
		p.advance()
	}

	// Now check what follows
	if p.current().Type == TOKEN_ASSIGN && loopVar == nil {
		// Bare `loop:` was removed: an infinite loop says so explicitly.
		if !p.LintMode {
			panic(fmt.Sprintf("bare `loop:` was removed; write `loop while true do` for an infinite loop (line %d)", p.current().Line))
		}
		p.recordError("bare `loop:` was removed; write `loop while true do` for an infinite loop")
		return p.newNode(ASTNode{Type: NODE_FOR_COUNT_LOOP, Value: "0", Children: []*ASTNode{}})
	}
	if p.current().Type == TOKEN_ASSIGN && loopVar != nil {
		// New syntax: loop i:start ...
		p.advance() // consume ':'
		// A colon with no start value (`loop i:`) was removed: a counter
		// loop that never ends says `loop i do` (counter starts at 0).
		// Recover as exactly that, so only one diagnostic fires.
		if p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_END || p.current().Type == TOKEN_EOF {
			if !p.LintMode {
				panic(fmt.Sprintf("`loop i:` was removed; write `loop i do` instead (line %d)", p.current().Line))
			}
			p.recordError("`loop i:` was removed; write `loop i do` instead")
			for p.current().Type == TOKEN_NEWLINE {
				p.advance()
			}
			p.skipWhitespace()
			p.blockDepth++
			body := p.parseBlockUntilEnd("loop", startLine)
			loopVarNode := p.newNode(ASTNode{
				Type:   NODE_IDENTIFIER,
				Value:  loopVar.Value,
				Line:   loopVar.Line,
				Column: loopVar.Column,
			})
			zeroNode := p.newNode(ASTNode{Type: NODE_NUMBER, Value: "0"})
			return p.newNode(ASTNode{
				Type:     NODE_FOR_COUNT_LOOP,
				Value:    loopVar.Value,
				Children: []*ASTNode{loopVarNode, zeroNode, body},
				Line:     startLine,
			})
		}
		startExpr := p.parseExpression()

		if p.current().Type == TOKEN_TO {
			// loop i:start to end [step s]
			p.advance() // consume 'to'
			endExpr := p.parseExpression()
			var stepExpr *ASTNode
			if p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "step" {
				p.advance()
				if p.current().Type == TOKEN_ASSIGN {
					p.advance() // consume ':'
				} else {
					if !p.LintMode {
						panic(fmt.Sprintf("`step N` was removed; write `step:N` (line %d)", p.current().Line))
					}
					p.recordError("`step N` was removed; write `step:N`")
				}
				stepExpr = p.parseExpression()
			}

			// Only accept 'do'
			if p.current().Type == TOKEN_DO {
				p.advance()
			} else {
				if !p.LintMode {
					panic(fmt.Sprintf("Expected 'do' after loop range at line %d", p.current().Line))
				}
				p.recordError("Expected 'do' after loop range")
			}

			// Register loop variable in scope
			if loopVar != nil {
				loopScope := make(map[string]string)
				loopScope[loopVar.Value] = "int"
				p.loopVarScopes = append(p.loopVarScopes, loopScope)
			}

			// Both inline and multiline now require $ to close
			// Skip optional newlines after do/colon
			for p.current().Type == TOKEN_NEWLINE {
				p.advance()
			}

			p.skipWhitespace()
			p.blockDepth++ // Opening a block (inline or multiline)
			body := p.parseBlockUntilEnd("loop", startLine)

			// Pop loop variable scope
			if loopVar != nil && len(p.loopVarScopes) > 0 {
				p.loopVarScopes = p.loopVarScopes[:len(p.loopVarScopes)-1]
			}

			loopVarNode := p.newNode(ASTNode{
				Type:   NODE_IDENTIFIER,
				Value:  loopVar.Value,
				Line:   loopVar.Line,
				Column: loopVar.Column,
			})
			children := []*ASTNode{loopVarNode, startExpr, endExpr, body}
			if stepExpr != nil {
				children = append(children, stepExpr)
			}
			return p.newNode(ASTNode{
				Type:     NODE_FOR_RANGE_LOOP,
				Children: children,
				Line:     startLine,
			})
		} else if p.current().Type == TOKEN_TILL {
			// `till` was removed: condition loops are `loop until COND do` or `loop while COND do`.
			if !p.LintMode {
				panic(fmt.Sprintf("`till` was removed; write `loop until COND do` or `loop while COND do` instead (line %d)", p.current().Line))
			}
			p.recordError("`till` was removed; write `loop until COND do` or `loop while COND do` instead")
			return p.newNode(ASTNode{Type: NODE_WHILE_LOOP, Children: []*ASTNode{}})
		} else if p.current().Type == TOKEN_WHILE || p.current().Type == TOKEN_UNTIL {
			// loop i:start while condition / loop i:start until condition
			// (until runs till the condition holds: desugared to while-not).
			isUntil := p.current().Type == TOKEN_UNTIL
			p.advance() // consume 'while' / 'until'
			condition := p.parseConditionExpression()
			if isUntil {
				condition = p.newNode(ASTNode{Type: NODE_UNARY_OP, Value: "not", Children: []*ASTNode{condition}})
			}

			// Only accept 'do'
			if p.current().Type == TOKEN_DO {
				p.advance()
			} else {
				if !p.LintMode {
					panic(fmt.Sprintf("Expected 'do' after loop condition at line %d", p.current().Line))
				}
				p.recordError("Expected 'do' after loop condition")
			}

			// Register loop variable in scope
			if loopVar != nil {
				loopScope := make(map[string]string)
				loopScope[loopVar.Value] = "int"
				p.loopVarScopes = append(p.loopVarScopes, loopScope)
			}

			// Both inline and multiline now require $ to close
			// Skip optional newlines after do/colon
			for p.current().Type == TOKEN_NEWLINE {
				p.advance()
			}

			p.skipWhitespace()
			p.blockDepth++ // Opening a block (inline or multiline)
			body := p.parseBlockUntilEnd("loop", startLine)

			// Pop loop variable scope
			if loopVar != nil && len(p.loopVarScopes) > 0 {
				p.loopVarScopes = p.loopVarScopes[:len(p.loopVarScopes)-1]
			}

			loopVarNode := p.newNode(ASTNode{
				Type:   NODE_IDENTIFIER,
				Value:  loopVar.Value,
				Line:   loopVar.Line,
				Column: loopVar.Column,
			})
			return p.newNode(ASTNode{
				Type:     NODE_WHILE_LOOP,
				Children: []*ASTNode{loopVarNode, startExpr, condition, body},
				Line:     startLine,
			})
		} else if p.current().Type == TOKEN_DO {
			// `loop i:start do` was removed: an infinite loop says
			// `loop i:start while true do`.
			if !p.LintMode {
				panic(fmt.Sprintf("`loop %s:START do` was removed; write `loop %s:START while true do` for an infinite loop (line %d)", loopVar.Value, loopVar.Value, p.current().Line))
			}
			p.recordError(fmt.Sprintf("`loop %s:START do` was removed; write `loop %s:START while true do` for an infinite loop", loopVar.Value, loopVar.Value))
			p.advance() // consume 'do'

			// Both inline and multiline now require $ to close
			for p.current().Type == TOKEN_NEWLINE {
				p.advance()
			}
			p.skipWhitespace()
			p.blockDepth++
			body := p.parseBlockUntilEnd("loop", startLine)

			loopVarNode := p.newNode(ASTNode{
				Type:   NODE_IDENTIFIER,
				Value:  loopVar.Value,
				Line:   loopVar.Line,
				Column: loopVar.Column,
			})
			trueNode := p.newNode(ASTNode{Type: NODE_BOOLEAN, Value: "true", Line: startLine})
			return p.newNode(ASTNode{
				Type:     NODE_WHILE_LOOP,
				Children: []*ASTNode{loopVarNode, startExpr, trueNode, body},
				Line:     startLine,
			})
		} else if p.current().Type == TOKEN_ASSIGN {
			// `loop i:start:` was removed: a counter loop that never ends
			// says `loop i:START while true do` with an explicit start.
			if !p.LintMode {
				panic(fmt.Sprintf("`loop i:start:` was removed; write `loop i:START while true do` instead (line %d)", p.current().Line))
			}
			p.recordError("`loop i:start:` was removed; write `loop i:START while true do` instead")
			p.advance() // consume ':' so the body still parses

			// Both inline and multiline now require $ to close
			// Skip optional newlines after second colon
			for p.current().Type == TOKEN_NEWLINE {
				p.advance()
			}

			p.skipWhitespace()
			p.blockDepth++ // Opening a block (inline or multiline)
			body := p.parseBlockUntilEnd("loop", startLine)

			loopVarNode := p.newNode(ASTNode{Type: NODE_IDENTIFIER, Value: loopVar.Value})
			return p.newNode(ASTNode{
				Type:     NODE_FOR_COUNT_LOOP,
				Value:    loopVar.Value,
				Children: []*ASTNode{loopVarNode, startExpr, body},
			})
		} else {
			if !p.LintMode {
				panic(fmt.Sprintf("Expected 'to' or 'while' after loop variable initialization at line %d", p.current().Line))
			}
			p.recordError("Expected 'to' or 'while' after loop variable initialization")
			return p.newNode(ASTNode{Type: NODE_WHILE_LOOP, Children: []*ASTNode{}})
		}
	} else if p.current().Type == TOKEN_TO && loopVar != nil {
		// `loop i to` without a start was removed: say `loop i:0 to`
		// (ranges are 0-based: start-inclusive, end-exclusive). Recovers
		// as exactly that, so only one diagnostic fires.
		if !p.LintMode {
			panic(fmt.Sprintf("`loop i to` needs an explicit start; write `loop i:0 to` instead (line %d)", p.current().Line))
		}
		p.recordError("`loop i to` needs an explicit start; write `loop i:0 to` instead")
		p.advance() // consume 'to'
		endExpr := p.parseExpression()
		var stepExpr *ASTNode
		if p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "step" {
			p.advance()
			if p.current().Type == TOKEN_ASSIGN {
				p.advance() // consume ':'
			} else {
				if !p.LintMode {
					panic(fmt.Sprintf("`step N` was removed; write `step:N` (line %d)", p.current().Line))
				}
				p.recordError("`step N` was removed; write `step:N`")
			}
			stepExpr = p.parseExpression()
		}

		// Only accept 'do'
		if p.current().Type == TOKEN_DO {
			p.advance()
		} else if p.current().Type == TOKEN_ASSIGN {
			p.loopColonError()
			p.advance()
		} else {
			if !p.LintMode {
				panic(fmt.Sprintf("Expected 'do' after loop range at line %d", p.current().Line))
			}
			p.recordError("Expected 'do' after loop range")
		}

		// Both inline and multiline now require $ to close
		for p.current().Type == TOKEN_NEWLINE {
			p.advance()
		}
		p.skipWhitespace()
		p.blockDepth++
		body := p.parseBlockUntilEnd("loop", startLine)

		loopVarNode := p.newNode(ASTNode{Type: NODE_IDENTIFIER, Value: loopVar.Value})
		zeroNode := p.newNode(ASTNode{Type: NODE_NUMBER, Value: "0"})
		children := []*ASTNode{loopVarNode, zeroNode, endExpr, body}
		if stepExpr != nil {
			children = append(children, stepExpr)
		}
		return p.newNode(ASTNode{
			Type:     NODE_FOR_RANGE_LOOP,
			Children: children,
		})
	} else if p.current().Type == TOKEN_TO && loopVar == nil {
		// loop to end (no variable, starts at 0)
		p.advance() // consume 'to'
		endExpr := p.parseExpression()

		// Only accept 'do'
		if p.current().Type == TOKEN_DO {
			p.advance()
		} else if p.current().Type == TOKEN_ASSIGN {
			p.loopColonError()
			p.advance()
		} else {
			if !p.LintMode {
				panic(fmt.Sprintf("Expected 'do' after loop range at line %d", p.current().Line))
			}
			p.recordError("Expected 'do' after loop range")
		}

		// Both inline and multiline now require $ to close
		for p.current().Type == TOKEN_NEWLINE {
			p.advance()
		}
		p.skipWhitespace()
		p.blockDepth++
		body := p.parseBlockUntilEnd("loop", startLine)

		// Create anonymous loop variable "_loop_i"
		loopVarNode := p.newNode(ASTNode{Type: NODE_IDENTIFIER, Value: "_loop_counter"})
		zeroNode := p.newNode(ASTNode{Type: NODE_NUMBER, Value: "0"})
		return p.newNode(ASTNode{
			Type:     NODE_FOR_RANGE_LOOP,
			Children: []*ASTNode{loopVarNode, zeroNode, endExpr, body},
		})
	} else if p.current().Type == TOKEN_TILL {
		// `till` was removed: condition loops are `loop until COND do` or `loop while COND do`.
		if !p.LintMode {
			panic(fmt.Sprintf("`till` was removed; write `loop until COND do` or `loop while COND do` instead (line %d)", p.current().Line))
		}
		p.recordError("`till` was removed; write `loop until COND do` or `loop while COND do` instead")
		return p.newNode(ASTNode{Type: NODE_WHILE_LOOP, Children: []*ASTNode{}})
	} else if p.current().Type == TOKEN_WHILE || p.current().Type == TOKEN_UNTIL {
		// loop [i] while condition / loop [i] until condition
		// (until runs till the condition holds: desugared to while-not).
		// (`loop i while` without a start was removed: say `loop i:0 while`.)
		isUntil := p.current().Type == TOKEN_UNTIL
		if loopVar != nil {
			if !p.LintMode {
				panic(fmt.Sprintf("`loop i while` needs an explicit start; write `loop i:0 while` instead (line %d)", p.current().Line))
			}
			p.recordError("`loop i while` needs an explicit start; write `loop i:0 while` instead")
		}
		p.advance() // consume 'while' / 'until'
		condition := p.parseConditionExpression()
		if isUntil {
			condition = p.newNode(ASTNode{Type: NODE_UNARY_OP, Value: "not", Children: []*ASTNode{condition}})
		}

		// Only accept 'do'
		if p.current().Type == TOKEN_DO {
			p.advance()
		} else if p.current().Type == TOKEN_ASSIGN {
			p.loopColonError()
			p.advance()
		} else {
			if !p.LintMode {
				panic(fmt.Sprintf("Expected 'do' after loop condition at line %d", p.current().Line))
			}
			p.recordError("Expected 'do' after loop condition")
		}

		// Both inline and multiline now require $ to close
		for p.current().Type == TOKEN_NEWLINE {
			p.advance()
		}
		p.skipWhitespace()
		p.blockDepth++
		body := p.parseBlockUntilEnd("loop", startLine)

		if loopVar != nil {
			// loop i while/until condition - i is initialized to 0 locally
			loopVarNode := p.newNode(ASTNode{
				Type:   NODE_IDENTIFIER,
				Value:  loopVar.Value,
				Line:   loopVar.Line,
				Column: loopVar.Column,
			})
			zeroNode := p.newNode(ASTNode{Type: NODE_NUMBER, Value: "0"})
			return p.newNode(ASTNode{
				Type:     NODE_WHILE_LOOP,
				Children: []*ASTNode{loopVarNode, zeroNode, condition, body},
				Line:     startLine,
			})
		} else {
			// loop while/until condition - no local var, check outer scope in linting
			return p.newNode(ASTNode{
				Type:     NODE_WHILE_LOOP,
				Children: []*ASTNode{condition, body},
			})
		}
	} else if p.current().Type == TOKEN_IN {
		// loop element in array OR loop key,value in dict
		if loopVar == nil {
			if !p.LintMode {
				panic(fmt.Sprintf("Expected loop variable before 'in' at line %d", p.current().Line))
			}
			p.recordError("Expected loop variable before 'in'")
			return p.newNode(ASTNode{Type: NODE_WHILE_LOOP, Children: []*ASTNode{}})
		}

		p.advance() // consume 'in'

		// Check if we need to go back and parse key,value
		// Actually, we need to handle this differently - check if there was a comma after first identifier
		// For now, simple case: loop element in array
		collectionExpr := p.parseExpression()

		// Only accept 'do'
		if p.current().Type == TOKEN_DO {
			p.advance()
		} else if p.current().Type == TOKEN_ASSIGN {
			p.loopColonError()
			p.advance()
		} else {
			if !p.LintMode {
				panic(fmt.Sprintf("Expected 'do' after 'in' expression at line %d", p.current().Line))
			}
			p.recordError("Expected 'do' after 'in' expression")
		}

		// Infer element type from collection
		loopScope := make(map[string]string)
		collectionType := p.inferType(collectionExpr)

		// If it's an array type like "array[string]", extract the element type
		if strings.HasPrefix(collectionType, "array[") && strings.HasSuffix(collectionType, "]") {
			elementType := collectionType[6 : len(collectionType)-1] // Extract type between [ and ]
			loopScope[loopVar.Value] = elementType
		} else {
			// Default to unknown for non-typed arrays or other collections
			loopScope[loopVar.Value] = "unknown"
		}
		p.loopVarScopes = append(p.loopVarScopes, loopScope)

		// Both inline and multiline now require $ to close
		for p.current().Type == TOKEN_NEWLINE {
			p.advance()
		}
		p.skipWhitespace()
		p.blockDepth++
		body := p.parseBlockUntilEnd("loop", startLine)

		// Pop loop variable scope
		if len(p.loopVarScopes) > 0 {
			p.loopVarScopes = p.loopVarScopes[:len(p.loopVarScopes)-1]
		}

		elementNode := p.newNode(ASTNode{
			Type:   NODE_IDENTIFIER,
			Value:  loopVar.Value,
			Line:   loopVar.Line,
			Column: loopVar.Column,
		})
		return p.newNode(ASTNode{
			Type:     NODE_FOR_IN_ARRAY_LOOP,
			Children: []*ASTNode{elementNode, collectionExpr, body},
			Line:     startLine,
		})
	} else if loopVar != nil && p.current().Type == TOKEN_COMMA {
		// loop key,value in dict
		p.advance() // consume ','
		secondIdent := p.expect(TOKEN_IDENTIFIER)
		p.expect(TOKEN_IN)
		dictExpr := p.parseExpression()

		// Only accept 'do'
		if p.current().Type == TOKEN_DO {
			p.advance()
		} else if p.current().Type == TOKEN_ASSIGN {
			p.loopColonError()
			p.advance()
		} else {
			if !p.LintMode {
				panic(fmt.Sprintf("Expected 'do' after 'in' expression at line %d", p.current().Line))
			}
			p.recordError("Expected 'do' after 'in' expression")
		}

		// Both inline and multiline now require $ to close
		for p.current().Type == TOKEN_NEWLINE {
			p.advance()
		}
		p.skipWhitespace()
		p.blockDepth++
		body := p.parseBlockUntilEnd("loop", startLine)

		keyNode := p.newNode(ASTNode{
			Type:   NODE_IDENTIFIER,
			Value:  loopVar.Value,
			Line:   loopVar.Line,
			Column: loopVar.Column,
		})
		valueNode := p.newNode(ASTNode{
			Type:   NODE_IDENTIFIER,
			Value:  secondIdent.Value,
			Line:   secondIdent.Line,
			Column: secondIdent.Column,
		})
		return p.newNode(ASTNode{
			Type:     NODE_FOR_IN_DICT_LOOP,
			Children: []*ASTNode{keyNode, valueNode, dictExpr, body},
			Line:     startLine,
		})
	} else if p.current().Type == TOKEN_DO {
		// Unconditional loops were removed: the one way to write an
		// infinite loop is `loop while true do` (optionally counted:
		// `loop i:0 while true do`).
		if loopVar != nil {
			if !p.LintMode {
				panic(fmt.Sprintf("`loop %s do` was removed; write `loop %s:0 while true do` for an infinite loop (line %d)", loopVar.Value, loopVar.Value, p.current().Line))
			}
			p.recordError(fmt.Sprintf("`loop %s do` was removed; write `loop %s:0 while true do` for an infinite loop", loopVar.Value, loopVar.Value))
		} else {
			if !p.LintMode {
				panic(fmt.Sprintf("bare `loop do` was removed; write `loop while true do` for an infinite loop (line %d)", p.current().Line))
			}
			p.recordError("bare `loop do` was removed; write `loop while true do` for an infinite loop")
		}
		p.advance() // consume 'do'

		// Both inline and multiline now require $ to close
		for p.current().Type == TOKEN_NEWLINE {
			p.advance()
		}
		p.skipWhitespace()
		p.blockDepth++
		body := p.parseBlockUntilEnd("loop", startLine)

		trueNode := p.newNode(ASTNode{Type: NODE_BOOLEAN, Value: "true", Line: startLine})
		if loopVar != nil {
			loopVarNode := p.newNode(ASTNode{
				Type:   NODE_IDENTIFIER,
				Value:  loopVar.Value,
				Line:   loopVar.Line,
				Column: loopVar.Column,
			})
			zeroNode := p.newNode(ASTNode{Type: NODE_NUMBER, Value: "0"})
			return p.newNode(ASTNode{
				Type:     NODE_WHILE_LOOP,
				Children: []*ASTNode{loopVarNode, zeroNode, trueNode, body},
				Line:     startLine,
			})
		}
		return p.newNode(ASTNode{
			Type:     NODE_WHILE_LOOP,
			Children: []*ASTNode{trueNode, body},
			Line:     startLine,
		})
	} else {
		// `loop true do` was never the way to write an infinite loop.
		if p.current().Type == TOKEN_TRUE {
			if !p.LintMode {
				panic(fmt.Sprintf("`loop true do` is not valid; write `loop while true do` for an infinite loop (line %d)", p.current().Line))
			}
			p.recordError("`loop true do` is not valid; write `loop while true do` for an infinite loop")
			return p.newNode(ASTNode{Type: NODE_WHILE_LOOP, Children: []*ASTNode{}})
		}
		// Unexpected token
		if !p.LintMode {
			panic(fmt.Sprintf("Expected 'to', 'while', 'in' or ':' after loop%s at line %d",
				func() string {
					if loopVar != nil {
						return " " + loopVar.Value
					} else {
						return ""
					}
				}(),
				p.current().Line))
		}
		p.recordError("Expected 'to', 'while', 'in' or ':' after loop")
		return p.newNode(ASTNode{Type: NODE_WHILE_LOOP, Children: []*ASTNode{}})
	}
}

// whenFlagName returns the -D flag spelled by a legacy `when NAME` /
// `when not NAME` condition, or "" when the condition is a real expression.
// Keeping this separate from the condition AST lets codegen preserve #ifdef
// for flags (needed by cross-compilation) and fold expressions separately.
func whenFlagName(expr *ASTNode) string {
	if expr == nil {
		return ""
	}
	switch expr.Type {
	case NODE_IDENTIFIER:
		return expr.Value
	case NODE_UNARY_OP:
		if expr.Value == "not" && len(expr.Children) == 1 {
			if inner := whenFlagName(expr.Children[0]); inner != "" {
				return "!" + inner
			}
		}
	}
	return ""
}

func (p *Parser) parseWhenStatement() *ASTNode {
	startLine := p.current().Line
	whenIndent := p.current().Indent
	p.expect(TOKEN_WHEN)

	arms := make([]*WhenArm, 0, 1)
	var elseBody *ASTNode
	// Compile-time arms are mutually exclusive: declarations made in one arm
	// must not look like redeclarations in the next. Each arm parses against
	// the pre-#if snapshot, and the union of all arms' declarations is
	// restored afterwards so references after the block resolve.
	whenBase := p.captureWhenState()
	whenUnion := p.captureWhenState()

	for {
		negated := false
		if p.current().Type == TOKEN_NOT {
			negated = true
			p.advance()
		}
		condExpr := p.parseConditionExpression()
		if negated {
			condExpr = p.newNode(ASTNode{Type: NODE_UNARY_OP, Value: "not", Children: []*ASTNode{condExpr}})
		}
		condValue := whenFlagName(condExpr)
		if p.current().Type == TOKEN_THEN || p.current().Type == TOKEN_DO {
			p.advance()
		} else {
			errMsg := fmt.Sprintf("Expected 'then' in #if statement, got %s at line %d:%d",
				tokenTypeName(p.current().Type), p.current().Line, p.current().Column)
			if p.LintMode {
				p.recordError(errMsg)
			} else {
				panic(errMsg)
			}
		}

		for p.current().Type == TOKEN_NEWLINE {
			p.advance()
		}
		p.skipWhitespace()
		p.blockDepth++
		savedConstructIndent := p.constructIndent
		p.constructIndent = whenIndent
		p.restoreWhenState(whenBase)
		body := p.parseBlockUntilEnd("#if", startLine)
		p.constructIndent = savedConstructIndent
		whenUnion.mergeWhenDelta(whenBase, p.captureWhenState())
		arms = append(arms, &WhenArm{Condition: condExpr, Flag: condValue, Body: body})

		for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_DEDENT || p.current().Type == TOKEN_SEMICOLON {
			p.advance()
		}

		if p.current().Type == TOKEN_ELIF && p.current().Indent == whenIndent {
			p.advance()
			continue
		}
		if p.current().Type == TOKEN_ELSE && p.current().Indent == whenIndent {
			p.advance()
			if p.current().Type == TOKEN_ASSIGN || p.current().Type == TOKEN_THEN {
				p.elseWordError()
				p.advance()
			}
			for p.current().Type == TOKEN_NEWLINE {
				p.advance()
			}
			p.skipWhitespace()
			p.blockDepth++
			p.restoreWhenState(whenBase)
			elseBody = p.parseBlockUntilEnd("else", startLine)
			whenUnion.mergeWhenDelta(whenBase, p.captureWhenState())
			break
		}

		break
	}

	p.restoreWhenState(whenUnion)
	children := make([]*ASTNode, 0, len(arms)+1)
	for _, arm := range arms {
		children = append(children, arm.Body)
	}
	if elseBody != nil {
		children = append(children, elseBody)
	}
	whenStmt := p.newNode(ASTNode{Type: NODE_WHEN_STATEMENT, Value: arms[0].Flag, Children: children})
	whenStmt.SetCondition(arms[0].Condition)
	whenStmt.SetWhenArms(arms)
	whenStmt.SetElseBody(elseBody)
	return whenStmt
}

// ahoyIsPrintCall distinguishes the original print shorthand from the
// concurrency keyword. Both spellings are kept, because `ahoy(...)` and
// `ahoy ("text")` are all over existing Ahoy code:
//
//	ahoy("hi")          print (literal inside the paren)
//	ahoy ("hi")         print
//	ahoy (message)      print
//	ahoy (obj.field)    print
//	ahoy f(1)           spawn f(1) on a worker
//	ahoy(f(1))          spawn (the paren wraps the call)
//	ahoy (f(1))         spawn, parenthesised call
//	ahoy obj.method()   spawn (method calls are rejected later with a clear
//	                    diagnostic; keeping them out of the print path avoids
//	                    a confusing "expected value" print error)
func (p *Parser) ahoyIsPrintCall() bool {
	lp := p.peek(1)
	if lp.Type != TOKEN_LPAREN {
		return false
	}
	inside := p.peek(2)
	switch inside.Type {
	case TOKEN_IDENTIFIER:
		after := p.peek(3)
		if after.Type == TOKEN_LPAREN {
			return false // ahoy (f(...)) -> spawn
		}
		if after.Type == TOKEN_DOT {
			// Field access prints; a method call (including a chained one,
			// obj.a.method(...)) spawns.
			for off := 3; ; off += 2 {
				switch p.peek(off).Type {
				case TOKEN_LPAREN:
					return false
				case TOKEN_DOT:
					continue
				default:
					return true
				}
			}
		}
		return true
	}
	// Literals, parenthesised expressions, unary operators: the old print
	// shorthand.
	return true
}

func (p *Parser) parseAhoyStatement() *ASTNode {
	if p.ahoyIsPrintCall() {
		msg := "`ahoy(...)` print shorthand was removed; use `print(...)` instead"
		if !p.LintMode {
			panic(msg)
		}
		p.recordErrorFix(msg, p.tokenReplaceFix(4, "print", "Use print(...)"))
		p.expect(TOKEN_AHOY)
		return p.parsePrintLikeCall("print")
	}
	return p.parseAhoySpawnNode()
}

// parseAhoySpawnNode parses `ahoy f(args)` without the print ambiguity. It is
// used both for spawn statements and for result declarations (`r: ahoy f()`).
func (p *Parser) parseAhoySpawnNode() *ASTNode {
	ahoyToken := p.current()
	p.expect(TOKEN_AHOY)

	// `ahoy (f(...))` is accepted as a parenthesised spawn target.
	outerParen := false
	if p.current().Type == TOKEN_LPAREN {
		outerParen = true
		p.advance()
	}

	var call *ASTNode
	switch {
	case p.current().Type == TOKEN_IDENTIFIER && p.peek(1).Type == TOKEN_LPAREN:
		call = p.parsePrimaryExpression()
	case p.current().Type == TOKEN_IDENTIFIER && p.peek(1).Type == TOKEN_DOT:
		call = p.parsePrimaryExpression()
	default:
		if p.LintMode {
			p.recordError("'ahoy' starts a task and needs a call: ahoy f(args); use print(...) to print")
		} else {
			panic(fmt.Sprintf("'ahoy' starts a task and needs a call: ahoy f(args); use print(...) to print at line %d", ahoyToken.Line))
		}
	}

	if outerParen {
		if p.current().Type == TOKEN_RPAREN {
			p.advance()
		} else if p.LintMode {
			p.recordError("expected ')' to close parenthesised ahoy spawn")
		}
	}

	if call == nil {
		return p.newNode(ASTNode{Type: NODE_SPAWN, Line: ahoyToken.Line})
	}
	if call.Type != NODE_CALL && call.Type != NODE_METHOD_CALL {
		if p.LintMode {
			p.recordErrorAtLine("'ahoy' spawn target must be a function call: ahoy f(args)", ahoyToken.Line)
		} else {
			panic(fmt.Sprintf("'ahoy' spawn target must be a function call at line %d", ahoyToken.Line))
		}
	}

	return p.newNode(ASTNode{
		Type:     NODE_SPAWN,
		Value:    call.Value,
		Line:     ahoyToken.Line,
		Column:   ahoyToken.Column,
		Children: []*ASTNode{call},
	})
}

// parseDeclarationValue allows a spawn as a declaration's value:
//
//	r: ahoy f(args)
//
// The result is written by the task and read after an implicit join.
func (p *Parser) parseDeclarationValue() *ASTNode {
	if p.current().Type == TOKEN_AHOY {
		return p.parseAhoySpawnNode()
	}
	return p.parseExpression()
}

func (p *Parser) parsePrintStatement() *ASTNode {
	p.expect(TOKEN_PRINT)
	return p.parsePrintLikeCall("print")
}

func (p *Parser) parseLogStatement() *ASTNode {
	p.expect(TOKEN_LOG)
	return p.parsePrintLikeCall("log")
}

func (p *Parser) parsePanicStatement() *ASTNode {
	p.expect(TOKEN_PANIC)
	return p.parsePrintLikeCall("panic")
}
func (p *Parser) parsePrintLikeCall(name string) *ASTNode {
	// print/ahoy/log/panic all use call parens now: print(x, y).
	line := p.current().Line
	p.expect(TOKEN_LPAREN)

	call := p.newNode(ASTNode{
		Type:  NODE_CALL,
		Value: name,
		Line:  line,
	})

	p.inFunctionCall++

	p.skipSignatureWhitespace()
	for p.current().Type != TOKEN_RPAREN && p.current().Type != TOKEN_EOF {
		p.skipSignatureWhitespace()
		if p.current().Type == TOKEN_RPAREN || p.current().Type == TOKEN_EOF {
			break
		}
		arg := p.parseCallArgument()
		call.Children = append(call.Children, arg)
		p.skipSignatureWhitespace()
		if p.current().Type == TOKEN_COMMA {
			p.advance()
			continue
		}
		break
	}
	p.skipSignatureWhitespace()
	if p.current().Type == TOKEN_RPAREN {
		p.advance()
	}

	p.inFunctionCall--
	return call
}

func (p *Parser) parseReturnStatement() *ASTNode {
	returnToken := p.expect(TOKEN_RETURN)
	line := returnToken.Line

	ret := p.newNode(ASTNode{Type: NODE_RETURN_STATEMENT, Line: line})

	// Parse return values (a `$` right after `return` is a bare return,
	// the same as a newline there: one-line `if x then return $` bodies).
	returnValues := []*ASTNode{}
	if p.current().Type != TOKEN_NEWLINE && p.current().Type != TOKEN_END {
		// Parse first expression
		expr := p.parseOrExpression() // Use parseOrExpression to avoid consuming comma as part of expression
		ret.Children = append(ret.Children, expr)
		returnValues = append(returnValues, expr)

		// Parse additional return values (multiple returns). A trailing
		// comma continues the return list onto the next line, so long
		// returns can be wrapped without parentheses.
		for p.current().Type == TOKEN_COMMA {
			p.advance()
			for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
				p.advance()
			}
			if p.current().Type == TOKEN_END || p.current().Type == TOKEN_EOF {
				break // trailing comma with no following value
			}
			expr = p.parseOrExpression()
			ret.Children = append(ret.Children, expr)
			returnValues = append(returnValues, expr)
		}
	}

	// In lint mode, validate return types against function signature
	if p.LintMode {
		// Check for returning the current function (recursion via return)
		for _, returnVal := range returnValues {
			if returnVal.Type == NODE_IDENTIFIER && returnVal.Value == p.currentFunctionName {
				p.Errors = append(p.Errors, ParseError{
					Message: fmt.Sprintf("recursion not allowed: cannot return function '%s' itself; use a loop while condition instead", p.currentFunctionName),
					Line:    line,
					Column:  returnVal.Column,
				})
			}
		}

		expectedRet := p.currentFunctionRet

		// Skip validation if not in a function or return type is "infer"
		if expectedRet == "infer" {
			return ret
		}

		// If currentFunctionRet is empty but we're in a function, treat as void
		// We can tell we're in a function if functionScope is not nil and has entries
		if expectedRet == "" && p.functionScope != nil && len(p.functionScope) > 0 {
			expectedRet = "void"
		}

		// Only validate if we have a return type expectation
		if expectedRet != "" {
			// Parse expected return types
			expectedTypes := []string{}
			if expectedRet == "void" {
				// Expecting no return value
				expectedTypes = []string{}
			} else {
				// Use smart split that handles nested commas in dict<k,v>
				expectedTypes = splitReturnTypes(expectedRet)
			}

			// Get actual return types
			actualTypes := []string{}
			for _, returnVal := range returnValues {
				actualTypes = append(actualTypes, p.inferType(returnVal))
			}

			// Check if counts match
			if len(expectedTypes) != len(actualTypes) {
				if len(expectedTypes) == 0 && len(actualTypes) > 0 {
					typesStr := "[" + strings.Join(actualTypes, ", ") + "]"
					errMsg := fmt.Sprintf("Expected return type void but got multiple return types %s", typesStr)
					p.recordError(errMsg)
				} else if len(expectedTypes) > 0 && len(actualTypes) == 0 {
					errMsg := fmt.Sprintf("Expected return type(s) but got none")
					p.recordError(errMsg)
				} else {
					errMsg := fmt.Sprintf("Expected %d return value(s) but got %d", len(expectedTypes), len(actualTypes))
					p.recordError(errMsg)
				}
			} else {
				// Check each type
				for i := 0; i < len(expectedTypes); i++ {
					if !p.checkTypeCompatibility(expectedTypes[i], actualTypes[i], returnValues[i]) {
						errMsg := fmt.Sprintf("Return type mismatch at position %d: expected %s but got %s",
							i+1, expectedTypes[i], actualTypes[i])
						p.recordError(errMsg)
					}
				}
			}
		}
	}

	return ret
}

func (p *Parser) parseAssertStatement() *ASTNode {
	assertToken := p.expect(TOKEN_ASSERT)

	// Capture the condition's token range so the generated code can report
	// the Ahoy spelling (not the generated C expression) on failure.
	startPos := p.pos

	// Parse the condition expression
	condition := p.parseExpression()
	endPos := p.pos

	return p.newNode(ASTNode{
		Type:       NODE_ASSERT_STATEMENT,
		Line:       assertToken.Line,
		Children:   []*ASTNode{condition},
		SourceText: tokensText(p.tokens[startPos:endPos]),
	})
}

func (p *Parser) parseLabelDeclaration() *ASTNode {
	// Label syntax: my_label: (current token is identifier)
	labelName := p.current().Value
	line := p.current().Line
	p.advance()

	// Expect a colon
	if p.current().Type != TOKEN_ASSIGN || p.current().Value != ":" {
		p.Errors = append(p.Errors, ParseError{
			Message: "expected ':' after label name",
			Line:    line,
			Column:  p.current().Column,
		})
		return p.newNode(ASTNode{Type: NODE_LABEL_DECLARATION, Value: labelName, Line: line})
	}
	p.advance()

	// Skip newline/indent after colon
	for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT {
		p.advance()
	}

	// Parse the block body
	p.blockDepth++
	block := p.newNode(ASTNode{Type: NODE_BLOCK, Line: line})
	for p.current().Type != TOKEN_END && p.current().Type != TOKEN_EOF {
		if p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_SEMICOLON ||
			p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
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

	if p.current().Type == TOKEN_END {
		p.advance() // Consume $
		p.blockDepth--
	}

	return p.newNode(ASTNode{
		Type:     NODE_LABEL_DECLARATION,
		Value:    labelName,
		Line:     line,
		Children: []*ASTNode{block},
	})
}

func (p *Parser) parseDeferStatement() *ASTNode {
	deferToken := p.expect(TOKEN_DEFER)

	// Parse the deferred statement
	// Could be a function call, ahoy statement, print statement, etc.
	var statement *ASTNode
	if p.current().Type == TOKEN_PRINT {
		statement = p.parsePrintStatement()
	} else if p.current().Type == TOKEN_LOG {
		statement = p.parseLogStatement()
	} else if p.current().Type == TOKEN_PANIC {
		statement = p.parsePanicStatement()
	} else if p.current().Type == TOKEN_AHOY {
		statement = p.parseAhoyStatement()
	} else if p.current().Type == TOKEN_UNSAFE {
		// `defer unsafe: free(p)` — the C-cleanup idiom the C converter
		// emits for goto-fail blocks; the deferred unsafe block runs the
		// deliberate release at function exit like any other defer.
		statement = p.parseUnsafeStatement()
	} else {
		statement = p.parseExpression()
	}

	return p.newNode(ASTNode{
		Type:     NODE_DEFER_STATEMENT,
		Line:     deferToken.Line,
		Children: []*ASTNode{statement},
	})
}

// parseCHeadersParallel scans for C header imports and parses them concurrently
func (p *Parser) parseUnsafeStatement() *ASTNode {
	startLine := p.current().Line
	p.expect(TOKEN_UNSAFE)
	// Optional colon: `unsafe:` or bare `unsafe` both open a block.
	if p.current().Type == TOKEN_ASSIGN {
		p.advance()
	}
	// Single-line form: `unsafe: free(x)` (no block, no `$`).
	// Used for one deliberate release; the block form holds several.
	if p.current().Type != TOKEN_NEWLINE && p.current().Type != TOKEN_INDENT && p.current().Type != TOKEN_DEDENT && p.current().Type != TOKEN_EOF {
		stmt := p.parseStatement()
		body := p.newNode(ASTNode{Type: NODE_BLOCK, Line: startLine, Children: []*ASTNode{}})
		if stmt != nil {
			body.Children = append(body.Children, stmt)
		}
		// Consume trailing newline/semicolon so the next statement parses cleanly.
		for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_SEMICOLON {
			p.advance()
		}
		return p.newNode(ASTNode{
			Type:     NODE_UNSAFE_BLOCK,
			Line:     startLine,
			Children: []*ASTNode{body},
		})
	}
	for p.current().Type == TOKEN_NEWLINE {
		p.advance()
	}
	p.skipWhitespace()
	p.blockDepth++
	body := p.parseBlockUntilEnd("unsafe", startLine)
	return p.newNode(ASTNode{
		Type:     NODE_UNSAFE_BLOCK,
		Line:     startLine,
		Children: []*ASTNode{body},
	})
}

func (p *Parser) parseCHeadersParallel() {
	// Save current position
	savedPos := p.pos

	// Collect all C header imports
	var headers []struct{ Path, Namespace string }
	headerLines := make(map[string]int) // path -> line number for error reporting

	for p.current().Type != TOKEN_EOF {
		if p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_SEMICOLON || p.current().Type == TOKEN_DEDENT || p.current().Type == TOKEN_INDENT {
			p.advance()
			continue
		}

		// Stop scanning when we hit non-import statements (except program declaration)
		if p.current().Type != TOKEN_IMPORT && p.current().Type != TOKEN_PROGRAM {
			break
		}

		// Skip program declaration
		if p.current().Type == TOKEN_PROGRAM {
			// Advance past program declaration
			for p.current().Type != TOKEN_NEWLINE && p.current().Type != TOKEN_EOF {
				p.advance()
			}
			continue
		}

		// Parse import to get the path
		if p.current().Type == TOKEN_IMPORT {
			importLine := p.current().Line
			p.advance() // skip 'import'

			var namespace, path string
			if p.current().Type == TOKEN_IDENTIFIER {
				namespace = p.current().Value
				p.advance()
				if p.current().Type == TOKEN_STRING {
					path = p.current().Value
					p.advance()
				}
			} else if p.current().Type == TOKEN_STRING {
				path = p.current().Value
				p.advance()
			}

			// Only collect .h files
			if strings.HasSuffix(path, ".h") {
				// Resolve relative paths
				resolvedPath := path
				if !filepath.IsAbs(path) && p.sourceFilePath != "" {
					sourceDir := filepath.Dir(p.sourceFilePath)
					resolvedPath = filepath.Join(sourceDir, path)
					resolvedPath = filepath.Clean(resolvedPath)
				}

				// Check if file exists
				if _, err := os.Stat(resolvedPath); err == nil {
					headers = append(headers, struct{ Path, Namespace string }{resolvedPath, namespace})
					headerLines[resolvedPath] = importLine
				}
			}
		}
	}

	// Restore position
	p.pos = savedPos

	// If we have headers, parse them concurrently
	if len(headers) > 0 {
		results := ParseCHeadersConcurrently(headers)

		// Process results
		for _, result := range results {
			if result.Err != nil {
				if p.LintMode {
					errMsg := fmt.Sprintf("Failed to parse C header '%s': %v", result.Path, result.Err)
					p.recordErrorAtLine(errMsg, headerLines[result.Path])
				}
				continue
			}

			// Mark as pre-parsed so parseImportStatement skips re-parsing
			if p.preParsedHeaders == nil {
				p.preParsedHeaders = make(map[string]*CHeaderInfo)
			}
			p.preParsedHeaders[result.Path] = result.Info
		}
		p.reserveCHeaderSymbolMaps()
	}
}

// reserveCHeaderSymbolMaps sizes the parser tables that imports populate before
// any user declaration is parsed. Left at zero capacity, the large raylib/SDL
// symbol sets repeatedly grow and rehash these maps in every file and in both
// the codegen and lint parses.
func (p *Parser) reserveCHeaderSymbolMaps() {
	typeCount := len(p.tokens) / 24
	structCount := len(p.tokens) / 128
	zeroArgCount := 0
	for _, info := range p.preParsedHeaders {
		if info == nil {
			continue
		}
		typeCount += len(info.Defines)
		for _, enum := range info.Enums {
			typeCount += len(enum.Values)
		}
		structCount += len(info.Structs) * 2
		zeroArgCount += len(cHeaderZeroArgNames(info))
	}
	p.variableTypes = make(map[string]string, typeCount)
	p.structs = make(map[string]*StructDefinition, structCount)
	p.zeroArgFunctions = make(map[string]bool, zeroArgCount)
}

func (p *Parser) parseImportStatement() *ASTNode {
	importToken := p.current()
	p.expect(TOKEN_IMPORT)

	// Validate that import is at top level (after program declaration, before other code)
	if p.seenNonImport {
		errMsg := fmt.Sprintf("Import statements must be at the top of the file, after the program declaration at line %d", importToken.Line)
		if p.LintMode {
			p.recordError(errMsg)
		} else {
			panic(errMsg)
		}
	}

	// Check if there's an identifier (namespace) before the string path
	var namespace string
	var path string

	if p.current().Type == TOKEN_IDENTIFIER {
		namespace = p.current().Value
		p.advance()
		path = p.expect(TOKEN_STRING).Value
	} else if p.current().Type == TOKEN_STRING {
		path = p.expect(TOKEN_STRING).Value
		namespace = "" // No namespace means import all into global scope
	} else {
		if p.LintMode {
			p.recordError(fmt.Sprintf("Expected identifier or string path after import at line %d", p.current().Line))
			return p.newNode(ASTNode{Type: NODE_IMPORT_STATEMENT})
		}
		panic(fmt.Sprintf("Expected identifier or string path after import at line %d", p.current().Line))
	}

	// Resolve relative paths
	resolvedPath := path
	if !filepath.IsAbs(path) && p.sourceFilePath != "" {
		// Path is relative, resolve it relative to the source file
		sourceDir := filepath.Dir(p.sourceFilePath)
		resolvedPath = filepath.Join(sourceDir, path)
		resolvedPath = filepath.Clean(resolvedPath)
	}

	// Check if file exists (for linting). System headers (`dirent.h`,
	// `sys/stat.h`) resolve via /usr/include; anything else must exist
	// relative to the source file.
	if p.LintMode {
		if _, err := os.Stat(resolvedPath); os.IsNotExist(err) {
			isSystemHeader := false
			if strings.HasSuffix(path, ".h") && !strings.HasPrefix(path, "./") &&
				!strings.HasPrefix(path, "../") && !filepath.IsAbs(path) {
				for _, loc := range []string{"/usr/include/" + path, "/usr/local/include/" + path, "/usr/include/x86_64-linux-gnu/" + path} {
					if _, serr := os.Stat(loc); serr == nil {
						isSystemHeader = true
						resolvedPath = loc
						break
					}
				}
			}
			if !isSystemHeader {
				errMsg := fmt.Sprintf("Import path does not exist: %s", path)
				p.recordErrorAtLine(errMsg, importToken.Line)
				// Continue parsing, but don't try to load the header
				return p.newNode(ASTNode{
					Type:     NODE_IMPORT_STATEMENT,
					Value:    path,
					DataType: namespace,
				})
			}
		}
	}

	// Parse the C header file if it ends with .h
	if strings.HasSuffix(path, ".h") {
		// Check if header was pre-parsed (parallel parsing)
		var headerInfo *CHeaderInfo
		var err error
		if p.preParsedHeaders != nil {
			if preParsed, ok := p.preParsedHeaders[resolvedPath]; ok {
				headerInfo = preParsed
			}
		}
		// If not pre-parsed, parse now
		if headerInfo == nil {
			headerInfo, err = ParseCHeader(resolvedPath)
		}
		if err != nil {
			// Record error in lint mode
			if p.LintMode {
				errMsg := fmt.Sprintf("Failed to parse C header '%s': %v", path, err)
				p.recordErrorAtLine(errMsg, importToken.Line)
			}
		} else if headerInfo != nil {
			if namespace != "" {
				// Store with namespace
				p.cHeaders[namespace] = headerInfo
				// Register zero-arg functions from namespaced header
				for _, snakeName := range cHeaderZeroArgNames(headerInfo) {
					p.zeroArgFunctions[namespace+"."+snakeName] = true
				}
			} else {
				// Share the first header's immutable maps and build a local
				// union only when another global header is imported.
				p.cHeaderGlobal = mergeCHeaderGlobal(p.cHeaderGlobal, headerInfo)
				for _, snakeName := range cHeaderZeroArgNames(headerInfo) {
					p.zeroArgFunctions[snakeName] = true
				}
				for _, enum := range headerInfo.Enums {
					// Add enum values as constants
					for valueName := range enum.Values {
						// Enum values are already in snake_case style (KEY_RIGHT, etc.)
						// Make them available as identifiers
						p.variableTypes[valueName] = "int" // Enums are integers
					}
				}
				for name, def := range headerInfo.Defines {
					// Add defines as constants (color constants like RAYWHITE)
					// Determine type based on value
					defType := "Color" // Most defines in raylib are colors
					if strings.Contains(def.Value, "CLITERAL(Color)") {
						defType = "Color"
					}
					p.variableTypes[name] = defType
				}
				// cHeaderStructDefs already contains both the original and
				// lower-first spellings, shared immutably across parsers.
				for name, def := range cHeaderStructDefs(headerInfo) {
					p.structs[name] = def
				}
			}
		}
	}

	return p.newNode(ASTNode{
		Type:     NODE_IMPORT_STATEMENT,
		Value:    path,
		DataType: namespace, // Use DataType field to store namespace
		Line:     importToken.Line,
	})
}

func (p *Parser) parseProgramDeclaration() *ASTNode {
	p.expect(TOKEN_PROGRAM)
	name := p.expect(TOKEN_IDENTIFIER)

	// Track that we have a program declaration
	p.hasProgramDecl = true

	// Don't skip newlines here - let parseProgram handle them

	return p.newNode(ASTNode{
		Type:  NODE_PROGRAM_DECLARATION,
		Value: name.Value,
		Line:  name.Line,
	})
}

func (p *Parser) parseWalrusAssignment() *ASTNode {
	// Handle name := value (inferred type assignment)
	name := p.expect(TOKEN_IDENTIFIER)
	line := name.Line
	p.expect(TOKEN_WALRUS)

	// ERROR: Walrus with single variable is not allowed (should use : or :type=)
	if p.LintMode {
		errMsg := "Can't use walrus ':=' without a type (for single var); use ':type=' for explicit type or ':' to declare or '=' to reassign"
		p.recordErrorAtLine(errMsg, line)
	}

	// Check if value is a switch expression - not allowed without explicit type
	if p.current().Type == TOKEN_SWITCH {
		errMsg := fmt.Sprintf("Expected type/s between : and = for switch expression (e.g., :string= or :(string,int)=)")
		if p.LintMode {
			p.recordErrorAtLine(errMsg, line)
			// Skip the switch statement to continue parsing
			for p.current().Type != TOKEN_END && p.current().Type != TOKEN_EOF {
				p.advance()
			}
			if p.current().Type == TOKEN_END {
				p.advance()
			}
			return p.newNode(ASTNode{
				Type:  NODE_VARIABLE_DECLARATION,
				Value: name.Value,
				Line:  line,
			})
		} else {
			panic(errMsg)
		}
	}

	// Parse the value
	value := p.parseExpression()

	// Record the declaration in every mode; see nameIsKnownVariable.
	p.recordKnownVar(name.Value)

	// Track the variable declaration (except for _ placeholder)
	if p.LintMode && name.Value != "_" {
		if existingLine, exists := p.declaredVars[name.Value]; exists {
			errMsg := fmt.Sprintf("Variable '%s' already declared on line %d; use '=' to update variable", name.Value, existingLine)
			p.recordErrorAtLine(errMsg, line)
		} else {
			p.ensureOwnScope()
			p.declaredVars[name.Value] = line
		}

		// Infer and track the variable's type. Inside a function the type
		// belongs to that function's scope: writing it to the program-wide
		// variableTypes made every later function that reused the name
		// (a loop variable `j`, say) inherit this local's type.
		inferredType := p.inferType(value)
		if inferredType != "unknown" {
			targetScope := p.variableTypes
			if p.inFunctionBody && p.functionScope != nil {
				targetScope = p.functionScope
			}
			targetScope[name.Value] = inferredType
		}
	}

	return p.newNode(ASTNode{
		Type:     NODE_VARIABLE_DECLARATION,
		Value:    name.Value,
		DataType: "", // Empty means inferred
		Children: []*ASTNode{value},
		Line:     line,
	})
}

// recordForeignConstruct reports a foreign-language construct, skipping its
// whole block so the remaining file still lints normally.
func (p *Parser) recordForeignConstruct(msg string) {
	if !p.LintMode {
		panic(msg)
	}
	p.recordError(msg)
	p.skipForeignConstruct()
}

// skipForeignConstruct advances past the current statement line and any
// indented body, plus a single closing `$` at the statement's indent when the
// foreign block used Ahoy's do/`$` shape. It never consumes the next
// same-indent statement.
func (p *Parser) skipForeignConstruct() {
	startIndent := p.current().Indent
	for p.current().Type != TOKEN_NEWLINE && p.current().Type != TOKEN_EOF {
		p.advance()
	}
	if p.current().Type == TOKEN_NEWLINE {
		p.advance()
	}
	sawBody := false
	for p.current().Type != TOKEN_EOF {
		switch p.current().Type {
		case TOKEN_NEWLINE, TOKEN_SEMICOLON, TOKEN_INDENT, TOKEN_DEDENT:
			p.advance()
			continue
		case TOKEN_END:
			if p.current().Indent == startIndent {
				p.advance()
				return
			}
			p.advance()
			continue
		}
		ind := p.current().Indent
		if ind <= startIndent {
			if sawBody || ind < startIndent {
				return
			}
			// Same-indent next statement (empty body).
			return
		}
		sawBody = true
		p.advance()
	}
}

// skipBalancedBraces consumes from an opening `{` to its matching `}`.
func (p *Parser) skipBalancedBraces() {
	depth := 0
	for p.current().Type != TOKEN_EOF {
		switch p.current().Type {
		case TOKEN_LBRACE:
			depth++
		case TOKEN_RBRACE:
			depth--
			if depth <= 0 {
				p.advance()
				return
			}
		}
		p.advance()
	}
}

// parserWhenSnapshot is the set of declaration tables a compile-time `#if`
// arm must not share with its sibling arms.
type parserWhenSnapshot struct {
	constants       map[string]int
	constantsInMain map[string]bool
	constantUsages  map[string][]int
	declaredVars    map[string]int
	variableTypes   map[string]string
	functionScope   map[string]string
	functions       map[string]*FunctionSignature
	structs         map[string]*StructDefinition
	enums           map[string]*EnumDefinition
	sums            map[string]bool
	sumDefs         map[string]*SumDefinition
	typeAliases     map[string]string
	distinctTypes   map[string]string
	soaStructs      map[string]bool
	contracts       map[string]*ContractDefinition
}

func whenCopyMap[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return nil
	}
	out := make(map[K]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func whenMergeMap[K comparable, V any](base, cur, acc map[K]V) map[K]V {
	if cur == nil {
		return acc
	}
	if acc == nil {
		acc = make(map[K]V, len(cur))
	}
	for k, v := range cur {
		if bv, ok := base[k]; ok && reflect.DeepEqual(bv, v) {
			continue
		}
		acc[k] = v
	}
	return acc
}

func (p *Parser) captureWhenState() *parserWhenSnapshot {
	return &parserWhenSnapshot{
		constants:       whenCopyMap(p.constants),
		constantsInMain: whenCopyMap(p.constantsInMain),
		constantUsages:  whenCopyMap(p.constantUsages),
		declaredVars:    whenCopyMap(p.declaredVars),
		variableTypes:   whenCopyMap(p.variableTypes),
		functionScope:   whenCopyMap(p.functionScope),
		functions:       whenCopyMap(p.functions),
		structs:         whenCopyMap(p.structs),
		enums:           whenCopyMap(p.enums),
		sums:            whenCopyMap(p.sums),
		sumDefs:         whenCopyMap(p.sumDefs),
		typeAliases:     whenCopyMap(p.typeAliases),
		distinctTypes:   whenCopyMap(p.distinctTypes),
		soaStructs:      whenCopyMap(p.soaStructs),
		contracts:       whenCopyMap(p.contracts),
	}
}

func (p *Parser) restoreWhenState(s *parserWhenSnapshot) {
	p.constants = whenCopyMap(s.constants)
	p.constantsInMain = whenCopyMap(s.constantsInMain)
	p.constantUsages = whenCopyMap(s.constantUsages)
	p.declaredVars = whenCopyMap(s.declaredVars)
	p.variableTypes = whenCopyMap(s.variableTypes)
	p.functionScope = whenCopyMap(s.functionScope)
	p.functions = whenCopyMap(s.functions)
	p.structs = whenCopyMap(s.structs)
	p.enums = whenCopyMap(s.enums)
	p.sums = whenCopyMap(s.sums)
	p.sumDefs = whenCopyMap(s.sumDefs)
	p.typeAliases = whenCopyMap(s.typeAliases)
	p.distinctTypes = whenCopyMap(s.distinctTypes)
	p.soaStructs = whenCopyMap(s.soaStructs)
	p.contracts = whenCopyMap(s.contracts)
}

func (s *parserWhenSnapshot) mergeWhenDelta(base, cur *parserWhenSnapshot) {
	s.constants = whenMergeMap(base.constants, cur.constants, s.constants)
	s.constantsInMain = whenMergeMap(base.constantsInMain, cur.constantsInMain, s.constantsInMain)
	s.constantUsages = whenMergeMap(base.constantUsages, cur.constantUsages, s.constantUsages)
	s.declaredVars = whenMergeMap(base.declaredVars, cur.declaredVars, s.declaredVars)
	s.variableTypes = whenMergeMap(base.variableTypes, cur.variableTypes, s.variableTypes)
	s.functionScope = whenMergeMap(base.functionScope, cur.functionScope, s.functionScope)
	s.functions = whenMergeMap(base.functions, cur.functions, s.functions)
	s.structs = whenMergeMap(base.structs, cur.structs, s.structs)
	s.enums = whenMergeMap(base.enums, cur.enums, s.enums)
	s.sums = whenMergeMap(base.sums, cur.sums, s.sums)
	s.sumDefs = whenMergeMap(base.sumDefs, cur.sumDefs, s.sumDefs)
	s.typeAliases = whenMergeMap(base.typeAliases, cur.typeAliases, s.typeAliases)
	s.distinctTypes = whenMergeMap(base.distinctTypes, cur.distinctTypes, s.distinctTypes)
	s.soaStructs = whenMergeMap(base.soaStructs, cur.soaStructs, s.soaStructs)
	s.contracts = whenMergeMap(base.contracts, cur.contracts, s.contracts)
}
