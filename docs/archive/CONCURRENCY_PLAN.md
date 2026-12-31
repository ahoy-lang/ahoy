# Ahoy Concurrency Plan — `ahoy` tasks, implicit wait groups, race safety

Status: implementation plan (this document is the source of truth for the
feature; the compiler, runtime and tests implement it).

## 1. Goal

Give Ahoy Go-style concurrency with one keyword:

```ahoy
@ load_tile |x:int, y:int, out:array[int]| void do
    out[x] = worker_value(x, y)
$

@ load_all || void do
    a: array[int] = ...
    b: array[int] = ...
    ahoy load_tile(0, 0, a)      ? runs on a worker
    ahoy load_tile(1, 0, b)      ? runs on a worker, in parallel
    ahoy_wait()                  ? optional early join
    print(a.sum() + b.sum())     ? safe: tasks are joined
$
```

Rules:

1. `ahoy f(args)` starts `f(args)` on a worker thread. It does not block.
2. Every function that contains `ahoy` gets an **implicit wait group**.
   The compiler inserts a join at every `return` and at the end of the
   function, so tasks never outlive their lexical creator. A spawn inside a
   nested block or loop body also joins at the end of that block, before
   the block's locals are freed.
3. `ahoy_wait()` joins early. It is optional; without it the function-end
   join is used. A wait before a spawn inside a loop also tells the checker
   that the previous iteration's tasks are gone.
4. Existing `print(...)` / `print(...)` print shorthand is unchanged for
   literals and variables. The parser distinguishes print
   (`print("text")`, `print(variable)`) from spawn (`ahoy f(...)`,
   `ahoy(f(...))`), because a call is not a valid print argument in Ahoy.
5. `r: ahoy f(args)` stores f's single return value as a future. Parent
   reads wait only for that result's tasks; a later spawn receives `&r` and
   reads it after the producer dependency clears. Owned result
   strings/arrays/dicts are scope-freed like ordinary locals.

## 2. Safety model

The compiler tracks shared objects and orders every conflicting spawn. A
spawned task may:

- read globals (but the parent may not write those globals while the task
  is live);
- read or **write** an argument (array/dict/struct element or field). A
  conflicting access is queued behind the earlier task by the internal
  hand-off graph; independent accesses still run in parallel.

A spawned task may **not** write a global. This removes the largest source
of shared mutable state. If a task needs to produce data, it writes into an
owned output array/struct passed by the caller, or returns through another
owned structure.

Ownership rules enforced at compile time:

- Shared objects are tracked with a hand-off graph. A later reader waits for
  the previous writer; a later writer waits for the previous writer and the
  readers since it. Readers with no writer between them run in parallel.
- The parent may touch an owned object at any point: the compiler inserts a
  join before the statement that does so. `ahoy_wait()` remains available
  but is not required for ordinary result reads.
- A spawn inside a loop may mutate an outer accumulator; the block-end join
  completes the iteration first.
- Writes to globals (and function-local `static` storage) inside spawned
  tasks are a compile error.
- A parent write to a global that a live task reads also gets an implicit
  join before the write.
- A spawning function may not be called with one mutable object as two
  parameters (`work(x, x)`); the callee's parameter names would alias.

This runs independent tasks in parallel with **no user-level mutex**. The
only runtime bookkeeping on the hot path is the task hand-off graph for
spawns that touch the same object; there are no per-access ownership checks.
The compiler rejects the few cases it cannot name (notably aliased call
arguments such as `work(x, x)`).

### Internal hand-off channels

The programmer writes `ahoy` on each call; there is no `chan` or `select`
surface syntax. For each shared object, codegen records the last writer and
the readers since it. `ahoy_go_submit_deps` keeps a group count for a task
immediately, but queues it only after all producer tasks complete. A writer
waits for the previous writer and current readers; a reader waits for the
previous writer. Readers with no intervening writer run together. The
runtime keeps task records until the enclosing group joins, so handles are
valid even when a producer finishes before a consumer is submitted.

A parent statement that touches a still-owned value gets an implicit wait
before it. For arrays/dicts/results the checker records the root, and
codegen emits `ahoy_go_wait_handles(...)` for only the tasks in that root's
readers/writer state. Static globals fall back to a full group join.
Computed spawn arguments that read owned storage join before evaluation;
bare variables use the task hand-off instead.

