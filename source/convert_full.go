package main

// -from-c full mode (Phase 2/3 of docs/C_TO_AHOY_CONVERTER_PLAN.md):
// clang AST JSON -> .ahoy source with runnable bodies. Arena handling is
// the plan §7 contract: preserve malloc/free spellings by default; owned
// rewrites provably-contained strdup locals to .dupe() (autofreed);
// frame rewrites provably-contained loop-local malloc/calloc to a
// private arena (arena_new + defer arena_destroy + mark/rewind per loop).
// Every rewrite is recorded in the JSON report; anything unprovable
// stays preserved. Unknown constructs become ? TODO comments + report
// entries (strict mode fails on them, via the shared tail in runFromC).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"ahoy"
)

// ---------- clang AST types (only fields we consume) ----------

type clangQualType struct {
	QualType  string `json:"qualType"`
	Desugared string `json:"desugaredQualType"`
}

type clangLoc struct {
	File         string    `json:"file"`
	Line         int       `json:"line"`
	Col          int       `json:"col"`
	Offset       int       `json:"offset"`
	ExpansionLoc *clangLoc `json:"expansionLoc"`
}

func locFileOf(l *clangLoc) string {
	if l == nil {
		return ""
	}
	return l.file()
}

func (l *clangLoc) file() string {
	if l == nil {
		return ""
	}
	if l.ExpansionLoc != nil && l.ExpansionLoc.File != "" {
		return l.ExpansionLoc.File
	}
	return l.File
}

type clangRange struct {
	Begin *clangLoc `json:"begin"`
	End   *clangLoc `json:"end"`
}

type clangRef struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type clangNode struct {
	ID   string         `json:"id"`
	Kind string         `json:"kind"`
	Name string         `json:"name"`
	Type *clangQualType `json:"type"`

	Loc   *clangLoc    `json:"loc"`
	Range *clangRange  `json:"range"`
	Inner []*clangNode `json:"inner"`

	// Clang sometimes puts InitListExpr elements here instead of
	// `inner` (partial lists): a leading ImplicitValueInitExpr filler
	// followed by the explicit element expressions.
	ArrayFiller []*clangNode `json:"array_filler"`

	Opcode    string          `json:"opcode"`
	Value     json.RawMessage `json:"value"`
	IsPostfix bool            `json:"isPostfix"`
	CastKind  string          `json:"castKind"`
	ArgType   *clangQualType  `json:"argType"`

	IsImplicit   bool      `json:"isImplicit"`
	Referenced   *clangRef `json:"referencedDecl"`
	Decl         *clangRef `json:"decl"`
	StorageClass string    `json:"storageClass"`
	IsStatic     bool      `json:"isStatic"`
	IsExtern     bool      `json:"isExtern"`
	BitWidth     *int      `json:"bitWidth"`
	IsBitfield   bool      `json:"isBitfield"`
	TagUsed      string    `json:"tagUsed"`

	DeclID        string `json:"declId"`
	TargetLabelID string `json:"targetLabelDeclId"`
}

func (n *clangNode) qualType() string {
	if n == nil || n.Type == nil {
		return ""
	}
	if n.Type.Desugared != "" && isFunctionTypeStr(n.Type.QualType) {
		return n.Type.Desugared
	}
	return n.Type.QualType
}

func isFunctionTypeStr(s string) bool { return strings.Contains(s, " (") }

func (n *clangNode) line() int {
	if n == nil || n.Loc == nil {
		return 0
	}
	l := n.Loc
	if l.ExpansionLoc != nil && l.ExpansionLoc.Line != 0 {
		l = l.ExpansionLoc
	}
	return l.Line
}

// ---------- converter state ----------

type funcSig struct {
	ret        string
	params     []string // mapped Ahoy types
	paramQuals []string // raw C qualTypes per parameter (parallel to params)
	variadic   bool
	main       bool
	vaArray    bool // defined variadic/va_list function lowered to array[int] varargs
}

