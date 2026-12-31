# Bend → Ahoy: what transfers, what doesn't

*2026-11-22. Research note on Bend 2 (BendTT + BendRT) and what, if anything,
Ahoy should borrow. Sources at the end.*

> **Implementation status (2026-11-22):** the practical pieces from this memo
> are now in the language: `contract` + receiver methods (with generated callback tables),
> non-owning `view[T]` slices, and `struct:soa` containers. See
> `docs/CONTRACTS_VIEWS_SOA.md` for the shipped syntax, semantics and tests.

## Bottom line

Bend's two headline features are not independent features. They are
consequences of one global design choice: **all running code is pure, affine,
terminating, and allocation-explicit**, with a separate erased/dead world for
types and proofs. That design buys Lean-like proofs and whole-program GPU
execution, but it costs a lot: closures are call-once, `map(f, xs)` is
rejected, recursion must shrink, FFI is outside the guarantees, and **nothing
about F32 can be proven**.

Ahoy is the opposite bet: mutable game state, raylib/C interop, fast `tcc`
iteration, closures, floats, arenas. Porting BendTT or BendRT wholesale would
mean becoming a different language. I would not do that.

What *does* transfer is the **shape** of Bend's solution: define a restricted
fragment for the property you want, and keep the rest of the language
unrestricted. For Ahoy:

1. **Laws as executable specifications plus finite-state model checking** —
   not a proof assistant. Highest value per unit of work, and it maps directly
   to Bend's `LAWS.bend` workflow.
2. **A pure / sendable fragment** shared by laws and GPU: no FFI, no globals,
   no allocation (or restricted), only flat data. Build the checker once.
3. **A GPU kernel DSL over flat buffers**, not whole-language GPU. Target one
   backend and one workload first.
4. **Smaller steals**: ghost/erased code, `Data`-like sendability, templates,
   fail-closed checking, human-owned laws + AI-owned code.

Do **not** port: dependent types, affine-by-default, termination checking of
game code, the IO monad, the task cube, whole-language GPU, or one-C-file
compilation.

The design assumptions are almost opposite:

| Dimension | Bend | Ahoy |
|---|---|---|
| Running code | Pure, affine, total | Impure, mutable, general |
| Memory | One heap; affinity places frees | Arenas, autofree, move/dupe |
| Effects | `IO` datatype | Direct FFI / raylib |
| Parallelism | Task cube; equal-work forks | Thread pool, race checker, `parloop` |
| GPU | Whole language via Metal/CUDA | Shaders/particles; no general compute |
| Verification | Dependent types + kernel | `assert`/`guard`, null narrowing, tests |
| Iteration | Native compile is slow; JS fast | `tcc`, ~65 ms for ~6k lines |

That table is the whole argument. Bend's features are coherent because every
row is restricted. Ahoy's features are coherent because the rows are not.

---

## 1. What Bend actually is

### 1.1 BendTT: an affine dependent type theory

BendTT is the core calculus. Its unusual combination is:

- `Type : Type`, impredicative function types, no universe hierarchy.
- Datatypes may have negative occurrences (a field that is a function over the
  datatype itself).
- These are normally inconsistent (Girard, Curry), but BendTT stays consistent
  because **live code is affine**: a variable is used at most once, and only
  values of kind `Data` (first-order: labels, pairs, equality proofs) may be
  copied. Functions are never copyable. Types and proofs are *dead* code, so
  they may mention a variable many times and may even loop.
- Recursion must descend structurally. Mutual recursion is not allowed.
- A law is a type; a proof is a `def` of that type. Equality is
  `{a == b : T}`; `{==}` proves it by conversion; `%e : P` rewrites with an
  equation. There are no tactics.

A small example makes the shape concrete:

```bend
law add_zero:
  for x: Nat
  {Nat.add(x, 0n) == x : Nat}

def add_zero(x):
  match x:
    case 0n:
      {==}
    case 1n+p:
      %add_zero(p) : {1n+Nat.add(p, 0n) == 1n+_ : Nat}
      {==}
```

The proof is an ordinary program: `match` splits the goal, the recursive call
is the induction hypothesis, and `%` rewrites with an equation. This is
AI-friendly because there is no tactic language to learn.

The consistency argument is short and elegant: if a live definition had the
empty type, it would terminate (affinity rules out copying work that is still
to be done), evaluation preserves types and does not get stuck, and no value
has the empty type. The Lean mechanization is ~4,000 lines and covers the
kernel, not the parser or the compiler's translation into it.

