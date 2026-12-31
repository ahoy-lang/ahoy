package ahoy

import "strings"

// View safety (the narrow slice of borrow checking that fits Ahoy's model).
//
// `view[T]` is a non-owning window into an array or SoA column. Its rules are
// documented but were unchecked: (1) do not mutate/reallocate the root while
// a view is alive and will still be read, and (2) a returned view depends on
// its source staying alive. This pass is intraprocedural and conservative: it
// tracks local views to a simple root place (identifier or field chain) and
// warns only on definite-looking violations. It never changes semantics.

type viewDecl struct {
	name    string
	origin  string // root place, e.g. "xs", "h.arr", "ps.x"; "" when unknown
	declSeq int
	lastUse int
}

type viewMutation struct {
	root string
	kind string
	seq  int
	node *ASTNode
}

type viewWalker struct {
	seq       int
	views     map[string]*viewDecl
	order     []string
	params    map[string]bool
	locals    map[string]bool
	mutations []viewMutation
	warnings  []viewWarning
}

type viewWarning struct {
	node *ASTNode
	msg  string
}

var viewMutatingMethods = map[string]bool{
	"push": true, "pop": true, "insert": true, "remove": true, "clear": true,
	"sort": true, "sort_strings": true, "sort_by": true, "reverse": true,
	"shuffle": true, "fill": true, "slice_mut": true, "truncate": true,
	"destroy": true,
}

// placeRoot returns the simple root place of an lvalue-ish expression:
// `xs`, `h.arr`, `rows[i]` -> `rows`. It returns "" for calls and other
// computed receivers, which the pass deliberately leaves alone.
func placeRoot(node *ASTNode) string {
	if node == nil {
		return ""
	}
	switch node.Type {
	case NODE_IDENTIFIER:
		return node.Value
	case NODE_MEMBER_ACCESS:
		if len(node.Children) == 0 {
			return ""
		}
		base := placeRoot(node.Children[0])
		if base == "" {
			return ""
		}
		return base + "." + node.Value
	case NODE_ARRAY_ACCESS, NODE_DICT_ACCESS:
		if len(node.Children) == 0 {
			return ""
		}
		return placeRoot(node.Children[0])
	}
	return ""
}

func placeBase(root string) string {
	if i := strings.IndexByte(root, '.'); i >= 0 {
		return root[:i]
	}
	return root
}

// checkViewSafety runs at the end of checkFunction. StrictLint gates the
// diagnostic tier (warnings, never errors).
func (c *checker) checkViewSafety(fnNode, params *ASTNode) {
	if !StrictLint || fnNode == nil || len(fnNode.Children) < 2 || params == nil {
		return
	}
	w := &viewWalker{
		views:  map[string]*viewDecl{},
		params: map[string]bool{},
		locals: map[string]bool{},
	}
	for _, p := range params.Children {
		if p != nil && p.Value != "" {
			w.params[p.Value] = true
		}
	}
	w.walk(fnNode.Children[1])
	w.finish()
	for _, vw := range w.warnings {
		c.warningAt(vw.node, "%s", vw.msg)
	}
}

