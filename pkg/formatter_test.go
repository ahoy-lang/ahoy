package ahoy

import (
	"strings"
	"testing"
)

// Tests for the canonical source formatter. The rules are documented on
// FormatSource / FormatOptions in formatter.go.

func expectFormat(t *testing.T, name, input, want string) {
	t.Helper()
	expectFormatOptions(t, name, input, want, DefaultFormatOptions())
}

func expectFormatOptions(t *testing.T, name, input, want string, options FormatOptions) {
	t.Helper()
	got := FormatSourceWithOptions(input, options)
	if got != want {
		t.Errorf("%s:\n--- want ---\n%s\n--- got ---\n%s", name, want, got)
	}
}

// A variable named `sum` must not be mistaken for a sum-type
// declaration opener: lines after `sum += ...` stay at loop-body level.
func TestFormatSumVariableNotDeclaration(t *testing.T) {
	src := `program fmtprobe2
@ main || do
  sum: f32 = f32(0)
  i: int = 0
  loop while (i < 10) do
    k: f32 = 0.0
    sum += ptr_f32_at(prog, i)
    k = (ptr_f32_at(prog, i) + sum)
    i += 1
  $
  print(sum)
$
`
	expectFormat(t, "sum variable", src, src)
}

func TestFormatOptionsDefaults(t *testing.T) {
	options := DefaultFormatOptions()
	if options.Indent != "  " {
		t.Errorf("default indent = %q, want two spaces", options.Indent)
	}
	if options.MaxWidth != 120 {
		t.Errorf("default max width = %d, want 120", options.MaxWidth)
	}
	if options.LoopMaxWidth != 120 {
		t.Errorf("default loop max width = %d, want 120", options.LoopMaxWidth)
	}
	if options.SwitchMaxWidth != 120 {
		t.Errorf("default switch max width = %d, want 120", options.SwitchMaxWidth)
	}
}

func TestFormatIndentsFunctionBody(t *testing.T) {
	expectFormat(t, "function body", `@ greet |name:string| do
ahoy("Hello")
$
`, `@ greet |name:string| do ahoy("Hello") $
`)
}

func TestFormatSpacesTightFunctionHeader(t *testing.T) {
	expectFormat(t, "tight function header",
		"@print_bob|name:string|do print(name) $\n",
		"@ print_bob |name:string| do print(name) $\n")
}

func TestFormatSplitsInlineElifOntoItsOwnLine(t *testing.T) {
	expectFormat(t, "inline elif",
		"@ f || do\nif num is \"bob\" then print(num) elif num is \"jkljklj\" then print(\"other\") $\n$\n",
		"@ f || do\n  if num is \"bob\" then print(num)\n  elif num is \"jkljklj\" then print(\"other\") $\n$\n")
}

func TestFormatIndentsNestedBlocks(t *testing.T) {
	expectFormat(t, "nested", `@ check |num:int| do
if num > 0 then
loop i:0 to num do
ahoy(i)
$
$
$
`, `@ check |num:int| do
  if num > 0 then
    loop i:0 to num do ahoy(i) $
  $
$
`)
}

func TestFormatContractSoaViews(t *testing.T) {
	expectFormat(t, "contract/soa/view", `program p
struct: soa P:
x: int
y: float
$
contract C:
f |x:int| int
$
struct S:
x: int
$
@ (self S) f |x:int| int do
return self.x + x
$
@ main || do
xs: array[int] = [1, 2, 3]
v: view[int] = xs.view(0, 2)
p: P = P.new()
p.push(1, 2.0)
$
`, `program p
struct:soa P:
  x: int
  y: float
$
contract C:
  f |x:int| int
$
struct S:
  x: int
$
@ (self S) f |x:int| int do return self.x + x $
@ main || do
  xs: array[int] = [1, 2, 3]
  v: view[int] = xs.view(0, 2)
  p: P = P.new()
  p.push(1, 2.0)
$
`)
}

func TestFormatGroupedParameters(t *testing.T) {
	expectFormat(t, "grouped parameters", `@ draw |(p0,p1,p2:float),p3:int| void do
print(p0)
$
@ sum |(a, b, c:int)| int do
return a + b + c
$
`, `@ draw |(p0, p1, p2):float, p3:int| do print(p0) $
@ sum |(a, b, c):int| int do return a + b + c $
`)
}

func TestFormatKeepsFunctionTypeHeaderBodyIndented(t *testing.T) {
	expectFormat(t, "function type signature", `@ attach |nodes:array[Node], ready:fn|array[Node], int| -> void, physics:fn|array[Node], int, float, Renderer| -> void| void do
  loop i:0 to nodes.length do
    print(i)
  $
$
`, `@ attach |nodes:array[Node], ready:fn|array[Node], int| -> void,
  physics:fn|array[Node], int, float, Renderer| -> void| do
  loop i:0 to nodes.length do print(i) $
$
`)
}

func TestFormatGroupsAdjacentFunctionParams(t *testing.T) {
	expectFormat(t, "param groups", `@ node_textbox |name:string, text:string, w:float, h:float| void do
  print(name)
$
`, `@ node_textbox |(name, text):string, (w, h):float| do print(name) $
`)
}