**The price is visible in the guide**: `map(f, xs)` is rejected because `f` is
used twice (once applied, once passed to the recursive call). Workarounds are
templates (`~f`, compile-time substitution), a top-level definition name, or
rewriting the loop as its own definition with the captured value as a `+`
parameter. Closures can be called at most once. Church numerals don't work.
A server loop needs a fuel `Nat`. Two mutually recursive functions become one
function with a selector argument.

For a game language, that is a non-starter as a global discipline. It is
acceptable *inside* a pure model or a GPU kernel, which is the useful part.

### 1.2 BendRT: a parallel runtime for CPUs and GPUs

BendRT compiles the whole program to one C file and runs the same code on one
thread, CPU threads, or the GPU through Metal/CUDA. The design:

- **Affinity places the frees.** A match consumes its scrutinee; a forked task
  owns its arguments; sharing exists only where the compiler placed a counted
  share or a borrow. No GC.
- **Flat evaluator.** Every definition becomes a segment of one worklist
  function; no C call stack for user code. The same C file is the shader.
- **Task cube.** A 128×128 grid of rings; forks grow along rows, work drains
  along columns; no work stealing, no shared queue, no lock. The price is a
  **contract**: forks must split work evenly. The runtime does not repair an
  unbalanced split.
- **Two marks.** `a b = f(x) g(y)` is a parallel let; `f!(x)` runs on the GPU
  at a sequential point. Nothing else creates parallelism.
- **One heap.** Host and device address the same words where memory is
  unified; otherwise explicit spans. CPU and GPU never compute at the same
  time.

Reported results on an M4 Max: sequential within 0.8–1.5× of hand-written C;
16 threads 8.8–12.1× over one; GPU up to 67× on uniform numeric work. But the
GPU **loses to 16 threads** on divergent work: n-queens 1.24 s on GPU vs
0.46 s on 16 threads; symbolic regression 0.54 s vs 0.29 s. The paper is
honest about the bimodality.

### 1.3 The fine print that matters for Ahoy

- **F32 is axiomatic.** "Nothing about floating point can be proven." Laws are
  about Bend's semantics, and backends can still differ (e.g. NaN). Games are
  float-heavy; a proof system would not cover the core of a 3D game.
- **Laws prove a pure model, not the running game.** Bend's flagship demo
  proves properties of `Game.replay` and a board *string*; the window, input,
  and rendering loop are outside the proof. The demo game is 194 lines; its
  proof is 485 lines, including a hand-rolled Boolean-reflection kit. The Pong
  demo's two simple state laws need 57 lines of proof. The proofs are
  AI-written, but they are not free.
- **FFI and `@unsafe` are outside the guarantees.** A game with raylib/SDL
  bindings would sit mostly outside a Bend-style proof.
- **The checker is fast because it has no tactics and almost no inference.**
  It is also incomplete: conversion can be exponential, and it rejects on a
  step budget. Sound, but not a magic oracle.

**Lesson:** Bend's guarantees are real, but they are guarantees about a
carefully restricted program. Ahoy can have the same kind of guarantees only
inside a similarly restricted fragment. That is fine — games have natural
fragments (rules, grids, inventories, save/load, kernels) and unnatural ones
(rendering, physics, input, FFI).

---

## 2. Feature-by-feature fit

| Bend feature | What it buys | Fit in Ahoy | Verdict |
|---|---|---|---|
| `LAWS.bend` + `PROOF.bend` workflow | Human-owned specs, AI-owned proofs, one gate command | Excellent as a *workflow*; proofs themselves are a separate question | **Adopt the workflow** |
| Dependent types / equality / rewrites | Machine-checked theorems over pure total code | Conflicts with mutable state, FFI, floats, game loops | **Do not adopt globally**; optional pure fragment only |
| Affine live code / `+` / `-` quantities | No GC, in-place reuse, race-free parallelism | Ahoy already has `own`, move/dupe, borrows, race checking; full affinity would be too invasive | **Borrow selectively** (`sendable`, `ghost`, strict mode) |
| Kind `Data` (copyable first-order values) | A precise boundary for what may be copied/shared | Maps directly to GPU/task/serialization boundary | **Adopt as `sendable`/`pod`** |
| Structural recursion + termination | Soundness of proofs | Game loops, servers, FFI need general recursion | **Only in law/kernel fragment** |
| `!` GPU call + parallel let | Ergonomic offload, fork/join | Whole-language GPU is not portable; kernel subset is | **Borrow ergonomics, not runtime** |
| Task cube / no work stealing | Contention-free scheduler, GPU-friendly | Games are irregular; Ahoy's pool + race checker is better suited | **Do not adopt** |
| One C file / flat evaluator / one heap | Same code on CPU and GPU | Ahoy's C interop and separate compilation are strengths | **Do not adopt** |
| IO monad / effects as data | Pure host language, verified effects | Direct style + raylib is an Ahoy feature | **Do not adopt** |
| Templates (`~f`) | Compile-time specialization; workaround for affinity | Useful for GPU kernels and zero-cost predicates; Ahoy has only `when`/reflection | **Maybe later** |
| `@unsafe` / `def f?` escape hatch | Pragmatism without lying about guarantees | Ahoy already has `unsafe` blocks | **Keep** |
| Fast checker, fail-closed on budget | Verification can run every build | Directly applicable to `ahoy verify` | **Adopt** |
| Goal printing, expected/observed errors | AI-friendly proof debugging | Directly applicable to law counterexamples | **Adopt** |

