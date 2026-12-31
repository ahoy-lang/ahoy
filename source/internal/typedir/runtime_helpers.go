package typedir

import (
	"fmt"
	"strings"
)

// typedIRAssertRuntimeC is emitted into every typed-IR C11 translation unit.
// It mirrors the legacy backend's assert/arith/seed runtime so `ahoy test`
// diagnostics and `dbg` behave the same on both code generators.
const typedIRAssertRuntimeC = `
/* Assertion and test helpers (typed-IR C11 backend). */
void ahoy_ti_json_escape_write(const char* s) {
    if (!s) return;
    for (; *s; s++) {
        unsigned char c = (unsigned char)*s;
        if (c == '"' || c == '\\') { fputc('\\', stderr); fputc((int)c, stderr); }
        else if (c == '\n') fputs("\\n", stderr);
        else if (c == '\r') fputs("\\r", stderr);
        else if (c == '\t') fputs("\\t", stderr);
        else if (c < 0x20) fprintf(stderr, "\\u%04x", (unsigned)c);
        else fputc((int)c, stderr);
    }
}
void ahoy_ti_assert_begin(const char* expr, const char* file, int line, const char* func) {
    if (getenv("AHOY_CRASH_JSON") != NULL) {
        fputs("{\"event\":\"assert\",\"file\":\"", stderr);
        ahoy_ti_json_escape_write(file);
        fprintf(stderr, "\",\"line\":%d,\"function\":\"", line);
        ahoy_ti_json_escape_write(func);
        fputs("\",\"expression\":\"", stderr);
        ahoy_ti_json_escape_write(expr);
        fputs("\"}\n", stderr);
    }
    fputs("RUNTIME ERROR: assertion failed at ", stderr);
    if (file != NULL && file[0] != '\0') fprintf(stderr, "%s:%d", file, line);
    else fputs("(unknown location)", stderr);
    if (func != NULL && func[0] != '\0') fprintf(stderr, " in %s", func);
    fputs(": ", stderr);
    fputs((expr != NULL && expr[0] != '\0') ? expr : "assert", stderr);
}
void ahoy_ti_assert_fail(const char* expr, const char* file, int line, const char* func) {
    ahoy_ti_assert_begin(expr, file, line, func);
    fputc('\n', stderr);
    fflush(stderr);
    exit(1);
}
void ahoy_ti_assert_fail_int(const char* expr, const char* file, int line, const char* func, long long left, long long right) {
    ahoy_ti_assert_begin(expr, file, line, func);
    fprintf(stderr, "\n  left: %lld\n  right: %lld\n", left, right);
    fflush(stderr);
    exit(1);
}
void ahoy_ti_assert_fail_uint(const char* expr, const char* file, int line, const char* func, unsigned long long left, unsigned long long right) {
    ahoy_ti_assert_begin(expr, file, line, func);
    fprintf(stderr, "\n  left: %llu\n  right: %llu\n", left, right);
    fflush(stderr);
    exit(1);
}
void ahoy_ti_assert_fail_float(const char* expr, const char* file, int line, const char* func, double left, double right) {
    ahoy_ti_assert_begin(expr, file, line, func);
    fprintf(stderr, "\n  left: %g\n  right: %g\n", left, right);
    fflush(stderr);
    exit(1);
}
void ahoy_ti_assert_fail_str(const char* expr, const char* file, int line, const char* func, const char* left, const char* right) {
    ahoy_ti_assert_begin(expr, file, line, func);
    fprintf(stderr, "\n  left: %s\n  right: %s\n", left ? left : "(null)", right ? right : "(null)");
    fflush(stderr);
    exit(1);
}
int ahoy_ti_test_seed(void) {
    const char* s = getenv("AHOY_TEST_SEED");
    if (s == NULL || s[0] == '\0') return 0;
    return (int)strtol(s, NULL, 10);
}
`

// emitRuntimeHelpers writes the shared runtime helpers into the preamble.
// Always present: assert + test_seed. Checked arithmetic helpers only when the
// flag is on (the preamble option marker still records the flag for caches).
func (g *c11Gen) emitRuntimeHelpers() {
	g.out.WriteString(typedIRAssertRuntimeC)
	if runtimeOptions.CheckedArith {
		g.out.WriteString(tiCheckedRuntimeC())
	}
	g.line("")
}

// assertCompareOperands returns the two operands of a simple comparison, also
// unwrapping `not (a is b)` so `assert x is not 6` still reports both values.
func assertCompareOperands(cond *Expr) (*Expr, *Expr) {
	for cond != nil && cond.Kind == ExprUnary && cond.Value == "not" && len(cond.Args) == 1 {
		cond = cond.Args[0]
	}
	if cond == nil || cond.Kind != ExprBinary || len(cond.Args) != 2 {
		return nil, nil
	}
	switch cond.Value {
	case "is", "<", ">", "<=", ">=":
		return cond.Args[0], cond.Args[1]
	}
	return nil, nil
}

