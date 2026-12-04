package typedir

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// EmitLLVMIR lowers a verified, optimized typed-IR program into textual LLVM
// IR for the scalar subset. It is a second backend over the same IR as EmitC11:
// lowering, optimization and verification are shared and untouched.
//
// Unsupported constructs fail explicitly with source positions rather than
// being silently miscompiled. clang can turn the result into a native binary:
//
//	clang -O0 program.ll -o program -lm
func EmitLLVMIR(program *Program) (string, error) {
	if err := program.Verify(); err != nil {
		return "", err
	}
	g := &llvmGen{
		formats:      map[string]string{},
		program:      program,
		strings:      map[string]string{},
		funcNames:    map[string]string{},
		funcResult:   map[string]Type{},
		funcParams:   map[string][]Type{},
		tupleTypes:   map[Type]string{},
		arrayTypes:   map[Type]string{},
		structTypes:  map[string]string{},
		dictTypes:    map[Type]string{},
		viewTypes:    map[Type]string{},
		crashStrings: map[string]string{},
		vars:         []map[string]llvmVar{{}},
	}
	for _, fn := range program.Functions {
		if fn.Result.IsTuple() {
			if _, ok := g.tupleTypes[fn.Result]; !ok {
				g.tupleTypes[fn.Result] = fmt.Sprintf("ahoy_tuple_%d", len(g.tupleTypes))
			}
		}
		name := sanitizeIdent(fn.Name)
		if fn == program.Main {
			// Reserve @main for the C ABI entry wrapper.
			name = "ahoy_user_main"
		}
		g.funcNames[fn.Name] = name
		g.funcResult[fn.Name] = fn.Result
		for _, param := range fn.Params {
			g.funcParams[fn.Name] = append(g.funcParams[fn.Name], param.Type)
		}
	}
	analysis := analyzeProgram(program)
	g.registerArrayTypes(analysis.arrays)
	g.registerStructs(program)
	g.registerDicts(analysis.dicts)
	g.registerViews(analysis.views)
	g.collect()
	g.emitCrashRuntime(program)
	for _, fn := range program.Functions {
		g.crashString(fn.Name) // module scope, before any function body
	}
	g.header()
	g.emitStructTypes(program)
	g.emitDebugPrologue(program)
	if err := g.declarations(); err != nil {
		return "", err
	}
	g.emitArrayRuntime(analysis.arrays)
	g.emitDictRuntime(analysis.dicts)
	g.emitViewSupport(analysis.views)
	for _, fn := range program.Functions {
		if fn.External {
			continue
		}
		if err := g.function(fn); err != nil {
			return "", err
		}
	}
	g.emit("define i32 @main() {")
	g.markLabel("entry")
	g.emit("call void @ahoy_setup_signal_handlers()")
	mainResult := "void"
	if program.Main.Result != TypeVoid {
		mainResult = llvmMustType(program.Main.Result)
	}
	if mainResult == "void" {
		g.emit("call void @%s()", g.funcNames[program.Main.Name])
	} else {
		g.emit("call %s @%s()", mainResult, g.funcNames[program.Main.Name])
	}
	g.emit("ret i32 0")
	g.emit("}")
	g.emitDebugEpilogue()
	return g.out.String(), nil
}

type llvmVar struct {
	name   string
	typ    Type
	direct bool // function parameter: an SSA value, not an alloca pointer
}

type llvmLoop struct {
	breakLabel    string
	continueLabel string
}

type llvmGen struct {
	out             strings.Builder
	program         *Program
	nextTemp        int
	nextLabel       int
	nextString      int
	strings         map[string]string // raw string -> global name
	formats         map[string]string // printf format text -> global name
	funcNames       map[string]string
	funcResult      map[string]Type
	funcParams      map[string][]Type
	tupleTypes      map[Type]string
	arrayTypes      map[Type]string
	structTypes     map[string]string
	dictTypes       map[Type]string
	viewTypes       map[Type]string
	sret            string
	sretType        Type
	deferStmt       *Stmt
	deferEmitted    bool
	vars            []map[string]llvmVar
	loops           []llvmLoop
	currentResult   Type
	defers          []Stmt
	inDefers        bool
	term            bool // current block already has a terminator
	nextMeta        int
	dbgScope        int
	dbgLoc          int
	dbgLocations    map[Position]int
	debugMeta       []string
	branchLabels    []struct{ then, otherwise string }
	crashStrings    map[string]string
	crashFileGlobal string
	crashFuncGlobal string
	currentFunc     string
}

func (g *llvmGen) emit(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	if g.dbgLoc > 0 && !strings.HasSuffix(line, ":") && line != "}" &&
		!strings.HasPrefix(line, "define ") && !strings.HasPrefix(line, "declare ") &&
		!strings.HasPrefix(line, "!") {
		line += fmt.Sprintf(", !dbg !%d", g.dbgLoc)
	}
	g.out.WriteString(line)
	g.out.WriteByte('\n')
}

func (g *llvmGen) unsupported(pos Position, what string) error {
	return &Error{Pos: pos, Msg: fmt.Sprintf("LLVM IR backend does not support %s", what)}
}

func (g *llvmGen) temp(prefix string) string {
	g.nextTemp++
	return fmt.Sprintf("%%%s%d", prefix, g.nextTemp)
}

func (g *llvmGen) label(prefix string) string {
	g.nextLabel++
	return fmt.Sprintf("%s%d", prefix, g.nextLabel)
}

func (g *llvmGen) markLabel(name string) {
	g.emit("%s:", name)
	g.term = false
}

func (g *llvmGen) br(target string) {
	g.emit("br label %%%s", target)
	g.term = true
}

func (g *llvmGen) brCond(cond, yes, no string) {
	g.emit("br i1 %s, label %%%s, label %%%s", cond, yes, no)
	g.term = true
}

func (g *llvmGen) pushScope() {
	g.vars = append(g.vars, map[string]llvmVar{})
}

func (g *llvmGen) popScope() {
	g.vars = g.vars[:len(g.vars)-1]
}

func (g *llvmGen) bind(name string, v llvmVar) {
	g.vars[len(g.vars)-1][name] = v
}

func (g *llvmGen) lookup(name string) (llvmVar, bool) {
	for i := len(g.vars) - 1; i >= 0; i-- {
		if v, ok := g.vars[i][name]; ok {
			return v, true
		}
	}
	return llvmVar{}, false
}

// collect walks the whole program once so every string global can be emitted
// at module scope before function definitions.
func (g *llvmGen) collect() {
	var walkExpr func(*Expr)
	walkExpr = func(e *Expr) {
		if e == nil {
			return
		}
		if e.Kind == ExprLiteral && e.Type == TypeString {
			if _, ok := g.strings[e.Value]; !ok {
				g.strings[e.Value] = ""
			}
		}
		if _, ok := g.formats["\n"]; !ok {
			g.formats["\n"] = ""
		}
		if e.Kind == ExprCall && (e.Value == "print" || e.Value == "ahoy") && len(e.Args) > 0 {
			parts := make([]string, 0, len(e.Args))
			for _, arg := range e.Args {
				parts = append(parts, printfSpec(arg.Type))
			}
			text := strings.Join(parts, " ") + "\n"
			if _, ok := g.formats[text]; !ok {
				g.formats[text] = ""
			}
		}
		for _, arg := range e.Args {
			walkExpr(arg)
		}
	}
	var walkStmts func([]Stmt)
	walkStmts = func(list []Stmt) {
		for i := range list {
			s := &list[i]
			walkExpr(s.Expr)
			walkExpr(s.Index)
			walkExpr(s.Base)
			walkExpr(s.End)
			for _, result := range s.Results {
				walkExpr(result)
			}
			for i := range s.Cases {
				for _, value := range s.Cases[i].Values {
					walkExpr(value)
				}
				walkStmts(s.Cases[i].Body)
			}
			walkStmts(s.Body)
			walkStmts(s.Else)
		}
	}
	for _, fn := range g.program.Functions {
		for _, param := range fn.Params {
			walkExpr(param.Default)
		}
		walkStmts(fn.Body)
		walkStmts(fn.Defers)
	}
	for _, lambda := range g.program.Lambdas {
		walkExpr(lambda.Body)
	}
	for _, sw := range g.program.SwitchExprs {
		for _, captured := range sw.Captured {
			walkExpr(captured.Default)
		}
		for i := range sw.Cases {
			for _, value := range sw.Cases[i].Values {
				walkExpr(value)
			}
			walkExpr(sw.Cases[i].Body)
		}
	}
	for _, global := range g.program.Globals {
		walkExpr(global.Init)
	}
	for _, static := range g.program.Statics {
		walkExpr(static.Init)
	}
	for _, def := range g.program.Structs {
		for _, field := range def.Fields {
			walkExpr(field.Default)
		}
	}
}