---

## 3. Laws in Ahoy

### 3.1 Why full Lean-like proofs don't fit the whole language

A proof system needs three things Ahoy deliberately does not have globally:

1. **Purity.** A law about `f(x)` is only meaningful if `f` has no hidden
   state, FFI, or I/O. Ahoy game code is full of all three.
2. **Totality.** A function that never returns can prove anything. Ahoy has
   game loops, servers, blocking I/O, and `unsafe`.
3. **A trustworthy semantics.** Bend's laws are about BendTT's semantics; the
   C/Metal/CUDA backends can still differ. Ahoy's laws would be about a model
   or the generated C, not about the GPU driver.

And even if those were solved, **floats are the killer**. Bend explicitly
cannot prove anything about F32. Most of a game's interesting behaviour
(physics, collision, camera, animation) is float-based. A proof system would
verify the integer bookkeeping around the game, not the game.

That does not make laws useless. It changes what they should be.

### 3.2 The verification ladder

Use the weakest tool that gives the guarantee you need:

| Level | Tool | Guarantee | Cost | Fits |
|---|---|---|---|---|
| L0 | Property tests + deterministic replay | Sampled, not exhaustive | Days–weeks | Any deterministic model |
| L1 | Finite-state model checking | **Exhaustive for a finite model**; shortest counterexample | Weeks–months | Grids, turn-based, inventories, state machines |
| L2 | Contracts + refinement types | Static/runtime checks at boundaries | Months | Bounds, null, ranges, conservation |
| L3 | SMT or Lean export for a pure model | Proofs over integers/ADTs | Months–years | Math-heavy invariants |
| L4 | Full dependent types in Ahoy | Everything, at the cost of the language | Years | Not recommended |

**L1 is the sweet spot for games.** Most game laws are state-machine
invariants over a finite or bounded state: "you can never win", "the player
never stands on the flag", "inventory is conserved", "save/load round-trips",
"every level is completable". You do not need induction over all lists if you
can enumerate the reachable states or bound the trace. And a counterexample
trace is more useful to a game developer than a proof term.

For comparison: the Bend `you_cant_win` proof spends most of its 485 lines on
Boolean reflection, finite geometry enumeration, and induction over the move
list. A model checker would enumerate the 12×8 board (96 cells, or 192 states
if `won` is part of the state, times 4 moves), check the invariant at every
state, and print `RIGHT RIGHT UP ...` as the counterexample. That is the same
answer for a tiny fraction of the effort.

### 3.3 Architectural precondition: model vs adapter

Laws need something stable to talk about. Put the game's rules in **pure
functions over plain data** — `Board`, `Move`, `Inventory`, `Save` — and keep
raylib, input, rendering, audio, and asset loading in thin adapters around
them. The model should be deterministic and serializable; if it needs a random
seed, pass it in explicitly.

This is good architecture regardless of verification: it gives you replay,
netcode, save/load, unit tests, and the ability to run the rules headlessly.
Atoy already has a fixed-step world step and deterministic seeds; the work is
to formalize the pure core instead of letting rules leak into draw code.

Bend's game demos are built this way (`Pong.event`/`Pong.step` are pure
functions; `App.run` is the adapter), which is why a law can talk about them at
all. Ahoy does not need to become pure; it needs a pure *island* per game.

### 3.4 Concrete shape: `laws.ahoy` + `ahoy verify`

Start with a **library and a convention**, not new syntax. A law file is an
ordinary Ahoy program that imports the game's pure model, runs checks, and
exits non-zero on failure. This costs no compiler work and proves whether the
workflow is useful.

