package main

import (
	"fmt"
	"strings"
)

// Checked arithmetic (production-parity 15.6).
//
// Two surfaces share the same runtime helpers:
//   - the opt-in -checked-arith build mode instruments every + - * / % on
//     int and i8/u8/i16/u16/i32/u32/i64/u64 with range/zero checks;
//   - explicit builtins (checked_add(a, b) for int, checked_add_i64(a, b)
//     and friends for every fixed width) call the same helpers regardless
//     of the build flag.
//
// Default builds stay unchecked and keep the platform's C two's-complement
// wraparound semantics. Overflowing constant expressions remain compile-time
// errors independently of both mechanisms.

type checkedWidth struct {
	name    string // Ahoy type / builtin suffix: int, i8, u8, ...
	ctype   string // C type in the generated program
	signed  bool
	bits    int
	minLit  string
	maxLit  string
	isPlain bool // true for Ahoy's 32-bit "int"
}

var checkedWidths = []checkedWidth{
	{name: "i8", ctype: "int8_t", signed: true, bits: 8, minLit: "(-128LL)", maxLit: "127LL"},
	{name: "u8", ctype: "uint8_t", signed: false, bits: 8, maxLit: "255ULL"},
	{name: "i16", ctype: "int16_t", signed: true, bits: 16, minLit: "(-32768LL)", maxLit: "32767LL"},
	{name: "u16", ctype: "uint16_t", signed: false, bits: 16, maxLit: "65535ULL"},
	{name: "i32", ctype: "int32_t", signed: true, bits: 32, minLit: "(-2147483648LL)", maxLit: "2147483647LL"},
	{name: "u32", ctype: "uint32_t", signed: false, bits: 32, maxLit: "4294967295ULL"},
	{name: "i64", ctype: "int64_t", signed: true, bits: 64, minLit: "(-9223372036854775807LL - 1)", maxLit: "9223372036854775807LL"},
	{name: "u64", ctype: "uint64_t", signed: false, bits: 64, maxLit: "18446744073709551615ULL"},
}

var checkedWidthByName = map[string]checkedWidth{}

var checkedOps = []string{"add", "sub", "mul", "div", "mod"}

var checkedOpSymbols = map[string]string{
	"add": "+", "sub": "-", "mul": "*", "div": "/", "mod": "%",
}

var checkedSymbolOp = map[string]string{
	"+": "add", "-": "sub", "*": "mul", "/": "div", "%": "mod",
}

var checkedIntHelpers = map[string]string{
	"add": "ahoy_checked_iadd",
	"sub": "ahoy_checked_isub",
	"mul": "ahoy_checked_imul",
	"div": "ahoy_checked_idiv",
	"mod": "ahoy_checked_imod",
}

func init() {
	for _, w := range checkedWidths {
		checkedWidthByName[w.name] = w
	}
}

// checkedHelperName returns the C runtime helper for a width+operation.
// The plain 32-bit int keeps its historical ahoy_checked_iadd family so
// existing generated code and tests stay stable.
func checkedHelperName(widthName, op string) string {
	if widthName == "int" {
		return checkedIntHelpers[op]
	}
	return "ahoy_checked_" + op + "_" + widthName
}

// checkedArithHelperForType maps a binary operator and an inferred Ahoy type
// to the runtime helper used by -checked-arith.
func checkedArithHelperForType(typeName, symbol string) string {
	op, ok := checkedSymbolOp[symbol]
	if !ok {
		return ""
	}
	typeName = strings.TrimSpace(typeName)
	if typeName == "int" {
		return checkedIntHelpers[op]
	}
	if _, ok := checkedWidthByName[typeName]; ok {
		return checkedHelperName(typeName, op)
	}
	return ""
}

// checkedArithTypeSupported reports whether -checked-arith instruments an
// inferred type.
func checkedArithTypeSupported(typeName string) bool {
	typeName = strings.TrimSpace(typeName)
	if typeName == "int" {
		return true
	}
	_, ok := checkedWidthByName[typeName]
	return ok
}

// checkedBuiltinCall describes an explicit checked builtin call.
type checkedBuiltinCall struct {
	name   string
	width  string
	op     string
	helper string
	ctype  string
}