func printfSpec(t Type) string {
	switch {
	case t.IsFloat():
		return "%.6g"
	case t == TypeString:
		return "%s"
	case t == TypeI64 || t == TypeU64:
		return "%lld"
	default:
		return "%d"
	}
}

func llvmEscape(value string) string {
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch c {
		case '"':
			b.WriteString("\\22")
		case '\\':
			b.WriteString("\\5C")
		case '\n':
			b.WriteString("\\0A")
		case '\r':
			b.WriteString("\\0D")
		case '\t':
			b.WriteString("\\09")
		default:
			if c >= 0x20 && c <= 0x7e {
				b.WriteByte(c)
			} else {
				fmt.Fprintf(&b, "\\%02X", c)
			}
		}
	}
	return b.String()
}

func llvmGlobalText(name, text string) string {
	body := llvmEscape(text) + "\\00"
	return fmt.Sprintf("@%s = private unnamed_addr constant [%d x i8] c\"%s\", align 1",
		name, len(text)+1, body)
}

func (g *llvmGen) header() {
	g.emit("; Generated by Ahoy typed-IR backend (LLVM IR). Do not edit.")
	values := make([]string, 0, len(g.strings))
	for value := range g.strings {
		values = append(values, value)
	}
	sort.Strings(values)
	for _, value := range values {
		g.nextString++
		g.strings[value] = fmt.Sprintf("str%d", g.nextString)
		g.emit("%s", llvmGlobalText(g.strings[value], value))
	}
	g.emit("%s", llvmGlobalText("fmt_i32", "%d\n"))
	g.emit("%s", llvmGlobalText("fmt_i64", "%lld\n"))
	g.emit("%s", llvmGlobalText("fmt_f64", "%.6g\n"))
	g.emit("%s", llvmGlobalText("fmt_str", "%s\n"))
	g.emit("%s", llvmGlobalText("fmt_bool", "%d\n"))
	formatTexts := make([]string, 0, len(g.formats))
	for text := range g.formats {
		formatTexts = append(formatTexts, text)
	}
	sort.Strings(formatTexts)
	for _, text := range formatTexts {
		g.nextString++
		name := fmt.Sprintf("printf%d", g.nextString)
		g.formats[text] = name
		g.emit("%s", llvmGlobalText(name, text))
	}
	g.emit("declare i32 @printf(ptr, ...)")
	g.emit("declare i32 @strcmp(ptr, ptr)")
	tuples := make([]Type, 0, len(g.tupleTypes))
	for typ := range g.tupleTypes {
		tuples = append(tuples, typ)
	}
	sort.Slice(tuples, func(i, j int) bool { return string(tuples[i]) < string(tuples[j]) })
	for _, typ := range tuples {
		parts := typ.TupleParts()
		fields := make([]string, 0, len(parts))
		for _, part := range parts {
			lt, err := llvmType(part)
			if err != nil {
				continue
			}
			fields = append(fields, lt)
		}
		g.emit("%%%s = type { %s }", g.tupleTypes[typ], strings.Join(fields, ", "))
	}
	g.emit("")
}

func llvmType(t Type) (string, error) {
	switch t {
	case TypeVoid:
		return "void", nil
	case TypeInt, TypeI32, TypeU32:
		return "i32", nil
	case TypeI8, TypeU8, TypeChar:
		return "i8", nil
	case TypeI16, TypeU16:
		return "i16", nil
	case TypeI64, TypeU64:
		return "i64", nil
	case TypeBool:
		return "i1", nil
	case TypeFloat, TypeDouble, TypeF64:
		return "double", nil
	case TypeF32:
		return "float", nil
	case TypeString:
		return "ptr", nil
	default:
		if t.IsArray() || t.IsBuffer() || t.IsView() {
			return "ptr", nil
		}
		if t.IsStruct() {
			return "%" + structLLVMName(t.StructName()), nil
		}
		if t.IsDict() {
			return "ptr", nil
		}
		return "", fmt.Errorf("LLVM IR backend does not support type %s", t)
	}
}

func llvmAlign(t Type) int {
	switch t {
	case TypeI8, TypeU8, TypeChar, TypeBool:
		return 1
	case TypeI16, TypeU16:
		return 2
	case TypeI64, TypeU64, TypeFloat, TypeDouble, TypeF64:
		return 8
	default:
		return 4
	}
}

// convert inserts the LLVM cast corresponding to Ahoy's implicit numeric and
// boolean conversions (the IR verifier permits these between compatible
// scalar types).
func (g *llvmGen) convert(value string, from, to Type) (string, error) {
	if from == to || from == TypeVoid || to == TypeVoid {
		return value, nil
	}
	fromLT, err := llvmType(from)
	if err != nil {
		return value, nil
	}
	toLT, err := llvmType(to)
	if err != nil || fromLT == toLT {
		return value, nil
	}
	out := g.temp("cast")
	switch {
	case from == TypeBool && to.IsInteger():
		g.emit("%s = zext i1 %s to %s", out, value, toLT)
	case from.IsInteger() && to == TypeBool:
		g.emit("%s = icmp ne %s %s, 0", out, fromLT, value)
	case from.IsInteger() && to.IsInteger():
		if intBits(from) < intBits(to) {
			op := "sext"
			if isUnsigned(from) || from == TypeChar {
				op = "zext"
			}
			g.emit("%s = %s %s %s to %s", out, op, fromLT, value, toLT)
		} else {
			g.emit("%s = trunc %s %s to %s", out, fromLT, value, toLT)
		}
	case from.IsInteger() && to.IsFloat():
		op := "sitofp"
		if isUnsigned(from) {
			op = "uitofp"
		}
		g.emit("%s = %s %s %s to %s", out, op, fromLT, value, toLT)
	case from.IsFloat() && to.IsInteger():
		op := "fptosi"
		if isUnsigned(to) {
			op = "fptoui"
		}
		g.emit("%s = %s %s %s to %s", out, op, fromLT, value, toLT)
	case from.IsFloat() && to.IsFloat():
		op := "fpext"
		if from != TypeF32 && to == TypeF32 {
			op = "fptrunc"
		}
		g.emit("%s = %s %s %s to %s", out, op, fromLT, value, toLT)
	default:
		return value, nil
	}
	return out, nil
}

func llvmZero(t Type) string {
	switch {
	case t == TypeBool:
		return "0"
	case t.IsFloat():
		return "0.0"
	case t == TypeString:
		return "null"
	default:
		return "0"
	}
}

