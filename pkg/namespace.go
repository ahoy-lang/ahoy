package ahoy

import (
	"fmt"
	"path/filepath"
	"strings"
)

// File-level namespaces for multi-file modules.
//
// A file may open with `namespace NAME` (a soft keyword at top level). The
// free functions, structs, enums and constants declared below it in that file
// become members of NAME:
//
//	namespace combat
//	@ hit |target:int| do ... $
//	struct Hero:
//	  hp: int = 0
//	$
//	MAX_HP:: int = 10
//
// Declarations are renamed to `combat__hit`, `combat__Hero`, `combat__MAX_HP`
// (valid C identifiers) and references are rewritten before semantic
// validation/codegen:
//
//	combat.hit(1)     -> combat__hit(1)        (from any file)
//	hit(2)            -> combat__hit(2)        (inside namespace combat)
//	combat.MAX_HP     -> combat__MAX_HP        (constant collapses)
//	combat.Mode.idle  -> combat__Mode.idle     (enum keeps its member)
//	h: Hero = Hero{}  -> h: combat__Hero ...   (inside the namespace file)
//
// Type references have no dotted syntax in Ahoy, so a bare type name from
// another namespace resolves when it is unambiguous across the program
// (short-name table below); two namespaces declaring the same type name get a
// warning because cross-namespace references would be ambiguous.
//
// Scope limits (documented, not silent): sums, aliases, distincts, contracts
// and methods declared outside the type's namespace are not namespaced. A
// namespace name is reserved inside the program.

type nsMember struct {
	file string
	line int
	kind int // 1 function, 2 struct, 3 enum, 4 constant
}

func nsKindName(kind int) string {
	switch kind {
	case 1:
		return "Function"
	case 2:
		return "Type"
	case 3:
		return "Enum"
	case 4:
		return "Constant"
	}
	return "Member"
}

