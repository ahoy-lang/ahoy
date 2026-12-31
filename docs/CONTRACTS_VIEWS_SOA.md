# Contracts, non-owning views, and struct-of-arrays

*2026-11-22. Syntax and semantics for `contract`, `view[T]`, and `struct:soa`.*

## 1. Contracts (`contract` + receiver methods)

A contract is a compile-time method-set declaration plus a generated runtime
table. You do **not** write an `impl` block: ordinary receiver methods satisfy
it, and the compiler checks the method set at `Contract.from(value)`. The
`impl` form was removed; write the methods directly, grouped by backend or by
operation.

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

@ main || do
    e: English = English{prefix: "hi "}
    g: Greeter = Greeter.from(e)   ? checked here
    s: g.greet("bob")
    n: g.default_note()            ? default body
$
```

Methods may be declared anywhere in the program. They can be grouped by
backend (all raylib methods together, all SDL methods together) or by operation
(`draw_rect` for GL, SDL and null next to each other). Only the method table
matters, so the organization is free.

### Table representation

A contract value is a fat pointer:

```c
typedef struct {
    const GreeterVTable* vt;
    void* env;
} Greeter;
```

- One static vtable is generated per `(contract, type)` pair used by a
  `from` call, with one plain function pointer per method.
- `env` is the receiver pointer. The table borrows the receiver; it does not
  copy or own it.
- The value is two words regardless of the method count. Atoy's 123-method
  `Renderer` table is 16 bytes, not 123 callback pairs.
- Calls go through `vt->method(env, ...)`. Every call is dynamic; contracts
  are not a generic/static-dispatch mechanism.

### What is checked at the use site

`Contract.from(value)` resolves the value's type and requires every contract
method to exist as a receiver method with:

- the same name;
- the same parameter count and type spellings (`any` is a wildcard);
- the same single return type (`void` for no result).

A missing or mismatched method is an error at the `from` call:

```text
Type 'English' does not satisfy contract 'Greeter': missing receiver method 'number' (declare it as @ (self English) number ...)
Type 'S' method 'greet' parameter 'name' is int; contract 'Greeter' requires string
```

A method with a default body may be omitted; see below.

### Value and pointer receivers

Receiver methods use Go-style receivers. A value receiver gets a copy; a
pointer receiver gets the address and can mutate the original:

```ahoy
@ (c Counter) value || int do       ? copy: c.n = ... would not persist
    return c.n
$

@ (c Counter*) inc || void do       ? pointer: mutations persist
    c.n = c.n + 1
$
```

`c.inc()` on a value local passes `&c`; on a `Counter*` it passes the pointer.
The contract table stores `&value`, so a pointer-receiver method called through
the contract mutates the original receiver too. A value receiver called through
the contract still copies.

A pointer receiver call needs an addressable receiver: a name, field, array
element, pointer, or compound literal. A call result cannot be a pointer
receiver; bind it to a local first.

### Default methods

A contract method may provide a body. The body is compiled as an ordinary Ahoy
function taking the contract table as `self`, so it can call the other contract
methods:

```ahoy
contract Greeter:
    greet |name: string| string
    greet_twice |name: string| string:
        return self.greet(name) + self.greet(name)
    $
$
```

For a `(contract, type)` pair, a method the type defines wins. A method the
type omits gets a generated thunk that builds the table over the receiver and
calls the default function. Defaults may call other defaults; dispatch stays
through the table, so an overridden method is used. A default body cannot read
the concrete type's fields directly (the contract does not know them); use
contract methods instead. Recursive default calls are ordinary infinite
recursion.

### Composition

A bare contract-name line includes another contract's required methods:

```ahoy
contract Draw:
    draw_rect |x: float| void
$

contract Window:
    open || void
    close || void
$

contract Renderer:
    Draw, Window
    clear || void
$
```

The composed contract has all three method sets. The composing contract's own
method wins on a name collision. The list is expanded after the whole file is
parsed, so the embedded contracts may be declared before or after the composing
contract in that file. Default methods are not inherited: their bodies take the
base contract's table type as `self`, so a composed target implements them
explicitly (or the composing contract declares its own default).

### Contract type aliases

A contract may declare a local type alias used in its signatures:

```ahoy
contract Store:
    type Item = string
    get || Item
    put |v: Item| void
