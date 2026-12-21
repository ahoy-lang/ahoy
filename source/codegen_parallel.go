package main

// Parallel codegen for top-level functions.
//
// The pre-passes are complete before this runs: signatures, C header types,
// call usage, spawn facts, globals and type declarations are all in the
// generator. Function bodies are independent text generators, but they share
// a large set of caches/sets. Each worker gets a snapshot copy of that state
// (mutable maps are copied, large read-only maps are shared) and generates
// whole file groups. The master consumes groups in original AST order and
// appends each function's captured fragments, so declaration order in the
// generated C stays deterministic.
//
// Enabled by default once a program has enough functions to amortize the
// snapshot; AHOY_NO_PARALLEL_CODEGEN=1 forces the sequential path, and
// AHOY_CODEGEN_WORKERS overrides the worker count for experiments.

import (
	"fmt"
	"os"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"ahoy"
)

type funcCode struct {
	body       string
	forward    string
	retStructs string
	funcDecls  string
	destroy    string
	closure    string
	contract   string
	constants  string
	enums      string
	structs    string
	externs    string
}

type funcGroup struct {
	fns []*ahoy.ASTNode
	ch  chan map[*ahoy.ASTNode]*funcCode
}

func parallelCodegenEnabled() bool {
	if os.Getenv("AHOY_NO_PARALLEL_CODEGEN") == "1" {
		return false
	}
	if v := os.Getenv("AHOY_PARALLEL_CODEGEN"); v == "0" {
		return false
	}
	return true
}

func atoiPositive(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return 0
	}
	return n
}

func countASTNodes(n *ahoy.ASTNode) int {
	if n == nil {
		return 0
	}
	count := 1
	for _, c := range n.Children {
		count += countASTNodes(c)
	}
	return count
}

