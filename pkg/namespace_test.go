package ahoy

import (
	"strings"
	"testing"
)

func parseNamespaceFile(t *testing.T, src string) *ASTNode {
	t.Helper()
	ast := Parse(Tokenize(src))
	if ast == nil {
		t.Fatal("parse returned nil")
	}
	return ast
}

func findTop(ast *ASTNode, typ NodeType, value string) *ASTNode {
	for _, ch := range ast.Children {
		if ch != nil && ch.Type == typ && (value == "" || ch.Value == value) {
			return ch
		}
	}
	return nil
}

func findDeep(ast *ASTNode, typ NodeType, value string) *ASTNode {
	if ast == nil {
		return nil
	}
	if ast.Type == typ && (value == "" || ast.Value == value) {
		return ast
	}
	for _, ch := range ast.Children {
		if got := findDeep(ch, typ, value); got != nil {
			return got
		}
	}
	return nil
}

func TestNamespaceParses(t *testing.T) {
	ast := parseNamespaceFile(t, "program p\nnamespace combat\n@ hit |a:int| do\n  print(a)\n$\n")
	decl := findTop(ast, NODE_NAMESPACE_DECLARATION, "combat")
	if decl == nil {
		t.Fatal("namespace declaration not parsed")
	}
	if fn := findTop(ast, NODE_FUNCTION, "hit"); fn == nil {
		t.Fatal("function after namespace not parsed")
	}
}

func TestNamespaceCrossFileResolution(t *testing.T) {
	a := parseNamespaceFile(t, "program p\nnamespace combat\n@ hit |a:int| do\n  print(a)\n$\n")
	b := parseNamespaceFile(t, "program p\n@ hit || do\n  print(0)\n$\n@ main || do\n  hit()\n  combat.hit(1)\n$\n")
	diags := NormalizeNamespaces([]*ASTNode{a, b})
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if fn := findTop(a, NODE_FUNCTION, "combat__hit"); fn == nil {
		t.Fatal("namespaced declaration not mangled")
	}
	if findTop(a, NODE_NAMESPACE_DECLARATION, "") != nil {
		t.Fatal("namespace declaration should be consumed")
	}
	if findTop(b, NODE_FUNCTION, "hit") == nil {
		t.Fatal("global hit should keep its name")
	}
	mainFn := findTop(b, NODE_FUNCTION, "main")
	if findDeep(mainFn, NODE_CALL, "hit") == nil {
		t.Fatal("bare hit in a non-namespaced file should stay global")
	}
	if findDeep(mainFn, NODE_CALL, "combat__hit") == nil {
		t.Fatal("combat.hit should resolve to combat__hit")
	}
	if findDeep(mainFn, NODE_METHOD_CALL, "hit") != nil {
		t.Fatal("qualified call should be flattened")
	}
}

func TestNamespaceShadowsWithinNamespace(t *testing.T) {
	a := parseNamespaceFile(t, "program p\nnamespace combat\n@ hit || do\n  print(1)\n$\n@ attack_now || do\n  hit()\n$\n")
	b := parseNamespaceFile(t, "program p\n@ hit || do\n  print(0)\n$\n")
	diags := NormalizeNamespaces([]*ASTNode{a, b})
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	use := findTop(a, NODE_FUNCTION, "combat__attack_now")
	if findDeep(use, NODE_CALL, "combat__hit") == nil {
		t.Fatal("bare call inside the namespace should shadow the global")
	}
}

func TestNamespaceDistinctNamespacesCoexist(t *testing.T) {
	a := parseNamespaceFile(t, "program p\nnamespace combat\n@ hit || do\n  print(1)\n$\n")
	b := parseNamespaceFile(t, "program p\nnamespace magic\n@ hit || do\n  print(2)\n$\n")
	diags := NormalizeNamespaces([]*ASTNode{a, b})
	if len(diags) != 0 {
		t.Fatalf("same member name in different namespaces should coexist: %v", diags)
	}
	if findTop(a, NODE_FUNCTION, "combat__hit") == nil || findTop(b, NODE_FUNCTION, "magic__hit") == nil {
		t.Fatal("distinct mangled names expected")
	}
}

