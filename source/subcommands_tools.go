package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"

	"ahoy"
)

// ---------------------------------------------------------------------------
// version
// ---------------------------------------------------------------------------

func compilerVersionText() string {
	version := "dev"
	var rev, modified, commit string
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = s.Value
			case "vcs.modified":
				modified = s.Value
			case "vcs.time":
				commit = s.Value
			case "-tags":
				// keep output focused on identity
			}
		}
	}
	var b strings.Builder
	b.WriteString("ahoy " + version + "\n")
	if rev != "" {
		b.WriteString("  revision " + rev + "\n")
	}
	if modified != "" {
		b.WriteString("  modified " + modified + "\n")
	}
	if commit != "" {
		b.WriteString("  commit " + commit + "\n")
	}
	if exe, err := os.Executable(); err == nil {
		if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
			exe = resolved
		}
		b.WriteString("  binary " + exe + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func printCompilerVersion() {
	fmt.Println(compilerVersionText())
}

// ---------------------------------------------------------------------------
// check
// ---------------------------------------------------------------------------

type checkRangePos struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

type checkRange struct {
	Start checkRangePos `json:"start"`
	End   checkRangePos `json:"end"`
}

type checkFixEdit struct {
	Range checkRange `json:"range"`
	Text  string     `json:"text"`
}

type checkFix struct {
	Title string         `json:"title"`
	Edits []checkFixEdit `json:"edits"`
}

type checkDiagnostic struct {
	File     string     `json:"file"`
	Range    checkRange `json:"range"`
	Severity string     `json:"severity"`
	Code     string     `json:"code,omitempty"`
	Message  string     `json:"message"`
	Excerpt  string     `json:"excerpt,omitempty"`
	Fix      *checkFix  `json:"fix,omitempty"`
}

type checkSummary struct {
	Targets  int `json:"targets"`
	Files    int `json:"files"`
	Errors   int `json:"errors"`
	Warnings int `json:"warnings"`
}

type checkReport struct {
	Schema      int               `json:"schema"`
	Command     string            `json:"command"`
	Summary     checkSummary      `json:"summary"`
	Diagnostics []checkDiagnostic `json:"diagnostics"`
}

type checkTarget struct {
	Path    string // path handed to the compiler
	Display string // name shown in diagnostics (e.g. "<stdin>")
}

// toCheckDiagnostic converts the compiler's legacy JSON diagnostic shape into
// the versioned range/fix shape used by `ahoy check --json`.
func toCheckDiagnostic(d jsonDiagnostic) checkDiagnostic {
	endLine := d.EndLine
	if endLine == 0 {
		endLine = d.Line
	}
	endCol := d.EndColumn
	if endCol == 0 {
		endCol = d.Column
	}
	out := checkDiagnostic{
		File:     d.File,
		Severity: d.Severity,
		Code:     d.Code,
		Message:  d.Message,
		Excerpt:  d.Excerpt,
		Range: checkRange{
			Start: checkRangePos{Line: d.Line, Column: d.Column},
			End:   checkRangePos{Line: endLine, Column: endCol},
		},
	}
	if d.Fix != nil && len(d.Fix.Edits) > 0 {
		f := &checkFix{Title: d.Fix.Title}
		for _, e := range d.Fix.Edits {
			el := e.EndLine
			if el == 0 {
				el = e.Line
			}
			ec := e.EndColumn
			if ec == 0 {
				ec = e.Column
			}
			f.Edits = append(f.Edits, checkFixEdit{
				Range: checkRange{
					Start: checkRangePos{Line: e.Line, Column: e.Column},
					End:   checkRangePos{Line: el, Column: ec},
				},
				Text: e.Text,
			})
		}
		out.Fix = f
	}
	return out
}

// discoverCheckTargets resolves file/directory arguments to entry files.
func discoverCheckTargets(paths []string) ([]checkTarget, error) {
	var out []checkTarget
	seen := map[string]bool{}
	add := func(p string) {
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = p
		}
		if !seen[abs] {
			seen[abs] = true
			out = append(out, checkTarget{Path: p, Display: p})
		}
	}
	for _, root := range paths {
		info, err := os.Stat(root)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			add(root)
			continue
		}
		// Directory: prefer ahoy.toml sources, then main.ahoy, then the
		// directory's top-level .ahoy files.
		if manifest, mErr := LoadManifest(root); mErr == nil && manifest != nil && len(manifest.Sources) > 0 {
			var candidates []string
			for _, src := range manifest.Sources {
				if strings.ContainsAny(src, "*?[") {
					matches, _ := filepath.Glob(filepath.Join(root, src))
					candidates = append(candidates, matches...)
				} else {
					candidates = append(candidates, filepath.Join(root, src))
				}
			}
			entries := pickLikelyEntry(candidates)
			if len(entries) == 0 {
				entries = candidates
			}
			for _, e := range entries {
				add(e)
			}
			continue
		}
		mainPath := filepath.Join(root, "main.ahoy")
		if _, err := os.Stat(mainPath); err == nil {
			add(mainPath)
			continue
		}
		matches, _ := filepath.Glob(filepath.Join(root, "*.ahoy"))
		sort.Strings(matches)
		entries := pickLikelyEntry(matches)
		if len(entries) == 0 {
			entries = matches
		}
		for _, e := range entries {
			add(e)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no .ahoy entry files found")
	}
	return out, nil
}