func TestFormatGroupsFunctionParamDefaults(t *testing.T) {
	expectFormat(t, "param default groups", `@ f |a:int = 0, b:int = 0, c:int = 1, d:int = 2| void do
  return
$
`, `@ f |(a, b, c = 1, d = 2):int = 0| do return $
`)
}

func TestFormatGroupsFunctionParamSameDefault(t *testing.T) {
	expectFormat(t, "param same default", `@ f |a:int = 0, b:int = 0| void do
  return
$
`, `@ f |(a, b):int = 0| do return $
`)
}

func TestFormatGroupsMixedDefaults(t *testing.T) {
	expectFormat(t, "mixed struct defaults", `struct S:
  x: int = 1
  y: int
  z: int = 2
$
@ f |a:int, b:int = 3, c:int = 4| void do
  return
$
`, `struct S:
  (x = 1, y, z = 2): int
$
@ f |(a, b = 3, c = 4):int| do return $
`)
}

func TestFormatStructBaseAndOverrideDefaults(t *testing.T) {
	expectFormat(t, "struct base and override", `struct S:
  x: int = 3
  y: int = 3
  z: int = 2
$
`, `struct S:
  (x, y, z = 2): int = 3
$
`)
}

func TestFormatCanonicalisesGroupedStructLine(t *testing.T) {
	expectFormat(t, "grouped struct canonical", `struct S:
  (x = 3, y = 3, z = 2): int
  (a = 1, b, c = 2): int
$
`, `struct S:
  (x = 3, y = 3, z = 2, a = 1, b, c = 2): int
$
`)
}

func TestFormatGroupsStructFields(t *testing.T) {
	expectFormat(t, "struct field groups", `struct GtCx:
  bname: string
  state: string
  names: array[string]
  types: array[string]
  life: string
  has_dt: int
  has_ev: int
  has_sig: int
  dtname: string
  evname: string
  fret: string
$
`, `struct GtCx:
  (bname, state): string
  (names, types): array[string]
  life: string
  (has_dt, has_ev, has_sig): int
  (dtname, evname, fret): string
$
`)
}

func TestFormatGroupsStructFieldDefaults(t *testing.T) {
	expectFormat(t, "struct default groups", `struct Follow:
  follow_ox: float = 0.0
  follow_oy: float = 0.0
  follow_oz: float = 0.0
  a: int = 1
  b: int = 42
$
`, `struct Follow:
  (follow_ox, follow_oy, follow_oz): float = 0.0
  (a = 1, b = 42): int
$
`)
}

func TestFormatGroupsStaticStructFields(t *testing.T) {
	expectFormat(t, "static struct field groups", `struct S:
  #a: int = 3
  #b: int = 3
  c: int = 3
  d: int = 3
$
`, `struct S:
  (#a, #b): int = 3
  (c, d): int = 3
$
`)
}

func TestFormatCanonicalisesGroupedStaticStructLine(t *testing.T) {
	expectFormat(t, "grouped static struct canonical", `struct S:
  (#a = 3, #b = 2): int
  (#x, #y): float = 1.0
$
`, `struct S:
  (#a = 3, #b = 2): int
  (#x, #y): float = 1.0
$
`)
}

func TestFormatKeepsStaticMarkersInGroupedStruct(t *testing.T) {
	expectFormat(t, "static group base default", `struct S:
  (#a, #b): int = 3
$
`, `struct S:
  (#a, #b): int = 3
$
`)
}

func TestFormatIndentsEnumWithMode(t *testing.T) {
	expectFormat(t, "enum:int body", `enum:int Kind:
  0 plain
  1 sprite
$
`, `enum:int Kind:
  0 plain
  1 sprite
$
`)
}

func TestFormatIgnoresBlockSyntaxInComments(t *testing.T) {
	expectFormat(t, "comment code sample", `? @ spin |x:int| void do
?   x: 0
? $
? ---------------------------------------------------------------------------

enum:int Kind:
  0 plain
  1 sprite
$
`, `? @ spin |x:int| void do
?   x: 0
? $
? ---------------------------------------------------------------------------

enum:int Kind:
  0 plain
  1 sprite
$
`)
}

func TestFormatGroupsLocalZeroInitializers(t *testing.T) {
	expectFormat(t, "local zero groups", `@ f || do
  x: float = 0.0
  y: float = 0.0
  z: float = 0.0
$
`, `@ f || do (x, y, z): float = 0.0 $
`)
}

func TestFormatDoesNotGroupLocalDistinctOrComputedValues(t *testing.T) {
	expectFormat(t, "local distinct and computed stay separate", `@ f || do
  x: float = 0.1
  y: float = 0.2
  w00: float = r00 * c00 + r01 * c10
  w01: float = r00 * c01 + r01 * c11
  m00: float = 1.0
  m01: float = 0.0
  m11: float = 1.0
$
`, `@ f || do
  x: float = 0.1
  y: float = 0.2
  w00: float = r00 * c00 + r01 * c10
  w01: float = r00 * c01 + r01 * c11
  m00: float = 1.0
  m01: float = 0.0
  m11: float = 1.0
$
`)
}

