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

// lowerSkeleton holds every builder/program fact that depends only on
// declarations, not on function bodies. Restoring it on a cache hit lets a
// one-file body edit skip all whole-program pre-scans: interprocedural alias
// analysis, C header scanning, and the struct/contract/sum/enum/global/function
// declaration passes.
// lowerSkeletonVersion invalidates gob files written by an older struct layout.
const lowerSkeletonVersion = "2"

type lowerSkeleton struct {
	// Interprocedural alias analysis.
	Aliases       map[string]string
	ReturnPaths   map[string]string
	CalleeAliases map[string][][2]string
	FuncParams    map[string][]string
	ImportedFuncs map[string]bool

	// C header declarations (cFuncInfo has unexported fields, so store pairs).
	CVoidFuncs   map[string]bool
	CFuncResults map[string]string
	CCFuncs      map[string][2]string
	VoidBuiltins map[string]bool

	// Declaration-level program state.
	Imports   []string
	CStructs  []*CStructDef
	Structs   []*StructDef
	Enums     []*EnumDef
	Sums      []*SumDef
	Contracts []*ContractDef
	Globals   []*GlobalVar

	// Function headers. Bodies are lowered per source file and never stored
	// here; shallow copies with empty bodies avoid aliasing the live functions.
	Functions []*Function
	Methods   map[string]map[string]*Function
}

func emptyStringMap() map[string]string        { return map[string]string{} }
func emptyBoolMap() map[string]bool            { return map[string]bool{} }
func emptyStringSliceMap() map[string][]string { return map[string][]string{} }
func emptyAliasMap() map[string][][2]string    { return map[string][][2]string{} }
func emptyCFuncMap() map[string][2]string      { return map[string][2]string{} }

// snapshotSkeleton captures the declaration phase before any function body is
// lowered, so cached functions always have empty bodies.
func snapshotSkeleton(b *builder) *lowerSkeleton {
	s := &lowerSkeleton{
		Aliases:       b.aliases,
		ReturnPaths:   b.returnPaths,
		CalleeAliases: b.calleeAliases,
		FuncParams:    b.funcParams,
		ImportedFuncs: b.importedFuncs,
		CVoidFuncs:    b.cVoidFuncs,
		CFuncResults:  b.cFuncResults,
		VoidBuiltins:  b.voidBuiltins,
		CCFuncs:       map[string][2]string{},
		Imports:       append([]string(nil), b.program.Imports...),
		CStructs:      b.program.CStructs,
		Structs:       b.program.Structs,
		Enums:         b.program.Enums,
		Sums:          b.program.Sums,
		Contracts:     b.program.Contracts,
		Globals:       b.program.Globals,
		Functions:     []*Function{},
		Methods:       map[string]map[string]*Function{},
	}
	for name, info := range b.cCFuncs {
		s.CCFuncs[name] = [2]string{info.name, info.result}
	}
	copies := map[string]*Function{}
	for _, fn := range b.funcs {
		clone := *fn
		clone.Body = nil
		clone.Defers = nil
		copies[fn.Name] = &clone
		s.Functions = append(s.Functions, &clone)
	}
	// Keep snapshot order stable so disk caches are deterministic.
	sort.Slice(s.Functions, func(i, j int) bool { return s.Functions[i].Name < s.Functions[j].Name })
	for receiver, methods := range b.methods {
		s.Methods[receiver] = map[string]*Function{}
		for name, fn := range methods {
			s.Methods[receiver][name] = copies[fn.Name]
		}
	}
	return s
}

