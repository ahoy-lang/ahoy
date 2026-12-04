package typedir

import (
	"encoding/binary"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// EmitWASM lowers the scalar subset of a verified typed-IR program into a
// WebAssembly binary module. Like the LLVM backend it consumes the same
// lowered, optimized and verified Program; no lowering changes are needed.
//
// Host imports provide printing:
//
//	env.print_i32(i32)   env.print_f64(f64)   env.print_bool(i32)
//
// Unsupported IR constructs fail explicitly with a source position.
func EmitWASM(program *Program) ([]byte, error) {
	if err := program.Verify(); err != nil {
		return nil, err
	}
	LowerPhis(program) // WASM uses locals, not phi nodes.
	g := &wasmGen{
		program:          program,
		funcIndex:        map[string]uint32{},
		funcByName:       map[string]*Function{},
		localIndex:       map[*Stmt]uint32{},
		stringData:       map[string]uint32{},
		locationIndex:    map[wasmLocKey]uint32{},
		nextStringOffset: uint32(len("array bounds violation") + 6),
	}
	// Reserve punctuation strings used by array printing.
	g.stringData["["] = 0
	g.stringData[", "] = 1
	g.stringData["]\n"] = 3
	g.stringData["array bounds violation"] = 5
	g.collectStrings(program)
	analysis := analyzeProgram(program)
	g.registerArrays(analysis.arrays)
	g.registerDicts(analysis.dicts)
	g.registerViews(analysis.views)
	// Function indices include the three imported print helpers.
	for i, fn := range program.Functions {
		if fn.External {
			return nil, &Error{Pos: fn.Position, Msg: "WASM backend does not support external functions"}
		}
		g.funcByName[fn.Name] = fn
		// Five host imports (print_i32/f64/bool/str and ahoy_crash) occupy
		// the first function indices.
		g.funcIndex[fn.Name] = uint32(i + 5)
	}
	g.moduleTypes = append(g.moduleTypes, wasmFuncType{params: []wasmValType{wasmI32}, results: nil})          // print_i32
	g.moduleTypes = append(g.moduleTypes, wasmFuncType{params: []wasmValType{wasmF64}, results: nil})          // print_f64
	g.moduleTypes = append(g.moduleTypes, wasmFuncType{params: []wasmValType{wasmI32}, results: nil})          // print_bool
	g.moduleTypes = append(g.moduleTypes, wasmFuncType{params: []wasmValType{wasmI32, wasmI32}, results: nil}) // print_str(ptr, len)
	g.moduleTypes = append(g.moduleTypes, wasmFuncType{params: []wasmValType{wasmI32, wasmI32}, results: nil}) // ahoy_crash(ptr, len)

	var bodies [][]byte
	for _, fn := range program.Functions {
		body, err := g.function(fn)
		if err != nil {
			return nil, err
		}
		bodies = append(bodies, body)
	}
	if err := g.emitArrayHelpers(); err != nil {
		return nil, err
	}
	if err := g.emitDictHelpers(); err != nil {
		return nil, err
	}
	if err := g.emitViewHelpers(); err != nil {
		return nil, err
	}
	return g.assemble(bodies), nil
}

type wasmValType byte

const (
	wasmI32 wasmValType = 0x7f
	wasmI64 wasmValType = 0x7e
	wasmF32 wasmValType = 0x7d
	wasmF64 wasmValType = 0x7c
)

func wasmType(t Type) (wasmValType, error) {
	switch t {
	case TypeInt, TypeI8, TypeI16, TypeI32, TypeU8, TypeU16, TypeU32, TypeChar, TypeBool:
		return wasmI32, nil
	case TypeI64, TypeU64:
		return wasmI64, nil
	case TypeFloat, TypeDouble, TypeF64:
		return wasmF64, nil
	case TypeF32:
		return wasmF32, nil
	case TypeString:
		return wasmI32, nil // pointer to a length-prefixed string block
	default:
		if t.IsArray() || t.IsStruct() || t.IsDict() || t.IsBuffer() || t.IsView() {
			return wasmI32, nil
		}
		return 0, fmt.Errorf("WASM backend does not support type %s", t)
	}
}

type wasmFuncType struct {
	params  []wasmValType
	results []wasmValType
}

type wasmLoop struct {
	breakDepth    uint32
	continueDepth uint32
}

type wasmGen struct {
	program          *Program
	funcIndex        map[string]uint32
	funcByName       map[string]*Function
	localIndex       map[*Stmt]uint32
	stringData       map[string]uint32 // string literal -> memory offset
	arrayOps         map[Type]map[string]uint32
	arrayTypes       []Type
	bodies           [][]byte
	nextTempLocal    uint32
	localTypes       map[string]Type
	dictOps          map[Type]map[string]uint32
	dictKeys         map[Type][]string
	dictTypes        []Type
	viewOps          map[Type]map[string]uint32
	viewTypes        []Type
	moduleTypes      []wasmFuncType
	funcTypes        []uint32
	loops            []wasmLoop
	locals           []wasmValType
	bindings         []map[string]uint32
	code             []byte
	current          *Function
	returns          bool
	deferStmt        *Stmt
	deferDone        bool
	locations        []wasmLocation
	locationIndex    map[wasmLocKey]uint32
	nextStringOffset uint32
}

func (g *wasmGen) collectStrings(program *Program) {
	add := func(e *Expr) {
		if e != nil && e.Kind == ExprLiteral && e.Type == TypeString {
			g.internString(e.Value)
		}
	}
	var walkExpr func(*Expr)
	walkExpr = func(e *Expr) {
		if e == nil {
			return
		}
		add(e)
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
			for _, r := range s.Results {
				walkExpr(r)
			}
			for i := range s.Cases {
				for _, v := range s.Cases[i].Values {
					walkExpr(v)
				}
				walkStmts(s.Cases[i].Body)
			}
			walkStmts(s.Body)
			walkStmts(s.Else)
		}
	}
	for _, fn := range program.Functions {
		for _, p := range fn.Params {
			walkExpr(p.Default)
		}
		walkStmts(fn.Body)
		walkStmts(fn.Defers)
	}
}