func TestNamespaceDuplicateDiagnostic(t *testing.T) {
	a := parseNamespaceFile(t, "program p\nnamespace combat\n@ hit || do\n  print(1)\n$\n")
	b := parseNamespaceFile(t, "program p\nnamespace combat\n@ hit || do\n  print(2)\n$\n")
	diags := NormalizeNamespaces([]*ASTNode{a, b})
	if len(diags) != 1 {
		t.Fatalf("want one duplicate diagnostic, got %v", diags)
	}
	if got := diags[0].Message; len(got) == 0 || !strings.Contains(got, "combat.hit") {
		t.Fatalf("diagnostic should name combat.hit, got %q", got)
	}
}

func TestNamespaceIdempotent(t *testing.T) {
	a := parseNamespaceFile(t, "program p\nnamespace combat\n@ hit || do\n  print(1)\n$\n@ attack_now || do\n  combat.hit()\n$\n")
	diags := NormalizeNamespaces([]*ASTNode{a})
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	diags = NormalizeNamespaces([]*ASTNode{a})
	if len(diags) != 0 {
		t.Fatalf("second pass should be clean: %v", diags)
	}
	fn := findTop(a, NODE_FUNCTION, "combat__hit")
	if fn == nil {
		t.Fatal("declaration lost after second pass")
	}
	if fn.Value != "combat__hit" {
		t.Fatalf("name double-mangled: %s", fn.Value)
	}
}

func TestNamespaceStructEnumConstant(t *testing.T) {
	a := parseNamespaceFile(t, `program p
namespace combat
struct Hero:
  hp: int = 0
$
enum Mode:
  0 mode_idle
  1 mode_run
$
MAX_HP:: int = 10
$
@ (self Hero) draw || do
  print(self.hp)
$
`)
	b := parseNamespaceFile(t, `program p
@ main || do
  h: Hero = Hero{hp: 3}
  m: Mode = Mode.mode_run
  xs: array[Hero] = []
  xs.push(h)
  print(MAX_HP)
  print(combat.MAX_HP)
  print(combat.Mode.mode_run)
  print(m, xs.length)
$
`)
	diags := NormalizeNamespaces([]*ASTNode{a, b})
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if findTop(a, NODE_STRUCT_DECLARATION, "combat__Hero") == nil {
		t.Fatal("struct not mangled")
	}
	if findTop(a, NODE_ENUM_DECLARATION, "combat__Mode") == nil {
		t.Fatal("enum not mangled")
	}
	if findTop(a, NODE_CONSTANT_DECLARATION, "combat__MAX_HP") == nil {
		t.Fatal("constant not mangled")
	}
	mainFn := findTop(b, NODE_FUNCTION, "main")
	if mainFn == nil {
		t.Fatal("main missing")
	}
	var hDecl *ASTNode
	for _, c := range mainFn.Children {
		if c != nil && c.Type == NODE_BLOCK {
			for _, st := range c.Children {
				if st != nil && st.Type == NODE_VARIABLE_DECLARATION && st.Value == "h" {
					hDecl = st
				}
			}
		}
	}
	if hDecl == nil {
		t.Fatal("h declaration missing")
	}
	if hDecl.DataType != "combat__Hero" {
		t.Fatalf("variable type not rewritten: %q", hDecl.DataType)
	}
	if len(hDecl.Children) == 0 || hDecl.Children[0].Value != "combat__Hero" {
		t.Fatal("object literal not rewritten")
	}
	if findDeep(mainFn, NODE_IDENTIFIER, "combat__MAX_HP") == nil {
		t.Fatal("qualified constant not collapsed")
	}
	if findDeep(mainFn, NODE_IDENTIFIER, "combat__Mode") == nil {
		t.Fatal("qualified enum not rewritten")
	}
	// the method follows its receiver
	draw := findTop(a, NODE_FUNCTION, "combat_Hero_draw")
	if draw == nil {
		t.Fatal("method not renamed with receiver")
	}
	if draw.Method == nil || draw.Method.Receiver != "combat__Hero" {
		t.Fatalf("method receiver not rewritten: %+v", draw.Method)
	}
}

