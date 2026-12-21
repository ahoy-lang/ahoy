package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"ahoy"
)

// TestConvertSinflDifferential converts sdefl.h+sinfl.h (raylib's
// vendored copies) and checks the converted sinfl_decompress against
// a C-produced deflate stream: byte-exact roundtrip of the pattern
// data. (sdeflate is exercised separately by
// TestConvertSdeflDifferential below.)
//
// SINFL_NO_SIMD selects sinfl's portable path (sinfl keys SIMD off
// __x86_64__, which the converter does not undefine).
//
// Skipped when the raylib headers are absent, and in -short mode.
func TestConvertSinflDifferential(t *testing.T) {
	if testing.Short() {
		t.Skip("sinfl differential is slow; run without -short")
	}
	requireClang(t)
	extDir := ""
	for _, cand := range []string{
		filepath.Join("..", "repos", "raylib", "src", "external"),
		filepath.Join("..", "..", "ahoy", "repos", "raylib", "src", "external"),
	} {
		if _, err := os.Stat(filepath.Join(cand, "sinfl.h")); err == nil {
			extDir, _ = filepath.Abs(cand)
			break
		}
	}
	if extDir == "" {
		t.Skip("sinfl.h/sdefl.h not found in this checkout")
	}
	dir := t.TempDir()

	// --- original C produces the stream and sanity-roundtrips ---
	origSrc := `#define SDEFL_IMPLEMENTATION
#include "sdefl.h"
#define SINFL_IMPLEMENTATION
#include "sinfl.h"
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
static void gen(unsigned char *data, int n) {
    for (int i = 0; i < n; i++)
        data[i] = (i % 61 < 40) ? (unsigned char)("the quick brown fox jumps over the lazy dog. "[i % 45]) : (unsigned char)((i * 31) % 256);
}
int main(int argc, char **argv) {
    int n = 30000;
    unsigned char *data = malloc(n);
    gen(data, n);
    struct sdefl s;
    unsigned char *out = malloc(sdefl_bound(n));
    int clen = sdeflate(&s, out, data, n, 5);
    FILE *f = fopen(argv[1], "wb");
    fwrite(out, 1, clen, f);
    fclose(f);
    printf("%d\n", clen);
    return 0;
}
`
	origCPath := filepath.Join(dir, "orig.c")
	os.WriteFile(origCPath, []byte(origSrc), 0644)
	origExe := filepath.Join(dir, "orig")
	if out, err := exec.Command("cc", "-w", "-I", extDir, "-o", origExe, origCPath, "-lm").CombinedOutput(); err != nil {
		t.Fatalf("orig compile: %v\n%s", err, out)
	}
	streamPath := filepath.Join(dir, "stream.bin")
	if out, err := exec.Command(origExe, streamPath).CombinedOutput(); err != nil {
		t.Fatalf("orig run: %v\n%s", err, out)
	}
	stream, err := os.ReadFile(streamPath)
	if err != nil {
		t.Fatal(err)
	}

	// --- convert the concatenated headers once ---
	sdeflH, _ := os.ReadFile(filepath.Join(extDir, "sdefl.h"))
	sinflH, _ := os.ReadFile(filepath.Join(extDir, "sinfl.h"))
	combinedPath := filepath.Join(dir, "combined.h")
	os.WriteFile(combinedPath, append(append([]byte{}, sdeflH...), sinflH...), 0644)
	convPath := filepath.Join(dir, "combined.ahoy")
	if code := runFromC(cConvertOptions{
		Input:   combinedPath,
		Out:     convPath,
		Mode:    "full",
		Arena:   "preserve",
		Defines: []string{"SDEFL_IMPLEMENTATION", "SINFL_IMPLEMENTATION", "SINFL_NO_SIMD"},
	}); code != 0 {
		t.Fatalf("conversion exit %d", code)
	}
	convText, err := os.ReadFile(convPath)
	if err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	for i, b := range stream {
		if i > 0 {
			sb.WriteString(", ")
		}
		fmt.Fprintf(&sb, "%d", b)
	}
	harness := `
@ main || do
  n: int = 30000
  data: u8 * = malloc(n)
  loop i:0 to n do
    if ((i % 61) < 40) then ptr_set_u8(data, i, u8(ptr_u8_at("the quick brown fox jumps over the lazy dog. ", (i % 45)))) else ptr_set_u8(data, i, u8(((i * 31) % 256))) $
  $
  comp: array[int] = [` + sb.String() + `]
  cin: u8 * = malloc(comp.length)
  loop i:0 to comp.length do
    ptr_set_u8(cin, i, u8(comp[i]))
  $
  dec: u8 * = malloc(n)
  dlen: int = sinfl_decompress(dec, n, cin, comp.length)
  same: int = 1
  if (dlen is not n) then same = 0 $
  loop i:0 to n do
    if (ptr_u8_at(dec, i) is not ptr_u8_at(data, i)) then same = 0 $
  $
  print(dlen)
  print(same)
$
`
	hd := t.TempDir()
	src := "program deflapp\n\n" + string(convText) + harness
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
	if strings.Join(strings.Fields(string(gotOut)), " ") != "30000 1" {
		t.Fatalf("sinfl roundtrip mismatch: got %q want %q", gotOut, "30000 1")
	}
}

