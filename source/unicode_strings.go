package main

// unicodeStringHelpersC provides codepoint and grapheme-cluster string APIs.
// It is emitted only when one of the methods is used. The grapheme boundary
// pass implements the common UAX #29 extended-cluster rules: CRLF, controls,
// extending marks/variation selectors/skin tones, ZWJ sequences and regional
// indicator pairs, plus Hangul L/V/T composition.
const unicodeStringHelpersC = `
static char* ahoy_u8_dup_n(const char* s, size_t n) {
    char* out = (char*)ahoy_checked_malloc(n + 1);
    if (n) memcpy(out, s, n);
    out[n] = 0;
    return out;
}

static int ahoy_u8_decode(const char* s, size_t len, size_t* pos, int* out) {
    size_t i = *pos;
    if (i >= len) { *out = 0; return 1; }
    unsigned char c = (unsigned char)s[i];
    if (c < 0x80) { *out = c; *pos = i + 1; return 1; }
    int need = 0; int cp = 0;
    if ((c & 0xE0) == 0xC0 && c >= 0xC2) { need = 2; cp = c & 0x1F; }
    else if ((c & 0xF0) == 0xE0) { need = 3; cp = c & 0x0F; }
    else if ((c & 0xF8) == 0xF0 && c <= 0xF4) { need = 4; cp = c & 0x07; }
    else { *out = -1; *pos = i + 1; return 0; }
    if (i + (size_t)need > len) { *out = -1; *pos = i + 1; return 0; }
    for (int k = 1; k < need; k++) {
        unsigned char cc = (unsigned char)s[i + (size_t)k];
        if ((cc & 0xC0) != 0x80) { *out = -1; *pos = i + 1; return 0; }
        cp = (cp << 6) | (cc & 0x3F);
    }
    if ((need == 3 && cp < 0x800) || (need == 4 && cp < 0x10000) ||
        (cp >= 0xD800 && cp <= 0xDFFF) || cp > 0x10FFFF) {
        *out = -1; *pos = i + 1; return 0;
    }
    *out = cp;
    *pos = i + (size_t)need;
    return 1;
}

static int ahoy_u8_encode(int cp, char* out) {
    if (cp < 0 || cp > 0x10FFFF || (cp >= 0xD800 && cp <= 0xDFFF)) return 0;
    if (cp < 0x80) { out[0] = (char)cp; return 1; }
    if (cp < 0x800) {
        out[0] = (char)(0xC0 | (cp >> 6));
        out[1] = (char)(0x80 | (cp & 0x3F));
        return 2;
    }
    if (cp < 0x10000) {
        out[0] = (char)(0xE0 | (cp >> 12));
        out[1] = (char)(0x80 | ((cp >> 6) & 0x3F));
        out[2] = (char)(0x80 | (cp & 0x3F));
        return 3;
    }
    out[0] = (char)(0xF0 | (cp >> 18));
    out[1] = (char)(0x80 | ((cp >> 12) & 0x3F));
    out[2] = (char)(0x80 | ((cp >> 6) & 0x3F));
    out[3] = (char)(0x80 | (cp & 0x3F));
    return 4;
}

static int ahoy_u8_is_extend(int cp) {
    if (cp == 0x200D || cp == 0x20E3) return 1;
    if (cp >= 0x0300 && cp <= 0x036F) return 1;
    if (cp >= 0x0483 && cp <= 0x0489) return 1;
    if (cp >= 0x0591 && cp <= 0x05BD) return 1;
    if (cp >= 0x0610 && cp <= 0x061A) return 1;
    if (cp >= 0x064B && cp <= 0x065F) return 1;
    if (cp >= 0x1AB0 && cp <= 0x1AFF) return 1;
    if (cp >= 0x1DC0 && cp <= 0x1DFF) return 1;
    if (cp >= 0x20D0 && cp <= 0x20FF) return 1;
    if (cp >= 0xFE00 && cp <= 0xFE0F) return 1;
    if (cp >= 0xFE20 && cp <= 0xFE2F) return 1;
    if (cp >= 0x1F3FB && cp <= 0x1F3FF) return 1;
    if (cp >= 0xE0020 && cp <= 0xE007F) return 1;
    if (cp >= 0xE0100 && cp <= 0xE01EF) return 1;
    if (cp >= 0x1160 && cp <= 0x11FF) return 1;
    return 0;
}

static int ahoy_u8_is_ri(int cp) { return cp >= 0x1F1E6 && cp <= 0x1F1FF; }
static int ahoy_u8_is_control(int cp) {
    if (cp == '\r' || cp == '\n') return 1;
    return cp < 0x20 || (cp >= 0x7F && cp <= 0x9F);
}
static int ahoy_u8_is_hangul_l(int cp) { return (cp >= 0x1100 && cp <= 0x115F) || (cp >= 0xA960 && cp <= 0xA97C); }
static int ahoy_u8_is_hangul_v(int cp) { return (cp >= 0x1160 && cp <= 0x11A7) || (cp >= 0xD7B0 && cp <= 0xD7C6); }
static int ahoy_u8_is_hangul_t(int cp) { return (cp >= 0x11A8 && cp <= 0x11FF) || (cp >= 0xD7CB && cp <= 0xD7FB); }

// ahoy_grapheme_next returns the byte offset just past the cluster starting at
// start (which must be < len). Invalid UTF-8 bytes form one-byte clusters.
static size_t ahoy_grapheme_next(const char* s, size_t len, size_t start) {
    size_t pos = start;
    int prev = 0;
    ahoy_u8_decode(s, len, &pos, &prev);
    if (pos <= start) return start + 1;
    int ri_run = ahoy_u8_is_ri(prev) ? 1 : 0;
    while (pos < len) {
        size_t nextPos = pos;
        int cp = 0;
        ahoy_u8_decode(s, len, &nextPos, &cp);
        int brk = 1;
        if (prev == '\r' && cp == '\n') brk = 0;
        else if (ahoy_u8_is_control(prev) || ahoy_u8_is_control(cp)) brk = 1;
        else if (ahoy_u8_is_extend(cp)) brk = 0;
        else if (prev == 0x200D) brk = 0;
        else if (ahoy_u8_is_ri(prev) && ahoy_u8_is_ri(cp) && (ri_run % 2) == 1) brk = 0;
        else if (ahoy_u8_is_hangul_l(prev) && (ahoy_u8_is_hangul_l(cp) || ahoy_u8_is_hangul_v(cp) || ahoy_u8_is_hangul_t(cp))) brk = 0;
        else if ((ahoy_u8_is_hangul_v(prev) || ahoy_u8_is_hangul_t(prev)) && (ahoy_u8_is_hangul_v(cp) || ahoy_u8_is_hangul_t(cp))) brk = 0;
        if (brk) break;
        if (ahoy_u8_is_ri(cp)) ri_run++; else if (cp != 0x200D && !ahoy_u8_is_extend(cp)) ri_run = 0;
        prev = cp;
        pos = nextPos;
    }
    return pos;
}

int ahoy_string_codepoint_len(const char* text) {
    const char* s = text ? text : "";
    int n = 0;
    for (; *s; s++) if (((unsigned char)*s & 0xC0) != 0x80) n++;
    return n;
}

int ahoy_string_codepoint_at(const char* text, int index) {
    const char* s = text ? text : "";
    size_t len = strlen(s), pos = 0;
    int at = 0;
    while (pos < len) {
        size_t save = pos;
        int cp = 0;
        int ok = ahoy_u8_decode(s, len, &pos, &cp);
        if (at == index) return ok && cp >= 0 ? cp : -1;
        if (pos <= save) break;
        at++;
    }
    return -1;
}

char* ahoy_string_codepoint_slice(const char* text, int a, int b) {
    const char* s = text ? text : "";
    size_t len = strlen(s), pos = 0;
    if (a < 0) a = 0;
    if (b < a) b = a;
    int at = 0;
    size_t start = len, end = len;
    if (a == 0) start = 0;
    while (pos < len) {
        if (at == a && start == len) start = pos;
        if (at == b) { end = pos; break; }
        int cp = 0;
        size_t before = pos;
        ahoy_u8_decode(s, len, &pos, &cp);
        if (pos <= before) pos = before + 1;
        at++;
    }
    if (start == len && a == 0) start = 0;
    if (at == a && start == len && pos >= len) start = pos;
    if (b <= a) return ahoy_u8_dup_n("", 0);
    if (start > len) start = len;
    if (end > len) end = len;
    if (end < start) end = start;
    return ahoy_u8_dup_n(s + start, end - start);
}

int ahoy_string_grapheme_len(const char* text) {
    const char* s = text ? text : "";
    size_t len = strlen(s), pos = 0;
    int n = 0;
    while (pos < len) {
        size_t next = ahoy_grapheme_next(s, len, pos);
        if (next <= pos) break;
        pos = next;
        n++;
    }
    return n;
}

char* ahoy_string_grapheme_at(const char* text, int index) {
    const char* s = text ? text : "";
    size_t len = strlen(s), pos = 0;
    int at = 0;
    if (index < 0) return ahoy_u8_dup_n("", 0);
    while (pos < len) {
        size_t next = ahoy_grapheme_next(s, len, pos);
        if (next <= pos) next = pos + 1;
        if (at == index) return ahoy_u8_dup_n(s + pos, next - pos);
        pos = next;
        at++;
    }
    return ahoy_u8_dup_n("", 0);
}

char* ahoy_string_grapheme_slice(const char* text, int a, int b) {
    const char* s = text ? text : "";
    size_t len = strlen(s), pos = 0;
    if (a < 0) a = 0;
    if (b < a) b = a;
    int at = 0;
    size_t start = len, end = len;
    while (pos < len) {
        size_t next = ahoy_grapheme_next(s, len, pos);
        if (next <= pos) next = pos + 1;
        if (at == a && start == len) start = pos;
        if (at == b) { end = pos; break; }
        pos = next;
        at++;
    }
    if (a == 0) start = 0;
    if (b == 0) end = 0;
    if (start > len) start = len;
    if (end > len) end = len;
    if (end < start) end = start;
    return ahoy_u8_dup_n(s + start, end - start);
}

char* ahoy_string_reverse_graphemes(const char* text) {
    const char* s = text ? text : "";
    size_t len = strlen(s);
    size_t* cuts = (size_t*)ahoy_checked_malloc((len + 2) * sizeof(size_t));
    int n = 0;
    size_t pos = 0;
    cuts[n++] = 0;
    while (pos < len) {
        size_t next = ahoy_grapheme_next(s, len, pos);
        if (next <= pos) next = pos + 1;
        pos = next;
        cuts[n++] = pos;
    }
    char* out = (char*)ahoy_checked_malloc(len + 1);
    size_t at = 0;
    for (int i = n - 1; i > 0; i--) {
        size_t nbytes = cuts[i] - cuts[i - 1];
        memcpy(out + at, s + cuts[i - 1], nbytes);
        at += nbytes;
    }
    out[at] = 0;
    free(cuts);
    return out;
}

int ahoy_string_is_valid_utf8(const char* text) {
    const char* s = text ? text : "";
    size_t len = strlen(s), pos = 0;
    while (pos < len) {
        int cp = 0;
        if (!ahoy_u8_decode(s, len, &pos, &cp) || cp < 0) return 0;
    }
    return 1;
}

static int ahoy_u8_upper(int cp) {
    if (cp >= 'a' && cp <= 'z') return cp - 32;
    if (cp == 0xB5) return 0x39C;
    if (cp >= 0xE0 && cp <= 0xF6) return cp - 32;
    if (cp >= 0xF8 && cp <= 0xFE) return cp - 32;
    if (cp == 0xFF) return 0x178;
    if (cp >= 0x100 && cp <= 0x17F && (cp & 1) == 0) return cp - 1;
    if (cp == 0x131) return 'I';
    if (cp == 0x17F) return 'S';
    if (cp >= 0x3B1 && cp <= 0x3C9) { if (cp == 0x3C2) return 0x3A3; return cp - 32; }
    if (cp == 0x3AC) return 0x386;
    if (cp == 0x3AD) return 0x388;
    if (cp == 0x3AE) return 0x389;
    if (cp == 0x3AF) return 0x38A;
    if (cp == 0x3CC) return 0x38C;
    if (cp == 0x3CD) return 0x38E;
    if (cp == 0x3CE) return 0x38F;
    if (cp >= 0x430 && cp <= 0x44F) return cp - 32;
    if (cp >= 0x450 && cp <= 0x45F) return cp - 80;
    return cp;
}

static int ahoy_u8_lower(int cp) {
    if (cp >= 'A' && cp <= 'Z') return cp + 32;
    if (cp >= 0xC0 && cp <= 0xD6) return cp + 32;
    if (cp >= 0xD8 && cp <= 0xDE) return cp + 32;
    if (cp == 0x178) return 0xFF;
    if (cp >= 0x100 && cp <= 0x17F && (cp & 1) == 1) return cp + 1;
    if (cp >= 0x391 && cp <= 0x3A9) return cp + 32;
    if (cp == 0x386) return 0x3AC;
    if (cp == 0x388) return 0x3AD;
    if (cp == 0x389) return 0x3AE;
    if (cp == 0x38A) return 0x3AF;
    if (cp == 0x38C) return 0x3CC;
    if (cp == 0x38E) return 0x3CD;
    if (cp == 0x38F) return 0x3CE;
    if (cp >= 0x410 && cp <= 0x42F) return cp + 32;
    if (cp >= 0x400 && cp <= 0x40F) return cp + 80;
    return cp;
}

static int ahoy_u8_is_letter(int cp) {
    return (cp >= 'A' && cp <= 'Z') || (cp >= 'a' && cp <= 'z') ||
           (cp >= 0x370 && cp <= 0x3FF) || (cp >= 0x400 && cp <= 0x4FF);
}

static char* ahoy_string_unicode_case(const char* text, int upper) {
    const char* s = text ? text : "";
    size_t len = strlen(s), pos = 0, at = 0;
    char* out = (char*)ahoy_checked_malloc(len * 2 + 2);
    while (pos < len) {
        int cp = 0;
        size_t before = pos;
        int ok = ahoy_u8_decode(s, len, &pos, &cp);
        if (!ok || cp < 0) { out[at++] = (pos > before) ? s[before] : '?'; continue; }
        if (!upper && cp == 0x3A3) {
            size_t peek = pos; int next = 0;
            ahoy_u8_decode(s, len, &peek, &next);
            cp = ahoy_u8_is_letter(next) ? 0x3C3 : 0x3C2;
        } else {
            cp = upper ? ahoy_u8_upper(cp) : ahoy_u8_lower(cp);
        }
        char enc[8];
        int n = ahoy_u8_encode(cp, enc);
        if (n <= 0) { enc[0] = '?'; n = 1; }
        memcpy(out + at, enc, (size_t)n);
        at += (size_t)n;
    }
    out[at] = 0;
    return out;
}

char* ahoy_string_upper_unicode(const char* text) { return ahoy_string_unicode_case(text, 1); }
char* ahoy_string_lower_unicode(const char* text) { return ahoy_string_unicode_case(text, 0); }

AhoyArray* ahoy_string_graphemes(const char* text) {
    AhoyArray* arr = (AhoyArray*)calloc(1, sizeof(AhoyArray));
    arr->capacity = 4;
    arr->data = (intptr_t*)ahoy_checked_malloc(4 * sizeof(intptr_t));
    arr->types = (AhoyValueType*)ahoy_checked_malloc(4 * sizeof(AhoyValueType));
    arr->is_typed = 1;
    arr->element_type = AHOY_TYPE_STRING;
    const char* s = text ? text : "";
    size_t len = strlen(s), pos = 0;
    while (pos < len) {
        size_t next = ahoy_grapheme_next(s, len, pos);
        if (next <= pos) next = pos + 1;
        if (arr->length == arr->capacity) {
            arr->capacity *= 2;
            arr->data = (intptr_t*)ahoy_checked_realloc(arr->data, (size_t)arr->capacity * sizeof(intptr_t));
            arr->types = (AhoyValueType*)ahoy_checked_realloc(arr->types, (size_t)arr->capacity * sizeof(AhoyValueType));
        }
        char* piece = ahoy_u8_dup_n(s + pos, next - pos);
        arr->data[arr->length] = (intptr_t)piece;
        arr->types[arr->length] = AHOY_TYPE_STRING;
        arr->length++;
        pos = next;
    }
    return arr;
}
`

