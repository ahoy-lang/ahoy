package main

import "testing"

func TestObjectCacheKeyInputs(t *testing.T) {
	base := objectCacheKey("prog", "legacy", "/usr/bin/gcc", []string{"-O0"}, nil, "int f(void){}")
	for name, other := range map[string]string{
		"content": objectCacheKey("prog", "legacy", "/usr/bin/gcc", []string{"-O0"}, nil, "int f(void){return 1;}"),
		"flags":   objectCacheKey("prog", "legacy", "/usr/bin/gcc", []string{"-O3"}, nil, "int f(void){}"),
		"defines": objectCacheKey("prog", "legacy", "/usr/bin/gcc", []string{"-O0"}, []string{"DEMO_SHOT"}, "int f(void){}"),
		"backend": objectCacheKey("prog", "typed-ir", "/usr/bin/gcc", []string{"-O0"}, nil, "int f(void){}"),
		"program": objectCacheKey("other", "legacy", "/usr/bin/gcc", []string{"-O0"}, nil, "int f(void){}"),
	} {
		if other == base {
			t.Errorf("%s change did not invalidate the object key", name)
		}
	}
	if again := objectCacheKey("prog", "legacy", "/usr/bin/gcc", []string{"-O0"}, nil, "int f(void){}"); again != base {
		t.Fatal("object cache key is not deterministic")
	}
}
