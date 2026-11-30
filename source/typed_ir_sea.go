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
	// Sea skips most system headers and does not yet model every type from
	// imported project headers. Fail explicitly instead of surfacing an opaque
	// parser error from inside the C compiler.
	if strings.Contains(cCode, "#include \"") {
		return fmt.Errorf("typed-ir-backend=sea does not support programs with imported C headers yet; use -typed-ir-backend c11")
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
		IncludePaths:    seaIncludePaths(filepath.Dir(sourceFile)),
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

// seaIncludePaths mirrors the include roots the Sea CLI uses for Bell builds,
// resolved relative to the Ahoy source directory so -sea stays self-contained.
func seaIncludePaths(sourceDir string) []string {
	paths := []string{sourceDir}
	for _, p := range []string{
		"repos",
		"repos/raylib/src",
		"repos/box2d/include",
		"repos/box3d/include",
		"repos/SDL3/include",
	} {
		paths = append(paths, filepath.Join(sourceDir, p))
	}
	return paths
}
