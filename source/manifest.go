package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// PackageManifest is the small, dependency-free manifest understood by the
// compiler. It is intentionally a subset of TOML: sections, quoted strings,
// and string arrays. No network resolution is performed here; dependencies are
// local paths that must exist at build time.
type PackageManifest struct {
	Path          string
	Name          string
	Version       string
	Edition       string
	Sources       []string
	Dependencies  map[string]string // logical name -> "path[@constraint]" or "registry:pkg[@constraint]"
	RegistryRoot  string
	RegistryURL   string
	RegistryCache string
	// PublicKey is an optional Ed25519 public key (PEM path or raw base64/hex)
	// that signed ahoy.lock files must verify against.
	PublicKey string
}

// currentEdition is set from -edition in main(). Package manifests can pin an
// edition so a dependency tree cannot silently drift to newer language rules.
var currentEdition = "2026-11"

func LoadManifest(dir string) (*PackageManifest, error) {
	path := filepath.Join(dir, "ahoy.toml")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	m := &PackageManifest{Path: path, Dependencies: map[string]string{}}
	section := ""
	for lineNo, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "?") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		key, value, ok := splitManifestAssignment(line)
		if !ok {
			return nil, fmt.Errorf("%s:%d: expected key = value", path, lineNo+1)
		}
		switch section {
		case "package":
			switch key {
			case "name":
				m.Name = value
			case "version":
				m.Version = value
			case "edition":
				m.Edition = value
			case "sources":
				m.Sources = parseManifestStringArray(value)
			case "public_key":
				m.PublicKey = value
			default:
				return nil, fmt.Errorf("%s:%d: unknown package key %q", path, lineNo+1, key)
			}
		case "dependencies":
			m.Dependencies[key] = value
		case "registry":
			switch key {
			case "root":
				m.RegistryRoot = value
			case "url":
				m.RegistryURL = value
			case "cache":
				m.RegistryCache = value
			default:
				return nil, fmt.Errorf("%s:%d: unknown registry key %q", path, lineNo+1, key)
			}
		default:
			return nil, fmt.Errorf("%s:%d: key %q outside a section", path, lineNo+1, key)
		}
	}
	if m.Name == "" && m.Version == "" && m.Edition == "" && len(m.Sources) == 0 && len(m.Dependencies) == 0 {
		return nil, fmt.Errorf("%s: manifest is empty", path)
	}
	return m, nil
}

func splitManifestAssignment(line string) (string, string, bool) {
	eq := strings.IndexByte(line, '=')
	if eq < 0 {
		return "", "", false
	}
	key := strings.TrimSpace(line[:eq])
	value := strings.Trim(strings.TrimSpace(line[eq+1:]), `"`)
	if key == "" {
		return "", "", false
	}
	return key, value, true
}

func parseManifestStringArray(value string) []string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
		value = strings.TrimSpace(value[1 : len(value)-1])
	}
	if value == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		item := strings.Trim(strings.TrimSpace(part), `"`)
		if item != "" {
			out = append(out, item)
		}
	}
	return out
}

// Validate checks manifest constraints against the directory and current
// edition. It returns a clear error rather than letting a bad manifest produce
// a partially loaded package.
func (m *PackageManifest) Validate(dir, programName string) error {
	if m == nil {
		return nil
	}
	if m.Edition != "" && m.Edition != currentEdition && m.Edition != "legacy" {
		return fmt.Errorf("%s: edition %q does not match compiler edition %q (use -edition %s or -edition legacy)",
			m.Path, m.Edition, currentEdition, m.Edition)
	}
	if m.Name != "" && programName != "" && m.Name != programName {
		return fmt.Errorf("%s: package name %q does not match program %q", m.Path, m.Name, programName)
	}
	deps := make([]string, 0, len(m.Dependencies))
	for name := range m.Dependencies {
		deps = append(deps, name)
	}
	sort.Strings(deps)
	for _, name := range deps {
		spec := m.Dependencies[name]
		parts := strings.SplitN(spec, "@", 2)
		path := parts[0]
		// Registry packages are resolved and verified by the lockfile; their
		// names are not filesystem paths in the project directory.
		if strings.HasPrefix(path, registrySpecPrefix) {
			continue
		}
		wantVersion := ""
		if len(parts) == 2 {
			wantVersion = parts[1]
		}
		resolved := path
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(dir, resolved)
		}
		if info, err := os.Stat(resolved); err != nil || !info.IsDir() {
			return fmt.Errorf("%s: dependency %q (%s) not found at %s", m.Path, name, spec, resolved)
		}
		if wantVersion == "" {
			continue
		}
		depManifest, err := LoadManifest(resolved)
		if err != nil {
			return fmt.Errorf("%s: dependency %q manifest: %w", m.Path, name, err)
		}
		if depManifest == nil {
			return fmt.Errorf("%s: dependency %q pins version %s but has no ahoy.toml", m.Path, name, wantVersion)
		}
		if !semverSatisfies(depManifest.Version, wantVersion) {
			return fmt.Errorf("%s: dependency %q version %s does not satisfy %s (%s declares %q)",
				m.Path, name, depManifest.Version, wantVersion, depManifest.Path, depManifest.Version)
		}
	}
	for _, src := range m.Sources {
		resolved := src
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(dir, resolved)
		}
		if _, err := os.Stat(resolved); err != nil {
			return fmt.Errorf("%s: source %q not found", m.Path, src)
		}
	}
	return nil
}