// NormalizeNamespaces consumes NODE_NAMESPACE_DECLARATION nodes, mangles the
// namespaced declarations and rewrites references. It is idempotent: after the
// first pass the declarations are gone and references are plain mangled
// identifiers, so running it again changes nothing.
func NormalizeNamespaces(files []*ASTNode) []ParseError {
	var diags []ParseError
	// The same AST can be reachable through both the main package and an
	// import of one of its sibling files; normalise each copy once.
	uniq := make([]*ASTNode, 0, len(files))
	seenAST := make(map[*ASTNode]bool, len(files))
	for _, f := range files {
		if f == nil || seenAST[f] {
			continue
		}
		seenAST[f] = true
		uniq = append(uniq, f)
	}
	files = uniq
	fileNS := make(map[*ASTNode]string, len(files))
	nsNames := make(map[string]bool)

	// 1. Read (and remove) one namespace declaration per file.
	for _, f := range files {
		ns := ""
		nsLine := 0
		kept := make([]*ASTNode, 0, len(f.Children))
		for _, ch := range f.Children {
			if ch != nil && ch.Type == NODE_NAMESPACE_DECLARATION {
				if ns == "" {
					ns = ch.Value
					nsLine = ch.Line
				} else if ns != ch.Value {
					diags = append(diags, ParseError{
						Message: fmt.Sprintf("one namespace per file: already in namespace '%s' (line %d); '%s' is not allowed here", ns, nsLine, ch.Value),
						Line:    ch.Line,
						Column:  ch.Column,
						File:    ch.File,
					})
				}
				continue
			}
			kept = append(kept, ch)
		}
		f.Children = kept
		// keep the namespace reachable for validation aliases
		f.DataType = ns
		fileNS[f] = ns
		if ns != "" {
			nsNames[ns] = true
		}
	}
	if len(nsNames) == 0 {
		return diags
	}

	// 2. Build the member table (functions, structs, enums, constants).
	table := make(map[string]string)
	kinds := make(map[string]int)
	privateKeys := make(map[string]bool)
	seen := make(map[string]nsMember)
	declare := func(ns, file string, ch *ASTNode, kind int) {
		if ch == nil || ch.Value == "" {
			return
		}
		key := ns + "." + ch.Value
		path := ch.File
		if path == "" {
			path = file
		}
		if first, exists := seen[key]; exists {
			sameFile := path != "" && (first.file == path || filepath.Base(first.file) == filepath.Base(path))
			if !sameFile {
				diags = append(diags, ParseError{
					Message: fmt.Sprintf("%s '%s' is already declared in %s (line %d); namespace members need unique names",
						nsKindName(kind), key, filepath.Base(first.file), first.line),
					Line:   ch.Line,
					Column: ch.Column,
					File:   ch.File,
				})
			}
			if mangled, ok := table[key]; ok {
				ch.Value = mangled
			}
			return
		}
		seen[key] = nsMember{file: path, line: ch.Line, kind: kind}
		if ch.IsPrivateMember() {
			privateKeys[key] = true
		}
		mangled := nsCIdent(ns) + "__" + ch.Value
		table[key] = mangled
		kinds[key] = kind
		ch.Value = mangled
	}
	for _, f := range files {
		ns := fileNS[f]
		if ns == "" {
			continue
		}
		for _, ch := range f.Children {
			if ch == nil {
				continue
			}
			switch ch.Type {
			case NODE_FUNCTION:
				if ch.Method != nil || ch.Value == "main" {
					continue
				}
				declare(ns, f.File, ch, 1)
			case NODE_STRUCT_DECLARATION:
				declare(ns, f.File, ch, 2)
			case NODE_ENUM_DECLARATION:
				declare(ns, f.File, ch, 3)
			case NODE_CONSTANT_DECLARATION:
				declare(ns, f.File, ch, 4)
			case NODE_SUM_DECLARATION:
				oldSum := ch.Value
				declare(ns, f.File, ch, 5)
				if oldSum != ch.Value {
					// The sum desugars at parse time into a tag enum, a payload
					// struct and one constructor per variant. Rename them with
					// the sum so constructors and `.kind` patterns stay linked.
					newSum := ch.Value
					for _, sub := range ch.Children {
						if sub == nil {
							continue
						}
						// Constructors are handled with every other method:
						// their receiver rename also sets the C symbol.
						if sub.Type == NODE_FUNCTION {
							continue
						}
						if strings.HasPrefix(sub.Value, oldSum) {
							sub.Value = newSum + strings.TrimPrefix(sub.Value, oldSum)
						}
						if sub.Type == NODE_ENUM_DECLARATION {
							table[ns+"."+oldSum+"Kind"] = newSum + "Kind"
							kinds[ns+"."+oldSum+"Kind"] = 3
						}
					}
				}
			case NODE_ALIAS_DECLARATION:
				declare(ns, f.File, ch, 6)
			case NODE_DISTINCT_DECLARATION:
				declare(ns, f.File, ch, 7)
			case NODE_CONTRACT_DECLARATION:
				declare(ns, f.File, ch, 8)
			case NODE_GROUPED_CONSTANT_DECLARATION:
				for _, sub := range ch.Children {
					if sub != nil && sub.Type == NODE_CONSTANT_DECLARATION {
						declare(ns, f.File, sub, 4)
					}
				}
			}
		}
	}

	// Short-name owners: a bare type name resolves to the referencing file's
	// own namespace first, else only when exactly one namespace declares it.
	shortOwners := make(map[string][]string)
	for key, kind := range kinds {
		if kind < 2 || kind > 8 || kind == 4 {
			// Types only: constants stay reachable as `ns.NAME` and must not
			// hijack a global with the same bare name.
			continue
		}
		// Private types are handled by the privacy diagnostic instead.
		if privateKeys[key] {
			continue
		}
		name := shortOf(key)
		owners := shortOwners[name]
		dup := false
		for _, o := range owners {
			if o == key {
				dup = true
			}
		}
		if !dup {
			shortOwners[name] = append(owners, key)
		}
	}

	// 3. Rewrite references in every file (namespaced or not).
	privateShort := make(map[string]string)
	for key := range privateKeys {
		kind := kinds[key]
		if kind < 2 || kind > 8 {
			continue
		}
		short := key[strings.LastIndex(key, ".")+1:]
		privateShort[short] = key
	}
	for _, f := range files {
		diags = append(diags, rewriteNamespaceRefs(f, fileNS[f], table, kinds, shortOwners, nsNames, privateKeys, privateShort)...)
	}

	// 4. Methods follow their receiver's namespace (the receiver type may be
	//    declared in another file). Sum variant constructors are methods too,
	//    nested inside the sum declaration, so this walks the whole tree.
	for _, f := range files {
		renameMethodReceivers(f, fileNS[f], table, shortOwners)
	}
	return diags
}

