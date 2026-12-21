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

// TestConvertDrWavDifferential converts dr_wav.h (9105 lines) and
// checks format fields + s16-decoded sample checksums for generated
// 16-bit stereo and 8-bit mono WAVs against the C original.
// Exercises: __builtin_bswap/clz lowering, negative enum members as
// consts + enum casts, wide-string literals, anon-union stubbing
// (drwav__bswap_f32), callback-temp array decay (chunk header reads
// into &id.fourcc[0]), and string-to-void* param bridging.
func TestConvertDrWavDifferential(t *testing.T) {
	if testing.Short() {
		t.Skip("dr_wav differential is slow; run without -short")
	}
	requireClang(t)
	hdrPath := ""
	for _, cand := range []string{
		filepath.Join("..", "repos", "raylib", "src", "external", "dr_wav.h"),
		filepath.Join("..", "..", "ahoy", "repos", "raylib", "src", "external", "dr_wav.h"),
	} {
		if _, err := os.Stat(cand); err == nil {
			hdrPath, _ = filepath.Abs(cand)
			break
		}
	}
	if hdrPath == "" {
		t.Skip("dr_wav.h not found in this checkout")
	}
	dir := t.TempDir()

	genHelpers := `
static void write_u32le(unsigned char *p, unsigned v) { p[0]=v; p[1]=v>>8; p[2]=v>>16; p[3]=v>>24; }
static void write_u16le(unsigned char *p, unsigned v) { p[0]=v; p[1]=v>>8; }
static unsigned char *make_wav(int channels, int samples, int bits, size_t *outlen) {
    int bytes_per = bits / 8;
    size_t data_bytes = (size_t)samples * channels * bytes_per;
    size_t total = 44 + data_bytes;
    unsigned char *buf = malloc(total);
    memset(buf, 0, total);
    memcpy(buf, "RIFF", 4);
    write_u32le(buf+4, (unsigned)(36 + data_bytes));
    memcpy(buf+8, "WAVE", 4);
    memcpy(buf+12, "fmt ", 4);
    write_u32le(buf+16, 16);
    write_u16le(buf+20, 1);
    write_u16le(buf+22, channels);
    write_u32le(buf+24, 44100);
    write_u32le(buf+28, 44100 * channels * bytes_per);
    write_u16le(buf+32, channels * bytes_per);
    write_u16le(buf+34, bits);
    memcpy(buf+36, "data", 4);
    write_u32le(buf+40, (unsigned)data_bytes);
    for (int i = 0; i < samples * channels; i++) {
        if (bits == 16) {
            short v = (short)((i * 37) % 2000 - 1000);
            memcpy(buf + 44 + i*2, &v, 2);
        } else {
            buf[44 + i] = (unsigned char)((i * 53) % 256);
        }
    }
    *outlen = total;
    return buf;
}
`
	origSrc := `#define DR_WAV_IMPLEMENTATION
#include "dr_wav.h"
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
` + genHelpers + `
static void decode(const char *label, int channels, int bits) {
    size_t len;
    unsigned char *wav = make_wav(channels, 1000, bits, &len);
    drwav w;
    if (!drwav_init_memory(&w, wav, len, NULL)) { printf("%s INITFAIL\n", label); return; }
    printf("%s fmt %u ch %u rate %u bits %u frames %llu\n", label, w.fmt.formatTag, w.fmt.channels, w.fmt.sampleRate, w.fmt.bitsPerSample, (unsigned long long)w.totalPCMFrameCount);
    drwav_int16 *pcm = malloc(1000 * channels * sizeof(drwav_int16));
    drwav_uint64 got = drwav_read_pcm_frames_s16(&w, 1000, pcm);
    long long s = 0;
    for (drwav_uint64 i = 0; i < got * channels; i++) s += pcm[i];
    printf("%s read %llu sum %lld first %d last %d\n", label, (unsigned long long)got, s, pcm[0], pcm[got*channels-1]);
    drwav_uninit(&w);
    free(pcm); free(wav);
}
int main(void) {
    decode("s16stereo", 2, 16);
    decode("u8mono", 1, 8);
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

	convPath := filepath.Join(dir, "wav.ahoy")
	if code := runFromC(cConvertOptions{
		Input:   hdrPath,
		Out:     convPath,
		Mode:    "full",
		Arena:   "preserve",
		Defines: []string{"DR_WAV_IMPLEMENTATION"},
	}); code != 0 {
		t.Fatalf("conversion exit %d", code)
	}
	convText, err := os.ReadFile(convPath)
	if err != nil {
		t.Fatal(err)
	}
	harness, err := os.ReadFile(filepath.Join("testdata", "drwav_harness.ahoy"))
	if err != nil {
		t.Fatal(err)
	}
	hd := t.TempDir()
	src := "program wavapp\n\n" + string(convText) + string(harness)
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
	// Compare numeric fields only: the Ahoy harness prints bare values
	// where the C one prints labels ("fmt 1 ch 2 ...").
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
		t.Fatalf("dr_wav mismatch:\n got: %q\nwant: %q", gotOut, wantOut)
	}
}