type fullConverter struct {
	opts    cConvertOptions
	src     []byte
	srcAbs  string
	srcBase string
	arena   string
	report  *cConvertReport

	declByID         map[string]*clangNode
	funcs            map[string]*funcSig
	funcOrder        []*clangNode
	seenFuncs        map[string]bool
	typedefs         map[string]string     // name -> mapped base (scalar aliases)
	structs          map[string][]string   // name -> field names in order
	recordNames      map[string]string     // record decl id -> emit name (typedef wins)
	synthRecords     map[string]*clangNode // anonymous record id -> decl (synthetic names)
	synthChildren    map[string][]string   // parent record id -> synthetic child record ids
	fieldSynthByName map[string]string     // field name -> synthetic record name (when unambiguous)
	enumNames        map[string]string     // enum decl id -> emit name (typedef wins)
	enumTypeNames    map[string]bool       // emitted enum type names (function-collision check)
	allEnumNames     map[string]bool       // every enum emit name seen (incl. function-local)
	enumNegConsts    map[string]bool       // enum members with negative values (emitted as consts)
	structDone       map[string]bool
	enums            map[string]string // const name -> enum type name
	enumConstValues  map[string]int64  // enum constant name -> folded value (switch folding)
	constRenames     map[string]string // C constant name -> emitted SCREAMING_SNAKE name
	switchVals       map[string]int64  // enum values + numeric defines (lazy)
	renames          map[string]string // VarDecl id -> emitted name (shadow mangling)
	forceMangle      map[string]bool   // names to mangle at next decl (else-arm quirk)
	recoveryBase     string            // first pointer param (recovered-AST member base)
	emittedConsts    map[string]bool   // top-level constant names emitted as NAME::type
	renameN          int               // shadow-mangle counter (per function)
	globals          map[string]bool
	globalIDs        map[string]bool   // TU-level VarDecl ids (nameable from any function)
	defines          map[string]string // macro name -> literal text
	defByValue       map[string]string // literal text -> macro name (unique only)

	ownByID          map[string]bool   // decl id -> spelled in input file (stateful clang loc tracking)
	fileByID         map[string]string // decl id -> source file (stateful clang loc tracking)
	comments         []commentBlock
	commentUsed      map[int]bool
	definedFuncs     map[string]bool // functions emitted with Ahoy bodies (variadic truncation scope)
	calledFuncs      map[string]bool // names called anywhere (foreign synthesis scope)
	globalTypes      map[string]string
	localTypes       map[string]string
	funcFreedRoots   map[string]bool
	structEmitted    map[string][]string          // struct name -> emitted field names
	structFieldTypes map[string]map[string]string // struct name -> field name -> emitted Ahoy type
	protoNodes       map[string]*clangNode        // function name -> first prototype decl

	curIndent int
	noHoist   int

	// per-function emission state
	curFunc         string
	curRet          string // mapped return type of the function being emitted
	isMain          bool
	hoist           []string
	postHoist       []string                      // lines to run right after the enclosing call statement (packed copy-back)
	packedCache     map[string]string             // root text -> packed temp for the enclosing call (shared same-root args)
	suppressPacked  bool                          // inside return/condition emission: no packed decay materialization
	inReturn        bool                          // emitting a return-position call: packed copy-back is sequenced before the return (aliasing returns excluded)
	condPack        bool                          // emitting a condition expression: packed copy-back is sequenced before the branch body (aliasing returns excluded)
	retPackCall     *clangNode                    // outermost return-position call allowed to pack a param+const arg (result replaced by slot spelling)
	retPackPtrText  string                        // packed arg text recorded for retPackCall (mixed-delta offset computation)
	condPackCalls   map[*clangNode]bool           // designated condition-position aliasing calls (slot spelling substituted by applyCondSlot)
	condRecs        map[*clangNode]*condCallRec   // per-designated-call packed recordings (arg idx -> packed text; final call text)
	packedArgByCall map[*clangNode]map[int]string // every packed call arg (call node -> arg idx -> packed offset text); mixed binds measure deltas against it
	retPackPtrs     map[int]string                // arg idx -> packed text for retPackCall (two-arg identity selection)
	slotDecay       map[string]slotDecayInfo      // decl id -> slot-array base + cursor offset temp for pointer vars decayed from slot arrays (T *d = arr)
	retOffsetCache  map[string]*returnOffsetInfo  // callee name -> return param+const analysis (nil = unsupported)
	retOffsetBusy   map[string]bool               // returnOffsetInfoFor composition in progress (direct-recursion guard)
	retIndepCache   map[string]bool               // callee name -> returns never alias parameter storage
	retTwoArgCache  map[string]twoArgCacheEntry   // callee name -> conditional two-parameter return analysis
	retMemberCache  map[string]memberCacheEntry   // callee name -> member-alias return analysis
	strtokSeq       *strtokSeqState               // per-function strtok(NULL,...) continuation state (first-call packed temp kept alive)
	paramUseCache   map[string][2]bool            // "func/idx" -> decayed param (rowUse, outerUse) classification
	paramFlatCache  map[string]bool               // "func/idx" -> param read flat across rows (cast flats / tracked-row scalar reads)
	exprTextOnce    map[*clangNode]string         // per-assignment single-evaluation cache (impure cursor deltas)
	recAlias        string                        // direct-recursion pair: emitted callee name for self-calls in current pass
	recGuard        bool                          // direct-recursion pair emission in progress (no re-duplication)
	recHelperFor    string                        // helper name pending append at end of the original pass
	recEmitName     string                        // signature name override during the helper pass
	declared        map[string]bool
	tempN           int
	allocClass      map[string]string // var name -> owned|frame
	frameFn         bool
	cleanupLabels   map[string][]*clangNode
	labelNames      map[string]string           // declId -> label name
	swBreakFlag     string                      // enclosing switch's break-flag temp ("" outside switch arms)
	returnAsNext    bool                        // emit bare returns as `next` (prefix-recursion stack loop frames)
	packedLocals    map[string]bool             // decl ids of byte-array locals decayed to pointers in this function
	packedFields    map[string]bool             // "Type.field" byte fields whose address is taken (packed access)
	packedFields2   map[string]bool             // "Type.field" 2D lane fields whose rows are addressed packed (&f[i][0])
	simdStubbed     map[string]bool             // functions stubbed for SIMD intrinsics (selector gates follow them to 0)
	unionTypes      map[string]bool             // emitted names of C union types (no layout-compatible Ahoy form)
	punningUnions   map[string]punningUnionInfo // unions reducible to one scalar field + byte-lane views
	scalarPunUnions map[string]scalarPunInfo    // unions of same-size scalars (float-bits idiom): storage field + lane bitcasts
	anonUnionByQual map[string]*clangNode       // unnamed-union qual spelling -> resolved RecordDecl (lazy cache)
	flexFields      map[string]bool             // "Struct.field" flexible-array members (no faithful storage)
	bitfieldWidths  map[string]int              // "Struct.field" -> bit width for unsigned bitfields (masking)
	gotoAsNext      bool                        // emit gotos as `next` (backward-goto loop region)
	forIncLines     []string                    // inc statements to duplicate before `next` in general-form for loops
	vlaSizes        map[string]string           // decl id -> byte-size temp for VLA locals
	vaSources       map[string]string           // va_list var name -> array[int] source (current fn)
	vaArgsSource    string                      // current fn's varargs array name ("__args" or va_list param)
}

func (c *fullConverter) skip(kind, name string, n *clangNode, reason string) {
	line := 0
	if n != nil {
		line = n.line()
	}
	c.report.Skipped = append(c.report.Skipped, cSkipEntry{Kind: kind, Name: name, File: c.srcBase, Line: line, Reason: reason})
}

func (c *fullConverter) warnf(format string, args ...any) {
	c.report.Warnings = append(c.report.Warnings, fmt.Sprintf(format, args...))
}

func (c *fullConverter) isOwn(n *clangNode) bool {
	if n == nil {
		return true
	}
	if own, ok := c.ownByID[n.ID]; ok {
		return own
	}
	if n.Loc == nil {
		return true
	}
	f := n.Loc.file()
	if f == "" {
		return true // clang omits the main file in locs
	}
	abs, err := filepath.Abs(f)
	return err == nil && abs == c.srcAbs
}

func (c *fullConverter) srcSlice(n *clangNode) string {
	if n == nil || n.Range == nil || n.Range.Begin == nil || n.Range.End == nil {
		return ""
	}
	b, e := n.Range.Begin.Offset, n.Range.End.Offset
	if b < 0 || e > len(c.src) || b > e {
		return ""
	}
	return string(c.src[b:e])
}

// runClangAST invokes clang and decodes the TranslationUnitDecl.
func runClangAST(opts cConvertOptions, absInput string) (*clangNode, string, error) {
	clangPath, err := exec.LookPath("clang")
	if err != nil {
		return nil, "", fmt.Errorf("clang not found on PATH (install clang to use -from-c full mode; header doc/decls mode needs no clang)")
	}
	args := []string{"-Xclang", "-ast-dump=json", "-fsyntax-only", "-ferror-limit=0", "-w"}
	// The converter cannot emit SIMD intrinsics, so select scalar
	// code paths at preprocessing time: undefine SIMD target macros
	// (headers then take their portable branches instead of bodies
	// we would have to stub). User -D definitions still apply after.
	for _, u := range []string{"__SSE__", "__SSE2__", "__SSE3__", "__SSSE3__", "__SSE4_1__", "__SSE4_2__", "__AVX__", "__AVX2__", "__ARM_NEON", "__ARM_NEON__"} {
		args = append(args, "-U"+u)
	}
	for _, d := range opts.IncDirs {
		args = append(args, "-I", d)
	}
	for _, d := range opts.Defines {
		args = append(args, "-D"+d)
	}
	args = append(args, absInput)
	cmd := exec.Command(clangPath, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", err
	}
	if err := cmd.Start(); err != nil {
		return nil, "", err
	}
	var root clangNode
	decErr := json.NewDecoder(stdout).Decode(&root)
	_ = cmd.Wait()
	if decErr != nil {
		return nil, stderr.String(), fmt.Errorf("decoding clang AST: %v (clang output: %s)", decErr, tailLines(stderr.String(), 5))
	}
	return &root, stderr.String(), nil
}

func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

var includeScanRe = regexp.MustCompile(`^\s*#include\s*([<"])([^>"]+)[>"]`)
var defineScanRe = regexp.MustCompile(`^\s*#define\s+([A-Za-z_][A-Za-z0-9_]*)\s+(.+)$`)

