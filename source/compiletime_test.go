package main

import (
	"strings"
	"testing"

	"ahoy"
)

// Tests for compile-time reflection, expression `when` conditions and
// `sum` declarations. These check the generated C so they need no runtime.

const ctPrelude = `program p

MAX::int= 4
SMALL::int= 2

struct Node:
	x: float
	y: float
	name: string
$

enum Color:
	RED
	GREEN
	BLUE
$

`

func TestWhenConstantExpressionFoldsToIfOne(t *testing.T) {
	c := generateForTest(t, ctPrelude+`@ main || do
	#when MAX > 3 then
		print("big")
	$
$
`)
	if !strings.Contains(c, "#if 1") {
		t.Fatalf("expected a folded #if 1 in generated C:\n%s", c)
	}
	if strings.Contains(c, "#ifdef MAX") {
		t.Fatalf("a named constant must fold, not become a -D check:\n%s", c)
	}
}

func TestWhenConstantExpressionFoldsToIfZero(t *testing.T) {
	c := generateForTest(t, ctPrelude+`@ main || do
	#when SMALL > MAX then
		print("nope")
	$
$
`)
	if !strings.Contains(c, "#if 0") {
		t.Fatalf("expected a folded #if 0 in generated C:\n%s", c)
	}
}

func TestWhenFlagStillUsesIfdef(t *testing.T) {
	c := generateForTest(t, ctPrelude+`@ main || do
	#when DEBUG then
		print("debug")
	$
$
`)
	if !strings.Contains(c, "#ifdef DEBUG") {
		t.Fatalf("-D flags must still compile to #ifdef:\n%s", c)
	}
}

func TestReflectionFoldsToLiterals(t *testing.T) {
	c := generateForTest(t, ctPrelude+`@ main || do
	a: field_count(Node)
	b: field_name(Node, 1)
	d: member_count(Color)
	e: member_name(Color, 0)
	f: type_name(Node)
	print(a)
	print(b)
	print(d)
	print(e)
	print(f)
$
`)
	want := []string{
		"int a = 3",   // 3 fields
		"b = \"y\"",   // field 1
		"int d = 3",   // 3 members
		"e = \"RED\"", // declaration order
	}
	for _, w := range want {
		if !strings.Contains(c, w) {
			t.Errorf("generated C missing %q:\n%s", w, c)
		}
	}
}

const sumSrc = `program p

sum Message:
	TEXT|text:string|
	DATA|data:array[int], count:int|
	QUIT
$

@ describe |m:Message| string do
	switch m.kind:
		on .TEXT: return m.text
		on .DATA: return "data"
		on .QUIT: return "bye"
	$
	return "?"
$

@ main || do
	a: Message = Message.TEXT("hello")
	v: describe(a)
	print(v)
$
`

func TestStdlibNamespacesCallCanonicalFunctions(t *testing.T) {
	c := generateForTest(t, `program p
@ main || do
	a: math.tan(0.0)
	b: time.now()
	c: file.exists("/tmp")
	d: rand.range(1, 3)
	print(a)
	print(b)
	print(c)
	print(d)
$
`)
	for _, w := range []string{"ahoy_tan(", "clock()", "ahoy_std_fs_exists(", "ahoy_rand_range("} {
		if !strings.Contains(c, w) {
			t.Errorf("namespaced call did not resolve to %q:\n%s", w, c)
		}
	}
}

func TestStdlibReferenceGroupsByNamespace(t *testing.T) {
	ref := GenerateStdlibAhoyFile()
	for _, section := range []string{
		"? Core (no namespace)", "? Math (math.*)", "? Time (time.*)",
		"? Files and paths (file.*)", "? Operating system (os.*)", "? Random (rand.*)",
		"? Standard library (std.*)",
	} {
		if !strings.Contains(ref, section) {
			t.Errorf("generated stdlib reference is missing %q", section)
		}
	}
	for _, spelling := range []string{
		"? math.tan|", "? file.exists|", "? rand.range|", "? os.cwd|",
		"? std.sb_add|", "? std.read_json|", "? std.ptr_u8_at|",
	} {
		if !strings.Contains(ref, spelling) {
			t.Errorf("generated stdlib reference is missing %q", spelling)
		}
	}
}

func TestBareStdlibNamesStillWork(t *testing.T) {
	c := generateForTest(t, `program p
@ main || do
	a: tan(0.0)
	b: fs_exists("/tmp")
	print(a)
	print(b)
$
`)
	if !strings.Contains(c, "tan(") || !strings.Contains(c, "fs_exists(") {
		t.Fatalf("bare stdlib names broke:\n%s", c)
	}
}

func TestSumDesugarsToEnumStructAndConstructors(t *testing.T) {
	ast, errs := ahoy.ParseLintWithPath(ahoy.Tokenize(sumSrc), "test.ahoy")
	for _, e := range errs {
		if !e.IsWarning() {
			t.Fatalf("sum source failed lint: %s", e.Message)
		}
	}
	if ast == nil {
		t.Fatal("no AST")
	}
	var sums []*ahoy.ASTNode
	var walk func(*ahoy.ASTNode)
	walk = func(n *ahoy.ASTNode) {
		if n == nil {
			return
		}
		if n.Type == ahoy.NODE_SUM_DECLARATION {
			sums = append(sums, n)
		}
		for _, ch := range n.Children {
			walk(ch)
		}
	}
	walk(ast)
	if len(sums) != 1 {
		t.Fatalf("want 1 sum declaration, got %d", len(sums))
	}
	if len(sums[0].Children) != 5 { // enum + struct + 3 constructors
		t.Fatalf("want 5 generated declarations, got %d", len(sums[0].Children))
	}
}

