package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// Generated-C cache.
//
// With -cache, a steady-state build still paid for parse, lint and C codegen
// because the on-disk cache stores the AST, not the generated translation
// units. Codegen is deterministic for a fixed input set, so cache the C files
// under a fingerprint of every source, imported C header, define and codegen
// flag. A hit skips generateC entirely; parse/lint still run (and can reuse
// their own cache), so diagnostics and validation are unchanged.
//
// The fingerprint is computed after the package loader has resolved imports,
// which means it already covers every .ahoy file and C header that can affect
// codegen. A new file or import therefore changes the fingerprint naturally.

const codegenCacheFingerprintFile = "fingerprint"
const codegenCacheHeaderFile = "header.h"

// codegenCacheVersion is bumped when generated C can change without any input
// file, define or flag changing (i.e. a codegen edit). The executable size is
// also part of the key, but size alone is not a guarantee; this constant is
// the safety net. Keep it in sync with codegen changes.
const codegenCacheVersion = "4"

// codegenCacheProgramName gives each program/source directory/target its own
// directory, so two projects with the same `program` name cannot evict each
// other's cache.
func codegenCacheProgramName(programName, sourceFile, target string) string {
	base := filepath.Base(programName)
	if base == "" || base == "." {
		base = "program"
	}
	base = sanitizeCacheName(base)
	dirKey := ""
	if sourceFile != "" {
		if abs, err := filepath.Abs(sourceFile); err == nil {
			dirKey = computeChecksum(filepath.Dir(abs))[:8]
		}
	}
	out := base
	if dirKey != "" {
		out += "-" + dirKey
	}
	if target != "" {
		out += "-" + sanitizeCacheName(target)
	}
	return out
}