// restore rebuilds the builder maps from the persisted program slices so map
// entries and program declarations share the same pointers (backends mutate
// through those pointers).
func (s *lowerSkeleton) restore(b *builder) {
	b.aliases = s.Aliases
	if b.aliases == nil {
		b.aliases = emptyStringMap()
	}
	b.returnPaths = s.ReturnPaths
	if b.returnPaths == nil {
		b.returnPaths = emptyStringMap()
	}
	b.calleeAliases = s.CalleeAliases
	if b.calleeAliases == nil {
		b.calleeAliases = emptyAliasMap()
	}
	b.funcParams = s.FuncParams
	if b.funcParams == nil {
		b.funcParams = emptyStringSliceMap()
	}
	b.importedFuncs = s.ImportedFuncs
	if b.importedFuncs == nil {
		b.importedFuncs = emptyBoolMap()
	}

	b.cVoidFuncs = s.CVoidFuncs
	if b.cVoidFuncs == nil {
		b.cVoidFuncs = emptyBoolMap()
	}
	b.cFuncResults = s.CFuncResults
	if b.cFuncResults == nil {
		b.cFuncResults = emptyStringMap()
	}
	b.voidBuiltins = s.VoidBuiltins
	if b.voidBuiltins == nil {
		b.voidBuiltins = emptyBoolMap()
	}
	b.cCFuncs = map[string]cFuncInfo{}
	for name, pair := range s.CCFuncs {
		b.cCFuncs[name] = cFuncInfo{name: pair[0], result: pair[1]}
	}
	// Headers are only consumed by the collectors we are skipping.
	b.headerData = map[string]string{}

	b.program.Imports = append([]string(nil), s.Imports...)
	b.program.CStructs = s.CStructs
	b.program.Structs = s.Structs
	b.program.Enums = s.Enums
	b.program.Sums = s.Sums
	b.program.Contracts = s.Contracts
	b.program.Globals = s.Globals

	b.cstructs = map[string]*CStructDef{}
	for _, def := range s.CStructs {
		b.cstructs[def.Name] = def
	}
	b.structs = map[string]*StructDef{}
	for _, def := range s.Structs {
		b.structs[def.Name] = def
	}
	b.enums = map[string]*EnumDef{}
	for _, def := range s.Enums {
		b.enums[def.Name] = def
	}
	b.sums = map[string]*SumDef{}
	for _, def := range s.Sums {
		b.sums[def.Name] = def
	}
	b.contractDefs = map[string]*ContractDef{}
	b.contracts = emptyBoolMap()
	for _, def := range s.Contracts {
		b.contractDefs[def.Name] = def
		b.contracts[def.Name] = true
	}
	b.globals = map[string]Type{}
	for _, g := range s.Globals {
		b.globals[g.Name] = g.Type
	}

	b.funcs = map[string]*Function{}
	for _, fn := range s.Functions {
		b.funcs[fn.Name] = fn
	}
	b.methods = s.Methods
	if b.methods == nil {
		b.methods = map[string]map[string]*Function{}
	}
	b.statics = map[string]Type{}
	b.taskRoots = emptyBoolMap()
	b.lambdaBindings = emptyStringMap()
}

// declarationScanHook is called whenever the full declaration pre-scan runs.
// Tests override it to assert that a skeleton hit skips every scan.
var declarationScanHook func()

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

// astDeclSubtree hashes a declaration subtree structurally. Source positions
// and file names are deliberately excluded so a body-only edit (which shifts
// line numbers) does not invalidate the declaration skeleton.
func astDeclSubtree(n *ahoy.ASTNode, parts *[]string) {
	if n == nil {
		return
	}
	*parts = append(*parts, fmt.Sprintf("n%d:%s:%s:%t%t%t%t%t",
		n.Type, n.Value, n.DataType, n.IsMutable, n.IsStatic, n.IsConst,
		n.IsSumConstructor, n.IsDefault))
	if n.Method != nil {
		*parts = append(*parts, "M:"+n.Method.Receiver+":"+n.Method.Name)
	}
	if n.DefaultValue != nil {
		*parts = append(*parts, "D")
		astDeclSubtree(n.DefaultValue, parts)
	}
	for _, child := range n.Children {
		astDeclSubtree(child, parts)
	}
}

// astDeclFingerprint hashes declaration-level facts from the merged AST. A
// body-only edit leaves this unchanged, so it is a safe key for the whole
// declaration skeleton, while declaration edits (including global and constant
// initializers) invalidate it.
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
			if n.Method != nil {
				b.WriteString("M:" + n.Method.Receiver + ":" + n.Method.Name + ":")
			}
			// Parameters and their defaults affect function headers; bodies do not.
			if len(n.Children) > 0 && n.Children[0] != nil {
				astDeclSubtree(n.Children[0], &parts)
			}
			parts = append(parts, b.String())
			return // do not descend into the body
		case ahoy.NODE_STRUCT_DECLARATION, ahoy.NODE_ENUM_DECLARATION,
			ahoy.NODE_SUM_DECLARATION, ahoy.NODE_CONTRACT_DECLARATION,
			ahoy.NODE_CONSTANT_DECLARATION, ahoy.NODE_GROUPED_CONSTANT_DECLARATION,
			ahoy.NODE_VARIABLE_DECLARATION,
			ahoy.NODE_IMPORT_STATEMENT, ahoy.NODE_PROGRAM_DECLARATION:
			astDeclSubtree(n, &parts)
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
