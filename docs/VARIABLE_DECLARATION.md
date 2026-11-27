# Variable Declaration
### type is inferred by variable declaration by default

## variable decleration
count: 1

## const declaration
PI :: 3.14

## distinct newtypes
distinct NodeId: int

Same layout as the base, checked strictly: only the same distinct name,
a literal of the base kind, or an explicit `Name(value)` conversion flows
in. Anything else is a compile error.

a: NodeId = 5
b: NodeId = NodeId|7|
take_node|a|
$

## Grouped local declarations

Several locals that share a type can be declared together:

```ahoy
(wx, wy, wz, ws = 1.0): float = 0.0
```

`wx`, `wy`, and `wz` are `0.0`; `ws` overrides the base and is `1.0`.
The scalar is a textual base initializer: each name gets its own copy, exactly
as if the declarations had been written separately. It is not evaluated once.

Other shapes:

```ahoy
(a = 1, b = 2, c = 3): int    ? per-name values
(p, q, r = 2): int = 3        ? base plus override
```

Rules:

- The group has one shared type.
- Every name must end up initialized. Locals have no implicit zero:
  - `(x, y): float = 0.0` is valid.
  - `(x = 1.0, y = 2.0): float` is valid.
  - `(x = 1.0, y): float` is an error.
  - `(x, y): float` is an error.
- Grouped declarations never unpack multiple return values:
  `(a, b): int = two_ints()` is an error. Use a tuple declaration instead:
  `a, b : two_ints()`.
- The formatter canonicalises a hand-written group the same way it does struct
  fields and parameters: equal values become one scalar, a repeated value
  becomes a base with overrides, and distinct values stay per-name.
- Automatic grouping is conservative: the formatter only merges adjacent
  same-type declarations when every initializer is the same simple literal or
  name. Computed expressions and mixed values stay separate unless you group
  them yourself.

Reassignment does not use this form. Use tuple assignment or compound
assignment:

```ahoy
rx, rz, rl = 1.0, 0.0, 1.0
fx /= fl
fy /= fl
fz /= fl
```