func TestFormatCanonicalisesManualLocalGroup(t *testing.T) {
	expectFormat(t, "manual local group", `@ f || do
  (a = 1.0, b = 1.0, c = 2.0): float
  (x = 0.0, y = 0.0): float
  (p = 1, q = 2, r = 3): int
$
`, `@ f || do
  (a, b, c = 2.0): float = 1.0
  (x, y): float = 0.0
  (p = 1, q = 2, r = 3): int
$
`)
}

func TestFormatLocalGroupPreservesComment(t *testing.T) {
	expectFormat(t, "local group comment", `@ f || do
  (a = 1.0, b = 1.0): float ? note
$
`, `@ f || do
  (a, b): float = 1.0 ? note
$
`)
}

func TestFormatLocalGroupLeavesInvalidForms(t *testing.T) {
	expectFormat(t, "invalid local groups unchanged", `@ f || do
  (a = 1.0, b): float
  (x, y): float = (1.0, 2.0)
  (m, n): float
$
`, `@ f || do
  (a = 1.0, b): float
  (x, y): float = (1.0, 2.0)
  (m, n): float
$
`)
}

func TestFormatStructGroupingRespectsBoundaries(t *testing.T) {
	expectFormat(t, "struct boundaries", `struct S:
  a: int
  ? comment breaks the run
  b: int
  c: int

  d: int
  #static_a: int
  #static_b: int
  e: int
$
`, `struct S:
  a: int
  ? comment breaks the run
  (b, c): int

  d: int
  (#static_a, #static_b): int
  e: int
$
`)
}

func TestFormatGroupedDeclarationsAreIdempotent(t *testing.T) {
	inputs := []string{
		"@ f |(a, b):int, (c, d):int = 3, (e = 1, f = 2):int| void do\n  return\n$\n",
		"struct S:\n  (a, b): string\n  (c = 1, d = 2): int\n$\n",
	}
	for _, input := range inputs {
		once := FormatSource(input)
		twice := FormatSource(once)
		if once != twice {
			t.Errorf("grouping is not idempotent:\n--- once ---\n%s\n--- twice ---\n%s", once, twice)
		}
	}
}

func TestFormatKeepsDollarAtOpeningLevel(t *testing.T) {
	// Both single-statement blocks fit, so both inline and keep their body on
	// the header line. Nested closers still sit at their opener's level.
	expectFormat(t, "closers", `@ f || do
if true then
ahoy("a")
$
loop i:0 to 1 do
ahoy(i)
$
$
`, `@ f || do
  if true then ahoy("a") $
  loop i:0 to 1 do ahoy(i) $
$
`)
}

func TestFormatCollapsesShortSingleStatementIf(t *testing.T) {
	expectFormat(t, "collapse if", `@ f || do
if x > 0 then
print("pos")
$
$
`, `@ f || do
  if x > 0 then print("pos") $
$
`)
}

func TestFormatExpandsLongSingleStatementIf(t *testing.T) {
	long := strings.Repeat("a", DefaultFormatMaxWidth)
	input := "@ f || do\nif x > 0 then\nprint|\"" + long + "\"|\n$\n$\n"
	got := FormatSource(input)
	if strings.Contains(got, "then print|") {
		t.Errorf("a block longer than %d columns should not be joined:\n%s", DefaultFormatMaxWidth, got)
	}
	if !strings.Contains(got, "  if x > 0 then\n    print|") {
		t.Errorf("expected the body on its own indented line, got:\n%s", got)
	}
}

func TestFormatIfWidthBoundary(t *testing.T) {
	input := `@ f || do
if x > 0 then
return 1
$
$
`
	inline := "  if x > 0 then return 1 $"

	atLimit := DefaultFormatOptions()
	atLimit.MaxWidth = len(inline)
	got := FormatSourceWithOptions(input, atLimit)
	if !strings.Contains(got, inline) {
		t.Errorf("a line of exactly %d columns should inline:\n%s", len(inline), got)
	}

	overLimit := DefaultFormatOptions()
	overLimit.MaxWidth = len(inline) - 1
	got = FormatSourceWithOptions(input, overLimit)
	if strings.Contains(got, inline) {
		t.Errorf("a line over %d columns should expand:\n%s", len(inline)-1, got)
	}
	if !strings.Contains(got, "  if x > 0 then\n    return 1\n  $") {
		t.Errorf("expected the expanded form, got:\n%s", got)
	}
}

func TestFormatCollapsesShortLoop(t *testing.T) {
	expectFormat(t, "short loop", `@ f || do
loop i:0 to 2 do
print(i)
$
$
`, `@ f || do
  loop i:0 to 2 do print(i) $
$
`)
}

func TestFormatExpandsLongLoop(t *testing.T) {
	long := strings.Repeat("a", DefaultFormatLoopMaxWidth)
	input := "@ f || do\nloop i:0 to 2 do\nprint|\"" + long + "\"|\n$\n$\n"
	got := FormatSource(input)
	if strings.Contains(got, "do print|") {
		t.Errorf("a loop longer than %d columns should not be joined:\n%s", DefaultFormatLoopMaxWidth, got)
	}
	if !strings.Contains(got, "  loop i:0 to 2 do\n    print|") {
		t.Errorf("expected the body on its own indented line, got:\n%s", got)
	}
}

