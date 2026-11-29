package ahoy

import (
	"strings"
	"testing"
)

func parseGroupingSource(t *testing.T, src string) (*ASTNode, []ParseError) {
	t.Helper()
	ast, errs := ParseSyntaxWithPath(Tokenize(src), "test.ahoy")
	if ast == nil {
		t.Fatalf("no AST: %v", errs)
	}
	return ast, errs
}

func findNamedNode(n *ASTNode, nodeType NodeType, name string) *ASTNode {
	if n == nil {
		return nil
	}
	if n.Type == nodeType && n.Value == name {
		return n
	}
	for _, child := range n.Children {
		if found := findNamedNode(child, nodeType, name); found != nil {
			return found
		}
	}
	return nil
}

func TestGroupedStructFieldsExpandWithSharedType(t *testing.T) {
	src := `program p
struct G:
  (bname, state): string
  (has_dt, has_ev, has_sig): int
  (dtname, evname, fret): string
$
@ main || do
  g: G = G{}
$
`
	ast, errs := parseGroupingSource(t, src)
	if len(errs) != 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	g := findNamedNode(ast, NODE_STRUCT_DECLARATION, "G")
	if g == nil {
		t.Fatal("struct G not found")
	}
	if len(g.Children) != 8 {
		t.Fatalf("struct has %d fields, want 8", len(g.Children))
	}
	want := []struct {
		name string
		typ  string
	}{
		{"bname", "string"}, {"state", "string"},
		{"has_dt", "int"}, {"has_ev", "int"}, {"has_sig", "int"},
		{"dtname", "string"}, {"evname", "string"}, {"fret", "string"},
	}
	for i, w := range want {
		if g.Children[i].Value != w.name || g.Children[i].DataType != w.typ {
			t.Errorf("field %d = %s:%s, want %s:%s", i, g.Children[i].Value, g.Children[i].DataType, w.name, w.typ)
		}
	}
}

func TestGroupedStructFieldsDefaults(t *testing.T) {
	src := `program p
struct F:
  (a, b, c): int = 0
  (x = 1.5, y = 2.5): float
$
@ main || do
  f: F = F{}
$
`
	ast, errs := parseGroupingSource(t, src)
	if len(errs) != 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	f := findNamedNode(ast, NODE_STRUCT_DECLARATION, "F")
	if f == nil {
		t.Fatal("struct F not found")
	}
	if len(f.Children) != 5 {
		t.Fatalf("struct has %d fields, want 5", len(f.Children))
	}
	for _, name := range []string{"a", "b", "c"} {
		field := findNamedNode(f, NODE_IDENTIFIER, name)
		if field == nil || field.DefaultValue == nil || field.DefaultValue.Value != "0" {
			t.Errorf("%s default = %+v, want 0", name, field)
		}
	}
	for name, want := range map[string]string{"x": "1.5", "y": "2.5"} {
		field := findNamedNode(f, NODE_IDENTIFIER, name)
		if field == nil || field.DefaultValue == nil || field.DefaultValue.Value != want {
			t.Errorf("%s default = %+v, want %s", name, field, want)
		}
	}
}

func TestGroupedStructStaticFields(t *testing.T) {
	src := `program p
struct S:
  (#shared, #count): int = 3
  (#label = "x", #note = "y"): string
  (#mixed, local): float = 1.5
$
@ main || do
  s: S = S{local: 2.0}
$
`
	ast, errs := parseGroupingSource(t, src)
	if len(errs) != 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	s := findNamedNode(ast, NODE_STRUCT_DECLARATION, "S")
	if s == nil || len(s.Children) != 6 {
		t.Fatalf("struct S fields = %+v", s)
	}
	wantStatic := []bool{true, true, true, true, true, false}
	for i, want := range wantStatic {
		if got := s.Children[i].IsStatic; got != want {
			t.Errorf("field %q static = %v, want %v", s.Children[i].Value, got, want)
		}
	}
	for i, want := range []string{"3", "3", "x", "y", "1.5", "1.5"} {
		if s.Children[i].DefaultValue == nil || s.Children[i].DefaultValue.Value != want {
			t.Errorf("field %q default = %+v, want %s", s.Children[i].Value, s.Children[i].DefaultValue, want)
		}
	}
}

func TestGroupedStructStaticFieldNeedsName(t *testing.T) {
	_, errs := parseGroupingSource(t, `program p
struct Bad:
  (#a, #): int = 1
$
@ main || do
  x: int = 1
$
`)
	if !hasParseError(errs, "Expected a struct field name inside the group") {
		t.Fatalf("missing static-field-name diagnostic: %v", errs)
	}
}

