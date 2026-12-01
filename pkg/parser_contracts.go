package ahoy

import (
	"fmt"
	"sort"
	"strings"
)

// Contracts (`contract Name:`).
//
// A contract is a named method set. The parser also builds a table struct
// with the same name: one function-valued field per method. Ordinary
// receiver methods (`@ (self Type) name ...`) satisfy the contract; the code
// generator emits the wrapper thunks and `Contract.from(value)` constructor,
// so the callback table is generated instead of hand-written.
//
// Conformance is checked at the `from` use site (names, arity, exact type
// spellings). Missing methods are reported by the checker/codegen rather than
// producing a null function pointer.

func (p *Parser) parseContractDeclaration() *ASTNode {
	startLine := p.current().Line
	p.expect(TOKEN_CONTRACT)
	name := p.expectDefName("contract")
	p.expect(TOKEN_ASSIGN) // ':'

	p.skipNewlines()
	if p.current().Type == TOKEN_INDENT {
		p.advance()
	}

	contract := &ContractDefinition{
		Name:           name.Value,
		Line:           startLine,
		TypeAliases:    map[string]string{},
		TableNode:      nil,
		ContainerNode:  nil,
		SignatureNodes: map[string]*ASTNode{},
	}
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
		// Contract-local type alias: `type Item = string`. It is substituted
		// into every signature in this contract, so backends and callers see
		// the concrete type while the contract reads abstractly.
		if p.current().Type == TOKEN_TYPE &&
			p.peek(1).Type == TOKEN_IDENTIFIER && p.peek(2).Type == TOKEN_EQUALS {
			p.advance() // type
			aliasName := p.expect(TOKEN_IDENTIFIER).Value
			p.expect(TOKEN_EQUALS)
			// Type aliases are parsed with the normal type reader.
			if p.isTypeToken(p.current().Type) {
				aliasType := p.parseComplexReturnType()
				aliasType = substituteSumType(aliasType, contract.TypeAliases)
				contract.TypeAliases[aliasName] = aliasType
			}
			p.skipNewlines()
			continue
		}

		// Composition is a bare contract-name line before any method:
		//     Draw, Window
		// The old `extends` keyword is rejected with a migration hint.
		if p.current().Type == TOKEN_IDENTIFIER && p.current().Value == "extends" {
			msg := "the 'extends' keyword is no longer used; list contract names directly, e.g. 'Draw, Window'"
			if p.LintMode {
				p.recordErrorAtLine(msg, p.current().Line)
			} else {
				panic(msg)
			}
			p.advance()
			// Recover by reading the following names as embeds.
		}
		if len(contract.Methods) == 0 && p.current().Type == TOKEN_IDENTIFIER &&
			p.peek(1).Type != TOKEN_PIPE && p.peek(1).Type != TOKEN_DOUBLE_COLON &&
			(p.peek(1).Type == TOKEN_COMMA || p.peek(1).Type == TOKEN_NEWLINE ||
				p.peek(1).Type == TOKEN_END || p.peek(1).Type == TOKEN_DEDENT ||
				p.peek(1).Type == TOKEN_EOF) {
			for {
				if p.current().Type != TOKEN_IDENTIFIER {
					errMsg := fmt.Sprintf("Expected a contract name in contract '%s' at line %d", name.Value, p.current().Line)
					if p.LintMode {
						p.recordErrorAtLine(errMsg, p.current().Line)
					} else {
						panic(errMsg)
					}
					break
				}
				contract.Embeds = append(contract.Embeds, p.current().Value)
				p.advance()
				if p.current().Type == TOKEN_COMMA {
					p.advance()
					continue
				}
				break
			}
			p.skipNewlines()
			continue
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

		// Contract-level constants were removed: Ahoy constants are global
		// declarations. Recover to the end of the line with a clear message.
		if p.current().Type == TOKEN_DOUBLE_COLON {
			msg := fmt.Sprintf("contract '%s' cannot declare a constant; declare a global constant outside the contract", name.Value)
			if p.LintMode {
				p.recordErrorAtLine(msg, methodName.Line)
				for p.current().Type != TOKEN_NEWLINE && p.current().Type != TOKEN_END && p.current().Type != TOKEN_EOF {
					p.advance()
				}
				p.skipNewlines()
				continue
			}
			panic(msg)
		}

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
		savedInSignature := p.inSignature
		p.inSignature = true
		params := p.parseContractParams(name.Value, methodName.Value)
		for _, param := range params.Children {
			if param != nil && len(contract.TypeAliases) > 0 {
				param.DataType = substituteSumType(param.DataType, contract.TypeAliases)
			}
		}
		sig.Children = params.Children

		// A line break right after the closing parameter bar means an
		// implicit void: the next identifier is the following method name,
		// not a return type.
		implicitVoid := p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_DEDENT ||
			p.current().Type == TOKEN_END
		p.skipNewlines()
		if p.current().Type == TOKEN_MINUS && p.peek(1).Type == TOKEN_GREATER {
			p.advance()
			p.advance()
		}
		var returnTypes []string
		if implicitVoid {
			returnTypes = []string{"void"}
		} else if p.current().Type == TOKEN_VOID {
			p.advance()
			returnTypes = []string{"void"}
		} else if p.isTypeToken(p.current().Type) || p.current().Type == TOKEN_NUMBER {
			returnTypes = p.parseReturnTypeList()
		} else if p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_DO ||
			p.current().Type == TOKEN_END || p.current().Type == TOKEN_ASSIGN ||
			p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
			// Implicit void (the canonical spelling for contracts too).
			returnTypes = []string{"void"}
		} else {
			errMsg := fmt.Sprintf("Expected a return type for contract '%s' method '%s' at line %d", name.Value, methodName.Value, p.current().Line)
			if p.LintMode {
				p.recordErrorAtLine(errMsg, methodName.Line)
			} else {
				panic(errMsg)
			}
		}
		if len(contract.TypeAliases) > 0 {
			for i := range returnTypes {
				returnTypes[i] = substituteSumType(returnTypes[i], contract.TypeAliases)
			}
		}
		ret := strings.Join(returnTypes, ",")
		if len(returnTypes) == 0 {
			ret = "void"
			returnTypes = []string{"void"}
		}
		sig.DataType = ret
		p.inSignature = savedInSignature

		// A multi-result method needs one C return type. Generate a struct
		// with ret0..retN and use it in the vtable/signature.
		returnStruct := ""
		fieldRet := ret
		if len(returnTypes) > 1 {
			returnStruct = MangleMethodName(name.Value, methodName.Value) + "_return"
			retStruct := p.newNode(ASTNode{
				Type:  NODE_STRUCT_DECLARATION,
				Value: returnStruct,
				Line:  methodName.Line,
			})
			for i, rt := range returnTypes {
				retStruct.Children = append(retStruct.Children, p.newNode(ASTNode{
					Type:     NODE_IDENTIFIER,
					Value:    fmt.Sprintf("ret%d", i),
					DataType: rt,
					Line:     methodName.Line,
				}))
			}
			p.storeStructDefinition(retStruct, methodName.Line)
			container.Children = append(container.Children, retStruct)
			sig.SetReturnStruct(returnStruct)
			fieldRet = returnStruct
		}

		paramTypes := make([]string, 0, len(params.Children))
		for _, param := range params.Children {
			paramTypes = append(paramTypes, param.DataType)
		}
		field := p.newNode(ASTNode{
			Type:     NODE_IDENTIFIER,
			Value:    methodName.Value,
			DataType: FormatFunctionType(paramTypes, fieldRet),
			Line:     methodName.Line,
		})
		table.Children = append(table.Children, field)

		method := ContractMethod{Name: methodName.Value, ReturnType: ret, ReturnTypes: returnTypes, ReturnStruct: returnStruct, Line: methodName.Line}
		for _, param := range params.Children {
			method.Params = append(method.Params, ParameterInfo{Name: param.Value, Type: param.DataType})
		}

		// Optional default body: `name || ret:` followed by an indented block.
		// The body is compiled as a free function taking the contract table
		// as `self`, so it can call the other contract methods.
		if p.current().Type == TOKEN_ASSIGN || p.current().Type == TOKEN_DO {
			if len(returnTypes) > 1 {
				msg := fmt.Sprintf("contract '%s' method '%s': default bodies currently support one return value", name.Value, methodName.Value)
				if p.LintMode {
					p.recordErrorAtLine(msg, methodName.Line)
				} else {
					panic(msg)
				}
			}
			p.consumeSignatureBodyMarker("a contract method signature")
			defFn := p.parseContractDefaultFunction(name.Value, methodName.Value, params, ret, methodName.Line)
			sig.SetDefaultFunc(defFn)
			method.HasDefault = true
			method.DefaultName = defFn.Value
			field.IsDefault = true
			container.Children = append(container.Children, defFn)
		}

		contract.Methods = append(contract.Methods, method)
		contract.SignatureNodes[method.Name] = sig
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
	contract.TableNode = table
	contract.ContainerNode = container
	p.contracts[name.Value] = contract
	p.storeStructDefinition(table, startLine)
	return container
}

