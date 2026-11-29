package typedir

import "sort"

// Minimal LLVM dictionary runtime for string -> scalar maps: an insertion
// ordered array of {key,value} pairs with linear lookup, matching the C11
// backend's observable keyed access semantics for the common case.

func llvmDictName(t Type) string {
	key, value := t.DictParts()
	return "ahoy_dict_" + sanitizeIdent(string(key)) + "_" + sanitizeIdent(string(value))
}

func (g *llvmGen) registerDicts(dicts []Type) {
	if g.dictTypes == nil {
		g.dictTypes = map[Type]string{}
	}
	for _, t := range dicts {
		g.dictTypes[t] = llvmDictName(t)
	}
}

func (g *llvmGen) emitDictRuntime(dicts []Type) {
	sorted := append([]Type(nil), dicts...)
	sort.Slice(sorted, func(i, j int) bool { return string(sorted[i]) < string(sorted[j]) })
	for _, typ := range sorted {
		_, value := typ.DictParts()
		if !value.IsInteger() && value != TypeString && !value.IsFloat() {
			continue
		}
		g.emitDictSupport(typ)
	}
}

func (g *llvmGen) emitDictSupport(typ Type) {
	name := g.dictTypes[typ]
	_, value := typ.DictParts()
	lt, _ := llvmType(value)
	g.emit("%%%s_entry = type { ptr, %s }", name, lt)
	g.emit("%%%s = type { ptr, i64, i64 }", name)
	g.emit("define ptr @%s_new() {", name)
	g.emit("entry:")
	g.emit("%%p = call ptr @malloc(i64 24)")
	g.emit("%%datap = getelementptr %%%s, ptr %%p, i32 0, i32 0", name)
	g.emit("store ptr null, ptr %%datap, align 8")
	g.emit("%%lenp = getelementptr %%%s, ptr %%p, i32 0, i32 1", name)
	g.emit("store i64 0, ptr %%lenp, align 8")
	g.emit("%%capp = getelementptr %%%s, ptr %%p, i32 0, i32 2", name)
	g.emit("store i64 0, ptr %%capp, align 8")
	g.emit("ret ptr %%p")
	g.emit("}")

	g.emit("define void @%s_set(ptr %%d, ptr %%k, %s %%v) {", name, lt)
	g.emit("entry:")
	g.emit("%%datap = getelementptr %%%s, ptr %%d, i32 0, i32 0", name)
	g.emit("%%lenp = getelementptr %%%s, ptr %%d, i32 0, i32 1", name)
	g.emit("%%len = load i64, ptr %%lenp, align 8")
	g.emit("%%i = alloca i64, align 8")
	g.emit("store i64 0, ptr %%i, align 8")
	g.emit("br label %%loop")
	g.emit("loop:")
	g.emit("%%cur = load i64, ptr %%i, align 8")
	g.emit("%%done = icmp sge i64 %%cur, %%len")
	g.emit("br i1 %%done, label %%append, label %%check")
	g.emit("check:")
	g.emit("%%data = load ptr, ptr %%datap, align 8")
	g.emit("%%slot = getelementptr %%%s_entry, ptr %%data, i64 %%cur", name)
	g.emit("%%keyp = getelementptr %%%s_entry, ptr %%slot, i32 0, i32 0", name)
	g.emit("%%oldk = load ptr, ptr %%keyp, align 8")
	g.emit("%%same = call i32 @strcmp(ptr %%oldk, ptr %%k)")
	g.emit("%%match = icmp eq i32 %%same, 0")
	g.emit("br i1 %%match, label %%replace, label %%next")
	g.emit("replace:")
	g.emit("%%valp = getelementptr %%%s_entry, ptr %%slot, i32 0, i32 1", name)
	g.emit("store %s %%v, ptr %%valp, align 8", lt)
	g.emit("ret void")
	g.emit("next:")
	g.emit("%%n1 = add i64 %%cur, 1")
	g.emit("store i64 %%n1, ptr %%i, align 8")
	g.emit("br label %%loop")
	g.emit("append:")
	g.emit("%%capp = getelementptr %%%s, ptr %%d, i32 0, i32 2", name)
	g.emit("%%cap = load i64, ptr %%capp, align 8")
	g.emit("%%big = icmp eq i64 %%len, %%cap")
	g.emit("br i1 %%big, label %%grow, label %%store")
	g.emit("grow:")
	g.emit("%%newcap = add i64 %%cap, 8")
	g.emit("%%bytes = mul i64 %%newcap, %d", 8+llvmAlign(value))
	g.emit("%%olddata = load ptr, ptr %%datap, align 8")
	g.emit("%%newdata = call ptr @realloc(ptr %%olddata, i64 %%bytes)")
	g.emit("store ptr %%newdata, ptr %%datap, align 8")
	g.emit("store i64 %%newcap, ptr %%capp, align 8")
	g.emit("br label %%store")
	g.emit("store:")
	g.emit("%%data2 = load ptr, ptr %%datap, align 8")
	g.emit("%%appslot = getelementptr %%%s_entry, ptr %%data2, i64 %%len", name)
	g.emit("%%kp = getelementptr %%%s_entry, ptr %%appslot, i32 0, i32 0", name)
	g.emit("store ptr %%k, ptr %%kp, align 8")
	g.emit("%%vp = getelementptr %%%s_entry, ptr %%appslot, i32 0, i32 1", name)
	g.emit("store %s %%v, ptr %%vp, align 8", lt)
	g.emit("%%len2 = add i64 %%len, 1")
	g.emit("store i64 %%len2, ptr %%lenp, align 8")
	g.emit("ret void")
	g.emit("}")

	g.emit("define %s @%s_get(ptr %%d, ptr %%k) {", lt, name)
	g.emit("entry:")
	g.emit("%%lenp = getelementptr %%%s, ptr %%d, i32 0, i32 1", name)
	g.emit("%%len = load i64, ptr %%lenp, align 8")
	g.emit("%%i = alloca i64, align 8")
	g.emit("store i64 0, ptr %%i, align 8")
	g.emit("br label %%loop")
	g.emit("loop:")
	g.emit("%%cur = load i64, ptr %%i, align 8")
	g.emit("%%done = icmp sge i64 %%cur, %%len")
	g.emit("br i1 %%done, label %%missing, label %%check")
	g.emit("check:")
	g.emit("%%datap = getelementptr %%%s, ptr %%d, i32 0, i32 0", name)
	g.emit("%%data = load ptr, ptr %%datap, align 8")
	g.emit("%%slot = getelementptr %%%s_entry, ptr %%data, i64 %%cur", name)
	g.emit("%%keyp = getelementptr %%%s_entry, ptr %%slot, i32 0, i32 0", name)
	g.emit("%%oldk = load ptr, ptr %%keyp, align 8")
	g.emit("%%same = call i32 @strcmp(ptr %%oldk, ptr %%k)")
	g.emit("%%match = icmp eq i32 %%same, 0")
	g.emit("br i1 %%match, label %%found, label %%next")
	g.emit("found:")
	g.emit("%%valp = getelementptr %%%s_entry, ptr %%slot, i32 0, i32 1", name)
	g.emit("%%v = load %s, ptr %%valp, align 8", lt)
	g.emit("ret %s %%v", lt)
	g.emit("next:")
	g.emit("%%n1 = add i64 %%cur, 1")
	g.emit("store i64 %%n1, ptr %%i, align 8")
	g.emit("br label %%loop")
	g.emit("missing:")
	g.emit("ret %s zeroinitializer", lt)
	g.emit("}")

	g.emit("define i32 @%s_len(ptr %%d) {", name)
	g.emit("entry:")
	g.emit("%%lenp = getelementptr %%%s, ptr %%d, i32 0, i32 1", name)
	g.emit("%%len = load i64, ptr %%lenp, align 8")
	g.emit("%%ret = trunc i64 %%len to i32")
	g.emit("ret i32 %%ret")
	g.emit("}")
	g.emit("")
}