// assertScalarKind classifies a comparison operand for the helper that prints
// both values. Anything else returns "" (text-only message).
func assertScalarKind(t Type) string {
	switch t {
	case TypeInt, TypeI8, TypeI16, TypeI32, TypeI64, TypeChar, TypeBool:
		return "int"
	case TypeU8, TypeU16, TypeU32, TypeU64:
		return "uint"
	case TypeFloat, TypeDouble, TypeF32, TypeF64:
		return "float"
	case TypeString:
		return "str"
	}
	return ""
}

func assertCast(kind string) string {
	switch kind {
	case "int":
		return "(long long)"
	case "uint":
		return "(unsigned long long)"
	case "float":
		return "(double)"
	}
	return ""
}

// dbgCall emits dbg(expr): evaluate once, log "file:line: expr = value" to
// stderr in debug mode, and yield the value. Release mode only evaluates it.
func (g *c11Gen) dbgCall(expr *Expr) (string, error) {
	if len(expr.Args) != 1 {
		return "", &Error{Pos: expr.Position, Msg: "dbg takes exactly one argument: dbg(expr)"}
	}
	value, err := g.expr(expr.Args[0])
	if err != nil {
		return "", err
	}
	if !runtimeOptions.Dbg {
		return value, nil
	}
	typ := expr.Type
	tmp := g.newTemp(typ)
	g.line("%s %s = %s;", g.cType(typ), tmp, value)
	label := expr.Text
	if label == "" {
		label = typ.String()
	}
	line := expr.Position.Line
	if line <= 0 {
		line = 1
	}
	g.line("fprintf(stderr, \"%%s:%%d: %%s = \", %s, %d, %s);",
		g.quoteCString(g.crashDisplayFile(expr.Position.File)), line, g.quoteCString(label))
	switch typ {
	case TypeString:
		g.line("fprintf(stderr, \"%%s\\n\", %s ? %s : \"(null)\");", tmp, tmp)
	case TypeBool:
		g.line("fprintf(stderr, \"%%s\\n\", %s ? \"true\" : \"false\");", tmp)
	case TypeChar:
		g.line("fprintf(stderr, \"%%c\\n\", (int)(%s));", tmp)
	default:
		if typ.IsScalar() {
			format, printed := printFormat(typ, tmp)
			g.line("fprintf(stderr, %s, %s);", g.quoteCString(format+"\n"), printed)
		} else {
			g.line("fprintf(stderr, \"<%%s>\\n\", %s);", g.quoteCString(typ.String()))
		}
	}
	return tmp, nil
}

// assertCall emits the Ahoy-native assertion check: expression text,
// file:line, function and (for simple comparisons) both operand values.
func (g *c11Gen) assertCall(expr *Expr) (string, error) {
	if len(expr.Args) != 1 {
		return "", &Error{Pos: expr.Position, Msg: "assert needs a condition"}
	}
	cond := expr.Args[0]
	condVal, err := g.expr(cond)
	if err != nil {
		return "", err
	}
	line := expr.Position.Line
	if line <= 0 {
		line = 1
	}
	text := expr.Text
	file := g.crashDisplayFile(expr.Position.File)
	lhs, rhs := assertCompareOperands(cond)
	kindL, kindR := "", ""
	if lhs != nil && rhs != nil {
		kindL, kindR = assertScalarKind(lhs.Type), assertScalarKind(rhs.Type)
	}
	g.line("if (!(%s)) {", condVal)
	g.indent++
	if kindL != "" && kindL == kindR {
		lv, err := g.expr(lhs)
		if err != nil {
			g.indent--
			return "", err
		}
		rv, err := g.expr(rhs)
		if err != nil {
			g.indent--
			return "", err
		}
		cast := assertCast(kindL)
		g.line("ahoy_ti_assert_fail_%s(%s, %s, %d, %s, %s(%s), %s(%s));",
			kindL, g.quoteCString(text), g.quoteCString(file), line, g.quoteCString(g.currentFunc),
			cast, lv, cast, rv)
	} else {
		g.line("ahoy_ti_assert_fail(%s, %s, %d, %s);",
			g.quoteCString(text), g.quoteCString(file), line, g.quoteCString(g.currentFunc))
	}
	g.indent--
	g.line("}")
	return "", nil
}

// ---- -checked-arith helpers ------------------------------------------------

type tiCheckedWidth struct {
	name   string // Ahoy type spelling: int, i8, u8, ...
	ctype  string // C type
	signed bool
	bits   int
	minLit string
	maxLit string
}

