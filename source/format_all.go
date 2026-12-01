package main

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"ahoy"
)

// collectFormatFiles returns every .ahoy file that belongs to the program
// rooted at entry. For a file it loads the package (same program name in the
// directory) and follows directory imports such as `import "../../engine"`.
// For a directory it formats every .ahoy file below it.
//
// The formatter is intentionally independent of semantic validity: a file
// that does not parse yet should still be formatable. Load failures fall back
// to the entry file/directory instead of aborting.
func collectFormatFiles(entry string) []string {
	abs, err := filepath.Abs(entry)
	if err != nil {
		abs = entry
	}
	seen := make(map[string]bool)
	var files []string
	add := func(path string) {
		if path == "" || !strings.HasSuffix(path, ".ahoy") {
			return
		}
		if resolved, err := filepath.Abs(path); err == nil {
			path = resolved
		}
		if !seen[path] {
			seen[path] = true
			files = append(files, path)
		}
	}

	info, statErr := os.Stat(abs)
	if statErr == nil && info.IsDir() {
		walkAhoyDir(abs, add)
		sort.Strings(files)
		return files
	}

	add(abs)

	pm := NewPackageManager(filepath.Dir(abs))
	pm.ValidateOnLoad = false
	pkg, pkgErr := pm.LoadPackageFromFile(abs)
	if pkgErr != nil || pkg == nil {
		sort.Strings(files)
		return files
	}
	for _, f := range pkg.Files {
		add(f.Path)
	}

	seenDirs := make(map[string]bool)
	var addImports func(files []PackageFile)
	addImports = func(pkgFiles []PackageFile) {
		for _, f := range pkgFiles {
			if f.AST == nil {
				continue
			}
			for _, child := range f.AST.Children {
				if child.Type != ahoy.NODE_IMPORT_STATEMENT {
					continue
				}
				importPath := child.Value
				if !filepath.IsAbs(importPath) {
					importPath = filepath.Join(filepath.Dir(f.Path), importPath)
				}
				importPath = filepath.Clean(importPath)
				importInfo, err := os.Stat(importPath)
				if err != nil {
					continue
				}
				if importInfo.IsDir() {
					if seenDirs[importPath] {
						continue
					}
					seenDirs[importPath] = true
					walkAhoyDir(importPath, add)
				} else if strings.HasSuffix(importPath, ".ahoy") {
					add(importPath)
				}
			}
		}
	}
	addImports(pkg.Files)
	sort.Strings(files)
	return files
}

// walkAhoyDir adds every .ahoy file below dir, skipping generated/build
// directories that should never be formatted.
func walkAhoyDir(dir string, add func(string)) {
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "repos", "output", "build", ".gen":
				return filepath.SkipDir
			}
			return nil
		}
		add(path)
		return nil
	})
}
