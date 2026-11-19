package main

// Compile-time evaluation for `when` conditions and reflection builtins.
//
// This is deliberately a small, total evaluator over literals, named
// constants, enum members and reflection calls. Anything it cannot fold is
// rejected as a `when` condition rather than accidentally emitted as runtime
// C. Reflection calls fold to C literals in ordinary expressions too.

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"ahoy"
)

type ctKind int

const (
	ctUnknown ctKind = iota
	ctInt
	ctString
	ctBool
	ctRef // enum member / variant name, compared as a qualified string
)

type ctValue struct {
	kind ctKind
	i    int64
	s    string
	b    bool
}

func ctIntVal(v int64) ctValue          { return ctValue{kind: ctInt, i: v} }
func ctStrVal(v string) ctValue         { return ctValue{kind: ctString, s: v} }
func ctBoolVal(v bool) ctValue          { return ctValue{kind: ctBool, b: v} }
func ctRefVal(v string) ctValue         { return ctValue{kind: ctRef, s: v} }

func (v ctValue) truthy() bool {
	switch v.kind {
	case ctBool:
		return v.b
	case ctInt:
		return v.i != 0
	case ctString:
		return v.s != ""
	case ctRef:
		return v.s != ""
	}
	return false
}

func (v ctValue) cLiteral() string {
	switch v.kind {
	case ctBool:
		if v.b {
			return "1"
		}
		return "0"
	case ctInt:
		return strconv.FormatInt(v.i, 10)
	case ctString, ctRef:
		return strconv.Quote(v.s)
	}
	return ""
}

// isReflectBuiltin reports whether name is a compile-time-only call.
func isReflectBuiltin(name string) bool {
	switch name {
	case "type_name", "field_count", "field_name", "field_type",
		"member_count", "member_name", "variant_count", "variant_name":
		return true
	}
	return false
}

// evalConstExpr folds a constant expression. ok is false for anything that
// cannot be resolved at compile time.
func (gen *CodeGenerator) evalConstExpr(node *ahoy.ASTNode) (ctValue, bool) {
	if node == nil {
		return ctValue{}, false
	}
	switch node.Type {
	case ahoy.NODE_NUMBER:
		s := node.Value
		if strings.ContainsAny(s, ".eE") {
			if f, err := strconv.ParseFloat(s, 64); err == nil {
				return ctIntVal(int64(f)), true
			}
			return ctValue{}, false
		}
		if n, err := strconv.ParseInt(s, 0, 64); err == nil {
			return ctIntVal(n), true
		}
		return ctValue{}, false

	case ahoy.NODE_STRING, ahoy.NODE_RAW_STRING:
		return ctStrVal(node.Value), true

	case ahoy.NODE_BOOLEAN:
		return ctBoolVal(node.Value == "true"), true

	case ahoy.NODE_IDENTIFIER:
		return gen.evalConstName(node.Value)

	case ahoy.NODE_MEMBER_ACCESS:
		if len(node.Children) > 0 && node.Children[0].Type == ahoy.NODE_IDENTIFIER {
			return ctRefVal(node.Children[0].Value + "." + node.Value), true
		}

	case ahoy.NODE_UNARY_OP:
		v, ok := gen.evalConstExpr(child(node, 0))
		if !ok {
			return ctValue{}, false
		}
		switch node.Value {
		case "not", "!":
			return ctBoolVal(!v.truthy()), true
		case "-":
			if v.kind == ctInt {
				return ctIntVal(-v.i), true
			}
		}

	case ahoy.NODE_BINARY_OP:
		return gen.evalConstBinary(node)

	case ahoy.NODE_IS_LIST:
		if len(node.Children) < 2 {
			return ctValue{}, false
		}
		subject, ok := gen.evalConstExpr(node.Children[0])
		if !ok {
			return ctValue{}, false
		}
		neg := node.Value == "is not"
		result := neg
		for _, candidate := range node.Children[1:] {
			cv, cok := gen.evalConstExpr(candidate)
			if !cok {
				return ctValue{}, false
			}
			eq := ctEqual(subject, cv)
			if neg {
				result = result && !eq
			} else {
				result = result || eq
			}
		}
		return ctBoolVal(result), true

	case ahoy.NODE_CALL:
		return gen.evalReflectionCall(node)
	}
	return ctValue{}, false
}

func child(n *ahoy.ASTNode, i int) *ahoy.ASTNode {
	if n == nil || i < 0 || i >= len(n.Children) {
		return nil
	}
	return n.Children[i]
}

