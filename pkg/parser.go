package ahoy

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// Core parser: node types, token navigation, diagnostics and the program loop.

type NodeType int

const (
	NODE_PROGRAM NodeType = iota
	NODE_PROGRAM_DECLARATION
	NODE_FUNCTION
	NODE_VARIABLE_DECLARATION
	NODE_GROUPED_LOCAL_DECLARATION
	NODE_ASSIGNMENT
	NODE_IF_STATEMENT
	NODE_SWITCH_STATEMENT
	NODE_SWITCH_CASE
	NODE_SWITCH_CASE_LIST  // Multiple cases like 'A','B','C'
	NODE_SWITCH_CASE_RANGE // Range case like 'a' to 'z'
	NODE_WHILE_LOOP
	NODE_FOR_LOOP
	NODE_FOR_RANGE_LOOP    // loop:start to end
	NODE_FOR_COUNT_LOOP    // loop:start or loop (defaults to 0)
	NODE_FOR_IN_ARRAY_LOOP // loop element in array
	NODE_FOR_IN_DICT_LOOP  // loop key,value in dict
	NODE_RETURN_STATEMENT
	NODE_IMPORT_STATEMENT
	NODE_WHEN_STATEMENT
	NODE_EXPRESSION
	NODE_BINARY_OP
	NODE_UNARY_OP
	NODE_UNIQUE_ACCESS // %name: unique-name scene node lookup (atoy engine)
	NODE_CALL
	NODE_SPAWN // ahoy f(args): run f on a worker, implicit wait group
	NODE_IDENTIFIER
	NODE_NUMBER
	NODE_STRING
	NODE_RAW_STRING // Raw string with backticks - no escape sequences, preserves newlines
	NODE_F_STRING   // f-string with interpolation
	NODE_CHAR
	NODE_BOOLEAN
	NODE_NULL_LITERAL // null literal (nil reference)
	NODE_DICT_LITERAL
	NODE_ARRAY_LITERAL
	NODE_ARRAY_ACCESS
	NODE_DICT_ACCESS
	NODE_STRING_SLICE
	NODE_BLOCK
	NODE_TYPE
	NODE_ENUM_DECLARATION
	NODE_SUM_DECLARATION // `sum Name:` variant type; children are the generated decls
	NODE_CONSTANT_DECLARATION
	NODE_TUPLE_ASSIGNMENT
	NODE_STRUCT_DECLARATION
	NODE_ALIAS_DECLARATION
	NODE_DISTINCT_DECLARATION
	NODE_CONTRACT_DECLARATION // contract Name: method signatures $
	NODE_METHOD_CALL
	NODE_MEMBER_ACCESS
	NODE_STATIC_MEMBER_ACCESS // StructType.#static_field access
	NODE_HALT
	NODE_NEXT
	NODE_GOTO_STATEMENT
	NODE_LABEL_DECLARATION
	NODE_LAMBDA
	NODE_TERNARY
	NODE_ASSERT_STATEMENT
	NODE_DEFER_STATEMENT
	NODE_UNSAFE_BLOCK
	NODE_OBJECT_LITERAL
	NODE_OBJECT_PROPERTY
	NODE_OBJECT_ACCESS
	NODE_TYPE_PROPERTY // .type property access
	NODE_IS_LIST       // comma sugar: x is A, B, C (one subject, many values)
	NODE_GROUPED_CONSTANT_DECLARATION
	NODE_NAMESPACE_DECLARATION // file-level `namespace name` (multi-file modules)
	NODE_ERROR                 // parser recovery node: never checked or generated
)

type ASTNode struct {
	Type  NodeType
	Value string
	// FormatSpec is an f-string interpolation's trailing `:spec` (for example
	// ".2f" or ">8"). It is serialized with the node so cached ASTs keep it.
	FormatSpec string
	Children   []*ASTNode
	DataType   string
	Line       int
	Column     int // Column position in source
	// SourceText is the source spelling of this node when a runtime
	// diagnostic needs to show it (assert conditions, dbg arguments). The
	// parser fills it from its token range; most nodes leave it empty.
	SourceText   string
	File         string   // Source file; set on top-level nodes only (see stampNodeFiles)
	DefaultValue *ASTNode // For default parameter values
	// Generic bookkeeping: one string per node (params and function return),
	// plus a bool so codegen can skip specialisation when unnecessary.
	Method      *MethodInfo // Non-nil for method/associated function declarations
	GenericVar  string      // declared type variable name, e.g. "T"
	HasGenerics bool        // function declares implicit or named generic parameters
	// GenericMeta is the gob-visible encoding of the generic parameter list.
	// ASTNodeExtra is unexported and therefore not serialized by the file
	// cache; without this a cached generic declaration would decode with no
	// type parameters and silently skip monomorphization.
	GenericMeta string
	IsMutable   bool // For enum members marked as mutable
	IsStatic    bool // For struct fields prefixed with # (static/shared)
	IsConst     bool // For struct fields in SCREAMING_SNAKE_CASE (immutable)
	// IsSumConstructor marks the object literal generated inside a sum
	// variant constructor. User-written literals of a sum payload struct are
	// rejected: they could pair a tag with the wrong payload.
	IsSumConstructor bool
	// IsDefault marks a generated contract table field whose method has a
	// default implementation.
	IsDefault bool
	// extra holds rarely-set fields. ASTNode is copied once per node into the
	// parser's chunk allocator; keeping these out of the common path shrinks
	// the struct from 208 to 128 bytes (~21 MB on the Atoy editor) and cuts
	// both newNode copies and GC scanning.
	extra *ASTNodeExtra
}

// ASTNodeExtra holds fields that only a small fraction of nodes use. Access
// through the methods below so most nodes never allocate one.
// WhenArm is one branch of a compile-time `#when` chain.
type WhenArm struct {
	Condition *ASTNode
	Flag      string
	Body      *ASTNode
}

type ASTNodeExtra struct {
	GenericVars        []string            // Generic type parameters on a function or struct (T, U)
	GenericConstraints map[string][]string // Optional allowed-type sets per generic parameter
	RecvType           string              // Method call receiver type recorded at parse time
	EnumType           string              // Enum element type (int, string, color, ...)
	Bindings           []string            // Payload names bound by `on .VARIANT(a, b):`
	ReturnStruct       string              // Generated struct for a multi-return contract method
	DefaultFunc        *ASTNode            // Contract default implementation free function
	Condition          *ASTNode            // Parsed condition of the first `#when` arm
	WhenArms           []*WhenArm
	ElseBody           *ASTNode
	GroupedScalar      bool // Grouped local declaration filled names from one scalar initializer
	Private            bool // file-level `private` marker (namespace visibility)
	Foreign            bool // `extern` function declaration: signature only, C definition elsewhere
}

// IsForeign reports whether this function node is an `extern` declaration
// (signature only; the definition lives in C and codegen emits just a
// prototype).
func (n *ASTNode) IsForeign() bool {
	return n != nil && n.extra != nil && n.extra.Foreign
}

// SetForeign marks a function node as an extern declaration.
func (n *ASTNode) SetForeign(v bool) {
	if n == nil {
		return
	}
	n.ensureExtra().Foreign = v
}

// IsPrivateMember reports whether a declaration was marked `private`.
func (n *ASTNode) IsPrivateMember() bool {
	return n != nil && n.extra != nil && n.extra.Private
}

// SetPrivate marks a declaration `private` (visible only inside its namespace).
func (n *ASTNode) SetPrivate(v bool) {
	if n == nil {
		return
	}
	if !v {
		if n.extra != nil {
			n.extra.Private = false
		}
		return
	}
	n.ensureExtra().Private = true
}

// IsGroupedScalar reports whether a grouped local declaration used one scalar
// initializer for every name.
func (n *ASTNode) IsGroupedScalar() bool {
	return n != nil && n.extra != nil && n.extra.GroupedScalar
}

// SetGroupedScalar marks a grouped local declaration that used one scalar
// initializer for every name.
func (n *ASTNode) SetGroupedScalar(v bool) {
	if n == nil {
		return
	}
	if !v {
		if n.extra != nil {
			n.extra.GroupedScalar = false
		}
		return
	}
	n.ensureExtra().GroupedScalar = true
}

func (n *ASTNode) ensureExtra() *ASTNodeExtra {
	if n.extra == nil {
		n.extra = &ASTNodeExtra{}
	}
	return n.extra
}

// EnsureOwnExtra replaces a shared extra record with a private copy. Parser
// nodes and monomorphized clones must not share generic metadata: clearing a
// clone's parameters would otherwise clear its declaration's parameters.
func (n *ASTNode) EnsureOwnExtra() {
	if n == nil || n.extra == nil {
		return
	}
	e := *n.extra
	if n.extra.GenericVars != nil {
		e.GenericVars = append([]string(nil), n.extra.GenericVars...)
	}
	if n.extra.GenericConstraints != nil {
		e.GenericConstraints = make(map[string][]string, len(n.extra.GenericConstraints))
		for k, v := range n.extra.GenericConstraints {
			e.GenericConstraints[k] = append([]string(nil), v...)
		}
	}
	n.extra = &e
}

// GenericParams returns the declared generic type parameter names. The
// parser keeps a fast copy in extra; a cache-decoded node only has the
// exported GenericMeta encoding, so decode it on demand.
func (n *ASTNode) GenericParams() []string {
	if n == nil {
		return nil
	}
	if n.extra != nil && len(n.extra.GenericVars) > 0 {
		return n.extra.GenericVars
	}
	vars, _ := decodeGenericMeta(n.GenericMeta)
	return vars
}

// GenericConstraints returns the allowed concrete types per generic parameter.
func (n *ASTNode) GenericConstraints() map[string][]string {
	if n == nil {
		return nil
	}
	if n.extra != nil && n.extra.GenericConstraints != nil {
		return n.extra.GenericConstraints
	}
	_, cons := decodeGenericMeta(n.GenericMeta)
	return cons
}

// SetGenericParams records the generic parameters and their constraints.
func (n *ASTNode) SetGenericParams(vars []string, constraints map[string][]string) {
	if n == nil {
		return
	}
	if len(vars) == 0 && len(constraints) == 0 {
		n.GenericMeta = ""
		if n.extra != nil {
			n.extra.GenericVars = nil
			n.extra.GenericConstraints = nil
		}
		return
	}
	e := n.ensureExtra()
	e.GenericVars = vars
	e.GenericConstraints = constraints
	var b strings.Builder
	for i, v := range vars {
		if i > 0 {
			b.WriteByte('\x1f')
		}
		b.WriteString(v)
		if allowed := constraints[v]; len(allowed) > 0 {
			b.WriteByte(':')
			b.WriteString(strings.Join(allowed, "\x1e"))
		}
	}
	n.GenericMeta = b.String()
}

func decodeGenericMeta(meta string) ([]string, map[string][]string) {
	if meta == "" {
		return nil, nil
	}
	var vars []string
	cons := map[string][]string{}
	for _, part := range strings.Split(meta, "\x1f") {
		name, allowed, has := strings.Cut(part, ":")
		if name == "" {
			continue
		}
		vars = append(vars, name)
		if has && allowed != "" {
			cons[name] = strings.Split(allowed, "\x1e")
		}
	}
	if len(cons) == 0 {
		cons = nil
	}
	return vars, cons
}

