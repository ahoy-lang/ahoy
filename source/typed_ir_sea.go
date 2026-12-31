package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	ahoy "ahoy"
	sea "ccompiler"

	"ahoy/source/internal/typedir"
)

// isSEAIRBackendName reports whether the CLI selected the Sea native backend.
func isSEAIRBackendName(name string) bool { return name == "sea" }

// runTypedIRSEABackend lowers and optimizes the program with the normal typed-IR
// pipeline, emits its C11 translation unit in memory, and compiles that text
// with the imported Sea C compiler. No generated .c file is written and no
// ccompiler subprocess is started. TCC remains the default C compiler; this is
// an opt-in backend for -typed-ir.
func runTypedIRSEABackend(ast *ahoy.ASTNode, sourceFile string, packageASTs []*ahoy.ASTNode, defines []string, run bool, outputOverride string) error {
	typedir.SetDefines(defines)

	programName := getQuickProgramName(sourceFile)
	if programName == "" {
		programName = strings.TrimSuffix(filepath.Base(sourceFile), ".ahoy")
	}
	genProgram := codegenCacheProgramName(programName, sourceFile, "")
	context := strings.Join(defines, ",")

	program, err := buildTypedIRProgramWithCache(ast, sourceFile,
		typedIRLowerCache(genProgram, context, true), packageASTs)
	if err != nil {
		return err
	}
	_, files, err := emitTypedIRCWithCache(program,
		typedIRFunctionCache(genProgram, context, true))
	if err != nil {
		return err
	}
	cCode := files["main.c"]
	if cCode == "" {
		return fmt.Errorf("typed IR emitted an empty translation unit")
	}
	outputDir := typedIROutputDir(sourceFile, outputOverride)
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return err
	}
	base := strings.TrimSuffix(filepath.Base(sourceFile), ".ahoy")
	// The virtual source path makes quoted includes resolve exactly as they
	// would for a generated C file sitting in the output directory.
	virtualC := filepath.Join(outputDir, base+"_sea_unity.c")
	exe := filepath.Join(outputDir, base)

	// AHOY_SEA_SP=0 falls back to Sea's classic pipeline; AHOY_SEA_TOKEN=1
	// selects the token-stream backend. Both are useful for diagnosing a C
	// construct the fast single-pass parser rejects.
	singlePass := os.Getenv("AHOY_SEA_SP") != "0" && os.Getenv("AHOY_SEA_TOKEN") == ""
	tokenPass := os.Getenv("AHOY_SEA_TOKEN") != ""
	opts := sea.Options{
		SourceFile:      virtualC,
		Defines:         defines,
		SinglePass:      singlePass,
		TokenPass:       tokenPass,
		FunctionCache:   os.Getenv("SEA_FNCACHE") != "0",
		HeaderCache:     os.Getenv("SEA_NO_HEADER_CACHE") == "",
		ProgressFile:    os.Getenv("SEA_PROGRESS_FILE"),
		NoDefaultRaylib: true,
		IncludePaths:    seaIncludePaths(sourceFile),
		Libraries:       seaLibraries(sourceFile),
	}
	// The C11 emitter writes quoted includes relative to the home directory,
	// not to the virtual unity path. Sea resolves quoted includes relative to
	// SourceFile, so rewrite them to absolute paths it can always find.
	cCode = resolveSeaIncludes(cCode, sourceFile)
	if dump := os.Getenv("AHOY_SEA_DUMP_C"); dump != "" {
		_ = os.WriteFile(dump, []byte(cCode), 0o644)
	}
	if err := sea.CompileToExecutable(cCode, exe, opts); err != nil {
		return fmt.Errorf("sea: %w", err)
	}
	fmt.Printf("✓ Compiled typed IR with Sea: %s\n", exe)
	if !run {
		return nil
	}
	cmd := exec.Command(exe)
	cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
	return cmd.Run()
}

