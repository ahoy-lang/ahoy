package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"ahoy"
)

// C -> Ahoy converter tail-end regression suite: full-mode
// differentials. Each fixture is compiled as C, converted,
// recompiled from the generated Ahoy C, and the stdout must
// match the C original byte-for-byte. The harness helpers
// (requireClang/writeTempC/runOriginalC/convertAndRun) live
// in convert_full_test.go.

// Typedef-of-typedef numeric conversions, block-shadowed variables,
// computed switch cases, deref-compound through ptr lanes, and
// `{0}` array initializers must all survive to identical output.
const tailFixture = `#include <stdio.h>
#include <stdlib.h>
#include <stdint.h>
#include <string.h>
typedef unsigned char mybyte;
typedef uint32_t myu32;
static const myu32 mask_table[4] = {1, 2, 4, 8};
static int compute(int n) {
    int total = 0;
    { int total = 100; total += n; }
    for (int i = 0; i < n; i++) {
        switch (i) {
        case (1 << 2) + 1: total += 50; break;
        case 2: { int z = i * 3; total += z; } break;
        default: total += 1; break;
        }
    }
    return total;
}
int main(void) {
    myu32 code = 0;
    code = mask_table[2];
    short buf[4] = {0, 0, 0, 0};
    short *p = &buf[1];
    *p += 40;
    *p += 2;
    mybyte tc[3] = {0};
    tc[1] = 7;
    printf("%d %d %d %d\n", compute(6), (int)code, (int)*p, (int)tc[1]);
    return 0;
}
`

func TestConvertFullTypedefShadowSwitchDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "tailfix.c", tailFixture)
	want := runOriginalC(t, src)
	text, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("converted output mismatch:\n got: %q\nwant: %q\n--- converted ---\n%s", got, want, text)
	}
	if strings.Contains(text, "TODO") {
		t.Errorf("tail fixture should convert without TODOs:\n%s", text)
	}
}

// Recovered-AST member accesses (unknown base type) must recover
// the source member chain instead of emitting a bare `0` base.
const recoveredFixture = `static void rel(AhoyArray *a) {
    if (a->types && a->types[0]) free(a->data[0]);
    a->length = 0;
}
int main(void) { return 0; }
`

func TestConvertRecoveredMemberChain(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "rec.c", recoveredFixture)
	outPath := filepath.Join(t.TempDir(), "rec.ahoy")
	if code := runFromC(cConvertOptions{Input: src, Out: outPath, Mode: "full", Arena: "preserve"}); code != 0 {
		t.Fatalf("runFromC(full) exit %d", code)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"a.types", "a.length", "a.data[0]"} {
		if !strings.Contains(text, want) {
			t.Errorf("recovered member chain missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "0[") || strings.Contains(text, "0 =") {
		t.Errorf("recovered output still emits bare 0 bases:\n%s", text)
	}
}

// Postfix/prefix ++ on members, subscripts and derefs must mutate
// (previously dropped with a report entry), decayed char-array
// arithmetic must be byte-wise, and sizeof(array) must be the byte
// extent. Differential against the C original.
const incDecFixture = `#include <stdio.h>
#include <string.h>
#include <stdint.h>
#include <stdlib.h>
struct Ctx { unsigned char buf[128]; unsigned char *p; int n; };
static int sum_bytes(struct Ctx *c) {
    int s = 0;
    unsigned char *q = c->p;
    while (q < c->buf + c->n) { s += *q++; }
    return s;
}
int main(void) {
    struct Ctx c;
    c.p = c.buf;
    for (int i = 0; i < 5; i++) c.p[i] = (unsigned char)(i * 10);
    c.n = 5;
    printf("%d %d %d %zu\n", sum_bytes(&c), (int)*c.p, (int)c.p[0], sizeof(c.buf));
    int arr[4] = {1, 2, 3, 4};
    int v = arr[1]++;
    int *p = &arr[2];
    int w = (*p)++;
    printf("%d %d %d %d\n", v, arr[1], w, arr[2]);
    unsigned char *src = malloc(16);
    unsigned char *tmp = malloc(16);
    for (int i = 0; i < 5; i++) src[i] = (unsigned char)(i * 10);
    memcpy(tmp, src, 5);
    printf("%d\n", (int)tmp[4]);
    free(tmp);
    free(src);
    return 0;
}
`

func TestConvertIncDecDecayDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "inc.c", incDecFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("inc/dec mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: switchBreakFixture converted output must match the C original.
const switchBreakFixture = `#include <stdio.h>
static int f(int x) {
    int r = 0;
    for (int i = 0; i < 3; i++) {
        switch (x) {
        case 1: r += 1; break;
        case 2: r += 2; if (i == 1) break; r += 20; break;
        default: r += 9; break;
        }
        r += 100;
        if (i == 1 && x == 2) break;
    }
    return r;
}
int main(void) {
    printf("%d %d %d\n", f(1), f(2), f(5));
    return 0;
}
`

func TestConvertSwitchBreakDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "sw.c", switchBreakFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("switch-break mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: doWhileBreakFixture converted output must match the C original.
const doWhileBreakFixture = `#include <stdio.h>
static int f(int stop) {
    int k = 0;
    int s = 0;
    do {
        k += 1;
        if (stop == k) break;
        s += k * 10;
    } while (k < 64);
    return s;
}
int main(void) {
    printf("%d %d\n", f(3), f(100));
    return 0;
}
`

func TestConvertDoWhileBreakDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "dow.c", doWhileBreakFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("do-while mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: arrayFillerFixture converted output must match the C original.
const arrayFillerFixture = `#include <stdio.h>
static const int extra[32] =
{ 0,0,0,0,1,1,2,2,3,3,4,4,5,5,6,6,7,7,8,8,9,9,10,10,11,11,12,12,13,13};
int main(void) {
    printf("%d %d %d %d\n", extra[4], extra[10], extra[29], extra[31]);
    return 0;
}
`

func TestConvertArrayFillerDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "af.c", arrayFillerFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("array_filler mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: ternaryLazyFixture converted output must match the C original.
const ternaryLazyFixture = `#include <stdio.h>
static unsigned char buf[8] = {10, 20, 30, 40, 50, 60, 70, 80};
static int pos = 0;
static int nextb(void) { return buf[pos++]; }
int main(void) {
    int a = 1 ? nextb() : nextb();
    int b = 0 ? nextb() : nextb();
    printf("%d %d %d\n", a, b, pos);
    return 0;
}
`

func TestConvertTernaryLazyDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "tz.c", ternaryLazyFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("ternary laziness mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: packedLocalFixture converted output must match the C original.
const packedLocalFixture = `#include <stdio.h>
#include <string.h>
static int build(unsigned char *sizelist, int num) {
    int sizes[17];
    memset(&sizes[0], 0, sizeof(sizes));
    for (int i = 0; i < num; i++) sizes[sizelist[i]] += 1;
    return sizes[8];
}
int main(void) {
    unsigned char list[16];
    memset(list, 0, sizeof(list));
    for (int i = 0; i < 16; i++) list[i] = (unsigned char)(i + 1);
    printf("%d\n", build(list, 16));
    return 0;
}
`

func TestConvertPackedLocalDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "pk.c", packedLocalFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("packed-local mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: memsetResetFixture converted output must match the C original.
const memsetResetFixture = `#include <stdio.h>
#include <stdlib.h>
#include <string.h>
struct H { int fast[4]; int n; };
static int use(struct H *h) { return h->fast[2] + h->n; }
int main(void) {
    struct H *h = malloc(sizeof(struct H));
    memset(h, 0, sizeof(struct H));
    h->fast[2] = 41;
    h->n = 1;
    printf("%d\n", use(h));
    free(h);
    return 0;
}
`

func TestConvertMemsetResetDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "mr.c", memsetResetFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("memset-reset mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Raw C function pointers (dlsym/rlGetProcAddress style) assigned
// into function-typed slots must wrap behind a signature adapter —
// a bare AhoyFn cast would shift every argument by the env slot —
// and named functions stored in pointer-sized slots must emit the
// raw symbol address, not a thunk AhoyFn. Zero-initializing an fn
// slot must emit the struct form C accepts.
const shimFixture = `#include <stddef.h>
extern int target(int);
static int triple(int x) { return x * 3 + 1; }
void *rawfn_lookup(int which) {
    if (which == 1) return (void *)target;
    return (void *)triple;
}
`

const rawFnPtrMainFixture = `program rawfntest

@ rawfn_lookup |which:int| intptr_t extern

struct Box:
    cb: fn|int|->int = 0
    raw: intptr_t = 0
$

@ target |x:int| int do
    return x * 3 + 1
$

@ get_cb || fn|int|->int do
    return rawfn_lookup(0)
$

@ get_raw || intptr_t do
    return &target
$

@ main || do
    f: fn|int|->int = rawfn_lookup(1)
    print(f(1))
    g: fn|int|->int = 0
    g = rawfn_lookup(0)
    print(g(2))
    h: fn|int|->int = get_cb()
    print(h(10))
    b: Box = Box{}
    b.cb = rawfn_lookup(1)
    cbv: fn|int|->int = b.cb
    print(cbv(5))
    b.raw = &target
    p: intptr_t = &target
    print(p is not 0)
    print(b.raw is not 0)
    print(get_raw() is not 0)
    if (f is not 0) then print(f(100)) $
    empty: fn|int|->int = 0
    if (empty is 0) then print(-1) $
    fv: fn|int|->int = &target
    print(i64(fv) is i64(&target))
    print(i64(f) is i64(&target))
    print(i64(g) is not i64(&target))
$
`

func TestRawFnPtrConversionsRun(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "shim.c"), []byte(shimFixture), 0644); err != nil {
		t.Fatal(err)
	}
	src := rawFnPtrMainFixture
	mainPath := filepath.Join(dir, "main.ahoy")
	if err := os.WriteFile(mainPath, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), mainPath)
	header, files := generateC(ast, mainPath)
	unity := buildUnityC(header, files)
	cPath := filepath.Join(dir, "prog.c")
	if err := os.WriteFile(cPath, []byte(unity), 0644); err != nil {
		t.Fatal(err)
	}
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("no C compiler available")
	}
	exe := filepath.Join(dir, "prog")
	out, err := exec.Command(cc, "-w", "-I", dir, "-o", exe, cPath, filepath.Join(dir, "shim.c"), "-lm").CombinedOutput()
	if err != nil {
		t.Fatalf("C compile failed: %v\n%s", err, out)
	}
	runOut, err := exec.Command(exe).CombinedOutput()
	if err != nil {
		t.Fatalf("program failed: %v\n%s", err, runOut)
	}
	want := "4\n7\n31\n16\n1\n1\n1\n301\n-1\n1\n1\n1\n"
	if string(runOut) != want {
		t.Fatalf("output mismatch\n got: %q\nwant: %q", string(runOut), want)
	}
}

// Differential: prefixRecursionFixture converted output must match the C original.
const prefixRecursionFixture = `#include <stdio.h>
struct Item { int prefix; int value; };
static struct Item items[6];
static int out[16];
static int nout;
static void emit(int code) {
    int *q;
    if (items[code].prefix >= 0) emit(items[code].prefix);
    if (nout >= 16) return;
    q = &out[nout];
    *q = items[code].value * 10;
    nout += 1;
}
int main(void) {
    items[0].prefix = -1; items[0].value = 1;
    items[1].prefix = 0; items[1].value = 2;
    items[2].prefix = 1; items[2].value = 3;
    items[3].prefix = -1; items[3].value = 9;
    emit(2);
    emit(3);
    printf("%d %d %d %d %d\n", out[0], out[1], out[2], out[3], nout);
    return 0;
}
`

func TestConvertPrefixRecursionDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "prefixrec.c", prefixRecursionFixture)
	want := runOriginalC(t, src)
	text, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("prefix-recursion mismatch:\n got: %q\nwant: %q\n--- converted ---\n%s", got, want, text)
	}
	if !strings.Contains(text, "prefix recursion rewritten") {
		t.Errorf("expected explicit-stack rewrite:\n%s", text)
	}
}

// Differential: slot2DDecayFixture converted output must match the C original.
const slot2DDecayFixture = `#include <stdio.h>
#include <string.h>
struct Pal { unsigned char pal[4][4]; unsigned char out[16]; };
static void fill(unsigned char pal[4][4]) {
    int i, j;
    for (i = 0; i < 4; i++)
        for (j = 0; j < 4; j++)
            pal[i][j] = (unsigned char)(i * 4 + j);
}
static int sum2(unsigned char pal[4][4]) {
    return pal[1][2] + pal[3][3];
}
int main(void) {
    struct Pal g;
    unsigned char *ct;
    memset(&g, 0, sizeof(g));
    fill(g.pal);
    ct = (unsigned char *)g.pal;
    printf("%d %d %d %d\n", ct[0], ct[5], ct[15], sum2(g.pal));
    g.pal[1][2] = 99;
    memcpy(g.out, &g.pal[1], 4);
    printf("%d %d %d %d\n", g.out[0], g.out[1], g.out[2], g.out[3]);
    return 0;
}
`

func TestConvertSlot2DDecayDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "slot2d.c", slot2DDecayFixture)
	want := runOriginalC(t, src)
	text, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("slot2d mismatch:\n got: %q\nwant: %q\n--- converted ---\n%s", got, want, text)
	}
}

// Differential: fnVarRawIdentityFixture converted output must match the C original.
const fnVarRawIdentityFixture = `#include <stdio.h>
#include <stdlib.h>
#include <stdint.h>
typedef int (*intfn)(int);
typedef int (*cmpfn)(const void *, const void *);
struct Item { int key; int ord; };
static int triple(int x) { return x * 3 + 1; }
static int bykey(const void *a, const void *b) {
	const struct Item *x = (const struct Item *)a;
	const struct Item *y = (const struct Item *)b;
	return x->key - y->key;
}
static void *lookup(void) { return (void *)triple; }
int main(void) {
	intfn f = triple;
	void *p = (void *)f;
	printf("ident %d\n", p == (void *)triple);
	intfn g = (intfn)p;
	printf("roundtrip %d %d\n", g(10), f(10));
	intfn h = (intfn)lookup();
	void *p2 = (void *)h;
	printf("rawident %d %d\n", p2 == (void *)triple, ((intfn)p2)(5));
	struct Item items[5] = {{5,0},{2,1},{9,2},{2,3},{7,4}};
	cmpfn cmp = bykey;
	qsort(items, 5, sizeof(struct Item), cmp);
	printf("sorted %d %d %d %d %d\n", items[0].ord, items[1].ord, items[2].ord, items[3].ord, items[4].ord);
	cmpfn cmp2 = (cmpfn)(void *)f;
	(void)cmp2;
	intfn f2 = f;
	void *p3 = (void *)f2;
	printf("ident2 %d %d\n", p3 == (void *)triple, ((intfn)p3)(2));
	return 0;
}
`

func TestConvertFnVarRawIdentityDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "fnvar.c", fnVarRawIdentityFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("fn-var-raw-identity mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: rawFnCastFixture converted output must match the C original.
const rawFnCastFixture = `#include <stdio.h>
#include <stdint.h>
typedef int (*intfn)(int);
static int triple(int x) { return x * 3 + 1; }
static void *lookup(void) { return (void *)triple; }
struct Box { intfn cb; };
int main(void) {
    intfn f = (intfn)lookup();
    printf("%d\n", f(1));
    intfn g = 0;
    g = (intfn)lookup();
    printf("%d\n", g(2));
    struct Box b;
    b.cb = (intfn)lookup();
    printf("%d\n", b.cb ? b.cb(5) : -1);
    void *p = (void *)triple;
    intfn h = (intfn)p;
    printf("%d\n", h(10));
    if (f) printf("%d\n", f(100));
    return 0;
}
`

func TestConvertRawFnCastDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "rawfn.c", rawFnCastFixture)
	want := runOriginalC(t, src)
	text, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("raw-fn-cast mismatch:\n got: %q\nwant: %q\n--- converted ---\n%s", got, want, text)
	}
}

// Differential: backwardGotoFixture converted output must match the C original.
const backwardGotoFixture = `
#include <stdio.h>
int main(void) {
    int i = 0, s = 0;
again:
    s += i;
    i++;
    if (i < 5) goto again;
    printf("%d\n", s);
    return 0;
}
`

func TestConvertBackwardGotoDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "gotoloop.c", backwardGotoFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("backward-goto mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: stmtExprFixture converted output must match the C original.
const stmtExprFixture = `
#include <stdio.h>
#define MAX(a,b) ({ int _a = (a); int _b = (b); _a > _b ? _a : _b; })
int main(void) { int x = 3; printf("%d\n", MAX(x++, 5) + x); return 0; }
`

func TestConvertStmtExprDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "stmtexpr.c", stmtExprFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("stmt-expr mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: vLAFixture converted output must match the C original.
const vLAFixture = `
#include <stdio.h>
int main(void) {
    int n = 5, s = 0, i;
    int a[n];
    for (i = 0; i < n; i++) a[i] = i * i;
    for (i = 0; i < n; i++) s += a[i];
    printf("%d %zu\n", s, sizeof(a));
    return 0;
}
`

func TestConvertVLADifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "vla.c", vLAFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("vla mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: allocaFixture converted output must match the C original.
const allocaFixture = `
#include <stdio.h>
#include <alloca.h>
#include <string.h>
int main(void) {
    char *p = (char *)alloca(16);
    strcpy(p, "hey");
    printf("%s %d\n", p, (int)strlen(p));
    return 0;
}
`

func TestConvertAllocaDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "alloca.c", allocaFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("alloca mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: bitfieldFixture converted output must match the C original.
const bitfieldFixture = `
#include <stdio.h>
struct F { unsigned int a:3, b:5, c:8; int x; };
int main(void) {
    struct F f;
    f.a = 7; f.b = 31; f.c = 200; f.x = 4;
    printf("%d %d %d %d\n", f.a, f.b, f.c, f.x);
    f.a += 1;
    printf("%d\n", f.a);
    return 0;
}
`

func TestConvertBitfieldDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "bitfield.c", bitfieldFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("bitfield mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: generalRecursionFixture converted output must match the C original.
const generalRecursionFixture = `#include <stdio.h>
static int fib(int n) { return n < 2 ? n : fib(n - 1) + fib(n - 2); }
static int ack(int m, int n) {
	if (m == 0) return n + 1;
	if (n == 0) return ack(m - 1, 1);
	return ack(m - 1, ack(m, n - 1));
}
struct Node { int v; struct Node *l; struct Node *r; };
static int sum(struct Node *t, int acc) {
	if (!t) return acc;
	acc = sum(t->l, acc);
	acc += t->v;
	return sum(t->r, acc);
}
static int depth(struct Node *t) {
	if (!t) return 0;
	int a = depth(t->l);
	int b = depth(t->r);
	return (a > b ? a : b) + 1;
}
static void walk(struct Node *t, int *out, int *cnt) {
	if (!t) return;
	walk(t->l, out, cnt);
	out[(*cnt)++] = t->v;
	walk(t->r, out, cnt);
}
int main(void) {
	printf("fib %d %d\n", fib(10), fib(15));
	printf("ack %d %d\n", ack(2, 3), ack(3, 3));
	struct Node nodes[7];
	for (int i = 0; i < 7; i++) { nodes[i].v = i + 1; nodes[i].l = (2*i+1 < 7) ? &nodes[2*i+1] : 0; nodes[i].r = (2*i+2 < 7) ? &nodes[2*i+2] : 0; }
	printf("sum %d depth %d\n", sum(&nodes[0], 0), depth(&nodes[0]));
	int out[7]; int cnt = 0;
	walk(&nodes[0], out, &cnt);
	for (int i = 0; i < cnt; i++) printf("%d ", out[i]);
	printf("\n");
	return 0;
}
`

func TestConvertGeneralRecursionDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "recgen.c", generalRecursionFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("general-recursion mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: mutualRecursionFixture converted output must match the C original.
const mutualRecursionFixture = `
#include <stdio.h>
static int is_even(int n);
static int is_odd(int n) { return n ? is_even(n - 1) : 0; }
static int is_even(int n) { return n ? is_odd(n - 1) : 1; }
int main(void) { printf("%d %d\n", is_even(10), is_odd(7)); return 0; }
`

func TestConvertMutualRecursionDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "mutual.c", mutualRecursionFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("mutual-recursion mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Unconvertible bodies (computed goto, setjmp, _Atomic, non-punning
// unions, flexible arrays) must stub honestly: the converted output
// carries the stub marker and the stubbed main prints nothing.
// Never silently-wrong code.
const computedGotoFixture = `
#include <stdio.h>
int main(void) {
    static void *tbl[] = {&&a, &&b, &&c};
    int i = 2, s = 0;
    goto *tbl[i];
a: s += 1; goto done;
b: s += 10; goto done;
c: s += 100;
done: printf("%d\n", s); return 0;
}
`

const setjmpFixture = `
#include <stdio.h>
#include <setjmp.h>
static jmp_buf jb;
static void deep(void) { longjmp(jb, 42); }
int main(void) {
    int v = setjmp(jb);
    if (v == 0) { deep(); printf("no\n"); }
    else printf("%d\n", v);
    return 0;
}
`

const atomicFixture = `
#include <stdio.h>
#include <stdatomic.h>
int main(void) {
    _Atomic int counter = 0;
    atomic_fetch_add(&counter, 5);
    printf("%d\n", atomic_load(&counter));
    return 0;
}
`

const hostileUnionFixture = `
#include <stdio.h>
#include <string.h>
union U { int i; unsigned char b[4]; float f; };
int main(void) {
    union U u;
    u.i = 0x01020304;
    printf("%d %d %d %d\n", u.b[0], u.b[1], u.b[2], u.b[3]);
    memcpy(u.b, "\x09\x08\x07\x06", 4);
    printf("%d %f\n", u.i, (double)u.f);
    return 0;
}
`

const flexArrayFixture = `
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
struct Buf { int len; char data[]; };
int main(void) {
    struct Buf *b = (struct Buf *)malloc(sizeof(*b) + 8);
    b->len = 3;
    strcpy(b->data, "abc");
    printf("%d %s\n", b->len, b->data);
    free(b);
    return 0;
}
`

func TestConvertHostileStubs(t *testing.T) {
	requireClang(t)
	fixtures := map[string]string{
		"computed_goto.c": computedGotoFixture,
		"setjmp.c":        setjmpFixture,
		"atomic.c":        atomicFixture,
		"union.c":         hostileUnionFixture,
		"flexarray.c":     flexArrayFixture,
	}
	for name, fx := range fixtures {
		src := writeTempC(t, name, fx)
		text, got := convertAndRun(t, src, "preserve")
		if !strings.Contains(text, "stubbed by converter") {
			t.Errorf("%s: expected stubbed body:\n%s", name, text)
		}
		if got != "" {
			t.Errorf("%s: stubbed main should print nothing, got %q", name, got)
		}
	}
}

// Differential: arrayParamDecayFixture converted output must match the C original.
const arrayParamDecayFixture = `#include <stdio.h>
static void fill(float h[2][2]) { h[1][0] = 7; }
static int sum2(float h[2][2]) { return (int)(h[1][0] * 10) + (int)(h[0][1] * 100); }
int main(void) {
    float x[2][2];
    x[0][1] = 0.5f;
    fill(x);
    printf("%d\n", sum2(x));
    return 0;
}
`

func TestConvertArrayParamDecayDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "decay.c", arrayParamDecayFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("array-param-decay mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: deepChainAssignFixture converted output must match the C original.
const deepChainAssignFixture = `#include <stdio.h>
#include <string.h>
struct Cell { int v; };
struct Range { struct Cell cells[4]; int n; };
int main(void) {
    struct Range ranges[2];
    memset(ranges, 0, sizeof(ranges));
    ranges[1].cells[2].v = 41;
    ranges[1].cells[2].v += 1;
    ranges[0].cells[0].v = 7;
    printf("%d %d\n", ranges[1].cells[2].v, ranges[0].cells[0].v);
    return 0;
}
`

func TestConvertDeepChainAssignDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "deepchain.c", deepChainAssignFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("deep-chain mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: forContinueFixture converted output must match the C original.
const forContinueFixture = `#include <stdio.h>
int main(void) {
    int s = 0, i;
    for (i = 0; i < 10; i++) {
        if (i % 2) continue;
        s += i;
    }
    printf("%d\n", s);
    return 0;
}
`

func TestConvertForContinueDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "forcont.c", forContinueFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("for-continue mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: whileAssignCondFixture converted output must match the C original.
const whileAssignCondFixture = `#include <stdio.h>
int main(void) {
    int i = 0, s = 0, nleft;
    while ((nleft = 10 - i) > 0) {
        if (i == 3) { i += 2; continue; }
        s += nleft;
        i += 1;
    }
    printf("%d\n", s);
    return 0;
}
`

func TestConvertWhileAssignCondDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "whileassign.c", whileAssignCondFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("while-assign-cond mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: xorAssignFixture converted output must match the C original.
const xorAssignFixture = `#include <stdio.h>
int main(void) {
    unsigned int h = 12345;
    h ^= h << 3;
    h ^= h >> 5;
    h ^= 0x9e3779b9u;
    int a = 10;
    a &= 12;
    a |= 3;
    a ^= a;
    printf("%u %d\n", h, a);
    return 0;
}
`

func TestConvertXorAssignDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "xorassign.c", xorAssignFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("xor-assign mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: fnTypedefParamFixture converted output must match the C original.
const fnTypedefParamFixture = `#include <stdio.h>
typedef void sink_fn(void *ctx, void *data, int size);
struct Ctx { sink_fn *fp; void *ctx; unsigned char buf[64]; int n; };
static void emit(void *ctx, void *data, int size) {
    struct Ctx *s = (struct Ctx *)ctx;
    (void)data;
    s->buf[s->n++] = (unsigned char)size;
}
static void start(struct Ctx *s, sink_fn *fp, void *ctx) { s->fp = fp; s->ctx = ctx; }
static void callit(sink_fn *fp, void *ctx) { fp(ctx, 0, 3); }
int main(void) {
    struct Ctx s = {0};
    start(&s, emit, &s);
    s.fp(&s, 0, 65);
    s.fp(&s, 0, 66);
    printf("%d %d\n", s.buf[0], s.buf[1]);
    callit(emit, &s);
    printf("%d\n", s.buf[2]);
    return 0;
}
`

func TestConvertFnTypedefParamDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "fntd.c", fnTypedefParamFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("fn-typedef-param mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: varargsWritefFixture converted output must match the C original.
const varargsWritefFixture = `#include <stdio.h>
#include <stdarg.h>
static unsigned char outbuf[64];
static int n;
static void wr1(int x) { outbuf[n++] = (unsigned char)x; }
static void wr2(int x) { outbuf[n++] = (unsigned char)x; outbuf[n++] = (unsigned char)(x >> 8); }
static void wr4(int x) { wr2(x); wr2(x >> 16); }
static void writefv(const char *fmt, va_list v) {
    while (*fmt) {
        switch (*fmt++) {
            case ' ': break;
            case '1': wr1(va_arg(v, int)); break;
            case '2': wr2(va_arg(v, int)); break;
            case '4': wr4(va_arg(v, int)); break;
            default: return;
        }
    }
}
static void writef(const char *fmt, ...) {
    va_list v;
    va_start(v, fmt);
    writefv(fmt, v);
    va_end(v);
}
int main(void) {
    writef("11 22 4", 65, 66, 0x4344, 0x4546, 0x4748);
    printf("%d %d %d %d %d %d\n", n, outbuf[0], outbuf[1], outbuf[2], outbuf[3], outbuf[6]);
    return 0;
}
`

func TestConvertVarargsWritefDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "writef.c", varargsWritefFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("varargs-writef mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: signedCharEntropyFixture converted output must match the C original.
const signedCharEntropyFixture = `#include <stdio.h>
#include <stdlib.h>
int main(void) {
    signed char *lb = malloc(16);
    int est = 0;
    for (int i = 0; i < 16; i++) lb[i] = (signed char)(i * 37);
    for (int i = 0; i < 16; i++) est += abs((signed char)lb[i]);
    printf("%d\n", est);
    return 0;
}
`

func TestConvertSignedCharEntropyDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "scent.c", signedCharEntropyFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("signed-char-entropy mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: punnedPtrArithFixture converted output must match the C original.
const punnedPtrArithFixture = `#include <stdio.h>
#include <stdlib.h>
static int *sbraw(int *a) { return (int *)(void *)a - 2; }
int main(void) {
    int *a = malloc(6 * sizeof(int));
    int *d = a + 2;
    sbraw(d)[0] = 55;
    sbraw(d)[1] = 3;
    d[0] = 66;
    printf("%d %d %d %d\n", a[0], a[1], d[0], sbraw(d)[0]);
    return 0;
}
`

func TestConvertPunnedPtrArithDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "punarith.c", punnedPtrArithFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("punned-ptr-arith mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: tentativeGlobalFixture converted output must match the C original.
const tentativeGlobalFixture = `#include <stdio.h>
extern int g_level;
extern int g_flag;
int g_level = 8;
int g_flag = 1;
int main(void) {
    printf("%d %d\n", g_level, g_flag);
    return 0;
}
`

func TestConvertTentativeGlobalDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "tentative.c", tentativeGlobalFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("tentative-global mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: structZeroInitFixture converted output must match the C original.
const structZeroInitFixture = `#include <stdio.h>
struct Ctx { unsigned char buf[4]; int n; char *name; };
int main(void) {
    struct Ctx s = {0};
    s.buf[0] = 65;
    s.buf[1] = 66;
    s.n = 2;
    printf("%d %d %d\n", s.buf[0], s.buf[1], s.n);
    return 0;
}
`

func TestConvertStructZeroInitDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "structzero.c", structZeroInitFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("struct-zero-init mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: stringSubscriptFixture converted output must match the C original.
const stringSubscriptFixture = `#include <stdio.h>
int main(void) {
    const char *tag = "typ1";
    printf("%d %d %d %d\n", "IHDR"[0], tag[1], "a\nb"[2], "IHDR"[3]);
    return 0;
}
`

func TestConvertStringSubscriptDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "strsub.c", stringSubscriptFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("string-subscript mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: sideEffectIndexFixture converted output must match the C original.
const sideEffectIndexFixture = `#include <stdio.h>
int main(void) {
    int a[8];
    int n = 0;
    int i;
    for (i = 0; i < 4; i++) {
        (a[n++] = i * 10, 1);
    }
    printf("%d %d %d %d %d\n", n, a[0], a[1], a[2], a[3]);
    return 0;
}
`

func TestConvertSideEffectIndexDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "sideidx.c", sideEffectIndexFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("side-effect-index mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: derefCompoundPPFixture converted output must match the C original.
const derefCompoundPPFixture = `#include <stdio.h>
#include <stdlib.h>
static void adv(unsigned char **d) { *d += 4; }
int main(void) {
    unsigned char *buf = malloc(16);
    unsigned char *p = buf;
    adv(&p);
    p[0] = 65;
    buf[0] = 66;
    printf("%d %d %d\n", buf[0], p[0], (int)(p - buf));
    return 0;
}
`

func TestConvertDerefCompoundPPDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "derefpp.c", derefCompoundPPFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("deref-compound-pp mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: exponentSizeofFixture converted output must match the C original.
const exponentSizeofFixture = `#include <stdio.h>
static float tiny(void) { return 1.00000002e-32f; }
int main(void) {
    double x = 2.5e10;
    printf("%d %d %zu\n", tiny() > 0.0f ? 1 : 0, x > 1e10 ? 1 : 0, sizeof(unsigned char **));
    return 0;
}
`

func TestConvertExponentSizeofDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "expo.c", exponentSizeofFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("exponent/sizeof mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: localEnumFixture converted output must match the C original.
const localEnumFixture = `#include <stdio.h>
enum big_state { BS_HDR, BS_STORED, BS_FIXED, BS_DYN };
static int step(int in) {
    enum small_state { SS_A, SS_B, SS_C };
    enum small_state st = SS_A;
    if (in > 10) st = SS_C;
    else if (in > 5) st = SS_B;
    switch (st) {
        case SS_A: return 1;
        case SS_B: return 2;
        default: return 3;
    }
}
int main(void) {
    enum big_state b = BS_DYN;
    printf("%d %d %d %d\n", step(3), step(7), step(20), (int)b);
    return 0;
}
`

func TestConvertLocalEnumDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "localenum.c", localEnumFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("local-enum mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: builtinClzFixture converted output must match the C original.
const builtinClzFixture = `#include <stdio.h>
static int ilog2u(unsigned n) { return 31 - __builtin_clz(n); }
static int ctz32(unsigned n) { return __builtin_ctz(n); }
int main(void) {
    printf("%d %d %d %d\n", ilog2u(1), ilog2u(255), ilog2u(256), ctz32(40));
    return 0;
}
`

func TestConvertBuiltinClzDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "clz.c", builtinClzFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("builtin-clz mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: typeFuncNameCollisionFixture converted output must match the C original.
const typeFuncNameCollisionFixture = `#include <stdio.h>
enum blk_type { BT_A, BT_B };
struct match { int off; int len; };
static enum blk_type blk_type(int x) { return x ? BT_B : BT_A; }
static int match(int off, int len) { return off * 100 + len; }
int main(void) {
    printf("%d %d %d\n", (int)blk_type(1), (int)blk_type(0), match(3, 4));
    return 0;
}
`

func TestConvertTypeFuncNameCollisionDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "namecollide.c", typeFuncNameCollisionFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("type/func name-collision mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: rowDecayMaterializeFixture converted output must match the C original.
const rowDecayMaterializeFixture = `#include <stdio.h>
static float sumrow(int idx) {
    static const float basis[3][4] = {{1,2,3,4},{10,20,30,40},{100,200,300,400}};
    const float *row = basis[idx];
    float s = 0;
    for (int i = 0; i < 4; i++) s += row[i] * (i + 1);
    return s;
}
int main(void) {
    printf("%d %d %d\n", (int)sumrow(0), (int)sumrow(1), (int)sumrow(2));
    return 0;
}
`

func TestConvertRowDecayMaterializeDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "rowdecay.c", rowDecayMaterializeFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("row-decay-materialize mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: structElemAliasingFixture converted output must match the C original.
const structElemAliasingFixture = `#include <stdio.h>
struct Node { int x; struct Node *next; };
struct Ctx { struct Node extra[2]; struct Node *head; };
static void init(struct Ctx *c) {
    c->head = &c->extra[0];
    c->extra[0].x = 7;
    c->extra[0].next = &c->extra[1];
    c->extra[1].x = 9;
}
int main(void) {
    struct Ctx c = {0};
    init(&c);
    printf("%d %d %d\n", c.head->x, c.head->next->x, c.extra[1].x);
    return 0;
}
`

func TestConvertStructElemAliasingDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "elemalias.c", structElemAliasingFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("struct-elem-aliasing mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: qsortComparatorFixture converted output must match the C original.
const qsortComparatorFixture = `#include <stdio.h>
#include <stdlib.h>
struct Item { int key; int ord; };
static int bykey(const void *a, const void *b) {
    const struct Item *x = (const struct Item *)a;
    const struct Item *y = (const struct Item *)b;
    return x->key - y->key;
}
int main(void) {
    struct Item *items = malloc(5 * sizeof(struct Item));
    items[0] = (struct Item){5,0};
    items[1] = (struct Item){2,1};
    items[2] = (struct Item){9,2};
    items[3] = (struct Item){2,3};
    items[4] = (struct Item){7,4};
    qsort(items, 5, sizeof(struct Item), bykey);
    printf("%d %d %d %d %d\n", items[0].ord, items[1].ord, items[2].ord, items[3].ord, items[4].ord);
    free(items);
    return 0;
}
`

func TestConvertQsortComparatorDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "qsortcmp.c", qsortComparatorFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("qsort-comparator mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: bswapLowerFixture converted output must match the C original.
const bswapLowerFixture = `#include <stdio.h>
int main(void) {
    printf("%u %u %llu\n", __builtin_bswap16(0x1234), __builtin_bswap32(0x12345678u), (unsigned long long)__builtin_bswap64(0x0123456789abcdefULL));
    return 0;
}
`

func TestConvertBswapLowerDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "bswap.c", bswapLowerFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("bswap-lower mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: enumNegativeFixture converted output must match the C original.
const enumNegativeFixture = `#include <stdio.h>
enum meta_type { MT_NONE = 0, MT_A = 4, MT_B = 8, MT_ALL = -2, MT_ALLU = -1 };
static int check(enum meta_type t) { return (int)t; }
int main(void) {
    printf("%d %d %d %d\n", check(MT_ALL), check(MT_ALLU), check(MT_A), check(MT_NONE));
    return 0;
}
`

func TestConvertEnumNegativeDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "enumneg.c", enumNegativeFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("enum-negative mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: wideStringFixture converted output must match the C original.
const wideStringFixture = `#include <stdio.h>
#include <wchar.h>
int main(void) {
    printf("%d %d\n", (int)L"rb"[0], (int)L"rb"[1]);
    return 0;
}
`

func TestConvertWideStringDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "wide.c", wideStringFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("wide-string mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: callbackDecayFixture converted output must match the C original.
const callbackDecayFixture = `#include <stdio.h>
#include <string.h>
typedef int (*rd_fn)(void *ctx, void *dst, int n);
struct S { unsigned char buf[4]; int n; };
static int readinto(void *ctx, void *dst, int n) { (void)ctx; memcpy(dst, "abcd", n); return n; }
int main(void) {
    struct S s = {0};
    rd_fn r = readinto;
    s.n = r(0, s.buf, 4);
    printf("%d %d %d %d %d\n", s.n, s.buf[0], s.buf[1], s.buf[2], s.buf[3]);
    return 0;
}
`

func TestConvertCallbackDecayDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "cbdecay.c", callbackDecayFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("callback-decay mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: stringToVoidParamFixture converted output must match the C original.
const stringToVoidParamFixture = `#include <stdio.h>
static int wr(void *p, int n) {
    unsigned char *c = (unsigned char *)p;
    int s = 0;
    for (int i = 0; i < n; i++) s += c[i];
    return s;
}
int main(void) {
    char *tag = "smpl";
    printf("%d %d\n", wr("inst", 4), wr(tag, 4));
    return 0;
}
`

func TestConvertStringToVoidParamDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "strvoid.c", stringToVoidParamFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("string-to-void-param mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: structDeepCopyFixture converted output must match the C original.
const structDeepCopyFixture = `#include <stdio.h>
#include <string.h>
struct Lms { int w[2]; int h[2]; };
static int trial(struct Lms *base) {
    struct Lms cand = *base;
    cand.w[0] += 100;
    cand.h[1] = 42;
    return cand.w[0] + cand.h[1];
}
int main(void) {
    struct Lms base = {{1, 2}, {3, 4}};
    int r = trial(&base);
    printf("%d %d %d %d\n", r, base.w[0], base.h[1], base.w[1]);
    return 0;
}
`

func TestConvertStructDeepCopyDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "deepcpy.c", structDeepCopyFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("struct-deep-copy mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: typedefCastWidthFixture converted output must match the C original.
const typedefCastWidthFixture = `#include <stdio.h>
typedef unsigned long long u64x;
int main(void) {
    unsigned long long v = ((u64x)0x716f6166ULL << 32) | 5000ULL;
    printf("%llu %llu\n", v >> 32, v & 4294967295ULL);
    return 0;
}
`

func TestConvertTypedefCastWidthDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "castwidth.c", typedefCastWidthFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("typedef-cast-width mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: castDerefLaneFixture converted output must match the C original.
const castDerefLaneFixture = `#include <stdio.h>
#include <stdlib.h>
static float get_radius(void *userdata) { return *(float *)userdata; }
static float get_first_int(void *userdata) { return *(int *)userdata; }
int main(void) {
    float r = 0.8f;
    int n = 7;
    printf("%d %d\n", (int)(get_radius(&r) * 1000), (int)get_first_int(&n));
    return 0;
}
`

func TestConvertCastDerefLaneDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "castderef.c", castDerefLaneFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("cast-deref-lane mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: derefMemberLHSFixture converted output must match the C original.
const derefMemberLHSFixture = `#include <stdio.h>
#include <stdlib.h>
struct Ctx { int perm; int other; };
static int init(struct Ctx **ctx) {
    *ctx = malloc(sizeof(struct Ctx));
    (*ctx)->perm = 42;
    (*ctx)->other = 7;
    return (*ctx)->perm + (*ctx)->other;
}
static void inc(struct Ctx *d) { (*d).perm += 1; (*d).other += 2; }
int main(void) {
    struct Ctx *c = NULL;
    int r = init(&c);
    printf("%d %d %d\n", r, c->perm, c->other);
    inc(c);
    printf("%d %d\n", c->perm, c->other);
    free(c);
    return 0;
}
`

func TestConvertDerefMemberLHSDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "dereflhs.c", derefMemberLHSFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("deref-member-LHS mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: anonGlobalStructFixture converted output must match the C original.
const anonGlobalStructFixture = `#include <stdio.h>
static struct { int gridsize; float *points; } sort_ctx;
static int use_it(void) {
    sort_ctx.gridsize = 5;
    return sort_ctx.gridsize * 2;
}
int main(void) {
    printf("%d\n", use_it());
    return 0;
}
`

func TestConvertAnonGlobalStructDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "anonglobal.c", anonGlobalStructFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("anon-global-struct mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Hostile-but-convertible constructs must still match the C
// original exactly (differential, not stubbed).
const hostile2Fixture = `#include <stdio.h>
#include <string.h>
struct P { int x, y, z; };
static float vla_sum(int n, float a[n]) {
    float s = 0;
    for (int i = 0; i < n; i++) s += a[i];
    return s;
}
static int kr(a, b) int a; float b; { return a + (int)b; }
int main(void) {
    float arr[] = {1.5f, 2.5f, 3.0f, 4.0f};
    printf("vla %d\n", (int)(vla_sum(4, arr) * 2));
    struct P p = { .z = 3, .x = 1, .y = 2 };
    printf("desig %d %d %d\n", p.x, p.y, p.z);
    struct P q = (struct P){10, 20, 30};
    q.y = 99;
    printf("comp %d %d %d\n", q.x, q.y, q.z);
    printf("kr %d\n", kr(40, 2.5f));
    return 0;
}
`

func TestConvertHostile2Differential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "hostile2.c", hostile2Fixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("hostile2 mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Second hostile family: Duff's device, _Generic and nested
// functions must likewise stub honestly.
const duffFixture = `#include <stdio.h>
static int duff(const char *s, int n) {
    int count = 0;
    switch (n % 4) {
    case 0: do { count += *s++;
    case 3: count += *s++;
    case 2: count += *s++;
    case 1: count += *s++;
            } while (--n > 0);
    }
    return count;
}
int main(void) { printf("%d\n", duff("abcdefghij", 10)); return 0; }
`

const genericFixture = `#include <stdio.h>
static int generic1(int x) { return _Generic((x), int: 100, float: 200, default: 300); }
int main(void) { printf("%d\n", generic1(1)); return 0; }
`

const nestedFnFixture = `#include <stdio.h>
static int outer(int x) {
    int nested(int y) { return y * 2; }
    return nested(x) + 1;
}
int main(void) { printf("%d\n", outer(20)); return 0; }
`

func TestConvertHostile2Stubs(t *testing.T) {
	requireClang(t)
	fixtures := map[string]string{
		"duff.c":    duffFixture,
		"generic.c": genericFixture,
		"nested.c":  nestedFnFixture,
	}
	for name, fx := range fixtures {
		src := writeTempC(t, name, fx)
		text, _ := convertAndRun(t, src, "preserve")
		if !strings.Contains(text, "stubbed by converter") {
			t.Errorf("%s: expected stubbed body:\n%s", name, text)
		}
	}
}

// Conversion must be deterministic (byte-identical repeat runs),
// and strict mode must fail on the Duff fixture (unsupported decl
// skipped) instead of silently emitting a degraded body.
func TestConvertDeterminismAndStrict(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "strict.c", duffFixture)
	one := filepath.Join(t.TempDir(), "one.ahoy")
	two := filepath.Join(t.TempDir(), "two.ahoy")
	if code := runFromC(cConvertOptions{Input: src, Out: one, Mode: "full", Arena: "preserve"}); code != 0 {
		t.Fatalf("first conversion exit %d", code)
	}
	if code := runFromC(cConvertOptions{Input: src, Out: two, Mode: "full", Arena: "preserve"}); code != 0 {
		t.Fatalf("second conversion exit %d", code)
	}
	b1, err := os.ReadFile(one)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := os.ReadFile(two)
	if err != nil {
		t.Fatal(err)
	}
	if string(b1) != string(b2) {
		t.Fatalf("conversion is not deterministic")
	}
	three := filepath.Join(t.TempDir(), "three.ahoy")
	if code := runFromC(cConvertOptions{Input: src, Out: three, Mode: "full", Arena: "preserve", Strict: true}); code == 0 {
		t.Fatalf("strict conversion of Duff fixture should fail (unsupported decl skipped)")
	}
}

// Differential: switchFallthroughFixture converted output must match the C original.
const switchFallthroughFixture = `#include <stdio.h>
static int classify(int x) {
    int r = 0;
    switch (x) {
    case 1:
        r += 1;
    case 2:
        r += 2;
    case 3:
        r += 4;
        break;
    case 4:
        r += 8;
        break;
    default:
        r += 16;
    }
    return r;
}
static int midbreak(int x) {
    int r = 0;
    switch (x) {
    case 1:
        r += 1;
        if (x > 0) break;
        r += 100;
    case 2:
        r += 2;
        break;
    default:
        r += 4;
    }
    return r;
}
int main(void) {
    printf("%d %d %d %d %d %d %d %d\n", classify(1), classify(2), classify(3), classify(4), classify(9), midbreak(1), midbreak(2), midbreak(7));
    return 0;
}
`

func TestConvertSwitchFallthroughDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "fallthrough.c", switchFallthroughFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("switch-fallthrough mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: sizeofStructArrayFixture converted output must match the C original.
const sizeofStructArrayFixture = `#include <stdio.h>
#include <string.h>
struct Packet { unsigned char size; unsigned char type; unsigned char channel; int pad; };
int main(void) {
    struct Packet packets[10];
    memset(packets, 0, sizeof(packets));
    packets[2].channel = 4;
    printf("%d %d %d\n", (int)(sizeof(packets) / sizeof(struct Packet)), (int)sizeof(packets), packets[2].channel);
    return 0;
}
`

func TestConvertSizeofStructArrayDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "szstruct.c", sizeofStructArrayFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("sizeof-struct-array mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: packedStructDecayFixture converted output must match the C original.
const packedStructDecayFixture = `#include <stdio.h>
#include <stdlib.h>
#include <string.h>
struct Item { int key; int val; };
static int cmp_item(const void *a, const void *b) {
    const struct Item *ia = (const struct Item *)a;
    const struct Item *ib = (const struct Item *)b;
    return ia->key - ib->key;
}
static int cmp_rev(const void *a, const void *b) {
    const struct Item *ia = (const struct Item *)a;
    const struct Item *ib = (const struct Item *)b;
    return ib->key - ia->key;
}
struct Bag { struct Item items[4]; int n; };
static void sort_bag(struct Bag *bag) {
    qsort(bag->items, bag->n, sizeof(struct Item), cmp_item);
}
static struct Item globals[3] = {{3,30},{1,10},{2,20}};
int main(void) {
    struct Item items[5] = {{5,50},{2,20},{8,80},{1,10},{3,30}};
    qsort(items, 5, sizeof(struct Item), cmp_item);
    for (int i = 0; i < 5; i++) printf("%d:%d ", items[i].key, items[i].val);
    printf("\n");
    struct Item copy[5];
    memcpy(copy, items, sizeof(items));
    qsort(copy, 5, sizeof(struct Item), cmp_rev);
    for (int i = 0; i < 5; i++) printf("%d:%d ", copy[i].key, copy[i].val);
    printf("\n");
    struct Bag bag;
    bag.n = 4;
    bag.items[0].key = 9; bag.items[0].val = 90;
    bag.items[1].key = 4; bag.items[1].val = 40;
    bag.items[2].key = 7; bag.items[2].val = 70;
    bag.items[3].key = 1; bag.items[3].val = 10;
    sort_bag(&bag);
    for (int i = 0; i < bag.n; i++) printf("%d:%d ", bag.items[i].key, bag.items[i].val);
    printf("\n");
    qsort(globals, 3, sizeof(struct Item), cmp_item);
    for (int i = 0; i < 3; i++) printf("%d:%d ", globals[i].key, globals[i].val);
    printf("\n");
    qsort(&items[0], 5, sizeof(struct Item), cmp_rev);
    for (int i = 0; i < 5; i++) printf("%d:%d ", items[i].key, items[i].val);
    printf("\n");
    return 0;
}
`

func TestConvertPackedStructDecayDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "packed.c", packedStructDecayFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("packed-struct-decay mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: packedNDDecayFixture converted output must match the C original.
const packedNDDecayFixture = `#include <stdio.h>
#include <stdlib.h>
#include <string.h>
static unsigned char g_sh[4][8];
static unsigned dig(unsigned x) { return x; }
int main(void) {
    unsigned buf[8][3] = {};
    unsigned sz = 0;
    for (int i = 0; i < 6; i++) {
        buf[sz][0] = (unsigned)(i * 3 + 0);
        buf[sz][1] = (unsigned)(i * 3 + 1);
        buf[sz][2] = (unsigned)(i * 3 + 2);
        sz++;
    }
    for (unsigned i = 0; i + 1 < sz; i++) {
        memmove(&buf[i][0], &buf[i + 1][0], (sz - i - 1) * sizeof(buf[0]));
        sz--;
    }
    unsigned s = 0;
    for (unsigned i = 0; i < sz; i++) s += buf[i][0] * 100u + buf[i][1] * 10u + buf[i][2];
    printf("%u\n", s);
    /* row-decay memcpy forms, backward same-root memmove, nested-call size arg */
    unsigned b2[4][3] = {};
    b2[0][0] = 7; b2[0][1] = 8; b2[0][2] = 9;
    memcpy(b2[2], b2[0], sizeof(b2[0]));
    memcpy(&b2[3][0], &b2[0][0], dig(sizeof(b2[0])));
    memmove(&b2[3][0], &b2[2][0], sizeof(b2[0]));
    printf("%u\n", b2[2][0] * 100u + b2[2][1] * 10u + b2[2][2] + b2[3][0] * 100u + b2[3][1] * 10u + b2[3][2]);
    /* 3D local rows */
    float corners[4][3][3];
    float p[3] = { 1.5f, 2.5f, 3.5f };
    memset(corners, 0, sizeof(corners));
    for (int t = 0; t < 3; t++) {
        memcpy(corners[t][0], p, sizeof(p));
        memcpy(corners[t][1], p, sizeof(p));
        memcpy(corners[t][2], p, sizeof(p));
    }
    memcpy(&corners[1][2][0], p, sizeof(p));
    float fs = 0;
    for (int t = 0; t < 3; t++)
        for (int i = 0; i < 3; i++)
            for (int j = 0; j < 3; j++)
                fs += corners[t][i][j];
    printf("%f\n", (double)fs);
    /* global 2D byte table row fill */
    for (int m = 0; m < 4; m++) {
        unsigned char sh[8];
        for (int i = 0; i < 8; i++) sh[i] = (unsigned char)(m * 8 + i);
        memcpy(&g_sh[m][0], sh, 8);
    }
    unsigned gs = 0;
    for (int m = 0; m < 4; m++)
        for (int i = 0; i < 8; i++) gs += g_sh[m][i];
    printf("%u\n", gs);
    return 0;
}
`

func TestConvertPackedNDDecayDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "packednd.c", packedNDDecayFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("packed-nd-decay mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: mixedAnonUnionFixture converted output must match the C original.
const mixedAnonUnionFixture = `#include <stdio.h>
#include <stdint.h>
union Mixed { unsigned int ui; double d; };
union Dual { float f; unsigned int ui; };
static float getf(union { float f; int32_t i; } u) { return u.f; }
static unsigned geti(union { float f; int32_t i; } u) { return (unsigned int)u.i; }
static double getd(union Mixed m) { return m.d; }
int main(void) {
	union Mixed m = { 0x3ff00000u };
	printf("mixed %f %u\n", (double)m.d, m.ui);
	m.d = 2.5;
	printf("mixed2 %u %f\n", m.ui, (double)m.d);
	union Mixed m2;
	m2.ui = 0x40000000u;
	printf("mixed3 %f\n", (double)m2.d);
	union { float f; int32_t i; } w;
	w.f = 1.25f;
	printf("param %f %f\n", (double)w.f, (double)getd(m));
	union Dual d = { 3.5f };
	printf("dual %f %u\n", (double)d.f, d.ui);
	return 0;
}
`

func TestConvertMixedAnonUnionDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "mixunion.c", mixedAnonUnionFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("mixed-anon-union mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: decayedArrayParamFixture converted output must match the C original.
const decayedArrayParamFixture = `#include <stdio.h>
#include <string.h>
static float sumRows(const float (*pts)[3], int n) {
	float s = 0;
	for (int i = 0; i < n; i++) s += pts[i][0] + pts[i][1] + pts[i][2];
	return s;
}
static void hist3(unsigned int (*h)[3], const unsigned int *data, int n) {
	for (int i = 0; i < n; i++) h[0][data[i] % 3] += 1;
}
struct Bag { float pts[4][3]; unsigned int hist[4][3]; };
static unsigned int glob[3][3] = {{1,2,3},{4,5,6},{7,8,9}};
int main(void) {
	float arr[4][3] = {{1,2,3},{4,5,6},{7,8,9},{10,11,12}};
	printf("sum %f %f\n", (double)sumRows(arr, 4), (double)sumRows(&arr[0], 4));
	printf("row %f %f %f\n", (double)arr[1][0], (double)arr[1][1], (double)arr[1][2]);
	unsigned int data[7] = {0,1,2,3,4,5,6};
	unsigned int (*hp)[3] = glob;
	hist3(hp, data, 7);
	printf("hist %u %u %u %u %u %u\n", glob[0][0], glob[0][1], glob[0][2], glob[1][0], glob[1][1], glob[1][2]);
	struct Bag bag;
	memset(&bag, 0, sizeof(bag));
	memcpy(bag.pts, arr, sizeof(arr));
	printf("bagsum %f\n", (double)sumRows(bag.pts, 4));
	hist3(bag.hist, data, 7);
	printf("baghist %u %u %u\n", bag.hist[0][0], bag.hist[0][1], bag.hist[0][2]);
	return 0;
}
`

// Deref-of-decayed-array-param shapes: `(*row)[i]` float compound
// stores bind a typed row temp (decayedArrayElemType) at the
// deref-store site; `(*p)[i].field` reads temp-bind the row shell;
// whole-array callers pass the shell, row callers the row shell.
const derefNDParamFixture = `#include <stdio.h>
struct Item { int key; int val; };
static float scaleRow(float (*row)[3], float f) {
	(*row)[0] *= f;
	(*row)[1] *= f;
	(*row)[2] *= f;
	return (*row)[0] + (*row)[1] + (*row)[2];
}
static int firstKey(struct Item (*p)[4]) { return (*p)[0].key; }
static int secondVal(struct Item (*p)[4]) { return (*p)[1].val; }
static float rowSum(const float (*pts)[3], int n) {
	float s = 0;
	for (int i = 0; i < n; i++) s += pts[i][0] + pts[i][1] + pts[i][2];
	return s;
}
int main(void) {
	float arr[4][3] = {{1,2,3},{4,5,6},{7,8,9},{10,11,12}};
	float sc = scaleRow(&arr[1], 2.0f);
	printf("scaled %f %f %f %f\n", (double)sc, (double)arr[1][0], (double)arr[1][1], (double)arr[1][2]);
	struct Item items[4] = {{10,100},{20,200},{30,300},{40,400}};
	printf("keys %d %d\n", firstKey((struct Item (*)[4])items), secondVal((struct Item (*)[4])items));
	printf("rowsum %f\n", (double)rowSum(arr, 1));
	return 0;
}
`

func TestConvertDerefNDParamDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "derefnd.c", derefNDParamFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("deref-nd-param mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Decay-to-element-pointer bindings (`T *r = *param`, assignment
// form, `*param + k`): the param shell is the row; accesses
// substitute it via slot-decay tracking (typed temp binds at
// emission), and passing r to a typed T* callee materializes a
// packed copy with copy-back. ND `pts[i]` row bindings and
// whole-1D-array params ride the same machinery.
const elemDecayFixture = `#include <stdio.h>
struct Item { int key; int val; };
static float scaleRowDecay(float (*row)[3], float f) {
	float *r = *row;
	r[0] *= f;
	r[1] *= f;
	r[2] *= f;
	return r[0] + r[1] + r[2];
}
static float sumFirst(float (*p)[3]) {
	float *r = *p;
	return r[0] + r[1] + r[2];
}
static int bumpItems(struct Item (*p)[4]) {
	struct Item *r = *p;
	r[0].key += 1;
	r[1].val += 10;
	return r[0].key + r[1].val;
}
static float scaleAssign(float (*row)[3], float f) {
	float *r;
	r = *row;
	r[2] *= f;
	return r[2];
}
static float sumOff(float (*row)[3]) {
	float *r = *row + 1;
	return r[0] * 10.0f + r[1];
}
static float sum3(float *a) { return a[0] + a[1] + a[2]; }
static float viaHelper(float (*row)[3]) {
	float *r = *row;
	float v = sum3(r);
	return v;
}
static float viaLocal(float (*row)[3]) {
	float local[3] = {4.0f, 5.0f, 6.0f};
	float *d = local;
	float v = sum3(d);
	return v + *row[0];
}
static float sumRows(float pts[][3], int n) {
	float s = 0;
	for (int i = 0; i < n; i++) {
		float *r = pts[i];
		s += r[0] + r[1] + r[2];
	}
	return s;
}
static void scaleAll(float pts[][3], int n, float f) {
	for (int i = 0; i < n; i++) {
		float *r = pts[i];
		r[0] *= f;
		r[1] *= f;
		r[2] *= f;
	}
}
int main(void) {
	float arr[4][3] = {{1,2,3},{4,5,6},{7,8,9},{10,11,12}};
	float sc = scaleRowDecay(&arr[1], 2.0f);
	printf("scaled %f %f %f %f\n", (double)sc, (double)arr[1][0], (double)arr[1][1], (double)arr[1][2]);
	printf("first %f %f\n", (double)sumFirst(&arr[1]), (double)sumFirst(&arr[2]));
	struct Item items[4] = {{10,100},{20,200},{30,300},{40,400}};
	int bv = bumpItems((struct Item (*)[4])items);
	printf("bump %d %d %d\n", bv, items[0].key, items[1].val);
	float av = scaleAssign(&arr[3], 3.0f);
	printf("assign %f %f\n", (double)av, (double)arr[3][2]);
	printf("off %f\n", (double)sumOff(&arr[2]));
	printf("helper %f\n", (double)viaHelper(&arr[2]));
	printf("local %f\n", (double)viaLocal(&arr[0]));
	float arr2[3][3] = {{1,1,1},{2,2,2},{3,3,3}};
	printf("rows %f\n", (double)sumRows(arr2, 3));
	scaleAll(arr2, 3, 10.0f);
	printf("scaledall %f %f %f\n", (double)arr2[0][1], (double)arr2[1][2], (double)arr2[2][0]);
	return 0;
}
`

func TestConvertElemDecayDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "elemdecay.c", elemDecayFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("elem-decay mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Subarray-param call-site resolution: `&arr[0]` and plain
// whole-array decay to a `T (*)[dims]` param pass the first
// ROW shell when the parent is ND with dims[1:] == param dims
// and the callee uses the param by row convention (deref/
// decay bindings, no chained `p[i][j]` reads — gated by
// paramRowConvention). Outer-convention callees and
// pointer-to-whole params keep the whole shell.
const subarrayDecayFixture = `#include <stdio.h>
static float sumFirstRow(float (*p)[3]) {
	float *r = *p;
	return r[0] + r[1] + r[2];
}
static float sumRowDeref(float (*p)[3]) {
	return (*p)[0] + (*p)[1] + (*p)[2];
}
static void scaleFirstRow(float (*p)[3], float f) {
	float *r = *p;
	r[0] *= f;
	r[1] *= f;
	r[2] *= f;
}
static float sumOuter(float pts[][3], int n) {
	float s = 0;
	for (int i = 0; i < n; i++) {
		float *r = pts[i];
		s += r[0] + r[1] + r[2];
	}
	return s;
}
static float sumWhole(float (*p)[4][3]) {
	return (*p)[0][0] + (*p)[3][2];
}
int main(void) {
	float arr[4][3] = {{1,2,3},{4,5,6},{7,8,9},{10,11,12}};
	printf("rowdecay %f %f\n", (double)sumFirstRow(arr), (double)sumFirstRow(&arr[0]));
	printf("rowderef %f %f\n", (double)sumRowDeref(arr), (double)sumRowDeref(&arr[0]));
	float before = arr[0][1];
	scaleFirstRow(arr, 10.0f);
	printf("scaled %f %f\n", (double)before, (double)arr[0][1]);
	printf("outer %f %f\n", (double)sumOuter(arr, 4), (double)sumOuter(&arr[0], 4));
	printf("whole %f\n", (double)sumWhole((float (*)[4][3])&arr[0]));
	printf("rowsum %f\n", (double)sumFirstRow(&arr[2]));
	return 0;
}
`

func TestConvertSubarrayDecayCallDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "subdecay.c", subarrayDecayFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("subarray-decay mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Packed decay in return position: `return callee(slotDecayPtr)`
// materializes the packed copy, binds the call result, runs
// copy-back (callee mutations land in the caller's slot array),
// then returns. Pointer-returning (aliasing) callees stay
// un-packed all-or-nothing (returnPackUnsafe).
const returnPackFixture = `#include <stdio.h>
struct Item { int key; int val; };
static float scaleSum(float *a, float f) {
	a[0] *= f;
	a[1] *= f;
	a[2] *= f;
	return a[0] + a[1] + a[2];
}
static int bumpSum(struct Item *d) {
	d[1].val = 99;
	d[2].key += 100;
	return d[0].key + d[1].val;
}
static float viaScale(float (*row)[3], float f) {
	float *r = *row;
	return scaleSum(r, f);
}
static int viaBump(struct Item (*p)[3]) {
	struct Item *r = *p;
	return bumpSum(r);
}
static float viaLocal(void) {
	float local[3] = {4.0f, 5.0f, 6.0f};
	float *d = local;
	return scaleSum(d, 2.0f);
}
int main(void) {
	float arr[4][3] = {{1,2,3},{4,5,6},{7,8,9},{10,11,12}};
	float v = viaScale(&arr[1], 2.0f);
	printf("scale %f %f %f %f\n", (double)v, (double)arr[1][0], (double)arr[1][1], (double)arr[1][2]);
	struct Item items[3] = {{3,30},{1,10},{2,20}};
	int b = viaBump((struct Item (*)[3])items);
	printf("bump %d %d %d\n", b, items[1].val, items[2].key);
	printf("local %f\n", (double)viaLocal());
	return 0;
}
`

func TestConvertReturnPackDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retpack.c", returnPackFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-pack mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Packed decay for wrapped return expressions (`return f(d) + 1`,
// `* 2`, unary -, cast/paren wraps, calls in ternary conditions):
// the whole return expression is emitted with materialization
// enabled, bound to a temp, copy-backs run, then the temp is
// returned — callee mutations land before the return.
const returnWrapFixture = `#include <stdio.h>
struct Item { int key; int val; };
static float scaleSum(float *a, float f) {
	a[0] *= f;
	a[1] *= f;
	a[2] *= f;
	return a[0] + a[1] + a[2];
}
static int bumpSum(struct Item *d) {
	d[1].val = 99;
	d[2].key += 100;
	return d[0].key + d[1].val;
}
static float wrapAdd(float (*row)[3], float f) {
	float *r = *row;
	return scaleSum(r, f) + 1.0f;
}
static int wrapBump(struct Item (*p)[3]) {
	struct Item *r = *p;
	return bumpSum(r) * 2;
}
static float wrapCmp(float (*row)[3], float f) {
	float *r = *row;
	return scaleSum(r, f) > 20.0f ? 0.5f : 0.25f;
}
static float wrapNeg(float (*row)[3], float f) {
	float *r = *row;
	return -scaleSum(r, f);
}
static float wrapParen(float (*row)[3], float f) {
	float *r = *row;
	return (float)(scaleSum(r, f) + 0.5);
}
static float wrapTwice(float (*row)[3], float f) {
	float *r = *row;
	return scaleSum(r, f) + scaleSum(r, f);
}
static float declTwice(float (*row)[3], float f) {
	float *r = *row;
	float v = scaleSum(r, f) + scaleSum(r, f);
	return v;
}
int main(void) {
	float arr[4][3] = {{1,2,3},{4,5,6},{7,8,9},{10,11,12}};
	float v = wrapAdd(&arr[1], 2.0f);
	printf("add %f %f %f %f\n", (double)v, (double)arr[1][0], (double)arr[1][1], (double)arr[1][2]);
	struct Item items[3] = {{3,30},{1,10},{2,20}};
	int b = wrapBump((struct Item (*)[3])items);
	printf("bump %d %d %d\n", b, items[1].val, items[2].key);
	float c = wrapCmp(&arr[2], 1.0f);
	printf("cmp %f %f\n", (double)c, (double)arr[2][0]);
	float n = wrapNeg(&arr[3], 3.0f);
	printf("neg %f %f\n", (double)n, (double)arr[3][2]);
	float p = wrapParen(&arr[0], 1.0f);
	printf("paren %f %f\n", (double)p, (double)arr[0][2]);
	float t = wrapTwice(&arr[0], 2.0f);
	printf("twice %f %f %f\n", (double)t, (double)arr[0][0], (double)arr[0][2]);
	float arr2[1][3] = {{1,1,1}};
	float dv = declTwice(&arr2[0], 2.0f);
	printf("decltwice %f %f\n", (double)dv, (double)arr2[0][0]);
	return 0;
}
`

func TestConvertReturnWrapDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retwrap.c", returnWrapFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-wrap mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Packed decay in condition contexts: packed calls in if/while/
// do-while/for conditions, ternary conditions, and switch
// discriminants materialize, bind the condition, run copy-back
// BEFORE the branch/loop body reads the mutated array
// (emitCondPacked + bindCondPackedTemp; aliasing returns stay
// un-packed via condPack).
const condPackFixture = `#include <stdio.h>
struct Item { int key; int val; };
static int adv(struct Item *d) {
	d[0].val += 10;
	return d[0].val;
}
static float scaleSum(float *a, float f) {
	a[0] *= f;
	a[1] *= f;
	a[2] *= f;
	return a[0] + a[1] + a[2];
}
int main(void) {
	struct Item items[3] = {{3,0},{1,10},{2,20}};
	struct Item *d = items;
	if (adv(d) > 35) {
		printf("then %d %d\n", items[0].val, d[1].val);
	} else {
		printf("else %d\n", items[0].val);
	}
	if (adv(d) > 100) {
		printf("then2\n");
	} else {
		printf("else2 %d\n", items[0].val);
	}
	items[0].val = 0;
	int sum = 0;
	while (adv(d) < 35) {
		sum += d[0].val;
	}
	printf("while %d %d\n", sum, items[0].val);
	items[0].val = 0;
	int cnt = 0;
	do {
		cnt++;
	} while (adv(d) < 25 && cnt < 10);
	printf("do %d %d\n", cnt, items[0].val);
	items[0].val = 0;
	int tot = 0;
	for (int i = 0; i < 3; i++) {
		if (adv(d) > 15) tot += d[1].val;
	}
	printf("for %d %d\n", tot, items[0].val);
	int t = adv(d) > 100 ? 1 : items[0].val;
	printf("tern %d %d\n", t, items[0].val);
	float arr[3] = {1,2,3};
	float *r = arr;
	if (scaleSum(r, 10.0f) > 50.0f) {
		printf("fthen %f %f\n", (double)arr[0], (double)r[1]);
	} else {
		printf("felse\n");
	}
	switch (adv(d)) {
	case 50:
		printf("sw50 %d\n", items[0].val);
		break;
	default:
		printf("swdef %d\n", items[0].val);
		break;
	}
	return 0;
}
`

func TestConvertCondPackDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "condpack.c", condPackFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("cond-pack mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Packed returns for param+const-returning callees (`return identF(r)`,
// `return shiftF(r)`): the argument packs, copy-back runs, and the
// SLOT-BASE spelling is returned instead of the freed packed result
// (slotReturnSpelling via returnOffsetInfoFor, now composing through
// decay bindings and ident-style calls). Caller-side tracking
// (decayBaseAndOffset, incl. `&arr[i]` and static-base returns)
// makes returned-pointer writes land in the caller's array.
// Also pins init-once semantics for multi-line static-local inits.
const returnPtrFixture = `#include <stdio.h>
struct Item { int key; int val; };
static float *identF(float *a) { return a; }
static float *shiftF(float *a) { return a + 1; }
static float *mutIdentF(float *a) { a[1] = 42.0f; return a; }
static struct Item *identS(struct Item *d) { return d; }
static float *viaIdentRow(float (*row)[3]) {
	float *r = *row;
	return identF(r);
}
static float *viaShiftRow(float (*row)[3]) {
	float *r = *row;
	return shiftF(r);
}
static float *viaMutRow(float (*row)[3]) {
	float *r = *row;
	return mutIdentF(r);
}
static struct Item *viaIdentStruct(struct Item (*p)[3]) {
	struct Item *r = *p;
	return identS(r);
}
static float *viaIdentLocal(void) {
	static float local[3] = {4,5,6};
	return identF(local);
}
int main(void) {
	float arr[4][3] = {{1,2,3},{4,5,6},{7,8,9},{10,11,12}};
	float *q = viaIdentRow(&arr[1]);
	q[0] = 44.0f;
	q[2] = 66.0f;
	printf("identrow %f %f %f\n", (double)arr[1][0], (double)arr[1][1], (double)arr[1][2]);
	float *s = viaShiftRow(&arr[2]);
	s[0] = 77.0f;
	printf("shiftrow %f %f\n", (double)arr[2][0], (double)arr[2][1]);
	float *m = viaMutRow(&arr[3]);
	printf("mutrow %f %f\n", (double)arr[3][1], (double)m[0]);
	struct Item items[3] = {{3,30},{1,10},{2,20}};
	struct Item *iq = viaIdentStruct((struct Item (*)[3])items);
	iq[1].val = 55;
	iq[0].key = 33;
	printf("struct %d %d %d\n", items[0].key, items[1].val, items[2].val);
	float *lq = viaIdentLocal();
	lq[2] = 99.0f;
	float *lq2 = viaIdentLocal();
	printf("local %f %f\n", (double)lq2[0], (double)lq2[2]);
	return 0;
}
`

func TestConvertReturnPtrDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retptr.c", returnPtrFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-ptr mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Mixed-convention callees (decayed param used BOTH by deref/decay
// and by chained reads) normalized to the OUTER shell: deref uses
// rewrite through row 0 (`*p` decay bindings base at param[0],
// `(*p)[i]` temp-binds and deref stores bind param[0]),
// whole/&arr[0] calls pass the whole shell, and `&arr[i]` calls
// pass a materialized suffix shell sharing rows (elements
// lane-nulled after the call so teardown does not double-free
// rows). Suffix bases may be intptr_t ND params (temp-bound
// typed outer array for `.length`): forwarding `&pts[off]` /
// decay-bound rows to mixed callees works through params.
const mixedConvFixture = `#include <stdio.h>
struct Item { int key; int val; };
static float mixedSum(float (*p)[3]) {
	float *r = *p;
	float s = r[0] + r[2];
	s += (*p)[1];
	s += p[1][0] + p[2][2];
	float *row2 = p[2];
	s += row2[1];
	return s;
}
static float mixedScale(float (*p)[3], float f) {
	float *r = *p;
	r[1] *= f;
	p[1][1] *= f;
	return p[0][1] + p[1][1];
}
static int mixedItems(struct Item p[][2]) {
	struct Item *r = *p;
	r[0].key += 1;
	p[1][0].val += 5;
	return r[0].key + p[1][0].val + p[0][1].key;
}
static float mixedDerefStore(float (*p)[3]) {
	(*p)[0] = 100.0f;
	p[2][0] = 200.0f;
	return (*p)[0] + p[2][0];
}
static float forwardMixed(float (*pts)[3], int off) {
	return mixedSum(&pts[off]);
}
static float forwardMixed2(float (*pts)[3]) {
	return mixedSum(&pts[1]);
}
static float forwardDecay(float (*pts)[3]) {
	float *r = pts[1];
	return mixedSum((float (*)[3])r);
}
static float forwardScale(float (*pts)[3], float f) {
	return mixedScale(&pts[1], f);
}
int main(void) {
	float arr[3][3] = {{1,2,3},{4,5,6},{7,8,9}};
	printf("sum %f %f\n", (double)mixedSum(arr), (double)mixedSum(&arr[0]));
	float v = mixedScale(arr, 10.0f);
	printf("scale %f %f %f\n", (double)v, (double)arr[0][1], (double)arr[1][1]);
	float v2 = mixedScale(&arr[1], 2.0f);
	printf("scale2 %f %f %f\n", (double)v2, (double)arr[1][1], (double)arr[2][1]);
	struct Item items[2][2] = {{{10,100},{20,200}},{{30,300},{40,400}}};
	int iv = mixedItems(items);
	printf("items %d %d %d\n", iv, items[0][0].key, items[1][0].val);
	float arr2[3][3] = {{1,2,3},{4,5,6},{7,8,9}};
	float dv = mixedDerefStore(arr2);
	printf("deref %f %f %f\n", (double)dv, (double)arr2[0][0], (double)arr2[2][0]);
	float arr3[4][3] = {{1,2,3},{4,5,6},{7,8,9},{10,11,12}};
	printf("fwd %f %f %f\n", (double)forwardMixed(arr3, 1), (double)forwardMixed2(arr3), (double)forwardDecay(arr3));
	float fv = forwardScale(arr3, 10.0f);
	printf("fwdscale %f %f %f\n", (double)fv, (double)arr3[1][1], (double)arr3[2][1]);
	return 0;
}
`

func TestConvertMixedConvDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "mixconv.c", mixedConvFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("mixed-conv mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// ND struct-array declarations (local init lists, file-scope
// globals, zero-init): decl type `array[array[Item]]` must match
// nested-literal inference `array[array[struct:Item]]`
// (stripStructTypePrefixes in collectionTypeMatches +
// collection recursion in checkTypeCompatibility), and chained
// member reads on globals must cast (global element-type
// registrations survive the per-function map reset).
const ndStructFixture = `#include <stdio.h>
struct Item { int key; int val; };
static struct Item gitems[2][2] = {{{10,100},{20,200}},{{30,300},{40,400}}};
int main(void) {
	struct Item items[2][2] = {{{10,100},{20,200}},{{30,300},{40,400}}};
	struct Item flat[2] = {{10,100},{20,200}};
	struct Item spare[2][2] = {0};
	printf("%d %d %d %d %d\n", items[0][1].key, items[1][0].val, flat[1].val, gitems[1][1].key, spare[0][0].key);
	return 0;
}
`

func TestConvertNDStructArrayDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "ndstruct.c", ndStructFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("nd-struct mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// `&arr[i]` bindings: pure indices track as slot-decay
// (member-field bases substitute arr[off+j]). Impure indices
// (`i++`, calls) also track now with single evaluation: the
// index is evaluated once into the offset temp at bind time
// (declaration sites reuse the init emission's temp;
// assignment sites spell the store from the evaluated temp
// and sequence the offset init after the store) instead of
// re-emitting the RHS index — the double-evaluation that
// broke stb_image GIF LZW `&g.codes[avail++]`. Counters in
// the fixture assert single evaluation. ND rows: element-
// pointer binds base at the row node evaluated at the temp;
// pointer-to-row binds base at the parent with the index as
// offset. Packed locals stay lane-addressed.
const addrIndexDecayFixture = `#include <stdio.h>
static int calls;
static int nextIdx(void) { calls++; return 1; }
struct Bag { int vals[4]; };
int main(void) {
	int arr[4] = {10,20,30,40};
	int *p = &arr[1];
	p[0] = 99;
	p[1] = 88;
	int i = 1;
	int *q = &arr[i++];
	*q = 77;
	int v = arr[i];
	printf("%d %d %d %d\n", arr[1], arr[2], i, v);
	struct Bag bag = {{5,6,7,8}};
	int *g = &bag.vals[2];
	g[0] = 70;
	g[1] = 80;
	printf("%d %d\n", bag.vals[2], bag.vals[3]);
	int *r = &arr[nextIdx()];
	r[0] = 55;
	printf("%d %d %d\n", arr[1], calls, arr[2]);
	int *s = &arr[0];
	s[3] = 44;
	printf("%d\n", arr[3]);
	int j = 1;
	int *g2 = &bag.vals[j++];
	g2[0] = 111;
	printf("%d %d %d\n", bag.vals[1], j, bag.vals[2]);
	int *p2;
	p2 = &bag.vals[j++];
	p2[0] = 222;
	printf("%d %d\n", bag.vals[2], j);
	int *g3 = &bag.vals[nextIdx()];
	g3[1] = 33;
	printf("%d %d\n", bag.vals[2], calls);
	float grid[3][3] = {{10,20,30},{40,50,60},{70,80,90}};
	int gi = 1;
	float (*rp)[3] = &grid[gi++];
	rp[0][0] = 111;
	rp[1][2] = 222;
	printf("%f %f %d %f\n", (double)grid[1][0], (double)grid[2][2], gi, (double)rp[0][1]);
	float *gr;
	gr = &grid[gi++][0];
	gr[1] = 99;
	printf("%f %d %f\n", (double)grid[2][1], gi, (double)gr[0]);
	float *gr3 = &grid[nextIdx()][0];
	gr3[2] = 77;
	printf("%f %d %f\n", (double)grid[1][2], calls, (double)gr3[2]);
	float *gr4;
	gr4 = grid[gi - 1];
	gr4[0] = 55;
	printf("%f %d\n", (double)grid[2][0], gi);
	return 0;
}
`

func TestConvertAddrIndexDecayDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "addrdecay.c", addrIndexDecayFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("addr-index-decay mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Mixed-delta pointer-returning callees (`if (f) return a; return a+1;`):
// returnOffsetInfoFor reports same-param varying deltas (mixed);
// return-position packing recovers the runtime delta from the
// packed pointer difference (before copy-back frees the temp) and
// returns the slot-base spelling; caller-side tracking
// (mixedCallInitOff) recomputes the delta from the returned slot
// address ((result - &base[off]) / 8) so writes through the
// returned pointer land in the caller's array. Struct elements
// are excluded from dyn tracking (separately boxed addresses are
// not stride-uniform); their slot spelling is the shared box
// pointer, which untracked access handles correctly.
const returnMixedFixture = `#include <stdio.h>
struct Item { int key; int val; };
static float *pickF(float *a, int flag) {
	if (flag) return a;
	return a + 1;
}
static float *pickMut(float *a, int flag) {
	a[1] = 42.0f;
	if (flag) return a;
	return a + 2;
}
static struct Item *pickS(struct Item *d, int flag) {
	if (flag) return d;
	return d + 1;
}
static float *viaPick(float (*row)[3], int flag) {
	float *r = *row;
	return pickF(r, flag);
}
static float *viaPickMut(float (*row)[3], int flag) {
	float *r = *row;
	return pickMut(r, flag);
}
static struct Item *viaPickStruct(struct Item (*p)[3]) {
	struct Item *r = *p;
	return pickS(r, 0);
}
int main(void) {
	float arr[3][3] = {{1,2,3},{4,5,6},{7,8,9}};
	float *q = viaPick(&arr[1], 1);
	printf("pick1 %f %f\n", (double)q[2], (double)arr[1][2]);
	float *q2 = viaPick(&arr[1], 0);
	q2[0] = 99.0f;
	printf("pick0 %f %f %f\n", (double)q2[0], (double)arr[1][1], (double)arr[1][2]);
	float *m = viaPickMut(&arr[2], 0);
	printf("mut %f %f %f\n", (double)arr[2][1], (double)m[0], (double)arr[2][2]);
	struct Item items[3] = {{10,100},{20,200},{30,300}};
	struct Item *iq = viaPickStruct((struct Item (*)[3])items);
	iq[0].val = 55;
	printf("struct %d %d %d\n", items[1].val, items[0].val, items[2].val);
	float *q3 = viaPick(&arr[0], 0);
	q3[1] = 66.0f;
	printf("pick0b %f %f\n", (double)arr[0][2], (double)arr[0][0]);
	float *q4;
	q4 = viaPick(&arr[2], 1);
	q4[2] = 44.0f;
	printf("assign %f %f\n", (double)arr[2][2], (double)q4[2]);
	return 0;
}
`

func TestConvertReturnMixedDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retmix.c", returnMixedFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-mixed mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Condition-position packing for param+const/mixed callees: the
// designated aliasing call in an if/while/do-while/switch/ternary
// condition packs its argument (condPackCall), the result temp is
// substituted by the slot-base spelling (runtime delta for mixed
// callees, computed before copy-back), and copy-backs sequence
// before branch/loop bodies read the mutated array. Covers
// truthiness, assignment-in-condition, comparison, loop-guard,
// and ternary-condition shapes on slot-decay pointers.
const condSlotFixture = `#include <stdio.h>
struct Item { int key; int val; };
static float *pickF(float *a, int flag) {
	if (flag) return a;
	return a + 1;
}
static float *moveF(float *a) { return a + 1; }
static float *pickMut(float *a, int flag) {
	a[1] = 42.0f;
	if (flag) return a;
	return a + 1;
}
static struct Item *pickS(struct Item *d, int flag) {
	if (flag) return d;
	return d + 1;
}
int main(void) {
	float arr[3][3] = {{10,20,30},{40,50,60},{70,80,90}};
	float *r = arr[0];
	float *q;
	if (pickF(r, 1)) {
		printf("truthy %f\n", (double)r[0]);
	} else {
		printf("falsey\n");
	}
	if ((q = pickF(r, 0))) {
		q[0] = 99.0f;
		printf("assign %f %f\n", (double)arr[0][1], (double)q[0]);
	}
	if (moveF(r) == &arr[0][1]) {
		printf("cmp %f\n", (double)arr[0][1]);
	}
	if (pickF(r, 0) == &arr[0][2]) {
		printf("cmp2\n");
	} else {
		printf("cmp2no %f\n", (double)arr[0][2]);
	}
	int n = 0;
	while (moveF(r) == &arr[0][1] && n < 1) {
		n++;
		r = moveF(r);
	}
	printf("loop %d %f\n", n, (double)r[0]);
	float *m;
	if ((m = pickMut(r, 0))) {
		printf("mut %f %f\n", (double)arr[0][2], (double)m[0]);
	}
	struct Item items[3] = {{10,100},{20,200},{30,300}};
	struct Item *d = items;
	if (pickS(d, 0) == &items[1]) {
		printf("scmp %d\n", items[1].val);
	}
	struct Item *mv;
	if ((mv = pickS(d, 1))) {
		mv[0].val = 55;
	}
	printf("sassign %d %d\n", items[0].val, mv[0].val);
	int t = pickF(r, 1) ? 7 : 8;
	printf("tern %d %f\n", t, (double)r[0]);
	return 0;
}
`

func TestConvertCondSlotDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "condslot.c", condSlotFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("cond-slot mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Independent pointer returns (globals, pointer fields, NULL):
// callees whose every return is independent of parameter storage
// (returnIndependentOfParams) may pack arguments in return and
// condition position — the result never points into the packed
// temp, so copy-back + free cannot dangle it. Callee mutations
// land via copy-back; caller tracking composes through relays to
// the static base (returnStaticDecayBase). Also pins array-decay
// return spelling (`return gbuf;` -> `&gbuf[0]`).
const returnIndepFixture = `#include <stdio.h>
#include <stdlib.h>
struct Node { float *buf; int val; };
static float gbuf[3] = {7,8,9};
static float *getGlobal(float *a, float f) {
	a[0] *= f;
	a[1] *= f;
	return gbuf;
}
static float *getField(struct Node *d) {
	d[0].val += 10;
	return d->buf;
}
static float *getNull(float *a) {
	a[0] = 1.0f;
	return NULL;
}
static float *viaGlobal(float (*row)[3], float f) {
	float *r = *row;
	return getGlobal(r, f);
}
static float *viaField(struct Node (*p)[2]) {
	struct Node *r = *p;
	return getField(r);
}
static float *viaNull(float (*row)[3]) {
	float *r = *row;
	return getNull(r);
}
int main(void) {
	float arr[2][3] = {{1,2,3},{4,5,6}};
	float *g = viaGlobal(&arr[1], 10.0f);
	printf("glob %f %f %f %f\n", (double)arr[1][0], (double)arr[1][1], (double)g[0], (double)g[2]);
	if (viaGlobal(&arr[0], 2.0f)) {
		printf("cond %f %f\n", (double)arr[0][0], (double)arr[0][1]);
	}
	float b0[3] = {1,2,3};
	struct Node nodes[2] = {{b0, 100}, {b0, 200}};
	float *q = viaField((struct Node (*)[2])nodes);
	q[1] = 99.0f;
	printf("field %d %f %f\n", nodes[0].val, b0[1], q[0]);
	if (viaNull(&arr[0])) {
		printf("nullthen\n");
	} else {
		printf("null %f\n", (double)arr[0][0]);
	}
	return 0;
}
`

func TestConvertReturnIndepDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retindep.c", returnIndepFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-indep mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Library arg0-returning callees (memcpy/memset family) in return
// and condition position: the designated call packs its arguments
// (all-or-nothing), copy-back lands mutations in the caller's
// slot array, and the slot-base spelling is returned instead of
// the freed packed result. Caller tracking composes through
// relays (libArg0ReturnInfo in the offset resolvers) so writes
// through the returned pointer land in the original array.
// Packed-local arguments keep plain pointer semantics (control).
const returnLibFixture = `#include <stdio.h>
#include <string.h>
struct Item { int key; int val; };
static float *viaMemcpy(float (*row)[3], float *src) {
	float *r = *row;
	return memcpy(r, src, sizeof(float) * 3);
}
static float *viaMemset(float (*row)[3]) {
	float *r = *row;
	return memset(r, 0, sizeof(float) * 3);
}
static struct Item *viaMemcpyS(struct Item (*p)[3], struct Item *src) {
	struct Item *r = *p;
	return memcpy(r, src, sizeof(struct Item) * 3);
}
static float *viaMemcpyLocal(void) {
	float local[3] = {1,2,3};
	float src[3] = {9,8,7};
	return memcpy(local, src, sizeof(local));
}
int main(void) {
	float arr[2][3] = {{1,2,3},{4,5,6}};
	float src[3] = {9,8,7};
	float *q = viaMemcpy(&arr[0], src);
	printf("memcpy %f %f %f\n", (double)arr[0][0], q[0], q[2]);
	q[1] = 42.0f;
	printf("memcpyw %f %f\n", (double)arr[0][1], (double)q[1]);
	float *z = viaMemset(&arr[1]);
	printf("memset %f %f %f\n", (double)arr[1][0], (double)arr[1][1], (double)z[2]);
	if (viaMemcpy(&arr[1], src)) {
		printf("cond %f\n", (double)arr[1][0]);
	}
	struct Item items[3] = {{10,100},{20,200},{30,300}};
	struct Item srcItems[3] = {{11,111},{22,222},{33,333}};
	struct Item *iq = viaMemcpyS((struct Item (*)[3])items, srcItems);
	printf("struct %d %d\n", items[1].val, iq[1].key);
	iq[2].val = 55;
	printf("structw %d %d\n", items[2].val, iq[2].val);
	float *lq = viaMemcpyLocal();
	printf("local %f %f\n", (double)lq[0], (double)lq[2]);
	return 0;
}
`

func TestConvertReturnLibDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retlib.c", returnLibFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-lib mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Two-argument conditional returns (`if (f) return a; return b+1;`):
// returnTwoArgInfoFor resolves provenance sets to exactly two
// params with exact deltas; designated return/condition calls
// pack BOTH arguments, copy back each, and select the slot-base
// spelling by packed-result identity ((ret - pkA) is deltaA*B).
// Caller-side tracking stays untracked for two-arg binds (no
// single base), so scalar lane reads through the result are not
// asserted; callee mutations land via copy-back on both args.
const returnTwoArgFixture = `#include <stdio.h>
struct Item { int key; int val; };
static float *pick2(float *a, float *b, int flag) {
	if (flag) return a;
	return b + 1;
}
static float *pickMut(float *a, float *b, int flag) {
	a[0] = 11.0f;
	b[1] = 22.0f;
	if (flag) return a;
	return b;
}
static struct Item *pickS(struct Item *d, struct Item *e, int flag) {
	if (flag) return d;
	return e;
}
static float *viaPickF(float (*ra)[3], float (*rb)[3], int flag) {
	float *a = *ra;
	float *b = *rb;
	return pick2(a, b, flag);
}
static float *viaPickMut(float (*ra)[3], float (*rb)[3], int flag) {
	float *a = *ra;
	float *b = *rb;
	return pickMut(a, b, flag);
}
static struct Item *viaPickS(struct Item (*p)[2], struct Item (*q)[2], int flag) {
	struct Item *a = *p;
	struct Item *b = *q;
	return pickS(a, b, flag);
}
int main(void) {
	float arra[2][3] = {{1,2,3},{4,5,6}};
	float arrb[2][3] = {{7,8,9},{10,11,12}};
	float *q = viaPickF(&arra[1], &arrb[0], 1);
	printf("pick1 %f %f\n", (double)arra[1][0], (double)arra[1][2]);
	float *q2 = viaPickF(&arra[1], &arrb[0], 0);
	printf("pick0 %f %f\n", (double)arrb[0][1], (double)arra[1][0]);
	float arra2[2][3] = {{1,2,3},{4,5,6}};
	float arrb2[2][3] = {{7,8,9},{10,11,12}};
	float *m = viaPickMut(&arra2[0], &arrb2[1], 0);
	printf("mut %f %f %f\n", (double)arra2[0][0], (double)arrb2[1][1], (double)arrb2[1][0]);
	float arra3[2][3] = {{1,2,3},{4,5,6}};
	float arrb3[2][3] = {{7,8,9},{10,11,12}};
	if (viaPickMut(&arra3[0], &arrb3[1], 0)) {
		printf("condmut %f %f\n", (double)arra3[0][0], (double)arrb3[1][1]);
	}
	struct Item ia[2] = {{10,100},{20,200}};
	struct Item ib[2] = {{30,300},{40,400}};
	struct Item *iq = viaPickS((struct Item (*)[2])ia, (struct Item (*)[2])ib, 0);
	iq[0].val = 55;
	printf("struct %d %d %d\n", ib[0].val, ia[0].val, iq[0].key);
	if (viaPickS((struct Item (*)[2])ia, (struct Item (*)[2])ib, 1)) {
		printf("scond %d\n", ia[1].key);
	}
	return 0;
}
`

func TestConvertReturnTwoArgDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "ret2arg.c", returnTwoArgFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-two-arg mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Multiple designated aliasing calls in one condition: every
// param+const/mixed/lib call in the condition is designated
// (prepareCondSlots), each packs its argument, copy-backs
// sequence after its own result bind, and its result temp is
// token-substituted by its slot spelling before branch reads.
// Covers && combinations of truthiness, assignment-free
// comparisons, while guards, struct comparisons, and ternary
// conditions with two aliasing calls.
const condMultiFixture = `#include <stdio.h>
struct Item { int key; int val; };
static float *pickF(float *a, int flag) {
	if (flag) return a;
	return a + 1;
}
static float *moveF(float *a) { return a + 1; }
static float *pickMut(float *a, int flag) {
	a[1] = 42.0f;
	if (flag) return a;
	return a + 1;
}
static struct Item *pickS(struct Item *d, int flag) {
	if (flag) return d;
	return d + 1;
}
int main(void) {
	float arrA[2][3] = {{10,20,30},{40,50,60}};
	float *r = arrA[0];
	float *s = arrA[1];
	if (pickF(r, 1) && pickF(s, 0)) {
		r[0] = 11.0f;
		s[1] = 22.0f;
		printf("both %f %f %f %f\n", (double)arrA[0][0], (double)arrA[1][1], (double)arrA[0][1], (double)arrA[1][0]);
	}
	float arrB[2][3] = {{1,2,3},{4,5,6}};
	float *rb = arrB[0];
	float *sb = arrB[1];
	if (pickMut(rb, 1) && moveF(sb)) {
		printf("mut %f %f\n", (double)arrB[0][1], (double)arrB[1][1]);
	}
	float arrC[2][3] = {{10,20,30},{40,50,60}};
	float *rc = arrC[0];
	float *sc = arrC[1];
	int n = 0;
	while (moveF(rc) == &arrC[0][1] && pickF(sc, 0) == &arrC[1][1] && n < 1) {
		n++;
		rc = moveF(rc);
	}
	printf("loop %d %f %f\n", n, (double)rc[0], (double)arrC[1][0]);
	struct Item items[3] = {{10,100},{20,200},{30,300}};
	struct Item *d = items;
	if (pickS(d, 0) == &items[1] && pickS(d, 1) == &items[0]) {
		printf("scmp %d %d\n", items[1].val, items[0].key);
	}
	int t = pickF(r, 1) && moveF(s) ? 7 : 8;
	printf("tern %d %f\n", t, (double)arrA[0][0]);
	return 0;
}
`

func TestConvertCondMultiDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "condmulti.c", condMultiFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("cond-multi mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Two-argument conditional returns with per-parameter mixed
// deltas (`if (f) return a+1; return b;`): returnTwoArgInfoFor
// tracks provenance sets to two params with per-param mixed
// flags; designated return/condition calls pack both arguments,
// copy back each, recover each runtime delta from the packed
// pointer difference before the free, and select the slot
// spelling by packed-result range identity. Caller mutations
// through both arguments land via copy-back.
const returnTwoMixFixture = `#include <stdio.h>
struct Item { int key; int val; };
static float *pick2M(float *a, float *b, int flag) {
	if (flag) return a + 1;
	return b;
}
static float *pickMut2(float *a, float *b, int flag) {
	a[0] = 11.0f;
	b[1] = 22.0f;
	if (flag) return a + 2;
	return b + 1;
}
static struct Item *pickS2(struct Item *d, struct Item *e, int flag) {
	if (flag) return d + 1;
	return e;
}
static float *via2M(float (*ra)[3], float (*rb)[3], int flag) {
	float *a = *ra;
	float *b = *rb;
	return pick2M(a, b, flag);
}
static float *via2Mut(float (*ra)[3], float (*rb)[3], int flag) {
	float *a = *ra;
	float *b = *rb;
	return pickMut2(a, b, flag);
}
static struct Item *via2S(struct Item (*p)[2], struct Item (*q)[2], int flag) {
	struct Item *a = *p;
	struct Item *b = *q;
	return pickS2(a, b, flag);
}
int main(void) {
	float arra[2][3] = {{1,2,3},{4,5,6}};
	float arrb[2][3] = {{7,8,9},{10,11,12}};
	float *q = via2M(&arra[1], &arrb[0], 1);
	printf("pickM1 %f %f\n", (double)arra[1][1], (double)arrb[0][0]);
	float arra2[2][3] = {{1,2,3},{4,5,6}};
	float arrb2[2][3] = {{7,8,9},{10,11,12}};
	float *m = via2Mut(&arra2[0], &arrb2[1], 0);
	printf("mut %f %f %f\n", (double)arra2[0][0], (double)arrb2[1][1], (double)arrb2[1][1]);
	float arra3[2][3] = {{1,2,3},{4,5,6}};
	float arrb3[2][3] = {{7,8,9},{10,11,12}};
	if (via2Mut(&arra3[0], &arrb3[1], 1)) {
		printf("condmut %f %f\n", (double)arra3[0][0], (double)arrb3[1][1]);
	}
	struct Item ia[2] = {{10,100},{20,200}};
	struct Item ib[2] = {{30,300},{40,400}};
	struct Item *iq = via2S((struct Item (*)[2])ia, (struct Item (*)[2])ib, 1);
	iq[0].val = 55;
	printf("struct %d %d %d\n", ia[1].val, ib[0].val, iq[0].key);
	return 0;
}
`

func TestConvertReturnTwoMixDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "ret2mix.c", returnTwoMixFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-two-mix mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Member-alias returners (`return d->buf;`, `return d->buf + 1;`):
// returnMemberAliasInfoFor resolves every return to the same
// inline-array field path of one parameter; designated
// return/condition calls pack the argument, copy back, then
// return the slot spelling &base[off].path[delta]. Caller
// tracking composes the member path onto the decay base, so
// writes through the result land in the caller's struct field
// via deep-store copy-out. Packed struct temps are shallow
// copies: their free keeps the plain C free (i64 cast) so the
// pool Release fn never deep-frees shared array fields.
const returnMemberFixture = `#include <stdio.h>
struct Node { float buf[3]; int val; };
static float *getBuf(struct Node *d) {
	d[0].val += 10;
	return d->buf;
}
static float *getBuf2(struct Node *d, int flag) {
	d[0].val += 1;
	if (flag) return d->buf + 1;
	return d->buf + 1;
}
static float *viaBuf(struct Node (*p)[2]) {
	struct Node *r = *p;
	return getBuf(r);
}
static float *viaBuf2(struct Node (*p)[2], int flag) {
	struct Node *r = *p;
	return getBuf2(r, flag);
}
int main(void) {
	struct Node nodes[2] = {{{1,2,3},100}, {{4,5,6},200}};
	float *q = viaBuf((struct Node (*)[2])nodes);
	q[1] = 99.0f;
	printf("buf %d %f %f\n", nodes[0].val, nodes[0].buf[1], q[0]);
	float *q2 = viaBuf2((struct Node (*)[2])nodes, 1);
	q2[0] = 77.0f;
	printf("buf2 %d %f %f\n", nodes[0].val, nodes[0].buf[2], q2[1]);
	if (viaBuf((struct Node (*)[2])nodes)) {
		printf("cond %d %f\n", nodes[0].val, nodes[0].buf[1]);
	}
	return 0;
}
`

func TestConvertReturnMemberDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retmember.c", returnMemberFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-member mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// strtok is a runtime-delta lib returner (arg0) like strchr:
// with a non-NULL slot-array argument, designated
// return/condition calls pack the buffer, copy back, recover
// the token offset from the packed pointer difference, and
// return the slot spelling (NULL preserved when no token
// exists); caller tracking composes through relays
// (returnOffsetInfoFor mixed lib provenance) so writes
// through the token pointer land in the caller's buffer.
// NULL-continuation calls (strtok(NULL, d)) never designate:
// slotBaseAndOffset declines the NULL literal at every
// consumer. Designated calls pack even for string params
// (emitCallTop gate); mixed result temps rebind through u8*
// (i64 on a string var traps).
const returnStrtokFixture = `#include <stdio.h>
#include <string.h>
static unsigned char *tokRowU(unsigned char (*row)[16], const char *d) {
	unsigned char *r = *row;
	return (unsigned char *)strtok((char *)r, d);
}
static unsigned char *findU(unsigned char (*row)[16]) {
	unsigned char *r = *row;
	return (unsigned char *)strchr((char *)r, 'y');
}
static int hasTok(unsigned char (*row)[16]) {
	unsigned char *r = *row;
	if (strtok((char *)r, ",")) return 1;
	return 0;
}
int main(void) {
	unsigned char rows[2][16] = {{',','a',',','b',0},{',',',',0}};
	unsigned char *t = tokRowU(&rows[0], ",");
	if (t) t[0] = 'A';
	printf("%d %d %d %d\n", rows[0][0], rows[0][1], rows[0][2], rows[0][3]);
	unsigned char *z = tokRowU(&rows[1], ",");
	printf("null %d\n", z == 0);
	if (tokRowU(&rows[1], ",")) printf("bad\n");
	else printf("condnull ok\n");
	unsigned char buf2[1][16] = {{'x',',','y',',','z',0}};
	unsigned char *p = findU(&buf2[0]);
	if (p) p[0] = 'Y';
	printf("%d %d %d %d\n", buf2[0][0], buf2[0][1], buf2[0][2], buf2[0][3]);
	printf("hastok %d %d\n", hasTok(&rows[0]), hasTok(&rows[1]));
	return 0;
}
`

func TestConvertReturnStrtokDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retstrtok.c", returnStrtokFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-strtok mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// strtok NULL-continuation sequences within a function:
// the first call packs the slot buffer and keeps the temp
// alive (strtokSeqState: pk/pkBase/slotTemp kept, free
// stripped); continuation calls copy the slot buffer back
// into the temp before the call and copy out after, pass a
// genuine NULL, and the token var tracks via packed-delta
// (stmt binds) or slot-delta (cond-designated binds)
// arithmetic, so canonical first-token/continuation loops
// (including assignment-in-condition and nonzero first-arg
// offsets) mutate the caller's buffer exactly like C.
// The kept-alive temp leaks by design (libc's cursor must
// stay valid for the sequence's lifetime).
const returnStrtokContFixture = `#include <stdio.h>
#include <string.h>
static int tokLoopU(unsigned char (*row)[32]) {
	unsigned char *r = *row;
	unsigned char *t = (unsigned char *)strtok((char *)r, ",");
	int n = 0;
	while (t) {
		n++;
		t[0] = (unsigned char)('a' + n);
		t = (unsigned char *)strtok(NULL, ",");
	}
	return n;
}
static int tokSkipU(unsigned char (*row)[32]) {
	unsigned char *r = *row + 1;
	unsigned char *t = (unsigned char *)strtok((char *)r, ",");
	int n = 0;
	while ((t = (unsigned char *)strtok(NULL, ","))) {
		n++;
		t[0] = (unsigned char)('a' + n);
	}
	return n;
}
static unsigned char *tokFirstU(unsigned char (*row)[32]) {
	unsigned char *r = *row;
	return (unsigned char *)strtok((char *)r, ",");
}
int main(void) {
	unsigned char rows[1][32] = {{',','a',',','b',',','c',0}};
	int n = tokLoopU(&rows[0]);
	printf("n %d %d %d %d %d %d %d %d\n", n, rows[0][0], rows[0][1], rows[0][2], rows[0][3], rows[0][4], rows[0][5], rows[0][6]);
	unsigned char rows2[1][32] = {{'z',',','a',',','b',0}};
	int m = tokSkipU(&rows2[0]);
	printf("m %d %d %d %d %d %d\n", m, rows2[0][0], rows2[0][1], rows2[0][2], rows2[0][3], rows2[0][4]);
	unsigned char rows3[1][32] = {{'x',',','y',0}};
	unsigned char *f = tokFirstU(&rows3[0]);
	if (f) f[0] = 'X';
	printf("%d %d %d %d\n", rows3[0][0], rows3[0][1], rows3[0][2], rows3[0][3]);
	return 0;
}
`

func TestConvertReturnStrtokContDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retstrtokcont.c", returnStrtokContFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-strtok-cont mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Caller-side tracking for two-argument conditional
// returner binds: twoArgCallInitOff selects the result's
// array at runtime (exact slot equality, or slot-range
// membership for mixed A) into a synthetic intptr_t base
// temp (declared post-store via trackSlotDecay postLines),
// and the offset var via per-branch slot-difference
// arithmetic — accesses substitute through the selected
// base like any slot-decay bind, so writes through the
// result land in whichever argument the callee chose.
// Cursor advance (x++) keeps the selection. Struct
// elements decline (boxed, not stride-uniform).
const twoArgTrackFixture = `#include <stdio.h>
static float *pick2(float *a, float *b, int flag) {
	if (flag) return a;
	return b + 1;
}
static float *pick2X(float *a, float *b, int flag, int flag2) {
	if (flag) return a + 1;
	if (flag2) return a + 2;
	return b;
}
static float *via2(float (*ra)[3], float (*rb)[3], int flag) {
	float *a = *ra;
	float *b = *rb;
	return pick2(a, b, flag);
}
static float *via2X(float (*ra)[3], float (*rb)[3], int flag, int flag2) {
	float *a = *ra;
	float *b = *rb;
	return pick2X(a, b, flag, flag2);
}
int main(void) {
	float arra[2][3] = {{1,2,3},{4,5,6}};
	float arrb[2][3] = {{7,8,9},{10,11,12}};
	float *q = via2(&arra[0], &arrb[1], 1);
	q[0] = 99.0f;
	printf("exactA %f %f\n", (double)arra[0][0], (double)arrb[1][0]);
	float *q2 = via2(&arra[0], &arrb[1], 0);
	q2[0] = 88.0f;
	printf("exactB %f %f\n", (double)arrb[1][1], (double)arra[0][0]);
	float arra2[2][3] = {{1,2,3},{4,5,6}};
	float arrb2[2][3] = {{7,8,9},{10,11,12}};
	float *x = via2X(&arra2[0], &arrb2[1], 0, 1);
	x[0] = 44.0f;
	printf("mixA2 %f %f\n", (double)arra2[0][2], (double)arrb2[1][0]);
	float *x2 = via2X(&arra2[0], &arrb2[1], 1, 0);
	x2[1] = 33.0f;
	printf("mixA1 %f %f\n", (double)arra2[0][2], (double)arrb2[1][0]);
	float *x3 = via2X(&arra2[1], &arrb2[0], 0, 0);
	x3++;
	x3[0] = 22.0f;
	printf("mixB %f %f\n", (double)arrb2[0][1], (double)arra2[1][0]);
	float *q3;
	q3 = via2(&arra[1], &arrb[0], 1);
	q3[2] = 55.0f;
	printf("assign %f\n", (double)arra[1][2]);
	return 0;
}
`

func TestConvertTwoArgTrackDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "twoargtrack.c", twoArgTrackFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("two-arg-track mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Variable-offset and ternary defined returners:
// returnOffsetInfoFor provenance now accepts param +/- any
// integer-typed operand (runtime delta -> mixed) and
// conditional returns (branch deltas merged; NULL branch
// allowed via the mixed NULL guards), mirrored in the
// two-arg provenance resolver. Direct binds of plain-T*
// mixed callees measure their delta against the packed
// copy recorded per call (packedArgByCall) instead of the
// slot spelling. Direct tracked-leaf returns (`return r;`,
// `return r + i;`, `return f ? r : r + 1;` with r
// decay-bound) pack the leaf and rewrite its value reads
// to the packed pointer (substituteLeafValue), returning
// the slot spelling like a designated call.
const returnVaroffFixture = `#include <stdio.h>
static float *atOff(float *a, int i) {
	float *r = a + i;
	return r;
}
static float *pickT(float *a, int f) {
	return f ? a : a + 1;
}
static float *viaOff(float (*row)[3], int i) {
	float *r = *row;
	return atOff(r, i);
}
static float *viaT(float (*row)[3], int f) {
	float *r = *row;
	return pickT(r, f);
}
static float *pickLocal(float (*row)[3], int f) {
	float *r = *row;
	return f ? r : r + 1;
}
static float *offLocal(float (*row)[3], int i) {
	float *r = *row + i;
	return r;
}
int main(void) {
	float arr[2][3] = {{1,2,3},{4,5,6}};
	float *q = viaOff(&arr[1], 2);
	q[0] = 99.0f;
	printf("viaOff %f %f\n", (double)arr[1][2], (double)arr[1][0]);
	float *q2 = viaT(&arr[0], 0);
	q2[0] = 88.0f;
	printf("viaT0 %f %f\n", (double)arr[0][1], (double)arr[0][0]);
	float *q3 = viaT(&arr[0], 1);
	q3[2] = 77.0f;
	printf("viaT1 %f %f\n", (double)arr[0][2], (double)arr[0][0]);
	float *q4 = atOff(arr[0], 1);
	q4[0] = 66.0f;
	printf("direct %f\n", (double)arr[0][1]);
	float *q5 = pickLocal(&arr[0], 0);
	q5[0] = 55.0f;
	printf("pick0 %f %f\n", (double)arr[0][1], (double)arr[0][0]);
	float *q6 = pickLocal(&arr[0], 1);
	q6[2] = 44.0f;
	printf("pick1 %f\n", (double)arr[0][2]);
	float *q7 = offLocal(&arr[1], 2);
	q7[0] = 33.0f;
	printf("off %f\n", (double)arr[1][2]);
	return 0;
}
`

func TestConvertReturnVaroffDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retvaroff.c", returnVaroffFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-varoff mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Cross-function strtok sequences: the first call's packed
// buffer lives in TU globals (__c2a_strtok_buf/base/off,
// emitted when any body calls strtok), so a tokNext()
// passthrough in another function syncs slot<->buffer
// around strtok(NULL,...) and returns the slot spelling;
// caller binds track through the synthetic TU base
// (tokNext binds via isStrtokPassthrough in
// mixedCallInitOff). A new non-NULL first call resets the
// TU sequence (mirroring libc's single cursor), so later
// same-function sequences restart cleanly. The superseded
// buffer leaks on reset (still-reachable current one does
// not report).
const returnStrtokTUFixture = `#include <stdio.h>
#include <string.h>
static unsigned char *tokFirst(unsigned char (*row)[32]) {
	unsigned char *r = *row;
	return (unsigned char *)strtok((char *)r, ",");
}
static unsigned char *tokNext(void) {
	return (unsigned char *)strtok(NULL, ",");
}
static int tokLoopU(unsigned char (*row)[32]) {
	unsigned char *r = *row;
	unsigned char *t = (unsigned char *)strtok((char *)r, ",");
	int n = 0;
	while (t) {
		n++;
		t[0] = (unsigned char)('a' + n);
		t = (unsigned char *)strtok(NULL, ",");
	}
	return n;
}
int main(void) {
	unsigned char rows[1][32] = {{',','a',',','b',',','c',0}};
	unsigned char *t = tokFirst(&rows[0]);
	int n = 0;
	while (t) {
		n++;
		t[0] = (unsigned char)('a' + n);
		t = tokNext();
	}
	printf("xfn %d %d %d %d %d %d %d\n", n, rows[0][0], rows[0][1], rows[0][2], rows[0][3], rows[0][4], rows[0][5]);
	unsigned char rows2[1][32] = {{',','a',',','b',',','c',0}};
	int m = tokLoopU(&rows2[0]);
	printf("same %d %d %d %d %d %d %d\n", m, rows2[0][0], rows2[0][1], rows2[0][2], rows2[0][3], rows2[0][4], rows2[0][5]);
	unsigned char rows3[1][32] = {{'x',',','y',0}};
	unsigned char *f = tokFirst(&rows3[0]);
	if (f) f[0] = 'X';
	printf("first %d %d %d %d\n", rows3[0][0], rows3[0][1], rows3[0][2], rows3[0][3]);
	return 0;
}
`

func TestConvertReturnStrtokCrossFnDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retstrtoktu.c", returnStrtokTUFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-strtok-tu mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Tracked-leaf condition positions: emitCondPacked packs
// the decay-bound leaf and rewrites its value reads
// (ternary branches, comparisons, logicals) to the packed
// pointer via substituteLeafValue, so operands stay in
// one universe; loop guards with tracked-leaf conditions
// take the per-iteration guard form. Binds from ternary
// decays track via decayBaseAndOffset's ConditionalOperator
// case (conditional offset node), and returnOffsetInfoFor's
// walk now records assignments flow-insensitively (merge
// to mixed, drop on param change) so `if ((q = f ? r :
// r + 1)) return q;` relays classify mixed.
const returnCondLeafFixture = `#include <stdio.h>
static int cmpLocal(float (*row)[3], int f) {
	float *r = *row;
	if ((f ? r : r + 1) == r + 1) return 1;
	return 0;
}
static float *bindLocal(float (*row)[3], int f) {
	float *r = *row;
	float *q = 0;
	if ((q = f ? r : r + 1)) return q;
	return r;
}
static int whileLocal(float (*row)[3], int f) {
	float *r = *row;
	int n = 0;
	while ((f ? r : r + 1) && n < 3) {
		n++;
	}
	return n;
}
int main(void) {
	float arr[2][3] = {{1,2,3},{4,5,6}};
	printf("cmp0 %d cmp1 %d\n", cmpLocal(&arr[0], 0), cmpLocal(&arr[0], 1));
	float *q = bindLocal(&arr[1], 0);
	q[0] = 99.0f;
	printf("bind0 %f %f\n", (double)arr[1][1], (double)arr[1][0]);
	float *q2 = bindLocal(&arr[1], 1);
	q2[0] = 88.0f;
	printf("bind1 %f %f\n", (double)arr[1][0], (double)arr[1][1]);
	printf("while %d %d\n", whileLocal(&arr[0], 0), whileLocal(&arr[0], 1));
	return 0;
}
`

func TestConvertReturnCondLeafDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retcondleaf.c", returnCondLeafFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-cond-leaf mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Member-alias returns with variable leaf deltas
// (`return d->buf + i;`, ternary-varying deltas):
// returnMemberAliasInfoFor tracks per-return mixed flags
// (variable int offsets and differing conditional deltas
// merge to mixed); designated return/condition calls pack,
// recover the leaf index from the packed leaf-base
// address (memberLeafBaseText temp bind) at slot stride 8
// (callee results are slot addresses), and return the
// slot spelling with NULL preserved. Caller binds track
// through the member chain base against the leaf-base
// spelling (mixedCallInitOff member branch);
// decayBaseAndOffset declines mixed member callees so
// tracking routes there. Ternary bare array-decay
// branches spell &x[0] (decayBranchText) instead of the
// shell, keeping one universe.
const returnMembVarFixture = `#include <stdio.h>
struct Node { float buf[3]; int val; };
static float *bufAt(struct Node *d, int i) {
	return d->buf + i;
}
static float *bufPick(struct Node *d, int f) {
	return f ? d->buf : d->buf + 1;
}
static float *viaBufAt(struct Node (*p)[2], int i) {
	struct Node *r = *p;
	return bufAt(r, i);
}
static float *viaBufPick(struct Node (*p)[2], int f) {
	struct Node *r = *p;
	return bufPick(r, f);
}
int main(void) {
	struct Node nodes[2] = {{{1,2,3},100}, {{4,5,6},200}};
	float *q = viaBufAt((struct Node (*)[2])nodes, 2);
	q[0] = 99.0f;
	printf("at2 %f %f %d\n", nodes[0].buf[2], nodes[0].buf[0], nodes[0].val);
	float *q2 = viaBufPick((struct Node (*)[2])nodes, 0);
	q2[0] = 88.0f;
	printf("pick0 %f %f\n", nodes[0].buf[1], nodes[0].buf[0]);
	float *q3 = viaBufPick((struct Node (*)[2])nodes, 1);
	q3[2] = 77.0f;
	printf("pick1 %f %f\n", nodes[0].buf[2], nodes[0].buf[1]);
	float *cq;
	if ((cq = viaBufAt((struct Node (*)[2])nodes, 1))) cq[0] = 55.0f;
	printf("cond %f %f\n", nodes[0].buf[1], nodes[0].buf[2]);
	return 0;
}
`

func TestConvertReturnMembVarDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retmembvar.c", returnMembVarFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-membvar mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Direct member-alias calls on plain struct-pointer
// arguments (`bufAt(&nodes[0], i)`, tracked struct-pointer
// vars): the callee's plain emission already returns a
// leaf slot address (packed copies share the leaf array),
// and caller binds track through the member chain against
// the leaf-base spelling (mixedCallInitOff member branch;
// exact deltas via decayBaseAndOffset compose). Covers
// whole-root packed &arr[0] args, unpacked &arr[i] args,
// assignment rebinds, tracked-pointer args, and
// condition-position member-mixed calls.
const returnMembDirectFixture = `#include <stdio.h>
struct Node { float buf[3]; int val; };
static float *bufAt(struct Node *d, int i) {
	return d->buf + i;
}
static float *bufPick(struct Node *d, int f) {
	return f ? d->buf : d->buf + 1;
}
static float *bufFirst(struct Node *d) {
	return d->buf;
}
int main(void) {
	struct Node nodes[2] = {{{1,2,3},100}, {{4,5,6},200}};
	float *q = bufAt(&nodes[0], 2);
	q[0] = 99.0f;
	printf("at2 %f %f %d\n", nodes[0].buf[2], nodes[0].buf[0], nodes[0].val);
	float *q2 = bufPick(&nodes[1], 0);
	q2[0] = 88.0f;
	printf("pick0 %f %f\n", nodes[1].buf[1], nodes[1].buf[0]);
	float *q3 = bufPick(&nodes[1], 1);
	q3[2] = 77.0f;
	printf("pick1 %f %f\n", nodes[1].buf[2], nodes[1].buf[1]);
	float *q4 = bufFirst(&nodes[0]);
	q4[1] = 66.0f;
	printf("first %f\n", nodes[0].buf[1]);
	float *q5;
	q5 = bufAt(&nodes[1], 1);
	q5[0] = 55.0f;
	printf("assign %f %f\n", nodes[1].buf[1], nodes[1].buf[2]);
	if (bufAt(&nodes[0], 1)) {
		nodes[0].buf[1] = 44.0f;
	}
	printf("cond %f\n", nodes[0].buf[1]);
	struct Node *d = &nodes[1];
	float *q6 = bufAt(d, 2);
	q6[0] = 33.0f;
	printf("tracked %f %f\n", nodes[1].buf[2], nodes[1].buf[1]);
	return 0;
}
`

func TestConvertReturnMembDirectDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retmembdirect.c", returnMembDirectFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-memb-direct mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Member-rooted direct member calls (`bufAt(&box.node,
// i)`, `bufAt(&boxes[1].node, i)`): memberArgElem resolves
// the struct element for address-of-member arguments
// (identity element; packed-field chains decline), used by
// the exact member compose in decayBaseAndOffset, by
// memberSlotSpelling's fallback, and by mixedCallInitOff's
// member branch — caller writes land in the nested
// struct's leaf array via deep-store copy-out.
const returnMembRootFixture = `#include <stdio.h>
struct Node { float buf[3]; int val; };
struct Box { struct Node node; int tag; };
static float *bufAt(struct Node *d, int i) {
	return d->buf + i;
}
static float *bufFirst(struct Node *d) {
	return d->buf;
}
int main(void) {
	struct Box box = {{{1,2,3},100}, 7};
	float *q = bufAt(&box.node, 2);
	q[0] = 99.0f;
	printf("at2 %f %f %d %d\n", box.node.buf[2], box.node.buf[0], box.node.val, box.tag);
	float *q2 = bufFirst(&box.node);
	q2[1] = 88.0f;
	printf("first %f %f\n", box.node.buf[1], box.node.buf[0]);
	struct Box boxes[2] = { {{{10,20,30},200}, 8}, {{{40,50,60},300}, 9} };
	float *q3 = bufAt(&boxes[1].node, 1);
	q3[0] = 77.0f;
	printf("arr %f %f %d\n", boxes[1].node.buf[1], boxes[1].node.buf[0], boxes[1].tag);
	return 0;
}
`

func TestConvertReturnMembRootDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retmembroot.c", returnMembRootFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-memb-root mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Relay classification through member-rooted arguments:
// viaBufBox(box, i) { return bufAt(&box->node, i); }
// classifies member-mixed with path [node, buf] (member
// resolver gained an address-of-field case and compose
// prepends the argument's field path), so caller binds
// track through the nested leaf via memberArgElem
// identity elements — including tracked struct-pointer
// variables and assignment-in-condition binds. The
// relay's own return needs no pack (plain emission is
// already a leaf slot address).
const returnMembRelayFixture = `#include <stdio.h>
struct Node { float buf[3]; int val; };
struct Box { struct Node node; int tag; };
static float *bufAt(struct Node *d, int i) {
	return d->buf + i;
}
static float *viaBufBox(struct Box *box, int i) {
	return bufAt(&box->node, i);
}
int main(void) {
	struct Box box = {{{1,2,3},100}, 7};
	float *q = viaBufBox(&box, 2);
	q[0] = 99.0f;
	printf("at2 %f %f %d %d\n", box.node.buf[2], box.node.buf[0], box.node.val, box.tag);
	struct Box boxes[2] = { {{{10,20,30},200}, 8}, {{{40,50,60},300}, 9} };
	struct Box *bp = &boxes[1];
	float *q3 = viaBufBox(bp, 1);
	q3[0] = 77.0f;
	printf("arr %f %f %d\n", boxes[1].node.buf[1], boxes[1].node.buf[0], boxes[1].tag);
	float *cq;
	if ((cq = viaBufBox(&box, 1))) cq[0] = 66.0f;
	printf("cond %f\n", box.node.buf[1]);
	return 0;
}
`

func TestConvertReturnMembRelayDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retmembrelay.c", returnMembRelayFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-memb-relay mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Increment/decrement provenance and NULL-able tracked
// leaves in conditions: all three provenance resolvers
// (returnOffset, two-arg sets, member) now handle ++/--
// in resolve (prefix adjusts, postfix preserves) and in
// their walks (statement-level adjustments), so helpers
// like `r = a; r++; return r;` classify with the true
// delta instead of a stale one (silent wrong-element
// writes). emitCondPacked's direct-leaf substitution is
// NULL-guarded ((t is not 0) ?? pk : 0) so ternary
// conditions over call-bound leaves that can hold NULL
// keep correct truthiness.
const returnIncCondFixture = `#include <stdio.h>
static float *next1(float *a) {
	float *r = a;
	r++;
	return r;
}
static float *prev1(float *a) {
	float *r = a + 2;
	r--;
	return r;
}
static float *viaNext(float (*row)[3]) {
	float *r = *row;
	return next1(r);
}
static float *maybe(float *a, int f) {
	return f ? a : 0;
}
static int useCond(float (*row)[3], int f, int g) {
	float *t = maybe(*row, g);
	if (f ? t : t + 1) return 1;
	return 0;
}
int main(void) {
	float arr[2][3] = {{1,2,3},{4,5,6}};
	float *q = viaNext(&arr[0]);
	q[0] = 99.0f;
	printf("next %f %f\n", (double)arr[0][1], (double)arr[0][0]);
	float *q2 = prev1(arr[1]);
	q2[0] = 88.0f;
	printf("prev %f %f\n", (double)arr[1][1], (double)arr[1][2]);
	printf("uc10 %d uc11 %d uc00 %d uc01 %d\n", useCond(&arr[0], 1, 0), useCond(&arr[0], 1, 1), useCond(&arr[0], 0, 0), useCond(&arr[0], 0, 1));
	return 0;
}
`

func TestConvertReturnIncCondDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retinccond.c", returnIncCondFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-inc-cond mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Global-buffer variable-index returns
// (`return gbuf + i;`): returnStaticDecayBase carries
// runtime offset trees (variable pure int offsets,
// ternary-varying offsets, ++/-- adjustments) instead of
// const deltas only; decayBaseAndOffset substitutes
// callee params in the offset tree with call argument
// expressions, so caller binds track at the true index
// (cursor advance included). Recursive static composition
// stays const-only across the boundary.
const returnGatFixture = `#include <stdio.h>
static float gbuf[8] = {1,2,3,4,5,6,7,8};
static float *gat(int i) {
	return gbuf + i;
}
static float *gat2(int i) {
	float *r = gbuf;
	return r + i;
}
static float *gatT(int i, int f) {
	return f ? gbuf : gbuf + i;
}
static float *gfirst(void) {
	return gbuf;
}
int main(void) {
	int idx = 2;
	float *q = gat(idx);
	q[0] = 99.0f;
	printf("gat %f %f\n", gbuf[2], gbuf[0]);
	float *q2 = gat2(5);
	q2++;
	q2[0] = 88.0f;
	printf("gat2 %f %f\n", gbuf[6], gbuf[5]);
	float *q3 = gatT(3, 1);
	q3[1] = 77.0f;
	printf("tern1 %f %f\n", gbuf[1], gbuf[3]);
	float *q4 = gatT(4, 0);
	q4[0] = 66.0f;
	printf("tern0 %f\n", gbuf[4]);
	float *q5 = gfirst();
	q5[2] = 55.0f;
	printf("first %f\n", gbuf[2]);
	float *q6;
	q6 = gat(7);
	q6[0] = 44.0f;
	printf("assign %f\n", gbuf[7]);
	return 0;
}
`

func TestConvertReturnGatDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retgat.c", returnGatFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-gat mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Value-context ternary binds over tracked leaves:
// `float *q = f ? r : r + 1;` — bare tracked DeclRef
// branches spell the slot address (trackedBranchSpelling
// in emitExprTop's ConditionalOperator paths), so the
// stored value is a uniform slot address comparable to
// &base[off+k] forms; decay-param decl binds with
// offsets likewise store the slot spelling instead of
// shell+off byte arithmetic. Element writes through q
// substitute as usual; identity comparisons now agree.
const returnTernValFixture = `#include <stdio.h>
static int cmpVal(float (*row)[3], int f) {
	float *r = *row;
	float *q = f ? r : r + 1;
	return q == r + 1;
}
static float *bindVal(float (*row)[3], int f) {
	float *r = *row;
	float *q = f ? r : r + 1;
	return q;
}
int main(void) {
	float arr[2][3] = {{1,2,3},{4,5,6}};
	printf("cmp0 %d cmp1 %d\n", cmpVal(&arr[0], 0), cmpVal(&arr[0], 1));
	float *q = bindVal(&arr[0], 0);
	q[0] = 99.0f;
	printf("bind0 %f %f\n", (double)arr[0][1], (double)arr[0][0]);
	float *q2 = bindVal(&arr[0], 1);
	q2[0] = 88.0f;
	printf("bind1 %f %f\n", (double)arr[0][0], (double)arr[0][1]);
	return 0;
}
`

func TestConvertReturnTernValDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retternval.c", returnTernValFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-tern-val mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Flat reads/writes crossing rows: cast flats
// (`((float *)p)[n]`) on decayed params and tracked
// element-pointer reads past a row end span rows via
// div/mod indices on the parent array
// (flatRewriteSubscript in subSlotDecayRoot, the
// (emitExprTop cast-flat branch, and the emitAssignment
// cast-flat LHS rewrite). paramFlatUse (cast flats and
// tracked-row scalar reads that may cross the first row)
// disqualifies row-only normalization so the parent
// shell is available; in-row const reads keep the row
// fast path under row convention.
const returnFlatReadFixture = `#include <stdio.h>
static float sumFlat(float (*p)[3], int n) {
	float *r = *p;
	return r[0] + ((float *)p)[n];
}
static float setFlat(float (*p)[3], int n, float v) {
	float *r = *p;
	((float *)p)[n] = v;
	return r[0];
}
int main(void) {
	float arr[2][3] = {{1,2,3},{4,5,6}};
	printf("sum %f\n", (double)sumFlat(arr, 4));
	float before = setFlat(arr, 5, 99.0f);
	printf("set %f %f %f\n", (double)before, (double)arr[1][2], (double)arr[0][0]);
	float *q = arr[0];
	printf("tracked %f\n", (double)q[4]);
	q[4] = 77.0f;
	printf("trackedw %f %f\n", (double)arr[1][1], (double)arr[0][1]);
	float *r2 = arr[0];
	printf("tracked2 %f\n", (double)r2[5]);
	return 0;
}
`

func TestConvertReturnFlatReadDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retflatread.c", returnFlatReadFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-flat-read mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Impure flat indices evaluate once: div/mod spanning
// would otherwise re-evaluate the index text per level.
// flatRewriteSubscript binds impure flat indices into a
// temp hoisted before the access; the emitExprTop
// cast-flat branch binds likewise from its emitted
// index text. Counters in the fixture prove exactly one
// evaluation per impure access (cast read, tracked read,
// tracked store, cast store).
const returnFlatImpFixture = `#include <stdio.h>
static int calls = 0;
static int idx4(void) {
	calls++;
	return 4;
}
static int idx5(void) {
	calls++;
	return 5;
}
static float sumFlat(float (*p)[3]) {
	float *r = *p;
	return r[0] + ((float *)p)[idx4()];
}
static float setFlat(float (*p)[3], float v) {
	float *r = *p;
	((float *)p)[idx5()] = v;
	return r[0];
}
int main(void) {
	float arr[2][3] = {{1,2,3},{4,5,6}};
	float s = sumFlat(arr);
	printf("sum %f calls %d\n", (double)s, calls);
	float *q = arr[0];
	float tv = q[idx4()];
	printf("tracked %f calls %d\n", (double)tv, calls);
	q[idx5()] = 77.0f;
	printf("trackedw %f %f calls %d\n", (double)arr[1][2], (double)arr[1][1], calls);
	float before = setFlat(arr, 66.0f);
	printf("set %f %f calls %d\n", (double)before, (double)arr[1][2], calls);
	return 0;
}
`

func TestConvertReturnFlatImpDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retflatimp.c", returnFlatImpFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-flat-imp mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Address-of-element returns (`return &a[i];`,
// `return &d->buf[i];`): all provenance resolvers
// (returnOffset, member, two-arg sets, static base)
// gained &subscript handling (base provenance plus
// const-exact or variable-mixed index deltas), and
// ReturnStmt's tracked-leaf branch packs the subscript
// base for `return &r[i];` with r decay-bound, emitting
// (pk+off)+i and returning the slot spelling. Direct
// plain-param forms track through the existing
// packed/slot caller formulas.
const returnAddrRetFixture = `#include <stdio.h>
struct Node { float buf[3]; int val; };
static float *identAt(float *a, int i) {
	return &a[i];
}
static float *constAt(float *a) {
	return &a[1];
}
static float *viaAddr(float (*row)[3], int i) {
	float *r = *row;
	return &r[i];
}
static float *memberAddr(struct Node *d, int i) {
	return &d->buf[i];
}
static float *viaMemberAddr(struct Node (*p)[2], int i) {
	struct Node *r = *p;
	return &r->buf[i];
}
int main(void) {
	float arr[2][3] = {{1,2,3},{4,5,6}};
	float *q = identAt(arr[0], 2);
	q[0] = 99.0f;
	printf("ident %f %f\n", (double)arr[0][2], (double)arr[0][0]);
	float *q2 = constAt(arr[1]);
	q2[0] = 88.0f;
	printf("const %f %f\n", (double)arr[1][1], (double)arr[1][0]);
	float *q3 = viaAddr(&arr[1], 1);
	q3[0] = 77.0f;
	printf("via %f %f\n", (double)arr[1][1], (double)arr[1][0]);
	struct Node nodes[2] = { {{1,2,3},100}, {{4,5,6},200} };
	float *q4 = memberAddr(&nodes[0], 2);
	q4[0] = 66.0f;
	printf("memb %f %f %d\n", (double)nodes[0].buf[2], (double)nodes[0].buf[0], nodes[0].val);
	float *q5 = viaMemberAddr((struct Node (*)[2])nodes, 1);
	q5[0] = 55.0f;
	printf("viamemb %f %f\n", (double)nodes[0].buf[1], (double)nodes[0].buf[0]);
	return 0;
}
`

func TestConvertReturnAddrRetDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retaddrret.c", returnAddrRetFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-addr-ret mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Parameter-mutation provenance: helpers that mutate
// their pointer parameter before returning it
// (`a += i; return a;`, `a = a + 1; return a;`, `a++`)
// classify with the mutated delta (env-first DeclRef
// resolution plus param seeding in the walk's
// assignment/compound/inc-dec handling in all three
// resolvers) instead of stale delta 0 — the same
// silent wrong-element class as local ++ tracking.
// Relayed forms designate through returnOffsetInfoFor
// composition as usual.
const returnMutParamFixture = `#include <stdio.h>
static float *mutParam(float *a, int i) {
	a += i;
	return a;
}
static float *mutParamAssign(float *a) {
	a = a + 1;
	return a;
}
static float *incParam(float *a) {
	a++;
	return a;
}
static float *decParam(float *a) {
	float *r = a + 2;
	r--;
	return r;
}
static float *viaMut(float (*row)[3], int i) {
	float *r = *row;
	return mutParam(r, i);
}
int main(void) {
	float arr[2][3] = {{1,2,3},{4,5,6}};
	float *q = mutParam(arr[0], 2);
	q[0] = 99.0f;
	printf("mut %f %f\n", (double)arr[0][2], (double)arr[0][0]);
	float *q1 = mutParamAssign(arr[1]);
	q1[0] = 88.0f;
	printf("mutA %f %f\n", (double)arr[1][1], (double)arr[1][0]);
	float *q2 = incParam(arr[0]);
	q2[0] = 77.0f;
	printf("inc %f %f\n", (double)arr[0][1], (double)arr[0][2]);
	float *q3 = decParam(arr[1]);
	q3[0] = 66.0f;
	printf("dec %f %f\n", (double)arr[1][1], (double)arr[1][2]);
	float *q4 = viaMut(&arr[1], 1);
	q4[0] = 55.0f;
	printf("via %f %f\n", (double)arr[1][1], (double)arr[1][0]);
	return 0;
}
`

func TestConvertReturnMutParamDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retmutparam.c", returnMutParamFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("return-mut-param mismatch:\n got: %q\nwant: %q", got, want)
	}
}

func TestConvertDecayedArrayParamDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "arrparam.c", decayedArrayParamFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("decayed-array-param mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: scalarPunUnionFixture converted output must match the C original.
const scalarPunUnionFixture = `#include <stdio.h>
union FloatBits { float f; unsigned int ui; };
union Dual { double d; unsigned int ui; };
union One { int v; };
static unsigned quantize_half(float v) {
	union FloatBits u = {v};
	unsigned int ui = u.ui;
	int s = (ui >> 16) & 0x8000;
	int em = ui & 0x7fffffff;
	int h = (em - (112 << 23) + (1 << 12)) >> 13;
	h = (em < (113 << 23)) ? 0 : h;
	h = (em >= (143 << 23)) ? 0x7c00 : h;
	h = (em > (255 << 23)) ? 0x7e00 : h;
	return (unsigned)(s | h);
}
static float dequantize_half(unsigned short h) {
	unsigned int s = (unsigned int)(h & 0x8000) << 16;
	int em = h & 0x7fff;
	int r = (em + (112 << 10)) << 13;
	r = (em < (1 << 10)) ? 0 : r;
	r += (em >= (31 << 10)) ? (112 << 23) : 0;
	union FloatBits u;
	u.ui = s | (unsigned int)r;
	return u.f;
}
int main(void) {
	float vals[4] = { 0.0f, 1.5f, -2.25f, 100.0f };
	for (int i = 0; i < 4; i++) {
		unsigned h = quantize_half(vals[i]);
		printf("%u %f\n", h, (double)dequantize_half((unsigned short)h));
	}
	union FloatBits u;
	u.f = 3.25f;
	u.ui += 1;
	printf("%u %f\n", u.ui, (double)u.f);
	union Dual d;
	d.d = 1.5;
	printf("%u\n", d.ui);
	d.ui = 0xffffffffu;
	printf("%f\n", d.d);
	union One o;
	o.v = 42;
	printf("%d\n", o.v);
	return 0;
}
`

func TestConvertScalarPunUnionDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "scalarpun.c", scalarPunUnionFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("scalar-pun-union mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: derefStoreFixture converted output must match the C original.
const derefStoreFixture = `#include <stdio.h>
#include <string.h>
static void pushfifo(unsigned *fifo, unsigned v, size_t *off) { fifo[*off] = v; (*off) = ((*off) + 1) & 15; }
static void bump(int *p) { (*p)++; }
static void bump2(size_t *p) { ++(*p); }
int main(void) {
	unsigned fifo[16];
	memset(fifo, 0, sizeof(fifo));
	size_t off = 3;
	for (unsigned i = 0; i < 20; i++) pushfifo(fifo, i * 7, &off);
	printf("%zu %u %u %u\n", off, fifo[3], fifo[15], fifo[0]);
	int x = 41;
	bump(&x);
	printf("%d\n", x);
	size_t y = 9;
	bump2(&y);
	printf("%zu\n", y);
	return 0;
}
`

func TestConvertDerefStoreDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "derefstore.c", derefStoreFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("deref-store mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: kdRecursionFixture converted output must match the C original.
const kdRecursionFixture = `#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <math.h>
typedef struct Node { float split; unsigned axis; unsigned index; unsigned children; } Node;
static unsigned build_leaf(unsigned off, Node *nodes, unsigned *idx, unsigned count) {
	for (unsigned i = 0; i < count; i++) {
		nodes[off + i].index = idx[i];
		nodes[off + i].axis = 3;
		nodes[off + i].children = (i == count - 1) ? 0 : 0;
	}
	return off + count;
}
static unsigned partition(unsigned *idx, unsigned count, float *pts, unsigned axis, float split) {
	unsigned lo = 0, hi = count;
	while (lo < hi) {
		if (pts[idx[lo] * 3 + axis] < split) { lo++; continue; }
		hi--;
		unsigned t = idx[lo]; idx[lo] = idx[hi]; idx[hi] = t;
	}
	return lo;
}
static unsigned build(unsigned off, Node *nodes, unsigned node_count, float *pts, unsigned *idx, unsigned count, unsigned leaf_size) {
	if (count <= leaf_size)
		return build_leaf(off, nodes, idx, count);
	float mean[3] = {};
	float vars[3] = {};
	float runc = 1, runs = 1;
	for (unsigned i = 0; i < count; i++) {
		float *point = pts + idx[i] * 3;
		for (int k = 0; k < 3; k++) {
			float delta = point[k] - mean[k];
			mean[k] += delta * runs;
			vars[k] += delta * (point[k] - mean[k]);
		}
		runc += 1.f; runs = 1.f / runc;
	}
	unsigned axis = (vars[0] >= vars[1] && vars[0] >= vars[2]) ? 0 : (vars[1] >= vars[2] ? 1 : 2);
	float split = mean[axis];
	unsigned middle = partition(idx, count, pts, axis, split);
	if (middle <= leaf_size / 2 || middle >= count - leaf_size / 2)
		return build_leaf(off, nodes, idx, count);
	Node *result = &nodes[off];
	result->split = split;
	result->axis = axis;
	unsigned next_offset = build(off + 1, nodes, node_count, pts, idx, middle, leaf_size);
	result->children = next_offset - off - 1;
	return build(next_offset, nodes, node_count, pts, idx + middle, count - middle, leaf_size);
}
static void nearest(Node *nodes, unsigned root, float *pts, unsigned char *flags, float *pos, unsigned *result, float *limit) {
	Node *node = &nodes[root];
	if (node->axis == 3) {
		for (unsigned i = 0; i <= node->children; i++) {
			unsigned index = nodes[root + i].index;
			if (flags[index]) continue;
			float *point = pts + index * 3;
			float d2 = (point[0]-pos[0])*(point[0]-pos[0]) + (point[1]-pos[1])*(point[1]-pos[1]) + (point[2]-pos[2])*(point[2]-pos[2]);
			float dist = sqrtf(d2);
			if (dist < *limit) { *result = index; *limit = dist; }
		}
	} else {
		float delta = pos[node->axis] - node->split;
		unsigned first = (delta <= 0) ? 0 : node->children;
		unsigned second = first ^ node->children;
		nearest(nodes, root + 1 + first, pts, flags, pos, result, limit);
		if (fabsf(delta) <= *limit)
			nearest(nodes, root + 1 + second, pts, flags, pos, result, limit);
	}
}
int main(void) {
	float pts[24 * 3];
	unsigned idx[24];
	for (unsigned i = 0; i < 24; i++) { pts[i*3+0] = (float)(i * 37 % 13); pts[i*3+1] = (float)(i * 11 % 7); pts[i*3+2] = (float)(i % 5); idx[i] = i; }
	Node nodes[64];
	memset(nodes, 0, sizeof(nodes));
	unsigned total = build(0, nodes, 64, pts, idx, 24, 4);
	printf("total %u\n", total);
	for (unsigned i = 0; i < total; i++) printf("%u:%f:%u:%u:%u ", i, (double)nodes[i].split, nodes[i].axis, nodes[i].index, nodes[i].children);
	printf("\n");
	unsigned char flags[24] = {};
	flags[3] = 1;
	float pos[3] = { 3.0f, 2.0f, 1.0f };
	unsigned result = 999;
	float limit = 1e30f;
	nearest(nodes, 0, pts, flags, pos, &result, &limit);
	printf("result %u limit %f\n", result, (double)limit);
	/* second query after flagging result */
	flags[result] = 1;
	result = 999; limit = 1e30f;
	nearest(nodes, 0, pts, flags, pos, &result, &limit);
	printf("result2 %u limit %f\n", result, (double)limit);
	return 0;
}
`

func TestConvertKdRecursionDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "kd.c", kdRecursionFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("kd-recursion mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: vByteCursorFixture converted output must match the C original.
const vByteCursorFixture = `#include <stdio.h>
#include <string.h>
static void encodeVByte(unsigned char **data, unsigned int v) {
	do { *(*data)++ = (v & 127) | (v > 127 ? 128 : 0); v >>= 7; } while (v);
}
static unsigned int decodeVByte(const unsigned char **data) {
	unsigned char lead = *(*data)++;
	if (lead < 128) return lead;
	unsigned int result = lead & 127;
	unsigned int shift = 7;
	for (int i = 0; i < 4; i++) {
		unsigned char group = *(*data)++;
		result |= (group & 127) << shift;
		shift += 7;
		if (group < 128) break;
	}
	return result;
}
int main(void) {
	unsigned char buf[64];
	memset(buf, 0, sizeof(buf));
	unsigned values[6] = { 0, 5, 127, 128, 300, 100000 };
	unsigned char *w = buf;
	for (int i = 0; i < 6; i++) encodeVByte(&w, values[i]);
	printf("written %ld\n", (long)(w - buf));
	for (int i = 0; i < 12; i++) printf("%u ", buf[i]);
	printf("\n");
	const unsigned char *r = buf;
	for (int i = 0; i < 6; i++) printf("%u ", decodeVByte(&r));
	printf("\nconsumed %ld\n", (long)(r - buf));
	return 0;
}
`

func TestConvertVByteCursorDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "vbyte.c", vByteCursorFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("vbyte-cursor mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: anonUnionFixture converted output must match the C original.
const anonUnionFixture = `#include <stdio.h>
#include <stdint.h>
static int optlog2(float v) {
	union { float f; int32_t i; } u = {v};
	return ((u.i >> 23) & 0xff) - 127;
}
static float optexp2(int e) {
	union { float f; int32_t i; } u;
	u.i = (e + 127) << 23;
	return u.f;
}
static unsigned quantize_half(float v) {
	union { float f; unsigned int ui; } u = {v};
	unsigned int ui = u.ui;
	int s = (ui >> 16) & 0x8000;
	int em = ui & 0x7fffffff;
	int h = (em - (112 << 23) + (1 << 12)) >> 13;
	h = (em < (113 << 23)) ? 0 : h;
	h = (em >= (143 << 23)) ? 0x7c00 : h;
	return (unsigned)(s | h);
}
struct Holder { union { float f; int32_t i; } u; int tag; };
int main(void) {
	float vals[4] = { 0.0f, 1.5f, -2.25f, 100.0f };
	for (int i = 0; i < 4; i++) printf("%d %u %f\n", optlog2(vals[i]), quantize_half(vals[i]), (double)optexp2(optlog2(vals[i])));
	union { float f; unsigned int ui; } w;
	w.f = 3.25f;
	w.ui += 1;
	printf("%u %f\n", w.ui, (double)w.f);
	struct Holder h;
	h.u.f = 2.75f;
	h.tag = 7;
	printf("%f %d\n", (double)h.u.f, h.tag);
	h.u.i += 1;
	printf("%f\n", (double)h.u.f);
	return 0;
}
`

func TestConvertAnonUnionDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "anonunion.c", anonUnionFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("anon-union mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: widthWrapFixture converted output must match the C original.
const widthWrapFixture = `#include <stdio.h>
static unsigned hash32(const unsigned char *p) {
    unsigned n = p[0] | (p[1] << 8) | (p[2] << 16) | ((unsigned)p[3] << 24);
    return (n * 2654435761u) >> 17;
}
static unsigned ilog2u(unsigned n) {
    unsigned r = 0;
    while (n >>= 1) r++;
    return r;
}
int main(void) {
    const unsigned char b[4] = {0x74, 0x68, 0x65, 0x20};
    printf("%u %u %u\n", hash32(b), hash32(b) & 32767, ilog2u(2654435761u >> 17));
    unsigned n = 2654435761u;
    printf("%u %u\n", (n * 2654435761u), (n * 2654435761u) >> 17);
    return 0;
}
`

func TestConvertWidthWrapDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "width.c", widthWrapFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("width-wrap mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: packedPartialInitFixture converted output must match the C original.
const packedPartialInitFixture = `#include <stdio.h>
#include <string.h>
static unsigned histogram(const unsigned char *p, int n) {
    unsigned cnts[64] = {0};
    static const char bits[8] = {0, 0, 1, 1, 2, 3, 5, 7};
    for (int i = 0; i < n; i++) cnts[p[i] & 63]++;
    unsigned total = 0;
    for (int i = 0; i < 64; i++) total += cnts[i] * bits[i & 7];
    return total;
}
int main(void) {
    unsigned char data[256];
    for (int i = 0; i < 256; i++) data[i] = (unsigned char)(i % 61);
    printf("%u\n", histogram(data, 256));
    return 0;
}
`

func TestConvertPackedPartialInitDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "packedinit.c", packedPartialInitFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("packed-partial-init mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// C++-mode lowering: class-type assignment through CXXOperatorCallExpr
// must convert and run identically to the g++ original.
const cxxAssignFixture = `#include <stdio.h>
#include <stdlib.h>
struct Collapse { unsigned int v0; unsigned int v1; unsigned int errorui; };
static size_t pick(struct Collapse *collapses, const unsigned int *indices, size_t index_count) {
    size_t collapse_count = 0;
    static const int nxt[3] = {1, 2, 0};
    for (size_t i = 0; i < index_count; i += 3) {
        for (int e = 0; e < 3; ++e) {
            unsigned int i0 = indices[i + e];
            unsigned int i1 = indices[i + nxt[e]];
            if (i0 == i1) continue;
            struct Collapse c = {i0, i1, 1};
            collapses[collapse_count++] = c;
        }
    }
    return collapse_count;
}
int main(void) {
    unsigned int idx[6] = {3, 1, 4, 1, 5, 9};
    struct Collapse *coll = (struct Collapse*)malloc(6 * sizeof(struct Collapse));
    size_t n = pick(coll, idx, 6);
    struct Collapse d;
    d.v0 = 7; d.v1 = 8; d.errorui = 9;
    coll[0] = d;
    printf("%zu %u %u %u %u\n", n, coll[0].v0, coll[0].v1, coll[1].v0, coll[5].errorui);
    struct Collapse e;
    e = d;
    printf("%u %u\n", e.v0, e.v1);
    return 0;
}
`

func TestConvertCxxAssignDifferential(t *testing.T) {
	requireClang(t)
	if _, err := exec.LookPath("c++"); err != nil {
		t.Skip("no C++ compiler available")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "cxxassign.cpp")
	if err := os.WriteFile(src, []byte(cxxAssignFixture), 0644); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "orig")
	out, err := exec.Command("c++", "-w", "-o", exe, src, "-lm").CombinedOutput()
	if err != nil {
		t.Fatalf("orig compile: %v\n%s", err, out)
	}
	runOut, _ := exec.Command(exe).CombinedOutput()
	want := string(runOut)
	outPath := filepath.Join(dir, "cxxassign.ahoy")
	if code := runFromC(cConvertOptions{Input: src, Out: outPath, Mode: "full", Arena: "preserve"}); code != 0 {
		t.Fatalf("conversion exit %d", code)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	ast := ahoy.ParseWithPath(ahoy.Tokenize(text), outPath)
	header, files := generateC(ast, outPath)
	unity := buildUnityC(header, files)
	got := runGeneratedC(t, unity)
	if got != want {
		t.Fatalf("cxx-assign mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Slot-decay pointers: `d += n`, `d++`, `++d`, `d -= n`,
// `d = d + n`, and mid-array binds (`q = items + 5`) keep a
// runtime offset temp in step with the pointer, so accesses
// through the advanced cursor (subscript, deref, arrow, loop-
// carried) land in the right slot elements.
const slotDecayCursorFixture = `#include <stdio.h>
#include <string.h>
struct Item { int key; int val; };
struct Bag { struct Item items[8]; int vals[8]; };
int main(void) {
	struct Item items[8];
	for (int i = 0; i < 8; i++) { items[i].key = i; items[i].val = i * 10; }
	struct Item *d = items;
	d += 2;
	d[0].val = 222;
	d[1].key = 333;
	(*d).val += 1;
	d->key += 1000;
	printf("a %d:%d %d:%d %d:%d\n", items[2].key, items[2].val, items[3].key, items[3].val, items[4].key, items[4].val);
	d++;
	d[0].val = 444;
	printf("b %d:%d %d:%d\n", items[3].key, items[3].val, items[4].key, items[4].val);
	++d;
	*d = items[0];
	d -= 1;
	(*d).key = 555;
	printf("c %d:%d %d:%d\n", items[3].key, items[3].val, items[4].key, items[4].val);
	d = d + 2;
	d[-1].val = 666;
	printf("d %d:%d %d:%d\n", items[4].key, items[4].val, items[5].key, items[5].val);
	*(d - 2) = items[1];
	printf("e %d:%d\n", items[3].key, items[3].val);
	/* loop-carried cursor */
	struct Item *p = items;
	for (int i = 0; i < 4; i++) {
		p->val += 100;
		p++;
	}
	printf("loop %d %d %d %d\n", items[0].val, items[1].val, items[2].val, items[3].val);
	printf("pkey %d %d\n", p->key, (*(p - 1)).key);
	/* scalar field cursor */
	struct Bag bag;
	for (int i = 0; i < 8; i++) { bag.items[i].key = i; bag.items[i].val = i; bag.vals[i] = i * 3; }
	int *v = bag.vals;
	v += 3;
	v[1] = 999;
	*v += 1;
	v++;
	v[0] = 888;
	printf("vals %d %d %d %d\n", bag.vals[3], bag.vals[4], bag.vals[5], bag.vals[6]);
	/* advance then pass tail to a helper via arithmetic expression */
	struct Item *q = items + 5;
	q->val = 777;
	printf("q %d\n", items[5].val);
	struct Item *r = items;
	r = r + 6;
	r->key = 606;
	printf("r %d\n", items[6].key);
	return 0;
}
`

func TestConvertSlotDecayCursorDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "cursor.c", slotDecayCursorFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("slot-decay-cursor mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: slotDecayReturnFixture converted output must match the C original.
const slotDecayReturnFixture = `#include <stdio.h>
#include <string.h>
struct Item { int key; int val; };
static struct Item *tail2(struct Item *a) { return a + 2; }
static struct Item *samep(struct Item *a) { return a; }
static struct Item *back1(struct Item *a) { return a - 1; }
static struct Item *firstp(struct Item *a) { return a + 3; }
static int *itail(int *a) { return a + 2; }
struct Bag { int vals[8]; };
int main(void) {
	struct Item items[8];
	for (int i = 0; i < 8; i++) { items[i].key = i; items[i].val = i * 10; }
	struct Item *d = tail2(items);
	d[0].val = 222;
	d->key = 202;
	printf("a %d:%d %d:%d\n", items[2].key, items[2].val, items[3].key, items[3].val);
	struct Item *e = samep(d);
	e[1].val = 333;
	printf("b %d\n", items[3].val);
	struct Item *f = back1(e);
	(*f).key = 111;
	printf("c %d %d\n", items[2].key, items[3].key);
	struct Item *g = firstp(items + 1);
	g[0].val = 444;
	printf("d %d\n", items[4].val);
	struct Item *h = tail2(d);
	h[0].val = 555;
	printf("e %d\n", items[4].val);
	struct Bag bag;
	for (int i = 0; i < 8; i++) bag.vals[i] = i * 3;
	int *v = itail(bag.vals);
	v[1] = 999;
	*v += 1;
	printf("vals %d %d %d\n", bag.vals[1], bag.vals[2], bag.vals[3]);
	return 0;
}
`

func TestConvertSlotDecayReturnDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "retdecay.c", slotDecayReturnFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("slot-decay-return mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// Differential: slotDecayFixture converted output must match the C original.
const slotDecayFixture = `#include <stdio.h>
#include <stdlib.h>
#include <string.h>
struct Item { int key; int val; };
static int cmp_item(const void *a, const void *b) {
    const struct Item *ia = (const struct Item *)a;
    const struct Item *ib = (const struct Item *)b;
    return ia->key - ib->key;
}
static void bump(struct Item *d) { d[1].val += 5; }
static int sum_first(struct Item *d) { return d[0].key + d[0].val; }
struct Bag { struct Item items[3]; };
static struct Item globals[3] = {{7,70},{8,80},{9,90}};
int main(void) {
    struct Item items[3] = {{3,30},{1,10},{2,20}};
    struct Item *d = items;
    d[1].val = 21;
    d[2].key += 100;
    d[0].val++;
    struct Item *e = d;
    e[2].val = 33;
    struct Item *f = &items[0];
    f[1].key = 22;
    printf("%d:%d %d:%d %d:%d\n", items[0].key, items[0].val, items[1].key, items[1].val, items[2].key, items[2].val);
    printf("%d %d\n", d[0].key + d[0].val, (*d).val);
    bump(d);
    printf("bump %d\n", items[1].val);
    printf("sum %d\n", sum_first(d));
    struct Bag bag;
    bag.items[0].key = 4; bag.items[0].val = 40;
    bag.items[1].key = 5; bag.items[1].val = 50;
    bag.items[2].key = 6; bag.items[2].val = 60;
    struct Item *g = bag.items;
    g[0].val = 41;
    printf("bag %d %d\n", bag.items[0].key, bag.items[0].val);
    struct Item *gp = globals;
    gp[1].val = 77;
    printf("glob %d %d\n", globals[1].key, globals[1].val);
    qsort(d, 3, sizeof(struct Item), cmp_item);
    printf("sorted %d:%d %d:%d %d:%d\n", items[0].key, items[0].val, items[1].key, items[1].val, items[2].key, items[2].val);
    struct Item other[2] = {{9,90},{8,80}};
    d = other;
    d[0].val = 55;
    printf("other %d %d\n", other[0].key, other[0].val);
    struct Item *h = d + 1;
    printf("h %d %d\n", h->key, h->val);
    struct Item *p = items;
    printf("ptr %d %d\n", (p + 2)->key, (*(p + 1)).val);
    return 0;
}
`

func TestConvertSlotDecayDifferential(t *testing.T) {
	requireClang(t)
	src := writeTempC(t, "slotdecay.c", slotDecayFixture)
	want := runOriginalC(t, src)
	_, got := convertAndRun(t, src, "preserve")
	if got != want {
		t.Fatalf("slot-decay mismatch:\n got: %q\nwant: %q", got, want)
	}
}
