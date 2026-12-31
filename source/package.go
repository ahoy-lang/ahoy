package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ahoy"
)

// PackageFile represents a single .ahoy file in a package
type PackageFile struct {
	Path        string
	ProgramName string // Empty if standalone script
	AST         *ahoy.ASTNode
	Content     string
	// Tokens is the file's token stream, kept so validation passes can reuse
	// it instead of re-tokenizing Content. Nil for cache hits from before this
	// field existed; use lintTokens() which falls back to tokenizing.
	Tokens []ahoy.Token
	// SemanticErrors holds the diagnostics from the semantic pass (types,
	// undeclared variables, duplicate declarations, const reassignment, ...).
	// Parsing alone does not run these checks, so without them a broken program
	// reaches the C compiler and fails there - or produces a silently wrong
	// binary. They are part of the build cache too (see FileCache), because a
	// cache hit skips the parse and would otherwise skip validation with it.
	SemanticErrors []ahoy.ParseError
	// LexicalErrors holds tokenizer diagnostics (unknown characters, foreign
	// operators such as `==`/`&&`, malformed comments). They must survive
	// caching so `-lint` and builds report them on cache hits too.
	LexicalErrors []ahoy.ParseError
}

// AllErrors returns tokenizer diagnostics followed by semantic diagnostics.
func (f *PackageFile) AllErrors() []ahoy.ParseError {
	if len(f.LexicalErrors) == 0 {
		return f.SemanticErrors
	}
	out := make([]ahoy.ParseError, 0, len(f.LexicalErrors)+len(f.SemanticErrors))
	out = append(out, f.LexicalErrors...)
	out = append(out, f.SemanticErrors...)
	return out
}

// lintTokens returns the file's tokens, tokenizing from Content only when the
// file came from an older cache entry that did not store them.
func (f *PackageFile) lintTokens() []ahoy.Token {
	if f.Tokens != nil {
		return f.Tokens
	}
	return ahoy.Tokenize(f.Content)
}

// Package represents a collection of files with the same program name
type Package struct {
	Name  string
	Files []PackageFile
}

// PackageManager handles package resolution and compilation
type PackageManager struct {
	Packages      map[string]*Package // program name -> Package
	ImportedPaths map[string]*Package // file/dir path -> Package
	CurrentDir    string
	// ValidateOnLoad runs the semantic checks as each package loads, using
	// only the names that package declares. The compiler's normal build turns
	// this off and validates once afterwards with every name the whole
	// program (main package plus imports) declares: per-package validation
	// would otherwise report hundreds of spurious "undefined" errors for
	// cross-package references, and that first pass's diagnostics are thrown
	// away and recomputed anyway. Lint flows keep it on. Defaults to true so
	// existing callers behave exactly as before unless they opt out.
	ValidateOnLoad bool
	// TokenizeTime accumulates every Tokenize call LoadFile makes, so the
	// frontend can report tokenization of all files as one number. LoadFile
	// runs on goroutines for directory loads, hence the mutex.
	TokenizeTime time.Duration
	tokenizeMu   sync.Mutex
}

func NewPackageManager(currentDir string) *PackageManager {
	return &PackageManager{
		Packages:       make(map[string]*Package),
		ImportedPaths:  make(map[string]*Package),
		CurrentDir:     currentDir,
		ValidateOnLoad: true,
	}
}

// LoadFile loads and parses a .ahoy file, using cache if available
func (pm *PackageManager) LoadFile(filePath string) (*PackageFile, error) {
	// Try to get from cache first
	cache := GetBuildCache()
	if cachedFile, ok := cache.GetCachedFile(filePath); ok {
		return cachedFile, nil
	}

	content, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("error reading file %s: %v", filePath, err)
	}

	// TEMP: Disable formatter for debugging
	formattedContent := string(content) // formatSource(string(content))
	tokenStart := time.Now()
	tokens, lexicalErrors := ahoy.TokenizeWithDiagnostics(formattedContent)
	for i := range lexicalErrors {
		if lexicalErrors[i].File == "" {
			lexicalErrors[i].File = filePath
		}
	}
	pm.tokenizeMu.Lock()
	pm.TokenizeTime += time.Since(tokenStart)
	pm.tokenizeMu.Unlock()

	// Protect against parse panics when scanning directories
	var ast *ahoy.ASTNode
	var parseErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				parseErr = fmt.Errorf("parse error in %s: %v", filePath, r)
			}
		}()
		// ParseWithPath rather than Parse: the path is needed to resolve relative
		// imports, and it is what lets code generation emit #line directives
		// pointing back at this file.
		ast = ahoy.ParseWithPath(tokens, filePath)
	}()

	if parseErr != nil {
		return nil, parseErr
	}

	// Semantic validation is deliberately not run here: a file's diagnostics can
	// depend on names declared in the program's other files, which are not known
	// until the whole package is loaded. validateProgram runs it afterwards.
	pf := &PackageFile{
		Path:          filePath,
		AST:           ast,
		Content:       formattedContent,
		Tokens:        tokens,
		LexicalErrors: lexicalErrors,
	}

	// Check if first statement is a program declaration
	if ast != nil && len(ast.Children) > 0 {
		firstNode := ast.Children[0]
		if firstNode.Type == ahoy.NODE_PROGRAM_DECLARATION {
			pf.ProgramName = firstNode.Value
		}
	}

	// Cache the parsed file
	GetBuildCache().CacheFile(pf)

	return pf, nil
}

