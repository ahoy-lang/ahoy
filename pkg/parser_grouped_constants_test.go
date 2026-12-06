package ahoy

import "testing"

func firstGroupedConstant(t *testing.T, ast *ASTNode) *ASTNode {
	t.Helper()
	group := firstNodeOfType(ast, NODE_GROUPED_CONSTANT_DECLARATION)
	if group == nil {
		t.Fatal("grouped constant declaration not found")
	}
	return group
}

func TestGroupedConstantDeclarationExpands(t *testing.T) {
	ast, errs := parseGroupingSource(t, `program p
(A = 1, B, C = 3)::int = 2
@ main || do
  print(A)
$
`)
	if len(errs) != 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	group := firstGroupedConstant(t, ast)
	if !group.IsGroupedScalar() {
		t.Fatal("group with scalar initializer not marked GroupedScalar")
	}
	if group.DataType != "int" {
		t.Fatalf("group type = %q, want int", group.DataType)
	}
	if len(group.Children) != 3 {
		t.Fatalf("group has %d declarations, want 3", len(group.Children))
	}
	wantNames := []string{"A", "B", "C"}
	wantValues := []string{"1", "2", "3"}
	for i, child := range group.Children {
		if child.Type != NODE_CONSTANT_DECLARATION {
			t.Errorf("child %d type = %v, want constant declaration", i, child.Type)
		}
		if child.Value != wantNames[i] {
			t.Errorf("child %d name = %q, want %q", i, child.Value, wantNames[i])
		}
		if child.DataType != "int" {
			t.Errorf("child %d type = %q, want int", i, child.DataType)
		}
		if len(child.Children) != 1 || child.Children[0].Value != wantValues[i] {
			t.Errorf("child %d initializer = %+v, want %s", i, child.Children, wantValues[i])
		}
	}
}

func TestGroupedConstantPerNameValues(t *testing.T) {
	ast, errs := parseGroupingSource(t, `program p
(A = 1.5, B = 2.5)::float
@ main || do
  print(A)
$
`)
	if len(errs) != 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	group := firstGroupedConstant(t, ast)
	if group.IsGroupedScalar() {
		t.Error("per-name group should not be marked GroupedScalar")
	}
	for i, want := range []string{"1.5", "2.5"} {
		if group.Children[i].Children[0].Value != want {
			t.Errorf("child %d initializer = %s, want %s", i, group.Children[i].Children[0].Value, want)
		}
	}
}

func TestGroupedConstantMissingValueRejected(t *testing.T) {
	_, errs := parseGroupingSource(t, `program p
(A = 1, B)::int
@ main || do
  print(A)
$
`)
	if !hasParseError(errs, "has no value") {
		t.Fatalf("missing missing-value diagnostic: %v", errs)
	}
}

func TestGroupedConstantDuplicateRejected(t *testing.T) {
	_, errs := parseGroupingSource(t, `program p
(A = 1, A = 2)::int
@ main || do
  print(A)
$
`)
	if !hasParseError(errs, "listed twice") {
		t.Fatalf("missing duplicate-name diagnostic: %v", errs)
	}
}

func TestGroupedConstantLowercaseRejected(t *testing.T) {
	_, errs := parseGroupingSource(t, `program p
(my_const = 1, OTHER)::int = 2
@ main || do
  print(my_const)
$
`)
	if !hasParseError(errs, "must be SCREAMING_SNAKE_CASE") {
		t.Fatalf("missing lowercase-constant diagnostic: %v", errs)
	}
}

func TestExplicitLowercaseConstantRejected(t *testing.T) {
	_, errs := parseGroupingSource(t, `program p
my_const::int= 102
@ main || do
  print(my_const)
$
`)
	if !hasParseError(errs, "must be SCREAMING_SNAKE_CASE") {
		t.Fatalf("missing lowercase-constant diagnostic: %v", errs)
	}
}