// RecvType reports the method receiver type recorded at parse time.
func (n *ASTNode) RecvType() string {
	if n == nil || n.extra == nil {
		return ""
	}
	return n.extra.RecvType
}

func (n *ASTNode) SetRecvType(v string) {
	if v == "" {
		if n.extra != nil {
			n.extra.RecvType = ""
		}
		return
	}
	n.ensureExtra().RecvType = v
}

func (n *ASTNode) EnumType() string {
	if n == nil || n.extra == nil {
		return ""
	}
	return n.extra.EnumType
}

func (n *ASTNode) SetEnumType(v string) {
	if v == "" {
		if n.extra != nil {
			n.extra.EnumType = ""
		}
		return
	}
	n.ensureExtra().EnumType = v
}

func (n *ASTNode) Bindings() []string {
	if n == nil || n.extra == nil {
		return nil
	}
	return n.extra.Bindings
}

func (n *ASTNode) SetBindings(v []string) {
	if len(v) == 0 {
		if n.extra != nil {
			n.extra.Bindings = nil
		}
		return
	}
	n.ensureExtra().Bindings = v
}

func (n *ASTNode) ReturnStruct() string {
	if n == nil || n.extra == nil {
		return ""
	}
	return n.extra.ReturnStruct
}

func (n *ASTNode) SetReturnStruct(v string) {
	if v == "" {
		if n.extra != nil {
			n.extra.ReturnStruct = ""
		}
		return
	}
	n.ensureExtra().ReturnStruct = v
}

func (n *ASTNode) DefaultFunc() *ASTNode {
	if n == nil || n.extra == nil {
		return nil
	}
	return n.extra.DefaultFunc
}

func (n *ASTNode) SetDefaultFunc(v *ASTNode) {
	if v == nil {
		if n.extra != nil {
			n.extra.DefaultFunc = nil
		}
		return
	}
	n.ensureExtra().DefaultFunc = v
}

func (n *ASTNode) Condition() *ASTNode {
	if n == nil || n.extra == nil {
		return nil
	}
	return n.extra.Condition
}

func (n *ASTNode) SetCondition(v *ASTNode) {
	if v == nil {
		if n.extra != nil {
			n.extra.Condition = nil
		}
		return
	}
	n.ensureExtra().Condition = v
}

func (n *ASTNode) WhenArms() []*WhenArm {
	if n == nil || n.extra == nil {
		return nil
	}
	return n.extra.WhenArms
}

func (n *ASTNode) SetWhenArms(arms []*WhenArm) {
	if n != nil {
		n.ensureExtra().WhenArms = arms
	}
}

func (n *ASTNode) ElseBody() *ASTNode {
	if n == nil || n.extra == nil {
		return nil
	}
	return n.extra.ElseBody
}

func (n *ASTNode) SetElseBody(body *ASTNode) {
	if n != nil {
		n.ensureExtra().ElseBody = body
	}
}

func (n *ASTNode) cloneExtra() *ASTNodeExtra {
	if n == nil || n.extra == nil {
		return nil
	}
	c := *n.extra
	c.Bindings = append([]string(nil), n.extra.Bindings...)
	return &c
}

// ParseError, its File/Severity fields and stampErrorFiles live in
// diagnostics.go.

type StructField struct {
	Name         string
	Type         string
	DefaultValue *ASTNode
	IsStatic     bool // Field prefixed with # is static (shared across instances)
	IsConst      bool // Field is SCREAMING_SNAKE_CASE (immutable)
	IsDefault    bool // Contract table field with a default implementation
}

type StructDefinition struct {
	Name       string
	Fields     []StructField
	Parent     string // For nested types like smoke_particle extends particle
	Line       int    // Line where struct is declared
	IsContract bool   // generated contract table (fields are method signatures)
	IsSum      bool   // generated sum payload struct (variant payload fields)
	IsC        bool   // imported C struct: fields have C zero semantics, not Ahoy required fields
}

// EnumDefinition stores information about an enum
type EnumDefinition struct {
	Name    string
	Members []*ASTNode
	Line    int // Line where enum is declared
}

// SumVariant is one arm of a sum declaration, retained for type narrowing.
type SumVariant struct {
	Name   string
	Fields []StructField
}

// SumDefinition describes a sum's variants so the checker can reject reads
// of a payload field that is inactive in the matched variant.
type SumDefinition struct {
	Name     string
	Variants []SumVariant
	Line     int
}

// ContractMethod is one method signature in a contract declaration.
type ContractMethod struct {
	Name         string
	Params       []ParameterInfo
	ReturnType   string
	ReturnTypes  []string // one per result; ReturnType is the joined spelling
	ReturnStruct string   // generated struct for a multi-result method
	Line         int
	HasDefault   bool   // a body was supplied in the contract declaration
	DefaultName  string // generated free function holding that body
}

// ContractDefinition is a parsed contract: a named method set. The code
// generator also emits a matching table struct, so a contract can be used
// both as a compile-time conformance constraint and as a runtime value.
type ContractDefinition struct {
	Name        string
	Methods     []ContractMethod
	TypeAliases map[string]string // contract-local type names used in signatures
	Embeds      []string          // contracts whose required methods are included
	Line        int
	// Parser-only links used to expand `extends` after the file is parsed.
	TableNode      *ASTNode
	ContainerNode  *ASTNode
	SignatureNodes map[string]*ASTNode
}

// FunctionSignature stores information about a function
type FunctionSignature struct {
	Name         string
	Parameters   []ParameterInfo
	ReturnTypes  []string
	IsInfer      bool     // True if return type is "infer"
	FunctionNode *ASTNode // Reference to function AST for inference
	Line         int      // Line where function is declared
}

// ParameterInfo stores parameter information
type ParameterInfo struct {
	Name string
	Type string // "any" if no type specified
}

// ArrayInfo stores information about an array's length
type ArrayInfo struct {
	Length  int // -1 if unknown
	IsKnown bool
}

// C Header parsing types
type CFunction struct {
	Name       string
	ReturnType string
	Parameters []CParameter
	Variadic   bool   // signature ends in `...` (C varargs; emitted as docs/TODO, never callable varargs in Ahoy)
	Line       int    // Line number in header file
	File       string // Path to the header file
}

type CParameter struct {
	Name string
	Type string
}

type CEnum struct {
	Name       string
	Values     map[string]int
	ValueLines map[string]int // Line number for each enum value
	Line       int            // Line number in header file
	File       string         // Path to the header file
}

type CDefine struct {
	Name  string
	Value string
	Line  int    // Line number in header file
	File  string // Path to the header file
}

type CStructField struct {
	Name string
	Type string
}

type CStruct struct {
	Name   string
	Fields []CStructField
	Line   int    // Line number in header file
	File   string // Path to the header file
}

type CTypedef struct {
	AliasName string
	BaseType  string
	Line      int
	File      string
}

// CFuncPtrTypedef is a C function-pointer typedef, e.g.
// typedef void (*TraceLogCallback)(int logLevel, const char *text);
// It lets an Ahoy function be passed to a C API that takes a callback.
type CFuncPtrTypedef struct {
	Name       string
	ReturnType string
	Parameters []CParameter
	Line       int
	File       string
}

type CHeaderInfo struct {
	Functions       map[string]*CFunction
	Enums           map[string]*CEnum
	Defines         map[string]*CDefine
	Structs         map[string]*CStruct
	Typedefs        map[string]*CTypedef        // alias name -> typedef info
	FuncPtrTypedefs map[string]*CFuncPtrTypedef // callback typedef name -> signature
}

type Parser struct {
	tokens          []Token
	pos             int
	astChunks       []*astChunk // chunked storage for parser AST nodes
	astChunk        *astChunk
	recycleAST      bool // lint-only parser whose AST is discarded after checking
	inFunctionCall  int  // Depth counter for nested function calls
	inArrayLiteral  bool
	inObjectLiteral bool
	inDictLiteral   bool
	// inCondition makes newlines/indentation whitespace while an if/elif/
	// guard/while/when condition is parsed, so the formatter can wrap a long
	// condition at and/or or across an is-list comma.
	inCondition bool
	// inSignature is true while a function/contract parameter list or return
	// type is parsed. `|` is the signature delimiter there, not bitwise-or;
	// exprParenDepth keeps a parenthesized default `(a | b)` an operator.
	inSignature         bool
	exprParenDepth      int
	LintMode            bool
	Errors              []ParseError
	variableTypes       map[string]string              // Track variable types
	constants           map[string]int                 // Track constant declarations (name -> line number)
	constantsInMain     map[string]bool                // Track constants declared in main function
	constantUsages      map[string][]int               // Track where identifiers are used (name -> list of line numbers)
	declaredVars        map[string]int                 // Track variable declarations (name -> line number) for error reporting
	globalVars          map[string]int                 // Top-level declarations, visible inside function bodies
	programNames        map[string]bool                // names declared by sibling files (program lint)
	functionScopeStack  []map[string]string            // Stack of function scopes for conditional blocks
	genericVars         []map[string]bool              // Stack of declared generic type variables per function
	genericConstraints  []map[string][]string          // Constraints parallel to genericVars
	structs             map[string]*StructDefinition   // Track struct definitions
	soaStructs          map[string]bool                // struct:soa containers (name -> true)
	contracts           map[string]*ContractDefinition // contract name -> method set
	contractsExpanded   bool                           // extends clauses resolved
	sums                map[string]bool                // Sum type payload structs (name -> true)
	sumDefs             map[string]*SumDefinition      // Sum variants for payload narrowing
	enums               map[string]*EnumDefinition     // Track enum definitions
	typeAliases         map[string]string              // Track type aliases
	distinctTypes       map[string]string              // Distinct newtypes: name -> base type
	objectLiterals      map[string]map[string]bool     // Track object literal properties by variable name
	dictKeys            map[string]map[string]bool     // Track known dict keys by variable name (var -> key -> true)
	globalDictKeys      map[string]bool                // Union of all string keys seen in any dict literal
	currentFunctionRet  string                         // Track current function return type
	currentFunctionName string                         // Track current function being defined (for recursion detection)
	functionScope       map[string]string              // Track function-local variables
	seenNonImport       bool                           // Track if we've seen non-import statements
	functions           map[string]*FunctionSignature  // Track function signatures
	arrayLengths        map[string]ArrayInfo           // Track array lengths
	cHeaders            map[string]*CHeaderInfo        // Track imported C headers (namespace -> header info)
	cHeaderGlobal       *CHeaderInfo                   // Global C header imports (no namespace)
	preParsedHeaders    map[string]*CHeaderInfo        // Pre-parsed C headers (path -> header info) for parallel parsing
	blockDepth          int                            // Track nesting depth of multi-line blocks
	// unclosedBlockErrors counts "Expected '$' to close ..." diagnostics
	// recorded so far. When a block hits EOF with this counter higher
	// than at its entry, an inner block already reported the unclosed
	// region (its frame hit EOF first and named its own opener), so the
	// outer frame stays silent instead of piling on with its own, less
	// specific opener. Net effect: one error naming the innermost
	// unclosed block, not a cascade ending at the function line.
	unclosedBlockErrors int
	constructIndent     int                 // Indent of the block's own construct (an if/elif/when)
	loopVarScopes       []map[string]string // Stack of loop variable scopes
	functionDepth       int                 // Track nesting depth of function definitions
	hasProgramDecl      bool                // Track if program declaration exists
	inFunctionBody      bool                // Track if we're inside a function body
	sourceFilePath      string              // Source file path for resolving relative imports
	zeroArgFunctions    map[string]bool     // O(1) lookup for zero-argument functions (snake_case name -> true)
	// inFunctionReference is set while parsing the operand of `&`: the
	// operand is a function value, so a zero-argument function must not be
	// auto-called into a call node there.
	inFunctionReference bool

	// knownVarScopes records declared variable names in BOTH modes. declaredVars
	// and functionScope are only maintained while linting, but code generation
	// also needs to tell a variable reference from a zero-argument call while it
	// builds the AST - see nameIsKnownVariable. Frames are pushed per function
	// (pushKnownVarFrame): a name recorded inside a body disappears when the
	// frame pops, without copying the whole enclosing map for every function.
	knownVarScopes []map[string]bool
	// scopeAliased is true while LintMode branch scopes alias the enclosing
	// maps instead of copying them (see ensureOwnScope). Branches that
	// declare nothing then cost no copies at all.
	scopeAliased bool
	// lastFuncClose tracks the most recent function-level `$` so a later
	// Superfluous `$` can point back at the extra `$` that closed the
	// function early (the atoy/editor/main.ahoy cascade: one surplus `$`
	// closes @main, the rest of the body parses at global scope).
	lastFuncName      string
	lastFuncStartLine int
	lastFuncCloseLine int

	// parseCtx is optional. Embedded tools such as the LSP use it to abandon a
	// superseded or over-budget parse without leaving a goroutine spinning.
	parseCtx   context.Context
	budgetTick uint64
}

