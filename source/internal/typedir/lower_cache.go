package typedir

import (
	"bytes"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Per-function lowering cache.
//
// Lowering a function body is the expensive part of Build on large programs.
// The signature/declaration set of a program changes far less often than a
// function body, so a lowered Function can be reused when its source file is
// unchanged and the program-wide declarations are identical. Whole-program
// alias pre-scans still run, but unchanged bodies skip AST lowering.
const lowerCacheVersion = "3"

// LowerCache stores lowered function bodies.
type LowerCache interface {
	Lookup(key string) (*Function, bool)
	Store(key string, fn *Function)
}

// DiskLowerCache is a content-addressed on-disk LowerCache grouped by source
// file, so a large program needs only a few cache-file reads.
type DiskLowerCache struct {
	Dir    string
	groups map[string]map[string]*Function
	// deltas holds only functions changed since the last full group write. On a
	// one-file edit writing a small delta is far cheaper than re-encoding every
	// function in the group.
	deltas map[string]map[string]*Function
	dirty  map[string]bool
}

func NewDiskLowerCache(dir string) *DiskLowerCache {
	return &DiskLowerCache{
		Dir: dir, groups: map[string]map[string]*Function{},
		deltas: map[string]map[string]*Function{}, dirty: map[string]bool{},
	}
}

func (c *DiskLowerCache) groupPath(group string) string {
	return filepath.Join(c.Dir, group+".gob")
}

func (c *DiskLowerCache) deltaPath(group string) string {
	return filepath.Join(c.Dir, group+".delta.gob")
}

func (c *DiskLowerCache) loadGroup(group string) map[string]*Function {
	if entries, ok := c.groups[group]; ok {
		return entries
	}
	entries := map[string]*Function{}
	if data, err := os.ReadFile(c.groupPath(group)); err == nil && len(data) > 0 {
		var decoded map[string]*Function
		if gob.NewDecoder(bytes.NewReader(data)).Decode(&decoded) == nil {
			entries = decoded
		}
	}
	if data, err := os.ReadFile(c.deltaPath(group)); err == nil && len(data) > 0 {
		var decoded map[string]*Function
		if gob.NewDecoder(bytes.NewReader(data)).Decode(&decoded) == nil {
			for key, fn := range decoded {
				entries[key] = fn
			}
		}
	}
	c.groups[group] = entries
	return entries
}

func (c *DiskLowerCache) Lookup(key string) (*Function, bool) {
	if c == nil || c.Dir == "" {
		return nil, false
	}
	group, entry, ok := splitCacheKey(key)
	if !ok {
		return nil, false
	}
	fn, found := c.loadGroup(group)[entry]
	return fn, found
}

func (c *DiskLowerCache) Store(key string, fn *Function) {
	if c == nil || c.Dir == "" || fn == nil {
		return
	}
	group, entry, ok := splitCacheKey(key)
	if !ok {
		return
	}
	c.loadGroup(group)[entry] = fn
	if c.deltas[group] == nil {
		c.deltas[group] = map[string]*Function{}
	}
	c.deltas[group][entry] = fn
	c.dirty[group] = true
}

func (c *DiskLowerCache) Flush() {
	if c == nil || c.Dir == "" {
		return
	}
	if err := os.MkdirAll(c.Dir, 0o755); err != nil {
		return
	}
	write := func(path string, entries map[string]*Function) bool {
		var buf bytes.Buffer
		if err := gob.NewEncoder(&buf).Encode(entries); err != nil {
			return false
		}
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
			return false
		}
		return os.Rename(tmp, path) == nil
	}
	for group := range c.dirty {
		delta := c.deltas[group]
		if len(delta) == 0 {
			delete(c.dirty, group)
			continue
		}
		// Small groups (or accumulated deltas) are cheaper to rewrite whole.
		if len(c.groups[group]) <= 512 || len(delta) > 512 {
			if write(c.groupPath(group), c.groups[group]) {
				_ = os.Remove(c.deltaPath(group))
				c.deltas[group] = map[string]*Function{}
			}
		} else if write(c.deltaPath(group), delta) {
			// keep accumulating so earlier deltas are not lost
		} else {
			continue
		}
		delete(c.dirty, group)
	}
}

// programDeclFingerprint hashes declarations that can change how any function
// body lowers: struct/enum/sum/contract definitions, globals, imports and all
// function signatures. Ordinary body edits do not change it.
func programDeclFingerprint(program *Program) string {
	// Semantic declarations only: source positions and initializer expressions
	// are deliberately excluded so a comment or line shift in one file does
	// not invalidate every function body's cache entry.
	var b strings.Builder
	for _, name := range program.Imports {
		b.WriteString("I:" + name + "\x00")
	}
	for _, def := range program.Structs {
		fmt.Fprintf(&b, "S:%s{", def.Name)
		for _, field := range def.Fields {
			fmt.Fprintf(&b, "%s:%s;", field.Name, field.Type)
		}
		b.WriteString("}\x00")
	}
	for _, def := range program.Enums {
		fmt.Fprintf(&b, "E:%s{", def.Name)
		for _, member := range def.Members {
			b.WriteString(member + ";")
		}
		b.WriteString("}\x00")
	}
	for _, def := range program.Sums {
		fmt.Fprintf(&b, "U:%s{", def.Name)
		for _, variant := range def.Variants {
			b.WriteString(variant.Name + ";")
		}
		b.WriteString("}\x00")
	}
	for _, def := range program.Contracts {
		b.WriteString("C:" + def.Name + "\x00")
	}
	for _, def := range program.CStructs {
		fmt.Fprintf(&b, "T:%s:%s\x00", def.Name, def.CType)
	}
	for _, v := range program.Globals {
		fmt.Fprintf(&b, "G:%s:%s:%t\x00", v.Name, v.Type, v.IsConst)
	}
	for _, v := range program.Statics {
		fmt.Fprintf(&b, "L:%s.%s:%s\x00", v.Function, v.Name, v.Type)
	}
	for _, sw := range program.SwitchExprs {
		fmt.Fprintf(&b, "W:%s:%s:%s\x00", sw.Name, sw.Result, sw.ParamType)
	}
	for _, fn := range program.Functions {
		fmt.Fprintf(&b, "F:%s:%s(", fn.Name, fn.Result)
		for _, param := range fn.Params {
			fmt.Fprintf(&b, "%s:%s;", param.Name, param.Type)
		}
		b.WriteString(")\x00")
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

func definesFingerprint() string {
	names := make([]string, 0, len(enabledDefines))
	for name := range enabledDefines {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

// functionLowerKey returns "group|entry". The group is the source file hash,
// the entry combines the function name with program declarations and defines.
// contentHash is the caller's once-per-file hash: hashing the file here would
// re-read it for every function in it (~2000 times on a large program).
func functionLowerKey(fn *Function, sourceFile, declFingerprint, contentHash string) string {
	var b strings.Builder
	b.WriteString("lower-v" + lowerCacheVersion)
	b.WriteByte(0)
	b.WriteString(fn.Name)
	b.WriteByte(0)
	b.WriteString(declFingerprint)
	b.WriteByte(0)
	b.WriteString(definesFingerprint())
	sum := sha256.Sum256([]byte(b.String()))
	group := sha256.Sum256([]byte(contentHash + "|" + sourceFile))
	return hex.EncodeToString(group[:]) + "|" + hex.EncodeToString(sum[:])
}
