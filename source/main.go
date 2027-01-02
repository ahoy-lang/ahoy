package main

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"ahoy"

	"ahoy/source/internal/typedir"

	"github.com/fsnotify/fsnotify"
)

// raceDetector is set by the -race CLI flag. It forces a gcc/clang build
// with ThreadSanitizer so data races in concurrent Ahoy programs (including
// races that pass through FFI) are reported with stack traces.
var raceDetector bool

// profileProgram is set by -profile. The flag forces a gcc/clang -pg build
// and a flat gprof report after the run; normal builds never link the
// profiler, so they pay nothing.
var profileProgram bool

// debugInfo forces a DWARF-capable C compiler and frame-pointer-preserving
// debug build so gdb/lldb can use the generated #line directives.
var debugInfo bool

// currentCallTarget is the -call entry override. It is applied to the merged
// AST after the normal source fingerprint is computed, so the codegen cache
// key must include it explicitly or a cached main() would be reused for a
// function-run build.
var currentCallTarget string

// concurrentProgram is set after codegen when the program contains spawns.
// Even debug builds then prefer gcc/clang/MSVC over TCC: TCC has no TLS, so
// per-worker arena pointers would alias the main thread's and corrupt memory.
var concurrentProgram bool

// hasConcurrentCall reports whether generated C actually *calls* a threaded
// helper. The runtime declares and defines these helpers in every build, so a
// plain strings.Contains would mark every program concurrent and force gcc for
// debug builds. A call is a statement starting a line with the helper name;
// declarations/definitions start with a return type (`void*`, `void`, `int`).
func hasConcurrentCall(content string) bool {
	for _, line := range strings.Split(content, "\n") {
		t := strings.TrimLeft(line, " \t")
		for _, name := range []string{"ahoy_go_submit(", "ahoy_parloop(", "ahoy_parloop_retry("} {
			if strings.HasPrefix(t, name) {
				return true
			}
			// A call can sit inside a statement expression:
			// `__result = ahoy_parloop_retry(...)`. The declarations and
			// definitions still start with a return type, so this is a
			// call-site signal, not a mention.
			if strings.Contains(t, "= "+name) || strings.Contains(t, "return "+name) {
				return true
			}
		}
	}
	return false
}

// editionDefine validates an edition tag and returns the -D name exposed to
// `when` blocks. Editions use the same dated YYYY-MM scheme as dev-* releases.
func editionDefine(edition string) (string, error) {
	if edition == "legacy" {
		return "AHOY_EDITION_LEGACY", nil
	}
	known := map[string]bool{"2026-11": true}
	parts := strings.Split(edition, "-")
	valid := len(parts) == 2 && len(parts[0]) == 4 && len(parts[1]) == 2
	if valid {
		_, yearErr := strconv.Atoi(parts[0])
		month, monthErr := strconv.Atoi(parts[1])
		valid = yearErr == nil && monthErr == nil && month >= 1 && month <= 12
	}
	if !valid || !known[edition] {
		return "", fmt.Errorf("unknown language edition %q; known editions: legacy, 2026-11", edition)
	}
	return "AHOY_EDITION_" + strings.ReplaceAll(edition, "-", "_"), nil
}

// releaseArchArgs returns the host release codegen defaults: a conservative
// x86-64-v2 baseline (SSE4.2/POPCNT, no AVX requirement). LTO is opt-in via
// AHOY_LTO=1 because a whole-program LTO link takes tens of seconds on large
// games (the editor's 116 TUs spent ~31 s in every cached release link); the
// ordinary -O3 object link is sub-second. AHOY_MARCH=none disables the arch
// flag, AHOY_MARCH=<gcc -march> overrides it.
func releaseArchArgs() []string {
	out := []string{}
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		march := os.Getenv("AHOY_MARCH")
		if march == "" {
			march = "x86-64-v2"
		}
		if march != "none" && march != "0" {
			out = append(out, "-march="+march)
		}
	}
	lto := os.Getenv("AHOY_LTO")
	if lto == "1" || lto == "on" || lto == "true" || lto == "auto" {
		out = append(out, "-flto=auto")
	}
	return out
}

// findCompiler finds the appropriate C compiler based on mode and OS
// Returns: compiler path, args, isOptimized, error
func findCompiler(releaseMode bool, debugMode bool, executablePath string) (string, []string, bool, error) {
	if profileProgram {
		// gprof needs gcc/clang -pg; TCC has no profiling hooks. The flag is
		// opt-in, so ordinary tcc debug builds are untouched.
		args := []string{"-pg", "-O0", "-g", "-fno-inline", "-fno-omit-frame-pointer",
			"-Wno-parentheses-equality", "-Wno-unused-function",
			"-Wno-unused-variable", "-Wno-incompatible-pointer-types-discards-qualifiers",
			"-Wno-unused-but-set-variable"}
		if gccPath, err := exec.LookPath("gcc"); err == nil {
			return gccPath, args, true, nil
		}
		if clangPath, err := exec.LookPath("clang"); err == nil {
			return clangPath, args, true, nil
		}
		return "", nil, false, fmt.Errorf("-profile requires gcc or clang with -pg/gprof support; install one or drop -profile")
	}
	if raceDetector {
		raceArgs := []string{"-fsanitize=thread", "-g", "-O1",
			"-Wno-parentheses-equality", "-Wno-unused-function",
			"-Wno-unused-variable", "-Wno-unused-but-set-variable"}
		if gccPath, err := exec.LookPath("gcc"); err == nil {
			return gccPath, raceArgs, true, nil
		}
		if clangPath, err := exec.LookPath("clang"); err == nil {
			return clangPath, raceArgs, true, nil
		}
		return "", nil, false, fmt.Errorf("-race requires gcc or clang with ThreadSanitizer support (libtsan); install one or drop -race")
	}
	if debugInfo && !releaseMode && !debugMode {
		args := []string{"-g", "-O0", "-fno-omit-frame-pointer",
			"-Wno-parentheses-equality", "-Wno-unused-function",
			"-Wno-unused-variable", "-Wno-incompatible-pointer-types-discards-qualifiers",
			"-Wno-unused-but-set-variable"}
		if gccPath, err := exec.LookPath("gcc"); err == nil {
			return gccPath, args, false, nil
		}
		if clangPath, err := exec.LookPath("clang"); err == nil {
			return clangPath, args, false, nil
		}
		return "", nil, false, fmt.Errorf("-debug-info requires gcc or clang for DWARF output")
	}

	// -show_leaks promises AddressSanitizer. TCC cannot provide it, so pick a
	// sanitizer-capable compiler before falling through to the TCC debug path.
	if debugMode && !releaseMode {
		args := []string{"-g", "-fsanitize=address", "-O0",
			"-Wno-parentheses-equality", "-Wno-unused-function",
			"-Wno-unused-variable", "-Wno-incompatible-pointer-types-discards-qualifiers",
			"-Wno-unused-but-set-variable"}
		if gccPath, err := exec.LookPath("gcc"); err == nil {
			return gccPath, args, false, nil
		}
		if clangPath, err := exec.LookPath("clang"); err == nil {
			return clangPath, args, false, nil
		}
		return "", nil, false, fmt.Errorf("-show_leaks requires gcc or clang with AddressSanitizer; install one or drop -show_leaks")
	}

	if concurrentProgram {
		dbgArgs := []string{"-O0", "-Wno-parentheses-equality", "-Wno-unused-function",
			"-Wno-unused-variable", "-Wno-incompatible-pointer-types-discards-qualifiers",
			"-Wno-unused-but-set-variable"}
		if releaseMode {
			dbgArgs[0] = "-O3"
		}
		if gccPath, err := exec.LookPath("gcc"); err == nil {
			return gccPath, dbgArgs, releaseMode, nil
		}
		if clangPath, err := exec.LookPath("clang"); err == nil {
			return clangPath, dbgArgs, releaseMode, nil
		}
		if runtime.GOOS == "windows" {
			if clPath, err := exec.LookPath("cl"); err == nil {
				return clPath, []string{"/Od"}, false, nil
			}
		}
		return "", nil, false, fmt.Errorf("programs using 'ahoy' tasks need a C compiler with thread-local storage (gcc, clang or MSVC); install one (TCC has no TLS and would corrupt worker arenas)")
	}

	// Prefer a system tcc when one is installed. The vendored tcc on some
	// Linux systems ships a libtcc1.a that lacks __va_start, while the
	// generated arena/f-string helpers are variadic: every `-r` build then
	// fails at link with "undefined symbol '__va_start'" (this is what
	// broke `atoy/run.sh editor`). A system tcc is also usually newer. The
	// embedded copy stays as the fallback for machines without one.
	var tccPath string
	var tccArgs []string
	if systemTCC, lookErr := exec.LookPath("tcc"); lookErr == nil {
		tccPath = systemTCC
	} else {
		var err error
		tccPath, tccArgs, err = GetEmbeddedTCCPath()
		if err != nil {
			// Fall back to looking for TCC next to the binary
			ahoyDir, err := os.Executable()
			if err != nil {
				ahoyDir = "."
			} else {
				ahoyDir = filepath.Dir(ahoyDir)
			}

			switch runtime.GOOS {
			case "linux":
				tccPath = filepath.Join(ahoyDir, "tcc", "linux", "tcc")
				tccArgs = []string{"-B" + filepath.Join(ahoyDir, "tcc", "linux")}
			case "windows":
				if runtime.GOARCH == "386" {
					tccPath = filepath.Join(ahoyDir, "tcc", "windows", "tcc.exe")
				} else {
					tccPath = filepath.Join(ahoyDir, "tcc", "windows", "x86_64-win32-tcc.exe")
					if _, err := os.Stat(tccPath); err != nil {
						tccPath = filepath.Join(ahoyDir, "tcc", "windows", "tcc.exe")
					}
				}
				tccArgs = []string{"-B" + filepath.Join(ahoyDir, "tcc", "windows")}
			default:
				tccPath = ""
			}
		}
	}

	if releaseMode {
		// Try to find gcc or clang for optimized builds
		gccPath, err := exec.LookPath("gcc")
		if err == nil {
			args := []string{"-O3", "-Wno-parentheses-equality", "-Wno-unused-function", "-Wno-unused-variable", "-Wno-incompatible-pointer-types-discards-qualifiers", "-Wno-unused-but-set-variable"}
			if debugInfo {
				args = append([]string{"-g", "-fno-omit-frame-pointer"}, args...)
			}
			if debugMode {
				// Release mode with debug: use address sanitizer
				args = []string{"-g", "-fsanitize=address"}
			} else {
				args = append(args, releaseArchArgs()...)
			}
			return gccPath, args, true, nil
		}

		clangPath, err := exec.LookPath("clang")
		if err == nil {
			args := []string{"-O3", "-Wno-parentheses-equality", "-Wno-unused-function", "-Wno-unused-variable", "-Wno-incompatible-pointer-types-discards-qualifiers", "-Wno-unused-but-set-variable"}
			if debugInfo {
				args = append([]string{"-g", "-fno-omit-frame-pointer"}, args...)
			}
			if debugMode {
				// Release mode with debug: use address sanitizer
				args = []string{"-g", "-fsanitize=address"}
			} else {
				args = append(args, releaseArchArgs()...)
			}
			return clangPath, args, true, nil
		}

		// On Windows, also try MSVC (cl.exe)
		if runtime.GOOS == "windows" {
			clPath, err := exec.LookPath("cl")
			if err == nil {
				args := []string{"/O2"}
				if debugMode {
					args = []string{"/Zi", "/RTC1"}
				}
				return clPath, args, true, nil
			}
		}

		// Fall back to TCC with warning
		if tccPath != "" {
			if _, err := os.Stat(tccPath); err == nil {
				fmt.Println("⚠ Warning: gcc/clang not found, using TCC (code may not be optimized)")
				fmt.Println("  Install gcc or clang for optimized release builds")
				args := tccArgs
				if debugMode {
					// TCC debug mode: -g (generate debug info)
					// Note: -b (bounds checker) requires libtcc1.a which may not be available
					args = append(args, "-g")
				}
				return tccPath, args, false, nil
			}
		}

		return "", nil, false, fmt.Errorf("no C compiler found (tried gcc, clang, tcc)")
	}

	// Debug mode - prefer TCC for fast compilation
	if tccPath != "" {
		if _, err := os.Stat(tccPath); err == nil {
			args := tccArgs
			if debugMode {
				// TCC debug mode: -g (generate debug info)
				// Note: -b (bounds checker) requires libtcc1.a which may not be available
				args = append(args, "-g")
			}
			return tccPath, args, false, nil
		}
	}

	// TCC not available, try system compilers
	gccPath, err := exec.LookPath("gcc")
	if err == nil {
		args := []string{"-O0"}
		if debugMode {
			args = []string{"-g", "-fsanitize=address"}
		}
		return gccPath, args, false, nil
	}

	clangPath, err := exec.LookPath("clang")
	if err == nil {
		args := []string{"-O0"}
		if debugMode {
			args = []string{"-g", "-fsanitize=address"}
		}
		return clangPath, args, false, nil
	}

	// On Windows, also try MSVC (cl.exe)
	if runtime.GOOS == "windows" {
		clPath, err := exec.LookPath("cl")
		if err == nil {
			return clPath, []string{"/Od"}, false, nil
		}
	}

	// Provide helpful error message based on OS
	switch runtime.GOOS {
	case "linux", "windows":
		return "", nil, false, fmt.Errorf("TCC not found at %s and no system compiler (gcc/clang) available", tccPath)
	default:
		return "", nil, false, fmt.Errorf("unsupported OS '%s' - no bundled TCC available and no system compiler found\nInstall gcc or clang for your platform", runtime.GOOS)
	}
}

// findSeaCompiler locates (or builds) the ahoy-sea C compiler (ccompiler)
// for `-sea` builds. Search order:
//  1. $SEA_BIN env var (explicit override)
//  2. ccompiler next to this executable
//  3. ccompiler on PATH
//  4. Auto-build from the sea source repo (exe-relative, cwd-relative,
//     or ~/Documents/ahoy-lang/ahoy-sea-compiler) into the user cache dir.
func findSeaCompiler() (string, error) {
	if p := os.Getenv("SEA_BIN"); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
		return "", fmt.Errorf("SEA_BIN=%s not found", p)
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "ccompiler")
		if _, err := os.Stat(cand); err == nil {
			return cand, nil
		}
	}
	if p, err := exec.LookPath("ccompiler"); err == nil {
		return p, nil
	}
	// Auto-build from source.
	goBin, lookErr := exec.LookPath("go")
	var repoDirs []string
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		repoDirs = append(repoDirs,
			filepath.Join(dir, "..", "ahoy-sea-compiler"),
			filepath.Join(dir, "..", "..", "ahoy-sea-compiler"),
		)
	}
	repoDirs = append(repoDirs,
		".."+string(filepath.Separator)+"ahoy-sea-compiler",
		".."+string(filepath.Separator)+".."+string(filepath.Separator)+"ahoy-sea-compiler",
	)
	if homeDir, err := os.UserHomeDir(); err == nil {
		repoDirs = append(repoDirs, filepath.Join(homeDir, "Documents", "ahoy-lang", "ahoy-sea-compiler"))
	}
	for _, repoDir := range repoDirs {
		modPath := filepath.Join(repoDir, "go.mod")
		if _, err := os.Stat(modPath); err != nil {
			continue
		}
		if lookErr != nil {
			return "", fmt.Errorf("sea compiler source found at %s but `go` is not on PATH to build it", repoDir)
		}
		cacheDir, err := os.UserCacheDir()
		if err != nil {
			return "", fmt.Errorf("cannot find cache directory for sea compiler build: %w", err)
		}
		destDir := filepath.Join(cacheDir, "ahoy", "sea")
		if err := os.MkdirAll(destDir, 0755); err != nil {
			return "", err
		}
		dest := filepath.Join(destDir, "ccompiler")
		if _, err := os.Stat(dest); err == nil {
			return dest, nil
		}
		fmt.Printf("Building sea compiler from %s ...\n", repoDir)
		buildPkg := "."
		if _, err := os.Stat(filepath.Join(repoDir, "cmd", "ccompiler", "main.go")); err == nil {
			buildPkg = "./cmd/ccompiler"
		}
		cmd := exec.Command(goBin, "build", "-o", dest, buildPkg)
		cmd.Dir = repoDir
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("building sea compiler: %w\n%s", err, out)
		}
		return dest, nil
	}
	return "", fmt.Errorf("sea compiler (ccompiler) not found.\nBuild it with:\n  (cd ~/Documents/ahoy-lang/ahoy-sea-compiler && go build -o ~/.local/bin/ccompiler .)\nOr set SEA_BIN=/path/to/ccompiler")
}

// CrossCompileTarget represents a target platform for cross-compilation
type CrossCompileTarget struct {
	Name      string
	OutputDir string
	Compiler  string
	Args      []string
	Extension string
}

// findCrossCompiler finds the compiler for cross-compilation
func findCrossCompiler(target string, ahoyDir string) (*CrossCompileTarget, error) {
	homeDir, _ := os.UserHomeDir()

	switch target {
	case "linux":
		if runtime.GOOS == "linux" {
			// Native compilation
			compiler, args, _, err := findCompiler(true, false, "")
			if err != nil {
				return nil, err
			}
			return &CrossCompileTarget{
				Name:      "linux",
				OutputDir: "build/linux",
				Compiler:  compiler,
				Args:      args,
				Extension: "",
			}, nil
		}
		// Cross-compile using zig cc
		zigPath, err := exec.LookPath("zig")
		if err != nil {
			return nil, fmt.Errorf("cross-compilation to Linux requires zig (zig cc)\nInstall zig: https://ziglang.org/download/")
		}
		return &CrossCompileTarget{
			Name:      "linux",
			OutputDir: "build/linux",
			Compiler:  zigPath,
			Args:      []string{"cc", "-target", "x86_64-linux-gnu", "-O3", "-Wno-int-conversion", "-Wno-format", "-Wno-parentheses-equality", "-Wno-unused-function", "-Wno-unused-variable", "-Wno-incompatible-pointer-types-discards-qualifiers", "-Wno-unused-but-set-variable"},
			Extension: "",
		}, nil

	case "windows":
		if runtime.GOOS == "windows" {
			// Native compilation
			compiler, args, _, err := findCompiler(true, false, "")
			if err != nil {
				return nil, err
			}
			return &CrossCompileTarget{
				Name:      "windows",
				OutputDir: "build/windows",
				Compiler:  compiler,
				Args:      args,
				Extension: ".exe",
			}, nil
		}
		// Cross-compile using zig cc
		zigPath, err := exec.LookPath("zig")
		if err != nil {
			return nil, fmt.Errorf("cross-compilation to Windows requires zig (zig cc)\nInstall zig: https://ziglang.org/download/")
		}
		return &CrossCompileTarget{
			Name:      "windows",
			OutputDir: "build/windows",
			Compiler:  zigPath,
			Args:      []string{"cc", "-target", "x86_64-windows-gnu", "-O3", "-Wno-int-conversion", "-Wno-format", "-Wno-parentheses-equality", "-Wno-unused-function", "-Wno-unused-variable", "-Wno-incompatible-pointer-types-discards-qualifiers", "-Wno-unused-but-set-variable"},
			Extension: ".exe",
		}, nil

	case "macos":
		if runtime.GOOS == "darwin" {
			// Native compilation
			compiler, args, _, err := findCompiler(true, false, "")
			if err != nil {
				return nil, err
			}
			return &CrossCompileTarget{
				Name:      "macos",
				OutputDir: "build/macos",
				Compiler:  compiler,
				Args:      args,
				Extension: "",
			}, nil
		}
		// Cross-compile using zig cc
		zigPath, err := exec.LookPath("zig")
		if err != nil {
			return nil, fmt.Errorf("cross-compilation to macOS requires zig (zig cc)\nInstall zig: https://ziglang.org/download/")
		}
		return &CrossCompileTarget{
			Name:      "macos",
			OutputDir: "build/macos",
			Compiler:  zigPath,
			Args:      []string{"cc", "-target", "x86_64-macos", "-O3", "-Wno-int-conversion", "-Wno-format", "-Wno-parentheses-equality", "-Wno-unused-function", "-Wno-unused-variable", "-Wno-incompatible-pointer-types-discards-qualifiers", "-Wno-unused-but-set-variable"},
			Extension: "",
		}, nil

	case "web":
		// Check for emscripten
		emccPath := filepath.Join(homeDir, "Documents", "emsdk", "upstream", "emscripten", "emcc")
		if _, err := os.Stat(emccPath); os.IsNotExist(err) {
			// Try looking in PATH
			var pathErr error
			emccPath, pathErr = exec.LookPath("emcc")
			if pathErr != nil {
				return nil, fmt.Errorf("web compilation requires Emscripten (emcc)\nExpected at: %s/Documents/emsdk\nOr install and add emcc to PATH", homeDir)
			}
		}
		return &CrossCompileTarget{
			Name:      "web",
			OutputDir: "build/web",
			Compiler:  emccPath,
			// -fno-inline: wasm functions have a hard per-function local
			// limit in V8. The engine's generated scene parser is already
			// huge; inlining pushes it past the limit and Chrome kills the
			// renderer (SIGTRAP/SIGILL) the first time the loader calls it.
			// Without inlining it stays around 31k locals and runs.
			// Link-only Emscripten settings must not be passed to `-c`
			// compilations: emcc warns that each one was ignored.
			Args:      []string{"-O3", "-fno-inline", "-Wno-int-conversion", "-Wno-format", "-Wno-parentheses-equality"},
			Extension: ".html",
		}, nil

	case "android":
		// Android is a shared library (libmain.so) loaded by SDLActivity.
		// The NDK clang wrapper supplies the sysroot and API-level libs;
		// -fPIC is mandatory because the result is linked into an .so.
		ndk := ""
		for _, candidate := range []string{
			os.Getenv("ANDROID_NDK_HOME"),
			os.Getenv("ANDROID_NDK"),
		} {
			if candidate != "" {
				if _, err := os.Stat(filepath.Join(candidate, "toolchains", "llvm", "prebuilt")); err == nil {
					ndk = candidate
					break
				}
			}
		}
		if ndk == "" {
			sdk := os.Getenv("ANDROID_HOME")
			if sdk == "" && homeDir != "" {
				sdk = filepath.Join(homeDir, "Android", "Sdk")
			}
			if sdk != "" {
				ndkRoot := filepath.Join(sdk, "ndk")
				if entries, err := os.ReadDir(ndkRoot); err == nil {
					names := []string{}
					for _, e := range entries {
						if e.IsDir() {
							names = append(names, e.Name())
						}
					}
					sort.Strings(names)
					if len(names) > 0 {
						ndk = filepath.Join(ndkRoot, names[len(names)-1])
					}
				}
			}
		}
		if ndk == "" {
			return nil, fmt.Errorf("android compilation requires the Android NDK\nSet ANDROID_NDK_HOME to your NDK directory (or install it via Android Studio)")
		}
		prebuilt := ""
		for _, host := range []string{"linux-x86_64", "darwin-x86_64", "windows-x86_64"} {
			p := filepath.Join(ndk, "toolchains", "llvm", "prebuilt", host)
			if _, err := os.Stat(filepath.Join(p, "bin", "clang")); err == nil {
				prebuilt = p
				break
			}
		}
		if prebuilt == "" {
			return nil, fmt.Errorf("NDK at %s has no clang toolchain", ndk)
		}
		api := os.Getenv("ANDROID_API")
		if api == "" {
			api = "26"
		}
		compiler := filepath.Join(prebuilt, "bin", "aarch64-linux-android"+api+"-clang")
		if _, err := os.Stat(compiler); err != nil {
			return nil, fmt.Errorf("NDK compiler not found: %s (set ANDROID_API to an installed API level)", compiler)
		}
		return &CrossCompileTarget{
			Name:      "android",
			OutputDir: "build/android",
			Compiler:  compiler,
			// clang treats implicit declarations as errors; the engine has a
			// few deliberate POSIX-only helpers that are dead code in games.
			Args: []string{"-fPIC", "-Wno-int-conversion", "-Wno-format",
				"-Wno-parentheses-equality", "-Wno-unused-function",
				"-Wno-unused-variable", "-Wno-incompatible-pointer-types",
				"-Wno-implicit-function-declaration"},
			Extension: ".so",
		}, nil

	default:
		return nil, fmt.Errorf("unknown target: %s\nValid targets: linux, windows, macos, web, android, all", target)
	}
}

// copyAssets copies the assets folder to the build directory
func copyAssets(sourceDir, destDir string) error {
	assetsDir := filepath.Join(sourceDir, "assets")
	if _, err := os.Stat(assetsDir); os.IsNotExist(err) {
		// No assets folder, skip
		return nil
	}

	destAssets := filepath.Join(destDir, "assets")

	// Remove existing assets in dest
	os.RemoveAll(destAssets)

	// Copy assets directory recursively
	return filepath.Walk(assetsDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		relPath, _ := filepath.Rel(assetsDir, path)
		destPath := filepath.Join(destAssets, relPath)

		if info.IsDir() {
			return os.MkdirAll(destPath, 0755)
		}

		// Copy file
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(destPath, data, 0644)
	})
}

// raylibStaticLinkArg returns the raylib linker argument for a normal build.
// When the static archive is present it is passed by path: plain "-lraylib"
// lets the linker prefer a libraylib.so sitting next to it (a shared build
// kept around for hot reload), and the produced binary would then need that
// shared library at run time. extraLibPath reports whether "-L<dir>" is still
// needed, i.e. whether we fell back to "-lraylib".
func raylibStaticLinkArg(raylibPath string) (arg string, extraLibPath bool) {
	if raylibPath == "" {
		return "-lraylib", false
	}
	if _, err := os.Stat(filepath.Join(raylibPath, "libraylib.a")); err == nil {
		return filepath.Join(raylibPath, "libraylib.a"), false
	}
	return "-lraylib", true
}

