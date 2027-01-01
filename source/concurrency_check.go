package main

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"ahoy"
)

// Concurrency checking for `ahoy f(args)`.
//
// The runtime gives us OS threads; the compiler's job is to make the common
// case impossible to get wrong:
//
//   - a spawned task may read globals, but never write them;
//   - a spawned task may write an argument only when that argument is
//     exclusively owned by the task until a join;
//   - while a task owns an argument, the parent cannot touch it;
//   - a parent cannot write a global that a live task reads.
//
// Anything the checker cannot prove is rejected. The result is parallel code
// with no user-level locks and zero runtime bookkeeping in release builds.
// `-race` exists for code that steps outside the model (FFI, unsafe, C
// callbacks, future features).

// ---------------------------------------------------------------------------
// Spawn discovery (drives prologue/epilogue emission)

// scanSpawnUsage records which functions contain spawn statements and rejects
// spawns in contexts where the implicit group has no well-defined lifetime.
func (gen *CodeGenerator) scanSpawnUsage(node *ahoy.ASTNode) {
	gen.scanSpawnIn(node, "", false, false)
}

func (gen *CodeGenerator) scanSpawnIn(node *ahoy.ASTNode, currentFunc string, inLambda bool, inDefer bool) {
	if node == nil {
		return
	}
	switch node.Type {
	case ahoy.NODE_FUNCTION:
		name := node.Value
		if len(node.Children) > 1 {
			gen.scanSpawnIn(node.Children[1], name, false, false)
		}
		return
	case ahoy.NODE_LAMBDA:
		for _, child := range node.Children {
			gen.scanSpawnIn(child, currentFunc, true, inDefer)
		}
		return
	case ahoy.NODE_DEFER_STATEMENT:
		for _, child := range node.Children {
			gen.scanSpawnIn(child, currentFunc, inLambda, true)
		}
		return
	case ahoy.NODE_SPAWN:
		gen.useSpawn = true
		gen.useConcurrency = true
		if inLambda {
			gen.concurrencyError(node, "ahoy spawn cannot be used inside a lambda: the closure can outlive the function that would join it; use a named function")
			return
		}
		if inDefer {
			gen.concurrencyError(node, "ahoy spawn cannot be deferred: the implicit wait group belongs to the enclosing function, not to the deferred call")
			return
		}
		if currentFunc == "" {
			gen.topLevelSpawn = true
		} else {
			gen.funcSpawns[currentFunc] = true
		}
		return
	}
	for _, child := range node.Children {
		gen.scanSpawnIn(child, currentFunc, inLambda, inDefer)
	}
}

func (gen *CodeGenerator) concurrencyError(node *ahoy.ASTNode, format string, args ...interface{}) {
	msg := fmt.Sprintf(format, args...)
	file := gen.sourceFilename
	if file == "" {
		file = "<source>"
	}
	if node != nil && node.Line > 0 {
		fmt.Fprintf(os.Stderr, "%s:%d: error: %s\n", file, node.Line, msg)
	} else {
		fmt.Fprintf(os.Stderr, "%s: error: %s\n", file, msg)
	}
	gen.hasError = true
}

// ---------------------------------------------------------------------------
// Program facts

type concCall struct {
	callee   string
	argRoots []string
	line     int
}

// poolMethodCallKind recognizes pool task/chunk calls whose task function is
// written as a named function reference (`&f`): p.parloop(lo, hi, &chunk, ...),
// p.parloop_retry(lo, hi, &chunk, attempts[, ctx]), p.run(&f, ...),
// p.go(&f, ...), p.submit(&f, ...). Returns the kind label and the `&f` node.
func poolMethodCallKind(node *ahoy.ASTNode) (kind string, task *ahoy.ASTNode, ok bool) {
	if node == nil || node.Type != ahoy.NODE_METHOD_CALL || len(node.Children) < 2 {
		return "", nil, false
	}
	argsNode := node.Children[1]
	if argsNode == nil {
		return "", nil, false
	}
	args := argsNode.Children
	fnRef := func(n *ahoy.ASTNode) bool {
		return n != nil && n.Type == ahoy.NODE_UNARY_OP && n.Value == "&" &&
			len(n.Children) == 1 && n.Children[0] != nil &&
			n.Children[0].Type == ahoy.NODE_IDENTIFIER
	}
	switch node.Value {
	case "parloop", "parloop_retry":
		if len(args) >= 3 && fnRef(args[2]) {
			return node.Value + " chunk", args[2], true
		}
	case "run", "go", "submit":
		if len(args) >= 1 && fnRef(args[0]) {
			return "pool task", args[0], true
		}
	}
	return "", nil, false
}

type concPoolTask struct {
	label  string
	callee string
	node   *ahoy.ASTNode
	line   int
}

type concFunc struct {
	name       string
	node       *ahoy.ASTNode
	params     []string
	paramTypes []string
	paramSet   map[string]bool
	body       *ahoy.ASTNode

	writesGlobals       map[string]bool
	directWritesGlobals map[string]bool // writes in this body only (before callee union)
	readsGlobals        map[string]bool
	mutates             map[string]bool // param name -> true (pointee/field written)
	calls               []concCall
	spawns              []concCall
	poolTasks           []concPoolTask
}

type concLive struct {
	line  int
	name  string
	reads map[string]bool
}

type concScope struct {
	names   map[string]bool
	types   map[string]string
	aliases map[string]string
	results map[string]bool
}

// concWalker collects effects and, in check mode, enforces ownership. The
// same traversal is used for both so the two views cannot drift.
type concWalker struct {
	gen      *CodeGenerator
	info     *concFunc
	globals  map[string]bool
	funcs    map[string]*concFunc
	topLevel bool // synthetic top-level function: its declarations ARE globals

	scopes       []concScope
	staticLocals map[string]bool // function-local `static x`: process-wide storage

	// Check-mode state.
	check       bool
	claims      map[string]*concClaim
	live        []*concLive
	loopScopes  []map[string]bool
	errs        map[string]bool
	suppressUse int
	currentStmt *ahoy.ASTNode
	stopAtFirst bool
}

func newConcWalker(gen *CodeGenerator, info *concFunc, globals map[string]bool, funcs map[string]*concFunc, check bool) *concWalker {
	w := &concWalker{
		gen:          gen,
		info:         info,
		globals:      globals,
		funcs:        funcs,
		check:        check,
		claims:       make(map[string]*concClaim),
		errs:         make(map[string]bool),
		staticLocals: make(map[string]bool),
		topLevel:     info.name == "<top-level>",
	}
	w.pushScope()
	for i, p := range info.params {
		t := ""
		if i < len(info.paramTypes) {
			t = info.paramTypes[i]
		}
		w.declare(p, t, "")
	}
	return w
}

func (w *concWalker) pushScope() {
	w.scopes = append(w.scopes, concScope{
		names:   make(map[string]bool),
		types:   make(map[string]string),
		aliases: make(map[string]string),
		results: make(map[string]bool),
	})
}

func (w *concWalker) popScope() {
	if len(w.scopes) == 0 {
		return
	}
	w.scopes = w.scopes[:len(w.scopes)-1]
}

// exitLexicalScope closes a block scope. Any claims on names declared inside
// the block die with it: the name is no longer visible, so a later, unrelated
// declaration with the same spelling must not inherit the claim.
func (w *concWalker) exitLexicalScope() {
	if len(w.scopes) == 0 {
		return
	}
	if w.check {
		for name := range w.scopes[len(w.scopes)-1].names {
			delete(w.claims, name)
		}
	}
	w.popScope()
}

func (w *concWalker) declare(name, typ, alias string) {
	if name == "" || name == "_" {
		return
	}
	if len(w.scopes) == 0 {
		w.pushScope()
	}
	s := &w.scopes[len(w.scopes)-1]
	s.names[name] = true
	if typ != "" {
		s.types[name] = typ
	}
	if alias != "" && alias != name {
		s.aliases[name] = alias
	}
	if len(w.loopScopes) > 0 {
		w.loopScopes[len(w.loopScopes)-1][name] = true
	}
}

func (w *concWalker) isLocal(name string) bool {
	for i := len(w.scopes) - 1; i >= 0; i-- {
		if w.scopes[i].names[name] {
			return true
		}
	}
	return false
}

