# Allocation-safety hardening: compile time and debug runtime profile

Measured on this machine with the default debug (tcc) backend.

Method:

- compile: `/usr/bin/time -f "%e" ./ahoy-bin -f ../bell/editor/main.ahoy -emit-c` (3 runs), and the same with `-lint`
- debug runtime (allocation-heavy): 200,000 `array.push` + 30,000 string concatenations, timed with `time.now()` inside the program (3 runs)
- debug runtime (engine): `bell/run.sh shot 2d` wall time (90 headless frames, 3 runs)

| Measurement | Baseline | After phases 1–3 | Final (phases 1–4) |
|---|---|---|---|
| emit-c (Bell editor, 28 files) | 0.34 / 0.35 / 0.34 s | 0.33 / 0.34 / 0.33 s | 0.33 / 0.34 / 0.33 s |
| lint (Bell editor) | 0.70 / 0.70 / 0.69 s | 0.70 / 0.70 / 0.70 s | 0.69 / 0.71 / 0.72 s |
| alloc-heavy debug runtime | 0.0111 / 0.0122 / 0.0117 s | 0.0125 / 0.0122 / 0.0117 s | 0.0120 / 0.0121 / 0.0113 s |
| Bell 2D shot (90 frames) | 2.35 / 2.29 / 2.36 s | 2.32 / 2.31 / 2.33 s | (unchanged build path) |

Opt-in `-checked-arith` on the same allocation-heavy program:
0.0121 / 0.0119 / 0.0126 s — roughly 3–4% over the default build, which is
expected because every `int` operation in the loop calls a range-check helper.

Phase 5 (pointer-sized container counts): array/view/buffer/column/dict
headers, index helpers and internal iteration counters now use `size_t` /
`intptr_t` in emitted C. `emit-c` after this change: 0.35 / 0.33 / 0.35 s,
still within the noise of the baseline above. Signed pointer-sized indices are
used (`intptr_t`, not `ptrdiff_t`) because the sea backend's C parser rejects
`ptrdiff_t` in prototypes. The language's `int` remains 32-bit for C ABI
compatibility; `size_t`/`i64`/`u64` values now require an explicit `int(...)`
conversion before being stored in an `int`.

The typed-IR backends follow the same rule on their own targets: the C11
backend already used `size_t` counts; LLVM now uses i64 length/index helper
signatures (its runtime structs were already `{ptr, i64, i64}`) and widens
loop counters to i64. WASM targets wasm32, where pointers and `size_t` are
32-bit, so its i32 counts are already pointer-sized; wasm64 would need i64
host imports and a new linear-memory layout.

Conclusion: checked allocation primitives, fail-loud size validation, constant
overflow detection, pointer-sized container counts and the default-off checked
arithmetic mode cost nothing measurable at compile time. Default runtime
performance is within noise of the baseline; the opt-in arithmetic checks have
a small, explicit cost and are intended for debug/CI builds, not shipping
builds.
