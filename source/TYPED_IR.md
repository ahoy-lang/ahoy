# Typed IR backend

Ahoy now has a separate, experimental backend selected with `-typed-ir`:

```text
Ahoy source -> parser AST -> typed IR -> portable C11 -> TCC / GCC / Clang
```

The existing AST-to-C generator remains the default and is not modified by
this path. Unsupported typed-IR constructs fail explicitly; the compiler never
silently falls back to the legacy generator.

## CLI

```bash
# Compile and run through the typed-IR backend
ahoy -f program.ahoy -typed-ir -r

# Inspect the generated C
ahoy -f program.ahoy -typed-ir -emit-c -emit-c-out program.c

# Optimized release build
ahoy -f program.ahoy -typed-ir -release -r
```

`-typed-ir` currently cannot be combined with `-sea`, `-hotreload`, or
`-coldreload`. Parse caching may still be used with `-cache`, but generated-C
and linked-executable caches are bypassed so a legacy binary can never be
served to a typed-IR build.

## IR shape

The first implementation is a **typed structured IR**, not SSA yet. Every
expression carries a canonical scalar type, and source syntax is normalized
into a small set of operations:

- literals and local variables,
- unary and binary operators,
- direct function calls,
- declarations and assignments,
- `return`,
- `if` / `elif` / `else`,
- `while`,
- integer `loop start to end`,
- `halt` / `next`.

This is intentionally smaller than the parser AST. It contains no pipes,
indentation, comment syntax, or source-level declaration variants. A future
SSA construction pass can consume the same typed operations without changing
the C11 backend interface.

## Supported language subset

The initial backend supports self-contained scalar programs:

- explicit scalar parameter and return types,
- `int`, fixed-width integers, `float`/`double`, `f32`/`f64`, `bool`, `char`,
  and `string`,
- local variables and reassignment,
- user function calls, `print`, and the `ahoy(...)` print alias,
- arithmetic, comparisons, equality, boolean operators, and integer bitwise
  operators,
- ternaries and short-circuit `and` / `or`,
- structured branches and loops.

Not supported yet:

- arrays, dictionaries, buffers, views, or SoA columns,
- structs, enums, sums, contracts, methods, or function values,
- globals or static locals,
- default or named parameters,
- multiple return values,
- f-strings or string concatenation,
- C imports, tasks, defer, switch, goto, or lambdas.

These fail with a source-positioned `typed IR does not support ...` error.

## C11 guarantees

The C11 emitter uses only ISO C11 constructs. In particular it does not emit:

- GNU statement expressions `({ ... })`,
- `__typeof__`,
- empty initializers `{}`,
- implicit function declarations.

Complex expressions are evaluated into explicitly typed temporaries. Argument
and operand preludes preserve left-to-right evaluation, and `and` / `or` /
ternaries preserve conditional evaluation without GNU extensions.

Tests compile emitted C with:

```bash
gcc -std=c11 -pedantic-errors -Wall -Wextra -Werror
```

The sample pipeline has also been compiled and run with Clang in strict C11
mode and with TCC.

## Adding a feature

1. Add the typed operation to `internal/typedir/ir.go`.
2. Lower the relevant AST nodes in `internal/typedir/lower.go`, including type
   checks and source positions.
3. Emit standard C in `internal/typedir/c11.go`.
4. Add a lowering test and an end-to-end strict-C11 compile/run test.
5. Keep unsupported syntax explicit until the full semantics are implemented.

The legacy generator remains available for the complete language while this
backend grows feature by feature.
