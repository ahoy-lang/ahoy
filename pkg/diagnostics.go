package ahoy

import "strings"

// Diagnostic reporting types.
//
// These live in their own file rather than in parser.go. parser.go is large
// enough that some tooling refuses to analyze it at all, which left every
// consumer of these types (the CLI, the LSP, tests) seeing stale type
// information. Keeping the definitions in a small file also makes the shape of
// a diagnostic obvious at a glance.

// DiagnosticFix is a safe, machine-applicable repair attached to a diagnostic.
// Edits are absolute source spans (1-based line, 1-based byte column); an edit
// with a zero End position inserts at Line/Column.
type DiagnosticFix struct {
	Title string           `json:"title"`
	Edits []DiagnosticEdit `json:"edits"`
}

// DiagnosticEdit replaces [Line:Column, EndLine:EndColumn) with Text.
type DiagnosticEdit struct {
	Line      int    `json:"line"`
	Column    int    `json:"column"`
	EndLine   int    `json:"end_line"`
	EndColumn int    `json:"end_column"`
	Text      string `json:"text"`
}

// ParseError is a single diagnostic produced while parsing or validating a
// source file.
type ParseError struct {
	Message string
	Line    int
	Column  int
	// File is the source file the diagnostic belongs to. It is stamped on
	// every error once parsing finishes, so the many construction sites do not
	// each have to know the path.
	File string
	// Severity is "error" or "warning". The zero value means "error".
	Severity string
	// Code is a stable identifier for this class of diagnostic (for example
	// "AH1001"). It is what tools key fixes and documentation off.
	Code string
	// EndLine/EndColumn are the 1-based end of the highlighted span. Zero
	// means "unknown" (renderers extend to the end of the line).
	EndLine   int
	EndColumn int
	// Fix is an optional automatic repair (used by `ahoy fix` and LSP quick
	// fixes).
	Fix *DiagnosticFix
}

// IsWarning reports whether the diagnostic is advisory rather than fatal.
func (e ParseError) IsWarning() bool {
	return e.Severity == "warning"
}

// stampErrorFiles records the originating file on every diagnostic that does not
// already carry one. Diagnostics are created in many places, most of which have
// no idea which file they are parsing, so the path is filled in once here at the
// end of the parse instead.
func stampErrorFiles(errors []ParseError, sourceFilePath string) {
	for i := range errors {
		if errors[i].File == "" {
			errors[i].File = sourceFilePath
		}
	}
}

// stampNodeFiles records the source file on every top-level node. Code
// generation needs it to emit #line directives, so that C compiler errors,
// sanitizer reports and stack traces name the .ahoy file rather than a line in
// the generated C. Nodes nested inside a function or block inherit their file
// from the enclosing top-level node, which is sufficient because a whole
// function always comes from a single file.
func stampNodeFiles(ast *ASTNode, sourceFilePath string) {
	if ast == nil {
		return
	}
	for _, child := range ast.Children {
		if child.File == "" {
			child.File = sourceFilePath
		}
		// Grouped constants expand into several declarations. They are not
		// top-level nodes themselves, but the typed-IR package merge dedupes
		// imported files by child.File, so they need the same stamp.
		if child.Type == NODE_GROUPED_CONSTANT_DECLARATION {
			for _, constant := range child.Children {
				if constant.File == "" {
					constant.File = sourceFilePath
				}
			}
		}
	}
}

// maxDiagnosticsPerFile bounds diagnostics after duplicate removal so a
// badly broken file cannot flood an editor or an agent's context window.
const maxDiagnosticsPerFile = 120

