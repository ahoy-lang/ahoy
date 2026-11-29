package typedir

import (
	"fmt"
	"sort"
)

// WASM array runtime. Arrays live in linear memory as [len:i32][cap:i32][data],
// with a bump allocator global. Capacity is reserved generously so push never
// needs to reallocate in the scalar subset.

var wasmArrayOps = []string{"new", "len", "get", "set", "push", "print"}

func wasmArrayTypeName(t Type) string { return "ahoy_arr_" + string(t.Element()) }

func (g *wasmGen) registerArrays(arrays []Type) {
	if g.arrayOps == nil {
		g.arrayOps = map[Type]map[string]uint32{}
	}
	base := uint32(5 + len(g.program.Functions))
	for i, arr := range arrays {
		g.arrayOps[arr] = map[string]uint32{}
		for j, op := range wasmArrayOps {
			g.arrayOps[arr][op] = base + uint32(i*len(wasmArrayOps)+j)
		}
	}
	g.arrayTypes = arrays
}

func (g *wasmGen) emitArrayHelpers() error {
	for _, arr := range g.arrayTypes {
		if _, err := wasmType(arr.Element()); err != nil {
			continue
		}
		types := []wasmFuncType{
			{params: []wasmValType{wasmI32}, results: []wasmValType{wasmI32}},
			{params: []wasmValType{wasmI32}, results: []wasmValType{wasmI32}},
			{params: []wasmValType{wasmI32, wasmI32}, results: []wasmValType{wasmI32}},
			{params: []wasmValType{wasmI32, wasmI32, wasmI32}, results: nil},
			{params: []wasmValType{wasmI32, wasmI32}, results: nil},
			{params: []wasmValType{wasmI32}, results: nil},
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
		emit([]byte{0x01, 0x01, 0x7f}, func() { g.emitArrayNew(arr) })
		emit([]byte{0x00}, func() { g.emitArrayLen() })
		emit([]byte{0x00}, func() { g.emitArrayGet(arr) })
		emit([]byte{0x00}, func() { g.emitArraySet(arr) })
		emit([]byte{0x00}, func() { g.emitArrayPush() })
		emit([]byte{0x01, 0x02, 0x7f}, func() { g.emitArrayPrint() })
		g.code = saved
	}
	return nil
}

func (g *wasmGen) localGet(i uint32) { g.op(0x20); g.u32(i) }
func (g *wasmGen) localSet(i uint32) { g.op(0x21); g.u32(i) }
func (g *wasmGen) i32Load(offset uint32) {
	g.op(0x28)
	g.u32(2)
	g.u32(offset)
}
func (g *wasmGen) i32Store(offset uint32) {
	g.op(0x36)
	g.u32(2)
	g.u32(offset)
}
func (g *wasmGen) callOp(index uint32) { g.op(0x10); g.u32(index) }

func (g *wasmGen) emitArrayNew(arr Type) {
	// Keep the original heap value as the array pointer in local 1; the
	// bump allocator advances global 0 after the header is written.
	g.op(0x23)
	g.u32(0)
	g.localSet(1)
	g.localGet(1)
	g.localGet(0)
	g.i32Store(0) // len = n
	g.localGet(1)
	g.op(0x41)
	g.i32(256)
	g.i32Store(4) // cap = 256
	g.op(0x23)
	g.u32(0)
	g.op(0x41)
	g.i32(8 + 256*4)
	g.op(0x6a)
	g.op(0x24)
	g.u32(0) // heap += sizeof array
	g.localGet(1)
	g.op(0x0b)
}

func (g *wasmGen) emitArrayLen() {
	g.localGet(0)
	g.i32Load(0)
	g.op(0x0b)
}

func (g *wasmGen) elementOffset() {
	g.localGet(1)
	g.op(0x41)
	g.i32(2)
	g.op(0x6c)
	g.op(0x41)
	g.i32(8)
	g.op(0x6a)
	g.op(0x6a)
}

func (g *wasmGen) emitArrayGet(arr Type) {
	g.localGet(0)
	g.elementOffset()
	g.i32Load(0)
	g.op(0x0b)
	_ = arr
}

func (g *wasmGen) emitArraySet(arr Type) {
	g.localGet(0)
	g.elementOffset()
	g.localGet(2)
	g.i32Store(0)
	g.op(0x0b)
	_ = arr
}

func (g *wasmGen) emitArrayPush() {
	// Store value at ptr + 8 + 4*len.
	g.localGet(0)
	g.localGet(0)
	g.i32Load(0)
	g.op(0x41)
	g.i32(2)
	g.op(0x6c) // 4*len
	g.op(0x41)
	g.i32(8)
	g.op(0x6a)
	g.op(0x6a)
	g.localGet(1)
	g.i32Store(0)
	// len = len + 1.
	g.localGet(0)
	g.localGet(0)
	g.i32Load(0)
	g.op(0x41)
	g.i32(1)
	g.op(0x6a)
	g.i32Store(0)
	g.op(0x0b)
}

func (g *wasmGen) printStr(value string) {
	g.op(0x41)
	g.i32(int32(g.stringData[value]))
	g.op(0x41)
	g.i32(int32(len(value)))
	g.callOp(3) // print_str(ptr, len)
}

func (g *wasmGen) emitArrayPrint() {
	g.printStr("[")
	g.op(0x41)
	g.i32(0)
	g.localSet(2) // i = 0
	g.op(0x02)
	g.op(0x40)
	g.op(0x03)
	g.op(0x40)
	g.localGet(2)
	g.localGet(0)
	g.i32Load(0)
	g.op(0x48) // i32.lt_s
	g.op(0x45)
	g.op(0x0d)
	g.u32(1)
	g.localGet(2)
	g.op(0x45)
	g.op(0x04)
	g.op(0x40)
	g.printStr(", ")
	g.op(0x05)
	g.localGet(0)
	g.localGet(2)
	g.op(0x41)
	g.i32(2)
	g.op(0x6c)
	g.op(0x41)
	g.i32(8)
	g.op(0x6a)
	g.op(0x6a)
	g.i32Load(0)
	g.callOp(0) // print_i32
	g.op(0x0b)
	g.localGet(2)
	g.op(0x41)
	g.i32(1)
	g.op(0x6a)
	g.localSet(2)
	g.op(0x0c)
	g.u32(0)
	g.op(0x0b)
	g.op(0x0b)
	g.printStr("]\n")
	g.op(0x0b)
}

func (g *wasmGen) arrayOp(arr Type, op string) (uint32, error) {
	ops, ok := g.arrayOps[arr]
	if !ok {
		return 0, fmt.Errorf("WASM backend: unsupported array type %s", arr)
	}
	idx, ok := ops[op]
	if !ok {
		return 0, fmt.Errorf("WASM backend: unsupported array operation %s", op)
	}
	return idx, nil
}

func sortedArrayTypes(arrays []Type) []Type {
	out := append([]Type(nil), arrays...)
	sort.Slice(out, func(i, j int) bool { return string(out[i]) < string(out[j]) })
	return out
}
