# Typed IR backend

Ahoy now has a separate, experimental backend selected with `-typed-ir`:

```text
Ahoy source -> parser AST -> typed IR -> portable C11 -> TCC / GCC / Clang
```

The existing AST-to-C generator remains the default and is not modified by
this path. Unsupported typed-IR constructs fail explicitly; the compiler never
silently falls back to the legacy generator.

## CLI

```bash
# Compile and run through the typed-IR backend
ahoy -f program.ahoy -typed-ir -r

# Inspect the generated C
ahoy -f program.ahoy -typed-ir -emit-c -emit-c-out program.c

# Optimized release build
ahoy -f program.ahoy -typed-ir -release -r

# Second backend: emit textual LLVM IR and run it with clang
ahoy -f program.ahoy -typed-ir -typed-ir-backend=llvm-ir -r
```

`-typed-ir` can be combined with `-sea`, `-hotreload`, and `-coldreload`: all
three consume the typed backend's C11 translation unit. The `llvm-ir` backend
cannot use those modes because it emits no C. Very large C-import-heavy
programs (such as the full Atoy editor) may still exceed what the sea
compiler's C parser accepts; the default TCC/GCC path remains the reference.

It fully supports `-cache`: unchanged builds can reuse parsed
ASTs and validation, generated C, and successfully linked executables. Cache
keys include the backend, every source/header content hash, `-D` defines,
codegen flags, and compiler identity, so legacy and typed-IR artifacts cannot
be served to each other.

A second cache layer stores the lowered and optimized typed IR (`program.gob`)
under a key made only from source/header contents, defines, compiler identity
and an IR schema version. When codegen flags such as `-debug-info` or `-fast`
change but the sources do not, the generated-C cache misses while the IR cache
hits: the compiler skips parse/lint/lower/optimize and only re-emits C. On the
28-file Atoy editor this measured **305.7 ms** cold, **192.6 ms** with a reused
IR and re-emitted C, and **20.3 ms** on a full generated-C cache hit.

A third layer caches generated C **per translation unit** under
`genc-tu/<program>/<backend>/...`. Each `main_<slug>.c` is keyed by the content
fingerprint of its own source file, the generated header and shared codegen
inputs, so a one-file edit reuses every other file's generated body. The shared
`main.c` / `main.h` are keyed by all sources because they hold program-wide
runtime and declarations. Backend identity, cache versions and compiler
identity are part of every key, so typed and legacy units can never be mixed.
Set `AHOY_CODEGEN_TRACE=1` to see `tu cache: reused=... regenerated=...`.

For `-typed-ir -cache`, C emission is cached a fourth time **per function**:
`internal/typedir/emit_cache.go` keys each function's emitted body by its
source file content plus a hash of the program-wide preamble, and groups
entries by source file so a 3000-function program needs only a few dozen
cache-file reads. On the full editor this cut emission from **89.5 ms to 32.1 ms**
and allocations from 1.03 M to 118 k per build.

A fifth layer caches compiled **object files** (`object_cache.go`) when a C
compiler supporting `-c` is used (`-release` / `-debug-info`). Each translation
unit is keyed by its C content, compile flags, defines, compiler identity and
backend; an incremental rebuild recompiles only changed units and links the
cached objects. In a two-file probe, a one-line edit dropped C compilation from
**112 ms to 38 ms** (`object cache: reused=[main.c main_main.c] compiled=[main_helper.c]`).

## Optimization stage and pluggable backends

Between lowering and emission the pipeline runs `typedir.Optimize`: a
single-assignment local analysis (the SSA subset of the structured IR) feeds
conservative constant folding, scalar copy propagation, and dead-code
elimination. It never folds a trapping operation, never reorders evaluation,
and drops only pure expression statements and statically unreachable branches.
Generated C remains deterministic.

Emitters implement a small `Backend` interface (`Name`, `Emit`) over the same
lowered, optimized and verified `Program`:

- `c11` — the default portable C11 emitter.
- `llvm-ir` — textual LLVM IR for the scalar subset (integers, floats, bools,
  strings, locals, calls, branches, loops, switch, defer, tuple returns and
  short-circuit logic). Unsupported IR constructs fail with a source-positioned
  error. With `-r` the compiler emits `<program>.ll`, builds it with
  `clang -O0`, and runs it.