// astChunk is one fixed-size block of AST nodes. Nodes are allocated from a
// chunk by newNode; AST consumers keep interior pointers, which Go's GC
// correctly treats as references to the chunk.
type astChunk struct {
	nodes []ASTNode
	used  int
}

const astChunkSize = 1024

// newNode copies n into the current AST chunk and returns a stable pointer.
// The parser creates hundreds of thousands of nodes on a large program; one
// heap object per node was a large share of parse allocations and GC work.
func (p *Parser) newNode(n ASTNode) *ASTNode {
	p.checkParseBudget()
	if p.astChunk == nil || p.astChunk.used == len(p.astChunk.nodes) {
		c := &astChunk{nodes: make([]ASTNode, astChunkSize)}
		if p.recycleAST {
			if pooled := getLintASTChunk(); pooled != nil {
				c = pooled
				c.used = 0
			}
		}
		p.astChunks = append(p.astChunks, c)
		p.astChunk = c
	}
	node := &p.astChunk.nodes[p.astChunk.used]
	p.astChunk.used++
	*node = n
	return node
}

// The public parse entry points (Parse, ParseWithPath, ParseLint, ...)
// live in lint.go.

func (p *Parser) current() Token {
	p.checkParseBudget()
	if p.pos >= len(p.tokens) {
		return Token{Type: TOKEN_EOF}
	}
	return p.tokens[p.pos]
}

func (p *Parser) peek(offset int) Token {
	pos := p.pos + offset
	if pos >= len(p.tokens) {
		return Token{Type: TOKEN_EOF}
	}
	return p.tokens[pos]
}

// looksLikeObjectFields reports whether the current token starts a named
// object literal body. Besides `name:` / `"name":`, an identifier followed by
// a comma or `}` is the shorthand `Point{x, y}`.
func (p *Parser) looksLikeObjectFields() bool {
	if p.current().Type == TOKEN_STRING {
		return p.peek(1).Type == TOKEN_ASSIGN
	}
	if p.current().Type != TOKEN_IDENTIFIER {
		return false
	}
	switch p.peek(1).Type {
	case TOKEN_ASSIGN, TOKEN_COMMA, TOKEN_RBRACE:
		return true
	}
	return false
}

// skipSignatureWhitespace skips newlines and indentation inside a
// multi-line signature so trailing commas can continue the parameter list.
func (p *Parser) skipSignatureWhitespace() {
	for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT || p.current().Type == TOKEN_DEDENT {
		p.advance()
	}
}

// skipConditionWhitespace crosses physical line breaks while a condition is
// being parsed. It is a no-op outside that context, so ordinary expressions
// keep their statement boundaries.
func (p *Parser) skipConditionWhitespace() {
	if !p.inCondition {
		return
	}
	for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT ||
		p.current().Type == TOKEN_DEDENT || p.current().Type == TOKEN_SEMICOLON {
		p.advance()
	}
}

// parseConditionExpression parses an if/elif/guard/while/when condition and
// leaves the cursor on the terminator (then/do/else), even when the condition
// spans several lines.
func (p *Parser) parseConditionExpression() *ASTNode {
	saved := p.inCondition
	p.inCondition = true
	expr := p.parseExpression()
	p.skipConditionWhitespace()
	p.inCondition = saved
	return expr
}

func (p *Parser) skipNewlines() {
	for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_SEMICOLON {
		p.advance()
	}
}

func (p *Parser) recordError(message string) {
	token := p.current()
	p.Errors = append(p.Errors, ParseError{
		Message: message,
		Line:    token.Line,
		Column:  token.Column,
	})
}

// recordErrorFix records an error at the current token with an automatic fix.
func (p *Parser) recordErrorFix(message string, fix *DiagnosticFix) {
	token := p.current()
	p.Errors = append(p.Errors, ParseError{
		Message: message,
		Line:    token.Line,
		Column:  token.Column,
		Fix:     fix,
	})
}

// tokenReplaceFix replaces the current token (n bytes long) with text.
func (p *Parser) tokenReplaceFix(n int, text, title string) *DiagnosticFix {
	t := p.current()
	if t.Line <= 0 || t.Column <= 0 || n <= 0 {
		return nil
	}
	return &DiagnosticFix{Title: title, Edits: []DiagnosticEdit{{
		Line: t.Line, Column: t.Column, EndLine: t.Line, EndColumn: t.Column + n, Text: text,
	}}}
}

// tokenInsertFix inserts text at the current token's position.
func (p *Parser) tokenInsertFix(text, title string) *DiagnosticFix {
	t := p.current()
	if t.Line <= 0 || t.Column <= 0 {
		return nil
	}
	return &DiagnosticFix{Title: title, Edits: []DiagnosticEdit{{
		Line: t.Line, Column: t.Column, EndLine: t.Line, EndColumn: t.Column, Text: text,
	}}}
}

// findAssignColon finds the declaration colon after afterColumn on line.
func (p *Parser) findAssignColon(line, afterColumn int) (Token, bool) {
	for i := range p.tokens {
		t := p.tokens[i]
		if t.Line < line {
			continue
		}
		if t.Line > line {
			break
		}
		if t.Column > afterColumn && t.Type == TOKEN_ASSIGN {
			return t, true
		}
	}
	return Token{}, false
}

// recordWarningAtLine records an advisory (non-fatal) diagnostic at a
// specific line. Warnings are printed but never fail a build, and only when
// StrictLint (-strict) is on.
func (p *Parser) recordWarningAtLine(message string, line int, column int) {
	if !StrictLint {
		return
	}
	p.Errors = append(p.Errors, ParseError{
		Message:  message,
		Line:     line,
		Column:   column,
		Severity: "warning",
	})
}

// consumeSignatureBodyMarker consumes the token that introduces a function
// body. `do` is the canonical spelling; the old trailing `:` still parses and
// emits a deprecation warning so existing programs keep compiling while they
// are being migrated.
func (p *Parser) consumeSignatureBodyMarker(context string) {
	tok := p.current()
	if tok.Type == TOKEN_DO {
		p.advance()
		return
	}
	if tok.Type == TOKEN_ASSIGN {
		p.advance()
		example := "@ f |x:int| int do"
		if context == "lambda parameters" {
			example = "(x:int) do x + 1"
		}
		p.recordWarningAtLine(fmt.Sprintf("':' after %s is deprecated; use 'do' instead (e.g. %s)", context, example), tok.Line, tok.Column)
		return
	}
	// Genuinely unexpected token: report the canonical marker, not the
	// deprecated `:` that `expect` would name.
	current := p.current()
	msg := fmt.Sprintf("Expected 'do', got %s at line %d:%d", tokenTypeName(current.Type), current.Line, current.Column)
	if p.LintMode {
		p.recordError(msg)
		p.advance()
		return
	}
	panic(msg)
}

// isDictVar reports whether name is known to be a dict (variableTypes or
// functionScope or loop scopes). Used to route `x[...]` to dict access.
func (p *Parser) isDictVar(name string) bool {
	for i := len(p.loopVarScopes) - 1; i >= 0; i-- {
		if t, ok := p.loopVarScopes[i][name]; ok {
			if t == "dict" || strings.HasPrefix(t, "dict<") || strings.HasPrefix(t, "dict[") {
				return true
			}
			return false
		}
	}
	if p.functionScope != nil {
		if t, ok := p.functionScope[name]; ok {
			if t == "dict" || strings.HasPrefix(t, "dict<") || strings.HasPrefix(t, "dict[") {
				return true
			}
			// Known non-dict type.
			if t != "" && t != "unknown" && t != "any" && t != "generic" {
				return false
			}
		}
	}
	if t, ok := p.variableTypes[name]; ok {
		if t == "dict" || strings.HasPrefix(t, "dict<") || strings.HasPrefix(t, "dict[") {
			return true
		}
		if t != "" && t != "unknown" && t != "any" && t != "generic" {
			return false
		}
	}
	return false
}

// isArrayVar reports whether name is known to be an array/buffer (not a dict).
func (p *Parser) isArrayVar(name string) bool {
	check := func(t string) (bool, bool) {
		if t == "array" || strings.HasPrefix(t, "array[") || strings.HasPrefix(t, "buffer[") {
			return true, true
		}
		if t == "dict" || strings.HasPrefix(t, "dict<") || strings.HasPrefix(t, "dict[") {
			return false, true
		}
		if t != "" && t != "unknown" && t != "any" && t != "generic" {
			// Known scalar/struct/string — not an array, but caller only
			// cares about array-ness.
			return false, true
		}
		return false, false
	}
	for i := len(p.loopVarScopes) - 1; i >= 0; i-- {
		if t, ok := p.loopVarScopes[i][name]; ok {
			if isArr, known := check(t); known {
				return isArr
			}
			return false
		}
	}
	if p.functionScope != nil {
		if t, ok := p.functionScope[name]; ok {
			if isArr, known := check(t); known {
				return isArr
			}
		}
	}
	if t, ok := p.variableTypes[name]; ok {
		if isArr, known := check(t); known {
			return isArr
		}
	}
	return false
}

// trackDictKeys records string-literal keys from a dict literal assigned to varName.
func (p *Parser) trackDictKeys(varName string, dictNode *ASTNode) {
	if dictNode == nil || dictNode.Type != NODE_DICT_LITERAL {
		return
	}
	if p.dictKeys == nil {
		p.dictKeys = make(map[string]map[string]bool)
	}
	if p.globalDictKeys == nil {
		p.globalDictKeys = make(map[string]bool)
	}
	m, ok := p.dictKeys[varName]
	if !ok {
		m = make(map[string]bool)
		p.dictKeys[varName] = m
	}
	for i := 0; i+1 < len(dictNode.Children); i += 2 {
		k := dictNode.Children[i]
		if k.Type == NODE_STRING {
			m[k.Value] = true
			p.globalDictKeys[k.Value] = true
		}
	}
}

