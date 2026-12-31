# Ahoy Style Guide

Short, opinionated rules for writing readable Ahoy. The compiler enforces the
hard ones (errors); the rest are conventions the checker warns about.

## Conditionals

### `guard` — preconditions only
`guard C else B $` is exactly `if not C then B $`. Use it to state a
condition that **must** hold, where `B` exits (`return`, `halt`, `next`).
The code after the guard then knows `C` held, without indenting the rest
of the function.

```ahoy
@ node_set_slot |nodes:array[Node], id:int, v:float| void do
    guard id >= 0 else return $
    guard v >= 8.0 else return $
    cur: nodes[id]
    cur.slot.slot_w = v
    nodes[id] = cur
$
```

Rules (enforced):
- `guard` takes **no** `then` and **no** `elif` (`guard C then`, `guard C elif ...` are errors).
- The `else` **must diverge** (`return`/`halt`/`next`); otherwise the compiler errors.
- A bare `guard C` with no `else` is an error.
- Guard conditions support the same comma lists: `guard x is not 1, 2, 3 else next $`.

Do **not** use `guard` as a dispatch table. A chain of guards that each
return a different value is a dispatch in disguise and reads backwards:

```ahoy
? BAD - dispatch disguised as guards
@ kind_icon_name |kind:int| string do
    guard kind is not NodeKind.sprite else return "icon_sprite" $
    guard kind is not NodeKind.label else return "icon_label" $
    ? ...
    return "icon_node"
$
```

The checker warns on this shape (3+ consecutive guards returning different
values via `is not`). Prefer:

### `switch` — dispatch tables
```ahoy
@ kind_icon_name |kind:int| string do
    return switch kind:
        on NodeKind.sprite, NodeKind.sprite3d: "icon_sprite"
        on NodeKind.label: "icon_label"
        on NodeKind.rect: "icon_rect"
        ? ...
        _: "icon_node"
    $
$
```

Group related cases with commas (`on A, B:`). A switch is an expression, so
it can be returned or assigned directly, and the compiler checks that every
case returns a compatible type.

### `if` / `elif` / `else` — value-producing conditionals
Use for a handful of branches that produce values, when the conditions are
not simple equality on one subject:

```ahoy
@ classify |n:int| string do
    if n < 0 then return "negative"
    elif n is 0 then return "zero"
    else return "positive"
    $
$
```

### `x is A, B, C` — membership tests
`is` (any-of) and `is not` (none-of) take comma lists. They return a bool,
so prefer them over a guard or if chain when you only need a yes/no answer:

```ahoy
@ is_text_file |name:string| bool do
    lname: name.lower()
    return lname is ".txt", ".md", ".sh", ".json", ".ahoy"
$
```

### `guard … else next $` — flatten nested skips
Inside a loop, `next` continues the enclosing loop, so a guard can replace
deeply nested `if not X then if not Y then …`:

```ahoy
loop i:0 to names.length do
    nm: names[i]
    if d is 1 then
        guard nm is not "output" else next $
        guard nm is not ".git" else next $
        guard nm is not ".scratch" else next $
        work.push(full)
        depths.push(dep - 1)
    $
$
```

## Inline blocks
Short single-line bodies are written on the same line as their opener when the
whole line fits. The canonical widths are:

- `if`/`else`, `switch` arm bodies, and other short blocks: **120 columns**
- loop bodies: **100 columns** (kept narrower so loops stand out)

The formatter does this automatically:

```ahoy
if x is 10 then print("yes") $
loop i:0 to 3 do print(i) $
```

A `switch` with short arms becomes a compact dispatch table:

```ahoy
@ kind_name |k:int| string do
  switch k:
    on Kind.hinge: return "hinge"
    on Kind.slider: return "slider"
    _: return "fixed"
  $
$
```

Multi-statement or long bodies get the multi-line form. The limits are
configurable when formatting from the CLI:

```bash
ahoy -f game.ahoy -format -format-width 120 -format-loop-width 100 -format-switch-width 120
```

## Functions
- Name functions in `snake_case`; types in `PascalCase`.
- Keep the happy path un-indented with `guard` preconditions at the top.
- Prefer returning a value over mutating an out-parameter.
- Group adjacent parameters that share a type:
  ```ahoy
  @ node_textbox |(name, text): string, (w, h): float| Node do
  $
  ```
  The formatter does this automatically, including struct fields:
  ```ahoy
  struct GtCx:
      (bname, state): string
      (has_dt, has_ev, has_sig): int
  $
  ```
  A group default may be scalar (broadcast), per-name, or a scalar base with
  per-name overrides:
  ```ahoy
  struct Follow:
      (follow_ox, follow_oy, follow_oz): float = 0.0
      (x = 10, y = 20): int
      (a, b, c = 2): int = 3
  $
  ```

  The formatter chooses the most compact canonical form: equal defaults use
  one scalar; when every name has a default and one value repeats, that value
  becomes the base with per-name overrides; otherwise differing defaults are
  written per-name. Names with no default stay bare and are required at
  construction; fields/parameters with defaults are optional, and locals must
  always be initialized.

### Grouped local declarations
- Use a grouped declaration when several locals share a type and a flat,
  repeated or overridden initial value:
  ```ahoy
  @ main || do
      (wx, wy, wz, ws = 1.0): float = 0.0
      print(wx)
  $
  ```
- Do not group computed values or matrix-like rows; keep those one per line so
  the expression and its name stay together.
- Every name must be initialized. The group scalar is the explicit shared
  default; there is no implicit zero for locals.
- Reassignment stays `a, b = x, y` or `a /= n`; grouped declarations are for
  declarations only.

## Constants
- Name constants in `SCREAMING_SNAKE_CASE`. A lowercase name after `::` is an
  error, not a second spelling.
- Group adjacent constants that share a type instead of repeating the type:
  ```ahoy
  (HEART_ICON_SIZE = 32, ARROW_ICON_SIZE = 40)::int
  ```
- A shared value applies to every bare name; per-name values override it:
  ```ahoy
  (HEART_ICON_SIZE = 32, ARROW_ICON_SIZE = 40, HEART_ICON_SIZE_HAND)::int = 16
  ```
- Constants are always initialized. A bare name with no per-name and no shared
  value is a compile error.
- The formatter groups adjacent same-type constants, preserves manual groups,
  and wraps a group inside its parentheses at the configured width. Trailing
  comments on individual constants are hoisted above the group in source order.

## Warnings vs errors
- **Errors** (compile fails): syntax, type mismatches, undeclared names,
  non-diverging guard `else`, `guard … then`/`elif`.
- **Warnings** (build succeeds): guard chains that look like dispatch tables,
  double-free aliasing, deprecated `pass if`, dedented statements, etc.