func (g *wasmGen) unsupported(pos Position, what string) error {
	return &Error{Pos: pos, Msg: "WASM backend does not support " + what}
}

func (g *wasmGen) op(opcodes ...byte) { g.code = append(g.code, opcodes...) }

func (g *wasmGen) u32(v uint32) {
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			g.code = append(g.code, b|0x80)
		} else {
			g.code = append(g.code, b)
			return
		}
	}
}

func (g *wasmGen) i32(v int32) {
	for {
		b := byte(v) & 0x7f
		sign := b&0x40 != 0
		v >>= 7
		if (v == 0 && !sign) || (v == -1 && sign) {
			g.code = append(g.code, b)
			return
		}
		g.code = append(g.code, b|0x80)
	}
}

func (g *wasmGen) i64(v int64) {
	for {
		b := byte(v) & 0x7f
		sign := b&0x40 != 0
		v >>= 7
		if (v == 0 && !sign) || (v == -1 && sign) {
			g.code = append(g.code, b)
			return
		}
		g.code = append(g.code, b|0x80)
	}
}

func (g *wasmGen) f64(v float64) {
	var tmp [8]byte
	binary.LittleEndian.PutUint64(tmp[:], math.Float64bits(v))
	g.code = append(g.code, tmp[:]...)
}

func encodeI32(v int32) []byte {
	var out []byte
	for {
		b := byte(v) & 0x7f
		sign := b&0x40 != 0
		v >>= 7
		if (v == 0 && !sign) || (v == -1 && sign) {
			return append(out, b)
		}
		out = append(out, b|0x80)
	}
}

func wasmString(s string) []byte {
	out := []byte{byte(len(s))}
	return append(out, s...)
}

func wasmSection(id byte, payload []byte) []byte {
	out := []byte{id}
	out = append(out, encodeU32(uint32(len(payload)))...)
	return append(out, payload...)
}

func encodeU32(v uint32) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			out = append(out, b|0x80)
		} else {
			return append(out, b)
		}
	}
}

func (g *wasmGen) function(fn *Function) ([]byte, error) {
	g.current = fn
	g.code = nil
	g.locals = nil
	g.localIndex = map[*Stmt]uint32{}
	g.localTypes = map[string]Type{}
	g.bindings = []map[string]uint32{{}}
	for i, p := range fn.Params {
		g.bindings[0][p.Name] = uint32(i)
	}
	g.loops = nil
	g.returns = false
	g.deferStmt = firstReturnStmt(fn.Body)
	g.deferDone = false
	if fn.Result.IsTuple() {
		return nil, g.unsupported(fn.Position, "multiple return values")
	}
	resultType := wasmValType(0x40) // void block type marker
	if fn.Result != TypeVoid {
		lt, err := wasmType(fn.Result)
		if err != nil {
			return nil, &Error{Pos: fn.Position, Msg: err.Error()}
		}
		resultType = lt
	}
	params := []wasmValType{}
	for _, p := range fn.Params {
		lt, err := wasmType(p.Type)
		if err != nil {
			return nil, &Error{Pos: p.Position, Msg: err.Error()}
		}
		params = append(params, lt)
	}
	// Assign a local slot to every declaration in source order.
	var assign func([]Stmt)
	assign = func(list []Stmt) {
		for i := range list {
			s := &list[i]
			if s.Kind == StmtDecl || s.Kind == StmtForRange {
				if lt, err := wasmType(s.Type); err == nil {
					g.localIndex[s] = uint32(len(fn.Params) + len(g.locals))
					g.locals = append(g.locals, lt)
					g.localTypes[s.Name] = s.Type
				}
			}
			assign(s.Body)
			assign(s.Else)
			for i := range s.Cases {
				assign(s.Cases[i].Body)
			}
		}
	}
	assign(fn.Body)
	assign(fn.Defers)
	// Reserve one i32 temp local per array literal in this function.
	arrayTemps := 0
	rangeLoops := 0 // one extra temp local per `to` loop for its snapshot bound
	var countArrays func(*Expr)
	countArrays = func(e *Expr) {
		if e == nil {
			return
		}
		if e.Kind == ExprArrayLit || e.Kind == ExprObjectLit || e.Kind == ExprDictLit {
			arrayTemps++
		}
		if e.Kind == ExprPredicate || e.Kind == ExprAny {
			arrayTemps += 7 // base, length, index, acc, found, elem, test
		}
		for _, arg := range e.Args {
			countArrays(arg)
		}
	}
	var countStmts func([]Stmt)
	countStmts = func(list []Stmt) {
		for i := range list {
			s := &list[i]
			if s.Kind == StmtForRange {
				rangeLoops++
			}
			countArrays(s.Expr)
			countArrays(s.Index)
			countArrays(s.Base)
			countArrays(s.End)
			for _, r := range s.Results {
				countArrays(r)
			}
			countStmts(s.Body)
			countStmts(s.Else)
			for i := range s.Cases {
				for _, v := range s.Cases[i].Values {
					countArrays(v)
				}
				countStmts(s.Cases[i].Body)
			}
		}
	}
	countStmts(fn.Body)
	countStmts(fn.Defers)
	g.nextTempLocal = uint32(len(fn.Params) + len(g.locals))
	for i := 0; i < arrayTemps; i++ {
		g.locals = append(g.locals, wasmI32)
	}
	// Scratch locals for string values, print, concatenation and snapshotted
	// range-loop bounds. Locals are zero-initialized and cost nothing unless
	// used.
	for i := 0; i < 16+rangeLoops; i++ {
		g.locals = append(g.locals, wasmI32)
	}
	ftIndex := len(g.moduleTypes)
	g.moduleTypes = append(g.moduleTypes, wasmFuncType{params: params, results: nil})
	if fn.Result != TypeVoid {
		g.moduleTypes[ftIndex].results = []wasmValType{resultType}
	}
	g.funcTypes = append(g.funcTypes, uint32(ftIndex))

	// Group locals by type, as required by the WASM binary format.
	counts := map[wasmValType]uint32{}
	for _, lt := range g.locals {
		counts[lt]++
	}
	var decl []byte
	keys := []wasmValType{wasmI32, wasmI64, wasmF32, wasmF64}
	groupCount := uint32(0)
	for _, lt := range keys {
		if counts[lt] > 0 {
			groupCount++
		}
	}
	decl = append(decl, encodeU32(groupCount)...)
	for _, lt := range keys {
		if counts[lt] > 0 {
			decl = append(decl, encodeU32(counts[lt])...)
			decl = append(decl, byte(lt))
		}
	}
	if err := g.stmts(fn.Body); err != nil {
		return nil, err
	}
	if !g.returns {
		if err := g.emitDefers(); err != nil {
			return nil, err
		}
		if fn.Result != TypeVoid {
			g.zero(resultType)
		}
	}
	g.op(0x0b) // function end
	body := append([]byte(nil), decl...)
	body = append(body, g.code...)
	return body, nil
}

