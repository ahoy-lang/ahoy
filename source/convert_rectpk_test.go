package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"ahoy"
)

// TestConvertStbRectPackDifferential converts stb_rect_pack.h and
// checks skyline packing placements (packed count + weighted
// checksum) against the C original. Exercises interdependent struct
// declarations (context referencing node before its definition),
// qsort comparators passed without a stdlib import, and boxed
// struct-array element stores that must preserve box identity
// (&extra[0] taken before member stores).
func TestConvertStbRectPackDifferential(t *testing.T) {
	if testing.Short() {
		t.Skip("stb_rect_pack differential is slow; run without -short")
	}
	requireClang(t)
	hdrPath := ""
	for _, cand := range []string{
		filepath.Join("..", "repos", "raylib", "src", "external", "stb_rect_pack.h"),
		filepath.Join("..", "..", "ahoy", "repos", "raylib", "src", "external", "stb_rect_pack.h"),
	} {
		if _, err := os.Stat(cand); err == nil {
			hdrPath, _ = filepath.Abs(cand)
			break
		}
	}
	if hdrPath == "" {
		t.Skip("stb_rect_pack.h not found in this checkout")
	}
	dir := t.TempDir()

	origSrc := `#define STB_RECT_PACK_IMPLEMENTATION
#include "stb_rect_pack.h"
#include <stdio.h>
#include <stdlib.h>
int main(void) {
    int W = 512, H = 256, N = 60;
    stbrp_node *nodes = malloc(sizeof(stbrp_node) * 4096);
    stbrp_context ctx;
    stbrp_init_target(&ctx, W, H, nodes, 4096);
    stbrp_rect *rects = malloc(sizeof(stbrp_rect) * N);
    unsigned seed = 12345;
    for (int i = 0; i < N; i++) {
        seed = seed * 1664525u + 1013904223u;
        rects[i].w = 8 + (seed >> 24) % 90;
        seed = seed * 1664525u + 1013904223u;
        rects[i].h = 8 + (seed >> 24) % 70;
        rects[i].x = rects[i].y = 0;
        rects[i].was_packed = 0;
    }
    int ok = stbrp_pack_rects(&ctx, rects, N);
    long s = 0; int packed = 0;
    for (int i = 0; i < N; i++) {
        if (rects[i].was_packed) { packed++; s += rects[i].x * 100000L + rects[i].y * 1000L + rects[i].w * 10L + rects[i].h; }
    }
    printf("%d %d %ld\n", ok, packed, s);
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

	convPath := filepath.Join(dir, "rectpk.ahoy")
	if code := runFromC(cConvertOptions{
		Input:   hdrPath,
		Out:     convPath,
		Mode:    "full",
		Arena:   "preserve",
		Defines: []string{"STB_RECT_PACK_IMPLEMENTATION"},
	}); code != 0 {
		t.Fatalf("conversion exit %d", code)
	}
	convText, err := os.ReadFile(convPath)
	if err != nil {
		t.Fatal(err)
	}
	harness := `
@ main || do
  W: int = 512
  H: int = 256
  N: int = 60
  nodes: stbrp_node * = malloc((sizeof(stbrp_node) * 4096))
  ctx: stbrp_context = stbrp_context{}
  stbrp_init_target(&ctx, W, H, nodes, 4096)
  rects: stbrp_rect * = malloc((sizeof(stbrp_rect) * N))
  seed: u32 = u32(12345)
  loop i:0 to N do
    seed = u32((seed * u32(1664525)) + u32(1013904223))
    rects[i].w = (8 + (int((seed >> 24)) % 90))
    seed = u32((seed * u32(1664525)) + u32(1013904223))
    rects[i].h = (8 + (int((seed >> 24)) % 70))
    rects[i].x = 0
    rects[i].y = 0
    rects[i].was_packed = 0
  $
  ok: int = stbrp_pack_rects(&ctx, rects, N)
  s: intptr_t = 0
  packed: int = 0
  loop i:0 to N do
    if rects[i].was_packed then
      packed += 1
      s += ((rects[i].x * 100000) + ((rects[i].y * 1000) + ((rects[i].w * 10) + rects[i].h)))
    $
  $
  print(ok)
  print(packed)
  print(s)
$
`
	hd := t.TempDir()
	src := "program rectpkapp\n\n" + string(convText) + harness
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
		t.Fatalf("stb_rect_pack mismatch:\n got: %q\nwant: %q", gotOut, wantOut)
	}
}
