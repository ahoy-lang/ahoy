package ahoy

import (
	"strings"
	"testing"
)

func entryPointErrors(src string) []string {
	_, errs := ParseLintWithPath(Tokenize(src), "entry.ahoy")
	out := make([]string, 0, len(errs))
	for _, err := range errs {
		if strings.Contains(err.Message, "top-level statements") {
			out = append(out, err.Message)
		}
	}
	return out
}

// A file has one entry point. When @ main exists, executable top-level
// statements are unreachable (codegen emits main() -> ahoy_main()); they used
// to be dropped silently.
func TestTopLevelCodeWithMainRejected(t *testing.T) {
	for name, src := range map[string]string{
		"script": `print("top")
@ main || do print("main") $
`,
		"program": `program p
print("top")
@ main || do print("main") $
`,
	} {
		t.Run(name, func(t *testing.T) {
			if got := entryPointErrors(src); len(got) == 0 {
				t.Fatal("want an entry-point diagnostic, got none")
			}
		})
	}
}

func TestTopLevelOnlyScriptAccepted(t *testing.T) {
	src := `print("top")
nums: [1, 2]
loop n in nums do print(n) $
`
	if got := entryPointErrors(src); len(got) != 0 {
		t.Fatalf("top-level script rejected: %v", got)
	}
}

func TestTopLevelDeclarationsWithMainAccepted(t *testing.T) {
	src := `answer: int = 42
#when BACKEND then
  @ helper || do print("helper") $
$
@ main || do print(answer) $
`
	if got := entryPointErrors(src); len(got) != 0 {
		t.Fatalf("declarations alongside main rejected: %v", got)
	}
}

func TestExecutableWhenArmWithMainRejected(t *testing.T) {
	src := `#when BACKEND then
  print("when body")
$
@ main || do print("main") $
`
	if got := entryPointErrors(src); len(got) == 0 {
		t.Fatal("executable when arm alongside main was accepted")
	}
}
