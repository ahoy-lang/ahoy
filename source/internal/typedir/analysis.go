package typedir

import (
	"sort"
	"strings"
)

// programAnalysis is the single whole-IR traversal used to prepare the C11
// emitter. Keeping these queries together avoids walking every function body
// once for each runtime support category (arrays, views, dicts, function
// values, jobs, and spawned tasks).
type programAnalysis struct {
	arrays     []Type
	views      []Type
	dicts      []Type
	funcTypes  []Type
	spawnCalls []*Expr
	needJobs   bool
	nodes      int
	seenArrays map[Type]bool
	seenViews  map[Type]bool
	seenDicts  map[Type]bool
	seenFuncs  map[Type]bool
}

func analyzeProgram(program *Program) *programAnalysis {
	a := &programAnalysis{
		seenArrays: map[Type]bool{},
		seenViews:  map[Type]bool{},
		seenDicts:  map[Type]bool{},
		seenFuncs:  map[Type]bool{},
	}
	for _, def := range program.Structs {
		for _, field := range def.Fields {
			a.addType(field.Type)
			a.addExpr(field.Default)
		}
	}
	for _, def := range program.CStructs {
		for _, field := range def.Fields {
			a.addType(field.Type)
			a.addExpr(field.Default)
		}
	}
	for _, def := range program.Sums {
		for _, variant := range def.Variants {
			for _, field := range variant.Fields {
				a.addType(field.Type)
				a.addExpr(field.Default)
			}
		}
	}
	for _, fn := range program.Functions {
		a.addType(fn.Result)
		for _, param := range fn.Params {
			a.addType(param.Type)
			a.addExpr(param.Default)
		}
		a.addStmts(fn.Body)
		a.addStmts(fn.Defers)
	}
	for _, global := range program.Globals {
		a.addType(global.Type)
		a.addExpr(global.Init)
	}
	for _, static := range program.Statics {
		a.addType(static.Type)
		a.addExpr(static.Init)
	}
	for _, lambda := range program.Lambdas {
		a.addType(lambda.Result)
		for _, param := range lambda.Params {
			a.addType(param.Type)
			a.addExpr(param.Default)
		}
		a.addExpr(lambda.Body)
	}
	for _, sw := range program.SwitchExprs {
		a.addType(sw.Result)
		a.addType(sw.ParamType)
		for _, captured := range sw.Captured {
			a.addType(captured.Type)
			a.addExpr(captured.Default)
		}
		for _, arm := range sw.Cases {
			for _, value := range arm.Values {
				a.addExpr(value)
			}
			a.addExpr(arm.Body)
		}
	}

	a.arrays = sortedTypeSet(a.seenArrays)
	a.views = sortedTypeSet(a.seenViews)
	a.dicts = sortedTypeSet(a.seenDicts)
	a.funcTypes = sortedTypeSet(a.seenFuncs)
	return a
}

func sortedTypeSet(set map[Type]bool) []Type {
	out := make([]Type, 0, len(set))
	for typ := range set {
		out = append(out, typ)
	}
	sort.Slice(out, func(i, j int) bool { return string(out[i]) < string(out[j]) })
	return out
}

// addType records support types and recursively visits compound types. A
// container or function signature can introduce another support type even when
// no expression in the body explicitly mentions it.
func (a *programAnalysis) addType(typ Type) {
	switch {
	case typ.IsArray():
		if !a.seenArrays[typ] {
			a.seenArrays[typ] = true
			a.addType(typ.Element())
		}
	case typ.IsBuffer():
		a.addType(ArrayType(typ.Element()))
	case typ.IsView():
		if !a.seenViews[typ] {
			a.seenViews[typ] = true
			a.addType(typ.Element())
		}
	case typ.IsDict():
		if !a.seenDicts[typ] {
			a.seenDicts[typ] = true
			key, value := typ.DictParts()
			a.addType(key)
			a.addType(value)
		}
	case typ.IsFunc():
		if !a.seenFuncs[typ] {
			a.seenFuncs[typ] = true
			params, result := typ.FuncParts()
			for _, param := range params {
				a.addType(param)
			}
			a.addType(result)
		}
	case typ.IsTuple():
		for _, part := range typ.TupleParts() {
			a.addType(part)
		}
	case typ.IsPtr():
		a.addType(typ.PtrElem())
	}
}

func (a *programAnalysis) addExpr(expr *Expr) {
	if expr == nil {
		return
	}
	a.nodes++
	a.addType(expr.Type)
	if strings.HasPrefix(expr.Value, "ahoy_jobs_") || expr.Value == "jobs" {
		a.needJobs = true
	}
	if expr.Kind == ExprSpawn && len(expr.Args) == 1 && expr.Args[0] != nil && expr.Args[0].Kind == ExprCall {
		a.spawnCalls = append(a.spawnCalls, expr.Args[0])
	}
	for _, arg := range expr.Args {
		a.addExpr(arg)
	}
}

func (a *programAnalysis) addStmts(stmts []Stmt) {
	for i := range stmts {
		a.addStmt(&stmts[i])
	}
}

func (a *programAnalysis) addStmt(stmt *Stmt) {
	a.nodes++
	a.addType(stmt.Type)
	a.addType(stmt.BaseType)
	a.addExpr(stmt.Expr)
	a.addExpr(stmt.Index)
	a.addExpr(stmt.Base)
	a.addExpr(stmt.End)
	for _, result := range stmt.Results {
		a.addExpr(result)
	}
	a.addStmts(stmt.Body)
	a.addStmts(stmt.Else)
	for _, arm := range stmt.Cases {
		for _, value := range arm.Values {
			a.addExpr(value)
		}
		a.addStmts(arm.Body)
	}
}
