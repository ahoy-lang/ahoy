package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"ahoy"
)

// TestConvertStbImageWriteDifferential converts the real
// stb_image_write.h (raylib's vendored copy) to Ahoy and checks that
// PNG/TGA/BMP encoders produce byte-identical files to the C original
// for the same pixels. This exercises the converter's hard tail
// beyond stb_image: variadic writef lowering (array[int] varargs),
// function-pointer typedefs as AhoyFn values, tentative/definition
// global merging, punned pointer arithmetic (stb sbraw headers),
// side-effecting subscript stores (sbpush), and signed-char reads.
//
// Skipped when the raylib header is not present, and in -short mode.
func TestConvertStbImageWriteDifferential(t *testing.T) {
	if testing.Short() {
		t.Skip("stb_image_write differential is slow; run without -short")
	}
	requireClang(t)
	hdrPath := ""
	for _, cand := range []string{
		filepath.Join("..", "repos", "raylib", "src", "external", "stb_image_write.h"),
		filepath.Join("..", "..", "ahoy", "repos", "raylib", "src", "external", "stb_image_write.h"),
	} {
		if _, err := os.Stat(cand); err == nil {
			hdrPath, _ = filepath.Abs(cand)
			break
		}
	}
	if hdrPath == "" {
		t.Skip("stb_image_write.h not found in this checkout")
	}
	dir := t.TempDir()

	genPixels := `
    int w = 21, h = 13;
    unsigned char *px = malloc(w*h*4);
    for (int i = 0; i < w*h; i++) {
        px[i*4+0] = (i*37)%256;
        px[i*4+1] = (i*91)%256;
        px[i*4+2] = (i*53)%256;
        px[i*4+3] = (i%5==0)?0:255;
    }
`
	origSrc := `#define STB_IMAGE_WRITE_IMPLEMENTATION
#include "stb_image_write.h"
#include <stdio.h>
#include <stdlib.h>
int main(int argc, char **argv) {
` + genPixels + `
    char path[256];
    snprintf(path, sizeof(path), "%s/out.png", argv[1]); int r1 = stbi_write_png(path, w, h, 4, px, w*4);
    snprintf(path, sizeof(path), "%s/out.tga", argv[1]); int r2 = stbi_write_tga(path, w, h, 4, px);
    snprintf(path, sizeof(path), "%s/out.bmp", argv[1]); int r3 = stbi_write_bmp(path, w, h, 4, px);
    printf("%d %d %d\n", r1, r2, r3);
    return 0;
}
`
	origCPath := filepath.Join(dir, "orig.c")
	os.WriteFile(origCPath, []byte(origSrc), 0644)
	origExe := filepath.Join(dir, "orig")
	if out, err := exec.Command("cc", "-w", "-I", filepath.Dir(hdrPath), "-o", origExe, origCPath, "-lm").CombinedOutput(); err != nil {
		t.Fatalf("orig compile: %v\n%s", err, out)
	}
	origDir := filepath.Join(dir, "origdir")
	os.MkdirAll(origDir, 0755)
	wantOut, _ := exec.Command(origExe, origDir).CombinedOutput()

	convPath := filepath.Join(dir, "write.ahoy")
	if code := runFromC(cConvertOptions{
		Input:   hdrPath,
		Out:     convPath,
		Mode:    "full",
		Arena:   "preserve",
		Defines: []string{"STB_IMAGE_WRITE_IMPLEMENTATION"},
	}); code != 0 {
		t.Fatalf("conversion exit %d", code)
	}
	convText, err := os.ReadFile(convPath)
	if err != nil {
		t.Fatal(err)
	}
	harness := `
@ main || do
  w: int = 21
  h: int = 13
  px: u8 * = malloc(((w * h) * 4))
  loop i:0 to ((w * h)) do
    ptr_set_u8(px, ((i * 4) + 0), u8((i * 37) % 256))
    ptr_set_u8(px, ((i * 4) + 1), u8((i * 91) % 256))
    ptr_set_u8(px, ((i * 4) + 2), u8((i * 53) % 256))
    if ((i % 5) is 0) then ptr_set_u8(px, ((i * 4) + 3), u8(0)) else ptr_set_u8(px, ((i * 4) + 3), u8(255)) $
  $
  base: string = argv(1)
  r1: int = stbi_write_png((base + "/out.png"), w, h, 4, px, (w * 4))
  r2: int = stbi_write_tga((base + "/out.tga"), w, h, 4, px)
  r3: int = stbi_write_bmp((base + "/out.bmp"), w, h, 4, px)
  print(r1)
  print(r2)
  print(r3)
$
`
	hd := t.TempDir()
	src := "program writeapp\n\n" + string(convText) + harness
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
	convDir := filepath.Join(dir, "convdir")
	os.MkdirAll(convDir, 0755)
	gotOut, _ := exec.Command(convExe, convDir).CombinedOutput()
	if strings.Join(strings.Fields(string(gotOut)), " ") != strings.Join(strings.Fields(string(wantOut)), " ") {
		t.Fatalf("stb_image_write return mismatch:\n got: %q\nwant: %q", gotOut, wantOut)
	}
	for _, name := range []string{"out.png", "out.tga", "out.bmp"} {
		want, err1 := os.ReadFile(filepath.Join(origDir, name))
		got, err2 := os.ReadFile(filepath.Join(convDir, name))
		if err1 != nil || err2 != nil {
			t.Fatalf("%s: read orig err=%v conv err=%v", name, err1, err2)
		}
		if !bytes.Equal(want, got) {
			t.Fatalf("%s differs: orig %d bytes, conv %d bytes", name, len(want), len(got))
		}
	}
}
