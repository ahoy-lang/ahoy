package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"ahoy"
)

// TestConvertQoaDifferential converts qoa.h and checks encoded
// length+checksum and decoded sample sums/error against the C
// original. Exercises C struct value-copy semantics for fixed array
// fields (LMS candidate copies deep-copy via .dupe()), typedef-named
// wide-int casts (QOA_MAGIC << 32), stepped canonical loops, and the
// reserved local name `error`.
func TestConvertQoaDifferential(t *testing.T) {
	if testing.Short() {
		t.Skip("qoa differential is slow; run without -short")
	}
	requireClang(t)
	hdrPath := ""
	for _, cand := range []string{
		filepath.Join("..", "repos", "raylib", "src", "external", "qoa.h"),
		filepath.Join("..", "..", "ahoy", "repos", "raylib", "src", "external", "qoa.h"),
	} {
		if _, err := os.Stat(cand); err == nil {
			hdrPath, _ = filepath.Abs(cand)
			break
		}
	}
	if hdrPath == "" {
		t.Skip("qoa.h not found in this checkout")
	}
	dir := t.TempDir()

	gen := `
    int channels = 2, samplerate = 44100;
    int frames = 5000;
    short *pcm = malloc(frames * channels * sizeof(short));
    for (int i = 0; i < frames * channels; i++) pcm[i] = (short)((i * 37) % 6000 - 3000 + (i % 13) * 100);
`
	origSrc := `#define QOA_IMPLEMENTATION
#include "qoa.h"
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
int main(void) {
` + gen + `
    qoa_desc desc = {0}; desc.channels = channels; desc.samplerate = samplerate; desc.samples = frames;
    unsigned int out_len = 0;
    void *enc = qoa_encode(pcm, &desc, &out_len);
    long s = 0; unsigned char *eb = enc;
    for (unsigned int i = 0; i < out_len; i++) s += eb[i];
    printf("enc %u %ld\n", out_len, s);
    qoa_desc ddesc;
    short *dec = qoa_decode(enc, out_len, &ddesc);
    long ds = 0; long err = 0;
    for (int i = 0; i < frames * channels; i++) { ds += dec[i]; long e = (long)dec[i] - pcm[i]; err += e < 0 ? -e : e; }
    printf("dec %d %d %ld %ld %d\n", ddesc.channels, ddesc.samplerate, ds, err, dec[100]);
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

	convPath := filepath.Join(dir, "qoa.ahoy")
	if code := runFromC(cConvertOptions{
		Input:   hdrPath,
		Out:     convPath,
		Mode:    "full",
		Arena:   "preserve",
		Defines: []string{"QOA_IMPLEMENTATION"},
	}); code != 0 {
		t.Fatalf("conversion exit %d", code)
	}
	convText, err := os.ReadFile(convPath)
	if err != nil {
		t.Fatal(err)
	}
	harness, err := os.ReadFile(filepath.Join("testdata", "qoa_harness.ahoy"))
	if err != nil {
		t.Fatal(err)
	}
	hd := t.TempDir()
	src := "program qoaapp\n\n" + string(convText) + string(harness)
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
	// Compare numeric fields only (C prints labels, Ahoy harness values).
	numeric := func(s string) string {
		var out []string
		for _, f := range strings.Fields(s) {
			if _, err := strconv.ParseFloat(f, 64); err == nil {
				out = append(out, f)
			}
		}
		return strings.Join(out, " ")
	}
	if numeric(string(gotOut)) != numeric(string(wantOut)) {
		t.Fatalf("qoa mismatch:\n got: %q\nwant: %q", gotOut, wantOut)
	}
}