// scanSourceDirectives returns depth-0 #include paths and object-like
// literal #defines from the source text.
type scannedInclude struct {
	path   string
	quoted bool
	cond   bool // inside a conditional stricter than the file guard
}

// includeResolves reports whether a quoted #include path exists relative
// to the C source file's directory (where the .ahoy output will sit when
// converted in place).
func includeResolves(srcAbs, inc string) bool {
	if filepath.IsAbs(inc) {
		_, err := os.Stat(inc)
		return err == nil
	}
	_, err := os.Stat(filepath.Join(filepath.Dir(srcAbs), inc))
	return err == nil
}

// includeResolvable reports whether a quoted include exists relative
// to the source file or any -I directory given for the conversion.
func (c *fullConverter) includeResolvable(inc string) bool {
	if includeResolves(c.srcAbs, inc) {
		return true
	}
	for _, dir := range c.opts.IncDirs {
		if _, err := os.Stat(filepath.Join(dir, inc)); err == nil {
			return true
		}
	}
	return false
}

func scanSourceDirectives(src []byte) (includes []scannedInclude, defines map[string]string) {
	defines = map[string]string{}
	depth := 0
	// A classic include guard (#ifndef X / #define X ... #endif wrapping
	// the whole file) must not hide every #include from us: glue.h-style
	// impl-headers would otherwise import nothing. Detect the guard in
	// the first directives and discount exactly that one level.
	guardDepth := 0
	{
		lines := strings.Split(string(src), "\n")
		di := 0
		nextDir := func() string {
			for di < len(lines) {
				t := strings.TrimSpace(lines[di])
				di++
				if strings.HasPrefix(t, "#") {
					return t
				}
			}
			return ""
		}
		first := nextDir()
		if strings.HasPrefix(first, "#ifndef") {
			sym := strings.TrimSpace(strings.TrimPrefix(first, "#ifndef"))
			second := nextDir()
			if strings.HasPrefix(second, "#define") && strings.Contains(second, sym) {
				guardDepth = 1
			}
		}
	}
	seenInc := map[string]bool{}
	for _, line := range strings.Split(string(src), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "#if"):
			depth++
		case strings.HasPrefix(trimmed, "#endif"):
			depth--
		}
		if m := includeScanRe.FindStringSubmatch(line); m != nil {
			if !seenInc[m[2]] {
				seenInc[m[2]] = true
				includes = append(includes, scannedInclude{path: m[2], quoted: m[1] == "\"", cond: depth > guardDepth})
			}
		}
		if m := defineScanRe.FindStringSubmatch(line); m != nil && !strings.Contains(m[1], "(") {
			if isSimpleDefineValueStr(m[2]) {
				defines[m[1]] = strings.TrimSpace(m[2])
			}
		}
	}
	return includes, defines
}

func isSimpleDefineValueStr(v string) bool {
	v = strings.TrimSpace(v)
	for len(v) >= 2 && v[0] == '(' && v[len(v)-1] == ')' {
		v = strings.TrimSpace(v[1 : len(v)-1])
	}
	if v == "" {
		return false
	}
	t := strings.TrimPrefix(strings.TrimPrefix(v, "-"), "+")
	if _, err := strconv.ParseInt(t, 0, 64); err == nil {
		return true
	}
	if _, err := strconv.ParseFloat(t, 64); err == nil {
		return true
	}
	if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
		return true
	}
	return false
}