// finalizeDiagnostics cleans up diagnostics before they leave the front end:
// every position is valid and 1-based, exact duplicates are removed, and the
// list is capped (errors before warnings).
func finalizeDiagnostics(errors []ParseError, tokens []Token) []ParseError {
	if len(errors) == 0 {
		return errors
	}
	if !StrictLint {
		// Advisory warnings are opt-in (-strict). Filter here as a single
		// guarantee even for diagnostics appended outside warningAt.
		kept := make([]ParseError, 0, len(errors))
		for _, e := range errors {
			if !e.IsWarning() {
				kept = append(kept, e)
			}
		}
		if len(kept) == 0 {
			return nil
		}
		errors = kept
	}
	lastLine := 1
	for i := range tokens {
		if tokens[i].Line > lastLine {
			lastLine = tokens[i].Line
		}
	}
	seen := make(map[ParseError]bool, len(errors))
	out := make([]ParseError, 0, len(errors))
	for _, e := range errors {
		if e.Line <= 0 {
			e.Line = lastLine
		}
		if e.Column <= 0 {
			e.Column = 1
		}
		if e.Code == "" {
			e.Code = inferDiagnosticCode(e.Message, e.IsWarning())
		}
		key := ParseError{Message: e.Message, Line: e.Line, Column: e.Column, Severity: e.Severity, File: e.File}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, e)
	}
	if len(out) > maxDiagnosticsPerFile {
		capped := make([]ParseError, 0, maxDiagnosticsPerFile)
		for _, e := range out {
			if !e.IsWarning() && len(capped) < maxDiagnosticsPerFile {
				capped = append(capped, e)
			}
		}
		for _, e := range out {
			if e.IsWarning() && len(capped) < maxDiagnosticsPerFile {
				capped = append(capped, e)
			}
		}
		out = capped
	}
	return out
}

// inferDiagnosticCode assigns a stable category code to diagnostics that were
// not created with an explicit one. Tools key documentation and fixes off the
// code, so the mapping is intentionally coarse and prefix-based.
func inferDiagnosticCode(msg string, warning bool) string {
	if warning {
		switch {
		case strings.Contains(msg, "declared but never used"):
			return "AH2001"
		case strings.Contains(msg, "Unreachable code"):
			return "AH2002"
		case strings.Contains(msg, "indentation is cosmetic"):
			return "AH2003"
		default:
			return "AH2090"
		}
	}
	switch {
	case strings.Contains(msg, "has no '=='"):
		return "AH1001"
	case strings.Contains(msg, "has no '!='"):
		return "AH1002"
	case strings.Contains(msg, "has no '&&'"):
		return "AH1003"
	case strings.Contains(msg, "has no '//'"):
		return "AH1004"
	case strings.Contains(msg, "comments start with"):
		return "AH1005"
	case strings.Contains(msg, "needs parameter pipes"):
		return "AH1010"
	case strings.Contains(msg, "has no `else if`"):
		return "AH1011"
	case strings.Contains(msg, "not `{ }` braces"):
		return "AH1012"
	case strings.Contains(msg, "`while` is not a loop keyword") ||
		strings.Contains(msg, "Ahoy has no `for` loop") ||
		strings.Contains(msg, "functions are declared as"):
		return "AH1013"
	case strings.Contains(msg, "`when`") || strings.Contains(msg, "`#when`"):
		return "AH1014"
	case strings.Contains(msg, "cannot initialize") || strings.Contains(msg, "Type mismatch"):
		return "AH1020"
	case strings.Contains(msg, "cannot be applied to"):
		return "AH1021"
	case strings.Contains(msg, "is not declared") || strings.Contains(msg, "is not defined"):
		return "AH1022"
	case strings.Contains(msg, "has no field") || strings.Contains(msg, "does not exist in type"):
		return "AH1023"
	case strings.Contains(msg, "has no method"):
		return "AH1024"
	case strings.Contains(msg, "expects") && strings.Contains(msg, "argument"):
		return "AH1025"
	case strings.Contains(msg, "already declared") || strings.Contains(msg, "Redeclaration") || strings.Contains(msg, "redeclare"):
		return "AH1026"
	case strings.Contains(msg, "Expected '$'") || strings.Contains(msg, "Superfluous $") || strings.Contains(msg, "unclosed"):
		return "AH1028"
	default:
		return "AH1090"
	}
}
