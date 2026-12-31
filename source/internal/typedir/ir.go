// Package typedir implements the experimental typed-IR backend.
//
// The legacy AST-to-C generator remains the default. This package is a
// separate path selected with -typed-ir. It lowers a deliberately explicit
// subset of Ahoy into a typed, normalized IR and then emits portable C11.
package typedir

import (
	"fmt"
	"strings"
)

// Type is the canonical type carried by every IR value.
//
// The initial backend supports scalar types. Collection and pointer types are
// represented here so later lowering passes can extend the backend without
// changing its shape, but the C11 emitter rejects them until implemented.
type Type string

// TypeReflect marks the `reflect` namespace used for enum metadata calls.
const TypeReflect Type = "reflectns"

const (
	TypeVoid   Type = "void"
	TypeInt    Type = "int"
	TypeFloat  Type = "float"
	TypeDouble Type = "double"
	TypeBool   Type = "bool"
	TypeString Type = "string"
	TypeChar   Type = "char"
	TypeI8     Type = "i8"
	TypeI16    Type = "i16"
	TypeI32    Type = "i32"
	TypeI64    Type = "i64"
	TypeU8     Type = "u8"
	TypeU16    Type = "u16"
	TypeU32    Type = "u32"
	TypeU64    Type = "u64"
	TypeF32    Type = "f32"
	TypeF64    Type = "f64"
	TypeAny    Type = "any"
)

func (t Type) String() string { return string(t) }

func (t Type) IsScalar() bool {
	switch t {
	case TypeInt, TypeFloat, TypeDouble, TypeBool, TypeString, TypeChar,
		TypeI8, TypeI16, TypeI32, TypeI64, TypeU8, TypeU16, TypeU32, TypeU64,
		TypeF32, TypeF64:
		return true
	default:
		return false
	}
}

// ArrayType builds the canonical IR type for an Ahoy array. Arrays are
// reference values in the IR: passing one to a function shares its storage,
// matching the legacy generator's observable behaviour for element writes.
func ArrayType(element Type) Type { return Type("array[" + string(element) + "]") }

func (t Type) IsArray() bool {
	s := string(t)
	return strings.HasPrefix(s, "array[") && strings.HasSuffix(s, "]")
}

func (t Type) IsBuffer() bool {
	s := string(t)
	return strings.HasPrefix(s, "buffer[") && strings.HasSuffix(s, "]")
}

func (t Type) IsView() bool {
	s := string(t)
	return strings.HasPrefix(s, "view[") && strings.HasSuffix(s, "]")
}

func (t Type) IsContainer() bool { return t.IsArray() || t.IsBuffer() || t.IsView() }

func WithElement(t Type, element Type) Type {
	switch {
	case t.IsArray():
		return ArrayType(element)
	case t.IsBuffer():
		return Type("buffer[" + string(element) + "]")
	case t.IsView():
		return Type("view[" + string(element) + "]")
	}
	return t
}

func (t Type) Element() Type {
	s := string(t)
	for _, prefix := range []string{"array[", "buffer[", "view["} {
		if strings.HasPrefix(s, prefix) && strings.HasSuffix(s, "]") {
			return Type(s[len(prefix) : len(s)-1])
		}
	}
	return TypeVoid
}

func (t Type) IsValueType() bool {
	return t.IsScalar() || t.IsContainer() || t.IsStruct() || t.IsDict() || t.IsFunc() ||
		t.IsContract() || t.IsCStruct() || t.IsPtr() || t == TypeReflect
}

// PtrType is a pointer to another IR value type (Ahoy `T *`).
func PtrType(element Type) Type { return Type("ptr[" + string(element) + "]") }

func (t Type) IsPtr() bool {
	s := string(t)
	return strings.HasPrefix(s, "ptr[") && strings.HasSuffix(s, "]")
}

func (t Type) PtrElem() Type {
	if !t.IsPtr() {
		return TypeVoid
	}
	return Type(strings.TrimSuffix(strings.TrimPrefix(string(t), "ptr["), "]"))
}

// CStructType is a struct declared in an imported C header. The C spelling is
// encoded so the emitter can use `struct Tag` or a typedef alias correctly.
func CStructType(name, ctype string) Type { return Type("cstruct:" + name + "|" + ctype) }

func (t Type) IsCStruct() bool { return strings.HasPrefix(string(t), "cstruct:") }

func (t Type) cstructParts() (string, string) {
	if !t.IsCStruct() {
		return "", ""
	}
	inner := strings.TrimPrefix(string(t), "cstruct:")
	parts := strings.SplitN(inner, "|", 2)
	if len(parts) == 1 {
		return parts[0], parts[0]
	}
	return parts[0], parts[1]
}

func (t Type) CStructName() string {
	name, _ := t.cstructParts()
	return name
}

func (t Type) CStructCType() string {
	_, ctype := t.cstructParts()
	return ctype
}

type CStructDef struct {
	Name   string
	CType  string // spelling to use in generated C (struct Tag or typedef alias)
	Fields []StructField
}

// ContractType is a runtime-polymorphic interface value. Its C11 shape is a
// tag plus a union of the concrete structs seen at Contract.from(...) sites.
func ContractType(name string) Type { return Type("contract[" + name + "]") }

func (t Type) IsContract() bool {
	s := string(t)
	return strings.HasPrefix(s, "contract[") && strings.HasSuffix(s, "]")
}

func (t Type) ContractName() string {
	if !t.IsContract() {
		return ""
	}
	return strings.TrimSuffix(strings.TrimPrefix(string(t), "contract["), "]")
}

type ContractCase struct {
	Tag      int
	Function string
}