func (g *wasmGen) zero(t wasmValType) {
	switch t {
	case wasmF64:
		g.op(0x44)
		g.f64(0)
	case wasmF32:
		g.op(0x43)
		var tmp [4]byte
		binary.LittleEndian.PutUint32(tmp[:], math.Float32bits(0))
		g.code = append(g.code, tmp[:]...)
	case wasmI64:
		g.op(0x42)
		g.i64(0)
	default:
		g.op(0x41)
		g.i32(0)
	}
}

func (g *wasmGen) emitDefers() error {
	if g.deferDone || len(g.current.Defers) == 0 {
		return nil
	}
	g.deferDone = true
	return g.stmts(g.current.Defers)
}

func (g *wasmGen) lookupType(name string) Type {
	for _, p := range g.current.Params {
		if p.Name == name {
			return p.Type
		}
	}
	if typ, ok := g.localTypes[name]; ok {
		return typ
	}
	return TypeVoid
}

func (g *wasmGen) lookup(name string) (uint32, error) {
	for i := len(g.bindings) - 1; i >= 0; i-- {
		if idx, ok := g.bindings[i][name]; ok {
			return idx, nil
		}
	}
	return 0, g.unsupported(g.current.Position, "unknown local "+name)
}

func (g *wasmGen) tempLocal() uint32 {
	idx := g.nextTempLocal
	g.nextTempLocal++
	return idx
}

func (g *wasmGen) pushBindings() { g.bindings = append(g.bindings, map[string]uint32{}) }

func (g *wasmGen) popBindings() { g.bindings = g.bindings[:len(g.bindings)-1] }

