package typedir

import "fmt"

// WASM string values are pointers to linear-memory blocks laid out as
// [len:i32][bytes...]. This lets a string live in a local variable and keeps
// its length available to print and concatenation.

func (g *wasmGen) stringValue(value string) (wasmValType, error) {
	offset, ok := g.stringData[value]
	if !ok {
		return 0, errorf("WASM backend: missing string literal")
	}
	ptr := g.tempLocal()
	g.op(0x23)
	g.u32(0) // heap pointer = destination
	g.localSet(ptr)
	g.localGet(ptr)
	g.op(0x41)
	g.i32(int32(len(value)))
	g.i32Store(0) // length prefix
	// memory.copy(dst = ptr+4, src = string data, len)
	g.localGet(ptr)
	g.op(0x41)
	g.i32(4)
	g.op(0x6a)
	g.op(0x41)
	g.i32(int32(offset))
	g.op(0x41)
	g.i32(int32(len(value)))
	g.op(0xfc)
	g.u32(0x0a) // memory.copy
	g.u32(0)
	g.u32(0)
	g.allocBytes(int32(len(value)) + 4)
	g.localGet(ptr)
	return wasmI32, nil
}

func (g *wasmGen) printString() {
	tmp := g.tempLocal()
	g.op(0x22) // local.tee: keep ptr on stack and remember it
	g.u32(tmp)
	g.localGet(tmp)
	g.op(0x41)
	g.i32(4)
	g.op(0x6a) // pointer to bytes
	g.localGet(tmp)
	g.i32Load(0) // length prefix
	g.callOp(3)  // print_str(ptr, len)
	g.op(0x1a)   // drop the original pointer left by local.tee
}

func (g *wasmGen) stringConcat(left, right *Expr) (wasmValType, error) {
	lp := g.tempLocal()
	rp := g.tempLocal()
	out := g.tempLocal()
	if _, err := g.expr(left); err != nil {
		return 0, err
	}
	g.localSet(lp)
	if _, err := g.expr(right); err != nil {
		return 0, err
	}
	g.localSet(rp)
	// length = len(left) + len(right)
	g.localGet(lp)
	g.i32Load(0)
	g.localGet(rp)
	g.i32Load(0)
	g.op(0x6a)
	lenLocal := g.tempLocal()
	g.localSet(lenLocal)
	// destination = heap
	g.op(0x23)
	g.u32(0)
	g.localSet(out)
	g.localGet(out)
	g.localGet(lenLocal)
	g.i32Store(0)
	// copy left bytes
	g.localGet(out)
	g.op(0x41)
	g.i32(4)
	g.op(0x6a)
	g.localGet(lp)
	g.op(0x41)
	g.i32(4)
	g.op(0x6a)
	g.localGet(lp)
	g.i32Load(0)
	g.op(0xfc)
	g.u32(0x0a)
	g.u32(0)
	g.u32(0)
	// copy right bytes after left
	g.localGet(out)
	g.op(0x41)
	g.i32(4)
	g.op(0x6a)
	g.localGet(lp)
	g.i32Load(0)
	g.op(0x6a)
	g.localGet(rp)
	g.op(0x41)
	g.i32(4)
	g.op(0x6a)
	g.localGet(rp)
	g.i32Load(0)
	g.op(0xfc)
	g.u32(0x0a)
	g.u32(0)
	g.u32(0)
	// advance heap by 4 + length
	g.op(0x23)
	g.u32(0)
	g.localGet(lenLocal)
	g.op(0x41)
	g.i32(4)
	g.op(0x6a)
	g.op(0x6a)
	g.op(0x24)
	g.u32(0)
	g.localGet(out)
	return wasmI32, nil
}

func errorf(format string, args ...any) error {
	return fmt.Errorf(format, args...)
}
