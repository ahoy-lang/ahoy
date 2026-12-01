package typedir

import (
	"fmt"
	"sort"
)

// WASM array runtime. Arrays live in linear memory as [len:i32][cap:i32][data],
// backed by a bump allocator. This backend targets wasm32, where pointers and
// size_t are 32-bit, so i32 counts are already pointer-sized here (unlike the
// LLVM backend, which uses i64); a wasm64 target would need i64 imports and a
// new linear-memory layout. Element size and load/store opcodes follow the
// element type so f64 (and string-pointer) arrays work alongside int arrays.

var wasmArrayOps = []string{"new", "len", "get", "set", "push", "print"}

func wasmArrayTypeName(t Type) string { return "ahoy_arr_" + string(t.Element()) }

func wasmElemShift(t Type) uint32 {
	if v, err := wasmType(t); err == nil && v == wasmF64 {
		return 3 // 8-byte stride
	}
	return 2 // 4-byte stride
}

func wasmElemValType(t Type) wasmValType {
	if v, err := wasmType(t); err == nil {
		return v
	}
	return wasmI32
}

func (g *wasmGen) registerArrays(arrays []Type) {
	if g.arrayOps == nil {
		g.arrayOps = map[Type]map[string]uint32{}
	}
	base := uint32(5 + len(g.program.Functions)) // 5 host imports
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
		elem := wasmElemValType(arr.Element())
		types := []wasmFuncType{
			{params: []wasmValType{wasmI32}, results: []wasmValType{wasmI32}},
			{params: []wasmValType{wasmI32}, results: []wasmValType{wasmI32}},
			{params: []wasmValType{wasmI32, wasmI32}, results: []wasmValType{elem}},
			{params: []wasmValType{wasmI32, wasmI32, elem}, results: nil},
			{params: []wasmValType{wasmI32, elem}, results: nil},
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
		emit([]byte{0x00}, func() { g.emitArrayPush(arr) })
		emit([]byte{0x01, 0x03, 0x7f}, func() { g.emitArrayPrint(arr) })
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

func (g *wasmGen) loadElem(t Type, offset uint32) {
	if wasmElemValType(t) == wasmF64 {
		g.op(0x2b) // f64.load
		g.u32(2)   // heap base is only 4-byte aligned
	} else {
		g.op(0x28)
		g.u32(2)
	}
	g.u32(offset)
}

func (g *wasmGen) storeElem(t Type, offset uint32) {
	if wasmElemValType(t) == wasmF64 {
		g.op(0x39) // f64.store
		g.u32(0)
	} else {
		g.op(0x36)
		g.u32(2)
	}
	g.u32(offset)
}

func (g *wasmGen) emitArrayNew(arr Type) {
	shift := wasmElemShift(arr.Element())
	// local 1 keeps the original heap value as the returned array pointer.
	g.op(0x23)
	g.u32(0)
	g.localSet(1)
	g.localGet(1)
	g.localGet(0)
	g.i32Store(0)
	g.localGet(1)
	g.op(0x41)
	g.i32(256)
	g.i32Store(4)
	g.op(0x23)
	g.u32(0)
	g.op(0x41)
	g.i32(8 + 256<<shift)
	g.op(0x6a)
	g.op(0x24)
	g.u32(0)
	g.localGet(1)
	g.op(0x0b)
}

func (g *wasmGen) emitArrayLen() {
	g.localGet(0)
	g.i32Load(0)
	g.op(0x0b)
}

func (g *wasmGen) elementOffset(t Type) {
	g.localGet(1)
	g.op(0x41)
	g.u32(wasmElemShift(t))
	g.op(0x74) // i32.shl: index << shift
	g.op(0x41)
	g.i32(8)
	g.op(0x6a)
	g.op(0x6a)
}

func (g *wasmGen) emitArrayGet(arr Type) {
	g.localGet(0)
	g.elementOffset(arr.Element())
	g.loadElem(arr.Element(), 0)
	g.op(0x0b)
}

func (g *wasmGen) emitArraySet(arr Type) {
	g.localGet(0)
	g.elementOffset(arr.Element())
	g.localGet(2)
	g.storeElem(arr.Element(), 0)
	g.op(0x0b)
}

func (g *wasmGen) emitArrayPush(arr Type) {
	g.localGet(0)
	g.localGet(0)
	g.i32Load(0)
	g.op(0x41)
	g.u32(wasmElemShift(arr.Element()))
	g.op(0x74)
	g.op(0x41)
	g.i32(8)
	g.op(0x6a)
	g.op(0x6a)
	g.localGet(1)
	g.storeElem(arr.Element(), 0)
	g.localGet(0)
	g.localGet(0)
	g.i32Load(0)
	g.op(0x41)
	g.i32(1)
	g.op(0x6a)
	g.i32Store(0)
	g.op(0x0b)
}

func (g *wasmGen) emitZeroValue(t Type) error {
	switch wasmElemValType(t) {
	case wasmI32:
		g.op(0x41)
		g.i32(0)
	case wasmF64:
		g.op(0x44)
		g.f64(0)
	default:
		return fmt.Errorf("WASM backend: unsupported buffer element type %s", t)
	}
	return nil
}

func (g *wasmGen) printStr(value string) {
	g.op(0x41)
	g.i32(int32(g.stringData[value]))
	g.op(0x41)
	g.i32(int32(len(value)))
	g.callOp(3) // print_str(ptr, len)
}

func (g *wasmGen) printElem(t Type) {
	switch {
	case wasmElemValType(t) == wasmF64:
		g.callOp(1) // print_f64
	case t == TypeString:
		g.op(0x22)
		g.u32(3) // scratch local declared by the print helper
		g.localGet(3)
		g.op(0x41)
		g.i32(4)
		g.op(0x6a) // pointer to bytes (after length prefix)
		g.localGet(3)
		g.i32Load(0) // length
		g.callOp(3)  // print_str(ptr, len)
	default:
		g.callOp(0) // print_i32
	}
}

func (g *wasmGen) emitArrayPrint(arr Type) {
	g.printStr("[")
	g.localGet(0)
	g.i32Load(0)
	g.op(0x1a) // drop; loop counter initialized below
	g.op(0x41)
	g.i32(0)
	g.localSet(2)
	g.op(0x02, 0x40)
	g.op(0x03, 0x40)
	g.localGet(2)
	g.localGet(0)
	g.i32Load(0)
	g.op(0x48)
	g.op(0x45)
	g.op(0x0d)
	g.u32(1)
	g.localGet(2)
	g.op(0x45)
	g.op(0x45) // i != 0 (double eqz)
	g.op(0x04, 0x40)
	g.printStr(", ")
	g.op(0x0b) // end separator-if; element is always printed
	g.localGet(0)
	g.localGet(2)
	g.op(0x41)
	g.u32(wasmElemShift(arr.Element()))
	g.op(0x74)
	g.op(0x41)
	g.i32(8)
	g.op(0x6a)
	g.op(0x6a)
	g.loadElem(arr.Element(), 0)
	g.printElem(arr.Element())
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
	// Buffers and views use the same runtime layout as arrays.
	if arr.IsBuffer() || arr.IsView() {
		arr = ArrayType(arr.Element())
	}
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