func (g *wasmGen) expr(e *Expr) (wasmValType, error) {
	if e == nil {
		return 0, &Error{Msg: "WASM backend received nil expression"}
	}
	switch e.Kind {
	case ExprLiteral:
		switch e.Type {
		case TypeString:
			return g.stringValue(e.Value)
		case TypeBool:
			v := int32(0)
			if e.Value == "true" {
				v = 1
			}
			g.op(0x41)
			g.i32(v)
			return wasmI32, nil
		case TypeFloat, TypeDouble, TypeF64:
			f, err := strconv.ParseFloat(e.Value, 64)
			if err != nil {
				return 0, &Error{Pos: e.Position, Msg: "invalid float literal"}
			}
			g.op(0x44)
			g.f64(f)
			return wasmF64, nil
		default:
			v, err := strconv.ParseInt(e.Value, 0, 32)
			if err != nil {
				return 0, &Error{Pos: e.Position, Msg: "invalid integer literal"}
			}
			g.op(0x41)
			g.i32(int32(v))
			return wasmI32, nil
		}
	case ExprVar:
		idx, err := g.lookup(e.Value)
		if err != nil {
			return 0, err
		}
		g.op(0x20)
		g.u32(idx)
		return wasmType(e.Type)
	case ExprUnary:
		t, err := g.expr(e.Args[0])
		if err != nil {
			return 0, err
		}
		switch e.Value {
		case "not":
			g.op(0x45) // i32.eqz
			return wasmI32, nil
		case "-":
			if t == wasmF64 {
				g.op(0x44)
				g.f64(-1)
				g.op(0xa2)
			} else {
				g.op(0x41)
				g.i32(0)
				g.op(0x6b)
			}
			return t, nil
		case "+":
			return t, nil
		case "!":
			g.op(0x41)
			g.i32(-1)
			g.op(0x73)
			return t, nil
		}
		return 0, g.unsupported(e.Position, "unary operator "+e.Value)
	case ExprBinary:
		return g.binary(e)
	case ExprTernary:
		cond, err := g.expr(e.Args[0])
		if err != nil || cond != wasmI32 {
			return 0, g.unsupported(e.Position, "ternary condition")
		}
		result, err := wasmType(e.Type)
		if err != nil {
			return 0, err
		}
		g.op(0x04, byte(result))
		t, err := g.expr(e.Args[1])
		if err != nil {
			return 0, err
		}
		g.op(0x05)
		if _, err := g.expr(e.Args[2]); err != nil {
			return 0, err
		}
		g.op(0x0b)
		return t, nil
	case ExprDictLit:
		newOp, err := g.dictOp(e.Type, "new")
		if err != nil {
			return 0, &Error{Pos: e.Position, Msg: err.Error()}
		}
		g.callOp(newOp)
		ptr := g.tempLocal()
		g.localSet(ptr)
		for i := 0; i+1 < len(e.Args); i += 2 {
			key, err := g.dictLiteralKey(e.Args[i])
			if err != nil {
				return 0, err
			}
			index := g.keyIndex(e.Type, key)
			g.localGet(ptr)
			g.dictEntryAddr(index)
			g.op(0x41)
			g.i32(4) // value slot
			g.op(0x6a)
			if _, err := g.expr(e.Args[i+1]); err != nil {
				return 0, err
			}
			g.i32Store(0)
			// Store the key string offset in the key slot (identity for literals).
			g.localGet(ptr)
			g.dictEntryAddr(index)
			g.op(0x41)
			g.i32(int32(g.stringData[key]))
			g.i32Store(0)
		}
		g.localGet(ptr)
		g.op(0x41)
		g.i32(int32(len(e.Args) / 2))
		g.i32Store(0)
		g.localGet(ptr)
		return wasmI32, nil
	case ExprDictIndex:
		key, err := g.dictLiteralKey(e.Args[1])
		if err != nil {
			return 0, err
		}
		index := g.keyIndex(e.Args[0].Type, key)
		if _, err := g.expr(e.Args[0]); err != nil {
			return 0, err
		}
		g.dictEntryAddr(index)
		g.op(0x41)
		g.i32(4)
		g.op(0x6a)
		g.i32Load(0)
		return wasmI32, nil
	case ExprDictLen:
		lenOp, err := g.dictOp(e.Args[0].Type, "len")
		if err != nil {
			return 0, &Error{Pos: e.Position, Msg: err.Error()}
		}
		if _, err := g.expr(e.Args[0]); err != nil {
			return 0, err
		}
		g.callOp(lenOp)
		return wasmI32, nil
	case ExprObjectLit:
		return g.objectLiteral(e)
	case ExprMember:
		return g.memberExpr(e)
	case ExprViewNew:
		newOp, err := g.viewOp(e.Type, "new")
		if err != nil || len(e.Args) != 3 {
			return 0, g.unsupported(e.Position, "view lowering")
		}
		if _, err := g.expr(e.Args[0]); err != nil {
			return 0, err
		}
		if _, err := g.expr(e.Args[1]); err != nil {
			return 0, err
		}
		if _, err := g.expr(e.Args[2]); err != nil {
			return 0, err
		}
		g.callOp(newOp)
		return wasmI32, nil
	case ExprBufferNew:
		arrType := ArrayType(e.Type.Element())
		newOp, err := g.arrayOp(arrType, "new")
		if err != nil {
			return 0, &Error{Pos: e.Position, Msg: err.Error()}
		}
		pushOp, err := g.arrayOp(arrType, "push")
		if err != nil {
			return 0, &Error{Pos: e.Position, Msg: err.Error()}
		}
		count, err := g.expr(e.Args[0])
		if err != nil {
			return 0, err
		}
		_ = count  // the WASM helper uses a fixed capacity; length comes from pushes
		g.op(0x1a) // drop the evaluated count
		g.op(0x41)
		g.i32(0)
		g.callOp(newOp)
		ptr := g.tempLocal()
		g.localSet(ptr)
		// e.Args[0] is a literal count in the supported subset.
		n := 0
		if e.Args[0].Kind == ExprLiteral {
			n, _ = strconv.Atoi(e.Args[0].Value)
		}
		for i := 0; i < n && i < 256; i++ {
			g.localGet(ptr)
			if err := g.emitZeroValue(e.Type.Element()); err != nil {
				return 0, err
			}
			g.callOp(pushOp)
		}
		g.localGet(ptr)
		return wasmI32, nil
	case ExprPredicate:
		return g.predicate(e)
	case ExprAny:
		return g.predicate(&Expr{Kind: ExprPredicate, Type: e.Type, Value: "any",
			Param: e.Value, Args: []*Expr{e.Args[0], e.Args[1]}, Position: e.Position})
	case ExprArrayLit:
		newOp, err := g.arrayOp(e.Type, "new")
		if err != nil {
			return 0, &Error{Pos: e.Position, Msg: err.Error()}
		}
		pushOp, err := g.arrayOp(e.Type, "push")
		if err != nil {
			return 0, &Error{Pos: e.Position, Msg: err.Error()}
		}
		// Start empty and push each element; passing the element count here
		// would pre-fill len and place the values after the logical end.
		g.op(0x41)
		g.i32(0)
		g.callOp(newOp)
		idx := g.tempLocal()
		g.localSet(idx)
		for _, arg := range e.Args {
			g.localGet(idx)
			if _, err := g.expr(arg); err != nil {
				return 0, err
			}
			g.callOp(pushOp)
		}
		g.localGet(idx)
		return wasmI32, nil
	case ExprIndex:
		var op uint32
		var err error
		if e.Args[0].Type.IsView() {
			op, err = g.viewOp(e.Args[0].Type, "get")
		} else {
			op, err = g.arrayOp(e.Args[0].Type, "get")
		}
		if err != nil {
			return 0, &Error{Pos: e.Position, Msg: err.Error()}
		}
		base := g.tempLocal()
		index := g.tempLocal()
		if _, err := g.expr(e.Args[0]); err != nil {
			return 0, err
		}
		g.localSet(base)
		if _, err := g.expr(e.Args[1]); err != nil {
			return 0, err
		}
		g.localSet(index)
		// If index >= length, report the Ahoy location through the host and
		// trap, matching the C11 backend's bounds failure.
		g.localGet(index)
		g.localGet(base)
		g.i32Load(0)
		g.op(0x48) // i32.lt_s
		g.op(0x45) // eqz
		g.op(0x04)
		g.op(0x40)
		g.op(0x41)
		g.i32(int32(g.stringData["array bounds violation"]))
		g.op(0x41)
		g.i32(int32(len("array bounds violation")))
		g.callOp(4) // ahoy_crash
		g.op(0x00)  // unreachable
		g.op(0x0b)
		g.localGet(base)
		g.localGet(index)
		g.callOp(op)
		return wasmType(e.Type)
	case ExprLen:
		var op uint32
		var err error
		if e.Args[0].Type.IsView() {
			op, err = g.viewOp(e.Args[0].Type, "len")
		} else {
			op, err = g.arrayOp(e.Args[0].Type, "len")
		}
		if err != nil {
			return 0, &Error{Pos: e.Position, Msg: err.Error()}
		}
		if _, err := g.expr(e.Args[0]); err != nil {
			return 0, err
		}
		g.callOp(op)
		return wasmI32, nil
	case ExprCall:
		return g.call(e)
	default:
		return 0, g.unsupported(e.Position, fmt.Sprintf("expression kind %d", e.Kind))
	}
}