// convertFullText is the full-mode entry: clang AST -> .ahoy text + report.
func convertFullText(opts cConvertOptions) (string, *cConvertReport, error) {
	absInput, err := filepath.Abs(opts.Input)
	if err != nil {
		return "", nil, err
	}
	src, err := os.ReadFile(absInput)
	if err != nil {
		return "", nil, err
	}
	root, clangStderr, err := runClangAST(opts, absInput)
	if err != nil {
		return "", nil, err
	}
	if n := strings.Count(clangStderr, "error:"); n > 0 {
		// AST recovery output is still usable, but the user must know the
		// input did not fully type-check (common for impl-headers like
		// glue.h, whose types come from generated C, not clang's view).
		fmt.Fprintf(os.Stderr, "Note: clang reported %d error(s) converting %s; continuing with recovered AST (see -from-c-report)\n", n, opts.Input)
	}

	report := &cConvertReport{Input: opts.Input, Mode: "full", Arena: opts.Arena}
	if strings.Count(clangStderr, "error:") > 0 {
		report.Warnings = append(report.Warnings, fmt.Sprintf("clang reported %d error(s); converted from recovered AST", strings.Count(clangStderr, "error:")))
	}
	includes, defines := scanSourceDirectives(src)
	// comments assigned below, after converter construction
	c := &fullConverter{
		opts: opts, src: src, srcAbs: absInput, srcBase: filepath.Base(absInput),
		arena: opts.Arena, report: report,
		declByID: map[string]*clangNode{}, funcs: map[string]*funcSig{},
		seenFuncs: map[string]bool{}, typedefs: map[string]string{},
		structs: map[string][]string{}, structDone: map[string]bool{},
		enums: map[string]string{}, globals: map[string]bool{},
		enumConstValues: map[string]int64{}, constRenames: map[string]string{},
		renames: map[string]string{}, emittedConsts: map[string]bool{},
		recordNames: map[string]string{}, enumNames: map[string]string{},
		synthRecords: map[string]*clangNode{}, synthChildren: map[string][]string{}, fieldSynthByName: map[string]string{},
		structEmitted: map[string][]string{}, protoNodes: map[string]*clangNode{},
		unionTypes: map[string]bool{}, flexFields: map[string]bool{}, bitfieldWidths: map[string]int{},
		fileByID:    map[string]string{},
		commentUsed: map[int]bool{}, definedFuncs: map[string]bool{}, calledFuncs: map[string]bool{},
		globalTypes: map[string]string{}, funcFreedRoots: map[string]bool{},
		localTypes: map[string]string{},
		ownByID:    map[string]bool{},
		defines:    defines, defByValue: map[string]string{},
	}
	// literal value -> macro name (only when unique AND emittable as an
	// Ahoy constant below — a recovered name with no declaration is a
	// compile error, not an improvement).
	byVal := map[string][]string{}
	for name, val := range defines {
		if !cConstNameRe.MatchString(name) {
			continue
		}
		// Recovering 0/1/2/-1 replaces ordinary small literals with noise
		// (backend==2 -> FPE_INTOVF in glue.h). Named recovery is for
		// values a reader would otherwise have to look up.
		if val == "0" || val == "1" || val == "2" || val == "-1" {
			continue
		}
		byVal[val] = append(byVal[val], name)
	}
	for val, names := range byVal {
		if len(names) == 1 {
			c.defByValue[val] = names[0]
		}
	}

	c.comments = scanComments(src)
	c.indexDecls(root)
	for _, fn := range c.funcOrder {
		c.definedFuncs[fn.Name] = true
	}
	c.packedFields = c.scanPackedFields(root)
	c.packedFields2 = c.scanPackedFields2(root)
	c.simdStubbed = map[string]bool{}
	for _, fn := range c.funcOrder {
		if b := c.funcBody(fn); b != nil && functionUsesIntrinsics(b) {
			c.simdStubbed[fn.Name] = true
		}
	}

	var b strings.Builder
	b.WriteString("? GENERATED from " + c.srcBase + " by `ahoy -from-c` (full mode) — do not edit; regenerate.\n")
	b.WriteString("? Arena mode: " + opts.Arena + " (see plan §7; decisions are in the -from-c-report).\n")
	hasMain := false
	for _, fn := range c.funcOrder {
		if fn.Name == "main" {
			hasMain = true
		}
	}
	if hasMain {
		b.WriteString("program " + sanitizeProgramName(strings.TrimSuffix(c.srcBase, filepath.Ext(c.srcBase))) + "\n")
	}
	b.WriteString("\n")
	// Bases of headers actually emitted as imports below. Foreign
	// synthesis must only trust declarations from these: conditional
	// angle includes and skipped compiler-internal headers never
	// become imports, so the checker would not know their symbols
	// (the __assert_fail-from-glibc-assert case).
	emittedImportBases := map[string]bool{}
	for _, inc := range includes {
		if !inc.quoted {
			switch inc.path {
			case "stdarg.h", "stddef.h", "stdatomic.h", "float.h", "iso646.h":
				// Compiler-internal headers live outside the system
				// include dirs Ahoy searches; their contents (size_t,
				// va_list, DBL_*) are native or already macro-expanded.
				b.WriteString("? #include <" + inc.path + "> (compiler-internal header; not emitted as import)\n")
				continue
			}
		}
		if inc.cond && !inc.quoted {
			// Platform-conditional system include (#ifdef _WIN32 blocks):
			// emitting it would break the import on this platform.
			continue
		}
		if inc.quoted && filepath.Base(inc.path) == c.srcBase && includeResolves(c.srcAbs, inc.path) {
			// The source including itself (stb_image.h's usage comment
			// is the common case): importing the original header from
			// its own conversion only fights the emitted declarations.
			b.WriteString("? #include \"" + inc.path + "\" (the converted file itself)\n")
			continue
		}
		if inc.quoted && !c.includeResolvable(inc.path) {
			// Quoted includes resolve relative to the converted file in
			// Ahoy, so a header that only exists next to the C source
			// (glue_*.h siblings) must not become a broken import when
			// the output lands elsewhere. Keep it as a faithful comment.
			b.WriteString("? #include \"" + inc.path + "\" (not found relative to converted file; add import path manually)\n")
			continue
		}
		importPath := inc.path
		if inc.quoted && !includeResolves(c.srcAbs, inc.path) {
			// Found only via -I: spell the import relative to the
			// source directory so it resolves when the output sits
			// beside the source (the bell/engine convention).
			for _, dir := range c.opts.IncDirs {
				cand := filepath.Join(dir, inc.path)
				if _, err := os.Stat(cand); err == nil {
					if absCand, aerr := filepath.Abs(cand); aerr == nil {
						cand = absCand
					}
					if rel, rerr := filepath.Rel(filepath.Dir(c.srcAbs), cand); rerr == nil && !strings.HasPrefix(rel, ".."+string(filepath.Separator)+".."+string(filepath.Separator)+"..") {
						importPath = rel
					}
					break
				}
			}
		}
		b.WriteString(fmt.Sprintf("import \"%s\"\n", importPath))
		emittedImportBases[filepath.Base(importPath)] = true
	}
	if len(includes) > 0 {
		b.WriteString("\n")
	}

	// Constants from simple object-like defines (macro-recovery targets).
	{
		names := []string{}
		for name := range defines {
			if cConstNameRe.MatchString(name) {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		if len(names) > 0 {
			b.WriteString("? --- constants (from #define) ---\n")
			for _, name := range names {
				d := &ahoy.CDefine{Name: name, Value: defines[name], File: c.srcBase}
				line := convertDefine(d, true, report)
				if !strings.HasPrefix(line, "?") {
					c.emittedConsts[name] = true
				}
				b.WriteString(line)
			}
			b.WriteString("\n")
			reportount := len(names)
			_ = reportount
		}
	}

	// Types, globals, then functions — each group in source order.
	var typeDecls, globalDecls, funcDecls []*clangNode
	// C++ headers wrap their C API in `extern "C" { ... }`, which clang
	// spells as a TU-level LinkageSpecDecl; flatten it transparently so
	// records/globals declared there (e.g. meshopt_Stream) are seen.
	var tuChildren []*clangNode
	var flattenTU func(n *clangNode)
	flattenTU = func(n *clangNode) {
		if n == nil {
			return
		}
		if n.Kind == "LinkageSpecDecl" {
			for _, ch := range n.Inner {
				flattenTU(ch)
			}
			return
		}
		tuChildren = append(tuChildren, n)
	}
	for _, child := range root.Inner {
		flattenTU(child)
	}
	for _, child := range tuChildren {
		if child == nil || !c.isOwn(child) {
			continue
		}
		switch child.Kind {
		case "RecordDecl", "EnumDecl", "TypedefDecl":
			typeDecls = append(typeDecls, child)
		case "VarDecl":
			globalDecls = append(globalDecls, child)
			if c.globalIDs == nil {
				c.globalIDs = map[string]bool{}
			}
			c.globalIDs[child.ID] = true
		case "FunctionDecl":
			funcDecls = append(funcDecls, child)
		}
	}
	_ = funcDecls
	// Anonymous struct type of a TU global (`static struct { ... }
	// par_shapes__sort_context;`): synth-name the sole anonymous
	// record after the variable so the type is emitted and the global
	// gets a usable type instead of intptr_t.
	for _, g := range globalDecls {
		if !strings.Contains(g.qualType(), "unnamed") {
			continue
		}
		var cand *clangNode
		nCand := 0
		for _, child := range typeDecls {
			if child.Kind == "RecordDecl" && child.Name == "" && c.recordHasFields(child) {
				if _, named := c.recordNames[child.ID]; !named {
					cand = child
					nCand++
				}
			}
		}
		if nCand == 1 && cand != nil {
			synth := g.Name + "_t"
			c.recordNames[cand.ID] = synth
			c.synthRecords[cand.ID] = cand
			c.globalTypes[g.Name] = synth
		}
	}
	emittedStructs := map[string]bool{}
	for _, child := range typeDecls {
		switch child.Kind {
		case "RecordDecl":
			if name := c.recordEmitName(child); name != "" && !emittedStructs[child.ID] && c.recordHasFields(child) {
				// Anonymous nested structs referenced by this record
				// get synthetic names and must be declared first.
				b.WriteString(c.emitSynthBefore(child.ID, emittedStructs))
				emittedStructs[child.ID] = true
				b.WriteString(c.emitRecord(child, name))
				b.WriteString("\n")
			}
		case "EnumDecl":
			if s := c.emitEnum(child); s != "" {
				b.WriteString(s)
				b.WriteString("\n")
			}
		case "TypedefDecl":
			if child.IsImplicit {
				continue
			}
			if s := c.emitTypedef(child, emittedStructs); s != "" {
				b.WriteString(s)
				b.WriteString("\n")
			}
		}
	}
	{
		var leftovers []string
		for id := range c.synthRecords {
			if !emittedStructs[id] {
				leftovers = append(leftovers, c.recordNames[id])
			}
		}
		sort.Strings(leftovers)
		for _, name := range leftovers {
			for id, node := range c.synthRecords {
				if c.recordNames[id] == name && !emittedStructs[id] && c.recordHasFields(node) {
					emittedStructs[id] = true
					b.WriteString(c.emitRecord(node, name))
					b.WriteString("\n")
				}
			}
		}
	}
	{
		// Tentative declarations and definitions of the same global both
		// appear (`extern int x;` in the header section, `int x = 8;` in
		// the implementation): C merges them, Ahoy rejects the duplicate.
		// Emit once per name, preferring the node that carries an
		// initializer, at the first occurrence's position.
		preferred := map[string]*clangNode{}
		for _, g := range globalDecls {
			if cur, ok := preferred[g.Name]; !ok || (len(cur.Inner) == 0 && len(g.Inner) > 0) {
				preferred[g.Name] = g
			}
		}
		emittedGlobals := map[string]bool{}
		for _, g := range globalDecls {
			if emittedGlobals[g.Name] {
				continue
			}
			emittedGlobals[g.Name] = true
			gp := preferred[g.Name]
			// C++ templated storage definitions such as
			// `void* (*StorageT<T>::allocate)(size_t) = operator new;`
			// surface as plain globals whose initializer names an
			// operator function — no Ahoy spelling exists; skip with
			// a report entry instead of emitting `&operator new`.
			if initReferencesOperator(gp) {
				c.skip("global", gp.Name, gp, "initializer references a C++ operator function (operator new/delete); template instantiation lowering is out of scope")
				continue
			}
			b.WriteString(c.emitGlobal(gp))
			b.WriteString("\n")
		}
		if c.tuUsesStrtok() {
			b.WriteString("? Cross-function strtok(NULL,...) sequence state (kept-alive packed buffer; see plan quirk 69)\n")
			b.WriteString("__c2a_strtok_buf: u8 * = null\n")
			b.WriteString("__c2a_strtok_base: intptr_t = 0\n")
			b.WriteString("__c2a_strtok_off: int = 0\n")
		}
	}
	// Functions in source order, definitions only (prototypes become docs
	// only when no body exists anywhere in the TU).
	emittedFuncs := map[string]bool{}
	for _, fn := range c.funcOrder {
		if emittedFuncs[fn.Name] {
			continue
		}
		emittedFuncs[fn.Name] = true
		report.Functions++
		b.WriteString(c.emitFunction(fn))
		b.WriteString("\n")
	}
	// Prototype-only functions (declared, defined elsewhere) -> docs.
	var protoOnly []string
	for name := range c.protoNodes {
		if emittedFuncs[name] {
			continue
		}
		if f := c.fileByID[c.protoNodes[name].ID]; strings.HasPrefix(f, "/usr/") {
			continue
		}
		protoOnly = append(protoOnly, name)
	}
	sort.Strings(protoOnly)
	if len(protoOnly) > 0 {
		b.WriteString("? --- functions declared elsewhere (call via the headers above) ---\n")
		for _, name := range protoOnly {
			node := c.protoNodes[name]
			if c.isOwn(node) {
				if line := c.foreignSignature(node); line != "" {
					b.WriteString(line + "\n")
					report.Functions++
					continue
				}
			}
			sig := c.funcs[name]
			params := []*clangNode{}
			for _, ch := range node.Inner {
				if ch != nil && ch.Kind == "ParmVarDecl" {
					params = append(params, ch)
				}
			}
			parts := []string{}
			for i, prm := range params {
				pname := prm.Name
				if pname == "" {
					pname = fmt.Sprintf("arg%d", i)
				}
				parts = append(parts, pname+": "+mapCTypeToAhoy(prm.qualType()))
			}
			retText := ""
			if sig != nil && sig.ret != "" && sig.ret != "void" {
				retText = " " + sig.ret
			}
			b.WriteString(fmt.Sprintf("? @ %s |%s|%s\n", name, strings.Join(parts, ", "), retText))
			report.Functions++
		}
		b.WriteString("\n")
	}
	// Called functions with no converted body and no Ahoy builtin:
	// declare them foreign so the output links against the C library
	// (memcpy/fread/... — the checker does not register most libc
	// prototypes from system headers on its own).
	{
		protoOnlySet := map[string]bool{}
		for _, n := range protoOnly {
			protoOnlySet[n] = true
		}
		importBases := emittedImportBases
		var externCalls []string
		for name := range c.calledFuncs {
			if emittedFuncs[name] || c.definedFuncs[name] || protoOnlySet[name] {
				continue
			}
			// Declared in a header the output imports: the checker and
			// codegen already get it from there; a foreign redeclaration
			// would collide.
			if node := c.protoNodes[name]; node != nil && importBases[filepath.Base(c.fileByID[node.ID])] {
				continue
			}
			if _, ok := BuiltinFuncs[name]; ok || ahoy.IsBuiltinCallName(name) {
				continue
			}
			if isIntrinsicName(name) {
				continue
			}
			node := c.protoNodes[name]
			if node == nil {
				continue
			}
			if line := c.foreignSignature(node); line != "" {
				externCalls = append(externCalls, line)
			}
		}
		sort.Strings(externCalls)
		if len(externCalls) > 0 {
			b.WriteString("? --- external functions called (declared foreign; link against the C library) ---\n")
			for _, line := range externCalls {
				b.WriteString(line + "\n")
				report.Functions++
			}
			b.WriteString("\n")
		}
	}
	report.Structs = len(emittedStructs)
	return b.String(), report, nil
}

func sanitizeProgramName(s string) string {
	var out []byte
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			out = append(out, byte(r))
		default:
			out = append(out, '_')
		}
	}
	if len(out) == 0 {
		return "converted"
	}
	if out[0] >= '0' && out[0] <= '9' {
		out = append([]byte{'p'}, out...)
	}
	return string(out)
}

