package ahoy

import (
	"fmt"
	"strings"
)

// Contracts (`contract Name:`) and implementations (`impl Name for Type:`).
//
// A contract is a named method set. The parser also builds a table struct
// with the same name: one function-valued field per method. Impl methods are
// ordinary Ahoy methods (receiver `self`, mangled Type_method); the code
// generator emits a per-impl wrapper thunk and `Contract.from(value)`
// constructor, so the callback table is generated instead of hand-written.
//
// The parser checks conformance here (names, arity, exact type spellings).
// Codegen trusts the parser lint pass; if an impl is missing a method it emits
// a clear C-generation error rather than a null function pointer.

func (p *Parser) parseContractDeclaration() *ASTNode {
	startLine := p.current().Line
	p.expect(TOKEN_CONTRACT)
	name := p.expectDefName("contract")
	p.expect(TOKEN_ASSIGN) // ':'

	p.skipNewlines()
	if p.current().Type == TOKEN_INDENT {
		p.advance()
	}

	contract := &ContractDefinition{Name: name.Value, Line: startLine}
	table := p.newNode(ASTNode{
		Type:     NODE_STRUCT_DECLARATION,
		Value:    name.Value,
		DataType: "contract",
		Line:     startLine,
	})
	container := p.newNode(ASTNode{
		Type:     NODE_CONTRACT_DECLARATION,
		Value:    name.Value,
		Line:     startLine,
		Children: []*ASTNode{table},
	})

	seenMethods := map[string]bool{}
	for p.current().Type != TOKEN_END && p.current().Type != TOKEN_EOF {
		for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_SEMICOLON ||
			p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
			p.advance()
		}
		if p.current().Type == TOKEN_END || p.current().Type == TOKEN_EOF {
			break
		}
		if p.current().Type != TOKEN_IDENTIFIER {
			errMsg := fmt.Sprintf("Expected a method name in contract '%s' at line %d", name.Value, p.current().Line)
			if p.LintMode {
				p.recordErrorAtLine(errMsg, p.current().Line)
				p.advance()
				continue
			}
			panic(errMsg)
		}
		methodName := p.current()
		p.advance()
		if methodName.Value == "from" {
			msg := fmt.Sprintf("contract '%s' cannot declare a method named 'from': it is reserved for the generated table constructor", name.Value)
			if p.LintMode {
				p.recordErrorAtLine(msg, methodName.Line)
			} else {
				panic(msg)
			}
		}
		if seenMethods[methodName.Value] {
			msg := fmt.Sprintf("contract '%s' declares method '%s' more than once", name.Value, methodName.Value)
			if p.LintMode {
				p.recordErrorAtLine(msg, methodName.Line)
			} else {
				panic(msg)
			}
		}
		seenMethods[methodName.Value] = true

		sig := p.newNode(ASTNode{
			Type:  NODE_IDENTIFIER,
			Value: methodName.Value,
			Line:  methodName.Line,
		})
		params := p.parseContractParams(name.Value, methodName.Value)
		sig.Children = params.Children

		p.skipNewlines()
		if p.current().Type == TOKEN_MINUS && p.peek(1).Type == TOKEN_GREATER {
			p.advance()
			p.advance()
		}
		ret := "void"
		if p.current().Type == TOKEN_VOID {
			p.advance()
		} else if p.isTypeToken(p.current().Type) {
			ret = p.parseComplexReturnType()
		} else {
			errMsg := fmt.Sprintf("Expected a return type for contract '%s' method '%s' at line %d", name.Value, methodName.Value, p.current().Line)
			if p.LintMode {
				p.recordErrorAtLine(errMsg, methodName.Line)
			} else {
				panic(errMsg)
			}
		}
		sig.DataType = ret

		paramTypes := make([]string, 0, len(params.Children))
		for _, param := range params.Children {
			paramTypes = append(paramTypes, param.DataType)
		}
		field := p.newNode(ASTNode{
			Type:     NODE_IDENTIFIER,
			Value:    methodName.Value,
			DataType: FormatFunctionType(paramTypes, ret),
			Line:     methodName.Line,
		})
		table.Children = append(table.Children, field)

		method := ContractMethod{Name: methodName.Value, ReturnType: ret, Line: methodName.Line}
		for _, param := range params.Children {
			method.Params = append(method.Params, ParameterInfo{Name: param.Value, Type: param.DataType})
		}
		contract.Methods = append(contract.Methods, method)
		container.Children = append(container.Children, sig)

		p.skipNewlines()
	}

	if p.current().Type == TOKEN_END {
		p.advance()
	} else if p.LintMode {
		p.recordErrorAtLine(fmt.Sprintf("Expected '$' to close contract '%s'", name.Value), startLine)
	} else {
		panic(fmt.Sprintf("Expected '$' to close contract '%s'", name.Value))
	}

	if len(contract.Methods) == 0 {
		errMsg := fmt.Sprintf("contract '%s' needs at least one method", name.Value)
		if p.LintMode {
			p.recordErrorAtLine(errMsg, startLine)
		} else {
			panic(errMsg)
		}
	}
	p.contracts[name.Value] = contract
	p.storeStructDefinition(table, startLine)
	return container
}

