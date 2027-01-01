# Builtins: asking a collection, and the maths

Three families of builtins that were missing, all of which showed up in
hand-written code.

## The predicate builtins

They ask an array a question instead of a loop with a flag.

```
xs.any(predicate)         is there one that matches?
xs.all(predicate)         do all of them match?
xs.count_if(predicate)    how many match?
xs.find_index(predicate)  where is the first one that matches (-1 when none)?
xs.find(predicate)        the first one that matches
```

The predicate is a lambda, and the code is generated inline, so the lambda
is inlined into the loop rather than called through a function pointer.

```
items: array[Item] = []
items.push(Item{name: "sword", hp: 10, visible: true})
items.push(Item{name: "potion", hp: 1, visible: true})

? is there a visible one?
has_visible: bool = items.any(it: it.visible)

? how many have more than 2 hp?
strong: int = items.count_if(it: it.hp > 2)

? where is the potion?
i: int = items.find_index(it: it.name is "potion")
if i >= 0 then
	potion: Item = items[i]
$
```

They read the element with the same rules as an array access, so they work
on an array of structs and not only on an array of numbers.

Two things to know:

- `find` returns the zero value when nothing matches, which for an array
  of structs is a zeroed element. When the difference between "found" and
  "not found" matters, use `find_index`, which says -1.
- `any` on an empty array is false and `all` is true.

## The maths builtins

```
abs(-3.5)          3.5
min(3.0, 7.0)      3
max(3.0, 7.0)      7
clamp(15.0, 0.0, 10.0)   10
lerp(0.0, 10.0, 0.25)    2.5
sign(-4.0)         -1
floor(2.7)         2
ceil(2.1)          3
round(2.5)         3
sqrt(16.0)         4
pow(2.0, 10.0)     1024
hypot(3.0, 4.0)    5
mod(7.0, 3.0)      1
```

They return a float, so `abs(-5)` is 5.0; write `int(abs)x()` for an
integer.

Each one is a C function in the runtime, written only when the program
uses it: a program that never takes a square root does not carry the
square root.

## The geometry builtins

```
rect_contains(x, y, rx, ry, rw, rh)          is the point inside the rectangle
rect_intersects(ax, ay, aw, ah, bx, by, bw, bh)   do the rectangles overlap
```

They answer the questions that used to be four nested `if`s each. A
rectangle is a position and a size: `x`, `y` is the top left, `w`, `h` the
size.

## The buffer builtins

```
buffer(n)            zeroed buffer[f32] of length n (contiguous float32)
buffer_int(n)        zeroed buffer[int] of length n (contiguous int32)
grow(buf, n)         new buffer of the source's lane, length n, min(len, n) copied
```

A buffer is one flat allocation: no boxing, no per-element tags, every
index bounds-checked. The two lanes are distinct types — `buffer(n)`
into a `buffer[int]` is a compile error, not a silent float. Use the
int lane for counts, grids and lookup tables (exact past 2^24, where
float storage rounded); the float lane for positions and physics.

## The serialization builtins

```
to_bytes(buf)          image of a buffer: LE u32 count, u8 lane tag, then LE payload
from_bytes(bytes)      the buffer[f32] rebuilt, verified; empty when framing or lane fails
from_bytes_int(bytes)  the buffer[int] rebuilt, verified; empty when framing or lane fails
from_bytes_ok(bytes)   the framing verifier alone: length, count, tag, ranges
```

