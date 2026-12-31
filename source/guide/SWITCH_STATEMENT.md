# Switch Statement

A switch compares one value against a list of cases. Every case starts with
`on` (except the default case, which is `_`), and the switch is closed with
`$` like any other block.

```ahoy
@ main || void do
  day: 2
  switch day:
    on 1: print("Mon")
    on 2: print("Tue")
    _: print("Other")
  $
$
```

## Case kinds

```ahoy
? Single values (numbers, strings, enum members)
switch grade:
  on 'A': print("Excellent")
  on Direction.UP: print("Going up")
  on .UP: print("Going up")
  _: print("Other")
$

? Multiple values on one case (comma-separated)
switch grade:
  on 'A', 'B': print("Good")
  on 'C': print("OK")
  _: print("Poor")
$

? Ranges with `to` (inclusive on both ends, first match wins)
switch x:
  on 1 to 5: print("Small")
  on 6 to 10: print("Medium")
  on 42: print("Answer")
  _: print("Other")
$

? String ranges compare lexicographically
switch c:
  on 'a' to 'z': print("lower")
  on 'A' to 'Z': print("upper")
  _: print("other")
$
```

Ranges and plain cases may be mixed freely, and cases are tried in source
order, so an earlier case wins over a later overlapping range.

## Switch as an expression

A switch can produce a value by assigning it. Each case body evaluates to its
last statement:

```ahoy
result: string = switch day:
  on 1: "Mon"
  on 2: "Tue"
  _: "Other"
$
```

A switch can also be returned directly:

```ahoy
@ name_for |day:int| string do
  return switch day:
    on 1: "Mon"
    _: "Other"
  $
$
```

## How it compiles

- Integer switches without ranges become a C `switch` with a `break` after
  every case.
- A switch containing any range becomes an `if` / `else if` / `else` chain
  (C labels can only test equality).
- String switches become `strcmp` chains; string ranges become a pair of
  `strcmp` bounds checks.

## Notes

- Close every switch with `$`, even a one-line switch:
  `switch x: on 1: print("one") _: print("other") $`
- `case` is not an Ahoy keyword: every switch label starts with `on`, and
  the compiler points that out when it sees `case`.
- There is no fallthrough: every case ends after its body.
- For an inline test (not a block) the same comma list reads
  `x is A, B` (`x is not A, B` for none-of); see the Comparison section in
  the README.

## Case bodies own their locals

Heap values declared inside a case (`colw: array[float] = []`, built
strings, dicts) are scoped to that case: they compile in every switch form
(statement, expression, string/range chains) and are freed when the case
ends, so hoisting them above the switch is no longer needed. A case that
yields a local by name (`on 1: tmp: "a" + "b"; tmp`) transfers ownership
to the switch result, like a `return`.

## Constants as case values

Bare integer constants work as case values and fold to literals in C
labels (constants otherwise emit as variables/getters, which C rejects
there):

```ahoy
TINT_RED: 1
switch c:
  on TINT_RED: print("red")
  _: print("other")
$
```

Only names that actually resolve to an enum member are told to add a
prefix; unknown SCREAMING names still error as undeclared. Prefixed
(`Color.RED`) and dot (`.RED`) spellings keep working.

## Duplicate and overlapping cases warn

A switch runs only the first match, so a repeated value or an overlapping
range/label after an earlier match is dead code. The compiler warns (the
build still succeeds):

```text
warning: Duplicate switch case value "a"; only the first matching 'on' runs
warning: Switch case '3' overlaps earlier case '1' to '5'; only the first matching 'on' runs
```

This also catches if-chain conversions that relied on multi-fire (two
branches appending for one value): split those into separate switches.

## Enum switches are checked for exhaustiveness

When the subject is an enum, a switch without a `_:` case should handle every
member. Coverage is by discriminant value (so `.UP` and `Direction.UP` are the
same case, and two members sharing an explicit value need only one case). For
an ordinary enum, a missing member is a warning, not an error:

```ahoy
enum Direction:
	UP
	DOWN
	LEFT
	RIGHT
$

@ dx |d:Direction| int do
	switch d:
		on .UP: return 0
		on .LEFT: return -1
		on .RIGHT: return 1
		? warning: switch over enum Direction is not exhaustive: missing DOWN
	$
$
```

The enum does not have to be written on the subject. Dispatch helpers are
often typed `int` and switch on `Kind.X` labels; those are checked too. The
enum is inferred from the labels, unless labels from two different enums
appear (in which case there is no single set of members to check).

**Sum tags are stricter.** A switch over `m.kind` (the generated `NameKind`
enum) is an error when it misses a variant, and `_:` does not silence it. The
point of a closed sum is that adding a variant reveals every incomplete
switch; a catch-all would defeat that. An exhaustive sum switch may still have
a `_` case, but it cannot cover a missing variant.

A switch **expression** may omit `_:` when it covers every member. This is the
intended way to write a total mapping:

```ahoy
kind_name: string = switch m.kind:
	on .TEXT: "text"
	on .DATA: "data"
	on .QUIT: "quit"
$
```

For an ordinary enum, `_:` remains the escape hatch — the catch-all and the
explicit statement that you only handle some members:

```ahoy
@ dx |d:Direction| int do
	switch d:
		on .UP: return 0
		_: return 1      ? opt out: handle the rest here
	$
$
```

Switches using a range (`on 1 to 5:`) are not checked: a range can cover
members without naming them, so a "missing" report would be misleading.

## Sum payload narrowing

When the subject is `m.kind` and a case names one variant, the checker narrows
`m` inside that case. Reading a payload field that belongs to another variant
is an error:

```ahoy
switch m.kind:
	on .TEXT:
		print(m.text)      ? ok
	on .DATA:
		print(m.text)      ? error: text is not part of DATA
		print(m.data)      ? ok
	on .QUIT:
		print("quit")
$
```

A case may bind the payload fields directly. The names are aliases into the
active payload, in declaration order:

```ahoy
switch m.kind:
	on .TEXT(text):
		print(text)
	on .DATA(data, count):
		print(data[0])
		print(count)
	on .QUIT:
		print("quit")
$
```

The binding count must match the variant's payload exactly. Bindings are
supported in statement switches, not in switch expressions. The narrowing is
flow-sensitive and only applies inside the case body; pass the value to a
helper and the checker no longer knows which variant it is.

## Dedented lines still belong to the block

Indentation is cosmetic: only `$` closes a block. A statement dedented
below the block body still runs as part of it, and the compiler warns:

```text
warning: indentation is cosmetic in Ahoy (only '$' closes a block): this statement is dedented but still belongs to the 'if' block; run `ahoy fmt` or move it after '$'
```

Applies to `$` blocks and `switch` case bodies alike.

## halt / next in case bodies

`halt` and `next` work directly in `on` bodies. `next` continues the
enclosing loop; `halt` exits it — via a compiler-generated jump to the
loop end, because a plain C `break` would only exit the switch. Case heap
locals are freed before the jump. In a switch outside any loop, `halt`
just ends the case. Block-scoped defers pending at a `halt`/`next` still
run (the jump skips their block end, so they are flushed first, exactly
once); function-level defers still run once at function end. (All loop forms — counted, `to`, `until`/`while`, `in`, dict —work in case bodies, including `halt`/`next` inside loops nested there,
which target the inner loop as usual.)