Task results (`r: ahoy f(...)`) reuse the same machinery: the producer
writes `&r`, the result name is claimed, parent reads wait for its handle,
and a later task receives `&r` and reads it only after the producer's
dependency clears.

### Failure propagation (Erlang links, structured)

Erlang's links give failure a meaning: a child that dies takes its linked
parent down, and the exit reason says what happened. Structured groups give
the same guarantee without supervision trees, because the parent is *always*
joined to its children at a known point. This iteration makes failure
explicit:

- every fatal path (`panic`, array/buffer bounds, string index) calls
  `ahoy_fatal_exit_at`, which is available in every program;
- the task runtime installs a hook at `ahoy_go_init`; when the current thread
  is running a task, the hook marks the group failed and cancelled, then
  reports the task name, spawn site, failing line and how many siblings were
  cancelled;
- queued tasks observe `group->cancelled` and never start, and a task record
  for a cancelled submit is marked done so waits and record reclamation
  still work;
- the join checks `group->failed` as a safety net, so a failure that did not
  abort can never be mistaken for success.

Cancellation is deliberately minimal: running tasks are not interrupted
(generated C has no unwind), so the failure and timeout paths abort instead
of waiting. `ahoy_go_cancel_current` drains queued tasks and is the entry
point a future recoverable policy would use.

`ahoy_wait(ms)` (bounded join) adds Erlang's `receive ... after` idea to the
join point: a deadline, a monotonic clock, and a report naming exactly which
tasks missed it. Because a timeout leaves writes in flight, it has no
"return false and continue" mode — that would be a race by construction.

### sea backend TLS

The sea C compiler has pthread types/calls and links libpthread, but no ELF
TLS code model yet. The generated header checks `__SEA__` and routes
`__ahoy_frame_arena` (and the scene/current arena pointers, plus the array
side table) through pthread-key-backed slots. `__SEA__` is defined by sea's
preprocessor; gcc/clang/MSVC keep real `_Thread_local`/`__thread` or
`__declspec(thread)`. Worker arenas are therefore per-thread on sea too.
`_SC_NPROCESSORS_ONLN` and `pthread_once_t` are provided by the sea
preprocessor/parser.

### Runtime race detector

`-race` builds the generated C with
ThreadSanitizer (`gcc/clang -fsanitize=thread -g -O1`). This is the
industry-standard detector and covers FFI/C calls and any code that escapes
the static model. It is a debug tool, not a release feature. On platforms
without TSan the flag fails with a clear message.

## 3. Runtime design

A portable C runtime is emitted only when a program uses `ahoy`:

- POSIX (Linux/macOS): `pthread_mutex_t`, `pthread_cond_t`,
  `pthread_create`, `pthread_join`.
- Windows: `CRITICAL_SECTION`, `CONDITION_VARIABLE`,
  `CreateThread`, `WaitForSingleObject`.
- TLS for the current wait group: `pthread_key_t` on POSIX and
  `TlsAlloc` on Windows, so it also works under TCC (which has no
  `_Thread_local`).
- Worker count: `sysconf(_SC_NPROCESSORS_ONLN)` / `GetSystemInfo`,
  overridable with `AHOY_GO_WORKERS`.

Structures:

```c
typedef struct AhoyGoGroup {
    long count;
    struct AhoyGoGroup* parent;
    struct AhoyGoTask* all_tasks;   /* handles stay valid until leave */
} AhoyGoGroup;

typedef struct AhoyGoTask {
    void (*fn)(void*);
    void* env;
    AhoyGoGroup* group;
    struct AhoyGoTask* next;        /* run queue */
    int done;
    int deps_left;
    AhoyGoTask** deps;              /* internal hand-off producers */
} AhoyGoTask;
```

API:

```c
void  ahoy_go_init(void);
void  ahoy_go_shutdown(void);
void  ahoy_go_enter(AhoyGoGroup* g);
void  ahoy_go_leave(void);          /* join this group, restore parent */
void  ahoy_go_join_current(void);   /* ahoy_wait() */
void* ahoy_go_submit(void (*fn)(void*), void* env);
void* ahoy_go_submit_deps(void (*fn)(void*), void* env, void** deps, int n);
void  ahoy_go_wait_handles(void** handles, int n);
char* ahoy_go_strdup(const char* s);
```

