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

func isWASMIRBackendName(name string) bool { return name == "wasm" || name == "wasm-ir" }

const wasmRunnerJS = `const fs = require('fs');
const bytes = fs.readFileSync(process.argv[2]);
const lines = [];
const imports = { env: {
  print_i32: (v) => lines.push(String(v)),
  print_f64: (v) => lines.push(String(v)),
  print_bool: (v) => lines.push(v ? "true" : "false"),
  print_str: (ptr, len) => lines.push(new TextDecoder().decode(new Uint8Array(memory.buffer, ptr, len))),
  ahoy_crash: (ptr, len) => { throw new Error("WASM crash: " + new TextDecoder().decode(new Uint8Array(inst.exports.memory.buffer, ptr, len))); }
}};
const mod = new WebAssembly.Module(bytes);
const inst = new WebAssembly.Instance(mod, imports);
const memory = inst.exports.memory;
inst.exports.main();
process.stdout.write(lines.join("\n") + "\n");
`

// runTypedIRWASMBackend emits a WebAssembly module from the same lowered,
// optimized and verified typed IR used by the C11 backend, plus a small Node
// runner wiring the print imports. It is opt-in and does not touch legacy C.
func runTypedIRWASMBackend(ast *ahoy.ASTNode, sourceFile string, packageASTs []*ahoy.ASTNode, defines []string, run bool, outputOverride string) error {
	backend, err := typedir.BackendByName("wasm")
	if err != nil {
		return err
	}
	typedir.SetDefines(defines)
	program, err := buildTypedIRProgram(ast, sourceFile, packageASTs)
	if err != nil {
		return err
	}
	module, err := backend.Emit(program)
	if err != nil {
		return err
	}
	outputDir := typedIROutputDir(sourceFile, outputOverride)
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return err
	}
	base := strings.TrimSuffix(filepath.Base(sourceFile), ".ahoy")
	wasmPath := filepath.Join(outputDir, base+".wasm")
	jsPath := filepath.Join(outputDir, base+".js")
	if err := os.WriteFile(wasmPath, module, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(jsPath, []byte(wasmRunnerJS), 0o644); err != nil {
		return err
	}
	fmt.Printf("✓ Generated WASM module: %s\n", wasmPath)
	if !run {
		return nil
	}
	node, err := exec.LookPath("node")
	if err != nil {
		return fmt.Errorf("-typed-ir-backend=wasm -r needs node on PATH: %w", err)
	}
	cmd := exec.Command(node, jsPath, wasmPath)
	cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
	return cmd.Run()
}
