package typedir

import "fmt"

// WASM live views: a descriptor {base, offset, len} in linear memory. Reads
// and writes go through the base array so element writes are visible to the
// backing storage.

var wasmViewOps = []string{"new", "len", "get", "set"}

func (g *wasmGen) registerViews(views []Type) {
	if g.viewOps == nil {
		g.viewOps = map[Type]map[string]uint32{}
	}
	base := uint32(5 + len(g.program.Functions) +
		len(g.arrayTypes)*len(wasmArrayOps) + len(g.dictTypes)*len(wasmDictOps))
	for i, t := range views {
		g.viewOps[t] = map[string]uint32{}
		for j, op := range wasmViewOps {
			g.viewOps[t][op] = base + uint32(i*len(wasmViewOps)+j)
		}
	}
	g.viewTypes = views
}

func (g *wasmGen) emitViewHelpers() error {
	for _, view := range g.viewTypes {
		arrType := ArrayType(view.Element())
		getOp, err := g.arrayOp(arrType, "get")
		if err != nil {
			continue
		}
		setOp, err := g.arrayOp(arrType, "set")
		if err != nil {
			continue
		}
		types := []wasmFuncType{
			{params: []wasmValType{wasmI32, wasmI32, wasmI32}, results: []wasmValType{wasmI32}},
			{params: []wasmValType{wasmI32}, results: []wasmValType{wasmI32}},
			{params: []wasmValType{wasmI32, wasmI32}, results: []wasmValType{wasmElemValType(view.Element())}},
			{params: []wasmValType{wasmI32, wasmI32, wasmElemValType(view.Element())}, results: nil},
		}
		for _, ft := range types {
			g.moduleTypes = append(g.moduleTypes, ft)
			g.funcTypes = append(g.funcTypes, uint32(len(g.moduleTypes)-1))
		}
		saved := g.code
		emit := func(fn func()) {
			g.code = nil
			fn()
			g.bodies = append(g.bodies, append([]byte{0x00}, g.code...))
		}
		emitWithLocals := func(locals []byte, fn func()) {
			savedCode := g.code
			g.code = nil
			fn()
			g.bodies = append(g.bodies, append(locals, g.code...))
			g.code = savedCode
		}
		emitWithLocals([]byte{0x01, 0x04, 0x7f}, func() {
			// Params: 0 = base, 1 = start, 2 = end; local 3 = descriptor.
			desc := uint32(3)
			g.op(0x23)
			g.u32(0)
			g.localSet(desc)
			g.localGet(desc)
			g.localGet(0)
			g.i32Store(0)
			g.localGet(desc)
			g.localGet(1)
			g.i32Store(4)
			g.localGet(desc)
			g.localGet(2)
			g.localGet(1)
			g.op(0x6b) // end - start
			g.i32Store(8)
			g.allocBytes(12)
			g.localGet(desc)
			g.op(0x0b)
		})
		emit(func() {
			g.localGet(0)
			g.i32Load(8)
			g.op(0x0b)
		})
		emit(func() {
			g.localGet(0)
			g.i32Load(0) // base pointer from descriptor
			g.localGet(0)
			g.i32Load(4) // offset
			g.localGet(1)
			g.op(0x6a)
			g.callOp(getOp)
			g.op(0x0b)
		})
		emit(func() {
			g.localGet(0)
			g.i32Load(0)
			g.localGet(0)
			g.i32Load(4)
			g.localGet(1)
			g.op(0x6a)
			g.localGet(2)
			g.callOp(setOp)
			g.op(0x0b)
		})
		g.code = saved
	}
	return nil
}

func (g *wasmGen) viewOp(t Type, op string) (uint32, error) {
	ops, ok := g.viewOps[t]
	if !ok {
		return 0, fmt.Errorf("WASM backend: unsupported view type %s", t)
	}
	idx, ok := ops[op]
	if !ok {
		return 0, fmt.Errorf("WASM backend: unsupported view operation %s", op)
	}
	return idx, nil
}