func TestReflectNamespaceFolds(t *testing.T) {
	c := generateForTest(t, ctPrelude+`@ main || do
	a: reflect.field_count(Node)
	b: reflect.member_name(Color, 1)
	print(a)
	print(b)
$
`)
	if !strings.Contains(c, "int a = 3") {
		t.Errorf("reflect.field_count did not fold: %s", c)
	}
	if !strings.Contains(c, "b = \"GREEN\"") {
		t.Errorf("reflect.member_name did not fold: %s", c)
	}
}

func TestArrayTotalReplacesSum(t *testing.T) {
	c := generateForTest(t, `program p
@ main || do
	a: [1, 2, 3]
	s: a.total()
	print(s)
$
`)
	if !strings.Contains(c, "ahoy_array_total") {
		t.Errorf("a.total() did not use the renamed builtin: %s", c)
	}
}

func TestSumGeneratesC(t *testing.T) {
	c := generateForTest(t, sumSrc)
	for _, w := range []string{
		"MessageKind",
		"MessageKind_TEXT",
		"Message_TEXT(",
		"MessageKind_DATA",
		"MessageKind_QUIT",
	} {
		if !strings.Contains(c, w) {
			t.Errorf("generated C missing %q", w)
		}
	}
}

// A sum constructor returning a struct with a string payload must duplicate
// borrowed sources, and an array of sums must be tagged as structs. Without
// both, pushing Msg.TEXT("literal") into array[Msg] freed static storage at
// teardown (munmap_chunk / double free).
func TestSumArrayOwnsStringPayload(t *testing.T) {
	c := generateForTest(t, `program p
sum Msg:
	TEXT|text:string|
	NUM|n:int|
$
@ main || do
	xs: array[Msg] = []
	xs.push(Msg.TEXT("alpha"))
	v: Msg = xs.pop()
	print(v.text)
$
`)
	for _, want := range []string{
		"strdup(text)",
		"AHOY_TYPE_STRUCT",
		"ahoy_array_pop",
		"*__p",
		"AhoyReleaseMsg(__p)",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("sum array codegen missing %q:\n%s", want, c)
		}
	}
}

func TestStdlibStdNamespaceCallCanonicalFunctions(t *testing.T) {
	c := generateForTest(t, `program p
@ main || do
	sb: std.sb_new()
	std.sb_add(sb, "x")
	a: std.read_json("/tmp/x")
	b: std.buffer_int(4)
	print(sb)
	print(a)
	print(b)
$
`)
	for _, w := range []string{"ahoy_std_sb_new(", "ahoy_std_sb_add(", "ahoy_json_read("} {
		if !strings.Contains(c, w) {
			t.Errorf("std namespaced call did not resolve to %q:\n%s", w, c)
		}
	}
}

// A sum (or any struct) stored in a typed dict has to be boxed and
// dereferenced; casting the struct value through intptr_t is invalid C.
func TestSumValueInTypedDictIsBoxed(t *testing.T) {
	src := `program p

sum Message:
	TEXT|text:string|
	QUIT
$

@ main || do
	messages: dict[string, Message] = <"a": Message.TEXT("hi"), "q": Message.QUIT()>
	m: Message = messages["a"]
	n: reflect.variant_count(Message)
	print(m.text)
	print(n)
$
`
	ast := ahoy.ParseWithPath(ahoy.Tokenize(src), "test.ahoy")
	out := GenerateCWithFilename(ast, "test.ahoy")
	if strings.Contains(out, "(void*)(intptr_t)Message_") {
		t.Fatalf("sum value was squeezed through intptr_t:\n%s", out)
	}
	if !strings.Contains(out, "__struct_ptr_") {
		t.Fatalf("sum value in dict was not boxed:\n%s", out)
	}
	if !strings.Contains(out, "*(Message*)hashMapGetTyped(") {
		t.Fatalf("sum value read did not dereference the boxed value:\n%s", out)
	}
}

// std.read_json lowers to read_json, whose two results use the json_read_return
// struct. The namespaced spelling must pick the same tuple path as the bare
// call and register the error as a string (not int).
func TestStdReadJSONTupleUsesCanonicalReturn(t *testing.T) {
	c := generateForTest(t, `program p
@ main || do
	j, err := std.read_json("/tmp/x.json")
	print(err)
$
`)
	if !strings.Contains(c, "json_read_return __multi_ret_") {
		t.Fatalf("std.read_json did not use the multi-return struct:\n%s", c)
	}
	if !strings.Contains(c, "char* err = __multi_ret_0.ret1;") {
		t.Fatalf("read_json error was not typed as string:\n%s", c)
	}
}

// A variant that omits an aggregate payload must still emit a valid zero for
// that field. This used to generate `.s = ` (empty expression) and fail in C.
func TestSumAggregatePayloadUsesZeroCompoundLiteral(t *testing.T) {
	c := generateForTest(t, `program p
struct S:
	x: int
$
sum M:
	A|s:S|
	B
$
@ main || do
	m: M = M.B()
	print(m.kind)
$
`)
	if strings.Contains(c, ".s = }") || strings.Contains(c, ".s = ,") {
		t.Fatalf("aggregate payload default was empty:\n%s", c)
	}
	if !strings.Contains(c, ".s = (S){0}") {
		t.Fatalf("aggregate payload default was not a zero compound literal:\n%s", c)
	}
}
