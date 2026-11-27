# SIMD tokenizer experiment

Question: does using Go 1.27's experimental `simd` package make the Ahoy
compiler faster? Tested against the Bell editor build (28 package files,
~2.2 MB of Ahoy source) on an AMD Ryzen 9 5900X (AVX2, no AVX-512), Go 1.27.2.

## What was tried

`pkg/tokenizer.go` was split so the byte-run scans (identifier, quoted string,
raw string) called a helper. A `//go:build goexperiment.simd` file implemented
those helpers with portable `simd.Int8s` vectors (16/32/64-byte lanes chosen at
startup), while `//go:build !goexperiment.simd` kept the scalar loops. Scans
vectorised only when a full vector was available and fell back to scalar for
the tail; broadcast constants were built once in `init`.

This was reverted: the vector path is slower on this corpus. The scalar loops
are already branch-predictable, and Ahoy tokens are short.

## Measurements

Tokenizing the editor + engine sources (`BenchmarkTokenizeEditor`):

| build | median | throughput |
|---|---|---|
| scalar (`GOAMD64=v1`) | 23.1 ms | ~99 MB/s |
| SIMD (`GOEXPERIMENT=simd`) | 28.4 ms | ~79 MB/s |

SIMD was ~22% slower. Microbenchmark of a single scan gives the reason
(ns per scan, AVX2 32-byte vectors):

| run length (bytes) | scalar | SIMD | winner |
|---|---|---|---|
| 3 | 12.9 | 24.4 | scalar |
| 5 | 16.5 | 24.5 | scalar |
| 8 | 22.0 | 25.0 | scalar |
| 12 | 29.6 | 25.0 | SIMD |
| 20 | 44.2 | 27.5 | SIMD |
| 32 | 68.9 | 39.7 | SIMD |
| 64 | 142.8 | 57.2 | SIMD |

Break-even is around 10–12 bytes. The real corpus has mean identifier length
4.96 bytes (median 4, p90 9, max 31) and mean string length 11.7 bytes
(median 8, p90 23), so almost every token pays vector setup for a scalar-sized
run. The rest of the frontend (AST allocation, maps, GC) is branchy and does
not vectorise; `strings.Split`/`IndexByte` inside the tokenizer already use the
runtime's SIMD assembly.

End-to-end compiler frontend (load+parse+lint+codegen, median of 12 pinned
runs, no C compile):

| build | frontend | compiler CPU |
|---|---|---|
| baseline (`GOAMD64=v1`) | 233.1 ms | 1310 ms |
| SIMD (`GOEXPERIMENT=simd`) | 233.0 ms | 1314 ms |
| `GOAMD64=v3` | 227.1 ms | 1282 ms |
| `GOAMD64=v3` + SIMD | 230.0 ms | 1300 ms |

## What was kept

Nothing performance-related: the compiler stays on Go's default `GOAMD64=v1`
baseline so the binary runs on any x86-64 CPU. `GOAMD64=v3` (AVX2) measured
~1.5–2.6% faster end to end, but a v3 binary crashes with SIGILL on machines
without AVX2, and ~2% is not worth narrowing hardware support. It remains an
explicit opt-in for local builds (`GOAMD64=v3 ./build.sh`); release and default
builds stay portable.

The benchmark harness remains in `source/zz_tokenize_bench_test.go` for future
scanner work:

```bash
cd source
go test -run '^$' -bench BenchmarkTokenizeEditor -benchtime=3s .
```

The SIMD helper files described above are not in the tree (they were reverted
after measuring the regression); only the benchmark and these notes remain.