// indexDecls walks the whole TU registering signatures, typedefs, struct
// field orders, enum constants and globals (own + included — emission is
// filtered later, but types from headers must resolve). Two passes: ids
// first (typedefs reference records/enums by id, in either order), then
// registration.
func (c *fullConverter) indexDecls(n *clangNode) {
	// clang's JSON dumper omits a loc's "file" when it equals the previous
	// loc's file in document order, so own-file tracking must be stateful
	// across a pre-order walk (loc, then range locs, then children — the
	// document order). curFile starts as the main file ("" before the
	// first explicit file).
	curFile := ""
	curLine := 0
	var fixLoc func(l *clangLoc)
	fixLoc = func(l *clangLoc) {
		if l == nil {
			return
		}
		if l.Line != 0 {
			curLine = l.Line
		} else {
			l.Line = curLine
		}
		if l.ExpansionLoc != nil {
			fixLoc(l.ExpansionLoc)
		}
	}
	var collectIDs func(*clangNode)
	collectIDs = func(x *clangNode) {
		if x == nil {
			return
		}
		// C++ translation units spell record declarations
		// CXXRecordDecl; normalize so the C record machinery
		// (synthetic naming, field collection, emission) applies.
		if x.Kind == "CXXRecordDecl" {
			x.Kind = "RecordDecl"
		}
		if x.ID != "" {
			c.declByID[x.ID] = x
		}
		if x.Kind == "TypedefDecl" && x.Name != "" && !x.IsImplicit && len(x.Inner) > 0 {
			inner := x.Inner[0]
			if inner.Kind == "ElaboratedType" && len(inner.Inner) > 0 {
				inner = inner.Inner[0]
			}
			if inner.Kind == "RecordType" && inner.Decl != nil && inner.Decl.ID != "" {
				c.recordNames[inner.Decl.ID] = x.Name
			} else if inner.Kind == "EnumType" && inner.Decl != nil && inner.Decl.ID != "" {
				c.enumNames[inner.Decl.ID] = x.Name
			}
		}
		fixLoc(x.Loc)
		if f := locFileOf(x.Loc); f != "" {
			curFile = f
		}
		if x.ID != "" {
			c.ownByID[x.ID] = curFile == "" || curFile == c.srcAbs
			c.fileByID[x.ID] = curFile
		}
		if x.Range != nil {
			fixLoc(x.Range.Begin)
			fixLoc(x.Range.End)
			if f := locFileOf(x.Range.Begin); f != "" {
				curFile = f
			}
			if f := locFileOf(x.Range.End); f != "" {
				curFile = f
			}
		}
		for _, ch := range x.Inner {
			collectIDs(ch)
		}
	}
	collectIDs(n)

	// Local anonymous unions (`union { float f; int i; } u;` — the
	// optlog2/optexp2 idiom): synth-name each unnamed union record
	// referenced by a local variable so it emits as a scalar-pun
	// struct (single storage field) before functions are emitted.
	{
		var anonDecls []*clangNode
		seenAnon := map[string]bool{}
		for _, cand := range c.declByID {
			if cand == nil || !strings.Contains(cand.qualType(), "unnamed") {
				continue
			}
			if cand.Kind != "VarDecl" && cand.Kind != "FieldDecl" && cand.Kind != "ParmVarDecl" {
				continue
			}
			d := c.anonUnionDeclForQual(cand.qualType())
			if d == nil || seenAnon[d.ID] {
				continue
			}
			seenAnon[d.ID] = true
			anonDecls = append(anonDecls, d)
		}
		sort.Slice(anonDecls, func(i, j int) bool {
			if anonDecls[i].line() != anonDecls[j].line() {
				return anonDecls[i].line() < anonDecls[j].line()
			}
			ci, cj := 0, 0
			if anonDecls[i].Loc != nil {
				ci = anonDecls[i].Loc.Col
			}
			if anonDecls[j].Loc != nil {
				cj = anonDecls[j].Loc.Col
			}
			if ci != cj {
				return ci < cj
			}
			return anonDecls[i].ID < anonDecls[j].ID
		})
		nAnon := 0
		for _, d := range anonDecls {
			if _, named := c.recordNames[d.ID]; named {
				continue
			}
			nAnon++
			synth := fmt.Sprintf("__anon_union_%d", nAnon)
			c.recordNames[d.ID] = synth
			c.synthRecords[d.ID] = d
			// Indexing ran before synth naming, so c.structs has no
			// entry yet; var emission keys struct treatment off it.
			if info, ok := c.analyzeScalarPunUnion(d); ok {
				c.structs[synth] = []string{info.storageField}
			} else {
				var fields []string
				for _, ch := range d.Inner {
					if ch != nil && ch.Kind == "FieldDecl" {
						fields = append(fields, ch.Name)
					}
				}
				c.structs[synth] = fields
			}
		}
	}

	var walk func(*clangNode, string, string)
	walk = func(x *clangNode, parentEmit, parentID string) {
		if x == nil {
			return
		}
		// Track the enclosing record so anonymous nested structs can
		// be given synthetic names (parent_field) at their use site.
		childEmit, childID := parentEmit, parentID
		if x.Kind == "RecordDecl" {
			if en := c.recordEmitName(x); en != "" {
				childEmit, childID = en, x.ID
			}
		}
		switch x.Kind {
		case "FunctionDecl":
			if x.Name != "" && !x.IsImplicit {
				if _, exists := c.protoNodes[x.Name]; !exists {
					c.protoNodes[x.Name] = x
				}
				if _, exists := c.funcs[x.Name]; !exists {
					c.funcs[x.Name] = c.sigOf(x)
				}
				if c.funcHasBody(x) && !c.seenFuncs[x.Name] && c.isOwn(x) {
					c.seenFuncs[x.Name] = true
					c.funcOrder = append(c.funcOrder, x)
				}
			}
		case "TypedefDecl":
			if x.Name != "" && !x.IsImplicit && len(x.Inner) > 0 {
				inner := x.Inner[0]
				if inner.Kind == "ElaboratedType" && len(inner.Inner) > 0 {
					inner = inner.Inner[0]
				}
				switch inner.Kind {
				case "FunctionProtoType":
					// Function typedefs (`typedef void stbi_write_func(...)`):
					// register the fn|...| mapping so pointer-to-typedef
					// spellings collapse to the alias and calls through
					// them get the bind-before-calling treatment.
					if mapped := mapCTypeToAhoy(x.qualType2(inner)); strings.HasPrefix(mapped, "fn|") {
						c.typedefs[x.Name] = mapped
					}
				case "BuiltinType", "PointerType", "TypedefType":
					// TypedefType covers typedef-of-typedef (uint32_t -> stbi__uint32):
					// the inner qualType names the intermediate alias, which
					// mapCTypeToAhoy collapses to the canonical Ahoy type.
					c.typedefs[x.Name] = mapCTypeToAhoy(x.qualType2(inner))
				case "RecordType":
					if inner.Decl != nil && inner.Decl.ID != "" {
						c.recordNames[inner.Decl.ID] = x.Name
					}
				case "EnumType":
					if inner.Decl != nil && inner.Decl.ID != "" {
						c.enumNames[inner.Decl.ID] = x.Name
					}
				}
			}
		case "RecordDecl":
			// Anonymous nested records sit immediately before the field
			// that uses them in clang's child order (FieldDecls carry no
			// type-node children in JSON). Name them parent_field.
			if pname := c.recordEmitName(x); pname != "" {
				var pending *clangNode
				for _, ch := range x.Inner {
					if ch == nil {
						continue
					}
					if ch.Kind == "RecordDecl" && c.recordEmitName(ch) == "" {
						pending = ch
						continue
					}
					if ch.Kind == "FieldDecl" && pending != nil {
						if strings.Contains(mapCTypeToAhoy(ch.qualType()), "intptr_t") {
							if _, named := c.recordNames[pending.ID]; !named {
								synth := pname + "_" + ch.Name
								c.recordNames[pending.ID] = synth
								c.synthRecords[pending.ID] = pending
								c.synthChildren[x.ID] = append(c.synthChildren[x.ID], pending.ID)
							}
						}
						pending = nil
					}
				}
			}
			if name := c.recordEmitName(x); name != "" && c.recordHasFields(x) {
				fields := []string{}
				for _, ch := range x.Inner {
					if ch != nil && ch.Kind == "FieldDecl" {
						fields = append(fields, ch.Name)
					}
				}
				if _, exists := c.structs[name]; !exists {
					c.structs[name] = fields
				}
			}
		case "EnumDecl":
			ename := c.enumEmitName(x)
			prevVal := int64(-1)
			for _, ch := range x.Inner {
				if ch == nil || ch.Kind != "EnumConstantDecl" {
					continue
				}
				if ename != "" {
					c.enums[ch.Name] = ename
					if c.allEnumNames == nil {
						c.allEnumNames = map[string]bool{}
					}
					c.allEnumNames[ename] = true
				}
				v := prevVal + 1
				if len(ch.Inner) > 0 {
					if fv, ok := c.evalConstNode(ch.Inner[0], c.enumConstValues); ok {
						v = fv
					}
				}
				c.enumConstValues[ch.Name] = v
				prevVal = v
			}
		case "VarDecl":
			if c.isOwn(x) {
				c.globals[x.Name] = true
				c.globalTypes[x.Name] = mapCTypeToAhoy(x.qualType())
				// Anonymous struct type of a TU global (`static struct {
				// ... } par_shapes__sort_context;`): synth-name it after
				// the variable so the type is emitted and usable.
				for _, tn := range x.Inner {
					for t := tn; t != nil && len(t.Inner) > 0; t = t.Inner[0] {
						if t.Kind == "RecordType" && t.Decl != nil && t.Decl.Name == "" {
							if _, named := c.recordNames[t.Decl.ID]; !named {
								if dn := c.declByID[t.Decl.ID]; dn != nil {
									c.recordNames[t.Decl.ID] = x.Name + "_t"
									c.synthRecords[t.Decl.ID] = dn
								}
							}
							break
						}
					}
				}
			}
		}
		for _, ch := range x.Inner {
			walk(ch, childEmit, childID)
		}
	}
	walk(n, "", "")
	// Varargs lowering eligibility (needs complete bodies): a defined
	// variadic function, or one taking a va_list, whose every VAArgExpr
	// fetches an int-sized value and which never va_copys, becomes an
	// array[int]-parameter function (call sites collect extras into an
	// array literal). Anything else keeps the stub path.
	for _, fn := range c.funcOrder {
		if sig := c.funcs[fn.Name]; sig != nil && vaTransformable(fn, sig) {
			sig.vaArray = true
		}
	}
	// Register synthetic records' fields for init-list resolution
	// (the RecordDecl walk above may have run before synth naming).
	for id, node := range c.synthRecords {
		name := c.recordNames[id]
		if name == "" {
			continue
		}
		if _, exists := c.structs[name]; exists {
			continue
		}
		fields := []string{}
		for _, ch := range node.Inner {
			if ch != nil && ch.Kind == "FieldDecl" {
				fields = append(fields, ch.Name)
			}
		}
		c.structs[name] = fields
	}
}