func (gen *CodeGenerator) evalConstName(name string) (ctValue, bool) {
	if name == "true" || name == "false" {
		return ctBoolVal(name == "true"), true
	}
	if name == "null" {
		return ctStrVal(""), true
	}
	if v, ok := gen.constantValues[name]; ok {
		switch x := v.(type) {
		case int:
			return ctIntVal(int64(x)), true
		case int64:
			return ctIntVal(x), true
		case float64:
			return ctIntVal(int64(x)), true
		case string:
			return ctStrVal(x), true
		case bool:
			return ctBoolVal(x), true
		}
	}
	// An enum member used bare: compare by qualified name so `when K is A`
	// works even though codegen stores enum values only as strings.
	for enumName, members := range gen.enums {
		if members[name] {
			return ctRefVal(enumName + "." + name), true
		}
	}
	// A -D flag: evaluate as false in the fold path. Codegen never calls the
	// folder for plain flags (it emits #ifdef instead), so this only matters
	// for a flag nested inside a larger expression, where "off by default" is
	// the conservative answer.
	return ctBoolVal(false), true
}

func ctEqual(a, b ctValue) bool {
	if a.kind == ctInt && b.kind == ctInt {
		return a.i == b.i
	}
	if a.kind == ctBool && b.kind == ctBool {
		return a.b == b.b
	}
	if (a.kind == ctString || a.kind == ctRef) && (b.kind == ctString || b.kind == ctRef) {
		return a.s == b.s
	}
	return false
}

func (gen *CodeGenerator) evalConstBinary(node *ahoy.ASTNode) (ctValue, bool) {
	left, ok := gen.evalConstExpr(child(node, 0))
	if !ok {
		return ctValue{}, false
	}
	// Short-circuit logical operators: the right side may be unresolvable
	// when the left side already decides the result.
	switch node.Value {
	case "and", "&&":
		if !left.truthy() {
			return ctBoolVal(false), true
		}
	case "or", "||":
		if left.truthy() {
			return ctBoolVal(true), true
		}
	}
	right, ok := gen.evalConstExpr(child(node, 1))
	if !ok {
		return ctValue{}, false
	}
	switch node.Value {
	case "is", "==", "is not", "!=":
		eq := ctEqual(left, right)
		if node.Value == "is not" || node.Value == "!=" {
			eq = !eq
		}
		return ctBoolVal(eq), true
	case "and", "&&":
		return ctBoolVal(left.truthy() && right.truthy()), true
	case "or", "||":
		return ctBoolVal(left.truthy() || right.truthy()), true
	case "<", ">", "<=", ">=":
		if left.kind != ctInt || right.kind != ctInt {
			return ctValue{}, false
		}
		switch node.Value {
		case "<":
			return ctBoolVal(left.i < right.i), true
		case ">":
			return ctBoolVal(left.i > right.i), true
		case "<=":
			return ctBoolVal(left.i <= right.i), true
		case ">=":
			return ctBoolVal(left.i >= right.i), true
		}
	case "+", "-", "*", "/", "%":
		if left.kind != ctInt || right.kind != ctInt {
			return ctValue{}, false
		}
		switch node.Value {
		case "+":
			return ctIntVal(left.i + right.i), true
		case "-":
			return ctIntVal(left.i - right.i), true
		case "*":
			return ctIntVal(left.i * right.i), true
		case "/":
			if right.i == 0 {
				return ctValue{}, false
			}
			return ctIntVal(left.i / right.i), true
		case "%":
			if right.i == 0 {
				return ctValue{}, false
			}
			return ctIntVal(left.i % right.i), true
		}
	}
	return ctValue{}, false
}