// expandContractComposition resolves `extends` clauses after the whole file
// has been parsed. Inherited required methods are copied into the contract's
// method set, table struct and signature list in a deterministic order.
// Default methods are not inherited: their bodies take the base contract's
// table type as `self`, so a composed table needs its own explicit method.
func (p *Parser) expandContractComposition() {
	if p.contractsExpanded {
		return
	}
	p.contractsExpanded = true

	names := make([]string, 0, len(p.contracts))
	for name := range p.contracts {
		names = append(names, name)
	}
	sort.Strings(names)

	visiting := map[string]bool{}
	done := map[string]bool{}
	var expand func(name string)
	expand = func(name string) {
		if done[name] {
			return
		}
		c := p.contracts[name]
		if c == nil || len(c.Embeds) == 0 || visiting[name] {
			return
		}
		visiting[name] = true
		for _, embedded := range c.Embeds {
			base := p.contracts[embedded]
			if base == nil {
				if p.LintMode {
					p.recordErrorAtLine(fmt.Sprintf("contract '%s' embeds unknown contract '%s'", name, embedded), c.Line)
				}
				continue
			}
			expand(embedded)
			for alias, aliasType := range base.TypeAliases {
				if _, exists := c.TypeAliases[alias]; !exists {
					c.TypeAliases[alias] = aliasType
				}
			}
			for _, m := range base.Methods {
				if m.HasDefault {
					if p.LintMode {
						p.recordErrorAtLine(fmt.Sprintf("contract '%s' cannot embed '%s': method '%s' has a default body; implement it explicitly", name, embedded, m.Name), c.Line)
					}
					continue
				}
				if c.SignatureNodes[m.Name] != nil {
					continue // the composing contract's own method wins
				}
				sig := base.SignatureNodes[m.Name]
				if sig == nil {
					continue
				}
				sigClone := p.copyASTNode(sig)
				c.ContainerNode.Children = append(c.ContainerNode.Children, sigClone)
				c.SignatureNodes[m.Name] = sigClone

				var fieldClone *ASTNode
				for _, field := range base.TableNode.Children {
					if field.Value == m.Name {
						fieldClone = p.copyASTNode(field)
						break
					}
				}
				if fieldClone != nil {
					c.TableNode.Children = append(c.TableNode.Children, fieldClone)
					if sd := p.structs[name]; sd != nil {
						sd.Fields = append(sd.Fields, StructField{Name: fieldClone.Value, Type: fieldClone.DataType})
					}
				}
				c.Methods = append(c.Methods, m)
			}
		}
		visiting[name] = false
		done[name] = true
	}
	for _, name := range names {
		expand(name)
	}
}