func (g *llvmGen) declarations() error {
	for _, fn := range g.program.Functions {
		if !fn.External {
			continue
		}
		result, err := llvmType(fn.Result)
		if err != nil {
			return &Error{Pos: fn.Position, Msg: err.Error()}
		}
		params := make([]string, 0, len(fn.Params))
		for i, param := range fn.Params {
			lt, err := llvmType(param.Type)
			if err != nil {
				return &Error{Pos: param.Position, Msg: err.Error()}
			}
			params = append(params, fmt.Sprintf("%s %%p%d", lt, i))
		}
		g.emit("declare %s @%s(%s)", result, g.funcNames[fn.Name], strings.Join(params, ", "))
	}
	g.emit("")
	return nil
}

func (g *llvmGen) function(fn *Function) error {
	isTuple := fn.Result.IsTuple()
	result := "void"
	if !isTuple {
		var err error
		result, err = llvmType(fn.Result)
		if err != nil {
			return &Error{Pos: fn.Position, Msg: err.Error()}
		}
	}
	g.sret = ""
	g.sretType = fn.Result
	params := make([]string, 0, len(fn.Params)+1)
	if isTuple {
		g.sret = "sret"
		params = append(params, "%"+g.tupleTypes[fn.Result]+"* %sret")
	}
	g.currentResult = fn.Result
	g.currentFunc = fn.Name
	g.defers = fn.Defers
	g.dbgLoc = 0
	g.branchLabels = nil
	g.newDebugScope(fn)
	g.deferStmt = firstReturnStmt(fn.Body)
	g.deferEmitted = false
	g.pushScope()
	for i, param := range fn.Params {
		lt, err := llvmType(param.Type)
		if err != nil {
			return &Error{Pos: param.Position, Msg: err.Error()}
		}
		params = append(params, fmt.Sprintf("%s %%p%d", lt, i))
		g.bind(param.Name, llvmVar{name: fmt.Sprintf("p%d", i), typ: param.Type, direct: true})
	}
	g.emit("define %s @%s(%s) {", result, g.funcNames[fn.Name], strings.Join(params, ", "))
	g.markLabel("entry")
	if err := g.stmts(fn.Body); err != nil {
		return err
	}
	if !g.term {
		if !g.deferEmitted {
			if err := g.emitDefers(); err != nil {
				return err
			}
		}
		if fn.Result == TypeVoid || isTuple {
			g.emit("ret void")
		} else {
			g.emit("ret %s %s", result, llvmZero(fn.Result))
		}
	}
	g.emit("}")
	g.popScope()
	return nil
}

// firstReturnStmt finds the first explicit return in source order. Legacy
// parity runs defers there (or at the tail when there is no return), not on
// every exit path.
func firstReturnStmt(list []Stmt) *Stmt {
	for i := range list {
		s := &list[i]
		if s.Kind == StmtReturn {
			return s
		}
		for _, nested := range [][]Stmt{s.Body, s.Else} {
			if found := firstReturnStmt(nested); found != nil {
				return found
			}
		}
		for i := range s.Cases {
			if found := firstReturnStmt(s.Cases[i].Body); found != nil {
				return found
			}
		}
	}
	return nil
}

// emitDefers inlines the function's deferred statements at an exit path.
// Nested returns inside a defer would recurse, so they are rejected.
func (g *llvmGen) emitDefers() error {
	if g.inDefers || len(g.defers) == 0 {
		return nil
	}
	g.inDefers = true
	err := g.stmts(g.defers)
	g.inDefers = false
	return err
}

func (g *llvmGen) stmts(list []Stmt) error {
	for i := range list {
		g.setDebug(list[i].Position)
		if err := g.stmt(&list[i]); err != nil {
			return err
		}
	}
	return nil
}

func (g *llvmGen) alloca(name string, typ Type) (string, error) {
	lt, err := llvmType(typ)
	if err != nil {
		return "", err
	}
	local := sanitizeIdent(name)
	if local == "" {
		local = "v"
	}
	local = g.temp(local)[1:]
	g.emit("%s = alloca %s, align %d", "%"+local, lt, llvmAlign(typ))
	return local, nil
}

func (g *llvmGen) store(local string, typ Type, value string) {
	lt, _ := llvmType(typ)
	g.emit("store %s %s, ptr %%%s, align %d", lt, value, local, llvmAlign(typ))
}

func (g *llvmGen) load(v llvmVar) string {
	lt, _ := llvmType(v.typ)
	out := g.temp("v")
	g.emit("%s = load %s, ptr %%%s, align %d", out, lt, v.name, llvmAlign(v.typ))
	return out
}

