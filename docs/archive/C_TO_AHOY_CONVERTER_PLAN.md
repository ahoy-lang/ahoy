# C / `.h` → `.ahoy` converter: feasibility review and implementation plan

**Status:** Phases 0–4 implemented. Fourth session closed the
stb_image tail end-to-end. Measured with the shipped binary:
`atoy/engine/glue.h` **full mode converted in place: 0 lint errors**,
5 skipped decls.
`stb_image.h` (8000 lines, `-D STB_IMAGE_IMPLEMENTATION`): **0 lint
errors**, 103 skipped/TODO; the generated C compiles clean with gcc
(was 80 errors) and the converted library RUNS correctly:
PNG differential exact on generated images (stored, fixed-Huffman
and dynamic-Huffman deflate; filters 0–4) and JPEG baseline exact
(24x16 RGB + 13x9 grey, IDCT scalar path). Locked in by
`source/convert_stb_test.go` (TestConvertStbImageDifferential).
All suites green (pkg/source/test + mem_check PASS).

Glue helpers adopted into the engine (fifth session): the ported
bodies were hand-cleaned into idiomatic Ahoy in
`atoy/engine/glue_port.ahoy` — now `program ahoy_engine`, so every
directory import of the engine picks it up with no explicit import,
and the C declarations/bodies are deleted from glue.h. The
general-purpose pieces were promoted to the stdlib: `str_hash(s)`
(new builtin, FNV-1a masked positive, bit-identical values; all
`ahoy_str_hash` call sites migrated), joining the pre-existing
`path_ends_with`, `fs_read_text`, `prefix`, `byte_at`/`byte_len` and
`from_code`, which the remaining wrappers (`ahoy_path_ends_with`,
`ahoy_read_quiet`, `ahoy_str_append_char`, `ahoy_str_backspace`) are
now thin idiomatic shims over. `ahoy_str_is_cont`/`ahoy_str_snap`
were deleted (dead; stdlib byte ops snap internally);
`ahoy_str_free_if` stays in C (it frees C-owned text). Verified:
`./run.sh shot editor` and `./run.sh shot 2d` run clean; differential
in `source/glue_port_test.go` (incl. a standalone-lint + no-C-isms
guard), stdlib values pinned in `test/input/str_hash.ahoy`. LSP
rebuilt; `ahoy-lsp --validate` is clean on the port (the old C-shaped
file produced the strdup/memcpy/size_t/u8* lint noise).

Ninth session: the full meshoptimizer v0.22 amalgam (all files
incl. clusterizer/codecs/vertexfilter/vfetchoptimizer) converts
lint-clean and passes one whole-API differential; ND packed decay,
scalar-pun unions, deref-lane stores, two tree-recursion rewrites,
nested-default clone collapse, and float-literal rounding landed
(quirks 56-63).

Remaining documented tails: hostility battery (computed goto, bitfields/unions,
VLAs, setjmp), stb format sweep beyond PNG/JPEG/GIF.
computed goto, bitfields/unions, VLAs, setjmp, SIMD bodies (now
avoided by undefining SIMD target macros; ungated SIMD selection
falls back via the simd-gate predicate stub), glue.h's 104 clang
errors from types that only exist in generated C (recovered AST).

**Date:** 2026-12-12 (spike + Phase 1 same day)
**Audience:** whoever implements `-from-c` in the Ahoy compiler
**Companions:** `MEMORY_MODEL.md` (user-facing memory model), `MEMORY_OWNERSHIP.md`
(implementation record), `MEMORY_WATERMARK_PLAN.md` (arena routing),
`FFI_RETAIN_LIST.md` (C-owned values), `BUILTINS.md` (arena/malloc spellings)

---

## 0. Executive summary

**Yes, it is possible — but it is two different features wearing one name, and
they differ by an order of magnitude in difficulty:**

| | `.h` → `.ahoy` | `.c` → `.ahoy` |
|---|---|---|
| What it produces | documented/mirrored declarations (structs, enums, constants, signatures) | real, runnable Ahoy function bodies |
| Parser needed | **already exists** (`pkg/c_parser.go`, `ParseCHeader`) | **new** — full C front end (recommend: clang AST JSON) |
| Difficulty | Phase 1: days | Phase 2+: weeks, with a hard tail |
| Main risk | emitting declarations that fight the real `.h` at C-compile time | `goto`, macros, pointer arithmetic, ownership |

**Arena verdict (the question you asked specifically):** the arena system does
not block conversion, because the converter emits *Ahoy source text*, and
Ahoy's existing allocation-class machinery (`AllocationClass` in
`source/codegen.go`: `Value` / `Arena` / `Owned` / `Foreign`, plus the
promotion rules in `MEMORY_OWNERSHIP.md`) decides who frees what. The
converter's job is narrower and fully tractable: **emit spellings that land
in the right class.** Default to `Owned`/`Foreign` (preserve C's
`malloc`/`free` 1:1, wrapped in the `unsafe:` block Safety v1 requires) —
that is sound by construction. Arena-ifying converted code is an opt-in
second step (`-from-c-arena=frame`), gated on the same escape analysis the
watermark work already defined. §7 is the whole arena design.

**Recommended CLI** (fits the existing flag package and exit-early modes —
`-format`, `-lint`, `-emit-c`, `-gen_stdlib_docs`):

```bash
ahoy -f foo.h -from-c                      # → foo.ahoy beside the input
ahoy -f foo.c -from-c -from-c-out -        # → stdout
ahoy -f foo.c -from-c -from-c-arena=preserve -D DEBUG -I vendor/include
ahoy -f foo.c -from-c -from-c-report report.json   # machine-readable coverage report
```

**One honest caveat up front:** today Ahoy already imports `.h` files
directly (`import "raylib.h"` → checker reads `CHeaderInfo`, codegen emits
`#include`). So header conversion is *not* needed for interop. Its value is
different: a readable, editable, LSP-friendly declaration file; a way to
audit exactly what a header exposes; and a starting skeleton for porting a
C library's *implementation* to Ahoy. The `.c` body conversion is where the
real value (and the real work) is.

---

## 1. What exists today (evidence)

Everything below was verified in the tree on 2026-12-12. Paths are relative
to `ahoy/`.

### 1.1 Ahoy already parses C headers — for declarations only

`pkg/c_parser.go` (`ParseCHeader`, line 91) scans a header line-by-line and
produces `CHeaderInfo` (`pkg/parser.go:579`):

```go
type CHeaderInfo struct {
    Functions       map[string]*CFunction       // name → signature (return type, params, Line, File)
    Enums           map[string]*CEnum           // name → values + value lines
    Defines         map[string]*CDefine
    Structs         map[string]*CStruct         // name → fields (typedef'd and plain `struct NAME`)
    Typedefs        map[string]*CTypedef        // alias → base
    FuncPtrTypedefs map[string]*CFuncPtrTypedef // callback typedefs, e.g. TraceLogCallback
}
```

Capabilities and known limits (read the file before extending it):

- Handles `RLAPI`/`RMAPI` prefixes, macro-exported declarations
  (`CJSON_PUBLIC(...)`), function-pointer typedefs, plain structs, one
  level of `#include` following (`followHeaderIncludes`), and a second
  `;`-split pass for multi-line system-header declarations
  (`parseCHeaderUncached` lines 243–311). Cached per-process and on disk.
- `parseDefine` (line 729) **drops almost every `#define`** — it only keeps
  `CLITERAL(Color)`-style values (lines 730–749). A header converter needs
  simple literal defines rewritten (§5.4) — this is a known gap to fix.
- `parseEnumValue` (line 960) only evaluates plain integer literals
  (`1 << 4`, `OTHER_ENUM`, char literals are silently skipped).
- It is a *declaration* scanner: function **bodies** in a `.h` (e.g.
  `static int f(void) { ... }` in a header) are skipped by design
  (`looksLikeCStatement`, line 419), and `.c` files are out of scope
  entirely. Its own tests (`pkg/c_parser_test.go`) document how a line
  parser misreads call fragments as declarations — which is why §6 does
  **not** recommend extending this approach to bodies.

Consumers: the parser (`pkg/parser_statements.go:3018ff`, concurrent
pre-parse), the checker (`pkg/checker.go:506ff`), and codegen
(`source/codegen.go:3405` `getOrParseCHeader`, `:928ff` emits the
`#include`). Codegen's `mapType` (`source/codegen.go:19004`) is the
canonical C↔Ahoy type table this plan inverts (§8).

### 1.2 The CLI already has the exit-early-mode pattern this needs

`source/main.go:1704ff` defines all flags with the stdlib `flag` package.
Three existing modes are the template:

- `-format` / `-lint` (`main.go:1993ff`): intercept after flag parsing,
  operate on `-f`, `return`/`os.Exit` — never reach package loading.
- `-gen_stdlib_docs` (`main.go:1940`, `GenerateStdlibAhoyFile` in
  `source/stdlib.go:790`): **builds `.ahoy` text with a `strings.Builder`**,
  writes it, exits. This is the precedent for the emitter (§9).
- `-emit-c` (`main.go:2654ff`): conversion-style mode with
  `-emit-c-out <path|->`; stdout is protected by swapping `os.Stdout` to
  stderr during compilation (`main.go:1767ff`) — `-from-c-out -` needs the
  same dance.
- Conflict checking is explicit and early (`-profile` vs `-race` etc.,
  `main.go:1788ff`); help text lives in `showHelp()` (`main.go:3840`).

`-D NAME` already exists and is repeatable/comma-separated
(`main.go:1746`) — the converter reuses it for clang and for Ahoy's own
`when` blocks. `-I` does not exist yet for codegen, but the converter needs
include paths for clang; add it converter-scoped (§4).

### 1.3 Output formatting is text-based — no AST construction needed

`ahoy.FormatSourceWithOptions` (`pkg/formatter.go:100`) reformats Ahoy
*text* line-by-line. The emitter can therefore be a string builder (like
`GenerateStdlibAhoyFile`) followed by one formatter pass, instead of
hand-constructing 128-byte chunk-allocated `ASTNode` trees
(`pkg/parser.go:85`). Validation of emitted text is likewise easy:
`ahoy.Tokenize` + `ahoy.ParseLintWithPath` — the exact pair `-lint` uses
(`main.go:2051`).

### 1.4 The memory model the converter must respect

From `MEMORY_MODEL.md`, `MEMORY_OWNERSHIP.md`, `SPEC_CORE.md`, and
`source/codegen.go`:

