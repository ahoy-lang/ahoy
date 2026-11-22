package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"ahoy"
)

// CrashLineTracking controls whether generated C records the current Ahoy
// file/line/function in the __ahoy_file/__ahoy_line/__ahoy_func globals
// before each statement. The crash handler reads them back to report the
// exact Ahoy location of a segfault/abort instead of a generic message.
// The stores are volatile (never reordered away) and cost ~2 stores per
// statement, so main.go disables this for -release builds (zero overhead)
// while dev builds (tcc, hot/cold reload) keep it on.
var CrashLineTracking = true

// noBoundsChecks carries the -fast CLI flag (source/main.go sets it after
// flag parsing): skip emitting runtime array bounds checks. Default false.
// Unlike CrashLineTracking (off in -release), checks stay on in release
// builds unless -fast is passed explicitly.
var noBoundsChecks = false

// SpawnUsed is set by generateC when the program contains `ahoy f(...)`.
// main.go uses it to prefer a TLS-capable C compiler even in debug mode:
// TCC has no thread-local storage, so per-worker arenas would alias the
// main thread's arena pointer and corrupt memory under real parallelism.
var SpawnUsed = false

// ArenaDebug carries the -show_leaks CLI flag: poison arena regions on
// reset (0xAB fill, so use-after-reset is detectable) and report region
// high-water marks to stderr at program exit. Default false (zero cost).
var ArenaDebug = false

func snakeToPascal(s string) string {
	// If there are no underscores, return as-is (it's already in the correct format)
	if !strings.Contains(s, "_") {
		return s
	}

	// Common acronyms that should be uppercase
	acronyms := map[string]string{
		"fps":   "FPS",
		"api":   "API",
		"url":   "URL",
		"http":  "HTTP",
		"https": "HTTPS",
		"rgb":   "RGB",
		"rgba":  "RGBA",
		"gpu":   "GPU",
		"cpu":   "CPU",
		"ui":    "UI",
		"id":    "ID",
		"uuid":  "UUID",
	}

	parts := strings.Split(s, "_")
	for i, part := range parts {
		if len(part) > 0 {
			// Check if this part is a known acronym
			if acronymUpper, ok := acronyms[strings.ToLower(part)]; ok {
				parts[i] = acronymUpper
			} else {
				// Normal word - capitalize first letter
				parts[i] = strings.ToUpper(string(part[0])) + part[1:]
			}
		}
	}
	return strings.Join(parts, "")
}

// isScreamingSnakeCase checks if a string is in SCREAMING_SNAKE_CASE (all uppercase with underscores)
func isScreamingSnakeCase(s string) bool {
	if len(s) == 0 {
		return false
	}

	// Must have at least one uppercase letter
	hasUpper := false
	for _, ch := range s {
		if ch >= 'A' && ch <= 'Z' {
			hasUpper = true
		} else if ch >= 'a' && ch <= 'z' {
			// Has lowercase, not screaming snake case
			return false
		} else if ch != '_' && (ch < '0' || ch > '9') {
			// Has character that's not uppercase, underscore, or digit
			return false
		}
	}

	return hasUpper
}

// escapeRawString converts a raw string (with actual newlines) to a C string literal
// Newlines become \n, backslashes become \\, etc.
func escapeRawString(s string) string {
	var result strings.Builder
	for _, ch := range s {
		switch ch {
		case '\n':
			result.WriteString("\\n")
		case '\r':
			result.WriteString("\\r")
		case '\t':
			result.WriteString("\\t")
		case '\\':
			result.WriteString("\\\\")
		case '"':
			result.WriteString("\\\"")
		default:
			result.WriteRune(ch)
		}
	}
	return result.String()
}

// toCStructName converts a struct name to a valid C identifier
// e.g., "Card.Assassin" -> "Card_Assassin", "player_info" -> "Player_info", "particle.wind_particle" -> "Particle_Wind_particle"
func toCStructName(name string) string {
	// Split by dots for nested types
	if strings.Contains(name, ".") {
		parts := strings.Split(name, ".")
		for i := range parts {
			parts[i] = capitalizeFirst(parts[i])
		}
		return strings.Join(parts, "_")
	}
	// Simple type name - just capitalize first letter
	return capitalizeFirst(name)
}

// toCFuncName converts a name to a valid C function name (lowercase with underscores)
// e.g., "Card.Assassin" -> "card_assassin"
func toCFuncName(name string) string {
	return strings.ToLower(strings.ReplaceAll(name, ".", "_"))
}

type StructField struct {
	Name         string
	Type         string // C type after mapType
	AhoyType     string // Ahoy-level type before mapType, e.g. fn|int|->int
	DefaultValue string // C code for default value (if any)
	IsStatic     bool   // Static field (shared across instances)
	IsConst      bool   // Const field (SCREAMING_SNAKE_CASE - immutable)
}

type StructInfo struct {
	Name   string
	Fields []StructField
}

type CodeGenerator struct {
	output                        *strings.Builder
	indent                        int
	varCounter                    int
	dictCounter                   int             // Counter for inline dict/array literals
	funcReturnStructs             strings.Builder // Struct definitions for multi-return functions
	funcForwardDecls              strings.Builder // Forward declarations for user functions
	funcDecls                     strings.Builder
	fileFuncDecls                 map[string]*strings.Builder // Per-source-file function bodies (multi-TU)
	header                        strings.Builder             // Shared header (main.h) for multi-TU builds
	constantDecls                 strings.Builder             // Global constant declarations
	enumDecls                     strings.Builder             // Enum type declarations
	structDecls                   strings.Builder
	includes                      map[string]bool
	orderedIncludes               []string                                // Keep track of include order
	variables                     map[string]string                       // variable name -> type (global scope)
	functionVars                  map[string]string                       // variable name -> type (function scope)
	nestedScopeVars               map[string]bool                         // variables declared in nested scopes (loops/ifs)
	varDeclIndent                 map[string]int                          // variable name -> indent level where it was declared
	constants                     map[string]string                       // constant name -> type
	declaredConstants             map[string]bool                         // constant name -> declared (for duplicate check)
	enums                         map[string]map[string]bool              // enum name -> {member names}
	enumMemberOrder               map[string][]string                     // enum name -> members in declaration order
	enumMemberValues              map[string]int64                        // "Enum.member" -> numeric value
	enumOriginalNames             map[string]bool                         // tracks original (lowercase) enum names vs aliases
	enumMemberTypes               map[string]string                       // "enumName.memberName" -> type
	enumTypes                     map[string]string                       // enum name -> enum type (int, string, etc.)
	userFunctions                 map[string]bool                         // user-defined function names (keep snake_case)
	calledFunctions               map[string]bool                         // functions that are actually called in the program
	hasError                      bool                                    // Track if error occurred
	arrayImpls                    bool                                    // Track if we've added array implementation
	arrayMethods                  map[string]bool                         // Track which array methods are used
	mathBuiltins                  map[string]bool                         // Track which math/geometry builtins are used
	fsBuiltins                    map[string]bool                         // Track which fs/path/clock/proc stdlib builtins are used
	sbBuiltins                    map[string]bool                         // Track which string-builder builtins are used
	randHelperEmitted             bool                                    // rand/rand_range used: helpers emitted in final assembly
	stringMethods                 map[string]bool                         // Track which string methods are used
	dictMethods                   map[string]bool                         // Track which dict methods are used
	useJSON                       bool                                    // Track if JSON functions are used
	useJobs                       bool                                    // Track if the job system is used
	useSpawn                      bool                                    // Track if `ahoy f(...)` tasks are used
	funcSpawns                    map[string]bool                         // Ahoy function name -> contains a spawn statement
	topLevelSpawn                 bool                                    // Top-level code contains a spawn statement
	currentGoGroupVar             string                                  // C local holding the active implicit wait group ("" if none)
	spawnScopes                   map[int]bool                            // scope depths that contain a spawn and must join before their locals die
	spawnArgRoots                 map[*ahoy.ASTNode][]string              // spawn node -> argument root names
	spawnArgShared                map[*ahoy.ASTNode][]bool                // spawn node -> argument is shared storage
	spawnArgWrites                map[*ahoy.ASTNode][]bool                // spawn node -> callee mutates that parameter
	spawnArgLate                  map[*ahoy.ASTNode][]bool                // spawn node -> arg must be read after producers finish (task result)
	spawnHandleVars               map[*ahoy.ASTNode]string                // spawn node -> C task-handle variable
	goOwnerScopes                 []map[string]*goRootState               // block scopes -> root name -> reader/writer handles
	autoJoinBefore                map[*ahoy.ASTNode]bool                  // statement must group-join (static global conflict)
	autoJoinRoots                 map[*ahoy.ASTNode][]string              // statement waits only these roots' owner tasks
	currentGoHandles              []string                                // task-handle locals of the function/top-level being generated
	inDeferred                    bool                                    // generating deferred code (runs after enclosing joins)
	topLevelResultFrees           []resultFree                            // owned top-level result locals freed at main exit
	jobResultTypes                map[string]string                       // job variable -> task result Ahoy type
	jobTaskFunctions              map[string]bool                         // functions used as job tasks (return values treated as Owned transfer)
	jsonVariables                 map[string]bool                         // Track which variables hold JSON data
	jsonStructs                   map[string]bool                         // Track which structs are JSON schemas (not real C structs)
	loopCounters                  []string                                // Stack of loop counter variable names
	currentFile                   string                                  // Source file of the top-level node being generated
	crashPathRoot                 string                                  // Longest common dir of all sources + trailing sep; stripped from crash-location paths so release binaries don't leak absolute build paths
	currentFunction               string                                  // Current function being generated
	currentAhoyFunction           string                                  // Ahoy-level name of currentFunction (for crash reports; currentFunction holds the C name)
	currentFunctionReturnType     string                                  // Return type of current function
	currentFunctionHasMultiReturn bool                                    // Whether current function has multiple returns
	hasMainFunc                   bool                                    // Whether there's an Ahoy main function
	pendingGlobals                []*ahoy.ASTNode                         // top-level variables to initialize at main entry
	globalExterns                 strings.Builder                         // extern declarations appended inside main.h
	arrayElementTypes             map[string]string                       // array variable name -> element type
	distinctTypes                 map[string]string                       // distinct newtype name -> base Ahoy type
	reportedElemMismatch          map[string]bool                         // arrays already flagged for tracked-vs-declared element disagreement (dedupes the internal error)
	dictLoopValueExpr             map[string]string                       // dict-loop value var -> C expression that formats it by its runtime type
	array2DElementTypes           map[string]string                       // 2D array variable name -> nested element type (element type of inner arrays)
	structs                       map[string]*StructInfo                  // struct name -> struct info
	soaStructs                    map[string]bool                         // struct:soa containers (name -> true)
	soaColTypes                   map[string]string                       // struct element type -> C data type for generated columns
	soaDestroyed                  map[string]bool                         // SoA type -> destroy helper already emitted
	useSoa                        bool                                    // emit the SoA empty-array helper
	contracts                     map[string]*ahoy.ContractDefinition     // contract name -> method set
	contractGenerated             map[string]map[string]bool              // contract -> target -> table generated
	currentTypeContext            string                                  // Current type annotation context (e.g., "array[int]")
	functionReturnTypes           map[string][]string                     // function name -> return types (for inferred functions)
	methodTable                   map[string]map[string]*ahoy.MethodEntry // receiver type -> method -> user method
	deferredStatements            []deferredStmt                          // Stack of deferred statements for current function
	functionParamTypes            map[string][]string                     // function name -> parameter types
	functionParamNames            map[string][]string                     // function name -> parameter names
	functionParamDefaults         map[string][]*ahoy.ASTNode              // function name -> parameter default values
	closureDecls                  strings.Builder                         // hoisted thunks for lambdas and function references
	funcRefThunks                 map[string]bool                         // function names whose reference thunk has been emitted
	closureCaptures               map[string]string                       // captured name -> C expression while generating a thunk body
	pendingFuncType               string                                  // declared fn(...) type of the lambda being initialized
	pendingCType                  string                                  // declared C callback typedef of the value being assigned
	dictSourcedVars               map[string]string                       // variable name -> dict name (for dict-accessed vars)
	dictSourcedKeys               map[string]string                       // variable name -> key (for dict-accessed vars)
	generatedTypes                map[string]bool                         // Track which types have been generated
	sumStructs                    map[string]bool                         // Payload structs generated by `sum` declarations
	cFunctionNames                map[string]string                       // snake_case name -> actual C name
	cNamespaces                   map[string]map[string]string            // namespace -> (snake_case name -> actual C name)
	cFunctionReturnTypes          map[string]string                       // C function name (snake_case) -> return type
	cNamespaceReturnTypes         map[string]map[string]string            // namespace -> (snake_case name -> return type)
	cTypeDefinitions              map[string]bool                         // Track known C types from headers
	declaredGlobalVars            map[string]bool                         // Track global variables that have been declared in C code
	declaredFunctionVars          map[string]bool                         // Track function-local variables that have been declared in C code
	scopeDeclared                 []map[string]bool                       // Stack of open blocks -> names declared in each
	enableBoundsChecking          bool                                    // Enable runtime array bounds checking
	enableSignalHandler           bool                                    // Enable signal handler for crash reporting
	skipBoundsCheck               bool                                    // Temporarily skip bounds check (for lvalue contexts)
	skipNextScopeMark             bool                                    // next enterScope emits no arena mark (allocation-free loop body)
	arenaFreeRegions              int                                     // >0 inside an allocation-free loop body: nested scopes skip marks too
	scopeMarkSkipped              map[int]bool                            // scope depth -> its arena mark was omitted
	suppressCrashStores           int                                     // >0 inside a loop body: keep #line, skip volatile location stores
	provenBufferRange             map[string]string                       // buffer var -> loop var whose [lo,hi) guard proved in-bounds
	provenSoaRange                map[string]string                       // SoA column expression key -> loop var whose guard proved in-bounds
	sourceFilename                string                                  // Source filename for error messages
	escapedFiles                  map[string]string                       // source path -> C-string-escaped spelling
	heapAllocatedVars             map[string]bool                         // Track heap-allocated variables in current function
	heapVarScopes                 map[string]int                          // Track scope depth where each heap var was allocated
	heapVarTypes                  map[string]string                       // Track type of each heap-allocated variable for proper freeing
	heapArrayOwnsStrings          map[string]bool                         // array var -> true when elements are owned heap strings (split pieces); shell+pieces freed together. Literals borrow static strings: never freed.
	ownedStructDecls              map[string]map[string]bool              // function-local struct-literal var -> string fields assigned anywhere in the body (pre-pass)
	ownedStructVars               map[string]bool                         // local struct value whose listed string fields are heap-owned
	ownedStructFields             map[string][]string                     // local struct value -> owned string field names
	pendingOwnedLiteralFields     map[string]bool                         // while generating a tracked struct literal: fields to duplicate
	lastArrayLiteralArena         bool                                    // whether the last generateArrayLiteral used arena allocation (phase 5)
	scopeDepth                    int                                     // Current scope depth (incremented for loops/ifs/blocks)
	scopeAllocations              map[int][]string                        // scope depth -> list of variables allocated at that scope
	inReturnExpr                  bool
	inRetainingLiteral            bool
	inForeignCall                 bool
	varAllocClass                 map[string]AllocationClass
	loopScopeStack                []int                            // Stack of scope depths where loops begin (for break/continue cleanup)
	arenaRouting                  bool                             // Whether arena routing is enabled (phase 3+)
	arenaMarksEnabled             bool                             // Whether to emit watermark marks/rewinds (phase 2+)
	maxMarkDepth                  int                              // High-water of scopeDepth seen; sizes __ahoy_marks[]
	loopEndLabels                 []loopEndLabel                   // User-loop end labels for halt-across-switch (parallel to loopScopeStack, minus generated inner traversals)
	pendingLoopEndLabel           string                           // Label stashed by exitLoopScope, emitted by the loop tail (emitLoopEndLabel)
	switchCaseDepths              []int                            // Scope depths of open switch-case bodies (halt needs to know a switch intervenes)
	escapingVars                  map[string]bool                  // Track variables that escape the function (returned or stored)
	storedVars                    map[string]bool                  // Whole values stored into struct fields: must survive scope exit even when they are containers (addAutomaticDeferFrees always frees containers, so escapingVars alone cannot protect them)
	deferredUsers                 map[string]bool                  // Vars mentioned in pending defer statements (must outlive them)
	aliasEdges                    map[string]map[string]int        // heap var -> aliases declared from it -> scope depth where declared
	manuallyFreedVars             map[string]bool                  // Track variables with manual defer free
	autoFreedVars                 map[string]bool                  // Track variables with automatic defer free
	functionParameters            map[string]bool                  // Track function parameters (never auto-free)
	cStructFields                 map[string]map[string]string     // C struct name -> (field name -> field type)
	cTypedefs                     map[string]string                // typedef alias -> base type
	cFunctionParamTypes           map[string][]string              // C function name (snake_case) -> parameter types
	cFuncPtrTypedefs              map[string]*ahoy.CFuncPtrTypedef // C callback typedef name -> signature
	staticVars                    map[string]bool                  // function-local `static x` names: C static storage, never auto-freed
	parsedCHeaders                map[string]*ahoy.CHeaderInfo     // In-memory cache for parsed C headers (path -> info)
	parsedCHeadersMu              sync.Mutex                       // Mutex for parsedCHeaders
	lambdaValues                  map[string]*ahoy.ASTNode         // var name -> lambda value node (for capture propagation)
	// valueBindings records every declaration/reassignment RHS by target
	// name (append-only like lambdaValues): markValueDeps walks it
	// transitively so escaping aliases protect their ultimate owners.
	valueBindings map[string]*ahoy.ASTNode // var name -> bound value node
	// funcBodies records free-function ASTs by name for alias-return
	// analysis (append-only pre-pass; methods/callees without bodies read
	// as fresh). callAliasCache memoizes the per-callee verdict.
	funcBodies     map[string]*ahoy.ASTNode // func name -> function node
	callAliasCache map[string]callAliasInfo // func name -> alias verdict
	// funcOwnedStringCache memoizes funcReturnsOwnedString: whether every
	// string value returned by fn is caller-owned heap (mirrors the
	// return-site promotion in generateReturnStatement). funcOwnedStringBusy
	// guards recursive queries (conservative false while in progress).
	funcOwnedStringCache map[string]bool // func name -> all string returns owned
	funcOwnedStringBusy  map[string]bool // func names currently being classified
	// funcReturnsOwnedStrings records functions observed returning an
	// array variable that owns string elements (split-built). Callers
	// receiving such a result take over piece ownership (promotion by
	// reference, never a deep copy).
	funcReturnsOwnedStrings map[string]bool         // func name -> returns owned-strings array
	constantValues          map[string]interface{}  // constant name -> computed value (for const expressions)
	globalConstantGetters   map[string]ConstantInfo // constant name -> getter function info for hot reload
	// globalConstantGetterOrder records first-seen order so emission is
	// deterministic: ranging over the map above shuffles `_const_` lines on
	// every build. Source order also keeps any const-to-const reference
	// working, where alphabetical order might not.
	globalConstantGetterOrder []string
}

type ConstantInfo struct {
	Name       string
	CType      string
	AhoyType   string
	InitValue  string // The initialization expression
	IsComputed bool
	Value      interface{} // Computed value if available
}

// loopEndLabel tracks one user loop for halt-across-switch: a `halt`
// directly in a switch case cannot use C `break` (it would only exit the
// switch), so it jumps to the loop's end label instead.
type loopEndLabel struct {
	scopeDepth int    // loopScopeStack depth of this loop (cleanup boundary)
	label      string // C label after the loop ("" until a halt needs it)
}

func GenerateC(ast *ahoy.ASTNode) string {
	_, files := generateC(ast, "<source>")
	if c, ok := files["main.c"]; ok {
		return c
	}
	return ""
}

// GenerateCWithFilename generates C code from an AST with a source filename
func GenerateCWithFilename(ast *ahoy.ASTNode, filename string) string {
	_, files := generateC(ast, filename)
	// Multi-TU builds split generated C across main.c and per-source .c
	// files; tests want the whole program text, so concatenate every .c.
	var b strings.Builder
	for name, content := range files {
		if strings.HasSuffix(name, ".c") {
			b.WriteString(content)
			b.WriteString("\n")
		}
	}
	if b.Len() > 0 {
		return b.String()
	}
	if c, ok := files["main.c"]; ok {
		return c
	}
	return ""
}

var singleTU bool
var arenaRoutingLevel string
var arenaMarksEnabled = true
var fstringLegacy bool

func arenaRoutingOn() bool { return arenaRoutingLevel != "off" }

func generateC(ast *ahoy.ASTNode, filename string) (string, map[string]string) {
	SpawnUsed = false
	// Crash-location tracking writes three process-wide globals from every
	// statement. Concurrent tasks would race on them. It is a diagnostic
	// aid, not program data, so concurrent programs opt out of it. Restore
	// the setting afterwards for the next compile in a watch process.
	savedCrashTracking := CrashLineTracking
	defer func() { CrashLineTracking = savedCrashTracking }()
	gen := &CodeGenerator{
		output:                &strings.Builder{},
		includes:              make(map[string]bool),
		orderedIncludes:       make([]string, 0),
		variables:             make(map[string]string),
		constants:             make(map[string]string),
		declaredConstants:     make(map[string]bool),
		enums:                 make(map[string]map[string]bool),
		enumMemberOrder:       make(map[string][]string),
		enumMemberValues:      make(map[string]int64),
		enumOriginalNames:     make(map[string]bool),
		enumMemberTypes:       make(map[string]string),
		enumTypes:             make(map[string]string),
		userFunctions:         make(map[string]bool),
		calledFunctions:       make(map[string]bool),
		hasError:              false,
		arrayImpls:            false,
		arrayMethods:          make(map[string]bool),
		mathBuiltins:          make(map[string]bool),
		fsBuiltins:            make(map[string]bool),
		sbBuiltins:            make(map[string]bool),
		stringMethods:         make(map[string]bool),
		dictMethods:           make(map[string]bool),
		hasMainFunc:           false,
		arrayElementTypes:     make(map[string]string),
		distinctTypes:         make(map[string]string),
		array2DElementTypes:   make(map[string]string),
		structs:               make(map[string]*StructInfo),
		soaStructs:            make(map[string]bool),
		soaColTypes:           make(map[string]string),
		soaDestroyed:          make(map[string]bool),
		useSoa:                false,
		contracts:             make(map[string]*ahoy.ContractDefinition),
		contractGenerated:     make(map[string]map[string]bool),
		functionReturnTypes:   make(map[string][]string),
		functionParamTypes:    make(map[string][]string),
		functionParamNames:    make(map[string][]string),
		functionParamDefaults: make(map[string][]*ahoy.ASTNode),
		funcRefThunks:         make(map[string]bool),
		closureCaptures:       make(map[string]string),
		dictSourcedVars:       make(map[string]string),
		dictLoopValueExpr:     make(map[string]string),
		dictSourcedKeys:       make(map[string]string),
		nestedScopeVars:       make(map[string]bool),
		varDeclIndent:         make(map[string]int),
		cFunctionNames:        make(map[string]string),
		cNamespaces:           make(map[string]map[string]string),
		cFunctionReturnTypes:  make(map[string]string),
		cNamespaceReturnTypes: make(map[string]map[string]string),
		cTypeDefinitions:      make(map[string]bool),
		declaredGlobalVars:    make(map[string]bool),
		declaredFunctionVars:  make(map[string]bool),
		generatedTypes:        make(map[string]bool),
		sumStructs:            make(map[string]bool),
		jsonVariables:         make(map[string]bool),
		jsonStructs:           make(map[string]bool),
		enableBoundsChecking:  !noBoundsChecks,
		enableSignalHandler:   true, // Enable by default for better error messages
		skipBoundsCheck:       false,
		sourceFilename:        filename, // Source file for error messages
		heapAllocatedVars:     make(map[string]bool),
		ownedStructDecls:      make(map[string]map[string]bool),
		ownedStructVars:       make(map[string]bool),
		ownedStructFields:     make(map[string][]string),
		escapingVars:          make(map[string]bool),
		storedVars:            make(map[string]bool),
		deferredUsers:         make(map[string]bool),
		aliasEdges:            make(map[string]map[string]int),
		manuallyFreedVars:     make(map[string]bool),
		autoFreedVars:         make(map[string]bool),
		loopScopeStack:        make([]int, 0),
		loopEndLabels:         make([]loopEndLabel, 0),
		cStructFields:         make(map[string]map[string]string),
		cTypedefs:             make(map[string]string),
		cFunctionParamTypes:   make(map[string][]string),
		cFuncPtrTypedefs:      make(map[string]*ahoy.CFuncPtrTypedef),
		arenaRouting:          arenaRoutingOn(),
		arenaMarksEnabled:     arenaMarksEnabled,
		maxMarkDepth:          0,
		jobResultTypes:        make(map[string]string),
		jobTaskFunctions:      make(map[string]bool),
		funcSpawns:            make(map[string]bool),
		spawnScopes:           make(map[int]bool),
		spawnArgRoots:         make(map[*ahoy.ASTNode][]string),
		spawnArgShared:        make(map[*ahoy.ASTNode][]bool),
		spawnArgWrites:        make(map[*ahoy.ASTNode][]bool),
		spawnArgLate:          make(map[*ahoy.ASTNode][]bool),
		spawnHandleVars:       make(map[*ahoy.ASTNode]string),
		autoJoinBefore:        make(map[*ahoy.ASTNode]bool),
		autoJoinRoots:         make(map[*ahoy.ASTNode][]string),
		goOwnerScopes:         []map[string]*goRootState{{}},
		parsedCHeaders:        make(map[string]*ahoy.CHeaderInfo),
		// lambdaValues is append-only (never reset per function): per-function
		// sequential generation keeps each function's entries current while
		// it generates, and stale entries are harmless (their names are no
		// longer heap-tracked, so the membership check skips them).
		lambdaValues:            make(map[string]*ahoy.ASTNode),
		valueBindings:           make(map[string]*ahoy.ASTNode),
		funcBodies:              make(map[string]*ahoy.ASTNode),
		callAliasCache:          make(map[string]callAliasInfo),
		funcReturnsOwnedStrings: make(map[string]bool),
		constantValues:          make(map[string]interface{}),
		globalConstantGetters:   make(map[string]ConstantInfo),
	}
	// Add standard includes
	gen.includes["stdio.h"] = true
	gen.orderedIncludes = append(gen.orderedIncludes, "stdio.h")
	gen.includes["stdlib.h"] = true
	gen.orderedIncludes = append(gen.orderedIncludes, "stdlib.h")
	gen.includes["string.h"] = true
	gen.orderedIncludes = append(gen.orderedIncludes, "string.h")
	gen.includes["stdbool.h"] = true
	gen.orderedIncludes = append(gen.orderedIncludes, "stdbool.h")
	gen.includes["stdint.h"] = true
	gen.orderedIncludes = append(gen.orderedIncludes, "stdint.h")
	gen.includes["assert.h"] = true
	gen.orderedIncludes = append(gen.orderedIncludes, "assert.h")
	// time.h is unconditional: main() seeds rand from time(NULL), and
	// time_now|| reads clock(). Both are C89, safe on every target.
	gen.includes["time.h"] = true
	gen.orderedIncludes = append(gen.orderedIncludes, "time.h")

	// Generate hash map implementation
	gen.writeHashMapImplementation()

	// First pass: scan imports to populate C type definitions BEFORE code generation
	gen.scanImports(ast)

	// Second pass: scan all enums, structs, and constants for forward declaration
	gen.scanTypeDeclarations(ast)
	// A struct:soa field can name a struct declared in another file; now
	// that every type is known, promote the remaining boxed columns.
	gen.promoteSoaStructColumns(ast)
	// Record every flat column type (including struct columns) before the
	// header emits typedefs.
	gen.collectSoaColumnTypes(ast)

	// Method table: user-defined methods (@ (recv T) name, @ T.name) keyed by
	// receiver type, built once from the whole (possibly merged) program AST.
	gen.methodTable = ahoy.CollectMethods(ast)

	// Third pass: check if there's a main function and collect function signatures
	gen.checkForMainFunction(ast)

	// Fourth pass: infer return types for all functions with infer keyword
	gen.inferAllFunctionReturnTypes(ast)

	// Fourth-and-a-half pass: record every function's signature. A `&name`
	// reference to a function defined later in the file needs the parameter
	// types now; recording them only while generating that function's own body
	// produced thunks with no parameters at all, which the C compiler rejected.
	gen.scanFunctionSignatures(ast)

	// Fifth pass: scan variable declarations to populate type information
	// Imported C headers first: the variable-type pre-pass needs to know a
	// callback typedef (LogCallback) before it types a variable holding one.
	gen.scanCHeaderTypes(ast)
	gen.scanVariableTypes(ast)

	// Crash locations are reported relative to the longest common directory
	// of the program's sources, so shipped binaries don't embed absolute
	// build-machine paths (and reports read as engine/core.ahoy:4708).
	gen.crashPathRoot = commonSourceRoot(ast, filename)

	// Sixth pass: infer parameter types from function call sites
	gen.inferParameterTypesFromCalls(ast)

	// Sixth pass: scan for method calls to determine which helper functions we need
	gen.scanForMethodCalls(ast)

	// Sixth-and-a-half pass: scan for function calls to track which functions are actually used
	gen.scanForFunctionCalls(ast)

	// Concurrency pass: find `ahoy f(...)` spawns, then reject shared mutable
	// state that could race. Both use the whole-program AST, so the checks are
	// interprocedural (a task that writes a global through a callee is caught).
	// Alias-return analysis feeds the concurrency checker: a passthrough
	// function can hand a task the caller's array, and the claim must land
	// on the real storage.
	gen.collectFuncBodies(ast)
	gen.scanSpawnUsage(ast)
	SpawnUsed = gen.useSpawn
	if gen.useSpawn {
		CrashLineTracking = false
	}
	if gen.topLevelSpawn {
		// Top-level statements run inside the group declared by the
		// generated main(). Functions save/restore this for their own
		// implicit groups.
		gen.currentGoGroupVar = "__ahoy_go_group_top"
	}
	gen.checkConcurrency(ast)

	// Seventh pass: Generate all type declarations (enums, structs) first
	gen.generateTypeDeclarations(ast)

	// Record function bodies for alias-return analysis (passthrough calls):
	// a callee returning its parameter/global/field aliases it, so callers
	// must not track the result as fresh. Pre-pass covers forward refs.
	gen.collectFuncBodies(ast)

	if gen.topLevelSpawn {
		// Hoist task-handle locals for top-level writer spawns, matching the
		// function-body prologue. They start NULL and are set by the spawn.
		var top []*ahoy.ASTNode
		if ast != nil && ast.Type == ahoy.NODE_PROGRAM {
			for _, c := range ast.Children {
				if c != nil && c.Type != ahoy.NODE_FUNCTION {
					top = append(top, c)
				}
			}
		} else if ast != nil {
			top = append(top, ast)
		}
		gen.currentGoHandles = gen.collectSpawnHandleVars(&ahoy.ASTNode{Type: ahoy.NODE_BLOCK, Children: top})
		for _, h := range gen.currentGoHandles {
			gen.output.WriteString("void* ")
			gen.output.WriteString(h)
			gen.output.WriteString(" = NULL;\n")
		}
	}

	// Top-level variables become persistent package globals. They are
	// declared at file scope and initialized once at the start of ahoy_main.
	gen.collectGlobalVariables(ast)

	// Generate main code (skipping type declarations since they're already generated)
	gen.generateNode(ast)

	// Check if there were any errors
	if gen.hasError {
		return "", nil // Return empty to indicate error
	}

	// Generate type helper function if needed
	gen.writeTypeEnumToStringHelper()

	// Generate built-in type helpers (color, vector2)
	gen.writeBuiltinTypeHelpers()

	// Generate array helper functions if any array methods were used
	gen.writeArrayHelperFunctions()

	// Generate dict helper functions if any dict methods were used
	gen.writeDictHelperFunctions()

	// Generate the math and geometry builtins the program uses
	gen.writeMathHelperFunctions()

	// Generate the fs/path/clock/process stdlib builtins the program uses
	gen.writeFsStdlibHelpers()

	// Generate growable text-builder helpers the program uses
	gen.writeSbStdlibHelpers()

	// Random helpers (rand/rand_range), written once at top level
	gen.writeRandHelperFunctions()

	// Generate string helper functions if any string methods were used
	gen.writeStringHelperFunctions()

	// Generate struct print helper functions
	gen.writeStructHelperFunctions()

	// Generate vector2 and color constructors
	gen.writeTypeConstructors()

	// Generate JSON helper functions if JSON is used
	gen.writeJSONHelperFunctions()

	// Build final output. In multi-TU mode the type/forward-decl portion is
	// also written to gen.header so it can become main.h; the single .c still
	// inlines everything (Phase 1 keeps one TU working) but now also emits
	// main.h alongside for tooling/PCH. Engine headers (glue.h, sdl_platform.h)
	// stay in the .c only.
	var result strings.Builder

	// Fix raylib/raymath include order - raylib.h must come before raymath.h
	// to avoid duplicate Vector2/Vector3/Vector4/Matrix definitions
	// raylib.h defines RL_VECTOR2_TYPE which raymath.h checks before defining types
	gen.reorderRaylibIncludes()

	// Split includes into system (-> header) and engine (-> .c).
	systemIncludes := make([]string, 0)
	engineIncludes := make([]string, 0)
	for _, inc := range gen.orderedIncludes {
		if strings.Contains(inc, "engine/") || strings.Contains(inc, "glue.h") || strings.Contains(inc, "sdl_platform.h") {
			engineIncludes = append(engineIncludes, inc)
		} else {
			systemIncludes = append(systemIncludes, inc)
		}
	}

	// Write header: system includes + types + forward decls.
	gen.header.WriteString("// main.h - shared declarations for multi-TU builds\n")
	gen.header.WriteString("#ifndef AHOY_MAIN_H\n#define AHOY_MAIN_H\n\n")
	// Crash-location tracking globals (defined in main.c via getSignalHandler).
	gen.header.WriteString("extern const char* volatile __ahoy_file;\n")
	gen.header.WriteString("extern volatile int __ahoy_line;\n")
	gen.header.WriteString("extern const char* volatile __ahoy_func;\n\n")
	// Fatal runtime errors (panic, bounds checks) report through this hook so
	// the task runtime can add task/spawn attribution when the failure came
	// from a spawned task. The default (no task runtime) prints and exits.
	gen.header.WriteString("void ahoy_fatal_exit_at(const char* file, int line);\n\n")
	// Arena globals (defined in main.c).
	gen.header.WriteString("typedef struct AhoyArena AhoyArena;\n")
	// tcc (the embedded backend used by `ahoy -r` / bell/run.sh) implements
	// neither _Thread_local nor __thread, and its preprocessor reports a C99
	// __STDC_VERSION__ so the generic fallback used to emit __thread and fail.
	// Give tcc an empty qualifier: its builds were single-threaded before the
	// TLS conversion anyway. gcc/clang keep real thread-local arenas.
	gen.header.WriteString("#if defined(_MSC_VER)\n#define AHOY_TLS __declspec(thread)\n#elif defined(__TINYC__)\n#define AHOY_TLS\n#elif defined(__SEA__)\n// sea has no ELF TLS backend yet; the arena slots go through pthread keys.\n#define AHOY_TLS\n#elif defined(__STDC_VERSION__) && __STDC_VERSION__ >= 201112L\n#define AHOY_TLS _Thread_local\n#else\n#define AHOY_TLS __thread\n#endif\n")
	gen.header.WriteString("#include <stddef.h>\n")
	gen.header.WriteString("typedef struct AhoyArenaBlock AhoyArenaBlock;\n")
	gen.header.WriteString("typedef struct { AhoyArenaBlock* block; size_t used; size_t live; unsigned gen; } AhoyArenaMark;\n")
	gen.header.WriteString("#if defined(__SEA__)\n")
	gen.header.WriteString("// pthread-key-backed thread-local arena pointers (sea backend).\n")
	gen.header.WriteString("void ahoy_sea_tls_init(void);\n")
	gen.header.WriteString("AhoyArena** ahoy_sea_arena_slot(int which);\n")
	gen.header.WriteString("#define __ahoy_current_arena (*ahoy_sea_arena_slot(0))\n")
	gen.header.WriteString("#define __ahoy_frame_arena (*ahoy_sea_arena_slot(1))\n")
	gen.header.WriteString("#define __ahoy_scene_arena (*ahoy_sea_arena_slot(2))\n")
	gen.header.WriteString("#define __ahoy_scene_arena_next (*ahoy_sea_arena_slot(3))\n")
	gen.header.WriteString("#else\n")
	gen.header.WriteString("extern AHOY_TLS AhoyArena* __ahoy_current_arena;\n")
	gen.header.WriteString("extern AHOY_TLS AhoyArena* __ahoy_frame_arena;\n")
	gen.header.WriteString("extern AHOY_TLS AhoyArena* __ahoy_scene_arena;\n")
	gen.header.WriteString("extern AHOY_TLS AhoyArena* __ahoy_scene_arena_next;\n")
	gen.header.WriteString("#endif\n\n")
	// Arena runtime prototypes (definitions live in main.c).
	gen.header.WriteString("AhoyArena* ahoy_arena_new(size_t blockSize);\n")
	gen.header.WriteString("void* ahoy_arena_alloc(AhoyArena* a, size_t size);\n")
	gen.header.WriteString("void* ahoy_arena_calloc(AhoyArena* a, size_t n, size_t size);\n")
	gen.header.WriteString("void* ahoy_arena_realloc(AhoyArena* a, void* ptr, size_t oldSize, size_t newSize);\n")
	gen.header.WriteString("void ahoy_arena_reset(AhoyArena* a);\n")
	gen.header.WriteString("void ahoy_arena_destroy(AhoyArena* a);\n")
	gen.header.WriteString("void ahoy_scene_arena_swap(void);\n")
	gen.header.WriteString("AhoyArenaMark ahoy_arena_mark(AhoyArena* a);\n")
	gen.header.WriteString("void ahoy_arena_rewind(AhoyArena* a, AhoyArenaMark m);\n")
	gen.header.WriteString("char* ahoy_arena_sprintf(AhoyArena* a, const char* fmt, ...);\n")
	gen.header.WriteString("char* ahoy_owned_sprintf(const char* fmt, ...);\n")
	gen.header.WriteString("size_t ahoy_arena_high_water(AhoyArena* a);\n\n")
	for _, include := range systemIncludes {
		if strings.HasSuffix(include, ".h") && (strings.HasPrefix(include, "/") || strings.HasPrefix(include, ".")) {
			gen.header.WriteString("#include \"")
			gen.header.WriteString(include)
			gen.header.WriteString("\"\n")
		} else {
			gen.header.WriteString("#include <")
			gen.header.WriteString(include)
			gen.header.WriteString(">\n")
		}
	}
	gen.header.WriteString("\n")

	// Write .c: include the header, then engine headers.
	result.WriteString("#include \"main.h\"\n\n")
	// Only the owner TU (main.c) compiles implementation headers such as
	// stb_truetype.h (guarded by AHOY_MAIN_TU in sdl_platform.h).
	result.WriteString("#define AHOY_MAIN_TU 1\n")
	for _, include := range engineIncludes {
		if strings.HasSuffix(include, ".h") && (strings.HasPrefix(include, "/") || strings.HasPrefix(include, ".")) {
			result.WriteString("#include \"")
			result.WriteString(include)
			result.WriteString("\"\n")
		} else {
			result.WriteString("#include <")
			result.WriteString(include)
			result.WriteString(">\n")
		}
	}
	result.WriteString("\n")

	// Signal handler stays in .c (definition).
	if gen.enableSignalHandler {
		result.WriteString(gen.getSignalHandler())
		result.WriteString("\n")
	}

	// Arena/array/hashmap impl stay in .c (definitions).
	if ArenaDebug {
		result.WriteString("#define AHOY_ARENA_POISON 1\n")
		result.WriteString("#define AHOY_ARENA_STRICT 1\n")
	}
	// Hot-reload modules must not redefine arena globals (they live in the
	// host). Guard so a module build (-DAHOY_HOT_RELOAD_MODULE) skips them.
	result.WriteString("#ifndef AHOY_HOT_RELOAD_MODULE\n")
	result.WriteString(gen.getArenaImplementation())
	result.WriteString("\n")
	result.WriteString("#endif\n")
	if gen.arrayImpls || gen.useJSON {
		result.WriteString(gen.getArrayImplementation())
		result.WriteString("\n")
	}
	// AhoyValueType enum, AhoyFn, AhoyArray, job prototypes -> header.
	gen.header.WriteString("\n// Value type tracking\n")
	gen.header.WriteString("typedef enum {\n")
	gen.header.WriteString("    AHOY_TYPE_INT,\n")
	gen.header.WriteString("    AHOY_TYPE_STRING,\n")
	gen.header.WriteString("    AHOY_TYPE_FLOAT,\n")
	gen.header.WriteString("    AHOY_TYPE_CHAR,\n")
	gen.header.WriteString("    AHOY_TYPE_STRUCT\n")
	gen.header.WriteString("} AhoyValueType;\n\n")

	gen.header.WriteString(gen.getHashMapDeclarations())
	gen.header.WriteString("\n")
	gen.header.WriteString("// Function values\n")
	gen.header.WriteString("typedef struct {\n")
	gen.header.WriteString("    void (*fn)(void);\n")
	gen.header.WriteString("    void* env;\n")
	gen.header.WriteString("} AhoyFn;\n\n")
	gen.header.WriteString("// Array Helper Structure (forward declaration)\n")
	gen.header.WriteString("typedef struct AhoyArray AhoyArray;\n")
	// Non-owning window over an array or a flat SoA column. The backing
	// storage stays owned by whoever created it; a view stores the root,
	// a start offset and a length. kind selects which pointer is valid.
	gen.header.WriteString("enum { AHOY_VIEW_ARRAY = 0, AHOY_VIEW_F64 = 1, AHOY_VIEW_F32 = 2, AHOY_VIEW_I32 = 3, AHOY_VIEW_STR = 4, AHOY_VIEW_STRUCT = 5 };\n")
	gen.header.WriteString("typedef struct { AhoyArray* arr; void* data; int kind; int start; int length; } AhoyView;\n")
	if gen.arrayImpls || len(gen.arrayMethods) > 0 {
		gen.header.WriteString("// Array Helper Structure\n")
		gen.header.WriteString("struct AhoyArray {\n")
		gen.header.WriteString("    intptr_t* data;\n")
		gen.header.WriteString("    AhoyValueType* types;\n")
		gen.header.WriteString("    int length;\n")
		gen.header.WriteString("    int capacity;\n")
		gen.header.WriteString("    int is_typed;\n")
		gen.header.WriteString("    AhoyValueType element_type;\n")
		gen.header.WriteString("};\n\n")
		gen.header.WriteString("void ahoy_arena_array_register(AhoyArray* arr, AhoyArena* arena);\n")
		gen.header.WriteString("void ahoy_arena_array_unregister(AhoyArray* arr);\n")
		gen.header.WriteString("AhoyArena* ahoy_arena_array_arena(AhoyArray* arr);\n")
	}
	gen.header.WriteString("// Job system prototypes\n")

	// Flat buffer typedefs (AhoyBufferF32/I32) - needed by structs that use
	// buffer[f32]/buffer[int] fields (e.g. NodeSwarm).
	gen.header.WriteString("// Flat buffer (buffer[f32]): contiguous float32 storage\n")
	gen.header.WriteString("typedef struct {\n")
	gen.header.WriteString("    int length;\n")
	gen.header.WriteString("    float data[];\n")
	gen.header.WriteString("} AhoyBufferF32;\n")
	gen.header.WriteString("// Flat buffer (buffer[i32]): contiguous int32 storage\n")
	gen.header.WriteString("typedef struct {\n")
	gen.header.WriteString("    int length;\n")
	gen.header.WriteString("    int32_t data[];\n")
	gen.header.WriteString("} AhoyBufferI32;\n\n")
	// Flat growable columns (struct:soa numeric fields). A column owns its
	// data; .push grows it by doubling, .clear only resets length.
	gen.header.WriteString("// Flat growable SoA columns\n")
	gen.header.WriteString("typedef struct { double* data; int length; int capacity; } AhoyColF64;\n")
	gen.header.WriteString("typedef struct { float* data; int length; int capacity; } AhoyColF32;\n")
	gen.header.WriteString("typedef struct { int32_t* data; int length; int capacity; } AhoyColI32;\n")
	gen.header.WriteString("typedef struct { char** data; int length; int capacity; } AhoyColStr;\n")
	// Struct columns are defined after the struct declarations below; the
	// container structs only need the pointer, so forward-declare the tag.
	soaElemCols := make([]string, 0, len(gen.soaColTypes))
	for elem := range gen.soaColTypes {
		soaElemCols = append(soaElemCols, elem)
	}
	sort.Strings(soaElemCols)
	for _, elem := range soaElemCols {
		gen.header.WriteString("typedef struct AhoyCol_")
		gen.header.WriteString(cIdent(elem))
		gen.header.WriteString(" AhoyCol_")
		gen.header.WriteString(cIdent(elem))
		gen.header.WriteString(";\n")
	}
	gen.header.WriteString("\n")
	gen.header.WriteString("typedef struct AhoyPool AhoyPool;\n")
	gen.header.WriteString("typedef struct AhoyJob AhoyJob;\n")
	gen.header.WriteString("AhoyPool* ahoy_jobs_new(int count);\n")
	gen.header.WriteString("AhoyJob* ahoy_jobs_submit(AhoyPool* pool, AhoyFn fn, intptr_t arg);\n")
	gen.header.WriteString("intptr_t ahoy_jobs_wait(AhoyJob* job);\n")
	gen.header.WriteString("intptr_t ahoy_jobs_result(AhoyJob* job);\n")
	gen.header.WriteString("int ahoy_jobs_done(AhoyJob* job);\n")
	gen.header.WriteString("int ahoy_jobs_drain(AhoyPool* pool, AhoyFn handler, intptr_t context);\n")
	gen.header.WriteString("void ahoy_jobs_stop(AhoyPool* pool);\n")
	gen.header.WriteString("void ahoy_jobs_destroy(AhoyPool* pool);\n")
	gen.header.WriteString("void ahoy_jobs_run(AhoyPool* pool, AhoyFn fn, intptr_t a0, intptr_t a1, intptr_t a2, intptr_t a3, int kind);\n")
	gen.header.WriteString("void ahoy_parloop(int lo, int hi, int count, AhoyFn fn, intptr_t ctx);\n")
	gen.header.WriteString("int ahoy_parloop_retry(int lo, int hi, int count, AhoyFn fn, intptr_t ctx, int attempts);\n")
	gen.header.WriteString("void* ahoy_jobs_go(AhoyPool* pool, AhoyFn fn, intptr_t a0, intptr_t a1, intptr_t a2, intptr_t a3, int kind);\n")
	gen.header.WriteString("void ahoy_jobs_join(void* handle);\n")
	gen.header.WriteString("int ahoy_jobs_count(AhoyPool* pool);\n")
	gen.header.WriteString("void ahoy_job_ret(void* job, int kind, intptr_t v);\n")
	gen.header.WriteString("intptr_t ahoy_jobs_last_ptr(AhoyPool* pool);\n")
	gen.header.WriteString("intptr_t ahoy_jobs_last_bits(AhoyPool* pool);\n")
	gen.header.WriteString("double ahoy_jobs_last_float(AhoyPool* pool);\n")
	gen.header.WriteString("intptr_t ahoy_jobs_last_int(AhoyPool* pool);\n\n")

	if gen.useSpawn {
		gen.header.WriteString("// ahoy task runtime (implicit wait groups)\n")
		// The group is a complete type in the header: spawning functions
		// declare one on the stack in their own TU (multi-TU builds compile
		// that TU against main.h, not against main.c).
		gen.header.WriteString("struct AhoyGoTask;\n")
		gen.header.WriteString("typedef struct AhoyGoGroup {\n")
		gen.header.WriteString("    long count;\n")
		gen.header.WriteString("    struct AhoyGoGroup* parent;\n")
		gen.header.WriteString("    struct AhoyGoTask* all_tasks; /* held until the group joins */\n")
		gen.header.WriteString("    int failed;                 /* a task hit a fatal error */\n")
		gen.header.WriteString("    int cancelled;              /* stop starting queued tasks */\n")
		gen.header.WriteString("    struct AhoyGoTask* failure_task;\n")
		gen.header.WriteString("} AhoyGoGroup;\n")
		gen.header.WriteString("typedef void (*AhoyGoFn)(void*);\n")
		gen.header.WriteString("void ahoy_go_init(void);\n")
		gen.header.WriteString("void ahoy_go_shutdown(void);\n")
		gen.header.WriteString("void ahoy_go_enter(AhoyGoGroup* g);\n")
		gen.header.WriteString("void ahoy_go_leave(void);\n")
		gen.header.WriteString("void ahoy_go_join_current(void);\n")
		gen.header.WriteString("void ahoy_go_wait_current(long long ms, const char* file, int line);\n")
		gen.header.WriteString("void ahoy_go_cancel_current(void);\n")
		gen.header.WriteString("void ahoy_go_wait_handles(void** handles, int n);\n")
		gen.header.WriteString("void* ahoy_go_submit(AhoyGoFn fn, void* env, const char* name, const char* file, int line);\n")
		gen.header.WriteString("void* ahoy_go_submit_deps(AhoyGoFn fn, void* env, void** deps, int ndeps, const char* name, const char* file, int line);\n")
		gen.header.WriteString("char* ahoy_go_tasks_report(void);\n")
		gen.header.WriteString("int ahoy_go_task_count(void);\n")
		gen.header.WriteString("char* ahoy_go_strdup(const char* s);\n")
		gen.header.WriteString("int ahoy_go_worker_count(void);\n\n")
	}

	// Array helper prototypes -> header (definitions already in funcDecls)
	if gen.arrayImpls || len(gen.arrayMethods) > 0 {
		if gen.arrayMethods["push"] {
			gen.header.WriteString("AhoyArray* ahoy_array_push(AhoyArray* arr, intptr_t value, AhoyValueType type);\n")
		}
		if gen.arrayMethods["pop"] {
			gen.header.WriteString("intptr_t ahoy_array_pop(AhoyArray* arr);\n")
		}
		if gen.arrayMethods["length"] {
			gen.header.WriteString("int ahoy_array_length(AhoyArray* arr);\n")
		}
		if gen.arrayMethods["fill"] {
			gen.header.WriteString("AhoyArray* ahoy_array_fill(AhoyArray* arr, intptr_t value, AhoyValueType type, int count);\n")
		}
		if gen.arrayMethods["remove"] {
			gen.header.WriteString("AhoyArray* ahoy_array_remove(AhoyArray* arr, int index);\n")
		}
		if gen.arrayMethods["total"] {
			gen.header.WriteString("int ahoy_array_total(AhoyArray* arr);\n")
		}
		if gen.arrayMethods["has"] {
			gen.header.WriteString("int ahoy_array_has(AhoyArray* arr, intptr_t value, AhoyValueType vtype);\n")
		}
		if gen.arrayMethods["sort"] {
			gen.header.WriteString("AhoyArray* ahoy_array_sort(AhoyArray* arr);\n")
		}
	}
	gen.header.WriteString("\n")

	// Types + forward decls -> header (and .c includes header, so fine).
	gen.header.WriteString("// Enum declarations\n")
	if gen.enumDecls.Len() > 0 {
		gen.header.WriteString(gen.enumDecls.String())
		gen.header.WriteString("\n")
	}
	gen.header.WriteString("// Struct declarations\n")
	gen.header.WriteString(gen.structDecls.String())
	gen.header.WriteString("\n")
	// Complete struct-column definitions now that every element type is
	// declared. Values are stored inline; the column owns the buffer only.
	if len(soaElemCols) > 0 {
		gen.header.WriteString("// SoA struct columns\n")
		for _, elem := range soaElemCols {
			ct := gen.soaColTypes[elem]
			ident := cIdent(elem)
			gen.header.WriteString("struct AhoyCol_")
			gen.header.WriteString(ident)
			gen.header.WriteString(" { ")
			gen.header.WriteString(ct)
			gen.header.WriteString("* data; int length; int capacity; };\n")
		}
		gen.header.WriteString("\n")
	}
	if gen.funcReturnStructs.Len() > 0 {
		gen.header.WriteString("// Return type structs for multi-return functions\n")
		gen.header.WriteString(gen.funcReturnStructs.String())
		gen.header.WriteString("\n")
	}
	if gen.funcForwardDecls.Len() > 0 {
		gen.header.WriteString("// User function forward declarations\n")
		gen.header.WriteString(gen.funcForwardDecls.String())
		gen.header.WriteString("\n")
	}

	// Closure thunks stay in .c (definitions); header gets nothing for them.

	// Constant getters: keep static inline in header (duplicated but inline).
	if len(gen.globalConstantGetters) > 0 {
		gen.header.WriteString("// Internal storage for constant values\n")
		for _, name := range gen.globalConstantGetterOrder {
			info := gen.globalConstantGetters[name]
			gen.header.WriteString("static ")
			gen.header.WriteString(info.CType)
			gen.header.WriteString(" _const_")
			gen.header.WriteString(name)
			gen.header.WriteString(" = ")
			gen.header.WriteString(info.InitValue)
			gen.header.WriteString(";\n")
		}
		gen.header.WriteString("\n// Getter functions for constants\n")
		for _, name := range gen.globalConstantGetterOrder {
			info := gen.globalConstantGetters[name]
			gen.header.WriteString("static inline ")
			gen.header.WriteString(info.CType)
			gen.header.WriteString(" get_")
			gen.header.WriteString(name)
			gen.header.WriteString("(void) { return _const_")
			gen.header.WriteString(name)
			gen.header.WriteString("; }\n")
		}
		gen.header.WriteString("\n")
	}

	// Constant decls (non-hot-reload) stay in .c.
	if gen.constantDecls.Len() > 0 {
		result.WriteString("// Global constants\n")
		result.WriteString(gen.constantDecls.String())
		result.WriteString("\n")
	}

	// Closure thunks (definitions) go to the header as static, so every TU
	// that references a lambda/ref thunk can see it (multi-TU).
	if gen.closureDecls.Len() > 0 {
		gen.header.WriteString("// Function values (lambdas and function references)\n")
		gen.header.WriteString(gen.closureDecls.String())
		gen.header.WriteString("\n")
	}

	// Forward declarations for fs/path/clock/process stdlib (static, so static
	// prototypes). These must precede their definitions in funcDecls.
	if gen.fsBuiltins["path_join"] {
		gen.header.WriteString("char* ahoy_std_path_join(const char* a, const char* b);\n")
	}
	if gen.fsBuiltins["path_parent"] {
		gen.header.WriteString("char* ahoy_std_path_parent(const char* path);\n")
	}
	if gen.fsBuiltins["path_name"] {
		gen.header.WriteString("char* ahoy_std_path_name(const char* path);\n")
	}
	if gen.fsBuiltins["path_ends_with"] {
		gen.header.WriteString("int ahoy_std_path_ends_with(const char* path, const char* suffix);\n")
	}
	if gen.fsBuiltins["fs_exists"] {
		gen.header.WriteString("int ahoy_std_fs_exists(const char* path);\n")
	}
	if gen.fsBuiltins["fs_is_dir"] {
		gen.header.WriteString("int ahoy_std_fs_is_dir(const char* path);\n")
	}
	if gen.fsBuiltins["fs_mkdir"] {
		gen.header.WriteString("int ahoy_std_fs_mkdir(const char* path);\n")
	}
	if gen.fsBuiltins["fs_mkdirp"] {
		gen.header.WriteString("int ahoy_std_fs_mkdirp(const char* path);\n")
	}
	if gen.fsBuiltins["fs_write"] {
		gen.header.WriteString("int ahoy_std_fs_write(const char* path, const char* text);\n")
	}
	if gen.fsBuiltins["fs_remove"] {
		gen.header.WriteString("int ahoy_std_fs_remove(const char* path);\n")
	}
	if gen.fsBuiltins["fs_copy"] {
		gen.header.WriteString("int ahoy_std_fs_copy(const char* src, const char* dst);\n")
	}
	if gen.fsBuiltins["fs_rename"] {
		gen.header.WriteString("int ahoy_std_fs_rename(const char* from, const char* to);\n")
	}
	if gen.fsBuiltins["fs_list"] {
		gen.header.WriteString("AhoyArray* ahoy_std_fs_list(const char* dir);\n")
	}
	if gen.fsBuiltins["fs_mtime"] {
		gen.header.WriteString("int ahoy_std_fs_mtime(const char* path);\n")
	}
	if gen.fsBuiltins["fs_read_text"] {
		gen.header.WriteString("char* ahoy_std_fs_read_text(const char* path);\n")
	}
	if gen.fsBuiltins["fs_read_bytes"] {
		gen.header.WriteString("AhoyArray* ahoy_std_fs_read_bytes(const char* path);\n")
	}
	if gen.fsBuiltins["fs_write_bytes"] {
		gen.header.WriteString("int ahoy_std_fs_write_bytes(const char* path, AhoyArray* bytes);\n")
	}
	if gen.fsBuiltins["bytes_to_string"] {
		gen.header.WriteString("char* ahoy_std_bytes_to_string(AhoyArray* bytes);\n")
	}
	if gen.fsBuiltins["string_to_bytes"] {
		gen.header.WriteString("AhoyArray* ahoy_std_string_to_bytes(const char* text);\n")
	}
	if gen.fsBuiltins["exec_capture"] {
		gen.header.WriteString("char* ahoy_std_exec_capture(const char* cmd);\n")
	}
	if gen.fsBuiltins["shell_quote"] {
		gen.header.WriteString("char* ahoy_std_shell_quote(const char* text);\n")
	}
	if gen.fsBuiltins["clipboard_set"] {
		gen.header.WriteString("void ahoy_std_clipboard_set(const char* text);\n")
	}
	if gen.fsBuiltins["env_get"] {
		gen.header.WriteString("char* ahoy_std_env_get(const char* name);\n")
	}
	if gen.fsBuiltins["ptr_u8_at"] {
		gen.header.WriteString("int ahoy_std_ptr_u8_at(void* p, int i);\n")
	}
	if gen.fsBuiltins["ptr_set_u8"] {
		gen.header.WriteString("void ahoy_std_ptr_set_u8(void* p, int i, int v);\n")
	}
	if gen.fsBuiltins["ptr_i32_at"] {
		gen.header.WriteString("int ahoy_std_ptr_i32_at(void* p, int i);\n")
	}
	if gen.fsBuiltins["ptr_set_i32"] {
		gen.header.WriteString("void ahoy_std_ptr_set_i32(void* p, int i, int v);\n")
	}
	if gen.fsBuiltins["ptr_f32_at"] {
		gen.header.WriteString("float ahoy_std_ptr_f32_at(void* p, int i);\n")
	}
	if gen.fsBuiltins["ptr_set_f32"] {
		gen.header.WriteString("void ahoy_std_ptr_set_f32(void* p, int i, float v);\n")
	}
	if gen.fsBuiltins["ptr_str_at"] {
		gen.header.WriteString("char* ahoy_std_ptr_str_at(void* p, int i);\n")
	}
	if gen.fsBuiltins["clock_string"] {
		gen.header.WriteString("char* ahoy_std_clock_string(void);\n")
	}
	if gen.fsBuiltins["clock_ms"] {
		gen.header.WriteString("double ahoy_std_clock_ms(void);\n")
	}
	if gen.fsBuiltins["cwd"] {
		gen.header.WriteString("char* ahoy_std_cwd(void);\n")
	}
	if gen.fsBuiltins["exe_dir"] {
		gen.header.WriteString("char* ahoy_std_exe_dir(void);\n")
	}
	if gen.fsBuiltins["spawn_detached"] {
		gen.header.WriteString("int ahoy_std_spawn_detached(const char* cmd);\n")
	}
	if gen.fsBuiltins["pid_alive"] {
		gen.header.WriteString("int ahoy_std_pid_alive(int pid);\n")
	}
	if gen.fsBuiltins["proc_kill"] {
		gen.header.WriteString("int ahoy_std_proc_kill(int pid);\n")
	}
	if gen.fsBuiltins["open_folder"] {
		gen.header.WriteString("int ahoy_std_open_folder(const char* path);\n")
	}
	if gen.sbBuiltins["sb_add"] || gen.sbBuiltins["sb_add_int"] || gen.sbBuiltins["sb_add_float"] {
		gen.header.WriteString("void ahoy_std_sb_add(int h, const char* text);\n")
	}
	for _, name := range []string{"sb_new", "sb_add_int", "sb_add_float", "sb_text", "sb_length", "sb_clear", "sb_free", "sb_save"} {
		if gen.sbBuiltins[name] {
			switch name {
			case "sb_new", "sb_text":
				if name == "sb_new" {
					gen.header.WriteString("int ahoy_std_sb_new(void);\n")
				} else {
					gen.header.WriteString("char* ahoy_std_sb_text(int h);\n")
				}
			case "sb_add":
				gen.header.WriteString("void ahoy_std_sb_add(int h, const char* text);\n")
			case "sb_add_int":
				gen.header.WriteString("void ahoy_std_sb_add_int(int h, int value);\n")
			case "sb_add_float":
				gen.header.WriteString("void ahoy_std_sb_add_float(int h, double value);\n")
			case "sb_length":
				gen.header.WriteString("int ahoy_std_sb_length(int h);\n")
			case "sb_clear":
				gen.header.WriteString("void ahoy_std_sb_clear(int h);\n")
			case "sb_free":
				gen.header.WriteString("void ahoy_std_sb_free(int h);\n")
			case "sb_save":
				gen.header.WriteString("int ahoy_std_sb_save(int h, const char* path);\n")
			}
		}
	}
	gen.header.WriteString("\n")

	// Function implementations stay in .c.
	result.WriteString(gen.funcDecls.String())
	result.WriteString("\n")

	// Job runtime stays in .c.
	if gen.useJobs {
		result.WriteString(getJobRuntime())
		result.WriteString("\n")
	}

	// ahoy task runtime stays in .c. Only programs that spawn pay for it.
	if gen.useSpawn {
		result.WriteString(getGoRuntime())
		result.WriteString("\n")
	}

	// main() stays in .c.
	if gen.hasMainFunc {
		result.WriteString("#line 1 \"<ahoy-generated>\"\n")
		result.WriteString("int main() {\n")
		result.WriteString("    srand((unsigned)time(NULL));\n")
		if gen.enableSignalHandler {
			result.WriteString("    ahoy_setup_signal_handlers();\n")
		}
		result.WriteString("#if defined(__SEA__)\n    ahoy_sea_tls_init();\n#endif\n")
		if gen.useSpawn {
			result.WriteString("    ahoy_go_init();\n")
		}
		result.WriteString("    ahoy_main();\n")
		if gen.useSpawn {
			result.WriteString("    ahoy_go_shutdown();\n")
		}
		result.WriteString("    return 0;\n")
		result.WriteString("}\n")
	} else {
		// Phase 6: top-level programs (no @ main) run directly in int main().
		// They need the same region lifecycle as functions: frame/scene arenas
		// plus the watermark mark stack, otherwise loops/blocks emit
		// __ahoy_marks rewinds with no array (undeclared identifier) and
		// arena allocs dereference NULL arenas.
		result.WriteString("#line 1 \"<ahoy-generated>\"\n")
		result.WriteString("int main() {\n")
		result.WriteString("    srand((unsigned)time(NULL));\n")
		if gen.enableSignalHandler {
			result.WriteString("    ahoy_setup_signal_handlers();\n")
		}
		result.WriteString("#if defined(__SEA__)\n    ahoy_sea_tls_init();\n#endif\n")
		if gen.useSpawn {
			result.WriteString("    ahoy_go_init();\n")
		}
		result.WriteString("    __ahoy_frame_arena = ahoy_arena_new(1 << 16);\n")
		result.WriteString("    __ahoy_scene_arena = ahoy_arena_new(1 << 20);\n")
		result.WriteString("    __ahoy_scene_arena_next = ahoy_arena_new(1 << 20);\n")
		if gen.arenaMarksEnabled {
			result.WriteString("    AhoyArenaMark __ahoy_marks[256];\n")
			result.WriteString("    __ahoy_marks[0] = ahoy_arena_mark(__ahoy_frame_arena);\n")
		}
		if gen.topLevelSpawn {
			result.WriteString("    AhoyGoGroup __ahoy_go_group_top;\n")
			result.WriteString("    ahoy_go_enter(&__ahoy_go_group_top);\n")
		}
		if len(gen.topLevelResultFrees) > 0 {
			gen.output.WriteString("    ahoy_go_join_current();\n")
			gen.output.WriteString(gen.goHandleClearCode("    "))
			for _, v := range gen.topLevelResultFrees {
				gen.output.WriteString(gen.generateFreeCodeForVar(v.name, v.typ))
			}
		}
		result.WriteString(gen.output.String())
		if gen.topLevelSpawn {
			result.WriteString("    ahoy_go_leave();\n")
		}
		if gen.arenaMarksEnabled {
			result.WriteString("    ahoy_arena_rewind(__ahoy_frame_arena, __ahoy_marks[0]);\n")
		}
		if ArenaDebug {
			result.WriteString("    fprintf(stderr, \"[ahoy-memory] frame high-water: %zu bytes; scene high-water: %zu bytes\\n\", ahoy_arena_high_water(__ahoy_frame_arena), ahoy_arena_high_water(__ahoy_scene_arena));\n")
		}
		result.WriteString("    ahoy_arena_destroy(__ahoy_frame_arena); __ahoy_frame_arena = NULL;\n")
		result.WriteString("    ahoy_arena_destroy(__ahoy_scene_arena); __ahoy_scene_arena = NULL;\n")
		result.WriteString("    ahoy_arena_destroy(__ahoy_scene_arena_next); __ahoy_scene_arena_next = NULL;\n")
		if gen.useSpawn {
			result.WriteString("    ahoy_go_shutdown();\n")
		}
		result.WriteString("    return 0;\n")
		result.WriteString("}\n")
	}

	if gen.globalExterns.Len() > 0 {
		gen.header.WriteString("\n// package globals\n")
		gen.header.WriteString(gen.globalExterns.String())
	}
	gen.header.WriteString("#endif // AHOY_MAIN_H\n")

	files := make(map[string]string)
	files["main.h"] = gen.header.String()

	// main.c: shared runtime + helpers + main().
	files["main.c"] = result.String()

	// Per-source-file TUs (multi-TU mode only).
	if !singleTU && gen.fileFuncDecls != nil {
		for src, b := range gen.fileFuncDecls {
			if b == nil || b.Len() == 0 {
				continue
			}
			slug := slugForSource(src)
			var per strings.Builder
			per.WriteString("#include \"main.h\"\n\n")
			for _, inc := range engineIncludes {
				if strings.HasSuffix(inc, ".h") && (strings.HasPrefix(inc, "/") || strings.HasPrefix(inc, ".")) {
					per.WriteString("#include \"")
					per.WriteString(inc)
					per.WriteString("\"\n")
				} else {
					per.WriteString("#include <")
					per.WriteString(inc)
					per.WriteString(">\n")
				}
			}
			per.WriteString("\n")
			per.WriteString(b.String())
			per.WriteString("\n")
			files["main_"+slug+".c"] = per.String()
		}
	}

	return gen.header.String(), files
}

func slugForSource(path string) string {
	base := filepath.Base(path)
	name := strings.TrimSuffix(base, filepath.Ext(base))
	var sb strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			sb.WriteRune(r)
		} else {
			sb.WriteRune('_')
		}
	}
	slug := sb.String()
	if slug == "" {
		slug = "file"
	}
	return strings.ToLower(slug)
}

func (gen *CodeGenerator) getArrayImplementation() string {
	return `
// Dynamic Array Implementation
typedef struct {
    void** data;
    int size;
    int capacity;
} DynamicArray;

DynamicArray* createArray(int initialCapacity) {
    DynamicArray* arr = malloc(sizeof(DynamicArray));
    arr->data = malloc(sizeof(void*) * initialCapacity);
    arr->size = 0;
    arr->capacity = initialCapacity;
    return arr;
}

void arrayPush(DynamicArray* arr, void* value) {
    if (arr->size >= arr->capacity) {
        arr->capacity *= 2;
        arr->data = realloc(arr->data, sizeof(void*) * arr->capacity);
    }
    arr->data[arr->size++] = value;
}

void* arrayGet(DynamicArray* arr, int index) {
    if (index >= 0 && index < arr->size) {
        return arr->data[index];
    }
    return NULL;
}

void arraySet(DynamicArray* arr, int index, void* value) {
    if (index >= 0 && index < arr->size) {
        arr->data[index] = value;
    }
}

void freeArray(DynamicArray* arr) {
    free(arr->data);
    free(arr);
}
`
}

func (gen *CodeGenerator) getArenaImplementation() string {
	return `
// Automatic memory arena (region) implementation.
//
// Ownership rule (unified plan): every allocation has ONE owner —
// arena-owned values are never individually freed, owned-heap values
// are freed by autofree/manual free. Codegen must never emit free()
// for an arena pointer. When the owner is unknown, fall back to
// owned heap (malloc). See ahoy/docs/MEMORY_OWNERSHIP.md.
#define AHOY_ARENA_ALIGN 16
#include <stdarg.h>
typedef struct AhoyArenaBlock {
    struct AhoyArenaBlock* next;
    size_t used;
    size_t cap;
    /* Pad the header to a multiple of AHOY_ARENA_ALIGN so data[] starts
       aligned: without this the 24-byte header puts data at 8 mod 16. */
    size_t _rsvd;
    char data[];
} AhoyArenaBlock;

typedef struct AhoyArena {
    AhoyArenaBlock* current;
    size_t blockSize;
    size_t highWater; // max bytes held across resets (debug via -show_leaks)
    size_t live;      // bytes live under the current mark stack
    unsigned gen;     // bumped by reset; marks carry their gen
} AhoyArena;

static AhoyArenaBlock* ahoy_arena_new_block(size_t cap) {
    if (cap > (size_t)-1 - sizeof(AhoyArenaBlock)) abort(); /* overflow */
    AhoyArenaBlock* b = (AhoyArenaBlock*)malloc(sizeof(AhoyArenaBlock) + cap);
    if (!b) abort();
    b->next = NULL;
    b->used = 0;
    b->cap = cap;
    return b;
}

// Global current arena used by compiler-routed allocations.
// Declared early: helpers below reference it. Thread-local (phase 6).
#if defined(__SEA__)
// sea has no ELF TLS yet. pthread keys give the same per-thread semantics
// (and are what the ahoy task runtime already uses for its wait-group
// pointer), without requiring a TLS code model in the backend.
#include <pthread.h>
typedef struct { AhoyArena* slot[4]; } AhoySeaArenaSlots;
static pthread_key_t __ahoy_sea_arena_key;
static int __ahoy_sea_arena_key_ready = 0;
void ahoy_sea_tls_init(void) {
    if (!__ahoy_sea_arena_key_ready) {
        pthread_key_create(&__ahoy_sea_arena_key, NULL);
        __ahoy_sea_arena_key_ready = 1;
    }
}
AhoyArena** ahoy_sea_arena_slot(int which) {
    AhoySeaArenaSlots* s;
    if (which < 0 || which > 3) which = 0;
    if (!__ahoy_sea_arena_key_ready) ahoy_sea_tls_init();
    s = (AhoySeaArenaSlots*)pthread_getspecific(__ahoy_sea_arena_key);
    if (s == NULL) {
        s = (AhoySeaArenaSlots*)calloc(1, sizeof(AhoySeaArenaSlots));
        pthread_setspecific(__ahoy_sea_arena_key, s);
    }
    return &s->slot[which];
}
#else
AHOY_TLS AhoyArena* __ahoy_current_arena = NULL;
// Global frame + scene arenas. NULL until created by ahoy_main / scene hooks.
AHOY_TLS AhoyArena* __ahoy_frame_arena = NULL;
AHOY_TLS AhoyArena* __ahoy_scene_arena = NULL;
AHOY_TLS AhoyArena* __ahoy_scene_arena_next = NULL;
#endif

/* Fatal runtime errors (panic, bounds checks) all funnel through here so the
 * task runtime can attribute them: a spawned task knows its function name and
 * spawn site, and installs a hook at ahoy_go_init. Without that runtime this
 * just flushes and exits, exactly like the direct exit(1) it replaces. */
typedef void (*AhoyFatalTaskHook)(const char* file, int line);
static AhoyFatalTaskHook __ahoy_fatal_task_hook = NULL;

void ahoy_fatal_exit_at(const char* file, int line) {
    fflush(stdout);
    if (__ahoy_fatal_task_hook != NULL) {
        __ahoy_fatal_task_hook(file, line);
    } else if (file != NULL) {
        fprintf(stderr, "\nFATAL: runtime error at %s:%d\n", file, line);
    }
    fflush(stderr);
    exit(1);
}

AhoyArena* ahoy_arena_new(size_t blockSize) {
    AhoyArena* a = (AhoyArena*)malloc(sizeof(AhoyArena));
    a->blockSize = blockSize > 0 ? blockSize : (1 << 16);
    a->current = ahoy_arena_new_block(a->blockSize);
    a->highWater = 0;
    a->live = 0;
    a->gen = 1;
    return a;
}

void* ahoy_arena_alloc(AhoyArena* a, size_t size) {
    if (a == NULL || a->current == NULL) {
#ifdef AHOY_ARENA_STRICT
        fprintf(stderr, "ahoy: arena allocation with no arena\\n");
        abort();
#else
        return malloc(size);
#endif
    }
    size_t aligned = (size + (AHOY_ARENA_ALIGN - 1)) & ~(size_t)(AHOY_ARENA_ALIGN - 1);
    if (aligned < size) abort();                 /* overflow */
    if (aligned > a->current->cap - a->current->used) {
        size_t cap = a->blockSize;
        if (aligned > cap) cap = aligned;
        AhoyArenaBlock* nb = ahoy_arena_new_block(cap);
        nb->next = a->current;
        a->current = nb;
    }
    void* p = a->current->data + a->current->used;
    a->current->used += aligned;
    a->live += aligned;
    if (a->live > a->highWater) a->highWater = a->live;
    return p;
}

void* ahoy_arena_calloc(AhoyArena* a, size_t n, size_t size) {
    if (size != 0 && n > (size_t)-1 / size) abort();
    size_t total = n * size;
    void* p = ahoy_arena_alloc(a, total);
    memset(p, 0, total);
    return p;
}

void* ahoy_arena_realloc(AhoyArena* a, void* ptr, size_t oldSize, size_t newSize) {
    if (newSize == 0) return NULL;
    if (oldSize > (size_t)-1 - (AHOY_ARENA_ALIGN - 1)) abort(); /* overflow */
    if (newSize > (size_t)-1 - (AHOY_ARENA_ALIGN - 1)) abort(); /* overflow */
    if (a && a->current && ptr) {
        size_t oldAligned = (oldSize + (AHOY_ARENA_ALIGN - 1)) & ~(size_t)(AHOY_ARENA_ALIGN - 1);
        size_t newAligned = (newSize + (AHOY_ARENA_ALIGN - 1)) & ~(size_t)(AHOY_ARENA_ALIGN - 1);
        char* end = (char*)ptr + oldAligned;
        if ((char*)ptr >= a->current->data &&
            end == a->current->data + a->current->used) {
            size_t base = a->current->used - oldAligned;
            if (base + newAligned <= a->current->cap) {
                a->current->used = base + newAligned;
                if (newAligned >= oldAligned) a->live += newAligned - oldAligned;
                else a->live -= oldAligned - newAligned;
                if (a->live > a->highWater) a->highWater = a->live;
                return ptr;
            }
        }
    }
    void* np = ahoy_arena_alloc(a, newSize);
    if (ptr && oldSize) memcpy(np, ptr, oldSize < newSize ? oldSize : newSize);
    return np;
}

void ahoy_arena_reset(AhoyArena* a) {
    if (a == NULL || a->current == NULL) return;
    AhoyArenaBlock* b = a->current;
    while (b != NULL) {
#ifdef AHOY_ARENA_POISON
        memset(b->data, 0xAB, b->used);
#endif
        b->used = 0;
        b = b->next;
    }
    a->live = 0;
    a->gen++;
}

/* Forward declaration for the array side table (defined below): destroy
   drops entries for the arena being torn down. */
typedef struct AhoyArenaArrayEntry AhoyArenaArrayEntry;
void ahoy_arena_arrays_drop_arena(AhoyArena* a);

void ahoy_arena_destroy(AhoyArena* a) {
    if (a == NULL) return;
    AhoyArenaBlock* b = a->current;
    while (b != NULL) {
        AhoyArenaBlock* n = b->next;
        free(b);
        b = n;
    }
    /* Drop side-table entries for this arena. Without this the per-array
       entries leak once per arena-allocated array. */
    ahoy_arena_arrays_drop_arena(a);
    free(a);
}

/* Double-buffered scene arenas (phase 6): swap current/next, then reset the
   old current (now next) so it can be reused for the next scene. Call only
   after the old scene's Owned teardown is complete. */
void ahoy_scene_arena_swap(void) {
    AhoyArena* old = __ahoy_scene_arena;
    __ahoy_scene_arena = __ahoy_scene_arena_next;
    __ahoy_scene_arena_next = old;
    if (__ahoy_scene_arena_next) ahoy_arena_reset(__ahoy_scene_arena_next);
}

/* Side table (phase 5): maps an arena-allocated AhoyArray* to its arena so
   push can grow it without libc realloc (which would corrupt arena memory).
   Per-thread (TLS): workers register into their own list. Entries are
   removed when an array shell is freed and dropped wholesale when their
   arena is destroyed. NOTE: scope rewinds reuse shell memory without
   pruning — safe while the frame arena is the only allocating arena;
   revisit when scene routing lands (a second allocating arena makes a
   stale entry return the wrong arena). */
typedef struct AhoyArenaArrayEntry {
    AhoyArray* arr;
    AhoyArena* arena;
    struct AhoyArenaArrayEntry* next;
} AhoyArenaArrayEntry;

#if defined(__SEA__)
#include <pthread.h>
static pthread_key_t __ahoy_sea_arrays_key;
static pthread_once_t __ahoy_sea_arrays_once = PTHREAD_ONCE_INIT;
static void __ahoy_sea_arrays_key_init(void) {
    pthread_key_create(&__ahoy_sea_arrays_key, NULL);
}
AhoyArenaArrayEntry** ahoy_sea_arena_arrays_slot(void) {
    AhoyArenaArrayEntry** p;
    pthread_once(&__ahoy_sea_arrays_once, __ahoy_sea_arrays_key_init);
    p = (AhoyArenaArrayEntry**)pthread_getspecific(__ahoy_sea_arrays_key);
    if (p == NULL) {
        p = (AhoyArenaArrayEntry**)calloc(1, sizeof(AhoyArenaArrayEntry*));
        pthread_setspecific(__ahoy_sea_arrays_key, p);
    }
    return p;
}
#define __ahoy_arena_arrays (*ahoy_sea_arena_arrays_slot())
#else
static AHOY_TLS AhoyArenaArrayEntry* __ahoy_arena_arrays = NULL;
#endif

void ahoy_arena_array_register(AhoyArray* arr, AhoyArena* arena) {
    if (arr == NULL || arena == NULL) return;
    AhoyArenaArrayEntry* e = (AhoyArenaArrayEntry*)malloc(sizeof(AhoyArenaArrayEntry));
    e->arr = arr;
    e->arena = arena;
    e->next = __ahoy_arena_arrays;
    __ahoy_arena_arrays = e;
}

void ahoy_arena_array_unregister(AhoyArray* arr) {
    if (arr == NULL) return;
    AhoyArenaArrayEntry** link = &__ahoy_arena_arrays;
    while (*link) {
        if ((*link)->arr == arr) {
            AhoyArenaArrayEntry* dead = *link;
            *link = dead->next;
            free(dead);
            return;
        }
        link = &(*link)->next;
    }
}

/* Drop every side-table entry pointing at a destroyed arena. Called from
   ahoy_arena_destroy (forward-declared above it in the emitted C). */
void ahoy_arena_arrays_drop_arena(AhoyArena* a) {
    if (a == NULL) return;
    AhoyArenaArrayEntry** link = &__ahoy_arena_arrays;
    while (*link) {
        if ((*link)->arena == a) {
            AhoyArenaArrayEntry* dead = *link;
            *link = dead->next;
            free(dead);
            continue;
        }
        link = &(*link)->next;
    }
}

AhoyArena* ahoy_arena_array_arena(AhoyArray* arr) {
    for (AhoyArenaArrayEntry* e = __ahoy_arena_arrays; e; e = e->next) {
        if (e->arr == arr) return e->arena;
    }
    return NULL;
}

/* Opaque-struct accessor: non-host TUs only forward-declare AhoyArena, so
   generated code must never touch a->highWater directly. */
size_t ahoy_arena_high_water(AhoyArena* a) {
    return a ? a->highWater : 0;
}

AhoyArenaMark ahoy_arena_mark(AhoyArena* a) {
    AhoyArenaMark m = {0};
    if (a == NULL || a->current == NULL) return m;
    m.block = a->current;
    m.used  = a->current->used;
    m.live  = a->live;
    m.gen   = a->gen;
    return m;
}

void ahoy_arena_rewind(AhoyArena* a, AhoyArenaMark m) {
    if (a == NULL || a->current == NULL || m.block == NULL) return;
    /* A stale mark (taken before a reset, which bumps gen) must never
       restore old offsets: under STRICT abort so the bug is loud, in
       release return without touching the arena. */
    if (m.gen != a->gen) {
#ifdef AHOY_ARENA_STRICT
        fprintf(stderr, "ahoy: stale arena mark (gen %u != %u)\\n", m.gen, a->gen);
        abort();
#else
        return;
#endif
    }
    AhoyArenaBlock* b = a->current;
    while (b != NULL && b != m.block) {
        AhoyArenaBlock* prev = b->next;
#ifdef AHOY_ARENA_POISON
        memset(b->data, 0xAB, b->used);
#endif
        b->used = 0;
        b = prev;
    }
    if (b == NULL) {
#ifdef AHOY_ARENA_STRICT
        fprintf(stderr, "ahoy: arena mark block not found\\n");
        abort();
#endif
        return;
    }
#ifdef AHOY_ARENA_POISON
    if (b->used > m.used) memset(b->data + m.used, 0xAB, b->used - m.used);
#endif
    b->used  = m.used;
    a->current = b;
    a->live  = m.live;
}

char* ahoy_arena_sprintf(AhoyArena* a, const char* fmt, ...) {
    va_list ap, aq;
    va_start(ap, fmt);
    va_copy(aq, ap);
    int n = vsnprintf(NULL, 0, fmt, aq);
    va_end(aq);
    if (n < 0) { va_end(ap); return NULL; }
    char* out = ahoy_arena_alloc(a, (size_t)n + 1);
    vsnprintf(out, (size_t)n + 1, fmt, ap);
    va_end(ap);
    return out;
}

char* ahoy_owned_sprintf(const char* fmt, ...) {
    va_list ap, aq;
    va_start(ap, fmt);
    va_copy(aq, ap);
    int n = vsnprintf(NULL, 0, fmt, aq);
    va_end(aq);
    if (n < 0) { va_end(ap); return NULL; }
    char* out = malloc((size_t)n + 1);
    vsnprintf(out, (size_t)n + 1, fmt, ap);
    va_end(ap);
    return out;
}

// Region stack for nested frame/tool regions. The frame arena is created
// once in ahoy_main; nested regions push/pop without destroying the frame.
static inline void ahoy_region_push(AhoyArena** stackSlot, AhoyArena* newArena) {
    *stackSlot = __ahoy_current_arena;
    __ahoy_current_arena = newArena;
}
static inline void ahoy_region_pop(AhoyArena** stackSlot) {
    __ahoy_current_arena = *stackSlot;
}
`
}

func (gen *CodeGenerator) writeHashMapImplementation() {
	hashMapCode := `
// Hash Map Implementation with type tracking

unsigned int hash(const char* key) {
    unsigned int hash = 5381;
    int c;
    while ((c = *key++)) {
        hash = ((hash << 5) + hash) + c;
    }
    return hash;
}

HashMap* createHashMap(int capacity) {
    HashMap* map = malloc(sizeof(HashMap));
    map->capacity = capacity;
    map->size = 0;
    map->buckets = calloc(capacity, sizeof(HashMapEntry*));
    return map;
}

void hashMapPutTyped(HashMap* map, const char* key, void* value, AhoyValueType valueType) {
    unsigned int index = hash(key) % map->capacity;
    HashMapEntry* entry = map->buckets[index];

    while (entry != NULL) {
        if (strcmp(entry->key, key) == 0) {
            entry->value = value;
            entry->valueType = valueType;
            return;
        }
        entry = entry->next;
    }

    HashMapEntry* newEntry = malloc(sizeof(HashMapEntry));
    newEntry->key = strdup(key);
    newEntry->value = value;
    newEntry->valueType = valueType;
    newEntry->next = map->buckets[index];
    map->buckets[index] = newEntry;
    map->size++;
}

// hashMapPutOwned takes ownership of the value: a string value is a heap
// copy the map frees when the entry is overwritten (freeHashMap frees the
// same kinds at teardown); a float value is the heap double* the runtime
// keeps for AHOY_TYPE_FLOAT. Callers must hand over heap storage, never a
// static literal or a borrowed pointer.
void hashMapPutOwned(HashMap* map, const char* key, void* value, AhoyValueType valueType) {
    unsigned int index = hash(key) % map->capacity;
    HashMapEntry* entry = map->buckets[index];

    while (entry != NULL) {
        if (strcmp(entry->key, key) == 0) {
            if (entry->value != value && entry->value != NULL) {
                if (entry->valueType == AHOY_TYPE_FLOAT) free(entry->value);
                else if (entry->valueType == AHOY_TYPE_STRING) free(entry->value);
            }
            entry->value = value;
            entry->valueType = valueType;
            return;
        }
        entry = entry->next;
    }

    HashMapEntry* newEntry = malloc(sizeof(HashMapEntry));
    newEntry->key = strdup(key);
    newEntry->value = value;
    newEntry->valueType = valueType;
    newEntry->next = map->buckets[index];
    map->buckets[index] = newEntry;
    map->size++;
}

void hashMapPut(HashMap* map, const char* key, void* value) {
    hashMapPutTyped(map, key, value, AHOY_TYPE_STRING);
}

void* hashMapGet(HashMap* map, const char* key) {
    unsigned int index = hash(key) % map->capacity;
    HashMapEntry* entry = map->buckets[index];

    while (entry != NULL) {
        if (strcmp(entry->key, key) == 0) {
            return entry->value;
        }
        entry = entry->next;
    }
    return NULL;
}

// Get value with automatic type conversion - dereferences floats to actual double bits
intptr_t hashMapGetTyped(HashMap* map, const char* key) {
    unsigned int index = hash(key) % map->capacity;
    HashMapEntry* entry = map->buckets[index];

    while (entry != NULL) {
        if (strcmp(entry->key, key) == 0) {
            // For floats, dereference the pointer and return as bits in intptr_t
            if (entry->valueType == AHOY_TYPE_FLOAT) {
                union { double d; intptr_t i; } u;
                u.d = *(double*)entry->value;
                return u.i;
            }
            // For other types, return the value as-is
            return (intptr_t)(entry->value);
        }
        entry = entry->next;
    }
    return 0;
}

// Get value as double (for arithmetic operations and generic access)
double hashMapGetDouble(HashMap* map, const char* key) {
    unsigned int index = hash(key) % map->capacity;
    HashMapEntry* entry = map->buckets[index];

    while (entry != NULL) {
        if (strcmp(entry->key, key) == 0) {
            switch (entry->valueType) {
                case AHOY_TYPE_INT:
                    return (double)(intptr_t)entry->value;
                case AHOY_TYPE_FLOAT:
                    return *(double*)entry->value;
                case AHOY_TYPE_STRING:
                    // For strings, return the pointer cast to double (for later casting back)
                    return (double)(intptr_t)entry->value;
                default:
                    return (double)(intptr_t)entry->value;
            }
        }
        entry = entry->next;
    }
    return 0.0;
}

// Helper to print dict values with proper type handling.
//
// The result is transient and borrowed: numeric values live in the frame
// arena (reclaimed at the next scope rewind), strings alias the entry.
// Callers must consume it immediately (f-string/print arguments do); it
// must never be stored. The old static 256-byte buffer truncated long
// values, aliased across calls inside one expression, and raced on
// threads; vsnprintf-sized arena allocation has none of those hazards.
char* format_dict_value(HashMap* map, const char* key) {
    unsigned int index = hash(key) % map->capacity;
    HashMapEntry* entry = map->buckets[index];

    while (entry != NULL) {
        if (strcmp(entry->key, key) == 0) {
            if (entry->valueType == AHOY_TYPE_STRING) {
                return (char*)entry->value;
            }
            int n = 0;
            switch (entry->valueType) {
                case AHOY_TYPE_INT:
                    n = snprintf(NULL, 0, "%ld", (long)(intptr_t)entry->value);
                    break;
                case AHOY_TYPE_FLOAT:
                    n = snprintf(NULL, 0, "%g", *(double*)entry->value);
                    break;
                case AHOY_TYPE_CHAR:
                    n = snprintf(NULL, 0, "%c", (char)(intptr_t)entry->value);
                    break;
                default:
                    n = snprintf(NULL, 0, "%ld", (long)(intptr_t)entry->value);
            }
            if (n < 0) return "";
            char* out = ahoy_arena_alloc(__ahoy_frame_arena, (size_t)n + 1);
            if (!out) return "";
            switch (entry->valueType) {
                case AHOY_TYPE_INT:
                    snprintf(out, (size_t)n + 1, "%ld", (long)(intptr_t)entry->value);
                    break;
                case AHOY_TYPE_FLOAT:
                    snprintf(out, (size_t)n + 1, "%g", *(double*)entry->value);
                    break;
                case AHOY_TYPE_CHAR:
                    snprintf(out, (size_t)n + 1, "%c", (char)(intptr_t)entry->value);
                    break;
                default:
                    snprintf(out, (size_t)n + 1, "%ld", (long)(intptr_t)entry->value);
            }
            return out;
        }
        entry = entry->next;
    }
    return "";
}

void freeHashMap(HashMap* map) {
    for (int i = 0; i < map->capacity; i++) {
        HashMapEntry* entry = map->buckets[i];
        while (entry != NULL) {
            HashMapEntry* temp = entry;
            entry = entry->next;
            free(temp->key);
            // Free value if it's a heap-allocated float (double*) or an
            // owned string (dict string values are always strdup'd).
            if (temp->valueType == AHOY_TYPE_FLOAT && temp->value != NULL) {
                free(temp->value);
            }
            if (temp->valueType == AHOY_TYPE_STRING && temp->value != NULL) {
                free(temp->value);
            }
            free(temp);
        }
    }
    free(map->buckets);
    free(map);
}
`
	gen.funcDecls.WriteString(hashMapCode)
}

func (gen *CodeGenerator) getHashMapDeclarations() string {
	var decls strings.Builder
	decls.WriteString("\n// Hash map type definitions\n")
	decls.WriteString("typedef struct HashMapEntry {\n")
	decls.WriteString("    char* key;\n")
	decls.WriteString("    void* value;\n")
	decls.WriteString("    AhoyValueType valueType;\n")
	decls.WriteString("    struct HashMapEntry* next;\n")
	decls.WriteString("} HashMapEntry;\n\n")
	decls.WriteString("typedef struct HashMap {\n")
	decls.WriteString("    HashMapEntry** buckets;\n")
	decls.WriteString("    int size;\n")
	decls.WriteString("    int capacity;\n")
	decls.WriteString("} HashMap;\n\n")
	decls.WriteString("HashMap* createHashMap(int capacity);\n")
	decls.WriteString("void hashMapPut(HashMap* map, const char* key, void* value);\n")
	decls.WriteString("void hashMapPutTyped(HashMap* map, const char* key, void* value, AhoyValueType valueType);\n")
	decls.WriteString("void hashMapPutOwned(HashMap* map, const char* key, void* value, AhoyValueType valueType);\n")
	decls.WriteString("void* hashMapGet(HashMap* map, const char* key);\n")
	decls.WriteString("intptr_t hashMapGetTyped(HashMap* map, const char* key);\n")
	decls.WriteString("double hashMapGetDouble(HashMap* map, const char* key);\n")
	decls.WriteString("char* format_dict_value(HashMap* map, const char* key);\n")
	decls.WriteString("void freeHashMap(HashMap* map);\n")

	return decls.String()
}

// checkForMainFunction scans the AST for a main function and registers all user functions
func (gen *CodeGenerator) checkForMainFunction(node *ahoy.ASTNode) {
	if node == nil {
		return
	}

	if node.Type == ahoy.NODE_FUNCTION {
		// Register this as a user-defined function
		funcName := node.Value
		gen.userFunctions[funcName] = true

		// Check if it's the main function
		if funcName == "main" {
			gen.hasMainFunc = true
		}
	}

	for _, child := range node.Children {
		gen.checkForMainFunction(child)
	}
}

// collectGlobalVariables turns top-level variable declarations into package
// globals. They are defined once at file scope (with an extern in main.h for
// multi-TU builds) and initialized at the start of ahoy_main.
func (gen *CodeGenerator) collectGlobalVariables(node *ahoy.ASTNode) {
	if !gen.hasMainFunc || node == nil || node.Type != ahoy.NODE_PROGRAM {
		return
	}
	for _, child := range node.Children {
		if child == nil || child.Type != ahoy.NODE_VARIABLE_DECLARATION {
			continue
		}
		gen.emitGlobalStorage(child)
		gen.pendingGlobals = append(gen.pendingGlobals, child)
	}
}

func (gen *CodeGenerator) emitGlobalStorage(node *ahoy.ASTNode) {
	if node == nil || node.Value == "" || len(node.Children) == 0 {
		return
	}
	varType := node.DataType
	if varType == "" || varType == "unknown" {
		varType = gen.inferType(node.Children[0])
	}
	if varType == "" || varType == "unknown" {
		varType = "int"
	}
	cType := gen.mapType(varType)
	gen.variables[node.Value] = varType
	gen.declaredGlobalVars[node.Value] = true
	if strings.HasPrefix(varType, "array[") && strings.HasSuffix(varType, "]") {
		elem := strings.TrimSuffix(strings.TrimPrefix(varType, "array["), "]")
		gen.arrayElementTypes[node.Value] = elem
		if strings.HasPrefix(elem, "array[") {
			inner := strings.TrimSuffix(strings.TrimPrefix(elem, "array["), "]")
			gen.array2DElementTypes[node.Value] = inner
		}
	}
	gen.globalExterns.WriteString("extern ")
	gen.globalExterns.WriteString(cType)
	gen.globalExterns.WriteString(" ")
	gen.globalExterns.WriteString(node.Value)
	gen.globalExterns.WriteString(";\n")
	gen.globalExterns.WriteString("extern int ")
	gen.globalExterns.WriteString(node.Value)
	gen.globalExterns.WriteString("__ahoy_global_ready;\n")
	if node.File != "" {
		gen.funcDecls.WriteString("#line ")
		gen.funcDecls.WriteString(strconv.Itoa(node.Line))
		gen.funcDecls.WriteString(" \"")
		gen.funcDecls.WriteString(gen.escapedFile(node.File))
		gen.funcDecls.WriteString("\"\n")
	}
	gen.funcDecls.WriteString(cType)
	gen.funcDecls.WriteString(" ")
	gen.funcDecls.WriteString(node.Value)
	gen.funcDecls.WriteString(";\n")
	gen.funcDecls.WriteString("int ")
	gen.funcDecls.WriteString(node.Value)
	gen.funcDecls.WriteString("__ahoy_global_ready = 0;\n")
}

// emitGlobalInits runs at the top of ahoy_main, after the frame arena and
// mark stack exist. Initializers are heap-routed (never the frame arena), so
// a global array/string survives the frame rewind.
func (gen *CodeGenerator) emitGlobalInits() {
	savedArena := gen.arenaRouting
	savedCtx := gen.currentTypeContext
	gen.arenaRouting = false
	for _, g := range gen.pendingGlobals {
		name := g.Value
		gen.writeIndent()
		gen.output.WriteString("if (!")
		gen.output.WriteString(name)
		gen.output.WriteString("__ahoy_global_ready) {\n")
		gen.indent++
		gen.writeIndent()
		gen.output.WriteString(name)
		gen.output.WriteString("__ahoy_global_ready = 1;\n")
		gen.writeIndent()
		gen.output.WriteString(name)
		gen.output.WriteString(" = ")
		gen.currentTypeContext = gen.variables[name]
		gen.generateNode(g.Children[0])
		gen.output.WriteString(";\n")
		gen.currentTypeContext = savedCtx
		gen.indent--
		gen.writeIndent()
		gen.output.WriteString("}\n")
	}
	gen.arenaRouting = savedArena
}

// scanVariableTypes scans all variable declarations to populate type information
func (gen *CodeGenerator) scanVariableTypes(node *ahoy.ASTNode) {
	gen.scanVariableTypesInScope(node, false)
}

// scanVariableTypesInScope is the recursive worker behind scanVariableTypes.
// Declarations inside function bodies are deliberately NOT recorded in the
// global variables map: that map is a fallback for names no scope knows, and
// a local `k: string` in one function used to decide the type of an unrelated
// `k` (e.g. an int loop counter) in another function - producing atof() on an
// int and a segfault. Function bodies register their own locals in
// functionVars as codegen reaches them, so nothing is lost by skipping them
// here. (recordJobResultType still runs for every node either way.)
func (gen *CodeGenerator) scanVariableTypesInScope(node *ahoy.ASTNode, inFunction bool) {
	if node == nil {
		return
	}

	// First pass: collect function return types from explicit annotations
	if node.Type == ahoy.NODE_FUNCTION {
		// Everything under a function node is function scope, even though the
		// node itself is visited at top level.
		inFunction = true
		funcName := node.Value
		if node.DataType != "" && node.DataType != "infer" {
			// Store return type - check if it's a multi-return (contains comma)
			if strings.Contains(node.DataType, ",") {
				// Multi-return function
				types := strings.Split(node.DataType, ",")
				for i := range types {
					types[i] = strings.TrimSpace(types[i])
				}
				gen.functionReturnTypes[funcName] = types
			} else {
				// Single return
				gen.functionReturnTypes[funcName] = []string{node.DataType}
			}
		}
	}

	// Scan for variable declarations and track their types. Top-level (true
	// global) declarations go in the map; function-body locals are skipped
	// (see above) - except the job-result bookkeeping, which is scope-free.
	if node.Type == ahoy.NODE_VARIABLE_DECLARATION || node.Type == ahoy.NODE_ASSIGNMENT {
		varName := node.Value
		// This pass runs before the body is generated, so a submitted job's
		// result type has to be recorded here too: otherwise a later
		// `pool.wait|j|` is typed before the submit has been seen.
		gen.recordJobResultType(node)
		if !inFunction && len(node.Children) > 0 {
			// Check for explicit type annotation
			if node.DataType != "" && node.DataType != "generic" && node.DataType != "any" {
				gen.variables[varName] = node.DataType
			} else {
				// Try to infer from value
				valueType := gen.inferType(node.Children[0])
				if valueType != "unknown" && valueType != "generic" && valueType != "any" {
					gen.variables[varName] = valueType
				}
			}
		}
	}

	// Recursively scan children
	for _, child := range node.Children {
		gen.scanVariableTypesInScope(child, inFunction)
	}
}

// commonSourceRoot returns the longest common directory (with trailing
// separator) of the merged program's source files, or "" when there is no
// usable common root. Only absolute paths participate: relative ones are
// already leak-free and display as-is.
func commonSourceRoot(ast *ahoy.ASTNode, filename string) string {
	var dirs [][]string
	add := func(f string) {
		if f == "" || !filepath.IsAbs(f) {
			return
		}
		// Split into components for exact segment matching.
		clean := filepath.Clean(filepath.Dir(f))
		dirs = append(dirs, strings.Split(clean, string(filepath.Separator)))
	}
	add(filename)
	if ast != nil {
		for _, child := range ast.Children {
			add(child.File)
		}
	}
	if len(dirs) == 0 {
		return ""
	}
	common := dirs[0]
	for _, d := range dirs[1:] {
		n := len(common)
		if len(d) < n {
			n = len(d)
		}
		i := 0
		for i < n && common[i] == d[i] {
			i++
		}
		common = common[:i]
	}
	if len(common) == 0 {
		return ""
	}
	root := strings.Join(common, string(filepath.Separator))
	if root == "" || root == string(filepath.Separator) {
		return ""
	}
	return root + string(filepath.Separator)
}

// scanCHeaderTypes parses imported C headers before the variable-type
// pre-pass, registering callback typedefs and C type names. The generator
// caches parsed headers, so the real import processing reuses this work.
func (gen *CodeGenerator) scanCHeaderTypes(node *ahoy.ASTNode) {
	if node == nil {
		return
	}
	if node.Type == ahoy.NODE_IMPORT_STATEMENT {
		headerName := node.Value
		if strings.HasSuffix(headerName, ".h") {
			resolved := headerName
			if strings.HasPrefix(headerName, "./") || strings.HasPrefix(headerName, "../") {
				if abs, err := filepath.Abs(filepath.Join(filepath.Dir(gen.sourceFilename), headerName)); err == nil {
					if _, statErr := os.Stat(abs); statErr == nil {
						resolved = abs
					}
				}
			}
			headerPath := resolved
			if !strings.HasPrefix(resolved, "/") {
				for _, loc := range []string{resolved, "/usr/include/" + resolved, "/usr/local/include/" + resolved, "repos/raylib/src/" + resolved} {
					if _, err := os.Stat(loc); err == nil {
						headerPath = loc
						break
					}
				}
			}
			if info := gen.getOrParseCHeader(headerPath); info != nil {
				for name, td := range info.FuncPtrTypedefs {
					gen.cFuncPtrTypedefs[name] = td
				}
				for typeName := range info.Structs {
					gen.cTypeDefinitions[typeName] = true
					gen.cTypeDefinitions[strings.ToLower(typeName)] = true
				}
			}
		}
	}
	for _, child := range node.Children {
		gen.scanCHeaderTypes(child)
	}
}

// inferParameterTypesFromCalls analyzes function calls to infer parameter types
func (gen *CodeGenerator) inferParameterTypesFromCalls(node *ahoy.ASTNode) {
	if node == nil {
		return
	}

	// First collect all function definitions and their parameter names
	functionParams := make(map[string][]string)             // function name -> parameter names
	functionLocalVars := make(map[string]map[string]string) // function name -> (var name -> type)

	var collectFuncs func(*ahoy.ASTNode)
	collectFuncs = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_FUNCTION {
			funcName := n.Value
			if len(n.Children) > 0 && n.Children[0].Type == ahoy.NODE_BLOCK {
				params := n.Children[0]
				paramNames := []string{}
				for _, param := range params.Children {
					if param.Type == ahoy.NODE_IDENTIFIER {
						paramNames = append(paramNames, param.Value)
					}
				}
				functionParams[funcName] = paramNames

				// Scan for local variable declarations in this function
				localVars := make(map[string]string)
				if len(n.Children) > 1 {
					var scanVarsInFunc func(*ahoy.ASTNode)
					scanVarsInFunc = func(node *ahoy.ASTNode) {
						if node == nil {
							return
						}
						if node.Type == ahoy.NODE_VARIABLE_DECLARATION || node.Type == ahoy.NODE_ASSIGNMENT {
							varName := node.Value
							if len(node.Children) > 0 {
								if node.DataType != "" && node.DataType != "generic" && node.DataType != "any" {
									localVars[varName] = node.DataType
								} else {
									// Try to infer from the right-hand side
									valueType := gen.inferType(node.Children[0])
									if valueType != "unknown" && valueType != "generic" && valueType != "any" {
										localVars[varName] = valueType
									}
								}
							}
						}
						for _, child := range node.Children {
							scanVarsInFunc(child)
						}
					}
					for i := 1; i < len(n.Children); i++ {
						scanVarsInFunc(n.Children[i])
					}
				}
				functionLocalVars[funcName] = localVars
			}
		}
		for _, child := range n.Children {
			collectFuncs(child)
		}
	}
	collectFuncs(node)

	// Now scan for function calls and infer parameter types from arguments
	paramTypeInferences := make(map[string]map[int]string) // function name -> param index -> inferred type

	var analyzeCalls func(*ahoy.ASTNode, string) // node, current function name
	analyzeCalls = func(n *ahoy.ASTNode, currentFunc string) {
		if n == nil {
			return
		}

		// Track when we enter a new function
		if n.Type == ahoy.NODE_FUNCTION {
			currentFunc = n.Value
		}

		if n.Type == ahoy.NODE_CALL {
			funcName := n.Value
			if paramNames, exists := functionParams[funcName]; exists {
				// This is a user-defined function
				if _, ok := paramTypeInferences[funcName]; !ok {
					paramTypeInferences[funcName] = make(map[int]string)
				}

				// Infer types from arguments
				for i, arg := range n.Children {
					if i < len(paramNames) {
						// Temporarily set functionVars to the local vars of current function
						// so inferType can resolve local variables
						savedFuncVars := gen.functionVars
						if currentFunc != "" {
							if localVars, ok := functionLocalVars[currentFunc]; ok {
								gen.functionVars = localVars
							}
						}

						argType := gen.inferType(arg)

						// Restore functionVars
						gen.functionVars = savedFuncVars

						// If we already have an inferred type for this parameter, check consistency
						if existingType, hasType := paramTypeInferences[funcName][i]; hasType {
							// If types differ and one is more specific (not generic/any/int), prefer the specific one
							if existingType != argType {
								if existingType == "int" || existingType == "generic" || existingType == "any" {
									paramTypeInferences[funcName][i] = argType
								}
								// Otherwise keep existing type if it's more specific
							}
						} else {
							paramTypeInferences[funcName][i] = argType
						}
					}
				}
			}
		}
		for _, child := range n.Children {
			analyzeCalls(child, currentFunc)
		}
	}
	analyzeCalls(node, "")

	// Apply inferred types to function parameters in the AST
	var applyTypes func(*ahoy.ASTNode)
	applyTypes = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_FUNCTION {
			funcName := n.Value
			if inferences, exists := paramTypeInferences[funcName]; exists {
				if len(n.Children) > 0 && n.Children[0].Type == ahoy.NODE_BLOCK {
					params := n.Children[0]
					for i, param := range params.Children {
						if param.Type == ahoy.NODE_IDENTIFIER {
							// Only apply inferred type if parameter doesn't already have an explicit type
							if param.DataType == "" || param.DataType == "generic" || param.DataType == "any" {
								if inferredType, hasInference := inferences[i]; hasInference {
									// Don't override with generic/any/int/char* (char* is a fallback when type is unknown)
									if inferredType != "generic" && inferredType != "any" && inferredType != "int" && inferredType != "char*" {
										param.DataType = inferredType
									}
								}
							}
						}
					}
				}
			}
		}
		for _, child := range n.Children {
			applyTypes(child)
		}
	}
	applyTypes(node)
}

// getOrParseCHeader returns a cached C header or parses it (thread-safe)
func (gen *CodeGenerator) getOrParseCHeader(headerPath string) *ahoy.CHeaderInfo {
	// Check in-memory cache first (thread-safe)
	gen.parsedCHeadersMu.Lock()
	if cached, ok := gen.parsedCHeaders[headerPath]; ok {
		gen.parsedCHeadersMu.Unlock()
		return cached
	}
	gen.parsedCHeadersMu.Unlock()

	// Check file cache
	cache := GetBuildCache()
	if cachedInfo, ok := cache.GetCachedCHeader(headerPath); ok {
		gen.parsedCHeadersMu.Lock()
		gen.parsedCHeaders[headerPath] = cachedInfo
		gen.parsedCHeadersMu.Unlock()
		return cachedInfo
	}

	// Parse the header
	headerInfo, err := ahoy.ParseCHeader(headerPath)
	if err != nil {
		return nil
	}

	// Store in both caches
	cache.CacheCHeader(headerPath, headerInfo)
	gen.parsedCHeadersMu.Lock()
	gen.parsedCHeaders[headerPath] = headerInfo
	gen.parsedCHeadersMu.Unlock()

	return headerInfo
}

// scanImports scans imports to populate C type definitions before code generation
func (gen *CodeGenerator) scanImports(node *ahoy.ASTNode) {
	if node == nil {
		return
	}

	// First, collect all C header imports
	type headerImport struct {
		headerName string
		namespace  string
		index      int
	}
	var headerImports []headerImport

	var collectImports func(n *ahoy.ASTNode)
	collectImports = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_IMPORT_STATEMENT && strings.HasSuffix(n.Value, ".h") {
			headerImports = append(headerImports, headerImport{
				headerName: n.Value,
				namespace:  n.DataType,
				index:      len(headerImports),
			})
		}
		for _, child := range n.Children {
			collectImports(child)
		}
	}
	collectImports(node)

	if len(headerImports) == 0 {
		return
	}

	// Parse headers in parallel with caching
	type headerResult struct {
		index      int
		headerPath string
		headerInfo *ahoy.CHeaderInfo
		namespace  string
	}

	// Results array preserves original order
	results := make([]*headerResult, len(headerImports))
	var wg sync.WaitGroup
	var mu sync.Mutex

	for _, imp := range headerImports {
		wg.Add(1)
		go func(headerName, namespace string, idx int) {
			defer wg.Done()

			// Resolve relative paths to absolute paths
			resolvedHeaderName := headerName
			if strings.HasPrefix(headerName, "./") || strings.HasPrefix(headerName, "../") {
				sourceDir := filepath.Dir(gen.sourceFilename)
				absPath, err := filepath.Abs(filepath.Join(sourceDir, headerName))
				if err == nil {
					if _, statErr := os.Stat(absPath); statErr == nil {
						resolvedHeaderName = absPath
					}
				}
			}

			// Try to find the header file
			headerPath := ""
			if strings.HasPrefix(resolvedHeaderName, "/") {
				headerPath = resolvedHeaderName
			} else {
				// Try common locations
				locations := []string{
					resolvedHeaderName,
					"/usr/include/" + resolvedHeaderName,
					"/usr/local/include/" + resolvedHeaderName,
					"/usr/include/x86_64-linux-gnu/" + resolvedHeaderName,
					"repos/raylib/src/" + resolvedHeaderName,
				}
				for _, loc := range locations {
					if _, err := os.Stat(loc); err == nil {
						headerPath = loc
						break
					}
				}
			}

			if headerPath == "" {
				return
			}

			// Use the shared helper to get or parse the header
			headerInfo := gen.getOrParseCHeader(headerPath)
			if headerInfo != nil {
				mu.Lock()
				results[idx] = &headerResult{idx, headerPath, headerInfo, namespace}
				mu.Unlock()
			}
		}(imp.headerName, imp.namespace, imp.index)
	}

	// Wait for all goroutines to complete
	wg.Wait()

	// Process results in original order
	for _, result := range results {
		if result == nil || result.headerInfo == nil {
			continue
		}

		headerInfo := result.headerInfo
		namespace := result.namespace

		// Track struct/typedef names as known C types and store struct fields
		for typeName, structInfo := range headerInfo.Structs {
			gen.cTypeDefinitions[typeName] = true
			// Also register lowercase version for easier matching
			gen.cTypeDefinitions[strings.ToLower(typeName)] = true

			// Store struct fields for member access type inference
			if gen.cStructFields[typeName] == nil {
				gen.cStructFields[typeName] = make(map[string]string)
			}
			for _, field := range structInfo.Fields {
				gen.cStructFields[typeName][field.Name] = field.Type
			}
			// Also store lowercase version
			if gen.cStructFields[strings.ToLower(typeName)] == nil {
				gen.cStructFields[strings.ToLower(typeName)] = make(map[string]string)
			}
			for _, field := range structInfo.Fields {
				gen.cStructFields[strings.ToLower(typeName)][field.Name] = field.Type
			}
		}

		// Store typedef aliases
		for aliasName, typedefInfo := range headerInfo.Typedefs {
			gen.cTypedefs[aliasName] = typedefInfo.BaseType
			gen.cTypedefs[strings.ToLower(aliasName)] = typedefInfo.BaseType
			// Also mark the alias as a known type
			gen.cTypeDefinitions[aliasName] = true
			gen.cTypeDefinitions[strings.ToLower(aliasName)] = true
		}

		// Store function return types and register them as C types if they're structs
		if namespace != "" {
			if gen.cNamespaceReturnTypes[namespace] == nil {
				gen.cNamespaceReturnTypes[namespace] = make(map[string]string)
			}
			for cFuncName, funcInfo := range headerInfo.Functions {
				snakeName := ahoy.PascalToSnake(cFuncName)
				gen.cNamespaceReturnTypes[namespace][snakeName] = funcInfo.ReturnType

				// Register return type as a known C type if it's a struct
				if funcInfo.ReturnType != "" && funcInfo.ReturnType != "void" && funcInfo.ReturnType != "int" &&
					funcInfo.ReturnType != "float" && funcInfo.ReturnType != "double" && funcInfo.ReturnType != "char*" {
					gen.cTypeDefinitions[funcInfo.ReturnType] = true
					gen.cTypeDefinitions[strings.ToLower(funcInfo.ReturnType)] = true
				}

				// Store function parameter types
				paramTypes := []string{}
				for _, param := range funcInfo.Parameters {
					paramTypes = append(paramTypes, param.Type)
				}
				gen.cFunctionParamTypes[snakeName] = paramTypes
			}
		} else {
			for cFuncName, funcInfo := range headerInfo.Functions {
				snakeName := ahoy.PascalToSnake(cFuncName)
				gen.cFunctionReturnTypes[snakeName] = funcInfo.ReturnType

				// Register return type as a known C type if it's a struct
				if funcInfo.ReturnType != "" && funcInfo.ReturnType != "void" && funcInfo.ReturnType != "int" &&
					funcInfo.ReturnType != "float" && funcInfo.ReturnType != "double" && funcInfo.ReturnType != "char*" {
					gen.cTypeDefinitions[funcInfo.ReturnType] = true
					gen.cTypeDefinitions[strings.ToLower(funcInfo.ReturnType)] = true
				}

				// Store function parameter types
				paramTypes := []string{}
				for _, param := range funcInfo.Parameters {
					paramTypes = append(paramTypes, param.Type)
				}
				gen.cFunctionParamTypes[snakeName] = paramTypes
			}
		}
	}
}

func (gen *CodeGenerator) scanTypeDeclarations(node *ahoy.ASTNode) {
	if node == nil {
		return
	}

	// Scan for enum declarations
	if node.Type == ahoy.NODE_ENUM_DECLARATION {
		enumName := node.Value
		enumType := node.EnumType

		// Store enum type
		if enumType != "" {
			gen.enumTypes[enumName] = enumType
			gen.enumTypes[capitalizeFirst(enumName)] = enumType
		} else {
			gen.enumTypes[enumName] = "int"
			gen.enumTypes[capitalizeFirst(enumName)] = "int"
		}

		// Store enum members
		gen.enums[enumName] = make(map[string]bool)
		gen.enumOriginalNames[enumName] = true // Mark this as the original name
		// Note: Don't create capitalized duplicate here anymore to avoid ambiguity in resolution

		nextVal := int64(0)
		for _, member := range node.Children {
			memberName := member.Value
			gen.enums[enumName][memberName] = true
			gen.enumMemberOrder[enumName] = append(gen.enumMemberOrder[enumName], memberName)
			gen.enumMemberTypes[enumName+"."+memberName] = enumName
			gen.enumMemberTypes[capitalizeFirst(enumName)+"."+memberName] = enumName
			// Record the numeric value so constant aliases such as
			// `S2D_RECT:: int = Shape2D.shape2d_rect` can fold to a
			// literal during the scan pass (they are used in if/switch
			// conditions before the constants themselves are generated).
			val := nextVal
			if len(member.Children) > 0 && member.Children[0].Type == ahoy.NODE_NUMBER {
				if parsed, err := strconv.ParseInt(member.Children[0].Value, 10, 64); err == nil {
					val = parsed
				}
			}
			gen.enumMemberValues[enumName+"."+memberName] = val
			gen.enumMemberValues[capitalizeFirst(enumName)+"."+memberName] = val
			nextVal = val + 1
		}
	}

	// Scan for struct declarations
	if node.Type == ahoy.NODE_STRUCT_DECLARATION {
		structName := node.Value
		if node.DataType == "soa" {
			gen.soaStructs[structName] = true
			// Array columns need the complete AhoyArray definition in the
			// header, including default-initialized raw Type{} literals.
			gen.arrayImpls = true
		}
		// Register the struct and its fields. The field types are needed when a
		// field holds a function value (r.draw_sprite|...|).
		if gen.structs[structName] == nil {
			info := &StructInfo{Name: structName, Fields: make([]StructField, 0)}
			for _, field := range node.Children {
				if field.Type == ahoy.NODE_OBJECT_PROPERTY || field.Type == ahoy.NODE_IDENTIFIER {
					info.Fields = append(info.Fields, StructField{Name: field.Value, Type: field.DataType, AhoyType: field.DataType})
				}
			}
			gen.structs[structName] = info
			gen.structs[capitalizeFirst(structName)] = info
		}
	}

	// Scan for constant declarations to track their types
	if node.Type == ahoy.NODE_CONSTANT_DECLARATION {
		constName := node.Value
		// Determine the constant type
		var constType string
		if node.DataType != "" {
			constType = node.DataType
		} else if len(node.Children) > 0 {
			// Infer type from the value
			constType = gen.inferType(node.Children[0])
		} else {
			constType = "int" // default
		}
		// Store constant type
		gen.constants[constName] = constType

		// Try to evaluate the constant expression at compile-time
		computedValue, canCompute := interface{}(nil), false
		if len(node.Children) > 0 {
			if value, ok := gen.evaluateConstantExpression(node.Children[0]); ok {
				gen.constantValues[constName] = value
				computedValue = value
				canCompute = true
			}
		}

		// All global and main-scope constants should use getters for hot reload
		// We can't check gen.currentFunction during scan, so we check the init expression
		// If it's simple or can be computed, make it a getter
		isSimpleValue := len(node.Children) > 0 && gen.isSimpleConstantValue(node.Children[0])
		if isSimpleValue || canCompute {
			gen.recordConstantGetterOrder(constName)
			gen.globalConstantGetters[constName] = ConstantInfo{
				Name:       constName,
				CType:      gen.mapType(constType),
				AhoyType:   constType,
				IsComputed: canCompute,
				Value:      computedValue,
				InitValue:  "", // Will be filled during code generation
			}
		}
	}

	// Recursively scan children
	for _, child := range node.Children {
		gen.scanTypeDeclarations(child)
	}
}

// promoteSoaStructColumns upgrades struct:soa fields left as boxed array[T]
// because T lived in another source file. Only Ahoy structs are promoted;
// imported C structs keep the boxed fallback.
func (gen *CodeGenerator) promoteSoaStructColumns(node *ahoy.ASTNode) {
	if node == nil {
		return
	}
	if node.Type == ahoy.NODE_STRUCT_DECLARATION && node.DataType == "soa" {
		for _, field := range node.Children {
			if field.Type != ahoy.NODE_IDENTIFIER || field.IsStatic {
				continue
			}
			if !strings.HasPrefix(field.DataType, "array[") || !strings.HasSuffix(field.DataType, "]") {
				continue
			}
			elem := strings.TrimSuffix(strings.TrimPrefix(field.DataType, "array["), "]")
			if gen.structs[elem] == nil {
				continue
			}
			field.DataType = "soa_col[" + elem + "]"
			if info := gen.structs[node.Value]; info != nil {
				for i := range info.Fields {
					if info.Fields[i].Name == field.Value {
						info.Fields[i].AhoyType = field.DataType
						info.Fields[i].Type = gen.mapType(field.DataType)
					}
				}
			}
		}
	}
	for _, child := range node.Children {
		gen.promoteSoaStructColumns(child)
	}
}

// collectSoaColumnTypes walks struct:soa declarations and records every
// flat column type, including generated struct columns. The header needs
// these names before any container struct is emitted.
func (gen *CodeGenerator) collectSoaColumnTypes(node *ahoy.ASTNode) {
	if node == nil {
		return
	}
	if node.Type == ahoy.NODE_STRUCT_DECLARATION && node.DataType == "soa" {
		for _, field := range node.Children {
			if field.Type != ahoy.NODE_IDENTIFIER {
				continue
			}
			gen.soaColumn(field.DataType)
		}
	}
	for _, child := range node.Children {
		gen.collectSoaColumnTypes(child)
	}
}

// recordConstantGetterOrder notes a constant's first-seen position for
// deterministic emission (see globalConstantGetterOrder). Updates to an
// existing entry keep the original position.
func (gen *CodeGenerator) recordConstantGetterOrder(constName string) {
	if _, exists := gen.globalConstantGetters[constName]; !exists {
		gen.globalConstantGetterOrder = append(gen.globalConstantGetterOrder, constName)
	}
}

func (gen *CodeGenerator) generateTypeDeclarations(node *ahoy.ASTNode) {
	if node == nil {
		return
	}

	// A `sum` is a desugared struct + enum; record it so locals built by a
	// constructor can take ownership of their string payloads.
	if node.Type == ahoy.NODE_SUM_DECLARATION {
		gen.sumStructs[node.Value] = true
	}

	// Contracts and impls: record the method set and the implementations so
	// the constructor dispatch and wrapper generation have them before any
	// function body is emitted.
	if node.Type == ahoy.NODE_CONTRACT_DECLARATION {
		cd := &ahoy.ContractDefinition{Name: node.Value, Line: node.Line}
		for _, child := range node.Children {
			if child.Type != ahoy.NODE_IDENTIFIER {
				continue
			}
			m := ahoy.ContractMethod{Name: child.Value, ReturnType: child.DataType, Line: child.Line}
			for _, p := range child.Children {
				m.Params = append(m.Params, ahoy.ParameterInfo{Name: p.Value, Type: p.DataType})
			}
			cd.Methods = append(cd.Methods, m)
		}
		gen.contracts[node.Value] = cd
	}
	// Generate enum declarations first
	if node.Type == ahoy.NODE_ENUM_DECLARATION {
		gen.generateEnum(node)
	}

	// Generate struct declarations
	if node.Type == ahoy.NODE_STRUCT_DECLARATION {
		gen.generateStruct(node)
	}

	// Recursively process children
	for _, child := range node.Children {
		gen.generateTypeDeclarations(child)
	}
}

func (gen *CodeGenerator) scanForMethodCalls(node *ahoy.ASTNode) {
	if node == nil {
		return
	}

	// Check for read_json or write_json calls
	if node.Type == ahoy.NODE_CALL && (node.Value == "read_json" || node.Value == "write_json") {
		if !gen.useJSON {
			gen.useJSON = true
			gen.registerJSONFunctionTypes()
		}
	}

	if node.Type == ahoy.NODE_METHOD_CALL && len(node.Children) > 0 {
		// Extract method name
		methodName := node.Value

		// Check the object type to determine if it's array, dict, or string method
		objectType := ""
		if len(node.Children) > 0 {
			objectType = gen.inferType(node.Children[0])
		}

		// Mark the method as used
		if objectType == "array" || strings.HasPrefix(objectType, "array[") {
			gen.arrayMethods[methodName] = true
		} else if objectType == "dict" || strings.HasPrefix(objectType, "dict[") {
			gen.dictMethods[methodName] = true
		} else if objectType == "string" {
			gen.stringMethods[methodName] = true
		}
	}

	for _, child := range node.Children {
		gen.scanForMethodCalls(child)
	}
}

// scanForFunctionCalls scans the AST to track which user-defined functions are actually called
// scanFunctionSignatures records the parameter and return types of every
// function before any body is generated. Signatures used to be recorded while
// generating the function's own body, so a function value (&​name) taken before
// the definition produced a thunk with no parameters: the C compiler then saw
// E.g. `null_clear()` for a three-argument function.
func (gen *CodeGenerator) scanFunctionSignatures(node *ahoy.ASTNode) {
	if node == nil {
		return
	}
	if node.Type == ahoy.NODE_FUNCTION {
		funcName := node.Value
		if len(node.Children) > 0 {
			params := node.Children[0]
			if params != nil && params.Type == ahoy.NODE_BLOCK {
				paramTypes := []string{}
				paramNames := []string{}
				paramDefaults := []*ahoy.ASTNode{}
				for _, param := range params.Children {
					paramNames = append(paramNames, param.Value)
					paramDefaults = append(paramDefaults, param.DefaultValue)
					if param.DataType != "" {
						paramTypes = append(paramTypes, param.DataType)
					} else {
						paramTypes = append(paramTypes, "any")
					}
				}
				gen.functionParamTypes[funcName] = paramTypes
				gen.functionParamNames[funcName] = paramNames
				gen.functionParamDefaults[funcName] = paramDefaults
			}
		}
		if node.DataType != "" && node.DataType != "void" && node.DataType != "infer" {
			if strings.Contains(node.DataType, ",") {
				gen.functionReturnTypes[funcName] = splitReturnTypes(node.DataType)
			} else {
				gen.functionReturnTypes[funcName] = []string{node.DataType}
			}
		}
	}
	for _, child := range node.Children {
		gen.scanFunctionSignatures(child)
	}
}

func (gen *CodeGenerator) scanForFunctionCalls(node *ahoy.ASTNode) {
	if node == nil {
		return
	}

	// Check for function calls to user-defined functions
	if node.Type == ahoy.NODE_CALL {
		funcName := node.Value
		// Mark this function as called if it's a user-defined function
		if gen.userFunctions[funcName] {
			gen.calledFunctions[funcName] = true
		}
	}

	// Job tasks: pool.submit|&f, ...| / pool.run|...| use f as a task.
	if node.Type == ahoy.NODE_METHOD_CALL && (node.Value == "submit" || node.Value == "run") {
		if gen.jobTaskFunctions == nil {
			gen.jobTaskFunctions = make(map[string]bool)
		}
		var markJobTasks func(n *ahoy.ASTNode)
		markJobTasks = func(n *ahoy.ASTNode) {
			if n == nil {
				return
			}
			if n.Type == ahoy.NODE_UNARY_OP && n.Value == "&" && len(n.Children) == 1 &&
				n.Children[0].Type == ahoy.NODE_IDENTIFIER && gen.userFunctions[n.Children[0].Value] {
				gen.jobTaskFunctions[n.Children[0].Value] = true
			}
			for _, c := range n.Children {
				markJobTasks(c)
			}
		}
		for _, c := range node.Children {
			markJobTasks(c)
		}
	}

	// Recursively scan children
	for _, child := range node.Children {
		gen.scanForFunctionCalls(child)
	}
}

// inferAllFunctionReturnTypes pre-processes all functions with infer return type
func (gen *CodeGenerator) inferAllFunctionReturnTypes(node *ahoy.ASTNode) {
	if node == nil {
		return
	}

	if node.Type == ahoy.NODE_FUNCTION {
		funcName := node.Value
		// Check if this function has infer return type
		if node.DataType == "infer" {
			inferredTypes := gen.inferReturnTypes(node)
			if len(inferredTypes) > 0 {
				gen.functionReturnTypes[funcName] = inferredTypes
			}
		} else if node.DataType != "" && node.DataType != "void" {
			// For explicitly typed functions, store the return types
			if strings.Contains(node.DataType, ",") {
				gen.functionReturnTypes[funcName] = splitReturnTypes(node.DataType)
			} else {
				gen.functionReturnTypes[funcName] = []string{node.DataType}
			}
		}
	}

	for _, child := range node.Children {
		gen.inferAllFunctionReturnTypes(child)
	}
}

func (gen *CodeGenerator) writeIndent() {
	if gen.indent <= 0 {
		return
	}
	if gen.indent < len(indentSpaces) {
		gen.output.WriteString(indentSpaces[gen.indent])
		return
	}
	for i := 0; i < gen.indent; i++ {
		gen.output.WriteString("    ")
	}
}

// indentSpaces[c] is c levels of four-space indentation. writeIndent is called
// for every generated line, so avoiding the per-level loop and repeated
// WriteString calls measurably reduces codegen string churn.
var indentSpaces = func() [65]string {
	var out [65]string
	for i := 1; i < len(out); i++ {
		out[i] = strings.Repeat("    ", i)
	}
	return out
}()

// emitStatementLocation writes the C #line directive and, when crash tracking
// is enabled, the file/line/function globals the signal handler reads. Both
// used to run as separate per-statement passes, resolving the same file and
// formatting the same line twice; one pass is enough.
//
// Directives are emitted per statement rather than per node: statements are
// what carry meaningful line numbers, and expressions inside a statement would
// only add noise. A statement that generates several lines of C leaves the
// following generated lines attributed to consecutive Ahoy lines, which is
// close enough to be useful.
func (gen *CodeGenerator) emitStatementLocation(node *ahoy.ASTNode) {
	if node == nil || node.Line <= 0 {
		return
	}
	file := node.File
	if file == "" {
		// Nested statements inherit the file of the top-level node they sit in.
		file = gen.currentFile
	}
	if file == "" {
		return
	}

	line := strconv.Itoa(node.Line)
	gen.output.WriteString("#line ")
	gen.output.WriteString(line)
	gen.output.WriteString(" \"")
	gen.output.WriteString(gen.escapedFile(file))
	gen.output.WriteString("\"\n")

	// Inside a loop body the volatile stores would run per iteration and
	// block vectorization. The loop statement itself already recorded its
	// file/line, so a crash in the body reports the loop line.
	if gen.suppressCrashStores > 0 {
		return
	}

	if !gen.enableSignalHandler || !CrashLineTracking {
		return
	}

	// Report paths relative to the project root: absolute build-machine paths
	// must not leak into shipped binaries, and engine/core.ahoy:4708 reads
	// better in a gamer's crash report anyway. Files outside the common root
	// (shouldn't happen) keep their full path.
	display := file
	if gen.crashPathRoot != "" && strings.HasPrefix(file, gen.crashPathRoot) {
		display = file[len(gen.crashPathRoot):]
	}
	gen.writeIndent()
	gen.output.WriteString("__ahoy_file = \"")
	gen.output.WriteString(gen.escapedFile(display))
	gen.output.WriteString("\"; __ahoy_line = ")
	gen.output.WriteString(line)
	gen.output.WriteString(";\n")
	// The lexically enclosing function travels with the statement too: a
	// bare entry marker goes stale as soon as the function calls anything
	// (a crash kept reporting the last-entered callee instead of the
	// function whose statement faulted). Empty when outside any function.
	if gen.currentAhoyFunction != "" {
		gen.writeIndent()
		gen.output.WriteString("__ahoy_func = \"")
		gen.output.WriteString(gen.currentAhoyFunction)
		gen.output.WriteString("\";\n")
	}
}

// escapeCFilename escapes a path for use inside a C string literal.
func escapeCFilename(path string) string {
	path = strings.ReplaceAll(path, "\\", "\\\\")
	return strings.ReplaceAll(path, "\"", "\\\"")
}

// escapedFile caches the C-string spelling of a source path. Every statement
// emits its file in a #line directive and again in the crash-location store;
// the same handful of paths repeat for the whole TU, and the two ReplaceAll
// passes in escapeCFilename are pure repeated work.
func (gen *CodeGenerator) escapedFile(path string) string {
	if gen.escapedFiles == nil {
		gen.escapedFiles = make(map[string]string)
	}
	if escaped, ok := gen.escapedFiles[path]; ok {
		return escaped
	}
	escaped := escapeCFilename(path)
	gen.escapedFiles[path] = escaped
	return escaped
}

// isHeapAllocatedType reports whether a declaration of this type owns heap
// memory that must be released when its scope exits. A fresh function value
// owns its closure environment; a copy of one does not (the declaration path
// only registers calls and literals, not identifiers).
func (gen *CodeGenerator) isHeapAllocatedType(varType string) bool {
	// Check if a type requires heap allocation
	if strings.HasPrefix(varType, "array") || varType == "AhoyArray*" {
		return true
	}
	if strings.HasPrefix(varType, "buffer") {
		return true
	}
	if strings.HasPrefix(varType, "dict") || varType == "HashMap*" {
		return true
	}
	if ahoy.IsFunctionType(varType) {
		return true
	}
	if varType == "pool" {
		return true
	}
	// String methods that return new strings are heap-allocated
	// JSON objects are heap-allocated
	if varType == "AhoyJSON*" {
		return true
	}
	// struct:soa values are stack structs but own their column buffers.
	if base := strings.TrimPrefix(strings.TrimSpace(varType), "struct:"); gen.soaStructs[base] {
		return true
	}
	return false
}

func (gen *CodeGenerator) generate(node *ahoy.ASTNode) {
	gen.generateNodeInternal(node, false)
}

func (gen *CodeGenerator) generateNode(node *ahoy.ASTNode) {
	gen.generateNodeInternal(node, false)
}

func (gen *CodeGenerator) generateNodeInternal(node *ahoy.ASTNode, isStatement bool) {
	if node == nil {
		return
	}

	// Statements carry a #line directive so that anything the C compiler,
	// sanitizers or a debugger report points at the .ahoy source rather than at
	// the generated C. They also record their Ahoy file/line in globals so a
	// segfault can be attributed to the exact statement (see emitStatementLocation).
	if isStatement {
		gen.emitStatementLocation(node)
		// The concurrency checker marks statements that touch state still
		// owned by a live task. Join before the statement: the programmer
		// does not have to write ahoy_wait() for ordinary result reads.
		if node.Type != ahoy.NODE_RETURN_STATEMENT && node.Type != ahoy.NODE_SPAWN && !gen.inDeferred {
			if gen.autoJoinBefore[node] {
				gen.writeIndent()
				gen.output.WriteString("ahoy_go_join_current();\n")
				gen.emitGoHandleClears()
			} else if roots := gen.autoJoinRoots[node]; len(roots) > 0 {
				gen.emitWaitForRoots(roots)
			}
		}
	}

	switch node.Type {
	case ahoy.NODE_PROGRAM:
		for _, child := range node.Children {
			// Top-level nodes are the only ones that know their file; statements
			// nested inside them inherit it through gen.currentFile.
			if child.File != "" {
				gen.currentFile = child.File
			}
			if child.Type == ahoy.NODE_VARIABLE_DECLARATION && gen.hasMainFunc {
				continue // emitted as a package global + init at main entry
			}
			gen.generateNodeInternal(child, true)
		}

	case ahoy.NODE_FUNCTION:
		gen.generateFunction(node)

	case ahoy.NODE_ASSIGNMENT, ahoy.NODE_VARIABLE_DECLARATION:
		// `r: ahoy f(args)` stores a task result. Requires a dedicated
		// declaration path (the task writes through a result pointer), so
		// handle it before the normal assignment/ownership machinery.
		if node.Type == ahoy.NODE_VARIABLE_DECLARATION && len(node.Children) == 1 &&
			node.Children[0] != nil && node.Children[0].Type == ahoy.NODE_SPAWN {
			gen.generateResultSpawnDeclaration(node)
			return
		}
		// A lambda initialised into a variable with a declared fn(...) type takes
		// its parameter and return types from that declaration.
		savedPending := gen.pendingFuncType
		if ahoy.IsFunctionType(node.DataType) {
			for _, c := range node.Children {
				if c.Type == ahoy.NODE_LAMBDA {
					gen.pendingFuncType = node.DataType
					break
				}
			}
		}
		gen.recordJobResultType(node)
		// Storing into a C callback typedef variable: &name must be emitted as
		// the raw C function pointer the typedef expects.
		savedCType := gen.pendingCType
		targetType := node.DataType
		if targetType == "" {
			if t, ok := gen.functionVars[node.Value]; ok {
				targetType = t
			} else if t, ok := gen.variables[node.Value]; ok {
				targetType = t
			}
		}
		if _, ok := gen.cFuncPtrTypedefs[targetType]; ok {
			gen.pendingCType = targetType
		}
		gen.generateAssignment(node)
		gen.pendingCType = savedCType
		gen.pendingFuncType = savedPending

	case ahoy.NODE_IF_STATEMENT:
		gen.generateIfStatement(node)

	case ahoy.NODE_SWITCH_STATEMENT:
		gen.generateSwitchStatement(node)

	case ahoy.NODE_WHILE_LOOP:
		gen.generateWhileLoop(node)

	case ahoy.NODE_FOR_LOOP:
		gen.generateForLoop(node)

	case ahoy.NODE_FOR_RANGE_LOOP:
		gen.generateForRangeLoop(node)

	case ahoy.NODE_FOR_COUNT_LOOP:
		gen.generateForCountLoop(node)

	case ahoy.NODE_FOR_IN_ARRAY_LOOP:
		gen.generateForInArrayLoop(node)

	case ahoy.NODE_FOR_IN_DICT_LOOP:
		gen.generateForInDictLoop(node)

	case ahoy.NODE_WHEN_STATEMENT:
		gen.generateWhenStatement(node)

	case ahoy.NODE_UNSAFE_BLOCK:
		// unsafe: ... $ is a checker-only gate; codegen emits the body inline.
		if len(node.Children) > 0 {
			for _, ch := range node.Children {
				if ch.Type == ahoy.NODE_BLOCK {
					for _, stmt := range ch.Children {
						gen.generateNodeInternal(stmt, true)
					}
				} else {
					gen.generateNodeInternal(ch, true)
				}
			}
		}

	case ahoy.NODE_RETURN_STATEMENT:
		gen.generateReturnStatement(node)

	case ahoy.NODE_IMPORT_STATEMENT:
		gen.generateImportStatement(node)

	case ahoy.NODE_PROGRAM_DECLARATION:
		// Skip program declarations in code generation
		return

	case ahoy.NODE_SPAWN:
		if !isStatement {
			fmt.Fprintf(os.Stderr, "error: 'ahoy' spawn is a statement, not an expression (line %d)\n", node.Line)
			gen.hasError = true
			return
		}
		gen.generateSpawn(node)
		gen.output.WriteString(";\n")

	case ahoy.NODE_CALL:
		if isStatement {
			rt := gen.inferType(node)
			if isStringLikeType(rt) {
				// Owned inline temporary (phase 4b): a statement-level call
				// returning an Owned string must be bound to a temp and freed
				// at statement end, otherwise it leaks.
				tmp := fmt.Sprintf("__stmt_result_%d", gen.varCounter)
				gen.varCounter++
				gen.writeIndent()
				gen.output.WriteString("char* ")
				gen.output.WriteString(tmp)
				gen.output.WriteString(" = ")
				gen.generateCall(node)
				gen.output.WriteString(";\n")
				gen.writeIndent()
				gen.output.WriteString("free(")
				gen.output.WriteString(tmp)
				gen.output.WriteString(");\n")
				break
			}
			// Phase 4b: hoist owned-string-returning call arguments to temps
			// so they can be freed after the statement (otherwise they leak).
			{
				needsHoist := false
				for _, arg := range node.Children {
					if arg != nil && gen.isOwnedStringReturningCall(arg) {
						needsHoist = true
					}
				}
				if needsHoist {
					modNode := &ahoy.ASTNode{
						Type:     node.Type,
						Value:    node.Value,
						DataType: node.DataType,
						Line:     node.Line,
						Column:   node.Column,
						Children: make([]*ahoy.ASTNode, len(node.Children)),
					}
					copy(modNode.Children, node.Children)
					var frees []string
					wroteOne := false
					for i, arg := range node.Children {
						if arg == nil || !gen.isOwnedStringReturningCall(arg) {
							continue
						}
						tmp := fmt.Sprintf("__arg_result_%d", gen.varCounter)
						gen.varCounter++
						if wroteOne {
							gen.writeIndent()
						}
						gen.writeIndent()
						gen.output.WriteString("char* ")
						gen.output.WriteString(tmp)
						gen.output.WriteString(" = ")
						gen.generateCall(arg)
						gen.output.WriteString(";\n")
						wroteOne = true
						modNode.Children[i] = &ahoy.ASTNode{
							Type:     ahoy.NODE_IDENTIFIER,
							Value:    tmp,
							DataType: "string",
							Line:     arg.Line,
							Column:   arg.Column,
						}
						frees = append(frees, tmp)
					}
					if wroteOne {
						gen.writeIndent()
					}
					gen.writeIndent()
					gen.generateCall(modNode)
					gen.output.WriteString(";\n")
					for _, t := range frees {
						gen.writeIndent()
						gen.output.WriteString("free(")
						gen.output.WriteString(t)
						gen.output.WriteString(");\n")
					}
					break
				}
			}
			gen.writeIndent()
		}
		gen.generateCall(node)
		if isStatement {
			gen.output.WriteString(";\n")
		}

	case ahoy.NODE_UNIQUE_ACCESS:
		// `%name` desugars to `node_unique(nodes, "name")`, reusing the
		// ordinary call path (name conversion, hot-reload getters, arity
		// checks already ran in the checker).
		if isStatement {
			gen.writeIndent()
		}
		gen.generateCall(&ahoy.ASTNode{
			Type:  ahoy.NODE_CALL,
			Value: "node_unique",
			Children: []*ahoy.ASTNode{
				{Type: ahoy.NODE_IDENTIFIER, Value: "nodes", Line: node.Line, Column: node.Column},
				{Type: ahoy.NODE_STRING, Value: node.Value, DataType: "string", Line: node.Line, Column: node.Column},
			},
			Line: node.Line, Column: node.Column,
		})
		if isStatement {
			gen.output.WriteString(";\n")
		}

	case ahoy.NODE_BINARY_OP:
		gen.generateBinaryOp(node)

	case ahoy.NODE_IS_LIST:
		gen.generateIsList(node)

	case ahoy.NODE_UNARY_OP:
		gen.generateUnaryOp(node)

	case ahoy.NODE_LAMBDA:
		gen.generateLambdaValue(node)

	case ahoy.NODE_TERNARY:
		if isStatement {
			gen.writeIndent()
		}
		gen.generateTernary(node)
		if isStatement {
			gen.output.WriteString(";\n")
		}

	case ahoy.NODE_IDENTIFIER:
		// Check if it's the loop counter variable
		if node.Value == "__loop_counter" && len(gen.loopCounters) > 0 {
			gen.output.WriteString(gen.loopCounters[len(gen.loopCounters)-1])
		} else if expr, isCapture := gen.closureCaptures[node.Value]; isCapture {
			// Within a closure thunk a captured local lives in the environment
			gen.output.WriteString(expr)
		} else {
			// Check if this is a global constant with a getter function
			if _, isGlobalConst := gen.globalConstantGetters[node.Value]; isGlobalConst {
				// Use getter function for hot reload support
				gen.output.WriteString("get_")
				gen.output.WriteString(node.Value)
				gen.output.WriteString("()")
			} else if resolvedName := gen.tryResolveEnumMember(node.Value); resolvedName != "" {
				// Check if this identifier might be an enum member (for switch cases)
				gen.output.WriteString(resolvedName)
			} else {
				// Check if it's a known constant/macro from raylib or other C libraries
				// These will be passed through directly to C
				// Don't convert variable names, only function names are converted
				gen.output.WriteString(node.Value)
			}
		}
		if isStatement {
			gen.output.WriteString(";\n")
		}

	case ahoy.NODE_NUMBER:
		gen.output.WriteString(node.Value)
		if isStatement {
			gen.output.WriteString(";\n")
		}

	case ahoy.NODE_STRING:
		// If used as a statement (isStatement == true), ignore it (no side effects)
		if !isStatement {
			gen.output.WriteString("\"")
			gen.output.WriteString(node.Value)
			gen.output.WriteString("\"")
		}

	case ahoy.NODE_RAW_STRING:
		// Raw strings preserve newlines and don't interpret escape sequences
		// In C, we need to escape the actual newlines and special chars for the string literal
		escaped := escapeRawString(node.Value)
		gen.output.WriteString("\"")
		gen.output.WriteString(escaped)
		gen.output.WriteString("\"")

	case ahoy.NODE_F_STRING:
		gen.generateFString(node)

	case ahoy.NODE_CHAR:
		gen.output.WriteString("'")
		gen.output.WriteString(node.Value)
		gen.output.WriteString("'")
		if isStatement {
			gen.output.WriteString(";\n")
		}

	case ahoy.NODE_BOOLEAN:
		if node.Value == "true" {
			gen.output.WriteString("true")
		} else {
			gen.output.WriteString("false")
		}

	case ahoy.NODE_NULL_LITERAL:
		gen.output.WriteString("NULL")
		if isStatement {
			gen.output.WriteString(";\n")
		}

	case ahoy.NODE_DICT_LITERAL:
		gen.generateDictLiteral(node)

	case ahoy.NODE_ARRAY_LITERAL:
		gen.generateArrayLiteral(node)

	case ahoy.NODE_OBJECT_LITERAL:
		gen.generateObjectLiteral(node)

	case ahoy.NODE_ARRAY_ACCESS:
		gen.generateArrayAccess(node)
		if isStatement {
			gen.output.WriteString(";\n")
		}

	case ahoy.NODE_STRING_SLICE:
		gen.generateStringSlice(node)
		if isStatement {
			gen.output.WriteString(";\n")
		}

	case ahoy.NODE_DICT_ACCESS:
		gen.generateDictAccess(node)
		if isStatement {
			gen.output.WriteString(";\n")
		}

	case ahoy.NODE_OBJECT_ACCESS:
		gen.generateObjectAccess(node)
		if isStatement {
			gen.output.WriteString(";\n")
		}

	case ahoy.NODE_BLOCK:
		for _, child := range node.Children {
			gen.generateNodeInternal(child, true)
		}
	case ahoy.NODE_ENUM_DECLARATION:
		gen.generateEnum(node)
	case ahoy.NODE_SUM_DECLARATION:
		// Desugared tag enum + payload struct + constructors. Types were
		// already emitted by generateTypeDeclarations; generate the functions.
		for _, child := range node.Children {
			gen.generateNodeInternal(child, false)
		}
	case ahoy.NODE_CONTRACT_DECLARATION:
		// The table struct is emitted by generateTypeDeclarations; the
		// signature nodes are metadata, not executable code.
		for _, child := range node.Children {
			if child.Type == ahoy.NODE_STRUCT_DECLARATION {
				gen.generateStruct(child)
			}
		}
	case ahoy.NODE_IMPL_DECLARATION:
		for _, child := range node.Children {
			if child.Type == ahoy.NODE_FUNCTION {
				gen.generateFunction(child)
			}
		}
	case ahoy.NODE_CONSTANT_DECLARATION:
		gen.generateConstant(node)
	case ahoy.NODE_TUPLE_ASSIGNMENT:
		gen.generateTupleAssignment(node)
	case ahoy.NODE_STRUCT_DECLARATION:
		gen.generateStruct(node)
	case ahoy.NODE_ALIAS_DECLARATION:
		// Type aliases are compile-time only, no C code needed
		return
	case ahoy.NODE_DISTINCT_DECLARATION:
		// Distinct newtypes share the base layout: record base for mapType.
		// DataType carries the base (set by parseDistinctDeclaration).
		if node.Value != "" && node.DataType != "" {
			gen.distinctTypes[node.Value] = node.DataType
		}
		return
	case ahoy.NODE_METHOD_CALL:
		if isStatement {
			gen.writeIndent()
		}
		gen.generateMethodCall(node)
		if isStatement {
			gen.output.WriteString(";\n")
		}
	case ahoy.NODE_TYPE_PROPERTY:
		gen.generateTypeProperty(node)
	case ahoy.NODE_MEMBER_ACCESS:
		gen.generateMemberAccess(node)
		if isStatement {
			gen.output.WriteString(";\n")
		}
	case ahoy.NODE_STATIC_MEMBER_ACCESS:
		gen.generateStaticMemberAccess(node)
		if isStatement {
			gen.output.WriteString(";\n")
		}
	case ahoy.NODE_HALT:
		// A halt leaves scopes whose cleanup frees locals. Spawned tasks may
		// still read those locals, so join before defers and frees run.
		gen.emitSpawnJoinForEarlyExit()
		// In-flight block-scoped defers would otherwise be skipped: the
		// early exit jumps over their block end. Flush them first
		// (use-then-free), over exactly the scopes being left.
		if label, ok := gen.loopEndLabelAcrossSwitch(); ok {
			// A switch-case boundary sits between halt and its loop: plain
			// `break` would only exit the switch, so clean through the loop
			// scope and jump to the loop end (cleanup already ran above the
			// goto — unlike user-level goto, removed for bypassing it).
			gen.flushBlockScopedDefers(gen.loopScopeStack[len(gen.loopScopeStack)-1])
			cleanup := gen.generateEarlyExitCleanup(false)
			if cleanup != "" {
				gen.output.WriteString(cleanup)
			}
			gen.writeIndent()
			gen.output.WriteString("goto ")
			gen.output.WriteString(label)
			gen.output.WriteString(";\n")
		} else if len(gen.switchCaseDepths) > 0 {
			// Breaking the switch itself: free only the case (and anything
			// deeper, e.g. an if around the halt) — never the enclosing
			// function locals, which outlive the switch.
			caseDepth := gen.switchCaseDepths[len(gen.switchCaseDepths)-1]
			gen.flushBlockScopedDefers(caseDepth)
			cleanup := gen.generateEarlyExitCleanupTo(caseDepth)
			if cleanup != "" {
				gen.output.WriteString(cleanup)
			}
			gen.writeIndent()
			gen.output.WriteString("break;\n")
		} else {
			// Generate cleanup for variables in nested scopes before breaking
			// Note: generateEarlyExitCleanup returns code WITH indentation/newlines
			if len(gen.loopScopeStack) > 0 {
				gen.flushBlockScopedDefers(gen.loopScopeStack[len(gen.loopScopeStack)-1])
			}
			cleanup := gen.generateEarlyExitCleanup(false)
			if cleanup != "" {
				gen.output.WriteString(cleanup)
			}
			gen.writeIndent()
			gen.output.WriteString("break;\n")
		}
	case ahoy.NODE_NEXT:
		gen.emitSpawnJoinForEarlyExit()
		// Generate cleanup for variables in nested scopes before continuing
		// Note: generateEarlyExitCleanup returns code WITH indentation/newlines.
		// Like halt, flush in-flight block-scoped defers first: `continue`
		// also skips their block end (function-level defers still run once
		// at function end).
		if len(gen.loopScopeStack) > 0 {
			gen.flushBlockScopedDefers(gen.loopScopeStack[len(gen.loopScopeStack)-1])
		} else if len(gen.switchCaseDepths) > 0 {
			gen.flushBlockScopedDefers(gen.switchCaseDepths[len(gen.switchCaseDepths)-1])
		}
		cleanup := gen.generateEarlyExitCleanup(false)
		if cleanup != "" {
			gen.output.WriteString(cleanup)
		}
		gen.writeIndent()
		gen.output.WriteString("continue;\n")
	case ahoy.NODE_ASSERT_STATEMENT:
		gen.generateAssertStatement(node)
	case ahoy.NODE_DEFER_STATEMENT:
		gen.generateDeferStatement(node)
	}
}

// funcImplTarget returns the builder where the current function's
// implementation should be written: a per-source-file builder when
// multi-TU splitting is active and we are in a user source file, otherwise
// the shared funcDecls (main.c / helpers).
func (gen *CodeGenerator) funcImplTarget() *strings.Builder {
	if gen.fileFuncDecls == nil {
		gen.fileFuncDecls = make(map[string]*strings.Builder)
	}
	if singleTU {
		return &gen.funcDecls
	}
	if gen.currentFile != "" {
		b, ok := gen.fileFuncDecls[gen.currentFile]
		if !ok {
			b = &strings.Builder{}
			// A source file's generated body is several times its source
			// size; a small initial reservation avoids the first handful of
			// grow-and-copy steps for every TU.
			b.Grow(outputBuilderInitialSize)
			gen.fileFuncDecls[gen.currentFile] = b
		}
		return b
	}
	return &gen.funcDecls
}

// generateFunction compiles one function into the per-file implementation
// buffer.
func (gen *CodeGenerator) generateFunction(node *ahoy.ASTNode) {
	funcName := node.Value
	// Top-level code may run inside the synthetic main group; a function
	// body has its own group (or none) and must restore the outer context
	// when codegen returns to its siblings.
	savedOuterGoGroup := gen.currentGoGroupVar
	savedOuterSpawnScopes := gen.spawnScopes
	savedOuterGoOwners := gen.goOwnerScopes
	savedOuterGoHandles := gen.currentGoHandles

	// Rename main to ahoy_main to avoid conflict with C's main
	cFuncName := funcName
	if funcName == "main" {
		cFuncName = "ahoy_main"
	}

	// Track this as a user-defined function (keep snake_case)
	gen.userFunctions[funcName] = true

	// Check if this function should be generated
	// Skip if: (1) never called AND (2) has untyped params or inferred return type
	// This prevents type inference errors in unused functions
	if !gen.calledFunctions[funcName] && funcName != "main" {
		// Check if function has untyped parameters
		hasUntypedParams := false
		params := node.Children[0]
		for _, param := range params.Children {
			if param.DataType == "" || param.DataType == "any" || param.DataType == "generic" {
				hasUntypedParams = true
				break
			}
		}

		// Check if function has inferred return type or void/no return type
		hasInferredReturn := node.DataType == "" || node.DataType == "infer"

		// Skip generation if both conditions are met
		if hasUntypedParams || hasInferredReturn {
			// Don't generate this function - it's never called and would cause type inference issues
			return
		}
	}

	returnType := "void"
	returnTypes := []string{}

	// Check if we have multiple return types (comma-separated in DataType)
	if node.DataType != "" {
		if node.DataType == "infer" {
			// Need to infer return types from the return statement
			inferredTypes := gen.inferReturnTypes(node)

			if len(inferredTypes) > 1 {
				// Multiple inferred return types
				returnTypes = inferredTypes

				// Generate struct definition for multi-return
				structName := fmt.Sprintf("%s_return", funcName)
				gen.funcReturnStructs.WriteString("typedef struct {\n")
				for i, rType := range returnTypes {
					// Use intptr_t for generic/any types (will be cast at call site)
					var mappedType string
					if rType == "generic" || rType == "any" {
						mappedType = "intptr_t"
					} else {
						mappedType = gen.mapType(rType)
					}
					gen.funcReturnStructs.WriteString("    ")
					gen.funcReturnStructs.WriteString(mappedType)
					gen.funcReturnStructs.WriteString(" ret")
					gen.funcReturnStructs.WriteString(strconv.Itoa(i))
					gen.funcReturnStructs.WriteString(";\n")
				}
				gen.funcReturnStructs.WriteString("} ")
				gen.funcReturnStructs.WriteString(structName)
				gen.funcReturnStructs.WriteString(";\n\n")
				returnType = structName
			} else if len(inferredTypes) == 1 {
				// Single inferred return type
				returnTypes = inferredTypes // Store for lookup
				returnType = gen.mapType(inferredTypes[0])
			} else {
				// No return statement found, default to void
				returnType = "void"
			}
		} else {
			// Use smart split that handles nested commas in dict<k,v>
			returnTypes = splitReturnTypes(node.DataType)

			if len(returnTypes) > 1 {
				// Multiple return types - create a struct
				structName := fmt.Sprintf("%s_return", funcName)
				gen.funcReturnStructs.WriteString("typedef struct {\n")
				for i, rType := range returnTypes {
					mappedType := gen.mapType(rType)
					gen.funcReturnStructs.WriteString("    ")
					gen.funcReturnStructs.WriteString(mappedType)
					gen.funcReturnStructs.WriteString(" ret")
					gen.funcReturnStructs.WriteString(strconv.Itoa(i))
					gen.funcReturnStructs.WriteString(";\n")
				}
				gen.funcReturnStructs.WriteString("} ")
				gen.funcReturnStructs.WriteString(structName)
				gen.funcReturnStructs.WriteString(";\n\n")
				returnType = structName
			} else {
				// Single return type (even if it contains commas like dict<k,v>)
				returnType = gen.mapType(node.DataType)
			}
		}
	}

	// Build parameter list for both declaration and forward declaration
	params := node.Children[0]
	paramList := ""
	for i, param := range params.Children {
		if i > 0 {
			paramList += ", "
		}
		paramType := "intptr_t" // default for untyped/generic/any parameters
		if param.DataType != "" {
			if param.DataType == "generic" || param.DataType == "any" {
				paramType = "intptr_t" // Use intptr_t for generic/any parameters
			} else {
				paramType = gen.mapType(param.DataType)
			}
		}
		paramList += fmt.Sprintf("%s %s", paramType, param.Value)
	}

	// Store return types and parameter types for this function (for later lookup)
	if len(returnTypes) > 0 {
		gen.functionReturnTypes[funcName] = returnTypes
	}

	// Store parameter types, names, and default values
	paramTypes := []string{}
	paramNames := []string{}
	paramDefaults := []*ahoy.ASTNode{}
	for _, param := range params.Children {
		paramNames = append(paramNames, param.Value)
		paramDefaults = append(paramDefaults, param.DefaultValue)
		if param.DataType != "" {
			paramTypes = append(paramTypes, param.DataType)
		} else {
			paramTypes = append(paramTypes, "any")
		}
	}
	gen.functionParamTypes[funcName] = paramTypes
	gen.functionParamNames[funcName] = paramNames
	gen.functionParamDefaults[funcName] = paramDefaults

	// Write forward declaration
	gen.funcForwardDecls.WriteString(returnType)
	gen.funcForwardDecls.WriteString(" ")
	gen.funcForwardDecls.WriteString(cFuncName)
	gen.funcForwardDecls.WriteString("(")
	gen.funcForwardDecls.WriteString(paramList)
	gen.funcForwardDecls.WriteString(");\n")
	fd := gen.funcImplTarget()
	// Write function implementation. A signature error (an unknown parameter or
	// return type) must be attributed to this function, not to whatever was
	// generated before it, so name the source line here too.
	if node.File != "" {
		fd.WriteString("#line ")
		fd.WriteString(strconv.Itoa(node.Line))
		fd.WriteString(" \"")
		fd.WriteString(gen.escapedFile(node.File))
		fd.WriteString("\"\n")
	}
	fd.WriteString(returnType)
	fd.WriteString(" ")
	fd.WriteString(cFuncName)
	fd.WriteString("(")
	fd.WriteString(paramList)
	fd.WriteString(") {\n")

	// Function body
	body := node.Children[1]
	oldOutput := gen.output
	// Write the body directly into the target file builder. The old path
	// built each body in a fresh strings.Builder and copied the whole result
	// into fd at the end; on multi-MB outputs that copy showed up as memmove.
	gen.output = fd
	gen.indent++

	// Store current function info for return statement generation
	gen.currentFunction = cFuncName
	gen.currentAhoyFunction = funcName
	gen.currentFunctionReturnType = returnType
	gen.currentFunctionHasMultiReturn = len(returnTypes) > 1

	// Initialize function-local variable scope and add parameters
	gen.functionVars = make(map[string]string)
	gen.dictSourcedVars = make(map[string]string)
	gen.dictSourcedKeys = make(map[string]string)
	gen.dictLoopValueExpr = make(map[string]string)
	gen.nestedScopeVars = make(map[string]bool)
	gen.varDeclIndent = make(map[string]int)
	// Array element types are function-local too: a `lines: array[int]`
	// parameter (or local) in one function used to poison every later
	// same-named array program-wide (the stale entry won via the
	// first-wins guard), miscompiling element accesses into segfaults.
	gen.arrayElementTypes = make(map[string]string)
	gen.array2DElementTypes = make(map[string]string)

	// Clear function-local declared variables for this new function
	gen.declaredFunctionVars = make(map[string]bool)
	// Start a fresh block-scope chain; the outermost entry is the function body.
	gen.scopeDeclared = []map[string]bool{{}}

	for _, param := range params.Children {
		if param.DataType != "" {
			gen.functionVars[param.Value] = param.DataType

			// Parameters arrive declared (they are C function parameters):
			// an assignment to one must emit a plain store. Without these
			// marks the assign path treated params as undeclared and
			// emitted a fresh C declaration, which collided with the
			// parameter (or silently shadowed it).
			gen.declaredFunctionVars[param.Value] = true
			gen.markDeclaredInCurrentScope(param.Value)

			// Track array element types for typed array parameters
			if strings.HasPrefix(param.DataType, "array[") {
				elemType := strings.TrimSuffix(strings.TrimPrefix(param.DataType, "array["), "]")
				gen.arrayElementTypes[param.Value] = elemType
				// For 2D arrays (array[array[type]]), also track inner element type
				if strings.HasPrefix(elemType, "array[") {
					nestedElemType := strings.TrimSuffix(strings.TrimPrefix(elemType, "array["), "]")
					gen.array2DElementTypes[param.Value] = nestedElemType
				}
			}
		} else {
			// Parameters without explicit type are any (generic)
			gen.functionVars[param.Value] = "any"
			gen.declaredFunctionVars[param.Value] = true
			gen.markDeclaredInCurrentScope(param.Value)
		}
	}

	// Initialize deferred statements stack for this function
	gen.deferredStatements = []deferredStmt{}
	gen.heapAllocatedVars = make(map[string]bool)
	gen.heapArrayOwnsStrings = make(map[string]bool)
	gen.heapVarScopes = make(map[string]int)
	gen.heapVarTypes = make(map[string]string)
	gen.scopeDepth = 0
	gen.spawnScopes = make(map[int]bool)
	gen.goOwnerScopes = []map[string]*goRootState{{}}
	gen.scopeAllocations = make(map[int][]string)
	gen.loopScopeStack = make([]int, 0)
	gen.loopEndLabels = make([]loopEndLabel, 0)
	gen.pendingLoopEndLabel = ""
	gen.switchCaseDepths = nil
	gen.varAllocClass = make(map[string]AllocationClass)
	gen.escapingVars = make(map[string]bool)
	gen.storedVars = make(map[string]bool)
	gen.deferredUsers = make(map[string]bool)
	gen.aliasEdges = make(map[string]map[string]int)
	gen.manuallyFreedVars = make(map[string]bool)
	gen.autoFreedVars = make(map[string]bool)
	gen.functionParameters = make(map[string]bool)

	// Mark function parameters so we never auto-free them. They are visible for
	// the whole function body, so they belong in the outermost block scope.
	for _, param := range params.Children {
		gen.functionParameters[param.Value] = true
		gen.markDeclaredInCurrentScope(param.Value)
	}

	// Crash reporting: record which Ahoy function is executing. Per-statement
	// stores keep file/line current; this covers entry and bodies with no
	// tracked statements. The Ahoy-level name reads better than the C name.
	if gen.enableSignalHandler && CrashLineTracking {
		gen.writeIndent()
		gen.output.WriteString("__ahoy_func = \"")
		gen.output.WriteString(funcName)
		gen.output.WriteString("\";\n")
	}

	// Region lifecycle (unified plan): frame + scene arenas created once in
	// main. The frame arena is no longer reset at engine_frame entry (marks
	// handle it). The scene arena is NOT reset at game_switch_scene entry
	// either (phase 6: reset-after-teardown / double-buffer). Both arenas
	// are idle until routing lands, so removing the resets is safe.
	if funcName == "main" {
		gen.writeIndent()
		gen.output.WriteString("__ahoy_frame_arena = ahoy_arena_new(1 << 16);\n")
		gen.writeIndent()
		gen.output.WriteString("__ahoy_scene_arena = ahoy_arena_new(1 << 20);\n")
		gen.writeIndent()
		gen.output.WriteString("__ahoy_scene_arena_next = ahoy_arena_new(1 << 20);\n")
	}

	// Multi-value returns need per-field promotion; keep them on Owned in phase 1.
	// Save and restore: without the restore, one multi-return function
	// would disable routing for every function generated after it.
	savedArenaRouting := gen.arenaRouting
	if gen.arenaRouting && gen.currentFunctionHasMultiReturn {
		gen.arenaRouting = false
	}

	// Struct-field cleanup needs to know, before the declaration is emitted,
	// which string fields the function assigns. The literal's fields are then
	// duplicated from the start, so a conditional first store never leaves a
	// static default for the scope-exit free to touch.
	gen.prepareOwnedStructLocals(body)

	// Typed array[string] parameters arrive with owned string elements by
	// the language contract (the caller's scope frees the shell+pieces).
	// Marking them lets an in-callee push duplicate a borrowed literal
	// instead of letting the caller deep-free a static string.
	for _, param := range params.Children {
		if param.DataType != "" {
			if elem, ok := gen.stringArrayElem(param.Value); ok && isStringLikeType(elem) {
				gen.heapArrayOwnsStrings[param.Value] = true
			}
		}
	}

	// Watermark mark stack (phase 2). Emitted before body, after arena creation.
	if gen.arenaMarksEnabled {
		gen.writeIndent()
		gen.output.WriteString("AhoyArenaMark __ahoy_marks[256];\n")
		gen.writeIndent()
		gen.output.WriteString("__ahoy_marks[0] = ahoy_arena_mark(__ahoy_frame_arena);\n")
	}

	if funcName == "main" && len(gen.pendingGlobals) > 0 {
		gen.emitGlobalInits()
	}

	// Implicit wait group for every function that spawns tasks. The group
	// lives on this function's stack; tasks carry a pointer to it, and the
	// join below (plus the one emitted at every return) guarantees no task
	// can outlive the frame.
	gen.currentGoGroupVar = ""
	gen.currentGoHandles = nil
	if gen.funcSpawns[funcName] {
		groupVar := fmt.Sprintf("__ahoy_go_group_%d", gen.varCounter)
		gen.varCounter++
		gen.writeIndent()
		gen.output.WriteString("AhoyGoGroup ")
		gen.output.WriteString(groupVar)
		gen.output.WriteString(";\n")
		gen.writeIndent()
		gen.output.WriteString("ahoy_go_enter(&")
		gen.output.WriteString(groupVar)
		gen.output.WriteString(");\n")
		gen.currentGoGroupVar = groupVar

		gen.currentGoHandles = gen.collectSpawnHandleVars(body)
		for _, h := range gen.currentGoHandles {
			gen.writeIndent()
			gen.output.WriteString("void* ")
			gen.output.WriteString(h)
			gen.output.WriteString(" = NULL;\n")
		}
	}

	gen.generateNodeInternal(body, false)

	// Join before auto-frees and deferred cleanup: tasks may read values
	// those cleanups would otherwise release.
	if gen.currentGoGroupVar != "" {
		gen.writeIndent()
		gen.output.WriteString("ahoy_go_leave();\n")
		gen.currentGoGroupVar = ""
	}
	gen.currentGoGroupVar = savedOuterGoGroup
	gen.spawnScopes = savedOuterSpawnScopes
	gen.goOwnerScopes = savedOuterGoOwners
	gen.currentGoHandles = savedOuterGoHandles

	// Add automatic defer free for heap-allocated variables that don't escape
	gen.addAutomaticDeferFrees()

	// Execute deferred statements in LIFO order before function end
	if len(gen.deferredStatements) > 0 {
		for i := len(gen.deferredStatements) - 1; i >= 0; i-- {
			gen.output.WriteString(gen.deferredStatements[i].code)
		}
	}

	// (Per-function arena teardown removed with the prologue above.)

	// Watermark rewind: restore frame arena to function-entry mark.
	if gen.arenaMarksEnabled {
		gen.writeIndent()
		gen.output.WriteString("ahoy_arena_rewind(__ahoy_frame_arena, __ahoy_marks[0]);\n")
	}

	// Region teardown for main: report high-water marks under -show_leaks,
	// then destroy both arenas. Early returns from main skip this (process
	// exit reclaims; the report is best-effort).
	// NOTE: the high-water read goes through ahoy_arena_high_water(), not
	// `->highWater`: main.h only forward-declares AhoyArena, so any other
	// TU dereferencing it fails to compile (invalid use of incomplete
	// typedef). The accessor lives in the host runtime next to the arena.
	if funcName == "main" {
		if ArenaDebug {
			gen.writeIndent()
			gen.output.WriteString("fprintf(stderr, \"[ahoy-memory] frame high-water: %zu bytes; scene high-water: %zu bytes\\n\", ahoy_arena_high_water(__ahoy_frame_arena), ahoy_arena_high_water(__ahoy_scene_arena));\n")
		}
		gen.writeIndent()
		gen.output.WriteString("ahoy_arena_destroy(__ahoy_frame_arena); __ahoy_frame_arena = NULL;\n")
		gen.writeIndent()
		gen.output.WriteString("ahoy_arena_destroy(__ahoy_scene_arena); __ahoy_scene_arena = NULL;\n")
		gen.writeIndent()
		gen.output.WriteString("ahoy_arena_destroy(__ahoy_scene_arena_next); __ahoy_scene_arena_next = NULL;\n")
	}

	fd.WriteString("}\n\n")

	gen.indent--
	gen.output = oldOutput
	gen.arenaRouting = savedArenaRouting
	gen.currentFunction = ""
	gen.currentAhoyFunction = ""
	gen.currentFunctionReturnType = ""
	gen.currentFunctionHasMultiReturn = false
	gen.functionVars = nil                           // Clear function scope
	gen.deferredStatements = nil                     // Clear deferred statements
	gen.declaredFunctionVars = make(map[string]bool) // Clear function-local declarations
}

// generateBufferWrite emits a store into contiguous storage
// (bounds-checked unless -fast). elem is the lane.
func (gen *CodeGenerator) generateBufferWrite(node *ahoy.ASTNode, arrayName string, indexNode *ahoy.ASTNode, valueNode *ahoy.ASTNode, elem string) {
	gen.writeIndent()
	objExpr := gen.nameExpr(arrayName)
	cStruct := bufferCStruct(elem)
	cElem := bufferCarith(elem)
	if gen.enableBoundsChecking && !gen.rangeProvesBuffer(arrayName, indexNode) {
		gen.output.WriteString("{ int __idx = ")
		gen.generateNode(indexNode)
		gen.output.WriteString("; ")
		gen.output.WriteString(cStruct)
		gen.output.WriteString("* __b = ")
		gen.output.WriteString(objExpr)
		gen.output.WriteString("; ")
		gen.output.WriteString("if (__idx < 0 || __idx >= __b->length) { ")
		gen.output.WriteString("fprintf(stderr, \"RUNTIME ERROR: Buffer bounds violation\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  File: ")
		gen.output.WriteString(gen.sourceFilename)
		gen.output.WriteString("\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  Line: ")
		gen.output.WriteString(strconv.Itoa(node.Line))
		gen.output.WriteString("\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  Buffer: ")
		gen.output.WriteString(arrayName)
		gen.output.WriteString("\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  Index: %d\\n\", __idx); ")
		gen.output.WriteString("fprintf(stderr, \"  Valid range: 0 to %d\\n\", __b->length - 1); ")
		gen.output.WriteString("ahoy_fatal_exit_at(NULL, 0); } ")
		gen.output.WriteString("__b->data[__idx] = (")
		gen.output.WriteString(cElem)
		gen.output.WriteString(")(")
		gen.generateNode(valueNode)
		gen.output.WriteString("); }\n")
		return
	}
	gen.output.WriteString(objExpr)
	gen.output.WriteString("->data[")
	gen.generateNode(indexNode)
	gen.output.WriteString("] = (")
	gen.output.WriteString(cElem)
	gen.output.WriteString(")(")
	gen.generateNode(valueNode)
	gen.output.WriteString(");\n")
}

func (gen *CodeGenerator) generateAssignment(node *ahoy.ASTNode) {
	// Hot-reload state audit (phase 6): a global must not hold an arena
	// pointer, since arena memory is invalidated on rewind/reload.
	if gen.currentFunction == "" && node.Value != "" && node.Children != nil && len(node.Children) > 0 {
		vn := node.Children[0]
		if vn.Type == ahoy.NODE_IDENTIFIER && gen.varAllocClass[vn.Value] == AllocArena {
			fmt.Fprintf(os.Stderr, "warning: global '%s' assigned arena-class value '%s'; hot-reload state must be Owned\n", node.Value, vn.Value)
		}
	}
	gen.writeIndent()

	// Check if this is a static member access assignment (StructType.#static_field: value)
	if len(node.Children) == 2 && node.Children[0].Type == ahoy.NODE_STATIC_MEMBER_ACCESS {
		gen.generateStaticMemberAccess(node.Children[0])
		gen.output.WriteString(" = ")
		gen.generateNode(node.Children[1])
		gen.output.WriteString(";\n")
		return
	}

	// Check if this is a property/element/pointer assignment (obj<'prop'>: value or dict{"key"}: value or obj.prop: value or ^ptr: value)
	// In this case, Children[0] is the access node, Children[1] is the value
	if len(node.Children) == 2 &&
		(node.Children[0].Type == ahoy.NODE_OBJECT_ACCESS ||
			node.Children[0].Type == ahoy.NODE_DICT_ACCESS ||
			node.Children[0].Type == ahoy.NODE_ARRAY_ACCESS ||
			node.Children[0].Type == ahoy.NODE_MEMBER_ACCESS ||
			node.Children[0].Type == ahoy.NODE_UNARY_OP) {

		// Special handling for chained array assignment (2D arrays): grid[i][j]: value
		if node.Children[0].Type == ahoy.NODE_ARRAY_ACCESS && node.Children[0].Value == "" {
			gen.generateChainedArrayAssignment(node)
			return
		}

		// Special handling for array assignment
		if node.Children[0].Type == ahoy.NODE_ARRAY_ACCESS {
			arrayName := node.Children[0].Value
			// Unified `[]`: an array-shaped access on a dict-typed base (or
			// with a string key) is really a dict store. Route to the dict
			// putter so `d[var] = v` and `d["k"] = v` work in codegen mode.
			if gen.isDictIndexAccess(node.Children[0]) {
				dictName := gen.nameExpr(arrayName)
				gen.generateDictPutTyped(dictName, node.Children[0].Children[0], node.Children[1])
				return
			}
			indexNode := node.Children[0].Children[0]
			valueNode := node.Children[1]

			// Non-owning view store: v[i] = value writes the root array
			// through the view's window. No ownership transfer happens;
			// strings are duplicated so the slot owns its own copy.
			if vt, ok := gen.viewVarType(arrayName); ok {
				gen.generateViewWrite(node, arrayName, vt)
				return
			}

			// Slot outlives the statement. String values are duplicated by
			// the emitter below (see slotStoreNeedsDup / owned-string
			// arrays), so their source keeps its own cleanup. A whole local
			// struct value is copied by value; its owned fields still belong
			// to the local, which must not free them while the array uses
			// the copy.
			if valueNode.Type == ahoy.NODE_IDENTIFIER && gen.ownedStructVars[valueNode.Value] {
				gen.escapingVars[valueNode.Value] = true
			}

			// Flat buffer store: contiguous lanes, no boxing.
			if gen.isBufferVar(arrayName) {
				gen.generateBufferWrite(node, arrayName, indexNode, valueNode, gen.bufferElemOfVar(arrayName))
				return
			}

			// Check if the variable type is intptr_t, void*, generic, or any (might need casting to AhoyArray*)
			needsArrayCast := false
			if varType, exists := gen.variables[arrayName]; exists {
				if varType == "intptr_t" || varType == "void*" || varType == "generic" || varType == "any" {
					needsArrayCast = true
				}
			}
			if varType, exists := gen.functionVars[arrayName]; exists {
				if varType == "intptr_t" || varType == "void*" || varType == "generic" || varType == "any" {
					needsArrayCast = true
				}
			}

			// Check element type for proper assignment
			var elemType string
			if et, exists := gen.arrayElementTypes[arrayName]; exists {
				elemType = et
			}

			if gen.enableBoundsChecking {
				// Generate bounds check before assignment
				gen.output.WriteString("{ int __idx = ")
				gen.generateNode(indexNode)
				gen.output.WriteString("; ")

				if needsArrayCast {
					gen.output.WriteString("AhoyArray* __arr = (AhoyArray*)")
					gen.output.WriteString(arrayName)
					gen.output.WriteString("; ")
				} else {
					gen.output.WriteString("AhoyArray* __arr = ")
					gen.output.WriteString(arrayName)
					gen.output.WriteString("; ")
				}

				gen.output.WriteString("if (__idx < 0 || __idx >= __arr->length) { ")
				gen.output.WriteString("fprintf(stderr, \"RUNTIME ERROR: Array bounds violation\\n\"); ")
				gen.output.WriteString("fprintf(stderr, \"  File: ")
				gen.output.WriteString(gen.sourceFilename)
				gen.output.WriteString("\\n\"); ")
				gen.output.WriteString("fprintf(stderr, \"  Line: ")
				gen.output.WriteString(strconv.Itoa(node.Children[0].Line))
				gen.output.WriteString("\\n\"); ")
				gen.output.WriteString("fprintf(stderr, \"  Array: ")
				gen.output.WriteString(arrayName)
				gen.output.WriteString("\\n\"); ")
				gen.output.WriteString("fprintf(stderr, \"  Index: %d\\n\", __idx); ")
				gen.output.WriteString("fprintf(stderr, \"  Valid range: 0 to %d\\n\", __arr->length - 1); ")
				gen.output.WriteString("ahoy_fatal_exit_at(NULL, 0); ")
				gen.output.WriteString("} ")
			}

			// Handle assignment based on element type
			if elemType != "" {
				cType := gen.mapType(elemType)
				// Check if it's a C struct OR an Ahoy user-defined struct
				isCStruct := gen.cTypeDefinitions[cType] && !strings.HasSuffix(cType, "*") &&
					cType != "int" && cType != "double" && cType != "char*" && cType != "bool"
				isAhoyStruct := false
				if !isCStruct {
					// Check if it's an Ahoy struct
					if _, exists := gen.structs[elemType]; exists {
						isAhoyStruct = true
					} else if _, exists := gen.structs[cType]; exists {
						isAhoyStruct = true
					}
				}

				if isCStruct || isAhoyStruct {
					// For C structs, assign to the dereferenced pointer
					if gen.enableBoundsChecking {
						gen.output.WriteString("*(")
						gen.output.WriteString(cType)
						gen.output.WriteString("*)__arr->data[__idx] = ")
					} else {
						if needsArrayCast {
							gen.output.WriteString("*(")
							gen.output.WriteString(cType)
							gen.output.WriteString("*)((AhoyArray*)")
							gen.output.WriteString(arrayName)
							gen.output.WriteString(")->data[")
						} else {
							gen.output.WriteString("*(")
							gen.output.WriteString(cType)
							gen.output.WriteString("*)")
							gen.output.WriteString(arrayName)
							gen.output.WriteString("->data[")
						}
						gen.generateNode(indexNode)
						gen.output.WriteString("] = ")
					}
					gen.generateNode(valueNode)
					gen.output.WriteString(";")
				} else if cType == "double" || cType == "float" {
					// A float element is a heap double: the runtime reads
					// AHOY_TYPE_FLOAT elements as double*. A numeric cast stored
					// 4.25 as 4, and the next read dereferenced address 4.
					if gen.enableBoundsChecking {
						gen.output.WriteString("__arr->data[__idx] = (intptr_t)({ double* __fp = (double*)(intptr_t)__arr->data[__idx]; if (!__fp) __fp = malloc(sizeof(double)); *__fp = ")
					} else {
						if needsArrayCast {
							gen.output.WriteString("((AhoyArray*)")
							gen.output.WriteString(arrayName)
							gen.output.WriteString(")->data[")
						} else {
							gen.output.WriteString(arrayName)
							gen.output.WriteString("->data[")
						}
						gen.generateNode(indexNode)
						gen.output.WriteString("] = (intptr_t)({ double* __fp = malloc(sizeof(double)); *__fp = ")
					}
					gen.generateNode(valueNode)
					gen.output.WriteString("; __fp; });")
				} else if cType == "char*" {
					// For strings, store as pointer. An owned-read element
					// is duplicated so the slot survives the source array.
					// Overwriting a slot frees the old string first (when the
					// array owns its elements), otherwise every `arr[i] = s`
					// in a loop leaks the previous binding. The new value is
					// evaluated into a temp BEFORE the free (it may read the
					// old slot, e.g. `arr[0] = arr[0] + "x"`), and the free
					// is skipped when the new pointer aliases the old slot.
					wasOwning := gen.heapArrayOwnsStrings[arrayName]
					if isStringLikeType(elemType) {
						gen.heapArrayOwnsStrings[arrayName] = true
					}
					if gen.enableBoundsChecking {
						gen.output.WriteString("{ char* __old = (__arr->types && __arr->types[__idx]==AHOY_TYPE_STRING) ? (char*)(intptr_t)__arr->data[__idx] : (char*)0; char* __nv = ")
					} else {
						gen.output.WriteString("{ int __sidx = ")
						gen.generateNode(indexNode)
						gen.output.WriteString("; ")
						if needsArrayCast {
							gen.output.WriteString("AhoyArray* __sarr = (AhoyArray*)")
						} else {
							gen.output.WriteString("AhoyArray* __sarr = ")
						}
						gen.output.WriteString(arrayName)
						gen.output.WriteString("; char* __old = (__sarr->types && __sarr->types[__sidx]==AHOY_TYPE_STRING) ? (char*)(intptr_t)__sarr->data[__sidx] : (char*)0; char* __nv = ")
					}
					targetArena := arrayName != "" && gen.varAllocClass[arrayName] == AllocArena
					if targetArena {
						// Mixed-class promotion: an owned/borrowed string stored
						// into an arena array must be copied into the arena so
						// its lifetime matches the container (rewind reclaims both).
						if gen.slotStoreNeedsDup(valueNode) && !gen.isArenaStringExpr(valueNode) {
							gen.output.WriteString("ahoy_arena_sprintf(__ahoy_frame_arena, \"%s\", ")
							gen.generateNode(valueNode)
							gen.output.WriteString(")")
						} else {
							gen.generateNode(valueNode)
						}
					} else {
						// An owned-strings array must hold only heap copies.
						// Fresh owned expressions transfer ownership; every
						// borrowed/static/local source is duplicated.
						if gen.slotStoreNeedsDup(valueNode) ||
							(gen.heapArrayOwnsStrings[arrayName] && !gen.exprIsEphemeralOwnedString(valueNode)) {
							gen.emitStringCopy(valueNode)
						} else {
							gen.generateNode(valueNode)
						}
					}
					if gen.enableBoundsChecking {
						// Free the overwritten slot only when the array
						// already owned its elements (all heap by
						// construction or promotion). A newly-promoted
						// array may still hold statics in other slots, but
						// the overwritten slot's old value is heap exactly
						// when wasOwning — otherwise it is static/borrowed
						// and freeing it would crash.
						if wasOwning {
							gen.output.WriteString("; if (__old && __old != __nv) free(__old); ")
						} else {
							gen.output.WriteString("; ")
						}
						gen.output.WriteString("__arr->data[__idx] = (intptr_t)__nv; __arr->types[__idx] = AHOY_TYPE_STRING; }")
					} else {
						gen.output.WriteString("; ")
						if wasOwning {
							gen.output.WriteString("if (__old && __old != __nv) free(__old); ")
						}
						gen.output.WriteString("__sarr->data[__sidx] = (intptr_t)__nv; __sarr->types[__sidx] = AHOY_TYPE_STRING; }")
					}
					gen.output.WriteString(";")
				} else {
					// For int and other intptr_t-compatible types, direct assignment
					if gen.enableBoundsChecking {
						gen.output.WriteString("__arr->data[__idx] = (intptr_t)(intptr_t)")
					} else {
						if needsArrayCast {
							gen.output.WriteString("((AhoyArray*)")
							gen.output.WriteString(arrayName)
							gen.output.WriteString(")->data[")
						} else {
							gen.output.WriteString(arrayName)
							gen.output.WriteString("->data[")
						}
						gen.generateNode(indexNode)
						gen.output.WriteString("] = (void*)(intptr_t)")
					}
					gen.generateNode(valueNode)
					gen.output.WriteString(";")
				}
			} else {
				// Unknown type - assume intptr_t. Owned-read strings are
				// still duplicated (same pointer width either way).
				if gen.enableBoundsChecking {
					gen.output.WriteString("__arr->data[__idx] = (intptr_t)(intptr_t)")
				} else {
					if needsArrayCast {
						gen.output.WriteString("((AhoyArray*)")
						gen.output.WriteString(arrayName)
						gen.output.WriteString(")->data[")
					} else {
						gen.output.WriteString(arrayName)
						gen.output.WriteString("->data[")
					}
					gen.generateNode(indexNode)
					gen.output.WriteString("] = (void*)(intptr_t)")
				}
				if gen.slotStoreNeedsDup(valueNode) {
					gen.output.WriteString("strdup(")
					gen.generateNode(valueNode)
					gen.output.WriteString(")")
				} else {
					gen.generateNode(valueNode)
				}
				gen.output.WriteString(";")
			}

			if gen.enableBoundsChecking {
				gen.output.WriteString(" }\n")
			} else {
				gen.output.WriteString("\n")
			}
			return
		}

		// Special handling for dict assignment - d<"key">: value
		if node.Children[0].Type == ahoy.NODE_DICT_ACCESS {
			dictName := gen.nameExpr(node.Children[0].Value)
			keyNode := node.Children[0].Children[0]
			valueNode := node.Children[1]

			gen.generateDictPutTyped(dictName, keyNode, valueNode)
			return
		}

		// Special handling for object access assignment - use hashMapPut if it's a HashMap/dict/generic
		if node.Children[0].Type == ahoy.NODE_OBJECT_ACCESS {
			objectName := node.Children[0].Value
			propertyName := ""
			if len(node.Children[0].Children) > 0 && node.Children[0].Children[0].Type == ahoy.NODE_STRING {
				propertyName = node.Children[0].Children[0].Value
			}

			// Check if this is a HashMap/dict or generic parameter
			objectType := ""
			if varType, exists := gen.variables[objectName]; exists {
				objectType = varType
			} else if varType, exists := gen.functionVars[objectName]; exists {
				objectType = varType
			}

			// If object is dict, HashMap*, generic, any, or intptr_t, store the value
			// through the typed putter (see generateDictPutTyped)
			if objectType == "dict" || objectType == "HashMap*" || objectType == "generic" || objectType == "any" || objectType == "intptr_t" ||
				strings.HasPrefix(objectType, "dict[") || strings.HasPrefix(objectType, "dict<") {
				keyNode := &ahoy.ASTNode{Type: ahoy.NODE_STRING, Value: propertyName, Line: node.Line}
				dictExpr := objectName
				if objectType == "generic" || objectType == "any" || objectType == "intptr_t" {
					dictExpr = "(HashMap*)" + objectName
				}
				gen.generateDictPutTyped(dictExpr, keyNode, node.Children[1])
				return
			}
		}

		// Special handling for member access on 2D array elements: arr[i][j].field: value
		if node.Children[0].Type == ahoy.NODE_MEMBER_ACCESS &&
			len(node.Children[0].Children) > 0 &&
			node.Children[0].Children[0].Type == ahoy.NODE_ARRAY_ACCESS &&
			node.Children[0].Children[0].Value == "" &&
			len(node.Children[0].Children[0].Children) == 2 {

			chainedAccess := node.Children[0].Children[0]
			memberName := node.Children[0].Value
			innerAccess := chainedAccess.Children[0]
			outerIndex := chainedAccess.Children[1]
			valueNode := node.Children[1]

			// Slot-outlives-statement protection, as for plain stores.
			// String sources are duplicated by the emitter below, so they
			// keep their own cleanup; by-reference stores still escape.
			if !gen.slotStoreNeedsDup(valueNode) {
				gen.markEscapingVariables(valueNode)
				gen.markStoredVariables(valueNode)
				gen.markValueDeps(valueNode)
			}

			// Get the 2D array's nested element type
			var elemType string
			if innerAccess.Type == ahoy.NODE_ARRAY_ACCESS && innerAccess.Value != "" {
				if et, exists := gen.array2DElementTypes[innerAccess.Value]; exists {
					elemType = et
				}
			}

			if elemType != "" {
				cType := gen.mapType(elemType)
				// Check if it's a struct type
				isStruct := false
				if _, exists := gen.structs[elemType]; exists {
					isStruct = true
				} else if _, exists := gen.structs[cType]; exists {
					isStruct = true
				}

				if isStruct {
					gen.writeIndent()
					// Generate: ((StructType*)(intptr_t)((AhoyArray*)inner_access)->data[outer_idx])->member = value
					gen.output.WriteString("((")
					gen.output.WriteString(cType)
					gen.output.WriteString("*)(intptr_t)((AhoyArray*)")
					gen.generateNode(innerAccess)
					gen.output.WriteString(")->data[")
					gen.generateNode(outerIndex)
					gen.output.WriteString("])->")
					gen.output.WriteString(memberName)
					gen.output.WriteString(" = ")
					if gen.slotStoreNeedsDup(valueNode) {
						gen.output.WriteString("strdup(")
						gen.generateNode(valueNode)
						gen.output.WriteString(")")
					} else {
						gen.generateNode(valueNode)
					}
					gen.output.WriteString(";\n")
					return
				}
			}
		}

		// Special handling for member access on array elements: arr[i].field: value
		if node.Children[0].Type == ahoy.NODE_MEMBER_ACCESS &&
			len(node.Children[0].Children) > 0 &&
			node.Children[0].Children[0].Type == ahoy.NODE_ARRAY_ACCESS {

			arrayAccessNode := node.Children[0].Children[0]
			memberName := node.Children[0].Value
			arrayName := arrayAccessNode.Value
			indexNode := arrayAccessNode.Children[0]
			valueNode := node.Children[1]

			// Same slot-outlives-statement protection as plain element
			// stores: a heap string value is duplicated by the emitter, so
			// it keeps its own cleanup; by-reference stores still escape.
			if !gen.slotStoreNeedsDup(valueNode) {
				gen.markEscapingVariables(valueNode)
				gen.markStoredVariables(valueNode)
				gen.markValueDeps(valueNode)
			}

			// Get array element type
			var elemType string
			if et, exists := gen.arrayElementTypes[arrayName]; exists {
				elemType = et
			}

			if elemType != "" {
				cType := gen.mapType(elemType)
				// Check if it's a struct type
				isCStruct := gen.cTypeDefinitions[cType] && !strings.HasSuffix(cType, "*") &&
					cType != "int" && cType != "double" && cType != "char*" && cType != "bool"
				isAhoyStruct := false
				if !isCStruct {
					if _, exists := gen.structs[elemType]; exists {
						isAhoyStruct = true
					} else if _, exists := gen.structs[cType]; exists {
						isAhoyStruct = true
					}
				}

				if isCStruct || isAhoyStruct {
					// For struct arrays, we need to access the pointer directly
					gen.writeIndent()
					if gen.enableBoundsChecking {
						gen.output.WriteString("{ int __idx = ")
						gen.generateNode(indexNode)
						gen.output.WriteString("; ")
						gen.output.WriteString("AhoyArray* __arr = ")
						gen.output.WriteString(arrayName)
						gen.output.WriteString("; ")
						gen.output.WriteString("if (__idx < 0 || __idx >= __arr->length) { ")
						gen.output.WriteString("fprintf(stderr, \"RUNTIME ERROR: Array bounds violation\\n\"); ")
						gen.output.WriteString("fprintf(stderr, \"  File: ")
						gen.output.WriteString(gen.sourceFilename)
						gen.output.WriteString("\\n\"); ")
						gen.output.WriteString("fprintf(stderr, \"  Line: ")
						gen.output.WriteString(strconv.Itoa(node.Line))
						gen.output.WriteString("\\n\"); ")
						gen.output.WriteString("fprintf(stderr, \"  Array: ")
						gen.output.WriteString(arrayName)
						gen.output.WriteString("\\n\"); ")
						gen.output.WriteString("fprintf(stderr, \"  Index: %d\\n\", __idx); ")
						gen.output.WriteString("fprintf(stderr, \"  Valid range: 0 to %d\\n\", __arr->length - 1); ")
						gen.output.WriteString("ahoy_fatal_exit_at(NULL, 0); } ")
						gen.output.WriteString("((")
						gen.output.WriteString(cType)
						gen.output.WriteString("*)__arr->data[__idx])->")
						gen.output.WriteString(memberName)
						gen.output.WriteString(" = ")
						if gen.slotStoreNeedsDup(valueNode) {
							gen.output.WriteString("strdup(")
							gen.generateNode(valueNode)
							gen.output.WriteString(")")
						} else {
							gen.generateNode(valueNode)
						}
						gen.output.WriteString("; }\n")
					} else {
						gen.output.WriteString("((")
						gen.output.WriteString(cType)
						gen.output.WriteString("*)")
						gen.output.WriteString(arrayName)
						gen.output.WriteString("->data[")
						gen.generateNode(indexNode)
						gen.output.WriteString("])->")
						gen.output.WriteString(memberName)
						gen.output.WriteString(" = ")
						if gen.slotStoreNeedsDup(valueNode) {
							gen.output.WriteString("strdup(")
							gen.generateNode(valueNode)
							gen.output.WriteString(")")
						} else {
							gen.generateNode(valueNode)
						}
						gen.output.WriteString(";\n")
					}
					return
				}
			}
		}

		// For struct field/array/pointer access, direct assignment works
		// But skip assignment to const properties (SCREAMING_SNAKE_CASE)
		if node.Children[0].Type == ahoy.NODE_MEMBER_ACCESS && len(node.Children[0].Children) > 0 {
			memberName := node.Children[0].Value
			// Check if this is a const property (SCREAMING_SNAKE_CASE)
			if isScreamingSnakeCase(memberName) {
				// Skip generating assignment for const properties
				// This effectively makes the assignment a no-op
				return
			}
		}

		// Owned local struct field: the field is a private heap copy from
		// initialization onward (see prepareOwnedStructLocals). Duplicate
		// the new value before freeing the old one, so a self-referential
		// store (`c.text = c.text`) stays safe.
		if node.Children[0].Type == ahoy.NODE_MEMBER_ACCESS &&
			len(node.Children[0].Children) > 0 &&
			node.Children[0].Children[0].Type == ahoy.NODE_IDENTIFIER &&
			gen.ownedStructFieldTracked(node.Children[0].Children[0].Value, node.Children[0].Value) {
			obj := gen.nameExpr(node.Children[0].Children[0].Value)
			field := node.Children[0].Value
			tmp := fmt.Sprintf("__ahoy_field_%d", gen.varCounter)
			gen.varCounter++
			gen.writeIndent()
			gen.output.WriteString("({ char* ")
			gen.output.WriteString(tmp)
			gen.output.WriteString(" = ")
			gen.emitStringCopy(node.Children[1])
			gen.output.WriteString("; if (")
			gen.output.WriteString(obj)
			gen.output.WriteString(".")
			gen.output.WriteString(field)
			gen.output.WriteString(") free(")
			gen.output.WriteString(obj)
			gen.output.WriteString(".")
			gen.output.WriteString(field)
			gen.output.WriteString("); ")
			gen.output.WriteString(obj)
			gen.output.WriteString(".")
			gen.output.WriteString(field)
			gen.output.WriteString(" = ")
			gen.output.WriteString(tmp)
			gen.output.WriteString("; });\n")
			return
		}

		// A duplicated string value keeps its own owner, so the source
		// must keep its scope cleanup; only values stored by reference
		// (containers/structs/unknown) are escape-marked here.
		storeDuplicates := node.Children[1].Type == ahoy.NODE_F_STRING || gen.ownedReadNeedsDup(node.Children[1]) ||
			gen.fieldStoreNeedsDup(node.Children[1])
		if !storeDuplicates {
			gen.markEscapingVariables(node.Children[1])
			// Whole-value struct-field stores retain (see markStoredVariables)
			gen.markStoredVariables(node.Children[1])
			// Transitive stored dependencies (aliases of aliases).
			gen.markValueDeps(node.Children[1])
		}

		gen.generateNode(node.Children[0])
		gen.output.WriteString(" = ")

		// Check if RHS is an f-string - if so, wrap in strdup to avoid use-after-free
		// F-strings use static buffers that get overwritten, so struct fields need ownership.
		// Owned-read elements (pieces of split-built arrays) need the same:
		// the source array frees its piece at scope exit, so the field
		// takes a duplicate. Same C type, so no new type-error class.
		// Bare identifiers and borrowed access reads need it too: the
		// field outlives the store statement, but the source may not
		// (loop-local names, split pieces borrowed from arrays that die,
		// parameters the caller frees). Fresh values (concatenation,
		// string methods, literals) are immortal or static and stay raw.
		if node.Children[1].Type == ahoy.NODE_F_STRING || gen.ownedReadNeedsDup(node.Children[1]) ||
			storeDuplicates {
			gen.output.WriteString("strdup(")
			gen.generateNode(node.Children[1])
			gen.output.WriteString(")")
		} else {
			gen.generateNode(node.Children[1])
		}

		gen.output.WriteString(";\n")
		return
	}

	// Check if variable has been actually declared in C code
	// Check both global and function-local scopes
	inFunction := gen.currentFunction != ""
	_, isDeclaredGlobal := gen.declaredGlobalVars[node.Value]
	_, isDeclaredLocal := gen.declaredFunctionVars[node.Value]
	isDeclared := isDeclaredGlobal || isDeclaredLocal
	isNestedScope := gen.nestedScopeVars[node.Value]
	declIndent := gen.varDeclIndent[node.Value] // indent level where var was declared

	valueNode := node.Children[0]

	// In ahoy, `var: value` always creates a new variable in the current block scope
	// In C, we need to declare variables in each block where they're used

	// Determine if we need to redeclare the variable:
	// 1. Loop local patterns (array/dict access) should redeclare
	// 2. If we're at a different indent level than where the variable was declared,
	//    and we're in a nested block (indent > 2), we need to declare a new block-local variable
	// Exception: if we're inside the same block chain (deeper indent but contiguous),
	//    we should reassign not redeclare - but detecting this is hard, so we just
	//    redeclare when indent differs and we're deep enough
	// A declaration whose value comes out of a container is per-iteration: each
	// pass through the block declares its own C variable. An *assignment* from a
	// container is not: `text = quoted[1]` used to be redeclared too, so the
	// outer variable kept its old value (a shadowing `char* text = ...` inside
	// the if body) and every parsed string came back empty.
	isLoopLocalPattern := node.Type == ahoy.NODE_VARIABLE_DECLARATION &&
		(valueNode.Type == ahoy.NODE_ARRAY_ACCESS || valueNode.Type == ahoy.NODE_DICT_ACCESS)

	needsRedeclare := false

	// If variable was declared in nested scope and current indent is < declaration indent,
	// we've exited that scope and are in a parent block - need to redeclare
	if isNestedScope && gen.indent < declIndent {
		needsRedeclare = true
	}

	// If we're in a deeply nested block (indent > 2) and the indent differs from
	// where the variable was declared, we're likely in a different block structure
	// and should declare a new block-local variable.
	//
	// The indent rule alone emitted a shadowing declaration for an ordinary
	// assignment to an outer variable from inside `loop ... if`: the variable was
	// still in scope, so the C compiler saw a second `int x = ...` and the outer
	// value never changed. nameVisibleInOpenScope answers the question directly,
	// so the indentation guess only applies when it cannot (a name this pass has
	// not seen declared, such as one from a pre-pass).
	if isDeclared && gen.indent > 2 && gen.indent != declIndent && !gen.nameVisibleInOpenScope(node.Value) {
		needsRedeclare = true
	}

	// A declaration in a block that has already ended must be declared again,
	// even when it sits at the same indent as the original: sibling blocks are
	// separate C scopes, so the earlier declaration is not visible here. The
	// indent heuristic below cannot see that, and emitted an assignment to a
	// variable that C could not resolve.
	if node.Type == ahoy.NODE_VARIABLE_DECLARATION && isDeclared && !gen.nameVisibleInOpenScope(node.Value) {
		needsRedeclare = true
	}

	canRedeclare := isLoopLocalPattern || needsRedeclare

	if !isDeclared || canRedeclare {
		gen.markDeclaredInCurrentScope(node.Value)
	}

	if isDeclared && !canRedeclare {
		// `a = a` is a no-op. It must not escape-mark the binding (the only
		// reference would then be skipped at cleanup and leak) or free it
		// before the store (use-after-free).
		if node.Type == ahoy.NODE_ASSIGNMENT && len(node.Children) == 1 &&
			node.Children[0].Type == ahoy.NODE_IDENTIFIER && node.Children[0].Value == node.Value {
			return
		}
		// Just assignment - mark RHS variables as escaping if being assigned to existing var.
		// Narrowed (Phase 3): reads into primitive targets retain nothing,
		// so they must not protect the read roots forever. Only stores
		// into retaining targets (containers/structs/unknown) escape-mark.
		if gen.assignmentTargetCanRetainHeap(node.Value) {
			gen.markEscapingVariables(node.Children[0])
		}
		// Rebinding record: a later escape of this name protects owners
		// transitively. (Fresh RHS shapes are covered by the blanket mark
		// above; alias shapes resolve through this record on escape.)
		gen.valueBindings[node.Value] = node.Children[0]

		// Check if we're reassigning a heap-allocated variable - need to free old value first.
		// This runs at every scope depth including function level: the
		// end-of-function cleanup only frees the latest binding, so without
		// this every overwritten binding leaks. Never free eagerly when the
		// old value may still be referenced: an
		// escaped value (stored, returned, pushed) or a live declaration alias
		// (`y: x`) would dangle. Skipping leaks the old value instead, which
		// is always the safe direction.
		varName := node.Value
		// `a = b` rebinding: the target becomes an alias of b. Freeing the
		// old value must be conditional on it not already being b — a loop
		// re-running this binding would otherwise free b's storage and leave
		// a dangling — and the target must stop owning its binding so scope
		// cleanup does not free b too. Restrict to heap containers and
		// pointer values; strings keep value semantics (they are copied).
		rhsType := gen.inferType(valueNode)
		aliasRebind := gen.currentFunction != "" && valueNode.Type == ahoy.NODE_IDENTIFIER &&
			valueNode.Value != varName &&
			(gen.isHeapAllocatedType(rhsType) || isStringLikeType(rhsType)) &&
			!ahoy.IsFunctionType(rhsType)
		aliasGuard := false
		aliasVarType := ""
		if aliasRebind {
			delete(gen.autoFreedVars, varName)
			aliasVarType = gen.heapVarTypes[varName]
			if aliasVarType == "" {
				aliasVarType = gen.functionVars[varName]
			}
			ct := gen.mapType(aliasVarType)
			aliasGuard = !gen.isStaticVar(varName) && !gen.declaredGlobalVars[varName] && gen.heapAllocatedVars[varName] &&
				!gen.functionParameters[varName] && !gen.escapingVars[varName] &&
				len(gen.aliasEdges[varName]) == 0 && aliasVarType != "" &&
				strings.HasSuffix(ct, "*")
			// The source now has another live alias: reassigning it must not
			// free eagerly or the alias dangles (leak-safe, like `y: x`).
			src := valueNode.Value
			edges := gen.aliasEdges[src]
			if edges == nil {
				edges = make(map[string]int)
				gen.aliasEdges[src] = edges
			}
			edges[varName] = gen.scopeDepth
		}
		// Eager free of the overwritten binding. Computed first, emitted
		// either before RHS evaluation (legacy order) or after it (temp
		// order, see below) — never both.
		eagerCode := ""
		if gen.currentFunction != "" && !aliasRebind && !gen.isStaticVar(varName) && !gen.declaredGlobalVars[varName] && gen.heapAllocatedVars[varName] && !gen.functionParameters[varName] && !gen.escapingVars[varName] && len(gen.aliasEdges[varName]) == 0 && (valueNode.Type != ahoy.NODE_IDENTIFIER || valueNode.Value != varName) {
			// Get the variable type
			varType := gen.heapVarTypes[varName]
			if varType == "" {
				if t, exists := gen.functionVars[varName]; exists {
					varType = t
				}
			}

			// Generate free code before reassignment
			if varType != "" {
				if freeCode := gen.generateFreeCodeForVar(varName, varType); freeCode != "" {
					eagerCode = freeCode
				}
			}
		}
		// Self-referential RHS (`rebuilt = rebuilt + piece`): the eager
		// free must run AFTER RHS evaluation, or it destroys the memory
		// the RHS is about to read (heap-use-after-free). Evaluate into
		// a fresh temp with the old binding still alive, free old, then
		// take over. (Pre-marking era this was masked: self-operands
		// were escape-marked so the eager free was skipped — and leaked.)
		// Switch-expression RHS keeps its marking (not a fresh copy), so
		// it stays on the legacy path.
		reassignTemp := ""
		if eagerCode != "" && valueNode.Type != ahoy.NODE_SWITCH_STATEMENT && gen.rhsMentionsVar(varName, valueNode) {
			if ct := gen.mapType(gen.heapVarTypes[varName]); ct != "" {
				reassignTemp = fmt.Sprintf("__reassign_%d", gen.varCounter)
				gen.varCounter++
				gen.writeIndent()
				gen.output.WriteString(ct)
				gen.output.WriteString(" ")
				gen.output.WriteString(reassignTemp)
				gen.output.WriteString(";\n")
			}
		}
		if eagerCode != "" && reassignTemp == "" {
			gen.writeIndent()
			gen.output.WriteString(eagerCode)
			// Mark as already freed so later cleanups don't free
			// again. Unconditional: a conditional reassignment
			// that aliases (`s = t`) leaves the new binding shared
			// with its owner, so later cleanups must skip it on
			// taken paths; paths that keep the old binding are
			// covered by tracking updates in the branches below.
			gen.autoFreedVars[varName] = true
		}
		// Assignment target below: the temp when reordering, else the var.
		assignTarget := node.Value
		if reassignTemp != "" {
			assignTarget = reassignTemp
		}
		// The old struct value (and its owned fields) is gone; the new
		// value's fields belong to whoever produced it.
		gen.clearOwnedStructVar(varName)

		if valueNode.Type == ahoy.NODE_SWITCH_STATEMENT {
			// Generate switch as expression (assign in each case)
			gen.generateSwitchExpression(valueNode, assignTarget)
		} else if valueNode.Type == ahoy.NODE_F_STRING && gen.currentFunction != "" {
			// Bound f-string: the variable owns its copy. emitStringCopy
			// frees an ephemeral owned temp after copying (see above).
			gen.output.WriteString(assignTarget)
			gen.output.WriteString(" = ")
			gen.emitStringCopy(node.Children[0])
			gen.output.WriteString(";\n")
		} else if gen.charTarget(node.Value) {
			// Storing into a char slot: a 1-character literal becomes 'x'.
			gen.output.WriteString(assignTarget)
			gen.output.WriteString(" = ")
			gen.generateCharSlot(node.Children[0])
			gen.output.WriteString(";\n")
		} else if (valueNode.Type == ahoy.NODE_STRING || valueNode.Type == ahoy.NODE_RAW_STRING) &&
			gen.currentFunction != "" && gen.heapAllocatedVars[varName] {
			// Static literal assigned over an OWNED (tracked) binding: the
			// variable stays owned, so duplicate (the tracking block below
			// keeps scope-exit cleanup armed for taken and not-taken paths
			// alike). Over a borrowed binding the literal stays raw.
			gen.output.WriteString(assignTarget)
			gen.output.WriteString(" = strdup(")
			gen.generateNode(node.Children[0])
			gen.output.WriteString(");\n")
		} else if aliasRebind {
			if aliasGuard {
				oldTmp := fmt.Sprintf("__ahoy_old_%d", gen.varCounter)
				gen.varCounter++
				gen.output.WriteString("{ ")
				gen.output.WriteString(gen.mapType(aliasVarType))
				gen.output.WriteString(" ")
				gen.output.WriteString(oldTmp)
				gen.output.WriteString(" = ")
				gen.output.WriteString(assignTarget)
				gen.output.WriteString("; ")
				gen.output.WriteString(assignTarget)
				gen.output.WriteString(" = ")
				gen.generateNode(node.Children[0])
				gen.output.WriteString("; if (")
				gen.output.WriteString(oldTmp)
				gen.output.WriteString(" && ")
				gen.output.WriteString(oldTmp)
				gen.output.WriteString(" != ")
				gen.output.WriteString(assignTarget)
				gen.output.WriteString(") {")
				gen.output.WriteString(gen.freeCodeForTemp(varName, oldTmp, aliasVarType))
				gen.output.WriteString("} }\n")
			} else {
				gen.output.WriteString(assignTarget)
				gen.output.WriteString(" = ")
				gen.generateNode(node.Children[0])
				gen.output.WriteString(";\n")
			}
		} else {
			gen.output.WriteString(assignTarget)
			gen.output.WriteString(" = ")
			if gen.ownedReadNeedsDup(valueNode) && gen.targetCanHoldString(node.Value) {
				// Owned-read element stored into a variable: duplicate so
				// the store survives the source array's scope exit (the
				// source frees its own piece). Same type, so no new
				// type-error class; contradictory-type stores keep their
				// garbage shape via the target guard.
				gen.output.WriteString("strdup(")
				gen.generateNode(node.Children[0])
				gen.output.WriteString(")")
			} else {
				gen.generateNode(node.Children[0])
			}
			gen.output.WriteString(";\n")
		}
		if reassignTemp != "" {
			// Temp-first order: RHS already evaluated into the temp with
			// the old binding alive. Now release the old binding and take
			// over the temp. Same bookkeeping as the legacy order: later
			// cleanups must skip the freed old binding.
			gen.writeIndent()
			gen.output.WriteString(eagerCode)
			gen.writeIndent()
			gen.output.WriteString(node.Value)
			gen.output.WriteString(" = ")
			gen.output.WriteString(reassignTemp)
			gen.output.WriteString(";\n")
			gen.autoFreedVars[varName] = true
		}

		// Ownership at the boundary: assigning an array literal with string
		// elements makes the variable own them (duplicate every
		// non-ephemeral string element; fresh ephemeral values transfer
		// ownership, no copy), so uniform ownership survives the transition
		// — and every later loop iteration reusing this lexical site. Runs
		// for both already-owning and newly-string variables (the old
		// conditional only handled the former, leaving `arr: []` then
		// `arr = ["x"]` borrowed and crashing or leaking on later stores).
		// The old array (if tracked) was already freed above at
		// reassignment time. Skipped for arena-routed literals.
		if valueNode.Type == ahoy.NODE_ARRAY_LITERAL && gen.currentFunction != "" && !gen.lastArrayLiteralArena {
			hasLitStrings := false
			for _, el := range valueNode.Children {
				if t := gen.inferType(el); t == "string" || t == "char*" {
					hasLitStrings = true
					break
				}
			}
			if hasLitStrings {
				gen.heapArrayOwnsStrings[node.Value] = true
				gen.promoteOwnedStringArrayLiteral(node.Value, valueNode)
			}
		}

		// After reassignment, track the new value if it's also heap-allocated
		if gen.currentFunction != "" {
			valueType := gen.inferType(valueNode)
			if gen.isHeapAllocatedType(valueType) {
				borrowSelect := gen.selectHasHeapAlias(valueNode)
				borrowCall := valueNode.Type == ahoy.NODE_CALL && gen.callAliasKind(valueNode.Value).isAlias
				if (valueNode.Type == ahoy.NODE_CALL && !borrowCall) || (valueNode.Type != ahoy.NODE_IDENTIFIER &&
					valueNode.Type != ahoy.NODE_MEMBER_ACCESS && valueNode.Type != ahoy.NODE_ARRAY_ACCESS &&
					valueNode.Type != ahoy.NODE_DICT_ACCESS && valueNode.Type != ahoy.NODE_OBJECT_ACCESS &&
					!borrowSelect) {
					// Without a heap declaration entry (literal/static-
					// initialized locals, globals) there is no known safe
					// scope: skip registration (leak, sound). Registering
					// at the current inner depth would free memory the
					// variable's scope outlives (its owner, or a later
					// read) — and a branch-conditional registration paired
					// with an unconditional eager-free would free a value
					// the branch never ran for (the editor scene-path
					// crash). Single-pass codegen cannot prove dominance,
					// so only straight-line-dominated heap declarations
					// schedule here.
					if _, hasDecl := gen.heapVarScopes[varName]; hasDecl {
						// Clear the autoFreed flag since we have a new allocation
						delete(gen.autoFreedVars, varName)
						// Schedule cleanup at the scope where the variable was
						// declared, never the current inner scope: a variable
						// assigned inside a nested block outlives that block, so
						// freeing at the block exit leaves a dangling reference
						// behind (heap use-after-free on the next use).
						targetDepth := gen.scopeDepth
						if declDepth, ok := gen.heapVarScopes[varName]; ok && declDepth < targetDepth {
							targetDepth = declDepth
						}
						gen.heapVarScopes[varName] = targetDepth
						gen.heapVarTypes[varName] = valueType
						// Element ownership follows the new value: split owns
						// pieces, everything else defaults to borrowed.
						gen.setArrayStringOwnership(varName, valueNode)
						// Add to the declaration scope's allocations if in nested scope
						if targetDepth > 0 {
							gen.appendScopeAllocation(targetDepth, varName)
						}
					}
				} else if valueNode.Type == ahoy.NODE_MEMBER_ACCESS || valueNode.Type == ahoy.NODE_ARRAY_ACCESS ||
					valueNode.Type == ahoy.NODE_DICT_ACCESS || valueNode.Type == ahoy.NODE_OBJECT_ACCESS ||
					borrowSelect || borrowCall {
					// Borrowing a container's storage (or aliasing a select
					// branch): stop tracking, or scope exit would free memory
					// owned elsewhere. (Stale allocation entries are skipped
					// once the type is gone.)
					delete(gen.heapAllocatedVars, varName)
					delete(gen.heapVarTypes, varName)
					delete(gen.heapVarScopes, varName)
					delete(gen.heapArrayOwnsStrings, varName)
				} else if valueNode.Type == ahoy.NODE_IDENTIFIER && !isStringLikeType(valueType) {
					// `a = b`: who frees the binding after the rebind?
					// - arrays/dicts: their shell is freed by the source's
					//   cleanup even when escape-marked (container policy), so
					//   the target must not free it too.
					// - other pointers (buffers, struct pointers): the source
					//   was escape-marked above and will not free it, so the
					//   target takes ownership.
					// - parameter/static sources are borrows: never free.
					// (Keep heapVarScopes so a later fresh assignment re-arms
					// cleanup.)
					containerRHS := strings.HasPrefix(valueType, "array") || valueType == "AhoyArray*" ||
						strings.HasPrefix(valueType, "dict") || valueType == "HashMap*" ||
						gen.soaStructs[strings.TrimPrefix(strings.TrimSpace(valueType), "struct:")]
					srcOwned := gen.heapAllocatedVars[valueNode.Value] && !gen.functionParameters[valueNode.Value]
					if containerRHS || !srcOwned {
						delete(gen.heapAllocatedVars, varName)
						delete(gen.heapVarTypes, varName)
						delete(gen.heapArrayOwnsStrings, varName)
					} else {
						// The old binding was released by the guarded free;
						// the new one must be freed by scope cleanup.
						delete(gen.autoFreedVars, varName)
					}
				}
			} else if valueNode.Type == ahoy.NODE_IDENTIFIER && isStringLikeType(valueType) {
				// `s = t` aliases t's heap string (assignments do not copy).
				// A tracked local source was escape-marked above and will not
				// free it, so s takes ownership; a parameter/static/arena
				// source is a borrow and s must not free it. Keep the
				// declaration scope when already tracked; a never-tracked
				// target stays untracked (leak-safe) rather than freeing at
				// the wrong scope.
				srcOwned := gen.heapAllocatedVars[valueNode.Value] &&
					!gen.functionParameters[valueNode.Value] &&
					gen.varAllocClass[valueNode.Value] != AllocArena
				if srcOwned {
					if _, tracked := gen.heapVarScopes[varName]; tracked {
						delete(gen.autoFreedVars, varName)
						gen.heapAllocatedVars[varName] = true
						gen.heapVarTypes[varName] = "string"
					}
				} else {
					delete(gen.heapAllocatedVars, varName)
					delete(gen.heapVarTypes, varName)
					delete(gen.heapArrayOwnsStrings, varName)
				}
			} else if !gen.declaredGlobalVars[varName] && (gen.valueAllocatesString(valueNode) || valueNode.Type == ahoy.NODE_F_STRING || gen.ownedReadNeedsDup(valueNode) || gen.isOwnedStringReturningCall(valueNode)) {
				// Fresh string assigned (concatenation, sprintf, methods,
				// user-function string returns per the v1 return contract —
				// or a bound f-string, duplicated at emission above — or an
				// owned-read duplicate, strdup'd above): track it unless the variable is
				// explicitly a non-string type (a type error reported
				// elsewhere; don't compound it with a bad free).
				// The old value (if tracked) was already freed above at
				// reassignment time (lines 3959-3978); here we take over
				// the new allocation so scope exit frees the latest binding.
				// NOTE: the deletes that used to sit at the end of this
				// branch were a leak: they untracked every fresh
				// reassignment, so neither the eager free above nor scope
				// exit ever saw the overwritten bindings again.
				if oldType, ok := gen.heapVarTypes[varName]; !ok || isStringLikeType(oldType) ||
					oldType == "" || oldType == "unknown" || oldType == "any" || oldType == "generic" {
					delete(gen.autoFreedVars, varName)
					_, wasTracked := gen.heapVarScopes[varName]
					// Schedule cleanup at the scope where the variable was
					// declared, never the current inner scope: a variable
					// assigned inside a nested block outlives that block, so
					// freeing at the block exit leaves a dangling reference
					// (heap use-after-free on the next use). For string vars
					// first assigned fresh here (e.g. `s: string = "x"` then
					// `s = "a"+"b"` in a loop), there is no heapVarScopes
					// entry yet — resolve the lexical declaration depth from
					// scopeDeclared instead of defaulting to the inner depth.
					targetDepth := gen.scopeDepth
					if declDepth, ok := gen.heapVarScopes[varName]; ok && declDepth < targetDepth {
						targetDepth = declDepth
					} else if _, ok := gen.heapVarScopes[varName]; !ok {
						if dd := gen.lexicalDeclDepth(varName); dd >= 0 && dd < targetDepth {
							targetDepth = dd
						} else if gen.declaredFunctionVars[varName] {
							targetDepth = 0
						}
					}
					if !wasTracked && gen.scopeDepth != targetDepth {
						// Conditional fresh assignment over a borrowed binding
						// (e.g. tree_panel `label: string = cur.name` then
						// `label = ...concat...` inside an `if`): the not-taken
						// path still holds borrowed storage, so registering an
						// unconditional scope-exit free would free non-heap
						// memory (heap-use-after-free / double-free). Skip
						// registration: the taken path leaks one bounded value
						// instead, which is always the safe direction.
						// Tracked vars are safe to re-register (the eager free
						// above already released the old owned binding), as are
						// straight-line same-depth assignments (they dominate
						// the scope exit, so the binding is always fresh after).
					} else {
						// If the var was previously scheduled at a different
						// (deeper) depth, drop that entry: one entry frees the
						// latest binding exactly once. A stale inner entry would
						// free the value at block exit while the outer binding
						// still reads it (use-after-free).
						for d, list := range gen.scopeAllocations {
							if d == targetDepth {
								continue
							}
							kept := list[:0]
							for _, n := range list {
								if n != varName {
									kept = append(kept, n)
								}
							}
							gen.scopeAllocations[d] = kept
						}
						gen.heapAllocatedVars[varName] = true
						gen.heapVarScopes[varName] = targetDepth
						gen.heapVarTypes[varName] = "string"
						if targetDepth > 0 {
							gen.appendScopeAllocation(targetDepth, varName)
						}
						// Bound f-strings are always emitted as strdup(...) (Owned)
						// at both declaration and reassignment sites, so the class
						// must be Owned to match. (Setting AllocArena here while
						// emitting strdup leaks: scope exit skips Arena frees.)
						// Stamped only when the binding is actually registered:
						// an unregistered (borrowed-possible) var must keep its
						// prior class so return promotion still duplicates it.
						if valueNode.Type == ahoy.NODE_F_STRING {
							gen.varAllocClass[varName] = AllocOwned
						}
					}
				}
			} else if valueNode.Type == ahoy.NODE_STRING || valueNode.Type == ahoy.NODE_RAW_STRING {
				if _, wasTracked := gen.heapVarScopes[varName]; wasTracked {
					// Owned binding replaced by a literal: the emission above
					// duplicated it, so the new binding is owned too — keep
					// tracking (and the declaration depth) so scope exit frees
					// correctly on taken AND not-taken paths alike, and drop
					// the eager-free mark (the old value was already released
					// on taken paths; the not-taken paths still hold it).
					gen.heapVarTypes[varName] = "string"
					gen.varAllocClass[varName] = AllocOwned
					delete(gen.autoFreedVars, varName)
				} else {
					// Borrowed/static binding stays that way: ensure untracked,
					// or scope exit would free non-heap memory. (Stale
					// allocation entries are skipped once the type is gone.)
					// The old heap value (if any) was already freed above.
					delete(gen.heapAllocatedVars, varName)
					delete(gen.heapVarTypes, varName)
					delete(gen.heapVarScopes, varName)
				}
			}
		}
	} else {
		// Type inference and declaration
		valueNode := node.Children[0]

		// Function-local `static x: T = v` persists across calls (exe-dir
		// cache, fs-listing cache, shader registries). Emit C `static` and
		// never auto-free it; reassignments leak soundly (see above).
		//
		// Heap initializers (array/dict/object literals, f-strings, calls)
		// are not C constant expressions, so a static initializer cannot be
		// emitted inline. Those get a guarded init-once assignment instead:
		//
		//   static AhoyArray* xs;
		//   static int xs__ahoy_static_ready = 0;
		//   if (!xs__ahoy_static_ready) { xs__ahoy_static_ready = 1; xs = ...; }
		//
		// This is what lets Ahoy keep persistent registries/indexes/caches
		// without a C header.
		staticGuarded := false
		if node.IsStatic {
			if gen.currentFunction == "" {
				// Global `static` is redundant (globals already persist);
				// accept it and emit plain storage.
			} else {
				gen.markStaticVar(node.Value)
				gen.escapingVars[node.Value] = true
				staticGuarded = staticInitNeedsGuard(valueNode)
				if !staticGuarded {
					gen.output.WriteString("static ")
				}
			}
		}

		// Check if we have an explicit type annotation
		explicitType := node.DataType

		// Special handling for object literals - they define their own type inline
		if valueNode.Type == ahoy.NODE_OBJECT_LITERAL {
			// Record for transitive escape protection (struct-held
			// closures/aliases resolve through this on escape).
			gen.valueBindings[node.Value] = valueNode
			// Check if this is a typed struct literal (e.g., Color{...})
			if valueNode.Value != "" {
				// Use mapType to get the correct C type name
				structName := gen.mapType(valueNode.Value)
				gen.output.WriteString(structName)
				gen.output.WriteString(" ")
				gen.output.WriteString(node.Value)
				gen.output.WriteString(" = ")
				ownedFields := gen.ownedStructDecls[node.Value]
				// Literal-present owned string fields: `c: Card{text: f".."}`
				// with no later `c.text = ...` never entered ownedStructDecls
				// (that pre-pass only scans stores), so the field was never
				// duplicated nor freed. Union in any string field initialized
				// with a fresh/owned value here.
				for _, prop := range valueNode.Children {
					if prop == nil || prop.Type != ahoy.NODE_OBJECT_PROPERTY || len(prop.Children) == 0 {
						continue
					}
					if !gen.structFieldIsString(valueNode.Value, prop.Value) {
						continue
					}
					rv := prop.Children[0]
					if gen.valueAllocatesString(rv) || rv.Type == ahoy.NODE_F_STRING || gen.ownedReadNeedsDup(rv) || gen.isOwnedStringReturningCall(rv) {
						if ownedFields == nil {
							ownedFields = make(map[string]bool)
						}
						ownedFields[prop.Value] = true
					}
				}
				if ownedFields != nil {
					gen.pendingOwnedLiteralFields = ownedFields
				}
				gen.generateNode(valueNode)
				gen.pendingOwnedLiteralFields = nil
				gen.output.WriteString(";\n")
				if ownedFields != nil {
					gen.registerOwnedStructVar(node.Value, valueNode.Value, ownedFields)
				}

				// Track variable in appropriate scope
				if gen.currentFunction != "" && gen.functionVars != nil {
					gen.functionVars[node.Value] = valueNode.Value
				} else {
					gen.variables[node.Value] = valueNode.Value
				}
				// Mark as declared
				if inFunction {
					gen.declaredFunctionVars[node.Value] = true
				} else {
					gen.declaredGlobalVars[node.Value] = true
				}
			} else {
				// Anonymous struct - create a named struct for it
				anonStructName := fmt.Sprintf("__anon_struct_%s", node.Value)

				// Generate typedef struct
				gen.funcDecls.WriteString("typedef struct {\n")

				// Track struct fields
				structInfo := &StructInfo{
					Name:   anonStructName,
					Fields: make([]StructField, 0),
				}

				for _, prop := range valueNode.Children {
					if prop.Type == ahoy.NODE_OBJECT_PROPERTY {
						propType := gen.inferType(prop.Children[0])
						cType := gen.mapType(propType)
						gen.funcDecls.WriteString("    ")
						gen.funcDecls.WriteString(cType)
						gen.funcDecls.WriteString(" ")
						gen.funcDecls.WriteString(prop.Value)
						gen.funcDecls.WriteString(";\n")

						structInfo.Fields = append(structInfo.Fields, StructField{
							Name: prop.Value,
							Type: cType,
						})
					}
				}
				gen.funcDecls.WriteString("} ")
				gen.funcDecls.WriteString(anonStructName)
				gen.funcDecls.WriteString(";\n\n")
				gen.structs[anonStructName] = structInfo

				// Generate variable declaration
				gen.output.WriteString(anonStructName)
				gen.output.WriteString(" ")
				gen.output.WriteString(node.Value)
				gen.output.WriteString(" = ")
				gen.generateNode(valueNode)
				gen.output.WriteString(";\n")

				// Track variable in appropriate scope
				if gen.currentFunction != "" && gen.functionVars != nil {
					gen.functionVars[node.Value] = anonStructName
				} else {
					gen.variables[node.Value] = anonStructName
				}
				// Mark as declared
				if inFunction {
					gen.declaredFunctionVars[node.Value] = true
				} else {
					gen.declaredGlobalVars[node.Value] = true
				}
			}
		} else {
			varType := gen.inferType(valueNode)

			// Use explicit type if provided, otherwise infer
			if explicitType != "" {
				varType = explicitType
			}

			// Track variable in appropriate scope
			if gen.currentFunction != "" && gen.functionVars != nil {
				// Inside a function - use function scope
				gen.functionVars[node.Value] = varType
				// Mark as nested scope if indent > 1 (inside loops/ifs)
				// and track the indent level where this variable was declared
				if gen.indent > 1 {
					gen.nestedScopeVars[node.Value] = true
					gen.varDeclIndent[node.Value] = gen.indent
				}
			} else {
				// Global scope
				gen.variables[node.Value] = varType
			}
			// Mark as declared
			if gen.currentFunction != "" {
				gen.declaredFunctionVars[node.Value] = true
			} else {
				gen.declaredGlobalVars[node.Value] = true
			}

			// If this is an array literal with typed annotation, track the element type
			if valueNode.Type == ahoy.NODE_ARRAY_LITERAL {
				if explicitType != "" && strings.HasPrefix(explicitType, "array[") {
					// Extract element type from array[type]
					elemType := strings.TrimSuffix(strings.TrimPrefix(explicitType, "array["), "]")
					gen.arrayElementTypes[node.Value] = elemType
					// Set context for array literal generation
					gen.currentTypeContext = explicitType

					// For 2D arrays (array[array[type]]), also extract inner element type
					if strings.HasPrefix(elemType, "array[") {
						nestedElemType := strings.TrimSuffix(strings.TrimPrefix(elemType, "array["), "]")
						gen.array2DElementTypes[node.Value] = nestedElemType
					}
				} else if len(valueNode.Children) > 0 {
					elemType := gen.inferType(valueNode.Children[0])
					gen.arrayElementTypes[node.Value] = elemType

					// For 2D arrays: if the first element is an array variable, track its element type
					firstChild := valueNode.Children[0]
					if firstChild.Type == ahoy.NODE_IDENTIFIER {
						if nestedElemType, exists := gen.arrayElementTypes[firstChild.Value]; exists {
							gen.array2DElementTypes[node.Value] = nestedElemType
						}
					}
				}
			}

			// For any variable with array type (from inference or explicit type), track element type
			// This handles cases like: new_texts: execute_combat_phase|...| where return type is array[FloatingText]
			// Last write wins (matching functionVars): an earlier same-named
			// array must not shadow the current declaration's type.
			if strings.HasPrefix(varType, "array[") && strings.HasSuffix(varType, "]") {
				elemType := strings.TrimSuffix(strings.TrimPrefix(varType, "array["), "]")
				gen.arrayElementTypes[node.Value] = elemType

				// For 2D arrays (array[array[type]]), also extract inner element type
				if strings.HasPrefix(elemType, "array[") {
					nestedElemType := strings.TrimSuffix(strings.TrimPrefix(elemType, "array["), "]")
					gen.array2DElementTypes[node.Value] = nestedElemType
				}
			}

			cType := gen.mapType(varType)

			if staticGuarded {
				gen.emitGuardedStaticDeclaration(node, cType, valueNode)
			} else if valueNode.Type == ahoy.NODE_SWITCH_STATEMENT {
				// Generate switch as expression (assign in each case)
				gen.output.WriteString(cType)
				gen.output.WriteString(" ")
				gen.output.WriteString(node.Value)
				gen.output.WriteString(";\n")
				gen.generateSwitchExpression(valueNode, node.Value)
			} else if gen.emitStructPoppedValue(node.Value, varType, valueNode) {
				// Struct `pop()`: copy the element out of its heap shell and
				// release the shell, so the variable owns the payload fields.
			} else if valueNode.Type == ahoy.NODE_F_STRING && gen.currentFunction != "" {
				// Bound f-string: the variable owns its copy (tracked as a
				// fresh string below). emitStringCopy frees an ephemeral
				// owned temp after copying, so owned helpers
				// (ahoy_owned_sprintf in return/retaining/foreign contexts)
				// do not leak the temporary.
				gen.output.WriteString(cType)
				gen.output.WriteString(" ")
				gen.output.WriteString(node.Value)
				gen.output.WriteString(" = ")
				gen.emitStringCopy(valueNode)
				gen.output.WriteString(";\n")
			} else if gen.ownedReadNeedsDup(valueNode) && gen.currentFunction != "" &&
				gen.targetCanHoldString(node.Value) &&
				(isStringLikeType(varType) || varType == "" || varType == "unknown" || varType == "any" || varType == "generic") {
				// Bound owned-read element: duplicate the piece so the
				// variable owns its copy (tracked as a fresh string below).
				// The source array frees its own piece at scope exit.
				gen.output.WriteString(cType)
				gen.output.WriteString(" ")
				gen.output.WriteString(node.Value)
				gen.output.WriteString(" = strdup(")
				gen.generateNode(valueNode)
				gen.output.WriteString(");\n")
			} else if varType == "char" {
				// A 1-character literal becomes a C char literal; a char
				// value (variable, call, index) emits as-is.
				gen.output.WriteString(cType)
				gen.output.WriteString(" ")
				gen.output.WriteString(node.Value)
				gen.output.WriteString(" = ")
				gen.generateCharSlot(valueNode)
				gen.output.WriteString(";\n")
			} else if gen.currentFunction != "" &&
				(valueNode.Type == ahoy.NODE_STRING || valueNode.Type == ahoy.NODE_RAW_STRING) &&
				(isStringLikeType(varType) || varType == "" || varType == "unknown" || varType == "any" || varType == "generic") {
				// Scalar string literal declaration: duplicate so the variable
				// owns its copy. A raw `"lit"` pointer is static — freeing it
				// at scope exit (or in the reassignment eager-free) would be
				// an invalid free, and NOT tracking it leaks every later
				// fresh reassignment (the eager free only fires for tracked
				// vars, and single-pass codegen cannot retroactively add it
				// for loop bodies). One strdup per declaration is bounded and
				// keeps every reassignment path sound. Tracked below.
				gen.output.WriteString(cType)
				gen.output.WriteString(" ")
				gen.output.WriteString(node.Value)
				gen.output.WriteString(" = strdup(")
				gen.generateNode(valueNode)
				gen.output.WriteString(");\n")
			} else {
				gen.output.WriteString(cType)
				gen.output.WriteString(" ")
				gen.output.WriteString(node.Value)
				gen.output.WriteString(" = ")
				gen.generateNode(valueNode)
				gen.output.WriteString(";\n")
			}

			// A sum value built by one of its constructors owns the string
			// payload fields the constructor duplicated. Register them for
			// scope-exit cleanup; a plain copy (`n: Msg = m`) must not be
			// registered here (it shares the source's strings).
			baseType := strings.TrimPrefix(strings.TrimSpace(varType), "struct:")
			if gen.sumStructs[baseType] && valueNode.Type == ahoy.NODE_METHOD_CALL &&
				len(valueNode.Children) > 0 && valueNode.Children[0] != nil &&
				valueNode.Children[0].Type == ahoy.NODE_IDENTIFIER &&
				valueNode.Children[0].Value == baseType {
				if info := gen.structs[baseType]; info != nil && gen.currentFunction != "" {
					owned := make(map[string]bool)
					for _, f := range info.Fields {
						if isStringLikeType(f.AhoyType) || isStringLikeType(f.Type) {
							owned[f.Name] = true
						}
					}
					if len(owned) > 0 {
						gen.registerOwnedStructVar(node.Value, baseType, owned)
					}
				}
			}

			// Track if this variable came from dict access
			if valueNode.Type == ahoy.NODE_DICT_ACCESS {
				gen.dictSourcedVars[node.Value] = valueNode.Value // dict name
				if len(valueNode.Children) > 0 && valueNode.Children[0].Type == ahoy.NODE_STRING {
					gen.dictSourcedKeys[node.Value] = valueNode.Children[0].Value // key
				}
			}

			// Track heap-allocated variables in function scope at any scope level
			// Variables will be freed when their scope exits
			// Only track if the value is actually allocating new memory, not just aliasing
			if gen.currentFunction != "" && gen.isHeapAllocatedType(varType) {
				// Check if valueNode is creating new memory (literal or function call) vs just aliasing (identifier)
				if valueNode.Type == ahoy.NODE_CALL {
					// Function call that returns heap-allocated type - track it,
					// unless the callee aliases (passthrough/getter): the
					// result shares storage with an argument or immortal, so
					// freeing it here would corrupt its owner. Escape sites
					// protect alias arguments transitively instead.
					alias := gen.callAliasKind(valueNode.Value).isAlias
					// String-returning callees promote their result to an
					// Owned copy (v1 return contract), so the caller owns it
					// and must free it at scope exit even when the callee
					// reads borrowed storage internally.
					if rt, ok := gen.functionReturnTypes[valueNode.Value]; ok && len(rt) == 1 && isStringLikeType(rt[0]) {
						alias = false
					}
					if !alias {
						gen.registerHeapAllocation(node.Value, varType)
						// Callee-propagated piece ownership (see
						// generateReturnStatement): the caller's array
						// takes over the returned pieces by reference.
						if gen.funcReturnsOwnedStrings[valueNode.Value] || valueNode.Value == "fs_list" {
							gen.heapArrayOwnsStrings[node.Value] = true
						}
					}
				} else if valueNode.Type != ahoy.NODE_IDENTIFIER &&
					valueNode.Type != ahoy.NODE_MEMBER_ACCESS && valueNode.Type != ahoy.NODE_ARRAY_ACCESS &&
					valueNode.Type != ahoy.NODE_DICT_ACCESS && valueNode.Type != ahoy.NODE_OBJECT_ACCESS &&
					!gen.selectHasHeapAlias(valueNode) {
					// Literal (array, dict, object) - track it. Accesses borrow
					// their container's storage (no copy), so they alias and
					// must never be freed: freeing one corrupts its owner.
					// Selects/switches that may alias a branch likewise own
					// nothing (the branch owner frees); all-fresh ones own
					// their selected temp and are tracked.
					gen.registerHeapAllocation(node.Value, varType)
					// Element ownership: split results own heap pieces;
					// literals/calls default to borrowed (leak-safe).
					gen.setArrayStringOwnership(node.Value, valueNode)
				}
			}
			// Own array-literal string elements by construction: duplicate
			// every non-ephemeral string element now (fresh ephemeral values
			// transfer ownership, no copy), so every AHOY_TYPE_STRING slot
			// is heap-owned from birth. Must run AFTER setArrayStringOwnership
			// above (which resets ownership to borrowed for plain literals).
			// Scope exit deep-frees, element stores can free the old slot,
			// and push promotion becomes a no-op for these arrays. Without
			// this, literal statics are freed as heap (crash) or never freed
			// (leak). Skipped for arena-routed literals (rewind reclaims).
			if gen.currentFunction != "" && valueNode.Type == ahoy.NODE_ARRAY_LITERAL && !gen.lastArrayLiteralArena && !node.IsStatic {
				hasStrings := false
				for _, el := range valueNode.Children {
					if t := gen.inferType(el); t == "string" || t == "char*" {
						hasStrings = true
						break
					}
				}
				if hasStrings {
					gen.heapArrayOwnsStrings[node.Value] = true
					gen.promoteOwnedStringArrayLiteral(node.Value, valueNode)
				}
			}
			// Strings need allocation-site precision: aliases and borrowed
			// accesses are static or shared and must never be freed; fresh
			// values (concatenation, sprintf, fresh-returning methods,
			// user-function string returns) are tracked. Owned-read
			// duplicates (strdup'd pieces, emitted above) are fresh owned
			// values too. Scalar string literals are emitted as strdup(...)
			// above, so they are owned and tracked as well. The type guard
			// keeps explicitly non-string declarations out even if the
			// value allocates.
			if gen.currentFunction != "" && (gen.valueAllocatesString(valueNode) || valueNode.Type == ahoy.NODE_F_STRING || gen.ownedReadNeedsDup(valueNode) ||
				valueNode.Type == ahoy.NODE_STRING || valueNode.Type == ahoy.NODE_RAW_STRING) &&
				(isStringLikeType(varType) || varType == "" || varType == "unknown" || varType == "any" || varType == "generic") {
				gen.registerHeapAllocation(node.Value, "string")
			}
			// Job results are Owned (phase 6): track a string-typed result
			// so the caller frees it at scope exit instead of leaking.
			if gen.currentFunction != "" && valueNode.Type == ahoy.NODE_METHOD_CALL &&
				(valueNode.Value == "wait" || valueNode.Value == "result") &&
				isStringLikeType(varType) {
				gen.registerHeapAllocation(node.Value, "string")
			}

			// Declaration-alias tracking for the reassign path below: `y: x`
			// shares x's storage, so reassigning x while y is live must not
			// free eagerly. Edges are pruned when the alias's scope exits.
			if gen.currentFunction != "" && valueNode.Type == ahoy.NODE_IDENTIFIER && gen.heapAllocatedVars[valueNode.Value] {
				edges := gen.aliasEdges[valueNode.Value]
				if edges == nil {
					edges = make(map[string]int)
					gen.aliasEdges[valueNode.Value] = edges
				}
				edges[node.Value] = gen.scopeDepth
			}

			// Closure tracking for the escape path: `f: (x): ... + y`
			// binds a value whose environment borrows y. If f later escapes
			// (returned, stored, pushed, submitted), y must survive it.
			// Aliases propagate (`g: f` carries f's captures).
			if valueNode.Type == ahoy.NODE_LAMBDA {
				gen.lambdaValues[node.Value] = valueNode
			} else if valueNode.Type == ahoy.NODE_IDENTIFIER {
				if src, ok := gen.lambdaValues[valueNode.Value]; ok {
					gen.lambdaValues[node.Value] = src
				}
			}
			// Value bindings for transitive escape protection: every bound
			// RHS is recorded so a later escape of this name can protect
			// its ultimate owners (aliases of aliases, select branches).
			gen.valueBindings[node.Value] = valueNode

			// struct:soa locals own their column buffers. Register only
			// fresh containers (Type.new() / Type{}); a copy (`b2: b`)
			// shares pointers and must not be freed twice. Escape marking
			// (return, call argument, field store) suppresses cleanup.
			if gen.currentFunction != "" {
				base := strings.TrimPrefix(strings.TrimSpace(varType), "struct:")
				if gen.soaStructs[base] && gen.soaFreshValue(base, valueNode) {
					gen.registerHeapAllocation(node.Value, base)
				}
			}

			// Clear type context after generation
			gen.currentTypeContext = ""
		}
	}
}

// generateTestCondition emits a boolean-test expression. Bool-typed calls
// in test position go through a bool temporary: some C compilers misread
// an indirect external _Bool call tested directly (high garbage bits), so
// `if fn()` could read true while `t: fn() then if t` reads correctly.
// The 1-byte store+reload of the temporary narrows to the true low byte.
// Only bool-typed calls are rewritten (an int condition like `if f()` keeps
// full-width truthiness); `not`/`and`/`or` recurse so each tested call is
// still evaluated lazily in place, preserving short-circuit behavior.
// Anything else (comparisons, arithmetic, identifiers) emits unchanged.
func (gen *CodeGenerator) generateTestCondition(node *ahoy.ASTNode) {
	if node == nil {
		return
	}
	if (node.Type == ahoy.NODE_CALL || node.Type == ahoy.NODE_METHOD_CALL) && gen.inferType(node) == "bool" {
		tmp := fmt.Sprintf("__tcc_cond_%d", gen.varCounter)
		gen.varCounter++
		gen.output.WriteString("({ bool " + tmp + " = ")
		gen.generateNode(node)
		gen.output.WriteString("; " + tmp + "; })")
		return
	}
	if node.Type == ahoy.NODE_UNARY_OP && node.Value == "not" && len(node.Children) == 1 {
		gen.output.WriteString("(!")
		gen.generateTestCondition(node.Children[0])
		gen.output.WriteString(")")
		return
	}
	if node.Type == ahoy.NODE_BINARY_OP && len(node.Children) == 2 && (node.Value == "and" || node.Value == "or") {
		op := " && "
		if node.Value == "or" {
			op = " || "
		}
		gen.output.WriteString("(")
		gen.generateTestCondition(node.Children[0])
		gen.output.WriteString(op)
		gen.generateTestCondition(node.Children[1])
		gen.output.WriteString(")")
		return
	}
	gen.generateNode(node)
}

func (gen *CodeGenerator) generateIfStatement(node *ahoy.ASTNode) {
	gen.writeIndent()
	gen.output.WriteString("if (")
	gen.generateTestCondition(node.Children[0])
	gen.output.WriteString(") {\n")

	gen.indent++
	gen.enterScope()
	gen.generateNodeInternal(node.Children[1], false)
	cleanup := gen.exitScope()
	if cleanup != "" {
		gen.output.WriteString(cleanup)
	}
	gen.indent--

	gen.writeIndent()
	gen.output.WriteString("}")

	// Handle elseif and else
	i := 2
	for i < len(node.Children) {
		// Check if this is an else (no condition)
		if i == len(node.Children)-1 {
			// Last child is else body
			gen.output.WriteString(" else {\n")
			gen.indent++
			gen.enterScope()
			gen.generateNodeInternal(node.Children[i], false)
			cleanup := gen.exitScope()
			if cleanup != "" {
				gen.output.WriteString(cleanup)
			}
			gen.indent--
			gen.writeIndent()
			gen.output.WriteString("}")
			break
		} else {
			// Elseif: condition and body pair
			gen.output.WriteString(" else if (")
			gen.generateTestCondition(node.Children[i])
			gen.output.WriteString(") {\n")
			gen.indent++
			gen.enterScope()
			gen.generateNodeInternal(node.Children[i+1], false)
			cleanup := gen.exitScope()
			if cleanup != "" {
				gen.output.WriteString(cleanup)
			}
			gen.indent--
			gen.writeIndent()
			gen.output.WriteString("}")
			i += 2
		}
	}

	gen.output.WriteString("\n")
}

// generateSwitchExpression generates a switch that assigns to a variable (expression context)
func (gen *CodeGenerator) generateSwitchExpression(node *ahoy.ASTNode, targetVar string) {
	switchExpr := node.Children[0]
	switchExprType := gen.inferType(switchExpr)

	// Check if this is a string switch - need to use if-else with strcmp
	if switchExprType == "char*" || switchExprType == "string" {
		gen.generateStringSwitchExpression(node, targetVar)
		return
	}

	// A C switch can only test equality, so any range case turns the whole
	// switch into an if/else chain (see generateRangeSwitchExpression).
	if switchHasRange(node) {
		gen.generateRangeSwitchExpression(node, targetVar)
		return
	}

	// Generate normal switch with assignments in each case
	gen.writeIndent()
	gen.output.WriteString("switch (")
	gen.generateNode(switchExpr)
	gen.output.WriteString(") {\n")

	// Generate cases
	for i := 1; i < len(node.Children); i++ {
		caseNode := node.Children[i]
		if caseNode.Type == ahoy.NODE_SWITCH_CASE {
			caseValue := caseNode.Children[0]
			caseBody := caseNode.Children[1]

			// Check if it's a list of cases
			if caseValue.Type == ahoy.NODE_SWITCH_CASE_LIST {
				// Multiple cases
				for _, val := range caseValue.Children {
					gen.indent++
					gen.writeIndent()
					gen.output.WriteString("case ")
					// Resolve constants/dot-enums like statement switches
					gen.generateSwitchCaseValue(val, switchExprType)
					gen.output.WriteString(":\n")
					gen.indent--
				}
				// Case bodies get braces: a C label may only precede a statement,
				// and the braces scope heap locals declared in the body (see
				// generateSwitchCaseAssignment).
				gen.indent++
				gen.writeIndent()
				gen.output.WriteString("{\n")
				gen.indent++
				gen.generateSwitchCaseAssignment(caseBody, targetVar)
				gen.writeIndent()
				gen.output.WriteString("break;\n")
				gen.indent--
				gen.writeIndent()
				gen.output.WriteString("}\n")
				gen.indent--
			} else {
				// Single case or default
				gen.indent++
				gen.writeIndent()

				if caseValue.Type == ahoy.NODE_IDENTIFIER && caseValue.Value == "_" {
					gen.output.WriteString("default: {\n")
				} else {
					gen.output.WriteString("case ")
					// Resolve constants/dot-enums like statement switches
					gen.generateSwitchCaseValue(caseValue, switchExprType)
					gen.output.WriteString(": {\n")
				}

				gen.indent++
				gen.generateSwitchCaseAssignment(caseBody, targetVar)
				gen.writeIndent()
				gen.output.WriteString("break;\n")
				gen.indent--
				gen.writeIndent()
				gen.output.WriteString("}\n")
				gen.indent--
			}
		}
	}

	gen.writeIndent()
	gen.output.WriteString("}\n")
}

// switchHasRange reports whether any case of a switch is a range case
// (`on 1 to 5:`). C switch labels can only test equality, so a switch with
// ranges must be generated as an if/else chain instead.
func switchHasRange(node *ahoy.ASTNode) bool {
	for i := 1; i < len(node.Children); i++ {
		caseNode := node.Children[i]
		if caseNode.Type == ahoy.NODE_SWITCH_CASE && len(caseNode.Children) > 0 &&
			caseNode.Children[0].Type == ahoy.NODE_SWITCH_CASE_RANGE {
			return true
		}
	}
	return false
}

// switchResultType picks the C type for a switch-evaluation temporary, as
// used by `return switch x: ...`. It prefers the enclosing function's declared
// return type (the cases must conform to it, just like the supported
// `out: T = switch...; return out` pattern) and falls back to the first case
// body's value type.
func (gen *CodeGenerator) switchResultType(sw *ahoy.ASTNode) string {
	if gen.currentFunction != "" {
		if types, ok := gen.functionReturnTypes[gen.currentFunction]; ok && len(types) > 0 {
			if t := gen.mapType(types[0]); t != "" && t != "void" {
				return t
			}
		}
	}
	for i := 1; i < len(sw.Children); i++ {
		caseNode := sw.Children[i]
		if caseNode.Type != ahoy.NODE_SWITCH_CASE || len(caseNode.Children) < 2 {
			continue
		}
		body := caseNode.Children[1]
		valNode := body
		if body.Type == ahoy.NODE_BLOCK && len(body.Children) > 0 {
			valNode = body.Children[len(body.Children)-1]
		}
		if t := gen.inferType(valNode); t != "" && t != "unknown" {
			if mapped := gen.mapType(t); mapped != "" && mapped != "void" {
				return mapped
			}
		}
	}
	return "int"
}

// generateRangeSwitchExpression generates an if/else chain for a switch that
// contains range cases, assigning the matching body to targetVar. Plain cases
// keep their source order, so an earlier case wins over a later overlapping
// range - the same order a C switch would try them in.
func (gen *CodeGenerator) generateRangeSwitchExpression(node *ahoy.ASTNode, targetVar string) {
	switchExpr := node.Children[0]
	switchExprType := gen.inferType(switchExpr)

	first := true
	hasDefault := false
	var defaultBody *ahoy.ASTNode

	for i := 1; i < len(node.Children); i++ {
		caseNode := node.Children[i]
		if caseNode.Type == ahoy.NODE_SWITCH_CASE {
			caseValue := caseNode.Children[0]
			caseBody := caseNode.Children[1]

			// Check for default case
			if caseValue.Type == ahoy.NODE_IDENTIFIER && caseValue.Value == "_" {
				hasDefault = true
				defaultBody = caseBody
				continue
			}

			gen.writeIndent()
			if first {
				gen.output.WriteString("if (")
				first = false
			} else {
				gen.output.WriteString("else if (")
			}

			gen.generateRangeCondition(switchExpr, switchExprType, caseValue)

			gen.output.WriteString(") {\n")
			gen.indent++
			gen.generateSwitchCaseAssignment(caseBody, targetVar)
			gen.indent--
			gen.writeIndent()
			gen.output.WriteString("}")
		}
	}

	// Handle default case
	if hasDefault {
		if !first {
			gen.output.WriteString(" else {\n")
		} else {
			gen.writeIndent()
			gen.output.WriteString("{\n")
		}
		gen.indent++
		gen.generateSwitchCaseAssignment(defaultBody, targetVar)
		gen.indent--
		gen.writeIndent()
		gen.output.WriteString("}\n")
	} else if !first {
		gen.output.WriteString("\n")
	}
}

// generateRangeCondition emits the C condition matching one case value:
// equality for single/list values, a bounded comparison for ranges.
func (gen *CodeGenerator) generateRangeCondition(switchExpr *ahoy.ASTNode, switchExprType string, caseValue *ahoy.ASTNode) {
	if caseValue.Type == ahoy.NODE_SWITCH_CASE_LIST {
		for j, val := range caseValue.Children {
			if j > 0 {
				gen.output.WriteString(" || ")
			}
			gen.generateNode(switchExpr)
			gen.output.WriteString(" == ")
			gen.generateSwitchCaseValue(val, switchExprType)
		}
		return
	}
	if caseValue.Type == ahoy.NODE_SWITCH_CASE_RANGE {
		gen.output.WriteString("(")
		gen.generateNode(switchExpr)
		gen.output.WriteString(" >= ")
		gen.generateNode(caseValue.Children[0])
		gen.output.WriteString(" && ")
		gen.generateNode(switchExpr)
		gen.output.WriteString(" <= ")
		gen.generateNode(caseValue.Children[1])
		gen.output.WriteString(")")
		return
	}
	gen.generateNode(switchExpr)
	gen.output.WriteString(" == ")
	gen.generateSwitchCaseValue(caseValue, switchExprType)
}

// generateSwitchCaseAssignment generates an assignment for a case body.
// The body runs in its own scope: heap locals declared by intermediate
// statements are freed after the assignment, so the function-end cleanup
// never names a variable that is already out of scope. The yielded value
// itself escapes into targetVar (which outlives the case), so its storage
// is protected exactly like a return value instead of being freed here.
func (gen *CodeGenerator) generateSwitchCaseAssignment(caseBody *ahoy.ASTNode, targetVar string) {
	defer func() { gen.inRetainingLiteral = false }()
	gen.inRetainingLiteral = true
	gen.enterSwitchCaseScope()
	valueNode := caseBody
	// Check if body is a block with multiple statements
	if caseBody.Type == ahoy.NODE_BLOCK && len(caseBody.Children) > 0 {
		// Execute all statements except last, then assign last
		for i := 0; i < len(caseBody.Children)-1; i++ {
			gen.generateNodeInternal(caseBody.Children[i], true)
		}
		// Last statement is the return value
		valueNode = caseBody.Children[len(caseBody.Children)-1]
	}
	// A halt/next yields no value (control leaves the case): run it as a
	// statement with no `targetVar = ` prefix, which would be invalid C.
	// (Like `return` in this position, later uses of targetVar on the
	// halted path are the author's responsibility.)
	if valueNode.Type == ahoy.NODE_HALT || valueNode.Type == ahoy.NODE_NEXT {
		gen.generateNodeInternal(valueNode, true)
	} else {
		gen.writeIndent()
		gen.output.WriteString(targetVar)
		gen.output.WriteString(" = ")
		gen.generateNode(valueNode)
		gen.output.WriteString(";\n")
	}
	// Ownership of the yielded value transfers to targetVar: protect its
	// storage (and its transitive dependencies) like a return value. Anything
	// else the body allocated is freed by the scope exit below.
	gen.markReturnedValue(valueNode)
	gen.markValueDeps(valueNode)
	if cleanup := gen.exitSwitchCaseScope(); cleanup != "" {
		gen.output.WriteString(cleanup)
	}
}

// generateStringSwitchExpression generates if-else chain for string switches
func (gen *CodeGenerator) generateStringSwitchExpression(node *ahoy.ASTNode, targetVar string) {
	switchExpr := node.Children[0]

	first := true
	hasDefault := false
	var defaultBody *ahoy.ASTNode

	for i := 1; i < len(node.Children); i++ {
		caseNode := node.Children[i]
		if caseNode.Type == ahoy.NODE_SWITCH_CASE {
			caseValue := caseNode.Children[0]
			caseBody := caseNode.Children[1]

			// Check for default case
			if caseValue.Type == ahoy.NODE_IDENTIFIER && caseValue.Value == "_" {
				hasDefault = true
				defaultBody = caseBody
				continue
			}

			gen.writeIndent()
			if first {
				gen.output.WriteString("if (")
				first = false
			} else {
				gen.output.WriteString("else if (")
			}

			// Handle multiple cases
			if caseValue.Type == ahoy.NODE_SWITCH_CASE_LIST {
				for j, val := range caseValue.Children {
					if j > 0 {
						gen.output.WriteString(" || ")
					}
					gen.output.WriteString("strcmp(")
					gen.generateNode(switchExpr)
					gen.output.WriteString(", ")
					gen.generateNode(val)
					gen.output.WriteString(") == 0")
				}
			} else if caseValue.Type == ahoy.NODE_SWITCH_CASE_RANGE {
				// Lexicographic range: lo <= x <= hi.
				gen.output.WriteString("(strcmp(")
				gen.generateNode(switchExpr)
				gen.output.WriteString(", ")
				gen.generateNode(caseValue.Children[0])
				gen.output.WriteString(") >= 0 && strcmp(")
				gen.generateNode(switchExpr)
				gen.output.WriteString(", ")
				gen.generateNode(caseValue.Children[1])
				gen.output.WriteString(") <= 0)")
			} else {
				gen.output.WriteString("strcmp(")
				gen.generateNode(switchExpr)
				gen.output.WriteString(", ")
				gen.generateNode(caseValue)
				gen.output.WriteString(") == 0")
			}

			gen.output.WriteString(") {\n")
			gen.indent++
			gen.generateSwitchCaseAssignment(caseBody, targetVar)
			gen.indent--
			gen.writeIndent()
			gen.output.WriteString("}")
		}
	}

	// Handle default case
	if hasDefault {
		if !first {
			gen.output.WriteString(" else {\n")
		} else {
			gen.writeIndent()
			gen.output.WriteString("{\n")
		}
		gen.indent++
		gen.generateSwitchCaseAssignment(defaultBody, targetVar)
		gen.indent--
		gen.writeIndent()
		gen.output.WriteString("}\n")
	} else if !first {
		gen.output.WriteString("\n")
	}
}

// generateStringSwitchStatement generates if-else chain for string/char switches in statement context
func (gen *CodeGenerator) generateStringSwitchStatement(node *ahoy.ASTNode) {
	switchExpr := node.Children[0]
	switchExprType := gen.inferType(switchExpr)

	first := true
	hasDefault := false
	var defaultBody *ahoy.ASTNode

	for i := 1; i < len(node.Children); i++ {
		caseNode := node.Children[i]
		if caseNode.Type == ahoy.NODE_SWITCH_CASE {
			caseValue := caseNode.Children[0]
			caseBody := caseNode.Children[1]

			// Check for default case
			if caseValue.Type == ahoy.NODE_IDENTIFIER && caseValue.Value == "_" {
				hasDefault = true
				defaultBody = caseBody
				continue
			}

			gen.writeIndent()
			if first {
				gen.output.WriteString("if (")
				first = false
			} else {
				gen.output.WriteString("else if (")
			}

			// Handle multiple cases
			if caseValue.Type == ahoy.NODE_SWITCH_CASE_LIST {
				for j, val := range caseValue.Children {
					if j > 0 {
						gen.output.WriteString(" || ")
					}
					// For char type, use direct comparison
					if switchExprType == "char" {
						gen.generateNode(switchExpr)
						gen.output.WriteString(" == ")
						gen.generateNode(val)
					} else {
						// For string type, use strcmp
						gen.output.WriteString("strcmp(")
						gen.generateNode(switchExpr)
						gen.output.WriteString(", ")
						gen.generateNode(val)
						gen.output.WriteString(") == 0")
					}
				}
			} else if caseValue.Type == ahoy.NODE_SWITCH_CASE_RANGE {
				// Range case. Chars compare directly; strings compare
				// lexicographically, mirroring the `to` ordering.
				if switchExprType == "char" {
					gen.output.WriteString("(")
					gen.generateNode(switchExpr)
					gen.output.WriteString(" >= ")
					gen.generateNode(caseValue.Children[0])
					gen.output.WriteString(" && ")
					gen.generateNode(switchExpr)
					gen.output.WriteString(" <= ")
					gen.generateNode(caseValue.Children[1])
					gen.output.WriteString(")")
				} else {
					gen.output.WriteString("(strcmp(")
					gen.generateNode(switchExpr)
					gen.output.WriteString(", ")
					gen.generateNode(caseValue.Children[0])
					gen.output.WriteString(") >= 0 && strcmp(")
					gen.generateNode(switchExpr)
					gen.output.WriteString(", ")
					gen.generateNode(caseValue.Children[1])
					gen.output.WriteString(") <= 0)")
				}
			} else {
				// Single case value
				if switchExprType == "char" {
					gen.generateNode(switchExpr)
					gen.output.WriteString(" == ")
					gen.generateNode(caseValue)
				} else {
					gen.output.WriteString("strcmp(")
					gen.generateNode(switchExpr)
					gen.output.WriteString(", ")
					gen.generateNode(caseValue)
					gen.output.WriteString(") == 0")
				}
			}

			gen.output.WriteString(") {\n")
			gen.indent++
			gen.enterSwitchCaseScope()
			gen.generateNodeInternal(caseBody, true) // Case body
			cleanup := gen.exitSwitchCaseScope()
			if cleanup != "" {
				gen.output.WriteString(cleanup)
			}
			gen.indent--
			gen.writeIndent()
			gen.output.WriteString("}")
		}
	}

	// Handle default case
	if hasDefault {
		if !first {
			gen.output.WriteString(" else {\n")
		} else {
			gen.writeIndent()
			gen.output.WriteString("{\n")
		}
		gen.indent++
		gen.enterSwitchCaseScope()
		gen.generateNodeInternal(defaultBody, true) // Default body
		cleanup := gen.exitSwitchCaseScope()
		if cleanup != "" {
			gen.output.WriteString(cleanup)
		}
		gen.indent--
		gen.writeIndent()
		gen.output.WriteString("}\n")
	} else if !first {
		gen.output.WriteString("\n")
	}
}

// generateRangeSwitchStatement generates an if/else chain for a switch that
// contains range cases (statement context). See generateRangeSwitchExpression
// for the ordering rationale.
func (gen *CodeGenerator) generateRangeSwitchStatement(node *ahoy.ASTNode) {
	switchExpr := node.Children[0]
	switchExprType := gen.inferType(switchExpr)

	first := true
	hasDefault := false
	var defaultBody *ahoy.ASTNode

	for i := 1; i < len(node.Children); i++ {
		caseNode := node.Children[i]
		if caseNode.Type == ahoy.NODE_SWITCH_CASE {
			caseValue := caseNode.Children[0]
			caseBody := caseNode.Children[1]

			// Check for default case
			if caseValue.Type == ahoy.NODE_IDENTIFIER && caseValue.Value == "_" {
				hasDefault = true
				defaultBody = caseBody
				continue
			}

			gen.writeIndent()
			if first {
				gen.output.WriteString("if (")
				first = false
			} else {
				gen.output.WriteString("else if (")
			}

			gen.generateRangeCondition(switchExpr, switchExprType, caseValue)

			gen.output.WriteString(") {\n")
			gen.indent++
			gen.enterSwitchCaseScope()
			gen.generateNodeInternal(caseBody, true) // Case body
			cleanup := gen.exitSwitchCaseScope()
			if cleanup != "" {
				gen.output.WriteString(cleanup)
			}
			gen.indent--
			gen.writeIndent()
			gen.output.WriteString("}")
		}
	}

	// Handle default case
	if hasDefault {
		if !first {
			gen.output.WriteString(" else {\n")
		} else {
			gen.writeIndent()
			gen.output.WriteString("{\n")
		}
		gen.indent++
		gen.enterSwitchCaseScope()
		gen.generateNodeInternal(defaultBody, true) // Default body
		cleanup := gen.exitSwitchCaseScope()
		if cleanup != "" {
			gen.output.WriteString(cleanup)
		}
		gen.indent--
		gen.writeIndent()
		gen.output.WriteString("}\n")
	} else if !first {
		gen.output.WriteString("\n")
	}
}

func (gen *CodeGenerator) generateSwitchStatement(node *ahoy.ASTNode) {
	switchExpr := node.Children[0]
	switchExprType := gen.inferType(switchExpr)

	// Check if this is a string or char switch - need to use if-else
	if switchExprType == "char*" || switchExprType == "string" || switchExprType == "char" {
		gen.generateStringSwitchStatement(node)
		return
	}

	// A C switch can only test equality, so any range case turns the whole
	// switch into an if/else chain. Ranges used to be emitted as extra
	// `default:` labels, which is invalid C as soon as two appear.
	if switchHasRange(node) {
		gen.generateRangeSwitchStatement(node)
		return
	}

	// Generate normal C switch statement for integers
	gen.writeIndent()
	gen.output.WriteString("switch (")
	gen.generateNode(node.Children[0]) // Generate switch expression
	gen.output.WriteString(") {\n")

	// Generate cases (skip first child which is the switch expression)
	for i := 1; i < len(node.Children); i++ {
		caseNode := node.Children[i]
		if caseNode.Type == ahoy.NODE_SWITCH_CASE {
			caseValue := caseNode.Children[0]

			// Check if it's a list of cases or a range
			if caseValue.Type == ahoy.NODE_SWITCH_CASE_LIST {
				// Multiple cases - generate multiple case labels
				for _, val := range caseValue.Children {
					gen.indent++
					gen.writeIndent()
					gen.output.WriteString("case ")
					// Resolve dot-prefixed enum members
					gen.generateSwitchCaseValue(val, switchExprType)
					gen.output.WriteString(":\n")
					gen.indent--
				}
				// Generate body after all case labels. The body gets its own
				// braces: a C label may only precede a statement, so a case whose
				// first statement declares a local (a shared sprite branch, say)
				// would not compile without its own scope. The braces are a
				// scope too: heap locals declared in the body are freed here,
				// before break, so the function-end cleanup never names a
				// variable that is already out of scope.
				gen.indent++
				gen.writeIndent()
				gen.output.WriteString("{\n")
				gen.indent++
				gen.enterSwitchCaseScope()
				gen.generateNodeInternal(caseNode.Children[1], true) // Case body
				cleanup := gen.exitSwitchCaseScope()
				if cleanup != "" {
					gen.output.WriteString(cleanup)
				}
				gen.writeIndent()
				gen.output.WriteString("break;\n")
				gen.indent--
				gen.writeIndent()
				gen.output.WriteString("}\n")
				gen.indent--
			} else {
				// Single case value or default case
				gen.indent++
				gen.writeIndent()

				// Check if it's a default case (underscore)
				if caseValue.Type == ahoy.NODE_IDENTIFIER && caseValue.Value == "_" {
					gen.output.WriteString("default: {\n")
				} else {
					gen.output.WriteString("case ")
					// Resolve dot-prefixed enum members
					gen.generateSwitchCaseValue(caseValue, switchExprType)
					gen.output.WriteString(": {\n")
				}

				gen.indent++
				gen.enterSwitchCaseScope()
				gen.generateNodeInternal(caseNode.Children[1], true) // Case body
				cleanup := gen.exitSwitchCaseScope()
				if cleanup != "" {
					gen.output.WriteString(cleanup)
				}
				gen.writeIndent()
				gen.output.WriteString("break;\n")
				gen.indent--
				gen.writeIndent()
				gen.output.WriteString("}\n")
				gen.indent--
			}
		}
	}

	gen.writeIndent()
	gen.output.WriteString("}\n")
}

// caseLabelConstant folds a known constant to a C integer literal for use in
// a `case` label. Only integer (and bool) constants fold; floats, strings
// and unknown names return false. String switches generate if/else chains
// where the getter call is valid, so they never need this.
func (gen *CodeGenerator) caseLabelConstant(name string) (string, bool) {
	val, ok := gen.constantValues[name]
	if !ok {
		return "", false
	}
	switch v := val.(type) {
	case int64:
		return strconv.FormatInt(v, 10), true
	case int:
		return strconv.Itoa(v), true
	case bool:
		if v {
			return "1", true
		}
		return "0", true
	}
	return "", false
}

// sortedEnumNames returns the known enum names in sorted order, so that
// lookups spanning several enums resolve deterministically instead of taking
// whichever match map iteration finds first.
func (gen *CodeGenerator) sortedEnumNames() []string {
	names := make([]string, 0, len(gen.enumOriginalNames))
	for name := range gen.enumOriginalNames {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// generateSwitchCaseValue generates a case value, resolving dot-prefixed enum members
func (gen *CodeGenerator) generateSwitchCaseValue(val *ahoy.ASTNode, switchExprType string) {
	// A known integer constant folds to its literal: ahoy constants emit as
	// variables/getters (hot reload), which are not valid C `case` labels,
	// so `on TINT_RED:` must emit the value. C #defines and enum members
	// pass through untouched. Folding in conditions is equally valid.
	if val.Type == ahoy.NODE_IDENTIFIER && len(val.Value) > 0 && val.Value[0] != '.' {
		if lit, ok := gen.caseLabelConstant(val.Value); ok {
			gen.output.WriteString(lit)
			return
		}
	}

	// Check if this is a dot-prefixed enum member
	if val.Type == ahoy.NODE_IDENTIFIER && len(val.Value) > 0 && val.Value[0] == '.' {
		// Extract the member name (without the dot)
		memberName := val.Value[1:]

		// Try to find which enum this member belongs to
		// Only search using original enum names (lowercase)
		found := false
		for _, enumName := range gen.sortedEnumNames() {
			if gen.enums[enumName] != nil && gen.enums[enumName][memberName] {
				// Generate the C enum constant name using the original enum name
				gen.output.WriteString(enumName)
				gen.output.WriteString("_")
				gen.output.WriteString(memberName)
				found = true
				break
			}
		}

		if !found {
			// Fallback: just output the member name without dot
			gen.output.WriteString(memberName)
		}
		return
	}

	if val.Type == ahoy.NODE_MEMBER_ACCESS {
		// Handle direction.UP syntax - this goes through generateMemberAccess
		gen.generateMemberAccess(val)
		return
	}

	// Normal case value - generate as usual
	gen.generateNode(val)
}

// whenCCondition maps an Ahoy `when` name to the C preprocessor symbol to
// test. OS names use the toolchain's predefined macros so cross-compilation
// (e.g. -target windows from linux) stays correct without extra -D flags.
// The second return flips the sense: POSIX/UNIX mean "not WINDOWS".
func whenCCondition(name string) (string, bool) {
	switch strings.ToUpper(name) {
	case "WINDOWS":
		return "_WIN32", false
	case "LINUX":
		return "__linux__", false
	case "MACOS", "DARWIN":
		return "__APPLE__", false
	case "WEB", "EMSCRIPTEN", "WASM":
		return "__EMSCRIPTEN__", false
	case "POSIX", "UNIX":
		return "_WIN32", true
	}
	return name, false
}

func (gen *CodeGenerator) generateWhenStatement(node *ahoy.ASTNode) {
	// `when NAME then A $ else B $` compiles to `#ifdef NAME / #else / #endif`.
	// `when not NAME then` compiles to `#ifndef NAME`.
	//
	// OS names map to the C compiler's own predefined macros so portable
	// Tier-1 code (mkdir, spawn) compiles correctly even when
	// cross-compiling: no -D flag is required for these.
	//   WINDOWS -> _WIN32        LINUX -> __linux__
	//   MACOS   -> __APPLE__     WEB   -> __EMSCRIPTEN__
	//   POSIX   -> not _WIN32     UNIX  -> not _WIN32
	cond := node.Value
	// A `when` whose condition is a constant expression (or a named
	// constant) is folded now. A plain -D flag / platform name still goes
	// through #ifdef so cross-compilation keeps working.
	folded := false
	foldTruth := false
	if node.Condition != nil {
		flag := strings.TrimPrefix(cond, "!")
		_, isNamedConst := gen.constantValues[flag]
		if cond == "" || (flag != "" && isNamedConst) {
			truth, ok := gen.evalWhenCondition(node.Condition)
			if !ok {
				gen.compileTimeError(node.Condition, "when condition cannot be evaluated at compile time")
			} else {
				folded = true
				foldTruth = truth
			}
		}
	}

	negated := false
	directive := "#ifdef"
	target := ""
	if folded {
		target = "0"
		if foldTruth {
			target = "1"
		}
		directive = "#if"
	} else {
		if strings.HasPrefix(cond, "!") {
			negated = true
			cond = strings.TrimPrefix(cond, "!")
		}
		// Map to C predefined macros. Returns the #ifdef/#ifndef target and
		// whether the sense must flip (POSIX/UNIX are defined as NOT WINDOWS).
		var flip bool
		target, flip = whenCCondition(cond)
		if flip {
			negated = !negated
		}
		if negated {
			directive = "#ifndef"
		}
	}
	gen.writeIndent()
	gen.output.WriteString(directive)
	gen.output.WriteString(" ")
	gen.output.WriteString(target)
	gen.output.WriteString("\n")

	gen.indent++
	// The branch is a scope like an if-block: declarations inside it are
	// freed before the #endif, never at function scope after it (their
	// storage does not exist when the flag is off, so a trailing free
	// would not compile).
	gen.enterScope()
	gen.generateNodeInternal(node.Children[0], false)
	if cleanup := gen.exitScope(); cleanup != "" {
		gen.output.WriteString(cleanup)
	}
	gen.indent--

	// Optional else branch (Children[1]) compiles to `#else`. Older ASTs
	// (and cache entries) carry only the body, so the length is checked.
	if len(node.Children) > 1 {
		gen.writeIndent()
		gen.output.WriteString("#else\n")

		gen.indent++
		gen.enterScope()
		gen.generateNodeInternal(node.Children[1], false)
		if cleanup := gen.exitScope(); cleanup != "" {
			gen.output.WriteString(cleanup)
		}
		gen.indent--
	}

	gen.writeIndent()
	gen.output.WriteString("#endif\n")
}

func (gen *CodeGenerator) generateWhileLoop(node *ahoy.ASTNode) {
	gen.writeIndent()

	// Check if we have an explicit loop variable with initialization
	// Pattern 1: Children[0] is loop var, Children[1] is start, Children[2] is condition, Children[3] is body (loop i:start while/until condition)
	// Pattern 2: Children[0] is loop var, Children[1] is start (0), Children[2] is condition, Children[3] is body (loop i while/until condition)
	// Pattern 3: Children[0] is condition, Children[1] is body (loop while/until condition)
	var loopVar string
	var conditionNode *ahoy.ASTNode
	var bodyNode *ahoy.ASTNode
	var outerScopeStarted bool

	if len(node.Children) == 4 && node.Children[0].Type == ahoy.NODE_IDENTIFIER {
		// Pattern 1 or 2: loop i:start while/until condition or loop i while/until condition
		loopVar = node.Children[0].Value
		startNode := node.Children[1]
		conditionNode = node.Children[2]
		bodyNode = node.Children[3]

		// Create block scope for loop variable
		gen.output.WriteString("{\n")
		gen.indent++
		gen.enterScope()
		outerScopeStarted = true
		gen.writeIndent()

		// Initialize loop variable with start value
		gen.output.WriteString("int ")
		gen.output.WriteString(loopVar)
		gen.output.WriteString(" = ")
		gen.generateNode(startNode)
		gen.output.WriteString(";\n")
		gen.writeIndent()
	} else if len(node.Children) == 3 && node.Children[0].Type == ahoy.NODE_IDENTIFIER {
		// Old shape: loop i while/until condition (without start value)
		loopVar = node.Children[0].Value
		conditionNode = node.Children[1]
		bodyNode = node.Children[2]

		// Create block scope for loop variable
		gen.output.WriteString("{\n")
		gen.indent++
		gen.enterScope()
		outerScopeStarted = true
		gen.writeIndent()

		// Initialize loop variable to 0
		gen.output.WriteString("int ")
		gen.output.WriteString(loopVar)
		gen.output.WriteString(" = 0;\n")
		gen.writeIndent()
	} else {
		// Pattern 3: loop while/until condition (no loop variable)
		conditionNode = node.Children[0]
		bodyNode = node.Children[1]
	}

	gen.output.WriteString("while (")
	gen.generateTestCondition(conditionNode)
	gen.output.WriteString(") {\n")

	gen.indent++
	gen.enterScope()
	gen.enterLoopScope() // Mark this as a loop boundary for break/continue
	gen.generateNodeInternal(bodyNode, false)

	// Increment loop variable if present
	if loopVar != "" {
		gen.writeIndent()
		gen.output.WriteString(loopVar)
		gen.output.WriteString("++;\n")
	}

	gen.exitLoopScope()
	cleanup := gen.exitScope()
	if cleanup != "" {
		gen.output.WriteString(cleanup)
	}
	gen.indent--

	gen.writeIndent()
	gen.output.WriteString("}\n")

	// Close block scope if we created one
	if outerScopeStarted {
		outerCleanup := gen.exitScope()
		if outerCleanup != "" {
			gen.output.WriteString(outerCleanup)
		}
		gen.indent--
		gen.writeIndent()
		gen.output.WriteString("}\n")
	}
	// A halt directly in a switch case jumps here (plain `break` would only
	// exit the switch). Emits nothing when no halt needed one.
	gen.emitLoopEndLabel()
}

// pushLoopVarType registers a counted-loop variable as int in function scope
// so type inference inside the loop body sees the loop variable's type, not
// whatever same-named local the flat maps remember (a stale string entry made
// float(k) emit atof(k) - a segfault). Returns the previous entry for restore.
// The dict/array loop generators already do the same save/restore dance.
func (gen *CodeGenerator) pushLoopVarType(loopVar string) (string, bool) {
	if gen.functionVars == nil {
		return "", false
	}
	old, had := gen.functionVars[loopVar]
	gen.functionVars[loopVar] = "int"
	return old, had
}

func (gen *CodeGenerator) popLoopVarType(loopVar string, old string, had bool) {
	if gen.functionVars == nil {
		return
	}
	if had {
		gen.functionVars[loopVar] = old
	} else {
		delete(gen.functionVars, loopVar)
	}
}

// arenaFreeBuiltins are calls that cannot allocate in the frame arena, so a
// loop containing only these (plus arithmetic) needs no per-iteration
// watermark. Anything not listed here is treated as allocating: a false
// positive costs an optimization, a false negative would grow the arena.
var arenaFreeBuiltins = map[string]bool{
	"abs": true, "min": true, "max": true, "clamp": true, "lerp": true,
	"sign": true, "floor": true, "ceil": true, "round": true, "sqrt": true,
	"pow": true, "hypot": true, "mod": true, "sin": true, "cos": true,
	"tan": true, "asin": true, "acos": true, "atan": true, "atan2": true,
	"fmod": true, "ln": true, "exp": true,
	"int": true, "float": true, "f32": true,
	"i8": true, "u8": true, "i16": true, "u16": true,
	"i32": true, "u32": true, "i64": true, "u64": true,
	"len": true, "typeof": true, "clock_ms": true, "time_now": true,
	"rand": true, "rand_range": true,
	// print/log deliberately absent: printing a dict goes through
	// format_dict_value, which allocates in the frame arena and relies on
	// the loop's watermark to reclaim it.
}

// loopBodyMayAllocateArena reports whether a loop body can allocate in the
// frame arena. When it cannot, the per-iteration watermark is pure overhead
// (two calls per element) and is skipped.
func (gen *CodeGenerator) loopBodyMayAllocateArena(node *ahoy.ASTNode) bool {
	if node == nil {
		return false
	}
	switch node.Type {
	case ahoy.NODE_F_STRING, ahoy.NODE_ARRAY_LITERAL, ahoy.NODE_DICT_LITERAL,
		ahoy.NODE_OBJECT_LITERAL, ahoy.NODE_LAMBDA, ahoy.NODE_SPAWN:
		return true
	case ahoy.NODE_BINARY_OP:
		if node.Value == "+" && strings.Contains(gen.inferType(node), "string") {
			return true
		}
	case ahoy.NODE_CALL:
		if !arenaFreeBuiltins[node.Value] && !gen.userFunctions[node.Value] {
			return true
		}
	case ahoy.NODE_METHOD_CALL:
		// Method results may be fresh strings or arena-container copies.
		// Not worth proving here: numeric hot loops do not call methods.
		return true
	}
	for _, c := range node.Children {
		if gen.loopBodyMayAllocateArena(c) {
			return true
		}
	}
	return false
}

// rangeProvesBuffer reports whether the index expression is exactly the loop
// variable whose [lo,hi) guard covered this buffer, so the per-element check
// can be omitted safely.
func (gen *CodeGenerator) rangeProvesBuffer(name string, indexNode *ahoy.ASTNode) bool {
	if gen.provenBufferRange == nil || indexNode == nil || indexNode.Type != ahoy.NODE_IDENTIFIER {
		return false
	}
	return gen.provenBufferRange[name] == indexNode.Value
}

// soaAccessKey names a stable SoA column expression (b.x, holder.col, ...)
// so loop guards and reads agree on the same key without re-emitting code.
func soaAccessKey(n *ahoy.ASTNode) string {
	if n == nil {
		return ""
	}
	switch n.Type {
	case ahoy.NODE_IDENTIFIER:
		return n.Value
	case ahoy.NODE_MEMBER_ACCESS, ahoy.NODE_OBJECT_ACCESS:
		if len(n.Children) > 0 {
			base := soaAccessKey(n.Children[0])
			if base != "" && n.Value != "" {
				return base + "." + n.Value
			}
		}
	case ahoy.NODE_ARRAY_ACCESS:
		if n.Value != "" && len(n.Children) == 1 {
			return n.Value + "[?]"
		}
	}
	return ""
}

// rangeProvesSoa reports whether this column access is exactly loopVar and
// the enclosing loop's one-time guard proved the column range.
func (gen *CodeGenerator) rangeProvesSoa(inner, idx *ahoy.ASTNode) bool {
	if gen.provenSoaRange == nil || inner == nil || idx == nil ||
		idx.Type != ahoy.NODE_IDENTIFIER {
		return false
	}
	key := soaAccessKey(inner)
	return key != "" && gen.provenSoaRange[key] == idx.Value
}

// collectProvableSoa returns the column expressions accessed in body as
// col[loopVar], where a single loop guard can prove the whole range. It uses
// the same conservative bail-outs as collectProvableBuffers: any control flow
// or loop-variable capture falls back to per-access checks.
func (gen *CodeGenerator) collectProvableSoa(body *ahoy.ASTNode, loopVar string) map[string]*ahoy.ASTNode {
	if body == nil || loopVar == "" {
		return nil
	}
	found := make(map[string]*ahoy.ASTNode)
	unsafe := false
	var walk func(n *ahoy.ASTNode)
	walk = func(n *ahoy.ASTNode) {
		if n == nil || unsafe {
			return
		}
		switch n.Type {
		case ahoy.NODE_LAMBDA, ahoy.NODE_IF_STATEMENT, ahoy.NODE_SWITCH_STATEMENT,
			ahoy.NODE_WHILE_LOOP, ahoy.NODE_FOR_LOOP, ahoy.NODE_FOR_RANGE_LOOP,
			ahoy.NODE_FOR_COUNT_LOOP, ahoy.NODE_FOR_IN_ARRAY_LOOP,
			ahoy.NODE_FOR_IN_DICT_LOOP, ahoy.NODE_RETURN_STATEMENT,
			ahoy.NODE_HALT, ahoy.NODE_NEXT, ahoy.NODE_GOTO_STATEMENT,
			ahoy.NODE_WHEN_STATEMENT, ahoy.NODE_ASSERT_STATEMENT:
			unsafe = true
			return
		case ahoy.NODE_UNARY_OP:
			if n.Value == "&" && len(n.Children) == 1 &&
				n.Children[0].Type == ahoy.NODE_IDENTIFIER && n.Children[0].Value == loopVar {
				unsafe = true
				return
			}
		case ahoy.NODE_ASSIGNMENT:
			if n.Value == loopVar {
				unsafe = true
				return
			}
		case ahoy.NODE_ARRAY_ACCESS:
			if n.Value == "" && len(n.Children) == 2 {
				inner, idx := n.Children[0], n.Children[1]
				if inner.Type == ahoy.NODE_MEMBER_ACCESS &&
					idx.Type == ahoy.NODE_IDENTIFIER && idx.Value == loopVar {
					if _, ok := gen.soaColumn(gen.inferType(inner)); ok {
						key := soaAccessKey(inner)
						if key != "" {
							found[key] = inner
						}
					}
				}
			}
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(body)
	if unsafe || len(found) == 0 {
		return nil
	}
	return found
}

// bodyWritesVariable reports a whole-variable assignment (`a = ...`). An
// element store (`a[i] = ...`) does not invalidate a range proof.
func bodyWritesVariable(node *ahoy.ASTNode, name string) bool {
	if node == nil {
		return false
	}
	if node.Type == ahoy.NODE_ASSIGNMENT {
		isElementStore := len(node.Children) > 0 &&
			node.Children[0].Type == ahoy.NODE_ARRAY_ACCESS &&
			node.Children[0].Value == name
		if !isElementStore && node.Value == name {
			return true
		}
	}
	for _, c := range node.Children {
		if bodyWritesVariable(c, name) {
			return true
		}
	}
	return false
}

// collectProvableBuffers returns the buffers accessed in body as buf[loopVar]
// and provably in range when the loop runs with 0 <= lo < hi <= buf->length.
// It bails (returns nil) on anything that breaks the proof: capturing the
// loop variable (lambda, &i), assigning to it, or shadowing it in a nested
// loop.
func (gen *CodeGenerator) collectProvableBuffers(body *ahoy.ASTNode, loopVar string) []string {
	if body == nil || loopVar == "" {
		return nil
	}
	found := make(map[string]bool)
	unsafe := false
	var walk func(n *ahoy.ASTNode)
	walk = func(n *ahoy.ASTNode) {
		if n == nil || unsafe {
			return
		}
		switch n.Type {
		case ahoy.NODE_LAMBDA:
			unsafe = true
			return
		// Any control flow means an access may run for only a sub-range of
		// the loop. The hoisted guard proves [lo,hi), which would then be a
		// false positive (a loop over 10 elements that touches a 4-element
		// buffer only under `if i < 4` is valid). Straight-line bodies are
		// the exact, safe case; conditional ones keep per-element checks.
		case ahoy.NODE_IF_STATEMENT, ahoy.NODE_SWITCH_STATEMENT,
			ahoy.NODE_WHILE_LOOP, ahoy.NODE_FOR_LOOP, ahoy.NODE_FOR_RANGE_LOOP,
			ahoy.NODE_FOR_COUNT_LOOP, ahoy.NODE_FOR_IN_ARRAY_LOOP,
			ahoy.NODE_FOR_IN_DICT_LOOP, ahoy.NODE_RETURN_STATEMENT,
			ahoy.NODE_HALT, ahoy.NODE_NEXT, ahoy.NODE_GOTO_STATEMENT,
			ahoy.NODE_WHEN_STATEMENT, ahoy.NODE_ASSERT_STATEMENT:
			unsafe = true
			return
		case ahoy.NODE_UNARY_OP:
			if n.Value == "&" && len(n.Children) == 1 &&
				n.Children[0].Type == ahoy.NODE_IDENTIFIER && n.Children[0].Value == loopVar {
				unsafe = true
				return
			}
		case ahoy.NODE_ASSIGNMENT:
			if n.Value == loopVar {
				unsafe = true
				return
			}
		case ahoy.NODE_ARRAY_ACCESS:
			if n.Value != "" && len(n.Children) > 0 {
				idx := n.Children[0]
				if idx.Type == ahoy.NODE_IDENTIFIER && idx.Value == loopVar && gen.isBufferVar(n.Value) {
					found[n.Value] = true
				}
			}
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(body)
	if unsafe || len(found) == 0 {
		return nil
	}
	out := make([]string, 0, len(found))
	for name := range found {
		if bodyWritesVariable(body, name) {
			continue
		}
		out = append(out, name)
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

func (gen *CodeGenerator) generateForRangeLoop(node *ahoy.ASTNode) {
	gen.writeIndent()

	var loopVar string
	versioned := false

	// Multiple patterns:
	// 1. Constant range: Value has start, DataType has end, Children[0] is body (old syntax)
	// 2. Variable range: Children[0] is start, Children[1] is end, Children[2] is body (old syntax)
	// 3. New syntax: Children[0] is loop var, Children[1] is start, Children[2] is end, Children[3] is body

	if len(node.Children) == 4 && node.Children[0].Type == ahoy.NODE_IDENTIFIER {
		// Pattern 3: New syntax (loop i from 1 to 5 or loop i to 5)
		loopVar = node.Children[0].Value
		body := node.Children[3]

		// Hoisted range guard: when every buffer access in the body is
		// buf[loopVar], one check proves the whole loop. This removes the
		// per-element branch (whose fprintf/exit path is what stops the C
		// compiler from vectorizing the loop).
		var proven []string
		var provenSoa map[string]*ahoy.ASTNode
		if gen.enableBoundsChecking && !gen.skipBoundsCheck {
			proven = gen.collectProvableBuffers(body, loopVar)
			provenSoa = gen.collectProvableSoa(body, loopVar)
		}
		versioned = len(proven) > 0 || len(provenSoa) > 0
		if versioned {
			loTmp := fmt.Sprintf("__ahoy_lo_%d", gen.varCounter)
			gen.varCounter++
			hiTmp := fmt.Sprintf("__ahoy_hi_%d", gen.varCounter)
			gen.varCounter++
			gen.output.WriteString("{ int " + loTmp + " = ")
			gen.generateNode(node.Children[1])
			gen.output.WriteString("; int " + hiTmp + " = ")
			gen.generateNode(node.Children[2])
			gen.output.WriteString(";\n")
			for _, buf := range proven {
				gen.writeIndent()
				gen.output.WriteString("if (" + loTmp + " < " + hiTmp + " && (" + loTmp + " < 0 || " + hiTmp + " > " + gen.nameExpr(buf) + "->length)) {\n")
				gen.indent++
				gen.writeIndent()
				gen.output.WriteString("fprintf(stderr, \"RUNTIME ERROR: loop range exceeds buffer bounds\\n\");\n")
				gen.writeIndent()
				gen.output.WriteString("fprintf(stderr, \"  File: " + gen.sourceFilename + "\\n\");\n")
				gen.writeIndent()
				gen.output.WriteString("fprintf(stderr, \"  Line: " + strconv.Itoa(node.Line) + "\\n\");\n")
				gen.writeIndent()
				gen.output.WriteString("fprintf(stderr, \"  Buffer: " + buf + "\\n\");\n")
				gen.writeIndent()
				gen.output.WriteString("fprintf(stderr, \"  Loop range: [%d, %d)\\n\", " + loTmp + ", " + hiTmp + ");\n")
				gen.writeIndent()
				gen.output.WriteString("fprintf(stderr, \"  Buffer length: %d\\n\", " + gen.nameExpr(buf) + "->length);\n")
				gen.writeIndent()
				gen.output.WriteString("ahoy_fatal_exit_at(NULL, 0);\n")
				gen.indent--
				gen.writeIndent()
				gen.output.WriteString("}\n")
			}
			soaKeys := make([]string, 0, len(provenSoa))
			for k := range provenSoa {
				soaKeys = append(soaKeys, k)
			}
			sort.Strings(soaKeys)
			for _, key := range soaKeys {
				expr := gen.bufferedNode(provenSoa[key])
				gen.writeIndent()
				gen.output.WriteString("if (" + loTmp + " < " + hiTmp + " && (" + loTmp + " < 0 || " + hiTmp + " > (" + expr + ")->length)) {\n")
				gen.indent++
				gen.writeIndent()
				gen.output.WriteString("fprintf(stderr, \"RUNTIME ERROR: loop range exceeds SoA column bounds\\n\");\n")
				gen.writeIndent()
				gen.output.WriteString("fprintf(stderr, \"  File: " + gen.sourceFilename + "\\n\");\n")
				gen.writeIndent()
				gen.output.WriteString("fprintf(stderr, \"  Line: " + strconv.Itoa(node.Line) + "\\n\");\n")
				gen.writeIndent()
				gen.output.WriteString("ahoy_fatal_exit_at(NULL, 0);\n")
				gen.indent--
				gen.writeIndent()
				gen.output.WriteString("}\n")
			}
			gen.writeIndent()
			gen.output.WriteString("for (int " + loopVar + " = " + loTmp + "; " + loopVar + " < " + hiTmp + "; " + loopVar + "++) {\n")
		} else {
			gen.output.WriteString("for (int ")
			gen.output.WriteString(loopVar)
			gen.output.WriteString(" = ")
			gen.generateNode(node.Children[1])
			gen.output.WriteString("; ")
			gen.output.WriteString(loopVar)
			gen.output.WriteString(" < ")
			gen.generateNode(node.Children[2])
			gen.output.WriteString("; ")
			gen.output.WriteString(loopVar)
			gen.output.WriteString("++) {\n")
		}

		gen.indent++
		savedRanges := gen.provenBufferRange
		savedSoaRanges := gen.provenSoaRange
		if versioned {
			ranges := make(map[string]string, len(savedRanges)+len(proven))
			for k, v := range savedRanges {
				ranges[k] = v
			}
			for _, b := range proven {
				ranges[b] = loopVar
			}
			gen.provenBufferRange = ranges

			soaRanges := make(map[string]string, len(savedSoaRanges)+len(provenSoa))
			for k, v := range savedSoaRanges {
				soaRanges[k] = v
			}
			for k := range provenSoa {
				soaRanges[k] = loopVar
			}
			gen.provenSoaRange = soaRanges
		}
		gen.suppressCrashStores++
		arenaFree := gen.arenaMarksEnabled && !gen.loopBodyMayAllocateArena(body)
		gen.skipNextScopeMark = arenaFree
		if arenaFree {
			gen.arenaFreeRegions++
		}
		gen.enterScope()
		gen.markDeclaredInCurrentScope(loopVar)
		gen.enterLoopScope()
		oldLoopType, hadLoopType := gen.pushLoopVarType(loopVar)
		gen.generateNodeInternal(body, false)
		gen.popLoopVarType(loopVar, oldLoopType, hadLoopType)
		gen.exitLoopScope()
		cleanup := gen.exitScope()
		if cleanup != "" {
			gen.output.WriteString(cleanup)
		}
		gen.suppressCrashStores--
		if arenaFree {
			gen.arenaFreeRegions--
		}
		gen.provenBufferRange = savedRanges
		gen.provenSoaRange = savedSoaRanges
		gen.indent--
	} else {
		// Old patterns - generate anonymous loop variable
		loopVar = fmt.Sprintf("__loop_i_%d", gen.varCounter)
		gen.varCounter++

		// Push loop counter onto stack
		gen.loopCounters = append(gen.loopCounters, loopVar)

		if len(node.Children) == 1 {
			// Pattern 1: Constant range (loop:0 to 10)
			startVal := node.Value
			endVal := node.DataType

			gen.output.WriteString("for (int ")
			gen.output.WriteString(loopVar)
			gen.output.WriteString(" = ")
			gen.output.WriteString(startVal)
			gen.output.WriteString("; ")
			gen.output.WriteString(loopVar)
			gen.output.WriteString(" <= ")
			gen.output.WriteString(endVal)
			gen.output.WriteString("; ")
			gen.output.WriteString(loopVar)
			gen.output.WriteString("++) {\n")

			gen.indent++
			gen.enterScope()
			gen.markDeclaredInCurrentScope(loopVar)
			gen.enterLoopScope()
			gen.generateNodeInternal(node.Children[0], false)
			gen.exitLoopScope()
			cleanup := gen.exitScope()
			if cleanup != "" {
				gen.output.WriteString(cleanup)
			}
			gen.indent--
		} else {
			// Pattern 2: Variable range (loop:start to end)
			gen.output.WriteString("for (int ")
			gen.output.WriteString(loopVar)
			gen.output.WriteString(" = ")
			gen.generateNode(node.Children[0])
			gen.output.WriteString("; ")
			gen.output.WriteString(loopVar)
			gen.output.WriteString(" <= ")
			gen.generateNode(node.Children[1])
			gen.output.WriteString("; ")
			gen.output.WriteString(loopVar)
			gen.output.WriteString("++) {\n")

			gen.indent++
			gen.enterScope()
			gen.markDeclaredInCurrentScope(loopVar)
			gen.enterLoopScope()
			gen.generateNodeInternal(node.Children[2], false)
			gen.exitLoopScope()
			cleanup := gen.exitScope()
			if cleanup != "" {
				gen.output.WriteString(cleanup)
			}
			gen.indent--
		}

		// Pop loop counter from stack
		gen.loopCounters = gen.loopCounters[:len(gen.loopCounters)-1]
	}

	gen.writeIndent()
	gen.output.WriteString("}\n")
	if versioned {
		// Close the guard block opened for the materialized bounds.
		gen.writeIndent()
		gen.output.WriteString("}\n")
	}
	gen.emitLoopEndLabel()
}

func (gen *CodeGenerator) generateForLoop(node *ahoy.ASTNode) {
	// For now, treat it like ForCountLoop
	gen.generateForCountLoop(node)
}

func (gen *CodeGenerator) generateForCountLoop(node *ahoy.ASTNode) {
	gen.writeIndent()

	// Check patterns:
	// Pattern 1: Children[0] is identifier, Children[1] is start value, Children[2] is body (loop i:start:)
	// Pattern 2: Children[0] is identifier, Children[1] is start (0), Children[2] is body (loop i: or loop i do)
	// Pattern 3: Children[0] is body only (loop: or loop do - infinite loop without variable)

	if len(node.Children) == 3 && node.Children[0].Type == ahoy.NODE_IDENTIFIER {
		// Pattern 1 or 2: loop i:start: (forever loop with explicit variable and start value)
		loopVar := node.Children[0].Value

		// Use block scope to avoid variable redeclaration
		gen.output.WriteString("{\n")
		gen.indent++
		gen.enterScope()
		gen.writeIndent()

		gen.output.WriteString("int ")
		gen.output.WriteString(loopVar)
		gen.output.WriteString(" = ")
		gen.generateNode(node.Children[1])
		gen.output.WriteString(";\n")
		gen.writeIndent()
		gen.output.WriteString("for (; ; ")
		gen.output.WriteString(loopVar)
		gen.output.WriteString("++) {\n")

		gen.indent++
		gen.enterScope()
		gen.markDeclaredInCurrentScope(loopVar)
		gen.enterLoopScope()
		oldLoopType, hadLoopType := gen.pushLoopVarType(loopVar)
		gen.generateNodeInternal(node.Children[2], false)
		gen.popLoopVarType(loopVar, oldLoopType, hadLoopType)
		gen.exitLoopScope()
		cleanup := gen.exitScope()
		if cleanup != "" {
			gen.output.WriteString(cleanup)
		}
		gen.indent--

		gen.writeIndent()
		gen.output.WriteString("}\n")

		outerCleanup := gen.exitScope()
		if outerCleanup != "" {
			gen.output.WriteString(outerCleanup)
		}
		gen.indent--
		gen.writeIndent()
		gen.output.WriteString("}\n")
		gen.emitLoopEndLabel()
	} else if len(node.Children) == 2 && node.Children[0].Type == ahoy.NODE_IDENTIFIER {
		// Old pattern: loop i do (forever loop with explicit variable starting at 0)
		loopVar := node.Children[0].Value

		// Use block scope to avoid variable redeclaration
		gen.output.WriteString("{\n")
		gen.indent++
		gen.enterScope()
		gen.writeIndent()

		gen.output.WriteString("int ")
		gen.output.WriteString(loopVar)
		gen.output.WriteString(" = 0;\n")
		gen.writeIndent()
		gen.output.WriteString("for (; ; ")
		gen.output.WriteString(loopVar)
		gen.output.WriteString("++) {\n")

		gen.indent++
		gen.enterScope()
		gen.markDeclaredInCurrentScope(loopVar)
		gen.enterLoopScope()
		oldLoopType, hadLoopType := gen.pushLoopVarType(loopVar)
		gen.generateNodeInternal(node.Children[1], false)
		gen.popLoopVarType(loopVar, oldLoopType, hadLoopType)
		gen.exitLoopScope()
		cleanup := gen.exitScope()
		if cleanup != "" {
			gen.output.WriteString(cleanup)
		}
		gen.indent--

		gen.writeIndent()
		gen.output.WriteString("}\n")

		outerCleanup := gen.exitScope()
		if outerCleanup != "" {
			gen.output.WriteString(outerCleanup)
		}
		gen.indent--
		gen.writeIndent()
		gen.output.WriteString("}\n")
		gen.emitLoopEndLabel()
	} else if len(node.Children) == 1 || node.Value == "0" {
		// Pattern 3: Forever loop without explicit variable (loop: or loop do)
		gen.output.WriteString("for (;;) {\n")

		gen.indent++
		gen.enterScope()
		gen.enterLoopScope()
		gen.generateNodeInternal(node.Children[0], false)
		gen.exitLoopScope()
		cleanup := gen.exitScope()
		if cleanup != "" {
			gen.output.WriteString(cleanup)
		}
		gen.indent--

		gen.writeIndent()
		gen.output.WriteString("}\n")
		gen.emitLoopEndLabel()
	} else {
		// Old syntax: standard for loop with init/condition/update
		gen.output.WriteString("for (")

		// Init - with variable declaration
		gen.generateAssignmentForFor(node.Children[0])
		gen.output.WriteString("; ")

		// Condition
		gen.generateNode(node.Children[1])
		gen.output.WriteString("; ")

		// Update - without variable declaration, just assignment
		gen.generateAssignmentForUpdate(node.Children[2])

		gen.output.WriteString(") {\n")

		gen.indent++
		gen.enterScope()
		gen.enterLoopScope()
		gen.generateNodeInternal(node.Children[3], false)
		gen.exitLoopScope()
		cleanup := gen.exitScope()
		if cleanup != "" {
			gen.output.WriteString(cleanup)
		}
		gen.indent--

		gen.writeIndent()
		gen.output.WriteString("}\n")
		gen.emitLoopEndLabel()
	}
}

func (gen *CodeGenerator) generateAssignmentForFor(node *ahoy.ASTNode) {
	if node.Type == ahoy.NODE_ASSIGNMENT {
		// Type inference
		valueNode := node.Children[0]
		varType := gen.inferType(valueNode)
		gen.variables[node.Value] = varType

		cType := gen.mapType(varType)
		gen.output.WriteString(cType)
		gen.output.WriteString(" ")
		gen.output.WriteString(node.Value)
		gen.output.WriteString(" = ")
		gen.generateNode(valueNode)
	}
}

func (gen *CodeGenerator) generateAssignmentForUpdate(node *ahoy.ASTNode) {
	if node.Type == ahoy.NODE_ASSIGNMENT {
		// Just assignment, no declaration
		gen.output.WriteString(node.Value)
		gen.output.WriteString(" = ")
		gen.generateNode(node.Children[0])
	}
}

func (gen *CodeGenerator) generateForInArrayLoop(node *ahoy.ASTNode) {
	gen.writeIndent()

	// node.Children[0] is element variable name
	// node.Children[1] is array/string expression
	// node.Children[2] is body

	elementVar := node.Children[0].Value
	iterableExpr := node.Children[1]

	// Check if we're iterating over a string
	iterableType := gen.inferType(iterableExpr)

	if iterableType == "char*" || iterableType == "string" {
		// String iteration - iterate over characters
		iterableName := gen.nodeToString(iterableExpr)
		loopVar := fmt.Sprintf("__loop_i_%d", gen.varCounter)
		gen.varCounter++

		gen.output.WriteString("for (int ")
		gen.output.WriteString(loopVar)
		gen.output.WriteString(" = 0; ")
		gen.output.WriteString(iterableName)
		gen.output.WriteString("[")
		gen.output.WriteString(loopVar)
		gen.output.WriteString("] != '\\0'; ")
		gen.output.WriteString(loopVar)
		gen.output.WriteString("++) {\n")

		gen.indent++
		gen.enterScope()
		gen.markDeclaredInCurrentScope(elementVar)
		gen.enterLoopScope()
		gen.writeIndent()

		gen.output.WriteString("char ")
		gen.output.WriteString(elementVar)
		gen.output.WriteString(" = ")
		gen.output.WriteString(iterableName)
		gen.output.WriteString("[")
		gen.output.WriteString(loopVar)
		gen.output.WriteString("];\n")

		// Register loop variable for type inference
		oldType := gen.variables[elementVar]
		gen.variables[elementVar] = "char"

		gen.generateNodeInternal(node.Children[2], false)

		// Restore old type
		if oldType != "" {
			gen.variables[elementVar] = oldType
		} else {
			delete(gen.variables, elementVar)
		}

		gen.exitLoopScope()
		cleanup := gen.exitScope()
		if cleanup != "" {
			gen.output.WriteString(cleanup)
		}
		gen.indent--

		gen.writeIndent()
		gen.output.WriteString("}\n")
		gen.emitLoopEndLabel()
	} else {
		// Array iteration
		loopVar := fmt.Sprintf("__loop_i_%d", gen.varCounter)
		gen.varCounter++

		arrayName := gen.nodeToString(iterableExpr)

		// AhoyArray uses 'length', not 'size'
		gen.output.WriteString("for (int ")
		gen.output.WriteString(loopVar)
		gen.output.WriteString(" = 0; ")
		gen.output.WriteString(loopVar)
		gen.output.WriteString(" < ")
		gen.output.WriteString(arrayName)
		gen.output.WriteString("->length; ")
		gen.output.WriteString(loopVar)
		gen.output.WriteString("++) {\n")

		gen.indent++
		gen.enterScope()
		gen.markDeclaredInCurrentScope(elementVar)
		gen.enterLoopScope()
		gen.writeIndent()

		// Determine element type
		elementType := "int"
		cElementType := "int"
		isStructValue := false

		// Check if we know the element type for this array
		if iterableExpr.Type == ahoy.NODE_IDENTIFIER {
			arrayVarName := iterableExpr.Value
			if elemType, exists := gen.arrayElementTypes[arrayVarName]; exists {
				elementType = elemType
				cElementType = gen.mapType(elemType)

				// For struct types stored by value (not pointer), we need special handling
				// Check if it's a known struct OR if it looks like a struct type (external C structs)
				_, isDefinedStruct := gen.structs[elementType]
				isExternalStruct := !strings.HasSuffix(cElementType, "*") &&
					cElementType != "int" &&
					cElementType != "double" &&
					cElementType != "char*" &&
					cElementType != "void" &&
					cElementType != "bool" &&
					len(cElementType) > 0 &&
					unicode.IsUpper(rune(cElementType[0]))

				if isDefinedStruct || isExternalStruct {
					isStructValue = true
					// Don't add * here - we'll handle it in the cast
				}
			} else {
				// Try to infer from variable type (e.g., array[FloatingText])
				varType := gen.inferType(iterableExpr)
				if strings.HasPrefix(varType, "array[") && strings.HasSuffix(varType, "]") {
					elemType := varType[6 : len(varType)-1]
					elementType = elemType
					cElementType = gen.mapType(elemType)

					// Check if it's a struct type
					_, isDefinedStruct := gen.structs[elementType]
					isExternalStruct := !strings.HasSuffix(cElementType, "*") &&
						cElementType != "int" &&
						cElementType != "double" &&
						cElementType != "char*" &&
						cElementType != "void" &&
						cElementType != "bool" &&
						len(cElementType) > 0 &&
						unicode.IsUpper(rune(cElementType[0]))

					if isDefinedStruct || isExternalStruct {
						isStructValue = true
					}
				}
			}
		}

		// Generate appropriate cast based on element type
		if isStructValue {
			// For struct values: cast to pointer, then dereference
			// struct values are stored as pointers internally
			gen.output.WriteString(cElementType)
			gen.output.WriteString(" ")
			gen.output.WriteString(elementVar)
			gen.output.WriteString(" = *(")
			gen.output.WriteString(cElementType)
			gen.output.WriteString("*)(intptr_t)")
			gen.output.WriteString(arrayName)
			gen.output.WriteString("->data[")
			gen.output.WriteString(loopVar)
			gen.output.WriteString("];\n")
		} else if gen.isHeapAllocatedType(elementType) || strings.Contains(cElementType, "*") {
			// For pointers (strings, etc.), cast through intptr_t to pointer
			gen.output.WriteString(cElementType)
			gen.output.WriteString(" ")
			gen.output.WriteString(elementVar)
			gen.output.WriteString(" = (")
			gen.output.WriteString(cElementType)
			gen.output.WriteString(")(intptr_t)")
			gen.output.WriteString(arrayName)
			gen.output.WriteString("->data[")
			gen.output.WriteString(loopVar)
			gen.output.WriteString("];\n")
		} else {
			// For primitives, cast through intptr_t to the appropriate type
			gen.output.WriteString(cElementType)
			gen.output.WriteString(" ")
			gen.output.WriteString(elementVar)
			gen.output.WriteString(" = (")
			gen.output.WriteString(cElementType)
			gen.output.WriteString(")(intptr_t)")
			gen.output.WriteString(arrayName)
			gen.output.WriteString("->data[")
			gen.output.WriteString(loopVar)
			gen.output.WriteString("];\n")
		}

		// Register loop variable for type inference
		// For struct types, store the pointer type
		oldType := gen.variables[elementVar]
		if _, isStruct := gen.structs[elementType]; isStruct {
			gen.variables[elementVar] = cElementType
		} else {
			gen.variables[elementVar] = elementType
		}

		gen.generateNodeInternal(node.Children[2], false)

		// Restore old type
		if oldType != "" {
			gen.variables[elementVar] = oldType
		} else {
			delete(gen.variables, elementVar)
		}

		gen.exitLoopScope()
		cleanup := gen.exitScope()
		if cleanup != "" {
			gen.output.WriteString(cleanup)
		}
		gen.indent--

		gen.writeIndent()
		gen.output.WriteString("}\n")
		gen.emitLoopEndLabel()
	}
}

func (gen *CodeGenerator) generateForInDictLoop(node *ahoy.ASTNode) {
	gen.writeIndent()

	// node.Children[0] is key variable name
	// node.Children[1] is value variable name
	// node.Children[2] is dict expression
	// node.Children[3] is body

	keyVar := node.Children[0].Value
	valueVar := node.Children[1].Value
	dictExpr := node.Children[2]

	// Generate unique loop counters
	bucketVar := fmt.Sprintf("__bucket_%d", gen.varCounter)
	entryVar := fmt.Sprintf("__entry_%d", gen.varCounter)
	gen.varCounter++

	dictName := gen.nodeToString(dictExpr)

	// Check if we need to cast (for generic/any parameters)
	dictType := gen.inferType(dictExpr)
	dictRef := dictName
	if dictType == "generic" || dictType == "any" {
		dictRef = "((HashMap*)" + dictName + ")"
	}

	// Iterate through hash map buckets
	gen.output.WriteString("for (int ")
	gen.output.WriteString(bucketVar)
	gen.output.WriteString(" = 0; ")
	gen.output.WriteString(bucketVar)
	gen.output.WriteString(" < ")
	gen.output.WriteString(dictRef)
	gen.output.WriteString("->capacity; ")
	gen.output.WriteString(bucketVar)
	gen.output.WriteString("++) {\n")

	gen.indent++
	gen.enterScope()
	gen.markDeclaredInCurrentScope(keyVar)
	gen.enterLoopScope()
	gen.writeIndent()
	gen.output.WriteString("HashMapEntry* ")
	gen.output.WriteString(entryVar)
	gen.output.WriteString(" = ")
	gen.output.WriteString(dictRef)
	gen.output.WriteString("->buckets[")
	gen.output.WriteString(bucketVar)
	gen.output.WriteString("];\n")

	gen.writeIndent()
	gen.output.WriteString("while (")
	gen.output.WriteString(entryVar)
	gen.output.WriteString(" != NULL) {\n")

	gen.indent++
	gen.enterScope()
	gen.markDeclaredInCurrentScope(valueVar)
	gen.enterInnerLoopScope() // Inner traversal loop: halt/next target the enclosing user loop
	gen.writeIndent()
	gen.output.WriteString("const char* ")
	gen.output.WriteString(keyVar)
	gen.output.WriteString(" = ")
	gen.output.WriteString(entryVar)
	gen.output.WriteString("->key;\n")

	// Try to infer the dict value type from the dict variable
	valueType := "" // Will determine based on dict type
	valueCType := ""
	hasKnownType := false

	// Check if dict variable has a known type like dict<string,string>
	if dictExpr.Type == ahoy.NODE_IDENTIFIER {
		dictVarName := dictExpr.Value
		var dictVarType string
		if varType, exists := gen.variables[dictVarName]; exists {
			dictVarType = varType
		} else if varType, exists := gen.functionVars[dictVarName]; exists {
			dictVarType = varType
		}

		// Check if it's a typed dict
		if strings.HasPrefix(dictVarType, "dict<") || strings.HasPrefix(dictVarType, "dict[") {
			// Extract value type
			startIdx := strings.IndexAny(dictVarType, "<[")
			endIdx := strings.LastIndexAny(dictVarType, ">]")
			if startIdx >= 0 && endIdx > startIdx {
				types := dictVarType[startIdx+1 : endIdx]
				parts := strings.Split(types, ",")
				if len(parts) == 2 {
					valueType = strings.TrimSpace(parts[1])
					valueCType = gen.mapType(valueType)
					hasKnownType = true
				}
			}
		}
	}

	// Save old types before registering loop variables
	oldKeyType, _ := gen.variables[keyVar]
	oldValType, _ := gen.variables[valueVar]
	// For typed dicts, use the specific type
	// For untyped dicts (object literals), use intptr_t (can be cast to arrays/dicts/etc)
	if hasKnownType {
		gen.writeIndent()
		gen.output.WriteString(valueCType)
		gen.output.WriteString(" ")
		gen.output.WriteString(valueVar)
		gen.output.WriteString(" = (")
		gen.output.WriteString(valueCType)
		gen.output.WriteString(")")
		gen.output.WriteString(entryVar)
		gen.output.WriteString("->value;\n")

		// Register loop variables
		gen.variables[keyVar] = "char*"
		gen.variables[valueVar] = valueType
	} else {
		// For untyped dicts, expose value as intptr_t which can be cast as needed
		gen.writeIndent()
		gen.output.WriteString("intptr_t ")
		gen.output.WriteString(valueVar)
		gen.output.WriteString(" = (intptr_t)")
		gen.output.WriteString(entryVar)
		gen.output.WriteString("->value;\n")

		// Register loop variables
		gen.variables[keyVar] = "char*"
		gen.variables[valueVar] = "intptr_t"

		// An untyped dict value has no static type: it may hold an integer or a
		// pointer. Formatting it as a string would dereference an integer and
		// crash, so remember an expression that consults the entry's runtime type
		// instead. The key is a variable here, not a literal.
		gen.dictLoopValueExpr[valueVar] = fmt.Sprintf("format_dict_value(%s, %s)", dictName, keyVar)
	}

	gen.generateNodeInternal(node.Children[3], false)

	// Restore old types (cleanup)
	if oldKeyType != "" {
		gen.variables[keyVar] = oldKeyType
	} else {
		delete(gen.variables, keyVar)
	}
	if oldValType != "" {
		gen.variables[valueVar] = oldValType
	} else {
		delete(gen.variables, valueVar)
	}
	delete(gen.dictLoopValueExpr, valueVar)

	gen.writeIndent()
	gen.output.WriteString(entryVar)
	gen.output.WriteString(" = ")
	gen.output.WriteString(entryVar)
	gen.output.WriteString("->next;\n")

	gen.exitInnerLoopScope() // Exit inner traversal loop
	innerCleanup := gen.exitScope()
	if innerCleanup != "" {
		gen.output.WriteString(innerCleanup)
	}
	gen.indent--

	gen.writeIndent()
	gen.output.WriteString("}\n")

	gen.exitLoopScope() // Exit outer loop scope
	outerCleanup := gen.exitScope()
	if outerCleanup != "" {
		gen.output.WriteString(outerCleanup)
	}
	gen.indent--

	gen.writeIndent()
	gen.output.WriteString("}\n")
	gen.emitLoopEndLabel()
}

func (gen *CodeGenerator) generateReturnStatement(node *ahoy.ASTNode) {
	defer func() { gen.inReturnExpr = false }()
	// A struct returned across a call boundary owns its string fields. Mark
	// them so an object-literal return duplicates borrowed sources (a sum
	// constructor's parameter, a literal, ...). Without this, pushing a
	// constructor result into an array stored a borrowed string and array
	// teardown freed it (double free / munmap_chunk).
	savedOwned := gen.pendingOwnedLiteralFields
	defer func() { gen.pendingOwnedLiteralFields = savedOwned }()
	if savedOwned == nil && len(node.Children) == 1 {
		if lit := node.Children[0]; lit != nil && lit.Type == ahoy.NODE_OBJECT_LITERAL && lit.Value != "" {
			// Only fields the return literal actually sets need duplication.
			// Marking every string field would strdup inactive sum payloads
			// (e.g. NUM's unused text) and leak them, because teardown skips
			// empty strings.
			owned := make(map[string]bool)
			for _, prop := range lit.Children {
				if prop == nil || prop.Type != ahoy.NODE_OBJECT_PROPERTY {
					continue
				}
				if gen.structFieldIsString(lit.Value, prop.Value) {
					owned[prop.Value] = true
				}
			}
			if len(owned) > 0 {
				gen.pendingOwnedLiteralFields = owned
			}
		}
	}
	// A return leaves the function, so it also has to leave (join) the
	// implicit wait group before any value is evaluated or cleaned up.
	if gen.currentGoGroupVar != "" {
		gen.writeIndent()
		gen.output.WriteString("ahoy_go_leave();\n")
	}
	gen.inReturnExpr = true
	// Mark storage that escapes through the return value: bare names, values
	// stored into returned literals, and ternary branches. Reads of primitives
	// (lengths, indices, arithmetic) do not transfer ownership, so the scope
	// cleanups below can free those locals before returning.
	if len(node.Children) > 0 {
		for _, child := range node.Children {
			gen.markReturnedValue(child)
		}
		// Transitive stored dependencies (aliases of aliases, select
		// branches): an escaping value protects its ultimate owners.
		for _, child := range node.Children {
			gen.markValueDeps(child)
		}
		// Ownership propagation (Phase 3): returning an array variable
		// that owns string elements transfers piece ownership to the
		// caller by reference. Recorded per function for CALL-site pickup.
		for _, child := range node.Children {
			if child != nil && child.Type == ahoy.NODE_IDENTIFIER && gen.heapArrayOwnsStrings[child.Value] {
				if gen.currentAhoyFunction != "" {
					gen.funcReturnsOwnedStrings[gen.currentAhoyFunction] = true
				}
			}
		}
	}

	// Names read by the return value itself. The cleanups below run before
	// the `return` statement evaluates it, so without care they would free
	// storage the value still reads.
	returnMentioned := map[string]bool{}
	for _, child := range node.Children {
		collectDeferredIdents(child, returnMentioned)
		// Legacy textual f-strings keep interpolations in Value, not in
		// Children, so the walk above misses them. Modern f-strings carry
		// real child nodes and are already covered.
		if child.Type == ahoy.NODE_F_STRING && len(child.Children) == 0 {
			for _, name := range fstringLeadingIdentifiers(child.Value) {
				returnMentioned[name] = true
			}
		}
	}
	// Arena values read by the return expression must be evaluated before
	// the function-entry rewind below: the rewind reclaims them, so
	// generating the expression after it would read freed memory
	// (use-after-free). Force the stash-temp path for those.
	mentionsArena := false
	for name := range returnMentioned {
		if gen.varAllocClass[name] == AllocArena {
			mentionsArena = true
			break
		}
	}

	// Single-value returns with a known C type stash the value in a temp
	// first when a cleanup would otherwise free a variable it reads.
	// (Multi-value and switch returns keep the direct shape; their mentioned
	// names stay protected by the leak-safe skip in the cleanup loop.)
	needTemp := len(node.Children) == 1 && !gen.currentFunctionHasMultiReturn &&
		node.Children[0].Type != ahoy.NODE_SWITCH_STATEMENT &&
		gen.currentFunctionReturnType != "" && gen.currentFunctionReturnType != "void" &&
		(gen.returnWouldFreeMentioned(returnMentioned) || mentionsArena)
	tmpVar := ""
	if needTemp {
		tmpVar = fmt.Sprintf("__ret_%d", gen.varCounter)
		gen.varCounter++
		gen.writeIndent()
		gen.output.WriteString("{\n")
		gen.indent++
		gen.writeIndent()
		gen.output.WriteString(gen.currentFunctionReturnType)
		gen.output.WriteString(" ")
		gen.output.WriteString(tmpVar)
		gen.output.WriteString(" = ")
		gen.generateNode(node.Children[0])
		gen.output.WriteString(";\n")
	}

	// Free heap locals live at this return. Auto-free entries are appended
	// only at function end, so without this an early return leaks everything
	// declared above it. Cleanups run deepest-scope first, skipping escaped,
	// manually freed and already-freed variables (mirroring exitScope). No
	// marks are set: this code runs only on the exiting path, while later
	// block and function ends still clean up for paths that fall through.
	for depth := gen.scopeDepth; depth >= 0; depth-- {
		varsAtScope, exists := gen.scopeAllocations[depth]
		if !exists {
			continue
		}
		sortedVars := make([]string, len(varsAtScope))
		copy(sortedVars, varsAtScope)
		sort.Strings(sortedVars)
		for i := len(sortedVars) - 1; i >= 0; i-- {
			varName := sortedVars[i]
			if gen.escapingVars[varName] || gen.manuallyFreedVars[varName] || gen.autoFreedVars[varName] {
				continue
			}
			// Names mentioned in still-pending defers must outlive them;
			// the flush below runs those defers before returning.
			if gen.deferredUsers[varName] {
				continue
			}
			// Without a stash temp, names the return value reads must also
			// survive until the `return` statement evaluates it below.
			// (With a temp the value is already computed, so free them.)
			if !needTemp && returnMentioned[varName] {
				continue
			}
			varType := gen.heapVarTypes[varName]
			if varType == "" {
				continue
			}
			if freeCode := gen.generateFreeCodeForVar(varName, varType); freeCode != "" {
				gen.output.WriteString(freeCode)
			}
		}
	}

	// Execute deferred statements in LIFO order before return
	if len(gen.deferredStatements) > 0 {
		for i := len(gen.deferredStatements) - 1; i >= 0; i-- {
			gen.output.WriteString(gen.deferredStatements[i].code)
		}
		// Clear deferred statements so they don't execute again at function end
		gen.deferredStatements = nil
		// All pending deferrals ran: their names need no more protection.
		gen.deferredUsers = make(map[string]bool)
	}

	// Watermark rewind before returning (phase 2). With routing off this
	// is a no-op on live data; with routing on, temp eval must already
	// have happened (needTemp forced when Arena names are mentioned).
	if gen.arenaMarksEnabled {
		gen.writeIndent()
		gen.output.WriteString("ahoy_arena_rewind(__ahoy_frame_arena, __ahoy_marks[0]);\n")
	}

	if needTemp {
		gen.writeIndent()
		gen.output.WriteString("return ")
		gen.output.WriteString(tmpVar)
		gen.output.WriteString(";\n")
		gen.indent--
		gen.writeIndent()
		gen.output.WriteString("}\n")
		return
	}

	gen.writeIndent()
	// `return switch x: ...` — a switch assigns per case rather than producing
	// a value, so it is evaluated into a temporary which is then returned.
	// This is handled before the `return` prefix is written, and mirrors the
	// supported `out: T = switch...; return out` shape. Ends with a newline
	// instead of the `;` a plain `return expr;` takes.
	if len(node.Children) == 1 && node.Children[0].Type == ahoy.NODE_SWITCH_STATEMENT {
		switchNode := node.Children[0]
		tmpVar := fmt.Sprintf("__switch_ret_%d", gen.varCounter)
		gen.varCounter++
		gen.output.WriteString("{\n")
		gen.indent++
		gen.writeIndent()
		gen.output.WriteString(gen.switchResultType(switchNode))
		gen.output.WriteString(" ")
		gen.output.WriteString(tmpVar)
		gen.output.WriteString(";\n")
		gen.generateSwitchExpression(switchNode, tmpVar)
		gen.writeIndent()
		gen.output.WriteString("return ")
		gen.output.WriteString(tmpVar)
		gen.output.WriteString(";\n")
		gen.indent--
		gen.writeIndent()
		gen.output.WriteString("}\n")
		return
	}
	gen.output.WriteString("return")
	if len(node.Children) > 0 {
		gen.output.WriteString(" ")
		// Handle multiple return values
		if len(node.Children) > 1 && gen.currentFunctionHasMultiReturn {
			// Multiple returns - return a struct literal with correct type
			gen.output.WriteString("(")
			gen.output.WriteString(gen.currentFunctionReturnType)
			gen.output.WriteString("){")

			// Get the return types for casting
			returnTypes, hasReturnTypes := gen.functionReturnTypes[gen.currentFunction]

			for i, child := range node.Children {
				if i > 0 {
					gen.output.WriteString(", ")
				}
				gen.output.WriteString(".ret")
				gen.output.WriteString(strconv.Itoa(i))
				gen.output.WriteString(" = ")

				// If this return type is generic/any (intptr_t) and value is string, cast
				if hasReturnTypes && i < len(returnTypes) && (returnTypes[i] == "generic" || returnTypes[i] == "any") {
					childType := gen.inferType(child)
					if childType == "string" || childType == "char*" || childType == "const char*" {
						gen.output.WriteString("(intptr_t)")
					}
				}

				// Owned-read element returned: duplicate so the caller
				// owns a copy (the local array frees its piece on exit).
				// Phase 2 fix: string literals in multi-return must be owned
				// too (single-return already strdup'd). Without this the caller
				// frees a static ("", "missing file") -> invalid pointer.
				if gen.ownedReadNeedsDup(child) {
					gen.output.WriteString("strdup(")
					gen.generateNode(child)
					gen.output.WriteString(")")
				} else if hasReturnTypes && i < len(returnTypes) && returnTypes[i] == "string" && (child.Type == ahoy.NODE_STRING || child.Type == ahoy.NODE_RAW_STRING) {
					gen.output.WriteString("strdup(")
					gen.generateNode(child)
					gen.output.WriteString(")")
				} else if hasReturnTypes && i < len(returnTypes) && returnTypes[i] == "char" {
					gen.generateCharSlot(child)
				} else {
					gen.generateNode(child)
				}
			}
			gen.output.WriteString("}")
		} else if len(node.Children) == 1 && gen.ownedReadNeedsDup(node.Children[0]) &&
			gen.returnTypeCanHoldString() {
			// Owned-read element returned: duplicate so the caller owns
			// a copy (the local array frees its piece on exit).
			gen.output.WriteString("strdup(")
			gen.generateNode(node.Children[0])
			gen.output.WriteString(")")
		} else if len(node.Children) == 1 && node.Children[0].Type == ahoy.NODE_IDENTIFIER &&
			gen.varAllocClass[node.Children[0].Value] == AllocArena && gen.returnTypeCanHoldString() {
			// Arena string returned: promote to Owned so the caller
			// owns a copy (the function rewind would otherwise free it).
			gen.output.WriteString("strdup(")
			gen.generateNode(node.Children[0])
			gen.output.WriteString(")")
		} else if len(node.Children) == 1 && node.Children[0].Type == ahoy.NODE_STRING &&
			gen.returnTypeCanHoldString() {
			// String literal returned: v1 return contract says every
			// returned string is Owned. Promote the static literal so the
			// caller may free it (and so it cannot dangle).
			gen.output.WriteString("strdup(")
			gen.generateNode(node.Children[0])
			gen.output.WriteString(")")
		} else if len(node.Children) == 1 && node.Children[0].Type == ahoy.NODE_IDENTIFIER &&
			gen.returnTypeCanHoldString() {
			v := node.Children[0].Value
			vt := ""
			if t, ok := gen.functionVars[v]; ok {
				vt = t
			} else if t, ok := gen.variables[v]; ok {
				vt = t
			} else if t, ok := gen.heapVarTypes[v]; ok {
				vt = t
			}
			isStr := isStringLikeType(vt) || vt == "" || vt == "unknown" || vt == "any" || vt == "generic"
			// Job-task functions receive Owned args: return them without
			// an extra copy (the submit-side strdup owns the allocation).
			isJobTaskParam := gen.jobTaskFunctions[gen.currentFunction] && gen.functionParameters[v]
			if isStr && gen.varAllocClass[v] != AllocOwned && !isJobTaskParam {
				if gen.stringReturnOwnedLocally(v) {
					// A local heap string is owned here and no alias is freed
					// on this path (markValueDeps protects them), so transfer
					// it: the caller frees it. Copying here leaked the local
					// (the escaping mark skipped its cleanup).
					gen.generateNode(node.Children[0])
				} else {
					// Borrowed (parameter/static/arena): promote to Owned.
					gen.output.WriteString("strdup(")
					gen.generateNode(node.Children[0])
					gen.output.WriteString(")")
				}
			} else {
				gen.generateNode(node.Children[0])
			}
		} else if len(node.Children) == 1 && node.Children[0].Type == ahoy.NODE_IDENTIFIER &&
			gen.varAllocClass[node.Children[0].Value] == AllocArena {
			v := node.Children[0].Value
			vt := ""
			if t, ok := gen.functionVars[v]; ok {
				vt = t
			} else if t, ok := gen.variables[v]; ok {
				vt = t
			} else if t, ok := gen.heapVarTypes[v]; ok {
				vt = t
			}
			if strings.HasPrefix(vt, "array") {
				// Arena array returned: clone to Owned (shell + data).
				gen.output.WriteString("({ AhoyArray* __src = ")
				gen.generateNode(node.Children[0])
				gen.output.WriteString("; AhoyArray* __dst = malloc(sizeof(AhoyArray)); ")
				gen.output.WriteString("__dst->length = __src->length; __dst->capacity = __src->capacity; ")
				gen.output.WriteString("__dst->is_typed = __src->is_typed; __dst->element_type = __src->element_type; ")
				gen.output.WriteString("__dst->data = malloc((__src->capacity > 0 ? __src->capacity : 1) * sizeof(intptr_t)); ")
				gen.output.WriteString("memcpy(__dst->data, __src->data, __src->length * sizeof(intptr_t)); ")
				gen.output.WriteString("__dst->types = malloc((__src->capacity > 0 ? __src->capacity : 1) * sizeof(AhoyValueType)); ")
				gen.output.WriteString("memcpy(__dst->types, __src->types, __src->length * sizeof(AhoyValueType)); __dst; })")
			} else {
				gen.generateNode(node.Children[0])
			}
		} else if len(node.Children) == 1 && gen.currentFunctionReturnType == "char" {
			gen.generateCharSlot(node.Children[0])
		} else if len(node.Children) == 1 && gen.returnTypeCanHoldString() &&
			(node.Children[0].Type == ahoy.NODE_ARRAY_ACCESS ||
				node.Children[0].Type == ahoy.NODE_MEMBER_ACCESS ||
				node.Children[0].Type == ahoy.NODE_DICT_ACCESS ||
				node.Children[0].Type == ahoy.NODE_OBJECT_ACCESS) {
			// v1 return contract: returned strings are Owned. Accesses borrow
			// their container's storage, so promote to a fresh copy.
			gen.output.WriteString("strdup(")
			gen.generateNode(node.Children[0])
			gen.output.WriteString(")")
		} else {
			gen.generateNode(node.Children[0])
		}
	}
	gen.output.WriteString(";\n")
}

func (gen *CodeGenerator) generateAssertStatement(node *ahoy.ASTNode) {
	// Generate assert as C assert macro
	gen.includes["assert.h"] = true
	gen.writeIndent()
	gen.output.WriteString("assert(")
	if len(node.Children) > 0 {
		gen.generateNode(node.Children[0])
	}
	gen.output.WriteString(");\n")
}

func (gen *CodeGenerator) generateDeferStatement(node *ahoy.ASTNode) {
	// Collect deferred statements to execute in LIFO order at function end
	if len(node.Children) > 0 {
		// Check if this is a manual defer free
		child := node.Children[0]
		if child.Type == ahoy.NODE_CALL && child.Value == "free" && len(child.Children) > 0 {
			// Track manual defer free
			if child.Children[0].Type == ahoy.NODE_IDENTIFIER {
				varName := child.Children[0].Value
				gen.manuallyFreedVars[varName] = true
			}
		}

		// Generate the deferred statement into a temporary buffer
		savedOutput := gen.output
		gen.output = &strings.Builder{}
		savedIndent := gen.indent
		gen.indent = 0
		savedDeferred := gen.inDeferred
		gen.inDeferred = true

		gen.generateNodeInternal(node.Children[0], true) // Generate as statement

		deferredCode := gen.output.String()
		gen.output = savedOutput
		gen.indent = savedIndent
		gen.inDeferred = savedDeferred

		// Add to deferred statements stack
		// A defer that mentions a loop counter or a nested-block local cannot run
		// at function exit: those names are gone by then. Such a statement runs at
		// the end of the block it was written in, which is where its names still
		// exist. Deferred statements that only mention function-level names keep
		// the documented function-exit behaviour.
		if len(node.Children) > 0 {
			collectDeferredIdents(node.Children[0], gen.deferredUsers)
		}
		gen.deferredStatements = append(gen.deferredStatements, deferredStmt{
			depth:       gen.scopeDepth,
			code:        deferredCode,
			blockScoped: gen.referencesOutOfScopeName(node.Children[0]),
		})
	}
}

// AllocationClass is the single decision point for an allocation's owner
// (unified memory plan, Phase 2). Both the autofree emitter and any future
// arena router must read this; they must never disagree about who frees.
//
//	Value  — stack/registers, copied, no owner (int/float/bool/char, POD).
//	Arena  — region-owned, never individually freed, dies with the region.
//	Owned  — heap, autofree/manual free (default when the owner is unknown).
//	Foreign — C/FFI-owned (textures, retained callbacks), explicit free only.
type AllocationClass int

const (
	AllocValue AllocationClass = iota
	AllocArena
	AllocOwned
	AllocForeign
)

// assignmentTargetCanRetainHeap reports whether storing into target can
// retain heap storage. Primitive-typed targets (int/float/bool/char) hold
// no pointers, so reads flowing into them (total = total + arr->length)
// must NOT mark the read roots escaping — that over-marking leaked every
// loop-local container read into a scalar. Everything else (arrays,
// dicts, strings, structs — struct copies share string/component
// references — any/unknown/generic) is conservative: true.
func (gen *CodeGenerator) assignmentTargetCanRetainHeap(target string) bool {
	if t, ok := gen.functionVars[target]; ok {
		switch t {
		case "int", "float", "double", "bool", "char":
			return false
		}
	}
	if t, ok := gen.variables[target]; ok {
		switch t {
		case "int", "float", "double", "bool", "char":
			return false
		}
	}
	return true
}

// setArrayStringOwnership records whether an array variable owns heap
// string elements. Only split results own pieces today (fresh malloc+memcpy
// per piece). Literals borrow static strings; calls return unknown
// ownership (leak-safe: don't free). Promotion clones references, never
// deep-copies payloads.
func (gen *CodeGenerator) setArrayStringOwnership(varName string, valueNode *ahoy.ASTNode) {
	if valueNode != nil && valueNode.Type == ahoy.NODE_METHOD_CALL && valueNode.Value == "split" {
		gen.heapArrayOwnsStrings[varName] = true
		return
	}
	// fs_list returns a fresh array of fresh name strings: same ownership
	// as split pieces, so scope exit frees the pieces with the shell.
	if valueNode != nil && valueNode.Type == ahoy.NODE_CALL && valueNode.Value == "fs_list" {
		gen.heapArrayOwnsStrings[varName] = true
		return
	}
	delete(gen.heapArrayOwnsStrings, varName)
}

// fieldStoreNeedsDup reports whether a struct-field store must duplicate
// its source: bare identifiers (including parameters) and borrowed
// container reads may die before the struct does, while the struct takes
// no ownership. String literals are duplicated too: struct string fields
// are heap-owned by construction (deep struct-array teardown frees them,
// skipping static "" defaults via the non-empty guard), so a raw static
// would be freed as heap at teardown. Fresh values (concatenations,
// string methods — including dup itself — and owned reads, handled
// elsewhere) are immortal or already duplicated and stay raw. Sources
// that do not read as strings are left alone.
func (gen *CodeGenerator) fieldStoreNeedsDup(valueNode *ahoy.ASTNode) bool {
	if valueNode == nil {
		return false
	}
	switch valueNode.Type {
	case ahoy.NODE_STRING, ahoy.NODE_RAW_STRING:
		// Static literal into an owning field: duplicate so the field
		// holds heap (deep scene teardown frees every string field).
		return true
	case ahoy.NODE_BINARY_OP, ahoy.NODE_CALL,
		ahoy.NODE_OBJECT_LITERAL, ahoy.NODE_ARRAY_LITERAL, ahoy.NODE_DICT_LITERAL:
		return false
	case ahoy.NODE_F_STRING:
		// F-strings are now arena/owned values, not static buffers:
		// a field store must duplicate so the field outlives the statement.
		return true
	case ahoy.NODE_METHOD_CALL:
		// Fresh methods copy; alias methods (getters) borrow — dup those.
		return gen.callAliasKind(valueNode.Value).isAlias
	}
	switch valueNode.Type {
	case ahoy.NODE_IDENTIFIER,
		ahoy.NODE_MEMBER_ACCESS, ahoy.NODE_ARRAY_ACCESS,
		ahoy.NODE_DICT_ACCESS, ahoy.NODE_OBJECT_ACCESS:
		return isStringLikeType(gen.inferType(valueNode))
	}
	return false
}

// isOwnedStringReturningCall reports whether node is a call whose result is
// an owned string (and thus leaks if used inline without a temp).
func (gen *CodeGenerator) isOwnedStringReturningCall(node *ahoy.ASTNode) bool {
	if node == nil {
		return false
	}
	rt := gen.inferType(node)
	if !isStringLikeType(rt) {
		return false
	}
	if node.Type == ahoy.NODE_METHOD_CALL {
		// Methods that return fresh strings (dup, strip, replace, ...).
		return ahoy.FreshStringMethods[node.Value]
	}
	if node.Type != ahoy.NODE_CALL {
		return false
	}
	// User functions whose every string return is caller-owned heap (see
	// funcReturnsOwnedString): wrappers around C calls, ternaries, and
	// switch-expression returns are borrowed and must not be freed.
	if _, known := gen.funcBodies[node.Value]; known {
		return gen.funcReturnsOwnedString(node.Value)
	}
	if gen.userFunctions[node.Value] {
		return true
	}
	// Known owning builtins.
	switch node.Value {
	case "sprintf", "format", "from_code", "errno_str", "time_format",
		"path_join", "path_parent", "path_name", "fs_read_text",
		"clock_string", "cwd", "exe_dir", "ahoy_tasks":
		return true
	}
	return false
}

// exprIsEphemeralOwnedString reports whether valueNode evaluates to a fresh
// heap string with no other owner (concatenation, fresh-returning call or
// method, owned f-string). A store that duplicates such a value must free
// the original after copying; a store that takes ownership outright must
// not.
func (gen *CodeGenerator) exprIsEphemeralOwnedString(node *ahoy.ASTNode) bool {
	if node == nil {
		return false
	}
	switch node.Type {
	case ahoy.NODE_BINARY_OP:
		return node.Value == "+" && isStringLikeType(gen.inferType(node))
	case ahoy.NODE_CALL, ahoy.NODE_METHOD_CALL:
		return gen.isOwnedStringReturningCall(node)
	case ahoy.NODE_F_STRING:
		return gen.isOwnedStringExpr(node)
	}
	return false
}

// emitStringCopy emits an expression that duplicates valueNode into a fresh
// heap string. Ephemeral owned sources are freed after the copy so a
// duplication store does not leak the temporary; owned locals and borrowed
// reads are left to their owners.
func (gen *CodeGenerator) emitStringCopy(valueNode *ahoy.ASTNode) {
	if !gen.exprIsEphemeralOwnedString(valueNode) {
		gen.output.WriteString("strdup(")
		gen.generateNode(valueNode)
		gen.output.WriteString(")")
		return
	}
	src := fmt.Sprintf("__ahoy_sc_src_%d", gen.varCounter)
	dst := fmt.Sprintf("__ahoy_sc_dst_%d", gen.varCounter)
	gen.varCounter++
	gen.output.WriteString("({ char* ")
	gen.output.WriteString(src)
	gen.output.WriteString(" = ")
	gen.generateNode(valueNode)
	gen.output.WriteString("; char* ")
	gen.output.WriteString(dst)
	gen.output.WriteString(" = strdup(")
	gen.output.WriteString(src)
	gen.output.WriteString("); free(")
	gen.output.WriteString(src)
	gen.output.WriteString("); ")
	gen.output.WriteString(dst)
	gen.output.WriteString("; })")
}

// stringArrayElem reports whether the variable's declared type is an
// array of strings, returning the element spelling.
func (gen *CodeGenerator) stringArrayElem(varName string) (string, bool) {
	t, ok := gen.functionVars[varName]
	if !ok {
		t, ok = gen.heapVarTypes[varName]
	}
	if !ok {
		t = gen.variables[varName]
	}
	if !strings.HasPrefix(t, "array[") || !strings.HasSuffix(t, "]") {
		return "", false
	}
	elem := strings.TrimSuffix(strings.TrimPrefix(t, "array["), "]")
	return elem, isStringLikeType(elem)
}

// promoteOwnedStringArrayLiteral makes every string element of a freshly
// assigned literal heap-owned. Fresh values are already owned and the array
// takes them over; borrowed/static values are copied. The caller must set
// heapArrayOwnsStrings so scope exit deep-frees the pieces.
func (gen *CodeGenerator) promoteOwnedStringArrayLiteral(varName string, lit *ahoy.ASTNode) {
	if lit == nil || lit.Type != ahoy.NODE_ARRAY_LITERAL {
		return
	}
	// Literal elements are emitted with inRetainingLiteral=true (see
	// generateArrayLiteral), so evaluate ephemerality under that same
	// context: an f-string element was emitted as ahoy_owned_sprintf
	// (owned, ephemeral — the array takes it over, no copy), while a
	// plain string literal or identifier was emitted raw (borrowed —
	// duplicate). By the time this runs, the deferred reset in
	// generateArrayLiteral has already restored the flag.
	saved := gen.inRetainingLiteral
	gen.inRetainingLiteral = true
	defer func() { gen.inRetainingLiteral = saved }()
	for i, child := range lit.Children {
		if !isStringLikeType(gen.inferType(child)) {
			continue
		}
		if gen.exprIsEphemeralOwnedString(child) {
			continue // the array owns this fresh allocation
		}
		gen.writeIndent()
		fmt.Fprintf(gen.output, "%s->data[%d] = (intptr_t)strdup((char*)(intptr_t)%s->data[%d]);\n",
			varName, i, varName, i)
	}
}

// structFieldIsString reports whether field fieldName of an Ahoy struct is
// a string-like field. Unknown struct/field pairs are false (never retype
// C structs or anonymous layouts).
func (gen *CodeGenerator) structFieldIsString(typeName, fieldName string) bool {
	info := gen.structs[typeName]
	if info == nil {
		info = gen.structs[gen.mapType(typeName)]
	}
	if info == nil {
		return false
	}
	for _, f := range info.Fields {
		if f.Name == fieldName {
			return isStringLikeType(f.AhoyType) || isStringLikeType(f.Type)
		}
	}
	return false
}

// ownPushedStructLiteralFields marks every explicitly-set string field of a
// struct literal pushed into an array as owned, returning the previous
// pending set for the caller to restore after emission. Array teardown
// deep-frees struct string fields unconditionally ("Bell discipline":
// non-empty fields are heap), so borrowed sources (literals, parameters,
// borrowed reads, C calls) must be duplicated here. emitStringCopy is safe
// for every source class: ephemeral owned temps are freed after copying,
// owned locals keep their owner, borrowed values are copied. Without this,
// pushing e.g. Signal{name: "spawn"} or CardData{name: "Goblin"} frees a
// static literal at scope exit (munmap_chunk invalid pointer after the
// window closes). Only push positions use this: transient struct literals
// (call arguments) must stay raw or the copy would leak.
func (gen *CodeGenerator) ownPushedStructLiteralFields(arg *ahoy.ASTNode) map[string]bool {
	saved := gen.pendingOwnedLiteralFields
	if arg == nil || arg.Type != ahoy.NODE_OBJECT_LITERAL || arg.Value == "" {
		return saved
	}
	owned := make(map[string]bool)
	for _, prop := range arg.Children {
		if prop == nil || prop.Type != ahoy.NODE_OBJECT_PROPERTY || len(prop.Children) == 0 {
			continue
		}
		if gen.structFieldIsString(arg.Value, prop.Value) {
			owned[prop.Value] = true
		}
	}
	if len(owned) == 0 {
		return saved
	}
	gen.pendingOwnedLiteralFields = owned
	return saved
}

// prepareOwnedStructLocals pre-scans a function body for local variables
// declared with a typed struct literal and later assigned string fields.
// Those fields are heap-owned from initialization so scope exit can free
// them without ever touching static defaults on a path the store did not
// execute.
func (gen *CodeGenerator) prepareOwnedStructLocals(body *ahoy.ASTNode) {
	gen.ownedStructDecls = make(map[string]map[string]bool)
	gen.ownedStructVars = make(map[string]bool)
	gen.ownedStructFields = make(map[string][]string)
	gen.pendingOwnedLiteralFields = nil

	candidates := make(map[string]*ahoy.ASTNode)
	ambiguous := make(map[string]bool)
	var collect func(*ahoy.ASTNode)
	collect = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_VARIABLE_DECLARATION && len(n.Children) > 0 {
			init := n.Children[0]
			if init != nil && init.Type == ahoy.NODE_OBJECT_LITERAL && init.Value != "" {
				if _, seen := candidates[n.Value]; seen {
					ambiguous[n.Value] = true
				} else {
					candidates[n.Value] = n
				}
			}
		}
		for _, c := range n.Children {
			collect(c)
		}
	}
	collect(body)

	var stores func(*ahoy.ASTNode)
	stores = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_ASSIGNMENT && len(n.Children) >= 2 &&
			n.Children[0] != nil && n.Children[0].Type == ahoy.NODE_MEMBER_ACCESS {
			member := n.Children[0]
			if len(member.Children) > 0 && member.Children[0] != nil &&
				member.Children[0].Type == ahoy.NODE_IDENTIFIER {
				name := member.Children[0].Value
				if decl, ok := candidates[name]; ok && !ambiguous[name] {
					lit := decl.Children[0]
					if gen.structFieldIsString(lit.Value, member.Value) {
						if gen.ownedStructDecls[name] == nil {
							gen.ownedStructDecls[name] = make(map[string]bool)
						}
						gen.ownedStructDecls[name][member.Value] = true
					}
				}
			}
		}
		for _, c := range n.Children {
			stores(c)
		}
	}
	stores(body)
}

// emitStructPoppedValue handles `v: Struct = arr.pop()` for an array of
// Ahoy structs. The array stores pointer-sized element shells, so a plain
// `Struct v = ahoy_array_pop(arr);` is not valid C. Copy the element out,
// recycle the shell, and mark any string payload fields as owned by v.
func (gen *CodeGenerator) emitStructPoppedValue(varName, varType string, valueNode *ahoy.ASTNode) bool {
	if valueNode == nil || valueNode.Type != ahoy.NODE_METHOD_CALL || valueNode.Value != "pop" || len(valueNode.Children) < 1 {
		return false
	}
	if len(valueNode.Children) > 1 && valueNode.Children[1] != nil && len(valueNode.Children[1].Children) > 0 {
		return false
	}
	baseType := strings.TrimPrefix(strings.TrimSpace(varType), "struct:")
	info := gen.structs[baseType]
	if info == nil {
		return false
	}
	recv := valueNode.Children[0]
	recvType := strings.TrimSpace(gen.inferType(recv))
	if !strings.HasPrefix(recvType, "array[") || !strings.HasSuffix(recvType, "]") {
		return false
	}
	elemType := strings.TrimSpace(recvType[len("array[") : len(recvType)-1])
	if ahoy.NormalizeReceiverType(elemType) != ahoy.NormalizeReceiverType(baseType) {
		return false
	}
	cType := gen.mapType(baseType)
	if cType == "" {
		return false
	}
	gen.arrayImpls = true
	gen.arrayMethods["pop"] = true
	_, release := gen.structPoolNames(baseType)
	gen.output.WriteString(cType)
	gen.output.WriteString(" ")
	gen.output.WriteString(varName)
	gen.output.WriteString("; { ")
	gen.output.WriteString(cType)
	gen.output.WriteString("* __p = (")
	gen.output.WriteString(cType)
	gen.output.WriteString("*)ahoy_array_pop(")
	gen.generateNodeInternal(recv, false)
	gen.output.WriteString("); if (__p) { ")
	gen.output.WriteString(varName)
	gen.output.WriteString(" = *__p; ")
	if release != "" {
		gen.output.WriteString(release)
		gen.output.WriteString("(__p); ")
	} else {
		gen.output.WriteString("free(__p); ")
	}
	gen.output.WriteString("} else { memset(&")
	gen.output.WriteString(varName)
	gen.output.WriteString(", 0, sizeof(")
	gen.output.WriteString(varName)
	gen.output.WriteString(")); } }\n")
	if gen.currentFunction != "" {
		owned := make(map[string]bool)
		for _, f := range info.Fields {
			if isStringLikeType(f.AhoyType) || isStringLikeType(f.Type) {
				owned[f.Name] = true
			}
		}
		if len(owned) > 0 {
			gen.registerOwnedStructVar(varName, baseType, owned)
		}
	}
	return true
}

// registerOwnedStructVar starts scope cleanup for the tracked string fields
// of a local struct literal.
func (gen *CodeGenerator) registerOwnedStructVar(varName, varType string, fields map[string]bool) {
	if gen.currentFunction == "" || len(fields) == 0 {
		return
	}
	gen.ownedStructVars[varName] = true
	names := make([]string, 0, len(fields))
	for f := range fields {
		names = append(names, f)
	}
	sort.Strings(names)
	gen.ownedStructFields[varName] = names
	gen.heapAllocatedVars[varName] = true
	gen.heapVarScopes[varName] = gen.scopeDepth
	gen.heapVarTypes[varName] = varType
	gen.appendScopeAllocation(gen.scopeDepth, varName)
}

// ownedStructFieldTracked reports whether varName.field is one of the heap
// string fields owned by a tracked local struct literal.
func (gen *CodeGenerator) ownedStructFieldTracked(varName, field string) bool {
	if !gen.ownedStructVars[varName] {
		return false
	}
	for _, f := range gen.ownedStructFields[varName] {
		if f == field {
			return true
		}
	}
	return false
}

// clearOwnedStructVar stops field teardown after a whole-struct rebinding.
// Old fields are freed by the reassignment path when safe; the new value's
// fields belong to whoever produced it.
func (gen *CodeGenerator) clearOwnedStructVar(varName string) {
	if !gen.ownedStructVars[varName] {
		return
	}
	delete(gen.ownedStructVars, varName)
	delete(gen.ownedStructFields, varName)
	delete(gen.heapAllocatedVars, varName)
	delete(gen.heapVarTypes, varName)
}

// isOwnedStringExpr reports whether valueNode evaluates to an owned (malloc)
// string that needs promotion when stored into an arena array.
func (gen *CodeGenerator) isOwnedStringExpr(valueNode *ahoy.ASTNode) bool {
	if valueNode == nil {
		return false
	}
	if valueNode.Type == ahoy.NODE_BINARY_OP && valueNode.Value == "+" {
		// concat produces owned string
		return true
	}
	if valueNode.Type == ahoy.NODE_CALL {
		switch valueNode.Value {
		case "sprintf", "format", "from_code", "errno_str", "time_format",
			"path_join", "path_parent", "path_name", "fs_read_text",
			"clock_string", "cwd", "exe_dir", "ahoy_tasks":
			return true
		}
		return false
	}
	if valueNode.Type == ahoy.NODE_METHOD_CALL {
		return ahoy.FreshStringMethods[valueNode.Value]
	}
	if valueNode.Type == ahoy.NODE_IDENTIFIER {
		// Owned if not arena/static (unknown defaults to owned for safety).
		return !gen.isArenaStringExpr(valueNode)
	}
	if valueNode.Type == ahoy.NODE_F_STRING {
		// F-string is owned exactly when the emitter uses
		// ahoy_owned_sprintf (see generateFStringFromChildren): legacy
		// flag, return/retaining/foreign contexts, or any function whose
		// return type can hold a string. Mirror that condition so
		// promotion/copy decisions agree with the actual allocation.
		return fstringLegacy || gen.inReturnExpr || gen.inRetainingLiteral || gen.inForeignCall || gen.returnTypeCanHoldString()
	}
	return false
}

// isArenaStringExpr reports whether valueNode evaluates to a string whose
// lifetime is arena or static (so it can be stored into an arena array
// without promotion).
func (gen *CodeGenerator) isArenaStringExpr(valueNode *ahoy.ASTNode) bool {
	if valueNode == nil {
		return false
	}
	if valueNode.Type == ahoy.NODE_STRING || valueNode.Type == ahoy.NODE_RAW_STRING {
		return true // static
	}
	if valueNode.Type == ahoy.NODE_F_STRING {
		// Arena exactly when the emitter uses ahoy_arena_sprintf (the
		// complement of isOwnedStringExpr above).
		return !fstringLegacy && !gen.inReturnExpr && !gen.inRetainingLiteral && !gen.inForeignCall && !gen.returnTypeCanHoldString()
	}
	if valueNode.Type == ahoy.NODE_IDENTIFIER {
		return gen.varAllocClass[valueNode.Value] == AllocArena
	}
	return false
}

// slotStoreNeedsDup reports whether storing valueNode into a slot that
// outlives the statement (array element, dict entry) must duplicate it:
// the same cases as struct fields (f-string statics, owned pieces,
// bare/borrowed string reads). Fresh values (calls, concatenations,
// literals, methods) are immortal or static and stay raw, exactly like
// the struct-field site.
func (gen *CodeGenerator) slotStoreNeedsDup(valueNode *ahoy.ASTNode) bool {
	if valueNode == nil {
		return false
	}
	if valueNode.Type == ahoy.NODE_F_STRING {
		return true
	}
	if gen.ownedReadNeedsDup(valueNode) {
		return true
	}
	return gen.fieldStoreNeedsDup(valueNode)
}

// ownedReadNeedsDup reports whether valueNode reads an element from an
// array that owns heap string elements (split-built). The read pointer
// aliases a piece the array will free at scope exit — any STORE of it
// (bind, assign, push, return, field/dict/element store) must duplicate
// (promotion at the boundary), or the store dangles when the array dies.
// Pure reads (conditions, receivers, arithmetic) must NOT duplicate:
// the copy would have no owner and leak per evaluation.
func (gen *CodeGenerator) ownedReadNeedsDup(valueNode *ahoy.ASTNode) bool {
	if valueNode == nil || valueNode.Type != ahoy.NODE_ARRAY_ACCESS {
		return false
	}
	if valueNode.Value == "" {
		return false
	}
	return gen.heapArrayOwnsStrings[valueNode.Value]
}

// stringReturnOwnedLocally reports whether a bare string identifier is safe
// to transfer on return: its value is a heap allocation owned here, not a
// borrowed parameter, static literal or arena value. Follows declaration /
// assignment aliases (s: t), so an aliased local still transfers and the
// returned value is not duplicated. Escaped aliases are protected by
// markValueDeps, so the transfer cannot dangle.
func (gen *CodeGenerator) stringReturnOwnedLocally(name string) bool {
	for depth := 0; depth < 16; depth++ {
		if name == "" {
			return false
		}
		if gen.functionParameters[name] || gen.isStaticVar(name) {
			return false
		}
		if gen.varAllocClass[name] == AllocArena {
			return false
		}
		if gen.heapAllocatedVars[name] {
			return true
		}
		src, ok := gen.valueBindings[name]
		if !ok || src == nil || src.Type != ahoy.NODE_IDENTIFIER {
			return false
		}
		name = src.Value
	}
	return false
}

// returnTypeCanHoldString reports whether the current function's return
// type can carry a string: true unless explicitly a primitive. Mirrors
// targetCanHoldString for the return position (contradictory-type returns
// keep their garbage shape).
func (gen *CodeGenerator) returnTypeCanHoldString() bool {
	t := gen.currentFunctionReturnType
	switch t {
	case "", "void", "int", "float", "double", "bool", "char":
		return false
	}
	if types, ok := gen.functionReturnTypes[gen.currentFunction]; ok && len(types) == 1 {
		switch types[0] {
		case "int", "float", "double", "bool", "char":
			return false
		}
	}
	return true
}

// targetCanHoldString reports whether storing a string into target keeps
// the program well-typed: true unless target is explicitly a primitive
// (int/float/double/bool/char), where a string store is a type error
// reported elsewhere (leave the garbage shape alone, don't add a strdup
// on top of it).
func (gen *CodeGenerator) targetCanHoldString(target string) bool {
	if t, ok := gen.functionVars[target]; ok {
		switch t {
		case "int", "float", "double", "bool", "char":
			return false
		}
		return true
	}
	if t, ok := gen.heapVarTypes[target]; ok {
		switch t {
		case "int", "float", "double", "bool", "char":
			return false
		}
		return true
	}
	if t, ok := gen.variables[target]; ok {
		switch t {
		case "int", "float", "double", "bool", "char":
			return false
		}
	}
	return true
}

// pushNeedsStrdup reports whether a push into an owned-strings array must
// duplicate the argument: the array deep-frees every string element, so a
// borrowed static (literal, f-string buffer, untracked name) would be
// freed as if it were heap. Duplicating at the boundary keeps element
// ownership uniform (monotonic: ownership never flips true->false along
// any path, so static emission stays sound across loop iterations).
// Tracked fresh strings and fresh-allocating expressions are already
// owned: the container takes over (the source is escape-marked elsewhere).
// emitArenaStringCopy copies a string expression into the frame arena so
// its lifetime matches an arena container (rewind reclaims both). A fresh
// expression has no other owner and is freed after the copy; an
// identifier/local keeps its own scope cleanup and may be read later, so
// freeing it here was a use-after-free (`push|owned|` then `print|owned|`).
func (gen *CodeGenerator) emitArenaStringCopy(node *ahoy.ASTNode) {
	gen.output.WriteString("({ char* __os = ")
	gen.generateNodeInternal(node, false)
	gen.output.WriteString("; char* __oc = ahoy_arena_sprintf(__ahoy_frame_arena, \"%s\", __os); ")
	if gen.exprIsEphemeralOwnedString(node) {
		gen.output.WriteString("free(__os); ")
	}
	gen.output.WriteString("__oc; })")
}

func (gen *CodeGenerator) pushNeedsStrdup(object, arg *ahoy.ASTNode) bool {
	// An owned-read element is always heap-backed-but-borrowed: the copy
	// keeps the store from dangling when the source array is freed.
	// (Into a borrowed target the copy leaks via shell-only freeing —
	// sound, bounded, documented in MEMORY_OWNERSHIP.md.)
	if gen.ownedReadNeedsDup(arg) {
		return true
	}
	if object == nil || object.Type != ahoy.NODE_IDENTIFIER {
		return false
	}
	if !gen.heapArrayOwnsStrings[object.Value] {
		return false
	}
	if arg == nil {
		return false
	}
	// A fresh owned expression has no other owner: the array takes it over.
	if gen.exprIsEphemeralOwnedString(arg) {
		return false
	}
	// An owning array deep-frees every string element, so everything that
	// is not a fresh transfer must be a private heap copy: literals
	// (static), f-strings (static/arena), tracked heap strings (their
	// owner frees them), parameters, borrowed reads and alias methods.
	switch arg.Type {
	case ahoy.NODE_STRING, ahoy.NODE_RAW_STRING, ahoy.NODE_F_STRING:
		return true
	case ahoy.NODE_CALL:
		// Not a known owned-returning call: copy rather than hand the
		// array a pointer of unknown provenance.
		return true
	}
	return gen.slotStoreNeedsDup(arg) || isStringLikeType(gen.inferType(arg))
}

// promoteArrayStringOwnershipForPush turns an untyped array into an
// owned-string array on its first string push. Existing string elements
// were stored under shell-only ownership (raw static values or copies the
// array never freed), so they are duplicated in place now: after the
// switch, scope exit deep-frees every AHOY_TYPE_STRING slot. Monotonic —
// once set it is never cleared for this variable.
func (gen *CodeGenerator) promoteArrayStringOwnershipForPush(object, arg *ahoy.ASTNode) {
	if object == nil || object.Type != ahoy.NODE_IDENTIFIER || arg == nil {
		return
	}
	name := object.Value
	if gen.heapArrayOwnsStrings[name] {
		return
	}
	if gen.varAllocClass[name] == AllocArena {
		// Arena arrays are reclaimed wholesale; copying their elements
		// into the heap would leak the copies (no per-element free).
		return
	}
	if !isStringLikeType(gen.inferType(arg)) {
		return
	}
	// Only arrays the compiler manages: a foreign/global array must keep
	// its borrowed elements untouched.
	if !gen.heapAllocatedVars[name] && !gen.functionParameters[name] {
		return
	}
	gen.heapArrayOwnsStrings[name] = true
	gen.writeIndent()
	fmt.Fprintf(gen.output,
		"{ for (int __i=0; __i<%s->length; __i++) if (%s->types && %s->types[__i]==AHOY_TYPE_STRING && %s->data[__i]) %s->data[__i]=(intptr_t)strdup((char*)(intptr_t)%s->data[__i]); }\n",
		name, name, name, name, name, name)
}

// demoteArrayStringOwnershipOnPush clears element ownership when a fill
// stores one value N times: a single strdup cannot serve N slots (they
// would alias one allocation and deep-free it N times), so fill into an
// owned array degrades to shell-only freeing (leak-safe). Push appends a
// single slot and duplicates instead (see pushNeedsStrdup) — ownership
// is preserved, never demoted, on the push path.
func (gen *CodeGenerator) demoteArrayStringOwnershipOnPush(object, arg *ahoy.ASTNode) {
	if object == nil || object.Type != ahoy.NODE_IDENTIFIER {
		return
	}
	if !gen.heapArrayOwnsStrings[object.Value] {
		return
	}
	// Fill only: push duplicates via pushNeedsStrdup and never demotes.
	delete(gen.heapArrayOwnsStrings, object.Value)
}

func (gen *CodeGenerator) markEscapingVariables(node *ahoy.ASTNode) {
	if node == nil {
		return
	}

	if node.Type == ahoy.NODE_IDENTIFIER {
		varName := node.Value
		// Check if this is a function-local variable that's heap-allocated
		if gen.heapAllocatedVars[varName] {
			gen.escapingVars[varName] = true
		}
		// A closure name escaping carries its captures' scope with it.
		gen.markLambdaCapturesOf(varName)
	}

	// Fresh copies own their storage; their operands are transient reads
	// that must NOT be escape-marked. Marking them suppresses their
	// scope-exit frees while the copy itself is still freed — a pure
	// per-frame leak with no soundness benefit (status line, inspector
	// concats, path helpers). Alias shapes (identifiers, container
	// accesses, ternaries, switches, unknown/aliasing calls) still
	// recurse: the target may genuinely retain them.
	if gen.freshCopyExpr(node) {
		return
	}

	// Recursively check children
	for _, child := range node.Children {
		gen.markEscapingVariables(child)
	}
}

// freshCopyExpr reports whether node materializes a brand-new heap string
// whose operands are only read (concatenation, any f-string, string slice,
// fresh-string method, owned-returning call). The result never aliases an
// operand, so escape-marking operands of such a node only leaks them.
func (gen *CodeGenerator) freshCopyExpr(node *ahoy.ASTNode) bool {
	if node == nil {
		return false
	}
	switch node.Type {
	case ahoy.NODE_F_STRING, ahoy.NODE_STRING_SLICE:
		return true
	case ahoy.NODE_BINARY_OP:
		return node.Value == "+" && gen.valueAllocatesString(node)
	case ahoy.NODE_CALL, ahoy.NODE_METHOD_CALL:
		return gen.isOwnedStringReturningCall(node)
	}
	return false
}

// rhsMentionsVar reports whether valueNode reads varName, including
// through legacy textual f-strings (whose identifiers live in the raw
// text, not in Children) and container bases (`xs[0]` carries `xs` in
// Value). Used to order the eager free after RHS evaluation: freeing
// the old binding first would destroy the very memory a self-referential
// RHS (`rebuilt = rebuilt + piece`) is about to read.
func (gen *CodeGenerator) rhsMentionsVar(varName string, valueNode *ahoy.ASTNode) bool {
	if varName == "" || valueNode == nil {
		return false
	}
	mentioned := map[string]bool{}
	collectDeferredIdents(valueNode, mentioned)
	if mentioned[varName] {
		return true
	}
	var scanFstrings func(n *ahoy.ASTNode)
	scanFstrings = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_F_STRING && len(n.Children) == 0 {
			for _, id := range fstringLeadingIdentifiers(n.Value) {
				if id == varName {
					mentioned[varName] = true
				}
			}
		}
		for _, c := range n.Children {
			scanFstrings(c)
		}
	}
	scanFstrings(valueNode)
	return mentioned[varName]
}

// markStoredVariables records heap-allocated names stored as whole values
// into struct fields (obj.field = v). Unlike markEscapingVariables, this
// mark is honored for containers too: the field aliases the value (no copy),
// so freeing it at scope exit is always a use-after-free. Call-arg and push
// marks stay borrow-only and keep today's behavior.
func (gen *CodeGenerator) markStoredVariables(node *ahoy.ASTNode) {
	if node == nil {
		return
	}
	if node.Type == ahoy.NODE_IDENTIFIER {
		if gen.heapAllocatedVars[node.Value] {
			gen.storedVars[node.Value] = true
		}
	}
	for _, child := range node.Children {
		gen.markStoredVariables(child)
	}
}

// appendScopeAllocation records varName for cleanup at depth, skipping
// duplicates. Multiple reassignments (or a declaration plus later
// reassignment) must not enqueue the same name twice: scope-exit and
// early-return cleanups emit one free per entry, so a duplicate entry is
// a dynamic double-free. One entry frees the latest binding exactly once.
func (gen *CodeGenerator) appendScopeAllocation(depth int, varName string) {
	for _, existing := range gen.scopeAllocations[depth] {
		if existing == varName {
			return
		}
	}
	gen.scopeAllocations[depth] = append(gen.scopeAllocations[depth], varName)
}

// lexicalDeclDepth returns the scope depth where varName was lexically
// declared (innermost open block holding its declaration), or -1 when the
// name was not declared in any open block (global, parameter, or C symbol).
// scopeDeclared parallels scopeDepth: index == depth.
func (gen *CodeGenerator) lexicalDeclDepth(varName string) int {
	for d := gen.scopeDepth; d >= 0; d-- {
		if d < len(gen.scopeDeclared) && gen.scopeDeclared[d][varName] {
			return d
		}
	}
	return -1
}

// soaFreshValue reports whether an initializer creates a new struct:soa
// container with its own columns (and therefore needs scope cleanup).
func (gen *CodeGenerator) soaFreshValue(base string, value *ahoy.ASTNode) bool {
	if value == nil {
		return false
	}
	switch value.Type {
	case ahoy.NODE_OBJECT_LITERAL:
		return value.Value == base || value.DataType == base
	case ahoy.NODE_METHOD_CALL:
		return value.Value == "new" && len(value.Children) > 0 &&
			value.Children[0] != nil && value.Children[0].Type == ahoy.NODE_IDENTIFIER &&
			value.Children[0].Value == base
	}
	return false
}

// registerHeapAllocation tracks a heap-allocated variable for automatic freeing
func (gen *CodeGenerator) registerHeapAllocation(varName string, varType string) {
	// Skip if it's a function parameter
	if gen.functionParameters[varName] {
		return
	}
	// Function-local `static` storage persists across calls: never auto-free
	// it (scope exit would dangle the next call). Reassignments leak the old
	// value, soundly.
	if gen.isStaticVar(varName) || gen.declaredGlobalVars[varName] {
		return
	}

	gen.heapAllocatedVars[varName] = true
	gen.heapVarScopes[varName] = gen.scopeDepth
	gen.heapVarTypes[varName] = varType
	gen.appendScopeAllocation(gen.scopeDepth, varName)
}

// staticKey qualifies a function-local name so two functions can each have
// their own `static n` without sharing tracking.
func (gen *CodeGenerator) staticKey(name string) string {
	if gen.currentFunction != "" {
		return gen.currentFunction + "\x00" + name
	}
	return "\x00" + name
}

// isStaticVar reports whether name was declared `static` in the current function.
func (gen *CodeGenerator) isStaticVar(name string) bool {
	if gen.staticVars == nil {
		return false
	}
	return gen.staticVars[gen.staticKey(name)]
}

// markStaticVar records a function-local `static` declaration.
func (gen *CodeGenerator) markStaticVar(name string) {
	if gen.staticVars == nil {
		gen.staticVars = make(map[string]bool)
	}
	gen.staticVars[gen.staticKey(name)] = true
}

// staticPrefix returns the C storage prefix for a declaration node.
func staticPrefix(node *ahoy.ASTNode) string {
	if node != nil && node.IsStatic {
		return "static "
	}
	return ""
}

// staticInitNeedsGuard reports whether a static declaration's initializer is
// not a C constant expression and therefore needs the init-once guard (arrays,
// dicts, object literals, concatenations, f-strings, calls). Literals that C
// accepts directly keep the simple `static T x = v;` form.
func staticInitNeedsGuard(n *ahoy.ASTNode) bool {
	if n == nil {
		return false
	}
	switch n.Type {
	case ahoy.NODE_NUMBER, ahoy.NODE_BOOLEAN, ahoy.NODE_NULL_LITERAL:
		return false
	}
	return true
}

// emitGuardedStaticDeclaration emits a function-local static whose initializer
// cannot appear in a C static initializer. The value expression runs once, on
// the first entry; later calls see the persistent object.
func (gen *CodeGenerator) emitGuardedStaticDeclaration(node *ahoy.ASTNode, cType string, value *ahoy.ASTNode) {
	name := node.Value
	init := name + "__ahoy_static_ready"
	gen.output.WriteString("static ")
	gen.output.WriteString(cType)
	gen.output.WriteString(" ")
	gen.output.WriteString(name)
	gen.output.WriteString(";\n")
	gen.output.WriteString("static int ")
	gen.output.WriteString(init)
	gen.output.WriteString(" = 0;\n")
	gen.output.WriteString("if (!")
	gen.output.WriteString(init)
	gen.output.WriteString(") {\n")
	gen.output.WriteString("    ")
	gen.output.WriteString(init)
	gen.output.WriteString(" = 1;\n")
	gen.output.WriteString("    ")
	gen.output.WriteString(name)
	gen.output.WriteString(" = ")
	gen.generateNode(value)
	gen.output.WriteString(";\n}\n")
}

// enterScope increments scope depth for tracking nested allocations
func (gen *CodeGenerator) enterScope() {
	gen.scopeDepth++
	gen.scopeDeclared = append(gen.scopeDeclared, map[string]bool{})
	gen.goOwnerScopes = append(gen.goOwnerScopes, make(map[string]*goRootState))
	// A loop body that cannot allocate in the frame arena does not need a
	// per-iteration watermark: there is nothing to reclaim. The skip is
	// recorded per depth so every rewind path can retarget outward.
	skipMark := gen.skipNextScopeMark || gen.arenaFreeRegions > 0
	gen.skipNextScopeMark = false
	if gen.scopeMarkSkipped == nil {
		gen.scopeMarkSkipped = make(map[int]bool)
	}
	gen.scopeMarkSkipped[gen.scopeDepth] = skipMark
	if gen.arenaMarksEnabled && !skipMark {
		// The emitted mark stack is fixed at 64 entries (function top).
		// Bell peaks at depth 10; abort codegen rather than emitting an
		// out-of-bounds slot for pathological nesting.
		if gen.scopeDepth >= 64 {
			fmt.Fprintf(os.Stderr, "error: scope nesting depth %d exceeds arena mark stack (64); refactor to reduce nesting\n", gen.scopeDepth)
			gen.hasError = true
			return
		}
		gen.writeIndent()
		fmt.Fprintf(gen.output, "__ahoy_marks[%d] = ahoy_arena_mark(__ahoy_frame_arena);\n", gen.scopeDepth)
	}
}

func (gen *CodeGenerator) markDeclaredInCurrentScope(name string) {
	if name == "" || name == "_" || len(gen.scopeDeclared) == 0 {
		return
	}
	gen.scopeDeclared[len(gen.scopeDeclared)-1][name] = true
}

// nameVisibleInOpenScope reports whether a name was declared in the innermost
// block or in any block still enclosing it.
func (gen *CodeGenerator) nameVisibleInOpenScope(name string) bool {
	for i := len(gen.scopeDeclared) - 1; i >= 0; i-- {
		if gen.scopeDeclared[i][name] {
			return true
		}
	}
	return false
}

// enterLoopScope marks the current scope as a loop boundary for break/continue handling.
// It also opens a label slot for halt-across-switch (see loopEndLabelAcrossSwitch).
func (gen *CodeGenerator) enterLoopScope() {
	gen.loopScopeStack = append(gen.loopScopeStack, gen.scopeDepth)
	gen.loopEndLabels = append(gen.loopEndLabels, loopEndLabel{scopeDepth: gen.scopeDepth})
}

// exitLoopScope removes the loop boundary marker, stashing any pending end
// label for the loop tail (emitLoopEndLabel writes it after the loop's
// closing brace).
func (gen *CodeGenerator) exitLoopScope() {
	if len(gen.loopEndLabels) > 0 {
		gen.pendingLoopEndLabel = gen.loopEndLabels[len(gen.loopEndLabels)-1].label
		gen.loopEndLabels = gen.loopEndLabels[:len(gen.loopEndLabels)-1]
	} else {
		gen.pendingLoopEndLabel = ""
	}
	if len(gen.loopScopeStack) > 0 {
		gen.loopScopeStack = gen.loopScopeStack[:len(gen.loopScopeStack)-1]
	}
}

// enterInnerLoopScope marks a generated (non-user) nested traversal loop —
// currently the dict entry-while inside the bucket-for. Cleanup still treats
// it as a boundary, but halt/next target the enclosing user loop, so no
// separate end label is tracked for it.
func (gen *CodeGenerator) enterInnerLoopScope() {
	gen.loopScopeStack = append(gen.loopScopeStack, gen.scopeDepth)
}

// exitInnerLoopScope removes a generated inner-traversal boundary marker.
func (gen *CodeGenerator) exitInnerLoopScope() {
	if len(gen.loopScopeStack) > 0 {
		gen.loopScopeStack = gen.loopScopeStack[:len(gen.loopScopeStack)-1]
	}
}

// flushBlockScopedDefers emits code running pending block-scoped defers for
// scopes an early exit (halt/next) leaves, from fromDepth upward. Entries
// stay listed: exactly one runtime path reaches any flush (the early exit
// skips the block end, all other paths skip this), while block-end, return
// and function-end handling is unchanged. Function-level defers are never
// flushed here — the function has not ended. Runs before scope cleanup
// (use-then-free), mirroring return's deferredUsers protection in reverse.
func (gen *CodeGenerator) flushBlockScopedDefers(fromDepth int) {
	for i := len(gen.deferredStatements) - 1; i >= 0; i-- {
		d := gen.deferredStatements[i]
		if d.blockScoped && d.depth >= fromDepth {
			gen.output.WriteString(d.code)
		}
	}
}

// emitLoopEndLabel writes a pending halt-across-switch end label after a
// loop's closing brace ("" = no halt needed one: emits nothing). The
// labeled null statement keeps the label valid C even at function end.
func (gen *CodeGenerator) emitLoopEndLabel() {
	if gen.pendingLoopEndLabel == "" {
		return
	}
	gen.writeIndent()
	gen.output.WriteString(gen.pendingLoopEndLabel)
	gen.output.WriteString(": ;\n")
	gen.pendingLoopEndLabel = ""
}

// loopEndLabelAcrossSwitch returns the end label of the innermost user loop
// when a switch-case scope sits between the halt point and that loop. A
// plain C `break` there would only exit the switch, so the caller emits a
// compiler-generated `goto` instead (cleanup already ran above it — unlike
// user-level goto, which was removed for bypassing cleanup).
func (gen *CodeGenerator) loopEndLabelAcrossSwitch() (string, bool) {
	if len(gen.loopEndLabels) == 0 {
		return "", false
	}
	top := &gen.loopEndLabels[len(gen.loopEndLabels)-1]
	for _, d := range gen.switchCaseDepths {
		if d > top.scopeDepth {
			if top.label == "" {
				top.label = fmt.Sprintf("__ahoy_loop_end_%d", gen.varCounter)
				gen.varCounter++
			}
			return top.label, true
		}
	}
	return "", false
}

// enterSwitchCaseScope opens the scope of one switch-case body: heap locals
// are freed when the case ends (see exitScope). The depth is recorded so a
// `halt` inside knows a switch boundary intervenes (plain `break` would only
// exit the switch, not the loop).
func (gen *CodeGenerator) enterSwitchCaseScope() {
	gen.enterScope()
	gen.switchCaseDepths = append(gen.switchCaseDepths, gen.scopeDepth)
}

// exitSwitchCaseScope closes a switch-case scope, returning its cleanup.
func (gen *CodeGenerator) exitSwitchCaseScope() string {
	if len(gen.switchCaseDepths) > 0 {
		gen.switchCaseDepths = gen.switchCaseDepths[:len(gen.switchCaseDepths)-1]
	}
	return gen.exitScope()
}

// generateEarlyExitCleanup generates cleanup code for variables from current scope down to loop scope
// Used for break/continue/return statements
func (gen *CodeGenerator) generateEarlyExitCleanup(includeLoopScope bool) string {
	// Determine the target depth (where to stop cleaning up)
	targetDepth := 0
	if len(gen.loopScopeStack) > 0 {
		// Both branches clean through the loop scope; the flag is vestigial.
		targetDepth = gen.loopScopeStack[len(gen.loopScopeStack)-1]
	}
	return gen.generateEarlyExitCleanupTo(targetDepth)
}

// generateEarlyExitCleanupTo frees heap locals from the current scope down
// to (and including) targetDepth. Used when an exit leaves an exact scope —
// a `halt` breaking a switch frees only the case (deeper ifs included),
// never the function locals the loop-breaking path below must free.
func (gen *CodeGenerator) generateEarlyExitCleanupTo(targetDepth int) string {
	var cleanup strings.Builder

	// Clean up from current depth down to target depth (inclusive)
	for depth := gen.scopeDepth; depth >= targetDepth; depth-- {
		if varsAtScope, exists := gen.scopeAllocations[depth]; exists {
			// Sort for deterministic output
			sortedVars := make([]string, len(varsAtScope))
			copy(sortedVars, varsAtScope)
			sort.Strings(sortedVars)

			// Generate cleanup in reverse order (LIFO)
			for i := len(sortedVars) - 1; i >= 0; i-- {
				varName := sortedVars[i]

				// Skip if escaping or manually freed
				// NOTE: Don't skip if already auto-freed, since this is conditional cleanup
				if gen.escapingVars[varName] || gen.manuallyFreedVars[varName] {
					continue
				}

				varType := gen.heapVarTypes[varName]
				if varType == "" {
					continue
				}

				freeCode := gen.generateFreeCodeForVar(varName, varType)
				if freeCode != "" {
					cleanup.WriteString(freeCode)
					// DON'T mark as autoFreedVars - this cleanup is conditional (inside if/break/etc)
					// The normal exitScope() will still generate cleanup for non-early-exit paths
				}
			}
		}
	}

	// Watermark rewind to the target scope (phase 2). A skipped target has
	// no watermark and allocated nothing, so there is nothing to restore.
	if gen.arenaMarksEnabled && !gen.scopeMarkSkipped[targetDepth] {
		cleanup.WriteString(fmt.Sprintf("    ahoy_arena_rewind(__ahoy_frame_arena, __ahoy_marks[%d]);\n", targetDepth))
	}

	return cleanup.String()
}

// exitScope generates cleanup code for variables allocated in the current scope
// and decrements scope depth. Returns the cleanup code to be inserted before '}'
// deferredStmt is one deferred statement waiting to be emitted.
type deferredStmt struct {
	// depth is the scope depth the statement was written at.
	depth int
	// code is the generated C for the statement.
	code string
	// blockScoped means the statement mentions a name that only exists inside
	// the block it was written in, so it must run when that block ends.
	blockScoped bool
}

// nameVisibleAtFunctionExit reports whether a name declared now will still
// exist when the function returns.
func (gen *CodeGenerator) nameVisibleAtFunctionExit(name string) bool {
	if len(gen.scopeDeclared) > 0 && gen.scopeDeclared[0][name] {
		return true // a parameter or a function-level local
	}
	return gen.declaredGlobalVars[name]
}

// referencesOutOfScopeName reports whether node mentions a name that is declared
// in a block (a loop counter, a nested-block local) and so will not exist at
// function exit. Names that are not declared locally at all - globals, types,
// C symbols - are left alone.
func (gen *CodeGenerator) referencesOutOfScopeName(node *ahoy.ASTNode) bool {
	if node == nil {
		return false
	}
	if node.Type == ahoy.NODE_IDENTIFIER {
		return gen.nameIsOutOfScopeAtExit(node.Value)
	}
	// An f-string keeps its interpolated expressions as text rather than as
	// child nodes, so they have to be read out of the value.
	if node.Type == ahoy.NODE_F_STRING {
		for _, name := range fstringLeadingIdentifiers(node.Value) {
			if gen.nameIsOutOfScopeAtExit(name) {
				return true
			}
		}
	}
	for _, child := range node.Children {
		if gen.referencesOutOfScopeName(child) {
			return true
		}
	}
	return false
}

// nameIsOutOfScopeAtExit reports whether a name is declared in a block, and so
// will not exist when the function returns.
func (gen *CodeGenerator) nameIsOutOfScopeAtExit(name string) bool {
	if name == "" || name == "_" || name == "__loop_counter" {
		return false
	}
	if gen.nameVisibleAtFunctionExit(name) {
		return false
	}
	// Only a name that is actually in an enclosing block counts; anything else is
	// a global, a type or a C symbol.
	return gen.nameVisibleInOpenScope(name)
}

// fstringLeadingIdentifiers returns the first identifier of each {..} group in
// an f-string.
func fstringLeadingIdentifiers(value string) []string {
	var out []string
	depth := 0
	start := 0
	for i := 0; i < len(value); i++ {
		switch value[i] {
		case '{':
			if depth == 0 {
				start = i + 1
			}
			depth++
		case '}':
			if depth > 0 {
				depth--
				if depth == 0 && start <= i {
					if name := leadingIdentifierText(value[start:i]); name != "" {
						out = append(out, name)
					}
				}
			}
		}
	}
	return out
}

// leadingIdentifierText returns the first identifier in an interpolated
// expression such as "i", "i + 1" or "item.name".
func leadingIdentifierText(expr string) string {
	expr = strings.TrimSpace(expr)
	end := 0
	for end < len(expr) {
		ch := expr[end]
		if ch == '_' || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
			(end > 0 && ch >= '0' && ch <= '9') {
			end++
			continue
		}
		break
	}
	return expr[:end]
}

// goRootState is the per-block hand-off state for one shared object. Spawns
// are ordered with a tiny internal readers/writer graph:
//
//   - a new reader waits for the last writer;
//   - a new writer waits for the last writer and every reader since it;
//   - readers with no intervening writer run in parallel.
//
// The user never writes a channel or select; `ahoy` on the call is enough.
type goRootState struct {
	lastWriter string
	readers    []string
}

type resultFree struct {
	name string
	typ  string
}

func (gen *CodeGenerator) lookupGoRoot(root string) *goRootState {
	if root == "" {
		return nil
	}
	for i := len(gen.goOwnerScopes) - 1; i >= 0; i-- {
		if s, ok := gen.goOwnerScopes[i][root]; ok {
			return s
		}
	}
	return nil
}

// goDepsFor returns the task handles a new access must wait for.
func (gen *CodeGenerator) goDepsFor(root string, write bool) []string {
	s := gen.lookupGoRoot(root)
	if s == nil {
		return nil
	}
	var out []string
	if s.lastWriter != "" {
		out = append(out, s.lastWriter)
	}
	if write {
		for _, r := range s.readers {
			dup := false
			for _, o := range out {
				if o == r {
					dup = true
					break
				}
			}
			if !dup {
				out = append(out, r)
			}
		}
	}
	return out
}

// emitGoHandleClears invalidates every task handle after a group join. The
// join waited for all group tasks, so handles are dead; nulling them on this
// path lets the runtime release task records without leaving dangling
// handles for later dependencies. On paths where the join did not execute,
// these assignments do not run and the handles stay valid.
func (gen *CodeGenerator) emitGoHandleClears() {
	for _, h := range gen.currentGoHandles {
		gen.writeIndent()
		gen.output.WriteString(h)
		gen.output.WriteString(" = NULL;\n")
	}
}

func (gen *CodeGenerator) goHandleClearCode(indent string) string {
	var b strings.Builder
	for _, h := range gen.currentGoHandles {
		b.WriteString(indent)
		b.WriteString(h)
		b.WriteString(" = NULL;\n")
	}
	return b.String()
}

// emitWaitForRoots waits only for tasks that currently touch the roots a
// statement reads/writes. Independent tasks keep running.
func (gen *CodeGenerator) emitWaitForRoots(roots []string) {
	var handles []string
	seen := map[string]bool{}
	add := func(h string) {
		if h == "" || seen[h] {
			return
		}
		seen[h] = true
		handles = append(handles, h)
	}
	for _, root := range roots {
		s := gen.lookupGoRoot(root)
		if s == nil {
			continue
		}
		add(s.lastWriter)
		for _, r := range s.readers {
			add(r)
		}
	}
	if len(handles) == 0 {
		return
	}
	id := gen.varCounter
	gen.varCounter++
	name := fmt.Sprintf("__ahoy_wait_handles_%d", id)
	gen.writeIndent()
	gen.output.WriteString("void* ")
	gen.output.WriteString(name)
	gen.output.WriteString("[")
	gen.output.WriteString(strconv.Itoa(len(handles)))
	gen.output.WriteString("]; ")
	for i, h := range handles {
		gen.output.WriteString(name)
		gen.output.WriteString("[")
		gen.output.WriteString(strconv.Itoa(i))
		gen.output.WriteString("] = ")
		gen.output.WriteString(h)
		gen.output.WriteString("; ")
	}
	gen.output.WriteString("ahoy_go_wait_handles(")
	gen.output.WriteString(name)
	gen.output.WriteString(", ")
	gen.output.WriteString(strconv.Itoa(len(handles)))
	gen.output.WriteString(");\n")
}

func (gen *CodeGenerator) goRecordAccess(root string, write bool, handle string) {
	if root == "" || handle == "" || len(gen.goOwnerScopes) == 0 {
		return
	}
	s := gen.goOwnerScopes[len(gen.goOwnerScopes)-1][root]
	if s == nil {
		s = &goRootState{}
		gen.goOwnerScopes[len(gen.goOwnerScopes)-1][root] = s
	}
	if write {
		s.lastWriter = handle
		s.readers = nil
		return
	}
	s.readers = append(s.readers, handle)
}

// emitSpawnJoinForEarlyExit joins tasks before a halt/next skips block
// cleanup. Joining the whole function group is safe and keeps the rule simple:
// once anything in the function has spawned, an early loop exit synchronizes
// before locals are freed.
func (gen *CodeGenerator) emitSpawnJoinForEarlyExit() {
	if gen.currentGoGroupVar == "" || len(gen.spawnScopes) == 0 {
		return
	}
	gen.writeIndent()
	gen.output.WriteString("ahoy_go_join_current();\n")
	gen.emitGoHandleClears()
}

func (gen *CodeGenerator) exitScope() string {
	var cleanup strings.Builder

	// Tasks spawned in this block must finish before the block's locals are
	// freed. The function body (depth 0) is handled by the function-end join,
	// which already runs before function cleanup.
	if gen.scopeDepth > 0 && gen.spawnScopes[gen.scopeDepth] && gen.currentGoGroupVar != "" {
		cleanup.WriteString("    ahoy_go_join_current();\n")
		cleanup.WriteString(gen.goHandleClearCode("    "))
		delete(gen.spawnScopes, gen.scopeDepth)
	}

	// Run any deferred statements written in this block now, while the names
	// they mention are still in scope. LIFO within the block.
	if len(gen.deferredStatements) > 0 {
		kept := gen.deferredStatements[:0]
		var flushed []deferredStmt
		for _, d := range gen.deferredStatements {
			if d.blockScoped && d.depth >= gen.scopeDepth {
				flushed = append(flushed, d)
				continue
			}
			kept = append(kept, d)
		}
		gen.deferredStatements = kept
		if len(flushed) > 0 && gen.currentGoGroupVar != "" {
			// A block defer may read data a task owns. It runs after this
			// block's locals/joins; finish every live task first, then the
			// deferred code can safely read and the runtime may release
			// task records.
			cleanup.WriteString("    ahoy_go_join_current();\n")
			cleanup.WriteString(gen.goHandleClearCode("    "))
		}
		for i := len(flushed) - 1; i >= 0; i-- {
			cleanup.WriteString(flushed[i].code)
		}
	}

	// Get variables allocated at current scope
	if varsAtScope, exists := gen.scopeAllocations[gen.scopeDepth]; exists {
		// Sort for deterministic output
		sortedVars := make([]string, len(varsAtScope))
		copy(sortedVars, varsAtScope)
		sort.Strings(sortedVars)

		// Generate cleanup in reverse order (LIFO)
		for i := len(sortedVars) - 1; i >= 0; i-- {
			varName := sortedVars[i]

			// Skip if escaping or manually freed
			if gen.escapingVars[varName] || gen.manuallyFreedVars[varName] || gen.autoFreedVars[varName] {
				continue
			}

			varType := gen.heapVarTypes[varName]
			if varType == "" {
				continue
			}

			freeCode := gen.generateFreeCodeForVar(varName, varType)
			if freeCode != "" {
				cleanup.WriteString(freeCode)
				gen.autoFreedVars[varName] = true
			}
		}

		// Clear the scope allocations
		delete(gen.scopeAllocations, gen.scopeDepth)
	}

	// Drop alias edges recorded in the scope being exited: those aliases
	// are dead, so remaining edges always point at live aliases.
	for target, edges := range gen.aliasEdges {
		for alias, depth := range edges {
			if depth >= gen.scopeDepth {
				delete(edges, alias)
			}
		}
		if len(edges) == 0 {
			delete(gen.aliasEdges, target)
		}
	}

	// Watermark rewind for this scope (phase 2). Emitted into the block's
	// cleanup so it runs on both fall-through and (via early-exit helpers)
	// break/continue/return paths.
	if gen.arenaMarksEnabled && !gen.scopeMarkSkipped[gen.scopeDepth] {
		// A skipped scope allocated nothing, so it has no watermark to
		// restore; emitting an outer rewind here would run per iteration.
		cleanup.WriteString(fmt.Sprintf("    ahoy_arena_rewind(__ahoy_frame_arena, __ahoy_marks[%d]);\n", gen.scopeDepth))
	}
	delete(gen.scopeMarkSkipped, gen.scopeDepth)

	gen.scopeDepth--
	if len(gen.scopeDeclared) > 0 {
		gen.scopeDeclared = gen.scopeDeclared[:len(gen.scopeDeclared)-1]
	}
	if len(gen.goOwnerScopes) > 1 {
		gen.goOwnerScopes = gen.goOwnerScopes[:len(gen.goOwnerScopes)-1]
	}
	return cleanup.String()
}

// structPoolNames returns the allocator/releaser C names for an Ahoy
// struct pointer type ("NodeVis*") or struct name ("NodeVis"). Unknown
// (C structs, primitives, generics) reports "".
//
// Pool safety contract: AhoyReleaseT accepts any block of at least
// sizeof(T) — pooled chunk slots, push-wrapper mallocs, even foreign
// mallocs. Plain free() on a pooled chunk slot is the one error: only
// codegen-emitted frees (all routed here) may free pooled pointers;
// C code must use the Release fns. Double-release corrupts the free
// list (existing double-emission guards apply); NULL is always safe.
func (gen *CodeGenerator) structPoolNames(t string) (alloc, release string) {
	base := strings.TrimSuffix(t, "*")
	base = strings.TrimPrefix(base, "struct:")
	if _, ok := gen.structs[base]; !ok {
		return "", ""
	}
	suffix := snakeToPascal(ahoy.AllocPrefix + base)
	suffix = strings.TrimPrefix(suffix, "AhoyAlloc")
	return "AhoyAlloc" + suffix, "AhoyRelease" + suffix
}

// resolveStructInfo finds the StructInfo for an Ahoy struct name, trying
// the exact spelling plus the lower/capitalized variants the parser
// registers (see the dual gen.structs entries at declaration).
func (gen *CodeGenerator) resolveStructInfo(name string) *StructInfo {
	if info := gen.structs[name]; info != nil {
		return info
	}
	if info := gen.structs[strings.ToLower(name)]; info != nil {
		return info
	}
	if info := gen.structs[capitalizeFirst(name)]; info != nil {
		return info
	}
	if mapped := gen.mapType(name); mapped != name {
		if info := gen.structs[mapped]; info != nil {
			return info
		}
	}
	return nil
}

// structDirectStringFields returns the field names of an Ahoy struct that
// hold heap-owned strings (string/char* flavors). Sound because struct
// string fields are heap-or-null by construction (field stores dup,
// including literals).
func (gen *CodeGenerator) structDirectStringFields(info *StructInfo) []string {
	if info == nil {
		return nil
	}
	var out []string
	for _, f := range info.Fields {
		if isStringLikeType(f.AhoyType) || isStringLikeType(f.Type) {
			out = append(out, f.Name)
		}
	}
	return out
}

// structPtrField is one pointer-to-Ahoy-struct field (e.g. Node.vis).
type structPtrField struct {
	field     string // field name on the parent (e.g. "vis")
	target    string // Ahoy type name of the target (e.g. "NodeVis")
	targetC   string // C type name for the target (e.g. "NodeVis")
	release   string // pool Release fn, or "" for plain free
	strFields []string
}

// structPtrStructFields returns the fields of info that point to other
// Ahoy structs. Callers free each target's string fields before
// releasing the pointer itself (the Node components pattern).
func (gen *CodeGenerator) structPtrStructFields(info *StructInfo) []structPtrField {
	if info == nil {
		return nil
	}
	var out []structPtrField
	for _, f := range info.Fields {
		t := strings.TrimSpace(f.AhoyType)
		if t == "" {
			t = strings.TrimSpace(f.Type)
		}
		if !strings.HasSuffix(t, "*") {
			continue
		}
		base := strings.TrimSpace(strings.TrimSuffix(t, "*"))
		base = strings.TrimPrefix(base, "struct:")
		target := gen.resolveStructInfo(base)
		if target == nil {
			continue
		}
		_, rel := gen.structPoolNames(base)
		out = append(out, structPtrField{
			field:     f.Name,
			target:    base,
			targetC:   gen.mapType(base),
			release:   rel,
			strFields: gen.structDirectStringFields(target),
		})
	}
	return out
}

// generateFreeCodeForVar generates the appropriate free() code for a variable based on its type
// freeCodeForTemp renders the same teardown as generateFreeCodeForVar but for
// a temporary C variable holding an old binding (used by the conditional
// `a = b` rebind free). The name-keyed ownership maps are projected from the
// original variable and removed afterwards.
func (gen *CodeGenerator) freeCodeForTemp(fromVar, tmp, varType string) string {
	gen.heapVarTypes[tmp] = varType
	gen.varAllocClass[tmp] = gen.varAllocClass[fromVar]
	gen.heapArrayOwnsStrings[tmp] = gen.heapArrayOwnsStrings[fromVar]
	code := gen.generateFreeCodeForVar(tmp, varType)
	delete(gen.heapVarTypes, tmp)
	delete(gen.varAllocClass, tmp)
	delete(gen.heapArrayOwnsStrings, tmp)
	return code
}

func (gen *CodeGenerator) generateFreeCodeForVar(varName string, varType string) string {
	// A tracked local struct value owns only its listed string fields; the
	// struct itself lives on the C stack and must never be free()d.
	if gen.ownedStructVars[varName] {
		var b strings.Builder
		for _, field := range gen.ownedStructFields[varName] {
			// Empty strings may be the struct's static default (inactive sum
			// payload); freeing one aborts. Non-empty fields are heap.
			fmt.Fprintf(&b, "    if (%s.%s && %s.%s[0]) free(%s.%s);\n", varName, field, varName, field, varName, field)
		}
		return b.String()
	}
	// A struct:soa value owns its column buffers. The generated destructor
	// frees each column and nulls the field, so repeated cleanup is safe.
	// A value alias stored into a struct field keeps its own lifetime.
	if base := strings.TrimPrefix(strings.TrimSpace(varType), "struct:"); gen.soaStructs[base] {
		if gen.storedVars[varName] {
			return ""
		}
		gen.ensureSoaDestroyHelper(base)
		return fmt.Sprintf("    ahoy_soa_%s_destroy(&%s);\n", cIdent(gen.mapType(base)), varName)
	}
	// Arena-owned values are never individually freed; the scope rewind
	// (or function-end rewind) reclaims them. Emitting free() here would
	// be a double-free / invalid-free. Arena arrays still own a side-table
	// entry: drop it so a later reuse of the shell memory cannot resolve
	// to a dead arena. Non-array arena values own nothing: emit nothing.
	if gen.varAllocClass[varName] == AllocArena {
		if strings.HasPrefix(varType, "array") || varType == "AhoyArray*" {
			return fmt.Sprintf("    if (%s) ahoy_arena_array_unregister(%s);\n", varName, varName)
		}
		return ""
	}
	// A function value owns the environment of a capturing closure; the value
	// itself is a {code, env} pair, so the env is freed, not the variable.
	if ahoy.IsFunctionType(varType) {
		return fmt.Sprintf("    if (%s.env) free(%s.env);\n", varName, varName)
	}
	if varType == "pool" {
		return fmt.Sprintf("    if (%s) ahoy_jobs_destroy(%s);\n", varName, varName)
	}

	if strings.HasPrefix(varType, "buffer[") {
		// Single flexible allocation (struct + data together).
		return fmt.Sprintf("    if (%s) free(%s);\n", varName, varName)
	}

	if strings.HasPrefix(varType, "array") || varType == "AhoyArray*" {
		// For arrays, need to free the array structure and possibly contents
		// Check if array contains heap-allocated structs (Ahoy or C structs)
		hasStructElements := false
		hasNestedArrays := false
		nestedElemType := ""
		elemType := ""

		if strings.HasPrefix(varType, "array[") {
			elemType = strings.TrimSuffix(strings.TrimPrefix(varType, "array["), "]")

			// Check if this is a 2D array (array of arrays)
			if strings.HasPrefix(elemType, "array[") {
				hasNestedArrays = true
				// Extract the inner element type
				nestedElemType = strings.TrimSuffix(strings.TrimPrefix(elemType, "array["), "]")
			} else {
				// Check if it's an Ahoy-defined struct
				if gen.structs[elemType] != nil {
					hasStructElements = true
				} else {
					// Check if it's a C struct type
					cType := gen.mapType(elemType)
					if gen.cTypeDefinitions[cType] && !strings.HasSuffix(cType, "*") &&
						cType != "int" && cType != "double" && cType != "char*" &&
						cType != "bool" && cType != "void" && cType != "char" && cType != "float" {
						hasStructElements = true
					}
				}
			}
		}

		if hasNestedArrays {
			// For 2D arrays, free inner arrays first
			// Check if inner arrays contain structs (Ahoy or C structs)
			hasInnerStructs := gen.structs[nestedElemType] != nil
			if !hasInnerStructs {
				// Check if it's a C struct
				cType := gen.mapType(nestedElemType)
				hasInnerStructs = gen.cTypeDefinitions[cType] && !strings.HasSuffix(cType, "*") &&
					cType != "int" && cType != "double" && cType != "char*" &&
					cType != "bool" && cType != "void" && cType != "char" && cType != "float"
			}

			if hasInnerStructs {
				// Free struct elements in inner arrays, then inner arrays, then outer array
				return fmt.Sprintf("    if (%s) { for(int __i=0; __i<%s->length; __i++) { AhoyArray* __inner = (AhoyArray*)%s->data[__i]; if(__inner) { for(int __j=0; __j<__inner->length; __j++) { if(__inner->data[__j]) free((void*)__inner->data[__j]); } free(__inner->data); free(__inner->types); free(__inner); } } free(%s->data); free(%s->types); free(%s); }\n",
					varName, varName, varName, varName, varName, varName)
			} else {
				// Free inner arrays, then outer array
				return fmt.Sprintf("    if (%s) { for(int __i=0; __i<%s->length; __i++) { AhoyArray* __inner = (AhoyArray*)%s->data[__i]; if(__inner) { free(__inner->data); free(__inner->types); free(__inner); } } free(%s->data); free(%s->types); free(%s); }\n",
					varName, varName, varName, varName, varName, varName)
			}
		} else if hasStructElements {
			// Free struct elements (Ahoy or C structs) first, then array structure.
			// Pooled Ahoy structs recycle; C structs free. (Push-wrapper
			// mallocs entering a pool are safe: Release accepts any block
			// of at least the struct size.)
			//
			// Deep teardown (Item A): when the element is an Ahoy struct,
			// free every heap-owned string field before releasing the
			// shell, and recurse one level into pointer-to-struct fields
			// (the Node components pattern: Node holds NodeVis*/NodeUi*/
			// NodeTile*/NodeSlot*/NodeSwarm* plus direct strings; the
			// components hold the remaining strings). Empty-string guard
			// skips static "" defaults (alloc fn) safely: non-empty fields
			// are heap by Bell discipline (node_make dups, stores dup,
			// splits are heap). Empty heap strings leak one byte — bounded,
			// documented, safe (lean to leak per §2.1). Arrays and
			// buffers nested inside components are intentionally left
			// alone (same as node_components_free today): bounded leak,
			// never a dangling free.
			if info := gen.resolveStructInfo(elemType); info != nil {
				direct := gen.structDirectStringFields(info)
				nested := gen.structPtrStructFields(info)
				if len(direct) > 0 || len(nested) > 0 {
					var b strings.Builder
					b.WriteString(fmt.Sprintf("    if (%s) { for(int __i=0; __i<%s->length; __i++) { %s* __el = (%s*)%s->data[__i]; if(!__el) continue;",
						varName, varName, gen.mapType(elemType), gen.mapType(elemType), varName))
					// Empty-string guard: struct defaults are static ""
					// (alloc fn) while live values are heap (stores dup).
					// Freeing static "" aborts (munmap_chunk), so only free
					// non-empty strings. Empty heap strings (strdup(""))
					// leak one byte each — bounded, documented, safe.
					// Non-empty fields are heap by Bell discipline
					// (node_make dups, stores dup, splits are heap).
					for _, f := range direct {
						fmt.Fprintf(&b, " if(__el->%s && (__el->%s[0])) free(__el->%s);", f, f, f)
					}
					for _, n := range nested {
						fmt.Fprintf(&b, " if(__el->%s) {", n.field)
						for _, sf := range n.strFields {
							fmt.Fprintf(&b, " if(__el->%s->%s && (__el->%s->%s[0])) free(__el->%s->%s);", n.field, sf, n.field, sf, n.field, sf)
						}
						if n.release != "" {
							fmt.Fprintf(&b, " %s(__el->%s);", n.release, n.field)
						} else {
							fmt.Fprintf(&b, " free((void*)__el->%s);", n.field)
						}
						b.WriteString(" }")
					}
					_, rel := gen.structPoolNames(elemType)
					if rel != "" {
						fmt.Fprintf(&b, " %s((void*)__el);", rel)
					} else {
						b.WriteString(" free((void*)__el);")
					}
					fmt.Fprintf(&b, " } free(%s->data); free(%s->types); free(%s); }\n", varName, varName, varName)
					return b.String()
				}
			}
			if _, rel := gen.structPoolNames(elemType); rel != "" {
				return fmt.Sprintf("    if (%s) { for(int __i=0; __i<%s->length; __i++) { if(%s->data[__i]) %s((void*)%s->data[__i]); } free(%s->data); free(%s->types); free(%s); }\n",
					varName, varName, varName, rel, varName, varName, varName, varName)
			}
			return fmt.Sprintf("    if (%s) { for(int __i=0; __i<%s->length; __i++) { if(%s->data[__i]) free((void*)%s->data[__i]); } free(%s->data); free(%s->types); free(%s); }\n",
				varName, varName, varName, varName, varName, varName, varName)
		} else if gen.heapArrayOwnsStrings[varName] {
			// Owned heap string elements (split pieces or promoted
			// mixed-class arrays): free each AHOY_TYPE_STRING piece, then
			// the shell. Primitive slots are never freed (their data is
			// a value, not a pointer). Only set when the array was
			// provenanced from split/promotion; literals borrow static
			// strings and never take this path until promoted.
			return fmt.Sprintf("    if (%s) { for(int __i=0; __i<%s->length; __i++) { if(%s->types && (%s->types[__i]==AHOY_TYPE_STRING || %s->types[__i]==AHOY_TYPE_FLOAT) && %s->data[__i]) free((void*)%s->data[__i]); } free(%s->data); free(%s->types); free(%s); }\n",
				varName, varName, varName, varName, varName, varName, varName, varName, varName, varName)
		} else {
			// Shell + float boxes. Float/double elements are heap-boxed
			// doubles (literals and push both malloc per element), so every
			// AHOY_TYPE_FLOAT slot must be freed even in otherwise
			// non-owning arrays. String slots stay borrowed here (static
			// literals or owner-held pieces); only the owning branch above
			// frees strings. The runtime type guard keeps int/bool slots
			// untouched.
			return fmt.Sprintf("    if (%s) { for(int __i=0; __i<%s->length; __i++) { if(%s->types && %s->types[__i]==AHOY_TYPE_FLOAT && %s->data[__i]) free((void*)%s->data[__i]); } free(%s->data); free(%s->types); free(%s); }\n",
				varName, varName, varName, varName, varName, varName, varName, varName, varName)
		}
	} else if strings.HasPrefix(varType, "dict") || varType == "HashMap*" {
		// For dicts/HashMaps, use the dict cleanup function
		return fmt.Sprintf("    if (%s) { freeHashMap(%s); }\n", varName, varName)
	} else if varType == "AhoyJSON*" {
		// For JSON objects
		return fmt.Sprintf("    if (%s) { free(%s); }\n", varName, varName)
	} else if varType == "char*" || varType == "string" {
		// For heap-allocated strings
		return fmt.Sprintf("    if (%s) { free(%s); }\n", varName, varName)
	} else if strings.Contains(varType, "*") || gen.structs[varType] != nil || gen.cTypeDefinitions[varType] {
		// For struct pointers or other pointer types. Pooled Ahoy structs
		// recycle through their Release fn; C and unknown pointers free.
		// Pointer-only: a bare struct value must never enter a pool.
		if strings.Contains(varType, "*") {
			if _, rel := gen.structPoolNames(varType); rel != "" {
				return fmt.Sprintf("    if (%s) { %s(%s); }\n", varName, rel, varName)
			}
		}
		return fmt.Sprintf("    if (%s) { free(%s); }\n", varName, varName)
	}
	return ""
}

func (gen *CodeGenerator) addAutomaticDeferFrees() {
	// Add automatic defer free for heap-allocated variables at scope 0 that:
	// 1. Are heap-allocated at function scope (scope 0)
	// 2. Don't escape the function (not returned or stored globally)
	// 3. Aren't manually freed
	// 4. Aren't function parameters
	// 5. Haven't already been freed by exitScope (nested scope vars)

	// Sort heap allocated vars for deterministic output
	heapVars := make([]string, 0, len(gen.heapAllocatedVars))
	for varName := range gen.heapAllocatedVars {
		heapVars = append(heapVars, varName)
	}
	sort.Strings(heapVars)

	for _, varName := range heapVars {
		// Arena-owned values are reclaimed by rewind, not freed here.
		if gen.varAllocClass[varName] == AllocArena {
			continue
		}
		// Skip if not at function scope (scope 0) - nested scopes handled by exitScope
		if gen.heapVarScopes[varName] != 0 {
			continue
		}

		// Get the variable type first (needed for container check below)
		varType := gen.heapVarTypes[varName]
		if varType == "" {
			// Fallback to checking function/global vars
			if t, exists := gen.functionVars[varName]; exists {
				varType = t
			} else if t, exists := gen.variables[varName]; exists {
				varType = t
			}
		}

		if varType == "" {
			continue
		}

		// Check if this is a container type (array, dict)
		isContainer := strings.HasPrefix(varType, "array") || varType == "AhoyArray*" ||
			strings.HasPrefix(varType, "dict") || varType == "HashMap*"

		// Skip if variable escapes, UNLESS it's a container
		// Container variables should always be freed even if their contents escape
		if gen.escapingVars[varName] && !isContainer {
			continue
		}
		// ...unless the container itself was stored whole into a struct
		// field: the field aliases it, so freeing here dangles the field.
		if gen.storedVars[varName] {
			continue
		}

		// Skip if manually freed
		if gen.manuallyFreedVars[varName] {
			continue
		}

		// Skip names mentioned in still-pending defers: those run after
		// this cleanup would, so freeing here would dangle them.
		if gen.deferredUsers[varName] {
			continue
		}

		// Skip if it's a function parameter
		if gen.functionParameters[varName] {
			continue
		}

		// Skip if already auto-freed (by exitScope)
		if gen.autoFreedVars[varName] {
			continue
		}

		// Generate the appropriate free call based on type
		freeCode := gen.generateFreeCodeForVar(varName, varType)

		if freeCode != "" {
			gen.deferredStatements = append(gen.deferredStatements, deferredStmt{code: freeCode})
			gen.autoFreedVars[varName] = true
		}
	}
}

func (gen *CodeGenerator) generateImportStatement(node *ahoy.ASTNode) {
	// Add include - check if it's a local or system include
	headerName := node.Value
	namespace := node.DataType // Namespace is stored in DataType field

	// Resolve relative paths to absolute paths, anchored at the importing
	// file (node.File) so directory-pulled files resolve correctly. Falls
	// back to the main source file when the node carries no path.
	resolvedHeaderName := headerName
	if strings.HasSuffix(headerName, ".h") && (strings.HasPrefix(headerName, "./") || strings.HasPrefix(headerName, "../")) {
		// It's a relative path - resolve it based on the importing file's location
		sourceDir := filepath.Dir(gen.sourceFilename)
		if node.File != "" {
			sourceDir = filepath.Dir(node.File)
		}
		absPath, err := filepath.Abs(filepath.Join(sourceDir, headerName))
		if err == nil {
			// Verify the file exists
			if _, statErr := os.Stat(absPath); statErr == nil {
				resolvedHeaderName = absPath
			}
		}
	}

	if !gen.includes[resolvedHeaderName] {
		gen.includes[resolvedHeaderName] = true
		gen.orderedIncludes = append(gen.orderedIncludes, resolvedHeaderName)

		// If it's a C header file, parse it to get function name mappings
		if strings.HasSuffix(resolvedHeaderName, ".h") {
			// Try to find and parse the header file
			headerPath := ""
			if strings.HasPrefix(resolvedHeaderName, "/") {
				headerPath = resolvedHeaderName
			} else {
				// Try common locations
				locations := []string{
					resolvedHeaderName,
					"/usr/include/" + resolvedHeaderName,
					"/usr/local/include/" + resolvedHeaderName,
					"/usr/include/x86_64-linux-gnu/" + resolvedHeaderName,
					"repos/raylib/src/" + resolvedHeaderName,
				}
				for _, loc := range locations {
					if _, err := os.Stat(loc); err == nil {
						headerPath = loc
						break
					}
				}
			}

			if headerPath != "" {
				// Use the shared helper to get or parse the header (uses in-memory cache)
				headerInfo := gen.getOrParseCHeader(headerPath)

				if headerInfo != nil {
					// Track struct/typedef names as known C types and store struct fields
					for typeName, structInfo := range headerInfo.Structs {
						gen.cTypeDefinitions[typeName] = true
						// Also register lowercase version for easier matching
						gen.cTypeDefinitions[strings.ToLower(typeName)] = true

						// Store struct fields for member access type inference
						if gen.cStructFields[typeName] == nil {
							gen.cStructFields[typeName] = make(map[string]string)
						}
						for _, field := range structInfo.Fields {
							gen.cStructFields[typeName][field.Name] = field.Type
						}
						// Also store lowercase version
						if gen.cStructFields[strings.ToLower(typeName)] == nil {
							gen.cStructFields[strings.ToLower(typeName)] = make(map[string]string)
						}
						for _, field := range structInfo.Fields {
							gen.cStructFields[strings.ToLower(typeName)][field.Name] = field.Type
						}
					}

					// Store typedef aliases
					for aliasName, typedefInfo := range headerInfo.Typedefs {
						gen.cTypedefs[aliasName] = typedefInfo.BaseType
						gen.cTypedefs[strings.ToLower(aliasName)] = typedefInfo.BaseType
						// Also mark the alias as a known type
						gen.cTypeDefinitions[aliasName] = true
						gen.cTypeDefinitions[strings.ToLower(aliasName)] = true
					}

					// If there's a namespace, store functions under that namespace
					if namespace != "" {
						if gen.cNamespaces[namespace] == nil {
							gen.cNamespaces[namespace] = make(map[string]string)
						}
						if gen.cNamespaceReturnTypes[namespace] == nil {
							gen.cNamespaceReturnTypes[namespace] = make(map[string]string)
						}
						for cFuncName, funcInfo := range headerInfo.Functions {
							snakeName := ahoy.PascalToSnake(cFuncName)
							gen.cNamespaces[namespace][snakeName] = cFuncName
							gen.cNamespaceReturnTypes[namespace][snakeName] = funcInfo.ReturnType

							// Also register the return type as a known C type if it's a struct
							if funcInfo.ReturnType != "" && funcInfo.ReturnType != "void" && funcInfo.ReturnType != "int" &&
								funcInfo.ReturnType != "float" && funcInfo.ReturnType != "double" && funcInfo.ReturnType != "char*" {
								gen.cTypeDefinitions[funcInfo.ReturnType] = true
								gen.cTypeDefinitions[strings.ToLower(funcInfo.ReturnType)] = true
							}

							// Store function parameter types
							paramTypes := []string{}
							for _, param := range funcInfo.Parameters {
								paramTypes = append(paramTypes, param.Type)
							}
							gen.cFunctionParamTypes[snakeName] = paramTypes
							for typedefName, td := range headerInfo.FuncPtrTypedefs {
								gen.cFuncPtrTypedefs[typedefName] = td
							}
						}
					} else {
						// No namespace - add to global scope
						for cFuncName, funcInfo := range headerInfo.Functions {
							snakeName := ahoy.PascalToSnake(cFuncName)
							gen.cFunctionNames[snakeName] = cFuncName
							gen.cFunctionReturnTypes[snakeName] = funcInfo.ReturnType

							// Also register the return type as a known C type if it's a struct
							if funcInfo.ReturnType != "" && funcInfo.ReturnType != "void" && funcInfo.ReturnType != "int" &&
								funcInfo.ReturnType != "float" && funcInfo.ReturnType != "double" && funcInfo.ReturnType != "char*" {
								gen.cTypeDefinitions[funcInfo.ReturnType] = true
								gen.cTypeDefinitions[strings.ToLower(funcInfo.ReturnType)] = true
							}

							// Store function parameter types
							paramTypes := []string{}
							for _, param := range funcInfo.Parameters {
								paramTypes = append(paramTypes, param.Type)
							}
							gen.cFunctionParamTypes[snakeName] = paramTypes
							for typedefName, td := range headerInfo.FuncPtrTypedefs {
								gen.cFuncPtrTypedefs[typedefName] = td
							}
						}
					}
				}
			}
		}
	}
}

// hoistCallArguments evaluates arguments that are themselves calls into
// temporary variables, and returns the replacement argument list.
//
// Print-style formatting reads each argument's inferred type and writes it out
// as a simple expression. A nested call is not one: print(len(items)) would
// otherwise emit the bare identifier 'len'. Storing the result first means the
// temporary is an ordinary variable of the call's return type, so every
// existing type branch - scalars, arrays, dicts, structs - keeps working.
func (gen *CodeGenerator) hoistCallArguments(args []*ahoy.ASTNode) ([]*ahoy.ASTNode, []string) {
	needsHoist := false
	for _, arg := range args {
		if arg != nil && arg.Type == ahoy.NODE_CALL {
			needsHoist = true
			break
		}
	}
	if !needsHoist {
		return args, nil
	}

	out := make([]*ahoy.ASTNode, len(args))
	copy(out, args)

	var hoisted []string
	wroteOne := false
	for i, arg := range out {
		if arg == nil || arg.Type != ahoy.NODE_CALL {
			continue
		}
		resultType := gen.inferType(arg)
		if resultType == "" || resultType == "void" || resultType == "unknown" {
			// No usable result to store; leave the argument alone.
			continue
		}

		tmp := fmt.Sprintf("__call_result_%d", gen.varCounter)
		gen.varCounter++

		if wroteOne {
			gen.writeIndent()
		}
		gen.output.WriteString(gen.mapType(resultType))
		gen.output.WriteString(" ")
		gen.output.WriteString(tmp)
		gen.output.WriteString(" = ")
		gen.generateNodeInternal(arg, false)
		gen.output.WriteString(";\n")
		wroteOne = true

		gen.functionVars[tmp] = resultType
		out[i] = &ahoy.ASTNode{Type: ahoy.NODE_IDENTIFIER, Value: tmp, DataType: resultType}
		if isStringLikeType(resultType) {
			hoisted = append(hoisted, tmp)
		}
	}

	if wroteOne {
		// Indent whatever follows the temporaries (the printf itself).
		gen.writeIndent()
	}
	return out, hoisted
}

func (gen *CodeGenerator) generateCall(node *ahoy.ASTNode) {
	// Compile-time reflection folds to a literal; it has no runtime cost.
	if lit, ok := gen.reflectLiteral(node); ok {
		gen.output.WriteString(lit)
		return
	}
	// Foreign (C) calls: f-strings passed as args must be Owned, not arena,
	// because the C callee may retain them past the statement.
	if _, ok := gen.cFunctionNames[node.Value]; ok {
		defer func() { gen.inForeignCall = false }()
		gen.inForeignCall = true
	}
	// A variable holding a C function pointer is called directly through it.
	if td, ok := gen.cFuncPtrTypedefVar(node.Value); ok {
		gen.generateCallbackTypedefCall(node, td)
		return
	}
	// A variable of function type (fn|int|->int) is called indirectly.
	if ft, ok := gen.functionValueType(node.Value); ok {
		gen.generateIndirectCall(node, ft)
		return
	}

	// A distinct type name converts with one argument: same layout as the
	// base, so emit the argument directly (checked at parse/check time).
	if _, ok := gen.distinctTypes[node.Value]; ok {
		if len(node.Children) > 0 {
			gen.generateNode(node.Children[0])
		}
		return
	}

	// Keep user-defined functions as snake_case
	// Convert C library functions to their original names
	funcName := node.Value

	// Pooled structs: free(x) on a known Ahoy struct pointer releases to
	// the slab pool instead of malloc-free (same single ownership, memory
	// recycled). Unknown, C and non-pointer types keep plain free.
	if funcName == "free" && len(node.Children) == 1 {
		if _, rel := gen.structPoolNames(gen.inferType(node.Children[0])); rel != "" {
			gen.output.WriteString(rel)
			gen.output.WriteString("(")
			gen.generateNodeInternal(node.Children[0], false)
			gen.output.WriteString(")")
			return
		}
		// Explicit early disposal: free(s) on a tracked string local frees
		// it now and releases ownership, so scope exit and early returns
		// must not free it again (Bell live-sync discard path). The slot
		// is nulled so even map-blind paths skip it. Untracked (C and
		// borrowed) pointers keep the plain free below.
		if id := node.Children[0]; id != nil && id.Type == ahoy.NODE_IDENTIFIER {
			if v, ok := gen.heapVarTypes[id.Value]; ok && isStringLikeType(v) && gen.heapAllocatedVars[id.Value] {
				gen.output.WriteString("if (")
				gen.output.WriteString(id.Value)
				gen.output.WriteString(") { free(")
				gen.output.WriteString(id.Value)
				gen.output.WriteString("); ")
				gen.output.WriteString(id.Value)
				gen.output.WriteString(" = 0; }")
				delete(gen.heapAllocatedVars, id.Value)
				delete(gen.heapVarTypes, id.Value)
				delete(gen.heapVarScopes, id.Value)
				delete(gen.autoFreedVars, id.Value)
				gen.manuallyFreedVars[id.Value] = true
				for d, list := range gen.scopeAllocations {
					kept := list[:0]
					for _, n := range list {
						if n != id.Value {
							kept = append(kept, n)
						}
					}
					gen.scopeAllocations[d] = kept
				}
				return
			}
		}
	}

	// Special case: rename main to ahoy_main
	if funcName == "main" {
		funcName = "ahoy_main"
	} else if gen.userFunctions[funcName] {
		// Keep user-defined function names as-is (snake_case)
		funcName = node.Value
	} else if cFuncName, exists := gen.cFunctionNames[funcName]; exists {
		// Use the actual C function name from the header
		funcName = cFuncName
	} else if strings.HasPrefix(funcName, "ahoy_json_") {
		// Keep JSON helper functions as-is (they're built-in)
		funcName = node.Value
	} else if strings.Contains(funcName, "_") {
		// External C library function not in headers - convert to PascalCase as fallback
		funcName = snakeToPascal(funcName)
	}

	// Handle special functions
	switch node.Value {
	case "abs", "min", "max", "clamp", "lerp", "sign", "floor", "ceil",
		"round", "sqrt", "pow", "hypot", "mod",
		"sin", "cos", "tan", "asin", "acos", "atan", "atan2",
		"fmod", "ln", "exp",
		"rect_contains", "rect_intersects":
		// The math and geometry builtins: a plain call with C arguments.
		gen.mathBuiltins[node.Value] = true
		// The ones that call the C library's math functions need its header.
		switch node.Value {
		case "floor", "ceil", "round", "sqrt", "pow", "hypot", "mod",
			"sin", "cos", "tan", "asin", "acos", "atan", "atan2",
			"fmod", "ln", "exp":
			if !gen.includes["math.h"] {
				gen.includes["math.h"] = true
				gen.orderedIncludes = append(gen.orderedIncludes, "math.h")
			}
		}
		gen.output.WriteString("ahoy_")
		gen.output.WriteString(node.Value)
		gen.output.WriteString("(")
		for i, child := range node.Children {
			if i > 0 {
				gen.output.WriteString(", ")
			}
			gen.generateNodeInternal(child, false)
		}
		gen.output.WriteString(")")
		return
	case "rand", "rand_range":
		// Random integers. rand|| is the whole libc range; rand_range|lo, hi|
		// is inclusive on both ends (raylib GetRandomValue semantics).
		// Seeded once in main(), so shuffle/pick share the same stream
		// instead of reseeding per call.
		if !gen.includes["time.h"] {
			gen.includes["time.h"] = true
			gen.orderedIncludes = append(gen.orderedIncludes, "time.h")
		}
		if !gen.randHelperEmitted {
			gen.randHelperEmitted = true
		}
		if node.Value == "rand" {
			gen.output.WriteString("ahoy_rand()")
		} else {
			gen.output.WriteString("ahoy_rand_range(")
			for i, child := range node.Children {
				if i > 0 {
					gen.output.WriteString(", ")
				}
				gen.generateNodeInternal(child, false)
			}
			gen.output.WriteString(")")
		}
		return
	case "time_now":
		// Seconds since the program started (CPU time, monotonic).
		// time.h is always included: main() seeds rand from it.
		gen.output.WriteString("((double)clock() / (double)CLOCKS_PER_SEC)")
		return
	case "errno":
		// Current errno (Tier-3 Feature 1): user-authored syscalls
		// (opendir, stat, …) report failures here.
		if !gen.includes["errno.h"] {
			gen.includes["errno.h"] = true
			gen.orderedIncludes = append(gen.orderedIncludes, "errno.h")
		}
		gen.output.WriteString("(errno)")
		return
	case "errno_str":
		// strerror(errno) as a fresh string.
		if !gen.includes["errno.h"] {
			gen.includes["errno.h"] = true
			gen.orderedIncludes = append(gen.orderedIncludes, "errno.h")
		}
		if !gen.includes["string.h"] {
			gen.includes["string.h"] = true
			gen.orderedIncludes = append(gen.orderedIncludes, "string.h")
		}
		gen.stringMethods["dup"] = true
		gen.output.WriteString("(ahoy_string_dup(strerror(errno)))")
		return
	case "time_format":
		// strftime local time with a user format (Tier-3 smaller gap:
		// localtime/strftime). Fresh string; "" when formatting fails.
		if !gen.includes["time.h"] {
			gen.includes["time.h"] = true
			gen.orderedIncludes = append(gen.orderedIncludes, "time.h")
		}
		gen.stringMethods["dup"] = true
		gen.output.WriteString("({ char __tf_b[256]; time_t __tf_t = time(NULL); struct tm* __tf_tm = localtime(&__tf_t); const char* __tf_f = ")
		if len(node.Children) > 0 {
			gen.generateNode(node.Children[0])
		} else {
			gen.output.WriteString("\"%H:%M:%S\"")
		}
		gen.output.WriteString("; size_t __tf_n = (__tf_tm ? strftime(__tf_b, sizeof(__tf_b), __tf_f, __tf_tm) : 0); (__tf_n ? ahoy_string_dup(__tf_b) : ahoy_string_dup(\"\")); })")
		return
	case "len", "length":
		// len/length function - returns length of array, dict, string, etc.
		if len(node.Children) > 0 {
			arg := node.Children[0]
			argType := gen.inferType(arg)

			// Flat buffer length lives on the struct.
			if argType == "buffer[f32]" || strings.HasPrefix(argType, "buffer[") {
				gen.output.WriteString("(")
				gen.generateNode(arg)
				gen.output.WriteString(")->length")
				return
			}

			// Check if it's an array type
			if argType == "array" || strings.HasPrefix(argType, "array[") || argType == "AhoyArray*" {
				gen.output.WriteString("(")
				gen.generateNode(arg)
				gen.output.WriteString(")->length")
				return
			}

			// Check if it's a dict type
			if argType == "dict" || strings.HasPrefix(argType, "dict[") || argType == "HashMap*" {
				gen.output.WriteString("(")
				gen.generateNode(arg)
				gen.output.WriteString(")->size")
				return
			}

			// Check if it's a string type
			if argType == "string" || argType == "char*" || argType == "const char*" {
				gen.output.WriteString("strlen(")
				gen.generateNode(arg)
				gen.output.WriteString(")")
				return
			}

			// For unknown types, try to call ->length as fallback
			gen.output.WriteString("(")
			gen.generateNode(arg)
			gen.output.WriteString(")->length")
			return
		}
		return
	case "ahoy_wait":
		// Explicit early join for the implicit per-function wait group.
		// Spawns are also joined at every return and at function end.
		// With an argument: bounded join. On expiry the group is cancelled
		// and the process aborts with the outstanding tasks listed (there is
		// no safe "timed out, keep going": the writes are still in flight).
		gen.useSpawn = true
		if len(node.Children) > 0 {
			if len(gen.currentGoHandles) == 0 {
				gen.output.WriteString("ahoy_go_wait_current((long long)(")
				gen.generateNode(node.Children[0])
				gen.output.WriteString("), ")
				gen.output.WriteString(strconv.Quote(gen.currentFile))
				gen.output.WriteString(", ")
				gen.output.WriteString(strconv.Itoa(node.Line))
				gen.output.WriteString(")")
				return
			}
			gen.output.WriteString("({ ahoy_go_wait_current((long long)(")
			gen.generateNode(node.Children[0])
			gen.output.WriteString("), ")
			gen.output.WriteString(strconv.Quote(gen.currentFile))
			gen.output.WriteString(", ")
			gen.output.WriteString(strconv.Itoa(node.Line))
			gen.output.WriteString("); ")
			for _, h := range gen.currentGoHandles {
				gen.output.WriteString(h)
				gen.output.WriteString(" = NULL; ")
			}
			gen.output.WriteString("0; })")
			return
		}
		if len(gen.currentGoHandles) == 0 {
			gen.output.WriteString("ahoy_go_join_current()")
		} else {
			gen.output.WriteString("({ ahoy_go_join_current(); ")
			for _, h := range gen.currentGoHandles {
				gen.output.WriteString(h)
				gen.output.WriteString(" = NULL; ")
			}
			gen.output.WriteString("0; })")
		}
		return
	case "ahoy_task_count":
		// Outstanding tasks in the current implicit group.
		gen.useSpawn = true
		gen.output.WriteString("ahoy_go_task_count()")
		return
	case "ahoy_tasks":
		// Human-readable snapshot of the current group (debugging aid).
		gen.useSpawn = true
		gen.output.WriteString("ahoy_go_tasks_report()")
		return
	case "jobs":
		gen.useJobs = true
		gen.output.WriteString("ahoy_jobs_new(")
		if len(node.Children) > 0 {
			gen.generateNode(node.Children[0])
		} else {
			gen.output.WriteString("4")
		}
		gen.output.WriteString(")")
		return
	case "ahoy_scene_arena_swap":
		gen.output.WriteString("ahoy_scene_arena_swap()")
		return

	case "print":
		// Arguments that are themselves calls are evaluated into temporaries first;
		// see hoistCallArguments.
		printArgs, hoistedCallTemps := gen.hoistCallArguments(node.Children)
		// Check if we have multiple arguments or if first arg is a format string
		hasMultipleArgs := len(printArgs) > 1
		firstIsString := len(printArgs) > 0 && printArgs[0].Type == ahoy.NODE_STRING

		// If first argument is a string AND it looks like a format string (has {} or %), treat it as one
		if firstIsString && !hasMultipleArgs {
			// Single string argument - just print it
			gen.output.WriteString("printf(")
			formatStr := printArgs[0].Value
			if !strings.HasSuffix(formatStr, "\\n") {
				formatStr += "\\n"
			}
			gen.output.WriteString("\"")
			gen.output.WriteString(formatStr)
			gen.output.WriteString("\"")
			gen.output.WriteString(")")
			if len(hoistedCallTemps) > 0 {
				for _, t := range hoistedCallTemps {
					gen.output.WriteString("; free(")
					gen.output.WriteString(t)
					gen.output.WriteString(")")
				}
			}
			return
		} else if firstIsString && (strings.Contains(printArgs[0].Value, "{}") || strings.Contains(printArgs[0].Value, "%")) {
			// First arg is a format string with placeholders
			gen.output.WriteString("printf(")
			formatStr := printArgs[0].Value
			args := printArgs[1:]

			// Process %v and %t in format string
			processedFormat, processedArgs := gen.processFormatString(formatStr, args)

			// Auto-add newline if not present
			if !strings.HasSuffix(processedFormat, "\\n") {
				processedFormat += "\\n"
			}

			// Output processed format string
			gen.output.WriteString("\"")
			gen.output.WriteString(processedFormat)
			gen.output.WriteString("\"")

			// Output processed arguments
			for _, arg := range processedArgs {
				gen.output.WriteString(", ")
				gen.generateNode(arg)
			}
			gen.output.WriteString(")")
			if len(hoistedCallTemps) > 0 {
				for _, t := range hoistedCallTemps {
					gen.output.WriteString("; free(")
					gen.output.WriteString(t)
					gen.output.WriteString(")")
				}
			}
			return
		} else {
			// Multiple arguments without format string - print on one line with spaces (Python-style).
			// Heap-owned argument images (container print helpers, fresh
			// strings) are bound to temporaries up front and freed after
			// the printf; every other argument streams exactly as before,
			// so programs without such arguments emit byte-identical C.
			var argTemps []printTemp
			argTempFor := make(map[int]string)
			for idx, arg := range printArgs {
				helper := gen.printHelperName(arg)
				if helper == "" && !gen.valueAllocatesString(arg) {
					continue
				}
				tmp := fmt.Sprintf("__ph_%d", gen.varCounter)
				gen.varCounter++
				var init string
				if helper != "" {
					init = helper + "(" + gen.bufferedNode(arg) + ")"
				} else {
					init = gen.bufferedNode(arg)
				}
				argTemps = append(argTemps, printTemp{name: tmp, init: init})
				argTempFor[idx] = tmp
			}
			if len(argTemps) > 0 {
				gen.output.WriteString("({ ")
				for _, t := range argTemps {
					gen.output.WriteString("char* ")
					gen.output.WriteString(t.name)
					gen.output.WriteString(" = ")
					gen.output.WriteString(t.init)
					gen.output.WriteString("; ")
				}
			}
			gen.output.WriteString("printf(")
			if len(printArgs) > 0 {
				formatParts := []string{}

				// Build format string with spaces between arguments
				for _, arg := range printArgs {
					argType := gen.inferType(arg)
					formatSpec := ""

					// Check if this is HashMap member access or dict access - we can't determine type at codegen time
					isHashMapAccess := false
					if arg.Type == ahoy.NODE_MEMBER_ACCESS && len(arg.Children) > 0 && !isDictSizeMember(arg.Value) {
						objType := gen.inferType(arg.Children[0])
						if objType == "HashMap*" || objType == "dict" {
							isHashMapAccess = true
							// For HashMap, format as string by default (will use print_dict_value helper)
							formatSpec = "%s"
						}
					} else if arg.Type == ahoy.NODE_DICT_ACCESS {
						// Direct dict access like dict["k"] - will use format_dict_value
						isHashMapAccess = true
						formatSpec = "%s"
					} else if arg.Type == ahoy.NODE_ARRAY_ACCESS && gen.isDictIndexAccess(arg) {
						// Unified `[]`: `d[var]` / `d["k"]` may parse as array
						// access in codegen mode. Still a dict read for printing.
						isHashMapAccess = true
						formatSpec = "%s"
					}

					// Check if argument is an enum itself (needs special handling)
					if !isHashMapAccess && arg.Type == ahoy.NODE_IDENTIFIER && gen.isEnumType(arg.Value) {
						formatSpec = "%s" // enum print function returns string
					} else if !isHashMapAccess && arg.Type == ahoy.NODE_IDENTIFIER {
						// Check if this variable came from dict access
						if _, isDictSourced := gen.dictSourcedVars[arg.Value]; isDictSourced {
							formatSpec = "%s" // Will use format_dict_value
						} else {
							switch argType {
							case "string", "char*", "const char*":
								formatSpec = "%s"
							case "int":
								formatSpec = "%d"
							case "intptr_t":
								formatSpec = "%ld"
							case "float", "double":
								formatSpec = "%g"
							case "bool":
								formatSpec = "%d"
							case "char":
								formatSpec = "%c"
							case "array":
								formatSpec = "%s" // Will use print_array_helper
							case "dict":
								formatSpec = "%s" // Will use print_dict_helper
							case "struct":
								formatSpec = "%s" // Will use print_struct_helper
							case "AhoyJSON*", "json":
								formatSpec = "%s" // Will use ahoy_json_stringify
							default:
								if spec, _ := fixedWidthSpec(argType); spec != "" {
									formatSpec = spec
								} else if strings.HasPrefix(argType, "array[") {
									// Check for typed collections
									formatSpec = "%s" // Will use print_array_helper
								} else if strings.HasPrefix(argType, "buffer[") {
									formatSpec = "%s" // Will use print_buffer_helper
								} else if strings.HasPrefix(argType, "dict[") {
									formatSpec = "%s" // Will use print_dict_helper
								} else if _, isStruct := gen.structs[argType]; isStruct {
									formatSpec = "%s" // Will use print_struct_helper
								} else if _, isStruct := gen.structs[strings.ToLower(argType)]; isStruct {
									// Check lowercase version for built-in types
									formatSpec = "%s" // Will use print_struct_helper
								} else {
									formatSpec = "%d"
								}
							}
						}
					} else if !isHashMapAccess {
						switch argType {
						case "string", "char*", "const char*":
							formatSpec = "%s"
						case "int":
							formatSpec = "%d"
						case "intptr_t":
							formatSpec = "%ld"
						case "float", "double":
							formatSpec = "%g"
						case "bool":
							formatSpec = "%d"
						case "char":
							formatSpec = "%c"
						case "array":
							formatSpec = "%s" // Will use print_array_helper
						case "dict":
							formatSpec = "%s" // Will use print_dict_helper
						case "struct":
							formatSpec = "%s" // Will use print_struct_helper
						case "AhoyJSON*", "json":
							formatSpec = "%s" // Will use ahoy_json_stringify
						default:
							if spec, _ := fixedWidthSpec(argType); spec != "" {
								formatSpec = spec
							} else if strings.HasPrefix(argType, "array[") {
								// Check for typed collections
								formatSpec = "%s" // Will use print_array_helper
							} else if strings.HasPrefix(argType, "buffer[") {
								formatSpec = "%s" // Will use print_buffer_helper
							} else if strings.HasPrefix(argType, "dict[") {
								formatSpec = "%s" // Will use print_dict_helper
							} else if _, isStruct := gen.structs[argType]; isStruct {
								formatSpec = "%s" // Will use print_struct_helper
							} else if _, isStruct := gen.structs[strings.ToLower(argType)]; isStruct {
								// Check lowercase version for built-in types
								formatSpec = "%s" // Will use print_struct_helper
							} else {
								formatSpec = "%d"
							}
						}
					}

					formatParts = append(formatParts, formatSpec)
				}

				// Join with spaces and add newline
				formatStr := strings.Join(formatParts, " ") + "\\n"
				gen.output.WriteString("\"")
				gen.output.WriteString(formatStr)
				gen.output.WriteString("\"")

				// Output all arguments
				for idx, arg := range printArgs {
					gen.output.WriteString(", ")
					if tmp, ok := argTempFor[idx]; ok {
						gen.output.WriteString(tmp)
						continue
					}
					argType := gen.inferType(arg)

					// Check if argument is an enum itself (print the whole enum)
					if arg.Type == ahoy.NODE_IDENTIFIER && gen.isEnumType(arg.Value) {
						gen.output.WriteString("print_")
						gen.output.WriteString(arg.Value)
						gen.output.WriteString("()")
						continue
					}

					// Special handling for arrays and dicts
					if argType == "array" || strings.HasPrefix(argType, "array[") {
						// Check if we know the element type for this array
						if arg.Type == ahoy.NODE_IDENTIFIER {
							if elemType, exists := gen.arrayElementTypes[arg.Value]; exists {
								if elemType == "char*" || elemType == "string" {
									// String array - use special helper
									gen.arrayMethods["print_string_array"] = true
									gen.output.WriteString("print_string_array_helper(")
									gen.generateNode(arg)
									gen.output.WriteString(")")
								} else {
									// Int/numeric array - use regular helper
									gen.arrayMethods["print_array"] = true
									gen.output.WriteString("print_array_helper(")
									gen.generateNode(arg)
									gen.output.WriteString(")")
								}
							} else {
								// Unknown type, use default
								gen.arrayMethods["print_array"] = true
								gen.output.WriteString("print_array_helper(")
								gen.generateNode(arg)
								gen.output.WriteString(")")
							}
						} else {
							gen.arrayMethods["print_array"] = true
							gen.output.WriteString("print_array_helper(")
							gen.generateNode(arg)
							gen.output.WriteString(")")
						}
					} else if argType == "dict" || strings.HasPrefix(argType, "dict[") {
						gen.dictMethods["print_dict"] = true
						gen.output.WriteString("print_dict_helper(")
						gen.generateNode(arg)
						gen.output.WriteString(")")
					} else if strings.HasPrefix(argType, "buffer[") {
						gen.arrayMethods["print_buffer"] = true
						if bufferElemOf(argType) == "int" {
							gen.output.WriteString("print_buffer_int_helper(")
						} else {
							gen.output.WriteString("print_buffer_helper(")
						}
						gen.generateNode(arg)
						gen.output.WriteString(")")
					} else if argType == "AhoyJSON*" || argType == "json" {
						// JSON type - use stringify helper
						gen.output.WriteString("ahoy_json_stringify(")
						gen.generateNode(arg)
						gen.output.WriteString(")")
					} else if argType == "struct" || gen.structs[argType] != nil || gen.structs[strings.ToLower(argType)] != nil {
						// Struct type - use print helper
						gen.arrayMethods["print_struct"] = true
						gen.output.WriteString("print_struct_helper_")
						// Look up struct info to get the canonical name for print helper
						funcName := ""
						if structInfo := gen.structs[argType]; structInfo != nil {
							funcName = toCFuncName(structInfo.Name)
						} else if structInfo := gen.structs[strings.ToLower(argType)]; structInfo != nil {
							funcName = toCFuncName(structInfo.Name)
						} else {
							funcName = toCFuncName(argType)
						}
						gen.output.WriteString(funcName)
						gen.output.WriteString("(")
						gen.generateNode(arg)
						gen.output.WriteString(")")
					} else {
						// Check if this is dict access (returns double but may be string)
						if arg.Type == ahoy.NODE_DICT_ACCESS || gen.isDictIndexAccess(arg) {
							// Dict access returns double, but could be string - use format_dict_value
							dictName := arg.Value
							if arg.Type == ahoy.NODE_ARRAY_ACCESS {
								// Unified `[]` parsed as array in codegen mode;
								// emit through the dict reader.
								gen.output.WriteString("format_dict_value(")
								gen.output.WriteString(gen.nameExpr(dictName))
								gen.output.WriteString(", ")
								gen.generateNode(arg.Children[0])
								gen.output.WriteString(")")
							} else {
								gen.output.WriteString("format_dict_value(")
								// Cast dict to HashMap* if needed
								dictType := gen.inferType(arg)
								if dictType == "float" {
									// Check if the dict itself is generic
									varType := ""
									if vt, exists := gen.variables[dictName]; exists {
										varType = vt
									} else if vt, exists := gen.functionVars[dictName]; exists {
										varType = vt
									}
									if varType == "generic" || varType == "any" {
										gen.output.WriteString("(HashMap*)")
									}
								}
								gen.output.WriteString(dictName)
								gen.output.WriteString(", ")
								gen.generateNode(arg.Children[0])
								gen.output.WriteString(")")
							}
						} else if arg.Type == ahoy.NODE_IDENTIFIER {
							// Check if this variable came from dict access
							if dictName, isDictSourced := gen.dictSourcedVars[arg.Value]; isDictSourced {
								if key, hasKey := gen.dictSourcedKeys[arg.Value]; hasKey {
									gen.output.WriteString("format_dict_value(")
									gen.output.WriteString(dictName)
									gen.output.WriteString(", \"")
									gen.output.WriteString(key)
									gen.output.WriteString("\")")
								} else {
									gen.generateNode(arg)
								}
							} else {
								// Check if it's a double variable (from dict) that might be a string
								argType := gen.inferType(arg)
								if argType == "float" {
									// Could be a string from dict - cast via format helper if available
									// For now just generate normally, DrawText will handle casting
									gen.generateNode(arg)
								} else {
									gen.generateNode(arg)
								}
							}
						} else if arg.Type == ahoy.NODE_MEMBER_ACCESS && len(arg.Children) > 0 {
							objType := gen.inferType(arg.Children[0])
							if (objType == "HashMap*" || objType == "dict") && !isDictSizeMember(arg.Value) {
								// Use format_dict_value helper
								gen.output.WriteString("format_dict_value(")
								gen.generateNode(arg.Children[0])
								gen.output.WriteString(", \"")
								gen.output.WriteString(arg.Value)
								gen.output.WriteString("\")")
							} else {
								gen.generateNode(arg)
							}
						} else {
							gen.generateNode(arg)
						}
					}
				}
			}
			gen.output.WriteString(")")
			if len(argTemps) > 0 {
				for _, t := range argTemps {
					gen.output.WriteString("; free(")
					gen.output.WriteString(t.name)
					gen.output.WriteString(")")
				}
				for _, t := range hoistedCallTemps {
					gen.output.WriteString("; free(")
					gen.output.WriteString(t)
					gen.output.WriteString(")")
				}
				gen.output.WriteString("; })")
			} else if len(hoistedCallTemps) > 0 {
				for _, t := range hoistedCallTemps {
					gen.output.WriteString("; free(")
					gen.output.WriteString(t)
					gen.output.WriteString(")")
				}
			}
			return
		}

	case "log":
		// log|message, file_path| - logs to file with timestamp
		gen.includes["time.h"] = true
		if !contains(gen.orderedIncludes, "time.h") {
			gen.orderedIncludes = append(gen.orderedIncludes, "time.h")
		}

		gen.output.WriteString("({ ")
		gen.output.WriteString("FILE* __log_file = fopen(")
		if len(node.Children) >= 2 {
			gen.generateNode(node.Children[1]) // file_path
		} else {
			gen.output.WriteString("\"ahoy.log\"")
		}
		gen.output.WriteString(", \"a\"); ")
		gen.output.WriteString("if (__log_file) { ")
		gen.output.WriteString("time_t __now = time(NULL); ")
		gen.output.WriteString("char __time_buf[26]; ")
		gen.output.WriteString("struct tm* __tm_info = localtime(&__now); ")
		gen.output.WriteString("strftime(__time_buf, 26, \"%Y-%m-%d %H:%M:%S\", __tm_info); ")
		gen.output.WriteString("fprintf(__log_file, \"[%s] \", __time_buf); ")

		// Handle message formatting similar to print
		if len(node.Children) > 0 {
			firstArg := node.Children[0]
			if firstArg.Type == ahoy.NODE_STRING {
				formatStr := firstArg.Value
				gen.output.WriteString("fprintf(__log_file, \"")
				gen.output.WriteString(formatStr)
				gen.output.WriteString("\\n\"")
				// Add additional arguments if any (before file_path)
				for i := 1; i < len(node.Children)-1; i++ {
					gen.output.WriteString(", ")
					gen.generateNode(node.Children[i])
				}
				gen.output.WriteString("); ")
			} else {
				// Non-string message, convert to string representation
				gen.output.WriteString("fprintf(__log_file, \"%s\\n\", ")
				gen.generateNode(firstArg)
				gen.output.WriteString("); ")
			}
		}

		gen.output.WriteString("fclose(__log_file); } ")
		gen.output.WriteString("})")
		return

	case "panic":
		// panic|error| - prints error and exits
		gen.output.WriteString("({ printf(\"PANIC: \"); ")

		// Handle panic arguments similar to print
		if len(node.Children) > 0 {
			hasMultipleArgs := len(node.Children) > 1
			firstIsString := node.Children[0].Type == ahoy.NODE_STRING

			if firstIsString && !hasMultipleArgs {
				// Single string argument
				formatStr := node.Children[0].Value
				if !strings.HasSuffix(formatStr, "\\n") {
					formatStr += "\\n"
				}
				gen.output.WriteString("printf(\"")
				gen.output.WriteString(formatStr)
				gen.output.WriteString("\")")
			} else if firstIsString && (strings.Contains(node.Children[0].Value, "{}") || strings.Contains(node.Children[0].Value, "%")) {
				// Format string with placeholders
				formatStr := node.Children[0].Value
				args := node.Children[1:]

				processedFormat, processedArgs := gen.processFormatString(formatStr, args)

				if !strings.HasSuffix(processedFormat, "\\n") {
					processedFormat += "\\n"
				}

				// Heap-owned arguments (%v array/buffer images, fresh
				// strings) are bound to temporaries and freed after the
				// printf; everything else streams exactly as before.
				var fmtTemps []printTemp
				fmtTempFor := make(map[int]string)
				for idx, arg := range processedArgs {
					isMarker := arg.Type == ahoy.NODE_CALL && (arg.Value == "__print_array_helper" || arg.Value == "__print_buffer_helper")
					if !isMarker && !gen.valueAllocatesString(arg) {
						continue
					}
					// Method markings for the marker helpers were already
					// recorded by processFormatString; the buffered
					// generation below emits the helper call itself.
					tmp := fmt.Sprintf("__ph_%d", gen.varCounter)
					gen.varCounter++
					fmtTemps = append(fmtTemps, printTemp{name: tmp, init: gen.bufferedNode(arg)})
					fmtTempFor[idx] = tmp
				}
				if len(fmtTemps) > 0 {
					gen.output.WriteString("({ ")
					for _, t := range fmtTemps {
						gen.output.WriteString("char* ")
						gen.output.WriteString(t.name)
						gen.output.WriteString(" = ")
						gen.output.WriteString(t.init)
						gen.output.WriteString("; ")
					}
				}
				gen.output.WriteString("printf(")
				gen.output.WriteString("\"")
				gen.output.WriteString(processedFormat)
				gen.output.WriteString("\"")

				for idx, arg := range processedArgs {
					gen.output.WriteString(", ")
					if tmp, ok := fmtTempFor[idx]; ok {
						gen.output.WriteString(tmp)
						continue
					}
					gen.generateNode(arg)
				}
				gen.output.WriteString(")")
				if len(fmtTemps) > 0 {
					for _, t := range fmtTemps {
						gen.output.WriteString("; free(")
						gen.output.WriteString(t.name)
						gen.output.WriteString(")")
					}
					gen.output.WriteString("; })")
				}
			} else {
				// Multiple arguments or single non-string
				gen.output.WriteString("printf(")
				if len(node.Children) > 0 {
					formatParts := []string{}

					for _, arg := range node.Children {
						argType := gen.inferType(arg)
						formatSpec := ""

						switch argType {
						case "string", "char*", "const char*":
							formatSpec = "%s"
						case "int":
							formatSpec = "%d"
						case "intptr_t":
							formatSpec = "%ld"
						case "float", "double":
							formatSpec = "%g"
						case "bool":
							formatSpec = "%d"
						case "char":
							formatSpec = "%c"
						default:
							if spec, _ := fixedWidthSpec(argType); spec != "" {
								formatSpec = spec
							} else {
								formatSpec = "%d"
							}
						}

						formatParts = append(formatParts, formatSpec)
					}

					format := strings.Join(formatParts, " ") + "\\n"
					gen.output.WriteString("\"")
					gen.output.WriteString(format)
					gen.output.WriteString("\"")

					for _, arg := range node.Children {
						gen.output.WriteString(", ")
						gen.generateNode(arg)
					}
				}
				gen.output.WriteString(")")
			}
		}

		gen.output.WriteString("; ahoy_fatal_exit_at(")
		gen.output.WriteString(strconv.Quote(gen.currentFile))
		gen.output.WriteString(", ")
		gen.output.WriteString(strconv.Itoa(node.Line))
		gen.output.WriteString("); })")
		return

	case "sprintf", "format":
		// `sprintf|fmt, args...|` and `format|fmt, args...|` return a fresh
		// heap string. Sizing is dynamic (snprintf(NULL,0) probe + exact
		// malloc), so long paths (mkdir -p, exe-dir joins) never truncate
		// the way a fixed 256-byte buffer would. This is the user-level
		// replacement for C variadic snprintf: Ahoy has no direct variadic
		// C-call syntax, so all formatted building goes through here.
		// NOTE: arguments with side effects (calls) evaluate twice
		// (size probe + format); bind them first (`t: foo||` then
		// `format|"%d", t|`). Pure values (vars, literals) are unaffected.
		if len(node.Children) > 0 && node.Children[0].Type == ahoy.NODE_STRING {
			formatStr := node.Children[0].Value
			args := node.Children[1:]

			processedFormat, processedArgs := gen.processFormatString(formatStr, args)

			gen.output.WriteString("({ int __fmt_n = snprintf(NULL, 0, \"")
			gen.output.WriteString(processedFormat)
			gen.output.WriteString("\"")
			for _, arg := range processedArgs {
				gen.output.WriteString(", ")
				gen.generateNode(arg)
			}
			gen.output.WriteString("); char* __fmt_b = malloc(__fmt_n + 1); snprintf(__fmt_b, __fmt_n + 1, \"")
			gen.output.WriteString(processedFormat)
			gen.output.WriteString("\"")
			for _, arg := range processedArgs {
				gen.output.WriteString(", ")
				gen.generateNode(arg)
			}
			gen.output.WriteString("); __fmt_b; })")
		} else {
			// Non-literal format: fall back to empty string (checker flags it).
			gen.output.WriteString("ahoy_string_dup(\"\")")
		}

	case "__print_array_helper":
		// Special case for array printing - don't convert to PascalCase
		gen.output.WriteString("print_array_helper(")
		for i, arg := range node.Children {
			if i > 0 {
				gen.output.WriteString(", ")
			}
			gen.generateNode(arg)
		}
		gen.output.WriteString(")")

	case "__print_buffer_helper":
		// Special case for buffer printing - don't convert to PascalCase.
		// Lane follows the argument's spelling (int lane prints %d).
		if len(node.Children) > 0 && bufferElemOf(gen.inferType(node.Children[0])) == "int" {
			gen.output.WriteString("print_buffer_int_helper(")
		} else {
			gen.output.WriteString("print_buffer_helper(")
		}
		for i, arg := range node.Children {
			if i > 0 {
				gen.output.WriteString(", ")
			}
			gen.generateNode(arg)
		}
		gen.output.WriteString(")")

	// Type casts
	case "int":
		// int("42") parses the text. The plain C cast returned the pointer as an
		// int, so int("42") printed a huge address-like number.
		if len(node.Children) > 0 && gen.isStringExpr(node.Children[0]) {
			gen.output.WriteString("atoi(")
			gen.generateNode(node.Children[0])
			gen.output.WriteString(")")
			return
		}
		gen.output.WriteString("((int)(")
		if len(node.Children) > 0 {
			gen.generateNode(node.Children[0])
		}
		gen.output.WriteString("))")

	case "float":
		// float("1.5") parses the text, like int(string).
		if len(node.Children) > 0 && gen.isStringExpr(node.Children[0]) {
			gen.output.WriteString("atof(")
			gen.generateNode(node.Children[0])
			gen.output.WriteString(")")
			return
		}
		gen.output.WriteString("((float)(")
		if len(node.Children) > 0 {
			gen.generateNode(node.Children[0])
		}
		gen.output.WriteString("))")

	case "f32":
		// f32(x) narrows to 4-byte float, like float(x) but explicit.
		if len(node.Children) > 0 && gen.isStringExpr(node.Children[0]) {
			gen.output.WriteString("atof(")
			gen.generateNode(node.Children[0])
			gen.output.WriteString(")")
			return
		}
		gen.output.WriteString("((float)(")
		if len(node.Children) > 0 {
			gen.generateNode(node.Children[0])
		}
		gen.output.WriteString("))")

	case "i8", "u8", "i16", "u16", "i32", "u32", "i64", "u64":
		// Fixed-width integer casts: i64(x), u32(x), ... A string argument is
		// parsed (i64("42")), everything else is a numeric C cast.
		ct := gen.mapType(node.Value)
		if len(node.Children) > 0 && gen.isStringExpr(node.Children[0]) {
			switch node.Value {
			case "i64":
				gen.output.WriteString("((int64_t)atoll(")
			case "u64":
				gen.output.WriteString("((uint64_t)strtoull(")
			default:
				gen.output.WriteString("((" + ct + ")atoi(")
			}
			gen.generateNode(node.Children[0])
			if node.Value == "u64" {
				gen.output.WriteString(", 0, 10))")
			} else {
				gen.output.WriteString("))")
			}
			return
		}
		gen.output.WriteString("((" + ct + ")(")
		if len(node.Children) > 0 {
			gen.generateNode(node.Children[0])
		}
		gen.output.WriteString("))")

	case "buffer":
		// buffer(n) allocates a zeroed buffer[f32] of length n: one
		// flexible allocation (struct + data), length stored up front.
		gen.output.WriteString("({ int __n = ")
		if len(node.Children) > 0 {
			gen.generateNode(node.Children[0])
		} else {
			gen.output.WriteString("0")
		}
		gen.output.WriteString("; if (__n < 0) __n = 0; AhoyBufferF32* __b = calloc(1, sizeof(AhoyBufferF32) + (size_t)__n * sizeof(float)); __b->length = __n; __b; })")

	case "buffer_int":
		// buffer_int(n) allocates a zeroed buffer[int] of length n: the
		// int lane (int32 storage) for counts, grids and lookup tables.
		gen.output.WriteString("({ int __n = ")
		if len(node.Children) > 0 {
			gen.generateNode(node.Children[0])
		} else {
			gen.output.WriteString("0")
		}
		gen.output.WriteString("; if (__n < 0) __n = 0; AhoyBufferI32* __b = calloc(1, sizeof(AhoyBufferI32) + (size_t)__n * sizeof(int32_t)); __b->length = __n; __b; })")

	case "grow":
		// grow|buf, n| -> new buffer of the source lane, length n, with
		// min(len, n) copied. The source spelling decides the lane;
		// unknown sources stay float, as before.
		growElem := "f32"
		if len(node.Children) > 0 {
			if t := gen.inferType(node.Children[0]); strings.HasPrefix(t, "buffer[") {
				growElem = bufferElemOf(t)
			}
		}
		growStruct := bufferCStruct(growElem)
		growArith := bufferCarith(growElem)
		gen.output.WriteString("({ ")
		gen.output.WriteString(growStruct)
		gen.output.WriteString("* __old = ")
		if len(node.Children) > 0 {
			gen.generateNode(node.Children[0])
		} else {
			gen.output.WriteString("0")
		}
		gen.output.WriteString("; int __n = ")
		if len(node.Children) > 1 {
			gen.generateNode(node.Children[1])
		} else {
			gen.output.WriteString("0")
		}
		gen.output.WriteString("; if (__n < 0) __n = 0; ")
		gen.output.WriteString(growStruct)
		gen.output.WriteString("* __nb = calloc(1, sizeof(")
		gen.output.WriteString(growStruct)
		gen.output.WriteString(") + (size_t)__n * sizeof(")
		gen.output.WriteString(growArith)
		gen.output.WriteString(")); int __m = __old ? __old->length : 0; if (__m > __n) __m = __n; for (int __i = 0; __i < __m; __i++) __nb->data[__i] = __old->data[__i]; __nb->length = __n; __nb; })")

	case "to_bytes":
		// to_bytes|buf| -> array[int] image. Lane follows the source:
		// f32 images carry float bits, int images int32 bits, each with
		// a lane tag the matching reader requires.
		gen.arrayMethods["bytes"] = true
		if len(node.Children) > 0 {
			if t := gen.inferType(node.Children[0]); strings.HasPrefix(t, "buffer[") && bufferElemOf(t) == "int" {
				gen.output.WriteString("ahoy_buffer_int_to_bytes(")
				gen.generateNode(node.Children[0])
				gen.output.WriteString(")")
				return
			}
		}
		gen.output.WriteString("ahoy_buffer_to_bytes(")
		if len(node.Children) > 0 {
			gen.generateNode(node.Children[0])
		} else {
			gen.output.WriteString("0")
		}
		gen.output.WriteString(")")

	case "from_bytes":
		// from_bytes|bytes| -> buffer[f32]: verified rebuild, empty when
		// the image is corrupt or a different lane.
		gen.arrayMethods["bytes"] = true
		gen.output.WriteString("ahoy_buffer_from_bytes(")
		if len(node.Children) > 0 {
			gen.generateNode(node.Children[0])
		} else {
			gen.output.WriteString("0")
		}
		gen.output.WriteString(")")

	case "from_bytes_int":
		// from_bytes_int|bytes| -> buffer[int]: the int-lane reader.
		gen.arrayMethods["bytes"] = true
		gen.output.WriteString("ahoy_buffer_int_from_bytes(")
		if len(node.Children) > 0 {
			gen.generateNode(node.Children[0])
		} else {
			gen.output.WriteString("0")
		}
		gen.output.WriteString(")")

	case "from_bytes_ok":
		// from_bytes_ok|bytes| -> bool: the verifier alone, no rebuild.
		gen.arrayMethods["bytes"] = true
		gen.output.WriteString("ahoy_buffer_from_bytes_ok(")
		if len(node.Children) > 0 {
			gen.generateNode(node.Children[0])
		} else {
			gen.output.WriteString("0")
		}
		gen.output.WriteString(")")

	case "char":
		gen.output.WriteString("((char)(")
		if len(node.Children) > 0 {
			gen.generateNode(node.Children[0])
		}
		gen.output.WriteString("))")

	case "string":
		// String cast - convert number to string
		if len(node.Children) > 0 {
			argType := gen.inferType(node.Children[0])
			gen.output.WriteString("({ char* __cast_buf = malloc(32); ")

			switch argType {
			case "int":
				gen.output.WriteString("sprintf(__cast_buf, \"%d\", ")
				gen.generateNode(node.Children[0])
				gen.output.WriteString("); __cast_buf; })")
			case "float":
				gen.output.WriteString("sprintf(__cast_buf, \"%f\", ")
				gen.generateNode(node.Children[0])
				gen.output.WriteString("); __cast_buf; })")
			case "char":
				gen.output.WriteString("sprintf(__cast_buf, \"%c\", ")
				gen.generateNode(node.Children[0])
				gen.output.WriteString("); __cast_buf; })")
			case "bool":
				gen.output.WriteString("sprintf(__cast_buf, \"%s\", ")
				gen.generateNode(node.Children[0])
				gen.output.WriteString(" ? \"true\" : \"false\"); __cast_buf; })")
			default:
				// Already a string or unknown - just pass through
				gen.generateNode(node.Children[0])
			}
		}

	case "read_json":
		// Mark that JSON is used
		if !gen.useJSON {
			gen.useJSON = true
			// Register JSON function return types immediately
			gen.registerJSONFunctionTypes()
		}
		// read_json returns (AhoyJSON*, char* error)
		gen.output.WriteString("ahoy_json_read(")
		if len(node.Children) > 0 {
			gen.generateNode(node.Children[0])
		}
		gen.output.WriteString(")")

	case "write_json":
		// Mark that JSON is used
		if !gen.useJSON {
			gen.useJSON = true
			// Register JSON function return types immediately
			gen.registerJSONFunctionTypes()
		}
		// write_json(filename, json) returns char* error
		gen.output.WriteString("ahoy_json_write(")
		if len(node.Children) > 0 {
			gen.generateNode(node.Children[0])
		}
		if len(node.Children) > 1 {
			gen.output.WriteString(", ")
			gen.generateNode(node.Children[1])
		}
		gen.output.WriteString(")")

	case "from_code":
		// from_code|cp| encodes one Unicode codepoint as UTF-8 (fresh
		// string). Mirrors the insert_at encoder so text-area code can
		// build strings without C pointer arithmetic.
		gen.output.WriteString("({ int __cp = ")
		if len(node.Children) > 0 {
			gen.generateNode(node.Children[0])
		} else {
			gen.output.WriteString("0")
		}
		gen.output.WriteString("; char* __s = malloc(4); int __n = 1;")
		gen.output.WriteString(" if (__cp < 0) __cp = 0;")
		gen.output.WriteString(" if (__cp < 0x80) { __s[0]=(char)__cp; __n=1; }")
		gen.output.WriteString(" else if (__cp < 0x800) { __s[0]=(char)(0xC0|(__cp>>6)); __s[1]=(char)(0x80|(__cp&0x3F)); __n=2; }")
		gen.output.WriteString(" else if (__cp < 0x10000) { __s[0]=(char)(0xE0|(__cp>>12)); __s[1]=(char)(0x80|((__cp>>6)&0x3F)); __s[2]=(char)(0x80|(__cp&0x3F)); __n=3; }")
		gen.output.WriteString(" else { __s[0]='?'; __n=1; } __s[__n]=0; __s; })")

	case "sb_new", "sb_add", "sb_add_int", "sb_add_float",
		"sb_text", "sb_length", "sb_clear", "sb_free", "sb_save":
		gen.sbBuiltins[node.Value] = true
		gen.output.WriteString("ahoy_std_")
		gen.output.WriteString(node.Value)
		gen.output.WriteString("(")
		for i, child := range node.Children {
			if i > 0 {
				gen.output.WriteString(", ")
			}
			gen.generateNode(child)
		}
		gen.output.WriteString(")")

	case "path_join", "path_parent", "path_name", "path_ends_with",
		"fs_exists", "fs_is_dir", "fs_mkdir", "fs_mkdirp", "fs_write",
		"fs_remove", "fs_copy", "fs_rename", "fs_list", "fs_mtime",
		"fs_read_text", "fs_read_bytes", "fs_write_bytes", "exec_capture",
		"bytes_to_string", "string_to_bytes",
		"shell_quote", "clipboard_set", "env_get",
		"ptr_u8_at", "ptr_set_u8", "ptr_i32_at", "ptr_set_i32",
		"ptr_f32_at", "ptr_set_f32", "ptr_str_at",
		"clock_string", "clock_ms", "cwd", "exe_dir",
		"spawn_detached", "pid_alive", "proc_kill", "open_folder":
		// Filesystem/path/clock/process stdlib: one C helper per
		// builtin, emitted on demand by writeFsStdlibHelpers. Helpers
		// use the ahoy_std_ prefix so they never collide with bell's
		// glue.h (ahoy_fs_list et al. are static there).
		gen.fsBuiltins[node.Value] = true
		if node.Value == "fs_list" || node.Value == "fs_read_bytes" || node.Value == "string_to_bytes" {
			gen.arrayImpls = true
		}
		gen.output.WriteString("ahoy_std_")
		gen.output.WriteString(node.Value)
		gen.output.WriteString("(")
		for i, child := range node.Children {
			if i > 0 {
				gen.output.WriteString(", ")
			}
			gen.generateNode(child)
		}
		gen.output.WriteString(")")

	default:
		gen.output.WriteString(funcName)
		gen.output.WriteString("(")

		// Check if we have parameter type information for this function
		paramTypes, hasParamInfo := gen.functionParamTypes[node.Value]

		// Check for implicit named arguments (all args are identifiers matching param names)
		paramNames, hasParamNames := gen.functionParamNames[node.Value]
		if hasParamNames && hasParamInfo && len(node.Children) == len(paramNames) {
			allArgsAreIdentifiers := true
			allMatchParamNames := true

			for _, arg := range node.Children {
				if arg.Type != ahoy.NODE_IDENTIFIER {
					allArgsAreIdentifiers = false
					break
				}
			}

			if allArgsAreIdentifiers {
				// Check if all argument names match parameter names (in any order)
				argNamesMap := make(map[string]bool)
				for _, arg := range node.Children {
					argNamesMap[arg.Value] = true
				}

				for _, paramName := range paramNames {
					if !argNamesMap[paramName] {
						allMatchParamNames = false
						break
					}
				}

				// If all arguments are identifiers matching parameter names, reorder them
				if allMatchParamNames {
					reorderedChildren := make([]*ahoy.ASTNode, len(paramNames))
					for i, paramName := range paramNames {
						// Find the argument with this parameter name
						for _, arg := range node.Children {
							if arg.Value == paramName {
								reorderedChildren[i] = arg
								break
							}
						}
					}
					node.Children = reorderedChildren
				}
			}
		}

		// Check if any arguments are named (node.Value == "named_arg")
		hasNamedArgs := false
		for _, arg := range node.Children {
			if arg.Type == ahoy.NODE_BINARY_OP && arg.Value == "named_arg" {
				hasNamedArgs = true
				break
			}
		}

		if hasNamedArgs {
			// Handle named arguments by reordering based on function signature
			paramNames, hasParamNames := gen.functionParamNames[node.Value]

			if hasParamNames && hasParamInfo {
				// Create a map to store arguments by name
				namedArgs := make(map[string]*ahoy.ASTNode)
				positionalArgs := []*ahoy.ASTNode{}
				positionalIndex := 0

				// Separate named and positional arguments
				for _, arg := range node.Children {
					if arg.Type == ahoy.NODE_BINARY_OP && arg.Value == "named_arg" {
						argName := arg.Children[0].Value
						namedArgs[argName] = arg.Children[1]
					} else {
						positionalArgs = append(positionalArgs, arg)
					}
				}

				// Generate arguments in the order defined by function signature
				for i, paramName := range paramNames {
					if i > 0 {
						gen.output.WriteString(", ")
					}

					// Check if this parameter was provided as named argument
					if argNode, exists := namedArgs[paramName]; exists {
						// Automatic numeric type casting for user-defined function parameters
						if hasParamInfo && i < len(paramTypes) {
							paramType := strings.TrimSpace(paramTypes[i])
							argType := gen.inferType(argNode)

							isIntParam := paramType == "int"
							isFloatParam := paramType == "float" || paramType == "double"
							isIntArg := argType == "int"
							isFloatArg := argType == "float" || argType == "double"

							// Cast int to float/double when needed
							if isFloatParam && isIntArg {
								gen.output.WriteString("(")
								gen.output.WriteString(paramType)
								gen.output.WriteString(")")
							}
							// Cast float/double to int when needed
							if isIntParam && isFloatArg {
								gen.output.WriteString("(")
								gen.output.WriteString(paramType)
								gen.output.WriteString(")")
							}
						}

						if hasParamInfo && i < len(paramTypes) && (paramTypes[i] == "generic" || paramTypes[i] == "any") {
							argType := gen.inferType(argNode)
							// Cast all pointer types to intptr_t for generic/any parameters
							if argType == "string" || argType == "char*" || argType == "const char*" ||
								argType == "array" || strings.HasPrefix(argType, "array[") ||
								argType == "dict" || strings.HasPrefix(argType, "dict[") || strings.HasPrefix(argType, "dict<") ||
								argType == "HashMap*" || strings.HasSuffix(argType, "*") {
								gen.output.WriteString("(intptr_t)")
							}
						}
						gen.generateMaybeCharArg(argNode, paramTypes, i, hasParamInfo)
					} else if positionalIndex < len(positionalArgs) {
						// Use positional argument
						argNode := positionalArgs[positionalIndex]
						positionalIndex++

						// Automatic numeric type casting for user-defined function parameters
						if hasParamInfo && i < len(paramTypes) {
							paramType := strings.TrimSpace(paramTypes[i])
							argType := gen.inferType(argNode)

							isIntParam := paramType == "int"
							isFloatParam := paramType == "float" || paramType == "double"
							isIntArg := argType == "int"
							isFloatArg := argType == "float" || argType == "double"

							// Cast int to float/double when needed
							if isFloatParam && isIntArg {
								gen.output.WriteString("(")
								gen.output.WriteString(paramType)
								gen.output.WriteString(")")
							}
							// Cast float/double to int when needed
							if isIntParam && isFloatArg {
								gen.output.WriteString("(")
								gen.output.WriteString(paramType)
								gen.output.WriteString(")")
							}
						}

						if hasParamInfo && i < len(paramTypes) && (paramTypes[i] == "generic" || paramTypes[i] == "any") {
							argType := gen.inferType(argNode)
							// Cast all pointer types to intptr_t for generic/any parameters
							if argType == "string" || argType == "char*" || argType == "const char*" ||
								argType == "array" || strings.HasPrefix(argType, "array[") ||
								argType == "dict" || strings.HasPrefix(argType, "dict[") || strings.HasPrefix(argType, "dict<") ||
								argType == "HashMap*" || strings.HasSuffix(argType, "*") {
								gen.output.WriteString("(intptr_t)")
							}
						}
						gen.generateMaybeCharArg(argNode, paramTypes, i, hasParamInfo)
					} else {
						// Parameter not provided - use default value
						paramDefaults, hasDefaults := gen.functionParamDefaults[node.Value]
						if hasDefaults && i < len(paramDefaults) && paramDefaults[i] != nil {
							// Generate the default value
							gen.generateNode(paramDefaults[i])
						} else {
							// No default value - error case
							gen.output.WriteString("0 /* missing arg */")
						}
					}
				}
			} else {
				// No parameter info - generate in order provided
				for i, arg := range node.Children {
					if i > 0 {
						gen.output.WriteString(", ")
					}

					if arg.Type == ahoy.NODE_BINARY_OP && arg.Value == "named_arg" {
						gen.generateMaybeCharArg(arg.Children[1], nil, 0, false)
					} else {
						gen.generateMaybeCharArg(arg, nil, 0, false)
					}
				}
			}
		} else {
			// Regular positional arguments
			// Check if we have C function parameter type information
			cParamTypes, hasCParamInfo := gen.cFunctionParamTypes[node.Value]

			for i, arg := range node.Children {
				if i > 0 {
					gen.output.WriteString(", ")
				}

				// An imported function's callback parameter takes a raw C function
				// pointer, not an AhoyFn.
				if hasCParamInfo && i < len(cParamTypes) && gen.cFuncPtrTypedefs[cParamTypes[i]] != nil {
					if gen.emitCCallbackArg(arg) {
						continue
					}
				}

				// Special case: DrawText first parameter expects char*, cast doubles from dict
				if funcName == "DrawText" && i == 0 {
					argType := gen.inferType(arg)
					if argType == "float" {
						// Dict access returns double, cast to char* for string values
						gen.output.WriteString("(char*)(intptr_t)")
					}
				}

				// Check if C function parameter is void* or const void* - add & for non-pointer arguments
				if hasCParamInfo && i < len(cParamTypes) {
					paramType := cParamTypes[i]
					if paramType == "void *" || paramType == "const void *" ||
						paramType == "void*" || paramType == "const void*" {
						argType := gen.inferType(arg)
						// Only add & if the argument is not already a pointer type
						// AND the argument is a variable (not a literal, constant, or enum)
						isLValue := arg.Type == ahoy.NODE_IDENTIFIER &&
							!gen.isConstantOrEnum(arg.Value)
						if isLValue && !strings.HasSuffix(argType, "*") && argType != "array" &&
							!strings.HasPrefix(argType, "array[") && argType != "dict" &&
							!strings.HasPrefix(argType, "dict[") && argType != "HashMap*" &&
							!strings.HasPrefix(argType, "buffer[") &&
							argType != "AhoyArray*" && argType != "string" && argType != "char*" {
							gen.output.WriteString("&")
						}
					}
				}

				// Automatic numeric type casting for C function parameters
				if hasCParamInfo && i < len(cParamTypes) {
					paramType := strings.TrimSpace(cParamTypes[i])
					argType := gen.inferType(arg)

					// Map C types to their normalized forms
					normalizeType := func(t string) string {
						t = strings.TrimSpace(t)
						t = strings.TrimPrefix(t, "const ")
						t = strings.TrimSpace(t)
						return t
					}

					paramType = normalizeType(paramType)
					argType = normalizeType(argType)

					isIntParam := paramType == "int" || paramType == "int32_t" ||
						paramType == "int16_t" || paramType == "int8_t" ||
						paramType == "uint32_t" || paramType == "uint16_t" ||
						paramType == "uint8_t" || paramType == "unsigned int" ||
						paramType == "short" || paramType == "unsigned short" ||
						paramType == "long" || paramType == "unsigned long"

					isFloatParam := paramType == "float" || paramType == "double"

					isIntArg := argType == "int" || argType == "int32_t" ||
						argType == "int16_t" || argType == "int8_t" ||
						argType == "uint32_t" || argType == "uint16_t" ||
						argType == "uint8_t"

					isFloatArg := argType == "float" || argType == "double"

					// Cast int to float/double when needed
					if isFloatParam && isIntArg {
						gen.output.WriteString("(")
						gen.output.WriteString(paramType)
						gen.output.WriteString(")")
					}
					// Cast float/double to int when needed
					if isIntParam && isFloatArg {
						gen.output.WriteString("(")
						gen.output.WriteString(paramType)
						gen.output.WriteString(")")
					}
				}

				// Automatic numeric type casting for user-defined function parameters
				if hasParamInfo && i < len(paramTypes) {
					paramType := strings.TrimSpace(paramTypes[i])
					argType := gen.inferType(arg)

					isIntParam := paramType == "int"
					isFloatParam := paramType == "float" || paramType == "double"
					isIntArg := argType == "int"
					isFloatArg := argType == "float" || argType == "double"

					// Cast int to float/double when needed
					if isFloatParam && isIntArg {
						gen.output.WriteString("(")
						gen.output.WriteString(paramType)
						gen.output.WriteString(")")
					}
					// Cast float/double to int when needed
					if isIntParam && isFloatArg {
						gen.output.WriteString("(")
						gen.output.WriteString(paramType)
						gen.output.WriteString(")")
					}
				}

				// If this parameter is generic/any, cast pointer types to intptr_t
				if hasParamInfo && i < len(paramTypes) && (paramTypes[i] == "generic" || paramTypes[i] == "any") {
					argType := gen.inferType(arg)
					// Cast all pointer types (strings, arrays, dicts, structs) to intptr_t
					if argType == "string" || argType == "char*" || argType == "const char*" ||
						argType == "array" || strings.HasPrefix(argType, "array[") ||
						argType == "dict" || strings.HasPrefix(argType, "dict[") || strings.HasPrefix(argType, "dict<") ||
						argType == "HashMap*" || strings.HasSuffix(argType, "*") {
						gen.output.WriteString("(intptr_t)")
					}
				}

				// A flat buffer passed to a C data-pointer parameter (float*,
				// double*, void*) decays to its storage: buffers already ARE
				// pointers, so no & is added above and only ->data is needed.
				if hasCParamInfo && i < len(cParamTypes) {
					paramType := strings.TrimSpace(cParamTypes[i])
					paramType = strings.TrimPrefix(paramType, "const ")
					paramType = strings.TrimSpace(paramType)
					argType := gen.inferType(arg)
					if (paramType == "float*" || paramType == "float *" ||
						paramType == "double*" || paramType == "double *" ||
						paramType == "void*" || paramType == "void *") &&
						strings.HasPrefix(argType, "buffer[") {
						gen.output.WriteString("(")
						gen.generateNode(arg)
						gen.output.WriteString(")->data")
						continue
					}
				}

				gen.generateMaybeCharArg(arg, paramTypes, i, hasParamInfo)
			}
		}
		gen.output.WriteString(")")
	}
}

// generateMaybeCharArg emits a call argument into a possibly char-typed
// parameter slot: a 1-character string literal coerces to 'x', everything
// else emits normally.
func (gen *CodeGenerator) generateMaybeCharArg(arg *ahoy.ASTNode, paramTypes []string, i int, hasParamInfo bool) {
	if hasParamInfo && i < len(paramTypes) && strings.TrimSpace(paramTypes[i]) == "char" {
		gen.generateCharSlot(arg)
		return
	}
	// FFI: pass strings by pointer (borrowed) by default. C calls in
	// Bell are non-retaining for text (raylib reads immediately); retaining
	// callers must strdup explicitly. Promoting here leaked per frame because
	// the strdup'd copy was never freed.
	_ = gen.inForeignCall
	gen.generateNode(arg)
}

// generateCharString lifts a char-typed value to a 1-character C string
// for concatenation. Stack storage: the concat copies it immediately,
// so nothing dangles.
func (gen *CodeGenerator) generateCharString(node *ahoy.ASTNode) {
	gen.output.WriteString("({ char _cs[2] = {")
	gen.generateCharSlot(node)
	gen.output.WriteString(", 0}; _cs; })")
}

// isCharExpr reports whether an operand is a char: a char variable,
// literal, call result or index read. Used to lift string + char.
func (gen *CodeGenerator) isCharExpr(n *ahoy.ASTNode) bool {
	if n == nil {
		return false
	}
	if n.Type == ahoy.NODE_CHAR {
		return true
	}
	if n.Type == ahoy.NODE_STRING {
		return len([]rune(n.Value)) == 1
	}
	return gen.inferType(n) == "char"
}

// isStringExpr reports whether an operand is a string (or a char* from C), so
// equality on it has to compare contents rather than pointers.
func (gen *CodeGenerator) isStringExpr(n *ahoy.ASTNode) bool {
	if n == nil {
		return false
	}
	return isStringTypeName(gen.inferType(n))
}

// isStringTypeName reports whether an inferred type name is a string type.
func isStringTypeName(t string) bool {
	return t == "string" || t == "char*" || t == "const char*"
}

// isFnExpr reports whether an operand is a function value (a named reference
// &foo, a fn-typed variable/parameter, or a member read of an fn-typed struct
// field). Function values lower to the AhoyFn struct, so == on them would not
// compile; equality has to compare the entry point and environment instead.
func (gen *CodeGenerator) isFnExpr(n *ahoy.ASTNode) bool {
	if n == nil {
		return false
	}
	if n.Type == ahoy.NODE_UNARY_OP && n.Value == "&" && len(n.Children) == 1 &&
		n.Children[0].Type == ahoy.NODE_IDENTIFIER && gen.userFunctions[n.Children[0].Value] {
		return true
	}
	t := gen.inferType(n)
	if strings.HasSuffix(t, "*") {
		if inner := strings.TrimSuffix(t, "*"); ahoy.IsFunctionType(inner) {
			return true
		}
	}
	return ahoy.IsFunctionType(t)
}

// checkedArrayElem returns the tracked element type for an array variable,
// verifying it against the variable's declared type. A tracked entry that
// disagrees with an explicit array[T] declaration means the compiler lost
// information (the stale-entry class that read string elements as int and
// segfaulted); that is a loud internal error, never a silent fallback.
// Genuinely unknown arrays (no entry, untyped/any declarations) still fall
// through quietly - only provable disagreement aborts. On mismatch the
// declared type is returned so any further output stays consistent, but
// compilation always stops via hasError.
func (gen *CodeGenerator) checkedArrayElem(arrayName string, node *ahoy.ASTNode) (string, bool) {
	elem, ok := gen.arrayElementTypes[arrayName]
	if !ok {
		return "", false
	}
	declared := ""
	if t, exists := gen.functionVars[arrayName]; exists {
		declared = t
	} else if t, exists := gen.variables[arrayName]; exists {
		declared = t
	}
	want := ""
	if strings.HasPrefix(declared, "array[") && strings.HasSuffix(declared, "]") {
		want = strings.TrimSuffix(strings.TrimPrefix(declared, "array["), "]")
	}
	if want == "" || want == "any" || want == "generic" || elem == "any" || elem == "generic" || want == elem {
		return elem, true
	}
	if gen.reportedElemMismatch == nil {
		gen.reportedElemMismatch = make(map[string]bool)
	}
	if !gen.reportedElemMismatch[arrayName] {
		gen.reportedElemMismatch[arrayName] = true
		file := ""
		line := 0
		if node != nil {
			file = node.File
			line = node.Line
		}
		if file == "" {
			file = gen.currentFile
		}
		if file == "" {
			file = gen.sourceFilename
		}
		fmt.Printf("\n❌ Internal compiler error at %s:%d: array '%s' is declared %s but tracked as array[%s]; refusing to guess (this stale-entry bug segfaults). Please report this.\n\n", file, line, arrayName, declared, elem)
		gen.hasError = true
	}
	return want, true
}

// printTemp is one bound temporary for a printf argument whose image is
// heap-owned (a container print helper result or a fresh string): bound
// before the printf, freed after it.
type printTemp struct {
	name string
	init string
}

// printHelperName reports the C helper a path-3 print argument needs, or ""
// when the argument streams inline. Mirrors the emission branches exactly
// (including their method-marking side effects, which gate the helper
// definitions); the caller binds the result to a temporary and frees it.
func (gen *CodeGenerator) printHelperName(arg *ahoy.ASTNode) string {
	argType := gen.inferType(arg)
	if arg.Type == ahoy.NODE_IDENTIFIER && gen.isEnumType(arg.Value) {
		return "print_" + arg.Value
	}
	if argType == "array" || strings.HasPrefix(argType, "array[") {
		if arg.Type == ahoy.NODE_IDENTIFIER {
			if elemType, exists := gen.arrayElementTypes[arg.Value]; exists {
				if elemType == "char*" || elemType == "string" {
					gen.arrayMethods["print_string_array"] = true
					return "print_string_array_helper"
				}
				gen.arrayMethods["print_array"] = true
				return "print_array_helper"
			}
			gen.arrayMethods["print_array"] = true
			return "print_array_helper"
		}
		gen.arrayMethods["print_array"] = true
		return "print_array_helper"
	}
	if argType == "dict" || strings.HasPrefix(argType, "dict[") {
		gen.dictMethods["print_dict"] = true
		return "print_dict_helper"
	}
	if strings.HasPrefix(argType, "buffer[") {
		gen.arrayMethods["print_buffer"] = true
		if bufferElemOf(argType) == "int" {
			return "print_buffer_int_helper"
		}
		return "print_buffer_helper"
	}
	if argType == "struct" || gen.structs[argType] != nil || gen.structs[strings.ToLower(argType)] != nil {
		gen.arrayMethods["print_struct"] = true
		funcName := ""
		if structInfo := gen.structs[argType]; structInfo != nil {
			funcName = toCFuncName(structInfo.Name)
		} else if structInfo := gen.structs[strings.ToLower(argType)]; structInfo != nil {
			funcName = toCFuncName(structInfo.Name)
		} else {
			funcName = toCFuncName(argType)
		}
		return "print_struct_helper_" + funcName
	}
	// ahoy_json_stringify, format_dict_value and plain values use static
	// or borrowed storage: inline, nothing to free.
	return ""
}

func (gen *CodeGenerator) generateBinaryOp(node *ahoy.ASTNode) {
	switch node.Value {
	case "is":
		if len(node.Children) >= 2 && gen.isFnExpr(node.Children[0]) && gen.isFnExpr(node.Children[1]) {
			// Function values compare by identity: entry point plus captured
			// environment. AhoyFn is a struct, so plain == would not compile.
			// Each side is bound once (statement expression) so operands with
			// calls are evaluated exactly once.
			n := gen.varCounter
			gen.varCounter++
			gen.output.WriteString("({ AhoyFn _ahfn_a_")
			fmt.Fprintf(gen.output, "%d", n)
			gen.output.WriteString(" = (")
			gen.generateNode(node.Children[0])
			gen.output.WriteString("); AhoyFn _ahfn_b_")
			fmt.Fprintf(gen.output, "%d", n)
			gen.output.WriteString(" = (")
			gen.generateNode(node.Children[1])
			gen.output.WriteString("); (_ahfn_a_")
			fmt.Fprintf(gen.output, "%d", n)
			gen.output.WriteString(".fn == _ahfn_b_")
			fmt.Fprintf(gen.output, "%d", n)
			gen.output.WriteString(".fn && _ahfn_a_")
			fmt.Fprintf(gen.output, "%d", n)
			gen.output.WriteString(".env == _ahfn_b_")
			fmt.Fprintf(gen.output, "%d", n)
			gen.output.WriteString(".env); })")
			return
		}
		if gen.isStringExpr(node.Children[0]) && gen.isStringExpr(node.Children[1]) {
			// Strings compare by value. `a is b` on two char* was pointer
			// equality, so two equal strings read as different and a name
			// lookup over an array of strings never matched.
			gen.output.WriteString("(strcmp(")
			gen.generateNode(node.Children[0])
			gen.output.WriteString(", ")
			gen.generateNode(node.Children[1])
			gen.output.WriteString(") == 0)")
			return
		}
		gen.output.WriteString("(")
		gen.generateNode(node.Children[0])
		gen.output.WriteString(" == ")
		gen.generateNode(node.Children[1])
		gen.output.WriteString(")")
	case "or":
		gen.output.WriteString("(")
		gen.generateNode(node.Children[0])
		gen.output.WriteString(" || ")
		gen.generateNode(node.Children[1])
		gen.output.WriteString(")")
	case "and":
		gen.output.WriteString("(")
		gen.generateNode(node.Children[0])
		gen.output.WriteString(" && ")
		gen.generateNode(node.Children[1])
		gen.output.WriteString(")")
	case "band":
		gen.output.WriteString("(")
		gen.generateNode(node.Children[0])
		gen.output.WriteString(" & ")
		gen.generateNode(node.Children[1])
		gen.output.WriteString(")")
	case "bor":
		gen.output.WriteString("(")
		gen.generateNode(node.Children[0])
		gen.output.WriteString(" | ")
		gen.generateNode(node.Children[1])
		gen.output.WriteString(")")
	case "bxor":
		gen.output.WriteString("(")
		gen.generateNode(node.Children[0])
		gen.output.WriteString(" ^ ")
		gen.generateNode(node.Children[1])
		gen.output.WriteString(")")
	case "shl":
		gen.output.WriteString("(")
		gen.generateNode(node.Children[0])
		gen.output.WriteString(" << ")
		gen.generateNode(node.Children[1])
		gen.output.WriteString(")")
	case "shr":
		gen.output.WriteString("(")
		gen.generateNode(node.Children[0])
		gen.output.WriteString(" >> ")
		gen.generateNode(node.Children[1])
		gen.output.WriteString(")")
	case "+":
		if len(node.Children) >= 2 {
			left, right := node.Children[0], node.Children[1]
			// A nested string concat is always a fresh heap value (every
			// string-typed "+" shape allocates), even when inference cannot
			// see through the operand to prove it via valueAllocatesString.
			// Without this the outer concat copies the middle temp and
			// nobody frees it (per-iteration leak in accumulator loops).
			isFreshOperand := func(n *ahoy.ASTNode) bool {
				if gen.valueAllocatesString(n) {
					return true
				}
				return n.Type == ahoy.NODE_BINARY_OP && n.Value == "+" && gen.isStringExpr(n)
			}
			if gen.isCharExpr(left) != gen.isCharExpr(right) &&
				(gen.isStringExpr(left) || gen.isStringExpr(right)) {
				// string + char (either order): lift the char to a
				// 1-character string. char + char stays arithmetic.
				gen.stringMethods["concat"] = true
				// Render one side into text, honoring the char lift.
				renderConcatSide := func(n *ahoy.ASTNode, isStr bool) string {
					savedOutput := gen.output
					savedIndent := gen.indent
					gen.output = &strings.Builder{}
					gen.indent = 0
					if isStr {
						gen.generateNode(n)
					} else {
						gen.generateCharString(n)
					}
					text := gen.output.String()
					gen.output = savedOutput
					gen.indent = savedIndent
					return text
				}
				leftIsStr, rightIsStr := gen.isStringExpr(left), gen.isStringExpr(right)
				if !isFreshOperand(left) && !isFreshOperand(right) {
					gen.output.WriteString("ahoy_string_concat(")
					gen.output.WriteString(renderConcatSide(left, leftIsStr))
					gen.output.WriteString(", ")
					gen.output.WriteString(renderConcatSide(right, rightIsStr))
					gen.output.WriteString(")")
					return
				}
				// A fresh string operand would leak: the outer concat
				// copies it and nobody frees it. Stash, concat, free.
				leftText := renderConcatSide(left, leftIsStr)
				rightText := renderConcatSide(right, rightIsStr)
				leftUse, rightUse := leftText, rightText
				gen.output.WriteString("({ ")
				if isFreshOperand(left) {
					leftUse = fmt.Sprintf("_ct_%d", gen.varCounter)
					gen.varCounter++
					gen.output.WriteString("char* ")
					gen.output.WriteString(leftUse)
					gen.output.WriteString(" = ")
					gen.output.WriteString(leftText)
					gen.output.WriteString("; ")
				}
				if isFreshOperand(right) {
					rightUse = fmt.Sprintf("_ct_%d", gen.varCounter)
					gen.varCounter++
					gen.output.WriteString("char* ")
					gen.output.WriteString(rightUse)
					gen.output.WriteString(" = ")
					gen.output.WriteString(rightText)
					gen.output.WriteString("; ")
				}
				gen.output.WriteString("char* _cr = ahoy_string_concat(")
				gen.output.WriteString(leftUse)
				gen.output.WriteString(", ")
				gen.output.WriteString(rightUse)
				gen.output.WriteString("); ")
				if isFreshOperand(left) {
					gen.output.WriteString("free(")
					gen.output.WriteString(leftUse)
					gen.output.WriteString("); ")
				}
				if isFreshOperand(right) {
					gen.output.WriteString("free(")
					gen.output.WriteString(rightUse)
					gen.output.WriteString("); ")
				}
				gen.output.WriteString("_cr; })")
				return
			}
		}
		if len(node.Children) >= 2 && gen.isStringExpr(node.Children[0]) && gen.isStringExpr(node.Children[1]) {
			// String concatenation: + on two strings builds a new string.
			gen.stringMethods["concat"] = true
			left, right := node.Children[0], node.Children[1]
			// A nested string concat is always a fresh heap value (every
			// string-typed "+" shape allocates), even when inference cannot
			// see through the operand to prove it via valueAllocatesString.
			// Without this the outer concat copies the middle temp and
			// nobody frees it (per-iteration leak in accumulator loops).
			// (isFreshOperand is also defined for the char-mix branch
			// above; this is a separate scope for this branch.)
			isFreshOperand := func(n *ahoy.ASTNode) bool {
				if gen.valueAllocatesString(n) {
					return true
				}
				return n.Type == ahoy.NODE_BINARY_OP && n.Value == "+" && gen.isStringExpr(n)
			}
			if !isFreshOperand(left) && !isFreshOperand(right) {
				gen.output.WriteString("ahoy_string_concat(")
				gen.generateNode(left)
				gen.output.WriteString(", ")
				gen.generateNode(right)
				gen.output.WriteString(")")
				return
			}
			// A fresh operand (nested concat, sprintf, fresh method) would
			// leak: the outer concat copies it and nobody frees it.
			// Stash fresh operands, concat, then free the stashes.
			// Statement-expression keeps this usable in expression position.
			leftText := gen.bufferedNode(left)
			rightText := gen.bufferedNode(right)
			leftUse, rightUse := leftText, rightText
			gen.output.WriteString("({ ")
			if isFreshOperand(left) {
				leftUse = fmt.Sprintf("_ct_%d", gen.varCounter)
				gen.varCounter++
				gen.output.WriteString("char* ")
				gen.output.WriteString(leftUse)
				gen.output.WriteString(" = ")
				gen.output.WriteString(leftText)
				gen.output.WriteString("; ")
			}
			if isFreshOperand(right) {
				rightUse = fmt.Sprintf("_ct_%d", gen.varCounter)
				gen.varCounter++
				gen.output.WriteString("char* ")
				gen.output.WriteString(rightUse)
				gen.output.WriteString(" = ")
				gen.output.WriteString(rightText)
				gen.output.WriteString("; ")
			}
			gen.output.WriteString("char* _cr = ahoy_string_concat(")
			gen.output.WriteString(leftUse)
			gen.output.WriteString(", ")
			gen.output.WriteString(rightUse)
			gen.output.WriteString("); ")
			if isFreshOperand(left) {
				gen.output.WriteString("free(")
				gen.output.WriteString(leftUse)
				gen.output.WriteString("); ")
			}
			if isFreshOperand(right) {
				gen.output.WriteString("free(")
				gen.output.WriteString(rightUse)
				gen.output.WriteString("); ")
			}
			gen.output.WriteString("_cr; })")
			return
		}
		gen.output.WriteString("(")
		gen.generateNode(node.Children[0])
		gen.output.WriteString(" + ")
		gen.generateNode(node.Children[1])
		gen.output.WriteString(")")
	case "pow", "**":
		// Use pow() function from math.h for exponentiation
		if !gen.includes["math.h"] {
			gen.includes["math.h"] = true
			gen.orderedIncludes = append(gen.orderedIncludes, "math.h")
		}
		gen.output.WriteString("pow(")
		gen.generateNode(node.Children[0])
		gen.output.WriteString(", ")
		gen.generateNode(node.Children[1])
		gen.output.WriteString(")")
	default:
		gen.output.WriteString("(")
		gen.generateNode(node.Children[0])
		gen.output.WriteString(" ")
		gen.output.WriteString(node.Value)
		gen.output.WriteString(" ")
		gen.generateNode(node.Children[1])
		gen.output.WriteString(")")
	}
}

// generateIsList emits the comma sugar `x is A, B` (or `x is not A, B`), which
// compares one subject against every listed value. The subject is evaluated
// once: when it contains calls (or anything that lowers to a call, such as
// f-strings and %-unique lookups) it is bound to a temporary inside a GNU
// statement expression; plain names and paths are inlined so the construct
// stays usable in file-scope initialisers too. Strings reuse the `is` rules and
// compare with strcmp per value.
func (gen *CodeGenerator) generateIsList(node *ahoy.ASTNode) {
	if len(node.Children) < 2 {
		return
	}
	subject := node.Children[0]
	values := node.Children[1:]
	negated := node.Value == "is not"

	if negated {
		gen.output.WriteString("!(")
	}

	if gen.isSimpleExpression(subject) {
		gen.generateIsListComparisons(subject, values, "")
	} else {
		gen.output.WriteString("({ __typeof__(")
		gen.generateNode(subject)
		gen.output.WriteString(") __ahoy_is_subject = ")
		gen.generateNode(subject)
		gen.output.WriteString("; ")
		gen.generateIsListComparisons(subject, values, "__ahoy_is_subject")
		gen.output.WriteString("; })")
	}

	if negated {
		gen.output.WriteString(")")
	}
}

// generateIsListComparisons writes `(subj == A || subj == B || ...)`. When
// subjectOverride is set the subject is read from that C expression instead of
// being generated again.
func (gen *CodeGenerator) generateIsListComparisons(subject *ahoy.ASTNode, values []*ahoy.ASTNode, subjectOverride string) {
	gen.output.WriteString("(")
	for i, value := range values {
		if i > 0 {
			gen.output.WriteString(" || ")
		}
		gen.output.WriteString("(")
		if gen.isFnExpr(subject) && gen.isFnExpr(value) && gen.isSimpleExpression(value) {
			gen.output.WriteString("((")
			gen.emitIsListSubject(subject, subjectOverride)
			gen.output.WriteString(".fn == (")
			gen.generateNode(value)
			gen.output.WriteString(").fn) && (")
			gen.emitIsListSubject(subject, subjectOverride)
			gen.output.WriteString(".env == (")
			gen.generateNode(value)
			gen.output.WriteString(").env))")
		} else if gen.isStringExpr(subject) && gen.isStringExpr(value) {
			gen.output.WriteString("strcmp(")
			gen.emitIsListSubject(subject, subjectOverride)
			gen.output.WriteString(", ")
			gen.generateNode(value)
			gen.output.WriteString(") == 0)")
		} else {
			gen.emitIsListSubject(subject, subjectOverride)
			gen.output.WriteString(" == ")
			gen.generateNode(value)
			gen.output.WriteString(")")
		}
	}
	gen.output.WriteString(")")
}

func (gen *CodeGenerator) emitIsListSubject(subject *ahoy.ASTNode, override string) {
	if override != "" {
		gen.output.WriteString(override)
		return
	}
	gen.generateNode(subject)
}

// isSimpleExpression reports whether generating an expression twice cannot
// change its value: no calls anywhere inside it.
func (gen *CodeGenerator) isSimpleExpression(node *ahoy.ASTNode) bool {
	if node == nil {
		return true
	}
	switch node.Type {
	case ahoy.NODE_CALL, ahoy.NODE_METHOD_CALL, ahoy.NODE_UNIQUE_ACCESS, ahoy.NODE_F_STRING:
		return false
	}
	for _, child := range node.Children {
		if !gen.isSimpleExpression(child) {
			return false
		}
	}
	return true
}

// evaluateConstantExpression evaluates a constant expression at compile-time
// Returns the computed value and true if successful, or 0 and false if not computable
func (gen *CodeGenerator) evaluateConstantExpression(node *ahoy.ASTNode) (interface{}, bool) {
	if node == nil {
		return nil, false
	}

	switch node.Type {
	case ahoy.NODE_NUMBER:
		// Parse number - check if it's float or int
		if strings.Contains(node.Value, ".") {
			if val, err := strconv.ParseFloat(node.Value, 64); err == nil {
				return val, true
			}
		} else {
			if val, err := strconv.ParseInt(node.Value, 10, 64); err == nil {
				return val, true
			}
		}
		return nil, false

	case ahoy.NODE_IDENTIFIER:
		// Look up constant value
		if val, exists := gen.constantValues[node.Value]; exists {
			return val, true
		}
		return nil, false

	case ahoy.NODE_MEMBER_ACCESS, ahoy.NODE_STATIC_MEMBER_ACCESS, ahoy.NODE_METHOD_CALL:
		// Enum member access: Shape2D.shape2d_rect (and the .#static form).
		// Folding these at scan time lets `int` aliases of an enum member
		// (S2D_RECT:: int = Shape2D.shape2d_rect) register their getter
		// before any function body that uses them is generated.
		if len(node.Children) > 0 && node.Children[0].Type == ahoy.NODE_IDENTIFIER {
			if val, exists := gen.enumMemberValues[node.Children[0].Value+"."+node.Value]; exists {
				return val, true
			}
		}
		return nil, false

	case ahoy.NODE_BINARY_OP:
		// Evaluate binary operations
		if len(node.Children) < 2 {
			return nil, false
		}

		left, leftOk := gen.evaluateConstantExpression(node.Children[0])
		if !leftOk {
			return nil, false
		}

		right, rightOk := gen.evaluateConstantExpression(node.Children[1])
		if !rightOk {
			return nil, false
		}

		// Convert to float64 for operations, track if both were integers
		var leftFloat, rightFloat float64
		leftIsInt := false
		rightIsInt := false

		switch v := left.(type) {
		case int64:
			leftFloat = float64(v)
			leftIsInt = true
		case float64:
			leftFloat = v
		default:
			return nil, false
		}

		switch v := right.(type) {
		case int64:
			rightFloat = float64(v)
			rightIsInt = true
		case float64:
			rightFloat = v
		default:
			return nil, false
		}

		var result float64
		switch node.Value {
		case "+":
			result = leftFloat + rightFloat
		case "-":
			result = leftFloat - rightFloat
		case "*":
			result = leftFloat * rightFloat
		case "/":
			if rightFloat == 0 {
				return nil, false
			}
			result = leftFloat / rightFloat
		case "%":
			// Modulo only works on integers
			if !leftIsInt || !rightIsInt {
				return nil, false
			}
			result = float64(int64(leftFloat) % int64(rightFloat))
		default:
			return nil, false
		}

		// If both operands were integers and operation preserves integers, return int
		if leftIsInt && rightIsInt && (node.Value == "+" || node.Value == "-" || node.Value == "*" || node.Value == "%") {
			return int64(result), true
		}

		return result, true

	case ahoy.NODE_UNARY_OP:
		if len(node.Children) < 1 {
			return nil, false
		}

		operand, ok := gen.evaluateConstantExpression(node.Children[0])
		if !ok {
			return nil, false
		}

		switch node.Value {
		case "-":
			switch v := operand.(type) {
			case int64:
				return -v, true
			case float64:
				return -v, true
			}
		case "+":
			return operand, true
		}
		return nil, false

	default:
		return nil, false
	}
}

func (gen *CodeGenerator) generateConstant(node *ahoy.ASTNode) {
	constName := node.Value

	// Check if constant already declared
	if gen.declaredConstants[constName] {
		fmt.Printf("\n❌ Error at line %d: Cannot redeclare constant '%s'\n", node.Line, constName)
		fmt.Printf("   Constants cannot be reassigned or redeclared.\n")
		fmt.Printf("   '%s' was already declared earlier in the code.\n\n", constName)
		gen.hasError = true
		return
	}

	// Mark constant as declared
	gen.declaredConstants[constName] = true

	// Try to evaluate the constant expression at compile-time
	if len(node.Children) > 0 {
		if value, ok := gen.evaluateConstantExpression(node.Children[0]); ok {
			gen.constantValues[constName] = value
		}
	}

	// Determine the constant type - use explicit type if provided, otherwise infer
	var constType string
	var ahoyType string
	if node.DataType != "" {
		ahoyType = node.DataType
		constType = gen.mapType(node.DataType)
	} else {
		// Infer type from the value
		ahoyType = gen.inferType(node.Children[0])
		constType = gen.mapType(ahoyType)
	}

	// Update constant type for inference (may have been set in scan pass)
	gen.constants[constName] = ahoyType

	// Check if we can compute the constant value at compile-time
	computedValue, canCompute := gen.evaluateConstantExpression(node.Children[0])

	// Constants at global scope (not in a function) should go into constantDecls
	// Constants in main function that might be accessed by other functions should also be global
	// but need special handling if they're initialized with function calls
	if gen.currentFunction == "" {
		savedOutput := gen.output
		gen.output = &strings.Builder{}

		// For hot reload: generate getter function instead of const global
		// Store the constant info for later generation
		gen.recordConstantGetterOrder(constName)
		gen.globalConstantGetters[constName] = ConstantInfo{
			Name:       constName,
			CType:      constType,
			AhoyType:   ahoyType,
			IsComputed: canCompute,
			Value:      computedValue,
		}

		// Capture the initialization expression
		if canCompute {
			gen.writeComputedValue(computedValue, ahoyType)
		} else {
			gen.generateNode(node.Children[0])
		}
		initExpr := gen.output.String()

		info := gen.globalConstantGetters[constName]
		info.InitValue = initExpr
		gen.globalConstantGetters[constName] = info

		gen.output = savedOutput
	} else if gen.currentFunction == "main" || gen.currentFunction == "ahoy_main" {
		// Constants in main: declare as static global (can be accessed by all functions)
		// If we can compute the value or it's simple, declare at global scope
		isSimpleValue := gen.isSimpleConstantValue(node.Children[0])

		if isSimpleValue || canCompute {
			// For hot reload: generate getter function instead of const global
			savedOutput := gen.output
			gen.output = &strings.Builder{}

			gen.recordConstantGetterOrder(constName)
			gen.globalConstantGetters[constName] = ConstantInfo{
				Name:       constName,
				CType:      constType,
				AhoyType:   ahoyType,
				IsComputed: canCompute,
				Value:      computedValue,
			}

			// Capture the initialization expression
			if canCompute {
				gen.writeComputedValue(computedValue, ahoyType)
			} else {
				gen.generateNode(node.Children[0])
			}
			initExpr := gen.output.String()

			info := gen.globalConstantGetters[constName]
			info.InitValue = initExpr
			gen.globalConstantGetters[constName] = info

			gen.output = savedOutput
		} else {
			// Complex value (function call) - declare as static variable at global scope
			// and initialize it in main

			// Add global declaration (uninitialized)
			gen.constantDecls.WriteString("static ")
			gen.constantDecls.WriteString(constType)
			gen.constantDecls.WriteString(" ")
			gen.constantDecls.WriteString(constName)
			gen.constantDecls.WriteString(";\n")

			// Generate initialization in main
			gen.writeIndent()
			gen.output.WriteString(constName)
			gen.output.WriteString(" = ")
			gen.generateNode(node.Children[0])
			gen.output.WriteString(";\n")
		}
	} else {
		// Local constants in other functions
		gen.writeIndent()
		gen.output.WriteString("const ")
		gen.output.WriteString(constType)
		gen.output.WriteString(" ")
		gen.output.WriteString(constName)
		gen.output.WriteString(" = ")

		if canCompute {
			gen.writeComputedValue(computedValue, ahoyType)
		} else {
			gen.generateNode(node.Children[0])
		}
		gen.output.WriteString(";\n")
	}
}

// writeComputedValue writes a computed constant value to the output
func (gen *CodeGenerator) writeComputedValue(value interface{}, ahoyType string) {
	switch v := value.(type) {
	case int64:
		// If the target type is float, write as float
		if ahoyType == "float" || ahoyType == "double" || ahoyType == "f32" || ahoyType == "f64" {
			gen.output.WriteString(fmt.Sprintf("%g", float64(v)))
		} else {
			gen.output.WriteString(strconv.FormatInt(v, 10))
		}
	case float64:
		gen.output.WriteString(fmt.Sprintf("%g", v))
	default:
		// Fallback - shouldn't happen
		gen.output.WriteString(fmt.Sprintf("%v", v))
	}
}

// isSimpleConstantValue checks if a node represents a simple constant value
// that can be initialized at global scope (literals, not function calls)
func (gen *CodeGenerator) isSimpleConstantValue(node *ahoy.ASTNode) bool {
	if node == nil {
		return false
	}

	switch node.Type {
	case ahoy.NODE_NUMBER, ahoy.NODE_STRING, ahoy.NODE_CHAR, ahoy.NODE_BOOLEAN:
		return true
	case ahoy.NODE_BINARY_OP:
		// Binary operations on simple values are simple
		return gen.isSimpleConstantValue(node.Children[0]) && gen.isSimpleConstantValue(node.Children[1])
	case ahoy.NODE_UNARY_OP:
		return gen.isSimpleConstantValue(node.Children[0])
	case ahoy.NODE_IDENTIFIER:
		// References to other constants are simple
		_, isConst := gen.constants[node.Value]
		return isConst
	default:
		// Everything else (function calls, method calls, etc.) is not simple
		return false
	}
}

// cIdent keeps a C identifier safe for generated helper names.
func cIdent(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func contractCtorName(contract, target string) string {
	return cIdent(contract) + "_from_" + cIdent(target)
}

// contractTypeKey normalizes a type spelling for conformance checks.
func contractTypeKey(t string) string {
	t = strings.TrimSpace(t)
	t = strings.TrimPrefix(t, "own ")
	t = strings.TrimPrefix(t, "struct:")
	return strings.Join(strings.Fields(t), "")
}

// generateContractFrom emits Contract.from(value). The compiler checks the
// value's method set at this use site (no impl block): every contract method
// must exist as a receiver method with matching parameters and return type.
func (gen *CodeGenerator) generateContractFrom(contract string, args *ahoy.ASTNode, line int) {
	if args == nil || len(args.Children) != 1 {
		fmt.Fprintf(os.Stderr, "error: %s.from expects exactly one value\n", contract)
		gen.hasError = true
		return
	}
	arg := args.Children[0]
	target := ahoy.NormalizeReceiverType(gen.inferType(arg))
	target = strings.TrimPrefix(target, "struct:")
	target = strings.TrimSuffix(target, "*")
	if !gen.ensureContractImpl(contract, target, line) {
		return
	}
	gen.output.WriteString(contractCtorName(contract, target))
	gen.output.WriteString("(")
	if arg.Type == ahoy.NODE_UNARY_OP && arg.Value == "&" {
		gen.generateNode(arg)
	} else if strings.HasSuffix(gen.inferType(arg), "*") {
		// Already a pointer (e.g. a heap-allocated backend from
		// ahoy_alloc_*); the table can borrow it directly.
		gen.generateNode(arg)
	} else if arg.Type == ahoy.NODE_IDENTIFIER || arg.Type == ahoy.NODE_MEMBER_ACCESS ||
		arg.Type == ahoy.NODE_ARRAY_ACCESS || arg.Type == ahoy.NODE_OBJECT_LITERAL {
		// A C compound literal has block lifetime, so an inline English{...}
		// is a valid receiver for the table's borrowed pointer.
		gen.output.WriteString("&")
		gen.generateNode(arg)
	} else {
		fmt.Fprintf(os.Stderr, "error: %s.from needs a named value (bind the value first)\n", contract)
		gen.hasError = true
		return
	}
	gen.output.WriteString(")")
}

// ensureContractImpl checks a target type's receiver methods against a
// contract and, on success, emits the wrapper thunks and constructor for that
// (contract, type) pair. Methods may be declared anywhere in the program and
// grouped by type or by operation; only the method table matters.
func (gen *CodeGenerator) ensureContractImpl(contract, target string, line int) bool {
	if gen.contractGenerated[contract] != nil && gen.contractGenerated[contract][target] {
		return true
	}
	cd := gen.contracts[contract]
	if cd == nil {
		fmt.Fprintf(os.Stderr, "error: unknown contract '%s' at line %d\n", contract, line)
		gen.hasError = true
		return false
	}
	methods := gen.methodTable[target]
	for _, m := range cd.Methods {
		var e *ahoy.MethodEntry
		if methods != nil {
			e = methods[m.Name]
		}
		if e == nil || e.Sig == nil || e.Info == nil || e.Info.Associated {
			fmt.Fprintf(os.Stderr, "error: type '%s' does not satisfy contract '%s': missing receiver method '%s' (declare it as @ (self %s) %s ... at line %d)\n",
				target, contract, m.Name, target, m.Name, line)
			gen.hasError = true
			return false
		}
		params := e.Sig.Parameters
		if len(params) == 0 {
			fmt.Fprintf(os.Stderr, "error: type '%s' method '%s' is missing its receiver; contract '%s' at line %d\n", target, m.Name, contract, line)
			gen.hasError = true
			return false
		}
		gotParams := params[1:] // receiver is parameter zero
		if len(gotParams) != len(m.Params) {
			fmt.Fprintf(os.Stderr, "error: type '%s' method '%s' takes %d parameter(s); contract '%s' requires %d (line %d)\n",
				target, m.Name, len(gotParams), contract, len(m.Params), line)
			gen.hasError = true
			return false
		}
		for i, want := range m.Params {
			if contractTypeKey(gotParams[i].Type) != contractTypeKey(want.Type) &&
				contractTypeKey(gotParams[i].Type) != "any" && contractTypeKey(want.Type) != "any" {
				fmt.Fprintf(os.Stderr, "error: type '%s' method '%s' parameter '%s' is %s; contract '%s' requires %s (line %d)\n",
					target, m.Name, want.Name, gotParams[i].Type, contract, want.Type, line)
				gen.hasError = true
				return false
			}
		}
		gotRet := "void"
		if len(e.Sig.ReturnTypes) > 1 {
			fmt.Fprintf(os.Stderr, "error: type '%s' method '%s' returns multiple values; contract '%s' needs one result (line %d)\n", target, m.Name, contract, line)
			gen.hasError = true
			return false
		}
		if len(e.Sig.ReturnTypes) == 1 {
			gotRet = e.Sig.ReturnTypes[0]
		}
		if contractTypeKey(gotRet) != contractTypeKey(m.ReturnType) {
			fmt.Fprintf(os.Stderr, "error: type '%s' method '%s' returns %s; contract '%s' requires %s (line %d)\n",
				target, m.Name, gotRet, contract, m.ReturnType, line)
			gen.hasError = true
			return false
		}
	}

	cContract := gen.mapType(contract)
	cTarget := gen.mapType(target)
	for _, m := range cd.Methods {
		e := methods[m.Name]
		fnName := e.Sig.Name
		wrapper := "__ahoy_contract_" + cIdent(contract) + "_" + cIdent(target) + "_" + cIdent(m.Name)
		var params []string
		var args []string
		for i, p := range m.Params {
			params = append(params, gen.mapType(p.Type)+" p"+strconv.Itoa(i))
			args = append(args, "p"+strconv.Itoa(i))
		}
		paramList := "void* __env"
		if len(params) > 0 {
			paramList += ", " + strings.Join(params, ", ")
		}
		retC := gen.mapType(m.ReturnType)
		call := fnName + "(*(" + cTarget + "*)__env"
		if len(args) > 0 {
			call += ", " + strings.Join(args, ", ")
		}
		call += ")"
		gen.funcDecls.WriteString("static ")
		gen.funcDecls.WriteString(retC)
		gen.funcDecls.WriteString(" ")
		gen.funcDecls.WriteString(wrapper)
		gen.funcDecls.WriteString("(")
		gen.funcDecls.WriteString(paramList)
		gen.funcDecls.WriteString(") { ")
		if retC != "void" {
			gen.funcDecls.WriteString("return ")
		}
		gen.funcDecls.WriteString(call)
		gen.funcDecls.WriteString("; }\n")
	}

	if gen.contractGenerated[contract] == nil {
		gen.contractGenerated[contract] = make(map[string]bool)
	}
	gen.contractGenerated[contract][target] = true
	ctor := contractCtorName(contract, target)
	gen.funcForwardDecls.WriteString(cContract + " " + ctor + "(" + cTarget + "* __v);\n")
	gen.funcDecls.WriteString(cContract + " " + ctor + "(" + cTarget + "* __v) {\n")
	gen.funcDecls.WriteString("    ")
	gen.funcDecls.WriteString(cContract)
	gen.funcDecls.WriteString(" __t;\n")
	for _, m := range cd.Methods {
		wrapper := "__ahoy_contract_" + cIdent(contract) + "_" + cIdent(target) + "_" + cIdent(m.Name)
		gen.funcDecls.WriteString("    __t.")
		gen.funcDecls.WriteString(m.Name)
		gen.funcDecls.WriteString(" = (AhoyFn){ (void(*)(void))")
		gen.funcDecls.WriteString(wrapper)
		gen.funcDecls.WriteString(", __v };\n")
	}
	gen.funcDecls.WriteString("    return __t;\n}\n\n")
	return true
}

// soaColInfo describes one flat growable column type.
type soaColInfo struct {
	elem      string // Ahoy element type (float/f32/int/string/Node/...)
	ctype     string // C column type (AhoyColF64, AhoyColStr, AhoyCol_Node, ...)
	dataCType string // C element stored in data[]
	newFn     string
	pushFn    string
	clearFn   string // optional per-column element cleanup (string columns)
	kind      string // view backing kind (AHOY_VIEW_*)
	values    bool   // element is stored by value (structs) rather than boxed/pointer
}

func soaColElem(t string) (string, bool) {
	if strings.HasPrefix(t, "soa_col[") && strings.HasSuffix(t, "]") {
		return strings.TrimSuffix(strings.TrimPrefix(t, "soa_col["), "]"), true
	}
	return "", false
}

// soaColumn describes a flat column type. Numeric, string and known
// user/C struct fields are flat; anything else stays on the boxed-array
// fallback (soaFieldElem handles that path).
func (gen *CodeGenerator) soaColumn(t string) (soaColInfo, bool) {
	elem, ok := soaColElem(t)
	if !ok {
		return soaColInfo{}, false
	}
	switch elem {
	case "f64", "float":
		return soaColInfo{elem: "float", ctype: "AhoyColF64", dataCType: "double", newFn: "ahoy_col_f64_new", pushFn: "ahoy_col_f64_push", kind: "AHOY_VIEW_F64"}, true
	case "f32":
		return soaColInfo{elem: "f32", ctype: "AhoyColF32", dataCType: "float", newFn: "ahoy_col_f32_new", pushFn: "ahoy_col_f32_push", kind: "AHOY_VIEW_F32"}, true
	case "int", "i32", "u32":
		return soaColInfo{elem: "int", ctype: "AhoyColI32", dataCType: "int32_t", newFn: "ahoy_col_i32_new", pushFn: "ahoy_col_i32_push", kind: "AHOY_VIEW_I32"}, true
	case "bool":
		return soaColInfo{elem: "bool", ctype: "AhoyColI32", dataCType: "int32_t", newFn: "ahoy_col_i32_new", pushFn: "ahoy_col_i32_push", kind: "AHOY_VIEW_I32"}, true
	case "char":
		return soaColInfo{elem: "char", ctype: "AhoyColI32", dataCType: "int32_t", newFn: "ahoy_col_i32_new", pushFn: "ahoy_col_i32_push", kind: "AHOY_VIEW_I32"}, true
	case "string":
		return soaColInfo{elem: "string", ctype: "AhoyColStr", dataCType: "char*", newFn: "ahoy_col_str_new", pushFn: "ahoy_col_str_push", clearFn: "ahoy_col_str_clear", kind: "AHOY_VIEW_STR"}, true
	}
	ct := gen.mapType(elem)
	if ct == "" || strings.HasSuffix(ct, "*") || ct == "void" {
		return soaColInfo{}, false
	}
	if gen.structs[elem] == nil && !gen.cTypeDefinitions[ct] && gen.cStructFields[ct] == nil {
		return soaColInfo{}, false
	}
	ident := cIdent(elem)
	gen.soaColTypes[elem] = ct
	return soaColInfo{
		elem:      elem,
		ctype:     "AhoyCol_" + ident,
		dataCType: ct,
		newFn:     "ahoy_col_" + ident + "_new",
		pushFn:    "ahoy_col_" + ident + "_push",
		kind:      "AHOY_VIEW_STRUCT",
		values:    true,
	}, true
}

// soaFieldElem extracts the element type from a boxed struct:soa column.
func soaFieldElem(f StructField) string {
	t := f.AhoyType
	if t == "" {
		t = f.Type
	}
	if elem, ok := soaColElem(t); ok {
		return elem
	}
	if strings.HasPrefix(t, "array[") && strings.HasSuffix(t, "]") {
		return strings.TrimSuffix(strings.TrimPrefix(t, "array["), "]")
	}
	return ""
}

// soaPushCast spells the C argument view of a flat column push: struct
// columns take the value itself, strings take a borrowed pointer, numbers
// take a cast.
func soaPushCast(col soaColInfo) string {
	switch {
	case col.values:
		return ""
	case col.elem == "string":
		return "const char*"
	default:
		return col.dataCType
	}
}

// generateSoaNew emits the generated Type.new() constructor: one empty
// column per struct:soa field.
func (gen *CodeGenerator) generateSoaNew(name string) {
	info := gen.structs[name]
	if info == nil {
		fmt.Fprintf(os.Stderr, "error: unknown struct:soa '%s'\n", name)
		gen.hasError = true
		return
	}
	gen.useSoa = true
	gen.arrayImpls = true
	cName := gen.mapType(name)
	gen.output.WriteString("({ ")
	gen.output.WriteString(cName)
	gen.output.WriteString(" __p; memset(&__p, 0, sizeof(__p)); ")
	for _, f := range info.Fields {
		if col, ok := gen.soaColumn(f.AhoyType); ok {
			gen.output.WriteString("__p.")
			gen.output.WriteString(f.Name)
			gen.output.WriteString(" = ")
			gen.output.WriteString(col.newFn)
			gen.output.WriteString("(); ")
			continue
		}
		elem := soaFieldElem(f)
		if elem == "" {
			elem = "int"
		}
		gen.output.WriteString("__p.")
		gen.output.WriteString(f.Name)
		gen.output.WriteString(" = ahoy_soa_empty(")
		gen.output.WriteString(gen.getAhoyTypeEnum(elem))
		gen.output.WriteString("); ")
	}
	gen.output.WriteString("__p; })")
}

// generateSoaPush emits ps.push(row...) as one append per column.
func (gen *CodeGenerator) generateSoaPush(object *ahoy.ASTNode, recvType string, args *ahoy.ASTNode) {
	info := gen.structs[recvType]
	if info == nil {
		fmt.Fprintf(os.Stderr, "error: unknown struct:soa '%s'\n", recvType)
		gen.hasError = true
		return
	}
	n := 0
	if args != nil {
		n = len(args.Children)
	}
	if n != len(info.Fields) {
		fmt.Fprintf(os.Stderr, "error: %s.push expects %d value(s), got %d\n", recvType, len(info.Fields), n)
		gen.hasError = true
		return
	}
	gen.useSoa = true
	gen.arrayImpls = true
	gen.arrayMethods["push"] = true
	for i, f := range info.Fields {
		arg := args.Children[i]
		if col, ok := gen.soaColumn(f.AhoyType); ok {
			// A raw Type{} has NULL columns; initialize lazily.
			gen.output.WriteString("if (")
			gen.generateNode(object)
			gen.output.WriteString(".")
			gen.output.WriteString(f.Name)
			gen.output.WriteString(" == NULL) { ")
			gen.generateNode(object)
			gen.output.WriteString(".")
			gen.output.WriteString(f.Name)
			gen.output.WriteString(" = ")
			gen.output.WriteString(col.newFn)
			gen.output.WriteString("(); } ")
			gen.output.WriteString(col.pushFn)
			gen.output.WriteString("(")
			gen.generateNode(object)
			gen.output.WriteString(".")
			gen.output.WriteString(f.Name)
			gen.output.WriteString(", ")
			if col.elem == "char" {
				gen.output.WriteString("(int32_t)(")
				gen.generateCharSlot(arg)
				gen.output.WriteString(")")
			} else {
				if cast := soaPushCast(col); cast != "" {
					gen.output.WriteString("(")
					gen.output.WriteString(cast)
					gen.output.WriteString(")(")
				}
				gen.generateNode(arg)
				if cast := soaPushCast(col); cast != "" {
					gen.output.WriteString(")")
				}
			}
			gen.output.WriteString("); ")
			continue
		}
		elem := soaFieldElem(f)
		if elem == "" {
			elem = "int"
		}
		if strings.HasPrefix(f.AhoyType, "array[") {
			fmt.Fprintf(os.Stderr, "error: struct:soa '%s' column '%s' is an array; push scalar fields only\n", recvType, f.Name)
			gen.hasError = true
			return
		}
		gen.output.WriteString("if (")
		gen.generateNode(object)
		gen.output.WriteString(".")
		gen.output.WriteString(f.Name)
		gen.output.WriteString(" == NULL) { ")
		gen.generateNode(object)
		gen.output.WriteString(".")
		gen.output.WriteString(f.Name)
		gen.output.WriteString(" = ahoy_soa_empty(")
		gen.output.WriteString(gen.getAhoyTypeEnum(elem))
		gen.output.WriteString("); } ")
		gen.output.WriteString("ahoy_array_push(")
		gen.generateNode(object)
		gen.output.WriteString(".")
		gen.output.WriteString(f.Name)
		gen.output.WriteString(", ")
		cElem := gen.mapType(elem)
		switch cElem {
		case "double", "float":
			gen.output.WriteString("(intptr_t)({ double* __fp = malloc(sizeof(double)); *__fp = (double)(")
			gen.generateNode(arg)
			gen.output.WriteString("); __fp; })")
		case "char*":
			gen.output.WriteString("(intptr_t)strdup(")
			gen.generateNode(arg)
			gen.output.WriteString(")")
		default:
			if _, isStruct := gen.structs[elem]; isStruct {
				gen.output.WriteString("(intptr_t)({ ")
				gen.output.WriteString(cElem)
				gen.output.WriteString("* __tmp = malloc(sizeof(")
				gen.output.WriteString(cElem)
				gen.output.WriteString(")); *__tmp = ")
				gen.generateNode(arg)
				gen.output.WriteString("; __tmp; })")
			} else {
				gen.output.WriteString("(intptr_t)(")
				gen.generateNode(arg)
				gen.output.WriteString(")")
			}
		}
		gen.output.WriteString(", ")
		gen.output.WriteString(gen.getAhoyTypeEnum(elem))
		gen.output.WriteString("); ")
	}
}

func (gen *CodeGenerator) generateSoaLength(object *ahoy.ASTNode, recvType string) {
	info := gen.structs[recvType]
	if info == nil || len(info.Fields) == 0 {
		gen.output.WriteString("0")
		return
	}
	gen.output.WriteString("((")
	gen.generateNode(object)
	gen.output.WriteString(".")
	gen.output.WriteString(info.Fields[0].Name)
	gen.output.WriteString(") ? ")
	gen.generateNode(object)
	gen.output.WriteString(".")
	gen.output.WriteString(info.Fields[0].Name)
	gen.output.WriteString("->length : 0)")
}

func (gen *CodeGenerator) generateSoaClear(object *ahoy.ASTNode, recvType string) {
	info := gen.structs[recvType]
	if info == nil {
		return
	}
	for _, f := range info.Fields {
		gen.output.WriteString("if (")
		gen.generateNode(object)
		gen.output.WriteString(".")
		gen.output.WriteString(f.Name)
		gen.output.WriteString(") { ")
		if col, ok := gen.soaColumn(f.AhoyType); ok && col.clearFn != "" {
			gen.output.WriteString(col.clearFn)
			gen.output.WriteString("(")
			gen.generateNode(object)
			gen.output.WriteString(".")
			gen.output.WriteString(f.Name)
			gen.output.WriteString("); ")
		} else {
			gen.generateNode(object)
			gen.output.WriteString(".")
			gen.output.WriteString(f.Name)
			gen.output.WriteString("->length = 0; ")
		}
		gen.output.WriteString("} ")
	}
}

// generateSoaDestroy emits p.destroy(): release every column and null the
// pointers so a later scope cleanup or second destroy is a no-op.
func (gen *CodeGenerator) generateSoaDestroy(object *ahoy.ASTNode, recvType string) {
	if object == nil || (object.Type != ahoy.NODE_IDENTIFIER &&
		object.Type != ahoy.NODE_MEMBER_ACCESS && object.Type != ahoy.NODE_OBJECT_ACCESS) {
		fmt.Fprintf(os.Stderr, "error: %s.destroy() needs a variable or field receiver\n", recvType)
		gen.hasError = true
		return
	}
	gen.ensureSoaDestroyHelper(recvType)
	gen.useSoa = true
	gen.output.WriteString("ahoy_soa_")
	gen.output.WriteString(cIdent(gen.mapType(recvType)))
	gen.output.WriteString("_destroy(&(")
	gen.generateNode(object)
	gen.output.WriteString("))")
	if object.Type == ahoy.NODE_IDENTIFIER {
		gen.manuallyFreedVars[object.Value] = true
	}
}

// ensureSoaDestroyHelper writes the per-container destructor once. It frees
// flat columns, string pieces, and the boxed-array fallback.
func (gen *CodeGenerator) ensureSoaDestroyHelper(name string) {
	if gen.soaDestroyed[name] {
		return
	}
	info := gen.structs[name]
	if info == nil {
		return
	}
	gen.soaDestroyed[name] = true
	gen.useSoa = true
	gen.arrayImpls = true
	cName := gen.mapType(name)
	fn := "ahoy_soa_" + cIdent(cName) + "_destroy"
	gen.funcForwardDecls.WriteString("void " + fn + "(" + cName + "* p);\n")
	var b strings.Builder
	b.WriteString("void " + fn + "(" + cName + "* p) {\n")
	b.WriteString("    if (p == NULL) return;\n")
	for _, f := range info.Fields {
		field := "p->" + f.Name
		b.WriteString("    if (" + field + ") { ")
		if col, ok := gen.soaColumn(f.AhoyType); ok {
			switch col.ctype {
			case "AhoyColStr":
				b.WriteString("ahoy_col_str_destroy(" + field + "); ")
			default:
				b.WriteString("free(" + field + "->data); free(" + field + "); ")
			}
		} else {
			// Boxed fallback: free owned string/float pieces then the shell.
			elem := soaFieldElem(f)
			cElem := gen.mapType(elem)
			if cElem == "char*" {
				b.WriteString("for (int __i = 0; __i < " + field + "->length; __i++) { if (" + field + "->data[__i]) free((void*)" + field + "->data[__i]); } ")
			} else if gen.structs[elem] != nil {
				b.WriteString("for (int __i = 0; __i < " + field + "->length; __i++) { if (" + field + "->data[__i]) free((void*)" + field + "->data[__i]); } ")
			} else {
				b.WriteString("for (int __i = 0; __i < " + field + "->length; __i++) { if (" + field + "->types && " + field + "->types[__i] == AHOY_TYPE_FLOAT && " + field + "->data[__i]) free((void*)" + field + "->data[__i]); } ")
			}
			b.WriteString("free(" + field + "->data); free(" + field + "->types); free(" + field + "); ")
		}
		b.WriteString(field + " = NULL; }\n")
	}
	b.WriteString("}\n\n")
	gen.funcDecls.WriteString(b.String())
}

func (gen *CodeGenerator) generateMethodCall(node *ahoy.ASTNode) {
	object := node.Children[0]
	args := node.Children[1]
	methodName := node.Value

	// Reflection builtins fold in method form too: x.type_name(),
	// reflect.member_count(E), Node.field_count(). Build a synthetic call so
	// there is one evaluator. The `reflect` namespace is a marker, not an
	// argument: it makes compile-time calls obvious at the call site and
	// gives editors a stable completion prefix.
	if isReflectBuiltin(methodName) {
		var all []*ahoy.ASTNode
		if !(object.Type == ahoy.NODE_IDENTIFIER && object.Value == "reflect") {
			all = append(all, object)
		}
		if args != nil {
			all = append(all, args.Children...)
		}
		call := &ahoy.ASTNode{Type: ahoy.NODE_CALL, Value: methodName, Children: all, Line: node.Line}
		if lit, ok := gen.reflectLiteral(call); ok {
			gen.output.WriteString(lit)
			return
		}
	}

	// Namespaced stdlib calls: math.tan(x), std.sb_add(...), std.read_json(...).
	// Reuse the ordinary call emitter with the canonical stdlib name so all
	// usage tracking, header emission and argument handling stay in one place.
	if nsPath := ahoy.StdlibNamespaceFromNode(object); nsPath != "" {
		if canonical, ok := ahoy.StdlibNamespaceFunction(nsPath, methodName); ok {
			var callArgs []*ahoy.ASTNode
			if args != nil {
				callArgs = args.Children
			}
			gen.generateCall(&ahoy.ASTNode{
				Type: ahoy.NODE_CALL, Value: canonical,
				Children: callArgs, Line: node.Line, Column: node.Column,
			})
			return
		}
	}

	// Handle dump_struct - returns type information as a string constant
	if methodName == "dump_struct" {
		objectType := gen.inferType(object)
		varName := ""
		if object.Type == ahoy.NODE_IDENTIFIER {
			varName = object.Value
		}

		// Generate a string literal describing the type
		structDesc := fmt.Sprintf("\"Type: %s", objectType)
		if structInfo, exists := gen.structs[objectType]; exists {
			structDesc += "\\nFields:"
			for _, field := range structInfo.Fields {
				structDesc += fmt.Sprintf("\\n  %s: %s", field.Name, field.Type)
			}
		} else if varName != "" {
			structDesc += fmt.Sprintf(" (variable: %s)", varName)
		}
		structDesc += "\""
		gen.output.WriteString(structDesc)
		return
	}

	// Check if this is a namespaced C function call (e.g., math.lerp)
	if object.Type == ahoy.NODE_IDENTIFIER {
		namespace := object.Value
		if funcMap, exists := gen.cNamespaces[namespace]; exists {
			// This is a namespaced C function call
			if cFuncName, found := funcMap[methodName]; found {
				// Generate the C function call
				gen.output.WriteString(cFuncName)
				gen.output.WriteString("(")
				for i, arg := range args.Children {
					if i > 0 {
						gen.output.WriteString(", ")
					}
					gen.generateNode(arg)
				}
				gen.output.WriteString(")")
				return
			}
		}
	}

	// Job pool methods: p.submit|fn, arg|, p.wait|job|, p.stop||
	if object.Type == ahoy.NODE_IDENTIFIER && gen.inferType(object) == "pool" {
		gen.useJobs = true
		switch methodName {
		case "parloop":
			// parloop|lo, hi, &chunk| chunks [lo,hi) across the pool's
			// workers and waits: chunk(start, end) must only touch its own
			// range (no shared container mutation, no GL). Each chunk call
			// gets a distinct slice; count is the pool's thread count.
			gen.emitJobParLoop(object.Value, args, false)
			return
		case "parloop_retry":
			// parloop_retry|lo, hi, &chunk, attempts[, ctx]| re-runs chunks
			// that returned false, up to `attempts` total attempts, and
			// yields true when every chunk eventually succeeded.
			gen.emitJobParLoop(object.Value, args, true)
			return
		case "run":
			// v2 (S3 7.4): p.run|fn, a0, a1, ...| runs one multi-argument
			// task and stages its result; p.result_ptr()/result_int()/
			// result_bits() read it back. Up to 4 intptr_t arguments.
			gen.emitJobRun(object.Value, args)
			return
		case "submit":
			// submit|fn| or submit|fn, arg|: anything else is a call-site
			// error, not silently dropped arguments (extra args used to
			// vanish; a bad task used to miscompile downstream).
			if len(args.Children) > 2 {
				fmt.Fprintf(os.Stderr, "error: submit takes a function and one argument, but got %d arguments\n", len(args.Children)-1)
				gen.hasError = true
				return
			}
			gen.output.WriteString("ahoy_jobs_submit(" + object.Value + ", ")
			argType := ""
			if len(args.Children) > 0 {
				argType = gen.emitTaskFn(args.Children[0])
			} else {
				gen.output.WriteString("(AhoyFn){0, 0}")
			}
			// The job holds the argument pointer until a worker runs it:
			// a heap local submitted here must survive its scope, like a
			// pushed value (the pool never frees it; it leaks, soundly).
			// Submitted closures carry their captures the same way — both
			// as the task (Children[0]) and as the data (Children[1]).
			for _, child := range args.Children {
				if child.Type == ahoy.NODE_IDENTIFIER {
					if gen.heapAllocatedVars[child.Value] {
						gen.escapingVars[child.Value] = true
					}
					gen.markLambdaCapturesOf(child.Value)
				} else if child.Type == ahoy.NODE_LAMBDA {
					gen.markLambdaCaptures(child)
				}
				// Transitive stored dependencies (selects, alias chains).
				gen.markValueDeps(child)
			}
			gen.output.WriteString(", (intptr_t)(")
			if len(args.Children) > 1 {
				gen.emitTaskArg(args.Children[1], argType)
			} else {
				gen.output.WriteString("0")
			}
			gen.output.WriteString("))")
			return
		case "wait":
			if len(args.Children) > 0 {
				arg := args.Children[0]
				if arg.Type == ahoy.NODE_IDENTIFIER {
					gen.output.WriteString(gen.jobResultExpr("ahoy_jobs_wait("+arg.Value+")", arg.Value))
				} else {
					gen.output.WriteString("((intptr_t)ahoy_jobs_wait(")
					gen.generateNode(arg)
					gen.output.WriteString("))")
				}
			}
			return
		case "drain":
			gen.emitJobHandler(args, "ahoy_jobs_drain("+object.Value+", ")
			return
		case "result_ptr":
			gen.output.WriteString("ahoy_jobs_last_ptr(" + object.Value + ")")
			return
		case "result_int":
			gen.output.WriteString("ahoy_jobs_last_int(" + object.Value + ")")
			return
		case "result_bits":
			gen.output.WriteString("ahoy_jobs_last_float(" + object.Value + ")")
			return
		case "result_float":
			gen.output.WriteString("ahoy_jobs_last_float(" + object.Value + ")")
			return
		case "stop":
			gen.output.WriteString("ahoy_jobs_stop(" + object.Value + ")")
			return
		}
	}

	// Job methods: j.result|| reads a finished result without blocking,
	// j.done|| polls
	if object.Type == ahoy.NODE_IDENTIFIER && gen.inferType(object) == "job" {
		gen.useJobs = true
		switch methodName {
		case "result":
			gen.output.WriteString(gen.jobResultExpr("ahoy_jobs_result("+object.Value+")", object.Value))
			return
		case "done":
			gen.output.WriteString("ahoy_jobs_done(" + object.Value + ")")
			return
		}
	}

	// A struct field holding a function value: r.draw_sprite|args| calls
	// through the stored callback table.
	if object.Type == ahoy.NODE_IDENTIFIER {
		objType := strings.TrimPrefix(gen.inferType(object), "struct:")
		if info := gen.structs[objType]; info != nil {
			for _, f := range info.Fields {
				fieldType := f.AhoyType
				if fieldType == "" {
					fieldType = f.Type
				}
				if f.Name == methodName && ahoy.IsFunctionType(fieldType) {
					gen.generateStructCallbackCall(object, methodName, fieldType, args)
					return
				}
			}
		}
	}

	// Contract constructor: Contract.from(&value) selects the impl by the
	// argument's type and fills the generated callback table.
	if object.Type == ahoy.NODE_IDENTIFIER && gen.contracts[object.Value] != nil && methodName == "from" {
		gen.generateContractFrom(object.Value, args, node.Line)
		return
	}

	// struct:soa containers expose a small generated collection API. The
	// fields remain directly reachable as columns (ps.x[i]); these methods
	// are sugar over the columns and avoid a hand-written constructor.
	if object.Type == ahoy.NODE_IDENTIFIER && gen.soaStructs[object.Value] && methodName == "new" {
		gen.generateSoaNew(object.Value)
		return
	}
	{
		recvType := gen.inferType(object)
		if gen.soaStructs[recvType] {
			switch methodName {
			case "push":
				gen.generateSoaPush(object, recvType, args)
				return
			case "length", "len":
				gen.generateSoaLength(object, recvType)
				return
			case "clear":
				gen.generateSoaClear(object, recvType)
				return
			case "destroy":
				gen.generateSoaDestroy(object, recvType)
				return
			}
		}
	}

	// User-defined methods: recv.m|args| dispatches to the mangled Type_method
	// function with the receiver prepended; Type.m|args| (the receiver names a
	// type) calls an associated function with no receiver. This sits after
	// callback fields and C namespaces so existing programs keep their exact
	// behavior; builtins below only see calls no user method claims.
	if mangled, withRecv, ok := gen.resolveUserMethod(node); ok {
		gen.output.WriteString(mangled)
		gen.output.WriteString("(")
		if withRecv {
			gen.generateNode(object)
			if len(args.Children) > 0 {
				gen.output.WriteString(", ")
			}
		}
		for i, arg := range args.Children {
			if i > 0 {
				gen.output.WriteString(", ")
			}
			gen.generateNode(arg)
		}
		gen.output.WriteString(")")
		return
	}

	// Non-owning views: xs.view(lo, hi) creates an AhoyView over the array
	// (or a sub-window of another view); v.length()/v.len() read the window
	// length. This sits after user methods so a user-defined `view` still
	// wins, and before the generic array builtins.
	{
		recvType := gen.inferType(object)
		if col, ok := gen.soaColumn(recvType); ok {
			if methodName == "length" || methodName == "len" {
				gen.output.WriteString("((")
				gen.generateNode(object)
				gen.output.WriteString(") ? (")
				gen.generateNode(object)
				gen.output.WriteString(")->length : 0)")
				return
			}
			if methodName == "push" && args != nil && len(args.Children) == 1 {
				gen.useSoa = true
				gen.output.WriteString("if ((")
				gen.generateNode(object)
				gen.output.WriteString(") == NULL) { ")
				gen.generateNode(object)
				gen.output.WriteString(" = ")
				gen.output.WriteString(col.newFn)
				gen.output.WriteString("(); } ")
				gen.output.WriteString(col.pushFn)
				gen.output.WriteString("(")
				gen.generateNode(object)
				gen.output.WriteString(", ")
				if col.elem == "char" {
					gen.output.WriteString("(int32_t)(")
					gen.generateCharSlot(args.Children[0])
					gen.output.WriteString(")")
				} else {
					if cast := soaPushCast(col); cast != "" {
						gen.output.WriteString("(")
						gen.output.WriteString(cast)
						gen.output.WriteString(")(")
					}
					gen.generateNode(args.Children[0])
					if cast := soaPushCast(col); cast != "" {
						gen.output.WriteString(")")
					}
				}
				gen.output.WriteString(")")
				return
			}
			if methodName == "clear" {
				gen.useSoa = true
				gen.output.WriteString("if ((")
				gen.generateNode(object)
				gen.output.WriteString(") != NULL) { ")
				if col.clearFn != "" {
					gen.output.WriteString(col.clearFn)
					gen.output.WriteString("(")
					gen.generateNode(object)
					gen.output.WriteString("); ")
				} else {
					gen.generateNode(object)
					gen.output.WriteString("->length = 0; ")
				}
				gen.output.WriteString("}")
				return
			}
			if methodName == "view" {
				gen.generateViewConstructor(object, args, recvType, false)
				return
			}
		}
		isView := strings.HasPrefix(recvType, "view[")
		isArray := recvType == "array" || strings.HasPrefix(recvType, "array[")
		if isView && (methodName == "length" || methodName == "len") {
			gen.output.WriteString("(")
			gen.generateNode(object)
			gen.output.WriteString(").length")
			return
		}
		if methodName == "view" && (isView || isArray) {
			gen.generateViewConstructor(object, args, recvType, isView)
			return
		}
	}

	// Extended array builtins: slice/index_of/reduce/insert/join/clear/dup
	// plus the append->push, erase->remove and size->length aliases. These
	// used to fall through to the generic array path, which emits a call to
	// ahoy_array_<name> that was never defined (link error), or worse to a
	// same-named string/dict helper (array dup called ahoy_string_dup on an
	// AhoyArray* and corrupted the heap). Everything here is inline, like
	// map/filter, so no forward declarations are needed.
	if methodName == "append" {
		methodName = "push"
	} else if methodName == "erase" {
		methodName = "remove"
	} else if methodName == "size" {
		if isArrayLikeType(gen.inferType(object)) {
			methodName = "length"
		}
	}
	if gen.generateArrayExtendedInline(node, object, args, methodName) {
		return
	}

	// Handle map and filter with inline code generation
	if methodName == "map" || methodName == "filter" {
		if len(args.Children) > 0 && args.Children[0].Type == ahoy.NODE_LAMBDA {
			if methodName == "map" {
				gen.generateMapInline(object, args.Children[0])
			} else {
				gen.generateFilterInline(object, args.Children[0])
			}
			return
		}
	}

	// The predicate builtins read the array element by element and ask a
	// lambda about each one. The code is generated inline, so the lambda
	// is inlined into the loop rather than called through a pointer.
	if predicateMethods[methodName] {
		if len(args.Children) > 0 && args.Children[0].Type == ahoy.NODE_LAMBDA {
			gen.generatePredicateInline(methodName, object, args.Children[0])
			return
		}
	}

	// Infer the object type to determine correct method routing
	objectType := gen.inferType(object)

	// List of string-only methods (not ambiguous)
	stringOnlyMethods := []string{
		"upper", "lower", "replace", "contains", "contains_ci",
		"camel_case", "snake_case", "pascal_case", "kebab_case",
		"match", "split", "count", "lpad", "rpad", "pad",
		"strip", "get_file", "dup", "dupe",
		// Byte-level UTF-8-safe editing (Tier-3 Feature 2): snap-down
		// positions never split a sequence; insert_at encodes a codepoint.
		"byte_at", "byte_len", "byte_slice", "prefix",
		"insert_at", "delete_range", "utf8_len",
	}

	// List of dictionary-only methods (not ambiguous)
	dictMethodsList := []string{
		"size", "clear", "has_all", "keys", "values",
		"stable_sort", "merge",
	}

	// Check if this is a string-only method
	isStringMethod := false
	for _, m := range stringOnlyMethods {
		if methodName == m {
			isStringMethod = true
			break
		}
	}

	// Check if this is a dictionary method
	isDictMethod := false
	for _, m := range dictMethodsList {
		if methodName == m {
			isDictMethod = true
			break
		}
	}

	// Support "len" as alias for "length"
	if methodName == "len" {
		methodName = "length"
	}

	// For "length" method, route based on object type
	if methodName == "length" {
		if objectType == "char*" || objectType == "string" {
			isStringMethod = true
		}
		// Otherwise it's an array method (default)
	}

	// For ambiguous methods (sort, has), route based on object type
	if methodName == "sort" || methodName == "has" || methodName == "reverse" {
		if objectType == "dict" || objectType == "HashMap*" {
			isDictMethod = true
			isStringMethod = false
		} else {
			// Default to array method
			isDictMethod = false
		}
	}

	// String-only methods need a string-like receiver. Without this gate
	// an array named the same (xs.dup||) compiled to ahoy_string_dup(xs)
	// and corrupted the heap; unknown receivers keep the old permissive
	// behavior (untyped values, f-string results).
	objIsString := objectType == "char*" || objectType == "string" ||
		objectType == "const char*" || objectType == "const char *"
	objIsContainer := isArrayLikeType(objectType) || objectType == "dict" ||
		strings.HasPrefix(objectType, "dict[") || objectType == "HashMap*" ||
		strings.HasPrefix(objectType, "struct:")
	if isStringMethod && !objIsString && objIsContainer {
		isStringMethod = false
	}
	if isStringMethod || (objectType == "char*" && methodName == "length") {
		// Track which string method is used
		gen.stringMethods[methodName] = true

		// split's result is indexed and iterated like any array, so it has to be
		// an AhoyArray*: the helper used to return char** while the type of the
		// expression was array, and the two were not interchangeable.
		if methodName == "split" {
			// The result is a real array, so the AhoyArray runtime has to be in
			// the output even when nothing else in the program uses arrays.
			gen.arrayImpls = true
			gen.output.WriteString("ahoy_string_split_array(")
			gen.generateNodeInternal(object, false)
			if len(args.Children) > 0 {
				gen.output.WriteString(", ")
				gen.generateNodeInternal(args.Children[0], false)
			}
			gen.output.WriteString(")")
			return
		}

		// Generate string method function call
		gen.output.WriteString("ahoy_string_")
		gen.output.WriteString(methodName)
		gen.output.WriteString("(")
		gen.generateNodeInternal(object, false)

		if len(args.Children) > 0 {
			gen.output.WriteString(", ")
			for i, arg := range args.Children {
				if i > 0 {
					gen.output.WriteString(", ")
				}
				gen.generateNodeInternal(arg, false)
			}
		}
		gen.output.WriteString(")")
	} else if isDictMethod || objectType == "dict" {
		// Track which dict method is used
		gen.dictMethods[methodName] = true

		// Generate dict method function call
		gen.output.WriteString("ahoy_dict_")
		gen.output.WriteString(methodName)
		gen.output.WriteString("(")
		// Cast generic/any parameters to HashMap*
		if object.Type == ahoy.NODE_IDENTIFIER {
			objType := gen.inferType(object)
			if objType == "generic" || objType == "any" {
				gen.output.WriteString("(HashMap*)")
			}
		}
		gen.generateNodeInternal(object, false)

		if len(args.Children) > 0 {
			gen.output.WriteString(", ")
			for i, arg := range args.Children {
				if i > 0 {
					gen.output.WriteString(", ")
				}
				gen.generateNodeInternal(arg, false)
			}
		}
		gen.output.WriteString(")")
	} else {
		// Track which array method is used
		gen.arrayMethods[methodName] = true

		// Special handling for push with multiple arguments - generate multiple calls
		if methodName == "push" && len(args.Children) > 1 {
			// Promote before emission so the per-argument decision and the
			// deep-free ownership agree.
			for _, arg := range args.Children {
				gen.promoteArrayStringOwnershipForPush(object, arg)
			}
			for i, arg := range args.Children {
				willDup := gen.pushNeedsStrdup(object, arg)
				// Mark heap-allocated variables as escaping when pushed to
				// arrays by reference; a duplicated string keeps its owner.
				if arg.Type == ahoy.NODE_IDENTIFIER && gen.heapAllocatedVars[arg.Value] && !willDup {
					gen.escapingVars[arg.Value] = true
				}
				if arg.Type == ahoy.NODE_IDENTIFIER && gen.ownedStructVars[arg.Value] {
					gen.escapingVars[arg.Value] = true
				}
				// Pushed closures (by name or directly) carry their captures.
				if arg.Type == ahoy.NODE_IDENTIFIER {
					gen.markLambdaCapturesOf(arg.Value)
				} else if arg.Type == ahoy.NODE_LAMBDA {
					gen.markLambdaCaptures(arg)
				}
				// Transitive stored dependencies (selects, alias chains).
				if !willDup {
					gen.markValueDeps(arg)
				}

				if i > 0 {
					gen.output.WriteString("; ")
				}
				gen.output.WriteString("ahoy_array_push(")
				gen.generateNodeInternal(object, false)
				gen.output.WriteString(", (intptr_t)")

				// Check if we're pushing a struct value (needs heap allocation)
				argType := gen.inferType(arg)
				needsHeapAlloc := false
				structType := ""

				// For struct literals
				if arg.Type == ahoy.NODE_OBJECT_LITERAL && arg.Value != "" {
					needsHeapAlloc = true
					structType = gen.mapType(arg.Value)
				} else if _, isStruct := gen.structs[argType]; isStruct {
					// For Ahoy-defined struct variables
					needsHeapAlloc = true
					structType = gen.mapType(argType)
				} else {
					// Check if it's a C struct type from imported headers
					cType := gen.mapType(argType)
					isCStruct := gen.cTypeDefinitions[cType] && !strings.HasSuffix(cType, "*") &&
						cType != "int" && cType != "float" && cType != "double" &&
						cType != "char" && cType != "bool" && cType != "void" &&
						cType != "char*" && cType != "intptr_t"
					if isCStruct {
						needsHeapAlloc = true
						structType = cType
					}
				}

				if needsHeapAlloc {
					gen.output.WriteString("({ ")
					gen.output.WriteString(structType)
					gen.output.WriteString("* __tmp = malloc(sizeof(")
					gen.output.WriteString(structType)
					gen.output.WriteString(")); *__tmp = ")
					savedOwned := gen.ownPushedStructLiteralFields(arg)
					gen.generateNodeInternal(arg, false)
					gen.pendingOwnedLiteralFields = savedOwned
					gen.output.WriteString("; __tmp; })")
				} else if gen.pushNeedsStrdup(object, arg) {
					// Borrowed static into an owned-strings array: duplicate
					// so the deep free stays sound (multi-arg push path).
					gen.output.WriteString("strdup(")
					gen.generateNodeInternal(arg, false)
					gen.output.WriteString(")")
				} else if object != nil && object.Type == ahoy.NODE_IDENTIFIER &&
					gen.varAllocClass[object.Value] == AllocArena && isStringLikeType(gen.inferType(arg)) && gen.isOwnedStringExpr(arg) {
					// Mixed-class promotion: owned string pushed into an arena
					// array is copied into the arena so rewind reclaims it.
					// The original owned value is freed after copying.
					// The string-type guard keeps ints/floats/bools on the
					// raw path (a "%s" copy of an int segfaulted).
					gen.output.WriteString("({ char* __os = ")
					gen.generateNodeInternal(arg, false)
					gen.output.WriteString("; char* __oc = ahoy_arena_sprintf(__ahoy_frame_arena, \"%s\", __os); free(__os); __oc; })")
				} else {
					gen.generateNodeInternal(arg, false)
				}

				valueType := gen.getValueType(arg)
				gen.output.WriteString(", ")
				gen.output.WriteString(gen.getAhoyTypeEnum(valueType))
				gen.output.WriteString(")")
			}
			return
		}

		// Promote before the call is emitted so the argument decision and
		// the scope-exit deep free always agree.
		if methodName == "push" && len(args.Children) > 0 {
			for _, arg := range args.Children {
				gen.promoteArrayStringOwnershipForPush(object, arg)
			}
		}

		// Generate array method function call
		gen.output.WriteString("ahoy_array_")
		gen.output.WriteString(methodName)
		gen.output.WriteString("(")
		// Cast generic/any parameters to AhoyArray*
		if object.Type == ahoy.NODE_IDENTIFIER {
			objType := gen.inferType(object)
			if objType == "generic" || objType == "any" {
				gen.output.WriteString("(AhoyArray*)")
			}
		}
		gen.generateNodeInternal(object, false)

		if len(args.Children) > 0 {
			gen.output.WriteString(", ")
			for i, arg := range args.Children {
				if i > 0 {
					gen.output.WriteString(", ")
				}
				// For array methods like push, cast to intptr_t
				if methodName == "push" || methodName == "has" || methodName == "fill" {
					willDup := methodName == "push" && gen.pushNeedsStrdup(object, arg)
					// Mark heap-allocated variables as escaping when pushed to arrays.
					// fill stores the value N times: same ownership as push.
					// A duplicated string keeps its own owner, so marking it
					// escaping here would leak the original.
					if (methodName == "push" || methodName == "fill") && arg.Type == ahoy.NODE_IDENTIFIER && gen.heapAllocatedVars[arg.Value] && !willDup {
						gen.escapingVars[arg.Value] = true
					}
					// A whole struct value is copied by value; its owned
					// fields still belong to the local.
					if (methodName == "push" || methodName == "fill") && arg.Type == ahoy.NODE_IDENTIFIER && gen.ownedStructVars[arg.Value] {
						gen.escapingVars[arg.Value] = true
					}
					// A borrowed static pushed/filled into an owned-strings
					// array demotes element ownership (shell-only freeing).
					if methodName == "fill" {
						gen.demoteArrayStringOwnershipOnPush(object, arg)
					}
					// Pushed closures (by name or directly) carry their captures.
					if (methodName == "push" || methodName == "fill") && arg.Type == ahoy.NODE_IDENTIFIER {
						gen.markLambdaCapturesOf(arg.Value)
					} else if (methodName == "push" || methodName == "fill") && arg.Type == ahoy.NODE_LAMBDA {
						gen.markLambdaCaptures(arg)
					}
					// Transitive stored dependencies (selects, alias chains).
					if (methodName == "push" || methodName == "fill") && !willDup {
						gen.markValueDeps(arg)
					}

					// A float goes in as a heap double: the array runtime reads
					// AHOY_TYPE_FLOAT elements as double* (same as dicts).
					argValueType := gen.inferType(arg)
					if methodName == "push" && (argValueType == "float" || argValueType == "double") {
						gen.output.WriteString("(intptr_t)({ double* __fp = malloc(sizeof(double)); *__fp = ")
						gen.generateNodeInternal(arg, false)
						gen.output.WriteString("; __fp; })")
					} else {
						gen.output.WriteString("(intptr_t)")

						// Check if we're pushing a struct value (needs heap allocation)
						if methodName == "push" {
							argType := gen.inferType(arg)
							needsHeapAlloc := false
							structType := ""

							// For struct literals
							if arg.Type == ahoy.NODE_OBJECT_LITERAL && arg.Value != "" {
								needsHeapAlloc = true
								structType = gen.mapType(arg.Value)
							} else if _, isStruct := gen.structs[argType]; isStruct {
								// For Ahoy-defined struct variables
								needsHeapAlloc = true
								structType = gen.mapType(argType)
							} else {
								// Check if it's a C struct type from imported headers
								cType := gen.mapType(argType)
								isCStruct := gen.cTypeDefinitions[cType] && !strings.HasSuffix(cType, "*") &&
									cType != "int" && cType != "float" && cType != "double" &&
									cType != "char" && cType != "bool" && cType != "void" &&
									cType != "char*" && cType != "intptr_t"
								if isCStruct {
									needsHeapAlloc = true
									structType = cType
								}
							}

							if needsHeapAlloc {
								gen.output.WriteString("({ ")
								gen.output.WriteString(structType)
								gen.output.WriteString("* __tmp = malloc(sizeof(")
								gen.output.WriteString(structType)
								gen.output.WriteString(")); *__tmp = ")
								savedOwned := gen.ownPushedStructLiteralFields(arg)
								gen.generateNodeInternal(arg, false)
								gen.pendingOwnedLiteralFields = savedOwned
								gen.output.WriteString("; __tmp; })")
							} else if methodName == "push" && object != nil && object.Type == ahoy.NODE_IDENTIFIER &&
								gen.varAllocClass[object.Value] == AllocArena && isStringLikeType(gen.inferType(arg)) && gen.isOwnedStringExpr(arg) {
								// Mixed-class promotion: a heap-backed value pushed
								// into an arena array is copied into the arena. Do
								// not free identifier sources (they may be used
								// after the push) — only ephemeral owned temps are
								// freed by emitArenaStringCopy.
								gen.emitArenaStringCopy(arg)
							} else if methodName == "push" && gen.pushNeedsStrdup(object, arg) {
								// Borrowed static into an owned-strings array:
								// duplicate so the deep free stays sound.
								gen.output.WriteString("strdup(")
								gen.generateNodeInternal(arg, false)
								gen.output.WriteString(")")
							} else {
								gen.generateNodeInternal(arg, false)
							}
						} else {
							gen.generateNodeInternal(arg, false)
						}
					}
				} else {
					gen.generateNodeInternal(arg, false)
				}
				// For push and fill, also pass the type
				if methodName == "push" && i == 0 {
					valueType := gen.getValueType(arg)
					gen.output.WriteString(", ")
					gen.output.WriteString(gen.getAhoyTypeEnum(valueType))
				}
				// has compares strings by content: the helper needs the
				// needle type so it only strcmps string-vs-string (an int
				// needle against a string element stays a safe mismatch).
				if methodName == "has" && i == 0 {
					valueType := gen.getValueType(arg)
					gen.output.WriteString(", ")
					gen.output.WriteString(gen.getAhoyTypeEnum(valueType))
				}
				if methodName == "fill" && i == 0 {
					valueType := gen.getValueType(arg)
					gen.output.WriteString(", ")
					gen.output.WriteString(gen.getAhoyTypeEnum(valueType))
				}
			}
		}
		gen.output.WriteString(")")
	}
}

// generateStructCallbackCall calls a function-typed struct field:
// ((ret(*)(void*,params))obj.field.fn)(obj.field.env, args...).
func (gen *CodeGenerator) generateStructCallbackCall(object *ahoy.ASTNode, fieldName, funcType string, args *ahoy.ASTNode) {
	params, ret, _ := ahoy.ParseFunctionType(funcType)
	paramList := "void*"
	for _, p := range params {
		paramList += ", " + gen.mapType(p)
	}
	obj := object.Value
	gen.output.WriteString("((")
	gen.output.WriteString(gen.mapType(ret))
	gen.output.WriteString("(*)(")
	gen.output.WriteString(paramList)
	gen.output.WriteString("))")
	gen.output.WriteString(obj)
	gen.output.WriteString(".")
	gen.output.WriteString(fieldName)
	gen.output.WriteString(".fn)(")
	gen.output.WriteString(obj)
	gen.output.WriteString(".")
	gen.output.WriteString(fieldName)
	gen.output.WriteString(".env")
	for _, arg := range args.Children {
		gen.output.WriteString(", ")
		gen.generateNode(arg)
	}
	gen.output.WriteString(")")
}

// emitCCallbackArg writes a raw C function pointer for an argument that lands
// in an imported function's callback parameter. It reports false when the
// argument is not a function value, so the normal argument path handles it.
//
// Only `&name` and non-capturing values can be handed to C: a capturing
// closure's environment has nowhere to go in a C callback signature.
func (gen *CodeGenerator) emitCCallbackArg(arg *ahoy.ASTNode) bool {
	// &name - a reference to a named Ahoy function
	if arg.Type == ahoy.NODE_UNARY_OP && arg.Value == "&" && len(arg.Children) == 1 &&
		arg.Children[0].Type == ahoy.NODE_IDENTIFIER {
		name := arg.Children[0].Value
		if gen.userFunctions[name] {
			if name == "main" {
				name = "ahoy_main"
			}
			gen.output.WriteString(name)
			return true
		}
	}

	// A variable holding a C callback typedef is already a raw pointer.
	if arg.Type == ahoy.NODE_IDENTIFIER {
		if _, ok := gen.cFuncPtrTypedefVar(arg.Value); ok {
			gen.output.WriteString(arg.Value)
			return true
		}
	}

	// A function-typed variable: pass its code pointer. If it captures, the
	// environment is silently dropped, so prefer &name for C callbacks.
	if arg.Type == ahoy.NODE_IDENTIFIER {
		if _, ok := gen.functionValueType(arg.Value); ok {
			gen.output.WriteString(arg.Value + ".fn")
			return true
		}
	}

	return false
}

// cFuncPtrTypedefVar returns the C callback typedef a variable holds, if any.
// Such a variable is a raw C function pointer, not an AhoyFn.
func (gen *CodeGenerator) cFuncPtrTypedefVar(name string) (*ahoy.CFuncPtrTypedef, bool) {
	t := gen.functionVars[name]
	if t == "" {
		t = gen.variables[name]
	}
	if t == "" {
		return nil, false
	}
	td := gen.cFuncPtrTypedefs[t]
	return td, td != nil
}

// generateCallbackTypedefCall calls a variable that holds a C function pointer:
// the C call is direct because the value is already a raw pointer.
func (gen *CodeGenerator) generateCallbackTypedefCall(node *ahoy.ASTNode, td *ahoy.CFuncPtrTypedef) {
	gen.output.WriteString(node.Value)
	gen.output.WriteString("(")
	for i, arg := range node.Children {
		if i > 0 {
			gen.output.WriteString(", ")
		}
		gen.generateNode(arg)
	}
	gen.output.WriteString(")")
}

// functionValueType returns the fn(...) type of a variable, if it holds one.
func (gen *CodeGenerator) functionValueType(name string) (string, bool) {
	if t, ok := gen.functionVars[name]; ok && ahoy.IsFunctionType(t) {
		return t, true
	}
	if t, ok := gen.variables[name]; ok && ahoy.IsFunctionType(t) {
		return t, true
	}
	return "", false
}

// generateIndirectCall calls through a function value:
// ((ret(*)(void*,params))f.fn)(f.env, args...).
func (gen *CodeGenerator) generateIndirectCall(node *ahoy.ASTNode, funcType string) {
	params, ret, _ := ahoy.ParseFunctionType(funcType)
	paramList := "void*"
	for _, p := range params {
		paramList += ", " + gen.mapType(p)
	}
	gen.output.WriteString("((")
	gen.output.WriteString(gen.mapType(ret))
	gen.output.WriteString("(*)(")
	gen.output.WriteString(paramList)
	gen.output.WriteString("))")
	gen.output.WriteString(node.Value)
	gen.output.WriteString(".fn)(")
	gen.output.WriteString(node.Value)
	gen.output.WriteString(".env")
	for _, arg := range node.Children {
		gen.output.WriteString(", ")
		gen.generateNode(arg)
	}
	gen.output.WriteString(")")
}

// emitFunctionReference writes an AhoyFn for a named function. A thunk adapts
// the function to the (void* env, params...) convention every function value
// uses, so a call through a value has exactly one shape.
func (gen *CodeGenerator) emitFunctionReference(name string) {
	gen.output.WriteString(gen.funcRefExpr(name))
}

// funcRefExpr emits (once) the reference thunk for a named function and
// returns the AhoyFn expression as a string, for contexts that build C as
// text (struct-field defaults).
func (gen *CodeGenerator) funcRefExpr(name string) string {
	thunk := "__ahoy_ref_" + name
	if !gen.funcRefThunks[name] {
		gen.funcRefThunks[name] = true

		retC := "void"
		retTypes := gen.functionReturnTypes[name]
		if len(retTypes) == 1 {
			retC = gen.mapType(retTypes[0])
		} else if len(retTypes) > 1 {
			fmt.Fprintf(os.Stderr, "error: '%s' returns multiple values and cannot be used as a function value\n", name)
			gen.hasError = true
		}

		var sig, args []string
		for i, pt := range gen.functionParamTypes[name] {
			ct := "intptr_t"
			if pt != "" && pt != "any" && pt != "generic" {
				ct = gen.mapType(pt)
			}
			sig = append(sig, fmt.Sprintf("%s p%d", ct, i))
			args = append(args, fmt.Sprintf("p%d", i))
		}

		cName := name
		if name == "main" {
			cName = "ahoy_main"
		}
		call := fmt.Sprintf("%s(%s)", cName, strings.Join(args, ", "))
		body := call + ";"
		if retC != "void" {
			body = "return " + call + ";"
		}
		// A zero-parameter function must not leave a trailing comma in the
		// thunk's parameter list (`void* __env, )` is not a C parameter list).
		thunkParams := "void* __env"
		if len(sig) > 0 {
			thunkParams += ", " + strings.Join(sig, ", ")
		}
		gen.closureDecls.WriteString("static ")
		gen.closureDecls.WriteString(retC)
		gen.closureDecls.WriteString(" ")
		gen.closureDecls.WriteString(thunk)
		gen.closureDecls.WriteString("(")
		gen.closureDecls.WriteString(thunkParams)
		gen.closureDecls.WriteString(") { (void)__env; ")
		gen.closureDecls.WriteString(body)
		gen.closureDecls.WriteString(" }\n")
	}
	return "((AhoyFn){ (void(*)(void))" + thunk + ", NULL })"
}

// generateLambdaValue emits a lambda as an AhoyFn. The lambda becomes a static
// C function with the (void* env, params...) convention; captured locals are
// copied into a heap environment it reads through env.
func (gen *CodeGenerator) generateLambdaValue(node *ahoy.ASTNode) {
	paramCount := 0
	for _, ch := range node.Value {
		if ch >= '0' && ch <= '9' {
			paramCount = paramCount*10 + int(ch-'0')
		}
	}
	if paramCount > len(node.Children) {
		paramCount = len(node.Children)
	}
	params := node.Children[:paramCount]
	body := node.Children[paramCount]

	// The declared fn(...) type of the variable being initialised supplies the
	// parameter and return types when the lambda itself is unannotated.
	var declaredParams []string
	declaredRet := ""
	if gen.pendingFuncType != "" {
		if dp, dr, ok := ahoy.ParseFunctionType(gen.pendingFuncType); ok {
			declaredParams = dp
			declaredRet = dr
		}
	}

	paramNames := map[string]bool{}
	var sig []string
	for i, param := range params {
		paramNames[param.Value] = true
		pt := param.DataType
		if pt == "" && i < len(declaredParams) {
			pt = declaredParams[i]
		}
		if pt == "" {
			pt = "int"
		}
		sig = append(sig, fmt.Sprintf("%s p%d", gen.mapType(pt), i))
	}

	// Which enclosing locals does the body use?
	var captures []string
	seen := map[string]bool{}
	var collect func(n *ahoy.ASTNode)
	collect = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_IDENTIFIER && !paramNames[n.Value] && !seen[n.Value] {
			if !gen.userFunctions[n.Value] {
				if _, ok := gen.functionVars[n.Value]; ok {
					seen[n.Value] = true
					captures = append(captures, n.Value)
				} else if _, ok := gen.variables[n.Value]; ok {
					seen[n.Value] = true
					captures = append(captures, n.Value)
				}
			}
		}
		// A container access carries the variable it reads in Value rather than
		// in a child identifier (xs[0], d<"k">), so those have to be collected
		// here too or a closure over an array/dict names a local that does not
		// exist inside the thunk.
		if (n.Type == ahoy.NODE_ARRAY_ACCESS || n.Type == ahoy.NODE_DICT_ACCESS) &&
			!paramNames[n.Value] && !seen[n.Value] && !gen.userFunctions[n.Value] {
			if _, ok := gen.functionVars[n.Value]; ok {
				seen[n.Value] = true
				captures = append(captures, n.Value)
			} else if _, ok := gen.variables[n.Value]; ok {
				seen[n.Value] = true
				captures = append(captures, n.Value)
			}
		}
		for _, c := range n.Children {
			collect(c)
		}
	}
	collect(body)

	id := gen.varCounter
	gen.varCounter++
	thunk := fmt.Sprintf("__ahoy_lambda_%d", id)

	// The declared type of the field/variable being initialised wins over the
	// inferred one: the thunk is called through the declared function pointer,
	// so a thunk that returns double where the type says int is undefined
	// behaviour at the call site (the double bits came back as a garbage int).
	retType := gen.inferType(body)
	if declaredRet != "" && declaredRet != "unknown" {
		retType = declaredRet
	}
	if retType == "" || retType == "unknown" {
		retType = "int"
	}
	retC := gen.mapType(retType)

	envName := ""
	if len(captures) > 0 {
		envName = fmt.Sprintf("__ahoy_env_%d", id)
		gen.closureDecls.WriteString("typedef struct {\n")
		for _, c := range captures {
			t := gen.functionVars[c]
			if t == "" {
				t = gen.variables[c]
			}
			gen.closureDecls.WriteString("    ")
			gen.closureDecls.WriteString(gen.mapType(t))
			gen.closureDecls.WriteString(" ")
			gen.closureDecls.WriteString(c)
			gen.closureDecls.WriteString(";\n")
		}
		gen.closureDecls.WriteString("} ")
		gen.closureDecls.WriteString(envName)
		gen.closureDecls.WriteString(";\n")
	}

	// Emit the body with captured names redirected into the environment. The
	// output builder is swapped for a fresh one while the body is generated.
	savedOutput := gen.output
	savedIndent := gen.indent
	savedCaptures := gen.closureCaptures
	gen.output = &strings.Builder{}
	gen.indent = 0
	gen.closureCaptures = map[string]string{}
	// The thunk's C parameters are p0, p1, ...; the body uses the source names.
	for i, param := range params {
		gen.closureCaptures[param.Value] = fmt.Sprintf("p%d", i)
	}
	for _, c := range captures {
		gen.closureCaptures[c] = fmt.Sprintf("((%s*)__env)->%s", envName, c)
	}
	if retC == "void" {
		gen.generateNodeInternal(body, false)
	} else {
		// Cast to the thunk's return type so a body that infers differently
		// (a dict read is double, the declared return is int) still returns
		// the value the caller's function pointer expects.
		gen.output.WriteString("return (")
		gen.output.WriteString(retC)
		gen.output.WriteString(")(")
		gen.generateNodeInternal(body, false)
		gen.output.WriteString(")")
	}
	bodyCode := gen.output.String()
	gen.output = savedOutput
	gen.indent = savedIndent
	gen.closureCaptures = savedCaptures

	if envName == "" {
		gen.closureDecls.WriteString("static ")
		gen.closureDecls.WriteString(retC)
		gen.closureDecls.WriteString(" ")
		gen.closureDecls.WriteString(thunk)
		gen.closureDecls.WriteString("(void* __env")
		if len(sig) > 0 {
			gen.closureDecls.WriteString(", ")
			gen.closureDecls.WriteString(strings.Join(sig, ", "))
		}
		gen.closureDecls.WriteString(") { (void)__env; ")
		gen.closureDecls.WriteString(bodyCode)
		gen.closureDecls.WriteString("; }\n")
		gen.output.WriteString("((AhoyFn){ (void(*)(void))")
		gen.output.WriteString(thunk)
		gen.output.WriteString(", NULL })")
		return
	}

	gen.closureDecls.WriteString("static ")
	gen.closureDecls.WriteString(retC)
	gen.closureDecls.WriteString(" ")
	gen.closureDecls.WriteString(thunk)
	gen.closureDecls.WriteString("(void* __env")
	if len(sig) > 0 {
		gen.closureDecls.WriteString(", ")
		gen.closureDecls.WriteString(strings.Join(sig, ", "))
	}
	gen.closureDecls.WriteString(") { ")
	gen.closureDecls.WriteString(bodyCode)
	gen.closureDecls.WriteString("; }\n")
	var alloc strings.Builder
	fmt.Fprintf(&alloc, "({ %s* __e = (%s*)malloc(sizeof(%s)); ", envName, envName, envName)
	for _, c := range captures {
		fmt.Fprintf(&alloc, "__e->%s = %s; ", c, gen.nameExpr(c))
	}
	fmt.Fprintf(&alloc, "(AhoyFn){ (void(*)(void))%s, __e }; })", thunk)
	gen.output.WriteString(alloc.String())
}

func (gen *CodeGenerator) generateUnaryOp(node *ahoy.ASTNode) {
	switch node.Value {
	case "not":
		gen.output.WriteString("!")
	case "bnot":
		gen.output.WriteString("~")
	case "^":
		// Pointer dereference - convert ^ to *
		gen.output.WriteString("*")
	case "&":
		// A value stored into a C callback typedef variable is a raw C
		// function pointer, so the reference is the function's C name.
		if gen.pendingCType != "" && len(node.Children) == 1 && node.Children[0].Type == ahoy.NODE_IDENTIFIER &&
			gen.userFunctions[node.Children[0].Value] {
			name := node.Children[0].Value
			if name == "main" {
				name = "ahoy_main"
			}
			gen.output.WriteString(name)
			return
		}
		// Address-of a variable, or a reference to a named function.
		if len(node.Children) == 1 && node.Children[0].Type == ahoy.NODE_IDENTIFIER &&
			gen.userFunctions[node.Children[0].Value] {
			gen.emitFunctionReference(node.Children[0].Value)
			return
		}
		gen.output.WriteString("&")
	default:
		gen.output.WriteString(node.Value)
	}
	gen.generateNode(node.Children[0])
}

func (gen *CodeGenerator) generateTernary(node *ahoy.ASTNode) {
	// C ternary: condition ? true_expr : false_expr
	gen.output.WriteString("(")
	gen.generateTestCondition(node.Children[0]) // condition
	gen.output.WriteString(" ? ")
	gen.generateNode(node.Children[1]) // true branch
	gen.output.WriteString(" : ")
	gen.generateNode(node.Children[2]) // false branch
	gen.output.WriteString(")")
}

// arrayLiteralAllPrimitive reports whether every element of an array literal
// is a primitive Value (int/bool/char) literal or expression that
// does not allocate heap memory. Such arrays are safe to arena-route.
// Floats/doubles are EXCLUDED: each element is a heap-boxed double
// (malloc per element), which rewind cannot reclaim and scope exit never
// frees for arena arrays — routing them leaks every box.
func (gen *CodeGenerator) arrayLiteralAllPrimitive(node *ahoy.ASTNode) bool {
	if len(node.Children) == 0 {
		return true
	}
	for _, c := range node.Children {
		t := gen.inferType(c)
		switch t {
		case "int", "bool", "char", "int8", "int16", "int32", "int64":
			// ok
		default:
			return false
		}
	}
	return true
}

// arrayLiteralAllArenaCompatible reports whether every element of an array
// literal is safe to store in an arena-allocated array: primitives, static
// strings, f-strings (arena in non-return context) and arena-class
// identifiers. Owned strings/containers/structs disqualify (they would need
// promotion, which is not done here).
func (gen *CodeGenerator) arrayLiteralAllArenaCompatible(node *ahoy.ASTNode) bool {
	if len(node.Children) == 0 {
		return true
	}
	for _, c := range node.Children {
		t := gen.inferType(c)
		switch t {
		case "int", "float", "double", "bool", "char", "int8", "int16", "int32", "int64":
			// ok
		case "string", "char*", "const char*":
			if c.Type == ahoy.NODE_STRING || c.Type == ahoy.NODE_RAW_STRING {
				// static literal: safe
				continue
			}
			if c.Type == ahoy.NODE_F_STRING {
				// arena in non-return context
				if gen.inReturnExpr || gen.inForeignCall {
					return false
				}
				continue
			}
			if c.Type == ahoy.NODE_IDENTIFIER {
				if gen.varAllocClass[c.Value] == AllocOwned {
					return false
				}
				continue
			}
			return false
		default:
			return false
		}
	}
	return true
}

func (gen *CodeGenerator) generateArrayLiteral(node *ahoy.ASTNode) {
	defer func() { gen.inRetainingLiteral = false }()
	gen.inRetainingLiteral = true
	gen.arrayImpls = true
	gen.lastArrayLiteralArena = false

	// Create array with initial capacity
	arrName := fmt.Sprintf("arr_%d", gen.varCounter)
	gen.varCounter++

	// Check if we have an explicit type from context
	var explicitElementType string
	if gen.currentTypeContext != "" && strings.HasPrefix(gen.currentTypeContext, "array[") {
		explicitElementType = strings.TrimSuffix(strings.TrimPrefix(gen.currentTypeContext, "array["), "]")
	}

	// Determine if this is a typed array (only if explicitly annotated)
	isTyped := explicitElementType != ""
	var elementType string
	if explicitElementType != "" {
		elementType = explicitElementType
	}

	// Use simple C array initialization
	gen.output.WriteString("({ ")
	// Phase 5: route primitive (all-Value) arrays to the frame arena when
	// routing is on. Element class is Value, so no frees are needed and the
	// rewind reclaims the shell + data together.
	gen.lastArrayLiteralArena = gen.arenaRouting && gen.arrayLiteralAllPrimitive(node)
	var arrayAlloc string
	if gen.lastArrayLiteralArena {
		arrayAlloc = "ahoy_arena_alloc(__ahoy_frame_arena, "
	} else {
		arrayAlloc = "malloc("
	}
	gen.output.WriteString("AhoyArray* ")
	gen.output.WriteString(arrName)
	gen.output.WriteString(" = ")
	gen.output.WriteString(arrayAlloc)
	gen.output.WriteString("sizeof(AhoyArray)); ")
	gen.output.WriteString(arrName)
	gen.output.WriteString("->length = ")
	gen.output.WriteString(strconv.Itoa(len(node.Children)))
	gen.output.WriteString("; ")
	gen.output.WriteString(arrName)
	gen.output.WriteString("->capacity = ")
	gen.output.WriteString(strconv.Itoa(len(node.Children)))
	gen.output.WriteString("; ")
	gen.output.WriteString(arrName)
	gen.output.WriteString("->data = ")
	gen.output.WriteString(arrayAlloc)
	gen.output.WriteString(strconv.Itoa(len(node.Children)))
	gen.output.WriteString(" * sizeof(intptr_t)); ")
	gen.output.WriteString(arrName)
	gen.output.WriteString("->types = ")
	gen.output.WriteString(arrayAlloc)
	gen.output.WriteString(strconv.Itoa(len(node.Children)))
	gen.output.WriteString(" * sizeof(AhoyValueType)); ")

	// Set typed/mixed flag - only typed if explicitly annotated
	if isTyped {
		gen.output.WriteString(arrName)
		gen.output.WriteString("->is_typed = 1; ")
		gen.output.WriteString(arrName)
		gen.output.WriteString("->element_type = ")
		gen.output.WriteString(gen.getAhoyTypeEnum(elementType))
		gen.output.WriteString("; ")
	} else {
		gen.output.WriteString(arrName)
		gen.output.WriteString("->is_typed = 0; ")
	}

	// Check if array element type is a C struct or Ahoy struct (for typed arrays)
	var elemCType string
	var isElemStruct bool
	if isTyped && elementType != "" {
		elemCType = gen.mapType(elementType)
		isCStruct := gen.cTypeDefinitions[elemCType] && !strings.HasSuffix(elemCType, "*") &&
			elemCType != "int" && elemCType != "double" && elemCType != "char*" && elemCType != "bool"
		isAhoyStruct := false
		if !isCStruct {
			if _, exists := gen.structs[elementType]; exists {
				isAhoyStruct = true
			} else if _, exists := gen.structs[elemCType]; exists {
				isAhoyStruct = true
			}
		}
		isElemStruct = isCStruct || isAhoyStruct
	}

	// Add elements - cast to intptr_t for pointer safety and track types
	for i, child := range node.Children {
		valueType := gen.getValueType(child)
		gen.output.WriteString(arrName)
		gen.output.WriteString("->types[")
		gen.output.WriteString(strconv.Itoa(i))
		gen.output.WriteString("] = ")
		gen.output.WriteString(gen.getAhoyTypeEnum(valueType))
		gen.output.WriteString("; ")

		// Special handling for floats - need to allocate heap memory
		if valueType == "float" || valueType == "double" {
			gen.output.WriteString(arrName)
			gen.output.WriteString("->data[")
			gen.output.WriteString(strconv.Itoa(i))
			gen.output.WriteString("] = (intptr_t)({ double* __float_ptr_")
			gen.output.WriteString(strconv.Itoa(gen.varCounter))
			gen.output.WriteString(" = malloc(sizeof(double)); *__float_ptr_")
			gen.output.WriteString(strconv.Itoa(gen.varCounter))
			gen.output.WriteString(" = ")
			gen.varCounter++
			gen.generateNode(child)
			gen.output.WriteString("; __float_ptr_")
			gen.output.WriteString(strconv.Itoa(gen.varCounter - 1))
			gen.output.WriteString("; }); ")
		} else if isElemStruct {
			// For structs (C or Ahoy), determine actual C type from element
			actualCType := elemCType
			if child.Type == ahoy.NODE_IDENTIFIER {
				// Look up the variable's actual declared type
				if varType, exists := gen.variables[child.Value]; exists {
					actualCType = gen.mapType(varType)
				} else if varType, exists := gen.functionVars[child.Value]; exists {
					actualCType = gen.mapType(varType)
				}
			}

			// For structs (C or Ahoy), allocate heap memory and copy the struct
			gen.output.WriteString(arrName)
			gen.output.WriteString("->data[")
			gen.output.WriteString(strconv.Itoa(i))
			gen.output.WriteString("] = (intptr_t)({ ")
			gen.output.WriteString(actualCType)
			gen.output.WriteString("* __struct_ptr_")
			gen.output.WriteString(strconv.Itoa(gen.varCounter))
			gen.output.WriteString(" = malloc(sizeof(")
			gen.output.WriteString(actualCType)
			gen.output.WriteString(")); *__struct_ptr_")
			gen.output.WriteString(strconv.Itoa(gen.varCounter))
			gen.output.WriteString(" = ")
			gen.varCounter++
			gen.generateNode(child)
			gen.output.WriteString("; __struct_ptr_")
			gen.output.WriteString(strconv.Itoa(gen.varCounter - 1))
			gen.output.WriteString("; }); ")
		} else {
			// Check if this element is a struct (even in untyped arrays)
			isChildStruct := false
			childCType := ""
			if child.Type == ahoy.NODE_IDENTIFIER {
				if varType, exists := gen.variables[child.Value]; exists {
					childCType = gen.mapType(varType)
					// Check if it's a known struct
					if _, isStruct := gen.structs[varType]; isStruct {
						isChildStruct = true
					} else if _, isStruct := gen.structs[childCType]; isStruct {
						isChildStruct = true
					}
				} else if varType, exists := gen.functionVars[child.Value]; exists {
					childCType = gen.mapType(varType)
					if _, isStruct := gen.structs[varType]; isStruct {
						isChildStruct = true
					} else if _, isStruct := gen.structs[childCType]; isStruct {
						isChildStruct = true
					}
				}
			} else if child.Type == ahoy.NODE_OBJECT_LITERAL && child.Value != "" {
				// Object literal with type name
				childCType = gen.mapType(child.Value)
				if _, isStruct := gen.structs[child.Value]; isStruct {
					isChildStruct = true
				}
			}

			if isChildStruct && childCType != "" {
				// Struct in untyped array - need to allocate heap memory
				gen.output.WriteString(arrName)
				gen.output.WriteString("->data[")
				gen.output.WriteString(strconv.Itoa(i))
				gen.output.WriteString("] = (intptr_t)({ ")
				gen.output.WriteString(childCType)
				gen.output.WriteString("* __struct_ptr_")
				gen.output.WriteString(strconv.Itoa(gen.varCounter))
				gen.output.WriteString(" = malloc(sizeof(")
				gen.output.WriteString(childCType)
				gen.output.WriteString(")); *__struct_ptr_")
				gen.output.WriteString(strconv.Itoa(gen.varCounter))
				gen.output.WriteString(" = ")
				gen.varCounter++
				gen.generateNode(child)
				gen.output.WriteString("; __struct_ptr_")
				gen.output.WriteString(strconv.Itoa(gen.varCounter - 1))
				gen.output.WriteString("; }); ")
			} else {
				gen.output.WriteString(arrName)
				gen.output.WriteString("->data[")
				gen.output.WriteString(strconv.Itoa(i))
				gen.output.WriteString("] = (intptr_t)")
				gen.generateNode(child)
				gen.output.WriteString("; ")
			}
		}
	}

	if gen.lastArrayLiteralArena {
		gen.output.WriteString("ahoy_arena_array_register(")
		gen.output.WriteString(arrName)
		gen.output.WriteString(", __ahoy_frame_arena); ")
	}
	gen.output.WriteString(arrName)
	gen.output.WriteString("; })")
}

// nameExpr returns the C expression for a variable reference. Accesses that
// name their object (xs[0], d<"k">, d<"k">: v) emit that object directly
// instead of generating the identifier node, so they must ask here: inside a
// closure thunk a captured local lives in the environment, and the raw name
// would not compile.
func (gen *CodeGenerator) nameExpr(name string) string {
	if expr, isCapture := gen.closureCaptures[name]; isCapture {
		return expr
	}
	return name
}

// bufferElemOf maps a buffer spelling to its element lane: "buffer[int]"
// is the int lane, everything else (buffer[f32], and any unrecognized
// spelling the checker did not reject) is the float lane.
func bufferElemOf(langType string) string {
	if langType == "buffer[int]" {
		return "int"
	}
	return "f32"
}

// bufferCStruct names the C struct for a lane.
func bufferCStruct(elem string) string {
	if elem == "int" {
		return "AhoyBufferI32"
	}
	return "AhoyBufferF32"
}

// bufferCarith names the C element type for value conversions.
func bufferCarith(elem string) string {
	if elem == "int" {
		return "int32_t"
	}
	return "float"
}

// bufferElemOfVar resolves a variable's buffer lane from its declared
// type, defaulting to the float lane for untyped or unknown holders
// (the pre-lane behavior).
func (gen *CodeGenerator) bufferElemOfVar(name string) string {
	if varType, exists := gen.variables[name]; exists && strings.HasPrefix(varType, "buffer[") {
		return bufferElemOf(varType)
	}
	if varType, exists := gen.functionVars[name]; exists && strings.HasPrefix(varType, "buffer[") {
		return bufferElemOf(varType)
	}
	return "f32"
}

// bufferElemOfField resolves a struct field's buffer lane ("", unknown).
func (gen *CodeGenerator) bufferElemOfField(structName, field string) string {
	if info, ok := gen.structs[structName]; ok {
		for _, f := range info.Fields {
			if f.Name == field && strings.HasPrefix(f.AhoyType, "buffer[") {
				return bufferElemOf(f.AhoyType)
			}
		}
	}
	if info, ok := gen.structs[capitalizeFirst(structName)]; ok {
		for _, f := range info.Fields {
			if f.Name == field && strings.HasPrefix(f.AhoyType, "buffer[") {
				return bufferElemOf(f.AhoyType)
			}
		}
	}
	return ""
}

// bufferElemOfNode resolves the lane of a buffer-valued node: a named
// variable by declaration, a member read via its struct's field, and a
// buffer builtin result by its own spelling. Unknown shapes stay float,
// preserving the pre-lane behavior.
func (gen *CodeGenerator) bufferElemOfNode(node *ahoy.ASTNode) string {
	if node == nil {
		return "f32"
	}
	if node.Type == ahoy.NODE_IDENTIFIER && node.Value != "" {
		if e := gen.bufferElemOfVar(node.Value); e != "" {
			// bufferElemOfVar defaults f32; only trust it when the name
			// is actually a known buffer holder.
			if gen.isBufferVar(node.Value) {
				return e
			}
		}
	}
	if node.Type == ahoy.NODE_MEMBER_ACCESS && node.Value != "" && len(node.Children) > 0 {
		obj := node.Children[0]
		objType := gen.inferType(obj)
		if st, ok := gen.structs[strings.TrimPrefix(objType, "struct:")]; ok {
			for _, f := range st.Fields {
				if f.Name == node.Value && strings.HasPrefix(f.AhoyType, "buffer[") {
					return bufferElemOf(f.AhoyType)
				}
			}
		}
		// Array-element member (nodes[i].field): element type carries it.
		if obj.Type == ahoy.NODE_ARRAY_ACCESS && obj.Value != "" {
			if et, exists := gen.arrayElementTypes[obj.Value]; exists {
				if st, ok := gen.structs[et]; ok {
					for _, f := range st.Fields {
						if f.Name == node.Value && strings.HasPrefix(f.AhoyType, "buffer[") {
							return bufferElemOf(f.AhoyType)
						}
					}
				}
			}
		}
	}
	if node.Type == ahoy.NODE_CALL {
		switch node.Value {
		case "buffer_int", "from_bytes_int":
			return "int"
		case "grow":
			if len(node.Children) > 0 {
				if t := gen.inferType(node.Children[0]); strings.HasPrefix(t, "buffer[") {
					return bufferElemOf(t)
				}
			}
		}
	}
	return "f32"
}

// isBufferVar reports whether name holds a buffer (either lane).
func (gen *CodeGenerator) isBufferVar(name string) bool {
	if varType, exists := gen.variables[name]; exists {
		if strings.HasPrefix(varType, "buffer[") {
			return true
		}
	}
	if varType, exists := gen.functionVars[name]; exists {
		if strings.HasPrefix(varType, "buffer[") {
			return true
		}
	}
	return false
}

// generateBufferRead emits a load from contiguous storage
// (bounds-checked unless -fast or an lvalue context). elem is the lane:
// "f32" reads float bits, "int" reads int32.
func (gen *CodeGenerator) generateBufferRead(node *ahoy.ASTNode, objExpr string, arrayName string, elem string) {
	cStruct := bufferCStruct(elem)
	// A hoisted loop guard (see collectProvableBuffers) already proved this
	// exact index in range for this buffer; emit the unchecked load.
	if gen.enableBoundsChecking && !gen.skipBoundsCheck && !gen.rangeProvesBuffer(arrayName, node.Children[0]) {
		gen.output.WriteString("({ ")
		gen.output.WriteString("int __idx = ")
		gen.generateNode(node.Children[0])
		gen.output.WriteString("; ")
		gen.output.WriteString(cStruct)
		gen.output.WriteString("* __b = ")
		gen.output.WriteString(objExpr)
		gen.output.WriteString("; ")
		gen.output.WriteString("if (__idx < 0 || __idx >= __b->length) { ")
		gen.output.WriteString("fprintf(stderr, \"RUNTIME ERROR: Buffer bounds violation\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  File: ")
		gen.output.WriteString(gen.sourceFilename)
		gen.output.WriteString("\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  Line: ")
		gen.output.WriteString(strconv.Itoa(node.Line))
		gen.output.WriteString("\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  Buffer: ")
		gen.output.WriteString(arrayName)
		gen.output.WriteString("\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  Index: %d\\n\", __idx); ")
		gen.output.WriteString("fprintf(stderr, \"  Valid range: 0 to %d\\n\", __b->length - 1); ")
		gen.output.WriteString("ahoy_fatal_exit_at(NULL, 0); } ")
		gen.output.WriteString("__b->data[__idx]; })")
		return
	}
	gen.output.WriteString(objExpr)
	gen.output.WriteString("->data[")
	gen.generateNode(node.Children[0])
	gen.output.WriteString("]")
}

// generateStringSlice emits s[lo:hi] via a fresh malloc'd copy (bounds
// clamped in C). Omitted bounds arrive as 0 / 999999999 literals, which
// the clamp makes exact.
func (gen *CodeGenerator) generateStringSlice(node *ahoy.ASTNode) {
	gen.stringMethods["slice"] = true
	gen.output.WriteString("ahoy_string_slice(")
	gen.generateNode(node.Children[0])
	gen.output.WriteString(", ")
	gen.generateNode(node.Children[1])
	gen.output.WriteString(", ")
	gen.generateNode(node.Children[2])
	gen.output.WriteString(")")
}

// generateStringIndex emits a bounds-checked byte read s[i] as a C char.
// The failure report mirrors the array path so out-of-range string indexing
// reads the same in crash logs.
func (gen *CodeGenerator) generateStringIndex(node *ahoy.ASTNode, objExpr string, arrayName string) {
	gen.output.WriteString("({ const char* __s = ")
	gen.output.WriteString(objExpr)
	gen.output.WriteString("; int __idx = ")
	gen.generateNode(node.Children[0])
	gen.output.WriteString("; int __n = strlen(__s); ")
	gen.output.WriteString("if (__idx < 0 || __idx >= __n) { ")
	gen.output.WriteString("fprintf(stderr, \"RUNTIME ERROR: String index out of bounds\\n\"); ")
	gen.output.WriteString("fprintf(stderr, \"  File: ")
	gen.output.WriteString(gen.sourceFilename)
	gen.output.WriteString("\\n\"); ")
	gen.output.WriteString("fprintf(stderr, \"  Line: ")
	gen.output.WriteString(strconv.Itoa(node.Line))
	gen.output.WriteString("\\n\"); ")
	gen.output.WriteString("fprintf(stderr, \"  String: ")
	gen.output.WriteString(arrayName)
	gen.output.WriteString("\\n\"); ")
	gen.output.WriteString("fprintf(stderr, \"  Index: %d\\n\", __idx); ")
	gen.output.WriteString("fprintf(stderr, \"  Valid range: 0 to %d\\n\", __n - 1); ")
	gen.output.WriteString("ahoy_fatal_exit_at(NULL, 0); } __s[__idx]; })")
}

// charTarget reports whether a variable name currently holds a char:
// the slot a 1-character literal coerces into.
func (gen *CodeGenerator) charTarget(name string) bool {
	if t, ok := gen.variables[name]; ok && t == "char" {
		return true
	}
	if t, ok := gen.functionVars[name]; ok && t == "char" {
		return true
	}
	return false
}

// generateCharSlot emits a value into a char-typed slot. A 1-character
// string literal becomes a C char literal ('x'); anything else (a char
// variable, call result, index read) emits normally. Multi-character
// literals are rejected by the checker; dynamic strings need s[i].
func (gen *CodeGenerator) generateCharSlot(node *ahoy.ASTNode) {
	if node.Type == ahoy.NODE_STRING {
		if r := []rune(node.Value); len(r) == 1 {
			gen.output.WriteString("'")
			gen.output.WriteString(escapeCharLiteral(r[0]))
			gen.output.WriteString("'")
			return
		}
	}
	gen.generateNode(node)
}

// escapeCharLiteral renders one rune as C char-literal contents.
func escapeCharLiteral(r rune) string {
	switch r {
	case '\'':
		return "\\'"
	case '\\':
		return "\\\\"
	case '\n':
		return "\\n"
	case '\t':
		return "\\t"
	case '\r':
		return "\\r"
	case 0:
		return "\\0"
	}
	return string(r)
}

// isCDirectIndexType reports whether a variable type is a raw C pointer that
// indexes directly (`pp[i]` -> `pp[i]`), rather than an AhoyArray (`->data`).
// Ahoy runtime pointers (arrays, dicts, buffers, pools, jobs, JSON) are
// excluded; everything else ending in `*` (char**, struct dirent*,
// struct stat*, FileList*) is direct. Fixed-size C arrays (`char[256]`,
// as in `struct dirent.d_name`) are direct too.
func isCDirectIndexType(t string) bool {
	if t == "" {
		return false
	}
	if strings.Contains(t, "[") && strings.Contains(t, "]") {
		// `char[256]`, `int[4]`: C array field, direct `a[i]`.
		if strings.HasPrefix(t, "array[") || strings.HasPrefix(t, "buffer[") {
			return false
		}
		return true
	}
	if !strings.HasSuffix(t, "*") {
		return false
	}
	if t == "AhoyArray*" || t == "HashMap*" || t == "AhoyBufferF32*" ||
		t == "AhoyBufferI32*" || t == "AhoyPool*" || t == "AhoyJob*" ||
		t == "AhoyJSON*" || t == "char*" {
		// char* has its own byte-index path (generateStringIndex); it never
		// reaches here, but exclude it for clarity.
		return false
	}
	// Buffers by Ahoy spelling also stay on their path (checked before this).
	if strings.HasPrefix(t, "buffer[") {
		return false
	}
	return true
}

// viewVarType returns the declared view[T] type of a local/parameter, or
// false when the name is not a view.
func (gen *CodeGenerator) viewVarType(name string) (string, bool) {
	if t, ok := gen.variables[name]; ok && strings.HasPrefix(t, "view[") {
		return t, true
	}
	if t, ok := gen.functionVars[name]; ok && strings.HasPrefix(t, "view[") {
		return t, true
	}
	return "", false
}

func viewElemType(viewType string) string {
	if strings.HasPrefix(viewType, "view[") && strings.HasSuffix(viewType, "]") {
		return strings.TrimSuffix(strings.TrimPrefix(viewType, "view["), "]")
	}
	return "int"
}

// generateViewConstructor emits xs.view(lo, hi) / v.view(lo, hi) as an
// AhoyView value. The root array is borrowed: if it is a heap local, mark it
// escaping so autofree cannot reclaim it while the view may still be used.
func (gen *CodeGenerator) generateViewConstructor(object, args *ahoy.ASTNode, recvType string, isView bool) {
	gen.arrayImpls = true
	gen.arrayMethods["length"] = true
	lo := ""
	hi := ""
	if args != nil && len(args.Children) > 0 {
		lo = gen.bufferedNode(args.Children[0])
	}
	if args != nil && len(args.Children) > 1 {
		hi = gen.bufferedNode(args.Children[1])
	}

	if object.Type == ahoy.NODE_IDENTIFIER && gen.heapAllocatedVars[object.Value] {
		gen.escapingVars[object.Value] = true
	} else if root := accessRootIdentifier(object); root != "" && gen.heapAllocatedVars[root] {
		// A view into a struct field (h.xs.view(...)) keeps the containing
		// value alive; over-marking leaks rather than dangles.
		gen.escapingVars[root] = true
	}

	obj := gen.bufferedNode(object)
	gen.output.WriteString("({ AhoyView __v; ")
	if col, ok := gen.soaColumn(recvType); ok {
		// A column view borrows the column's data pointer. Subviews are not
		// synthesized here: calling .view on a view takes the isView path.
		gen.output.WriteString(col.ctype)
		gen.output.WriteString("* __src = ")
		gen.output.WriteString(obj)
		gen.output.WriteString("; int __lo = ")
		if lo != "" {
			gen.output.WriteString(lo)
		} else {
			gen.output.WriteString("0")
		}
		gen.output.WriteString("; int __hi = ")
		if hi != "" {
			gen.output.WriteString(hi)
		} else {
			gen.output.WriteString("__src == NULL ? 0 : __src->length")
		}
		gen.output.WriteString("; if (__src == NULL || __lo < 0 || __hi < __lo || __hi > __src->length) { ")
		gen.output.WriteString("fprintf(stderr, \"RUNTIME ERROR: View range out of bounds\\n\"); ahoy_fatal_exit_at(NULL, 0); } ")
		gen.output.WriteString("__v.arr = NULL; __v.data = (void*)__src->data; __v.kind = ")
		gen.output.WriteString(col.kind)
		gen.output.WriteString("; __v.start = __lo; __v.length = __hi - __lo; ")
	} else if isView {
		gen.output.WriteString("AhoyView __src = ")
		gen.output.WriteString(obj)
		gen.output.WriteString("; int __lo = ")
		if lo != "" {
			gen.output.WriteString(lo)
		} else {
			gen.output.WriteString("0")
		}
		gen.output.WriteString("; int __hi = ")
		if hi != "" {
			gen.output.WriteString(hi)
		} else {
			gen.output.WriteString("__src.length")
		}
		gen.output.WriteString("; if (__lo < 0 || __hi < __lo || __hi > __src.length) { ")
		gen.output.WriteString("fprintf(stderr, \"RUNTIME ERROR: View range out of bounds\\n\"); ahoy_fatal_exit_at(NULL, 0); } ")
		gen.output.WriteString("__v.arr = __src.arr; __v.data = __src.data; __v.kind = __src.kind; __v.start = __src.start + __lo; __v.length = __hi - __lo; ")
	} else {
		gen.output.WriteString("AhoyArray* __src = ")
		gen.output.WriteString(obj)
		gen.output.WriteString("; int __lo = ")
		if lo != "" {
			gen.output.WriteString(lo)
		} else {
			gen.output.WriteString("0")
		}
		gen.output.WriteString("; int __hi = ")
		if hi != "" {
			gen.output.WriteString(hi)
		} else {
			gen.output.WriteString("__src == NULL ? 0 : __src->length")
		}
		gen.output.WriteString("; if (__src == NULL || __lo < 0 || __hi < __lo || __hi > __src->length) { ")
		gen.output.WriteString("fprintf(stderr, \"RUNTIME ERROR: View range out of bounds\\n\"); ahoy_fatal_exit_at(NULL, 0); } ")
		gen.output.WriteString("__v.arr = __src; __v.data = NULL; __v.kind = AHOY_VIEW_ARRAY; __v.start = __lo; __v.length = __hi - __lo; ")
	}
	gen.output.WriteString("__v; })")
}

// generateViewRead emits a bounds-checked read from a non-owning AhoyView.
func (gen *CodeGenerator) generateViewRead(node *ahoy.ASTNode, objExpr, name, viewType string) {
	gen.arrayImpls = true
	elem := viewElemType(viewType)
	cElem := gen.mapType(elem)
	gen.output.WriteString("({ AhoyView __v = ")
	gen.output.WriteString(objExpr)
	gen.output.WriteString("; int __idx = ")
	if len(node.Children) > 0 {
		gen.generateNode(node.Children[0])
	} else {
		gen.output.WriteString("0")
	}
	if gen.enableBoundsChecking && !gen.skipBoundsCheck {
		gen.output.WriteString("; if (__idx < 0 || __idx >= __v.length) { ")
		gen.output.WriteString("fprintf(stderr, \"RUNTIME ERROR: View bounds violation\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  File: ")
		gen.output.WriteString(gen.sourceFilename)
		gen.output.WriteString("\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  Line: ")
		gen.output.WriteString(strconv.Itoa(node.Line))
		gen.output.WriteString("\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  View: ")
		gen.output.WriteString(name)
		gen.output.WriteString("\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  Index: %d\\n\", __idx); ")
		gen.output.WriteString("fprintf(stderr, \"  Valid range: 0 to %d\\n\", __v.length - 1); ")
		gen.output.WriteString("ahoy_fatal_exit_at(NULL, 0); } ")
	}
	gen.output.WriteString("; ")
	// Array slots are intptr_t; floats are heap doubles, strings are char*,
	// structs are heap pointers, and everything else is an integer. A flat
	// column view resolves the same element directly from data[].
	slot := "((intptr_t*)__v.arr->data)[__v.start + __idx]"
	switch {
	case cElem == "double" || cElem == "float":
		flatKind := "AHOY_VIEW_F64"
		flatCast := "double"
		if elem == "f32" {
			flatKind = "AHOY_VIEW_F32"
			flatCast = "float"
		}
		gen.output.WriteString("(__v.kind == " + flatKind + " ? (double)(((" + flatCast + "*)__v.data)[__v.start + __idx]) : (*(double*)(intptr_t)" + slot + "))")
	case cElem == "char*":
		gen.output.WriteString("(__v.kind == AHOY_VIEW_STR ? ((char**)__v.data)[__v.start + __idx] : (char*)(intptr_t)" + slot + ")")
	case cElem == "int":
		gen.output.WriteString("(__v.kind == AHOY_VIEW_I32 ? ((int32_t*)__v.data)[__v.start + __idx] : (int)(intptr_t)" + slot + ")")
	case cElem == "bool":
		gen.output.WriteString("(__v.kind == AHOY_VIEW_I32 ? (bool)(((int32_t*)__v.data)[__v.start + __idx] != 0) : (bool)(intptr_t)" + slot + ")")
	case cElem == "char":
		gen.output.WriteString("(__v.kind == AHOY_VIEW_I32 ? (char)((int32_t*)__v.data)[__v.start + __idx] : (char)(intptr_t)" + slot + ")")
	default:
		// Struct element: flat columns hold the value inline; arrays hold
		// a pointer to a heap copy.
		gen.output.WriteString("(__v.kind == AHOY_VIEW_STRUCT ? (((" + cElem + "*)__v.data)[__v.start + __idx]) : (*(" + cElem + "*)(intptr_t)" + slot + "))")
	}
	gen.output.WriteString("; })")
}

// generateViewWrite emits a bounds-checked store through an AhoyView.
func (gen *CodeGenerator) generateViewWrite(node *ahoy.ASTNode, name, viewType string) {
	if len(node.Children) < 2 {
		return
	}
	access := node.Children[0]
	valueNode := node.Children[1]
	var idx *ahoy.ASTNode
	if access != nil && len(access.Children) > 0 {
		idx = access.Children[0]
	}
	gen.generateViewWriteExpr(gen.nameExpr(name), name, viewType, idx, valueNode)
}

// generateViewWriteExpr is generateViewWrite with an explicit receiver
// expression, for chained stores through a struct field (h.v[i] = x).
func (gen *CodeGenerator) generateViewWriteExpr(objExpr, name, viewType string, idx, valueNode *ahoy.ASTNode) {
	gen.arrayImpls = true
	elem := viewElemType(viewType)
	cElem := gen.mapType(elem)
	gen.output.WriteString("({ AhoyView __v = ")
	gen.output.WriteString(objExpr)
	gen.output.WriteString("; int __idx = ")
	if idx != nil {
		gen.generateNode(idx)
	} else {
		gen.output.WriteString("0")
	}
	if gen.enableBoundsChecking && !gen.skipBoundsCheck {
		gen.output.WriteString("; if (__idx < 0 || __idx >= __v.length) { ")
		gen.output.WriteString("fprintf(stderr, \"RUNTIME ERROR: View bounds violation\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  Index: %d\\n\", __idx); ")
		gen.output.WriteString("fprintf(stderr, \"  Valid range: 0 to %d\\n\", __v.length - 1); ")
		gen.output.WriteString("ahoy_fatal_exit_at(NULL, 0); } ")
	}
	gen.output.WriteString("; ")
	flatKind := ""
	flatCast := ""
	switch {
	case cElem == "double" || cElem == "float":
		flatKind = "AHOY_VIEW_F64"
		flatCast = "double"
		if elem == "f32" {
			flatKind = "AHOY_VIEW_F32"
			flatCast = "float"
		}
	case cElem == "int" || cElem == "bool" || cElem == "char":
		flatKind = "AHOY_VIEW_I32"
		flatCast = "int32_t"
	case cElem == "char*":
		flatKind = "AHOY_VIEW_STR"
	case gen.structs[elem] != nil || gen.cTypeDefinitions[cElem]:
		flatKind = "AHOY_VIEW_STRUCT"
	}
	switch {
	case cElem == "double" || cElem == "float":
		gen.output.WriteString("if (__v.kind == " + flatKind + ") { ((" + flatCast + "*)__v.data)[__v.start + __idx] = (" + flatCast + ")(")
		gen.generateNode(valueNode)
		gen.output.WriteString("); } else { ((intptr_t*)__v.arr->data)[__v.start + __idx] = (intptr_t)({ double* __fp = malloc(sizeof(double)); *__fp = (double)(")
		gen.generateNode(valueNode)
		gen.output.WriteString("); __fp; }); }")
	case cElem == "char*":
		gen.output.WriteString("if (__v.kind == AHOY_VIEW_STR) { char** __d = (char**)__v.data; char* __ahoy_nv = strdup(")
		gen.generateNode(valueNode)
		gen.output.WriteString("); if (__d[__v.start + __idx]) free(__d[__v.start + __idx]); __d[__v.start + __idx] = __ahoy_nv; } else { ((intptr_t*)__v.arr->data)[__v.start + __idx] = (intptr_t)strdup(")
		gen.generateNode(valueNode)
		gen.output.WriteString("); }")
	case flatKind == "AHOY_VIEW_I32":
		gen.output.WriteString("if (__v.kind == AHOY_VIEW_I32) { ((int32_t*)__v.data)[__v.start + __idx] = (int32_t)(")
		if elem == "char" {
			gen.generateCharSlot(valueNode)
		} else {
			gen.generateNode(valueNode)
		}
		gen.output.WriteString("); } else { ((intptr_t*)__v.arr->data)[__v.start + __idx] = (intptr_t)(")
		if elem == "char" {
			gen.generateCharSlot(valueNode)
		} else {
			gen.generateNode(valueNode)
		}
		gen.output.WriteString("); }")
	case flatKind == "AHOY_VIEW_STRUCT":
		gen.output.WriteString("if (__v.kind == AHOY_VIEW_STRUCT) { ((" + cElem + "*)__v.data)[__v.start + __idx] = (")
		gen.generateNode(valueNode)
		gen.output.WriteString("); } else { ((intptr_t*)__v.arr->data)[__v.start + __idx] = (intptr_t)({ ")
		gen.output.WriteString(cElem)
		gen.output.WriteString("* __tmp = malloc(sizeof(")
		gen.output.WriteString(cElem)
		gen.output.WriteString(")); *__tmp = ")
		gen.generateNode(valueNode)
		gen.output.WriteString("; __tmp; }); }")
	default:
		gen.output.WriteString("((intptr_t*)__v.arr->data)[__v.start + __idx] = (intptr_t)(")
		gen.generateNode(valueNode)
		gen.output.WriteString(");")
	}
	gen.output.WriteString("; });\n")
}

func (gen *CodeGenerator) generateArrayAccess(node *ahoy.ASTNode) {
	// Check if this is a chained array access (2D array): grid[r][c]
	// In this case, Value is empty and Children[0] is the inner array access, Children[1] is the outer index
	if node.Value == "" && len(node.Children) == 2 {
		gen.generateChainedArrayAccess(node)
		return
	}

	arrayName := node.Value
	// Unified `[]`: a dict-typed base with `[]` is a dict access even if the
	// parser routed it as an array (unknown type at parse time). String keys
	// are always dicts. Delegate.
	if gen.isDictIndexAccess(node) {
		gen.generateDictAccess(&ahoy.ASTNode{Type: ahoy.NODE_DICT_ACCESS, Value: arrayName, Children: node.Children, Line: node.Line})
		return
	}
	objExpr := gen.nameExpr(arrayName)

	// Non-owning view read: v[i] indexes the root array at start+i.
	if vt, ok := gen.viewVarType(arrayName); ok {
		gen.generateViewRead(node, objExpr, arrayName, vt)
		return
	}

	// C-pointer indexing (Tier-3 Feature 3): `pp[i]` where pp is char** or
	// T* emits direct C `pp[i]`, not AhoyArray `->data`. This unblocks
	// FileList.paths-style char** fields and readdir/stat out-params.
	// Ahoy runtime pointers (AhoyArray*, HashMap*, buffers) keep their paths.
	if varType, exists := gen.variables[arrayName]; exists {
		if isCDirectIndexType(varType) {
			gen.output.WriteString(objExpr)
			gen.output.WriteString("[")
			gen.generateNode(node.Children[0])
			gen.output.WriteString("]")
			return
		}
	}
	if varType, exists := gen.functionVars[arrayName]; exists {
		if isCDirectIndexType(varType) {
			gen.output.WriteString(objExpr)
			gen.output.WriteString("[")
			gen.generateNode(node.Children[0])
			gen.output.WriteString("]")
			return
		}
	}

	// Check if the variable type is intptr_t, void*, generic, or any (might need casting to AhoyArray*)
	needsArrayCast := false
	if varType, exists := gen.variables[arrayName]; exists {
		if varType == "intptr_t" || varType == "void*" || varType == "generic" || varType == "any" {
			needsArrayCast = true
		}
	}
	if varType, exists := gen.functionVars[arrayName]; exists {
		if varType == "intptr_t" || varType == "void*" || varType == "generic" || varType == "any" {
			needsArrayCast = true
		}
	}

	// Flat buffer read: contiguous lanes, no boxing.
	if gen.isBufferVar(arrayName) {
		gen.generateBufferRead(node, objExpr, arrayName, gen.bufferElemOfVar(arrayName))
		return
	}

	// String index: s[i] is the i-th byte (a C char), bounds-checked
	// against strlen like an array read. Without this a string receiver
	// fell into the AhoyArray* path and failed to compile.
	if varType, exists := gen.variables[arrayName]; exists && isStringLikeType(varType) {
		gen.generateStringIndex(node, objExpr, arrayName)
		return
	}
	if varType, exists := gen.functionVars[arrayName]; exists && isStringLikeType(varType) {
		gen.generateStringIndex(node, objExpr, arrayName)
		return
	}

	// If bounds checking is enabled and not skipped (lvalue context handled separately)
	if gen.enableBoundsChecking && !gen.skipBoundsCheck {
		// For rvalue contexts, wrap in compound expression with bounds check
		gen.output.WriteString("({ ")
		gen.output.WriteString("int __idx = ")
		gen.generateNode(node.Children[0])
		gen.output.WriteString("; ")

		if needsArrayCast {
			gen.output.WriteString("AhoyArray* __arr = (AhoyArray*)")
			gen.output.WriteString(objExpr)
			gen.output.WriteString("; ")
		} else {
			gen.output.WriteString("AhoyArray* __arr = ")
			gen.output.WriteString(objExpr)
			gen.output.WriteString("; ")
		}

		gen.output.WriteString("if (__idx < 0 || __idx >= __arr->length) { ")
		gen.output.WriteString("fprintf(stderr, \"RUNTIME ERROR: Array bounds violation\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  File: ")
		gen.output.WriteString(gen.sourceFilename)
		gen.output.WriteString("\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  Line: ")
		gen.output.WriteString(strconv.Itoa(node.Line))
		gen.output.WriteString("\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  Array: ")
		gen.output.WriteString(arrayName)
		gen.output.WriteString("\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  Index: %d\\n\", __idx); ")
		gen.output.WriteString("fprintf(stderr, \"  Valid range: 0 to %d\\n\", __arr->length - 1); ")
		gen.output.WriteString("ahoy_fatal_exit_at(NULL, 0); ")
		gen.output.WriteString("} ")

		// Check if we know the element type
		if elemType, exists := gen.checkedArrayElem(arrayName, node); exists {
			cType := gen.mapType(elemType)
			if cType == "double" || cType == "float" {
				// A float element is a heap double: the runtime stores a pointer
				// (see print_array_helper), so reading has to dereference it.
				gen.output.WriteString("(*(double*)(intptr_t)__arr->data[__idx])")
			} else if cType != "int" {
				// Check if this is a C struct OR Ahoy struct type stored as pointer
				isCStruct := gen.cTypeDefinitions[cType] && !strings.HasSuffix(cType, "*") &&
					cType != "int" && cType != "double" && cType != "char*" && cType != "bool"
				isAhoyStruct := false
				if !isCStruct {
					if _, exists := gen.structs[elemType]; exists {
						isAhoyStruct = true
					} else if _, exists := gen.structs[cType]; exists {
						isAhoyStruct = true
					}
				}
				if isCStruct || isAhoyStruct {
					// Dereference the pointer to get the struct value
					gen.output.WriteString("(*(")
					gen.output.WriteString(cType)
					gen.output.WriteString("*)__arr->data[__idx])")
				} else {
					gen.output.WriteString("((")
					gen.output.WriteString(cType)
					gen.output.WriteString(")(intptr_t)__arr->data[__idx])")
				}
			} else {
				// For int, cast from void* through intptr_t
				gen.output.WriteString("((int)(intptr_t)__arr->data[__idx])")
			}
		} else {
			// Unknown type, assume int
			gen.output.WriteString("((int)(intptr_t)__arr->data[__idx])")
		}

		gen.output.WriteString("; })")
		return
	}

	// Check if we know the element type
	if elemType, exists := gen.checkedArrayElem(arrayName, node); exists {
		cType := gen.mapType(elemType)
		if cType == "double" || cType == "float" {
			// A float element is a heap double; dereference the pointer.
			if needsArrayCast {
				gen.output.WriteString("(*(double*)(intptr_t)((AhoyArray*)")
				gen.output.WriteString(objExpr)
				gen.output.WriteString(")->data[")
			} else {
				gen.output.WriteString("(*(double*)(intptr_t)")
				gen.output.WriteString(objExpr)
				gen.output.WriteString("->data[")
			}
			gen.generateNode(node.Children[0])
			gen.output.WriteString("])")
			return
		}
		// Cast to the appropriate type for non-int types (need intptr_t intermediate for pointer safety)
		if cType != "int" {
			// Check if this is a C struct OR Ahoy struct type stored as pointer
			isCStruct := gen.cTypeDefinitions[cType] && !strings.HasSuffix(cType, "*") &&
				cType != "int" && cType != "double" && cType != "char*" && cType != "bool"
			isAhoyStruct := false
			if !isCStruct {
				if _, exists := gen.structs[elemType]; exists {
					isAhoyStruct = true
				} else if _, exists := gen.structs[cType]; exists {
					isAhoyStruct = true
				}
			}
			if isCStruct || isAhoyStruct {
				// Dereference the pointer to get the struct value
				if needsArrayCast {
					gen.output.WriteString("(*(")
					gen.output.WriteString(cType)
					gen.output.WriteString("*)((AhoyArray*)")
					gen.output.WriteString(objExpr)
					gen.output.WriteString(")->data[")
				} else {
					gen.output.WriteString("(*(")
					gen.output.WriteString(cType)
					gen.output.WriteString("*)")
					gen.output.WriteString(objExpr)
					gen.output.WriteString("->data[")
				}
				gen.generateNode(node.Children[0])
				gen.output.WriteString("])")
			} else {
				if needsArrayCast {
					gen.output.WriteString("((")
					gen.output.WriteString(cType)
					gen.output.WriteString(")(intptr_t)((AhoyArray*)")
					gen.output.WriteString(objExpr)
					gen.output.WriteString(")->data[")
				} else {
					gen.output.WriteString("((")
					gen.output.WriteString(cType)
					gen.output.WriteString(")(intptr_t)")
					gen.output.WriteString(objExpr)
					gen.output.WriteString("->data[")
				}
				gen.generateNode(node.Children[0])
				gen.output.WriteString("])")
			}
			return
		}
	}

	// Default: no cast for int/intptr_t values to preserve lvalue for assignments
	if needsArrayCast {
		gen.output.WriteString("((AhoyArray*)")
		gen.output.WriteString(objExpr)
		gen.output.WriteString(")->data[")
	} else {
		gen.output.WriteString(objExpr)
		gen.output.WriteString("->data[")
	}
	gen.generateNode(node.Children[0])
	gen.output.WriteString("]")
}

// generateChainedArrayAccess handles 2D array access: grid[r][c]
// Children[0] = inner array access (grid[r]), Children[1] = outer index (c)
// generateSoaColumnRead emits a bounds-checked read from a flat SoA column.
func (gen *CodeGenerator) generateSoaColumnRead(node, inner, idx *ahoy.ASTNode, col soaColInfo) {
	gen.useSoa = true
	gen.output.WriteString("({ ")
	gen.output.WriteString(col.ctype)
	gen.output.WriteString("* __c = ")
	gen.generateNode(inner)
	gen.output.WriteString("; int __idx = ")
	gen.generateNode(idx)
	if gen.enableBoundsChecking && !gen.skipBoundsCheck && !gen.rangeProvesSoa(inner, idx) {
		gen.output.WriteString("; if (__c == NULL || __idx < 0 || __idx >= __c->length) { ")
		gen.output.WriteString("fprintf(stderr, \"RUNTIME ERROR: SoA column bounds violation\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  File: ")
		gen.output.WriteString(gen.sourceFilename)
		gen.output.WriteString("\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  Line: ")
		gen.output.WriteString(strconv.Itoa(node.Line))
		gen.output.WriteString("\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  Index: %d\\n\", __idx); ")
		gen.output.WriteString("ahoy_fatal_exit_at(NULL, 0); } ")
	}
	gen.output.WriteString("; ")
	switch col.ctype {
	case "AhoyColI32":
		if col.elem == "bool" {
			gen.output.WriteString("((bool)(__c->data[__idx] != 0))")
		} else if col.elem == "char" {
			gen.output.WriteString("((char)__c->data[__idx])")
		} else {
			gen.output.WriteString("((int)__c->data[__idx])")
		}
	default:
		// Strings (char*) and struct values both read straight from data[].
		gen.output.WriteString("__c->data[__idx]")
	}
	gen.output.WriteString("; })")
}

// generateSoaColumnWrite emits a bounds-checked store into a flat SoA column.
func (gen *CodeGenerator) generateSoaColumnWrite(node, inner, idx, value *ahoy.ASTNode, col soaColInfo) {
	gen.useSoa = true
	gen.output.WriteString("({ ")
	gen.output.WriteString(col.ctype)
	gen.output.WriteString("* __c = ")
	gen.generateNode(inner)
	gen.output.WriteString("; int __idx = ")
	gen.generateNode(idx)
	if gen.enableBoundsChecking && !gen.skipBoundsCheck && !gen.rangeProvesSoa(inner, idx) {
		gen.output.WriteString("; if (__c == NULL || __idx < 0 || __idx >= __c->length) { ")
		gen.output.WriteString("fprintf(stderr, \"RUNTIME ERROR: SoA column bounds violation\\n\"); ")
		gen.output.WriteString("fprintf(stderr, \"  Index: %d\\n\", __idx); ")
		gen.output.WriteString("ahoy_fatal_exit_at(NULL, 0); } ")
	}
	gen.output.WriteString("; ")
	switch col.ctype {
	case "AhoyColI32":
		gen.output.WriteString("__c->data[__idx] = (int32_t)(")
		if col.elem == "char" {
			gen.generateCharSlot(value)
		} else {
			gen.generateNode(value)
		}
		gen.output.WriteString(")")
	case "AhoyColF32":
		gen.output.WriteString("__c->data[__idx] = (float)(")
		gen.generateNode(value)
		gen.output.WriteString(")")
	case "AhoyColF64":
		gen.output.WriteString("__c->data[__idx] = (double)(")
		gen.generateNode(value)
		gen.output.WriteString(")")
	case "AhoyColStr":
		// Duplicate before releasing the old piece: `name[i] = name[i]`
		// must not read the string it just freed.
		gen.output.WriteString("{ char* __ahoy_nv = strdup(")
		gen.generateNode(value)
		gen.output.WriteString("); if (__c->data[__idx]) free(__c->data[__idx]); __c->data[__idx] = __ahoy_nv; }")
	default:
		gen.output.WriteString("__c->data[__idx] = (")
		gen.generateNode(value)
		gen.output.WriteString(")")
	}
	gen.output.WriteString("; });\n")
}

func (gen *CodeGenerator) generateChainedArrayAccess(node *ahoy.ASTNode) {
	innerAccess := node.Children[0]
	outerIndex := node.Children[1]

	// Member-base index (a.models[i]): the inner access is a member
	// expression, not another index. Type the elements off the member
	// (mirrors the typed path in generateArrayAccess; no bounds check,
	// same as 2D chained access).
	if innerAccess.Type == ahoy.NODE_MEMBER_ACCESS {
		arrayType := gen.inferType(innerAccess)
		// View field: h.v[i] reads the root array through the field's
		// window. The member expression is evaluated once into the view.
		if strings.HasPrefix(arrayType, "view[") {
			synthetic := &ahoy.ASTNode{
				Type:     ahoy.NODE_ARRAY_ACCESS,
				Children: []*ahoy.ASTNode{outerIndex},
				Line:     node.Line,
			}
			gen.generateViewRead(synthetic, gen.bufferedNode(innerAccess), "field", arrayType)
			return
		}
		if col, ok := gen.soaColumn(arrayType); ok {
			gen.generateSoaColumnRead(node, innerAccess, outerIndex, col)
			return
		}
		// Raw C-pointer field (char** paths, DIR*, struct dirent*): direct
		// `field[i]`, not AhoyArray `->data`. This is the FileList.paths
		// gap: "indexing a member of a C struct is not supported".
		if isCDirectIndexType(arrayType) {
			gen.generateNode(innerAccess)
			gen.output.WriteString("[")
			gen.generateNode(outerIndex)
			gen.output.WriteString("]")
			return
		}
		if arrayType == "buffer[f32]" || strings.HasPrefix(arrayType, "buffer[") {
			// Buffer field index: bounds-checked lane load (unless -fast).
			elemB := bufferElemOf(arrayType)
			cStructB := bufferCStruct(elemB)
			if gen.enableBoundsChecking && !gen.skipBoundsCheck {
				gen.output.WriteString("({ int __idx = ")
				gen.generateNode(outerIndex)
				gen.output.WriteString("; ")
				gen.output.WriteString(cStructB)
				gen.output.WriteString("* __b = ")
				gen.generateNode(innerAccess)
				gen.output.WriteString("; if (__idx < 0 || __idx >= __b->length) { ")
				gen.output.WriteString("fprintf(stderr, \"RUNTIME ERROR: Buffer bounds violation\\n\"); ")
				gen.output.WriteString("fprintf(stderr, \"  Index: %d\\n\", __idx); ")
				gen.output.WriteString("fprintf(stderr, \"  Valid range: 0 to %d\\n\", __b->length - 1); ")
				gen.output.WriteString("ahoy_fatal_exit_at(NULL, 0); } ")
				gen.output.WriteString("__b->data[__idx]; })")
				return
			}
			gen.output.WriteString("(")
			gen.generateNode(innerAccess)
			gen.output.WriteString(")->data[")
			gen.generateNode(outerIndex)
			gen.output.WriteString("]")
			return
		}
		elemType := arrayType
		if strings.HasPrefix(arrayType, "array[") && strings.HasSuffix(arrayType, "]") {
			elemType = strings.TrimSuffix(strings.TrimPrefix(arrayType, "array["), "]")
		}
		cType := gen.mapType(elemType)
		if cType == "double" || cType == "float" {
			gen.output.WriteString("(*(double*)(intptr_t)((AhoyArray*)")
			gen.generateNode(innerAccess)
			gen.output.WriteString(")->data[")
			gen.generateNode(outerIndex)
			gen.output.WriteString("])")
			return
		}
		isCStruct := gen.cTypeDefinitions[cType] && !strings.HasSuffix(cType, "*") &&
			cType != "int" && cType != "double" && cType != "char*" && cType != "bool"
		isAhoyStruct := false
		if !isCStruct {
			if _, exists := gen.structs[elemType]; exists {
				isAhoyStruct = true
			} else if _, exists := gen.structs[cType]; exists {
				isAhoyStruct = true
			}
		}
		if isCStruct || isAhoyStruct {
			gen.output.WriteString("(*(")
			gen.output.WriteString(cType)
			gen.output.WriteString("*)(intptr_t)((AhoyArray*)")
			gen.generateNode(innerAccess)
			gen.output.WriteString(")->data[")
			gen.generateNode(outerIndex)
			gen.output.WriteString("])")
			return
		}
		gen.output.WriteString("((AhoyArray*)")
		gen.generateNode(innerAccess)
		gen.output.WriteString(")->data[")
		gen.generateNode(outerIndex)
		gen.output.WriteString("]")
		return
	}

	// The inner access gives us an AhoyArray*, then we access its element
	// Cast result to AhoyArray* and access
	gen.output.WriteString("((AhoyArray*)")
	gen.generateNode(innerAccess)
	gen.output.WriteString(")->data[")
	gen.generateNode(outerIndex)
	gen.output.WriteString("]")
}

// generateChainedArrayAssignment handles 2D array assignment: grid[r][c]: value
func (gen *CodeGenerator) generateChainedArrayAssignment(node *ahoy.ASTNode) {
	accessNode := node.Children[0]
	valueNode := node.Children[1]

	// For chained access, Children[0] is the inner array access, Children[1] is the outer index
	innerAccess := accessNode.Children[0]
	outerIndex := accessNode.Children[1]

	// Buffer field store (h.b[i] = v): bounds-checked lane store
	// (unless -fast), same shape as generateBufferWrite.
	if innerAccess.Type == ahoy.NODE_MEMBER_ACCESS {
		if t := gen.inferType(innerAccess); strings.HasPrefix(t, "view[") {
			gen.generateViewWriteExpr(gen.bufferedNode(innerAccess), "field", t, outerIndex, valueNode)
			return
		} else if col, ok := gen.soaColumn(t); ok {
			gen.generateSoaColumnWrite(node, innerAccess, outerIndex, valueNode, col)
			return
		}
		if t := gen.inferType(innerAccess); t == "buffer[f32]" || strings.HasPrefix(t, "buffer[") {
			elemS := bufferElemOf(t)
			if gen.enableBoundsChecking {
				gen.output.WriteString("{ int __idx = ")
				gen.generateNode(outerIndex)
				gen.output.WriteString("; ")
				gen.output.WriteString(bufferCStruct(elemS))
				gen.output.WriteString("* __b = ")
				gen.generateNode(innerAccess)
				gen.output.WriteString("; if (__idx < 0 || __idx >= __b->length) { ")
				gen.output.WriteString("fprintf(stderr, \"RUNTIME ERROR: Buffer bounds violation\\n\"); ")
				gen.output.WriteString("fprintf(stderr, \"  Index: %d\\n\", __idx); ")
				gen.output.WriteString("fprintf(stderr, \"  Valid range: 0 to %d\\n\", __b->length - 1); ")
				gen.output.WriteString("ahoy_fatal_exit_at(NULL, 0); } ")
				gen.output.WriteString("__b->data[__idx] = (")
				gen.output.WriteString(bufferCarith(elemS))
				gen.output.WriteString(")(")
				gen.generateNode(valueNode)
				gen.output.WriteString("); }\n")
				return
			}
			gen.output.WriteString("(")
			gen.generateNode(innerAccess)
			gen.output.WriteString(")->data[")
			gen.generateNode(outerIndex)
			gen.output.WriteString("] = (")
			gen.output.WriteString(bufferCarith(elemS))
			gen.output.WriteString(")(")
			gen.generateNode(valueNode)
			gen.output.WriteString(");\n")
			return
		}
	}

	// Struct and float values need heap allocation: the array stores
	// intptr_t slots holding pointers for these types. A plain
	// (void*)(intptr_t)value cast miscompiles aggregates ("aggregate value
	// used where an integer was expected" / TCC "invalid aggregate type
	// for register load") e.g. `imap.actions[idx] = a` where a is a struct.
	valType := gen.inferType(valueNode)
	if valType == "float" || valType == "double" {
		gen.output.WriteString("((AhoyArray*)")
		gen.generateNode(innerAccess)
		gen.output.WriteString(")->data[")
		gen.generateNode(outerIndex)
		gen.output.WriteString("] = (intptr_t)({ double* __fp = malloc(sizeof(double)); *__fp = ")
		gen.generateNode(valueNode)
		gen.output.WriteString("; __fp; });\n")
		return
	}
	{
		argType := valType
		needsHeapAlloc := false
		structType := ""
		if valueNode.Type == ahoy.NODE_OBJECT_LITERAL && valueNode.Value != "" {
			needsHeapAlloc = true
			structType = gen.mapType(valueNode.Value)
		} else if _, isStruct := gen.structs[argType]; isStruct {
			needsHeapAlloc = true
			structType = gen.mapType(argType)
		} else {
			cType := gen.mapType(argType)
			isCStruct := gen.cTypeDefinitions[cType] && !strings.HasSuffix(cType, "*") &&
				cType != "int" && cType != "float" && cType != "double" &&
				cType != "char" && cType != "bool" && cType != "void" &&
				cType != "char*" && cType != "intptr_t"
			if isCStruct {
				needsHeapAlloc = true
				structType = cType
			}
		}
		if needsHeapAlloc {
			gen.output.WriteString("((AhoyArray*)")
			gen.generateNode(innerAccess)
			gen.output.WriteString(")->data[")
			gen.generateNode(outerIndex)
			gen.output.WriteString("] = (intptr_t)({ ")
			gen.output.WriteString(structType)
			gen.output.WriteString("* __tmp = malloc(sizeof(")
			gen.output.WriteString(structType)
			gen.output.WriteString(")); *__tmp = ")
			savedOwned := gen.ownPushedStructLiteralFields(valueNode)
			gen.generateNode(valueNode)
			gen.pendingOwnedLiteralFields = savedOwned
			gen.output.WriteString("; __tmp; });\n")
			return
		}
	}

	// Generate: ((AhoyArray*)(inner_access))->data[outer_index] = value
	gen.output.WriteString("((AhoyArray*)")
	gen.generateNode(innerAccess)
	gen.output.WriteString(")->data[")
	gen.generateNode(outerIndex)
	gen.output.WriteString("] = (void*)(intptr_t)")
	gen.generateNode(valueNode)
	gen.output.WriteString(";\n")
}

// dictValueType returns the value type of a typed dict variable
// (`dict<string,string>` -> "string"), or "" when the dict is untyped and
// the runtime entry tag is the only thing that knows.
func (gen *CodeGenerator) dictValueType(dictName string) string {
	if dictName == "" {
		return ""
	}
	var dictVarType string
	if varType, exists := gen.variables[dictName]; exists {
		dictVarType = varType
	} else if varType, exists := gen.functionVars[dictName]; exists {
		dictVarType = varType
	}
	if !strings.HasPrefix(dictVarType, "dict<") && !strings.HasPrefix(dictVarType, "dict[") {
		return ""
	}
	startIdx := strings.IndexAny(dictVarType, "<[")
	endIdx := strings.LastIndexAny(dictVarType, ">]")
	if startIdx < 0 || endIdx <= startIdx {
		return ""
	}
	parts := strings.Split(dictVarType[startIdx+1:endIdx], ",")
	if len(parts) != 2 {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

// isDictVarName reports whether a variable is dict-typed (typed or untyped).
// Used for unified `[]` routing when the parser saw an array shape in codegen
// mode (no lint types).
func (gen *CodeGenerator) isDictVarName(name string) bool {
	if vt, ok := gen.variables[name]; ok {
		if vt == "dict" || vt == "HashMap*" || vt == "generic" || vt == "any" {
			return true
		}
		if strings.HasPrefix(vt, "dict<") || strings.HasPrefix(vt, "dict[") {
			return true
		}
	}
	if vt, ok := gen.functionVars[name]; ok {
		if vt == "dict" || vt == "HashMap*" || vt == "generic" || vt == "any" {
			// `generic`/`any` params could be arrays too; only treat as dict
			// when the index is string-like (checked by the caller via
			// isDictIndexAccess). Here we are conservative: generic alone
			// is not enough to claim dict.
			if vt == "generic" || vt == "any" {
				return false
			}
			return true
		}
		if strings.HasPrefix(vt, "dict<") || strings.HasPrefix(vt, "dict[") {
			return true
		}
	}
	return false
}

// isDictIndexAccess reports whether node is a dict read written with `[]`
// but parsed as an array access (codegen mode has no lint types). String
// keys are always dicts; otherwise the base must be dict-typed.
func (gen *CodeGenerator) isDictIndexAccess(node *ahoy.ASTNode) bool {
	if node == nil || node.Type != ahoy.NODE_ARRAY_ACCESS || node.Value == "" {
		return false
	}
	if len(node.Children) == 0 {
		return false
	}
	if node.Children[0].Type == ahoy.NODE_STRING {
		return true
	}
	return gen.isDictVarName(node.Value)
}

func (gen *CodeGenerator) generateDictAccess(node *ahoy.ASTNode) {
	// The value type of a typed dict decides how the entry is read. A string
	// entry is a `char*` that has to be fetched as a pointer: the old path
	// squeezed every entry through `hashMapGetDouble`, which turned a
	// string into a double and left the caller to cast it back to a
	// pointer - invalid C, and a lossy trip through a double besides.
	dictName := node.Value
	dictExpr := gen.nameExpr(dictName)
	dictType := ""

	// Check variable type
	if varType, exists := gen.variables[dictName]; exists {
		dictType = varType
	} else if varType, exists := gen.functionVars[dictName]; exists {
		dictType = varType
	}

	valueType := gen.dictValueType(dictName)
	if valueType != "" && gen.getAhoyTypeEnum(valueType) == "AHOY_TYPE_STRUCT" {
		// Struct values are boxed on put: fetch the pointer and dereference
		// the copy. Casting the intptr_t straight to a struct is invalid C.
		gen.output.WriteString("(*(")
		gen.output.WriteString(gen.mapType(valueType))
		gen.output.WriteString("*)hashMapGetTyped(")
		if dictType == "generic" || dictType == "any" {
			gen.output.WriteString("(HashMap*)")
			gen.output.WriteString(dictExpr)
			gen.output.WriteString(", ")
		} else {
			gen.output.WriteString(dictExpr)
			gen.output.WriteString(", ")
		}
		gen.generateNode(node.Children[0])
		gen.output.WriteString("))")
		return
	}

	if valueType != "" && valueType != "float" && valueType != "double" {
		// A typed entry: fetch the stored value and cast it to the declared
		// type. `hashMapGetTyped` returns the value as it was stored.
		gen.output.WriteString("(")
		gen.output.WriteString(gen.mapType(valueType))
		gen.output.WriteString(")hashMapGetTyped(")
		if dictType == "generic" || dictType == "any" {
			gen.output.WriteString("(HashMap*)")
			gen.output.WriteString(dictExpr)
			gen.output.WriteString(", ")
		} else {
			gen.output.WriteString(dictExpr)
			gen.output.WriteString(", ")
		}
		gen.generateNode(node.Children[0])
		gen.output.WriteString(")")
		return
	}

	// Use hashMapGetDouble which converts values to double (works for all numeric types)
	// If generic/any, cast to HashMap*
	if dictType == "generic" || dictType == "any" {
		gen.output.WriteString("hashMapGetDouble((HashMap*)")
		gen.output.WriteString(dictExpr)
		gen.output.WriteString(", ")
	} else {
		gen.output.WriteString("hashMapGetDouble(")
		gen.output.WriteString(dictExpr)
		gen.output.WriteString(", ")
	}

	gen.generateNode(node.Children[0])
	gen.output.WriteString(")")
}

// generateDictPutTyped emits a hashMapPutTyped call for one key/value pair.
// The runtime tags every entry with its value type, and readers (format_dict_value,
// hashMapGetDouble) believe that tag, so an int stored through the untyped
// hashMapPut was read back as a char* and crashed. Floats are heap-allocated
// because the runtime keeps AHOY_TYPE_FLOAT values as double* (see hashMapGetTyped).
// dictExpr is emitted verbatim, so a caller that needs a cast must include it.
func (gen *CodeGenerator) generateDictPutTyped(dictExpr string, keyNode, valueNode *ahoy.ASTNode) {
	valueType := gen.inferType(valueNode)
	ahoyTypeEnum := gen.getAhoyTypeEnum(valueType)
	// String values are heap copies the map owns (hashMapPutOwned frees the
	// previous value on overwrite, freeHashMap at teardown). Everything
	// else is stored by reference and must outlive the dict, so its source
	// is escape-marked. Duplicating strings means their source keeps its
	// own scope cleanup — marking it escaping here leaked every temp.
	copyString := gen.slotStoreNeedsDup(valueNode) || isStringLikeType(valueType)
	if !copyString {
		gen.markEscapingVariables(valueNode)
		gen.markStoredVariables(valueNode)
		gen.markValueDeps(valueNode)
	}

	gen.output.WriteString("hashMapPutOwned(")
	gen.output.WriteString(dictExpr)
	gen.output.WriteString(", ")
	gen.generateNode(keyNode)
	gen.output.WriteString(", ")

	if valueType == "float" || valueType == "double" {
		floatVar := fmt.Sprintf("__float_ptr_%d", gen.varCounter)
		gen.varCounter++
		gen.output.WriteString("(void*)({ double* ")
		gen.output.WriteString(floatVar)
		gen.output.WriteString(" = malloc(sizeof(double)); *")
		gen.output.WriteString(floatVar)
		gen.output.WriteString(" = ")
		gen.generateNode(valueNode)
		gen.output.WriteString("; ")
		gen.output.WriteString(floatVar)
		gen.output.WriteString("; })")
	} else if ahoyTypeEnum == "AHOY_TYPE_STRUCT" {
		cType := gen.mapType(valueType)
		structVar := fmt.Sprintf("__struct_ptr_%d", gen.varCounter)
		gen.varCounter++
		gen.output.WriteString("(void*)({ ")
		gen.output.WriteString(cType)
		gen.output.WriteString("* ")
		gen.output.WriteString(structVar)
		gen.output.WriteString(" = malloc(sizeof(")
		gen.output.WriteString(cType)
		gen.output.WriteString(")); *")
		gen.output.WriteString(structVar)
		gen.output.WriteString(" = ")
		gen.generateNode(valueNode)
		gen.output.WriteString("; ")
		gen.output.WriteString(structVar)
		gen.output.WriteString("; })")
	} else if copyString {
		gen.output.WriteString("(void*)(intptr_t)")
		gen.emitStringCopy(valueNode)
	} else {
		gen.output.WriteString("(void*)(intptr_t)")
		gen.generateNode(valueNode)
	}

	gen.output.WriteString(", ")
	gen.output.WriteString(ahoyTypeEnum)
	gen.output.WriteString(");\n")
}

func (gen *CodeGenerator) generateDictLiteral(node *ahoy.ASTNode) {
	defer func() { gen.inRetainingLiteral = false }()
	gen.inRetainingLiteral = true
	dictName := fmt.Sprintf("dict_%d", gen.varCounter)
	gen.varCounter++

	gen.output.WriteString("({ HashMap* ")
	gen.output.WriteString(dictName)
	gen.output.WriteString(" = createHashMap(16); ")

	// Add key-value pairs
	for i := 0; i < len(node.Children); i += 2 {
		key := node.Children[i]
		value := node.Children[i+1]

		// Determine value type. Structs (including every sum payload) are
		// stored as a heap copy, like array elements: a C struct cannot be
		// squeezed through intptr_t.
		valueType := gen.inferType(value)
		ahoyTypeEnum := gen.getAhoyTypeEnum(valueType)

		gen.output.WriteString("hashMapPutOwned(")
		gen.output.WriteString(dictName)
		gen.output.WriteString(", ")

		// If key is an identifier, convert to string literal
		if key.Type == ahoy.NODE_IDENTIFIER {
			gen.output.WriteString("\"")
			gen.output.WriteString(key.Value)
			gen.output.WriteString("\"")
		} else {
			gen.generateNode(key)
		}

		// For floats, allocate heap memory to store the value properly
		if valueType == "float" {
			floatVar := fmt.Sprintf("__float_ptr_%d", gen.varCounter)
			gen.varCounter++
			gen.output.WriteString(", (void*)({ double* ")
			gen.output.WriteString(floatVar)
			gen.output.WriteString(" = malloc(sizeof(double)); *")
			gen.output.WriteString(floatVar)
			gen.output.WriteString(" = ")
			gen.generateNode(value)
			gen.output.WriteString("; ")
			gen.output.WriteString(floatVar)
			gen.output.WriteString("; }), ")
			gen.output.WriteString(ahoyTypeEnum)
			gen.output.WriteString("); ")
		} else if ahoyTypeEnum == "AHOY_TYPE_STRUCT" {
			// The map owns the boxed copy; freeHashMap keeps the entry
			// pointer-free like array elements, so string payloads stay
			// borrowed from the value that was stored.
			gen.markEscapingVariables(value)
			cType := gen.mapType(valueType)
			structVar := fmt.Sprintf("__struct_ptr_%d", gen.varCounter)
			gen.varCounter++
			gen.output.WriteString(", (void*)({ ")
			gen.output.WriteString(cType)
			gen.output.WriteString("* ")
			gen.output.WriteString(structVar)
			gen.output.WriteString(" = malloc(sizeof(")
			gen.output.WriteString(cType)
			gen.output.WriteString(")); *")
			gen.output.WriteString(structVar)
			gen.output.WriteString(" = ")
			gen.generateNode(value)
			gen.output.WriteString("; ")
			gen.output.WriteString(structVar)
			gen.output.WriteString("; }), ")
			gen.output.WriteString(ahoyTypeEnum)
			gen.output.WriteString("); ")
		} else {
			gen.output.WriteString(", (void*)(intptr_t)")
			if isStringLikeType(valueType) {
				gen.emitStringCopy(value)
			} else {
				gen.generateNode(value)
			}
			gen.output.WriteString(", ")
			gen.output.WriteString(ahoyTypeEnum)
			gen.output.WriteString("); ")
		}
	}

	gen.output.WriteString(dictName)
	gen.output.WriteString("; })")
}

func (gen *CodeGenerator) mapType(langType string) string {
	// Phase 3: `own T` is T for codegen (ownership is checker-only).
	if len(langType) > 4 && langType[:4] == "own " {
		return gen.mapType(langType[4:])
	}
	// Function values are {code pointer, environment} pairs
	if ahoy.IsFunctionType(langType) {
		return "AhoyFn"
	}

	// A C callback typedef (typedef void (*LogCallback)(int)) is its own type
	if _, ok := gen.cFuncPtrTypedefs[langType]; ok {
		return langType
	}

	// Check for typed collections first
	if strings.HasPrefix(langType, "array[") {
		return "AhoyArray*"
	}
	if strings.HasPrefix(langType, "view[") {
		return "AhoyView"
	}
	if elem, ok := soaColElem(langType); ok {
		switch elem {
		case "f64", "float":
			return "AhoyColF64*"
		case "f32":
			return "AhoyColF32*"
		case "int", "i32", "u32", "bool", "char":
			return "AhoyColI32*"
		case "string":
			return "AhoyColStr*"
		}
		return "AhoyCol_" + cIdent(elem) + "*"
	}
	if strings.HasPrefix(langType, "buffer[") {
		if langType == "buffer[int]" {
			return "AhoyBufferI32*"
		}
		return "AhoyBufferF32*"
	}
	if strings.HasPrefix(langType, "dict[") || strings.HasPrefix(langType, "dict<") {
		return "HashMap*"
	}

	// Handle nested type names (e.g., Card.Assassin -> Card_Assassin, particle.wind_particle -> Particle_Wind_particle)
	if strings.Contains(langType, ".") {
		return toCStructName(langType)
	}

	// Distinct newtypes share their base's C layout: resolve and map on.
	if base, ok := gen.distinctTypes[langType]; ok {
		return gen.mapType(base)
	}

	// Handle known types first before pointer logic
	switch langType {
	case "generic", "any":
		return "intptr_t"
	case "int":
		return "int"
	case "float":
		return "double"
	case "f32":
		return "float"
	case "i8":
		return "int8_t"
	case "u8":
		return "uint8_t"
	case "i16":
		return "int16_t"
	case "u16":
		return "uint16_t"
	case "i32":
		return "int32_t"
	case "u32":
		return "uint32_t"
	case "i64":
		return "int64_t"
	case "u64":
		return "uint64_t"
	case "string", "error", "char*", "char *", "const char*", "const char *":
		return "char*"
	case "char":
		return "char"
	case "bool":
		return "bool"
	case "dict":
		return "HashMap*"
	case "array":
		return "AhoyArray*"
	case "AhoyJSON*", "json":
		return "AhoyJSON*"
	case "void":
		return "void"
	case "pool":
		return "AhoyPool*"
	case "job":
		return "AhoyJob*"
	}

	// Check for pointer types (e.g., "int*") but not already mapped types like "char*"
	if strings.HasSuffix(langType, "*") {
		baseType := strings.TrimSuffix(langType, "*")
		// Recursively map the base type
		mappedBase := gen.mapType(baseType)
		return mappedBase + "*"
	}

	// Check if it's an Ahoy struct type (user-defined)
	if _, exists := gen.structs[langType]; exists {
		return capitalizeFirst(langType)
	}

	// Check if exact match exists in C types (case-sensitive)
	if gen.cTypeDefinitions[langType] {
		// Plain `struct NAME` (no typedef): C needs the `struct` prefix
		// (`struct dirent`, `struct stat`). Typedefs (`FileList`, `DIR`)
		// and Ahoy structs use the bare name.
		if _, isTypedef := gen.cTypedefs[langType]; !isTypedef {
			if _, isStruct := gen.cStructFields[langType]; isStruct {
				return "struct " + langType
			}
		}
		return langType
	}

	// Check if any C type matches case-insensitively for backward compatibility.
	// Sorted so the match is deterministic when several types collide.
	lowerLangType := strings.ToLower(langType)
	cTypes := make([]string, 0, len(gen.cTypeDefinitions))
	for cType := range gen.cTypeDefinitions {
		cTypes = append(cTypes, cType)
	}
	sort.Strings(cTypes)
	for _, cType := range cTypes {
		if strings.ToLower(cType) == lowerLangType {
			// Return the properly-cased version from the type definitions
			return cType
		}
	}

	return "int"
}

func (gen *CodeGenerator) inferType(node *ahoy.ASTNode) string {
	switch node.Type {
	case ahoy.NODE_SPAWN:
		// As a declaration value (`r: ahoy f(...)`) the spawn carries the
		// callee's single return type; as a statement it is ignored.
		if rets := gen.functionReturnTypes[node.Value]; len(rets) == 1 {
			return rets[0]
		}
		return "void"
	case ahoy.NODE_IS_LIST:
		return "bool"
	case ahoy.NODE_TYPE_PROPERTY:
		return "string" // .type property returns a string
	case ahoy.NODE_NUMBER:
		if strings.Contains(node.Value, ".") {
			return "float"
		}
		return "int"
	case ahoy.NODE_STRING, ahoy.NODE_RAW_STRING:
		return "string"
	case ahoy.NODE_F_STRING:
		return "string"
	case ahoy.NODE_STRING_SLICE:
		return "string"
	case ahoy.NODE_BOOLEAN:
		return "bool"
	case ahoy.NODE_NULL_LITERAL:
		return "null"
	case ahoy.NODE_DICT_LITERAL:
		return "dict"
	case ahoy.NODE_ARRAY_LITERAL:
		// Try to infer element type from array literal contents
		if len(node.Children) > 0 {
			// Get the type of the first element
			firstElemType := gen.inferType(node.Children[0])
			if firstElemType != "unknown" {
				return "array[" + firstElemType + "]"
			}
		}
		// Fallback: untyped arrays are just "array"
		return "array"
	case ahoy.NODE_OBJECT_LITERAL:
		// Check if it's a typed object literal
		if node.Value != "" {
			return node.Value
		}
		return "struct"
	case ahoy.NODE_CALL:
		// Reflection builtins fold to literals; give them their real type so
		// a folded string is not printed through %d.
		if rt := ahoy.ReflectionReturnType(node.Value); rt != "" {
			return rt
		}
		// Infer return type of function calls
		if td, ok := gen.cFuncPtrTypedefVar(node.Value); ok {
			return td.ReturnType
		}
		// A distinct conversion yields the distinct type.
		if _, ok := gen.distinctTypes[node.Value]; ok {
			return node.Value
		}
		if node.Value == "jobs" {
			return "pool"
		}
		if node.Value == "ahoy_wait" {
			return "void"
		}
		if node.Value == "ahoy_task_count" {
			return "int"
		}
		if node.Value == "ahoy_tasks" {
			return "string"
		}
		if node.Value == "sprintf" {
			return "string"
		}
		if node.Value == "format" {
			return "string"
		}
		// grow|buf, n| keeps the source buffer's element type.
		if node.Value == "grow" && len(node.Children) > 0 {
			if at := gen.inferType(node.Children[0]); strings.HasPrefix(at, "buffer[") {
				return at
			}
			return "buffer[f32]"
		}
		// buffer constructors carry their lane in the spelling.
		if node.Value == "buffer" {
			return "buffer[f32]"
		}
		if node.Value == "buffer_int" {
			return "buffer[int]"
		}
		if node.Value == "format" || node.Value == "from_code" {
			return "string"
		}
		// Verified-load serialization: image is array[int] bytes,
		// rebuilt value is buffer[f32], verdict is bool.
		if node.Value == "to_bytes" {
			return "array"
		}
		if node.Value == "from_bytes" {
			return "buffer[f32]"
		}
		if node.Value == "from_bytes_int" {
			return "buffer[int]"
		}
		if node.Value == "from_bytes_ok" {
			return "bool"
		}
		// Filesystem/path/clock/process stdlib builtins.
		if node.Value == "path_join" || node.Value == "path_parent" ||
			node.Value == "path_name" || node.Value == "fs_read_text" ||
			node.Value == "clock_string" || node.Value == "cwd" ||
			node.Value == "exe_dir" {
			return "string"
		}
		if node.Value == "path_ends_with" || node.Value == "fs_exists" ||
			node.Value == "fs_is_dir" || node.Value == "fs_mkdir" ||
			node.Value == "fs_mkdirp" || node.Value == "fs_write" ||
			node.Value == "fs_remove" || node.Value == "fs_copy" ||
			node.Value == "fs_rename" || node.Value == "pid_alive" ||
			node.Value == "proc_kill" || node.Value == "open_folder" {
			return "bool"
		}
		if node.Value == "fs_list" {
			return "array[string]"
		}
		if node.Value == "fs_read_bytes" || node.Value == "string_to_bytes" {
			return "array[int]"
		}
		if node.Value == "bytes_to_string" {
			return "string"
		}
		if node.Value == "sb_new" || node.Value == "sb_length" {
			return "int"
		}
		if node.Value == "sb_text" || node.Value == "exec_capture" || node.Value == "shell_quote" || node.Value == "ptr_str_at" || node.Value == "env_get" {
			return "string"
		}
		if node.Value == "ptr_f32_at" {
			return "float"
		}
		if node.Value == "ptr_u8_at" || node.Value == "ptr_i32_at" {
			return "int"
		}
		if node.Value == "sb_save" || node.Value == "fs_write_bytes" {
			return "bool"
		}
		if node.Value == "fs_mtime" || node.Value == "spawn_detached" {
			return "int"
		}
		if node.Value == "errno" {
			return "int"
		}
		if node.Value == "errno_str" || node.Value == "time_format" {
			return "string"
		}
		if node.Value == "clock_ms" {
			return "float"
		}
		if node.Value == "time_now" {
			return "float"
		}
		// A struct allocator: ahoy_alloc_NodeVis() -> NodeVis*
		if structName := ahoy.AllocStructName(node.Value); structName != "" {
			if _, ok := gen.structs[structName]; ok {
				return structName + "*"
			}
		}
		// Type casts
		if node.Value == "int" {
			return "int"
		}
		if node.Value == "float" {
			return "float"
		}
		if node.Value == "char" {
			return "char"
		}
		if node.Value == "string" {
			return "string"
		}
		// Identifier-spelled casts (f32, i64, u32, ...) yield their own type.
		if ahoy.IsCastTypeName(node.Value) {
			return node.Value
		}
		// Check if it's a C function and we know its return type
		if returnType, exists := gen.cFunctionReturnTypes[node.Value]; exists {
			return returnType
		}
		// Check if we know the function's return type (user-defined functions)
		if returnTypes, exists := gen.functionReturnTypes[node.Value]; exists && len(returnTypes) > 0 {
			// For single return, return that type
			// For multiple returns, this will be used in tuple assignment context
			return returnTypes[0]
		}
		// Stdlib builtins declare their return types in the registry.
		// Without this every builtin fell through to int, silently
		// truncating floats (x: sin|1.57| read back 0).
		if rt := stdlibReturnType(node.Value); rt != "" {
			return rt
		}
		return "int"
	case ahoy.NODE_METHOD_CALL:
		// A namespaced stdlib call has the return type of its canonical func.
		// math.* keeps its namespace; ungrouped built-ins use std.*.
		if len(node.Children) > 0 {
			if nsPath := ahoy.StdlibNamespaceFromNode(node.Children[0]); nsPath != "" {
				if canonical, ok := ahoy.StdlibNamespaceFunction(nsPath, node.Value); ok {
					if canonical == "jobs" {
						return "pool"
					}
					if rt := stdlibReturnType(canonical); rt != "" {
						return rt
					}
				}
			}
		}
		// Compile-time reflection through the `reflect` namespace folds to a
		// literal; give it the literal's type so format selection is correct.
		if len(node.Children) > 0 && node.Children[0].Type == ahoy.NODE_IDENTIFIER &&
			node.Children[0].Value == "reflect" {
			if rt := ahoy.ReflectionReturnType(node.Value); rt != "" {
				return rt
			}
		}
		// Job pool methods
		if node.Value == "submit" && len(node.Children) > 0 &&
			gen.inferType(node.Children[0]) == "pool" {
			return "job"
		}
		if node.Value == "parloop_retry" && len(node.Children) > 0 &&
			gen.inferType(node.Children[0]) == "pool" {
			return "bool"
		}
		if node.Value == "drain" && len(node.Children) > 0 &&
			gen.inferType(node.Children[0]) == "pool" {
			return "int"
		}
		if (node.Value == "result" || node.Value == "done") && len(node.Children) > 0 &&
			gen.inferType(node.Children[0]) == "job" {
			if node.Value == "done" {
				return "int"
			}
			if t, ok := gen.jobResultTypes[node.Children[0].Value]; ok && t != "" {
				return t
			}
			return "intptr_t"
		}
		if node.Value == "wait" && len(node.Children) > 1 && len(node.Children[1].Children) > 0 {
			if t, ok := gen.jobResultTypes[node.Children[1].Children[0].Value]; ok && t != "" {
				return t
			}
			return "intptr_t"
		}
		// Contract.from(v) returns the contract table type.
		if len(node.Children) > 0 && node.Children[0].Type == ahoy.NODE_IDENTIFIER &&
			gen.contracts[node.Children[0].Value] != nil && node.Value == "from" {
			return node.Children[0].Value
		}
		// struct:soa collection API: Type.new() returns Type, and the
		// column methods have fixed scalar types.
		if len(node.Children) > 0 && node.Children[0].Type == ahoy.NODE_IDENTIFIER &&
			gen.soaStructs[node.Children[0].Value] && node.Value == "new" {
			return node.Children[0].Value
		}
		if len(node.Children) > 0 {
			recvType := gen.inferType(node.Children[0])
			if gen.soaStructs[recvType] {
				switch node.Value {
				case "length", "len":
					return "int"
				case "push", "clear", "destroy":
					return "void"
				}
			}
			if col, ok := gen.soaColumn(recvType); ok {
				switch node.Value {
				case "length", "len":
					return "int"
				case "push", "clear":
					return "void"
				case "view":
					return "view[" + col.elem + "]"
				}
			}
			// Non-owning views: xs.view(lo, hi) keeps the element type;
			// .length()/.len() on a view answers int.
		}
		if len(node.Children) > 0 {
			recvType := gen.inferType(node.Children[0])
			if node.Value == "view" {
				if strings.HasPrefix(recvType, "view[") {
					return recvType
				}
				if strings.HasPrefix(recvType, "array[") && strings.HasSuffix(recvType, "]") {
					return "view[" + strings.TrimSuffix(strings.TrimPrefix(recvType, "array["), "]") + "]"
				}
				if recvType == "array" {
					return "view[int]"
				}
			}
			if node.Value == "length" || node.Value == "len" {
				if strings.HasPrefix(recvType, "view[") {
					return "int"
				}
			}
		}

		// A callback-table field (r.draw_sprite|...|) returns the field's own
		// return type.
		if len(node.Children) > 0 && node.Children[0].Type == ahoy.NODE_IDENTIFIER {
			objType := strings.TrimPrefix(gen.inferType(node.Children[0]), "struct:")
			if info := gen.structs[objType]; info != nil {
				for _, f := range info.Fields {
					ft := f.AhoyType
					if ft == "" {
						ft = f.Type
					}
					if f.Name == node.Value && ahoy.IsFunctionType(ft) {
						if _, ret, ok := ahoy.ParseFunctionType(ft); ok {
							return ret
						}
					}
				}
			}
		}

		// User-defined methods: the result type is the method's declared
		// return type. This mirrors the generateMethodCall dispatch order
		// (callback fields first, then the method table).
		if len(node.Children) > 1 {
			if mangled, _, ok := gen.resolveUserMethod(node); ok {
				if types, exists := gen.functionReturnTypes[mangled]; exists && len(types) > 0 {
					return types[0]
				}
				// Associated function on a type name: inferType(receiver)
				// is "int" because the receiver is a type, not a variable.
				// Resolve the method table by the type spelling instead.
				recvKey := ahoy.NormalizeReceiverType(gen.inferType(node.Children[0]))
				if node.Children[0].Type == ahoy.NODE_IDENTIFIER {
					name := node.Children[0].Value
					if _, isStruct := gen.structs[name]; isStruct {
						recvKey = ahoy.NormalizeReceiverType(name)
					} else if _, isEnum := gen.enums[name]; isEnum {
						recvKey = ahoy.NormalizeReceiverType(name)
					}
				}
				if e, ok2 := gen.methodTable[recvKey][node.Value]; ok2 && e.Sig != nil && len(e.Sig.ReturnTypes) > 0 {
					return e.Sig.ReturnTypes[0]
				}
			}
		}

		// Check if this is a namespaced C function call
		if len(node.Children) > 0 && node.Children[0].Type == ahoy.NODE_IDENTIFIER {
			namespace := node.Children[0].Value
			methodName := node.Value
			if returnTypeMap, exists := gen.cNamespaceReturnTypes[namespace]; exists {
				if returnType, found := returnTypeMap[methodName]; found {
					return returnType
				}
			}
		}

		// Check the object type to determine if it's a dict or array method
		objectType := ""
		if len(node.Children) > 0 {
			objectType = gen.inferType(node.Children[0])
		}

		// dump_struct returns string
		if node.Value == "dump_struct" {
			return "string"
		}

		// String methods that return string (dupe is receiver-sensitive:
		// string.dupe() -> string, array.dupe() -> array handled below).
		if node.Value == "upper" || node.Value == "lower" ||
			node.Value == "replace" || node.Value == "camel_case" ||
			node.Value == "snake_case" || node.Value == "pascal_case" ||
			node.Value == "kebab_case" || node.Value == "strip" ||
			node.Value == "lpad" || node.Value == "rpad" ||
			node.Value == "dup" || node.Value == "prefix" ||
			node.Value == "byte_slice" || node.Value == "insert_at" ||
			node.Value == "delete_range" ||
			node.Value == "pad" || node.Value == "get_file" {
			return "string"
		}
		// dupe is generic: string.dupe() -> string, array.dupe() -> array.
		if node.Value == "dupe" {
			if isArrayLikeType(objectType) {
				return "array"
			}
			return "string"
		}
		// String methods that return int
		if node.Value == "length" || node.Value == "count" ||
			node.Value == "byte_at" || node.Value == "byte_len" ||
			node.Value == "utf8_len" {
			return "int"
		}
		// String methods that return bool
		if node.Value == "contains" || node.Value == "match" {
			return "bool"
		}
		// String method split always yields strings.
		if node.Value == "split" {
			return "array[string]"
		}

		// Dictionary-specific methods
		if objectType == "dict" {
			if node.Value == "size" {
				return "int"
			}
			if node.Value == "has" || node.Value == "has_all" {
				return "bool"
			}
			if node.Value == "keys" || node.Value == "values" {
				return "array"
			}
			if node.Value == "sort" || node.Value == "stable_sort" || node.Value == "merge" {
				return "dict"
			}
		}

		// Array methods that return arrays
		if node.Value == "map" || node.Value == "filter" ||
			node.Value == "sort" || node.Value == "sort_strings" || node.Value == "reverse" ||
			node.Value == "shuffle" || node.Value == "push" ||
			node.Value == "fill" || node.Value == "remove" {
			return "array"
		}
		// Array methods that return int
		if node.Value == "total" || node.Value == "pop" ||
			node.Value == "pick" || node.Value == "has" ||
			node.Value == "count_if" || node.Value == "find_index" {
			return "int"
		}
		// The predicate builtins that answer with a yes or a no
		if node.Value == "any" || node.Value == "all" {
			return "bool"
		}
		return "int"
	case ahoy.NODE_UNARY_OP:
		// Handle unary operators
		if node.Value == "&" {
			// Address-of operator - return pointer to operand type
			operandType := gen.inferType(node.Children[0])
			return operandType + "*"
		}
		if node.Value == "^" || node.Value == "*" {
			// Pointer dereference - return type pointed to
			operandType := gen.inferType(node.Children[0])
			// Remove trailing * if present
			if strings.HasSuffix(operandType, "*") {
				return strings.TrimSuffix(operandType, "*")
			}
			return "int" // fallback
		}
		// Other unary operators preserve type
		return gen.inferType(node.Children[0])
	case ahoy.NODE_BINARY_OP:
		// Simple inference - could be more sophisticated
		leftType := gen.inferType(node.Children[0])
		rightType := gen.inferType(node.Children[1])
		if node.Value == "+" && isStringTypeName(leftType) && isStringTypeName(rightType) {
			return "string"
		}
		// string + char (either order) concatenates, like string + string.
		if node.Value == "+" && ((isStringTypeName(leftType) && rightType == "char") ||
			(isStringTypeName(rightType) && leftType == "char")) {
			return "string"
		}
		// Either spelling of float promotes (member access can yield
		// "double" for the same Ahoy float, depending on inference order).
		if leftType == "float" || leftType == "double" || rightType == "float" || rightType == "double" {
			return "float"
		}
		// Power always yields float: codegen emits C pow(), which returns
		// double. Inferring int here miscompiled every consumer that trusts
		// the type (print used %d on a double and showed garbage).
		if node.Value == "pow" || node.Value == "**" {
			return "float"
		}
		return "int"
	case ahoy.NODE_TERNARY:
		// Ternary returns the type of its branches (assume both branches have same type)
		trueType := gen.inferType(node.Children[1])
		falseType := gen.inferType(node.Children[2])
		// If types differ, try to find common type
		if trueType == "float" || falseType == "float" {
			return "float"
		}
		if trueType == "string" || falseType == "string" {
			return "string"
		}
		return trueType
	case ahoy.NODE_SWITCH_STATEMENT:
		// Infer type from first case body
		if len(node.Children) > 1 {
			firstCase := node.Children[1]
			if firstCase.Type == ahoy.NODE_SWITCH_CASE && len(firstCase.Children) > 1 {
				caseBody := firstCase.Children[1]
				return gen.inferSwitchCaseType(caseBody)
			}
		}
		return "int"
	case ahoy.NODE_IDENTIFIER:
		// Check if this is a JSON variable
		if gen.jsonVariables[node.Value] {
			return "AhoyJSON*"
		}
		// Check if this is a constant
		if constType, exists := gen.constants[node.Value]; exists {
			return constType
		}
		// Parameters of the function being generated come first: a parameter
		// shadows any same-named variable elsewhere in the program, and the flat
		// variable map is filled from every function's body, so a local `n` in
		// one script used to decide the type of `n` in another function (a Node
		// parameter read as int, and pushing it into an array emitted a struct
		// cast that C rejected).
		if varType, exists := gen.functionVars[node.Value]; exists {
			// Normalize dict types
			if strings.HasPrefix(varType, "dict<") || strings.HasPrefix(varType, "dict[") {
				return "dict"
			}
			// Return full array type including element type
			return varType
		}
		if varType, exists := gen.variables[node.Value]; exists {
			// Normalize dict types
			if strings.HasPrefix(varType, "dict<") || strings.HasPrefix(varType, "dict[") {
				return "dict"
			}
			// Return full array type including element type for proper iteration
			// DON'T normalize array[ElementType] to just "array"
			return varType
		}
		// Check if this variable is sourced from a dict access
		if dictName, exists := gen.dictSourcedVars[node.Value]; exists {
			// It's sourced from a dict, so we need to check the dict access type
			// For now, return int as a safe default for dict values
			// In the future, we could track the value types more precisely
			_ = dictName // avoid unused variable error
			return "int"
		}
		// Fallback: return int as default (could be untyped identifier)
		return "int"
	case ahoy.NODE_ARRAY_ACCESS:
		// Get the array variable name and look up its element type
		arrayName := node.Value

		// Handle nested array access (e.g., grid[row][col])
		// If arrayName is empty, this is accessing the result of another expression
		if arrayName == "" && len(node.Children) > 0 {
			// The first child is the array being accessed (could be another array access)
			arrayExpr := node.Children[0]
			// Infer the type of the array expression
			arrayType := gen.inferType(arrayExpr)

			// If it's an array type, extract the element type
			if strings.HasPrefix(arrayType, "array[") {
				elemType := strings.TrimSuffix(strings.TrimPrefix(arrayType, "array["), "]")
				return elemType
			}
			if col, ok := gen.soaColumn(arrayType); ok {
				return col.elem
			}
			// Flat buffer reads widen to their lane: float, or int.
			if strings.HasPrefix(arrayType, "buffer[") {
				if bufferElemOf(arrayType) == "int" {
					return "int"
				}
				return "float"
			}
			// Raw C-pointer indexing (Tier-3 Feature 3): `fl.paths[i]`
			// strips one star. `char**` -> `char*`, `int*` -> `int`.
			// Fixed C arrays (`char[256]`) strip the size: `char`.
			if isCDirectIndexType(arrayType) {
				if idx := strings.Index(arrayType, "["); idx != -1 {
					return strings.TrimSpace(arrayType[:idx])
				}
				return strings.TrimSuffix(arrayType, "*")
			}
			// Check if the inner array is a 2D array - return its element type
			if arrayExpr.Type == ahoy.NODE_ARRAY_ACCESS && arrayExpr.Value != "" {
				if elemType, exists := gen.array2DElementTypes[arrayExpr.Value]; exists {
					return elemType
				}
			}
			// Otherwise return the type as-is (might be a struct or other type)
			return arrayType
		}

		// Check if this is a 2D array - return array[elementType] for first dimension access
		if inner2DType, exists := gen.array2DElementTypes[arrayName]; exists {
			return "array[" + inner2DType + "]"
		}

		if elemType, exists := gen.checkedArrayElem(arrayName, node); exists {
			return elemType
		}
		// Check if the array itself is a generic parameter
		arrayType := ""
		if varType, exists := gen.variables[arrayName]; exists {
			arrayType = varType
		} else if varType, exists := gen.functionVars[arrayName]; exists {
			arrayType = varType
		}

		// Check if the variable has an array type annotation
		if strings.HasPrefix(arrayType, "array[") {
			elemType := strings.TrimSuffix(strings.TrimPrefix(arrayType, "array["), "]")
			return elemType
		}

		// A view element has the view's element type.
		if strings.HasPrefix(arrayType, "view[") && strings.HasSuffix(arrayType, "]") {
			return strings.TrimSuffix(strings.TrimPrefix(arrayType, "view["), "]")
		}

		// Flat buffer reads widen to their lane: float, or int.
		if strings.HasPrefix(arrayType, "buffer[") {
			if bufferElemOf(arrayType) == "int" {
				return "int"
			}
			return "float"
		}

		// String indexing reads a byte: s[i] is a char.
		if isStringLikeType(arrayType) {
			return "char"
		}

		// Raw C-pointer indexing (Tier-3 Feature 3): `pp[i]` strips one star.
		// Fixed C arrays (`char[256]`) strip the size.
		if isCDirectIndexType(arrayType) {
			if idx := strings.Index(arrayType, "["); idx != -1 {
				return strings.TrimSpace(arrayType[:idx])
			}
			return strings.TrimSuffix(arrayType, "*")
		}

		// If array is generic/any, elements are also generic/any (intptr_t)
		if arrayType == "generic" || arrayType == "any" {
			return "any"
		}
		// Default to int if we don't know the element type
		return "int"
	case ahoy.NODE_DICT_ACCESS:
		// A typed dict knows its value type: `d<"k">` on a
		// `dict<string,string>` is a string, not a number. An untyped dict
		// does not, and the runtime entry tag decides (the reader below
		// asks for it).
		if vt := gen.dictValueType(node.Value); vt != "" {
			return vt
		}
		// Dictionary values - use hashMapGetDouble which handles type conversion
		return "float"
	case ahoy.NODE_OBJECT_ACCESS:
		// Object property access with angle brackets - look up struct field type
		if len(node.Children) > 0 {
			objectName := node.Value
			propertyName := node.Children[0].Value // String literal with property name

			// Get the type of the object variable
			objectType := ""
			if varType, exists := gen.variables[objectName]; exists {
				objectType = varType
			} else if varType, exists := gen.functionVars[objectName]; exists {
				objectType = varType
			}

			// Look up the struct definition
			if structInfo, exists := gen.structs[objectType]; exists {
				// Find the field type
				for _, field := range structInfo.Fields {
					if field.Name == propertyName {
						return field.Type
					}
				}
			}
		}
		return "char*"
	case ahoy.NODE_MEMBER_ACCESS:
		// Member access (dot notation) - look up struct field type
		if len(node.Children) > 0 {
			objectNode := node.Children[0]
			memberName := node.Value

			// Check if this is enum member access
			if objectNode.Type == ahoy.NODE_IDENTIFIER {
				enumMemberKey := fmt.Sprintf("%s.%s", objectNode.Value, memberName)
				if memberType, exists := gen.enumMemberTypes[enumMemberKey]; exists {
					return memberType
				}
			}

			// Get the type of the object
			objectType := gen.inferType(objectNode)

			// If object is JSON, member access returns AhoyJSON*
			if objectType == "AhoyJSON*" {
				return "AhoyJSON*"
			}

			// Strip pointer suffix for struct lookup
			lookupType := strings.TrimSuffix(objectType, "*")

			// Resolve typedef aliases (e.g., RenderTexture2D -> RenderTexture)
			if baseType, exists := gen.cTypedefs[lookupType]; exists {
				lookupType = baseType
			}

			// Look up the Ahoy struct definition
			if structInfo, exists := gen.structs[lookupType]; exists {
				// Find the field type. Prefer the stable Ahoy-level type:
				// field.Type is overwritten with the C type when the struct
				// is emitted, so inferences after emission would otherwise
				// see "double" where earlier ones saw "float".
				for _, field := range structInfo.Fields {
					if field.Name == memberName {
						if field.AhoyType != "" {
							return field.AhoyType
						}
						return field.Type
					}
				}
			}

			// Look up C struct fields
			if fields, exists := gen.cStructFields[lookupType]; exists {
				if fieldType, found := fields[memberName]; found {
					// Fixed C arrays decay to pointers: `char[256]` (d_name)
					// reads as a string.
					if idx := strings.Index(fieldType, "["); idx != -1 {
						base := strings.TrimSpace(fieldType[:idx])
						if base == "char" {
							return "string"
						}
						return base
					}
					return fieldType
				}
			}

			// Check if the object is a local variable and try to infer its actual struct type
			if objectNode.Type == ahoy.NODE_IDENTIFIER {
				varName := objectNode.Value
				var varType string
				if vt, exists := gen.functionVars[varName]; exists {
					varType = vt
				} else if vt, exists := gen.variables[varName]; exists {
					varType = vt
				}

				// If we found a type, look up the struct for it
				if varType != "" {
					lookupType = strings.TrimSuffix(varType, "*")
					lookupType = strings.TrimPrefix(lookupType, "struct:")

					// Try Ahoy structs again
					if structInfo, exists := gen.structs[lookupType]; exists {
						for _, field := range structInfo.Fields {
							if field.Name == memberName {
								if field.AhoyType != "" {
									return field.AhoyType
								}
								return field.Type
							}
						}
					}

					// Try C structs again
					if fields, exists := gen.cStructFields[lookupType]; exists {
						if fieldType, found := fields[memberName]; found {
							if idx := strings.Index(fieldType, "["); idx != -1 {
								base := strings.TrimSpace(fieldType[:idx])
								if base == "char" {
									return "string"
								}
								return base
							}
							return fieldType
						}
					}
				}
			}

			// Built-in collection property: every array, dict and string has a
			// length. Without this the fallback below tags it as a string, and
			// print|arr.length| formats the int with %s.
			if memberName == "length" {
				return "int"
			}
		}
		return "char*"
	case ahoy.NODE_LAMBDA:
		// Infer fn|params|->ret so lambdas work without explicit fn annotation.
		paramCount := 0
		for _, ch := range node.Value {
			if ch >= '0' && ch <= '9' {
				paramCount = paramCount*10 + int(ch-'0')
			}
		}
		if paramCount > len(node.Children) {
			paramCount = len(node.Children)
		}
		var params []string
		for i := 0; i < paramCount && i < len(node.Children); i++ {
			pt := node.Children[i].DataType
			if pt == "" {
				pt = "int"
			}
			params = append(params, pt)
		}
		ret := "int"
		if paramCount < len(node.Children) {
			if rt := gen.inferType(node.Children[paramCount]); rt != "" && rt != "unknown" {
				ret = rt
			}
		}
		return ahoy.FormatFunctionType(params, ret)
	default:
		return "int"
	}
}

// inferReturnTypes finds return statements in a function body and infers their types
// It takes the full function node to have access to parameter information
func (gen *CodeGenerator) inferReturnTypes(funcNode *ahoy.ASTNode) []string {
	if funcNode == nil || len(funcNode.Children) < 2 {
		return []string{}
	}

	// Get parameters and body
	params := funcNode.Children[0]
	body := funcNode.Children[1]

	// Temporarily set up functionVars with parameter types for inference
	savedFunctionVars := gen.functionVars
	gen.functionVars = make(map[string]string)
	gen.dictSourcedVars = make(map[string]string)
	gen.dictSourcedKeys = make(map[string]string)
	gen.dictLoopValueExpr = make(map[string]string)
	gen.nestedScopeVars = make(map[string]bool)
	gen.varDeclIndent = make(map[string]int)
	for _, param := range params.Children {
		if param.DataType != "" {
			gen.functionVars[param.Value] = param.DataType
		} else {
			// Parameters without explicit type are any (generic) (will be inferred at call site)
			gen.functionVars[param.Value] = "any"
		}
	}

	// Scan function body for variable declarations to track their types
	gen.scanVariableDeclarations(body)

	// Find the first return statement
	returnStmt := gen.findReturnStatement(body)

	if returnStmt == nil {
		// Restore functionVars
		gen.functionVars = savedFunctionVars
		return []string{}
	}

	// Infer types from each returned expression
	types := []string{}
	for _, child := range returnStmt.Children {
		inferredType := gen.inferType(child)
		types = append(types, inferredType)
	}

	// Restore functionVars
	gen.functionVars = savedFunctionVars

	return types
}

// scanVariableDeclarations scans a node tree and tracks variable declarations in functionVars
func (gen *CodeGenerator) scanVariableDeclarations(node *ahoy.ASTNode) {
	if node == nil {
		return
	}

	// Check if this is a variable declaration (assignment with no prior declaration)
	if node.Type == ahoy.NODE_VARIABLE_DECLARATION || node.Type == ahoy.NODE_ASSIGNMENT {
		varName := node.Value
		if len(node.Children) > 0 {
			valueNode := node.Children[0]
			// Infer the type from the assigned value
			varType := gen.inferType(valueNode)
			gen.functionVars[varName] = varType
		}
	}

	// Handle tuple assignments - e.g., new_dict,new_dict2: test_dictionary||
	if node.Type == ahoy.NODE_TUPLE_ASSIGNMENT && len(node.Children) >= 2 {
		leftSide := node.Children[0]
		rightSide := node.Children[1]

		// Check if right side is a function call
		if len(rightSide.Children) == 1 && rightSide.Children[0].Type == ahoy.NODE_CALL {
			callNode := rightSide.Children[0]
			funcName := callNode.Value

			// Look up function return types
			if returnTypes, exists := gen.functionReturnTypes[funcName]; exists {
				// Assign each variable its corresponding return type
				for i, leftChild := range leftSide.Children {
					if leftChild.Type == ahoy.NODE_IDENTIFIER && i < len(returnTypes) {
						varName := leftChild.Value
						varType := returnTypes[i]
						gen.functionVars[varName] = varType
					}
				}
			}
		}
	}

	// Recursively scan children
	for _, child := range node.Children {
		gen.scanVariableDeclarations(child)
	}
}

// findReturnStatement recursively finds the first return statement in a node tree
func (gen *CodeGenerator) findReturnStatement(node *ahoy.ASTNode) *ahoy.ASTNode {
	if node == nil {
		return nil
	}

	if node.Type == ahoy.NODE_RETURN_STATEMENT {
		return node
	}

	// Recursively search children
	for _, child := range node.Children {
		if result := gen.findReturnStatement(child); result != nil {
			return result
		}
	}

	return nil
}

// inferSwitchCaseType infers the type of a switch case body
func (gen *CodeGenerator) inferSwitchCaseType(body *ahoy.ASTNode) string {
	if body == nil {
		return "int"
	}

	// If it's a block, infer from last statement
	if body.Type == ahoy.NODE_BLOCK && len(body.Children) > 0 {
		return gen.inferType(body.Children[len(body.Children)-1])
	}

	return gen.inferType(body)
}

// isEnumType checks if a name is an enum type
func (gen *CodeGenerator) isEnumType(name string) bool {
	_, exists := gen.enums[name]
	return exists
}

// reorderRaylibIncludes ensures raylib.h comes before raymath.h and raygui.h to avoid duplicate type definitions
// raylib.h defines RL_VECTOR2_TYPE, RL_VECTOR3_TYPE, etc. which raymath.h checks
// raygui.h also depends on raylib.h being included first
func (gen *CodeGenerator) reorderRaylibIncludes() {
	var raylibIdx, raymathIdx, rayguiIdx int = -1, -1, -1

	// Find indices of raylib.h, raymath.h, and raygui.h
	for i, include := range gen.orderedIncludes {
		if strings.Contains(include, "raylib.h") {
			raylibIdx = i
		}
		if strings.Contains(include, "raymath.h") {
			raymathIdx = i
		}
		if strings.Contains(include, "raygui.h") {
			rayguiIdx = i
		}
	}

	// If raylib.h exists, ensure it comes before raymath.h and raygui.h
	if raylibIdx != -1 {
		// If raymath comes before raylib, swap them
		if raymathIdx != -1 && raymathIdx < raylibIdx {
			gen.orderedIncludes[raylibIdx], gen.orderedIncludes[raymathIdx] =
				gen.orderedIncludes[raymathIdx], gen.orderedIncludes[raylibIdx]
			// Update raylibIdx after swap
			raylibIdx, raymathIdx = raymathIdx, raylibIdx
		}

		// If raygui comes before raylib, swap them
		if rayguiIdx != -1 && rayguiIdx < raylibIdx {
			gen.orderedIncludes[raylibIdx], gen.orderedIncludes[rayguiIdx] =
				gen.orderedIncludes[rayguiIdx], gen.orderedIncludes[raylibIdx]
		}
	}
}

// relativizeCIncludes rewrites absolute quoted #include paths in generated C
// to paths relative to the generated file's directory, so the artifact
// compiles anywhere the project tree lives instead of only on the machine
// that ran the compiler. Non-absolute includes pass through untouched, and
// unresolvable paths keep their absolute form rather than breaking the build.
func relativizeCIncludes(cCode, outputFile string) string {
	outDir, err := filepath.Abs(filepath.Dir(outputFile))
	if err != nil {
		return cCode
	}
	lines := strings.Split(cCode, "\n")
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		const prefix = "#include \""
		if !strings.HasPrefix(t, prefix) || !strings.HasSuffix(t, "\"") {
			continue
		}
		p := t[len(prefix) : len(t)-1]
		if !filepath.IsAbs(p) {
			continue
		}
		rel, err := filepath.Rel(outDir, p)
		if err != nil || rel == "" {
			continue
		}
		lines[i] = "#include \"" + filepath.ToSlash(rel) + "\""
	}
	return strings.Join(lines, "\n")
}

// isConstantOrEnum checks if a name is a constant (Ahoy constant, C #define, or enum value)
func (gen *CodeGenerator) isConstantOrEnum(name string) bool {
	// Check if it's an Ahoy constant
	if _, exists := gen.constants[name]; exists {
		return true
	}
	// Check if it's an enum type name
	if _, exists := gen.enums[name]; exists {
		return true
	}
	// Check if it looks like an enum member (uppercase with underscores - likely C define or enum)
	if isScreamingSnakeCase(name) {
		return true
	}
	return false
}

func (gen *CodeGenerator) nodeToString(node *ahoy.ASTNode) string {
	oldOutput := gen.output
	gen.output = &strings.Builder{}
	gen.generateNodeInternal(node, false)
	result := gen.output.String()
	gen.output = oldOutput
	return result
}

func (gen *CodeGenerator) generateFString(node *ahoy.ASTNode) {
	// Pre-parsed interpolation groups take the expression path; anything
	// else keeps the legacy textual handling below.
	if len(node.Children) > 0 {
		gen.generateFStringFromChildren(node)
		return
	}
	// Parse f-string and extract variables
	// Example: "hello{i}" -> format string "hello%d" and variables [i]
	fstring := node.Value
	var formatStr strings.Builder
	var vars []string
	var formatSpecs []string
	// dictExprs[i] is a ready-made C expression for argument i, used when the
	// value comes from an untyped dict and must be formatted at run time.
	var dictExprs []string

	i := 0
	for i < len(fstring) {
		if fstring[i] == '{' {
			// Find closing brace - need to handle nested braces for dict access
			j := i + 1
			braceDepth := 1
			for j < len(fstring) && braceDepth > 0 {
				if fstring[j] == '{' {
					braceDepth++
				} else if fstring[j] == '}' {
					braceDepth--
				}
				if braceDepth > 0 {
					j++
				}
			}
			if j < len(fstring) {
				// Extract variable name/expression
				varName := fstring[i+1 : j]
				vars = append(vars, varName)

				// Determine format specifier based on variable type
				// For now, use %d for numbers, %s for strings
				// We'll need to look up the variable type
				varType := "int"
				// Check for simple variable name (no braces/dots)
				simpleVarName := varName
				if idx := strings.IndexAny(varName, ".{<"); idx != -1 {
					simpleVarName = varName[:idx]
				}
				if knownType, exists := gen.variables[simpleVarName]; exists {
					varType = knownType
				} else if knownType, exists := gen.functionVars[simpleVarName]; exists {
					// Parameters and function locals live in functionVars. Locals also
					// get picked up by the scanVariableTypes pre-pass, but parameters
					// are not declarations and are only visible here.
					varType = knownType
				}

				// A member access ({node.texture}) must use the field's type, not the
				// object's: the object type falls through to %d, so a string field
				// was printed as a pointer.
				if dot := strings.Index(varName, "."); dot > 0 {
					fieldPart := varName[dot+1:]
					if !strings.ContainsAny(fieldPart, ".<{[") {
						objType := normalizeCollectionType(varType)
						objType = strings.TrimPrefix(objType, "struct:")
						if info := gen.structs[objType]; info != nil {
							for _, f := range info.Fields {
								if f.Name == fieldPart && f.Type != "" {
									varType = f.Type
									break
								}
							}
						}
					}
				}

				// dict<string,int> / dict[string,int] are all printed via the dict helper
				varType = normalizeCollectionType(varType)

				// A value read from an untyped dict is formatted through the helper that
				// switches on the entry's runtime type, exactly as a dict access is.
				dictExpr := ""
				if expr, isDictLoopValue := gen.dictLoopValueExpr[simpleVarName]; isDictLoopValue {
					dictExpr = expr
					formatSpecs = append(formatSpecs, "%s")
					dictExprs = append(dictExprs, dictExpr)
					formatStr.WriteString("%s")
					i = j + 1
					continue
				}
				dictExprs = append(dictExprs, "")

				formatSpec := "%d"
				if spec, _ := fixedWidthSpec(varType); spec != "" {
					formatSpec = spec
				} else if varType == "string" || varType == "char*" || varType == "intptr_t" ||
					varType == "dict" || varType == "HashMap*" {
					formatSpec = "%s"
				} else if varType == "float" || varType == "double" {
					formatSpec = "%f"
				} else if varType == "char" {
					formatSpec = "%c"
				}

				formatSpecs = append(formatSpecs, formatSpec)
				formatStr.WriteString(formatSpec)
				i = j + 1
			} else {
				if fstring[i] == '%' {
					formatStr.WriteString("%%")
				} else {
					formatStr.WriteByte(fstring[i])
				}
				i++
			}
		} else {
			if fstring[i] == '%' {
				formatStr.WriteString("%%")
			} else {
				formatStr.WriteByte(fstring[i])
			}
			i++
		}
	}

	// Generate sprintf call or simple string if no variables
	if len(vars) == 0 {
		gen.output.WriteString("\"")
		gen.output.WriteString(formatStr.String())
		gen.output.WriteString("\"")
	} else {
		// Sized-helper emission (same contract as the pre-parsed path
		// above): the old `static char[256]` + sprintf truncated long
		// strings, aliased the buffer across evaluations of the same call
		// site, and raced across threads. The vsnprintf-sized arena/owned
		// helpers have none of those hazards. The helper is chosen by
		// lifetime context, mirroring generateFStringFromChildren.
		helper := "ahoy_arena_sprintf"
		if fstringLegacy || gen.inReturnExpr || gen.inRetainingLiteral || gen.inForeignCall || gen.returnTypeCanHoldString() {
			helper = "ahoy_owned_sprintf"
		}
		gen.output.WriteString(helper)
		gen.output.WriteString("(")
		if helper == "ahoy_arena_sprintf" {
			gen.output.WriteString("__ahoy_frame_arena, ")
		}
		gen.output.WriteString("\"")
		gen.output.WriteString(formatStr.String())
		gen.output.WriteString("\"")

		for idx, v := range vars {
			gen.output.WriteString(", ")

			// A dict value is formatted by its runtime type.
			if idx < len(dictExprs) && dictExprs[idx] != "" {
				gen.output.WriteString(dictExprs[idx])
				continue
			}

			// Get the format spec for this variable
			formatSpec := "%d"
			if idx < len(formatSpecs) {
				formatSpec = formatSpecs[idx]
			}

			// Determine cast type if needed
			castType := printfCastForSpec(formatSpec)

			// Check if this is a member access expression (contains a dot)
			if strings.Contains(v, ".") {
				// Parse member access: object.member
				parts := strings.Split(v, ".")
				if len(parts) == 2 {
					objectName := parts[0]
					memberName := parts[1]

					// Determine if we need -> or .
					objectType := ""
					if knownType, exists := gen.variables[objectName]; exists {
						objectType = knownType
					}

					// Apply cast if needed
					if castType != "" {
						gen.output.WriteString(castType)
					}

					// Use -> for pointer types
					if strings.HasSuffix(objectType, "*") {
						gen.output.WriteString(objectName)
						gen.output.WriteString("->")
						gen.output.WriteString(memberName)
					} else {
						gen.output.WriteString(v)
					}
				} else {
					if castType != "" {
						gen.output.WriteString(castType)
					}
					gen.output.WriteString(v)
				}
			} else if strings.Contains(v, "|") {
				// This looks like a function call with pipe syntax (e.g., len|my_array|)
				// Parse and convert to C function call
				pipeIdx := strings.Index(v, "|")
				funcName := v[:pipeIdx]
				argsStr := ""
				if pipeIdx+1 < len(v) && v[len(v)-1] == '|' {
					argsStr = v[pipeIdx+1 : len(v)-1]
				}

				// Handle built-in len/length functions
				if funcName == "len" || funcName == "length" {
					argType := "int"
					if knownType, exists := gen.variables[argsStr]; exists {
						argType = knownType
					}

					// Generate appropriate length access
					if argType == "array" || strings.HasPrefix(argType, "array[") || argType == "AhoyArray*" {
						gen.output.WriteString("(")
						gen.output.WriteString(argsStr)
						gen.output.WriteString(")->length")
					} else if argType == "dict" || strings.HasPrefix(argType, "dict[") || argType == "HashMap*" {
						gen.output.WriteString("(")
						gen.output.WriteString(argsStr)
						gen.output.WriteString(")->size")
					} else if argType == "string" || argType == "char*" || argType == "const char*" {
						gen.output.WriteString("strlen(")
						gen.output.WriteString(argsStr)
						gen.output.WriteString(")")
					} else {
						// Default to ->length
						gen.output.WriteString("(")
						gen.output.WriteString(argsStr)
						gen.output.WriteString(")->length")
					}
				} else {
					// Other function calls - convert pipe syntax to C function call
					gen.output.WriteString(funcName)
					gen.output.WriteString("(")
					gen.output.WriteString(argsStr)
					gen.output.WriteString(")")
				}
			} else {
				// Simple variable
				varType := "int"
				if knownType, exists := gen.variables[v]; exists {
					varType = knownType
				}

				// Also check constants map for type
				if constType, exists := gen.constants[v]; exists && varType == "int" {
					varType = constType
				}

				// Check if this is a global constant that needs getter
				if _, isConst := gen.globalConstantGetters[v]; isConst {
					// Apply cast if needed, then use getter function
					if varType == "intptr_t" {
						gen.output.WriteString("(char*)get_")
						gen.output.WriteString(v)
						gen.output.WriteString("()")
					} else if castType != "" {
						gen.output.WriteString(castType)
						gen.output.WriteString("get_")
						gen.output.WriteString(v)
						gen.output.WriteString("()")
					} else {
						gen.output.WriteString("get_")
						gen.output.WriteString(v)
						gen.output.WriteString("()")
					}
				} else if varType == "intptr_t" {
					gen.output.WriteString("(char*)")
					gen.output.WriteString(v)
				} else {
					// Apply cast if needed
					if castType != "" {
						gen.output.WriteString(castType)
					}
					gen.output.WriteString(v)
				}
			}
		}

		gen.output.WriteString(")")
	}
}

// Generate enum declaration
func (gen *CodeGenerator) generateEnum(node *ahoy.ASTNode) {
	enumName := node.Value

	// Skip if already generated
	if gen.generatedTypes[enumName] {
		return
	}
	gen.generatedTypes[enumName] = true

	enumType := node.EnumType

	// Track enum members for validation
	if gen.enums[enumName] == nil {
		gen.enums[enumName] = make(map[string]bool)
	}
	// Always mark as original name (in case it was created by another path)
	gen.enumOriginalNames[enumName] = true

	// Determine generation strategy based on type
	// If no type specified AND no explicit type, analyze members to determine type
	if enumType == "" || enumType == "int" {
		// Check if all members are compatible with int enum
		allInt := true
		for _, member := range node.Children {
			if len(member.Children) > 0 {
				if member.Children[0].Type != ahoy.NODE_NUMBER {
					allInt = false
					break
				}
				// Check if it's a float
				if strings.Contains(member.Children[0].Value, ".") {
					allInt = false
					break
				}
			}
		}

		if allInt && enumType == "int" {
			// Pure int enum - use C enum
			gen.generateIntEnum(node)
		} else if !allInt && enumType == "" {
			// Mixed types - use flexible struct
			gen.generateMixedEnum(node)
		} else {
			// enumType is explicitly "int" - use int enum
			gen.generateIntEnum(node)
		}
	} else if enumType == "string" {
		// Use struct for string enums
		gen.generateStringEnum(node)
	} else if enumType == "array" || enumType == "dict" {
		// Use struct for collection enums
		gen.generateCollectionEnum(node, enumType)
	} else if enumType == "float" {
		// Use struct for float enums
		gen.generateFloatEnum(node)
	} else if enumType == "color" || enumType == "vector2" {
		// Use struct for color/vector2 enums
		gen.generateColorEnum(node, enumType)
	} else {
		// Custom types or explicitly mixed - use flexible struct
		gen.generateMixedEnum(node)
	}
}

// Generate int enum using C typedef enum
func (gen *CodeGenerator) generateIntEnum(node *ahoy.ASTNode) {
	enumName := node.Value

	// Track enum type
	gen.enumTypes[enumName] = "int"

	// Write enum typedef to enumDecls
	gen.enumDecls.WriteString("typedef enum {\n")

	nextAutoValue := 0
	for _, member := range node.Children {
		// Track this member
		gen.enums[enumName][member.Value] = true
		// Track member type
		gen.enumMemberTypes[fmt.Sprintf("%s.%s", enumName, member.Value)] = "int"

		// Check if member has a custom value (in Children[0])
		if len(member.Children) > 0 && member.Children[0].Type == ahoy.NODE_NUMBER {
			value := member.Children[0].Value
			gen.enumDecls.WriteString("    ")
			gen.enumDecls.WriteString(enumName)
			gen.enumDecls.WriteString("_")
			gen.enumDecls.WriteString(member.Value)
			gen.enumDecls.WriteString(" = ")
			gen.enumDecls.WriteString(value)
			gen.enumDecls.WriteString(",\n")
			// Parse the value to set nextAutoValue for next member
			if val, err := strconv.Atoi(value); err == nil {
				nextAutoValue = val + 1
			}
		} else {
			// Auto-increment value
			gen.enumDecls.WriteString("    ")
			gen.enumDecls.WriteString(enumName)
			gen.enumDecls.WriteString("_")
			gen.enumDecls.WriteString(member.Value)
			gen.enumDecls.WriteString(" = ")
			gen.enumDecls.WriteString(strconv.Itoa(nextAutoValue))
			gen.enumDecls.WriteString(",\n")
			nextAutoValue++
		}
	}

	gen.enumDecls.WriteString("} ")
	gen.enumDecls.WriteString(enumName)
	gen.enumDecls.WriteString("_enum;\n\n")

	// Also generate a struct instance for member access (e.g., numbers.one)
	gen.generateEnumAccessStruct(node, "int")

	// Generate enum print helper
	gen.generateEnumPrintHelper(node, enumName, "int")
}

// Generate string enum using struct
func (gen *CodeGenerator) generateStringEnum(node *ahoy.ASTNode) {
	enumName := node.Value

	// Track enum type
	gen.enumTypes[enumName] = "string"

	// Generate struct typedef
	gen.writeIndent()
	gen.output.WriteString("typedef struct {\n")
	gen.indent++

	for _, member := range node.Children {
		gen.writeIndent()
		gen.enums[enumName][member.Value] = true
		// Track member type
		gen.enumMemberTypes[fmt.Sprintf("%s.%s", enumName, member.Value)] = "char*"

		// Check if member is mutable
		if member.IsMutable {
			gen.output.WriteString("char* ")
			gen.output.WriteString(member.Value)
			gen.output.WriteString(";\n")
		} else {
			gen.output.WriteString("const char* ")
			gen.output.WriteString(member.Value)
			gen.output.WriteString(";\n")
		}
	}

	gen.indent--
	gen.writeIndent()
	gen.output.WriteString("} ")
	gen.output.WriteString(enumName)
	gen.output.WriteString("_struct;\n\n")

	// Generate instance with initializer
	gen.writeIndent()
	gen.output.WriteString(enumName)
	gen.output.WriteString("_struct ")
	gen.output.WriteString(enumName)
	gen.output.WriteString(" = {\n")
	gen.indent++

	for _, member := range node.Children {
		gen.writeIndent()
		var value string
		if len(member.Children) > 0 && member.Children[0].Type == ahoy.NODE_STRING {
			// String value - make sure it has quotes
			rawValue := member.Children[0].Value
			if !strings.HasPrefix(rawValue, "\"") {
				value = fmt.Sprintf("\"%s\"", rawValue)
			} else {
				value = rawValue
			}
		} else {
			// Default value for string is empty string
			value = "\"\""
		}
		gen.output.WriteString(".")
		gen.output.WriteString(member.Value)
		gen.output.WriteString(" = ")
		gen.output.WriteString(value)
		gen.output.WriteString(",\n")
	}

	gen.indent--
	gen.writeIndent()
	gen.output.WriteString("};\n\n")
}

// Generate float enum using struct
func (gen *CodeGenerator) generateFloatEnum(node *ahoy.ASTNode) {
	enumName := node.Value

	gen.writeIndent()
	gen.output.WriteString("typedef struct {\n")
	gen.indent++

	for _, member := range node.Children {
		gen.writeIndent()
		gen.enums[enumName][member.Value] = true

		if member.IsMutable {
			gen.output.WriteString("float ")
			gen.output.WriteString(member.Value)
			gen.output.WriteString(";\n")
		} else {
			gen.output.WriteString("const float ")
			gen.output.WriteString(member.Value)
			gen.output.WriteString(";\n")
		}
	}

	gen.indent--
	gen.writeIndent()
	gen.output.WriteString("} ")
	gen.output.WriteString(enumName)
	gen.output.WriteString("_struct;\n\n")

	// Generate instance
	gen.writeIndent()
	gen.output.WriteString(enumName)
	gen.output.WriteString("_struct ")
	gen.output.WriteString(enumName)
	gen.output.WriteString(" = {\n")
	gen.indent++

	for _, member := range node.Children {
		gen.writeIndent()
		var value string
		if len(member.Children) > 0 && member.Children[0].Type == ahoy.NODE_NUMBER {
			value = member.Children[0].Value
		} else {
			value = "0.0"
		}
		gen.output.WriteString(".")
		gen.output.WriteString(member.Value)
		gen.output.WriteString(" = ")
		gen.output.WriteString(value)
		gen.output.WriteString(",\n")
	}

	gen.indent--
	gen.writeIndent()
	gen.output.WriteString("};\n\n")
}

// Generate color/vector2 enum using struct
func (gen *CodeGenerator) generateColorEnum(node *ahoy.ASTNode, enumType string) {
	enumName := node.Value

	// Track enum type
	gen.enumTypes[enumName] = enumType

	// Color and Vector2 types are defined globally

	gen.writeIndent()
	gen.output.WriteString("typedef struct {\n")
	gen.indent++

	for _, member := range node.Children {
		gen.writeIndent()
		gen.enums[enumName][member.Value] = true
		// Track member type
		gen.enumMemberTypes[fmt.Sprintf("%s.%s", enumName, member.Value)] = enumType

		// Check if member is mutable
		if member.IsMutable {
			gen.output.WriteString(enumType)
			gen.output.WriteString(" ")
			gen.output.WriteString(member.Value)
			gen.output.WriteString(";\n")
		} else {
			gen.output.WriteString("const ")
			gen.output.WriteString(enumType)
			gen.output.WriteString(" ")
			gen.output.WriteString(member.Value)
			gen.output.WriteString(";\n")
		}
	}

	gen.indent--
	gen.writeIndent()
	gen.output.WriteString("} ")
	gen.output.WriteString(enumName)
	gen.output.WriteString("_struct;\n\n")

	// Generate instance with initializer
	gen.writeIndent()
	gen.output.WriteString(enumName)
	gen.output.WriteString("_struct ")
	gen.output.WriteString(enumName)
	gen.output.WriteString(" = {\n")
	gen.indent++

	for _, member := range node.Children {
		gen.writeIndent()
		var value string
		if len(member.Children) > 0 && member.Children[0].Type == ahoy.NODE_OBJECT_LITERAL {
			// Has color/vector2 value
			valueNode := member.Children[0]
			if enumType == "color" && len(valueNode.Children) == 4 {
				// Color<r,g,b,a>
				r := valueNode.Children[0].Value
				g := valueNode.Children[1].Value
				b := valueNode.Children[2].Value
				a := valueNode.Children[3].Value
				value = fmt.Sprintf("(Color){%s, %s, %s, %s}", r, g, b, a)
			} else if enumType == "vector2" && len(valueNode.Children) == 2 {
				// Vector2<x,y>
				x := valueNode.Children[0].Value
				y := valueNode.Children[1].Value
				value = fmt.Sprintf("(Vector2){%s, %s}", x, y)
			} else {
				// Default to zero
				if enumType == "color" {
					value = "(Color){0, 0, 0, 0}"
				} else {
					value = "(Vector2){0, 0}"
				}
			}
		} else {
			// Default to zero
			if enumType == "color" {
				value = "(Color){0, 0, 0, 0}"
			} else {
				value = "(Vector2){0, 0}"
			}
		}
		gen.output.WriteString(".")
		gen.output.WriteString(member.Value)
		gen.output.WriteString(" = ")
		gen.output.WriteString(value)
		gen.output.WriteString(",\n")
	}

	gen.indent--
	gen.writeIndent()
	gen.output.WriteString("};\n\n")
}

// Generate collection (array/dict) enum using struct
func (gen *CodeGenerator) generateCollectionEnum(node *ahoy.ASTNode, enumType string) {
	enumName := node.Value
	cType := "AhoyArray*"
	if enumType == "dict" {
		cType = "HashMap*"
	}

	gen.writeIndent()
	gen.output.WriteString("typedef struct {\n")
	gen.indent++

	for _, member := range node.Children {
		gen.writeIndent()
		gen.enums[enumName][member.Value] = true
		// Collections are always mutable (pointer-based)
		gen.output.WriteString(cType)
		gen.output.WriteString(" ")
		gen.output.WriteString(member.Value)
		gen.output.WriteString(";\n")
	}

	gen.indent--
	gen.writeIndent()
	gen.output.WriteString("} ")
	gen.output.WriteString(enumName)
	gen.output.WriteString("_struct;\n\n")

	// Generate instance - initialized later or in init function
	gen.writeIndent()
	gen.output.WriteString(enumName)
	gen.output.WriteString("_struct ")
	gen.output.WriteString(enumName)
	gen.output.WriteString(";\n\n")

	// TODO: Generate initialization function for arrays/dicts
}

// Generate mixed enum using struct with generic types
func (gen *CodeGenerator) generateMixedEnum(node *ahoy.ASTNode) {
	enumName := node.Value

	// Track enum type
	gen.enumTypes[enumName] = "mixed"

	gen.writeIndent()
	gen.output.WriteString("typedef struct {\n")
	gen.indent++

	for _, member := range node.Children {
		gen.writeIndent()
		gen.enums[enumName][member.Value] = true

		// Infer type from value
		var memberType string
		if len(member.Children) > 0 {
			switch member.Children[0].Type {
			case ahoy.NODE_NUMBER:
				// Check if it's float or int
				if strings.Contains(member.Children[0].Value, ".") {
					memberType = "float"
				} else {
					memberType = "intptr_t"
				}
			case ahoy.NODE_STRING:
				memberType = "const char*"
			case ahoy.NODE_BOOLEAN:
				memberType = "int"
			case ahoy.NODE_ARRAY_LITERAL:
				memberType = "AhoyArray*"
			case ahoy.NODE_DICT_LITERAL:
				memberType = "HashMap*"
			default:
				memberType = "intptr_t" // generic fallback
			}
		} else {
			memberType = "intptr_t" // default
		}

		// Track member type for proper formatting in print
		gen.enumMemberTypes[fmt.Sprintf("%s.%s", enumName, member.Value)] = memberType

		// Make mutable if specified
		if member.IsMutable || memberType == "AhoyArray*" || memberType == "HashMap*" {
			gen.output.WriteString(memberType)
			gen.output.WriteString(" ")
			gen.output.WriteString(member.Value)
			gen.output.WriteString(";\n")
		} else {
			// Add const for immutable non-pointer types
			if !strings.Contains(memberType, "*") {
				gen.output.WriteString("const ")
				gen.output.WriteString(memberType)
				gen.output.WriteString(" ")
				gen.output.WriteString(member.Value)
				gen.output.WriteString(";\n")
			} else {
				gen.output.WriteString(memberType)
				gen.output.WriteString(" ")
				gen.output.WriteString(member.Value)
				gen.output.WriteString(";\n")
			}
		}
	}

	gen.indent--
	gen.writeIndent()
	gen.output.WriteString("} ")
	gen.output.WriteString(enumName)
	gen.output.WriteString("_struct;\n\n")

	// Generate instance with initializers
	gen.writeIndent()
	gen.output.WriteString(enumName)
	gen.output.WriteString("_struct ")
	gen.output.WriteString(enumName)
	gen.output.WriteString(" = {\n")
	gen.indent++

	for _, member := range node.Children {
		gen.writeIndent()
		var value string
		if len(member.Children) > 0 {
			switch member.Children[0].Type {
			case ahoy.NODE_NUMBER:
				value = member.Children[0].Value
			case ahoy.NODE_STRING:
				// Make sure string has quotes
				rawValue := member.Children[0].Value
				if !strings.HasPrefix(rawValue, "\"") {
					value = fmt.Sprintf("\"%s\"", rawValue)
				} else {
					value = rawValue
				}
			case ahoy.NODE_BOOLEAN:
				if member.Children[0].Value == "true" {
					value = "1"
				} else {
					value = "0"
				}
			case ahoy.NODE_ARRAY_LITERAL:
				// Generate array initialization inline
				arrayNode := member.Children[0]
				if len(arrayNode.Children) > 0 {
					// Create array literal
					tempBuf := &strings.Builder{}
					tempBuf.WriteString("({ AhoyArray* arr = malloc(sizeof(AhoyArray)); ")
					tempBuf.WriteString("arr->length = ")
					tempBuf.WriteString(strconv.Itoa(len(arrayNode.Children)))
					tempBuf.WriteString("; ")
					tempBuf.WriteString("arr->capacity = ")
					tempBuf.WriteString(strconv.Itoa(len(arrayNode.Children)))
					tempBuf.WriteString("; ")
					tempBuf.WriteString("arr->data = malloc(")
					tempBuf.WriteString(strconv.Itoa(len(arrayNode.Children)))
					tempBuf.WriteString(" * sizeof(intptr_t)); ")
					tempBuf.WriteString("arr->types = malloc(")
					tempBuf.WriteString(strconv.Itoa(len(arrayNode.Children)))
					tempBuf.WriteString(" * sizeof(AhoyValueType)); ")
					tempBuf.WriteString("arr->is_typed = 0; ")

					// Initialize elements
					for i, elem := range arrayNode.Children {
						if elem.Type == ahoy.NODE_NUMBER {
							tempBuf.WriteString("arr->data[")
							tempBuf.WriteString(strconv.Itoa(i))
							tempBuf.WriteString("] = ")
							tempBuf.WriteString(elem.Value)
							tempBuf.WriteString("; ")
							tempBuf.WriteString("arr->types[")
							tempBuf.WriteString(strconv.Itoa(i))
							tempBuf.WriteString("] = AHOY_TYPE_INT; ")
						}
					}

					tempBuf.WriteString("arr; })")
					value = tempBuf.String()
				} else {
					value = "NULL"
				}
			case ahoy.NODE_DICT_LITERAL:
				value = "NULL" // TODO: proper dict initialization
			default:
				value = "0"
			}
		} else {
			value = "0"
		}
		gen.output.WriteString(".")
		gen.output.WriteString(member.Value)
		gen.output.WriteString(" = ")
		gen.output.WriteString(value)
		gen.output.WriteString(",\n")
	}

	gen.indent--
	gen.writeIndent()
	gen.output.WriteString("};\n\n")
}

// Generate helper struct for enum member access (for int enums)
func (gen *CodeGenerator) generateEnumAccessStruct(node *ahoy.ASTNode, baseType string) {
	enumName := node.Value

	// Generate access struct typedef to enumDecls
	gen.enumDecls.WriteString("typedef struct {\n")

	for _, member := range node.Children {
		gen.enumDecls.WriteString("    const int ")
		gen.enumDecls.WriteString(member.Value)
		gen.enumDecls.WriteString(";\n")
	}

	gen.enumDecls.WriteString("} ")
	gen.enumDecls.WriteString(enumName)
	gen.enumDecls.WriteString("_struct;\n\n")

	// Generate instance to constantDecls (it's a global constant)
	gen.constantDecls.WriteString(enumName)
	gen.constantDecls.WriteString("_struct ")
	gen.constantDecls.WriteString(enumName)
	gen.constantDecls.WriteString(" = {\n")

	nextAutoValue := 0
	for _, member := range node.Children {
		var value int
		if len(member.Children) > 0 && member.Children[0].Type == ahoy.NODE_NUMBER {
			if val, err := strconv.Atoi(member.Children[0].Value); err == nil {
				value = val
				nextAutoValue = val + 1
			} else {
				value = nextAutoValue
				nextAutoValue++
			}
		} else {
			value = nextAutoValue
			nextAutoValue++
		}
		gen.constantDecls.WriteString("    .")
		gen.constantDecls.WriteString(member.Value)
		gen.constantDecls.WriteString(" = ")
		gen.constantDecls.WriteString(strconv.Itoa(value))
		gen.constantDecls.WriteString(",\n")
	}

	gen.constantDecls.WriteString("};\n\n")
}

// Generate enum print helper function
func (gen *CodeGenerator) generateEnumPrintHelper(node *ahoy.ASTNode, enumName string, enumType string) {
	// Generate a helper function that returns a string representation of the enum
	funcName := fmt.Sprintf("print_%s", enumName)

	gen.funcDecls.WriteString("char* ")
	gen.funcDecls.WriteString(funcName)
	gen.funcDecls.WriteString("() {\n")
	gen.funcDecls.WriteString("    char* buffer = malloc(512);\n")
	gen.funcDecls.WriteString("    int offset = 0;\n")
	gen.funcDecls.WriteString("    offset += sprintf(buffer + offset, \"enum:")
	gen.funcDecls.WriteString(enumType)
	gen.funcDecls.WriteString(" ")
	gen.funcDecls.WriteString(enumName)
	gen.funcDecls.WriteString("(\");\n")

	for i, member := range node.Children {
		if i > 0 {
			gen.funcDecls.WriteString("    offset += sprintf(buffer + offset, \", \");\n")
		}

		// Get member value
		var valueStr string
		if len(member.Children) > 0 && member.Children[0].Type == ahoy.NODE_NUMBER {
			valueStr = member.Children[0].Value
		} else {
			valueStr = fmt.Sprintf("%d", i) // Auto-value
		}

		gen.funcDecls.WriteString("    offset += sprintf(buffer + offset, \"")
		gen.funcDecls.WriteString(member.Value)
		gen.funcDecls.WriteString(":")
		gen.funcDecls.WriteString(valueStr)
		gen.funcDecls.WriteString("\");\n")
	}

	gen.funcDecls.WriteString("    offset += sprintf(buffer + offset, \")\");\n")
	gen.funcDecls.WriteString("    return buffer;\n")
	gen.funcDecls.WriteString("}\n\n")
}

// Generate constant declaration
func (gen *CodeGenerator) generateEnumDeclaration(node *ahoy.ASTNode) {
	constantName := node.Value
	value := node.Children[0]

	// Generate as #define
	gen.output.WriteString("#define ")
	gen.output.WriteString(constantName)
	gen.output.WriteString(" ")
	gen.generateNodeInternal(value, false)
	gen.output.WriteString("\n")
}

// Generate tuple assignment
// generateTupleSwitchAssignment handles tuple assignment from switch expressions
func (gen *CodeGenerator) generateTupleSwitchAssignment(leftSide *ahoy.ASTNode, switchNode *ahoy.ASTNode) {
	// Declare all left-side variables first
	for i, target := range leftSide.Children {
		if target.Value == "_" {
			continue
		}
		// A name that is already known in this scope is assigned, not
		// declared again.
		exists := false
		if gen.currentFunction != "" && gen.functionVars != nil {
			_, exists = gen.functionVars[target.Value]
		} else {
			_, exists = gen.variables[target.Value]
		}
		if !exists {
			// The name lives in the block it is declared in, so a later
			// assignment inside a nested block updates it instead of
			// declaring a second variable with the same name.
			gen.markDeclaredInCurrentScope(target.Value)
			// Infer type from first case of switch
			exprType := "int"
			if len(switchNode.Children) > 1 {
				firstCase := switchNode.Children[1]
				if firstCase.Type == ahoy.NODE_SWITCH_CASE && len(firstCase.Children) > 1 {
					caseBody := firstCase.Children[1]
					// Case body should be a BLOCK node with tuple expressions
					if caseBody.Type == ahoy.NODE_BLOCK && i < len(caseBody.Children) {
						exprType = gen.inferType(caseBody.Children[i])
					}
				}
			}
			cType := gen.mapType(exprType)
			gen.writeIndent()
			gen.output.WriteString(cType)
			gen.output.WriteString(" ")
			gen.output.WriteString(target.Value)
			gen.output.WriteString(";\n")
			// Register it as declared, so a later assignment to it is an
			// assignment and not a fresh declaration.
			if gen.currentFunction != "" && gen.functionVars != nil {
				gen.functionVars[target.Value] = exprType
				gen.declaredFunctionVars[target.Value] = true
			} else {
				gen.variables[target.Value] = exprType
				gen.declaredGlobalVars[target.Value] = true
			}
		}
	}

	// Generate switch with tuple assignments in each case
	switchExpr := switchNode.Children[0]
	switchExprType := gen.inferType(switchExpr)

	// Check if this is a string switch
	if switchExprType == "char*" || switchExprType == "string" {
		gen.generateTupleStringSwitchExpression(switchNode, leftSide)
		return
	}

	// Generate normal switch with tuple assignments
	gen.writeIndent()
	gen.output.WriteString("switch (")
	gen.generateNode(switchExpr)
	gen.output.WriteString(") {\n")

	// Generate cases
	for i := 1; i < len(switchNode.Children); i++ {
		caseNode := switchNode.Children[i]
		if caseNode.Type == ahoy.NODE_SWITCH_CASE {
			caseValue := caseNode.Children[0]
			caseBody := caseNode.Children[1]

			// Generate case label
			gen.indent++
			gen.writeIndent()
			if caseValue.Type == ahoy.NODE_IDENTIFIER && caseValue.Value == "_" {
				gen.output.WriteString("default:\n")
			} else {
				gen.output.WriteString("case ")
				gen.generateNode(caseValue)
				gen.output.WriteString(":\n")
			}

			gen.indent++
			// Generate tuple assignments
			if caseBody.Type == ahoy.NODE_BLOCK {
				for j, expr := range caseBody.Children {
					if j < len(leftSide.Children) {
						gen.writeIndent()
						gen.output.WriteString(leftSide.Children[j].Value)
						gen.output.WriteString(" = ")
						gen.generateNode(expr)
						gen.output.WriteString(";\n")
					}
				}
			}
			gen.writeIndent()
			gen.output.WriteString("break;\n")
			gen.indent--
			gen.indent--
		}
	}

	gen.writeIndent()
	gen.output.WriteString("}\n")
}

// generateTupleStringSwitchExpression handles tuple assignment from string switch
func (gen *CodeGenerator) generateTupleStringSwitchExpression(switchNode *ahoy.ASTNode, leftSide *ahoy.ASTNode) {
	switchExpr := switchNode.Children[0]

	first := true
	hasDefault := false
	var defaultBody *ahoy.ASTNode

	for i := 1; i < len(switchNode.Children); i++ {
		caseNode := switchNode.Children[i]
		if caseNode.Type == ahoy.NODE_SWITCH_CASE {
			caseValue := caseNode.Children[0]
			caseBody := caseNode.Children[1]

			// Check for default case
			if caseValue.Type == ahoy.NODE_IDENTIFIER && caseValue.Value == "_" {
				hasDefault = true
				defaultBody = caseBody
				continue
			}

			gen.writeIndent()
			if first {
				gen.output.WriteString("if (")
				first = false
			} else {
				gen.output.WriteString("else if (")
			}

			gen.output.WriteString("strcmp(")
			gen.generateNode(switchExpr)
			gen.output.WriteString(", ")
			gen.generateNode(caseValue)
			gen.output.WriteString(") == 0) {\n")

			gen.indent++
			// Generate tuple assignments
			if caseBody.Type == ahoy.NODE_BLOCK {
				for j, expr := range caseBody.Children {
					if j < len(leftSide.Children) {
						gen.writeIndent()
						gen.output.WriteString(leftSide.Children[j].Value)
						gen.output.WriteString(" = ")
						gen.generateNode(expr)
						gen.output.WriteString(";\n")
					}
				}
			}
			gen.indent--
			gen.writeIndent()
			gen.output.WriteString("}")
		}
	}

	// Handle default case
	if hasDefault {
		gen.output.WriteString(" else {\n")
		gen.indent++
		if defaultBody.Type == ahoy.NODE_BLOCK {
			for j, expr := range defaultBody.Children {
				if j < len(leftSide.Children) {
					gen.writeIndent()
					gen.output.WriteString(leftSide.Children[j].Value)
					gen.output.WriteString(" = ")
					gen.generateNode(expr)
					gen.output.WriteString(";\n")
				}
			}
		}
		gen.indent--
		gen.writeIndent()
		gen.output.WriteString("}\n")
	} else {
		gen.output.WriteString("\n")
	}
}

func (gen *CodeGenerator) generateTupleAssignment(node *ahoy.ASTNode) {
	leftSide := node.Children[0]
	rightSide := node.Children[1]

	// Check if right side is a single function call that returns multiple
	// values. A namespaced std call (std.read_json) is a method call in the
	// AST but lowers to the canonical builtin, so resolve that spelling here
	// too or the tuple got declared as ints.
	var callNode *ahoy.ASTNode
	funcName := ""
	isMultiCall := false
	if len(rightSide.Children) == 1 {
		callNode = rightSide.Children[0]
		funcName = callNode.Value
		isMultiCall = callNode.Type == ahoy.NODE_CALL
		if callNode.Type == ahoy.NODE_METHOD_CALL && len(callNode.Children) > 0 {
			if nsPath := ahoy.StdlibNamespaceFromNode(callNode.Children[0]); nsPath != "" {
				if canonical, ok := ahoy.StdlibNamespaceFunction(nsPath, funcName); ok {
					funcName = canonical
					isMultiCall = true
				}
			}
		}
	}
	if isMultiCall {

		// Generate the function call into a temp struct
		tempVar := fmt.Sprintf("__multi_ret_%d", gen.varCounter)
		gen.varCounter++

		gen.writeIndent()
		// Special case: read_json uses json_read_return struct
		structName := funcName
		if funcName == "read_json" {
			structName = "json_read"
		}
		gen.output.WriteString(structName)
		gen.output.WriteString("_return ")
		gen.output.WriteString(tempVar)
		gen.output.WriteString(" = ")
		gen.generateNode(callNode)
		gen.output.WriteString(";\n")

		// Special handling for read_json - track that first return value is AhoyJSON*
		if funcName == "read_json" && len(leftSide.Children) >= 1 {
			jsonVarName := leftSide.Children[0].Value
			if jsonVarName != "_" { // Don't track underscore placeholders
				gen.jsonVariables[jsonVarName] = true // Track this as a JSON variable
			}
		}

		// Assign struct fields to left side variables
		for i, target := range leftSide.Children {
			// Skip underscore placeholders - they indicate the value should be discarded
			if target.Value == "_" {
				continue
			}

			gen.writeIndent()
			// Check if variable needs to be declared in CURRENT scope
			// Variables can shadow between scopes (global vs function)
			existsInCurrentScope := false
			if gen.functionVars != nil {
				// In a function - only check function scope
				_, existsInCurrentScope = gen.functionVars[target.Value]
			} else {
				// In global scope - check if it's been declared in C code already
				// Don't check gen.variables as it may contain function-local variables
				if gen.currentFunction == "" {
					_, existsInCurrentScope = gen.declaredGlobalVars[target.Value]
				}
			}

			// A name that was declared in a block which has since ended is
			// not visible here, so it needs a fresh declaration - the same
			// rule an ordinary declaration follows.
			needsRedeclare := existsInCurrentScope && !gen.nameVisibleInOpenScope(target.Value)

			if !existsInCurrentScope || needsRedeclare {
				// The name lives in the block it is declared in. Without
				// this, a later assignment inside a nested block did not
				// see the name as visible and emitted a second
				// declaration with the same name, which shadowed the
				// first: the update never reached the original variable.
				gen.markDeclaredInCurrentScope(target.Value)

				// Need to declare variable - look up function return types
				cType := "int" // default
				inferredType := "int"
				needsCast := false

				// Special case for read_json return values
				if funcName == "read_json" {
					if i == 0 {
						cType = "AhoyJSON*"
						inferredType = "json"
						// Track as JSON variable
						gen.jsonVariables[target.Value] = true
					} else if i == 1 {
						cType = "char*"
						inferredType = "string"
					}
					// Register the declared type so later uses (print,
					// f-strings, assignment checks) do not fall back to int.
					if gen.functionVars != nil {
						gen.functionVars[target.Value] = inferredType
						gen.declaredFunctionVars[target.Value] = true
					} else {
						gen.variables[target.Value] = inferredType
						gen.declaredGlobalVars[target.Value] = true
					}
				} else if retTypes, ok := gen.functionReturnTypes[funcName]; ok && i < len(retTypes) {
					// If return type is "generic" or "any", infer from actual call arguments
					if (retTypes[i] == "generic" || retTypes[i] == "any") && i < len(callNode.Children) {
						inferredType = gen.inferType(callNode.Children[i])
						needsCast = true // Need to cast from intptr_t
					} else {
						inferredType = retTypes[i]
					}

					cType = gen.mapType(inferredType)
					if gen.functionVars != nil {
						gen.functionVars[target.Value] = inferredType
						gen.declaredFunctionVars[target.Value] = true
						// Track heap-allocated return values at function level
						if gen.indent == 1 && gen.isHeapAllocatedType(inferredType) {
							gen.heapAllocatedVars[target.Value] = true
						}
					} else {
						gen.variables[target.Value] = inferredType
						gen.declaredGlobalVars[target.Value] = true
					}
					// Track JSON variables
					if inferredType == "AhoyJSON*" {
						gen.jsonVariables[target.Value] = true
					}
				} else {
					if gen.functionVars != nil {
						gen.functionVars[target.Value] = "int"
						gen.declaredFunctionVars[target.Value] = true
					} else {
						gen.variables[target.Value] = "int"
						gen.declaredGlobalVars[target.Value] = true
					}
				}
				gen.output.WriteString(cType)
				gen.output.WriteString(" ")

				// If we need to cast from intptr_t (for generic types), do it here
				if needsCast {
					if cType == "char*" {
						gen.output.WriteString(target.Value)
						gen.output.WriteString(" = (char*)")
						gen.output.WriteString(tempVar)
						gen.output.WriteString(".ret")
						gen.output.WriteString(strconv.Itoa(i))
						gen.output.WriteString(";\n")
					} else {
						gen.output.WriteString(target.Value)
						gen.output.WriteString(" = (")
						gen.output.WriteString(cType)
						gen.output.WriteString(")")
						gen.output.WriteString(tempVar)
						gen.output.WriteString(".ret")
						gen.output.WriteString(strconv.Itoa(i))
						gen.output.WriteString(";\n")
					}
				} else {
					gen.output.WriteString(target.Value)
					gen.output.WriteString(" = ")
					gen.output.WriteString(tempVar)
					gen.output.WriteString(".ret")
					gen.output.WriteString(strconv.Itoa(i))
					gen.output.WriteString(";\n")
				}
			} else {
				gen.output.WriteString(target.Value)
				gen.output.WriteString(" = ")
				gen.output.WriteString(tempVar)
				gen.output.WriteString(".ret")
				gen.output.WriteString(strconv.Itoa(i))
				gen.output.WriteString(";\n")
			}
		}
		return
	}

	// Check if right side is a single switch statement returning a tuple
	if len(rightSide.Children) == 1 && rightSide.Children[0].Type == ahoy.NODE_SWITCH_STATEMENT {
		gen.generateTupleSwitchAssignment(leftSide, rightSide.Children[0])
		return
	}

	// Generate temporary variables for regular tuple assignment
	temps := make([]string, len(rightSide.Children))
	for i, expr := range rightSide.Children {
		tempVar := fmt.Sprintf("__temp_%d", gen.varCounter)
		gen.varCounter++
		temps[i] = tempVar

		// Infer type from the expression
		exprType := gen.inferType(expr)
		cType := gen.mapType(exprType)
		gen.writeIndent()
		gen.output.WriteString(cType)
		gen.output.WriteString(" ")
		gen.output.WriteString(tempVar)
		gen.output.WriteString(" = ")
		gen.generateNodeInternal(expr, false)
		gen.output.WriteString(";\n")
	}

	// Assign temps to left side variables
	for i, target := range leftSide.Children {
		if i < len(temps) {
			gen.writeIndent()
			// Check if variable needs to be declared
			existsInFunc := false
			existsGlobal := false
			if gen.functionVars != nil {
				_, existsInFunc = gen.functionVars[target.Value]
			}
			_, existsGlobal = gen.variables[target.Value]

			if !existsInFunc && !existsGlobal {
				// Need to declare variable - infer type from temp
				tempType := gen.inferType(rightSide.Children[i])
				cType := gen.mapType(tempType)
				gen.output.WriteString(cType)
				gen.output.WriteString(" ")
				if gen.functionVars != nil {
					gen.functionVars[target.Value] = tempType
				} else {
					gen.variables[target.Value] = tempType
				}
			}
			gen.output.WriteString(target.Value)
			gen.output.WriteString(" = ")
			gen.output.WriteString(temps[i])
			gen.output.WriteString(";\n")
		}
	}
}

// Generate struct declaration
func (gen *CodeGenerator) generateStruct(node *ahoy.ASTNode) {
	structName := node.Value

	// Skip if already generated
	if gen.generatedTypes[structName] {
		return
	}
	gen.generatedTypes[structName] = true

	// Handle JSON structs - just store schema, don't generate C code
	if node.DataType == "json" {
		structInfo := &StructInfo{
			Name:   structName,
			Fields: make([]StructField, 0),
		}

		for _, field := range node.Children {
			if field.Type != ahoy.NODE_TYPE {
				fieldType := field.DataType
				if fieldType == "" {
					fieldType = "string" // Default to string for JSON
				}
				structInfo.Fields = append(structInfo.Fields, StructField{
					Name: field.Value,
					Type: fieldType,
				})
			}
		}

		// Store in structs map for type validation
		gen.structs[structName] = structInfo
		gen.structs["json_"+structName] = structInfo // Also store with json_ prefix
		// Mark as JSON struct so we don't generate C code for it
		gen.jsonStructs[structName] = true
		gen.jsonStructs["json_"+structName] = true
		return
	}

	// Check if vector2 or color are already defined from C imports
	// Only skip if they're actually registered as C types
	cStructName := capitalizeFirst(structName)
	if (structName == "vector2" || structName == "color") && gen.cTypeDefinitions[cStructName] {
		// Already defined from C header - just register struct info for type checking
		structInfo := &StructInfo{
			Name:   structName,
			Fields: make([]StructField, 0),
		}

		// Add fields for tracking
		for _, field := range node.Children {
			if field.Type != ahoy.NODE_TYPE {
				fieldType := gen.mapType(field.DataType)
				defaultValue := gen.generateDefaultValue(field.DefaultValue)
				structInfo.Fields = append(structInfo.Fields, StructField{
					Name:         field.Value,
					Type:         fieldType,
					DefaultValue: defaultValue,
				})
			}
		}

		gen.structs[structName] = structInfo
		gen.structs[cStructName] = structInfo
		return
	}

	// Separate regular fields from nested types
	var baseFields []*ahoy.ASTNode
	var nestedTypes []*ahoy.ASTNode

	for _, child := range node.Children {
		if child.Type == ahoy.NODE_TYPE {
			nestedTypes = append(nestedTypes, child)
		} else {
			baseFields = append(baseFields, child)
		}
	}

	// Generate nested types first (they inherit from base struct)
	for _, nestedType := range nestedTypes {
		gen.generateNestedStruct(nestedType, structName, baseFields)
	}

	// Generate base struct - write to structDecls instead of output
	// cStructName already declared above
	structInfo := &StructInfo{
		Name:   structName,
		Fields: make([]StructField, 0),
	}

	gen.structDecls.WriteString("typedef struct {\n")

	// Track static fields separately - they will be generated as global variables
	var staticFields []*ahoy.ASTNode

	for _, field := range baseFields {
		// Skip static fields - they are not part of the struct
		if field.IsStatic {
			staticFields = append(staticFields, field)
			continue
		}

		fieldType := gen.mapType(field.DataType)
		gen.structDecls.WriteString("    ")
		gen.structDecls.WriteString(fieldType)
		gen.structDecls.WriteString(" ")
		gen.structDecls.WriteString(field.Value)
		gen.structDecls.WriteString(";\n")

		// Track field info with default value
		defaultValue := gen.generateDefaultValue(field.DefaultValue)
		structInfo.Fields = append(structInfo.Fields, StructField{
			Name:         field.Value,
			Type:         fieldType,
			AhoyType:     field.DataType,
			DefaultValue: defaultValue,
			IsStatic:     false,
			IsConst:      field.IsConst,
		})
	}

	gen.structDecls.WriteString("} ")
	gen.structDecls.WriteString(cStructName)
	gen.structDecls.WriteString(";\n\n")

	// A heap allocator for the struct: `ahoy_alloc_NodeVis()` returns a
	// NodeVis* with the struct's declared field defaults applied. A struct
	// field that holds a pointer to another struct needs one - the C side
	// knows the size, Ahoy has no way to ask for it.
	//
	// Allocation comes from a per-struct slab pool (64-item chunks,
	// free-list recycled): spawn-heavy workloads do one malloc per 64
	// nodes instead of one per component, and freed components recycle
	// instead of churning the allocator. Popped blocks are memset to zero
	// (calloc parity) before defaults are applied. Plain free() on a
	// pooled pointer is an error - free| on a known struct pointer and
	// autofree route to the Release fn instead; C code must do the same.
	// Chunks live for the process lifetime (high-water retention by
	// design; still-reachable, never reported as leaked). Hot reload
	// loads a fresh library per reload, so pools never span struct-layout
	// changes.
	allocName := snakeToPascal(ahoy.AllocPrefix + structName)
	poolSuffix := strings.TrimPrefix(allocName, "AhoyAlloc")
	releaseName := "AhoyRelease" + poolSuffix
	gen.structDecls.WriteString("typedef union AhoyPoolSlot_")
	gen.structDecls.WriteString(poolSuffix)
	gen.structDecls.WriteString(" { ")
	gen.structDecls.WriteString(cStructName)
	gen.structDecls.WriteString(" item; void* next; } AhoyPoolSlot_")
	gen.structDecls.WriteString(poolSuffix)
	gen.structDecls.WriteString(";\n")
	gen.structDecls.WriteString("typedef struct AhoyPoolChunk_")
	gen.structDecls.WriteString(poolSuffix)
	gen.structDecls.WriteString(" { struct AhoyPoolChunk_")
	gen.structDecls.WriteString(poolSuffix)
	gen.structDecls.WriteString("* next; AhoyPoolSlot_")
	gen.structDecls.WriteString(poolSuffix)
	gen.structDecls.WriteString(" items[64]; } AhoyPoolChunk_")
	gen.structDecls.WriteString(poolSuffix)
	gen.structDecls.WriteString(";\n")
	gen.structDecls.WriteString("static AhoyPoolSlot_")
	gen.structDecls.WriteString(poolSuffix)
	gen.structDecls.WriteString("* AhoyPoolFree_")
	gen.structDecls.WriteString(poolSuffix)
	gen.structDecls.WriteString(" = NULL;\n")
	gen.structDecls.WriteString("static AhoyPoolChunk_")
	gen.structDecls.WriteString(poolSuffix)
	gen.structDecls.WriteString("* AhoyPoolChunks_")
	gen.structDecls.WriteString(poolSuffix)
	gen.structDecls.WriteString(" = NULL;\n")
	gen.structDecls.WriteString(cStructName)
	gen.structDecls.WriteString("* ")
	gen.structDecls.WriteString(allocName)
	gen.structDecls.WriteString("(void);\n")
	gen.structDecls.WriteString("void ")
	gen.structDecls.WriteString(releaseName)
	gen.structDecls.WriteString("(")
	gen.structDecls.WriteString(cStructName)
	gen.structDecls.WriteString("* p);\n")
	// The definition goes with the other helper implementations, not here:
	// a declared default can name a function value (`on_tick: fn() -> int =
	// &tick`), and the thunk that backs it is emitted after the struct
	// declarations.
	gen.funcForwardDecls.WriteString("void ")
	gen.funcForwardDecls.WriteString(releaseName)
	gen.funcForwardDecls.WriteString("(")
	gen.funcForwardDecls.WriteString(cStructName)
	gen.funcForwardDecls.WriteString("* p);\n")
	gen.funcDecls.WriteString("void ")
	gen.funcDecls.WriteString(releaseName)
	gen.funcDecls.WriteString("(")
	gen.funcDecls.WriteString(cStructName)
	gen.funcDecls.WriteString("* p) { if (p == NULL) return; AhoyPoolSlot_")
	gen.funcDecls.WriteString(poolSuffix)
	gen.funcDecls.WriteString("* __s = (AhoyPoolSlot_")
	gen.funcDecls.WriteString(poolSuffix)
	gen.funcDecls.WriteString("*)p; __s->next = AhoyPoolFree_")
	gen.funcDecls.WriteString(poolSuffix)
	gen.funcDecls.WriteString("; AhoyPoolFree_")
	gen.funcDecls.WriteString(poolSuffix)
	gen.funcDecls.WriteString(" = __s; }\n")
	gen.funcForwardDecls.WriteString(cStructName)
	gen.funcForwardDecls.WriteString("* ")
	gen.funcForwardDecls.WriteString(allocName)
	gen.funcForwardDecls.WriteString("(void);\n")
	gen.funcDecls.WriteString(cStructName)
	gen.funcDecls.WriteString("* ")
	gen.funcDecls.WriteString(allocName)
	gen.funcDecls.WriteString("(void) {\n")
	gen.funcDecls.WriteString("    if (AhoyPoolFree_")
	gen.funcDecls.WriteString(poolSuffix)
	gen.funcDecls.WriteString(" == NULL) {\n")
	gen.funcDecls.WriteString("        AhoyPoolChunk_")
	gen.funcDecls.WriteString(poolSuffix)
	gen.funcDecls.WriteString("* __c = (AhoyPoolChunk_")
	gen.funcDecls.WriteString(poolSuffix)
	gen.funcDecls.WriteString("*)malloc(sizeof(AhoyPoolChunk_")
	gen.funcDecls.WriteString(poolSuffix)
	gen.funcDecls.WriteString("));\n")
	gen.funcDecls.WriteString("        if (__c == NULL) return NULL;\n")
	gen.funcDecls.WriteString("        __c->next = AhoyPoolChunks_")
	gen.funcDecls.WriteString(poolSuffix)
	gen.funcDecls.WriteString(";\n")
	gen.funcDecls.WriteString("        AhoyPoolChunks_")
	gen.funcDecls.WriteString(poolSuffix)
	gen.funcDecls.WriteString(" = __c;\n")
	gen.funcDecls.WriteString("        int __i;\n")
	gen.funcDecls.WriteString("        for (__i = 63; __i >= 0; __i--) { __c->items[__i].next = AhoyPoolFree_")
	gen.funcDecls.WriteString(poolSuffix)
	gen.funcDecls.WriteString("; AhoyPoolFree_")
	gen.funcDecls.WriteString(poolSuffix)
	gen.funcDecls.WriteString(" = &__c->items[__i]; }\n")
	gen.funcDecls.WriteString("    }\n")
	gen.funcDecls.WriteString("    AhoyPoolSlot_")
	gen.funcDecls.WriteString(poolSuffix)
	gen.funcDecls.WriteString("* __s = AhoyPoolFree_")
	gen.funcDecls.WriteString(poolSuffix)
	gen.funcDecls.WriteString(";\n")
	gen.funcDecls.WriteString("    AhoyPoolFree_")
	gen.funcDecls.WriteString(poolSuffix)
	gen.funcDecls.WriteString(" = (AhoyPoolSlot_")
	gen.funcDecls.WriteString(poolSuffix)
	gen.funcDecls.WriteString("*)__s->next;\n")
	gen.funcDecls.WriteString("    ")
	gen.funcDecls.WriteString(cStructName)
	gen.funcDecls.WriteString("* __v = &__s->item;\n")
	gen.funcDecls.WriteString("    memset(__v, 0, sizeof(")
	gen.funcDecls.WriteString(cStructName)
	gen.funcDecls.WriteString("));\n")
	// The declared defaults: a calloc leaves a string field NULL, and the
	// default is what the rest of the program expects to find.
	for _, f := range structInfo.Fields {
		if f.DefaultValue == "" || f.DefaultValue == "0" {
			continue
		}
		gen.funcDecls.WriteString("__v->")
		gen.funcDecls.WriteString(f.Name)
		gen.funcDecls.WriteString(" = ")
		gen.funcDecls.WriteString(f.DefaultValue)
		gen.funcDecls.WriteString(";\n")
	}
	gen.funcDecls.WriteString("return __v; }\n\n")

	// Generate static fields as global variables
	for _, field := range staticFields {
		fieldType := gen.mapType(field.DataType)
		defaultValue := "0"
		if field.DefaultValue != nil {
			defaultValue = gen.generateDefaultValue(field.DefaultValue)
		}
		// Static field name format: StructName_fieldname
		staticFieldName := fmt.Sprintf("%s_%s", cStructName, field.Value)
		gen.structDecls.WriteString("static ")
		gen.structDecls.WriteString(fieldType)
		gen.structDecls.WriteString(" ")
		gen.structDecls.WriteString(staticFieldName)
		gen.structDecls.WriteString(" = ")
		gen.structDecls.WriteString(defaultValue)
		gen.structDecls.WriteString(";\n")

		// Also track in struct info for type checking (marked as static)
		structInfo.Fields = append(structInfo.Fields, StructField{
			Name:         field.Value,
			Type:         fieldType,
			DefaultValue: defaultValue,
			IsStatic:     true,
			IsConst:      field.IsConst,
		})
	}
	if len(staticFields) > 0 {
		gen.structDecls.WriteString("\n")
	}

	// Store struct info with both lowercase and capitalized names
	gen.structs[structName] = structInfo
	gen.structs[cStructName] = structInfo
}

// Helper to generate C code for a default value
func (gen *CodeGenerator) generateDefaultValue(node *ahoy.ASTNode) string {
	if node == nil {
		return ""
	}

	switch node.Type {
	case ahoy.NODE_UNARY_OP:
		// Function-reference default: on_tick: fn||->int = &tick
		if node.Value == "&" && len(node.Children) == 1 && node.Children[0].Type == ahoy.NODE_IDENTIFIER {
			name := node.Children[0].Value
			if gen.userFunctions[name] {
				return gen.funcRefExpr(name)
			}
			return "((AhoyFn){0, 0})"
		}
	case ahoy.NODE_NUMBER:
		return node.Value
	case ahoy.NODE_STRING:
		return fmt.Sprintf("\"%s\"", node.Value)
	case ahoy.NODE_NULL_LITERAL:
		return "NULL"
	case ahoy.NODE_BOOLEAN:
		if node.Value == "true" {
			return "true"
		}
		return "false"
	case ahoy.NODE_CALL:
		// Calls have no meaningful zero value; callers handle them directly.
	case ahoy.NODE_OBJECT_LITERAL:
		// Handle object literal default values like Color{r:10, g:20, b:30, a:255}
		if node.Value != "" {
			// Typed object literal - use mapType to get correct C type
			typeName := gen.mapType(node.Value)
			var builder strings.Builder
			builder.WriteString("(")
			builder.WriteString(typeName)
			builder.WriteString("){")

			first := true
			for _, prop := range node.Children {
				if prop.Type == ahoy.NODE_OBJECT_PROPERTY {
					if !first {
						builder.WriteString(", ")
					}
					builder.WriteString(".")
					builder.WriteString(prop.Value)
					builder.WriteString(" = ")
					if len(prop.Children) > 0 {
						builder.WriteString(gen.generateDefaultValue(prop.Children[0]))
					}
					first = false
				}
			}
			builder.WriteString("}")
			return builder.String()
		}
	case ahoy.NODE_ARRAY_LITERAL:
		// Generate array literal inline
		var builder strings.Builder
		dictName := fmt.Sprintf("arr_%d", gen.dictCounter)
		gen.dictCounter++
		builder.WriteString("({ AhoyArray* ")
		builder.WriteString(dictName)
		builder.WriteString(" = malloc(sizeof(AhoyArray)); ")
		builder.WriteString(dictName)
		builder.WriteString("->length = 0; ")
		builder.WriteString(dictName)
		builder.WriteString("->capacity = 0; ")
		builder.WriteString(dictName)
		builder.WriteString("->data = malloc(0 * sizeof(intptr_t)); ")
		builder.WriteString(dictName)
		builder.WriteString("->types = malloc(0 * sizeof(AhoyValueType)); ")
		builder.WriteString(dictName)
		builder.WriteString("->is_typed = 0; ")
		for _, elem := range node.Children {
			builder.WriteString("ahoy_array_push(")
			builder.WriteString(dictName)
			builder.WriteString(", (intptr_t)")
			builder.WriteString(gen.generateDefaultValue(elem))
			valueType := gen.inferType(elem)
			builder.WriteString(", ")
			builder.WriteString(gen.getAhoyTypeEnum(valueType))
			builder.WriteString("); ")
		}
		builder.WriteString(dictName)
		builder.WriteString("; })")
		return builder.String()
	case ahoy.NODE_DICT_LITERAL:
		// Generate dict literal inline
		var builder strings.Builder
		dictName := fmt.Sprintf("dict_%d", gen.dictCounter)
		gen.dictCounter++
		builder.WriteString("({ HashMap* ")
		builder.WriteString(dictName)
		builder.WriteString(" = createHashMap(16); ")
		for i := 0; i < len(node.Children); i += 2 {
			if i+1 < len(node.Children) {
				key := node.Children[i]
				value := node.Children[i+1]
				builder.WriteString("hashMapPutTyped(")
				builder.WriteString(dictName)
				builder.WriteString(", ")
				builder.WriteString(gen.generateDefaultValue(key))
				builder.WriteString(", (void*)(intptr_t)")
				builder.WriteString(gen.generateDefaultValue(value))
				valueType := gen.inferType(value)
				builder.WriteString(", ")
				builder.WriteString(gen.getAhoyTypeEnum(valueType))
				builder.WriteString("); ")
			}
		}
		builder.WriteString(dictName)
		builder.WriteString("; })")
		return builder.String()
	}
	return ""
}

// Get default value for a type
func (gen *CodeGenerator) getTypeDefault(cType string) string {
	switch cType {
	case "int":
		return "0"
	case "double", "float":
		return "0.0"
	case "char*", "const char*":
		return "\"\""
	case "bool":
		return "false"
	case "Vector2":
		return "(Vector2){.x = 0, .y = 0}"
	case "Color":
		return "(Color){.r = 0, .g = 0, .b = 0, .a = 0}"
	case "AhoyArray*":
		return "({ AhoyArray* arr = malloc(sizeof(AhoyArray)); arr->length = 0; arr->capacity = 0; arr->data = malloc(0 * sizeof(intptr_t)); arr->types = malloc(0 * sizeof(AhoyValueType)); arr->is_typed = 0; arr; })"
	case "HashMap*":
		return "createHashMap(16)"
	default:
		// A pointer type (a struct field that holds a reference) has no
		// value of its own: NULL is its zero.
		if strings.HasSuffix(cType, "*") {
			return "NULL"
		}
		return ""
	}
}

// Generate a nested struct type that inherits fields from parent
func (gen *CodeGenerator) generateNestedStruct(node *ahoy.ASTNode, parentName string, parentFields []*ahoy.ASTNode) {
	typeName := node.Value
	fullTypeName := parentName + "." + typeName // Full name like Card.Assassin
	// Use short name for C type (preserving original behavior)
	cTypeName := capitalizeFirst(typeName) // Assassin for C
	// Also create the full C type name for explicit Parent.Child syntax
	fullCTypeName := capitalizeFirst(parentName) + "_" + capitalizeFirst(typeName) // Card_Assassin

	// Track struct info
	structInfo := &StructInfo{
		Name:   typeName, // Use short name for print output
		Fields: make([]StructField, 0),
	}

	// Build a set of field names defined in the nested type (for override detection)
	nestedFieldNames := make(map[string]bool)
	for _, field := range node.Children {
		nestedFieldNames[field.Value] = true
	}

	gen.structDecls.WriteString("typedef struct {\n")

	// First, include parent fields (skip those overridden by nested type)
	for _, field := range parentFields {
		// Skip if the nested type overrides this field
		if nestedFieldNames[field.Value] {
			continue
		}

		fieldType := gen.mapType(field.DataType)
		gen.structDecls.WriteString("    ")
		gen.structDecls.WriteString(fieldType)
		gen.structDecls.WriteString(" ")
		gen.structDecls.WriteString(field.Value)
		gen.structDecls.WriteString(";\n")

		// Track field info with default value
		defaultValue := ""
		if field.DefaultValue != nil {
			defaultValue = gen.generateDefaultValue(field.DefaultValue)
		} else {
			defaultValue = gen.getTypeDefault(fieldType)
		}

		structInfo.Fields = append(structInfo.Fields, StructField{
			Name:         field.Value,
			Type:         fieldType,
			DefaultValue: defaultValue,
		})
	}

	// Then, add nested type's own fields
	for _, field := range node.Children {
		fieldType := gen.mapType(field.DataType)
		gen.structDecls.WriteString("    ")
		gen.structDecls.WriteString(fieldType)
		gen.structDecls.WriteString(" ")
		gen.structDecls.WriteString(field.Value)
		gen.structDecls.WriteString(";\n")

		// Track field info with default value if present
		defaultValue := ""
		if field.DefaultValue != nil {
			defaultValue = gen.generateDefaultValue(field.DefaultValue)
		} else {
			// Apply type-specific defaults
			defaultValue = gen.getTypeDefault(fieldType)
		}

		structInfo.Fields = append(structInfo.Fields, StructField{
			Name:         field.Value,
			Type:         fieldType,
			DefaultValue: defaultValue,
		})
	}

	// Generate typedef with short name (original behavior)
	gen.structDecls.WriteString("} ")
	gen.structDecls.WriteString(cTypeName)
	gen.structDecls.WriteString(";\n\n")

	// Also generate a typedef alias for the full name syntax
	gen.structDecls.WriteString("typedef ")
	gen.structDecls.WriteString(cTypeName)
	gen.structDecls.WriteString(" ")
	gen.structDecls.WriteString(fullCTypeName)
	gen.structDecls.WriteString(";\n\n")

	// Store struct info with multiple names for lookup
	gen.structs[typeName] = structInfo
	gen.structs[cTypeName] = structInfo
	gen.structs[fullTypeName] = structInfo
	gen.structs[fullCTypeName] = structInfo
}

// Generate method call

// Generate member access
// isDictSizeMember reports whether a member name asks for a collection's entry
// count rather than a key stored in it. A dict answers `length`/`size` with
// HashMap::size; anything else is a key lookup.
func isDictSizeMember(name string) bool {
	return name == "length" || name == "size"
}

func (gen *CodeGenerator) generateMemberAccess(node *ahoy.ASTNode) {
	object := node.Children[0]
	memberName := node.Value

	// Check if this is enum member access (enum_name.MEMBER)
	if object.Type == ahoy.NODE_IDENTIFIER {
		// Check if the identifier is an enum name (try both as-is and lowercase)
		enumName := object.Value
		isEnum := gen.isEnumType(enumName)

		// If not found, try lowercase version
		if !isEnum {
			lowerName := strings.ToLower(string(enumName[0])) + enumName[1:]
			if gen.isEnumType(lowerName) {
				enumName = lowerName
				isEnum = true
			}
		}

		if isEnum {
			// Always use the original enum name (should be lowercase)
			// Double-check that we have the original name
			if !gen.enumOriginalNames[enumName] {
				// This might be a capitalized version, try lowercase
				lowerName := strings.ToLower(string(enumName[0])) + enumName[1:]
				if gen.enumOriginalNames[lowerName] {
					enumName = lowerName
				}
			}

			enumType := gen.enumTypes[enumName]

			// For int enums, use the C enum format: enum_name_MEMBER
			// This is needed for switch cases and constant expressions
			if enumType == "int" {
				gen.output.WriteString(enumName)
				gen.output.WriteString("_")
				gen.output.WriteString(memberName)
				return
			}

			// For other enum types (string, etc.), use struct member access: enum_name.member
			gen.output.WriteString(enumName)
			gen.output.WriteString(".")
			gen.output.WriteString(memberName)
			return
		}
	}

	// Check if object is a HashMap (anonymous object) - need special handling
	objectType := gen.inferType(object)

	// Check if this is JSON object access
	if objectType == "AhoyJSON*" || objectType == "json" {
		// JSON object - use ahoy_json_get
		gen.output.WriteString("ahoy_json_get(")
		gen.generateNodeInternal(object, false)
		gen.output.WriteString(", \"")
		gen.output.WriteString(memberName)
		gen.output.WriteString("\")")
		return
	}

	// A string answers length/count with its character count. The generic path
	// below emitted `s.length` in C, which is not a member of char*.
	if (memberName == "length" || memberName == "count") && gen.isStringExpr(object) {
		gen.stringMethods["length"] = true
		gen.output.WriteString("ahoy_string_length(")
		gen.generateNodeInternal(object, false)
		gen.output.WriteString(")")
		return
	}

	if objectType == "HashMap*" || objectType == "dict" {
		// A dict answers length/size with its entry count. Without this the member
		// was looked up as a key, which printed an empty value for `d.length`.
		if isDictSizeMember(memberName) {
			gen.output.WriteString("(")
			gen.generateNodeInternal(object, false)
			gen.output.WriteString(")->size")
			return
		}
		// Anonymous object stored in HashMap - use hashMapGet
		// Note: returns void*, caller needs to cast appropriately
		gen.output.WriteString("hashMapGet(")
		gen.generateNodeInternal(object, false)
		gen.output.WriteString(", \"")
		gen.output.WriteString(memberName)
		gen.output.WriteString("\")")
		return
	}

	// Special handling for chained array access (2D arrays) with member access
	// e.g., card_grid[0][1].suit -> need to cast the element to proper struct type
	if object.Type == ahoy.NODE_ARRAY_ACCESS && object.Value == "" && len(object.Children) == 2 {
		// This is a chained array access: arr[i][j]
		// We need to determine the element type and cast properly
		innerAccess := object.Children[0]
		outerIndex := object.Children[1]

		// Try to find the nested element type (what the inner arrays contain)
		var elemType string
		if innerAccess.Type == ahoy.NODE_ARRAY_ACCESS && innerAccess.Value != "" {
			// The inner access is grid[i] where grid is the 2D array name
			// Look up what the inner arrays contain
			if et, exists := gen.array2DElementTypes[innerAccess.Value]; exists {
				elemType = et
			}
		}

		if elemType != "" {
			cType := gen.mapType(elemType)
			// Check if it's a struct
			isStruct := false
			if _, exists := gen.structs[elemType]; exists {
				isStruct = true
			} else if _, exists := gen.structs[cType]; exists {
				isStruct = true
			}

			if isStruct {
				// Generate: ((StructType*)((AhoyArray*)inner_access)->data[outer_idx])->member
				gen.output.WriteString("((")
				gen.output.WriteString(cType)
				gen.output.WriteString("*)((AhoyArray*)")
				gen.generateNode(innerAccess)
				gen.output.WriteString(")->data[")
				gen.generateNode(outerIndex)
				gen.output.WriteString("])->")
				gen.output.WriteString(memberName)
				return
			}
		}
	}

	gen.generateNodeInternal(object, false)

	// Check if object is a pointer type (array or struct pointer)
	if objectType == "AhoyArray*" || objectType == "array" ||
		strings.HasPrefix(objectType, "array[") ||
		strings.HasSuffix(objectType, "*") {
		gen.output.WriteString("->")
	} else {
		gen.output.WriteString(".")
	}
	gen.output.WriteString(memberName)
}

// generateStaticMemberAccess handles StructType.#static_field access
func (gen *CodeGenerator) generateStaticMemberAccess(node *ahoy.ASTNode) {
	object := node.Children[0]
	memberName := node.Value

	// Get the struct type name
	structTypeName := ""
	if object.Type == ahoy.NODE_IDENTIFIER {
		structTypeName = object.Value
	}

	if structTypeName == "" {
		// Fallback - just use the identifier
		gen.generateNodeInternal(object, false)
		gen.output.WriteString("_")
		gen.output.WriteString(memberName)
		return
	}

	// Generate the static variable name: StructName_fieldname
	// Use capitalizeFirst to match struct naming convention
	cStructName := capitalizeFirst(structTypeName)
	staticFieldName := fmt.Sprintf("%s_%s", cStructName, memberName)
	gen.output.WriteString(staticFieldName)
}

func (gen *CodeGenerator) generateTypeProperty(node *ahoy.ASTNode) {
	// Generate code to return type string for .type property
	object := node.Children[0]
	objectName := ""

	// Extract object name/identifier
	if object.Type == ahoy.NODE_IDENTIFIER {
		objectName = object.Value
	} else if object.Type == ahoy.NODE_MEMBER_ACCESS {
		// For enum.member.type
		if len(object.Children) > 0 && object.Children[0].Type == ahoy.NODE_IDENTIFIER {
			enumName := object.Children[0].Value
			memberName := object.Value
			if gen.isEnumType(enumName) {
				// Get the member type
				memberKey := fmt.Sprintf("%s.%s", enumName, memberName)
				if memberType, exists := gen.enumMemberTypes[memberKey]; exists {
					ahoyType := gen.cTypeToAhoyType(memberType)
					gen.output.WriteString("\"")
					gen.output.WriteString(ahoyType)
					gen.output.WriteString("\"")
					return
				}
			}
		}
	}

	// Check if this is an enum type itself (enum.type)
	if object.Type == ahoy.NODE_IDENTIFIER && gen.isEnumType(objectName) {
		if enumType, exists := gen.enumTypes[objectName]; exists {
			// For mixed enums, just print "enum"
			if enumType == "mixed" || enumType == "" {
				gen.output.WriteString("\"enum\"")
			} else {
				gen.output.WriteString("\"enum:")
				gen.output.WriteString(enumType)
				gen.output.WriteString("\"")
			}
			return
		}
	}

	// Generate inline expression that returns type string
	gen.output.WriteString("({")
	gen.output.WriteString("char* __type_str = malloc(64); ")

	// Check variable type to determine how to get type info
	varType := gen.inferType(object)

	if varType == "array" || varType == "AhoyArray*" || strings.HasPrefix(varType, "array[") {
		// Array type - check if typed
		gen.output.WriteString("if (")
		gen.output.WriteString(objectName)
		gen.output.WriteString(" != NULL && ")
		gen.output.WriteString(objectName)
		gen.output.WriteString("->is_typed) { ")
		gen.output.WriteString("const char* elem_type = ahoy_type_enum_to_string(")
		gen.output.WriteString(objectName)
		gen.output.WriteString("->element_type); ")
		gen.output.WriteString("sprintf(__type_str, \"array[%s]\", elem_type); ")
		gen.output.WriteString("} else { ")
		gen.output.WriteString("strcpy(__type_str, \"array\"); ")
		gen.output.WriteString("} ")
	} else if varType == "dict" || varType == "HashMap*" {
		// Dict type - for now just return "dict"
		// TODO: Add typed dict support
		gen.output.WriteString("strcpy(__type_str, \"dict\"); ")
	} else {
		// Other types - convert C type back to Ahoy type name
		ahoyType := gen.cTypeToAhoyType(varType)
		gen.output.WriteString("strcpy(__type_str, \"")
		gen.output.WriteString(ahoyType)
		gen.output.WriteString("\"); ")
	}

	gen.output.WriteString("__type_str; ")
	gen.output.WriteString("})")
}

// cTypeToAhoyType converts C type names back to Ahoy type names
func (gen *CodeGenerator) cTypeToAhoyType(cType string) string {
	switch cType {
	case "char*":
		return "string"
	case "int":
		return "int"
	case "double", "float":
		return "float"
	case "bool":
		return "bool"
	case "AhoyArray*":
		return "array"
	case "HashMap*":
		return "dict"
	default:
		if strings.HasPrefix(cType, "array[") {
			return cType // Already in Ahoy format
		}
		return cType
	}
}

// Helper function to convert AhoyValueType enum to string
func (gen *CodeGenerator) writeTypeEnumToStringHelper() {
	gen.funcDecls.WriteString("const char* ahoy_type_enum_to_string(AhoyValueType type) {\n")
	gen.funcDecls.WriteString("    switch(type) {\n")
	gen.funcDecls.WriteString("        case AHOY_TYPE_INT: return \"int\";\n")
	gen.funcDecls.WriteString("        case AHOY_TYPE_STRING: return \"string\";\n")
	gen.funcDecls.WriteString("        case AHOY_TYPE_FLOAT: return \"float\";\n")
	gen.funcDecls.WriteString("        case AHOY_TYPE_CHAR: return \"char\";\n")
	gen.funcDecls.WriteString("        case AHOY_TYPE_STRUCT: return \"struct\";\n")
	gen.funcDecls.WriteString("        default: return \"unknown\";\n")
	gen.funcDecls.WriteString("    }\n")
	gen.funcDecls.WriteString("}\n\n")
}

// Generate signal handler for crash reporting.
//
// Generated code records the current Ahoy file/line/function in the globals
// below before every statement (debug builds; see emitStatementLocation). The
// handler reads them back, so a segfault reports the exact Ahoy location
// instead of a generic message. All handler output uses write(), never
// fprintf/malloc, because almost nothing is async-signal-safe. After
// reporting, the signal is re-raised with default disposition, so the process
// still dies by signal (exit status 139 for SIGSEGV, core dumps intact).
func (gen *CodeGenerator) getSignalHandler() string {
	return `// Crash-location tracking: generated code stores the current Ahoy file/line/
// function here before every statement (debug builds only). Volatile so the C
// compiler can neither eliminate the stores nor reorder them past each other.
// NOTE: these are process-global, so a crash in a job thread may report the
// wrong thread's last statement. Main-thread crashes (the common case) are exact.
const char* volatile __ahoy_file = "";
volatile int __ahoy_line = 0;
const char* volatile __ahoy_func = "";

#include <signal.h>
#include <stdlib.h>
#include <unistd.h>
#include <string.h>
#include <stdint.h>
#ifndef _WIN32
#include <ucontext.h>
#endif

// The Windows SDK has no glibc FPE_* codes (MSVC/mingw headers): give them
// the C standard values so cross builds compile (same fallback bell's
// engine/glue.h uses). Other targets keep their own macros. The Windows
// crash path always passes fpe=0, so these values never fire there.
#ifndef FPE_INTDIV
#define FPE_INTDIV 1
#endif
#ifndef FPE_INTOVF
#define FPE_INTOVF 2
#endif

static void ahoy_crash_write(const char* s) {
    size_t n = 0;
    size_t off = 0;
    ssize_t w;
    while (s[n] != '\0') n++;
    while (off < n) {
        w = write(STDERR_FILENO, s + off, n - off);
        if (w <= 0) return;
        off += (size_t)w;
    }
}

static void ahoy_crash_write_long(long v) {
    char buf[24];
    unsigned long u;
    int neg = 0;
    int i = 0;
    int a, b;
    char t;
    size_t off = 0;
    ssize_t w;
    if (v < 0) { neg = 1; u = (unsigned long)(-(v + 1)) + 1UL; }
    else { u = (unsigned long)v; }
    if (u == 0) buf[i++] = '0';
    while (u > 0 && i < 23) { buf[i++] = (char)('0' + (u % 10)); u /= 10; }
    if (neg && i < 23) buf[i++] = '-';
    for (a = 0, b = i - 1; a < b; a++, b--) { t = buf[a]; buf[a] = buf[b]; buf[b] = t; }
    while (off < (size_t)i) {
        w = write(STDERR_FILENO, buf + off, (size_t)i - off);
        if (w <= 0) return;
        off += (size_t)w;
    }
}

static void ahoy_crash_write_hex(uintptr_t v) {
    static const char digits[] = "0123456789abcdef";
    char buf[16];
    int i = 0;
    int a, b;
    char t;
    size_t off = 0;
    ssize_t w;
    if (v == 0) { ahoy_crash_write("0x0"); return; }
    while (v > 0 && i < 16) { buf[i++] = digits[v & 0xF]; v >>= 4; }
    ahoy_crash_write("0x");
    for (a = 0, b = i - 1; a < b; a++, b--) { t = buf[a]; buf[a] = buf[b]; buf[b] = t; }
    while (off < (size_t)i) {
        w = write(STDERR_FILENO, buf + off, (size_t)i - off);
        if (w <= 0) return;
        off += (size_t)w;
    }
}

// have_addr: si_addr available. rw: 1 = write fault, 0 = read fault,
// 2 = permission fault (SEGV_ACCERR, often a write to read-only memory),
// -1 = unknown. fpe: si_code for SIGFPE (FPE_INTDIV etc.), 0 otherwise.
#if defined(__linux__)
/* Debug-only C backtrace (AHOY_CRASH_BACKTRACE=1). Declared here so the
 * generated TU does not need execinfo.h on older toolchains. */
extern int backtrace(void**, int);
extern void backtrace_symbols_fd(void* const*, int, int);
#endif

static void ahoy_report_crash(int sig, int have_addr, uintptr_t addr, int rw, int fpe) {
    const char* file = (const char*)__ahoy_file;
    int line = __ahoy_line;
    const char* func = (const char*)__ahoy_func;
    ahoy_crash_write("\n========================================\n");
    ahoy_crash_write("  Ahoy Program Crashed (");
    switch (sig) {
        case SIGSEGV: ahoy_crash_write("SIGSEGV"); break;
        case SIGABRT: ahoy_crash_write("SIGABRT"); break;
        case SIGFPE: ahoy_crash_write("SIGFPE"); break;
        case SIGILL: ahoy_crash_write("SIGILL"); break;
#ifdef SIGBUS
        case SIGBUS: ahoy_crash_write("SIGBUS"); break;
#endif
        default: ahoy_crash_write("signal "); ahoy_crash_write_long(sig); break;
    }
    ahoy_crash_write(")\n========================================\n\n");
    if (line > 0 && file[0] != '\0') {
        ahoy_crash_write("  Location: ");
        ahoy_crash_write(file);
        ahoy_crash_write(":");
        ahoy_crash_write_long(line);
        if (func[0] != '\0') {
            ahoy_crash_write(" in ");
            ahoy_crash_write(func);
        }
        ahoy_crash_write("\n");
    } else {
        ahoy_crash_write("  Location: (before any tracked Ahoy statement -- likely inside a C library)\n");
    }
    if (sig == SIGSEGV
#ifdef SIGBUS
        || sig == SIGBUS
#endif
    ) {
        ahoy_crash_write("  Fault: ");
        if (rw == 1) ahoy_crash_write("write to ");
        else if (rw == 0) ahoy_crash_write("read of ");
        else ahoy_crash_write("access to ");
        if (have_addr) {
            ahoy_crash_write("address ");
            ahoy_crash_write_hex(addr);
            if (rw == 2) {
                ahoy_crash_write(" -- permission fault (often a write to read-only memory)");
            } else if (addr < 0x1000) {
                ahoy_crash_write(" -- null pointer dereference");
            } else if (addr < 0x10000) {
                ahoy_crash_write(" -- near-null pointer (small offset from null)");
            } else {
                ahoy_crash_write(" -- unmapped or freed memory");
            }
        } else {
            ahoy_crash_write("unmapped memory");
        }
        ahoy_crash_write("\n");
    } else if (sig == SIGABRT) {
        ahoy_crash_write("  Fault: abort() called -- failed assertion or explicit abort\n");
    } else if (sig == SIGFPE) {
        ahoy_crash_write("  Fault: ");
        if (fpe == FPE_INTDIV) ahoy_crash_write("integer division by zero\n");
        else if (fpe == FPE_INTOVF) ahoy_crash_write("integer overflow\n");
#ifdef FPE_FLTDIV
        else if (fpe == FPE_FLTDIV) ahoy_crash_write("floating-point division by zero\n");
#endif
        else ahoy_crash_write("arithmetic fault\n");
    } else if (sig == SIGILL) {
        ahoy_crash_write("  Fault: illegal instruction -- corrupted code path or bad jump\n");
    }
    ahoy_crash_write("\n  Tips:\n");
    ahoy_crash_write("  - Check array accesses are within bounds\n");
    ahoy_crash_write("  - Ensure variables are initialized before use\n");
    ahoy_crash_write("  - Verify pointers are not null\n");
#if defined(__linux__)
    if (getenv("AHOY_CRASH_BACKTRACE") != NULL) {
        void* bt[32];
        int n = backtrace(bt, 32);
        ahoy_crash_write("\n  C backtrace:\n");
        backtrace_symbols_fd(bt, n, STDERR_FILENO);
    }
#endif
    ahoy_crash_write("\n========================================\n");
}

#ifndef _WIN32
static void ahoy_signal_handler(int sig, siginfo_t* info, void* uctx) {
    static volatile sig_atomic_t entered = 0;
    struct sigaction sa;
    int have_addr = 0;
    int rw = -1;
    int fpe = 0;
    uintptr_t addr = 0;
    (void)uctx;
    if (entered) _exit(134);
    entered = 1;
    if ((sig == SIGSEGV
#ifdef SIGBUS
        || sig == SIGBUS
#endif
    ) && info != 0) {
        addr = (uintptr_t)info->si_addr;
        have_addr = 1;
#if defined(__linux__) && defined(__x86_64__)
#  ifdef REG_ERR
        if (uctx != 0) {
            ucontext_t* uc = (ucontext_t*)uctx;
            rw = (uc->uc_mcontext.gregs[REG_ERR] & 2) ? 1 : 0;
        }
#  endif
#endif
        if (rw < 0 && info->si_code == SEGV_ACCERR) rw = 2;
    }
    if (sig == SIGFPE && info != 0) fpe = info->si_code;
    ahoy_report_crash(sig, have_addr, addr, rw, fpe);
    memset(&sa, 0, sizeof(sa));
    sa.sa_handler = SIG_DFL;
    sigemptyset(&sa.sa_mask);
    sigaction(sig, &sa, 0);
    raise(sig);
    _exit(134);
}

void ahoy_setup_signal_handlers(void) {
    struct sigaction sa;
    memset(&sa, 0, sizeof(sa));
    sigemptyset(&sa.sa_mask);
    sa.sa_sigaction = ahoy_signal_handler;
    sa.sa_flags = SA_SIGINFO;
    sigaction(SIGSEGV, &sa, 0);
    sigaction(SIGABRT, &sa, 0);
    sigaction(SIGFPE, &sa, 0);
    sigaction(SIGILL, &sa, 0);
#ifdef SIGBUS
    sigaction(SIGBUS, &sa, 0);
#endif
}
#else
// Windows has no sigaction/siginfo: still report the Ahoy location.
static void ahoy_signal_handler(int sig) {
    static volatile sig_atomic_t entered = 0;
    if (entered) _exit(134);
    entered = 1;
    ahoy_report_crash(sig, 0, 0, -1, 0);
    signal(sig, SIG_DFL);
    raise(sig);
    _exit(134);
}

void ahoy_setup_signal_handlers(void) {
    signal(SIGSEGV, ahoy_signal_handler);
    signal(SIGABRT, ahoy_signal_handler);
    signal(SIGFPE, ahoy_signal_handler);
    signal(SIGILL, ahoy_signal_handler);
}
#endif
`
}

// Generate array helper functions
func (gen *CodeGenerator) writeArrayHelperFunctions() {
	// Note: AhoyArray structure is now defined in the header section

	if gen.useSoa {
		gen.funcForwardDecls.WriteString("AhoyArray* ahoy_soa_empty(AhoyValueType t);\n")
		gen.funcDecls.WriteString("AhoyArray* ahoy_soa_empty(AhoyValueType t) {\n")
		gen.funcDecls.WriteString("    AhoyArray* a = malloc(sizeof(AhoyArray));\n")
		gen.funcDecls.WriteString("    a->length = 0; a->capacity = 0; a->data = NULL; a->types = NULL;\n")
		gen.funcDecls.WriteString("    a->is_typed = 1; a->element_type = t;\n")
		gen.funcDecls.WriteString("    return a;\n")
		gen.funcDecls.WriteString("}\n\n")

		// Flat growable columns for struct:soa. Each owns its data; push
		// doubles the capacity. Numeric and struct columns hold values;
		// string columns own duplicated char* pieces.
		for _, c := range []struct{ name, ctype, dataType string }{
			{"f64", "AhoyColF64", "double"},
			{"f32", "AhoyColF32", "float"},
			{"i32", "AhoyColI32", "int32_t"},
		} {
			gen.funcForwardDecls.WriteString(c.ctype + "* ahoy_col_" + c.name + "_new(void);\n")
			gen.funcForwardDecls.WriteString("void ahoy_col_" + c.name + "_push(" + c.ctype + "* c, " + c.dataType + " v);\n")
			gen.funcDecls.WriteString(c.ctype + "* ahoy_col_" + c.name + "_new(void) { return (" + c.ctype + "*)calloc(1, sizeof(" + c.ctype + ")); }\n")
			gen.funcDecls.WriteString("void ahoy_col_" + c.name + "_push(" + c.ctype + "* c, " + c.dataType + " v) {\n")
			gen.funcDecls.WriteString("    if (c == NULL) return;\n")
			gen.funcDecls.WriteString("    if (c->length >= c->capacity) { int __nc = c->capacity ? c->capacity * 2 : 16; c->data = (" + c.dataType + "*)realloc(c->data, (size_t)__nc * sizeof(" + c.dataType + ")); c->capacity = __nc; }\n")
			gen.funcDecls.WriteString("    c->data[c->length++] = (" + c.dataType + ")v;\n")
			gen.funcDecls.WriteString("}\n\n")
		}

		// String columns own their pieces, so push duplicates and clear
		// releases them before resetting length.
		gen.funcForwardDecls.WriteString("AhoyColStr* ahoy_col_str_new(void);\n")
		gen.funcForwardDecls.WriteString("void ahoy_col_str_push(AhoyColStr* c, const char* v);\n")
		gen.funcForwardDecls.WriteString("void ahoy_col_str_clear(AhoyColStr* c);\n")
		gen.funcForwardDecls.WriteString("void ahoy_col_str_destroy(AhoyColStr* c);\n")
		gen.funcDecls.WriteString("AhoyColStr* ahoy_col_str_new(void) { return (AhoyColStr*)calloc(1, sizeof(AhoyColStr)); }\n")
		gen.funcDecls.WriteString("void ahoy_col_str_push(AhoyColStr* c, const char* v) {\n")
		gen.funcDecls.WriteString("    if (c == NULL) return;\n")
		gen.funcDecls.WriteString("    if (c->length >= c->capacity) { int __nc = c->capacity ? c->capacity * 2 : 16; c->data = (char**)realloc(c->data, (size_t)__nc * sizeof(char*)); c->capacity = __nc; }\n")
		gen.funcDecls.WriteString("    c->data[c->length++] = v ? strdup(v) : NULL;\n")
		gen.funcDecls.WriteString("}\n")
		gen.funcDecls.WriteString("void ahoy_col_str_clear(AhoyColStr* c) {\n")
		gen.funcDecls.WriteString("    if (c == NULL) return;\n")
		gen.funcDecls.WriteString("    for (int __i = 0; __i < c->length; __i++) { if (c->data[__i]) free(c->data[__i]); c->data[__i] = NULL; }\n")
		gen.funcDecls.WriteString("    c->length = 0;\n")
		gen.funcDecls.WriteString("}\n")
		gen.funcDecls.WriteString("void ahoy_col_str_destroy(AhoyColStr* c) {\n")
		gen.funcDecls.WriteString("    if (c == NULL) return;\n")
		gen.funcDecls.WriteString("    ahoy_col_str_clear(c); free(c->data); free(c);\n")
		gen.funcDecls.WriteString("}\n\n")

		// Struct columns are generated per element type. Values live in
		// the column directly; the column owns the data buffer only.
		elems := make([]string, 0, len(gen.soaColTypes))
		for elem := range gen.soaColTypes {
			elems = append(elems, elem)
		}
		sort.Strings(elems)
		for _, elem := range elems {
			ct := gen.soaColTypes[elem]
			ident := cIdent(elem)
			ctype := "AhoyCol_" + ident
			gen.funcForwardDecls.WriteString(ctype + "* ahoy_col_" + ident + "_new(void);\n")
			gen.funcForwardDecls.WriteString("void ahoy_col_" + ident + "_push(" + ctype + "* c, " + ct + " v);\n")
			gen.funcDecls.WriteString(ctype + "* ahoy_col_" + ident + "_new(void) { return (" + ctype + "*)calloc(1, sizeof(" + ctype + ")); }\n")
			gen.funcDecls.WriteString("void ahoy_col_" + ident + "_push(" + ctype + "* c, " + ct + " v) {\n")
			gen.funcDecls.WriteString("    if (c == NULL) return;\n")
			gen.funcDecls.WriteString("    if (c->length >= c->capacity) { int __nc = c->capacity ? c->capacity * 2 : 16; c->data = (" + ct + "*)realloc(c->data, (size_t)__nc * sizeof(" + ct + ")); c->capacity = __nc; }\n")
			gen.funcDecls.WriteString("    c->data[c->length++] = v;\n")
			gen.funcDecls.WriteString("}\n\n")
		}
	}

	if len(gen.arrayMethods) == 0 {
		return
	}

	gen.includes["time.h"] = true // For shuffle

	// Use stdlib definitions for standard array methods
	stdlibMethods := []string{"length", "push", "pop", "total", "has", "sort", "sort_strings", "reverse", "shuffle", "pick", "fill", "remove"}
	for _, method := range stdlibMethods {
		if gen.arrayMethods[method] {
			if stdlibFunc, ok := ArrayMethods[method]; ok {
				gen.funcDecls.WriteString(stdlibFunc.Code)
				gen.funcDecls.WriteString("\n")
			}
		}
	}

	// print_array helper - formats array for printing with type support
	if gen.arrayMethods["print_array"] {
		gen.funcForwardDecls.WriteString("char* print_array_helper(AhoyArray* arr);\n")
		gen.funcDecls.WriteString("char* print_array_helper(AhoyArray* arr) {\n")
		gen.funcDecls.WriteString("    if (arr == NULL || arr->length == 0) return strdup(\"[]\");\n")
		gen.funcDecls.WriteString("    char* buffer = malloc(4096);\n")
		gen.funcDecls.WriteString("    int offset = 0;\n")
		gen.funcDecls.WriteString("    offset += sprintf(buffer + offset, \"[\");\n")
		gen.funcDecls.WriteString("    for (int i = 0; i < arr->length; i++) {\n")
		gen.funcDecls.WriteString("        if (i > 0) offset += sprintf(buffer + offset, \", \");\n")
		gen.funcDecls.WriteString("        switch (arr->types[i]) {\n")
		gen.funcDecls.WriteString("            case AHOY_TYPE_INT:\n")
		gen.funcDecls.WriteString("                offset += sprintf(buffer + offset, \"%d\", (int)arr->data[i]);\n")
		gen.funcDecls.WriteString("                break;\n")
		gen.funcDecls.WriteString("            case AHOY_TYPE_FLOAT:\n")
		gen.funcDecls.WriteString("                offset += sprintf(buffer + offset, \"%f\", *((double*)(intptr_t)arr->data[i]));\n")
		gen.funcDecls.WriteString("                break;\n")
		gen.funcDecls.WriteString("            case AHOY_TYPE_STRING:\n")
		gen.funcDecls.WriteString("                offset += sprintf(buffer + offset, \"\\\"%s\\\"\", (char*)(intptr_t)arr->data[i]);\n")
		gen.funcDecls.WriteString("                break;\n")
		gen.funcDecls.WriteString("            case AHOY_TYPE_CHAR:\n")
		gen.funcDecls.WriteString("                offset += sprintf(buffer + offset, \"'%c'\", (char)arr->data[i]);\n")
		gen.funcDecls.WriteString("                break;\n")
		gen.funcDecls.WriteString("        }\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    offset += sprintf(buffer + offset, \"]\");\n")
		gen.funcDecls.WriteString("    return buffer;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// print_buffer helper - formats buffer[f32] for printing
	if gen.arrayMethods["print_buffer"] {
		gen.funcForwardDecls.WriteString("char* print_buffer_helper(AhoyBufferF32* b);\n")
		gen.funcDecls.WriteString("char* print_buffer_helper(AhoyBufferF32* b) {\n")
		gen.funcDecls.WriteString("    if (b == NULL || b->length == 0) return strdup(\"[]\");\n")
		gen.funcDecls.WriteString("    char* buffer = malloc(4096);\n")
		gen.funcDecls.WriteString("    int offset = 0;\n")
		gen.funcDecls.WriteString("    offset += sprintf(buffer + offset, \"[\");\n")
		gen.funcDecls.WriteString("    for (int i = 0; i < b->length; i++) {\n")
		gen.funcDecls.WriteString("        if (i > 0) offset += sprintf(buffer + offset, \", \");\n")
		gen.funcDecls.WriteString("        offset += sprintf(buffer + offset, \"%g\", b->data[i]);\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    offset += sprintf(buffer + offset, \"]\");\n")
		gen.funcDecls.WriteString("    return buffer;\n")
		gen.funcDecls.WriteString("}\n\n")
		gen.funcForwardDecls.WriteString("char* print_buffer_int_helper(AhoyBufferI32* b);\n")
		gen.funcDecls.WriteString("char* print_buffer_int_helper(AhoyBufferI32* b) {\n")
		gen.funcDecls.WriteString("    if (b == NULL || b->length == 0) return strdup(\"[]\");\n")
		gen.funcDecls.WriteString("    char* buffer = malloc(4096);\n")
		gen.funcDecls.WriteString("    int offset = 0;\n")
		gen.funcDecls.WriteString("    offset += sprintf(buffer + offset, \"[\");\n")
		gen.funcDecls.WriteString("    for (int i = 0; i < b->length; i++) {\n")
		gen.funcDecls.WriteString("        if (i > 0) offset += sprintf(buffer + offset, \", \");\n")
		gen.funcDecls.WriteString("        offset += sprintf(buffer + offset, \"%d\", (int)b->data[i]);\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    offset += sprintf(buffer + offset, \"]\");\n")
		gen.funcDecls.WriteString("    return buffer;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// print_string_array helper - formats string array for printing
	if gen.arrayMethods["print_string_array"] {
		gen.funcForwardDecls.WriteString("char* print_string_array_helper(AhoyArray* arr);\n")
		gen.funcDecls.WriteString("char* print_string_array_helper(AhoyArray* arr) {\n")
		gen.funcDecls.WriteString("    if (arr == NULL || arr->length == 0) return strdup(\"[]\");\n")
		gen.funcDecls.WriteString("    char* buffer = malloc(4096);\n")
		gen.funcDecls.WriteString("    int offset = 0;\n")
		gen.funcDecls.WriteString("    offset += sprintf(buffer + offset, \"[\");\n")
		gen.funcDecls.WriteString("    for (int i = 0; i < arr->length; i++) {\n")
		gen.funcDecls.WriteString("        if (i > 0) offset += sprintf(buffer + offset, \", \");\n")
		gen.funcDecls.WriteString("        char* str = (char*)(intptr_t)arr->data[i];\n")
		gen.funcDecls.WriteString("        offset += sprintf(buffer + offset, \"\\\"%s\\\"\", str);\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    offset += sprintf(buffer + offset, \"]\");\n")
		gen.funcDecls.WriteString("    return buffer;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// bytes framing (little-endian): [u32 count][u8 lane][payload].
	// lane 0 is float32 elements, lane 1 int32 elements. ahoy_bytes_valid
	// verifies framing exactly before anything is built: short image,
	// count/length mismatch, bad lane tag, non-int tags, out-of-range
	// bytes, or absurd counts fail closed, so a corrupt or hostile image
	// is an empty buffer (and false), never a wild reference. Readers
	// additionally require their own lane, so a cross-lane load fails
	// closed too. Float/int bytes are the host's own LE encoding (every
	// target is LE); the format is a same-platform save image, not
	// portable interchange.
	if gen.arrayMethods["bytes"] {
		gen.funcDecls.WriteString("int ahoy_bytes_valid(AhoyArray* a, unsigned* countOut, unsigned* laneOut) {\n")
		gen.funcDecls.WriteString("    unsigned count, i, lane;\n")
		gen.funcDecls.WriteString("    if (!a || !a->data || !a->types || a->length < 5) return 0;\n")
		gen.funcDecls.WriteString("    for (i = 0; i < 5; i++) {\n")
		gen.funcDecls.WriteString("        if (a->types[i] != AHOY_TYPE_INT) return 0;\n")
		gen.funcDecls.WriteString("        if (a->data[i] < 0 || a->data[i] > 255) return 0;\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    count = (unsigned)(a->data[0] & 0xff) | ((unsigned)(a->data[1] & 0xff) << 8) |\n")
		gen.funcDecls.WriteString("            ((unsigned)(a->data[2] & 0xff) << 16) | ((unsigned)(a->data[3] & 0xff) << 24);\n")
		gen.funcDecls.WriteString("    lane = (unsigned)(a->data[4] & 0xff);\n")
		gen.funcDecls.WriteString("    if (lane > 1) return 0;\n")
		gen.funcDecls.WriteString("    if (count > 8388608u) return 0;\n")
		gen.funcDecls.WriteString("    if ((unsigned)a->length != 5u + count * 4u) return 0;\n")
		gen.funcDecls.WriteString("    for (i = 5; i < (unsigned)a->length; i++) {\n")
		gen.funcDecls.WriteString("        if (a->types[i] != AHOY_TYPE_INT) return 0;\n")
		gen.funcDecls.WriteString("        if (a->data[i] < 0 || a->data[i] > 255) return 0;\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    if (countOut) *countOut = count;\n")
		gen.funcDecls.WriteString("    if (laneOut) *laneOut = lane;\n")
		gen.funcDecls.WriteString("    return 1;\n")
		gen.funcDecls.WriteString("}\n\n")
		gen.funcForwardDecls.WriteString("AhoyArray* ahoy_buffer_to_bytes(AhoyBufferF32* b);\n")
		gen.funcDecls.WriteString("AhoyArray* ahoy_buffer_to_bytes(AhoyBufferF32* b) {\n")
		gen.funcDecls.WriteString("    AhoyArray* arr = (AhoyArray*)malloc(sizeof(AhoyArray));\n")
		gen.funcDecls.WriteString("    int n = (b && b->length > 0) ? b->length : 0;\n")
		gen.funcDecls.WriteString("    int cap = 5 + n * 4, i, k;\n")
		gen.funcDecls.WriteString("    unsigned u;\n")
		gen.funcDecls.WriteString("    float f;\n")
		gen.funcDecls.WriteString("    arr->length = 0;\n")
		gen.funcDecls.WriteString("    arr->capacity = cap;\n")
		gen.funcDecls.WriteString("    arr->data = (intptr_t*)malloc((size_t)cap * sizeof(intptr_t));\n")
		gen.funcDecls.WriteString("    arr->types = (AhoyValueType*)malloc((size_t)cap * sizeof(AhoyValueType));\n")
		gen.funcDecls.WriteString("    arr->is_typed = 1;\n")
		gen.funcDecls.WriteString("    arr->element_type = AHOY_TYPE_INT;\n")
		gen.funcDecls.WriteString("    for (k = 0; k < 4; k++) { arr->data[arr->length] = (n >> (8 * k)) & 0xff; arr->types[arr->length] = AHOY_TYPE_INT; arr->length++; }\n")
		gen.funcDecls.WriteString("    arr->data[arr->length] = 0; arr->types[arr->length] = AHOY_TYPE_INT; arr->length++;\n")
		gen.funcDecls.WriteString("    for (i = 0; i < n; i++) {\n")
		gen.funcDecls.WriteString("        f = b->data[i];\n")
		gen.funcDecls.WriteString("        memcpy(&u, &f, 4);\n")
		gen.funcDecls.WriteString("        for (k = 0; k < 4; k++) { arr->data[arr->length] = (intptr_t)((u >> (8 * k)) & 0xff); arr->types[arr->length] = AHOY_TYPE_INT; arr->length++; }\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    return arr;\n")
		gen.funcDecls.WriteString("}\n\n")
		gen.funcForwardDecls.WriteString("AhoyArray* ahoy_buffer_int_to_bytes(AhoyBufferI32* b);\n")
		gen.funcDecls.WriteString("AhoyArray* ahoy_buffer_int_to_bytes(AhoyBufferI32* b) {\n")
		gen.funcDecls.WriteString("    AhoyArray* arr = (AhoyArray*)malloc(sizeof(AhoyArray));\n")
		gen.funcDecls.WriteString("    int n = (b && b->length > 0) ? b->length : 0;\n")
		gen.funcDecls.WriteString("    int cap = 5 + n * 4, i, k;\n")
		gen.funcDecls.WriteString("    unsigned u;\n")
		gen.funcDecls.WriteString("    int32_t v;\n")
		gen.funcDecls.WriteString("    arr->length = 0;\n")
		gen.funcDecls.WriteString("    arr->capacity = cap;\n")
		gen.funcDecls.WriteString("    arr->data = (intptr_t*)malloc((size_t)cap * sizeof(intptr_t));\n")
		gen.funcDecls.WriteString("    arr->types = (AhoyValueType*)malloc((size_t)cap * sizeof(AhoyValueType));\n")
		gen.funcDecls.WriteString("    arr->is_typed = 1;\n")
		gen.funcDecls.WriteString("    arr->element_type = AHOY_TYPE_INT;\n")
		gen.funcDecls.WriteString("    for (k = 0; k < 4; k++) { arr->data[arr->length] = (n >> (8 * k)) & 0xff; arr->types[arr->length] = AHOY_TYPE_INT; arr->length++; }\n")
		gen.funcDecls.WriteString("    arr->data[arr->length] = 1; arr->types[arr->length] = AHOY_TYPE_INT; arr->length++;\n")
		gen.funcDecls.WriteString("    for (i = 0; i < n; i++) {\n")
		gen.funcDecls.WriteString("        v = b->data[i];\n")
		gen.funcDecls.WriteString("        memcpy(&u, &v, 4);\n")
		gen.funcDecls.WriteString("        for (k = 0; k < 4; k++) { arr->data[arr->length] = (intptr_t)((u >> (8 * k)) & 0xff); arr->types[arr->length] = AHOY_TYPE_INT; arr->length++; }\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    return arr;\n")
		gen.funcDecls.WriteString("}\n\n")
		gen.funcForwardDecls.WriteString("AhoyBufferF32* ahoy_buffer_from_bytes(AhoyArray* a);\n")
		gen.funcDecls.WriteString("AhoyBufferF32* ahoy_buffer_from_bytes(AhoyArray* a) {\n")
		gen.funcDecls.WriteString("    unsigned count = 0, lane = 0, i;\n")
		gen.funcDecls.WriteString("    AhoyBufferF32* out = (AhoyBufferF32*)calloc(1, sizeof(AhoyBufferF32));\n")
		gen.funcDecls.WriteString("    out->length = 0;\n")
		gen.funcDecls.WriteString("    if (!ahoy_bytes_valid(a, &count, &lane) || lane != 0) return out;\n")
		gen.funcDecls.WriteString("    if (count == 0) return out;\n")
		gen.funcDecls.WriteString("    out = (AhoyBufferF32*)realloc(out, sizeof(AhoyBufferF32) + (size_t)count * sizeof(float));\n")
		gen.funcDecls.WriteString("    for (i = 0; i < count; i++) {\n")
		gen.funcDecls.WriteString("        unsigned u = (unsigned)(a->data[5 + i * 4] & 0xff) | ((unsigned)(a->data[5 + i * 4 + 1] & 0xff) << 8) |\n")
		gen.funcDecls.WriteString("                ((unsigned)(a->data[5 + i * 4 + 2] & 0xff) << 16) | ((unsigned)(a->data[5 + i * 4 + 3] & 0xff) << 24);\n")
		gen.funcDecls.WriteString("        float f;\n")
		gen.funcDecls.WriteString("        memcpy(&f, &u, 4);\n")
		gen.funcDecls.WriteString("        out->data[i] = f;\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    out->length = (int)count;\n")
		gen.funcDecls.WriteString("    return out;\n")
		gen.funcDecls.WriteString("}\n\n")
		gen.funcForwardDecls.WriteString("AhoyBufferI32* ahoy_buffer_int_from_bytes(AhoyArray* a);\n")
		gen.funcDecls.WriteString("AhoyBufferI32* ahoy_buffer_int_from_bytes(AhoyArray* a) {\n")
		gen.funcDecls.WriteString("    unsigned count = 0, lane = 0, i;\n")
		gen.funcDecls.WriteString("    AhoyBufferI32* out = (AhoyBufferI32*)calloc(1, sizeof(AhoyBufferI32));\n")
		gen.funcDecls.WriteString("    out->length = 0;\n")
		gen.funcDecls.WriteString("    if (!ahoy_bytes_valid(a, &count, &lane) || lane != 1) return out;\n")
		gen.funcDecls.WriteString("    if (count == 0) return out;\n")
		gen.funcDecls.WriteString("    out = (AhoyBufferI32*)realloc(out, sizeof(AhoyBufferI32) + (size_t)count * sizeof(int32_t));\n")
		gen.funcDecls.WriteString("    for (i = 0; i < count; i++) {\n")
		gen.funcDecls.WriteString("        unsigned u = (unsigned)(a->data[5 + i * 4] & 0xff) | ((unsigned)(a->data[5 + i * 4 + 1] & 0xff) << 8) |\n")
		gen.funcDecls.WriteString("                ((unsigned)(a->data[5 + i * 4 + 2] & 0xff) << 16) | ((unsigned)(a->data[5 + i * 4 + 3] & 0xff) << 24);\n")
		gen.funcDecls.WriteString("        int32_t v;\n")
		gen.funcDecls.WriteString("        memcpy(&v, &u, 4);\n")
		gen.funcDecls.WriteString("        out->data[i] = v;\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    out->length = (int)count;\n")
		gen.funcDecls.WriteString("    return out;\n")
		gen.funcDecls.WriteString("}\n\n")
		gen.funcForwardDecls.WriteString("int ahoy_buffer_from_bytes_ok(AhoyArray* a);\n")
		gen.funcDecls.WriteString("int ahoy_buffer_from_bytes_ok(AhoyArray* a) {\n")
		gen.funcDecls.WriteString("    return ahoy_bytes_valid(a, 0, 0);\n")
		gen.funcDecls.WriteString("}\n\n")
	}
}

// Generate built-in type helpers (always available)
func (gen *CodeGenerator) writeBuiltinTypeHelpers() {
	// Note: color_to_string and vector2_to_string helpers removed
	// These types should be provided by imported libraries (e.g., raylib)
	// If needed, users can define their own helper functions
}

// Generate dictionary helper functions
func (gen *CodeGenerator) writeDictHelperFunctions() {
	if len(gen.dictMethods) == 0 {
		return
	}

	gen.funcDecls.WriteString("\n// Dictionary Helper Methods\n")

	// Check if we need array support for keys() or values() methods
	if gen.dictMethods["keys"] || gen.dictMethods["values"] {
		gen.arrayImpls = true
	}

	// Use stdlib definitions for standard dict methods
	stdlibMethods := []string{"size", "clear", "has", "has_all", "keys", "values", "sort", "stable_sort", "merge"}
	for _, method := range stdlibMethods {
		if gen.dictMethods[method] {
			if stdlibFunc, ok := DictMethods[method]; ok {
				gen.funcDecls.WriteString(stdlibFunc.Code)
				gen.funcDecls.WriteString("\n")
			}
		}
	}

	// print_dict helper - formats dict for printing (keep inline since it's complex)
	if gen.dictMethods["print_dict"] {
		gen.funcForwardDecls.WriteString("char* print_dict_helper(HashMap* dict);\n")
		gen.funcDecls.WriteString("char* print_dict_helper(HashMap* dict) {\n")
		gen.funcDecls.WriteString("    if (dict == NULL || dict->size == 0) return strdup(\"{}\");\n")
		gen.funcDecls.WriteString("    char* buffer = malloc(4096);\n")
		gen.funcDecls.WriteString("    int offset = 0;\n")
		gen.funcDecls.WriteString("    offset += sprintf(buffer + offset, \"{\");\n")
		gen.funcDecls.WriteString("    int count = 0;\n")
		gen.funcDecls.WriteString("    for (int i = 0; i < dict->capacity; i++) {\n")
		gen.funcDecls.WriteString("        HashMapEntry* entry = dict->buckets[i];\n")
		gen.funcDecls.WriteString("        while (entry != NULL) {\n")
		gen.funcDecls.WriteString("            if (count > 0) offset += sprintf(buffer + offset, \", \");\n")
		gen.funcDecls.WriteString("            offset += sprintf(buffer + offset, \"\\\"%s\\\": \", entry->key);\n")
		gen.funcDecls.WriteString("            // Print value based on type\n")
		gen.funcDecls.WriteString("            if (entry->value != NULL) {\n")
		gen.funcDecls.WriteString("                switch(entry->valueType) {\n")
		gen.funcDecls.WriteString("                    case AHOY_TYPE_INT:\n")
		gen.funcDecls.WriteString("                        offset += sprintf(buffer + offset, \"%d\", (int)(intptr_t)entry->value);\n")
		gen.funcDecls.WriteString("                        break;\n")
		gen.funcDecls.WriteString("                    case AHOY_TYPE_FLOAT:\n")
		gen.funcDecls.WriteString("                        offset += sprintf(buffer + offset, \"%g\", *((double*)&entry->value));\n")
		gen.funcDecls.WriteString("                        break;\n")
		gen.funcDecls.WriteString("                    case AHOY_TYPE_STRING:\n")
		gen.funcDecls.WriteString("                        offset += sprintf(buffer + offset, \"\\\"%s\\\"\", (char*)entry->value);\n")
		gen.funcDecls.WriteString("                        break;\n")
		gen.funcDecls.WriteString("                    default:\n")
		gen.funcDecls.WriteString("                        offset += sprintf(buffer + offset, \"%p\", entry->value);\n")
		gen.funcDecls.WriteString("                        break;\n")
		gen.funcDecls.WriteString("                }\n")
		gen.funcDecls.WriteString("            } else {\n")
		gen.funcDecls.WriteString("                offset += sprintf(buffer + offset, \"null\");\n")
		gen.funcDecls.WriteString("            }\n")
		gen.funcDecls.WriteString("            count++;\n")
		gen.funcDecls.WriteString("            entry = entry->next;\n")
		gen.funcDecls.WriteString("        }\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    offset += sprintf(buffer + offset, \"}\");\n")
		gen.funcDecls.WriteString("    return buffer;\n")
		gen.funcDecls.WriteString("}\n\n")

		// Helper to format a single HashMap value as string
		gen.funcDecls.WriteString("char* format_hashmap_value(HashMap* dict, const char* key) {\n")
		gen.funcDecls.WriteString("    // Transient borrowed result: numerics live in the frame arena,\n")
		gen.funcDecls.WriteString("    // strings alias the entry. Consume immediately, never store.\n")
		gen.funcDecls.WriteString("    unsigned int index = hash(key) % dict->capacity;\n")
		gen.funcDecls.WriteString("    HashMapEntry* entry = dict->buckets[index];\n")
		gen.funcDecls.WriteString("    while (entry != NULL) {\n")
		gen.funcDecls.WriteString("        if (strcmp(entry->key, key) == 0) {\n")
		gen.funcDecls.WriteString("            if (entry->valueType == AHOY_TYPE_STRING) return (char*)entry->value;\n")
		gen.funcDecls.WriteString("            int n = 0;\n")
		gen.funcDecls.WriteString("            switch(entry->valueType) {\n")
		gen.funcDecls.WriteString("                case AHOY_TYPE_INT:\n")
		gen.funcDecls.WriteString("                    n = snprintf(NULL, 0, \"%d\", (int)(intptr_t)entry->value);\n")
		gen.funcDecls.WriteString("                    break;\n")
		gen.funcDecls.WriteString("                case AHOY_TYPE_FLOAT:\n")
		gen.funcDecls.WriteString("                    n = snprintf(NULL, 0, \"%g\", *((double*)&entry->value));\n")
		gen.funcDecls.WriteString("                    break;\n")
		gen.funcDecls.WriteString("                default:\n")
		gen.funcDecls.WriteString("                    n = snprintf(NULL, 0, \"%p\", entry->value);\n")
		gen.funcDecls.WriteString("                    break;\n")
		gen.funcDecls.WriteString("            }\n")
		gen.funcDecls.WriteString("            if (n < 0) return \"(null)\";\n")
		gen.funcDecls.WriteString("            char* out = ahoy_arena_alloc(__ahoy_frame_arena, (size_t)n + 1);\n")
		gen.funcDecls.WriteString("            if (!out) return \"(null)\";\n")
		gen.funcDecls.WriteString("            switch(entry->valueType) {\n")
		gen.funcDecls.WriteString("                case AHOY_TYPE_INT:\n")
		gen.funcDecls.WriteString("                    snprintf(out, (size_t)n + 1, \"%d\", (int)(intptr_t)entry->value);\n")
		gen.funcDecls.WriteString("                    break;\n")
		gen.funcDecls.WriteString("                case AHOY_TYPE_FLOAT:\n")
		gen.funcDecls.WriteString("                    snprintf(out, (size_t)n + 1, \"%g\", *((double*)&entry->value));\n")
		gen.funcDecls.WriteString("                    break;\n")
		gen.funcDecls.WriteString("                default:\n")
		gen.funcDecls.WriteString("                    snprintf(out, (size_t)n + 1, \"%p\", entry->value);\n")
		gen.funcDecls.WriteString("                    break;\n")
		gen.funcDecls.WriteString("            }\n")
		gen.funcDecls.WriteString("            return out;\n")
		gen.funcDecls.WriteString("        }\n")
		gen.funcDecls.WriteString("        entry = entry->next;\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    return \"(null)\";\n")
		gen.funcDecls.WriteString("}\n\n")
	}
}

// registerJSONFunctionTypes registers return types for JSON functions
func (gen *CodeGenerator) registerJSONFunctionTypes() {
	// Mark all JSON functions as user functions so they don't get converted to PascalCase
	gen.userFunctions["ahoy_json_read"] = true
	gen.userFunctions["ahoy_json_write"] = true
	gen.userFunctions["ahoy_json_get"] = true
	gen.userFunctions["ahoy_json_get_index"] = true
	gen.userFunctions["ahoy_json_string"] = true
	gen.userFunctions["ahoy_json_number"] = true
	gen.userFunctions["ahoy_json_int"] = true
	gen.userFunctions["ahoy_json_bool"] = true

	// Register return types for JSON helper functions
	gen.functionReturnTypes["ahoy_json_string"] = []string{"string"}
	gen.functionReturnTypes["ahoy_json_number"] = []string{"float"}
	gen.functionReturnTypes["ahoy_json_int"] = []string{"int"}
	gen.functionReturnTypes["ahoy_json_bool"] = []string{"bool"}
	gen.functionReturnTypes["ahoy_json_get"] = []string{"AhoyJSON*"}
	gen.functionReturnTypes["ahoy_json_get_index"] = []string{"AhoyJSON*"}
}

// writeJSONHelperFunctions generates JSON parsing and writing functions
func (gen *CodeGenerator) writeJSONHelperFunctions() {
	if !gen.useJSON {
		return
	}

	// Add JSON type definition and functions
	gen.funcDecls.WriteString("\n// JSON Support\n")
	gen.funcDecls.WriteString("struct AhoyJSON {\n")
	gen.funcDecls.WriteString("    HashMap* data;  // For objects\n")
	gen.funcDecls.WriteString("    DynamicArray* array_data;  // For arrays\n")
	gen.funcDecls.WriteString("    char* string_value;  // For strings\n")
	gen.funcDecls.WriteString("    double number_value;  // For numbers\n")
	gen.funcDecls.WriteString("    int bool_value;  // For booleans\n")
	gen.funcDecls.WriteString("    int is_null;\n")
	gen.funcDecls.WriteString("    enum { JSON_OBJECT, JSON_ARRAY, JSON_STRING, JSON_NUMBER, JSON_BOOL, JSON_NULL } type;\n")
	gen.funcDecls.WriteString("};\n\n")

	// Forward declarations
	gen.funcDecls.WriteString("AhoyJSON* ahoy_json_parse_value(const char** p);\n")
	gen.funcDecls.WriteString("void ahoy_json_skip_whitespace(const char** p);\n\n")

	// Skip whitespace
	gen.funcDecls.WriteString("void ahoy_json_skip_whitespace(const char** p) {\n")
	gen.funcDecls.WriteString("    while (**p == ' ' || **p == '\\t' || **p == '\\n' || **p == '\\r') (*p)++;\n")
	gen.funcDecls.WriteString("}\n\n")

	// Parse string
	gen.funcDecls.WriteString("char* ahoy_json_parse_string(const char** p) {\n")
	gen.funcDecls.WriteString("    (*p)++;  // Skip opening quote\n")
	gen.funcDecls.WriteString("    const char* start = *p;\n")
	gen.funcDecls.WriteString("    while (**p && **p != '\"') {\n")
	gen.funcDecls.WriteString("        if (**p == '\\\\') (*p)++;  // Skip escaped char\n")
	gen.funcDecls.WriteString("        (*p)++;\n")
	gen.funcDecls.WriteString("    }\n")
	gen.funcDecls.WriteString("    int len = *p - start;\n")
	gen.funcDecls.WriteString("    char* result = malloc(len + 1);\n")
	gen.funcDecls.WriteString("    strncpy(result, start, len);\n")
	gen.funcDecls.WriteString("    result[len] = 0;\n")
	gen.funcDecls.WriteString("    (*p)++;  // Skip closing quote\n")
	gen.funcDecls.WriteString("    return result;\n")
	gen.funcDecls.WriteString("}\n\n")

	// Parse number
	gen.funcDecls.WriteString("double ahoy_json_parse_number(const char** p) {\n")
	gen.funcDecls.WriteString("    return strtod(*p, (char**)p);\n")
	gen.funcDecls.WriteString("}\n\n")

	// Parse object
	gen.funcDecls.WriteString("AhoyJSON* ahoy_json_parse_object(const char** p) {\n")
	gen.funcDecls.WriteString("    AhoyJSON* json = malloc(sizeof(AhoyJSON));\n")
	gen.funcDecls.WriteString("    json->type = JSON_OBJECT;\n")
	gen.funcDecls.WriteString("    json->data = createHashMap(16);\n")
	gen.funcDecls.WriteString("    (*p)++;  // Skip '{'\n")
	gen.funcDecls.WriteString("    ahoy_json_skip_whitespace(p);\n")
	gen.funcDecls.WriteString("    if (**p == '}') { (*p)++; return json; }\n")
	gen.funcDecls.WriteString("    while (1) {\n")
	gen.funcDecls.WriteString("        ahoy_json_skip_whitespace(p);\n")
	gen.funcDecls.WriteString("        if (**p != '\"') break;\n")
	gen.funcDecls.WriteString("        char* key = ahoy_json_parse_string(p);\n")
	gen.funcDecls.WriteString("        ahoy_json_skip_whitespace(p);\n")
	gen.funcDecls.WriteString("        if (**p == ':') (*p)++;\n")
	gen.funcDecls.WriteString("        ahoy_json_skip_whitespace(p);\n")
	gen.funcDecls.WriteString("        AhoyJSON* value = ahoy_json_parse_value(p);\n")
	gen.funcDecls.WriteString("        hashMapPut(json->data, key, value);\n")
	gen.funcDecls.WriteString("        ahoy_json_skip_whitespace(p);\n")
	gen.funcDecls.WriteString("        if (**p == ',') { (*p)++; continue; }\n")
	gen.funcDecls.WriteString("        if (**p == '}') break;\n")
	gen.funcDecls.WriteString("    }\n")
	gen.funcDecls.WriteString("    if (**p == '}') (*p)++;\n")
	gen.funcDecls.WriteString("    return json;\n")
	gen.funcDecls.WriteString("}\n\n")

	// Parse array
	gen.funcDecls.WriteString("AhoyJSON* ahoy_json_parse_array(const char** p) {\n")
	gen.funcDecls.WriteString("    AhoyJSON* json = malloc(sizeof(AhoyJSON));\n")
	gen.funcDecls.WriteString("    json->type = JSON_ARRAY;\n")
	gen.funcDecls.WriteString("    json->array_data = createArray(16);\n")
	gen.funcDecls.WriteString("    (*p)++;  // Skip '['\n")
	gen.funcDecls.WriteString("    ahoy_json_skip_whitespace(p);\n")
	gen.funcDecls.WriteString("    if (**p == ']') { (*p)++; return json; }\n")
	gen.funcDecls.WriteString("    while (1) {\n")
	gen.funcDecls.WriteString("        ahoy_json_skip_whitespace(p);\n")
	gen.funcDecls.WriteString("        AhoyJSON* value = ahoy_json_parse_value(p);\n")
	gen.funcDecls.WriteString("        arrayPush(json->array_data, value);\n")
	gen.funcDecls.WriteString("        ahoy_json_skip_whitespace(p);\n")
	gen.funcDecls.WriteString("        if (**p == ',') { (*p)++; continue; }\n")
	gen.funcDecls.WriteString("        if (**p == ']') break;\n")
	gen.funcDecls.WriteString("    }\n")
	gen.funcDecls.WriteString("    if (**p == ']') (*p)++;\n")
	gen.funcDecls.WriteString("    return json;\n")
	gen.funcDecls.WriteString("}\n\n")

	// Parse value (main parser)
	gen.funcDecls.WriteString("AhoyJSON* ahoy_json_parse_value(const char** p) {\n")
	gen.funcDecls.WriteString("    ahoy_json_skip_whitespace(p);\n")
	gen.funcDecls.WriteString("    AhoyJSON* json = malloc(sizeof(AhoyJSON));\n")
	gen.funcDecls.WriteString("    if (**p == '{') return ahoy_json_parse_object(p);\n")
	gen.funcDecls.WriteString("    if (**p == '[') return ahoy_json_parse_array(p);\n")
	gen.funcDecls.WriteString("    if (**p == '\"') {\n")
	gen.funcDecls.WriteString("        json->type = JSON_STRING;\n")
	gen.funcDecls.WriteString("        json->string_value = ahoy_json_parse_string(p);\n")
	gen.funcDecls.WriteString("        return json;\n")
	gen.funcDecls.WriteString("    }\n")
	gen.funcDecls.WriteString("    if (strncmp(*p, \"true\", 4) == 0) {\n")
	gen.funcDecls.WriteString("        json->type = JSON_BOOL; json->bool_value = 1; *p += 4; return json;\n")
	gen.funcDecls.WriteString("    }\n")
	gen.funcDecls.WriteString("    if (strncmp(*p, \"false\", 5) == 0) {\n")
	gen.funcDecls.WriteString("        json->type = JSON_BOOL; json->bool_value = 0; *p += 5; return json;\n")
	gen.funcDecls.WriteString("    }\n")
	gen.funcDecls.WriteString("    if (strncmp(*p, \"null\", 4) == 0) {\n")
	gen.funcDecls.WriteString("        json->type = JSON_NULL; json->is_null = 1; *p += 4; return json;\n")
	gen.funcDecls.WriteString("    }\n")
	gen.funcDecls.WriteString("    // Number\n")
	gen.funcDecls.WriteString("    json->type = JSON_NUMBER;\n")
	gen.funcDecls.WriteString("    json->number_value = ahoy_json_parse_number(p);\n")
	gen.funcDecls.WriteString("    return json;\n")
	gen.funcDecls.WriteString("}\n\n")

	// JSON type must be forward declared first, then define return struct
	gen.funcReturnStructs.WriteString("// Forward declare JSON type\n")
	gen.funcReturnStructs.WriteString("typedef struct AhoyJSON AhoyJSON;\n\n")

	// json_read function - use multi-return struct naming convention
	gen.funcReturnStructs.WriteString("// JSON read return type\n")
	gen.funcReturnStructs.WriteString("typedef struct {\n")
	gen.funcReturnStructs.WriteString("    AhoyJSON* ret0;\n")
	gen.funcReturnStructs.WriteString("    char* ret1;\n")
	gen.funcReturnStructs.WriteString("} json_read_return;\n\n")

	// Forward declare the read_json function and helpers
	gen.funcReturnStructs.WriteString("json_read_return ahoy_json_read(const char* filename);\n")
	gen.funcReturnStructs.WriteString("char* ahoy_json_write(const char* filename, AhoyJSON* json);\n")
	gen.funcReturnStructs.WriteString("AhoyJSON* ahoy_json_get(AhoyJSON* json, const char* key);\n")
	gen.funcReturnStructs.WriteString("AhoyJSON* ahoy_json_get_index(AhoyJSON* json, int index);\n")
	gen.funcReturnStructs.WriteString("char* ahoy_json_string(AhoyJSON* json);\n")
	gen.funcReturnStructs.WriteString("double ahoy_json_number(AhoyJSON* json);\n")
	gen.funcReturnStructs.WriteString("int ahoy_json_int(AhoyJSON* json);\n")
	gen.funcReturnStructs.WriteString("int ahoy_json_bool(AhoyJSON* json);\n")
	gen.funcReturnStructs.WriteString("char* ahoy_json_stringify(AhoyJSON* json);\n\n")

	gen.funcDecls.WriteString("json_read_return ahoy_json_read(const char* filename) {\n")
	gen.funcDecls.WriteString("    json_read_return result = {NULL, NULL};\n")
	gen.funcDecls.WriteString("    FILE* f = fopen(filename, \"r\");\n")
	gen.funcDecls.WriteString("    if (!f) {\n")
	gen.funcDecls.WriteString("        result.ret1 = \"Failed to open file\";\n")
	gen.funcDecls.WriteString("        return result;\n")
	gen.funcDecls.WriteString("    }\n")
	gen.funcDecls.WriteString("    fseek(f, 0, SEEK_END);\n")
	gen.funcDecls.WriteString("    long size = ftell(f);\n")
	gen.funcDecls.WriteString("    fseek(f, 0, SEEK_SET);\n")
	gen.funcDecls.WriteString("    char* content = malloc(size + 1);\n")
	gen.funcDecls.WriteString("    fread(content, 1, size, f);\n")
	gen.funcDecls.WriteString("    content[size] = 0;\n")
	gen.funcDecls.WriteString("    fclose(f);\n")
	gen.funcDecls.WriteString("    const char* p = content;\n")
	gen.funcDecls.WriteString("    result.ret0 = ahoy_json_parse_value(&p);\n")
	gen.funcDecls.WriteString("    return result;\n")
	gen.funcDecls.WriteString("}\n\n")

	// json_write function (simplified - just converts to string)
	gen.funcDecls.WriteString("char* ahoy_json_write(const char* filename, AhoyJSON* json) {\n")
	gen.funcDecls.WriteString("    // TODO: Implement JSON serialization\n")
	gen.funcDecls.WriteString("    return \"Not implemented yet\";\n")
	gen.funcDecls.WriteString("}\n\n")

	// Helper to access JSON properties
	gen.funcDecls.WriteString("AhoyJSON* ahoy_json_get(AhoyJSON* json, const char* key) {\n")
	gen.funcDecls.WriteString("    if (!json || json->type != JSON_OBJECT) return NULL;\n")
	gen.funcDecls.WriteString("    return (AhoyJSON*)hashMapGet(json->data, key);\n")
	gen.funcDecls.WriteString("}\n\n")

	gen.funcDecls.WriteString("AhoyJSON* ahoy_json_get_index(AhoyJSON* json, int index) {\n")
	gen.funcDecls.WriteString("    if (!json || json->type != JSON_ARRAY) return NULL;\n")
	gen.funcDecls.WriteString("    if (index < 0 || index >= json->array_data->size) return NULL;\n")
	gen.funcDecls.WriteString("    return (AhoyJSON*)json->array_data->data[index];\n")
	gen.funcDecls.WriteString("}\n\n")

	// Add value extraction helpers
	gen.funcDecls.WriteString("// Extract string value from JSON\n")
	gen.funcDecls.WriteString("char* ahoy_json_string(AhoyJSON* json) {\n")
	gen.funcDecls.WriteString("    if (!json) return \"\";\n")
	gen.funcDecls.WriteString("    if (json->type == JSON_STRING) return json->string_value;\n")
	gen.funcDecls.WriteString("    return \"\";\n")
	gen.funcDecls.WriteString("}\n\n")

	gen.funcDecls.WriteString("// Extract number value from JSON\n")
	gen.funcDecls.WriteString("double ahoy_json_number(AhoyJSON* json) {\n")
	gen.funcDecls.WriteString("    if (!json) return 0.0;\n")
	gen.funcDecls.WriteString("    if (json->type == JSON_NUMBER) return json->number_value;\n")
	gen.funcDecls.WriteString("    return 0.0;\n")
	gen.funcDecls.WriteString("}\n\n")

	gen.funcDecls.WriteString("// Extract int value from JSON\n")
	gen.funcDecls.WriteString("int ahoy_json_int(AhoyJSON* json) {\n")
	gen.funcDecls.WriteString("    if (!json) return 0;\n")
	gen.funcDecls.WriteString("    if (json->type == JSON_NUMBER) return (int)json->number_value;\n")
	gen.funcDecls.WriteString("    return 0;\n")
	gen.funcDecls.WriteString("}\n\n")

	gen.funcDecls.WriteString("// Extract bool value from JSON\n")
	gen.funcDecls.WriteString("int ahoy_json_bool(AhoyJSON* json) {\n")
	gen.funcDecls.WriteString("    if (!json) return 0;\n")
	gen.funcDecls.WriteString("    if (json->type == JSON_BOOL) return json->bool_value;\n")
	gen.funcDecls.WriteString("    return 0;\n")
	gen.funcDecls.WriteString("}\n\n")

	// JSON stringify function (forward declare helper)
	gen.funcDecls.WriteString("// Forward declare recursive helper\n")
	gen.funcDecls.WriteString("void ahoy_json_stringify_helper(AhoyJSON* json, char* buffer, int* pos, int max_size);\n\n")

	gen.funcDecls.WriteString("// Recursive helper for stringify\n")
	gen.funcDecls.WriteString("void ahoy_json_stringify_helper(AhoyJSON* json, char* buffer, int* pos, int max_size) {\n")
	gen.funcDecls.WriteString("    if (!json || *pos >= max_size - 1) return;\n")
	gen.funcDecls.WriteString("    \n")
	gen.funcDecls.WriteString("    switch(json->type) {\n")
	gen.funcDecls.WriteString("        case JSON_STRING:\n")
	gen.funcDecls.WriteString("            *pos += snprintf(buffer + *pos, max_size - *pos, \"\\\"%s\\\"\", json->string_value ? json->string_value : \"\");\n")
	gen.funcDecls.WriteString("            break;\n")
	gen.funcDecls.WriteString("        case JSON_NUMBER:\n")
	gen.funcDecls.WriteString("            if (json->number_value == (int)json->number_value) {\n")
	gen.funcDecls.WriteString("                *pos += snprintf(buffer + *pos, max_size - *pos, \"%d\", (int)json->number_value);\n")
	gen.funcDecls.WriteString("            } else {\n")
	gen.funcDecls.WriteString("                *pos += snprintf(buffer + *pos, max_size - *pos, \"%g\", json->number_value);\n")
	gen.funcDecls.WriteString("            }\n")
	gen.funcDecls.WriteString("            break;\n")
	gen.funcDecls.WriteString("        case JSON_BOOL:\n")
	gen.funcDecls.WriteString("            *pos += snprintf(buffer + *pos, max_size - *pos, \"%s\", json->bool_value ? \"true\" : \"false\");\n")
	gen.funcDecls.WriteString("            break;\n")
	gen.funcDecls.WriteString("        case JSON_NULL:\n")
	gen.funcDecls.WriteString("            *pos += snprintf(buffer + *pos, max_size - *pos, \"null\");\n")
	gen.funcDecls.WriteString("            break;\n")
	gen.funcDecls.WriteString("        case JSON_OBJECT:\n")
	gen.funcDecls.WriteString("            // For objects, we'd need to iterate the internal HashMap\n")
	gen.funcDecls.WriteString("            // For now, just show it's an object\n")
	gen.funcDecls.WriteString("            *pos += snprintf(buffer + *pos, max_size - *pos, \"{...}\");\n")
	gen.funcDecls.WriteString("            break;\n")
	gen.funcDecls.WriteString("        case JSON_ARRAY: {\n")
	gen.funcDecls.WriteString("            *pos += snprintf(buffer + *pos, max_size - *pos, \"[\");\n")
	gen.funcDecls.WriteString("            for (int i = 0; i < json->array_data->size && *pos < max_size - 1; i++) {\n")
	gen.funcDecls.WriteString("                if (i > 0) *pos += snprintf(buffer + *pos, max_size - *pos, \",\");\n")
	gen.funcDecls.WriteString("                ahoy_json_stringify_helper((AhoyJSON*)json->array_data->data[i], buffer, pos, max_size);\n")
	gen.funcDecls.WriteString("            }\n")
	gen.funcDecls.WriteString("            *pos += snprintf(buffer + *pos, max_size - *pos, \"]\");\n")
	gen.funcDecls.WriteString("            break;\n")
	gen.funcDecls.WriteString("        }\n")
	gen.funcDecls.WriteString("    }\n")
	gen.funcDecls.WriteString("}\n\n")

	gen.funcDecls.WriteString("// Stringify JSON object for printing\n")
	gen.funcDecls.WriteString("char* ahoy_json_stringify(AhoyJSON* json) {\n")
	gen.funcDecls.WriteString("    static char buffer[8192];\n")
	gen.funcDecls.WriteString("    int pos = 0;\n")
	gen.funcDecls.WriteString("    if (!json) return \"null\";\n")
	gen.funcDecls.WriteString("    ahoy_json_stringify_helper(json, buffer, &pos, 8192);\n")
	gen.funcDecls.WriteString("    buffer[pos] = '\\0';\n")
	gen.funcDecls.WriteString("    return buffer;\n")
	gen.funcDecls.WriteString("}\n\n")
}

// Process format string to replace %v and %t with appropriate C format specifiers
func (gen *CodeGenerator) processFormatString(formatStr string, args []*ahoy.ASTNode) (string, []*ahoy.ASTNode) {
	result := ""
	newArgs := []*ahoy.ASTNode{}
	argIndex := 0
	i := 0

	for i < len(formatStr) {
		if formatStr[i] == '%' && i+1 < len(formatStr) {
			if formatStr[i+1] == 'v' {
				// %v - replace with appropriate format specifier based on argument type
				if argIndex < len(args) {
					argType := gen.getNodeType(args[argIndex])
					if argType == "array" {
						// For arrays, we need to call a helper function
						gen.arrayMethods["print_array"] = true
						result += "%s"
						// Mark this argument as needing array helper
						arrayArg := &ahoy.ASTNode{
							Type:     ahoy.NODE_CALL,
							Value:    "__print_array_helper", // Special marker
							Children: []*ahoy.ASTNode{args[argIndex]},
						}
						newArgs = append(newArgs, arrayArg)
					} else if argType == "buffer[f32]" || strings.HasPrefix(argType, "buffer[") {
						gen.arrayMethods["print_buffer"] = true
						result += "%s"
						bufArg := &ahoy.ASTNode{
							Type:     ahoy.NODE_CALL,
							Value:    "__print_buffer_helper", // Special marker
							Children: []*ahoy.ASTNode{args[argIndex]},
						}
						newArgs = append(newArgs, bufArg)
					} else {
						result += gen.getFormatSpec(argType)
						newArgs = append(newArgs, args[argIndex])
					}
					argIndex++
				} else {
					result += "%v" // Keep if no argument
				}
				i += 2
			} else if formatStr[i+1] == 't' {
				// %t - replace with type name as string
				if argIndex < len(args) {
					argType := gen.getNodeType(args[argIndex])
					result += "%s"
					// Create a string literal node for the type name
					typeNode := &ahoy.ASTNode{
						Type:  ahoy.NODE_STRING,
						Value: argType,
					}
					newArgs = append(newArgs, typeNode)
					argIndex++
				} else {
					result += "%t" // Keep if no argument
				}
				i += 2
			} else {
				// Regular format specifier or escaped %
				result += string(formatStr[i])
				if i+1 < len(formatStr) {
					result += string(formatStr[i+1])
				}
				// Add the corresponding argument
				if argIndex < len(args) {
					newArgs = append(newArgs, args[argIndex])
					argIndex++
				}
				i += 2
			}
		} else {
			result += string(formatStr[i])
			i++
		}
	}

	// Add any remaining arguments
	for argIndex < len(args) {
		newArgs = append(newArgs, args[argIndex])
		argIndex++
	}

	return result, newArgs
}

// Get the type of a node
func (gen *CodeGenerator) getNodeType(node *ahoy.ASTNode) string {
	if node.DataType != "" {
		return node.DataType
	}

	switch node.Type {
	case ahoy.NODE_NUMBER:
		if strings.Contains(node.Value, ".") {
			return "float"
		}
		return "int"
	case ahoy.NODE_STRING:
		return "string"
	case ahoy.NODE_F_STRING:
		return "string"
	case ahoy.NODE_STRING_SLICE:
		return "string"
	case ahoy.NODE_CHAR:
		return "char"
	case ahoy.NODE_BOOLEAN:
		return "bool"
	case ahoy.NODE_ARRAY_LITERAL:
		return "array"
	case ahoy.NODE_DICT_LITERAL:
		return "dict"
	case ahoy.NODE_IDENTIFIER:
		// Look up in variables map
		if varType, ok := gen.variables[node.Value]; ok {
			return normalizeCollectionType(varType)
		}
		// Parameters are not declarations, so the scanVariableTypes pre-pass
		// misses them; they only appear in functionVars.
		if varType, ok := gen.functionVars[node.Value]; ok {
			return normalizeCollectionType(varType)
		}
		return "int" // Default
	case ahoy.NODE_CALL:
		// A builtin call formats by its declared return type (collections
		// collapse to their base kind, like identifiers do above).
		if rt := stdlibReturnType(node.Value); rt != "" {
			return normalizeCollectionType(rt)
		}
		return "int" // Default
	default:
		return "int" // Default
	}
}

// normalizeCollectionType collapses a precise collection type to the base kind
// that print/format handling understands: "array[int]" -> "array",
// "dict<string,int>" -> "dict". Non-collection types pass through unchanged.
func normalizeCollectionType(typeName string) string {
	if strings.HasPrefix(typeName, "array") {
		return "array"
	}
	if strings.HasPrefix(typeName, "dict") {
		return "dict"
	}
	return typeName
}

// fixedWidthSpec returns the printf specifier and the C cast used to print a
// value of a fixed-width type, or ("", "") when the type is not one of them.
// The plain %d path casts to (int), which truncates an int64_t to 32 bits, so
// the wide and the unsigned types need their own specifier.
func fixedWidthSpec(typeName string) (spec string, cast string) {
	switch typeName {
	case "i8", "i16", "i32":
		return "%d", "(int)"
	case "u8", "u16", "u32":
		return "%u", "(unsigned int)"
	case "i64":
		return "%lld", "(long long)"
	case "u64":
		return "%llu", "(unsigned long long)"
	case "f32":
		return "%f", "(double)"
	}
	return "", ""
}

// printfCastForSpec returns the C cast that matches a printf specifier, so a
// wide or unsigned value reaches printf in the type it expects.
func printfCastForSpec(spec string) string {
	switch spec {
	case "%d":
		return "(int)"
	case "%f":
		return "(double)"
	case "%u":
		return "(unsigned int)"
	case "%lld":
		return "(long long)"
	case "%llu":
		return "(unsigned long long)"
	}
	return ""
}

// Get C format specifier for a type
func (gen *CodeGenerator) getFormatSpec(typeName string) string {
	if spec, _ := fixedWidthSpec(typeName); spec != "" {
		return spec
	}
	switch typeName {
	case "int":
		return "%d"
	case "float":
		return "%f"
	case "string":
		return "%s"
	case "char":
		return "%c"
	case "bool":
		return "%d" // C prints bool as 0/1
	case "array":
		return "%p" // Pointer
	case "buffer[f32]":
		return "%s" // print_buffer_helper
	case "buffer[int]":
		return "%s" // print_buffer_int_helper
	case "dict":
		return "%p" // Pointer
	default:
		return "%d" // Default to int
	}
}

// Get value type for an AST node (simpler version of inferType)
func (gen *CodeGenerator) getValueType(node *ahoy.ASTNode) string {
	switch node.Type {
	case ahoy.NODE_NUMBER:
		// Check if it contains a decimal point
		if strings.Contains(node.Value, ".") {
			return "float"
		}
		return "int"
	case ahoy.NODE_STRING, ahoy.NODE_F_STRING:
		return "string"
	case ahoy.NODE_CHAR:
		return "char"
	case ahoy.NODE_BOOLEAN:
		return "int" // bool stored as int
	case ahoy.NODE_BINARY_OP:
		// Mirror inferType promotion so e.g. a pushed or literal
		// `a.x * b.y` boxes as float instead of truncating to int.
		if len(node.Children) >= 2 {
			leftType := gen.getValueType(node.Children[0])
			rightType := gen.getValueType(node.Children[1])
			if leftType == "float" || leftType == "double" || rightType == "float" || rightType == "double" {
				return "float"
			}
			if node.Value == "+" && leftType == "string" && rightType == "string" {
				return "string"
			}
		}
		return "int"
	case ahoy.NODE_ARRAY_LITERAL:
		return "array"
	case ahoy.NODE_DICT_LITERAL:
		return "dict"
	case ahoy.NODE_OBJECT_LITERAL:
		// Struct literal - use the struct type
		if node.Value != "" {
			return node.Value
		}
		return "int"
	case ahoy.NODE_METHOD_CALL:
		// A call returning a struct must be tagged as a struct when the
		// result is pushed into an array. Without this, `xs.push(Msg.TEXT(..))`
		// stored a pointer tagged AHOY_TYPE_INT and teardown misread it.
		if t := gen.inferType(node); t != "" {
			return t
		}
		return "int"
	case ahoy.NODE_IDENTIFIER:
		// Check if identifier is a variable with a known type
		if varType, exists := gen.variables[node.Value]; exists {
			return varType
		}
		// Parameters are not declarations, so the scanVariableTypes pre-pass
		// misses them; they only appear in functionVars.
		if varType, exists := gen.functionVars[node.Value]; exists {
			return varType
		}
		return "int"
	case ahoy.NODE_MEMBER_ACCESS:
		// obj.field: resolve through the struct so a string field is tagged as a
		// string when it is pushed into an array or dict.
		if len(node.Children) > 0 && node.Children[0].Type == ahoy.NODE_IDENTIFIER {
			objType := strings.TrimPrefix(gen.inferType(node.Children[0]), "struct:")
			if info := gen.structs[objType]; info != nil {
				for _, f := range info.Fields {
					if f.Name != node.Value {
						continue
					}
					ft := f.AhoyType
					if ft == "" {
						ft = f.Type
					}
					switch ft {
					case "char*", "const char*":
						return "string"
					case "double":
						return "float"
					}
					return ft
				}
			}
		}
		return "int"
	case ahoy.NODE_UNARY_OP:
		// A leading minus preserves the operand type: `-10.0` is a float
		// and must be boxed like one in typed arrays. Without this the
		// element falls to the int default and reads back as a boxed
		// double* over an int bit pattern (segfault). Other unary
		// operators keep the historical int fallback.
		if node.Value == "-" && len(node.Children) > 0 {
			return gen.getValueType(node.Children[0])
		}
		return "int"
	case ahoy.NODE_CALL:
		// A builtin call's lane follows its declared return type, so a
		// float result boxes as float instead of truncating to int.
		// Bools travel as ints (codegen stores bool as int).
		if rt := stdlibReturnType(node.Value); rt != "" {
			switch rt {
			case "string":
				return "string"
			case "float", "double":
				return "float"
			case "int", "bool":
				return "int"
			case "char":
				return "char"
			}
			// Struct-typed results keep their type so containers box
			// them as structs rather than intptr_t bit patterns.
			if _, isStruct := gen.structs[rt]; isStruct {
				return rt
			}
			if cType := gen.mapType(rt); gen.cTypeDefinitions[cType] && !strings.HasSuffix(cType, "*") &&
				cType != "int" && cType != "double" && cType != "char*" && cType != "bool" {
				return rt
			}
		}
		// User function returning a struct (e.g. a sum constructor wrapper).
		if t := gen.inferType(node); t != "" {
			return t
		}
		return "int"
	default:
		return "int"
	}
}

// Get AhoyValueType enum for a type string
func (gen *CodeGenerator) getAhoyTypeEnum(typeName string) string {
	switch typeName {
	case "int", "bool":
		return "AHOY_TYPE_INT"
	case "float", "double":
		return "AHOY_TYPE_FLOAT"
	case "string", "char*":
		return "AHOY_TYPE_STRING"
	case "char":
		return "AHOY_TYPE_CHAR"
	default:
		// Check if it's a known struct type
		if _, isStruct := gen.structs[typeName]; isStruct {
			return "AHOY_TYPE_STRUCT"
		}
		// Check if the mapped C type is a struct
		cType := gen.mapType(typeName)
		if _, isStruct := gen.structs[cType]; isStruct {
			return "AHOY_TYPE_STRUCT"
		}
		// Check if it's a C struct (defined in cTypeDefinitions)
		if gen.cTypeDefinitions[cType] && !strings.HasSuffix(cType, "*") &&
			cType != "int" && cType != "double" && cType != "char*" && cType != "bool" {
			return "AHOY_TYPE_STRUCT"
		}
		// For unknown types, treat as int (pointer stored as intptr_t)
		return "AHOY_TYPE_INT"
	}
}

// Generate inline map code

// isArrayLikeType reports whether an inferred type is an Ahoy dynamic array.
func isArrayLikeType(t string) bool {
	t = stripOwnPrefix(t)
	return t == "array" || strings.HasPrefix(t, "array[") || t == "AhoyArray*"
}

// generateArrayExtendedInline emits the array builtins that used to fall
// through to undefined ahoy_array_<name> calls: slice, index_of, reduce,
// insert, join, clear and dup. Like map/filter everything is a C statement
// expression over the source array, so no forward declarations are needed.
// Returns false for anything it does not own (map/filter/push/..., strings,
// dicts, structs), letting the normal routing below run.
func (gen *CodeGenerator) generateArrayExtendedInline(node *ahoy.ASTNode, object *ahoy.ASTNode, args *ahoy.ASTNode, methodName string) bool {
	switch methodName {
	case "slice", "index_of", "reduce", "insert", "join", "clear", "dup", "dupe":
	default:
		return false
	}
	if !isArrayLikeType(gen.inferType(object)) {
		return false
	}
	gen.arrayImpls = true
	gen.arrayMethods[methodName] = true
	switch methodName {
	case "slice":
		// xs.slice|lo, hi|: fresh array with elements [lo, hi), clamped.
		lo := argOrZero(args, 0)
		hi := argOrZero(args, 1)
		gen.output.WriteString("({ AhoyArray* __src = ")
		gen.generateNodeInternal(object, false)
		gen.output.WriteString("; int __lo = ")
		gen.generateNodeInternal(lo, false)
		gen.output.WriteString("; int __hi = ")
		gen.generateNodeInternal(hi, false)
		gen.output.WriteString("; if (__lo < 0) __lo = 0; if (__hi > __src->length) __hi = __src->length; if (__hi < __lo) __hi = __lo; ")
		gen.output.WriteString("AhoyArray* __r = malloc(sizeof(AhoyArray)); ")
		gen.output.WriteString("__r->length = __hi - __lo; __r->capacity = __r->length; ")
		gen.output.WriteString("__r->data = __r->length ? malloc(__r->length * sizeof(intptr_t)) : 0; ")
		gen.output.WriteString("__r->types = __r->length ? malloc(__r->length * sizeof(AhoyValueType)) : 0; ")
		gen.output.WriteString("__r->is_typed = __src->is_typed; __r->element_type = __src->element_type; ")
		gen.output.WriteString("for (int __i = 0; __i < __r->length; __i++) { __r->data[__i] = __src->data[__lo + __i]; __r->types[__i] = __src->types[__lo + __i]; } ")
		gen.output.WriteString("__r; })")
	case "index_of":
		// xs.index_of|v|: first index whose slot equals v, else -1.
		// Same equality as has (slot identity). For strings compare by
		// value with find_index|it: it is "x"| instead.
		v := argOrZero(args, 0)
		gen.output.WriteString("({ AhoyArray* __src = ")
		gen.generateNodeInternal(object, false)
		gen.output.WriteString("; intptr_t __v = (intptr_t)(")
		gen.generateNodeInternal(v, false)
		gen.output.WriteString("); int __r = -1; for (int __i = 0; __i < __src->length; __i++) { if (__src->data[__i] == __v) { __r = __i; break; } } __r; })")
	case "reduce":
		// xs.reduce|init, (acc, el): body|: left fold over int slots.
		init := argOrZero(args, 0)
		var lambda *ahoy.ASTNode
		if len(args.Children) > 1 {
			lambda = args.Children[1]
		}
		accName, elName, body := "acc", "x", init
		if lambda != nil && lambda.Type == ahoy.NODE_LAMBDA {
			if names, b := lambdaParamNames(lambda); len(names) >= 2 {
				accName, elName, body = names[0], names[1], b
			} else if len(names) == 1 {
				elName, body = names[0], b
			}
		}
		gen.output.WriteString("({ AhoyArray* __src = ")
		gen.generateNodeInternal(object, false)
		gen.output.WriteString("; intptr_t __acc = (intptr_t)(")
		gen.generateNodeInternal(init, false)
		gen.output.WriteString("); for (int __i = 0; __i < __src->length; __i++) { int ")
		gen.output.WriteString(accName)
		gen.output.WriteString(" = (int)__acc; int ")
		gen.output.WriteString(elName)
		gen.output.WriteString(" = (int)__src->data[__i]; __acc = (intptr_t)(")
		gen.generateNodeInternal(body, false)
		gen.output.WriteString("); } __acc; })")
	case "insert":
		// xs.insert|idx, v|: shift right and store, growing like push.
		// Returns the same array.
		idx := argOrZero(args, 0)
		val := argOrZero(args, 1)
		gen.output.WriteString("({ AhoyArray* __a = ")
		gen.generateNodeInternal(object, false)
		gen.output.WriteString("; int __idx = ")
		gen.generateNodeInternal(idx, false)
		gen.output.WriteString("; if (__idx < 0) __idx = 0; if (__idx > __a->length) __idx = __a->length; ")
		gen.output.WriteString("if (__a->length >= __a->capacity) { __a->capacity = __a->capacity == 0 ? 4 : __a->capacity * 2; ")
		gen.output.WriteString("__a->data = realloc(__a->data, __a->capacity * sizeof(intptr_t)); ")
		gen.output.WriteString("__a->types = realloc(__a->types, __a->capacity * sizeof(AhoyValueType)); } ")
		gen.output.WriteString("memmove(&__a->data[__idx+1], &__a->data[__idx], (__a->length - __idx) * sizeof(intptr_t)); ")
		gen.output.WriteString("memmove(&__a->types[__idx+1], &__a->types[__idx], (__a->length - __idx) * sizeof(AhoyValueType)); ")
		if gen.pushNeedsStrdup(object, val) {
			gen.output.WriteString("__a->data[__idx] = (intptr_t)strdup((char*)(intptr_t)(")
			gen.generateNodeInternal(val, false)
			gen.output.WriteString(")); ")
		} else {
			gen.output.WriteString("__a->data[__idx] = (intptr_t)(")
			gen.generateNodeInternal(val, false)
			gen.output.WriteString("); ")
		}
		gen.output.WriteString("__a->types[__idx] = ")
		gen.output.WriteString(gen.getAhoyTypeEnum(gen.getValueType(val)))
		gen.output.WriteString("; __a->length++; __a; })")
	case "join":
		// xs.join|sep|: concatenate the string slots with sep between.
		// Non-string slots are skipped, never dereferenced blindly.
		sep := argOrZero(args, 0)
		gen.output.WriteString("({ AhoyArray* __a = ")
		gen.generateNodeInternal(object, false)
		gen.output.WriteString("; const char* __sep = ")
		gen.generateNodeInternal(sep, false)
		gen.output.WriteString("; size_t __n = 0; int __c = 0; ")
		gen.output.WriteString("for (int __i = 0; __i < __a->length; __i++) { if (__a->types[__i] == AHOY_TYPE_STRING && __a->data[__i]) { __n += strlen((char*)(intptr_t)__a->data[__i]) + (__c ? strlen(__sep) : 0); __c++; } } ")
		gen.output.WriteString("char* __r = malloc(__n + 1); __r[0] = 0; __c = 0; ")
		gen.output.WriteString("for (int __i = 0; __i < __a->length; __i++) { if (__a->types[__i] == AHOY_TYPE_STRING && __a->data[__i]) { if (__c) strcat(__r, __sep); strcat(__r, (char*)(intptr_t)__a->data[__i]); __c++; } } ")
		gen.output.WriteString("__r; })")
	case "clear":
		// xs.clear||: drop every element. Length goes to zero; the slots
		// are left for scope exit to reclaim (leak direction, never dangle).
		gen.output.WriteString("({ AhoyArray* __a = ")
		gen.generateNodeInternal(object, false)
		gen.output.WriteString("; __a->length = 0; __a; })")
	case "dup", "dupe":
		// xs.dupe||: shallow copy (new buffers, shared slots) — the same
		// aliasing push already has. dup is the deprecated spelling.
		gen.output.WriteString("({ AhoyArray* __src = ")
		gen.generateNodeInternal(object, false)
		gen.output.WriteString("; AhoyArray* __r = malloc(sizeof(AhoyArray)); ")
		gen.output.WriteString("__r->length = __src->length; __r->capacity = __src->length; ")
		gen.output.WriteString("__r->data = __r->length ? malloc(__r->length * sizeof(intptr_t)) : 0; ")
		gen.output.WriteString("__r->types = __r->length ? malloc(__r->length * sizeof(AhoyValueType)) : 0; ")
		gen.output.WriteString("__r->is_typed = __src->is_typed; __r->element_type = __src->element_type; ")
		gen.output.WriteString("for (int __i = 0; __i < __r->length; __i++) { __r->data[__i] = __src->data[__i]; __r->types[__i] = __src->types[__i]; } ")
		gen.output.WriteString("__r; })")
	}
	return true
}

// argOrZero returns args[i] or a zero int literal when missing, so a short
// call still generates valid C (the checker reports the arity).
func argOrZero(args *ahoy.ASTNode, i int) *ahoy.ASTNode {
	if args != nil && i < len(args.Children) && args.Children[i] != nil {
		return args.Children[i]
	}
	return &ahoy.ASTNode{Type: ahoy.NODE_NUMBER, Value: "0", DataType: "int"}
}

// lambdaParamNames splits a lambda into its parameter names and body,
// mirroring the map/filter inline convention (Value holds the count in the
// new format, the single name in the old format).
func lambdaParamNames(lambda *ahoy.ASTNode) ([]string, *ahoy.ASTNode) {
	paramCount := 1
	if lambda.Value != "" {
		if count, err := strconv.Atoi(lambda.Value); err == nil {
			paramCount = count
		}
	}
	if paramCount == 1 && len(lambda.Children) == 1 {
		return []string{lambda.Value}, lambda.Children[0]
	}
	if len(lambda.Children) > paramCount {
		names := []string{}
		for i := 0; i < paramCount; i++ {
			names = append(names, lambda.Children[i].Value)
		}
		return names, lambda.Children[paramCount]
	}
	if len(lambda.Children) > 0 {
		return []string{"x"}, lambda.Children[0]
	}
	return []string{"x"}, &ahoy.ASTNode{Type: ahoy.NODE_NUMBER, Value: "0", DataType: "int"}
}

func (gen *CodeGenerator) generateMapInline(arrayNode *ahoy.ASTNode, lambda *ahoy.ASTNode) {
	// Parse lambda structure: Value contains param count, first N children are params, last child is body
	paramCount := 1
	if lambda.Value != "" {
		if count, err := strconv.Atoi(lambda.Value); err == nil {
			paramCount = count
		}
	}

	// Extract parameters and body
	params := []string{}
	var bodyExpr *ahoy.ASTNode

	if paramCount == 1 && len(lambda.Children) == 1 {
		// Old format: single param in Value, body is first child
		params = []string{lambda.Value}
		bodyExpr = lambda.Children[0]
	} else if len(lambda.Children) > paramCount {
		// New format: first paramCount children are params, last is body
		for i := 0; i < paramCount; i++ {
			params = append(params, lambda.Children[i].Value)
		}
		bodyExpr = lambda.Children[paramCount]
	} else {
		// Fallback
		params = []string{"x"}
		bodyExpr = lambda.Children[0]
	}

	// Generate inline statement expression
	gen.output.WriteString("({ ")
	gen.output.WriteString("AhoyArray* __src = ")
	gen.generateNodeInternal(arrayNode, false)
	gen.output.WriteString("; ")
	gen.output.WriteString("AhoyArray* __result = malloc(sizeof(AhoyArray)); ")
	gen.output.WriteString("__result->length = __src->length; ")
	gen.output.WriteString("__result->capacity = __src->length; ")
	gen.output.WriteString("__result->data = malloc(__src->length * sizeof(intptr_t)); ")
	gen.output.WriteString("__result->types = malloc(__src->length * sizeof(AhoyValueType)); ")
	gen.output.WriteString("__result->is_typed = 0; ")
	gen.output.WriteString("for (int __i = 0; __i < __src->length; __i++) { ")

	// For multi-param lambdas, extract from nested array
	if len(params) > 1 {
		gen.output.WriteString("AhoyArray* __elem = (AhoyArray*)__src->data[__i]; ")
		for i, paramName := range params {
			gen.output.WriteString("int ")
			gen.output.WriteString(paramName)
			gen.output.WriteString(" = __elem->data[")
			gen.output.WriteString(strconv.Itoa(i))
			gen.output.WriteString("]; ")
		}
	} else {
		gen.output.WriteString("int ")
		gen.output.WriteString(params[0])
		gen.output.WriteString(" = __src->data[__i]; ")
	}

	gen.output.WriteString("__result->types[__i] = AHOY_TYPE_INT; ")
	gen.output.WriteString("__result->data[__i] = (intptr_t)(")

	// Generate lambda body expression
	gen.generateNodeInternal(bodyExpr, false)

	gen.output.WriteString("); } ")
	gen.output.WriteString("__result; })")
}

// Generate inline filter code
func (gen *CodeGenerator) generateFilterInline(arrayNode *ahoy.ASTNode, lambda *ahoy.ASTNode) {
	// Parse lambda structure: Value contains param count, first N children are params, last child is body
	paramCount := 1
	if lambda.Value != "" {
		if count, err := strconv.Atoi(lambda.Value); err == nil {
			paramCount = count
		}
	}

	// Extract parameters and condition
	params := []string{}
	var condExpr *ahoy.ASTNode

	if paramCount == 1 && len(lambda.Children) == 1 {
		// Old format: single param in Value, body is first child
		params = []string{lambda.Value}
		condExpr = lambda.Children[0]
	} else if len(lambda.Children) > paramCount {
		// New format: first paramCount children are params, last is body
		for i := 0; i < paramCount; i++ {
			params = append(params, lambda.Children[i].Value)
		}
		condExpr = lambda.Children[paramCount]
	} else {
		// Fallback
		params = []string{"x"}
		condExpr = lambda.Children[0]
	}

	// Generate inline statement expression
	gen.output.WriteString("({ ")
	gen.output.WriteString("AhoyArray* __src = ")
	gen.generateNodeInternal(arrayNode, false)
	gen.output.WriteString("; ")
	gen.output.WriteString("AhoyArray* __result = malloc(sizeof(AhoyArray)); ")
	gen.output.WriteString("__result->capacity = __src->length; ")
	gen.output.WriteString("__result->data = malloc(__src->length * sizeof(intptr_t)); ")
	gen.output.WriteString("__result->types = malloc(__src->length * sizeof(AhoyValueType)); ")
	gen.output.WriteString("__result->is_typed = 0; ")
	gen.output.WriteString("__result->length = 0; ")
	gen.output.WriteString("for (int __i = 0; __i < __src->length; __i++) { ")

	// For multi-param lambdas, extract from nested array
	if len(params) > 1 {
		gen.output.WriteString("AhoyArray* __elem = (AhoyArray*)__src->data[__i]; ")
		for i, paramName := range params {
			gen.output.WriteString("int ")
			gen.output.WriteString(paramName)
			gen.output.WriteString(" = __elem->data[")
			gen.output.WriteString(strconv.Itoa(i))
			gen.output.WriteString("]; ")
		}
	} else {
		gen.output.WriteString("int ")
		gen.output.WriteString(params[0])
		gen.output.WriteString(" = __src->data[__i]; ")
	}

	gen.output.WriteString("if (")

	// Generate lambda condition expression
	gen.generateNodeInternal(condExpr, false)

	gen.output.WriteString(") { ")
	if len(params) > 1 {
		gen.output.WriteString("__result->types[__result->length] = AHOY_TYPE_INT; ")
		gen.output.WriteString("__result->data[__result->length++] = (intptr_t)__elem; ")
	} else {
		gen.output.WriteString("__result->types[__result->length] = AHOY_TYPE_INT; ")
		gen.output.WriteString("__result->data[__result->length++] = (intptr_t)")
		gen.output.WriteString(params[0])
		gen.output.WriteString("; ")
	}
	gen.output.WriteString("} } ")
	gen.output.WriteString("__result; })")
}

func (gen *CodeGenerator) writeTypeConstructors() {
	// Note: Vector2 and Color constructors removed
	// These types should be provided by imported libraries (e.g., raylib)
	// If needed, users can define their own constructor functions
}

func (gen *CodeGenerator) writeStructHelperFunctions() {
	// Generate print helper for each struct type
	// Track which structs we've processed to avoid duplicates (since we store both lowercase and capitalized)
	processed := make(map[string]bool)

	// Sort struct names for deterministic output
	structNames := make([]string, 0, len(gen.structs))
	for name := range gen.structs {
		structNames = append(structNames, name)
	}
	sort.Strings(structNames)

	// First pass: Add forward declarations
	for _, name := range structNames {
		structInfo := gen.structs[name]
		if processed[structInfo.Name] {
			continue
		}
		// Skip JSON structs - they don't have C representations
		if gen.jsonStructs[structInfo.Name] {
			continue
		}
		processed[structInfo.Name] = true
		cStructName := toCStructName(structInfo.Name)
		funcName := toCFuncName(structInfo.Name)
		gen.funcForwardDecls.WriteString("char* print_struct_helper_")
		gen.funcForwardDecls.WriteString(funcName)
		gen.funcForwardDecls.WriteString("(")
		gen.funcForwardDecls.WriteString(cStructName)
		gen.funcForwardDecls.WriteString(" obj);\n")
	}

	// Second pass: Add implementations
	processed = make(map[string]bool)
	for _, name := range structNames {
		structInfo := gen.structs[name]
		// Skip if already processed (avoid duplicates from lowercase/capitalized pairs)
		if processed[structInfo.Name] {
			continue
		}
		// Skip JSON structs - they don't have C representations
		if gen.jsonStructs[structInfo.Name] {
			continue
		}
		processed[structInfo.Name] = true

		cStructName := toCStructName(structInfo.Name)
		funcName := toCFuncName(structInfo.Name)
		gen.funcDecls.WriteString("\n// Print helper for ")
		gen.funcDecls.WriteString(structInfo.Name)
		gen.funcDecls.WriteString("\n")
		gen.funcDecls.WriteString("char* print_struct_helper_")
		gen.funcDecls.WriteString(funcName)
		gen.funcDecls.WriteString("(")
		gen.funcDecls.WriteString(cStructName)
		gen.funcDecls.WriteString(" obj) {\n")
		// Use malloc instead of static buffer to avoid overwrites in nested calls
		gen.funcDecls.WriteString("    char* buffer = malloc(1024);\n")
		gen.funcDecls.WriteString("    if (!buffer) return strdup(\"<out of memory>\");\n")

		// Anonymous structs use {} format, named structs use name{} format
		if strings.HasPrefix(structInfo.Name, "__anon_struct_") {
			gen.funcDecls.WriteString("    sprintf(buffer, \"{")
		} else {
			gen.funcDecls.WriteString("    sprintf(buffer, \"")
			gen.funcDecls.WriteString(structInfo.Name)
			gen.funcDecls.WriteString("{")
		}

		for i, field := range structInfo.Fields {
			if i > 0 {
				gen.funcDecls.WriteString(", ")
			}
			gen.funcDecls.WriteString(field.Name)
			// Anonymous structs use ": " (space), named structs use ":" (no space)
			if strings.HasPrefix(structInfo.Name, "__anon_struct_") {
				gen.funcDecls.WriteString(": ")
			} else {
				gen.funcDecls.WriteString(":")
			}

			// Add format specifier based on field type
			switch field.Type {
			case "int":
				gen.funcDecls.WriteString("%d")
			case "float", "double":
				gen.funcDecls.WriteString("%g")
			case "char*", "const char*":
				gen.funcDecls.WriteString("\\\"%s\\\"")
			case "char":
				gen.funcDecls.WriteString("%c")
			case "bool":
				gen.funcDecls.WriteString("%s")
			case "AhoyArray*":
				gen.funcDecls.WriteString("[]") // Show as empty array
			case "HashMap*":
				gen.funcDecls.WriteString("<>") // Show as empty dict
			default:
				// Check if it's a struct type that has a print helper
				if _, isStruct := gen.structs[strings.ToLower(field.Type)]; isStruct {
					gen.funcDecls.WriteString("%s")
				} else {
					gen.funcDecls.WriteString("%p")
				}
			}
		}

		// Close with } for all structs
		gen.funcDecls.WriteString("}\"")

		// Collect field values (arrays and dicts are already in the format string).
		// The separator must only be written when a value follows: a struct whose
		// fields are all arrays emitted `sprintf(buffer, "...", )` and the C
		// compiler rejected the empty expression.
		var values []string
		for _, field := range structInfo.Fields {
			// Skip arrays and dicts - they're already in the format string
			if field.Type == "AhoyArray*" || field.Type == "HashMap*" {
				continue
			}

			// For static fields, access the global variable instead of obj.field
			if field.IsStatic {
				staticFieldName := fmt.Sprintf("%s_%s", cStructName, field.Name)
				if field.Type == "bool" {
					values = append(values, fmt.Sprintf("%s ? \"true\" : \"false\"", staticFieldName))
				} else {
					values = append(values, staticFieldName)
				}
			} else if field.Type == "bool" {
				values = append(values, fmt.Sprintf("obj.%s ? \"true\" : \"false\"", field.Name))
			} else if field.Type == "char*" || field.Type == "const char*" {
				values = append(values, fmt.Sprintf("(obj.%s ? obj.%s : \"\")", field.Name, field.Name))
			} else if _, isStruct := gen.structs[strings.ToLower(field.Type)]; isStruct {
				// For struct fields, call their print helper
				values = append(values, fmt.Sprintf("print_struct_helper_%s(obj.%s)", strings.ToLower(field.Type), field.Name))
			} else {
				values = append(values, fmt.Sprintf("obj.%s", field.Name))
			}
		}
		if len(values) > 0 {
			gen.funcDecls.WriteString(", ")
			gen.funcDecls.WriteString(strings.Join(values, ", "))
		}

		gen.funcDecls.WriteString(");\n")
		gen.funcDecls.WriteString("    return buffer;\n")
		gen.funcDecls.WriteString("}\n")
	}
}

// writeMathHelperFunctions writes the math and geometry builtins the program
// uses. Each is written only when the program uses it, so a program that
// never takes a square root does not carry the square root.
// writeRandHelperFunctions emits ahoy_rand/ahoy_rand_range once, at top
// level. The call sites run during function-body generation (whose output
// buffer later becomes part of a function), so the definitions must be
// written here in the final assembly phase instead — writing them at the
// call site nests them inside the caller's body.
func (gen *CodeGenerator) writeRandHelperFunctions() {
	if !gen.randHelperEmitted {
		return
	}
	gen.funcDecls.WriteString("int ahoy_rand(void) { return rand(); }\n\n")
	gen.funcDecls.WriteString("int ahoy_rand_range(int lo, int hi) { if (hi <= lo) return lo; return lo + rand() % (hi - lo + 1); }\n\n")
}

func (gen *CodeGenerator) writeMathHelperFunctions() {
	if len(gen.mathBuiltins) == 0 {
		return
	} // The math and geometry builtins. Each is written only when the program
	// uses it, so a program that never takes a square root does not carry
	// the square root.
	if gen.mathBuiltins["abs"] {
		gen.funcForwardDecls.WriteString("double ahoy_abs(double x);\n")
		gen.funcDecls.WriteString("double ahoy_abs(double x) { return x < 0 ? -x : x; }\n\n")
	}
	if gen.mathBuiltins["min"] {
		gen.funcForwardDecls.WriteString("double ahoy_min(double a, double b);\n")
		gen.funcDecls.WriteString("double ahoy_min(double a, double b) { return a < b ? a : b; }\n\n")
	}
	if gen.mathBuiltins["max"] {
		gen.funcForwardDecls.WriteString("double ahoy_max(double a, double b);\n")
		gen.funcDecls.WriteString("double ahoy_max(double a, double b) { return a > b ? a : b; }\n\n")
	}
	if gen.mathBuiltins["clamp"] {
		gen.funcForwardDecls.WriteString("double ahoy_clamp(double x, double lo, double hi);\n")
		gen.funcDecls.WriteString("double ahoy_clamp(double x, double lo, double hi) { if (x < lo) return lo; if (x > hi) return hi; return x; }\n\n")
	}
	if gen.mathBuiltins["lerp"] {
		gen.funcForwardDecls.WriteString("double ahoy_lerp(double a, double b, double t);\n")
		gen.funcDecls.WriteString("double ahoy_lerp(double a, double b, double t) { return a + (b - a) * t; }\n\n")
	}
	if gen.mathBuiltins["sign"] {
		gen.funcForwardDecls.WriteString("int ahoy_sign(double x);\n")
		gen.funcDecls.WriteString("int ahoy_sign(double x) { return x > 0 ? 1 : (x < 0 ? -1 : 0); }\n\n")
	}
	if gen.mathBuiltins["floor"] {
		gen.funcForwardDecls.WriteString("double ahoy_floor(double x);\n")
		gen.funcDecls.WriteString("double ahoy_floor(double x) { return floor(x); }\n\n")
	}
	if gen.mathBuiltins["ceil"] {
		gen.funcForwardDecls.WriteString("double ahoy_ceil(double x);\n")
		gen.funcDecls.WriteString("double ahoy_ceil(double x) { return ceil(x); }\n\n")
	}
	if gen.mathBuiltins["round"] {
		gen.funcForwardDecls.WriteString("double ahoy_round(double x);\n")
		gen.funcDecls.WriteString("double ahoy_round(double x) { return round(x); }\n\n")
	}
	if gen.mathBuiltins["sqrt"] {
		gen.funcForwardDecls.WriteString("double ahoy_sqrt(double x);\n")
		gen.funcDecls.WriteString("double ahoy_sqrt(double x) { return x <= 0 ? 0 : sqrt(x); }\n\n")
	}
	if gen.mathBuiltins["pow"] {
		gen.funcForwardDecls.WriteString("double ahoy_pow(double x, double y);\n")
		gen.funcDecls.WriteString("double ahoy_pow(double x, double y) { return pow(x, y); }\n\n")
	}
	if gen.mathBuiltins["hypot"] {
		gen.funcForwardDecls.WriteString("double ahoy_hypot(double x, double y);\n")
		gen.funcDecls.WriteString("double ahoy_hypot(double x, double y) { return sqrt(x * x + y * y); }\n\n")
	}
	if gen.mathBuiltins["mod"] {
		gen.funcForwardDecls.WriteString("double ahoy_mod(double x, double y);\n")
		gen.funcDecls.WriteString("double ahoy_mod(double x, double y) { return y == 0 ? 0 : fmod(x, y); }\n\n")
	}
	if gen.mathBuiltins["sin"] {
		gen.funcForwardDecls.WriteString("double ahoy_sin(double x);\n")
		gen.funcDecls.WriteString("double ahoy_sin(double x) { return sin(x); }\n\n")
	}
	if gen.mathBuiltins["cos"] {
		gen.funcForwardDecls.WriteString("double ahoy_cos(double x);\n")
		gen.funcDecls.WriteString("double ahoy_cos(double x) { return cos(x); }\n\n")
	}
	if gen.mathBuiltins["tan"] {
		gen.funcForwardDecls.WriteString("double ahoy_tan(double x);\n")
		gen.funcDecls.WriteString("double ahoy_tan(double x) { return tan(x); }\n\n")
	}
	if gen.mathBuiltins["asin"] {
		gen.funcForwardDecls.WriteString("double ahoy_asin(double x);\n")
		gen.funcDecls.WriteString("double ahoy_asin(double x) { if (x < -1) x = -1; if (x > 1) x = 1; return asin(x); }\n\n")
	}
	if gen.mathBuiltins["acos"] {
		gen.funcForwardDecls.WriteString("double ahoy_acos(double x);\n")
		gen.funcDecls.WriteString("double ahoy_acos(double x) { if (x < -1) x = -1; if (x > 1) x = 1; return acos(x); }\n\n")
	}
	if gen.mathBuiltins["atan"] {
		gen.funcForwardDecls.WriteString("double ahoy_atan(double x);\n")
		gen.funcDecls.WriteString("double ahoy_atan(double x) { return atan(x); }\n\n")
	}
	if gen.mathBuiltins["atan2"] {
		gen.funcForwardDecls.WriteString("double ahoy_atan2(double y, double x);\n")
		gen.funcDecls.WriteString("double ahoy_atan2(double y, double x) { if (x == 0 && y == 0) return 0; return atan2(y, x); }\n\n")
	}
	if gen.mathBuiltins["fmod"] {
		gen.funcForwardDecls.WriteString("double ahoy_fmod(double x, double y);\n")
		gen.funcDecls.WriteString("double ahoy_fmod(double x, double y) { return y == 0 ? 0 : fmod(x, y); }\n\n")
	}
	if gen.mathBuiltins["ln"] {
		gen.funcForwardDecls.WriteString("double ahoy_ln(double x);\n")
		gen.funcDecls.WriteString("double ahoy_ln(double x) { return x <= 0 ? 0 : log(x); }\n\n")
	}
	if gen.mathBuiltins["exp"] {
		gen.funcForwardDecls.WriteString("double ahoy_exp(double x);\n")
		gen.funcDecls.WriteString("double ahoy_exp(double x) { return exp(x); }\n\n")
	}
	if gen.mathBuiltins["rect_contains"] {
		gen.funcForwardDecls.WriteString("bool ahoy_rect_contains(double x, double y, double rx, double ry, double rw, double rh);\n")
		gen.funcDecls.WriteString("bool ahoy_rect_contains(double x, double y, double rx, double ry, double rw, double rh) { return x >= rx && x <= rx + rw && y >= ry && y <= ry + rh; }\n\n")
	}
	if gen.mathBuiltins["rect_intersects"] {
		gen.funcForwardDecls.WriteString("bool ahoy_rect_intersects(double ax, double ay, double aw, double ah, double bx, double by, double bw, double bh);\n")
		gen.funcDecls.WriteString("bool ahoy_rect_intersects(double ax, double ay, double aw, double ah, double bx, double by, double bw, double bh) { return ax < bx + bw && ax + aw > bx && ay < by + bh && ay + ah > by; }\n\n")
	}

}

// writeFsStdlibHelpers emits the C behind the fs/path/clock/process
// stdlib builtins (path_join, fs_exists, fs_list, clock_ms, ...). Only the
// helpers the program actually calls are written. Every helper carries the
// ahoy_std_ prefix so it never collides with bell's glue.h, which defines
// same-named statics (ahoy_fs_list et al.) in game translation units.
//
// Portability: sys/stat.h and dirent.h exist on Linux and on Windows
// (mingw and the vendored tcc headers), so they ride the normal include
// list. unistd.h does NOT exist on tcc-win, fork/exec/waitpid do not exist
// on Windows at all, and mkdir takes one argument there — those ride an
// inline #ifdef block, and the process trio are documented Unix-only stubs
// on Windows (same contract as bell's glue.h).
func (gen *CodeGenerator) writeFsStdlibHelpers() {
	if len(gen.fsBuiltins) == 0 {
		return
	}
	use := func(name string) bool { return gen.fsBuiltins[name] }
	addInclude := func(name string) {
		if !gen.includes[name] {
			gen.includes[name] = true
			gen.orderedIncludes = append(gen.orderedIncludes, name)
		}
	}

	needStat := use("fs_exists") || use("fs_is_dir") || use("fs_mtime") ||
		use("fs_list") || use("fs_mkdirp")
	if needStat {
		addInclude("sys/stat.h")
	}
	if use("fs_list") {
		addInclude("dirent.h")
	}
	// getcwd/readlink/fork/waitpid live here on POSIX, direct.h on Windows.
	if use("cwd") || use("exe_dir") || use("spawn_detached") ||
		use("pid_alive") || use("proc_kill") || use("fs_mkdir") || use("fs_mkdirp") {
		gen.funcDecls.WriteString("#ifdef _WIN32\n")
		gen.funcDecls.WriteString("#include <direct.h>\n")
		gen.funcDecls.WriteString("#else\n")
		gen.funcDecls.WriteString("#include <unistd.h>\n")
		gen.funcDecls.WriteString("#include <sys/wait.h>\n")
		gen.funcDecls.WriteString("#include <signal.h>\n")
		gen.funcDecls.WriteString("#include <errno.h>\n")
		gen.funcDecls.WriteString("#endif\n")
	}

	gen.funcDecls.WriteString("// Filesystem/path/clock/process stdlib (ahoy_std_*)\n")

	// ---- paths: pure strings, both separators understood ----
	if use("path_join") {
		gen.funcDecls.WriteString("char* ahoy_std_path_join(const char* a, const char* b) {\n")
		gen.funcDecls.WriteString("    const char* left = (a && a[0]) ? a : \"\";\n")
		gen.funcDecls.WriteString("    const char* right = (b && b[0]) ? b : \"\";\n")
		gen.funcDecls.WriteString("    size_t la = strlen(left), lb = strlen(right);\n")
		gen.funcDecls.WriteString("    int slash = (la > 0 && (left[la-1] == '/' || left[la-1] == '\\\\'));\n")
		gen.funcDecls.WriteString("    char* out = (char*)malloc(la + (slash ? 0 : 1) + lb + 1);\n")
		gen.funcDecls.WriteString("    memcpy(out, left, la);\n")
		gen.funcDecls.WriteString("    if (!slash) out[la++] = '/';\n")
		gen.funcDecls.WriteString("    memcpy(out + la, right, lb + 1);\n")
		gen.funcDecls.WriteString("    return out;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("path_parent") {
		gen.funcDecls.WriteString("char* ahoy_std_path_parent(const char* path) {\n")
		gen.funcDecls.WriteString("    const char* p = (path && path[0]) ? path : \".\";\n")
		gen.funcDecls.WriteString("    size_t n = strlen(p), i, e;\n")
		gen.funcDecls.WriteString("    char* out;\n")
		gen.funcDecls.WriteString("    while (n > 0 && (p[n-1] == '/' || p[n-1] == '\\\\')) n--;\n")
		gen.funcDecls.WriteString("    if (n == 0) return strdup(\".\");\n")
		gen.funcDecls.WriteString("    if (n == 2 && p[1] == ':' && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z'))) return strdup(p);\n")
		gen.funcDecls.WriteString("    i = n;\n")
		gen.funcDecls.WriteString("    while (i > 0 && p[i-1] != '/' && p[i-1] != '\\\\') i--;\n")
		gen.funcDecls.WriteString("    if (i == 0) return strdup(\".\");\n")
		gen.funcDecls.WriteString("    e = i;\n")
		gen.funcDecls.WriteString("    while (e > 0 && (p[e-1] == '/' || p[e-1] == '\\\\')) e--;\n")
		gen.funcDecls.WriteString("    if (e == 0) e = i;\n")
		gen.funcDecls.WriteString("    out = (char*)malloc(e + 1);\n")
		gen.funcDecls.WriteString("    memcpy(out, p, e);\n")
		gen.funcDecls.WriteString("    out[e] = '\\0';\n")
		gen.funcDecls.WriteString("    return out;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("path_name") {
		gen.funcDecls.WriteString("char* ahoy_std_path_name(const char* path) {\n")
		gen.funcDecls.WriteString("    const char* p = path ? path : \"\";\n")
		gen.funcDecls.WriteString("    const char* s1 = strrchr(p, '/');\n")
		gen.funcDecls.WriteString("    const char* s2 = strrchr(p, '\\\\');\n")
		gen.funcDecls.WriteString("    const char* s = (s1 && s2) ? (s1 > s2 ? s1 : s2) : (s1 ? s1 : s2);\n")
		gen.funcDecls.WriteString("    return strdup(s ? s + 1 : p);\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("path_ends_with") {
		gen.funcDecls.WriteString("int ahoy_std_path_ends_with(const char* path, const char* suffix) {\n")
		gen.funcDecls.WriteString("    size_t lp, ls;\n")
		gen.funcDecls.WriteString("    if (!path || !suffix) return 0;\n")
		gen.funcDecls.WriteString("    lp = strlen(path); ls = strlen(suffix);\n")
		gen.funcDecls.WriteString("    if (ls > lp) return 0;\n")
		gen.funcDecls.WriteString("    return strcmp(path + lp - ls, suffix) == 0 ? 1 : 0;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// ---- stat core shared by exists/is_dir/mtime/mkdirp ----
	if needStat {
		gen.funcDecls.WriteString("int ahoy_std_stat_is_dir(const char* path) {\n")
		gen.funcDecls.WriteString("    struct stat st;\n")
		gen.funcDecls.WriteString("    if (!path || stat(path, &st) != 0) return 0;\n")
		gen.funcDecls.WriteString("    return S_ISDIR(st.st_mode) ? 1 : 0;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("fs_exists") {
		gen.funcDecls.WriteString("int ahoy_std_fs_exists(const char* path) {\n")
		gen.funcDecls.WriteString("    struct stat st;\n")
		gen.funcDecls.WriteString("    if (!path || !path[0]) return 0;\n")
		gen.funcDecls.WriteString("    return stat(path, &st) == 0 ? 1 : 0;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("fs_is_dir") {
		gen.funcDecls.WriteString("int ahoy_std_fs_is_dir(const char* path) {\n")
		gen.funcDecls.WriteString("    if (!path || !path[0]) return 0;\n")
		gen.funcDecls.WriteString("    return ahoy_std_stat_is_dir(path);\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("fs_mtime") {
		gen.funcDecls.WriteString("int ahoy_std_fs_mtime(const char* path) {\n")
		gen.funcDecls.WriteString("    struct stat st;\n")
		gen.funcDecls.WriteString("    if (!path || stat(path, &st) != 0) return 0;\n")
		gen.funcDecls.WriteString("    return (int)st.st_mtime;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// ---- mutations: mkdir wraps the 1-arg Windows spelling ----
	if use("fs_mkdir") || use("fs_mkdirp") {
		gen.funcDecls.WriteString("int ahoy_std_mkdir_one(const char* path) {\n")
		gen.funcDecls.WriteString("#ifdef _WIN32\n")
		gen.funcDecls.WriteString("    return _mkdir(path);\n")
		gen.funcDecls.WriteString("#else\n")
		gen.funcDecls.WriteString("    return mkdir(path, 0755);\n")
		gen.funcDecls.WriteString("#endif\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("fs_mkdir") {
		gen.funcDecls.WriteString("int ahoy_std_fs_mkdir(const char* path) {\n")
		gen.funcDecls.WriteString("    if (!path || !path[0]) return 0;\n")
		gen.funcDecls.WriteString("    return ahoy_std_mkdir_one(path) == 0 ? 1 : 0;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("fs_mkdirp") {
		gen.funcDecls.WriteString("int ahoy_std_fs_mkdirp(const char* path) {\n")
		gen.funcDecls.WriteString("    char tmp[2048];\n")
		gen.funcDecls.WriteString("    size_t len, i;\n")
		gen.funcDecls.WriteString("    if (!path || !path[0]) return 0;\n")
		gen.funcDecls.WriteString("    len = strlen(path);\n")
		gen.funcDecls.WriteString("    if (len >= sizeof(tmp)) return 0;\n")
		gen.funcDecls.WriteString("    memcpy(tmp, path, len + 1);\n")
		gen.funcDecls.WriteString("    for (i = 1; i < len; i++) {\n")
		gen.funcDecls.WriteString("        if (tmp[i] == '/' || tmp[i] == '\\\\') { tmp[i] = '\\0'; ahoy_std_mkdir_one(tmp); tmp[i] = (path[i] == '\\\\' ? '\\\\' : '/'); }\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    if (ahoy_std_mkdir_one(tmp) != 0 && !ahoy_std_stat_is_dir(tmp)) return 0;\n")
		gen.funcDecls.WriteString("    return 1;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("fs_write") {
		gen.funcDecls.WriteString("int ahoy_std_fs_write(const char* path, const char* text) {\n")
		gen.funcDecls.WriteString("    FILE* f;\n")
		gen.funcDecls.WriteString("    const char* body;\n")
		gen.funcDecls.WriteString("    size_t len, wrote;\n")
		gen.funcDecls.WriteString("    if (!path) return 0;\n")
		gen.funcDecls.WriteString("    f = fopen(path, \"wb\");\n")
		gen.funcDecls.WriteString("    if (!f) return 0;\n")
		gen.funcDecls.WriteString("    body = text ? text : \"\";\n")
		gen.funcDecls.WriteString("    len = strlen(body);\n")
		gen.funcDecls.WriteString("    wrote = fwrite(body, 1, len, f);\n")
		gen.funcDecls.WriteString("    fclose(f);\n")
		gen.funcDecls.WriteString("    return (wrote == len) ? 1 : 0;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("fs_remove") {
		gen.funcDecls.WriteString("int ahoy_std_fs_remove(const char* path) {\n")
		gen.funcDecls.WriteString("    if (!path || !path[0]) return 0;\n")
		gen.funcDecls.WriteString("    if (ahoy_std_stat_is_dir(path)) return (rmdir(path) == 0) ? 1 : 0;\n")
		gen.funcDecls.WriteString("    return (remove(path) == 0) ? 1 : 0;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("fs_copy") {
		gen.funcDecls.WriteString("int ahoy_std_fs_copy(const char* src, const char* dst) {\n")
		gen.funcDecls.WriteString("    FILE* in; FILE* out;\n")
		gen.funcDecls.WriteString("    char buf[8192];\n")
		gen.funcDecls.WriteString("    size_t n;\n")
		gen.funcDecls.WriteString("    int ok = 1;\n")
		gen.funcDecls.WriteString("    if (!src || !dst || !src[0] || !dst[0]) return 0;\n")
		gen.funcDecls.WriteString("    in = fopen(src, \"rb\");\n")
		gen.funcDecls.WriteString("    if (!in) return 0;\n")
		gen.funcDecls.WriteString("    out = fopen(dst, \"wb\");\n")
		gen.funcDecls.WriteString("    if (!out) { fclose(in); return 0; }\n")
		gen.funcDecls.WriteString("    while ((n = fread(buf, 1, sizeof(buf), in)) > 0) {\n")
		gen.funcDecls.WriteString("        if (fwrite(buf, 1, n, out) != n) { ok = 0; break; }\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    if (ferror(in)) ok = 0;\n")
		gen.funcDecls.WriteString("    fclose(in);\n")
		gen.funcDecls.WriteString("    fclose(out);\n")
		gen.funcDecls.WriteString("    if (!ok) { remove(dst); return 0; }\n")
		gen.funcDecls.WriteString("    return 1;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("fs_rename") {
		gen.funcDecls.WriteString("int ahoy_std_fs_rename(const char* from, const char* to) {\n")
		gen.funcDecls.WriteString("    if (!from || !to) return 0;\n")
		gen.funcDecls.WriteString("    return (rename(from, to) == 0) ? 1 : 0;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// ---- listing: names only, directories first, then A-Z ci ----
	if use("fs_list") {
		gen.funcDecls.WriteString("#define AHOY_STD_LIST_MAX 8192\n")
		gen.funcDecls.WriteString("static char ahoy_std_list_names[AHOY_STD_LIST_MAX][256];\n")
		gen.funcDecls.WriteString("static int ahoy_std_list_dirs[AHOY_STD_LIST_MAX];\n")
		gen.funcDecls.WriteString("int ahoy_std_list_cmp(const void* a, const void* b) {\n")
		gen.funcDecls.WriteString("    int ia = *(const int*)a, ib = *(const int*)b;\n")
		gen.funcDecls.WriteString("    size_t i;\n")
		gen.funcDecls.WriteString("    if (ahoy_std_list_dirs[ia] != ahoy_std_list_dirs[ib]) return ahoy_std_list_dirs[ib] - ahoy_std_list_dirs[ia];\n")
		gen.funcDecls.WriteString("    for (i = 0; ; i++) {\n")
		gen.funcDecls.WriteString("        unsigned char ca = (unsigned char)ahoy_std_list_names[ia][i];\n")
		gen.funcDecls.WriteString("        unsigned char cb = (unsigned char)ahoy_std_list_names[ib][i];\n")
		gen.funcDecls.WriteString("        int la = tolower(ca), lb = tolower(cb);\n")
		gen.funcDecls.WriteString("        if (la != lb) return la - lb;\n")
		gen.funcDecls.WriteString("        if (ca == '\\0') return 0;\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("}\n")
		gen.funcDecls.WriteString("AhoyArray* ahoy_std_fs_list(const char* dir) {\n")
		gen.funcDecls.WriteString("    AhoyArray* arr = (AhoyArray*)malloc(sizeof(AhoyArray));\n")
		gen.funcDecls.WriteString("    DIR* d;\n")
		gen.funcDecls.WriteString("    struct dirent* entry;\n")
		gen.funcDecls.WriteString("    int order[AHOY_STD_LIST_MAX];\n")
		gen.funcDecls.WriteString("    int count = 0, i;\n")
		gen.funcDecls.WriteString("    arr->length = 0;\n")
		gen.funcDecls.WriteString("    arr->capacity = 4;\n")
		gen.funcDecls.WriteString("    arr->data = (intptr_t*)malloc(4 * sizeof(intptr_t));\n")
		gen.funcDecls.WriteString("    arr->types = (AhoyValueType*)malloc(4 * sizeof(AhoyValueType));\n")
		gen.funcDecls.WriteString("    arr->is_typed = 1;\n")
		gen.funcDecls.WriteString("    arr->element_type = AHOY_TYPE_STRING;\n")
		gen.funcDecls.WriteString("    if (!dir || !dir[0]) return arr;\n")
		gen.funcDecls.WriteString("    d = opendir(dir);\n")
		gen.funcDecls.WriteString("    if (!d) return arr;\n")
		gen.funcDecls.WriteString("    while ((entry = readdir(d)) != NULL && count < AHOY_STD_LIST_MAX) {\n")
		gen.funcDecls.WriteString("        const char* name = entry->d_name;\n")
		gen.funcDecls.WriteString("        size_t n = strlen(name);\n")
		gen.funcDecls.WriteString("        char full[2304];\n")
		gen.funcDecls.WriteString("        if (n == 0 || n >= 256) continue;\n")
		gen.funcDecls.WriteString("        if (strcmp(name, \".\") == 0 || strcmp(name, \"..\") == 0) continue;\n")
		gen.funcDecls.WriteString("        memcpy(ahoy_std_list_names[count], name, n + 1);\n")
		gen.funcDecls.WriteString("        snprintf(full, sizeof(full), \"%s/%s\", dir, name);\n")
		gen.funcDecls.WriteString("        ahoy_std_list_dirs[count] = ahoy_std_stat_is_dir(full);\n")
		gen.funcDecls.WriteString("        order[count] = count;\n")
		gen.funcDecls.WriteString("        count++;\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    closedir(d);\n")
		gen.funcDecls.WriteString("    qsort(order, (size_t)count, sizeof(int), ahoy_std_list_cmp);\n")
		gen.funcDecls.WriteString("    for (i = 0; i < count; i++) {\n")
		gen.funcDecls.WriteString("        char* piece = strdup(ahoy_std_list_names[order[i]]);\n")
		gen.funcDecls.WriteString("        if (arr->length == arr->capacity) {\n")
		gen.funcDecls.WriteString("            arr->capacity *= 2;\n")
		gen.funcDecls.WriteString("            arr->data = (intptr_t*)realloc(arr->data, arr->capacity * sizeof(intptr_t));\n")
		gen.funcDecls.WriteString("            arr->types = (AhoyValueType*)realloc(arr->types, arr->capacity * sizeof(AhoyValueType));\n")
		gen.funcDecls.WriteString("        }\n")
		gen.funcDecls.WriteString("        arr->data[arr->length] = (intptr_t)piece;\n")
		gen.funcDecls.WriteString("        arr->types[arr->length] = AHOY_TYPE_STRING;\n")
		gen.funcDecls.WriteString("        arr->length++;\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    return arr;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// ---- whole-file read: fresh string, "" when missing ----
	if use("fs_read_text") {
		gen.funcDecls.WriteString("#define AHOY_STD_READ_MAX (8 * 1024 * 1024)\n")
		gen.funcDecls.WriteString("char* ahoy_std_fs_read_text(const char* path) {\n")
		gen.funcDecls.WriteString("    FILE* f;\n")
		gen.funcDecls.WriteString("    long size;\n")
		gen.funcDecls.WriteString("    size_t n;\n")
		gen.funcDecls.WriteString("    char* out;\n")
		gen.funcDecls.WriteString("    if (!path || !path[0]) return strdup(\"\");\n")
		gen.funcDecls.WriteString("    f = fopen(path, \"rb\");\n")
		gen.funcDecls.WriteString("    if (!f) return strdup(\"\");\n")
		gen.funcDecls.WriteString("    fseek(f, 0, SEEK_END);\n")
		gen.funcDecls.WriteString("    size = ftell(f);\n")
		gen.funcDecls.WriteString("    fseek(f, 0, SEEK_SET);\n")
		gen.funcDecls.WriteString("    if (size < 0 || size > AHOY_STD_READ_MAX) { fclose(f); return strdup(\"\"); }\n")
		gen.funcDecls.WriteString("    out = (char*)malloc((size_t)size + 1);\n")
		gen.funcDecls.WriteString("    n = fread(out, 1, (size_t)size, f);\n")
		gen.funcDecls.WriteString("    fclose(f);\n")
		gen.funcDecls.WriteString("    out[n] = '\\0';\n")
		gen.funcDecls.WriteString("    return out;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// ---- clock ----
	if use("clock_string") {
		gen.funcDecls.WriteString("char* ahoy_std_clock_string(void) {\n")
		gen.funcDecls.WriteString("    char buf[16];\n")
		gen.funcDecls.WriteString("    time_t t = time(NULL);\n")
		gen.funcDecls.WriteString("    struct tm* lt = localtime(&t);\n")
		gen.funcDecls.WriteString("    if (!lt) return strdup(\"--:--:--\");\n")
		gen.funcDecls.WriteString("    snprintf(buf, sizeof(buf), \"%02d:%02d:%02d\", lt->tm_hour, lt->tm_min, lt->tm_sec);\n")
		gen.funcDecls.WriteString("    return strdup(buf);\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("clock_ms") {
		gen.funcDecls.WriteString("double ahoy_std_clock_ms(void) {\n")
		gen.funcDecls.WriteString("#if defined(CLOCK_MONOTONIC) && !defined(_WIN32)\n")
		gen.funcDecls.WriteString("    struct timespec ts;\n")
		gen.funcDecls.WriteString("    clock_gettime(CLOCK_MONOTONIC, &ts);\n")
		gen.funcDecls.WriteString("    return (double)ts.tv_sec * 1000.0 + (double)ts.tv_nsec / 1000000.0;\n")
		gen.funcDecls.WriteString("#else\n")
		gen.funcDecls.WriteString("    return (double)clock() * 1000.0 / (double)CLOCKS_PER_SEC;\n")
		gen.funcDecls.WriteString("#endif\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// ---- place ----
	if use("cwd") {
		gen.funcDecls.WriteString("char* ahoy_std_cwd(void) {\n")
		gen.funcDecls.WriteString("    char* buf = (char*)malloc(4096);\n")
		gen.funcDecls.WriteString("#ifdef _WIN32\n")
		gen.funcDecls.WriteString("    if (_getcwd(buf, 4096) != NULL) return buf;\n")
		gen.funcDecls.WriteString("#else\n")
		gen.funcDecls.WriteString("    if (getcwd(buf, 4096) != NULL) return buf;\n")
		gen.funcDecls.WriteString("#endif\n")
		gen.funcDecls.WriteString("    buf[0] = '\\0';\n")
		gen.funcDecls.WriteString("    return buf;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("exe_dir") {
		gen.funcDecls.WriteString("#ifdef _WIN32\n")
		gen.funcDecls.WriteString("__declspec(dllimport) unsigned long __stdcall GetModuleFileNameA(void* module, char* filename, unsigned long size);\n")
		gen.funcDecls.WriteString("#endif\n")
		gen.funcDecls.WriteString("char* ahoy_std_exe_dir(void) {\n")
		gen.funcDecls.WriteString("    char* buf = (char*)malloc(4096);\n")
		gen.funcDecls.WriteString("#ifdef _WIN32\n")
		gen.funcDecls.WriteString("    {\n")
		gen.funcDecls.WriteString("        unsigned long n = GetModuleFileNameA(NULL, buf, 4096);\n")
		gen.funcDecls.WriteString("        if (n > 0 && n < 4096) {\n")
		gen.funcDecls.WriteString("            char* s1 = strrchr(buf, '\\\\');\n")
		gen.funcDecls.WriteString("            char* s2 = strrchr(buf, '/');\n")
		gen.funcDecls.WriteString("            char* s = (s1 && s2) ? (s1 > s2 ? s1 : s2) : (s1 ? s1 : s2);\n")
		gen.funcDecls.WriteString("            if (s) { *s = '\\0'; return buf; }\n")
		gen.funcDecls.WriteString("        }\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("#else\n")
		gen.funcDecls.WriteString("    {\n")
		gen.funcDecls.WriteString("        ssize_t n = readlink(\"/proc/self/exe\", buf, 4095);\n")
		gen.funcDecls.WriteString("        if (n > 0) {\n")
		gen.funcDecls.WriteString("            char* s;\n")
		gen.funcDecls.WriteString("            buf[n] = '\\0';\n")
		gen.funcDecls.WriteString("            s = strrchr(buf, '/');\n")
		gen.funcDecls.WriteString("            if (s) { *s = '\\0'; return buf; }\n")
		gen.funcDecls.WriteString("        }\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("#endif\n")
		gen.funcDecls.WriteString("    buf[0] = '\\0';\n")
		gen.funcDecls.WriteString("    return buf;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// ---- processes: Unix only, stubs on Windows (bell's contract) ----
	if use("spawn_detached") {
		gen.funcDecls.WriteString("int ahoy_std_spawn_detached(const char* cmd) {\n")
		gen.funcDecls.WriteString("#ifdef _WIN32\n")
		gen.funcDecls.WriteString("    (void)cmd;\n")
		gen.funcDecls.WriteString("    return -1;\n")
		gen.funcDecls.WriteString("#else\n")
		gen.funcDecls.WriteString("    int pid;\n")
		gen.funcDecls.WriteString("    if (!cmd || !cmd[0]) return -1;\n")
		gen.funcDecls.WriteString("    pid = (int)fork();\n")
		gen.funcDecls.WriteString("    if (pid < 0) return -1;\n")
		gen.funcDecls.WriteString("    if (pid == 0) {\n")
		gen.funcDecls.WriteString("        if (setsid() < 0) _exit(127);\n")
		gen.funcDecls.WriteString("        execl(\"/bin/sh\", \"sh\", \"-c\", cmd, (char*)NULL);\n")
		gen.funcDecls.WriteString("        _exit(127);\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    return pid;\n")
		gen.funcDecls.WriteString("#endif\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("pid_alive") {
		gen.funcDecls.WriteString("int ahoy_std_pid_alive(int pid) {\n")
		gen.funcDecls.WriteString("#ifdef _WIN32\n")
		gen.funcDecls.WriteString("    (void)pid;\n")
		gen.funcDecls.WriteString("    return 0;\n")
		gen.funcDecls.WriteString("#else\n")
		gen.funcDecls.WriteString("    int status = 0;\n")
		gen.funcDecls.WriteString("    pid_t r;\n")
		gen.funcDecls.WriteString("    if (pid <= 0) return 0;\n")
		gen.funcDecls.WriteString("    r = waitpid((pid_t)pid, &status, WNOHANG);\n")
		gen.funcDecls.WriteString("    if (r == (pid_t)pid) return 0;\n")
		gen.funcDecls.WriteString("    if (r == 0) return 1;\n")
		gen.funcDecls.WriteString("    if (errno == ECHILD) {\n")
		gen.funcDecls.WriteString("        if (kill((pid_t)pid, 0) == 0) return 1;\n")
		gen.funcDecls.WriteString("        return 0;\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    return 0;\n")
		gen.funcDecls.WriteString("#endif\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("proc_kill") {
		gen.funcDecls.WriteString("int ahoy_std_proc_kill(int pid) {\n")
		gen.funcDecls.WriteString("#ifdef _WIN32\n")
		gen.funcDecls.WriteString("    (void)pid;\n")
		gen.funcDecls.WriteString("    return 0;\n")
		gen.funcDecls.WriteString("#else\n")
		gen.funcDecls.WriteString("    if (pid <= 0) return 0;\n")
		gen.funcDecls.WriteString("    if (kill((pid_t)-pid, SIGTERM) == 0) return 1;\n")
		gen.funcDecls.WriteString("    if (kill((pid_t)pid, SIGTERM) == 0) return 1;\n")
		gen.funcDecls.WriteString("    return 0;\n")
		gen.funcDecls.WriteString("#endif\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("open_folder") {
		gen.funcDecls.WriteString("int ahoy_std_open_folder(const char* path) {\n")
		gen.funcDecls.WriteString("    char cmd[2304];\n")
		gen.funcDecls.WriteString("    const char* p = (path && path[0]) ? path : \".\";\n")
		gen.funcDecls.WriteString("#ifdef _WIN32\n")
		gen.funcDecls.WriteString("    snprintf(cmd, sizeof(cmd), \"explorer \\\"%s\\\"\", p);\n")
		gen.funcDecls.WriteString("#else\n")
		gen.funcDecls.WriteString("    snprintf(cmd, sizeof(cmd), \"xdg-open \\\"%s\\\" >/dev/null 2>&1 &\", p);\n")
		gen.funcDecls.WriteString("#endif\n")
		gen.funcDecls.WriteString("    return (system(cmd) == 0) ? 1 : 0;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// ---- shell quoting + clipboard ----
	if use("shell_quote") {
		gen.funcDecls.WriteString("char* ahoy_std_shell_quote(const char* text) {\n")
		gen.funcDecls.WriteString("    const char* s = text ? text : \"\";\n")
		gen.funcDecls.WriteString("    size_t n = 2, i; char* out; size_t o = 0;\n")
		gen.funcDecls.WriteString("    for (i = 0; s[i]; i++) n += (s[i] == '\\'') ? 4 : 1;\n")
		gen.funcDecls.WriteString("    out = (char*)malloc(n + 1); if (!out) return strdup(\"''\");\n")
		gen.funcDecls.WriteString("    out[o++] = '\\'';\n")
		gen.funcDecls.WriteString("    for (i = 0; s[i]; i++) {\n")
		gen.funcDecls.WriteString("        if (s[i] == '\\'') { out[o++]='\\''; out[o++]='\\\\'; out[o++]='\\''; out[o++]='\\''; }\n")
		gen.funcDecls.WriteString("        else out[o++] = s[i];\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    out[o++] = '\\''; out[o] = 0;\n")
		gen.funcDecls.WriteString("    return out;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("clipboard_set") {
		gen.funcDecls.WriteString("void ahoy_std_clipboard_set(const char* text) {\n")
		gen.funcDecls.WriteString("    const char* t = text ? text : \"\";\n")
		gen.funcDecls.WriteString("#if defined(RAYLIB_H)\n")
		gen.funcDecls.WriteString("    SetClipboardText(t);\n")
		gen.funcDecls.WriteString("#elif defined(SDL_clipboard_h_)\n")
		gen.funcDecls.WriteString("    SDL_SetClipboardText(t);\n")
		gen.funcDecls.WriteString("#elif defined(_WIN32)\n")
		gen.funcDecls.WriteString("    { FILE* p = _popen(\"clip\", \"w\"); if (p) { fwrite(t, 1, strlen(t), p); _pclose(p); } }\n")
		gen.funcDecls.WriteString("#else\n")
		gen.funcDecls.WriteString("    { FILE* p = popen(\"wl-copy 2>/dev/null || xclip -selection clipboard 2>/dev/null || xsel --clipboard --input 2>/dev/null\", \"w\"); if (p) { fwrite(t, 1, strlen(t), p); pclose(p); } }\n")
		gen.funcDecls.WriteString("#endif\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// ---- environment + raw pointer lanes ----
	if use("env_get") {
		gen.funcDecls.WriteString("char* ahoy_std_env_get(const char* name) {\n")
		gen.funcDecls.WriteString("    const char* v = (name && name[0]) ? getenv(name) : NULL;\n")
		gen.funcDecls.WriteString("    return strdup(v ? v : \"\");\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("ptr_u8_at") || use("ptr_set_u8") {
		gen.funcDecls.WriteString("int ahoy_std_ptr_u8_at(void* p, int i) { return p ? (int)((unsigned char*)p)[i] : 0; }\n")
		gen.funcDecls.WriteString("void ahoy_std_ptr_set_u8(void* p, int i, int v) { if (p) ((unsigned char*)p)[i] = (unsigned char)v; }\n\n")
	}
	if use("ptr_i32_at") || use("ptr_set_i32") {
		gen.funcDecls.WriteString("int ahoy_std_ptr_i32_at(void* p, int i) { return p ? ((int*)p)[i] : 0; }\n")
		gen.funcDecls.WriteString("void ahoy_std_ptr_set_i32(void* p, int i, int v) { if (p) ((int*)p)[i] = v; }\n\n")
	}
	if use("ptr_f32_at") || use("ptr_set_f32") {
		gen.funcDecls.WriteString("float ahoy_std_ptr_f32_at(void* p, int i) { return p ? ((float*)p)[i] : 0.0f; }\n")
		gen.funcDecls.WriteString("void ahoy_std_ptr_set_f32(void* p, int i, float v) { if (p) ((float*)p)[i] = v; }\n\n")
	}
	if use("ptr_str_at") {
		gen.funcDecls.WriteString("char* ahoy_std_ptr_str_at(void* p, int i) { if (!p) return \"\"; { char* s = ((char**)p)[i]; return s ? s : \"\"; } }\n\n")
	}

	// ---- raw byte <-> string conversion ----
	if use("bytes_to_string") {
		gen.funcDecls.WriteString("char* ahoy_std_bytes_to_string(AhoyArray* bytes) {\n")
		gen.funcDecls.WriteString("    char* out; int i, n;\n")
		gen.funcDecls.WriteString("    if (!bytes) return strdup(\"\");\n")
		gen.funcDecls.WriteString("    n = bytes->length; out = (char*)malloc((size_t)n + 1);\n")
		gen.funcDecls.WriteString("    if (!out) return strdup(\"\");\n")
		gen.funcDecls.WriteString("    for (i = 0; i < n; i++) out[i] = (char)(bytes->data[i] & 255);\n")
		gen.funcDecls.WriteString("    out[n] = 0; return out;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("string_to_bytes") {
		gen.funcDecls.WriteString("AhoyArray* ahoy_std_string_to_bytes(const char* text) {\n")
		gen.funcDecls.WriteString("    AhoyArray* arr = (AhoyArray*)malloc(sizeof(AhoyArray));\n")
		gen.funcDecls.WriteString("    const char* s = text ? text : \"\"; int i, n = (int)strlen(s);\n")
		gen.funcDecls.WriteString("    arr->length = n; arr->capacity = n > 0 ? n : 1; arr->is_typed = 1; arr->element_type = AHOY_TYPE_INT;\n")
		gen.funcDecls.WriteString("    arr->data = (intptr_t*)malloc((size_t)arr->capacity * sizeof(intptr_t));\n")
		gen.funcDecls.WriteString("    arr->types = (AhoyValueType*)malloc((size_t)arr->capacity * sizeof(AhoyValueType));\n")
		gen.funcDecls.WriteString("    for (i = 0; i < n; i++) { arr->data[i] = (intptr_t)(unsigned char)s[i]; arr->types[i] = AHOY_TYPE_INT; }\n")
		gen.funcDecls.WriteString("    return arr;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// ---- binary file I/O: array[int] byte images ----
	if use("fs_read_bytes") {
		gen.funcDecls.WriteString("AhoyArray* ahoy_std_fs_read_bytes(const char* path) {\n")
		gen.funcDecls.WriteString("    AhoyArray* arr = (AhoyArray*)malloc(sizeof(AhoyArray));\n")
		gen.funcDecls.WriteString("    arr->length = 0; arr->capacity = 1;\n")
		gen.funcDecls.WriteString("    arr->data = (intptr_t*)malloc(sizeof(intptr_t));\n")
		gen.funcDecls.WriteString("    arr->types = (AhoyValueType*)malloc(sizeof(AhoyValueType));\n")
		gen.funcDecls.WriteString("    arr->is_typed = 1; arr->element_type = AHOY_TYPE_INT;\n")
		gen.funcDecls.WriteString("    {\n")
		gen.funcDecls.WriteString("        FILE* f; long n; size_t got, i; unsigned char* tmp;\n")
		gen.funcDecls.WriteString("        if (!path || !path[0]) return arr;\n")
		gen.funcDecls.WriteString("        f = fopen(path, \"rb\"); if (!f) return arr;\n")
		gen.funcDecls.WriteString("        fseek(f, 0, SEEK_END); n = ftell(f); fseek(f, 0, SEEK_SET);\n")
		gen.funcDecls.WriteString("        if (n < 0) { fclose(f); return arr; }\n")
		gen.funcDecls.WriteString("        if (n > 64 * 1024 * 1024) n = 64 * 1024 * 1024;\n")
		gen.funcDecls.WriteString("        if (n < 1) n = 1;\n")
		gen.funcDecls.WriteString("        arr->data = (intptr_t*)realloc(arr->data, (size_t)n * sizeof(intptr_t));\n")
		gen.funcDecls.WriteString("        arr->types = (AhoyValueType*)realloc(arr->types, (size_t)n * sizeof(AhoyValueType));\n")
		gen.funcDecls.WriteString("        tmp = (unsigned char*)malloc((size_t)n); if (!tmp) { fclose(f); return arr; }\n")
		gen.funcDecls.WriteString("        got = fread(tmp, 1, (size_t)n, f); fclose(f);\n")
		gen.funcDecls.WriteString("        for (i = 0; i < got; i++) { arr->data[i] = (intptr_t)tmp[i]; arr->types[i] = AHOY_TYPE_INT; }\n")
		gen.funcDecls.WriteString("        arr->length = (int)got; arr->capacity = (int)(n > 0 ? n : 1);\n")
		gen.funcDecls.WriteString("        free(tmp);\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    return arr;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if use("fs_write_bytes") {
		gen.funcDecls.WriteString("int ahoy_std_fs_write_bytes(const char* path, AhoyArray* bytes) {\n")
		gen.funcDecls.WriteString("    FILE* f; int i;\n")
		gen.funcDecls.WriteString("    if (!path || !bytes) return 0;\n")
		gen.funcDecls.WriteString("    f = fopen(path, \"wb\"); if (!f) return 0;\n")
		gen.funcDecls.WriteString("    for (i = 0; i < bytes->length; i++) { unsigned char b = (unsigned char)(bytes->data[i] & 255); fwrite(&b, 1, 1, f); }\n")
		gen.funcDecls.WriteString("    fclose(f); return 1;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// ---- synchronous command capture (tools, lint, probes) ----
	if use("exec_capture") {
		gen.funcDecls.WriteString("char* ahoy_std_exec_capture(const char* cmd) {\n")
		gen.funcDecls.WriteString("    FILE* p; char* out; char* merged; size_t len = 0, n;\n")
		gen.funcDecls.WriteString("    if (!cmd || !cmd[0]) return strdup(\"\");\n")
		gen.funcDecls.WriteString("    merged = (char*)malloc(strlen(cmd) + 9);\n")
		gen.funcDecls.WriteString("    if (!merged) return strdup(\"\");\n")
		gen.funcDecls.WriteString("    sprintf(merged, \"(%s) 2>&1\", cmd);\n")
		gen.funcDecls.WriteString("#ifdef _WIN32\n")
		gen.funcDecls.WriteString("    p = _popen(merged, \"r\");\n")
		gen.funcDecls.WriteString("#else\n")
		gen.funcDecls.WriteString("    p = popen(merged, \"r\");\n")
		gen.funcDecls.WriteString("#endif\n")
		gen.funcDecls.WriteString("    free(merged);\n")
		gen.funcDecls.WriteString("    if (!p) return strdup(\"\");\n")
		gen.funcDecls.WriteString("    out = (char*)malloc(1024 * 1024 + 1);\n")
		gen.funcDecls.WriteString("    if (!out) {\n")
		gen.funcDecls.WriteString("#ifdef _WIN32\n        _pclose(p);\n#else\n        pclose(p);\n#endif\n        return strdup(\"\");\n    }\n")
		gen.funcDecls.WriteString("    while (len < 1024 * 1024) {\n")
		gen.funcDecls.WriteString("        n = fread(out + len, 1, 1024 * 1024 - len, p);\n")
		gen.funcDecls.WriteString("        if (n == 0) break;\n")
		gen.funcDecls.WriteString("        len += n;\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    out[len] = 0;\n")
		gen.funcDecls.WriteString("#ifdef _WIN32\n    _pclose(p);\n#else\n    pclose(p);\n#endif\n")
		gen.funcDecls.WriteString("    return out;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
}

// writeSbStdlibHelpers emits the growable text-builder runtime behind the
// sb_* builtins. A builder is a small integer handle into a fixed pool; the
// buffer grows by doubling. sb_text returns the live buffer (copy it with
// `"" + sb_text(h)` when it must survive another append).
func (gen *CodeGenerator) writeSbStdlibHelpers() {
	if len(gen.sbBuiltins) == 0 {
		return
	}
	gen.funcDecls.WriteString("// Growable text builders (sb_*)\n")
	gen.funcDecls.WriteString("#define AHOY_STD_SB_MAX 64\n")
	gen.funcDecls.WriteString("static char* ahoy_std_sb_buf[AHOY_STD_SB_MAX];\n")
	gen.funcDecls.WriteString("static int ahoy_std_sb_len[AHOY_STD_SB_MAX];\n")
	gen.funcDecls.WriteString("static int ahoy_std_sb_cap[AHOY_STD_SB_MAX];\n")
	if gen.sbBuiltins["sb_new"] {
		gen.funcDecls.WriteString("int ahoy_std_sb_new(void) {\n")
		gen.funcDecls.WriteString("    int i;\n")
		gen.funcDecls.WriteString("    for (i = 0; i < AHOY_STD_SB_MAX; i++) {\n")
		gen.funcDecls.WriteString("        if (!ahoy_std_sb_buf[i]) {\n")
		gen.funcDecls.WriteString("            ahoy_std_sb_cap[i] = 1024;\n")
		gen.funcDecls.WriteString("            ahoy_std_sb_buf[i] = (char*)malloc(1024);\n")
		gen.funcDecls.WriteString("            ahoy_std_sb_buf[i][0] = 0;\n")
		gen.funcDecls.WriteString("            ahoy_std_sb_len[i] = 0;\n")
		gen.funcDecls.WriteString("            return i;\n")
		gen.funcDecls.WriteString("        }\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    return -1;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if gen.sbBuiltins["sb_add"] || gen.sbBuiltins["sb_add_int"] || gen.sbBuiltins["sb_add_float"] {
		gen.funcDecls.WriteString("void ahoy_std_sb_add(int h, const char* text) {\n")
		gen.funcDecls.WriteString("    size_t need;\n")
		gen.funcDecls.WriteString("    if (h < 0 || h >= AHOY_STD_SB_MAX || !ahoy_std_sb_buf[h] || !text) return;\n")
		gen.funcDecls.WriteString("    need = (size_t)ahoy_std_sb_len[h] + strlen(text) + 1;\n")
		gen.funcDecls.WriteString("    while ((int)need > ahoy_std_sb_cap[h]) {\n")
		gen.funcDecls.WriteString("        ahoy_std_sb_cap[h] *= 2;\n")
		gen.funcDecls.WriteString("        ahoy_std_sb_buf[h] = (char*)realloc(ahoy_std_sb_buf[h], (size_t)ahoy_std_sb_cap[h]);\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    strcat(ahoy_std_sb_buf[h], text);\n")
		gen.funcDecls.WriteString("    ahoy_std_sb_len[h] = (int)strlen(ahoy_std_sb_buf[h]);\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if gen.sbBuiltins["sb_add_int"] {
		gen.funcDecls.WriteString("void ahoy_std_sb_add_int(int h, int value) {\n")
		gen.funcDecls.WriteString("    char tmp[32]; snprintf(tmp, sizeof(tmp), \"%d\", value);\n")
		gen.funcDecls.WriteString("    ahoy_std_sb_add(h, tmp);\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if gen.sbBuiltins["sb_add_float"] {
		gen.funcDecls.WriteString("void ahoy_std_sb_add_float(int h, double value) {\n")
		gen.funcDecls.WriteString("    char tmp[64]; size_t n;\n")
		gen.funcDecls.WriteString("    snprintf(tmp, sizeof(tmp), \"%.3f\", value);\n")
		gen.funcDecls.WriteString("    n = strlen(tmp);\n")
		gen.funcDecls.WriteString("    while (n > 0 && tmp[n-1] == '0') tmp[--n] = 0;\n")
		gen.funcDecls.WriteString("    if (n > 0 && tmp[n-1] == '.') tmp[--n] = 0;\n")
		gen.funcDecls.WriteString("    ahoy_std_sb_add(h, tmp);\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if gen.sbBuiltins["sb_text"] {
		gen.funcDecls.WriteString("char* ahoy_std_sb_text(int h) {\n")
		gen.funcDecls.WriteString("    if (h < 0 || h >= AHOY_STD_SB_MAX || !ahoy_std_sb_buf[h]) return \"\";\n")
		gen.funcDecls.WriteString("    return ahoy_std_sb_buf[h];\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if gen.sbBuiltins["sb_length"] {
		gen.funcDecls.WriteString("int ahoy_std_sb_length(int h) {\n")
		gen.funcDecls.WriteString("    if (h < 0 || h >= AHOY_STD_SB_MAX) return 0;\n")
		gen.funcDecls.WriteString("    return ahoy_std_sb_len[h];\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if gen.sbBuiltins["sb_clear"] {
		gen.funcDecls.WriteString("void ahoy_std_sb_clear(int h) {\n")
		gen.funcDecls.WriteString("    if (h < 0 || h >= AHOY_STD_SB_MAX || !ahoy_std_sb_buf[h]) return;\n")
		gen.funcDecls.WriteString("    ahoy_std_sb_buf[h][0] = 0; ahoy_std_sb_len[h] = 0;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if gen.sbBuiltins["sb_free"] {
		gen.funcDecls.WriteString("void ahoy_std_sb_free(int h) {\n")
		gen.funcDecls.WriteString("    if (h < 0 || h >= AHOY_STD_SB_MAX) return;\n")
		gen.funcDecls.WriteString("    free(ahoy_std_sb_buf[h]); ahoy_std_sb_buf[h] = 0;\n")
		gen.funcDecls.WriteString("    ahoy_std_sb_len[h] = 0; ahoy_std_sb_cap[h] = 0;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if gen.sbBuiltins["sb_save"] {
		gen.funcDecls.WriteString("int ahoy_std_sb_save(int h, const char* path) {\n")
		gen.funcDecls.WriteString("    FILE* f; size_t len, wrote;\n")
		gen.funcDecls.WriteString("    if (h < 0 || h >= AHOY_STD_SB_MAX || !ahoy_std_sb_buf[h] || !path) return 0;\n")
		gen.funcDecls.WriteString("    f = fopen(path, \"wb\"); if (!f) return 0;\n")
		gen.funcDecls.WriteString("    len = strlen(ahoy_std_sb_buf[h]);\n")
		gen.funcDecls.WriteString("    wrote = fwrite(ahoy_std_sb_buf[h], 1, len, f);\n")
		gen.funcDecls.WriteString("    fclose(f); return (wrote == len) ? 1 : 0;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
}

func (gen *CodeGenerator) writeStringHelperFunctions() {
	if len(gen.stringMethods) == 0 {
		return
	}

	gen.includes["ctype.h"] = true // For tolower/toupper/isspace in strip
	if !contains(gen.orderedIncludes, "ctype.h") {
		gen.orderedIncludes = append(gen.orderedIncludes, "ctype.h")
	}
	gen.includes["regex.h"] = true // For regex matching

	// Helper function to duplicate strings
	gen.funcDecls.WriteString("\n// String Helper Functions\n")
	gen.funcForwardDecls.WriteString("char* ahoy_string_dup(const char* src);\n")
	gen.funcForwardDecls.WriteString("char* ahoy_string_dup(const char* src);\n")
	gen.funcDecls.WriteString("char* ahoy_string_dup(const char* src) {\n")
	gen.funcDecls.WriteString("    if (!src) return NULL;\n")
	gen.funcDecls.WriteString("    char* dest = malloc(strlen(src) + 1);\n")
	gen.funcDecls.WriteString("    strcpy(dest, src);\n")
	gen.funcDecls.WriteString("    return dest;\n")
	gen.funcDecls.WriteString("}\n\n")
	// dupe is the canonical spelling; dup stays as an alias.
	gen.funcForwardDecls.WriteString("char* ahoy_string_dupe(const char* src);\n")
	gen.funcDecls.WriteString("char* ahoy_string_dupe(const char* src) {\n")
	gen.funcDecls.WriteString("    if (!src) return NULL;\n")
	gen.funcDecls.WriteString("    char* dest = malloc(strlen(src) + 1);\n")
	gen.funcDecls.WriteString("    strcpy(dest, src);\n")
	gen.funcDecls.WriteString("    return dest;\n")
	gen.funcDecls.WriteString("}\n\n")

	// Phase 5: overflow-checked allocation. Any len*size that wraps returns NULL
	// so callers fail closed instead of under-allocating (CWE-190 -> CWE-122).
	gen.funcForwardDecls.WriteString("void* ahoy_checked_calloc(size_t n, size_t size);\n")
	gen.funcDecls.WriteString("void* ahoy_checked_calloc(size_t n, size_t size) {\n")
	gen.funcDecls.WriteString("    if (n != 0 && size > ((size_t)-1) / n) return NULL;\n")
	gen.funcDecls.WriteString("    return calloc(n, size);\n")
	gen.funcDecls.WriteString("}\n\n")
	gen.funcForwardDecls.WriteString("void* ahoy_checked_malloc(size_t n);\n")
	gen.funcDecls.WriteString("void* ahoy_checked_malloc(size_t n) {\n")
	gen.funcDecls.WriteString("    if (n == (size_t)-1) return NULL;\n")
	gen.funcDecls.WriteString("    return malloc(n);\n")
	gen.funcDecls.WriteString("}\n\n")
	// Concatenation helper (+ on two strings)
	if gen.stringMethods["concat"] {
		gen.funcForwardDecls.WriteString("char* ahoy_string_concat(const char* a, const char* b);\n")
		gen.funcForwardDecls.WriteString("char* ahoy_string_concat(const char* a, const char* b);\n")
		gen.funcDecls.WriteString("char* ahoy_string_concat(const char* a, const char* b) {\n")
		gen.funcDecls.WriteString("    if (!a) a = \"\";\n")
		gen.funcDecls.WriteString("    if (!b) b = \"\";\n")
		gen.funcDecls.WriteString("    size_t la = strlen(a), lb = strlen(b);\n")
		gen.funcDecls.WriteString("    char* out = malloc(la + lb + 1);\n")
		gen.funcDecls.WriteString("    memcpy(out, a, la);\n")
		gen.funcDecls.WriteString("    memcpy(out + la, b, lb + 1);\n")
		gen.funcDecls.WriteString("    return out;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// string slice (s[lo:hi]): fresh copy, bounds clamped (byte-based)
	if gen.stringMethods["slice"] {
		gen.funcForwardDecls.WriteString("char* ahoy_string_slice(const char* s, int lo, int hi);\n")
		gen.funcForwardDecls.WriteString("char* ahoy_string_slice(const char* s, int lo, int hi);\n")
		gen.funcDecls.WriteString("char* ahoy_string_slice(const char* s, int lo, int hi) {\n")
		gen.funcDecls.WriteString("    int len, start, end, n;\n")
		gen.funcDecls.WriteString("    char* out;\n")
		gen.funcDecls.WriteString("    if (!s) s = \"\";\n")
		gen.funcDecls.WriteString("    len = strlen(s);\n")
		gen.funcDecls.WriteString("    start = lo < 0 ? 0 : lo;\n")
		gen.funcDecls.WriteString("    end = hi > len ? len : hi;\n")
		gen.funcDecls.WriteString("    if (end < start) end = start;\n")
		gen.funcDecls.WriteString("    n = end - start;\n")
		gen.funcDecls.WriteString("    out = malloc(n + 1);\n")
		gen.funcDecls.WriteString("    memcpy(out, s + start, n);\n")
		gen.funcDecls.WriteString("    out[n] = 0;\n")
		gen.funcDecls.WriteString("    return out;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// length method
	if gen.stringMethods["length"] {
		gen.funcForwardDecls.WriteString("int ahoy_string_length(const char* str);\n")
		gen.funcForwardDecls.WriteString("int ahoy_string_length(const char* str);\n")
		gen.funcDecls.WriteString("int ahoy_string_length(const char* str) {\n")
		gen.funcDecls.WriteString("    return str ? strlen(str) : 0;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// upper method
	if gen.stringMethods["upper"] {
		gen.funcForwardDecls.WriteString("char* ahoy_string_upper(const char* str);\n")
		gen.funcDecls.WriteString("char* ahoy_string_upper(const char* str) {\n")
		gen.funcDecls.WriteString("    if (!str) return NULL;\n")
		gen.funcDecls.WriteString("    char* result = ahoy_string_dup(str);\n")
		gen.funcDecls.WriteString("    for (int i = 0; result[i]; i++) {\n")
		gen.funcDecls.WriteString("        result[i] = toupper(result[i]);\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    return result;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// contains_ci method - case-insensitive substring (tolower loop: no strings.h needed)
	if gen.stringMethods["contains_ci"] {
		gen.funcForwardDecls.WriteString("bool ahoy_string_contains_ci(const char* str, const char* substr);\n")
		gen.funcDecls.WriteString("bool ahoy_string_contains_ci(const char* str, const char* substr) {\n")
		gen.funcDecls.WriteString("    size_t i, j, n, m;\n")
		gen.funcDecls.WriteString("    if (!str || !substr || !substr[0]) return false;\n")
		gen.funcDecls.WriteString("    n = strlen(str); m = strlen(substr);\n")
		gen.funcDecls.WriteString("    if (m > n) return false;\n")
		gen.funcDecls.WriteString("    for (i = 0; i + m <= n; i++) {\n")
		gen.funcDecls.WriteString("        for (j = 0; j < m; j++) {\n")
		gen.funcDecls.WriteString("            if (tolower((unsigned char)str[i + j]) != tolower((unsigned char)substr[j])) break;\n")
		gen.funcDecls.WriteString("        }\n")
		gen.funcDecls.WriteString("        if (j == m) return true;\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    return false;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// lower method
	if gen.stringMethods["lower"] {
		gen.funcForwardDecls.WriteString("char* ahoy_string_lower(const char* str);\n")
		gen.funcDecls.WriteString("char* ahoy_string_lower(const char* str) {\n")
		gen.funcDecls.WriteString("    if (!str) return NULL;\n")
		gen.funcDecls.WriteString("    char* result = ahoy_string_dup(str);\n")
		gen.funcDecls.WriteString("    for (int i = 0; result[i]; i++) {\n")
		gen.funcDecls.WriteString("        result[i] = tolower(result[i]);\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    return result;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// replace method
	if gen.stringMethods["replace"] {
		gen.funcForwardDecls.WriteString("char* ahoy_string_replace(const char* str, const char* old, const char* new_str);\n")
		gen.funcDecls.WriteString("char* ahoy_string_replace(const char* str, const char* old, const char* new_str) {\n")
		gen.funcDecls.WriteString("    if (!str || !old || !new_str) return ahoy_string_dup(str);\n")
		gen.funcDecls.WriteString("    int count = 0;\n")
		gen.funcDecls.WriteString("    const char* tmp = str;\n")
		gen.funcDecls.WriteString("    while ((tmp = strstr(tmp, old))) {\n")
		gen.funcDecls.WriteString("        count++;\n")
		gen.funcDecls.WriteString("        tmp += strlen(old);\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    int old_len = strlen(old);\n")
		gen.funcDecls.WriteString("    int new_len = strlen(new_str);\n")
		gen.funcDecls.WriteString("    int result_len = strlen(str) + count * (new_len - old_len);\n")
		gen.funcDecls.WriteString("    char* result = malloc(result_len + 1);\n")
		gen.funcDecls.WriteString("    char* ptr = result;\n")
		gen.funcDecls.WriteString("    while (*str) {\n")
		gen.funcDecls.WriteString("        if (strstr(str, old) == str) {\n")
		gen.funcDecls.WriteString("            strcpy(ptr, new_str);\n")
		gen.funcDecls.WriteString("            ptr += new_len;\n")
		gen.funcDecls.WriteString("            str += old_len;\n")
		gen.funcDecls.WriteString("        } else {\n")
		gen.funcDecls.WriteString("            *ptr++ = *str++;\n")
		gen.funcDecls.WriteString("        }\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    *ptr = '\\0';\n")
		gen.funcDecls.WriteString("    return result;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// contains method
	if gen.stringMethods["contains"] {
		gen.funcForwardDecls.WriteString("bool ahoy_string_contains(const char* str, const char* substr);\n")
		gen.funcForwardDecls.WriteString("bool ahoy_string_contains(const char* str, const char* substr);\n")
		gen.funcDecls.WriteString("bool ahoy_string_contains(const char* str, const char* substr) {\n")
		gen.funcDecls.WriteString("    if (!str || !substr) return false;\n")
		gen.funcDecls.WriteString("    return strstr(str, substr) != NULL;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// strip method
	if gen.stringMethods["strip"] {
		gen.funcForwardDecls.WriteString("char* ahoy_string_strip(const char* str);\n")
		gen.funcForwardDecls.WriteString("char* ahoy_string_strip(const char* str);\n")
		gen.funcDecls.WriteString("char* ahoy_string_strip(const char* str) {\n")
		gen.funcDecls.WriteString("    if (!str) return NULL;\n")
		gen.funcDecls.WriteString("    while (*str && isspace(*str)) str++;\n")
		gen.funcDecls.WriteString("    if (!*str) return ahoy_string_dup(\"\");\n")
		gen.funcDecls.WriteString("    const char* end = str + strlen(str) - 1;\n")
		gen.funcDecls.WriteString("    while (end > str && isspace(*end)) end--;\n")
		gen.funcDecls.WriteString("    int len = end - str + 1;\n")
		gen.funcDecls.WriteString("    char* result = malloc(len + 1);\n")
		gen.funcDecls.WriteString("    strncpy(result, str, len);\n")
		gen.funcDecls.WriteString("    result[len] = '\\0';\n")
		gen.funcDecls.WriteString("    return result;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// count method
	if gen.stringMethods["count"] {
		gen.funcForwardDecls.WriteString("int ahoy_string_count(const char* str, const char* substr);\n")
		gen.funcDecls.WriteString("int ahoy_string_count(const char* str, const char* substr) {\n")
		gen.funcDecls.WriteString("    if (!str || !substr) return 0;\n")
		gen.funcDecls.WriteString("    int count = 0;\n")
		gen.funcDecls.WriteString("    const char* tmp = str;\n")
		gen.funcDecls.WriteString("    while ((tmp = strstr(tmp, substr))) {\n")
		gen.funcDecls.WriteString("        count++;\n")
		gen.funcDecls.WriteString("        tmp += strlen(substr);\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    return count;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// lpad method
	if gen.stringMethods["lpad"] {
		gen.funcForwardDecls.WriteString("char* ahoy_string_lpad(const char* str, int length, const char* pad);\n")
		gen.funcDecls.WriteString("char* ahoy_string_lpad(const char* str, int length, const char* pad) {\n")
		gen.funcDecls.WriteString("    if (!str || !pad) return ahoy_string_dup(str);\n")
		gen.funcDecls.WriteString("    int str_len = strlen(str);\n")
		gen.funcDecls.WriteString("    if (str_len >= length) return ahoy_string_dup(str);\n")
		gen.funcDecls.WriteString("    int pad_len = length - str_len;\n")
		gen.funcDecls.WriteString("    char* result = malloc(length + 1);\n")
		gen.funcDecls.WriteString("    int pad_char_len = strlen(pad);\n")
		gen.funcDecls.WriteString("    for (int i = 0; i < pad_len; i++) {\n")
		gen.funcDecls.WriteString("        result[i] = pad[i % pad_char_len];\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    strcpy(result + pad_len, str);\n")
		gen.funcDecls.WriteString("    return result;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// rpad method
	if gen.stringMethods["rpad"] {
		gen.funcForwardDecls.WriteString("char* ahoy_string_rpad(const char* str, int length, const char* pad);\n")
		gen.funcDecls.WriteString("char* ahoy_string_rpad(const char* str, int length, const char* pad) {\n")
		gen.funcDecls.WriteString("    if (!str || !pad) return ahoy_string_dup(str);\n")
		gen.funcDecls.WriteString("    int str_len = strlen(str);\n")
		gen.funcDecls.WriteString("    if (str_len >= length) return ahoy_string_dup(str);\n")
		gen.funcDecls.WriteString("    int pad_len = length - str_len;\n")
		gen.funcDecls.WriteString("    char* result = malloc(length + 1);\n")
		gen.funcDecls.WriteString("    strcpy(result, str);\n")
		gen.funcDecls.WriteString("    int pad_char_len = strlen(pad);\n")
		gen.funcDecls.WriteString("    for (int i = 0; i < pad_len; i++) {\n")
		gen.funcDecls.WriteString("        result[str_len + i] = pad[i % pad_char_len];\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    result[length] = '\\0';\n")
		gen.funcDecls.WriteString("    return result;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// pad method
	if gen.stringMethods["pad"] {
		gen.funcForwardDecls.WriteString("char* ahoy_string_pad(const char* str, int length, const char* pad);\n")
		gen.funcDecls.WriteString("char* ahoy_string_pad(const char* str, int length, const char* pad) {\n")
		gen.funcDecls.WriteString("    if (!str || !pad) return ahoy_string_dup(str);\n")
		gen.funcDecls.WriteString("    int str_len = strlen(str);\n")
		gen.funcDecls.WriteString("    if (str_len >= length) return ahoy_string_dup(str);\n")
		gen.funcDecls.WriteString("    int total_pad = length - str_len;\n")
		gen.funcDecls.WriteString("    int left_pad = total_pad / 2;\n")
		gen.funcDecls.WriteString("    int right_pad = total_pad - left_pad;\n")
		gen.funcDecls.WriteString("    char* result = malloc(length + 1);\n")
		gen.funcDecls.WriteString("    int pad_char_len = strlen(pad);\n")
		gen.funcDecls.WriteString("    for (int i = 0; i < left_pad; i++) {\n")
		gen.funcDecls.WriteString("        result[i] = pad[i % pad_char_len];\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    strcpy(result + left_pad, str);\n")
		gen.funcDecls.WriteString("    for (int i = 0; i < right_pad; i++) {\n")
		gen.funcDecls.WriteString("        result[left_pad + str_len + i] = pad[i % pad_char_len];\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    result[length] = '\\0';\n")
		gen.funcDecls.WriteString("    return result;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// match method (regex)
	if gen.stringMethods["match"] {
		gen.funcForwardDecls.WriteString("bool ahoy_string_match(const char* str, const char* pattern);\n")
		gen.funcForwardDecls.WriteString("bool ahoy_string_match(const char* str, const char* pattern);\n")
		gen.funcDecls.WriteString("bool ahoy_string_match(const char* str, const char* pattern) {\n")
		gen.funcDecls.WriteString("    if (!str || !pattern) return false;\n")
		gen.funcDecls.WriteString("    regex_t regex;\n")
		gen.funcDecls.WriteString("    int ret = regcomp(&regex, pattern, REG_EXTENDED | REG_NOSUB);\n")
		gen.funcDecls.WriteString("    if (ret) return false;\n")
		gen.funcDecls.WriteString("    ret = regexec(&regex, str, 0, NULL, 0);\n")
		gen.funcDecls.WriteString("    regfree(&regex);\n")
		gen.funcDecls.WriteString("    return ret == 0;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// get_file method
	if gen.stringMethods["get_file"] {
		gen.funcForwardDecls.WriteString("char* ahoy_string_get_file(const char* path);\n")
		gen.funcForwardDecls.WriteString("char* ahoy_string_get_file(const char* path);\n")
		gen.funcDecls.WriteString("char* ahoy_string_get_file(const char* path) {\n")
		gen.funcDecls.WriteString("    if (!path) return NULL;\n")
		gen.funcDecls.WriteString("    const char* filename = strrchr(path, '/');\n")
		gen.funcDecls.WriteString("    if (!filename) filename = strrchr(path, '\\\\');\n")
		gen.funcDecls.WriteString("    if (!filename) return ahoy_string_dup(path);\n")
		gen.funcDecls.WriteString("    return ahoy_string_dup(filename + 1);\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// Case conversion methods - these are more complex, so provide simplified versions
	if gen.stringMethods["camel_case"] {
		gen.funcForwardDecls.WriteString("char* ahoy_string_camel_case(const char* str);\n")
		gen.funcDecls.WriteString("char* ahoy_string_camel_case(const char* str) {\n")
		gen.funcDecls.WriteString("    if (!str) return NULL;\n")
		gen.funcDecls.WriteString("    char* result = malloc(strlen(str) + 1);\n")
		gen.funcDecls.WriteString("    int j = 0;\n")
		gen.funcDecls.WriteString("    bool capitalize_next = false;\n")
		gen.funcDecls.WriteString("    bool first = true;\n")
		gen.funcDecls.WriteString("    for (int i = 0; str[i]; i++) {\n")
		gen.funcDecls.WriteString("        if (str[i] == ' ' || str[i] == '_' || str[i] == '-') {\n")
		gen.funcDecls.WriteString("            capitalize_next = true;\n")
		gen.funcDecls.WriteString("        } else if (capitalize_next) {\n")
		gen.funcDecls.WriteString("            result[j++] = toupper(str[i]);\n")
		gen.funcDecls.WriteString("            capitalize_next = false;\n")
		gen.funcDecls.WriteString("        } else if (first) {\n")
		gen.funcDecls.WriteString("            result[j++] = tolower(str[i]);\n")
		gen.funcDecls.WriteString("            first = false;\n")
		gen.funcDecls.WriteString("        } else {\n")
		gen.funcDecls.WriteString("            result[j++] = str[i];\n")
		gen.funcDecls.WriteString("        }\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    result[j] = '\\0';\n")
		gen.funcDecls.WriteString("    return result;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	if gen.stringMethods["snake_case"] {
		gen.funcForwardDecls.WriteString("char* ahoy_string_snake_case(const char* str);\n")
		gen.funcDecls.WriteString("char* ahoy_string_snake_case(const char* str) {\n")
		gen.funcDecls.WriteString("    if (!str) return NULL;\n")
		gen.funcDecls.WriteString("    char* result = malloc(strlen(str) * 2 + 1);\n")
		gen.funcDecls.WriteString("    int j = 0;\n")
		gen.funcDecls.WriteString("    for (int i = 0; str[i]; i++) {\n")
		gen.funcDecls.WriteString("        if (str[i] == ' ' || str[i] == '-') {\n")
		gen.funcDecls.WriteString("            result[j++] = '_';\n")
		gen.funcDecls.WriteString("        } else if (isupper(str[i]) && i > 0) {\n")
		gen.funcDecls.WriteString("            result[j++] = '_';\n")
		gen.funcDecls.WriteString("            result[j++] = tolower(str[i]);\n")
		gen.funcDecls.WriteString("        } else {\n")
		gen.funcDecls.WriteString("            result[j++] = tolower(str[i]);\n")
		gen.funcDecls.WriteString("        }\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    result[j] = '\\0';\n")
		gen.funcDecls.WriteString("    return result;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	if gen.stringMethods["pascal_case"] {
		gen.funcForwardDecls.WriteString("char* ahoy_string_pascal_case(const char* str);\n")
		gen.funcDecls.WriteString("char* ahoy_string_pascal_case(const char* str) {\n")
		gen.funcDecls.WriteString("    if (!str) return NULL;\n")
		gen.funcDecls.WriteString("    char* result = malloc(strlen(str) + 1);\n")
		gen.funcDecls.WriteString("    int j = 0;\n")
		gen.funcDecls.WriteString("    bool capitalize_next = true;\n")
		gen.funcDecls.WriteString("    for (int i = 0; str[i]; i++) {\n")
		gen.funcDecls.WriteString("        if (str[i] == ' ' || str[i] == '_' || str[i] == '-') {\n")
		gen.funcDecls.WriteString("            capitalize_next = true;\n")
		gen.funcDecls.WriteString("        } else if (capitalize_next) {\n")
		gen.funcDecls.WriteString("            result[j++] = toupper(str[i]);\n")
		gen.funcDecls.WriteString("            capitalize_next = false;\n")
		gen.funcDecls.WriteString("        } else {\n")
		gen.funcDecls.WriteString("            result[j++] = tolower(str[i]);\n")
		gen.funcDecls.WriteString("        }\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    result[j] = '\\0';\n")
		gen.funcDecls.WriteString("    return result;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	if gen.stringMethods["kebab_case"] {
		gen.funcForwardDecls.WriteString("char* ahoy_string_kebab_case(const char* str);\n")
		gen.funcDecls.WriteString("char* ahoy_string_kebab_case(const char* str) {\n")
		gen.funcDecls.WriteString("    if (!str) return NULL;\n")
		gen.funcDecls.WriteString("    char* result = malloc(strlen(str) * 2 + 1);\n")
		gen.funcDecls.WriteString("    int j = 0;\n")
		gen.funcDecls.WriteString("    for (int i = 0; str[i]; i++) {\n")
		gen.funcDecls.WriteString("        if (str[i] == ' ' || str[i] == '_') {\n")
		gen.funcDecls.WriteString("            result[j++] = '-';\n")
		gen.funcDecls.WriteString("        } else if (isupper(str[i]) && i > 0) {\n")
		gen.funcDecls.WriteString("            result[j++] = '-';\n")
		gen.funcDecls.WriteString("            result[j++] = tolower(str[i]);\n")
		gen.funcDecls.WriteString("        } else {\n")
		gen.funcDecls.WriteString("            result[j++] = tolower(str[i]);\n")
		gen.funcDecls.WriteString("        }\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    result[j] = '\\0';\n")
		gen.funcDecls.WriteString("    return result;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// split method - returns array of strings (simplified)
	if gen.stringMethods["split"] {
		// Generates elements as an array; an empty piece stays an element:
		// "a,,b" splits into three. strtok used to collapse runs and returned
		// char**, which the array-typed result could not use.
		gen.funcDecls.WriteString("// Note: split returns an AhoyArray of strings\n")
		gen.funcForwardDecls.WriteString("AhoyArray* ahoy_string_split_array(const char* str, const char* delim);\n")
		gen.funcDecls.WriteString("AhoyArray* ahoy_string_split_array(const char* str, const char* delim) {\n")
		gen.funcDecls.WriteString("    AhoyArray* arr = (AhoyArray*)malloc(sizeof(AhoyArray));\n")
		gen.funcDecls.WriteString("    arr->length = 0;\n")
		gen.funcDecls.WriteString("    arr->capacity = 4;\n")
		gen.funcDecls.WriteString("    arr->data = (intptr_t*)malloc(4 * sizeof(intptr_t));\n")
		gen.funcDecls.WriteString("    arr->types = (AhoyValueType*)malloc(4 * sizeof(AhoyValueType));\n")
		gen.funcDecls.WriteString("    arr->is_typed = 1;\n")
		gen.funcDecls.WriteString("    arr->element_type = AHOY_TYPE_STRING;\n")
		gen.funcDecls.WriteString("    if (!str) return arr;\n")
		gen.funcDecls.WriteString("    size_t dlen = delim ? strlen(delim) : 0;\n")
		gen.funcDecls.WriteString("    const char* start = str;\n")
		gen.funcDecls.WriteString("    for (;;) {\n")
		gen.funcDecls.WriteString("        const char* hit = dlen ? strstr(start, delim) : NULL;\n")
		gen.funcDecls.WriteString("        size_t len = hit ? (size_t)(hit - start) : strlen(start);\n")
		gen.funcDecls.WriteString("        char* piece = (char*)malloc(len + 1);\n")
		gen.funcDecls.WriteString("        memcpy(piece, start, len);\n")
		gen.funcDecls.WriteString("        piece[len] = '\\0';\n")
		gen.funcDecls.WriteString("        if (arr->length == arr->capacity) {\n")
		gen.funcDecls.WriteString("            arr->capacity = arr->capacity > 0 ? arr->capacity * 2 : 4;\n")
		gen.funcDecls.WriteString("            arr->data = (intptr_t*)realloc(arr->data, arr->capacity * sizeof(intptr_t));\n")
		gen.funcDecls.WriteString("            arr->types = (AhoyValueType*)realloc(arr->types, arr->capacity * sizeof(AhoyValueType));\n")
		gen.funcDecls.WriteString("        }\n")
		gen.funcDecls.WriteString("        arr->data[arr->length] = (intptr_t)piece;\n")
		gen.funcDecls.WriteString("        arr->types[arr->length] = AHOY_TYPE_STRING;\n")
		gen.funcDecls.WriteString("        arr->length++;\n")
		gen.funcDecls.WriteString("        if (!hit) break;\n")
		gen.funcDecls.WriteString("        start = hit + dlen;\n")
		gen.funcDecls.WriteString("    }\n")
		gen.funcDecls.WriteString("    return arr;\n")
		gen.funcDecls.WriteString("}\n\n")
	}

	// Byte-level UTF-8-safe editing (Tier-3 Feature 2). Positions snap down
	// to lead bytes so ops never split a sequence; insert_at encodes a
	// Unicode codepoint (1-3 bytes, '?' when out of range). Ported from
	// bell's glue.h ahoy_str_* so the same text-area code can move to Ahoy.
	if gen.stringMethods["byte_at"] {
		gen.funcForwardDecls.WriteString("int ahoy_string_byte_at(const char* text, int i);\n")
		gen.funcForwardDecls.WriteString("int ahoy_string_byte_at(const char* text, int i);\n")
		gen.funcDecls.WriteString("int ahoy_string_byte_at(const char* text, int i) {\n")
		gen.funcDecls.WriteString("    const char* base = text ? text : \"\";\n")
		gen.funcDecls.WriteString("    size_t n = strlen(base);\n")
		gen.funcDecls.WriteString("    if (i < 0 || (size_t)i >= n) return -1;\n")
		gen.funcDecls.WriteString("    return (unsigned char)base[i];\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if gen.stringMethods["byte_len"] {
		gen.funcForwardDecls.WriteString("int ahoy_string_byte_len(const char* text);\n")
		gen.funcForwardDecls.WriteString("int ahoy_string_byte_len(const char* text);\n")
		gen.funcDecls.WriteString("int ahoy_string_byte_len(const char* text) {\n")
		gen.funcDecls.WriteString("    return (int)strlen(text ? text : \"\");\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	// Shared snap helper: defined once when any snapping op is used.
	if gen.stringMethods["prefix"] || gen.stringMethods["byte_slice"] ||
		gen.stringMethods["insert_at"] || gen.stringMethods["delete_range"] {
		gen.funcDecls.WriteString("static int ahoy_string_is_cont(const char* s, size_t i) {\n")
		gen.funcDecls.WriteString("    return ((unsigned char)s[i] & 0xC0) == 0x80;\n")
		gen.funcDecls.WriteString("}\n")
		gen.funcForwardDecls.WriteString("static size_t ahoy_string_snap(const char* s, size_t n, size_t pos);\n")
		gen.funcDecls.WriteString("static size_t ahoy_string_snap(const char* s, size_t n, size_t pos) {\n")
		gen.funcDecls.WriteString("    while (pos > 0 && pos < n && ahoy_string_is_cont(s, pos)) pos--;\n")
		gen.funcDecls.WriteString("    if (pos > n) pos = n;\n")
		gen.funcDecls.WriteString("    return pos;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if gen.stringMethods["prefix"] {
		gen.funcForwardDecls.WriteString("char* ahoy_string_prefix(const char* text, int n);\n")
		gen.funcForwardDecls.WriteString("char* ahoy_string_prefix(const char* text, int n);\n")
		gen.funcDecls.WriteString("char* ahoy_string_prefix(const char* text, int n) {\n")
		gen.funcDecls.WriteString("    const char* base = text ? text : \"\";\n")
		gen.funcDecls.WriteString("    size_t len = strlen(base);\n")
		gen.funcDecls.WriteString("    size_t k = ahoy_string_snap(base, len, n < 0 ? 0 : (size_t)n);\n")
		gen.funcDecls.WriteString("    char* out = malloc(k + 1);\n")
		gen.funcDecls.WriteString("    memcpy(out, base, k);\n")
		gen.funcDecls.WriteString("    out[k] = 0;\n")
		gen.funcDecls.WriteString("    return out;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if gen.stringMethods["byte_slice"] {
		gen.funcForwardDecls.WriteString("char* ahoy_string_byte_slice(const char* text, int a, int b);\n")
		gen.funcForwardDecls.WriteString("char* ahoy_string_byte_slice(const char* text, int a, int b);\n")
		gen.funcDecls.WriteString("char* ahoy_string_byte_slice(const char* text, int a, int b) {\n")
		gen.funcDecls.WriteString("    const char* base = text ? text : \"\";\n")
		gen.funcDecls.WriteString("    size_t len = strlen(base);\n")
		gen.funcDecls.WriteString("    size_t s0 = ahoy_string_snap(base, len, a < 0 ? 0 : (size_t)a);\n")
		gen.funcDecls.WriteString("    size_t s1 = ahoy_string_snap(base, len, b < 0 ? 0 : (size_t)b);\n")
		gen.funcDecls.WriteString("    if (s1 < s0) s1 = s0;\n")
		gen.funcDecls.WriteString("    char* out = malloc(s1 - s0 + 1);\n")
		gen.funcDecls.WriteString("    memcpy(out, base + s0, s1 - s0);\n")
		gen.funcDecls.WriteString("    out[s1 - s0] = 0;\n")
		gen.funcDecls.WriteString("    return out;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if gen.stringMethods["insert_at"] {
		gen.funcForwardDecls.WriteString("char* ahoy_string_insert_at(const char* text, int pos, int ch);\n")
		gen.funcDecls.WriteString("char* ahoy_string_insert_at(const char* text, int pos, int ch) {\n")
		gen.funcDecls.WriteString("    const char* base = text ? text : \"\";\n")
		gen.funcDecls.WriteString("    size_t len = strlen(base);\n")
		gen.funcDecls.WriteString("    size_t at = ahoy_string_snap(base, len, pos < 0 ? 0 : (size_t)pos);\n")
		gen.funcDecls.WriteString("    char enc[4]; int nb = 1;\n")
		gen.funcDecls.WriteString("    if (ch < 0) ch = 0;\n")
		gen.funcDecls.WriteString("    if (ch < 0x80) { enc[0] = (char)ch; nb = 1; }\n")
		gen.funcDecls.WriteString("    else if (ch < 0x800) { enc[0] = (char)(0xC0 | (ch >> 6)); enc[1] = (char)(0x80 | (ch & 0x3F)); nb = 2; }\n")
		gen.funcDecls.WriteString("    else if (ch < 0x10000) { enc[0] = (char)(0xE0 | (ch >> 12)); enc[1] = (char)(0x80 | ((ch >> 6) & 0x3F)); enc[2] = (char)(0x80 | (ch & 0x3F)); nb = 3; }\n")
		gen.funcDecls.WriteString("    else { enc[0] = '?'; nb = 1; }\n")
		gen.funcDecls.WriteString("    char* out = malloc(len + (size_t)nb + 1);\n")
		gen.funcDecls.WriteString("    memcpy(out, base, at);\n")
		gen.funcDecls.WriteString("    memcpy(out + at, enc, (size_t)nb);\n")
		gen.funcDecls.WriteString("    memcpy(out + at + (size_t)nb, base + at, len - at + 1);\n")
		gen.funcDecls.WriteString("    return out;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if gen.stringMethods["delete_range"] {
		gen.funcForwardDecls.WriteString("char* ahoy_string_delete_range(const char* text, int a, int b);\n")
		gen.funcForwardDecls.WriteString("char* ahoy_string_delete_range(const char* text, int a, int b);\n")
		gen.funcDecls.WriteString("char* ahoy_string_delete_range(const char* text, int a, int b) {\n")
		gen.funcDecls.WriteString("    const char* base = text ? text : \"\";\n")
		gen.funcDecls.WriteString("    size_t len = strlen(base);\n")
		gen.funcDecls.WriteString("    size_t s0 = ahoy_string_snap(base, len, a < 0 ? 0 : (size_t)a);\n")
		gen.funcDecls.WriteString("    size_t s1 = ahoy_string_snap(base, len, b < 0 ? 0 : (size_t)b);\n")
		gen.funcDecls.WriteString("    if (s1 < s0) s1 = s0;\n")
		gen.funcDecls.WriteString("    char* out = malloc(len - (s1 - s0) + 1);\n")
		gen.funcDecls.WriteString("    memcpy(out, base, s0);\n")
		gen.funcDecls.WriteString("    memcpy(out + s0, base + s1, len - s1 + 1);\n")
		gen.funcDecls.WriteString("    return out;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
	if gen.stringMethods["utf8_len"] {
		gen.funcForwardDecls.WriteString("int ahoy_string_utf8_len(const char* text);\n")
		gen.funcForwardDecls.WriteString("int ahoy_string_utf8_len(const char* text);\n")
		gen.funcDecls.WriteString("int ahoy_string_utf8_len(const char* text) {\n")
		gen.funcDecls.WriteString("    const char* s = text ? text : \"\";\n")
		gen.funcDecls.WriteString("    int n = 0;\n")
		gen.funcDecls.WriteString("    for (; *s; s++) if (((unsigned char)*s & 0xC0) != 0x80) n++;\n")
		gen.funcDecls.WriteString("    return n;\n")
		gen.funcDecls.WriteString("}\n\n")
	}
}

func (gen *CodeGenerator) generateObjectLiteral(node *ahoy.ASTNode) {
	defer func() { gen.inRetainingLiteral = false }()
	gen.inRetainingLiteral = true
	// Generate compound literal initialization
	// If node.Value is set, it's a typed literal (e.g., rectangle{...} or vector2{...})
	// If node.Value is empty, it's an anonymous object - use HashMap

	structName := ""
	if node.Value != "" {
		// Typed object literal - use mapType to get correct C struct name
		structName = gen.mapType(node.Value)

		// Check if this is a known Ahoy struct type
		_, hasStructInfo := gen.structs[node.Value]
		if !hasStructInfo {
			_, hasStructInfo = gen.structs[structName]
		}

		// For typed object literals, generate C struct initialization even if we don't have
		// the full struct definition (e.g., C structs from imported headers like Color, Texture2D)
		// Trust that if node.Value is set, the parser validated it's a valid type
		gen.output.WriteString("(")
		gen.output.WriteString(structName)
		gen.output.WriteString(")")
	} else {
		// Anonymous object - use HashMap
		gen.generateAnonymousObject(node)
		return
	}

	gen.output.WriteString("{")

	// Collect explicitly set properties
	explicitProps := make(map[string]bool)
	for _, prop := range node.Children {
		if prop.Type == ahoy.NODE_OBJECT_PROPERTY {
			explicitProps[prop.Value] = true
		}
	}

	// If this is a typed literal with a struct definition, apply defaults
	structInfo, hasStructInfo := gen.structs[node.Value]
	if !hasStructInfo && structName != "" {
		structInfo, hasStructInfo = gen.structs[structName]
	}

	first := true
	if hasStructInfo {
		// Generate all fields with defaults or explicit values
		for _, field := range structInfo.Fields {
			// Skip static fields - they are not part of the struct instance
			if field.IsStatic {
				continue
			}

			if !first {
				gen.output.WriteString(", ")
			}
			gen.output.WriteString(".")
			gen.output.WriteString(field.Name)
			gen.output.WriteString(" = ")

			// Check if this field was explicitly set
			fieldSet := false
			for _, prop := range node.Children {
				if prop.Type == ahoy.NODE_OBJECT_PROPERTY && prop.Value == field.Name {
					// A lambda stored in a function-typed field needs the field's
					// signature: the declared type supplies the thunk's parameter
					// and return types, and without it a body that infers wide
					// (a dict read is double) is called through the field's
					// function pointer with the wrong ABI.
					savedPending := gen.pendingFuncType
					if ft := field.AhoyType; ahoy.IsFunctionType(ft) {
						gen.pendingFuncType = ft
					} else {
						gen.pendingFuncType = ""
					}
					// If the value is an f-string, wrap in strdup (f-strings use static buffers)
					// This is critical for struct literals that escape or are stored.
					// Tracked local struct literals own the listed string fields:
					// duplicate those even when the source is a literal/parameter,
					// and free an ephemeral owned source after copying.
					valueNode := prop.Children[0]
					if gen.pendingOwnedLiteralFields[field.Name] &&
						(isStringLikeType(field.AhoyType) || isStringLikeType(field.Type)) {
						gen.emitStringCopy(valueNode)
					} else if valueNode.Type == ahoy.NODE_F_STRING {
						// Owned f-string temps are ephemeral: copy and free
						// the temporary (emitStringCopy), not just strdup it.
						gen.emitStringCopy(valueNode)
					} else {
						gen.generateNodeInternal(valueNode, false)
					}
					gen.pendingFuncType = savedPending
					fieldSet = true
					break
				}
			}

			// If not explicitly set, use default value or type default
			if !fieldSet {
				if ahoy.IsFunctionType(field.AhoyType) && (field.DefaultValue == "" || field.DefaultValue == "NULL") {
					// Inactive sum payloads may leave a function field unset.
					// A null function value is an {code,env} pair, not NULL.
					gen.output.WriteString("(AhoyFn){0, 0}")
				} else if gen.pendingOwnedLiteralFields[field.Name] &&
					(isStringLikeType(field.AhoyType) || isStringLikeType(field.Type)) {
					// The field takes part in scope-exit teardown, so even its
					// zero value must be a private heap copy.
					def := field.DefaultValue
					if def == "" {
						def = gen.getTypeDefault(field.Type)
					}
					if def == "" || def == "NULL" {
						def = "\"\""
					}
					gen.output.WriteString("strdup(")
					gen.output.WriteString(def)
					gen.output.WriteString(")")
				} else if field.DefaultValue != "" {
					gen.output.WriteString(field.DefaultValue)
				} else {
					// Use type-specific zero value
					gen.output.WriteString(gen.getTypeDefault(field.Type))
				}
			}
			first = false
		}
	} else {
		// No struct info, just output explicit properties
		for _, prop := range node.Children {
			if prop.Type == ahoy.NODE_OBJECT_PROPERTY {
				if !first {
					gen.output.WriteString(", ")
				}
				gen.output.WriteString(".")
				gen.output.WriteString(prop.Value)
				gen.output.WriteString(" = ")

				// If the value is an f-string, wrap in strdup (for string fields)
				// This is a heuristic - we assume text/name/message fields are strings
				propertyName := strings.ToLower(prop.Value)
				isLikelyString := strings.Contains(propertyName, "text") ||
					strings.Contains(propertyName, "name") ||
					strings.Contains(propertyName, "message") ||
					strings.Contains(propertyName, "str")

				if isLikelyString && prop.Children[0].Type == ahoy.NODE_F_STRING {
					gen.output.WriteString("strdup(")
					gen.generateNodeInternal(prop.Children[0], false)
					gen.output.WriteString(")")
				} else {
					gen.generateNodeInternal(prop.Children[0], false)
				}
				first = false
			}
		}
	}

	gen.output.WriteString("}")
}

// generateAnonymousObject generates a HashMap for anonymous object literals
func (gen *CodeGenerator) generateAnonymousObject(node *ahoy.ASTNode) {
	dictName := fmt.Sprintf("dict_%d", gen.varCounter)
	gen.varCounter++

	gen.output.WriteString("({ HashMap* ")
	gen.output.WriteString(dictName)
	gen.output.WriteString(" = createHashMap(16); ")

	// Add properties
	for _, prop := range node.Children {
		if prop.Type == ahoy.NODE_OBJECT_PROPERTY {
			// Determine value type
			var valueType string
			if len(prop.Children) > 0 {
				valueType = gen.inferType(prop.Children[0])
			} else {
				valueType = "string"
			}

			ahoyTypeEnum := "AHOY_TYPE_STRING"
			switch valueType {
			case "int":
				ahoyTypeEnum = "AHOY_TYPE_INT"
			case "float":
				ahoyTypeEnum = "AHOY_TYPE_FLOAT"
			case "char":
				ahoyTypeEnum = "AHOY_TYPE_CHAR"
			default:
				ahoyTypeEnum = "AHOY_TYPE_STRING"
			}

			// String values are heap copies the map owns; non-string values
			// keep the legacy shared-pointer store (the map never frees
			// those kinds at teardown).
			if valueType == "float" {
				floatVar := fmt.Sprintf("__float_ptr_%d", gen.varCounter)
				gen.varCounter++
				gen.output.WriteString("hashMapPutOwned(")
				gen.output.WriteString(dictName)
				gen.output.WriteString(", \"")
				gen.output.WriteString(prop.Value)
				gen.output.WriteString("\", (void*)({ double* ")
				gen.output.WriteString(floatVar)
				gen.output.WriteString(" = malloc(sizeof(double)); *")
				gen.output.WriteString(floatVar)
				gen.output.WriteString(" = ")
				if len(prop.Children) > 0 {
					gen.generateNode(prop.Children[0])
				} else {
					gen.output.WriteString("0.0")
				}
				gen.output.WriteString("; ")
				gen.output.WriteString(floatVar)
				gen.output.WriteString("; }), ")
				gen.output.WriteString(ahoyTypeEnum)
				gen.output.WriteString("); ")
			} else if isStringLikeType(valueType) {
				gen.output.WriteString("hashMapPutOwned(")
				gen.output.WriteString(dictName)
				gen.output.WriteString(", \"")
				gen.output.WriteString(prop.Value)
				gen.output.WriteString("\", (void*)(intptr_t)")
				if len(prop.Children) > 0 {
					gen.emitStringCopy(prop.Children[0])
				} else {
					gen.output.WriteString("strdup(\"\")")
				}
				gen.output.WriteString(", ")
				gen.output.WriteString(ahoyTypeEnum)
				gen.output.WriteString("); ")
			} else {
				gen.output.WriteString("hashMapPutTyped(")
				gen.output.WriteString(dictName)
				gen.output.WriteString(", \"")
				gen.output.WriteString(prop.Value)
				gen.output.WriteString("\", (void*)(intptr_t)")
				if len(prop.Children) > 0 {
					gen.generateNode(prop.Children[0])
				} else {
					gen.output.WriteString("0")
				}
				gen.output.WriteString(", ")
				gen.output.WriteString(ahoyTypeEnum)
				gen.output.WriteString("); ")
			}
		}
	}

	gen.output.WriteString(dictName)
	gen.output.WriteString("; })")
}

// capitalizeFirst capitalizes the first letter of a string
func capitalizeFirst(s string) string {
	if len(s) == 0 {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func (gen *CodeGenerator) generateObjectAccess(node *ahoy.ASTNode) {
	// Object property access: person<'name'>
	// If the object is a HashMap (dict or generic), use hashMapGet
	// Otherwise use struct field access (person.name)

	objectName := node.Value
	propertyName := ""
	if len(node.Children) > 0 && node.Children[0].Type == ahoy.NODE_STRING {
		propertyName = node.Children[0].Value
	}

	// Check if this is a HashMap/dict or generic parameter
	objectType := ""
	if varType, exists := gen.variables[objectName]; exists {
		objectType = varType
	} else if varType, exists := gen.functionVars[objectName]; exists {
		objectType = varType
	}

	// If object is dict, HashMap*, generic, any, or intptr_t, use hashMapGet
	if objectType == "dict" || objectType == "HashMap*" || objectType == "generic" || objectType == "any" || objectType == "intptr_t" ||
		strings.HasPrefix(objectType, "dict[") || strings.HasPrefix(objectType, "dict<") {
		gen.output.WriteString("((char*)hashMapGet(")
		// Cast generic/any/intptr_t to HashMap*
		if objectType == "generic" || objectType == "any" || objectType == "intptr_t" {
			gen.output.WriteString("(HashMap*)")
		}
		gen.output.WriteString(objectName)
		gen.output.WriteString(", \"")
		gen.output.WriteString(propertyName)
		gen.output.WriteString("\"))")
	} else {
		// Struct field access
		gen.output.WriteString(objectName)
		gen.output.WriteString(".")
		gen.output.WriteString(propertyName)
	}
}

// splitReturnTypes splits a comma-separated list of return types, handling nested commas in dict<k,v>
func splitReturnTypes(typeStr string) []string {
	if typeStr == "" {
		return []string{}
	}

	var types []string
	var current strings.Builder
	depth := 0 // Track nesting level in <> or []

	for i := 0; i < len(typeStr); i++ {
		ch := typeStr[i]
		switch ch {
		case '<', '[':
			depth++
			current.WriteByte(ch)
		case '>', ']':
			depth--
			current.WriteByte(ch)
		case ',':
			if depth == 0 {
				// Top-level comma, split here
				types = append(types, strings.TrimSpace(current.String()))
				current.Reset()
			} else {
				// Nested comma, keep it
				current.WriteByte(ch)
			}
		default:
			current.WriteByte(ch)
		}
	}

	// Add the last type
	if current.Len() > 0 {
		types = append(types, strings.TrimSpace(current.String()))
	}

	return types
}

// tryResolveEnumMember attempts to resolve a simple identifier to an enum member
// Returns the fully qualified name (enumName_MEMBER) if found, empty string otherwise
func (gen *CodeGenerator) tryResolveEnumMember(memberName string) string {
	// A name that the program actually declares wins over an enum member of the
	// same name: `rect: node_rect|...|` in a game compiled to NodeKind_rect.x,
	// the enum member, and the C compiler rejected the assignment.
	if memberName != "" && memberName[0] != '.' {
		if _, isVar := gen.functionVars[memberName]; isVar {
			return ""
		}
		if _, isVar := gen.variables[memberName]; isVar {
			return ""
		}
		if gen.userFunctions[memberName] {
			return ""
		}
	}

	// Check if this is a dot-prefixed enum member
	if len(memberName) > 0 && memberName[0] == '.' {
		// Extract member name without dot
		actualMemberName := memberName[1:]

		// Search only original enum names (not capitalized aliases) for deterministic results
		var foundEnum string

		for _, enumName := range gen.sortedEnumNames() {
			if gen.enums[enumName] != nil && gen.enums[enumName][actualMemberName] {
				foundEnum = enumName
				break
			}
		}

		if foundEnum != "" {
			// Check if this is an int enum
			if gen.enumTypes[foundEnum] == "int" || gen.enumTypes[foundEnum] == "" {
				return foundEnum + "_" + actualMemberName
			}
			// For struct-based enums, use the struct accessor
			return foundEnum + "." + actualMemberName
		}

		return ""
	}

	// Check only original enum names for deterministic results
	for _, enumName := range gen.sortedEnumNames() {
		if gen.enums[enumName] != nil && gen.enums[enumName][memberName] {
			// Check if this is an int enum
			if gen.enumTypes[enumName] == "int" || gen.enumTypes[enumName] == "" {
				return enumName + "_" + memberName
			}
			// For struct-based enums, use the struct accessor
			return enumName + "." + memberName
		}
	}

	return ""
}

// Helper function to check if a string slice contains a string
func contains(slice []string, item string) bool {
	for _, s := range slice {
		if s == item {
			return true
		}
	}
	return false
}

// recordJobResultType remembers the result type of a submitted task so that
// pool.wait|job| can cast the runtime's intptr_t back to an Ahoy type.
func (gen *CodeGenerator) recordJobResultType(node *ahoy.ASTNode) {
	if node == nil || node.Value == "" {
		return
	}
	var value *ahoy.ASTNode
	if node.Type == ahoy.NODE_VARIABLE_DECLARATION {
		if len(node.Children) > 0 {
			value = node.Children[0]
		}
	} else if len(node.Children) > 0 {
		value = node.Children[len(node.Children)-1]
	}
	if value == nil || value.Type != ahoy.NODE_METHOD_CALL || value.Value != "submit" {
		return
	}
	if len(value.Children) < 2 || len(value.Children[1].Children) == 0 {
		return
	}
	task := value.Children[1].Children[0]
	ret := ""
	if task.Type == ahoy.NODE_UNARY_OP && task.Value == "&" && len(task.Children) == 1 &&
		task.Children[0].Type == ahoy.NODE_IDENTIFIER {
		if rets := gen.functionReturnTypes[task.Children[0].Value]; len(rets) == 1 {
			ret = rets[0]
		}
	} else if task.Type == ahoy.NODE_IDENTIFIER {
		if ft, ok := gen.functionValueType(task.Value); ok {
			if _, r, ok := ahoy.ParseFunctionType(ft); ok {
				ret = r
			}
		}
	} else if task.Type == ahoy.NODE_LAMBDA {
		ret = gen.inferType(task.Children[len(task.Children)-1])
	}
	if ret != "" && ret != "unknown" {
		gen.jobResultTypes[node.Value] = ret
	}
}

// isFloatAhoyType reports whether a type travels as a C double.
func isFloatAhoyType(t string) bool {
	// f32 travels as a double bit pattern and narrows/widens at the
	// boundary: f32->double is exact, double->f32 is the C conversion.
	// Without this, an f32 task silently read intptr_t bits as a float.
	return t == "float" || t == "double" || t == "f32"
}

// taskSignature returns the parameter and return Ahoy types of a task value:
// a named function reference, a function-typed variable or a lambda.
func (gen *CodeGenerator) taskSignature(task *ahoy.ASTNode) (string, string, bool) {
	if task == nil {
		return "", "", false
	}
	if task.Type == ahoy.NODE_UNARY_OP && task.Value == "&" && len(task.Children) == 1 &&
		task.Children[0].Type == ahoy.NODE_IDENTIFIER {
		name := task.Children[0].Value
		params := gen.functionParamTypes[name]
		rets := gen.functionReturnTypes[name]
		if len(params) == 1 && len(rets) == 1 {
			return params[0], rets[0], true
		}
		return "", "", false
	}
	if task.Type == ahoy.NODE_IDENTIFIER {
		if ft, ok := gen.functionValueType(task.Value); ok {
			if ps, r, ok := ahoy.ParseFunctionType(ft); ok && len(ps) == 1 {
				return ps[0], r, true
			}
		}
		return "", "", false
	}
	if task.Type == ahoy.NODE_LAMBDA {
		count := 0
		for _, ch := range task.Value {
			if ch >= '0' && ch <= '9' {
				count = count*10 + int(ch-'0')
			}
		}
		if count < 1 || count > len(task.Children) {
			return "", "", false
		}
		argType := task.Children[0].DataType
		body := task.Children[count]
		retType := gen.inferType(body)
		if argType == "" {
			return "", "", false
		}
		return argType, retType, true
	}
	return "", "", false
}

// emitTaskFn writes the AhoyFn a submit call should run and returns the task's
// argument type (for marshalling the argument). A task whose argument or result
// is a double gets a small marshalling thunk: the runtime passes everything as
// intptr_t, so doubles travel as their bit pattern.
func (gen *CodeGenerator) emitTaskFn(task *ahoy.ASTNode) string {
	argType, retType, known := gen.taskSignature(task)
	if known && (isFloatAhoyType(argType) || isFloatAhoyType(retType)) {
		gen.emitTaskMarshalThunk(task, argType, retType)
		return argType
	}
	if task.Type == ahoy.NODE_UNARY_OP && task.Value == "&" && len(task.Children) == 1 &&
		task.Children[0].Type == ahoy.NODE_IDENTIFIER && gen.userFunctions[task.Children[0].Value] {
		if gen.jobTaskFunctions == nil {
			gen.jobTaskFunctions = make(map[string]bool)
		}
		gen.jobTaskFunctions[task.Children[0].Value] = true
		gen.emitFunctionReference(task.Children[0].Value)
	} else {
		gen.generateNode(task)
	}
	return argType
}

// emitTaskMarshalThunk writes a thunk that bit-casts a double argument and/or
// result between the task's real signature and the runtime's intptr_t ABI, then
// emits the AhoyFn value that carries the task in a single-use environment.
func (gen *CodeGenerator) emitTaskMarshalThunk(task *ahoy.ASTNode, argType, retType string) {
	id := gen.varCounter
	gen.varCounter++
	envName := fmt.Sprintf("__ahoy_task_env_%d", id)
	thunk := fmt.Sprintf("__ahoy_task_%d", id)

	argC := gen.mapType(argType)
	retC := gen.mapType(retType)

	gen.closureDecls.WriteString("typedef struct { AhoyFn fn; } ")
	gen.closureDecls.WriteString(envName)
	gen.closureDecls.WriteString(";\n")
	gen.closureDecls.WriteString("static intptr_t ")
	gen.closureDecls.WriteString(thunk)
	gen.closureDecls.WriteString("(void* env, intptr_t arg) {\n")
	gen.closureDecls.WriteString("    ")
	gen.closureDecls.WriteString(envName)
	gen.closureDecls.WriteString("* e = (")
	gen.closureDecls.WriteString(envName)
	gen.closureDecls.WriteString("*)env;\n")
	gen.closureDecls.WriteString("    AhoyFn fn = e->fn;\n    free(e);\n")
	argExpr := "arg"
	if isFloatAhoyType(argType) {
		gen.closureDecls.WriteString("    double a0; memcpy(&a0, &arg, sizeof(double));\n")
		argExpr = "a0"
	}
	call := fmt.Sprintf("((%s(*)(void*, %s))fn.fn)(fn.env, %s)", retC, argC, argExpr)
	switch {
	case isFloatAhoyType(retType):
		gen.closureDecls.WriteString("    double r0 = " + call + ";\n")
		gen.closureDecls.WriteString("    intptr_t out; memcpy(&out, &r0, sizeof(double)); return out;\n")
	case retType == "void" || retType == "":
		gen.closureDecls.WriteString("    " + call + ";\n    return 0;\n")
	default:
		gen.closureDecls.WriteString("    return (intptr_t)(")
		gen.closureDecls.WriteString(call)
		gen.closureDecls.WriteString(");\n")
	}
	gen.closureDecls.WriteString("}\n")

	gen.output.WriteString("({ ")
	gen.output.WriteString(envName)
	gen.output.WriteString("* __e = (")
	gen.output.WriteString(envName)
	gen.output.WriteString("*)malloc(sizeof(")
	gen.output.WriteString(envName)
	gen.output.WriteString(")); __e->fn = ")
	if task.Type == ahoy.NODE_UNARY_OP && task.Value == "&" && len(task.Children) == 1 &&
		task.Children[0].Type == ahoy.NODE_IDENTIFIER && gen.userFunctions[task.Children[0].Value] {
		gen.emitFunctionReference(task.Children[0].Value)
	} else {
		gen.generateNode(task)
	}
	gen.output.WriteString("; (AhoyFn){ (void(*)(void))")
	gen.output.WriteString(thunk)
	gen.output.WriteString(", __e }; })")
}

// emitTaskArg writes a task argument, packing a double into the intptr_t slot
// the runtime reserves for it.
func (gen *CodeGenerator) emitTaskArg(arg *ahoy.ASTNode, argType string) {
	if isFloatAhoyType(argType) {
		gen.output.WriteString("({ double __a = (double)(")
		gen.generateNode(arg)
		gen.output.WriteString("); intptr_t __o; memcpy(&__o, &__a, sizeof(double)); __o; })")
		return
	}
	if isStringLikeType(argType) {
		// Job args must survive until the worker runs: promote arena/static
		// strings to Owned (strdup) so caller rewind can't dangle them.
		if arg != nil && (arg.Type == ahoy.NODE_STRING || arg.Type == ahoy.NODE_RAW_STRING ||
			arg.Type == ahoy.NODE_F_STRING) {
			gen.output.WriteString("(intptr_t)strdup(")
			gen.generateNode(arg)
			gen.output.WriteString(")")
			return
		}
		if arg != nil && arg.Type == ahoy.NODE_IDENTIFIER {
			v := arg.Value
			if gen.varAllocClass[v] != AllocOwned {
				gen.output.WriteString("(intptr_t)strdup(")
				gen.generateNode(arg)
				gen.output.WriteString(")")
				return
			}
		}
	}
	gen.generateNode(arg)
}

// jobResultExpr renders a read of a job's result, casting the runtime's
// intptr_t back to the Ahoy type. A double result travels as its bit pattern,
// so it is memcpy'd back rather than cast.
func (gen *CodeGenerator) jobResultExpr(callExpr, jobName string) string {
	ret := gen.jobResultTypes[jobName]
	if isFloatAhoyType(ret) {
		return fmt.Sprintf("({ intptr_t __jr = %s; double __jd; memcpy(&__jd, &__jr, sizeof(double)); __jd; })", callExpr)
	}
	if ret != "" {
		return fmt.Sprintf("((%s)%s)", gen.mapType(ret), callExpr)
	}
	return callExpr
}

// collectSpawnHandleVars returns the task-handle locals needed by writer
// spawns in this function body (nested functions/lambdas excluded). The
// declarations are hoisted to the function prologue so a reader outside a
// `when` branch can still refer to a handle that the compiled-out branch
// would have set (it stays NULL, so no dependency is recorded).
func (gen *CodeGenerator) collectSpawnHandleVars(node *ahoy.ASTNode) []string {
	set := make(map[string]bool)
	var walk func(n *ahoy.ASTNode)
	walk = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_FUNCTION || n.Type == ahoy.NODE_LAMBDA {
			return
		}
		if n.Type == ahoy.NODE_SPAWN {
			if h := gen.spawnHandleVars[n]; h != "" {
				set[h] = true
			}
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(node)
	out := make([]string, 0, len(set))
	for h := range set {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

// generateResultSpawnDeclaration emits `r: ahoy f(args)`: the variable is
// declared, the task writes f's single return value into it, and the normal
// auto-join on the first read makes it visible. Owned strings/arrays/dicts
// are registered for the usual scope cleanup.
func (gen *CodeGenerator) generateResultSpawnDeclaration(node *ahoy.ASTNode) {
	if gen.hasError {
		return
	}
	if node == nil || len(node.Children) != 1 || node.Children[0] == nil {
		return
	}
	// Top-level code runs in main() without a per-function tracking reset;
	// lazily provide the maps the declaration path writes.
	if gen.functionVars == nil {
		gen.functionVars = make(map[string]string)
	}
	if gen.scopeDeclared == nil {
		gen.scopeDeclared = []map[string]bool{{}}
	}
	if gen.declaredFunctionVars == nil {
		gen.declaredFunctionVars = make(map[string]bool)
	}
	if gen.varAllocClass == nil {
		gen.varAllocClass = make(map[string]AllocationClass)
	}
	if gen.heapVarScopes == nil {
		gen.heapVarScopes = make(map[string]int)
	}
	if gen.heapVarTypes == nil {
		gen.heapVarTypes = make(map[string]string)
	}
	if gen.scopeAllocations == nil {
		gen.scopeAllocations = make(map[int][]string)
	}
	if gen.heapArrayOwnsStrings == nil {
		gen.heapArrayOwnsStrings = make(map[string]bool)
	}
	if gen.functionParameters == nil {
		gen.functionParameters = make(map[string]bool)
	}
	if node.Value == "" || node.Value == "_" {
		fmt.Fprintf(os.Stderr, "error: result spawn needs a named variable (line %d)\n", node.Line)
		gen.hasError = true
		return
	}
	if node.IsStatic {
		fmt.Fprintf(os.Stderr, "error: result spawn cannot be static (line %d); bind the result in a normal local\n", node.Line)
		gen.hasError = true
		return
	}
	spawn := node.Children[0]
	if len(spawn.Children) == 0 || spawn.Children[0] == nil {
		return
	}
	call := spawn.Children[0]
	name := call.Value
	rets := gen.functionReturnTypes[name]
	if len(rets) != 1 || rets[0] == "" || rets[0] == "void" {
		fmt.Fprintf(os.Stderr, "error: result spawn of '%s' needs exactly one return value (line %d)\n", name, node.Line)
		gen.hasError = true
		return
	}
	retType := rets[0]
	retC := gen.mapType(retType)
	if node.DataType != "" && gen.mapType(node.DataType) != retC {
		fmt.Fprintf(os.Stderr, "error: result spawn variable '%s' is %s but '%s' returns %s (line %d)\n",
			node.Value, node.DataType, name, retType, node.Line)
		gen.hasError = true
		return
	}

	gen.writeIndent()
	gen.output.WriteString(retC)
	gen.output.WriteString(" ")
	gen.output.WriteString(node.Value)
	gen.output.WriteString(";\n")

	gen.declaredFunctionVars[node.Value] = true
	gen.markDeclaredInCurrentScope(node.Value)
	gen.functionVars[node.Value] = retType
	gen.varDeclIndent[node.Value] = gen.indent
	if strings.HasPrefix(retType, "array[") {
		elem := strings.TrimSuffix(strings.TrimPrefix(retType, "array["), "]")
		gen.arrayElementTypes[node.Value] = elem
		if strings.HasPrefix(elem, "array[") {
			gen.array2DElementTypes[node.Value] = strings.TrimSuffix(strings.TrimPrefix(elem, "array["), "]")
		}
	}

	switch {
	case isStringLikeType(retType), strings.HasPrefix(retType, "array"),
		strings.HasPrefix(retType, "dict"), strings.HasPrefix(retType, "buffer"):
		gen.varAllocClass[node.Value] = AllocOwned
		// Top-level main has no scope-exit cleanup pass; keep the value
		// (bounded to process lifetime) rather than panic on uninitialised
		// function-local tracking maps.
		if gen.currentFunction == "" && gen.scopeDepth == 0 {
			// Top-level main has no scope-exit cleanup pass; free at main exit.
			gen.topLevelResultFrees = append(gen.topLevelResultFrees, resultFree{name: node.Value, typ: retType})
		} else {
			// Function locals and top-level block locals are freed by the
			// normal scope/function cleanup after the enclosing join.
			gen.registerHeapAllocation(node.Value, retType)
			if _, isStrArray := gen.stringArrayElem(node.Value); isStrArray {
				gen.heapArrayOwnsStrings[node.Value] = true
			}
		}
	}

	gen.writeIndent()
	gen.generateSpawnEx(spawn, node.Value, retC)
	gen.output.WriteString(";\n")
}

// generateSpawn emits `ahoy f(args)`: allocate a one-shot environment, copy
// string arguments, and hand a thunk to the portable task runtime. The task's
// return value is discarded; spawn is for side effects and owned output
// buffers. The concurrency checker has already proved argument ownership.
func (gen *CodeGenerator) generateSpawn(node *ahoy.ASTNode) {
	gen.generateSpawnEx(node, "", "")
}

// generateSpawnEx emits a spawn. When resultVar is non-empty the task writes
// its single return value through &resultVar (a task result / future).
func (gen *CodeGenerator) generateSpawnEx(node *ahoy.ASTNode, resultVar, resultC string) {
	// The whole-program concurrency pass runs first and reports the
	// structural errors (method target, missing function, arity, shared
	// ownership). Do not re-report them from codegen.
	if gen.hasError {
		return
	}
	if gen.autoJoinBefore[node] {
		// A spawn argument computed from owned state must be evaluated only
		// after those tasks finish (bare arguments can use the hand-off).
		gen.writeIndent()
		gen.output.WriteString("ahoy_go_join_current();\n")
		gen.emitGoHandleClears()
	}
	if len(node.Children) == 0 || node.Children[0] == nil {
		fmt.Fprintf(os.Stderr, "error: empty ahoy spawn at line %d\n", node.Line)
		gen.hasError = true
		return
	}
	call := node.Children[0]
	if call.Type == ahoy.NODE_METHOD_CALL {
		fmt.Fprintf(os.Stderr, "error: ahoy cannot spawn a method call yet (line %d); spawn a free function that takes the receiver as an argument\n", node.Line)
		gen.hasError = true
		return
	}
	if call.Type != ahoy.NODE_CALL {
		fmt.Fprintf(os.Stderr, "error: ahoy spawn target must be a named function call, got %d (line %d)\n", call.Type, node.Line)
		gen.hasError = true
		return
	}
	name := call.Value
	if name == "main" {
		fmt.Fprintf(os.Stderr, "error: ahoy cannot spawn main (line %d)\n", node.Line)
		gen.hasError = true
		return
	}
	if !gen.userFunctions[name] {
		fmt.Fprintf(os.Stderr, "error: ahoy can only spawn Ahoy functions; '%s' is a builtin or C function (line %d)\n", name, node.Line)
		gen.hasError = true
		return
	}
	paramTypes := gen.functionParamTypes[name]
	paramNames := gen.functionParamNames[name]
	if len(paramTypes) == 0 && len(paramNames) == 0 {
		// The signature scanner stores an empty slice for a zero-arg
		// function, which is indistinguishable from "not seen"; the
		// forward declaration map is authoritative for user functions.
		paramTypes = []string{}
	}
	if len(call.Children) != len(paramTypes) {
		fmt.Fprintf(os.Stderr, "error: ahoy spawn of '%s' needs %d argument(s), got %d (defaults and named arguments are not supported in a spawn yet) at line %d\n",
			name, len(paramTypes), len(call.Children), node.Line)
		gen.hasError = true
		return
	}
	for i, arg := range call.Children {
		if arg != nil && arg.Type == ahoy.NODE_BINARY_OP && arg.Value == "named_arg" {
			fmt.Fprintf(os.Stderr, "error: ahoy spawn does not support named arguments yet ('%s', line %d)\n", name, node.Line)
			gen.hasError = true
			return
		}
		if i < len(paramTypes) && ahoy.IsFunctionType(paramTypes[i]) {
			fmt.Fprintf(os.Stderr, "error: ahoy spawn cannot capture a function value argument for '%s' yet (line %d)\n", name, node.Line)
			gen.hasError = true
			return
		}
		if i < len(paramTypes) && (paramTypes[i] == "any" || paramTypes[i] == "generic") {
			fmt.Fprintf(os.Stderr, "error: ahoy spawn needs typed parameters; '%s' parameter %d is '%s' (line %d)\n", name, i+1, paramTypes[i], node.Line)
			gen.hasError = true
			return
		}
	}

	if resultVar != "" {
		rets := gen.functionReturnTypes[name]
		if len(rets) != 1 || rets[0] == "" || rets[0] == "void" {
			fmt.Fprintf(os.Stderr, "error: result spawn of '%s' needs exactly one return value (line %d); use an output buffer for void/multi-return tasks\n", name, node.Line)
			gen.hasError = true
			return
		}
		resultC = gen.mapType(rets[0])
	}

	gen.useSpawn = true
	if gen.spawnScopes == nil {
		gen.spawnScopes = make(map[int]bool)
	}
	// The block must join before its locals are freed: a task may still be
	// reading an array declared there. Depth 0 is the function body, whose
	// existing function-end join runs before cleanup.
	gen.spawnScopes[gen.scopeDepth] = true
	id := gen.varCounter
	gen.varCounter++
	envName := fmt.Sprintf("__ahoy_spawn_env_%d", id)
	taskName := fmt.Sprintf("__ahoy_spawn_task_%d", id)
	late := gen.spawnArgLate[node]

	gen.closureDecls.WriteString("typedef struct {\n")
	for i, pt := range paramTypes {
		gen.closureDecls.WriteString("    ")
		gen.closureDecls.WriteString(gen.mapType(pt))
		if i < len(late) && late[i] {
			gen.closureDecls.WriteString("*")
		}
		gen.closureDecls.WriteString(" a")
		gen.closureDecls.WriteString(strconv.Itoa(i))
		gen.closureDecls.WriteString(";\n")
	}
	if resultVar != "" {
		gen.closureDecls.WriteString("    ")
		gen.closureDecls.WriteString(resultC)
		gen.closureDecls.WriteString("* out;\n")
	}
	gen.closureDecls.WriteString("} ")
	gen.closureDecls.WriteString(envName)
	gen.closureDecls.WriteString(";\n")

	// The thunk is a plain C function: no nested functions, no compiler
	// extensions, so it works on the same targets as the generated C.
	gen.closureDecls.WriteString("static void ")
	gen.closureDecls.WriteString(taskName)
	gen.closureDecls.WriteString("(void* __raw) {\n    ")
	gen.closureDecls.WriteString(envName)
	gen.closureDecls.WriteString("* e = (")
	gen.closureDecls.WriteString(envName)
	gen.closureDecls.WriteString("*)__raw;\n    ")

	callArgs := make([]string, 0, len(paramTypes))
	for i := range paramTypes {
		if i < len(late) && late[i] {
			callArgs = append(callArgs, fmt.Sprintf("(*e->a%d)", i))
		} else {
			callArgs = append(callArgs, fmt.Sprintf("e->a%d", i))
		}
	}
	retC := "void"
	if rets := gen.functionReturnTypes[name]; len(rets) == 1 {
		retC = gen.mapType(rets[0])
	}
	callExpr := name + "(" + strings.Join(callArgs, ", ") + ")"
	if resultVar != "" {
		gen.closureDecls.WriteString("    ")
		gen.closureDecls.WriteString(resultC)
		gen.closureDecls.WriteString(" __r = ")
		gen.closureDecls.WriteString(callExpr)
		gen.closureDecls.WriteString(";\n    *e->out = __r;\n")
	} else if retC == "void" {
		gen.closureDecls.WriteString(callExpr + ";\n")
	} else {
		// Bind then discard: a struct return cannot be cast to void.
		gen.closureDecls.WriteString("    ")
		gen.closureDecls.WriteString(retC)
		gen.closureDecls.WriteString(" __r = ")
		gen.closureDecls.WriteString(callExpr)
		gen.closureDecls.WriteString(";\n    (void)__r;\n")
	}
	for i, pt := range paramTypes {
		if isStringLikeType(pt) && !(i < len(late) && late[i]) {
			gen.closureDecls.WriteString("    free(e->a")
			gen.closureDecls.WriteString(strconv.Itoa(i))
			gen.closureDecls.WriteString(");\n")
		}
	}
	gen.closureDecls.WriteString("    free(e);\n}\n")

	gen.output.WriteString("({ ")
	gen.output.WriteString(envName)
	gen.output.WriteString("* __e = (")
	gen.output.WriteString(envName)
	gen.output.WriteString("*)malloc(sizeof(")
	gen.output.WriteString(envName)
	gen.output.WriteString(")); ")
	if resultVar != "" {
		gen.output.WriteString("__e->out = &")
		gen.output.WriteString(resultVar)
		gen.output.WriteString("; ")
	}
	for i, arg := range call.Children {
		pt := paramTypes[i]
		gen.output.WriteString("__e->a")
		gen.output.WriteString(strconv.Itoa(i))
		gen.output.WriteString(" = ")
		if i < len(late) && late[i] {
			// A result of an earlier task: the thunk must read the variable
			// only after the producer finishes, not now. Codegen records the
			// producer handle as a dependency.
			if arg == nil || arg.Type != ahoy.NODE_IDENTIFIER {
				fmt.Fprintf(os.Stderr, "error: result value at line %d must be passed as a bare variable to another task\n", node.Line)
				gen.hasError = true
				return
			}
			gen.output.WriteString("&")
			gen.output.WriteString(arg.Value)
		} else if isStringLikeType(pt) {
			// Copy strings so a parent reassignment cannot change what the
			// worker reads. Arrays/dicts/structs stay shared and are governed
			// by the ownership checker.
			gen.output.WriteString("ahoy_go_strdup((const char*)(")
			gen.generateNode(arg)
			gen.output.WriteString("))")
		} else {
			gen.output.WriteString("(")
			gen.output.WriteString(gen.mapType(pt))
			gen.output.WriteString(")(")
			gen.generateNode(arg)
			gen.output.WriteString(")")
		}
		gen.output.WriteString("; ")
	}

	// Internal hand-off channels: conflicting accesses to the same owned
	// object are ordered as a readers/writer graph. A new reader waits for
	// the last writer; a new writer waits for the last writer and the
	// readers since it. Readers with no writer between them stay parallel.
	// The user only wrote `ahoy`.
	roots := gen.spawnArgRoots[node]
	shared := gen.spawnArgShared[node]
	writes := gen.spawnArgWrites[node]
	access := make(map[string]bool)
	var deps []string
	depSeen := map[string]bool{}
	addDep := func(h string) {
		if h == "" || depSeen[h] {
			return
		}
		depSeen[h] = true
		deps = append(deps, h)
	}
	for i := range call.Children {
		if i >= len(roots) || !shared[i] || roots[i] == "" {
			continue
		}
		access[roots[i]] = access[roots[i]] || writes[i]
		for _, h := range gen.goDepsFor(roots[i], writes[i]) {
			addDep(h)
		}
	}

	handleVar := gen.spawnHandleVars[node]
	if len(access) > 0 && handleVar == "" {
		fmt.Fprintf(os.Stderr, "error: internal concurrency error: shared spawn at line %d has no handle slot\n", node.Line)
		gen.hasError = true
		return
	}
	depsVar := ""
	if len(deps) > 0 {
		depsVar = fmt.Sprintf("__ahoy_deps_%d", id)
		gen.output.WriteString("void* ")
		gen.output.WriteString(depsVar)
		gen.output.WriteString("[")
		gen.output.WriteString(strconv.Itoa(len(deps)))
		gen.output.WriteString("]; ")
		for i, d := range deps {
			gen.output.WriteString(depsVar)
			gen.output.WriteString("[")
			gen.output.WriteString(strconv.Itoa(i))
			gen.output.WriteString("] = ")
			gen.output.WriteString(d)
			gen.output.WriteString("; ")
		}
	}
	if handleVar != "" {
		gen.output.WriteString(handleVar)
		gen.output.WriteString(" = ")
	}
	if len(deps) > 0 {
		gen.output.WriteString("ahoy_go_submit_deps(")
		gen.output.WriteString(taskName)
		gen.output.WriteString(", __e, ")
		gen.output.WriteString(depsVar)
		gen.output.WriteString(", ")
		gen.output.WriteString(strconv.Itoa(len(deps)))
		gen.output.WriteString(", ")
		gen.output.WriteString(strconv.Quote(name))
		gen.output.WriteString(", ")
		gen.output.WriteString(strconv.Quote(gen.currentFile))
		gen.output.WriteString(", ")
		gen.output.WriteString(strconv.Itoa(node.Line))
		gen.output.WriteString(")")
	} else {
		gen.output.WriteString("ahoy_go_submit(")
		gen.output.WriteString(taskName)
		gen.output.WriteString(", __e, ")
		gen.output.WriteString(strconv.Quote(name))
		gen.output.WriteString(", ")
		gen.output.WriteString(strconv.Quote(gen.currentFile))
		gen.output.WriteString(", ")
		gen.output.WriteString(strconv.Itoa(node.Line))
		gen.output.WriteString(")")
	}
	gen.output.WriteString("; })")
	for root, write := range access {
		gen.goRecordAccess(root, write, handleVar)
	}
	if resultVar != "" {
		if handleVar == "" {
			fmt.Fprintf(os.Stderr, "error: internal concurrency error: result spawn at line %d has no handle slot\n", node.Line)
			gen.hasError = true
			return
		}
		gen.goRecordAccess(resultVar, true, handleVar)
	}
}

// emitJobRun writes a v2 multi-argument job (S3 7.4):
//
//	p.run(fn, a0, a1, a2, a3)        runs fn(env, a0..a3, job) on the pool
//
// The task's own signature is the argument list without the job handle; a
// generated thunk adapts it to the runtime ABI (intptr_t arguments, result
// written back through the job handle by return kind). Results are read with
// p.result_ptr() / p.result_int() / p.result_bits() (float bits) -- all
// deterministic, since results stage in submit order.
func (gen *CodeGenerator) emitJobRun(poolName string, args *ahoy.ASTNode) {
	gen.output.WriteString("ahoy_jobs_run(" + poolName + ", ")
	argTypes := []string{}
	retType := ""
	if len(args.Children) > 0 {
		task := args.Children[0]
		var ok bool
		argTypes, retType, ok = gen.taskSignatureMulti(task)
		if !ok {
			fmt.Fprintf(os.Stderr, "error: run task must be a named function or a typed fn value\n")
			gen.hasError = true
			return
		}
		if len(args.Children)-1 != len(argTypes) {
			fmt.Fprintf(os.Stderr, "error: run task takes %d arguments but got %d\n", len(argTypes), len(args.Children)-1)
			gen.hasError = true
			return
		}
		gen.emitJobRunThunk(task, argTypes, retType)
	} else {
		gen.output.WriteString("(AhoyFn){0, 0}")
	}
	for i := 0; i < 4; i++ {
		gen.output.WriteString(", ")
		if i+1 < len(args.Children) {
			gen.emitTaskArg(args.Children[i+1], argTypes[i])
		} else {
			gen.output.WriteString("0")
		}
	}
	// kind word: 0 int/bool, 1 float bits, 2 pointer/ownership, 3 void
	kind := 0
	switch {
	case retType == "float" || retType == "double" || retType == "f32":
		kind = 1
	case strings.HasPrefix(retType, "buffer[") || strings.HasSuffix(retType, "*") ||
		retType == "string" || strings.HasPrefix(retType, "array[") ||
		strings.HasPrefix(retType, "dict["):
		kind = 2
	case retType == "void" || retType == "":
		kind = 3
	}
	gen.output.WriteString(", ")
	gen.output.WriteString(strconv.Itoa(kind))
	gen.output.WriteString(")")
}

// taskSignatureMulti returns the parameter types and return type of a task
// value used with p.run|...| (any arity up to 4). Only named functions and
// typed fn values are supported (the thunk needs a known C signature).
func (gen *CodeGenerator) taskSignatureMulti(task *ahoy.ASTNode) ([]string, string, bool) {
	if task == nil {
		return nil, "", false
	}
	if task.Type == ahoy.NODE_UNARY_OP && task.Value == "&" && len(task.Children) == 1 &&
		task.Children[0].Type == ahoy.NODE_IDENTIFIER {
		name := task.Children[0].Value
		params := gen.functionParamTypes[name]
		rets := gen.functionReturnTypes[name]
		if len(params) < 1 || len(params) > 4 || len(rets) > 1 {
			return nil, "", false
		}
		ret := "void"
		if len(rets) == 1 {
			ret = rets[0]
		}
		return params, ret, true
	}
	if task.Type == ahoy.NODE_IDENTIFIER {
		if ft, ok := gen.functionValueType(task.Value); ok {
			if ps, r, ok := ahoy.ParseFunctionType(ft); ok && len(ps) >= 1 && len(ps) <= 4 {
				return ps, r, true
			}
		}
	}
	return nil, "", false
}

// emitJobRunThunk writes the adapter that turns a task of Ahoy signature
// fn|T0..Tn|->R into the runtime's void fn(env, a0..a3, job*) ABI: it
// bit-casts double arguments back, calls the task, and stores the result in
// the job slot for the runtime to stage.
func (gen *CodeGenerator) emitJobRunThunk(task *ahoy.ASTNode, argTypes []string, retType string) {
	id := gen.varCounter
	gen.varCounter++
	envName := fmt.Sprintf("__ahoy_run_env_%d", id)
	thunk := fmt.Sprintf("__ahoy_run_task_%d", id)

	gen.closureDecls.WriteString("typedef struct { AhoyFn fn; } ")
	gen.closureDecls.WriteString(envName)
	gen.closureDecls.WriteString(";\n")
	gen.closureDecls.WriteString("static void ")
	gen.closureDecls.WriteString(thunk)
	gen.closureDecls.WriteString("(void* env, intptr_t a0, intptr_t a1, intptr_t a2, intptr_t a3, void* jobp) {\n")
	gen.closureDecls.WriteString("    ")
	gen.closureDecls.WriteString(envName)
	gen.closureDecls.WriteString("* e = (")
	gen.closureDecls.WriteString(envName)
	gen.closureDecls.WriteString("*)env;\n")
	gen.closureDecls.WriteString("    AhoyFn fn = e->fn;\n    free(e);\n")
	gen.closureDecls.WriteString("    (void)jobp;\n")

	callArgs := []string{}
	for i, at := range argTypes {
		cName := fmt.Sprintf("a%d", i)
		if isFloatAhoyType(at) {
			gen.closureDecls.WriteString("    double " + cName + "_v; memcpy(&" + cName + "_v, &" + cName + ", sizeof(double));\n")
			callArgs = append(callArgs, cName+"_v")
		} else {
			callArgs = append(callArgs, "("+gen.mapType(at)+")"+cName)
		}
	}
	retC := gen.mapType(retType)
	call := fmt.Sprintf("((%s(*)(void*, %s))fn.fn)(fn.env, %s)",
		retC, strings.Join(mapTypes(gen, argTypes), ", "), strings.Join(callArgs, ", "))
	switch {
	case retType == "void" || retType == "":
		gen.closureDecls.WriteString("    " + call + ";\n")
		gen.closureDecls.WriteString("    ahoy_job_ret(jobp, 3, 0);\n")
	case isFloatAhoyType(retType):
		gen.closureDecls.WriteString("    double r0 = " + call + ";\n")
		gen.closureDecls.WriteString("    intptr_t rb; memcpy(&rb, &r0, sizeof(double));\n")
		gen.closureDecls.WriteString("    ahoy_job_ret(jobp, 1, rb);\n")
	case retC == "int" || retC == "bool":
		gen.closureDecls.WriteString("    ahoy_job_ret(jobp, 0, (intptr_t)(" + call + "));\n")
	default:
		gen.closureDecls.WriteString("    ahoy_job_ret(jobp, 2, (intptr_t)(" + call + "));\n")
	}
	gen.closureDecls.WriteString("}\n")

	// The AhoyFn value: a single-use environment carrying the task.
	gen.output.WriteString("({ ")
	gen.output.WriteString(envName)
	gen.output.WriteString("* __e = (")
	gen.output.WriteString(envName)
	gen.output.WriteString("*)malloc(sizeof(")
	gen.output.WriteString(envName)
	gen.output.WriteString(")); __e->fn = ")
	if task.Type == ahoy.NODE_UNARY_OP && task.Value == "&" && len(task.Children) == 1 &&
		task.Children[0].Type == ahoy.NODE_IDENTIFIER && gen.userFunctions[task.Children[0].Value] {
		gen.emitFunctionReference(task.Children[0].Value)
	} else {
		gen.generateNode(task)
	}
	gen.output.WriteString("; (AhoyFn){ (void(*)(void))" + thunk + ", __e }; })")
}

func mapTypes(gen *CodeGenerator, types []string) []string {
	out := make([]string, len(types))
	for i, t := range types {
		out[i] = gen.mapType(t)
	}
	return out
}

// emitJobParLoop writes p.parloop|lo, hi, &chunk| (S3 7.5): splits [lo,hi)
// into one contiguous chunk per pool worker, runs chunk(start, end) on the
// pool, and waits. The chunk function takes (start:int, end:int); the split
// is deterministic (count is the pool's thread count, chunks are contiguous
// and cover the range exactly), so results are reproducible for reductions
// into per-chunk storage. Contract: chunks must only touch their own range.
//
// p.parloop_retry|lo, hi, &chunk, attempts[, ctx]| uses the same split but
// treats a false/zero chunk result as a retryable failure: every chunk that
// reported failure is re-run (fresh attempt, same ctx) up to `attempts`
// times. It returns bool: true when every chunk eventually succeeded. Chunk
// functions must return bool (or int, non-zero = success). A retried chunk
// must write its outputs only on success: a failed attempt's partial writes
// are visible to the next attempt through ctx.
func (gen *CodeGenerator) emitJobParLoop(poolName string, args *ahoy.ASTNode, retry bool) {
	minArgs := 3
	if retry {
		minArgs = 4
	}
	if len(args.Children) < minArgs {
		if retry {
			fmt.Fprintf(os.Stderr, "error: parloop_retry needs |lo, hi, fn, attempts|\n")
		} else {
			fmt.Fprintf(os.Stderr, "error: parloop needs |lo, hi, fn|\n")
		}
		gen.hasError = true
		return
	}
	loArg := args.Children[0]
	hiArg := args.Children[1]
	chunk := args.Children[2]

	// Validate the chunk signature: (start:int, end:int) or
	// (start:int, end:int, ctx:...) with one optional context argument.
	ctxType := ""
	hasCtx := false
	// The runtime hands each worker (start, end, ctx) and the thunk forwards
	// the call, so the natural C return type is known here (bool for retry).
	retC := "void"
	chunkName := ""
	if chunk.Type == ahoy.NODE_UNARY_OP && chunk.Value == "&" && len(chunk.Children) == 1 &&
		chunk.Children[0].Type == ahoy.NODE_IDENTIFIER {
		chunkName = chunk.Children[0].Value
		params := gen.functionParamTypes[chunkName]
		if len(params) == 3 {
			ctxType = params[2]
			hasCtx = true
		} else if len(params) != 2 {
			fmt.Fprintf(os.Stderr, "error: parloop chunk '%s' must take (start:int, end:int) or (start:int, end:int, ctx)\n", chunkName)
			gen.hasError = true
			return
		}
		if params[0] != "int" || params[1] != "int" {
			fmt.Fprintf(os.Stderr, "error: parloop chunk '%s' must take (start:int, end:int)\n", chunkName)
			gen.hasError = true
			return
		}
	}
	if retry {
		rets := gen.functionReturnTypes[chunkName]
		if len(rets) != 1 || (rets[0] != "bool" && rets[0] != "int") {
			fmt.Fprintf(os.Stderr, "error: parloop_retry chunk '%s' must return bool (true = success) or int (non-zero = success)\n", chunkName)
			gen.hasError = true
			return
		}
		retC = gen.mapType(rets[0])
		if hasCtx && len(args.Children) <= 4 {
			fmt.Fprintf(os.Stderr, "error: parloop_retry chunk '%s' declares a context parameter; pass it as the fifth argument (lo, hi, &chunk, attempts, ctx)\n", chunkName)
			gen.hasError = true
			return
		}
	}

	id := gen.varCounter
	gen.varCounter++
	envName := fmt.Sprintf("__ahoy_parloop_env_%d", id)
	thunk := fmt.Sprintf("__ahoy_parloop_task_%d", id)

	// The runtime hands each worker (start, end, ctx); the thunk unpacks the
	// chunk's AhoyFn from a one-slot environment and forwards the call.
	// Retry thunks return int so the runtime has one stable ABI; the chunk's
	// own bool/int result is converted here.
	gen.closureDecls.WriteString("typedef struct { AhoyFn fn; } ")
	gen.closureDecls.WriteString(envName)
	gen.closureDecls.WriteString(";\n")
	if retry {
		gen.closureDecls.WriteString("static int ")
	} else {
		gen.closureDecls.WriteString("static void ")
	}
	gen.closureDecls.WriteString(thunk)
	gen.closureDecls.WriteString("(void* env, int start, int end, intptr_t ctx) {\n")
	gen.closureDecls.WriteString("    " + envName + "* e = (" + envName + "*)env;\n")
	gen.closureDecls.WriteString("    AhoyFn fn = e->fn;\n")
	if retry {
		if hasCtx {
			gen.closureDecls.WriteString("    return (int)((" + retC + "(*)(void*, int, int, " + gen.mapType(ctxType) + "))fn.fn)(fn.env, start, end, (" + gen.mapType(ctxType) + ")ctx);\n")
		} else {
			gen.closureDecls.WriteString("    return (int)((" + retC + "(*)(void*, int, int))fn.fn)(fn.env, start, end);\n")
		}
	} else if hasCtx {
		gen.closureDecls.WriteString("    ((void(*)(void*, int, int, " + gen.mapType(ctxType) + "))fn.fn)(fn.env, start, end, (" + gen.mapType(ctxType) + ")ctx);\n")
	} else {
		gen.closureDecls.WriteString("    ((void(*)(void*, int, int))fn.fn)(fn.env, start, end);\n")
	}
	gen.closureDecls.WriteString("}\n")

	// Stage the environment (carrying the chunk fn) and hand the range to the
	// direct spawn/join runtime -- no pool queue, so no per-chunk locks.
	gen.output.WriteString("({ ")
	if retry {
		// tcc accepts declarations in a statement expression only at the
		// start of the block, so declare the result before the env.
		gen.output.WriteString("int __ahoy_parloop_retry_result; ")
	}
	gen.output.WriteString(envName + "* __pe = (" + envName + "*)malloc(sizeof(" + envName + ")); ")
	gen.output.WriteString("__pe->fn = ")
	if chunk.Type == ahoy.NODE_UNARY_OP && chunk.Value == "&" && len(chunk.Children) == 1 &&
		chunk.Children[0].Type == ahoy.NODE_IDENTIFIER && gen.userFunctions[chunk.Children[0].Value] {
		gen.emitFunctionReference(chunk.Children[0].Value)
	} else {
		gen.generateNode(chunk)
	}
	if retry {
		gen.output.WriteString("; __ahoy_parloop_retry_result = ahoy_parloop_retry((int)(")
	} else {
		gen.output.WriteString("; ahoy_parloop((int)(")
	}
	gen.generateNode(loArg)
	gen.output.WriteString("), (int)(")
	gen.generateNode(hiArg)
	gen.output.WriteString("), ahoy_jobs_count(" + poolName + "), (AhoyFn){ (void(*)(void))" + thunk + ", __pe }, ")
	if retry {
		// Signature: (lo, hi, count, fn, ctx, attempts). The chunk context
		// is the optional fifth call argument; `attempts` is the fourth.
		if hasCtx && len(args.Children) > 4 {
			gen.output.WriteString("(intptr_t)(")
			gen.generateNode(args.Children[4])
			gen.output.WriteString("), (int)(")
		} else {
			gen.output.WriteString("(intptr_t)0, (int)(")
		}
		gen.generateNode(args.Children[3])
		gen.output.WriteString(")); free(__pe); __ahoy_parloop_retry_result; })")
	} else {
		if hasCtx && len(args.Children) > 3 {
			gen.output.WriteString("(intptr_t)(")
			gen.generateNode(args.Children[3])
			gen.output.WriteString(")")
		} else {
			gen.output.WriteString("0")
		}
		gen.output.WriteString("); free(__pe); })")
	}
}

// emitJobHandler writes the handler and context arguments of a drain call:
// ahoy_jobs_drain(pool, handler, context). The handler takes (job, context).
func (gen *CodeGenerator) emitJobHandler(args *ahoy.ASTNode, prefix string) {
	gen.output.WriteString(prefix)
	if len(args.Children) > 0 {
		task := args.Children[0]
		if task.Type == ahoy.NODE_UNARY_OP && task.Value == "&" && len(task.Children) == 1 &&
			task.Children[0].Type == ahoy.NODE_IDENTIFIER && gen.userFunctions[task.Children[0].Value] {
			name := task.Children[0].Value
			if params := gen.functionParamTypes[name]; len(params) > 0 && len(params) != 2 {
				fmt.Fprintf(os.Stderr, "error: drain handler '%s' must take (job, context), got %d parameter(s)\n", name, len(params))
				gen.hasError = true
			}
			gen.emitFunctionReference(name)
		} else {
			gen.generateNode(task)
		}
	} else {
		gen.output.WriteString("(AhoyFn){0, 0}")
	}
	gen.output.WriteString(", (intptr_t)(")
	if len(args.Children) > 1 {
		gen.generateNode(args.Children[1])
	} else {
		gen.output.WriteString("0")
	}
	gen.output.WriteString("))")
}

// getJobRuntime returns the worker-pool implementation. It is emitted only when
// a program creates a pool; the prototypes live in the generated preamble.
func getJobRuntime() string {
	return `#include <pthread.h>


struct AhoyJob {
    AhoyFn fn;
    intptr_t arg;
    intptr_t result;
    int done;
    int in_completed;            /* linked into the pool's completion queue */
    struct AhoyPool* pool;       /* back pointer, for unlinking */
    pthread_mutex_t mutex;
    pthread_cond_t cond;
    struct AhoyJob* next;        /* task queue */
    struct AhoyJob* next_completed;
    struct AhoyJob* next_all;    /* registry, so destroy() frees leftovers */
    /* v2 (S3 7.4): multi-argument tasks. kind selects the entry ABI:
       0 = legacy (fn(env, arg) -> intptr_t), 1 = v2 (fn(env, a0..a3) -> void,
       result delivered through the ret slot by kind word). */
    int kind;
    intptr_t a0, a1, a2, a3;
    intptr_t ret_bits;           /* float/double result, bit pattern */
    intptr_t ret_ptr;            /* heap/pointer result (ownership moved) */
    intptr_t ret_int;            /* int/bool result */
    int ret_kind;                /* 0 int, 1 bits, 2 ptr, 3 void */
    /* Cache-line padding: parloop allocates one job per worker back to back,
       and adjacent job structs shared a line, so every worker's result
       store invalidated the others (measured 5x slowdown on 4 workers). */
    char _pad[64];
};

struct AhoyPool {
    pthread_t* threads;
    int thread_count;
    struct AhoyJob* head;
    struct AhoyJob* tail;
    struct AhoyJob* completed;   /* finished jobs nobody waited for */
    struct AhoyJob* completed_tail;
    struct AhoyJob* all;         /* every job this pool has handed out */
    struct AhoyJob* all_tail;
    int stop;
    int stopped;
    pthread_mutex_t mutex;
    pthread_cond_t work;
    /* v2 (S3 7.4): last v2 result, staged by ahoy_jobs_run. */
    intptr_t last_ptr;
    intptr_t last_bits;
    intptr_t last_int;
};

/* Remove a job from the completion queue. The caller holds pool->mutex. */
static void ahoy_jobs_unlink_completed(struct AhoyPool* pool, struct AhoyJob* job) {
    if (pool == NULL || job == NULL || !job->in_completed) return;
    struct AhoyJob* prev = NULL;
    struct AhoyJob* cur = pool->completed;
    while (cur != NULL && cur != job) {
        prev = cur;
        cur = cur->next_completed;
    }
    if (cur == NULL) { job->in_completed = 0; return; }
    if (prev == NULL) pool->completed = job->next_completed; else prev->next_completed = job->next_completed;
    if (pool->completed_tail == job) pool->completed_tail = prev;
    job->next_completed = NULL;
    job->in_completed = 0;
}

/* Remove a job from the pool's registry. The caller holds pool->mutex. */
static void ahoy_jobs_unlink_all(struct AhoyPool* pool, struct AhoyJob* job) {
    if (pool == NULL || job == NULL) return;
    struct AhoyJob* prev = NULL;
    struct AhoyJob* cur = pool->all;
    while (cur != NULL && cur != job) {
        prev = cur;
        cur = cur->next_all;
    }
    if (cur == NULL) return;
    if (prev == NULL) pool->all = job->next_all; else prev->next_all = job->next_all;
    if (pool->all_tail == job) pool->all_tail = prev;
    job->next_all = NULL;
}

static void ahoy_jobs_free(struct AhoyPool* pool, struct AhoyJob* job) {
    if (job == NULL) return;
    if (pool != NULL) {
        pthread_mutex_lock(&pool->mutex);
        ahoy_jobs_unlink_completed(pool, job);
        ahoy_jobs_unlink_all(pool, job);
        pthread_mutex_unlock(&pool->mutex);
    }
    pthread_mutex_destroy(&job->mutex);
    pthread_cond_destroy(&job->cond);
    free(job);
}

static void ahoy_job_execute(struct AhoyPool* pool, struct AhoyJob* job) {
    AhoyArenaMark job_mark = ahoy_arena_mark(__ahoy_frame_arena);
    if (job->kind == 1) {
        ((void(*)(void*, intptr_t, intptr_t, intptr_t, intptr_t, void*))job->fn.fn)(
            job->fn.env, job->a0, job->a1, job->a2, job->a3, (void*)job);
    } else {
        job->result = ((intptr_t(*)(void*, intptr_t))job->fn.fn)(job->fn.env, job->arg);
    }
    ahoy_arena_rewind(__ahoy_frame_arena, job_mark);
    pthread_mutex_lock(&pool->mutex);
    job->in_completed = 1;
    job->next_completed = NULL;
    if (pool->completed_tail) pool->completed_tail->next_completed = job; else pool->completed = job;
    pool->completed_tail = job;
    pthread_mutex_unlock(&pool->mutex);
    pthread_mutex_lock(&job->mutex);
    job->done = 1;
    pthread_cond_broadcast(&job->cond);
    pthread_mutex_unlock(&job->mutex);
}

static void* ahoy_job_worker(void* data) {
    struct AhoyPool* pool = (struct AhoyPool*)data;
    /* Per-worker arena (phase 6): each worker owns a private frame arena
       in TLS so routed allocations never touch another thread's arena.
       Under toolchains without real TLS (tcc: AHOY_TLS is empty) the
       globals below are process-wide, so save and restore the previous
       pointer instead of clearing it: clearing would leave the main
       thread with a NULL arena (silent malloc fallback, never rewound)
       after the worker exits. NOTE: without TLS the main thread and
       workers still share the pointer while jobs run — route threaded
       workloads through gcc/clang builds, where TLS is real. */
    AhoyArena* __prev_arena = __ahoy_frame_arena;
    __ahoy_frame_arena = ahoy_arena_new(1 << 16);
    for (;;) {
        pthread_mutex_lock(&pool->mutex);
        while (pool->head == NULL && !pool->stop) {
            pthread_cond_wait(&pool->work, &pool->mutex);
        }
        if (pool->head == NULL && pool->stop) {
            pthread_mutex_unlock(&pool->mutex);
            break;
        }
        struct AhoyJob* job = pool->head;
        pool->head = job->next;
        if (pool->head == NULL) pool->tail = NULL;
        pthread_mutex_unlock(&pool->mutex);

        /* Rewind per job so worker temps do not accumulate across jobs;
           ahoy_job_execute also queues the completed job and publishes done. */
        ahoy_job_execute(pool, job);
    }
    ahoy_arena_destroy(__ahoy_frame_arena);
    __ahoy_frame_arena = __prev_arena;
    return NULL;
}

AhoyPool* ahoy_jobs_new(int count) {
    if (count < 1) count = 1;
    AhoyPool* pool = (AhoyPool*)calloc(1, sizeof(AhoyPool));
    /* Init the synchronisation primitives BEFORE spawning workers: a worker
       starts running inside pthread_create and immediately locks pool->mutex
       and waits on pool->work. Initialising them afterwards re-zeros objects
       that already have waiters, which drops the waiter from the condvar's
       bookkeeping (seen on glibc/linux: ahoy_jobs_stop's broadcast never
       woke the worker and pthread_join hung the game at boot - black
       window). */
    pthread_mutex_init(&pool->mutex, NULL);
    pthread_cond_init(&pool->work, NULL);
#ifdef __TINYC__
    /* TCC has no TLS: the worker arena pointer is process-wide, so a worker
       and the main thread would race on __ahoy_frame_arena. Run jobs inline
       on the submitting thread instead (correct, just serial). */
    (void)count;
    pool->thread_count = 0;
    pool->threads = NULL;
#else
    pool->thread_count = count;
    pool->threads = (pthread_t*)calloc(count, sizeof(pthread_t));
    {
        int created = 0;
        for (int i = 0; i < count; i++) {
            if (pthread_create(&pool->threads[created], NULL, ahoy_job_worker, pool) == 0) {
                created++;
            }
        }
        pool->thread_count = created;
        if (created == 0) {
            /* No worker threads (single-threaded platforms: emscripten
               without -pthread returns an error from pthread_create, and
               a restricted OS may refuse the thread). Fall back to the
               tcc path: submitted jobs run inline on the caller, so the
               game still boots instead of blocking forever in wait(). */
            free(pool->threads);
            pool->threads = NULL;
        }
    }
#endif
    return pool;
}

AhoyJob* ahoy_jobs_submit(AhoyPool* pool, AhoyFn fn, intptr_t arg) {
    AhoyJob* job = (AhoyJob*)calloc(1, sizeof(AhoyJob));
    job->fn = fn;
    job->arg = arg;
    job->pool = pool;
    pthread_mutex_init(&job->mutex, NULL);
    pthread_cond_init(&job->cond, NULL);
    pthread_mutex_lock(&pool->mutex);
    if (pool->thread_count != 0) {
        if (pool->tail) pool->tail->next = job; else pool->head = job;
        pool->tail = job;
        pthread_cond_signal(&pool->work);
    }
    if (pool->all_tail) pool->all_tail->next_all = job; else pool->all = job;
    pool->all_tail = job;
    pthread_mutex_unlock(&pool->mutex);
    if (pool->thread_count == 0) ahoy_job_execute(pool, job);
    return job;
}

/* Blocks for the result and consumes the job: do not use the handle after
   wait. Jobs are owned by the pool until waited for or drained. */
intptr_t ahoy_jobs_wait(AhoyJob* job) {
    if (job == NULL) return 0;
    struct AhoyPool* pool = job->pool;
    pthread_mutex_lock(&job->mutex);
    while (!job->done) pthread_cond_wait(&job->cond, &job->mutex);
    pthread_mutex_unlock(&job->mutex);
    intptr_t result = job->result;
    ahoy_jobs_free(pool, job);
    return result;
}

/* Non-blocking read; the handle stays valid until waited for or drained. */
intptr_t ahoy_jobs_result(AhoyJob* job) {
    if (job == NULL || !job->done) return 0;
    return job->result;
}

int ahoy_jobs_done(AhoyJob* job) {
    return (job != NULL && job->done) ? 1 : 0;
}

/* Hand every finished job that nobody waited for to handler(job, context),
   then consume those jobs. Returns how many were handed out. */
int ahoy_jobs_drain(AhoyPool* pool, AhoyFn handler, intptr_t context) {
    if (pool == NULL) return 0;
    pthread_mutex_lock(&pool->mutex);
    struct AhoyJob* list = pool->completed;
    pool->completed = NULL;
    pool->completed_tail = NULL;
    for (struct AhoyJob* j = list; j != NULL; j = j->next_completed) {
        /* A job enters the completed queue only after its result is written,
           but the worker publishes done afterwards. drain() promises finished
           jobs, and j.result|| refuses a job whose done is still 0, so publish
           it here: without this a drained job's result read back as 0. */
        pthread_mutex_lock(&j->mutex);
        j->done = 1;
        pthread_mutex_unlock(&j->mutex);
        j->in_completed = 0;
    }
    pthread_mutex_unlock(&pool->mutex);

    int count = 0;
    struct AhoyJob* job = list;
    while (job != NULL) {
        struct AhoyJob* next = job->next_completed;
        job->next_completed = NULL;
        ((void(*)(void*, intptr_t, intptr_t))handler.fn)(handler.env, (intptr_t)job, context);
        ahoy_jobs_free(pool, job);
        job = next;
        count++;
    }
    return count;
}

void ahoy_jobs_stop(AhoyPool* pool) {
    if (pool == NULL) return;
    pthread_mutex_lock(&pool->mutex);
    if (pool->stopped) {   /* stop is idempotent: explicit stop + scope exit */
        pthread_mutex_unlock(&pool->mutex);
        return;
    }
    pool->stopped = 1;
    pool->stop = 1;
    pthread_cond_broadcast(&pool->work);
    pthread_mutex_unlock(&pool->mutex);
    for (int i = 0; i < pool->thread_count; i++) pthread_join(pool->threads[i], NULL);
    free(pool->threads);
    pool->threads = NULL;
}

void ahoy_jobs_destroy(AhoyPool* pool) {
    if (pool == NULL) return;
    ahoy_jobs_stop(pool);
    /* every job the pool handed out is owned by it until consumed */
    struct AhoyJob* job = pool->all;
    while (job != NULL) {
        struct AhoyJob* next = job->next_all;
        pthread_mutex_destroy(&job->mutex);
        pthread_cond_destroy(&job->cond);
        free(job);
        job = next;
    }
    pool->all = NULL;
    pool->all_tail = NULL;
    pthread_mutex_destroy(&pool->mutex);
    pthread_cond_destroy(&pool->work);
    free(pool);
}

/* ---- v2 ABI (S3 7.4) ----------------------------------------------------
 * ahoy_jobs_run stages N v2 jobs on the pool and runs them, waiting for all
 * before returning. Tasks receive their arguments and the job handle; a task
 * writes its result with ahoy_job_ret_* (generated inline, no extra call).
 * Results are then copied out in submit order into the pool's last-result
 * slots, which ahoy_jobs_last_* read -- deterministic order regardless of
 * worker scheduling, so parallel reductions stay reproducible.
 * count == 0 is a no-op; count == 1 degenerates to a synchronous call. */

void ahoy_jobs_run(AhoyPool* pool, AhoyFn fn, intptr_t a0, intptr_t a1, intptr_t a2, intptr_t a3, int kind) {
    if (pool == NULL) return;
    AhoyJob* job = (AhoyJob*)calloc(1, sizeof(AhoyJob));
    job->fn = fn;
    job->kind = 1;
    job->a0 = a0;
    job->a1 = a1;
    job->a2 = a2;
    job->a3 = a3;
    job->pool = pool;
    pthread_mutex_init(&job->mutex, NULL);
    pthread_cond_init(&job->cond, NULL);
    pthread_mutex_lock(&pool->mutex);
    if (pool->thread_count != 0) {
        if (pool->tail) pool->tail->next = job; else pool->head = job;
        pool->tail = job;
        /* Broadcast, not signal: parloop stages N jobs back to back, and a
           signal wakes one waiter while the others may not be waiting yet. */
        pthread_cond_broadcast(&pool->work);
    }
    if (pool->all_tail) pool->all_tail->next_all = job; else pool->all = job;
    pool->all_tail = job;
    pthread_mutex_unlock(&pool->mutex);
    if (pool->thread_count == 0) ahoy_job_execute(pool, job);
    {
        /* capture before wait() frees the job */
        AhoyJob* j = job;
        pthread_mutex_lock(&j->mutex);
        while (!j->done) pthread_cond_wait(&j->cond, &j->mutex);
        pthread_mutex_unlock(&j->mutex);
        pool->last_ptr = j->ret_ptr;
        pool->last_bits = j->ret_bits;
        pool->last_int = j->ret_int;
    }
    ahoy_jobs_wait(job);
    (void)kind;
}

/* ahoy_jobs_go stages a v2 job WITHOUT waiting; ahoy_jobs_join waits for it
 * and stages its result. Submitting all chunks before joining any is what
 * makes p.parloop actually parallel (each run() waits, so a run-per-chunk
 * loop would serialize). */
void* ahoy_jobs_go(AhoyPool* pool, AhoyFn fn, intptr_t a0, intptr_t a1, intptr_t a2, intptr_t a3, int kind) {
    if (pool == NULL) return NULL;
    AhoyJob* job = (AhoyJob*)calloc(1, sizeof(AhoyJob));
    job->fn = fn;
    job->kind = 1;
    job->a0 = a0;
    job->a1 = a1;
    job->a2 = a2;
    job->a3 = a3;
    job->pool = pool;
    pthread_mutex_init(&job->mutex, NULL);
    pthread_cond_init(&job->cond, NULL);
    pthread_mutex_lock(&pool->mutex);
    if (pool->thread_count != 0) {
        if (pool->tail) pool->tail->next = job; else pool->head = job;
        pool->tail = job;
        pthread_cond_signal(&pool->work);
    }
    if (pool->all_tail) pool->all_tail->next_all = job; else pool->all = job;
    pool->all_tail = job;
    pthread_mutex_unlock(&pool->mutex);
    if (pool->thread_count == 0) ahoy_job_execute(pool, job);
    (void)kind;
    return job;
}


void ahoy_jobs_join(void* handle) {
    AhoyJob* job = (AhoyJob*)handle;
    if (job == NULL) return;
    struct AhoyPool* pool = job->pool;
    pthread_mutex_lock(&job->mutex);
    while (!job->done) pthread_cond_wait(&job->cond, &job->mutex);
    pthread_mutex_unlock(&job->mutex);
    pool->last_ptr = job->ret_ptr;
    pool->last_bits = job->ret_bits;
    pool->last_int = job->ret_int;
    ahoy_jobs_wait(job);
}

intptr_t ahoy_jobs_last_ptr(AhoyPool* pool) { return pool ? pool->last_ptr : 0; }
intptr_t ahoy_jobs_last_bits(AhoyPool* pool) { return pool ? pool->last_bits : 0; }
/* ---- parloop (S3 7.5) ----------------------------------------------------
 * Chunked data-parallel loop. Deliberately NOT built on the job pool: the
 * pool's shared queue takes a mutex per dequeue and a condvar per wake, which
 * dominated the work and serialized the chunks (measured: 4 workers ran 20x
 * the CPU of 1). Here each worker gets its chunk up front and runs it with no
 * locks at all -- raw threads, joined at the end. Chunks are contiguous and
 * cover [lo,hi) exactly, so a reduction over per-chunk storage is
 * deterministic. Contract: a chunk must only touch its own range (no shared
 * container mutation, no GL). */

typedef struct {
    AhoyFn fn;
    int lo, hi;         /* this worker's slice */
    intptr_t ctx;
} AhoyParLoopChunk;

static void* ahoy_parloop_worker(void* data) {
    AhoyParLoopChunk* c = (AhoyParLoopChunk*)data;
    if (c->hi > c->lo) ((void(*)(void*, int, int, intptr_t))c->fn.fn)(c->fn.env, c->lo, c->hi, c->ctx);
    return NULL;
}

void ahoy_parloop(int lo, int hi, int count, AhoyFn fn, intptr_t ctx) {
    int n = count, i, total;
    AhoyParLoopChunk* chunks;
    pthread_t* th;
    if (n < 1) n = 1;
    total = hi - lo;
    if (total <= 0) return;
    if (n > total) n = total;
    chunks = (AhoyParLoopChunk*)calloc((size_t)n, sizeof(AhoyParLoopChunk));
    th = (pthread_t*)calloc((size_t)n, sizeof(pthread_t));
    for (i = 0; i < n; i++) {
        int start = lo + (int)((long long)total * i / n);
        int end = lo + (int)((long long)total * (i + 1) / n);
        chunks[i].fn = fn;
        chunks[i].lo = start;
        chunks[i].hi = end;
        chunks[i].ctx = ctx;
    }
    /* main thread takes the last chunk; workers take the rest */
    for (i = 0; i < n - 1; i++) pthread_create(&th[i], NULL, ahoy_parloop_worker, &chunks[i]);
    ahoy_parloop_worker(&chunks[n - 1]);
    for (i = 0; i < n - 1; i++) pthread_join(th[i], NULL);
    free(chunks);
    free(th);
}

/* ---- parloop_retry: supervised chunk retry -------------------------------
 * Same deterministic split as ahoy_parloop, but each chunk reports success
 * through its return value (non-zero). A chunk that reports failure is
 * re-run on the next attempt; all chunks are re-run with the same ctx and a
 * fresh chunk record, so a failed attempt must not leave outputs that make
 * the next attempt read stale state. This is the useful subset of an
 * Erlang-style supervisor: retry and report, not restart trees. */
typedef struct {
    AhoyFn fn;
    int lo, hi;
    intptr_t ctx;
    int ok;
} AhoyParLoopRetryChunk;

static void* ahoy_parloop_retry_worker(void* data) {
    AhoyParLoopRetryChunk* c = (AhoyParLoopRetryChunk*)data;
    if (c->hi > c->lo) {
        c->ok = ((int(*)(void*, int, int, intptr_t))c->fn.fn)(c->fn.env, c->lo, c->hi, c->ctx);
    } else {
        c->ok = 1;
    }
    return NULL;
}

int ahoy_parloop_retry(int lo, int hi, int count, AhoyFn fn, intptr_t ctx, int attempts) {
    int n = count, i, total, attempt, all_ok;
    AhoyParLoopRetryChunk* chunks;
    pthread_t* th;
    if (attempts < 1) attempts = 1;
    if (attempts > 64) attempts = 64;
    if (n < 1) n = 1;
    total = hi - lo;
    if (total <= 0) return 1;
    if (n > total) n = total;
    chunks = (AhoyParLoopRetryChunk*)calloc((size_t)n, sizeof(AhoyParLoopRetryChunk));
    th = (pthread_t*)calloc((size_t)n, sizeof(pthread_t));
    if (chunks == NULL || th == NULL) {
        free(chunks);
        free(th);
        return 0;
    }
    for (attempt = 0; attempt < attempts; attempt++) {
        int created;
        all_ok = 1;
        for (i = 0; i < n; i++) {
            int start = lo + (int)((long long)total * i / n);
            int end = lo + (int)((long long)total * (i + 1) / n);
            chunks[i].fn = fn;
            chunks[i].lo = start;
            chunks[i].hi = end;
            chunks[i].ctx = ctx;
            chunks[i].ok = 0;
        }
        created = 0;
        for (i = 0; i < n - 1; i++) {
            if (pthread_create(&th[created], NULL, ahoy_parloop_retry_worker, &chunks[i]) == 0) {
                created++;
            } else {
                chunks[i].ok = 0;  /* could not run: counts as a failed attempt */
            }
        }
        ahoy_parloop_retry_worker(&chunks[n - 1]);
        for (i = 0; i < created; i++) pthread_join(th[i], NULL);
        for (i = 0; i < n; i++) {
            if (!chunks[i].ok) all_ok = 0;
        }
        if (all_ok) {
            free(chunks);
            free(th);
            return 1;
        }
    }
    fprintf(stderr, "ahoy: parloop_retry gave up after %d attempt(s)\n", attempts);
    for (i = 0; i < n; i++) {
        if (!chunks[i].ok) fprintf(stderr, "  chunk [%d,%d) still failing\n", chunks[i].lo, chunks[i].hi);
    }
    fflush(stderr);
    free(chunks);
    free(th);
    return 0;
}

int ahoy_jobs_count(AhoyPool* pool) { return pool ? pool->thread_count : 1; }
double ahoy_jobs_last_float(AhoyPool* pool) {
    intptr_t b = pool ? pool->last_bits : 0;
    double d;
    memcpy(&d, &b, sizeof(double));
    return d;
}
intptr_t ahoy_jobs_last_int(AhoyPool* pool) { return pool ? pool->last_int : 0; }

/* Task-side result store (S3 7.4): the generated thunk cannot see the job
 * struct (it is emitted before this runtime), so results travel through this
 * one-word setter. kind: 0 int/bool, 1 float bits, 2 pointer/ownership,
 * 3 void (no store). */
void ahoy_job_ret(void* job, int kind, intptr_t v) {
    AhoyJob* j = (AhoyJob*)job;
    if (j == NULL) return;
    j->ret_kind = kind;
    if (kind == 0) j->ret_int = v;
    else if (kind == 1) j->ret_bits = v;
    else if (kind == 2) j->ret_ptr = v;
}
`
}

// getGoRuntime returns the portable task runtime for `ahoy f(args)`.
//
// Design notes:
//   - One global FIFO and one mutex. Task bodies run outside the lock, so
//     coarse tasks (asset decode, chunk generation) are parallel.
//   - The thread that joins helps execute queued tasks. This prevents the
//     fixed-pool deadlock where every worker is blocked in a nested join.
//   - The current implicit group uses a real TLS slot (pthread_key_t /
//     TlsAlloc), not AHOY_TLS, because TCC has no thread-local storage.
//   - Group counts are maintained under the pool lock, so no atomics and no
//     compiler-specific builtins are required.
func getGoRuntime() string {
	return `#if defined(_WIN32)
#include <windows.h>
typedef CRITICAL_SECTION AhoyGoMutex;
typedef CONDITION_VARIABLE AhoyGoCond;
typedef HANDLE AhoyGoThread;
#define AHOY_GO_THREAD_RET DWORD WINAPI
#else
#include <pthread.h>
#include <unistd.h>
#include <time.h>
typedef pthread_mutex_t AhoyGoMutex;
typedef pthread_cond_t AhoyGoCond;
typedef pthread_t AhoyGoThread;
#define AHOY_GO_THREAD_RET void*
#endif

typedef struct AhoyGoTask {
    AhoyGoFn fn;
    void* env;
    struct AhoyGoGroup* group;
    struct AhoyGoTask* next;          /* run queue */
    struct AhoyGoTask* all_next;      /* group registry, freed at join */
    const char* name;                 /* Ahoy function name */
    const char* spawn_file;           /* Ahoy spawn site */
    int spawn_line;
    int state;                        /* 0 queued, 1 running, 2 done */
    int done;                         /* completed (record stays alive) */
    int deps_left;                    /* producers not finished yet */
    int ndeps;                        /* size of deps[] */
    struct AhoyGoTask** deps;         /* internal hand-off dependencies */
} AhoyGoTask;

static AhoyGoMutex __ahoy_go_mutex;
static AhoyGoCond __ahoy_go_work;
static AhoyGoTask* __ahoy_go_head = NULL;
static AhoyGoTask* __ahoy_go_tail = NULL;
static int __ahoy_go_stop = 0;
static int __ahoy_go_started = 0;
static int __ahoy_go_workers = 0;
static AhoyGoThread* __ahoy_go_threads = NULL;
#if defined(_WIN32)
static DWORD __ahoy_go_tls = TLS_OUT_OF_INDEXES;
static DWORD __ahoy_go_cur_tls = TLS_OUT_OF_INDEXES;
#else
static pthread_key_t __ahoy_go_tls;
static int __ahoy_go_tls_ready = 0;
static pthread_key_t __ahoy_go_cur_tls;
static int __ahoy_go_cur_tls_ready = 0;
#endif

static void ahoy_go_mutex_init(AhoyGoMutex* m) {
#if defined(_WIN32)
    InitializeCriticalSection(m);
#else
    pthread_mutex_init(m, NULL);
#endif
}
static void ahoy_go_mutex_destroy(AhoyGoMutex* m) {
#if defined(_WIN32)
    DeleteCriticalSection(m);
#else
    pthread_mutex_destroy(m);
#endif
}
static void ahoy_go_mutex_lock(AhoyGoMutex* m) {
#if defined(_WIN32)
    EnterCriticalSection(m);
#else
    pthread_mutex_lock(m);
#endif
}
static void ahoy_go_mutex_unlock(AhoyGoMutex* m) {
#if defined(_WIN32)
    LeaveCriticalSection(m);
#else
    pthread_mutex_unlock(m);
#endif
}
static void ahoy_go_cond_init(AhoyGoCond* c) {
#if defined(_WIN32)
    InitializeConditionVariable(c);
#else
    pthread_cond_init(c, NULL);
#endif
}
static void ahoy_go_cond_destroy(AhoyGoCond* c) {
#if defined(_WIN32)
    (void)c;
#else
    pthread_cond_destroy(c);
#endif
}
static void ahoy_go_cond_wait(AhoyGoCond* c, AhoyGoMutex* m) {
#if defined(_WIN32)
    SleepConditionVariableCS(c, m, INFINITE);
#else
    pthread_cond_wait(c, m);
#endif
}
static void ahoy_go_cond_broadcast(AhoyGoCond* c) {
#if defined(_WIN32)
    WakeAllConditionVariable(c);
#else
    pthread_cond_broadcast(c);
#endif
}
static void ahoy_go_cond_signal(AhoyGoCond* c) {
#if defined(_WIN32)
    WakeConditionVariable(c);
#else
    pthread_cond_signal(c);
#endif
}

/* Monotonic milliseconds. Used for bounded joins (ahoy_wait(ms)) only. */
static double ahoy_go_now_ms(void) {
#if defined(_WIN32)
    return (double)GetTickCount64();
#else
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (double)ts.tv_sec * 1000.0 + (double)ts.tv_nsec / 1000000.0;
#endif
}

/* Wait on the work condvar for at most ms milliseconds. */
static void ahoy_go_cond_timedwait(AhoyGoCond* c, AhoyGoMutex* m, double ms) {
#if defined(_WIN32)
    if (ms < 1.0) ms = 1.0;
    SleepConditionVariableCS(c, m, (DWORD)ms);
#else
    struct timespec ts;
    long long nsec;
    if (ms < 1.0) ms = 1.0;
    clock_gettime(CLOCK_REALTIME, &ts);
    nsec = (long long)ts.tv_nsec + (long long)(ms * 1000000.0);
    ts.tv_sec += (long)(nsec / 1000000000LL);
    ts.tv_nsec = (long)(nsec % 1000000000LL);
    pthread_cond_timedwait(c, m, &ts);
#endif
}

static struct AhoyGoGroup* ahoy_go_tls_get(void) {
#if defined(_WIN32)
    if (__ahoy_go_tls == TLS_OUT_OF_INDEXES) return NULL;
    return (struct AhoyGoGroup*)TlsGetValue(__ahoy_go_tls);
#else
    if (!__ahoy_go_tls_ready) return NULL;
    return (struct AhoyGoGroup*)pthread_getspecific(__ahoy_go_tls);
#endif
}
static void ahoy_go_tls_set(struct AhoyGoGroup* g) {
#if defined(_WIN32)
    if (__ahoy_go_tls == TLS_OUT_OF_INDEXES) return;
    TlsSetValue(__ahoy_go_tls, (LPVOID)g);
#else
    if (!__ahoy_go_tls_ready) return;
    pthread_setspecific(__ahoy_go_tls, g);
#endif
}

/* The task currently executing on this thread. Separate from the group slot
 * because ahoy_go_run deliberately hides the spawner's group while a task
 * body runs; attribution still needs to know which task is running. */
static AhoyGoTask* ahoy_go_cur_task_get(void) {
#if defined(_WIN32)
    if (__ahoy_go_cur_tls == TLS_OUT_OF_INDEXES) return NULL;
    return (AhoyGoTask*)TlsGetValue(__ahoy_go_cur_tls);
#else
    if (!__ahoy_go_cur_tls_ready) return NULL;
    return (AhoyGoTask*)pthread_getspecific(__ahoy_go_cur_tls);
#endif
}
static void ahoy_go_cur_task_set(AhoyGoTask* t) {
#if defined(_WIN32)
    if (__ahoy_go_cur_tls == TLS_OUT_OF_INDEXES) return;
    TlsSetValue(__ahoy_go_cur_tls, (LPVOID)t);
#else
    if (!__ahoy_go_cur_tls_ready) return;
    pthread_setspecific(__ahoy_go_cur_tls, t);
#endif
}

static const char* ahoy_go_base_name(const char* path) {
    const char* base = path;
    const char* p;
    if (path == NULL) return "?";
    for (p = path; *p != '\0'; p++) {
        if (*p == '/' || *p == '\\') base = p + 1;
    }
    return base;
}

/* Stop a group from starting more work. Running tasks cannot be interrupted
 * (generated C has no unwind), which is why failure and timeout paths abort
 * with a diagnostic instead of waiting; the flag stops queued tasks from
 * starting in the window before the process exits. Caller holds the pool
 * lock. */
static void ahoy_go_cancel_group(AhoyGoGroup* g) {
    if (g == NULL) return;
    g->cancelled = 1;
}

/* A bounded snapshot of a group's live tasks, taken under the pool lock so the
 * report can be printed without holding it (a blocked stderr must never
 * deadlock the failure path). String members point at static literals. */
#define AHOY_GO_SNAP_MAX 32
typedef struct {
    const char* name;
    const char* file;
    int line;
    int state;
} AhoyGoTaskSnap;

/* Fatal-report hook installed at ahoy_go_init. A panic or bounds failure in a
 * spawned task reports the task, its spawn site and the failing line, marks
 * the group failed/cancelled, then the caller exits. */
static void ahoy_go_task_fatal(const char* file, int line) {
    AhoyGoTask* task = ahoy_go_cur_task_get();
    AhoyGoGroup* g;
    AhoyGoTask* t;
    AhoyGoTaskSnap snap[AHOY_GO_SNAP_MAX];
    int ns = 0;
    int outstanding = 0;
    int i;
    if (task == NULL) {
        if (file != NULL) fprintf(stderr, "\nFATAL: runtime error at %s:%d\n", ahoy_go_base_name(file), line);
        fflush(stderr);
        return;
    }
    g = task->group;
    ahoy_go_mutex_lock(&__ahoy_go_mutex);
    if (g != NULL) {
        g->failed = 1;
        if (g->failure_task == NULL) g->failure_task = task;
        ahoy_go_cancel_group(g);
        outstanding = (int)g->count;
        for (t = g->all_tasks; t != NULL && ns < AHOY_GO_SNAP_MAX; t = t->all_next) {
            if (t == task || t->done) continue;
            snap[ns].name = t->name;
            snap[ns].file = t->spawn_file;
            snap[ns].line = t->spawn_line;
            snap[ns].state = t->state;
            ns++;
        }
    }
    ahoy_go_mutex_unlock(&__ahoy_go_mutex);
    fprintf(stderr, "\nFATAL: task '%s' failed\n", task->name != NULL ? task->name : "?");
    fprintf(stderr, "  spawned at %s:%d\n", ahoy_go_base_name(task->spawn_file), task->spawn_line);
    if (file != NULL) fprintf(stderr, "  failed at  %s:%d\n", ahoy_go_base_name(file), line);
    if (g != NULL) {
        fprintf(stderr, "  group aborted; %d other task(s) cancelled\n", outstanding > 0 ? outstanding - 1 : 0);
        for (i = 0; i < ns; i++) {
            fprintf(stderr, "    %-7s '%s' (spawned at %s:%d)\n",
                    snap[i].state == 1 ? "running" : "queued",
                    snap[i].name != NULL ? snap[i].name : "?",
                    ahoy_go_base_name(snap[i].file), snap[i].line);
        }
    }
    fflush(stderr);
}

/* Safety net for a group marked failed by a path that did not abort. */
static void ahoy_go_report_group_failure(AhoyGoGroup* g) {
    AhoyGoTask* t = g != NULL ? g->failure_task : NULL;
    if (t != NULL) {
        fprintf(stderr, "\nFATAL: task group failed: '%s' spawned at %s:%d\n",
                t->name != NULL ? t->name : "?", ahoy_go_base_name(t->spawn_file), t->spawn_line);
    } else {
        fprintf(stderr, "\nFATAL: task group failed\n");
    }
    fflush(stderr);
    exit(1);
}

char* ahoy_go_strdup(const char* s) {
    if (s == NULL) return NULL;
#if defined(_WIN32)
    return _strdup(s);
#else
    return strdup(s);
#endif
}

static int ahoy_go_cpu_count(void) {
    const char* env = getenv("AHOY_GO_WORKERS");
    if (env != NULL) {
        int n = atoi(env);
        if (n > 0) return n;
    }
#if defined(_WIN32)
    {
        SYSTEM_INFO si;
        GetSystemInfo(&si);
        if (si.dwNumberOfProcessors > 0) return (int)si.dwNumberOfProcessors;
    }
#else
    {
        long n = sysconf(_SC_NPROCESSORS_ONLN);
        if (n > 0) return (int)n;
    }
#endif
    return 4;
}

/* Queue a ready task. The caller holds __ahoy_go_mutex. */
static void ahoy_go_enqueue_locked(AhoyGoTask* task) {
    task->next = NULL;
    if (__ahoy_go_tail != NULL) __ahoy_go_tail->next = task; else __ahoy_go_head = task;
    __ahoy_go_tail = task;
}

/* Mark a task complete and release its dependents. Caller holds the pool
 * lock. A task skipped because the group was cancelled releases dependents
 * the same way, so a long hand-off chain cannot keep the count alive. */
static void ahoy_go_complete_locked(AhoyGoTask* task) {
    struct AhoyGoGroup* group = task->group;
    AhoyGoTask* other;
    if (task->done) return;
    task->done = 1;
    task->state = 2;
    if (group == NULL) return;
    for (other = group->all_tasks; other != NULL; other = other->all_next) {
        int j;
        if (other == task || other->done || other->deps_left <= 0) continue;
        for (j = 0; j < other->ndeps; j++) {
            if (other->deps[j] == task) {
                other->deps_left--;
                break;
            }
        }
        if (other->deps_left == 0) {
            if (group->cancelled) ahoy_go_complete_locked(other);
            else ahoy_go_enqueue_locked(other);
        }
    }
    group->count--;
    ahoy_go_cond_broadcast(&__ahoy_go_work);
}

static void ahoy_go_run(AhoyGoTask* task) {
    struct AhoyGoGroup* group = task->group;
    AhoyArena* arena = __ahoy_frame_arena;
    AhoyArenaMark mark;
    AhoyGoTask* saved_task = ahoy_go_cur_task_get();
    struct AhoyGoGroup* saved_group;
    int skipped = 0;
    ahoy_go_mutex_lock(&__ahoy_go_mutex);
    if (group != NULL && group->cancelled) skipped = 1;
    else task->state = 1;
    ahoy_go_mutex_unlock(&__ahoy_go_mutex);
    if (!skipped) {
        if (arena != NULL) mark = ahoy_arena_mark(arena);
        // A task is a fresh top-level call. Hide the spawner's group while it
        // runs so a nested spawn belongs to the task's own function group,
        // then restore the joining thread's group.
        saved_group = ahoy_go_tls_get();
        ahoy_go_tls_set(NULL);
        ahoy_go_cur_task_set(task);
        task->fn(task->env);
        ahoy_go_cur_task_set(saved_task);
        ahoy_go_tls_set(saved_group);
        // Reclaim task-local arena temporaries. Anything that escapes does so
        // as owned heap storage, per the return/storage contract.
        if (arena != NULL) ahoy_arena_rewind(arena, mark);
    }
    if (group != NULL) {
        ahoy_go_mutex_lock(&__ahoy_go_mutex);
        ahoy_go_complete_locked(task);
        ahoy_go_mutex_unlock(&__ahoy_go_mutex);
    }
}

#if defined(_WIN32)
static DWORD WINAPI ahoy_go_worker(void* arg) {
    (void)arg;
    int created_arena = 0;
    if (__ahoy_frame_arena == NULL) {
        __ahoy_frame_arena = ahoy_arena_new(1 << 16);
        created_arena = 1;
    }
    for (;;) {
        AhoyGoTask* task;
        ahoy_go_mutex_lock(&__ahoy_go_mutex);
        while (!__ahoy_go_stop && __ahoy_go_head == NULL) {
            ahoy_go_cond_wait(&__ahoy_go_work, &__ahoy_go_mutex);
        }
        if (__ahoy_go_stop && __ahoy_go_head == NULL) {
            ahoy_go_mutex_unlock(&__ahoy_go_mutex);
            break;
        }
        task = __ahoy_go_head;
        __ahoy_go_head = task->next;
        if (__ahoy_go_head == NULL) __ahoy_go_tail = NULL;
        ahoy_go_mutex_unlock(&__ahoy_go_mutex);
        ahoy_go_run(task);
    }
    if (created_arena) {
        ahoy_arena_destroy(__ahoy_frame_arena);
        __ahoy_frame_arena = NULL;
    }
    return 0;
}
#else
static void* ahoy_go_worker(void* arg) {
    (void)arg;
    int created_arena = 0;
    if (__ahoy_frame_arena == NULL) {
        __ahoy_frame_arena = ahoy_arena_new(1 << 16);
        created_arena = 1;
    }
    for (;;) {
        AhoyGoTask* task;
        ahoy_go_mutex_lock(&__ahoy_go_mutex);
        while (!__ahoy_go_stop && __ahoy_go_head == NULL) {
            ahoy_go_cond_wait(&__ahoy_go_work, &__ahoy_go_mutex);
        }
        if (__ahoy_go_stop && __ahoy_go_head == NULL) {
            ahoy_go_mutex_unlock(&__ahoy_go_mutex);
            break;
        }
        task = __ahoy_go_head;
        __ahoy_go_head = task->next;
        if (__ahoy_go_head == NULL) __ahoy_go_tail = NULL;
        ahoy_go_mutex_unlock(&__ahoy_go_mutex);
        ahoy_go_run(task);
    }
    if (created_arena) {
        ahoy_arena_destroy(__ahoy_frame_arena);
        __ahoy_frame_arena = NULL;
    }
    return NULL;
}
#endif

void ahoy_go_init(void) {
    int i;
    int n;
    if (__ahoy_go_started) return;
    __ahoy_go_started = 1;
    ahoy_go_mutex_init(&__ahoy_go_mutex);
    ahoy_go_cond_init(&__ahoy_go_work);
#if defined(_WIN32)
    __ahoy_go_tls = TlsAlloc();
    __ahoy_go_cur_tls = TlsAlloc();
#else
    pthread_key_create(&__ahoy_go_tls, NULL);
    __ahoy_go_tls_ready = 1;
    pthread_key_create(&__ahoy_go_cur_tls, NULL);
    __ahoy_go_cur_tls_ready = 1;
#endif
    __ahoy_fatal_task_hook = ahoy_go_task_fatal;
    n = ahoy_go_cpu_count();
    if (n < 1) n = 1;
    if (n > 256) n = 256;
    __ahoy_go_workers = n;
    __ahoy_go_threads = (AhoyGoThread*)calloc((size_t)n, sizeof(AhoyGoThread));
    if (__ahoy_go_threads == NULL) {
        fprintf(stderr, "ahoy: out of memory creating task workers\n");
        abort();
    }
    for (i = 0; i < n; i++) {
#if defined(_WIN32)
        __ahoy_go_threads[i] = CreateThread(NULL, 0, ahoy_go_worker, NULL, 0, NULL);
        if (__ahoy_go_threads[i] == NULL) {
            fprintf(stderr, "ahoy: CreateThread failed for task worker\n");
            abort();
        }
#else
        if (pthread_create(&__ahoy_go_threads[i], NULL, ahoy_go_worker, NULL) != 0) {
            fprintf(stderr, "ahoy: pthread_create failed for task worker\n");
            abort();
        }
#endif
    }
}

int ahoy_go_worker_count(void) {
    if (!__ahoy_go_started) ahoy_go_init();
    return __ahoy_go_workers;
}

void ahoy_go_enter(struct AhoyGoGroup* g) {
    if (!__ahoy_go_started) ahoy_go_init();
    g->count = 0;
    g->parent = ahoy_go_tls_get();
    g->all_tasks = NULL;
    g->failed = 0;
    g->cancelled = 0;
    g->failure_task = NULL;
    ahoy_go_tls_set(g);
}

/* Release every completed task record of a fully joined group. The caller
 * has observed count == 0, so no worker can still read these records. */
static void ahoy_go_free_group_tasks(struct AhoyGoGroup* g) {
    AhoyGoTask* task = g->all_tasks;
    g->all_tasks = NULL;
    while (task != NULL) {
        AhoyGoTask* next = task->all_next;
        free(task->deps);
        free(task);
        task = next;
    }
}

static void ahoy_go_join_group(struct AhoyGoGroup* g) {
    if (g == NULL) return;
    for (;;) {
        AhoyGoTask* task = NULL;
        ahoy_go_mutex_lock(&__ahoy_go_mutex);
        if (g->count <= 0) {
            ahoy_go_mutex_unlock(&__ahoy_go_mutex);
            break;
        }
        if (__ahoy_go_head != NULL) {
            task = __ahoy_go_head;
            __ahoy_go_head = task->next;
            if (__ahoy_go_head == NULL) __ahoy_go_tail = NULL;
            ahoy_go_mutex_unlock(&__ahoy_go_mutex);
            ahoy_go_run(task);
            continue;
        }
        ahoy_go_cond_wait(&__ahoy_go_work, &__ahoy_go_mutex);
        ahoy_go_mutex_unlock(&__ahoy_go_mutex);
    }
    if (g->failed) ahoy_go_report_group_failure(g);
    // Every group task is done on this path. Codegen has just emitted the
    // matching handle=NULL assignments (conditionally, on this path), so no
    // later dependency can dereference these records.
    ahoy_go_free_group_tasks(g);
}

/* Bounded join: ahoy_wait(ms). Waits at most ms for the current group, then
 * reports exactly which tasks are still running and aborts. There is no
 * "timed out, keep going" result on purpose: after a timeout the group's
 * writes are still in flight, so reading any of its outputs would race. */
void ahoy_go_wait_current(long long ms, const char* file, int line) {
    struct AhoyGoGroup* g = ahoy_go_tls_get();
    double deadline;
    if (g == NULL) return;
    if (ms < 0) {
        ahoy_go_join_group(g);
        return;
    }
    deadline = ahoy_go_now_ms() + (double)ms;
    for (;;) {
        AhoyGoTask* task = NULL;
        double remaining;
        ahoy_go_mutex_lock(&__ahoy_go_mutex);
        if (g->count <= 0) {
            ahoy_go_mutex_unlock(&__ahoy_go_mutex);
            break;
        }
        remaining = deadline - ahoy_go_now_ms();
        if (remaining <= 0.0) {
            AhoyGoTaskSnap snap[AHOY_GO_SNAP_MAX];
            int ns = 0;
            int outstanding = (int)g->count;
            int i;
            ahoy_go_cancel_group(g);
            for (task = g->all_tasks; task != NULL && ns < AHOY_GO_SNAP_MAX; task = task->all_next) {
                if (task->done) continue;
                snap[ns].name = task->name;
                snap[ns].file = task->spawn_file;
                snap[ns].line = task->spawn_line;
                snap[ns].state = task->state;
                ns++;
            }
            ahoy_go_mutex_unlock(&__ahoy_go_mutex);
            fprintf(stderr, "\nFATAL: task group timed out after %ld ms", (long)ms);
            if (file != NULL) fprintf(stderr, " (ahoy_wait at %s:%d)", ahoy_go_base_name(file), line);
            fprintf(stderr, "\n  %d task(s) still outstanding; group cancelled\n", outstanding);
            for (i = 0; i < ns; i++) {
                fprintf(stderr, "    %-7s '%s' (spawned at %s:%d)\n",
                        snap[i].state == 1 ? "running" : "queued",
                        snap[i].name != NULL ? snap[i].name : "?",
                        ahoy_go_base_name(snap[i].file), snap[i].line);
            }
            fflush(stderr);
            exit(1);
        }
        // No helping here: running a queued task could take arbitrarily
        // longer than the deadline (a 5 s task would defeat a 50 ms bound).
        // Workers drain the queue; an unbounded join still helps, which is
        // what keeps nested joins deadlock-free.
        ahoy_go_cond_timedwait(&__ahoy_go_work, &__ahoy_go_mutex, remaining);
        ahoy_go_mutex_unlock(&__ahoy_go_mutex);
    }
    if (g->failed) ahoy_go_report_group_failure(g);
    ahoy_go_free_group_tasks(g);
}

/* Cancel the current group and drain its queued tasks, so a later join can
 * still complete. Running tasks finish normally. Not reachable from Ahoy yet;
 * this is the entry point a future recoverable-failure policy uses. */
void ahoy_go_cancel_current(void) {
    struct AhoyGoGroup* g = ahoy_go_tls_get();
    AhoyGoTask* t;
    if (g == NULL) return;
    ahoy_go_mutex_lock(&__ahoy_go_mutex);
    if (!g->cancelled) {
        ahoy_go_cancel_group(g);
        for (t = g->all_tasks; t != NULL; t = t->all_next) {
            if (!t->done && t->state == 0) ahoy_go_complete_locked(t);
        }
    }
    ahoy_go_mutex_unlock(&__ahoy_go_mutex);
}

int ahoy_go_task_count(void) {
    struct AhoyGoGroup* g;
    int n;
    if (!__ahoy_go_started) return 0;
    g = ahoy_go_tls_get();
    if (g == NULL) return 0;
    ahoy_go_mutex_lock(&__ahoy_go_mutex);
    n = (int)g->count;
    ahoy_go_mutex_unlock(&__ahoy_go_mutex);
    return n;
}

static void ahoy_go_report_append(char** buf, size_t* cap, size_t* used, const char* text) {
    size_t n = strlen(text);
    if (*used + n + 1 > *cap) {
        size_t ncap = *cap * 2;
        char* nb;
        while (ncap < *used + n + 1) ncap *= 2;
        nb = (char*)realloc(*buf, ncap);
        if (nb == NULL) return;
        *buf = nb;
        *cap = ncap;
    }
    memcpy(*buf + *used, text, n);
    *used += n;
    (*buf)[*used] = '\0';
}

/* ahoy_tasks(): a human-readable snapshot of the current group. Used for
 * debugging long-running task groups (the Erlang process_info analogue). */
char* ahoy_go_tasks_report(void) {
    struct AhoyGoGroup* g;
    AhoyGoTask* t;
    char* out;
    size_t cap = 256;
    size_t used = 0;
    char line[384];
    out = (char*)malloc(cap);
    if (out == NULL) return NULL;
    out[0] = '\0';
    if (!__ahoy_go_started) {
        snprintf(out, cap, "group: no tasks\n");
        return out;
    }
    g = ahoy_go_tls_get();
    if (g == NULL) {
        snprintf(out, cap, "group: no tasks\n");
        return out;
    }
    ahoy_go_mutex_lock(&__ahoy_go_mutex);
    snprintf(line, sizeof(line), "group: %ld outstanding, failed=%d cancelled=%d\n",
             g->count, g->failed, g->cancelled);
    ahoy_go_report_append(&out, &cap, &used, line);
    for (t = g->all_tasks; t != NULL; t = t->all_next) {
        if (t->done) continue;
        snprintf(line, sizeof(line), "  %-7s '%s' (spawned at %s:%d)\n",
                 t->state == 1 ? "running" : "queued",
                 t->name != NULL ? t->name : "?",
                 ahoy_go_base_name(t->spawn_file), t->spawn_line);
        ahoy_go_report_append(&out, &cap, &used, line);
    }
    ahoy_go_mutex_unlock(&__ahoy_go_mutex);
    // No trailing newline: print(t) should add exactly one.
    if (used > 0 && out[used - 1] == '\n') out[used - 1] = '\0';
    return out;
}

void ahoy_go_join_current(void) {
    ahoy_go_join_group(ahoy_go_tls_get());
}

/* Wait for specific task handles, helping the queue while blocked. This is
 * the per-root auto-join the checker uses for parent reads: independent
 * tasks the parent did not touch keep running. Handles point at records kept
 * alive until the group leaves; NULL/stale entries (a spawn in a non-taken
 * branch) are skipped. */
void ahoy_go_wait_handles(void** handles, int n) {
    int i;
    // A thread running inside a task may be the pool's last worker (a nested
    // spawn), so it must run queued work instead of sleeping or it could
    // deadlock. The main thread never helps here: workers drain the queue,
    // and running an unrelated long task would delay the very value this
    // wait was asked for (that is the difference between a per-value wait and
    // a full join).
    int may_help = ahoy_go_cur_task_get() != NULL;
    for (i = 0; i < n; i++) {
        AhoyGoTask* task = (AhoyGoTask*)handles[i];
        if (task == NULL) continue;
        for (;;) {
            AhoyGoTask* next;
            ahoy_go_mutex_lock(&__ahoy_go_mutex);
            if (task->done) {
                ahoy_go_mutex_unlock(&__ahoy_go_mutex);
                break;
            }
            if (may_help && __ahoy_go_head != NULL) {
                next = __ahoy_go_head;
                __ahoy_go_head = next->next;
                if (__ahoy_go_head == NULL) __ahoy_go_tail = NULL;
                ahoy_go_mutex_unlock(&__ahoy_go_mutex);
                ahoy_go_run(next);
                continue;
            }
            ahoy_go_cond_wait(&__ahoy_go_work, &__ahoy_go_mutex);
            ahoy_go_mutex_unlock(&__ahoy_go_mutex);
        }
    }
}

void ahoy_go_leave(void) {
    struct AhoyGoGroup* g = ahoy_go_tls_get();
    struct AhoyGoGroup* parent;
    if (g == NULL) return;
    parent = g->parent;
    ahoy_go_join_group(g);
    ahoy_go_free_group_tasks(g);
    ahoy_go_tls_set(parent);
}

/* Submit a task, optionally waiting for earlier producer tasks. This is the
 * internal hand-off channel behind read-after-write spawns: the dependent is
 * counted in the group immediately, but is only queued when every producer
 * has finished. No user channel syntax is involved. */
void* ahoy_go_submit_deps(AhoyGoFn fn, void* env, void** deps, int ndeps,
                          const char* name, const char* file, int line) {
    AhoyGoTask* task;
    struct AhoyGoGroup* group;
    int i;
    if (!__ahoy_go_started) ahoy_go_init();
    group = ahoy_go_tls_get();
    if (group == NULL) {
        // No active function group: run now. This should be unreachable in
        // generated code (every spawning function has a prologue), but it
        // turns a codegen bug into correct sequential behavior instead of a
        // detached task with no owner.
        fn(env);
        return NULL;
    }
    task = (AhoyGoTask*)calloc(1, sizeof(AhoyGoTask));
    if (task == NULL) {
        fprintf(stderr, "ahoy: out of memory submitting task\n");
        abort();
    }
    task->fn = fn;
    task->env = env;
    task->group = group;
    task->name = name;
    task->spawn_file = file;
    task->spawn_line = line;
    ahoy_go_mutex_lock(&__ahoy_go_mutex);
    task->all_next = group->all_tasks;
    group->all_tasks = task;
    if (group->cancelled) {
        // The group is already failing/timed out; record the task so later
        // waits skip it, but never start it.
        task->done = 1;
        task->state = 2;
        ahoy_go_mutex_unlock(&__ahoy_go_mutex);
        return task;
    }
    group->count++;
    if (ndeps > 0) {
        task->deps = (AhoyGoTask**)calloc((size_t)ndeps, sizeof(AhoyGoTask*));
        task->ndeps = ndeps;
    }
    for (i = 0; i < ndeps; i++) {
        AhoyGoTask* producer = (AhoyGoTask*)deps[i];
        if (producer == NULL || producer->done) continue;
        task->deps[task->deps_left++] = producer;
    }
    if (task->deps_left == 0) {
        ahoy_go_enqueue_locked(task);
        ahoy_go_cond_signal(&__ahoy_go_work);
    }
    ahoy_go_mutex_unlock(&__ahoy_go_mutex);
    return task;
}

void* ahoy_go_submit(AhoyGoFn fn, void* env, const char* name, const char* file, int line) {
    return ahoy_go_submit_deps(fn, env, NULL, 0, name, file, line);
}

void ahoy_go_shutdown(void) {
    int i;
    if (!__ahoy_go_started) return;
    ahoy_go_mutex_lock(&__ahoy_go_mutex);
    __ahoy_go_stop = 1;
    ahoy_go_cond_broadcast(&__ahoy_go_work);
    ahoy_go_mutex_unlock(&__ahoy_go_mutex);
    for (i = 0; i < __ahoy_go_workers; i++) {
#if defined(_WIN32)
        WaitForSingleObject(__ahoy_go_threads[i], INFINITE);
        CloseHandle(__ahoy_go_threads[i]);
#else
        pthread_join(__ahoy_go_threads[i], NULL);
#endif
    }
    free(__ahoy_go_threads);
    __ahoy_go_threads = NULL;
    ahoy_go_cond_destroy(&__ahoy_go_work);
    ahoy_go_mutex_destroy(&__ahoy_go_mutex);
#if defined(_WIN32)
    if (__ahoy_go_tls != TLS_OUT_OF_INDEXES) {
        TlsFree(__ahoy_go_tls);
        __ahoy_go_tls = TLS_OUT_OF_INDEXES;
    }
    if (__ahoy_go_cur_tls != TLS_OUT_OF_INDEXES) {
        TlsFree(__ahoy_go_cur_tls);
        __ahoy_go_cur_tls = TLS_OUT_OF_INDEXES;
    }
#else
    if (__ahoy_go_tls_ready) {
        pthread_key_delete(__ahoy_go_tls);
        __ahoy_go_tls_ready = 0;
    }
    if (__ahoy_go_cur_tls_ready) {
        pthread_key_delete(__ahoy_go_cur_tls);
        __ahoy_go_cur_tls_ready = 0;
    }
#endif
    __ahoy_go_started = 0;
    __ahoy_go_stop = 0;
}
`
}