type ContractDef struct {
	Name            string
	Methods         map[string]Type // method name -> function type
	Implementations []string
	Position        Position
}

// FuncType is an Ahoy function value type such as fn|int|->int.
func FuncType(params []Type, result Type) Type {
	names := make([]string, 0, len(params))
	for _, p := range params {
		names = append(names, string(p))
	}
	return Type("fn|" + strings.Join(names, ",") + "|->" + string(result))
}

func (t Type) IsFunc() bool {
	s := string(t)
	return strings.HasPrefix(s, "fn|") && strings.Contains(s, "|->")
}

func (t Type) FuncParts() ([]Type, Type) {
	if !t.IsFunc() {
		return nil, TypeVoid
	}
	s := string(t)
	parts := strings.SplitN(strings.TrimPrefix(s, "fn|"), "|->", 2)
	params := []Type{}
	if parts[0] != "" {
		for _, name := range strings.Split(parts[0], ",") {
			params = append(params, Type(name))
		}
	}
	return params, Type(parts[1])
}

type Lambda struct {
	Name   string
	Params []Parameter
	Body   *Expr
	Result Type
}

// TupleType is a multi-value function result. It is only valid as a result,
// never as a local or parameter type.
func TupleType(parts []Type) Type {
	names := make([]string, 0, len(parts))
	for _, p := range parts {
		names = append(names, string(p))
	}
	return Type("tuple[" + strings.Join(names, ",") + "]")
}

func (t Type) IsTuple() bool {
	s := string(t)
	return strings.HasPrefix(s, "tuple[") && strings.HasSuffix(s, "]")
}

func (t Type) TupleParts() []Type {
	if !t.IsTuple() {
		return nil
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(string(t), "tuple["), "]")
	names := strings.Split(inner, ",")
	out := make([]Type, 0, len(names))
	for _, name := range names {
		out = append(out, Type(name))
	}
	return out
}

// DictType is a named key/value map. The C11 backend emits an insertion-ordered
// entry array with linear lookup so output ordering matches the legacy backend.
func DictType(key, value Type) Type {
	return Type("dict[" + string(key) + "," + string(value) + "]")
}

func (t Type) IsDict() bool {
	s := string(t)
	return strings.HasPrefix(s, "dict[") && strings.HasSuffix(s, "]")
}

func (t Type) DictParts() (Type, Type) {
	if !t.IsDict() {
		return TypeVoid, TypeVoid
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(string(t), "dict["), "]")
	parts := strings.SplitN(inner, ",", 2)
	if len(parts) != 2 {
		return TypeVoid, TypeVoid
	}
	return Type(parts[0]), Type(parts[1])
}

// StructType is a named aggregate. The IR keeps field order and types so the
// C11 backend can emit a plain struct without runtime type metadata.
func StructType(name string) Type { return Type("struct:" + name) }

func (t Type) IsStruct() bool { return strings.HasPrefix(string(t), "struct:") }

func (t Type) StructName() string {
	if !t.IsStruct() {
		return ""
	}
	return strings.TrimPrefix(string(t), "struct:")
}

type StructField struct {
	Name     string
	Type     Type
	Default  *Expr
	Position Position
}

type StructDef struct {
	Name     string
	Fields   []StructField
	Position Position
	IsSoa    bool
}

func (p *Program) structIsSoa(typ Type) bool {
	if !typ.IsStruct() {
		return false
	}
	for _, def := range p.Structs {
		if def.Name == typ.StructName() {
			return def.IsSoa
		}
	}
	return false
}

type EnumDef struct {
	Name     string
	Members  []string
	Position Position
}

type SumVariant struct {
	Name   string
	Fields []StructField
}

type SumDef struct {
	Name     string
	Variants []SumVariant
	Position Position
}

func (t Type) IsNumeric() bool {
	switch t {
	case TypeInt, TypeFloat, TypeDouble,
		TypeI8, TypeI16, TypeI32, TypeI64,
		TypeU8, TypeU16, TypeU32, TypeU64,
		TypeF32, TypeF64:
		return true
	default:
		return false
	}
}

func (t Type) IsInteger() bool {
	switch t {
	case TypeInt, TypeChar,
		TypeI8, TypeI16, TypeI32, TypeI64,
		TypeU8, TypeU16, TypeU32, TypeU64:
		return true
	default:
		return false
	}
}

func (t Type) IsFloat() bool {
	return t == TypeFloat || t == TypeDouble || t == TypeF32 || t == TypeF64
}

// Position identifies the Ahoy source that produced an IR node.
type Position struct {
	File string
	Line int
	Col  int
}

func (p Position) String() string {
	file := p.File
	if file == "" {
		file = "<input>"
	}
	if p.Line > 0 {
		return fmt.Sprintf("%s:%d:%d", file, p.Line, p.Col)
	}
	return file
}

// Error is a typed-IR lowering or verification error.
type Error struct {
	Pos Position
	Msg string
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%s: %s", e.Pos, e.Msg)
}

// Program is a lowered Ahoy program.
type Program struct {
	SourceFile  string
	Imports     []string
	Functions   []*Function
	Structs     []*StructDef
	Enums       []*EnumDef
	Sums        []*SumDef
	Contracts   []*ContractDef
	CStructs    []*CStructDef
	Lambdas     []*Lambda
	Globals     []*GlobalVar
	Statics     []*StaticVar
	SwitchExprs []*SwitchExprFunc
	Main        *Function
	// CachedBodies counts function bodies restored from the lowering cache.
	// A nonzero value means this build was an incremental edit, for which a
	// whole-program IR snapshot would be keyed to a source state that never
	// repeats and is not worth writing.
	CachedBodies int
	// Optimized is set once the whole program has been through the optimizer.
	Optimized bool
}

