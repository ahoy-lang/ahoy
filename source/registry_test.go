package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeRegistryPackage(t *testing.T, dir, name, version string) {
	t.Helper()
	pkgDir := filepath.Join(dir, name, version)
	if err := os.MkdirAll(pkgDir, 0755); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf("[package]\nname = %q\nversion = %q\n", name, version)
	if err := os.WriteFile(filepath.Join(pkgDir, "ahoy.toml"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}
	src := fmt.Sprintf("program %s\n@ util || int do\n\treturn 1\n$\n", name)
	if err := os.WriteFile(filepath.Join(pkgDir, "util.ahoy"), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
}

func clearRegistryEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"AHOY_REGISTRY", "AHOY_REGISTRY_URL", "AHOY_REGISTRY_CACHE"} {
		t.Setenv(key, "")
	}
}

func TestRegistryResolutionWithAliasesAndConflict(t *testing.T) {
	clearRegistryEnv(t)
	reg := t.TempDir()
	for _, v := range []string{"1.0.0", "1.2.0", "2.0.0"} {
		writeRegistryPackage(t, reg, "util", v)
	}
	project := t.TempDir()
	writeManifest := func(second string) {
		t.Helper()
		content := fmt.Sprintf(`[package]
name = "app"

[dependencies]
a = "registry:util@^1.0.0"
b = "registry:util@%s"

[registry]
root = %q
`, second, reg)
		if err := os.WriteFile(filepath.Join(project, "ahoy.toml"), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	writeManifest("<2.0.0")
	m, err := LoadManifest(project)
	if err != nil || m == nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	lock, err := resolveLock(project, m)
	if err != nil {
		t.Fatalf("resolveLock: %v", err)
	}
	for _, name := range []string{"a", "b"} {
		dep := lock.Dependencies[name]
		if dep.Source != "registry" || dep.Registry != "util" || dep.Version != "1.2.0" {
			t.Fatalf("%s resolved to %+v", name, dep)
		}
		if dep.Checksum == "" {
			t.Fatalf("%s has no checksum", name)
		}
	}
	lockPath := filepath.Join(project, "ahoy.lock")
	if err := writeLock(lockPath, lock); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateLock(project, m, loaded); err != nil {
		t.Fatalf("validateLock: %v", err)
	}
	if !strings.Contains(string(mustRead(t, lockPath)), `source = "registry"`) {
		t.Fatal("lock does not record registry source")
	}

	// Mutating the registry copy must invalidate the lock.
	src := filepath.Join(reg, "util", "1.2.0", "util.ahoy")
	if err := os.WriteFile(src, []byte("program util\n@ util || int do\n\treturn 2\n$\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := validateLock(project, m, loaded); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("mutated registry package should invalidate lock: %v", err)
	}

	// Mutually exclusive constraints on one registry package must fail as a
	// conflict, naming both constraints.
	writeManifest("^2.0.0")
	m, err = LoadManifest(project)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolveLock(project, m); err == nil || !strings.Contains(err.Error(), "registry conflict") {
		t.Fatalf("expected registry conflict: %v", err)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func registryTarball(t *testing.T, name, version string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	files := map[string]string{
		"ahoy.toml": fmt.Sprintf("[package]\nname = %q\nversion = %q\n", name, version),
		"util.ahoy": fmt.Sprintf("program %s\n@ util || int do\n\treturn 1\n$\n", name),
	}
	for path, content := range files {
		h := &tar.Header{Name: path, Mode: 0644, Size: int64(len(content))}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestRemoteRegistryResolutionAndCache(t *testing.T) {
	clearRegistryEnv(t)
	tarball := registryTarball(t, "util", "1.2.0")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/util/index.json":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"versions":["1.0.0","1.2.0","2.0.0"]}`)
		case "/util/1.2.0.tar.gz":
			w.Header().Set("Content-Type", "application/gzip")
			w.Write(tarball)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	project := t.TempDir()
	cache := filepath.Join(project, "cache")
	content := fmt.Sprintf(`[package]
name = "app"

[dependencies]
util = "registry:util@^1.2.0"

[registry]
url = %q
cache = %q
`, srv.URL, cache)
	if err := os.WriteFile(filepath.Join(project, "ahoy.toml"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(project)
	if err != nil || m == nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	lock, err := resolveLock(project, m)
	if err != nil {
		t.Fatalf("resolveLock: %v", err)
	}
	if lock.Dependencies["util"].Version != "1.2.0" || lock.Dependencies["util"].Source != "registry" {
		t.Fatalf("unexpected resolved dependency: %+v", lock.Dependencies["util"])
	}
	if _, err := os.Stat(filepath.Join(cache, "util", "1.2.0", "ahoy.toml")); err != nil {
		t.Fatalf("remote package was not cached: %v", err)
	}
	lockPath := filepath.Join(project, "ahoy.lock")
	if err := writeLock(lockPath, lock); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateLock(project, m, loaded); err != nil {
		t.Fatalf("validateLock: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cache, "util", "1.2.0", "util.ahoy"), []byte("program util\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := validateLock(project, m, loaded); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("mutated cache should invalidate lock: %v", err)
	}
}
