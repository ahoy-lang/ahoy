package main

// -from-c: convert a C header (.h) — and, in the Phase 2 follow-up, a C
// source file (.c) — into .ahoy source. This file implements header mode
// (doc/decls) on top of ahoy.ParseCHeader; see docs/C_TO_AHOY_CONVERTER_PLAN.md.
//
// The arena rule (plan §7) is structural: the converter emits plain Ahoy
// spellings and codegen's AllocationClass machinery assigns owners. Header
// mode converts declarations only — functions are documented, never stubbed,
// because an empty Ahoy function body would shadow the C library symbol.
// -from-c-arena is accepted and reported today; its owned/frame rewrites
// apply to Phase 2 body conversion.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"ahoy"
)

type cConvertOptions struct {
	Input      string
	Out        string // "", a path, or "-" for stdout
	Mode       string // auto | doc | decls | full
	Arena      string // preserve | owned | frame
	ReportPath string
	Strict     bool
	NoFormat   bool
	IncDirs    []string
	Defines    []string
	Target     string // linux|macos (LP64 long) | windows (LLP64 long) | web
}

// fromCLong64 selects the C `long` width for type mapping (LP64 vs LLP64).
// Set from -from-c-target at conversion start; conversions are sequential
// in one process, so a package var is safe here (tests reset it).
var fromCLong64 = true

type cSkipEntry struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	File   string `json:"file,omitempty"`
	Line   int    `json:"line,omitempty"`
	Reason string `json:"reason"`
}

type cConvertReport struct {
	Input             string       `json:"input"`
	Mode              string       `json:"mode"`
	Arena             string       `json:"arena"`
	Functions         int          `json:"functions"`
	Structs           int          `json:"structs"`
	Enums             int          `json:"enums"`
	Defines           int          `json:"defines"`
	Typedefs          int          `json:"typedefs"`
	FuncPtrTypedefs   int          `json:"funcPtrTypedefs"`
	OwnDeclarations   int          `json:"ownDeclarations"`
	IncludedFiles     []string     `json:"includedFiles,omitempty"`
	IncludedDeclNames int          `json:"includedDeclNames"`
	Skipped           []cSkipEntry `json:"skipped,omitempty"`
	Warnings          []string     `json:"warnings,omitempty"`
}

// runFromC executes one conversion and returns the process exit code.
// All human diagnostics go to stderr so `-from-c-out -` keeps stdout pure.
func runFromC(opts cConvertOptions) int {
	mode := opts.Mode
	ext := strings.ToLower(filepath.Ext(opts.Input))
	if mode == "auto" {
		if ext == ".c" {
			mode = "full"
		} else {
			mode = "doc"
		}
	}
	if mode != "doc" && mode != "decls" && mode != "full" && mode != "foreign" && mode != "treesitter" {
		fmt.Fprintf(os.Stderr, "Error: -from-c-mode must be auto, doc, decls, foreign, treesitter or full (got %q)\n", opts.Mode)
		return 1
	}
	switch opts.Arena {
	case "preserve", "owned", "frame", "scene":
	default:
		fmt.Fprintf(os.Stderr, "Error: -from-c-arena must be preserve, owned, frame or scene (got %q)\n", opts.Arena)
		return 1
	}
	switch opts.Target {
	case "", "linux", "macos", "web":
		fromCLong64 = true
	case "windows":
		fromCLong64 = false
	default:
		fmt.Fprintf(os.Stderr, "Error: -from-c-target must be linux, macos, windows or web (got %q)\n", opts.Target)
		return 1
	}

	if fi, err := os.Stat(opts.Input); err == nil && fi.IsDir() {
		return runFromCDir(opts)
	}
	if _, err := os.Stat(opts.Input); err != nil {
		fmt.Fprintf(os.Stderr, "Error: -from-c input %q: %v\n", opts.Input, err)
		return 1
	}

	info, err := ahoy.ParseCHeader(opts.Input)
	if err != nil || info == nil {
		fmt.Fprintf(os.Stderr, "Error: parsing %s: %v\n", opts.Input, err)
		return 1
	}

	effectiveMode := mode
	if effectiveMode == "treesitter" {
		text, report, err := convertTreesitterText(opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: -from-c treesitter conversion of %s: %v\n", opts.Input, err)
			return 1
		}
		return finishFromC(opts, text, report, "treesitter")
	}
	if effectiveMode == "full" {
		text, report, err := convertFullText(opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: -from-c full conversion of %s: %v\n", opts.Input, err)
			return 1
		}
		return finishFromC(opts, text, report, "full")
	}
	if opts.Arena != "preserve" && effectiveMode != "full" {
		fmt.Fprintf(os.Stderr, "Note: -from-c-arena=%s applies to .c body conversion; header mode (%s) has no allocations to convert\n", opts.Arena, effectiveMode)
	}
	if len(opts.IncDirs) > 0 {
		fmt.Fprintf(os.Stderr, "Note: -I paths recorded for the conversion report; header-mode include following uses system paths (clang body mode will pass -I through)\n")
	}

	text, report := convertHeaderText(info, opts.Input, effectiveMode, opts.Arena)
	return finishFromC(opts, text, report, effectiveMode)
}