func (g *llvmGen) stmt(s *Stmt) error {
	switch s.Kind {
	case StmtDecl:
		local, err := g.alloca(s.Name, s.Type)
		if err != nil {
			return &Error{Pos: s.Position, Msg: err.Error()}
		}
		g.bind(s.Name, llvmVar{name: local, typ: s.Type})
		if s.Expr != nil {
			value, err := g.expr(s.Expr)
			if err != nil {
				return err
			}
			value, err = g.convert(value, s.Expr.Type, s.Type)
			if err != nil {
				return err
			}
			g.store(local, s.Type, value)
		} else if s.Type.IsStruct() {
			lt := llvmMustType(s.Type)
			g.emit("store %s zeroinitializer, ptr %s, align 8", lt, local)
		}
		return nil
	case StmtAssign:
		if s.Index != nil {
			base, ok := g.lookup(s.Name)
			if !ok {
				return &Error{Pos: s.Position, Msg: fmt.Sprintf("LLVM backend: unknown container %q", s.Name)}
			}
			if base.typ.IsDict() {
				name := g.dictTypes[base.typ]
				dictValue, err := g.expr(&Expr{Kind: ExprVar, Type: base.typ, Value: s.Name, Position: s.Position})
				if err != nil {
					return err
				}
				key, err := g.expr(s.Index)
				if err != nil {
					return err
				}
				value, err := g.expr(s.Expr)
				if err != nil {
					return err
				}
				lt, _ := llvmType(s.Expr.Type)
				g.emit("call void @%s_set(ptr %s, ptr %s, %s %s)", name, dictValue, key, lt, value)
				return nil
			}
			name := ""
			if base.typ.IsView() {
				name = g.viewTypes[base.typ]
			} else {
				name = g.arrayTypes[g.arrayRuntimeType(base.typ)]
			}
			if name == "" {
				return g.unsupported(s.Position, "array element assignment")
			}
			arrayValue, err := g.expr(&Expr{Kind: ExprVar, Type: base.typ, Value: s.Name, Position: s.Position})
			if err != nil {
				return err
			}
			index, err := g.expr(s.Index)
			if err != nil {
				return err
			}
			value, err := g.expr(s.Expr)
			if err != nil {
				return err
			}
			lt, _ := llvmType(s.Expr.Type)
			index = g.index64(index, s.Index.Type)
			g.emit("call void @%s_set(ptr %s, i64 %s, %s %s)", name, arrayValue, index, lt, value)
			return nil
		}
		if s.Member != "" {
			return g.memberAssign(s)
		}
		if s.Lvalue {
			return g.unsupported(s.Position, "lvalue assignments")
		}
		v, ok := g.lookup(s.Name)
		if !ok {
			return &Error{Pos: s.Position, Msg: fmt.Sprintf("LLVM backend: unknown assignment target %q", s.Name)}
		}
		value, err := g.expr(s.Expr)
		if err != nil {
			return err
		}
		value, err = g.convert(value, s.Expr.Type, v.typ)
		if err != nil {
			return err
		}
		g.store(v.name, v.typ, value)
		return nil
	case StmtExpr:
		if s.Expr == nil {
			return nil
		}
		_, err := g.expr(s.Expr)
		return err
	case StmtReturn:
		if len(s.Results) > 0 {
			if g.sret == "" {
				return g.unsupported(s.Position, "multiple return values")
			}
			if s == g.deferStmt && !g.deferEmitted {
				if err := g.emitDefers(); err != nil {
					return err
				}
				g.deferEmitted = true
			}
			parts := g.currentResult.TupleParts()
			for i, result := range s.Results {
				value, err := g.expr(result)
				if err != nil {
					return err
				}
				if i < len(parts) {
					value, err = g.convert(value, result.Type, parts[i])
					if err != nil {
						return err
					}
				}
				ptr := g.temp("field")
				g.emit("%s = getelementptr %%%s, %%%s* %%sret, i32 0, i32 %d",
					ptr, g.tupleTypes[g.currentResult], g.tupleTypes[g.currentResult], i)
				g.emit("store %s %s, %s* %s", llvmMustType(parts[i]), value, llvmMustType(parts[i]), ptr)
			}
			g.emit("ret void")
			g.term = true
			return nil
		}
		if s == g.deferStmt && !g.deferEmitted {
			if err := g.emitDefers(); err != nil {
				return err
			}
			g.deferEmitted = true
		}
		if s.Expr == nil {
			g.emit("ret void")
		} else {
			value, err := g.expr(s.Expr)
			if err != nil {
				return err
			}
			value, err = g.convert(value, s.Expr.Type, g.currentResult)
			if err != nil {
				return err
			}
			lt := llvmMustType(g.currentResult)
			g.emit("ret %s %s", lt, value)
		}
		g.term = true
		return nil
	case StmtBlock:
		g.pushScope()
		err := g.stmts(s.Body)
		g.popScope()
		return err
	case StmtIf:
		cond, err := g.asI1(s.Expr)
		if err != nil {
			return err
		}
		thenLabel, elseLabel, merge := g.label("then"), g.label("else"), g.label("ifend")
		g.brCond(cond, thenLabel, elseLabel)
		g.branchLabels = append(g.branchLabels, struct{ then, otherwise string }{thenLabel, elseLabel})
		g.markLabel(thenLabel)
		g.pushScope()
		if err := g.stmts(s.Body); err != nil {
			return err
		}
		g.popScope()
		if !g.term {
			g.br(merge)
		}
		g.markLabel(elseLabel)
		g.pushScope()
		if err := g.stmts(s.Else); err != nil {
			return err
		}
		g.popScope()
		if !g.term {
			g.br(merge)
		}
		g.markLabel(merge)
		return nil
	case StmtWhile:
		condLabel, bodyLabel, merge := g.label("whilecond"), g.label("whilebody"), g.label("whileend")
		g.br(condLabel)
		g.markLabel(condLabel)
		cond, err := g.asI1(s.Expr)
		if err != nil {
			return err
		}
		g.brCond(cond, bodyLabel, merge)
		g.markLabel(bodyLabel)
		g.loops = append(g.loops, llvmLoop{breakLabel: merge, continueLabel: condLabel})
		g.pushScope()
		err = g.stmts(s.Body)
		g.popScope()
		g.loops = g.loops[:len(g.loops)-1]
		if err != nil {
			return err
		}
		if !g.term {
			g.br(condLabel)
		}
		g.markLabel(merge)
		return nil
	case StmtForRange:
		return g.forRange(s)
	case StmtForIn:
		return g.forIn(s)
	case StmtBreak, StmtContinue:
		if len(g.loops) == 0 {
			return g.unsupported(s.Position, "loop control outside a loop")
		}
		loop := g.loops[len(g.loops)-1]
		if s.Kind == StmtBreak {
			g.br(loop.breakLabel)
		} else {
			g.br(loop.continueLabel)
		}
		return nil
	case StmtSwitch:
		return g.switchStmt(s)
	case StmtPhi:
		if len(s.Incoming) != 2 || len(g.branchLabels) == 0 {
			return g.unsupported(s.Position, "phi node without branch labels")
		}
		labels := g.branchLabels[len(g.branchLabels)-1]
		first, err := g.expr(s.Incoming[0].Value)
		if err != nil {
			return err
		}
		second, err := g.expr(s.Incoming[1].Value)
		if err != nil {
			return err
		}
		lt, _ := llvmType(s.Type)
		out := g.temp("phi")
		g.emit("%s = phi %s [ %s, %%%s ], [ %s, %%%s ]", out, lt, first, labels.then, second, labels.otherwise)
		g.bind(s.Name, llvmVar{name: strings.TrimPrefix(out, "%"), typ: s.Type, direct: true})
		return nil
	case StmtDefer:
		// Defer registrations are stored in Function.Defers and emitted at
		// each exit path by emitDefers.
		return nil
	case StmtTupleAssign:
		tuplePtr, err := g.expr(s.Expr)
		if err != nil {
			return err
		}
		tupleName := g.tupleTypes[s.Expr.Type]
		parts := s.Expr.Type.TupleParts()
		for i, target := range s.Targets {
			v, ok := g.lookup(target)
			if !ok {
				return &Error{Pos: s.Position, Msg: fmt.Sprintf("LLVM backend: unknown tuple target %q", target)}
			}
			field := g.temp("field")
			g.emit("%s = getelementptr %%%s, %%%s* %s, i32 0, i32 %d", field, tupleName, tupleName, tuplePtr, i)
			value := g.temp("v")
			lt := llvmMustType(parts[i])
			g.emit("%s = load %s, %s* %s", value, lt, lt, field)
			value, err = g.convert(value, parts[i], v.typ)
			if err != nil {
				return err
			}
			g.store(v.name, v.typ, value)
		}
		return nil
	case StmtJoin, StmtForInDict:
		return g.unsupported(s.Position, fmt.Sprintf("statement kind %d", s.Kind))
	default:
		return g.unsupported(s.Position, fmt.Sprintf("statement kind %d", s.Kind))
	}
}

func (g *llvmGen) elemLLVMType(t Type) string {
	lt, _ := llvmType(t.Element())
	return lt
}

// index64 converts an Ahoy index expression to the pointer-sized index used
// by the array/view runtime helpers. The language `int` stays 32-bit for C
// ABI compatibility; internal counts and indices are i64 on 64-bit targets.
func (g *llvmGen) index64(v string, t Type) string {
	switch t {
	case TypeInt, TypeI8, TypeI16, TypeI32, TypeU8, TypeU16, TypeU32, TypeChar, TypeBool:
		out := g.temp("idx64")
		g.emit("%s = sext %s %s to i64", out, llvmIntType(t), v)
		return out
	}
	return v
}

func llvmIntType(t Type) string {
	if lt, err := llvmType(t); err == nil {
		return lt
	}
	return "i32"
}

// len32 narrows a pointer-sized helper result back to the IR's int type.
func (g *llvmGen) len32(v string) string {
	out := g.temp("len32")
	g.emit("%s = trunc i64 %s to i32", out, v)
	return out
}