// cloneCodeGenerator snapshots src for one worker. Pointers to immutable
// structs (AST nodes, header metadata, StructInfo) are shared; maps and
// slices are copied because generation mutates them.
func cloneCodeGenerator(src *CodeGenerator) *CodeGenerator {
	dst := &CodeGenerator{}
	dv := reflect.ValueOf(dst).Elem()
	sv := reflect.ValueOf(src).Elem()
	for i := 0; i < dv.NumField(); i++ {
		if sv.Type().Field(i).Name == "parsedCHeadersMu" {
			continue
		}
		setGeneratorField(dv.Field(i), readableGeneratorField(sv.Field(i)))
	}
	dst.output = newCodeBuilder(64 * 1024)
	dst.fileFuncDecls = make(map[string]*strings.Builder)
	dst.parsedCHeadersMu = sync.Mutex{}
	dst.parallelCapture = true
	resetCaptureBuilders(dst)

	// Mutable during body generation.
	dst.includes = copyMap(src.includes)
	dst.orderedIncludes = append([]string(nil), src.orderedIncludes...)
	// Signatures/userFunctions are fully populated by the pre-passes and are
	// read-only during body generation (the corresponding writes are skipped
	// when parallelCapture is set), so workers share them.
	dst.userFunctions = src.userFunctions
	dst.calledFunctions = src.calledFunctions
	dst.functionReturnTypes = src.functionReturnTypes
	dst.functionParamTypes = src.functionParamTypes
	dst.functionParamNames = src.functionParamNames
	dst.functionParamDefaults = src.functionParamDefaults
	dst.arrayMethods = copyMap(src.arrayMethods)
	dst.stringMethods = copyMap(src.stringMethods)
	dst.dictMethods = copyMap(src.dictMethods)
	dst.mathBuiltins = copyMap(src.mathBuiltins)
	dst.fsBuiltins = copyMap(src.fsBuiltins)
	dst.sbBuiltins = copyMap(src.sbBuiltins)
	dst.concurrencyBuiltins = copyMap(src.concurrencyBuiltins)
	dst.funcSpawns = copyMap(src.funcSpawns)
	dst.spawnScopes = copyMap(src.spawnScopes)
	dst.spawnArgRoots = copyMapNodeSlice(src.spawnArgRoots)
	dst.spawnArgShared = copyMapNodeBoolSlice(src.spawnArgShared)
	dst.spawnArgWrites = copyMapNodeBoolSlice(src.spawnArgWrites)
	dst.spawnArgLate = copyMapNodeBoolSlice(src.spawnArgLate)
	dst.spawnHandleVars = copyMapNodeString(src.spawnHandleVars)
	dst.autoJoinBefore = copyMapNodeBool(src.autoJoinBefore)
	dst.autoJoinRoots = copyMapNodeSlice(src.autoJoinRoots)
	dst.jobResultTypes = copyMap(src.jobResultTypes)
	dst.jobTaskFunctions = copyMap(src.jobTaskFunctions)
	dst.jsonVariables = copyMap(src.jsonVariables)
	dst.jsonStructs = copyMap(src.jsonStructs)
	dst.globalConstantGetters = copyMap(src.globalConstantGetters)
	dst.globalConstantGetterOrder = append([]string(nil), src.globalConstantGetterOrder...)
	dst.constantValues = copyMap(src.constantValues)
	dst.poolSuffixes = append([]string(nil), src.poolSuffixes...)
	dst.funcRefThunks = copyMap(src.funcRefThunks)
	dst.rawFnAdapters = copyMap(src.rawFnAdapters)
	dst.closureCaptures = copyMap(src.closureCaptures)
	dst.lambdaValues = copyMap(src.lambdaValues)
	dst.valueBindings = copyMap(src.valueBindings)
	dst.callAliasCache = copyMap(src.callAliasCache)
	dst.funcOwnedStringCache = copyMap(src.funcOwnedStringCache)
	dst.funcOwnedStringBusy = copyMap(src.funcOwnedStringBusy)
	dst.funcReturnsOwnedStrings = copyMap(src.funcReturnsOwnedStrings)
	dst.generatedTypes = copyMap(src.generatedTypes)
	dst.sumStructs = copyMap(src.sumStructs)
	dst.sumDestroyGenerated = copyMap(src.sumDestroyGenerated)
	dst.structDestroyGenerated = copyMap(src.structDestroyGenerated)
	dst.contractGenerated = copyMapMapBool(src.contractGenerated)
	dst.soaDestroyed = copyMap(src.soaDestroyed)
	dst.structs = copyMap(src.structs)
	dst.parsedCHeaders = copyMap(src.parsedCHeaders)
	dst.escapedFiles = copyMap(src.escapedFiles)

	// Per-function state is rebuilt by generateFunction. `variables` is
	// function-local too: workers assign into it while generating bodies
	// (functionValueType reads it), so sharing the parent map is a data race.
	dst.variables = copyMap(src.variables)
	dst.functionVars = nil
	dst.dictSourcedVars = nil
	dst.dictSourcedKeys = nil
	dst.dictLoopValueExpr = nil
	dst.nestedScopeVars = nil
	dst.varDeclIndent = nil
	dst.arrayElementTypes = nil
	dst.array2DElementTypes = nil
	dst.declaredFunctionVars = nil
	dst.scopeDeclared = nil
	dst.deferredStatements = nil
	dst.heapAllocatedVars = nil
	dst.heapArrayOwnsStrings = nil
	dst.heapVarScopes = nil
	dst.heapVarTypes = nil
	dst.scopeAllocations = nil
	dst.varAllocClass = nil
	dst.escapingVars = nil
	dst.storedVars = nil
	dst.deferredUsers = nil
	dst.aliasEdges = nil
	dst.manuallyFreedVars = nil
	dst.autoFreedVars = nil
	dst.functionParameters = nil
	dst.ownedStructDecls = nil
	dst.ownedStructVars = nil
	dst.ownedStructFields = nil
	dst.pendingOwnedLiteralFields = nil
	dst.loopScopeStack = nil
	dst.loopEndLabels = nil
	dst.switchCaseDepths = nil
	dst.goOwnerScopes = nil
	dst.currentGoHandles = nil
	return dst
}

