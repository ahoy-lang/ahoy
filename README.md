# Ahoy Programming Language

A language designed for games.

## Why Use Ahoy for Games?

> TL;DR: Ahoy gives you C-level performance and direct C interop (just `import "raylib.h"`), with no GC pauses, fast `tcc`-speed iteration, and automatic memory management via scope `autofree` + frame/scene arenas. No header hell, no borrow-checker fights, no `Cgo` pain, no 1-based indexing surprises.

| Language | Memory | Safety | Debug compile | C interop | Performance | Types | Tooling | Ecosystem | Paradigm | Concurrency | Metaprogramming | Cross-platform | Stability | Misc |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| Ahoy 🏴‍☠️ | 🟢 **4/5**<br>Scope autofree + frame/scene arenas. No GC. Hard escapes leak instead of dangling, so not perfect | 🟡 **3.5/5**<br>Bounds-checked. Escapes and `unsafe free` can still UAF | 🟢 **4.5/5** 🚀<br>~65ms for ~6k lines + `tcc`. About half of C. `-cache` helps | 🟢 **5/5**<br>`import "raylib.h"`, call it. C callbacks take Ahoy fns | 🟢 **4.5/5** 🚀<br>Emits C. Bounds checks cost a little. `-release -O3` closes it | 🟢 **4/5**<br>Optional annotations + inference. Sum types, monomorphized generics | 🟡 **3.5/5**<br>LSP, Zed+tree-sitter, DWARF debugger, `-profile`; ecosystem still young | 🟢 **4/5**<br>C libs work direct, no bindings to write. Native Ahoy libs and community still tiny | ⚪ Procedural + structs<br>Go-style methods, closures, Renderer tables. No inheritance | 🟢 **4/5**<br>`ahoy f()` tasks + implicit wait groups, compile-time ownership/race checks (incl. module globals), `-race`, jobs/parloop, channel/mutex/atomic builtins. GL on main thread like most engines | 🟡 **2/5**<br>`#if` constant expressions + compile-time reflection. No comptime exec | 🟢 **5/5**<br>Outputs C. Goes where C goes. Consoles need SDK + engine work, untested | 🟡 **2.5/5**<br>Pre-1.0. Syntax settling, low churn | ⚪ `?` / `/? ... ?/` comments, `$` ends blocks, `halt`/`next`, `is` / `is not`, 0-based |
| C | 🟡 **3/5**<br>`malloc`/`free` by hand. Full control, your leaks | 🔴 **1/5** 💀<br>No checks. UAF and overflows are on you | 🟢 **5/5** 🚀🚀<br>`tcc` is instant. The baseline | 🟢 **5/5**<br>It is C | 🟢 **5/5** 🚀<br>No overhead. No guardrails either | 🟡 **3/5**<br>Static, weak. Lots of `void*` casts | 🟢 **4/5**<br>`gdb`, `valgrind`, `perf`. Old but complete | 🟢 **5/5**<br>`SDL3`/`raylib` are written in C | ⚪ Procedural<br>Functions + structs | 🟡 **2/5**<br>`pthreads` by hand. Works, all DIY | 🟡 **2.5/5**<br>`#define` / `#ifdef`. Crude, gets the job done | 🟢 **5/5**<br>PS5, Switch, Xbox, WASM. Everywhere | 🟢 **5/5**<br>Stable for decades | ⚪ Headers, `segfault`, no bounds checks |
| C++ | 🟡 **3/5**<br>Manual + RAII/smart pointers. Better than C | 🔴 **2/5**<br>RAII helps, UB still bites | 🔴 **1.5/5** 🐢💀<br>Headers + templates. Slow iteration | 🟢 **4/5**<br>`extern "C"`. Fine apart from name mangling | 🟢 **5/5** 🚀<br>Zero-cost if it compiles | 🟢 **4/5**<br>Strong. Template errors are rough | 🟢 **4.5/5**<br>CLion, clangd, sanitizers | 🟢 **5/5**<br>Unreal, AAA, all the middleware | ⚪ Multi, OO-heavy<br>Classes, RAII, templates | 🟢 **4/5**<br>`std::thread`, `async`, atomics. Powerful, easy to misuse | 🟢 **4/5**<br>Templates + `constexpr`. Strong, painful errors | 🟢 **5/5**<br>Same reach as C plus console SDKs | 🟢 **5/5**<br>Stable, backwards compatible | ⚪ Header hell, `std::` soup |
| Rust | 🟢 **4/5**<br>Borrow checker. Safe but you fight it | 🟢 **5/5**<br>No UAF in safe code | 🔴 **1/5** 🐢💀<br>Borrow check + LLVM. Slowest here | 🟡 **2.5/5**<br>`bindgen` + `unsafe`. Works, friction | 🟢 **5/5** 🚀<br>C-like once optimized | 🟢 **5/5 safety, 3.5 productivity**<br>Strict. Slow to write | 🟢 **5/5**<br>`cargo`, `rust-analyzer`, `clippy` | 🟡 **3.5/5**<br>`bevy`, `wgpu`. No AAA yet | ⚪ Multi, ownership<br>Traits, ADTs | 🟢 **5/5**<br>`Send`/`Sync`, `rayon`, `tokio`. Best safety story | 🟢 **4.5/5**<br>Declarative + proc macros, `const fn` | 🟢 **4/5**<br>WASM good. Consoles DIY | 🟢 **5/5**<br>Stable since 1.0, editions | ⚪ Borrow checker fights, `unwrap` spam |
| Odin | 🟢 **5/5**<br>Manual + arenas via `context.allocator` | 🟡 **3.5/5**<br>Arenas help. Still manual, can UAF | 🟡 **3/5**<br>Faster than C++/Rust. LLVM slower than Ahoy | 🟡 **3/5**<br>`foreign` + hand bindings. Needs `vendor:raylib` | 🟢 **5/5** 🚀<br>C-like via LLVM | 🟢 **4.5/5**<br>Strong + inference. Pragmatic | 🟢 **4/5**<br>One OLS server. Solid | 🟢 **4/5**<br>`vendor:raylib`, `vendor:sdl3` bundled | ⚪ Procedural<br>Jai-style, SOA-friendly | 🟢 **4/5**<br>Threads + `core:sync`. Explicit | 🟢 **4/5**<br>Parametric poly, `when`, some introspection | 🟡 **3/5**<br>Desktop fine. Web/mobile early, no PS5 yet | 🟢 **4.5/5**<br>Hit 1.0 | ⚪ Implicit `context` allocator |
| Jai (unreleased) | 🟢 **5/5** 🚀<br>Manual + arenas. No GC. Odin copied this | 🟡 **3.5/5**<br>Explicit allocators, no safety net | 🟢 **5/5** 🚀🚀<br>Custom backend, no LLVM wait. Built for iteration | 🟡 **3.5/5**<br>Plain C ABI. Beta docs private | 🟢 **5/5** 🚀<br>No hidden costs, per Blow | 🟢 **4.5/5**<br>Strong + inference, heavy metaprogramming | 🔴 **2/5**<br>Beta only. No public LSP | 🔴 **1.5/5**<br>Beta circle only | ⚪ Procedural<br>SOA-first, compile-time run | 🟡 **3.5/5**<br>Threads, low-level. Beta, thin docs | 🟢 **5/5**<br>Compile-time execution is the point | 🟡 **2.5/5**<br>Windows-first beta. Rest in progress | 🔴 **1/5** 💀<br>Closed beta. May change | ⚪ **Not released yet** ⚠️ |
| Go | 🔴 **2/5** 🐢<br>Concurrent mark-sweep GC. Pauses hurt 60fps | 🟢 **4/5**<br>Memory-safe. Races still possible | 🟢 **4/5** 🚀<br>Fast toolchain, no LLVM | 🔴 **2/5** 💀<br>`Cgo`: slow builds, slow calls | 🟡 **3/5**<br>GC + checks. Frame pacing jitters | 🟢 **4/5**<br>Simple, a bit verbose | 🟢 **5/5**<br>`gopls`, fast tooling | 🟡 **2.5/5**<br>`ebiten`. Mostly a server language | ⚪ Procedural + interfaces<br>Structs, methods, goroutines | 🟢 **4/5**<br>Goroutines + channels read well. GC still pauses games | 🟡 **2/5**<br>`go generate`, late generics. Thin | 🔴 **2.5/5**<br>GC hurts WASM. No consoles | 🟢 **5/5**<br>Compat promise holds | ⚪ Verbose `if err != nil` |
| Lua | 🔴 **2/5** 🐢<br>Incremental GC. Fine for scripting, not hot loops | 🟢 **4/5**<br>Safe in pure Lua. C API can bite | 🟢 **5/5** 🚀<br>Instant. Interpreted | 🟡 **3/5**<br>C API verbose. LuaJIT FFI good | 🔴 **2/5** 🐢<br>Interpreted. LuaJIT ~3.5/5 | 🔴 **2.5/5**<br>Dynamic. `nil` at runtime | 🟡 **3/5**<br>LuaLS helps. Debuggers vary | 🟡 **3.5/5**<br>Embedded everywhere. Love2D, Roblox | ⚪ Multi, prototype OO<br>Tables + metatables | 🔴 **2/5**<br>Coroutines only. No parallel threads (need Lanes) | 🟡 **3/5**<br>Metatables, `loadstring`. Runtime, not compile-time | 🟢 **5/5** 🚀<br>Tiny. Runs anywhere as a scripting layer | 🟢 **5/5**<br>5.x lives forever | ⚪ **1-based indexing** ⚠️, `~=` not `!=` |
| GDScript | 🟡 **3/5**<br>Refcounted. No big GC hit, counting cost instead | 🟢 **4/5**<br>No manual free. Engine handles it | 🟢 **5/5** 🚀<br>Instant in editor | 🔴 **2/5**<br>`GDExtension` only. Locked to Godot | 🔴 **2/5** 🐢<br>Interpreted. UI fine, hot loop not | 🟡 **3.5/5**<br>Dynamic + optional static. Better in editor | 🟢 **4/5 in Godot, 2 outside**<br>Good inside Godot, nowhere else | 🟡 **3.5/5**<br>Good nodes/assets, Godot-only | ⚪ OO, Node-based<br>`extends Node`, signals | 🟡 **2.5/5**<br>`Thread` exists but game logic stays mostly single-threaded | 🟡 **2/5**<br>Annotations. Limited | 🟢 **4/5**<br>Desktop/mobile/web. Consoles via porters | 🟢 **4/5**<br>Stable in Godot 4. Broke 3 to 4 | ⚪ `$Node` paths, indent-significant |
| Nim | 🟡 **3/5**<br>ARC/ORC + optional GC | 🟡 **3.5/5**<br>Mostly safe. `unsafe` escapes exist | 🟡 **3/5**<br>Transpiles to C. Verbose output + `gcc` slower than Ahoy + `tcc` | 🟢 **4/5**<br>`importc`. Low friction | 🟢 **4.5/5** 🚀<br>Compiles to C. Near-C | 🟢 **4/5**<br>Static + inference | 🔴 **1.5/5** 💀<br>Community servers, no official one | 🔴 **2.5/5**<br>Small. DIY bindings | ⚪ Multi-paradigm<br>Procedural + OO + macros | 🟡 **3.5/5**<br>Threads + channels + `asyncdispatch`. Works, small community | 🟢 **5/5**<br>Macros + templates. Very strong | 🟢 **5/5**<br>Outputs C. Goes where C goes. WASM via emscripten | 🟡 **3.5/5**<br>2.x stable-ish | ⚪ Sig whitespace, `nimble` rough |
| V | 🟡 **3/5**<br>Autofree lands ~90%. Rest leaks | 🟡 **3/5**<br>Leaks over crashes. Coverage gaps | 🟢 **4/5** 🚀<br>Fast. `tcc` backend option | 🟢 **4/5**<br>`#include` + `C.fn()`. Direct | 🟢 **4.5/5** 🚀<br>Compiles to C. Near-C | 🟢 **4/5**<br>Static + inference. Go-like | 🟡 **3/5**<br>`v-analyzer`, young docs | 🔴 **2.5/5**<br>Small. DIY bindings | ⚪ Procedural + structs<br>Go-like, no inheritance | 🟡 **3.5/5**<br>`go` + channels, Go-style. Young | 🟡 **3/5**<br>`$if`, generics. Basic | 🟢 **5/5**<br>Outputs C. Goes where C goes | 🔴 **2/5**<br>Pre-1.0, breaking changes | ⚪ Breaking changes, `:=` everywhere |
| Python | 🔴 **2/5** 🐢<br>Refcount + cycle GC + GIL | 🟢 **4.5/5**<br>Safe in pure Python. C exts excepted | 🟢 **5/5** 🚀<br>Instant. Interpreted | 🟡 **3/5**<br>`ctypes` / CFFI. GIL + marshalling friction | 🔴 **1.5/5** 🐢💀<br>Slowest hot loop here. Fine for tools | 🔴 **2.5/5**<br>Dynamic. Hints not enforced | 🟢 **4.5/5**<br>Pylance, ruff. Good outside games | 🟡 **3/5**<br>`pygame`, arcade. No AAA | ⚪ Multi, scripting<br>Procedural + OO | 🔴 **2/5**<br>Threads hit the GIL. Use multiprocessing or `asyncio` | 🟡 **3.5/5**<br>Decorators, metaclasses. Runtime only | 🟡 **3/5**<br>Desktop fine. Mobile fiddly, Pyodide slow, no consoles | 🟢 **5/5**<br>3.x stable | ⚪ GIL, packaging, slow loops |
| JavaScript | 🔴 **2/5** 🐢<br>V8 generational GC. Tuned but pauses | 🟢 **4.5/5**<br>Safe. No manual free | 🟢 **5/5** 🚀<br>Instant. JIT in browser/node | 🟡 **3/5**<br>WASM + N-API. Not direct headers | 🟡 **3/5**<br>V8 quick for web, slower than native | 🔴 **2.5/5 (TS 4.5/5)**<br>JS dynamic. TS adds static | 🟢 **5/5**<br>VSCode, TS, browser devtools | 🟢 **4/5**<br>Phaser, Three, Babylon. Thin native AAA | ⚪ Multi, prototype OO<br>Closures, functional | 🟡 **3/5**<br>Single thread + workers + `async`. Workers fiddly | 🟡 **3/5**<br>Proxies, decorators. Runtime only | 🟢 **4.5/5**<br>Browser/Electron/WASM. Consoles via webviews only | 🟢 **5/5**<br>Yearly, backwards compatible | ⚪ `==` vs `===`, `this`, npm |
| C# | 🟡 **3/5**<br>Generational GC + value types. Pauses tunable | 🟢 **4.5/5**<br>Safe managed. `unsafe` opt-in only | 🟢 **4/5** 🚀<br>Roslyn fast. Unity hot reload helps | 🟡 **3.5/5**<br>P/Invoke + NativeAOT. Marshalling cost | 🟢 **4/5** 🚀<br>Near-native with AOT/Burst | 🟢 **4.5/5**<br>Strong + inference, nullable | 🟢 **5/5**<br>Rider/VS, profilers | 🟢 **5/5**<br>Unity, Godot C#, MonoGame | ⚪ Multi, OO-heavy<br>Classes, LINQ, `async` | 🟢 **5/5**<br>`Task`/`async`, threads. Best managed story here | 🟢 **4/5**<br>Source generators, reflection, attributes | 🟢 **4.5/5**<br>Desktop/mobile/web. Consoles via Unity | 🟢 **5/5**<br>Stable, LTS | ⚪ Nullable warnings, Unity version churn |
| Zig | 🟢 **4/5**<br>Manual + explicit allocators. GPA/arena, no hidden flow | 🟡 **3/5**<br>Debug bounds/overflow checks. Still manual UAF | 🟡 **3.5/5**<br>Fast frontend. Comptime + LLVM tax | 🟢 **5/5**<br>`@cImport` / `translate-c`. Direct | 🟢 **5/5** 🚀<br>C-like, zero-cost | 🟢 **4.5/5**<br>Strong + comptime | 🟡 **3.5/5**<br>Community ZLS. Still maturing | 🟡 **2.5/5**<br>Small. DIY | ⚪ Procedural + comptime<br>Structs, error unions | 🟢 **4/5**<br>`std.Thread`, explicit. No runtime | 🟢 **5/5**<br>`comptime` is the point | 🟢 **4.5/5**<br>`zig cc` cross-compiles well. Consoles DIY | 🔴 **2/5**<br>Pre-1.0, 0.x breaks | ⚪ `comptime`, `unreachable` |