func TestFormatCollapsesWhileAndUntilLoops(t *testing.T) {
	expectFormat(t, "while loop", `@ f || do
loop while a do
print(a)
$
$
`, `@ f || do
  loop while a do print(a) $
$
`)
	expectFormat(t, "until loop", `@ f || do
loop until a do
print(a)
$
$
`, `@ f || do
  loop until a do print(a) $
$
`)
}

func TestFormatLoopWidthIsConfigurable(t *testing.T) {
	input := `@ f || do
loop i:0 to 2 do
print(i)
$
$
`
	tight := DefaultFormatOptions()
	tight.LoopMaxWidth = 10
	got := FormatSourceWithOptions(input, tight)
	if strings.Contains(got, "do print(i)") {
		t.Errorf("LoopMaxWidth=10 should expand the loop:\n%s", got)
	}

	wide := DefaultFormatOptions()
	wide.LoopMaxWidth = 200
	got = FormatSourceWithOptions(input, wide)
	if !strings.Contains(got, "loop i:0 to 2 do print(i) $") {
		t.Errorf("LoopMaxWidth=200 should inline the loop:\n%s", got)
	}
}

func TestFormatDoesNotCollapseMultiLineIfBody(t *testing.T) {
	expectFormat(t, "multi-line if body", `@ f || do
if a then
x: 1
y: 2
$
$
`, `@ f || do
  if a then
    x: 1
    y: 2
  $
$
`)
}

func TestFormatCollapsesVoidFunctionWithBody(t *testing.T) {
	// Void functions can also be written on one line when they fit.
	got := FormatSource("@ f |a:int| do\nprint(a)\n$\n")
	if !strings.Contains(got, "@ f |a:int| do print(a) $") {
		t.Errorf("void function was not collapsed:\n%s", got)
	}
}

func TestFormatKeepsSwitchCasesIndented(t *testing.T) {
	expectFormat(t, "switch", `@ f || do
switch x:
on 1:
print("one")
on 2: print("two")
_:
print("other")
$
$
`, `@ f || do
  switch x:
    on 1: print("one")
    on 2: print("two")
    _: print("other")
  $
$
`)
}

func TestFormatCollapsesSwitchArmBodies(t *testing.T) {
	expectFormat(t, "switch arms inline", `? Display names for the bone-joint picker and scene files.
@ joint_type_name |t:int| string do
	switch t:
		on BoneJoint.bone_hinge:
			return "hinge";
		on BoneJoint.bone_slider:
			return "slider";
		on BoneJoint.bone_spring:
			return "spring";
		on BoneJoint.bone_weld:
			return "weld";
		on BoneJoint.bone_ball:
			return "ball";
		_: return "fixed";
	$
$
`, `? Display names for the bone-joint picker and scene files.
@ joint_type_name |t:int| string do
  switch t:
    on BoneJoint.bone_hinge: return "hinge";
    on BoneJoint.bone_slider: return "slider";
    on BoneJoint.bone_spring: return "spring";
    on BoneJoint.bone_weld: return "weld";
    on BoneJoint.bone_ball: return "ball";
    _: return "fixed";
  $
$
`)
}

func TestFormatExpandsLongSwitchArm(t *testing.T) {
	long := strings.Repeat("a", DefaultFormatSwitchMaxWidth)

	// Expanded input.
	input := "@ f || do\nswitch x do\non 5:\nreturn \"" + long + "\"\n$\n$\n"
	got := FormatSource(input)
	if strings.Contains(got, `on 5: return "`) {
		t.Errorf("an arm longer than %d columns should not be joined:\n%s", DefaultFormatSwitchMaxWidth, got)
	}
	if !strings.Contains(got, "    on 5:\n      return \"") {
		t.Errorf("expected the arm body on its own indented line, got:\n%s", got)
	}

	// The same arm written inline must expand to exactly the same shape.
	inline := "@ f || do\nswitch x do\non 5: return \"" + long + "\"\n$\n$\n"
	got = FormatSource(inline)
	if strings.Contains(got, `on 5: return "`) {
		t.Errorf("a long inline arm should be expanded:\n%s", got)
	}
	if !strings.Contains(got, "    on 5:\n      return \"") {
		t.Errorf("expected the expanded arm form, got:\n%s", got)
	}
}

func TestFormatSwitchWidthIsConfigurable(t *testing.T) {
	input := `@ f || do
switch x:
on 1:
return "one"
$
$
`
	tight := DefaultFormatOptions()
	tight.SwitchMaxWidth = 10
	got := FormatSourceWithOptions(input, tight)
	if strings.Contains(got, `on 1: return "one"`) {
		t.Errorf("SwitchMaxWidth=10 should expand the arm:\n%s", got)
	}

	wide := DefaultFormatOptions()
	wide.SwitchMaxWidth = 200
	got = FormatSourceWithOptions(input, wide)
	if !strings.Contains(got, `on 1: return "one"`) {
		t.Errorf("SwitchMaxWidth=200 should inline the arm:\n%s", got)
	}
}

