package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// ahoy.lock is intentionally a small, readable TOML subset. It records the
// exact local path, resolved version, and content checksum of every dependency
// declared in ahoy.toml. Builds fail on a missing, stale, or non-matching lock
// so a dependency cannot drift between machines or edits.

const lockFileVersion = 1

type LockedDependency struct {
	Path     string
	Version  string
	Checksum string
	Source   string // "path" (default) or "registry"
	Registry string // registry package name when Source == "registry"
	// Requires lists the full keys of this dependency's direct children
	// (e.g. "a/child"); nested entries live under slash-qualified keys.
	Requires []string
}

type LockFile struct {
	Version      int
	Dependencies map[string]LockedDependency
	// Signature is an Ed25519 signature (base64) over the deterministic lock
	// body rendered without the signature/signer lines. Signer is the hex
	// public key that produced it.
	Signature string
	Signer    string
}

type semver struct {
	major int
	minor int
	patch int
	pre   string
}

func parseSemver(raw string) (semver, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "v")
	if s == "" {
		return semver{}, fmt.Errorf("empty version")
	}
	core := s
	pre := ""
	if i := strings.IndexByte(s, '-'); i >= 0 {
		core, pre = s[:i], s[i+1:]
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return semver{}, fmt.Errorf("version %q must be MAJOR.MINOR.PATCH", raw)
	}
	nums := [3]int{}
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return semver{}, fmt.Errorf("invalid version %q", raw)
		}
		nums[i] = n
	}
	return semver{major: nums[0], minor: nums[1], patch: nums[2], pre: pre}, nil
}

func compareSemver(a, b semver) int {
	if a.major != b.major {
		if a.major < b.major {
			return -1
		}
		return 1
	}
	if a.minor != b.minor {
		if a.minor < b.minor {
			return -1
		}
		return 1
	}
	if a.patch != b.patch {
		if a.patch < b.patch {
			return -1
		}
		return 1
	}
	// Pre-release versions sort before the plain release. Beyond that the
	// lock only needs deterministic range checks, not full SemVer precedence.
	if a.pre == b.pre {
		return 0
	}
	if a.pre == "" {
		return 1
	}
	if b.pre == "" {
		return -1
	}
	if a.pre < b.pre {
		return -1
	}
	return 1
}

// semverSatisfies supports exact versions, ^, ~, simple comparators, and
// multiple space/comma separated constraints (AND semantics).
func semverSatisfies(version, constraint string) bool {
	constraint = strings.TrimSpace(constraint)
	if constraint == "" || constraint == "*" {
		return true
	}
	v, err := parseSemver(version)
	if err != nil {
		return false
	}
	tokens := strings.Fields(strings.ReplaceAll(constraint, ",", " "))
	for _, token := range tokens {
		if !semverTokenSatisfies(v, token) {
			return false
		}
	}
	return true
}

func semverTokenSatisfies(v semver, token string) bool {
	switch {
	case strings.HasPrefix(token, ">="):
		want, err := parseSemver(strings.TrimPrefix(token, ">="))
		return err == nil && compareSemver(v, want) >= 0
	case strings.HasPrefix(token, "<="):
		want, err := parseSemver(strings.TrimPrefix(token, "<="))
		return err == nil && compareSemver(v, want) <= 0
	case strings.HasPrefix(token, ">"):
		want, err := parseSemver(strings.TrimPrefix(token, ">"))
		return err == nil && compareSemver(v, want) > 0
	case strings.HasPrefix(token, "<"):
		want, err := parseSemver(strings.TrimPrefix(token, "<"))
		return err == nil && compareSemver(v, want) < 0
	case strings.HasPrefix(token, "="):
		want, err := parseSemver(strings.TrimPrefix(token, "="))
		return err == nil && compareSemver(v, want) == 0
	case strings.HasPrefix(token, "^"):
		base, err := parseSemver(strings.TrimPrefix(token, "^"))
		if err != nil || compareSemver(v, base) < 0 {
			return false
		}
		upper := semver{major: base.major + 1}
		if base.major == 0 {
			upper = semver{major: 0, minor: base.minor + 1}
			if base.minor == 0 {
				upper = semver{major: 0, minor: 0, patch: base.patch + 1}
			}
		}
		return compareSemver(v, upper) < 0
	case strings.HasPrefix(token, "~"):
		base, err := parseSemver(strings.TrimPrefix(token, "~"))
		if err != nil || compareSemver(v, base) < 0 {
			return false
		}
		upper := semver{major: base.major, minor: base.minor + 1}
		return compareSemver(v, upper) < 0
	default:
		want, err := parseSemver(token)
		return err == nil && compareSemver(v, want) == 0
	}
}