type GlobalVar struct {
	Name     string
	Type     Type
	IsConst  bool
	Init     *Expr
	Position Position
}

type StaticVar struct {
	Name     string // Ahoy-level name
	Function string // owning function; statics are private to it
	Type     Type
	Init     *Expr
	Position Position
}

// Function is a typed IR function. Name is the Ahoy name; backends may mangle
// it independently. Body is a sequence of structured statements.
type Function struct {
	Name     string
	Params   []Parameter
	Result   Type
	Body     []Stmt
	Defers   []Stmt // statements run on every exit path
	External bool   // declared in an imported C header; no IR body
	Position Position

	// Program-level artifacts created while lowering this function's body.
	// The body cache must carry them, otherwise a reused body emits calls to
	// helpers (lambdas, statics, switch expressions) that are never defined.
	Lambdas     []*Lambda
	Statics     []*StaticVar
	SwitchExprs []*SwitchExprFunc
	// Optimized is set by Optimize so cached bodies are not optimized twice.
	Optimized bool
}

type Parameter struct {
	Name     string
	Type     Type
	Default  *Expr
	Position Position
}

// ExprKind identifies a normalized expression operation.
type ExprKind uint8

const (
	ExprLiteral ExprKind = iota
	ExprVar
	ExprUnary
	ExprBinary
	ExprCall
	ExprTernary
	ExprArrayLit
	ExprIndex
	ExprLen
	ExprStringify
	ExprObjectLit
	ExprMember
	ExprDictLit
	ExprDictIndex
	ExprDictLen
	ExprMap
	ExprAny
	ExprLambda
	ExprBufferNew
	ExprViewNew
	ExprSoaPush
	ExprSoaLen
	ExprSpawn
	ExprContractFrom
	ExprContractCall
	ExprPredicate
	ExprFuncRef
	ExprCast
	ExprIndirectCall
	ExprSwitchValue
	ExprArrayHas
	ExprGrow
	ExprAddrOf
)

// StmtJoin is an implicit wait inserted before a statement that touches a
// variable owned by an outstanding spawned task.
const StmtJoin StmtKind = StmtKind(255)

// StmtPhi is a CFG phi node: it selects a value from the predecessor block
// that reached this point. Phi nodes are inserted by the SSA pass and lowered
// to ordinary declarations/assignments before any backend emits code.
const StmtPhi StmtKind = StmtKind(254)

// PhiIncoming associates a value with a predecessor basic-block id.
type PhiIncoming struct {
	Block int
	Value *Expr
}

// Expr is a typed expression. Every expression has exactly one result type.
// Literal values and operator/callee names are stored in Value.
type Expr struct {
	Kind       ExprKind
	Type       Type
	Value      string
	Param      string   // lambda parameter name (ExprPredicate)
	Root       string   // canonical task root (ExprSpawn)
	FieldNames []string // C struct literal field names
	// Text is the Ahoy source spelling when a runtime diagnostic shows it
	// (assert conditions, dbg arguments). Set by lowering; usually empty.
	Text string
	// NoFold keeps the optimizer from constant-folding this node. Assert
	// comparisons use it so a failing check can still print both operands.
	NoFold   bool
	Args     []*Expr
	Position Position
	// ContractCases maps runtime tags to concrete method functions for
	// ExprContractCall.
	ContractCases []ContractCase
}

// StmtKind identifies a normalized structured statement.
type StmtKind uint8

const (
	StmtDecl StmtKind = iota
	StmtAssign
	StmtExpr
	StmtReturn
	StmtIf
	StmtBlock
	StmtWhile
	StmtForRange
	StmtBreak
	StmtContinue
	StmtTupleAssign
	StmtDefer
	StmtSwitch
	StmtForIn
	StmtForInDict
)

type SwitchCase struct {
	Values  []*Expr
	Default bool
	Body    []Stmt
}

type SwitchExprCase struct {
	Values  []*Expr
	Default bool
	Body    *Expr
}

type SwitchExprFunc struct {
	Name      string
	Result    Type
	ParamType Type
	Captured  []Parameter
	Cases     []SwitchExprCase
}

// Stmt is a typed structured statement. Name is used by declarations,
// assignments, and range-loop variables. Expr is the expression associated
// with the statement (initializer, RHS, condition, or return value).
type Stmt struct {
	Kind        StmtKind
	Name        string
	Type        Type
	Transparent bool // StmtBlock emits inline without a C scope
	Expr        *Expr
	Index       *Expr    // StmtAssign target index; nil for a plain local
	Member      string   // StmtAssign target field; empty for a local or element
	BaseType    Type     // struct type owning Member
	IsStatic    bool     // declaration is a function-local static
	Key         string   // StmtForInDict key name
	Value       string   // StmtForInDict value name
	Results     []*Expr  // StmtReturn with multiple values
	Targets     []string // StmtTupleAssign destination locals
	Base        *Expr    // StmtAssign member receiver (local or nested member)
	Lvalue      bool     // StmtAssign writes through Base as an expression lvalue
	End         *Expr    // StmtForRange exclusive upper bound
	Step        *Expr    // StmtForRange optional stride (nil = 1)
	Body        []Stmt
	Else        []Stmt
	Cases       []SwitchCase
	Incoming    []PhiIncoming // StmtPhi
	Position    Position
}

