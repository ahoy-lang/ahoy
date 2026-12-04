package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"ahoy"
)

// Fast cached debug runs.
//
// `ahoy-bin -f game.ahoy -cache -r` on unchanged inputs can skip the entire
// frontend and C compile: cache the successfully built executable under a
// fingerprint of every source/header and the codegen flags, then copy it into
// the normal output path and run it. Debug, release, -sea and -show_leaks
// single-target builds are supported; cross-target, race, profiling and hot
// reload modes fall back to the ordinary pipeline.

type fastRunFlags struct {
	SourceFile   string
	AbsPath      string
	OutputName   string
	OutputDir    string
	Target       string
	Inc          bool
	Run          bool
	EmitC        bool
	HotReload    bool
	ColdReload   bool
	Sea          bool
	TokenPass    bool
	Race         bool
	Release      bool
	ShowLeaks    bool
	Fast         bool
	NoCrashLines bool
	NoSemantics  bool
	Strict       bool
	Profile      bool
	TypedIR      bool
	// TypedIRBackend separates cached executables for c11/llvm-ir/wasm/sea.
	TypedIRBackend string
	// Call is the -call entry point. It changes the generated program just as
	// much as a source edit, so it belongs in the cache identity.
	Call string
	// DebugInfo changes the linked binary (DWARF), not the generated C.
	DebugInfo bool
	// CheckedArith changes the emitted C (overflow/div-zero traps).
	CheckedArith bool
}

func (f fastRunFlags) eligible() bool {
	// Typed IR participates in the same warm-executable cache as legacy, with
	// an explicit backend bit in fastRunCacheKey. Cross-backend reuse is
	// therefore impossible while unchanged typed-IR runs can skip the whole
	// frontend and C compiler.
	return f.Inc && f.Run && !f.EmitC && !f.HotReload && !f.ColdReload &&
		f.Target == "" && !f.Profile && !f.Race
}

type fastRunFileStamp struct {
	Path     string `json:"path"`
	ModTime  int64  `json:"mtime"`
	Size     int64  `json:"size"`
	Checksum string `json:"checksum"`
}

type fastRunDirStamp struct {
	Path    string `json:"path"`
	ModTime int64  `json:"mtime"`
}

type fastRunManifest struct {
	SourceFile     string             `json:"source_file"`
	OutputName     string             `json:"output_name"`
	OutputDir      string             `json:"output_dir"`
	TokenPass      bool               `json:"token_pass"`
	TypedIR        bool               `json:"typed_ir"`
	TypedIRBackend string             `json:"typed_ir_backend"`
	Call           string             `json:"call"`
	DebugInfo      bool               `json:"debug_info"`
	CheckedArith   bool               `json:"checked_arith"`
	Files          []fastRunFileStamp `json:"files"`
	Dirs           []fastRunDirStamp  `json:"dirs"`
}

func fastRunCacheKey(f fastRunFlags) string {
	var b strings.Builder
	b.WriteString("fastrun\x00")
	b.WriteString(f.SourceFile)
	b.WriteString("\x00out:")
	b.WriteString(f.OutputName)
	b.WriteString("\x00target:")
	b.WriteString(f.Target)
	b.WriteString("\x00defines:")
	defs := append([]string(nil), buildDefines...)
	sort.Strings(defs)
	for _, d := range defs {
		b.WriteString(d)
		b.WriteByte('\x00')
	}
	fmt.Fprintf(&b, "\x00flags:single_tu=%t;arena=%s;marks=%t;bump=%t;alias=%t;isl=%t;fstring=%t;bounds=%t;arena_debug=%t;fast=%t;nocrash=%t;nosem=%t;strict=%t;release=%t;sea=%t;token=%t;typed_ir=%t;typed_backend=%s;checked_arith=%t;debug_info=%t",
		singleTU, arenaRoutingLevel, arenaMarksEnabled, frameBumpArena, structAlias, inlineArraySlot, fstringLegacy,
		!noBoundsChecks, f.ShowLeaks, f.Fast, f.NoCrashLines, f.NoSemantics, f.Strict, f.Release, f.Sea, f.TokenPass, f.TypedIR, f.TypedIRBackend, f.CheckedArith, f.DebugInfo)
	b.WriteString("\x00call:")
	b.WriteString(f.Call)
	b.WriteString("\x00edition:")
	b.WriteString(currentEdition)
	b.WriteString("\x00outdir:")
	b.WriteString(f.OutputDir)
	b.WriteString("\x00sea_sp:")
	b.WriteString(os.Getenv("AHOY_SEA_SP"))
	b.WriteString("\x00go:")
	b.WriteString(runtime.Version())
	b.WriteString("\x00codegen:")
	b.WriteString(codegenCacheVersion)
	appendCompilerIdentity(&b)
	appendFastRunToolchainIdentity(&b, f.Sea || isSEAIRBackendName(f.TypedIRBackend))
	return computeChecksum(b.String())
}