func TestNamespaceTypeDuplicateAndAmbiguity(t *testing.T) {
	a := parseNamespaceFile(t, "program p\nnamespace combat\nstruct Hero:\n  hp: int = 0\n$\n")
	b := parseNamespaceFile(t, "program p\nnamespace combat\nstruct Hero:\n  hp: int = 1\n$\n")
	diags := NormalizeNamespaces([]*ASTNode{a, b})
	if len(diags) != 1 || diags[0].Severity == "warning" {
		t.Fatalf("want one duplicate error, got %v", diags)
	}

	// Two namespaces may declare the same type name. Referencing it from a
	// file with no namespace is the only ambiguous case.
	c := parseNamespaceFile(t, "program p\nnamespace combat\nstruct Hero:\n  hp: int = 0\n$\n")
	d := parseNamespaceFile(t, "program p\nnamespace magic\nstruct Hero:\n  hp: int = 1\n$\n")
	diags = NormalizeNamespaces([]*ASTNode{c, d})
	if len(diags) != 0 {
		t.Fatalf("same name in two namespaces should be silent until referenced: %v", diags)
	}
	// fresh copies: the declarations above were consumed by the first pass
	c2 := parseNamespaceFile(t, "program p\nnamespace combat\nstruct Hero:\n  hp: int = 0\n$\n")
	d2 := parseNamespaceFile(t, "program p\nnamespace magic\nstruct Hero:\n  hp: int = 1\n$\n")
	e := parseNamespaceFile(t, "program p\n@ main || do\n  h: Hero = Hero{hp: 1}\n  print(h.hp)\n$\n")
	diags = NormalizeNamespaces([]*ASTNode{c2, d2, e})
	if len(diags) == 0 {
		t.Fatal("an unqualified ambiguous reference should be reported")
	}
	found := false
	for _, dg := range diags {
		if strings.Contains(dg.Message, "more than one namespace") {
			found = true
		}
	}
	if !found {
		t.Fatalf("want ambiguity diagnostics, got %v", diags)
	}
}

func TestNamespaceSameNamePrefersOwnNamespace(t *testing.T) {
	a := parseNamespaceFile(t, "program p\nnamespace combat\nstruct Hero:\n  hp: int = 0\n$\n@ make || Hero do\n  return Hero{hp: 1}\n$\n")
	b := parseNamespaceFile(t, "program p\nnamespace magic\nstruct Hero:\n  mp: int = 0\n$\n@ make || Hero do\n  return Hero{mp: 2}\n$\n")
	diags := NormalizeNamespaces([]*ASTNode{a, b})
	if len(diags) != 0 {
		t.Fatalf("own-namespace references should resolve without diagnostics: %v", diags)
	}
	if findTop(a, NODE_STRUCT_DECLARATION, "combat__Hero") == nil || findTop(b, NODE_STRUCT_DECLARATION, "magic__Hero") == nil {
		t.Fatal("both declarations should be mangled")
	}
	mkA := findTop(a, NODE_FUNCTION, "combat__make")
	if mkA == nil || mkA.DataType != "combat__Hero" {
		t.Fatalf("combat return type should prefer its own Hero: %+v", mkA)
	}
	litA := findDeep(mkA, NODE_OBJECT_LITERAL, "")
	if litA == nil || litA.Value != "combat__Hero" {
		t.Fatalf("combat literal should prefer its own Hero: %+v", litA)
	}
	mkB := findTop(b, NODE_FUNCTION, "magic__make")
	if mkB == nil || mkB.DataType != "magic__Hero" {
		t.Fatalf("magic return type should prefer its own Hero: %+v", mkB)
	}
}

func TestNamespaceSumAliasDistinctContract(t *testing.T) {
	a := parseNamespaceFile(t, `program p
namespace combat
sum Message:
  TEXT|text: string|
  NUM|value: int|
$
alias Health: int
distinct Damage: int
contract Drawable:
  draw || void
$
@ main || do
  m: Message = Message.TEXT("hi")
  h: Health = 5
  d: Damage = Damage(3)
  print(m, h, d)
$
`)
	diags := NormalizeNamespaces([]*ASTNode{a})
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if findTop(a, NODE_SUM_DECLARATION, "combat__Message") == nil {
		t.Fatal("sum not mangled")
	}
	if findTop(a, NODE_ALIAS_DECLARATION, "combat__Health") == nil {
		t.Fatal("alias not mangled")
	}
	if findTop(a, NODE_DISTINCT_DECLARATION, "combat__Damage") == nil {
		t.Fatal("distinct not mangled")
	}
	if findTop(a, NODE_CONTRACT_DECLARATION, "combat__Drawable") == nil {
		t.Fatal("contract not mangled")
	}
	mainFn := findTop(a, NODE_FUNCTION, "main")
	if mainFn == nil {
		t.Fatal("main missing")
	}
	if findDeep(mainFn, NODE_IDENTIFIER, "combat__Message") == nil {
		t.Fatal("sum constructor object not rewritten")
	}
}

