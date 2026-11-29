package typedir

import (
	"path/filepath"
	"strings"
	"testing"
)

type countingEmitterCache struct {
	entries map[string]string
	hits    int
	stores  int
}

func newCountingEmitterCache() *countingEmitterCache {
	return &countingEmitterCache{entries: map[string]string{}}
}

func (c *countingEmitterCache) Lookup(key string) (string, bool) {
	text, ok := c.entries[key]
	if ok {
		c.hits++
	}
	return text, ok
}

func (c *countingEmitterCache) Store(key, text string) {
	c.entries[key] = text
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
	if cache.hits != 1 || cache.stores != 1 {
		t.Fatalf("one-function edit should re-emit one function: %+v", cache)
	}
}

func TestDiskEmitterCacheRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fncache")
	cache := NewDiskEmitterCache(dir)
	if _, ok := cache.Lookup("missing"); ok {
		t.Fatal("unexpected hit for empty cache")
	}
	key := "group|abc"
	cache.Store(key, "int f(void) { return 1; }")
	cache.Flush()
	// A fresh cache instance must load the persisted group from disk.
	cache = NewDiskEmitterCache(dir)
	if text, ok := cache.Lookup(key); !ok || text != "int f(void) { return 1; }" {
		t.Fatalf("disk round trip failed: %q %v", text, ok)
	}
}