// appendFastRunToolchainIdentity prevents a cached executable from surviving a
// C compiler/backend upgrade or a PATH change. The normal codegen cache keys
// off the Ahoy compiler, but the fast-run cache bypasses C compilation entirely.
func appendFastRunToolchainIdentity(b *strings.Builder, sea bool) {
	for _, name := range []string{"tcc", "gcc", "clang"} {
		if path, err := exec.LookPath(name); err == nil {
			appendFastRunFileIdentity(b, name, path)
		}
	}
	if !sea {
		return
	}
	if path := os.Getenv("SEA_BIN"); path != "" {
		appendFastRunFileIdentity(b, "sea", path)
		return
	}
	if exe, err := os.Executable(); err == nil {
		path := filepath.Join(filepath.Dir(exe), "ccompiler")
		if _, err := os.Stat(path); err == nil {
			appendFastRunFileIdentity(b, "sea", path)
			return
		}
	}
	if path, err := exec.LookPath("ccompiler"); err == nil {
		appendFastRunFileIdentity(b, "sea", path)
		return
	}
	if cacheDir, err := os.UserCacheDir(); err == nil {
		appendFastRunFileIdentity(b, "sea", filepath.Join(cacheDir, "ahoy", "sea", "ccompiler"))
	}
}

func appendFastRunFileIdentity(b *strings.Builder, label, path string) {
	if fi, err := os.Stat(path); err == nil {
		fmt.Fprintf(b, "\x00%s:%s:%d:%d", label, path, fi.Size(), fi.ModTime().UnixNano())
	}
}

func fastRunManifestPath(program, key string) string {
	return filepath.Join(codegenCacheDir(program), "run-"+key+".json")
}

func fastRunExePath(program, key string) string {
	return filepath.Join(codegenCacheDir(program), "run-"+key+".exe")
}

// runFastCachedBuild returns (exitCode, handled). When handled is false the
// caller continues with the normal package/parse/codegen pipeline.
func runFastCachedBuild(f fastRunFlags) (int, bool) {
	if !f.eligible() {
		return 0, false
	}
	programName := getQuickProgramName(f.AbsPath)
	if programName == "" {
		programName = filepath.Base(f.AbsPath)
	}
	program := codegenCacheProgramName(programName, f.AbsPath, "")
	key := fastRunCacheKey(f)
	manifestPath := fastRunManifestPath(program, key)
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return 0, false
	}
	var manifest fastRunManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return 0, false
	}
	if manifest.SourceFile != f.SourceFile || manifest.OutputName != f.OutputName ||
		manifest.OutputDir != f.OutputDir || manifest.TokenPass != f.TokenPass || manifest.TypedIR != f.TypedIR ||
		manifest.TypedIRBackend != f.TypedIRBackend || manifest.Call != f.Call ||
		manifest.DebugInfo != f.DebugInfo || manifest.CheckedArith != f.CheckedArith {
		return 0, false
	}
	if !fastRunStampsMatch(manifest.Files) || !fastRunDirsMatch(manifest.Dirs) {
		return 0, false
	}
	cachedExe := fastRunExePath(program, key)
	if info, err := os.Stat(cachedExe); err != nil || info.Mode()&0111 == 0 {
		return 0, false
	}

	outputDir, baseName := fastRunOutput(f.SourceFile, f.OutputName, f.OutputDir)
	if err := os.MkdirAll(outputDir, 0755); err != nil {
		return 0, false
	}
	executable := filepath.Join(outputDir, baseName)
	if err := copyFastRunFile(cachedExe, executable); err != nil {
		return 0, false
	}

	if !quietWarnings {
		fmt.Println("✓ Reused cached build (inputs unchanged)")
	}
	fmt.Println("Running program:")
	fmt.Println("==================")
	cmd := raceAwareRunCommand(executable)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	runErr := cmd.Run()
	fmt.Println("==================")
	if runErr != nil {
		fmt.Printf("Program exited with error: %v\n", runErr)
		return 1, true
	}
	return 0, true
}

