package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
)

// Object-file cache.
//
// When a C compiler that supports -c is selected (-release / -debug-info),
// each generated translation unit is compiled to an object stored under a key
// covering its content, compile flags, -D defines, compiler identity and
// backend. An incremental rebuild recompiles only changed units and links the
// cached objects. TCC's debug path keeps its existing single-pass unity build.
const objectCacheVersion = "1"

type objectCacheReport struct {
	Reused   []string
	Compiled []string
}

func objectCacheBaseDir(program, backend string) string {
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "ahoy", "build", "objects", program, backend)
}

func objectCacheDir(program, backend, key string) string {
	return filepath.Join(objectCacheBaseDir(program, backend), key)
}

// pruneObjectCache bounds the per-program/backend object cache. Each build's
// current TUs are protected (keepKeys); beyond them one previous build's worth
// of objects is retained (so a quick revert still hits) and older entries are
// removed. Without this every source edit left another unit.o behind forever.
func pruneObjectCache(program, backend string, keepKeys []string) {
	base := objectCacheBaseDir(program, backend)
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	keep := make(map[string]bool, len(keepKeys))
	for _, k := range keepKeys {
		keep[k] = true
	}
	type objectEntry struct {
		name    string
		modTime int64
	}
	var old []objectEntry
	for _, entry := range entries {
		if !entry.IsDir() || keep[entry.Name()] {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		old = append(old, objectEntry{name: entry.Name(), modTime: info.ModTime().UnixNano()})
	}
	keepOther := len(keepKeys)
	if keepOther < 8 {
		keepOther = 8
	}
	if len(old) <= keepOther {
		return
	}
	sort.Slice(old, func(i, j int) bool { return old[i].modTime < old[j].modTime })
	for i := 0; i < len(old)-keepOther; i++ {
		_ = os.RemoveAll(filepath.Join(base, old[i].name))
	}
}

func objectCacheKey(program, backend, compiler string, flags, defines []string, content string) string {
	var b strings.Builder
	b.WriteString("obj-v" + objectCacheVersion)
	b.WriteString("\x00program:" + program)
	b.WriteString("\x00backend:" + backend)
	b.WriteString("\x00compiler:" + filepath.Base(compiler))
	b.WriteString("\x00content:" + computeChecksum(content))
	b.WriteString("\x00flags:" + strings.Join(flags, " "))
	defs := append([]string(nil), defines...)
	sortStrings(defs)
	b.WriteString("\x00defines:" + strings.Join(defs, ","))
	appendCompilerIdentity(&b)
	return computeChecksum(b.String())
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

// compileObjectsIncrementally compiles cSources to cached objects and links
// them into executable. It returns false when this path is not applicable and
// the caller should keep the original single compile-and-link command.
func compileObjectsIncrementally(compiler string, baseArgs, extraArgs []string, cSources []string, executable, program, backend string, defines []string, enabled bool) (bool, objectCacheReport, error) {
	var report objectCacheReport
	if !enabled || len(cSources) == 0 {
		return false, report, nil
	}
	name := strings.ToLower(filepath.Base(compiler))
	if !strings.Contains(name, "gcc") && !strings.Contains(name, "clang") {
		return false, report, nil
	}

	// Include flags are needed to compile each TU; the remaining extra args
	// (libraries, link paths) are needed only when linking objects.
	compileFlags := append([]string(nil), baseArgs...)
	var linkExtras []string
	for _, arg := range extraArgs {
		if strings.HasPrefix(arg, "-I") {
			compileFlags = append(compileFlags, arg)
		} else {
			linkExtras = append(linkExtras, arg)
		}
	}
	compileFlags = withDefines(compileFlags)
	objects := make([]string, len(cSources))
	usedKeys := make([]string, len(cSources))
	type objJob struct {
		idx    int
		source string
		obj    string
	}
	type objOutcome struct {
		reused   bool
		compiled bool
		err      error
	}
	outcomes := make([]objOutcome, len(cSources))
	jobs := make([]objJob, 0, len(cSources))
	for i, source := range cSources {
		content, err := os.ReadFile(source)
		if err != nil {
			return false, report, err
		}
		key := objectCacheKey(program, backend, compiler, compileFlags, defines, string(content))
		usedKeys[i] = key
		dir := objectCacheDir(program, backend, key)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return false, report, err
		}
		obj := filepath.Join(dir, "unit.o")
		objects[i] = obj
		if _, err := os.Stat(obj); err == nil {
			outcomes[i].reused = true
			continue
		}
		jobs = append(jobs, objJob{idx: i, source: source, obj: obj})
	}
	// Compile missing translation units in parallel (multi-TU debug builds
	// have dozens/hundreds of TUs; sequential gcc -O0 took minutes cold).
	// Results stay ordered by source index so reports and link order are
	// deterministic.
	if len(jobs) > 0 {
		workers := runtime.NumCPU()
		if workers < 1 {
			workers = 1
		}
		if workers > len(jobs) {
			workers = len(jobs)
		}
		jobCh := make(chan objJob)
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for job := range jobCh {
					args := append(append([]string(nil), compileFlags...), "-c", job.source, "-o", job.obj)
					cmd := exec.Command(compiler, args...)
					if out, err := cmd.CombinedOutput(); err != nil {
						outcomes[job.idx].err = fmt.Errorf("compiling %s: %w\n%s", job.source, err, out)
						continue
					}
					outcomes[job.idx].compiled = true
				}
			}()
		}
		for _, job := range jobs {
			jobCh <- job
		}
		close(jobCh)
		wg.Wait()
	}
	for i, source := range cSources {
		if outcomes[i].err != nil {
			return true, report, outcomes[i].err
		}
		if outcomes[i].reused {
			report.Reused = append(report.Reused, filepath.Base(source))
		} else if outcomes[i].compiled {
			report.Compiled = append(report.Compiled, filepath.Base(source))
		}
	}
	linkArgs := append([]string(nil), baseArgs...)
	linkArgs = append(linkArgs, "-o", executable)
	linkArgs = append(linkArgs, objects...)
	linkArgs = append(linkArgs, linkExtras...)
	cmd := exec.Command(compiler, linkArgs...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return true, report, fmt.Errorf("linking: %w\n%s", err, out)
	}
	pruneObjectCache(program, backend, usedKeys)
	return true, report, nil
}