// Verify checks structural and type invariants before a backend consumes the
// IR. Lowering already performs most user-facing checks; this is the backend
// boundary and protects future backends from malformed IR.
func (p *Program) Verify() error {
	if p == nil {
		return &Error{Msg: "nil IR program"}
	}
	if p.Main == nil {
		return &Error{Msg: "program has no main function"}
	}
	seenStructs := map[string]bool{}
	for _, def := range p.Structs {
		if def == nil || def.Name == "" || seenStructs[def.Name] {
			return &Error{Msg: "duplicate or unnamed struct in IR program"}
		}
		seenStructs[def.Name] = true
		fields := map[string]bool{}
		for _, field := range def.Fields {
			if field.Name == "" || fields[field.Name] || !field.Type.IsValueType() {
				return &Error{Pos: field.Position, Msg: fmt.Sprintf("invalid struct field %q in %s", field.Name, def.Name)}
			}
			fields[field.Name] = true
		}
	}
	seenEnums := map[string]bool{}
	for _, def := range p.Enums {
		if def == nil || def.Name == "" || seenEnums[def.Name] {
			return &Error{Msg: "duplicate or unnamed enum in IR program"}
		}
		seenEnums[def.Name] = true
		members := map[string]bool{}
		for _, member := range def.Members {
			if member == "" || members[member] {
				return &Error{Pos: def.Position, Msg: fmt.Sprintf("duplicate enum member %q in %s", member, def.Name)}
			}
			members[member] = true
		}
	}
	seenSums := map[string]bool{}
	for _, def := range p.Sums {
		if def == nil || def.Name == "" || seenSums[def.Name] {
			return &Error{Msg: "duplicate or unnamed sum in IR program"}
		}
		seenSums[def.Name] = true
		variants := map[string]bool{}
		for _, variant := range def.Variants {
			if variant.Name == "" || variants[variant.Name] {
				return &Error{Pos: def.Position, Msg: fmt.Sprintf("duplicate sum variant %q in %s", variant.Name, def.Name)}
			}
			variants[variant.Name] = true
		}
	}
	seenContracts := map[string]bool{}
	for _, def := range p.Contracts {
		if def == nil || def.Name == "" || seenContracts[def.Name] {
			return &Error{Msg: "duplicate or unnamed contract in IR program"}
		}
		seenContracts[def.Name] = true
	}
	seenLambdas := map[string]bool{}
	for _, fn := range p.Lambdas {
		if fn == nil || fn.Name == "" || fn.Body == nil || seenLambdas[fn.Name] {
			return &Error{Msg: "duplicate or incomplete lambda in IR program"}
		}
		seenLambdas[fn.Name] = true
	}
	seenGlobals := map[string]bool{}
	for _, v := range p.Globals {
		if v == nil {
			return &Error{Msg: "nil global in IR program"}
		}
		if v.Name == "" || seenGlobals[v.Name] || !v.Type.IsValueType() ||
			v.Init == nil || !compatible(v.Type, v.Init.Type) {
			return &Error{Pos: v.Position, Msg: fmt.Sprintf("invalid global %q", v.Name)}
		}
		seenGlobals[v.Name] = true
	}
	seenStatics := map[string]bool{}
	for _, v := range p.Statics {
		if v == nil {
			return &Error{Msg: "nil static in IR program"}
		}
		key := v.Function + "." + v.Name
		if v.Name == "" || seenStatics[key] || !v.Type.IsValueType() ||
			v.Init == nil || !compatible(v.Type, v.Init.Type) {
			return &Error{Pos: v.Position, Msg: fmt.Sprintf("invalid static %q in %s", v.Name, v.Function)}
		}
		seenStatics[key] = true
	}
	seen := make(map[string]bool, len(p.Functions))
	mainFound := false
	for _, fn := range p.Functions {
		if fn == nil {
			return &Error{Msg: "nil function in IR program"}
		}
		if seen[fn.Name] {
			return &Error{Pos: fn.Position, Msg: fmt.Sprintf("duplicate function %q", fn.Name)}
		}
		seen[fn.Name] = true
		if fn == p.Main {
			mainFound = true
		}
		if fn.Result != TypeVoid && !fn.Result.IsValueType() && !fn.Result.IsTuple() {
			return &Error{Pos: fn.Position, Msg: fmt.Sprintf("unsupported result type %s", fn.Result)}
		}
		params := make(map[string]bool, len(fn.Params))
		for _, param := range fn.Params {
			if params[param.Name] {
				return &Error{Pos: param.Position, Msg: fmt.Sprintf("duplicate parameter %q", param.Name)}
			}
			params[param.Name] = true
			if !param.Type.IsValueType() {
				return &Error{Pos: param.Position, Msg: fmt.Sprintf("unsupported parameter type %s", param.Type)}
			}
			if param.Default != nil {
				if err := verifyExpr(param.Default); err != nil {
					return err
				}
				if !compatible(param.Type, param.Default.Type) {
					return &Error{Pos: param.Position, Msg: fmt.Sprintf("default for %q has type %s, want %s",
						param.Name, param.Default.Type, param.Type)}
				}
			}
		}
		if fn.External {
			continue
		}
		if err := verifyStmts(fn.Body, 0); err != nil {
			return err
		}
		if err := verifyStmts(fn.Defers, 0); err != nil {
			return err
		}
	}
	if !mainFound {
		return &Error{Pos: p.Main.Position, Msg: "main function is not present in the function list"}
	}
	return nil
}

