# CPU profiling (`-profile`)

Ahoy has an opt-in, gprof-based CPU profiler for benchmarking. It costs
nothing unless enabled: ordinary builds never pass `-pg` and never link the
profiling runtime.

## Usage

```bash
./ahoy-bin -f game.ahoy -profile
./ahoy-bin -f game.ahoy -profile -profile-top 50
```

- `-profile` implies `-r` (the program must run to produce samples).
- It forces gcc/clang with `-pg -O0 -g -fno-inline -fno-omit-frame-pointer`.
  TCC has no profiling hooks and is not used for profile builds.
- After the run it prints the top functions from the gprof flat profile and
  writes the full report to `output/<name>.gprof.txt`.
- `-profile-top N` controls the printed rows (default 25; `0` prints the full
  flat profile).
- `-profile` cannot be combined with `-race`, `-show_leaks`, `-hotreload`,
  `-coldreload`, `-cache`, `-sea`, or `-target`.

## What the report means

The columns are gprof's flat profile:

```text
 %   cumulative   self              self     total
time   seconds   seconds    calls  ms/call  ms/call  name
```

- **self seconds** is time spent in the function itself.
- **calls** is the call count (when gprof can count it).
- **total ms/call** includes callees; `ahoy_main` is the whole program.

`-O0 -fno-inline` keeps the generated `Type_method` and ordinary Ahoy function
boundaries visible. A release `-O3` build will inline many of them, so use this
report to find hot functions, then benchmark the fix with `-release`.

## Limits

- gprof samples at ~10 ms. Very short runs produce coarse or empty reports;
  run several seconds, or use an uncapped mode (`BELL_UNCAPPED=1` for Bell).
- It profiles the main thread's CPU time; worker-thread detail is limited.
- Runtime/C library functions (raylib, libc, stb) may dominate the list; that
  is often exactly the answer you want.
- There is no web UI or stack-trace flame graph. The report is a flat profile
  plus the generated call graph in the saved file.

## Bell

```bash
cd bell
./run.sh -profile shot 2d
./run.sh -profile shot demos/soa
```

`run.sh -profile` passes the flag through to `ahoy-bin`, and the full report
lands in `bell/output/<name>.gprof.txt`. Bell also has its own manual
`BELL_PROF_FUNCS` pass timer (`engine/game_profiler.ahoy`); use that for
per-frame pass breakdowns and `-profile` for function-level CPU costs.