// dependencyChecksum hashes the source identity of a local dependency. Build
// output and VCS metadata are excluded so a compile does not invalidate a lock.
func dependencyChecksum(dir string) (string, error) {
	var paths []string
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", "build", "dist", "output":
				return filepath.SkipDir
			}
			return nil
		}
		name := entry.Name()
		if name == "ahoy.toml" || strings.HasSuffix(name, ".ahoy") {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, path := range paths {
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return "", err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", filepath.ToSlash(rel), len(content))
		h.Write(content)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func splitDependencySpec(spec string) (string, string) {
	parts := strings.SplitN(spec, "@", 2)
	if len(parts) == 1 {
		return parts[0], ""
	}
	return parts[0], parts[1]
}

func resolveLock(dir string, m *PackageManifest) (*LockFile, error) {
	lock := &LockFile{Version: lockFileVersion, Dependencies: map[string]LockedDependency{}}
	if m == nil {
		return lock, nil
	}
	cfg := configureRegistry(dir, m)

	// Several logical names may target the same registry package. Collect all
	// their constraints first so one incompatible pair is a single clear
	// conflict instead of two independently "valid" copies.
	registryNames := map[string]string{}
	constraints := map[string][]string{}
	for name, spec := range m.Dependencies {
		if !strings.HasPrefix(spec, registrySpecPrefix) {
			continue
		}
		pkg, constraint := splitDependencySpec(strings.TrimPrefix(spec, registrySpecPrefix))
		if !validRegistryName(pkg) {
			return nil, fmt.Errorf("dependency %q has invalid registry package name %q", name, pkg)
		}
		registryNames[name] = pkg
		constraints[pkg] = append(constraints[pkg], constraint)
	}
	registryVersions := map[string]string{}
	for pkg, cs := range constraints {
		v, err := resolveRegistryGroup(cfg, pkg, cs)
		if err != nil {
			return nil, err
		}
		registryVersions[pkg] = v
	}

	names := make([]string, 0, len(m.Dependencies))
	for name := range m.Dependencies {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if pkg, ok := registryNames[name]; ok {
			version := registryVersions[pkg]
			packageDir, err := registryPackageDir(cfg, pkg, version)
			if err != nil {
				return nil, fmt.Errorf("dependency %q: %w", name, err)
			}
			depManifest, err := LoadManifest(packageDir)
			if err != nil {
				return nil, fmt.Errorf("dependency %q registry manifest: %w", name, err)
			}
			if depManifest == nil || depManifest.Version != version {
				return nil, fmt.Errorf("dependency %q: registry %s version %s declares %q",
					name, pkg, version, depManifest.Version)
			}
			checksum, err := dependencyChecksum(packageDir)
			if err != nil {
				return nil, fmt.Errorf("dependency %q checksum: %w", name, err)
			}
			lock.Dependencies[name] = LockedDependency{
				Source:   "registry",
				Registry: pkg,
				Version:  version,
				Checksum: checksum,
			}
			continue
		}
		path, constraint := splitDependencySpec(m.Dependencies[name])
		resolved := path
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(dir, path)
		}
		depManifest, err := LoadManifest(resolved)
		if err != nil {
			return nil, fmt.Errorf("dependency %q manifest: %w", name, err)
		}
		if depManifest == nil {
			return nil, fmt.Errorf("dependency %q has no ahoy.toml at %s", name, resolved)
		}
		if constraint != "" && !semverSatisfies(depManifest.Version, constraint) {
			return nil, fmt.Errorf("dependency %q version %s does not satisfy %s", name, depManifest.Version, constraint)
		}
		checksum, err := dependencyChecksum(resolved)
		if err != nil {
			return nil, fmt.Errorf("dependency %q checksum: %w", name, err)
		}
		lock.Dependencies[name] = LockedDependency{
			Source:   "path",
			Path:     path,
			Version:  depManifest.Version,
			Checksum: checksum,
		}
	}
	if err := expandTransitiveLock(dir, cfg, lock); err != nil {
		return nil, err
	}
	return lock, nil
}

func writeLock(path string, lock *LockFile) error {
	return os.WriteFile(path, []byte(renderLockBody(lock, true)), 0644)
}

// renderLockBody produces the deterministic TOML body. Signature/signer lines
// are omitted for signing/verification payloads (includeSignature=false), so
// the signature covers the dependency graph exactly.
func renderLockBody(lock *LockFile, includeSignature bool) string {
	names := make([]string, 0, len(lock.Dependencies))
	for name := range lock.Dependencies {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	fmt.Fprintf(&b, "# Generated by ahoy -lock. Do not edit by hand.\n")
	fmt.Fprintf(&b, "[lock]\nversion = %d\n", lock.Version)
	if includeSignature && lock.Signature != "" {
		fmt.Fprintf(&b, "signer = %q\n", lock.Signer)
		fmt.Fprintf(&b, "signature = %q\n", lock.Signature)
	}
	for _, name := range names {
		dep := lock.Dependencies[name]
		fmt.Fprintf(&b, "\n[dependencies.%s]\n", name)
		if dep.Source == "registry" {
			fmt.Fprintf(&b, "source = \"registry\"\n")
			fmt.Fprintf(&b, "registry = %q\n", dep.Registry)
		} else {
			fmt.Fprintf(&b, "source = \"path\"\n")
			fmt.Fprintf(&b, "path = %q\n", dep.Path)
		}
		fmt.Fprintf(&b, "version = %q\n", dep.Version)
		fmt.Fprintf(&b, "checksum = %q\n", dep.Checksum)
		if len(dep.Requires) > 0 {
			req := append([]string(nil), dep.Requires...)
			sort.Strings(req)
			fmt.Fprintf(&b, "requires = %q\n", strings.Join(req, ","))
		}
	}
	return b.String()
}

func loadLock(path string) (*LockFile, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	lock := &LockFile{Version: -1, Dependencies: map[string]LockedDependency{}}
	current := ""
	currentName := ""
	for lineNo, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section := strings.TrimSpace(line[1 : len(line)-1])
			if section == "lock" {
				current = "lock"
				currentName = ""
			} else if strings.HasPrefix(section, "dependencies.") {
				current = "dependency"
				currentName = strings.TrimPrefix(section, "dependencies.")
			} else {
				return nil, fmt.Errorf("%s:%d: unknown section %q", path, lineNo+1, section)
			}
			continue
		}
		key, value, ok := splitManifestAssignment(line)
		if !ok {
			return nil, fmt.Errorf("%s:%d: expected key = value", path, lineNo+1)
		}
		if current == "lock" {
			switch key {
			case "version":
				lock.Version, err = strconv.Atoi(value)
				if err != nil {
					return nil, fmt.Errorf("%s:%d: invalid lock version %q", path, lineNo+1, value)
				}
			case "signature":
				lock.Signature = value
			case "signer":
				lock.Signer = value
			default:
				return nil, fmt.Errorf("%s:%d: unknown lock key %q", path, lineNo+1, key)
			}
			continue
		}
		if current == "dependency" && currentName != "" {
			dep := lock.Dependencies[currentName]
			switch key {
			case "path":
				dep.Path = value
			case "version":
				dep.Version = value
			case "checksum":
				dep.Checksum = value
			case "source":
				dep.Source = value
			case "registry":
				dep.Registry = value
			case "requires":
				dep.Requires = nil
				for _, part := range strings.Split(value, ",") {
					if part = strings.TrimSpace(part); part != "" {
						dep.Requires = append(dep.Requires, part)
					}
				}
			default:
				return nil, fmt.Errorf("%s:%d: unknown dependency key %q", path, lineNo+1, key)
			}
			lock.Dependencies[currentName] = dep
			continue
		}
		return nil, fmt.Errorf("%s:%d: key %q outside a section", path, lineNo+1, key)
	}
	for name, dep := range lock.Dependencies {
		if dep.Source == "" {
			dep.Source = "path" // locks written before registry support
			lock.Dependencies[name] = dep
		}
	}
	if lock.Version != lockFileVersion {
		return nil, fmt.Errorf("%s: unsupported lock version %d", path, lock.Version)
	}
	return lock, nil
}

