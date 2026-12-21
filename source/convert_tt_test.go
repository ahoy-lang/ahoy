package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"ahoy"
)

// TestConvertStbTrueTypeDifferential converts the real stb_truetype.h
// (bell's vendored copy) to Ahoy and checks font metrics + glyph
// bitmap checksums against the C original on a bell TTF asset. This
// exercises the converter's hard tail beyond stb_image: binary
// subdivision recursion (curve tessellators rewritten as explicit
// stacks), self-referential structs, pointer-to-pointer traversal,
// deep access chains, and general-form for/continue increments.
//
// Skipped when the bell checkout (header + font) is not present, and
// in -short mode (conversion + two gcc builds of a ~1MB TU).
func TestConvertStbTrueTypeDifferential(t *testing.T) {
	if testing.Short() {
		t.Skip("stb_truetype differential is slow; run without -short")
	}
	requireClang(t)
	hdrPath := ""
	fontPath := ""
	for _, cand := range []string{
		filepath.Join("..", "..", "bell", "repos", "stb_truetype.h"),
		filepath.Join("..", "bell", "repos", "stb_truetype.h"),
	} {
		if _, err := os.Stat(cand); err == nil {
			hdrPath, _ = filepath.Abs(cand)
			break
		}
	}
	for _, cand := range []string{
		filepath.Join("..", "..", "bell", "assets", "fonts", "IBMPlexMono-Regular.ttf"),
		filepath.Join("..", "bell", "assets", "fonts", "IBMPlexMono-Regular.ttf"),
	} {
		if _, err := os.Stat(cand); err == nil {
			fontPath, _ = filepath.Abs(cand)
			break
		}
	}
	if hdrPath == "" || fontPath == "" {
		t.Skip("stb_truetype.h / bell font not found in this checkout")
	}
	incDir := filepath.Dir(hdrPath)
	dir := t.TempDir()

	// --- original C reference ---
	origSrc := `#define STB_TRUETYPE_IMPLEMENTATION
#include "stb_truetype.h"
#include <stdio.h>
#include <stdlib.h>
int main(int argc, char **argv) {
    FILE *f = fopen(argv[1], "rb");
    fseek(f, 0, SEEK_END);
    long n = ftell(f);
    fseek(f, 0, SEEK_SET);
    unsigned char *buf = malloc(n);
    if (fread(buf, 1, n, f) != (size_t)n) return 1;
    fclose(f);
    stbtt_fontinfo font;
    if (!stbtt_InitFont(&font, buf, 0)) { printf("INITFAIL\n"); return 1; }
    int ascent, descent, leading;
    stbtt_GetFontVMetrics(&font, &ascent, &descent, &leading);
    printf("%d %d %d\n", ascent, descent, leading);
    float scale = stbtt_ScaleForPixelHeight(&font, 32);
    int chars[4] = {'A', 'g', '0', 0x4E2D};
    for (int ci = 0; ci < 4; ci++) {
        int w = 0, h = 0, adv = 0, lsb = 0;
        unsigned char *bmp = stbtt_GetCodepointBitmap(&font, 0, scale, chars[ci], &w, &h, 0, 0);
        long s = 0;
        if (bmp) { for (int i = 0; i < w*h; i++) s += bmp[i]; }
        stbtt_GetCodepointHMetrics(&font, chars[ci], &adv, &lsb);
        printf("%d %d %d %ld %d %d\n", chars[ci], w, h, s, adv, lsb);
        free(bmp);
    }
    return 0;
}
`
	origCPath := filepath.Join(dir, "orig.c")
	os.WriteFile(origCPath, []byte(origSrc), 0644)
	origExe := filepath.Join(dir, "orig")
	if out, err := exec.Command("cc", "-w", "-I", incDir, "-o", origExe, origCPath, "-lm").CombinedOutput(); err != nil {
		t.Fatalf("orig compile: %v\n%s", err, out)
	}
	wantOut, _ := exec.Command(origExe, fontPath).CombinedOutput()
	want := strings.Fields(string(wantOut))

	// --- convert and build the Ahoy harness once ---
	convDir := t.TempDir()
	convPath := filepath.Join(convDir, "tt.ahoy")
	if code := runFromC(cConvertOptions{
		Input:   hdrPath,
		Out:     convPath,
		Mode:    "full",
		Arena:   "preserve",
		Defines: []string{"STB_TRUETYPE_IMPLEMENTATION"},
	}); code != 0 {
		t.Fatalf("conversion exit %d", code)
	}
	convText, err := os.ReadFile(convPath)
	if err != nil {
		t.Fatal(err)
	}
	harness := `
@ main || do
  fh: intptr_t = fopen(argv(1), "rb")
  fseek(fh, 0, 2)
  n: int = int(ftell(fh))
  fseek(fh, 0, 0)
  buf: u8 * = malloc(n)
  fread(buf, 1, n, fh)
  fclose(fh)
  font: stbtt_fontinfo = stbtt_fontinfo{}
  ok: int = stbtt_InitFont(&font, buf, 0)
  if (ok is 0) then
    print("INITFAIL")
    return
  $
  ascent: int = 0
  descent: int = 0
  leading: int = 0
  stbtt_GetFontVMetrics(&font, &ascent, &descent, &leading)
  print(ascent)
  print(descent)
  print(leading)
  scale: f32 = stbtt_ScaleForPixelHeight(&font, f32(32))
  chars: array[int] = [65, 103, 48, 20013]
  loop ci:0 to 4 do
    cp: int = chars[ci]
    w: int = 0
    h: int = 0
    bmp: u8 * = stbtt_GetCodepointBitmap(&font, f32(0), scale, cp, &w, &h, 0, 0)
    s: intptr_t = 0
    loop i:0 to ((w * h)) do
      s += int(ptr_u8_at(bmp, i))
    $
    adv: int = 0
    lsb: int = 0
    stbtt_GetCodepointHMetrics(&font, cp, &adv, &lsb)
    print(cp)
    print(w)
    print(h)
    print(s)
    print(adv)
    print(lsb)
    unsafe: free(bmp)
  $
$
`
	hd := t.TempDir()
	src := "program ttapp\n\n" + string(convText) + harness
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
	gotOut, _ := exec.Command(convExe, fontPath).CombinedOutput()
	got := strings.Fields(string(gotOut))
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("stb_truetype mismatch:\n got: %q\nwant: %q", gotOut, wantOut)
	}
}