func (g *llvmGen) predicate(e *Expr) (string, error) {
	if e.Value != "all" && e.Value != "any" && e.Value != "count_if" &&
		e.Value != "filter" && e.Value != "find" {
		return "", g.unsupported(e.Position, "predicate "+e.Value)
	}
	arr := e.Args[0]
	name := g.arrayTypes[g.arrayRuntimeType(arr.Type)]
	if name == "" || len(e.Args) != 2 {
		return "", g.unsupported(e.Position, "predicate array")
	}
	base, err := g.expr(arr)
	if err != nil {
		return "", err
	}
	length := g.temp("plen")
	g.emit("%s = call i64 @%s_len(ptr %s)", length, name, base)
	idx := g.temp("pidx")
	g.emit("%s = alloca i64, align 8", idx)
	g.emit("store i64 0, ptr %s, align 8", idx)
	arrayStruct := ""
	if e.Value == "filter" {
		arrayStruct = g.arrayTypes[g.arrayRuntimeType(arr.Type)]
	}
	accType := "i1"
	initial := "true"
	if e.Value == "any" {
		initial = "false"
	}
	if e.Value == "count_if" {
		accType, initial = "i32", "0"
	}
	if e.Value == "filter" {
		accType, initial = "ptr", "null"
	}
	found := ""
	if e.Value == "find" {
		accType, initial = g.elemLLVMType(arr.Type), "zeroinitializer"
		found = g.temp("pfound")
		g.emit("%s = alloca i1, align 1", found)
		g.emit("store i1 false, ptr %s, align 1", found)
	}
	acc := g.temp("pacc")
	g.emit("%s = alloca %s, align 8", acc, accType)
	if e.Value == "filter" {
		initVal := g.temp("pfiltered")
		g.emit("%s = call ptr @%s_new(i64 0)", initVal, arrayStruct)
		g.emit("store ptr %s, ptr %s, align 8", initVal, acc)
	} else {
		g.emit("store %s %s, ptr %s, align 4", accType, initial, acc)
	}

	condLabel, bodyLabel, endLabel := g.label("predcond"), g.label("predbody"), g.label("predend")
	g.br(condLabel)
	g.markLabel(condLabel)
	cur := g.temp("pcur")
	g.emit("%s = load i64, ptr %s, align 8", cur, idx)
	cmp := g.temp("pcmp")
	g.emit("%s = icmp slt i64 %s, %s", cmp, cur, length)
	g.brCond(cmp, bodyLabel, endLabel)
	g.markLabel(bodyLabel)
	elemType, _ := llvmType(arr.Type.Element())
	elem := g.temp("pelem")
	g.emit("%s = call %s @%s_get(ptr %s, i64 %s)", elem, elemType, name, base, cur)
	g.bind(e.Param, llvmVar{name: strings.TrimPrefix(elem, "%"), typ: arr.Type.Element(), direct: true})
	test, err := g.expr(e.Args[1])
	if err != nil {
		return "", err
	}
	switch e.Value {
	case "filter", "find":
		take := g.label("ptake")
		skip := g.label("pskip")
		g.brCond(test, take, skip)
		g.markLabel(take)
		if e.Value == "filter" {
			filtered := g.temp("pfiltered")
			g.emit("%s = load ptr, ptr %s, align 8", filtered, acc)
			g.emit("call void @%s_push(ptr %s, %s %s)", arrayStruct, filtered, elemType, elem)
		} else {
			// find returns the first match; keep the stored value once found.
			already := g.temp("palready")
			g.emit("%s = load i1, ptr %s, align 1", already, found)
			store := g.label("pstore")
			g.brCond(already, skip, store)
			g.markLabel(store)
			g.emit("store %s %s, ptr %s, align 4", accType, elem, acc)
			g.emit("store i1 true, ptr %s, align 1", found)
		}
		g.br(skip)
		g.markLabel(skip)
	default:
		old := g.temp("pold")
		g.emit("%s = load %s, ptr %s, align 4", old, accType, acc)
		next := g.temp("pnext")
		switch e.Value {
		case "all":
			g.emit("%s = and i1 %s, %s", next, old, test)
		case "any":
			g.emit("%s = or i1 %s, %s", next, old, test)
		case "count_if":
			ext := g.temp("pext")
			g.emit("%s = zext i1 %s to i32", ext, test)
			g.emit("%s = add i32 %s, %s", next, old, ext)
		}
		g.emit("store %s %s, ptr %s, align 4", accType, next, acc)
	}
	step := g.temp("pstep")
	g.emit("%s = add i64 %s, 1", step, cur)
	g.emit("store i64 %s, ptr %s, align 8", step, idx)
	g.br(condLabel)
	g.markLabel(endLabel)
	out := g.temp("presult")
	align := 4
	if accType == "ptr" {
		align = 8
	}
	g.emit("%s = load %s, ptr %s, align %d", out, accType, acc, align)
	return out, nil
}

func (g *llvmGen) forIn(s *Stmt) error {
	if !s.Expr.Type.IsArray() {
		return g.unsupported(s.Position, "iteration over "+string(s.Expr.Type))
	}
	name := g.arrayTypes[g.arrayRuntimeType(s.Expr.Type)]
	if name == "" {
		return g.unsupported(s.Position, "array iteration")
	}
	array, err := g.expr(s.Expr)
	if err != nil {
		return err
	}
	lenVal := g.temp("len")
	g.emit("%s = call i64 @%s_len(ptr %s)", lenVal, name, array)
	index := g.temp("idx")
	g.emit("%s = alloca i64, align 8", index)
	g.emit("store i64 0, ptr %s, align 8", index)
	elemType, _ := llvmType(s.Type)
	item := g.temp("item")
	g.emit("%s = alloca %s, align 8", item, elemType)
	g.bind(s.Name, llvmVar{name: strings.TrimPrefix(item, "%"), typ: s.Type})

	g.emit("br label %%loopcond")
	g.markLabel("loopcond")
	cur := g.temp("cur")
	g.emit("%s = load i64, ptr %s, align 8", cur, index)
	cmp := g.temp("cmp")
	g.emit("%s = icmp slt i64 %s, %s", cmp, cur, lenVal)
	g.brCond(cmp, "loopbody", "loopend")
	g.markLabel("loopbody")
	g.loops = append(g.loops, llvmLoop{breakLabel: "loopend", continueLabel: "loopinc"})
	g.pushScope()
	value := g.temp("value")
	g.emit("%s = call %s @%s_get(ptr %s, i64 %s)", value, elemType, name, array, cur)
	g.emit("store %s %s, ptr %s, align 8", elemType, value, item)
	if err := g.stmts(s.Body); err != nil {
		return err
	}
	g.popScope()
	g.loops = g.loops[:len(g.loops)-1]
	if !g.term {
		g.br("loopinc")
	}
	g.markLabel("loopinc")
	next := g.temp("next")
	g.emit("%s = add i64 %s, 1", next, cur)
	g.emit("store i64 %s, ptr %s, align 8", next, index)
	g.br("loopcond")
	g.markLabel("loopend")
	return nil
}