// pickLikelyEntry prefers files that can act as a program entry (contain
// `@ main` or do not declare a `program`), falling back to all candidates.
func pickLikelyEntry(candidates []string) []string {
	var withMain []string
	for _, c := range candidates {
		data, err := os.ReadFile(c)
		if err != nil {
			continue
		}
		text := string(data)
		if strings.Contains(text, "@ main") || strings.Contains(text, "@main") {
			withMain = append(withMain, c)
		}
	}
	if len(withMain) > 0 {
		return withMain
	}
	return nil
}

// runLintJSON invokes this compiler on one file with -lint -diagnostics-json.
// strict enables the opt-in lint warnings in the child process.
func runLintJSON(exe, path string, defines []string, quiet, strict bool) ([]jsonDiagnostic, []byte) {
	args := []string{"-f", path, "-lint", "-diagnostics-json"}
	if strict {
		args = append(args, "-strict")
	}
	if quiet {
		args = append(args, "-quiet")
	}
	for _, d := range defines {
		for _, part := range strings.Split(d, ",") {
			if name := strings.TrimSpace(part); name != "" {
				args = append(args, "-D", name)
			}
		}
	}
	cmd := exec.Command(exe, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	_ = cmd.Run()
	out := strings.TrimSpace(stdout.String())
	var diags []jsonDiagnostic
	if out != "" {
		if err := json.Unmarshal([]byte(out), &diags); err != nil {
			return nil, []byte(strings.TrimSpace(stderr.String() + "\n" + out))
		}
		return diags, nil
	}
	if errOut := strings.TrimSpace(stderr.String()); errOut != "" {
		return nil, []byte(errOut)
	}
	return diags, nil
}

// collectCheckDiagnostics is shared by check and fix. strict enables the
// opt-in lint warnings; fix always runs without them.
func collectCheckDiagnostics(targets []checkTarget, defines []string, quiet, strict bool, displayOverride map[string]string) []checkDiagnostic {
	exe, err := os.Executable()
	if err != nil {
		exe = os.Args[0]
	}
	seen := map[string]bool{}
	var all []checkDiagnostic
	for _, t := range targets {
		legacy, rawErr := runLintJSON(exe, t.Path, defines, quiet, strict)
		if rawErr != nil {
			all = append(all, checkDiagnostic{
				File: t.Display,
				Range: checkRange{
					Start: checkRangePos{Line: 1, Column: 1},
					End:   checkRangePos{Line: 1, Column: 1},
				},
				Severity: "error",
				Code:     "AH0000",
				Message:  "compiler lint failed: " + string(rawErr),
			})
			continue
		}
		for _, d := range legacy {
			cd := toCheckDiagnostic(d)
			if display := displayOverride[d.File]; display != "" {
				cd.File = display
			} else if t.Display != t.Path && filepath.Clean(d.File) == filepath.Clean(t.Path) {
				cd.File = t.Display
			}
			key := fmt.Sprintf("%s|%d|%d|%s|%s|%s", cd.File, cd.Range.Start.Line, cd.Range.Start.Column, cd.Severity, cd.Code, cd.Message)
			if seen[key] {
				continue
			}
			seen[key] = true
			all = append(all, cd)
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Range.Start.Line != b.Range.Start.Line {
			return a.Range.Start.Line < b.Range.Start.Line
		}
		if a.Range.Start.Column != b.Range.Start.Column {
			return a.Range.Start.Column < b.Range.Start.Column
		}
		if a.Severity != b.Severity {
			return a.Severity < b.Severity
		}
		return a.Message < b.Message
	})
	return all
}

func summarizeCheck(targetCount int, diags []checkDiagnostic) checkSummary {
	s := checkSummary{Targets: targetCount, Files: targetCount}
	files := map[string]bool{}
	for _, d := range diags {
		files[d.File] = true
		if d.Severity == "warning" {
			s.Warnings++
		} else {
			s.Errors++
		}
	}
	if len(files) > 0 {
		s.Files = len(files)
	}
	return s
}

func printCheckHuman(diags []checkDiagnostic, summary checkSummary) {
	for _, d := range diags {
		loc := d.File
		if d.Range.Start.Line > 0 {
			loc += fmt.Sprintf(":%d:%d", d.Range.Start.Line, d.Range.Start.Column)
		}
		code := ""
		if d.Code != "" {
			code = " [" + d.Code + "]"
		}
		fmt.Printf("%s: %s%s: %s\n", loc, d.Severity, code, d.Message)
	}
	fmt.Printf("checked %d target(s): %d error(s), %d warning(s)\n", summary.Files, summary.Errors, summary.Warnings)
}

// reorderFlags moves flag tokens ahead of positional arguments so users can
// write either `ahoy check file --json` or `ahoy check --json file`.
func reorderFlags(args []string, valueFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-" || !strings.HasPrefix(a, "-") {
			pos = append(pos, a)
			continue
		}
		flags = append(flags, a)
		name := a
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			name = name[:eq]
		}
		name = strings.TrimLeft(name, "-")
		if valueFlags[name] && !strings.Contains(a, "=") && i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	return append(flags, pos...)
}

