

## Function Declaration Syntax

### Block Terminator Rule
**Multi-line function bodies REQUIRE `$` terminator.**

## Example of function declaration with parameters and multiple return type
```ahoy
func_name :: |name:string, phone:int| string, int:
	print|"Name: %s, Phone: %d\n", name, phone|;
	return name, phone
$
```

## store function with multiple returns
bob, bobs_phone: func_name|"Bob", 1234567890|


## feature list:
- function hoisting like JavaScript (can call functions before declaration )

## Shared-type parameter groups

Several parameters that share one type can be written as a parenthesized
group, with the type after the closing parenthesis:

```ahoy
@ draw_quad |(p0, p1, p2, p3, p4, p5, p6, p7): float, tint: int| void do
	print(p0)
$

@ sum3 |(a, b, c): int| int do
	return a + b + c
$
```

- Each name becomes an ordinary parameter in source order, so callers pass
  them positionally: `sum3(1, 2, 3)`.
- A group may be mixed with regular parameters:
  `|(x, y): float, tint: int|`.
- Parentheses are required. `p0, p1, p2: int` is not a group.
- A group must have a type.
- There is exactly one spelling: the type follows the closing `)`.
  The old `(a, b: T)` form is rejected.
- A group may provide one default for every name:

```ahoy
@ window |(width, height): int = 800| void do
	print(width, height)
$
```

  or one default per name:

```ahoy
@ window |(width = 800, height = 600): int| void do
	print(width, height)
$
```

  The two forms may be combined. The group scalar becomes the base default,
  and per-name defaults override it:

```ahoy
@ window |(width, height, flags = 0): int = 800| void do
	print(width, height, flags)
$
```

  `width` and `height` default to 800; `flags` defaults to 0.
  Parameters without any effective default are required. For functions, the
  usual trailing-default rule still applies: once a parameter has a default,
  every later parameter must have one too.
- The same syntax works in contracts and receiver methods, which keeps long
  generated tables readable:

```ahoy
contract Renderer:
	lights2d_shadow_quad |(p0, p1, p2, p3, p4, p5, p6, p7): float| void
$

@ (self NullBackend) lights2d_shadow_quad |(p0, p1, p2, p3, p4, p5, p6, p7): float| void do
	null_l2_quad(p0, p1, p2, p3, p4, p5, p6, p7)
$
```

The formatter groups adjacent same-type parameters automatically and
canonicalises the outside-type spelling. Defaults are rendered as:

- no defaults: `(a, b, c): int`
- all equal: `(a, b, c): int = 0`
- some missing: `(a = 1, b, c = 2): int`
- a repeated value: `(a, b, c = 2): int = 3`
- all distinct: `(a = 1, b = 42, c = 69): int`

## Call-site argument types

Arguments are checked against the callee's parameter types, including calls to
functions declared in another file of the same program. Numeric types are
strict at call sites: an `int` is never silently converted to a `float` and a
`float` is never silently converted to an `int` (Go/Rust/Swift style). Spell
the conversion explicitly:

```ahoy
@ wants_float |x:float| void do
	print(x)
$

@ main || do
	wants_float(float(1))   ? ok
	wants_float(1)          ? error: expects float but got int
$
```

Assignments still allow `x: float = 1`; only call arguments are strict.
Conversions within one numeric family (e.g. `u32` to `u64`, `float` to `f32`)
keep their existing rules.
