package ahoy

import (
	"fmt"
	"strings"
)

// Sum types (`sum Name:`), desugared at parse time.
//
// A sum declaration becomes three things the compiler already knows how to
// emit: a tag enum (NameKind), a payload struct (Name) with a slot per
// variant field, and one associated constructor per variant. Payloads use
// definition syntax (TEXT|text: string|); construction stays call-shaped
// (Message.TEXT("hi")). Keeping the payload fields side by side (rather than
// in a C union) means autofree can free every field unconditionally —
// inactive fields are zero-initialized. Fields shared by variants with the
// same type occupy one slot; conflicting types are reported.
//
// The generated nodes are registered in the parser maps just like their
// hand-written equivalents, and are carried as children of one
// NODE_SUM_DECLARATION so the LSP and codegen walk them normally.

// sumVariant is one parsed variant arm: a name and its payload fields.
type sumVariant struct {
	name   string
	line   int
	fields []sumField
}

type sumField struct {
	name string
	typ  string
	line int
}

func (p *Parser) parseSumDeclaration() *ASTNode {
	startLine := p.current().Line
	p.advance() // contextual `sum` keyword
	nameToken := p.expect(TOKEN_IDENTIFIER)
	name := nameToken.Value
	if p.current().Type == TOKEN_ASSIGN {
		p.advance()
	}

	// Reuse the block conventions of struct/enum: an indented body runs to '$'.
	p.skipNewlines()
	if p.current().Type == TOKEN_INDENT {
		p.advance()
	}

	var variants []sumVariant
	seenVariants := make(map[string]bool)
	for p.current().Type != TOKEN_END && p.current().Type != TOKEN_EOF && p.current().Type != TOKEN_DEDENT {
		for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_SEMICOLON ||
			p.current().Type == TOKEN_COMMA || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
			p.advance()
		}
		if p.current().Type == TOKEN_END || p.current().Type == TOKEN_EOF {
			break
		}
		if p.current().Type != TOKEN_IDENTIFIER {
			errMsg := fmt.Sprintf("Expected a variant name in sum '%s' at line %d", name, p.current().Line)
			if p.LintMode {
				p.recordError(errMsg)
				p.advance()
				continue
			}
			panic(errMsg)
		}
		v := sumVariant{name: p.current().Value, line: p.current().Line}
		p.advance()

		// Payload fields use definition syntax, like a function header:
		//   TEXT|text: string|
		// Parentheses (the call spelling) are accepted for the first
		// iteration of the feature, but the docs and generated code use
		// pipes. Construction remains call-shaped: Message.TEXT("hi").
		closing := TOKEN_EOF
		closeText := ""
		switch p.current().Type {
		case TOKEN_PIPE:
			closing = TOKEN_PIPE
			closeText = "|"
			p.advance()
		case TOKEN_LPAREN:
			closing = TOKEN_RPAREN
			closeText = ")"
			p.advance()
			if p.LintMode {
				p.recordWarningAtLine(fmt.Sprintf("sum variant '%s' uses call parentheses; write %s|field: type| like a function definition", v.name, v.name), v.line, 1)
			}
		}

		seenFields := make(map[string]bool)
		if closing != TOKEN_EOF {
			for p.current().Type != closing && p.current().Type != TOKEN_EOF {
				for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_COMMA {
					p.advance()
				}
				if p.current().Type == closing {
					break
				}
				if p.current().Type != TOKEN_IDENTIFIER {
					errMsg := fmt.Sprintf("Expected a field name in variant '%s' at line %d", v.name, p.current().Line)
					if p.LintMode {
						p.recordError(errMsg)
						p.advance()
						continue
					}
					panic(errMsg)
				}
				fname := p.current().Value
				fl := p.current().Line
				p.advance()
				ftyp := "any"
				if p.current().Type == TOKEN_ASSIGN {
					p.advance()
					ftyp = p.parseComplexReturnType()
					// Sum payloads can reference another value (`Tree*`) the
					// same way struct fields do; without the pointer suffix a
					// recursive sum looks like a by-value infinite struct.
					ftyp = p.parsePointerSuffix(ftyp)
				}
				// `kind` is the generated tag slot, not a payload field.
				// Letting it through produced a duplicate C field and a
				// constructor that silently ignored the payload.
				if fname == "kind" {
					errMsg := fmt.Sprintf("sum '%s' variant '%s' cannot use field name 'kind': it is reserved for the generated tag", name, v.name)
					if p.LintMode {
						p.recordErrorAtLine(errMsg, fl)
						continue
					}
					panic(errMsg)
				}
				if seenFields[fname] {
					errMsg := fmt.Sprintf("sum '%s' variant '%s' declares field '%s' more than once", name, v.name, fname)
					if p.LintMode {
						p.recordErrorAtLine(errMsg, fl)
						continue
					}
					panic(errMsg)
				}
				seenFields[fname] = true
				v.fields = append(v.fields, sumField{name: fname, typ: ftyp, line: fl})
			}
			if p.current().Type == closing {
				p.advance()
			} else if p.LintMode {
				p.recordError(fmt.Sprintf("Expected '%s' after variant '%s' fields at line %d", closeText, v.name, v.line))
			} else {
				panic(fmt.Sprintf("Expected '%s' after variant '%s' fields", closeText, v.name))
			}
		}
		if seenVariants[v.name] {
			errMsg := fmt.Sprintf("Duplicate variant '%s' in sum '%s'", v.name, name)
			if p.LintMode {
				p.recordErrorAtLine(errMsg, v.line)
				continue
			}
			panic(errMsg)
		}
		seenVariants[v.name] = true
		variants = append(variants, v)
	}
	if p.current().Type == TOKEN_END {
		p.advance()
	} else if p.LintMode {
		p.recordErrorAtLine(fmt.Sprintf("Expected '$' to close sum '%s'", name), startLine)
	} else {
		panic(fmt.Sprintf("Expected '$' to close sum '%s'", name))
	}

	if len(variants) == 0 {
		errMsg := fmt.Sprintf("sum '%s' needs at least one variant", name)
		if p.LintMode {
			p.recordErrorAtLine(errMsg, startLine)
		} else {
			panic(errMsg)
		}
	}

	// The desugaring emits a payload struct named after the sum and a tag
	// enum named NameKind. Catch collisions in the front end instead of
	// letting the C compiler report a redefinition after codegen.
	conflict := func(kind, existing string) {
		errMsg := fmt.Sprintf("sum '%s' conflicts with existing %s '%s'", name, kind, existing)
		if p.LintMode {
			p.recordErrorAtLine(errMsg, startLine)
		} else {
			panic(errMsg)
		}
	}
	if _, exists := p.structs[name]; exists {
		conflict("struct", name)
	}
	if _, exists := p.enums[name]; exists {
		conflict("enum", name)
	}
	if _, exists := p.enums[name+"Kind"]; exists {
		conflict("enum", name+"Kind")
	}
	if _, exists := p.structs[name+"Kind"]; exists {
		conflict("struct", name+"Kind")
	}
	for _, v := range variants {
		if _, exists := p.functions[MangleMethodName(name, v.name)]; exists {
			conflict("function", MangleMethodName(name, v.name))
		}
	}

	return p.buildSumDeclarations(name, startLine, variants)
}