// saveFastRunCache is called after a successful default debug compile+link,
// before the program runs.
func saveFastRunCache(f fastRunFlags, pkg *Package, imports map[string]*Package, executable string, linkArgs []string) {
	debug := os.Getenv("AHOY_RUNCACHE_DEBUG") != ""
	if !f.eligible() || executable == "" {
		if debug {
			fmt.Fprintf(os.Stderr, "runcache: not eligible (eligible=%v exe=%q)\n", f.eligible(), executable)
		}
		return
	}
	programName := pkg.Name
	if programName == "" {
		programName = getQuickProgramName(f.AbsPath)
	}
	if programName == "" {
		programName = filepath.Base(f.AbsPath)
	}
	program := codegenCacheProgramName(programName, f.AbsPath, "")
	key := fastRunCacheKey(f)
	files, dirs, ok := collectFastRunStamps(pkg, imports, linkArgs)
	if !ok {
		if debug {
			fmt.Fprintf(os.Stderr, "runcache: collectFastRunStamps rejected\n")
		}
		return
	}
	if debug {
		fmt.Fprintf(os.Stderr, "runcache: stamps files=%d dirs=%d\n", len(files), len(dirs))
	}
	cachedExe := fastRunExePath(program, key)
	if err := copyFastRunFile(executable, cachedExe); err != nil {
		return
	}
	manifest := fastRunManifest{
		SourceFile:     f.SourceFile,
		OutputName:     f.OutputName,
		OutputDir:      f.OutputDir,
		TokenPass:      f.TokenPass,
		TypedIR:        f.TypedIR,
		TypedIRBackend: f.TypedIRBackend,
		Call:           f.Call,
		DebugInfo:      f.DebugInfo,
		CheckedArith:   f.CheckedArith,
		Files:          files,
		Dirs:           dirs,
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return
	}
	manifestPath := fastRunManifestPath(program, key)
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0755); err != nil {
		return
	}
	tmp := manifestPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return
	}
	if err := os.Rename(tmp, manifestPath); err != nil {
		_ = os.Remove(tmp)
		return
	}
	pruneFastRunCache(program, "run-"+key)
}