func copyMap[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return nil
	}
	out := make(map[K]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func copyMapSlice[K comparable, V any](m map[K][]V) map[K][]V {
	if m == nil {
		return nil
	}
	out := make(map[K][]V, len(m))
	for k, v := range m {
		out[k] = append([]V(nil), v...)
	}
	return out
}

func copyMapNode[V any](m map[*ahoy.ASTNode]V) map[*ahoy.ASTNode]V {
	if m == nil {
		return nil
	}
	out := make(map[*ahoy.ASTNode]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func copyMapNodeSlice[V any](m map[*ahoy.ASTNode][]V) map[*ahoy.ASTNode][]V {
	if m == nil {
		return nil
	}
	out := make(map[*ahoy.ASTNode][]V, len(m))
	for k, v := range m {
		out[k] = append([]V(nil), v...)
	}
	return out
}

func copyMapNodeBoolSlice(m map[*ahoy.ASTNode][]bool) map[*ahoy.ASTNode][]bool {
	return copyMapNodeSlice(m)
}

func copyMapNodeString(m map[*ahoy.ASTNode]string) map[*ahoy.ASTNode]string {
	return copyMapNode(m)
}

func copyMapNodeBool(m map[*ahoy.ASTNode]bool) map[*ahoy.ASTNode]bool {
	return copyMapNode(m)
}

func copyMapMapBool(m map[string]map[string]bool) map[string]map[string]bool {
	if m == nil {
		return nil
	}
	out := make(map[string]map[string]bool, len(m))
	for k, v := range m {
		inner := make(map[string]bool, len(v))
		for ik, iv := range v {
			inner[ik] = iv
		}
		out[k] = inner
	}
	return out
}

func setGeneratorField(f, v reflect.Value) {
	if !f.CanAddr() {
		return
	}
	reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem().Set(v)
}

func readableGeneratorField(v reflect.Value) reflect.Value {
	if !v.CanAddr() {
		return v
	}
	return reflect.NewAt(v.Type(), unsafe.Pointer(v.UnsafeAddr())).Elem()
}

func deepCopyValue(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Map:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		for _, k := range v.MapKeys() {
			out.SetMapIndex(k, deepCopyValue(v.MapIndex(k)))
		}
		return out
	case reflect.Slice:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		reflect.Copy(out, v)
		for i := 0; i < v.Len(); i++ {
			ev := v.Index(i)
			if ev.Kind() == reflect.Map || ev.Kind() == reflect.Slice || ev.Kind() == reflect.Interface {
				out.Index(i).Set(deepCopyValue(ev))
			}
		}
		return out
	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Type()).Elem()
		out.Set(deepCopyValue(v.Elem()))
		return out
	default:
		return v
	}
}

func resetCaptureBuilders(gen *CodeGenerator) {
	gen.funcForwardDecls = strings.Builder{}
	gen.funcReturnStructs = strings.Builder{}
	gen.funcDecls = strings.Builder{}
	gen.destroyDecls = strings.Builder{}
	gen.closureDecls = strings.Builder{}
	gen.contractImplDecls = strings.Builder{}
	gen.constantDecls = strings.Builder{}
	gen.enumDecls = strings.Builder{}
	gen.structDecls = strings.Builder{}
	gen.globalExterns = strings.Builder{}
	gen.header = strings.Builder{}
}

func (gen *CodeGenerator) takeFuncCapture(file string) *funcCode {
	c := &funcCode{
		forward:    gen.funcForwardDecls.String(),
		retStructs: gen.funcReturnStructs.String(),
		funcDecls:  gen.funcDecls.String(),
		destroy:    gen.destroyDecls.String(),
		closure:    gen.closureDecls.String(),
		contract:   gen.contractImplDecls.String(),
		constants:  gen.constantDecls.String(),
		enums:      gen.enumDecls.String(),
		structs:    gen.structDecls.String(),
		externs:    gen.globalExterns.String(),
	}
	if b := gen.fileFuncDecls[file]; b != nil {
		c.body = b.String()
	}
	gen.fileFuncDecls = make(map[string]*strings.Builder)
	resetCaptureBuilders(gen)
	return c
}

// generateProgramParallel mirrors the NODE_PROGRAM loop in
// generateNodeInternal, but top-level functions are delegated to workers.
func generateProgramParallel(gen *CodeGenerator, ast *ahoy.ASTNode) {
	workers := runtime.GOMAXPROCS(0)
	// Cloning the pre-pass state grows linearly with workers; measured
	// 8–12 workers are the sweet spot for the Bell editor on a 12-core CPU.
	if workers > 8 {
		workers = 8
	}
	if v := os.Getenv("AHOY_CODEGEN_WORKERS"); v != "" {
		if n := atoiPositive(v); n > 0 {
			workers = n
		}
	}
	if ast == nil || ast.Type != ahoy.NODE_PROGRAM || workers < 2 {
		gen.generateNode(ast)
		return
	}

	var groups []*funcGroup
	groupOf := make(map[*ahoy.ASTNode]int)
	for _, child := range ast.Children {
		if child == nil {
			continue
		}
		if child.Type != ahoy.NODE_FUNCTION {
			continue
		}
		if len(groups) == 0 || groups[len(groups)-1].fns[len(groups[len(groups)-1].fns)-1].File != child.File {
			g := &funcGroup{ch: make(chan map[*ahoy.ASTNode]*funcCode, 1)}
			groups = append(groups, g)
		}
		g := groups[len(groups)-1]
		g.fns = append(g.fns, child)
		groupOf[child] = len(groups) - 1
	}
	if len(groups) == 0 {
		gen.generateNode(ast)
		return
	}
	totalFns := 0
	for _, g := range groups {
		totalFns += len(g.fns)
	}
	// Cloning pre-pass state costs a few milliseconds. Small programs are
	// faster sequentially, so only parallelize when there is enough work.
	if len(groups) < 4 || totalFns < 100 {
		gen.generateNode(ast)
		return
	}

	// Generate every non-function top-level node first. Import statements in
	// particular populate cFunctionNames/cNamespaces, includes and C type
	// maps that function bodies read; cloning before they run left workers
	// with PascalCase C names instead of the snake_case aliases.
	globalsEmitted := false
	emitGlobals := func() {
		if !globalsEmitted && len(gen.pendingGlobals) > 0 && !gen.hasMainFunc {
			globalsEmitted = true
			gen.emitGlobalInits()
		}
	}
	for _, child := range ast.Children {
		if child == nil {
			continue
		}
		if child.File != "" {
			gen.currentFile = child.File
		}
		if child.Type == ahoy.NODE_FUNCTION {
			continue
		}
		if child.Type == ahoy.NODE_VARIABLE_DECLARATION && gen.promotedGlobals[child.Value] {
			continue
		}
		emitGlobals()
		gen.generateNodeInternal(child, true)
	}
	emitGlobals()

	// Snapshot before the master starts generating non-function nodes, so
	// workers see the complete pre-pass state and never read a mutating map.
	tClone := time.Now()
	clones := make([]*CodeGenerator, workers)
	for i := range clones {
		clones[i] = cloneCodeGenerator(gen)
		clones[i].varCounter = gen.varCounter + i*10_000_000
	}
	if os.Getenv("AHOY_CODEGEN_TRACE") != "" {
		fmt.Fprintf(os.Stderr, "parallel clone %v (%d workers)\n", time.Since(tClone), workers)
	}
	tWorkers := time.Now()

	// Longest-processing-time-first assignment: groups are contiguous file
	// runs, and main.ahoy/inspector.ahoy dominate. Round-robin can put both
	// giant groups on one worker; greedy load balancing keeps the tail short.
	weights := make([]int, len(groups))
	for gi, g := range groups {
		for _, fn := range g.fns {
			weights[gi] += countASTNodes(fn)
		}
	}
	order := make([]int, len(groups))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool { return weights[order[i]] > weights[order[j]] })
	assign := make([]int, len(groups))
	loads := make([]int, workers)
	for _, gi := range order {
		best := 0
		for w := 1; w < workers; w++ {
			if loads[w] < loads[best] {
				best = w
			}
		}
		assign[gi] = best
		loads[best] += weights[gi]
	}

	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func(id int, worker *CodeGenerator) {
			defer wg.Done()
			for gi := 0; gi < len(groups); gi++ {
				if assign[gi] != id {
					continue
				}
				g := groups[gi]
				out := make(map[*ahoy.ASTNode]*funcCode, len(g.fns))
				for _, fn := range g.fns {
					if fn.File != "" {
						worker.currentFile = fn.File
					} else {
						worker.currentFile = ""
					}
					worker.currentFunction = ""
					worker.currentAhoyFunction = ""
					worker.fileFuncDecls = make(map[string]*strings.Builder)
					resetCaptureBuilders(worker)
					worker.generateFunction(fn)
					out[fn] = worker.takeFuncCapture(worker.currentFile)
				}
				g.ch <- out
			}
		}(w, clones[w])
	}

	consumed := make([]bool, len(groups))
	captures := make(map[*ahoy.ASTNode]*funcCode)
	gen.parallelEmittedRefThunks = make(map[string]bool)
	for _, child := range ast.Children {
		if child == nil || child.Type != ahoy.NODE_FUNCTION {
			continue
		}
		if child.File != "" {
			gen.currentFile = child.File
		}
		gi := groupOf[child]
		if !consumed[gi] {
			captures = <-groups[gi].ch
			consumed[gi] = true
		}
		if c := captures[child]; c != nil {
			appendFuncCapture(gen, c)
		}
	}

	wg.Wait()
	if os.Getenv("AHOY_CODEGEN_TRACE") != "" {
		fmt.Fprintf(os.Stderr, "parallel workers %v\n", time.Since(tWorkers))
	}
	tMerge := time.Now()
	for _, worker := range clones {
		mergeWorkerEffects(gen, worker)
	}
	if os.Getenv("AHOY_CODEGEN_TRACE") != "" {
		fmt.Fprintf(os.Stderr, "parallel merge %v\n", time.Since(tMerge))
	}
}

