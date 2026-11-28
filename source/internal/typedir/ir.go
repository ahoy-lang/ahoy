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
	SourceFile string
	Functions  []*Function
	Main       *Function
}

// Function is a typed IR function. Name is the Ahoy name; backends may mangle
// it independently. Body is a sequence of structured statements.
type Function struct {
	Name     string
	Params   []Parameter
	Result   Type
	Body     []Stmt
	Position Position
}

type Parameter struct {
	Name     string
	Type     Type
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
)

// Expr is a typed expression. Every expression has exactly one result type.
// Literal values and operator/callee names are stored in Value.
type Expr struct {
	Kind     ExprKind
	Type     Type
	Value    string
	Args     []*Expr
	Position Position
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
)

// Stmt is a typed structured statement. Name is used by declarations,
// assignments, and range-loop variables. Expr is the expression associated
// with the statement (initializer, RHS, condition, or return value).
type Stmt struct {
	Kind     StmtKind
	Name     string
	Type     Type
	Expr     *Expr
	End      *Expr // StmtForRange exclusive upper bound
	Body     []Stmt
	Else     []Stmt
	Position Position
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
		if fn.Result != TypeVoid && !fn.Result.IsScalar() {
			return &Error{Pos: fn.Position, Msg: fmt.Sprintf("unsupported result type %s", fn.Result)}
		}
		params := make(map[string]bool, len(fn.Params))
		for _, param := range fn.Params {
			if params[param.Name] {
				return &Error{Pos: param.Position, Msg: fmt.Sprintf("duplicate parameter %q", param.Name)}
			}
			params[param.Name] = true
			if !param.Type.IsScalar() {
				return &Error{Pos: param.Position, Msg: fmt.Sprintf("unsupported parameter type %s", param.Type)}
			}
		}
		if err := verifyStmts(fn.Body, 0); err != nil {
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
			if s.Name == "" || !s.Type.IsScalar() {
				return &Error{Pos: s.Position, Msg: "invalid scalar declaration"}
			}
			if s.Expr != nil && !compatible(s.Type, s.Expr.Type) {
				return &Error{Pos: s.Position, Msg: fmt.Sprintf("declaration %s has type %s but initializer has %s", s.Name, s.Type, s.Expr.Type)}
			}
		case StmtAssign:
			if s.Name == "" || s.Expr == nil || s.Type == TypeVoid || !s.Type.IsScalar() {
				return &Error{Pos: s.Position, Msg: "invalid assignment"}
			}
			if s.Expr.Type == TypeVoid || !compatible(s.Type, s.Expr.Type) {
				return &Error{Pos: s.Position, Msg: fmt.Sprintf("assignment to %s has type %s but RHS has %s", s.Name, s.Type, s.Expr.Type)}
			}
		case StmtReturn:
			if s.Expr != nil && s.Expr.Type == TypeVoid {
				return &Error{Pos: s.Position, Msg: "void expression used as return value"}
			}
		case StmtIf:
			if s.Expr == nil || s.Expr.Type != TypeBool {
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
		case StmtWhile:
			if s.Expr == nil || s.Expr.Type != TypeBool {
				return &Error{Pos: s.Position, Msg: "while condition is not bool"}
			}
			if err := verifyStmts(s.Body, loopDepth+1); err != nil {
				return err
			}
		case StmtForRange:
			if s.Name == "" || s.Expr == nil || s.End == nil || !s.Type.IsInteger() || s.Expr.Type != s.Type || s.End.Type != s.Type {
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
	if e.Kind != ExprLiteral && e.Kind != ExprVar && e.Type != TypeVoid && !e.Type.IsScalar() {
		return &Error{Pos: e.Position, Msg: fmt.Sprintf("unsupported expression type %s", e.Type)}
	}
	if e.Type == TypeVoid && e.Kind != ExprCall {
		return &Error{Pos: e.Position, Msg: "only a call may have void type"}
	}
	if (e.Kind == ExprLiteral || e.Kind == ExprVar) && !e.Type.IsScalar() {
		return &Error{Pos: e.Position, Msg: fmt.Sprintf("expression kind %d must have a scalar type", e.Kind)}
	}
	wantArgs := -1
	switch e.Kind {
	case ExprUnary:
		wantArgs = 1
	case ExprBinary:
		wantArgs = 2
	case ExprTernary:
		wantArgs = 3
	}
	if wantArgs >= 0 && len(e.Args) != wantArgs {
		return &Error{Pos: e.Position, Msg: fmt.Sprintf("expression %d needs %d operands, got %d", e.Kind, wantArgs, len(e.Args))}
	}
	for _, arg := range e.Args {
		if arg == nil || arg.Type == TypeVoid {
			return &Error{Pos: e.Position, Msg: "void expression used as an operand"}
		}
		if err := verifyExpr(arg); err != nil {
			return err
		}
	}
	return nil
}

func compatible(dst, src Type) bool {
	if dst == src {
		return true
	}
	// Ahoy permits numeric conversion. The C11 backend emits the conversion
	// through ordinary C assignment/call rules; no pointer conversion is allowed.
	return dst.IsNumeric() && src.IsNumeric()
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
	case "char":
		return TypeChar, nil
	case "i8", "i16", "i32", "i64", "u8", "u16", "u32", "u64", "f32", "f64":
		return Type(name), nil
	case "any", "generic", "infer":
		return TypeAny, nil
	default:
		return Type(name), nil
	}
}