// finishFromC runs the shared tail: format, self-lint, write output and
// report, summary, strict-mode verdict. Returns the process exit code.
func finishFromC(opts cConvertOptions, text string, report *cConvertReport, effectiveMode string) int {
	if !opts.NoFormat {
		text = ahoy.FormatSourceWithOptions(text, ahoy.DefaultFormatOptions())
	}

	outPath := opts.Out
	toStdout := outPath == "-"
	if outPath == "" {
		base := strings.TrimSuffix(opts.Input, filepath.Ext(opts.Input))
		outPath = base + ".ahoy"
	}

	// Self-check: the emitted file must tokenize and lint without errors.
	lintOut := outPath
	if toStdout {
		lintOut = opts.Input + ".ahoy"
	}
	_, diags := ahoy.ParseLintWithPath(ahoy.Tokenize(text), lintOut)
	lintErrors := 0
	for _, d := range diags {
		if !d.IsWarning() {
			lintErrors++
			report.Warnings = append(report.Warnings, fmt.Sprintf("converted output lint error: %s (line %d)", d.Message, d.Line))
		}
	}

	if toStdout {
		fmt.Fprint(os.Stdout, text)
		if !strings.HasSuffix(text, "\n") {
			fmt.Fprintln(os.Stdout)
		}
	} else {
		if dir := filepath.Dir(outPath); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0755); err != nil {
				fmt.Fprintf(os.Stderr, "Error: creating output directory: %v\n", err)
				return 1
			}
		}
		if err := os.WriteFile(outPath, []byte(text), 0644); err != nil {
			fmt.Fprintf(os.Stderr, "Error: writing %s: %v\n", outPath, err)
			return 1
		}
	}

	if opts.ReportPath != "" {
		data, err := json.MarshalIndent(report, "", "  ")
		if err == nil {
			err = os.WriteFile(opts.ReportPath, append(data, '\n'), 0644)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: writing report %s: %v\n", opts.ReportPath, err)
			return 1
		}
	}

	summary := os.Stdout
	if toStdout {
		summary = os.Stderr
	}
	if lintErrors > 0 {
		fmt.Fprintf(summary, "Converted %s -> %s: %d functions, %d structs, %d enums documented (%s mode)\n",
			opts.Input, outPath, report.Functions, report.Structs, report.Enums, effectiveMode)
		fmt.Fprintf(summary, "Warning: converted output has %d lint error(s); see warnings above/report\n", lintErrors)
	} else {
		fmt.Fprintf(summary, "✓ Converted %s -> %s: %d functions, %d structs, %d enums, %d constants (%s mode, arena=%s)\n",
			opts.Input, outPath, report.Functions, report.Structs, report.Enums, report.Defines, effectiveMode, opts.Arena)
	}
	if len(report.Skipped) > 0 {
		fmt.Fprintf(summary, "  %d declaration(s) skipped/TODO — pass -from-c-report for details\n", len(report.Skipped))
	}
	if opts.Strict && len(report.Skipped) > 0 {
		fmt.Fprintf(os.Stderr, "Error: -from-c-strict: %d unsupported declaration(s); first: %s %s (%s)\n",
			len(report.Skipped), report.Skipped[0].Kind, report.Skipped[0].Name, report.Skipped[0].Reason)
		return 1
	}
	if lintErrors > 0 && opts.Strict {
		return 1
	}
	return 0
}