func (g *wasmGen) binary(e *Expr) (wasmValType, error) {
	if e.Value == "+" && e.Args[0].Type == TypeString {
		return g.stringConcat(e.Args[0], e.Args[1])
	}
	left, err := g.expr(e.Args[0])
	if err != nil {
		return 0, err
	}
	right, err := g.expr(e.Args[1])
	if err != nil {
		return 0, err
	}
	if e.Value == "and" || e.Value == "or" {
		if e.Value == "and" {
			g.op(0x71)
		} else {
			g.op(0x72)
		}
		return wasmI32, nil
	}
	if left != right {
		return 0, g.unsupported(e.Position, "mixed operand types")
	}
	if left == wasmF64 {
		switch e.Value {
		case "+":
			g.op(0xa0)
		case "-":
			g.op(0xa1)
		case "*":
			g.op(0xa2)
		case "/":
			g.op(0xa3)
		case "is", "==":
			g.op(0x61)
		case "is not", "!=":
			g.op(0x62)
		case "<":
			g.op(0x63)
		case "<=":
			g.op(0x65)
		case ">":
			g.op(0x64)
		case ">=":
			g.op(0x66)
		default:
			return 0, g.unsupported(e.Position, "float operator "+e.Value)
		}
		return wasmI32, nil
	}
	switch e.Value {
	case "+":
		g.op(0x6a)
	case "-":
		g.op(0x6b)
	case "*":
		g.op(0x6c)
	case "/":
		g.op(0x6d)
	case "%":
		g.op(0x6f)
	case "&":
		g.op(0x71)
	case "|":
		g.op(0x72)
	case "~":
		g.op(0x73)
	case "<<":
		g.op(0x74)
	case ">>":
		g.op(0x75)
	case "is", "==":
		g.op(0x46)
	case "is not", "!=":
		g.op(0x47)
	case "<":
		g.op(0x48)
	case "<=":
		g.op(0x4c)
	case ">":
		g.op(0x4a)
	case ">=":
		g.op(0x4e)
	default:
		return 0, g.unsupported(e.Position, "integer operator "+e.Value)
	}
	return wasmI32, nil
}

func (g *wasmGen) call(e *Expr) (wasmValType, error) {
	if e.Value == "push" && len(e.Args) == 2 && e.Args[0].Type.IsArray() {
		op, err := g.arrayOp(e.Args[0].Type, "push")
		if err != nil {
			return 0, &Error{Pos: e.Position, Msg: err.Error()}
		}
		if _, err := g.expr(e.Args[0]); err != nil {
			return 0, err
		}
		if _, err := g.expr(e.Args[1]); err != nil {
			return 0, err
		}
		g.callOp(op)
		return wasmValType(0x40), nil
	}
	if e.Value == "print" || e.Value == "ahoy" {
		for _, arg := range e.Args {
			if arg.Type.IsArray() {
				op, err := g.arrayOp(arg.Type, "print")
				if err != nil {
					return 0, &Error{Pos: e.Position, Msg: err.Error()}
				}
				if _, err := g.expr(arg); err != nil {
					return 0, err
				}
				g.callOp(op)
				continue
			}
			if arg.Type == TypeString {
				if arg.Kind == ExprLiteral {
					offset, ok := g.stringData[arg.Value]
					if !ok {
						return 0, g.unsupported(e.Position, "string literal")
					}
					g.op(0x41)
					g.i32(int32(offset))
					g.op(0x41)
					g.i32(int32(len(arg.Value)))
					g.op(0x10)
					g.u32(3)
					continue
				}
				if _, err := g.expr(arg); err != nil {
					return 0, err
				}
				g.printString()
				continue
			}
			t, err := g.expr(arg)
			if err != nil {
				return 0, err
			}
			switch {
			case t == wasmF64:
				g.op(0x10)
				g.u32(1)
			case t == wasmI64:
				return 0, g.unsupported(e.Position, "printing 64-bit integers")
			case arg.Type == TypeBool:
				g.op(0x10)
				g.u32(2)
			default:
				g.op(0x10)
				g.u32(0)
			}
		}
		return wasmValType(0x40), nil
	}
	target, ok := g.funcIndex[e.Value]
	if !ok {
		return 0, g.unsupported(e.Position, "call to "+e.Value)
	}
	for _, arg := range e.Args {
		if _, err := g.expr(arg); err != nil {
			return 0, err
		}
	}
	g.op(0x10)
	g.u32(target)
	if e.Type == TypeVoid {
		return wasmValType(0x40), nil
	}
	return wasmType(e.Type)
}

func wasmExprHasValue(e *Expr, funcs map[string]*Function) bool {
	if e == nil {
		return false
	}
	if e.Kind != ExprCall {
		return true
	}
	if e.Value == "print" || e.Value == "ahoy" || e.Value == "push" {
		return false
	}
	if fn := funcs[e.Value]; fn != nil && fn.Result == TypeVoid {
		return false
	}
	return true
}

