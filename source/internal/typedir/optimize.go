package typedir

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// This file implements the typed-IR optimization stage that runs after
// lowering and before backend emission.
//
// The IR is structured, not SSA, so the pass builds an SSA-like view of the
// subset of locals that are assigned exactly once at their declaration (the
// single-assignment form). Those locals are immutable values: a reaching
// definition is enough to propagate them without phi nodes. Everything else
// is left alone. On top of that view the pass performs:
//
//   - constant folding of pure scalar expressions,
//   - copy propagation of immutable scalar locals,
//   - dead code elimination for pure expression statements and statically
//     unreachable branches.
//
// The pass is deliberately conservative. It never changes evaluation order,
// never folds a potentially trapping operation (division by zero, invalid
// shifts), and never removes an expression that can call, allocate, index a
// container, or otherwise have an observable effect. Output is deterministic
// because the pass only rewrites IR nodes in source order.

// OptimizeStats reports what the optimization stage changed. It is used by
// tests and diagnostics; generated C never depends on the counters.
type OptimizeStats struct {
	FoldedExprs    int
	PropagatedVars int
	RemovedStmts   int
	FoldedBranches int
	CSEExpressions int
	BranchSelects  int
	DeadStores     int
	PhiNodes       int
	SunkStores     int
}

// Optimize applies the typed-IR optimization stage in place. An optimizer run
// is safe to repeat: a second run normally finds nothing left to fold.
func Optimize(program *Program) OptimizeStats {
	var stats OptimizeStats
	if program == nil {
		return stats
	}
	o := &optimizer{stats: &stats}
	for _, fn := range program.Functions {
		if fn == nil || fn.External {
			continue
		}
		o.function(fn)
	}
	for _, lambda := range program.Lambdas {
		if lambda == nil || lambda.Body == nil {
			continue
		}
		lambda.Body = o.expr(lambda.Body, nil)
	}
	for _, sw := range program.SwitchExprs {
		if sw == nil {
			continue
		}
		for i, captured := range sw.Captured {
			sw.Captured[i].Default = o.expr(captured.Default, nil)
		}
		for i := range sw.Cases {
			for j, value := range sw.Cases[i].Values {
				sw.Cases[i].Values[j] = o.expr(value, nil)
			}
			sw.Cases[i].Body = o.expr(sw.Cases[i].Body, nil)
		}
	}
	for _, global := range program.Globals {
		if global != nil {
			global.Init = o.expr(global.Init, nil)
		}
	}
	for _, static := range program.Statics {
		if static != nil {
			static.Init = o.expr(static.Init, nil)
		}
	}
	for _, def := range program.Structs {
		if def == nil {
			continue
		}
		for i := range def.Fields {
			def.Fields[i].Default = o.expr(def.Fields[i].Default, nil)
		}
	}
	for _, def := range program.CStructs {
		if def == nil {
			continue
		}
		for i := range def.Fields {
			def.Fields[i].Default = o.expr(def.Fields[i].Default, nil)
		}
	}
	for _, def := range program.Sums {
		if def == nil {
			continue
		}
		for i := range def.Variants {
			for j := range def.Variants[i].Fields {
				def.Variants[i].Fields[j].Default = o.expr(def.Variants[i].Fields[j].Default, nil)
			}
		}
	}
	return stats
}

type optimizer struct {
	stats *OptimizeStats
	// single is the SSA-like fact set for the function being optimized: a
	// local appears here only when it has exactly one write (its declaration),
	// its initializer folds to a constant, and its address is never taken.
	single map[string]bool
	// undo records environment changes so each nested scope can be restored
	// without copying the whole environment map.
	undo []undoBinding
}

type undoBinding struct {
	env   map[string]*Expr
	name  string
	value *Expr
	had   bool
}

func (o *optimizer) bind(env map[string]*Expr, name string, value *Expr) {
	o.undo = append(o.undo, undoBinding{env: env, name: name, value: env[name], had: env[name] != nil})
	env[name] = value
}

func (o *optimizer) unbind(env map[string]*Expr, name string) {
	if _, ok := env[name]; !ok {
		return
	}
	o.undo = append(o.undo, undoBinding{env: env, name: name, value: env[name], had: true})
	delete(env, name)
}

func (o *optimizer) restore(mark int) {
	for len(o.undo) > mark {
		last := o.undo[len(o.undo)-1]
		o.undo = o.undo[:len(o.undo)-1]
		if last.had {
			last.env[last.name] = last.value
		} else {
			delete(last.env, last.name)
		}
	}
}

func (o *optimizer) function(fn *Function) {
	o.single = o.singleAssignmentLocals(fn)
	for i, param := range fn.Params {
		fn.Params[i].Default = o.expr(param.Default, nil)
	}
	fn.Body = o.stmts(fn.Body, map[string]*Expr{})
	fn.Defers = o.stmts(fn.Defers, map[string]*Expr{})
	o.ssaPasses(fn)
	o.single = nil
}