func TestGroupedStructFieldsRejectBareNameList(t *testing.T) {
	_, errs := parseGroupingSource(t, `program p
struct Bad:
  bname, state: string
$
@ main || do
  x: int = 1
$
`)
	if !hasParseError(errs, "struct field 'bname' has no type") {
		t.Fatalf("missing grouped-field diagnostic: %v", errs)
	}
	if !hasParseError(errs, "did you mean a group") {
		t.Fatalf("missing group suggestion: %v", errs)
	}
}

func TestGroupedStructFieldsIdentifierDefault(t *testing.T) {
	ast, errs := parseGroupingSource(t, `program p
struct C:
  (a, b): int = TINT_WHITE
$
@ main || do
  c: C = C{}
$
`)
	if len(errs) != 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	c := findNamedNode(ast, NODE_STRUCT_DECLARATION, "C")
	if c == nil || len(c.Children) != 2 {
		t.Fatalf("struct C fields = %+v", c)
	}
	for _, field := range c.Children {
		if field.DefaultValue == nil || field.DefaultValue.Type != NODE_IDENTIFIER || field.DefaultValue.Value != "TINT_WHITE" {
			t.Errorf("%s default = %+v, want identifier TINT_WHITE", field.Value, field.DefaultValue)
		}
	}
}

func TestGroupedTupleDefaultRejected(t *testing.T) {
	_, errs := parseGroupingSource(t, `program p
struct Bad:
  (a, b): int = (1, 2)
$
@ main || do
  x: int = 1
$
`)
	if !hasParseError(errs, "Tuple defaults for grouped struct fields were removed") {
		t.Fatalf("missing tuple-default diagnostic: %v", errs)
	}
}

func TestGroupedStructMixedDefaults(t *testing.T) {
	ast, errs := parseGroupingSource(t, `program p
struct S:
  (a = 1, b, c = 2): int
$
@ main || do
  s: S = S{}
$
`)
	if len(errs) != 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	s := findNamedNode(ast, NODE_STRUCT_DECLARATION, "S")
	if s == nil || len(s.Children) != 3 {
		t.Fatalf("struct S fields = %+v", s)
	}
	if s.Children[0].DefaultValue == nil || s.Children[0].DefaultValue.Value != "1" {
		t.Errorf("a default = %+v, want 1", s.Children[0].DefaultValue)
	}
	if s.Children[1].DefaultValue != nil {
		t.Errorf("b default = %+v, want none (zero value)", s.Children[1].DefaultValue)
	}
	if s.Children[2].DefaultValue == nil || s.Children[2].DefaultValue.Value != "2" {
		t.Errorf("c default = %+v, want 2", s.Children[2].DefaultValue)
	}
}

func TestGroupedStructBaseAndOverrideDefaults(t *testing.T) {
	ast, errs := parseGroupingSource(t, `program p
struct S:
  (a, b, c = 2): int = 3
$
@ main || do
  s: S = S{}
$
`)
	if len(errs) != 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	s := findNamedNode(ast, NODE_STRUCT_DECLARATION, "S")
	if s == nil || len(s.Children) != 3 {
		t.Fatalf("struct S fields = %+v", s)
	}
	for i, want := range []string{"3", "3", "2"} {
		if s.Children[i].DefaultValue == nil || s.Children[i].DefaultValue.Value != want {
			t.Errorf("field %d default = %+v, want %s", i, s.Children[i].DefaultValue, want)
		}
	}
}

func TestGroupedParamsOutsideTypeAndDefaults(t *testing.T) {
	src := `program p
@ f |(a, b):string, (x, y):int = 3, (m = 1.0, n = 2.0):float| void do
  print(a)
$
@ main || do
  f("a", "b", 1, 2, 1.0, 2.0)
$
`
	ast, errs := parseGroupingSource(t, src)
	if len(errs) != 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	fn := findNamedNode(ast, NODE_FUNCTION, "f")
	if fn == nil || len(fn.Children) < 1 {
		t.Fatal("function f not found")
	}
	params := fn.Children[0]
	if len(params.Children) != 6 {
		t.Fatalf("function has %d params, want 6", len(params.Children))
	}
	wantNames := []string{"a", "b", "x", "y", "m", "n"}
	wantTypes := []string{"string", "string", "int", "int", "float", "float"}
	for i := range wantNames {
		p := params.Children[i]
		if p.Value != wantNames[i] || p.DataType != wantTypes[i] {
			t.Errorf("param %d = %s:%s, want %s:%s", i, p.Value, p.DataType, wantNames[i], wantTypes[i])
		}
	}
	if params.Children[2].DefaultValue == nil || params.Children[2].DefaultValue.Value != "3" {
		t.Errorf("x default = %+v, want 3", params.Children[2].DefaultValue)
	}
	if params.Children[3].DefaultValue == nil || params.Children[3].DefaultValue.Value != "3" {
		t.Errorf("y default = %+v, want 3", params.Children[3].DefaultValue)
	}
	if params.Children[4].DefaultValue == nil || params.Children[4].DefaultValue.Value != "1.0" {
		t.Errorf("m default = %+v, want 1.0", params.Children[4].DefaultValue)
	}
	if params.Children[5].DefaultValue == nil || params.Children[5].DefaultValue.Value != "2.0" {
		t.Errorf("n default = %+v, want 2.0", params.Children[5].DefaultValue)
	}
}

