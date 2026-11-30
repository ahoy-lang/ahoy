package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	ahoy "ahoy"
)

// TestTypedIRSeaBackend exercises the in-process Sea backend: lower a small
// program to typed IR, emit C11 in memory, compile it with the imported Sea
// library, and run the resulting executable. TCC remains the default; this is
// an opt-in backend.
func TestTypedIRSeaBackend(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("Sea native backend targets linux/amd64")
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dir := t.TempDir()
	path := filepath.Join(dir, "main.ahoy")
	src := `program sea_smoke

@ add |a:int, b:int| int do
    return a + b
$

@ main || do
    v: int = add(6, 7)
    print(v)
    loop i: 0 to 3 do
        print(i)
    $
$
`
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	ast := ahoy.Parse(ahoy.Tokenize(src))
	if err := runTypedIRSEABackend(ast, path, nil, nil, false, dir); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "main")
	out, err := exec.Command(exe).CombinedOutput()
	if err != nil {
		t.Fatalf("run Sea-built executable: %v (%s)", err, out)
	}
	if got, want := string(out), "13\n0\n1\n2\n"; got != want {
		t.Fatalf("Sea backend output = %q, want %q", got, want)
	}
}

func TestSEAIRBackendName(t *testing.T) {
	if !isSEAIRBackendName("sea") || isSEAIRBackendName("c11") {
		t.Fatal("unexpected Sea backend name classification")
	}
}