They load what `to_bytes` wrote and nothing else — each reader demands
its own lane tag, so a cross-lane load fails closed too. A short image, a
count that disagrees with the length, a bad lane tag, a non-int tag, an
out-of-range byte, or an absurd count fails closed: the readers yield an
empty buffer and `from_bytes_ok` is false. A corrupt or hostile file is
never a wild reference. The format is a same-platform save image (the
floats are the host's LE encoding), not portable interchange; `array`
and `string` payloads are the next framing, not this one.

## The trigonometry and clock builtins

```
sin(x) cos(x) tan(x)        sine, cosine, tangent (radians)
asin(x) acos(x)             arcsine, arccosine (radians, input clamped to [-1, 1])
atan(x) atan2(y, x)         arctangent; two-argument angle in radians (-pi to pi)
fmod(x, y)                  floating-point remainder (0 when y is 0, like mod)
ln(x)                       natural logarithm (0 when x is not positive)
exp(x)                       e raised to x
time_now()                  seconds since the program started (CPU time, monotonic)
```

`asin`/`acos` clamp out-of-range input instead of returning NaN, and
`atan2(0, 0)` answers 0 — the total-function style the maths builtins
already use. `time_now` reads libc `clock()`: it never goes backwards,
but it is CPU time, not wall time — the frame clock for games is still
the renderer's `frame_time`.

## The random builtins

```
rand()               the whole libc range
rand_range(lo, hi)   inclusive on both ends (raylib GetRandomValue semantics)
randi(lo, hi)        inclusive integer range, int bounds
randf(lo, hi)        float range [lo, hi], float bounds
```

Each thread has its own xorshift64* stream: the generated `main` seeds a
process seed from `time(NULL)` (and C `srand(x)` calls are routed to
`ahoy_srand(x)`), then each thread initializes its state from that seed plus
a per-thread id. `srand(x)` resets the seed and epoch, so a fixed seed gives
a repeatable sequence on the main thread; concurrent workers get independent
streams instead of sharing libc's process-global `rand()`. `shuffle` and
`pick` (and the string/float pick helpers) draw from the same per-thread
stream too. `AHOY_TLS` backs the state on gcc/clang/MSVC; tcc/sea use pthread
keys (or a lock-protected state on tcc-win).

## Debug, assertion and test builtins

```
assert cond          trap when cond is false; reports the Ahoy expression,
                     the location and (for simple comparisons) both operands
dbg(expr)            returns expr and writes "file:line: expr = value" to
                     stderr; compiled out in -release builds
test_seed()          the AHOY_TEST_SEED value for this run (0 when unset)
```

`dbg` is for development; use `print` for program output. `test_seed()`
is meaningful in `ahoy test` runs that declare `? seeds: N`; pair it with
`srand(test_seed())` when randomness must repeat. See `docs/TESTING.md`.

## The extended array builtins

```
xs.slice(lo, hi)        fresh array with elements [lo, hi), clamped
xs.index_of(v)          first index whose slot equals v, else -1 (slot
                        identity, like has; compare strings by value
                        with find_index(it: it is "x") instead)
xs.reduce(init, f)      left fold over int slots: f(acc, el), e.g.
                        xs.reduce(0, (acc:int, v:int) do acc + v)
xs.insert(i, v)         shift right and store (grows like push); same array
xs.join(sep)            concatenate the string slots with sep between
xs.append(v)            alias of push
xs.erase(i)             alias of remove
xs.size()               alias of length
xs.clear()              drop every element (length goes to 0; slots are
                        left for scope exit to reclaim — leak, never dangle)
xs.dupe()                shallow copy: new buffers, shared slots (the same
                        aliasing push already has)
```

`insert` and `clear` mutate in place and return the same array, like
`push`/`sort`/`reverse`/`shuffle`. Bind the result to a second name and
both names own one allocation (double-free at scope exit) — the checker
warns. Call them as statements, or rebind the same name:
`xs.push(4)`, `xs = xs.sort()`.

There is deliberately no `each`: a lambda body is a pure expression
(calls do not parse there), so `each` could only silently do nothing.
A missing name is a clean "no method" error instead of a C link error —
write a loop instead.

## Fallible builtins

`read_json(path)`, `os.open_file(path)` and `write_json(path, data)` use
the dedicated `error` type with `null` for ok — the `(T, error)` convention
every fallible function should follow. See `docs/ERROR_HANDLING.md`.

The JSON reader is bounded (64 MiB input, 64 nested containers), decodes
string escapes including `\uXXXX`, rejects trailing data and malformed
syntax, and returns the diagnostic through the error slot. `write_json`
serialises the complete tree with escaped keys/strings and returns `null` on
success; the old placeholder that returned "Not implemented yet" is gone.

## Command line

The generated C `main` has the normal signature, and copies its arguments
into process globals before any Ahoy code runs. Both bare and `os.*` forms
work from any function, not just `main`:

```
n: int = argc()          ? same as os.argc()
a: string = argv(0)      ? same as os.argv(0)
```

`argc()` is the number of arguments (including the program name) and
`argv(i)` is argument `i` as a **borrowed** string: it is never allocated
or freed by Ahoy, so do not `free` it or append to it in place. Out-of-range
indices and null slots yield `""`. This makes command-line tools (compilers,
linters, asset packers) possible without a C entry shim.

## Flags (Go-style CLI flags)

For command-line tools, declare flags, parse once, then read them by name.
The parse state lives in C helper state, so no mutable Ahoy global is
needed (which matters because spawned tasks cannot write globals):

```
flags.str("input", "", "input file")
flags.integer("count", 1, "how many")       ? `flags.int` is a type keyword
flags.boolean("verbose", false, "verbose")  ? `flags.bool` is a type keyword
flags.number("scale", 1.0, "scale")         ? `flags.float` is a type keyword
ok: bool = flags.parse()                    ? false on -h/--help or a bad flag
path: string = flags.get_str("input")
count: int = flags.get_int("count")
verbose: bool = flags.get_bool("verbose")
scale: float = flags.get_float("scale")
first: string = flags.arg(0)                ? first positional argument
rest: array[string] = flags.args()          ? all positional args (fresh)
help: string = flags.usage()                ? usage text (fresh)
```

Both `-name value` / `--name=value` and bare `-boolean_flag` forms work;
`--` ends flag parsing. `-h` / `--help` prints usage and returns false from
`flags.parse()` so the program decides whether to exit. Unknown flags and
missing/invalid values also return false and print a diagnostic. Getters
work with the bare names too (`flags_get_str`, `flags_parse`, ...).

`flags.get_str` and `flags.arg` are borrowed (do not free); `flags.args`
and `flags.usage` are fresh copies the caller owns. Call every declaration
before `flags.parse()` — a flag registered afterwards keeps its default.
Call `flags.parse()` explicitly when you care about the return value; the
getters and positional accessors parse automatically as a convenience.
The flag tables are thread-local where TLS exists; under tcc/sea `AHOY_TLS`
is empty and they are process-global, so parse and read flags on the main
thread (on gcc/clang workers also see an empty table, not the main one).

## Compiler arenas

For token/node trees and other compiler data, Ahoy exposes the same bump
allocator the language runtime uses for frame/scene temporaries, through
small integer handles:

```
h: int = compiler_arena()               ? program-wide arena, slot 0
h2: int = arena.new(1 << 20)             ? private arena with 1 MiB blocks
p: intptr_t = arena_alloc(h, 64)         ? 16-byte aligned bump allocation
ptr_set_i32(p, 0, 42)                    ? write it with the ptr_* builtins
m: int = arena.mark(h)                   ? scope-style position
arena_rewind(h, m)                       ? drop everything allocated since mark
arena_reset(h)                           ? drop everything at once
hw: int = arena.high_water(h)            ? peak live bytes, for diagnostics
arena.destroy(h2)                        ? private arena memory released
```

`arena_alloc`, `arena_calloc` and `arena_realloc` return `intptr_t`-sized
opaque pointers; declare the receiving local as `intptr_t` so it is not
narrowed to 32 bits. The `arena.*` namespace is a spelling alias for the
bare names (`arena.alloc` == `arena_alloc`, and so on). Each arena has a
fixed handle table, and a rewind consumes its mark so stale marks cannot
be replayed after a reset. `arena_destroy` never destroys slot 0 — the
compiler arena is meant to be reset between compiles and reused. The
handle and mark tables are thread-local, so each worker gets its own
compiler arena; do not pass a handle into a spawned task. Under tcc/sea
`AHOY_TLS` is empty, so those tables are process-global and main-thread-only
(concurrent arena calls would race).

Everything allocated in an arena dies in one `arena_reset` (or with the
private arena's `arena_destroy`), so a compiler can free an entire AST or
token stream without per-node bookkeeping or task-visible global state.

## Concurrency primitives

Opaque, manually freed handles (`i64` payloads; see the README's
"Synchronization primitives" section for semantics and examples):

- Mutex: `mutex_new()`, `mutex_lock(m)`, `mutex_unlock(m)`,
  `mutex_trylock(m) -> bool`, `mutex_free(m)`.
- Atomic (64-bit signed, mutex-backed): `atomic_new(initial)`, `atomic_load(a)`,
  `atomic_store(a, v)`, `atomic_add(a, v)`, `atomic_sub(a, v)`,
  `atomic_exchange(a, v) -> old`, `atomic_compare_exchange(a, expected, desired) -> bool`,
  `atomic_free(a)`.
- Channel (bounded ring, i64 only): `channel_new(capacity)`, `channel_send(c, v) -> bool`,
  `channel_try_send(c, v) -> bool`, `channel_recv(c) -> i64`, `channel_try_recv(c) -> bool`,
  `channel_last() -> i64`, `channel_len(c)`, `channel_is_closed(c)`, `channel_close(c)`,
  `channel_free(c)`.

## Runtime thread safety and hot reload

- **Slab pools**: `ahoy_alloc_*` / release guard each struct pool's free list
  and counters with a per-struct mutex; default field initializers run after
  unlocking so recursive defaults cannot deadlock.
- **Text builders (`sb_*`)**: handles are process-global and guarded by a
  mutex (leaf functions lock, so `sb_add_int`/`sb_add_float` do not
  recursively lock). `sb_text` returns the live buffer, so copy with
  `"" + sb_text(h)` when it must survive another append; concurrent mutation
  of the same handle still interleaves by operation.
- **Stdlib state**: JSON error/depth state is `AHOY_TLS` where available and
  `read_json` is mutex-serialized for tcc/sea; `fs_list` scratch and
  `clock_string`'s `localtime` are mutex-guarded. Arena/flag tables are
  thread-local where TLS exists; under tcc/sea they are process-global
  (main-thread only).
- **PRNG**: see "The random builtins" — per-thread state seeded by
  `ahoy_srand`/`srand(x)`; workers get independent streams.
- **`ahoy_runtime_shutdown()`**: each generated module exports an idempotent
  shutdown that stops/joins the task pool, parloop pool and live jobs pools
  (safe when never started). The hot-reload host calls it on the old library
  before swapping and on the current library at exit; later calls from a
  stale module fall back to inline jobs/parloop or restart the task pool.
- **Checker**: `parloop` / `parloop_retry` chunks and `run` / `go` / `submit`
  pool tasks reject direct writes to module globals, static struct fields and
  function-local statics, plus writes in helpers reachable only from
  task/chunk sites (shared main-thread helpers are the caller's contract).
  Mutating containers passed through arguments/`ctx` is allowed; partition
  ownership is the caller's responsibility.