func TestFormatKeepsMultiLineSwitchArm(t *testing.T) {
	expectFormat(t, "multi-line arm", `@ f || do
switch x:
on 1:
print("one")
print("uno")
$
$
`, `@ f || do
  switch x:
    on 1:
      print("one")
      print("uno")
  $
$
`)
}

func TestFormatCollapsesSwitchArmStructLiteral(t *testing.T) {
	// Colons inside a struct literal must not be mistaken for a declaration.
	expectFormat(t, "arm struct literal", `@ f || do
switch x:
on 1:
return Texture2D{id: 0, width: 0}
$
$
`, `@ f || do
  switch x:
    on 1: return Texture2D{id: 0, width: 0}
  $
$
`)
}

func TestFormatSwitchArmWithDeclarationStaysExpanded(t *testing.T) {
	// Joining a declaration onto an arm header could change how the body is
	// parsed, so the formatter keeps that arm expanded.
	expectFormat(t, "arm declaration", `@ f || do
switch x:
on 1:
y: 2
$
$
`, `@ f || do
  switch x:
    on 1:
      y: 2
  $
$
`)
}

func TestFormatInlineEnumAndStructDoNotIndentFollowingCode(t *testing.T) {
	expectFormat(t, "inline declarations", `program p
enum Kind: RECT, SHAPE2D, BUTTON2D, LABEL
struct Point: x:int, y:int
@ main || do
k: Kind = Kind.RECT
p: Point = Point{x: 1, y: 2}
print(p.x)
$
`, `program p
enum Kind: RECT, SHAPE2D, BUTTON2D, LABEL
struct Point: x: int, y: int
@ main || do
  k: Kind = Kind.RECT
  p: Point = Point{x: 1, y: 2}
  print(p.x)
$
`)
}

func TestFormatWhenElse(t *testing.T) {
	input := `@ pick || int do
#if NEVER_DEFINED_XYZ then
return 1
$
else
return 2
$
$
@ main || do
expected: []
#if NEVER_DEFINED_XYZ then
print("defined path")
expected.push("defined path")
$
else
print("fallback path")
expected.push("fallback path")
$
v: pick()
print(v)
$
`
	want := `@ pick || int do
  #if NEVER_DEFINED_XYZ then
    return 1
  $
  else return 2 $
$
@ main || do
  expected: []
  #if NEVER_DEFINED_XYZ then
    print("defined path")
    expected.push("defined path")
  $
  else
    print("fallback path")
    expected.push("fallback path")
  $
  v: pick()
  print(v)
$
`
	expectFormat(t, "when else", input, want)
	if got := FormatSource(want); got != want {
		t.Errorf("when-else formatting is not idempotent:\n--- once ---\n%s\n--- twice ---\n%s", want, got)
	}
}

func TestFormatPerBranchCloserKeepsIfChain(t *testing.T) {
	expectFormat(t, "per-branch elif closer", `@ f || do
  x: int = 1
  if x is 1 then
    x = 2
  elif x is 2 then
    x = 3
  $
  elif x is 3 then
    x = 4
  $
  return
$
`, `@ f || do
  x: int = 1
  if x is 1 then
    x = 2
  elif x is 2 then x = 3 $
  elif x is 3 then x = 4 $
  return
$
`)
}

func TestFormatWhenElseInsideIf(t *testing.T) {
	want := `@ f |a:int| do
  if a is 1 then
    #if RELEASE then
      print(1)
    $
    else print(2) $
  $
  print(3)
$
`
	input := `@ f |a:int| do
  if a is 1 then
    #if RELEASE then
      print(1)
    $
    else
      print(2)
    $
  $
  print(3)
$
`
	expectFormat(t, "when else inside if", input, want)
	if got := FormatSource(want); got != want {
		t.Errorf("when-else inside if is not idempotent:\n--- once ---\n%s\n--- twice ---\n%s", want, got)
	}
}

func TestFormatPowerOperator(t *testing.T) {
	expectFormat(t, "power", `@ main || do
print(2 ** 3)
a: 2 ** 3
print(2 ** 3 ** 2)
if 2 ** 3 > 7 then
print("big")
$
$
`, `@ main || do
  print(2 ** 3)
  a: 2 ** 3
  print(2 ** 3 ** 2)
  if 2 ** 3 > 7 then print("big") $
$
`)
}

func TestFormatNestedElseIsStable(t *testing.T) {
	// Collapsing `else body $` closes the if-chain, so the statements after it
	// must stay at the enclosing block's level on every format pass.
	input := `@ main || do
if a is 1 then
if a is 3 then
print("inner then")
$
else
print("outer else")
$
expected.push("outer else")
if b is 1 then
if b is 2 then
print("inner then")
else
print("inner else")
$
print("after inner")
$
$
`
	want := `@ main || do
  if a is 1 then
    if a is 3 then print("inner then") $
  else print("outer else") $
  expected.push("outer else")
  if b is 1 then
    if b is 2 then
      print("inner then")
    else print("inner else") $
    print("after inner")
  $
$
`
	expectFormat(t, "nested else", input, want)
	if got := FormatSource(want); got != want {
		t.Errorf("nested else formatting is not idempotent:\n--- once ---\n%s\n--- twice ---\n%s", want, got)
	}
}