// sdlRootFromImport returns the SDL3 source root for an import path shaped
// like .../SDL3/include/SDL3/<Module>.h (which is how atoy vendors it), or
// "" when the import isn't an SDL3 header. Atoy imports SDL3 per-module
// headers because the C parser does not follow the umbrella SDL.h's
// angle-bracket includes.
func sdlRootFromImport(importPath string) string {
	if !strings.HasSuffix(importPath, ".h") {
		return ""
	}
	if idx := strings.Index(importPath, "/SDL3/"); idx >= 0 {
		return importPath[:idx+5]
	}
	return ""
}

// sdlRootFromContent finds an SDL3 module import in raw file source. The
// AST scan above misses imports from directory-pulled engine files, so
// this line-based fallback keeps backend files like engine/sdl.ahoy
// self-sufficient (only real import lines match, never ? comments).
func sdlRootFromContent(content string) string {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "import ") {
			continue
		}
		p := strings.Trim(strings.TrimPrefix(line, "import "), "\"'")
		if r := sdlRootFromImport(p); r != "" {
			return r
		}
	}
	return ""
}

// absFromFile resolves an import string to an absolute path using the
// importing file's directory for relative imports. Absolute imports pass
// through unchanged. This keeps -I/link-root detection working when sources
// use portable relative imports (absolute-in, absolute-out either way).
func absFromFile(fromFile, importVal string) string {
	if filepath.IsAbs(importVal) {
		return importVal
	}
	base := ""
	if fromFile != "" {
		base = filepath.Dir(fromFile)
	}
	abs, err := filepath.Abs(filepath.Join(base, importVal))
	if err != nil {
		return importVal
	}
	return abs
}

// detectSDL reports whether any file in the main package or its resolved
// imports (directory imports included) pulls an SDL3 module header shaped
// .../SDL3/include/SDL3/<Module>.h, plus the SDL3 root for sdlLinkArgs.
// pkg.Files alone misses directory imports (e.g. atoy's engine/), whose
// backend files carry the SDL import.
func detectSDL(pkg *Package, imports map[string]*Package) (bool, string) {
	for _, file := range pkg.Files {
		if file.AST != nil {
			for _, child := range file.AST.Children {
				if child.Type == ahoy.NODE_IMPORT_STATEMENT {
					if r := sdlRootFromImport(child.Value); r != "" {
						return true, absFromFile(file.Path, r)
					}
				}
			}
		}
	}
	for _, file := range pkg.Files {
		if r := sdlRootFromContent(file.Content); r != "" {
			return true, absFromFile(file.Path, r)
		}
	}
	for _, importedPkg := range imports {
		if importedPkg == nil {
			continue
		}
		for _, file := range importedPkg.Files {
			if r := sdlRootFromContent(file.Content); r != "" {
				return true, absFromFile(file.Path, r)
			}
		}
	}
	return false, ""
}

// sdlLinkArgs returns the include dir, static archive (when built) and
// platform libraries for an SDL3 root. The X11 extension libs apply on
// Linux; other platforms get include + archive only (extend as needed).
func sdlLinkArgs(sdlRoot string) []string {
	if sdlRoot == "" {
		return nil
	}
	args := []string{"-I" + filepath.Join(sdlRoot, "include")}
	if _, err := os.Stat(filepath.Join(sdlRoot, "build", "libSDL3.a")); err == nil {
		args = append(args, filepath.Join(sdlRoot, "build", "libSDL3.a"))
	} else {
		args = append(args, "-lSDL3")
	}
	if runtime.GOOS == "linux" {
		args = append(args, "-lX11", "-lXext", "-lXrandr", "-lXcursor", "-lXi", "-lXinerama", "-lXxf86vm", "-lXfixes")
	}
	return args
}

// box2dRootFromImport returns the Box2D vendor root for an import path shaped
// like .../box2d/phys2d_abi.h or .../box2d/include/box2d/<Header>.h (which is
// how atoy vendors it: gcc-prebuilt libbox2d.a + headers under
// atoy/repos/box2d, Task 5), or "" when the import isn't a Box2D header.
// Ahoy code imports the parser-safe phys2d_abi.h, never the real Box2D
// headers (their macro/type surface is not parser-safe); the C side of the
// bridge in atoy/engine/glue.h includes the real headers directly.
func box2dRootFromImport(importPath string) string {
	if !strings.HasSuffix(importPath, ".h") {
		return ""
	}
	if idx := strings.Index(importPath, "/box2d/"); idx >= 0 {
		return importPath[:idx+7]
	}
	return ""
}

// box2dRootFromContent finds a Box2D header import in raw file source. Same
// line-based fallback as sdlRootFromContent: the AST scan misses imports
// from directory-pulled engine files (e.g. atoy's engine/physics2d.ahoy).
func box2dRootFromContent(content string) string {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "import ") {
			continue
		}
		p := strings.Trim(strings.TrimPrefix(line, "import "), "\"'")
		if r := box2dRootFromImport(p); r != "" {
			return r
		}
	}
	return ""
}

// detectBox2D reports whether any file in the main package or its resolved
// imports pulls a Box2D header, plus the vendor root for box2dLinkArgs.
// imports may be nil (hot-reload recompile path reuses the threaded root).
func detectBox2D(pkg *Package, imports map[string]*Package) (bool, string) {
	for _, file := range pkg.Files {
		if file.AST != nil {
			for _, child := range file.AST.Children {
				if child.Type == ahoy.NODE_IMPORT_STATEMENT {
					if r := box2dRootFromImport(child.Value); r != "" {
						return true, absFromFile(file.Path, r)
					}
				}
			}
		}
	}
	for _, file := range pkg.Files {
		if r := box2dRootFromContent(file.Content); r != "" {
			return true, absFromFile(file.Path, r)
		}
	}
	for _, importedPkg := range imports {
		if importedPkg == nil {
			continue
		}
		for _, file := range importedPkg.Files {
			if r := box2dRootFromContent(file.Content); r != "" {
				return true, absFromFile(file.Path, r)
			}
		}
	}
	return false, ""
}

// box2dIncludeDir returns the header dir for a Box2D vendor root.
func box2dIncludeDir(box2dRoot string) string {
	return filepath.Join(box2dRoot, "include")
}

// hostTargetName maps runtime.GOOS to the vendor lib/<target> directory name.
func hostTargetName() string {
	switch runtime.GOOS {
	case "linux":
		return "linux"
	case "windows":
		return "windows"
	case "darwin":
		return "macos"
	}
	return runtime.GOOS
}

// box2dStaticArchive returns the prebuilt archive staged for one target
// (lib/<target>/libbox2d.a), or "" when that target has no archive.
func box2dStaticArchive(box2dRoot, target string) string {
	if box2dRoot == "" {
		return ""
	}
	if target == "" {
		target = hostTargetName()
	}
	p := filepath.Join(box2dRoot, "lib", target, "libbox2d.a")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

// box2dLinkArgs returns the include dir plus the prebuilt static archive
// for a Box2D vendor root and build target. The archive is passed by path
// so the linker cannot pick a stray shared build; a native build without a
// staged archive still falls back to -lbox2d. Cross targets with no archive
// (windows/web are staged in atoy/repos/box2d/lib, other targets may not
// be) get -DATOY_NO_PHYSICS (+ legacy -DBELL_NO_PHYSICS) so engine/glue_physics2d.h compiles the same
// stubbed ABI instead of failing at link.
func box2dLinkArgs(box2dRoot, target string) []string {
	if box2dRoot == "" {
		return nil
	}
	if target == "" {
		target = hostTargetName()
	}
	if lib := box2dStaticArchive(box2dRoot, target); lib != "" {
		return []string{"-I" + box2dIncludeDir(box2dRoot), lib}
	}
	if target == hostTargetName() {
		return []string{"-I" + box2dIncludeDir(box2dRoot), "-lbox2d"}
	}
	return []string{"-DATOY_NO_PHYSICS", "-DBELL_NO_PHYSICS"}
}

// box3dRootFromImport returns the box3d vendor root for an import path shaped
// like .../box3d/phys3d_abi.h or .../box3d/include/box3d/<Header>.h (which is
// how atoy vendors it: gcc-prebuilt libbox3d.a + headers under
// atoy/repos/box3d, Task 7), or "" when the import isn't a box3d header.
// Ahoy code imports the parser-safe phys3d_abi.h, never the real box3d
// headers (their macro/type surface is not parser-safe); the C side of the
// bridge in atoy/engine/glue.h includes the real headers directly.
func box3dRootFromImport(importPath string) string {
	if !strings.HasSuffix(importPath, ".h") {
		return ""
	}
	if idx := strings.Index(importPath, "/box3d/"); idx >= 0 {
		return importPath[:idx+7]
	}
	return ""
}

// box3dRootFromContent finds a box3d header import in raw file source. Same
// line-based fallback as sdlRootFromContent: the AST scan misses imports
// from directory-pulled engine files (e.g. atoy's engine/physics3d.ahoy).
func box3dRootFromContent(content string) string {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "import ") {
			continue
		}
		p := strings.Trim(strings.TrimPrefix(line, "import "), "\"'")
		if r := box3dRootFromImport(p); r != "" {
			return r
		}
	}
	return ""
}

// detectBox3D reports whether any file in the main package or its resolved
// imports pulls a box3d header, plus the vendor root for box3dLinkArgs.
// imports may be nil (hot-reload recompile path reuses the threaded root).
func detectBox3D(pkg *Package, imports map[string]*Package) (bool, string) {
	for _, file := range pkg.Files {
		if file.AST != nil {
			for _, child := range file.AST.Children {
				if child.Type == ahoy.NODE_IMPORT_STATEMENT {
					if r := box3dRootFromImport(child.Value); r != "" {
						return true, absFromFile(file.Path, r)
					}
				}
			}
		}
	}
	for _, file := range pkg.Files {
		if r := box3dRootFromContent(file.Content); r != "" {
			return true, absFromFile(file.Path, r)
		}
	}
	for _, importedPkg := range imports {
		if importedPkg == nil {
			continue
		}
		for _, file := range importedPkg.Files {
			if r := box3dRootFromContent(file.Content); r != "" {
				return true, absFromFile(file.Path, r)
			}
		}
	}
	return false, ""
}

// box3dIncludeDir returns the header dir for a box3d vendor root.
func box3dIncludeDir(box3dRoot string) string {
	return filepath.Join(box3dRoot, "include")
}

// box3dStaticArchive returns the gcc-prebuilt archive when staged, or "".
func box3dStaticArchive(box3dRoot string) string {
	if box3dRoot == "" {
		return ""
	}
	p := filepath.Join(box3dRoot, "lib", "linux", "libbox3d.a")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

// box3dLinkArgs returns the include dir plus the prebuilt static archive
// for a box3d vendor root (linux native builds). Same by-path archive
// convention as box2dLinkArgs; without a staged archive it falls back to
// -lbox3d. The archive's pthread refs resolve via the -lpthread every
// native link already carries (see pthreadFlags and the raylib branches).
func box3dLinkArgs(box3dRoot string) []string {
	if box3dRoot == "" {
		return nil
	}
	args := []string{"-I" + box3dIncludeDir(box3dRoot)}
	if lib := box3dStaticArchive(box3dRoot); lib != "" {
		args = append(args, lib)
	} else {
		args = append(args, "-lbox3d")
	}
	return args
}

// getRaylibFlags returns the appropriate raylib linker flags for each target platform
func getRaylibFlags(target *CrossCompileTarget, raylibPath string, sourceDir string) ([]string, error) {
	var flags []string

	// Determine if this is a native or cross build
	isNativeBuild := (target.Name == "linux" && runtime.GOOS == "linux") ||
		(target.Name == "windows" && runtime.GOOS == "windows") ||
		(target.Name == "macos" && runtime.GOOS == "darwin")

	// Check for platform-specific raylib library
	var expectedLib string
	var libSearchPaths []string

	switch target.Name {
	case "linux":
		expectedLib = "libraylib.a"
		if isNativeBuild {
			// Native build can use the provided raylibPath
			libSearchPaths = []string{
				filepath.Join(raylibPath, "libraylib.a"),
				filepath.Join(sourceDir, "libs", "linux", "libraylib.a"),
			}
		} else {
			// Cross-compile: only look in platform-specific directory
			libSearchPaths = []string{
				filepath.Join(sourceDir, "libs", "linux", "libraylib.a"),
			}
		}
	case "windows":
		expectedLib = "raylib.lib or libraylib.a (Windows build)"
		if isNativeBuild {
			libSearchPaths = []string{
				filepath.Join(raylibPath, "raylib.lib"),
				filepath.Join(raylibPath, "libraylib.a"),
				filepath.Join(sourceDir, "libs", "windows", "raylib.lib"),
				filepath.Join(sourceDir, "libs", "windows", "libraylib.a"),
			}
		} else {
			// Cross-compile: only look in platform-specific directory
			libSearchPaths = []string{
				filepath.Join(sourceDir, "libs", "windows", "raylib.lib"),
				filepath.Join(sourceDir, "libs", "windows", "libraylib.a"),
			}
		}
	case "macos":
		expectedLib = "libraylib.a (macOS build)"
		if isNativeBuild {
			libSearchPaths = []string{
				filepath.Join(raylibPath, "libraylib.a"),
				filepath.Join(sourceDir, "libs", "macos", "libraylib.a"),
			}
		} else {
			// Cross-compile: only look in platform-specific directory
			libSearchPaths = []string{
				filepath.Join(sourceDir, "libs", "macos", "libraylib.a"),
			}
		}
	case "web":
		expectedLib = "libraylib.a (web/emscripten build)"
		libSearchPaths = []string{
			filepath.Join(sourceDir, "libs", "web", "libraylib.a"),
		}
	case "android":
		expectedLib = "libraylib.a (Android arm64 build)"
		libSearchPaths = []string{
			filepath.Join(sourceDir, "libs", "android", "arm64-v8a", "libraylib.a"),
		}
	}

	// Find the raylib library for this platform
	var foundLibPath string
	var foundLibFile string
	for _, libPath := range libSearchPaths {
		if _, err := os.Stat(libPath); err == nil {
			foundLibPath = filepath.Dir(libPath)
			foundLibFile = libPath
			break
		}
	}

	// For non-native builds, require platform-specific lib
	if !isNativeBuild && foundLibPath == "" {
		var buildInstructions string
		if target.Name == "web" {
			buildInstructions = fmt.Sprintf(
				"  To build raylib for web using emscripten:\n"+
					"    cd %s\n"+
					"    source ~/Documents/emsdk/emsdk_env.sh\n"+
					"    mkdir build_web && cd build_web\n"+
					"    emcmake cmake .. -DPLATFORM=Web -DCMAKE_BUILD_TYPE=Release\n"+
					"    emmake make\n"+
					"    mkdir -p %s/libs/web\n"+
					"    cp libraylib.a %s/libs/web/",
				filepath.Dir(raylibPath), sourceDir, sourceDir)
		} else if target.Name == "android" {
			buildInstructions = fmt.Sprintf(
				"  The export tool stages this archive automatically. To build it by hand:\n"+
					"    cd %s/src\n"+
					"    make PLATFORM=PLATFORM_ANDROID ANDROID_ARCH=arm64 ANDROID_API_VERSION=26 \\\n"+
					"      ANDROID_NDK=$ANDROID_NDK_HOME RAYLIB_LIBTYPE=STATIC RAYLIB_BUILD_MODE=RELEASE\n"+
					"    mkdir -p %s/libs/android/arm64-v8a\n"+
					"    cp libraylib.a %s/libs/android/arm64-v8a/",
				filepath.Dir(raylibPath), sourceDir, sourceDir)
		} else {
			buildInstructions = fmt.Sprintf(
				"  To build raylib for %s using zig:\n"+
					"    cd %s && zig build -Dtarget=%s -Doptimize=ReleaseFast\n"+
					"    mkdir -p %s/libs/%s\n"+
					"    cp zig-out/lib/libraylib.a %s/libs/%s/",
				target.Name, filepath.Dir(raylibPath), getZigTarget(target.Name),
				sourceDir, target.Name,
				sourceDir, target.Name)
		}

		return nil, fmt.Errorf("cross-compilation with raylib requires platform-specific library\n"+
			"  Expected: %s\n"+
			"  Searched: %v\n"+
			"  Solution: Build raylib for %s and place in libs/%s/\n"+
			"  \n%s",
			expectedLib, libSearchPaths, target.Name, target.Name, buildInstructions)
	}

	// Use found path or default raylibPath
	effectivePath := raylibPath
	if foundLibPath != "" {
		effectivePath = foundLibPath
	}

	if effectivePath != "" {
		flags = append(flags, "-L"+effectivePath)
		flags = append(flags, "-I"+effectivePath)
	}
	// Cross builds stage only the archive into libs/<target>/; the headers
	// (raylib.h, rlgl.h, raymath.h) still come from the raylib source the
	// program imports, so its directory stays on the include path too.
	if !isNativeBuild && raylibPath != "" && raylibPath != effectivePath {
		flags = append(flags, "-I"+raylibPath)
	}

	// Native builds link the static archive by path when one was found, so a
	// libraylib.so kept next to it (for hot reload) is not silently picked
	// instead and baked into the binary as a runtime dependency.
	raylibLinkArg := "-lraylib"
	if isNativeBuild && foundLibFile != "" {
		raylibLinkArg = foundLibFile
	}

	switch target.Name {
	case "linux":
		// Linux uses X11 and standard Unix libraries
		flags = append(flags, raylibLinkArg, "-lGL", "-lm", "-lpthread", "-ldl", "-lrt", "-lX11")

	case "windows":
		// Windows uses different system libraries
		flags = append(flags, raylibLinkArg, "-lopengl32", "-lgdi32", "-lwinmm", "-lws2_32", "-lm")

	case "macos":
		// macOS uses frameworks instead of libraries
		flags = append(flags, raylibLinkArg)
		flags = append(flags, "-framework", "IOKit")
		flags = append(flags, "-framework", "Cocoa")
		flags = append(flags, "-framework", "OpenGL")
		flags = append(flags, "-lm")

	case "android":
		// The staged archive is an arm64 Android build. Link it by path so
		// the linker cannot pick a host libraylib, then the Android system
		// libraries raylib's platform layer needs.
		if foundLibFile != "" {
			flags = append(flags, foundLibFile)
		} else {
			flags = append(flags, "-lraylib")
		}
		flags = append(flags, "-llog", "-landroid", "-lEGL", "-lGLESv3", "-lOpenSLES", "-ldl", "-lm")

	case "web":
		// Web/Emscripten has special requirements
		flags = append(flags,
			"-s", "USE_GLFW=3",
			"-s", "ASYNCIFY",
			// The generated Ahoy code keeps ~1 KB of arena marks per function
			// and the engine nests deeply. Emscripten's defaults (64 KB wasm
			// stack, 4 KB asyncify stack) overflow during scene load: a wasm
			// trap showed up as a SIGTRAP renderer crash. Raise both.
			"-s", "STACK_SIZE=8388608",
			"-s", "ASYNCIFY_STACK_SIZE=8388608",
			"-s", "TOTAL_MEMORY=67108864",
			"-s", "ALLOW_MEMORY_GROWTH=1",
			"-s", "FORCE_FILESYSTEM=1",
		)
		// Add preload for assets if they exist
		assetsDir := filepath.Join(sourceDir, "assets")
		if _, err := os.Stat(assetsDir); err == nil {
			flags = append(flags, "--preload-file", assetsDir+"@/assets")
		}
		if effectivePath != "" {
			flags = append(flags, filepath.Join(effectivePath, "libraylib.a"))
		}
	}

	return flags, nil
}

// getZigTarget returns the zig target triple for a platform
func getZigTarget(platform string) string {
	switch platform {
	case "linux":
		return "x86_64-linux-gnu"
	case "windows":
		return "x86_64-windows-gnu"
	case "macos":
		return "x86_64-macos"
	default:
		return platform
	}
}

// buildForTarget compiles for a specific target
func buildForTarget(target *CrossCompileTarget, cFiles []string, baseName, sourceDir string, hasRaylib bool, raylibPath string, hasSDL bool, sdlRoot string, hasBox2D bool, box2dRoot string, hasBox3D bool, box3dRoot string) error {
	// Create output directory
	if err := os.MkdirAll(target.OutputDir, 0755); err != nil {
		return fmt.Errorf("failed to create output directory: %v", err)
	}

	executable := filepath.Join(target.OutputDir, baseName+target.Extension)
	if target.Name == "android" {
		// SDLActivity loads libmain.so and calls its exported SDL_main.
		executable = filepath.Join(target.OutputDir, "libmain.so")
	}

	// Build compile/link argument lists separately so ccache can cache the
	// compile step (the 25s gcc -O3 pass). Compile flags (-O, -W, -I, -D,
	// zig -target) go to cflags; link-only items (.a archives, -l*, -L*,
	// -framework, emcc -s/--shell-file/--preload-file) go to ldflags.
	cflags := append([]string{}, target.Args...)
	ldflags := []string{}
	addCompile := func(f ...string) { cflags = append(cflags, f...) }
	addLink := func(f ...string) { ldflags = append(ldflags, f...) }

	if target.Name == "web" {
		// These select the output format and runtime layout. Emscripten
		// accepts them only while linking; passing them to every `-c` call
		// produces a stream of ignored-linker-setting warnings.
		addLink("-s", "WASM=1")
	}
	if target.Name == "android" {
		// A shared library, not an ELF executable. 16 KB page alignment is
		// required for Play apps targeting Android 15+.
		addLink("-shared", "-Wl,-soname,libmain.so",
			"-Wl,-z,max-page-size=16384", "-Wl,--no-undefined")
	}

	if hasRaylib {
		raylibFlags, err := getRaylibFlags(target, raylibPath, sourceDir)
		if err != nil {
			return err
		}
		for i := 0; i < len(raylibFlags); i++ {
			f := raylibFlags[i]
			switch {
			case strings.HasPrefix(f, "-I"), strings.HasPrefix(f, "-D"):
				addCompile(f)
			case strings.HasPrefix(f, "-L"), strings.HasPrefix(f, "-l"):
				addLink(f)
			case f == "-framework":
				addLink(f)
				if i+1 < len(raylibFlags) {
					i++
					addLink(raylibFlags[i])
				}
			case strings.HasPrefix(f, "-s"):
				// Emscripten runtime/linker settings are not compile flags.
				addLink(f)
				if i+1 < len(raylibFlags) && !strings.HasPrefix(raylibFlags[i+1], "-") {
					i++
					addLink(raylibFlags[i])
				}
			case strings.HasPrefix(f, "--"):
				addLink(f)
			case strings.HasSuffix(f, ".a"), strings.HasSuffix(f, ".lib"):
				addLink(f)
			default:
				addLink(f)
			}
		}
	} else {
		addLink("-lm")
	}
	if hasSDL {
		if target.Name == "linux" {
			for _, f := range sdlLinkArgs(sdlRoot) {
				if strings.HasPrefix(f, "-I") {
					addCompile(f)
				} else {
					addLink(f)
				}
			}
		} else if sdlRoot != "" {
			addCompile("-I" + filepath.Join(sdlRoot, "include"))
		}
		if target.Name == "windows" {
			sdlWin := filepath.Join(sourceDir, "libs", "windows", "libSDL3.a")
			if _, err := os.Stat(sdlWin); err == nil {
				addLink(sdlWin)
				addLink("-lole32", "-loleaut32", "-luuid", "-lsetupapi", "-limm32", "-lversion", "-ladvapi32", "-lshell32")
			}
		}
		if target.Name == "web" {
			addLink("-sUSE_SDL=3")
		}
		if target.Name == "android" {
			// The export stages the NDK-built SDL3 shared library next to the
			// raylib archive. Its SONAME is libSDL3.so, so the APK only needs
			// to ship this one file in lib/arm64-v8a/.
			sdlAndroid := filepath.Join(sourceDir, "libs", "android", "arm64-v8a", "libSDL3.so")
			if _, err := os.Stat(sdlAndroid); err == nil {
				addLink(sdlAndroid)
			} else {
				return fmt.Errorf("android build requires %s (stage atoy/libs/android/arm64-v8a/libSDL3.so)", sdlAndroid)
			}
		}
	}
	if hasBox2D {
		for _, f := range box2dLinkArgs(box2dRoot, target.Name) {
			if strings.HasPrefix(f, "-I") || strings.HasPrefix(f, "-D") {
				addCompile(f)
			} else {
				addLink(f)
			}
		}
	}
	if hasBox3D {
		if target.Name == "linux" {
			for _, f := range box3dLinkArgs(box3dRoot) {
				if strings.HasPrefix(f, "-I") {
					addCompile(f)
				} else {
					addLink(f)
				}
			}
		} else if target.Name == "android" {
			// Box2D has an arm64 archive; box3d does not yet. Keep the
			// engine's 3D physics stub for Android instead of leaving
			// unresolved b3* symbols.
			if box3dRoot != "" {
				addCompile("-I" + box3dIncludeDir(box3dRoot))
			}
			addCompile("-DATOY_NO_PHYSICS3D")
			addCompile("-DBELL_NO_PHYSICS3D")
		} else if box3dRoot != "" {
			addCompile("-I" + box3dIncludeDir(box3dRoot))
		}
	}
	if target.Name == "web" {
		shellFile := filepath.Join(sourceDir, "web_shell.html")
		if _, err := os.Stat(shellFile); err == nil {
			addLink("--shell-file", shellFile)
		}
		pakFile := filepath.Join(sourceDir, "game.pak")
		if _, err := os.Stat(pakFile); err == nil {
			addLink("--preload-file", pakFile+"@/game.pak")
		}
	}
	for _, d := range buildDefines {
		addCompile("-D" + d)
	}

	if target.Name == "android" {
		// SDLActivity dlopens libmain.so, looks up SDL_main and calls it.
		// The generated program still has a plain main(), so this tiny shim
		// bridges the two and gives the process a writable working directory
		// (APK assets and the .so directory are not writable). It also
		// supplies the few desktop-only symbols the generated C and raylib's
		// Android core reference.
		entry := filepath.Join(target.OutputDir, "bell_android_entry.c")
		const entrySource = `/* Generated by the Ahoy Android target. Do not edit. */
#include <stdio.h>
#include <stdlib.h>
#include <unistd.h>

extern int main();
extern const char *SDL_GetAndroidInternalStoragePath(void);

/* raylib's Android rcore.o defines __wrap_fopen and needs its real
 * counterpart. Atoy's own fopen calls are not wrapped on the SDL path. */
FILE *__real_fopen(const char *path, const char *mode) { return fopen(path, mode); }

/* bionic has no glibc backtrace; the crash reporter becomes a no-op. */
int backtrace(void **buffer, int size) { (void)buffer; (void)size; return 0; }
void backtrace_symbols_fd(void *const *buffer, int size, int fd) { (void)buffer; (void)size; (void)fd; }

int SDL_main(int argc, char **argv) {
    const char *dir = SDL_GetAndroidInternalStoragePath();
    (void)argc; (void)argv;
    if (dir != NULL && dir[0] != '\0') (void)chdir(dir);
    return main();
}
`
		if err := os.WriteFile(entry, []byte(entrySource), 0644); err != nil {
			return fmt.Errorf("writing Android entry shim: %v", err)
		}
		cFiles = append(cFiles, entry)
	}

	// Compile step. tcc is a single-pass compiler and re-parses every
	// header per TU, so for tcc builds we concatenate all TUs into one
	// file (unity build) for speed; gcc/clang keep per-TU .o for ccache.
	isTCC := strings.EqualFold(filepath.Base(target.Compiler), "tcc") || strings.EqualFold(filepath.Base(target.Compiler), "tcc.exe")
	var objFiles []string
	if isTCC {
		// tcc is single-pass: concatenate all TUs into one file (unity
		// build) for speed. Include guards in engine headers prevent
		// redefinition across the concatenated includes.
		combined := filepath.Join(target.OutputDir, baseName+"_unity.c")
		// Unity build: concatenate all TUs, but deduplicate #include and
		// #define lines so headers without include guards are only
		// processed once (robust against missing guards in projects).
		var buf strings.Builder
		seenInc := make(map[string]bool)
		seenDef := make(map[string]bool)
		for _, cf := range cFiles {
			data, err := os.ReadFile(cf)
			if err != nil {
				return fmt.Errorf("reading %s: %v", cf, err)
			}
			for _, line := range strings.Split(string(data), "\n") {
				tl := strings.TrimSpace(line)
				if strings.HasPrefix(tl, "#include") {
					if seenInc[tl] {
						continue
					}
					seenInc[tl] = true
				} else if strings.HasPrefix(tl, "#define AHOY_MAIN_TU") {
					if seenDef[tl] {
						continue
					}
					seenDef[tl] = true
				}
				buf.WriteString(line)
				buf.WriteString("\n")
			}
			buf.WriteString("\n")
		}
		if err := os.WriteFile(combined, []byte(buf.String()), 0644); err != nil {
			return fmt.Errorf("writing unity file: %v", err)
		}
		objFile := filepath.Join(target.OutputDir, baseName+".o")
		objFiles = append(objFiles, objFile)
		compileArgs := append([]string{}, cflags...)
		compileArgs = append(compileArgs, "-c", combined, "-o", objFile)
		compiler := target.Compiler
		cmd := exec.Command(compiler, compileArgs...)
		output, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("compilation failed for %s (unity):\n%s", target.Name, output)
		}
	} else {
		for _, cf := range cFiles {
			tuBase := strings.TrimSuffix(filepath.Base(cf), ".c")
			objFile := filepath.Join(target.OutputDir, tuBase+".o")
			objFiles = append(objFiles, objFile)
			compileArgs := append([]string{}, cflags...)
			compileArgs = append(compileArgs, "-c", cf, "-o", objFile)
			compiler := target.Compiler
			if os.Getenv("AHOY_CCACHE") != "0" {
				if cc, err := exec.LookPath("ccache"); err == nil {
					base := filepath.Base(compiler)
					if base == "gcc" || base == "clang" || base == "cc" {
						compileArgs = append([]string{compiler}, compileArgs...)
						compiler = cc
					}
				}
			}
			if len(target.Args) > 0 && target.Args[0] == "cc" {
				// target.Args already starts with "cc"; compiler is zig.
				compiler = target.Compiler
			}
			cmd := exec.Command(compiler, compileArgs...)
			output, err := cmd.CombinedOutput()
			if err != nil {
				return fmt.Errorf("compilation failed for %s (%s):\n%s", target.Name, cf, output)
			}
		}
	}

	// Link step
	linkArgs := append([]string{}, objFiles...)
	linkArgs = append(linkArgs, ldflags...)
	linkArgs = append(linkArgs, "-o", executable)
	linkCompiler := target.Compiler
	linkPrefix := []string{}
	if len(target.Args) > 0 && target.Args[0] == "cc" {
		linkPrefix = append(linkPrefix, "cc")
		linkPrefix = append(linkPrefix, target.Args[1:]...)
	}
	linkCmd := exec.Command(linkCompiler, append(linkPrefix, linkArgs...)...)
	linkOutput, err := linkCmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("link failed for %s:\n%s", target.Name, linkOutput)
	}

	// Copy assets
	if err := copyAssets(sourceDir, target.OutputDir); err != nil {
		fmt.Printf("⚠ Warning: Failed to copy assets to %s: %v\n", target.OutputDir, err)
	}

	fmt.Printf("✓ Built %s: %s\n", target.Name, executable)
	return nil
}

