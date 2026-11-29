package main

import (
	"testing"

	"ahoy"
)

// The formatter's rules and full test suite live in ahoy/pkg/formatter_test.go.
// These tests keep the compiler wrapper honest: `-format` must use the shared
// implementation, including any per-invocation options.

func TestFormatSourceUsesSharedImplementation(t *testing.T) {
	input := "@ f || do\n\tloop i:0 to 2 do\n\t\tprint(i)\n\t$\n$\n"
	want := ahoy.FormatSource(input)
	got := formatSource(input)
	if got != want {
		t.Errorf("compiler wrapper disagrees with shared formatter:\n--- shared ---\n%s\n--- wrapper ---\n%s", want, got)
	}
}

func TestFormatSourceHonoursOptions(t *testing.T) {
	input := "@ f || do\n\tloop i:0 to 2 do\n\t\tprint(i)\n\t$\n$\n"
	options := ahoy.DefaultFormatOptions()
	options.LoopMaxWidth = 10
	got := formatSourceWithOptions(input, options)
	if got != ahoy.FormatSourceWithOptions(input, options) {
		t.Errorf("compiler wrapper ignored FormatOptions")
	}
}