// ssaLocal is the result of the local single-assignment analysis.
type ssaLocal struct {
	Declared bool
	Writes   int
	Unsafe   bool
}

// singleAssignmentLocals builds the immutable-local view used for copy
// propagation. It is intentionally whole-function: a variable written in a
// late branch is not a safe constant in an earlier one.
func (o *optimizer) singleAssignmentLocals(fn *Function) map[string]bool {
	locals := map[string]*ssaLocal{}
	get := func(name string) *ssaLocal {
		if name == "" {
			return nil
		}
		if _, ok := locals[name]; !ok {
			locals[name] = &ssaLocal{}
		}
		return locals[name]
	}
	var walkExpr func(*Expr)
	walkExpr = func(e *Expr) {
		if e == nil {
			return
		}
		if e.Kind == ExprAddrOf {
			if e.Args[0] != nil && e.Args[0].Kind == ExprVar {
				if local := get(e.Args[0].Value); local != nil {
					local.Unsafe = true
				}
			}
		}
		for _, arg := range e.Args {
			walkExpr(arg)
		}
	}
	var walkStmts func([]Stmt)
	walkStmts = func(list []Stmt) {
		for i := range list {
			s := &list[i]
			switch s.Kind {
			case StmtDecl:
				if local := get(s.Name); local != nil {
					local.Declared = true
					local.Writes++
				}
			case StmtAssign:
				if s.Name != "" && s.Member == "" && s.Index == nil && !s.Lvalue {
					if local := get(s.Name); local != nil {
						local.Writes++
					}
				}
				walkExpr(s.Base)
			case StmtTupleAssign:
				for _, name := range s.Targets {
					if local := get(name); local != nil {
						local.Writes++
					}
				}
			case StmtForRange, StmtForIn:
				if local := get(s.Name); local != nil {
					local.Writes++
				}
			case StmtForInDict:
				if local := get(s.Key); local != nil {
					local.Writes++
				}
				if local := get(s.Value); local != nil {
					local.Writes++
				}
			}
			walkExpr(s.Expr)
			walkExpr(s.Index)
			walkExpr(s.Base)
			walkExpr(s.End)
			for _, result := range s.Results {
				walkExpr(result)
			}
			walkStmts(s.Body)
			walkStmts(s.Else)
			for i := range s.Cases {
				for _, value := range s.Cases[i].Values {
					walkExpr(value)
				}
				walkStmts(s.Cases[i].Body)
			}
		}
	}
	walkStmts(fn.Body)
	walkStmts(fn.Defers)
	out := make(map[string]bool)
	for name, local := range locals {
		if local.Declared && local.Writes == 1 && !local.Unsafe {
			out[name] = true
		}
	}
	return out
}

type cseEntry struct {
	name  string
	block int
}

// ssaPasses uses the CFG/dominator information to run two expression-level
// optimizations that the earlier single-assignment view could not justify:
// common-subexpression reuse across dominating blocks and if-to-select
// conversion for simple same-target assignments.
func (o *optimizer) ssaPasses(fn *Function) {
	info := analyzeSSA(fn)
	blockOf := map[*Stmt]int{}
	for _, blk := range info.blocks {
		for _, s := range blk.stmts {
			blockOf[s] = blk.id
		}
	}
	cse := map[string]cseEntry{}
	var rewrite func([]Stmt, int)
	rewrite = func(list []Stmt, fallback int) {
		for i := range list {
			s := &list[i]
			blockID := fallback
			if id, ok := blockOf[s]; ok {
				blockID = id
			}
			if o.branchToSelect(s) {
				// The replacement statement is no longer in blockOf; keep the
				// enclosing block as the fallback for its expressions.
				blockOf[s] = blockID
			}
			// Rewrite first, then register: registering before the rewrite
			// would let a declaration replace its own initializer.
			s.Expr = o.cseExpr(s.Expr, blockID, cse, info)
			if s.Kind == StmtDecl && o.single[s.Name] && isPureScalarExpr(s.Expr) {
				cse[exprKey(s.Expr)] = cseEntry{name: s.Name, block: blockID}
			}
			s.Index = o.cseExpr(s.Index, blockID, cse, info)
			s.Base = o.cseExpr(s.Base, blockID, cse, info)
			s.End = o.cseExpr(s.End, blockID, cse, info)
			for j := range s.Results {
				s.Results[j] = o.cseExpr(s.Results[j], blockID, cse, info)
			}
			for j := range s.Cases {
				for k := range s.Cases[j].Values {
					s.Cases[j].Values[k] = o.cseExpr(s.Cases[j].Values[k], blockID, cse, info)
				}
			}
			rewrite(s.Body, blockID)
			rewrite(s.Else, blockID)
			for j := range s.Cases {
				rewrite(s.Cases[j].Body, blockID)
			}
		}
	}
	rewrite(fn.Body, 0)
	o.insertPhis(fn, info)
	o.lowerPhis(fn, info)
	o.crossBlockDeadStores(fn, info)
	o.eliminateDeadStores(fn, info)
}

