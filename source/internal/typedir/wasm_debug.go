package typedir

import (
	"encoding/binary"
	"path/filepath"
)

// WASM crash-location parity with the C11 backend's
// __ahoy_file/__ahoy_line/__ahoy_func stores.
//
// WASM has no signals for the host to intercept, so the location is exposed as
// an exported table instead of three mutable string globals. Each statement
// stores a small integer index into the mutable `__ahoy_loc` global. The
// immutable `__ahoy_loc_table` global points at a data-segment table whose
// entries are five little-endian i32 words:
//
//	filePtr, fileLen, line, funcPtr, funcLen
//
// The file and function names are ordinary string-data entries, so a host can
// read a trap/crash location as:
//
//	idx  = __ahoy_loc.value
//	base = __ahoy_loc_table.value + idx*20
//	file = memory[filePtr:filePtr+fileLen], line, func = memory[funcPtr:...]
//
// The exported globals are documented in the wasmRunner test harness, which
// uses them to add `file:line in func` to the ahoy_crash error.

const wasmLocationEntrySize = 20
const wasmLocGlobal = 1
const wasmLocTableGlobal = 2

type wasmLocKey struct {
	file string
	fn   string
	line int
}

type wasmLocation struct {
	filePtr uint32
	fileLen uint32
	line    uint32
	funcPtr uint32
	funcLen uint32
}

// internString adds a string to linear memory once and returns its offset.
func (g *wasmGen) internString(value string) uint32 {
	if offset, ok := g.stringData[value]; ok {
		return offset
	}
	offset := g.nextStringOffset
	g.stringData[value] = offset
	g.nextStringOffset += uint32(len(value)) + 1
	return offset
}

// trackLocation records the current Ahoy statement position and emits the
// global.set that makes it the active crash location.
func (g *wasmGen) trackLocation(pos Position) {
	if pos.Line <= 0 || g.current == nil {
		return
	}
	file := filepath.Base(pos.File)
	if file == "" {
		file = "program.ahoy"
	}
	name := g.current.Name
	key := wasmLocKey{file: file, fn: name, line: pos.Line}
	index, ok := g.locationIndex[key]
	if !ok {
		filePtr := g.internString(file)
		namePtr := g.internString(name)
		index = uint32(len(g.locations))
		g.locations = append(g.locations, wasmLocation{
			filePtr: filePtr,
			fileLen: uint32(len(file)),
			line:    uint32(pos.Line),
			funcPtr: namePtr,
			funcLen: uint32(len(name)),
		})
		g.locationIndex[key] = index
	}
	g.op(0x41) // i32.const index
	g.i32(int32(index))
	g.op(0x24) // global.set __ahoy_loc
	g.u32(wasmLocGlobal)
}

// wasmLocationTableBytes serializes the location table for the data section.
func wasmLocationTableBytes(locations []wasmLocation) []byte {
	out := make([]byte, 0, len(locations)*wasmLocationEntrySize)
	var word [4]byte
	for _, loc := range locations {
		for _, value := range []uint32{loc.filePtr, loc.fileLen, loc.line, loc.funcPtr, loc.funcLen} {
			binary.LittleEndian.PutUint32(word[:], value)
			out = append(out, word[:]...)
		}
	}
	return out
}