// dictKeyKnown reports whether varName is known to have string key.
func (p *Parser) dictKeyKnown(varName, key string) bool {
	if m, ok := p.dictKeys[varName]; ok {
		return m[key]
	}
	return false
}

// recordDictKey marks key as known for varName (on `:` declare).
func (p *Parser) recordDictKey(varName, key string) {
	if p.dictKeys == nil {
		p.dictKeys = make(map[string]map[string]bool)
	}
	m, ok := p.dictKeys[varName]
	if !ok {
		m = make(map[string]bool)
		p.dictKeys[varName] = m
	}
	m[key] = true
	if p.globalDictKeys == nil {
		p.globalDictKeys = make(map[string]bool)
	}
	p.globalDictKeys[key] = true
}

// checkDictKeyAssign enforces `:` declares vs `=` updates for dict entries.
// `:` on a known key warns (use `=`); `=` on a never-seen key warns (use `:`).
// Non-string keys are skipped (can't be checked). Unknown dicts (params with
// no tracked keys) only warn on `:` when the key is known globally — that
// catches `d["existing"]: v` typos without false positives on fresh dicts.
func (p *Parser) checkDictKeyAssign(varName string, keyNode *ASTNode, isColon bool, line int) {
	if keyNode == nil || keyNode.Type != NODE_STRING {
		return
	}
	key := keyNode.Value
	if isColon {
		if p.dictKeyKnown(varName, key) {
			p.recordWarningAtLine(fmt.Sprintf("dict key \"%s\" already exists on '%s', use '=' to update instead of ':'", key, varName), line, 1)
			return
		}
		if p.globalDictKeys != nil && p.globalDictKeys[key] {
			p.recordWarningAtLine(fmt.Sprintf("dict key \"%s\" already exists, use '=' to update instead of ':'", key), line, 1)
		}
		p.recordDictKey(varName, key)
	} else {
		// `=` update: warn only when the key was never seen anywhere.
		if p.dictKeyKnown(varName, key) {
			return
		}
		if p.globalDictKeys != nil && p.globalDictKeys[key] {
			return
		}
		// If this dict already has tracked keys, an unknown key is likely a typo.
		// If the dict is untracked (e.g. function param), only warn when the
		// key is globally unknown — fresh keys on params are still allowed.
		if m, ok := p.dictKeys[varName]; ok && len(m) > 0 {
			p.recordWarningAtLine(fmt.Sprintf("updating non-existent dict key \"%s\" on '%s', use ':' to declare a new key", key, varName), line, 1)
		} else {
			p.recordWarningAtLine(fmt.Sprintf("updating non-existent dict key \"%s\", use ':' to declare a new key", key), line, 1)
		}
	}
}