// insertPhis creates a phi at an if-merge when both arms assign the same
// scalar local to different values. Values are taken from the last write in
// each arm, which dominates the merge edge from that arm.
func (o *optimizer) insertPhis(fn *Function, info *ssaInfo) {
	lastWrite := func(list []Stmt) (string, Type, *Expr) {
		name, typ, value := "", TypeVoid, (*Expr)(nil)
		for i := range list {
			s := &list[i]
			if (s.Kind == StmtAssign || s.Kind == StmtDecl) && s.Member == "" && s.Index == nil && !s.Lvalue && s.Name != "" {
				name, typ, value = s.Name, s.Type, s.Expr
			}
		}
		return name, typ, value
	}
	for i := range info.phiSites {
		site := &info.phiSites[i]
		thenName, thenType, thenValue := lastWrite(*site.thenBody)
		elseName, elseType, elseValue := lastWrite(*site.elseBody)
		if thenName == "" || thenName != elseName || thenValue == nil || elseValue == nil ||
			!thenType.IsScalar() || thenType != elseType || exprKey(thenValue) == exprKey(elseValue) {
			continue
		}
		// The variable must be declared once and written only at the ends of
		// these two arms; otherwise the merge declaration would conflict.
		writes := 0
		var countWrites func([]Stmt)
		countWrites = func(list []Stmt) {
			for i := range list {
				s := &list[i]
				if (s.Kind == StmtDecl || (s.Kind == StmtAssign && s.Member == "" && s.Index == nil && !s.Lvalue)) && s.Name == thenName {
					writes++
				}
				countWrites(s.Body)
				countWrites(s.Else)
			}
		}
		countWrites(fn.Body)
		if writes != 3 {
			continue
		}
		phi := &Stmt{
			Kind: StmtPhi, Name: thenName, Type: thenType, Position: site.stmt.Position,
			Incoming: []PhiIncoming{
				{Block: site.thenBlock, Value: thenValue},
				{Block: site.elseBlock, Value: elseValue},
			},
		}
		list := *site.parent
		idx := -1
		for i := range list {
			if &list[i] == site.stmt {
				idx = i
				break
			}
		}
		if idx < 0 {
			continue
		}
		inserted := make([]Stmt, 0, len(list)+1)
		inserted = append(inserted, list[:idx+1]...)
		inserted = append(inserted, *phi)
		inserted = append(inserted, list[idx+1:]...)
		copy(list, inserted)
		*site.parent = append(*site.parent, inserted[len(inserted)-1])
		site.phi = &(*site.parent)[idx+1]
	}
}

func zeroExpr(t Type) *Expr {
	switch {
	case t == TypeBool:
		return &Expr{Kind: ExprLiteral, Type: TypeBool, Value: "false"}
	case t == TypeString:
		return &Expr{Kind: ExprLiteral, Type: TypeString, Value: ""}
	case t.IsFloat():
		return &Expr{Kind: ExprLiteral, Type: t, Value: "0.0"}
	default:
		return &Expr{Kind: ExprLiteral, Type: t, Value: "0"}
	}
}

// lowerPhis rewrites phi nodes into a declaration at the merge point plus an
// assignment on each incoming edge. This is shared by every backend: emitters
// only see ordinary declarations and assignments.
func (o *optimizer) lowerPhis(fn *Function, info *ssaInfo) {
	for _, site := range info.phiSites {
		phi := site.phi
		if phi == nil || phi.Kind != StmtPhi || len(phi.Incoming) != 2 {
			continue
		}
		list := *site.parent
		idx := -1
		for i := range list {
			if &list[i] == phi {
				idx = i
				break
			}
		}
		if idx < 0 {
			continue
		}
		// The declaration before the branch already introduces the local in
		// the enclosing C/LLVM/WASM scope. The phi becomes an assignment on
		// each incoming edge; no second declaration is needed at the merge.
		list[idx] = Stmt{Kind: StmtBlock, Transparent: true, Position: phi.Position}
		for _, in := range phi.Incoming {
			target := site.thenBody
			if in.Block == site.elseBlock {
				target = site.elseBody
			}
			*target = append(*target, Stmt{Kind: StmtAssign, Name: phi.Name,
				Type: phi.Type, Expr: in.Value, Position: phi.Position})
		}
		o.stats.PhiNodes++
	}
	// Defensive: no phi may reach the backends.
	var strip func([]Stmt) []Stmt
	strip = func(list []Stmt) []Stmt {
		live := list[:0]
		for i := range list {
			if list[i].Kind == StmtPhi {
				continue
			}
			s := &list[i]
			s.Body = strip(s.Body)
			s.Else = strip(s.Else)
			live = append(live, *s)
		}
		return live
	}
	fn.Body = strip(fn.Body)
}