## Table of Contents

- [Why Use Ahoy for Games?](#why-use-ahoy-for-games)
- [Features](#features)
- [Quick Start](#quick-start)
  - [Installation](#installation)
  - [Build](#build)
  - [Usage](#usage)
- [Language Syntax](#language-syntax)
  - [Variables & Type Annotations](#variables--type-annotations)
  - [Print Statements & F-Strings](#print-statements--f-strings)
  - [Operators](#operators)
  - [Control Flow](#control-flow)
  - [Functions with Default Arguments](#functions-with-default-arguments-new)
  - [Assert Statements](#assert-statements-new)
  - [Defer Statements](#defer-statements-new)
  - [Arrays](#arrays)
  - [Objects/Structs](#objectsstructs)
  - [Dictionaries](#dictionaries)
  - [Enums](#enums)
- [Advanced Features](#advanced-features)
  - [Pattern Matching (Switch)](#pattern-matching-switch)
  - [Type System](#type-system)
  - [Programs (Multi-file)](#programs-multi-file)
  - [Importing C Headers](#importing-c-headers)
  - [Built-in Functions](#built-in-functions)
  - [LSP Features](#lsp-features)
  - [CPU profiling](#cpu-profiling)
- [CLI Reference](#cli-reference)
- [File Extension](#file-extension)
- [Language Reference Card](#language-reference-card)
- [Project Structure](#project-structure)
- [Features Summary](#features-summary)
- [Examples in Repository](#examples-in-repository)
- [Best Practices](#best-practices)
- [Editor Support](#editor-support)
- [Testing](#testing)
- [Contributing](#contributing)


## Features

- **Clean Syntax**: Python-inspired with whitespace indentation
- **Type System**: Optional type annotations with inference
- **Default Arguments**: Flexible function parameters, plus shared-type groups like `|(p0, p1, p2): float, tint: int|`
- **Assert & Defer**: Runtime validation and guaranteed cleanup
- **Call Syntax**: Function and method calls use `(args)` — `print(name)`, `r.clear(0, 0, 0)`
- **Definitions Keep Pipes**: Function headers still use `|params|` — `@ render_frame |r:Renderer| do`
- **Function Types Use Pipes**: A function value type is `fn|params|->ret` — `set_config: fn|int| -> void`
- **Arrays**: Built-in with `[]` syntax
- **Objects/Structs**: C-style with `{}` syntax
- **Dictionaries**: Hash maps with `<>` literals, `[]` access
- **F-Strings**: String interpolation with `f"...{var}..."`
- **Compile-time reflection**: `field_count(T)`, `member_name(E, i)`, `type_name(x)` fold to literals; `#if` accepts constant expressions
- **Generics**: omitted parameter types and explicit `[T, U]` parameters are monomorphized per concrete call/field type; generic structs and receiver methods use the same syntax
- **Sum types**: `sum Name:` declares tagged variants with generated constructors and exhaustive `switch` checking (Rust/Swift-style enums with associated data)
- **JSON and errors**: `read_json`/`write_json` with an `error` slot, bounded parsing, and the `(T, error)` fallible-function convention
- **Loop steps**: `loop i:0 to 10 step 2 do ... $`, with negative steps and a runtime error for zero
- **Contracts**: `contract Name:` declares a method set; ordinary `@ (recv Type)` receiver methods satisfy it, checked at `Name.from(value)`; a 16-byte `{vtable, env}` value and constructor are generated behind the scenes. Pointer receivers and default method bodies are supported.
- **Non-owning views**: `view[T]` is a borrowed window into an `array[T]`; `xs.view(lo, hi)` is O(1), bounds-checked, and never copies or frees
- **Struct-of-arrays**: `struct:soa Particle:` turns every scalar field into a flat growable column (`double*`/`float*`/`int32_t*`/`char**`/struct values) and generates `Particle.new()`, `.push(...)`, `.length()`, `.clear()` and `.destroy()`
- **Opt-in CPU profiler**: `-profile` builds with gcc `-pg` and prints a gprof top breakdown after the run; normal builds pay nothing
- **LSP Support**: Real-time linting and validation
- **Single-Line Statements**: Use `;` to combine statements
- **`ahoy` keyword**: starts a task (`ahoy f(args)`) with implicit wait groups. Output uses `print(...)` (there is no print alias).
- ** $ to close block scopes


## Quick Start

### Installation

Requires:
- Go 1.27+
- GCC compiler (for C compilation)

### Build

```bash
cd ahoy
./build.sh
```

This creates the `ahoy-bin` executable (and copies it to `test/ahoy-bin`).
The build uses Go's default `GOAMD64=v1` baseline so the compiler runs on any
x86-64 CPU.

### Usage

```bash
# Compile and run
./ahoy-bin -f test.ahoy -r

# Just compile
./ahoy-bin -f test.ahoy

# Show help
./ahoy-bin -h
```

### Releases

Tags use `dev-YYYY-MM` with letter suffixes for same-month fixes
(`dev-2026-11a`, `dev-2026-11b`). `dev-2027-01` is the current release and
ships `ahoy` binaries for Linux, Windows and macOS (amd64 and arm64). On
Windows, the embedded tcc is not bundled yet: put `tcc`, `gcc` (MinGW) or
`clang` on `PATH`. macOS uses the system `cc`/`clang` toolchain.

## Coding agents (LLM / AI)

Short, runnable commands for agents (see `../AGENTS.md` and `../llms.txt` for
the compact repo guide):

```bash
ahoy check src/ --json        # one JSON report (schema 1): diagnostics, ranges, codes, fixes
ahoy check -                  # lint source from stdin
ahoy -f - -r                  # compile/run source from stdin
ahoy -f main.ahoy -lint -diagnostics-json
ahoy test -json               # run *_test.ahoy; see docs/TESTING.md for directives/flags
ahoy test path -seed 7        # rerun one seed of a `? seeds: N` test
ahoy guide errors             # offline docs: `ahoy guide --list` shows topics
ahoy fmt --check src/         # format check (exit 1 on drift); 'ahoy fmt -' formats stdin
ahoy fix src/                 # apply safe fixes attached to diagnostics
ahoy doc string.split --json  # symbol lookup: stdlib + current program
ahoy new mygame               # starter project (ahoy.toml, main.ahoy, main_test.ahoy)
ahoy-lsp --validate f.ahoy --json   # same checks as the editor diagnostics
ahoy-lsp --mcp                # MCP tools: check/format/doc/test/hover/definition/references/rename
```

Canonical spellings (aliases were removed): `print(...)` (never `ahoy(...)`),
`length(x)` / `x.length()` (not `len`), `.dupe()` (not `.dup`), and
`#if NAME then ... $` for compile-time flags (not `when`). Every diagnostic
carries a stable code (`AH1020`, ...) and, where safe, a machine-applicable fix.

## Language Syntax

### Variables & Type Annotations

```ahoy
? Type inference (original)
x: 42
name: "Alice"
active: true

? Explicit type annotations (NEW!)
age:int= 29
price:float= 19.99
items:array[int]= [1, 2, 3]
config:dict<string,string>= {"host": "localhost"}

? Constants with types
MAX_SIZE::int= 100
API_KEY::string= "secret"
TIMEOUT:: 30  ? Inferred as int

? Group constants that share a type; a shared value applies to bare names
(HEART_ICON_SIZE = 32, ARROW_ICON_SIZE = 40,
 HEART_ICON_SIZE_HAND, ARROW_ICON_SIZE_HAND)::int = 16
```

Constant names are `SCREAMING_SNAKE_CASE`; a lowercase name after `::` is an
error. See [docs/CONSTANTS.md](docs/CONSTANTS.md).

Local variables of the same type can share one declaration:

```ahoy
@ main || do
    ? scalar base: every name starts at 0.0
    (wx, wy, wz): float = 0.0

    ? per-name values
    (a = 1, b = 2, c = 3): int

    ? base plus overrides: p and q are 3, r is 2
    (p, q, r = 2): int = 3
    print(a, p)
$
```

Every name must end up initialized: use a scalar base, a value per name, or
both. Locals do not get implicit zero values. Struct fields follow the same
idea: a field without a declared default is required at construction, while a
field with a default is optional. The scalar is expanded for each name exactly
as if the declarations were written separately.

Grouped declarations never unpack multiple return values. Use tuple
declaration for that:

```ahoy
one, two := two_values()      ? unpack multiple returns
```

Reassignment is unchanged:

```ahoy
rx, rz, rl := 1.0, 0.0, 1.0
fx, fy, fz := 1.0, 2.0, 3.0
```

### Assignment Operators

Ahoy has three assignment operators with distinct purposes:

```ahoy
? Declaration with `:` (colon)
? - Creates a new variable
? - Can be used for both initial value and type annotation
x: 42
name: "Alice"
score:int= 100

? Reassignment with `=` (equals)
? - Updates an existing variable
? - Cannot create new variables
x = 50
name = "Bob"

? Walrus operator `:=` (declare-or-assign)
? - Smart operator that declares OR assigns
? - Useful for tuple unpacking and multiple returns
? - Automatically handles function returns with multiple values
a, b := function_returning_two_values()
x, y := 10, 20

? Examples showing the difference
counter: 0        ? Declaration
counter = counter + 1    ? Reassignment
counter = 10      ? Reassignment

? Multiple assignment with walrus
result, err := parse_int("42")
x, y, z := 1, 2, 3
x, y := y, x                    ? swap two variables

? Types on tuple bindings are optional. The function signature already
? declares the return types, so `:=` infers them. When you do want types,
? put them next to the names - individually or as a shared-type group:
(x, y):float, ok:bool := pick_ray_from_screen(nodes, r, cam_id)
a:int, b:string := parse_int("42")
```

**Key Rules:**
- Use `:` for declaring new variables
- Use `=` for updating existing variables  
- Use `:=` for tuple bindings (declare-or-assign), with optional types on names
- The old positional form `a, b :(int, int) = f()` still compiles but is deprecated
- Constants use `::` and cannot be reassigned

### Print Statements & F-Strings

```ahoy
? Using ahoy keyword (shorthand)
print("Hello, World!")

? F-strings with interpolation (NEW!)
name: "Alice"
age: 30
print(f"Hello {name}, you are {age} years old!")

? Format expressions in f-strings
x: 10
y: 20
print(f"The sum of {x} and {y} is {x + y}")
```

### Operators

**Arithmetic** (symbols only):
```ahoy
result: a + b
result = a - b
result = a * b
result = a / b
result = a % b
result = a ** b      ? power
```

**Bitwise** (`&`, `|`, `~`, `!`, `<<`, `>>`; unary `&` is address-of,
`^` remains pointer dereference, and `|` also delimits a signature). Precedence
follows C: `&` binds tighter than `~`, which binds tighter than `|`; shifts
bind tighter than comparison and looser than `+`:
```ahoy
flags: LAYER_UI & MASK        ? and
merged: a | b                 ? or
flipped: a ~ TOGGLE_BIT       ? xor
inv: !flags                   ? bitwise not
shifted: 1 << 4               ? left  (16)
back: value >> 2              ? right
packed: r << 16 | g << 8 | b  ? colour packing
```

**Comparison** (symbols only):
<!-- doc-check: skip -->
```ahoy
if x > y then       ? greater than
if x < y then       ? less than
if x is y then      ? equality
if x is not y then  ? inequality
```

**Match lists** (one subject, many values):
<!-- doc-check: skip -->
```ahoy
? x is A, B, C means x is A or x is B or x is C
if kind is NodeKind.rect, NodeKind.shape2d, NodeKind.button2d then

? x is not A, B means x is not A and x is not B (none of them)
if cur.kind is not NodeKind.dead, NodeKind.hidden then
```
The subject is evaluated once. Strings still compare by value, so
`name is "alice", "bob"` is a `strcmp` against each. Inside array/object/dict
literals commas separate elements, so write `x is A or x is B` there
(`[x is A, B]` stays two elements). For whole blocks of alternatives prefer
`switch` with `on A, B:` cases (see docs/SWITCH_STATEMENT.md).

**Ternary Operator** (NEW!):
```ahoy
result: condition ?? true_value : false_value
max: x > y ?? x : y
```

**Boolean**:
```ahoy
result: flag and not other
result = this or that
```

### Control Flow

<!-- doc-check: skip -->
```ahoy
? If statements
if condition then
    action()
else
    other_action()
$

? If/elif (else-if) statements
if   condition then action()
elif other_condition then another_action()
else no_action()
$

? Guard clauses: C must hold, otherwise the else arm diverges
guard id >= 0 else return $
guard v is not "" else return "none" $

? A guard `else` must leave (`return`, `halt`, `next`) — the compiler
? rejects a falling-through `else`. A conditional value wants plain `if`:
if v < 8.0 then v = 8.0 $
? Conditions test names; they never bind them:
? `guard (u := f(...) ...) ...` is an error — bind first, then test.
```


? Switch statements
switch value:
    on 1:
        print("One")
    on 2:
        print("Two")
    _:
        print("Other")
$

? Loops (halt = break, next = continue)
loop i:0 to 10 do
    if i is 5 then
        next  ? Skip 5
    $
    if i is 8 then
        halt  ? Stop at 8
    $
    print(f"i = {i}")
$

? Loops till condition met
loop i:0 until i is 5 do
    print(i)
$

? Loop over array
numbers: [1, 2, 3, 4, 5]
loop num in numbers do
    print(f"Number: {num}")
$

? Loop over dict
data: {"x": 10, "y": 20}
loop key, value in data do
    print(f"{key} = {value}")
$
```

### Functions with Default Arguments (NEW!)

```ahoy
? Function with default parameters
@ greet |name:string, greeting:string="Hello", punctuation:string="!"| string do
    return f"{greeting} {name}{punctuation}"
$

? Call with different argument counts
msg1: greet("Alice")                    ? Uses defaults
msg2: greet("Bob", "Hi")                ? Partial override
msg3: greet("Charlie", "Hey", "!!!")   ? All explicit

? Return type keywords
@ calculate |x:int, y:int| int,int do  ? Explicit types; comma-separate multiple returns
    return x * y, x + y
$

? Repeated return types can be abbreviated as N*Type, which expands to N
? separate return values at compile time
@ basis || 3*float do
    return 1.0, 2.0, 3.0
$

@ show |message:string| void do         ? No return value
    print(message)
$
```

### Shared-type parameter groups

Parenthesize parameters that share one type, with the type after the closing
parenthesis:

```ahoy
@ draw |(p0, p1, p2, p3): float, tint: int| void do
    ? four float args, then an int
$

@ sum3 |(a, b, c): int| int do
    return a + b + c
$
```

Each name is an ordinary positional parameter. Groups also work in contracts
and receiver methods, which keeps long generated signatures readable. A group
may carry one scalar base default, per-name defaults, or a combination:

```ahoy
@ window |(w, h): int = 0| void do
    ? both default to 0
$

@ rect |(x = 10, y = 20): int| void do
    ? x defaults to 10, y defaults to 20
$

@ panel |(w, h, flags = 0): int = 800| void do
    ? w and h default to 800; flags defaults to 0
$
```

In a struct group, a name without a default is required at construction:

```ahoy
struct S:
    (x = 1, y, z = 2): int
$

S{x: 4, y: 5}   ? valid; z defaults to 2
S{x: 4}         ? error: missing required field y
```

The formatter groups adjacent same-type parameters and struct fields
automatically. Shared-type fields use the same spelling:

```ahoy
struct GtCx:
    (bname, state): string
    (has_dt, has_ev, has_sig): int
$
```

@ log2 |message:string| do              ? Implicit void
    print(message)
$

? Calls can be nested; bind intermediate results when it reads better
count: length(items)
print(f"items: {count}")

? Inequality is written 'is not'. 'not is' is rejected.
if name is not "" then
    print("has a name")
$
```

### Function Values

`&name` takes a reference to a function, and a lambda `(x:int) do expression` is
a value too. A lambda captures the enclosing locals it uses, so a closure can
keep a value alive after the function that made it returns.
The `fn|...|->...` annotation is optional — it is inferred when omitted.

```ahoy
@ double_it |x:int| int do
    return x * 2
$

f: fn|int|->int = &double_it        ? reference to a named function
g: (x:int) do x + 1                   ? stored lambda, type inferred
h: fn|int|->int = (x:int) do x + 1    ? same, explicit (still allowed)

base: 10
add_base: (x:int) do x + base          ? captures base, type inferred

r1: f(3)           ? 6
r2: g(41)          ? 42
r3: add_base(5)    ? 15
```

`fn|params|->ret` names a function value. Use it for struct callback tables
(like `Renderer` below), C callbacks, and `jobs` tasks. A reference to a named
function (or a lambda that captures nothing) is a plain C function pointer; a
capturing lambda carries a small environment with it, so it is only callable
from Ahoy. Function values must return a single value and named functions used
as values need typed parameters.

An imported C API that takes a callback typedef can be handed an Ahoy function
directly:

<!-- doc-check: skip -->
```ahoy
import "/path/to/raylib.h"

@ my_log |level:int, text:string| void do
    print(f"log: {text}")
$

? raylib.h declares: typedef void (*TraceLogCallback)(int, const char*, va_list);
set_trace_log_callback(&my_log)
```

A C callback typedef can also be a variable's type. The value is a raw C
function pointer, so it can be called directly and passed to C APIs:

```ahoy
? raylib.h declares: typedef char *(*LoadFileTextCallback)(const char *fileName);
@ my_load |name:string| string do
    return "hello from ahoy"
$

loader: LoadFileTextCallback = &my_load
text: loader("file.txt")              ? a direct call through the pointer
set_load_file_text_callback(loader)    ? or hand the value to a C API
```

### Hand-written callback tables

A struct whose fields are function values is a manual dispatch table. This is
the pre-`contract` pattern; `contract` generates the vtable and constructor
for you (see Contracts below). Each backend fills in the same struct, and
engine code only calls the fields, so swapping a backend is passing a different
value:

```ahoy
struct Renderer:
    clear: fn|int,int,int|->int
    draw:  fn|int,int|->int
    name:  string
$

@ raylib_clear |r:int,g:int,b:int| int do
    return 100 + r + g + b
$

@ raylib_backend || Renderer do
    return Renderer{clear: &raylib_clear, draw: &raylib_draw, name: "raylib"}
$

@ render_frame |r:Renderer| do
    print(r.name)
    r.clear(0, 0, 0)
    r.draw(10, 20)
$
```

`r.clear(...)` dispatches through the stored function value, so `render_frame`
never mentions raylib, SDL or Vulkan: swapping the backend is passing a
different `Renderer`. Backends are selected at build time (they are different C
libraries): put each behind a compile-time branch and choose it with `-D`.

```ahoy
? ahoy -f game.ahoy -r -D BACKEND_RAYLIB
#if BACKEND_RAYLIB then
    use_raylib_backend()
$
#if BACKEND_VULKAN then
    use_vulkan_backend()
$

```

`-D` accepts several names (repeat the flag or comma-separate them).

Runtime conditionals are `if COND then ... elif COND then ... else ... $`. Compile-time conditionals use the same branch words with a `#` phase marker on the opener: `#if COND then ... elif COND then ... else ... $`. The formatter pads `if`/`#if` headers so their conditions line up with `elif`.

### Tasks (`ahoy`) and implicit wait groups

Put `ahoy` in front of a function call to run it on a worker thread:

```ahoy
@ fill |out:array[int], base:int| void do
    loop i:0 to 1000 do
        out[i] = base + i
    $
$

@ main || do
    a: array[int] = []
    b: array[int] = []
    loop i:0 to 1000 do
        a.push(0)
        b.push(0)
    $

    ahoy fill(a, 0)
    ahoy fill(b, 1000)
    ? both run now, in parallel

    sa: a.total()              ? auto-join before the first read
    sb: b.total()
    print(sa + sb)
$
```

Every function that contains an `ahoy` call gets an **implicit wait
group**. The compiler joins it at every `return` and at the end of the
function, so a task can never outlive the frame that spawned it. You can
join early with `ahoy_wait()`; without it, the function-end join is used.
A spawn inside a nested block or loop body also joins at the end of that
block, before its locals are freed (this is what makes loop-local output
arrays safe).

`print(...)` is the only print spelling: `print("text")`, `print(f"...")`, `print(variable)`.
`ahoy f(args)` starts a task (`ahoy (f(args))` also spawns).

#### Why this is race-free without mutexes

The compiler proves or rejects shared-memory access, and orders the
conflicts that remain with an internal readers/writer graph. You never write
a channel, a select, or a lock:

- a spawned task may **read** globals, never write them. Shared storage is
  tracked for module-level variables (top-level declarations promoted to
  package globals, e.g. `g: int = 0` beside `@ main`), static struct fields
  and function-local `static` variables. A parent write while a task reads
  a global gets an implicit join before the statement;
- shared arguments are tracked as owned objects. If several spawns touch the
  same object, the runtime orders them: a reader waits for the preceding
  writer, and a writer waits for the preceding writer plus any readers since
  it. Readers with no writer between them still run in parallel;
- if the **parent** touches an owned object, the compiler waits before that
  statement only for the tasks that touch that object; unrelated tasks keep
  running. `ahoy_wait()` remains available for an explicit full join, but
  ordinary result reads do not need it;
- a spawn inside a loop may mutate an outer accumulator; the loop-body join
  completes each iteration before the next starts;
- a task cannot spawn a method call, a function value, a builtin/C function,
  or `main`;
- function-local `static` variables are shared storage and follow the global
  rules;
- a spawning function must receive distinct mutable arguments: `work(x, x)`
  is rejected because its two parameter names would alias one array.

`parloop` / `parloop_retry` chunks and `p.run` / `p.go` / `p.submit` pool
tasks are checked under the same global-write rule even when the program has
no `ahoy` spawns. The chunk/task function itself may not write module globals
or promoted globals, static struct fields, or function-local `static`
variables; helpers reachable only from task/chunk call sites are checked
transitively too (`parloop chunk 'x' writes global 'g'...` / `pool task 'x'
writes global 'g'...`). Helpers that ordinary main-thread code also calls are
treated as shared helpers (the engine freezes shared state before sharding and
relies on that caller contract). Mutating shared containers passed through
arguments or `ctx` (for example writing a chunk's own index range of an array)
is allowed: ownership of those containers is the caller's responsibility to
partition and join correctly.

The result is ordinary fork/join parallelism with no user-level locks, no
runtime ownership checks, and no GIL/GC. Values are copied into the task
environment when they are scalars or strings; arrays/dicts/pointers are
shared and ordered by the hand-off graph.

This is what "internal channels" means in practice:

```ahoy
@ produce |a:array[int]| void do
    sleep(1)
    a[0] = 42
$

@ consume |a:array[int], out:array[int]| void do
    out[0] = a[0] + 1
$

@ main || do
    a: array[int] = []
    out: array[int] = []
    a.push(0)
    out.push(0)

    ahoy produce(a)
    ahoy consume(a, out)   ? queued behind produce, no channel syntax
    print(out[0])          ? auto-join before the read; prints 43
$
```

Likewise, two writers are serialized in spawn order and a chain of tasks
works without any explicit synchronization:

```ahoy
ahoy first(a)        ? writes a
ahoy second(a)       ? runs after first
ahoy third(a, out)   ? runs after second, then auto-join on print
print(out[0])
```

#### Task results

`r: ahoy f(args)` stores f's single return value in `r`. The task still
runs on a worker; the first parent read waits only for the tasks touching
that result, not for unrelated work:

```ahoy
@ square |n:int| int do
    return n * n
$

@ add_one |v:int, out:array[int]| void do
    out[0] = v + 1
$

@ main || do
    out: array[int] = []
    out.push(0)

    r: ahoy square(7)    ? result is a future
    ahoy add_one(r, out) ? the consumer waits for square, then reads r
    print(out[0])        ? 50; no ahoy_wait needed
$
```

Results can be scalars, strings, arrays, dicts or structs. Owned
strings/arrays/dicts are freed at scope exit like ordinary locals. Only a
single return value is supported for a result spawn; `void` and
multi-return tasks should use an owned output buffer.

Independent objects still run in parallel. For data-parallel loops over
one array, use `parloop` (each chunk owns a disjoint range). For independent
jobs with staged results, use `jobs(n)` / `pool.submit`.

#### Failure, bounded waits and introspection

A fatal error inside a task (a `panic`, an out-of-bounds index, a buffer
overflow) aborts the process, as it does outside a task, but the report names
the task and both sites:

```text
PANIC: task exploded

FATAL: task 'boom' failed
  spawned at main.ahoy:12
  failed at  main.ahoy:7
  group aborted; 1 other task(s) cancelled
    running 'spin' (spawned at main.ahoy:16)
```

The group is marked failed and cancelled before the abort, so no queued task
starts and no result is read after a failed producer. There is no
user-level `try`/`catch`; failure is meant to be loud and precise, and the
static checker is what makes ordinary code failure-free.

`ahoy_wait(ms)` is a bounded join:

```ahoy
r: ahoy decode(big)
ahoy_wait(50)          ? abort with the outstanding tasks if 50 ms is not enough
print(r)
```

On expiry it cancels the group and reports which tasks were still running and
where they were spawned. It deliberately returns nothing: after a timeout the
group's writes are still in flight, so continuing and reading its outputs
would race. A bounded join never runs queued tasks itself (that could exceed
the deadline); a plain `ahoy_wait()` and the implicit joins still help the run
queue, which is what keeps nested spawns deadlock-free.

Two builtins expose the current group while it is live:

```ahoy
n: ahoy_task_count()   ? tasks still outstanding in this function's group
t: ahoy_tasks()        ? "group: 2 outstanding, failed=0 cancelled=0" + one line per task
```

`ahoy_tasks()` is a debugging aid (the Erlang `process_info` analogue): each
line carries the task's state, function name and spawn site.

#### Supervised retry for `parloop`

`parloop` chunks can report a retryable failure by returning `bool`
(`false`) or `int` (`0`). `parloop_retry` re-runs the chunks that failed, up to
the attempt count, and returns whether every chunk eventually succeeded:

```ahoy
@ chunk |start:int, end:int| bool do
    ok: fetch_range(start, end)
    return ok
$

@ main || do
    p: jobs(4)
    done: p.parloop_retry(0, 1000, &chunk, 3)
    print(done)
$
```

A chunk that still fails after the last attempt is listed on stderr with its
range. A retried chunk must write its outputs only on success: the next
attempt sees the previous attempt's partial writes through the context
argument. This is the useful subset of an Erlang supervisor (retry, then
report) rather than restart trees, which do not fit the structured model.

FFI calls, `unsafe` blocks and raw C pointers are outside the static model:
the checker cannot see through them. Use `-race` when a task crosses that
boundary.

#### Race detector

`-race` builds the generated C with ThreadSanitizer (gcc/clang):

```bash
./ahoy-bin -race -f game.ahoy -r
```

This catches races that escape the static model (FFI, `unsafe`, C
callbacks). On Linux the compiler runs the binary under `setarch -R`
automatically because TSan needs reduced ASLR entropy. `-race` is a debug
tool: it forces gcc/clang and is much slower than a normal build.

Programs that use `ahoy` are compiled with gcc/clang/MSVC even in debug
mode; TCC has no thread-local storage, so per-worker arenas would alias the
main thread's arena.

The sea backend (`-sea`) has no ELF TLS yet, so the generated header uses
pthread-key-backed slots for the arena pointers when `__SEA__` is defined.
That keeps per-worker arenas isolated on the sea single-pass backend; the
concurrency fixtures (hand-off, auto-join, task results, per-value waits and
string/arena cases) run under sea, and independent CPU tasks still scale
across cores.

### Jobs (worker pool)

`jobs(n)` starts a pool of `n` worker threads. `pool.submit(fn, arg)` queues a
task and returns a job; `pool.wait(job)` blocks until it finishes and returns
its result. A task is a function value taking one argument (pass `0` when it
needs none). Arguments and results travel as `intptr_t`: ints, strings,
arrays and pointers pass by value, and `float`/`double`/`f32` travel as
their bit pattern through a generated marshal thunk (exact for
representable values). Arity is checked: `submit` takes the function and
at most one argument, and `p.run(fn, a0..a3)` (up to four arguments, with
`p.result_int/float/ptr` readers) must match the task's parameter count —
anything else is a compile error, not a crash. `p.go(fn, a0..a3)` is the
non-blocking twin: it returns a `job` handle, and `p.join(job)` waits for it
and stages its result for the same `p.result_*` readers (results are
thread-local, so concurrent callers do not clobber each other).

```ahoy
@ square |n:int| int do
    return n * n
$

pool: pool = jobs(4)
j1: job = pool.submit(&square, 12)
j2: job = pool.submit(&square, 13)
r1: pool.wait(j1)        ? 144
r2: pool.wait(j2)        ? 169
pool.stop()
```

This is the asset-loading pattern: workers read and decode files, and the main
thread calls `wait` and then uploads the result to the GPU. Workers must not
call raylib/OpenGL — the graphics context belongs to the main thread. A pool is
stopped when its variable leaves scope.

For a game loop, draining finished jobs is nicer than blocking. `j.done()`
polls without consuming, `j.result()` reads a finished result, and
`pool.drain(handler, context)` hands every job that finished since the last
drain to `handler(job, context)` on the calling thread, then consumes them:

```ahoy
@ collect |j:job, acc:array| void do
    r: j.result()
    acc.push(r)
$

acc: []
got: 0
loop while got is not 5 do
    got = got + pool.drain(&collect, acc)
$
? (You can also write `loop until got is 5 do ... $` instead of
? `loop while got is not 5 do ... $`.)
```

Jobs are owned by the pool until they are consumed: `wait` consumes its job,
`drain` consumes each job it hands out, and jobs nobody consumed are freed when
the pool is destroyed (its variable leaves scope). Do not use a job handle
after `wait` or after its drain handler has run.

Pool task functions (`submit`/`run`/`go`) and `parloop`/`parloop_retry` chunk
functions follow the same global-write rule as spawned tasks: direct writes to
module globals, static struct fields and function-local `static` variables are
rejected, as are writes in helpers that only task/chunk code calls. Shared
helpers also called from main-thread code are allowed and are the caller's
contract; mutating arrays or structs passed through arguments/`ctx` is allowed
(the caller owns the partition).

### Synchronization primitives

The compiler orders `ahoy` task accesses for you, so these are escape hatches
for hand-written worker loops, FFI/C code, or long-lived state shared outside
the task model. Handles are opaque `intptr_t` values allocated with `*_new`
and must be released with the matching `*_free` (they are not scope-owned):

- **Mutex** — `mutex_new()`, `mutex_lock(m)`, `mutex_unlock(m)`,
  `mutex_trylock(m) -> bool`, `mutex_free(m)` (non-recursive).
- **Atomic** — `atomic_new(initial:i64)`, `atomic_load`, `atomic_store`,
  `atomic_add`, `atomic_sub`, `atomic_exchange -> old`,
  `atomic_compare_exchange(expected, desired) -> bool`, `atomic_free`.
  Values are signed 64-bit; the implementation is mutex-backed (correct, not
  lock-free).
- **Channel** — `channel_new(capacity)`, `channel_send(c) -> bool` (blocks
  while full; false if closed), `channel_try_send`, `channel_recv() -> i64`
  (blocks while empty; returns 0 when closed and empty), `channel_try_recv`
  (true then read with `channel_last()`), `channel_len`, `channel_is_closed`,
  `channel_close`, `channel_free`. Payloads are `i64` (cast pointers/handles);
  bounded capacity; there is no select or timeout.

#### Runtime thread safety, PRNG and hot reload

The generated C runtime is safe to call from `ahoy` tasks, parloop workers and
jobs-pool workers:

- per-struct slab pools (`ahoy_alloc_*` / `free` / release) guard their free
  lists and counters with a per-struct mutex; declared default field
  initializers run after unlocking so a recursive initializer cannot
  deadlock;
- `sb_*` text builders keep process-global handles behind a mutex (leaf
  functions lock, so `sb_add_int`/`sb_add_float` do not recursively lock);
  JSON parse error/depth state is thread-local where TLS exists and
  `read_json` is also serialized for tcc/sea; `fs_list` scratch and
  `clock_string`'s `localtime` are mutex-guarded;
- `rand()`/`randi()`/`randf()`/`rand_range()` and the array
  `shuffle`/`pick` helpers use a per-thread xorshift64* stream seeded from a
  process seed set by `srand` (also routed from C `srand` calls through a
  macro) plus a per-thread id. `srand(x)` resets streams so a fixed seed is
  repeatable on the main thread, while workers get independent sequences.
  `AHOY_TLS` provides the thread-local state on gcc/clang/MSVC; tcc/sea use
  pthread keys (or a lock-protected state on tcc-win);
- `arena_*` compiler-arena and `flags.*` tables are thread-local where
  `AHOY_TLS` exists. Under tcc/sea `AHOY_TLS` is empty, so those tables are
  process-global and main-thread-only — do not use compiler-arena handles from
  multiple threads on those backends.

Each module exports an idempotent `ahoy_runtime_shutdown()` that stops and
joins its worker pools (task pool, persistent parloop pool, and every live
jobs pool). The hot-reload host resolves it from the old library and calls it
before swapping in the new build (and on the current library at normal
shutdown), so each reload no longer leaks a thread set even though old
`dlopen` handles stay mapped for cached code pointers. After shutdown, stale
jobs/parloop calls fall back to inline execution and the task pool restarts on
the next `ahoy` spawn, so cached old code pointers still work.

### Assert Statements (NEW!)

<!-- doc-check: skip -->
```ahoy
? Basic assertions
assert x > 0
assert count is 10
assert name is not ""

? Precondition checking
@ divide |a:int, b:int| float do
    assert b is not 0           ? Prevent division by zero
    return a / b
$

? Validation pipeline
@ validate_user |user:dict| do
    assert user.has("name")
    assert user.has("email")
    assert length(user["name"]) > 0
    assert user["email"].contains("@")
    print("User valid!")
$
```

### Defer Statements (NEW!)

```ahoy
? Basic defer (executes at function exit)
@ greet |name:string| do
    defer print("Goodbye!")
    print(f"Hello, {name}!")
    print("Nice to meet you")
? Output: Hello, Alice! / Nice to meet you / Goodbye!
$

? Resource cleanup
@ process_file |filename:string| do
    print(f"Opening {filename}")
    defer print(f"Closing {filename}")
    ? ... file operations ...
    ? File automatically "closed" when function exits
$

? Multiple defers (LIFO - Last In First Out)
@ demo || do
    defer print("Third (executes first)")
    defer print("Second")
    defer print("First (executes last)")
    print("Main function")
$

? Defer with return values
@ calculate |x:int, y:int| int do
    defer print("Calculation completed")
    result: x * y
    return result
$
```

### Arrays

```ahoy
? Declaration with [] (NEW SYNTAX!)
numbers: [10, 20, 30, 40]
mixed: [1, "hello", true]

? Access
first: numbers[0]
last: numbers[3]

? Type annotation
items:array= [1, 2, 3, 4, 5]

? Iteration
loop num in numbers do
    print(f"Number: {num}")
$
```

### Objects/Structs

**NEW SYNTAX**: Objects now use `{}` braces!

```ahoy
? Anonymous object (uses HashMap internally)
person: {name: "Alice", age: 30, active: true}

? Access with dot notation
name: person.name
age: person.age

? Access with bracket notation (for dynamic keys)
key: "name"
value: person{key}

? Struct definitions
struct Point:
  x: float ? initialized to 0 by default
  y: float
  default_value:int = 10 ? Field with default value initilized to 10
  #my_static_value:int ? Static field accessable with Point.#my_static_value
  CONST_VALUE:int = 42 ? Constant field
$

? Shared-type field groups
struct GtCx:
  (bname, state): string
  (has_dt, has_ev, has_sig): int
$

? Group defaults: scalar broadcast, per-name, or a base with overrides
struct Follow:
  (follow_ox, follow_oy, follow_oz): float = 0.0
  (x = 10, y = 20): int
  (a, b, c = 2): int = 3
$

? Every field needs a type. `bname, state: string` is not a group; the
? compiler reports the missing type and points at `(bname, state): string`.

? Typed object instantiation
origin: Point{x: 0.0, y: 0.0}
point: Point{x: 10.5, y: 20.3}

? Fields without defaults are required; fields with defaults are optional
required_fields: Point{x: 0.0, y: 0.0}
shifted: Point{x: 1.0, y: 0.0}

? A field without a default is required at construction; a default makes it optional
struct Style:
  name: string
  (bc_r, bc_g, bc_b, bc_a): float = 1.0
$

valid: Style = Style{name: "button"}   ? border colour defaults to 1,1,1,1
? invalid: Style = Style{}            ? error: missing required field name

? Access nested properties
point.x = 15.0
print(point.x)

? Built-in structs (Raylib compatible)
struct vector2:
  x: float,
  y: float
$

struct color:
  r: int,
  g: int,
  b: int,
  a: int
$
? color with initial values
struct color_with_init_values:
  r: int = 255,
  g: int = 200,
  b: int = 200,
  a: int = 0
$
position: vector2{x: 100.0, y: 200.0}
red: color{r: 255, g: 0, b: 0, a: 255}
```

### Dictionaries

Dict literals use `<>`, access uses `[]` (unified index operator).

```ahoy
? Untyped dictionary (inferred)
settings: <"theme": "dark", "lang": "en">

? Typed dictionary (explicit key/value types)
scores:dict<string,int> = <"Alice": 100, "Bob": 95>

? Access with brackets — string, variable or expression keys
theme: settings["theme"]
key: "lang"
lang: settings[key]

? Declare a new key with `:`, update an existing key with `=`
settings["port"]: "8080"   ? new key
settings["lang"] = "es"    ? update (`=` on a never-seen key warns)

? Type annotation with dict keyword
config:dict = <"host": "localhost", "port": 8080>

? Iteration
loop key, value in settings do
    print(f"{key}: {value}")
$

? Methods
has_theme: settings.has("theme")  ? Returns 1 or 0
```

`d<"k">` still parses but warns — use `d["k"]`. Casts are `int(x)`,
use `int(x)` (pipe-call form was removed).

### Enums

```ahoy
enum Color:
    RED
    GREEN
    BLUE
$

enum Status:
    0 PENDING
    1 ACTIVE
    2 DONE
$

? Usage
current_color: Color.RED
state: Status.ACTIVE
```

### Methods

Go-style receivers. A method is a function whose first parameter is the
receiver; `recv.m(args)` calls the mangled `Type_m` with the receiver
prepended. Associated functions (`@ T.name`, no receiver) are called as
`Type.name(args)`:

```ahoy
struct Point:
    x: float
    y: float
$

@ Point.make |x:float, y:float| Point do
    return Point{x: x, y: y}
$

@ (p Point) move |dx:float, dy:float| Point do
    p.x = p.x + dx
    p.y = p.y + dy
    return p
$

p: Point.make(1.0, 2.0)
q: p.move(3.0, 4.0)
```

Rules: the receiver type must be a struct, enum, builtin or compound
builtin shape (`array[Node]` works, so scene-style `nodes.set_pos(id, …)`
is expressible); the call resolves against struct callback fields first,
then user methods, then builtins, and an unknown method on a type with
methods is a compile error. Value receivers behave like value parameters:
return the new value (`n = n.moved(dx, dy)`); only handle receivers
(arrays, pools) mutate in place. See `docs/METHODS.md`.

### Complete Example

```ahoy
? Constants with types
MAX_RETRIES::int= 3
API_URL::string= "https://api.example.com"
TIMEOUT::float= 30.0

? Function with default arguments, types, assert, and defer
@ try_process |data:dict, timeout:float| bool do
    return true
$

@ process_data |data:dict, timeout:float=TIMEOUT, retries:int=MAX_RETRIES| bool do
    ? Precondition validation
    assert data is not null
    assert timeout > 0
    assert retries > 0
    
    ? Setup with guaranteed cleanup
    print(f"Processing data with timeout={timeout}, retries={retries}")
    defer print("Processing completed")
    
    ? Type-annotated variables
    attempt:int= 0
    success:bool= false
    
    ? Processing loop
    loop i:1 to retries do
        defer print(f"Attempt {i} finished")
        
        attempt = attempt + 1
        result: bool = try_process(data, timeout)
        
        if result is true then
            success = true
            halt
        $
    $
    
    ? Postcondition validation
    assert attempt <= retries
    assert attempt > 0
    
    return success
$

? Main execution
config:dict= <
    "id": 12345,
    "name": "test_data",
    "priority": "high"
>

? Call with defaults
result: process_data(config)
print(f"Result: {result}")

? Call with custom timeout
result2: process_data(config, 45.0)
print(f"Result2: {result2}")

? Array operations
numbers:array= [1, 2, 3, 4, 5]
loop num in numbers do
    square: num * num
    print(f"{num}² = {square}")
$

? Ternary operator
max_retries: 5
mode: max_retries > 3 ?? "aggressive" : "normal"
print(f"Mode: {mode}")
```

## Advanced Features

### Pattern Matching (Switch)

```ahoy
switch expression:
    on value1:
        ? code for value1
    on value2, value3:
        ? code for multiple values
    on 1 to 5:
        ? code for a range (inclusive, first match wins)
    on _:
        ? default case
$
```

A switch can also produce a value (`out: string = switch x: ...`) or be
returned directly (`return switch x: ...`). A switch over an ordinary enum
warns when it misses a member unless it has a `_:` case — `_:` is both the
catch-all and the opt-out, Odin style. A switch over a **sum tag** is stricter:
a missing variant is an error even with `_:`, so adding a variant reveals
every incomplete switch. A switch expression may omit `_:` when it is total
over the enum. See [docs/SWITCH_STATEMENT.md](docs/SWITCH_STATEMENT.md).

### Compile-time reflection and sum types

`#if` accepts constant expressions, not just `-D` flags, and a set of
reflection builtins (`field_count`, `member_name`, `type_name`, ...) fold to
literals at compile time. `sum Name:` declares a sum type (a tagged union / ADT) whose tag is a
real enum, so `switch` exhaustiveness applies to it:

```ahoy
sum Message:
    TEXT(text: string)
    DATA(data: array[int], count: int)
    QUIT
$

m: Message = Message.TEXT("hello")
n: variant_count(Message)   ? 3
```

Payloads are declared with definition syntax (`TEXT(text: string)`) and
constructed with call syntax (`Message.TEXT("hello")`). Construction is sealed:
a direct `Message{...}` literal or a `m.kind = ...` write is an error. Arrays of
sums support `push`, indexing and `pop` into a sum. Sum-tag switches must be
exhaustive (a `_:` cannot hide a new variant), and inside `on .DATA:` reading
another variant's payload is rejected. A case may bind its payload directly:
`on .DATA(data, count):`. Call `m.destroy()` to free the active variant's
aggregate payload; ordinary structs also get a container/nested `destroy()`.

See [docs/COMPILETIME.md](docs/COMPILETIME.md) for the full reference.

### Contracts, views and struct-of-arrays

```ahoy
contract Greeter:
    greet |name: string| string
    default_note || string:
        return "(Read more...)"
    $
$

struct English:
    prefix: string
$

@ (e English) greet |name: string| string do
    return e.prefix + name
$

g: Greeter = Greeter.from(English{prefix: "hi "})   ? table generated
```

Receiver methods are checked against the contract at the `from` call; the
vtable, wrapper thunks and constructor are generated, not hand-written. A
contract value is a 16-byte `{vtable, env}` fat pointer, so a large contract
table is not copied by value. Methods can be grouped by backend or by
operation. There is no `impl` block. A receiver may be a pointer
(`@ (e English*) greet ...`) to mutate the receiver; contract methods with a
body are defaults and may be omitted by a target. Contracts compose by listing
other contract names on a bare line (`Draw, Window`), may declare
`type Item = string` aliases, and may return multiple values
(`a, b: w.pair(7)`). Constants are ordinary program globals. Tables borrow
their receiver; returning `Contract.from(local_value)` is rejected.

`view[T]` is a borrowed window into an `array[T]` or a flat SoA column:
`v: view[int] = xs.view(1, 4)`, `ps.x.view(0, n)`; reads/writes are
bounds-checked and no elements are copied.
`struct:soa Particle:` makes every scalar field a flat growable column
(numeric, string and struct) and generates `.new()`, `.push(...)`,
`.length()`, `.clear()` and `.destroy()`; `ps.x[i]` is a direct contiguous
read, not a boxed-array lookup.

See [docs/CONTRACTS_VIEWS_SOA.md](docs/CONTRACTS_VIEWS_SOA.md) for the full
reference and ownership rules.

### CPU profiling

`-profile` is the opt-in benchmark profiler. It implies `-r`, forces a
gcc/clang `-pg -O0 -fno-inline` build, and prints a flat gprof top list after
the program exits. Normal builds do not link or run any profiler:

```bash
./ahoy-bin -f game.ahoy -profile          # top 25, full report in output/game.gprof.txt
./ahoy-bin -f game.ahoy -profile -profile-top 50
```

`-O0 -fno-inline` is deliberate: it keeps ordinary functions visible instead
of folding everything into `main`. It is a relative breakdown, not an absolute
release benchmark. See [docs/PROFILING.md](docs/PROFILING.md).

### Type System

**Supported Types:**
- `int` - Integers (32-bit signed)
- `float` - Floating point (64-bit, C `double`)
- `f32` - 4-byte float (C `float`)
- `i8` `u8` `i16` `u16` `i32` `u32` `i64` `u64` - Fixed-width integers
- `string` - Text strings
- `raw_string` - Raw strings (backticks, preserves newlines)
- `bool` - Booleans (true/false)
- `char` - Single characters
- `array` - Arrays/lists
- `view[T]` - Non-owning window into an `array[T]`
- `dict` - Dictionaries/maps
- `buffer[f32]` / `buffer[int]` - Flat contiguous POD buffers (see `docs/BUILTINS.md`)
- `null` - The nil reference: the zero value of every pointer field,
  comparable with `is null` / `is not null` (pointer comparison, never
  `strcmp`). Comparing a scalar (`int`, `float`, `bool`, ...) to null
  is an error. `guard p is not null else return $` proves `p`
  non-null afterwards; the checker warns on dereferencing (`^p`) a
  possibly-null name.
- `vector2` - 2D vectors
- `color` - Color values
- `void` - No return value (functions)

#### Fixed-width integers

`int` is a 32-bit signed integer, so a 64-bit value does not fit in it. The
fixed-width types give an explicit width and signedness. They are also casts,
in the paren form the rest of the language uses:

```ahoy
big: i64 = 3000000000         ? a 64-bit value
cast: i64 = i64(3000000000)   ? the same value, cast
text: i64 = i64("9000000000") ? a string parses into the target width
umax: u64 = 18446744073709551615
packed: u32 = 4000000000      ? stays positive, unlike int
small: i8 = i8(-120)
```

They work as declaration types, as function parameter and return types, and as
casts (`i64(x)`). Printing uses the full width: an
`i64` prints through `%lld`, never through `%d` (which would truncate it to
32 bits).

The mapping to C is direct: `i8`..`i64` are `int8_t`..`int64_t`, `u8`..`u64` are
`uint8_t`..`uint64_t`. `f32` is `float`, `float` is `double`.

### Programs (Multi-file)

Programs allow you to organize code across multiple files. Use `program program_name` at the top of each file to group them together.

```ahoy
? File: main.ahoy
program my_game

@ main || do
    ? Entry point - global vars must be declared here, not in global scope
    player_score: 0
    game_loop()
$
```

```ahoy
? File: utils.ahoy  
program my_game

@ game_loop || do
    ? This function is available to main.ahoy because same program name
    print("Game running!")
$
```

**Important Rules:**
- All files with the same `program` declaration in the same folder are compiled together
- The `main` function is the entry point
- Top-level variables are package globals: declared once at file scope and shared by every function in the program
- Constants (`::`) are allowed in global scope too
- A file without a `program` declaration is a script: its top-level statements are the entry point. A file may have top-level executable statements **or** `@ main`, not both. Top-level declarations (constants and variables) are fine alongside `@ main`; the compiler reports an error if both entry forms are present instead of silently dropping one.

### Namespaces (Multi-file Modules)

A file can put its free functions in a namespace. The declaration is a soft
keyword at top level; declarations below it belong to the namespace:

```ahoy
? File: combat.ahoy
program my_game

namespace combat

@ hit |target:int| do
    ? ...
$

@ relay |target:int| do
    hit(target)          ? unqualified calls stay inside the namespace
$

struct Hero:
    hp: int = 0
$

MAX_HP:: int = 10
```

```ahoy
? File: main.ahoy
program my_game

@ main || do
    combat.hit(3)        ? qualified reference from any file
    hit()                ? the global hit, if one exists
    h: Hero = Hero{}     ? unambiguous type names resolve unqualified
    print(combat.MAX_HP, combat.Mode.mode_run)
$
```

**Rules:**
- One namespace per file. It applies to the free functions declared in that
  file; `main` always stays global.
- Names are mangled to `namespace__member` before codegen, so
  `combat.hit` and `magic.hit` can coexist. A bare `hit()` inside a namespace
  file resolves to that namespace's member first (shadowing the global).
- Two members with the same name in the same namespace are an error.
- Free functions, structs, enums and constants are namespaced. Methods follow
  their receiver's namespace. Sums, aliases, distincts and contracts keep their
  global names for now.
- Type references accept dotted names (`outer.inner.Hero`, also inside
  `array[...]`, object literals and method receivers). A bare short name
  resolves to the referencing file's own namespace first, then to a unique
  program-wide match; if two namespaces declare the same name and the file is
  in neither, the reference reports an ambiguity diagnostic (write
  `ns.Type`).
- Nested namespaces use a dotted path: `namespace outer.inner` declares
  members reachable as `outer.inner.member`.
- Members are public by default. `private` before a declaration
  (`private @ helper() ... $`, `private struct Secret:`) limits it to its own
  namespace (nested namespaces under it can still see it); references from
  elsewhere are rejected with a diagnostic.
- A namespace name is reserved inside the program - do not also use it as a
  variable.

### Importing C Headers

You can import C header files directly to use C functions and types:

<!-- doc-check: skip -->
```ahoy
? Import a C header file
import "/home/user/Documents/raylib/src/raylib.h"

? Now you can use raylib functions (converted to snake_case)
init_window(800, 600, "My Game")
```

The compiler automatically:
- Parses structs, functions, and enums from the header
- Converts PascalCase function names to snake_case (e.g., `InitWindow` → `init_window`)
- Makes types available for use in your code

### Built-in Functions

| Function(Description) Example |
|----------|-------------|---------|
| `print(...)` | Print to stdout(`print("Hello")`)
| `ahoy f(...)` | Spawn a task with an implicit wait group(`ahoy load(a)`)
| `r: ahoy f(...)` | Spawn and store f's single return value | `n: ahoy square(7)` |
| `ahoy_wait()` | Join this function's spawned tasks early(`ahoy_wait()`)
| `ahoy_wait(ms)` | Bounded join; aborts listing tasks still running(`ahoy_wait(250)`)
| `ahoy_task_count()` | Outstanding tasks in the current group | `n: ahoy_task_count()` |
| `ahoy_tasks()` | Snapshot of the current group (debugging) | `t: ahoy_tasks()` |
| `length(x)` | Get length of array, dict, or string(`length(my_array)`)
| `int(x)` | Convert to integer(`int("42")`)
| `float(x)` | Convert to float(`float("3.14")`)
| `string(x)` | Convert to string(`string(42)`)
| `sin(x)` `cos(x)` `tan(x)` | Trig in radians(`sin(0.5)`)
| `asin(x)` `acos(x)` `atan(x)` `atan2(y, x)` | Inverse trig (asin/acos clamp to [-1, 1]) | `atan2(1.0, 1.0)` |
| `ln(x)` `exp(x)` | Natural log (0 when x <= 0), e^x(`ln(2.71828)`)
| `fmod(x, y)` | Float remainder (0 when y is 0) | `fmod(7.5, 2.0)` |
| `time_now()` | Seconds since program start(`time_now()`)
| `rand()` | Random integer (whole libc range) | `rand()` |
| `rand_range(lo, hi)` | Random integer, both ends inclusive(`rand_range(1, 6)`)
| `randi(lo, hi)` | Random integer, both ends inclusive (typed int bounds) | `randi(1, 6)` |
| `randf(lo, hi)` | Random float in `[lo, hi]` (typed float bounds) | `randf(0.0, 1.0)` |

Fallible builtins (`read_json`, `write_json`) return `(value, error)`
with `null` for ok — the `(T, err)` convention in `docs/ERROR_HANDLING.md`.
Array methods beyond `push`/`pop`/`sort` (`slice`, `index_of`, `reduce`,
`insert`, `join`, `clear`, `dupe`, ...) are in `docs/BUILTINS.md`.

### LSP Features

The Ahoy LSP uses the compiler's checker as the single source of truth, so
`ahoy check`, `ahoy-lsp --validate --json` and editor diagnostics agree.

- **Diagnostics**: push and pull (`textDocument/diagnostic`), workspace
  diagnostics, stable codes, structured fixes and code actions
- **Completion**: context-aware + snippets (function/if/loop/switch/struct) +
  `import "..."` path completion; resolve supported
- **Navigation**: definition/declaration/type definition, references, call
  hierarchy, document/workspace symbols
- **Hover / signature help**, rename, semantic tokens (full/range/delta)
- **Formatting**: whole document, range and on-type (`$`); `ahoy fmt --check`
- **Inlay hints**: block-end labels, inferred declaration types, call parameter
  names
- **Agent bridge**: `ahoy-lsp --mcp` exposes check/format/doc/test and
  hover/definition/references/rename as MCP tools over stdio

## CLI Reference

```text
ahoy <command> [args]                 # run `ahoy --help` for the full list
./ahoy-bin -f <file.ahoy> [options]

Commands:
  check [paths] [--json] [--strict]   Lint a file, directory, or ahoy.toml project
                                      (--strict enables warnings and fails on them)
  test [paths] [-run RE] [-json]      Run *_test.ahoy tests (? expect*, ? seeds:, ? skip:, ? tag:)
  guide [topic] [--list]              Print the language reference offline (llms.txt by default)
  fmt [paths] [-check] [-]            Format files in place / check / stdin -> stdout
  fix [paths] [--dry-run]             Apply safe automatic fixes
  doc <symbol> [--json] [--list]      Look up stdlib/program symbols
  new <dir>                           Create a starter project
  repl | dap | keygen | sign-lock     REPL, debug adapter, lockfile signing
  version | help                      Version and help

Options:
  -f <file>        Input .ahoy source file (required; `-f -` reads stdin)
  -r               Run the compiled program
  -lint            Run in lint-only mode (check for errors)
  -D NAME          Define NAME for `#if NAME then` blocks (repeatable, comma-separated)
  -cache           Enable incremental builds (reuses parse, validation, codegen, and the linked executable when nothing changed)
  -typed-ir        Use the experimental typed-IR -> portable C11 backend (see source/TYPED_IR.md)
  -lock            Generate ahoy.lock from ahoy.toml (semver ranges + checksums)
  -edition TAG     Language edition: legacy or dated tag (default 2026-11; see docs/EDITIONS.md)
  -no_semantics    Skip semantic validation (type errors, undeclared names, duplicate definitions)
  -format          Format the source file
  -format-width N  Max columns for an inlined if/else or function line (default 120)
  -format-loop-width N  Max columns for an inlined loop body (default 100)
  -format-switch-width N  Max columns for an inlined switch arm (default 120)
  -release         Use optimizing compiler (gcc/clang) for release build
  -profile         Profile the program with gprof (implies -r; gcc/clang -pg)
  -profile-top N   Functions shown in the -profile report (default 25; 0 = full)
  -race            Build with ThreadSanitizer (gcc/clang) to report data races
  -fast            Disable runtime array bounds checks (expert opt-in)
  -checked-arith   Trap int overflow and division by zero at runtime (debug option)
  -no-crash-lines  Drop volatile crash-location stores (keeps bounds checks and #line diagnostics)
  -show_leaks      Enable memory leak detection with AddressSanitizer
  -debug-info      DWARF debug build for gdb/lldb with source #line mappings
  -strict          Enable strict lint warnings (unused variables, unreachable code, view safety, ...); default off
  -quiet           Suppress warnings (errors still fail); Atoy runs use this for clean output
  -diagnostics-json  Machine-readable diagnostics array (use with -lint)
  -Werror          Enable strict lint warnings and treat them as errors (exit 1 when any are reported)
  -target <t>      Cross-compile target: linux, windows, web, macos, or all
  -hotreload       Hot code reloading: keeps window open, reloads on file changes (development only)
  -coldreload      Cold reload: auto-recompile and restart on file changes (development only)
  -h               Show help message
```

Every build prints a timing breakdown so slow phases are visible:

```text
Time: load=7.6ms, parse=14.1ms, lint=27.4ms, codegen=12.9ms, cache=0.02ms
```

- `load` covers loading/parsing the main package, `parse` import resolution
  and merge, `lint` the whole-program semantic validation, and `codegen`
  C generation. With `-cache -r`, repeat builds with no changes also reuse
  the linked executable and skip C compilation entirely.

## File Extension

All Ahoy source files use the `.ahoy` extension.

## Language Reference Card

### Comments
```ahoy
? This is a single-line comment (using ?)

/? This is a block comment.
   It can span several lines and contain ? marks. ?/

@ print_bob |name:string| do
  print(name) /? a comment in the middle of a line ?/ print("done")
$
```

### Syntax Summary

| Feature(Syntax) Example |
|---------|--------|---------|
| Variable | `name: value` | `x: 42` |
| Variable (typed) | `name:type= value` | `age:int= 29` |
| Fixed-width int(`i8`..`i64`, `u8`..`u64`) `x: i64 = 3000000000` |
| Hex/binary/octal(`0x..`, `0b..`, `0o..`) `mask: 0xFF`, `flags: 0b1010`, `perm: 0o755` |
| Cast(`type(value)`) `i64(3)`, `f32(1.5)` |
| Constant | `NAME:: value` | `MAX:: 100` |
| Constant (typed) | `NAME::type= value` | `MAX::int= 100` |
| Grouped constants | `(A, B = 2)::type= value` | `(MAX, MIN = 0)::int= 100` |
| Function(`@ name \)params\| type do` | `@ add \|a:int, b:int\| int do` |
| Default arg | `param:type=default` | `timeout:float=30.0` |
| Array(`[item1, item2, ...]`) `[1, 2, 3]` |
| Dict | `<key: value, ...>` | `<name: "Alice", age: 30>` |
| Object | `{"key": value, ...}` | `{"x": 10, "y": 20}` |
| F-String(`f"text {expr} text"`) `f"Sum is {x + y}"` |
| Bitwise(`&`, `\)`, `~`, `!`, `<<`, `>>` | `flags & MASK is 0` |
| Ternary | `cond ?? true : false` | `max: a > b ?? a : b` |
| Assert(`assert condition`) `assert x > 0` |
| Defer(`defer statement`) `defer cleanup()` |
| Loop | `loop var:start to end do` | `loop i:0 to 10 do` |
| Loop (array) | `loop item in array do` | `loop x in nums do` |
| Loop (dict) | `loop key, val in dict do` | `loop k, v in data do` |
| Break(`halt`) `if done then halt $` |
| Continue(`next`) `if skipped then next $` |
| Guard(`guard C else B $` (`B` must diverge)) `guard id >= 0 else return $` |
| Switch | `switch x:` + `on` per case + `$` | `switch x:` / `on 1:` / `_: ...` / `$` |
| Switch range | `on lo to hi:` (inclusive) | `on 1 to 5:` |
| Match list(`x is A, B` / `x is not A, B`) `if k is 1, 2, 3 then` |
| Method(`@ (recv T) name \)…\|` + `recv.name(…)` | `@ (p Point) move \|dx\| Point do` / `p.move(1.0)` |
| Associated(`@ T.name \)…\|` + `T.name(…)` | `@ Point.make \|x, y\| Point do` / `Point.make(1.0, 2.0)` |
| Switch value | `out: T = switch x: ...` | `out: string = switch day: on 1: "Mon" _: "?" $` |
| Contract | `contract Name:` + method signatures | `contract Renderer:` / `draw_rect \|x:float\| void` / `$` |
| Contract method(`@ (recv Type) name \)…\|` | `@ (g GlRenderer) draw_rect \|x\| void do ... $` |
| Contract value(`Contract.from(value)`) `r: Renderer = Renderer.from(gl)` |
| View(`view[T]` + `xs.view(lo, hi)`) `v: view[int] = xs.view(1, 4)` / `v[0]` |
| SoA | `struct:soa Name:` + `.new()/.push/.length` | `struct:soa Particle:` / `x: float` / `$` |

Bitwise operators use symbols, not words: `&` (and), `|` (or), `~` (xor), `!` (not), `<<` and `>>`. Unlike C, they bind **tighter than comparisons**, so `flags & MASK is 0` means `(flags & MASK) is 0` rather than C's backwards `flags & (MASK is 0)`. Boolean operands are rejected, so the old C mistake cannot compile. Unary `&` is still address-of and `^` is still pointer dereference; their position decides which meaning applies.

## Project Structure

```
ahoy-lang/
├── ahoy/                    # Core compiler
│   ├── source/              # Compiler frontend and codegen (main.go, package.go, codegen.go, ...)
│   ├── pkg/                 # Language core: tokenizer, parser, checker, C header parsing
│   ├── test/                # Test corpus (input/*.ahoy) and Go test suites
│   ├── docs/                # Per-feature language references
│   ├── ahoy-bin             # Compiled executable
│   └── README.md            # This file
├── ahoy-lsp/                # Language Server Protocol
│   ├── main.go              # LSP server entry
│   ├── diagnostics.go       # Linting and validation
│   └── ...
├── tree-sitter-ahoy/        # Syntax highlighting
├── vscode-ahoy/             # VS Code extension
├── zed-ahoy/                # Zed editor support
└── atoy/                    # Example raylib engine, games, and scene editor
```

## Features Summary

### Core Language
- ✅ Python-like whitespace syntax
- ✅ Type inference with `:`
- ✅ Optional type annotations with `:type=`
- ✅ Parenthesized calls, including nested calls `f(g(x))`
- ✅ Symbol operators (`+`, `-`, `*`, `/`, `%`, `**`); the word forms were removed
- ✅ F-strings with `f"...{expr}..."`
- ✅ Ternary operator `condition ?? true : false`
- ✅ Arrays with `[...]` syntax
- ✅ Objects with `{...}` syntax
- ✅ Dictionaries with `<key: value>` syntax
- ✅ Enums and pattern matching
- ✅ `print(...)` for output (single canonical spelling)
- ✅ Single-line statements with `;`

### Modern Features (NEW!)
- ✅ **Default arguments**: Optional function parameters
- ✅ **Type annotations**: Explicit typing for safety
- ✅ **Assert statements**: Runtime validation
- ✅ **Defer statements**: Guaranteed cleanup (like Go)
- ✅ **void keyword and explicit return types**: Return type control
- ✅ **LSP support**: Real-time linting and diagnostics
- ✅ **Multiple return values**: `return x, y`
- ✅ **Struct/object syntax**: `<name: "Alice", age: 30>`
- ✅ **Contracts**: receiver-method conformance checked at `Contract.from(value)`, with a generated `{vtable, env}` table, pointer receivers and default methods
- ✅ **Non-owning views**: `view[T]` + `xs.view(lo, hi)`
- ✅ **Struct-of-arrays**: `struct:soa Name:` with `.new()`, `.push()`, `.length()`, `.clear()`, `.destroy()` and flat column views

## Examples in Repository

## Examples in Repository

Test programs live in `test/input/*.ahoy`. Each declares `expected: []`
inside `@ main`, pushes expected values as it prints them, and ends with
`print(expected)` so the runner can compare output line by line. Notable
fixtures: `guard.ahoy` (guard clauses, inline and block), `pass.ahoy`
(the deprecated `if C pass else` spelling), `null_narrow.ahoy` (null
narrowing), `err_convention.ahoy` (the `(value, err)` convention),
`bool_cond_calls.ahoy`, `buffer_basics.ahoy`.

## Best Practices

### Function Design
```ahoy
? Good: Type-safe with defaults
@ process |data:dict, timeout:float=30.0| bool do
    assert data is not null
    defer cleanup()
    ? ... implementation ...
    return true
$
```

### Type Annotations
```ahoy
? Use explicit types for:
? - Public APIs
? - Complex data structures
? - Function parameters

? Use inference for:
? - Local variables
? - Obvious literals
```

### Assert & Defer
```ahoy
? Assert for validation
@ safe_divide |a:int, b:int| float do
    assert b is not 0
    return a / b
$

? Defer for cleanup

@ process_file |filename:string| do
    file: open(filename)
    defer close(file)
    ? ... safe file operations ...
$
```

## Editor Support

### VS Code
Install the `vscode-ahoy` extension for:
- Syntax highlighting
- LSP integration
- Real-time diagnostics
- Code completion

### Zed
The `zed-ahoy` extension provides:
- Tree-sitter grammar
- Syntax highlighting
- LSP support

## Performance

Ahoy compiles through C, and the frontend reports where every build spends
its time (`token` / `parse` / `lint` / `codegen`, see CLI Reference). For
reference, a ~6,000-line multi-file program compiles its frontend in about
65ms on a development machine. Two properties keep builds fast and
repeatable:

- **Incremental builds (`-cache`)**: parsed files, whole-program validation,
  generated C, and the linked executable are cached and reused for unchanged
  inputs. Add `-r` for edit-run loops: an unchanged run skips TCC entirely.
- **Deterministic output**: the generated C is byte-identical across runs
  for the same inputs, so rebuilds and diffs are trustworthy.

### Single-core parallelism (loops over buffers)

`buffer[f32]` and `buffer[int]` are contiguous lanes, so counted loops over
them are the path the C compiler auto-vectorizes. Codegen keeps that path
open:

- a counted loop whose body touches buffers only as `buf[i]` gets one hoisted
  range guard instead of a bounds branch per element. A bad range aborts at
  the loop head with the buffer name and `[lo, hi)` (no partial writes).
  The body must be straight-line: an access under `if`/`halt` may run for only
  part of the range, so those loops keep per-element checks;
- an allocation-free loop body takes no per-iteration arena watermark;
- crash-location stores are emitted once for the loop, not per statement.

Measured on 32M elements (`out[i] = a[i] * 2.0 + b[i]`, gcc `-O3`,
`-release`, bounds checks on): **1.07s before, ~0.23s after**, with GCC
reporting 16-byte vectorized loops.

Limits worth knowing:

- Reductions (`s = s + a[i]`) stay scalar: reordering them needs
  `-ffast-math` semantics, which the compiler does not enable by default.
- Release targets baseline x86-64 (SSE2, 4 floats); wider AVX2/AVX-512
  vectors need a `-march` flag, which is not exposed yet.
- `-fast` removes bounds checks and crash stores entirely. It is a speed
  opt-in, not a prerequisite for vectorization.
- `array[Struct]` is an array of heap pointers, so a struct-of-arrays layout
  is written explicitly as parallel `buffer` arrays, not with an attribute.
  Only contiguous buffers vectorize.

### Integer and allocation safety

Allocation sizes derived from Ahoy values go through checked multiply/add
helpers and fail loudly (diagnostic + exit) on overflow, negative sizes or
out-of-memory. Array/buffer/view/column/dict lengths, capacities and indices
are pointer-sized in the emitted C (`size_t` / `intptr_t`), so collections are
no longer capped at 2³¹ elements. The language's `int` stays 32-bit because it
maps 1:1 to C `int` at FFI boundaries; use `i64`/`u64`/`intptr_t` for wide
values. `arr.length`, `length(arr)` and C types such as `size_t` are typed as wide
integers, so storing one in an `int` is a compile error — write `int(x.length)`
when the narrowing is intentional; widening the other way is implicit.
Constant expressions that overflow the target integer type are rejected at
compile time. Printed strings are data, never a `printf` format string: a
stray `%` prints literally and the C conversion used with arguments is derived
from each argument's inferred type. Plain `int` arithmetic still has C
semantics by default; pass `-checked-arith` to trap 32-bit overflow and
division by zero at runtime (useful for debug/CI, not intended for shipping
builds). FFI and `unsafe:` blocks remain outside these checks. See
`ahoy/docs/ALLOC_SAFETY_PROFILE.md` for measured overhead.

## Testing

```bash
cd ahoy/pkg && go test ./...      # Tokenizer, parser, checker unit tests
cd ahoy/source && go test ./...   # Compiler frontend tests
cd ahoy/test && go test ./...     # Lint + end-to-end: every input/*.ahoy is compiled with gcc and run
```

Test programs live in `ahoy/test/input/` (see "Examples in Repository"
above): each declares `expected: []` inside `@ main`, pushes expected
values as it prints them, and ends with `print(expected)` so the runner
can compare output line by line. `test/README.md` documents the
formatter-test layout (`fmt_input/` / `fmt_output/`).

GitHub Actions runs the suites on every push to `master`/`main`:
compiles all test files, executes and validates output, stores test
artifacts.

## Notes

- Array use `[]`
- Objects/structs use `{}` for named fields
- Dictionaries use `<>` for key-value pairs
- Comments use `?`
- Keywords: `halt` (break), `next` (continue)
- Function syntax: `@ name(params) ret do ... $`
- Default args must come after required params
- Defer executes in LIFO order (Last-In-First-Out)
- Assertions halt execution if false

### Core Features
- ✅ F-strings with interpolation
- ✅ Ternary operator
- ✅ Enhanced loop syntax
- ✅ Pattern matching (switch)
- ✅ Enum declarations
- ✅ Multiple return values
- ✅ Default function arguments
- ✅ Explicit type annotations
- ✅ Assert statements
- ✅ Defer statements
- ✅ Enhanced LSP with type checking
- ✅ Function call validation

Ahoy! 🏴‍☠️

## Contributing

1. Fork the repository
2. Create a feature branch
3. Make your changes
4. Add/update tests
5. Ensure tests pass: ahoy/test go run test -v
6. Submit a pull request

Tests run automatically on PRs via GitHub Actions.