- `sea` — a native executable produced by importing `ahoy-sea-compiler` as a Go
  library. The typed-IR C11 translation unit is emitted in memory and compiled
  in-process by Sea's single-pass backend; no `.c` file or `ccompiler` subprocess
  is involved. This is opt-in (`-typed-ir -typed-ir-backend sea`), targets
  Linux/ELF, and currently requires self-contained programs: imported C headers
  fail with an explicit message instead of an opaque parser error. TCC remains
  the embedded default compiler for all other builds.
- `wasm` — a WebAssembly binary for the scalar subset (integers, floats, bools,
  locals, calls, branches, loops, defer and print). The compiler writes
  `<program>.wasm` plus a small Node runner providing the print imports; `-r`
  executes it with `node`. Crash locations mirror the C11 backend's
  `__ahoy_file` / `__ahoy_line` / `__ahoy_func`: each statement stores an index
  in the exported `__ahoy_loc` global and the exported `__ahoy_loc_table` data
  segment maps that index to file, line and function names, so a host trap can
  report `file:line in func`.

Adding another backend requires no lowering changes: implement `Backend` and
register its name in `internal/typedir/backend.go`.

## Why choose typed IR

- **Portable, strict C11 output:** no GNU statement expressions, `__typeof__`,
  empty initializers, or implicit function declarations.
- **A smaller, explicit backend boundary:** unsupported syntax fails with a
  source-positioned typed-IR error instead of silently changing meaning.
- **Predictable generated output:** switch-expression captures and support-type
  emission are deterministic, making generated C suitable for content-addressed
  build tools.
- **Whole-program evidence:** the complete 28-file Atoy editor compiles, links,
  and runs through typed IR with the same `DEMO_SHOT` output as legacy codegen.
- **Warm-build parity:** `-typed-ir -cache -r` reuses an unchanged executable,
  skipping the frontend and C compiler just like the default backend.

## IR shape

The first implementation is a **typed structured IR**, not SSA yet. Every
expression carries a canonical scalar type, and source syntax is normalized
into a small set of operations:

- literals and local variables,
- unary and binary operators,
- direct function calls,
- declarations and assignments,
- `return`,
- `if` / `elif` / `else`,
- `while`,
- integer `loop start to end`,
- `halt` / `next`.

This is intentionally smaller than the parser AST. It contains no pipes,
indentation, comment syntax, or source-level declaration variants. A future
SSA construction pass can consume the same typed operations without changing
the C11 backend interface.

## Supported language subset

The initial backend supports self-contained scalar programs:

- explicit scalar parameter and return types,
- `int`, fixed-width integers, `float`/`double`, `f32`/`f64`, `bool`, `char`,
  and `string`,
- local variables and reassignment,
- user function calls, `print`, and the `ahoy(...)` print alias,
- arithmetic, comparisons, equality, boolean operators, and integer bitwise
  operators,
- ternaries and short-circuit `and` / `or`,
- structured branches and loops,
- local `array[T]` values: literals, indexing for reads and writes,
  `.length()`, `.push()`, passing arrays to functions, and printing arrays
  with the same `[1, 2, 3]` / `["a", "b"]` format as the legacy backend,
- string concatenation with `+` and f-strings with interpolated values, using
  the legacy formats (`%f` with six decimals for floats, `1`/`0` for bools),
- `struct` declarations with scalar/array fields, `Name{field: value}`
  literals, field reads/writes, and chained paths such as `p.child.x = v`,
- `dict[K, V]` literals with keyed reads/writes, `d.length`, and printing in
  the legacy `{"a": 1, "b": 2}` insertion-ordered format. Missing keys print
  as an empty value while coercing to zero/empty string in expressions,
- `buffer[T]` (`buffer(n)` / `buffer_int(n)`) and `view[T]` (`xs.view(a, b)`)
  with indexed reads/writes, `len(...)` / `.length()`, and view writes that
  mutate the backing storage,
- array predicates `all`, `any`, `filter`, `count_if`, `find_index`, `find`,
- `loop item in container do ... $` over arrays, buffers, and views, and
  `loop key, value in dict do ... $` over dictionaries,
- `struct:soa` columns with `T.new()`, `T.push(...)`, `.length()`, and
  column reads/writes such as `ps.x[0] = 7`,
- C header imports: `import "header.h"` emits `#include`, calls to header
  functions use their C names directly, and `typedef struct` declarations are
  lowered to typed values with `T{}` construction and field reads/writes.
  Pointer-to-struct fields use `->` member access; C enum constants and
  `Outer.member` constants use their C spelling.