// crossBlockDeadStores removes a local write whose target is never read
// anywhere in the function. Using a whole-function read set (rather than CFG
// block membership) keeps the analysis conservative if an earlier pass has
// rewritten a branch into straight-line code.
func (o *optimizer) crossBlockDeadStores(fn *Function, info *ssaInfo) {
	reads := map[string]int{}
	var collect func(*Expr)
	collect = func(e *Expr) {
		if e == nil {
			return
		}
		if e.Kind == ExprVar {
			reads[e.Value]++
		}
		for _, arg := range e.Args {
			collect(arg)
		}
	}
	var walk func([]Stmt)
	walk = func(list []Stmt) {
		for i := range list {
			s := &list[i]
			if s.Kind == StmtAssign && s.Name != "" && (s.Member != "" || s.Index != nil || s.Lvalue) {
				reads[s.Name]++
			}
			collect(s.Expr)
			collect(s.Index)
			collect(s.Base)
			collect(s.End)
			for _, r := range s.Results {
				collect(r)
			}
			for i := range s.Cases {
				for _, v := range s.Cases[i].Values {
					collect(v)
				}
				walk(s.Cases[i].Body)
			}
			walk(s.Body)
			walk(s.Else)
		}
	}
	walk(fn.Body)
	walk(fn.Defers)
	dead := map[*Stmt]bool{}
	var mark func([]Stmt)
	mark = func(list []Stmt) {
		for i := range list {
			s := &list[i]
			if (s.Kind == StmtAssign || s.Kind == StmtDecl) && s.Name != "" &&
				s.Member == "" && s.Index == nil && !s.Lvalue &&
				isPureScalarExpr(s.Expr) && reads[s.Name] == 0 {
				dead[s] = true
			}
			mark(s.Body)
			mark(s.Else)
			for i := range s.Cases {
				mark(s.Cases[i].Body)
			}
		}
	}
	mark(fn.Body)
	mark(fn.Defers)
	if len(dead) == 0 {
		return
	}
	var compact func([]Stmt) []Stmt
	compact = func(list []Stmt) []Stmt {
		live := list[:0]
		for i := range list {
			s := &list[i]
			if dead[s] {
				o.stats.SunkStores++
				continue
			}
			s.Body = compact(s.Body)
			s.Else = compact(s.Else)
			for i := range s.Cases {
				s.Cases[i].Body = compact(s.Cases[i].Body)
			}
			live = append(live, *s)
		}
		return live
	}
	fn.Body = compact(fn.Body)
	fn.Defers = compact(fn.Defers)
}

// eliminateDeadStores drops a plain local write when the same block writes the
// variable again before any read. The CFG's block membership keeps the
// analysis local and lexically safe; cross-block sinking needs phi nodes and
// is intentionally not attempted on the structured IR.
func (o *optimizer) eliminateDeadStores(fn *Function, info *ssaInfo) {
	dead := map[*Stmt]bool{}
	var collectReads func(*Expr, map[string]bool)
	collectReads = func(e *Expr, reads map[string]bool) {
		if e == nil {
			return
		}
		if e.Kind == ExprVar {
			reads[e.Value] = true
		}
		for _, arg := range e.Args {
			collectReads(arg, reads)
		}
	}
	var collectStmtReads func(*Stmt, map[string]bool)
	collectStmtReads = func(s *Stmt, reads map[string]bool) {
		if s.Kind == StmtAssign && s.Name != "" && (s.Member != "" || s.Index != nil || s.Lvalue) {
			reads[s.Name] = true // member/index writes read the receiver
		}
		collectReads(s.Expr, reads)
		collectReads(s.Index, reads)
		collectReads(s.Base, reads)
		collectReads(s.End, reads)
		for _, result := range s.Results {
			collectReads(result, reads)
		}
		for i := range s.Body {
			collectStmtReads(&s.Body[i], reads)
		}
		for i := range s.Else {
			collectStmtReads(&s.Else[i], reads)
		}
		for i := range s.Cases {
			for _, value := range s.Cases[i].Values {
				collectReads(value, reads)
			}
			for j := range s.Cases[i].Body {
				collectStmtReads(&s.Cases[i].Body[j], reads)
			}
		}
	}
	totalReads := map[string]int{}
	for _, blk := range info.blocks {
		perBlock := map[string]bool{}
		for _, s := range blk.stmts {
			collectStmtReads(s, perBlock)
		}
		for name := range perBlock {
			totalReads[name]++
		}
	}
	for _, blk := range info.blocks {
		blockReads := map[string]bool{}
		for _, s := range blk.stmts {
			collectStmtReads(s, blockReads)
		}
		pending := map[string]*Stmt{}
		for _, s := range blk.stmts {
			reads := map[string]bool{}
			collectStmtReads(s, reads)
			for name := range reads {
				delete(pending, name)
			}
			if (s.Kind == StmtAssign || s.Kind == StmtDecl) && s.Member == "" && s.Index == nil && !s.Lvalue && s.Name != "" {
				if prev := pending[s.Name]; prev != nil {
					// Only drop a same-block overwrite when the variable is not
					// read on any other CFG edge.
					if totalReads[s.Name] == 0 || (totalReads[s.Name] == 1 && blockReads[s.Name]) {
						dead[prev] = true
					}
				}
				pending[s.Name] = s
			}
		}
	}
	if len(dead) == 0 {
		return
	}
	var compact func([]Stmt) []Stmt
	compact = func(list []Stmt) []Stmt {
		live := list[:0]
		for i := range list {
			s := &list[i]
			if dead[s] {
				o.stats.DeadStores++
				continue
			}
			s.Body = compact(s.Body)
			s.Else = compact(s.Else)
			for i := range s.Cases {
				s.Cases[i].Body = compact(s.Cases[i].Body)
			}
			live = append(live, *s)
		}
		return live
	}
	fn.Body = compact(fn.Body)
	fn.Defers = compact(fn.Defers)
}