```ahoy
? laws.ahoy — human-owned. `ahoy verify` runs this.
? The model lives in game_model.ahoy: pure functions over plain data,
? no raylib, no floats where avoidable.

@ law_you_cant_win || bool do
    loop trial:0 to 10000 do
        moves: array[Move] = random_moves(trial, 0, 64)
        board: Board = replay(start(), moves)
        if board.won then
            print(f"LAW FAIL you_cant_win: {moves}")
            return false
        $
    $
    return true
$

@ main || do
    ok: bool = true
    ok = ok && law_you_cant_win()
    ok = ok && law_items_conserved()
    ok = ok && law_save_roundtrip()
    if not ok then
        panic("laws failed")
    $
    print("LAWS OK")
$
```

The first version is deliberately dumb: random traces, deterministic replay,
print the failing input. Random traces can catch the Bend demo's wrap-around
bug; exhaustive mode makes it deterministic. Then add:

- **Exhaustive mode for small domains**: all move sequences up to length 6,
  all 3×3 boards, all inventory states below a bound.
- **Shrinking**: reduce a failing trace to the shortest prefix that still
  fails; print it as a replay file.
- **Seeds**: `ahoy verify --seed 1234 --trials 100000`; failures are
  reproducible.
- **CI gate**: `ahoy verify` exit code; `AGENTS.md` says run it before commit.

Proposed sugar, only after the library proves useful:

```ahoy
law you_cant_win:
    for moves: array[Move] length 0..64
    board: replay(start(), moves)
    assert not board.won
$
```

This reads like Bend's `law ... for moves: List<Move>`, but it is a test
declaration, not a type. Be explicit about that in the docs.

### 3.5 Model checking mode

For a finite model, add an exploration mode. The user supplies the state
machine by convention:

```ahoy
model BoardGame:
    start: start()
    step: step(state, action)
    actions: [Move.UP(), Move.DOWN(), Move.LEFT(), Move.RIGHT()]
    key: board_key(state)          ? a string or integer fingerprint
$
```

`ahoy verify --explore` then does BFS/DFS from `start`, checks every law at
every reachable state, and reports the shortest path to a violation. For the
12×8 demo this is exact and instant. For larger games, offer:

- bounded depth (`--depth 12`),
- random walk / Monte Carlo,
- symmetry reduction (e.g., rotation/reflection),
- partial-order reduction for independent actions.

Fail closed: if the state/depth/time budget runs out, print `UNKNOWN`, not
`OK`. This is the Bend lesson of rejecting on a step budget rather than
accepting a maybe-proof.

The hard part is a stable **state key**. Options: a user-written
`key(state) -> string`, a `hash(state)` builtin, or serialization
(`to_bytes` for buffers, a generic struct serializer later). For small models,
a string is fine.

Dual properties are just search for a witness: "the exit is reachable",
"there is a sequence of moves that wins", "every locked door has a key".
Bend's `exs y: T` is the proof analogue; a model checker reports the path
instead of a witness term.

### 3.6 Contracts and refinement types (L2)

These are cheaper than a proof kernel and compose with what Ahoy already has
(bounds checks, null narrowing, `guard`, `assert`):

```ahoy
@ withdraw |acct: Account, amount: int| int
    requires amount >= 0
    requires amount <= acct.balance
    ensures result == acct.balance - amount
:
    return acct.balance - amount
$
```

Useful refinements for games:

- `index[0..length(xs)]` for array indices (ties into the `checkfree` idea in
  `docs/SPEC_CORE.md`).
- `range[0..100]` for percentages, health, volume.
- `nonnull` for pointers (Ahoy already proves this with `guard`).
- `sorted`, `unique`, `same_length` for arrays (harder; start with length).
- `same_items(before, after)` for inventory conservation.

Check contracts at API boundaries in release; check internal ones in debug.
Erase where a static check succeeds. Do not pretend to prove float
postconditions; use tolerances or invariants.

### 3.7 Ghost / erased code

Bend's `-` binders are erased: the checker sees them, the compiler deletes
them. Ahoy can use the same idea for laws and contracts:

```ahoy
@ transfer |from: Account, to: Account, amount: int, ghost before: int| void do
    ...
    ghost_assert total_items(from) + total_items(to) == before
$
```

Ghost values exist only in debug/verify builds; release code pays nothing.
This is how you instrument conservation laws without changing the game's
runtime. It also gives the law runner access to state that the shipping game
does not need to store.

### 3.8 What to copy from Bend's law workflow

Even without proofs, the workflow is the most valuable part:

- **Human owns the laws; AI owns the code.** `laws.ahoy` is not edited by the
  agent; `AGENTS.md` says so.
- **One gate command.** `bend PROOF.bend` prints `ALL PROOFS CHECK`; Ahoy's
  `ahoy verify` should print `LAWS OK` or `LAWS FAIL` with a counterexample.
- **Separate the spec from the implementation.** Bend uses `SPEC.bend` for
  helper definitions that must not drift. Ahoy should do the same.
- **Fail closed.** Budget exhaustion is `UNKNOWN`, never `OK`.
- **Show the failure, not just a boolean.** Print the law name, the seed, the
  minimal trace, and the source location.
- **No tactics.** Laws are ordinary expressions/functions; AI can write them.
- **Fast enough to run every change.** If verification takes minutes, agents
  will skip it.
- **Hot-reload gate.** Ahoy already hot-reloads code; run the laws for the
  changed module before swapping the new code in. A failed law keeps the old
  binary and shows the counterexample. This is a more natural fit than a
  pre-commit hook for a game language.

### 3.9 Honesty

Call them **laws** if you like the Bend framing, but document the guarantee:

- L0: "checked on N random traces" — not a proof.
- L1: "exhaustive over the reachable states of this finite model" — a proof
  about the model, assuming the key is injective and the model is pure.
- L2: "checked at this boundary" — a contract, not a theorem.
- L3: "proven in SMT/Lean" — a theorem about the exported model, assuming the
  translation.

Never let a passing test suite be described as "mathematically proven". Bend
can make that claim because it has a kernel; a test runner cannot.

---

## 4. GPU parallelism

### 4.1 Why BendRT is not portable to Ahoy

BendRT is not a GPU library bolted onto a language. It is a whole-program
runtime:

- The evaluator has no C call stack; every call is rewritten into tail/cut/fork
  form. The same segments run on host and device.
- One heap, ownership-based frees, no GC, no tracing.
- A fixed task cube with a grow/work rhythm, tuned for equal-work forks.
- Metal/CUDA device code compiled from the same segments; `!` is honored only
  at a sequential point.

Ahoy emits C that calls raylib/OpenGL, uses pthreads and arenas, and supports
arbitrary FFI. It cannot run that C on a GPU, and rewriting the compiler into a
flat evaluator would sacrifice the C interop and `tcc` iteration that make
Ahoy attractive. Porting BendRT would be a multi-year language rewrite, not a
feature.

Also, the performance case is narrower than the marketing: Bend's GPU wins on
uniform numeric work (game of life, n-body, mandelbrot, merkle) and loses to
16 CPU threads on divergent work (n-queens, symbolic regression). Games have
both kinds, but the divergent parts (physics, collision, gameplay) are exactly
the parts you cannot easily put on a GPU anyway.

### 4.2 What fits: a GPU kernel fragment

Define a **kernel subset** of Ahoy that compiles to a compute shader:

- Parameters: scalars, enums, POD structs, and flat `buffer[T]`.
- No `array`, `dict`, `string`, closures, FFI handles, or pointers to arena
  memory.
- No allocation, no `print`, no `unsafe`, no globals, no recursion.
- Bounded loops only; `if`/`guard` allowed.
- Deterministic subset: integer ops and `f32`; document float differences.
- Explicit input/output buffers; no aliasing unless declared `readwrite`.

Sketch:

```ahoy
? Proposed syntax; not implemented.
@gpu advect |vel: buffer[f32], pos: buffer[f32], out: buffer[f32], n: int, dt: f32| void do
    i: gpu_id()
    guard i < n else return $
    out[i * 2]     = pos[i * 2]     + vel[i * 2]     * dt
    out[i * 2 + 1] = pos[i * 2 + 1] + vel[i * 2 + 1] * dt
$
```

Call site:

```ahoy
gpu advect(vel, pos, out, n, dt)   ? synchronous dispatch at a safe point
```

The compiler can also provide elementwise sugar:

```ahoy
gpu each i in 0..n:
    out[i] = src[i] * 2.0
$
```

**Backend order.** Atoy already has an SDL3/SDL_GPU backend (Vulkan/Metal/
D3D12) and a raylib/OpenGL backend. SDL_GPU has compute pipelines
(`SDL_CreateGPUComputePipeline`, `SDL_DispatchGPUCompute`) and is the natural
first target. GLSL compute → SPIR-V via `glslc` fits Atoy's existing shader
pipeline; Metal/D3D12 can come later through SDL_GPU's shader formats. On
raylib/GL, fall back to a CPU implementation (`parloop`).

