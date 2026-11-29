package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	ahoy "ahoy"

	"ahoy/source/internal/typedir"
)

func isLLVMIRBackendName(name string) bool {
	return name == "llvm" || name == "llvm-ir"
}

func typedIROutputDir(sourceFile, override string) string {
	if override != "" {
		return override
	}
	sourceDir := filepath.Dir(sourceFile)
	if strings.Contains(sourceDir, "test/input") || strings.Contains(sourceDir, "test\\input") {
		return filepath.Join(filepath.Dir(filepath.Dir(sourceDir)), "test", "output")
	}
	return "output"
}

// runTypedIRLLVMBackend emits LLVM IR from the same lowered, optimized and
// verified typed IR used by the C11 backend. It is an isolated opt-in path:
// no generated C, no unity build and no C compiler are involved.
func runTypedIRLLVMBackend(ast *ahoy.ASTNode, sourceFile string, packageASTs []*ahoy.ASTNode, defines []string, run bool, outputOverride string) error {
	backend, err := typedir.BackendByName("llvm-ir")
	if err != nil {
		return err
	}
	typedir.SetDefines(defines)
	program, err := typedir.Build(ast, sourceFile, packageASTs...)
	if err != nil {
		return err
	}
	typedir.Optimize(program)
	data, err := backend.Emit(program)
	if err != nil {
		return err
	}
	outputDir := typedIROutputDir(sourceFile, outputOverride)
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return err
	}
	base := strings.TrimSuffix(filepath.Base(sourceFile), ".ahoy")
	irPath := filepath.Join(outputDir, base+".ll")
	if err := os.WriteFile(irPath, data, 0o644); err != nil {
		return err
	}
	fmt.Printf("✓ Generated LLVM IR: %s\n", irPath)
	if !run {
		return nil
	}
	clang, err := exec.LookPath("clang")
	if err != nil {
		return fmt.Errorf("-typed-ir-backend=llvm-ir -r needs clang on PATH: %w", err)
	}
	exe := filepath.Join(outputDir, base)
	cmd := exec.Command(clang, "-O0", irPath, "-o", exe, "-lm")
	cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("clang: %w", err)
	}
	runCmd := exec.Command(exe)
	runCmd.Stdout, runCmd.Stderr, runCmd.Stdin = os.Stdout, os.Stderr, os.Stdin
	return runCmd.Run()
}
