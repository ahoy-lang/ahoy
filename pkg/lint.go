package ahoy

import (
	"context"
	"strings"
	"sync"
)

// lintASTChunkPool recycles node storage for validation parses whose AST is
// discarded immediately after checking. Public parse entry points never put
// chunks back, so their ASTs remain valid for callers. A mutex-protected free
// list (rather than sync.Pool) keeps chunks across the GCs that a large compile
// triggers. The free list is capped so long-lived LSP processes do not retain an
// unbounded high-water mark.
var lintASTChunkPool = struct {
	sync.Mutex
	free []*astChunk
}{}

const maxLintASTChunks = 512 // 64 MiB of reusable 128-byte AST nodes

func getLintASTChunk() *astChunk {
	lintASTChunkPool.Lock()
	n := len(lintASTChunkPool.free)
	if n == 0 {
		lintASTChunkPool.Unlock()
		return nil
	}
	chunk := lintASTChunkPool.free[n-1]
	lintASTChunkPool.free = lintASTChunkPool.free[:n-1]
	lintASTChunkPool.Unlock()
	return chunk
}

func recycleLintParserAST(p *Parser) {
	if p == nil {
		return
	}
	lintASTChunkPool.Lock()
	defer lintASTChunkPool.Unlock()
	for _, chunk := range p.astChunks {
		clear(chunk.nodes[:chunk.used])
		chunk.used = 0
		if len(lintASTChunkPool.free) < maxLintASTChunks {
			lintASTChunkPool.free = append(lintASTChunkPool.free, chunk)
		}
	}
	p.astChunks = nil
	p.astChunk = nil
}

// Public parse entry points.
//
// These live here rather than in parser.go, which is large enough that some
// tooling refuses to analyze it and then serves stale type information for the
// whole package - including these exported functions.
//
// Parse/ParseWithPath are for code generation. ParseLint/ParseLintWithPath/
// ParseLintWithPathInProgram are for validation: they collect diagnostics
// instead of panicking, and they run the semantic checks.

// newParser constructs a parser with the maps and scopes every parse mode
// needs. lintMode selects diagnostic collection (LintMode=true) instead of the
// panic-on-error behaviour used by code generation.
func newParser(tokens []Token, sourceFilePath string, lintMode bool) *Parser {
	return &Parser{
		tokens:              tokens,
		pos:                 0,
		LintMode:            lintMode,
		Errors:              []ParseError{},
		variableTypes:       make(map[string]string),
		constants:           make(map[string]int),
		constantsInMain:     make(map[string]bool),
		constantUsages:      make(map[string][]int),
		declaredVars:        make(map[string]int),
		globalVars:          make(map[string]int),
		functionScopeStack:  make([]map[string]string, 0),
		structs:             make(map[string]*StructDefinition),
		soaStructs:          make(map[string]bool),
		contracts:           make(map[string]*ContractDefinition),
		sums:                make(map[string]bool),
		sumDefs:             make(map[string]*SumDefinition),
		enums:               make(map[string]*EnumDefinition),
		typeAliases:         make(map[string]string),
		distinctTypes:       make(map[string]string),
		objectLiterals:      make(map[string]map[string]bool),
		dictKeys:            make(map[string]map[string]bool),
		globalDictKeys:      make(map[string]bool),
		currentFunctionRet:  "",
		currentFunctionName: "",
		functionScope:       make(map[string]string),
		functions:           make(map[string]*FunctionSignature),
		arrayLengths:        make(map[string]ArrayInfo),
		cHeaders:            make(map[string]*CHeaderInfo),
		cHeaderGlobal:       &CHeaderInfo{Functions: make(map[string]*CFunction), Enums: make(map[string]*CEnum), Defines: make(map[string]*CDefine), Structs: make(map[string]*CStruct)},
		blockDepth:          0,
		loopVarScopes:       make([]map[string]string, 0),
		functionDepth:       0,
		hasProgramDecl:      false,
		inFunctionBody:      false,
		sourceFilePath:      sourceFilePath,
		zeroArgFunctions:    make(map[string]bool),
	}
}

func Parse(tokens []Token) *ASTNode {
	parser := newParser(tokens, "", false)
	ast := parser.parseProgram()
	stampNodeFiles(ast, "")
	return ast
}

