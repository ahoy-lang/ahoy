package main

import (
	"strings"
	"testing"

	"ahoy"
)

// Contract.from is first seen while generating a function body. In unity
// builds funcDecls is also that body's active output buffer, so late contract
// thunks/vtables must use their own top-level buffer.
func TestContractImplementationStaysTopLevelInSingleTU(t *testing.T) {
	old := singleTU
	singleTU = true
	defer func() { singleTU = old }()

	c := generateForTest(t, `program p

contract Greeter:
	greet |name:string| string
$

struct English:
	prefix: string
$

@ (self English) greet |name:string| string do
	return self.prefix + name
$

@ make_greeter || Greeter do
	e: English = English{prefix: "hi "}
	return Greeter.from(e)
$

@ main || do
	g: Greeter = make_greeter()
	print(g.greet("bob"))
$
`)
	if strings.Contains(c, "return static void __ahoy_contract_") {
		t.Fatalf("contract implementation was nested inside a function body:\n%s", c)
	}
	wrapper := strings.Index(c, "static char* __ahoy_contract_Greeter_English_greet")
	caller := strings.Index(c, "Greeter make_greeter()")
	if wrapper < 0 || caller < 0 || wrapper > caller {
		t.Fatalf("contract wrapper must be emitted at top level before its caller (wrapper=%d caller=%d)", wrapper, caller)
	}
}

// Helpers used from split translation units need prototypes in main.h, and
// void operations whose implementation lowers to a statement expression must
// explicitly discard that expression's value.
func TestBuiltinPrototypesAndVoidStatementExpressions(t *testing.T) {
	tokens := ahoy.Tokenize(formatSource(`program p

@ use_builtins || void do
	print(rand_range(1, 3))
	xs: array[int] = [1, 2]
	xs.clear()
	consume("a" + "b")
$

@ consume |text:string| void do
	print(text)
$

@ main || do
	use_builtins()
$
`))
	ast := ahoy.Parse(tokens)
	_, files := generateC(ast, "test.ahoy")
	header := files["main.h"]
	if !strings.Contains(header, "int ahoy_rand_range(int lo, int hi);") {
		t.Fatalf("main.h is missing the rand_range prototype:\n%s", header)
	}
	c := files["main.c"]
	if !strings.Contains(c, "(void)({ AhoyArray* __a =") {
		t.Fatalf("array clear must discard its statement-expression value:\n%s", c)
	}
	if !strings.Contains(c, "(void)({ char* __arg_owned_") {
		t.Fatalf("void calls with owned arguments must discard their statement-expression value:\n%s", c)
	}
}
