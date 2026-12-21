package ahoy

import "testing"

// `unsafe:` (and `defer`) statements inside switch arms parse like they
// do in every other block — the switch-arm statement dispatch used to
// lack the unsafe case, so converted C `switch { case: free(p); }`
// (emitted inside `unsafe:`) failed with "Unexpected token 'unsafe'".
func TestUnsafeInsideSwitchArmParses(t *testing.T) {
	src := `program swunsafe
@ main || do
	p: intptr_t = malloc(4)
	x: int = 1
	switch x:
		on 1:
			unsafe: free(p)
		_:
			print("no")
	$
$
`
	_, errs := ParseLintWithPath(Tokenize(src), "swunsafe.ahoy")
	for _, err := range errs {
		if !err.IsWarning() {
			t.Fatalf("unsafe inside switch arm rejected: %s (line %d)", err.Message, err.Line)
		}
	}
}