// convertHeaderText renders a CHeaderInfo as .ahoy text. Declarations whose
// File is the input itself are "own"; everything pulled in via #include is
// summarised by name so the output stays reviewable (raylib.h alone would
// otherwise bury glue.h).
func convertHeaderText(info *ahoy.CHeaderInfo, input, mode, arena string) (string, *cConvertReport) {
	report := &cConvertReport{Input: input, Mode: mode, Arena: arena}
	absInput, _ := filepath.Abs(input)
	isOwn := func(file string) bool {
		if file == "" {
			return true // aliases carry no file; treat as own (see parseTypedefAlias)
		}
		abs, err := filepath.Abs(file)
		return err == nil && abs == absInput
	}
	base := filepath.Base(input)

	var b strings.Builder
	b.WriteString("? GENERATED from " + base + " by `ahoy -from-c` — do not edit; regenerate.\n")
	b.WriteString("? Functions are documentation only: call them via import \"" + base + "\".\n")
	if mode == "decls" {
		b.WriteString("? Decls mode: types/constants below are real Ahoy declarations mirroring the C ones.\n")
		b.WriteString("? WARNING: do not also import \"" + base + "\" for the same types — the checker\n")
		b.WriteString("? rejects a struct redeclared over an imported C struct. Pick one source.\n")
	}
	if mode == "foreign" {
		b.WriteString("? Foreign mode: functions below are `extern` declarations (prototypes only).\n")
		b.WriteString("? Link the C library/object yourself; do NOT also import \"" + base + "\" for\n")
		b.WriteString("? the same types (struct redeclare is a checker error). Pick one source.\n")
	}
	b.WriteString("? Arena mode recorded at conversion: " + arena + " (header mode converts declarations only).\n\n")

	ownFuncs := []*ahoy.CFunction{}
	includedFuncs := map[string][]string{} // file -> names
	for _, f := range info.Functions {
		if f == nil {
			continue
		}
		report.Functions++
		if isOwn(f.File) {
			ownFuncs = append(ownFuncs, f)
		} else {
			includedFuncs[f.File] = append(includedFuncs[f.File], f.Name)
		}
	}
	sort.Slice(ownFuncs, func(i, j int) bool {
		if ownFuncs[i].Line != ownFuncs[j].Line {
			return ownFuncs[i].Line < ownFuncs[j].Line
		}
		return ownFuncs[i].Name < ownFuncs[j].Name
	})
	report.OwnDeclarations += len(ownFuncs)

	// --- constants ---
	var ownDefines []*ahoy.CDefine
	for _, d := range info.Defines {
		if d == nil {
			continue
		}
		report.Defines++
		if isOwn(d.File) {
			ownDefines = append(ownDefines, d)
		}
	}
	sort.Slice(ownDefines, func(i, j int) bool { return ownDefines[i].Line < ownDefines[j].Line })
	if len(ownDefines) > 0 {
		b.WriteString("? --- constants (from " + base + ") ---\n")
		for _, d := range ownDefines {
			report.OwnDeclarations++
			b.WriteString(convertDefine(d, mode == "decls" || mode == "foreign", report))
		}
		b.WriteString("\n")
	}

	// --- enums ---
	var ownEnums []*ahoy.CEnum
	for _, e := range info.Enums {
		if e == nil || e.Name == "" {
			continue
		}
		report.Enums++
		if isOwn(e.File) {
			ownEnums = append(ownEnums, e)
		}
	}
	sort.Slice(ownEnums, func(i, j int) bool {
		if ownEnums[i].Line != ownEnums[j].Line {
			return ownEnums[i].Line < ownEnums[j].Line
		}
		return ownEnums[i].Name < ownEnums[j].Name
	})
	if len(ownEnums) > 0 {
		b.WriteString("? --- enums (from " + base + ") ---\n")
		for _, e := range ownEnums {
			report.OwnDeclarations++
			b.WriteString(convertEnum(e, mode == "decls" || mode == "foreign", report))
		}
		b.WriteString("\n")
	}

	// --- structs ---
	var ownStructs []*ahoy.CStruct
	for _, s := range info.Structs {
		if s == nil || s.Name == "" || len(s.Fields) == 0 {
			// Empty entries are typedef-alias placeholders (scalar aliases
			// also register here); the alias section below covers them.
			continue
		}
		report.Structs++
		if isOwn(s.File) {
			ownStructs = append(ownStructs, s)
		}
	}
	sort.Slice(ownStructs, func(i, j int) bool {
		if ownStructs[i].Line != ownStructs[j].Line {
			return ownStructs[i].Line < ownStructs[j].Line
		}
		return ownStructs[i].Name < ownStructs[j].Name
	})
	if len(ownStructs) > 0 {
		b.WriteString("? --- structs (from " + base + ") ---\n")
		for _, s := range ownStructs {
			report.OwnDeclarations++
			b.WriteString(convertStruct(s, mode == "decls" || mode == "foreign", report))
		}
		b.WriteString("\n")
	}

	// --- typedef aliases ---
	var ownAliases []*ahoy.CTypedef
	for name, td := range info.Typedefs {
		if td == nil {
			continue
		}
		// The header parser registers a struct typedef alias for every
		// typedef'd struct (Tag → Alias); those are covered by the struct
		// section, so only scalar aliases are emitted here.
		if _, isStruct := info.Structs[td.BaseType]; isStruct {
			if st := info.Structs[td.BaseType]; st != nil && len(st.Fields) > 0 {
				continue
			}
		}
		report.Typedefs++
		if !isOwn(td.File) {
			continue
		}
		ownAliases = append(ownAliases, td)
		_ = name
	}
	sort.Slice(ownAliases, func(i, j int) bool { return ownAliases[i].AliasName < ownAliases[j].AliasName })
	if len(ownAliases) > 0 {
		b.WriteString("? --- type aliases (from " + base + ") ---\n")
		for _, td := range ownAliases {
			report.OwnDeclarations++
			mapped := strings.ReplaceAll(mapCTypeToAhoy(td.BaseType), " *", "*")
			if mode == "decls" || mode == "foreign" {
				b.WriteString(fmt.Sprintf("alias %s: %s\n", td.AliasName, mapped))
			} else {
				b.WriteString(fmt.Sprintf("? alias %s: %s\n", td.AliasName, mapped))
			}
		}
		b.WriteString("\n")
	}

	// --- callback typedefs (documentation in both modes) ---
	var ownCallbacks []*ahoy.CFuncPtrTypedef
	for _, td := range info.FuncPtrTypedefs {
		if td == nil {
			continue
		}
		report.FuncPtrTypedefs++
		if isOwn(td.File) {
			ownCallbacks = append(ownCallbacks, td)
		}
	}
	sort.Slice(ownCallbacks, func(i, j int) bool { return ownCallbacks[i].Name < ownCallbacks[j].Name })
	if len(ownCallbacks) > 0 {
		b.WriteString("? --- callback typedefs (from " + base + ") ---\n")
		for _, td := range ownCallbacks {
			report.OwnDeclarations++
			b.WriteString(fmt.Sprintf("? callback %s |%s| %s\n", td.Name, cParamsSignature(td.Parameters), retSuffix(mapCTypeToAhoy(td.ReturnType))))
		}
		b.WriteString("\n")
	}

	// --- functions (documentation in both modes, per plan §5.2) ---
	if len(ownFuncs) > 0 {
		b.WriteString("? --- functions (from " + base + "; call via import \"" + base + "\") ---\n")
		for _, f := range ownFuncs {
			// Compiler-macro artifacts (`__declspec(dllimport)`,
			// `__attribute__((visibility(...)))` parsed as functions)
			// must not become extern declarations: one garbage line
			// can swallow the rest of the file. Skip __-prefixed and
			// non-identifier names in foreign mode.
			if mode == "foreign" && !f.Variadic && !strings.HasPrefix(f.Name, "__") && cIdentRe.MatchString(f.Name) {
				b.WriteString("@ " + f.Name + " |" + cParamsSignature(f.Parameters) + "|" + retSuffix(mapCTypeToAhoy(f.ReturnType)) + " extern\n")
				b.WriteString(fmt.Sprintf("? from %s:%d\n", filepath.Base(f.File), f.Line))
				continue
			}
			b.WriteString("? @ " + f.Name + " |" + cParamsSignature(f.Parameters) + "|" + retSuffix(mapCTypeToAhoy(f.ReturnType)))
			if f.Variadic {
				b.WriteString(", ...")
				report.Skipped = append(report.Skipped, cSkipEntry{Kind: "variadic-function", Name: f.Name, File: f.File, Line: f.Line, Reason: "C varargs have no Ahoy callable form; documented only"})
			}
			b.WriteString("\n")
			b.WriteString(fmt.Sprintf("? from %s:%d\n", filepath.Base(f.File), f.Line))
		}
		b.WriteString("\n")
	}

	// --- included declarations, names only ---
	if len(includedFuncs) > 0 {
		files := make([]string, 0, len(includedFuncs))
		for f := range includedFuncs {
			files = append(files, f)
		}
		sort.Strings(files)
		b.WriteString("? --- declarations reached via #include (import those headers directly) ---\n")
		for _, f := range files {
			names := includedFuncs[f]
			sort.Strings(names)
			report.IncludedFiles = append(report.IncludedFiles, f)
			report.IncludedDeclNames += len(names)
			b.WriteString(fmt.Sprintf("? from %s (%d declarations)\n", f, len(names)))
			for _, n := range names {
				b.WriteString("?   " + n + "\n")
			}
		}
		b.WriteString("\n")
	}

	return b.String(), report
}