func (g *llvmGen) forRange(s *Stmt) error {
	if s.Step != nil {
		return g.unsupported(s.Position, "stepped range loop (llvm backend)")
	}
	lt, err := llvmType(s.Type)
	if err != nil {
		return &Error{Pos: s.Position, Msg: err.Error()}
	}
	local, err := g.alloca(s.Name, s.Type)
	if err != nil {
		return &Error{Pos: s.Position, Msg: err.Error()}
	}
	start, err := g.expr(s.Expr)
	if err != nil {
		return err
	}
	g.store(local, s.Type, start)
	// Snapshot the exclusive upper bound in the preheader. Evaluating `end`
	// inside the condition would re-read it each iteration, so a body that
	// grows the iterated container could extend the loop forever. ForIn
	// already snapshots its length; `loop while` is the dynamic opt-in.
	end, err := g.expr(s.End)
	if err != nil {
		return err
	}
	condLabel, bodyLabel, incLabel, merge := g.label("forcond"), g.label("forbody"), g.label("forinc"), g.label("forend")
	g.br(condLabel)
	g.markLabel(condLabel)
	current := g.load(llvmVar{name: local, typ: s.Type})
	cmp := g.temp("cmp")
	op := "icmp slt"
	if isUnsigned(s.Type) {
		op = "icmp ult"
	} else if s.Type.IsFloat() {
		op = "fcmp olt"
	}
	g.emit("%s = %s %s %s, %s", cmp, op, lt, current, end)
	g.brCond(cmp, bodyLabel, merge)
	g.markLabel(bodyLabel)
	g.loops = append(g.loops, llvmLoop{breakLabel: merge, continueLabel: incLabel})
	g.pushScope()
	g.bind(s.Name, llvmVar{name: local, typ: s.Type})
	err = g.stmts(s.Body)
	g.popScope()
	g.loops = g.loops[:len(g.loops)-1]
	if err != nil {
		return err
	}
	if !g.term {
		g.br(incLabel)
	}
	g.markLabel(incLabel)
	next := g.temp("next")
	one := "1"
	if s.Type.IsFloat() {
		one = "1.0"
	}
	opName := "add"
	if s.Type.IsFloat() {
		opName = "fadd"
	}
	g.emit("%s = %s %s %s, %s", next, opName, lt, current, one)
	g.store(local, s.Type, next)
	g.br(condLabel)
	g.markLabel(merge)
	return nil
}

func (g *llvmGen) switchStmt(s *Stmt) error {
	subject, err := g.expr(s.Expr)
	if err != nil {
		return err
	}
	subType, err := llvmType(s.Expr.Type)
	if err != nil {
		return &Error{Pos: s.Position, Msg: err.Error()}
	}
	merge := g.label("switchend")
	labels := make([]string, len(s.Cases))
	for i := range labels {
		labels[i] = g.label("swcase")
	}
	defaultLabel := merge
	hasDefault := false
	for i, arm := range s.Cases {
		if arm.Default {
			defaultLabel = labels[i]
			hasDefault = true
		}
	}
	// One comparison block per case value gives a deterministic, side-effect
	// preserving evaluation order and handles multiple values per arm.
	valueCount := 0
	for _, arm := range s.Cases {
		if !arm.Default {
			valueCount += len(arm.Values)
		}
	}
	checks := make([]string, valueCount)
	for i := range checks {
		checks[i] = g.label("swcheck")
	}
	start := merge
	if valueCount > 0 {
		start = checks[0]
	} else if hasDefault {
		start = defaultLabel
	}
	g.br(start)
	checkIndex := 0
	for i, arm := range s.Cases {
		if arm.Default {
			continue
		}
		for _, value := range arm.Values {
			g.markLabel(checks[checkIndex])
			v, err := g.expr(value)
			if err != nil {
				return err
			}
			cmp := g.temp("swcmp")
			if value.Type == TypeString {
				g.emit("%s = call i32 @strcmp(ptr %s, ptr %s)", cmp, subject, v)
				g.emit("%s = icmp eq i32 %s, 0", cmp, cmp)
			} else {
				g.emit("%s = icmp eq %s %s, %s", cmp, subType, subject, v)
			}
			nextCheck := merge
			if checkIndex+1 < valueCount {
				nextCheck = checks[checkIndex+1]
			} else if hasDefault {
				nextCheck = defaultLabel
			}
			g.brCond(cmp, labels[i], nextCheck)
			checkIndex++
		}
	}
	for i, arm := range s.Cases {
		g.markLabel(labels[i])
		g.loops = append(g.loops, llvmLoop{breakLabel: merge, continueLabel: merge})
		g.pushScope()
		err := g.stmts(arm.Body)
		g.popScope()
		g.loops = g.loops[:len(g.loops)-1]
		if err != nil {
			return err
		}
		if !g.term {
			g.br(merge)
		}
	}
	g.markLabel(merge)
	return nil
}

func (g *llvmGen) asI1(e *Expr) (string, error) {
	value, err := g.expr(e)
	if err != nil {
		return "", err
	}
	if e.Type == TypeBool {
		return value, nil
	}
	out := g.temp("truth")
	switch {
	case e.Type.IsInteger():
		g.emit("%s = icmp ne %s %s, 0", out, llvmMustType(e.Type), value)
	case e.Type.IsFloat():
		g.emit("%s = fcmp one %s %s, 0.0", out, llvmMustType(e.Type), value)
	case e.Type == TypeString:
		g.emit("%s = icmp ne ptr %s, null", out, value)
	default:
		return "", g.unsupported(e.Position, "condition type "+string(e.Type))
	}
	return out, nil
}

func llvmMustType(t Type) string {
	lt, err := llvmType(t)
	if err != nil {
		return "i32"
	}
	return lt
}

