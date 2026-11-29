package typedir

import (
	"strings"
	"testing"
)

// TestPoolStopMethod checks that pool.stop() lowers to the C11 job runtime and
// remains valid after optimization (the RELEASE-only Bell code path uses it).
func TestPoolStopMethod(t *testing.T) {
	src := `program poolstop

@ main || do
    p: pool = jobs(2)
    p.stop()
    print("stopped")
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	c, err := EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c, "ahoy_jobs_stop") || !strings.Contains(c, "void ahoy_jobs_stop(struct AhoyPool* pool)") {
		t.Fatal("pool.stop() did not lower to the typed job runtime")
	}
	if got := compileAndRun(t, c); got != "stopped\n" {
		t.Fatalf("output = %q", got)
	}
	// stop is idempotent: a second call must still compile and run.
	src = strings.Replace(src, "p.stop()", "p.stop()\n    p.stop()", 1)
	program, err = lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	Optimize(program)
	c, err = EmitC11(program)
	if err != nil {
		t.Fatal(err)
	}
	if got := compileAndRun(t, c); got != "stopped\n" {
		t.Fatalf("idempotent stop output = %q", got)
	}
}