// validateProgram runs the semantic checks over every file of a program and
// records the diagnostics on each file.
//
// This happens once the whole program is known rather than while each file is
// loaded, so that a function used in one file and declared in another is not
// reported as undefined.
func (pm *PackageManager) validateProgram(pkg *Package) {
	// The compiler build disables this (see ValidateOnLoad) and validates once
	// with the whole program's names instead; the per-package pass it replaces
	// only ever saw one package, so its cross-package "undefined" errors were
	// spurious and its diagnostics were discarded and recomputed downstream.
	if !pm.ValidateOnLoad {
		return
	}
	if pkg == nil || len(pkg.Files) == 0 {
		return
	}

	declared := map[string]bool{}
	for _, file := range pkg.Files {
		for _, name := range ahoy.DeclaredNames(file.AST) {
			declared[name] = true
		}
	}
	programNames := make([]string, 0, len(declared))
	for name := range declared {
		programNames = append(programNames, name)
	}

	// Method tables from every file, so method calls validate across files
	// the way free functions do via programNames.
	asts := make([]*ahoy.ASTNode, 0, len(pkg.Files))
	for i := range pkg.Files {
		if pkg.Files[i].AST != nil {
			asts = append(asts, pkg.Files[i].AST)
		}
	}
	programMethods := ahoy.CollectMethods(asts...)
	programStructs := ahoy.CollectStructs(asts...)
	programEnums := ahoy.CollectEnums(asts...)
	programFunctions := ahoy.CollectFunctions(asts...)

	for i := range pkg.Files {
		file := &pkg.Files[i]
		file.SemanticErrors = validateSemanticsWithTokens(file.lintTokens(), file.Path, programNames, programMethods, programStructs, programEnums, programFunctions)
	}
}

// validateSemanticsWithTokens is validateSemantics for a file whose tokens
// are already available (the normal case: LoadFile keeps them on the
// PackageFile). Tokenizing is a small but measurable cost, and every file used
// to be tokenized three times per build (load, per-package validation, and the
// whole-program validation); reusing the stream removes two of the three.
func validateSemanticsWithTokens(tokens []ahoy.Token, filePath string, programNames []string, programMethods map[string]map[string]*ahoy.MethodEntry, programStructs map[string]*ahoy.StructDefinition, programEnums map[string]*ahoy.EnumDefinition, programFunctions map[string]*ahoy.FunctionSignature) (diagnostics []ahoy.ParseError) {
	defer func() {
		if r := recover(); r != nil {
			// A crash in the validator must not take down compilation; report it
			// as a warning so the build still reaches code generation.
			diagnostics = append(diagnostics, ahoy.ParseError{
				Message:  fmt.Sprintf("internal validator error (please report): %v", r),
				Line:     1,
				Column:   1,
				File:     filePath,
				Severity: "warning",
			})
		}
	}()
	// pi-lens-ignore: UndeclaredImportedName
	// False positive: the editor's type index goes stale for symbols recently
	// added to the ahoy module. `gopls check package.go`, `go build -a` and
	// `go vet` all pass on this call, and source/semantics_test.go covers it.
	diagnostics = ahoy.ValidateSemanticsWithPathInProgramTypes(tokens, filePath, programNames, programMethods, programStructs, programEnums, programFunctions)
	return diagnostics
}