func appendFuncCapture(gen *CodeGenerator, c *funcCode) {
	if gen.fileFuncDecls == nil {
		gen.fileFuncDecls = make(map[string]*strings.Builder)
	}
	if c.body != "" {
		b := gen.fileFuncDecls[gen.currentFile]
		if b == nil {
			b = newCodeBuilder(sourceBuilderCapacity(gen.currentFile))
			gen.fileFuncDecls[gen.currentFile] = b
		}
		b.WriteString(c.body)
	}
	gen.funcForwardDecls.WriteString(c.forward)
	gen.funcReturnStructs.WriteString(c.retStructs)
	gen.funcDecls.WriteString(c.funcDecls)
	gen.destroyDecls.WriteString(c.destroy)
	if c.closure != "" {
		// Every worker can emit the same &func reference thunk. Those are
		// static definitions in the shared header, so keep the first copy.
		if gen.parallelEmittedRefThunks == nil {
			gen.parallelEmittedRefThunks = make(map[string]bool)
		}
		trailingNL := strings.HasSuffix(c.closure, "\n")
		lines := strings.Split(strings.TrimSuffix(c.closure, "\n"), "\n")
		for i, line := range lines {
			if strings.HasPrefix(line, "static void __ahoy_ref_") || strings.Contains(line, "__ahoy_rawfn_") {
				name := line
				if j := strings.IndexByte(name, '('); j > 0 {
					name = name[:j]
				}
				if gen.parallelEmittedRefThunks[name] {
					continue
				}
				gen.parallelEmittedRefThunks[name] = true
			}
			if i > 0 {
				gen.closureDecls.WriteString("\n")
			}
			gen.closureDecls.WriteString(line)
		}
		if trailingNL {
			gen.closureDecls.WriteString("\n")
		}
	}
	gen.contractImplDecls.WriteString(c.contract)
	gen.constantDecls.WriteString(c.constants)
	gen.enumDecls.WriteString(c.enums)
	gen.structDecls.WriteString(c.structs)
	gen.globalExterns.WriteString(c.externs)
}