// TestConvertSdeflDifferential converts the same combined TU and
// exercises sdeflate itself: the converted compressor's output must
// be byte-identical to the C original's (clen + plain/weighted
// checksums + first/last bytes pinned), and must roundtrip through
// the converted sinfl_decompress. This needed: the raised struct
// field cap with codegen filled-array helpers (32K/87K-entry state
// tables), packed decay for typed-pointer callees and scalar slot
// arrays, packed-local partial-init zero-fill, the u32 literal width
// wrap (hash32), and sizeof(size_t)==8 in codegen mapType. Note the
// C harness must zero the sdefl state (sdefl_compr never resets
// seq_cnt).
func TestConvertSdeflDifferential(t *testing.T) {
	if testing.Short() {
		t.Skip("sdefl differential is slow; run without -short")
	}
	requireClang(t)
	extDir := ""
	for _, cand := range []string{
		filepath.Join("..", "repos", "raylib", "src", "external"),
		filepath.Join("..", "..", "ahoy", "repos", "raylib", "src", "external"),
	} {
		if _, err := os.Stat(filepath.Join(cand, "sinfl.h")); err == nil {
			extDir, _ = filepath.Abs(cand)
			break
		}
	}
	if extDir == "" {
		t.Skip("sinfl.h/sdefl.h not found in this checkout")
	}
	dir := t.TempDir()

	origSrc := `#define SDEFL_IMPLEMENTATION
#include "sdefl.h"
#define SINFL_IMPLEMENTATION
#include "sinfl.h"
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
static void gen(unsigned char *data, int n) {
    for (int i = 0; i < n; i++)
        data[i] = (i % 61 < 40) ? (unsigned char)("the quick brown fox jumps over the lazy dog. "[i % 45]) : (unsigned char)((i * 31) % 256);
}
int main(void) {
    int n = 30000;
    unsigned char *data = malloc(n);
    gen(data, n);
    struct sdefl s;
    memset(&s, 0, sizeof(s));
    unsigned char *out = malloc(sdefl_bound(n));
    int clen = sdeflate(&s, out, data, n, 5);
    long sum = 0, wsum = 0;
    for (int i = 0; i < clen; i++) { sum += out[i]; wsum += out[i] * (i % 7 + 1); }
    printf("%d\n%ld\n%ld\n%d\n%d\n", clen, sum, wsum, out[0], out[clen-1]);
    unsigned char *dec = malloc(n);
    int dlen = sinfl_decompress(dec, n, out, clen);
    int same = (dlen == n && memcmp(dec, data, n) == 0);
    printf("%d\n%d\n", dlen, same);
    return 0;
}
`
	origCPath := filepath.Join(dir, "orig.c")
	os.WriteFile(origCPath, []byte(origSrc), 0644)
	origExe := filepath.Join(dir, "orig")
	if out, err := exec.Command("cc", "-w", "-DSINFL_NO_SIMD", "-I", extDir, "-o", origExe, origCPath, "-lm").CombinedOutput(); err != nil {
		t.Fatalf("orig compile: %v\n%s", err, out)
	}
	wantOut, _ := exec.Command(origExe).CombinedOutput()
	const want = "2826 430306 1719831 141 15 30000 1"
	if strings.Join(strings.Fields(string(wantOut)), " ") != want {
		t.Fatalf("orig output unexpected: got %q want %q", wantOut, want)
	}

	sdeflH, _ := os.ReadFile(filepath.Join(extDir, "sdefl.h"))
	sinflH, _ := os.ReadFile(filepath.Join(extDir, "sinfl.h"))
	combinedPath := filepath.Join(dir, "combined.h")
	os.WriteFile(combinedPath, append(append([]byte{}, sdeflH...), sinflH...), 0644)
	convPath := filepath.Join(dir, "combined.ahoy")
	if code := runFromC(cConvertOptions{
		Input:   combinedPath,
		Out:     convPath,
		Mode:    "full",
		Arena:   "preserve",
		Defines: []string{"SDEFL_IMPLEMENTATION", "SINFL_IMPLEMENTATION", "SINFL_NO_SIMD"},
	}); code != 0 {
		t.Fatalf("conversion exit %d", code)
	}
	convText, err := os.ReadFile(convPath)
	if err != nil {
		t.Fatal(err)
	}
	harness := `
@ main || do
  n: int = 30000
  data: u8 * = malloc(n)
  loop i:0 to n do
    if ((i % 61) < 40) then ptr_set_u8(data, i, u8(ptr_u8_at("the quick brown fox jumps over the lazy dog. ", (i % 45)))) else ptr_set_u8(data, i, u8(((i * 31) % 256))) $
  $
  s: sdefl = sdefl{}
  bound: int = sdefl_bound(n)
  out: u8 * = malloc(bound)
  clen: int = sdeflate(&s, i64(out), i64(data), n, 5)
  sum: int = 0
  wsum: int = 0
  loop i:0 to clen do
    b: int = int(ptr_u8_at(out, i))
    sum += b
    wsum += b * ((i % 7) + 1)
  $
  print(clen)
  print(sum)
  print(wsum)
  print(ptr_u8_at(out, 0))
  print(ptr_u8_at(out, (clen - 1)))
  dec: u8 * = malloc(n)
  dlen: int = sinfl_decompress(dec, n, out, clen)
  same: int = 1
  if (dlen is not n) then same = 0 $
  loop i:0 to n do
    if (ptr_u8_at(dec, i) is not ptr_u8_at(data, i)) then same = 0 $
  $
  print(dlen)
  print(same)
$
`
	hd := t.TempDir()
	src := "program deflapp2\n\n" + string(convText) + harness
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
	if strings.Join(strings.Fields(string(gotOut)), " ") != want {
		t.Fatalf("sdefl mismatch:\n got: %q\nwant: %q", gotOut, want)
	}
}
