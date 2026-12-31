package typedir

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	ahoy "ahoy"
)

// enabledDefines gates `when NAME then ... $` blocks. The compiler sets it
// from -D flags before lowering.
var enabledDefines = map[string]bool{}

func SetDefines(defines []string) {
	enabledDefines = map[string]bool{}
	for _, name := range defines {
		enabledDefines[name] = true
	}
}

type builder struct {
	source          string
	program         *Program
	funcs           map[string]*Function
	structs         map[string]*StructDef
	enums           map[string]*EnumDef
	sums            map[string]*SumDef
	methods         map[string]map[string]*Function
	contracts       map[string]bool
	contractDefs    map[string]*ContractDef
	cstructs        map[string]*CStructDef
	cVoidFuncs      map[string]bool
	headerData      map[string]string
	cFuncResults    map[string]string
	cCFuncs         map[string]cFuncInfo
	voidBuiltins    map[string]bool
	globals         map[string]Type
	statics         map[string]Type
	lambdaBindings  map[string]string
	taskRoots       map[string]bool
	aliases         map[string]string
	returnPaths     map[string]string
	funcParams      map[string][]string
	calleeAliases   map[string][][2]string
	importedFuncs   map[string]bool
	lambdaCount     int
	tupleTempCount  int
	switchExprCount int
	externalHint    Type
	current         *Function
	scopes          []map[string]Type
	scopePool       []map[string]Type
	context         Position
	exprChunks      []*exprChunk
}

// exprChunk provides stable storage for lowered expressions. Expressions have
// program lifetime but are created one at a time during lowering; allocating
// them in fixed chunks removes hundreds of thousands of tiny GC objects from a
// large build. Pointers into a chunk stay valid because chunks are never moved
// or grown.
const exprChunkSize = 256

type exprChunk struct {
	values [exprChunkSize]Expr
	used   int
}

func (b *builder) newExpr(value Expr) *Expr {
	n := len(b.exprChunks)
	if n == 0 || b.exprChunks[n-1].used == len(b.exprChunks[n-1].values) {
		b.exprChunks = append(b.exprChunks, &exprChunk{})
		n = len(b.exprChunks)
	}
	chunk := b.exprChunks[n-1]
	expr := &chunk.values[chunk.used]
	chunk.used++
	*expr = value
	return expr
}

// Build lowers a parsed Ahoy AST into the typed IR.
//
// The first version intentionally supports self-contained scalar programs:
// functions, parameters, locals, assignments, calls, returns, if/else, while,
// and integer range loops. Unsupported syntax is reported explicitly so the
// experimental backend never silently changes program meaning.
func Build(ast *ahoy.ASTNode, sourceFile string, packageASTs ...*ahoy.ASTNode) (*Program, error) {
	return BuildWithCache(ast, sourceFile, nil, packageASTs...)
}

// BuildWithCache lowers a program, reusing cached function bodies when their
// source file and the program-wide declarations are unchanged.
func BuildWithCache(ast *ahoy.ASTNode, sourceFile string, cache LowerCache, packageASTs ...*ahoy.ASTNode) (*Program, error) {
	if ast == nil {
		return nil, &Error{Pos: Position{File: sourceFile}, Msg: "cannot lower a nil AST"}
	}
	all := ast
	importedFuncNames := []string{}
	for _, imported := range packageASTs {
		if imported == nil {
			continue
		}
		for _, child := range topLevelDeclarations(imported) {
			if child.Type == ahoy.NODE_FUNCTION {
				importedFuncNames = append(importedFuncNames, child.Value)
			}
		}
	}
	if len(packageASTs) > 0 {
		children := append([]*ahoy.ASTNode{}, ast.Children...)
		seenFiles := map[string]bool{}
		for _, child := range topLevelDeclarations(ast) {
			if child.File != "" {
				seenFiles[child.File] = true
			}
		}
		for _, imported := range packageASTs {
			if imported == nil {
				continue
			}
			for _, child := range topLevelDeclarations(imported) {
				if child.File != "" && seenFiles[child.File] {
					continue
				}
				if child.File != "" {
					seenFiles[child.File] = true
				}
				if child.Type == ahoy.NODE_FUNCTION {
					importedFuncNames = append(importedFuncNames, child.Value)
				}
				children = append(children, child)
			}
		}
		all = &ahoy.ASTNode{Children: children}
	}
	b := &builder{
		source:       sourceFile,
		program:      &Program{SourceFile: sourceFile},
		funcs:        make(map[string]*Function),
		structs:      make(map[string]*StructDef),
		enums:        make(map[string]*EnumDef),
		sums:         make(map[string]*SumDef),
		methods:      map[string]map[string]*Function{},
		contracts:    map[string]bool{},
		contractDefs: map[string]*ContractDef{},
		cstructs:     map[string]*CStructDef{},
		cVoidFuncs:   map[string]bool{},
		cFuncResults: map[string]string{},
		cCFuncs:      map[string]cFuncInfo{},
		voidBuiltins: map[string]bool{
			"sb_add": true, "sb_add_int": true, "sb_add_float": true, "sb_free": true,
			"clipboard_set": true, "proc_kill": true, "unload_file_text": true,
			"ahoy_pool_dump": true, "AhoyReleaseNode": true, "ahoy_scene_arena_swap": true,
		},
		globals:        make(map[string]Type),
		statics:        make(map[string]Type),
		lambdaBindings: map[string]string{},
		taskRoots:      map[string]bool{},
		aliases:        map[string]string{},
		returnPaths:    map[string]string{},
		funcParams:     map[string][]string{},
		calleeAliases:  map[string][][2]string{},
		importedFuncs:  map[string]bool{},
	}
	for _, name := range importedFuncNames {
		b.importedFuncs[name] = true
	}
	sk, hasSkeletonCache := cache.(skeletonCache)
	key := ""
	if hasSkeletonCache {
		key = "skel-v" + lowerSkeletonVersion + "|" + astDeclFingerprint(all) + "|" + definesFingerprint()
	}
	skeletonOK := false
	if hasSkeletonCache {
		if saved, hit := sk.LookupSkeleton(key); hit {
			saved.restore(b)
			skeletonOK = true
		}
	}
	if !skeletonOK {
		if declarationScanHook != nil {
			declarationScanHook()
		}
		b.collectInterproceduralAliases(all)
		for _, child := range topLevelDeclarations(all) {
			if child.Type == ahoy.NODE_CONSTANT_DECLARATION {
				name := strings.TrimSuffix(strings.TrimSpace(child.Value), "::")
				typ, err := b.resolveType(child.DataType)
				if err != nil || !typ.IsValueType() || len(child.Children) != 1 {
					return nil, b.errorf(child, "unsupported constant %q", child.Value)
				}
				init, err := b.lowerExpr(child.Children[0])
				if err != nil {
					return nil, err
				}
				b.globals[name] = typ
				b.program.Globals = append(b.program.Globals, &GlobalVar{
					Name: name, Type: typ, IsConst: true, Init: init, Position: b.pos(child),
				})
			}
		}
		for _, child := range all.Children {
			if child.Type == ahoy.NODE_IMPORT_STATEMENT {
				path := child.Value
				if !filepath.IsAbs(path) && child.File != "" {
					path = filepath.Join(filepath.Dir(child.File), path)
				}
				b.program.Imports = append(b.program.Imports, filepath.Clean(path))
			}
		}
		b.collectCHeaderFuncs()
		if err := b.collectCStructs(); err != nil {
			return nil, err
		}
		if err := b.collectContracts(all); err != nil {
			return nil, err
		}
		if err := b.collectSums(all); err != nil {
			return nil, err
		}
		if err := b.collectEnums(all); err != nil {
			return nil, err
		}
		if err := b.collectStructs(all); err != nil {
			return nil, err
		}
		if err := b.collectGlobals(all); err != nil {
			return nil, err
		}
		if err := b.collectFunctions(all); err != nil {
			return nil, err
		}
		if hasSkeletonCache {
			sk.StoreSkeleton(key, snapshotSkeleton(b))
		}
	}
	knownStructs = map[string]bool{}
	for name := range b.structs {
		knownStructs[name] = true
	}
	knownContracts = map[string]bool{}
	for name := range b.contractDefs {
		knownContracts[name] = true
	}
	declFingerprint := ""
	fileHashes := map[string]string{}
	if cache != nil {
		declFingerprint = programDeclFingerprint(b.program)
	}
	for _, child := range all.Children {
		if child.Type == ahoy.NODE_PROGRAM_DECLARATION || child.Type == ahoy.NODE_STRUCT_DECLARATION ||
			child.Type == ahoy.NODE_ENUM_DECLARATION || child.Type == ahoy.NODE_SUM_DECLARATION ||
			child.Type == ahoy.NODE_CONTRACT_DECLARATION ||
			child.Type == ahoy.NODE_IMPORT_STATEMENT ||
			child.Type == ahoy.NODE_VARIABLE_DECLARATION ||
			child.Type == ahoy.NODE_CONSTANT_DECLARATION ||
			child.Type == ahoy.NODE_GROUPED_CONSTANT_DECLARATION {
			continue
		}
		fn, ok := b.funcs[child.Value]
		if child.Type != ahoy.NODE_FUNCTION || !ok {
			return nil, b.unsupported(child, "top-level declaration")
		}
		cacheKey := ""
		if cache != nil {
			file := child.File
			if file == "" {
				file = sourceFile
			}
			cacheKey = functionLowerKey(fn, file, declFingerprint, sourceFileHash(file, fileHashes))
		}
		lStart := len(b.program.Lambdas)
		sStart := len(b.program.Statics)
		wStart := len(b.program.SwitchExprs)
		if cacheKey != "" {
			if cached, hit := cache.Lookup(cacheKey); hit && !hasUnregisteredCall(cached.Body, b.funcs) {
				b.program.CachedBodies++
				fn.Body = cached.Body
				fn.Lambdas = cached.Lambdas
				fn.Statics = cached.Statics
				fn.SwitchExprs = cached.SwitchExprs
				fn.Optimized = cached.Optimized
				b.bumpTupleTempCount(fn.Body)
				b.appendBodyExtras(fn)
				b.program.Functions = append(b.program.Functions, fn)
				continue
			}
		}
		body, err := b.lowerFunction(fn, child)
		if err != nil {
			return nil, err
		}
		fn.Body = body
		fn.Lambdas = append([]*Lambda(nil), b.program.Lambdas[lStart:]...)
		fn.Statics = append([]*StaticVar(nil), b.program.Statics[sStart:]...)
		fn.SwitchExprs = append([]*SwitchExprFunc(nil), b.program.SwitchExprs[wStart:]...)
		b.bumpNameCounters()
		if cacheKey != "" && !hasUnregisteredCall(fn.Body, b.funcs) {
			cache.Store(cacheKey, fn)
		}
		b.program.Functions = append(b.program.Functions, fn)
	}
	b.program.Main = b.funcs["main"]
	if b.program.Main == nil {
		return nil, &Error{Pos: Position{File: sourceFile}, Msg: "typed IR requires a main function"}
	}
	if len(b.program.Main.Params) != 0 || b.program.Main.Result != TypeVoid {
		return nil, &Error{Pos: b.program.Main.Position, Msg: "main must have no parameters and return void"}
	}
	if err := b.program.Verify(); err != nil {
		return nil, err
	}
	return b.program, nil
}

// appendBodyExtras restores program-level artifacts generated while lowering a
// cached function body. Without this, generated C references helpers that are
// never defined.
func (b *builder) appendBodyExtras(fn *Function) {
	b.program.Lambdas = append(b.program.Lambdas, fn.Lambdas...)
	b.program.Statics = append(b.program.Statics, fn.Statics...)
	b.program.SwitchExprs = append(b.program.SwitchExprs, fn.SwitchExprs...)
	b.bumpNameCounters()
}

func (b *builder) bumpNameCounters() {
	if n := len(b.program.Lambdas); n > b.lambdaCount {
		b.lambdaCount = n
	}
	if n := len(b.program.SwitchExprs); n > b.switchExprCount {
		b.switchExprCount = n
	}
}

// bumpTupleTempCount keeps generated temporary names identical whether bodies
// are lowered or restored from cache. Tuple temporaries are function-local, so
// this only affects output stability, never semantics.
func (b *builder) bumpTupleTempCount(stmts []Stmt) {
	for i := range stmts {
		s := &stmts[i]
		if strings.HasPrefix(s.Name, "__tuple_tmp") {
			if n, err := strconv.Atoi(strings.TrimPrefix(s.Name, "__tuple_tmp")); err == nil && n > b.tupleTempCount {
				b.tupleTempCount = n
			}
		}
		b.bumpTupleTempCount(s.Body)
		b.bumpTupleTempCount(s.Else)
		for j := range s.Cases {
			b.bumpTupleTempCount(s.Cases[j].Body)
		}
	}
}

// collectCStructs reads typedef struct declarations from imported headers so
// Ahoy can construct them and pass them to imported C functions.
// astPath names the storage an AST expression denotes, mirroring exprPath in
// the lowered IR. It is used by the program-wide alias pre-pass.
func astPath(n *ahoy.ASTNode) string {
	if n == nil {
		return ""
	}
	switch n.Type {
	case ahoy.NODE_IDENTIFIER:
		return n.Value
	case ahoy.NODE_MEMBER_ACCESS:
		if len(n.Children) > 0 {
			if base := astPath(n.Children[0]); base != "" {
				return base + "." + n.Value
			}
		}
	case ahoy.NODE_ARRAY_ACCESS:
		if n.Value != "" {
			return n.Value + "[]"
		}
	}
	return ""
}

// collectInterproceduralAliases seeds the alias map from return values and
// call arguments across the whole program. A function returning one of its
// parameters (or a field of it) aliases the caller's result with that storage;
// parameter aliases flow from every call site.
func (b *builder) applyCalleeAliases(call *Expr) {
	for _, pair := range b.calleeAliases[call.Value] {
		params := b.funcParams[call.Value]
		targetIndex := -1
		for i, param := range params {
			if param == pair[0] {
				targetIndex = i
				break
			}
		}
		if targetIndex < 0 || targetIndex >= len(call.Args) {
			continue
		}
		targetPath := exprPath(call.Args[targetIndex])
		if targetPath == "" {
			continue
		}
		resolved := pair[1]
		for i, param := range params {
			if i >= len(call.Args) {
				break
			}
			argPath := exprPath(call.Args[i])
			if argPath == "" {
				continue
			}
			for _, suffix := range []string{param + ".", param + "[]", param} {
				if strings.HasPrefix(resolved, suffix) {
					resolved = argPath + strings.TrimPrefix(resolved, param)
					break
				}
			}
		}
		b.aliasUnion(targetPath, resolved)
	}
}

func (b *builder) unionCallResult(target string, call *Expr) {
	ret, ok := b.returnPaths[call.Value]
	if !ok || ret == "" {
		return
	}
	params := b.funcParams[call.Value]
	for i, param := range params {
		if ret != param && !strings.HasPrefix(ret, param+".") && !strings.HasPrefix(ret, param+"[]") {
			continue
		}
		if i >= len(call.Args) {
			break
		}
		if argPath := exprPath(call.Args[i]); argPath != "" {
			b.aliasUnion(target, argPath+strings.TrimPrefix(ret, param))
			return
		}
	}
	// A return of a global or literal has no per-call-site storage to map.
}

func (b *builder) aliasUnion(left, right string) {
	leftRoot := canonicalPath(left, b.aliases)
	rightRoot := canonicalPath(right, b.aliases)
	if leftRoot != rightRoot && leftRoot != "" && rightRoot != "" {
		b.aliases[leftRoot] = rightRoot
	}
}

func (b *builder) collectInterproceduralAliases(ast *ahoy.ASTNode) {
	params := map[string][]string{}
	returns := map[string]string{}
	for _, fn := range ast.Children {
		if fn.Type != ahoy.NODE_FUNCTION || len(fn.Children) < 2 {
			continue
		}
		names := []string{}
		if fn.Children[0] != nil {
			for _, param := range fn.Children[0].Children {
				names = append(names, param.Value)
			}
		}
		params[fn.Value] = names
		var walk func(*ahoy.ASTNode)
		walk = func(n *ahoy.ASTNode) {
			if n == nil {
				return
			}
			if n.Type == ahoy.NODE_RETURN_STATEMENT && len(n.Children) == 1 {
				if path := astPath(n.Children[0]); path != "" {
					returns[fn.Value] = path
				}
			}
			for _, child := range n.Children {
				walk(child)
			}
		}
		walk(fn.Children[1])
		var scanAssignments func(*ahoy.ASTNode)
		scanAssignments = func(n *ahoy.ASTNode) {
			if n == nil {
				return
			}
			if n.Type == ahoy.NODE_ASSIGNMENT && len(n.Children) == 2 &&
				n.Children[0].Type == ahoy.NODE_IDENTIFIER {
				target := n.Children[0].Value
				for _, param := range names {
					if target == param {
						if path := astPath(n.Children[1]); path != "" {
							b.calleeAliases[fn.Value] = append(b.calleeAliases[fn.Value], [2]string{target, path})
						}
						break
					}
				}
			}
			for _, child := range n.Children {
				scanAssignments(child)
			}
		}
		scanAssignments(fn.Children[1])
	}
	// Aliases are resolved at each call site, not merged globally, so two
	// calls to the same function with different storage do not over-join.
	b.returnPaths = returns
	b.funcParams = params
}

// headerFiles resolves imported headers plus quoted local includes so C
// declarations from nested headers are visible to the typed-IR front end.
func (b *builder) headerFiles() []string {
	seen := map[string]bool{}
	out := []string{}
	if b.headerData == nil {
		b.headerData = map[string]string{}
	}
	var walk func(string)
	walk = func(path string) {
		if path == "" || seen[path] || !strings.HasSuffix(path, ".h") {
			return
		}
		seen[path] = true
		data, err := os.ReadFile(path)
		if err != nil {
			return
		}
		text := string(data)
		b.headerData[path] = text
		out = append(out, path)
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "#include") {
				continue
			}
			open := strings.IndexByte(line, '"')
			if open < 0 {
				continue
			}
			rest := line[open+1:]
			close := strings.IndexByte(rest, '"')
			if close < 0 || !strings.HasSuffix(rest[:close], ".h") {
				continue
			}
			nested := rest[:close]
			if !filepath.IsAbs(nested) {
				nested = filepath.Join(filepath.Dir(path), nested)
			}
			walk(filepath.Clean(nested))
		}
	}
	for _, header := range b.program.Imports {
		walk(header)
	}
	return out
}

type cFuncInfo struct {
	name   string
	result string
}

func normCFuncName(name string) string {
	return strings.ReplaceAll(strings.ToLower(name), "_", "")
}