// buildSumDeclarations creates the tag enum, payload struct and constructors.
func (p *Parser) buildSumDeclarations(name string, line int, variants []sumVariant) *ASTNode {
	kindName := name + "Kind"
	if p.sums == nil {
		p.sums = make(map[string]bool)
	}
	p.sums[name] = true
	if p.sumDefs == nil {
		p.sumDefs = make(map[string]*SumDefinition)
	}
	sumDef := &SumDefinition{Name: name, Line: line}
	for _, v := range variants {
		sv := SumVariant{Name: v.name}
		for _, f := range v.fields {
			sv.Fields = append(sv.Fields, StructField{Name: f.name, Type: f.typ})
		}
		sumDef.Variants = append(sumDef.Variants, sv)
	}
	p.sumDefs[name] = sumDef

	// 1. tag enum
	enum := p.newNode(ASTNode{
		Type:     NODE_ENUM_DECLARATION,
		Value:    kindName,
		EnumType: "int",
		Line:     line,
	})
	var enumMembers []*ASTNode
	for _, v := range variants {
		m := p.newNode(ASTNode{Type: NODE_IDENTIFIER, Value: v.name, Line: v.line, Children: []*ASTNode{}})
		enum.Children = append(enum.Children, m)
		enumMembers = append(enumMembers, m)
	}
	if p.LintMode {
		p.enums[kindName] = &EnumDefinition{Name: kindName, Members: enumMembers, Line: line}
	}

	// 2. payload struct: tag first, then every variant's fields.
	strct := p.newNode(ASTNode{Type: NODE_STRUCT_DECLARATION, Value: name, DataType: "sum", Line: line})
	kindField := p.newNode(ASTNode{Type: NODE_IDENTIFIER, Value: "kind", DataType: kindName, Line: line})
	strct.Children = append(strct.Children, kindField)
	fields := []StructField{{Name: "kind", Type: kindName}}
	fieldTypes := map[string]string{"kind": kindName}
	for _, v := range variants {
		for _, f := range v.fields {
			// All variant payloads share one struct, so the same field name
			// can be shared when every variant declares the same type. A
			// conflicting type cannot be represented without per-variant
			// payload structs; report it instead of generating broken C.
			if existing, exists := fieldTypes[f.name]; exists {
				if sumFieldTypeKey(existing) == sumFieldTypeKey(f.typ) {
					continue
				}
				errMsg := fmt.Sprintf("sum '%s' reuses field '%s' with different types ('%s' and '%s'); rename one field", name, f.name, existing, f.typ)
				if p.LintMode {
					p.recordErrorAtLine(errMsg, f.line)
				} else {
					panic(errMsg)
				}
				continue
			}
			if sumFieldTypeKey(f.typ) == sumFieldTypeKey(name) {
				errMsg := fmt.Sprintf("sum '%s' payload field '%s' would contain '%s' by value (infinite size); use '%s*' or 'array[%s]'", name, f.name, name, name, name)
				if p.LintMode {
					p.recordErrorAtLine(errMsg, f.line)
				} else {
					panic(errMsg)
				}
				continue
			}
			fieldTypes[f.name] = f.typ
			fn := p.newNode(ASTNode{Type: NODE_IDENTIFIER, Value: f.name, DataType: f.typ, Line: f.line})
			if payloadZeroIsNull(f.typ) {
				// Inactive pointer-shaped payloads are NULL, not an inline
				// allocation. This matters in multi-TU builds: an
				// `AhoyArray`/`HashMap` default expands to sizeof(AhoyArray),
				// which is an incomplete type in the generated header TU.
				fn.DefaultValue = p.newNode(ASTNode{Type: NODE_NULL_LITERAL, Value: "null", Line: f.line})
			}
			strct.Children = append(strct.Children, fn)
			def := fn.DefaultValue
			if def == nil && payloadIsFunctionType(f.typ) {
				// Inactive function payloads are valid null closures. The
				// checker only needs a non-nil default to know the omission
				// is intentional; codegen emits (AhoyFn){0, 0}.
				def = p.newNode(ASTNode{Type: NODE_NULL_LITERAL, Value: "null", Line: f.line})
			}
			fields = append(fields, StructField{Name: f.name, Type: f.typ, DefaultValue: def})
		}
	}
	if p.LintMode {
		p.structs[name] = &StructDefinition{Name: name, Fields: fields, Line: line, IsSum: true}
	}

	// 3. constructors: Name.VARIANT |fields| Name: return Name{kind: .VARIANT, ...}
	container := p.newNode(ASTNode{
		Type:     NODE_SUM_DECLARATION,
		Value:    name,
		Children: []*ASTNode{enum, strct},
		Line:     line,
	})
	for _, v := range variants {
		ctor := p.buildSumConstructor(name, v)
		container.Children = append(container.Children, ctor)
		mangled := MangleMethodName(name, v.name)
		if p.LintMode {
			params := make([]ParameterInfo, 0, len(v.fields))
			for _, f := range v.fields {
				params = append(params, ParameterInfo{Name: f.name, Type: f.typ})
			}
			p.functions[mangled] = &FunctionSignature{
				Name:         mangled,
				Parameters:   params,
				ReturnTypes:  []string{name},
				FunctionNode: ctor,
				Line:         v.line,
			}
		}
	}
	return container
}