// pthreadFlags returns the threading library flags for the host platform. The
// job system uses pthreads; Windows has no -lpthread.
// raceAwareRunCommand runs the built program. On Linux, ThreadSanitizer
// needs a reduced ASLR entropy mapping to start (otherwise it aborts with
// "unexpected memory mapping"); setarch -R provides that without asking the
// user to remember a wrapper.
// printCPUProfile runs gprof on the gmon.out a -pg program just wrote and
// prints a Go-pprof-style top list. The full flat profile is saved beside the
// executable. Normal builds never call this.
func printCPUProfile(executable, outputDir, baseName string, top int) {
	gprofPath, err := exec.LookPath("gprof")
	if err != nil {
		fmt.Println("\nCPU profile: gprof not found; install binutils or drop -profile")
		return
	}
	if _, err := os.Stat("gmon.out"); err != nil {
		fmt.Println("\nCPU profile: no gmon.out written (did the program run long enough?)")
		return
	}
	cmd := exec.Command(gprofPath, "-b", "-p", executable, "gmon.out")
	out, err := cmd.CombinedOutput()
	if err != nil {
		fmt.Printf("\nCPU profile: gprof failed: %v\n%s\n", err, string(out))
		return
	}
	report := string(out)
	reportPath := filepath.Join(outputDir, baseName+".gprof.txt")
	if err := os.WriteFile(reportPath, []byte(report), 0o644); err != nil {
		fmt.Printf("\nCPU profile: could not write %s: %v\n", reportPath, err)
	}
	lines := strings.Split(report, "\n")
	dataStart := -1
	for i, line := range lines {
		if strings.Contains(line, "time") && strings.Contains(line, "seconds") && strings.Contains(line, "name") {
			dataStart = i + 1
			break
		}
	}
	fmt.Printf("\nCPU profile (gprof flat; %s%s):\n", reportPath, func() string {
		if top > 0 {
			return fmt.Sprintf(", top %d", top)
		}
		return ""
	}())
	if dataStart < 0 {
		fmt.Print(report)
		return
	}
	shown := 0
	for _, line := range lines[dataStart:] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		// gprof inserts a blank line before the explanatory footer.
		if strings.HasPrefix(strings.TrimSpace(line), "Copyright") ||
			strings.HasPrefix(strings.TrimSpace(line), "Flat profile") {
			break
		}
		fmt.Println(line)
		shown++
		if top > 0 && shown >= top {
			break
		}
	}
	fmt.Printf("\n(full report: %s)\n", reportPath)
}

func raceAwareRunCommand(executable string) *exec.Cmd {
	if raceDetector && runtime.GOOS == "linux" {
		if _, err := exec.LookPath("setarch"); err == nil {
			arch := runtime.GOARCH
			if out, err := exec.Command("uname", "-m").Output(); err == nil {
				if s := strings.TrimSpace(string(out)); s != "" {
					arch = s
				}
			}
			return exec.Command("setarch", arch, "-R", executable)
		}
	}
	return exec.Command(executable)
}

func pthreadFlags() []string {
	if runtime.GOOS == "windows" {
		return nil
	}
	return []string{"-lpthread"}
}

// defineList collects -D NAME flags. Names are made available to `when NAME:`
// blocks, which emit #ifdef NAME into the generated C.
// stringListFlag collects a repeatable, comma-separated flag (-I dir).
type stringListFlag []string

func (d *stringListFlag) String() string { return strings.Join(*d, ",") }

func (d *stringListFlag) Set(value string) error {
	for _, part := range strings.Split(value, ",") {
		if name := strings.TrimSpace(part); name != "" {
			*d = append(*d, name)
		}
	}
	return nil
}

type defineList []string

func (d *defineList) String() string { return strings.Join(*d, ",") }

func (d *defineList) Set(value string) error {
	for _, part := range strings.Split(value, ",") {
		if name := strings.TrimSpace(part); name != "" {
			*d = append(*d, name)
		}
	}
	return nil
}

// quietWarnings suppresses warning diagnostics (errors still fail).
var quietWarnings bool

// diagnosticsJSONOutput makes printDiagnostics emit a machine-readable JSON
// array instead of human-readable file:line:column lines (-diagnostics-json).
var diagnosticsJSONOutput bool

// buildDefines is the resolved -D list, appended to every C compile.
var buildDefines []string

// withDefines appends the -D flags for `when` blocks to a compiler argument list.
func withDefines(args []string) []string {
	for _, name := range buildDefines {
		args = append(args, "-D"+name)
	}
	return args
}

// hostOSDefines returns the automatic OS names for `when OS then` blocks.
// The codegen maps these to predefined C macros, so these -D flags only
// help user C code; the `when` gating itself never depends on them.
// An explicit -target overrides the host (cross-builds gate on the target).
func hostOSDefines(target string) []string {
	switch strings.ToLower(strings.TrimSpace(target)) {
	case "windows":
		return []string{"WINDOWS"}
	case "linux":
		return []string{"LINUX", "POSIX", "UNIX"}
	case "macos", "darwin":
		return []string{"MACOS", "POSIX", "UNIX"}
	case "web", "emscripten", "wasm":
		return []string{"WEB", "POSIX", "UNIX"}
	case "android":
		return []string{"ANDROID", "POSIX", "UNIX"}
	case "all":
		// Each C target keeps its own predefined macro; still expose the
		// host pair so host-side tools keep a sane default.
		return hostOSFromRuntime()
	case "":
		return hostOSFromRuntime()
	}
	return hostOSFromRuntime()
}

func hostOSFromRuntime() []string {
	switch runtime.GOOS {
	case "windows":
		return []string{"WINDOWS"}
	case "darwin":
		return []string{"MACOS", "POSIX", "UNIX"}
	default:
		return []string{"LINUX", "POSIX", "UNIX"}
	}
}

// watchHeapMB samples the Go heap every interval; after two consecutive
// samples above capMB it calls onFire (in MB) and keeps sampling — the
// caller decides whether to exit. Two consecutive samples (rather than one)
// mean a single legitimate spike can't trip it. Returns a stop function.
func watchHeapMB(capMB int, interval time.Duration, onFire func(mb float64)) func() {
	capBytes := uint64(capMB) * bytesPerMiB
	stop := make(chan struct{})
	go func() {
		over := 0
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				if m.HeapAlloc > capBytes {
					over++
					if over >= heapWatchConsecutiveSamples {
						onFire(float64(m.HeapAlloc) / float64(bytesPerMiB))
					}
				} else {
					over = 0
				}
			}
		}
	}()
	return func() { close(stop) }
}