// emitUnicodeStringHelpers emits the shared helper block once when any
// codepoint/grapheme/case method is referenced.
func (gen *CodeGenerator) emitUnicodeStringHelpers() {
	need := false
	for _, name := range []string{
		"codepoint_len", "codepoint_at", "codepoint_slice",
		"grapheme_len", "grapheme_at", "grapheme_slice", "graphemes",
		"reverse_graphemes", "is_valid_utf8", "upper_unicode", "lower_unicode",
	} {
		if gen.stringMethods[name] {
			need = true
			break
		}
	}
	if !need {
		return
	}
	// The public codepoint/grapheme/case helpers are called from every
	// generated module TU, so they have external linkage and prototypes in
	// main.h; the byte/decoder helpers above stay file-static in main.c.
	for _, proto := range []string{
		"int ahoy_string_codepoint_len(const char* text);\n",
		"int ahoy_string_codepoint_at(const char* text, int index);\n",
		"char* ahoy_string_codepoint_slice(const char* text, int a, int b);\n",
		"int ahoy_string_grapheme_len(const char* text);\n",
		"char* ahoy_string_grapheme_at(const char* text, int index);\n",
		"char* ahoy_string_grapheme_slice(const char* text, int a, int b);\n",
		"char* ahoy_string_reverse_graphemes(const char* text);\n",
		"int ahoy_string_is_valid_utf8(const char* text);\n",
		"char* ahoy_string_upper_unicode(const char* text);\n",
		"char* ahoy_string_lower_unicode(const char* text);\n",
		"AhoyArray* ahoy_string_graphemes(const char* text);\n",
	} {
		gen.funcForwardDecls.WriteString(proto)
	}
	gen.funcDecls.WriteString(unicodeStringHelpersC)
	gen.funcDecls.WriteString("\n")
}
