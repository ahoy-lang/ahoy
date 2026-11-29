package main

import (
	"strings"
	"testing"
)

func TestDiscardedSwitchArmWarning(t *testing.T) {
	src := `program p
@ f |x:int| int do
  switch x:
    on 1: 10
    _: 20
  $
  return 0
$
`
	var found bool
	for _, e := range allDiagnosticsFor(src) {
		if strings.Contains(e.Message, "switch arm value is discarded") {
			found = true
		}
		if !e.IsWarning() {
			t.Errorf("unexpected fatal diagnostic: %s", e.Message)
		}
	}
	if !found {
		t.Errorf("expected a discarded-arm warning, got: %v", allDiagnosticsFor(src))
	}
}

func TestSwitchExpressionArmsDoNotWarn(t *testing.T) {
	src := `program p
@ f |x:int| int do
  n: int = switch x:
    on 1: 10
    _: 20
  $
  return n
$
`
	for _, e := range allDiagnosticsFor(src) {
		if strings.Contains(e.Message, "switch arm value is discarded") {
			t.Errorf("switch expression should not warn: %s", e.Message)
		}
	}
}