// parseContractParams parses `|name: type, ...|` without defaults. A
// parenthesized shared-type group `(a, b, c: T)` expands to one ordinary
// parameter per name; the type always sits inside the parentheses.
func (p *Parser) parseContractParams(contract, method string) *ASTNode {
	params := p.newNode(ASTNode{Type: NODE_BLOCK})
	if p.current().Type != TOKEN_PIPE {
		errMsg := fmt.Sprintf("Expected '|' after contract method '%s.%s' at line %d", contract, method, p.current().Line)
		if p.LintMode {
			p.recordErrorAtLine(errMsg, p.current().Line)
		} else {
			panic(errMsg)
		}
		return params
	}
	p.advance() // opening |
	for p.current().Type != TOKEN_PIPE && p.current().Type != TOKEN_EOF {
		for p.current().Type == TOKEN_NEWLINE {
			p.advance()
		}
		if p.current().Type == TOKEN_PIPE {
			break
		}
		if p.current().Type == TOKEN_LPAREN {
			names, groupType, ok := p.parseGroupedParams()
			for _, groupName := range names {
				params.Children = append(params.Children, p.newNode(ASTNode{
					Type:     NODE_IDENTIFIER,
					Value:    groupName.Value,
					DataType: groupType,
					Line:     groupName.Line,
				}))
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
			for p.current().Type == TOKEN_NEWLINE {
				p.advance()
			}
			if p.current().Type == TOKEN_COMMA {
				p.advance()
				continue
			}
			break
		}
		if p.current().Type != TOKEN_IDENTIFIER {
			errMsg := fmt.Sprintf("Expected a parameter name in contract '%s' method '%s' at line %d", contract, method, p.current().Line)
			if p.LintMode {
				p.recordErrorAtLine(errMsg, p.current().Line)
				p.advance()
				continue
			}
			panic(errMsg)
		}
		paramName := p.current()
		p.advance()
		paramType := "any"
		if p.current().Type == TOKEN_ASSIGN {
			p.advance()
			if p.isTypeToken(p.current().Type) {
				paramType = p.parseComplexReturnType()
			}
		}
		params.Children = append(params.Children, p.newNode(ASTNode{
			Type:     NODE_IDENTIFIER,
			Value:    paramName.Value,
			DataType: paramType,
			Line:     paramName.Line,
		}))
		for p.current().Type == TOKEN_NEWLINE {
			p.advance()
		}
		if p.current().Type == TOKEN_COMMA {
			p.advance()
			continue
		}
		break
	}
	if p.current().Type == TOKEN_PIPE {
		p.advance()
	} else if p.LintMode {
		p.recordErrorAtLine(fmt.Sprintf("Expected '|' after contract method '%s.%s' parameters", contract, method), p.current().Line)
	}
	return params
}

func (p *Parser) parseImplDeclaration() *ASTNode {
	startLine := p.current().Line
	p.expect(TOKEN_IMPL)
	contract := p.expectDefName("impl contract")
	forTok := p.expect(TOKEN_IDENTIFIER)
	if forTok.Value != "for" {
		errMsg := fmt.Sprintf("Expected 'for' in 'impl %s for Type' at line %d", contract.Value, forTok.Line)
		if p.LintMode {
			p.recordErrorAtLine(errMsg, forTok.Line)
		} else {
			panic(errMsg)
		}
	}
	target := p.expectDefName("impl target")
	p.expect(TOKEN_ASSIGN) // ':'

	p.skipNewlines()
	if p.current().Type == TOKEN_INDENT {
		p.advance()
	}

	node := p.newNode(ASTNode{
		Type:     NODE_IMPL_DECLARATION,
		Value:    contract.Value,
		DataType: target.Value,
		Line:     startLine,
	})

	for {
		for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_SEMICOLON ||
			p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
			p.advance()
		}
		if p.current().Type != TOKEN_AT {
			break
		}
		p.advance() // @
		methodName := p.expectDefName("method")
		mangled := Token{
			Type:   TOKEN_IDENTIFIER,
			Value:  MangleMethodName(target.Value, methodName.Value),
			Line:   methodName.Line,
			Column: methodName.Column,
		}
		recv := p.newNode(ASTNode{
			Type:     NODE_IDENTIFIER,
			Value:    "self",
			DataType: target.Value,
			Line:     methodName.Line,
		})
		fn := p.parseFunctionWithDoubleColon(mangled, recv,
			&MethodInfo{Receiver: NormalizeReceiverType(target.Value), Name: methodName.Value})
		node.Children = append(node.Children, fn)
	}

	if p.current().Type == TOKEN_END {
		p.advance()
	} else if p.LintMode {
		p.recordErrorAtLine(fmt.Sprintf("Expected '$' to close impl '%s for %s'", contract.Value, target.Value), startLine)
	} else {
		panic(fmt.Sprintf("Expected '$' to close impl '%s for %s'", contract.Value, target.Value))
	}

	p.impls = append(p.impls, &ImplDefinition{
		Contract: contract.Value,
		Target:   target.Value,
		Node:     node,
		Line:     startLine,
	})
	return node
}