// isResultRoot reports whether name currently resolves to a `r: ahoy f()`
// result in the innermost scope that declares it. A normal shadowing
// declaration clears the result property.
func (w *concWalker) isResultRoot(name string) bool {
	for i := len(w.scopes) - 1; i >= 0; i-- {
		if w.scopes[i].names[name] {
			return w.scopes[i].results[name]
		}
	}
	return false
}

func (w *concWalker) lookupType(name string) string {
	for i := len(w.scopes) - 1; i >= 0; i-- {
		if t, ok := w.scopes[i].types[name]; ok {
			return t
		}
	}
	if w.globals[name] {
		if t, ok := w.gen.variables[name]; ok {
			return t
		}
	}
	for i := len(w.scopes) - 1; i >= 0; i-- {
		if a, ok := w.scopes[i].aliases[name]; ok {
			return w.lookupType(a)
		}
	}
	return ""
}

func (w *concWalker) setAlias(name, alias string) {
	if name == "" {
		return
	}
	if len(w.scopes) == 0 {
		w.pushScope()
	}
	s := &w.scopes[len(w.scopes)-1]
	if alias == "" || alias == name {
		delete(s.aliases, name)
		return
	}
	s.aliases[name] = alias
}

func (w *concWalker) resolveAlias(name string) string {
	seen := map[string]bool{}
	for i := len(w.scopes) - 1; i >= 0; i-- {
		if a, ok := w.scopes[i].aliases[name]; ok {
			if seen[name] {
				return name
			}
			seen[name] = true
			name = a
			i = len(w.scopes) // restart from innermost: alias may point to a name in a later scope
		}
	}
	return name
}

func (w *concWalker) rootOf(node *ahoy.ASTNode) string {
	if node == nil {
		return ""
	}
	switch node.Type {
	case ahoy.NODE_IDENTIFIER:
		return w.resolveAlias(node.Value)
	case ahoy.NODE_ARRAY_ACCESS:
		if node.Value != "" {
			return w.resolveAlias(node.Value)
		}
		if len(node.Children) > 0 {
			return w.rootOf(node.Children[0])
		}
	case ahoy.NODE_DICT_ACCESS, ahoy.NODE_OBJECT_ACCESS:
		if node.Value != "" {
			return w.resolveAlias(node.Value)
		}
		if len(node.Children) > 0 {
			return w.rootOf(node.Children[0])
		}
	case ahoy.NODE_MEMBER_ACCESS:
		if len(node.Children) > 0 {
			return w.rootOf(node.Children[0])
		}
	case ahoy.NODE_STRING_SLICE:
		if len(node.Children) > 0 {
			return w.rootOf(node.Children[0])
		}
	case ahoy.NODE_UNARY_OP:
		if node.Value == "^" && len(node.Children) > 0 {
			return w.rootOf(node.Children[0])
		}
	case ahoy.NODE_CALL:
		// A passthrough function (return a) hands the task an alias of the
		// caller's argument. Follow the first aliased argument so the
		// ownership claim lands on the real storage.
		if w.gen != nil {
			if info := w.gen.callAliasKind(node.Value); info.isAlias {
				if info.isStatic {
					return "static:alias:" + node.Value
				}
				for _, child := range node.Children {
					if root := w.rootOf(child); root != "" {
						return root
					}
				}
			}
		}
	case ahoy.NODE_STATIC_MEMBER_ACCESS:
		return concStaticKey(node)
	}
	return ""
}

// concStaticKey identifies a static struct field by type and field, so
// Counter.#count and Other.#count do not collide.
func concStaticKey(node *ahoy.ASTNode) string {
	base := ""
	if node != nil && len(node.Children) > 0 && node.Children[0].Type == ahoy.NODE_IDENTIFIER {
		base = node.Children[0].Value + "."
	}
	if node == nil {
		return "static:"
	}
	return "static:" + base + node.Value
}

