# Ahoy package manifests

A directory can contain an `ahoy.toml` manifest next to its entry `.ahoy`
file. The compiler reads it before loading the program.

```toml
[package]
name = "my-game"
version = "0.1.0"
edition = "2026-11"
sources = ["main.ahoy", "src/*.ahoy"]

[dependencies]
mathlib = "vendor/mathlib@^0.2.0"
json = "registry:serde@^1.0.0"

[registry]
root = "/opt/ahoy-registry"   # local registry, or use url below
# url = "https://packages.example.com/ahoy"
# cache = ".ahoy/registry"    # download cache for url-based registries
```

## Fields

- `name`: checked against the `program NAME` declaration when one exists.
- `version`: semantic version string used by dependency pins.
- `edition`: must match the compiler's `-edition` (or be `legacy`).
- `sources`: when present, only these `.ahoy` files join the program; a stray
  scratch file in the directory no longer changes the build.
- `[dependencies]`: local paths (`path` or `path@constraint`) or registry
  packages (`registry:name@constraint`). Several logical names may target the
  same registry package.
- `[registry]`: `root` for a local registry, `url` for an HTTP registry, and
  `cache` for downloaded packages. Environment overrides are
  `AHOY_REGISTRY`, `AHOY_REGISTRY_URL`, and `AHOY_REGISTRY_CACHE`.

## Version constraints

Unversioned dependencies only need to exist. A pinned dependency must contain
its own `ahoy.toml`. Constraints support exact versions, `^`, `~`,
comparators (`>=1.0.0 <2.0.0`), and `*`. A missing manifest or a version
outside the constraint is a build error naming both the constraint and the
declared version.

## Lockfile

Generate or refresh a lock with:

```bash
ahoy -f main.ahoy -lock
```

`ahoy.lock` records the resolved path, exact version, and a SHA-256 checksum of
each dependency's `ahoy.toml` and `.ahoy` sources (build output, `dist`, and
VCS metadata are ignored). Normal builds require the lock when the manifest has
dependencies. They fail on a missing entry, stale checksum, path change, or a
locked version that no longer satisfies its constraint.

## Registry sources

A local registry is a directory of `name/version/` package directories, each
with its own `ahoy.toml` and `.ahoy` sources. An HTTP registry serves
`<url>/<name>/index.json` with a `{"versions": [...]}` body and packages as
`<url>/<name>/<version>.tar.gz` tarballs. Downloads are cached on disk and
verified with the same SHA-256 checksum as local packages. Nothing is fetched
unless a dependency uses the explicit `registry:` prefix.

When several dependencies target one registry package, every constraint is
applied together and the highest available version satisfying all of them is
locked. If the constraints are mutually exclusive, the build fails with a
`registry conflict` naming them instead of locking two different copies.

`ahoy.lock` records `source = "registry"`, the registry package name, the
chosen version, and its checksum. Builds re-verify the cached or local package
against that checksum, so a mutated download cache fails just like a mutated
vendored path. Local-path dependencies continue to work unchanged.