// contractTypeKey normalizes a type spelling for conformance. `own ` and
// `struct:` prefixes are presentation, not identity.
func contractTypeKey(t string) string {
	t = strings.TrimSpace(t)
	t = strings.TrimPrefix(t, "own ")
	t = strings.TrimPrefix(t, "struct:")
	return strings.Join(strings.Fields(t), "")
}

// contractDefinition returns a contract's method set. A contract declared in
// a sibling program file is carried in as its generated table struct; its
// field function types contain the parameter types and return type.
func (p *Parser) contractDefinition(name string) *ContractDefinition {
	if cd := p.contracts[name]; cd != nil {
		return cd
	}
	sd := p.structs[name]
	if sd == nil || !sd.IsContract {
		return nil
	}
	cd := &ContractDefinition{Name: name, Line: sd.Line}
	for _, f := range sd.Fields {
		params, ret, ok := ParseFunctionType(f.Type)
		if !ok {
			continue
		}
		m := ContractMethod{Name: f.Name, ReturnType: ret, Line: sd.Line}
		for i, pt := range params {
			m.Params = append(m.Params, ParameterInfo{Name: fmt.Sprintf("p%d", i), Type: pt})
		}
		cd.Methods = append(cd.Methods, m)
	}
	return cd
}

// checkContractImpls verifies every impl supplies every contract method with
// the declared arity and type spellings. It runs after the whole file is
// parsed so contracts may be declared after their impls.
func (p *Parser) checkContractImpls() {
	seen := map[string]bool{}
	for _, impl := range p.impls {
		contract := p.contracts[impl.Contract]
		if contract == nil {
			// A contract declared in a sibling program file is carried into
			// this file's struct table as its generated table struct. The
			// field function types contain everything conformance needs
			// (parameter types and return type); parameter names come from
			// the table's field names, not the signature.
			if sd := p.structs[impl.Contract]; sd != nil && sd.IsContract {
				cd := &ContractDefinition{Name: impl.Contract, Line: sd.Line}
				for _, f := range sd.Fields {
					params, ret, ok := ParseFunctionType(f.Type)
					if !ok {
						continue
					}
					m := ContractMethod{Name: f.Name, ReturnType: ret, Line: sd.Line}
					for i, pt := range params {
						m.Params = append(m.Params, ParameterInfo{Name: fmt.Sprintf("p%d", i), Type: pt})
					}
					cd.Methods = append(cd.Methods, m)
				}
				contract = cd
			}
		}
		if contract == nil {
			msg := fmt.Sprintf("impl targets unknown contract '%s'", impl.Contract)
			p.reportContractError(impl.Line, msg)
			continue
		}
		if _, ok := p.structs[impl.Target]; !ok {
			msg := fmt.Sprintf("impl target '%s' is not a struct", impl.Target)
			p.reportContractError(impl.Line, msg)
			continue
		}
		key := impl.Contract + "\x00" + impl.Target
		if seen[key] {
			p.reportContractError(impl.Line, fmt.Sprintf("duplicate impl of '%s' for '%s'", impl.Contract, impl.Target))
		}
		seen[key] = true

		methods := map[string]*ASTNode{}
		for _, child := range impl.Node.Children {
			if child != nil && child.Type == NODE_FUNCTION && child.Method != nil {
				methods[child.Method.Name] = child
			}
		}
		for _, want := range contract.Methods {
			fn := methods[want.Name]
			if fn == nil {
				p.reportContractError(impl.Line, fmt.Sprintf("impl '%s' for '%s' is missing method '%s' required by contract '%s'", impl.Contract, impl.Target, want.Name, impl.Contract))
				continue
			}
			params := fn.Children[0].Children
			if len(params) > 0 {
				params = params[1:] // self
			}
			if len(params) != len(want.Params) {
				p.reportContractError(fn.Line, fmt.Sprintf("method '%s.%s' takes %d parameter(s), contract '%s' requires %d", impl.Target, want.Name, len(params), impl.Contract, len(want.Params)))
				continue
			}
			for i, param := range want.Params {
				got := params[i].DataType
				if contractTypeKey(got) != contractTypeKey(param.Type) && contractTypeKey(got) != "any" && contractTypeKey(param.Type) != "any" {
					p.reportContractError(params[i].Line, fmt.Sprintf("method '%s.%s' parameter '%s' is %s, contract '%s' requires %s", impl.Target, want.Name, param.Name, got, impl.Contract, param.Type))
					break
				}
			}
			gotRet := fn.DataType
			if gotRet == "" {
				gotRet = "void"
			}
			if contractTypeKey(gotRet) != contractTypeKey(want.ReturnType) {
				p.reportContractError(fn.Line, fmt.Sprintf("method '%s.%s' returns %s, contract '%s' requires %s", impl.Target, want.Name, gotRet, impl.Contract, want.ReturnType))
			}
		}
	}
}

func (p *Parser) reportContractError(line int, msg string) {
	if p.LintMode {
		p.recordErrorAtLine(msg, line)
	}
}