func verifyStmts(stmts []Stmt, loopDepth int) error {
	for i := range stmts {
		s := &stmts[i]
		if s.Expr != nil {
			if err := verifyExpr(s.Expr); err != nil {
				return err
			}
		}
		if s.End != nil {
			if err := verifyExpr(s.End); err != nil {
				return err
			}
		}
		switch s.Kind {
		case StmtDecl:
			if s.Name == "" || !s.Type.IsValueType() {
				return &Error{Pos: s.Position, Msg: "invalid scalar or array declaration"}
			}
			if s.Expr == nil && s.Type.IsScalar() {
				return &Error{Pos: s.Position, Msg: fmt.Sprintf("declaration %s has no initializer", s.Name)}
			}
			if s.Expr != nil && !compatible(s.Type, s.Expr.Type) {
				return &Error{Pos: s.Position, Msg: fmt.Sprintf("declaration %s has type %s but initializer has %s", s.Name, s.Type, s.Expr.Type)}
			}
		case StmtAssign:
			if (s.Name == "" && s.Member == "" && !s.Lvalue) || s.Expr == nil || s.Type == TypeVoid || (s.Type != TypeAny && !s.Type.IsValueType()) {
				return &Error{Pos: s.Position, Msg: "invalid assignment"}
			}
			if s.Index != nil && !s.BaseType.IsDict() && s.Index.Type != TypeInt {
				return &Error{Pos: s.Position, Msg: "array index is not int"}
			}
			if s.Index != nil && s.BaseType.IsDict() {
				key, _ := s.BaseType.DictParts()
				if !compatible(key, s.Index.Type) {
					return &Error{Pos: s.Position, Msg: "dictionary key type mismatch"}
				}
			}
			memberBase := s.BaseType
			if memberBase.IsPtr() {
				memberBase = memberBase.PtrElem()
			}
			if s.Member != "" && !(memberBase.IsStruct() || memberBase.IsCStruct()) {
				return &Error{Pos: s.Position, Msg: "member assignment target is not a struct"}
			}
			if s.Member != "" && s.Base == nil {
				return &Error{Pos: s.Position, Msg: "member assignment has no receiver"}
			}
			if s.Expr.Type == TypeVoid || !compatible(s.Type, s.Expr.Type) {
				return &Error{Pos: s.Position, Msg: fmt.Sprintf("assignment to %s has type %s but RHS has %s", s.Name, s.Type, s.Expr.Type)}
			}
		case StmtReturn:
			if s.Expr != nil && s.Expr.Type == TypeVoid {
				return &Error{Pos: s.Position, Msg: "void expression used as return value"}
			}
			for _, result := range s.Results {
				if result == nil || !result.Type.IsValueType() {
					return &Error{Pos: s.Position, Msg: "invalid multiple return value"}
				}
			}
		case StmtIf:
			if s.Expr == nil || !conditionType(s.Expr.Type) {
				return &Error{Pos: s.Position, Msg: "if condition is not bool"}
			}
			if err := verifyStmts(s.Body, loopDepth); err != nil {
				return err
			}
			if err := verifyStmts(s.Else, loopDepth); err != nil {
				return err
			}
		case StmtBlock:
			if err := verifyStmts(s.Body, loopDepth); err != nil {
				return err
			}
		case StmtForInDict:
			if s.Key == "" || s.Value == "" || s.Expr == nil || !s.Expr.Type.IsDict() {
				return &Error{Pos: s.Position, Msg: "invalid dict iteration"}
			}
			if err := verifyStmts(s.Body, loopDepth+1); err != nil {
				return err
			}
		case StmtForIn:
			if s.Name == "" || s.Expr == nil || !s.Expr.Type.IsContainer() ||
				!compatible(s.Type, s.Expr.Type.Element()) {
				return &Error{Pos: s.Position, Msg: "invalid container iteration"}
			}
			if err := verifyStmts(s.Body, loopDepth+1); err != nil {
				return err
			}
		case StmtWhile:
			if s.Expr == nil || !conditionType(s.Expr.Type) {
				return &Error{Pos: s.Position, Msg: "while condition is not bool"}
			}
			if err := verifyStmts(s.Body, loopDepth+1); err != nil {
				return err
			}
		case StmtForRange:
			if s.Name == "" || s.Expr == nil || s.End == nil || !s.Type.IsInteger() ||
				!compatible(s.Type, s.Expr.Type) || !compatible(s.Type, s.End.Type) {
				return &Error{Pos: s.Position, Msg: "invalid integer range loop"}
			}
			if err := verifyStmts(s.Body, loopDepth+1); err != nil {
				return err
			}
		case StmtBreak, StmtContinue:
			if loopDepth == 0 {
				return &Error{Pos: s.Position, Msg: "loop control statement outside a loop"}
			}
		case StmtExpr:
			if s.Expr == nil {
				return &Error{Pos: s.Position, Msg: "empty expression statement"}
			}
		case StmtPhi:
			if s.Name == "" || !s.Type.IsValueType() || len(s.Incoming) < 2 {
				return &Error{Pos: s.Position, Msg: "invalid phi node"}
			}
			for _, in := range s.Incoming {
				if in.Value == nil || !compatible(s.Type, in.Value.Type) {
					return &Error{Pos: s.Position, Msg: "phi incoming type mismatch"}
				}
				if err := verifyExpr(in.Value); err != nil {
					return err
				}
			}
		case StmtJoin:
			// implicit wait; no operands
		case StmtTupleAssign:
			if s.Expr == nil || !s.Expr.Type.IsTuple() {
				return &Error{Pos: s.Position, Msg: "tuple assignment needs a multi-value call"}
			}
			if len(s.Targets) != len(s.Expr.Type.TupleParts()) {
				return &Error{Pos: s.Position, Msg: "tuple assignment target count mismatch"}
			}
		case StmtDefer:
			if err := verifyStmts(s.Body, loopDepth); err != nil {
				return err
			}
		case StmtSwitch:
			if s.Expr == nil || !s.Expr.Type.IsValueType() {
				return &Error{Pos: s.Position, Msg: "switch subject is not a value"}
			}
			for _, arm := range s.Cases {
				for _, value := range arm.Values {
					if value == nil || !compatible(s.Expr.Type, value.Type) {
						return &Error{Pos: s.Position, Msg: "switch case type mismatch"}
					}
				}
				if err := verifyStmts(arm.Body, loopDepth+1); err != nil {
					return err
				}
			}
		default:
			return &Error{Pos: s.Position, Msg: fmt.Sprintf("unknown statement kind %d", s.Kind)}
		}
	}
	return nil
}