func main() {
	// Command-style entry points (ahoy test/repl/dap/keygen/sign-lock).
	if maybeRunSubcommand(os.Args[1:]) {
		return
	}
	// `ahoy -f -`: compile/lint source from stdin via a temp file + subprocess.
	if handled, code := maybeRunStdinCompile(os.Args[1:]); handled {
		os.Exit(code)
	}
	// Define CLI flags
	fileFlag := flag.String("f", "", "Input .ahoy source file")
	runFlag := flag.Bool("r", false, "Run the compiled C program after compilation")
	noRunFlag := flag.Bool("no-run", false, "Compile the executable without running it (debugger build tasks)")
	callFlag := flag.String("call", "", "Run a declared function instead of main (editor function run buttons)")
	seaFlag := flag.Bool("sea", false, "Compile the generated C with the ahoy-sea compiler (instead of tcc) for speed comparison")
	tokenPassFlag := flag.Bool("token-pass", false, "With -sea: use the experimental token-stream backend (falls back to single-pass, then default)")
	formatFlag := flag.Bool("format", false, "Format the source file")
	formatAllFlag := flag.Bool("format-all", false, "With -format, format every .ahoy file in the program and its directory imports")
	formatWidthFlag := flag.Int("format-width", ahoy.DefaultFormatMaxWidth, "Format: max columns for an inlined if/else or function line")
	formatLoopWidthFlag := flag.Int("format-loop-width", ahoy.DefaultFormatLoopMaxWidth, "Format: max columns for an inlined loop body")
	formatSwitchWidthFlag := flag.Int("format-switch-width", ahoy.DefaultFormatSwitchMaxWidth, "Format: max columns for an inlined switch arm")
	lintFlag := flag.Bool("lint", false, "Run linter to check for errors without compiling")
	releaseFlag := flag.Bool("release", false, "Use optimizing compiler (gcc/clang) for release build")
	debugFlag := flag.Bool("show_leaks", false, "Enable memory leak detection with AddressSanitizer (gcc: -fsanitize=address)")
	debugInfoFlag := flag.Bool("debug-info", false, "Build with gcc/clang -g -O0 and DWARF source mappings for gdb/lldb")
	targetFlag := flag.String("target", "", "Cross-compile target: linux, windows, web, macos, or all")
	incFlag := flag.Bool("cache", false, "Enable incremental builds (cache parsed files)")
	runCacheFlag := flag.Bool("cache-run", false, "Reuse the previously built executable when inputs are unchanged; changed sources rebuild incrementally through the object cache")
	maxmemFlag := flag.Int("maxmem", defaultMaxCompilerHeapMB, "Abort the build if the compiler heap exceeds this many MB (0 disables)")
	profCompFlag := flag.Bool("profile_compiler", false, "Enable CPU profiling of compiler (creates pprof file)")
	profileFlag := flag.Bool("profile", false, "Profile the compiled program with gprof (implies -r; forces gcc/clang -pg)")
	profileTopFlag := flag.Int("profile-top", 25, "Number of functions in the -profile report (0 = full flat profile)")
	genStdlibFlag := flag.Bool("gen_stdlib_docs", false, "Generate stdlib documentation as .ahoy file")
	hotReloadFlag := flag.Bool("hotreload", false, "Enable hot code reloading (keeps window open, reloads on file changes) - development only")
	coldReloadFlag := flag.Bool("coldreload", false, "Enable cold reload (auto-recompile and restart on file changes) - development only")
	singleTUFlag := flag.Bool("single-tu", false, "Force single-translation-unit codegen (legacy fallback)")
	typedIRFlag := flag.Bool("typed-ir", false, "Use the experimental typed-IR -> portable C11 backend (legacy codegen remains the default)")
	typedIRBackendFlag := flag.String("typed-ir-backend", "c11", "Typed IR backend: c11 (default), llvm-ir, wasm, or sea (native, Linux/ELF)")
	outputNameFlag := flag.String("o", "", "Override output executable name (default: input file basename)")
	outputDirFlag := flag.String("output-dir", "", "Directory for generated C/header files (default: output)")
	arenaRoutingFlag := flag.String("arena-routing", "off", "Arena routing level: off|temps|locals|all")
	arenaMarksFlag := flag.Bool("arena-marks", true, "Emit watermark marks/rewinds")
	frameBumpFlag := flag.Bool("frame-bump", true, "Frame-bump arena: reset once per frame instead of per-function watermarks")
	structAliasFlag := flag.Bool("struct-alias", true, "Alias large struct locals read from arrays instead of copying")
	inlineSlotFlag := flag.Bool("inline-array-slot", true, "Inline bounds check for simple array accesses")
	fstringLegacyFlag := flag.Bool("fstring-legacy", false, "Use legacy static f-string buffers")
	noSemanticsFlag := flag.Bool("no_semantics", false, "Skip semantic validation (type errors, undeclared names, duplicate definitions)")
	strictFlag := flag.Bool("strict", false, "Enable strict lint warnings (unused variables, unreachable code, array-type contradictions, division by zero, view safety)")
	quietFlag := flag.Bool("quiet", false, "Suppress warnings (errors still fail); for clean Atoy runs")
	diagnosticsJSONFlag := flag.Bool("diagnostics-json", false, "Emit compiler diagnostics as JSON (use with -lint for a machine-readable result)")
	werrorFlag := flag.Bool("Werror", false, "Enable strict lint warnings and treat warnings as errors (exit 1 when any warning is reported)")
	fastFlag := flag.Bool("fast", false, "Disable runtime array bounds checks (opt-in: only for programs proven in-bounds; violations become silent memory bugs)")
	checkedArithFlag := flag.Bool("checked-arith", false, "Trap int overflow and division by zero at runtime (debug safety option)")
	noCrashLinesFlag := flag.Bool("no-crash-lines", false, "Disable volatile crash-location stores (keeps bounds checks and #line diagnostics)")
	raceFlag := flag.Bool("race", false, "Build with ThreadSanitizer (gcc/clang) to report data races in concurrent programs")
	defines := defineList{}
	flag.Var(&defines, "D", "Define NAME for `when NAME:` blocks (repeatable, comma-separated)")
	editionFlag := flag.String("edition", "2026-11", "Language edition: legacy or a dated edition such as 2026-11")
	lockFlag := flag.Bool("lock", false, "Generate ahoy.lock from ahoy.toml and exit")
	// -emit-c: run the normal front-end + C codegen, then write one unity C
	// translation unit and exit. No .c/.h files are written, no C compiler is
	// invoked, and no program is run. Used by the sea compiler's in-memory
	// bridge (see PLAN_INMEMORY_INCREMENTAL.md).
	emitCFlag := flag.Bool("emit-c", false, "Emit unity C on stdout (or -emit-c-out) and exit")
	emitCOutFlag := flag.String("emit-c-out", "-", "Output for -emit-c: path, or - for stdout")
	emitManifestFlag := flag.String("emit-manifest", "", "Write the -emit-c build manifest JSON to this path")
	// -from-c: convert a C header (.h) to .ahoy declarations and exit (no C
	// compile, no run). -from-c-arena records the allocation strategy for
	// Phase 2 body conversion; header mode converts declarations only.
	fromCFlag := flag.Bool("from-c", false, "Convert a C header/source file (-f) to .ahoy and exit")
	fromCOutFlag := flag.String("from-c-out", "", "Output for -from-c: path, or - for stdout (default: input name with .ahoy)")
	fromCModeFlag := flag.String("from-c-mode", "auto", "Conversion mode: auto, doc, decls, or full (.c bodies; Phase 2)")
	fromCArenaFlag := flag.String("from-c-arena", "preserve", "Allocation strategy for converted bodies: preserve, owned, frame, or scene")
	fromCReportFlag := flag.String("from-c-report", "", "Write the -from-c JSON conversion report to this path")
	fromCStrictFlag := flag.Bool("from-c-strict", false, "Fail -from-c on the first unsupported C construct")
	fromCTargetFlag := flag.String("from-c-target", "", "C ABI for -from-c type mapping: linux/macos/web (LP64 long) or windows (LLP64 long)")
	fromCNoFormatFlag := flag.Bool("from-c-no-format", false, "Skip the formatter pass on -from-c output (debug aid)")
	var fromCIncDirs stringListFlag
	flag.Var(&fromCIncDirs, "I", "Include path for -from-c (repeatable)")
	helpFlag := flag.Bool("h", false, "Show help")

	flag.Parse()

	// A debugger build task needs the executable but must not launch the
	// program (which would run it once before the debug session). -no-run
	// therefore implies compilation, while -r still controls execution.
	compileAndRun := *runFlag || *noRunFlag
	runProgram := *runFlag && !*noRunFlag

	// In -emit-c mode stdout is the generated C, so every diagnostic and
	// status line must go to stderr. Restored right before the C is written.
	realStdout := os.Stdout
	if *emitCFlag {
		os.Stdout = os.Stderr
	}

	// Advisory lint warnings are opt-in: -strict turns them on, and -Werror
	// implies it because otherwise there would be no warnings to fail on.
	ahoy.StrictLint = *strictFlag || *werrorFlag
	noBoundsChecks = *fastFlag
	checkedArithmetic = *checkedArithFlag
	releaseCodegen = *releaseFlag
	raceDetector = *raceFlag
	profileProgram = *profileFlag
	debugInfo = *debugInfoFlag
	currentEdition = *editionFlag
	currentCallTarget = *callFlag
	ArenaDebug = *debugFlag
	if debugInfo && os.Getenv("AHOY_CRASH_BACKTRACE") == "" {
		os.Setenv("AHOY_CRASH_BACKTRACE", "1")
	}
	quietWarnings = *quietFlag
	diagnosticsJSONOutput = *diagnosticsJSONFlag

	if profileProgram {
		// A profile is only useful after a run.
		*runFlag = true
		runProgram = true
		compileAndRun = true
		if *emitCFlag {
			fmt.Println("Error: -profile cannot be combined with -emit-c")
			os.Exit(1)
		}
		if *raceFlag || *debugFlag || *hotReloadFlag || *coldReloadFlag {
			fmt.Println("Error: -profile cannot be combined with -race, -show_leaks, -hotreload or -coldreload")
			os.Exit(1)
		}
		if *incFlag || *seaFlag || *targetFlag != "" {
			fmt.Println("Error: -profile cannot be combined with -cache, -sea or -target")
			os.Exit(1)
		}
	}

	// `when RELEASE then` lets engine and game code gate release-only work
	// (e.g. auto-VAT's bake) without needing its own flag. Dev builds simply
	// do not see the define.
	if *releaseFlag {
		defines = append(defines, "RELEASE")
	}

	// Language editions use the same dated tag scheme as dev-* releases
	// (YYYY-MM). Unknown dates are rejected instead of silently compiling
	// source under the wrong rule set.
	// Validate the edition without injecting a `when` define: adding a define
	// changes generated C for every program and would inflate the GNU-construct
	// budget. Editions are recorded in build manifests and exposed to source
	// through future edition-aware checks, not as a blanket AST define.
	if _, err := editionDefine(*editionFlag); err != nil {
		fmt.Printf("Error: %v\n", err)
		os.Exit(1)
	}

	// Auto OS defines for `when WINDOWS/LINUX/MACOS/POSIX/WEB then`.
	// The codegen maps these to the C toolchain's predefined macros
	// (_WIN32, __linux__, ...), so the -D flags here are a convenience for
	// user C code that tests #ifdef LINUX etc. The target flag wins over
	// the host OS so cross-builds (`-target windows` from linux) gate
	// correctly; `-target all` and `-target web` define WEB plus the host
	// pair is left alone (each C target keeps its own predefined macro).
	defines = append(defines, hostOSDefines(*targetFlag)...)

	buildDefines = defines
	singleTU = *singleTUFlag
	arenaRoutingLevel = *arenaRoutingFlag
	arenaMarksEnabled = *arenaMarksFlag
	frameBumpArena = *frameBumpFlag
	structAlias = *structAliasFlag
	inlineArraySlot = *inlineSlotFlag
	fstringLegacy = *fstringLegacyFlag

	// Check for conflicting flags
	if *hotReloadFlag && *releaseFlag {
		fmt.Println("Error: -hotreload cannot be used with -release flag")
		fmt.Println("Hot reload is for development only. Remove -release flag.")
		os.Exit(1)
	}

	if *coldReloadFlag && *releaseFlag {
		fmt.Println("Error: -coldreload cannot be used with -release flag")
		fmt.Println("Cold reload is for development only. Remove -release flag.")
		os.Exit(1)
	}

	if *hotReloadFlag && *coldReloadFlag {
		fmt.Println("Error: Cannot use both -hotreload and -coldreload")
		fmt.Println("Choose one reload mode.")
		os.Exit(1)
	}

	// The typed C11 backend can feed the sea compiler and both reload modes.
	// LLVM IR, WASM and the in-process Sea driver have no patchable C
	// translation unit for those paths.
	if *typedIRFlag && (isLLVMIRBackendName(*typedIRBackendFlag) || isWASMIRBackendName(*typedIRBackendFlag) || isSEAIRBackendName(*typedIRBackendFlag)) &&
		(*hotReloadFlag || *coldReloadFlag || *seaFlag) {
		fmt.Println("Error: this typed-IR backend cannot be combined with -hotreload, -coldreload, or -sea")
		fmt.Println("Those modes need a C translation unit; use the default c11 backend.")
		os.Exit(1)
	}
	if !*typedIRFlag && *typedIRBackendFlag != "c11" {
		fmt.Fprintln(os.Stderr, "Note: -typed-ir-backend only applies with -typed-ir; ignoring it for this build")
	}
	// The Sea backend produces a native executable rather than a byte stream,
	// so it is a driver like LLVM/WASM, not a Backend.Emit implementation.
	if *typedIRFlag && !isSEAIRBackendName(*typedIRBackendFlag) {
		if _, err := typedir.BackendByName(*typedIRBackendFlag); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			os.Exit(1)
		}
	}

	// -token-pass selects a sea C backend; without -sea no sea compiler
	// runs, so say so instead of silently ignoring the flag.
	if *tokenPassFlag && !*seaFlag {
		fmt.Fprintln(os.Stderr, "Note: -token-pass only affects -sea builds; ignoring it for this build")
	}

	// Heap watchdog: abort a runaway build instead of OOMing the machine
	// (a validation pathology once allocated gigabytes here). Fires only
	// after two consecutive over-cap samples, so one legitimate spike can't
	// kill a healthy build. Covers Go-heap phases (parse/lint/codegen);
	// the C compiler subprocess is outside it. -maxmem 0 disables it.
	if *maxmemFlag > 0 {
		stopWatch := watchHeapMB(*maxmemFlag, heapWatchInterval, func(mb float64) {
			fmt.Fprintf(os.Stderr, "fatal: compiler heap %.0f MB exceeds -maxmem %d MB sustained; aborted to protect the system (raise -maxmem if this build legitimately needs more)\n", mb, *maxmemFlag)
			os.Exit(3)
		})
		defer stopWatch()
	}

	// Start CPU profiling if requested
	if *profCompFlag {
		// Get current working directory name for profile filename
		cwd, err := os.Getwd()
		if err != nil {
			fmt.Printf("Error getting current directory: %v\n", err)
			os.Exit(1)
		}
		dirName := filepath.Base(cwd)
		profileName := fmt.Sprintf("%s_cpu.pprof", dirName)

		f, err := os.Create(profileName)
		if err != nil {
			fmt.Printf("Error creating profile file: %v\n", err)
			os.Exit(1)
		}
		defer f.Close()

		if err := pprof.StartCPUProfile(f); err != nil {
			fmt.Printf("Error starting CPU profile: %v\n", err)
			os.Exit(1)
		}
		defer pprof.StopCPUProfile()

		fmt.Printf("CPU profiling enabled, writing to %s\n", profileName)
	}

	// Start total timing
	totalStart := time.Now()

	// Initialize incremental build cache
	cacheStart := time.Now()
	InitBuildCache(*incFlag)
	defer GetBuildCache().SaveAndClose()
	cacheTime := time.Since(cacheStart)

	// Generate stdlib documentation if requested
	if *genStdlibFlag {
		output := GenerateStdlibAhoyFile()

		// Get cache directory
		cacheDir, err := os.UserCacheDir()
		if err != nil {
			homeDir, err := os.UserHomeDir()
			if err != nil {
				fmt.Printf("Error getting home directory: %v\n", err)
				os.Exit(1)
			}
			cacheDir = filepath.Join(homeDir, ".cache")
		}

		// Create ahoy cache directory
		ahoyCacheDir := filepath.Join(cacheDir, "ahoy")
		if err := os.MkdirAll(ahoyCacheDir, 0755); err != nil {
			fmt.Printf("Error creating cache directory: %v\n", err)
			os.Exit(1)
		}

		// Write to cache directory
		filename := filepath.Join(ahoyCacheDir, "ahoy_stdlib.ahoy")
		err = os.WriteFile(filename, []byte(output), 0644)
		if err != nil {
			fmt.Printf("Error writing stdlib documentation: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("✓ Generated stdlib documentation: %s\n", filename)
		return
	}

	// -from-c: pure text conversion, exits before any package loading or C
	// compilation (the -format/-gen_stdlib_docs precedent).
	if *fromCFlag {
		if *fileFlag == "" {
			fmt.Println("Error: -from-c needs an input file: -f <file.c|file.h> -from-c")
			os.Exit(1)
		}
		conflicts := []struct {
			on   bool
			name string
		}{
			{*runFlag, "-r"}, {*noRunFlag, "-no-run"}, {*releaseFlag, "-release"},
			{*hotReloadFlag, "-hotreload"}, {*coldReloadFlag, "-coldreload"},
			{*seaFlag, "-sea"}, {*typedIRFlag, "-typed-ir"}, {*emitCFlag, "-emit-c"},
			{*raceFlag, "-race"}, {*debugFlag, "-show_leaks"}, {*profileFlag, "-profile"},
			{*formatFlag, "-format"}, {*lintFlag, "-lint"}, {*lockFlag, "-lock"},
			{*callFlag != "", "-call"}, {*targetFlag != "", "-target"},
		}
		for _, c := range conflicts {
			if c.on {
				fmt.Printf("Error: -from-c cannot be combined with %s\n", c.name)
				os.Exit(1)
			}
		}
		os.Exit(runFromC(cConvertOptions{
			Input:      *fileFlag,
			Out:        *fromCOutFlag,
			Mode:       *fromCModeFlag,
			Arena:      *fromCArenaFlag,
			ReportPath: *fromCReportFlag,
			Strict:     *fromCStrictFlag,
			NoFormat:   *fromCNoFormatFlag,
			IncDirs:    []string(fromCIncDirs),
			Defines:    defines,
			Target:     *fromCTargetFlag,
		}))
	}

	// Upfront checks. The entry file is read and tokenized here only for
	// --format and --lint, which operate on it directly. A normal build loads
	// every file (including this one) through the package manager below.
	// Ensure stdlib is in cache (for LSP goto definition support)
	_ = EnsureStdlibExists()

	if *helpFlag || (*fileFlag == "" && !*formatFlag) {
		showHelp()
		return
	}

	sourceFile := *fileFlag

	// Check if file exists
	if _, err := os.Stat(sourceFile); os.IsNotExist(err) {
		fmt.Printf("Error: File '%s' not found\n", sourceFile)
		os.Exit(1)
	}

	var lintTokens []ahoy.Token
	var lintLexicalErrors []ahoy.ParseError
	var lintContent string
	if *formatFlag || *lintFlag {
		// Format every file in the program/package (or a whole directory)
		// before reading the entry: the entry may itself be a directory.
		if *formatFlag && *formatAllFlag {
			formatterOptions = ahoy.FormatOptions{
				Indent:         ahoy.DefaultFormatIndent,
				MaxWidth:       *formatWidthFlag,
				LoopMaxWidth:   *formatLoopWidthFlag,
				SwitchMaxWidth: *formatSwitchWidthFlag,
			}
			for _, path := range collectFormatFiles(sourceFile) {
				content, readErr := os.ReadFile(path)
				if readErr != nil {
					fmt.Printf("Error reading %s: %v\n", path, readErr)
					os.Exit(1)
				}
				formatted := formatSource(string(content))
				if writeErr := os.WriteFile(path, []byte(formatted), 0644); writeErr != nil {
					fmt.Printf("Error writing formatted file %s: %v\n", path, writeErr)
					os.Exit(1)
				}
				fmt.Printf("Formatted %s\n", path)
			}
			return
		}

		// Read source file
		content, err := os.ReadFile(sourceFile)
		if err != nil {
			fmt.Printf("Error reading file: %v\n", err)
			os.Exit(1)
		}

		// Format if requested
		if *formatFlag {
			formatterOptions = ahoy.FormatOptions{
				Indent:         ahoy.DefaultFormatIndent,
				MaxWidth:       *formatWidthFlag,
				LoopMaxWidth:   *formatLoopWidthFlag,
				SwitchMaxWidth: *formatSwitchWidthFlag,
			}
			formatted := formatSource(string(content))
			err = os.WriteFile(sourceFile, []byte(formatted), 0644)
			if err != nil {
				fmt.Printf("Error writing formatted file: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("Formatted %s\n", sourceFile)
			return
		}

		// Tokenize for the lint pass below.
		lintContent = string(content)
		lintTokens, lintLexicalErrors = ahoy.TokenizeWithDiagnostics(lintContent)
		for i := range lintLexicalErrors {
			if lintLexicalErrors[i].File == "" {
				lintLexicalErrors[i].File = sourceFile
			}
		}
	}

	// Lint mode
	if *lintFlag {
		var ast *ahoy.ASTNode
		var diagnostics []ahoy.ParseError
		if *noSemanticsFlag {
			ast, diagnostics = ahoy.ParseSyntaxWithPath(lintTokens, sourceFile)
		} else {
			ast, diagnostics = ahoy.ParseLintWithPath(lintTokens, sourceFile)
		}
		diagnostics = append(append([]ahoy.ParseError(nil), lintLexicalErrors...), diagnostics...)
		sources := map[string]string{sourceFile: lintContent}

		// Check if this is a multi-file program and validate for duplicates
		programName := ""
		hasCImports := false
		if ast != nil {
			for _, child := range ast.Children {
				if child.Type == ahoy.NODE_PROGRAM_DECLARATION {
					programName = child.Value
				}
				if child.Type == ahoy.NODE_IMPORT_STATEMENT && strings.HasSuffix(child.Value, ".h") {
					hasCImports = true
				}
			}
		}

		// Multi-file programs: validate the whole program, imports included.
		// This pass knows every name the program declares (sibling files and
		// directory/file imports like a game engine), so it supersedes the
		// single-file pass above - otherwise a function declared in another
		// file of the same program would be reported as undefined.
		if programName != "" && !*noSemanticsFlag {
			if absPath, absErr := filepath.Abs(sourceFile); absErr == nil {
				pm := NewPackageManager(filepath.Dir(absPath))
				pm.ValidateOnLoad = false
				if pkg, pkgErr := pm.LoadPackageFromFile(absPath); pkgErr == nil {
					imports, impErr := resolveImports(pkg, pm, absPath)
					if impErr != nil {
						if diagnosticsJSONOutput {
							emitDiagnosticJSONError(sourceFile, fmt.Sprintf("Error resolving imports: %v", impErr))
						} else {
							fmt.Printf("Error resolving imports: %v\n", impErr)
						}
						os.Exit(1)
					}
					packages := collectPackages(pkg, imports)
					nsDiags := prepareNamespaces(pkg, imports)
					if len(nsDiags) > 0 {
						diagnostics = append(diagnostics, nsDiags...)
					}
					allNames := map[string]bool{}
					for _, p := range packages {
						for _, file := range p.Files {
							for _, name := range ahoy.DeclaredNames(file.AST) {
								allNames[name] = true
							}
						}
					}
					programNames := make([]string, 0, len(allNames))
					for name := range allNames {
						programNames = append(programNames, name)
					}
					// Method tables from every file, so method calls validate across
					// files the way free functions do via programNames.
					var methodASTs []*ahoy.ASTNode
					for _, p := range packages {
						for i := range p.Files {
							if p.Files[i].AST != nil {
								methodASTs = append(methodASTs, p.Files[i].AST)
							}
						}
					}
					programMethods := ahoy.CollectMethods(methodASTs...)
					programStructs := ahoy.CollectStructs(methodASTs...)
					programEnums := ahoy.CollectEnums(methodASTs...)
					programFunctions := ahoy.CollectFunctions(methodASTs...)
					diagnostics = nil
					lintPackagesParallel(packages, programNames, programMethods, programStructs, programEnums, programFunctions)
					for _, p := range packages {
						for i := range p.Files {
							file := &p.Files[i]
							diagnostics = append(diagnostics, file.AllErrors()...)
							sources[file.Path] = file.Content
						}
						diagnostics = append(diagnostics, findDuplicateFunctions(p)...)
					}
					diagnostics = append(diagnostics, findCrossPackageDuplicateFunctions(packages)...)
				}
			}
		}

		fatal := printDiagnostics(dedupeDiagnostics(diagnostics), sources)
		if fatal > 0 || (*werrorFlag && lastDiagnosticWarnings > 0) {
			os.Exit(1)
		}
		if diagnosticsJSONOutput {
			return
		}

		fmt.Printf("✓ No errors found in %s\n", sourceFile)
		if hasCImports {
			fmt.Printf("  Note: file uses C imports; C symbols are not validated.\n")
		}
		return
	}

	// Get absolute path for source file
	absPath, err := filepath.Abs(sourceFile)
	if err != nil {
		fmt.Printf("Error resolving file path: %v\n", err)
		os.Exit(1)
	}

	if *lockFlag {
		dir := filepath.Dir(absPath)
		manifest, err := LoadManifest(dir)
		if err != nil {
			fmt.Printf("Error: %v\n", err)
			os.Exit(1)
		}
		if manifest == nil {
			fmt.Println("Error: -lock requires an ahoy.toml next to the source file")
			os.Exit(1)
		}
		lock, err := resolveLock(dir, manifest)
		if err != nil {
			fmt.Printf("Error: %v\n", err)
			os.Exit(1)
		}
		lockPath := filepath.Join(dir, "ahoy.lock")
		if err := writeLock(lockPath, lock); err != nil {
			fmt.Printf("Error writing %s: %v\n", lockPath, err)
			os.Exit(1)
		}
		fmt.Printf("Wrote %s (%d dependencies)\n", lockPath, len(lock.Dependencies))
		return
	}

	fastFlags := fastRunFlags{
		SourceFile:     sourceFile,
		AbsPath:        absPath,
		OutputName:     *outputNameFlag,
		OutputDir:      *outputDirFlag,
		Target:         *targetFlag,
		Inc:            *incFlag || *runCacheFlag,
		Run:            runProgram,
		EmitC:          *emitCFlag,
		HotReload:      *hotReloadFlag,
		ColdReload:     *coldReloadFlag,
		Sea:            *seaFlag,
		TokenPass:      *tokenPassFlag,
		Race:           *raceFlag,
		Release:        *releaseFlag,
		ShowLeaks:      *debugFlag,
		Fast:           *fastFlag,
		NoCrashLines:   *noCrashLinesFlag,
		NoSemantics:    *noSemanticsFlag,
		Strict:         *strictFlag,
		Profile:        *profCompFlag,
		TypedIR:        *typedIRFlag,
		TypedIRBackend: *typedIRBackendFlag,
		Call:           *callFlag,
		DebugInfo:      *debugInfoFlag,
		CheckedArith:   *checkedArithFlag,
	}
	// The LLVM backend writes LLVM IR rather than the C files tracked by the
	// executable cache, so it must not consume a cached legacy/typed C build.
	if !(*typedIRFlag && (isLLVMIRBackendName(*typedIRBackendFlag) || isWASMIRBackendName(*typedIRBackendFlag) || isSEAIRBackendName(*typedIRBackendFlag))) {
		if code, handled := runFastCachedBuild(fastFlags); handled {
			os.Exit(code)
		}
	}

	// Initialize package manager. Per-package validation is off on this path:
	// the whole-program pass below checks every file with all the names the
	// program declares (main package plus imports). Validating at load time
	// would run the same checks earlier with only one package's names in
	// scope, so every cross-package reference would read as undefined -
	// hundreds of spurious errors whose diagnostics are then discarded and
	// recomputed below anyway.
	pm := NewPackageManager(filepath.Dir(absPath))
	pm.ValidateOnLoad = false

	// Quick pre-parse to get program name for cache loading
	if *incFlag {
		if programName := getQuickProgramName(absPath); programName != "" {
			// Per target: the parallel cross builds of one program
			// would otherwise share (and fight over) one cache file.
			if *targetFlag != "" {
				programName = programName + "-" + *targetFlag
			}
			GetBuildCache().SetProgramName(programName)
		}
	}

	// Start load/parse timing
	loadStart := time.Now()

	// Load the package (tokenization + parsing)
	pkg, err := pm.LoadPackageFromFile(absPath)
	if err != nil {
		fmt.Printf("Error loading package: %v\n", err)
		os.Exit(1)
	}

	// Set the program name for the cache if not already set
	if GetBuildCache().ProgramName == "" {
		cacheName := pkg.Name
		if *targetFlag != "" {
			cacheName = cacheName + "-" + *targetFlag
		}
		GetBuildCache().SetProgramName(cacheName)
	}

	loadTime := time.Since(loadStart)

	// Start imports timing
	importsStart := time.Now()

	// Resolve imports recursively
	imports, err := resolveImports(pkg, pm, absPath)
	if err != nil {
		fmt.Printf("Error resolving imports: %v\n", err)
		os.Exit(1)
	}

	importsTime := time.Since(importsStart)

	nsDiags := prepareNamespaces(pkg, imports)
	if len(nsDiags) > 0 {
		sources0 := map[string]string{}
		for _, p := range collectPackages(pkg, imports) {
			for _, file := range p.Files {
				sources0[file.Path] = file.Content
			}
		}
		if fatal := printDiagnostics(dedupeDiagnostics(nsDiags), sources0); fatal > 0 {
			fmt.Fprintf(os.Stderr, "\n%d error(s) found; compilation aborted.\n", fatal)
			os.Exit(1)
		}
	}

	// Semantic validation. Code generation does not run these checks, so without
	// them a broken program either fails inside the C compiler with a message
	// about generated code, or compiles into something that misbehaves at run
	// time. `-no_semantics` bypasses this if the checks get in the way.
	lintStart := time.Now()
	if !*noSemanticsFlag {
		// A file's checks run against the whole program, not just its own
		// package: an imported package (the engine, for a game) declares names
		// its callers use. validateProgram can only see one package at load
		// time, so re-run the pass here with every name the program declares.
		packages := collectPackages(pkg, imports)
		allNames := map[string]bool{}
		for _, p := range packages {
			for _, file := range p.Files {
				for _, name := range ahoy.DeclaredNames(file.AST) {
					allNames[name] = true
				}
				// Namespaced declarations validate as `ns` (the qualifier) and
				// as their short member name inside the namespace file. The
				// merged AST carries the mangled `ns__member` form.
				if file.AST != nil && file.AST.DataType != "" {
					ns := file.AST.DataType
					// Nested namespaces validate each prefix (`outer`,
					// `outer.inner`) as a namespace-like name.
					prefix := ""
					for _, seg := range strings.Split(ns, ".") {
						if prefix != "" {
							prefix = prefix + "."
						}
						prefix = prefix + seg
						allNames[prefix] = true
					}
					cPrefix := strings.ReplaceAll(ns, ".", "__") + "__"
					for _, ch := range file.AST.Children {
						if ch != nil && ch.Type == ahoy.NODE_FUNCTION && strings.HasPrefix(ch.Value, cPrefix) {
							allNames[strings.TrimPrefix(ch.Value, cPrefix)] = true
						}
					}
				}
			}
		}
		programNames := make([]string, 0, len(allNames))
		for name := range allNames {
			programNames = append(programNames, name)
		}
		var methodASTs []*ahoy.ASTNode
		for _, p := range packages {
			for i := range p.Files {
				if p.Files[i].AST != nil {
					methodASTs = append(methodASTs, p.Files[i].AST)
				}
			}
		}
		programMethods := ahoy.CollectMethods(methodASTs...)
		programStructs := ahoy.CollectStructs(methodASTs...)
		programEnums := ahoy.CollectEnums(methodASTs...)
		programFunctions := ahoy.CollectFunctions(methodASTs...)

		// With -cache, skip the whole pass when every input is identical to
		// the last validated build: the fingerprint covers each file's
		// content, the -D defines, and the C headers validation reads.
		// Per-file reuse alone would be unsound (one file's errors can name
		// names declared in another), so only an exact whole-program match
		// reuses. Any change anywhere revalidates everything.
		lintReused := false
		var fingerprint string
		if *incFlag {
			fingerprint = validationFingerprint(packages, defines)
			if cached, ok := GetBuildCache().GetValidation(fingerprint); ok {
				complete := true
				for _, p := range packages {
					for i := range p.Files {
						file := &p.Files[i]
						if errs, ok := cached[file.Path]; ok {
							file.SemanticErrors = errs
						} else {
							complete = false
							break
						}
					}
					if !complete {
						break
					}
				}
				lintReused = complete
			}
		}
		if !lintReused {
			if *incFlag {
				// Per-file reuse: unchanged files are valid when their own
				// source and the whole-program symbol tables are unchanged.
				// Only files whose key misses are re-validated.
				ctxKey := validationContextFingerprint(packages, defines)
				symKey := validationSymbolsFingerprint(programNames, programMethods, programStructs, programEnums, programFunctions)
				fileKeys := make(map[string]string)
				toValidate := make([]*PackageFile, 0)
				for _, p := range packages {
					for i := range p.Files {
						file := &p.Files[i]
						key := computeChecksum(file.Content + "\x00" + ctxKey + "\x00" + symKey)
						fileKeys[file.Path] = key
						if errs, ok := GetBuildCache().GetFileValidation(file.Path, key); ok {
							file.SemanticErrors = errs
						} else {
							toValidate = append(toValidate, file)
						}
					}
				}
				lintFilesParallel(toValidate, programNames, programMethods, programStructs, programEnums, programFunctions)
				for _, p := range packages {
					for i := range p.Files {
						file := &p.Files[i]
						GetBuildCache().SetFileValidation(file.Path, fileKeys[file.Path], file.SemanticErrors)
					}
				}
				if !quietWarnings && len(toValidate) < len(fileKeys) {
					fmt.Printf("✓ Reused %d cached file validation(s)\n", len(fileKeys)-len(toValidate))
				}
			} else {
				lintPackagesParallel(packages, programNames, programMethods, programStructs, programEnums, programFunctions)
			}
			if *incFlag {
				collected := make(map[string][]ahoy.ParseError)
				for _, p := range packages {
					for _, file := range p.Files {
						collected[file.Path] = file.SemanticErrors
					}
				}
				GetBuildCache().SetValidation(fingerprint, collected)
			}
		} else {
			fmt.Println("✓ Reused cached validation (no changes)")
		}

		sources := map[string]string{}
		var diagnostics []ahoy.ParseError
		for _, p := range packages {
			for _, file := range p.Files {
				sources[file.Path] = file.Content
			}
			diagnostics = append(diagnostics, diagnosticsFromPackage(p)...)
		}
		diagnostics = append(diagnostics, findCrossPackageDuplicateFunctions(packages)...)
		if fatal := printDiagnostics(dedupeDiagnostics(diagnostics), sources); fatal > 0 || (*werrorFlag && lastDiagnosticWarnings > 0) {
			if fatal > 0 {
				fmt.Fprintf(os.Stderr, "\n%d error(s) found; compilation aborted.\n", fatal)
			} else {
				fmt.Fprintf(os.Stderr, "\n%d warning(s) treated as errors (-Werror).\n", lastDiagnosticWarnings)
			}
			os.Exit(1)
		}
	}
	lintTime := time.Since(lintStart)

	// Start merge timing
	mergeStart := time.Now()

	// Merge package with all imports into one AST
	ast := MergeWithImports(pkg, imports)

	// A function-level run button passes -call <name>. Replace the program's
	// entry point with a call to that function so the button runs the function
	// instead of the whole file.
	if *callFlag != "" {
		target, err := selectCallTarget(ast, *callFlag)
		if err != nil {
			fmt.Printf("Error: %v\n", err)
			os.Exit(1)
		}
		callTargetMain(ast, target)
	}

	mergeTime := time.Since(mergeStart)

	if os.Getenv("AHOY_CODEGEN_TRACE") != "" {
		fmt.Fprintf(os.Stderr, "phase load=%v imports=%v merge=%v lint=%v token-sum=%v\n",
			loadTime, importsTime, mergeTime, lintTime, pm.TokenizeTime)
	}

	// Start codegen timing
	codegenStart := time.Now()

	// Crash-location tracking stays on by default: ~3 stores per statement is
	// cheap for crash reports that name the exact Ahoy file:line - including
	// from gamers' release builds. Paths are relativized (see crashPathRoot)
	// so binaries don't leak absolute build-machine paths. -fast drops it
	// (the stores also false-share across threads in hot loops).
	// -race also drops the crash-location stores: every thread writing the
	// same __ahoy_file/__ahoy_line globals is a real data race, and TSan
	// would report it instead of the user's actual races.
	CrashLineTracking = !noBoundsChecks && !*noCrashLinesFlag && !raceDetector

	// Generate C code with source filename for better error messages.
	// With -cache, a previous identical input set can reuse its generated
	// translation units and skip codegen entirely (parse/lint above still ran
	// or reused their own cache, so diagnostics are unchanged).
	var headerCode string
	var files map[string]string
	codegenCached := false
	SpawnUsed = false // reset per compile; cache hits are scanned below
	genPackages := collectPackages(pkg, imports)
	genProgram := codegenCacheProgramName(pkg.Name, absPath, *targetFlag)
	genBackend := "legacy"
	if *typedIRFlag {
		genBackend = "typed-ir"
	}
	if *typedIRFlag && (isLLVMIRBackendName(*typedIRBackendFlag) || isWASMIRBackendName(*typedIRBackendFlag) || isSEAIRBackendName(*typedIRBackendFlag)) {
		packageASTs := []*ahoy.ASTNode{}
		for _, imported := range genPackages {
			for _, importedFile := range imported.Files {
				if importedFile.AST != nil {
					packageASTs = append(packageASTs, importedFile.AST)
				}
			}
		}
		var alternateErr error
		switch {
		case isLLVMIRBackendName(*typedIRBackendFlag):
			alternateErr = runTypedIRLLVMBackend(ast, sourceFile, packageASTs, buildDefines, runProgram, *outputDirFlag)
		case isWASMIRBackendName(*typedIRBackendFlag):
			alternateErr = runTypedIRWASMBackend(ast, sourceFile, packageASTs, buildDefines, runProgram, *outputDirFlag)
		default:
			alternateErr = runTypedIRSEABackend(ast, sourceFile, packageASTs, buildDefines, runProgram, *outputDirFlag)
		}
		if alternateErr != nil {
			fmt.Fprintf(os.Stderr, "Typed IR backend error: %v\n", alternateErr)
			os.Exit(1)
		}
		return
	}
	if *typedIRFlag {
		// Separate backend path with its own generated-C cache identity. The
		// fingerprint covers every source/header and -D define; typed IR is
		// included explicitly so legacy C can never satisfy this lookup.
		setTypedIRDefines(defines)
		packageASTs := []*ahoy.ASTNode{}
		for _, imported := range genPackages {
			for _, importedFile := range imported.Files {
				if importedFile.AST != nil {
					packageASTs = append(packageASTs, importedFile.AST)
				}
			}
		}
		if *incFlag {
			genKey := typedIRCodegenCacheKey(genPackages, sourceFile, *targetFlag, *releaseFlag, *debugFlag, *fastFlag)
			if cachedHeader, cachedFiles, ok := loadCodegenCache(genProgram, genKey); ok {
				headerCode, files = cachedHeader, cachedFiles
				codegenCached = true
			} else {
				// Generated C missed. Reuse the lowered+optimized IR when only
				// codegen flags changed; rebuilding the IR is the expensive part.
				var program *typedir.Program
				irKey := typedIRCacheKey(genPackages, buildDefines)
				if cachedProgram, ok := loadTypedIRProgram(genProgram, irKey); ok {
					program = cachedProgram
				} else {
					// Per-function keys already include each source file's
					// content. The cache identity must therefore cover only
					// inputs shared by every function (defines and compiler
					// identity), not the whole-program fingerprint.
					program, err = buildTypedIRProgramWithCache(ast, sourceFile,
						typedIRLowerCache(genProgram, strings.Join(buildDefines, ","), true), packageASTs)
					if err == nil {
						// On a one-file edit the whole-program IR cache key includes the
						// validation fingerprint, so the next edit can never load this
						// snapshot. Skip the large gob write; per-function and emitted-C
						// caches already cover the incremental case.
						if program.CachedBodies == 0 {
							if saveErr := saveTypedIRProgram(genProgram, irKey, program); saveErr != nil {
								fmt.Fprintf(os.Stderr, "warning: could not cache lowered typed IR: %v\n", saveErr)
							}
						}
					}
				}
				if err == nil {
					// Incremental emission: reuse C for functions whose IR and
					// program-wide preamble are unchanged.
					headerCode, files, err = emitTypedIRCWithCache(program,
						typedIRFunctionCache(genProgram, emitterContextFingerprint(genPackages, buildDefines), true))
					if err == nil && os.Getenv("AHOY_NO_CODEGEN_CACHE") == "" {
						saveCodegenCache(genProgram, genKey, headerCode, files)
					}
				}
			}
		} else {
			headerCode, files, err = generateTypedIRC(ast, sourceFile, packageASTs)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "Typed IR error: %v\n", err)
			os.Exit(1)
		}
	} else if *incFlag && *callFlag == "" && !*hotReloadFlag && !*coldReloadFlag {
		genKey := codegenCacheKey(genPackages, sourceFile, *targetFlag, *releaseFlag, *debugFlag, *fastFlag)
		if cachedHeader, cachedFiles, ok := loadCodegenCache(genProgram, genKey); ok {
			headerCode, files = cachedHeader, cachedFiles
			codegenCached = true
		} else {
			headerCode, files = generateC(ast, sourceFile)
			if codegenFatalErrors > 0 {
				os.Exit(1)
			}
			// Fast editor/CLI loops use the compact executable cache; skip
			// writing the multi-MB generated-C cache when requested so a
			// one-file edit replay does not pay a large disk write.
			if cCode, ok := files["main.c"]; ok && cCode != "" && os.Getenv("AHOY_NO_CODEGEN_CACHE") == "" {
				saveCodegenCache(genProgram, genKey, headerCode, files)
			}
		}
	} else {
		headerCode, files = generateC(ast, sourceFile)
		if codegenFatalErrors > 0 {
			os.Exit(1)
		}
	}
	if codegenCached && !quietWarnings {
		fmt.Println("✓ Reused cached C (no changes)")
	}
	// Per-TU reuse: a changed source invalidates only its own generated unit.
	// Whole-program cache hits already carry every file, so only a fresh
	// generation needs this per-file lookup.
	if *incFlag && *callFlag == "" && !codegenCached && !*hotReloadFlag && !*coldReloadFlag {
		tuReport := reuseTUCachedFiles(genProgram, genBackend, files, genPackages, buildDefines,
			headerCode, *targetFlag, *releaseFlag, *debugFlag, *fastFlag)
		if os.Getenv("AHOY_CODEGEN_TRACE") != "" {
			fmt.Fprintf(os.Stderr, "tu cache: reused=%v regenerated=%v\n", tuReport.Reused, tuReport.Regenerated)
		}
	}
	cCode, ok := files["main.c"]
	if !ok || cCode == "" {
		fmt.Println("❌ Code generation failed")
		os.Exit(1)
	}
	// The sea compiler's C parser cannot handle imported engine headers or
	// very large translation units (the same limitation affects the legacy
	// backend). Fail early with an actionable message instead of dumping a
	// wall of sea parse errors.
	if *typedIRFlag && *seaFlag && (strings.Contains(cCode, "#include \"") || strings.Count(cCode, "\n") > 20000) {
		fmt.Fprintln(os.Stderr, "Error: -sea cannot parse this program's generated C (imported C headers or a very large translation unit).")
		fmt.Fprintln(os.Stderr, "Use the default typed-IR backend (TCC/GCC) by dropping -sea.")
		os.Exit(1)
	}

	codegenTime := time.Since(codegenStart)

	// Check if code generation failed
	if cCode == "" {
		fmt.Println("✗ Code generation failed due to errors")
		os.Exit(1)
	}

	// Determine if using raylib (needed for hot reload and compilation)
	hasRaylib := false
	raylibPath := ""
	for _, file := range pkg.Files {
		if file.AST != nil {
			for _, child := range file.AST.Children {
				if child.Type == ahoy.NODE_IMPORT_STATEMENT && strings.Contains(child.Value, "raylib.h") {
					hasRaylib = true
					raylibPath = filepath.Dir(absFromFile(file.Path, child.Value))
					break
				}
			}
		}
		if hasRaylib {
			break
		}
	}

	// SDL3 opts the binary into includes + libSDL3.a (see sdlLinkArgs).
	hasSDL, sdlRoot := detectSDL(pkg, imports)

	// Box2D opts the binary into includes + libbox2d.a (see box2dLinkArgs).
	hasBox2D, box2dRoot := detectBox2D(pkg, imports)

	// box3d opts the binary into includes + libbox3d.a (see box3dLinkArgs).
	hasBox3D, box3dRoot := detectBox3D(pkg, imports)

	// Determine output file name
	baseName := filepath.Base(sourceFile)
	baseName = strings.TrimSuffix(baseName, filepath.Ext(baseName))
	if *outputNameFlag != "" {
		// Explicit executable name (atoy/run.sh passes -o atoy for the
		// editor and -o <game> for games so the process lists under a
		// recognizable name instead of output/main). TU files keep their
		// main_* names; only the executable (and primary C file) rename.
		baseName = filepath.Base(*outputNameFlag)
	}

	// Determine output directory based on source file location
	outputDir := "output"
	sourceDir := filepath.Dir(sourceFile)
	if strings.Contains(sourceDir, "test/input") || strings.Contains(sourceDir, "test\\input") {
		// If source is in test/input, output to test/output
		outputDir = filepath.Join(filepath.Dir(filepath.Dir(sourceDir)), "test", "output")
	}
	if *outputDirFlag != "" {
		// Parallel exports need independent main.c/main.h/TU files. The
		// executable still goes to build/<target>; only generated sources
		// are redirected so targets cannot overwrite each other mid-build.
		outputDir = *outputDirFlag
	}

	// The intermediate C file is per target: the same program can be built
	// for several targets (atoy's export runs them in parallel) and a
	// shared output/main.c would be overwritten while another build
	// compiles it.
	cSuffix := ""
	if *targetFlag != "" {
		cSuffix = "-" + *targetFlag
	}
	outputFile := filepath.Join(outputDir, baseName+cSuffix+".c")
	executable := filepath.Join(outputDir, baseName)

	// In-memory bridge: emit one self-contained unity TU and stop. This
	// path deliberately writes nothing under outputDir; the caller holds
	// the C in memory and compiles it itself.
	if *emitCFlag {
		if *hotReloadFlag || *coldReloadFlag {
			fmt.Fprintln(os.Stderr, "Error: -emit-c cannot be combined with -hotreload or -coldreload")
			os.Exit(1)
		}
		unityC := buildUnityC(headerCode, files)
		if *emitManifestFlag != "" {
			if err := writeEmitManifest(*emitManifestFlag, emitManifestData{
				pkg:        pkg,
				imports:    imports,
				unityC:     unityC,
				sourceFile: absPath,
				outputDir:  outputDir,
				primaryTU:  baseName + cSuffix + ".c",
				defines:    buildDefines,
				flags: map[string]string{
					"single_tu":           fmt.Sprintf("%t", singleTU),
					"typed_ir":            fmt.Sprintf("%t", *typedIRFlag),
					"edition":             *editionFlag,
					"arena_routing":       arenaRoutingLevel,
					"arena_marks":         fmt.Sprintf("%t", arenaMarksEnabled),
					"frame_bump":          fmt.Sprintf("%t", frameBumpArena),
					"fstring_legacy":      fmt.Sprintf("%t", fstringLegacy),
					"bounds_checks":       fmt.Sprintf("%t", !noBoundsChecks),
					"crash_line_tracking": fmt.Sprintf("%t", CrashLineTracking),
					"target":              *targetFlag,
				},
				linkArgs: ahoyLinkArgs(hasRaylib, raylibPath, hasSDL, sdlRoot, hasBox2D, box2dRoot, hasBox3D, box3dRoot),
			}); err != nil {
				fmt.Fprintf(os.Stderr, "Error writing manifest: %v\n", err)
				os.Exit(1)
			}
		}
		os.Stdout = realStdout
		if *emitCOutFlag == "" || *emitCOutFlag == "-" {
			fmt.Print(unityC)
			return
		}
		out := *emitCOutFlag
		if dir := filepath.Dir(out); dir != "" && dir != "." {
			os.MkdirAll(dir, 0755)
		}
		if err := os.WriteFile(out, []byte(relativizeCIncludes(unityC, out)), 0644); err != nil {
			fmt.Fprintf(os.Stderr, "Error writing -emit-c output: %v\n", err)
			os.Exit(1)
		}
		return
	}

	// Hot reload mode - generate shared library and host
	if *hotReloadFlag {
		hotReloadUseTypedIR = *typedIRFlag
		hotReloadDefines = defines
		hotReloadPackageASTs = []*ahoy.ASTNode{}
		for _, imported := range collectPackages(pkg, imports) {
			for _, importedFile := range imported.Files {
				if importedFile.AST != nil {
					hotReloadPackageASTs = append(hotReloadPackageASTs, importedFile.AST)
				}
			}
		}
		handleHotReload(sourceFile, ast, absPath, hasRaylib, raylibPath, hasSDL, sdlRoot, hasBox2D, box2dRoot, hasBox3D, box3dRoot)
		return // Hot reload runs indefinitely
	}

	// Cold reload mode - watch and auto-recompile
	if *coldReloadFlag {
		handleColdReload(sourceFile, absPath, *typedIRFlag, defines)
		return // Cold reload runs indefinitely
	}

	// Create output directory if it doesn't exist
	os.MkdirAll(outputDir, 0755)
	// Serialize generated-source writes and the C link for builds sharing
	// this directory. Concurrent ahoy processes used to overwrite each
	// other's main_*.c between codegen and gcc and fail at link time with
	// symbols from the other program.
	if err := acquireBuildLock(outputDir); err != nil {
		fmt.Printf("Error locking output directory %s: %v\n", outputDir, err)
		os.Exit(1)
	}
	cleanStaleBuildTUs(outputDir, files)

	// Portability: quoted #includes are emitted relative to the generated
	// file so the C artifact compiles wherever the tree lives.
	cCode = relativizeCIncludes(cCode, outputFile)

	// Write C file
	err = os.WriteFile(outputFile, []byte(cCode), 0644)
	if err != nil {
		fmt.Printf("Error writing C file: %v\n", err)
		os.Exit(1)
	}

	// Write every generated TU: main.c + main_<slug>.c, plus main.h.
	for fname, content := range files {
		path := filepath.Join(outputDir, fname)
		written := content
		if fname != "main.h" {
			written = relativizeCIncludes(content, path)
		}
		if err := os.WriteFile(path, []byte(written), 0644); err != nil {
			fmt.Printf("Error writing %s: %v\n", fname, err)
			os.Exit(1)
		}
	}
	headerCode = relativizeCIncludes(headerCode, filepath.Join(outputDir, "main.h"))
	if err := os.WriteFile(filepath.Join(outputDir, "main.h"), []byte(headerCode), 0644); err != nil {
		fmt.Printf("Error writing header file: %v\n", err)
		os.Exit(1)
	}
	if !compileAndRun {
		releaseBuildLock()
	}

	// Format time as milliseconds with 1 decimal
	formatTime := func(d time.Duration) string {
		ms := float64(d.Nanoseconds()) / 1e6
		if ms < 1 {
			return fmt.Sprintf("%.2fms", ms)
		}
		return fmt.Sprintf("%.1fms", ms)
	}

	// Report wall-clock phases. `load` is the main package's file load/parse;
	// `parse` is import resolution + merge. Tokenization happens inside both
	// and is a sum of per-file samples from parallel workers, so it is not a
	// wall phase (it can exceed load time); it is only shown by AHOY_CODEGEN_TRACE.
	parseTime := importsTime + mergeTime
	if len(pkg.Files) > 1 {
		fmt.Printf("✓ Compiled package '%s' (%d files) to %s\n", pkg.Name, len(pkg.Files), outputFile)
		fmt.Printf(" Time: load=%s, parse=%s, lint=%s, codegen=%s, cache=%s\n",
			formatTime(loadTime), formatTime(parseTime), formatTime(lintTime), formatTime(codegenTime), formatTime(cacheTime))
	} else {
		fmt.Printf(" Time: load=%s, parse=%s, lint=%s, codegen=%s, cache=%s\n",
			formatTime(loadTime), formatTime(parseTime), formatTime(lintTime), formatTime(codegenTime), formatTime(cacheTime))
	}

	// Compile C code when -r or -no-run is set
	if compileAndRun {
		fmt.Println("Compiling C code...")

		// Start C compilation timing
		cCompileStart := time.Now()

		// Find the appropriate C compiler
		if *seaFlag {
			// Sea path: compile the generated C with the ahoy-sea
			// compiler (for speed comparison against tcc). Self-contained
			// so the tcc/gcc path below is untouched. Sea takes one TU,
			// so unity-build like tcc does.
			seaBin, serr := findSeaCompiler()
			if serr != nil {
				fmt.Printf("Error: %v\n", serr)
				os.Exit(1)
			}
			cSources := []string{outputFile}
			{
				extra := []string{}
				for fname := range files {
					if fname != "main.c" && strings.HasSuffix(fname, ".c") {
						extra = append(extra, filepath.Join(outputDir, fname))
					}
				}
				sort.Strings(extra) // deterministic unity order (see below)
				cSources = append(cSources, extra...)
			}
			combined := filepath.Join(outputDir, baseName+"_unity.c")
			var buf strings.Builder
			seenInc := make(map[string]bool)
			for _, cf := range cSources {
				data, _ := os.ReadFile(cf)
				for _, line := range strings.Split(string(data), "\n") {
					tl := strings.TrimSpace(line)
					if strings.HasPrefix(tl, "#include") {
						if seenInc[tl] {
							continue
						}
						seenInc[tl] = true
					}
					buf.WriteString(line)
					buf.WriteString("\n")
				}
				buf.WriteString("\n")
			}
			os.WriteFile(combined, []byte(buf.String()), 0644)
			// Content-addressed build cache: when the generated input
			// is byte-identical to a previous run, reuse its executable
			// (the whole Sea C-compilation step, including its link,
			// is skipped). Keyed on the unity file plus the chosen
			// backend, so edits always miss. Off with AHOY_SEA_NOCACHE.
			cacheKey := ""
			if cacheready, cerr := os.UserCacheDir(); cerr == nil && os.Getenv("AHOY_SEA_NOCACHE") == "" {
				if data, rerr := os.ReadFile(combined); rerr == nil {
					h := sha1.New()
					h.Write(data)
					// Fold the sea binary identity into the key: a compiler
					// upgrade must not keep serving executables built by the
					// old backend (silent wrong-code reuse).
					if fi, serr := os.Stat(seaBin); serr == nil {
						fmt.Fprintf(h, "\x00seabin:%d:%d", fi.ModTime().Unix(), fi.Size())
					}
					mode := "default"
					if *tokenPassFlag {
						mode = "token"
					} else if os.Getenv("AHOY_SEA_SP") != "0" {
						mode = "spass"
					}
					cacheKey = fmt.Sprintf("%s-%s", hex.EncodeToString(h.Sum(nil)[:8]), mode)
					_ = cacheready
				}
			}
			if cacheKey != "" {
				cacheDir, _ := os.UserCacheDir()
				cachedExe := filepath.Join(cacheDir, "ahoy", "sea", "build-"+cacheKey)
				if os.Getenv("AHOY_SEA_DEBUG") != "" {
					fmt.Fprintf(os.Stderr, "sea cache lookup: key=%s file=%s\n", cacheKey, cachedExe)
				}
				if fi, err := os.Stat(cachedExe); err == nil && fi.Mode()&0111 != 0 {
					if cdata, rerr := os.ReadFile(cachedExe); rerr == nil {
						os.MkdirAll(filepath.Dir(executable), 0755)
						if werr := os.WriteFile(executable, cdata, 0755); werr == nil {
							if fastFlags.eligible() {
								linkArgs := ahoyLinkArgs(hasRaylib, raylibPath, hasSDL, sdlRoot, hasBox2D, box2dRoot, hasBox3D, box3dRoot)
								saveFastRunCache(fastFlags, pkg, imports, executable, linkArgs)
							}
							fmt.Printf("✓ Compiled C code to %s (%s %s: %s, total: %s)\n",
								executable, "sea", "cached", formatTime(time.Since(cCompileStart)), formatTime(time.Since(totalStart)))
							fmt.Println("Running program:")
							fmt.Println("==================")
							runCmd := raceAwareRunCommand(executable)
							runCmd.Stdout = os.Stdout
							runCmd.Stderr = os.Stderr
							rerr := runCmd.Run()
							fmt.Println("==================")
							if rerr != nil {
								fmt.Printf("Program exited with error: %v\n", rerr)
								os.Exit(1)
							}
							return
						}
					}
				}
			}
			// Sea CLI: ccompiler <source> [options]; source must be first.
			// Backend preference: explicit -token-pass wins, else the
			// single-pass backend (faster; passes the Sea test suite and
			// renders Gridstone), retrying with the default backend when
			// a backend refuses unsupported constructs (loud error,
			// never silent). AHOY_SEA_SP=0 opts out to the default
			// backend directly (unless -token-pass was given).
			spassFirst := os.Getenv("AHOY_SEA_SP") != "0"
			tokenFirst := *tokenPassFlag
			if tokenFirst {
				spassFirst = false
			}
			seaBackendFlag := ""
			seaFallback := false
			seaArgs := []string{combined, "-o", executable, "-no-default-raylib"}
			if tokenFirst {
				seaBackendFlag = "-token-pass"
				seaArgs = append(seaArgs, "-token-pass")
			} else if spassFirst {
				seaBackendFlag = "-single-pass"
				seaArgs = append(seaArgs, "-single-pass")
			}
			seaArgs = append(seaArgs, ahoyLinkArgs(hasRaylib, raylibPath, hasSDL, sdlRoot, hasBox2D, box2dRoot, hasBox3D, box3dRoot)...)
			cmd := exec.Command(seaBin, seaArgs...)
			output, err := cmd.CombinedOutput()
			if seaBackendFlag != "" && err != nil {
				// Backend refused unsupported constructs: retry with
				// the default backend (drop the backend flag). The
				// token backend already falls back to single-pass
				// internally, so reaching here means both experimental
				// backends refused.
				retryArgs := make([]string, 0, len(seaArgs))
				for _, a := range seaArgs {
					if a != "-single-pass" && a != "-token-pass" {
						retryArgs = append(retryArgs, a)
					}
				}
				if seaBackendFlag == "-token-pass" {
					fmt.Println("(token-pass backend unsupported, retrying with default)")
				} else {
					fmt.Println("(single-pass backend unsupported, retrying with default)")
				}
				cmd = exec.Command(seaBin, retryArgs...)
				output, err = cmd.CombinedOutput()
				if err == nil && cacheKey != "" {
					// Track which backend actually produced the binary.
					seaFallback = true
				}
			}
			if err != nil {
				fmt.Printf("Error compiling C code:\n%s\n", cleanCCompilerOutput(string(output), outputDir))
				os.Exit(1)
			}
			// If an experimental backend was requested but default produced
			// the binary, mangle the cache key so we don't serve a
			// default-built result to a later run that asked for it.
			if seaFallback && cacheKey != "" {
				cacheKey = strings.ReplaceAll(cacheKey, "-spass", "-default")
				cacheKey = strings.ReplaceAll(cacheKey, "-token", "-default")
			}
			// Store for the next identical run (ignored on error).
			if cacheKey != "" {
				if cacheDir, cerr := os.UserCacheDir(); cerr == nil {
					d := filepath.Join(cacheDir, "ahoy", "sea")
					if os.MkdirAll(d, 0755) == nil {
						if data, rerr := os.ReadFile(executable); rerr == nil {
							os.WriteFile(filepath.Join(d, "build-"+cacheKey), data, 0755)
						}
					}
				}
			}

			cCompileTime := time.Since(cCompileStart)
			totalTime := time.Since(totalStart)
			if fastFlags.eligible() {
				linkArgs := ahoyLinkArgs(hasRaylib, raylibPath, hasSDL, sdlRoot, hasBox2D, box2dRoot, hasBox3D, box3dRoot)
				saveFastRunCache(fastFlags, pkg, imports, executable, linkArgs)
			}
			fmt.Printf("✓ Compiled C code to %s (%s %s: %s, total: %s)\n",
				executable, "sea", "debug", formatTime(cCompileTime), formatTime(totalTime))
			fmt.Println("Running program:")
			fmt.Println("==================")

			runCmd := raceAwareRunCommand(executable)
			runCmd.Stdout = os.Stdout
			runCmd.Stderr = os.Stderr
			err = runCmd.Run()
			fmt.Println("==================")
			if err != nil {
				fmt.Printf("Program exited with error: %v\n", err)
				os.Exit(1)
			}
			return
		}
		// Spawned tasks need per-worker TLS arenas. Detect them in the
		// generated (or cached) C so even a cache hit picks the right
		// compiler. Raw parloop threads run normal generated functions too,
		// so they need the same TLS arenas (TCC aliases them and corrupts
		// memory once two chunks run).
		concurrentProgram = SpawnUsed
		if !concurrentProgram {
			for _, content := range files {
				if hasConcurrentCall(content) {
					concurrentProgram = true
					break
				}
			}
		}
		compiler, baseArgs, isOptimized, err := findCompiler(*releaseFlag, *debugFlag, executable)
		if err != nil {
			fmt.Printf("Error: %v\n", err)
			os.Exit(1)
		}

		// Build compilation arguments. For tcc (debug), combine all TUs
		// into one file for single-pass speed; otherwise pass them all.
		cSources := []string{outputFile}
		for fname := range files {
			if fname != "main.c" && strings.HasSuffix(fname, ".c") {
				cSources = append(cSources, filepath.Join(outputDir, fname))
			}
		}
		isTCC := strings.EqualFold(filepath.Base(compiler), "tcc") || strings.EqualFold(filepath.Base(compiler), "tcc.exe")
		if isTCC && len(cSources) > 1 {
			combined := filepath.Join(outputDir, baseName+"_unity.c")
			var buf strings.Builder
			seenInc := make(map[string]bool)
			for _, cf := range cSources {
				data, _ := os.ReadFile(cf)
				for _, line := range strings.Split(string(data), "\n") {
					tl := strings.TrimSpace(line)
					if strings.HasPrefix(tl, "#include") {
						if seenInc[tl] {
							continue
						}
						seenInc[tl] = true
					}
					buf.WriteString(line)
					buf.WriteString("\n")
				}
				buf.WriteString("\n")
			}
			os.WriteFile(combined, []byte(buf.String()), 0644)
			cSources = []string{combined}
		}
		compileArgs := append(baseArgs, "-o", executable)
		compileArgs = append(compileArgs, cSources...)

		// Add raylib include and linking flags if needed (already determined above)
		if hasRaylib {
			if raylibPath != "" {
				compileArgs = append(compileArgs, "-I"+raylibPath)
			}
			raylibArg, needsLibPath := raylibStaticLinkArg(raylibPath)
			if needsLibPath && raylibPath != "" {
				compileArgs = append(compileArgs, "-L"+raylibPath)
			}
			compileArgs = append(compileArgs, raylibArg, "-lm", "-lpthread", "-ldl", "-lrt", "-lX11")
		} else {
			compileArgs = append(compileArgs, "-lm")
			compileArgs = append(compileArgs, pthreadFlags()...)
		}
		if hasSDL {
			compileArgs = append(compileArgs, sdlLinkArgs(sdlRoot)...)
		}
		if hasBox2D {
			compileArgs = append(compileArgs, box2dLinkArgs(box2dRoot, hostTargetName())...)
		}
		if hasBox3D {
			compileArgs = append(compileArgs, box3dLinkArgs(box3dRoot)...)
		}

		compileArgs = withDefines(compileArgs)
		objectsHandled := false
		// Release builds, -debug-info gcc builds and editor Play (-cache-run)
		// reuse unchanged translation units; changed units compile in
		// parallel. The object key covers source, flags, defines and compiler
		// identity. AHOY_NO_OBJECT_CACHE=1 restores the one-shot
		// compile-and-link path.
		objectCacheOn := *incFlag || *runCacheFlag ||
			(debugInfo && !raceDetector && os.Getenv("AHOY_NO_OBJECT_CACHE") != "1") ||
			(*releaseFlag && !*debugFlag && os.Getenv("AHOY_NO_OBJECT_CACHE") != "1")
		if objectCacheOn {
			// baseArgs + "-o", executable + cSources precede the link flags.
			extraArgs := compileArgs[len(baseArgs)+2+len(cSources):]
			var objReport objectCacheReport
			objectsHandled, objReport, err = compileObjectsIncrementally(compiler, baseArgs,
				extraArgs, cSources, executable, genProgram, genBackend, buildDefines, true)
			if err != nil {
				fmt.Printf("Error compiling C code:\n%s\n", cleanCCompilerOutput(err.Error(), outputDir))
				os.Exit(1)
			}
			if objectsHandled && os.Getenv("AHOY_CODEGEN_TRACE") != "" {
				fmt.Fprintf(os.Stderr, "object cache: reused=%v compiled=%v\n", objReport.Reused, objReport.Compiled)
			}
		}
		if !objectsHandled {
			cmd := exec.Command(compiler, compileArgs...)
			output, err := cmd.CombinedOutput()
			if err != nil {
				fmt.Printf("Error compiling C code:\n%s\n", cleanCCompilerOutput(string(output), outputDir))
				os.Exit(1)
			}
		}
		if fastFlags.eligible() {
			linkArgs := ahoyLinkArgs(hasRaylib, raylibPath, hasSDL, sdlRoot, hasBox2D, box2dRoot, hasBox3D, box3dRoot)
			saveFastRunCache(fastFlags, pkg, imports, executable, linkArgs)
		}

		cCompileTime := time.Since(cCompileStart)
		totalTime := time.Since(totalStart)

		// Show compiler info
		compilerName := filepath.Base(compiler)
		modeStr := "debug"
		if isOptimized {
			modeStr = "release"
		}
		fmt.Printf("✓ Compiled C code to %s (%s %s: %s, total: %s)\n",
			executable, compilerName, modeStr, formatTime(cCompileTime), formatTime(totalTime))
		// The link is done; a -r game must not block the next build while
		// it runs.
		releaseBuildLock()
		if runProgram {
			fmt.Println("Running program:")
			fmt.Println("==================")

			// Run the executable
			if profileProgram {
				_ = os.Remove("gmon.out")
			}
			runCmd := raceAwareRunCommand(executable)
			runCmd.Stdout = os.Stdout
			runCmd.Stderr = os.Stderr
			err = runCmd.Run()
			fmt.Println("==================")
			if err != nil {
				fmt.Printf("Program exited with error: %v\n", err)
				os.Exit(1)
			}
			if profileProgram {
				printCPUProfile(executable, outputDir, baseName, *profileTopFlag)
			}
		}
	}

	// Cross-compilation if target flag is set
	if *targetFlag != "" {
		ahoyDir, _ := os.Executable()
		if ahoyDir != "" {
			ahoyDir = filepath.Dir(ahoyDir)
		} else {
			ahoyDir = "."
		}

		// Check raylib for cross-compilation
		hasRaylib := false
		raylibPath := ""
		for _, file := range pkg.Files {
			if file.AST != nil {
				for _, child := range file.AST.Children {
					if child.Type == ahoy.NODE_IMPORT_STATEMENT && strings.Contains(child.Value, "raylib.h") {
						hasRaylib = true
						raylibPath = filepath.Dir(absFromFile(file.Path, child.Value))
						break
					}
				}
			}
			if hasRaylib {
				break
			}
		}

		var targets []string
		if *targetFlag == "all" {
			targets = []string{"linux", "windows", "web", "android"}
		} else {
			targets = []string{*targetFlag}
		}

		fmt.Println("\nBuilding release builds...")
		sourceDir := filepath.Dir(sourceFile)
		tuFiles := []string{outputFile}
		for fname := range files {
			if fname != "main.c" && strings.HasSuffix(fname, ".c") {
				tuFiles = append(tuFiles, filepath.Join(outputDir, fname))
			}
		}

		buildFailed := false
		for _, targetName := range targets {
			target, err := findCrossCompiler(targetName, ahoyDir)
			if err != nil {
				fmt.Printf("✗ %s: %v\n", targetName, err)
				buildFailed = true
				continue
			}

			if err := buildForTarget(target, tuFiles, baseName, sourceDir, hasRaylib, raylibPath, hasSDL, sdlRoot, hasBox2D, box2dRoot, hasBox3D, box3dRoot); err != nil {
				fmt.Printf("✗ %s: %v\n", targetName, err)
				buildFailed = true
			}
		}
		if buildFailed {
			os.Exit(1)
		}
	}
}

// resolveImports recursively resolves all imports in a package
// and merges them into a unified set of imports
func resolveImports(pkg *Package, pm *PackageManager, fromFile string) (map[string]*Package, error) {
	return resolveImportsSeen(pkg, pm, fromFile, make(map[*Package]bool))
}

// resolveImportsSeen walks each package once. Import graphs are frequently
// diamond-shaped (many files import the engine, the engine imports core), and
// re-walking an already-resolved package was pure duplicate work.
func resolveImportsSeen(pkg *Package, pm *PackageManager, fromFile string, seen map[*Package]bool) (map[string]*Package, error) {
	allImports := make(map[string]*Package)
	if pkg == nil || seen[pkg] {
		return allImports, nil
	}
	seen[pkg] = true

	for _, file := range pkg.Files {
		if file.AST != nil {
			for _, child := range file.AST.Children {
				if child.Type == ahoy.NODE_IMPORT_STATEMENT {
					importPath := child.Value
					// Resolve against the importing file's own path, so
					// relative imports in directory-pulled files (e.g.
					// engine/core.ahoy's ./glue.h) anchor correctly.
					importedPkg, err := pm.ResolveImport(importPath, file.Path)
					if err != nil {
						return nil, fmt.Errorf("failed to resolve import '%s': %v", importPath, err)
					}

					// Store with namespace key
					namespace := child.DataType
					if namespace == "" {
						namespace = importedPkg.Name
					}
					allImports[namespace] = importedPkg

					// Recursively resolve imports in the imported package
					nestedImports, err := resolveImportsSeen(importedPkg, pm, file.Path, seen)
					if err != nil {
						return nil, err
					}

					// Merge nested imports
					for ns, nestedPkg := range nestedImports {
						if _, exists := allImports[ns]; !exists {
							allImports[ns] = nestedPkg
						}
					}
				}
			}
		}
	}
	return allImports, nil
}

// prepareNamespaces normalizes file-level `namespace` declarations in place
// and hides the declaration from token-based semantic validation.
func prepareNamespaces(pkg *Package, imports map[string]*Package) []ahoy.ParseError {
	var nsDiags []ahoy.ParseError
	// `X.member` references before semantic validation, which would
	// otherwise see the qualified form as a method call on an unknown
	// identifier. Idempotent: later passes see mangled plain calls.
	{
		var nsFiles []*ahoy.ASTNode
		for _, p := range collectPackages(pkg, imports) {
			for i := range p.Files {
				if p.Files[i].AST != nil {
					nsFiles = append(nsFiles, p.Files[i].AST)
				}
			}
		}
		nsDiags = ahoy.NormalizeNamespaces(nsFiles)
		// Semantic validation re-parses each file from tokens, where
		// `namespace name` is still two identifier statements. Drop the first
		// such pair per file; the AST used for merge/codegen is normalized.
		for _, p := range collectPackages(pkg, imports) {
			for i := range p.Files {
				file := &p.Files[i]
				toks := file.lintTokens()
				filtered := make([]ahoy.Token, 0, len(toks))
				dropped := false
				for j := 0; j < len(toks); j++ {
					if !dropped && toks[j].Type == ahoy.TOKEN_IDENTIFIER && toks[j].Value == "namespace" &&
						j+1 < len(toks) && toks[j+1].Type == ahoy.TOKEN_IDENTIFIER {
						dropped = true
						j++
						// nested namespace: consume `.inner` segments too
						for j+2 < len(toks) && toks[j+1].Type == ahoy.TOKEN_DOT &&
							toks[j+2].Type == ahoy.TOKEN_IDENTIFIER {
							j = j + 2
						}
						continue
					}
					filtered = append(filtered, toks[j])
				}
				file.Tokens = filtered
			}
		}
	}
	return nsDiags
}

// MergeWithImports merges the package with all imported packages into a single AST
func MergeWithImports(pkg *Package, imports map[string]*Package) *ahoy.ASTNode {
	merged := &ahoy.ASTNode{Type: ahoy.NODE_PROGRAM}
	processedFunctions := make(map[string]bool) // Deduplicate functions
	processedStructs := make(map[string]bool)   // Deduplicate structs
	processedEnums := make(map[string]bool)     // Deduplicate enums
	// Constants are keyed by name + source file: the same file can be reached
	// twice (directory load + explicit import) and must merge once, while two
	// different files declaring the same constant still reach the checker and
	// report a redeclaration.
	processedConstants := make(map[string]bool)

	// First, add all declarations from imported packages, in package-name
	// order: imports arrives as a map, and ranging over it would merge files
	// in a random order on every build (shuffling forward declarations and
	// other emitted order around).
	importNames := make([]string, 0, len(imports))
	for name := range imports {
		importNames = append(importNames, name)
	}
	sort.Strings(importNames)
	for _, name := range importNames {
		importedPkg := imports[name]
		for _, file := range importedPkg.Files {
			if file.AST != nil {
				for _, child := range file.AST.Children {
					// Skip program declarations and imports
					if child.Type == ahoy.NODE_PROGRAM_DECLARATION || child.Type == ahoy.NODE_NAMESPACE_DECLARATION {
						continue
					}

					// Keep C header imports (.h files), skip .ahoy imports
					if child.Type == ahoy.NODE_IMPORT_STATEMENT {
						if strings.HasSuffix(child.Value, ".h") {
							// Keep C header imports for codegen
							merged.Children = append(merged.Children, child)
						}
						continue
					}

					// Deduplicate by name
					name := child.Value
					shouldAdd := false

					switch child.Type {
					case ahoy.NODE_FUNCTION:
						if !processedFunctions[name] {
							processedFunctions[name] = true
							shouldAdd = true
						}
					case ahoy.NODE_STRUCT_DECLARATION:
						if !processedStructs[name] {
							processedStructs[name] = true
							shouldAdd = true
						}
					case ahoy.NODE_ENUM_DECLARATION:
						if !processedEnums[name] {
							processedEnums[name] = true
							shouldAdd = true
						}
					case ahoy.NODE_CONSTANT_DECLARATION:
						ckey := name + "\x00" + child.File
						if !processedConstants[ckey] {
							processedConstants[ckey] = true
							shouldAdd = true
						}
					case ahoy.NODE_GROUPED_CONSTANT_DECLARATION:
						gkey := "group\x00" + child.File + "\x00" + fmt.Sprint(child.Line)
						if !processedConstants[gkey] {
							processedConstants[gkey] = true
							shouldAdd = true
						}
					default:
						shouldAdd = true
					}

					if shouldAdd {
						merged.Children = append(merged.Children, child)
					}
				}
			}
		}
	}

	// Then add declarations from the main package
	for _, file := range pkg.Files {
		if file.AST != nil {
			for _, child := range file.AST.Children {
				// Skip program declarations and namespace markers
				if child.Type == ahoy.NODE_PROGRAM_DECLARATION || child.Type == ahoy.NODE_NAMESPACE_DECLARATION {
					continue
				}

				// Keep C header imports (.h files), skip .ahoy imports
				if child.Type == ahoy.NODE_IMPORT_STATEMENT {
					if strings.HasSuffix(child.Value, ".h") {
						// Keep C header imports for codegen
						merged.Children = append(merged.Children, child)
					}
					continue
				}

				// Deduplicate by name
				name := child.Value
				shouldAdd := false

				switch child.Type {
				case ahoy.NODE_FUNCTION:
					if !processedFunctions[name] {
						processedFunctions[name] = true
						shouldAdd = true
					}
				case ahoy.NODE_STRUCT_DECLARATION:
					if !processedStructs[name] {
						processedStructs[name] = true
						shouldAdd = true
					}
				case ahoy.NODE_ENUM_DECLARATION:
					if !processedEnums[name] {
						processedEnums[name] = true
						shouldAdd = true
					}
				case ahoy.NODE_CONSTANT_DECLARATION:
					ckey := name + "\x00" + child.File
					if !processedConstants[ckey] {
						processedConstants[ckey] = true
						shouldAdd = true
					}
				case ahoy.NODE_GROUPED_CONSTANT_DECLARATION:
					gkey := "group\x00" + child.File + "\x00" + fmt.Sprint(child.Line)
					if !processedConstants[gkey] {
						processedConstants[gkey] = true
						shouldAdd = true
					}
				default:
					shouldAdd = true
				}

				if shouldAdd {
					merged.Children = append(merged.Children, child)
				}
			}
		}
	}

	return merged
}

// getQuickProgramName does a quick scan of a file to extract the program name
// without full parsing. This is used to load the correct cache before parsing.
func getQuickProgramName(filePath string) string {
	content, err := os.ReadFile(filePath)
	if err != nil {
		return ""
	}

	// Quick scan for "program " at the start of a line
	lines := strings.Split(string(content), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		// Skip comments
		if strings.HasPrefix(line, "?") {
			continue
		}
		// Check for program declaration
		if strings.HasPrefix(line, "program ") {
			parts := strings.Fields(line)
			if len(parts) >= 2 {
				return parts[1]
			}
		}
		// Stop after first non-comment, non-empty line if it's not a program declaration
		if line != "" && !strings.HasPrefix(line, "program ") {
			break
		}
	}
	return ""
}

// validationFingerprint hashes every input the whole-program semantic pass
// depends on: each .ahoy file's path and content, the -D defines (they gate
// `when` blocks), and the C headers validation reads for signatures. Two
// builds with equal fingerprints validate identically, so the second may
// reuse the first's diagnostics instead of re-running the pass.
func validationFingerprint(packages []*Package, defines defineList) string {
	// The compiler itself is an input: a new checker can report errors that
	// the previous build did not. inputFingerprint covers sources/headers only,
	// so append the executable identity (and edition) here; otherwise -cache
	// would keep serving a clean validation result after a compiler upgrade.
	var b strings.Builder
	b.WriteString(inputFingerprint(packages, defines, true))
	b.WriteString("\x00edition:")
	b.WriteString(currentEdition)
	appendCompilerIdentity(&b)
	return computeChecksum(b.String())
}

// validationContextFingerprint covers the non-source inputs of the semantic
// pass: file paths, -D defines, imported C header contents, edition, strict
// mode and compiler identity. Per-file validation keys combine this with the
// program symbol table and that one file's source hash.
func validationContextFingerprint(packages []*Package, defines defineList) string {
	var b strings.Builder
	b.WriteString(inputFingerprint(packages, defines, false))
	b.WriteString("\x00edition:" + currentEdition)
	fmt.Fprintf(&b, "\x00strict:%t", ahoy.StrictLint)
	appendCompilerIdentity(&b)
	return computeChecksum(b.String())
}

func fpFunctionSig(b *strings.Builder, name string, params []ahoy.ParameterInfo, returns []string, inferRet bool) {
	b.WriteString(name)
	b.WriteByte('(')
	for _, p := range params {
		b.WriteString(p.Name)
		b.WriteByte(':')
		b.WriteString(p.Type)
		b.WriteByte(',')
	}
	b.WriteString(")->")
	for _, r := range returns {
		b.WriteString(r)
		b.WriteByte(',')
	}
	if inferRet {
		b.WriteString("infer")
	}
	b.WriteByte(';')
}

// validationSymbolsFingerprint hashes exactly the whole-program tables passed
// to ValidateSemanticsWithPathInProgramTypes. Function bodies are excluded so
// changing one file's body does not invalidate every other file's cached
// diagnostics; declaration changes do invalidate them.
func validationSymbolsFingerprint(names []string, methods map[string]map[string]*ahoy.MethodEntry,
	structs map[string]*ahoy.StructDefinition, enums map[string]*ahoy.EnumDefinition,
	functions map[string]*ahoy.FunctionSignature) string {
	var b strings.Builder
	sortedNames := append([]string(nil), names...)
	sort.Strings(sortedNames)
	b.WriteString("N:")
	for _, n := range sortedNames {
		b.WriteString(n)
		b.WriteByte('\x00')
	}
	b.WriteString("M:")
	recvs := make([]string, 0, len(methods))
	for r := range methods {
		recvs = append(recvs, r)
	}
	sort.Strings(recvs)
	for _, r := range recvs {
		mnames := make([]string, 0, len(methods[r]))
		for m := range methods[r] {
			mnames = append(mnames, m)
		}
		sort.Strings(mnames)
		for _, m := range mnames {
			e := methods[r][m]
			b.WriteString(r + "." + m + ":")
			if e != nil {
				if e.Info != nil {
					fmt.Fprintf(&b, "i(%s|%s|%t|%t)", e.Info.Receiver, e.Info.Name, e.Info.Associated, e.Info.Pointer)
				}
				if e.Sig != nil {
					fpFunctionSig(&b, e.Sig.Name, e.Sig.Parameters, e.Sig.ReturnTypes, e.Sig.IsInfer)
				}
			}
			b.WriteByte(';')
		}
	}
	b.WriteString("S:")
	snames := make([]string, 0, len(structs))
	for n := range structs {
		snames = append(snames, n)
	}
	sort.Strings(snames)
	for _, n := range snames {
		d := structs[n]
		if d == nil {
			continue
		}
		fmt.Fprintf(&b, "%s|%s|%t%t%t|", d.Name, d.Parent, d.IsContract, d.IsSum, d.IsC)
		for _, f := range d.Fields {
			fmt.Fprintf(&b, "%s:%s:%t%t%t,", f.Name, f.Type, f.IsStatic, f.IsConst, f.IsDefault)
		}
		b.WriteByte(';')
	}
	b.WriteString("E:")
	enames := make([]string, 0, len(enums))
	for n := range enums {
		enames = append(enames, n)
	}
	sort.Strings(enames)
	for _, n := range enames {
		d := enums[n]
		if d == nil {
			continue
		}
		b.WriteString(d.Name + "|")
		for _, mem := range d.Members {
			if mem != nil {
				b.WriteString(mem.Value + "=" + mem.DataType + ",")
			}
		}
		b.WriteByte(';')
	}
	b.WriteString("F:")
	fnames := make([]string, 0, len(functions))
	for n := range functions {
		fnames = append(fnames, n)
	}
	sort.Strings(fnames)
	for _, n := range fnames {
		f := functions[n]
		if f == nil {
			continue
		}
		fpFunctionSig(&b, f.Name, f.Parameters, f.ReturnTypes, f.IsInfer)
		b.WriteByte(';')
	}
	return computeChecksum(b.String())
}

// emitterContextFingerprint hashes only the inputs that can change a function's
// emitted C without changing that function's own source file or the shared
// preamble (both already part of functionIRKey): -D defines and imported C
// header contents. Source file contents are deliberately excluded. Hashing all
// sources here would give every one-file edit a brand-new emitter cache
// directory and force a full 2000-function re-emission.
func emitterContextFingerprint(packages []*Package, defines defineList) string {
	return inputFingerprint(packages, defines, false)
}

func inputFingerprint(packages []*Package, defines defineList, includeSources bool) string {
	var sb strings.Builder
	paths := make([]string, 0)
	contents := make(map[string]string)
	headerSet := make(map[string]bool)
	for _, p := range packages {
		for _, file := range p.Files {
			paths = append(paths, file.Path)
			contents[file.Path] = file.Content
			if file.AST == nil {
				continue
			}
			for _, child := range file.AST.Children {
				if child.Type == ahoy.NODE_IMPORT_STATEMENT && strings.HasSuffix(child.Value, ".h") {
					h := child.Value
					if !filepath.IsAbs(h) {
						h = filepath.Clean(filepath.Join(filepath.Dir(file.Path), h))
					}
					headerSet[h] = true
				}
			}
		}
	}
	sort.Strings(paths)
	for _, path := range paths {
		sb.WriteString(path)
		sb.WriteString("\x00")
		if includeSources {
			sb.WriteString(computeChecksum(contents[path]))
		}
		sb.WriteString("\x00")
	}
	flagCopy := make([]string, len(defines))
	copy(flagCopy, defines)
	sort.Strings(flagCopy)
	for _, d := range flagCopy {
		sb.WriteString("D:" + d + "\x00")
	}
	headers := make([]string, 0, len(headerSet))
	for h := range headerSet {
		headers = append(headers, h)
	}
	sort.Strings(headers)
	for _, h := range headers {
		sb.WriteString("H:" + h + "\x00")
		if content, err := os.ReadFile(h); err == nil {
			sb.WriteString(computeChecksum(string(content)))
		} else {
			sb.WriteString("missing")
		}
		sb.WriteString("\x00")
	}
	return computeChecksum(sb.String())
}

// lintPackagesParallel runs the whole-program semantic pass for every file in
// parallel. Each checker works on one file with read-only program names and
// method tables, and writes only that file's SemanticErrors, so the results are
// deterministic when flattened in package/file order afterwards.
//
// The cap matters more than the core count: each checker allocates a parser
// and its scope maps, and spawning one per file on a many-core machine spikes
// peak memory without improving the wall time much past a dozen workers.
func lintPackagesParallel(packages []*Package, programNames []string, programMethods map[string]map[string]*ahoy.MethodEntry, programStructs map[string]*ahoy.StructDefinition, programEnums map[string]*ahoy.EnumDefinition, programFunctions map[string]*ahoy.FunctionSignature) {
	files := make([]*PackageFile, 0)
	for _, p := range packages {
		for i := range p.Files {
			files = append(files, &p.Files[i])
		}
	}
	lintFilesParallel(files, programNames, programMethods, programStructs, programEnums, programFunctions)
}

func lintFilesParallel(files []*PackageFile, programNames []string, programMethods map[string]map[string]*ahoy.MethodEntry, programStructs map[string]*ahoy.StructDefinition, programEnums map[string]*ahoy.EnumDefinition, programFunctions map[string]*ahoy.FunctionSignature) {
	if len(files) == 0 {
		return
	}
	if len(files) == 1 {
		files[0].SemanticErrors = validateSemanticsWithTokens(files[0].lintTokens(), files[0].Path, programNames, programMethods, programStructs, programEnums, programFunctions)
		return
	}

	workers := runtime.GOMAXPROCS(0)
	if workers > len(files) {
		workers = len(files)
	}
	if workers > 16 {
		workers = 16
	}
	if v := os.Getenv("AHOY_LINT_WORKERS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			workers = n
		}
	}

	jobs := make(chan *PackageFile)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for file := range jobs {
				file.SemanticErrors = validateSemanticsWithTokens(file.lintTokens(), file.Path, programNames, programMethods, programStructs, programEnums, programFunctions)
			}
		}()
	}
	for _, file := range files {
		jobs <- file
	}
	close(jobs)
	wg.Wait()
}