func TestGroupedParamTupleDefaultRejected(t *testing.T) {
	_, errs := parseGroupingSource(t, `program p
@ f |(a, b):int = (1, 2)| void do
  print(a)
$
@ main || do
  f(1, 2)
$
`)
	if !hasParseError(errs, "Tuple defaults for grouped parameters were removed") {
		t.Fatalf("missing tuple-default diagnostic: %v", errs)
	}
}

func TestGroupedParamMixedDefaultsRequireTrailingDefaults(t *testing.T) {
	_, errs := parseGroupingSource(t, `program p
@ f |(a = 1, b, c = 2):int| void do
  print(a)
$
@ main || do
  f(1, 2)
$
`)
	if !hasParseError(errs, "Required parameter 'b' cannot follow default parameters") {
		t.Fatalf("missing required-after-default diagnostic: %v", errs)
	}
}

func TestGroupedParamMixedDefaultsWithBase(t *testing.T) {
	ast, errs := parseGroupingSource(t, `program p
@ f |(a = 1, b, c = 2):int = 3| void do
  print(a)
$
@ main || do
  f()
$
`)
	if len(errs) != 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	fn := findNamedNode(ast, NODE_FUNCTION, "f")
	if fn == nil || len(fn.Children) < 1 {
		t.Fatal("function f not found")
	}
	params := fn.Children[0]
	for i, want := range []string{"1", "3", "2"} {
		if params.Children[i].DefaultValue == nil || params.Children[i].DefaultValue.Value != want {
			t.Errorf("param %d default = %+v, want %s", i, params.Children[i].DefaultValue, want)
		}
	}
}

func TestGroupedParamsLegacyInsideTypeIsRejected(t *testing.T) {
	_, errs := parseGroupingSource(t, `program p
@ f |(a, b:int)| void do
  print(a)
$
@ main || do
  f(1, 2)
$
`)
	if !hasParseError(errs, "Grouped parameter type must follow the closing ')'") {
		t.Fatalf("legacy grouped params were not rejected: %v", errs)
	}
}

func hasParseError(errs []ParseError, needle string) bool {
	for _, err := range errs {
		if strings.Contains(err.Message, needle) {
			return true
		}
	}
	return false
}

func firstNodeOfType(n *ASTNode, nodeType NodeType) *ASTNode {
	if n == nil {
		return nil
	}
	if n.Type == nodeType {
		return n
	}
	for _, child := range n.Children {
		if found := firstNodeOfType(child, nodeType); found != nil {
			return found
		}
	}
	return nil
}

func TestGroupedLocalDeclarationExpands(t *testing.T) {
	ast, errs := parseGroupingSource(t, `program p
@ main || do
  (wx, wy, ws = 1.0, wrotx): float = 0.0
$
`)
	if len(errs) != 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	group := firstNodeOfType(ast, NODE_GROUPED_LOCAL_DECLARATION)
	if group == nil {
		t.Fatal("grouped local declaration not found")
	}
	if !group.IsGroupedScalar() {
		t.Fatal("group with scalar initializer not marked GroupedScalar")
	}
	if group.DataType != "float" {
		t.Fatalf("group type = %q, want float", group.DataType)
	}
	if len(group.Children) != 4 {
		t.Fatalf("group has %d declarations, want 4", len(group.Children))
	}
	wantNames := []string{"wx", "wy", "ws", "wrotx"}
	wantValues := []string{"0.0", "0.0", "1.0", "0.0"}
	for i, child := range group.Children {
		if child.Type != NODE_VARIABLE_DECLARATION {
			t.Errorf("child %d type = %v, want variable declaration", i, child.Type)
		}
		if child.Value != wantNames[i] {
			t.Errorf("child %d name = %q, want %q", i, child.Value, wantNames[i])
		}
		if child.DataType != "float" {
			t.Errorf("child %d type = %q, want float", i, child.DataType)
		}
		if len(child.Children) != 1 || child.Children[0].Value != wantValues[i] {
			t.Errorf("child %d initializer = %+v, want %s", i, child.Children, wantValues[i])
		}
	}
}

