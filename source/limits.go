package main

import "time"

// Compiler-side limits and intervals. Named here so the heap watchdog,
// reload debounce and header peek cannot drift apart across files.
const (
	// bytesPerMiB keeps heap math (and the default maxmem) in one unit.
	bytesPerMiB = 1024 * 1024

	// defaultMaxCompilerHeapMB is the -maxmem default: 2 GiB.
	defaultMaxCompilerHeapMB = 2048

	// heapWatchInterval is how often watchHeapMB samples the Go heap.
	heapWatchInterval = 200 * time.Millisecond

	// heapWatchConsecutiveSamples is the number of over-limit samples
	// required before the watchdog fires (one spike is not a leak).
	heapWatchConsecutiveSamples = 2

	// hostStartupDelay gives a freshly spawned hot-reload host time to map
	// its window before the watcher starts rebuilding on saves.
	hostStartupDelay = 500 * time.Millisecond

	// Reload debounce windows: cold reload reacts to plain .ahoy saves,
	// hot reload also sees asset/shader writes and needs a longer tail to
	// absorb editor temp-file rename sequences.
	coldReloadDebounce = 10 * time.Millisecond
	hotReloadDebounce  = 120 * time.Millisecond

	// programHeaderPeekBytes is how much of a candidate file is read just
	// to find its `program NAME` header.
	programHeaderPeekBytes = 4096

	// outputBuilderInitialSize preallocates the generated-C builder; larger
	// programs grow it, this just avoids the first few copies.
	outputBuilderInitialSize = 256 * 1024
)
