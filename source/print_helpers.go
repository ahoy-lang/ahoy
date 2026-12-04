package main

// writeValueFormatRuntime emits the type-aware recursive formatter used by
// print(container). It replaces the old per-container switch helpers, which
// truncated i64 values, printed int 0 as null, and printed nested arrays as
// pointers. Structs are still printed by their generated per-type helpers;
// an aggregate struct slot falls back to its address.
func writeValueFormatRuntime(gen *CodeGenerator) {
	if gen.formatRuntimeEmitted {
		return
	}
	gen.formatRuntimeEmitted = true
	// ahoy_fmt_array reads AhoyArray fields even when the program only
	// prints a dictionary; keep the complete struct in main.h.
	gen.arrayImpls = true
	w := func(s string) { gen.funcDecls.WriteString(s + "\n") }
	w("static void ahoy_fmt_grow(char** buf, size_t* cap, size_t* off, size_t need) {")
	w("    if (*off + need + 1 <= *cap) return;")
	w("    while (*off + need + 1 > *cap) *cap = (*cap ? *cap * 2 : 128);")
	w("    *buf = (char*)ahoy_checked_realloc(*buf, *cap);")
	w("}")
	w("static void ahoy_fmt_put(char** buf, size_t* cap, size_t* off, const char* s) {")
	w("    size_t n = strlen(s);")
	w("    ahoy_fmt_grow(buf, cap, off, n);")
	w("    memcpy(*buf + *off, s, n); *off += n; (*buf)[*off] = 0;")
	w("}")
	w("static void ahoy_fmt_putc(char** buf, size_t* cap, size_t* off, char c) {")
	w("    ahoy_fmt_grow(buf, cap, off, 1); (*buf)[(*off)++] = c; (*buf)[*off] = 0;")
	w("}")
	w("static char* ahoy_fmt_new(void) { char* b = (char*)ahoy_checked_malloc(128); b[0] = 0; return b; }")
	w("static char* ahoy_fmt_quote(const char* s) {")
	w("    char* out = ahoy_fmt_new(); size_t cap = 128, off = 0;")
	w("    ahoy_fmt_putc(&out, &cap, &off, '\"');")
	w("    ahoy_fmt_put(&out, &cap, &off, s != NULL ? s : \"null\");")
	w("    ahoy_fmt_putc(&out, &cap, &off, '\"');")
	w("    return out;")
	w("}")
	w("static char* ahoy_fmt_value(AhoyValueType type, intptr_t value, int depth);")
	w("static char* ahoy_fmt_array(AhoyArray* arr, int depth);")
	w("static char* ahoy_fmt_dict(HashMap* dict, int depth);")
	w("static char* ahoy_fmt_value(AhoyValueType type, intptr_t value, int depth) {")
	w("    char tmp[128];")
	w("    if (depth > 32) return strdup(\"...\");")
	w("    switch (type) {")
	w("        case AHOY_TYPE_STRING: return value ? ahoy_fmt_quote((const char*)value) : strdup(\"null\");")
	w("        case AHOY_TYPE_FLOAT: if (!value) return strdup(\"null\"); snprintf(tmp, sizeof(tmp), \"%f\", *(double*)value); return strdup(tmp);")
	w("        case AHOY_TYPE_CHAR: snprintf(tmp, sizeof(tmp), \"'%c'\", (char)value); return strdup(tmp);")
	w("        case AHOY_TYPE_BOOL: return strdup(value ? \"1\" : \"0\");")
	w("        case AHOY_TYPE_I64: snprintf(tmp, sizeof(tmp), \"%lld\", (long long)value); return strdup(tmp);")
	w("        case AHOY_TYPE_ARRAY: return value ? ahoy_fmt_array((AhoyArray*)value, depth + 1) : strdup(\"null\");")
	w("        case AHOY_TYPE_DICT: return value ? ahoy_fmt_dict((HashMap*)value, depth + 1) : strdup(\"null\");")
	w("        case AHOY_TYPE_STRUCT: snprintf(tmp, sizeof(tmp), \"%p\", (void*)value); return strdup(tmp);")
	w("        default: snprintf(tmp, sizeof(tmp), \"%lld\", (long long)value); return strdup(tmp);")
	w("    }")
	w("}")
	w("static char* ahoy_fmt_array(AhoyArray* arr, int depth) {")
	w("    if (!arr) return strdup(\"null\");")
	w("    char* out = ahoy_fmt_new(); size_t cap = 128, off = 0;")
	w("    ahoy_fmt_putc(&out, &cap, &off, '[');")
	w("    for (size_t i = 0; i < arr->length; i++) {")
	w("        if (i) ahoy_fmt_put(&out, &cap, &off, \", \");")
	w("        AhoyValueType t = arr->types ? arr->types[i] : AHOY_TYPE_INT;")
	w("        char* piece = ahoy_fmt_value(t, arr->data[i], depth);")
	w("        ahoy_fmt_put(&out, &cap, &off, piece); free(piece);")
	w("    }")
	w("    ahoy_fmt_putc(&out, &cap, &off, ']');")
	w("    return out;")
	w("}")
	w("static char* ahoy_fmt_dict(HashMap* dict, int depth) {")
	w("    if (!dict) return strdup(\"null\");")
	w("    char* out = ahoy_fmt_new(); size_t cap = 128, off = 0; int count = 0;")
	w("    ahoy_fmt_putc(&out, &cap, &off, '{');")
	w("    for (size_t i = 0; i < dict->capacity; i++) {")
	w("        for (HashMapEntry* e = dict->buckets[i]; e != NULL; e = e->next) {")
	w("            if (count++) ahoy_fmt_put(&out, &cap, &off, \", \");")
	w("            char* key = ahoy_fmt_quote(e->key);")
	w("            ahoy_fmt_put(&out, &cap, &off, key); free(key);")
	w("            ahoy_fmt_put(&out, &cap, &off, \": \");")
	w("            char* piece;")
	w("            if (e->valueType == AHOY_TYPE_FLOAT && e->value) { char __ftmp[64]; snprintf(__ftmp, sizeof(__ftmp), \"%g\", *(double*)e->value); piece = strdup(__ftmp); }")
	w("            else piece = ahoy_fmt_value(e->valueType, (intptr_t)e->value, depth);")
	w("            ahoy_fmt_put(&out, &cap, &off, piece); free(piece);")
	w("        }")
	w("    }")
	w("    ahoy_fmt_putc(&out, &cap, &off, '}');")
	w("    return out;")
	w("}")
}