// parseCheckedBuiltin recognizes:
//
//	checked_add, checked_sub, checked_mul, checked_div, checked_mod   (int)
//	checked_<op>_<i8|u8|i16|u16|i32|u32|i64|u64>
//
// `checked_<op>_int` is also accepted as an alias for the plain int form.
func parseCheckedBuiltin(name string) (checkedBuiltinCall, bool) {
	if !strings.HasPrefix(name, "checked_") {
		return checkedBuiltinCall{}, false
	}
	rest := strings.TrimPrefix(name, "checked_")
	for _, op := range checkedOps {
		if rest == op {
			return checkedBuiltinCall{name: name, width: "int", op: op,
				helper: checkedHelperName("int", op), ctype: "int"}, true
		}
		if rest == op+"_int" {
			return checkedBuiltinCall{name: name, width: "int", op: op,
				helper: checkedHelperName("int", op), ctype: "int"}, true
		}
		if strings.HasPrefix(rest, op+"_") {
			w, ok := checkedWidthByName[strings.TrimPrefix(rest, op+"_")]
			if !ok {
				continue
			}
			return checkedBuiltinCall{name: name, width: w.name, op: op,
				helper: checkedHelperName(w.name, op), ctype: w.ctype}, true
		}
	}
	return checkedBuiltinCall{}, false
}

// isCheckedBuiltinName reports whether name is one of the explicit builtins.
func isCheckedBuiltinName(name string) bool {
	_, ok := parseCheckedBuiltin(name)
	return ok
}

// checkedBuiltinDoc describes a builtin for the stdlib registry.
func checkedBuiltinDoc(name string) (string, string, bool) {
	call, ok := parseCheckedBuiltin(name)
	if !ok {
		return "", "", false
	}
	doc := fmt.Sprintf("Checked integer %s; traps on overflow or division by zero regardless of -checked-arith", call.op)
	if call.width == "int" {
		return "int", doc, true
	}
	return call.width, doc, true
}

// getCheckedArithPrototypes is appended to main.h after the historical int
// checked-arithmetic prototypes.
func getCheckedArithPrototypes() string {
	var b strings.Builder
	for _, w := range checkedWidths {
		for _, op := range checkedOps {
			fmt.Fprintf(&b, "%s %s(%s a, %s b);\n", w.ctype, checkedHelperName(w.name, op), w.ctype, w.ctype)
		}
	}
	return b.String()
}

// getCheckedArithImplementation emits the fixed-width helper bodies into the
// runtime section of the generated main translation unit (main.c). The plain
// int family is already part of getArenaImplementation.
func getCheckedArithImplementation() string {
	var b strings.Builder
	b.WriteString("\n/* Checked fixed-width arithmetic (-checked-arith and explicit builtins). */\n")
	for _, w := range checkedWidths {
		b.WriteString(checkedWidthImplementation(w))
	}
	return b.String()
}