func (g *llvmGen) expr(e *Expr) (string, error) {
	if e == nil {
		return "", &Error{Msg: "LLVM backend received nil expression"}
	}
	switch e.Kind {
	case ExprLiteral:
		return g.literal(e)
	case ExprVar:
		v, ok := g.lookup(e.Value)
		if !ok {
			return "", &Error{Pos: e.Position, Msg: fmt.Sprintf("LLVM backend: unknown variable %q", e.Value)}
		}
		if v.direct {
			return "%" + v.name, nil
		}
		return g.load(v), nil
	case ExprUnary:
		return g.unary(e)
	case ExprBinary:
		return g.binary(e)
	case ExprTernary:
		return g.ternary(e)
	case ExprDictLit:
		name := g.dictTypes[e.Type]
		if name == "" {
			return "", g.unsupported(e.Position, "dict type "+string(e.Type))
		}
		_, value := e.Type.DictParts()
		lt, err := llvmType(value)
		if err != nil {
			return "", err
		}
		out := g.temp("dict")
		g.emit("%s = call ptr @%s_new()", out, name)
		for i := 0; i+1 < len(e.Args); i += 2 {
			key, err := g.expr(e.Args[i])
			if err != nil {
				return "", err
			}
			val, err := g.expr(e.Args[i+1])
			if err != nil {
				return "", err
			}
			g.emit("call void @%s_set(ptr %s, ptr %s, %s %s)", name, out, key, lt, val)
		}
		return out, nil
	case ExprDictIndex:
		name := g.dictTypes[e.Args[0].Type]
		if name == "" {
			return "", g.unsupported(e.Position, "dict index")
		}
		base, err := g.expr(e.Args[0])
		if err != nil {
			return "", err
		}
		key, err := g.expr(e.Args[1])
		if err != nil {
			return "", err
		}
		lt, _ := llvmType(e.Type)
		out := g.temp("dictval")
		g.emit("%s = call %s @%s_get(ptr %s, ptr %s)", out, lt, name, base, key)
		return out, nil
	case ExprDictLen:
		name := g.dictTypes[e.Args[0].Type]
		if name == "" {
			return "", g.unsupported(e.Position, "dict length")
		}
		base, err := g.expr(e.Args[0])
		if err != nil {
			return "", err
		}
		out := g.temp("dictlen")
		g.emit("%s = call i64 @%s_len(ptr %s)", out, name, base)
		return g.len32(out), nil
	case ExprObjectLit:
		return g.objectLiteral(e)
	case ExprMember:
		return g.memberExpr(e)
	case ExprViewNew:
		name := g.viewTypes[e.Type]
		if name == "" || len(e.Args) != 3 {
			return "", g.unsupported(e.Position, "view lowering")
		}
		base, err := g.expr(e.Args[0])
		if err != nil {
			return "", err
		}
		start, err := g.expr(e.Args[1])
		if err != nil {
			return "", err
		}
		end, err := g.expr(e.Args[2])
		if err != nil {
			return "", err
		}
		out := g.temp("view")
		start = g.index64(start, e.Args[1].Type)
		end = g.index64(end, e.Args[2].Type)
		g.emit("%s = call ptr @%s_new(ptr %s, i64 %s, i64 %s)", out, name, base, start, end)
		return out, nil
	case ExprBufferNew:
		arrType := ArrayType(e.Type.Element())
		name := g.arrayTypes[arrType]
		if name == "" {
			return "", g.unsupported(e.Position, "buffer type "+string(e.Type))
		}
		lt, err := llvmType(e.Type.Element())
		if err != nil {
			return "", err
		}
		out := g.temp("buf")
		g.emit("%s = call ptr @%s_new(i64 0)", out, name)
		n := 0
		if e.Args[0].Kind == ExprLiteral {
			n, _ = strconv.Atoi(e.Args[0].Value)
		}
		for i := 0; i < n && i < 256; i++ {
			g.emit("call void @%s_push(ptr %s, %s zeroinitializer)", name, out, lt)
		}
		return out, nil
	case ExprPredicate:
		return g.predicate(e)
	case ExprAny:
		return g.predicate(&Expr{Kind: ExprPredicate, Type: e.Type, Value: "any",
			Param: e.Value, Args: []*Expr{e.Args[0], e.Args[1]}, Position: e.Position})
	case ExprArrayLit:
		name := g.arrayTypes[e.Type]
		if name == "" {
			return "", g.unsupported(e.Position, "array type "+string(e.Type))
		}
		out := g.temp("arr")
		// Start empty and push each element, matching the C11 backend's
		// reference-array semantics.
		g.emit("%s = call ptr @%s_new(i64 0)", out, name)
		lt, _ := llvmType(e.Type.Element())
		for _, arg := range e.Args {
			value, err := g.expr(arg)
			if err != nil {
				return "", err
			}
			g.emit("call void @%s_push(ptr %s, %s %s)", name, out, lt, value)
		}
		return out, nil
	case ExprIndex:
		base, err := g.expr(e.Args[0])
		if err != nil {
			return "", err
		}
		index, err := g.expr(e.Args[1])
		if err != nil {
			return "", err
		}
		name := ""
		if e.Args[0].Type.IsView() {
			name = g.viewTypes[e.Args[0].Type]
		} else {
			name = g.arrayTypes[g.arrayRuntimeType(e.Args[0].Type)]
		}
		if name == "" {
			return "", g.unsupported(e.Position, "array indexing on "+string(e.Args[0].Type))
		}
		lt, _ := llvmType(e.Type)
		index = g.index64(index, e.Args[1].Type)
		out := g.temp("elem")
		g.emit("%s = call %s @%s_get(ptr %s, i64 %s)", out, lt, name, base, index)
		return out, nil
	case ExprLen:
		base, err := g.expr(e.Args[0])
		if err != nil {
			return "", err
		}
		name := ""
		if e.Args[0].Type.IsView() {
			name = g.viewTypes[e.Args[0].Type]
		} else {
			name = g.arrayTypes[g.arrayRuntimeType(e.Args[0].Type)]
		}
		if name == "" {
			return "", g.unsupported(e.Position, "array length")
		}
		out := g.temp("len")
		g.emit("%s = call i64 @%s_len(ptr %s)", out, name, base)
		return g.len32(out), nil
	case ExprCall:
		return g.call(e)
	default:
		return "", g.unsupported(e.Position, fmt.Sprintf("expression kind %d", e.Kind))
	}
}

func (g *llvmGen) literal(e *Expr) (string, error) {
	switch e.Type {
	case TypeBool:
		if e.Value == "true" {
			return "1", nil
		}
		return "0", nil
	case TypeString:
		name, ok := g.strings[e.Value]
		if !ok {
			return "", &Error{Pos: e.Position, Msg: "LLVM backend: missing string constant"}
		}
		return "@" + name, nil
	case TypeChar:
		if len(e.Value) == 0 {
			return "0", nil
		}
		return strconv.Itoa(int(e.Value[0])), nil
	case TypeFloat, TypeDouble, TypeF32, TypeF64:
		f, err := strconv.ParseFloat(e.Value, 64)
		if err != nil {
			return "", &Error{Pos: e.Position, Msg: "LLVM backend: invalid float literal " + e.Value}
		}
		text := strconv.FormatFloat(f, 'g', -1, 64)
		if !strings.ContainsAny(text, ".eE") {
			text += ".0"
		}
		return text, nil
	default:
		if _, err := llvmType(e.Type); err != nil {
			return "", &Error{Pos: e.Position, Msg: err.Error()}
		}
		return e.Value, nil
	}
}

func (g *llvmGen) unary(e *Expr) (string, error) {
	value, err := g.expr(e.Args[0])
	if err != nil {
		return "", err
	}
	lt := llvmMustType(e.Type)
	out := g.temp("u")
	switch e.Value {
	case "not":
		g.emit("%s = xor i1 %s, true", out, value)
	case "+":
		return value, nil
	case "-":
		if e.Type.IsFloat() {
			g.emit("%s = fsub %s 0.0, %s", out, lt, value)
		} else {
			g.emit("%s = sub %s 0, %s", out, lt, value)
		}
	case "!":
		g.emit("%s = xor %s %s, -1", out, lt, value)
	default:
		return "", g.unsupported(e.Position, "unary operator "+e.Value)
	}
	return out, nil
}

func (g *llvmGen) binary(e *Expr) (string, error) {
	left, err := g.expr(e.Args[0])
	if err != nil {
		return "", err
	}
	switch e.Value {
	case "and", "or":
		return g.shortCircuit(e, left)
	}
	right, err := g.expr(e.Args[1])
	if err != nil {
		return "", err
	}
	out := g.temp("b")
	operand := e.Args[0].Type
	lt := llvmMustType(operand)
	if operand == TypeString && (e.Value == "is" || e.Value == "is not" || e.Value == "==" || e.Value == "!=") {
		cmp := g.temp("strcmp")
		g.emit("%s = call i32 @strcmp(ptr %s, ptr %s)", cmp, left, right)
		g.emit("%s = icmp eq i32 %s, 0", out, cmp)
		if e.Value == "is not" || e.Value == "!=" {
			g.emit("%s = xor i1 %s, true", out, out)
		}
		return out, nil
	}
	if e.Type == TypeBool {
		switch e.Value {
		case "is", "==":
			g.emit("%s = icmp eq %s %s, %s", out, lt, left, right)
			return out, nil
		case "is not", "!=":
			g.emit("%s = icmp ne %s %s, %s", out, lt, left, right)
			return out, nil
		}
	}
	switch e.Value {
	case "+", "-", "*", "/", "%", "&", "|", "~", "<<", ">>":
		op, err := llvmArithOp(e.Value, operand)
		if err != nil {
			return "", &Error{Pos: e.Position, Msg: err.Error()}
		}
		resultType := llvmMustType(e.Type)
		g.emit("%s = %s %s %s, %s", out, op, resultType, left, right)
		return out, nil
	case "<", "<=", ">", ">=", "is", "is not", "==", "!=":
		op, err := llvmCompareOp(e.Value, operand)
		if err != nil {
			return "", &Error{Pos: e.Position, Msg: err.Error()}
		}
		g.emit("%s = %s %s %s, %s", out, op, lt, left, right)
		return out, nil
	default:
		return "", g.unsupported(e.Position, "binary operator "+e.Value)
	}
}