func runCheckCommand(args []string) int {
	fs := flag.NewFlagSet("ahoy check", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "print a versioned machine-readable report")
	strict := fs.Bool("strict", false, "enable strict lint warnings and exit non-zero when any are reported")
	quiet := fs.Bool("quiet", false, "suppress warning diagnostics")
	noWarnings := fs.Bool("no-warnings", false, "suppress warning diagnostics")
	entry := fs.String("f", "", "entry .ahoy file (or '-' for stdin)")
	var defines defineList
	fs.Var(&defines, "D", "define NAME for #if NAME blocks (repeatable, comma-separated)")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"f": true, "D": true})); err != nil {
		return 2
	}
	suppressWarnings := *quiet || *noWarnings

	var targets []checkTarget
	displayOverride := map[string]string{}
	cleanup := func() {}
	if *entry == "-" || (len(fs.Args()) == 1 && fs.Args()[0] == "-") {
		data, err := readAllStdin()
		if err != nil {
			fmt.Fprintln(os.Stderr, "ahoy check:", err)
			return 2
		}
		tmp, err := os.CreateTemp(".", ".ahoy-check-*.ahoy")
		if err != nil {
			fmt.Fprintln(os.Stderr, "ahoy check:", err)
			return 2
		}
		if _, err := tmp.Write(data); err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
			fmt.Fprintln(os.Stderr, "ahoy check:", err)
			return 2
		}
		tmp.Close()
		path := tmp.Name()
		cleanup = func() { os.Remove(path) }
		targets = []checkTarget{{Path: path, Display: "<stdin>"}}
		displayOverride[path] = "<stdin>"
		if abs, err := filepath.Abs(path); err == nil {
			displayOverride[abs] = "<stdin>"
		}
	} else {
		var roots []string
		if *entry != "" {
			roots = []string{*entry}
		} else {
			roots = fs.Args()
		}
		if len(roots) == 0 {
			roots = []string{"."}
		}
		var err error
		targets, err = discoverCheckTargets(roots)
		if err != nil {
			fmt.Fprintln(os.Stderr, "ahoy check:", err)
			return 2
		}
	}
	defer cleanup()

	diags := collectCheckDiagnostics(targets, defines, suppressWarnings, *strict, displayOverride)
	summary := summarizeCheck(len(targets), diags)
	if *jsonOut {
		report := checkReport{Schema: 1, Command: "check", Summary: summary, Diagnostics: diags}
		if report.Diagnostics == nil {
			report.Diagnostics = []checkDiagnostic{}
		}
		data, _ := json.MarshalIndent(report, "", "  ")
		fmt.Println(string(data))
	} else {
		printCheckHuman(diags, summary)
	}
	if summary.Errors > 0 || (*strict && summary.Warnings > 0) {
		return 1
	}
	return 0
}

func readAllStdin() ([]byte, error) {
	var buf bytes.Buffer
	_, err := buf.ReadFrom(os.Stdin)
	return buf.Bytes(), err
}

// ---------------------------------------------------------------------------
// fix
// ---------------------------------------------------------------------------