func (g *wasmGen) predicate(e *Expr) (wasmValType, error) {
	if e.Value != "all" && e.Value != "any" && e.Value != "count_if" &&
		e.Value != "filter" && e.Value != "find" {
		return 0, g.unsupported(e.Position, "predicate "+e.Value)
	}
	arr := e.Args[0]
	arrType := ArrayType(arr.Type.Element())
	lenOp, err := g.arrayOp(arrType, "len")
	if err != nil {
		return 0, err
	}
	getOp, err := g.arrayOp(arrType, "get")
	if err != nil {
		return 0, err
	}
	newOp := uint32(0)
	if e.Value == "filter" {
		newOp, err = g.arrayOp(arrType, "new")
		if err != nil {
			return 0, err
		}
	}
	base := g.tempLocal()
	length := g.tempLocal()
	idx := g.tempLocal()
	acc := g.tempLocal()
	if _, err := g.expr(arr); err != nil {
		return 0, err
	}
	g.localSet(base)
	g.localGet(base)
	g.callOp(lenOp)
	g.localSet(length)
	if e.Value == "filter" {
		g.op(0x41)
		g.i32(0)
		g.callOp(newOp)
		g.localSet(acc)
	} else {
		g.op(0x41)
		if e.Value == "all" {
			g.i32(1)
		} else {
			g.i32(0)
		}
		g.localSet(acc)
	}
	found := g.tempLocal()
	g.op(0x41)
	g.i32(0)
	g.localSet(found)
	g.op(0x41)
	g.i32(0)
	g.localSet(idx)
	g.op(0x02, 0x40)
	g.op(0x03, 0x40)
	g.localGet(idx)
	g.localGet(length)
	g.op(0x48)
	g.op(0x45)
	g.op(0x0d)
	g.u32(1)
	g.localGet(base)
	g.localGet(idx)
	g.callOp(getOp)
	elem := g.tempLocal()
	g.localSet(elem)
	g.pushBindings()
	g.bindings[len(g.bindings)-1][e.Param] = elem
	test, err := g.expr(e.Args[1])
	if err != nil {
		return 0, err
	}
	if test != wasmI32 {
		return 0, g.unsupported(e.Position, "non-scalar predicate")
	}
	testLocal := g.tempLocal()
	g.localSet(testLocal)
	g.localGet(testLocal)
	g.op(0x04, 0x40) // predicate true branch
	switch e.Value {
	case "filter":
		pushOp, err := g.arrayOp(arrType, "push")
		if err != nil {
			return 0, err
		}
		g.localGet(acc)
		g.localGet(elem)
		g.callOp(pushOp)
	case "find":
		g.localGet(found)
		g.op(0x45) // i32.eqz: store only when not found yet
		g.op(0x04, 0x40)
		g.localGet(elem)
		g.localSet(acc)
		g.op(0x41)
		g.i32(1)
		g.localSet(found)
		g.op(0x0b)
	default:
		g.localGet(acc)
		g.localGet(testLocal)
		switch e.Value {
		case "all":
			g.op(0x71)
		case "any":
			g.op(0x72)
		case "count_if":
			g.op(0x6a)
		}
		g.localSet(acc)
	}
	g.op(0x0b)
	g.popBindings()
	g.localGet(idx)
	g.op(0x41)
	g.i32(1)
	g.op(0x6a)
	g.localSet(idx)
	g.op(0x0c)
	g.u32(0)
	g.op(0x0b)
	g.op(0x0b)
	g.localGet(acc)
	return wasmI32, nil
}