func retSuffix(mappedRet string) string {
	if mappedRet == "" || mappedRet == "void" {
		return ""
	}
	return " " + mappedRet
}

// cParamsSignature renders `name: Type, …` for doc comments. Unnamed C
// parameters become arg0, arg1, … (position-stable, never invented names
// that could collide with real ones in the same list).
func cParamsSignature(params []ahoy.CParameter) string {
	parts := make([]string, 0, len(params))
	used := map[string]bool{}
	for _, p := range params {
		used[p.Name] = true
	}
	for i, p := range params {
		name := p.Name
		if idx := strings.Index(name, "["); idx > 0 {
			name = name[:idx]
		}
		name = strings.TrimLeft(name, "*")
		if name == "" {
			name = fmt.Sprintf("arg%d", i)
			for used[name] {
				name += "_"
			}
		}
		parts = append(parts, name+": "+mapCTypeToAhoy(p.Type))
	}
	return strings.Join(parts, ", ")
}

var cConstNameRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

func convertDefine(d *ahoy.CDefine, real bool, report *cConvertReport) string {
	value := strings.TrimSpace(d.Value)
	for len(value) >= 2 && value[0] == '(' && value[len(value)-1] == ')' {
		value = strings.TrimSpace(value[1 : len(value)-1])
	}
	skip := func(reason string) string {
		report.Skipped = append(report.Skipped, cSkipEntry{Kind: "define", Name: d.Name, File: d.File, Line: d.Line, Reason: reason})
		return fmt.Sprintf("? TODO define %s = %s  (%s)\n", d.Name, d.Value, reason)
	}
	if strings.Contains(d.Value, "CLITERAL") || strings.Contains(d.Value, "{") {
		return skip("compound literal has no direct Ahoy constant form")
	}
	if !cConstNameRe.MatchString(d.Name) {
		return skip("name is not SCREAMING_SNAKE_CASE (Ahoy constant rule)")
	}
	// Classify the literal.
	num := strings.TrimRight(value, "uUlL")
	if _, err := strconv.ParseInt(num, 0, 64); err == nil {
		if real {
			return fmt.Sprintf("%s::int= %s\n", d.Name, value)
		}
		return fmt.Sprintf("? %s::int= %s\n", d.Name, value)
	}
	if _, err := strconv.ParseFloat(num, 64); err == nil && strings.ContainsAny(num, ".eE") {
		if real {
			return fmt.Sprintf("%s::float= %s\n", d.Name, value)
		}
		return fmt.Sprintf("? %s::float= %s\n", d.Name, value)
	}
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		if real {
			return fmt.Sprintf("%s::string= %s\n", d.Name, value)
		}
		return fmt.Sprintf("? %s::string= %s\n", d.Name, value)
	}
	return skip("not a simple literal")
}