func sumFieldTypeKey(typ string) string {
	t := strings.TrimSpace(typ)
	t = strings.TrimPrefix(t, "struct:")
	t = strings.TrimSpace(t)
	return t
}

func payloadZeroIsNull(typ string) bool {
	t := strings.TrimSpace(typ)
	if strings.HasSuffix(t, "*") {
		return true
	}
	if t == "array" || strings.HasPrefix(t, "array[") || strings.HasPrefix(t, "array<") {
		return true
	}
	if t == "dict" || strings.HasPrefix(t, "dict[") || strings.HasPrefix(t, "dict<") {
		return true
	}
	if t == "buffer" || strings.HasPrefix(t, "buffer[") {
		return true
	}
	if t == "any" {
		return true
	}
	return false
}

func payloadIsFunctionType(typ string) bool {
	t := strings.TrimSpace(typ)
	return t == "fn" || strings.HasPrefix(t, "fn|")
}

func (p *Parser) buildSumConstructor(name string, v sumVariant) *ASTNode {
	mangled := MangleMethodName(name, v.name)
	fn := p.newNode(ASTNode{
		Type:     NODE_FUNCTION,
		Value:    mangled,
		DataType: name,
		Method:   &MethodInfo{Receiver: NormalizeReceiverType(name), Name: v.name, Associated: true},
		Line:     v.line,
	})

	params := p.newNode(ASTNode{Type: NODE_BLOCK, Line: v.line})
	for _, f := range v.fields {
		params.Children = append(params.Children, p.newNode(ASTNode{
			Type: NODE_IDENTIFIER, Value: f.name, DataType: f.typ, Line: f.line,
		}))
	}

	lit := p.newNode(ASTNode{
		Type: NODE_OBJECT_LITERAL, DataType: "object", Value: name, Line: v.line,
		IsSumConstructor: true,
		Children: []*ASTNode{
			p.newNode(ASTNode{
				Type: NODE_OBJECT_PROPERTY, Value: "kind", Line: v.line,
				Children: []*ASTNode{p.newNode(ASTNode{Type: NODE_IDENTIFIER, Value: "." + v.name, Line: v.line})},
			}),
		},
	})
	for _, f := range v.fields {
		lit.Children = append(lit.Children, p.newNode(ASTNode{
			Type: NODE_OBJECT_PROPERTY, Value: f.name, Line: f.line,
			Children: []*ASTNode{p.newNode(ASTNode{Type: NODE_IDENTIFIER, Value: f.name, Line: f.line})},
		}))
	}

	ret := p.newNode(ASTNode{
		Type: NODE_RETURN_STATEMENT, Line: v.line,
		Children: []*ASTNode{lit},
	})
	body := p.newNode(ASTNode{
		Type: NODE_BLOCK, Line: v.line,
		Children: []*ASTNode{ret},
	})
	fn.Children = []*ASTNode{params, body}
	return fn
}

// substituteSumType replaces whole-word type parameters in a field spelling:
// T -> int, array[T] -> array[int], dict[string, T] -> dict[string, int].
func substituteSumType(spelling string, subs map[string]string) string {
	var b strings.Builder
	for i := 0; i < len(spelling); {
		ch := spelling[i]
		isWord := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') || ch == '_'
		if !isWord {
			b.WriteByte(ch)
			i++
			continue
		}
		j := i
		for j < len(spelling) {
			c := spelling[j]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
				(c >= '0' && c <= '9') || c == '_') {
				break
			}
			j++
		}
		word := spelling[i:j]
		if repl, ok := subs[word]; ok {
			b.WriteString(repl)
		} else {
			b.WriteString(word)
		}
		i = j
	}
	return b.String()
}
