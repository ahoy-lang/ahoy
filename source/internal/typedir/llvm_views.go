package typedir

import "sort"

// LLVM view support: a view is a descriptor {base, offset, len}. Reads and
// writes go through the base array, so writes through a view are visible to
// the backing storage (matching the legacy backend).

func llvmViewName(t Type) string { return "ahoy_view_" + sanitizeIdent(string(t.Element())) }

func (g *llvmGen) registerViews(views []Type) {
	if g.viewTypes == nil {
		g.viewTypes = map[Type]string{}
	}
	for _, t := range views {
		g.viewTypes[t] = llvmViewName(t)
	}
}

func (g *llvmGen) emitViewSupport(views []Type) {
	sorted := append([]Type(nil), views...)
	sort.Slice(sorted, func(i, j int) bool { return string(sorted[i]) < string(sorted[j]) })
	for _, view := range sorted {
		name := g.viewTypes[view]
		arr := g.arrayTypes[ArrayType(view.Element())]
		if name == "" || arr == "" {
			continue
		}
		elem, err := llvmType(view.Element())
		if err != nil {
			continue
		}
		g.emit("%%%s = type { ptr, i32, i32 }", name)
		g.emit("define ptr @%s_new(ptr %%base, i32 %%start, i32 %%end) {", name)
		g.emit("entry:")
		g.emit("%%v = call ptr @malloc(i64 12)")
		g.emit("%%bp = getelementptr %%%s, ptr %%v, i32 0, i32 0", name)
		g.emit("store ptr %%base, ptr %%bp, align 8")
		g.emit("%%op = getelementptr %%%s, ptr %%v, i32 0, i32 1", name)
		g.emit("store i32 %%start, ptr %%op, align 4")
		g.emit("%%lp = getelementptr %%%s, ptr %%v, i32 0, i32 2", name)
		g.emit("%%len = sub i32 %%end, %%start")
		g.emit("store i32 %%len, ptr %%lp, align 4")
		g.emit("ret ptr %%v")
		g.emit("}")

		g.emit("define i32 @%s_len(ptr %%v) {", name)
		g.emit("entry:")
		g.emit("%%lp = getelementptr %%%s, ptr %%v, i32 0, i32 2", name)
		g.emit("%%len = load i32, ptr %%lp, align 4")
		g.emit("ret i32 %%len")
		g.emit("}")

		g.emit("define %s @%s_get(ptr %%v, i32 %%i) {", elem, name)
		g.emit("entry:")
		g.emit("%%bp = getelementptr %%%s, ptr %%v, i32 0, i32 0", name)
		g.emit("%%op = getelementptr %%%s, ptr %%v, i32 0, i32 1", name)
		g.emit("%%base = load ptr, ptr %%bp, align 8")
		g.emit("%%offset = load i32, ptr %%op, align 4")
		g.emit("%%idx = add i32 %%offset, %%i")
		g.emit("%%v2 = call %s @%s_get(ptr %%base, i32 %%idx)", elem, arr)
		g.emit("ret %s %%v2", elem)
		g.emit("}")

		g.emit("define void @%s_set(ptr %%v, i32 %%i, %s %%value) {", name, elem)
		g.emit("entry:")
		g.emit("%%bp = getelementptr %%%s, ptr %%v, i32 0, i32 0", name)
		g.emit("%%op = getelementptr %%%s, ptr %%v, i32 0, i32 1", name)
		g.emit("%%base = load ptr, ptr %%bp, align 8")
		g.emit("%%offset = load i32, ptr %%op, align 4")
		g.emit("%%idx = add i32 %%offset, %%i")
		g.emit("call void @%s_set(ptr %%base, i32 %%idx, %s %%value)", arr, elem)
		g.emit("ret void")
		g.emit("}")
		g.emit("")
	}
}