$
```

`Item` is substituted in every signature of that contract, so implementations
and callers use `string`. The alias is contract-local and shared by every
implementation; it is not a per-implementation associated type. Aliases are
inherited through composition.

Constants are ordinary program globals (`MAX_ITEMS:: int = 128`) declared
outside the contract; they are not contract members.

### Multiple results

A contract method may return more than one value:

```ahoy
contract Worker:
    pair |x: int| int, string
$

a, s: w.pair(7)
```

The vtable signature uses a generated `Worker_pair_return` struct; the wrapper
copies the target method's `_return` struct into it. Multi-result defaults are
not supported yet (a default method may return one value).

### Struct destructors

Sum types and ordinary user structs have an explicit `destroy()`:

- A sum destructor frees the active variant's strings, array/dict/buffer
  containers and nested sum payloads.
- A struct destructor frees array/dict/buffer containers and recursively
  destroys nested sums/structs. String fields are **not** freed by the struct
  destructor: a struct string may borrow a literal, parameter or another
  owner; normal string ownership handles it. Mark/own strings explicitly if
  you need a deeper policy.
- Destructors assume the value owns those containers; do not keep a second
  owner that frees them.

### Hot reload

Contract tables cache raw function pointers. Hot reload keeps old modules
mapped instead of `dlclose`ing them, so tables, callback fields and stored
function values that survive a reload remain valid. The trade-off is a
dev-only module/code leak per reload.

### Semantics and limits

- Receiver methods are ordinary methods: `e.greet(...)` also works directly;
  `g.greet(...)` is the table call.
- A type with a matching method set can satisfy several contracts; no
  declaration or registration is needed.
- A contract table can be stored in a struct, passed to a function, or put in a
  `sum` variant. Calls through a stored table work: `h.g.greet(...)` and
  `m.g.greet(...)` dispatch through the table.
- **Lifetime:** the table borrows the receiver. Keep it alive while the table
  is used. Returning `Contract.from(local_value)` is a compile error; use a
  global or heap receiver (`from(&heap_value)`) if the table must escape. The
  check is conservative: it catches returned tables built from a value local,
  parameter or compound literal, but not every possible alias.
- A contract also registers a table struct with the contract's name. A
  pre-existing struct with the same name conflicts.
- Contract methods may return one value or a fixed list of values. There are
  no generic methods or generic contracts, no per-implementation associated
  types (contract type aliases are shared), no runtime capability query, and
  no static methods. `from` is reserved for the generated constructor.
- `impl Contract for Type:` is gone. If you see it in old code, remove the
  wrapper and the indentation around the `@` methods.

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
- **Checked warnings:** with `-strict` (or `ahoy check --strict`), `ahoy`/the
  LSP warns when the root is mutated (`push`, `pop`, `insert`, `remove`,
  `clear`, `sort`, ...) while a view of it is still read later, and when a
  function returns a view of a local or parameter. Warnings are opt-in
  (`check --strict` and `-Werror` fail on them); the check is intraprocedural,
  so aliases, FFI and containers mutated through a callee remain the
  programmer's responsibility.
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

? ...
struct GpuFlock:
$

@ (g GpuFlock) step |b: Boid, dt: float| void do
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
- implicit receiver-method conformance, `from(value)`/`from(&value)`, the
  generated `{vtable, env}` table and wrappers, pointer receivers that mutate
  the original, default method bodies (including calls to other defaults and
  per-type overrides), bare-name composition, contract type aliases,
  multi-result methods, tables nested in structs/sums, the receiver-escape
  diagnostic, and the missing-method/signature/arity diagnostics at the
  `from` use site;
- struct `destroy()` for array/dict/buffer and nested sum/struct fields;
- sum aggregate payloads, sealed construction, sum-destroy, payload bindings
  and narrowing of inactive payload reads, and sum-tag exhaustiveness errors
  (including with a `_:` default);
- bare-name composition, contract type aliases, multi-result contract
  methods, and struct `destroy()`.