- Array `pop()` / `clear()` / `has()` / `grow()` (buffer), string
  `lower()` / `upper()` / `strip()` / `split()` / `byte_len()` /
  `byte_at()` / `utf8_len()` / `dupe()` / `insert_at()` / `replace()` /
  `prefix()` / `byte_slice()` / `delete_range()` / `contains()`, mixed
  string+numeric concatenation, partial object literals, and truthiness
  conditions (`if count then`) are supported.
- `when NAME then ... $ else ... $` blocks honor `-D` defines and lower their
  `else` branch when the name is absent; grouped declarations, `a, b := f()`
  and `a, b := x, y` tuples, and integer/string switch expressions are
  supported. Container fields of struct literals get fresh empty containers
  instead of NULL, matching legacy.
- Runtime diagnostics match the legacy backend: `assert cond` reports the
  Ahoy expression, `file:line in function` and (for simple comparisons) both
  operand values (`left:`/`right:`) through an Ahoy-native helper (no C
  `assert.h`); `dbg(expr)` returns its value and logs
  `file:line: expr = value` to stderr (silent with `-release`);
  `test_seed()` reads `AHOY_TEST_SEED`; and `-checked-arith` instruments
  `+ - * / %` on `int`/`i8..u64` through width-aware helpers that report the
  location and operands. Checked-arithmetic mode also stops the optimizer from
  folding integer arithmetic so constant overflow traps like the legacy
  backend, and assert comparisons keep their operands through optimization.
- The emitter defines `AHOY_MAIN_TU` before engine headers so their state
  globals and helper definitions are emitted, supplies stdlib shims
  (`fs_*`, `path_*`, `sb_*`, `clock_*`, `clamp`, `format`, ...), pool allocators
  (`ahoy_alloc_<Struct>`), and maps Ahoy builtins to their C names (e.g.
  `draw_circle` → `DrawCircle`). The full Atoy editor compiles, links and runs
  through `-typed-ir`; with `-D DEMO_SHOT` its output matches the legacy
  backend (`preview target 1100 x 640`, `editor closed after 40 frames`).
- Function values (`fn|...| -> ...`) are emitted as C11 function-pointer
  typedefs: `&function` references may be passed as arguments or stored in
  struct fields and called indirectly. Imported `job`/`pool` methods
  (`submit`, `wait`, `done`, `result`, `drain`, `count`) map to the
  `ahoy_jobs_*` runtime, and a minimal self-contained job runtime is emitted
  when used.
- C struct literals with designated field initializers are emitted as C11
  compound literals, including nested structs such as `Camera2D{offset: Vector2{...}}`.
- spawned tasks (`ahoy f(args)`), `ahoy_task_count()`, and `ahoy_wait(ms)`.
  typed IR emits a pthread queue that grows with the pending task count:
  void spawns run asynchronously, result spawns join before the value is read,
  nested joins exclude the joining worker's own task, and statements that touch
  a spawned task's root variables get an implicit join (legacy-style autojoin).
  Spawns touching the same root are serialized by a runtime token so concurrent
  read-modify-write tasks cannot lose updates.
  Root analysis is program-wide but resolved per call site: it follows
  variable aliases (`same = xs`), field paths (`holder.items`), heap aliases
  assigned through fields, aliases created by assignments inside callees, and
  function return aliases mapped to the actual argument at each call, so
  different calls to the same function do not merge
  their storage. Writes through an alias or field path join before reads of
  the same storage. Task counts, `ahoy_tasks()` group reports (outstanding
  tasks with names and spawn locations), bounded `ahoy_wait(ms)` with the
  legacy timeout/cancel fatal report, and the `sleep(ms)` builtin match the
  legacy backend.
- top-level globals and function-local `static` variables, with initializers
  evaluated once in source order before `main`,
- multiple return values: `|a:int| int, int` functions, `return x, y`, tuple
  assignment (`x, y = f(...)`), and discarded multi-value calls,
- `switch` with `on value:` / `_:` cases, `defer` statements, guard-style
  one-line `if ... then ... $`, and `x is a, b, c` comma sugar,
- `enum` declarations with zero-based members used as int constants
  (`Color.green`) and in comparisons,
- `sum` declarations with variant constructors (`Shape.Circle(2.5)`) lowered
  to tagged C11 structs; the `kind` tag and payload fields can be read,