func lineOffsets(data []byte) []int {
	starts := []int{0}
	for i, b := range data {
		if b == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func applyDiagnosticEdits(data []byte, edits []jsonFixEdit) ([]byte, int) {
	starts := lineOffsets(data)
	offsets := func(line, col int) int {
		if line < 1 {
			return 0
		}
		if line > len(starts) {
			return len(data)
		}
		off := starts[line-1] + col - 1
		if off < 0 {
			off = 0
		}
		if off > len(data) {
			off = len(data)
		}
		return off
	}
	type span struct {
		start, end int
		text       string
	}
	spans := make([]span, 0, len(edits))
	for _, e := range edits {
		start := offsets(e.Line, e.Column)
		end := start
		if e.EndLine > 0 || e.EndColumn > 0 {
			el := e.EndLine
			if el == 0 {
				el = e.Line
			}
			end = offsets(el, e.EndColumn)
		}
		if end < start {
			end = start
		}
		spans = append(spans, span{start: start, end: end, text: e.Text})
	}
	// Apply from the end so earlier offsets stay valid.
	sort.SliceStable(spans, func(i, j int) bool {
		if spans[i].start != spans[j].start {
			return spans[i].start > spans[j].start
		}
		return spans[i].end > spans[j].end
	})
	applied := 0
	lastStart := len(data) + 1
	out := data
	for _, s := range spans {
		if s.end > lastStart {
			continue // overlapping edit; skip rather than corrupt the file
		}
		next := make([]byte, 0, len(out)-(s.end-s.start)+len(s.text))
		next = append(next, out[:s.start]...)
		next = append(next, s.text...)
		next = append(next, out[s.end:]...)
		out = next
		lastStart = s.start
		applied++
	}
	return out, applied
}

type fixRecord struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Column  int    `json:"column"`
	Code    string `json:"code,omitempty"`
	Title   string `json:"title"`
	Applied bool   `json:"applied"`
}

type fixReport struct {
	Schema    int               `json:"schema"`
	Command   string            `json:"command"`
	Summary   checkSummary      `json:"summary"`
	Fixed     int               `json:"fixed"`
	Fixes     []fixRecord       `json:"fixes"`
	Remaining []checkDiagnostic `json:"remaining"`
}

func runFixCommand(args []string) int {
	fs := flag.NewFlagSet("ahoy fix", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "print a machine-readable report")
	dryRun := fs.Bool("dry-run", false, "report fixes without writing files")
	entry := fs.String("f", "", "entry .ahoy file")
	var defines defineList
	fs.Var(&defines, "D", "define NAME for #if NAME blocks (repeatable, comma-separated)")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"f": true, "D": true})); err != nil {
		return 2
	}
	roots := fs.Args()
	if *entry != "" {
		roots = []string{*entry}
	}
	if len(roots) == 0 {
		roots = []string{"."}
	}
	targets, err := discoverCheckTargets(roots)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ahoy fix:", err)
		return 2
	}
	diags := collectCheckDiagnostics(targets, defines, false, false, nil)

	// Group edits by file. Only diagnostics with a safe fix are handled.
	type fileEdits struct {
		edits []jsonFixEdit
		fixes []fixRecord
	}
	byFile := map[string]*fileEdits{}
	for _, d := range diags {
		if d.Fix == nil || len(d.Fix.Edits) == 0 || strings.HasPrefix(d.File, "<") {
			continue
		}
		fe := byFile[d.File]
		if fe == nil {
			fe = &fileEdits{}
			byFile[d.File] = fe
		}
		for _, e := range d.Fix.Edits {
			fe.edits = append(fe.edits, jsonFixEdit{
				Line:      e.Range.Start.Line,
				Column:    e.Range.Start.Column,
				EndLine:   e.Range.End.Line,
				EndColumn: e.Range.End.Column,
				Text:      e.Text,
			})
		}
		fe.fixes = append(fe.fixes, fixRecord{
			File: d.File, Line: d.Range.Start.Line, Column: d.Range.Start.Column,
			Code: d.Code, Title: d.Fix.Title, Applied: !*dryRun,
		})
	}
	files := make([]string, 0, len(byFile))
	for f := range byFile {
		files = append(files, f)
	}
	sort.Strings(files)
	var records []fixRecord
	fixed := 0
	for _, f := range files {
		fe := byFile[f]
		records = append(records, fe.fixes...)
		if *dryRun {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintln(os.Stderr, "ahoy fix:", err)
			return 2
		}
		info, _ := os.Stat(f)
		out, applied := applyDiagnosticEdits(data, fe.edits)
		if applied == 0 || bytes.Equal(out, data) {
			continue
		}
		mode := os.FileMode(0644)
		if info != nil {
			mode = info.Mode()
		}
		if err := os.WriteFile(f, out, mode); err != nil {
			fmt.Fprintln(os.Stderr, "ahoy fix:", err)
			return 2
		}
		fixed += applied
	}

	var remaining []checkDiagnostic
	if !*dryRun {
		remaining = collectCheckDiagnostics(targets, defines, false, false, nil)
	}
	summary := summarizeCheck(len(targets), remaining)
	if *jsonOut {
		report := fixReport{Schema: 1, Command: "fix", Summary: summary, Fixed: fixed, Fixes: records, Remaining: remaining}
		if report.Fixes == nil {
			report.Fixes = []fixRecord{}
		}
		if report.Remaining == nil {
			report.Remaining = []checkDiagnostic{}
		}
		data, _ := json.MarshalIndent(report, "", "  ")
		fmt.Println(string(data))
	} else {
		for _, r := range records {
			status := "fixed"
			if *dryRun {
				status = "would fix"
			}
			fmt.Printf("%s:%d:%d: %s: %s\n", r.File, r.Line, r.Column, status, r.Title)
		}
		if *dryRun {
			fmt.Printf("%d fix(es) available\n", len(records))
			return 0
		}
		fmt.Printf("fixed %d issue(s) in %d file(s)", fixed, len(files))
		if len(remaining) > 0 {
			fmt.Printf("; %d diagnostic(s) remain", len(remaining))
		}
		fmt.Println()
	}
	if !*dryRun && summary.Errors > 0 {
		return 1
	}
	return 0
}

