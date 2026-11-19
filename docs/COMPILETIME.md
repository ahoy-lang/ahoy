# Compile-time reflection, `when` expressions and sum types

## `when` with constant expressions

`when NAME then ... $` still compiles to `#ifdef NAME` for `-D` flags and the
portable platform names (`WINDOWS`, `LINUX`, `MACOS`, `WEB`, `POSIX`, `UNIX`).
A condition that is a named constant or a constant expression is now folded
at compile time instead:

```ahoy
MAX::int= 4
SMALL::int= 2

@ main ||:
	when MAX > 3 then
		print("big")
	$ else
		print("small")
	$

	when not (SMALL > MAX) then
		print("ordered")
	$
$
```

Only literals, named constants, enum members, comparison/arithmetic/logical
operators and reflection calls can be folded. An unresolvable condition is a
compile error, not silently-emitted C.

## Compile-time reflection

These calls fold to literals in the generated C, so they cost nothing at
runtime. They work in `when` conditions and in ordinary expressions:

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
@ audio_bus_count || int:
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
(`TEXT|text: string|`, like a function header); construction uses call syntax
(`Message.TEXT("hello")`). It is sugar: the compiler generates a tag enum
(`NameKind`), a payload struct (`Name`), and one constructor per variant
(`Name.VARIANT`).

```ahoy
sum Message:
	TEXT|text: string|
	DATA|data: array[int], count: int|
	QUIT
$

@ describe :: |m: Message| string:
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
- Payloads use **definition syntax** (`TEXT|text: string|`), matching function
  headers. Constructors still use call syntax (`Message.TEXT("hello")`); a
  variant with no payload is called with `()` (`Message.QUIT()`).
- Payload fields of all variants live in the generated struct, zero-initialized.
  This keeps autofree simple (every owned field is always a valid value) and
  keeps the layout plain C. The trade-off is that each value is as large as its
  largest payload set, not the size of the active variant.
- Variants may share a field name when the type is identical; it is stored
  once. Reusing a name with a different type is a compile error (the all-fields
  layout cannot represent two types under one name).
- Arrays of sums support `push`, indexing and `pop` into a sum. String payloads
  are duplicated on construction, so array teardown is safe.
- The generated tag is a real enum, so the enum exhaustiveness check applies
  to `switch m.kind:` — adding a variant reveals every switch that forgot it.
- Constructors pair the tag with its payload, so an invalid combination
  cannot be built. They do not stop you reading an inactive field; that is a
  deliberate limitation of the all-fields layout.
- `variant_count(Message)` / `variant_name(Message, i)` reflect the variants.