func cTypeSpelling(s string) bool {
	hasAlpha := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			hasAlpha = true
			continue
		}
		if c == ' ' || c == '*' || c == '_' || (c >= '0' && c <= '9') {
			continue
		}
		return false
	}
	return hasAlpha
}

func cIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			continue
		}
		return false
	}
	return true
}

var cDeclModifiers = map[string]bool{
	"static": true, "extern": true, "RLAPI": true, "RAYLIB_API": true,
	"AHOY_API": true, "inline": true, "const": true,
	"return": true, "if": true, "while": true, "for": true, "else": true,
	"switch": true, "sizeof": true, "do": true, "typedef": true,
	"struct": true, "enum": true, "union": true,
}

var cDeclPrefixes = []string{"static ", "extern ", "RLAPI ", "RAYLIB_API ", "AHOY_API ", "inline "}

// collectCHeaderFuncs uses a single line-based pass instead of regexes: the
// complex regex backtracking was the largest cost in cold code generation.
func (b *builder) collectCHeaderFuncs() {
	for _, path := range b.headerFiles() {
		for _, raw := range strings.Split(b.headerData[path], "\n") {
			line := strings.TrimSpace(raw)
			if line == "" || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "*") || strings.HasPrefix(line, "/*") || strings.HasPrefix(line, "#") {
				continue
			}
			for {
				stripped := false
				for _, prefix := range cDeclPrefixes {
					if strings.HasPrefix(line, prefix) {
						line = strings.TrimSpace(strings.TrimPrefix(line, prefix))
						stripped = true
						break
					}
				}
				if !stripped {
					break
				}
			}
			open := strings.IndexByte(line, '(')
			if open <= 0 {
				continue
			}
			head := strings.Fields(strings.TrimSpace(line[:open]))
			if len(head) < 2 {
				continue
			}
			name := head[len(head)-1]
			if !cIdent(name) {
				continue
			}
			result := strings.Join(head[:len(head)-1], " ")
			if !cTypeSpelling(result) {
				continue
			}
			if result == "void" {
				b.cVoidFuncs[name] = true
				b.cCFuncs[normCFuncName(name)] = cFuncInfo{name: name, result: "void"}
				continue
			}
			if cDeclModifiers[result] {
				continue
			}
			b.cFuncResults[name] = result
			b.cCFuncs[normCFuncName(name)] = cFuncInfo{name: name, result: result}
		}
	}
}