var tiCheckedWidths = []tiCheckedWidth{
	{name: "int", ctype: "int", signed: true, bits: 32, minLit: "(-2147483648LL)", maxLit: "2147483647LL"},
	{name: "i8", ctype: "int8_t", signed: true, bits: 8, minLit: "(-128LL)", maxLit: "127LL"},
	{name: "u8", ctype: "uint8_t", signed: false, bits: 8, maxLit: "255ULL"},
	{name: "i16", ctype: "int16_t", signed: true, bits: 16, minLit: "(-32768LL)", maxLit: "32767LL"},
	{name: "u16", ctype: "uint16_t", signed: false, bits: 16, maxLit: "65535ULL"},
	{name: "i32", ctype: "int32_t", signed: true, bits: 32, minLit: "(-2147483648LL)", maxLit: "2147483647LL"},
	{name: "u32", ctype: "uint32_t", signed: false, bits: 32, maxLit: "4294967295ULL"},
	{name: "i64", ctype: "int64_t", signed: true, bits: 64, minLit: "(-9223372036854775807LL - 1)", maxLit: "9223372036854775807LL"},
	{name: "u64", ctype: "uint64_t", signed: false, bits: 64, maxLit: "18446744073709551615ULL"},
}

var tiCheckedWidthByName = map[string]tiCheckedWidth{}

var tiCheckedOps = []string{"add", "sub", "mul", "div", "mod"}

var tiCheckedOpForSymbol = map[string]string{
	"+": "add", "-": "sub", "*": "mul", "/": "div", "%": "mod",
}

func init() {
	for _, w := range tiCheckedWidths {
		tiCheckedWidthByName[w.name] = w
	}
}

func tiCheckedHelperName(width, op string) string {
	return "ahoy_ti_ched_" + op + "_" + width
}

func tiCheckedRuntimeC() string {
	var b strings.Builder
	b.WriteString("\n/* -checked-arith helpers (typed-IR C11 backend). */\n")
	b.WriteString("void ahoy_ti_arith_fail(const char* op, const char* file, int line, long long a, long long b, int is_unsigned) {\n")
	b.WriteString("    if (getenv(\"AHOY_CRASH_JSON\") != NULL) {\n")
	b.WriteString("        fprintf(stderr, \"{\\\"event\\\":\\\"trap\\\",\\\"kind\\\":\\\"integer_overflow\\\",\\\"operation\\\":\\\"%s\\\",\\\"file\\\":\\\"%s\\\",\\\"line\\\":%d,\\\"left\\\":%lld,\\\"right\\\":%lld}\\n\", op, file ? file : \"\", line, a, b);\n")
	b.WriteString("    }\n")
	b.WriteString("    if (is_unsigned) {\n")
	b.WriteString("        fprintf(stderr, \"RUNTIME ERROR: integer %s overflow or division by zero at %s:%d (left %llu, right %llu)\\n\", op, file ? file : \"\", line, (unsigned long long)a, (unsigned long long)b);\n")
	b.WriteString("    } else {\n")
	b.WriteString("        fprintf(stderr, \"RUNTIME ERROR: integer %s overflow or division by zero at %s:%d (left %lld, right %lld)\\n\", op, file ? file : \"\", line, a, b);\n")
	b.WriteString("    }\n")
	b.WriteString("    fflush(stderr);\n")
	b.WriteString("    exit(1);\n")
	b.WriteString("}\n")
	for _, w := range tiCheckedWidths {
		for _, op := range tiCheckedOps {
			b.WriteString(tiCheckedWidthImplementation(w, op))
		}
	}
	return b.String()
}