// seaIncludePaths returns include roots for the Ahoy project containing
// sourceFile. Both quoted and angle includes in generated C depend on them.
func seaIncludePaths(sourceFile string) []string {
	abs, err := filepath.Abs(sourceFile)
	if err != nil {
		abs = sourceFile
	}
	dir := filepath.Dir(abs)
	home, _ := os.UserHomeDir()
	candidates := []string{dir}
	for i := 0; i < 3; i++ {
		dir = filepath.Dir(dir)
		candidates = append(candidates, dir)
	}
	for _, root := range candidates {
		for _, sub := range []string{
			"repos", "repos/raylib/src", "repos/box2d/include",
			"repos/box3d/include", "repos/SDL3/include",
			"ahoy/repos/raylib/src", "ahoy/repos/box2d/include",
			"ahoy/repos/box3d/include", "ahoy/repos/SDL3/include",
		} {
			candidates = append(candidates, filepath.Join(root, sub))
		}
	}
	if home != "" {
		candidates = append(candidates, home)
	}
	seen := map[string]bool{}
	out := []string{}
	for _, p := range candidates {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// seaLibraries returns the static libraries Atoy's generated C links against.
// Missing optional libraries are skipped so self-contained programs still
// build without the engine checkout.
func seaLibraries(sourceFile string) []string {
	abs, _ := filepath.Abs(sourceFile)
	dir := filepath.Dir(abs)
	roots := []string{dir}
	for i := 0; i < 3; i++ {
		dir = filepath.Dir(dir)
		roots = append(roots, dir)
	}
	libs := []string{}
	appendIfExists := func(paths ...string) {
		for _, p := range paths {
			if _, err := os.Stat(p); err == nil {
				libs = append(libs, p)
				return
			}
		}
	}
	needsX11 := false
	for _, rel := range []string{
		"repos/raylib/src/libraylib.a",
		"ahoy/repos/raylib/src/libraylib.a",
		"repos/SDL3/build/libSDL3.a",
		"repos/box2d/lib/linux/libbox2d.a",
		"repos/box3d/lib/linux/libbox3d.a",
	} {
		for _, base := range roots {
			before := len(libs)
			appendIfExists(filepath.Join(base, rel))
			if len(libs) > before && (strings.Contains(rel, "raylib") || strings.Contains(rel, "SDL3")) {
				needsX11 = true
			}
		}
	}
	libs = append(libs, "-lm", "-lpthread", "-ldl", "-lrt")
	if needsX11 {
		// Probed engine graphics libraries pull X11 at link time; plain
		// programs must not require X11 development packages on the host.
		libs = append(libs, "-lX11", "-lXext", "-lXrandr", "-lXcursor", "-lXi", "-lXinerama", "-lXxf86vm", "-lXfixes")
	}
	return libs
}

// resolveSeaIncludes normalizes quoted #include paths to absolute paths and
// removes duplicate include lines. The typed-IR emitter may write either a
// path relative to the home root or an already-absolute path depending on
// whether the translation unit came from the emitter cache.
func resolveSeaIncludes(src, sourceFile string) string {
	lines := strings.Split(src, "\n")
	abs, _ := filepath.Abs(sourceFile)
	bases := []string{"/"}
	if home, err := os.UserHomeDir(); err == nil {
		bases = append([]string{home}, bases...)
	}
	bases = append(bases, filepath.Dir(abs))
	seen := map[string]bool{}
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if !strings.HasPrefix(trim, "#include") {
			kept = append(kept, line)
			continue
		}
		key := trim
		if strings.HasPrefix(trim, "#include \"") && strings.HasSuffix(trim, "\"") {
			path := strings.TrimSuffix(strings.TrimPrefix(trim, "#include \""), "\"")
			if filepath.IsAbs(path) {
				key = filepath.Clean(path)
			} else {
				candidate := path
				for strings.HasPrefix(candidate, "../") {
					candidate = strings.TrimPrefix(candidate, "../")
				}
				for _, base := range bases {
					for _, try := range []string{filepath.Join(base, candidate), filepath.Join(base, path)} {
						if _, err := os.Stat(try); err == nil {
							candidate = try
							break
						}
					}
					if filepath.IsAbs(candidate) {
						break
					}
				}
				if filepath.IsAbs(candidate) {
					key = filepath.Clean(candidate)
					line = "#include \"" + key + "\""
				}
			}
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}