func TestFormatElifStaysAtIfLevel(t *testing.T) {
	input := `@ main || do
if c is 1 then
if c is 3 then
print("inner then")
$
print("outer then")
elif c is 2 then
print("outer elif")
else
print("outer else")
$
expected.push("outer elif")
$
`
	want := `@ main || do
  if c is 1 then
    if c is 3 then print("inner then") $
    print("outer then")
  elif c is 2 then
    print("outer elif")
  else print("outer else") $
  expected.push("outer elif")
$
`
	expectFormat(t, "elif", input, want)
	if got := FormatSource(want); got != want {
		t.Errorf("elif formatting is not idempotent:\n--- once ---\n%s\n--- twice ---\n%s", want, got)
	}
}

func TestFormatKeepsElseAtIfLevel(t *testing.T) {
	// `else` must not be indented past its `if`, and its short body joins.
	expectFormat(t, "else", `@ f || do
if a then
print("a")
else
print("b")
$
$
`, `@ f || do
  if a then
    print("a")
  else print("b") $
$
`)
}

func TestFormatNormalisesSpacing(t *testing.T) {
	expectFormat(t, "spacing", `@ f || do
x:1
y : 2
z: 3+4
w: a,b
count:array[int]= [1,2]
$
`, `@ f || do
  x: 1
  y: 2
  z: 3 + 4
  w: a, b
  count:array[int]= [1, 2]
$
`)
}

func TestFormatKeepsCompoundAssignments(t *testing.T) {
	expectFormat(t, "compound", `@ f || do
x: 0
x += 1
x -= 2
x *= 3
$
`, `@ f || do
  x: 0
  x += 1
  x -= 2
  x *= 3
$
`)
}

func TestFormatWritesLoopCounterWithoutSpace(t *testing.T) {
	got := FormatSource("@ f || do\nloop i:0 to 2 do\nprint(i)\n$\n$\n")
	if !strings.Contains(got, "loop i:0 to 2 do") {
		t.Errorf("a loop counter keeps its colon tight, got:\n%s", got)
	}
}

func TestFormatPreservesComments(t *testing.T) {
	expectFormat(t, "comments", `? leading comment
@ f || do
? inside the body
x: 1 ? trailing
$
`, `? leading comment
@ f || do
  ? inside the body
  x: 1 ? trailing
$
`)
}

func TestFormatCollapsesBlankRuns(t *testing.T) {
	expectFormat(t, "blank lines", `@ f || do


x: 1



y: 2


$
`, `@ f || do

  x: 1

  y: 2
$
`)
}

func TestFormatDropsLeadingAndTrailingBlankLines(t *testing.T) {
	expectFormat(t, "edges", "\n\n@ f || do\n  x: 1\n$\n\n\n", `@ f || do x: 1 $
`)
}

func TestFormatConvertsTabs(t *testing.T) {
	got := FormatSource("@ f || do\n\tx: 1\n\ty: 2\n$\n")
	if strings.Contains(got, "\t") {
		t.Errorf("tabs must be replaced by spaces, got %q", got)
	}
	if !strings.Contains(got, "  x: 1") || !strings.Contains(got, "  y: 2") {
		t.Errorf("expected two-space indentation, got %q", got)
	}
}

func TestFormatEndsWithSingleNewline(t *testing.T) {
	got := FormatSource("@ f || do\n  x: 1\n$")
	if !strings.HasSuffix(got, "$\n") || strings.HasSuffix(got, "\n\n") {
		t.Errorf("expected exactly one trailing newline, got %q", got)
	}
}

func TestFormatIsIdempotent(t *testing.T) {
	inputs := []string{
		"@ f || do\nif a then\nprint(1)\n$\n$\n",
		"@ f || do\nswitch x do\non 1:\nprint(1)\n$\n$\n",
		"? c\n@ f || do\nx:1\nloop i:0 to 2 do\nprint(i)\n$\n$\n",
		"@ f |a:int| do\nprint(a)\n$\n",
		"@ f || do\nx += 1\ny do array[int]= [1,2]\n$\n",
		"@ get_texture || Texture2D do\nif index < 0 or index >= textures.length then\nreturn Texture2D{id: 0, width: 0, height: 0, mipmaps: 1, format: 0}\n$\n$\n",
		"@ joint_type_name |t:int| string do\n\tswitch t do\n\t\ton BoneJoint.bone_hinge:\n\t\t\treturn \"hinge\";\n\t\t_: return \"fixed\";\n\t$\n$\n",
		"@ f || do\nloop i:0 to 2 do print(i) $\n$\n",
	}
	for _, input := range inputs {
		once := FormatSource(input)
		twice := FormatSource(once)
		if once != twice {
			t.Errorf("formatting is not idempotent:\n--- once ---\n%s\n--- twice ---\n%s", once, twice)
		}
	}
}