`ahoy_go_leave` and workers both **help** execute queued tasks while
waiting. That prevents the classic fixed-pool deadlock where every worker
is blocked on a nested spawn, and it keeps the main thread useful during a
join.

Task handles stay valid until the enclosing group joins. Codegen emits
`handle = NULL` after every group join **on that control-flow path**, so a
conditional/loop join does not invalidate handles on paths where the join
did not run. `ahoy_go_join_group` then releases the task records once
count == 0. Per-value parent joins (`ahoy_go_wait_handles`) deliberately
leave records alive for other values that are still in flight.

The queue is mutex-protected; task bodies run outside the lock. The lock is
an implementation detail, not exposed to Ahoy code. A lock-free queue is a
later optimisation; correctness first.

## 4. Code generation

For each function containing spawn statements:

```c
AhoyGoGroup __ahoy_go_group_N;
ahoy_go_enter(&__ahoy_go_group_N);
... body ...
ahoy_go_leave();          /* implicit join */
```

Every `return` in such a function emits `ahoy_go_leave();` first.
Top-level code (no `@ main`) gets the same wrapper around the generated
`main()` body.

A spawn site becomes:

```c
typedef struct { int a0; char* a1; AhoyArray* a2; } __ahoy_spawn_env_N;
static void __ahoy_spawn_task_N(void* raw) {
    __ahoy_spawn_env_N* e = (__ahoy_spawn_env_N*)raw;
    f(e->a0, e->a1, e->a2);
    free(e->a1);             /* string arguments are copied */
    free(e);
}
...
void* __ahoy_go_task_N = NULL;   /* hoisted to the function prologue */
...
({ __ahoy_spawn_env_N* __e = malloc(...);
   __e->a0 = ...; __e->a1 = ahoy_go_strdup(...); __e->a2 = ...;
   void* __deps[1]; __deps[0] = __ahoy_go_task_M;  /* internal hand-off */
   __ahoy_go_task_N = ahoy_go_submit_deps(__ahoy_spawn_task_N, __e, __deps, 1); })
```

String arguments are copied so parent reassignment cannot invalidate a
running task. Arrays/dicts/structs are passed by pointer and protected by
the ownership checker. The task's return value is discarded (spawn is for
side effects / owned output buffers); a future extension can add result
slots.

## 5. Parser / checker / tooling

- New AST node `NODE_SPAWN` wrapping the call node.
- `ahoy` remains the print keyword for existing spellings:
  - `print(...)` and `print("literal")`/`print(variable)` print.
  - `ahoy name(...)` / `ahoy (name(...))` spawn.
- Add `ahoy_wait()` builtin to `pkg/builtins.go`, `source/stdlib.go`,
  checker, and codegen.
- Reject:
  - spawn of a C function, function value/lambda, method, or `main`;
  - spawn inside a lambda;
  - deferred spawns (until explicit support);
  - argument count mismatches (defaults/named args are not supported for
    spawn yet; write all arguments).
- LSP/tree-sitter grammar update is a follow-up; the language server will
  still parse `ahoy f()` as a normal statement because `ahoy` is already a
  keyword token.

## 6. Tests

New end-to-end tests in `ahoy/test/input/` (compiled by the existing
harness with gcc and run):

1. `go_spawn_basics` — two tasks fill separate arrays; exact sums.
2. `go_spawn_autojoin` — helper function spawns tasks without an explicit
   wait; function-end join makes results visible.
3. `go_spawn_args` — int, float, string, f32 and array arguments.
4. `go_spawn_nested` — a spawned task spawns its own subtasks.
5. `go_spawn_parallel` — two sleeps overlap; real concurrency.
6. `go_spawn_scope` — loop-local output array cleaned after join (ASan).
7. `go_spawn_many` — eight tasks, eight owned outputs.
8. `go_spawn_strings` — per-task arena temporaries under sea/gcc.
9. `go_spawn_autowait` — parent read without `ahoy_wait`; implicit join.
10. `go_spawn_handoff` — producer/consumer read-after-write ordering.
11. `go_spawn_chain` — writer→writer→reader chain.
12. `go_spawn_loop_accumulator` — loop-body join and ordered reuse.
13. `go_spawn_result` — task result + late-read consumer argument.
14. `go_spawn_result_array` / `go_spawn_result_string` /
    `go_spawn_result_strarray` — owned result values, element dispatch and
    auto-free after use.