// evalReflectionCall folds the reflection builtins to literals.
func (gen *CodeGenerator) evalReflectionCall(node *ahoy.ASTNode) (ctValue, bool) {
	if !isReflectBuiltin(node.Value) {
		return ctValue{}, false
	}
	args := node.Children
	strArg := func(i int) (string, bool) {
		if i >= len(args) {
			return "", false
		}
		v, ok := gen.evalConstExpr(args[i])
		if !ok {
			return "", false
		}
		if v.kind == ctString || v.kind == ctRef {
			return v.s, true
		}
		if v.kind == ctInt {
			return strconv.FormatInt(v.i, 10), true
		}
		return "", false
	}
	// Reflection's type argument may be written bare: field_count(Node).
	// Resolve that spelling to the type name before the generic evaluator,
	// which would otherwise treat it as an unknown -D flag.
	typeArg := func(i int) (string, bool) {
		if i < len(args) && args[i].Type == ahoy.NODE_IDENTIFIER {
			name := args[i].Value
			if gen.structByName(name) != nil || gen.enumMembers(name) != nil {
				return name, true
			}
		}
		return strArg(i)
	}
	intArg := func(i int) (int, bool) {
		if i >= len(args) {
			return 0, false
		}
		v, ok := gen.evalConstExpr(args[i])
		if !ok || v.kind != ctInt {
			return 0, false
		}
		return int(v.i), true
	}

	switch node.Value {
	case "type_name":
		if len(args) == 0 {
			return ctValue{}, false
		}
		name := gen.ctTypeName(args[0])
		if name == "" {
			return ctValue{}, false
		}
		return ctStrVal(name), true

	case "field_count", "field_name", "field_type":
		tname, ok := typeArg(0)
		if !ok {
			return ctValue{}, false
		}
		info := gen.structByName(tname)
		if info == nil {
			return ctValue{}, false
		}
		if node.Value == "field_count" {
			return ctIntVal(int64(len(info.Fields))), true
		}
		i, ok := intArg(1)
		if !ok || i < 0 || i >= len(info.Fields) {
			return ctValue{}, false
		}
		if node.Value == "field_name" {
			return ctStrVal(info.Fields[i].Name), true
		}
		return ctStrVal(info.Fields[i].Type), true

	case "member_count", "member_name":
		ename, ok := typeArg(0)
		if !ok {
			return ctValue{}, false
		}
		names := gen.enumMembers(ename)
		if names == nil {
			return ctValue{}, false
		}
		if node.Value == "member_count" {
			return ctIntVal(int64(len(names))), true
		}
		i, ok := intArg(1)
		if !ok || i < 0 || i >= len(names) {
			return ctValue{}, false
		}
		return ctStrVal(names[i]), true

	case "variant_count", "variant_name":
		sname, ok := typeArg(0)
		if !ok {
			return ctValue{}, false
		}
		names := gen.enumMembers(sname + "Kind")
		if names == nil {
			return ctValue{}, false
		}
		if node.Value == "variant_count" {
			return ctIntVal(int64(len(names))), true
		}
		i, ok := intArg(1)
		if !ok || i < 0 || i >= len(names) {
			return ctValue{}, false
		}
		return ctStrVal(names[i]), true
	}
	return ctValue{}, false
}

func (gen *CodeGenerator) structByName(name string) *StructInfo {
	if info, ok := gen.structs[name]; ok {
		return info
	}
	for k, info := range gen.structs {
		if strings.EqualFold(k, name) {
			return info
		}
	}
	return nil
}

func (gen *CodeGenerator) enumMembers(name string) []string {
	members, ok := gen.enums[name]
	if !ok {
		for k, m := range gen.enums {
			if strings.EqualFold(k, name) {
				members = m
				break
			}
		}
	}
	if members == nil {
		return nil
	}
	if ordered := gen.enumMemberOrder[name]; len(ordered) == len(members) {
		return append([]string(nil), ordered...)
	}
	for k, ordered := range gen.enumMemberOrder {
		if strings.EqualFold(k, name) && len(ordered) == len(members) {
			return append([]string(nil), ordered...)
		}
	}
	// Header enums have no ordered AST: sort for a stable result.
	out := make([]string, 0, len(members))
	for m := range members {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

// ctTypeName resolves the type name of a reflection argument. A bare
// identifier naming a struct or enum is treated as a type, otherwise the
// inferred type of the value is used.
func (gen *CodeGenerator) ctTypeName(node *ahoy.ASTNode) string {
	if node == nil {
		return ""
	}
	if node.Type == ahoy.NODE_IDENTIFIER {
		if gen.structByName(node.Value) != nil {
			return node.Value
		}
		if gen.enumMembers(node.Value) != nil {
			return node.Value
		}
	}
	t := gen.inferType(node)
	if t == "" || t == "unknown" {
		return ""
	}
	return t
}

// evalWhenCondition folds a `when` condition. When foldable, negated applies
// the leading `not`; the second result reports whether folding succeeded.
func (gen *CodeGenerator) evalWhenCondition(node *ahoy.ASTNode) (bool, bool) {
	if node == nil {
		return false, false
	}
	v, ok := gen.evalConstExpr(node)
	if !ok {
		return false, false
	}
	return v.truthy(), true
}

// reflectLiteral returns the folded C literal for a call, if it is one.
func (gen *CodeGenerator) reflectLiteral(node *ahoy.ASTNode) (string, bool) {
	if node == nil || !isReflectBuiltin(node.Value) {
		return "", false
	}
	v, ok := gen.evalReflectionCall(node)
	if !ok {
		return "", false
	}
	return v.cLiteral(), true
}

// compileTimeError reports a condition that could not be folded.
func (gen *CodeGenerator) compileTimeError(node *ahoy.ASTNode, format string, args ...any) {
	line := 0
	if node != nil {
		line = node.Line
	}
	gen.hasError = true
	fmt.Fprintf(os.Stderr, "error: %s at line %d\n", fmt.Sprintf(format, args...), line)
}
