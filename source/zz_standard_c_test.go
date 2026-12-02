package main

import (
	"strings"
	"testing"
)

func TestIsListCallSubjectUsesExplicitType(t *testing.T) {
	c := generateForTest(t, `program p

@ pick || int do
	return 2
$

@ main || do
	when pick() is 1, 2 then
		print("ok")
	$
$
`)
	if strings.Contains(c, "__typeof__") {
		t.Fatalf("is-list subject still uses GNU __typeof__:\n%s", c)
	}
	if !strings.Contains(c, "int __ahoy_is_subject = pick()") {
		t.Fatalf("is-list subject was not emitted with an explicit C type:\n%s", c)
	}
}
