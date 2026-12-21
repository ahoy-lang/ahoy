# Fixed-width integers and checked arithmetic

Ahoy's numeric integer family is `int` (32-bit), `i8`, `u8`, `i16`, `u16`,
`i32`, `u32`, `i64`, `u64`, plus pointer-sized `intptr_t`/`size_t` on the
FFI side. `int` keeps C ABI compatibility; fixed-width types map directly to
`int8_t` … `uint64_t` in generated C. Use `i64(x)`, `u32(x)` (or the pipe
form `i64|x|` if you prefer) to convert explicitly.

## Defaults (no flag)

* Arithmetic uses the target C compiler's integer semantics. Narrow
  operands promote inside an expression (so `u8(250) + u8(10)` computes 260
  as an `int`-promoted expression); assigning or casting the result to a
  fixed-width type narrows it to that width. On supported two's-complement
  targets, unsigned/narrow narrowing wraps modulo the type's range.
* Division or remainder by zero is undefined/unchecked, exactly like C.
* Integer constant expressions that overflow their declared type are
  rejected at compile time regardless of this flag (for example
  `x: u32 = 4294967295 * 2`).

## `-checked-arith`

```bash
ahoy-bin -f main.ahoy -checked-arith -r
```

With `-checked-arith`, every binary `+ - * / %` whose operands/results are
`int` or one of `i8 u8 i16 u16 i32 u32 i64 u64` is routed through range-
checked runtime helpers of that exact width. Overflow, unsigned underflow,
signed `MIN / -1`, `MIN % -1`, and division/remainder by zero print

```
RUNTIME ERROR: integer <operation> overflow or division by zero
```

and exit nonzero. Floating-point (`float`/`f32`/`f64`) and string
concatenation are unchanged. The flag is intended for debug/CI builds: the
helpers are small functions in the generated runtime and cost a call per
checked operation.

## Explicit builtins

The same checks are available at specific call sites without enabling the
flag. They always trap (same diagnostic and exit status) regardless of
`-checked-arith`:

| type | builtins |
|---|---|
| `int` | `checked_add(a, b)`, `checked_sub(a, b)`, `checked_mul(a, b)`, `checked_div(a, b)`, `checked_mod(a, b)` |
| fixed width | `checked_<op>_<width>(a, b)` for `op` in `add sub mul div mod` and `width` in `i8 u8 i16 u16 i32 u32 i64 u64` |

Example:

```ahoy
a: u8 = u8(250)
b: u8 = u8(10)
? u8 arithmetic narrows on assignment when unchecked
c: u8 = a + b
? explicit check traps here instead of wrapping
sum: u8 = checked_add_u8(a, b)
```

`checked_<op>_int` is accepted as an alias for the plain `int` forms.

## Coverage

`source/checked_arith_test.go` runs a corpus matrix over `int` plus all
eight fixed widths × all five operations: in-range results, overflow/range
failures and zero-divisor cases are exercised both through `-checked-arith`
and through the explicit builtins, with the flag off. It also verifies the
default build emits no operator instrumentation and preserves unchecked
unsigned narrowing.