// sourceLineIndent returns the indentation width (spaces, tabs count as 2 to
// match the tokenizer) of a 1-based source line, or -1 when the line has no
// tokens (non-lint parses, blank lines). The tokenizer already records the
// real line indentation on every token, so this reads the token stream instead
// of re-reading and splitting the source file for each lint pass.
func (p *Parser) sourceLineIndent(line int) int {
	if !p.LintMode || line <= 0 {
		return -1
	}
	lo, hi := 0, len(p.tokens)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if p.tokens[mid].Line < line {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo >= len(p.tokens) || p.tokens[lo].Line != line {
		return -1
	}
	// Structural tokens (INDENT/DEDENT) carry no Indent; the line's content
	// tokens all carry the same value. Take the maximum so a leading DEDENT
	// cannot report column zero for an indented line.
	indent := -1
	for i := lo; i < len(p.tokens) && p.tokens[i].Line == line; i++ {
		if p.tokens[i].Indent > indent {
			indent = p.tokens[i].Indent
		}
	}
	if indent < 0 {
		return -1
	}
	return indent
}

// trackBlockIndent records a $-block statement's indentation and warns when
// a statement following a dedent sits below every statement seen so far in
// the block. Indentation is cosmetic in ahoy — only `$` closes a block — so
// such a statement still belongs to the block even though it looks escaped.
// minIndent holds the running minimum (-1 until the first statement); it is
// updated in place.
func (p *Parser) trackBlockIndent(construct string, sawDedent bool, stmtLine int, minIndent *int) {
	indent := p.sourceLineIndent(stmtLine)
	if indent < 0 {
		return
	}
	if *minIndent < 0 || indent < *minIndent {
		if sawDedent && *minIndent >= 0 {
			p.recordWarningAtLine(fmt.Sprintf("indentation is cosmetic in Ahoy (only '$' closes a block): this statement is dedented but still belongs to the '%s' block; run `ahoy fmt` or move it after '$'", construct), stmtLine, indent+1)
		}
		*minIndent = indent
	}
}
func (p *Parser) recordErrorAtLine(message string, line int) {
	p.Errors = append(p.Errors, ParseError{
		Message: message,
		Line:    line,
		Column:  1, // Default to column 1 for block-level errors
	})
}

// validateNoGlobalFunctionCalls checks if a statement contains function calls at global scope
func (p *Parser) validateNoGlobalFunctionCalls(node *ASTNode) {
	if node == nil {
		return
	}

	// Check if this node is a function call
	if node.Type == NODE_CALL {
		funcName := node.Value
		// Casts are not calls: `table: array[u8] = [u8(1), u8(2)]` is a
		// perfectly good global initializer. (Children are still
		// recursed into below so a real call nested in a cast flags.)
		_, isAliasCast := p.typeAliases[funcName]
		isCast := isCastName(funcName) || isAliasCast
		// Allow C functions from headers (they're in cHeaders or cHeaderGlobal)
		isCFunction := isCast
		if p.cHeaderGlobal != nil {
			if _, exists := p.cHeaderGlobal.Functions[funcName]; exists {
				isCFunction = true
			}
		}
		for _, header := range p.cHeaders {
			if _, exists := header.Functions[funcName]; exists {
				isCFunction = true
				break
			}
		}

		if !isCFunction {
			p.recordErrorAtLine(fmt.Sprintf("Function call '%s' not allowed at global scope when program is declared. Functions can only be called from within other functions.", funcName), node.Line)
		}
	}

	// Recursively check children
	for _, child := range node.Children {
		p.validateNoGlobalFunctionCalls(child)
	}
}

// validateFunctionCall checks for recursion and nested function calls (higher order functions)
// Returns true if the call is valid, false if an error was recorded
func (p *Parser) validateFunctionCall(funcName string, line int, column int) bool {
	if !p.LintMode {
		return true
	}

	// Check for recursion: function calling itself
	if p.currentFunctionName != "" && funcName == p.currentFunctionName {
		p.Errors = append(p.Errors, ParseError{
			Message: fmt.Sprintf("Recursion not allowed: function '%s' cannot call itself; name the result in a local instead, or restructure as `loop until COND do` / `loop while COND do`.", funcName),
			Line:    line,
			Column:  column,
		})
		return false
	}

	return true
}

// inferType infers the type from an AST node
// AllocPrefix marks the heap allocator the compiler emits for every struct:
// `ahoy_alloc_NodeVis()` returns a zeroed NodeVis* on the heap. A struct
// field that holds a pointer to another struct needs one, and the C side
// knows the size - Ahoy has no way to ask for it.
const AllocPrefix = "ahoy_alloc_"

// AllocStructName returns the struct a call allocates, or "" when the name is
// not an allocator call.
func AllocStructName(callName string) string {
	if !strings.HasPrefix(callName, AllocPrefix) {
		return ""
	}
	return strings.TrimPrefix(callName, AllocPrefix)
}

func (p *Parser) inferType(node *ASTNode) string {
	if node == nil {
		return "unknown"
	}

	switch node.Type {
	case NODE_ERROR:
		return "unknown"
	case NODE_NUMBER:
		// Check if it contains a decimal point
		if strings.Contains(node.Value, ".") {
			return "float"
		}
		return "int"
	case NODE_STRING, NODE_F_STRING:
		return "string"
	case NODE_CHAR:
		return "char"
	case NODE_BOOLEAN:
		return "bool"
	case NODE_ARRAY_LITERAL:
		// Check if the array literal has an inferred element type
		if node.DataType != "" && node.DataType != "array" {
			return node.DataType
		}
		return "array"
	case NODE_DICT_LITERAL:
		return "dict"
	case NODE_OBJECT_LITERAL:
		// Check if it has a type name (struct initialization)
		if node.Value != "" {
			return "struct:" + node.Value
		}
		return "object"
	case NODE_IDENTIFIER:
		// Look up the variable's type - check loop scopes first, then function scope, then global
		for i := len(p.loopVarScopes) - 1; i >= 0; i-- {
			if varType, ok := p.loopVarScopes[i][node.Value]; ok {
				return varType
			}
		}
		if p.functionScope != nil {
			if varType, ok := p.functionScope[node.Value]; ok {
				return varType
			}
		}
		if varType, ok := p.variableTypes[node.Value]; ok {
			return varType
		}
		return "unknown"
	case NODE_IS_LIST:
		// Membership list sugar always produces a bool.
		return "bool"
	case NODE_MEMBER_ACCESS:
		// Handle struct field access: obj.field
		if len(node.Children) < 1 {
			return "unknown"
		}

		// Get the type of the object being accessed
		objectNode := node.Children[0]
		objectType := p.inferType(objectNode)

		// Remove "struct:" prefix if present
		objectType = strings.TrimPrefix(objectType, "struct:")

		// Container counts are pointer-sized in the runtime (size_t), so
		// `arr.length`, `view.length`, `buf.length` and `dict.size` must read
		// as a wide integer. Storing one in an `int` is now a checker error
		// instead of a silent 64->32 truncation.
		if (node.Value == "length" || node.Value == "len" || node.Value == "size") &&
			(isCollectionTypeName(objectType) || strings.HasPrefix(objectType, "soa_col[")) {
			return "size_t"
		}

		// Look up the struct definition
		structDef, exists := p.structs[objectType]
		if !exists {
			return "unknown"
		}

		// Get the field name from the node value
		fieldName := node.Value

		// Look up the field type in the struct definition
		for _, field := range structDef.Fields {
			if field.Name == fieldName {
				return field.Type
			}
		}

		return "unknown"
	case NODE_STATIC_MEMBER_ACCESS:
		// Static field access: StructType.#field. The object is a type
		// name, not an instance, so the field type comes from the struct
		// definition rather than from an instance's inferred type.
		if len(node.Children) < 1 {
			return "unknown"
		}
		typeName := p.staticAccessTypeName(node.Children[0])
		if structDef, exists := p.structs[typeName]; exists {
			for _, field := range structDef.Fields {
				if field.Name == node.Value && field.IsStatic {
					return field.Type
				}
			}
		}
		return "unknown"
	case NODE_STRING_SLICE:
		// A string slice is a string.
		return "string"
	case NODE_ARRAY_ACCESS:
		// An element takes its array's element type: array[Node] -> Node.
		// (Single-level strip handles nesting: array[array[int]] -> array[int].)
		if node.Value == "" {
			if len(node.Children) > 0 {
				inner := p.inferType(node.Children[0])
				if strings.HasPrefix(inner, "soa_col[") && strings.HasSuffix(inner, "]") {
					elem := strings.TrimSuffix(strings.TrimPrefix(inner, "soa_col["), "]")
					switch elem {
					case "f64":
						return "float"
					case "f32":
						return "f32"
					case "i32", "u32":
						return "int"
					}
					return elem
				}
				if strings.HasPrefix(inner, "array[") && strings.HasSuffix(inner, "]") {
					return strings.TrimSuffix(strings.TrimPrefix(inner, "array["), "]")
				}
				if strings.HasPrefix(inner, "view[") && strings.HasSuffix(inner, "]") {
					return strings.TrimSuffix(strings.TrimPrefix(inner, "view["), "]")
				}
			}
			return "unknown"
		}
		arrayType := ""
		for i := len(p.loopVarScopes) - 1; i >= 0; i-- {
			if varType, ok := p.loopVarScopes[i][node.Value]; ok {
				arrayType = varType
				break
			}
		}
		if arrayType == "" && p.functionScope != nil {
			if varType, ok := p.functionScope[node.Value]; ok {
				arrayType = varType
			}
		}
		if arrayType == "" {
			if varType, ok := p.variableTypes[node.Value]; ok {
				arrayType = varType
			}
		}
		if strings.HasPrefix(arrayType, "view[") && strings.HasSuffix(arrayType, "]") {
			return strings.TrimSuffix(strings.TrimPrefix(arrayType, "view["), "]")
		}
		if strings.HasPrefix(arrayType, "array[") && strings.HasSuffix(arrayType, "]") {
			return strings.TrimSuffix(strings.TrimPrefix(arrayType, "array["), "]")
		}
		if strings.HasPrefix(arrayType, "buffer[") && strings.HasSuffix(arrayType, "]") {
			return "float"
		}
		return "unknown"
	case NODE_METHOD_CALL:
		// Contract table constructor.
		if len(node.Children) > 0 && node.Children[0].Type == NODE_IDENTIFIER && node.Value == "from" {
			name := node.Children[0].Value
			if p.contracts[name] != nil || (p.structs[name] != nil && p.structs[name].IsContract) {
				return name
			}
		}
		// struct:soa collection API.
		if len(node.Children) > 0 && node.Children[0].Type == NODE_IDENTIFIER &&
			p.soaStructs[node.Children[0].Value] && node.Value == "new" {
			return node.Children[0].Value
		}
		if len(node.Children) > 0 {
			recv := p.inferType(node.Children[0])
			if p.soaStructs[recv] {
				switch node.Value {
				case "length", "len":
					return "size_t"
				case "push", "clear", "destroy":
					return "void"
				}
			}
			if strings.HasPrefix(recv, "soa_col[") && strings.HasSuffix(recv, "]") {
				elem := strings.TrimSuffix(strings.TrimPrefix(recv, "soa_col["), "]")
				if elem == "f64" {
					elem = "float"
				} else if elem == "i32" || elem == "u32" {
					elem = "int"
				}
				switch node.Value {
				case "length", "len":
					return "size_t"
				case "push", "clear":
					return "void"
				case "view":
					return "view[" + elem + "]"
				}
			}
		}
		// Non-owning views: `xs.view(lo, hi)` keeps xs's element type;
		// `.length()`/`.len()` answer a pointer-sized count.
		if node.Value == "view" && len(node.Children) > 0 {
			recv := p.inferType(node.Children[0])
			if strings.HasPrefix(recv, "view[") && strings.HasSuffix(recv, "]") {
				return recv
			}
			if strings.HasPrefix(recv, "array[") && strings.HasSuffix(recv, "]") {
				return "view[" + strings.TrimSuffix(strings.TrimPrefix(recv, "array["), "]") + "]"
			}
			if recv == "array" {
				return "view[int]"
			}
		}
		if (node.Value == "length" || node.Value == "len") && len(node.Children) > 0 {
			recv := p.inferType(node.Children[0])
			if isCollectionTypeName(recv) || strings.HasPrefix(recv, "soa_col[") {
				return "size_t"
			}
		}
		return "unknown"
	case NODE_SPAWN:
		// A spawn used as a declaration value (`r: ahoy f(...)`) has the
		// callee's single return type. Multi-return/void are rejected by the
		// checker; "unknown" keeps the declaration permissive until then.
		if sig, ok := p.functions[node.Value]; ok && len(sig.ReturnTypes) == 1 {
			return sig.ReturnTypes[0]
		}
		return "unknown"
	case NODE_CALL:
		// Handle function calls - infer return type from function signature
		funcName := node.Value

		// Container lengths are pointer-sized runtime values. Keep len()
		// wide so assigning it to int requires an explicit narrowing cast.
		if (funcName == "len" || funcName == "length") && len(node.Children) > 0 {
			return "size_t"
		}

		// dbg(x) yields x's type; test_seed() is an int.
		if funcName == "dbg" && len(node.Children) > 0 {
			return p.inferType(node.Children[0])
		}
		if funcName == "test_seed" {
			return "int"
		}

		// Buffer builtins carry their lane in the spelling; grow keeps
		// its source's lane. The checker leans on these for lane rules.
		switch funcName {
		case "buffer", "from_bytes":
			return "buffer[f32]"
		case "buffer_int", "from_bytes_int":
			return "buffer[int]"
		case "to_bytes":
			return "array"
		case "from_bytes_ok":
			return "bool"
		}
		if funcName == "grow" && len(node.Children) > 0 {
			if t := p.inferType(node.Children[0]); strings.HasPrefix(t, "buffer[") {
				return t
			}
			return "buffer[f32]"
		}

		// A distinct type name called with one argument is an explicit
		// conversion: the result has the distinct type.
		if _, isDistinct := p.distinctTypes[funcName]; isDistinct {
			return funcName
		}

		// A float cast-call (`f32(0.0)`): the result has the cast
		// type. Without this, nested array literals of f32 elements
		// inferred a leaf-less `array[array[...]]` type. (Integer
		// casts keep the historical "unknown" — checker call-arg
		// compatibility for i64->intptr_t etc. relies on it.)
		if funcName == "f32" || funcName == "float" {
			return funcName
		}

		// A struct allocator: ahoy_alloc_NodeVis() -> NodeVis*
		if structName := AllocStructName(funcName); structName != "" {
			if _, ok := p.structs[structName]; ok {
				return structName + "*"
			}
		}

		// First check C headers (global namespace)
		if p.cHeaderGlobal != nil {
			if cFunc, exists := p.cHeaderGlobal.Functions[funcName]; exists {
				return cFunc.ReturnType
			}
		}

		// Check C headers (namespaced)
		for _, cHeader := range p.cHeaders {
			if cFunc, exists := cHeader.Functions[funcName]; exists {
				return cFunc.ReturnType
			}
		}

		// Check Ahoy function signatures
		if funcSig, exists := p.functions[funcName]; exists {
			if len(funcSig.ReturnTypes) > 0 {
				returnType := funcSig.ReturnTypes[0]

				// If the return type is "infer", try to infer it from the function body
				if returnType == "infer" && funcSig.FunctionNode != nil {
					// Infer the actual return types
					inferredTypes := p.inferReturnTypesFromFunction(funcSig, []string{})
					if len(inferredTypes) > 0 {
						returnType = inferredTypes[0]
					}
				}
				// Named generics with composite returns (`array[T]`, `Box[T]`)
				// specialize the spelling from the call arguments so callers
				// see array[int], not the symbolic template.
				if fn := funcSig.FunctionNode; fn != nil {
					if strings.ContainsAny(returnType, "[]<") {
						if concrete := p.genericCallReturnType(fn, node, returnType); concrete != "" {
							return concrete
						}
					}
				}
				return returnType
			}
		}

		return "unknown"
	case NODE_LAMBDA:
		// Infer fn|params|->ret so `f: (x:int): x + 1` needs no annotation.
		// Params default to int when unannotated; return inferred from body.
		paramCount := 0
		for _, ch := range node.Value {
			if ch >= '0' && ch <= '9' {
				paramCount = paramCount*10 + int(ch-'0')
			}
		}
		if paramCount > len(node.Children) {
			paramCount = len(node.Children)
		}
		var params []string
		for i := 0; i < paramCount && i < len(node.Children); i++ {
			pt := node.Children[i].DataType
			if pt == "" {
				pt = "int"
			}
			params = append(params, pt)
		}
		ret := "int"
		if paramCount < len(node.Children) {
			if rt := p.inferType(node.Children[paramCount]); rt != "" && rt != "unknown" {
				ret = rt
			}
		}
		return FormatFunctionType(params, ret)
	default:
		// For expressions, we could recursively infer but for now return unknown
		return "unknown"
	}
}

// splitGenericTypeSpelling splits Box[int,string] into ("Box", ["int","string"]).
func splitGenericTypeSpelling(t string) (string, []string) {
	t = strings.TrimSpace(t)
	open := strings.IndexByte(t, '[')
	if open <= 0 || !strings.HasSuffix(t, "]") {
		return t, nil
	}
	inner := t[open+1 : len(t)-1]
	var args []string
	start, depth := 0, 0
	for i := 0; i < len(inner); i++ {
		switch inner[i] {
		case '[', '<':
			depth++
		case ']', '>':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				args = append(args, strings.TrimSpace(inner[start:i]))
				start = i + 1
			}
		}
	}
	if v := strings.TrimSpace(inner[start:]); v != "" {
		args = append(args, v)
	}
	return t[:open], args
}

// checkTypeCompatibility checks if a value type is compatible with expected type
// isLiteralNode reports whether n is a literal value (number, string,
// boolean, char) as opposed to a computed expression. F-strings do not
// count: their interpolations are runtime values.
func isLiteralNode(n *ASTNode) bool {
	if n == nil {
		return false
	}
	switch n.Type {
	case NODE_NUMBER, NODE_STRING, NODE_RAW_STRING, NODE_BOOLEAN, NODE_CHAR:
		return true
	}
	return false
}