func exprKey(e *Expr) string {
	if e == nil {
		return "<nil>"
	}
	var b strings.Builder
	var write func(*Expr)
	write = func(x *Expr) {
		if x == nil {
			b.WriteString("n;")
			return
		}
		fmt.Fprintf(&b, "%d:%s:%s;", x.Kind, x.Type, x.Value)
		for _, arg := range x.Args {
			write(arg)
		}
	}
	write(e)
	return b.String()
}

func (o *optimizer) cseExpr(e *Expr, blockID int, cse map[string]cseEntry, info *ssaInfo) *Expr {
	if e == nil || !isPureScalarExpr(e) || e.Kind == ExprVar || e.Kind == ExprLiteral {
		return e
	}
	key := exprKey(e)
	// Restrict reuse to the same basic block: a local declared in a branch is
	// dominated by that branch but is not lexically visible after it.
	if found, ok := cse[key]; ok && found.block == blockID && info.dominates(found.block, blockID) && o.single[found.name] {
		o.stats.CSEExpressions++
		return &Expr{Kind: ExprVar, Type: e.Type, Value: found.name, Position: e.Position}
	}
	for i := range e.Args {
		e.Args[i] = o.cseExpr(e.Args[i], blockID, cse, info)
	}
	return e
}

func (o *optimizer) branchToSelect(s *Stmt) bool {
	if s.Kind != StmtIf || s.Expr == nil || s.Expr.Type != TypeBool ||
		len(s.Body) != 1 || len(s.Else) != 1 {
		return false
	}
	then, otherwise := s.Body[0], s.Else[0]
	if then.Kind != StmtAssign || otherwise.Kind != StmtAssign || then.Name != otherwise.Name {
		return false
	}
	if then.Name == "" || then.Member != "" || then.Index != nil || then.Lvalue ||
		otherwise.Member != "" || otherwise.Index != nil || otherwise.Lvalue {
		return false
	}
	if !isPureScalarExpr(then.Expr) || !isPureScalarExpr(otherwise.Expr) {
		return false
	}
	*s = Stmt{
		Kind:     StmtAssign,
		Name:     then.Name,
		Type:     then.Type,
		Expr:     &Expr{Kind: ExprTernary, Type: then.Type, Args: []*Expr{s.Expr, then.Expr, otherwise.Expr}, Position: s.Position},
		Position: s.Position,
	}
	o.stats.BranchSelects++
	return true
}

// optConst is a folded scalar value. Keeping all scalar classes separate
// avoids accidental C conversion semantics creeping into the fold.
type optConstKind uint8

const (
	constNone optConstKind = iota
	constInt
	constUint
	constFloat
	constBool
	constString
)

type optConst struct {
	kind optConstKind
	i    int64
	u    uint64
	f    float64
	b    bool
	s    string
	typ  Type
}

func constOf(e *Expr) (optConst, bool) {
	if e == nil || e.Kind != ExprLiteral {
		return optConst{}, false
	}
	switch {
	case e.Type == TypeBool:
		if e.Value == "true" {
			return optConst{kind: constBool, b: true, typ: e.Type}, true
		}
		if e.Value == "false" {
			return optConst{kind: constBool, typ: e.Type}, true
		}
	case e.Type == TypeString:
		return optConst{kind: constString, s: e.Value, typ: e.Type}, true
	case e.Type.IsFloat():
		if e.Type == TypeF32 {
			// C float rounds every operation to float precision; folding in
			// float64 could change the result.
			return optConst{}, false
		}
		f, err := strconv.ParseFloat(e.Value, 64)
		if err == nil && !math.IsInf(f, 0) && !math.IsNaN(f) {
			return optConst{kind: constFloat, f: f, typ: e.Type}, true
		}
	case e.Type.IsInteger() && e.Type != TypeChar:
		if isUnsigned(e.Type) {
			u, err := strconv.ParseUint(e.Value, 0, 64)
			if err == nil {
				return optConst{kind: constUint, u: u, typ: e.Type}, true
			}
		} else {
			i, err := strconv.ParseInt(e.Value, 0, 64)
			if err == nil {
				return optConst{kind: constInt, i: i, typ: e.Type}, true
			}
		}
	}
	return optConst{}, false
}

