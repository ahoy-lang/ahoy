package typedir

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/gob"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
)

// Function-level C emission cache.
//
// A typed-IR translation unit is emitted function by function after a shared
// preamble (types, runtime shims, globals, prototypes). The preamble captures
// every program-wide decision that can affect a function body, so a function's
// emitted C depends only on its source text and that preamble. Caching the C
// per function lets an incremental rebuild skip emission for unchanged
// functions. Entries are grouped by source file so a 3000-function program
// needs a few dozen cache-file reads rather than thousands.

// c11FunctionCacheVersion must be bumped whenever emitted C can change for an
// unchanged function IR (emitter edits, new shims, changed type spellings), or
// when the cache directory identity or entry layout changes, so stale entries
// from an older identity can never be reused.
const c11FunctionCacheVersion = "3"

// EmitterCache stores emitted C text for one function IR. temps is the number
// of generator temporaries (`__ahoy_tN`) consumed by that text; replaying it on
// a cache hit keeps the program-wide counter in step so a later function emits
// byte-identical names whether or not earlier functions were cached.
// Flush persists any pending entries after a whole translation unit has been
// emitted.
type EmitterCache interface {
	Lookup(key string) (text string, temps int, ok bool)
	Store(key string, text string, temps int)
	Flush()
}

// emitEntry is gob-encodable and versioned with c11FunctionCacheVersion.
type emitEntry struct {
	Text  string
	Temps int
}

// DiskEmitterCache stores one gob file per source-file group.
type DiskEmitterCache struct {
	Dir    string
	groups map[string]map[string]emitEntry
	dirty  map[string]bool
}

func NewDiskEmitterCache(dir string) *DiskEmitterCache {
	return &DiskEmitterCache{Dir: dir, groups: map[string]map[string]emitEntry{}, dirty: map[string]bool{}}
}