func (w *viewWalker) walk(node *ASTNode) {
	if node == nil {
		return
	}
	w.seq++
	seq := w.seq

	if node.Type == NODE_VARIABLE_DECLARATION && node.Value != "" {
		// Register the view before walking its initializer so a view built
		// from another view inherits the original root.
		isView, origin := w.viewDeclOrigin(node)
		if isView {
			if _, exists := w.views[node.Value]; !exists {
				w.views[node.Value] = &viewDecl{name: node.Value, origin: origin, declSeq: seq, lastUse: seq}
				w.order = append(w.order, node.Value)
			}
		} else {
			w.locals[node.Value] = true
		}
	}

	if node.Type == NODE_IDENTIFIER {
		if v, ok := w.views[node.Value]; ok && seq > v.lastUse {
			v.lastUse = seq
		}
	}
	// `v[i]` and `d[k]` keep the container name in Value instead of an
	// identifier child, so count them as a use of the view too.
	if node.Type == NODE_ARRAY_ACCESS || node.Type == NODE_DICT_ACCESS {
		if v, ok := w.views[node.Value]; ok && seq > v.lastUse {
			v.lastUse = seq
		}
	}

	if node.Type == NODE_RETURN_STATEMENT {
		for _, expr := range node.Children {
			w.checkReturn(expr, node)
		}
	}

	for _, ch := range node.Children {
		w.walk(ch)
	}

	// Record mutations after their children: a view read as an argument
	// (`xs.push(v[0])`) is evaluated before the mutation takes effect.
	if node.Type == NODE_METHOD_CALL && len(node.Children) > 0 && viewMutatingMethods[node.Value] {
		if root := placeRoot(node.Children[0]); root != "" {
			w.seq++
			w.mutations = append(w.mutations, viewMutation{root: root, kind: node.Value, seq: w.seq, node: node})
		}
	}
	if node.Type == NODE_ASSIGNMENT && len(node.Children) >= 1 {
		target := node.Children[0]
		if target != nil && (target.Type == NODE_IDENTIFIER || target.Type == NODE_MEMBER_ACCESS) {
			if root := placeRoot(target); root != "" {
				w.seq++
				w.mutations = append(w.mutations, viewMutation{root: root, kind: "assignment", seq: w.seq, node: node})
			}
		}
	}
}

func (w *viewWalker) viewDeclOrigin(node *ASTNode) (bool, string) {
	declaredView := strings.HasPrefix(strings.TrimSpace(node.DataType), "view[")
	init := childAt(node, 0)
	if init == nil {
		return declaredView, ""
	}
	if origin, ok := w.viewExprOrigin(init); ok {
		return true, origin
	}
	return declaredView, ""
}

// viewExprOrigin recognizes expressions that produce a view: `xs.view(...)`,
// `.view(...)` on a view, or a view-typed identifier.
func (w *viewWalker) viewExprOrigin(expr *ASTNode) (string, bool) {
	if expr == nil {
		return "", false
	}
	if expr.Type == NODE_IDENTIFIER {
		if v, ok := w.views[expr.Value]; ok {
			return v.origin, true
		}
		return "", false
	}
	if expr.Type == NODE_METHOD_CALL && expr.Value == "view" && len(expr.Children) > 0 {
		recv := expr.Children[0]
		if recv != nil && recv.Type == NODE_IDENTIFIER {
			if v, ok := w.views[recv.Value]; ok {
				return v.origin, true
			}
		}
		if root := placeRoot(recv); root != "" {
			return root, true
		}
		return "", true
	}
	return "", false
}

func (w *viewWalker) checkReturn(expr, ret *ASTNode) {
	origin, ok := w.viewExprOrigin(expr)
	if !ok || origin == "" {
		return
	}
	base := placeBase(origin)
	switch {
	case w.params[base]:
		w.warnings = append(w.warnings, viewWarning{node: ret,
			msg: "returning a view of parameter '" + base + "'; the caller must keep '" + base + "' alive while the returned view is used"})
	case w.locals[base]:
		w.warnings = append(w.warnings, viewWarning{node: ret,
			msg: "returning a view of local '" + base + "'; the local is kept alive by leaking (return an owned copy, e.g. .dupe(), when the caller should not depend on it)"})
	}
}

func (w *viewWalker) finish() {
	for _, name := range w.order {
		v := w.views[name]
		if v == nil || v.origin == "" || v.lastUse <= v.declSeq {
			continue
		}
		for _, m := range w.mutations {
			if m.seq <= v.declSeq || m.seq >= v.lastUse {
				continue
			}
			// Exact match, or a mutation of a parent container that owns the
			// viewed column (ps.push invalidates ps.x.view(...)).
			if m.root != v.origin && !strings.HasPrefix(v.origin, m.root+".") {
				continue
			}
			w.warnings = append(w.warnings, viewWarning{node: m.node,
				msg: "mutating '" + m.root + "' (" + m.kind + ") while view '" + name + "' of it is still read; the view may point at stale storage — read the view first or take a fresh view after the mutation"})
			break
		}
	}
}