func convertEnum(e *ahoy.CEnum, real bool, report *cConvertReport) string {
	// Order by value-line (parser records them), then name.
	type member struct {
		name string
		line int
	}
	members := make([]member, 0, len(e.ValueLines))
	for name, line := range e.ValueLines {
		members = append(members, member{name, line})
	}
	for name := range e.Values {
		if _, seen := e.ValueLines[name]; !seen {
			members = append(members, member{name, 0})
		}
	}
	sort.Slice(members, func(i, j int) bool {
		if members[i].line != members[j].line {
			return members[i].line < members[j].line
		}
		return members[i].name < members[j].name
	})
	// An enum named with an Ahoy type keyword (`enum bool`) cannot be
	// declared; document it instead.
	if real {
		switch e.Name {
		case "bool", "int", "float", "f32", "f64", "string", "char",
			"i8", "u8", "i16", "u16", "i32", "u32", "i64", "u64",
			"size_t", "ssize_t", "intptr_t", "uintptr_t", "ptrdiff_t",
			"void", "any", "generic", "error":
			report.Skipped = append(report.Skipped, cSkipEntry{Kind: "enum-name", Name: e.Name, File: e.File, Line: e.Line, Reason: "enum name is an Ahoy type keyword; documented only"})
			real = false
		}
	}
	var b strings.Builder
	if real {
		b.WriteString(fmt.Sprintf("enum %s:\n", e.Name))
	} else {
		b.WriteString(fmt.Sprintf("? enum %s:\n", e.Name))
	}
	prefix := ""
	if !real {
		prefix = "? "
	}
	for i, m := range members {
		line := prefix + "\t" + m.name + "\n"
		if v, ok := e.Values[m.name]; ok && v != i {
			line = prefix + "\t" + strconv.Itoa(v) + " " + m.name + "\n"
		} else if !ok {
			report.Skipped = append(report.Skipped, cSkipEntry{Kind: "enum-value", Name: e.Name + "." + m.name, File: e.File, Line: m.line, Reason: "constant expression could not be folded; sequential value assumed"})
		}
		b.WriteString(line)
	}
	if real {
		b.WriteString("$\n")
	}
	return b.String()
}