func TestFormatKeepsStringsIntact(t *testing.T) {
	// Spacing rules must not reach inside string literals.
	got := FormatSource("@ f || do\n  a: \"x  ,  y\"\n  b: f\"{a}+{a}\"\n$\n")
	if !strings.Contains(got, `"x  ,  y"`) {
		t.Errorf("a string literal was rewritten, got:\n%s", got)
	}
	if !strings.Contains(got, `f"{a}+{a}"`) {
		t.Errorf("an f-string was rewritten, got:\n%s", got)
	}
}

func TestFormatKeepsCommentTextIntact(t *testing.T) {
	got := FormatSource("@ f || do\n  ? keep   this   spacing\n$\n")
	if !strings.Contains(got, "? keep   this   spacing") {
		t.Errorf("comment text was rewritten, got:\n%s", got)
	}
}

func TestFormatContractDefaultBody(t *testing.T) {
	expectFormat(t, "contract default", `program p
contract C:
note || string:
return "default"
$
value |x:int| int:
return x
$
$
@ main || do
c: C
$
`, `program p
contract C:
  note || string do
    return "default"
  $
  value |x:int| int do
    return x
  $
$
@ main || do c: C $
`)
}

func TestFormatPointerReceiver(t *testing.T) {
	expectFormat(t, "pointer receiver", `program p
struct Counter:
n: int
$
@ (c Counter*) inc || void do
c.n = c.n + 1
$
`, `program p
struct Counter:
  n: int
$
@ (c Counter*) inc || do c.n = c.n + 1 $
`)
}

func TestFormatUserIfExample(t *testing.T) {
	// The inline form is 117 columns at this indentation, under the 120 limit.
	expectFormat(t, "user if example", `@ get_texture || Texture2D do
	if index < 0 or index >= textures.length then
		return Texture2D{id: 0, width: 0, height: 0, mipmaps: 1, format: 0}
	$
$
`, `@ get_texture || Texture2D do
  if index < 0 or index >= textures.length then return Texture2D{id: 0, width: 0, height: 0, mipmaps: 1, format: 0} $
$
`)
}

func TestFormatPreservesSemicolonInInlinedBody(t *testing.T) {
	got := FormatSource("@ f || do\nswitch x do\non 1:\nreturn \"one\";\n$\n$\n")
	if !strings.Contains(got, `on 1: return "one";`) {
		t.Errorf("the body's semicolon should be preserved, got:\n%s", got)
	}
}

func TestFormatCustomIndent(t *testing.T) {
	options := DefaultFormatOptions()
	options.Indent = "    "
	got := FormatSourceWithOptions("@ f || do\n\tif a then\n\t\treturn 1\n\t$\n$\n", options)
	if !strings.Contains(got, "    if a then return 1 $") {
		t.Errorf("custom indent was not used, got:\n%s", got)
	}
}

func TestFormatPreservesBlockComments(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "inline between statements",
			src:  "? keep\n@ f |x:int| do /? explain ?/ print(x) $\n$\n",
		},
		{
			name: "multiline",
			src:  "@ f || do\n  /? first line\n  second line ?/\n  print(x)\n$\n",
		},
		{
			name: "inline body statement",
			src:  "@ f || do\n  print(x) /? note ?/ print(y)\n$\n",
		},
		{
			name: "delimiters inside string",
			src:  "print(\"/? not a comment ?/\") /? real ?/ print(y)\n",
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got := FormatSource(tt.src)
			if got != tt.src {
				t.Fatalf("block comment was rewritten:\n--- want ---\n%s\n--- got ---\n%s", tt.src, got)
			}
			if again := FormatSource(got); again != got {
				t.Fatalf("formatting is not idempotent:\n%s", again)
			}
		})
	}
}

func TestFormatGroupsSameTypeConstants(t *testing.T) {
	expectFormat(t, "constant groups", `program p
HEART_ICON_SIZE::int= 32
ARROW_ICON_SIZE::int= 40
HEART_ICON_SIZE_HAND::int= 16
ARROW_ICON_SIZE_HAND::int= 16
@ main || do
  print(HEART_ICON_SIZE)
$
`, `program p
(HEART_ICON_SIZE = 32, ARROW_ICON_SIZE = 40, HEART_ICON_SIZE_HAND, ARROW_ICON_SIZE_HAND)::int = 16
@ main || do print(HEART_ICON_SIZE) $
`)
}

func TestFormatCanonicalisesGroupedConstant(t *testing.T) {
	expectFormat(t, "grouped constant canonical", `program p
(A=1,B=1,C=2)::int
(D, E)::float = 0.5
@ main || do
  print(A)
$
`, `program p
(A, B, C = 2)::int = 1
(D, E)::float = 0.5
@ main || do print(A) $
`)
}

func TestFormatHoistsCommentsAboveGroupedConstants(t *testing.T) {
	expectFormat(t, "commented constants group with hoisted comments", `program p
HAND_Y_OFFSET_RATIO::float= 0.75 ? Cards appear at 75% down screen
HAND_CARD_SPACING::float= 133.0
A::int= 1 ? first
B::int= 1 ? second
@ main || do
  print(A)
$
`, `program p
? Cards appear at 75% down screen
(HAND_Y_OFFSET_RATIO = 0.75, HAND_CARD_SPACING = 133.0)::float
? first
? second
(A, B)::int = 1
@ main || do print(A) $
`)
}

