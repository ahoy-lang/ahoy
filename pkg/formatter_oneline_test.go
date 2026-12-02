package ahoy

import (
	"strings"
	"testing"
)

func TestFormatterCollapsesOwnedBlockBodies(t *testing.T) {
	in := "@ f || do\nif a then\n  x = 1 $\nelif b then\n  x = 2 $\nelse\n  x = 3 $\n$\n"
	want := "@ f || do\n  if a then x = 1 $\n  elif b then x = 2 $\n  else x = 3 $\n$\n"
	got := FormatSource(in)
	if got != want {
		t.Errorf("formatted =\n%s\nwant\n%s", got, want)
	}
	if again := FormatSource(got); again != got {
		t.Errorf("formatting is not idempotent:\n%s\nsecond:\n%s", got, again)
	}
}

func TestFormatterDoesNotIndentAfterCollapsedBody(t *testing.T) {
	in := "@ f || do\nif a then\n  x = 1 $\nif b then\n  y = 2 $\n$\n"
	got := FormatSource(in)
	if !strings.Contains(got, "  if a then x = 1 $\n  if b then y = 2 $") {
		t.Errorf("following statement was indented under the collapsed body:\n%s", got)
	}
}
