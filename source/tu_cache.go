package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// Per-translation-unit generated-C cache.
//
// The whole-program generated-C cache stores the complete `files` map under
// one fingerprint, so a one-file edit invalidates every translation unit.
// This layer caches each emitted file separately. A per-file TU
// (`main_<slug>.c`) is keyed by the fingerprint of *that source file* plus the
// generated header and shared codegen inputs; an unchanged file therefore
// keeps its cache entry and content across rebuilds that touch other files.
// The shared `main.c` / `main.h` are keyed by all sources because they contain
// program-wide runtime and declarations.
//
// Backend identity is part of every key: legacy multi-TU C and typed-IR C11
// can never be served to each other. A version constant, the codegen cache
// version, the Go version and the compiler binary identity guard against
// codegen edits that do not change any input file.
const tuCacheVersion = "1"

type tuCacheReport struct {
	Reused      []string
	Regenerated []string
}

func tuCacheProgramName(programName, sourceFile, target string) string {
	return codegenCacheProgramName(programName, sourceFile, target)
}

func tuCacheDir(program, backend, key string) string {
	cacheDir, err := os.UserCacheDir()
	if err != nil || cacheDir == "" {
		cacheDir = os.TempDir()
	}
	return filepath.Join(cacheDir, "ahoy", "build", "genc-tu", program, backend, key)
}

// tuDependencyPackages returns the packages whose content can affect one
// generated file. Shared translation units depend on the whole program; a
// per-source TU depends only on the source that produced it (plus the shared
// header, which is folded into the key separately).
func tuDependencyPackages(name string, packages []*Package) []*Package {
	if name == "main.c" || name == "main.h" || !strings.HasSuffix(name, ".c") {
		return packages
	}
	slug := strings.TrimSuffix(strings.TrimPrefix(name, "main_"), ".c")
	for _, p := range packages {
		for _, file := range p.Files {
			if slugForSource(file.Path) == slug {
				return []*Package{{Name: p.Name, Files: []PackageFile{file}}}
			}
		}
	}
	// Unknown TU: fall back to the whole program rather than risk a stale hit.
	return packages
}

func tuCacheKey(program, backend, name string, deps []*Package, defines []string, header string, target string, release, showLeaks, fast bool) string {
	var b strings.Builder
	b.WriteString("tu-v")
	b.WriteString(tuCacheVersion)
	b.WriteString("\x00codegen:")
	b.WriteString(codegenCacheVersion)
	b.WriteString("\x00backend:")
	b.WriteString(backend)
	b.WriteString("\x00tu:")
	b.WriteString(name)
	b.WriteString("\x00deps:")
	b.WriteString(validationFingerprint(deps, defines))
	b.WriteString("\x00header:")
	b.WriteString(computeChecksum(header))
	b.WriteString("\x00target:")
	b.WriteString(target)
	fmt.Fprintf(&b, "\x00flags:release=%t;leaks=%t;fast=%t;single=%t;arena=%s;crash=%t;bounds=%t",
		release, showLeaks, fast, singleTU, arenaRoutingLevel, CrashLineTracking, !noBoundsChecks)
	b.WriteString("\x00go:")
	b.WriteString(runtime.Version())
	appendCompilerIdentity(&b)
	return computeChecksum(b.String())
}

func saveTUCachedFile(program, backend, key, content string) error {
	if content == "" {
		return nil
	}
	dir := tuCacheDir(program, backend, key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "body.c.tmp")
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, "body.c")); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "fingerprint"), []byte(key), 0o644)
}

func loadTUCachedFile(program, backend, key string) (string, bool) {
	dir := tuCacheDir(program, backend, key)
	stamp, err := os.ReadFile(filepath.Join(dir, "fingerprint"))
	if err != nil || strings.TrimSpace(string(stamp)) != key {
		return "", false
	}
	data, err := os.ReadFile(filepath.Join(dir, "body.c"))
	if err != nil || len(data) == 0 {
		return "", false
	}
	return string(data), true
}

// reuseTUCachedFiles resolves each generated translation unit through the
// per-TU cache. Unchanged files keep their previously generated content; only
// changed units get new cache entries.
func reuseTUCachedFiles(program, backend string, files map[string]string, packages []*Package, defines []string, header, target string, release, showLeaks, fast bool) tuCacheReport {
	var report tuCacheReport
	if files == nil {
		return report
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		content := files[name]
		key := tuCacheKey(program, backend, name, tuDependencyPackages(name, packages), defines, header, target, release, showLeaks, fast)
		if cached, ok := loadTUCachedFile(program, backend, key); ok {
			files[name] = cached
			report.Reused = append(report.Reused, name)
			continue
		}
		if err := saveTUCachedFile(program, backend, key, content); err == nil {
			report.Regenerated = append(report.Regenerated, name)
		}
	}
	return report
}
