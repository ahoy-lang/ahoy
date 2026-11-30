package ahoy

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestTokenizeWithDiagnosticsDoesNotWriteStdout(t *testing.T) {
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	tokens, diagnostics := TokenizeWithDiagnostics("program p\n§\n")
	_ = w.Close()
	os.Stdout = old
	out, _ := io.ReadAll(r)
	_ = r.Close()
	if len(out) != 0 {
		t.Fatalf("tokenizer polluted stdout: %q", out)
	}
	if len(tokens) == 0 || len(diagnostics) == 0 {
		t.Fatalf("expected tokens and lexical diagnostics: tokens=%d diagnostics=%v", len(tokens), diagnostics)
	}
	if !strings.Contains(diagnostics[0].Message, "Unknown character") {
		t.Fatalf("unexpected lexical diagnostic: %v", diagnostics[0])
	}
}