// collectPackages returns the main package plus every imported package, without
// duplicates.
func collectPackages(pkg *Package, imports map[string]*Package) []*Package {
	result := []*Package{pkg}
	seen := map[*Package]bool{pkg: true}
	for _, imported := range imports {
		if imported == nil || seen[imported] {
			continue
		}
		seen[imported] = true
		result = append(result, imported)
	}
	return result
}

// diagnosticsFromPackage gathers every diagnostic recorded while loading a
// package, including definitions that collide across the program's files.
func diagnosticsFromPackage(pkg *Package) []ahoy.ParseError {
	var diagnostics []ahoy.ParseError
	for _, file := range pkg.Files {
		diagnostics = append(diagnostics, file.AllErrors()...)
	}
	diagnostics = append(diagnostics, findDuplicateFunctions(pkg)...)
	return diagnostics
}

// findDuplicateFunctions reports functions defined more than once across the
// files of a single program. Ahoy has no overloading, and compilation would
// otherwise silently keep whichever definition wins in the generated C.
func findDuplicateFunctions(pkg *Package) []ahoy.ParseError {
	type definition struct {
		file string
		line int
	}
	seen := make(map[string]definition)
	var diagnostics []ahoy.ParseError
	for _, file := range pkg.Files {
		if file.AST == nil {
			continue
		}
		for _, child := range file.AST.Children {
			if child.Type != ahoy.NODE_FUNCTION {
				continue
			}
			if first, exists := seen[child.Value]; exists {
				diagnostics = append(diagnostics, ahoy.ParseError{
					Message: fmt.Sprintf("Function '%s' is already declared in %s (line %d); Ahoy doesn't support function overloading (files sharing one program name in a directory compile together: scratch files want unique program names, or none for standalone)",
						child.Value, filepath.Base(first.file), first.line),
					Line:   child.Line,
					Column: child.Column,
					File:   file.Path,
				})
				continue
			}
			seen[child.Value] = definition{file: file.Path, line: child.Line}
		}
	}
	return diagnostics
}