**Data layout.** Ahoy's `array` is boxed/tagged and allocates on push; it is
wrong for GPU buffers. `buffer[f32]` / `buffer[int]` are already flat and
bounds-checked. Extend to `buffer[u32]`, `buffer[vec2]`, `buffer[vec4]`, and
POD structs with a fixed layout. Struct-of-arrays is usually the right shape.

**Safety.** GPU out-of-bounds is undefined; generate a guard (`i < n`) and/or
pad buffers. Dispatch exactly `ceil(n / workgroup_size)` groups. Keep a status
buffer for errors instead of aborting the device. On the CPU fallback, keep
Ahoy's bounds checks.

**Synchronization.** Dispatch at a safe point (the game thread, once per
frame), like Bend's `!` only at a sequential step. Double-buffer inputs/outputs
to avoid stalls. Do not read back every frame; keep data resident on the GPU.
Do not run CPU and GPU compute on the same buffer concurrently.

**Determinism.** GPU float results can differ across vendors and drivers. Use
GPU kernels for visuals, particles, and simulation fields, not for gameplay
logic that must be deterministic for replay/netcode. If gameplay needs it, use
fixed-point or integer kernels.

**Hot reload.** Shader compilation is the new `tcc`-speed risk. Compile compute
shaders to a sidecar cache (Atoy already does this for `.shader`), watch the
source, and rebuild only on change. Keep `gpu` optional so normal builds stay
at ~65 ms.

### 4.3 Workloads worth targeting

Good candidates (uniform, data-parallel):

- particles (Atoy already does vertex-shader particles; compute can add
  collision/forces),
- boids/flocking, flow fields, swarm steering,
- cellular automata, terrain erosion, procedural textures,
- tilemap visibility/light culling, frustum culling,
- post-processing, bloom, SSAO, tonemapping (already shader-based),
- skinning/animation (already GPU in Atoy).

Poor candidates (divergent/branchy):

- collision resolution, physics islands,
- pathfinding (A*, navmesh queries),
- gameplay logic, UI, scripting,
- anything with dynamic allocation or strings.

### 4.4 What to borrow from BendRT

- **`!`-like ergonomics**: one marker at the call site, no kernels to write by
  hand. `gpu f(args)` is enough.
- **`Data` as the boundary**: only first-order, copyable values cross into the
  kernel. This is exactly `sendable`.
- **Parallel let for pure calls**: `a, b = par f(x), g(y)` can run without the
  hand-off graph once `pure` exists. This is a small CPU-side ergonomics win,
  not a reason to adopt the task cube.
- **Balanced-work contract**: document that GPU work should be uniform;
  provide split helpers and a lint for skewed dispatch. Do not pretend the
  runtime will fix it.
- **One heap / unified memory where available**: on Apple Silicon, avoid
  copies; elsewhere, hide upload/download in the runtime and measure.
- **Synchronous dispatch at a safe point**: simple and race-free.
- **Fail-closed limits**: bounded buffers, bounded dispatch, explicit errors.

Do **not** borrow the task cube, the absence of work stealing, the flat
evaluator, or the one-C-file constraint. Those are solutions to Bend's
whole-language GPU problem; Ahoy should solve a smaller problem.

### 4.5 Prototype before product

1. **Hand-write one compute shader** for a real Atoy workload (boids or a flow
   field) and wire it through SDL_GPU. Measure against `parloop` on the same
   scene. 2–4 weeks.
2. If it wins by ≥2× on a uniform workload and shader compilation is
   acceptable, design the `gpu` function subset and codegen for that workload.
3. Add `sendable` and aliasing checks at the call site.
4. Only then consider a second backend or a general kernel language.

If the hand-written shader does not beat the CPU, the DSL is not worth
building. That is the cheapest possible experiment and it respects Ahoy's
iteration-speed identity.

---

## 5. Smaller Bend ideas worth stealing

Bend's quantity annotations map surprisingly well onto Ahoy's existing
ownership modes:

| Bend quantity | Ahoy analogue | Meaning |
|---|---|---|
| `-` erased | `ghost` | exists only for checking; compiled out |
| (default) affine | `own` / move | one owner; consumed once |
| `+` copyable | `copy` / `sendable` | first-order; safe to duplicate |

Ahoy does not need Bend's global default. It needs the **boundary**: the
`sendable` side of the table for tasks/GPU/serialization, and the `ghost` side
for laws.

### 5.1 `sendable` / POD types (Bend's `Data` kind)