// collectRoots returns every storage root an expression reads. Used for
// computed spawn arguments: if any root is task-owned, the spawn must join
// before evaluating the expression (a bare variable argument can instead be
// handed off to the task).
func (w *concWalker) collectRoots(node *ahoy.ASTNode) []string {
	seen := map[string]bool{}
	var walk func(n *ahoy.ASTNode)
	walk = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		switch n.Type {
		case ahoy.NODE_IDENTIFIER, ahoy.NODE_ARRAY_ACCESS, ahoy.NODE_DICT_ACCESS,
			ahoy.NODE_OBJECT_ACCESS, ahoy.NODE_MEMBER_ACCESS, ahoy.NODE_STRING_SLICE,
			ahoy.NODE_UNARY_OP, ahoy.NODE_CALL:
			if root := w.rootOf(n); root != "" {
				seen[root] = true
			}
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(node)
	out := make([]string, 0, len(seen))
	for r := range seen {
		out = append(out, r)
	}
	return out
}

func (w *concWalker) isContainerType(t string) bool {
	if t == "" {
		return false
	}
	if strings.HasPrefix(t, "array") || strings.HasPrefix(t, "dict") ||
		strings.HasPrefix(t, "buffer") || strings.HasPrefix(t, "own ") {
		return true
	}
	if t == "pool" || t == "job" || t == "json" || t == "AhoyJSON*" {
		return true
	}
	if strings.HasSuffix(t, "*") {
		return true
	}
	if _, ok := w.gen.structs[t]; ok {
		return true
	}
	return false
}

func isStringType(t string) bool {
	return t == "string" || t == "char*" || t == "const char*" ||
		t == "char *" || t == "const char *" || t == "error"
}

// aliasFor returns the root a freshly declared/rebound variable aliases, when
// the value is a container/pointer. Scalars and strings copy by value, so they
// do not alias.
func (w *concWalker) aliasFor(rhs *ahoy.ASTNode) string {
	root := w.rootOf(rhs)
	if root == "" {
		return ""
	}
	t := w.exprType(rhs)
	if !w.isContainerType(t) {
		return ""
	}
	return root
}

func (w *concWalker) exprType(node *ahoy.ASTNode) string {
	if node == nil {
		return ""
	}
	switch node.Type {
	case ahoy.NODE_IDENTIFIER:
		return w.lookupType(node.Value)
	case ahoy.NODE_STRING, ahoy.NODE_RAW_STRING, ahoy.NODE_F_STRING:
		return "string"
	case ahoy.NODE_NUMBER:
		if strings.Contains(node.Value, ".") {
			return "float"
		}
		return "int"
	case ahoy.NODE_BOOLEAN:
		return "bool"
	case ahoy.NODE_CHAR:
		return "char"
	case ahoy.NODE_ARRAY_LITERAL:
		return "array"
	case ahoy.NODE_DICT_LITERAL:
		return "dict"
	case ahoy.NODE_OBJECT_LITERAL:
		return node.Value
	case ahoy.NODE_CALL:
		if rets := w.gen.functionReturnTypes[node.Value]; len(rets) == 1 {
			return rets[0]
		}
		if node.Value == "jobs" {
			return "pool"
		}
		if node.Value == "array" {
			return "array"
		}
		return ""
	case ahoy.NODE_METHOD_CALL:
		if node.RecvType() != "" {
			if byName, ok := w.gen.methodTable[node.RecvType()]; ok {
				if entry, ok := byName[node.Value]; ok && entry != nil && entry.Sig != nil && len(entry.Sig.ReturnTypes) == 1 {
					return entry.Sig.ReturnTypes[0]
				}
			}
		}
		return ""
	case ahoy.NODE_ARRAY_ACCESS:
		// Element type, when the base is a typed array.
		baseType := w.lookupType(node.Value)
		if strings.HasPrefix(baseType, "array[") {
			return strings.TrimSuffix(strings.TrimPrefix(baseType, "array["), "]")
		}
		return ""
	}
	return ""
}

// ---------------------------------------------------------------------------
// Effects

// globalKey maps a storage name to the shared-state key used by the effects
// sets. Function-local `static` declarations live in process-wide storage, so
// they are shared exactly like a global (qualified by function to keep
// same-named statics in different functions distinct).
func (w *concWalker) globalKey(name string) (string, bool) {
	if name == "" {
		return "", false
	}
	if strings.HasPrefix(name, "static:") {
		return name, true
	}
	// A local/parameter shadowing a module global is that local, not the
	// global. In the synthetic top-level function the declarations ARE the
	// globals, so they stay shared there.
	if w.globals[name] && (w.topLevel || !w.isLocal(name)) {
		return name, true
	}
	if w.staticLocals[name] {
		return "static-local:" + w.info.name + "." + name, true
	}
	return "", false
}

func (w *concWalker) readGlobal(name string) {
	if key, ok := w.globalKey(name); ok {
		w.info.readsGlobals[key] = true
	}
}

// recordGlobalWrite adds a write to this function's effect set and to its
// direct-only set (used by the pool-task checker to distinguish writes in the
// task body from writes in shared helpers it happens to call).
func (w *concWalker) recordGlobalWrite(key string) {
	if key == "" {
		return
	}
	w.info.writesGlobals[key] = true
	if w.info.directWritesGlobals != nil {
		w.info.directWritesGlobals[key] = true
	}
}

func (w *concWalker) mutateRoot(root string) {
	if root == "" {
		return
	}
	if key, ok := w.globalKey(root); ok {
		w.recordGlobalWrite(key)
		w.info.readsGlobals[key] = true
		return
	}
	if w.info.paramSet[root] {
		w.info.mutates[root] = true
	}
}

// markAutoJoinRoot records that the current statement must wait for the task
// handles touching root. Codegen resolves the handles from its readers/writer
// state and emits a per-task wait, preserving independent parallelism.
func (w *concWalker) markAutoJoinRoot(root string) {
	if w.currentStmt == nil || root == "" {
		return
	}
	for _, existing := range w.gen.autoJoinRoots[w.currentStmt] {
		if existing == root {
			return
		}
	}
	w.gen.autoJoinRoots[w.currentStmt] = append(w.gen.autoJoinRoots[w.currentStmt], root)
}

func (w *concWalker) checkUse(root string, node *ahoy.ASTNode, write bool) {
	if !w.check || root == "" || w.suppressUse > 0 {
		return
	}
	claim, ok := w.claims[root]
	if !ok {
		return
	}
	// Reads may share with readers; a parent write conflicts with any live
	// task, and a parent read conflicts with a live writer. Instead of an
	// error, the enclosing statement gets an implicit join: the programmer
	// only has to put `ahoy` on the call.
	if !write && !claim.writer {
		return
	}
	if w.currentStmt != nil {
		w.markAutoJoinRoot(root)
	}
	// Keep the claim/live sets: the join is emitted on this control-flow
	// path only. Dropping them here would make a sibling path (e.g. an if
	// branch that did not run) look task-free when it is not. Extra joins
	// are cheap and idempotent.
}

func (w *concWalker) concErr(node *ahoy.ASTNode, format string, args ...interface{}) {
	if w.errs == nil {
		return
	}
	msg := fmt.Sprintf(format, args...)
	key := msg
	if node != nil {
		key = fmt.Sprintf("%d:%s", node.Line, msg)
	}
	if w.errs[key] {
		return
	}
	w.errs[key] = true
	file := w.gen.sourceFilename
	if file == "" {
		file = "<source>"
	}
	if node != nil && node.Line > 0 {
		fmt.Fprintf(os.Stderr, "%s:%d: error: %s\n", file, node.Line, msg)
	} else {
		fmt.Fprintf(os.Stderr, "%s: error: %s\n", file, msg)
	}
	w.gen.hasError = true
}

func (w *concWalker) writeGlobal(name string, node *ahoy.ASTNode) {
	if !w.check || name == "" {
		return
	}
	for _, task := range w.live {
		if task.reads[name] {
			// A parent write while a task reads is ordered by an implicit
			// join before this statement, just like owned arrays.
			if w.currentStmt != nil {
				w.gen.autoJoinBefore[w.currentStmt] = true
			}
			return
		}
	}
}

// walkStmt walks one statement, collecting effects and (in check mode)
// enforcing ownership. It deliberately does not stop after the first error so
// one run reports all independent problems.
func (w *concWalker) walkStmt(node *ahoy.ASTNode) {
	if node == nil {
		return
	}
	prevStmt := w.currentStmt
	w.currentStmt = node
	defer func() { w.currentStmt = prevStmt }()
	switch node.Type {
	case ahoy.NODE_BLOCK:
		w.pushScope()
		for _, child := range node.Children {
			w.walkStmt(child)
		}
		w.exitLexicalScope()

	case ahoy.NODE_GROUPED_LOCAL_DECLARATION:
		// Each child is an ordinary declaration. The group is one statement,
		// so declarations go into the current scope and must not be wrapped
		// in an extra lexical scope.
		for _, child := range node.Children {
			w.walkStmt(child)
		}

	case ahoy.NODE_VARIABLE_DECLARATION:
		// `r: ahoy f(args)` — a task result declaration. The result is
		// owned until the parent reads it (auto-join) or hands it to a
		// later spawn (internal hand-off dependency).
		if len(node.Children) == 1 && node.Children[0] != nil && node.Children[0].Type == ahoy.NODE_SPAWN {
			w.walkResultSpawnDeclaration(node)
			return
		}
		if len(node.Children) > 0 {
			w.walkExpr(node.Children[0])
		}
		typ := node.DataType
		if typ == "" && len(node.Children) > 0 {
			typ = w.exprType(node.Children[0])
		}
		if node.IsStatic && node.Value != "" {
			w.staticLocals[node.Value] = true
		}
		alias := ""
		if len(node.Children) > 0 {
			alias = w.aliasFor(node.Children[0])
		}
		w.declare(node.Value, typ, alias)

	case ahoy.NODE_ASSIGNMENT:
		if len(node.Children) == 1 && node.Value != "" {
			w.walkExpr(node.Children[0])
			// Plain rebind: writing the variable itself is not a pointee
			// mutation, so a task owning the old value is unaffected.
			root := w.resolveAlias(node.Value)
			if key, ok := w.globalKey(root); ok {
				w.recordGlobalWrite(key)
				w.writeGlobal(key, node)
			}
			w.setAlias(node.Value, w.aliasFor(node.Children[0]))
			if typ := w.exprType(node.Children[0]); typ != "" {
				w.setType(node.Value, typ)
			}
			return
		}
		if len(node.Children) >= 2 {
			w.walkExpr(node.Children[1])
			target := node.Children[0]
			if target != nil && target.Type == ahoy.NODE_IDENTIFIER {
				root := w.resolveAlias(target.Value)
				if key, ok := w.globalKey(root); ok {
					w.recordGlobalWrite(key)
					w.writeGlobal(key, node)
				}
				w.setAlias(target.Value, w.aliasFor(node.Children[1]))
				if typ := w.exprType(node.Children[1]); typ != "" {
					w.setType(target.Value, typ)
				}
				return
			}
			w.mutateTarget(target, node)
			return
		}

	case ahoy.NODE_TUPLE_ASSIGNMENT:
		var values *ahoy.ASTNode
		if len(node.Children) > 1 {
			values = node.Children[1]
			for _, v := range values.Children {
				w.walkExpr(v)
			}
		}
		if len(node.Children) > 0 {
			for _, t := range node.Children[0].Children {
				if t.Type == ahoy.NODE_IDENTIFIER {
					w.declare(t.Value, "", "")
				}
			}
		}

	case ahoy.NODE_IF_STATEMENT:
		w.walkIf(node)

	case ahoy.NODE_WHILE_LOOP:
		w.walkLoop(node, false)

	case ahoy.NODE_FOR_LOOP:
		w.walkLoop(node, false)

	case ahoy.NODE_FOR_RANGE_LOOP, ahoy.NODE_FOR_COUNT_LOOP:
		w.walkLoop(node, true)

	case ahoy.NODE_FOR_IN_ARRAY_LOOP:
		w.walkLoop(node, true)

	case ahoy.NODE_FOR_IN_DICT_LOOP:
		w.walkLoop(node, true)

	case ahoy.NODE_SWITCH_STATEMENT:
		w.walkSwitch(node)

	case ahoy.NODE_WHEN_STATEMENT:
		w.walkBranches(node.Children)

	case ahoy.NODE_RETURN_STATEMENT:
		for _, child := range node.Children {
			w.walkExpr(child)
		}

	case ahoy.NODE_DEFER_STATEMENT:
		for _, child := range node.Children {
			w.walkExpr(child)
		}

	case ahoy.NODE_UNSAFE_BLOCK:
		w.pushScope()
		for _, child := range node.Children {
			w.walkStmt(child)
		}
		w.exitLexicalScope()

	case ahoy.NODE_SPAWN:
		w.walkSpawn(node)

	case ahoy.NODE_CALL, ahoy.NODE_METHOD_CALL:
		w.walkExpr(node)

	case ahoy.NODE_HALT, ahoy.NODE_NEXT, ahoy.NODE_LABEL_DECLARATION,
		ahoy.NODE_PROGRAM_DECLARATION, ahoy.NODE_IMPORT_STATEMENT,
		ahoy.NODE_FUNCTION, ahoy.NODE_STRUCT_DECLARATION,
		ahoy.NODE_ENUM_DECLARATION, ahoy.NODE_CONSTANT_DECLARATION,
		ahoy.NODE_GROUPED_CONSTANT_DECLARATION,
		ahoy.NODE_ALIAS_DECLARATION, ahoy.NODE_DISTINCT_DECLARATION:
		// Declarations and control-only statements: no shared access.
		switch node.Type {
		case ahoy.NODE_CONSTANT_DECLARATION:
			if len(node.Children) > 0 {
				w.walkExpr(node.Children[0])
			}
		case ahoy.NODE_GROUPED_CONSTANT_DECLARATION:
			for _, child := range node.Children {
				if len(child.Children) > 0 {
					w.walkExpr(child.Children[0])
				}
			}
		}

	default:
		// Expression statements and constructs we do not special-case:
		// walking their children is the safe default.
		w.walkExpr(node)
	}
}

func (w *concWalker) setType(name, typ string) {
	if name == "" || typ == "" {
		return
	}
	if len(w.scopes) == 0 {
		w.pushScope()
	}
	w.scopes[len(w.scopes)-1].types[name] = typ
}

func (w *concWalker) mutateTarget(target *ahoy.ASTNode, stmt *ahoy.ASTNode) {
	if target == nil {
		return
	}
	switch target.Type {
	case ahoy.NODE_IDENTIFIER:
		// Handled by callers as a rebind.
		return
	case ahoy.NODE_ARRAY_ACCESS, ahoy.NODE_DICT_ACCESS:
		if len(target.Children) > 0 {
			w.walkExpr(target.Children[0])
		}
		root := w.rootOf(target)
		w.checkUse(root, stmt, true)
		w.mutateRoot(root)
	case ahoy.NODE_OBJECT_ACCESS:
		for _, child := range target.Children {
			w.walkExpr(child)
		}
		root := w.rootOf(target)
		w.checkUse(root, stmt, true)
		w.mutateRoot(root)
	case ahoy.NODE_MEMBER_ACCESS:
		if len(target.Children) > 0 {
			w.walkExpr(target.Children[0])
		}
		root := w.rootOf(target)
		w.checkUse(root, stmt, true)
		w.mutateRoot(root)
	case ahoy.NODE_UNARY_OP:
		if target.Value == "^" && len(target.Children) > 0 {
			w.walkExpr(target.Children[0])
			root := w.rootOf(target)
			w.checkUse(root, stmt, true)
			w.mutateRoot(root)
		}
	case ahoy.NODE_STATIC_MEMBER_ACCESS:
		root := w.rootOf(target)
		w.mutateRoot(root)
		if w.check {
			w.writeGlobal(root, stmt)
		}
	default:
		w.walkExpr(target)
	}
}

func (w *concWalker) walkIf(node *ahoy.ASTNode) {
	if len(node.Children) == 0 {
		return
	}
	// Condition executes in the current state; branches are exclusive, so
	// each arm sees a snapshot and the results are merged afterwards.
	w.walkExpr(node.Children[0])
	var conds []*ahoy.ASTNode
	var blocks []*ahoy.ASTNode
	for i := 1; i < len(node.Children); i++ {
		if node.Children[i].Type == ahoy.NODE_BLOCK {
			blocks = append(blocks, node.Children[i])
		} else {
			conds = append(conds, node.Children[i])
		}
	}
	w.walkBranchList(conds, blocks)
}

func (w *concWalker) walkSwitch(node *ahoy.ASTNode) {
	if len(node.Children) == 0 {
		return
	}
	w.walkExpr(node.Children[0])
	var blocks []*ahoy.ASTNode
	for _, caseNode := range node.Children[1:] {
		if caseNode == nil {
			continue
		}
		if caseNode.Type == ahoy.NODE_SWITCH_CASE {
			for i, child := range caseNode.Children {
				if i == 0 {
					continue
				}
				if child.Type == ahoy.NODE_BLOCK {
					blocks = append(blocks, child)
				}
			}
			continue
		}
		if caseNode.Type == ahoy.NODE_BLOCK {
			blocks = append(blocks, caseNode)
		}
	}
	w.walkBranchList(nil, blocks)
}

func (w *concWalker) walkBranches(children []*ahoy.ASTNode) {
	var conds, blocks []*ahoy.ASTNode
	for _, child := range children {
		if child == nil {
			continue
		}
		if child.Type == ahoy.NODE_BLOCK {
			blocks = append(blocks, child)
		} else {
			conds = append(conds, child)
		}
	}
	w.walkBranchList(conds, blocks)
}

// walkBranchList evaluates conditions in the current state, then walks each
// body against a snapshot of the ownership state and merges the results.
func (w *concWalker) walkBranchList(conds []*ahoy.ASTNode, blocks []*ahoy.ASTNode) {
	for _, c := range conds {
		w.walkExpr(c)
	}
	if !w.check {
		for _, b := range blocks {
			w.walkStmt(b)
		}
		return
	}
	type snapshot struct {
		claims map[string]*concClaim
		live   []*concLive
	}
	baseClaims := cloneClaims(w.claims)
	baseLive := cloneLive(w.live)
	var results []snapshot
	for _, b := range blocks {
		w.claims = cloneClaims(baseClaims)
		w.live = cloneLive(baseLive)
		w.walkStmt(b)
		results = append(results, snapshot{claims: w.claims, live: w.live})
	}
	// Merge: a name claimed on any path may be live after the branch.
	mergedClaims := cloneClaims(baseClaims)
	mergedLive := cloneLive(baseLive)
	for _, r := range results {
		for k, v := range r.claims {
			if cur, ok := mergedClaims[k]; !ok {
				mergedClaims[k] = cloneClaim(v)
			} else {
				if v.writer {
					cur.writer = true
				}
				if v.readers > cur.readers {
					cur.readers = v.readers
				}
			}
		}
		mergedLive = mergeLive(mergedLive, r.live)
	}
	w.claims = mergedClaims
	w.live = mergedLive
}

func (w *concWalker) walkLoop(node *ahoy.ASTNode, knownShape bool) {
	// Loop variable + bounds are evaluated once before the body.
	w.pushScope()
	w.loopScopes = append(w.loopScopes, make(map[string]bool))

	if knownShape {
		switch node.Type {
		case ahoy.NODE_FOR_IN_DICT_LOOP:
			if len(node.Children) > 1 {
				w.declare(node.Children[0].Value, "", "")
				w.declare(node.Children[1].Value, "", "")
			}
			if len(node.Children) > 2 {
				w.walkExpr(node.Children[2])
			}
			if len(node.Children) > 3 {
				w.walkStmt(node.Children[3])
			}
		default:
			if len(node.Children) > 0 && node.Children[0].Type == ahoy.NODE_IDENTIFIER {
				w.declare(node.Children[0].Value, "int", "")
			}
			limit := len(node.Children) - 1
			for i := 1; i < len(node.Children); i++ {
				if node.Children[i].Type == ahoy.NODE_BLOCK {
					limit = i
					break
				}
				w.walkExpr(node.Children[i])
			}
			if limit < len(node.Children) && node.Children[limit].Type == ahoy.NODE_BLOCK {
				w.walkStmt(node.Children[limit])
			}
		}
	} else {
		for _, child := range node.Children {
			if child.Type == ahoy.NODE_BLOCK {
				w.walkStmt(child)
			} else {
				w.walkExpr(child)
			}
		}
	}

	// Loop-local names die with the iteration. Claims on them are also
	// dropped: no code after the loop can name them, and the task still
	// holds its own reference.
	loopLocals := w.loopScopes[len(w.loopScopes)-1]
	if w.check {
		for name := range loopLocals {
			delete(w.claims, name)
		}
	}
	w.loopScopes = w.loopScopes[:len(w.loopScopes)-1]
	w.exitLexicalScope()
}

// argIsShared reports whether a spawn argument aliases memory the parent can
// still see. Scalars and strings are copied into the task environment; arrays,
// dicts, buffers, pointers and structs are shared and need a borrow/ownership
// claim.
func (w *concWalker) argIsShared(arg *ahoy.ASTNode, callee *concFunc, i int, mutated bool) bool {
	if mutated {
		return true
	}
	t := ""
	if callee != nil && i < len(callee.paramTypes) {
		t = callee.paramTypes[i]
	}
	if t == "" || t == "any" || t == "generic" {
		t = w.exprType(arg)
	}
	if isStringType(t) {
		return false
	}
	return w.isContainerType(t)
}

func (w *concWalker) walkResultSpawnDeclaration(node *ahoy.ASTNode) {
	if node == nil || len(node.Children) != 1 || node.Children[0] == nil {
		return
	}
	if node.IsStatic {
		w.concErr(node, "result spawn cannot be static; bind the result in a normal local")
		return
	}
	spawn := node.Children[0]
	w.walkSpawn(spawn)
	if len(spawn.Children) == 0 || spawn.Children[0] == nil {
		return
	}
	call := spawn.Children[0]
	if call.Type != ahoy.NODE_CALL {
		return
	}
	name := call.Value
	callee := w.funcs[name]
	if callee == nil || w.gen.hasError {
		return
	}
	rets := w.gen.functionReturnTypes[name]
	if len(rets) != 1 || rets[0] == "" || rets[0] == "void" {
		w.concErr(node, "result spawn of '%s' needs exactly one return value (use an output buffer for void/multi-return tasks)", name)
		return
	}
	ret := rets[0]
	w.declare(node.Value, ret, "")
	if len(w.scopes) > 0 {
		w.scopes[len(w.scopes)-1].results[node.Value] = true
	}
	if _, ok := w.gen.spawnHandleVars[spawn]; !ok {
		h := fmt.Sprintf("__ahoy_go_task_%d", w.gen.varCounter)
		w.gen.varCounter++
		w.gen.spawnHandleVars[spawn] = h
	}
	w.claims[node.Value] = &concClaim{line: spawn.Line, writer: true, readers: 1}
}

func (w *concWalker) walkSpawn(node *ahoy.ASTNode) {
	if len(node.Children) == 0 || node.Children[0] == nil {
		if w.check {
			w.concErr(node, "empty ahoy spawn")
		}
		return
	}
	call := node.Children[0]
	// Structural diagnostics are check-mode only: the effect pass visits
	// every spawn too, and must not duplicate the same error.
	if call.Type == ahoy.NODE_METHOD_CALL {
		if w.check {
			w.concErr(node, "ahoy cannot spawn a method call yet; spawn a free function that takes the receiver as an argument")
		}
		return
	}
	if call.Type != ahoy.NODE_CALL {
		if w.check {
			w.concErr(node, "ahoy spawn target must be a named function call")
		}
		return
	}
	name := call.Value
	if name == "main" {
		if w.check {
			w.concErr(node, "ahoy cannot spawn main")
		}
		return
	}
	callee := w.funcs[name]
	if callee == nil {
		if w.check {
			w.concErr(node, "ahoy can only spawn a named Ahoy function; '%s' is a builtin or C function", name)
		}
		return
	}
	if len(call.Children) != len(callee.params) {
		if w.check {
			w.concErr(node, "ahoy spawn of '%s' needs %d argument(s), got %d (defaults and named arguments are not supported in a spawn yet)", name, len(callee.params), len(call.Children))
		}
		return
	}

	// The task body's global writes are always rejected: that is the one
	// shared-memory shortcut we do not allow without an explicit channel
	// or owned output buffer.
	if len(callee.writesGlobals) > 0 {
		var names []string
		for g := range callee.writesGlobals {
			names = append(names, g)
		}
		sort.Strings(names)
		if w.check {
			w.concErr(node, "spawned task '%s' writes global '%s'; pass an owned output array/struct instead (globals are shared and would race)", name, strings.Join(names, "', '"))
		}
	}

	// Walk arguments in the parent's current state (they are evaluated by
	// the spawner). Claim checks are deferred to the root loop below so a
	// single spawn that passes one array to two parameters (one writer, one
	// reader) is not mistaken for two tasks.
	w.suppressUse++
	for _, arg := range call.Children {
		w.walkExpr(arg)
	}
	w.suppressUse--
	argRoots := make([]string, len(call.Children))
	for i, arg := range call.Children {
		argRoots[i] = w.rootOf(arg)
	}
	if w.check {
		// A computed argument (r + 1, table[i], a[0]) is evaluated before
		// the task runs. If it touches task-owned storage, join first; only
		// bare variables can be passed through the hand-off environment.
		for _, arg := range call.Children {
			if arg == nil || arg.Type == ahoy.NODE_IDENTIFIER {
				continue
			}
			for _, root := range w.collectRoots(arg) {
				if _, claimed := w.claims[root]; claimed {
					w.gen.autoJoinBefore[node] = true
				}
			}
		}
		// Record what codegen needs for automatic hand-off: which arguments
		// are shared storage, which ones the callee writes, and a stable
		// task-handle variable for writers.
		roots := make([]string, len(call.Children))
		shared := make([]bool, len(call.Children))
		writes := make([]bool, len(call.Children))
		late := make([]bool, len(call.Children))
		hasShared := false
		for i, arg := range call.Children {
			roots[i] = argRoots[i]
			paramName := ""
			if i < len(callee.params) {
				paramName = callee.params[i]
			}
			mutated := callee.mutates[paramName]
			shared[i] = w.argIsShared(arg, callee, i, mutated)
			// A task result is owned until it is joined, even when its type
			// is scalar (an int/float result is not copied at spawn time;
			// the producer writes it asynchronously). Treat a claimed root
			// as shared so codegen records the hand-off dependency. For a
			// result variable, codegen passes &var and the thunk reads it
			// only after the producer has finished.
			late[i] = w.isResultRoot(roots[i])
			if late[i] && (arg == nil || arg.Type != ahoy.NODE_IDENTIFIER) {
				// A computed use of a result (r + 1, table[r], ...) cannot
				// be deferred into the task environment. Join on this path
				// before the spawn, then evaluate normally.
				w.gen.autoJoinBefore[node] = true
				late[i] = false
			}
			if _, claimed := w.claims[roots[i]]; claimed {
				shared[i] = true
			}
			if late[i] {
				shared[i] = true
			}
			writes[i] = mutated
			if shared[i] && roots[i] != "" {
				hasShared = true
			}
		}
		w.gen.spawnArgRoots[node] = roots
		w.gen.spawnArgShared[node] = shared
		w.gen.spawnArgWrites[node] = writes
		w.gen.spawnArgLate[node] = late
		if hasShared {
			if _, ok := w.gen.spawnHandleVars[node]; !ok {
				h := fmt.Sprintf("__ahoy_go_task_%d", w.gen.varCounter)
				w.gen.varCounter++
				w.gen.spawnHandleVars[node] = h
			}
		}
	}
	// The spawned callee may itself spawn tasks. Passing one array as two of
	// its parameters would alias its distinct parameter names internally.
	w.checkAliasedSpawnArgs(callee, argRoots, call.Children, node)

	globalReads := make(map[string]bool)
	newClaims := make(map[string]bool)
	for i, root := range argRoots {
		if root == "" {
			continue
		}
		paramName := ""
		if i < len(callee.params) {
			paramName = callee.params[i]
		}
		mutated := callee.mutates[paramName]
		if !w.argIsShared(call.Children[i], callee, i, mutated) {
			continue
		}
		if key, ok := w.globalKey(root); ok {
			if mutated {
				w.concErr(node, "spawned task '%s' would write global '%s' through its argument; globals are shared and would race", name, key)
			} else {
				globalReads[key] = true
			}
			continue
		}
		if !w.check {
			continue
		}
		if existing, ok := w.claims[root]; ok && !newClaims[root] {
			// A later access is legal: codegen records it in the internal
			// readers/writer hand-off graph, so it runs after its producers.
			// The claim still blocks parent access until ahoy_wait().
			if mutated {
				existing.writer = true
			} else {
				existing.readers++
			}
			newClaims[root] = true
			continue
		}
		if existing, ok := w.claims[root]; ok && newClaims[root] {
			if mutated {
				existing.writer = true
			} else if !existing.writer {
				existing.readers++
			}
			continue
		}
		claim := &concClaim{line: node.Line, writer: mutated, readers: 1}
		w.claims[root] = claim
		newClaims[root] = true
	}

	reads := make(map[string]bool)
	for g := range callee.readsGlobals {
		reads[g] = true
	}
	for g := range globalReads {
		reads[g] = true
	}
	if w.check {
		w.live = append(w.live, &concLive{line: node.Line, name: name, reads: reads})
	}
	// Effects of the task's global reads are part of the parent's execution
	// (the task runs while the parent continues), so callers of this
	// function must know about them.
	for g := range reads {
		w.info.readsGlobals[g] = true
	}
	// Mutations of the parent's parameters/globals by the task also escape
	// the function (the task is joined before return, but a caller can have
	// its own concurrent task touching the same array).
	for i, root := range argRoots {
		if root == "" {
			continue
		}
		paramName := ""
		if i < len(callee.params) {
			paramName = callee.params[i]
		}
		if callee.mutates[paramName] {
			w.mutateRoot(root)
		}
	}
	w.info.spawns = append(w.info.spawns, concCall{callee: name, argRoots: argRoots, line: node.Line})
}

func (w *concWalker) walkExpr(node *ahoy.ASTNode) {
	if node == nil {
		return
	}
	switch node.Type {
	case ahoy.NODE_IDENTIFIER:
		name := node.Value
		if name == "__loop_counter" || w.gen.userFunctions[name] {
			return
		}
		root := w.resolveAlias(name)
		w.readGlobal(root)
		w.checkUse(root, node, false)

	case ahoy.NODE_STATIC_MEMBER_ACCESS:
		root := w.rootOf(node)
		w.readGlobal(root)
		w.checkUse(root, node, false)

	case ahoy.NODE_CALL:
		w.walkCall(node)

	case ahoy.NODE_METHOD_CALL:
		w.walkMethodCall(node)

	case ahoy.NODE_ARRAY_ACCESS:
		if len(node.Children) > 0 {
			w.walkExpr(node.Children[0])
		}
		root := w.rootOf(node)
		w.readGlobal(root)
		w.checkUse(root, node, false)

	case ahoy.NODE_DICT_ACCESS, ahoy.NODE_OBJECT_ACCESS:
		for _, child := range node.Children {
			w.walkExpr(child)
		}
		root := w.rootOf(node)
		w.readGlobal(root)
		w.checkUse(root, node, false)

	case ahoy.NODE_MEMBER_ACCESS:
		for _, child := range node.Children {
			w.walkExpr(child)
		}
		root := w.rootOf(node)
		w.readGlobal(root)
		w.checkUse(root, node, false)

	case ahoy.NODE_STRING_SLICE:
		for _, child := range node.Children {
			w.walkExpr(child)
		}
		root := w.rootOf(node)
		w.readGlobal(root)
		w.checkUse(root, node, false)

	case ahoy.NODE_UNARY_OP:
		// &f is a function reference, not a read of f.
		if node.Value == "&" && len(node.Children) == 1 && node.Children[0].Type == ahoy.NODE_IDENTIFIER {
			return
		}
		for _, child := range node.Children {
			w.walkExpr(child)
		}
		if node.Value == "^" {
			w.checkUse(w.rootOf(node), node, false)
		}

	case ahoy.NODE_LAMBDA:
		// A lambda may run during this function (it is a value), so its
		// reads and writes are part of this function's effects. Parameters
		// are local to the lambda.
		w.pushScope()
		n := 0
		if v, err := parseIntSafe(node.Value); err == nil {
			n = v
		}
		for i := 0; i < n && i < len(node.Children)-1; i++ {
			w.declare(node.Children[i].Value, node.Children[i].DataType, "")
		}
		if len(node.Children) > 0 {
			w.walkExpr(node.Children[len(node.Children)-1])
		}
		w.exitLexicalScope()

	case ahoy.NODE_IS_LIST:
		for _, child := range node.Children {
			w.walkExpr(child)
		}

	default:
		for _, child := range node.Children {
			w.walkExpr(child)
		}
	}
}

// hasConcurrency reports whether a function (transitively) spawns tasks. Two
// parameters of such a function may alias at runtime, so a caller must not
// pass the same mutable storage for both.
func (w *concWalker) hasConcurrency(info *concFunc) bool {
	seen := map[string]bool{}
	var walk func(*concFunc) bool
	walk = func(f *concFunc) bool {
		if f == nil || seen[f.name] {
			return false
		}
		seen[f.name] = true
		if len(f.spawns) > 0 {
			return true
		}
		for _, c := range f.calls {
			if walk(w.funcs[c.callee]) {
				return true
			}
		}
		return false
	}
	return walk(info)
}

// checkAliasedSpawnArgs rejects passing one mutable object as two arguments of
// a spawning function. Inside the callee the parameters are distinct names,
// so without this check `work(x, x)` could spawn a writer and a reader of the
// same array. Read-only/read-only aliases remain legal.
func (w *concWalker) checkAliasedSpawnArgs(callee *concFunc, roots []string, args []*ahoy.ASTNode, node *ahoy.ASTNode) {
	if !w.check || callee == nil || len(roots) == 0 {
		return
	}
	if !w.hasConcurrency(callee) {
		return
	}
	type aliasUse struct {
		index   int
		mutated bool
	}
	seen := map[string]aliasUse{}
	for i, root := range roots {
		if root == "" || i >= len(args) {
			continue
		}
		paramName := ""
		if i < len(callee.params) {
			paramName = callee.params[i]
		}
		mutated := callee.mutates[paramName]
		if !w.argIsShared(args[i], callee, i, mutated) {
			continue
		}
		if prev, ok := seen[root]; ok {
			if prev.mutated || mutated {
				w.concErr(node, "arguments %d and %d of spawning function '%s' alias '%s'; each output needs distinct storage (this would be a data race)", prev.index+1, i+1, callee.name, root)
			}
			continue
		}
		seen[root] = aliasUse{index: i, mutated: mutated}
	}
}

func (w *concWalker) walkCall(node *ahoy.ASTNode) {
	if node.Value == "ahoy_wait" {
		// Do not drop claims/live: the wait may be on a conditional path.
		// Later accesses simply emit another (idempotent) join.
		for _, child := range node.Children {
			w.walkExpr(child)
		}
		return
	}
	for _, child := range node.Children {
		w.walkExpr(child)
	}
	if callee := w.funcs[node.Value]; callee != nil {
		argRoots := make([]string, len(node.Children))
		for i, arg := range node.Children {
			argRoots[i] = w.rootOf(arg)
		}
		if w.check {
			w.checkAliasedSpawnArgs(callee, argRoots, node.Children, node)
			for g := range callee.writesGlobals {
				w.writeGlobal(g, node)
			}
			for i, p := range callee.params {
				if callee.mutates[p] && i < len(node.Children) {
					w.checkUse(argRoots[i], node.Children[i], true)
				}
			}
		}
		w.info.calls = append(w.info.calls, concCall{callee: node.Value, argRoots: argRoots, line: node.Line})
		return
	}
	// Builtin or foreign call. Only a few builtins mutate their receiver;
	// foreign C functions may write through any container pointer we pass.
	if isMutatingBuiltin(node.Value) {
		for _, child := range node.Children {
			root := w.rootOf(child)
			w.mutateRoot(root)
			if w.check {
				w.checkUse(root, child, true)
				if key, ok := w.globalKey(root); ok {
					w.writeGlobal(key, node)
				}
			}
		}
		return
	}
	if !ahoy.IsBuiltinCallName(node.Value) {
		for _, child := range node.Children {
			root := w.rootOf(child)
			if root == "" {
				continue
			}
			t := w.exprType(child)
			if w.isContainerType(t) {
				w.mutateRoot(root)
				if w.check {
					w.checkUse(root, child, true)
				}
			}
		}
	}
}

// recordPoolTask notes a pool task/chunk call during the effect pass so the
// check pass can validate the referenced function's global writes. Shared
// argument/container mutation is deliberately NOT rejected for pool tasks:
// chunks and pool tasks legitimately mutate arrays passed via ctx/arguments;
// ownership of those containers is the caller's contract.
func (w *concWalker) recordPoolTask(node *ahoy.ASTNode) {
	if w.check {
		return
	}
	label, task, ok := poolMethodCallKind(node)
	if !ok || task == nil || len(task.Children) == 0 {
		return
	}
	callee := task.Children[0].Value
	if w.funcs[callee] == nil {
		return
	}
	if len(node.Children) > 0 {
		rt := w.exprType(node.Children[0])
		if rt != "" && rt != "pool" {
			return
		}
	}
	w.info.poolTasks = append(w.info.poolTasks, concPoolTask{label: label, callee: callee, node: node, line: node.Line})
}

func (w *concWalker) walkMethodCall(node *ahoy.ASTNode) {
	if len(node.Children) == 0 {
		return
	}
	receiver := node.Children[0]
	w.walkExpr(receiver)
	if len(node.Children) > 1 {
		for _, arg := range node.Children[1].Children {
			w.walkExpr(arg)
		}
	}
	w.recordPoolTask(node)
	// User-defined method: lower it to a normal call with the receiver as
	// the first argument so its effects participate in the fixpoint.
	if node.RecvType() != "" {
		if byName, ok := w.gen.methodTable[node.RecvType()]; ok {
			if entry, ok := byName[node.Value]; ok && entry != nil {
				mangled := ahoy.MangleMethodName(node.RecvType(), node.Value)
				if callee := w.funcs[mangled]; callee != nil {
					args := []*ahoy.ASTNode{receiver}
					if len(node.Children) > 1 {
						args = append(args, node.Children[1].Children...)
					}
					argRoots := make([]string, len(args))
					for i, arg := range args {
						argRoots[i] = w.rootOf(arg)
					}
					if w.check {
						w.checkAliasedSpawnArgs(callee, argRoots, args, node)
						for g := range callee.writesGlobals {
							w.writeGlobal(g, node)
						}
						for i, p := range callee.params {
							if callee.mutates[p] && i < len(args) {
								w.checkUse(argRoots[i], args[i], true)
							}
						}
					}
					w.info.calls = append(w.info.calls, concCall{callee: mangled, argRoots: argRoots, line: node.Line})
					return
				}
			}
		}
	}
	root := w.rootOf(receiver)
	if isMutatingBuiltin(node.Value) || !ahoy.IsBuiltinMethodName(node.Value) {
		w.mutateRoot(root)
		if w.check {
			w.checkUse(root, node, true)
			if key, ok := w.globalKey(root); ok {
				w.writeGlobal(key, node)
			}
		}
	}
}

func isMutatingBuiltin(name string) bool {
	switch name {
	case "free", "grow", "push", "append", "pop", "insert", "erase",
		"remove", "clear", "fill", "sort", "sort_strings", "reverse",
		"shuffle", "merge", "set", "delete", "put":
		return true
	}
	return false
}

func parseIntSafe(s string) (int, error) {
	n := 0
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("not a number")
		}
		n = n*10 + int(r-'0')
	}
	return n, nil
}