func intBits(t Type) int {
	switch t {
	case TypeI8, TypeU8:
		return 8
	case TypeI16, TypeU16:
		return 16
	case TypeI64, TypeU64:
		return 64
	default:
		return 32
	}
}

func wrapInt(v int64, t Type) int64 {
	bits := intBits(t)
	if bits >= 64 {
		return v
	}
	mask := int64(1)<<uint(bits) - 1
	v &= mask
	if v&(1<<uint(bits-1)) != 0 {
		v |= ^mask
	}
	return v
}

func wrapUint(v uint64, t Type) uint64 {
	bits := intBits(t)
	if bits >= 64 {
		return v
	}
	return v & (uint64(1)<<uint(bits) - 1)
}

func intLiteral(v int64, typ Type, pos Position) *Expr {
	v = wrapInt(v, typ)
	if isUnsigned(typ) {
		return &Expr{Kind: ExprLiteral, Type: typ, Value: strconv.FormatUint(uint64(v), 10), Position: pos}
	}
	return &Expr{Kind: ExprLiteral, Type: typ, Value: strconv.FormatInt(v, 10), Position: pos}
}

func uintLiteral(v uint64, typ Type, pos Position) *Expr {
	return &Expr{Kind: ExprLiteral, Type: typ, Value: strconv.FormatUint(wrapUint(v, typ), 10), Position: pos}
}

func floatLiteral(v float64, typ Type, pos Position) *Expr {
	return &Expr{Kind: ExprLiteral, Type: typ, Value: strconv.FormatFloat(v, 'g', -1, 64), Position: pos}
}

func boolLiteral(v bool, pos Position) *Expr {
	value := "false"
	if v {
		value = "true"
	}
	return &Expr{Kind: ExprLiteral, Type: TypeBool, Value: value, Position: pos}
}

func stringLiteral(v string, pos Position) *Expr {
	return &Expr{Kind: ExprLiteral, Type: TypeString, Value: v, Position: pos}
}

func truthy(c optConst) (bool, bool) {
	switch c.kind {
	case constBool:
		return c.b, true
	case constInt:
		return c.i != 0, true
	case constUint:
		return c.u != 0, true
	case constFloat:
		return c.f != 0, true
	case constString:
		// A C string literal is always a non-NULL pointer.
		return true, true
	}
	return false, false
}

// expr optimizes one expression tree and returns the replacement. New literal
// nodes are allocated rather than mutating shared expressions in place.
func (o *optimizer) expr(e *Expr, env map[string]*Expr) *Expr {
	if e == nil {
		return nil
	}
	for i := range e.Args {
		e.Args[i] = o.expr(e.Args[i], env)
	}
	if e.Kind == ExprVar && env != nil {
		if value := env[e.Value]; value != nil {
			if _, ok := constOf(value); ok {
				o.stats.PropagatedVars++
				// Literals are immutable; sharing the node avoids an
				// allocation per use site.
				return value
			}
		}
	}
	var folded *Expr
	switch e.Kind {
	case ExprUnary:
		folded = foldUnary(e)
	case ExprBinary:
		folded = foldBinary(e)
	case ExprTernary:
		folded = foldTernary(e)
	}
	if folded != nil {
		o.stats.FoldedExprs++
		return folded
	}
	return e
}

func cloneLiteral(c optConst, pos Position) *Expr {
	out := &Expr{Kind: ExprLiteral, Type: c.typ, Value: c.s, Position: pos}
	switch c.kind {
	case constInt:
		out.Value = strconv.FormatInt(c.i, 10)
	case constUint:
		out.Value = strconv.FormatUint(c.u, 10)
	case constFloat:
		out.Value = strconv.FormatFloat(c.f, 'g', -1, 64)
	case constBool:
		if c.b {
			out.Value = "true"
		} else {
			out.Value = "false"
		}
	}
	return out
}

func foldUnary(e *Expr) *Expr {
	if len(e.Args) != 1 {
		return nil
	}
	c, ok := constOf(e.Args[0])
	if !ok {
		return nil
	}
	switch e.Value {
	case "not":
		if b, ok := truthy(c); ok {
			return boolLiteral(!b, e.Position)
		}
	case "+":
		if c.kind == constInt || c.kind == constUint || c.kind == constFloat {
			return cloneLiteral(c, e.Position)
		}
	case "-":
		switch c.kind {
		case constInt:
			return intLiteral(-c.i, e.Type, e.Position)
		case constUint:
			return uintLiteral(uint64(0)-c.u, e.Type, e.Position)
		case constFloat:
			return floatLiteral(-c.f, e.Type, e.Position)
		}
	case "bnot":
		switch c.kind {
		case constInt:
			return intLiteral(^c.i, e.Type, e.Position)
		case constUint:
			return uintLiteral(^c.u, e.Type, e.Position)
		}
	}
	return nil
}