// writePrintReserve emits the growable-buffer helper used by every print
// helper. It is idempotent: array and dictionary helpers both need it, but a
// C translation unit may only define it once.
func writePrintReserve(gen *CodeGenerator) {
	if gen.printReserveEmitted {
		return
	}
	gen.printReserveEmitted = true
	gen.funcDecls.WriteString("static void ahoy_print_reserve(char** buf, size_t* cap, size_t off, size_t need) {\n")
	gen.funcDecls.WriteString("    if (off + need <= *cap) return;\n")
	gen.funcDecls.WriteString("    while (off + need > *cap) *cap *= 2;\n")
	gen.funcDecls.WriteString("    *buf = (char*)ahoy_checked_realloc(*buf, *cap);\n")
	gen.funcDecls.WriteString("}\n\n")
}

// appendPrintTo emits a measured, bounds-checked append for one printf
// fragment. args already includes the leading comma and arguments. Both
// snprintf calls use the same format/arguments; no variadic macros are used
// because the Sea backend does not support __VA_ARGS__.
func appendPrintTo(gen *CodeGenerator, format, args string) {
	gen.funcDecls.WriteString("        { int __ahoy_pn = snprintf(NULL, 0, \"" + format + "\"" + args + ");\n")
	gen.funcDecls.WriteString("          ahoy_print_reserve(&buffer, &cap, off, (size_t)__ahoy_pn + 1);\n")
	gen.funcDecls.WriteString("          off += (size_t)sprintf(buffer + off, \"" + format + "\"" + args + "); }\n")
}