func (p *Parser) checkTypeCompatibility(expectedType, actualType string, actualNode ...*ASTNode) bool {
	if expectedType == "raw_string" {
		expectedType = "string"
	}
	if actualType == "raw_string" {
		actualType = "string"
	}
	if expectedType == "unknown" || actualType == "unknown" {
		return true // Can't check unknown types
	}

	// Generic/any types are compatible with anything
	if expectedType == "generic" || actualType == "generic" ||
		expectedType == "any" || actualType == "any" {
		return true
	}

	// Distinct newtypes are exact: only the same distinct name flows in,
	// except a literal of the base kind (so `x: NodeId = 5` works but
	// `x: NodeId = someInt` does not). Anything else needs an explicit
	// `Name(value)` conversion.
	if base, isDistinct := p.distinctTypes[expectedType]; isDistinct {
		if actualType == expectedType {
			return true
		}
		if len(actualNode) > 0 && isLiteralNode(actualNode[0]) && p.checkTypeCompatibility(base, actualType) {
			return true
		}
		return false
	}
	// Mirror: a distinct value never flows implicitly into anything else,
	// not even its own base type. That is the whole point of distinct.
	if _, actualIsDistinct := p.distinctTypes[actualType]; actualIsDistinct {
		return actualType == expectedType
	}

	// Type aliases are transparent in both directions: an alias is the
	// same type as its base, so `x: u8 = aliasValue` must be accepted just
	// as `x: Alias = u8Value` is. (Previously only the expected side was
	// resolved, so the second direction failed — the C converter's
	// typedef-heavy output tripped over this constantly.)
	resolvedE := p.resolveTypeAlias(expectedType)
	resolvedA := p.resolveTypeAlias(actualType)
	if resolvedE != expectedType || resolvedA != actualType {
		return p.checkTypeCompatibility(resolvedE, resolvedA, actualNode...)
	}

	// error is a string with intent (null==ok). It flows with string/char* both ways.
	if expectedType == "error" || actualType == "error" {
		normE := func(s string) string {
			if s == "error" {
				return "string"
			}
			return s
		}
		return p.checkTypeCompatibility(normE(expectedType), normE(actualType))
	}
	// A C function that returns char* hands back the same thing a string is:
	// glue headers (atoy/engine/glue.h) return char* paths and names, and
	// assigning one to a string variable is not a type error. Byte
	// pointers (u8*/i8*) are the same C type family — converted code
	// routes char* returns through u8* temps to avoid return-escape
	// strdup promotion, and those must type as string returns.
	isBytePtr := func(t string) bool {
		switch strings.ReplaceAll(t, " ", "") {
		case "char*", "constchar*", "u8*", "unsignedchar*", "i8*", "signedchar*":
			return true
		}
		return false
	}
	if (expectedType == "string" && isBytePtr(actualType)) ||
		(actualType == "string" && isBytePtr(expectedType)) {
		return true
	}

	// Nested collections compare element-wise so struct: spellings
	// at any depth agree (`array[array[struct:Item]]` from literal
	// inference vs `array[array[Item]]` annotated).
	if (strings.HasPrefix(expectedType, "array[") || strings.HasPrefix(expectedType, "dict[") || strings.HasPrefix(expectedType, "dict<")) &&
		(strings.HasPrefix(actualType, "array[") || strings.HasPrefix(actualType, "dict[") || strings.HasPrefix(actualType, "dict<")) {
		return p.collectionTypeMatches(expectedType, actualType)
	}

	// Generic struct annotations (`Box[int]`) accept the generic constructor
	// spelling (`Box`) at the construction site. Two explicit instantiations
	// must still agree on their concrete arguments.
	normStruct := func(t string) string { return strings.TrimPrefix(t, "struct:") }
	eBase, eArgs := splitGenericTypeSpelling(normStruct(expectedType))
	aBase, aArgs := splitGenericTypeSpelling(normStruct(actualType))
	if eBase == aBase && eBase != "" && (len(eArgs) > 0 || len(aArgs) > 0) {
		if len(eArgs) == 0 || len(aArgs) == 0 {
			return true
		}
		return strings.Join(eArgs, ",") == strings.Join(aArgs, ",")
	}

	// Allow int to float conversion for assignments and returns. Call
	// arguments are held to strict numeric types in argumentTypesCompatible.
	if expectedType == "float" && actualType == "int" {
		return true
	}
	// Float spellings are interchangeable on assignment: a float literal
	// initializes an f32 local, and f32 flows into float/double.
	if isFloatAhoyType(expectedType) && (isFloatAhoyType(actualType) || actualType == "int") {
		return true
	}

	// A pointer-sized/64-bit integer never fits in a 32-bit integer without
	// losing bits. This is the C interop trap where `size_t`/`intptr_t` from
	// a header silently became a truncated `int`. Require an explicit cast
	// (int(value)) so narrowing is visible at the call site. Widening in the
	// other direction stays implicit.
	if isNarrowAhoyIntType(expectedType) && isWideAhoyIntType(actualType) {
		return false
	}
	if isWideAhoyIntType(expectedType) && isNarrowAhoyIntType(actualType) {
		return true
	}
	// All pointer-sized integer spellings (size_t, intptr_t, u64, i64, ...)
	// are the same width: assigning one to another is a spelling change, not
	// a truncation.
	if isWideAhoyIntType(expectedType) && isWideAhoyIntType(actualType) {
		return true
	}

	// Allow string for char* (C string pointers)
	if (expectedType == "char *" || expectedType == "char*" || expectedType == "const char *" || expectedType == "const char*") && actualType == "string" {
		return true
	}

	// Check struct type compatibility
	// Both "struct:typename" and "typename" should match
	if strings.HasPrefix(expectedType, "struct:") || strings.HasPrefix(actualType, "struct:") {
		expectedBase := strings.TrimPrefix(expectedType, "struct:")
		actualBase := strings.TrimPrefix(actualType, "struct:")
		return normPtrSpacing(expectedBase) == normPtrSpacing(actualBase)
	}

	// Pointer <-> pointer-sized integer: C casts freely between them,
	// and converted code routinely holds malloc results in intptr_t
	// slots (there is no cast spelling for pointer types in Ahoy).
	isPtrType := func(t string) bool { return strings.HasSuffix(strings.TrimSpace(t), "*") }
	isPtrSizedInt := func(t string) bool {
		switch strings.TrimSpace(t) {
		case "intptr_t", "uintptr_t", "size_t", "ssize_t", "ptrdiff_t", "i64", "u64":
			return true
		}
		return false
	}
	if (isPtrType(expectedType) && isPtrSizedInt(actualType)) ||
		(isPtrSizedInt(expectedType) && isPtrType(actualType)) {
		return true
	}
	// An array value decaying into a pointer-sized slot (C array
	// parameters decayed to intptr_t in converted signatures): the
	// AhoyArray* itself is the pointer. Member accesses already
	// inferred this way; locals spell array[...] explicitly.
	if isPtrSizedInt(expectedType) && strings.HasPrefix(actualType, "array[") {
		return true
	}
	// Mirror: a pointer-sized slot holding a decayed array shell
	// flowing into an array-typed local (converted temp binds for
	// `(*row)[i]` stores on decayed-array params, whose values
	// ride intptr_t but address slot arrays).
	if isPtrSizedInt(actualType) && strings.HasPrefix(expectedType, "array[") {
		return true
	}

	// A raw C function pointer may initialize a function-typed value:
	// dlsym/rlGetProcAddress-style results held in intptr_t or a T* slot
	// (converted C casts them straight to the callback type). Codegen
	// wraps the raw pointer in an AhoyFn behind a signature adapter
	// thunk, so calls through the value keep the declared signature.
	// (The reverse direction — a function value flowing into an
	// intptr_t slot — stays rejected: an AhoyFn's code pointer is a
	// thunk, not the wrapped function's address.)
	if IsFunctionType(expectedType) && !IsFunctionType(actualType) &&
		(isPtrSizedInt(actualType) || isPtrType(actualType)) {
		return true
	}

	// Mirror: a function value may be stored in a pointer-sized slot
	// (C casts function pointers to void*/uintptr_t for dispatch
	// tables). Codegen emits the raw symbol address for named
	// functions; a function *variable* degrades to its code pointer
	// (.fn), which is a thunk/adapter — callable only when the value
	// came from a raw wrap, so round-trips through variables are the
	// caller's known hazard, not a silent guarantee.
	if IsFunctionType(actualType) && !IsFunctionType(expectedType) &&
		(isPtrSizedInt(expectedType) || isPtrType(expectedType)) {
		return true
	}
	return normPtrSpacing(expectedType) == normPtrSpacing(actualType)
}

// normPtrSpacing removes the space before pointer stars so `u8*` and
// `u8 *` — both spellings the formatter/converter produce — compare
// equal. (resolveTypeAlias preserves the input's spacing style, so an
// aliased pointer and its base spelling could otherwise differ only
// by that space.)
func normPtrSpacing(t string) string {
	return strings.ReplaceAll(t, " *", "*")
}

// splitCollectionType splits a collection type annotation into its base kind and
// its argument list. "array[int]" -> ("array", "int"),
// "dict<string,int>" -> ("dict", "string,int"), "array" -> ("array", "").
func splitCollectionType(typeName string) (string, string) {
	open := strings.IndexAny(typeName, "[<")
	if open < 0 {
		return typeName, ""
	}
	last := typeName[len(typeName)-1]
	if last != ']' && last != '>' {
		return typeName, ""
	}
	return typeName[:open], typeName[open+1 : len(typeName)-1]
}

// splitTypeArgs splits a collection argument list on top-level commas, so
// "string,int" -> ["string", "int"] and "string,array[int]" ->
// ["string", "array[int]"].
func splitTypeArgs(args string) []string {
	var parts []string
	depth := 0
	start := 0
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case '[', '<':
			depth++
		case ']', '>':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(args[start:i]))
				start = i + 1
			}
		}
	}
	parts = append(parts, strings.TrimSpace(args[start:]))
	return parts
}

// collectionTypeMatches reports whether a value of type actualType can be
// assigned to a collection annotated as expectedType. The base kinds must
// agree, and element/key/value types are compared when the value carries them.
// A literal with no element information (empty or mixed, e.g. "array") is
// accepted: the annotation is what pins its element type down.
// stripStructTypePrefixes removes `struct:` presentation prefixes
// at the head of a type spelling and immediately inside collection
// brackets (`array[struct:Item]`, `dict[struct:K, V]`,
// `fn|struct:Item|->int`). Literal inference spells struct types
// `struct:Item` at every nesting depth; annotations spell them
// bare. The prefix is presentation, not identity.
func stripStructTypePrefixes(t string) string {
	t = strings.TrimPrefix(t, "struct:")
	t = strings.ReplaceAll(t, "[struct:", "[")
	t = strings.ReplaceAll(t, ",struct:", ",")
	return t
}

func (p *Parser) collectionTypeMatches(expectedType, actualType string) bool {
	if actualType == "unknown" {
		return true
	}
	// A pointer-sized slot holding a decayed array shell may bind
	// to an array-typed local (converted temp binds for
	// decayed-array params ride intptr_t shells).
	switch strings.TrimSpace(actualType) {
	case "intptr_t", "uintptr_t", "size_t", "ssize_t", "ptrdiff_t", "i64", "u64":
		if strings.HasPrefix(expectedType, "array[") {
			return true
		}
	}

	expectedType = stripStructTypePrefixes(expectedType)
	actualType = stripStructTypePrefixes(actualType)

	expectedBase, expectedArgs := splitCollectionType(expectedType)
	actualBase, actualArgs := splitCollectionType(actualType)

	// dict[...] and dict<...> are the same base kind.
	if expectedBase != actualBase {
		return false
	}

	// A bare container name (`array`, `dict`) is an untyped wildcard. So is a
	// literal that carries no element type - the annotation supplies it.
	if expectedArgs == "" || actualArgs == "" {
		return true
	}

	expectedParts := splitTypeArgs(expectedArgs)
	actualParts := splitTypeArgs(actualArgs)
	if len(expectedParts) != len(actualParts) {
		return false
	}
	for i := range expectedParts {
		if !p.checkTypeCompatibility(expectedParts[i], actualParts[i]) {
			return false
		}
	}
	return true
}

