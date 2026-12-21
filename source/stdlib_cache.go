package main

import (
	"crypto/md5"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

var (
	stdlibExtractOnce sync.Once
	stdlibPath        string
	stdlibErr         error
)

// GetStdlibPath returns the path to the ahoy_stdlib.c file in cache
// DEPRECATED: This is kept for backward compatibility but no longer generates the file
func GetStdlibPath() (string, error) {
	stdlibExtractOnce.Do(func() {
		cacheDir, err := os.UserCacheDir()
		if err != nil {
			homeDir, err := os.UserHomeDir()
			if err != nil {
				stdlibErr = fmt.Errorf("cannot find cache or home directory: %w", err)
				return
			}
			cacheDir = filepath.Join(homeDir, ".cache")
		}

		ahoyDir := filepath.Join(cacheDir, "ahoy")
		stdlibPath = filepath.Join(ahoyDir, "ahoy_stdlib.c")

		// No longer generate .c file - only .ahoy file is used
	})

	return stdlibPath, stdlibErr
}

// generateStdlibCFile generates the ahoy_stdlib.c content from stdlib definitions
// Uses C syntax with special comment markers for LSP
func generateStdlibCFile() string {
	var sb strings.Builder

	sb.WriteString(`/*
 * =============================================================================
 * AHOY STANDARD LIBRARY - Built-in Functions and Methods
 * =============================================================================
 * This file documents all built-in functions and methods available in Ahoy.
 * It is used by the LSP for goto definition, hover documentation, and autocomplete.
 * 
 * Comment format (multiline C comments):
 *   @ function_name |param:type, ...| return_type:
 *   ? Description of the function
 *   return [default_value]
 *   $
 * =============================================================================
 */

#ifndef AHOY_STDLIB_H
#define AHOY_STDLIB_H

#include <stdlib.h>
#include <string.h>
#include <stdio.h>
#include <stdbool.h>
#include <ctype.h>
#include <time.h>
#include <regex.h>

`)

	// Array Methods
	sb.WriteString("/* =============================================================================\n")
	sb.WriteString(" * ARRAY METHODS\n")
	sb.WriteString(" * ============================================================================= */\n\n")

	arrayKeys := make([]string, 0, len(ArrayMethods))
	for k := range ArrayMethods {
		arrayKeys = append(arrayKeys, k)
	}
	sort.Strings(arrayKeys)

	for _, key := range arrayKeys {
		method := ArrayMethods[key]
		writeCMethodDoc(&sb, method)
	}

	// Dictionary Methods
	sb.WriteString("/* =============================================================================\n")
	sb.WriteString(" * DICTIONARY METHODS\n")
	sb.WriteString(" * ============================================================================= */\n\n")

	dictKeys := make([]string, 0, len(DictMethods))
	for k := range DictMethods {
		dictKeys = append(dictKeys, k)
	}
	sort.Strings(dictKeys)

	for _, key := range dictKeys {
		method := DictMethods[key]
		writeCMethodDoc(&sb, method)
	}

	// String Methods
	sb.WriteString("/* =============================================================================\n")
	sb.WriteString(" * STRING METHODS\n")
	sb.WriteString(" * ============================================================================= */\n\n")

	stringKeys := make([]string, 0, len(StringMethods))
	for k := range StringMethods {
		stringKeys = append(stringKeys, k)
	}
	sort.Strings(stringKeys)

	for _, key := range stringKeys {
		method := StringMethods[key]
		writeCMethodDoc(&sb, method)
	}

	// Built-in Functions
	sb.WriteString("/* =============================================================================\n")
	sb.WriteString(" * BUILT-IN FUNCTIONS\n")
	sb.WriteString(" * ============================================================================= */\n\n")

	builtinKeys := make([]string, 0, len(BuiltinFuncs))
	for k := range BuiltinFuncs {
		builtinKeys = append(builtinKeys, k)
	}
	sort.Strings(builtinKeys)

	for _, key := range builtinKeys {
		fn := BuiltinFuncs[key]
		writeCMethodDoc(&sb, fn)
	}

	// Most builtins have no StdlibFunc.Code: their C is emitted on demand
	// by codegen.go. Re-run those emitters into a private buffer and append
	// the real bodies here, with markers so the LSP can jump to them.
	sb.WriteString("/* =============================================================================\n")
	sb.WriteString(" * ON-DEMAND C HELPERS (emitted by codegen for programs that call them)\n")
	sb.WriteString(" * ============================================================================= */\n\n")
	sb.WriteString(annotateCHelpers(generatedHelpersForReference()))

	sb.WriteString("/* =============================================================================\n")
	sb.WriteString(" * END OF AHOY STANDARD LIBRARY\n")
	sb.WriteString(" * ============================================================================= */\n\n")
	sb.WriteString("#endif /* AHOY_STDLIB_H */\n")

	return sb.String()
}

// Names passed to the codegen helper emitters when building the C reference.
// Every builtin the compiler can emit on demand is included so F12 reaches
// the real implementation instead of a stub in the .ahoy signature file.
var referenceFSBuiltins = []string{
	"path_join", "path_parent", "path_name", "path_ends_with", "str_hash",
	"fs_exists", "fs_is_dir", "fs_mkdir", "fs_mkdirp", "fs_write",
	"fs_remove", "fs_copy", "fs_rename", "fs_list", "fs_mtime",
	"fs_read_text", "fs_read_bytes", "fs_write_bytes", "exec_capture",
	"bytes_to_string", "string_to_bytes", "shell_quote", "clipboard_set",
	"env_get", "ptr_u8_at", "ptr_set_u8", "ptr_i32_at", "ptr_set_i32",
	"ptr_f32_at", "ptr_set_f32", "ptr_str_at",
	"ptr_i16_at", "ptr_set_i16", "ptr_u16_at", "ptr_set_u16", "ptr_u32_at", "ptr_set_u32",
	"ptr_i64_at", "ptr_set_i64", "ptr_u64_at", "ptr_set_u64", "ptr_f64_at", "ptr_set_f64",
	"clock_string", "clock_ms", "cwd", "exe_dir",
	"spawn_detached", "pid_alive", "proc_kill", "open_folder",
	"argc", "argv",
	"compiler_arena", "arena_new", "arena_alloc", "arena_calloc",
	"arena_realloc", "arena_reset", "arena_destroy", "arena_mark",
	"arena_rewind", "arena_high_water",
	"flags_str", "flags_int", "flags_bool", "flags_float", "flags_parse",
	"flags_get_str", "flags_get_int", "flags_get_bool", "flags_get_float",
	"flags_arg", "flags_narg", "flags_args", "flags_usage",
}

var referenceMathBuiltins = []string{
	"abs", "min", "max", "clamp", "lerp", "sign", "floor", "ceil",
	"round", "sqrt", "pow", "hypot", "mod", "sin", "cos", "tan",
	"asin", "acos", "atan", "atan2", "fmod", "ln", "exp",
	"rect_contains", "rect_intersects",
}

var referenceSBBuiltins = []string{
	"sb_new", "sb_add", "sb_add_int", "sb_add_float", "sb_text",
	"sb_length", "sb_clear", "sb_free", "sb_save",
}

func boolSet(names []string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, name := range names {
		m[name] = true
	}
	return m
}

// generatedHelpersForReference reuses the exact emitters that build real
// programs, so the C reference cannot drift from what ahoy-bin generates.
func generatedHelpersForReference() string {
	gen := &CodeGenerator{
		includes:        make(map[string]bool),
		orderedIncludes: []string{},
		stringMethods:   make(map[string]bool),
		fsBuiltins:      boolSet(referenceFSBuiltins),
		mathBuiltins:    boolSet(referenceMathBuiltins),
		sbBuiltins:      boolSet(referenceSBBuiltins),
	}
	gen.writeMathHelperFunctions()
	gen.writeFsStdlibHelpers()
	gen.writeArenaStdlibHelpers()
	gen.writeFlagsStdlibHelpers()
	gen.writeSbStdlibHelpers()
	return gen.funcDecls.String()
}

var cHelperDefinitionRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*[ \t*]*ahoy_[A-Za-z0-9_]+[ \t]*\(`)

// annotateCHelpers inserts LSP markers before each emitted C function so a
// builtin like fs_list or flags_parse can resolve to its real body.
func annotateCHelpers(src string) string {
	lines := strings.Split(src, "\n")
	var out strings.Builder
	for _, line := range lines {
		if cHelperDefinitionRE.MatchString(line) {
			name := cHelperCanonical(line)
			if name != "" {
				out.WriteString("/*\n * @ ")
				out.WriteString(name)
				out.WriteString(" || do\n */\n")
			}
		}
		out.WriteString(line)
		out.WriteString("\n")
	}
	return out.String()
}

func cHelperCanonical(line string) string {
	// Function name is the identifier directly before the parameter list.
	open := strings.IndexByte(line, '(')
	if open < 0 {
		return ""
	}
	before := strings.TrimSpace(line[:open])
	start := strings.LastIndexAny(before, " \t*")
	name := strings.TrimSpace(before[start+1:])
	switch {
	case strings.HasPrefix(name, "ahoy_std_"):
		return strings.TrimPrefix(name, "ahoy_std_")
	case strings.HasPrefix(name, "ahoy_array_"):
		return "array." + strings.TrimPrefix(name, "ahoy_array_")
	case strings.HasPrefix(name, "ahoy_dict_"):
		return "dict." + strings.TrimPrefix(name, "ahoy_dict_")
	case strings.HasPrefix(name, "ahoy_string_"):
		return "string." + strings.TrimPrefix(name, "ahoy_string_")
	case strings.HasPrefix(name, "ahoy_"):
		return strings.TrimPrefix(name, "ahoy_")
	}
	return ""
}

func writeCMethodDoc(sb *strings.Builder, method StdlibFunc) {
	// Write method signature in Ahoy format using multiline C comment
	funcName := fmt.Sprintf("%s_%s", method.Category, method.MethodName)
	if method.Category == "builtin" {
		funcName = method.MethodName
	}

	sb.WriteString("/*\n")
	sb.WriteString(" * @ ")
	sb.WriteString(funcName)
	sb.WriteString(" |")
	sb.WriteString(method.Params)
	sb.WriteString("| ")
	sb.WriteString(method.ReturnType)
	sb.WriteString(" do\n")
	sb.WriteString(" * ? ")
	sb.WriteString(method.Doc)
	sb.WriteString("\n")

	// Write return statement marker based on return type
	switch method.ReturnType {
	case "void":
		sb.WriteString(" * return\n")
	case "int":
		sb.WriteString(" * return 0\n")
	case "bool":
		sb.WriteString(" * return false\n")
	case "string":
		sb.WriteString(" * return \"\"\n")
	case "array", "array[string]":
		sb.WriteString(" * return []\n")
	case "dict":
		sb.WriteString(" * return <>\n")
	case "any":
		sb.WriteString(" * return 0\n")
	default:
		if strings.HasPrefix(method.ReturnType, "array") {
			sb.WriteString(" * return []\n")
		} else {
			sb.WriteString(" * return\n")
		}
	}
	sb.WriteString(" * $\n")
	sb.WriteString(" */\n")

	// Write actual C implementation
	if method.Code != "" {
		sb.WriteString(method.Code)
	} else {
		// For builtins without code, write a stub
		sb.WriteString("/* ")
		sb.WriteString(funcName)
		sb.WriteString(" is a compiler builtin */\n")
	}
	sb.WriteString("\n")
}

// stdlibCacheVersion is bumped when the generated stdlib reference changes.
// The compiler runs on every debug build, so writing and hashing the 41KB
// reference each time was pure repeated cost. A sidecar version file lets a
// steady-state build skip the generation entirely; bump this when stdlib.go's
// definitions change so the LSP's copy is refreshed.
const stdlibCacheVersion = "8"

// EnsureStdlibExists ensures the stdlib file exists in cache
// This should be called during compiler initialization
func EnsureStdlibExists() error {
	_, err := GetStdlibPath()
	if err != nil {
		return err
	}

	// Also generate the .ahoy file for LSP
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		homeDir, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		cacheDir = filepath.Join(homeDir, ".cache")
	}

	ahoyDir := filepath.Join(cacheDir, "ahoy")
	ahoyFilePath := filepath.Join(ahoyDir, "ahoy_stdlib.ahoy")
	cFilePath := filepath.Join(ahoyDir, "ahoy_stdlib.c")
	versionPath := filepath.Join(ahoyDir, "ahoy_stdlib.version")

	if err := os.MkdirAll(ahoyDir, 0755); err != nil {
		return fmt.Errorf("failed to create stdlib cache dir: %w", err)
	}

	// Steady state: both files and the version marker are present. Avoid
	// generating the references and hashing them on every compile.
	if v, err := os.ReadFile(versionPath); err == nil && strings.TrimSpace(string(v)) == stdlibCacheVersion {
		if fi, err := os.Stat(ahoyFilePath); err == nil && fi.Size() > 0 {
			if fc, err := os.Stat(cFilePath); err == nil && fc.Size() > 0 {
				return nil
			}
		}
	}

	// Generate .ahoy content
	ahoyContent := GenerateStdlibAhoyFile()
	newChecksum := md5.Sum([]byte(ahoyContent))

	// Check if both files exist with the expected content. The C reference is
	// documentation only (never compiled); it carries the actual C bodies for
	// the functions whose implementation lives in the stdlib registry, so the
	// LSP can jump to real code instead of a signature line.
	cContent := generateStdlibCFile()
	cChecksum := md5.Sum([]byte(cContent))
	if existingContent, err := os.ReadFile(ahoyFilePath); err == nil {
		if existingC, err := os.ReadFile(cFilePath); err == nil {
			if md5.Sum(existingContent) == newChecksum && md5.Sum(existingC) == cChecksum {
				_ = os.WriteFile(versionPath, []byte(stdlibCacheVersion+"\n"), 0644)
				return nil // Already up to date
			}
		}
	}

	if err := os.WriteFile(ahoyFilePath, []byte(ahoyContent), 0644); err != nil {
		return fmt.Errorf("failed to write stdlib .ahoy file: %w", err)
	}
	if err := os.WriteFile(cFilePath, []byte(cContent), 0644); err != nil {
		return fmt.Errorf("failed to write stdlib C reference file: %w", err)
	}
	if err := os.WriteFile(versionPath, []byte(stdlibCacheVersion+"\n"), 0644); err != nil {
		return fmt.Errorf("failed to write stdlib version marker: %w", err)
	}

	return nil
}

// GetStdlibChecksum returns the MD5 checksum of the current stdlib content
func GetStdlibChecksum() string {
	content := generateStdlibCFile()
	checksum := md5.Sum([]byte(content))
	return fmt.Sprintf("%x", checksum)
}
