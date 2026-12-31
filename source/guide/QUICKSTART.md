# Ahoy Quick Start

```bash
# Build the compiler (Go 1.27+, a C compiler for release builds)
./build.sh

# Check a file without compiling
./ahoy-bin -f hello.ahoy -lint

# Compile and run (debug mode uses the embedded TCC)
./ahoy-bin -f hello.ahoy -r
```

## Minimal program

```ahoy
@ main || do
    print("Hello, ahoy!")
$
```

- Blocks open with `do`/`then`/`:` and close with `$` (indentation is cosmetic;
  `ahoy fmt` aligns it).
- Functions: `@ name |params| returnType do ... $`. A function with no
  parameters still writes the empty pipes: `@ main || do`.
- Calls use parentheses: `print(x)`, `f(a, b)`, `xs.push(1)`. Calls can nest.
- Variables: `x: 42` declares (inferred), `x: int = 42` declares typed,
  `x = 43` reassigns. Constants: `MAX:: int = 10`.
- Equality is `is` / `is not`; boolean logic is `and` / `or` / `not`;
  bitwise is `&`, `|`, `~` (xor), `!` (not), `<<`, `>>`.
- Output is `print(...)` (there is no `ahoy(...)` print alias). `ahoy f(args)`
  starts a task.
- Strings interpolate with `f"value={x}"`. Length is `length(x)` or `x.length()`;
  copy with `x.dupe()`.

## Better commands

```bash
ahoy check .            # lint a file, directory or ahoy.toml project
ahoy check . --json     # schema 1 JSON: codes, ranges, fixes
ahoy test               # run *_test.ahoy files (see docs/TESTING.md)
ahoy guide errors       # offline docs; `ahoy guide --list` shows topics
ahoy fmt .              # format in place; `ahoy fmt --check .` in CI
ahoy doc print          # symbol lookup (stdlib + current program)
ahoy new mygame         # starter project
```

Testing directly: a `*_test.ahoy` file is a normal program with expectation
comments parsed by `ahoy test` (`? seeds: N`, `? skip:` and `? tag:` add
seeded runs, skipping and tags; tests build with `TEST` defined and
`-checked-arith`):

```ahoy
? expect: 42
@ main || do
    print(42)
$
```

## Compiling from source

```bash
cd source
go build -o ../ahoy-bin .     # not `go run main.go` (many files in package main)
go test ./...
```