// ---------------------------------------------------------------------------
// fmt
// ---------------------------------------------------------------------------

func runFmtCommand(args []string) int {
	fs := flag.NewFlagSet("ahoy fmt", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	check := fs.Bool("check", false, "do not write files; exit 1 if any file would change")
	width := fs.Int("width", ahoy.DefaultFormatMaxWidth, "max columns for an inlined if/else or function line")
	loopWidth := fs.Int("loop-width", ahoy.DefaultFormatLoopMaxWidth, "max columns for an inlined loop body")
	switchWidth := fs.Int("switch-width", ahoy.DefaultFormatSwitchMaxWidth, "max columns for an inlined switch arm")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"width": true, "loop-width": true, "switch-width": true})); err != nil {
		return 2
	}
	opts := ahoy.FormatOptions{
		Indent:         ahoy.DefaultFormatIndent,
		MaxWidth:       *width,
		LoopMaxWidth:   *loopWidth,
		SwitchMaxWidth: *switchWidth,
	}
	roots := fs.Args()
	if len(roots) == 1 && roots[0] == "-" {
		in, err := readAllStdin()
		if err != nil {
			fmt.Fprintln(os.Stderr, "ahoy fmt:", err)
			return 2
		}
		out := ahoy.FormatSourceWithOptions(string(in), opts)
		if *check {
			if out != string(in) {
				return 1
			}
			return 0
		}
		os.Stdout.WriteString(out)
		return 0
	}
	if len(roots) == 0 {
		roots = []string{"."}
	}
	seen := map[string]bool{}
	var files []string
	for _, root := range roots {
		for _, f := range collectFormatFiles(root) {
			abs, err := filepath.Abs(f)
			if err != nil {
				abs = f
			}
			if !seen[abs] {
				seen[abs] = true
				files = append(files, abs)
			}
		}
	}
	sort.Strings(files)
	changed := 0
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintln(os.Stderr, "ahoy fmt:", err)
			return 2
		}
		out := ahoy.FormatSourceWithOptions(string(data), opts)
		if out == string(data) {
			continue
		}
		changed++
		if *check {
			fmt.Println(f)
			continue
		}
		info, _ := os.Stat(f)
		mode := os.FileMode(0644)
		if info != nil {
			mode = info.Mode()
		}
		if err := os.WriteFile(f, []byte(out), mode); err != nil {
			fmt.Fprintln(os.Stderr, "ahoy fmt:", err)
			return 2
		}
		fmt.Println("Formatted", f)
	}
	if *check && changed > 0 {
		return 1
	}
	return 0
}

// ---------------------------------------------------------------------------
// doc
// ---------------------------------------------------------------------------

type docEntry struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Signature string `json:"signature,omitempty"`
	Params    string `json:"params,omitempty"`
	Returns   string `json:"returns,omitempty"`
	Doc       string `json:"doc,omitempty"`
	File      string `json:"file,omitempty"`
	Line      int    `json:"line,omitempty"`
}

type docReport struct {
	Schema  int        `json:"schema"`
	Command string     `json:"command"`
	Query   string     `json:"query,omitempty"`
	Entries []docEntry `json:"entries"`
}