Bend's `Data` is "first-order values that may be copied": labels, pairs,
equality proofs. Functions, arrays, and handles are `Type` and cannot be
copied. Ahoy needs the same boundary for three features:

- task arguments/results,
- GPU kernel arguments,
- serialization/save files.

A `sendable` check would reject closures, strings, dicts, FFI handles, and
pointers into arena memory at these boundaries. It is a small, high-leverage
checker pass, and it makes the GPU/task rules explainable.

### 5.2 `pure` functions

A `pure` annotation (or inference) that forbids globals, FFI, allocation,
`unsafe`, and calls to impure functions would enable:

- laws and model checking without hidden state,
- `par` calls without the hand-off graph,
- GPU kernels,
- deterministic replay.

This is the single most reusable compiler feature in this document. It does
not require dependent types or linearity. It can start as a warning and become
an error at fragment boundaries.

### 5.3 Ghost / erased binders

Bend's `-` binders are erased. Ahoy's version: `ghost` parameters/locals that
exist only in debug/verify builds, used by contracts and laws. This keeps
instrumentation out of release code and gives laws access to logical state.

### 5.4 Templates (`~f`)

Bend's `~f` substitutes a closed function at compile time, which is how it
works around affine closures and specializes code. Ahoy already has `when`
and compile-time reflection; templates would help:

- specialize GPU kernels on a function/constant,
- inline predicates in law checks,
- generate monomorphic versions without adding generics.

Medium effort; do it when a concrete kernel or law needs it.

### 5.5 `@unsafe` and explicit escape hatches

Bend is honest: `@unsafe` code runs but is outside the proof guarantees.
Ahoy already has `unsafe` blocks. Keep the same honesty for laws/GPU: a law
that depends on `unsafe` or FFI is marked "unverified", not silently trusted.

### 5.6 Fast, fail-closed checking

Bend's checker rejects on a step budget rather than accepting a maybe-proof.
`ahoy verify` should do the same: time/state/depth limits produce `UNKNOWN`,
never `OK`. This is essential if the gate is used by AI agents.

### 5.7 Error messages that show the counterexample

Bend prints expected/observed terms and supports `?name` to print the goal.
Ahoy's verifier should print the law, the seed, the minimal trace, and the
source location. A counterexample trace is the game-development equivalent of
a proof goal.

---

## 6. What not to adopt

| Idea | Why not |
|---|---|
| Dependent types everywhere | Requires purity + totality + a trusted kernel; conflicts with mutable game code and FFI. Huge complexity for little gameplay coverage. |
| `Type : Type` / universe-free kinds | Irrelevant without a proof kernel; adds risk. |
| Affine-by-default | Closures called once, `map(f, xs)` rejected, `+` annotations everywhere. Ahoy's opt-in `own`/move is the right ergonomic point. |
| Termination checking of game code | Game loops, servers, blocking I/O, FFI. Only the law/kernel fragment needs totality. |
| IO monad / effect system | Direct style + raylib is a feature; wrapping every draw call in a monad would hurt ergonomics and performance. |
| Task cube / no work stealing | Games are irregular; Ahoy's thread pool + race checker is more forgiving. |
| Whole-language GPU | Requires a flat evaluator, one heap, no FFI, no GL context; incompatible with Ahoy's C interop. |
| One C file / no separate compilation | Ahoy's fast iteration and C interop depend on the current model. |
| Proving F32 behavior | Bend itself cannot; don't promise it. Use tests/tolerances for physics. |
| Calling tests "proofs" | Erodes trust. Use precise language: tested, model-checked, proven. |

---

## 7. Recommended roadmap

Estimates are rough, for one experienced compiler engineer; double them for a
small team.

### Phase 0 — Laws as a library (2–4 weeks)

- Write `game_model.ahoy` for one Atoy demo: pure rules over `Board`, `Move`,
  inventory, save/load. No raylib, no floats where avoidable.
- Write `laws.ahoy` as an ordinary Ahoy program: generators, replay, checks,
  exit code.
- Add `ahoy verify` as a thin wrapper (or just a documented command).
- Add `AGENTS.md`: human owns laws, AI owns code, run verify before commit.
- Add a CI job.

**Success:** catches a known bug (e.g. wrap-around win) with a minimal trace;
runs in <5 s; no false positives on 3 Atoy demos. If this is not useful, stop.

### Phase 1 — Model checking (2–4 months)

- State exploration with `start`/`step`/`actions`/`key`.
- BFS/DFS, shortest counterexample, `UNKNOWN` on budget exhaustion.
- Bounded depth and random fallback for large state spaces.
- Replay files for failures.