// fieldRecordInfo extracts (recordDeclID, isArray, isPointer) from a
// FieldDecl's type node chain.
func fieldRecordInfo(f *clangNode) (string, bool, bool) {
	if f == nil || len(f.Inner) == 0 {
		return "", false, false
	}
	n := f.Inner[0]
	isArray, isPtr := false, false
	for n != nil {
		switch n.Kind {
		case "ConstantArrayType":
			isArray = true
		case "PointerType":
			isPtr = true
		case "RecordType":
			if n.Decl != nil {
				return n.Decl.ID, isArray, isPtr
			}
			return "", isArray, isPtr
		}
		if len(n.Inner) == 0 {
			return "", isArray, isPtr
		}
		n = n.Inner[0]
	}
	return "", isArray, isPtr
}

func (n *clangNode) qualType2(inner *clangNode) string {
	if inner != nil && inner.Type != nil {
		return inner.Type.QualType
	}
	return n.qualType()
}

// vaTransformable reports whether a defined function can use the
// array[int] varargs lowering (see the marking loop in collectAll).
func vaTransformable(fn *clangNode, sig *funcSig) bool {
	if sig == nil {
		return false
	}
	hasVaListParam := false
	for _, ch := range fn.Inner {
		if ch != nil && ch.Kind == "ParmVarDecl" && strings.Contains(ch.qualType(), "va_list") {
			hasVaListParam = true
		}
	}
	if !sig.variadic && !hasVaListParam {
		return false
	}
	ok := true
	var walkFn func(n *clangNode)
	walkFn = func(n *clangNode) {
		if n == nil || !ok {
			return
		}
		if n.Kind == "CallExpr" && callCalleeName(n) == "__builtin_va_copy" {
			ok = false
			return
		}
		if n.Kind == "VAArgExpr" {
			canon := mapCTypeToAhoy(n.qualType())
			switch canon {
			case "int", "i32", "u32", "u8", "i8", "u16", "i16", "char", "bool":
			default:
				ok = false
				return
			}
		}
		for _, ch := range n.Inner {
			walkFn(ch)
		}
	}
	walkFn(fn)
	return ok
}

