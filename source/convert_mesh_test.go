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

// TestConvertMeshoptimizerDifferential converts the lowered
// meshoptimizer v0.22 TU (indexgenerator + vcacheoptimizer +
// simplifier + quantization/analyzers/spatial/stripifier/
// codecs/clusterizer/vertexfilter; see testdata/meshoptimizer_lower.py for the C++->C
// lowering) and checks generateVertexRemap / optimizeVertexCache /
// remap / simplifySloppy / simplify checksums against the C++
// original compiled from the same lowered TU. Exercises:
// CXXRecordDecl normalization, extern "C" LinkageSpecDecl flattening,
// CXX* cast kinds (including static_cast<bool> in C++ asserts),
// CXXBoolLiteralExpr, CXXOperatorCallExpr operator= assignment,
// CXXConstructExpr, reference-param lowering (incl. local refs and
// the Collapse punning union via bitcast helpers), and template
// clones (hashLookup/hashLookup2).
func TestConvertMeshoptimizerDifferential(t *testing.T) {
	if testing.Short() {
		t.Skip("meshoptimizer differential is slow; run without -short")
	}
	requireClang(t)
	cxx, err := exec.LookPath("c++")
	if err != nil {
		t.Skip("c++ not available")
	}
	tdDir, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	lowered := filepath.Join(tdDir, "meshoptimizer_lowered.cpp")
	harnessPath := filepath.Join(tdDir, "meshopt_harness.ahoy")
	if _, err := os.Stat(lowered); err != nil {
		t.Skip("meshoptimizer_lowered.cpp not vendored in this checkout")
	}
	dir := t.TempDir()

	origSrc := `#include "meshoptimizer.h"
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
int main(void) {
    int W = 24, H = 16;
    int vcount = W * H + W;
    float *verts = (float*)malloc(vcount * 3 * sizeof(float));
    for (int y = 0; y < H; y++) for (int x = 0; x <= W; x++) {
        int idx = y * (W + 1) + x;
        verts[idx*3+0] = x * 1.0f;
        verts[idx*3+1] = y * 1.0f;
        verts[idx*3+2] = (x * x + y) * 0.01f;
    }
    int tris = (W-1) * (H-1) * 2;
    unsigned int *indices = (unsigned int*)malloc(tris * 3 * sizeof(unsigned int));
    int t = 0;
    for (int y = 0; y < H-1; y++) for (int x = 0; x < W-1; x++) {
        unsigned int a = y*(W+1)+x, b = a+1, c = a+(W+1), d = c+1;
        indices[t++] = a; indices[t++] = b; indices[t++] = c;
        indices[t++] = b; indices[t++] = d; indices[t++] = c;
    }
    for (int i = tris; i > 1; i--) {
        int j = (int)((i * 2654435761u) % (unsigned)i);
        for (int k = 0; k < 3; k++) { unsigned int tmp = indices[(i-1)*3+k]; indices[(i-1)*3+k] = indices[j*3+k]; indices[j*3+k] = tmp; }
    }
    unsigned int *remap = (unsigned int*)malloc(vcount * sizeof(unsigned int));
    size_t nu = meshopt_generateVertexRemap(remap, indices, tris*3, verts, vcount, 3*sizeof(float));
    printf("unique %zu\n", nu);
    unsigned int *opt = (unsigned int*)malloc(tris*3*sizeof(unsigned int));
    meshopt_optimizeVertexCache(opt, indices, tris*3, vcount);
    long s = 0; for (size_t i = 0; i < (size_t)tris*3; i++) s += opt[i] * (long)(i % 7 + 1);
    printf("vcache %ld %u %u\n", s, opt[0], opt[tris*3-1]);
    float *nv = (float*)malloc(nu*3*sizeof(float));
    meshopt_remapVertexBuffer(nv, verts, vcount, 3*sizeof(float), remap);
    unsigned int *ni = (unsigned int*)malloc(tris*3*sizeof(unsigned int));
    meshopt_remapIndexBuffer(ni, indices, tris*3, remap);
    s = 0; for (size_t i = 0; i < nu*3; i++) s += (long)(nv[i]*1000.0f);
    printf("remap %ld %u\n", s, ni[5]);
    unsigned int *sni = (unsigned int*)malloc(tris*3*sizeof(unsigned int));
    size_t ns = meshopt_simplifySloppy(sni, ni, tris*3, nv, nu, 3*sizeof(float), tris*3/2, 0.01f, NULL);
    s = 0; for (size_t i = 0; i < ns; i++) s += sni[i] * (long)(i % 7 + 1);
    printf("sloppy %zu %ld %u\n", ns, s, ns ? sni[ns-1] : 0);
    unsigned int *dni = (unsigned int*)malloc(tris*3*sizeof(unsigned int));
    float err = 0;
    size_t nd = meshopt_simplify(dni, ni, tris*3, nv, nu, 3*sizeof(float), tris*3/2, 0.01f, 0, &err);
    s = 0; for (size_t i = 0; i < nd; i++) s += dni[i] * (long)(i % 7 + 1);
    printf("simplify %zu %ld %u %ld\n", nd, s, nd ? dni[nd-1] : 0, (long)(err * 1000000000.0f));
    float wts[3] = {1.0f, 1.0f, 1.0f};
    float err2 = 0;
    unsigned int *wni = (unsigned int*)malloc(tris*3*sizeof(unsigned int));
    size_t nw = meshopt_simplifyWithAttributes(wni, ni, tris*3, nv, nu, 3*sizeof(float), nv, 3*sizeof(float), wts, 3, NULL, tris*3/2, 0.01f, 0, &err2);
    s = 0; for (size_t i = 0; i < nw; i++) s += wni[i] * (long)(i % 7 + 1);
    printf("withattr %zu %ld %u %ld\n", nw, s, nw ? wni[nw-1] : 0, (long)(err2 * 1000000000.0f));
    unsigned int *pts = (unsigned int*)malloc(nu*3*sizeof(unsigned int));
    size_t np = meshopt_simplifyPoints(pts, nv, nu, 3*sizeof(float), nv, 3*sizeof(float), 0.5f, nu/2);
    s = 0; for (size_t i = 0; i < np; i++) s += pts[i] * (long)(i % 7 + 1);
    printf("points %zu %ld\n", np, s);
    // quantization
    s = 0; for (size_t i = 0; i < nu*3; i++) { unsigned short h = meshopt_quantizeHalf(nv[i]); float d = meshopt_dequantizeHalf(h); s += h * (long)(i % 7 + 1) + (long)(d * 100000.0f); }
    printf("quant %ld\n", s);
    // analyzers
    struct meshopt_VertexCacheStatistics vc = meshopt_analyzeVertexCache(ni, tris*3, nu, 16, 4, 0);
    printf("vcache_an %u %u %ld %ld\n", vc.vertices_transformed, vc.warps_executed, (long)(vc.acmr * 1000000.0f), (long)(vc.atvr * 1000000.0f));
    struct meshopt_VertexFetchStatistics vf = meshopt_analyzeVertexFetch(ni, tris*3, nu, 3*sizeof(float));
    printf("vfetch %u %ld\n", vf.bytes_fetched, (long)(vf.overfetch * 1000000.0f));
    struct meshopt_OverdrawStatistics od = meshopt_analyzeOverdraw(opt, tris*3, verts, vcount, 3*sizeof(float));
    printf("overdraw_an %u %u %ld\n", od.pixels_covered, od.pixels_shaded, (long)(od.overdraw * 1000000.0f));
    unsigned int *odbuf = (unsigned int*)malloc(tris*3*sizeof(unsigned int));
    meshopt_optimizeOverdraw(odbuf, ni, tris*3, nv, nu, 3*sizeof(float), 1.01f);
    s = 0; for (int i = 0; i < tris*3; i++) s += odbuf[i] * (long)(i % 7 + 1);
    printf("overdraw_opt %ld %u\n", s, odbuf[tris*3-1]);
    // spatial order
    unsigned int *sremap = (unsigned int*)malloc(nu*sizeof(unsigned int));
    meshopt_spatialSortRemap(sremap, nv, nu, 3*sizeof(float));
    s = 0; for (size_t i = 0; i < nu; i++) s += sremap[i] * (long)(i % 7 + 1);
    printf("spatial_remap %ld %u\n", s, sremap[nu-1]);
    unsigned int *stri = (unsigned int*)malloc(tris*3*sizeof(unsigned int));
    meshopt_spatialSortTriangles(stri, ni, tris*3, nv, nu, 3*sizeof(float));
    s = 0; for (int i = 0; i < tris*3; i++) s += stri[i] * (long)(i % 7 + 1);
    printf("spatial_tris %ld %u\n", s, stri[tris*3-1]);
    // stripify roundtrip
    unsigned int *strip = (unsigned int*)malloc(meshopt_stripifyBound(tris*3)*sizeof(unsigned int));
    size_t nst = meshopt_stripify(strip, ni, tris*3, nu, 0xFFFFFFFFu);
    s = 0; for (size_t i = 0; i < nst; i++) s += strip[i] * (long)(i % 7 + 1);
    unsigned int *unstripped = (unsigned int*)malloc(tris*3*sizeof(unsigned int));
    size_t nun = meshopt_unstripify(unstripped, strip, nst, 0xFFFFFFFFu);
    long sus = 0; for (size_t i = 0; i < nun; i++) sus += unstripped[i] * (long)(i % 7 + 1);
    printf("stripify %zu %ld %zu %ld\n", nst, s, nun, sus);
    // index codec roundtrip
    size_t encbound = meshopt_encodeIndexBufferBound(tris*3, nu);
    unsigned char *enc = (unsigned char*)malloc(encbound);
    size_t eclen = meshopt_encodeIndexBuffer(enc, encbound, ni, tris*3);
    s = 0; for (size_t i = 0; i < eclen; i++) s += enc[i] * (long)(i % 7 + 1);
    unsigned int *decidx = (unsigned int*)malloc(tris*3*sizeof(unsigned int));
    int drc = meshopt_decodeIndexBuffer(decidx, tris*3, sizeof(unsigned int), enc, eclen);
    int same3 = (drc == 0 && memcmp(decidx, ni, tris*3*sizeof(unsigned int)) == 0);
    long sdec = 0; for (int i = 0; i < tris*3; i++) sdec += decidx[i] * (long)(i % 7 + 1);
    printf("indexcodec %zu %ld %d %d %ld\n", eclen, s, drc, same3, sdec);
    // vertex codec roundtrip
    size_t vencbound = meshopt_encodeVertexBufferBound(nu, 3*sizeof(float));
    unsigned char *venc = (unsigned char*)malloc(vencbound);
    size_t vlen = meshopt_encodeVertexBuffer(venc, vencbound, nv, nu, 3*sizeof(float));
    s = 0; for (size_t i = 0; i < vlen; i++) s += venc[i] * (long)(i % 7 + 1);
    float *decv = (float*)malloc(nu*3*sizeof(float));
    int dvrc = meshopt_decodeVertexBuffer(decv, nu, 3*sizeof(float), venc, vlen);
    int same4 = (dvrc == 0 && memcmp(decv, nv, nu*3*sizeof(float)) == 0);
    printf("vertexcodec %zu %ld %d %d\n", vlen, s, dvrc, same4);
    // clusterizer (buildMeshlets)
    meshopt_Meshlet *meshlets = (meshopt_Meshlet*)malloc(64 * sizeof(meshopt_Meshlet));
    unsigned int *mv = (unsigned int*)malloc(4096 * sizeof(unsigned int));
    unsigned char *mt = (unsigned char*)malloc(16384);
    size_t nm = meshopt_buildMeshlets(meshlets, mv, mt, ni, tris*3, nv, nu, 3*sizeof(float), 64, 128, 0.25f);
    s = 0; size_t totv = 0, tott = 0;
    for (size_t i = 0; i < nm; i++) { totv += meshlets[i].vertex_count; tott += meshlets[i].triangle_count * 3; }
    for (size_t i = 0; i < totv; i++) s += mv[i] * (long)(i % 7 + 1);
    for (size_t i = 0; i < tott; i++) s += mt[i] * (long)(i % 5 + 1);
    printf("meshlets %zu %ld %u %u %u %u\n", nm, s, meshlets[0].vertex_offset, meshlets[0].vertex_count, meshlets[0].triangle_offset, meshlets[0].triangle_count);
    // vertexfilter oct roundtrip
    float *nrm = (float*)malloc(nu*4*sizeof(float));
    for (size_t i = 0; i < nu; i++) { nrm[i*4+0] = nv[i*3+0] * 0.1f; nrm[i*4+1] = nv[i*3+1] * 0.1f; nrm[i*4+2] = nv[i*3+2] * 0.1f; nrm[i*4+3] = 0.5f; }
    signed char *octenc = (signed char*)malloc(nu*4);
    meshopt_encodeFilterOct(octenc, nu, 4, 8, nrm);
    s = 0; for (size_t i = 0; i < nu*4; i++) s += (unsigned char)octenc[i] * (long)(i % 7 + 1);
    signed char *octdec = (signed char*)malloc(nu*4);
    memcpy(octdec, octenc, nu*4);
    meshopt_decodeFilterOct(octdec, nu, 4);
    long s2 = 0; for (size_t i = 0; i < nu*4; i++) s2 += (unsigned char)octdec[i] * (long)(i % 7 + 1);
    printf("octfilter %ld %ld\n", s, s2);
    // vertex fetch optimization
    unsigned int *fetchremap = (unsigned int*)malloc(nu*sizeof(unsigned int));
    size_t nfr = meshopt_optimizeVertexFetchRemap(fetchremap, ni, tris*3, nu);
    s = 0; for (size_t i = 0; i < nu; i++) s += fetchremap[i] * (long)(i % 7 + 1);
    printf("fetch_remap %zu %ld %u\n", nfr, s, fetchremap[nu-1]);
    unsigned int *fetchidx = (unsigned int*)malloc(tris*3*sizeof(unsigned int));
    memcpy(fetchidx, ni, tris*3*sizeof(unsigned int));
    float *fetchdest = (float*)malloc(nu*3*sizeof(float));
    size_t nfd = meshopt_optimizeVertexFetch(fetchdest, fetchidx, tris*3, nv, nu, 3*sizeof(float));
    long sf2 = 0; for (size_t i = 0; i < (size_t)nfd*3; i++) sf2 += (long)(fetchdest[i]*1000.0f);
    s = 0; for (int i = 0; i < tris*3; i++) s += fetchidx[i] * (long)(i % 7 + 1);
    printf("fetch_dest %zu %ld %ld %u\n", nfd, sf2, s, fetchidx[tris*3-1]);
    unsigned int *fetchidx2 = (unsigned int*)malloc(tris*3*sizeof(unsigned int));
    memcpy(fetchidx2, ni, tris*3*sizeof(unsigned int));
    float *fetchin = (float*)malloc(nu*3*sizeof(float));
    memcpy(fetchin, nv, nu*3*sizeof(float));
    size_t nfi = meshopt_optimizeVertexFetch(fetchin, fetchidx2, tris*3, fetchin, nu, 3*sizeof(float));
    sf2 = 0; for (size_t i = 0; i < (size_t)nfi*3; i++) sf2 += (long)(fetchin[i]*1000.0f);
    s = 0; for (int i = 0; i < tris*3; i++) s += fetchidx2[i] * (long)(i % 7 + 1);
    printf("fetch_inplace %zu %ld %ld %u\n", nfi, sf2, s, fetchidx2[tris*3-1]);
    return 0;
}
`
	origCPath := filepath.Join(dir, "orig.cpp")
	os.WriteFile(origCPath, []byte(origSrc), 0644)
	origExe := filepath.Join(dir, "orig")
	if out, err := exec.Command(cxx, "-w", "-O2", "-ffp-contract=off", "-DMESHOPTIMIZER_NO_WRAPPERS", "-DMESHOPTIMIZER_NO_SIMD", "-I", tdDir, "-o", origExe, origCPath, lowered, "-lm").CombinedOutput(); err != nil {
		t.Fatalf("orig compile: %v\n%s", err, out)
	}
	wantOut, _ := exec.Command(origExe).CombinedOutput()

	convPath := filepath.Join(dir, "mesh.ahoy")
	if code := runFromC(cConvertOptions{
		Input:   lowered,
		Out:     convPath,
		Mode:    "full",
		Arena:   "preserve",
		Defines: []string{"MESHOPTIMIZER_NO_WRAPPERS"},
	}); code != 0 {
		t.Fatalf("conversion exit %d", code)
	}
	convText, err := os.ReadFile(convPath)
	if err != nil {
		t.Fatal(err)
	}
	harness, err := os.ReadFile(harnessPath)
	if err != nil {
		t.Fatal(err)
	}
	hd := t.TempDir()
	src := "program meshapp\n\n" + string(convText) + string(harness)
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
	numeric := func(s string) string {
		var out []string
		for _, f := range strings.Fields(s) {
			if _, err := strconv.ParseFloat(f, 64); err == nil {
				out = append(out, f)
			}
		}
		return strings.Join(out, " ")
	}
	// Pin the pristine checksums so an empty-output run cannot pass.
	// The orig side compiles MESHOPTIMIZER_NO_SIMD (scalar): the
	// converter lowers scalar paths, while the SIMD oct/vertex
	// filters round differently (rsqrt approximation) on a few
	// boundary elements.
	const wantNumeric = "384 1645541 370 289 8016531 5 2070 1550335 1 1032 794914 1 14910 1035 781894 1 308695 184 131505 878231664 2068 689 2997101 5385416 4608 1000000 44572 44572 1000000 1545095 113 284175 0 1533295 296 2647 11192686242290 2070 1551918 3942 2157165 0 0 1550243 2444 976186 0 1 8 535104 0 64 0 97 475726 366998 384 294532 383 384 8016531 1550082 1 384 8016531 1550082 1"
	if numeric(string(wantOut)) != wantNumeric {
		t.Fatalf("orig output unexpected:\n got: %q\nwant numeric: %q", wantOut, wantNumeric)
	}
	if numeric(string(gotOut)) != wantNumeric {
		t.Fatalf("meshoptimizer mismatch:\n got: %q\nwant numeric: %q", gotOut, wantNumeric)
	}
}