func sanitizeCacheName(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

func codegenCacheDir(program string) string {
	cacheDir, err := os.UserCacheDir()
	if err != nil || cacheDir == "" {
		cacheDir = os.TempDir()
	}
	return filepath.Join(cacheDir, "ahoy", "build", "genc", program)
}

// codegenCacheKeyDir keeps one directory per fingerprint, so alternating
// debug configurations (for example Bell's shot vs play defines, or a normal
// compiler vs a race build) do not evict each other's generated C.
func codegenCacheKeyDir(program, key string) string {
	return filepath.Join(codegenCacheDir(program), key)
}

// codegenCacheKey hashes the actual codegen inputs. validationFingerprint
// already covers every source file, C header and -D define; the remaining
// fields are the options that change emitted C without changing the AST.
func codegenCacheKey(packages []*Package, sourceFile, target string, release, showLeaks, fast bool) string {
	return codegenCacheKeyForBackend(packages, sourceFile, target, release, showLeaks, fast, false)
}

// typedIRCodegenCacheKey deliberately uses the same content-addressed cache
// storage as legacy codegen, but a disjoint identity. A typed-IR translation
// unit must never be served to the AST-to-C backend (or vice versa).
func typedIRCodegenCacheKey(packages []*Package, sourceFile, target string, release, showLeaks, fast bool) string {
	return codegenCacheKeyForBackend(packages, sourceFile, target, release, showLeaks, fast, true)
}

func codegenCacheKeyForBackend(packages []*Package, sourceFile, target string, release, showLeaks, fast, typedIR bool) string {
	var b strings.Builder
	b.WriteString(validationFingerprint(packages, buildDefines))
	b.WriteString("\x00backend:")
	if typedIR {
		b.WriteString("typed-ir")
	} else {
		b.WriteString("legacy")
	}
	b.WriteString("\x00src:")
	b.WriteString(sourceFile)
	b.WriteString("\x00target:")
	b.WriteString(target)
	b.WriteString("\x00flags:")
	fmt.Fprintf(&b, "single_tu=%t;arena=%s;marks=%t;bump=%t;alias=%t;isl=%t;fstring=%t;crash=%t;bounds=%t;arena_debug=%t;release=%t;leaks=%t;fast=%t;checked_arith=%t",
		singleTU, arenaRoutingLevel, arenaMarksEnabled, frameBumpArena, structAlias, inlineArraySlot, fstringLegacy,
		CrashLineTracking, !noBoundsChecks, ArenaDebug, release, showLeaks, fast, checkedArithmetic)
	b.WriteString("\x00call:")
	b.WriteString(currentCallTarget)
	b.WriteString("\x00edition:")
	b.WriteString(currentEdition)
	b.WriteString("\x00go:")
	b.WriteString(runtime.Version())
	b.WriteString("\x00codegen:")
	b.WriteString(codegenCacheVersion)

	// Rebuilding the compiler must invalidate cached C even when the source is
	// unchanged: codegen itself may have changed. Size plus a one-minute mtime
	// bucket lets copies of the same build made together share a cache while a
	// later rebuild invalidates it. codegenCacheVersion covers a same-size
	// rebuild within the same minute.
	appendCompilerIdentity(&b)
	return computeChecksum(b.String())
}

// appendCompilerIdentity invalidates caches when the compiler binary changes.
// Size plus a one-minute mtime bucket lets copies of the same build made
// together share a cache while a later rebuild invalidates it.
func appendCompilerIdentity(b *strings.Builder) {
	if exe, err := os.Executable(); err == nil {
		if fi, err := os.Stat(exe); err == nil {
			fmt.Fprintf(b, "\x00exe:%d:%d", fi.Size(), fi.ModTime().Unix()/60)
		}
	}
}

func loadCodegenCache(program, key string) (string, map[string]string, bool) {
	dir := codegenCacheKeyDir(program, key)
	got, err := os.ReadFile(filepath.Join(dir, codegenCacheFingerprintFile))
	if err != nil || strings.TrimSpace(string(got)) != key {
		return "", nil, false
	}
	header, err := os.ReadFile(filepath.Join(dir, codegenCacheHeaderFile))
	if err != nil {
		return "", nil, false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", nil, false
	}
	files := make(map[string]string, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == codegenCacheFingerprintFile || name == codegenCacheHeaderFile {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return "", nil, false
		}
		files[name] = string(data)
	}
	if files["main.c"] == "" {
		return "", nil, false
	}
	return string(header), files, true
}

func saveCodegenCache(program, key, header string, files map[string]string) {
	if files["main.c"] == "" {
		return
	}
	for name := range files {
		if filepath.Base(name) != name {
			return // unexpected nested name; do not write outside the cache dir
		}
	}

	dir := codegenCacheKeyDir(program, key)
	// Write files before the fingerprint. A crash halfway through leaves a
	// cache that loadCodegenCache rejects, never a half-valid hit.
	if err := os.RemoveAll(dir); err != nil {
		return
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return
	}
	if err := os.WriteFile(filepath.Join(dir, codegenCacheHeaderFile), []byte(header), 0644); err != nil {
		return
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
			return
		}
	}
	_ = os.WriteFile(filepath.Join(dir, codegenCacheFingerprintFile), []byte(key+"\n"), 0644)
	pruneCodegenCache(program, key)
}

// pruneCodegenCache keeps the three newest fingerprints per program. Each
// entry is several MB of generated C, so retaining every edit would grow the
// cache without bound; three covers normal alternation (for example play/shot
// builds and a debug compiler variant) without churn.
func pruneCodegenCache(program, keepKey string) {
	base := codegenCacheDir(program)
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	type entryInfo struct {
		name    string
		modTime int64
	}
	var dirs []entryInfo
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == keepKey {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		dirs = append(dirs, entryInfo{name: entry.Name(), modTime: info.ModTime().UnixNano()})
	}
	if len(dirs) < 3 {
		return
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].modTime > dirs[j].modTime })
	for i := 2; i < len(dirs); i++ {
		_ = os.RemoveAll(filepath.Join(base, dirs[i].name))
	}
}