- lambdas as array callbacks (`xs.map(x do x * 2)`, `xs.any(x do ...)`) and as
  function values (`f: fn|int|->int = (x:int) do x + 1`). Array-callback lambdas
  are inlined at the use site; stored function values use C11 function pointers,
- methods (`@ (p Point) sum || int do`) called as `p.sum()`, and
  polymorphic contract dispatch: a contract variable can hold different
  concrete implementations via `Greeter.from(value)` and dispatch the right
  method through a tag + payload union in strict C11.
- default parameter values and reordered named arguments (`f(c: 2, a: 1)`);
  missing required arguments and duplicate names fail explicitly.

Arrays are reference values: passing one to a function shares its storage, so
element writes are visible to the caller. Out-of-range accesses fail with a
`RUNTIME ERROR: Array bounds violation` report naming the index and valid
range. The C11 emitter generates one typed helper set per element type and uses
only standard C allocation and `realloc`.

Every emitted statement stores its Ahoy file, line, and enclosing function in
`__ahoy_file` / `__ahoy_line` / `__ahoy_func`, alongside `#line` mappings for
gdb/lldb. The generated signal handler reports the same crash format as the
legacy backend, including `Location: file.ahoy:LINE in function`.

For compatibility with the legacy generator, deferred statements run on the
first explicit `return` in a function (or at the function tail when there is
no explicit return). Other return paths intentionally do not re-run defers.

Legacy-parity behaviors that are intentionally not "improved":

- `print(view)` emits one integer, matching legacy's `%d` formatting of a view
  (the value itself is unspecified in both backends),
- iterating a buffer or view is rejected, matching the legacy generator's
  inability to emit valid C for those loops,
- goto/labels are rejected in checked builds with the same diagnostics; under
  `-no_semantics` both backends ignore them.

Unsupported typed-IR syntax fails with a source-positioned
`typed IR does not support ...` error.

## Performance and caching

The same Atoy-editor benchmark exercises both backends without parsing, linting,
or C compilation:

```bash
go test . -run '^$' \
  -bench '^BenchmarkGenerate(TypedIR)?CEditor$' -benchmem -benchtime=10x
```

Representative results on the development machine:

| backend | cold codegen / op | allocated / op | allocations / op |
|---|---:|---:|---:|
| legacy AST → C | 106.8 ms | 150.0 MB | 0.589 M |
| typed IR → C11 | 199.5 ms | 153.1 MB | 1.322 M |

Typed IR is not claimed to win every cold-codegen benchmark; its advantages are
strict portability, an explicit verified IR boundary, deterministic output, and
full Atoy-editor parity. On the full editor, final cold compile-to-binary runs
were about **748 ms** for typed IR versus **553 ms** for legacy. Warm builds
close the practical latency gap: a cold `-typed-ir -cache -emit-c` run took about
**0.43 s**, a generated-C cache hit **0.20 s**, and `-typed-ir -cache -r`
reported `Reused cached build (inputs unchanged)` while producing the same
editor output as a cold build.

The cold emitter uses one whole-IR analysis traversal for arrays, views, dicts,
function types, jobs, and spawned tasks. Per-emitter caches avoid repeatedly
quoting source locations, sanitizing identifiers, and spelling C types. Lowered
expressions are allocated in stable per-build chunks; a bounded output-buffer
hint and strict `%s`/`%d`/`%%` formatting fast path reduce allocation and
formatting overhead on large programs.

## C11 guarantees

The C11 emitter uses only ISO C11 constructs. In particular it does not emit:

- GNU statement expressions `({ ... })`,
- `__typeof__`,
- empty initializers `{}`,
- implicit function declarations.

Complex expressions are evaluated into explicitly typed temporaries. Argument
and operand preludes preserve left-to-right evaluation, and `and` / `or` /
ternaries preserve conditional evaluation without GNU extensions.

Tests compile emitted C with:

```bash
gcc -std=c11 -pedantic-errors -Wall -Wextra -Werror
```

The sample pipeline has also been compiled and run with Clang in strict C11
mode and with TCC.

## Adding a feature

1. Add the typed operation to `internal/typedir/ir.go`.
2. Lower the relevant AST nodes in `internal/typedir/lower.go`, including type
   checks and source positions.