func checkedWidthImplementation(w checkedWidth) string {
	var b strings.Builder
	ct := w.ctype
	name := w.name
	// Addition.
	fmt.Fprintf(&b, "%s %s(%s a, %s b) {\n", ct, checkedHelperName(name, "add"), ct, ct)
	switch {
	case w.signed && w.bits < 64:
		fmt.Fprintf(&b, "    long long r = (long long)a + (long long)b;\n")
		fmt.Fprintf(&b, "    if (r < %s || r > %s) ahoy_arith_fail(\"addition\");\n", w.minLit, w.maxLit)
		fmt.Fprintf(&b, "    return (%s)r;\n", ct)
	case w.signed:
		fmt.Fprintf(&b, "    if ((b > 0 && a > %s - b) || (b < 0 && a < %s - b)) ahoy_arith_fail(\"addition\");\n", w.maxLit, w.minLit)
		fmt.Fprintf(&b, "    return (%s)(a + b);\n", ct)
	case w.bits < 64:
		fmt.Fprintf(&b, "    unsigned long long r = (unsigned long long)a + (unsigned long long)b;\n")
		fmt.Fprintf(&b, "    if (r > %s) ahoy_arith_fail(\"addition\");\n", w.maxLit)
		fmt.Fprintf(&b, "    return (%s)r;\n", ct)
	default:
		fmt.Fprintf(&b, "    if (a > %s - b) ahoy_arith_fail(\"addition\");\n", w.maxLit)
		fmt.Fprintf(&b, "    return (%s)(a + b);\n", ct)
	}
	b.WriteString("}\n\n")

	// Subtraction.
	fmt.Fprintf(&b, "%s %s(%s a, %s b) {\n", ct, checkedHelperName(name, "sub"), ct, ct)
	switch {
	case w.signed && w.bits < 64:
		fmt.Fprintf(&b, "    long long r = (long long)a - (long long)b;\n")
		fmt.Fprintf(&b, "    if (r < %s || r > %s) ahoy_arith_fail(\"subtraction\");\n", w.minLit, w.maxLit)
		fmt.Fprintf(&b, "    return (%s)r;\n", ct)
	case w.signed:
		fmt.Fprintf(&b, "    if ((b < 0 && a > %s + b) || (b > 0 && a < %s + b)) ahoy_arith_fail(\"subtraction\");\n", w.maxLit, w.minLit)
		fmt.Fprintf(&b, "    return (%s)(a - b);\n", ct)
	case w.bits < 64:
		fmt.Fprintf(&b, "    unsigned long long ua = (unsigned long long)a, ub = (unsigned long long)b;\n")
		fmt.Fprintf(&b, "    if (ua < ub) ahoy_arith_fail(\"subtraction\");\n")
		fmt.Fprintf(&b, "    return (%s)(ua - ub);\n", ct)
	default:
		fmt.Fprintf(&b, "    if (a < b) ahoy_arith_fail(\"subtraction\");\n")
		fmt.Fprintf(&b, "    return (%s)(a - b);\n", ct)
	}
	b.WriteString("}\n\n")

	// Multiplication.
	fmt.Fprintf(&b, "%s %s(%s a, %s b) {\n", ct, checkedHelperName(name, "mul"), ct, ct)
	switch {
	case w.signed && w.bits < 64:
		fmt.Fprintf(&b, "    long long r = (long long)a * (long long)b;\n")
		fmt.Fprintf(&b, "    if (r < %s || r > %s) ahoy_arith_fail(\"multiplication\");\n", w.minLit, w.maxLit)
		fmt.Fprintf(&b, "    return (%s)r;\n", ct)
	case w.signed:
		fmt.Fprintf(&b, "    if (a == 0 || b == 0) return 0;\n")
		fmt.Fprintf(&b, "    if (a > 0) {\n")
		fmt.Fprintf(&b, "        if (b > 0) { if (a > %s / b) ahoy_arith_fail(\"multiplication\"); }\n", w.maxLit)
		fmt.Fprintf(&b, "        else { if (b < %s / a) ahoy_arith_fail(\"multiplication\"); }\n", w.minLit)
		fmt.Fprintf(&b, "    } else {\n")
		fmt.Fprintf(&b, "        if (b > 0) { if (a < %s / b) ahoy_arith_fail(\"multiplication\"); }\n", w.minLit)
		fmt.Fprintf(&b, "        else { if (a < %s / b) ahoy_arith_fail(\"multiplication\"); }\n", w.maxLit)
		fmt.Fprintf(&b, "    }\n")
		fmt.Fprintf(&b, "    return (%s)(a * b);\n", ct)
	case w.bits < 64:
		fmt.Fprintf(&b, "    unsigned long long r = (unsigned long long)a * (unsigned long long)b;\n")
		fmt.Fprintf(&b, "    if (r > %s) ahoy_arith_fail(\"multiplication\");\n", w.maxLit)
		fmt.Fprintf(&b, "    return (%s)r;\n", ct)
	default:
		fmt.Fprintf(&b, "    if (a != 0 && b > %s / a) ahoy_arith_fail(\"multiplication\");\n", w.maxLit)
		fmt.Fprintf(&b, "    return (%s)(a * b);\n", ct)
	}
	b.WriteString("}\n\n")

	// Division.
	fmt.Fprintf(&b, "%s %s(%s a, %s b) {\n", ct, checkedHelperName(name, "div"), ct, ct)
	if w.signed {
		fmt.Fprintf(&b, "    if (b == 0) ahoy_arith_fail(\"division\");\n")
		fmt.Fprintf(&b, "    if (a == %s && b == -1) ahoy_arith_fail(\"division\");\n", w.minLit)
	} else {
		fmt.Fprintf(&b, "    if (b == 0) ahoy_arith_fail(\"division\");\n")
	}
	fmt.Fprintf(&b, "    return (%s)(a / b);\n", ct)
	b.WriteString("}\n\n")

	// Remainder.
	fmt.Fprintf(&b, "%s %s(%s a, %s b) {\n", ct, checkedHelperName(name, "mod"), ct, ct)
	if w.signed {
		fmt.Fprintf(&b, "    if (b == 0) ahoy_arith_fail(\"remainder\");\n")
		fmt.Fprintf(&b, "    if (a == %s && b == -1) ahoy_arith_fail(\"remainder\");\n", w.minLit)
	} else {
		fmt.Fprintf(&b, "    if (b == 0) ahoy_arith_fail(\"remainder\");\n")
	}
	fmt.Fprintf(&b, "    return (%s)(a %% b);\n", ct)
	b.WriteString("}\n\n")
	return b.String()
}