// findCrossPackageDuplicateFunctions reports a function name declared in more
// than one package of one program. MergeWithImports keeps the import-first
// definition and silently drops the later one, so without this check a game
// helper named like an engine helper disappeared with no diagnostic.
func findCrossPackageDuplicateFunctions(packages []*Package) []ahoy.ParseError {
	type def struct {
		file string
		line int
		pkg  string
	}
	ordered := append([]*Package(nil), packages...)
	pkgPath := func(p *Package) string {
		if p == nil || len(p.Files) == 0 {
			return ""
		}
		return p.Files[0].Path
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Name != ordered[j].Name {
			return ordered[i].Name < ordered[j].Name
		}
		return pkgPath(ordered[i]) < pkgPath(ordered[j])
	})
	seen := make(map[string]def)
	var diagnostics []ahoy.ParseError
	for _, p := range ordered {
		for _, file := range p.Files {
			if file.AST == nil {
				continue
			}
			for _, child := range file.AST.Children {
				if child.Type != ahoy.NODE_FUNCTION || child.Value == "" {
					continue
				}
				first, exists := seen[child.Value]
				if !exists {
					path := child.File
					if path == "" {
						path = file.Path
					}
					seen[child.Value] = def{file: path, line: child.Line, pkg: p.Name}
					continue
				}
				if first.pkg == p.Name && first.file == file.Path {
					continue // the per-package duplicate check owns this case
				}
				path := child.File
				if path == "" {
					path = file.Path
				}
				diagnostics = append(diagnostics, ahoy.ParseError{
					Message: fmt.Sprintf("Function '%s' is declared in more than one package (%s:%d and %s); Ahoy merges imported packages into one global namespace. Rename one, or move the shared helper into a single package",
						child.Value, first.file, first.line, path),
					Line:   child.Line,
					Column: child.Column,
					File:   path,
				})
			}
		}
	}
	return diagnostics
}