func collectFastRunStamps(pkg *Package, imports map[string]*Package, linkArgs []string) ([]fastRunFileStamp, []fastRunDirStamp, bool) {
	debug := os.Getenv("AHOY_RUNCACHE_DEBUG") != ""
	files := make(map[string]fastRunFileStamp)
	dirs := make(map[string]fastRunDirStamp)

	addFile := func(path string) bool {
		if path == "" {
			return true
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return false
		}
		info, err := os.Stat(abs)
		if err != nil || info.IsDir() {
			return false
		}
		content, err := os.ReadFile(abs)
		if err != nil {
			return false
		}
		files[abs] = fastRunFileStamp{
			Path:     abs,
			ModTime:  info.ModTime().UnixNano(),
			Size:     info.Size(),
			Checksum: computeChecksum(string(content)),
		}
		return true
	}
	addDir := func(path string) bool {
		if path == "" {
			return true
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return false
		}
		info, err := os.Stat(abs)
		if err != nil || !info.IsDir() {
			return false
		}
		dirs[abs] = fastRunDirStamp{Path: abs, ModTime: info.ModTime().UnixNano()}
		return true
	}

	// Static archives passed to the final link are part of the executable's
	// inputs even though they are not Ahoy or header files. A rebuilt raylib
	// or SDL archive must invalidate the cached binary.
	for _, arg := range linkArgs {
		if strings.HasPrefix(arg, "-") {
			continue
		}
		if info, err := os.Stat(arg); err == nil && !info.IsDir() {
			if !addFile(arg) {
				return nil, nil, false
			}
		}
	}

	includeDirs := make([]string, 0)
	for _, arg := range linkArgs {
		if strings.HasPrefix(arg, "-I") && len(arg) > 2 {
			includeDirs = append(includeDirs, arg[2:])
		}
	}
	visitedHeaders := make(map[string]bool)
	headerCount := 0
	var scanHeader func(path string, depth int) bool
	scanHeader = func(path string, depth int) bool {
		abs, err := filepath.Abs(path)
		if err != nil {
			return false
		}
		if visitedHeaders[abs] {
			return true
		}
		visitedHeaders[abs] = true
		headerCount++
		if headerCount > 4096 {
			if os.Getenv("AHOY_RUNCACHE_DEBUG") != "" {
				fmt.Fprintf(os.Stderr, "runcache: header cap exceeded at %s\n", abs)
			}
			return false
		}
		if !addFile(abs) || !addDir(filepath.Dir(abs)) {
			if os.Getenv("AHOY_RUNCACHE_DEBUG") != "" {
				fmt.Fprintf(os.Stderr, "runcache: cannot stamp header %s\n", abs)
			}
			return false
		}
		// System headers are effectively immutable per machine and can pull
		// in a large dependency tree; stamp the direct file but do not recurse.
		if strings.HasPrefix(abs, "/usr/include") || strings.HasPrefix(abs, "/usr/local/include") || strings.HasPrefix(abs, "/usr/lib") {
			return true
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			return false
		}
		for _, rawLine := range strings.Split(string(data), "\n") {
			inc, angle, ok := parseFastRunInclude(rawLine)
			if !ok {
				continue
			}
			resolved, ok := resolveFastRunInclude(inc, filepath.Dir(abs), includeDirs, angle)
			if !ok {
				// Inactive conditional includes are common (raylib's
				// rlsw.h references ESP-only headers under #ifdef). A
				// missing *active* quoted include would have failed the C
				// compile before we got here, so skip rather than reject.
				if debug {
					fmt.Fprintf(os.Stderr, "runcache: skipping unresolved include %q from %s\n", inc, abs)
				}
				continue
			}
			if depth < 16 && !scanHeader(resolved, depth+1) {
				return false
			}
		}
		return true
	}

	for _, p := range collectPackages(pkg, imports) {
		for i := range p.Files {
			file := &p.Files[i]
			if !addFile(file.Path) || !addDir(filepath.Dir(file.Path)) {
				return nil, nil, false
			}
			if file.AST == nil {
				continue
			}
			for _, child := range file.AST.Children {
				if child.Type != ahoy.NODE_IMPORT_STATEMENT || !strings.HasSuffix(child.Value, ".h") {
					continue
				}
				header, ok := resolveFastRunHeader(file.Path, child.Value)
				if !ok || !scanHeader(header, 0) {
					return nil, nil, false
				}
			}
		}
	}

	fileList := make([]fastRunFileStamp, 0, len(files))
	for _, stamp := range files {
		fileList = append(fileList, stamp)
	}
	sort.Slice(fileList, func(i, j int) bool { return fileList[i].Path < fileList[j].Path })
	dirList := make([]fastRunDirStamp, 0, len(dirs))
	for _, stamp := range dirs {
		dirList = append(dirList, stamp)
	}
	sort.Slice(dirList, func(i, j int) bool { return dirList[i].Path < dirList[j].Path })
	return fileList, dirList, true
}

func resolveFastRunHeader(fromFile, importVal string) (string, bool) {
	candidates := []string{absFromFile(fromFile, importVal)}
	if !filepath.IsAbs(importVal) && !strings.HasPrefix(importVal, "./") && !strings.HasPrefix(importVal, "../") {
		candidates = append(candidates,
			filepath.Join("/usr/include", importVal),
			filepath.Join("/usr/local/include", importVal),
			filepath.Join("/usr/include/x86_64-linux-gnu", importVal),
		)
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			abs, err := filepath.Abs(candidate)
			if err == nil {
				return abs, true
			}
		}
	}
	return "", false
}