// peekProgramName reads just the header: the name from the first
// `program NAME` line, or "" when absent/unreadable. Parse failures in
// files that could never join this build (another program, or none) are
// skipped silently with it; a scratch dir full of broken experiments
// should not spam every build that happens to sit in it.
func peekProgramName(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if len(data) > programHeaderPeekBytes {
		data = data[:programHeaderPeekBytes]
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "?") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "program" {
			return fields[1]
		}
		return ""
	}
	return ""
}

// LoadPackageFromFile loads a file and its associated package files
func (pm *PackageManager) LoadPackageFromFile(mainFilePath string) (*Package, error) {
	// Load the main file
	mainFile, err := pm.LoadFile(mainFilePath)
	if err != nil {
		return nil, err
	}

	dir := filepath.Dir(mainFilePath)
	manifest, err := LoadManifest(dir)
	if err != nil {
		return nil, err
	}
	if manifest != nil {
		if err := manifest.Validate(dir, mainFile.ProgramName); err != nil {
			return nil, err
		}
		lock, err := loadLock(filepath.Join(dir, "ahoy.lock"))
		if err != nil {
			return nil, err
		}
		if err := validateLock(dir, manifest, lock); err != nil {
			return nil, err
		}
	}

	// If no program declaration, return single-file package
	if mainFile.ProgramName == "" {
		name := filepath.Base(mainFilePath)
		if manifest != nil && manifest.Name != "" {
			name = manifest.Name
		}
		pkg := &Package{
			Name:  name,
			Files: []PackageFile{*mainFile},
		}
		pm.validateProgram(pkg)
		return pkg, nil
	}

	// Find all files in the same directory with the same program name
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("error reading directory %s: %v", dir, err)
	}

	pkg := &Package{
		Name:  mainFile.ProgramName,
		Files: []PackageFile{},
	}

	// Collect .ahoy file paths first. A manifest pins the source set instead
	// of letting a stray scratch file in the directory join the program.
	var ahoyFilePaths []string
	if manifest != nil && len(manifest.Sources) > 0 {
		for _, src := range manifest.Sources {
			resolved := src
			if !filepath.IsAbs(resolved) {
				resolved = filepath.Join(dir, src)
			}
			if !strings.HasSuffix(resolved, ".ahoy") {
				continue
			}
			ahoyFilePaths = append(ahoyFilePaths, resolved)
		}
	} else {
		for _, file := range files {
			if file.IsDir() || !strings.HasSuffix(file.Name(), ".ahoy") {
				continue
			}
			ahoyFilePaths = append(ahoyFilePaths, filepath.Join(dir, file.Name()))
		}
	}

	// Load files in parallel using goroutines, preserving original order
	type fileResult struct {
		file  *PackageFile
		err   error
		path  string
		index int
	}

	// Use a slice to preserve order instead of a channel
	resultSlice := make([]*fileResult, len(ahoyFilePaths))
	var wg sync.WaitGroup
	var mu sync.Mutex

	for i, filePath := range ahoyFilePaths {
		wg.Add(1)
		go func(fp string, idx int) {
			defer wg.Done()
			var pf *PackageFile
			var err error
			if filepath.Clean(fp) == filepath.Clean(mainFilePath) {
				// The entry file was loaded above to discover the program name.
				// Reuse that parse instead of tokenizing/parsing it again with the
				// rest of the directory on cold builds (where -cache is off).
				pf = mainFile
			} else {
				pf, err = pm.LoadFile(fp)
			}
			mu.Lock()
			resultSlice[idx] = &fileResult{file: pf, err: err, path: fp, index: idx}
			mu.Unlock()
		}(filePath, i)
	}

	// Wait for all goroutines to complete
	wg.Wait()

	// Collect results in original order
	for _, result := range resultSlice {
		if result == nil {
			continue
		}
		if result.err != nil {
			// A file that belongs to this program must not be skipped silently:
			// the build would succeed with missing functions or stale errors.
			// Headerless files are standalone and never merge, so their
			// breakage is none of this build's business (unless the manifest
			// explicitly pinned the source list).
			manifestPinned := manifest != nil && len(manifest.Sources) > 0
			if peekProgramName(result.path) == mainFile.ProgramName || manifestPinned {
				return nil, fmt.Errorf("parse error in %s: %w", filepath.Base(result.path), result.err)
			}
			continue
		}

		// Only include files with matching program name
		if result.file.ProgramName == mainFile.ProgramName {
			pkg.Files = append(pkg.Files, *result.file)
		}
	}

	pm.validateProgram(pkg)
	pm.Packages[pkg.Name] = pkg
	return pkg, nil
}