func ParseWithPath(tokens []Token, sourceFilePath string) *ASTNode {
	parser := newParser(tokens, sourceFilePath, false)
	ast := parser.parseProgram()
	stampNodeFiles(ast, sourceFilePath)
	return ast
}

// ParseSyntaxWithPath parses a file in lint mode without running the semantic
// checks. It is for tools that must discover a program's imports and declared
// names before the real whole-program lint pass: the semantic checks are where
// names from imported files would otherwise be reported as undefined, and
// generating those suggestions is expensive.
func ParseSyntaxWithPath(tokens []Token, sourceFilePath string) (*ASTNode, []ParseError) {
	return ParseSyntaxWithPathContext(context.Background(), tokens, sourceFilePath)
}

// ParseSyntaxWithPathContext is the cancellable syntax-only entry point used
// by long-lived editor tools. Cancellation is reported as a parse diagnostic
// and a nil AST; callers can also inspect their context's Err.
func ParseSyntaxWithPathContext(ctx context.Context, tokens []Token, sourceFilePath string) (ast *ASTNode, diagnostics []ParseError) {
	if ctx == nil {
		ctx = context.Background()
	}
	parser := newParser(tokens, sourceFilePath, true)
	parser.parseCtx = ctx
	defer func() {
		if r := recover(); r != nil {
			if cancelled, ok := r.(parseCancellation); ok {
				ast = nil
				diagnostics = append(parser.Errors, ParseError{Message: "Parsing cancelled: " + cancelled.err.Error(), Line: 1, Column: 1})
				return
			}
			panic(r)
		}
	}()
	parser.checkParseBudgetNow()
	ast = parser.parseProgram()
	parser.checkParseBudgetNow()
	stampErrorFiles(parser.Errors, sourceFilePath)
	stampNodeFiles(ast, sourceFilePath)
	diagnostics = finalizeDiagnostics(parser.Errors, tokens)
	return ast, diagnostics
}

func ParseLint(tokens []Token) (*ASTNode, []ParseError) {
	return parseLint(tokens, "", nil, nil)
}

func ParseLintWithPath(tokens []Token, sourceFilePath string) (*ASTNode, []ParseError) {
	return ParseLintWithPathContext(context.Background(), tokens, sourceFilePath)
}

func ParseLintWithPathContext(ctx context.Context, tokens []Token, sourceFilePath string) (*ASTNode, []ParseError) {
	return parseLintContext(ctx, tokens, sourceFilePath, nil, nil)
}

// ParseLintWithPathInProgram is ParseLintWithPath for a file that belongs to a
// multi-file program. Names declared by the program's other files are treated
// as already defined, so a function that is used in one file and declared in
// another is not reported as undefined. programMethods carries the other
// files' methods the same way, so method calls validate across files.
func ParseLintWithPathInProgram(tokens []Token, sourceFilePath string, programNames []string, programMethods map[string]map[string]*MethodEntry, programFunctions ...map[string]*FunctionSignature) (*ASTNode, []ParseError) {
	return parseLint(tokens, sourceFilePath, programNames, programMethods, programFunctions...)
}

// ParseLintWithPathInProgramTypes is ParseLintWithPathInProgram plus the
// program-wide struct and enum tables. A checker is built per file, so without
// the sibling files' type tables a method declared away from its struct (or a
// function-valued struct field called from another file) looks undefined even
// though code generation merges the whole package. nil means "only this file".
func ParseLintWithPathInProgramTypes(tokens []Token, sourceFilePath string, programNames []string, programMethods map[string]map[string]*MethodEntry, programStructs map[string]*StructDefinition, programEnums map[string]*EnumDefinition, programFunctions ...map[string]*FunctionSignature) (*ASTNode, []ParseError) {
	return ParseLintWithPathInProgramTypesContext(context.Background(), tokens, sourceFilePath, programNames, programMethods, programStructs, programEnums, programFunctions...)
}

func ParseLintWithPathInProgramTypesContext(ctx context.Context, tokens []Token, sourceFilePath string, programNames []string, programMethods map[string]map[string]*MethodEntry, programStructs map[string]*StructDefinition, programEnums map[string]*EnumDefinition, programFunctions ...map[string]*FunctionSignature) (*ASTNode, []ParseError) {
	return parseLintTypesContext(ctx, tokens, sourceFilePath, programNames, programMethods, programStructs, programEnums, programFunctions...)
}

