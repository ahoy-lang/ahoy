package main

import (
	"os"
	"path/filepath"
	"testing"

	"ahoy"
)

// loadEditorSources reads the sibling bell checkout's editor and engine .ahoy
// files, which are what a real `./run.sh editor` build tokenizes. The
// benchmark skips when that checkout is absent.
func loadEditorSources(tb testing.TB) []string {
	tb.Helper()
	var files []string
	for _, dir := range []string{"../../bell/editor", "../../bell/engine"} {
		abs, err := filepath.Abs(dir)
		if err != nil {
			tb.Skip(err)
		}
		if _, err := os.Stat(abs); err != nil {
			tb.Skip("bell checkout not present:", err)
		}
		entries, err := os.ReadDir(abs)
		if err != nil {
			tb.Fatal(err)
		}
		for _, e := range entries {
			if e.IsDir() || filepath.Ext(e.Name()) != ".ahoy" {
				continue
			}
			data, err := os.ReadFile(filepath.Join(abs, e.Name()))
			if err != nil {
				tb.Fatal(err)
			}
			files = append(files, string(data))
		}
	}
	if len(files) == 0 {
		tb.Skip("no .ahoy sources found")
	}
	return files
}

// BenchmarkTokenizeEditor measures tokenization alone on the Bell editor's
// sources (28 package files plus the engine's), the phase SIMD scanning
// targets.
func BenchmarkTokenizeEditor(b *testing.B) {
	files := loadEditorSources(b)
	var total int
	for _, s := range files {
		total += len(s)
	}
	b.SetBytes(int64(total))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, s := range files {
			ahoy.Tokenize(s)
		}
	}
}
