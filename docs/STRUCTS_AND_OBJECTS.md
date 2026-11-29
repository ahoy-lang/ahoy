# Struct Declarations

## Block Terminator Rule
**All struct declarations REQUIRE `$` terminator** - structs are multi-line constructs.

## Example of struct declarations
```ahoy
struct particle:
  position: vector2,
  velocity: vector2,
  rotation: float
  type smoke_particle:
	  size: float = 10.0, ? initial value set to 10.0
		alpha: float = 1.0, ? initial value set to 1.0
	 	life: float = 1.0, ? initial value set to 1.0
		max_life: float, ? initial value set to 0.0
		name: string, ? initial value set to ""
		color: color
  type wind_particle:
    direction: vector2,
    speed: float,
    size: vector2
$
```


# optional struct name following struct keyword; example:
struct particle

# example of struct initialization to make an object of type smoke_particle
smoke_particle1: smoke_particle<position:vector2|120,390|, size: 10.0, alpha: 1.0, life:1.0>


# accessing struct properties
smoke_particle1.max_life: 1.0
smoke_particle1<'max_life'>: 100.0
smoke_particle1.position.x: 1.0
smoke_particle1.position.y: 1.0
smoke_particle1<'position.x'>: 100.0

**Features:**
- a field without a default is **required** in an object literal; a field with a default is optional. C-imported structs keep C zero semantics.
- struct type inherits from the struct properties above it; so in this example smoke_particle inherits position and velocity from struct and cookie_truck also inherits position and velocity from struct
- access struct properties with dot notation or angle brackets with property name as string
- C doesnt have vector2 type so we should typedef struct for vector2 in the generated C code

# Examples of struct with syntax on one line (still requires $)
```ahoy
struct particles: position: vector2; velocity: vector2
  type smoke_particle: size: float; alpha: float; life: float; max_life: float; color: color
  type cookie_truck: direction: vector2; speed: float; size: vector2
$
```

## Field defaults

A field may declare a default value. Constructing the type with `{}` applies
every default; an object literal may override only the fields it names.

```ahoy
@ noop || void do
$

struct Registry:
  names: array[string] = []
  stamp: array[int] = [-1, 0]
  on_tick: fn|| -> void = &noop
  label: string = ""
$

a: Registry = Registry{}                 ? all defaults
b: Registry = Registry{label: "loaded"} ? names/stamp/on_tick keep defaults
```

Defaults are evaluated at each construction, so `a` and `b` get separate empty
`names` arrays; they do not share one allocation. This is the right way to give
a struct a fresh, non-zero starting state without repeating a long literal in
every constructor.

## Required fields

A field with no default is required in every object literal. A field with a
default is optional and may be omitted:

```ahoy
struct Style:
  name: string
  (bc_r, bc_g, bc_b, bc_a): float = 1.0
$

valid: Style = Style{name: "button"}
? invalid: Style = Style{}   ? error: missing required field 'name'
```

This is the same rule as function parameters: no default means the caller must
provide it. Grouped fields follow it per name: `(a, b = 2): int` requires `a`
and defaults `b`.

Imported C structs keep C zero semantics: `Font{}`, `Model{}` and similar are
not Ahoy required-field records. `struct:soa` containers and generated sum
payloads also keep their zero/constructor semantics.

## Static fields

A `#` prefix makes a field static: one value shared by every instance of the
struct, like a C++ static data member. The field is not part of the instance
layout and is not set by object literals.

```ahoy
struct Counter:
  #total: int = 0
  id: int = 0
$

a: Counter = Counter{id: 1}
b: Counter = Counter{id: 2}

Counter.#total : 41
print(Counter.#total)     ? 41
print(a)                  ? Counter{id:1, total:41}
print(b)                  ? Counter{id:2, total:41}
```

Static fields may be grouped with the ordinary grouped-field syntax. The `#`
is part of each name, so a group can be entirely static or mix the two:

```ahoy
struct Counters:
  (#total, #created): int = 0
  (#label, #note = "n"): string
  (#shared, local): float = 1.0
$
```

Rules:

- Read and write through the type name: `Counter.#total`.
- `obj.#total` is an error; use `obj.total` for instance fields.
- A static field is initialized once at load from its declaration default;
  constructing another instance does not reset it.
- Defaults are applied at program start, so array, dict, object-literal and
  named-constant defaults work as well as scalar literals.
- A static field with no default starts at the type's zero value.
- `SCREAMING_SNAKE_CASE` static fields are const and cannot be assigned.
- Static fields are not supported in `struct:soa` or nested types yet.
- There are no static methods. Methods are still called through an instance
  or declared as free functions.
