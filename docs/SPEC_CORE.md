# Ahoy core spec (scoped): memory, arrays, lifetimes

*2026-10-22. The smallest normative slice that lets us reason about
Bell crashes without reading codegen. Companion to
`docs/MEMORY_MODEL.md` (user-facing) and `docs/MEMORY_OWNERSHIP.md`
(compiler-side). Nothing here changes behavior; it writes down what
the compiler already does, so future features (pass checks, buffer[T],
typed queues, serialization) have something to be checked against.*

## 1. What owns what

1.1 Every heap allocation has exactly one owner: the scope that
declared it. Scope exit frees in reverse declaration order.
1.2 Three escape sites keep storage alive, and all three leak soundly
rather than dangle: `return`, store-into-longer-lived-container
(array push, dict put, struct-field store), capture by an escaping
closure, plus names mentioned by a pending `defer`.
1.3 Call arguments are **not** escape sites. A function that stores a
parameter into longer-lived state must duplicate at its own funnel
(`node_make` dups node names; see MEMORY_OWNERSHIP.md "Retaining
boundaries").
1.4 Manual `free|x|` on a scope-owned name the compiler also frees is
a double-free; on an escaping name it is a use-after-free. Prefer to
never free by hand.

## 2. Arrays

2.1 `array` is a boxed, tagged, realloc-growing vector:
`{ intptr_t* data, AhoyValueType* types, length, capacity,
is_typed, element_type, elem_size, packed }`. Pushing a struct
heap-allocates the element (`source/codegen.go` "pushing a struct
value").
2.1a `struct:packed P:` is the explicit inline-POD opt-in. Fields must
be scalar (`int`/`float`/`bool`/`char` and fixed-width numeric types).
An `array[P]` then stores every row contiguously inside `data`
(`packed=1`, `elem_size=sizeof(P)`) instead of boxing each element.
Row literals, `push`, `pop`, `length`, `clear`, index read/write,
member assignment, `for r in rows`, parameters/returns and struct
fields work; boxed-only methods (`sort`, `has`, `insert`, `slice`,
views, ...) are rejected with a compile error. Normal `struct` arrays
keep the boxed layout above.
2.2 Growth may move the block. A pointer or reference into an array
does **not** survive a push. Ids, not pointers, are stable.
2.3 `buffer[f32]` is the exception: one contiguous `float32` block,
no tags, no per-element allocation. `grow|buf, n|` returns a **new**
buffer with the first elements copied. Seeded here for the future
`buffer[T]` generalization, which keeps the layout and fixes the
growth story (in-place grow, stable reads).
2.4 Every index is runtime bounds-checked unless `-fast`. There is no
elimination analysis yet (see item 7).

## 3. Lifetimes and loops

3.1 A container created inside a loop body is freed at the end of
each iteration. A closure capturing it past the iteration dangles;
hoist the container to the enclosing scope.
3.2 An `array[SomeStruct]` whose struct has string fields must not be
rebuilt by pop/push cycles: popping frees strings that copies already
taken still alias. Prefer plain string arrays + small numeric structs.
3.3 Returning a temporary is safe only through a local. `return
xs[0].strip||` used to free-then-read; the compiler now stashes first
(`test/input/return_temp.ahoy`), but naming the local is still the
clearest form.

## 4. Guard clauses (item 3, normative)

4.1 `guard C else B $` is exactly `if not C then B $`. `guard` is a
reserved keyword; a guard states the condition that must hold. No new
scope, no new codegen, no checker rule for the shape itself: the parser
desugars to `NODE_IF_STATEMENT` with a `not` condition (marked
`Value: "guard"` so the checker can tell a guard from a plain
`if not C then B`, which stays legal with any body).
4.2 Intended use is early exit: `B` must end in `return`, `halt`,
or `next` — the checker errors otherwise. The code after the check
then knows `C` held, flat instead of nested. A conditional value
(`v = 8.0`, `flag = true`) is not a guard; write a plain
`if not C then ...` instead.
4.3 Guards take no `then` and no `elif`: `guard C then` and
`guard C elif ...` are errors (a guard states one condition and
diverges; a second test wants its own guard or a plain `if` chain).
`else` opens the block directly, same one-way rule as everywhere
(`else then` / `else:` are errors). The transitional
`pass if C else ...` spelling was removed outright and reports an
error; the older `if C pass else B $` still parses but is deprecated.
4.4 `null` is the nil reference: the zero value of every pointer
field, assignable to pointer targets, comparable with `is null` /
`is not null` (pointer comparison, never `strcmp`). Comparing a
scalar (`int`, `float`, `bool`, ...) to null is an error: it can
never be null.

4.5 Null narrowing (the checker tracks non-null names per function):
`guard p is not null else <diverging> $` proves `p` afterwards;
`if p is not null then ...` proves `p` inside the arm;
`if p is null then <diverging>` (no else) proves `p` afterwards;
`if p is null then ... else ...` proves `p` inside the else arm.
Diverging is `return` anywhere, or a bare `halt`/`next` inside a
loop (at top level neither provably leaves, so they do not narrow).
Any store to a name clears its proof (taking an address, `&e,
proves it fresh); proofs never cross a conditional arm, loop body,
switch arm or lambda boundary.
Dereferencing (`^p`) a possibly-null name warns; a proven name is
clean. Member reads through a pointer (`h.ext.a`) are deliberately
unchecked: Bell allocates every component in `node_make`, so a
general rule would be all false positives there.

## 5. What is explicitly not promised (yet)

- No stable references into growing arrays (item 5, lanes shipped):
  `buffer[f32]` and `buffer[int]` are contiguous flat storage with
  per-lane loads/stores (int32 exact past 2^24, where float storage
  corrupted). Constructors carry the lane (`buffer|n|`,
  `buffer_int|n|`); mixing lanes is a checker error; `grow` preserves
  its source. `to_bytes`/`from_bytes` carry a lane tag and reject
  cross-lane loads. What remains is wider element types (`u8` etc.)
  and stable references into growing arrays.
- Serialization covers flat `buffer[f32]` values (item 4, shipped):
  `to_bytes` / `from_bytes` / `from_bytes_ok` with exact framing
  checks; hostile bytes fail closed to empty/false. `array` and
  `string` payloads need ownership-aware framing and are next.
- Typed job values (item 6, mostly shipped): tasks take one value
  (`submit`) or up to four (`p.run`), and `float`/`double`/`f32`
  arguments and results travel as bit patterns through marshal
  thunks; arity mismatches are compile errors. What remains is typed
  queues (one queue per value type, flat values crossing as `memcpy`)
  rather than the untyped `intptr_t` slot.
- No index types / checkfree (item 7): `checkfree fn` rejects a
  function if any bounds check survives elimination — which requires
  the elimination analysis first. Done looks like: (a) a bounds-check
  pass that removes provably-safe checks and reports the rest
  (`--bce-lines` style); (b) index types for validated graph edges;
  (c) `checkfree` as a checker error naming the surviving check.
  Until (a) exists, early `return` / `halt` / `guard` cover the uses.
- No long-distance return (item 8): `return E from f` needs call-graph
  ordering in the checker (every function containing such a return
  must lie inside a call of `f`) plus hidden-discriminant codegen with
  plain signatures between. Done looks like: statically-checked,
  unwinder-free, values built at the destination (like `to_bytes`
  builds into its destination today). Until the checker's cascade
  problems are fixed, pass-through checks + multi-return cover the structured
  uses; this stays last.

## 6. How to check it

- `go test ./...` in `pkg/`, `source/`, `test/` (lint + end-to-end).
- `bash tools/mem_check.sh` (valgrind, fails on any lost byte).
- `bash tools/bell_mem_check.sh` (ASan balls run, fails on any
  memory error; exit leaks reported, not gated).
- `./tools/commit.sh "msg" <explicit paths>` — never `git add -A`;
  this tree is shared with concurrent sessions.
