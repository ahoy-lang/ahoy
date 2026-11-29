# Persistent state, builders and low-level tool builtins

This page covers the language support added while splitting the Bell engine.
These builtins are part of the standard runtime (`source/stdlib.go`), so they
do not require a project C header.

## Function-local `static` storage

`static` declares storage that survives across calls. Scalar literals keep the
plain C form; anything that is not a C constant (arrays, dicts, structs,
strings, calls) gets an init-once guard automatically.

```ahoy
@ registry || array[string] do
	static names: array[string] = []
	return names
$

@ add_name |name:string| int do
	r: registry()
	r.push(name)
	return r.length
$
```

Rules:

- `static x: T = value` is only valid as a declaration, inside a function.
- The value expression runs once, on the first call.
- Returning a `static` name (or indexing a static array) is classified as a
  borrowed/static alias: callers do not free it.
- Assigning a fresh value to a static binding leaks the old value soundly
  rather than freeing storage that may still be referenced.
- Static storage is per function name, so two functions can both use `static n`.

This is why the engine's `xform.h`, `fidx.h`, `sidx.h`, `texstate.h` and the
profiler state could move into Ahoy.

## Package globals

Top-level variables are package globals, shared by every file in the same
`program`. They are initialized once at the start of `ahoy_main` and are never
auto-freed:

```ahoy
counter: int = 10
names: array[string] = []
greeting: string = "hi"
scores: dict<string,int> = {"a": 1}
```

Use them for state that has to be shared between files or functions. Use
function-local `static` when the storage should stay private to one function.
Globals are emitted as file-scope definitions plus `extern` declarations in
`main.h`, so multi-TU gcc/clang builds see one shared copy.

## Growable text builders

```ahoy
sb: int = sb_new()
sb_add(sb, "name=")
sb_add_int(sb, 42)
sb_add_float(sb, 1.25)       ? -> "1.25" (trailing zeros trimmed)
text: string = sb_text(sb)   ? live buffer; copy with "" + sb_text(sb)
n: sb_length(sb)
sb_clear(sb)
sb_save(sb, "out.txt")
sb_free(sb)
```

Handles are small integers from a fixed pool (64 builders). `sb_text` returns
the builder's internal buffer; copy it (`"" + sb_text(sb)`) before the next
append if it must stay stable.

## Binary files

```ahoy
bytes: array[int] = fs_read_bytes("pak.bin")   ? empty when unreadable
ok: fs_write_bytes("out.bin", bytes)
```

Each element is one byte (0..255). There is a 64 MiB read cap.

## Byte/string conversion

```ahoy
bytes: array[int] = string_to_bytes("héllo")
text: string = bytes_to_string(bytes)
```

`bytes_to_string` builds a fresh string from raw bytes; `string_to_bytes`
returns the raw UTF-8 bytes as `array[int]`. These complement
`fs_read_bytes`/`fs_write_bytes` for pak records and binary formats.

## Environment

```ahoy
home: string = env_get("HOME")   ? "" when unset
```

## Raw pointer lanes (unchecked)

For FFI buffers, pak records and C tables:

```ahoy
b: int = ptr_u8_at(p, i)
ptr_set_u8(p, i, 65)
v: int = ptr_i32_at(p, i)
f: float = ptr_f32_at(p, i)
name: string = ptr_str_at(char_table, i)   ? borrowed, never freed
```

These are deliberately unchecked. Keep them in code where the buffer size and
element type are known.

## Synchronous command capture

```ahoy
out: string = exec_capture("git status --short")   ? merged stdout+stderr
arg: string = shell_quote("path with spaces")
out = exec_capture("ls -l " + arg)
```

`exec_capture` runs through the system shell, waits for EOF and caps output at
1 MiB. `shell_quote` produces a single-quoted POSIX shell argument.

## Clipboard

```ahoy
clipboard_set("copied text")
```

When raylib or SDL is linked, the builtin uses its clipboard API. Otherwise it
falls back to `clip` (Windows), `pbcopy` (macOS), `wl-copy`, `xclip` or `xsel`.

## Retired C headers in Bell

With the features above, these headers were deleted from `bell/engine`:
`tileb64.h`, `text_util.h`, `xform.h`, `fidx.h`, `sidx.h`, `texstate.h`,
`perf.h`, and `tools/gdfile.h` (the transpiler now uses the same builtins).
