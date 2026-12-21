package main

// fstringSpecHelpers is emitted once per translation unit when an f-string
// interpolation carries a Python-style format spec (`{x:.2f}`, `{n:>8,d}`,
// `{n:#06x}`, `{s:.12}`). The outer f-string still uses the existing sized
// sprintf helper; only formatted arguments call these small C helpers.
const fstringSpecHelpers = `
typedef struct AhoyFmtSpec {
    char fill;
    char align;
    char sign;
    char grouping;
    char type;
    int alt;
    int zero;
    int width;
    int precision;
} AhoyFmtSpec;

char* ahoy_fmt_f64(double v, const char* spec);
char* ahoy_fmt_str(const char* text, const char* spec);

static void ahoy_fmt_parse(const char* spec, AhoyFmtSpec* f) {
    memset(f, 0, sizeof(*f));
    f->fill = ' ';
    f->precision = -1;
    const char* p = spec ? spec : "";
    if (p[0] && p[1] && strchr("<>=^", p[1])) {
        f->fill = p[0];
        f->align = p[1];
        p += 2;
    } else if (p[0] && strchr("<>=^", p[0])) {
        f->align = p[0];
        p++;
    }
    if (*p == '+' || *p == '-' || *p == ' ') f->sign = *p++;
    if (*p == '#') { f->alt = 1; p++; }
    if (*p == '0') { f->zero = 1; p++; }
    while (*p >= '0' && *p <= '9') { f->width = f->width * 10 + (*p - '0'); p++; }
    if (*p == ',' || *p == '_') f->grouping = *p++;
    if (*p == '.') {
        p++;
        f->precision = 0;
        while (*p >= '0' && *p <= '9') { f->precision = f->precision * 10 + (*p - '0'); p++; }
    }
    if (*p) f->type = *p;
}

static char* ahoy_fmt_dup_n(const char* s, size_t n) {
    char* out = (char*)ahoy_checked_malloc(n + 1);
    if (n) memcpy(out, s, n);
    out[n] = 0;
    return out;
}

static int ahoy_fmt_utf8_chars(const char* s) {
    int n = 0;
    if (!s) return 0;
    for (; *s; s++) if (((unsigned char)*s & 0xC0) != 0x80) n++;
    return n;
}

// ahoy_fmt_pad applies width/fill/alignment after the body has been rendered.
// prefix is the length of a sign or base prefix that '=' padding must stay
// after (so zero-fill renders -0012, not 00-12).
static char* ahoy_fmt_pad(const char* body, int prefix, const AhoyFmtSpec* f, int numeric) {
    int bytes = (int)strlen(body);
    int len = numeric ? bytes : ahoy_fmt_utf8_chars(body);
    char align = f->align;
    char fill = f->fill ? f->fill : ' ';
    if (f->zero && align == 0 && numeric) { fill = '0'; align = '='; }
    if (align == 0) align = numeric ? '>' : '<';
    if (f->width <= len) return ahoy_fmt_dup_n(body, (size_t)bytes);
    int pad = f->width - len;
    int left = 0, right = 0;
    if (align == '<') right = pad;
    else if (align == '>') left = pad;
    else if (align == '^') { left = pad / 2; right = pad - left; }
    else { left = pad; }
    if (prefix > bytes) prefix = bytes;
    char* out = (char*)ahoy_checked_malloc((size_t)bytes + (size_t)pad + 1);
    int pos = 0;
    if (align == '=') {
        memcpy(out + pos, body, (size_t)prefix); pos += prefix;
        for (int i = 0; i < left; i++) out[pos++] = fill;
        memcpy(out + pos, body + prefix, (size_t)(bytes - prefix)); pos += bytes - prefix;
    } else {
        for (int i = 0; i < left; i++) out[pos++] = fill;
        memcpy(out + pos, body, (size_t)bytes); pos += bytes;
        for (int i = 0; i < right; i++) out[pos++] = fill;
    }
    out[pos] = 0;
    return out;
}

// Group digits from the right in threes. Only the leading integer run after
// the sign/base prefix is grouped; fractions and exponents are untouched.
static char* ahoy_fmt_group(const char* body, int prefix, char sep) {
    int len = (int)strlen(body);
    int start = prefix;
    int end = start;
    while (end < len && body[end] >= '0' && body[end] <= '9') end++;
    int digits = end - start;
    if (digits <= 3) return ahoy_fmt_dup_n(body, (size_t)len);
    int groups = (digits - 1) / 3;
    char* out = (char*)ahoy_checked_malloc((size_t)len + (size_t)groups + 1);
    int pos = 0;
    memcpy(out + pos, body, (size_t)start); pos += start;
    for (int i = 0; i < digits; i++) {
        if (i > 0 && (digits - i) % 3 == 0) out[pos++] = sep;
        out[pos++] = body[start + i];
    }
    memcpy(out + pos, body + end, (size_t)(len - end));
    pos += len - end;
    out[pos] = 0;
    return out;
}

static char* ahoy_fmt_bin(unsigned long long mag, int neg, const AhoyFmtSpec* f) {
    char bits[65];
    int n = 0;
    if (mag == 0) bits[n++] = '0';
    while (mag > 0 && n < 64) { bits[n++] = (char)('0' + (mag & 1ULL)); mag >>= 1; }
    char tmp[80];
    int pos = 0;
    if (neg) tmp[pos++] = '-';
    else if (f->sign == '+') tmp[pos++] = '+';
    else if (f->sign == ' ') tmp[pos++] = ' ';
    if (f->alt) { tmp[pos++] = '0'; tmp[pos++] = 'b'; }
    int prefix = pos;
    while (n > 0) tmp[pos++] = bits[--n];
    tmp[pos] = 0;
    char* grouped = f->grouping ? ahoy_fmt_group(tmp, prefix, f->grouping) : ahoy_fmt_dup_n(tmp, (size_t)pos);
    char* out = ahoy_fmt_pad(grouped, prefix, f, 1);
    free(grouped);
    return out;
}

static char* ahoy_fmt_int_parts(int neg, unsigned long long mag, const AhoyFmtSpec* f) {
    char type = f->type ? f->type : 'd';
    if (type == 'f' || type == 'F' || type == 'e' || type == 'E' || type == 'g' || type == 'G') {
        return ahoy_fmt_f64(neg ? -(double)mag : (double)mag, "");
    }
    if (type == 'b') return ahoy_fmt_bin(mag, neg, f);
    char cvt = 'u';
    const char* basePrefix = "";
    if (type == 'x') { cvt = 'x'; if (f->alt) basePrefix = "0x"; }
    else if (type == 'X') { cvt = 'X'; if (f->alt) basePrefix = "0X"; }
    else if (type == 'o') { cvt = 'o'; if (f->alt) basePrefix = "0"; }
    char cfmt[16];
    int prec = f->precision;
    if (prec >= 0) snprintf(cfmt, sizeof(cfmt), "%%.%dll%c", prec, cvt);
    else snprintf(cfmt, sizeof(cfmt), "%%ll%c", cvt);
    int need = snprintf(NULL, 0, cfmt, mag);
    if (need < 0) need = 1;
    char* digits = (char*)ahoy_checked_malloc((size_t)need + 1);
    snprintf(digits, (size_t)need + 1, cfmt, mag);
    char tmp[160];
    int pos = 0;
    if (neg) tmp[pos++] = '-';
    else if (f->sign == '+') tmp[pos++] = '+';
    else if (f->sign == ' ') tmp[pos++] = ' ';
    int bp = (int)strlen(basePrefix);
    if (bp) { memcpy(tmp + pos, basePrefix, (size_t)bp); pos += bp; }
    int prefix = pos;
    int dn = (int)strlen(digits);
    if (pos + dn + 1 >= (int)sizeof(tmp)) {
        char* big = (char*)ahoy_checked_malloc((size_t)(pos + dn + 1));
        memcpy(big, tmp, (size_t)pos);
        memcpy(big + pos, digits, (size_t)dn + 1);
        free(digits);
        char* grouped = f->grouping ? ahoy_fmt_group(big, prefix, f->grouping) : ahoy_fmt_dup_n(big, (size_t)strlen(big));
        free(big);
        char* out = ahoy_fmt_pad(grouped, prefix, f, 1);
        free(grouped);
        return out;
    }
    memcpy(tmp + pos, digits, (size_t)dn + 1);
    free(digits);
    char* grouped = f->grouping ? ahoy_fmt_group(tmp, prefix, f->grouping) : ahoy_fmt_dup_n(tmp, (size_t)strlen(tmp));
    char* out = ahoy_fmt_pad(grouped, prefix, f, 1);
    free(grouped);
    return out;
}

char* ahoy_fmt_i64(long long v, const char* spec) {
    AhoyFmtSpec f;
    ahoy_fmt_parse(spec, &f);
    if (f.type == 'c') {
        char one[2]; one[0] = (char)(v & 0xFF); one[1] = 0;
        return ahoy_fmt_pad(one, 0, &f, 0);
    }
    if (f.type == 's') {
        char num[32]; snprintf(num, sizeof(num), "%lld", v);
        return ahoy_fmt_pad(num, 0, &f, 0);
    }
    int neg = v < 0;
    unsigned long long mag = neg ? (unsigned long long)(-(v + 1)) + 1ULL : (unsigned long long)v;
    return ahoy_fmt_int_parts(neg, mag, &f);
}

char* ahoy_fmt_u64(unsigned long long v, const char* spec) {
    AhoyFmtSpec f;
    ahoy_fmt_parse(spec, &f);
    if (f.type == 'c') {
        char one[2]; one[0] = (char)(v & 0xFF); one[1] = 0;
        return ahoy_fmt_pad(one, 0, &f, 0);
    }
    return ahoy_fmt_int_parts(0, v, &f);
}

char* ahoy_fmt_f64(double v, const char* spec) {
    AhoyFmtSpec f;
    ahoy_fmt_parse(spec, &f);
    char type = f.type;
    if (type == 'd' || type == 'x' || type == 'X' || type == 'o' || type == 'b') {
        return ahoy_fmt_i64((long long)v, spec);
    }
    int percent = 0;
    if (type == '%') { v *= 100.0; type = 'f'; percent = 1; }
    if (type == 0) type = f.precision >= 0 ? 'g' : 'f';
    if (!strchr("fFeEgG", type)) type = 'g';
    char cfmt[32];
    int p = 0;
    cfmt[p++] = '%';
    if (f.sign == '+') cfmt[p++] = '+';
    else if (f.sign == ' ') cfmt[p++] = ' ';
    if (f.alt) cfmt[p++] = '#';
    if (f.precision >= 0) p += snprintf(cfmt + p, sizeof(cfmt) - (size_t)p, ".%d", f.precision);
    cfmt[p++] = type;
    cfmt[p] = 0;
    int need = snprintf(NULL, 0, cfmt, v);
    if (need < 0) need = 1;
    char* body = (char*)ahoy_checked_malloc((size_t)need + 2);
    snprintf(body, (size_t)need + 1, cfmt, v);
    if (percent) { body[need++] = '%'; body[need] = 0; }
    int prefix = 0;
    if (body[0] == '+' || body[0] == '-' || body[0] == ' ') prefix = 1;
    char* grouped = f.grouping ? ahoy_fmt_group(body, prefix, f.grouping) : body;
    if (grouped != body) free(body);
    char* out = ahoy_fmt_pad(grouped, prefix, &f, 1);
    free(grouped);
    return out;
}

char* ahoy_fmt_str(const char* text, const char* spec) {
    AhoyFmtSpec f;
    ahoy_fmt_parse(spec, &f);
    if (!text) text = "";
    size_t n = strlen(text);
    if (f.precision >= 0) {
        int seen = 0;
        size_t cut = 0;
        while (cut < n && seen < f.precision) {
            cut++;
            while (cut < n && ((unsigned char)text[cut] & 0xC0) == 0x80) cut++;
            seen++;
        }
        n = cut;
    }
    char* body = ahoy_fmt_dup_n(text, n);
    char* out = ahoy_fmt_pad(body, 0, &f, 0);
    free(body);
    return out;
}
`