func tidyParams(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	// The stdlib spells commas tightly; present them readably.
	parts := strings.Split(p, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return strings.Join(parts, ", ")
}

func stdlibDocEntries() []docEntry {
	var out []docEntry
	addMethod := func(category string, m StdlibFunc) {
		name := category + "." + m.MethodName
		params := tidyParams(m.Params)
		sig := name
		if params != "" {
			sig += "(" + params + ")"
		}
		if m.ReturnType != "" {
			sig += " -> " + m.ReturnType
		}
		out = append(out, docEntry{
			Name: name, Kind: "method", Signature: sig,
			Params: params, Returns: m.ReturnType, Doc: m.Doc,
		})
	}
	for _, m := range ArrayMethods {
		addMethod("array", m)
	}
	for _, m := range DictMethods {
		addMethod("dict", m)
	}
	for _, m := range StringMethods {
		addMethod("string", m)
	}
	for name, f := range BuiltinFuncs {
		params := tidyParams(f.Params)
		display := name
		sig := display
		if params != "" {
			sig += "(" + params + ")"
		}
		if f.ReturnType != "" {
			sig += " -> " + f.ReturnType
		}
		out = append(out, docEntry{
			Name: display, Kind: "builtin", Signature: sig,
			Params: params, Returns: f.ReturnType, Doc: f.Doc,
		})
	}
	// Built-in types and a few keywords help agents answer "what type is this".
	for _, t := range []struct{ name, doc string }{
		{"int", "32-bit signed integer (C int)"},
		{"i8", "signed 8-bit integer"}, {"u8", "unsigned 8-bit integer"},
		{"i16", "signed 16-bit integer"}, {"u16", "unsigned 16-bit integer"},
		{"i32", "signed 32-bit integer"}, {"u32", "unsigned 32-bit integer"},
		{"i64", "signed 64-bit integer"}, {"u64", "unsigned 64-bit integer"},
		{"float", "64-bit floating point (C double)"}, {"f32", "32-bit float"},
		{"string", "immutable text value"}, {"char", "single character"},
		{"bool", "true or false"}, {"array", "ordered list; use array[T] / x.length()"},
		{"dict", "hash map; use dict<K,V> / <\"k\": v> literals"},
		{"view", "non-owning window into an array: view[T], xs.view(lo, hi)"},
		{"buffer", "flat contiguous POD buffer: buffer[f32] / buffer[int]"},
		{"error", "error message string; null means success: (T, error)"},
		{"void", "no return value"}, {"null", "nil reference"},
	} {
		out = append(out, docEntry{Name: t.name, Kind: "type", Signature: t.name, Doc: t.doc})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func docCommentAbove(lines []string, line int) string {
	if line <= 1 {
		return ""
	}
	var collected []string
	for i := line - 2; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(t, "?") {
			break
		}
		txt := strings.TrimSpace(strings.TrimPrefix(t, "?"))
		if txt != "" {
			collected = append(collected, txt)
		}
	}
	// reverse
	for i, j := 0, len(collected)-1; i < j; i, j = i+1, j-1 {
		collected[i], collected[j] = collected[j], collected[i]
	}
	return strings.Join(collected, " ")
}

func projectDocEntries(path string) []docEntry {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	src := string(data)
	lines := strings.Split(src, "\n")
	tokens := ahoy.Tokenize(src)
	ast, _ := ahoy.ParseLintWithPath(tokens, path)
	if ast == nil {
		return nil
	}
	var out []docEntry
	var walk func(n *ahoy.ASTNode)
	walk = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		switch n.Type {
		case ahoy.NODE_FUNCTION:
			name := n.Value
			kind := "function"
			if n.Method != nil {
				name = n.Method.Receiver + "." + n.Method.Name
				kind = "method"
			}
			params := ""
			var paramsNode *ahoy.ASTNode
			if len(n.Children) > 0 {
				paramsNode = n.Children[0]
			}
			if paramsNode != nil {
				var parts []string
				for _, p := range paramsNode.Children {
					if p == nil {
						continue
					}
					part := p.Value
					if p.DataType != "" {
						part += ": " + p.DataType
					}
					if p.DefaultValue != nil {
						part += " = ..."
					}
					parts = append(parts, part)
				}
				params = strings.Join(parts, ", ")
			}
			ret := n.DataType
			sig := "@ " + name + " |" + params + "|"
			if ret != "" {
				sig += " " + ret
			}
			sig += " do"
			out = append(out, docEntry{
				Name: name, Kind: kind, Signature: sig, Params: params, Returns: ret,
				Doc: docCommentAbove(lines, n.Line), File: path, Line: n.Line,
			})
		case ahoy.NODE_STRUCT_DECLARATION:
			var fields []string
			for _, f := range n.Children {
				if f == nil || f.Type != ahoy.NODE_IDENTIFIER {
					continue
				}
				fs := f.Value
				if f.DataType != "" {
					fs += ": " + f.DataType
				}
				fields = append(fields, fs)
			}
			out = append(out, docEntry{
				Name: n.Value, Kind: "struct",
				Signature: "struct " + n.Value + " { " + strings.Join(fields, ", ") + " }",
				Params:    strings.Join(fields, ", "),
				Doc:       docCommentAbove(lines, n.Line), File: path, Line: n.Line,
			})
		case ahoy.NODE_ENUM_DECLARATION:
			var members []string
			for _, m := range n.Children {
				if m != nil {
					members = append(members, m.Value)
				}
			}
			out = append(out, docEntry{
				Name: n.Value, Kind: "enum",
				Signature: "enum " + n.Value + " { " + strings.Join(members, ", ") + " }",
				Doc:       docCommentAbove(lines, n.Line), File: path, Line: n.Line,
			})
		case ahoy.NODE_SUM_DECLARATION:
			out = append(out, docEntry{
				Name: n.Value, Kind: "sum", Signature: "sum " + n.Value + ":",
				Doc: docCommentAbove(lines, n.Line), File: path, Line: n.Line,
			})
		case ahoy.NODE_CONSTANT_DECLARATION:
			sig := n.Value + "::"
			if n.DataType != "" {
				sig += n.DataType
			}
			out = append(out, docEntry{
				Name: n.Value, Kind: "constant", Signature: sig,
				Returns: n.DataType, Doc: docCommentAbove(lines, n.Line), File: path, Line: n.Line,
			})
		}
		for _, ch := range n.Children {
			if ch == nil {
				continue
			}
			switch ch.Type {
			case ahoy.NODE_FUNCTION, ahoy.NODE_STRUCT_DECLARATION, ahoy.NODE_ENUM_DECLARATION,
				ahoy.NODE_SUM_DECLARATION, ahoy.NODE_CONSTANT_DECLARATION,
				ahoy.NODE_GROUPED_CONSTANT_DECLARATION, ahoy.NODE_WHEN_STATEMENT:
				walk(ch)
			}
		}
	}
	walk(ast)
	return out
}

func docMatches(e docEntry, query string) bool {
	if query == "" {
		return true
	}
	q := strings.ToLower(query)
	n := strings.ToLower(e.Name)
	if n == q {
		return true
	}
	// Method suffix: "split" matches "string.split".
	if i := strings.LastIndex(n, "."); i >= 0 && n[i+1:] == q {
		return true
	}
	return false
}

func docMatchesLoose(e docEntry, query string) bool {
	if docMatches(e, query) {
		return true
	}
	q := strings.ToLower(query)
	return strings.Contains(strings.ToLower(e.Name), q)
}

func printDocEntries(entries []docEntry) {
	for i, e := range entries {
		if i > 0 {
			fmt.Println()
		}
		fmt.Println(e.Signature)
		if e.Doc != "" {
			fmt.Println("  " + e.Doc)
		}
		meta := e.Kind
		if e.File != "" {
			meta += fmt.Sprintf(" · %s:%d", e.File, e.Line)
		}
		fmt.Println("  [" + meta + "]")
	}
}

func runDocCommand(args []string) int {
	fs := flag.NewFlagSet("ahoy doc", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "print entries as JSON")
	listOnly := fs.Bool("list", false, "list matching symbol names")
	search := fs.Bool("search", false, "substring search in names and docs")
	stdlibOnly := fs.Bool("stdlib", false, "only standard-library symbols")
	file := fs.String("file", "", "program .ahoy file to include")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"file": true})); err != nil {
		return 2
	}
	query := strings.Join(fs.Args(), " ")
	entries := stdlibDocEntries()
	if !*stdlibOnly {
		projFile := *file
		if projFile == "" {
			// A path passed as the query or an existing main.ahoy is context.
			for _, a := range fs.Args() {
				if strings.HasSuffix(a, ".ahoy") {
					projFile = a
					query = strings.Join(strings.Fields(strings.ReplaceAll(strings.Join(fs.Args(), " "), a, "")), " ")
				}
			}
		}
		if projFile == "" {
			if _, err := os.Stat("main.ahoy"); err == nil {
				projFile = "main.ahoy"
			}
		}
		if projFile != "" {
			entries = append(entries, projectDocEntries(projFile)...)
		}
	}
	if *search {
		q := strings.ToLower(query)
		var filtered []docEntry
		for _, e := range entries {
			if strings.Contains(strings.ToLower(e.Name), q) || strings.Contains(strings.ToLower(e.Doc), q) {
				filtered = append(filtered, e)
			}
		}
		entries = filtered
	} else {
		var filtered []docEntry
		for _, e := range entries {
			if docMatches(e, query) {
				filtered = append(filtered, e)
			}
		}
		if len(filtered) == 0 && query != "" {
			for _, e := range entries {
				if docMatchesLoose(e, query) {
					filtered = append(filtered, e)
				}
			}
		}
		entries = filtered
	}
	if *jsonOut {
		if *listOnly {
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, e.Name)
			}
			data, _ := json.MarshalIndent(map[string]interface{}{"schema": 1, "command": "doc", "names": names}, "", "  ")
			fmt.Println(string(data))
			return 0
		}
		report := docReport{Schema: 1, Command: "doc", Query: query, Entries: entries}
		if report.Entries == nil {
			report.Entries = []docEntry{}
		}
		data, _ := json.MarshalIndent(report, "", "  ")
		fmt.Println(string(data))
		return 0
	}
	if *listOnly {
		for _, e := range entries {
			fmt.Println(e.Name)
		}
		return 0
	}
	if len(entries) == 0 {
		if query != "" {
			fmt.Fprintf(os.Stderr, "ahoy doc: no symbol matching %q\n", query)
			return 1
		}
		fmt.Println("usage: ahoy doc <symbol> [--json] [--list] [--search TERM] [--file FILE]")
		return 0
	}
	printDocEntries(entries)
	return 0
}