**Success:** exhaustively verifies the 12×8 grid game; handles ~10^5 states
in seconds; reports a shortest trace.

### Phase 2 — Pure/sendable checker + contracts (2–4 months)

- `pure` functions: no globals, FFI, allocation, `unsafe`.
- `sendable` types at task/GPU/serialization boundaries.
- `requires`/`ensures`; `index`/`range`/`nonnull` refinements.
- Ghost/debug-only instrumentation.
- Tie into `checkfree`/bounds-check elimination where possible.

**Success:** `gpu f(a, a)` is rejected; array/dict/string/FFI rejected in
pure/GPU contexts; index/range checks catch a real OOB without false positives
on Atoy.

### Phase 3 — GPU kernel prototype (2–4 week spike, then 3–6 months)

- Hand-written compute shader for one workload; measure against `parloop`.
- If it wins: `gpu` function subset, SDL_GPU compute backend, CPU fallback.
- Shader sidecar cache and hot reload.
- Aliasing, bounds, and `sendable` checks at the call site.

**Success:** ≥2× over CPU on a uniform workload; cached compile <1 s; no frame
stalls; CPU fallback produces a matching checksum within tolerance.

### Phase 4 — Optional proofs (3–6+ months, only if justified)

- SMT for linear integer/array contracts, or
- Lean export for a pure model, with a trusted translation and a small
  independent checker.
- Do not build a full dependent type theory into Ahoy.

**Success:** one nontrivial invariant proven over a pure model, at a cost a
human+AI team would pay again next week. If not, keep L1/L2.

---

## 8. Open questions

1. **What is the goal?** AI guardrails, player-facing correctness, performance,
   or marketing differentiation? The answer changes the priority.
2. **Which genres?** Grid/turn-based/inventory-heavy games benefit most from
   laws; physics-heavy games benefit least (floats).
3. **Who writes the laws?** Bend says the human writes them and the AI proves
   them. If the AI writes both, the gate is weaker.
4. **Is a separate `ahoy verify` tool acceptable**, or must it be in the
   compiler? A library first is cheaper and less risky.
5. **What is the hot-reload budget for GPU?** If shader compilation adds
   seconds, it conflicts with Ahoy's 65 ms identity.
6. **Which backend matters?** SDL_GPU/Vulkan first is pragmatic; Metal/D3D12
   multiply the work.
7. **Would users accept a "verified core" that excludes floats/FFI?** If not,
   L1/L2 is the ceiling.

---

## 9. Sources

Bend:

- BendTT: *An Affine Dependent Type Theory* — `paper/BendTT.pdf` (abstract,
  §2 laws, §4 calculus, §5 live check, §6 metatheory, §7 costs, §8
  mechanization).
- BendRT: *A Parallel Runtime for CPUs and GPUs* — `paper/BendRT.pdf`
  (abstract, §2 contract, §3 compilation, §4 memory, §6 task cube, §7 GPU,
  §10 results, §12 limitations).
- Bend guide — `guide/GUIDE.md`: laws/proofs, quantities, parallelism,
  termination, syntax reference.
- Bend README — limitations, `LAWS.bend` workflow, benchmark claims.
- Bend demos — `demos/app_win_is_bug_2d/{LAWS,PROOF,main}.bend`,
  `demos/app_pong_game_2d/{LAWS,PROOF,main}.bend`,
  `demos/proof_insertion_sort/*`, `demos/pure_par_sum/*`.
- Bend `WONTFIX.txt` — design choices and capacity limits.

Ahoy / Atoy:

- `docs/SPEC_CORE.md` — ownership, arrays, buffers, `checkfree`/index-type
  future work.
- `docs/MEMORY_MODEL.md`, `docs/MEMORY_OWNERSHIP.md` — autofree, escapes,
  borrow/move/`own`/`dupe`.
- `docs/CONCURRENCY_PLAN.md` — `ahoy` tasks, implicit wait groups, hand-off
  graph, race detector.
- `docs/COMPILETIME.md` — `when`, reflection, sum types.
- `docs/BUILTINS.md` — `buffer[f32]`/`buffer[int]`, predicates, math.
- `README.md` — task model, `jobs`/`parloop`, GPU/GL main-thread rule, type
  system.
- `atoy/README.md` — SDL3/SDL_GPU backend, GPU particles, shaders, fixed-step
  demos.
- Atoy sources — `engine/glue_shaders.h`, `engine/sdl_3d.h`,
  `engine/scene_loop.ahoy`, `engine/swarm_update.ahoy`.