// ensureFStringSpecHelpers is called from legacy codegen and the typed-IR
// backend. It marks the stringMethods map so the parallel codegen merger
// carries the flag into the TU that writes the shared declarations.
func (gen *CodeGenerator) ensureFStringSpecHelpers() {
	if gen == nil || gen.stringMethods["__fspec"] {
		return
	}
	// Only mark usage here. Worker generators run in parallel and each has
	// its own function-definition buffer; emitting the helper body in every
	// worker duplicated the typedef in the merged translation unit. The
	// single definition is appended by writeStringHelperFunctions after the
	// worker effects are merged.
	gen.stringMethods["__fspec"] = true
}

// writeFStringSpecHelpers emits the shared format-spec runtime once, after
// parallel body generation has merged the __fspec usage flag.
func (gen *CodeGenerator) writeFStringSpecHelpers() {
	if !gen.stringMethods["__fspec"] {
		return
	}
	gen.funcForwardDecls.WriteString("\nchar* ahoy_fmt_i64(long long v, const char* spec);\n")
	gen.funcForwardDecls.WriteString("char* ahoy_fmt_u64(unsigned long long v, const char* spec);\n")
	gen.funcForwardDecls.WriteString("char* ahoy_fmt_f64(double v, const char* spec);\n")
	gen.funcForwardDecls.WriteString("char* ahoy_fmt_str(const char* text, const char* spec);\n")
	gen.funcDecls.WriteString(fstringSpecHelpers)
	gen.funcDecls.WriteString("\n")
}
