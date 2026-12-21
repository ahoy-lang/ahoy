package main

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// expandTransitiveLock walks every direct dependency's ahoy.toml and records
// its dependencies under slash-qualified keys ("parent/child"). Path entries
// are stored relative to the project root so the lock remains relocatable.
// Cycles and diamonds terminate because a directory is expanded once; the
// graph edges are still recorded via Requires.
func expandTransitiveLock(rootDir string, cfg RegistryConfig, lock *LockFile) error {
	type pending struct {
		key string
		dir string
	}
	var queue []pending
	direct := make([]string, 0, len(lock.Dependencies))
	for key := range lock.Dependencies {
		if !strings.Contains(key, "/") {
			direct = append(direct, key)
		}
	}
	sort.Strings(direct)
	for _, key := range direct {
		dep := lock.Dependencies[key]
		dir, err := lockedDependencyDir(rootDir, cfg, dep)
		if err != nil {
			return fmt.Errorf("dependency %q: %w", key, err)
		}
		queue = append(queue, pending{key: key, dir: dir})
	}
	visited := map[string]bool{}
	for len(queue) > 0 {
		item := queue[0]
		queue = queue[1:]
		abs, _ := filepath.Abs(item.dir)
		if visited[abs] {
			continue
		}
		visited[abs] = true
		depManifest, err := LoadManifest(item.dir)
		if err != nil {
			return fmt.Errorf("dependency %q manifest: %w", item.key, err)
		}
		if depManifest == nil || len(depManifest.Dependencies) == 0 {
			continue
		}
		childNames := make([]string, 0, len(depManifest.Dependencies))
		for name := range depManifest.Dependencies {
			childNames = append(childNames, name)
		}
		sort.Strings(childNames)
		parent := lock.Dependencies[item.key]
		parent.Requires = nil
		for _, childName := range childNames {
			spec := depManifest.Dependencies[childName]
			childKey := item.key + "/" + childName
			entry, err := resolveLockedDependency(rootDir, item.dir, cfg, spec)
			if err != nil {
				return fmt.Errorf("dependency %q (via %q): %w", childKey, item.key, err)
			}
			if existing, exists := lock.Dependencies[childKey]; exists {
				if existing.Checksum != entry.Checksum || existing.Version != entry.Version {
					return fmt.Errorf("dependency %q: conflicting transitive resolution", childKey)
				}
			} else {
				lock.Dependencies[childKey] = entry
				childDir, err := lockedDependencyDir(rootDir, cfg, entry)
				if err != nil {
					return fmt.Errorf("dependency %q: %w", childKey, err)
				}
				queue = append(queue, pending{key: childKey, dir: childDir})
			}
			parent.Requires = append(parent.Requires, childKey)
		}
		if len(parent.Requires) > 0 {
			sort.Strings(parent.Requires)
			lock.Dependencies[item.key] = parent
		}
	}
	return nil
}

func lockedDependencyDir(rootDir string, cfg RegistryConfig, dep LockedDependency) (string, error) {
	if dep.Source == "registry" {
		return registryPackageDir(cfg, dep.Registry, dep.Version)
	}
	dir := dep.Path
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(rootDir, dir)
	}
	return dir, nil
}

// resolveLockedDependency resolves one dependency spec relative to the
// directory of the manifest that declared it.
func resolveLockedDependency(rootDir, manifestDir string, cfg RegistryConfig, spec string) (LockedDependency, error) {
	if strings.HasPrefix(spec, registrySpecPrefix) {
		pkg, constraint := splitDependencySpec(strings.TrimPrefix(spec, registrySpecPrefix))
		if !validRegistryName(pkg) {
			return LockedDependency{}, fmt.Errorf("invalid registry package name %q", pkg)
		}
		version, err := resolveRegistryGroup(cfg, pkg, []string{constraint})
		if err != nil {
			return LockedDependency{}, err
		}
		dir, err := registryPackageDir(cfg, pkg, version)
		if err != nil {
			return LockedDependency{}, err
		}
		manifest, err := LoadManifest(dir)
		if err != nil {
			return LockedDependency{}, err
		}
		if manifest == nil || manifest.Version != version {
			return LockedDependency{}, fmt.Errorf("registry %s version %s declares %q", pkg, version, manifestVersion(manifest))
		}
		checksum, err := dependencyChecksum(dir)
		if err != nil {
			return LockedDependency{}, err
		}
		return LockedDependency{
			Source: "registry", Registry: pkg, Version: version, Checksum: checksum,
		}, nil
	}
	path, constraint := splitDependencySpec(spec)
	resolved := path
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(manifestDir, resolved)
	}
	depManifest, err := LoadManifest(resolved)
	if err != nil {
		return LockedDependency{}, fmt.Errorf("manifest: %w", err)
	}
	if depManifest == nil {
		return LockedDependency{}, fmt.Errorf("no ahoy.toml at %s", resolved)
	}
	if constraint != "" && !semverSatisfies(depManifest.Version, constraint) {
		return LockedDependency{}, fmt.Errorf("version %s does not satisfy %s", depManifest.Version, constraint)
	}
	checksum, err := dependencyChecksum(resolved)
	if err != nil {
		return LockedDependency{}, fmt.Errorf("checksum: %w", err)
	}
	rel, err := filepath.Rel(rootDir, resolved)
	if err != nil {
		rel = resolved
	}
	return LockedDependency{
		Source: "path", Path: filepath.ToSlash(rel), Version: depManifest.Version, Checksum: checksum,
	}, nil
}

func manifestVersion(m *PackageManifest) string {
	if m == nil {
		return ""
	}
	return m.Version
}