3. Emit standard C in `internal/typedir/c11.go`; extend the single analysis
   traversal in `internal/typedir/analysis.go` if the feature introduces a new
   runtime support type.
4. Add a lowering test and an end-to-end strict-C11 compile/run test.
5. Keep unsupported syntax explicit until the full semantics are implemented.

The legacy generator remains available for the complete language while this
backend grows feature by feature.

## Incremental lowering measurement

The declaration skeleton is keyed by declaration-level AST facts plus defines.
A body-only edit hits it and skips **every** whole-program pre-scan:
interprocedural alias analysis, C header scanning, and the struct/contract/sum/
enum/global/function declaration passes. `TestPreScanSkeletonCache` asserts that
a cold build runs one full scan while a warm build and a one-file body edit run
zero, and that all declaration tables are restored with function bodies still
lowered.

The function-body cache reuses 1678 of 2008 bodies on a one-file edit. Cached
functions carry the program-level artifacts created while lowering their bodies
(lambdas, statics, switch-expression helpers, tuple temp numbering) and the
optimizer's `Optimized` marker, so warm builds skip both lowering and
optimization for unchanged functions.

Three avoidable costs were removed during measurement:

- the whole-program IR snapshot was rewritten on every edit with a key that the
  next edit could never load; it is now written only on cold builds;
- the lowering cache is flushed after optimization, so cached bodies are already
  optimized and `Optimize` skips them on subsequent builds;
- the per-function C emission cache directory was keyed by the *validation*
  fingerprint, which includes every source file. Every edit therefore started
  with an empty emission cache and re-emitted all ~2000 functions. The directory
  is now keyed only by inputs that can change a body's C without changing its
  source file or the shared preamble (`-D` defines and imported C headers);
  source contents are already part of `functionIRKey`. `TestEmitterContextFingerprintSkipsSourceContents`
  pins this distinction down;
- `functionLowerKey` re-read and SHA-256-hashed a source file for **every**
  function in it (~2000 reads per edit). The hash is now computed once per file
  per build with the existing `sourceFileHash` helper and passed to the key
  function, cutting another ~55 ms.

The emission cache also records how many program-wide `__ahoy_tN` temporaries a
function consumed and includes the counter's entry value in its key. Replaying
cached C at a different counter position changed only generated names but broke
byte-for-byte parity; `TestFunctionEmissionCacheTracksTempCounter` covers it.
Cold, warm and uncached builds now emit byte-identical C, verified by unit tests
and by comparing the 14.8 MB generated C for the 28-file editor, before and after
a one-file edit.

Measured codegen on the 28-file editor (one-file comment edits with a warmed
cache), through each change:

```text
before this work:                   479 / 493 / 492 ms
after save-skip:                    413 / 406 / 421 ms
after optimized-body caching:       388 / 404 / 399 ms
after emission-cache identity fix:  300 / 312 / 323 ms
after once-per-file hashing:        256 / 236 / 248 ms
caches disabled baseline:           418 / 390 / 397 ms
```

That is roughly a 50% reduction from the starting point, and the caches are now
clearly faster than disabling them. The remaining cost is dominated by parsing
and linting (~95 ms outside the codegen timer) and by the per-file lower-cache
group reads.

CI enforces the caching behaviour with `TestIncrementalCodegenBudget`: a
generated 12-file / 373-function fixture is built cold, edited with a one-line
comment change, then rebuilt. The test requires hundreds of lower- and
emit-cache hits, byte-identical C against a full uncached rebuild, and a
generous absolute time budget. It is self-contained, so unlike the
`atoy`-dependent `TestEditorCodegenBudget` it runs in CI.

## Performance gates

`go test ./source -run TestEditorCodegenBudget` enforces typed (600 ms) and
legacy (350 ms) editor codegen budgets; set `AHOY_SKIP_PERF_GUARD=1` to skip.

The full integration suite has a separate CI gate:

```bash
./scripts/check_full_suite_time.sh
# PASS full suite 47s (budget 120s)
```

It times `go test -count=1 ./...` in `ahoy/test` and fails if the suite fails
or exceeds the budget. The old `Go_Spawn_Strings_Test` flake came from the test
harness compiling spawned programs with TCC (no TLS) while the compiler uses
gcc; the harness now matches the compiler, so no retries are needed.
Override with `AHOY_FULL_SUITE_BUDGET_SECONDS` or skip with
`AHOY_SKIP_FULL_SUITE_GATE=1`.