// ResolveImport resolves an import path to a Package
func (pm *PackageManager) ResolveImport(importPath string, fromFile string) (*Package, error) {
	// Check if already imported
	if pkg, exists := pm.ImportedPaths[importPath]; exists {
		return pkg, nil
	}

	// Resolve relative paths
	var resolvedPath string
	if strings.HasPrefix(importPath, "./") || strings.HasPrefix(importPath, "../") {
		baseDir := filepath.Dir(fromFile)
		resolvedPath = filepath.Join(baseDir, importPath)
	} else if filepath.IsAbs(importPath) {
		resolvedPath = importPath
	} else {
		// Try relative to current directory
		resolvedPath = filepath.Join(pm.CurrentDir, importPath)
	}

	// Check if path is a directory or file
	info, err := os.Stat(resolvedPath)
	if err != nil {
		// System C headers (`import "dirent.h"`, `import "sys/stat.h"`):
		// resolve via the toolchain include dirs. Codegen emits
		// `#include <...>` and parses via /usr/include; the package
		// itself is empty (no Ahoy files).
		if strings.HasSuffix(importPath, ".h") {
			for _, loc := range []string{
				"/usr/include/" + importPath,
				"/usr/local/include/" + importPath,
				"/usr/include/x86_64-linux-gnu/" + importPath,
			} {
				if fi, statErr := os.Stat(loc); statErr == nil && !fi.IsDir() {
					pkg := &Package{
						Name:  filepath.Base(importPath),
						Files: []PackageFile{},
					}
					pm.ImportedPaths[importPath] = pkg
					return pkg, nil
				}
			}
		}
		return nil, fmt.Errorf("import path not found: %s", importPath)
	}

	var pkg *Package
	if info.IsDir() {
		// Load all .ahoy files in directory
		pkg, err = pm.LoadPackageFromDirectory(resolvedPath)
	} else if strings.HasSuffix(resolvedPath, ".ahoy") {
		// Load single file or package starting from this file
		pkg, err = pm.LoadPackageFromFile(resolvedPath)
	} else if strings.HasSuffix(resolvedPath, ".h") {
		// C header file - create empty package (parsing handled by compiler)
		pkg = &Package{
			Name:  filepath.Base(resolvedPath),
			Files: []PackageFile{},
		}
		err = nil
	} else {
		return nil, fmt.Errorf("import path must be a directory, .ahoy file, or .h file: %s", importPath)
	}

	if err != nil {
		return nil, err
	}

	pm.ImportedPaths[importPath] = pkg
	return pkg, nil
}

// LoadPackageFromDirectory loads all .ahoy files in a directory
// If they have the same program declaration, they're grouped together
func (pm *PackageManager) LoadPackageFromDirectory(dirPath string) (*Package, error) {
	files, err := os.ReadDir(dirPath)
	if err != nil {
		return nil, fmt.Errorf("error reading directory %s: %v", dirPath, err)
	}

	packageFiles := make(map[string][]PackageFile) // program name -> files
	standaloneFiles := []PackageFile{}
	type loadFailure struct {
		name string
		peek string
		err  error
	}
	loadFailures := []loadFailure{}

	// Load every .ahoy file in parallel, then group in directory order. This
	// mirrors LoadPackageFromFile; imported engine directories can contain
	// dozens of files, and the sequential loop made `imports=` the largest
	// front-end phase on the editor.
	type dirFile struct {
		name string
		pf   *PackageFile
		err  error
	}
	var ahoyFiles []string
	for _, file := range files {
		if file.IsDir() || !strings.HasSuffix(file.Name(), ".ahoy") {
			continue
		}
		ahoyFiles = append(ahoyFiles, file.Name())
	}
	loaded := make([]dirFile, len(ahoyFiles))
	var wg sync.WaitGroup
	for i, name := range ahoyFiles {
		wg.Add(1)
		go func(idx int, fileName string) {
			defer wg.Done()
			filePath := filepath.Join(dirPath, fileName)
			pf, err := pm.LoadFile(filePath)
			loaded[idx] = dirFile{name: fileName, pf: pf, err: err}
		}(i, name)
	}
	wg.Wait()

	for _, res := range loaded {
		if res.err != nil {
			// Skip files that fail to parse; the warning waits until
			// grouping below, when we know which programs this import
			// actually includes.
			filePath := filepath.Join(dirPath, res.name)
			loadFailures = append(loadFailures, loadFailure{name: res.name, peek: peekProgramName(filePath), err: res.err})
			continue
		}
		if res.pf.ProgramName == "" {
			standaloneFiles = append(standaloneFiles, *res.pf)
		} else {
			packageFiles[res.pf.ProgramName] = append(packageFiles[res.pf.ProgramName], *res.pf)
		}
	}

	// A parse failure in a file that belongs to one of the imported programs
	// is a hard error. The old warning-and-skip path let a broken engine or
	// library file disappear from the build. Unrelated/headerless files stay
	// ignored as before.
	for _, f := range loadFailures {
		if f.peek == "" {
			fmt.Fprintf(os.Stderr, "Warning: Skipping headerless file %s due to error: %v\n", f.name, f.err)
			continue
		}
		if _, ok := packageFiles[f.peek]; ok {
			return nil, fmt.Errorf("parse error in imported package file %s: %w", f.name, f.err)
		}
	}

	// If there's only one program group, return that
	if len(packageFiles) == 1 {
		for name, files := range packageFiles {
			pkg := &Package{
				Name:  name,
				Files: files,
			}
			pm.validateProgram(pkg)
			pm.Packages[name] = pkg
			return pkg, nil
		}
	}

	// If multiple programs or standalone files, return error
	if len(packageFiles) > 1 {
		names := make([]string, 0, len(packageFiles))
		for name := range packageFiles {
			names = append(names, name)
		}
		return nil, fmt.Errorf("directory contains multiple programs: %v", names)
	}

	// Only standalone files
	if len(standaloneFiles) > 0 {
		return nil, fmt.Errorf("directory contains only standalone files without program declarations")
	}

	return nil, fmt.Errorf("no .ahoy files found in directory: %s", dirPath)
}