func foldBinary(e *Expr) *Expr {
	if len(e.Args) != 2 {
		return nil
	}
	left, okLeft := constOf(e.Args[0])
	right, okRight := constOf(e.Args[1])
	if !okLeft || !okRight {
		return nil
	}
	// String concatenation is value concatenation: IR literal Values hold raw
	// (unescaped) contents, so joining them preserves the emitter's quoting.
	if e.Value == "+" && left.kind == constString && right.kind == constString {
		return stringLiteral(left.s+right.s, e.Position)
	}
	if e.Value == "and" || e.Value == "or" {
		if left.kind != constBool || right.kind != constBool {
			return nil
		}
		value := left.b && right.b
		if e.Value == "or" {
			value = left.b || right.b
		}
		return boolLiteral(value, e.Position)
	}
	if strings.EqualFold(e.Value, "**") {
		return nil
	}
	// Only fold operands of the same arithmetic class. Mixed signed/unsigned
	// C promotions and float-to-int narrowing are left to the emitter.
	if left.kind != right.kind {
		return nil
	}
	cmp := func() (bool, bool) {
		switch left.kind {
		case constInt:
			switch e.Value {
			case "is", "==":
				return left.i == right.i, true
			case "is not", "!=":
				return left.i != right.i, true
			case "<":
				return left.i < right.i, true
			case "<=":
				return left.i <= right.i, true
			case ">":
				return left.i > right.i, true
			case ">=":
				return left.i >= right.i, true
			}
		case constUint:
			switch e.Value {
			case "is", "==":
				return left.u == right.u, true
			case "is not", "!=":
				return left.u != right.u, true
			case "<":
				return left.u < right.u, true
			case "<=":
				return left.u <= right.u, true
			case ">":
				return left.u > right.u, true
			case ">=":
				return left.u >= right.u, true
			}
		case constFloat:
			switch e.Value {
			case "is", "==":
				return left.f == right.f, true
			case "is not", "!=":
				return left.f != right.f, true
			case "<":
				return left.f < right.f, true
			case "<=":
				return left.f <= right.f, true
			case ">":
				return left.f > right.f, true
			case ">=":
				return left.f >= right.f, true
			}
		case constBool:
			switch e.Value {
			case "is", "==":
				return left.b == right.b, true
			case "is not", "!=":
				return left.b != right.b, true
			}
		case constString:
			switch e.Value {
			case "is", "==":
				return left.s == right.s, true
			case "is not", "!=":
				return left.s != right.s, true
			}
		}
		return false, false
	}
	if value, ok := cmp(); ok {
		return boolLiteral(value, e.Position)
	}
	switch left.kind {
	case constInt:
		switch e.Value {
		case "+":
			return intLiteral(left.i+right.i, e.Type, e.Position)
		case "-":
			return intLiteral(left.i-right.i, e.Type, e.Position)
		case "*":
			return intLiteral(left.i*right.i, e.Type, e.Position)
		case "/":
			if right.i != 0 && !(left.i == math.MinInt64 && right.i == -1) {
				return intLiteral(left.i/right.i, e.Type, e.Position)
			}
		case "%":
			if right.i != 0 && !(left.i == math.MinInt64 && right.i == -1) {
				return intLiteral(left.i%right.i, e.Type, e.Position)
			}
		case "band":
			return intLiteral(left.i&right.i, e.Type, e.Position)
		case "bor":
			return intLiteral(left.i|right.i, e.Type, e.Position)
		case "bxor":
			return intLiteral(left.i^right.i, e.Type, e.Position)
		case "shl", "shr":
			if right.i >= 0 && right.i < int64(intBits(e.Type)) {
				if e.Value == "shl" {
					return intLiteral(left.i<<uint(right.i), e.Type, e.Position)
				}
				return intLiteral(left.i>>uint(right.i), e.Type, e.Position)
			}
		}
	case constUint:
		switch e.Value {
		case "+":
			return uintLiteral(left.u+right.u, e.Type, e.Position)
		case "-":
			return uintLiteral(left.u-right.u, e.Type, e.Position)
		case "*":
			return uintLiteral(left.u*right.u, e.Type, e.Position)
		case "/":
			if right.u != 0 {
				return uintLiteral(left.u/right.u, e.Type, e.Position)
			}
		case "%":
			if right.u != 0 {
				return uintLiteral(left.u%right.u, e.Type, e.Position)
			}
		case "band":
			return uintLiteral(left.u&right.u, e.Type, e.Position)
		case "bor":
			return uintLiteral(left.u|right.u, e.Type, e.Position)
		case "bxor":
			return uintLiteral(left.u^right.u, e.Type, e.Position)
		case "shl", "shr":
			if right.u < uint64(intBits(e.Type)) {
				if e.Value == "shl" {
					return uintLiteral(left.u<<right.u, e.Type, e.Position)
				}
				return uintLiteral(left.u>>right.u, e.Type, e.Position)
			}
		}
	case constFloat:
		switch e.Value {
		case "+":
			return floatLiteralSafely(left.f+right.f, e.Type, e.Position)
		case "-":
			return floatLiteralSafely(left.f-right.f, e.Type, e.Position)
		case "*":
			return floatLiteralSafely(left.f*right.f, e.Type, e.Position)
		case "/":
			if right.f != 0 {
				return floatLiteralSafely(left.f/right.f, e.Type, e.Position)
			}
		}
	}
	return nil
}