- **One owner per allocation.** Classes (`codegen.go:9908ff`):
  `Value` (copied, no owner), `Static` (literals, never freed), `Arena`
  (region-owned, dies at rewind/reset, **never `free`d**),
  `Owned` (malloc'd, freed by autofree at scope exit, or by hand),
  `Foreign` (C-owned, explicit `free` only).
- **Autofree:** containers declared in a scope are freed at scope exit in
  reverse order; `return`, stores into longer-lived containers, and
  closure captures mark the value *escaping* — it **leaks soundly rather
  than dangles**. Unknown class ⇒ `Owned` (leak-safe default).
- **Promotion at escape sites** (return, push, dict put, struct-field
  store, dict/global store, closure capture, jobs args/results, retaining
  FFI calls, hot-reload state): `strdup` for strings, reference takeover
  for containers. Promotion ships *before* routing — the watermark plan's
  central lesson (§3.5 of `MEMORY_WATERMARK_PLAN.md`).
- **`free` only inside `unsafe:`** (Safety v1, `MEMORY_MODEL.md:119`;
  checker-enforced). `free(x)` on a scope-owned name = double-free; on an
  escaping name = use-after-free.
- **Arenas already exist and are routed conservatively:** frame/scene
  arenas are created in generated `main`, TLS per worker; flags
  `-arena-routing=off(temps)locals|all` (default `off`),
  `-arena-marks` (default on), `-frame-bump` (default on, replaces
  per-scope marks with a per-frame reset). User-spellable arena builtins
  (`arena_new/alloc/calloc/realloc/reset/destroy/mark/rewind`,
  `compiler_arena()`) return `intptr_t` handles (`BUILTINS.md:250ff`,
  registry in `pkg/builtins.go:58ff` — and `source/stdlib_test.go` asserts
  the two registries agree). A plain `malloc` builtin also exists
  (`pkg/builtins.go:120`, routed to `ahoy_checked_malloc`).
- **`realloc` moves.** Neither Ahoy's arrays nor arena realloc promise
  stable element addresses (`MEMORY_WATERMARK_PLAN.md` §2.3.2) — C code
  that caches `p = buf; buf = realloc(buf, …)` and keeps using `p` is a
  known hazard class the converter must warn about (§7.4).
- **No `goto`.** The Ahoy parser rejects it outright
  (`pkg/parser_statements.go:139`: "goto is not supported; use
  loop/when/halt/next, switch, or early return"). C's dominant
  error-cleanup idiom is `goto fail` — the single biggest body-conversion
  problem (§6.3).

### 1.5 Language facts that shape the mapping (verified)

- Types: `int` is 32-bit, `float` is C `double`, `f32` is C `float`,
  fixed-width `i8…u64`, `string` is `char*`, `char*`/`const char*` →
  `string`, pointers are recursive `T*`, `size_t`/`intptr_t` pass through,
  structs by name, callback typedefs as `fn|params|->ret` values
  (`mapType`, `codegen.go:19004ff`; README "Function Values").
- Dereference is `^p`, address-of is `&x`; member access through a pointer
  auto-derefs (`h.ext.a`, `SPEC_CORE.md` §4.5). **Bitwise `~` in Ahoy is
  XOR; `!` is bitwise NOT** (README "Operators") — the inverse of C (§6.2).
- Equality is `is` / `is not`; boolean ops are `and`/`or`/`not`; ternary is
  `cond ?? a : b`; `+=`/`-=` exist (`TOKEN_PLUS_ASSIGN`,
  `pkg/tokenizer.go:113`); `++`/`--` do not (rewrite to `+= 1`).
- A call may not be an argument to another call — name the result first
  (README:477). The converter hoists nested calls into temps mechanically.
- Constants must be `SCREAMING_SNAKE_CASE` after `::` (README:162).
  Type aliases (`alias Name: T`), `distinct Name: T`, enums, `sum` types,
  structs with required-or-default fields, `static` function-locals
  (`test/input/go_spawn_retry.ahoy:9`), file-`private` markers, and
  empty-body functions (`@ f || $`, `pkg/empty_body_test.go`) all exist.
- **No user-level `sizeof`** was found in the parser/builtins (only in
  generated C). C code writes `sizeof(T)` in nearly every allocation —
  this needs either a small `sizeof` builtin or converter-side size
  literals (§11, Phase 0 spike).
- No variadic Ahoy functions; callback typedefs with `va_list`
  (raylib's `TraceLogCallback`) are declaration-pass-through only.

---

## 2. Scope decision: three deliverables, phased

Do not build "the converter". Build these, in this order, each shippable:

1. **Header documentation mode** (Phase 1): `.h` → `.ahoy` file of
   `?`-comment signatures/arrays plus real enum/struct/alias declarations
   mirroring the C types — the `GenerateStdlibAhoyFile` pattern. Zero risk
   to existing programs (nothing executes).
2. **Body conversion, arena-preserving** (Phase 2): `.c` → runnable `.ahoy`
   for the supported subset (§6), preserving `malloc`/`free` semantics.
   Differential-tested against the original C (§10).
3. **Arena modes + `goto` restructuring** (Phase 3): `-from-c-arena=owned|frame`
   escape analysis over converted code (§7.5), `goto fail` → `guard`/`defer`
   restructuring, `buffer[u8]`-class needs if they arise.

Explicitly out of scope for v1 (see §12): unions/bitfields/`setjmp`/VLAs,
macro-name recovery, multi-directory conversion, a new `foreign`
declaration syntax in the language.

---

## 3. The `.h` question nobody asks: why convert at all?

Because Ahoy imports headers directly, header conversion only earns its
keep if it produces something the import does not:

- **Readability/audit:** "what does this 4,000-line header actually export?"
  as a 200-line `.ahoy` file a human can read and diff in review.
- **A porting skeleton:** struct/enum/constant declarations already in Ahoy
  spelling, ready to have bodies written under them (§6).
- **LSP/checker independence:** declarations the checker trusts without
  running the line-based C parser (whose quirks §1.1 lists).

And one trap to design around from day one: **if the generated file declares
`struct Color:` in Ahoy *and* the program also does `import "raylib.h"`,
codegen emits an Ahoy struct definition *and* `#include`s the C header —
two definitions of the same type.** Identical *typedef* redefinition is
legal C11; struct-tag redefinition is not. Phase 0 (§11) must verify
exactly what codegen emits for an Ahoy struct whose name collides with an
imported C struct, and Phase 1's default mode must be safe regardless:
**comments for functions always; real declarations only in the explicit
bindings mode with a loud warning header** (§5.2). A future
`foreign`/`extern` declaration syntax would remove this trap entirely —
noted as a language follow-up, not a Phase 1 dependency.

---

## 4. CLI design

All flags are converter-scoped (prefixed `-from-c-`, matching `-emit-c`,
`-typed-ir` precedent). Mode intercepts in `main()` right after the
`-format`/`-lint` block and **before** package loading — conversion never
needs the package manager, never invokes tcc/gcc, never runs anything.
Same early-exit discipline as `-gen_stdlib_docs` (`main.go:1940ff`).

| Flag | Type | Default | Meaning |
|---|---|---|---|
| `-from-c` | bool | off | Conversion mode; `-f` must name a `.c`/`.h` file. Exits after writing output. |
| `-from-c-out` | string | sibling `.ahoy` | Output path, or `-` for stdout (diagnostics → stderr, as `-emit-c` does at `main.go:1767`). |
| `-from-c-mode` | string | auto | `auto` (by extension) \| `doc` \| `decls` \| `full`. `doc`/`decls` for `.h`; `full` for `.c`. |
| `-from-c-arena` | string | `preserve` | `preserve` \| `owned` \| `frame` — §7.5. Only affects `full` mode; accepted (ignored, with a note) in `doc` mode. |
| `-from-c-report` | string | `""` | Write JSON coverage report (converted/skipped constructs, `file:line`, arena decisions) — the `-emit-manifest` precedent. |
| `-from-c-strict` | bool | off | Fail (exit 1) on the first unsupported construct instead of warn + `? TODO` comment + stub. |
| `-I dir` | repeatable | — | Include path, passed to clang. Converter-scoped in effect; harmless if specified without `-from-c` (warn-and-ignore, like `-token-pass` without `-sea`, `main.go:1886`). |
| `-D NAME[=value]` | existing | — | Reused as-is; forwarded to clang. |

Conflicts (hard error, checked together like `-profile` at
`main.go:1788ff`): `-from-c` with `-r`, `-release`, `-hotreload`,
`-coldreload`, `-sea`, `-typed-ir`, `-emit-c`, `-race`, `-show_leaks`,
`-profile`, `-format`, `-lint`, `-lock`, `-call`, `-target`. Rationale:
conversion is a pure text→text transform; suggesting it can also compile/run
would imply the output is verified — it is *lint-checked* (below) but not
compiled. The optional self-check is internal (tokenize + `ParseLintWithPath`
on the emitted text, warnings printed, file still written unless
`-from-c-strict`).

Exit codes: `0` success (warnings allowed), `1` any error (bad input,
strict-mode refusal, clang missing, output unwritable). Warnings go to
stderr in the compiler's `file:line:column: message` style so editor
problem-matchers work unchanged.

Directory input (`-f dir/`) is **Phase 4**, not v1: v1 is one file per
invocation (shell loops compose; `-format-all` is the precedent for the
later directory walk).

---

## 5. Phase 1 design: `.h` conversion (declarations)

### 5.1 Input

Reuse `ahoy.ParseCHeader(path)` — it already follows includes, caches, and
is tested against raylib/SQLite-class headers. No new parser. Deterministic
output requires sorting: `CHeaderInfo` maps are unordered; every entry
carries `Line`/`File` (`pkg/parser.go:521ff`), so sort by
(`File`, `Line`, `Name`). Entries merged from included headers keep their
own file — emit a provenance comment per group.

### 5.2 Output modes

Generated file header (always):

```ahoy
? GENERATED from raylib.h by `ahoy -from-c` — do not edit; regenerate.
? Functions below are documentation. Call them via: import "raylib.h"
```

- **`doc` mode (default):** every function signature as a `?` comment line
  (the `GenerateStdlibAhoyFile` trick — the file stays valid, lintable
  Ahoy). Structs/enums/typedefs/constants also emitted as real declarations
  in a clearly delimited section **only if** the struct-collision spike
  (§11) proves it safe alongside the import; otherwise comments for those
  too, and `decls` mode (below) is where real declarations live.
- **`decls` mode:** real Ahoy declarations for enums, structs, aliases,
  constants, and callback typedefs (§8 mapping), functions still comments.
  Header comment warns: *remove the `import "…h"` for types you take from
  here, or expect a C redefinition error — the spike in §11 decides which
  sections are safe to mix.* Empty-body stubs (`@ InitWindow |…| $`) are
  **never** emitted silently: an empty Ahoy function is a real C definition
  that would shadow the library symbol and return garbage. If a future
  phase offers stubs, they get a `? TODO bind` body that at minimum trips
  the strict checker — or, better, wait for a real `foreign` syntax.

### 5.3 Worked skeleton (`test/input/example_header.h` → doc mode)

```ahoy
? GENERATED from example_header.h by `ahoy -from-c` — do not edit; regenerate.

? --- functions (call via: import "example_header.h") ---
? int add(int a, int b)
? from example_header.h:6

enum Color:            ? (decls mode; doc mode comments these)
    r                  ? placeholder — real enums keep member names/values
$
```

(Exact enum spelling follows `docs/ENUMS.md`; the emitter copies member
names verbatim and explicit values where `CEnum.Values` has them.)

### 5.4 Required `c_parser.go` improvements (Phase 1 sub-tasks)

1. `parseDefine`: capture simple object-like defines — integer/float/string
   literals and parenthesised literals — into `CDefine` (today only
   `CLITERAL` values survive, `c_parser.go:742`). Function-like macros stay
   unparsed → emitted as `? TODO macro` comments (§8 constants rule).
2. `parseEnumValue`: evaluate `1 << 4`, `-1`, `OTHER_MEMBER`, `'a'` via a
   tiny constant folder; unresolvable → comment with the raw text.
3. Record `isVariadic` on `CFunction` (`...` in params) — currently the
   `...` token becomes a phantom parameter via `parseParameters`
   (`c_parser.go:682`). Doc mode prints `...` faithfully either way, but
   the checker-facing info should be honest.
4. Preserve parameter names where present (`parseParameters` does; unnamed
   params get `arg0`, `arg1`, … in the emitter, never in the struct).

### 5.5 Tests (Phase 1)

- Golden files: `example_header.h`, a callbacks header (reuse fixtures from
  `pkg/c_parser_test.go`), `raylib.h` if present in `repos/` (doc-mode
  smoke: output tokenizes, lints clean, contains `InitWindow`).
- Round-trip property: emitted text → `ParseLintWithPath` → zero *errors*
  (warnings allowed only where the report says TODO).
- Determinism: run twice, byte-identical (catches map-order bugs).

---

## 6. Phase 2 design: `.c` body conversion

### 6.1 Parser choice

| Approach | Preprocessor | Types | Comments | Dependency | Verdict |
|---|---|---|---|---|---|
| **clang AST JSON subprocess** (`clang -Xclang -ast-dump=json -fsyntax-only`) | full; macros expanded; `-D`/`-I` native | resolved (`qualType` on every node) | lost | `clang` on PATH | **Recommended.** Ahoy already shells out to tcc/gcc/clang to build anything; the converter errors clearly if clang is absent. Verified working on this machine (clang 18) against a probe file with structs, globals, `goto`. |
| libclang via cgo | full | resolved | available | cgo + libclang dev libs on every platform | Reject for v1: breaks the standalone cross-compiled `ahoy-bin` (Windows releases don't even bundle tcc). Revisit only if subprocess perf hurts. |
| tree-sitter-c (vendored grammar) | none — macros/`#ifdef` opaque | syntax only, no resolution | preserved | vendored `parser.c` (precedent: `tree-sitter-ahoy`) | Phase 4 fallback/comment-faithful mode. Type resolution would have to be reinvented — that's the hard half of a C front end. |
| Extend `pkg/c_parser.go` | none | partial | per-line only | none | Header declarations only (§1.1). Its own tests show bodies poison declarations; do not extend. |
| `gcc -fdump-tree-*` | full | yes | lost | gcc only | Reject: dump formats are unstable/internal. |

Process details: stream the JSON with `encoding/json.Decoder` (ASTs are
large); keep only decls whose spelling location file == the input file
(expansion-location filter — implicit decls and system-header decls are
skipped via `isImplicit` + file match); recover original name/type text
from `qualType` strings and `loc`/`range` offsets when the tree shape is
ambiguous. On clang failure, surface clang's own diagnostics verbatim
(they are already `file:line:col:` shaped).

### 6.2 Node mapping (clang kind → Ahoy)

| C construct | Ahoy emission | Notes |
|---|---|---|
| `FunctionDecl` | `@ name |p: T, …| Ret do … $` | `void` → omit or `void`; multi… n/a in C. `static` → file-`private` marker candidate (§11 spike). |
| `CompoundStmt` | block closed by `$` | indentation by formatter pass. |
| `IfStmt` | `if C then … else … $` / `guard` when body is a diverging early-exit pattern | guard requires checker rule (else must diverge) — converter only uses it for the canonical `if (!C) return …;` shape. |
| `WhileStmt` | `loop while C do … $` | — |
| `DoStmt` | body once, then `loop while C do body $` — **body duplicated** or reject in strict | Ahoy has no do-while; duplication is honest but ugly — report it. |
| `ForStmt` canonical (`i=0; i<n; i++`) | `loop i:0 to n do` | zero-step/inverted bounds → `loop while` fallback. |
| `ForStmt` general | init; `loop while C do …; inc` | — |
| `SwitchStmt`/`CaseStmt` | `switch x:` / `on v:` / `_:` | **fallthrough: duplicate the fallen-through body into the next case** (report) or stub+TODO. Range cases exist in Ahoy (`on 1 to 5:`). |
| `ReturnStmt` | `return expr` | arena promotion is codegen's job (§7) — converter emits the plain spelling. |
| `DeclStmt` (`int x;`, `int x = 5;`) | `x: T = init` — C uninitialized ⇒ `x: T = 0` (or type zero) | **semantic-change warning**: Ahoy locals must be initialized; zero-init can mask C bugs that relied on garbage — report every synthesized zero. |
| Binary `==` `!=` | `is` / `is not` | string comparison: Ahoy `is` on strings is by-value (`strcmp` semantics) — matches C `strcmp(a,b)==0` only when the converter recognizes that idiom; raw `char* == char*` pointer compares stay pointer compares via `is null`-style rules — spike. |
| Binary `&&` `‖` | `and` / `or` | short-circuit preserved by codegen. |
| Binary `^` (C XOR) | `~` | **Ahoy `~` is XOR** (README Operators). |
| Binary `&` `|` `<<` `>>` | same symbols | `|` in expression position is fine (signature pipes are in `\|…\|` position). |
| Unary `!` (logical) | `not` | **Ahoy `!` is bitwise NOT.** |
| Unary `~` (C bitwise-not) | `!` | inverse of the above — the converter's most dangerous silent bug; unit-test both directions. |
| Unary `*` / `&` | `^x` / `&x` | deref of possibly-null warns in Ahoy (§4.5 narrowing) — converter preserves C's (lack of) checks; report derefs of unguarded pointers. |
| `++`/`--` pre/post | `x += 1` (prefix value = new; postfix needs a temp) | postfix-in-expression → hoisted temp (call-hoisting rule, §1.5). |
| CompoundAssign `+=` etc. | `+=` (exists) / temp-rewrite for others | verified tokens exist for `+=`/`-=`. |
| Ternary `?:` | `c ?? a : b` | — |
| Casts | `int(x)`, `float(x)`, `char(x)`, `string(x)`… per target type | pointer→int ⇒ `intptr_t(x)`. Implicit casts from clang's `ImplicitCastExpr` are mostly dropped (Ahoy infers); explicit `CStyleCastExpr` always emitted. |
| `CallExpr` | `f(args)` — **nested calls hoisted**: `__t1: f(…)` then `g(__t1)` | Ahoy forbids call-as-argument. All call sites get this treatment uniformly (simpler than only-nested). |
| `MemberExpr` `.` and `->` | `.` | Ahoy auto-derefs pointer-to-struct members. |
| `ArraySubscriptExpr` on `array[T]`/buffer | `xs[i]` (bounds-checked) | on raw pointers: `ptr_u8_at(p, i)` family when element type ∈ {u8,i32,f32} (`pkg/builtins.go` ptr_* builtins), else `^(p + i)` conservative rewrite + warning. |
| Pointer arithmetic `p + n`, `p - q` | `p + n` on `intptr_t` locals; warn | invalid on Ahoy arrays/strings — converter only emits where the *C type* is a raw pointer. |
| `InitListExpr` | array literal `[…]` / `Type{field: …}` by target type | positional struct init → named fields in declaration order; designated init maps directly; missing fields get zeros + warning (C zero-fills; Ahoy requires fields or defaults). |
| String/char/int literals | re-encoded literals | clang gives decoded value + type; emitter re-escapes. Char literal `'a'` → Ahoy `'a'` (`NODE_CHAR`). |
| `sizeof(T)`/`sizeof x` | **blocked on Phase 0 spike** (§11): either new `sizeof` builtin (preferred) or known-type literal sizes | pervasive in allocation code; do not guess silently. |
| `NULL` | `null` | — |
| `GotoStmt`/`LabelStmt` | §6.3 | — |
| `BreakStmt`/`ContinueStmt` | `halt` / `next` | `halt` inside switch breaks the switch in Ahoy — CAREFUL: C `break` in switch ≠ C `break` in loop; clang context distinguishes, emitter must track enclosing switch-vs-loop. |
| VLAs, `alloca`, bitfields, unions, `_Atomic`, `setjmp` | report + `? TODO` stub | Phase 3+. `alloca` → §7.3 frame-arena spelling candidate. |

### 6.3 The `goto` problem (design, not hand-wave)

Ahoy has no `goto` (§1.4). C uses goto for three things:

1. **Forward cleanup** (`goto fail;` → frees + return): the dominant idiom.
   Transform: emit `guard`-style early returns where the cleanup is only
   frees, or hoist the frees to a `defer` when the pattern is
   "acquire…acquire… on any failure free everything acquired so far".
   `defer` in Ahoy runs at function exit — semantically the cleanup block.
   (Spike: `defer` of an `unsafe:` block — §11.) Anything the transformer
   cannot prove equivalent ⇒ strict-mode refusal, non-strict ⇒
   `? TODO goto fail (see foo.c:88)` + `halt`-structured approximation
   flagged in the report. **Never silently approximate.**
2. **Backward goto loops** (`again: … if (c) goto again;`): restructure to
   `loop while` when the label dominates a single back-edge; else report.
3. **Computed goto / labels as values**: unsupported, report only.

Phase 2 scope: case 1 for the single-label cleanup shape + case 2
single-back-edge; everything else reported. This is the long pole of the
schedule (§11) and the reason differential testing (§10) is non-negotiable.

### 6.4 Preprocessor reality

Clang expands macros, so `#define MAX 100` becomes literal `100`
everywhere (semantically right, names lost) and function-like macros become
expanded trees (semantically right, ugly). `#ifdef` folds to whichever
branch the `-D`/`-I` set selects — documented behavior, report notes the
define set used. Recovering macro *names* (re-substituting literals) is a
Phase 4 nicety (needs `-dD` dump + reverse mapping; ambiguous when two
macros share a value). Structs/globals from included headers are *not*
re-emitted — the generated file starts with the corresponding
`import "…h"` lines (grouped, de-duplicated), exactly as a human would
write it.

### 6.5 Globals and `main`

- File-scope C variables: Ahoy programs execute top-level statements
  (tests do `expected.push(…)` at top level; `memory_management_demo.ahoy`
  calls `main()` at top level), and generated C has file-scope storage for
  globals (`docs/PERSISTENT_STATE_AND_TOOLS.md`). Converter emits top-level
  `x: T = init` + warning — **pending Phase 0 spike** (mutable module
  globals vs `static` struct fields vs function-local `static` for
  file-private state; the concurrency checker tracks statics specially,
  README Tasks §). `const` globals → `NAME::T = …` constants.
- `int main(int argc, char **argv)` → `@ main || do` + `argc()`/`argv(i)`
  builtins (`pkg/builtins.go`); C `return n;` from main → `exit(n)` unless
  the spike finds Ahoy main-return-code support. `void main` (nonstandard)
  maps cleanly. Program header line: `program <sanitized-stem>` emitted
  only when the file defines `main` (library-shaped files omit it —
  spike-verified against the package loader's expectations).

---

## 7. Arena factoring (the core design)

### 7.1 Principle

**The converter emits source spellings; codegen owns classes.** Ahoy
already has exactly one decision point (`AllocationClass`,
`// Both the autofree emitter and any arena router must read this` —
`codegen.go:9908`) and one promotion rulebook (`MEMORY_OWNERSHIP.md`).
Converted code goes through the same checker, the same promotion, the same
`-arena-routing` flags at *its* compile time. The converter therefore
never emits raw `__ahoy_frame_arena` references and never decides
"arena" vs "owned" by fiat — it (a) preserves C allocation calls whose
ownership it cannot improve on, and (b) where it *can* prove a better
spelling, emits that spelling. Every arena decision is recorded in the
report (§4) with its reason.

### 7.2 Mapping table (`preserve` mode — the default)

| C operation | Emitted Ahoy | Class codegen assigns | Free site |
|---|---|---|---|
| `malloc(n)` | `p: intptr_t = malloc(n)` (cast per target type) | `Foreign`/`Owned` — call results are unknown-ownership, leak-safe, **not** autofreed | C's own `free` → `unsafe: free(p)` |
| `calloc(n, sz)` | `p: … = calloc(…)` via `import "stdlib.h"` pass-through | `Foreign` | same |
| `free(p)` | `unsafe: free(p)` | — (checker requires `unsafe`, Safety v1) | — |
| `realloc(p, n)` | malloc+`memcpy`+`unsafe: free(p)` sequence (converter-generated), or new `realloc` builtin if Phase 0 adds one | `Foreign` | the generated free |
| `strdup(s)` | `d: string = strdup(s)` (`import "string.h"`) | `Foreign` (string results from C calls: borrowed-unknown ⇒ leak-safe) | `unsafe: free(d)` |
| string literal | `"…"` | `Static` — never freed | none (dropped if C frees a literal — UB in C too; warn) |
| `p = malloc(…); …; return p;` | unchanged spelling | escaping ⇒ leak-sound (caller owns) | caller's `unsafe: free` |
| concat/`sprintf` into a fresh local buffer, used and dropped in-scope | Ahoy string ops (`+`, f-string) where the shape matches (§6.2), else preserved C calls | `Arena` under `-arena-routing=temps+`, else `Owned` autofreed | autofree / rewind — automatic |
| `alloca(n)` / VLA | `? TODO` stub in Phase 2; Phase 3: private-arena spelling (§7.3) | — | — |
| static/global array `static char buf[4096]` | Phase 2: report + `? TODO` (no u8 buffer lane yet — `SPEC_CORE.md` §5); int/float static arrays → `array[T]` is **wrong** (boxed, moves) — report, don't guess | — | — |

Why preserve-first is safe: every transformed allocation keeps C's exact
free topology (modulo `goto` restructuring, §6.3), wrapped in `unsafe:` so
the checker sees deliberate releases, and Ahoy-side innovations (autofree,
arena routing, promotion) only apply to values Ahoy itself creates.
Double-free risk = C's own double-free risk, no worse. Leak risk = C's own,
preserved faithfully (and visible to `-show_leaks`).

### 7.3 The spellings Ahoy *can* arena-route today

- **String temps** (f-string/concat/slice bound to non-escaping locals,
  print/comparison args): already routed by `-arena-routing=temps`
  (Phase 3 of watermark plan, shipped). Converter needs to do nothing —
  it just must not wrap them in preserved-`malloc` spellings when the C
  shape is recognizably a string build (`strdup` of a literal, `sprintf`
  into a fresh buffer). Phase 3 pattern-matches those (§7.5).
- **Primitive array literals**: routed under `locals`/`all`. Converter
  emits literals naturally from `InitListExpr`.
- **Explicit private arenas** (user-spellable today): 
  `h: int = arena_new(65536)` … `defer arena_destroy(h)` with
  `arena_alloc(h, n)` returns `intptr_t`. This is the Phase 3 `frame`
  mode vehicle for `alloca`/loop-local scratch: one private arena per
  *function* (created at entry, destroyed by `defer`), marks per loop
  iteration if the C shape is a loop-local scratch buffer. Ugly but
  source-legal with zero compiler changes. (`compiler_arena()` is the
  wrong tool — it's program-wide, reset between *compiles*.)
- **What does not exist yet:** a user spelling for the compiler's own
  frame arena (`__ahoy_frame_arena`). Phase 3 may add
  `frame_alloc(n) -> intptr_t` to `stdlib.go` + `pkg/builtins.go`
  (registry-agreement test enforces both) mapping to
  `ahoy_arena_alloc(__ahoy_frame_arena, n)`. Only add it if private-arena
  mode proves too ugly in practice — every new builtin is forever.

### 7.4 Hazards the converter must actively guard

1. **Freeing arena/static/foreign-mismatched pointers.** The emitted
   `unsafe: free(p)` is only legal if `p` is `Owned`/`Foreign`. Report
   flags: C `free` of a string literal address, of a `realloc` result's
   *old* pointer after reassign, of a member (`free(s->buf)` where `buf`
   was Ahoy-assigned — class follows the *value*, and Ahoy struct-field
   stores already `strdup`/dupe, §`MEMORY_OWNERSHIP` "struct-field
   stores duplicate retainable sources").
2. **Realloc-move aliasing.** C: `char *q = p; p = realloc(p, n); use(q);`
   is UAF in C too, but `use(p)` after *other* code cached `p` in a struct
   is legal only until the realloc. Converter warns on every `realloc`
   whose old pointer is reachable from a struct field/global/another live
   local (simple syntactic reachability; conservative).
3. **Escaping loop locals.** C `malloc` in a loop stored into an array:
   preserved spelling keeps it `Foreign` — fine. But if Phase 3's
   `owned`/`frame` modes rewrite it, the rewrite must pass the
   escape/promotion checklist (§7.6) or stay preserved. Default stays
   conservative.
4. **`free` in `defer`/cleanup position after `goto` restructure** — the
   restructured frees must dominate exactly the paths C's label did.
   Differential tests (§10) are the proof burden; the report lists every
   restructured function for human review.
5. **Threading.** C `pthread_*` calls pass through as Foreign calls
   (import the header); Ahoy tasks (`ahoy f()`) are *not* auto-substituted
   for `pthread_create` in v1 — different lifetime/ownership rules
   (jobs/task results must be `Owned`/copied, watermark §2.4). Report note.

### 7.5 `-from-c-arena` modes

| Mode | Behavior |
|---|---|
| `preserve` (Phase 2 default) | §7.2 table verbatim. Ahoy-native strings from converted code still benefit from whatever `-arena-routing` the *user* compiles with later — one less thing the converter decides. |
| `owned` (Phase 3) | Additionally: locals that C mallocs, frees exactly once on every path, never escapes (syntactic proof over the converted AST: no return/store-to-global/field/push/closure/FFI-retain of the pointer, single dominating free) lose the explicit `unsafe: free` and take a spelling codegen classifies `Owned` (autofreed). Failure to prove ⇒ preserve. This kills per-iteration leak noise in loops. |
| `frame` (Phase 3) | Additionally: `owned`-mode candidates that live entirely within one statement/loop-iteration (the classic scratch-buffer shape) use the private-arena spelling (§7.3). Loop-local scratch is the *only* `frame` target in v1 — mirroring the watermark plan's own "strings first, containers later" sequencing. `scene` mode: **not offered** — scene-arena routing of converted code needs the double-buffer/teardown discipline (`MEMORY_OWNERSHIP` Regions) that only the engine knows; document as future. |

All modes: unknown ⇒ preserve. The report's `arena` field per allocation
(`preserve(owned)frame`, with reason) is the audit trail.

### 7.6 Promotion checklist (converter's escape analysis must cover)

Mirror of `MEMORY_OWNERSHIP.md` "Escape sites" — if a pointer can reach
any of these, `owned`/`frame` rewrites are forbidden for it:

`return` · array `push`/`fill` · dict put · struct-field store · global
store · closure capture · jobs submit/result · retaining FFI call
(default: **all** C calls retain — `FFI_RETAIN_LIST.md` discipline) ·
hot-reload-persistent state. Args *borrow* by default (a callee storing a
parameter must dupe at its own funnel — already Ahoy's rule, and the
converter emits C-faithful code either way in `preserve` mode).

---

## 8. Type mapping (C → Ahoy), inverse of `mapType`

| C type | Ahoy | Notes |
|---|---|---|
| `void` | (omit) / `void` | params `(void)` → `\|\|` |
| `char` (signedness varies) | `char` | warn: Ahoy `char` is a byte; signedness is platform C semantics |
| `signed char`, `unsigned char` | `i8`, `u8` | fixed-width family maps 1:1 |
| `short` / `unsigned short` | `i16` / `u16` | |
| `int` | `int` | 32-bit on both target ABIs we ship — safe |
| `unsigned int`, `uint32_t` | `u32` | `uint32_t`→`u32` (checker accepts both spellings; prefer Ahoy-native) |
| `long`, `int64_t` | `i64` | ⚠ `long` is LP64 on Linux/macOS, LLP64 on Windows — warn, `-from-c-target` follow-up if needed |
| `unsigned long`, `size_t` | `u64` / `size_t` | keep `size_t` spelled `size_t` (checker-native) |
| `long long` / `unsigned long long` | `i64` / `u64` | |
| `float` | `f32` | Ahoy `float` is C `double` — the classic trap |
| `double` | `float` | |
| `long double`, `__int128` | — | report + `intptr_t` placeholder (strict: refuse) |
| `_Bool`, `bool` (stdbool) | `bool` | |
| `char *`, `const char *` | `string` | ownership = Foreign (unknown) — §7.2; `error` only from *converted Ahoy* fallible patterns, never from raw C |
| `void *` | `intptr_t` | opaque handle; declare this wide or pointers truncate (BUILTINS arena note) |
| `T *`, `T **` | `T*`, `T**` | recursive; `char **` → `array[string]`? **No** — C `char**` (argv-style) stays `char**`; converter never invents Ahoy containers for C pointers |
| `T[N]` (field) | `buffer[T]`?? — **Phase 2: report** | no fixed-array type; `array[T]` boxed layout differs from C. Structs with inline arrays emit fields as-is and the struct is flagged `? TODO fixed array` until a lane exists |
| `enum E` / typedef'd enum | `E` (Ahoy enum) | values: explicit where known (§5.4) |
| `struct S` / typedef `S` | `S` verbatim (case preserved: `Vector2`) | Ahoy structs are open (required-or-default fields); C zero-init ⇒ emitter adds `= 0`-style defaults per field **only in decls/full mode where the struct is defined by converted code** — never for imported C structs (§3 trap) |
| `union U` | — | report; Ahoy `sum` is tagged, *not* layout-compatible |
| bitfield `T x : N` | — | report; layout would lie |
| function-pointer typedef | `fn\|params\|->ret` alias via typedef name where named | `CFuncPtrTypedef` already captured |
| function returning struct by value | same struct name | supported (sum/struct returns exist) |
| `typedef` alias (scalar) | `alias Name: Base` | short/intptr aliases common in engines |
| `FILE *`, `DIR *`, handles | `intptr_t` (or typedef name if header names it) | never freed by Ahoy |
| variadic `…` | declaration-pass-through (doc mode prints it) | bodies: report |

Names are emitted **verbatim** (original C spelling/case) — converted call
sites stay identical to the originals, diffs stay readable, and the
checker's PascalCase accommodations don't come into play.

## 9. Emitter architecture

New files (compiler driver, `source/` is `package main`):

| File | Contents |
|---|---|
| `source/convert_c.go` | CLI wiring: flag handling, conflict checks, file IO, report writing, `main()` intercept. |
| `source/c2ahoy/clang.go` | clang subprocess, streaming JSON decode, file-filtering, IR types (`CFile`, `CFunc`, `CStmt`, `CExpr` — plain structs, *not* `ASTNode`). |
| `source/c2ahoy/emit.go` | IR → Ahoy text: type table (§8), statement/expr mapping (§6.2), arena modes (§7), hoisting, `goto` restructure. |
| `source/c2ahoy/report.go` | coverage report types/JSON. |
| `source/c2ahoy/*_test.go` | unit + golden tests (§10). |
| `pkg/c_parser.go` (edit) | §5.4 improvements only. |
| `source/main.go` (edit) | flag defs + intercept + `showHelp()` lines (Appendix A). |
| `source/stdlib.go` + `pkg/builtins.go` (maybe) | `sizeof` builtin *iff* Phase 0 spike says yes (registry-agreement test covers it). |

Emitter rules:

- Text builder (precedent: `GenerateStdlibAhoyFile`, `stdlib.go:790`),
  then **one** `FormatSourceWithOptions(DefaultFormatOptions())` pass
  unless `-from-c-no-format` (debug aid; include it — emitter bugs are
  10× easier to see unformatted).
- Provenance: every emitted function/struct gets `? from <file>:<line>`
  above it. Unsupported constructs emit `? TODO(<construct>) <file>:<line>`
  + a report entry — never silent skips.
- Determinism: sort by (file, line, name) everywhere; JSON report keys
  sorted; two runs ⇒ identical bytes (CI asserts).
- Self-check: tokenize+lint the emitted text; diagnostics become report
  warnings (or strict failures). This catches emitter bugs at conversion
  time instead of at the user's compile.
- `import` lines: gathered from `#include "…"`/`#include <…>` in the
  converted file (quoted → as-is; angle → `<…>` system form per
  `package.go:403` precedent), de-duplicated, emitted at top. Angle
  includes clang resolved are *not* copied wholesale (no `stdio.h`
  explosion) — only headers the file itself included, plus
  `stdlib.h`/`string.h` when the arena-preserve spellings need them.

Exit-early discipline: `return` from `main()` on success (like
`-gen_stdlib_docs`), `os.Exit(1)`/`(2)` on errors — no fallthrough into
package loading, build cache, or `InitBuildCache` side effects beyond
what's needed to write the report.

---

## 10. Testing strategy

1. **Golden unit tests** (`source/c2ahoy`): tiny C snippets → expected Ahoy
   text (formatted). One test per §6.2 row, esp. both `~`/`!` directions,
   nested-call hoisting, `halt`-in-switch vs loop.
2. **Header goldens** (Phase 1): `test/input/example_header.h`, callback
   typedefs (raylib-shaped), system-header snippet (`dirent.h`-like
   multi-line decls), enum-with-expressions.
3. **Differential tests** (the important ones): pairs
   `test/input/cconvert/<name>.c` + expected stdout. Test harness compiles
   the C original with gcc, converts with `-from-c`, compiles+runs the
   `.ahoy` (`-emit-c` → gcc, reusing the test exe-cache in
   `test/main_test.go`), asserts identical stdout/exit behavior.
   Fixtures graduate: arithmetic/loops → strings (`malloc`/`strdup`/
   `free` round-trips) → structs → switch → `goto fail` cleanup →
   realloc grow-pattern → recursion.
4. **Arena gates** for converted fixtures, mirroring existing suites:
   `-show_leaks` (ASan + poison) clean, `-arena-routing=all` clean,
   `tools/mem_check.sh`-style valgrind zero-lost on the fixtures that
   claim `owned` mode, loop-scratch high-water flat in `frame` mode.
5. **Lint cleanliness:** every fixture's *converted output* must lint
   clean under `TestLinting` rules at warn level (it's the repo's
   no-new-warnings discipline, `MEMORY_OWNERSHIP.md` Diagnostics) —
   converter warnings live in the report, not in lifted lints.
6. **Regression:** `go test ./...` in `pkg/`, `source/`, `test/`; Atoy
   mem check untouched (converter is additive; no codegen paths change
   except possibly the `sizeof` builtin under Phase 0's say-so).

---

## 11. Phased plan

### Phase 0 — Spike (½–1 day, gates everything)

Answer, with throwaway programs compiled by the *current* binary, and
record answers in an appendix to this file:

1. `malloc` result assigned to a typed local: what class does codegen give
   it? Does scope exit free it (double-free with `unsafe: free`) or leak
   it soundly? (Sets §7.2's spelling.)
2. `unsafe: free(p)` where `p` is `intptr_t` from `malloc`, and `free(null)`
   behavior.
3. `defer` + `unsafe:` composition — can a `defer` body hold an `unsafe`
   block? (Decides §6.3 cleanup transform.)
4. Top-level mutable globals in a program file; in an *imported* library
   file. Private (`private` marker) functions — spelling?
5. Ahoy struct named identically to an imported C struct: what C comes
   out? (Decides §5.2 doc-vs-decls safety.)
6. `sizeof` — confirm absence; decide builtin-vs-literals (§6.2).
7. Library file without `program …` line: imported cleanly?
8. String `is`-comparison on `char*` variables vs `strcmp` idiom.

**Exit:** every §6.2/§7.2 row marked verified-or-adjusted; no open
"probably works" items carried into Phase 1.

### Phase 1 — Header mode (est. 2–4 days)

- §5.4 `c_parser.go` upgrades (`parseDefine`, enum folder, variadic flag).
- `source/convert_c.go`: `-from-c`, `-from-c-out`, `-from-c-mode=doc|decls`,
  `-from-c-report`, `-from-c-strict`, `-I`; conflicts; `showHelp()` lines.
- Emitter for doc/decls modes (§5.2, §8 header subset), formatter pass,
  self-check lint.
- Tests §10.2 + §10.5. Docs: `docs/USAGE.md` CLI section + README CLI
  reference row.

**Exit:** `ahoy -f raylib.h -from-c` (where present) produces a lint-clean,
deterministic `.ahoy`; example_header golden passes; zero regressions.

### Phase 2 — Full bodies, preserve mode (est. 1–2 weeks)

- `c2ahoy/clang.go`: subprocess + streaming decode + IR.
- `c2ahoy/emit.go`: §6.2 mapping subset — all rows except unions,
  bitfields, VLAs, computed goto, `setjmp`; `goto` = §6.3 cases 1–2 only;
  `sizeof` per Phase 0 outcome.
- `-from-c-arena=preserve` spellings (§7.2); report v1.
- Differential harness (§10.3) with graduating fixtures.

**Exit:** fixture corpus (incl. one `goto fail` cleanup program and one
`realloc` grow-pattern program) converts, compiles, and matches the C
originals' behavior; `-show_leaks` clean on all of them.

### Phase 3 — Arena modes + hardening (est. 1 week)

- Escape analysis (§7.6) over converted IR; `-from-c-arena=owned`, then
  `=frame` (§7.5); private-arena spelling (§7.3).
- `goto` case-1 coverage widened from differential failures.
- `buffer[u8]`-lane dependency *iff* fixtures demand it (compiler change,
  own review — `SPEC_CORE.md` §5 tracks wider lanes as future work).
- Optional `frame_alloc` builtin (§7.3) only if private-arena output
  proves unusable in practice.

**Exit:** `owned` fixtures valgrind-zero-lost; `frame` fixtures show flat
high-water in loops; report arena reasons spot-checked by a human.

### Phase 4 — Nice-to-haves (unscheduled)

tree-sitter-c comment-faithful mode; macro-name recovery; directory
conversion (`-f dir/`); `-from-c-target` for `long` ABI; `scene` arena
mode; a `foreign` declaration syntax retiring the doc-mode compromise (§3);
libclang binding if subprocess overhead ever matters.

---

## 12. Risks and open questions

| # | Risk / question | Mitigation |
|---|---|---|
| R1 | `goto` restructuring is subtly wrong (worst case: wrong frees on an error path) | Phase 0 spike item 3; differential tests target error paths; strict mode default-off but report lists every restructure for review; `preserve` keeps free topology auditable |
| R2 | `~`/`!` swap (C XOR vs Ahoy XOR are different glyphs) | §6.2 unit tests both directions; golden files |
| R3 | Struct double-definition (§3) breaks user builds | doc-mode default; spike item 5; loud header warnings; never import+redeclare silently |
| R4 | Clang absent on user machines (Windows in particular) | clear error naming the dependency; Phase 4 tree-sitter fallback; header mode needs no clang at all |
| R5 | Ahoy struct *copy shares references* (`SPEC_CORE` §3.2) where C copies bytes — converted struct assignments alias string/array fields | emitter warning when assigning structs with pointer-typed fields; fixtures include the shape; `.dupe()` suggestions in report |
| R6 | `long` ABI (LP64 vs LLP64) | §8 warn; Phase 4 `-from-c-target` |
| R7 | Macro-heavy C (Linux-kernel style) converts to unreadable expanded trees | report macro-expansion density; Phase 4 name recovery; strict mode refuses past a threshold |
| R8 | Converter output drifts from formatter rules → `-format` churn | single formatter pass at emit time; golden tests pin formatted output |
| R9 | A second ownership system sneaks in (converter deciding classes codegen should) | §7.1 principle; code review checklist: every arena decision cites `MEMORY_OWNERSHIP` escape sites |
| R10 | Signedness of plain `char`, enum underlying type, `_Bool` packing in structs passed to C | ABI structs (dirent/stat-class) are never redeclared (§3/§8); report flags every struct-typed-by-value C API param in decls mode |

## 13. Alternatives considered

- **Do nothing (rely on `import "…h"`)**: correct for *using* C libraries —
  already shipped. Doesn't serve porting a C *implementation* to Ahoy,
  which is the actual ask.
- **External tool (Python/pycparser, c2go-style)**: pycparser needs a
  Python runtime and its own preprocessor handling; a Go library
  (`ParseCHeader` reuse) inside `ahoy-bin` matches how users already get
  `-emit-c`/`-format`. The clang subprocess gets a *real* preprocessor for
  free in both worlds.
- **tree-sitter-c first**: preserves comments/macros textually but has no
  type resolution — and types drive §8, half the mapping table. Better as
  the Phase 4 comment-faithful mode than the foundation.
- **Convert via C→typed-IR** (`internal/typedir`): the typed-IR pipeline
  starts from Ahoy ASTs; feeding converted code through it would skip the
  formatter/checker surface users actually read. Source text out is the
  product; IR is an implementation detail users never asked for.

---

## Appendix A — `--help` additions (draft)

```
  -from-c         Convert a C header/source file (-f) to .ahoy and exit
  -from-c-out <p> -from-c output path (default: input name with .ahoy; - = stdout)
  -from-c-mode <m> doc | decls | full (default: auto by extension)
  -from-c-arena <m> preserve | owned | frame (default preserve; .c only)
  -from-c-report <p>  Write JSON conversion report to path
  -from-c-strict    Fail on first unsupported C construct
  -I <dir>        Include path for -from-c (repeatable)
```

## Appendix B — Worked example (illustrative; Phase 0 spike pins the spellings)

C input:

```c
#include <stdlib.h>
#include <string.h>
typedef struct { int x; float y; } Point;
static int counter = 0;
int add(int a, int b) { return a + b; }
char *dup_or_null(const char *s) {
    char *p = (char *)malloc(strlen(s) + 1);
    if (!p) goto fail;
    strcpy(p, s);
    counter++;
    return p;
fail:
    return NULL;
}
```

Converted (`-from-c-arena=preserve`, to be spike-verified):

```ahoy
? GENERATED from probe.c by `ahoy -from-c` — do not edit; regenerate.
import "stdlib.h"
import "string.h"

struct Point:
    x: int = 0
    y: f32 = 0.0
$

? from probe.c:4   (file-private global — see §6.5)
counter: int = 0

? from probe.c:5
@ add |a:int, b:int| int do
    return a + b
$

? from probe.c:6 — goto fail restructured to guard (§6.3)
? arena: malloc preserved (Foreign; caller frees in unsafe) — report §7.2
@ dup_or_null |s:string| string do
    p: string = malloc(length(s) + 1)   ? spelling pending spike item 1
    guard p is not null else return null $
    strcpy(p, s)
    counter += 1
    return p
$
```

Note what the example demonstrates: `goto`→`guard`, `++`→`+= 1`,
`float`→`f32`, cast dropped where Ahoy infers, `NULL`→`null`, and the
allocation staying caller-owned exactly as in C. In `-from-c-arena=owned`
this allocation stays preserved (it escapes via `return` — §7.6 forbids
the rewrite), which is the arena system working as designed.

## Appendix C — Evidence index

| Claim | Where |
|---|---|
| Header parser + `CHeaderInfo` shape; `parseDefine` gap; enum literal limit; line-parser brittleness tests | `pkg/c_parser.go:91,729,960`; `pkg/parser.go:521ff`; `pkg/c_parser_test.go` |
| Exit-early modes; `-emit-c` stdout dance; conflict pattern; help text | `source/main.go:1704ff,1767ff,1788ff,1940ff,1993ff,2654ff,3840ff` |
| Text formatter; stdlib-docs emitter precedent | `pkg/formatter.go:95ff`; `source/stdlib.go:790` |
| `AllocationClass`, promotion, `unsafe` free rule, arena flags/defaults | `source/codegen.go:9908ff`; `docs/MEMORY_OWNERSHIP.md`; `docs/MEMORY_MODEL.md:117ff`; `source/main.go:1733ff` |
| Arena/malloc builtins + registry agreement | `docs/BUILTINS.md:250ff`; `pkg/builtins.go:58ff,120`; `source/stdlib.go` |
| `goto` rejected; operators (`~`=XOR, `!`=NOT, `??` ternary); call-as-arg ban; constants casing | `pkg/parser_statements.go:139`; `README.md` Operators/Functions; `docs/SPEC_CORE.md` |
| `mapType` type table | `source/codegen.go:19004ff` |
| clang AST JSON availability/behavior (local verification) | this machine: clang 18.1.3, `-Xclang -ast-dump=json` on probe C with typedef/struct/global/`goto` |
| Watermark sequencing (strings first, promotion before routing) | `docs/MEMORY_WATERMARK_PLAN.md` §3.4–3.5, §7 |

---

## Appendix D — Phase 0 spike results (2026-12-12, current binary)

Verified empirically with throwaway programs, not assumed:

| # | Question | Answer |
|---|---|---|
| 1 | `malloc` into `intptr_t` local + `unsafe: free(p)` | Works; **no double-free** at scope exit (autofree does not free it — Foreign class), valgrind-clean. §7.2 preserve spelling validated. |
| 2 | `defer unsafe: free(p)` | **Parse error** ("Unexpected token 'unsafe'"). Cleanup restructuring must use a helper function containing the `unsafe:` block (`defer cleanup(p)`), or guard/early-return restructuring. |
| 3 | `sizeof(x)` / `sizeof(int)` | **Not defined** (checker: "Function 'sizeof' is not defined"). Phase 2 needs a `sizeof` builtin or literal sizes — do not guess. |
| 4 | Top-level mutable globals | Work (`counter: int = 41` at file scope, mutated in `main`). |
| 5 | Ahoy struct redeclared over imported C struct | **Hard checker error** ("Redeclaration of struct 'Pt'"). Confirms §3/§5.2: decls-mode output must never be imported alongside the `.h` it mirrors. |
| 6 | Library file without `program …` | Imports and runs fine. |
| 7 | `free(0)` via `intptr_t = 0` | Fine. |
| 8 | String `is` comparison | By-value, as documented. |
| 9 | glue.h standalone compile | Needs engine-generated types (`AhoyJSON`, `Node*` structs) from a full engine program — converted decls are documentation/keyed to the import, not a standalone replacement. Exercise programs must import `core.ahoy`-shaped graphs (proven: valgrind-clean). |
| 10 | `read_json` result ownership (test-harness discovery) | Bound `json` values from tuple unpack are **not** autofreed (unknown-ownership call results leak soundly by design); `ahoy_json_free` is runtime-only, not checker-visible. Unrelated to glue; noted so future leak tests don't chase it. |

---

## Appendix E — Ahoy quirks found and fixed while implementing

Each of these blocked or corrupted converted code; all are fixed with
regression tests and all suites green:

1. **`sizeof` did not exist** — parser error on `sizeof(int)`. Added
   `sizeof(T)` / `sizeof(expr)` (unevaluated, `NODE_TYPE` child for types)
   to parser + checker + codegen (`pkg/parser_literals.go`,
   `pkg/checker.go`, `source/codegen.go`), registered in `pkg/builtins.go`.
   Test: `pkg/sizeof_test.go`.
2. **`defer unsafe: free(p)` was a parse error** — `parseDeferStatement`
   now accepts an `unsafe:` block. This is the C `goto fail` cleanup idiom
   in Ahoy form. Test: `pkg/sizeof_test.go` (same program).
3. **Statement-level call results were freed if string-typed** — including
   borrowed C returns aliasing arguments (`strcpy` dest, `strchr`,
   `getenv`): `free(__stmt_result_N)` corrupted the caller's buffer
   (double-free). Now only *known-owned* returns are freed
   (`isOwnedStringReturningCall`, the leak-safe default per
   `MEMORY_OWNERSHIP.md`); `strdup`/`strndup` registered known-owned.
   Test: `source/stmt_result_borrowed_test.go`; `tools/mem_check.sh` PASS.
4. **Pointer types in signatures truncated at `*`** —
   `parseComplexReturnType` never consumed pointer suffixes, so
   `|p:Node *|` broke the signature (also broke converted C signatures and
   the formatter's spaced `int *`). Now consumes suffixes; method
   receivers strip them back into the pointer-receiver flag.
   Test: `pkg/ptr_param_test.go` + contract suites.
5. **`tools/mem_check.sh` SIGPIPE race** — `gcc | head -5` killed gcc
   mid-link on warning-heavy programs (spurious FAILs). Script now logs
   gcc output to a file.
6. **C header parser**: literal `#define`s were dropped (only `CLITERAL`
   kept); enum expressions weren't folded; block-comment prose registered
   as phantom functions; variadic `...` became a phantom parameter;
   multi-word typedef bases dropped; typedefs carried no provenance.
   All fixed in `pkg/c_parser.go` (+ `pkg/c_parser_convert_test.go`).

Known remaining conversion limits (reported, not silent): `goto` beyond
the cleanup idiom, computed goto, bitfields/unions (layout), VLAs,
`setjmp`, function-like macros (expanded by clang), K&R definitions
(normalized by clang), variadic converted functions (fixed params only,
trailing args dropped at call sites), fixed-size array fields/globals,
designated initializers out of field order (positional fallback), and
impl-headers whose types only exist in generated C (glue.h: recovered-AST
conversion with per-decl documentation; 182 lint errors remain there,
mostly references to engine-only types).

7. **Pointer types in signatures truncated at `*`** + **keyword parameter
   names rejected** — `parseComplexReturnType` never consumed pointer
   suffixes, and the parameter parser rejected type-keyword/keyword
   names (`array`, `on`, `string`, ...). Both fixed in
   `pkg/parser_members.go` / `pkg/parser_declarations.go` (receivers
   strip the suffix back into their pointer flag). Tests:
   `pkg/ptr_param_test.go`, `pkg/foreign_test.go`.
8. **`scene_alloc`/`scene_calloc` did not exist** as user spellings for
   the scene arena — added as stdlib builtins (registry in
   `source/stdlib.go` + `pkg/builtins.go`, emission in
   `writeArenaStdlibHelpers`), enabling `-from-c-arena=scene`.
9. **No foreign declaration syntax** — added `@ name |params| ret extern`
   (signature only; codegen emits a prototype, checker skips the body).
   `-from-c-mode=foreign` emits these for whole headers; full mode emits
   them for prototype-only functions.
10. **Converter-side generic fixes**: include-guard-aware import
    scanning (glue.h imports were all hidden), quoted-include resolution
    filtering, `size_t` cast-name fallback to `int()`, LP64
    `unsigned long`→`size_t` canonicalization, char-buffer-as-string
    mapping with `byte_at`/`ptr_set_u8` element access, DeclRef fallback
    via decl-id map (recovered-AST refs), ternary shape rules
    (whole-parens, no lambda-shaped conditions).

11. **`<` comparisons misparsed as dict access** when the RHS is
    parenthesized and contains `>`: `row < (h >> 1)` broke (the
    primary-expression path defaulted to dict-access unless the next
    token was a literal/identifier). Fixed the default in
    `pkg/parser_literals.go`. Test: `pkg/parser_dict_lt_test.go`.
12. **Type aliases resolved asymmetrically** in
    `checkTypeCompatibility` (expected side only), so
    `x: u8 = aliasValue` failed while `x: Alias = u8Value` passed.
    Aliases now resolve both ways incl. pointer/array positions, and
    pointer-spaced spellings compare equal. Test:
    `pkg/alias_symmetry_test.go`.
13. **`array[T*]` unparseable spaced or tight, and the formatter
    rewrote it to `array[T * ]`** (binary-operator spacing inside the
    brackets). Parser collection-type branches now consume pointer
    suffixes on elements (all parse paths); formatter keeps `*`
    tight before `]`/`>`. Test: `pkg/array_ptr_type_test.go`.
14. **Casts in global initializers flagged as global-scope calls**;
    `validateNoGlobalFunctionCalls` now exempts cast names (builtin
    and alias), and the checker treats alias casts as conversions,
    not undefined functions.
15. **`unsafe:`/`defer` statements rejected inside switch arms**
    (arm dispatch lacked the cases). Test:
    `pkg/switch_unsafe_test.go`.
16. **Pointer <-> pointer-sized-int assignments rejected**, though
    call arguments already allowed them ("C interop relies on
    implicit casts"). `checkTypeCompatibility` now permits
    pointer <-> intptr_t/size_t/i64/u64 &c.
17. **Scalar C typedefs (`int16_t`, `uint8_t`, ...) misdetected as
    struct element types** in codegen cleanup/literal boxing because
    `cTypeDefinitions` registers stdint typedefs from imported
    headers: array literals of scalars were boxed as structs and
    scalar slots freed as pointers. `isScalarCTypeName` exclusion
    added at all struct-detection sites.
18. **Arena-routed array literals were also registered for heap
    freeing** (double ownership): cleanup `free()`d frame-arena
    memory. Registration now skips arena-routed literals.
19. **`&arr[i]` lowered to address-of-ternary** (not an lvalue):
    codegen now emits the slot address directly for simple and
    member/2D bases. Related: `&`-unary declarations were registered
    as owned allocations and freed at scope exit (interior-pointer
    free); address/deref unary ops are now excluded from that
    registration, and null assigned to `AhoyFn` fields lowers to
    `((AhoyFn){0, 0})`, as does fn-vs-null comparison.
20. **Cast-call elements vanished in struct-default array literals**
    (`generateDefaultValue` returned "" for NODE_CALL). Casts now
    generate `(ctype)(value)`.
21. **Converter-side (this session)**: typedef-of-typedef
    canonicalization (`uint32_t` aliases), decl-identity shadow
    mangling (`z__c1`) mirroring parser scope leaks (if/switch arms
    restore, loops don't, else-arms leak permanently), SCREAMING_SNAKE
    local renaming (Ahoy constants), switch-case const folding,
    subscript-member stores via temp pointer (copy-out/write-back
    for struct elements), deref-compound stores via new
    `ptr_i16/u16/u32/i64/u64/f64` lanes, foreign synthesis for
    called-but-undefined functions (excluding builtins, intrinsics,
    imported-header and already-declared names), SIMD-body stubs,
    anonymous nested structs synthesized as `parent_field` structs,
    `{0}` array-init expansion (clang omits InitListExpr inner),
    `sizeof(subscript)` -> element type, recovered-AST member-chain
    reconstruction from source offsets, relative `import` paths for
    `-I`-found quoted headers, conditional quoted includes that
    resolve, self-include skipping, fp types mapped to `fn|...|`,
    and callback-field call binding. Tests:
    `source/convert_tail_test.go`.
22. **Standard C library names** (`strlen`, `memcpy`, `fread`,
    `pow`, ...) are now checker-known passthroughs
    (`pkg/builtins.go`): the glibc headers don't yield their
    prototypes to the C header parser, and synthesizing foreign
    declarations for them collided with system prototypes in
    generated C.

23. **Library files compiled alone lost their globals**: top-level
    variables were emitted as locals inside the synthesized main()
    (collectGlobalVariables required an @ main), so functions
    referencing them failed C compilation. Codegen now promotes
    function-referenced top-level vars when no @ main exists
    (interleaved script semantics preserved for the rest), and
    hoistCallArguments no longer panics on a nil functionVars map
    after any function. Tests: `source/library_globals_test.go`.
24. **Nested collection types didn't parse in struct fields**
    (`array[array[T]]`): parseStructFieldType and both inline
    copies in parseStructDeclaration now recurse for nested
    array/dict elements. Codegen: &arr[i][j] slot addressing fixed
    (inner slot cast to AhoyArray*; named bases emit the row slot
    directly instead of the truncating (int) slot read), and
    checkedArrayElem derives the element type from the declared
    type when the per-function reset dropped the registration
    (global 2D arrays read through an (int) cast before).
    Test: `pkg/nested_array_field_test.go`, TestNested2DSlotAddress.
25. **Function-pointer typedefs**: `alias Name: fn|...|` now parses
    (parser), type aliases resolve in codegen mapType (collect pass
    before struct generation; fn alias fields are AhoyFn, not int),
    the checker resolves aliases for fn-typed variable calls, and
    codegen resolves them for indirect/member callback calls.
    Converter emits fn-typedef aliases instead of comments.
    Tests: TestAliasFnTypeParses, TestAliasFnTypeCalls.
26. **Do-while**: emitted as `loop while true` + trailing condition
    halt (body once; breaks stay inside a loop) unless the body has
    a continue at this level (duplication fallback, reported).
27. **Switch-level break**: Ahoy halt exits the enclosing LOOP, so
    C switch breaks are dropped when trailing and translated via a
    done-flag + guarded remainder otherwise; arm `terminated`
    detection now sees breaks nested in case bodies (return-ended
    arms still duplicate following bodies harmlessly). Loop bodies
    clear the flag. Test: TestConvertSwitchBreakDifferential.
28. **Char literals** emit decimal codepoints (Ahoy 'x' is a string;
    `*c - '0'` became `*c - "0"`). Switch cases already folded.
29. **Address-of-subscript on raw pointers** (`&p[i]`) emits base+index
    arithmetic, not &ptr_*_at(...) (not an lvalue); char* bases go
    through i64. Array-decay arithmetic: char-element arrays use
    byte math via i64(&arr[0]); struct-element arrays decay to
    &arr[i] (boxes are not contiguous).
30. **sizeof(array)** emits the computed byte count (dims x scalar
    size) instead of sizeof(AhoyArray*) = 8 (stbi__context buflen).
31. **++/-- generalized** to member/subscript/deref operands via
    temp capture + ptr_set lanes (previously dropped: get8 never
    advanced). Postfix on packed locals and packed fields too.
32. **char* arithmetic traps**: Ahoy string +/+= concatenates and
    string(...) cast-calls of expressions sprintf-format. All
    converter char* arithmetic/comparisons/differences/inc-dec/
    compound-assign now route through hoisted u8* temps; returns of
    char* buffers go through u8* temps to skip return-escape strdup
    (which truncates at NUL); string field stores route through u8*
    temps to skip store-promotion strdup (aliasing preserved:
    zout/zout_start). Checker now allows string<->byte-pointer
    (u8*/i8*) in all compatibility paths; print formats resolve
    aliases. Tests: TestConvertIncDecDecayDifferential, arith
    fixture (double-free guard: free() args are not temp-bridged).
33. **Slot-vs-packed arrays**: AhoyArray slots are intptr_t; C code
    that takes &arr[0] and reads/writes packed bytes diverges.
    Converter now packs const byte tables as string literals
    (octal escapes), decayed byte locals as malloc'd u8* buffers,
    and decayed lane-typed locals (int sizes[] etc.) as malloc'd
    element-pointer vars with ptr_set stores; byte/struct FIELDS
    whose &f[0] is taken are read/written through ptr lanes over
    &f[0] (1D only; 2D fields whose rows are addressed packed get
    ptr_set stores). Tests: TestConvertPackedLocalDifferential,
    stb differential (zbuild_huffman sizelist/sizes, huffman
    values/size/fast, dequant).
34. **Partial initializer lists**: clang puts elements in
    `array_filler` (not `inner`) for partial lists; the converter
    now parses that field, filters filler placeholders, and
    zero-pads to the declared count. Test: TestConvertArrayFillerDifferential
    (stbi__zdist_extra was silently all-zero before).
35. **Ternary laziness**: side-effecting branches (calls, ++/--)
    bind through a hoisted temp + if/else instead of hoisting both
    branch calls unconditionally (DQT consumed 3 bytes/element).
    Test: TestConvertTernaryLazyDifferential.
36. **memset(p, 0, sizeof(T))** on Ahoy structs rewrites to a
    defaults-applying reset (temp literal + per-field stores, or
    whole-value assign for &place) — the memset otherwise nulls
    every AhoyArray* field. Test: TestConvertMemsetResetDifferential.
37. **Pointer casts**: (int)ptr and (size_t)ptr route through i64
    (no 32-bit truncation; also when the member type spells void*
    through unnamed-struct recovery).
38. **&struct_array[i]** yields the slot VALUE (boxed element), not
    the slot address (codegen generateUnaryOp struct-elem case);
    nested struct literal defaults now fill missing fields from
    the nested struct's registered defaults (generateDefaultValue),
    fixing zhuffman tables inside zbuf. Test: TestStructArrayElemAddress.
39. **SIMD selection**: converter undefines SIMD target macros for
    clang (__SSE2__ etc.) so headers take scalar paths; remaining
    compile-time `return 1` availability predicates are forced
    false when SIMD bodies were stubbed (`simd-gate` report kind),
    and direct recursive functions are stubbed (`recursion` kind)
    instead of poisoning the whole file's compilation.
40. **Pre-existing test-suite breakage fixed**: loop `step N`
    syntax was removed by an earlier session without updating
    TestLoopStep (now `step:N`); the stale test/ahoy-bin had
    masked it. Suite uses ./ahoy-bin — rebuild before trusting it.

41. **Glue port adopted**: converter output is a starting point, not
    shippable Ahoy. The adopted port drops every C spelling
    (malloc/memcpy/strdup/size_t/u8* returns) for stdlib primitives
    (path_ends_with, fs_read_text + prefix cap/trim, from_code
    append, prefix backspace); two semantics improve deliberately
    (codepoint append/backspace vs C byte ops — identical for the
    ASCII atoy actually passes; read_quiet returns a fresh string
    instead of a shared static buffer). Files must carry
    `program ahoy_engine` to join directory-imported packages:
    headerless files are standalone and silently dropped by
    LoadPackageFromDirectory. Ahoy-emitted definitions are
    non-static, so glue.h declarations for ported functions had to
    go too (a static decl + non-static def is a linkage error);
    remaining C callers see codegen's forward declarations.
    String slice assignment (`x = x[0:n]`) does not parse
    ("cannot assign to a string slice") — use prefix(n).
42. **New stdlib builtin `str_hash`** (fs-style: pkg/builtins.go,
    source/stdlib.go, codegen header/dispatch/inferType/emission as
    `ahoy_std_str_hash`, stdlib_cache reference list + version bump,
    typedir hint + c11 stub, std namespace). The ahoy_std_ prefix
    matters: the obvious helper name ahoy_str_hash would collide
    with atoy's (now deleted) static.

43. **Raw C function pointers <-> function values**: assigning a raw
    pointer (dlsym/rlGetProcAddress result in intptr_t or a T* slot)
    into a function-typed slot now wraps it behind a per-signature
    adapter thunk whose env is a one-pointer heap box holding the raw
    pointer (`__ahoy_rawfn_box`), so calls keep the declared
    signature (a bare AhoyFn cast would shift arguments by the env
    slot) and the uniform free(env) rule stays sound for values
    arriving via returns/fields/copies. Named functions stored into
    pointer-sized slots emit the raw symbol address; function
    *variables* degrade to their .fn code pointer (thunk/adapter — a
    raw-signature call through it is the caller's hazard; closed in
    quirk 68 below). This
    closed glue.h full mode's last lint error (`finish =
    (void(*)(void))rlGetProcAddress(...)`). Checker allows
    fn<->ptr-sized both ways (`pkg/parser.go
    checkTypeCompatibility`); codegen wraps at decl/assign/field/
    return sites and emits raw addresses for named functions into
    ptr-sized destinations. Also fixed in passing: function-typed
    decl/assign/return of literal 0 emitted invalid C
    (`AhoyFn f = 0;`) — now `((AhoyFn){0, 0})`; fn-type checks now
    resolve aliases (alias-typed callback fields compare/store/call
    correctly); scalar-assignment fast path and string-return
    branches must not preempt the raw/addr forms (both regressed
    once each during the fix — dict_access_types double-free was
    the string-return preemption). Tests:
    TestRawFnPtrConversionsRun, TestConvertRawFnCastDifferential.

44. **GIF decode + progressive JPEG verified** (sixth session):
    `stbi__out_gif_code`'s prefix recursion rewrites to an
    explicit-stack loop (`emitPrefixRecursive`: single recursive call
    in `if (cond) F(args); <rest>` at body head after init-free decl
    prelude; shadows per referenced param, frames collected then run
    reversed, bare returns become `next`). Chained slot reads through
    unknown-elem bases emitted `(int)(intptr_t)` and truncated row
    pointers (`generateNodeAsIntPtr` context in chained access/
    assignment). Fixed-size array caps aligned to 8192 (fields were
    1024, globals 128: `codes[8192]` came out empty and segfaulted).
    2D byte fields decayed to pointers materialize packed copies at
    boundaries (pointer assignment, memcpy rewrite); their element
    stores stay slot stores. `scanPackedDecays` only marks
    body-local declarations (globals/params keep their mapped
    storage; marking globals emitted pointer arithmetic over array
    values). Codegen array-assignment derives elem type from the
    declared type like reads (global struct-array stores emitted
    `(intptr_t)(structValue)`). Locked by
    TestConvertStbImageDifferential (GIF transparent/tiny/interlaced
    + progressive/baseline JPEG fixtures embedded; single argv
    harness build), TestConvertPrefixRecursionDifferential,
    TestConvertSlot2DDecayDifferential. Known caveat: materialized
    packed copies are snapshots — writes through the field after
    materialization are not visible through the pointer (GIF's
    color_table is materialized after the writes that matter).

45. **Hostile-C battery** (sixth session): computed goto/labels-as-
    values, setjmp/longjmp, _Atomic/AtomicExpr, union punning and
    flexible-array-member accesses now STUB the whole function
    (honest zero + report) instead of emitting silently-wrong code.
    Backward-goto loops (`again: ... if (c) goto again;`) rewrite to
    `loop while true` + `next` + trailing `halt` (fallthrough exits).
    GNU statement expressions hoist their statements and bind the
    result (also what glibc's assert.h expands to — see 46). VLAs
    become malloc'd packed backing with the byte size captured in a
    temp for sizeof (size text comes from source: clang's JSON omits
    VariableArrayType sizes). alloca maps to malloc (leaks soundly).
    Unsigned bitfield stores mask to width (signed reported
    unmasked; layout still C-incompatible). Mutual recursion works
    unchanged (checker only forbids direct). Compiler-internal
    headers (stdarg/stddef/stdatomic/float/iso646) are not emitted
    as imports. scanPackedDecays only marks body-local declarations.
    Tests: TestConvertBackwardGotoDifferential,
    TestConvertStmtExprDifferential, TestConvertVLADifferential,
    TestConvertAllocaDifferential, TestConvertBitfieldDifferential,
    TestConvertMutualRecursionDifferential, TestConvertHostileStubs.
46. **glibc assert.h is a statement expression**: expanding it
    faithfully surfaces __assert_fail calls. Foreign synthesis must
    key off headers ACTUALLY emitted as imports (conditional angle
    includes are skipped), __assert_fail is a checker passthrough
    (pkg/builtins.go) whose codegen name must bypass the
    PascalCase fallback for unknown snake_case functions, and
    __func__ emits as "". (The stmt-expr hoist splice must collect
    lines locally: emitVarDeclInner resets c.hoist.)

47. **Loop-condition assignments + assert ownership chain** (sixth
    session): `while ((n = w - i) > 0)` conditions (calls,
    assignments, ++/-- alike) now re-evaluate via the in-body guard
    form — hoisting them once made stb's HDR RLE loop run past the
    scanline buffer. glibc's assert.h expands to a statement
    expression calling __assert_fail: foreign synthesis keys off
    headers actually emitted (conditional includes never become
    imports), __assert_fail is a checker passthrough whose codegen
    name bypasses the PascalCase fallback, __func__ emits as "".
    Ownership modeling aligned with emission: cast-call assignments
    are borrows in tracking; return classification traces locals
    bound from parameters (but not through fresh-producing methods
    like dup()); pointer-typed identifier returns are not Owned
    (funcReturnsOwnedString, decl override). Eager frees of
    overwritten bindings are suppressed inside loops when the new
    binding borrows (next iteration would free borrowed storage);
    straight-line eager frees stay. Format sweep: BMP/TGA/PPM/PGM/
    PSD/HDR/PNG(all color types + interlace + 16-bit)/JPEG(grey,
    CMYK, subsamplings, progressive) all checksum-exact.

48. **Punning unions + binary subdivision + deep chains** (sixth
    session, tt/qoi corpus): unions reducible to one scalar field
    plus byte views (qoi_rgba_t) emit scalar-only structs with lane
    accesses — whole-struct accesses stub. Binary-subdivision
    recursion (stb_truetype tessellators: two calls in the then-arm,
    leaf work in else, returns-only tail) rewrites to an explicit
    stack loop. Deep access chains (`ranges[i].f[j].v = x`) rewrite
    by recursive copy-out (emitDeepStore); the parser admits at most
    one subscript per assignment LHS. General-form for loops
    duplicate the increment before each `next` (Ahoy next skips the
    tail increment — the classic hang). Array parameters decay:
    signatures intptr_t, callers pass the bare slot-array pointer
    (sigOf now decays consistently; scanPackedDecays marks only 1D
    locals), chained reads through decayed params bind a typed row
    temp, and whole-array memsets reset per-element. Codegen:
    pointer-base subscript read/write and &p[i] are direct C
    indexing; member access on a deref object is parenthesized;
    deref of intptr_t vars casts through intptr_t*; float/f32 array
    literals and pushes box as heap doubles and chained reads
    dereference (all were raw-bits stores — pre-existing crashes);
    user struct typedefs are tagged with forward declarations for
    self-referential structs; array values assign into
    pointer-sized slots (checker). Formatter: a variable named
    `sum` no longer opens a block (sum-decl shape check).
    Verified end-to-end (checksum-exact vs C originals):
    stb_truetype (metrics + glyph bitmaps), qoi (encode+decode).
    Tests: TestConvertStbTrueTypeDifferential (skips without atoy),
    TestConvertArrayParamDecayDifferential,
    TestConvertDeepChainAssignDifferential,
    TestConvertForContinueDifferential,
    TestConvertWhileAssignCondDifferential,
    test/input/float_array_literals.ahoy,
    TestFormatSumVariableNotDeclaration.

49. **stb_image_write + varargs lowering + punned arithmetic**
    (seventh session, corpus): defined variadics and va_list-taking
    functions lower to `array[int]` parameters (VAArgExpr cursor
    reads, __builtin_va_start/end hooks, call sites collect extras
    into an array literal; non-int va_arg types stub). Function
    typedefs (`typedef void f(...)`) register as fn|...| aliases and
    pointer-to-typedef types collapse to the alias; named user
    functions bound/passed/returned into fn slots emit the AhoyFn
    reference thunk (codegen decl/assign/member/return/call-arg
    sites — previously bare symbols, invalid C). Pointer arithmetic
    on intptr_t-carried or differently-scaled pointers rescales by
    the C pointee size (via i64() when the emitted unit does not
    divide it): sbraw's `(int*)p - 2` header offsets. Assignment
    value emission at statement position no longer re-evaluates
    side-effecting subscripts (sbpush `a[sbn(a)++]` corrupted the
    heap); condition sites derive post-store text via
    assignValueText. `^=` expands with `~` (Ahoy XOR), finally.
    String-literal subscript folding and packed byte tables decode
    C escapes (was indexing the quoted spelling). Signed char*
    reads sign-extend via ptr_u8_at+i8 (was string byte_at, entropy
    estimates wrong). Tentative+definition globals merge into one
    declaration. Struct `{0}` container fields are omitted (Ahoy
    defaults; explicit 0 nulled AhoyArray* fields). &arrayField
    decays to &field[0]. Parser/tokenizer: scientific-notation
    literals (formatter keeps the exponent sign tight); sizeof(T**)
    drains POWER stars; bare `^expr` statements terminate in
    codegen. Verified end-to-end: stb_image_write PNG/TGA/BMP
    byte-identical to C originals (TestConvertStbImageWriteDifferential);
    regression fixtures for each class in convert_tail_test.go.

50. **Corpus batch: sinfl, stb_perlin, stb_rect_pack, dr_wav, qoa,
    par_shapes** (seventh session continued): defined variadics
    lower to `array[int]` (VAArgExpr cursor, call-site array
    literals); __builtin_clz/ctz/bswap/expect lower instead of
    stubbing; function/type name collisions rename the function
    (`_c`); named-enum members qualify (`Enum.MEMBER`), negative
    members become SCREAMING consts + enum casts (checker+codegen
    support added); function-local enums fold to int; wide string
    literals decode; string-literal subscripts decode C escapes
    (was indexing the quoted spelling); signed char* reads
    sign-extend via ptr_u8_at+i8; C struct copies deep-copy array
    fields (`.dupe()` for scalar elements — push loops die to arena
    loop rewinds); typedef-named numeric casts keep width
    (`(u64x)magic << 32`); cast-derefs `*(T*)p` read via lanes;
    callback-temp calls decay array args; `&arrayField` decays;
    struct-element stores mutate the box in place (address temp,
    not copy-out/write-back — box identity for &extra[0] aliases);
    anonymous TU-global structs synth-named (`var_t`); deref-member
    LHS binds a pointer temp; struct forward typedefs for all user
    structs (codegen); C-callback args cast to the header's
    parameter spelling (qsort comparators); named-user-fn wraps at
    call args gated to Ahoy-defined callees; pointer-valued return
    branch no longer shadows string-access strdup promotion
    (atoy editor crash: borrowed static string freed at caller
    scope exit — latent since session 6, exposed when
    heapArrayOwnsStrings registration stopped masking it).
    `printf`/`puts` join the checker passthrough list. Verified
    byte/value-exact vs C originals: sinfl decompress of an
    sdefl stream (sdefl itself blocked: state arrays exceed
    zero-fill caps), stb_perlin checksums, stb_rect_pack
    placements, dr_wav s16/u8 decode, qoa encode+decode,
    par_shapes mesh checksums (sphere/cylinder/torus/subdiv/
    plane/transformed). Tests: TestConvertSinflDifferential,
    TestConvertStbPerlinDifferential, TestConvertStbRectPackDifferential,
    TestConvertDrWavDifferential, TestConvertQoaDifferential,
    TestConvertParShapesDifferential + tail fixtures per class +
    test/input/return_borrowed_string.ahoy.

51. **Hostile-C round 2 + header-mode repairs** (seventh session
    continued): Duff's device, _Generic and GNU nested functions
    stub honestly with report entries (detection: case-label-in-
    loop-in-switch via innermost-switch loop-depth comparison;
    GenericSelectionExpr; undeclared-function references for nested
    decls absent from clang JSON). VLA parameters, out-of-order
    designated initializers (clang canonicalizes to field order —
    source-order pairing only for the array_filler form), compound
    literals and K&R definitions convert correctly. Header mode:
    one-line enums no longer overrun into following declarations
    (raylib's `typedef enum bool` poisoned 618 foreign decls);
    multi-name field declarations (`float m0, m1, ...`) parse per
    declarator; `__declspec`/`__attribute__` artifacts are filtered
    from foreign declarations; enums named with Ahoy type keywords
    document instead of declaring; reserved field names rename in
    header mode too; alias RHS tightens pointer stars. Ahoy
    parser: alias declarations drain pointer suffixes (scalar and
    array-element). Pointer-valued return branch no longer shadows
    string-access strdup promotion (direct + needTemp paths).
    Verified: determinism byte-identical (stb_image, glue.h),
    -from-c-strict exits 1 with the first skip named, arena modes
    owned/frame/scene decode PNG identically, raylib.h doc/decls/
    foreign lint-clean (0 errors), box2d.h doc lint-clean,
    tree-sitter mode smoke-tested. Tests:
    TestConvertHostile2Differential, TestConvertHostile2Stubs,
    TestConvertDeterminismAndStrict,
    TestConvertSwitchFallthroughDifferential,
    TestPointerAliasParses. Remaining known tails:
    sdefl state struct >8192-field cap, struct-array decay to C
    callees needing packed copy-back (qsort on slot arrays).
    PIC decode is covered in the stb_image differential.
52. meshoptimizer v0.22 scoped conversion (indexgenerator +
    vcacheoptimizer): atoy vendors declarations only, so the TU is
    vendored lowered (source/testdata/meshoptimizer_lowered.cpp via
    meshoptimizer_lower.py): allocator -> malloc/free, hasher
    methods -> free functions, hashLookup<T,Hash> and
    remapVertices<BlockSize> template clones, reference params ->
    pointers with explicit deref, StorageT operator-new definitions
    dropped. Converter gained the C++ surface that lowering exposes:
    CXXRecordDecl normalized to RecordDecl at indexing, TU-level
    extern "C" LinkageSpecDecl flattened (meshopt_Stream),
    CXXStaticCast/CXXFunctionalCast/CXXReinterpretCast/CXXConstCast
    treated as C casts (incl. static_cast<bool> assert conditions —
    emitCast bool emits the inner text, Ahoy has no bool() cast),
    CXXBoolLiteralExpr -> true/false, `return voidCall();` in void
    functions -> call + bare return, and globals initialized from
    operator functions skipped with a report entry. Differential
    (generateVertexRemap + optimizeVertexCache + remap checksums)
    exact vs pristine C++ — TestConvertMeshoptimizerDifferential.
    The remaining meshoptimizer files joined later: simplifier in
    quirk 54; quantization, analyzers, spatialorder, stripifier,
    overdraw, indexcodec, vertexcodec, clusterizer, vertexfilter
    and vfetchoptimizer in quirk 56 — the full v0.22 amalgam now
    converts lint-clean and passes one differential over the whole
    API surface.
53. Packed copy-back generalized + sdefl (eighth session):
    slot-array decay to callees expecting C layout now materializes
    a packed copy with copy-back for struct AND scalar elements,
    for C callees and for converted callees with typed T* params
    (intptr_t params keep the slot convention); memcpy/memmove/
    bsearch first-arg packing is suppressed in value position
    (result aliasing). Enabling fixes found by sdefl:
    codegen filled-array helpers route huge identical-element
    struct-default literals (converter field cap raised to 262144)
    around gcc's compound-literal blowup (17MB -> 69KB);
    mapType lacked size_t/ssize_t/ptrdiff_t (fell through to int —
    sizeof(size_t) was 4) and the checker's constantIntRange did
    the same; emitBinary wraps bare literals to a 32/64-bit
    operand's width (u32 * 2654435761 never wrapped);
    packed-decay locals zero-fill partial initializers via memset
    (malloc garbage leaked into sdefl_sort_sym's histogram);
    packed byte-local subscripts read via ptr_u8_at, not string
    byte_at (returned -1 past NULs — corrupt deflate streams).
    sdefl compresses byte-identical to C (clen 2826 on the 30K
    pattern) — TestConvertSdeflDifferential. Assignment decay
    (`T *d = slotArray`) is handled by slot-decay tracking
    (quirk 55).
54. meshoptimizer simplifier (eighth session): simplifier.cpp joins
    the lowered amalgam (185KB TU, 147 functions). Script lowering
    extends the established patterns: 5 hasher structs -> free
    functions + hashLookup2 clones, EdgeAdjacency::Edge hoisted and
    renamed, Collapse's bidi/error/errorui punning union -> the u32
    storage field plus memcpy bitcast helpers, quadricAdd/quadricError
    overloads renamed apart, fillCellRemap overload renamed,
    buildPositionRemap collision renamed, default-arg removal, and
    reference params AND local reference variables -> pointers with
    segment-scoped body rewrites (call sites pass addresses).
    Converter gained: CXXOperatorCallExpr operator= decoded to the
    assignment machinery (C++ spells `a[i] = v` on class types as a
    call — silently dropping it made pickEdgeCollapses return 0),
    CXXConstructExpr -> T{}/aggregate literal, bool->size_t casts
    via i64 (size_t() is not a checker-known cast), f32 ternary-arm
    float literals wrapped f32(...). simplify + simplifySloppy
    checksums bit-exact vs pristine C++ (2070/1550335 sloppy,
    1032/794914 simplify) — TestConvertMeshoptimizerDifferential.
    (The first divergence scare was a bug in the hand-written
    harness shuffle, not the library.)
55. Slot-decay pointer aliasing (eighth session): pointer variables
    decayed from slot arrays (`T *d = arr`, `d = other`, chained
    `e = d`) are tracked per decl (slotDecay map); element accesses
    substitute the array base at emitExpr (Member/Subscript chains,
    direct `d->f` as arr[0].f), emitAssignment LHS, `*d` / `*(d+i)`
    derefs, `d+i` arithmetic (via the existing &arr[i] decay), the
    packed-decay materializer (packs the aliased array), and
    intptr_t defined-callee args (bare shell). Writes, compound
    assigns, ++/--, and qsort through d land in the slot array.
    TestConvertSlotDecayDifferential. Cursor arithmetic on the
    variable itself (d++, ++d, d += n, d -= n, d = d + n, mid-array
    binds arr + n) keeps tracking via a runtime offset temp
    updated at every mutation site (quirk 64).
    TestConvertSlotDecayCursorDifferential.
56. meshoptimizer remaining files (ninth session): quantization,
    vcacheanalyzer, vfetchanalyzer, vfetchoptimizer, spatialorder,
    stripifier, overdrawanalyzer, overdrawoptimizer, indexcodec,
    vertexcodec, clusterizer and vertexfilter join the lowered
    amalgam (simple_lower + ref_to_ptr fixes in
    meshoptimizer_lower.py; expression-dimension arrays literalized
    in the script where the converter cannot know extents, e.g.
    cache[kCacheSize / kCacheLine] -> cache[2048]). The full TU
    converts lint-clean; the differential now pins the whole
    surface (quantize, analyzers, optimizeOverdraw, spatial sorts,
    stripify round-trip, both codecs, buildMeshlets, oct filter,
    vertex-fetch optimization). Converter/codegen fixes it forced
    are quirks 57-63. SIMD-vs-scalar note: pristine meshoptimizer
    dispatches its filters to SIMD builds (rsqrt approximation,
    round-to-nearest convert) whose boundary rounding differs from
    the scalar semantics the converter lowers — the repo
    differential compiles the orig side with
    MESHOPTIMIZER_NO_SIMD so both sides are scalar.
57. Multi-dimensional packed decay (ninth session): interior row
    pointers of ND slot arrays passed to C callees — meshopt_
    stripify's memmove(&buffer[i][0], &buffer[i+1][0], ...) wrote
    packed bytes across per-row slot allocations and corrupted the
    heap (double free at cleanup). tryPackedStructDecay now peels
    subscript chains to the root plus element offsets, flattens
    ND roots (dims from the root qualType, typedef-chased) into
    one packed temp with flat copy-in/copy-back loops (prefix
    row-temp chains for the one-subscript LHS rule), and shares
    ONE packed temp when several args of a call root at the same
    array (per-call packedCache; separate snapshots let the later
    copy-back clobber the earlier). hoistCall drains only its own
    postHoist suffix (a nested call in a later argument must not
    free an earlier arg's packed temp). Covers 2D/3D locals.
    globals (byte tables) and decayed params. Depth-1 interior
    decays (&arr[i], i != 0) deliberately keep the old slot-
    addressing behavior: codegen already yields the element
    address for struct arrays (qoa's &s->lms[chan]) and packing
    them broke live conversions; &arr[0] still packs whole-root.
    TestConvertPackedNDDecayDifferential.
58. Scalar-punning unions (FloatBits idiom): unions of same-size
    scalars (float f; unsigned ui;) emit only the first field as
    storage; other-field reads/writes/compound-ops/++/-- become
    ptr-lane bitcasts over &x.<storage>. First field must be the
    largest (mixed sizes OK); single-field unions too. C++ TU
    unions carry implicit self/method children the analyzer skips.
    Fixes meshopt_quantizeHalf/dequantizeHalf/quantizeFloat (were
    stubbed returning 0). Storage is the LARGEST field (quirk 66),
    so mixed-size unions work too. Local anonymous unions (optlog2/optexp2/
    decodeFilterExp idiom) are synth-named at indexing to
    single-field storage structs with by-location qual resolution;
    clang JSON omits unchanged loc lines, so indexing now backfills
    Loc.Line statefully (document order) — several resolvers key
    off line:col. TestConvertScalarPunUnionDifferential +
    TestConvertAnonUnionDifferential.
59. Deref stores through size_t-family pointees: `(*offset) = ...`
    on size_t* params (meshoptimizer FIFO offsets) fell through to
    a TODO line and never advanced. The deref-store branch gains a
    pointee-lane fallback (scalarPunLane over the pointee type),
    and emitIncDec handles (*p)++/++*p by lane read-modify-write,
    with pointer pointees (`(*data)++` VByte cursors) riding the
    i64 lane for write-back and ^base for the typed read — the
    increment was previously dropped silently, so indexcodec data
    bytes diverged at the second byte and decode read garbage.
    TestConvertDerefStoreDifferential + TestConvertVByteCursor-
    Differential.
60. Tree recursion rewrites (kdtreeBuild/kdtreeNearest): two new
    explicit-stack shapes beyond prefix/subdivision. Head-result
    (call1 result feeds the middle, call2 is the tail return):
    continuation frames save params + top-level prelude locals,
    guard returns deliver their value into the parent frame's
    result slot, tail calls reuse the frame. Void-walk (leaf/
    branch if, both calls in the else): stage frames with the
    conditional right push at stage 1; bare returns pop frames.
    Saved locals keep their emitted names/types (learned from the
    prelude emission itself; declaration lines become assignments,
    malloc inits via typed temps). TestConvertKdRecursion-
    Differential (tree layout + nearest search bit-exact).
61. Nested identical-default collapse in codegen: huge identical-
    row nested defaults (OverdrawBuffer float[256][256][2]) emitted
    ~54MB of compound-literal C (gcc took minutes and gigabytes).
    generateDefaultValue now routes identical-row subtrees over
    1024 nodes through ahoy_array_filled_clone: one small template
    row deep-cloned at runtime (fresh shells, float slots
    re-boxed since element assignment rewrites boxes in place),
    restricted to scalar-leaf subtrees (no object literals, no
    identifiers, no strings). Full meshoptimizer C: 54MB -> 2.9MB,
    gcc seconds. TestNestedIdenticalDefaultCloned.
62. ptr_u32_at returned signed int: lane values >= 2^31 read back
    negative (indexcodec restart markers 0xFFFFFFFF summed as -1).
    The stdlib lane now returns u32 (C unsigned int) in both the
    signature table and the generated helper.
63. C float literals keep float rounding: FloatingLiteral emission
    wraps C `float` literals in f32(...) and formats via float32
    round-trip. A bare Ahoy literal is a C double, so float
    expressions promoted to double and rounded differently at
    boundaries (oct decode off-by-one on 11 elements even after
    the wrap existed only in ternary arms). The wrap exposed a
    latent codegen bug: binary type promotion in inferType/
    getValueType recognized only float/double spellings, so
    expressions over f32 vars with f32() casts inferred int and
    array[f32] pushes stored raw truncated values into float
    slots (stb_truetype tessellation segfaulted in pop_float);
    both now promote f32/f64 operands to float.
64. Slot-decay cursor arithmetic (tenth session): pointer
    arithmetic on a slot-decay variable no longer drops tracking.
    Each tracked variable gets a runtime offset temp (declared at
    bind, reset on rebind, initialized from `arr + n` binds via
    trackSlotDecay's initOff, advanced by appended-after-store
    lines at +=/++/d=d+n sites; impure deltas evaluate once into
    a temp shared by the offset update and the store (rebind
    forms via a per-assignment exprTextOnce cache));
    accesses substitute arr[off + i] / arr[off].f / *(d+i) forms.
    Loop-carried cursors stay correct because the offset is a
    runtime variable, not a compile-time expression. Synthetic
    subscript nodes now carry the element qualType so deep-store
    temp typing sees the element type. Also fixed in passing: the
    (*p).f member-store branch bound the dereferenced VALUE as
    the temp (lost stores on a copy) instead of the pointer.
    TestConvertSlotDecayCursorDifferential.
65. Returned decayed pointers (tenth session): defined helpers
    whose every return is paramP / paramP+const / paramP-const are
    analyzed once (returnOffsetInfoFor, cached) and composed at
    call-site binds: `d = tail2(items)`, `e = samep(d)`,
    `g = firstp(items + 1)` all track with the composed offset
    (arg offset + return delta) initialized into the offset temp.
    decayBaseAndOffset unifies base+offset resolution for plain
    decays, cursor arithmetic, and calls. Mixed-result or
    non-const helpers stay untracked (degraded). Includes the
    (*p).f member-store fix from quirk 64's fallout (pointer temp
    binding in the deref branch; synthetic subscripts now carry
    element qualTypes). TestConvertSlotDecayReturnDifferential.
66. Mixed-size unions + anon-union params (tenth session):
    scalar-pun storage is the largest field (first wins ties), so
    `union { unsigned ui; double d; }` works: narrower-field
    accesses lane-bitcast over &x.<largest>, and aggregate inits
    for non-storage fields bitcast through a typed temp
    (scalarPunAggregateText, shared by emitInitList and the decl
    path). Anonymous-union parameters synth-name during indexing
    (scan moved into indexDecls so sigOf sees names) and resolve
    by nearest-preceding-col loc matching (qual locs point at the
    spec end, decl locs at the keyword); sigOf and emitFunction
    both map them to the synth struct. C anonymous types are
    distinct per declaration, so such params are callable only
    via casts — bodies/signatures convert regardless.
    TestConvertMixedAnonUnionDifferential.
67. Universal direct-recursion fallback (tenth session): the
    checker forbids only DIRECT self-calls (mutual recursion is
    legal), so any recursive shape the four explicit-stack
    rewrites reject now emits twice as a cross-calling pair
    (F calls F__rec for recursive calls; the appended helper
    calls back to F). Covers expression recursion (fib),
    nested self-calls as arguments (Ackermann), accumulator
    tree walks — no shape analysis needed beyond the existing
    hostile-construct stubs, which still run first. Self-call
    redirection lives in emitCallTop (recAlias); sig cloned for
    the helper name. TestConvertGeneralRecursionDifferential.
68. Fn-value raw-address identity (tenth session, closes quirk
    43's tail): function VARIABLES converted to raw pointers now
    resolve through a deferred __ahoy_fn_rawaddr helper emitted
    into closureDecls at final assembly (when every ref thunk and
    raw adapter is registered): named ref thunks map back to
    their symbols, raw adapters unwrap their env box, closures
    degrade to .fn as before. Wired at rawFnAddrTarget's variable
    case, the C-callback arg site (qsort comparators via fn vars
    previously received the env-shifted thunk), int/i64 cast
    calls, and binary `is` comparisons against ptr-sized operands.
    Converter side: cast callees `((intfn)p)(x)` are fn-valued
    (checked on the cast node before unwrapping) and bind at the
    cast type. TestConvertFnVarRawIdentityDifferential +
    TestRawFnPtrConversionsRun identity checks.
69. Decayed-array fp-param recognition (tenth session): params
    spelled `T (*)[dims]` / `T (&)[dims]` (meshoptimizer's
    findStripFirst/computeHistogram/computeBoundingSphere) are now
    recognized as decayed-array params (intptr_t shell convention,
    matching sigOf) instead of reported as degraded function
    pointers; sigOf agrees. Call-site resolution for defined
    intptr_t callees now maps `&arr[0]` to the whole shell and
    `&arr[i]` to the row shell (previously the slot address,
    which crashed readers) — gated on the callee param's raw
    qualType being a decayed-array shape (sigOf now records
    paramQuals), since plain void* intptr_t cursors (sdefl's
    uload32) keep genuine address semantics. Compound stores
    through `(*row)[i]` on float elements bind a typed row temp
    (decayedArrayElemType) at the deref-store site; the checker
    accepts ptr-sized -> array bindings (collectionTypeMatches
    mirror of the existing array -> ptr-sized rule) and codegen
    honors the declared temp type, so stores land in the row
    shell slots instead of inferring int. `*param` derefs of ND
    params now resolve at the deref site: `(*row)[i]` arithmetic
    and `(*p)[i].field` reads temp-bind a typed row (the param's
    shell value IS the pointed-to row), and `(*p).field` member
    reads substitute `p[0]` as the member base
    (TestConvertDerefNDParamDifferential). Decay-to-element-pointer
    bindings now resolve too: `T *r = *param` (and assignment form,
    `*param + k`) register slot-decay tracking with the param shell
    as base (decayBaseAndOffset's UnaryOperator case), so
    subscript/member accesses substitute typed temp binds of the
    shell and writes alias the caller's row; passing r to a typed
    T* callee materializes a packed copy (tryPackedStructDecay
    learned param roots + the `*param` arg shape). `*param` as a
    value emits the shell itself.
    TestConvertElemDecayDifferential. `&arr[0]`/whole-array decay
    to a subarray param now passes the first ROW shell when the
    parent is ND with dims[1:] == param dims and the callee uses
    the param exclusively by row convention (paramRowConvention:
    deref/decay uses only, no chained `p[i][j]` or row-decay
    `p[i]` reads); outer-convention and mixed callees keep the
    whole shell, and pointer-to-whole params (parent dims ==
    param dims) are unchanged.
    TestConvertSubarrayDecayCallDifferential. Packed decay now
    materializes in return position for outermost calls
    (`return callee(slotPtr)`): the return emits with
    suppressPacked off, binds the result to a temp, runs the
    copy-backs, then returns the temp — callee mutations land in
    the caller's slot array before the return.
    TestConvertReturnPackDifferential. Wrapped return expressions
    (`return f(d) + 1`, `* 2`, unary -, cast/paren wraps, packed
    calls in ternary conditions) bind the whole expression to a
    temp before copy-back (TestConvertReturnWrapDifferential).
    Packed decay also materializes in condition contexts
    (if/while/do-while/for conditions, ternary conditions,
    switch discriminants): emitCondPacked emits with
    materialization on, the condition binds to a temp, copy-backs
    run before the branch/loop body reads the mutated array
    (TestConvertCondPackDifferential). Mixed-convention callees
    (decayed param used by BOTH deref/decay and chained reads)
    are normalized to the outer shell: deref uses rewrite
    through row 0 (`*p` decay bindings base at param[0],
    `(*p)[i]` temp-binds and deref stores bind param[0]),
    whole/`&arr[0]` calls pass the whole shell, and `&arr[i]`
    calls pass a materialized suffix shell sharing rows
    (elements lane-nulled after the call so teardown does not
    double-free rows; intptr_t param bases temp-bind the typed
    outer array for `.length`, so forwarding `&pts[i]` through
    params works). TestConvertMixedConvDifferential.
    Flat reads/writes crossing rows (`((float *)p)[n]`,
    tracked `q[4]` past a row end) span rows via div/mod
    indices on the parent array (flatRewriteSubscript in
    subSlotDecayRoot, the emitExprTop cast-flat branch, and
    the emitAssignment cast-flat LHS rewrite); paramFlatUse
    (cast flats + tracked-row scalar reads that may cross the
    first row) disqualifies row-only normalization so the
    parent shell is available, while in-row const reads keep
    the row fast path.
    TestConvertReturnFlatReadDifferential. Impure flat
    indices bind once into a temp before the div/mod rewrite
    (single evaluation, counted in the fixture).
    TestConvertReturnFlatImpDifferential.
    Param provenance now includes variable offsets
    (`return a + i;`, any integer-typed operand -> mixed
    runtime delta) and ternary returns (`return f ? a : a+1;`,
    NULL branches via the mixed NULL guards), mirrored in the
    two-arg resolver; direct binds of plain-T* mixed callees
    measure deltas against the packed copy recorded per call
    (packedArgByCall). Parameter-mutation provenance
    (`a += i; return a;`, `a = a + 1; return a;`, `a++`):
    resolvers check the walk env before param identity and
    seed mutated params in assignment handling, so mutated
    deltas classify instead of stale delta 0.
    TestConvertReturnMutParamDifferential.
    Address-of-element returns
    (`return &a[i];`, `return &d->buf[i];`) carry base
    provenance plus index deltas in every resolver, and
    tracked-leaf `return &r[i];` packs the subscript base.
    TestConvertReturnAddrRetDifferential.
    Direct tracked-leaf returns
    (`return r;` / `return r + i;` / ternary over a decay-bound
    local) pack the leaf and return the slot spelling.
    TestConvertReturnVaroffDifferential. Tracked-leaf
    conditions (`if (f ? r : r + 1)`, comparisons,
    assignment-in-condition, loop guards) pack the leaf in
    emitCondPacked and rewrite value reads to the packed
    pointer (loop guards take the per-iteration guard form);
    ternary-decay binds track via a conditional offset node,
    and returnOffsetInfoFor's walk records assignments
    flow-insensitively (same-param merges go mixed, param
    changes drop provenance). Provenance resolvers also track
    ++/-- (prefix adjusts delta, postfix preserves it;
    statement-level adjustments update the walk env), and the
    cond-leaf substitution is NULL-guarded per occurrence so
    call-bound leaves that can hold NULL keep correct
    truthiness. TestConvertReturnCondLeafDifferential +
    TestConvertReturnIncCondDifferential. Value-context
    ternary binds over tracked leaves spell bare DeclRef
    branches as slot addresses (trackedBranchSpelling), and
    decay-param decl binds with offsets store the slot
    spelling instead of shell+off byte arithmetic, so stored
    values compare equal to &base[off+k] forms.
    TestConvertReturnTernValDifferential.
    Remaining limitations: in
    return/condition position, pointer-returning
    (aliasing) callees without param/member/two-arg provenance
    or independence stay un-packed all-or-nothing
    (returnPackUnsafe: defined pointer-returning callees without
    param provenance, member-alias provenance, or independence
    and C pointer-returners
    outside the arg0 table excluded for every arg); closures'
    .fn fallback (quirk 68) stays degraded. Lib arg0-returners
    pack too: libArg0ReturnInfo covers exact-delta
    (memcpy/memmove/memset/strcpy/strncpy/strcat/strncat) and
    runtime-delta (stpcpy/strchr/strrchr/strstr/strpbrk/memchr/
    strtok into arg0, bsearch into arg1) families — designated
    outermost calls pack all arguments, copy back, and return
    the slot-base spelling; caller tracking composes through
    relays via the offset resolvers.
    TestConvertReturnLibDifferential. strtok joins the
    runtime-delta family for its non-NULL form: tokens are
    recovered by packed pointer difference, NULL (no token) is
    preserved through return/condition substitution and
    caller-tracking clamps; designated calls now pack even for
    string-typed params (emitCallTop gate) with mixed result
    temps rebound through u8* (i64(stringVar) traps).
    NULL-continuation sequences are handled within one
    function and across functions: the first call's packed
    buffer is kept alive in TU globals (__c2a_strtok_buf/
    base/off, emitted when any body calls strtok; free
    stripped — superseded buffers leak on reset), continuation
    calls in ANY function sync slot<->buffer around the call
    and pass a genuine NULL, tokNext-style passthrough binds
    track through the synthetic TU base, and token vars track
    via packed-delta (value binds) or slot-delta
    (cond-designated binds) arithmetic. A new non-NULL first
    call resets the TU sequence (libc's single-cursor model);
    recursion-duplicated bodies decline TU sequences.
    TestConvertReturnStrtokDifferential +
    TestConvertReturnStrtokContDifferential +
    TestConvertReturnStrtokCrossFnDifferential.
    Exception: independent-return callees
    (returnIndependentOfParams: every return resolves to
    globals/statics, NULL, pointer-valued fields, or
    compositions never aliasing parameter storage) pack freely
    in return/condition position — copy-back + free cannot
    dangle a result that never pointed into the temp, and
    caller tracking composes through relays to the static base
    (returnStaticDecayBase). TestConvertReturnIndepDifferential
    (also pins array-decay return spelling `&gbuf[0]`).
    Static-base provenance now carries runtime offsets
    (`return gbuf + i;`, ternary-varying offsets, ++/--):
    callee-param references in the offset tree substitute the
    call's argument expressions at bind sites.
    TestConvertReturnGatDifferential.
    Member-alias callees pack too: every return resolving to
    the same inline-array field path of one parameter
    (`return d->buf;`, `return d->buf + 1;` — storage INSIDE
    the argument, unlike pointer-valued fields) is designated
    (returnMemberAliasInfoFor); the packed temp copies back and
    the slot spelling `&base[off].path[delta]` is returned, with
    caller writes through the result landing via deep-store
    copy-out. Packed struct temps are shallow copies, so their
    free keeps the plain C free (`free(i64(pk))`) — `free()` on
    the struct pointer would route to the pool Release fn and
    deep-free shared array fields.
    TestConvertReturnMemberDifferential. Variable leaf deltas
    (`return d->buf + i;`, ternary-varying deltas) classify
    mixed: designated calls recover the leaf index against the
    packed leaf-base address at slot stride (8), caller binds
    track through the member chain against the leaf-base
    spelling, and bare array-decay ternary branches spell
    `&x[0]` (decayBranchText) instead of the shell.
    TestConvertReturnMembVarDifferential. Direct calls on
    plain struct-pointer &arr[i]/tracked-pointer arguments
    track the same way (callee plain emission already returns
    a leaf slot address; packed &arr[0] args share the leaf
    array through the shallow copy).
    TestConvertReturnMembDirectDifferential. Member-rooted
    arguments (`bufAt(&box.node, i)`) resolve their element
    via memberArgElem (identity element for address-of-member
    chains; packed-field chains decline) in the exact compose,
    memberSlotSpelling fallback, and mixed tracking.
    TestConvertReturnMembRootDifferential. Relays through
    member-rooted arguments (`viaBufBox(box, i) { return
    bufAt(&box->node, i); }`) classify too: the member
    resolver handles address-of-field provenance and compose
    prepends the argument's field path.
    TestConvertReturnMembRelayDifferential.
    Param+const and mixed-delta callees also
    pack in condition position now: every aliasing call in an
    if/while/do-while/switch/ternary condition is designated
    (prepareCondSlots/applyCondSlots, per-call records), each
    packed result temp token-substituted by its slot spelling
    (runtime delta for mixed) with copy-backs sequenced before
    branch reads (TestConvertCondSlotDifferential +
    TestConvertCondMultiDifferential). Exception: param+const-returning
    callees (`return a`, `return a + 1`) now pack in return
    position — the packed result is discarded after copy-back
    and the slot-base spelling (`&base[off+delta]`, typed temp
    bind for param bases) is returned instead
    (slotReturnSpelling; returnOffsetInfoFor now composes
    through decay-bound locals and ident-style calls, and
    decayBaseAndOffset resolves `&arr[i]` bases (1D parent ->
    (arr, i); ND parent -> row node) and static-base returns so
    caller-side tracking lands writes in the array. The index
    must be pure for the generic decayBaseAndOffset path:
    tracking re-emits it into the offset temp while the generic
    store re-emits the RHS, so an impure index double-evaluated
    and drifted — that is what broke stb_image GIF LZW
    (`p = &g.codes[avail++]` incremented avail twice and bound
    the wrong slot). trackSlotDecay now handles impure indices
    with single evaluation: the index is evaluated once into
    the offset temp (declaration sites reuse the init emission's
    temp; assignment sites spell the store from the evaluated
    temp and sequence the offset init after the store). ND rows
    track the same way: element-pointer binds base at the row
    node evaluated at the temp; pointer-to-row binds base at
    the parent with the evaluated index as offset (substituted
    subscript levels retype by stripping one bracket level).
    TestConvertReturnPtrDifferential +
    TestConvertAddrIndexDecayDifferential. Mixed-delta callees
    (same param, conditional `arg`/`arg+const` returns) pack in
    return position with runtime-delta recovery:
    returnOffsetInfoFor reports them with mixed=true (exact
    composition sites gate on !mixed; the resolver propagates
    mixed provenance through relays), the designated outermost
    call packs its argument, the delta is computed from the
    packed pointer difference before copy-back frees the temp,
    and the slot-base spelling at base+off+delta is returned.
    Caller-side tracking (mixedCallInitOff in trackSlotDecay)
    recomputes the delta from the returned slot address
    ((result - &base[off]) / 8; assignment rebinds sequence the
    offset init after the store via pendingOffLine), so writes
    through the returned pointer land in the caller's array.
    Struct elements are excluded from dyn tracking (separately
    boxed addresses are not stride-uniform); their slot spelling
    is the shared box pointer, handled correctly untracked.
    TestConvertReturnMixedDifferential. Two-argument conditional
    returners (`if (f) return a; return b + 1;`) pack too:
    returnTwoArgInfoFor tracks provenance sets to exactly two
    params, including per-parameter mixed deltas (runtime delta
    recovered per parameter from the packed pointer difference,
    selection by packed-result range identity);
    designated return/condition calls pack both arguments, copy
    back each, and select the slot spelling accordingly. Caller
    binds track too (twoArgCallInitOff): the selected array is
    chosen at runtime by slot identity (exact equality, or
    slot-range membership for mixed A — sound because distinct
    shells are disjoint allocations and aliased shells give the
    same element index either branch) into a synthetic base
    temp declared post-store (trackSlotDecay postLines), with
    per-branch slot-difference offset arithmetic; cursor
    advance keeps working through the selected base. Struct
    elements decline (boxed). TestConvertReturnTwoArgDifferential
    + TestConvertReturnTwoMixDifferential +
    TestConvertTwoArgTrackDifferential.
    TestConvertDecayedArrayParamDifferential.
70. Static-local init-once (eleventh session): multi-line static
    local initializers (packed malloc+fill sequences, deep
    copies) emitted as body statements re-ran on every call,
    resetting the static. guardStaticInit wraps them: zero-init
    static decl + `static __c2a_init_<name>: bool` guard with
    the init sequence inside `if not <done>`. Single-line
    statics keep C's native once-initialization.
    TestConvertReturnPtrDifferential (viaIdentLocal).
71. ND struct-array initializer spelling (eleventh session):
    `array[array[Item]]` decls rejected nested-literal inference
    `array[array[struct:Item]]` (checker struct literals infer
    `struct:`-prefixed types at every depth; the 1D equivalence
    in checkTypeCompatibility only stripped a whole-string
    prefix). Fixed in the checker: stripStructTypePrefixes
    removes `struct:` at spelling head and after `[`/`,` inside
    collectionTypeMatches, and checkTypeCompatibility recurses
    into collections. Second layer: codegen's per-function
    reset of arrayElementTypes/array2DElementTypes wiped global
    registrations, so chained member reads on global ND struct
    arrays generated cast-less (`->data[i].key` on intptr_t);
    globals now re-derive element registrations from
    gen.variables after the reset.
    TestConvertNDStructArrayDifferential (local + global +
    zero-init); struct mixed-convention case restored to
    TestConvertMixedConvDifferential.