// GetAllFunctions returns all function declarations from a package
func (pkg *Package) GetAllFunctions() []*ahoy.ASTNode {
	functions := []*ahoy.ASTNode{}
	for _, file := range pkg.Files {
		if file.AST != nil {
			for _, child := range file.AST.Children {
				if child.Type == ahoy.NODE_FUNCTION {
					functions = append(functions, child)
				}
			}
		}
	}
	return functions
}

// GetAllGlobalVariables returns all global variable declarations from a package
func (pkg *Package) GetAllGlobalVariables() []*ahoy.ASTNode {
	variables := []*ahoy.ASTNode{}
	for _, file := range pkg.Files {
		if file.AST != nil {
			for _, child := range file.AST.Children {
				switch child.Type {
				case ahoy.NODE_VARIABLE_DECLARATION, ahoy.NODE_CONSTANT_DECLARATION:
					variables = append(variables, child)
				case ahoy.NODE_GROUPED_CONSTANT_DECLARATION:
					variables = append(variables, child.Children...)
				}
			}
		}
	}
	return variables
}

// GetAllStructs returns all struct declarations from a package
func (pkg *Package) GetAllStructs() []*ahoy.ASTNode {
	structs := []*ahoy.ASTNode{}
	for _, file := range pkg.Files {
		if file.AST != nil {
			for _, child := range file.AST.Children {
				if child.Type == ahoy.NODE_STRUCT_DECLARATION {
					structs = append(structs, child)
				}
			}
		}
	}
	return structs
}

// GetAllEnums returns all enum declarations from a package
func (pkg *Package) GetAllEnums() []*ahoy.ASTNode {
	enums := []*ahoy.ASTNode{}
	for _, file := range pkg.Files {
		if file.AST != nil {
			for _, child := range file.AST.Children {
				if child.Type == ahoy.NODE_ENUM_DECLARATION {
					enums = append(enums, child)
				}
			}
		}
	}
	return enums
}

// MergeAST creates a single AST from all package files, deduplicating imports
func (pkg *Package) MergeAST() *ahoy.ASTNode {
	merged := &ahoy.ASTNode{Type: ahoy.NODE_PROGRAM}
	seenImports := make(map[string]bool)

	for _, file := range pkg.Files {
		if file.AST != nil {
			for _, child := range file.AST.Children {
				// Skip program declarations in merged output
				if child.Type == ahoy.NODE_PROGRAM_DECLARATION {
					continue
				}

				// Deduplicate imports
				if child.Type == ahoy.NODE_IMPORT_STATEMENT {
					importKey := child.Value + "|" + child.DataType // path + namespace
					if seenImports[importKey] {
						continue
					}
					seenImports[importKey] = true
				}

				merged.Children = append(merged.Children, child)
			}
		}
	}

	return merged
}
