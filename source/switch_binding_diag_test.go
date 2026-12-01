package main

import (
	"strings"
	"testing"
)

func switchDiags(src string) []string {
	var out []string
	for _, e := range allDiagnosticsFor(src) {
		out = append(out, e.Message)
	}
	return out
}

func hasMessage(diags []string, want string) bool {
	for _, d := range diags {
		if strings.Contains(d, want) {
			return true
		}
	}
	return false
}

func TestSwitchBindingOperatorDiagnostics(t *testing.T) {
	multi := `program p
@ main || do
  kd: int = 1
  a:int, b:int = switch kd:
    on 1: 1, 2
    _: 3, 4
  $
$
`
	if !hasMessage(switchDiags(multi), "multiple return values from a switch need ':='") {
		t.Errorf("missing multi-value operator hint: %v", switchDiags(multi))
	}

	single := `program p
@ main || do
  kd: int = 1
  a:int:= switch kd:
    on 1: 1
    _: 2
  $
$
`
	if !hasMessage(switchDiags(single), "a single return value from a switch uses '='") {
		t.Errorf("missing single-value operator hint: %v", switchDiags(single))
	}
}

func TestUntypedSwitchBindingStillRequiresTypes(t *testing.T) {
	src := `program p
@ main || do
  kd: int = 1
  a, b := switch kd:
    on 1: 1, 2
    _: 3, 4
  $
$
`
	if !hasMessage(switchDiags(src), "requires explicit types") {
		t.Errorf("untyped switch binding should still require types: %v", switchDiags(src))
	}
}