func TestGroupedLocalPerNameInitializers(t *testing.T) {
	ast, errs := parseGroupingSource(t, `program p
@ main || do
  (a = 1, b = 2, c = 3): int
  (x, y, z = 2): int = 3
$
`)
	if len(errs) != 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	groups := []*ASTNode{}
	var walk func(*ASTNode)
	walk = func(n *ASTNode) {
		if n == nil {
			return
		}
		if n.Type == NODE_GROUPED_LOCAL_DECLARATION {
			groups = append(groups, n)
		}
		for _, child := range n.Children {
			walk(child)
		}
	}
	walk(ast)
	if len(groups) != 2 {
		t.Fatalf("found %d groups, want 2", len(groups))
	}
	if groups[0].IsGroupedScalar() {
		t.Error("per-name group should not be marked GroupedScalar")
	}
	for i, want := range []string{"1", "2", "3"} {
		if groups[0].Children[i].Children[0].Value != want {
			t.Errorf("per-name child %d initializer = %s, want %s", i, groups[0].Children[i].Children[0].Value, want)
		}
	}
	if !groups[1].IsGroupedScalar() {
		t.Error("base+override group should be marked GroupedScalar")
	}
	for i, want := range []string{"3", "3", "2"} {
		if groups[1].Children[i].Children[0].Value != want {
			t.Errorf("base child %d initializer = %s, want %s", i, groups[1].Children[i].Children[0].Value, want)
		}
	}
}

func TestGroupedLocalMissingInitializerRejected(t *testing.T) {
	_, errs := parseGroupingSource(t, `program p
@ main || do
  (x = 1.0, y): float
$
`)
	if !hasParseError(errs, "has no initializer") {
		t.Fatalf("missing missing-initializer diagnostic: %v", errs)
	}
}

func TestGroupedLocalNoInitializersRejected(t *testing.T) {
	_, errs := parseGroupingSource(t, `program p
@ main || do
  (x, y): float
$
`)
	if !hasParseError(errs, "has no initializer") {
		t.Fatalf("missing no-initializer diagnostic: %v", errs)
	}
}

func TestGroupedLocalTupleInitializerRejected(t *testing.T) {
	_, errs := parseGroupingSource(t, `program p
@ main || do
  (x, y): float = (1.0, 2.0)
$
`)
	if !hasParseError(errs, "Tuple initializers are not supported") {
		t.Fatalf("missing tuple-initializer diagnostic: %v", errs)
	}
}

func TestGroupedLocalOutsideFunctionRejected(t *testing.T) {
	_, errs := parseGroupingSource(t, `program p
(x, y): float = 0.0
@ main || do
  print(eps)
$
`)
	if !hasParseError(errs, "only allowed inside a function") {
		t.Fatalf("missing global-scope diagnostic: %v", errs)
	}
}

func TestGroupedLocalDuplicateRejected(t *testing.T) {
	_, errs := parseGroupingSource(t, `program p
@ main || do
  (a, a): int = 0
$
`)
	if !hasParseError(errs, "listed twice") {
		t.Fatalf("missing duplicate-name diagnostic: %v", errs)
	}
}

func TestGroupedLocalComplexTypes(t *testing.T) {
	ast, errs := parseGroupingSource(t, `program p
@ main || do
  (a, b): array[array[int]] = []
  (c, d): dict<string,int> = <"k": 1>
  (e, f): int* = null
$
`)
	if len(errs) != 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	got := []string{}
	var walk func(*ASTNode)
	walk = func(n *ASTNode) {
		if n == nil {
			return
		}
		if n.Type == NODE_GROUPED_LOCAL_DECLARATION {
			got = append(got, n.DataType)
		}
		for _, child := range n.Children {
			walk(child)
		}
	}
	walk(ast)
	want := []string{"array[array[int]]", "dict<string,int>", "int*"}
	if len(got) != len(want) {
		t.Fatalf("group types = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("group %d type = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestGroupedLocalMultiReturnRejected(t *testing.T) {
	_, errs := ParseLint(Tokenize(`program p
@ two || int, int do
  return 1, 2
$
@ main || do
  (a, b): int = two()
$
`))
	if !hasParseError(errs, "grouped declaration initializes each name from one value") {
		t.Fatalf("missing grouped multi-return diagnostic: %v", errs)
	}
}
