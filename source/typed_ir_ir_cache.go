package main

import (
	"bytes"
	"encoding/gob"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"ahoy/source/internal/typedir"
)

// Lowered typed-IR cache.
//
// The generated-C cache skips the entire backend on an unchanged build. A
// second, finer layer caches the lowered and optimized Program itself, keyed
// only by inputs that can change the IR: source/header contents, -D defines,
// the compiler identity and the lowering schema. Codegen flags such as
// -release, -fast or -debug-info change emitted C but not the IR, so a build
// that differs only in those flags can reuse the IR and re-emit instead of
// parsing, lowering and optimizing the whole program again.
//
// This complements (and never replaces) the generated-C cache: a full hit is
// still cheaper because it skips emission too.
const typedIRCacheVersion = "4"

func typedIRCacheProgramName(programName, sourceFile, target string) string {
	return codegenCacheProgramName(programName, sourceFile, target)
}

func typedIRCacheKey(packages []*Package, defines []string) string {
	var b strings.Builder
	b.WriteString("typedir-lowered-v")
	b.WriteString(typedIRCacheVersion)
	b.WriteString("\x00validation:")
	b.WriteString(validationFingerprint(packages, defines))
	// Checked-arithmetic mode changes lowering/optimization (no constant
	// folding of trapping integer ops), so it is part of the IR identity.
	b.WriteString("\x00flags:")
	b.WriteString(typedIRCheckedFlagKey())
	b.WriteString("\x00go:")
	b.WriteString(runtime.Version())
	appendCompilerIdentity(&b)
	return computeChecksum(b.String())
}

func typedIRCacheDir(program, key string) string {
	cacheDir, err := os.UserCacheDir()
	if err != nil || cacheDir == "" {
		cacheDir = os.TempDir()
	}
	return filepath.Join(cacheDir, "ahoy", "build", "typedir-ir", program, key)
}

func saveTypedIRProgram(program, key string, p *typedir.Program) error {
	dir := typedIRCacheDir(program, key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(p); err != nil {
		return fmt.Errorf("encode lowered typed IR: %w", err)
	}
	tmp := filepath.Join(dir, "program.gob.tmp")
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, "program.gob")); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "fingerprint"), []byte(key), 0o644)
}

func loadTypedIRProgram(program, key string) (*typedir.Program, bool) {
	dir := typedIRCacheDir(program, key)
	stamp, err := os.ReadFile(filepath.Join(dir, "fingerprint"))
	if err != nil || strings.TrimSpace(string(stamp)) != key {
		return nil, false
	}
	data, err := os.ReadFile(filepath.Join(dir, "program.gob"))
	if err != nil || len(data) == 0 {
		return nil, false
	}
	var p typedir.Program
	if err := gob.NewDecoder(bytes.NewReader(data)).Decode(&p); err != nil {
		return nil, false
	}
	// gob decodes pointer fields independently; re-link Main to the decoded
	// function object so verification's identity check holds.
	if p.Main != nil {
		for _, fn := range p.Functions {
			if fn != nil && fn.Name == p.Main.Name {
				p.Main = fn
				break
			}
		}
	}
	if err := p.Verify(); err != nil {
		return nil, false
	}
	return &p, true
}
