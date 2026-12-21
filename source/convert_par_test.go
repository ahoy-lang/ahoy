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

// TestConvertParShapesDifferential converts par_shapes.h and checks
// mesh checksums (points/normals/triangles) for sphere, cylinder,
// torus, subdivided sphere, plane and a transformed sphere against
// the C original. Exercises: parametric surface callbacks through
// fn typedefs with *(float*)userdata lane derefs, anonymous TU-global
// struct synth naming (sort_context), deref-member assignment LHS,
// and bool handling via a stdbool shim (par_shapes.h uses bool
// without including stdbool.h).
func TestConvertParShapesDifferential(t *testing.T) {
	if testing.Short() {
		t.Skip("par_shapes differential is slow; run without -short")
	}
	requireClang(t)
	hdrPath := ""
	for _, cand := range []string{
		filepath.Join("..", "repos", "raylib", "src", "external", "par_shapes.h"),
		filepath.Join("..", "..", "ahoy", "repos", "raylib", "src", "external", "par_shapes.h"),
	} {
		if _, err := os.Stat(cand); err == nil {
			hdrPath, _ = filepath.Abs(cand)
			break
		}
	}
	if hdrPath == "" {
		t.Skip("par_shapes.h not found in this checkout")
	}
	dir := t.TempDir()

	origSrc := `#include <stdbool.h>
#define PAR_SHAPES_IMPLEMENTATION
#include "par_shapes.h"
#include <stdio.h>
#include <stdlib.h>
static void dump(const char *label, par_shapes_mesh *m) {
    long long vs = 0, ns = 0, is = 0;
    for (int i = 0; i < m->npoints * 3; i++) vs += (long long)(m->points[i] * 100000.0f);
    if (m->normals) for (int i = 0; i < m->npoints * 3; i++) ns += (long long)(m->normals[i] * 100000.0f);
    for (int i = 0; i < m->ntriangles * 3; i++) is += m->triangles[i] * (i % 7 + 1);
    printf("%s %d %d %lld %lld %lld %.6f\n", label, m->npoints, m->ntriangles, vs, ns, is, m->tcoords ? (m->tcoords[0] + m->tcoords[1]) : 0.0f);
    par_shapes_free_mesh(m);
}
int main(void) {
    dump("sphere", par_shapes_create_parametric_sphere(24, 16));
    dump("cylinder", par_shapes_create_cylinder(20, 5));
    dump("torus", par_shapes_create_torus(20, 10, 0.8f));
    dump("subdiv", par_shapes_create_subdivided_sphere(2));
    dump("plane", par_shapes_create_plane(8, 6));
    par_shapes_mesh *m = par_shapes_create_parametric_sphere(12, 8);
    par_shapes_scale(m, 2.0f, 3.0f, 4.0f);
    par_shapes_translate(m, 1.0f, -2.0f, 0.5f);
    dump("transformed", m);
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

	// Convert stdbool shim + header concatenated (par_shapes.h uses
	// bool without including stdbool.h).
	shim := "#ifndef __stdbool_h\n#define __stdbool_h\n#define bool _Bool\n#define true 1\n#define false 0\n#endif\n"
	hdrBytes, _ := os.ReadFile(hdrPath)
	combinedPath := filepath.Join(dir, "combined.h")
	os.WriteFile(combinedPath, append([]byte(shim), hdrBytes...), 0644)
	convPath := filepath.Join(dir, "par.ahoy")
	if code := runFromC(cConvertOptions{
		Input:   combinedPath,
		Out:     convPath,
		Mode:    "full",
		Arena:   "preserve",
		Defines: []string{"PAR_SHAPES_IMPLEMENTATION"},
	}); code != 0 {
		t.Fatalf("conversion exit %d", code)
	}
	convText, err := os.ReadFile(convPath)
	if err != nil {
		t.Fatal(err)
	}
	harness, err := os.ReadFile(filepath.Join("testdata", "parshapes_harness.ahoy"))
	if err != nil {
		t.Fatal(err)
	}
	hd := t.TempDir()
	src := "program parapp\n\n" + string(convText) + string(harness)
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
			if v, err := strconv.ParseFloat(f, 64); err == nil {
				out = append(out, strconv.FormatFloat(v, 'g', -1, 64))
			}
		}
		return strings.Join(out, " ")
	}
	if numeric(string(gotOut)) != numeric(string(wantOut)) {
		t.Fatalf("par_shapes mismatch:\n got: %q\nwant: %q", gotOut, wantOut)
	}
}