// ---------------------------------------------------------------------------
// new
// ---------------------------------------------------------------------------

func runNewCommand(args []string) int {
	fs := flag.NewFlagSet("ahoy new", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: ahoy new <directory>")
		return 2
	}
	dir := fs.Arg(0)
	name := filepath.Base(filepath.Clean(dir))
	ident := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			return r
		}
		return '_'
	}, name)
	if ident == "" || (ident[0] >= '0' && ident[0] <= '9') {
		ident = "app_" + ident
	}
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		fmt.Fprintf(os.Stderr, "ahoy new: %s already exists and is not empty\n", dir)
		return 1
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		fmt.Fprintln(os.Stderr, "ahoy new:", err)
		return 2
	}
	files := map[string]string{
		"ahoy.toml": fmt.Sprintf(`[package]
name = %q
version = "0.1.0"
edition = "2026-11"
sources = ["main.ahoy"]
`, name),
		"main.ahoy": fmt.Sprintf(`program %s

@ main || do
    print("Hello from %s")
$
`, ident, name),
		"main_test.ahoy": fmt.Sprintf(`? expect: Hello from %s

@ main || do
    print("Hello from %s")
$
`, name, name),
		"README.md": fmt.Sprintf(`# %s

An Ahoy project.

	ahoy check            # lint (main.ahoy via ahoy.toml)
	ahoy test             # run *_test.ahoy
	ahoy -f main.ahoy -r  # compile and run
	ahoy doc print        # look up a symbol
	ahoy fmt .            # format
`, name),
	}
	for fn, content := range files {
		p := filepath.Join(dir, fn)
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			fmt.Fprintln(os.Stderr, "ahoy new:", err)
			return 2
		}
	}
	fmt.Printf("Created %s (main.ahoy, main_test.ahoy, ahoy.toml, README.md)\n", dir)
	fmt.Printf("Next: cd %s && ahoy check && ahoy test\n", dir)
	return 0
}

