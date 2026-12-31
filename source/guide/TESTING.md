# Testing with `ahoy test`

`*_test.ahoy` files are ordinary Ahoy programs. `ahoy test [paths]` finds
them under the given paths (default `.`), compiles each file once, runs it,
and checks the exit code plus the `?` directive comments. Directives may sit
anywhere in the file; by convention they are at the top.

## Directives

| Directive | Meaning |
|---|---|
| `? expect: text` | the output must contain `text` |
| `? expect-not: text` | the output must not contain `text` |
| `? expect-line: exact` | one output line must equal `exact` |
| `? expect-exit: N` | expected exit code (default `0`) |
| `? timeout-ms: N` | per-run timeout (default `30000`) |
| `? seeds: N` | run the test `N` times with `AHOY_TEST_SEED=0..N-1` (default `1`) |
| `? skip: reason` | report `SKIP` and do not compile or run the test |
| `? tag: name` | attach a tag for `-tag` / `-skip-tag` (repeatable) |

```ahoy
? expect: hello
? expect-exit: 0
@ main || do
    print("hello")
$
```

`? seeds: N` repeats the same binary with a different `AHOY_TEST_SEED` in
its environment. `test_seed()` returns that value (0 when unset), so tests
can seed the shared random stream and report which run failed:

```ahoy
? seeds: 16
@ main || do
    srand(test_seed())
    r: int = randi(0, 99)
    assert r >= 0 and r <= 99
$
```

A failure reports `seed 7/16: ...`; rerun one seed with
`ahoy test path -seed 7`, override the count with `-seeds N`, or select by
tag with `-tag slow` and exclude with `-skip-tag slow`.

```ahoy
? skip: waiting on issue 12
? tag: slow
? expect: nope
@ main || do
    print("not run")
$
```

## What a test build enables

`ahoy test` compiles each test with:

- `-checked-arith`: integer overflow and division by zero trap instead of
  wrapping, so arithmetic bugs fail the test with a file/line message.
- `-D TEST`: `#if TEST then ... else ... $` can swap test-only behavior
  (fake clocks, smaller tables) without affecting normal builds.

```ahoy
? expect: test clock
@ main || do
    #if TEST then
        print("test clock")
    else
        print("real clock")
    $
$
```

`assert cond` reports `RUNTIME ERROR: assertion failed at file:line in
function: <source text>` and, for simple comparisons, the two operand
values (`left: ...`, `right: ...`). A failure exits 1.

## Flags and exit codes

| Flag | Effect |
|---|---|
| `-run REGEX` | only tests whose path or file name matches |
| `-jobs N` | compile/run up to N tests in parallel |
| `-seed N` | run only seed N of a seeded test |
| `-seeds N` | override the `? seeds:` count for every test |
| `-tag a,b` | only tests with one of these tags |
| `-skip-tag a,b` | exclude tests with these tags |
| `-list` | list matching files without running |
| `-v` | show output for passing tests |
| `-json` | JSON report (`total`, `passed`, `failed`, `skipped`, per-test results) |

Exit codes: `0` when every selected test passed or was skipped, `1` when a
test failed, and `2` for usage errors or when the path/`-run`/`-tag` filters
match no tests (so "wrong filter" is distinguishable from "red test").

## Warnings

`ahoy test` warns on stderr about a test that has no `? expect*` directive,
no `assert`/`exit`/`panic`, and no imported helper — such a test can only
fail by exiting non-zero. Skipped tests are exempt.

`libs/test.ahoy` in the compiler repo has optional `test_eq_int`,
`test_eq_str`, `test_ok`, `test_near` and `test_done` helpers that print
`PASS`/`FAIL` and make `test_done` exit non-zero on failure; import it from a
test program when you want named checks printed to the output.
