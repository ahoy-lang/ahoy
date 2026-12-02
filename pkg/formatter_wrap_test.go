package ahoy

import (
	"strings"
	"testing"
)

// A comparison in a loop condition must not look like a lambda assignment:
// `<=` contains `=`, but `loop while n <= 999 do` still opens an indented block.
func TestFormatConditionLoopWithComparisonIndentsBody(t *testing.T) {
	src := `program p
@ f || do
  n: 1
  loop while n <= 999 and path is "" do
  nm: f"shader_{n}.shader"
  n = n + 1
$
$
`
	got := FormatSource(src)
	for _, want := range []string{
		"  loop while n <= 999 and path is \"\" do\n",
		"    nm: f\"shader_{n}.shader\"\n",
		"    n = n + 1\n",
		"  $\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("formatted output missing %q:\n%s", want, got)
		}
	}
}

// A long string literal cannot span physical lines in Ahoy, so the formatter
// rebuilds it with `+=` at the literal's own \n boundaries. The string value
// must be unchanged and the result must fit within MaxWidth.
func TestFormatWideStringAssignmentWraps(t *testing.T) {
	src := "program p\n@ f || do\n" +
		"\tbody: \"shader_type canvas_item;\\n\\nuniform float strength : hint_range(0.0, 1.0) = 0.5;\\n\\nvoid fragment() {\\n    vec4 tex = texture(TEXTURE, UV);\\n    float pulse = 0.5 + 0.5 * sin(TIME * 2.0);\\n    COLOR = tex * (1.0 - strength * 0.5) + vec4(vec3(strength * pulse) * tex.a, 0.0);\\n}\\n\"\n" +
		"\tprint(body)\n$\n"
	once := FormatSource(src)
	for _, want := range []string{
		"  body: \"shader_type canvas_item;\\n\\nuniform float strength : hint_range(0.0, 1.0) = 0.5;\\n\\nvoid fragment() {\\n\"\n",
		"  body += \"    vec4 tex = texture(TEXTURE, UV);\\n    float pulse = 0.5 + 0.5 * sin(TIME * 2.0);\\n\"\n",
		"  body += \"    COLOR = tex * (1.0 - strength * 0.5) + vec4(vec3(strength * pulse) * tex.a, 0.0);\\n}\\n\"\n",
	} {
		if !strings.Contains(once, want) {
			t.Errorf("formatted output missing %q:\n%s", want, once)
		}
	}
	for _, line := range strings.Split(once, "\n") {
		if len([]rune(line)) > DefaultFormatMaxWidth {
			t.Errorf("line wider than %d: %q", DefaultFormatMaxWidth, line)
		}
	}
	if twice := FormatSource(once); twice != once {
		t.Fatalf("formatting is not idempotent\n--- once ---\n%s\n--- twice ---\n%s", once, twice)
	}
}

// Short literals and f-strings must not be rewritten.
func TestFormatWideStringLeavesShortAndFStringsAlone(t *testing.T) {
	src := "@ f || do\n\tx: \"short\"\n\ty: f\"value {x}\"\n$\n"
	if got := FormatSource(src); got != "@ f || do\n  x: \"short\"\n  y: f\"value {x}\"\n$\n" {
		t.Fatalf("unexpected formatting:\n%s", got)
	}
}

// A function declaration wider than MaxWidth breaks on a top-level comma,
// keeping a grouped parameter such as `(a, b):T` together. Formatting the
// result again must not change it.
func TestFormatWideSignatureWrapsAndIsIdempotent(t *testing.T) {
	src := `program p
@ editor_link_shader |r:Renderer, a:Assets, nodes:array[Node], selected:int, (history, redo_stack, status, insp_shader):array[string], path:string| do
	print(r)
$
@ toolbar_icon |r:Renderer, ui:Ui, area:Rectangle, (index, count):int, icon:Texture2D, label:string, hint:array[string]| bool do
	return true
$
@ main || do
	print(1)
$
`
	once := FormatSource(src)
	want := "@ editor_link_shader |r:Renderer, a:Assets, nodes:array[Node], selected:int,\n" +
		"  (history, redo_stack, status, insp_shader):array[string], path:string| do\n" +
		"  print(r)\n"
	if !strings.Contains(once, "@ toolbar_icon |r:Renderer, ui:Ui, area:Rectangle, (index, count):int, icon:Texture2D, label:string,\n"+
		"  hint:array[string]| bool do\n") {
		t.Errorf("toolbar_icon signature not wrapped:\n%s", once)
	}
	if !strings.Contains(once, want) {
		t.Fatalf("wide signature not wrapped as expected:\n%s", once)
	}
	if twice := FormatSource(once); twice != once {
		t.Fatalf("formatting is not idempotent\n--- once ---\n%s\n--- twice ---\n%s", once, twice)
	}
}

func assertFormatWidth(t *testing.T, formatted string) {
	t.Helper()
	for i, line := range strings.Split(formatted, "\n") {
		if len([]rune(line)) > DefaultFormatMaxWidth {
			t.Errorf("line %d is %d columns (max %d): %s", i+1, len([]rune(line)), DefaultFormatMaxWidth, line)
		}
	}
}

func TestFormatWrapsLongCondition(t *testing.T) {
	in := `program p
@ f |a:bool, b:bool, c:bool| bool do
  when a and b and c and a and b and c and a and b and c and a and b and c and a and b and c and a and b and c and a and b and c then
    return true
  $
  return false
$
`
	out := FormatSource(in)
	assertFormatWidth(t, out)
	if !strings.Contains(out, "\n    and ") {
		t.Errorf("condition was not wrapped with indented and:\n%s", out)
	}
	if again := FormatSource(out); again != out {
		t.Errorf("formatting is not idempotent:\n%s\nsecond:\n%s", out, again)
	}
}

func TestFormatWrapsLongIsList(t *testing.T) {
	in := `program p
@ f |kind:string| bool do
  when kind is not "label", "sprite", "rect", "shape2d", "cube", "sphere", "node3d", "mesh", "character2d", "character3d", "light", "dirlight", "particles2d", "particles3d", "postfx", "progressbar" then
    return true
  $
  return false
$
`
	out := FormatSource(in)
	assertFormatWidth(t, out)
	if !strings.Contains(out, `"character3d",`) || !strings.Contains(out, `"light",`) {
		t.Errorf("is-list was not wrapped at its commas:\n%s", out)
	}
	if again := FormatSource(out); again != out {
		t.Errorf("formatting is not idempotent:\n%s\nsecond:\n%s", out, again)
	}
}

func TestFormatWrapsLongOnList(t *testing.T) {
	in := `program p
@ f |kind:int| int do
  switch kind:
    on 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32:
      return 1
    _:
  $
  return 0
$
`
	out := FormatSource(in)
	assertFormatWidth(t, out)
	if !strings.Contains(out, "\n      ") {
		t.Errorf("on list was not wrapped:\n%s", out)
	}
	if again := FormatSource(out); again != out {
		t.Errorf("formatting is not idempotent:\n%s\nsecond:\n%s", out, again)
	}
}