15. `go_spawn_per_wait` — reading one result does not wait for an unrelated
    slow task; reading its output later does.
16. `go_spawn_count` — `ahoy_task_count()` reports the live group and
    `ahoy_wait(ms)` joins within its deadline.
17. `go_spawn_retry` — `parloop_retry` re-runs a chunk that reported failure
    and yields true once every chunk succeeds.

Runtime-failure tests (`TestConcurrencyFailureDiagnostics`) pin the abort
contract: panic and bounds failures name the task, its spawn site and the
failing line, cancel the remaining tasks, and exit non-zero; a bounded join
that expires lists the tasks still running and aborts without waiting for
them. `TestConcurrencyTaskSnapshot` covers `ahoy_tasks()`, and
`TestConcurrencyParforRetryContract` rejects a chunk that cannot report a
status.

Negative tests (compile must fail): aliased call arguments, aliased spawn
arguments, a task writing a static field, spawning a builtin, a void result
spawn, a mistyped result spawn, and a static result spawn.

Also:
- `-race` (ThreadSanitizer) on the safe fixtures;
- ASan leak/scope checks;
- Windows cross-compile + Wine run;
- sea backend runs the fixtures (pthread-key TLS + hand-off).

## 7. Verification status

Implemented and tested:

- parser/print disambiguation (existing `print(...)` forms unchanged);
- runtime + implicit groups + block joins + `ahoy_wait()`;
- ownership/read-borrow checker and negative compile tests;
- positive fixtures for basics, auto-join (including no explicit wait),
  internal producer→consumer hand-off, reader/writer chains, loop
  accumulators, task results (scalars/arrays/strings, late consumer
  arguments), per-value waits, args, nested, scope cleanup, many tasks and
  real parallelism;
- group joins release task records and null handles on the executed path,
  so long-running loops do not accumulate records;
- failure attribution: `panic` and every runtime-error path funnel through
  `ahoy_fatal_exit_at`, which the task runtime hooks to name the task, its
  spawn site, the failing line and the cancelled siblings; the group is
  marked failed/cancelled so queued tasks never start;
- `ahoy_wait(ms)` bounded joins (timed condvar wait, monotonic deadline);
  expiry cancels the group and aborts with the outstanding task list. It
  does not help the run queue (helping could run past the deadline); plain
  joins still help, so nested spawns stay deadlock-free;
- per-value waits only help when the waiter is itself a task (it may be the
  pool's last worker); the main thread never runs unrelated queued work
  while waiting for one value;
- `ahoy_task_count()` / `ahoy_tasks()` introspection;
- `parloop_retry` supervised chunk retry (bool/int status, fresh attempt,
  failed ranges reported). parloop programs now select gcc/clang even in
  debug because raw parloop threads need real TLS arenas;
- sea backend concurrency fixtures (pthread-key TLS, hand-off, arena
  strings);
- `-race` (ThreadSanitizer) fixture, clean on safe code;
- Windows runtime cross-compiled with MinGW and executed under Wine.

## 8. Non-goals for this iteration

- User-facing channel/select syntax and async/await. Ordering is internal;
  there is no `chan` type to declare.
- Result spawns with multiple return values (single values, strings, arrays,
  dicts and structs are supported).
- Recoverable task failures: failure and timeout abort the process with an
  attributed diagnostic, by design (there is no `try`/`catch`). The runtime
  already records the failed group so a future policy can surface it instead
  of aborting.
- Erlang-style supervision trees and mailboxes. The useful subset is
  `parloop_retry`; mailbox/select syntax would reintroduce shared mutable
  state the ownership checker exists to eliminate.
- Dynamic spawn targets / closures.
- Lock-free work stealing.
- Preemption: tasks are OS threads, sized for coarse game work (asset
  loading, chunk generation), not millions of tiny goroutines.

## 9. Milestones

1. Parser + AST + print disambiguation. Verify existing `print(...)` tests
   still pass.
2. Runtime + codegen + implicit join. Basic single-task program.
3. Static race checker with ownership rules and negative tests.
4. Parallelism / nested / stress tests.
5. `-race` flag + TSan test.
6. README/docs update and full `go test ./...` in `ahoy/test` and
   `ahoy/source`.