func TestFormatWrapsWideGroupedConstant(t *testing.T) {
	in := `program p
(FIRST_CONSTANT_NAME_LONG = 123, SECOND_CONSTANT_NAME_LONG = 456, THIRD_CONSTANT_NAME_LONG = 789, FOURTH_CONSTANT_NAME_LONG = 101, FIFTH_CONSTANT_NAME_LONG = 202, SIXTH_CONSTANT_NAME_LONG = 303)::int
@ main || do
  print(FIRST_CONSTANT_NAME_LONG)
$
`
	once := FormatSource(in)
	assertFormatWidth(t, once)
	if !strings.Contains(once, ",\n  ") {
		t.Errorf("wide constant group was not wrapped:\n%s", once)
	}
	if strings.Contains(once, ":=") {
		t.Errorf("wrapped constant values were rewritten as tuple assignments:\n%s", once)
	}
	if twice := FormatSource(once); twice != once {
		t.Fatalf("formatting is not idempotent\n--- once ---\n%s\n--- twice ---\n%s", once, twice)
	}
}

func TestFormatDoesNotGroupConstantsWithIsListValues(t *testing.T) {
	expectFormat(t, "is-list constants stay separate", `program p
A::bool= 1 is 1, 2
B::bool= 3 is 3, 4
@ main || do
  print(A)
$
`, `program p
A::bool = 1 is 1, 2
B::bool = 3 is 3, 4
@ main || do print(A) $
`)
}

func TestFormatStructGroupingKeepsLineComments(t *testing.T) {
	// Trailing `?` comments used to block grouping entirely. They now ride
	// along as inline `/? ?/` blocks on the joined line.
	input := `program p

struct ShaderSettings:
  use_crt_shader:int ? 0=off, 1=on for game layer
  use_crt_ui_shader:int ? 0=off, 1=on for UI layer
  use_wobble_shader:int ? 0=off, 1=on for card wobble effect
$
`
	// The three-field join is 162 columns, over the 120 default: the first
	// two join with their comments preserved and the third stays split
	// rather than dropping documentation.
	want := `program p

struct ShaderSettings:
  (use_crt_shader /? 0=off, 1=on for game layer ?/, use_crt_ui_shader /? 0=off, 1=on for UI layer ?/): int
  use_wobble_shader:int ? 0=off, 1=on for card wobble effect
$
`
	expectFormat(t, "struct grouping keeps comments", input, want)

	// Idempotent: the joined line with inline comments is left alone.
	got := FormatSource(want)
	if got != want {
		t.Errorf("struct grouping with comments not idempotent:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestFormatStructGroupingFitsAllWithComments(t *testing.T) {
	input := `program p

struct S:
  a:int ? first
  b:int ? second
$
`
	want := `program p

struct S:
  (a /? first ?/, b /? second ?/): int
$
`
	expectFormat(t, "struct grouping all commented", input, want)
	if twice := FormatSource(want); twice != want {
		t.Errorf("grouped comments not idempotent:\n--- got ---\n%s\n--- want ---\n%s", twice, want)
	}
	// The joined line must still parse: block comments are stripped before
	// parsing, so it reads as a plain group.
	ast := Parse(Tokenize(want))
	if ast == nil || ast.Type != NODE_PROGRAM {
		t.Fatalf("joined group with inline comments does not parse")
	}
}

func TestFormatStructGroupingCommentWithBlockCloseStaysSplit(t *testing.T) {
	// A comment containing ?/ cannot be wrapped in an inline block comment,
	// so the fields stay on their own lines with docs intact.
	input := `program p

struct S:
  a:int ? ratio a?/b here
  b:int ? plain
$
`
	got := FormatSource(input)
	if got != input {
		t.Errorf("unsafe comment changed:\n--- got ---\n%s\n--- want ---\n%s", got, input)
	}
}

func TestFormatStructGroupingTernaryDefaultWithComment(t *testing.T) {
	// `??` is the ternary operator, not a comment start: the default must
	// survive grouping verbatim.
	input := `program p

struct S:
  a:int = x ?? y ? fallback pick
  b:int = x ?? y
$
`
	want := `program p

struct S:
  (a /? fallback pick ?/, b): int = x ?? y
$
`
	expectFormat(t, "struct grouping ternary default", input, want)
	if twice := FormatSource(want); twice != want {
		t.Errorf("ternary group not idempotent:\n--- got ---\n%s\n--- want ---\n%s", twice, want)
	}
}

func TestFormatLocalGroupingKeepsLineComments(t *testing.T) {
	input := `program p

@ main || do
  w:int = 10 ? width
  h:int = 10 ? height
$
`
	want := `program p

@ main || do
  (w /? width ?/, h /? height ?/): int = 10
$
`
	expectFormat(t, "local grouping keeps comments", input, want)
	if twice := FormatSource(want); twice != want {
		t.Errorf("local group with comments not idempotent:\n--- got ---\n%s\n--- want ---\n%s", twice, want)
	}
}