func llvmArithOp(op string, t Type) (string, error) {
	if t.IsFloat() {
		switch op {
		case "+":
			return "fadd", nil
		case "-":
			return "fsub", nil
		case "*":
			return "fmul", nil
		case "/":
			return "fdiv", nil
		}
		return "", fmt.Errorf("operator %s needs integer operands", op)
	}
	switch op {
	case "+":
		return "add", nil
	case "-":
		return "sub", nil
	case "*":
		return "mul", nil
	case "/":
		if isUnsigned(t) {
			return "udiv", nil
		}
		return "sdiv", nil
	case "%":
		if isUnsigned(t) {
			return "urem", nil
		}
		return "srem", nil
	case "&":
		return "and", nil
	case "|":
		return "or", nil
	case "~":
		return "xor", nil
	case "<<":
		return "<<", nil
	case ">>":
		if isUnsigned(t) {
			return "lshr", nil
		}
		return "ashr", nil
	}
	return "", fmt.Errorf("unsupported arithmetic operator %s", op)
}

func llvmCompareOp(op string, t Type) (string, error) {
	if t.IsFloat() {
		switch op {
		case "is", "==":
			return "fcmp oeq", nil
		case "is not", "!=":
			return "fcmp one", nil
		case "<":
			return "fcmp olt", nil
		case "<=":
			return "fcmp ole", nil
		case ">":
			return "fcmp ogt", nil
		case ">=":
			return "fcmp oge", nil
		}
		return "", fmt.Errorf("unsupported comparison %s", op)
	}
	signed := !isUnsigned(t)
	switch op {
	case "is", "==":
		return "icmp eq", nil
	case "is not", "!=":
		return "icmp ne", nil
	case "<":
		if signed {
			return "icmp slt", nil
		}
		return "icmp ult", nil
	case "<=":
		if signed {
			return "icmp sle", nil
		}
		return "icmp ule", nil
	case ">":
		if signed {
			return "icmp sgt", nil
		}
		return "icmp ugt", nil
	case ">=":
		if signed {
			return "icmp sge", nil
		}
		return "icmp uge", nil
	}
	return "", fmt.Errorf("unsupported comparison %s", op)
}

func (g *llvmGen) shortCircuit(e *Expr, left string) (string, error) {
	rhsLabel, shortLabel, merge := g.label("scrhs"), g.label("scshort"), g.label("scend")
	if e.Value == "and" {
		g.brCond(left, rhsLabel, shortLabel)
	} else {
		g.brCond(left, shortLabel, rhsLabel)
	}
	g.markLabel(rhsLabel)
	right, err := g.expr(e.Args[1])
	if err != nil {
		return "", err
	}
	g.br(merge)
	g.markLabel(shortLabel)
	g.br(merge)
	g.markLabel(merge)
	out := g.temp("sc")
	shortValue := "false"
	if e.Value == "or" {
		shortValue = "true"
	}
	g.emit("%s = phi i1 [ %s, %%%s ], [ %s, %%%s ]", out, right, rhsLabel, shortValue, shortLabel)
	return out, nil
}

func (g *llvmGen) ternary(e *Expr) (string, error) {
	cond, err := g.asI1(e.Args[0])
	if err != nil {
		return "", err
	}
	thenLabel, elseLabel, merge := g.label("truet"), g.label("false"), g.label("tend")
	g.brCond(cond, thenLabel, elseLabel)
	g.markLabel(thenLabel)
	yes, err := g.expr(e.Args[1])
	if err != nil {
		return "", err
	}
	g.br(merge)
	g.markLabel(elseLabel)
	no, err := g.expr(e.Args[2])
	if err != nil {
		return "", err
	}
	g.br(merge)
	g.markLabel(merge)
	out := g.temp("tern")
	lt := llvmMustType(e.Type)
	g.emit("%s = phi %s [ %s, %%%s ], [ %s, %%%s ]", out, lt, yes, thenLabel, no, elseLabel)
	return out, nil
}

func (g *llvmGen) call(e *Expr) (string, error) {
	if e.Value == "push" && len(e.Args) == 2 && e.Args[0].Type.IsArray() {
		name := g.arrayTypes[g.arrayRuntimeType(e.Args[0].Type)]
		if name == "" {
			return "", g.unsupported(e.Position, "array push")
		}
		base, err := g.expr(e.Args[0])
		if err != nil {
			return "", err
		}
		value, err := g.expr(e.Args[1])
		if err != nil {
			return "", err
		}
		lt, _ := llvmType(e.Args[1].Type)
		g.emit("call void @%s_push(ptr %s, %s %s)", name, base, lt, value)
		return "", nil
	}
	if e.Value == "print" || e.Value == "ahoy" {
		if len(e.Args) == 0 {
			return "", nil
		}
		parts := make([]string, 0, len(e.Args))
		for _, arg := range e.Args {
			if !arg.Type.IsArray() {
				parts = append(parts, printfSpec(arg.Type))
			}
		}
		text := strings.Join(parts, " ") + "\n"
		formatName := g.formats[text]
		if formatName == "" {
			return "", &Error{Pos: e.Position, Msg: "LLVM backend: missing printf format"}
		}
		values := make([]string, 0, len(e.Args))
		for _, arg := range e.Args {
			if arg.Type.IsArray() {
				name := g.arrayTypes[g.arrayRuntimeType(arg.Type)]
				value, err := g.expr(arg)
				if err != nil {
					return "", err
				}
				g.emit("call void @%s_print(ptr %s)", name, value)
				continue
			}
			value, err := g.expr(arg)
			if err != nil {
				return "", err
			}
			lt := "i32"
			switch {
			case arg.Type.IsFloat():
				lt = llvmMustType(arg.Type)
			case arg.Type == TypeString:
				lt = "ptr"
			case arg.Type == TypeI64 || arg.Type == TypeU64:
				lt = "i64"
			case arg.Type == TypeBool:
				extended := g.temp("bool")
				g.emit("%s = zext i1 %s to i32", extended, value)
				value = extended
			case arg.Type.IsInteger() && arg.Type != TypeInt:
				extended := g.temp("ext")
				op := "zext"
				if !isUnsigned(arg.Type) && arg.Type != TypeChar {
					op = "sext"
				}
				g.emit("%s = %s %s %s to i32", extended, op, llvmMustType(arg.Type), value)
				value = extended
			}
			values = append(values, lt+" "+value)
		}
		if len(values) > 0 {
			g.emit("call i32 (ptr, ...) @printf(ptr @%s, %s)", formatName, strings.Join(values, ", "))
		}
		return "", nil
	}
	name, ok := g.funcNames[e.Value]
	if !ok {
		return "", g.unsupported(e.Position, "call to "+e.Value)
	}
	args := make([]string, 0, len(e.Args)+1)
	tupleResult := ""
	tuplePtr := ""
	if e.Type.IsTuple() {
		tupleResult = "%" + g.tupleTypes[e.Type]
		tuplePtr = g.temp("tuple")
		g.emit("%s = alloca %s", tuplePtr, tupleResult)
		args = append(args, tupleResult+"* "+tuplePtr)
	}
	params := g.funcParams[e.Value]
	for i, arg := range e.Args {
		value, err := g.expr(arg)
		if err != nil {
			return "", err
		}
		argType := arg.Type
		if i < len(params) {
			value, err = g.convert(value, arg.Type, params[i])
			if err != nil {
				return "", err
			}
			argType = params[i]
		}
		lt := llvmMustType(argType)
		args = append(args, lt+" "+value)
	}
	if e.Type.IsTuple() || e.Type == TypeVoid {
		g.emit("call void @%s(%s)", name, strings.Join(args, ", "))
		return tuplePtr, nil
	}
	result, _ := llvmType(e.Type)
	out := g.temp("call")
	g.emit("%s = call %s @%s(%s)", out, result, name, strings.Join(args, ", "))
	return out, nil
}
