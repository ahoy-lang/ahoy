# Compile-time reflection, `#if` and sum types

## `#if` with flags and constant expressions

`#if NAME then ... $` is the compile-time conditional (the old `when` keyword
was removed). It compiles to `#ifdef NAME` / `#ifndef NAME` for `-D` flags and
the portable platform names (`WINDOWS`, `LINUX`, `MACOS`, `WEB`, `POSIX`,
`UNIX`). A condition that is a named constant or a constant expression is
folded at compile time instead:

```ahoy
MAX::int= 4
SMALL::int= 2

@ main || do
	#if MAX > 3 then
		print("big")
	else
		print("small")
	$
	#if not (SMALL > MAX) then
		print("ordered")
	$
$
```

Only literals, named constants, enum members, comparison/arithmetic/logical
operators and reflection calls can be folded. An unresolvable condition is a
compile error, not silently-emitted C. Declarations (functions, constants)
inside `#if` arms are emitted with matching `#if` guards, including when
several arms declare the same name.

`ahoy test` defines `TEST` for every test compile (equivalent to `-D TEST`),
so a test-only branch such as `#if TEST then ... else ... $` needs no
command-line flag.

## Compile-time reflection

These calls fold to literals in the generated C, so they cost nothing at
runtime. They work in `#if` conditions and in ordinary expressions:

| Call | Result |
|---|---|
| `type_name(x)` | string — type of `x` (`type_name(Node)` also works) |
| `field_count(T)` | int — number of fields in struct `T` |
| `field_name(T, i)` | string — name of field `i` (declaration order) |
| `field_type(T, i)` | string — declared type of field `i` |
| `member_count(E)` | int — number of members in enum `E` |
| `member_name(E, i)` | string — member `i` in declaration order |
| `variant_count(S)` | int — number of variants in sum `S` |
| `variant_name(S, i)` | string — variant `i` in declaration order |

Example — a count that can never drift from the enum it describes:

```ahoy
@ audio_bus_count || int do
	return member_count(AudioBus)
$
```

All of them also work through the `reflect` namespace, which makes it obvious
at the call site that the call is compile-time-only and gives editors a stable
completion prefix. No import is needed:

```ahoy
return reflect.member_count(AudioBus)
n: reflect.field_count(Node)
```

Bare calls (`member_count(AudioBus)`) and value receivers (`n.type_name()`)
still work too. `reflect` is a marker, not a package.

Note: the array method formerly called `sum()` is now `total()`, so `sum` is
free to be the sum-type declaration keyword.

## Sum types (`sum Name:` — enums with associated data)

A sum type declares a set of named variants, each with its own payload. This
is the same shape as a Rust `enum` or a Swift `enum` with associated values;
"sum type" is the type-theoretic name for a value that is exactly one of
several variants. Variant payloads use the language's definition syntax
(`TEXT(text: string)`, like a function header); construction uses call syntax
(`Message.TEXT("hello")`). It is sugar: the compiler generates a tag enum
(`NameKind`), a payload struct (`Name`), and one constructor per variant
(`Name.VARIANT`).

```ahoy
sum Message:
	TEXT(text: string)
	DATA(data: array[int], count: int)
	QUIT
$

@ describe |m: Message| string do
	switch m.kind:
		on .TEXT: return m.text
		on .DATA: return f"data[{m.count}]"
		on .QUIT: return "bye"
	$
	return "?"
$

m: Message = Message.TEXT("hello")
```

Notes:

- `sum` is a **contextual** keyword: only `sum Name:` starts a declaration.
  A function or method named `sum` still works.
- Payloads use **definition syntax** (`TEXT(text: string)`), matching function
  headers. Constructors still use call syntax (`Message.TEXT("hello")`); a
  variant with no payload is called with `()` (`Message.QUIT()`).
- Payload fields of all variants live in the generated struct, zero-initialized.
  The layout is the union of every distinct field, not the largest variant:
  a sum with four disjoint scalar payloads is four fields wide plus the tag.
  This keeps autofree simple and keeps the layout plain C, at the cost of
  over-allocating variants with small payloads. Document and measure it;
  per-variant payload structs in a union are the compact alternative.
- Variants may share a field name when the type is identical; it is stored
  once. Reusing a name with a different type is a compile error (the all-fields
  layout cannot represent two types under one name).
- **Construction is sealed.** `Message{kind: ..., text: ...}` is rejected; use
  a variant constructor. Assigning `m.kind` directly is an error too. A literal
  or tag write could pair a tag with the wrong payload, and the all-fields
  layout has no runtime check for it.
- **Exhaustiveness is enforced for sum tags.** A `switch m.kind` missing a
  variant is an error, even if it has a `_:` default: a default must not hide
  a newly added variant. Ordinary enums keep the warning + `_:` opt-out.
- A switch **expression** may omit `_:` when it covers every variant. This is
  how a total variant-to-value mapping is written:
  `s: string = switch m.kind: on .TEXT: m.text on .DATA: "data" on .QUIT: "quit" $`.
- **Narrowing and bindings.** Inside `on .DATA:` of `switch m.kind`, reading a
  field that belongs only to another variant (`m.text`) is an error. Reading
  the subject's `.kind` is always allowed. A case may also name the payload
  fields directly: `on .DATA(data, count):` declares `data` and `count` as
  aliases of `m.data` and `m.count` for that case. The binding count must match
  the variant's payload exactly. Bindings are only supported in statement
  switches. This is flow-sensitive; a helper that takes the sum value again
  has no narrowing.
- Arrays of sums support `push`, indexing and `pop` into a sum. String payloads
  are duplicated on construction, so array teardown is safe.
- Aggregate payloads constructed inline (`Msg.DATA([1,2,3], 3)`) are not freed
  automatically by ordinary scope cleanup. Call `m.destroy()` when the value is
  no longer needed; it frees the active variant's strings, array/dict/buffer
  containers, and nested sum payloads. Array elements follow the language's
  normal shallow-container ownership rules (float boxes are released; element
  strings/structs are not deep-freed). `destroy()` assumes the sum owns those
  active containers: do not keep a second owner that also frees them.
  `destroy()` is idempotent and leaves the tag alone. Autofree still releases string payloads at scope exit; do not call
  `destroy()` and then rely on the same string being non-empty.
- Constructors pair the tag with its payload. They do not stop reading an
  inactive field outside a narrowed switch; that is a deliberate limitation of
  the all-fields layout, mitigated by narrowing and `destroy()`.
- `variant_count(Message)` / `variant_name(Message, i)` reflect the variants.
