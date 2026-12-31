package ahoy

import (
	"strings"
	"testing"
)

func freeWarnings(src string) []string {
	old := StrictLint
	StrictLint = true
	defer func() { StrictLint = old }()
	_, errs := ParseLintWithPath(Tokenize(src), "flow.ahoy")
	out := make([]string, 0, len(errs))
	for _, err := range errs {
		if strings.Contains(err.Message, "after it was freed") {
			out = append(out, err.Message)
		}
	}
	return out
}

// A free in a branch that always returns/halts never reaches the join point.
// project.ahoy's proj_find_root frees `up` and `dir` on the `up is dir` return
// path and then rebinds them on the continuing path; leaking the branch's
// frees produced two false use-after-free warnings on every Atoy build.
func TestFreeInDivergingBranchDoesNotLeak(t *testing.T) {
	src := `program p
@ f |start:string| string do
	dir: start
	owned: false
	up: "x"
	if owned then
		unsafe:
			free(up)
		$
		return ""
	$
	if owned then
		unsafe:
			free(dir)
		$
	$
	dir = up
	return dir
$
`
	if got := freeWarnings(src); len(got) != 0 {
		t.Fatalf("free in a diverging branch leaked to the fall-through: %v", got)
	}
}

// The conservative direction stays: a free in a branch that can fall through
// still warns when the name is used afterwards.
func TestFreeInFallingBranchStillWarns(t *testing.T) {
	src := `program p
@ f |flag:bool| do
	s: "x" + "y"
	if flag then
		unsafe:
			free(s)
		$
	$
	print(s)
$
`
	if got := freeWarnings(src); len(got) == 0 {
		t.Fatal("free in a falling-through branch should still warn on later use")
	}
}