func (b *builder) collectCStructs() error {
	structPattern := regexp.MustCompile(`(?s)typedef\s+struct\s+([A-Za-z_][A-Za-z0-9_]*)?\s*\{([^}]*)\}\s*([A-Za-z_][A-Za-z0-9_]*)\s*;`)
	fieldPattern := regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_ \t*]*?)\s+([A-Za-z_][A-Za-z0-9_]*)\s*;`)
	for _, path := range b.headerFiles() {
		data := b.headerData[path]
		if strings.Contains(data, "typedef struct") {
			for _, match := range structPattern.FindAllStringSubmatch(data, -1) {
				tag, alias := match[1], match[3]
				name := alias
				if name == "" {
					name = tag
				}
				if name == "" || b.cstructs[name] != nil {
					continue
				}
				def := &CStructDef{Name: name}
				if tag != "" {
					def.CType = "struct " + tag
				} else {
					def.CType = alias
				}
				for _, field := range fieldPattern.FindAllStringSubmatch(match[2], -1) {
					typeName := strings.TrimSpace(field[1])
					if typeName == "" || typeName == "struct" {
						continue
					}
					typ, err := normalizeType(typeName)
					if err != nil || !typ.IsScalar() {
						if err != nil {
							continue
						}
						typ = CStructType(typeName, "struct "+typeName)
					}
					def.Fields = append(def.Fields, StructField{Name: field[2], Type: typ})
				}
				b.cstructs[name] = def
				b.program.CStructs = append(b.program.CStructs, def)
			}
		}
		// `typedef Texture Texture2D;` style aliases.
		for _, raw := range strings.Split(data, "\n") {
			line := strings.TrimSpace(raw)
			if !strings.HasPrefix(line, "typedef ") || !strings.HasSuffix(line, ";") {
				continue
			}
			fields := strings.Fields(strings.TrimSuffix(strings.TrimPrefix(line, "typedef "), ";"))
			if len(fields) != 2 {
				continue
			}
			base, alias := fields[0], fields[1]
			if b.cstructs[alias] != nil {
				continue
			}
			if existing := b.cstructs[base]; existing != nil {
				aliasDef := &CStructDef{Name: alias, CType: alias, Fields: existing.Fields}
				b.cstructs[alias] = aliasDef
				b.program.CStructs = append(b.program.CStructs, aliasDef)
			}
		}
	}
	return nil
}

func (b *builder) collectContracts(ast *ahoy.ASTNode) error {
	for _, node := range topLevelDeclarations(ast) {
		if node.Type != ahoy.NODE_CONTRACT_DECLARATION {
			continue
		}
		b.contracts[node.Value] = true
		def := &ContractDef{Name: node.Value, Methods: map[string]Type{}, Position: b.pos(node)}
		for _, child := range node.Children {
			if child.Type != ahoy.NODE_STRUCT_DECLARATION || child.DataType != "contract" {
				continue
			}
			for _, field := range child.Children {
				signature, err := b.resolveType(field.DataType)
				if err != nil || !signature.IsFunc() {
					return b.errorf(field, "unsupported contract method signature %q", field.DataType)
				}
				params, result := signature.FuncParts()
				mapped := make([]Type, 0, len(params))
				for _, param := range params {
					if !param.IsValueType() {
						param, _ = b.resolveType(string(param))
					}
					mapped = append(mapped, param)
				}
				if result != TypeVoid && !result.IsValueType() {
					result, _ = b.resolveType(string(result))
				}
				signature = FuncType(mapped, result)
				def.Methods[field.Value] = signature
			}
		}
		// Concrete implementations are discovered from Contract.from(value)
		// sites. Only object literals are supported here; that covers the
		// common construction pattern and keeps dispatch fully static.
		seen := map[string]bool{}
		var visit func(*ahoy.ASTNode)
		visit = func(n *ahoy.ASTNode) {
			if n == nil {
				return
			}
			if n.Type == ahoy.NODE_METHOD_CALL && n.Value == "from" && len(n.Children) > 0 &&
				n.Children[0].Type == ahoy.NODE_IDENTIFIER && n.Children[0].Value == node.Value &&
				len(n.Children) > 1 && len(n.Children[1].Children) == 1 {
				value := n.Children[1].Children[0]
				if value.Type == ahoy.NODE_OBJECT_LITERAL && !seen[value.Value] {
					seen[value.Value] = true
					def.Implementations = append(def.Implementations, value.Value)
				}
			}
			for _, child := range n.Children {
				visit(child)
			}
		}
		visit(ast)
		b.contractDefs[node.Value] = def
		b.program.Contracts = append(b.program.Contracts, def)
	}
	return nil
}

func (b *builder) collectSums(ast *ahoy.ASTNode) error {
	for _, node := range topLevelDeclarations(ast) {
		if node.Type != ahoy.NODE_SUM_DECLARATION {
			continue
		}
		if _, exists := b.sums[node.Value]; exists {
			return b.errorf(node, "duplicate sum %q", node.Value)
		}
		var enumNode, structNode *ahoy.ASTNode
		for _, child := range node.Children {
			if child.Type == ahoy.NODE_ENUM_DECLARATION {
				enumNode = child
			} else if child.Type == ahoy.NODE_STRUCT_DECLARATION && child.DataType == "sum" {
				structNode = child
			}
		}
		if enumNode == nil || structNode == nil {
			return b.errorf(node, "sum %q has no generated kind enum or payload struct", node.Value)
		}
		kindName := node.Value + "Kind"
		b.enums[kindName] = &EnumDef{Name: kindName, Position: b.pos(enumNode)}
		for _, member := range enumNode.Children {
			b.enums[kindName].Members = append(b.enums[kindName].Members, member.Value)
		}
		def := &SumDef{Name: node.Value, Position: b.pos(node)}
		for _, member := range enumNode.Children {
			variant := SumVariant{Name: member.Value}
			for _, child := range node.Children {
				if child.Type != ahoy.NODE_FUNCTION || child.Value != node.Value+"_"+member.Value {
					continue
				}
				if len(child.Children) == 0 || child.Children[0] == nil {
					continue
				}
				seen := map[string]bool{}
				for _, param := range child.Children[0].Children {
					typ, err := b.resolveType(param.DataType)
					if err != nil || !typ.IsValueType() || seen[param.Value] {
						return b.errorf(param, "unsupported sum variant field %q", param.Value)
					}
					seen[param.Value] = true
					variant.Fields = append(variant.Fields, StructField{
						Name: param.Value, Type: typ, Position: b.pos(param),
					})
				}
			}
			def.Variants = append(def.Variants, variant)
		}

		// The payload struct stores the tag plus the union of all variant
		// fields, which is exactly what the legacy generator emits.
		structDef := &StructDef{Name: node.Value, Position: b.pos(node)}
		fieldSeen := map[string]bool{}
		for _, field := range structNode.Children {
			typ, err := b.resolveType(field.DataType)
			if err != nil || !typ.IsValueType() {
				typ = TypeInt // generated kind enum is lowered as int
			}
			if fieldSeen[field.Value] {
				return b.errorf(field, "duplicate sum payload field %q", field.Value)
			}
			fieldSeen[field.Value] = true
			structDef.Fields = append(structDef.Fields, StructField{
				Name: field.Value, Type: typ, Position: b.pos(field),
			})
		}
		b.structs[node.Value] = structDef
		b.program.Structs = append(b.program.Structs, structDef)
		b.sums[node.Value] = def
		b.program.Sums = append(b.program.Sums, def)
	}
	return nil
}

func (b *builder) collectEnums(ast *ahoy.ASTNode) error {
	for _, node := range topLevelDeclarations(ast) {
		if node.Type != ahoy.NODE_ENUM_DECLARATION {
			continue
		}
		if _, exists := b.enums[node.Value]; exists {
			return b.errorf(node, "duplicate enum %q", node.Value)
		}
		def := &EnumDef{Name: node.Value, Position: b.pos(node)}
		seen := map[string]bool{}
		for _, member := range node.Children {
			if member.Value == "" || seen[member.Value] {
				return b.errorf(member, "duplicate or unnamed member in enum %q", node.Value)
			}
			seen[member.Value] = true
			def.Members = append(def.Members, member.Value)
		}
		b.enums[node.Value] = def
		b.program.Enums = append(b.program.Enums, def)
	}
	return nil
}

// collectGlobals lowers top-level variable declarations in source order so a
// later initializer may refer to an earlier global.
func (b *builder) collectGlobals(ast *ahoy.ASTNode) error {
	for _, node := range topLevelDeclarations(ast) {
		if node.Type != ahoy.NODE_VARIABLE_DECLARATION && node.Type != ahoy.NODE_CONSTANT_DECLARATION {
			continue
		}
		if _, exists := b.globals[node.Value]; exists {
			continue
		}
		if len(node.Children) != 1 {
			return b.errorf(node, "global %q needs one initializer", node.Value)
		}
		typ, err := b.resolveType(node.DataType)
		if err != nil || !typ.IsValueType() {
			return b.errorf(node, "unsupported global type %q", node.DataType)
		}
		init, err := b.lowerExpr(node.Children[0])
		if err != nil {
			return err
		}
		init = coerceExpected(init, typ)
		if !compatible(typ, init.Type) {
			return b.errorf(node, "global %q has type %s but initializer has %s", node.Value, typ, init.Type)
		}
		b.globals[node.Value] = typ
		b.program.Globals = append(b.program.Globals, &GlobalVar{
			Name: node.Value, Type: typ, IsConst: node.Type == ahoy.NODE_CONSTANT_DECLARATION,
			Init: init, Position: b.pos(node),
		})
	}
	return nil
}

func (b *builder) collectStructs(ast *ahoy.ASTNode) error {
	// Register every struct name first. Fields can reference structs declared
	// later in the same program (Assets holds array[MeshLibItem]); resolving
	// in file order made those look like unknown C structs and produced
	// struct/cstruct mismatches in the typed IR.
	type pendingStruct struct {
		node *ahoy.ASTNode
		def  *StructDef
	}
	var pending []pendingStruct
	for _, node := range topLevelDeclarations(ast) {
		if node.Type != ahoy.NODE_STRUCT_DECLARATION {
			continue
		}
		if _, exists := b.structs[node.Value]; exists {
			return b.errorf(node, "duplicate struct %q", node.Value)
		}
		def := &StructDef{Name: node.Value, Position: b.pos(node), IsSoa: node.DataType == "soa"}
		b.structs[node.Value] = def
		b.program.Structs = append(b.program.Structs, def)
		pending = append(pending, pendingStruct{node: node, def: def})
	}
	for _, p := range pending {
		seen := map[string]bool{}
		for _, field := range p.node.Children {
			if field.Value == "" || seen[field.Value] {
				return b.errorf(field, "duplicate or unnamed field in struct %q", p.node.Value)
			}
			fieldType := field.DataType
			if p.def.IsSoa && strings.HasPrefix(fieldType, "soa_col[") && strings.HasSuffix(fieldType, "]") {
				fieldType = strings.TrimSuffix(strings.TrimPrefix(fieldType, "soa_col["), "]")
			}
			typ, err := b.resolveType(fieldType)
			if err != nil || !typ.IsValueType() {
				return b.errorf(field, "unsupported field type %q in struct %q", field.DataType, p.node.Value)
			}
			if p.def.IsSoa {
				typ = ArrayType(typ)
			}
			var defaultExpr *Expr
			if field.DefaultValue != nil {
				if lowered, err := b.lowerExprFor(field.DefaultValue, typ); err == nil {
					defaultExpr = lowered
				}
			}
			seen[field.Value] = true
			p.def.Fields = append(p.def.Fields, StructField{Name: field.Value, Type: typ, Default: defaultExpr, Position: b.pos(field)})
		}
	}
	return nil
}

// resolveType turns a source type name into an IR type, consulting struct
// declarations for named aggregate types.
func (b *builder) resolveResultType(name string) (Type, error) {
	parts := strings.Split(name, ",")
	if len(parts) == 1 {
		return b.resolveType(name)
	}
	out := make([]Type, 0, len(parts))
	for _, part := range parts {
		typ, err := b.resolveType(part)
		if err != nil || !typ.IsValueType() {
			return TypeVoid, fmt.Errorf("unsupported multiple return type %q", strings.TrimSpace(part))
		}
		out = append(out, typ)
	}
	return TupleType(out), nil
}

func (b *builder) resolveType(name string) (Type, error) {
	trimmed := strings.TrimSpace(name)
	if strings.HasSuffix(trimmed, "*") && trimmed != "char*" && trimmed != "const char*" {
		element, err := b.resolveType(strings.TrimSpace(strings.TrimSuffix(trimmed, "*")))
		if err != nil {
			return "", err
		}
		return PtrType(element), nil
	}
	typ, err := normalizeType(name)
	if err != nil {
		return "", err
	}
	if typ.IsValueType() || typ == TypeVoid || typ == TypeAny {
		if typ.IsContainer() {
			element := typ.Element()
			if !element.IsValueType() {
				raw := string(element)
				if def, ok := b.structs[raw]; ok {
					typ = WithElement(typ, StructType(def.Name))
				} else if def, ok := b.cstructs[raw]; ok {
					typ = WithElement(typ, CStructType(def.Name, def.CType))
				} else if resolved, err := b.resolveType(raw); err == nil && resolved.IsValueType() {
					typ = WithElement(typ, resolved)
				}
			}
		}
		return typ, nil
	}
	if def, ok := b.cstructs[name]; ok {
		return CStructType(def.Name, def.CType), nil
	}
	if def, ok := b.contractDefs[name]; ok {
		return ContractType(def.Name), nil
	}
	if _, ok := b.structs[name]; ok {
		return StructType(name), nil
	}
	if _, ok := b.enums[name]; ok {
		return TypeInt, nil
	}
	trimmed = strings.TrimSpace(name)
	if len(trimmed) > 0 {
		// Unknown named types come from imported C headers. Use the name as
		// the C spelling; uppercase names are conventionally tagged structs.
		if trimmed[0] >= 'A' && trimmed[0] <= 'Z' {
			return CStructType(trimmed, "struct "+trimmed), nil
		}
		return CStructType(trimmed, trimmed), nil
	}
	return typ, nil
}

func (b *builder) collectFunctions(ast *ahoy.ASTNode) error {
	for _, node := range topLevelDeclarations(ast) {
		switch node.Type {
		case ahoy.NODE_PROGRAM_DECLARATION, ahoy.NODE_STRUCT_DECLARATION,
			ahoy.NODE_ENUM_DECLARATION, ahoy.NODE_SUM_DECLARATION,
			ahoy.NODE_CONTRACT_DECLARATION, ahoy.NODE_IMPORT_STATEMENT,
			ahoy.NODE_CONSTANT_DECLARATION, ahoy.NODE_VARIABLE_DECLARATION,
			ahoy.NODE_GROUPED_CONSTANT_DECLARATION:
			continue
		case ahoy.NODE_FUNCTION:
			if _, exists := b.funcs[node.Value]; exists {
				return b.errorf(node, "duplicate function %q", node.Value)
			}
			if len(node.Children) < 2 {
				return b.errorf(node, "function %q has no body", node.Value)
			}
			result, err := b.resolveResultType(node.DataType)
			if err == nil && result != TypeVoid && result != TypeAny && !result.IsValueType() && !result.IsTuple() {
				result, _ = b.resolveType(string(result))
			}
			if err != nil || result == TypeAny ||
				(result != TypeVoid && !result.IsValueType() && !result.IsTuple()) {
				return b.errorf(node, "inferred or unsupported return type %q; write an explicit scalar or tuple type", node.DataType)
			}
			fn := &Function{Name: node.Value, Result: result, Position: b.pos(node)}
			params := node.Children[0]
			if params != nil {
				for _, p := range params.Children {
					typ, err := b.resolveType(p.DataType)
					if err == nil && !typ.IsValueType() {
						typ, _ = b.resolveType(string(typ))
					}
					if err != nil || !typ.IsValueType() {
						return b.errorf(p, "unsupported parameter type %q", p.DataType)
					}
					var defaultValue *Expr
					if p.DefaultValue != nil {
						defaultValue, err = b.lowerExpr(p.DefaultValue)
						if err != nil {
							return err
						}
						defaultValue = coerceExpected(defaultValue, typ)
						if !compatible(typ, defaultValue.Type) {
							return b.errorf(p, "default for %q has type %s, want %s", p.Value, defaultValue.Type, typ)
						}
					}
					fn.Params = append(fn.Params, Parameter{
						Name: p.Value, Type: typ, Default: defaultValue, Position: b.pos(p),
					})
				}
			}
			b.funcs[fn.Name] = fn
			if node.Method != nil {
				receiver := node.Method.Receiver
				if b.methods[receiver] == nil {
					b.methods[receiver] = map[string]*Function{}
				}
				b.methods[receiver][node.Method.Name] = fn
			}
		default:
			return b.unsupported(node, "top-level declaration")
		}
	}
	return nil
}

func (b *builder) lowerFunction(fn *Function, node *ahoy.ASTNode) ([]Stmt, error) {
	b.current = fn
	b.statics = map[string]Type{}
	b.lambdaBindings = map[string]string{}
	b.taskRoots = map[string]bool{}
	for _, scope := range b.scopes {
		clear(scope)
		b.scopePool = append(b.scopePool, scope)
	}
	b.scopes = b.scopes[:0]
	b.pushScope()
	for _, param := range fn.Params {
		b.scopes[0][param.Name] = param.Type
	}
	body := node.Children[1]
	if body == nil || body.Type != ahoy.NODE_BLOCK {
		return nil, b.errorf(node, "function %q body is not a block", fn.Name)
	}
	return b.lowerStmts(body.Children)
}

func stmtIsSpawn(stmt *Stmt) bool {
	return stmt != nil && stmt.Kind == StmtExpr && stmt.Expr != nil &&
		stmt.Expr.Kind == ExprSpawn && len(stmt.Expr.Args) == 1 &&
		stmt.Expr.Args[0].Kind == ExprCall
}

// exprPath names the storage an expression denotes: "xs", "holder.child",
// "grid[]". Container element paths deliberately drop the index so a task
// writing one element joins before reads of any element.
func exprPath(expr *Expr) string {
	if expr == nil {
		return ""
	}
	switch expr.Kind {
	case ExprVar:
		return expr.Value
	case ExprMember:
		base := exprPath(expr.Args[0])
		if base == "" {
			return ""
		}
		return base + "." + expr.Value
	case ExprIndex:
		base := exprPath(expr.Args[0])
		if base == "" {
			return ""
		}
		return base + "[]"
	}
	return ""
}

func canonicalPath(path string, aliases map[string]string) string {
	// Alias chains are short and acyclic in practice; a bounded walk avoids
	// allocating a map on every call in the hot root-analysis path.
	for i := 0; i < 64; i++ {
		next, ok := aliases[path]
		if !ok || next == path {
			return path
		}
		path = next
	}
	return path
}

func pathTouchesRoot(path string, roots map[string]bool, aliases map[string]string) bool {
	for path != "" {
		if roots[canonicalPath(path, aliases)] {
			return true
		}
		i := strings.LastIndexAny(path, ".[]")
		if i < 0 {
			break
		}
		path = path[:i]
	}
	return false
}

func exprTouchesRoots(expr *Expr, roots map[string]bool, aliases map[string]string) bool {
	if expr == nil {
		return false
	}
	if pathTouchesRoot(exprPath(expr), roots, aliases) {
		return true
	}
	for _, arg := range expr.Args {
		if exprTouchesRoots(arg, roots, aliases) {
			return true
		}
	}
	return false
}

func stmtTouchesRoots(stmt *Stmt, roots map[string]bool, aliases map[string]string) bool {
	if stmt == nil || stmt.Kind == StmtJoin {
		return false
	}
	if stmt.Kind == StmtExpr && stmt.Expr != nil && stmt.Expr.Kind == ExprCall &&
		(stmt.Expr.Value == "ahoy_task_count" || stmt.Expr.Value == "ahoy_wait") {
		return false
	}
	if stmt.Kind == StmtAssign && pathTouchesRoot(stmt.Name, roots, aliases) {
		return true
	}
	if exprTouchesRoots(stmt.Expr, roots, aliases) || exprTouchesRoots(stmt.Index, roots, aliases) ||
		exprTouchesRoots(stmt.End, roots, aliases) {
		return true
	}
	for i := range stmt.Body {
		if stmtTouchesRoots(&stmt.Body[i], roots, aliases) {
			return true
		}
	}
	for i := range stmt.Else {
		if stmtTouchesRoots(&stmt.Else[i], roots, aliases) {
			return true
		}
	}
	for _, arm := range stmt.Cases {
		for i := range arm.Body {
			if stmtTouchesRoots(&arm.Body[i], roots, aliases) {
				return true
			}
		}
	}
	return false
}

// topLevelDeclarations returns declarations from the entry file and from
// imported Ahoy packages, which the parser nests under import nodes.
func topLevelDeclarations(ast *ahoy.ASTNode) []*ahoy.ASTNode {
	out := []*ahoy.ASTNode{}
	var walk func(*ahoy.ASTNode)
	walk = func(n *ahoy.ASTNode) {
		for _, child := range n.Children {
			switch child.Type {
			case ahoy.NODE_IMPORT_STATEMENT:
				walk(child)
			case ahoy.NODE_GROUPED_CONSTANT_DECLARATION:
				// A grouped constant is one source declaration but several
				// ordinary constants. Flatten it so globals lower exactly as
				// if the names had been written one per line.
				out = append(out, child.Children...)
			default:
				out = append(out, child)
			}
		}
	}
	walk(ast)
	return out
}

func (b *builder) lowerStmts(nodes []*ahoy.ASTNode) ([]Stmt, error) {
	out := make([]Stmt, 0, len(nodes))
	for _, node := range nodes {
		stmt, err := b.lowerStmt(node)
		if err != nil {
			return nil, err
		}
		if stmt != nil {
			if stmtIsSpawn(stmt) {
				paths := []string{}
				conflict := false
				for _, arg := range stmt.Expr.Args[0].Args {
					if arg.Kind == ExprVar {
						if path := exprPath(arg); path != "" {
							canonical := canonicalPath(path, b.aliases)
							paths = append(paths, canonical)
							if b.taskRoots[canonical] {
								conflict = true
							}
						}
					}
				}
				if conflict {
					// Same storage as an outstanding task: serialize writers.
					out = append(out, Stmt{Kind: StmtJoin, Position: stmt.Position})
					b.taskRoots = map[string]bool{}
				}
				for _, path := range paths {
					b.taskRoots[path] = true
				}
				if len(paths) > 0 {
					stmt.Expr.Root = paths[0]
				}
				out = append(out, *stmt)
				continue
			}
			if len(b.taskRoots) > 0 && stmtTouchesRoots(stmt, b.taskRoots, b.aliases) {
				out = append(out, Stmt{Kind: StmtJoin, Position: stmt.Position})
				b.taskRoots = map[string]bool{}
			}
			out = append(out, *stmt)
		}
	}
	return out, nil
}

func (b *builder) lowerScope(nodes []*ahoy.ASTNode) ([]Stmt, error) {
	b.pushScope()
	stmts, err := b.lowerStmts(nodes)
	b.popScope()
	return stmts, err
}

func (b *builder) lowerStmt(node *ahoy.ASTNode) (*Stmt, error) {
	if node == nil {
		return nil, nil
	}
	previousContext := b.context
	b.context = b.pos(node)
	defer func() { b.context = previousContext }()
	switch node.Type {
	case ahoy.NODE_BLOCK:
		stmts, err := b.lowerScope(node.Children)
		if err != nil {
			return nil, err
		}
		return &Stmt{Kind: StmtBlock, Body: stmts, Position: b.pos(node)}, nil
	case ahoy.NODE_UNSAFE_BLOCK:
		// unsafe is a permission marker in Ahoy. The operations themselves are
		// still lowered and typed normally.
		if len(node.Children) != 1 {
			return nil, b.errorf(node, "unsafe block has no body")
		}
		return b.lowerStmt(node.Children[0])
	case ahoy.NODE_VARIABLE_DECLARATION:
		if len(node.Children) != 1 {
			return nil, b.errorf(node, "local declaration needs one initializer")
		}
		if _, exists := b.scopes[len(b.scopes)-1][node.Value]; exists {
			return nil, b.errorf(node, "local %q is already declared in this scope", node.Value)
		}
		typ, err := b.resolveType(node.DataType)
		if err != nil {
			return nil, err
		}
		init, err := b.lowerExprFor(node.Children[0], typ)
		if err != nil {
			return nil, err
		}
		if node.DataType == "" {
			typ = init.Type
			if !typ.IsValueType() {
				typ = TypeInt
			}
		}
		if b.contracts[node.DataType] && init.Type.IsContract() {
			typ = init.Type
		}
		if typ == TypeAny || !typ.IsValueType() {
			return nil, b.errorf(node, "unsupported local %q type %q", node.Value, node.DataType)
		}
		init = coerceExpected(init, typ)
		if init.Type == TypeVoid || !compatible(typ, init.Type) {
			return nil, b.errorf(node, "local %q has type %s but initializer has %s", node.Value, typ, init.Type)
		}
		b.declare(node.Value, typ)
		if path := exprPath(init); path != "" && path != node.Value {
			b.aliasUnion(node.Value, path)
		}
		if init.Kind == ExprCall {
			if _, isUserFunction := b.funcs[init.Value]; isUserFunction {
				b.unionCallResult(node.Value, init)
			}
		}
		if init.Kind == ExprCall && init.Value == "view" && len(init.Args) > 0 {
			if path := exprPath(init.Args[0]); path != "" && path != node.Value {
				b.aliasUnion(node.Value, path)
			}
		}
		if typ.IsFunc() && init.Kind == ExprLambda {
			b.lambdaBindings[node.Value] = init.Value
		}
		if node.IsStatic {
			if b.current == nil {
				return nil, b.errorf(node, "static local outside a function")
			}
			b.statics[node.Value] = typ
			b.program.Statics = append(b.program.Statics, &StaticVar{
				Name: node.Value, Function: b.current.Name, Type: typ,
				Init: init, Position: b.pos(node),
			})
			return &Stmt{Kind: StmtDecl, Name: node.Value, Type: typ,
				Expr: init, IsStatic: true, Position: b.pos(node)}, nil
		}
		return &Stmt{Kind: StmtDecl, Name: node.Value, Type: typ, Expr: init, Position: b.pos(node)}, nil
	case ahoy.NODE_ASSIGNMENT:
		var target *ahoy.ASTNode
		var value *ahoy.ASTNode
		name := ""
		member := ""
		var baseType Type
		var memberType Type
		var base *Expr
		var index *Expr
		var typ Type
		if len(node.Children) == 1 && node.Value != "" {
			name = node.Value
			value = node.Children[0]
		} else if len(node.Children) == 2 {
			target = node.Children[0]
			value = node.Children[1]
			if target.Type == ahoy.NODE_ARRAY_ACCESS && target.Value == "" {
				indexExpr, err := b.lowerIndex(target)
				if err != nil {
					return nil, err
				}
				base = indexExpr
				typ = indexExpr.Type
				memberType = typ
			} else if target.Type == ahoy.NODE_DICT_ACCESS {
				dictType, ok := b.lookup(target.Value)
				if !ok || !dictType.IsDict() {
					return nil, b.errorf(target, "assignment to unknown dictionary %q", target.Value)
				}
				if len(target.Children) != 1 {
					return nil, b.unsupported(target, "dictionary assignment form")
				}
				key, err := b.lowerExpr(target.Children[0])
				if err != nil {
					return nil, err
				}
				keyType, _ := dictType.DictParts()
				key = coerceExpected(key, keyType)
				if !compatible(keyType, key.Type) {
					return nil, b.errorf(target, "dictionary key has type %s, want %s", key.Type, keyType)
				}
				name = target.Value
				index = key
				baseType = dictType
			} else if target.Type == ahoy.NODE_ARRAY_ACCESS {
				arrayType, ok := b.lookup(target.Value)
				if !ok || !arrayType.IsContainer() {
					return nil, b.errorf(target, "assignment to unknown container %q", target.Value)
				}
				if len(target.Children) != 1 {
					return nil, b.unsupported(target, "array assignment form")
				}
				idx, err := b.lowerExpr(target.Children[0])
				if err != nil {
					return nil, err
				}
				if !numericLike(idx.Type) {
					return nil, b.errorf(target, "array index has type %s, want int", idx.Type)
				}
				name = target.Value
				index = idx
			} else if target.Type == ahoy.NODE_MEMBER_ACCESS {
				receiver, err := b.lowerExpr(target.Children[0])
				if err != nil {
					return nil, err
				}
				if !(receiver.Type.IsStruct() || receiver.Type.IsCStruct() || receiver.Type.IsPtr()) {
					return nil, b.errorf(target, "member assignment receiver has type %s, want struct", receiver.Type)
				}
				fieldExpr, err := b.lowerMember(target)
				if err != nil {
					return nil, err
				}
				if receiver.Kind == ExprVar {
					name = receiver.Value
				}
				base = receiver
				member = fieldExpr.Value
				memberType = fieldExpr.Type
				baseType = receiver.Type
			} else if target.Type == ahoy.NODE_IDENTIFIER {
				name = target.Value
			} else {
				return nil, b.unsupported(target, "assignment target (only locals, array elements, and struct fields are supported)")
			}
		} else {
			return nil, b.unsupported(node, "assignment form")
		}
		lookupType, ok := b.lookup(name)
		if ok {
			typ = lookupType
		}
		if member != "" {
			// A nested receiver is an expression, not a local name.
			typ = memberType
			ok = true
		}
		if base != nil && member == "" && index == nil {
			// SoA column assignment writes through an expression lvalue.
			ok = true
		}
		if ok && index != nil {
			if baseType.IsDict() {
				_, typ = baseType.DictParts()
			} else {
				typ = typ.Element()
			}
		}
		if ok && member != "" {
			typ = memberType
		}
		if !ok {
			return nil, b.errorf(target, "assignment to undeclared local %q", name)
		}
		rhs, err := b.lowerExprFor(value, typ)
		if err != nil {
			return nil, err
		}
		rhs = coerceExpected(rhs, typ)
		if rhs.Type == TypeVoid || !compatible(typ, rhs.Type) {
			return nil, b.errorf(node, "cannot assign %s to local %q of type %s", rhs.Type, name, typ)
		}
		if name != "" && member == "" && index == nil {
			if rhs.Kind == ExprCall {
				if _, isUserFunction := b.funcs[rhs.Value]; isUserFunction {
					b.unionCallResult(name, rhs)
				}
			}
			if path := exprPath(rhs); path != "" && path != name {
				b.aliasUnion(name, path)
			}
		}
		if member != "" && base != nil {
			targetPath := exprPath(base) + "." + member
			if path := exprPath(rhs); path != "" && path != targetPath {
				b.aliasUnion(targetPath, path)
			}
		}
		return &Stmt{Kind: StmtAssign, Name: name, Type: typ, Index: index,
			Member: member, Base: base, BaseType: baseType, Lvalue: base != nil && member == "" && index == nil,
			Expr: rhs, Position: b.pos(node)}, nil
	case ahoy.NODE_RETURN_STATEMENT:
		if len(node.Children) > 1 {
			if !b.current.Result.IsTuple() {
				return nil, b.errorf(node, "function %q returns %s, not %d values", b.current.Name, b.current.Result, len(node.Children))
			}
			parts := b.current.Result.TupleParts()
			if len(parts) != len(node.Children) {
				return nil, b.errorf(node, "expected %d return values, got %d", len(parts), len(node.Children))
			}
			stmt := &Stmt{Kind: StmtReturn, Type: b.current.Result, Position: b.pos(node)}
			for i, child := range node.Children {
				value, err := b.lowerExpr(child)
				if err != nil {
					return nil, err
				}
				value = coerceExpected(value, parts[i])
				if !compatible(parts[i], value.Type) {
					return nil, b.errorf(child, "return value %d has type %s, want %s", i+1, value.Type, parts[i])
				}
				stmt.Results = append(stmt.Results, value)
			}
			return stmt, nil
		}
		stmt := &Stmt{Kind: StmtReturn, Type: b.current.Result, Position: b.pos(node)}
		if len(node.Children) == 1 {
			expr, err := b.lowerExpr(node.Children[0])
			if err != nil {
				return nil, err
			}
			expr = coerceExpected(expr, b.current.Result)
			if b.current.Result == TypeVoid {
				return nil, b.errorf(node, "void function %q cannot return a value", b.current.Name)
			}
			if b.current.Result == TypeString && expr.Type.IsNumeric() {
				expr = b.newExpr(Expr{Kind: ExprStringify, Type: TypeString, Args: []*Expr{expr}, Position: b.pos(node)})
			}
			if expr.Type == TypeVoid || !compatible(b.current.Result, expr.Type) {
				return nil, b.errorf(node, "return type %s does not match function result %s", expr.Type, b.current.Result)
			}
			stmt.Expr = expr
		} else if b.current.Result != TypeVoid {
			return nil, b.errorf(node, "function %q must return %s", b.current.Name, b.current.Result)
		}
		return stmt, nil
	case ahoy.NODE_IF_STATEMENT:
		return b.lowerIf(node)
	case ahoy.NODE_WHILE_LOOP:
		if len(node.Children) != 2 {
			return nil, b.errorf(node, "while loop needs a condition and body")
		}
		cond, err := b.lowerExpr(node.Children[0])
		if err != nil {
			return nil, err
		}
		if cond.Type != TypeBool {
			return nil, b.errorf(node, "while condition has type %s, want bool", cond.Type)
		}
		body, err := b.lowerScope(node.Children[1].Children)
		if err != nil {
			return nil, err
		}
		return &Stmt{Kind: StmtWhile, Expr: cond, Body: body, Position: b.pos(node)}, nil
	case ahoy.NODE_FOR_RANGE_LOOP:
		if (len(node.Children) != 4 && len(node.Children) != 5) || node.Children[0].Type != ahoy.NODE_IDENTIFIER {
			return nil, b.unsupported(node, "range loop form")
		}
		start, err := b.lowerExpr(node.Children[1])
		if err != nil {
			return nil, err
		}
		end, err := b.lowerExpr(node.Children[2])
		if err != nil {
			return nil, err
		}
		if !numericLike(start.Type) || !numericLike(end.Type) {
			return nil, b.errorf(node, "range loop bounds must be int, got %s and %s", start.Type, end.Type)
		}
		var step *Expr
		if len(node.Children) == 5 {
			step, err = b.lowerExpr(node.Children[4])
			if err != nil {
				return nil, err
			}
			if !numericLike(step.Type) {
				return nil, b.errorf(node, "range loop step must be int, got %s", step.Type)
			}
		}
		b.pushScope()
		b.declare(node.Children[0].Value, TypeInt)
		body, err := b.lowerStmts(node.Children[3].Children)
		b.popScope()
		if err != nil {
			return nil, err
		}
		return &Stmt{Kind: StmtForRange, Name: node.Children[0].Value, Type: TypeInt, Expr: start, End: end, Step: step, Body: body, Position: b.pos(node)}, nil
	case ahoy.NODE_HALT:
		return &Stmt{Kind: StmtBreak, Position: b.pos(node)}, nil
	case ahoy.NODE_NEXT:
		return &Stmt{Kind: StmtContinue, Position: b.pos(node)}, nil
	case ahoy.NODE_TUPLE_ASSIGNMENT:
		if len(node.Children) != 2 || node.Children[0].Type != ahoy.NODE_BLOCK ||
			node.Children[1].Type != ahoy.NODE_BLOCK {
			return nil, b.unsupported(node, "tuple assignment form")
		}
		targets := node.Children[0].Children
		for _, target := range targets {
			if target.Type != ahoy.NODE_IDENTIFIER {
				return nil, b.unsupported(target, "tuple assignment target")
			}
		}
		rhs := node.Children[1].Children
		if len(rhs) == len(targets) && len(rhs) > 1 {
			// Expand `a, b = x, y` into temps evaluated left-to-right followed
			// by assignments, preserving the legacy "all RHS before writes"
			// evaluation order.
			body := []Stmt{}
			tempNames := []string{}
			tempTypes := []Type{}
			for _, r := range rhs {
				value, err := b.lowerExpr(r)
				if err != nil {
					return nil, err
				}
				b.tupleTempCount++
				name := fmt.Sprintf("__tuple_tmp%d", b.tupleTempCount)
				b.declare(name, value.Type)
				body = append(body, Stmt{Kind: StmtDecl, Name: name, Type: value.Type,
					Expr: value, Position: b.pos(r)})
				tempNames = append(tempNames, name)
				tempTypes = append(tempTypes, value.Type)
			}
			for i, target := range targets {
				typ, ok := b.lookup(target.Value)
				if !ok || typ == Type("") {
					// `a, b := x, y` declares new locals with the inferred RHS types.
					typ = tempTypes[i]
					b.declare(target.Value, typ)
					body = append(body, Stmt{Kind: StmtDecl, Name: target.Value, Type: typ, Expr: b.zeroLiteral(typ), Position: b.pos(target)})
				}
				if !compatible(typ, tempTypes[i]) {
					return nil, b.errorf(target, "tuple target %q has type %s, got %s", target.Value, typ, tempTypes[i])
				}
				body = append(body, Stmt{Kind: StmtAssign, Name: target.Value, Type: typ,
					Expr:     b.newExpr(Expr{Kind: ExprVar, Type: tempTypes[i], Value: tempNames[i], Position: b.pos(target)}),
					Position: b.pos(target)})
			}
			return &Stmt{Kind: StmtBlock, Transparent: true, Body: body, Position: b.pos(node)}, nil
		}
		if len(rhs) != 1 {
			return nil, b.unsupported(node, "tuple assignment form")
		}
		value, err := b.lowerExpr(rhs[0])
		if err != nil {
			return nil, err
		}
		if !value.Type.IsTuple() {
			return nil, b.errorf(node, "tuple assignment needs a multi-value call, got %s", value.Type)
		}
		parts := value.Type.TupleParts()
		if len(targets) != len(parts) {
			return nil, b.errorf(node, "tuple assignment expects %d targets, got %d", len(parts), len(targets))
		}
		names := make([]string, 0, len(targets))
		for i, target := range targets {
			if target.Type != ahoy.NODE_IDENTIFIER {
				return nil, b.unsupported(target, "tuple assignment target")
			}
			typ, ok := b.lookup(target.Value)
			if !ok && target.DataType != "" {
				// Grouped declaration form: the target names carry their types.
				typ, err = b.resolveType(target.DataType)
				if err == nil && typ.IsValueType() {
					b.declare(target.Value, typ)
					ok = true
				}
			}
			if !ok {
				// `a, b := f()` declares new locals with the tuple result types.
				typ = parts[i]
				b.declare(target.Value, typ)
			}
			if !compatible(typ, parts[i]) {
				return nil, b.errorf(target, "tuple target %q has type %s, got %s", target.Value, typ, parts[i])
			}
			names = append(names, target.Value)
		}
		return &Stmt{Kind: StmtTupleAssign, Targets: names, Expr: value, Position: b.pos(node)}, nil
	case ahoy.NODE_DEFER_STATEMENT:
		if len(node.Children) != 1 {
			return nil, b.errorf(node, "defer needs one statement")
		}
		deferred, err := b.lowerStmt(node.Children[0])
		if err != nil {
			return nil, err
		}
		if deferred == nil {
			return nil, b.errorf(node, "defer has no statement")
		}
		b.current.Defers = append(b.current.Defers, *deferred)
		return &Stmt{Kind: StmtDefer, Body: []Stmt{*deferred}, Position: b.pos(node)}, nil
	case ahoy.NODE_SWITCH_STATEMENT:
		return b.lowerSwitch(node)
	case ahoy.NODE_FOR_IN_ARRAY_LOOP:
		if len(node.Children) != 3 || node.Children[0].Type != ahoy.NODE_IDENTIFIER {
			return nil, b.unsupported(node, "container iteration form")
		}
		container, err := b.lowerExpr(node.Children[1])
		if err != nil {
			return nil, err
		}
		if !container.Type.IsContainer() {
			return nil, b.errorf(node.Children[1], "cannot iterate over %s", container.Type)
		}
		if container.Type.IsBuffer() || container.Type.IsView() {
			// The legacy generator emits invalid C for these loops; fail
			// explicitly here rather than silently diverging.
			return nil, b.errorf(node, "iteration over %s matches no codegen behavior", container.Type)
		}
		elementType := container.Type.Element()
		if elementType == TypeAny {
			// Untyped arrays are intptr_t slots in the legacy runtime; give
			// the element a concrete IR type instead of rejecting every use.
			elementType = TypeInt
		}
		b.pushScope()
		b.declare(node.Children[0].Value, elementType)
		body, err := b.lowerStmts(node.Children[2].Children)
		b.popScope()
		if err != nil {
			return nil, err
		}
		return &Stmt{Kind: StmtForIn, Name: node.Children[0].Value, Type: elementType,
			Expr: container, Body: body, Position: b.pos(node)}, nil
	case ahoy.NODE_FOR_IN_DICT_LOOP:
		if len(node.Children) != 4 || node.Children[0].Type != ahoy.NODE_IDENTIFIER ||
			node.Children[1].Type != ahoy.NODE_IDENTIFIER {
			return nil, b.unsupported(node, "dict iteration form")
		}
		dict, err := b.lowerExpr(node.Children[2])
		if err != nil {
			return nil, err
		}
		if !dict.Type.IsDict() {
			return nil, b.errorf(node.Children[2], "cannot iterate over %s", dict.Type)
		}
		keyType, valueType := dict.Type.DictParts()
		b.pushScope()
		b.declare(node.Children[0].Value, keyType)
		b.declare(node.Children[1].Value, valueType)
		body, err := b.lowerStmts(node.Children[3].Children)
		b.popScope()
		if err != nil {
			return nil, err
		}
		return &Stmt{Kind: StmtForInDict, Key: node.Children[0].Value,
			Value: node.Children[1].Value, Expr: dict, Body: body, Position: b.pos(node)}, nil
	case ahoy.NODE_WHEN_STATEMENT:
		arms := node.WhenArms()
		if len(arms) == 0 {
			if len(node.Children) == 0 {
				return nil, nil
			}
			branch := node.Children[0]
			if !enabledDefines[node.Value] {
				if len(node.Children) < 2 {
					return nil, nil
				}
				branch = node.Children[1]
			}
			body, err := b.lowerStmts(branch.Children)
			if err != nil {
				return nil, err
			}
			return &Stmt{Kind: StmtBlock, Transparent: true, Body: body, Position: b.pos(node)}, nil
		}
		var branch *ahoy.ASTNode
		for _, arm := range arms {
			flag := arm.Flag
			if strings.HasPrefix(flag, "!") {
				if !enabledDefines[strings.TrimPrefix(flag, "!")] {
					branch = arm.Body
					break
				}
			} else if enabledDefines[flag] {
				branch = arm.Body
				break
			}
		}
		if branch == nil {
			branch = node.ElseBody()
		}
		if branch == nil {
			return nil, nil
		}
		body, err := b.lowerStmts(branch.Children)
		if err != nil {
			return nil, err
		}
		return &Stmt{Kind: StmtBlock, Transparent: true, Body: body, Position: b.pos(node)}, nil
	case ahoy.NODE_GROUPED_LOCAL_DECLARATION:
		if len(node.Children) > 0 && node.Children[0].Type == ahoy.NODE_VARIABLE_DECLARATION {
			// Parser-expanded group: `(a, b): T = init` becomes ordinary
			// variable declarations, one per name.
			body := []Stmt{}
			for _, child := range node.Children {
				stmt, err := b.lowerStmt(child)
				if err != nil {
					return nil, err
				}
				if stmt != nil {
					body = append(body, *stmt)
				}
			}
			return &Stmt{Kind: StmtBlock, Transparent: true, Body: body, Position: b.pos(node)}, nil
		}
		if len(node.Children) != 2 || node.Children[0].Type != ahoy.NODE_BLOCK ||
			node.Children[1].Type != ahoy.NODE_BLOCK || len(node.Children[1].Children) != 1 {
			return nil, b.unsupported(node, "grouped declaration form")
		}
		body := []Stmt{}
		names := []string{}
		for _, target := range node.Children[0].Children {
			if target.Type != ahoy.NODE_IDENTIFIER {
				return nil, b.unsupported(target, "grouped declaration target")
			}
			typ, err := b.resolveType(target.DataType)
			if err != nil || !typ.IsValueType() {
				return nil, b.errorf(target, "unsupported grouped local type %q", target.DataType)
			}
			b.declare(target.Value, typ)
			body = append(body, Stmt{Kind: StmtDecl, Name: target.Value, Type: typ, Expr: b.zeroLiteral(typ), Position: b.pos(target)})
			names = append(names, target.Value)
		}
		value, err := b.lowerExpr(node.Children[1].Children[0])
		if err != nil {
			return nil, err
		}
		body = append(body, Stmt{Kind: StmtTupleAssign, Targets: names, Expr: value, Position: b.pos(node)})
		return &Stmt{Kind: StmtBlock, Transparent: true, Body: body, Position: b.pos(node)}, nil
	case ahoy.NODE_ASSERT_STATEMENT:
		if len(node.Children) != 1 {
			return nil, b.errorf(node, "assert needs a condition")
		}
		cond, err := b.lowerExpr(node.Children[0])
		if err != nil {
			return nil, err
		}
		// Keep a simple comparison intact through optimization so a failing
		// assertion can still show both operand values (constant locals are
		// still propagated into the operands).
		inner := cond
		if inner != nil && inner.Kind == ExprUnary && inner.Value == "not" && len(inner.Args) == 1 {
			inner = inner.Args[0]
		}
		if inner != nil && inner.Kind == ExprBinary && len(inner.Args) == 2 {
			switch inner.Value {
			case "is", "<", ">", "<=", ">=":
				inner.NoFold = true
			}
		}
		return &Stmt{Kind: StmtExpr, Expr: b.newExpr(Expr{Kind: ExprCall, Type: TypeVoid,
			Value: "assert", Text: node.SourceText, Args: []*Expr{cond}, Position: b.pos(node)}), Position: b.pos(node)}, nil
	case ahoy.NODE_FOR_COUNT_LOOP,
		ahoy.NODE_LABEL_DECLARATION, ahoy.NODE_GOTO_STATEMENT:
		return nil, b.unsupported(node, "statement")
	default:
		if isExprNode(node) {
			expr, err := b.lowerExpr(node)
			if err != nil {
				return nil, err
			}
			return &Stmt{Kind: StmtExpr, Expr: expr, Position: b.pos(node)}, nil
		}
		return nil, b.unsupported(node, "statement")
	}
}

func (b *builder) lowerSwitchExpr(node *ahoy.ASTNode, expected Type) (*Expr, error) {
	if len(node.Children) < 2 {
		return nil, b.errorf(node, "switch expression needs a subject and cases")
	}
	subject, err := b.lowerExpr(node.Children[0])
	if err != nil {
		return nil, err
	}
	b.switchExprCount++
	name := fmt.Sprintf("__switch_expr%d", b.switchExprCount)
	fn := &SwitchExprFunc{Name: name, Result: TypeVoid, ParamType: subject.Type}
	for _, arm := range node.Children[1:] {
		if arm.Type != ahoy.NODE_SWITCH_CASE || len(arm.Children) < 2 {
			return nil, b.unsupported(arm, "switch expression case")
		}
		exprCase := SwitchExprCase{}
		label := arm.Children[0]
		if label.Type == ahoy.NODE_IDENTIFIER && label.Value == "_" {
			exprCase.Default = true
		} else {
			labels := []*ahoy.ASTNode{label}
			if label.Type == ahoy.NODE_SWITCH_CASE_LIST {
				labels = label.Children
			}
			for _, one := range labels {
				value, err := b.lowerExpr(one)
				if err != nil {
					return nil, err
				}
				exprCase.Values = append(exprCase.Values, value)
			}
		}
		body, err := b.lowerExpr(arm.Children[1])
		if err != nil {
			return nil, err
		}
		exprCase.Body = body
		if expected != TypeVoid && expected != TypeAny && expected.IsValueType() {
			body = coerceExpected(body, expected)
			if compatible(expected, body.Type) {
				exprCase.Body = body
			}
		}
		if fn.Result == TypeVoid || fn.Result == TypeAny {
			fn.Result = exprCase.Body.Type
		}
		fn.Cases = append(fn.Cases, exprCase)
	}
	if fn.Result == TypeVoid || fn.Result == TypeAny || !fn.Result.IsValueType() {
		return nil, b.errorf(node, "switch expression has unsupported result type %s", fn.Result)
	}
	for i := range fn.Cases {
		fn.Cases[i].Body = coerceExpected(fn.Cases[i].Body, fn.Result)
	}
	args := []*Expr{subject}
	for _, scope := range b.scopes {
		// Map iteration order must not leak into generated C. Apart from
		// reproducibility, deterministic captures make generated-C caching
		// safe for content-addressed build tools. Preserve scope order so an
		// inner local still shadows the same name in an outer scope.
		locals := make([]string, 0, len(scope))
		for local := range scope {
			locals = append(locals, local)
		}
		sort.Strings(locals)
		for _, local := range locals {
			typ := scope[local]
			if typ == TypeVoid || typ == TypeAny || !typ.IsValueType() {
				continue
			}
			fn.Captured = append(fn.Captured, Parameter{Name: local, Type: typ})
			args = append(args, b.newExpr(Expr{Kind: ExprVar, Type: typ, Value: local, Position: b.pos(node)}))
		}
	}
	b.program.SwitchExprs = append(b.program.SwitchExprs, fn)
	return b.newExpr(Expr{Kind: ExprSwitchValue, Type: fn.Result, Value: name,
		Args: args, Position: b.pos(node)}), nil
}

func (b *builder) dotEnum(name string) (string, bool) {
	member := strings.TrimPrefix(name, ".")
	for enumName, enum := range b.enums {
		for _, m := range enum.Members {
			if m == member {
				return sanitizeIdent(enumName) + "_" + sanitizeIdent(member), true
			}
		}
	}
	return "", false
}

func (b *builder) lowerStringSwitch(node *ahoy.ASTNode, subject *Expr) (*Stmt, error) {
	var chain *Stmt
	var fallback []Stmt
	for i := len(node.Children[1:]) - 1; i >= 0; i-- {
		arm := node.Children[i+1]
		if arm.Type != ahoy.NODE_SWITCH_CASE || len(arm.Children) < 2 {
			return nil, b.unsupported(arm, "switch case form")
		}
		label := arm.Children[0]
		bodyNode := arm.Children[1]
		var body []Stmt
		if bodyNode.Type == ahoy.NODE_BLOCK {
			b.pushScope()
			body, _ = b.lowerStmts(bodyNode.Children)
			b.popScope()
		} else {
			body, _ = b.lowerStmts([]*ahoy.ASTNode{bodyNode})
		}
		if label.Type == ahoy.NODE_IDENTIFIER && label.Value == "_" {
			fallback = body
			continue
		}
		labels := []*ahoy.ASTNode{label}
		if label.Type == ahoy.NODE_SWITCH_CASE_LIST {
			labels = label.Children
		}
		var cond *Expr
		for _, one := range labels {
			value, err := b.lowerExpr(one)
			if err != nil {
				return nil, err
			}
			eq := b.newExpr(Expr{Kind: ExprBinary, Type: TypeBool, Value: "is",
				Args: []*Expr{subject, value}, Position: b.pos(one)})
			if cond == nil {
				cond = eq
			} else {
				cond = b.newExpr(Expr{Kind: ExprBinary, Type: TypeBool, Value: "or", Args: []*Expr{cond, eq}, Position: b.pos(one)})
			}
		}
		chain = &Stmt{Kind: StmtIf, Expr: cond, Body: body, Else: fallback, Position: b.pos(arm)}
		fallback = nil
	}
	if chain == nil {
		return &Stmt{Kind: StmtBlock, Body: fallback, Position: b.pos(node)}, nil
	}
	return chain, nil
}

func (b *builder) lowerSwitch(node *ahoy.ASTNode) (*Stmt, error) {
	if len(node.Children) < 2 {
		return nil, b.errorf(node, "switch needs a subject and at least one case")
	}
	subject, err := b.lowerExpr(node.Children[0])
	if err != nil {
		return nil, err
	}
	if subject.Type == TypeString {
		return b.lowerStringSwitch(node, subject)
	}
	stmt := &Stmt{Kind: StmtSwitch, Expr: subject, Position: b.pos(node)}
	for _, arm := range node.Children[1:] {
		if arm.Type != ahoy.NODE_SWITCH_CASE || len(arm.Children) < 2 {
			return nil, b.unsupported(arm, "switch case form")
		}
		caseNode := SwitchCase{}
		label := arm.Children[0]
		if label.Type == ahoy.NODE_IDENTIFIER && label.Value == "_" {
			caseNode.Default = true
		} else {
			labels := []*ahoy.ASTNode{label}
			if label.Type == ahoy.NODE_SWITCH_CASE_LIST {
				labels = label.Children
			}
			for _, one := range labels {
				value, err := b.lowerExpr(one)
				if err != nil {
					return nil, err
				}
				if one.Type == ahoy.NODE_IDENTIFIER && strings.HasPrefix(one.Value, ".") {
					if cname, ok := b.dotEnum(one.Value); ok {
						value = b.newExpr(Expr{Kind: ExprLiteral, Type: TypeInt, Value: cname, Position: b.pos(one)})
					}
				}
				if value.Kind == ExprFuncRef || value.Type == TypeReflect {
					value = b.newExpr(Expr{Kind: ExprLiteral, Type: TypeInt, Value: astPath(one), Position: b.pos(one)})
				}
				if !compatible(subject.Type, value.Type) {
					return nil, b.errorf(one, "switch case has type %s, want %s", value.Type, subject.Type)
				}
				caseNode.Values = append(caseNode.Values, value)
			}
		}
		body := arm.Children[1]
		if body.Type == ahoy.NODE_BLOCK {
			b.pushScope()
			caseNode.Body, err = b.lowerStmts(body.Children)
			b.popScope()
		} else {
			caseNode.Body, err = b.lowerStmts([]*ahoy.ASTNode{body})
		}
		if err != nil {
			return nil, err
		}
		stmt.Cases = append(stmt.Cases, caseNode)
	}
	return stmt, nil
}

func isTruthy(t Type) bool {
	return t == TypeBool || t.IsNumeric() || t.IsPtr() || t == TypeString || isOpaque(t)
}

func (b *builder) lowerIf(node *ahoy.ASTNode) (*Stmt, error) {
	return b.lowerIfParts(node.Children, node)
}

func (b *builder) lowerIfParts(children []*ahoy.ASTNode, origin *ahoy.ASTNode) (*Stmt, error) {
	if len(children) < 2 {
		return nil, b.errorf(origin, "if statement needs a condition and body")
	}
	cond, err := b.lowerExpr(children[0])
	if err != nil {
		return nil, err
	}
	if !isTruthy(cond.Type) {
		return nil, b.errorf(children[0], "if condition has type %s, want bool", cond.Type)
	}
	body, err := b.lowerScope(children[1].Children)
	if err != nil {
		return nil, err
	}
	stmt := &Stmt{Kind: StmtIf, Expr: cond, Body: body, Position: b.pos(children[0])}
	tail := children[2:]
	if len(tail) == 0 {
		return stmt, nil
	}
	if len(tail) == 1 {
		// A lone trailing body is the else arm.
		stmt.Else, err = b.lowerScope(tail[0].Children)
		if err != nil {
			return nil, err
		}
		return stmt, nil
	}
	// Otherwise the tail starts with another cond/body pair (elif). Lower it
	// recursively so any number of elif/else arms become nested typed If nodes.
	nested, err := b.lowerIfParts(tail, origin)
	if err != nil {
		return nil, err
	}
	stmt.Else = []Stmt{*nested}
	return stmt, nil
}

func (b *builder) lowerExpr(node *ahoy.ASTNode) (*Expr, error) {
	if node == nil {
		return nil, b.errorf(node, "missing expression")
	}
	switch node.Type {
	case ahoy.NODE_NUMBER:
		dataType := node.DataType
		if dataType == "" {
			dataType = "int"
		}
		typ, _ := normalizeType(dataType)
		if !typ.IsNumeric() {
			return nil, b.errorf(node, "unsupported numeric literal type %q", node.DataType)
		}
		return b.newExpr(Expr{Kind: ExprLiteral, Type: typ, Value: node.Value, Position: b.pos(node)}), nil
	case ahoy.NODE_BOOLEAN:
		return b.newExpr(Expr{Kind: ExprLiteral, Type: TypeBool, Value: node.Value, Position: b.pos(node)}), nil
	case ahoy.NODE_STRING, ahoy.NODE_RAW_STRING:
		return b.newExpr(Expr{Kind: ExprLiteral, Type: TypeString, Value: node.Value, Position: b.pos(node)}), nil
	case ahoy.NODE_CHAR:
		return b.newExpr(Expr{Kind: ExprLiteral, Type: TypeChar, Value: node.Value, Position: b.pos(node)}), nil
	case ahoy.NODE_IDENTIFIER:
		if node.Value == "reflect" {
			return b.newExpr(Expr{Kind: ExprLiteral, Type: TypeReflect, Value: "reflect", Position: b.pos(node)}), nil
		}
		// Locals and parameters shadow type names. Imported C headers contain
		// structs with generic names (SDL/raylib have one called `data`);
		// checking the type tables first turned a local `data: string` into
		// an int-typed struct reference.
		if typ, ok := b.lookup(node.Value); ok {
			return b.newExpr(Expr{Kind: ExprVar, Type: typ, Value: node.Value, Position: b.pos(node)}), nil
		}
		if _, isEnum := b.enums[node.Value]; isEnum {
			return b.newExpr(Expr{Kind: ExprVar, Type: TypeInt, Value: node.Value, Position: b.pos(node)}), nil
		}
		if _, isSum := b.sums[node.Value]; isSum {
			return b.newExpr(Expr{Kind: ExprVar, Type: TypeInt, Value: node.Value, Position: b.pos(node)}), nil
		}
		if b.contracts[node.Value] {
			return b.newExpr(Expr{Kind: ExprVar, Type: TypeInt, Value: node.Value, Position: b.pos(node)}), nil
		}
		if _, isStruct := b.structs[node.Value]; isStruct {
			return b.newExpr(Expr{Kind: ExprVar, Type: TypeInt, Value: node.Value, Position: b.pos(node)}), nil
		}
		if _, isCStruct := b.cstructs[node.Value]; isCStruct {
			return b.newExpr(Expr{Kind: ExprVar, Type: TypeInt, Value: node.Value, Position: b.pos(node)}), nil
		}
		trimmed := strings.TrimSpace(node.Value)
		if len(trimmed) > 0 && trimmed[0] >= 'A' && trimmed[0] <= 'Z' {
			// Enum/define constants from imported C headers.
			return b.newExpr(Expr{Kind: ExprLiteral, Type: TypeInt, Value: trimmed, Position: b.pos(node)}), nil
		}
		if len(trimmed) > 0 {
			// Imported package function used as a value (thunk).
			return b.newExpr(Expr{Kind: ExprFuncRef, Type: CStructType("AhoyFn", "AhoyFn"),
				Value: trimmed, Position: b.pos(node)}), nil
		}
		return nil, b.errorf(node, "unknown local %q", node.Value)
	case ahoy.NODE_BINARY_OP:
		return b.lowerBinary(node)
	case ahoy.NODE_UNARY_OP:
		return b.lowerUnary(node)
	case ahoy.NODE_CALL:
		return b.lowerCall(node)
	case ahoy.NODE_SWITCH_STATEMENT:
		return b.lowerSwitchExpr(node, TypeVoid)
	case ahoy.NODE_TERNARY:
		if len(node.Children) != 3 {
			return nil, b.errorf(node, "ternary needs condition, true value, and false value")
		}
		cond, err := b.lowerExpr(node.Children[0])
		if err != nil {
			return nil, err
		}
		if cond.Type != TypeBool {
			return nil, b.errorf(node, "ternary condition has type %s, want bool", cond.Type)
		}
		yes, err := b.lowerExpr(node.Children[1])
		if err != nil {
			return nil, err
		}
		no, err := b.lowerExpr(node.Children[2])
		if err != nil {
			return nil, err
		}
		if yes.Type == TypeVoid || no.Type == TypeVoid || !compatible(yes.Type, no.Type) {
			return nil, b.errorf(node, "ternary branches have incompatible types %s and %s", yes.Type, no.Type)
		}
		return b.newExpr(Expr{Kind: ExprTernary, Type: numericResult(yes.Type, no.Type), Args: []*Expr{cond, yes, no}, Position: b.pos(node)}), nil
	case ahoy.NODE_ARRAY_LITERAL:
		return b.lowerArrayLiteral(node, TypeVoid)
	case ahoy.NODE_ARRAY_ACCESS:
		return b.lowerIndex(node)
	case ahoy.NODE_DICT_LITERAL:
		return b.lowerDictLiteral(node, TypeVoid)
	case ahoy.NODE_DICT_ACCESS:
		return b.lowerDictIndex(node)
	case ahoy.NODE_METHOD_CALL:
		return b.lowerMethodCall(node)
	case ahoy.NODE_OBJECT_LITERAL:
		return b.lowerObjectLiteral(node)
	case ahoy.NODE_MEMBER_ACCESS:
		return b.lowerMember(node)
	case ahoy.NODE_F_STRING:
		return b.lowerFString(node)
	case ahoy.NODE_IS_LIST:
		if len(node.Children) < 2 {
			return nil, b.errorf(node, "is-list needs a subject and values")
		}
		subject, err := b.lowerExpr(node.Children[0])
		if err != nil {
			return nil, err
		}
		var result *Expr
		for _, candidateNode := range node.Children[1:] {
			candidate, err := b.lowerExpr(candidateNode)
			if err != nil {
				return nil, err
			}
			if !compatible(subject.Type, candidate.Type) {
				return nil, b.errorf(candidateNode, "cannot compare %s with %s", subject.Type, candidate.Type)
			}
			comparison := b.newExpr(Expr{Kind: ExprBinary, Type: TypeBool, Value: "is",
				Args: []*Expr{subject, candidate}, Position: b.pos(node)})
			if result == nil {
				result = comparison
			} else {
				result = b.newExpr(Expr{Kind: ExprBinary, Type: TypeBool, Value: "or",
					Args: []*Expr{result, comparison}, Position: b.pos(node)})
			}
		}
		return result, nil
	case ahoy.NODE_SPAWN:
		if len(node.Children) != 1 || node.Children[0].Type != ahoy.NODE_CALL {
			return nil, b.unsupported(node, "spawn form")
		}
		call, err := b.lowerExpr(node.Children[0])
		if err != nil {
			return nil, err
		}
		if call.Kind != ExprCall {
			return nil, b.unsupported(node, "spawn target")
		}
		return b.newExpr(Expr{Kind: ExprSpawn, Type: call.Type, Value: call.Value,
			Args: []*Expr{call}, Position: b.pos(node)}), nil
	case ahoy.NODE_LAMBDA:
		return b.lowerLambdaExpr(node, TypeVoid)
	case ahoy.NODE_STRING_SLICE,
		ahoy.NODE_OBJECT_ACCESS, ahoy.NODE_STATIC_MEMBER_ACCESS,
		ahoy.NODE_UNIQUE_ACCESS:
		return nil, b.unsupported(node, "expression")
	default:
		return nil, b.unsupported(node, "expression")
	}
}

// lowerExprFor lowers an initializer with a known destination type. Empty
// array literals need the declared element type, which cannot be inferred from
// the literal itself.
func (b *builder) lowerExprFor(node *ahoy.ASTNode, expected Type) (*Expr, error) {
	if node == nil {
		return b.lowerExpr(node)
	}
	if node.Type == ahoy.NODE_SWITCH_STATEMENT {
		return b.lowerSwitchExpr(node, expected)
	}
	if node.Type == ahoy.NODE_UNARY_OP && node.Value == "&" && expected.IsFunc() &&
		len(node.Children) == 1 && node.Children[0].Type == ahoy.NODE_IDENTIFIER {
		return b.newExpr(Expr{Kind: ExprFuncRef, Type: expected,
			Value: node.Children[0].Value, Position: b.pos(node)}), nil
	}
	if node.Type == ahoy.NODE_ARRAY_LITERAL && expected.IsArray() {
		return b.lowerArrayLiteral(node, expected.Element())
	}
	if node.Type == ahoy.NODE_DICT_LITERAL && expected.IsDict() {
		return b.lowerDictLiteral(node, expected)
	}
	if node.Type == ahoy.NODE_LAMBDA && expected.IsFunc() {
		return b.lowerLambdaExpr(node, expected)
	}
	if node.Type == ahoy.NODE_CALL && (node.Value == "buffer" || node.Value == "buffer_int") && expected.IsBuffer() {
		return b.lowerBufferCall(node, expected)
	}
	if node.Type == ahoy.NODE_NULL_LITERAL && expected.IsPtr() {
		return b.newExpr(Expr{Kind: ExprLiteral, Type: expected, Value: "NULL", Position: b.pos(node)}), nil
	}
	// Numeric literals take their destination's width/signedness. Otherwise
	// `u: u64 = 18446744073709551615` lowered as an int literal and was later
	// converted through double, losing the low bits (and printing 2^64).
	if node.Type == ahoy.NODE_NUMBER && expected.IsNumeric() {
		return b.newExpr(Expr{Kind: ExprLiteral, Type: expected, Value: node.Value, Position: b.pos(node)}), nil
	}
	if node.Type == ahoy.NODE_CALL && expected.IsValueType() {
		b.externalHint = expected
		defer func() { b.externalHint = TypeVoid }()
	}
	return b.lowerExpr(node)
}

func (b *builder) lowerBufferCall(node *ahoy.ASTNode, expected Type) (*Expr, error) {
	if len(node.Children) != 1 {
		return nil, b.errorf(node, "buffer() expects one size")
	}
	size, err := b.lowerExpr(node.Children[0])
	if err != nil {
		return nil, err
	}
	if size.Type != TypeInt {
		return nil, b.errorf(node, "buffer size has type %s, want int", size.Type)
	}
	return b.newExpr(Expr{Kind: ExprBufferNew, Type: expected, Args: []*Expr{size}, Position: b.pos(node)}), nil
}

func (b *builder) lowerDictLiteral(node *ahoy.ASTNode, expected Type) (*Expr, error) {
	if !expected.IsDict() {
		// Infer an empty dict from context is impossible; require a declared type.
		if len(node.Children) < 2 {
			return nil, b.unsupported(node, "empty dictionary literal without a declared type")
		}
		key, err := b.lowerExpr(node.Children[0])
		if err != nil {
			return nil, err
		}
		value, err := b.lowerExpr(node.Children[1])
		if err != nil {
			return nil, err
		}
		expected = DictType(key.Type, value.Type)
	}
	keyType, valueType := expected.DictParts()
	if len(node.Children)%2 != 0 {
		return nil, b.errorf(node, "dictionary literal needs key/value pairs")
	}
	args := make([]*Expr, 0, len(node.Children))
	for i := 0; i < len(node.Children); i += 2 {
		key, err := b.lowerExpr(node.Children[i])
		if err != nil {
			return nil, err
		}
		key = coerceExpected(key, keyType)
		if !compatible(keyType, key.Type) {
			return nil, b.errorf(node.Children[i], "dictionary key has type %s, want %s", key.Type, keyType)
		}
		value, err := b.lowerExpr(node.Children[i+1])
		if err != nil {
			return nil, err
		}
		value = coerceExpected(value, valueType)
		if !compatible(valueType, value.Type) {
			return nil, b.errorf(node.Children[i+1], "dictionary value has type %s, want %s", value.Type, valueType)
		}
		args = append(args, key, value)
	}
	return b.newExpr(Expr{Kind: ExprDictLit, Type: expected, Args: args, Position: b.pos(node)}), nil
}

func (b *builder) lowerDictIndex(node *ahoy.ASTNode) (*Expr, error) {
	baseType, ok := b.lookup(node.Value)
	if !ok || !baseType.IsDict() {
		return nil, b.errorf(node, "index on unknown dictionary %q", node.Value)
	}
	if len(node.Children) != 1 {
		return nil, b.unsupported(node, "dictionary index form")
	}
	key, err := b.lowerExpr(node.Children[0])
	if err != nil {
		return nil, err
	}
	keyType, valueType := baseType.DictParts()
	key = coerceExpected(key, keyType)
	if !compatible(keyType, key.Type) {
		return nil, b.errorf(node, "dictionary key has type %s, want %s", key.Type, keyType)
	}
	base := b.newExpr(Expr{Kind: ExprVar, Type: baseType, Value: node.Value, Position: b.pos(node)})
	return b.newExpr(Expr{Kind: ExprDictIndex, Type: valueType, Args: []*Expr{base, key}, Position: b.pos(node)}), nil
}

func (b *builder) lowerArrayLiteral(node *ahoy.ASTNode, element Type) (*Expr, error) {
	if element == TypeVoid {
		if len(node.Children) == 0 {
			// Legacy defaults an untyped empty literal to an int array; uses
			// that push floats/strings would declare the element type.
			element = TypeInt
		} else {
			first, err := b.lowerExpr(node.Children[0])
			if err != nil {
				return nil, err
			}
			element = first.Type
		}
	}
	if element == TypeVoid || element == TypeAny {
		return nil, b.errorf(node, "array element type %s is not supported", element)
	}
	args := make([]*Expr, 0, len(node.Children))
	for _, child := range node.Children {
		value, err := b.lowerExpr(child)
		if err != nil {
			return nil, err
		}
		value = coerceExpected(value, element)
		if !compatible(element, value.Type) {
			return nil, b.errorf(child, "array element has type %s, want %s", value.Type, element)
		}
		args = append(args, value)
	}
	return b.newExpr(Expr{Kind: ExprArrayLit, Type: ArrayType(element), Args: args, Position: b.pos(node)}), nil
}

func (b *builder) lowerIndex(node *ahoy.ASTNode) (*Expr, error) {
	var base *Expr
	if node.Value == "" {
		// Indexing the result of another expression (including a nested
		// `grid[i][j]` access). The old restriction to a member access
		// rejected perfectly ordinary nested arrays.
		if len(node.Children) != 2 {
			return nil, b.unsupported(node, "index expression form")
		}
		member, err := b.lowerExpr(node.Children[0])
		if err != nil {
			return nil, err
		}
		base = member
	} else {
		baseType, ok := b.lookup(node.Value)
		if !ok || !baseType.IsContainer() {
			return nil, b.errorf(node, "index on unknown container %q", node.Value)
		}
		base = b.newExpr(Expr{Kind: ExprVar, Type: baseType, Value: node.Value, Position: b.pos(node)})
	}
	if !base.Type.IsContainer() {
		return nil, b.errorf(node, "index on non-container %s", base.Type)
	}
	if len(node.Children) < 1 {
		return nil, b.unsupported(node, "array index form")
	}
	indexNode := node.Children[len(node.Children)-1]
	index, err := b.lowerExpr(indexNode)
	if err != nil {
		return nil, err
	}
	if !numericLike(index.Type) {
		return nil, b.errorf(node, "array index has type %s, want int", index.Type)
	}
	return b.newExpr(Expr{Kind: ExprIndex, Type: base.Type.Element(), Args: []*Expr{base, index}, Position: b.pos(node)}), nil
}

func (b *builder) lowerLambdaExpr(node *ahoy.ASTNode, expected Type) (*Expr, error) {
	if len(node.Children) < 2 {
		return nil, b.errorf(node, "lambda needs parameters and a body")
	}
	bodyNode := node.Children[len(node.Children)-1]
	paramNodes := node.Children[:len(node.Children)-1]
	var expectedParams []Type
	result := TypeVoid
	if expected.IsFunc() {
		expectedParams, result = expected.FuncParts()
	}
	if len(expectedParams) > 0 && len(expectedParams) != len(paramNodes) {
		return nil, b.errorf(node, "lambda expects %d parameters, got %d", len(expectedParams), len(paramNodes))
	}
	params := make([]Parameter, 0, len(paramNodes))
	b.pushScope()
	for i, param := range paramNodes {
		if param.Type != ahoy.NODE_IDENTIFIER {
			b.popScope()
			return nil, b.unsupported(param, "lambda parameter")
		}
		typ := TypeInt
		if i < len(expectedParams) {
			typ = expectedParams[i]
		} else {
			resolved, err := b.resolveType(param.DataType)
			if err != nil || !resolved.IsValueType() {
				b.popScope()
				return nil, b.errorf(param, "unsupported lambda parameter type %q", param.DataType)
			}
			typ = resolved
		}
		b.declare(param.Value, typ)
		params = append(params, Parameter{Name: param.Value, Type: typ, Position: b.pos(param)})
	}
	body, err := b.lowerExpr(bodyNode)
	b.popScope()
	if err != nil {
		return nil, err
	}
	if !expected.IsFunc() {
		types := make([]Type, 0, len(params))
		for _, param := range params {
			types = append(types, param.Type)
		}
		result = body.Type
		expected = FuncType(types, result)
	}
	body = coerceExpected(body, result)
	if result != TypeVoid && !compatible(result, body.Type) {
		return nil, b.errorf(bodyNode, "lambda body has type %s, want %s", body.Type, result)
	}
	b.lambdaCount++
	name := fmt.Sprintf("__lambda%d", b.lambdaCount)
	b.program.Lambdas = append(b.program.Lambdas, &Lambda{
		Name: name, Params: params, Body: body, Result: result,
	})
	return b.newExpr(Expr{Kind: ExprLambda, Type: expected, Value: name, Position: b.pos(node)}), nil
}

func substituteExpr(expr *Expr, name string, value *Expr) *Expr {
	if expr == nil {
		return nil
	}
	copy := *expr
	if expr.Kind == ExprVar && expr.Value == name {
		return value
	}
	copy.Args = make([]*Expr, 0, len(expr.Args))
	for _, arg := range expr.Args {
		copy.Args = append(copy.Args, substituteExpr(arg, name, value))
	}
	return &copy
}

func (b *builder) lowerLambda(node *ahoy.ASTNode, paramType Type) (string, *Expr, error) {
	if len(node.Children) < 2 || node.Children[0].Type != ahoy.NODE_IDENTIFIER {
		return "", nil, b.unsupported(node, "lambda form")
	}
	name := node.Children[0].Value
	b.pushScope()
	b.declare(name, paramType)
	body, err := b.lowerExpr(node.Children[len(node.Children)-1])
	b.popScope()
	if err != nil {
		return "", nil, err
	}
	return name, body, nil
}

func (b *builder) lowerContractCall(node *ahoy.ASTNode, receiver *Expr) (*Expr, error) {
	def := b.contractDefs[receiver.Type.ContractName()]
	if def == nil {
		return nil, b.errorf(node, "unknown contract %q", receiver.Type.ContractName())
	}
	signature, ok := def.Methods[node.Value]
	if !ok {
		return nil, b.errorf(node, "contract %q has no method %q", def.Name, node.Value)
	}
	params, result := signature.FuncParts()
	callArgs := []*ahoy.ASTNode{}
	if len(node.Children) > 1 {
		callArgs = node.Children[1].Children
	}
	if len(callArgs) != len(params) {
		return nil, b.errorf(node, "contract method %q expects %d arguments, got %d", node.Value, len(params), len(callArgs))
	}
	args := []*Expr{receiver}
	for i, argNode := range callArgs {
		value, err := b.lowerExpr(argNode)
		if err != nil {
			return nil, err
		}
		value = coerceExpected(value, params[i])
		// Imported contract signatures may lose details (grouped parameters,
		// C typedefs). The legacy generator passes the call arguments through
		// as written, so do the same rather than rejecting on the lost detail.
		args = append(args, value)
	}
	if len(def.Implementations) == 0 {
		// No from() object literals in this program: discover implementations
		// from structs that provide every contract method.
		names := []string{}
		for name := range b.structs {
			complete := true
			for method := range def.Methods {
				if b.methods[name][method] == nil {
					complete = false
					break
				}
			}
			if complete {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		def.Implementations = names
	}
	cases := []ContractCase{}
	for tag, implementation := range def.Implementations {
		fn := b.methods[implementation][node.Value]
		if fn == nil {
			continue
		}
		cases = append(cases, ContractCase{Tag: tag, Function: fn.Name})
	}
	if len(cases) == 0 {
		return nil, b.errorf(node, "no concrete implementation of %q provides %q", def.Name, node.Value)
	}
	return b.newExpr(Expr{Kind: ExprContractCall, Type: result, Value: node.Value,
		Args: args, ContractCases: cases, Position: b.pos(node)}), nil
}

func (b *builder) lowerMethodCall(node *ahoy.ASTNode) (*Expr, error) {
	if len(node.Children) == 0 {
		return nil, b.errorf(node, "method call has no receiver")
	}
	receiver, err := b.lowerExpr(node.Children[0])
	if err != nil {
		return nil, err
	}
	if receiver.Kind == ExprVar {
		if def := b.structs[receiver.Value]; def != nil && def.IsSoa && node.Value == "new" {
			args := make([]*Expr, 0, len(def.Fields))
			for _, field := range def.Fields {
				args = append(args, b.newExpr(Expr{Kind: ExprArrayLit, Type: field.Type, Position: b.pos(node)}))
			}
			return b.newExpr(Expr{Kind: ExprObjectLit, Type: StructType(def.Name), Value: def.Name,
				Args: args, Position: b.pos(node)}), nil
		}
	}
	if b.program.structIsSoa(receiver.Type) {
		def := b.structs[receiver.Type.StructName()]
		callArgs := []*ahoy.ASTNode{}
		if len(node.Children) > 1 {
			callArgs = node.Children[1].Children
		}
		switch node.Value {
		case "length":
			if len(callArgs) != 0 {
				return nil, b.errorf(node, "length takes no arguments")
			}
			return b.newExpr(Expr{Kind: ExprSoaLen, Type: TypeInt, Args: []*Expr{receiver}, Position: b.pos(node)}), nil
		case "push":
			if len(callArgs) != len(def.Fields) {
				return nil, b.errorf(node, "push expects %d values, got %d", len(def.Fields), len(callArgs))
			}
			args := []*Expr{receiver}
			for i, field := range def.Fields {
				value, err := b.lowerExpr(callArgs[i])
				if err != nil {
					return nil, err
				}
				value = coerceExpected(value, field.Type.Element())
				if !compatible(field.Type.Element(), value.Type) {
					return nil, b.errorf(callArgs[i], "push value %d has type %s, want %s", i+1, value.Type, field.Type.Element())
				}
				args = append(args, value)
			}
			return b.newExpr(Expr{Kind: ExprSoaPush, Type: TypeVoid, Args: args, Position: b.pos(node)}), nil
		}
	}
	if receiver.Kind == ExprVar && b.contracts[receiver.Value] && node.Value == "from" {
		if len(node.Children) < 2 || len(node.Children[1].Children) != 1 {
			return nil, b.errorf(node, "contract from() expects one value")
		}
		value, err := b.lowerExpr(node.Children[1].Children[0])
		if err != nil {
			return nil, err
		}
		concrete := value.Type
		if concrete.IsPtr() {
			concrete = concrete.PtrElem()
		}
		if !concrete.IsStruct() {
			return nil, b.errorf(node, "contract from() expects a concrete struct, got %s", value.Type)
		}
		if def := b.contractDefs[receiver.Value]; def != nil {
			concreteName := concrete.StructName()
			found := false
			for _, implementation := range def.Implementations {
				if implementation == concreteName {
					found = true
					break
				}
			}
			if !found {
				def.Implementations = append(def.Implementations, concreteName)
			}
		}
		return b.newExpr(Expr{Kind: ExprContractFrom, Type: ContractType(receiver.Value),
			Args: []*Expr{value}, Position: b.pos(node)}), nil
	}
	if receiver.Type.IsContract() {
		return b.lowerContractCall(node, receiver)
	}
	if receiver.Type.IsStruct() {
		if fn := b.methods[receiver.Type.StructName()][node.Value]; fn != nil {
			callArgs := []*ahoy.ASTNode{}
			if len(node.Children) > 1 {
				callArgs = node.Children[1].Children
			}
			if len(callArgs)+1 != len(fn.Params) {
				return nil, b.errorf(node, "method %q expects %d arguments, got %d", node.Value, len(fn.Params)-1, len(callArgs))
			}
			args := []*Expr{receiver}
			for i, argNode := range callArgs {
				value, err := b.lowerExpr(argNode)
				if err != nil {
					return nil, err
				}
				expected := fn.Params[i+1].Type
				value = coerceExpected(value, expected)
				if !compatible(expected, value.Type) {
					return nil, b.errorf(argNode, "argument %d of %q expects %s, got %s", i+1, node.Value, expected, value.Type)
				}
				args = append(args, value)
			}
			return b.newExpr(Expr{Kind: ExprCall, Type: fn.Result, Value: fn.Name, Args: args, Position: b.pos(node)}), nil
		}
	}
	if receiver.Kind == ExprVar {
		if sum, ok := b.sums[receiver.Value]; ok {
			return b.lowerSumConstructor(node, sum)
		}
	}
	callArgs := []*ahoy.ASTNode{}
	if len(node.Children) > 1 {
		callArgs = node.Children[1].Children
	}
	if ft, ok := b.lookupStructField(receiver.Type, node.Value); ok && ft.IsFunc() {
		params, result := b.funcParts(ft)
		if len(callArgs) != len(params) {
			return nil, b.errorf(node, "function field %q expects %d arguments, got %d", node.Value, len(params), len(callArgs))
		}
		callee := b.newExpr(Expr{Kind: ExprMember, Type: ft, Value: node.Value,
			Args: []*Expr{receiver}, Position: b.pos(node)})
		args := []*Expr{callee}
		for i, argNode := range callArgs {
			value, err := b.lowerExpr(argNode)
			if err != nil {
				return nil, err
			}
			value = coerceExpected(value, params[i])
			if !compatible(params[i], value.Type) {
				return nil, b.errorf(argNode, "argument %d expects %s, got %s", i+1, params[i], value.Type)
			}
			args = append(args, value)
		}
		return b.newExpr(Expr{Kind: ExprIndirectCall, Type: result, Args: args, Position: b.pos(node)}), nil
	}
	if receiver.Type == TypeReflect {
		if len(callArgs) == 0 {
			return nil, b.errorf(node, "reflect call needs an enum")
		}
		enumName := astPath(callArgs[0])
		enum := b.enums[enumName]
		if enum == nil {
			return nil, b.errorf(node, "unknown reflect enum %q", enumName)
		}
		switch node.Value {
		case "member_count":
			return b.newExpr(Expr{Kind: ExprLiteral, Type: TypeInt,
				Value: strconv.Itoa(len(enum.Members)), Position: b.pos(node)}), nil
		case "member_name", "member_index":
			if len(callArgs) < 2 {
				return nil, b.errorf(node, "%s needs an index", node.Value)
			}
			indexExpr, err := b.lowerExpr(callArgs[1])
			if err != nil {
				return nil, err
			}
			index, err := strconv.Atoi(indexExpr.Value)
			if err != nil || index < 0 || index >= len(enum.Members) {
				return nil, b.errorf(node, "invalid reflect index %q", indexExpr.Value)
			}
			if node.Value == "member_index" {
				return b.newExpr(Expr{Kind: ExprLiteral, Type: TypeInt, Value: strconv.Itoa(index), Position: b.pos(node)}), nil
			}
			return b.newExpr(Expr{Kind: ExprLiteral, Type: TypeString, Value: enum.Members[index], Position: b.pos(node)}), nil
		default:
			return nil, b.errorf(node, "unsupported reflect method %q", node.Value)
		}
	}
	if receiver.Type.IsCStruct() {
		external := map[string]struct {
			name   string
			result Type
		}{
			"result":        {"ahoy_jobs_result", TypeString},
			"done":          {"ahoy_jobs_done", TypeBool},
			"wait":          {"ahoy_jobs_wait", TypeInt},
			"drain":         {"ahoy_jobs_drain", TypeInt},
			"count":         {"ahoy_jobs_count", TypeInt},
			"cancel":        {"ahoy_jobs_cancel", TypeVoid},
			"stop":          {"ahoy_jobs_stop", TypeVoid},
			"submit":        {"ahoy_jobs_submit", CStructType("job", "struct AhoyJob*")},
			"parloop":       {"ahoy_parloop", TypeVoid},
			"parloop_retry": {"ahoy_parloop_retry", TypeBool},
		}
		if mapped, ok := external[node.Value]; ok {
			lowered := make([]*Expr, 0, len(callArgs))
			for _, argNode := range callArgs {
				value, err := b.lowerExpr(argNode)
				if err != nil {
					return nil, err
				}
				lowered = append(lowered, value)
			}
			args := []*Expr{receiver}
			switch node.Value {
			case "result", "done", "wait", "cancel":
				// These legacy helpers take the job, not the pool receiver.
				if len(lowered) == 0 {
					args = []*Expr{receiver}
				} else {
					args = lowered[:1]
				}
			default:
				args = append(args, lowered...)
			}
			return b.newExpr(Expr{Kind: ExprCall, Type: mapped.result, Value: mapped.name,
				Args: args, Position: b.pos(node)}), nil
		}
	}
	if !receiver.Type.IsContainer() && receiver.Type != TypeString {
		return nil, b.errorf(node, "method %q on non-container %s", node.Value, receiver.Type)
	}
	switch node.Value {
	case "view":
		if len(callArgs) != 2 {
			return nil, b.errorf(node, "view expects start and end")
		}
		start, err := b.lowerExpr(callArgs[0])
		if err != nil {
			return nil, err
		}
		end, err := b.lowerExpr(callArgs[1])
		if err != nil {
			return nil, err
		}
		if start.Type != TypeInt || end.Type != TypeInt {
			return nil, b.errorf(node, "view bounds must be int")
		}
		return b.newExpr(Expr{Kind: ExprViewNew, Type: Type("view[" + string(receiver.Type.Element()) + "]"),
			Args: []*Expr{receiver, start, end}, Position: b.pos(node)}), nil
	case "all", "filter", "count_if", "find_index", "find":
		if len(callArgs) != 1 || callArgs[0].Type != ahoy.NODE_LAMBDA {
			return nil, b.unsupported(node, "predicate callback (expected a lambda)")
		}
		param, body, err := b.lowerLambda(callArgs[0], receiver.Type.Element())
		if err != nil {
			return nil, err
		}
		if body.Type != TypeBool {
			return nil, b.errorf(callArgs[0], "predicate has type %s, want bool", body.Type)
		}
		result := TypeBool
		switch node.Value {
		case "filter":
			result = Type("array[" + string(receiver.Type.Element()) + "]")
		case "count_if", "find_index":
			result = TypeInt
		case "find":
			result = receiver.Type.Element()
		}
		return b.newExpr(Expr{Kind: ExprPredicate, Type: result, Value: node.Value, Param: param,
			Args: []*Expr{receiver, body}, Position: b.pos(node)}), nil
	case "byte_len":
		if receiver.Type != TypeString || len(callArgs) != 0 {
			return nil, b.errorf(node, "byte_len takes no arguments")
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeInt, Value: "ahoy_string_byte_len",
			Args: []*Expr{receiver}, Position: b.pos(node)}), nil
	case "utf8_len":
		if receiver.Type != TypeString || len(callArgs) != 0 {
			return nil, b.errorf(node, "utf8_len takes no arguments")
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeInt, Value: "ahoy_string_utf8_len",
			Args: []*Expr{receiver}, Position: b.pos(node)}), nil
	case "byte_at":
		if receiver.Type != TypeString || len(callArgs) != 1 {
			return nil, b.errorf(node, "byte_at expects an index")
		}
		index, err := b.lowerExpr(callArgs[0])
		if err != nil {
			return nil, err
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeInt, Value: "ahoy_string_byte_at",
			Args: []*Expr{receiver, index}, Position: b.pos(node)}), nil
	case "contains":
		if receiver.Type != TypeString || len(callArgs) != 1 {
			return nil, b.errorf(node, "contains expects one string")
		}
		piece, err := b.lowerExpr(callArgs[0])
		if err != nil {
			return nil, err
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeBool, Value: "ahoy_string_contains",
			Args: []*Expr{receiver, piece}, Position: b.pos(node)}), nil
	case "dupe":
		if receiver.Type != TypeString || len(callArgs) != 0 {
			return nil, b.errorf(node, "dupe takes no arguments")
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeString, Value: "ahoy_string_dup",
			Args: []*Expr{receiver}, Position: b.pos(node)}), nil
	case "insert_at":
		if receiver.Type != TypeString || len(callArgs) != 2 {
			return nil, b.errorf(node, "insert_at expects an index and a codepoint")
		}
		index, err := b.lowerExpr(callArgs[0])
		if err != nil {
			return nil, err
		}
		ch, err := b.lowerExpr(callArgs[1])
		if err != nil {
			return nil, err
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeString, Value: "ahoy_string_insert_at",
			Args: []*Expr{receiver, index, ch}, Position: b.pos(node)}), nil
	case "replace", "prefix", "byte_slice", "delete_range":
		want := 1
		cname := "ahoy_string_prefix"
		switch node.Value {
		case "replace":
			want, cname = 2, "ahoy_string_replace"
		case "byte_slice", "delete_range":
			want, cname = 2, "ahoy_string_"+node.Value
		}
		if receiver.Type != TypeString || len(callArgs) != want {
			return nil, b.errorf(node, "%s expects %d arguments", node.Value, want)
		}
		args := []*Expr{receiver}
		for _, argNode := range callArgs {
			value, err := b.lowerExpr(argNode)
			if err != nil {
				return nil, err
			}
			args = append(args, value)
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeString, Value: cname, Args: args, Position: b.pos(node)}), nil
	case "strip", "trim":
		if receiver.Type != TypeString || len(callArgs) != 0 {
			return nil, b.errorf(node, "%s takes no arguments", node.Value)
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeString, Value: "ahoy_string_trim",
			Args: []*Expr{receiver}, Position: b.pos(node)}), nil
	case "split":
		if receiver.Type != TypeString || len(callArgs) != 1 {
			return nil, b.errorf(node, "split expects one separator")
		}
		sep, err := b.lowerExpr(callArgs[0])
		if err != nil {
			return nil, err
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: Type("array[string]"), Value: "ahoy_string_split",
			Args: []*Expr{receiver, sep}, Position: b.pos(node)}), nil
	case "lower", "upper":
		if receiver.Type != TypeString || len(callArgs) != 0 {
			return nil, b.errorf(node, "unsupported %s call", node.Value)
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeString, Value: node.Value, Args: []*Expr{receiver}, Position: b.pos(node)}), nil
	case "has":
		if len(callArgs) != 1 {
			return nil, b.errorf(node, "has expects one value")
		}
		value, err := b.lowerExpr(callArgs[0])
		if err != nil {
			return nil, err
		}
		return b.newExpr(Expr{Kind: ExprArrayHas, Type: TypeBool, Value: string(receiver.Type),
			Args: []*Expr{receiver, value}, Position: b.pos(node)}), nil
	case "pop":
		if len(callArgs) != 0 {
			return nil, b.errorf(node, "pop takes no arguments")
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeVoid, Value: "pop", Args: []*Expr{receiver}, Position: b.pos(node)}), nil
	case "clear":
		if len(callArgs) != 0 {
			return nil, b.errorf(node, "clear takes no arguments")
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeVoid, Value: "clear", Args: []*Expr{receiver}, Position: b.pos(node)}), nil
	case "map":
		if len(callArgs) != 1 || callArgs[0].Type != ahoy.NODE_LAMBDA {
			return nil, b.unsupported(node, "map callback (expected a lambda)")
		}
		param, body, err := b.lowerLambda(callArgs[0], receiver.Type.Element())
		if err != nil {
			return nil, err
		}
		return b.newExpr(Expr{Kind: ExprMap, Type: ArrayType(body.Type), Value: param,
			Args: []*Expr{receiver, body}, Position: b.pos(node)}), nil
	case "any":
		if len(callArgs) != 1 || callArgs[0].Type != ahoy.NODE_LAMBDA {
			return nil, b.unsupported(node, "any callback (expected a lambda)")
		}
		param, body, err := b.lowerLambda(callArgs[0], receiver.Type.Element())
		if err != nil {
			return nil, err
		}
		if body.Type != TypeBool {
			return nil, b.errorf(callArgs[0], "any predicate has type %s, want bool", body.Type)
		}
		return b.newExpr(Expr{Kind: ExprAny, Type: TypeBool, Value: param,
			Args: []*Expr{receiver, body}, Position: b.pos(node)}), nil
	case "length":
		if len(callArgs) != 0 {
			return nil, b.errorf(node, "length takes no arguments")
		}
		if receiver.Type == TypeString {
			return b.newExpr(Expr{Kind: ExprCall, Type: TypeInt, Value: "ahoy_string_byte_len",
				Args: []*Expr{receiver}, Position: b.pos(node)}), nil
		}
		return b.newExpr(Expr{Kind: ExprLen, Type: TypeInt, Args: []*Expr{receiver}, Position: b.pos(node)}), nil
	case "push":
		if len(callArgs) != 1 {
			return nil, b.errorf(node, "push takes one argument")
		}
		value, err := b.lowerExpr(callArgs[0])
		if err != nil {
			return nil, err
		}
		value = coerceExpected(value, receiver.Type.Element())
		if !compatible(receiver.Type.Element(), value.Type) {
			return nil, b.errorf(node, "push value has type %s, want %s", value.Type, receiver.Type.Element())
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeVoid, Value: "push", Args: []*Expr{receiver, value}, Position: b.pos(node)}), nil
	default:
		return nil, b.unsupported(node, fmt.Sprintf("array method %q", node.Value))
	}
}

func (b *builder) lowerObjectLiteral(node *ahoy.ASTNode) (*Expr, error) {
	if cdef, ok := b.cstructs[node.Value]; ok {
		if len(node.Children) != 0 {
			args := make([]*Expr, 0, len(node.Children))
			names := make([]string, 0, len(node.Children))
			for _, property := range node.Children {
				if property.Type != ahoy.NODE_OBJECT_PROPERTY || len(property.Children) != 1 {
					return nil, b.unsupported(property, "C struct field initializer form")
				}
				value, err := b.lowerExpr(property.Children[0])
				if err != nil {
					return nil, err
				}
				args = append(args, value)
				names = append(names, property.Value)
			}
			return b.newExpr(Expr{Kind: ExprObjectLit, Type: CStructType(cdef.Name, cdef.CType), Value: cdef.Name,
				Args: args, FieldNames: names, Position: b.pos(node)}), nil
		}
		return b.newExpr(Expr{Kind: ExprObjectLit, Type: CStructType(cdef.Name, cdef.CType), Value: cdef.Name,
			Position: b.pos(node)}), nil
	}
	def, ok := b.structs[node.Value]
	if !ok {
		return nil, b.errorf(node, "unknown struct %q", node.Value)
	}
	values := map[string]*Expr{}
	for _, property := range node.Children {
		var field *StructField
		for i := range def.Fields {
			if def.Fields[i].Name == property.Value {
				field = &def.Fields[i]
				break
			}
		}
		if field == nil {
			return nil, b.errorf(property, "struct %q has no field %q", node.Value, property.Value)
		}
		if len(property.Children) != 1 {
			return nil, b.errorf(property, "field %q needs one value", property.Value)
		}
		value, err := b.lowerExprFor(property.Children[0], field.Type)
		if err != nil {
			return nil, err
		}
		value = coerceExpected(value, field.Type)
		if !compatible(field.Type, value.Type) {
			return nil, b.errorf(property, "field %q has type %s, want %s", property.Value, value.Type, field.Type)
		}
		values[property.Value] = value
	}
	args := make([]*Expr, 0, len(def.Fields))
	for _, field := range def.Fields {
		value, ok := values[field.Name]
		if !ok {
			if field.Default != nil {
				value = field.Default
			} else if field.Type.IsDict() {
				value = b.newExpr(Expr{Kind: ExprDictLit, Type: field.Type, Position: b.pos(node)})
			} else if field.Type.IsArray() || field.Type.IsBuffer() {
				// Legacy gives every container field a fresh empty container
				// in a struct literal, rather than a NULL slot.
				value = b.newExpr(Expr{Kind: ExprArrayLit, Type: field.Type, Position: b.pos(node)})
			} else {
				value = b.zeroLiteral(field.Type)
			}
		}
		args = append(args, value)
	}
	return b.newExpr(Expr{Kind: ExprObjectLit, Type: StructType(def.Name), Value: def.Name, Args: args, Position: b.pos(node)}), nil
}

// resolveFuncType resolves plain named types inside a function signature to
// the concrete struct/contract/cstruct types known to this program.
func (b *builder) resolveFuncType(t Type) Type {
	if t.IsArray() {
		return ArrayType(b.resolveFuncType(t.Element()))
	}
	if t.IsPtr() {
		return PtrType(b.resolveFuncType(t.PtrElem()))
	}
	s := string(t)
	if len(s) > 0 && s[0] >= 'A' && s[0] <= 'Z' && !t.IsStruct() && !t.IsCStruct() && !t.IsContract() {
		if resolved, err := b.resolveType(s); err == nil {
			return resolved
		}
	}
	return t
}

func (b *builder) funcParts(t Type) ([]Type, Type) {
	params, result := t.FuncParts()
	for i := range params {
		params[i] = b.resolveFuncType(params[i])
	}
	return params, b.resolveFuncType(result)
}

func (b *builder) lookupStructField(typ Type, name string) (Type, bool) {
	if typ.IsPtr() {
		typ = typ.PtrElem()
	}
	if typ.IsCStruct() {
		if def := b.cstructs[typ.CStructName()]; def != nil {
			for _, field := range def.Fields {
				if field.Name == name {
					return field.Type, true
				}
			}
			// C structs declared in headers are not parsed field-by-field in
			// every case; treat unknown fields as opaque integers.
			return TypeInt, true
		}
	}
	if def := b.structs[typ.StructName()]; def != nil {
		for _, field := range def.Fields {
			if field.Name == name {
				return field.Type, true
			}
		}
	}
	return TypeVoid, false
}

func (b *builder) lowerMember(node *ahoy.ASTNode) (*Expr, error) {
	if len(node.Children) != 1 {
		return nil, b.unsupported(node, "struct member form")
	}
	receiver, err := b.lowerExpr(node.Children[0])
	if err != nil {
		return nil, err
	}
	if receiver.Type.IsPtr() {
		memberType, ok := b.lookupStructField(receiver.Type.PtrElem(), node.Value)
		if ok {
			return b.newExpr(Expr{Kind: ExprMember, Type: memberType, Value: node.Value,
				Args: []*Expr{receiver}, Position: b.pos(node)}), nil
		}
	}
	if receiver.Kind == ExprLiteral && receiver.Type == TypeInt && len(receiver.Value) > 0 &&
		receiver.Value[0] >= 'A' && receiver.Value[0] <= 'Z' {
		// C enum constants are spelled Outer_member in generated C.
		return b.newExpr(Expr{Kind: ExprLiteral, Type: TypeInt,
			Value: receiver.Value + "_" + node.Value, Position: b.pos(node)}), nil
	}
	if receiver.Kind == ExprVar {
		if enum, ok := b.enums[receiver.Value]; ok {
			for i, member := range enum.Members {
				if member == node.Value {
					return b.newExpr(Expr{Kind: ExprLiteral, Type: TypeInt,
						Value: strconv.Itoa(i), Position: b.pos(node)}), nil
				}
			}
			return nil, b.errorf(node, "enum %q has no member %q", enum.Name, node.Value)
		}
	}
	if receiver.Type == TypeString && node.Value == "length" {
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeInt, Value: "ahoy_string_byte_len",
			Args: []*Expr{receiver}, Position: b.pos(node)}), nil
	}
	if receiver.Type == TypeInt {
		// Field of an imported C struct whose type was lost; the generated C
		// still sees the real struct type, so pass the access through.
		return b.newExpr(Expr{Kind: ExprMember, Type: TypeInt, Value: node.Value,
			Args: []*Expr{receiver}, Position: b.pos(node)}), nil
	}
	if receiver.Type.IsCStruct() {
		if cdef := b.cstructs[receiver.Type.CStructName()]; cdef != nil {
			for _, field := range cdef.Fields {
				if field.Name == node.Value {
					return b.newExpr(Expr{Kind: ExprMember, Type: field.Type, Value: field.Name,
						Args: []*Expr{receiver}, Position: b.pos(node)}), nil
				}
			}
		}
		// Imported C struct fields are not always parsed; treat unknown
		// fields as opaque integers, matching legacy's pointer-sized slots.
		return b.newExpr(Expr{Kind: ExprMember, Type: TypeInt, Value: node.Value,
			Args: []*Expr{receiver}, Position: b.pos(node)}), nil
	}
	if receiver.Type.IsContainer() && node.Value == "length" {
		return b.newExpr(Expr{Kind: ExprLen, Type: TypeInt, Args: []*Expr{receiver}, Position: b.pos(node)}), nil
	}
	if receiver.Type.IsDict() && (node.Value == "length" || node.Value == "size") {
		return b.newExpr(Expr{Kind: ExprDictLen, Type: TypeInt, Args: []*Expr{receiver}, Position: b.pos(node)}), nil
	}
	if !receiver.Type.IsStruct() {
		return nil, b.errorf(node, "member %q on non-struct %s", node.Value, receiver.Type)
	}
	def, ok := b.structs[receiver.Type.StructName()]
	if !ok {
		return nil, b.errorf(node, "unknown struct %q", receiver.Type.StructName())
	}
	for _, field := range def.Fields {
		if field.Name == node.Value {
			return b.newExpr(Expr{Kind: ExprMember, Type: field.Type, Value: field.Name,
				Args: []*Expr{receiver}, Position: b.pos(node)}), nil
		}
	}
	return nil, b.errorf(node, "struct %q has no field %q", def.Name, node.Value)
}

// lowerFString turns the parser's alternating literal/expression children
// into left-associated string concatenations. Non-string values are explicitly
// stringified so the C11 emitter can choose the same formats as the legacy
// backend (notably %f for floats).
func (b *builder) lowerFString(node *ahoy.ASTNode) (*Expr, error) {
	pieces := node.Children
	if len(pieces) == 0 {
		return b.newExpr(Expr{Kind: ExprLiteral, Type: TypeString, Value: node.Value, Position: b.pos(node)}), nil
	}
	var result *Expr
	for _, piece := range pieces {
		value, err := b.lowerExpr(piece)
		if err != nil {
			return nil, err
		}
		if value.Type == TypeVoid {
			return nil, b.errorf(piece, "cannot interpolate a void value")
		}
		if value.Type != TypeString || piece.FormatSpec != "" {
			value = b.newExpr(Expr{Kind: ExprStringify, Type: TypeString, Value: piece.FormatSpec, Args: []*Expr{value}, Position: b.pos(piece)})
		}
		if result == nil {
			result = value
			continue
		}
		result = b.newExpr(Expr{Kind: ExprBinary, Type: TypeString, Value: "+", Args: []*Expr{result, value}, Position: b.pos(node)})
	}
	return result, nil
}

func (b *builder) zeroLiteral(typ Type) *Expr {
	value := "0"
	switch {
	case typ == TypeString:
		value = ""
	case typ == TypeBool:
		value = "false"
	case typ.IsFloat():
		value = "0.0"
	}
	return b.newExpr(Expr{Kind: ExprLiteral, Type: typ, Value: value})
}

func (b *builder) lowerSumConstructor(node *ahoy.ASTNode, def *SumDef) (*Expr, error) {
	variantIndex := -1
	var variant *SumVariant
	for i := range def.Variants {
		if def.Variants[i].Name == node.Value {
			variantIndex = i
			variant = &def.Variants[i]
			break
		}
	}
	if variant == nil {
		return nil, b.errorf(node, "sum %q has no variant %q", def.Name, node.Value)
	}
	callArgs := []*ahoy.ASTNode{}
	if len(node.Children) > 1 {
		callArgs = node.Children[1].Children
	}
	if len(callArgs) != len(variant.Fields) {
		return nil, b.errorf(node, "variant %q expects %d values, got %d", variant.Name, len(variant.Fields), len(callArgs))
	}
	values := map[string]*Expr{}
	for i, field := range variant.Fields {
		value, err := b.lowerExpr(callArgs[i])
		if err != nil {
			return nil, err
		}
		value = coerceExpected(value, field.Type)
		if !compatible(field.Type, value.Type) {
			return nil, b.errorf(callArgs[i], "variant %q field %q has type %s, want %s",
				variant.Name, field.Name, value.Type, field.Type)
		}
		values[field.Name] = value
	}
	structDef := b.structs[def.Name]
	if structDef == nil {
		return nil, b.errorf(node, "sum %q has no payload struct", def.Name)
	}
	args := make([]*Expr, 0, len(structDef.Fields))
	for _, field := range structDef.Fields {
		if field.Name == "kind" {
			args = append(args, b.newExpr(Expr{Kind: ExprLiteral, Type: TypeInt,
				Value: strconv.Itoa(variantIndex), Position: b.pos(node)}))
			continue
		}
		if value, ok := values[field.Name]; ok {
			args = append(args, value)
		} else {
			args = append(args, b.zeroLiteral(field.Type))
		}
	}
	return b.newExpr(Expr{Kind: ExprObjectLit, Type: StructType(def.Name), Value: def.Name,
		Args: args, Position: b.pos(node)}), nil
}

func (b *builder) lowerBinary(node *ahoy.ASTNode) (*Expr, error) {
	if len(node.Children) != 2 {
		return nil, b.errorf(node, "binary operator %q needs two operands", node.Value)
	}
	if node.Value == "named_arg" {
		return nil, b.unsupported(node, "named arguments")
	}
	left, err := b.lowerExpr(node.Children[0])
	if err != nil {
		return nil, err
	}
	right, err := b.lowerExpr(node.Children[1])
	if err != nil {
		return nil, err
	}
	op := node.Value
	result := TypeBool
	if op == "is" || op == "is not" || op == "==" || op == "!=" {
		if left.Kind == ExprFuncRef && right.Type.IsFunc() {
			left = b.newExpr(Expr{Kind: ExprFuncRef, Type: right.Type, Value: left.Value, Position: left.Position})
		}
		if right.Kind == ExprFuncRef && left.Type.IsFunc() {
			right = b.newExpr(Expr{Kind: ExprFuncRef, Type: left.Type, Value: right.Value, Position: right.Position})
		}
	}
	if op == "+" && (left.Type == TypeString || right.Type == TypeString) {
		return b.newExpr(Expr{Kind: ExprBinary, Type: TypeString, Value: op, Args: []*Expr{left, right}, Position: b.pos(node)}), nil
	}
	switch op {
	case "+", "-", "*", "/", "%", "**":
		if !numericLike(left.Type) || !numericLike(right.Type) {
			return nil, b.errorf(node, "operator %q needs numeric operands, got %s and %s", op, left.Type, right.Type)
		}
		if op == "%" && !(numericLike(left.Type) && numericLike(right.Type)) {
			return nil, b.errorf(node, "operator %% needs integer operands")
		}
		result = numericResult(left.Type, right.Type)
	case "<", "<=", ">", ">=":
		if !numericLike(left.Type) || !numericLike(right.Type) {
			return nil, b.errorf(node, "operator %q needs numeric operands", op)
		}
	case "is", "is not", "==", "!=":
		if left.Type == TypeString && right.Type == TypeString {
			// String equality is value equality in Ahoy.
		} else if !(compatible(left.Type, right.Type) || (numericLike(left.Type) && numericLike(right.Type))) {
			return nil, b.errorf(node, "cannot compare %s with %s", left.Type, right.Type)
		}
	case "and", "or":
		if !isTruthy(left.Type) || !isTruthy(right.Type) {
			return nil, b.errorf(node, "operator %q needs bool operands", op)
		}
	case "&", "|", "~", "<<", ">>":
		if !left.Type.IsInteger() || !right.Type.IsInteger() {
			return nil, b.errorf(node, "operator %q needs integer operands", op)
		}
		result = numericResult(left.Type, right.Type)
	default:
		return nil, b.unsupported(node, fmt.Sprintf("binary operator %q", op))
	}
	return b.newExpr(Expr{Kind: ExprBinary, Type: result, Value: op, Args: []*Expr{left, right}, Position: b.pos(node)}), nil
}

func (b *builder) lowerUnary(node *ahoy.ASTNode) (*Expr, error) {
	if len(node.Children) != 1 {
		return nil, b.errorf(node, "unary operator %q needs one operand", node.Value)
	}
	arg, err := b.lowerExpr(node.Children[0])
	if err != nil {
		return nil, err
	}
	if node.Value == "&" && len(node.Children) == 1 && node.Children[0].Type == ahoy.NODE_IDENTIFIER {
		name := node.Children[0].Value
		_, isCFunc := b.cCFuncs[normCFuncName(name)]
		if _, isFunc := b.funcs[name]; isFunc || isCFunc {
			return b.newExpr(Expr{Kind: ExprFuncRef, Type: CStructType("AhoyFn", "AhoyFn"),
				Value: name, Position: b.pos(node)}), nil
		}
		if typ, ok := b.lookup(name); ok && typ.IsValueType() {
			return b.newExpr(Expr{Kind: ExprAddrOf, Type: PtrType(typ),
				Args: []*Expr{arg}, Position: b.pos(node)}), nil
		}
	}
	switch node.Value {
	case "not":
		if arg.Type != TypeBool && !arg.Type.IsNumeric() && !arg.Type.IsPtr() && !isOpaque(arg.Type) {
			return nil, b.errorf(node, "not needs bool, got %s", arg.Type)
		}
		return b.newExpr(Expr{Kind: ExprUnary, Type: TypeBool, Value: "not", Args: []*Expr{arg}, Position: b.pos(node)}), nil
	case "-", "+":
		if !arg.Type.IsNumeric() {
			return nil, b.errorf(node, "unary %s needs a numeric operand", node.Value)
		}
		return b.newExpr(Expr{Kind: ExprUnary, Type: arg.Type, Value: node.Value, Args: []*Expr{arg}, Position: b.pos(node)}), nil
	case "!":
		if !arg.Type.IsInteger() {
			return nil, b.errorf(node, "! needs an integer operand")
		}
		return b.newExpr(Expr{Kind: ExprUnary, Type: arg.Type, Value: "!", Args: []*Expr{arg}, Position: b.pos(node)}), nil
	default:
		return nil, b.unsupported(node, fmt.Sprintf("unary operator %q", node.Value))
	}
}

func (b *builder) lowerCall(node *ahoy.ASTNode) (*Expr, error) {
	if node.Value == "print" || node.Value == "ahoy" {
		args := make([]*Expr, 0, len(node.Children))
		for _, arg := range node.Children {
			expr, err := b.lowerExpr(arg)
			if err != nil {
				return nil, err
			}
			if !expr.Type.IsScalar() && !expr.Type.IsContainer() && !expr.Type.IsDict() {
				return nil, b.errorf(arg, "print does not support %s in the typed-IR backend", expr.Type)
			}
			args = append(args, expr)
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeVoid, Value: "print", Args: args, Position: b.pos(node)}), nil
	}
	if node.Value == "dbg" {
		if len(node.Children) != 1 {
			return nil, b.errorf(node, "dbg takes exactly one argument: dbg(expr)")
		}
		arg, err := b.lowerExpr(node.Children[0])
		if err != nil {
			return nil, err
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: arg.Type, Value: "dbg", Text: node.SourceText,
			Args: []*Expr{arg}, Position: b.pos(node)}), nil
	}
	if node.Value == "test_seed" {
		if len(node.Children) != 0 {
			return nil, b.errorf(node, "test_seed takes no arguments: test_seed()")
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeInt, Value: "test_seed", Position: b.pos(node)}), nil
	}
	if node.Value == "ahoy_task_count" {
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeInt, Value: node.Value, Position: b.pos(node)}), nil
	}
	if node.Value == "ahoy_tasks" {
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeString, Value: node.Value, Position: b.pos(node)}), nil
	}
	if node.Value == "sleep" {
		if len(node.Children) != 1 {
			return nil, b.errorf(node, "sleep expects one argument")
		}
		value, err := b.lowerExpr(node.Children[0])
		if err != nil {
			return nil, err
		}
		if value.Type != TypeInt {
			return nil, b.errorf(node, "sleep expects int milliseconds, got %s", value.Type)
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeVoid, Value: "sleep", Args: []*Expr{value}, Position: b.pos(node)}), nil
	}
	if node.Value == "ahoy_wait" {
		args := make([]*Expr, 0, len(node.Children))
		for _, arg := range node.Children {
			value, err := b.lowerExpr(arg)
			if err != nil {
				return nil, err
			}
			if value.Type != TypeInt {
				return nil, b.errorf(arg, "ahoy_wait expects an int timeout, got %s", value.Type)
			}
			args = append(args, value)
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeVoid, Value: node.Value, Args: args, Position: b.pos(node)}), nil
	}
	if node.Value == "grow" && len(node.Children) == 2 {
		base, err := b.lowerExpr(node.Children[0])
		if err != nil {
			return nil, err
		}
		size, err := b.lowerExpr(node.Children[1])
		if err != nil {
			return nil, err
		}
		if !base.Type.IsContainer() {
			return nil, b.errorf(node, "grow expects a buffer, got %s", base.Type)
		}
		return b.newExpr(Expr{Kind: ExprGrow, Type: base.Type,
			Args: []*Expr{base, size}, Position: b.pos(node)}), nil
	}
	if hint, ok := map[string]Type{
		"fs_list": ArrayType(TypeString), "fs_read_text": TypeString, "str_hash": TypeInt,
		"fs_read_bytes": TypeString, "exec_capture": TypeString,
		"path_join": TypeString, "path_parent": TypeString,
		"path_name": TypeString, "cwd": TypeString, "exe_dir": TypeString,
		"env_get": TypeString, "clock_string": TypeString,
		"argv": TypeString, "sb_text": TypeString, "load_file_text": TypeString,
		"read_text": TypeString, "input": TypeString,
		"jobs": CStructType("pool", "struct AhoyPool*"),
	}[node.Value]; ok {
		args := []*Expr{}
		for _, argNode := range node.Children {
			value, err := b.lowerExpr(argNode)
			if err != nil {
				return nil, err
			}
			args = append(args, value)
		}
		if _, exists := b.funcs[node.Value]; !exists {
			fn := &Function{Name: node.Value, Result: hint, External: true, Position: b.pos(node)}
			for i, value := range args {
				fn.Params = append(fn.Params, Parameter{Name: fmt.Sprintf("p%d", i), Type: value.Type})
			}
			b.funcs[node.Value] = fn
			b.importedFuncs[node.Value] = true
			b.program.Functions = append(b.program.Functions, fn)
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: hint, Value: node.Value, Args: args, Position: b.pos(node)}), nil
	}
	if node.Value == "free" {
		if len(node.Children) != 1 {
			return nil, b.errorf(node, "free expects one argument")
		}
		value, err := b.lowerExpr(node.Children[0])
		if err != nil {
			return nil, err
		}
		return b.newExpr(Expr{Kind: ExprCall, Type: TypeVoid, Value: "free", Args: []*Expr{value}, Position: b.pos(node)}), nil
	}
	if node.Value == "len" || node.Value == "length" {
		if len(node.Children) != 1 {
			return nil, b.errorf(node, "%s expects one argument", node.Value)
		}
		base, err := b.lowerExpr(node.Children[0])
		if err != nil {
			return nil, err
		}
		if base.Type == TypeString {
			return b.newExpr(Expr{Kind: ExprCall, Type: TypeInt, Value: "ahoy_string_byte_len",
				Args: []*Expr{base}, Position: b.pos(node)}), nil
		}
		if !base.Type.IsContainer() {
			return nil, b.errorf(node, "%s expects an array, buffer, or view, got %s", node.Value, base.Type)
		}
		return b.newExpr(Expr{Kind: ExprLen, Type: TypeInt, Args: []*Expr{base}, Position: b.pos(node)}), nil
	}
	if node.Value == "buffer" || node.Value == "buffer_int" {
		expected := Type("buffer[f32]")
		if node.Value == "buffer_int" {
			expected = Type("buffer[int]")
		}
		return b.lowerBufferCall(node, expected)
	}
	{
		if lambdaName, ok := b.lambdaBindings[node.Value]; ok {
			var lambda *Lambda
			for _, candidate := range b.program.Lambdas {
				if candidate.Name == lambdaName {
					lambda = candidate
					break
				}
			}
			if lambda == nil {
				return nil, b.errorf(node, "unknown function value %q", node.Value)
			}
			if len(node.Children) != len(lambda.Params) {
				return nil, b.errorf(node, "function value expects %d arguments, got %d", len(lambda.Params), len(node.Children))
			}
			inlined := lambda.Body
			for i, param := range lambda.Params {
				value, err := b.lowerExpr(node.Children[i])
				if err != nil {
					return nil, err
				}
				value = coerceExpected(value, param.Type)
				if !compatible(param.Type, value.Type) {
					return nil, b.errorf(node.Children[i], "argument %d expects %s, got %s", i+1, param.Type, value.Type)
				}
				inlined = substituteExpr(inlined, param.Name, value)
			}
			inlined = coerceExpected(inlined, lambda.Result)
			if lambda.Result != TypeVoid && !compatible(lambda.Result, inlined.Type) {
				return nil, b.errorf(node, "function value body has type %s, want %s", inlined.Type, lambda.Result)
			}
			return inlined, nil
		}
	}
	if calleeType, ok := b.lookup(node.Value); ok && calleeType.IsFunc() {
		params, result := b.funcParts(calleeType)
		if len(node.Children) != len(params) {
			return nil, b.errorf(node, "function value expects %d arguments, got %d", len(params), len(node.Children))
		}
		args := []*Expr{{Kind: ExprVar, Type: calleeType, Value: node.Value, Position: b.pos(node)}}
		for i, argNode := range node.Children {
			value, err := b.lowerExpr(argNode)
			if err != nil {
				return nil, err
			}
			value = coerceExpected(value, params[i])
			if !compatible(params[i], value.Type) {
				return nil, b.errorf(argNode, "argument %d expects %s, got %s", i+1, params[i], value.Type)
			}
			args = append(args, value)
		}
		return b.newExpr(Expr{Kind: ExprIndirectCall, Type: result, Args: args, Position: b.pos(node)}), nil
	}
	if len(node.Children) == 1 {
		if castType, err := normalizeType(node.Value); err == nil && castType.IsValueType() {
			value, err := b.lowerExpr(node.Children[0])
			if err != nil {
				return nil, err
			}
			if castType == TypeString && value.Type != TypeString {
				value = b.newExpr(Expr{Kind: ExprStringify, Type: TypeString, Args: []*Expr{value}, Position: b.pos(node)})
			}
			return b.newExpr(Expr{Kind: ExprCast, Type: castType, Args: []*Expr{value}, Position: b.pos(node)}), nil
		}
	}
	fn, ok := b.funcs[node.Value]
	if !ok && len(b.program.Imports) > 0 {
		params := make([]Parameter, 0, len(node.Children))
		for i, argNode := range node.Children {
			arg, err := b.lowerExpr(argNode)
			if err != nil {
				return nil, err
			}
			params = append(params, Parameter{Name: fmt.Sprintf("p%d", i), Type: arg.Type})
		}
		result := b.externalHint
		if b.cVoidFuncs[node.Value] || b.voidBuiltins[node.Value] {
			result = TypeVoid
		} else if declared, ok := b.cFuncResults[node.Value]; ok {
			if typ, err := b.resolveType(declared); err == nil {
				result = typ
			}
		} else if result == TypeVoid || result == "" {
			result = CStructType("opaque", "opaque")
		}
		name := node.Value
		if info, ok := b.cCFuncs[normCFuncName(node.Value)]; ok {
			name = info.name
			if typ, err := b.resolveType(info.result); err == nil {
				result = typ
			}
		}
		fn = &Function{Name: name, Params: params, Result: result, External: true, Position: b.pos(node)}
		b.importedFuncs[node.Value] = true
		b.funcs[node.Value] = fn
		b.program.Functions = append(b.program.Functions, fn)
		ok = true
	}
	if !ok {
		return nil, b.errorf(node, "unknown function %q", node.Value)
	}
	if len(node.Children) > len(fn.Params) {
		return nil, b.errorf(node, "function %q expects at most %d arguments, got %d", fn.Name, len(fn.Params), len(node.Children))
	}
	bound := make([]*Expr, len(fn.Params))
	named := map[string]bool{}
	next := 0
	for _, arg := range node.Children {
		index := -1
		valueNode := arg
		if arg.Type == ahoy.NODE_BINARY_OP && arg.Value == "named_arg" {
			if len(arg.Children) != 2 || arg.Children[0].Type != ahoy.NODE_IDENTIFIER {
				return nil, b.unsupported(arg, "named argument form")
			}
			name := arg.Children[0].Value
			for i, param := range fn.Params {
				if param.Name == name {
					index = i
					break
				}
			}
			if index < 0 {
				return nil, b.errorf(arg, "function %q has no parameter %q", fn.Name, name)
			}
			if named[name] {
				return nil, b.errorf(arg, "duplicate named argument %q", name)
			}
			named[name] = true
			valueNode = arg.Children[1]
		} else {
			for next < len(fn.Params) && named[fn.Params[next].Name] {
				next++
			}
			if next >= len(fn.Params) {
				return nil, b.errorf(arg, "too many arguments to %q", fn.Name)
			}
			index = next
			next++
		}
		if bound[index] != nil {
			return nil, b.errorf(arg, "argument for parameter %q of %q given twice", fn.Params[index].Name, fn.Name)
		}
		expr, err := b.lowerExprFor(valueNode, fn.Params[index].Type)
		if err != nil {
			return nil, err
		}
		bound[index] = expr
	}
	args := make([]*Expr, 0, len(fn.Params))
	for i, param := range fn.Params {
		expr := bound[i]
		if expr == nil {
			if param.Default == nil {
				return nil, b.errorf(node, "function %q requires argument %q", fn.Name, param.Name)
			}
			expr = param.Default
		}
		expr = coerceExpected(expr, param.Type)
		if expr.Type == TypeVoid {
			return nil, b.errorf(node, "argument for %q is void", param.Name)
		}
		// Imported/renderer signatures can lose C type detail (grouped
		// parameters, typedefs); legacy passes those arguments through as
		// written. Local functions keep the strict check.
		if !b.importedFuncs[fn.Name] && !compatible(param.Type, expr.Type) {
			return nil, b.errorf(node, "argument %d of %q (%q) expects %s, got %s", i+1, fn.Name, param.Name, param.Type, expr.Type)
		}
		args = append(args, expr)
	}
	b.applyCalleeAliases(b.newExpr(Expr{Kind: ExprCall, Type: fn.Result, Value: fn.Name, Args: args, Position: b.pos(node)}))
	return b.newExpr(Expr{Kind: ExprCall, Type: fn.Result, Value: fn.Name, Args: args, Position: b.pos(node)}), nil
}

func coerceExpected(expr *Expr, expected Type) *Expr {
	// Ahoy's parser represents a one-character literal such as 'A' as a
	// string node. An explicit char destination gives it the intended type.
	if expected == TypeChar && expr != nil && expr.Kind == ExprLiteral && expr.Type == TypeString && len(expr.Value) == 1 {
		copy := *expr
		copy.Type = TypeChar
		return &copy
	}
	return expr
}

func isExprNode(node *ahoy.ASTNode) bool {
	switch node.Type {
	case ahoy.NODE_NUMBER, ahoy.NODE_BOOLEAN, ahoy.NODE_STRING, ahoy.NODE_RAW_STRING,
		ahoy.NODE_CHAR, ahoy.NODE_IDENTIFIER, ahoy.NODE_BINARY_OP, ahoy.NODE_UNARY_OP,
		ahoy.NODE_CALL, ahoy.NODE_TERNARY, ahoy.NODE_ARRAY_LITERAL,
		ahoy.NODE_ARRAY_ACCESS, ahoy.NODE_METHOD_CALL, ahoy.NODE_F_STRING,
		ahoy.NODE_OBJECT_LITERAL, ahoy.NODE_MEMBER_ACCESS,
		ahoy.NODE_DICT_LITERAL, ahoy.NODE_DICT_ACCESS, ahoy.NODE_SPAWN:
		return true
	default:
		return false
	}
}

func (b *builder) pos(node *ahoy.ASTNode) Position {
	if node == nil {
		return Position{File: b.source}
	}
	file := node.File
	if file == "" {
		file = b.source
	}
	line, col := node.Line, node.Column
	if line <= 0 && b.context.Line > 0 {
		file, line, col = b.context.File, b.context.Line, b.context.Col
	}
	return Position{File: file, Line: line, Col: col}
}

func (b *builder) errorf(node *ahoy.ASTNode, format string, args ...any) error {
	return &Error{Pos: b.pos(node), Msg: fmt.Sprintf(format, args...)}
}

func (b *builder) unsupported(node *ahoy.ASTNode, what string) error {
	if node == nil {
		return &Error{Msg: fmt.Sprintf("typed IR does not support %s yet", what)}
	}
	return b.errorf(node, "typed IR does not support %s (node type %d) yet", what, node.Type)
}

func (b *builder) pushScope() {
	var scope map[string]Type
	if n := len(b.scopePool); n > 0 {
		scope = b.scopePool[n-1]
		b.scopePool = b.scopePool[:n-1]
	} else {
		scope = make(map[string]Type)
	}
	b.scopes = append(b.scopes, scope)
}

func (b *builder) popScope() {
	if len(b.scopes) > 1 {
		scope := b.scopes[len(b.scopes)-1]
		b.scopes = b.scopes[:len(b.scopes)-1]
		clear(scope)
		b.scopePool = append(b.scopePool, scope)
	}
}

func (b *builder) declare(name string, typ Type) {
	b.scopes[len(b.scopes)-1][name] = typ
}

func (b *builder) lookup(name string) (Type, bool) {
	for i := len(b.scopes) - 1; i >= 0; i-- {
		if typ, ok := b.scopes[i][name]; ok {
			return typ, true
		}
	}
	if typ, ok := b.statics[name]; ok {
		return typ, true
	}
	if typ, ok := b.globals[name]; ok {
		return typ, true
	}
	return TypeVoid, false
}

func numericLike(t Type) bool {
	return t.IsNumeric() || t == TypeAny || (t.IsCStruct() && t.CStructName() == "opaque")
}

// hasUnregisteredCall reports whether a lowered body calls a function that is
// not yet registered in funcs. Such bodies are not cached: builtins and C
// imports are registered lazily by lowerCall, which cached bodies skip.
func hasUnregisteredCall(body []Stmt, funcs map[string]*Function) bool {
	var expr func(*Expr) bool
	expr = func(e *Expr) bool {
		if e == nil {
			return false
		}
		// Calls to already registered Ahoy functions are safe; builtins and
		// imported C functions are registered lazily by lowerCall and would be
		// missing when a cached body is reused.
		if e.Kind == ExprCall && funcs[e.Value] == nil {
			return true
		}
		for _, arg := range e.Args {
			if expr(arg) {
				return true
			}
		}
		return false
	}
	var stmts func([]Stmt) bool
	stmts = func(list []Stmt) bool {
		for i := range list {
			s := &list[i]
			if expr(s.Expr) || expr(s.Index) || expr(s.Base) || expr(s.End) {
				return true
			}
			for _, r := range s.Results {
				if expr(r) {
					return true
				}
			}
			for i := range s.Cases {
				for _, v := range s.Cases[i].Values {
					if expr(v) {
						return true
					}
				}
				if stmts(s.Cases[i].Body) {
					return true
				}
			}
			if stmts(s.Body) || stmts(s.Else) {
				return true
			}
		}
		return false
	}
	return stmts(body)
}