// maybeRunStdinCompile implements `ahoy -f - ...`: source is read from stdin,
// written to a temporary .ahoy file in the current directory (so relative
// imports resolve), and this same binary is re-executed on it. A subprocess
// keeps cleanup reliable even though the compiler exits from many places.
func maybeRunStdinCompile(args []string) (bool, int) {
	stdinMode := false
	for i := 0; i < len(args); i++ {
		if args[i] == "-f" && i+1 < len(args) && args[i+1] == "-" {
			stdinMode = true
			break
		}
		if args[i] == "--" {
			break
		}
	}
	if !stdinMode {
		return false, 0
	}
	data, err := readAllStdin()
	if err != nil {
		fmt.Fprintln(os.Stderr, "ahoy:", err)
		return true, 2
	}
	tmp, err := os.CreateTemp(".", ".ahoy-stdin-*.ahoy")
	if err != nil {
		fmt.Fprintln(os.Stderr, "ahoy:", err)
		return true, 2
	}
	path := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(path)
		fmt.Fprintln(os.Stderr, "ahoy:", err)
		return true, 2
	}
	tmp.Close()
	defer os.Remove(path)
	exe, err := os.Executable()
	if err != nil {
		exe = os.Args[0]
	}
	newArgs := make([]string, len(args))
	copy(newArgs, args)
	for i := 0; i+1 < len(newArgs); i++ {
		if newArgs[i] == "-f" && newArgs[i+1] == "-" {
			newArgs[i+1] = path
			break
		}
	}
	cmd := exec.Command(exe, newArgs...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err = cmd.Run()
	if err == nil {
		return true, 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return true, ee.ExitCode()
	}
	fmt.Fprintln(os.Stderr, "ahoy:", err)
	return true, 1
}