func convertStruct(s *ahoy.CStruct, real bool, report *cConvertReport) string {
	var b strings.Builder
	if real {
		b.WriteString(fmt.Sprintf("struct %s:\n", s.Name))
	} else {
		b.WriteString(fmt.Sprintf("? struct %s:\n", s.Name))
	}
	prefix := ""
	if !real {
		prefix = "? "
	}
	for _, f := range s.Fields {
		mapped := mapCTypeToAhoy(f.Type)
		if strings.HasPrefix(mapped, "array[") {
			report.Skipped = append(report.Skipped, cSkipEntry{Kind: "struct-field", Name: s.Name + "." + f.Name, File: s.File, Line: s.Line, Reason: "fixed-size C array field has no layout-compatible Ahoy field yet"})
			b.WriteString(prefix + "\t? TODO field " + f.Name + ": " + f.Type + " (fixed-size C array)\n")
			continue
		}
		if real {
			b.WriteString(fmt.Sprintf("\t%s: %s = %s\n", ahoyFieldIdent(f.Name), mapped, ahoyZeroLiteral(mapped)))
		} else {
			b.WriteString(fmt.Sprintf("%s\t%s: %s\n", prefix, ahoyFieldIdent(f.Name), mapped))
		}
	}
	if real {
		b.WriteString("$\n")
	}
	return b.String()
}

// ahoyZeroLiteral is the zero default for a decls-mode struct field. C
// structs are zero-initialized by convention; Ahoy fields without a
// default are required at construction — for mirrored C types the C
// semantics (zero) is the faithful choice.
func ahoyZeroLiteral(mapped string) string {
	switch {
	case mapped == "string":
		return `""`
	case mapped == "bool":
		return "false"
	case mapped == "float" || mapped == "f32":
		return "0.0"
	case strings.HasSuffix(mapped, "*"):
		return "null"
	default:
		return "0"
	}
}

// mapCTypeToAhoy is the inverse of codegen's mapType for source emission
// (docs/C_TO_AHOY_CONVERTER_PLAN.md §8). Unknown names pass through
// verbatim (typedefs, imported struct names) with pointer stars re-attached.
var qualifierWordRe = regexp.MustCompile(`\b(__restrict__|__restrict|restrict|__const__|__volatile__)\b`)

var unnamedRecordRe = regexp.MustCompile(`\(unnamed(?: struct| union)? at [^)]*\)`)
var nestedUnnamedRe = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*::intptr_t`)

var cIdentRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var funcPtrTypeRe = regexp.MustCompile(`^(.*)\(\*([^\)]*)\)\s*\((.*)\)$`)

// mapFuncPtrType maps a C function-pointer type spelling
// (`size_t (*)(void *, unsigned char *, size_t)`) to the Ahoy function
// type (`fn|intptr_t,u8*,size_t|->size_t`). Arrays of function
// pointers and unparseable shapes report false.
var bareProtoTypeRe = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_ ]*?)\s*\((.*)\)$`)

// mapBareProtoType maps a bare function-prototype spelling (the type of
// a function typedef: `void (void *, void *, int)`) to the Ahoy fn type.
// mapFuncPtrType cannot see these: they carry no `(*)` declarator.
func mapBareProtoType(t string) (string, bool) {
	m := bareProtoTypeRe.FindStringSubmatch(strings.TrimSpace(t))
	if m == nil {
		return "", false
	}
	retStr := strings.TrimSpace(m[1])
	if retStr == "" || strings.ContainsAny(retStr, "[]") || strings.Contains(retStr, "unnamed") {
		return "", false
	}
	ret := mapCTypeToAhoy(retStr)
	paramsStr := strings.TrimSpace(m[2])
	var params []string
	if paramsStr != "" && paramsStr != "void" {
		for _, prm := range splitTypeList(paramsStr) {
			// `unsigned short (*)` (pointer-to-array declarator) leaves
			// a bare `*` as the capture — not a prototype. Reject so the
			// caller degrades it to the opaque slot instead of fn|int*|.
			// Same for a bare `&` (reference-to-array declarator like
			// `unsigned int (&)[1024][3]`, spatialorder histograms).
			if strings.HasPrefix(strings.TrimSpace(prm), "*") || strings.HasPrefix(strings.TrimSpace(prm), "&") {
				return "", false
			}
			if pm := mapCTypeToAhoy(prm); strings.Contains(pm, "(") {
				return "", false
			} else {
				params = append(params, pm)
			}
		}
	}
	return "fn|" + strings.Join(params, ",") + "|->" + ret, true
}

