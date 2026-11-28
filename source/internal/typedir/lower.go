package typedir

import (
	"fmt"
	"strings"

	ahoy "ahoy"
)

type builder struct {
	source  string
	program *Program
	funcs   map[string]*Function
	current *Function
	scopes  []map[string]Type
	context Position
}

// Build lowers a parsed Ahoy AST into the typed IR.
//
// The first version intentionally supports self-contained scalar programs:
// functions, parameters, locals, assignments, calls, returns, if/else, while,
// and integer range loops. Unsupported syntax is reported explicitly so the
// experimental backend never silently changes program meaning.
func Build(ast *ahoy.ASTNode, sourceFile string) (*Program, error) {
	if ast == nil {
		return nil, &Error{Pos: Position{File: sourceFile}, Msg: "cannot lower a nil AST"}
	}
	b := &builder{
		source:  sourceFile,
		program: &Program{SourceFile: sourceFile},
		funcs:   make(map[string]*Function),
	}
	if err := b.collectFunctions(ast); err != nil {
		return nil, err
	}
	for _, child := range ast.Children {
		if child.Type == ahoy.NODE_PROGRAM_DECLARATION {
			continue
		}
		fn, ok := b.funcs[child.Value]
		if child.Type != ahoy.NODE_FUNCTION || !ok {
			return nil, b.unsupported(child, "top-level declaration")
		}
		body, err := b.lowerFunction(fn, child)
		if err != nil {
			return nil, err
		}
		fn.Body = body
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

func (b *builder) collectFunctions(ast *ahoy.ASTNode) error {
	for _, node := range ast.Children {
		switch node.Type {
		case ahoy.NODE_PROGRAM_DECLARATION:
			continue
		case ahoy.NODE_FUNCTION:
			if node.Method != nil {
				return b.unsupported(node, "methods")
			}
			if _, exists := b.funcs[node.Value]; exists {
				return b.errorf(node, "duplicate function %q", node.Value)
			}
			if len(node.Children) < 2 {
				return b.errorf(node, "function %q has no body", node.Value)
			}
			result, err := normalizeType(node.DataType)
			if err != nil || result == TypeAny {
				return b.errorf(node, "inferred or unsupported return type %q; write an explicit scalar type", node.DataType)
			}
			if strings.Contains(node.DataType, ",") {
				return b.unsupported(node, "multiple return values")
			}
			fn := &Function{Name: node.Value, Result: result, Position: b.pos(node)}
			params := node.Children[0]
			if params != nil {
				for _, p := range params.Children {
					if p.DefaultValue != nil {
						return b.unsupported(p, "default parameters")
					}
					typ, err := normalizeType(p.DataType)
					if err != nil || !typ.IsScalar() {
						return b.errorf(p, "unsupported parameter type %q", p.DataType)
					}
					fn.Params = append(fn.Params, Parameter{Name: p.Value, Type: typ, Position: b.pos(p)})
				}
			}
			b.funcs[fn.Name] = fn
		default:
			return b.unsupported(node, "top-level declaration")
		}
	}
	return nil
}

func (b *builder) lowerFunction(fn *Function, node *ahoy.ASTNode) ([]Stmt, error) {
	b.current = fn
	b.scopes = []map[string]Type{{}}
	for _, param := range fn.Params {
		b.scopes[0][param.Name] = param.Type
	}
	body := node.Children[1]
	if body == nil || body.Type != ahoy.NODE_BLOCK {
		return nil, b.errorf(node, "function %q body is not a block", fn.Name)
	}
	return b.lowerStmts(body.Children)
}

func (b *builder) lowerStmts(nodes []*ahoy.ASTNode) ([]Stmt, error) {
	out := make([]Stmt, 0, len(nodes))
	for _, node := range nodes {
		stmt, err := b.lowerStmt(node)
		if err != nil {
			return nil, err
		}
		if stmt != nil {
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
		init, err := b.lowerExpr(node.Children[0])
		if err != nil {
			return nil, err
		}
		typ, err := normalizeType(node.DataType)
		if err != nil {
			return nil, err
		}
		if node.DataType == "" {
			typ = init.Type
		}
		if typ == TypeAny || !typ.IsScalar() {
			return nil, b.errorf(node, "unsupported local type %q", node.DataType)
		}
		init = coerceExpected(init, typ)
		if init.Type == TypeVoid || !compatible(typ, init.Type) {
			return nil, b.errorf(node, "local %q has type %s but initializer has %s", node.Value, typ, init.Type)
		}
		b.declare(node.Value, typ)
		return &Stmt{Kind: StmtDecl, Name: node.Value, Type: typ, Expr: init, Position: b.pos(node)}, nil
	case ahoy.NODE_ASSIGNMENT:
		var target *ahoy.ASTNode
		var value *ahoy.ASTNode
		name := ""
		if len(node.Children) == 1 && node.Value != "" {
			name = node.Value
			value = node.Children[0]
		} else if len(node.Children) == 2 {
			target = node.Children[0]
			value = node.Children[1]
			if target.Type != ahoy.NODE_IDENTIFIER {
				return nil, b.unsupported(target, "assignment target (only local names are supported)")
			}
			name = target.Value
		} else {
			return nil, b.unsupported(node, "assignment form")
		}
		typ, ok := b.lookup(name)
		if !ok {
			return nil, b.errorf(target, "assignment to undeclared local %q", name)
		}
		rhs, err := b.lowerExpr(value)
		if err != nil {
			return nil, err
		}
		rhs = coerceExpected(rhs, typ)
		if rhs.Type == TypeVoid || !compatible(typ, rhs.Type) {
			return nil, b.errorf(node, "cannot assign %s to local %q of type %s", rhs.Type, name, typ)
		}
		return &Stmt{Kind: StmtAssign, Name: name, Type: typ, Expr: rhs, Position: b.pos(node)}, nil
	case ahoy.NODE_RETURN_STATEMENT:
		if len(node.Children) > 1 {
			return nil, b.unsupported(node, "multiple return values")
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
			if expr.Type == TypeVoid || !compatible(b.current.Result, expr.Type) {
				return nil, b.errorf(node, "return type %s does not match function result %s", expr.Type, b.current.Result)
			}
			stmt.Expr = expr
		} else if b.current.Result != TypeVoid {
			return nil, b.errorf(node, "function %q must return %s", b.current.Name, b.current.Result)
		}
		return stmt, nil
	case ahoy.NODE_IF_STATEMENT:
		if node.Value != "" {
			return nil, b.unsupported(node, "guard/pass-if statements")
		}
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
		if len(node.Children) != 4 || node.Children[0].Type != ahoy.NODE_IDENTIFIER {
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
		if start.Type != TypeInt || end.Type != TypeInt {
			return nil, b.errorf(node, "range loop bounds must be int, got %s and %s", start.Type, end.Type)
		}
		b.pushScope()
		b.declare(node.Children[0].Value, TypeInt)
		body, err := b.lowerStmts(node.Children[3].Children)
		b.popScope()
		if err != nil {
			return nil, err
		}
		return &Stmt{Kind: StmtForRange, Name: node.Children[0].Value, Type: TypeInt, Expr: start, End: end, Body: body, Position: b.pos(node)}, nil
	case ahoy.NODE_HALT:
		return &Stmt{Kind: StmtBreak, Position: b.pos(node)}, nil
	case ahoy.NODE_NEXT:
		return &Stmt{Kind: StmtContinue, Position: b.pos(node)}, nil
	case ahoy.NODE_GROUPED_LOCAL_DECLARATION, ahoy.NODE_TUPLE_ASSIGNMENT,
		ahoy.NODE_FOR_IN_ARRAY_LOOP, ahoy.NODE_FOR_IN_DICT_LOOP,
		ahoy.NODE_FOR_COUNT_LOOP, ahoy.NODE_SWITCH_STATEMENT,
		ahoy.NODE_DEFER_STATEMENT, ahoy.NODE_ASSERT_STATEMENT,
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
	if cond.Type != TypeBool {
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
		typ, _ := normalizeType(node.DataType)
		if !typ.IsNumeric() {
			return nil, b.errorf(node, "unsupported numeric literal type %q", node.DataType)
		}
		return &Expr{Kind: ExprLiteral, Type: typ, Value: node.Value, Position: b.pos(node)}, nil
	case ahoy.NODE_BOOLEAN:
		return &Expr{Kind: ExprLiteral, Type: TypeBool, Value: node.Value, Position: b.pos(node)}, nil
	case ahoy.NODE_STRING, ahoy.NODE_RAW_STRING:
		return &Expr{Kind: ExprLiteral, Type: TypeString, Value: node.Value, Position: b.pos(node)}, nil
	case ahoy.NODE_CHAR:
		return &Expr{Kind: ExprLiteral, Type: TypeChar, Value: node.Value, Position: b.pos(node)}, nil
	case ahoy.NODE_IDENTIFIER:
		typ, ok := b.lookup(node.Value)
		if !ok {
			return nil, b.errorf(node, "unknown local %q", node.Value)
		}
		return &Expr{Kind: ExprVar, Type: typ, Value: node.Value, Position: b.pos(node)}, nil
	case ahoy.NODE_BINARY_OP:
		return b.lowerBinary(node)
	case ahoy.NODE_UNARY_OP:
		return b.lowerUnary(node)
	case ahoy.NODE_CALL:
		return b.lowerCall(node)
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
		return &Expr{Kind: ExprTernary, Type: numericResult(yes.Type, no.Type), Args: []*Expr{cond, yes, no}, Position: b.pos(node)}, nil
	case ahoy.NODE_F_STRING, ahoy.NODE_ARRAY_LITERAL, ahoy.NODE_DICT_LITERAL,
		ahoy.NODE_ARRAY_ACCESS, ahoy.NODE_DICT_ACCESS, ahoy.NODE_STRING_SLICE,
		ahoy.NODE_MEMBER_ACCESS, ahoy.NODE_OBJECT_ACCESS, ahoy.NODE_STATIC_MEMBER_ACCESS,
		ahoy.NODE_METHOD_CALL, ahoy.NODE_OBJECT_LITERAL, ahoy.NODE_LAMBDA,
		ahoy.NODE_UNIQUE_ACCESS, ahoy.NODE_SPAWN:
		return nil, b.unsupported(node, "expression")
	default:
		return nil, b.unsupported(node, "expression")
	}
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
	switch op {
	case "+", "-", "*", "/", "%", "**":
		if !left.Type.IsNumeric() || !right.Type.IsNumeric() {
			return nil, b.errorf(node, "operator %q needs numeric operands, got %s and %s", op, left.Type, right.Type)
		}
		if op == "%" && (!left.Type.IsInteger() || !right.Type.IsInteger()) {
			return nil, b.errorf(node, "operator %% needs integer operands")
		}
		result = numericResult(left.Type, right.Type)
	case "<", "<=", ">", ">=":
		if !left.Type.IsNumeric() || !right.Type.IsNumeric() {
			return nil, b.errorf(node, "operator %q needs numeric operands", op)
		}
	case "is", "is not", "==", "!=":
		if left.Type == TypeString && right.Type == TypeString {
			// String equality is value equality in Ahoy.
		} else if !compatible(left.Type, right.Type) {
			return nil, b.errorf(node, "cannot compare %s with %s", left.Type, right.Type)
		}
	case "and", "or":
		if left.Type != TypeBool || right.Type != TypeBool {
			return nil, b.errorf(node, "operator %q needs bool operands", op)
		}
	case "band", "bor", "bxor", "shl", "shr":
		if !left.Type.IsInteger() || !right.Type.IsInteger() {
			return nil, b.errorf(node, "operator %q needs integer operands", op)
		}
		result = numericResult(left.Type, right.Type)
	default:
		return nil, b.unsupported(node, fmt.Sprintf("binary operator %q", op))
	}
	return &Expr{Kind: ExprBinary, Type: result, Value: op, Args: []*Expr{left, right}, Position: b.pos(node)}, nil
}

func (b *builder) lowerUnary(node *ahoy.ASTNode) (*Expr, error) {
	if len(node.Children) != 1 {
		return nil, b.errorf(node, "unary operator %q needs one operand", node.Value)
	}
	arg, err := b.lowerExpr(node.Children[0])
	if err != nil {
		return nil, err
	}
	switch node.Value {
	case "not":
		if arg.Type != TypeBool {
			return nil, b.errorf(node, "not needs bool, got %s", arg.Type)
		}
		return &Expr{Kind: ExprUnary, Type: TypeBool, Value: "not", Args: []*Expr{arg}, Position: b.pos(node)}, nil
	case "-", "+":
		if !arg.Type.IsNumeric() {
			return nil, b.errorf(node, "unary %s needs a numeric operand", node.Value)
		}
		return &Expr{Kind: ExprUnary, Type: arg.Type, Value: node.Value, Args: []*Expr{arg}, Position: b.pos(node)}, nil
	case "bnot":
		if !arg.Type.IsInteger() {
			return nil, b.errorf(node, "bnot needs an integer operand")
		}
		return &Expr{Kind: ExprUnary, Type: arg.Type, Value: "bnot", Args: []*Expr{arg}, Position: b.pos(node)}, nil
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
			if !expr.Type.IsScalar() {
				return nil, b.errorf(arg, "print does not support %s in the typed-IR backend", expr.Type)
			}
			args = append(args, expr)
		}
		return &Expr{Kind: ExprCall, Type: TypeVoid, Value: "print", Args: args, Position: b.pos(node)}, nil
	}
	fn, ok := b.funcs[node.Value]
	if !ok {
		return nil, b.errorf(node, "unknown function %q", node.Value)
	}
	if len(node.Children) != len(fn.Params) {
		return nil, b.errorf(node, "function %q expects %d arguments, got %d", fn.Name, len(fn.Params), len(node.Children))
	}
	args := make([]*Expr, 0, len(node.Children))
	for i, arg := range node.Children {
		if arg.Type == ahoy.NODE_BINARY_OP && arg.Value == "named_arg" {
			return nil, b.unsupported(arg, "named arguments")
		}
		expr, err := b.lowerExpr(arg)
		if err != nil {
			return nil, err
		}
		expr = coerceExpected(expr, fn.Params[i].Type)
		if expr.Type == TypeVoid || !compatible(fn.Params[i].Type, expr.Type) {
			return nil, b.errorf(arg, "argument %d of %q expects %s, got %s", i+1, fn.Name, fn.Params[i].Type, expr.Type)
		}
		args = append(args, expr)
	}
	return &Expr{Kind: ExprCall, Type: fn.Result, Value: fn.Name, Args: args, Position: b.pos(node)}, nil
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
		ahoy.NODE_CALL, ahoy.NODE_TERNARY:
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
	return b.errorf(node, "typed IR does not support %s yet", what)
}

func (b *builder) pushScope() { b.scopes = append(b.scopes, make(map[string]Type)) }
func (b *builder) popScope() {
	if len(b.scopes) > 1 {
		b.scopes = b.scopes[:len(b.scopes)-1]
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
	return TypeVoid, false
}
