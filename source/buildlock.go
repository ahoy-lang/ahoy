package main

import (
	"os"
	"path/filepath"
	"strings"
)

// buildLockFile is held while generated C sources are written and the C
// compiler links them. Two ahoy processes started in the same directory share
// one output/ (main.c, main.h, main_<slug>.c). Without serialization one
// process can overwrite a translation unit after the other wrote it but before
// gcc reads it, producing spurious undefined-reference errors. The lock is an
// advisory OS lock (flock/LockFileEx), so the kernel drops it if the process
// exits, including through os.Exit on a compile error.
var buildLockFile *os.File

func acquireBuildLock(dir string) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".ahoy-build.lock"), os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return err
	}
	if err := lockBuildFile(f); err != nil {
		f.Close()
		return err
	}
	buildLockFile = f
	return nil
}

// cleanStaleBuildTUs removes generated main_*.c files from a previous
// program built in the same output directory. It runs while the build lock is
// held, so it never deletes a concurrent build's files. Without it output/
// accumulates one TU set per program (the working tree had 217 of them, from
// the editor, arena and several demos).
func cleanStaleBuildTUs(dir string, files map[string]string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "main_") || !strings.HasSuffix(name, ".c") {
			continue
		}
		if _, keep := files[name]; keep {
			continue
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
}

// releaseBuildLock is called after a successful link, before a -r program
// starts: a long-running game must not keep blocking the next build.
func releaseBuildLock() {
	if buildLockFile == nil {
		return
	}
	unlockBuildFile(buildLockFile)
	buildLockFile.Close()
	buildLockFile = nil
}