func floatLiteralSafely(v float64, typ Type, pos Position) *Expr {
	if math.IsInf(v, 0) || math.IsNaN(v) {
		return nil
	}
	return floatLiteral(v, typ, pos)
}

func foldTernary(e *Expr) *Expr {
	if len(e.Args) != 3 {
		return nil
	}
	c, ok := constOf(e.Args[0])
	if !ok || c.kind != constBool {
		return nil
	}
	if c.b {
		return e.Args[1]
	}
	return e.Args[2]
}

// isPureScalarExpr reports whether an expression can be computed away without
// changing observable behaviour. Containers, calls, indexing and allocation
// are all excluded: they can trap, allocate, or run user code.
func isPureScalarExpr(e *Expr) bool {
	if e == nil {
		return false
	}
	switch e.Kind {
	case ExprLiteral, ExprVar:
		return true
	case ExprUnary:
		return len(e.Args) == 1 && isPureScalarExpr(e.Args[0])
	case ExprBinary:
		return len(e.Args) == 2 && isPureScalarExpr(e.Args[0]) && isPureScalarExpr(e.Args[1])
	case ExprTernary:
		return len(e.Args) == 3 && isPureScalarExpr(e.Args[0]) &&
			isPureScalarExpr(e.Args[1]) && isPureScalarExpr(e.Args[2])
	default:
		return false
	}
}

// stmts optimizes a statement list in place and returns its live prefix.
// Nested scopes share one environment with an undo log, so no environment
// maps are copied per block.
func (o *optimizer) stmts(list []Stmt, env map[string]*Expr) []Stmt {
	mark := len(o.undo)
	live := list[:0]
	for i := range list {
		s := &list[i]
		s.Expr = o.expr(s.Expr, env)
		s.Index = o.expr(s.Index, env)
		s.Base = o.expr(s.Base, env)
		s.End = o.expr(s.End, env)
		for j := range s.Results {
			s.Results[j] = o.expr(s.Results[j], env)
		}
		for j := range s.Cases {
			for k := range s.Cases[j].Values {
				s.Cases[j].Values[k] = o.expr(s.Cases[j].Values[k], env)
			}
		}

		switch s.Kind {
		case StmtDecl:
			if o.single[s.Name] && s.Expr != nil {
				if _, ok := constOf(s.Expr); ok {
					o.bind(env, s.Name, s.Expr)
				} else {
					o.unbind(env, s.Name)
				}
			} else {
				o.unbind(env, s.Name)
			}
		case StmtAssign:
			if s.Name != "" && s.Member == "" && s.Index == nil && !s.Lvalue {
				o.unbind(env, s.Name)
			}
		case StmtTupleAssign:
			for _, name := range s.Targets {
				o.unbind(env, name)
			}
		case StmtBlock:
			s.Body = o.stmts(s.Body, env)
		case StmtIf:
			if c, ok := constOf(s.Expr); ok && c.kind == constBool {
				branch := s.Else
				if c.b {
					branch = s.Body
				}
				o.stats.FoldedBranches++
				o.stats.RemovedStmts++
				if len(branch) == 0 {
					continue
				}
				// Keep an explicit scope: branch locals may shadow names in
				// the surrounding C function.
				block := Stmt{Kind: StmtBlock, Body: branch, Position: s.Position}
				block.Body = o.stmts(block.Body, env)
				live = append(live, block)
				continue
			}
			s.Body = o.stmts(s.Body, env)
			s.Else = o.stmts(s.Else, env)
		case StmtWhile:
			if c, ok := constOf(s.Expr); ok && c.kind == constBool && !c.b {
				o.stats.RemovedStmts++
				continue
			}
			s.Body = o.stmts(s.Body, env)
		case StmtForRange, StmtForIn, StmtForInDict, StmtDefer:
			s.Body = o.stmts(s.Body, env)
		case StmtSwitch:
			for i := range s.Cases {
				s.Cases[i].Body = o.stmts(s.Cases[i].Body, env)
			}
		}

		if s.Kind == StmtExpr && isPureScalarExpr(s.Expr) {
			o.stats.RemovedStmts++
			continue
		}
		live = append(live, *s)
	}
	o.restore(mark)
	return live
}