func TestNamespaceNestedDotted(t *testing.T) {
	a := parseNamespaceFile(t, `program p
namespace outer.inner
struct Hero:
  hp: int = 0
$
MAX_HP:: int = 10
@ hit |n:int| do
  print(n)
$
`)
	b := parseNamespaceFile(t, `program p
@ main || do
  h: outer.inner.Hero = outer.inner.Hero{hp: 4}
  xs: array[outer.inner.Hero] = []
  outer.inner.hit(2)
  print(h.hp, outer.inner.MAX_HP, xs.length)
$
`)
	diags := NormalizeNamespaces([]*ASTNode{a, b})
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if findTop(a, NODE_STRUCT_DECLARATION, "outer__inner__Hero") == nil {
		t.Fatal("nested struct not mangled")
	}
	if findTop(a, NODE_CONSTANT_DECLARATION, "outer__inner__MAX_HP") == nil {
		t.Fatal("nested constant not mangled")
	}
	if findTop(a, NODE_FUNCTION, "outer__inner__hit") == nil {
		t.Fatal("nested function not mangled")
	}
	mainFn := findTop(b, NODE_FUNCTION, "main")
	if mainFn == nil {
		t.Fatal("main missing")
	}
	// variable annotation and array element
	var hDecl *ASTNode
	for _, c := range mainFn.Children {
		if c != nil && c.Type == NODE_BLOCK {
			for _, st := range c.Children {
				if st != nil && st.Type == NODE_VARIABLE_DECLARATION && st.Value == "h" {
					hDecl = st
				}
			}
		}
	}
	if hDecl == nil || hDecl.DataType != "outer__inner__Hero" {
		t.Fatalf("dotted type not rewritten: %+v", hDecl)
	}
	if len(hDecl.Children) == 0 || hDecl.Children[0].Value != "outer__inner__Hero" {
		t.Fatal("dotted object literal not rewritten")
	}
	if findDeep(mainFn, NODE_CALL, "outer__inner__hit") == nil {
		t.Fatal("nested qualified call not rewritten")
	}
	if findDeep(mainFn, NODE_IDENTIFIER, "outer__inner__MAX_HP") == nil {
		t.Fatal("nested qualified constant not rewritten")
	}
}

func TestNamespacePrivateVisibility(t *testing.T) {
	a := parseNamespaceFile(t, `program p
namespace combat
private @ helper || do
  print(1)
$
private struct Secret:
  hp: int = 0
$
@ hit || do
  helper()
$
`)
	b := parseNamespaceFile(t, `program p
namespace magic
@ main || do
  combat.hit()
  combat.helper()
  s: Secret = Secret{hp: 1}
  print(s.hp)
$
`)
	diags := NormalizeNamespaces([]*ASTNode{a, b})
	if len(diags) != 3 {
		t.Fatalf("want private helper + two private type diagnostics, got %v", diags)
	}
	joined := ""
	for _, d := range diags {
		joined += d.Message + "\n"
	}
	if !containsText(joined, "combat.helper") || !containsText(joined, "combat.Secret") {
		t.Fatalf("diagnostics should name the private members, got %q", joined)
	}
	// the same-namespace call stays legal and is rewritten
	hit := findTop(a, NODE_FUNCTION, "combat__hit")
	if findDeep(hit, NODE_CALL, "combat__helper") == nil {
		t.Fatal("same-namespace private call should resolve")
	}
}

func TestNamespacePrivateNestedCanSee(t *testing.T) {
	a := parseNamespaceFile(t, `program p
namespace outer
private @ helper || do
  print(1)
$
`)
	b := parseNamespaceFile(t, `program p
namespace outer.inner
@ main || do
  outer.helper()
$
`)
	diags := NormalizeNamespaces([]*ASTNode{a, b})
	if len(diags) != 0 {
		t.Fatalf("nested namespace should see its parent's private members: %v", diags)
	}
}

func containsText(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

func TestNamespaceValueTypeShortName(t *testing.T) {
	a := parseNamespaceFile(t, "program p\nnamespace combat\nstruct Hero:\n  hp: int = 0\n$\n")
	b := parseNamespaceFile(t, "program p\n@ main || do\n  x: int = 0\n  if x is Hero then\n    print(1)\n  $\n$\n")
	diags := NormalizeNamespaces([]*ASTNode{a, b})
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if findDeep(b, NODE_IDENTIFIER, "combat__Hero") == nil {
		t.Fatal("is-check type name should resolve to the unique namespace type")
	}
}
