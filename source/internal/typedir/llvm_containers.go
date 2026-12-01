package typedir

import (
	"sort"
	"strings"
)

// LLVM array support: one helper set per element type, emitted at module
// scope. Arrays are reference values (a pointer to a {data,len,cap} struct),
// matching the typed IR's semantics and the C11 backend's runtime.

func llvmArraySize(t Type) int64 {
	switch t {
	case TypeBool, TypeChar, TypeI8, TypeU8:
		return 1
	case TypeI16, TypeU16:
		return 2
	case TypeI64, TypeU64, TypeFloat, TypeDouble, TypeF64, TypeString:
		return 8
	default:
		return 4
	}
}

func llvmArrayName(t Type) string {
	elem := string(t.Element())
	var b strings.Builder
	for _, r := range elem {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return "ahoy_arr_" + b.String()
}

func (g *llvmGen) arrayRuntimeType(t Type) Type {
	if t.IsBuffer() || t.IsView() {
		return ArrayType(t.Element())
	}
	return t
}

func (g *llvmGen) registerArrayTypes(arrays []Type) {
	if g.arrayTypes == nil {
		g.arrayTypes = map[Type]string{}
	}
	for _, arr := range arrays {
		g.arrayTypes[arr] = llvmArrayName(arr)
		if g.formats == nil {
			g.formats = map[string]string{}
		}
		for _, text := range []string{"[", ", ", "]\n", printfSpec(arr.Element())} {
			if _, ok := g.formats[text]; !ok {
				g.formats[text] = ""
			}
		}
	}
}

func (g *llvmGen) emitArrayRuntime(arrays []Type) {
	sorted := append([]Type(nil), arrays...)
	sort.Slice(sorted, func(i, j int) bool { return string(sorted[i]) < string(sorted[j]) })
	g.emit("declare ptr @malloc(i64)")
	g.emit("declare ptr @realloc(ptr, i64)")
	for _, arr := range sorted {
		g.emitArraySupport(arr)
	}
}

func (g *llvmGen) emitArraySupport(arr Type) {
	name := g.arrayTypes[arr]
	lt, _ := llvmType(arr.Element())
	size := llvmArraySize(arr.Element())
	elemFormat := g.formats[printfSpec(arr.Element())]
	lbr := g.formats["["]
	comma := g.formats[", "]
	rbr := g.formats["]\n"]

	g.emit("%%%s = type { ptr, i64, i64 }", name)
	g.emit("define ptr @%s_new(i64 %%n) {", name)
	g.emit("entry:")
	g.emit("%%p = call ptr @malloc(i64 24)")
	g.emit("%%datap = getelementptr %%%s, ptr %%p, i32 0, i32 0", name)
	g.emit("%%lenp = getelementptr %%%s, ptr %%p, i32 0, i32 1", name)
	g.emit("%%capp = getelementptr %%%s, ptr %%p, i32 0, i32 2", name)
	g.emit("%%big = icmp sgt i64 %%n, 1")
	g.emit("%%cap = select i1 %%big, i64 %%n, i64 1")
	g.emit("%%bytes = mul i64 %%cap, %d", size)
	g.emit("%%data = call ptr @malloc(i64 %%bytes)")
	g.emit("store ptr %%data, ptr %%datap, align 8")
	g.emit("store i64 %%n, ptr %%lenp, align 8")
	g.emit("store i64 %%cap, ptr %%capp, align 8")
	g.emit("ret ptr %%p")
	g.emit("}")

	g.emit("define void @%s_push(ptr %%a, %s %%v) {", name, lt)
	g.emit("entry:")
	g.emit("%%datap = getelementptr %%%s, ptr %%a, i32 0, i32 0", name)
	g.emit("%%lenp = getelementptr %%%s, ptr %%a, i32 0, i32 1", name)
	g.emit("%%capp = getelementptr %%%s, ptr %%a, i32 0, i32 2", name)
	g.emit("%%len = load i64, ptr %%lenp, align 8")
	g.emit("%%cap = load i64, ptr %%capp, align 8")
	g.emit("%%full = icmp eq i64 %%len, %%cap")
	g.emit("br i1 %%full, label %%grow, label %%store")
	g.emit("grow:")
	g.emit("%%newcap = mul i64 %%cap, 2")
	g.emit("%%old = load ptr, ptr %%datap, align 8")
	g.emit("%%bytes = mul i64 %%newcap, %d", size)
	g.emit("%%newdata = call ptr @realloc(ptr %%old, i64 %%bytes)")
	g.emit("store ptr %%newdata, ptr %%datap, align 8")
	g.emit("store i64 %%newcap, ptr %%capp, align 8")
	g.emit("br label %%store")
	g.emit("store:")
	g.emit("%%len2 = load i64, ptr %%lenp, align 8")
	g.emit("%%data = load ptr, ptr %%datap, align 8")
	g.emit("%%slot = getelementptr %s, ptr %%data, i64 %%len2", lt)
	g.emit("store %s %%v, ptr %%slot, align %d", lt, llvmAlign(arr.Element()))
	g.emit("%%len3 = add i64 %%len2, 1")
	g.emit("store i64 %%len3, ptr %%lenp, align 8")
	g.emit("ret void")
	g.emit("}")

	// Lengths and indices are pointer-sized (i64 on 64-bit targets), so the
	// helper signatures match the underlying {ptr, i64, i64} struct directly.
	g.emit("define i64 @%s_len(ptr %%a) {", name)
	g.emit("entry:")
	g.emit("%%lenp = getelementptr %%%s, ptr %%a, i32 0, i32 1", name)
	g.emit("%%len = load i64, ptr %%lenp, align 8")
	g.emit("ret i64 %%len")
	g.emit("}")

	g.emit("define %s @%s_get(ptr %%a, i64 %%i) {", lt, name)
	g.emit("entry:")
	g.emit("%%datap = getelementptr %%%s, ptr %%a, i32 0, i32 0", name)
	g.emit("%%data = load ptr, ptr %%datap, align 8")
	g.emit("%%slot = getelementptr %s, ptr %%data, i64 %%i", lt)
	g.emit("%%v = load %s, ptr %%slot, align %d", lt, llvmAlign(arr.Element()))
	g.emit("ret %s %%v", lt)
	g.emit("}")

	g.emit("define void @%s_set(ptr %%a, i64 %%i, %s %%v) {", name, lt)
	g.emit("entry:")
	g.emit("%%datap = getelementptr %%%s, ptr %%a, i32 0, i32 0", name)
	g.emit("%%data = load ptr, ptr %%datap, align 8")
	g.emit("%%slot = getelementptr %s, ptr %%data, i64 %%i", lt)
	g.emit("store %s %%v, ptr %%slot, align %d", lt, llvmAlign(arr.Element()))
	g.emit("ret void")
	g.emit("}")

	g.emit("define void @%s_print(ptr %%a) {", name)
	g.emit("entry:")
	g.emit("%%ip = alloca i64, align 8")
	g.emit("store i64 0, ptr %%ip, align 8")
	g.emit("call i32 (ptr, ...) @printf(ptr @%s)", lbr)
	g.emit("br label %%loop")
	g.emit("loop:")
	g.emit("%%i = load i64, ptr %%ip, align 8")
	g.emit("%%lenp = getelementptr %%%s, ptr %%a, i32 0, i32 1", name)
	g.emit("%%len = load i64, ptr %%lenp, align 8")
	g.emit("%%done = icmp sge i64 %%i, %%len")
	g.emit("br i1 %%done, label %%end, label %%body")
	g.emit("body:")
	g.emit("%%nonzero = icmp ne i64 %%i, 0")
	g.emit("br i1 %%nonzero, label %%sep, label %%value")
	g.emit("sep:")
	g.emit("call i32 (ptr, ...) @printf(ptr @%s)", comma)
	g.emit("br label %%value")
	g.emit("value:")
	g.emit("%%datap = getelementptr %%%s, ptr %%a, i32 0, i32 0", name)
	g.emit("%%data = load ptr, ptr %%datap, align 8")
	g.emit("%%slot = getelementptr %s, ptr %%data, i64 %%i", lt)
	g.emit("%%v = load %s, ptr %%slot, align %d", lt, llvmAlign(arr.Element()))
	g.emit("call i32 (ptr, ...) @printf(ptr @%s, %s %%v)", elemFormat, lt)
	g.emit("%%next = add i64 %%i, 1")
	g.emit("store i64 %%next, ptr %%ip, align 8")
	g.emit("br label %%loop")
	g.emit("end:")
	g.emit("call i32 (ptr, ...) @printf(ptr @%s)", rbr)
	g.emit("ret void")
	g.emit("}")
	g.emit("")
}
