# Error handling in Ahoy: `(value, error)` with `null` for ok

*Ahoy has no exceptions, no `Result`/`Option` type, and no `try`/`catch`.
This is the whole error-handling story: a Go-shaped convention built from
features the language already has (multi-return, `null`, `if`, guard clauses).*

## The rule

A fallible function returns its value **and a value of the dedicated `error`
type**, with **`null` meaning ok**. The `error` type is the only marker the
checker reads; a function name ending in `_try` is just a style choice.

```ahoy
@ load_text |path:string| string, error do
    if not fs_exists(path) then
        return "", "missing file"
    $
    body: fs_read_text(path)
    if body is "" then
        return "", "unreadable file"
    $
    return body, null
$
```

An ordinary `(value, string)` pair is *not* an error — it could be a label,
a path, anything. Only the second return's `error` type makes a function
fallible. `error` has the same C representation as `string` (`char*`), so
printing or concatenating an error needs no cast.

## Callers

Unpack with `:=`, then branch on the error. Three shapes, all equivalent —
pick the one that reads best at the site:

```ahoy
? 1. error-first (Go shape): handle the failure, keep the happy path flat
body: string = ""
err: error = null
body, err := load_text("level.scene")
if err then
    log(err)
    return
$
use(body)

? 2. success-continuation: proceed only when there is no error
body2: string = ""
err2: error = null
body2, err2 := load_text("level.scene")
if not err2 then
    use(body2)
$

? 3. guard clause: early exit, flat instead of nested
text: string = ""
probl: error = null
text, probl := load_text("level.scene")
guard probl is null else return $
use(text)
```

Stdlib fallible calls work exactly the same way, namespaced or bare:

```ahoy
lines: array[string] = []
err: error = null
lines, err := os.open_file("day1.input")
guard err is null else return $
loop line in lines do
    loop ch in line do
        ? one character at a time
    $
$
```

`os.open_file(path)` reads the whole text file into fresh lines and closes it
before returning, so there is no file handle to leak or `defer` to write.
CRLF endings are normalised, and a trailing newline does not add an empty
line. On failure `lines` is empty and `err` is a message.

## Why `null` and not `""`

An empty string is **truthy** in Ahoy: conditions test for null, and `""`
is a non-null pointer. So the error slot has exactly one ok-value:

| success value | `if err` | `if not err` | `err is null` |
|---|---|---|---|
| `null` | false (skip handler) | true (proceed) | true |
| `""` | **true (wrong branch!)** | **false (wrong branch!)** | false |

Returning `""` for ok reads as *error present* everywhere. The checker
rejects `return value, ""` from a function whose second result is `error`.

## What not to do

- **Do not hide a fallible call inside another call.** Nested calls and method
  chains are legal expressions now, but a `(value, error)` pair must be named
  and checked before its value is used — `guard err is null else return $`.
- **Do not use `""` as ok** — it is truthy. Success is always `null`.
- **Do not invent a `Result` struct** with `ok/value/err` fields. Without type
  parameters it is either `any`-typed (worse than a second return) or
  duplicated per value type (worse than the convention). The second return
  value *is* the Result.
- **Do not add `_try` just to make the checker care.** It no longer does
  anything: `(T, error)` is enough.

## Checklist for a new fallible function

1. Return `(T, error)`: value first, error second.
2. Every failure `return` yields a message; every success `return` yields
   `null` as the error.
3. At the call site, unpack with `:=` and check before use — `if err then`,
   `if not err then`, or `guard err is null else return $`.

## Uniform helper module

`libs/result.ahoy` wraps the convention without hiding it — there is still no
wrapper allocation and the value/error pair is exactly the function result:

<!-- doc-check: skip -->
```ahoy
import "libs/result.ahoy"

body, err := load_text("level.scene")
guard result_ok(err) else return $
text: string = result_or(body, "default", err)
if not result_expect(err, "load_text") then return $
```

`result_ok(err)` / `result_err(err)` / `result_or(value, fallback, err)` /
`result_expect(err, context)` cover the Result side. The Option side uses
`null` as None (`option_is_some(value)`, `option_is_none(value)`,
`option_or(value, fallback)`, `option_expect(value, context)`); an empty
string is still a present value because only `null` is falsy. The module has
runtime coverage in `test/user/error_handling_test.ahoy`.

## Checker enforcement

* Signature-inferred: only a second return of `error` is fallible. Plain
  `(bool, string)` pairs like `ok, label := pair()` are ordinary multi-returns.
* `return value, ""` from an error-returning function is an error (empty
  string is truthy and would read as a failure).
* A fallible call whose error is bound to a name must be checked before the
  function returns: unchecked `err` is an error; using the value before the
  check is a warning. `_` in the error slot discards the check explicitly.
  Namespaced stdlib calls (`os.open_file`, `std.read_json`) are covered too.
  See `test/input/try_guard.ahoy` and `test/input/open_file.ahoy`.