// parseContractDefaultFunction parses the body of a contract method default
// and builds the free function that holds it:
//
//	Contract_method__default(self: Contract, params...) -> ret
//
// `self` is the contract table, not the concrete receiver, so a default body
// can call every other contract method through the table. A target that omits
// the method gets a thunk that builds this table and calls this function.
func (p *Parser) parseContractDefaultFunction(contract, method string, params *ASTNode, ret string, line int) *ASTNode {
	defName := MangleMethodName(contract, method) + "__default"
	fnParams := p.newNode(ASTNode{Type: NODE_BLOCK, Line: line})
	fnParams.Children = append(fnParams.Children, p.newNode(ASTNode{
		Type:     NODE_IDENTIFIER,
		Value:    "self",
		DataType: contract,
		Line:     line,
	}))
	for _, param := range params.Children {
		if param == nil {
			continue
		}
		fnParams.Children = append(fnParams.Children, p.newNode(ASTNode{
			Type:         NODE_IDENTIFIER,
			Value:        param.Value,
			DataType:     param.DataType,
			DefaultValue: param.DefaultValue,
			Line:         param.Line,
			Column:       param.Column,
		}))
	}

	fn := p.newNode(ASTNode{
		Type:     NODE_FUNCTION,
		Value:    defName,
		DataType: ret,
		Line:     line,
	})
	fn.Children = []*ASTNode{fnParams}

	p.recordKnownParams(fnParams)
	defer p.pushKnownVarFrame()()

	var savedFunctionRet string
	var savedFunctionScope map[string]string
	var savedInFunctionBody bool
	var savedFunctionName string
	var savedDeclaredVars map[string]int
	var savedAliased bool
	if p.LintMode {
		savedFunctionRet = p.currentFunctionRet
		savedFunctionScope = p.functionScope
		savedInFunctionBody = p.inFunctionBody
		savedFunctionName = p.currentFunctionName
		savedDeclaredVars = p.declaredVars
		savedAliased = p.scopeAliased
		p.declaredVars = make(map[string]int)
		p.scopeAliased = false
		p.currentFunctionRet = ret
		p.currentFunctionName = defName
		p.inFunctionBody = true
		p.functionScope = make(map[string]string)
		for _, param := range fnParams.Children {
			if param != nil {
				p.functionScope[param.Value] = param.DataType
			}
		}
	}

	p.functionDepth++
	p.blockDepth++
	if p.current().Type == TOKEN_NEWLINE {
		p.advance()
	}
	if p.current().Type == TOKEN_INDENT {
		p.advance()
	}
	body := p.parseBlockUntilEnd("function", line)
	p.functionDepth--

	if p.LintMode {
		p.currentFunctionRet = savedFunctionRet
		p.functionScope = savedFunctionScope
		p.inFunctionBody = savedInFunctionBody
		p.currentFunctionName = savedFunctionName
		p.declaredVars = savedDeclaredVars
		p.scopeAliased = savedAliased

		paramInfos := make([]ParameterInfo, 0, len(fnParams.Children))
		for _, param := range fnParams.Children {
			if param != nil {
				paramInfos = append(paramInfos, ParameterInfo{Name: param.Value, Type: param.DataType})
			}
		}
		returnTypes := []string{}
		if ret != "" && ret != "void" {
			returnTypes = []string{ret}
		}
		if existing, exists := p.functions[defName]; exists {
			p.recordErrorAtLine(fmt.Sprintf("Duplicate definition of contract default '%s.%s' (previously declared at line %d)", contract, method, existing.Line), line)
		}
		p.functions[defName] = &FunctionSignature{
			Name:         defName,
			Parameters:   paramInfos,
			ReturnTypes:  returnTypes,
			FunctionNode: fn,
			Line:         line,
		}
	}

	fn.Children = append(fn.Children, body)
	return fn
}