func validateLock(dir string, m *PackageManifest, lock *LockFile) error {
	if m == nil || len(m.Dependencies) == 0 {
		if lock != nil {
			if err := verifyLockSignature(lock, dir, m); err != nil {
				return err
			}
		}
		return nil
	}
	lockPath := filepath.Join(dir, "ahoy.lock")
	if lock == nil {
		return fmt.Errorf("%s missing: run ahoy -f ... -lock", lockPath)
	}
	if lock.Version != lockFileVersion {
		return fmt.Errorf("%s: unsupported lock version %d", lockPath, lock.Version)
	}
	direct := map[string]bool{}
	for name := range m.Dependencies {
		direct[name] = true
		if _, ok := lock.Dependencies[name]; !ok {
			return fmt.Errorf("%s missing dependency %q: run ahoy -f ... -lock", lockPath, name)
		}
	}
	for name := range lock.Dependencies {
		if strings.Contains(name, "/") {
			continue // transitive entry: checked through the Requires graph below
		}
		if !direct[name] {
			return fmt.Errorf("%s has stale dependency %q: run ahoy -f ... -lock", lockPath, name)
		}
	}
	names := make([]string, 0, len(m.Dependencies))
	for name := range m.Dependencies {
		names = append(names, name)
	}
	sort.Strings(names)

	cfg := configureRegistry(dir, m)
	registryGroups := map[string][]string{}
	for _, name := range names {
		spec := m.Dependencies[name]
		if strings.HasPrefix(spec, registrySpecPrefix) {
			pkg, constraint := splitDependencySpec(strings.TrimPrefix(spec, registrySpecPrefix))
			registryGroups[pkg] = append(registryGroups[pkg], constraint)
		}
	}

	for _, name := range names {
		spec := m.Dependencies[name]
		entry := lock.Dependencies[name]
		if strings.HasPrefix(spec, registrySpecPrefix) {
			if entry.Source != "registry" {
				return fmt.Errorf("%s: dependency %q should be registry-backed", lockPath, name)
			}
			pkg, _ := splitDependencySpec(strings.TrimPrefix(spec, registrySpecPrefix))
			if entry.Registry != pkg {
				return fmt.Errorf("%s: dependency %q registry %q does not match manifest %q", lockPath, name, entry.Registry, pkg)
			}
			for _, constraint := range registryGroups[pkg] {
				if constraint != "" && !semverSatisfies(entry.Version, constraint) {
					return fmt.Errorf("%s: dependency %q registry %s version %s no longer satisfies %s",
						lockPath, name, pkg, entry.Version, constraint)
				}
			}
			packageDir, err := registryPackageDir(cfg, pkg, entry.Version)
			if err != nil {
				return fmt.Errorf("%s: dependency %q: %w", lockPath, name, err)
			}
			checksum, err := dependencyChecksum(packageDir)
			if err != nil {
				return fmt.Errorf("%s: dependency %q checksum: %w", lockPath, name, err)
			}
			if checksum != entry.Checksum {
				return fmt.Errorf("%s stale: registry dependency %q content changed; run ahoy -f ... -lock", lockPath, name)
			}
			continue
		}
		specPath, constraint := splitDependencySpec(spec)
		if entry.Path != specPath {
			return fmt.Errorf("%s: dependency %q path %q does not match manifest %q", lockPath, name, entry.Path, specPath)
		}
		if constraint != "" && !semverSatisfies(entry.Version, constraint) {
			return fmt.Errorf("%s: dependency %q version %s does not satisfy %s", lockPath, name, entry.Version, constraint)
		}
		resolved := entry.Path
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(dir, resolved)
		}
		checksum, err := dependencyChecksum(resolved)
		if err != nil {
			return fmt.Errorf("%s: dependency %q checksum: %w", lockPath, name, err)
		}
		if checksum != entry.Checksum {
			return fmt.Errorf("%s stale: dependency %q content changed; run ahoy -f ... -lock", lockPath, name)
		}
	}

	// Validate the transitive graph: every Requires edge resolves, every
	// nested entry has a parent that references it, and all checksums hold.
	keys := make([]string, 0, len(lock.Dependencies))
	for key := range lock.Dependencies {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		entry := lock.Dependencies[key]
		for _, child := range entry.Requires {
			if _, ok := lock.Dependencies[child]; !ok {
				return fmt.Errorf("%s: dependency %q requires missing lock entry %q: run ahoy -f ... -lock", lockPath, key, child)
			}
			if !strings.HasPrefix(child, key+"/") {
				return fmt.Errorf("%s: dependency %q has invalid child key %q", lockPath, key, child)
			}
		}
		if !strings.Contains(key, "/") {
			continue
		}
		parent := key[:strings.LastIndex(key, "/")]
		parentEntry, ok := lock.Dependencies[parent]
		if !ok {
			return fmt.Errorf("%s: stale dependency %q has no parent entry", lockPath, key)
		}
		linked := false
		for _, c := range parentEntry.Requires {
			if c == key {
				linked = true
				break
			}
		}
		if !linked {
			return fmt.Errorf("%s: stale dependency %q is not required by %q: run ahoy -f ... -lock", lockPath, key, parent)
		}
		var depDir string
		var err error
		if entry.Source == "registry" {
			depDir, err = registryPackageDir(cfg, entry.Registry, entry.Version)
			if err != nil {
				return fmt.Errorf("%s: dependency %q: %w", lockPath, key, err)
			}
		} else {
			depDir = entry.Path
			if !filepath.IsAbs(depDir) {
				depDir = filepath.Join(dir, depDir)
			}
		}
		checksum, err := dependencyChecksum(depDir)
		if err != nil {
			return fmt.Errorf("%s: dependency %q checksum: %w", lockPath, key, err)
		}
		if checksum != entry.Checksum {
			return fmt.Errorf("%s stale: dependency %q content changed; run ahoy -f ... -lock", lockPath, key)
		}
	}
	return verifyLockSignature(lock, dir, m)
}