// parseLint builds a validation parser, parses, runs the semantic checks, and
// stamps the source file onto the resulting diagnostics.
func parseLint(tokens []Token, sourceFilePath string, programNames []string, programMethods map[string]map[string]*MethodEntry, programFunctions ...map[string]*FunctionSignature) (*ASTNode, []ParseError) {
	return parseLintContext(context.Background(), tokens, sourceFilePath, programNames, programMethods, programFunctions...)
}

func parseLintContext(ctx context.Context, tokens []Token, sourceFilePath string, programNames []string, programMethods map[string]map[string]*MethodEntry, programFunctions ...map[string]*FunctionSignature) (*ASTNode, []ParseError) {
	return parseLintTypesContext(ctx, tokens, sourceFilePath, programNames, programMethods, nil, nil, programFunctions...)
}

func parseLintTypes(tokens []Token, sourceFilePath string, programNames []string, programMethods map[string]map[string]*MethodEntry, programStructs map[string]*StructDefinition, programEnums map[string]*EnumDefinition, programFunctions ...map[string]*FunctionSignature) (*ASTNode, []ParseError) {
	return parseLintTypesContext(context.Background(), tokens, sourceFilePath, programNames, programMethods, programStructs, programEnums, programFunctions...)
}

func parseLintTypesContext(ctx context.Context, tokens []Token, sourceFilePath string, programNames []string, programMethods map[string]map[string]*MethodEntry, programStructs map[string]*StructDefinition, programEnums map[string]*EnumDefinition, programFunctions ...map[string]*FunctionSignature) (*ASTNode, []ParseError) {
	return parseLintTypesInternal(tokens, sourceFilePath, programNames, programMethods, programStructs, programEnums, programFunctions, false, ctx)
}

// ValidateSemanticsWithPathInProgramTypes runs the same parse and semantic
// checks as ParseLintWithPathInProgramTypes, but discards and recycles the AST
// before returning. The compiler's whole-program validation only needs the
// diagnostics; reusing node chunks avoids allocating and GC'ing a second full
// AST for every source file on cold builds.
func ValidateSemanticsWithPathInProgramTypes(tokens []Token, sourceFilePath string, programNames []string, programMethods map[string]map[string]*MethodEntry, programStructs map[string]*StructDefinition, programEnums map[string]*EnumDefinition, programFunctions ...map[string]*FunctionSignature) []ParseError {
	_, diagnostics := parseLintTypesInternal(tokens, sourceFilePath, programNames, programMethods, programStructs, programEnums, programFunctions, true, context.Background())
	return diagnostics
}

