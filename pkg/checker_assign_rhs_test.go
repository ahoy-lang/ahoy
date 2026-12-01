package ahoy

import (
	"strings"
	"testing"
)

// Element and field stores are two-child assignments: the first child is the
// target, the second the value. The checker used to visit only the target, so
// an undefined name on the right-hand side slipped past lint and the LSP and
// reached the C compiler as a raw identifier.
func TestAssignmentValueIdentifierIsChecked(t *testing.T) {
	src := `program assign
@ main || do
	nums: ["a", "b"]
	test: <"cat": 3, "dog": "barry">
	test["dog"] = missing_dict
	nums[1] = missing_arr
$
`
	_, errs := ParseLintWithPath(Tokenize(src), "assign.ahoy")
	var messages []string
	for _, err := range errs {
		messages = append(messages, err.Message)
	}
	for _, name := range []string{"missing_dict", "missing_arr"} {
		found := false
		for _, msg := range messages {
			if strings.Contains(msg, "Variable '"+name+"' is not declared") {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing diagnostic for %q; got %v", name, messages)
		}
	}
}

func TestArrayElementStoreRejectsWrongType(t *testing.T) {
	src := `program assign
@ main || do
	nums: ["a", "b"]
	x: int = 3
	nums[1] = x
$
`
	_, errs := ParseLintWithPath(Tokenize(src), "assign.ahoy")
	found := false
	for _, err := range errs {
		if strings.Contains(err.Message, "cannot store int in array[string] element") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("want array element type diagnostic, got %v", errs)
	}
}

func TestArrayElementStoreAllowsMatchingAndWidening(t *testing.T) {
	src := `program assign
@ main || do
	nums: [1, 2]
	nums[0] = 4
	floats: array[float] = [1.0]
	n: int = 2
	floats[0] = n
$
`
	_, errs := ParseLintWithPath(Tokenize(src), "assign.ahoy")
	for _, err := range errs {
		if strings.Contains(err.Message, "cannot store") {
			t.Fatalf("matching/widening store was rejected: %v", err.Message)
		}
	}
}

func TestAssignmentValueDefinedIdentifierAccepted(t *testing.T) {
	src := `program assign
@ main || do
	nums: ["a", "b"]
	d: <"cat": 3>
	value: string = "x"
	nums[1] = value
	d["cat"] = 4
$
`
	_, errs := ParseLintWithPath(Tokenize(src), "assign.ahoy")
	for _, err := range errs {
		if strings.Contains(err.Message, "is not declared") {
			t.Fatalf("defined values were reported: %v", err.Message)
		}
	}
}