func verifyExpr(e *Expr) error {
	if e == nil {
		return &Error{Msg: "nil expression"}
	}
	if e.Type != TypeVoid && e.Type != TypeAny && !e.Type.IsValueType() &&
		!(e.Kind == ExprCall && e.Type.IsTuple()) {
		return &Error{Pos: e.Position, Msg: fmt.Sprintf("unsupported expression type %s", e.Type)}
	}
	if e.Type == TypeVoid && e.Kind != ExprCall && e.Kind != ExprSoaPush && e.Kind != ExprSpawn &&
		e.Kind != ExprContractCall && e.Kind != ExprIndirectCall {
		return &Error{Pos: e.Position, Msg: "only a call may have void type"}
	}
	if e.Kind == ExprLiteral && !e.Type.IsScalar() && !e.Type.IsValueType() && e.Type != TypeVoid {
		return &Error{Pos: e.Position, Msg: "literal must have a scalar type"}
	}
	if e.Kind == ExprVar && !e.Type.IsValueType() {
		return &Error{Pos: e.Position, Msg: "variable must have a scalar or array type"}
	}
	wantArgs := -1
	switch e.Kind {
	case ExprUnary, ExprLen, ExprStringify:
		wantArgs = 1
	case ExprBinary:
		wantArgs = 2
	case ExprTernary:
		wantArgs = 3
	case ExprIndex, ExprDictIndex, ExprMap, ExprAny:
		wantArgs = 2
	case ExprViewNew:
		wantArgs = 3
	case ExprBufferNew:
		wantArgs = 1
	case ExprSoaLen:
		wantArgs = 1
	case ExprDictLen:
		wantArgs = 1
	}
	if wantArgs >= 0 && len(e.Args) != wantArgs {
		return &Error{Pos: e.Position, Msg: fmt.Sprintf("expression %d needs %d operands, got %d", e.Kind, wantArgs, len(e.Args))}
	}
	switch e.Kind {
	case ExprArrayLit:
		if !e.Type.IsArray() {
			return &Error{Pos: e.Position, Msg: "array literal has no array type"}
		}
		for _, arg := range e.Args {
			if arg == nil || !compatible(e.Type.Element(), arg.Type) {
				return &Error{Pos: e.Position, Msg: "array literal element type mismatch"}
			}
		}
	case ExprIndex:
		if !e.Args[0].Type.IsContainer() || !compatible(TypeInt, e.Args[1].Type) || e.Type != e.Args[0].Type.Element() {
			return &Error{Pos: e.Position, Msg: "invalid container index expression"}
		}
	case ExprLen:
		if (!e.Args[0].Type.IsContainer() && e.Args[0].Type != TypeAny && !e.Args[0].Type.IsCStruct()) || e.Type != TypeInt {
			return &Error{Pos: e.Position, Msg: "invalid container length expression"}
		}
	case ExprBufferNew:
		if !e.Type.IsBuffer() || e.Args[0].Type != TypeInt {
			return &Error{Pos: e.Position, Msg: "invalid buffer creation"}
		}
	case ExprViewNew:
		if !e.Type.IsView() || !e.Args[0].Type.IsContainer() ||
			e.Type.Element() != e.Args[0].Type.Element() ||
			e.Args[1].Type != TypeInt || e.Args[2].Type != TypeInt {
			return &Error{Pos: e.Position, Msg: "invalid view creation"}
		}
	case ExprSoaLen:
		if e.Type != TypeInt || !e.Args[0].Type.IsStruct() {
			return &Error{Pos: e.Position, Msg: "invalid SoA length expression"}
		}
	case ExprSoaPush:
		if e.Type != TypeVoid || !e.Args[0].Type.IsStruct() {
			return &Error{Pos: e.Position, Msg: "invalid SoA push expression"}
		}
	case ExprSpawn:
		if len(e.Args) != 1 || e.Args[0] == nil || e.Args[0].Kind != ExprCall {
			return &Error{Pos: e.Position, Msg: "invalid spawn expression"}
		}
	case ExprContractFrom:
		concrete := e.Args[0].Type
		if concrete.IsPtr() {
			concrete = concrete.PtrElem()
		}
		if !e.Type.IsContract() || len(e.Args) != 1 || !concrete.IsStruct() {
			return &Error{Pos: e.Position, Msg: "invalid contract creation"}
		}
	case ExprContractCall:
		if !e.Args[0].Type.IsContract() || len(e.ContractCases) == 0 {
			return &Error{Pos: e.Position, Msg: "invalid contract call"}
		}
	case ExprStringify:
		if e.Type != TypeString || !e.Args[0].Type.IsValueType() {
			return &Error{Pos: e.Position, Msg: "invalid string interpolation expression"}
		}
	case ExprObjectLit:
		if !e.Type.IsStruct() && !e.Type.IsCStruct() {
			return &Error{Pos: e.Position, Msg: "object literal has no struct type"}
		}
		for _, arg := range e.Args {
			if arg == nil || !arg.Type.IsValueType() {
				return &Error{Pos: e.Position, Msg: "object literal field is not a value"}
			}
		}
	case ExprMember:
		base := e.Args[0].Type
		if base.IsPtr() {
			base = base.PtrElem()
		}
		if len(e.Args) != 1 || !(base.IsStruct() || base.IsCStruct() || base == TypeInt) || !e.Type.IsValueType() {
			return &Error{Pos: e.Position, Msg: "invalid struct member expression"}
		}
	case ExprDictLit:
		key, value := e.Type.DictParts()
		if !key.IsScalar() || !value.IsValueType() || len(e.Args)%2 != 0 {
			return &Error{Pos: e.Position, Msg: "invalid dictionary literal"}
		}
		for i := 0; i+1 < len(e.Args); i += 2 {
			if !compatible(key, e.Args[i].Type) || !compatible(value, e.Args[i+1].Type) {
				return &Error{Pos: e.Position, Msg: "dictionary entry type mismatch"}
			}
		}
	case ExprDictIndex:
		key, value := e.Args[0].Type.DictParts()
		if !e.Args[0].Type.IsDict() || !compatible(key, e.Args[1].Type) || e.Type != value {
			return &Error{Pos: e.Position, Msg: "invalid dictionary key expression"}
		}
	case ExprDictLen:
		if !e.Args[0].Type.IsDict() || e.Type != TypeInt {
			return &Error{Pos: e.Position, Msg: "invalid dictionary length expression"}
		}
	case ExprMap:
		if !e.Args[0].Type.IsArray() || !e.Type.IsArray() ||
			!compatible(e.Type.Element(), e.Args[1].Type) {
			return &Error{Pos: e.Position, Msg: "invalid array map expression"}
		}
	case ExprAny:
		if !e.Args[0].Type.IsArray() || e.Type != TypeBool || e.Args[1].Type != TypeBool {
			return &Error{Pos: e.Position, Msg: "invalid array any expression"}
		}
	case ExprGrow:
		if len(e.Args) != 2 {
			return &Error{Pos: e.Position, Msg: "invalid grow expression"}
		}
	case ExprArrayHas:
		if len(e.Args) != 2 || e.Type != TypeBool {
			return &Error{Pos: e.Position, Msg: "invalid array has expression"}
		}
	case ExprSwitchValue:
		if len(e.Args) < 1 || e.Value == "" {
			return &Error{Pos: e.Position, Msg: "invalid switch expression"}
		}
	case ExprAddrOf:
		if len(e.Args) != 1 || !e.Type.IsPtr() {
			return &Error{Pos: e.Position, Msg: "invalid address-of expression"}
		}
	case ExprIndirectCall:
		if len(e.Args) < 1 || !e.Args[0].Type.IsFunc() {
			return &Error{Pos: e.Position, Msg: "indirect call needs a function value"}
		}
	case ExprCast:
		if len(e.Args) != 1 || !e.Type.IsValueType() {
			return &Error{Pos: e.Position, Msg: "invalid cast expression"}
		}
	case ExprFuncRef:
		if e.Value == "" {
			return &Error{Pos: e.Position, Msg: "function reference has no callee"}
		}
	case ExprPredicate:
		want := TypeBool
		switch e.Value {
		case "filter":
			want = Type("array[" + string(e.Args[0].Type.Element()) + "]")
		case "count_if", "find_index":
			want = TypeInt
		case "find":
			want = e.Args[0].Type.Element()
		}
		if !e.Args[0].Type.IsArray() || e.Args[1].Type != TypeBool || e.Type != want {
			return &Error{Pos: e.Position, Msg: "invalid array predicate expression"}
		}
	case ExprLambda:
		if !e.Type.IsFunc() {
			return &Error{Pos: e.Position, Msg: "lambda has no function type"}
		}
	case ExprCall:
		if e.Value == "push" {
			if len(e.Args) != 2 || !e.Args[0].Type.IsArray() ||
				!compatible(e.Args[0].Type.Element(), e.Args[1].Type) || e.Type != TypeVoid {
				return &Error{Pos: e.Position, Msg: "invalid array push expression"}
			}
		}
	}
	for _, arg := range e.Args {
		if arg == nil || (arg.Type == TypeVoid && e.Kind != ExprSpawn) {
			return &Error{Pos: e.Position, Msg: "void expression used as an operand"}
		}
		if err := verifyExpr(arg); err != nil {
			return err
		}
	}
	return nil
}