func tiCheckedWidthImplementation(w tiCheckedWidth, op string) string {
	var b strings.Builder
	ct, name := w.ctype, w.name
	fmt.Fprintf(&b, "%s %s(%s a, %s b, const char* file, int line) {\n", ct, tiCheckedHelperName(name, op), ct, ct)
	unsignedLit := 0
	if !w.signed {
		unsignedLit = 1
	}
	fail := func(word string) string {
		return fmt.Sprintf("ahoy_ti_arith_fail(\"%s\", file, line, (long long)a, (long long)b, %d)", word, unsignedLit)
	}
	switch op {
	case "add":
		switch {
		case w.signed && w.bits < 64:
			fmt.Fprintf(&b, "    long long r = (long long)a + (long long)b;\n")
			fmt.Fprintf(&b, "    if (r < %s || r > %s) %s;\n", w.minLit, w.maxLit, fail("addition"))
			fmt.Fprintf(&b, "    return (%s)r;\n", ct)
		case w.signed:
			fmt.Fprintf(&b, "    if ((b > 0 && a > %s - b) || (b < 0 && a < %s - b)) %s;\n", w.maxLit, w.minLit, fail("addition"))
			fmt.Fprintf(&b, "    return (%s)(a + b);\n", ct)
		case w.bits < 64:
			fmt.Fprintf(&b, "    unsigned long long r = (unsigned long long)a + (unsigned long long)b;\n")
			fmt.Fprintf(&b, "    if (r > %s) %s;\n", w.maxLit, fail("addition"))
			fmt.Fprintf(&b, "    return (%s)r;\n", ct)
		default:
			fmt.Fprintf(&b, "    if (a > %s - b) %s;\n", w.maxLit, fail("addition"))
			fmt.Fprintf(&b, "    return (%s)(a + b);\n", ct)
		}
	case "sub":
		switch {
		case w.signed && w.bits < 64:
			fmt.Fprintf(&b, "    long long r = (long long)a - (long long)b;\n")
			fmt.Fprintf(&b, "    if (r < %s || r > %s) %s;\n", w.minLit, w.maxLit, fail("subtraction"))
			fmt.Fprintf(&b, "    return (%s)r;\n", ct)
		case w.signed:
			fmt.Fprintf(&b, "    if ((b < 0 && a > %s + b) || (b > 0 && a < %s + b)) %s;\n", w.maxLit, w.minLit, fail("subtraction"))
			fmt.Fprintf(&b, "    return (%s)(a - b);\n", ct)
		case w.bits < 64:
			fmt.Fprintf(&b, "    unsigned long long ua = (unsigned long long)a, ub = (unsigned long long)b;\n")
			fmt.Fprintf(&b, "    if (ua < ub) %s;\n", fail("subtraction"))
			fmt.Fprintf(&b, "    return (%s)(ua - ub);\n", ct)
		default:
			fmt.Fprintf(&b, "    if (a < b) %s;\n", fail("subtraction"))
			fmt.Fprintf(&b, "    return (%s)(a - b);\n", ct)
		}
	case "mul":
		switch {
		case w.signed && w.bits < 64:
			fmt.Fprintf(&b, "    long long r = (long long)a * (long long)b;\n")
			fmt.Fprintf(&b, "    if (r < %s || r > %s) %s;\n", w.minLit, w.maxLit, fail("multiplication"))
			fmt.Fprintf(&b, "    return (%s)r;\n", ct)
		case w.signed:
			fmt.Fprintf(&b, "    if (a == 0 || b == 0) return 0;\n")
			fmt.Fprintf(&b, "    if (a > 0) {\n")
			fmt.Fprintf(&b, "        if (b > 0) { if (a > %s / b) %s; }\n", w.maxLit, fail("multiplication"))
			fmt.Fprintf(&b, "        else { if (b < %s / a) %s; }\n", w.minLit, fail("multiplication"))
			fmt.Fprintf(&b, "    } else {\n")
			fmt.Fprintf(&b, "        if (b > 0) { if (a < %s / b) %s; }\n", w.minLit, fail("multiplication"))
			fmt.Fprintf(&b, "        else { if (a < %s / b) %s; }\n", w.maxLit, fail("multiplication"))
			fmt.Fprintf(&b, "    }\n")
			fmt.Fprintf(&b, "    return (%s)(a * b);\n", ct)
		case w.bits < 64:
			fmt.Fprintf(&b, "    unsigned long long r = (unsigned long long)a * (unsigned long long)b;\n")
			fmt.Fprintf(&b, "    if (r > %s) %s;\n", w.maxLit, fail("multiplication"))
			fmt.Fprintf(&b, "    return (%s)r;\n", ct)
		default:
			fmt.Fprintf(&b, "    if (a != 0 && b > %s / a) %s;\n", w.maxLit, fail("multiplication"))
			fmt.Fprintf(&b, "    return (%s)(a * b);\n", ct)
		}
	case "div":
		if w.signed {
			fmt.Fprintf(&b, "    if (b == 0) %s;\n", fail("division"))
			fmt.Fprintf(&b, "    if (a == %s && b == -1) %s;\n", w.minLit, fail("division"))
		} else {
			fmt.Fprintf(&b, "    if (b == 0) %s;\n", fail("division"))
		}
		fmt.Fprintf(&b, "    return (%s)(a / b);\n", ct)
	case "mod":
		if w.signed {
			fmt.Fprintf(&b, "    if (b == 0) %s;\n", fail("remainder"))
			fmt.Fprintf(&b, "    if (a == %s && b == -1) %s;\n", w.minLit, fail("remainder"))
		} else {
			fmt.Fprintf(&b, "    if (b == 0) %s;\n", fail("remainder"))
		}
		fmt.Fprintf(&b, "    return (%s)(a %% b);\n", ct)
	}
	b.WriteString("}\n")
	return b.String()
}
