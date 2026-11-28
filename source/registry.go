package main

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Registry resolution is intentionally explicit: a dependency spec beginning
// with "registry:" names a package rather than a path. A registry can be a
// local directory (AHOY_REGISTRY / [registry] root) or an HTTP source
// (AHOY_REGISTRY_URL / [registry] url) serving an index.json per package and
// version tarballs. Downloaded packages are cached on disk and verified by the
// same checksum as local dependencies, so the lockfile stays authoritative.

const registrySpecPrefix = "registry:"

type RegistryConfig struct {
	Root  string
	URL   string
	Cache string
}

func configureRegistry(dir string, m *PackageManifest) RegistryConfig {
	c := RegistryConfig{}
	if m != nil {
		c.Root = m.RegistryRoot
		c.URL = m.RegistryURL
		c.Cache = m.RegistryCache
	}
	if v := os.Getenv("AHOY_REGISTRY"); v != "" {
		c.Root = v
	}
	if v := os.Getenv("AHOY_REGISTRY_URL"); v != "" {
		c.URL = v
	}
	if v := os.Getenv("AHOY_REGISTRY_CACHE"); v != "" {
		c.Cache = v
	}
	if c.Cache == "" {
		c.Cache = filepath.Join(dir, ".ahoy", "registry")
	}
	return c
}

func validRegistryName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_'
		if !ok {
			return false
		}
	}
	return true
}

func localRegistryVersions(root, pkg string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, pkg))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	versions := []string{}
	for _, e := range entries {
		if !e.IsDir() || !validRegistryName(e.Name()) {
			continue
		}
		if _, err := parseSemver(e.Name()); err == nil {
			versions = append(versions, e.Name())
		}
	}
	return versions, nil
}

func remoteRegistryVersions(base, pkg string) ([]string, error) {
	url := strings.TrimRight(base, "/") + "/" + pkg + "/index.json"
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch %s: HTTP %d", url, resp.StatusCode)
	}
	var index struct {
		Versions []string `json:"versions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&index); err != nil {
		return nil, fmt.Errorf("parse %s: %w", url, err)
	}
	versions := []string{}
	for _, v := range index.Versions {
		if _, err := parseSemver(v); err == nil {
			versions = append(versions, v)
		}
	}
	return versions, nil
}

func registryVersions(c RegistryConfig, pkg string) ([]string, error) {
	if c.Root != "" {
		return localRegistryVersions(c.Root, pkg)
	}
	if c.URL != "" {
		return remoteRegistryVersions(c.URL, pkg)
	}
	return nil, fmt.Errorf("no registry configured for package %q (set [registry] root/url or AHOY_REGISTRY*)", pkg)
}

// resolveRegistryGroup applies every constraint declared for one registry
// package (several manifest aliases may target the same package) and picks the
// highest available version that satisfies all of them. No such version is a
// conflict, reported with the competing constraints.
func resolveRegistryGroup(c RegistryConfig, pkg string, constraints []string) (string, error) {
	versions, err := registryVersions(c, pkg)
	if err != nil {
		return "", fmt.Errorf("registry package %q: %w", pkg, err)
	}
	sort.Slice(versions, func(i, j int) bool {
		a, ea := parseSemver(versions[i])
		b, eb := parseSemver(versions[j])
		if ea != nil || eb != nil {
			return versions[i] > versions[j]
		}
		return compareSemver(a, b) > 0
	})
	for _, v := range versions {
		ok := true
		for _, constraint := range constraints {
			if constraint != "" && !semverSatisfies(v, constraint) {
				ok = false
				break
			}
		}
		if ok {
			return v, nil
		}
	}
	return "", fmt.Errorf("registry conflict for %q: no version satisfies %s (available: %s)",
		pkg, strings.Join(nonEmpty(constraints), ", "), strings.Join(versions, ", "))
}

func nonEmpty(values []string) []string {
	out := []string{}
	for _, v := range values {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func registryPackageDir(c RegistryConfig, pkg, version string) (string, error) {
	if !validRegistryName(pkg) || !validRegistryName(version) {
		return "", fmt.Errorf("invalid registry package/version %q/%q", pkg, version)
	}
	if c.Root != "" {
		dir := filepath.Join(c.Root, pkg, version)
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			return "", fmt.Errorf("registry package %q version %s not found at %s", pkg, version, dir)
		}
		return dir, nil
	}
	if c.URL == "" {
		return "", fmt.Errorf("no registry configured for package %q", pkg)
	}
	dir := filepath.Join(c.Cache, pkg, version)
	if _, err := os.Stat(filepath.Join(dir, "ahoy.toml")); err == nil {
		return dir, nil
	}
	url := strings.TrimRight(c.URL, "/") + "/" + pkg + "/" + version + ".tar.gz"
	client := &http.Client{Timeout: 120 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return "", fmt.Errorf("fetch %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fetch %s: HTTP %d", url, resp.StatusCode)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".download-")
	if err != nil {
		return "", err
	}
	if err := extractTarGz(resp.Body, tmp); err != nil {
		os.RemoveAll(tmp)
		return "", fmt.Errorf("unpack %s: %w", url, err)
	}
	if err := os.RemoveAll(dir); err != nil {
		os.RemoveAll(tmp)
		return "", err
	}
	if err := os.Rename(tmp, dir); err != nil {
		os.RemoveAll(tmp)
		return "", err
	}
	return dir, nil
}

func extractTarGz(r io.Reader, dest string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Clean(h.Name)
		if name == "." || strings.HasPrefix(name, "..") || filepath.IsAbs(name) {
			return fmt.Errorf("unsafe archive entry %q", h.Name)
		}
		target := filepath.Join(dest, name)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, tr)
			f.Close()
			if err != nil {
				return err
			}
		}
	}
}
