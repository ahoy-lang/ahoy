# Contracts, non-owning views, and struct-of-arrays

*2026-11-22. Syntax and semantics for `contract`, `view[T]`, and `struct:soa`.*

## 1. Contracts (`contract` + receiver methods)

A contract is a compile-time method-set declaration. You do **not** write an
`impl` block: ordinary Go-style receiver methods satisfy it, and the compiler
checks the method set at `Contract.from(value)`. The callback table and its
constructor are generated.

```ahoy
contract Greeter:
    greet |name: string| string
    number || int
$

struct English:
    prefix: string
$

@ (e English) greet |name: string| string:
    return e.prefix + name
$

@ (e English) number || int:
    return 42
$

@ main ||:
    e: English = English{prefix: "hi "}
    g: Greeter = Greeter.from(e)   ? checked here
    s: g.greet("bob")
    n: g.number()
$
```

Methods may be declared anywhere in the program. They can be grouped by
backend (all raylib methods together, all SDL methods together) or by operation
(`draw_rect` for GL, SDL and null next to each other). Only the method table
matters, so the organization is free.

### What is checked at the use site

`Contract.from(value)` resolves the value's type and requires every contract
method to exist as a receiver method with:

- the same name;
- the same parameter count and type spellings (`any` is a wildcard);
- the same single return type (`void` for no result).

A missing or mismatched method is a lint error at the `from` call:

```text
Type 'English' does not satisfy contract 'Greeter': missing receiver method 'number' (declare it as @ (self English) number ...)
Type 'S' method 'greet' parameter 'name' is int; contract 'Greeter' requires string
```

### What is generated

For each `(contract, type)` used in a `from` call, the compiler emits:

- one static wrapper per method, with the `(void* env, params...)` calling
  convention function values use;
- a constructor `Greeter_from_English(English* value)` that fills one `AhoyFn`
  per contract method with the wrapper and the receiver pointer;
- a prototype for the constructor in the generated header.

No table literal or constructor is hand-written.

### Semantics and limits

- Receiver methods are ordinary methods: `e.greet(...)` also works directly;
  `g.greet(...)` is the generated table call.
- The method set is checked at the `from` call. A type with a matching method
  set can satisfy several contracts; no declaration/registration is needed.
- The generated table is a value type (a struct of `AhoyFn` fields). It borrows
  the receiver: `Greeter.from(e)` stores `&e`. Keep `e` alive while the table
  is used. This is deliberate — the table does not take ownership or copy the
  backend. `from(Type{...})` uses a C compound literal, whose lifetime is the
  enclosing block; `from(&global_or_heap_value)` is the safe escape hatch.
- A contract table can be stored in a struct, passed to a function, or put in a
  `sum` variant. It is a normal value.
- A contract also registers a table struct with the contract's name. A
  pre-existing `struct Greeter` with the same name conflicts.

## 2. Non-owning views (`view[T]`)

`view[T]` is a borrowed window into an `array[T]` or a flat `struct:soa`
column: a backing pointer (array root or column data), a start index, and a
length. It never copies, allocates, or frees elements.

```ahoy
xs: array[int] = [10, 20, 30, 40, 50]
v: view[int] = xs.view(1, 4)     ? [20, 30, 40], no copy
n: v.length()                    ? 3
a: v[0]                          ? 20
v[0] = 99                        ? writes xs[1]

sub: view[int] = v.view(1, 2)    ? [30], O(1)
```

- `xs.view()` / `xs.view(lo)` / `xs.view(lo, hi)`; the range is `[lo, hi)`.
- `v.view(lo, hi)` sub-slices an existing view; offsets are relative to `v`.
- Reads and writes are bounds-checked unless the build uses `-fast`.
- Views also cover flat SoA columns: `ps.x.view(0, n)` reads and writes the
  column's contiguous storage with no boxing. Numeric, bool, char, string and
  struct columns all support views.
- Element types work for the backing element type: ints, floats (heap doubles
  for arrays, raw `double`/`float` for columns), strings, chars, bools, and
  structs. Typed arrays are recommended; an untyped `array` is treated as
  `view[int]`.
- **Ownership:** the view is non-owning. The root array/column container must
  outlive it. When a view is created from a heap local, the compiler marks that
  local escaping, so autofree leaks it rather than freeing it under the view.
  The view itself is a value struct and is never freed.