func (g *wasmGen) stmts(list []Stmt) error {
	for i := range list {
		s := &list[i]
		g.trackLocation(s.Position)
		switch s.Kind {
		case StmtDecl:
			if s.Expr != nil {
				t, err := g.expr(s.Expr)
				if err != nil {
					return err
				}
				want, err := wasmType(s.Type)
				if err != nil || t != want {
					return g.unsupported(s.Position, "declaration type conversion")
				}
				idx, ok := g.localIndex[s]
				if !ok {
					return g.unsupported(s.Position, "declaration local")
				}
				g.op(0x21)
				g.u32(idx)
				g.bindings[len(g.bindings)-1][s.Name] = idx
			}
		case StmtAssign:
			if s.Member != "" {
				if err := g.memberAssign(s); err != nil {
					return err
				}
				break
			}
			if s.Index != nil {
				if g.lookupType(s.Name).IsView() {
					op, err := g.viewOp(g.lookupType(s.Name), "set")
					if err != nil {
						return err
					}
					idx, err := g.lookup(s.Name)
					if err != nil {
						return err
					}
					g.localGet(idx)
					if _, err := g.expr(s.Index); err != nil {
						return err
					}
					if _, err := g.expr(s.Expr); err != nil {
						return err
					}
					g.callOp(op)
					break
				}
				if g.lookupType(s.Name).IsDict() {
					key, err := g.dictLiteralKey(s.Index)
					if err != nil {
						return err
					}
					index := g.keyIndex(g.lookupType(s.Name), key)
					idx, err := g.lookup(s.Name)
					if err != nil {
						return err
					}
					g.localGet(idx)
					g.dictEntryAddr(index)
					g.op(0x41)
					g.i32(4)
					g.op(0x6a)
					if _, err := g.expr(s.Expr); err != nil {
						return err
					}
					g.i32Store(0)
					break
				}
				op, err := g.arrayOp(g.lookupType(s.Name), "set")
				if err != nil {
					return &Error{Pos: s.Position, Msg: err.Error()}
				}
				idx, err := g.lookup(s.Name)
				if err != nil {
					return err
				}
				g.localGet(idx)
				if _, err := g.expr(s.Index); err != nil {
					return err
				}
				if _, err := g.expr(s.Expr); err != nil {
					return err
				}
				g.callOp(op)
			} else {
				idx, err := g.lookup(s.Name)
				if err != nil {
					return err
				}
				if _, err := g.expr(s.Expr); err != nil {
					return err
				}
				g.op(0x21)
				g.u32(idx)
			}
		case StmtExpr:
			if _, err := g.expr(s.Expr); err != nil {
				return err
			}
			if wasmExprHasValue(s.Expr, g.funcByName) {
				g.op(0x1a) // drop the unused result
			}
		case StmtReturn:
			if s == g.deferStmt && !g.deferDone {
				if err := g.emitDefers(); err != nil {
					return err
				}
			}
			if s.Expr != nil {
				if _, err := g.expr(s.Expr); err != nil {
					return err
				}
			}
			g.op(0x0f)
			g.returns = true
		case StmtDefer:
			// Deferred bodies live in Function.Defers.
		case StmtIf:
			if _, err := g.expr(s.Expr); err != nil {
				return err
			}
			g.op(0x04, 0x40)
			g.pushBindings()
			err := g.stmts(s.Body)
			g.popBindings()
			if err != nil {
				return err
			}
			if len(s.Else) > 0 {
				g.op(0x05)
				g.pushBindings()
				err = g.stmts(s.Else)
				g.popBindings()
				if err != nil {
					return err
				}
			}
			g.op(0x0b)
		case StmtForIn:
			if !s.Expr.Type.IsArray() {
				return g.unsupported(s.Position, "iteration over "+string(s.Expr.Type))
			}
			lenOp, err := g.arrayOp(s.Expr.Type, "len")
			if err != nil {
				return err
			}
			getOp, err := g.arrayOp(s.Expr.Type, "get")
			if err != nil {
				return err
			}
			base := g.tempLocal()
			idx := g.tempLocal()
			item := g.tempLocal()
			length := g.tempLocal()
			if _, err := g.expr(s.Expr); err != nil {
				return err
			}
			g.localSet(base)
			g.localGet(base)
			g.callOp(lenOp)
			g.localSet(length)
			g.op(0x41)
			g.i32(0)
			g.localSet(idx)
			g.op(0x02, 0x40)
			g.op(0x03, 0x40)
			g.localGet(idx)
			g.localGet(length)
			g.op(0x48)
			g.op(0x45)
			g.op(0x0d)
			g.u32(1)
			g.localGet(base)
			g.localGet(idx)
			g.callOp(getOp)
			g.localSet(item)
			g.pushBindings()
			g.bindings[len(g.bindings)-1][s.Name] = item
			if err := g.stmts(s.Body); err != nil {
				return err
			}
			g.popBindings()
			g.localGet(idx)
			g.op(0x41)
			g.i32(1)
			g.op(0x6a)
			g.localSet(idx)
			g.op(0x0c)
			g.u32(0)
			g.op(0x0b)
			g.op(0x0b)
		case StmtWhile:
			g.op(0x02, 0x40) // block: break target
			g.op(0x03, 0x40) // loop: continue target
			g.loops = append(g.loops, wasmLoop{breakDepth: 1, continueDepth: 0})
			g.pushBindings()
			if _, err := g.expr(s.Expr); err != nil {
				g.popBindings()
				return err
			}
			g.op(0x45) // eqz
			g.op(0x0d)
			g.u32(1) // break out of the block
			err := g.stmts(s.Body)
			g.popBindings()
			if err != nil {
				return err
			}
			g.op(0x0c)
			g.u32(0) // repeat loop
			g.op(0x0b)
			g.op(0x0b)
			g.loops = g.loops[:len(g.loops)-1]
		case StmtForRange:
			if err := g.forRange(s); err != nil {
				return err
			}
		case StmtBreak, StmtContinue:
			if len(g.loops) == 0 {
				return g.unsupported(s.Position, "loop control outside loop")
			}
			loop := g.loops[len(g.loops)-1]
			g.op(0x0c)
			if s.Kind == StmtBreak {
				g.u32(loop.breakDepth)
			} else {
				g.u32(loop.continueDepth)
			}
		case StmtBlock:
			g.op(0x02, 0x40)
			g.pushBindings()
			err := g.stmts(s.Body)
			g.popBindings()
			if err != nil {
				return err
			}
			g.op(0x0b)
		default:
			return g.unsupported(s.Position, fmt.Sprintf("statement kind %d", s.Kind))
		}
	}
	return nil
}

func (g *wasmGen) forRange(s *Stmt) error {
	if s.Step != nil {
		return g.unsupported(s.Position, "stepped range loop (wasm backend)")
	}
	idx, ok := g.localIndex[s]
	if !ok {
		return g.unsupported(s.Position, "range loop local")
	}
	if _, err := g.expr(s.Expr); err != nil {
		return err
	}
	g.op(0x21)
	g.u32(idx)
	g.bindings[len(g.bindings)-1][s.Name] = idx
	// Snapshot the exclusive upper bound once in a temp local. Re-evaluating
	// `end` in the condition would re-read a growing container every pass.
	bound := g.tempLocal()
	if _, err := g.expr(s.End); err != nil {
		return err
	}
	g.localSet(bound)
	g.op(0x02, 0x40)
	g.op(0x03, 0x40)
	g.loops = append(g.loops, wasmLoop{breakDepth: 1, continueDepth: 0})
	g.pushBindings()
	g.op(0x20)
	g.u32(idx)
	g.op(0x20)
	g.u32(bound)
	g.op(0x48) // i32.lt_s
	g.op(0x45)
	g.op(0x0d)
	g.u32(1)
	err := g.stmts(s.Body)
	g.popBindings()
	if err != nil {
		return err
	}
	g.op(0x20)
	g.u32(idx)
	g.op(0x41)
	g.i32(1)
	g.op(0x6a)
	g.op(0x21)
	g.u32(idx)
	g.op(0x0c)
	g.u32(0)
	g.op(0x0b)
	g.op(0x0b)
	g.loops = g.loops[:len(g.loops)-1]
	return nil
}