func typeKey(t Type) string {
	switch {
	case t.IsStruct():
		return "struct:" + t.StructName()
	case t.IsArray():
		return "array[" + typeKey(t.Element()) + "]"
	case t.IsPtr():
		return "ptr[" + typeKey(t.PtrElem()) + "]"
	case t.IsDict():
		k, v := t.DictParts()
		return "dict[" + typeKey(k) + "," + typeKey(v) + "]"
	case t.IsCStruct():
		return "cstruct:" + t.CStructName()
	default:
		return string(t)
	}
}

func compatible(dst, src Type) bool {
	if dst == src || typeKey(dst) == typeKey(src) || dst == TypeAny || src == TypeAny || isOpaque(dst) || isOpaque(src) {
		return true
	}
	if dst.IsArray() && src.IsArray() {
		de, se := dst.Element(), src.Element()
		return de == TypeAny || se == TypeAny || compatible(de, se)
	}
	if dst.IsPtr() && src.IsPtr() {
		return compatible(dst.PtrElem(), src.PtrElem())
	}
	// Ahoy permits numeric conversion, and booleans convert to/from integers
	// implicitly (legacy emits a plain C assignment). No pointer conversion.
	if (dst == TypeBool && src.IsNumeric()) || (src == TypeBool && dst.IsNumeric()) {
		return true
	}
	return (dst.IsNumeric() || isOpaque(dst)) && (src.IsNumeric() || isOpaque(src))
}

