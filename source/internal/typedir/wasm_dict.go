package typedir

import "fmt"

// WASM dictionary support for the literal-key subset. Every key is a string
// literal with a known position in the dict literal, so keyed access lowers to
// a direct linear-memory load/store; only allocation and length need helpers.

var wasmDictOps = []string{"new", "len"}

func wasmDictName(t Type) string {
	key, value := t.DictParts()
	return "ahoy_dict_" + sanitizeIdent(string(key)) + "_" + sanitizeIdent(string(value))
}

func (g *wasmGen) registerDicts(dicts []Type) {
	if g.dictOps == nil {
		g.dictOps = map[Type]map[string]uint32{}
	}
	if g.dictKeys == nil {
		g.dictKeys = map[Type][]string{}
	}
	base := uint32(5 + len(g.program.Functions) + len(g.arrayTypes)*len(wasmArrayOps))
	for i, t := range dicts {
		g.dictOps[t] = map[string]uint32{}
		for j, op := range wasmDictOps {
			g.dictOps[t][op] = base + uint32(i*len(wasmDictOps)+j)
		}
	}
	g.dictTypes = dicts
}

func (g *wasmGen) emitDictHelpers() error {
	for _, typ := range g.dictTypes {
		_, value := typ.DictParts()
		if _, err := wasmType(value); err != nil {
			continue
		}
		types := []wasmFuncType{
			{params: nil, results: []wasmValType{wasmI32}},
			{params: []wasmValType{wasmI32}, results: []wasmValType{wasmI32}},
		}
		for _, ft := range types {
			g.moduleTypes = append(g.moduleTypes, ft)
			g.funcTypes = append(g.funcTypes, uint32(len(g.moduleTypes)-1))
		}
		saved := g.code
		emit := func(locals []byte, fn func()) {
			g.code = nil
			fn()
			body := append([]byte(nil), locals...)
			g.bodies = append(g.bodies, append(body, g.code...))
		}
		emit([]byte{0x00}, func() {
			g.op(0x23)
			g.u32(0)
			g.op(0x41)
			g.i32(0)
			g.i32Store(0)
			g.op(0x23)
			g.u32(0)
			g.op(0x41)
			g.i32(8 + 16*8)
			g.op(0x6a)
			g.op(0x24)
			g.u32(0)
			g.op(0x23)
			g.u32(0)
			g.op(0x0b)
		})
		emit([]byte{0x00}, func() {
			g.localGet(0)
			g.i32Load(0)
			g.op(0x0b)
		})
		g.code = saved
	}
	return nil
}

func (g *wasmGen) dictOp(typ Type, op string) (uint32, error) {
	ops, ok := g.dictOps[typ]
	if !ok {
		return 0, fmt.Errorf("WASM backend: unsupported dict type %s", typ)
	}
	idx, ok := ops[op]
	if !ok {
		return 0, fmt.Errorf("WASM backend: unsupported dict operation %s", op)
	}
	return idx, nil
}

func (g *wasmGen) keyIndex(typ Type, key string) int {
	for i, name := range g.dictKeys[typ] {
		if name == key {
			return i
		}
	}
	g.dictKeys[typ] = append(g.dictKeys[typ], key)
	return len(g.dictKeys[typ]) - 1
}

func (g *wasmGen) dictLiteralKey(e *Expr) (string, error) {
	if e == nil || e.Kind != ExprLiteral || e.Type != TypeString {
		return "", g.unsupported(e.Position, "non-literal dict key")
	}
	return e.Value, nil
}

// dictEntryAddr emits the address of entry index in the dict on top of stack.
func (g *wasmGen) dictEntryAddr(index int) {
	g.op(0x41)
	g.i32(int32(8 + index*8))
	g.op(0x6a)
}
