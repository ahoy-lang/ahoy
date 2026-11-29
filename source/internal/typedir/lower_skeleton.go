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

	ahoy "ahoy"
)

// lowerSkeleton holds the interprocedural pre-scan results that depend only on
// declarations, not on function bodies. Caching them lets a one-file body edit
// skip whole-program alias analysis.
type lowerSkeleton struct {
	Aliases       map[string]string
	ReturnPaths   map[string]string
	CalleeAliases map[string][][2]string
	FuncParams    map[string][]string
	ImportedFuncs map[string]bool
}

type skeletonCache interface {
	LookupSkeleton(key string) (*lowerSkeleton, bool)
	StoreSkeleton(key string, s *lowerSkeleton)
}

func (c *DiskLowerCache) skeletonPath(key string) string {
	return filepath.Join(c.Dir, "skeleton-"+key+".gob")
}

func (c *DiskLowerCache) LookupSkeleton(key string) (*lowerSkeleton, bool) {
	if c == nil || c.Dir == "" {
		return nil, false
	}
	data, err := os.ReadFile(c.skeletonPath(key))
	if err != nil || len(data) == 0 {
		return nil, false
	}
	var s lowerSkeleton
	if err := gob.NewDecoder(bytes.NewReader(data)).Decode(&s); err != nil {
		return nil, false
	}
	return &s, true
}

func (c *DiskLowerCache) StoreSkeleton(key string, s *lowerSkeleton) {
	if c == nil || c.Dir == "" || s == nil {
		return
	}
	if err := os.MkdirAll(c.Dir, 0o755); err != nil {
		return
	}
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(s); err != nil {
		return
	}
	path := c.skeletonPath(key)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

// astDeclFingerprint hashes declaration-level facts from the merged AST. A
// body-only edit leaves this unchanged, so it is a safe key for pre-scan state.
func astDeclFingerprint(all *ahoy.ASTNode) string {
	parts := []string{}
	var walk func(*ahoy.ASTNode)
	walk = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		switch n.Type {
		case ahoy.NODE_FUNCTION:
			b := strings.Builder{}
			b.WriteString("F:" + n.Value + ":" + n.DataType + ":")
			if len(n.Children) > 0 && n.Children[0] != nil {
				for _, p := range n.Children[0].Children {
					b.WriteString(p.Value + ":" + p.DataType + ";")
				}
			}
			parts = append(parts, b.String())
			return // do not descend into bodies
		case ahoy.NODE_STRUCT_DECLARATION, ahoy.NODE_ENUM_DECLARATION,
			ahoy.NODE_SUM_DECLARATION, ahoy.NODE_CONTRACT_DECLARATION,
			ahoy.NODE_CONSTANT_DECLARATION, ahoy.NODE_VARIABLE_DECLARATION,
			ahoy.NODE_IMPORT_STATEMENT, ahoy.NODE_PROGRAM_DECLARATION:
			parts = append(parts, fmt.Sprintf("%d:%s:%s", n.Type, n.Value, n.DataType))
			if n.Type == ahoy.NODE_STRUCT_DECLARATION || n.Type == ahoy.NODE_SUM_DECLARATION ||
				n.Type == ahoy.NODE_CONTRACT_DECLARATION {
				for _, child := range n.Children {
					parts = append(parts, fmt.Sprintf("  %d:%s:%s", child.Type, child.Value, child.DataType))
				}
			}
			return
		}
		for _, child := range n.Children {
			walk(child)
		}
	}
	walk(all)
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}