// bodyHasDuff reports the Duff's-device shape: a case label inside a
// loop that is deeper than its innermost enclosing switch's loop
// depth (control jumps INTO the loop body past its head). Ahoy has
// no such entry; stub honestly. A switch nested inside a loop inside
// another arm is ordinary state-machine code and does not match.
func bodyHasDuff(n *clangNode) bool {
	found := false
	var walk func(x *clangNode, loopDepth, switchEntry int)
	walk = func(x *clangNode, loopDepth, switchEntry int) {
		if x == nil || found {
			return
		}
		switch x.Kind {
		case "CaseStmt", "DefaultStmt":
			if switchEntry >= 0 && loopDepth > switchEntry {
				found = true
				return
			}
		case "SwitchStmt":
			switchEntry = loopDepth
		case "WhileStmt", "DoStmt", "ForStmt":
			loopDepth++
		}
		for _, ch := range x.Inner {
			walk(ch, loopDepth, switchEntry)
		}
	}
	walk(n, 0, -1)
	return found
}

// bodyHasKind reports whether a body subtree contains any node of the
// given kind (GenericExpr, nested FunctionDecl, ...).
func bodyHasKind(n *clangNode, kind string) bool {
	if n == nil {
		return false
	}
	if n.Kind == kind {
		return true
	}
	for _, ch := range n.Inner {
		if bodyHasKind(ch, kind) {
			return true
		}
	}
	return false
}

// bodyCallsNestedFn reports a call to a function declared nowhere at
// TU scope (a GNU nested function: its decl node is absent from
// clang's JSON, only the call reference survives).
func (c *fullConverter) bodyCallsNestedFn(n *clangNode) bool {
	if n == nil {
		return false
	}
	if n.Kind == "DeclRefExpr" && n.Referenced != nil && n.Referenced.Kind == "FunctionDecl" {
		name := n.Referenced.Name
		if name != "" && !strings.HasPrefix(name, "__builtin") && c.funcs[name] == nil && c.protoNodes[name] == nil && !ahoy.IsBuiltinCallName(name) {
			if _, ok := BuiltinFuncs[name]; !ok {
				return true
			}
		}
	}
	for _, ch := range n.Inner {
		if c.bodyCallsNestedFn(ch) {
			return true
		}
	}
	return false
}

