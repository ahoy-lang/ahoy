# Ahoy language editions

Ahoy uses **dated editions** so a program can state which language rules it
expects without tying them to compiler versions. Edition tags use the same
`YYYY-MM` convention as `dev-*` GitHub releases.

## Current editions

| Edition | Status | Notes |
|---|---|---|
| `legacy` | Supported | Pre-edition behavior for features still present; removed spellings (pipe calls, `when`, `ahoy(...)` print, `len(`, `.dup()`) are rejected in every edition. |
| `2026-11` | Default | First edition. Same syntax as `legacy`, but edition checks and migration warnings can be introduced under a stable name. |

The compiler accepts:

```bash
ahoy -f main.ahoy                    # default: 2026-11
ahoy -f main.ahoy -edition 2026-11
ahoy -f main.ahoy -edition legacy
```

The selected edition is validated by the compiler and recorded in `-emit-c`
build manifests. It is deliberately **not** injected as a blanket `-D`, because
that would change generated C for every program. Edition-aware diagnostics and
library compatibility shims will read the manifest/edition setting directly.
Unknown editions are rejected.

## Why editions instead of compiler versions

A compiler version says *which compiler* built a program. An edition says
*which language rules* the source expects. A 2027 compiler can still build a
`2026-11` program, and a program can move to `2027-05` only when its author is
ready.

## Deprecation policy

1. **Proposal:** a syntax or semantic change is documented in `docs/EDITIONS.md`
   with an edition tag and a migration example.
2. **Warning edition:** the old form still compiles and emits an actionable
   warning naming the replacement.
3. **Error edition:** one later edition turns the warning into a diagnostic
   with an automatic migration command where possible.
4. **Removal:** after two dated editions, the legacy path may be removed from
   the new edition only; `-edition legacy` keeps working until explicitly
   retired.

No feature is removed from all editions without a major release announcement.

## Candidate areas for future editions

These are *not* deprecated by `2026-11`; they are tracked here because they
currently have competing spellings or implicit behavior:

- untyped `array` / `dict` annotations versus element-typed forms;
- implicit numeric widening in function arguments;
- named-argument binding rules.

Removed aliases (canonical right side): `ahoy(...)` → `print(...)`, `len` →
`length`, `.dup()` → `.dupe()`, `when` → `#if`.


Each change will land with a concrete migration path and a new dated edition,
not a silent behavior change in an existing one.