var mergeMapFields = []string{
	"includes",
	"arrayMethods", "stringMethods", "dictMethods", "mathBuiltins",
	"fsBuiltins", "sbBuiltins", "concurrencyBuiltins", "funcSpawns", "jobTaskFunctions",
	"sumStructs", "sumDestroyGenerated", "structDestroyGenerated",
	"generatedTypes", "calledFunctions", "userFunctions", "funcRefThunks", "rawFnAdapters",
	"contractGenerated", "globalConstantGetters", "sumVariants", "structs",
	"jsonVariables", "jsonStructs", "soaDestroyed",
}

var mergeBoolFields = []string{
	"arrayImpls", "useJSON", "useJobs", "useSpawn", "topLevelSpawn",
	"hasError", "hasMainFunc", "hasUntypedParams", "randHelperEmitted", "useSoa", "rawFnBoxEmitted",
}

var mergeIntFields = []string{"varCounter", "maxMarkDepth"}

func mergeWorkerEffects(dst, src *CodeGenerator) {
	dv := reflect.ValueOf(dst).Elem()
	sv := reflect.ValueOf(src).Elem()
	for _, name := range mergeMapFields {
		mergeMapValue(readableGeneratorField(dv.FieldByName(name)), readableGeneratorField(sv.FieldByName(name)))
	}
	for _, name := range mergeBoolFields {
		df := readableGeneratorField(dv.FieldByName(name))
		sf := readableGeneratorField(sv.FieldByName(name))
		if sf.IsValid() && sf.Kind() == reflect.Bool && sf.Bool() {
			df.SetBool(true)
		}
	}
	for _, name := range mergeIntFields {
		df := readableGeneratorField(dv.FieldByName(name))
		sf := readableGeneratorField(sv.FieldByName(name))
		if sf.IsValid() && df.IsValid() && sf.Int() > df.Int() {
			df.SetInt(sf.Int())
		}
	}
	mergeStringSlice(readableGeneratorField(dv.FieldByName("poolSuffixes")), readableGeneratorField(sv.FieldByName("poolSuffixes")))
	mergeStringSlice(readableGeneratorField(dv.FieldByName("globalConstantGetterOrder")), readableGeneratorField(sv.FieldByName("globalConstantGetterOrder")))
	mergeStringSlice(readableGeneratorField(dv.FieldByName("orderedIncludes")), readableGeneratorField(sv.FieldByName("orderedIncludes")))
}