// parseContractParams parses `|name: type, ...|` without defaults. A
// parenthesized shared-type group `(a, b, c): T` (or legacy `(a, b, c: T)`)
// expands to one ordinary parameter per name.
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
		p.skipSignatureWhitespace()
		if p.current().Type == TOKEN_PIPE {
			break
		}
		if p.current().Type == TOKEN_LPAREN {
			group, ok := p.parseGroupedParams(false)
			for _, groupName := range group.names {
				params.Children = append(params.Children, p.newNode(ASTNode{
					Type:     NODE_IDENTIFIER,
					Value:    groupName.Value,
					DataType: group.typ,
					Line:     groupName.Line,
				}))
			}
			if !ok {
				for p.current().Type != TOKEN_PIPE && p.current().Type != TOKEN_COMMA && p.current().Type != TOKEN_EOF {
					p.advance()
				}
				if p.current().Type == TOKEN_COMMA {
					p.advance()
					p.skipSignatureWhitespace()
				}
				continue
			}
			p.skipSignatureWhitespace()
			if p.current().Type == TOKEN_COMMA {
				p.advance()
				p.skipSignatureWhitespace()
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
		p.skipSignatureWhitespace()
		if p.current().Type == TOKEN_COMMA {
			p.advance()
			p.skipSignatureWhitespace()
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
		m := ContractMethod{Name: f.Name, ReturnType: ret, Line: sd.Line, HasDefault: f.IsDefault}
		if f.IsDefault {
			m.DefaultName = MangleMethodName(name, f.Name) + "__default"
		}
		for i, pt := range params {
			m.Params = append(m.Params, ParameterInfo{Name: fmt.Sprintf("p%d", i), Type: pt})
		}
		cd.Methods = append(cd.Methods, m)
	}
	return cd
}