- Do not `push`/`pop`/reallocate the root while a view is alive. The view points
  at the root array, so index reads see the new length, but a caller holding a
  stale logical range is their responsibility.
- Views in struct fields work (`h.v[0]`, `ps.x.view(...)` stored in a field),
  as do views as parameters and return types. A view is a value: passing it
  copies the descriptor, not the data.
- No `loop x in v` yet; index with `loop i:0 to v.length()`.

## 3. Struct-of-arrays (`struct:soa`)

`struct:soa Name:` turns every scalar field into a flat growable column
(`AhoyColF64`/`F32`/`I32`, `AhoyColStr`, or a generated `AhoyCol_<Struct>`).
The generated struct is a container of rows; use `Name.new()` for an empty one.

```ahoy
struct:soa Particle:
    x: float
    y: float
    vx: float
    vy: float
$

ps: Particle = Particle.new()
ps.push(1.0, 2.0, 0.5, 0.25)
ps.push(3.0, 4.0, -0.5, 0.75)

n: ps.length()          ? 2
a: ps.x[0]              ? column access
b: ps.y[1]
ps.x[1] = 99.0          ? column write
ps.clear()              ? length = 0 on every column
```

- Numeric fields (`float`, `f32`, `int`, `bool`, `char`, `i32`, `u32`) use
  `AhoyColF64`/`F32`/`I32`; `string` fields use `AhoyColStr` (`char**` owned
  pieces); user-struct fields use a generated `AhoyCol_<Struct>` holding values
  contiguously. There is no per-element boxing on any of these columns.
- Column methods work too: `ps.x.push(...)`, `ps.x.length()`, `ps.x[i]`,
  `ps.x.clear()`, and `ps.x.view(lo, hi)`.
- `push` appends one value to every column in declaration order; the arity is
  checked. Strings are duplicated; columns grow by doubling.
- Struct columns copy the struct value into the column. They do not deep-copy
  string fields inside that struct, so keep such payloads borrowed or owned
  elsewhere.
- `Particle{}` has NULL columns; `.push()` lazily creates a column if it is
  NULL, so both `Particle.new()` and `Particle{}` work. `.length()` and
  `.clear()` tolerate NULL columns.
- Nested types are not supported inside `struct:soa`; declare a separate
  struct. Array-valued fields are reserved for a later version; use one scalar
  column per property.
- Columns own their data. `clear()` resets length (and frees string pieces);
  `ps.destroy()` frees every column and nulls the fields. Locals created with
  `Name.new()` or `Name{}` are destroyed automatically at scope exit. A value
  that escapes (returned, stored in a struct field, passed to a call) or that
  is aliased (`b2: b`) is not auto-destroyed: call `destroy()` explicitly when
  the last owner is done. `destroy()` is idempotent.
- The struct is still a normal value for passing/storing: copying it copies the
  column pointers (a shallow copy, like any Ahoy array). Free exactly one copy.

## Interop

The three features compose:

```ahoy
struct:soa Boid:
    x: float
    y: float
    vx: float
    vy: float
$

contract Flock:
    step |b: Boid, dt: float| void
$

struct GpuFlock:
    ...
$

@ (g GpuFlock) step |b: Boid, dt: float| void:
    n: b.length()
    loop i:0 to n do
        b.x[i] = b.x[i] + b.vx[i] * dt
        b.y[i] = b.y[i] + b.vy[i] * dt
    $
$
```

A view over a column (`b.x.view(0, n)`) is a zero-copy kernel-shaped input; a
contract table can hold the backend's `step` function. This is the intended
data-oriented path for future GPU work.

## Test coverage

`test/features_contracts_views_soa_test.go` covers:

- int/float/string views, subviews, writes, views as parameters/returns, and
  view fields;
- flat column views over float/int/string/struct columns, including writes and
  subviews;
- flat numeric, string (`AhoyColStr`) and struct (`AhoyCol_<T>`) SoA columns,
  `.new()`, `.push()`, `.length()`, `.clear()`, column access/writes, raw
  `Type{}` lazy columns, `.destroy()`, and scope-exit autofree;
- implicit receiver-method conformance, `from(value)`/`from(&value)`, generated
  wrapper/table symbols, and the missing-method/signature/arity diagnostics at
  the `from` use site.