// anonUnionDeclForQual resolves an "unnamed union at FILE:LINE:COL"
// qualType spelling to its RecordDecl (matched on line:col).
func (c *fullConverter) anonUnionDeclForQual(qual string) *clangNode {
	if c.anonUnionByQual == nil {
		c.anonUnionByQual = map[string]*clangNode{}
	}
	if d, ok := c.anonUnionByQual[qual]; ok {
		return d
	}
	var found *clangNode
	if m := anonUnionLocRe.FindStringSubmatch(qual); m != nil {
		line, _ := strconv.Atoi(m[1])
		col, _ := strconv.Atoi(m[2])
		// The qual loc points at the END of the type spec while the
		// RecordDecl loc is the `union` keyword: pick the same-line
		// decl with the greatest col <= qual col (fallback: any
		// same-line decl).
		bestCol := -1
		for _, cand := range c.declByID {
			if cand == nil || cand.Kind != "RecordDecl" || cand.TagUsed != "union" || cand.Name != "" {
				continue
			}
			if cand.Loc == nil || cand.line() != line {
				continue
			}
			if cand.Loc.Col == col {
				found = cand
				break
			}
			if cand.Loc.Col < col && cand.Loc.Col > bestCol {
				bestCol = cand.Loc.Col
				found = cand
			} else if found == nil {
				found = cand
			}
		}
	}
	c.anonUnionByQual[qual] = found
	return found
}

var anonUnionLocRe = regexp.MustCompile(`:(\d+):(\d+)\)?\s*$`)

// anonUnionSynthForQual returns the emitted synthetic struct name
// for an unnamed-union qualType spelling, if one was synth-named.
func (c *fullConverter) anonUnionSynthForQual(qual string) (string, bool) {
	if !strings.Contains(qual, "unnamed") {
		return "", false
	}
	if d := c.anonUnionDeclForQual(qual); d != nil {
		if name, ok := c.recordNames[d.ID]; ok && name != "" {
			return name, true
		}
	}
	return "", false
}

// bodyHasAnonUnion reports whether a body touches an anonymous
// union that scalar-pun storage cannot represent. Same-size scalar
// unions (the FloatBits shape with an unnamed tag) are supported:
// synth-named single-field structs with lane-bitcast accesses.
func (c *fullConverter) bodyHasAnonUnion(n *clangNode) bool {
	if n == nil {
		return false
	}
	if strings.Contains(n.qualType(), "unnamed union") || strings.Contains(n.qualType(), "union (unnamed") {
		d := c.anonUnionDeclForQual(n.qualType())
		if d == nil {
			return true
		}
		if _, ok := c.analyzeScalarPunUnion(d); !ok {
			return true
		}
	}
	if n.Kind == "RecordDecl" && n.TagUsed == "union" && n.Name == "" {
		if _, ok := c.analyzeScalarPunUnion(n); !ok {
			return true
		}
		return false
	}
	for _, ch := range n.Inner {
		if c.bodyHasAnonUnion(ch) {
			return true
		}
	}
	return false
}

// bodyHasVaConstructs reports whether a body uses va_start/va_arg at all.
func bodyHasVaConstructs(n *clangNode) bool {
	if n == nil {
		return false
	}
	if n.Kind == "VAArgExpr" {
		return true
	}
	if n.Kind == "CallExpr" {
		if nm := callCalleeName(n); nm == "__builtin_va_start" || nm == "__builtin_va_copy" {
			return true
		}
	}
	for _, ch := range n.Inner {
		if bodyHasVaConstructs(ch) {
			return true
		}
	}
	return false
}

// isDecayedArrayParamQual reports whether a parameter qualType is
// a decayed multi-dimensional array (`T (*)[3]`, `T (&)[1024][3]`,
// `T arr[][3]`): the converter's established spelling for those is
// the intptr_t shell with byte-stride/slot access paths, identical
// to 1D array params — not a function-pointer degrade.
func isDecayedArrayParamQual(qual string) bool {
	return strings.Contains(qual, "(*)[") || strings.Contains(qual, "(&)[")
}

// decayedArrayElemType returns the nested slot-array Ahoy type for
// a pointer/ref-to-array qualType (`float (*)[3]` -> `array[f32]`,
// `unsigned int (&)[1024][3]` -> `array[array[u32]]`), or "" when
// the element type cannot be derived.
func decayedArrayElemType(qual string) string {
	dims := arrayDimsFromQual(qual)
	t := strings.TrimSpace(qual)
	for strings.HasSuffix(t, "]") {
		i := strings.LastIndex(t, "[")
		if i < 0 {
			break
		}
		t = strings.TrimSpace(t[:i])
	}
	if i := strings.Index(t, "("); i >= 0 {
		t = strings.TrimSpace(t[:i])
	}
	elem := mapCTypeToAhoy(t)
	if elem == "" || strings.Contains(elem, "(") || strings.Contains(elem, " ") {
		return ""
	}
	for range dims {
		elem = "array[" + elem + "]"
	}
	return elem
}

func (c *fullConverter) sigOf(fn *clangNode) *funcSig {
	sig := &funcSig{main: fn.Name == "main"}
	ret := fn.qualType()
	if idx := strings.Index(ret, "("); idx >= 0 {
		sig.ret = mapCTypeToAhoy(strings.TrimSpace(ret[:idx]))
		if synth, ok := c.anonUnionSynthForQual(strings.TrimSpace(ret[:idx])); ok {
			sig.ret = synth
		}
		paramStr := strings.TrimSuffix(ret[idx+1:], ")")
		if strings.Contains(paramStr, "...") {
			sig.variadic = true
		}
		if paramStr != "" && paramStr != "void" {
			for _, prm := range strings.Split(paramStr, ",") {
				if strings.TrimSpace(prm) == "..." {
					continue
				}
				mapped := c.ahoyType(prm)
				if synth, ok := c.anonUnionSynthForQual(prm); ok {
					mapped = synth
				}
				if strings.Contains(prm, "va_list") {
					mapped = "array[int]"
				}
				// Array parameters decay to pointers in C (and in the
				// emitted signature, which reads ParmVarDecl types):
				// keep sig.params consistent so call-site decay
				// wrapping sees the intptr_t the callee declares.
				if strings.HasPrefix(mapped, "array[") || isDecayedArrayParamQual(prm) {
					mapped = "intptr_t"
				}
				sig.params = append(sig.params, mapped)
			}
		}
	} else {
		sig.ret = mapCTypeToAhoy(ret)
	}
	for _, ch := range fn.Inner {
		if ch != nil && ch.Kind == "ParmVarDecl" {
			sig.paramQuals = append(sig.paramQuals, ch.qualType())
		}
	}
	return sig
}

func (c *fullConverter) funcHasBody(fn *clangNode) bool {
	for _, ch := range fn.Inner {
		if ch != nil && ch.Kind == "CompoundStmt" {
			return true
		}
	}
	return false
}

func (c *fullConverter) funcBody(fn *clangNode) *clangNode {
	for _, ch := range fn.Inner {
		if ch != nil && ch.Kind == "CompoundStmt" {
			return ch
		}
	}
	return nil
}

// recordEmitName: typedef name if this record is typedef'd under one,
// else its tag name; "" for anonymous untypedef'd records.
func (c *fullConverter) recordEmitName(n *clangNode) string {
	if name, ok := c.recordNames[n.ID]; ok && name != "" {
		return name
	}
	return n.Name
}

func (c *fullConverter) recordHasFields(n *clangNode) bool {
	for _, ch := range n.Inner {
		if ch != nil && ch.Kind == "FieldDecl" {
			return true
		}
	}
	return false
}

func (c *fullConverter) enumEmitName(n *clangNode) string {
	if name, ok := c.enumNames[n.ID]; ok && name != "" {
		return name
	}
	return n.Name
}

// sortedKeys helper
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