type concClaim struct {
	line    int
	writer  bool
	readers int
}

func cloneClaim(c *concClaim) *concClaim {
	if c == nil {
		return nil
	}
	cp := *c
	return &cp
}

func cloneClaims(in map[string]*concClaim) map[string]*concClaim {
	out := make(map[string]*concClaim, len(in))
	for k, v := range in {
		out[k] = cloneClaim(v)
	}
	return out
}

func cloneLive(in []*concLive) []*concLive {
	out := make([]*concLive, len(in))
	copy(out, in)
	return out
}

func mergeLive(a, b []*concLive) []*concLive {
	seen := make(map[int]bool)
	out := make([]*concLive, 0, len(a)+len(b))
	for _, t := range a {
		if !seen[t.line] {
			seen[t.line] = true
			out = append(out, t)
		}
	}
	for _, t := range b {
		if !seen[t.line] {
			seen[t.line] = true
			out = append(out, t)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Whole-program driver

func (gen *CodeGenerator) collectGlobalNames(ast *ahoy.ASTNode) map[string]bool {
	// Top-level variable declarations with an @ main become package globals
	// (codegen.collectGlobalVariables promotes them to C globals initialized
	// at ahoy_main entry). They are shared storage for the concurrency
	// checker exactly like function-local statics: tasks may read them but
	// not write them, and a parent write while a task reads gets an implicit
	// join. Without this map a spawned task could write module state with no
	// diagnostic (the old "no module-level mutable variables" assumption was
	// wrong once promotion landed).
	globals := make(map[string]bool)
	if ast != nil && ast.Type == ahoy.NODE_PROGRAM {
		for _, child := range ast.Children {
			if child != nil && child.Type == ahoy.NODE_VARIABLE_DECLARATION && child.Value != "" {
				globals[child.Value] = true
			}
		}
	}
	// C globals reached through FFI/unsafe remain outside the static model;
	// -race is the tool for those.
	return globals
}

// funcParams returns the declared parameter names of a function node.
func concFuncParams(node *ahoy.ASTNode) ([]string, []string) {
	var names, types []string
	if node != nil && len(node.Children) > 0 && node.Children[0] != nil {
		for _, p := range node.Children[0].Children {
			if p == nil {
				continue
			}
			names = append(names, p.Value)
			if p.DataType != "" {
				types = append(types, p.DataType)
			} else {
				types = append(types, "any")
			}
		}
	}
	return names, types
}

func (gen *CodeGenerator) checkConcurrency(ast *ahoy.ASTNode) {
	if !gen.useSpawn && !gen.useConcurrency {
		return
	}
	globals := gen.collectGlobalNames(ast)
	funcs := make(map[string]*concFunc)

	var topStmts []*ahoy.ASTNode
	// Pass 1: register every function, including ones nested in top-level
	// `when` branches.
	var register func(n *ahoy.ASTNode)
	register = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_FUNCTION {
			if len(n.Children) > 1 {
				names, types := concFuncParams(n)
				info := &concFunc{
					name:                n.Value,
					node:                n,
					params:              names,
					paramTypes:          types,
					paramSet:            make(map[string]bool),
					body:                n.Children[1],
					writesGlobals:       make(map[string]bool),
					directWritesGlobals: make(map[string]bool),
					readsGlobals:        make(map[string]bool),
					mutates:             make(map[string]bool),
				}
				for _, p := range names {
					info.paramSet[p] = true
				}
				funcs[n.Value] = info
			}
			return
		}
		for _, c := range n.Children {
			register(c)
		}
	}
	register(ast)

	// Pass 2: top-level statements form the synthetic main body. Nested
	// children stay inside their parent statement and are walked once.
	var collectTop func(n *ahoy.ASTNode)
	collectTop = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_FUNCTION {
			return
		}
		topStmts = append(topStmts, n)
	}
	if ast != nil && ast.Type == ahoy.NODE_PROGRAM {
		for _, c := range ast.Children {
			collectTop(c)
		}
	} else {
		collectTop(ast)
	}

	// Synthetic top level "function": top-level statements run in the
	// generated main and can spawn too.
	if gen.topLevelHasSpawnAST(ast) {
		body := &ahoy.ASTNode{Type: ahoy.NODE_BLOCK, Children: topStmts}
		funcs["<top-level>"] = &concFunc{
			name:                "<top-level>",
			paramSet:            make(map[string]bool),
			body:                body,
			writesGlobals:       make(map[string]bool),
			directWritesGlobals: make(map[string]bool),
			readsGlobals:        make(map[string]bool),
			mutates:             make(map[string]bool),
		}
	}

	// Effect pass.
	for _, info := range funcs {
		w := newConcWalker(gen, info, globals, funcs, false)
		w.walkStmt(info.body)
	}

	// Pool/parloop-only programs (no `ahoy` spawns) skip the ownership pass
	// and its whole-program fixpoint: only the task/chunk global-write rule
	// applies, and it needs just the single effect pass above plus the call
	// graph reachability filter below. This keeps the checker cheap on large
	// programs that use tasks pools without spawning.
	if !gen.useSpawn {
		poolRoots := make(map[string]bool)
		for _, info := range funcs {
			for _, pt := range info.poolTasks {
				if funcs[pt.callee] != nil {
					poolRoots[pt.callee] = true
				}
			}
		}
		poolReach := make(map[string]bool)
		var markPoolReach func(string)
		markPoolReach = func(name string) {
			if name == "" || poolReach[name] || funcs[name] == nil {
				return
			}
			poolReach[name] = true
			for _, c := range funcs[name].calls {
				markPoolReach(c.callee)
			}
		}
		for name := range poolRoots {
			markPoolReach(name)
		}
		nonTask := make(map[string]bool)
		var markNonTask func(string)
		markNonTask = func(name string) {
			if name == "" || nonTask[name] || funcs[name] == nil {
				return
			}
			nonTask[name] = true
			for _, c := range funcs[name].calls {
				markNonTask(c.callee)
			}
		}
		markNonTask("main")
		markNonTask("<top-level>")
		for name := range funcs {
			if !poolReach[name] {
				markNonTask(name)
			}
		}
		for _, info := range funcs {
			for _, pt := range info.poolTasks {
				if funcs[pt.callee] == nil {
					continue
				}
				offending := taskCallWrites(pt.callee, funcs, nonTask)
				if len(offending) == 0 {
					continue
				}
				var names []string
				for g := range offending {
					names = append(names, g)
				}
				sort.Strings(names)
				gen.concurrencyError(pt.node, "%s '%s' writes global '%s'; pass shared state through the context/arguments or protect it with a mutex/atomic (globals are shared across workers and would race)", pt.label, pt.callee, strings.Join(names, "', '"))
			}
		}
		return
	}

	// Fixpoint: calls and spawns pull in callee globals and parameter
	// mutations. Ahoy forbids recursion, but a small bound keeps malformed
	// programs from looping forever.
	for pass := 0; pass < len(funcs)+2; pass++ {
		changed := false
		for _, info := range funcs {
			for _, call := range append(append([]concCall{}, info.calls...), info.spawns...) {
				callee := funcs[call.callee]
				if callee == nil {
					continue
				}
				for g := range callee.readsGlobals {
					if !info.readsGlobals[g] {
						info.readsGlobals[g] = true
						changed = true
					}
				}
				for g := range callee.writesGlobals {
					if !info.writesGlobals[g] {
						info.writesGlobals[g] = true
						changed = true
					}
				}
				for i, p := range callee.params {
					if !callee.mutates[p] || i >= len(call.argRoots) {
						continue
					}
					root := call.argRoots[i]
					if root == "" {
						continue
					}
					if strings.HasPrefix(root, "static:") || globals[root] {
						if !info.writesGlobals[root] {
							info.writesGlobals[root] = true
							changed = true
						}
					} else if info.paramSet[root] {
						if !info.mutates[root] {
							info.mutates[root] = true
							changed = true
						}
					}
				}
			}
		}
		if !changed {
			break
		}
	}

	// Pool task/chunk validation uses a task-aware reachability filter:
	// direct writes in the task function are always rejected, and writes in
	// helpers are rejected only when those helpers are reachable exclusively
	// from task/chunk call sites. Helpers that ordinary main-thread code also
	// calls (engine node/xform/anim helpers) are the caller's contract.
	taskRoots := make(map[string]bool)
	for _, info := range funcs {
		for _, sp := range info.spawns {
			if funcs[sp.callee] != nil {
				taskRoots[sp.callee] = true
			}
		}
		for _, pt := range info.poolTasks {
			if funcs[pt.callee] != nil {
				taskRoots[pt.callee] = true
			}
		}
	}
	taskReach := make(map[string]bool)
	var markTaskReach func(string)
	markTaskReach = func(name string) {
		if name == "" || taskReach[name] || funcs[name] == nil {
			return
		}
		taskReach[name] = true
		for _, c := range funcs[name].calls {
			markTaskReach(c.callee)
		}
	}
	for name := range taskRoots {
		markTaskReach(name)
	}
	nonTaskReach := make(map[string]bool)
	var markNonTaskReach func(string)
	markNonTaskReach = func(name string) {
		if name == "" || nonTaskReach[name] || funcs[name] == nil {
			return
		}
		nonTaskReach[name] = true
		for _, c := range funcs[name].calls {
			markNonTaskReach(c.callee)
		}
	}
	// Ordinary entry points and every function outside task reach are
	// non-task roots; anything they reach is a shared helper.
	markNonTaskReach("main")
	markNonTaskReach("<top-level>")
	for name := range funcs {
		if !taskReach[name] {
			markNonTaskReach(name)
		}
	}

	// Check pass. Check every function that can spawn/run pool tasks (and
	// every function called by one, via the effect union) so the diagnostics
	// point at the actual unsafe line.
	for _, info := range funcs {
		if len(info.spawns) == 0 && !gen.funcSpawns[info.name] && len(info.poolTasks) == 0 && info.name != "<top-level>" {
			// Still check functions called from spawns: their global writes
			// were already rejected at the spawn site, but their own spawns
			// need the same rules.
			if !functionReachableFromSpawn(info.name, funcs) {
				continue
			}
		}
		w := newConcWalker(gen, info, globals, funcs, true)
		// Pool task/chunk functions run on workers just like spawned tasks:
		// reject writes to shared globals/static storage. Shared container
		// mutation through arguments/ctx is allowed (caller's contract).
		for _, pt := range info.poolTasks {
			if funcs[pt.callee] == nil {
				continue
			}
			offending := taskCallWrites(pt.callee, funcs, nonTaskReach)
			if len(offending) == 0 {
				continue
			}
			var names []string
			for g := range offending {
				names = append(names, g)
			}
			sort.Strings(names)
			w.concErr(pt.node, "%s '%s' writes global '%s'; pass shared state through the context/arguments or protect it with a mutex/atomic (globals are shared across workers and would race)", pt.label, pt.callee, strings.Join(names, "', '"))
		}
		w.walkStmt(info.body)
	}
}

// taskCallWrites returns the globals a pool task/chunk function may write on
// any worker path: direct writes in the task body, plus direct writes in
// helpers reachable exclusively from task/chunk call sites (not reachable
// from ordinary main-thread code). A shared helper's writes are not attributed
// to the task; the engine's frozen-memo/xform and FSM guards rely on the caller
// contract for those shared helpers.
func taskCallWrites(entry string, funcs map[string]*concFunc, nonTaskReach map[string]bool) map[string]bool {
	out := make(map[string]bool)
	visited := make(map[string]bool)
	var walk func(name string, isEntry bool)
	walk = func(name string, isEntry bool) {
		if name == "" || visited[name] {
			return
		}
		info := funcs[name]
		if info == nil {
			return
		}
		if !isEntry && nonTaskReach[name] {
			return
		}
		visited[name] = true
		for g := range info.directWritesGlobals {
			out[g] = true
		}
		for _, c := range info.calls {
			walk(c.callee, false)
		}
	}
	walk(entry, true)
	return out
}

// topLevelHasSpawnAST reports whether the program has spawn statements outside
// any function. scanSpawnUsage already sets gen.topLevelSpawn, but that field is
// also set during codegen; this helper is deterministic for the checker.
func (gen *CodeGenerator) topLevelHasSpawnAST(ast *ahoy.ASTNode) bool {
	found := false
	var walk func(n *ahoy.ASTNode, inFunc bool)
	walk = func(n *ahoy.ASTNode, inFunc bool) {
		if n == nil || found {
			return
		}
		switch n.Type {
		case ahoy.NODE_FUNCTION:
			return
		case ahoy.NODE_SPAWN:
			if !inFunc {
				found = true
			}
			return
		case ahoy.NODE_METHOD_CALL:
			if !inFunc {
				if _, _, ok := poolMethodCallKind(n); ok {
					found = true
					return
				}
			}
		case ahoy.NODE_LAMBDA:
			for _, c := range n.Children {
				walk(c, true)
			}
			return
		}
		for _, c := range n.Children {
			walk(c, inFunc)
		}
	}
	walk(ast, false)
	return found
}

func functionReachableFromSpawn(name string, funcs map[string]*concFunc) bool {
	seen := map[string]bool{}
	var reach func(string) bool
	reach = func(n string) bool {
		if seen[n] {
			return false
		}
		seen[n] = true
		if info := funcs[n]; info != nil && len(info.spawns) > 0 {
			return true
		}
		if info := funcs[n]; info != nil {
			for _, c := range info.calls {
				if reach(c.callee) {
					return true
				}
			}
		}
		return false
	}
	return reach(name)
}
