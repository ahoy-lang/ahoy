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
const lowerCacheVersion = "1"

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
	dirty  map[string]bool
}

func NewDiskLowerCache(dir string) *DiskLowerCache {
	return &DiskLowerCache{Dir: dir, groups: map[string]map[string]*Function{}, dirty: map[string]bool{}}
}

func (c *DiskLowerCache) groupPath(group string) string {
	return filepath.Join(c.Dir, group+".gob")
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
	c.dirty[group] = true
}

func (c *DiskLowerCache) Flush() {
	if c == nil || c.Dir == "" {
		return
	}
	if err := os.MkdirAll(c.Dir, 0o755); err != nil {
		return
	}
	for group := range c.dirty {
		var buf bytes.Buffer
		if err := gob.NewEncoder(&buf).Encode(c.groups[group]); err != nil {
			continue
		}
		path := c.groupPath(group)
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
			continue
		}
		if err := os.Rename(tmp, path); err != nil {
			continue
		}
		delete(c.dirty, group)
	}
}

// programDeclFingerprint hashes declarations that can change how any function
// body lowers: struct/enum/sum/contract definitions, globals, imports and all
// function signatures. Ordinary body edits do not change it.
func programDeclFingerprint(program *Program) string {
	var buf bytes.Buffer
	enc := gob.NewEncoder(&buf)
	_ = enc.Encode(program.Imports)
	_ = enc.Encode(program.Structs)
	_ = enc.Encode(program.Enums)
	_ = enc.Encode(program.Sums)
	_ = enc.Encode(program.Contracts)
	_ = enc.Encode(program.CStructs)
	_ = enc.Encode(program.Globals)
	_ = enc.Encode(program.Statics)
	_ = enc.Encode(program.SwitchExprs)
	sigs := make([]string, 0, len(program.Functions))
	for _, fn := range program.Functions {
		sigs = append(sigs, fmt.Sprintf("%s:%s", fn.Name, fn.Result))
		for _, p := range fn.Params {
			sigs = append(sigs, p.Name+":"+string(p.Type))
		}
	}
	sort.Strings(sigs)
	_ = enc.Encode(sigs)
	sum := sha256.Sum256(buf.Bytes())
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
func functionLowerKey(fn *Function, sourceFile string, declFingerprint string) string {
	data, err := os.ReadFile(sourceFile)
	contentHash := ""
	if err == nil {
		sum := sha256.Sum256(data)
		contentHash = hex.EncodeToString(sum[:])
	}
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