// dedupeDiagnostics removes repeated diagnostics, keeping the first occurrence.
// A file can be validated more than once: directly, and again as part of the
// multi-file program it belongs to.
func dedupeDiagnostics(diagnostics []ahoy.ParseError) []ahoy.ParseError {
	seen := make(map[string]bool, len(diagnostics))
	result := make([]ahoy.ParseError, 0, len(diagnostics))
	for _, d := range diagnostics {
		key := fmt.Sprintf("%s\x00%d\x00%d\x00%s", d.File, d.Line, d.Column, d.Message)
		if seen[key] {
			continue
		}
		seen[key] = true
		result = append(result, d)
	}
	return result
}

// printDiagnostics writes diagnostics as file:line:column with the offending
// source line and a caret, and returns how many of them are fatal. Warnings are
// reported but never fail a build (-quiet suppresses them for clean Atoy runs).
// jsonFixEdit / jsonFix mirror pkg.DiagnosticFix for JSON output.
type jsonFixEdit struct {
	Line      int    `json:"line"`
	Column    int    `json:"column"`
	EndLine   int    `json:"end_line"`
	EndColumn int    `json:"end_column"`
	Text      string `json:"text"`
}

type jsonFix struct {
	Title string        `json:"title"`
	Edits []jsonFixEdit `json:"edits"`
}

type jsonDiagnostic struct {
	File      string   `json:"file"`
	Line      int      `json:"line"`
	Column    int      `json:"column"`
	EndLine   int      `json:"end_line,omitempty"`
	EndColumn int      `json:"end_column,omitempty"`
	Severity  string   `json:"severity"`
	Code      string   `json:"code,omitempty"`
	Message   string   `json:"message"`
	Excerpt   string   `json:"excerpt,omitempty"`
	Fix       *jsonFix `json:"fix,omitempty"`
}

// lastDiagnosticWarnings records warnings seen by the last printDiagnostics
// call so -Werror can fail the build without changing every call site.
var lastDiagnosticWarnings int

func toJSONFix(f *ahoy.DiagnosticFix) *jsonFix {
	if f == nil || len(f.Edits) == 0 {
		return nil
	}
	out := &jsonFix{Title: f.Title}
	for _, e := range f.Edits {
		out.Edits = append(out.Edits, jsonFixEdit{Line: e.Line, Column: e.Column, EndLine: e.EndLine, EndColumn: e.EndColumn, Text: e.Text})
	}
	return out
}

// spanEnd returns the end position for a diagnostic, falling back to the end
// of the source line when the diagnostic did not record one.
func spanEnd(d ahoy.ParseError, sources map[string]string) (int, int) {
	endLine := d.Line
	endCol := d.EndColumn
	if endCol > 0 {
		if d.EndLine > 0 {
			endLine = d.EndLine
		}
		return endLine, endCol
	}
	if src, ok := sources[d.File]; ok && d.Line > 0 {
		lines := strings.Split(src, "\n")
		if d.Line <= len(lines) {
			endCol = len(strings.TrimRight(lines[d.Line-1], "\r")) + 1
		}
	}
	return endLine, endCol
}

// emitDiagnosticJSONError prints one synthetic diagnostic in JSON mode.
func emitDiagnosticJSONError(file, message string) {
	out := []jsonDiagnostic{{File: file, Line: 0, Column: 0, Severity: "error", Message: message}}
	data, _ := json.MarshalIndent(out, "", "  ")
	fmt.Println(string(data))
}

func printDiagnostics(diagnostics []ahoy.ParseError, sources map[string]string) (fatal int) {
	lastDiagnosticWarnings = 0
	if len(diagnostics) == 0 {
		if diagnosticsJSONOutput {
			fmt.Println("[]")
		}
		return 0
	}

	sorted := make([]ahoy.ParseError, len(diagnostics))
	copy(sorted, diagnostics)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].File != sorted[j].File {
			return sorted[i].File < sorted[j].File
		}
		if sorted[i].Line != sorted[j].Line {
			return sorted[i].Line < sorted[j].Line
		}
		return sorted[i].Column < sorted[j].Column
	})

	if diagnosticsJSONOutput {
		out := make([]jsonDiagnostic, 0, len(sorted))
		for _, d := range sorted {
			if d.IsWarning() && quietWarnings {
				continue
			}
			severity := "error"
			if d.IsWarning() {
				severity = "warning"
				lastDiagnosticWarnings++
			} else {
				fatal++
			}
			file := d.File
			if file == "" {
				file = "<unknown>"
			}
			endLine, endCol := spanEnd(d, sources)
			out = append(out, jsonDiagnostic{
				File: file, Line: d.Line, Column: d.Column, Severity: severity, Message: d.Message,
				EndLine: endLine, EndColumn: endCol, Code: d.Code,
				Excerpt: sourceExcerpt(sources[file], d.Line, d.Column),
				Fix:     toJSONFix(d.Fix),
			})
		}
		data, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(data))
		return fatal
	}

	for _, d := range sorted {
		if d.IsWarning() && quietWarnings {
			continue
		}
		severity := "error"
		if d.IsWarning() {
			severity = "warning"
			lastDiagnosticWarnings++
		} else {
			fatal++
		}
		file := d.File
		if file == "" {
			file = "<unknown>"
		}
		fmt.Fprintf(os.Stderr, "%s:%d:%d: %s: %s\n", file, d.Line, d.Column, severity, d.Message)
		if excerpt := sourceExcerpt(sources[file], d.Line, d.Column); excerpt != "" {
			fmt.Fprint(os.Stderr, excerpt)
		}
	}
	return fatal
}

// cleanCCompilerOutput collapses the doubled path some C compilers emit for
// #line filenames (output//abs/path/file.ahoy) back to the real Ahoy path.
func cleanCCompilerOutput(text, outputDir string) string {
	text = strings.TrimRight(text, "\n")
	if outputDir != "" {
		clean := filepath.Clean(outputDir)
		text = strings.ReplaceAll(text, clean+"//", "/")
	}
	return text
}

// sourceExcerpt renders one source line with a caret under the reported column.
func sourceExcerpt(content string, line, column int) string {
	if content == "" || line <= 0 {
		return ""
	}
	lines := strings.Split(content, "\n")
	if line > len(lines) {
		return ""
	}
	text := strings.TrimRight(lines[line-1], "\r")
	if strings.TrimSpace(text) == "" {
		return ""
	}

	// Tabs would misalign the caret, so measure the prefix with them expanded.
	const tabWidth = 4
	expand := func(s string) string {
		return strings.ReplaceAll(s, "\t", strings.Repeat(" ", tabWidth))
	}
	if column < 1 {
		column = 1
	}
	if column > len(text)+1 {
		column = len(text) + 1
	}
	caretOffset := len(expand(text[:column-1]))

	gutter := fmt.Sprintf("%5d | ", line)
	var b strings.Builder
	b.WriteString(gutter)
	b.WriteString(expand(text))
	b.WriteString("\n")
	b.WriteString(strings.Repeat(" ", len(gutter)+caretOffset))
	b.WriteString("^\n")
	return b.String()
}

func showHelp() {
	fmt.Println("Ahoy Language Compiler")
	fmt.Println("======================")
	fmt.Println()
	fmt.Println("Usage:")
	fmt.Println("  ahoy -f <file.ahoy> [options]")
	fmt.Println("  ahoy <command> [args]")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  check [paths] [--json] [--strict]   Lint a file, directory or ahoy.toml project")
	fmt.Println("  test [paths] [-run RE] [-json]      Run *_test.ahoy tests (? expect:, ? expect-exit:, ? timeout-ms:,")
	fmt.Println("                                      ? seeds: N, ? skip:, ? tag:; flags -seed -seeds -tag -skip-tag)")
	fmt.Println("  fmt [paths] [-check] [-]            Format files in place, check, or stdin -> stdout")
	fmt.Println("  fix [paths] [--dry-run]             Apply safe automatic fixes from diagnostics")
	fmt.Println("  doc <symbol> [--json] [--list]      Look up stdlib/program symbols and signatures")
	fmt.Println("  guide [topic] [--list]              Print the language reference (llms.txt by default) offline")
	fmt.Println("  new <dir>                           Create a starter project (ahoy.toml, main.ahoy, main_test.ahoy)")
	fmt.Println("  repl | dap | keygen | sign-lock     REPL, debug adapter, lockfile signing")
	fmt.Println("  version | help                      Version / this help")
	fmt.Println()
	fmt.Println("Options:")
	fmt.Println("  -f <file>     Input .ahoy source file (required)")
	fmt.Println("  -r            Run the compiled C program")
	fmt.Println("  -no-run       Compile the executable without running it (debugger build tasks)")
	fmt.Println("  -call <name>  Run a declared no-argument function instead of main")
	fmt.Println("  -release      Use optimizing compiler (gcc/clang -O3, x86-64-v2; AHOY_LTO=1 enables LTO, AHOY_MARCH=none opt out)")
	fmt.Println("  -profile      Profile the program with gprof (implies -r; gcc/clang -pg)")
	fmt.Println("  -profile-top  Functions shown in the -profile flat report (default 25)")
	fmt.Println("  -race         Build with ThreadSanitizer (gcc/clang) to report data races")
	fmt.Println("  -fast         Disable runtime array bounds checks (expert opt-in)")
	fmt.Println("  -checked-arith  Trap int overflow and division by zero at runtime")
	fmt.Println("  -no-crash-lines  Drop volatile crash-location stores (keeps bounds checks and #line)")
	fmt.Println("  -show_leaks   Enable memory leak detection with AddressSanitizer")
	fmt.Println("  -debug-info   DWARF debug build for gdb/lldb with source #line mappings")
	fmt.Println("  -target <t>   Cross-compile to target: linux, windows, macos, web, android, or all")
	fmt.Println("  -format       Format the source file")
	fmt.Println("  -format-width <n>       Max columns for an inlined if/else or function line (default 120)")
	fmt.Println("  -format-loop-width <n>  Max columns for an inlined loop body (default 100)")
	fmt.Println("  -format-switch-width <n> Max columns for an inlined switch arm (default 120)")
	fmt.Println("  -lint         Check for errors without compiling")
	fmt.Println("  -no_semantics Skip semantic validation (types, undeclared names, duplicates)")
	fmt.Println("  -strict       Enable strict lint warnings (unused variables, unreachable code, etc.; default off)")
	fmt.Println("  -quiet        Suppress warnings (errors still fail); for clean Atoy runs")
	fmt.Println("  -diagnostics-json  Emit compiler diagnostics as JSON (use with -lint)")
	fmt.Println("  -Werror       Enable strict lint warnings and fail on them (exit 1 when any are reported)")
	fmt.Println("  -gen_stdlib_docs   Generate stdlib API reference as .ahoy file")
	fmt.Println("  -cache        Enable incremental builds (cache parsed files)")
	fmt.Println("  -cache-run    Reuse the last executable when inputs are unchanged; rebuild changed sources incrementally")
	fmt.Println("  -typed-ir     Use the experimental typed-IR -> portable C11 backend")
	fmt.Println("  -typed-ir-backend <name>  Typed IR emitter: c11 (default), llvm-ir, or wasm")
	fmt.Println("  -emit-c       Emit one unity C TU on stdout and exit (no files, no C compile)")
	fmt.Println("  -emit-c-out <path>  -emit-c output path (default - = stdout)")
	fmt.Println("  -emit-manifest <path>  Write the -emit-c build manifest JSON")
	fmt.Println("  -from-c       Convert a C header/source file (-f) to .ahoy and exit (no C compile)")
	fmt.Println("  -from-c-out <p>  -from-c output path (default: input name with .ahoy; - = stdout)")
	fmt.Println("  -from-c-mode <m>  doc | decls | foreign | treesitter | full (default auto: .h=doc, .c=full)")
	fmt.Println("  -from-c-arena <m>  preserve | owned | frame | scene (default preserve; .c body conversion)")
	fmt.Println("  -from-c-report <p>  Write the -from-c JSON conversion report to path")
	fmt.Println("  -from-c-strict  Fail -from-c on the first unsupported C construct")
	fmt.Println("  -from-c-target <t>  C ABI: linux/macos/web (LP64) or windows (LLP64 long)")
	fmt.Println("  -I <dir>        Include path for -from-c (repeatable)")
	fmt.Println("  -D NAME       Define NAME for `#if NAME then` blocks (repeatable, comma-separated)")
	fmt.Println("  -edition TAG  Language edition: legacy or dated tag (default 2026-11)")
	fmt.Println("  -lock         Generate ahoy.lock from ahoy.toml (semver ranges + checksums)")
	fmt.Println("  -o NAME       Override output executable name (default: input file basename)")
	fmt.Println("  -output-dir DIR  Generated C/header directory (default: output)")
	fmt.Println("  -hotreload    Enable hot code reloading (development only, keeps window open)")
	fmt.Println("  -coldreload   Enable cold reload (development only, auto-recompile and restart)")
	fmt.Println("  -h            Show this help message")
	fmt.Println()
	fmt.Println("Diagnostics:")
	fmt.Println("  Type errors, undeclared variables, argument mismatches and duplicate")
	fmt.Println("  definitions are reported as file:line:column with the source line and")
	fmt.Println("  a caret. Use -no_semantics to compile without these checks.")
	fmt.Println()
	fmt.Println("Compilation modes:")
	fmt.Println("  Default:         Legacy AST-to-C generator (complete language)")
	fmt.Println("  -typed-ir:       Experimental typed-IR -> portable C11 backend")
	fmt.Println("  Default (debug): Uses TCC for fast compilation (~5ms)")
	fmt.Println("  ahoy tasks:      gcc/clang/MSVC even in debug (per-worker TLS arenas)")
	fmt.Println("  -sea (-r): Compile the generated C with the ahoy-sea compiler")
	fmt.Println("             instead of TCC (fast single-pass path, falls back to")
	fmt.Println("             the default backend; opt out with AHOY_SEA_SP=0)")
	fmt.Println("  -token-pass: With -sea: use the experimental token-stream backend")
	fmt.Println("             instead of single-pass (falls back to single-pass,")
	fmt.Println("             then default)")
	fmt.Println("  Release (-release): Uses gcc/clang with -O3 optimization")
	fmt.Println()
	fmt.Println("Development modes:")
	fmt.Println("  Hot Reload (-hotreload):  Keeps window open, reloads code on save (Raylib games)")
	fmt.Println("  Cold Reload (-coldreload): Auto-recompile and restart on save (any program)")
	fmt.Println("  Note: Both use TCC for instant compilation and cannot be used with -release")
	fmt.Println()
	fmt.Println("Cross-compilation targets:")
	fmt.Println("  linux    - Linux x86_64 (uses zig cc for cross-compilation)")
	fmt.Println("  windows  - Windows x86_64 (uses zig cc for cross-compilation)")
	fmt.Println("  macos    - macOS x86_64 (uses zig cc for cross-compilation)")
	fmt.Println("  web      - WebAssembly (requires Emscripten/emcc)")
	fmt.Println("  android  - Android arm64 libmain.so (requires the NDK; SDL3 backend)")
	fmt.Println("  all      - Build for linux, windows, web, and android")
	fmt.Println()
	fmt.Println("Build output:")
	fmt.Println("  Without -target: output/<name>")
	fmt.Println("  With -target:    build/<target>/<name> (with assets folder)")
	fmt.Println()
	fmt.Println("Examples:")
	fmt.Println("  ahoy -f main.ahoy                    # Compile to C only")
	fmt.Println("  ahoy -f main.ahoy -r                 # Compile and run (debug)")
	fmt.Println("  ahoy -f main.ahoy -r -release        # Compile and run (optimized)")
	fmt.Println("  ahoy -f main.ahoy -typed-ir -r       # Compile and run through typed IR")
	fmt.Println("  ahoy -f main.ahoy -hotreload         # Hot reload development mode")
	fmt.Println("  ahoy -f main.ahoy -coldreload        # Cold reload development mode")
	fmt.Println("  ahoy -f main.ahoy -target linux      # Build for Linux")
	fmt.Println("  ahoy -f main.ahoy -target all        # Build for all platforms")
	fmt.Println("  ahoy -f main.ahoy -lint              # Check for errors")
}

// handleHotReload compiles the program in hot reload mode
// This keeps the window open and reloads code on file changes
func handleHotReload(sourceFile string, ast *ahoy.ASTNode, absPath string, hasRaylib bool, raylibPath string, hasSDL bool, sdlRoot string, hasBox2D bool, box2dRoot string, hasBox3D bool, box3dRoot string) {
	outputDir := "output"
	sourceDir := filepath.Dir(absPath)

	// Generate library and host code
	fmt.Println("🔥 Hot Reload Mode - Generating code...")
	libraryCode, hostCode := GenerateCWithHotReload(ast, sourceFile, hasRaylib, raylibPath)

	// Write files
	os.MkdirAll(outputDir, 0755)

	libSourceFile := filepath.Join(outputDir, "libgame.c")
	hostSourceFile := filepath.Join(outputDir, "hotreload_host.c")
	libFile := filepath.Join(outputDir, "libgame.so")
	hostBinary := filepath.Join(outputDir, "hotreload_host")

	libraryCode = relativizeCIncludes(libraryCode, libSourceFile)

	err := os.WriteFile(libSourceFile, []byte(libraryCode), 0644)
	if err != nil {
		fmt.Printf("Error writing library source: %v\n", err)
		os.Exit(1)
	}

	err = os.WriteFile(hostSourceFile, []byte(hostCode), 0644)
	if err != nil {
		fmt.Printf("Error writing host source: %v\n", err)
		os.Exit(1)
	}

	// Compile library with TCC for fast iteration
	fmt.Println("⚡ Compiling game library with TCC...")

	tccPath := findTCCCompiler()
	var compiler string
	var libArgs []string

	initialTempLib := libFile + ".init.tmp"
	if tccPath != "" {
		compiler = tccPath
		libArgs = []string{"-shared", "-o", initialTempLib, libSourceFile}

		if hasRaylib {
			if raylibPath != "" {
				libArgs = append(libArgs, "-I"+raylibPath, "-L"+raylibPath)
			}
			libArgs = append(libArgs, "-lraylib", "-lm", "-lpthread", "-ldl")
		} else {
			libArgs = append(libArgs, "-lm")
			libArgs = append(libArgs, pthreadFlags()...)
		}
	} else {
		fmt.Println("⚠️  TCC not found, falling back to GCC...")
		compiler = "gcc"
		libArgs = []string{"-shared", "-fPIC", "-o", initialTempLib, libSourceFile, "-O0", "-g"}

		if hasRaylib {
			if raylibPath != "" {
				libArgs = append(libArgs, "-I"+raylibPath, "-L"+raylibPath)
			}
			libArgs = append(libArgs, "-lraylib", "-lm", "-lpthread", "-ldl", "-lrt", "-lX11")
		} else {
			libArgs = append(libArgs, "-lm")
			libArgs = append(libArgs, pthreadFlags()...)
		}
	}

	// Typed IR emits loop-body reload hooks under this macro; legacy output
	// ignores it. The library transform defines ahoy_check_reload().
	libArgs = append(libArgs, "-DAHOY_HOT_RELOAD")
	libArgs = withDefines(libArgs)
	if hasSDL {
		libArgs = append(libArgs, sdlLinkArgs(sdlRoot)...)
	}
	if hasBox2D {
		libArgs = append(libArgs, box2dLinkArgs(box2dRoot, hostTargetName())...)
	}
	if hasBox3D {
		libArgs = append(libArgs, box3dLinkArgs(box3dRoot)...)
	}
	cmd := exec.Command(compiler, libArgs...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		os.Remove(initialTempLib)
		fmt.Printf("Error compiling library:\n%s\n", output)
		os.Exit(1)
	}
	if err := os.Rename(initialTempLib, libFile); err != nil {
		os.Remove(initialTempLib)
		fmt.Printf("Error installing library: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("✓ Compiled library: %s\n", libFile)

	// Compile host with TCC (only once, doesn't change)
	fmt.Println("⚡ Compiling hot reload host...")

	var hostCompiler string
	var hostArgs []string

	if tccPath != "" {
		hostCompiler = tccPath
		hostArgs = []string{"-o", hostBinary, hostSourceFile, "-ldl", "-lpthread", "-lm"}
	} else {
		hostCompiler = "gcc"
		hostArgs = []string{"-o", hostBinary, hostSourceFile, "-ldl", "-lpthread", "-lm"}
	}

	cmd = exec.Command(hostCompiler, hostArgs...)
	output, err = cmd.CombinedOutput()
	if err != nil {
		fmt.Printf("Error compiling host:\n%s\n", output)
		os.Exit(1)
	}

	fmt.Printf("✓ Compiled host: %s\n", hostBinary)

	// Start the host in background
	fmt.Println()
	// The host runs with cwd = source dir, so hand it the absolute library
	// path instead of making it guess a relative "output/" location.
	absLibFile, absErr := filepath.Abs(libFile)
	if absErr != nil {
		absLibFile = libFile
	}
	hostCmd := exec.Command(hostBinary, absLibFile)
	hostCmd.Stdout = os.Stdout
	hostCmd.Stderr = os.Stderr
	hostCmd.Dir = sourceDir

	// Start host but don't exit when it stops - let the watcher continue
	go func() {
		err := hostCmd.Run()
		if err != nil {
			fmt.Printf("Host exited: %v\n", err)
		} else {
			fmt.Println("\n\033[32m[Hot Reload]\033[0m Host exited normally")
		}
		// Don't call os.Exit() - let the watcher continue running
	}()

	// Give the host time to start
	time.Sleep(hostStartupDelay)

	// Watch for file changes and recompile
	watchAndRecompileHot(sourceFile, sourceDir, libSourceFile, libFile, hasRaylib, raylibPath, hasSDL, sdlRoot, hasBox2D, box2dRoot, hasBox3D, box3dRoot)
}

// handleColdReload watches files and auto-recompiles (restarts program)
func handleColdReload(sourceFile string, absPath string, typedIR bool, defines []string) {
	fmt.Println("\n❄️  Cold Reload Mode - Auto-recompile enabled")
	fmt.Println("📝 Edit and save to auto-recompile and restart")
	fmt.Println("⚡ Using fast compilation")
	fmt.Println("🛑 Press Ctrl+C to stop")
	fmt.Println()

	sourceDir := filepath.Dir(absPath)

	// Do initial compilation and run
	compileAndRunCold(sourceFile, true, typedIR, defines)

	// Watch for changes
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		fmt.Printf("Error creating watcher: %v\n", err)
		return
	}
	defer watcher.Close()

	err = watcher.Add(sourceDir)
	if err != nil {
		fmt.Printf("Error watching directory: %v\n", err)
		return
	}

	var debounceTimer *time.Timer

	for {
		select {
		case event := <-watcher.Events:
			if !strings.HasSuffix(event.Name, ".ahoy") {
				continue
			}

			// A save is not always a plain write: editors (and `sed -i`) often
			// replace the file by writing a temp file and renaming it over the
			// original, which fsnotify reports as Create/Rename on the watched
			// directory rather than Write. Treat any of them as a change.
			if event.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Rename) != 0 {
				if debounceTimer != nil {
					debounceTimer.Stop()
				}

				debounceTimer = time.AfterFunc(coldReloadDebounce, func() {
					fmt.Println("\n📝 Change detected, recompiling...")
					compileAndRunCold(sourceFile, false, typedIR, defines)
				})
			}

		case err := <-watcher.Errors:
			fmt.Printf("Watcher error: %v\n", err)
		}
	}
}