func numericResult(a, b Type) Type {
	if a.IsFloat() || b.IsFloat() {
		if a == TypeF32 && b == TypeF32 {
			return TypeF32
		}
		return TypeFloat
	}
	if isUnsigned(a) || isUnsigned(b) {
		if width(a) > width(b) {
			return a
		}
		return b
	}
	if width(a) > width(b) {
		return a
	}
	return b
}

func width(t Type) int {
	switch t {
	case TypeI8, TypeU8:
		return 8
	case TypeI16, TypeU16:
		return 16
	case TypeI32, TypeU32:
		return 32
	case TypeI64, TypeU64:
		return 64
	default:
		return 32
	}
}

func isUnsigned(t Type) bool {
	return t == TypeU8 || t == TypeU16 || t == TypeU32 || t == TypeU64
}

func normalizeType(name string) (Type, error) {
	name = strings.TrimSpace(name)
	if name == "array" {
		return ArrayType(TypeAny), nil
	}
	if name == "dict" {
		return DictType(TypeString, TypeInt), nil
	}
	if strings.HasPrefix(name, "contract[") && strings.HasSuffix(name, "]") {
		return ContractType(strings.TrimSuffix(strings.TrimPrefix(name, "contract["), "]")), nil
	}
	if strings.HasPrefix(name, "fn|") && strings.Contains(name, "|->") {
		parts := strings.SplitN(strings.TrimPrefix(name, "fn|"), "|->", 2)
		params := []Type{}
		if parts[0] != "" {
			for _, raw := range strings.Split(parts[0], ",") {
				param, err := normalizeType(raw)
				if err != nil {
					return "", fmt.Errorf("unsupported function parameter type %q", raw)
				}
				params = append(params, param)
			}
		}
		result, err := normalizeType(parts[1])
		if err != nil {
			return "", fmt.Errorf("unsupported function result type %q", parts[1])
		}
		return FuncType(params, result), nil
	}
	if strings.HasPrefix(name, "dict[") && strings.HasSuffix(name, "]") {
		inner := strings.TrimSuffix(strings.TrimPrefix(name, "dict["), "]")
		parts := strings.SplitN(inner, ",", 2)
		if len(parts) != 2 {
			return "", fmt.Errorf("dictionary type %q needs key and value types", name)
		}
		key, err := normalizeType(parts[0])
		if err != nil {
			return "", err
		}
		value, err := normalizeType(parts[1])
		if err != nil {
			return "", err
		}
		if !key.IsScalar() || !value.IsValueType() {
			return "", fmt.Errorf("unsupported dictionary type %q", name)
		}
		return DictType(key, value), nil
	}
	if strings.HasPrefix(name, "buffer[") && strings.HasSuffix(name, "]") {
		element, err := normalizeType(strings.TrimSuffix(strings.TrimPrefix(name, "buffer["), "]"))
		if err != nil || (element == TypeVoid || element == TypeAny) {
			return "", fmt.Errorf("unsupported buffer type %q", name)
		}
		return Type("buffer[" + string(element) + "]"), nil
	}
	if strings.HasPrefix(name, "view[") && strings.HasSuffix(name, "]") {
		element, err := normalizeType(strings.TrimSuffix(strings.TrimPrefix(name, "view["), "]"))
		if err != nil || (element == TypeVoid || element == TypeAny) {
			return "", fmt.Errorf("unsupported view type %q", name)
		}
		return Type("view[" + string(element) + "]"), nil
	}
	if strings.HasPrefix(name, "array[") && strings.HasSuffix(name, "]") {
		element, err := normalizeType(strings.TrimSuffix(strings.TrimPrefix(name, "array["), "]"))
		if err != nil {
			return "", err
		}
		if element == TypeVoid || element == TypeAny {
			return "", fmt.Errorf("unsupported array element type %s", element)
		}
		return ArrayType(element), nil
	}
	switch name {
	case "", "void":
		return TypeVoid, nil
	case "int":
		return TypeInt, nil
	case "float":
		return TypeFloat, nil
	case "double":
		return TypeDouble, nil
	case "bool":
		return TypeBool, nil
	case "string", "char*", "const char*":
		return TypeString, nil
	case "job":
		return CStructType("job", "struct AhoyJob*"), nil
	case "pool":
		return CStructType("pool", "struct AhoyPool*"), nil
	case "char":
		return TypeChar, nil
	case "unsigned", "unsigned int", "size_t", "ssize_t", "long", "unsigned long",
		"long long", "unsigned long long", "short", "unsigned short", "int32_t",
		"uint32_t", "int64_t", "uint64_t", "intptr_t", "uintptr_t":
		return TypeInt, nil
	case "unsigned char", "signed char", "uint8_t", "int8_t", "int16_t", "uint16_t":
		return TypeInt, nil
	case "i8", "i16", "i32", "i64", "u8", "u16", "u32", "u64", "f32", "f64":
		return Type(name), nil
	case "any", "generic", "infer":
		return TypeAny, nil
	default:
		return Type(name), nil
	}
}

func conditionType(t Type) bool {
	return t == TypeBool || t.IsNumeric() || t.IsPtr() || t == TypeString || isOpaque(t)
}

func isOpaque(t Type) bool { return t.IsCStruct() && t.CStructName() == "opaque" }
