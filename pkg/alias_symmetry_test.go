package ahoy

import (
	"strings"
	"testing"
)

// An alias is the same type as its base, in both directions. The checker
// used to resolve aliases only on the expected side, so
// `count: u8 = aliasTypedValue` failed while `b: Alias = u8Value` passed.
func TestAliasCompatibleBothDirections(t *testing.T) {
	src := `program aliastest
alias byte2: u8
@ get8 || byte2 do
	return byte2(7)
$
@ main || do
	count: u8 = 0
	v: byte2 = get8()
	count = v
	b: byte2 = count
	vals: array[byte2] = [byte2(1)]
	u: u8 = vals[0]
	print(count)
$
`
	_, errs := ParseLintWithPath(Tokenize(src), "aliastest.ahoy")
	for _, err := range errs {
		if err.IsWarning() {
			continue
		}
		if strings.Contains(err.Message, "can't reassign") || strings.Contains(err.Message, "cannot store") || strings.Contains(err.Message, "Return type mismatch") {
			t.Fatalf("alias/base confusion rejected: %s (line %d)", err.Message, err.Line)
		}
	}
}