// collectHotWatchDirs walks sourceFile and every .ahoy import it reaches,
// recording each directory in dirs. Directory imports (atoy's `../../engine`)
// expand to all .ahoy files in that directory, and relative imports resolve
// against the importing file. Headers and generated output are skipped.
func collectHotWatchDirs(path string, dirs map[string]bool, seen map[string]bool) {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	abs = filepath.Clean(abs)
	if seen[abs] {
		return
	}
	seen[abs] = true

	info, err := os.Stat(abs)
	if err != nil {
		return
	}
	if info.IsDir() {
		dirs[abs] = true
		entries, err := os.ReadDir(abs)
		if err != nil {
			return
		}
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			if strings.HasSuffix(ent.Name(), ".ahoy") {
				collectHotWatchDirs(filepath.Join(abs, ent.Name()), dirs, seen)
			}
		}
		return
	}
	if !strings.HasSuffix(abs, ".ahoy") {
		return
	}
	dirs[filepath.Dir(abs)] = true

	data, err := os.ReadFile(abs)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "import ") {
			continue
		}
		raw := strings.TrimSpace(strings.TrimPrefix(line, "import "))
		raw = strings.Trim(raw, "\"'")
		if raw == "" || strings.HasSuffix(raw, ".h") || strings.HasSuffix(raw, ".c") {
			continue
		}
		if !filepath.IsAbs(raw) {
			raw = filepath.Join(filepath.Dir(abs), raw)
		}
		collectHotWatchDirs(raw, dirs, seen)
	}
}

// refreshHotWatchDirs adds any newly imported directories to the watcher, so
// adding an import while the game is running starts receiving events too.
func refreshHotWatchDirs(watcher *fsnotify.Watcher, sourceFile string, watched map[string]bool) {
	dirs := make(map[string]bool)
	seen := make(map[string]bool)
	collectHotWatchDirs(sourceFile, dirs, seen)
	for dir := range dirs {
		if watched[dir] {
			continue
		}
		if err := watcher.Add(dir); err == nil {
			watched[dir] = true
			fmt.Printf("👁️  Watching: %s\n", dir)
		}
	}
}

// watchAndRecompileHot watches for file changes and recompiles the library for hot reload
func watchAndRecompileHot(sourceFile, sourceDir string, libSourceFile, libFile string, hasRaylib bool, raylibPath string, hasSDL bool, sdlRoot string, hasBox2D bool, box2dRoot string, hasBox3D bool, box3dRoot string) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		fmt.Printf("Error creating watcher: %v\n", err)
		return
	}
	defer watcher.Close()

	// Watch the source file, its directory, and every directory reached by
	// its imports (engine included). New imports are added on later events.
	watchedDirs := make(map[string]bool)
	refreshHotWatchDirs(watcher, sourceFile, watchedDirs)

	// Also watch common shader directories if they exist
	shaderDirs := []string{
		filepath.Join(sourceDir, "shaders"),
		filepath.Join(sourceDir, "shader"),
		filepath.Join(sourceDir, "glsl"),
	}
	for _, dir := range shaderDirs {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			if err := watcher.Add(dir); err == nil {
				watchedDirs[dir] = true
				fmt.Printf("👁️  Also watching: %s\n", filepath.Base(dir))
			}
		}
	}

	var debounceTimer *time.Timer

	for {
		select {
		case event := <-watcher.Events:
			// Watch for .ahoy, .vs (vertex shader), and .fs (fragment shader) files
			isWatchedFile := strings.HasSuffix(event.Name, ".ahoy") ||
				strings.HasSuffix(event.Name, ".vs") ||
				strings.HasSuffix(event.Name, ".fs") ||
				strings.HasSuffix(event.Name, ".shader")

			if !isWatchedFile {
				continue
			}
			if strings.HasSuffix(event.Name, ".ahoy") {
				refreshHotWatchDirs(watcher, sourceFile, watchedDirs)
			}

			// A save is not always a plain write: editors (and `sed -i`) often
			// replace the file by writing a temp file and renaming it over the
			// original, which fsnotify reports as Create/Rename on the watched
			// directory rather than Write. Treat any of them as a change.
			if event.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Rename) != 0 {
				if debounceTimer != nil {
					debounceTimer.Stop()
				}

				// Show which file triggered the reload
				fileName := filepath.Base(event.Name)
				fileType := "code"
				if strings.HasSuffix(event.Name, ".vs") || strings.HasSuffix(event.Name, ".fs") ||
					strings.HasSuffix(event.Name, ".shader") {
					fileType = "shader"
				}

				// 120ms absorbs editor temp-file/rename sequences and the
				// tail of a slow save without making reloads feel laggy.
				debounceTimer = time.AfterFunc(hotReloadDebounce, func() {
					fmt.Printf("\n📝 %s file changed: %s\n", fileType, fileName)
					recompileLibraryHot(sourceFile, libSourceFile, libFile, hasRaylib, raylibPath, hasSDL, sdlRoot, hasBox2D, box2dRoot, hasBox3D, box3dRoot)
				})
			}

		case err := <-watcher.Errors:
			fmt.Printf("Watcher error: %v\n", err)
		}
	}
}

// recompileLibraryHot recompiles the game library for hot reload
func recompileLibraryHot(sourceFile, libSourceFile, libFile string, hasRaylib bool, raylibPath string, hasSDL bool, sdlRoot string, hasBox2D bool, box2dRoot string, hasBox3D bool, box3dRoot string) {
	fmt.Println("\n🔄 Change detected, recompiling...")
	start := time.Now()

	// Get absolute path
	absPath, err := filepath.Abs(sourceFile)
	if err != nil {
		fmt.Printf("❌ Error resolving file path: %v\n", err)
		return
	}

	// Load the full package (handles multi-file programs). Validation is off:
	// these paths never read the diagnostics and go straight to codegen.
	pm := NewPackageManager(filepath.Dir(absPath))
	pm.ValidateOnLoad = false
	pkg, err := pm.LoadPackageFromFile(absPath)
	if err != nil {
		fmt.Printf("❌ Error loading package: %v\n", err)
		return
	}

	// Resolve imports
	imports, err := resolveImports(pkg, pm, absPath)
	if err != nil {
		fmt.Printf("❌ Error resolving imports: %v\n", err)
		return
	}

	// Merge package with imports
	ast := MergeWithImports(pkg, imports)

	// Regenerate C code
	libraryCode, _ := GenerateCWithHotReload(ast, sourceFile, hasRaylib, raylibPath)

	libraryCode = relativizeCIncludes(libraryCode, libSourceFile)

	err = os.WriteFile(libSourceFile, []byte(libraryCode), 0644)
	if err != nil {
		fmt.Printf("❌ Error writing library source: %v\n", err)
		return
	}

	// Recompile library with TCC for fast iteration
	// Use temporary file to avoid corrupting the working library on compilation errors
	tempLibFile := libFile + ".tmp"

	tccPath := findTCCCompiler()
	var compiler string
	var libArgs []string

	if tccPath != "" {
		compiler = tccPath
		libArgs = []string{"-shared", "-o", tempLibFile, libSourceFile}

		if hasRaylib {
			if raylibPath != "" {
				libArgs = append(libArgs, "-I"+raylibPath, "-L"+raylibPath)
			}
			libArgs = append(libArgs, "-lraylib", "-lm", "-lpthread", "-ldl")
		} else {
			libArgs = append(libArgs, "-lm")
			libArgs = append(libArgs, pthreadFlags()...)
		}
	} else {
		compiler = "gcc"
		libArgs = []string{"-shared", "-fPIC", "-o", tempLibFile, libSourceFile, "-O0", "-g"}

		if hasRaylib {
			if raylibPath != "" {
				libArgs = append(libArgs, "-I"+raylibPath, "-L"+raylibPath)
			}
			libArgs = append(libArgs, "-lraylib", "-lm", "-lpthread", "-ldl", "-lrt", "-lX11")
		} else {
			libArgs = append(libArgs, "-lm")
			libArgs = append(libArgs, pthreadFlags()...)
		}
	}

	// Typed IR emits loop-body reload hooks under this macro; legacy output
	// ignores it. The library transform defines ahoy_check_reload().
	libArgs = append(libArgs, "-DAHOY_HOT_RELOAD")
	libArgs = withDefines(libArgs)
	if hasSDL {
		libArgs = append(libArgs, sdlLinkArgs(sdlRoot)...)
	}
	if hasBox2D {
		libArgs = append(libArgs, box2dLinkArgs(box2dRoot, hostTargetName())...)
	}
	if hasBox3D {
		libArgs = append(libArgs, box3dLinkArgs(box3dRoot)...)
	}
	cmd := exec.Command(compiler, libArgs...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		fmt.Printf("❌ Compilation failed:\n%s\n", output)
		// Remove temp file if it exists
		os.Remove(tempLibFile)
		return
	}

	// Only replace the real library if compilation succeeded
	err = os.Rename(tempLibFile, libFile)
	if err != nil {
		fmt.Printf("❌ Error updating library: %v\n", err)
		os.Remove(tempLibFile)
		return
	}

	elapsed := time.Since(start)
	fmt.Printf("✅ Recompiled in %v (library will auto-reload)\n", elapsed)
}

// compileAndRunCold compiles and runs for cold reload mode
func compileAndRunCold(sourceFile string, isInitial bool, typedIR bool, defines []string) {
	start := time.Now()

	// Get absolute path
	absPath, err := filepath.Abs(sourceFile)
	if err != nil {
		fmt.Printf("❌ Error resolving file path: %v\n", err)
		return
	}

	// Load the full package (handles multi-file programs). Validation is off:
	// this path never reads the diagnostics and goes straight to codegen.
	pm := NewPackageManager(filepath.Dir(absPath))
	pm.ValidateOnLoad = false
	pkg, err := pm.LoadPackageFromFile(absPath)
	if err != nil {
		fmt.Printf("❌ Error loading package: %v\n", err)
		return
	}

	// Resolve imports
	imports, err := resolveImports(pkg, pm, absPath)
	if err != nil {
		fmt.Printf("❌ Error resolving imports: %v\n", err)
		return
	}

	// Merge package with imports
	ast := MergeWithImports(pkg, imports)

	// Generate C code. Cold reload uses the same backend selection as a
	// normal build; typed IR contributes its C11 translation unit here.
	var headerCode string
	var files map[string]string
	if typedIR {
		setTypedIRDefines(defines)
		packageASTs := []*ahoy.ASTNode{}
		for _, imported := range collectPackages(pkg, imports) {
			for _, importedFile := range imported.Files {
				if importedFile.AST != nil {
					packageASTs = append(packageASTs, importedFile.AST)
				}
			}
		}
		var genErr error
		headerCode, files, genErr = generateTypedIRC(ast, sourceFile, packageASTs)
		if genErr != nil {
			fmt.Printf("❌ Typed IR code generation failed: %v\n", genErr)
			return
		}
	} else {
		headerCode, files = generateC(ast, sourceFile)
		if codegenFatalErrors > 0 {
			os.Exit(1)
		}
	}
	cCode, ok := files["main.c"]
	if !ok || cCode == "" {
		fmt.Println("❌ Code generation failed")
		return
	}

	// Write C file
	outputDir := "output"
	os.MkdirAll(outputDir, 0755)

	baseName := filepath.Base(sourceFile)
	baseName = strings.TrimSuffix(baseName, filepath.Ext(baseName))
	outputFile := filepath.Join(outputDir, baseName+".c")
	if typedIR {
		// Typed IR emits one unity translation unit named main.c.
		outputFile = filepath.Join(outputDir, "main.c")
	}
	executable := filepath.Join(outputDir, baseName)

	// Write every generated TU.
	for fname, content := range files {
		path := filepath.Join(outputDir, fname)
		written := content
		if fname != "main.h" {
			written = relativizeCIncludes(content, path)
		}
		if err := os.WriteFile(path, []byte(written), 0644); err != nil {
			fmt.Printf("❌ Error writing %s: %v\n", fname, err)
			return
		}
	}
	headerCode = relativizeCIncludes(headerCode, filepath.Join(outputDir, "main.h"))
	if err := os.WriteFile(filepath.Join(outputDir, "main.h"), []byte(headerCode), 0644); err != nil {
		fmt.Printf("❌ Error writing header file: %v\n", err)
		return
	}

	// Check for raylib from the full package
	hasRaylib := false
	raylibPath := ""
	for _, file := range pkg.Files {
		if file.AST != nil {
			for _, child := range file.AST.Children {
				if child.Type == ahoy.NODE_IMPORT_STATEMENT && strings.Contains(child.Value, "raylib.h") {
					hasRaylib = true
					raylibPath = filepath.Dir(absFromFile(file.Path, child.Value))
					break
				}
			}
		}
		if hasRaylib {
			break
		}
	}

	var compiler string
	// Cold reload also honours SDL3 imports (same scan as main).
	hasSDL, sdlRoot := detectSDL(pkg, imports)
	// Box2D likewise (Task 5): includes + libbox2d.a on every cold link.
	hasBox2D, box2dRoot := detectBox2D(pkg, imports)
	// box3d likewise (Task 7): includes + libbox3d.a on every cold link.
	hasBox3D, box3dRoot := detectBox3D(pkg, imports)

	var compileArgs []string

	// Use TCC for fast compilation in cold reload mode
	if !isInitial {
		fmt.Println("⚡ Recompiling with TCC...")
	}

	tccPath := findTCCCompiler()
	if tccPath == "" {
		fmt.Println("❌ TCC compiler not found, falling back to GCC")
		compiler = "gcc"
		compileArgs = []string{"-o", executable, outputFile, "-O0", "-g"}

		if hasRaylib {
			if raylibPath != "" {
				compileArgs = append(compileArgs, "-I"+raylibPath)
			}
			raylibArg, needsLibPath := raylibStaticLinkArg(raylibPath)
			if needsLibPath && raylibPath != "" {
				compileArgs = append(compileArgs, "-L"+raylibPath)
			}
			compileArgs = append(compileArgs, raylibArg, "-lm", "-lpthread", "-ldl", "-lrt", "-lX11")
		} else {
			compileArgs = append(compileArgs, "-lm")
			compileArgs = append(compileArgs, pthreadFlags()...)
		}
	} else {
		compiler = tccPath
		compileArgs = []string{"-o", executable, outputFile}

		if hasRaylib {
			if raylibPath != "" {
				compileArgs = append(compileArgs, "-I"+raylibPath)
			}
			raylibArg, needsLibPath := raylibStaticLinkArg(raylibPath)
			if needsLibPath && raylibPath != "" {
				compileArgs = append(compileArgs, "-L"+raylibPath)
			}
			compileArgs = append(compileArgs, raylibArg, "-lm", "-lpthread", "-ldl")
		} else {
			compileArgs = append(compileArgs, "-lm")
			compileArgs = append(compileArgs, pthreadFlags()...)
		}
	}
	if hasSDL {
		compileArgs = append(compileArgs, sdlLinkArgs(sdlRoot)...)
	}
	if hasBox2D {
		compileArgs = append(compileArgs, box2dLinkArgs(box2dRoot, hostTargetName())...)
	}
	if hasBox3D {
		compileArgs = append(compileArgs, box3dLinkArgs(box3dRoot)...)
	}

	compileArgs = withDefines(compileArgs)
	cmd := exec.Command(compiler, compileArgs...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		fmt.Printf("❌ Compilation failed:\n%s\n", output)
		return
	}

	elapsed := time.Since(start)
	fmt.Printf("✅ Compiled in %v\n", elapsed)

	// Run the program
	if isInitial {
		fmt.Println("🚀 Running program...")
	} else {
		fmt.Println("🔄 Restarting program...")
	}
	fmt.Println("==================")

	runCmd := raceAwareRunCommand(executable)
	runCmd.Stdout = os.Stdout
	runCmd.Stderr = os.Stderr
	err = runCmd.Run()

	fmt.Println("==================")
	if err != nil {
		fmt.Printf("⚠️  Program exited with error: %v\n", err)
	} else {
		fmt.Println("✅ Program exited successfully")
	}
	fmt.Println("📝 Watching for changes...")
}

// findTCCCompiler finds the TCC compiler
func findTCCCompiler() string {
	// Try system PATH first
	if path, err := exec.LookPath("tcc"); err == nil {
		return path
	}

	// Try local tcc directory
	localPaths := []string{
		"./tcc/tcc",
		"../tcc/tcc",
		"../../tcc/tcc",
	}

	for _, path := range localPaths {
		if _, err := os.Stat(path); err == nil {
			absPath, _ := filepath.Abs(path)
			return absPath
		}
	}

	return ""
}

// ---------------------------------------------------------------------------
// In-memory C bridge (-emit-c)
// ---------------------------------------------------------------------------

// ahoyLinkArgs returns every argument the sea compiler needs for this program
// after the source and -o. Shared by the normal `-sea` path and the -emit-c
// manifest so a cached build is linked exactly like a fresh one.
func ahoyLinkArgs(hasRaylib bool, raylibPath string, hasSDL bool, sdlRoot string, hasBox2D bool, box2dRoot string, hasBox3D bool, box3dRoot string) []string {
	args := []string{}
	if hasRaylib {
		if raylibPath != "" {
			args = append(args, "-I"+raylibPath)
		}
		raylibArg, needsLibPath := raylibStaticLinkArg(raylibPath)
		if needsLibPath && raylibPath != "" {
			args = append(args, "-L"+raylibPath)
		}
		args = append(args, raylibArg, "-lm", "-lpthread", "-ldl", "-lrt", "-lX11")
	} else {
		args = append(args, "-lm")
		args = append(args, pthreadFlags()...)
	}
	if hasSDL {
		args = append(args, sdlLinkArgs(sdlRoot)...)
	}
	if hasBox2D {
		args = append(args, box2dLinkArgs(box2dRoot, hostTargetName())...)
	}
	if hasBox3D {
		args = append(args, box3dLinkArgs(box3dRoot)...)
	}
	return withDefines(args)
}

// buildUnityC assembles one self-contained C translation unit from the
// generated per-file TUs. main.h is inlined (the in-memory path writes no
// files), duplicate #include lines and AHOY_MAIN_TU defines are dropped, and
// main.c is kept first so the runtime definitions precede per-file bodies.
func buildUnityC(headerCode string, files map[string]string) string {
	var buf strings.Builder
	buf.WriteString(headerCode)
	if !strings.HasSuffix(headerCode, "\n") {
		buf.WriteString("\n")
	}
	buf.WriteString("\n")

	names := make([]string, 0, len(files))
	for name := range files {
		if name == "main.h" {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	ordered := make([]string, 0, len(names))
	for _, name := range names {
		if name == "main.c" {
			ordered = append(ordered, name)
		}
	}
	for _, name := range names {
		if name != "main.c" {
			ordered = append(ordered, name)
		}
	}

	seenInc := make(map[string]bool)
	seenMainTU := make(map[string]bool)
	for _, name := range ordered {
		for _, line := range strings.Split(files[name], "\n") {
			tl := strings.TrimSpace(line)
			if tl == `#include "main.h"` {
				continue // header is inlined at the top
			}
			if strings.HasPrefix(tl, "#include") {
				if seenInc[tl] {
					continue
				}
				seenInc[tl] = true
			} else if strings.HasPrefix(tl, "#define AHOY_MAIN_TU") {
				if seenMainTU[tl] {
					continue
				}
				seenMainTU[tl] = true
			}
			buf.WriteString(line)
			buf.WriteString("\n")
		}
		buf.WriteString("\n")
	}
	return buf.String()
}

type emitManifestInput struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"mtime"`
	SHA1    string `json:"sha1,omitempty"`
}

type emitManifestDir struct {
	Path    string              `json:"path"`
	Program string              `json:"program,omitempty"`
	Entries []emitManifestInput `json:"entries"`
}

type emitManifest struct {
	Version    int                 `json:"version"`
	Program    string              `json:"program"`
	SourceFile string              `json:"source_file"`
	OutputDir  string              `json:"output_dir"`
	PrimaryTU  string              `json:"primary_tu"`
	UnitySHA1  string              `json:"unity_sha1"`
	Defines    []string            `json:"defines"`
	Flags      map[string]string   `json:"flags"`
	Files      []emitManifestInput `json:"files"`
	Dirs       []emitManifestDir   `json:"dirs"`
	Headers    []emitManifestInput `json:"headers"`
	LinkArgs   []string            `json:"link_args"`
	LinkInputs []emitManifestInput `json:"link_inputs,omitempty"`
	AhoyBin    emitManifestInput   `json:"ahoy_bin"`
}

type emitManifestData struct {
	pkg        *Package
	imports    map[string]*Package
	unityC     string
	sourceFile string
	outputDir  string
	primaryTU  string
	defines    []string
	flags      map[string]string
	linkArgs   []string
}

// fileManifestInput stats path and, when withHash is set, records its SHA1.
// Missing files are returned with empty SHA1 so the sea side can detect the
// mismatch and rebuild instead of reusing a stale cache entry.
func fileManifestInput(path string, withHash bool) emitManifestInput {
	in := emitManifestInput{Path: path}
	fi, err := os.Stat(path)
	if err != nil {
		return in
	}
	in.Size = fi.Size()
	in.ModTime = fi.ModTime().UnixNano()
	if withHash {
		if data, err := os.ReadFile(path); err == nil {
			sum := sha1.Sum(data)
			in.SHA1 = hex.EncodeToString(sum[:])
		}
	}
	return in
}

func writeEmitManifest(path string, d emitManifestData) error {
	absOut, err := filepath.Abs(d.outputDir)
	if err != nil {
		absOut = d.outputDir
	}
	m := emitManifest{
		Version:    1,
		Program:    d.pkg.Name,
		SourceFile: d.sourceFile,
		OutputDir:  absOut,
		PrimaryTU:  d.primaryTU,
		UnitySHA1:  func() string { s := sha1.Sum([]byte(d.unityC)); return hex.EncodeToString(s[:]) }(),
		Defines:    append([]string{}, d.defines...),
		Flags:      d.flags,
		LinkArgs:   append([]string{}, d.linkArgs...),
		AhoyBin:    emitManifestInput{},
	}
	if exe, err := os.Executable(); err == nil {
		m.AhoyBin = fileManifestInput(exe, false)
	}
	for _, arg := range d.linkArgs {
		lower := strings.ToLower(arg)
		if strings.HasSuffix(lower, ".a") || strings.HasSuffix(lower, ".so") ||
			strings.HasSuffix(lower, ".o") || strings.HasSuffix(lower, ".dylib") ||
			strings.HasSuffix(lower, ".lib") || strings.HasSuffix(lower, ".dll") {
			m.LinkInputs = append(m.LinkInputs, fileManifestInput(arg, false))
		}
	}

	// Every .ahoy source that participated in the merge. Directory listings
	// are recorded only for packages that share a `program NAME` across
	// files: a standalone script never absorbs its neighbours, so unrelated
	// scratch files in the same folder must not invalidate its cache.
	packages := collectPackages(d.pkg, d.imports)
	dirProgram := make(map[string]string) // dir -> program name
	seenFiles := make(map[string]bool)
	for _, p := range packages {
		prog := ""
		for _, f := range p.Files {
			if f.ProgramName != "" {
				prog = f.ProgramName
				break
			}
		}
		for _, f := range p.Files {
			abs, err := filepath.Abs(f.Path)
			if err != nil {
				abs = f.Path
			}
			if seenFiles[abs] {
				continue
			}
			seenFiles[abs] = true
			m.Files = append(m.Files, fileManifestInput(abs, true))
			if prog != "" {
				dirProgram[filepath.Dir(abs)] = prog
			}
		}
	}
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Path < m.Files[j].Path })

	dirs := make([]string, 0, len(dirProgram))
	for dir := range dirProgram {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	for _, dir := range dirs {
		prog := dirProgram[dir]
		entry := emitManifestDir{Path: dir, Program: prog}
		des, err := os.ReadDir(dir)
		if err == nil {
			for _, de := range des {
				if de.IsDir() || !strings.HasSuffix(de.Name(), ".ahoy") {
					continue
				}
				p := filepath.Join(dir, de.Name())
				if peekProgramName(p) != prog {
					continue
				}
				entry.Entries = append(entry.Entries, fileManifestInput(p, false))
			}
		}
		m.Dirs = append(m.Dirs, entry)
	}

	// C headers the generated program includes (quoted includes), plus the
	// .h imports from each Ahoy file. This is what the sea preprocessor will
	// read, so a changed header must invalidate the cache.
	seenHeaders := make(map[string]bool)
	addHeader := func(p string) {
		if p == "" || seenHeaders[p] {
			return
		}
		seenHeaders[p] = true
		m.Headers = append(m.Headers, fileManifestInput(p, true))
	}
	for _, line := range strings.Split(d.unityC, "\n") {
		t := strings.TrimSpace(line)
		const prefix = "#include \""
		if !strings.HasPrefix(t, prefix) || !strings.HasSuffix(t, "\"") {
			continue
		}
		p := t[len(prefix) : len(t)-1]
		if !filepath.IsAbs(p) {
			p = filepath.Join(absOut, p)
		}
		if _, err := os.Stat(p); err == nil {
			if abs, err := filepath.Abs(p); err == nil {
				p = abs
			}
			addHeader(p)
		}
	}
	for _, p := range packages {
		for _, f := range p.Files {
			if f.AST == nil {
				continue
			}
			for _, child := range f.AST.Children {
				if child.Type != ahoy.NODE_IMPORT_STATEMENT || !strings.HasSuffix(child.Value, ".h") {
					continue
				}
				h := absFromFile(f.Path, child.Value)
				if _, err := os.Stat(h); err == nil {
					addHeader(h)
				}
			}
		}
	}
	sort.Slice(m.Headers, func(i, j int) bool { return m.Headers[i].Path < m.Headers[j].Path })

	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0644)
}