func computeTypedIRChecksum(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func preambleChecksum(text string) string {
	return computeTypedIRChecksum([]byte(text))
}

func (c *DiskEmitterCache) groupPath(group string) string {
	return filepath.Join(c.Dir, group+".gob")
}

func (c *DiskEmitterCache) loadGroup(group string) map[string]emitEntry {
	if entries, ok := c.groups[group]; ok {
		return entries
	}
	entries := map[string]emitEntry{}
	data, err := os.ReadFile(c.groupPath(group))
	if err == nil && len(data) > 0 {
		if decoded := gobDecodeEntries(data); decoded != nil {
			entries = decoded
		}
	}
	c.groups[group] = entries
	return entries
}

func gobDecodeEntries(data []byte) map[string]emitEntry {
	var entries map[string]emitEntry
	if err := gob.NewDecoder(bytes.NewReader(data)).Decode(&entries); err != nil {
		return nil
	}
	return entries
}

func (c *DiskEmitterCache) Lookup(key string) (string, int, bool) {
	if c == nil || c.Dir == "" {
		return "", 0, false
	}
	group, entry, ok := splitCacheKey(key)
	if !ok {
		return "", 0, false
	}
	saved, found := c.loadGroup(group)[entry]
	return saved.Text, saved.Temps, found
}

func (c *DiskEmitterCache) Store(key, text string, temps int) {
	if c == nil || c.Dir == "" || text == "" {
		return
	}
	group, entry, ok := splitCacheKey(key)
	if !ok {
		return
	}
	c.loadGroup(group)[entry] = emitEntry{Text: text, Temps: temps}
	c.dirty[group] = true
}

func (c *DiskEmitterCache) Flush() {
	if c == nil || c.Dir == "" || len(c.dirty) == 0 {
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

func splitCacheKey(key string) (string, string, bool) {
	parts := strings.SplitN(key, "|", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// functionIRKey returns "group|entry": the group is one source file's content,
// the entry is one function within it. Falling back to the full IR hash keeps
// hand-built IR (no readable source file) safe.
func functionIRKey(fn *Function, preambleHash, fileHash, file string, startTemp int) string {
	var group, entry []byte
	group = appendField(group, "c11fn-v"+c11FunctionCacheVersion)
	group = appendField(group, preambleHash)
	group = appendField(group, file)
	group = appendField(group, fileHash)
	entry = appendField(entry, fn.Name)
	if fileHash == "" {
		entry = appendFunction(entry, fn)
	} else {
		entry = appendField(entry, preambleHash)
		entry = appendField(entry, fileHash)
	}
	// The generator's temporary counter is program-wide. Include the value at
	// function entry so cached C can never be replayed at a different counter
	// position (that would change only names, but would break byte parity).
	entry = appendUint(entry, uint64(startTemp))
	return computeTypedIRChecksum(group) + "|" + computeTypedIRChecksum(entry)
}

func appendUint(buf []byte, n uint64) []byte {
	var tmp [8]byte
	binary.LittleEndian.PutUint64(tmp[:], n)
	return append(buf, tmp[:]...)
}

func appendField(buf []byte, s string) []byte {
	buf = appendUint(buf, uint64(len(s)))
	return append(buf, s...)
}

func appendPosition(buf []byte, p Position) []byte {
	buf = appendField(buf, p.File)
	buf = appendUint(buf, uint64(p.Line))
	return appendUint(buf, uint64(p.Col))
}

func appendExpr(buf []byte, e *Expr) []byte {
	if e == nil {
		return append(buf, 0xff)
	}
	buf = append(buf, byte(e.Kind))
	buf = appendField(buf, string(e.Type))
	buf = appendField(buf, e.Value)
	buf = appendField(buf, e.Param)
	buf = appendField(buf, e.Root)
	buf = appendUint(buf, uint64(len(e.FieldNames)))
	for _, name := range e.FieldNames {
		buf = appendField(buf, name)
	}
	buf = appendUint(buf, uint64(len(e.ContractCases)))
	for _, arm := range e.ContractCases {
		buf = appendUint(buf, uint64(arm.Tag))
		buf = appendField(buf, arm.Function)
	}
	buf = appendPosition(buf, e.Position)
	buf = appendUint(buf, uint64(len(e.Args)))
	for _, arg := range e.Args {
		buf = appendExpr(buf, arg)
	}
	return buf
}

func appendStmts(buf []byte, list []Stmt) []byte {
	buf = appendUint(buf, uint64(len(list)))
	for i := range list {
		s := &list[i]
		buf = append(buf, byte(s.Kind))
		buf = appendField(buf, s.Name)
		buf = appendField(buf, string(s.Type))
		buf = append(buf, boolByte(s.Transparent))
		buf = appendField(buf, s.Member)
		buf = appendField(buf, string(s.BaseType))
		buf = append(buf, boolByte(s.IsStatic))
		buf = appendField(buf, s.Key)
		buf = appendField(buf, s.Value)
		buf = appendPosition(buf, s.Position)
		buf = appendExpr(buf, s.Expr)
		buf = appendExpr(buf, s.Index)
		buf = appendExpr(buf, s.Base)
		buf = appendExpr(buf, s.End)
		buf = appendUint(buf, uint64(len(s.Results)))
		for _, result := range s.Results {
			buf = appendExpr(buf, result)
		}
		buf = appendUint(buf, uint64(len(s.Targets)))
		for _, name := range s.Targets {
			buf = appendField(buf, name)
		}
		buf = append(buf, boolByte(s.Lvalue))
		buf = appendStmts(buf, s.Body)
		buf = appendStmts(buf, s.Else)
		buf = appendUint(buf, uint64(len(s.Cases)))
		for _, arm := range s.Cases {
			buf = append(buf, boolByte(arm.Default))
			buf = appendUint(buf, uint64(len(arm.Values)))
			for _, value := range arm.Values {
				buf = appendExpr(buf, value)
			}
			buf = appendStmts(buf, arm.Body)
		}
	}
	return buf
}

func boolByte(v bool) byte {
	if v {
		return 1
	}
	return 0
}

func appendFunction(buf []byte, fn *Function) []byte {
	if fn == nil {
		return append(buf, 0xff)
	}
	buf = appendField(buf, fn.Name)
	buf = appendField(buf, string(fn.Result))
	buf = appendPosition(buf, fn.Position)
	buf = appendUint(buf, uint64(len(fn.Params)))
	for _, param := range fn.Params {
		buf = appendField(buf, param.Name)
		buf = appendField(buf, string(param.Type))
		buf = appendPosition(buf, param.Position)
		buf = appendExpr(buf, param.Default)
	}
	buf = appendStmts(buf, fn.Body)
	buf = appendStmts(buf, fn.Defers)
	return buf
}

// sourceFileHash hashes one source file once per emission.
func sourceFileHash(path string, seen map[string]string) string {
	if path == "" {
		return ""
	}
	if hash, ok := seen[path]; ok {
		return hash
	}
	data, err := os.ReadFile(path)
	if err != nil {
		seen[path] = ""
		return ""
	}
	hash := computeTypedIRChecksum(data)
	seen[path] = hash
	return hash
}
