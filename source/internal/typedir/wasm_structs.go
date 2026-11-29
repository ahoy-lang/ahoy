package typedir

import "fmt"

// WASM struct support: a struct value is a pointer to linear memory with its
// fields laid out sequentially. Object literals allocate from the same bump
// allocator as arrays; field reads/writes are plain i32/f64 loads and stores.

func wasmFieldSize(t Type) int32 {
	switch t {
	case TypeFloat, TypeDouble, TypeF64, TypeI64, TypeU64:
		return 8
	default:
		return 4
	}
}

func (g *wasmGen) fieldOffset(typ Type, field string) (int32, Type, error) {
	for _, def := range g.program.Structs {
		if def.Name != typ.StructName() {
			continue
		}
		offset := int32(0)
		for _, f := range def.Fields {
			if f.Name == field {
				return offset, f.Type, nil
			}
			offset += wasmFieldSize(f.Type)
		}
		return 0, TypeVoid, fmt.Errorf("WASM backend: unknown field %s.%s", typ, field)
	}
	return 0, TypeVoid, fmt.Errorf("WASM backend: unknown struct %s", typ)
}

func (g *wasmGen) allocBytes(size int32) {
	g.op(0x23)
	g.u32(0) // global.get heap -> address
	g.op(0x41)
	g.i32(size)
	g.op(0x6a)
	g.op(0x24)
	g.u32(0) // global.set heap
}

func (g *wasmGen) objectLiteral(e *Expr) (wasmValType, error) {
	names := e.FieldNames
	if len(names) == 0 {
		names = []string{}
		for _, def := range g.program.Structs {
			if def.Name == e.Type.StructName() {
				for _, f := range def.Fields {
					names = append(names, f.Name)
				}
			}
		}
	}
	total := int32(0)
	for _, f := range e.Args {
		total += wasmFieldSize(f.Type)
	}
	// Reserve space and keep the object pointer in a temp local.
	g.op(0x23)
	g.u32(0)
	ptrLocal := g.tempLocal()
	g.localSet(ptrLocal)
	g.allocBytes(total)
	n := len(names)
	if n > len(e.Args) {
		n = len(e.Args)
	}
	for i := 0; i < n; i++ {
		offset, typ, err := g.fieldOffset(e.Type, names[i])
		if err != nil {
			return 0, &Error{Pos: e.Position, Msg: err.Error()}
		}
		g.localGet(ptrLocal)
		if _, err := g.expr(e.Args[i]); err != nil {
			return 0, err
		}
		if wasmFieldSize(typ) == 8 {
			g.op(0x39)
			g.u32(3)
			g.u32(uint32(offset))
		} else {
			g.op(0x36)
			g.u32(2)
			g.u32(uint32(offset))
		}
	}
	g.localGet(ptrLocal)
	return wasmI32, nil
}

func (g *wasmGen) memberExpr(e *Expr) (wasmValType, error) {
	base := e.Args[0]
	offset, typ, err := g.fieldOffset(base.Type, e.Value)
	if err != nil {
		return 0, &Error{Pos: e.Position, Msg: err.Error()}
	}
	if base.Kind == ExprVar {
		idx, err := g.lookup(base.Value)
		if err != nil {
			return 0, err
		}
		g.localGet(idx)
	} else if _, err := g.expr(base); err != nil {
		return 0, err
	}
	if wasmFieldSize(typ) == 8 {
		g.op(0x29)
		g.u32(3)
		g.u32(uint32(offset))
		return wasmF64, nil
	}
	g.op(0x28)
	g.u32(2)
	g.u32(uint32(offset))
	return wasmI32, nil
}

func (g *wasmGen) memberAssign(s *Stmt) error {
	typ := g.lookupType(s.Name)
	if !typ.IsStruct() {
		return g.unsupported(s.Position, "member assignment on "+string(typ))
	}
	offset, fieldType, err := g.fieldOffset(typ, s.Member)
	if err != nil {
		return &Error{Pos: s.Position, Msg: err.Error()}
	}
	idx, err := g.lookup(s.Name)
	if err != nil {
		return err
	}
	g.localGet(idx)
	if _, err := g.expr(s.Expr); err != nil {
		return err
	}
	if wasmFieldSize(fieldType) == 8 {
		g.op(0x39)
		g.u32(3)
		g.u32(uint32(offset))
	} else {
		g.op(0x36)
		g.u32(2)
		g.u32(uint32(offset))
	}
	return nil
}