// trackStatementArrayMutation records that a bare method-call statement such as
// `xs.push(1)` or `xs.pop()` changes an array's length. The length is then no
// longer known: a pop and a conditional or repeated push cannot be bounded
// statically, and pretending otherwise made every literal index read after a
// push look out of bounds. Bounds checking still covers arrays that are only
// ever written by their literal.
func (p *Parser) trackStatementArrayMutation(stmt *ASTNode) {
	if stmt == nil || stmt.Type != NODE_METHOD_CALL || len(stmt.Children) == 0 {
		return
	}
	object := stmt.Children[0]
	if object == nil || object.Type != NODE_IDENTIFIER {
		return
	}

	switch stmt.Value {
	case "push", "pop", "append", "prepend", "remove", "insert", "clear":
		p.arrayLengths[object.Value] = ArrayInfo{IsKnown: false}
	}
}

// trackArrayMethodLength tracks array length after method calls
func (p *Parser) trackArrayMethodLength(varName string, methodCall *ASTNode) {
	if len(methodCall.Children) == 0 {
		return
	}

	object := methodCall.Children[0]
	methodName := methodCall.Value

	// Get the source array's length
	var sourceLength ArrayInfo
	if object.Type == NODE_IDENTIFIER {
		if info, ok := p.arrayLengths[object.Value]; ok {
			sourceLength = info
		} else {
			sourceLength = ArrayInfo{IsKnown: false}
		}
	} else if object.Type == NODE_ARRAY_LITERAL {
		sourceLength = ArrayInfo{
			Length:  len(object.Children),
			IsKnown: true,
		}
	} else {
		sourceLength = ArrayInfo{IsKnown: false}
	}

	// Track length based on method
	switch methodName {
	case "push":
		if sourceLength.IsKnown {
			p.arrayLengths[varName] = ArrayInfo{
				Length:  sourceLength.Length + 1,
				IsKnown: true,
			}
		}
	case "pop":
		if sourceLength.IsKnown && sourceLength.Length > 0 {
			p.arrayLengths[varName] = ArrayInfo{
				Length:  sourceLength.Length - 1,
				IsKnown: true,
			}
		}
	case "map", "sort", "reverse", "shuffle":
		// These preserve length
		p.arrayLengths[varName] = sourceLength
	case "filter":
		// Filter result length is unknown
		p.arrayLengths[varName] = ArrayInfo{IsKnown: false}
	default:
		// Unknown method - can't track length
		p.arrayLengths[varName] = ArrayInfo{IsKnown: false}
	}
}

// validateArrayAccess checks if array access is within bounds
func (p *Parser) validateArrayAccess(arrayNode *ASTNode, indexNode *ASTNode, line int) {
	if !p.LintMode {
		return
	}

	// Only validate if array is an identifier
	if arrayNode.Type != NODE_IDENTIFIER {
		return
	}

	arrayName := arrayNode.Value
	arrayInfo, exists := p.arrayLengths[arrayName]

	if !exists || !arrayInfo.IsKnown {
		return // Can't validate unknown array length
	}

	// Parse the index - handle both literal numbers and unary minus
	var index int
	var err error

	if indexNode.Type == NODE_NUMBER {
		index, err = strconv.Atoi(indexNode.Value)
		if err != nil {
			return
		}
	} else if indexNode.Type == NODE_UNARY_OP && indexNode.Value == "-" && len(indexNode.Children) > 0 {
		// Handle negative numbers like -4
		if indexNode.Children[0].Type == NODE_NUMBER {
			val, err := strconv.Atoi(indexNode.Children[0].Value)
			if err != nil {
				return
			}
			index = -val
		} else {
			return // Not a literal negative number
		}
	} else {
		return // Can't validate non-literal index
	}

	length := arrayInfo.Length

	// Validate bounds
	if index >= 0 {
		// Positive index
		if index >= length {
			errMsg := fmt.Sprintf("Array index out of bounds: accessing index %d of array '%s' with length %d",
				index, arrayName, length)
			// Add error directly to preserve correct line number
			p.Errors = append(p.Errors, ParseError{
				Message: errMsg,
				Line:    line,
				Column:  0,
			})
		}
	} else {
		// Negative index (Python-style)
		if index < -length {
			errMsg := fmt.Sprintf("Array index out of bounds: accessing index %d of array '%s' with length %d (valid range: -%d to -1)",
				index, arrayName, length, length)
			// Add error directly to preserve correct line number
			p.Errors = append(p.Errors, ParseError{
				Message: errMsg,
				Line:    line,
				Column:  0,
			})
		}
	}
}

// Helper function to get readable token name
func tokenTypeName(t TokenType) string {
	names := map[TokenType]string{
		TOKEN_EOF: "EOF", TOKEN_IDENTIFIER: "identifier", TOKEN_NUMBER: "number",
		TOKEN_STRING: "string", TOKEN_CHAR: "char", TOKEN_F_STRING: "f-string",
		TOKEN_ASSIGN: "':'", TOKEN_IS: "'is'", TOKEN_NOT: "'not'",
		TOKEN_OR: "'or'", TOKEN_AND: "'and'", TOKEN_THEN: "'then'",
		TOKEN_ON: "'on'", TOKEN_ELSE: "'else'",
		TOKEN_ELSEIF: "'elseif'", TOKEN_ANIF: "'anif'", TOKEN_SWITCH: "'switch'",
		TOKEN_LOOP: "'loop'", TOKEN_IN: "'in'", TOKEN_TO: "'to'",
		TOKEN_TILL: "'till'", TOKEN_WHILE: "'while'", TOKEN_UNTIL: "'until'", TOKEN_FUNC: "'func'",
		TOKEN_RETURN: "'return'", TOKEN_IMPORT: "'import'", TOKEN_PROGRAM: "'program'", TOKEN_IF: "'when'", TOKEN_WHEN: "'#when'", TOKEN_IF_REMOVED: "'if'",
		TOKEN_AHOY: "'ahoy'", TOKEN_PRINT: "'print'", TOKEN_LOG: "'log'", TOKEN_PANIC: "'panic'", TOKEN_PLUS: "'+'",
		TOKEN_MINUS: "'-'", TOKEN_MULTIPLY: "'*'", TOKEN_DIVIDE: "'/'",
		TOKEN_MODULO: "'%'",
		TOKEN_BAND:   "'&'", TOKEN_BOR: "'|'", TOKEN_BXOR: "'~'",
		TOKEN_BNOT: "'!'", TOKEN_SHL: "'<<'", TOKEN_SHR: "'>>'",
		TOKEN_LESS: "'<'", TOKEN_GREATER: "'>'", TOKEN_LESS_EQUAL: "'<='",
		TOKEN_GREATER_EQUAL: "'>='",
		TOKEN_PIPE:          "'|'", TOKEN_LPAREN: "'('", TOKEN_RPAREN: "')'",
		TOKEN_LBRACE: "'{'", TOKEN_RBRACE: "'}'",
		TOKEN_LBRACKET: "'['", TOKEN_RBRACKET: "']'", TOKEN_LANGLE: "'<'",
		TOKEN_RANGLE: "'>'", TOKEN_COMMA: "','", TOKEN_DOT: "'.'",
		TOKEN_SEMICOLON: "';'", TOKEN_NEWLINE: "newline", TOKEN_INDENT: "indent",
		TOKEN_DEDENT: "dedent", TOKEN_INT_TYPE: "type 'int'", TOKEN_FLOAT_TYPE: "type 'float'",
		TOKEN_STRING_TYPE: "type 'string'", TOKEN_BOOL_TYPE: "type 'bool'",
		TOKEN_DICT_TYPE: "type 'dict'", TOKEN_ARRAY_TYPE: "type 'array'",
		TOKEN_TRUE: "'true'", TOKEN_FALSE: "'false'", TOKEN_NULL: "'null'",
		TOKEN_ENUM: "'enum'", TOKEN_STRUCT: "'struct'", TOKEN_TYPE: "'type'",
		TOKEN_DO: "'do'", TOKEN_HALT: "'halt'", TOKEN_NEXT: "'next'",
		TOKEN_ASSERT: "'assert'", TOKEN_DEFER: "'defer'",
		TOKEN_DOUBLE_COLON: "'::'", TOKEN_WALRUS: "':='", TOKEN_QUESTION: "'?'", TOKEN_TERNARY: "'??'",
		TOKEN_EQUALS: "'='", TOKEN_INFER: "'infer'", TOKEN_VOID: "'void'",
		TOKEN_STATIC: "'static'", TOKEN_UNSAFE: "'unsafe'",
		TOKEN_AT: "'@'", TOKEN_END: "'$'",
		TOKEN_PLUS_ASSIGN: "'+='", TOKEN_MINUS_ASSIGN: "'-='",
		TOKEN_MULTIPLY_ASSIGN: "'*='", TOKEN_DIVIDE_ASSIGN: "'/='", TOKEN_MODULO_ASSIGN: "'%='",
	}
	if name, ok := names[t]; ok {
		return name
	}
	return fmt.Sprintf("token(%d)", t)
}

func (p *Parser) advance() {
	if p.pos < len(p.tokens) {
		p.pos++
	}
}

// isCompoundAssignOp checks if a token type is a compound assignment operator
func (p *Parser) isCompoundAssignOp(tokenType TokenType) bool {
	return tokenType == TOKEN_PLUS_ASSIGN ||
		tokenType == TOKEN_MINUS_ASSIGN ||
		tokenType == TOKEN_MULTIPLY_ASSIGN ||
		tokenType == TOKEN_DIVIDE_ASSIGN ||
		tokenType == TOKEN_MODULO_ASSIGN
}

// getCompoundAssignOp returns the binary operator for a compound assignment operator
func (p *Parser) getCompoundAssignOp(tokenType TokenType) string {
	switch tokenType {
	case TOKEN_PLUS_ASSIGN:
		return "+"
	case TOKEN_MINUS_ASSIGN:
		return "-"
	case TOKEN_MULTIPLY_ASSIGN:
		return "*"
	case TOKEN_DIVIDE_ASSIGN:
		return "/"
	case TOKEN_MODULO_ASSIGN:
		return "%"
	default:
		return ""
	}
}

// copyASTNode creates a deep copy of an AST node
func (p *Parser) copyASTNode(node *ASTNode) *ASTNode {
	if node == nil {
		return nil
	}

	// Copy children recursively
	children := make([]*ASTNode, len(node.Children))
	for i, child := range node.Children {
		children[i] = p.copyASTNode(child)
	}

	// Copy default value if present
	var defaultValue *ASTNode
	if node.DefaultValue != nil {
		defaultValue = p.copyASTNode(node.DefaultValue)
	}

	n := p.newNode(ASTNode{
		Type:             node.Type,
		Value:            node.Value,
		Children:         children,
		DataType:         node.DataType,
		Line:             node.Line,
		DefaultValue:     defaultValue,
		IsMutable:        node.IsMutable,
		IsStatic:         node.IsStatic,
		IsConst:          node.IsConst,
		IsDefault:        node.IsDefault,
		IsSumConstructor: node.IsSumConstructor,
	})
	n.extra = node.cloneExtra()
	return n
}

// Skip optional newlines and indents
func (p *Parser) skipWhitespace() {
	for p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_INDENT {
		p.advance()
	}
}

func (p *Parser) expect(tokenType TokenType) Token {
	if p.current().Type != tokenType {
		current := p.current()
		errMsg := fmt.Sprintf("Expected %s, got %s at line %d:%d",
			tokenTypeName(tokenType),
			tokenTypeName(current.Type),
			current.Line,
			current.Column)
		if p.LintMode {
			p.recordError(errMsg)
			// In lint mode, return current token and advance to continue parsing
			token := p.current()
			p.advance()
			return token
		} else {
			panic(errMsg)
		}
	}
	token := p.current()
	p.advance()
	return token
}