func mergeMapValue(dst, src reflect.Value) {
	if !dst.IsValid() || !src.IsValid() || dst.Kind() != reflect.Map || src.Kind() != reflect.Map || src.IsNil() {
		return
	}
	for _, k := range src.MapKeys() {
		sv := src.MapIndex(k)
		dv := dst.MapIndex(k)
		if !dv.IsValid() {
			dst.SetMapIndex(k, deepCopyValue(sv))
			continue
		}
		if dv.Kind() == reflect.Map && sv.Kind() == reflect.Map {
			mergeMapValue(dv, sv)
			continue
		}
		if dv.Kind() == reflect.Slice && sv.Kind() == reflect.Slice {
			dst.SetMapIndex(k, mergeSliceUnique(dv, sv))
		}
	}
}

func mergeSliceUnique(a, b reflect.Value) reflect.Value {
	if b.Len() == 0 {
		return a
	}
	seen := make(map[interface{}]bool, a.Len())
	for i := 0; i < a.Len(); i++ {
		seen[a.Index(i).Interface()] = true
	}
	out := reflect.MakeSlice(a.Type(), a.Len(), a.Len()+b.Len())
	reflect.Copy(out, a)
	for i := 0; i < b.Len(); i++ {
		v := b.Index(i)
		if !seen[v.Interface()] {
			seen[v.Interface()] = true
			out = reflect.Append(out, v)
		}
	}
	return out
}

func mergeStringSlice(dst, src reflect.Value) {
	if !dst.IsValid() || !src.IsValid() {
		return
	}
	dst.Set(mergeSliceUnique(dst, src))
}