func mapFuncPtrType(t string) (string, bool) {
	m := funcPtrTypeRe.FindStringSubmatch(strings.TrimSpace(t))
	if m == nil || strings.Contains(m[2], "[") {
		return "", false
	}
	ret := mapCTypeToAhoy(strings.TrimSpace(m[1]))
	paramsStr := strings.TrimSpace(m[3])
	var params []string
	if paramsStr != "" && paramsStr != "void" {
		for _, prm := range splitTypeList(paramsStr) {
			if pm := mapCTypeToAhoy(prm); strings.Contains(pm, "(") {
				return "", false
			} else {
				params = append(params, pm)
			}
		}
	}
	return "fn|" + strings.Join(params, ",") + "|->" + ret, true
}

// splitTypeList splits a parameter list on top-level commas.
func splitTypeList(s string) []string {
	var out []string
	depth := 0
	start := 0
	for i, ch := range s {
		switch ch {
		case '(', '[', '<':
			depth++
		case ')', ']', '>':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	out = append(out, strings.TrimSpace(s[start:]))
	return out
}

func mapCTypeToAhoy(cType string) string {
	t := strings.TrimSpace(cType)
	// SIMD vector types have no Ahoy spelling; their functions are
	// stubbed by the converter, so degrade the type to the opaque
	// slot (a verbatim `__m128i` leaks into stub signatures and
	// zero literals like __m128i(0)).
	switch t {
	case "__m128i", "__m128", "__m256i", "__m256", "__m512i", "__v128i",
		"uint8x16_t", "uint16x8_t", "uint32x4_t", "uint64x2_t",
		"int8x16_t", "int16x8_t", "int32x4_t", "int64x2_t",
		"float32x4_t", "float64x2_t", "v128_t", "__m64":
		return "intptr_t"
	}
	if strings.Contains(t, "(*") {
		if ft, ok := mapFuncPtrType(t); ok {
			return ft
		}
	}
	// clang spells anonymous records `(unnamed struct at /path:line:col)`
	// (and nested ones `Outer::(unnamed at ...)`); neither is Ahoy
	// syntax. The record has no name to emit, so degrade to intptr_t
	// (opaque) rather than leaking path text into type positions.
	// Must run before the bare-prototype attempt, whose regex would
	// otherwise chew the path text into a bogus fn type.
	if strings.Contains(t, "(unnamed") {
		t = unnamedRecordRe.ReplaceAllString(t, "intptr_t")
		t = nestedUnnamedRe.ReplaceAllString(t, "intptr_t")
	}
	if strings.Contains(t, "(") {
		if ft, ok := mapBareProtoType(t); ok {
			return ft
		}
	}
	// Strip qualifiers/struct/enum keywords repeatedly (`const char *`,
	// `struct stat *`, `unsigned long` keeps its words).
	for {
		trimmed := t
		for _, q := range []string{"const ", "volatile ", "restrict ", "struct ", "enum ", "union "} {
			trimmed = strings.TrimPrefix(trimmed, q)
		}
		trimmed = strings.TrimSpace(trimmed)
		if trimmed == t {
			break
		}
		t = trimmed
	}
	// Mid-type qualifiers (`char* const*`, `int* restrict`) carry no
	// Ahoy meaning either.
	for _, q := range []string{" const", " volatile", " restrict"} {
		t = strings.ReplaceAll(t, q, "")
	}
	// Attached spellings clang/glibc actually emit (`char *restrict`,
	// `char *__restrict`, `__const__`): word-boundary strip.
	t = qualifierWordRe.ReplaceAllString(t, " ")
	if strings.HasPrefix(t, "unsigned ") {
		rest := strings.TrimSpace(strings.TrimPrefix(t, "unsigned "))
		switch rest {
		case "int8_t":
			return "u8"
		case "int16_t":
			return "u16"
		case "int32_t":
			return "u32"
		case "int64_t":
			return "u64"
		}
	}
	// C++ references (`unsigned char * &`, `EdgeFifo &`): a reference
	// parameter behaves as a pointer to the referred-to type.
	for strings.HasSuffix(t, " &") {
		t = strings.TrimSuffix(t, " &") + "*"
	}
	if strings.HasSuffix(t, " &&") {
		t = strings.TrimSuffix(t, " &&") + "*"
	}
	t = strings.ReplaceAll(t, " *", "*")
	t = strings.Join(strings.Fields(t), " ")
	if t == "" {
		return "int"
	}
	// Fixed-size arrays: `char [256]` / `int[4]` / `short [4][64]`
	// (multi-dimensional arrays nest: array[array[T]]).
	if idx := strings.Index(t, "["); idx >= 0 && strings.HasSuffix(t, "]") {
		elem := strings.TrimSpace(t[:idx])
		out := mapCTypeToAhoy(elem)
		for range arrayDimsFromQual(t[idx:]) {
			out = "array[" + out + "]"
		}
		return out
	}
	// Pointers recurse; void* is the opaque handle spelling.
	if strings.HasSuffix(t, "*") {
		base := strings.TrimSpace(strings.TrimSuffix(t, "*"))
		if base == "void" {
			return "intptr_t"
		}
		if base == "char" {
			return "string"
		}
		return mapCTypeToAhoy(base) + "*"
	}
	switch t {
	case "void":
		return "void"
	case "char":
		return "char"
	case "signed char":
		return "i8"
	case "unsigned char":
		return "u8"
	case "short", "short int", "signed short":
		return "i16"
	case "unsigned short", "unsigned short int":
		return "u16"
	case "int", "signed", "signed int":
		return "int"
	case "unsigned", "unsigned int":
		return "u32"
	case "long", "long int", "signed long":
		if fromCLong64 {
			return "i64"
		}
		return "i32"
	case "unsigned long", "unsigned long int":
		if fromCLong64 {
			// LP64: size_t IS unsigned long; one canonical spelling keeps
			// checker assignment compatibility (size_t vs u64 mismatch).
			return "size_t"
		}
		return "u32"
	case "long long", "long long int":
		return "i64"
	case "unsigned long long":
		return "u64"
	case "float":
		return "f32"
	case "double":
		return "float"
	case "bool", "_Bool":
		return "bool"
	case "size_t":
		return "size_t"
	case "ssize_t", "ptrdiff_t":
		// Keep the spelling: Ahoy has these types, and collapsing to
		// int hides the wide->narrow narrowing the checker (rightly)
		// insists on seeing at the C call site.
		return t
	case "int8_t":
		return "i8"
	case "uint8_t":
		return "u8"
	case "int16_t":
		return "i16"
	case "uint16_t":
		return "u16"
	case "int32_t":
		return "i32"
	case "uint32_t":
		return "u32"
	case "int64_t":
		return "i64"
	case "uint64_t":
		return "u64"
	case "intptr_t", "uintptr_t":
		return t
	}
	return t
}

// runFromCDir converts every .c/.h file in a directory (non-recursive),
// in name order. -from-c-out, if set, is the output directory; the report
// path, if set, gets the file stem inserted before its extension.
func runFromCDir(opts cConvertOptions) int {
	if opts.Out == "-" {
		fmt.Fprintf(os.Stderr, "Error: -from-c-out - (stdout) cannot be used with a directory input\n")
		return 1
	}
	entries, err := os.ReadDir(opts.Input)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: reading directory %s: %v\n", opts.Input, err)
		return 1
	}
	names := []string{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if ext == ".c" || ext == ".h" {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		fmt.Fprintf(os.Stderr, "Error: no .c/.h files in %s\n", opts.Input)
		return 1
	}
	anyFail := false
	for _, name := range names {
		sub := opts
		sub.Input = filepath.Join(opts.Input, name)
		stem := strings.TrimSuffix(name, filepath.Ext(name))
		if opts.Out != "" {
			sub.Out = filepath.Join(opts.Out, stem+".ahoy")
		} else {
			sub.Out = ""
		}
		if opts.ReportPath != "" {
			ext := filepath.Ext(opts.ReportPath)
			sub.ReportPath = strings.TrimSuffix(opts.ReportPath, ext) + "." + stem + ext
		}
		if code := runFromC(sub); code != 0 {
			anyFail = true
		}
	}
	fmt.Printf("Converted %d file(s) in %s\n", len(names), opts.Input)
	if anyFail {
		return 1
	}
	return 0
}