func parseFastRunInclude(line string) (path string, angle bool, ok bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "#") {
		return "", false, false
	}
	rest := strings.TrimSpace(line[1:])
	if !strings.HasPrefix(rest, "include") {
		return "", false, false
	}
	rest = strings.TrimSpace(rest[len("include"):])
	if len(rest) < 3 {
		return "", false, false
	}
	switch rest[0] {
	case '"':
		if end := strings.IndexByte(rest[1:], '"'); end >= 0 {
			return rest[1 : 1+end], false, true
		}
	case '<':
		if end := strings.IndexByte(rest[1:], '>'); end >= 0 {
			return rest[1 : 1+end], true, true
		}
	}
	return "", false, false
}

func resolveFastRunInclude(name, currentDir string, includeDirs []string, angle bool) (string, bool) {
	var candidates []string
	if !angle {
		candidates = append(candidates, filepath.Join(currentDir, name))
	}
	for _, dir := range includeDirs {
		candidates = append(candidates, filepath.Join(dir, name))
	}
	if angle {
		candidates = append(candidates,
			filepath.Join("/usr/include", name),
			filepath.Join("/usr/local/include", name),
			filepath.Join("/usr/include/x86_64-linux-gnu", name),
		)
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			abs, err := filepath.Abs(candidate)
			if err == nil {
				return abs, true
			}
		}
	}
	return "", false
}

func fastRunStampsMatch(files []fastRunFileStamp) bool {
	for _, stamp := range files {
		info, err := os.Stat(stamp.Path)
		if err != nil || info.IsDir() || info.Size() != stamp.Size || info.ModTime().UnixNano() != stamp.ModTime {
			return false
		}
		// Timestamps and size are a cheap rejection path, not an identity.
		// A content change that preserves both (build tools, rsync, git) must
		// invalidate the cached executable.
		if stamp.Checksum == "" {
			return false // manifests written before checksums were added
		}
		content, err := os.ReadFile(stamp.Path)
		if err != nil || computeChecksum(string(content)) != stamp.Checksum {
			return false
		}
	}
	return true
}

func fastRunDirsMatch(dirs []fastRunDirStamp) bool {
	for _, stamp := range dirs {
		info, err := os.Stat(stamp.Path)
		if err != nil || !info.IsDir() || info.ModTime().UnixNano() != stamp.ModTime {
			return false
		}
	}
	return true
}

func fastRunOutput(sourceFile, outputName, outputDir string) (string, string) {
	baseName := filepath.Base(sourceFile)
	baseName = strings.TrimSuffix(baseName, filepath.Ext(baseName))
	if outputName != "" {
		baseName = filepath.Base(outputName)
	}
	if outputDir == "" {
		outputDir = "output"
		sourceDir := filepath.Dir(sourceFile)
		if strings.Contains(sourceDir, "test/input") || strings.Contains(sourceDir, "test\\input") {
			outputDir = filepath.Join(filepath.Dir(filepath.Dir(sourceDir)), "test", "output")
		}
	}
	return outputDir, baseName
}

func copyFastRunFile(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	if dir := filepath.Dir(to); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		return err
	}
	if err := dst.Close(); err != nil {
		return err
	}
	return os.Chmod(to, 0755)
}

// pruneFastRunCache keeps the current manifest/exe plus two previous runs per
// program, so changing a flag a few times does not grow the cache unbounded.
func pruneFastRunCache(program, keepPrefix string) {
	base := codegenCacheDir(program)
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	type runEntry struct {
		name    string
		modTime int64
	}
	var runs []runEntry
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "run-") {
			continue
		}
		name := entry.Name()
		info, err := entry.Info()
		if err != nil {
			continue
		}
		runs = append(runs, runEntry{name: name, modTime: info.ModTime().UnixNano()})
	}
	if len(runs) <= 6 { // current manifest+exe plus two older pairs
		return
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].modTime > runs[j].modTime })
	kept := 0
	for _, run := range runs {
		if strings.HasPrefix(run.name, keepPrefix) {
			continue
		}
		if kept < 4 {
			kept++
			continue
		}
		_ = os.Remove(filepath.Join(base, run.name))
	}
}
