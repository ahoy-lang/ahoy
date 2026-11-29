package typedir

import (
	"path/filepath"
	"strings"
	"testing"
)

type countingEmitterCache struct {
	entries map[string]emitEntry
	hits    int
	stores  int
}

func newCountingEmitterCache() *countingEmitterCache {
	return &countingEmitterCache{entries: map[string]emitEntry{}}
}

func (c *countingEmitterCache) Lookup(key string) (string, int, bool) {
	saved, ok := c.entries[key]
	if ok {
		c.hits++
	}
	return saved.Text, saved.Temps, ok
}

func (c *countingEmitterCache) Store(key, text string, temps int) {
	c.entries[key] = emitEntry{Text: text, Temps: temps}
	c.stores++
}

func (c *countingEmitterCache) Flush() {}

func emitTestSource(t *testing.T, src string, cache EmitterCache) string {
	t.Helper()
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	c, err := EmitC11WithCache(program, cache)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestFunctionEmissionCache verifies that an unchanged function's C is reused
// and that editing one function only re-emits that function.
func TestFunctionEmissionCache(t *testing.T) {
	src := `program incr

@ add |a:int, b:int| int do
    return a + b
$

@ main || do
    x: int = add(2, 3)
    print(x)
$
`
	cache := newCountingEmitterCache()
	cold := emitTestSource(t, src, cache)
	if cache.stores != 2 || cache.hits != 0 {
		t.Fatalf("cold emission: %+v", cache)
	}
	cache.hits, cache.stores = 0, 0
	warm := emitTestSource(t, src, cache)
	if warm != cold {
		t.Fatal("cache hit changed generated C")
	}
	if cache.hits != 2 || cache.stores != 0 {
		t.Fatalf("warm emission did not reuse every function: %+v", cache)
	}

	edited := strings.Replace(src, "return a + b", "return a + b + 1", 1)
	cache.hits, cache.stores = 0, 0
	got := emitTestSource(t, edited, cache)
	if got == cold {
		t.Fatal("edited function still produced byte-identical C")
	}
	// The edited function is always re-emitted. If its temp count changed,
	// following functions are re-emitted too so their names stay byte-identical
	// to an uncached build.
	if cache.stores < 1 {
		t.Fatalf("edited function was not re-emitted: %+v", cache)
	}
	uncached := emitTestSource(t, edited, nil)
	if got != uncached {
		t.Fatal("cached emission diverged from uncached emission after an edit")
	}
}

func TestDiskEmitterCacheRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fncache")
	cache := NewDiskEmitterCache(dir)
	if _, _, ok := cache.Lookup("missing"); ok {
		t.Fatal("unexpected hit for empty cache")
	}
	key := "group|abc"
	cache.Store(key, "int f(void) { return 1; }", 3)
	cache.Flush()
	// A fresh cache instance must load the persisted group from disk.
	cache = NewDiskEmitterCache(dir)
	if text, temps, ok := cache.Lookup(key); !ok || text != "int f(void) { return 1; }" || temps != 3 {
		t.Fatalf("disk round trip failed: %q %d %v", text, temps, ok)
	}
}

// A cached function's C must not be replayed at a different program-wide
// temporary-counter position. Doing so changes only generated names, but it
// breaks byte-for-byte parity between cached and uncached builds.
func TestFunctionEmissionCacheTracksTempCounter(t *testing.T) {
	src := `program temps

@ id |x:int| int do
    return x
$

@ first || do
    a: int = id(1)
    b: int = id(2)
    print(a)
    print(b)
$

@ second || do
    c: int = id(5)
    print(c)
$

@ main || do
    first()
    second()
$
`
	cache := newCountingEmitterCache()
	cold := emitTestSource(t, src, cache)
	if cache.stores != 4 {
		t.Fatalf("cold emission stored %d entries, want 4", cache.stores)
	}
	cache.hits, cache.stores = 0, 0
	if got := emitTestSource(t, src, cache); got != cold {
		t.Fatal("warm emission changed generated C")
	}
	if cache.stores != 0 || cache.hits != 4 {
		t.Fatalf("warm emission: hits=%d stores=%d", cache.hits, cache.stores)
	}
	// Adding a call adds a generator temp to the first function. The following
	// functions must be re-emitted at their new counter positions instead of
	// replaying C that contains stale __ahoy_tN names.
	edited := strings.Replace(src, "b: int = id(2)", "b: int = id(2) + id(3)", 1)
	cache.hits, cache.stores = 0, 0
	got := emitTestSource(t, edited, cache)
	uncached := emitTestSource(t, edited, nil)
	if got != uncached {
		t.Fatal("cached emission diverged from uncached emission after temp-count change")
	}
	if cache.stores < 2 {
		t.Fatalf("temp-count change did not force re-emission of following functions: hits=%d stores=%d", cache.hits, cache.stores)
	}
}