func (g *wasmGen) assemble(bodies [][]byte) []byte {
	var out []byte
	out = append(out, 0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00) // magic + version

	// Type section.
	var types []byte
	types = append(types, encodeU32(uint32(len(g.moduleTypes)))...)
	for _, ft := range g.moduleTypes {
		types = append(types, 0x60)
		types = append(types, encodeU32(uint32(len(ft.params)))...)
		for _, p := range ft.params {
			types = append(types, byte(p))
		}
		types = append(types, encodeU32(uint32(len(ft.results)))...)
		for _, r := range ft.results {
			types = append(types, byte(r))
		}
	}
	out = append(out, wasmSection(1, types)...)

	// Import section: three host print helpers.
	var imports []byte
	imports = append(imports, encodeU32(5)...)
	for i, name := range []string{"print_i32", "print_f64", "print_bool", "print_str", "ahoy_crash"} {
		imports = append(imports, wasmString("env")...)
		imports = append(imports, wasmString(name)...)
		imports = append(imports, 0x00, byte(i))
	}
	out = append(out, wasmSection(2, imports)...)

	// Function section.
	var funcs []byte
	funcs = append(funcs, encodeU32(uint32(len(g.funcTypes)))...)
	for _, idx := range g.funcTypes {
		funcs = append(funcs, encodeU32(idx)...)
	}
	out = append(out, wasmSection(3, funcs)...)

	// Memory section: one page for string data and array storage.
	mem := []byte{0x01, 0x00, 0x01}
	out = append(out, wasmSection(5, mem)...)

	// Global section: bump allocator for array storage, the active crash
	// location index and the location table address (see wasm_debug.go).
	heapStart := uint32(0)
	for value, offset := range g.stringData {
		if end := offset + uint32(len(value)); end > heapStart {
			heapStart = end
		}
	}
	heapStart = (heapStart + 15) &^ 15
	tableOffset := heapStart
	tableBytes := wasmLocationTableBytes(g.locations)
	heapStart = (tableOffset + uint32(len(tableBytes)) + 15) &^ 15
	globals := []byte{0x03}
	appendGlobal := func(mutable byte, value int32) {
		globals = append(globals, 0x7f, mutable, 0x41)
		globals = append(globals, encodeI32(value)...)
		globals = append(globals, 0x0b)
	}
	appendGlobal(0x01, int32(heapStart))   // 0: heap bump allocator
	appendGlobal(0x01, 0)                  // 1: __ahoy_loc (active index)
	appendGlobal(0x00, int32(tableOffset)) // 2: __ahoy_loc_table (address)
	out = append(out, wasmSection(6, globals)...)

	// Export section: export every Ahoy function plus main.
	var exports []byte
	exportNames := make([]string, 0, len(g.program.Functions))
	for _, fn := range g.program.Functions {
		exportNames = append(exportNames, fn.Name)
	}
	sort.Strings(exportNames)
	exports = append(exports, encodeU32(uint32(len(exportNames)+3))...)
	exports = append(exports, wasmString("memory")...)
	exports = append(exports, 0x02, 0x00) // memory index 0
	for _, name := range exportNames {
		exports = append(exports, wasmString(name)...)
		exports = append(exports, 0x00)
		exports = append(exports, encodeU32(g.funcIndex[name])...)
	}
	exports = append(exports, wasmString("__ahoy_loc")...)
	exports = append(exports, 0x03, wasmLocGlobal) // global index 1
	exports = append(exports, wasmString("__ahoy_loc_table")...)
	exports = append(exports, 0x03, wasmLocTableGlobal) // global index 2
	out = append(out, wasmSection(7, exports)...)

	// Code section: user functions followed by array helpers.
	allBodies := append(append([][]byte{}, bodies...), g.bodies...)
	var code []byte
	code = append(code, encodeU32(uint32(len(allBodies)))...)
	for _, body := range allBodies {
		code = append(code, encodeU32(uint32(len(body)))...)
		code = append(code, body...)
	}
	out = append(out, wasmSection(10, code)...)
	// Data section: string literals used by print plus the crash-location table.
	if len(g.stringData) > 0 {
		values := make([]string, 0, len(g.stringData))
		for value := range g.stringData {
			values = append(values, value)
		}
		sort.Strings(values)
		segments := len(values)
		if len(tableBytes) > 0 {
			segments++
		}
		var data []byte
		data = append(data, encodeU32(uint32(segments))...)
		for _, value := range values {
			data = append(data, 0x00) // memory index
			data = append(data, 0x41) // i32.const offset
			data = append(data, encodeI32(int32(g.stringData[value]))...)
			data = append(data, 0x0b) // end init expression
			data = append(data, encodeU32(uint32(len(value)))...)
			data = append(data, value...)
		}
		if len(tableBytes) > 0 {
			data = append(data, 0x00, 0x41)
			data = append(data, encodeI32(int32(tableOffset))...)
			data = append(data, 0x0b)
			data = append(data, encodeU32(uint32(len(tableBytes)))...)
			data = append(data, tableBytes...)
		}
		out = append(out, wasmSection(11, data)...)
	}

	return out
}

// WASM textual IR is intentionally not emitted: the binary module is directly
// executable by any WASM runtime, including Node's WebAssembly API.
func wasmRuntimeHint(program *Program) string {
	return strings.Join([]string{"env.print_i32", "env.print_f64", "env.print_bool"}, ", ")
}