func (p *Parser) parseProgram() *ASTNode {
	program := p.newNode(ASTNode{Type: NODE_PROGRAM})

	// First pass: collect all C header imports and parse them concurrently
	p.parseCHeadersParallel()

	for p.current().Type != TOKEN_EOF {
		if p.current().Type == TOKEN_NEWLINE || p.current().Type == TOKEN_SEMICOLON || p.current().Type == TOKEN_DEDENT {
			p.advance()
			continue
		}

		// Save position to detect if we're stuck
		oldPos := p.pos

		stmt := p.parseStatement()
		if stmt != nil {
			program.Children = append(program.Children, stmt)

			// Track if we've seen non-import statements
			if stmt.Type != NODE_IMPORT_STATEMENT && stmt.Type != NODE_PROGRAM_DECLARATION {
				p.seenNonImport = true
			}
		}

		// After a statement, accept either newline or semicolon
		if p.current().Type == TOKEN_SEMICOLON {
			p.advance()
			// Continue to parse next statement on same line
		}

		// Safety check: if position hasn't advanced, force advance to prevent infinite loop
		if p.pos == oldPos && p.current().Type != TOKEN_EOF {
			// We're stuck - skip this token to avoid infinite loop
			p.advance()
		}
	}

	p.orderTypeDeclarations(program)

	// `contract X: extends A, B` needs every contract declaration in the
	// file. Expand the method sets before type/format consumers see them.
	p.expandContractComposition()

	// struct:soa can name a struct declared later in the file. Now that
	// every declaration is known, promote the remaining boxed columns.
	p.finalizeSoaColumns(program)

	// C needs a complete typedef before it sees a by-value field of that
	// type. Order top-level type declarations by dependency (stable for
	// independent types), which also keeps pointer-only typedefs in source
	// order.
	p.orderTypeDeclarations(program)

	return program
}

// finalizeSoaColumns upgrades struct:soa fields that were left as boxed
// array[T] because T was not declared yet. A field becomes a flat column
// when T is an Ahoy struct; unknown/C types stay boxed, which keeps the
// old behavior for raylib and other imported structs.
func (p *Parser) finalizeSoaColumns(node *ASTNode) {
	if node == nil {
		return
	}
	if node.Type == NODE_STRUCT_DECLARATION && node.DataType == "soa" {
		for _, field := range node.Children {
			if field.Type != NODE_IDENTIFIER || field.IsStatic {
				continue
			}
			if !strings.HasPrefix(field.DataType, "array[") || !strings.HasSuffix(field.DataType, "]") {
				continue
			}
			elem := strings.TrimSuffix(strings.TrimPrefix(field.DataType, "array["), "]")
			if p.structs[elem] == nil {
				continue
			}
			field.DataType = "soa_col[" + elem + "]"
			if def := p.structs[node.Value]; def != nil {
				for i := range def.Fields {
					if def.Fields[i].Name == field.Value {
						def.Fields[i].Type = field.DataType
					}
				}
			}
		}
	}
	for _, child := range node.Children {
		p.finalizeSoaColumns(child)
	}
}

// orderTypeDeclarations topologically sorts top-level type declarations by
// by-value dependencies. C requires a complete typedef before a struct field
// of that type. Independent declarations keep their source order (pointer
// fields still need the typedef first); enums have no dependencies.
func (p *Parser) orderTypeDeclarations(program *ASTNode) {
	if program == nil || program.Type != NODE_PROGRAM {
		return
	}
	isTypeDecl := func(n *ASTNode) bool {
		if n == nil {
			return false
		}
		switch n.Type {
		case NODE_STRUCT_DECLARATION, NODE_ENUM_DECLARATION, NODE_SUM_DECLARATION, NODE_CONTRACT_DECLARATION:
			return true
		}
		return false
	}
	nodes := make(map[string]*ASTNode)
	for _, child := range program.Children {
		if isTypeDecl(child) {
			if _, exists := nodes[child.Value]; !exists {
				nodes[child.Value] = child
			}
		}
	}
	if len(nodes) < 2 {
		return
	}

	deps := make(map[string][]string, len(nodes))
	for name, node := range nodes {
		var fields []*ASTNode
		switch node.Type {
		case NODE_STRUCT_DECLARATION:
			fields = node.Children
		case NODE_SUM_DECLARATION, NODE_CONTRACT_DECLARATION:
			for _, child := range node.Children {
				if child.Type == NODE_STRUCT_DECLARATION {
					fields = child.Children
					break
				}
			}
		}
		for _, f := range fields {
			if f == nil || f.Type != NODE_IDENTIFIER {
				continue
			}
			t := strings.TrimSpace(f.DataType)
			t = strings.TrimPrefix(t, "own ")
			t = strings.TrimPrefix(t, "struct:")
			if strings.HasSuffix(t, "*") ||
				strings.HasPrefix(t, "array") || strings.HasPrefix(t, "view[") ||
				strings.HasPrefix(t, "dict") || strings.HasPrefix(t, "buffer[") ||
				ahoyIsFunctionType(t) {
				continue
			}
			if _, ok := nodes[t]; ok && t != name {
				deps[name] = append(deps[name], t)
			}
		}
	}

	var ordered []*ASTNode
	state := map[string]int{} // 1 visiting, 2 done
	var visit func(string)
	visit = func(name string) {
		if state[name] == 2 {
			return
		}
		if state[name] == 1 {
			return // by-value cycles are impossible; leave the source order
		}
		state[name] = 1
		for _, dep := range deps[name] {
			visit(dep)
		}
		state[name] = 2
		if n := nodes[name]; n != nil {
			ordered = append(ordered, n)
		}
	}
	// Stable root order: source order for independent types, dependencies
	// first. Pointer-only references still need the typedef, so alphabetical
	// sorting can put `Node` before `NodeVis*` and break the C header.
	names := make([]string, 0, len(nodes))
	seen := map[string]bool{}
	for _, child := range program.Children {
		if isTypeDecl(child) && !seen[child.Value] {
			seen[child.Value] = true
			names = append(names, child.Value)
		}
	}
	for _, name := range names {
		visit(name)
	}

	// Keep program/import statements first, then the ordered types, then the
	// remaining top-level statements in their original relative order.
	children := make([]*ASTNode, 0, len(program.Children))
	seenType := map[string]bool{}
	for _, child := range program.Children {
		if child != nil && (child.Type == NODE_PROGRAM_DECLARATION || child.Type == NODE_IMPORT_STATEMENT) {
			children = append(children, child)
		}
	}
	for _, n := range ordered {
		children = append(children, n)
		seenType[n.Value] = true
	}
	for _, child := range program.Children {
		if child == nil {
			continue
		}
		if child.Type == NODE_PROGRAM_DECLARATION || child.Type == NODE_IMPORT_STATEMENT {
			continue
		}
		if isTypeDecl(child) && seenType[child.Value] {
			continue
		}
		children = append(children, child)
	}
	program.Children = children
}

// ahoyIsFunctionType is the parser-side fn(...) test (the exported helper
// lives in pkg/function_types.go but keeps the parser free of codegen deps).
func ahoyIsFunctionType(t string) bool {
	return t == "fn" || strings.HasPrefix(t, "fn|")
}

// typeSpellMentionsWord reports whether a type spelling contains name as a
// whole identifier. Kept local to the parser package so generic return
// substitution does not depend on codegen helpers.
func typeSpellMentionsWord(t, name string) bool {
	for i := 0; i < len(t); {
		c := t[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' {
			j := i + 1
			for j < len(t) {
				d := t[j]
				if (d >= 'a' && d <= 'z') || (d >= 'A' && d <= 'Z') || (d >= '0' && d <= '9') || d == '_' {
					j++
					continue
				}
				break
			}
			if t[i:j] == name {
				return true
			}
			i = j
			continue
		}
		i++
	}
	return false
}

func bindGenericTypeSpelling(template, actual string, vars map[string]bool, subst map[string]string) {
	template = strings.TrimSpace(strings.TrimPrefix(template, "own "))
	actual = strings.TrimSpace(strings.TrimPrefix(actual, "own "))
	if template == "" || actual == "" {
		return
	}
	if vars[template] {
		if _, ok := subst[template]; !ok {
			subst[template] = actual
		}
		return
	}
	if !typeSpellMentionsWord(template, func() string {
		for v := range vars {
			if typeSpellMentionsWord(template, v) {
				return v
			}
		}
		return "\x00"
	}()) {
		return
	}
	open := strings.IndexAny(template, "[<")
	if open <= 0 {
		return
	}
	closeCh := byte(']')
	if template[open] == '<' {
		closeCh = '>'
	}
	if template[len(template)-1] != closeCh {
		return
	}
	actualBase := strings.TrimPrefix(actual, "struct:")
	aopen := strings.IndexAny(actualBase, "[<")
	if aopen <= 0 || actualBase[len(actualBase)-1] != closeCh {
		return
	}
	if !strings.HasPrefix(actualBase, template[:open]) {
		return
	}
	_, targs := splitGenericTypeSpelling("x[" + template[open+1:len(template)-1] + "]")
	_, aargs := splitGenericTypeSpelling("x[" + actualBase[aopen+1:len(actualBase)-1] + "]")
	if len(targs) != len(aargs) {
		return
	}
	for i := range targs {
		bindGenericTypeSpelling(targs[i], aargs[i], vars, subst)
	}
}

func replaceTypeSpellingWords(t string, subst map[string]string) string {
	if len(subst) == 0 {
		return t
	}
	var b strings.Builder
	for i := 0; i < len(t); {
		c := t[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' {
			j := i + 1
			for j < len(t) {
				d := t[j]
				if (d >= 'a' && d <= 'z') || (d >= 'A' && d <= 'Z') || (d >= '0' && d <= '9') || d == '_' {
					j++
					continue
				}
				break
			}
			if r, ok := subst[t[i:j]]; ok {
				b.WriteString(r)
			} else {
				b.WriteString(t[i:j])
			}
			i = j
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

// genericCallReturnType substitutes named generic variables in a composite
// return spelling from the actual argument types at this call site.
func (p *Parser) genericCallReturnType(fn *ASTNode, call *ASTNode, returnType string) string {
	if fn == nil || call == nil || len(fn.Children) == 0 {
		return ""
	}
	vars := fn.GenericParams()
	if len(vars) == 0 {
		return ""
	}
	varsSet := map[string]bool{}
	for _, v := range vars {
		varsSet[v] = true
	}
	subst := map[string]string{}
	params := fn.Children[0].Children
	for i, param := range params {
		if i >= len(call.Children) {
			break
		}
		template := param.DataType
		if param.GenericVar != "" {
			template = param.GenericVar
		} else if template == "generic" || template == "own generic" {
			continue
		}
		actual := p.inferType(call.Children[i])
		bindGenericTypeSpelling(template, actual, varsSet, subst)
	}
	// A direct generic return was normalized to "generic"; recover its var
	// from the function node or the return type's declared spelling.
	if len(subst) == 0 {
		return ""
	}
	out := replaceTypeSpellingWords(returnType, subst)
	if out == returnType {
		return ""
	}
	return out
}
