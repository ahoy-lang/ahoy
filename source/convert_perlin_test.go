package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"ahoy"
)

// TestConvertStbPerlinDifferential converts stb_perlin.h and checks
// an integer checksum over noise3/ridge/fbm/turbulence/seeded calls
// against the C original. Exercises 2D static-array row decay
// (`const float *grad = basis[i]`) materialization: slot rows hold
// boxed floats, so the decayed pointer must be a packed copy.
func TestConvertStbPerlinDifferential(t *testing.T) {
	if testing.Short() {
		t.Skip("stb_perlin differential is slow; run without -short")
	}
	requireClang(t)
	hdrPath := ""
	for _, cand := range []string{
		filepath.Join("..", "repos", "raylib", "src", "external", "stb_perlin.h"),
		filepath.Join("..", "..", "ahoy", "repos", "raylib", "src", "external", "stb_perlin.h"),
	} {
		if _, err := os.Stat(cand); err == nil {
			hdrPath, _ = filepath.Abs(cand)
			break
		}
	}
	if hdrPath == "" {
		t.Skip("stb_perlin.h not found in this checkout")
	}
	dir := t.TempDir()

	origSrc := `#define STB_PERLIN_IMPLEMENTATION
#include "stb_perlin.h"
#include <stdio.h>
int main(void) {
    long long s = 0;
    for (int i = 0; i < 2000; i++) {
        float x = i * 0.37f, y = i * 0.11f - 3.0f, z = (i % 97) * 0.05f;
        s += (long long)(stb_perlin_noise3(x, y, z, 0, 0, 0) * 1000000.0f);
        s += (long long)(stb_perlin_ridge_noise3(x, y, z, 0.5f, 2.0f, 0.5f, 4) * 1000000.0f);
        s += (long long)(stb_perlin_fbm_noise3(x, y, z, 2.0f, 0.5f, 3) * 1000000.0f);
        s += (long long)(stb_perlin_turbulence_noise3(x, y, z, 2.5f, 0.5f, 3) * 1000000.0f);
        s += (long long)(stb_perlin_noise3_seed(x, y, z, 0, 0, 0, 12345 + i) * 1000000.0f);
    }
    printf("%lld\n", s);
    return 0;
}
`
	origCPath := filepath.Join(dir, "orig.c")
	os.WriteFile(origCPath, []byte(origSrc), 0644)
	origExe := filepath.Join(dir, "orig")
	if out, err := exec.Command("cc", "-w", "-I", filepath.Dir(hdrPath), "-o", origExe, origCPath, "-lm").CombinedOutput(); err != nil {
		t.Fatalf("orig compile: %v\n%s", err, out)
	}
	wantOut, _ := exec.Command(origExe).CombinedOutput()

	convPath := filepath.Join(dir, "perlin.ahoy")
	if code := runFromC(cConvertOptions{
		Input:   hdrPath,
		Out:     convPath,
		Mode:    "full",
		Arena:   "preserve",
		Defines: []string{"STB_PERLIN_IMPLEMENTATION"},
	}); code != 0 {
		t.Fatalf("conversion exit %d", code)
	}
	convText, err := os.ReadFile(convPath)
	if err != nil {
		t.Fatal(err)
	}
	harness := `
@ main || do
  s: intptr_t = 0
  loop i:0 to 2000 do
    x: f32 = (f32(i) * f32(0.37))
    y: f32 = ((f32(i) * f32(0.11)) - f32(3.0))
    z: f32 = (f32(i % 97) * f32(0.05))
    s += int(stb_perlin_noise3(x, y, z, 0, 0, 0) * f32(1000000.0))
    s += int(stb_perlin_ridge_noise3(x, y, z, f32(0.5), f32(2.0), f32(0.5), 4) * f32(1000000.0))
    s += int(stb_perlin_fbm_noise3(x, y, z, f32(2.0), f32(0.5), 3) * f32(1000000.0))
    s += int(stb_perlin_turbulence_noise3(x, y, z, f32(2.5), f32(0.5), 3) * f32(1000000.0))
    s += int(stb_perlin_noise3_seed(x, y, z, 0, 0, 0, (12345 + i)) * f32(1000000.0))
  $
  print(s)
$
`
	hd := t.TempDir()
	src := "program perlinapp\n\n" + string(convText) + harness
	srcPath := filepath.Join(hd, "main.ahoy")
	os.WriteFile(srcPath, []byte(src), 0644)
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), srcPath)
	header, files := generateC(ast, srcPath)
	unity := buildUnityC(header, files)
	cPath := filepath.Join(hd, "prog.c")
	os.WriteFile(cPath, []byte(unity), 0644)
	convExe := filepath.Join(hd, "prog")
	if out, err := exec.Command("cc", "-w", "-o", convExe, cPath, "-lm").CombinedOutput(); err != nil {
		t.Fatalf("converted compile: %v\n%s", err, out)
	}
	gotOut, _ := exec.Command(convExe).CombinedOutput()
	if strings.Join(strings.Fields(string(gotOut)), " ") != strings.Join(strings.Fields(string(wantOut)), " ") {
		t.Fatalf("stb_perlin mismatch:\n got: %q\nwant: %q", gotOut, wantOut)
	}
}
