package ahoy

import "testing"

func TestNestedArrayStructFieldParses(t *testing.T) {
	src := "program nested2d\n\nstruct Jpeg:\n  dequant: array[array[u16]] = [[u16(0)]]\n$\n\n@ main || do\n  z: Jpeg = Jpeg{}\n  print(int(z.dequant[0][0]))\n$\n"
	ast, errs := ParseSyntaxWithPath(Tokenize(src), "nested.ahoy")
	if ast == nil {
		t.Fatalf("parse returned nil: %v", errs)
	}
	if len(errs) != 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	var found string
	var walk func(n *ASTNode)
	walk = func(n *ASTNode) {
		if n == nil {
			return
		}
		if n.Value == "dequant" && n.DataType != "" {
			found = n.DataType
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(ast)
	if found != "array[array[u16]]" {
		t.Fatalf("dequant field type = %q, want array[array[u16]]", found)
	}
}

func TestAliasFnTypeParses(t *testing.T) {
	src := "program aliasfn\n" +
		"alias binop: fn|int, int|->int\n" +
		"alias resample_row_func: fn|u8 *, u8 *, u8 *, int, int|->u8 *\n" +
		"struct Ops:\n  apply: binop = 0\n$\n"
	ast, errs := ParseSyntaxWithPath(Tokenize(src), "aliasfn.ahoy")
	if ast == nil || len(errs) != 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	found := map[string]string{}
	var walk func(n *ASTNode)
	walk = func(n *ASTNode) {
		if n == nil {
			return
		}
		if n.Type == NODE_ALIAS_DECLARATION {
			found[n.Value] = n.DataType
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(ast)
	if found["binop"] != "fn|int,int|->int" {
		t.Fatalf("binop alias = %q", found["binop"])
	}
	if found["resample_row_func"] == "" {
		t.Fatalf("resample_row_func alias missing: %v", found)
	}
}
