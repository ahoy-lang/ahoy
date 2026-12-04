# Generics in Ahoy

Ahoy has no runtime type information. Generic functions are **monomorphized**:
the backend emits one C function per distinct tuple of argument types at the
call site. There is no boxing and no runtime tag.

## Implicit generics (prototyping)

Omit a parameter type and it becomes a generic type variable inferred from the
call. An inferred return type is written `infer`:

```ahoy
@ add |a, b| infer do
  return a + b
$

x: add(10, 20)     ? emits add__gen_int_int
y: add(1.5, 2.5)   ? emits add__gen_float_float
```

## Named generics

Declare type variables on the function with `[T, U]` and use them in
parameters and the return type:

```ahoy
@ pair[T, U] |a:T, b:U| T do
  return a
$

p: pair("name", 42)
```

Repeated uses of the same variable must agree: `pair[T] |a:T, b:T| T` called
with `(1, "x")` is an error.

Generic functions and generic struct methods are monomorphized. A generic
function or method used as a function value (`&f`) cannot be specialized
without a target type and is not supported yet.

## `any` is not a generic

`any` is deprecated. It now means a raw `intptr_t` slot (an address), with no
type tag. Use it only for low-level pointer interop, and prefer an omitted
parameter type or `[T]` when you mean "any type". The compiler warns when it
sees `any`.

## Generic structs and collections

Structs can declare type parameters with the same `[T]` syntax as functions:

```ahoy
struct Box[T]:
  value:T
$

struct Pair[K, V]:
  key:K
  value:V
$

struct Queue[T]:
  items:array[T]
$
```

Use an explicit concrete spelling in an annotation. The constructor keeps the
bare spelling; the checker uses the annotation to choose the specialization:

```ahoy
@ main || do
  b: Box[string] = Box{value: "hi"}
  p: Pair[string,int] = Pair{key: "a", value: 7}
  q: Queue[int] = Queue{items: []}
  print(b.value)
  print(p.key)
  print(q.items)
$
```

A generic struct field can refer to another generic struct
(`inner:Box[T]`) and to container types (`items:array[T]`). Nested constructor
literals inherit their field's concrete type:

```ahoy
struct Nested[T]:
  inner:Box[T]
$

n: Nested[int] = Nested{inner: Box{value: 5}}
```

Methods may use a generic receiver. The code generator clones the method for
every concrete receiver tuple:

```ahoy
@ (q Queue[T]) push |v:T| void do
  q.items.push(v)
$

@ (q Queue[T]) size || int do
  return q.items.length
$
```

### Constraints

A type parameter can list the concrete types it accepts. Use `|` between
alternatives; the constraint names may be concrete spellings or the aliases
`numeric`, `integer`, `string`, or `any`:

```ahoy
struct Nums[T: numeric]:
  value:T
$

@ twice[T: numeric] |x:T| T do
  return x + x
$
```

`Nums[string]` and `twice("x")` now fail at compile time with the parameter
name, the supplied type, and the allowed set.

### Current limits

* Generic parameters are monomorphized. Only explicitly annotated uses
  (`Box[int]`) and constructor literals in those annotations are specialized;
  a bare `Box` with no annotation is not inferred from its fields.
* Generic structs do not have a runtime tag or a single erased representation.
* Mixed generic/typed parameter lists (`|x:T, factor:float|`) and default
  arguments on generic functions are rejected with a clear diagnostic rather
  than emitted as an unspecialized C function.
* Generic function values (`&f`) are still unsupported (they need a concrete
  target type).
