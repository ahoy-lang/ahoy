package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"testing"
)

// Cached test executables.
//
// Most tests in this package compile generated C with gcc and then run it.
// The ahoy compiler itself is fast (~50 ms); gcc is the expensive part
// (~100 ms per program, several per consolidated test). Since identical C
// always produces an identical executable, we key the gcc result on the
// generated C sources and flags and reuse the binary across test runs.
//
// The cache lives in the user cache dir (not the shared `output/` dir), so
// parallel runs and other agents don't race on cache files. Set
// AHOY_TEST_NO_CACHE=1 to bypass it.

func testBuildCacheDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, "ahoy", "test-exe-cache")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

func hashTestCompile(exePath string, cFiles []string, args []string) (string, error) {
	h := sha256.New()
	// Compiler identity: an upgrade changes the binary even for the same C.
	cc := testCCompiler()
	if out, err := exec.Command(cc, "--version").Output(); err == nil {
		_, _ = h.Write(out)
	} else {
		_, _ = h.Write([]byte(cc))
	}
	// The output name is part of the binary (symbol table / debug paths).
	_, _ = h.Write([]byte(filepath.Base(exePath)))
	for _, arg := range args {
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(arg))
	}
	// File contents, not names: a regenerated C file with the same content
	// is the same compilation.
	names := append([]string(nil), cFiles...)
	sort.Strings(names)
	for _, path := range names {
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		_, err = io.Copy(h, f)
		_ = f.Close()
		if err != nil {
			return "", err
		}
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func copyTestExecutable(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp-" + fmt.Sprint(os.Getpid())
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err = io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err = out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// testCCompiler returns the C compiler used for test programs. tcc is ~10x
// faster than gcc for these small generated files; gcc is the fallback for
// machines without tcc.
func testCCompiler() string {
	if p, err := exec.LookPath("tcc"); err == nil {
		return p
	}
	return "gcc"
}

// compileCached compiles cFiles into exePath, reusing a previously cached
// executable when the inputs are unchanged. Returns true when the cache hit.
func compileCached(exePath string, cFiles []string, args []string) (bool, error) {
	cc := testCCompiler()
	if os.Getenv("AHOY_TEST_NO_CACHE") != "" {
		cmd := exec.Command(cc, args...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return false, fmt.Errorf("%s: %w\n%s", cc, err, out)
		}
		return false, nil
	}

	key, err := hashTestCompile(exePath, cFiles, args)
	if err != nil {
		return false, err
	}
	cacheDir, err := testBuildCacheDir()
	if err != nil {
		return false, err
	}
	cached := filepath.Join(cacheDir, key)

	if info, err := os.Stat(cached); err == nil && info.Size() > 0 {
		if err := copyTestExecutable(cached, exePath); err == nil {
			return true, nil
		}
		// A partial/corrupt entry: fall through and rebuild it.
	}

	cmd := exec.Command(cc, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return false, fmt.Errorf("%s: %w\n%s", cc, err, out)
	}
	if err := copyTestExecutable(exePath, cached); err != nil {
		// A full cache is a nice-to-have, never a test failure.
		_ = err
	}
	return false, nil
}

// gccCacheReport logs a one-line summary at the end of a test run when
// AHOY_TEST_CACHE_STATS=1, useful for confirming the cache is working.
func gccCacheReport(t *testing.T) {
	if os.Getenv("AHOY_TEST_CACHE_STATS") == "" {
		return
	}
	dir, err := testBuildCacheDir()
	if err != nil {
		return
	}
	entries, _ := os.ReadDir(dir)
	t.Logf("test executable cache: %d entries in %s", len(entries), dir)
}