func renameMethodReceivers(n *ASTNode, fileNS string, table map[string]string, owners map[string][]string) {
	if n == nil {
		return
	}
	if n.Type == NODE_FUNCTION && n.Method != nil {
		recv := renameTypeString(n.Method.Receiver, fileNS, table, owners)
		if recv != n.Method.Receiver {
			n.Method.Receiver = recv
			n.Value = MangleMethodName(recv, n.Method.Name)
		}
	}
	for _, c := range n.Children {
		renameMethodReceivers(c, fileNS, table, owners)
	}
}

// nsCIdent turns a dotted namespace path into one C identifier segment:
// `outer.inner` -> `outer__inner`.
func nsCIdent(ns string) string {
	return strings.ReplaceAll(ns, ".", "__")
}

func nsIsIdentStart(b byte) bool {
	return b == '_' || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func nsIsIdentChar(b byte) bool {
	return nsIsIdentStart(b) || (b >= '0' && b <= '9')
}

// renameTypeString rewrites namespace-qualified (`ns.Name`) and, inside a
// namespace file or when unambiguous, bare type names inside a type string
// such as "array[Hero]" or "dict[string, combat.Hero]".
func renameTypeString(t, fileNS string, table map[string]string, owners map[string][]string) string {
	if t == "" || len(table) == 0 {
		return t
	}
	var b []byte
	i := 0
	for i < len(t) {
		if !nsIsIdentStart(t[i]) {
			b = append(b, t[i])
			i++
			continue
		}
		j := i
		for j < len(t) && nsIsIdentChar(t[j]) {
			j++
		}
		word := t[i:j]
		// Collect the whole dotted chain, then try the longest table prefix
		// (`outer.inner.Hero` matches before `outer.inner`).
		if j < len(t) && t[j] == '.' && j+1 < len(t) && nsIsIdentStart(t[j+1]) {
			segs := []string{word}
			k := j
			for k < len(t) && t[k] == '.' && k+1 < len(t) && nsIsIdentStart(t[k+1]) {
				e := k + 1
				for e < len(t) && nsIsIdentChar(t[e]) {
					e++
				}
				segs = append(segs, t[k+1:e])
				k = e
			}
			matched := ""
			used := 0
			for l := len(segs); l >= 2; l-- {
				key := strings.Join(segs[:l], ".")
				if m, ok := table[key]; ok {
					matched = m
					used = l
					break
				}
			}
			if used > 0 {
				b = append(b, matched...)
				for l := used; l < len(segs); l++ {
					b = append(b, '.')
					b = append(b, segs[l]...)
				}
				i = k
				continue
			}
		}
		replaced := false
		if fileNS != "" {
			if m, ok := table[fileNS+"."+word]; ok {
				b = append(b, m...)
				replaced = true
			}
		}
		if !replaced {
			os := owners[word]
			if len(os) == 1 {
				b = append(b, table[os[0]]...)
				replaced = true
			}
		}
		if !replaced {
			b = append(b, word...)
		}
		i = j
	}
	return string(b)
}

// renameValueName resolves a bare identifier (constant/enum/type used as a
// value) the same way.
func renameValueName(v, fileNS string, table map[string]string, owners map[string][]string) string {
	if v == "" || len(table) == 0 {
		return v
	}
	if fileNS != "" {
		if m, ok := table[fileNS+"."+v]; ok {
			return m
		}
	}
	// Type names (is-checks, casts, enum qualifiers) also resolve by their
	// unique short name; constants deliberately do not (a global with the
	// same name must keep working).
	os := owners[v]
	if len(os) == 1 {
		return table[os[0]]
	}
	return v
}

// shortOf is the member name of a namespace key ("a.b.Hero" -> "Hero").
func shortOf(key string) string {
	idx := strings.LastIndex(key, ".")
	if idx < 0 {
		return key
	}
	return key[idx+1:]
}

// nsOf returns the namespace part of a member key ("a.b.c" -> "a.b").
func nsOf(key string) string {
	idx := strings.LastIndex(key, ".")
	if idx < 0 {
		return ""
	}
	return key[:idx]
}

// nsCanSee: a file sees its own namespace and namespaces nested under it.
func nsCanSee(fileNS, ownerNS string) bool {
	if ownerNS == "" {
		return true
	}
	if fileNS == ownerNS {
		return true
	}
	return strings.HasPrefix(fileNS, ownerNS+".")
}

// nsBlockedType returns the first private type name in a type string that the
// referencing file cannot see ("" when everything is visible).
func nsBlockedType(t, fileNS string, privateKeys map[string]bool, privateShort map[string]string) string {
	if t == "" {
		return ""
	}
	i := 0
	for i < len(t) {
		if !nsIsIdentStart(t[i]) {
			i++
			continue
		}
		j := i
		for j < len(t) && nsIsIdentChar(t[j]) {
			j++
		}
		word := t[i:j]
		if j < len(t) && t[j] == '.' && j+1 < len(t) && nsIsIdentStart(t[j+1]) {
			segs := []string{word}
			k := j
			for k < len(t) && t[k] == '.' && k+1 < len(t) && nsIsIdentStart(t[k+1]) {
				e := k + 1
				for e < len(t) && nsIsIdentChar(t[e]) {
					e++
				}
				segs = append(segs, t[k+1:e])
				k = e
			}
			for l := len(segs); l >= 2; l-- {
				key := strings.Join(segs[:l], ".")
				if privateKeys[key] && !nsCanSee(fileNS, nsOf(key)) {
					return key
				}
			}
			i = k
			continue
		}
		if owner, ok := privateShort[word]; ok && !nsCanSee(fileNS, nsOf(owner)) {
			return owner
		}
		i = j
	}
	return ""
}

// nsAmbiguousType returns the first bare type name in t that is declared by
// more than one namespace and cannot be resolved from fileNS.
func nsAmbiguousType(t, fileNS string, table map[string]string, owners map[string][]string) string {
	if t == "" {
		return ""
	}
	i := 0
	for i < len(t) {
		if !nsIsIdentStart(t[i]) {
			i++
			continue
		}
		j := i
		for j < len(t) && nsIsIdentChar(t[j]) {
			j++
		}
		word := t[i:j]
		if j < len(t) && t[j] == '.' && j+1 < len(t) && nsIsIdentStart(t[j+1]) {
			segs := []string{word}
			k := j
			for k < len(t) && t[k] == '.' && k+1 < len(t) && nsIsIdentStart(t[k+1]) {
				e := k + 1
				for e < len(t) && nsIsIdentChar(t[e]) {
					e++
				}
				segs = append(segs, t[k+1:e])
				k = e
			}
			matched := false
			for l := len(segs); l >= 2; l-- {
				if _, ok := table[strings.Join(segs[:l], ".")]; ok {
					matched = true
					break
				}
			}
			if matched {
				i = k
				continue
			}
		}
		if fileNS != "" {
			if _, ok := table[fileNS+"."+word]; ok {
				i = j
				continue
			}
		}
		if len(owners[word]) > 1 {
			return word
		}
		i = j
	}
	return ""
}

// nsChainName flattens an identifier/member-access chain to "a.b.c" ("" for
// anything else).
func nsChainName(n *ASTNode) string {
	if n == nil {
		return ""
	}
	if n.Type == NODE_IDENTIFIER {
		return n.Value
	}
	if n.Type == NODE_MEMBER_ACCESS && len(n.Children) >= 1 {
		base := nsChainName(n.Children[0])
		if base == "" {
			return ""
		}
		return base + "." + n.Value
	}
	return ""
}

func rewriteNamespaceRefs(n *ASTNode, ns string, table map[string]string, kinds map[string]int, owners map[string][]string, nsNames map[string]bool, privateKeys map[string]bool, privateShort map[string]string) []ParseError {
	if n == nil {
		return nil
	}
	var diags []ParseError
	deny := func(key string) {
		diags = append(diags, ParseError{
			Message: fmt.Sprintf("'%s' is private to namespace '%s'", key, nsOf(key)),
			Line:    n.Line,
			Column:  n.Column,
			File:    n.File,
		})
	}
	resolveType := func(t string) string {
		if t == "" {
			return t
		}
		if bk := nsBlockedType(t, ns, privateKeys, privateShort); bk != "" {
			deny(bk)
			return t
		}
		if amb := nsAmbiguousType(t, ns, table, owners); amb != "" {
			diags = append(diags, ParseError{
				Message: fmt.Sprintf("Type '%s' is declared in more than one namespace (%s); write ns.%s or reference it from inside one of those namespaces", amb, strings.Join(owners[amb], ", "), amb),
				Line:    n.Line,
				Column:  n.Column,
				File:    n.File,
			})
		}
		return renameTypeString(t, ns, table, owners)
	}
	// Every type-bearing string (variable/param/field/return types).
	if n.DataType != "" {
		n.DataType = resolveType(n.DataType)
	}
	switch n.Type {
	case NODE_TYPE:
		n.Value = resolveType(n.Value)
	case NODE_OBJECT_LITERAL:
		n.Value = resolveType(n.Value)
	case NODE_IDENTIFIER:
		n.Value = renameValueName(n.Value, ns, table, owners)
	case NODE_CALL:
		// Unqualified call inside a namespace: a member shadows the global.
		if ns != "" {
			if mangled, ok := table[ns+"."+n.Value]; ok {
				n.Value = mangled
			}
		}
		if len(n.Value) > 11 && n.Value[:11] == "ahoy_alloc_" {
			suffix := n.Value[11:]
			r := renameValueName(suffix, ns, table, owners)
			if r != suffix {
				n.Value = "ahoy_alloc_" + r
			}
		}
	case NODE_METHOD_CALL:
		// `ns.fn(args)` (also `a.b.fn(args)`) parsed as a method call on an
		// identifier chain: flatten it to a plain call of the mangled
		// function. The args block is the second child; its children become
		// the call's arguments.
		if len(n.Children) >= 2 {
			chain := nsChainName(n.Children[0])
			if chain != "" {
				key := chain + "." + n.Value
				if privateKeys[key] && !nsCanSee(ns, nsOf(key)) {
					deny(key)
				} else if mangled, ok := table[key]; ok {
					args := n.Children[1]
					n.Type = NODE_CALL
					n.Value = mangled
					n.Children = nil
					if args != nil {
						n.Children = args.Children
					}
				}
			}
		}
	case NODE_MEMBER_ACCESS:
		// A namespace path used as a value: `outer.inner.Mode.idle` keeps
		// the outer member while `outer.inner.MAX` collapses.
		chain := nsChainName(n)
		if chain != "" {
			if privateKeys[chain] && !nsCanSee(ns, nsOf(chain)) {
				deny(chain)
			} else if m, ok := table[chain]; ok {
				n.Type = NODE_IDENTIFIER
				n.Value = m
				n.Children = nil
			}
		}
	}
	for _, c := range n.Children {
		diags = append(diags, rewriteNamespaceRefs(c, ns, table, kinds, owners, nsNames, privateKeys, privateShort)...)
	}
	if n.DefaultValue != nil {
		diags = append(diags, rewriteNamespaceRefs(n.DefaultValue, ns, table, kinds, owners, nsNames, privateKeys, privateShort)...)
	}
	return diags
}