func parseLintTypesInternal(tokens []Token, sourceFilePath string, programNames []string, programMethods map[string]map[string]*MethodEntry, programStructs map[string]*StructDefinition, programEnums map[string]*EnumDefinition, programFunctions []map[string]*FunctionSignature, recycleAST bool, ctx context.Context) (ast *ASTNode, diagnostics []ParseError) {
	if ctx == nil {
		ctx = context.Background()
	}
	parser := newParser(tokens, sourceFilePath, true)
	parser.parseCtx = ctx
	parser.recycleAST = recycleAST
	defer func() {
		if r := recover(); r != nil {
			if cancelled, ok := r.(parseCancellation); ok {
				ast = nil
				diagnostics = append(parser.Errors, ParseError{Message: "Parsing cancelled: " + cancelled.err.Error(), Line: 1, Column: 1})
				return
			}
			panic(r)
		}
	}()
	if recycleAST {
		defer recycleLintParserAST(parser)
	}
	if len(programNames) > 0 {
		parser.programNames = make(map[string]bool, len(programNames))
		for _, name := range programNames {
			parser.programNames[name] = true
		}
	}
	parser.checkParseBudgetNow()
	ast = parser.parseProgram()
	// File-level namespaces resolve locally before the semantic checks, so a
	// standalone lint (`-lint -f file.ahoy`, no program declaration) sees the
	// same mangled names a merged build does. Idempotent: a second pass finds
	// no namespace declaration and plain mangled calls.
	nsBefore := make(map[string]*FunctionSignature, len(parser.functions))
	for k, v := range parser.functions {
		nsBefore[k] = v
	}
	nsEnums := make(map[string]*EnumDefinition, len(parser.enums))
	for k, v := range parser.enums {
		nsEnums[k] = v
	}
	nsStructs := make(map[string]*StructDefinition, len(parser.structs))
	for k, v := range parser.structs {
		nsStructs[k] = v
	}
	nsSums := make(map[string]bool, len(parser.sums))
	for k, v := range parser.sums {
		nsSums[k] = v
	}
	nsAliases := make(map[string]string, len(parser.typeAliases))
	for k, v := range parser.typeAliases {
		nsAliases[k] = v
	}
	nsDistinct := make(map[string]string, len(parser.distinctTypes))
	for k, v := range parser.distinctTypes {
		nsDistinct[k] = v
	}
	if nsDiags := NormalizeNamespaces([]*ASTNode{ast}); len(nsDiags) > 0 {
		parser.Errors = append(parser.Errors, nsDiags...)
	}
	// Declarations were renamed after the parser registered them: register
	// the mangled functions/types/enums too so the checks resolve them here.
	for _, ch := range ast.Children {
		if ch == nil {
			continue
		}
		idx := strings.LastIndex(ch.Value, "__")
		if idx < 0 {
			continue
		}
		short := ch.Value[idx+2:]
		switch ch.Type {
		case NODE_FUNCTION:
			if sig, ok := nsBefore[short]; ok {
				parser.functions[ch.Value] = sig
			}
		case NODE_STRUCT_DECLARATION:
			if def, ok := nsStructs[short]; ok {
				parser.structs[ch.Value] = def
			}
		case NODE_ENUM_DECLARATION:
			if def, ok := nsEnums[short]; ok {
				parser.enums[ch.Value] = def
			}
		case NODE_SUM_DECLARATION:
			if nsSums[short] {
				parser.sums[ch.Value] = true
			}
			// The generated tag enum and payload struct live inside the sum.
			for _, sub := range ch.Children {
				if sub == nil {
					continue
				}
				old := sub.Value
				if len(old) > idx+2 {
					old = old[idx+2:]
				}
				if sub.Type == NODE_STRUCT_DECLARATION {
					if def, ok := nsStructs[old]; ok {
						parser.structs[sub.Value] = def
					}
				}
				if sub.Type == NODE_ENUM_DECLARATION {
					if def, ok := nsEnums[old]; ok {
						parser.enums[sub.Value] = def
					}
				}
			}
		case NODE_ALIAS_DECLARATION:
			if base, ok := nsAliases[short]; ok {
				parser.typeAliases[ch.Value] = base
			}
		case NODE_DISTINCT_DECLARATION:
			if base, ok := nsDistinct[short]; ok {
				parser.distinctTypes[ch.Value] = base
			}
		}
	}
	// Lint keeps the short-name world for diagnostics: the checker resolves
	// local method calls by the receiver written in the source, so alias the
	// mangled declarations under their short names and restore method
	// receivers. Codegen uses the package AST (mangled) instead.
	for name, def := range nsStructs {
		if _, ok := parser.structs[name]; !ok {
			parser.structs[name] = def
		}
	}
	for name, def := range nsEnums {
		if _, ok := parser.enums[name]; !ok {
			parser.enums[name] = def
		}
	}
	for _, ch := range ast.Children {
		if ch == nil || ch.Type != NODE_FUNCTION || ch.Method == nil {
			continue
		}
		recv := ch.Method.Receiver
		idx := strings.LastIndex(recv, "__")
		if idx < 0 {
			continue
		}
		shortRecv := recv[idx+2:]
		ch.Method.Receiver = shortRecv
		ch.Value = MangleMethodName(shortRecv, ch.Method.Name)
	}
	// Seed the sibling files' type tables. Local declarations win so a file's
	// own diagnostics still point at the right definition.
	for name, def := range programStructs {
		if _, exists := parser.structs[name]; !exists {
			parser.structs[name] = def
		}
	}
	for name, def := range programEnums {
		if _, exists := parser.enums[name]; !exists {
			parser.enums[name] = def
		}
	}
	parser.checkSemantics(ast, programNames, programMethods, programFunctions...)
	parser.checkParseBudgetNow()
	stampErrorFiles(parser.Errors, sourceFilePath)
	stampNodeFiles(ast, sourceFilePath)
	diagnostics = finalizeDiagnostics(parser.Errors, tokens)
	return ast, diagnostics
}
