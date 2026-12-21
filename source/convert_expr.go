package main

// Expression emission for the clang converter. Hoisting rule (plan §6.2):
// a call nested inside any other expression becomes a __c2a_tN temporary
// on its own line before the enclosing statement (Ahoy forbids
// call-as-argument). sizeof() sets noHoist: C sizeof is unevaluated, so
// calls inside must stay inline textually.

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// decodeCStringLiteral decodes a clang-spelled C string literal
// (surrounding quotes included, escapes as written) to its byte
// contents. Subscript folding and packed byte tables must index the
// *contents*: indexing the spelling directly is off by one (the
// opening quote) and misreads every escape.
func decodeCStringLiteral(spelling string) []byte {
	t := strings.TrimSpace(spelling)
	for _, pfx := range []string{"u8", "u", "U", "L"} {
		if strings.HasPrefix(t, pfx+"\"") {
			t = t[len(pfx):]
			break
		}
	}
	if len(t) >= 2 && t[0] == '"' && t[len(t)-1] == '"' {
		t = t[1 : len(t)-1]
	}
	var out []byte
	for i := 0; i < len(t); i++ {
		if t[i] != '\\' || i+1 >= len(t) {
			out = append(out, t[i])
			continue
		}
		i++
		switch t[i] {
		case 'n':
			out = append(out, '\n')
		case 't':
			out = append(out, '\t')
		case 'r':
			out = append(out, '\r')
		case 'a':
			out = append(out, 7)
		case 'b':
			out = append(out, 8)
		case 'f':
			out = append(out, 12)
		case 'v':
			out = append(out, 11)
		case '\\', '"', '\'':
			out = append(out, t[i])
		case 'x':
			v := 0
			n := 0
			for i+1 < len(t) && isHexDigit(t[i+1]) {
				v = v*16 + hexVal(t[i+1])
				i++
				n++
			}
			if n == 0 {
				out = append(out, 'x')
			} else {
				out = append(out, byte(v))
			}
		default:
			if t[i] >= '0' && t[i] <= '7' {
				v := int(t[i] - '0')
				for k := 0; k < 2 && i+1 < len(t) && t[i+1] >= '0' && t[i+1] <= '7'; k++ {
					i++
					v = v*8 + int(t[i]-'0')
				}
				out = append(out, byte(v))
			} else {
				out = append(out, t[i])
			}
		}
	}
	return out
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	default:
		return int(c-'A') + 10
	}
}

func (n *clangNode) stringValue() string {
	if len(n.Value) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(n.Value, &s); err == nil {
		return s
	}
	return strings.TrimSpace(string(n.Value))
}

func jsonUnmarshalInt(raw json.RawMessage, out *int64) error {
	var v int64
	if err := json.Unmarshal(raw, &v); err == nil {
		*out = v
		return nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	n, err := strconv.ParseInt(s, 10, 64)
	*out = n
	return err
}

func (c *fullConverter) nextTemp() string {
	name := fmt.Sprintf("__c2a_t%d", c.tempN)
	c.tempN++
	return name
}

// emitRecovered best-effort emits a clang error-recovery node.
// Recovered member accesses (`a->types` on an unknown type) arrive as
// CXXDependentScopeMemberExpr(RecoveryExpr) with the field name lost
// in JSON; the range still points at the base token, so scan the
// member chain forward in the source. Otherwise emit the first child
// producing real text. Falls back to "0".
func (c *fullConverter) emitRecovered(e *clangNode, top bool) string {
	if e.Range != nil && e.Range.Begin != nil && e.Range.Begin.Offset >= 0 && e.Range.Begin.Offset < len(c.src) {
		if m := memberChainSliceRe.FindString(string(c.src[e.Range.Begin.Offset:])); m != "" {
			return strings.ReplaceAll(m, "->", ".")
		}
	}
	for _, ch := range nonNilNodes(e.Inner) {
		if t := c.emitExprTop(ch, top); t != "" && t != "0" {
			return t
		}
	}
	return "0"
}

// emitExprTop emits an expression; top=true means a call here is emitted
// inline (statement position / declaration init / condition heads), while
// nested calls are hoisted into temporaries.
func (c *fullConverter) emitExprTop(e *clangNode, top bool) string {
	if e == nil {
		return "0"
	}
	if txt, ok := c.exprTextOnce[e]; ok {
		return txt
	}
	switch e.Kind {
	case "ImplicitCastExpr", "ParenExpr", "ConstantExpr":
		if len(e.Inner) == 0 {
			return "0"
		}
		return c.emitExprTop(e.Inner[0], top)

	case "CStyleCastExpr", "CXXFunctionalCastExpr", "CXXStaticCastExpr", "CXXReinterpretCastExpr", "CXXConstCastExpr":
		// C++ translation units spell casts with CXX* kinds; they
		// carry the same type payload as CStyleCastExpr.
		if len(e.Inner) == 0 {
			return "0"
		}
		return c.emitCast(e, top)

	case "CXXOperatorCallExpr":
		// C++ `a[i] = v` on class types arrives as an operator=
		// call, not a BinaryOperator: route through the same
		// assignment machinery via a synthetic `=` node.
		if l, r, ok := operatorAssignParts(e); ok {
			synth := &clangNode{Kind: "BinaryOperator", Opcode: "=", Inner: []*clangNode{l, r}}
			return c.emitBinary(synth, top)
		}
		return "0"

	case "CallExpr":
		if !top && c.noHoist == 0 {
			return c.hoistCall(e)
		}
		return c.emitCallTop(e, top)

	case "BinaryOperator":
		return c.emitBinary(e, top)

	case "CompoundAssignOperator":
		// Same double-evaluation hazard as plain assignment (see
		// emitBinary "="): no value text at statement position.
		var lhsText string
		if !top {
			lhsText = c.emitLHS(e.Inner[0])
		}
		lines, ok := c.emitAssignment(e, c.curIndent)
		if ok {
			c.hoist = lines
		}
		return lhsText

	case "UnaryOperator":
		return c.emitUnary(e, top)

	case "VAArgExpr":
		// Varargs lowering: fetch the next int from the cursor array.
		src := c.vaArgsSource
		if len(e.Inner) > 0 {
			if ap := unwrapCasts(e.Inner[0]); ap != nil && ap.Kind == "DeclRefExpr" && ap.Referenced != nil {
				if s2, ok := c.vaSources[ap.Referenced.Name]; ok {
					src = s2
				}
			}
		}
		if src == "" {
			src = "__args"
		}
		text := src + "[__va_cur]"
		if c.noHoist == 0 {
			tmp := c.nextTemp()
			c.hoist = append(c.hoist, fmt.Sprintf("%s%s: int = __va_cur", indentStr(c.curIndent), tmp))
			c.hoist = append(c.hoist, fmt.Sprintf("%s__va_cur += 1", indentStr(c.curIndent)))
			text = src + "[" + tmp + "]"
		}
		return c.wrapNumericCast(mapCTypeToAhoy(e.qualType()), text, e)

	case "ConditionalOperator":
		kids := nonNilNodes(e.Inner)
		if len(kids) < 3 {
			c.skip("expr", "ConditionalOperator", e, "malformed ternary")
			return "0"
		}
		aNode := kids[len(kids)-2]
		bNode := kids[len(kids)-1]
		// Side-effecting branches must not both execute: hoisting
		// evaluates call temps unconditionally, but C ternaries are
		// lazy (`sixteen ? get16be(s) : get8(s)` consumed 3 bytes
		// per element when both ran). Bind via a temp + if/else.
		// Function-reference branches also bind: the temp assignment
		// site wraps &fn as an AhoyFn thunk, raw ternary arms do not.
		isFnRef := func(n *clangNode) bool {
			u := unwrapCasts(n)
			if u == nil {
				return false
			}
			if u.Kind == "DeclRefExpr" && u.Referenced != nil && u.Referenced.Kind == "FunctionDecl" {
				return true
			}
			if u.Kind == "UnaryOperator" && u.Opcode == "&" && len(u.Inner) > 0 {
				iu := unwrapCasts(u.Inner[0])
				return iu != nil && iu.Kind == "DeclRefExpr" && iu.Referenced != nil && iu.Referenced.Kind == "FunctionDecl"
			}
			return false
		}
		// Packed decay in the condition (`f(d) ? a : b`): emit the
		// condition once with materialization enabled; if it packed,
		// bind it to a temp and run copy-backs before the arms read
		// the mutated array (forces the temp+if/else path below).
		condText := ""
		var condPackedLines []string
		preEmitted := false
		condSites := c.prepareCondSlots(kids[0])
		if c.noHoist == 0 {
			basePost := len(c.postHoist)
			savedSupp, savedCond := c.suppressPacked, c.condPack
			c.suppressPacked, c.condPack = false, true
			condText = c.emitExprTop(kids[0], false)
			c.suppressPacked, c.condPack = savedSupp, savedCond
			condPackedLines = c.drainPostHoistFrom(basePost)
			preEmitted = true
		}
		condApplied := false
		if condSites != nil {
			var applied bool
			condText, c.hoist, condPackedLines, applied = c.applyCondSlots(condSites, condText, c.hoist, condPackedLines, c.curIndent)
			condApplied = applied
			c.clearCondSlots()
		}
		condPacked := len(condPackedLines) > 0
		if c.noHoist == 0 && (condPacked || containsCall(aNode) || containsCall(bNode) || containsIncDec(aNode) || containsIncDec(bNode) || isFnRef(aNode) || isFnRef(bNode)) {
			baseIndent := c.curIndent
			pre := indentStr(baseIndent)
			tmp := c.nextTemp()
			typ := mapCTypeToAhoy(e.qualType())
			if typ == "" || typ == "void" || strings.Contains(typ, "(") {
				// Unmappable result spelling (raw C function type):
				// bind through the opaque slot instead.
				typ = "intptr_t"
			}
			zero := c.zeroLiteralForType(typ)
			if c.structs[typ] != nil {
				zero = typ + "{}"
			}
			c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s", pre, tmp, typ, zero))
			cond := condText
			if !preEmitted {
				cond = c.emitExprTop(kids[0], false)
			}
			if c.isFnValuedExpr(kids[0]) {
				cond = "(" + cond + " is not null)"
			} else if !isSimpleExprText(cond) {
				cond = "(" + cond + ")"
			}
			if condPacked && !condApplied {
				declLine, ctmp := c.bindCondPackedTemp(cond, kids[0], baseIndent, c.isFnValuedExpr(kids[0]))
				c.hoist = append(c.hoist, declLine)
				c.hoist = append(c.hoist, condPackedLines...)
				cond = ctmp
			}
			emitArm := func(node *clangNode) ([]string, string) {
				savedHoist := c.hoist
				c.hoist = nil
				c.curIndent = baseIndent + 1
				text := c.emitExprTop(node, false)
				armHoist := c.hoist
				c.hoist = savedHoist
				c.curIndent = baseIndent
				return armHoist, text
			}
			wrapBranch := func(node *clangNode, text string) string {
				if u := unwrapCasts(node); u != nil {
					node = u
				}
				if wrapped := c.decayBranchText(node, text); wrapped != text {
					return wrapped
				}
				if spelled := c.trackedBranchSpelling(node, text); spelled != text {
					return spelled
				}
				bt := mapCTypeToAhoy(node.qualType())
				// A bare floating literal types as `float` in Ahoy even
				// when the C branch type is f32: assigning it to an f32
				// temp is a checker type mismatch (FLT_MAX ternary arm).
				if c.canonType(typ) == "f32" && node.Kind == "FloatingLiteral" {
					return "f32(" + text + ")"
				}
				if bt == "" || c.canonType(bt) == c.canonType(typ) {
					return text
				}
				if isNumericAhoyType(c.canonType(bt)) && isNumericAhoyType(c.canonType(typ)) {
					// Canonical cast name (alias spellings like
					// stbi__uint32 misgenerate as function calls).
					// intptr_t(x) is not a checker-known cast; i64 is.
					if ct := c.canonType(typ); ct == "intptr_t" || ct == "uintptr_t" {
						return "i64(" + text + ")"
					}
					return c.canonType(typ) + "(" + text + ")"
				}
				return text
			}
			c.hoist = append(c.hoist, pre+"if "+cond+" then")
			aHoist, tv := emitArm(aNode)
			c.hoist = append(c.hoist, aHoist...)
			c.hoist = append(c.hoist, fmt.Sprintf("%s%s = %s", indentStr(baseIndent+1), tmp, wrapBranch(aNode, tv)))
			c.hoist = append(c.hoist, pre+"else")
			bHoist, fv := emitArm(bNode)
			c.hoist = append(c.hoist, bHoist...)
			c.hoist = append(c.hoist, fmt.Sprintf("%s%s = %s", indentStr(baseIndent+1), tmp, wrapBranch(bNode, fv)))
			c.hoist = append(c.hoist, pre+"$")
			return tmp
		}
		// Whole-ternary parens: bare `return c ?? a : b` does not parse.
		// A bare `(ident)` condition misreads as a lambda in declaration
		// position, so only parenthesize non-simple conditions.
		cond := condText
		if !preEmitted {
			cond = c.emitExprTop(kids[0], false)
		}
		if !isSimpleExprText(cond) {
			cond = "(" + cond + ")"
		}
		tv := c.trackedBranchSpelling(aNode, c.decayBranchText(aNode, c.emitExprTop(aNode, false)))
		fv := c.trackedBranchSpelling(bNode, c.decayBranchText(bNode, c.emitExprTop(bNode, false)))
		return "(" + cond + " ?? " + tv + " : " + fv + ")"

	case "CXXBoolLiteralExpr":
		// C++ `true`/`false` literals (no C equivalent node).
		if e.stringValue() == "true" {
			return "true"
		}
		return "false"

	case "IntegerLiteral":
		s := e.stringValue()
		if name, ok := c.defByValue[s]; ok {
			return name
		}
		if s == "" {
			return "0"
		}
		return s

	case "FloatingLiteral":
		s := e.stringValue()
		// C float literals must round as float (and stay float under
		// Ahoy codegen): a bare Ahoy literal in an f32 expression is
		// a C double, so e.g. int(x*s + 0.5) for f32 x*s differs from
		// C's float add at rounding boundaries (meshoptimizer oct
		// decode was off by one on 11 elements).
		isFloat := strings.TrimSpace(e.qualType()) == "float"
		bitSize := 64
		if isFloat {
			bitSize = 32
		}
		v, err := strconv.ParseFloat(s, bitSize)
		if err != nil {
			return s
		}
		out := strconv.FormatFloat(v, 'g', -1, bitSize)
		if !strings.ContainsAny(out, ".eE") {
			out += ".0"
		}
		if isFloat {
			return "f32(" + out + ")"
		}
		return out

	case "CharacterLiteral":
		var v int64
		if err := jsonUnmarshalInt(e.Value, &v); err != nil {
			return "0"
		}
		// Ahoy's 'x' spelling is a one-character *string* (it lowers
		// to a C string literal), so arithmetic/comparison on it
		// miscompiles (`*c - '0'` became `*c - "0"`). Emit the
		// numeric codepoint; char-typed targets get their cast from
		// the usual wrap logic, and switch cases fold to numbers
		// via evalConstNode regardless.
		return strconv.FormatInt(v, 10)

	case "StringLiteral":
		s := e.stringValue()
		if name, ok := c.defByValue[s]; ok {
			return name
		}
		return ahoyStringLiteral(s)

	case "DeclRefExpr":
		return c.emitDeclRef(e)

	case "MemberExpr":
		// Decayed-array param deref bases: `(*p).f` reads the first
		// row's element: substitute p[0] as the member base.
		if len(e.Inner) > 0 {
			if bu := unwrapCasts(e.Inner[0]); bu != nil && bu.Kind == "UnaryOperator" && bu.Opcode == "*" && len(bu.Inner) > 1 {
				if iu := unwrapCasts(bu.Inner[0]); iu != nil && iu.Kind == "DeclRefExpr" && iu.Referenced != nil && iu.Referenced.Kind == "ParmVarDecl" && isDecayedArrayParamQual(iu.qualType()) {
					m := *e
					m.Inner = []*clangNode{subscriptNode(iu, intLitNode0())}
					return c.emitExprTop(&m, top)
				}
			}
		}
		// Slot-decay pointer bases: `d[i].f` substitutes the array
		// base; direct `d->f` means element 0 (`arr[0].f`).
		if len(e.Inner) > 0 {
			if b := c.slotDecayBaseNode(e.Inner[0]); b != nil {
				m := *e
				m.Inner = []*clangNode{subscriptNode(b, c.slotDecayOffNode(e.Inner[0], b))}
				return c.emitExprTop(&m, top)
			}
			if sub := c.subSlotDecayRoot(e); sub != e {
				return c.emitExprTop(sub, top)
			}
		}
		// Punning-union accesses: leaf reads (u.rgba.r) become lane
		// reads over the scalar field; whole struct members and
		// byte-array decays have their own spellings.
		if len(nonNilNodes(e.Inner)) > 0 && (len(c.punningUnions) > 0 || len(c.scalarPunUnions) > 0) {
			baseNode := unwrapCasts(e.Inner[0])
			// Scalar-punning union reads: bitcast lane over storage.
			if baseNode != nil {
				if info, ok := c.scalarPunInfoForBase(baseNode); ok && e.Name != info.storageField {
					if ft, isField := info.fields[e.Name]; isField {
						if lane, lok := c.scalarPunLane(ft); lok {
							return fmt.Sprintf("%s(&%s.%s, 0)", lane, c.emitExprTop(baseNode, false), info.storageField)
						}
					}
				}
			}
			if baseNode != nil && baseNode.Kind == "MemberExpr" && len(nonNilNodes(baseNode.Inner)) > 0 {
				if ubase := unwrapCasts(baseNode.Inner[0]); ubase != nil {
					if info, ok := c.punningUnions[qualTypeBaseName(ubase.qualType())]; ok {
						if off, isLeaf := info.leaves[baseNode.Name+"."+e.Name]; isLeaf {
							return fmt.Sprintf("ptr_u8_at(&%s.%s, %d)", c.emitExprTop(ubase, false), info.scalarField, off)
						}
					}
				}
			}
			if baseNode != nil {
				if info, ok := c.punningUnions[qualTypeBaseName(baseNode.qualType())]; ok {
					if info.structNames[e.Name] {
						c.skip("union-struct-value", e.Name, e, "whole struct member of punning union used as a value; emitted 0")
						return "0"
					}
					if _, isArr := info.arrayFields[e.Name]; isArr {
						return "&" + c.emitExprTop(baseNode, false) + "." + info.scalarField
					}
				}
			}
		}
		if len(nonNilNodes(e.Inner)) == 0 {
			// Recovered AST (unknown base type): the base expression
			// was lost, but the field name survives. The function's
			// first pointer parameter is the overwhelmingly common
			// base for `->` accesses in such signatures.
			if c.recoveryBase != "" && e.Name != "" {
				return c.recoveryBase + "." + ahoyFieldIdent(e.Name)
			}
			return "0"
		}
		base := c.emitExprTop(e.Inner[0], false)
		if base == "0" && c.recoveryBase != "" {
			base = c.recoveryBase
		}
		// `^p.f` parses as ^(p.f) in Ahoy: a deref base needs parens
		// to keep member access on the pointee.
		if bu := unwrapCasts(e.Inner[0]); bu != nil && bu.Kind == "UnaryOperator" && bu.Opcode == "*" {
			base = "(" + base + ")"
		}
		return base + "." + ahoyFieldIdent(e.Name)

	case "ArraySubscriptExpr":
		if len(e.Inner) < 2 {
			return "0"
		}
		if sub := c.subSlotDecayRoot(e); sub != e {
			return c.emitExprTop(sub, top)
		}
		base, idx := e.Inner[0], e.Inner[1]
		if bu := unwrapCasts(base); bu != nil && bu.Kind == "DeclRefExpr" && bu.Referenced != nil &&
			bu.Referenced.Name == "argv" && c.isMain {
			return "argv(" + c.emitExprTop(idx, false) + ")"
		}
		indexText := c.emitExprTop(idx, false)
		// Flat read through a cast of a decayed-array param
		// (`((float *)p)[n]`): span rows on an outer-shell temp
		// via div/mod indices (impure indices bound once).
		if c.noHoist == 0 && !strings.HasPrefix(mapCTypeToAhoy(e.qualType()), "array[") {
			if bu := unwrapCasts(base); bu != nil && bu.Kind == "DeclRefExpr" && bu.Referenced != nil && bu.Referenced.Kind == "ParmVarDecl" && isDecayedArrayParamQual(bu.qualType()) && unwrapCasts(base) != base {
				if et := decayedArrayElemType(bu.qualType()); et != "" && !strings.Contains(et, "void") {
					if dims := arrayDimsFromQual(bu.qualType()); len(dims) >= 1 {
						// In-row const reads on a row-convention
						// callee are served by the row shell temp
						// below; the div/mod rewrite is for
						// outer/mixed shells.
						skipRewrite := false
						if cols := int64(dims[len(dims)-1]); cols > 0 {
							if v, ok := c.evalConstNode(idx, c.switchConstValues()); ok && v >= 0 && v < cols {
								for _, cand := range c.funcOrder {
									if cand.Name != c.curFunc || !c.funcHasBody(cand) {
										continue
									}
									pidx := -1
									pi := 0
									for _, ch := range cand.Inner {
										if ch != nil && ch.Kind == "ParmVarDecl" {
											if ch.ID == bu.Referenced.ID {
												pidx = pi
											}
											pi++
										}
									}
									if pidx >= 0 && c.paramRowConvention(c.curFunc, pidx) {
										skipRewrite = true
									}
								}
							}
						}
						if !skipRewrite {
							// Impure index: bind once (div/mod
							// segments would otherwise re-evaluate
							// the text per segment).
							effIdxText := indexText
							if !pureOffsetExpr(idx) {
								tmpI := c.nextTemp()
								c.hoist = append(c.hoist, fmt.Sprintf("%s%s: int = %s", indentStr(c.curIndent), tmpI, indexText))
								effIdxText = tmpI
							}
							tmp := c.nextTemp()
							c.hoist = append(c.hoist, fmt.Sprintf("%s%s: array[%s] = %s", indentStr(c.curIndent), tmp, et, c.emitExprTop(bu, false)))
							return tmp + flatIndexTextSuffix(effIdxText, dims)
						}
					}
				}
			}
		}
		// String-literal subscripts (macro-expanded `tag[0]` on
		// "typ1"): fold constant indices to the byte value; Ahoy
		// cannot subscript a literal.
		if bu := unwrapCasts(base); bu != nil && bu.Kind == "StringLiteral" {
			if iu := unwrapCasts(idx); iu != nil && iu.Kind == "IntegerLiteral" {
				contents := decodeCStringLiteral(bu.stringValue())
				if v, err := strconv.Atoi(strings.TrimSpace(iu.stringValue())); err == nil {
					if v >= 0 && v < len(contents) {
						return strconv.Itoa(int(contents[v]))
					}
					return "0"
				}
			}
			return "ptr_u8_at(" + c.emitExprTop(base, false) + ", " + indexText + ")"
		}
		if bu := unwrapCasts(base); bu != nil && bu.Kind == "MemberExpr" && len(c.punningUnions) > 0 && len(nonNilNodes(bu.Inner)) > 0 {
			if ubase := unwrapCasts(bu.Inner[0]); ubase != nil {
				if info, ok := c.punningUnions[qualTypeBaseName(ubase.qualType())]; ok {
					if _, isArr := info.arrayFields[bu.Name]; isArr {
						return fmt.Sprintf("ptr_u8_at(&%s.%s, %s)", c.emitExprTop(ubase, false), info.scalarField, indexText)
					}
				}
			}
		}
		if bu := unwrapCasts(base); bu != nil && bu.Kind == "MemberExpr" && c.isPackedField(bu) {
			// Packed-written byte field: reads are byte-lane reads
			// over the slot buffer (&field[0]), not the array shell.
			return "ptr_u8_at(&" + c.emitExprTop(base, false) + "[0], " + indexText + ")"
		}
		if c.isStringTypedDeclRef(unwrapCasts(base)) {
			// Packed byte table / char buffer held as an Ahoy string:
			// plain [] would yield a 1-char string (and byte_at is
			// strlen-bounded); pointer-lane reads give the byte.
			return "ptr_u8_at(" + c.emitExprTop(base, false) + ", " + indexText + ")"
		}
		if isCharPointerType(base.qualType()) && isDeclRefBase(base) {
			// Packed byte locals are malloc'd u8* buffers, not Ahoy
			// strings: byte_at would read through strlen semantics
			// and return -1 past the first NUL (sdefl's lxn table).
			if bu := unwrapCasts(base); bu != nil && bu.Kind == "DeclRefExpr" && bu.Referenced != nil && c.packedLocals[bu.Referenced.ID] {
				return "ptr_u8_at(" + c.emitExprTop(base, false) + ", " + indexText + ")"
			}
			// Signed char buffers are NOT Ahoy strings: byte_at+char()
			// loses the sign extension (`abs((signed char)b)` entropy
			// estimates collapsed to 0 for bytes >= 128, picking wrong
			// PNG filters). Read the raw byte and sign-extend via i8.
			if c.ahoyType(base.qualType()) == "i8*" {
				return "int(i8(ptr_u8_at(" + c.emitExprTop(base, false) + ", " + indexText + ")))"
			}
			// Ahoy string indexing yields string; byte_at+char() gives the
			// C char value (the shape char-buffer code actually uses).
			// Struct-field arrays keep plain [] indexing (no string methods).
			return "char(" + c.emitExprTop(base, false) + ".byte_at(" + indexText + "))"
		}
		if fn, isPtr := c.ptrAccessFns(base); isPtr {
			return fmt.Sprintf("%s(%s, %s)", fn, c.emitExprTop(base, false), indexText)
		}
		// `(*p)[i]` on a decayed-array param: the param's shell value
		// IS the pointed-to row; bind it typed so element reads
		// infer correctly (a bare ^p deref would fault in codegen).
		if bu := unwrapCasts(base); bu != nil && bu.Kind == "UnaryOperator" && bu.Opcode == "*" && len(bu.Inner) > 0 && c.noHoist == 0 {
			if iu := unwrapCasts(bu.Inner[0]); iu != nil && iu.Kind == "DeclRefExpr" && iu.Referenced != nil && iu.Referenced.Kind == "ParmVarDecl" && isDecayedArrayParamQual(iu.qualType()) {
				if et := decayedArrayElemType(iu.qualType()); et != "" {
					srcNode := iu
					if c.curFuncParamMixed(iu.Referenced.ID) {
						// Mixed callee normalized to the outer
						// shell: (*p) is row 0, typed as *p.
						srcNode = subscriptNode(iu, intLitNode0())
						srcNode.Type = bu.Type
					}
					tmp := c.nextTemp()
					c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s", indentStr(c.curIndent), tmp, et, c.emitExprTop(srcNode, false)))
					return tmp + "[" + indexText + "]"
				}
			}
		}
		// Element read on a decayed-array param shell itself
		// (`row[i]`, including slot-decay substitutions whose base
		// is the param from a `T *r = *row` binding): bind the
		// shell typed so the read infers the element type. Results
		// that are themselves arrays (row decays of ND params)
		// keep plain shell addressing.
		if bu := unwrapCasts(base); bu != nil && bu.Kind == "DeclRefExpr" && bu.Referenced != nil && bu.Referenced.Kind == "ParmVarDecl" && isDecayedArrayParamQual(bu.qualType()) && c.noHoist == 0 {
			if et := decayedArrayElemType(bu.qualType()); et != "" && !strings.Contains(et, "void") && !strings.HasPrefix(mapCTypeToAhoy(e.qualType()), "array[") {
				tmp := c.nextTemp()
				c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s", indentStr(c.curIndent), tmp, et, c.emitExprTop(bu, false)))
				return tmp + "[" + indexText + "]"
			}
		}
		// Chained read through a decayed array parameter (mapped
		// intptr_t): codegen cannot infer the element type from the
		// intptr_t base, so bind the row to a typed temp first.
		if bu := unwrapCasts(base); bu != nil && bu.Kind == "ArraySubscriptExpr" && c.noHoist == 0 {
			if rowType, ok := c.decayedRowType(bu); ok {
				rowText := c.emitExprTop(bu, false)
				tmp := c.nextTemp()
				c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s", indentStr(c.curIndent), tmp, rowType, rowText))
				return tmp + "[" + indexText + "]"
			}
		}
		return c.emitExprTop(base, false) + "[" + indexText + "]"

	case "InitListExpr":
		return c.emitInitList(e)

	case "CompoundLiteralExpr":
		if len(e.Inner) > 0 {
			return c.emitInitList(e.Inner[0])
		}
		return "0"

	case "CXXConstructExpr":
		// C++ default/aggregate construction (`Quadric Q;`): no-arg
		// constructs as `T{}`; a single InitListExpr arg is the
		// aggregate literal; a single value arg passes through.
		kids := nonNilNodes(e.Inner)
		if len(kids) == 0 {
			if t := c.ahoyType(e.qualType()); t != "" && t != "void" {
				if _, isStruct := c.structEmitted[t]; isStruct || c.structs[t] != nil {
					return t + "{}"
				}
			}
			return "0"
		}
		if len(kids) == 1 {
			if il := unwrapCasts(kids[0]); il != nil && il.Kind == "InitListExpr" {
				return c.emitInitList(il)
			}
			return c.emitExprTop(kids[0], top)
		}
		return "0"

	case "UnaryExprOrTypeTraitExpr":
		return c.emitSizeof(e)

	case "RecoveryExpr", "CXXDependentScopeMemberExpr":
		return c.emitRecovered(e, top)

	case "StmtExpr":
		return c.emitStmtExpr(e)

	case "GenericSelectionExpr", "AtomicExpr":
		c.skip("expr", e.Kind, e, "GNU/extended expression form not supported")
		return "0"
	}
	c.skip("expr", e.Kind, e, "unsupported expression kind")
	return "0"
}

// emitStmtExpr lowers a GNU statement expression `({ stmts; expr; })`
// by hoisting its statements before the enclosing statement and
// binding the final expression to a temp. Bails (skip + "0") on flow
// escapes that hoisting would misplace.
func (c *fullConverter) emitStmtExpr(e *clangNode) string {
	if c.noHoist > 0 {
		c.skip("stmt-expr", c.curFunc, e, "statement expression in a no-hoist context; emitted 0")
		return "0"
	}
	kids := nonNilNodes(e.Inner)
	if len(kids) != 1 || kids[0].Kind != "CompoundStmt" {
		c.skip("stmt-expr", c.curFunc, e, "malformed statement expression; emitted 0")
		return "0"
	}
	stmts := nonNilNodes(kids[0].Inner)
	if len(stmts) == 0 {
		return "0"
	}
	escape := false
	var scan func(n *clangNode, loopDepth, switchDepth int)
	scan = func(n *clangNode, loopDepth, switchDepth int) {
		if n == nil || escape {
			return
		}
		switch n.Kind {
		case "ReturnStmt", "GotoStmt", "LabelStmt":
			escape = true
			return
		case "BreakStmt":
			if loopDepth+switchDepth == 0 {
				escape = true
			}
			return
		case "ContinueStmt":
			if loopDepth == 0 {
				escape = true
			}
			return
		case "WhileStmt", "DoStmt", "ForStmt":
			loopDepth++
		case "SwitchStmt":
			switchDepth++
		}
		for _, ch := range n.Inner {
			scan(ch, loopDepth, switchDepth)
		}
	}
	for _, s := range stmts {
		scan(s, 0, 0)
	}
	if escape {
		c.skip("stmt-expr", c.curFunc, e, "statement expression contains flow escape (return/goto/break/continue); emitted 0")
		return "0"
	}
	last := stmts[len(stmts)-1]
	// Collect preceding statement lines locally: emitStmt's decl path
	// resets c.hoist, which would discard lines appended so far.
	savedHoist := append([]string{}, c.hoist...)
	var preLines []string
	for _, s := range stmts[:len(stmts)-1] {
		preLines = append(preLines, c.emitStmt(s, c.curIndent)...)
	}
	typ := mapCTypeToAhoy(e.qualType())
	if typ == "" || typ == "void" {
		preLines = append(preLines, c.emitStmt(last, c.curIndent)...)
		c.hoist = append(append(savedHoist, preLines...), c.takeHoist()...)
		return "0"
	}
	switch last.Kind {
	case "DeclStmt", "IfStmt", "WhileStmt", "DoStmt", "ForStmt", "SwitchStmt", "CompoundStmt", "ReturnStmt":
		c.skip("stmt-expr", c.curFunc, e, "statement expression ends in a statement, not an expression; emitted 0")
		return "0"
	}
	text := c.emitExprTop(last, false)
	tail := c.takeHoist()
	tmp := c.nextTemp()
	c.hoist = append(append(savedHoist, preLines...), tail...)
	c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s", indentStr(c.curIndent), tmp, typ, text))
	return tmp
}

var hexEscapeRe = regexp.MustCompile(`\\x([0-9a-fA-F]{2})`)

// ahoyStringLiteral adapts C escapes Ahoy may not share (\xNN printable).
func ahoyStringLiteral(s string) string {
	// Wide/char16 string literals (L"rb" in drwav's wfopen path): Ahoy
	// has no wide strings; decode the contents and re-encode when they
	// are plain printable bytes, else drop the prefix as best effort.
	for _, pfx := range []string{"u8", "u", "U", "L"} {
		if strings.HasPrefix(s, pfx+"\"") {
			contents := decodeCStringLiteral(s)
			ok := true
			var b strings.Builder
			b.WriteByte('"')
			for _, ch := range contents {
				switch {
				case ch == '"':
					b.WriteString(`\"`)
				case ch == '\\':
					b.WriteString(`\\`)
				case ch == '\n':
					b.WriteString(`\n`)
				case ch == '\t':
					b.WriteString(`\t`)
				case ch == '\r':
					b.WriteString(`\r`)
				case ch >= 32 && ch <= 126:
					b.WriteByte(ch)
				default:
					ok = false
				}
			}
			if ok {
				b.WriteByte('"')
				return b.String()
			}
			return strings.TrimPrefix(s, pfx)
		}
	}

	return hexEscapeRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := hexEscapeRe.FindStringSubmatch(m)
		v, err := strconv.ParseInt(sub[1], 16, 32)
		if err != nil || v < 32 || v >= 127 || v == '"' || v == '\\' {
			return m
		}
		return string(rune(v))
	})
}

var memberChainSliceRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\s*->\s*[A-Za-z_][A-Za-z0-9_]*)+`)

var simpleExprRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$|^[0-9]+$`)

func isSimpleExprText(s string) bool { return simpleExprRe.MatchString(s) }

func (c *fullConverter) hoistCall(e *clangNode) string {
	// Drain only the copy-back lines queued by THIS call: lines an
	// enclosing call queued for its packed arguments must survive
	// until after the enclosing call runs (a nested call in a later
	// argument would otherwise free the packed temp early).
	basePost := len(c.postHoist)
	text := c.emitCallTop(e, false)
	typ := mapCTypeToAhoy(e.qualType())
	if typ == "void" || typ == "" {
		if callCalleeName(e) == "free" {
			text = "unsafe: " + text
		}
		c.hoist = append(c.hoist, indentStr(c.curIndent)+text)
		c.hoist = append(c.hoist, c.drainPostHoistFrom(basePost)...)
		return "0"
	}
	tmp := c.nextTemp()
	c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s", indentStr(c.curIndent), tmp, typ, text))
	c.hoist = append(c.hoist, c.drainPostHoistFrom(basePost)...)
	return tmp
}

// emitCondPacked emits a condition expression with packed-decay
// materialization enabled (aliasing returns excluded via
// condPack, mirroring returnPackUnsafe). Returns the condition
// text, the hoist lines captured during emission (packed
// copy-ins), and queued packed copy-back lines. Callers bind the
// text to a temp and sequence copy-backs before branching when
// packedLines is non-empty. Assumes c.hoist was cleared.
func (c *fullConverter) emitCondPacked(node *clangNode) (string, []string, []string) {
	basePost := len(c.postHoist)
	savedSupp, savedCond := c.suppressPacked, c.condPack
	c.suppressPacked, c.condPack = false, true
	emitNode := node
	// Direct tracked-leaf conditions (`if (f ? r : r + 1)`,
	// comparisons and assignment-in-condition over a
	// decay-bound r): pack the leaf and rewrite its value
	// reads to the packed pointer, so every operand stays in
	// one universe. Copy-back drains with the packed lines
	// (sequenced before the branch by callers).
	if c.noHoist == 0 {
		// Bare-variable conditions keep the raw var read: for
		// call-bound tracked vars it carries NULL correctly
		// (pk+off substitution would never be null); for
		// decay-bound vars the shell value is truthy exactly
		// when the decay is.
		if u := unwrapCasts(node); u == nil || u.Kind != "DeclRefExpr" {
			if leaf, okL := c.trackedLeafForReturn(node); okL {
				leafText := c.emitExprTop(leaf, false)
				if pk, okP := c.tryPackedStructDecay(leaf, leafText); okP {
					pkBase := packedTempBaseName(pk)
					pkRef := &clangNode{Kind: "DeclRefExpr", Type: leaf.Type, Referenced: &clangRef{Name: pkBase, ID: pkBase}}
					var repl *clangNode
					if linfo, okI := c.slotDecayInfoNode(leaf); okI {
						if offN := c.slotDecayOffNode(leaf, linfo.base); !(offN != nil && offN.Kind == "IntegerLiteral" && offN.stringValue() == "0") {
							repl = addOffNode(pkRef, offN)
						}
					}
					if repl == nil {
						repl = pkRef
					}
					// A leaf bound from a call can hold NULL (no
					// match); pk+off substitution would never be
					// null. Guard the replacement so NULL-ness of
					// the raw var is preserved per occurrence.
					leafCopy := *leaf
					nullCond := &clangNode{Kind: "BinaryOperator", Opcode: "!=", Inner: []*clangNode{&leafCopy, intLitNode0()}}
					repl = &clangNode{Kind: "ConditionalOperator", Inner: []*clangNode{nullCond, repl, intLitNode0()}}
					emitNode = c.substituteLeafValue(node, leaf, repl)
				}
			}
		}
	}
	text := c.emitExprTop(emitNode, true)
	c.suppressPacked, c.condPack = savedSupp, savedCond
	return text, c.takeHoist(), c.drainPostHoistFrom(basePost)
}

// condCallRec accumulates packed-arg texts and the final call
// text for one designated condition call during its emission.
type condCallRec struct {
	ptrs    map[int]string
	retText string
}

// condSlotSite designates one aliasing (param+const/mixed)
// call inside a condition expression whose packed result must be
// replaced by the slot-base spelling (applyCondSlot).
type condSlotSite struct {
	callNode  *clangNode
	argNode   *clangNode
	aliasIdx  int // single-alias argument index (exact/mixed sites)
	slotText  string
	slotHoist []string
	mixed     bool
	deltaTmp  string
	divisor   string // delta divisor override (member-mixed slot stride)
	// twoArg (when non-nil): conditional arg0/arg1 returner;
	// slotText is computed at apply time from packed-result
	// identity across the two packed arguments.
	twoArg     *twoArgAliasInfo
	slotTextA  string
	slotTextB  string
	slotHoistA []string
	slotHoistB []string
	argA, argB *clangNode
	// Per-parameter runtime-delta temps + identity range total
	// (two-arg mixed shapes only).
	deltaTmpA, deltaTmpB string
	totalBytesA          string
}

// findCondAliasCalls returns every (pre-order) call in cond to
// a lib arg0-returner, a defined param+const/mixed-returning
// callee, or a two-argument conditional returner.
func (c *fullConverter) findCondAliasCalls(cond *clangNode) []*clangNode {
	var found []*clangNode
	var walk func(n *clangNode)
	walk = func(n *clangNode) {
		if n == nil {
			return
		}
		if n.Kind == "CallExpr" {
			if nm := callCalleeName(n); nm != "" {
				if _, _, _, ok := libArg0ReturnInfo(nm); ok {
					found = append(found, n)
				} else if c.definedFuncs[nm] && c.returnOffsetInfoFor(nm) != nil {
					found = append(found, n)
				} else if _, ok := c.returnTwoArgInfoFor(nm); ok {
					found = append(found, n)
				} else if _, ok := c.returnMemberAliasInfoFor(nm); ok {
					found = append(found, n)
				}
			}
		}
		for _, ch := range n.Inner {
			walk(ch)
		}
		for _, ch := range n.ArrayFiller {
			walk(ch)
		}
	}
	walk(cond)
	return found
}

// prepareOneCondSlot designates one aliasing call for packed
// emission with slot-spelling substitution (applyCondSlot).
func (c *fullConverter) prepareOneCondSlot(u *clangNode) *condSlotSite {
	info := c.returnOffsetInfoFor(callCalleeName(u))
	if info == nil {
		if idx, delta, mixed, ok := libArg0ReturnInfo(callCalleeName(u)); ok {
			info = &returnOffsetInfo{paramIdx: idx, delta: delta, mixed: mixed}
		}
	}
	if info == nil {
		if ti, ok2 := c.returnTwoArgInfoFor(callCalleeName(u)); ok2 {
			cargs2 := nonNilNodes(u.Inner)
			if ti.aIdx+1 < len(cargs2) && ti.bIdx+1 < len(cargs2) {
				spellFor := func(argNode *clangNode, delta int64, mixed bool, deltaTmp string) (string, []string, bool) {
					b, off, ok := c.slotBaseAndOffset(argNode)
					if !ok {
						return "", nil, false
					}
					if mixed {
						ref := &clangNode{Kind: "DeclRefExpr", Referenced: &clangRef{Name: deltaTmp, ID: deltaTmp}}
						return c.slotSpellingFromBase(b, addOffNode(off, ref))
					}
					if delta != 0 {
						off = addOffNode(off, intLitNodeV(strconv.FormatInt(delta, 10)))
					}
					return c.slotSpellingFromBase(b, off)
				}
				var dTmpA, dTmpB string
				if ti.aMixed {
					dTmpA = c.nextTemp()
				}
				if ti.bMixed {
					dTmpB = c.nextTemp()
				}
				stA, shA, okA2 := spellFor(cargs2[ti.aIdx+1], ti.aDelta, ti.aMixed, dTmpA)
				stB, shB, okB2 := spellFor(cargs2[ti.bIdx+1], ti.bDelta, ti.bMixed, dTmpB)
				if okA2 && okB2 {
					totalA := ""
					decline := false
					if ti.aMixed {
						if tb, okT := c.packTotalBytesText(cargs2[ti.aIdx+1]); okT {
							totalA = tb
						} else {
							decline = true
						}
					}
					if !decline {
						site := &condSlotSite{callNode: u, twoArg: &ti, slotTextA: stA, slotHoistA: shA, slotTextB: stB, slotHoistB: shB, argA: cargs2[ti.aIdx+1], argB: cargs2[ti.bIdx+1], deltaTmpA: dTmpA, deltaTmpB: dTmpB, totalBytesA: totalA}
						c.registerCondSlot(site)
						return site
					}
				}
			}
		}
		if mi, ok3 := c.returnMemberAliasInfoFor(callCalleeName(u)); ok3 {
			cargs3 := nonNilNodes(u.Inner)
			if mi.paramIdx+1 < len(cargs3) {
				argNode := cargs3[mi.paramIdx+1]
				if mi.mixed {
					dTmp := c.nextTemp()
					deltaRef := &clangNode{Kind: "DeclRefExpr", Referenced: &clangRef{Name: dTmp, ID: dTmp}}
					if st, sh, ok4 := c.memberSlotSpelling(argNode, &mi, deltaRef); ok4 {
						// Delta divides by the 8-byte slot stride.
						site := &condSlotSite{callNode: u, argNode: argNode, aliasIdx: mi.paramIdx, slotText: st, slotHoist: sh, mixed: true, deltaTmp: dTmp, divisor: "8"}
						c.registerCondSlot(site)
						return site
					}
				} else if st, sh, ok4 := c.memberSlotSpelling(argNode, &mi, nil); ok4 {
					site := &condSlotSite{callNode: u, argNode: argNode, aliasIdx: mi.paramIdx, slotText: st, slotHoist: sh}
					c.registerCondSlot(site)
					return site
				}
			}
		}
		return nil
	}
	cargs := nonNilNodes(u.Inner)
	if info.paramIdx+1 >= len(cargs) {
		return nil
	}
	argNode := cargs[info.paramIdx+1]
	site := &condSlotSite{callNode: u, argNode: argNode, aliasIdx: info.paramIdx}
	if !info.mixed {
		st, sh, ok := c.slotReturnSpelling(argNode, info.delta)
		if !ok {
			return nil
		}
		site.slotText, site.slotHoist = st, sh
	} else {
		b, off, ok := c.slotBaseAndOffset(argNode)
		if !ok {
			// strtok(NULL, ...) continuation: slot base via the
			// sequence's first argument.
			var fa *clangNode
			b, off, fa, ok = c.strtokSeqSlot(argNode)
			if ok {
				site.argNode = fa
			}
		}
		if !ok {
			return nil
		}
		site.deltaTmp = c.nextTemp()
		deltaRef := &clangNode{Kind: "DeclRefExpr", Referenced: &clangRef{Name: site.deltaTmp, ID: site.deltaTmp}}
		st, sh, ok := c.slotSpellingFromBase(b, addOffNode(off, deltaRef))
		if !ok {
			return nil
		}
		site.slotText, site.slotHoist = st, sh
		site.mixed = true
	}
	c.registerCondSlot(site)
	return site
}

// registerCondSlot marks a site's call designated and creates
// its packed-recording entry.
func (c *fullConverter) registerCondSlot(site *condSlotSite) {
	if c.condPackCalls == nil {
		c.condPackCalls = map[*clangNode]bool{}
	}
	if c.condRecs == nil {
		c.condRecs = map[*clangNode]*condCallRec{}
	}
	c.condPackCalls[site.callNode] = true
	c.condRecs[site.callNode] = &condCallRec{}
}

// prepareCondSlots designates every aliasing call in cond for
// packed emission with slot-spelling substitution. Call before
// emitting the condition; clearCondSlots after. Returns nil
// when a designation is already active (nested conditions:
// outer wins) or no call qualifies.
func (c *fullConverter) prepareCondSlots(cond *clangNode) []*condSlotSite {
	if len(c.condPackCalls) > 0 {
		return nil
	}
	var sites []*condSlotSite
	for _, u := range c.findCondAliasCalls(cond) {
		if s := c.prepareOneCondSlot(u); s != nil {
			sites = append(sites, s)
		}
	}
	if len(sites) == 0 {
		return nil
	}
	return sites
}

func (c *fullConverter) clearCondSlots() {
	c.condPackCalls = nil
	c.condRecs = nil
}

// applyCondSlots applies applyOneCondSlot for each designated
// site in discovery (emission) order. Applied reports whether
// any site substituted.
func (c *fullConverter) applyCondSlots(sites []*condSlotSite, condText string, condHoist, packedLines []string, indent int) (string, []string, []string, bool) {
	applied := false
	for _, site := range sites {
		var one bool
		condText, condHoist, packedLines, one = c.applyOneCondSlot(site, condText, condHoist, packedLines, indent)
		if one {
			applied = true
		}
	}
	return condText, condHoist, packedLines, applied
}

// applyOneCondSlot substitutes the slot spelling for one
// designated call's packed result in the emitted condition:
// binds the result temp (direct-call shape), inserts the
// runtime-delta declaration (mixed) and slot temp binds after
// the result bind and before copy-backs, and token-replaces the
// result temp in the condition text and later hoist lines
// (assignments). Returns condText, hoist lines, site packed
// lines, applied.
func (c *fullConverter) applyOneCondSlot(site *condSlotSite, condText string, condHoist, packedLines []string, indent int) (string, []string, []string, bool) {
	if site == nil {
		return condText, condHoist, packedLines, false
	}
	rec := c.condRecs[site.callNode]
	if rec == nil {
		return condText, condHoist, packedLines, false
	}
	if site.twoArg == nil && rec.ptrs[site.aliasIdx] == "" {
		return condText, condHoist, packedLines, false
	}
	pre := indentStr(indent)
	retTmp := ""
	bindIdx := -1
	for i, l := range condHoist {
		if rec.retText != "" && strings.HasSuffix(strings.TrimSpace(l), rec.retText) {
			t := strings.TrimSpace(l)
			if ci := strings.Index(t, ":"); ci > 0 {
				retTmp = strings.TrimSpace(t[:ci])
				bindIdx = i
			}
			break
		}
	}
	direct := false
	if retTmp == "" {
		if rec.retText == "" || condText != rec.retText {
			return condText, condHoist, packedLines, false
		}
		retTmp = c.nextTemp()
		retTyp := mapCTypeToAhoy(site.callNode.qualType())
		if retTyp == "" || strings.Contains(retTyp, "(") {
			retTyp = "intptr_t"
			if sig := c.funcs[callCalleeName(site.callNode)]; sig != nil && sig.ret != "" && !strings.Contains(sig.ret, "(") {
				retTyp = sig.ret
			}
		}
		if retTyp == "string" && site.mixed {
			// i64() on a string var traps; the mixed delta/guard
			// arithmetic needs the raw pointer value.
			retTyp = "u8 *"
		}
		condHoist = append(condHoist, fmt.Sprintf("%s%s: %s = %s", pre, retTmp, retTyp, condText))
		bindIdx = len(condHoist) - 1
		direct = true
	}
	// Mixed delta/guard arithmetic does i64(retTmp): on a
	// string-typed result temp that traps. Rebind through a u8*
	// temp (inserted right after the result bind) and use it for
	// the arithmetic; token substitution still targets retTmp.
	effRet := retTmp
	var ptrBindLine string
	needsPtr := site.mixed || (site.twoArg != nil && (site.twoArg.aMixed || site.twoArg.bMixed))
	if needsPtr && bindIdx >= 0 && bindIdx < len(condHoist) {
		bl := condHoist[bindIdx]
		if ci, ei := strings.Index(bl, ":"), strings.Index(bl, "="); ci >= 0 && ei > ci && strings.TrimSpace(bl[ci+1:ei]) == "string" {
			ptrTmp := c.nextTemp()
			ptrBindLine = fmt.Sprintf("%s%s: u8 * = %s", pre, ptrTmp, retTmp)
			effRet = ptrTmp
		}
	}
	replaceText := site.slotText
	if site.twoArg != nil {
		pkA := rec.ptrs[site.twoArg.aIdx]
		pkB := rec.ptrs[site.twoArg.bIdx]
		if pkA == "" || pkB == "" {
			return condText, condHoist, packedLines, false
		}
		var idCond string
		if site.twoArg.aMixed {
			pkABase := packedTempBaseName(pkA)
			idCond = fmt.Sprintf("((i64(%s) >= i64(%s)) and (i64(%s) < (i64(%s) + %s)))", effRet, pkABase, effRet, pkABase, site.totalBytesA)
		} else {
			deltaBytesA := "0"
			if site.twoArg.aDelta != 0 {
				deltaBytesA = fmt.Sprintf("(%d * %s)", site.twoArg.aDelta, c.packElemSizeText(site.argA))
			}
			idCond = fmt.Sprintf("((i64(%s) - i64(%s)) is %s)", retTmp, pkA, deltaBytesA)
		}
		replaceText = fmt.Sprintf("(%s ?? %s : %s)", idCond, site.slotTextA, site.slotTextB)
	} else if site.mixed {
		// Mixed lib callees (strtok/strchr family) can return
		// NULL: their runtime delta is then meaningless and the
		// bare slot spelling is a wild non-null address (wrong
		// truthiness). Preserve NULL through the substitution.
		replaceText = fmt.Sprintf("((i64(%s) is 0) ?? 0 : %s)", effRet, site.slotText)
	}
	re := regexp.MustCompile(`\b` + regexp.QuoteMeta(retTmp) + `\b`)
	if direct {
		condText = replaceText
	} else {
		condText = re.ReplaceAllString(condText, replaceText)
		for i := bindIdx + 1; i < len(condHoist); i++ {
			condHoist[i] = re.ReplaceAllString(condHoist[i], replaceText)
		}
	}
	var inserts []string
	if ptrBindLine != "" {
		inserts = append(inserts, ptrBindLine)
	}
	if site.twoArg != nil {
		if site.twoArg.aMixed {
			inserts = append(inserts, fmt.Sprintf("%s%s: int = ((i64(%s) - i64(%s)) / %s)", pre, site.deltaTmpA, effRet, rec.ptrs[site.twoArg.aIdx], c.packElemSizeText(site.argA)))
		}
		if site.twoArg.bMixed {
			inserts = append(inserts, fmt.Sprintf("%s%s: int = ((i64(%s) - i64(%s)) / %s)", pre, site.deltaTmpB, effRet, rec.ptrs[site.twoArg.bIdx], c.packElemSizeText(site.argB)))
		}
		inserts = append(inserts, site.slotHoistA...)
		inserts = append(inserts, site.slotHoistB...)
	} else {
		if site.mixed {
			divisor := c.packElemSizeText(site.argNode)
			if site.divisor != "" {
				divisor = site.divisor
			}
			inserts = append(inserts, fmt.Sprintf("%s%s: int = ((i64(%s) - i64(%s)) / %s)", pre, site.deltaTmp, effRet, rec.ptrs[site.aliasIdx], divisor))
		}
		inserts = append(inserts, site.slotHoist...)
	}
	tail := append([]string{}, condHoist[bindIdx+1:]...)
	condHoist = append(append(append([]string{}, condHoist[:bindIdx+1]...), inserts...), tail...)
	return condText, condHoist, packedLines, true
}

// bindCondPackedTemp binds (possibly caller-wrapped) condition
// text to a fresh temp, returning the declaration line and the
// temp name. fnWrapped means the text is a boolean wrap such as
// `(x is not null)`, so the temp is bool-typed.
func (c *fullConverter) bindCondPackedTemp(text string, node *clangNode, indent int, fnWrapped bool) (string, string) {
	typ := "bool"
	if !fnWrapped {
		typ = mapCTypeToAhoy(node.qualType())
		if typ == "" || typ == "void" || strings.Contains(typ, "(") {
			typ = "intptr_t"
		}
	}
	tmp := c.nextTemp()
	return fmt.Sprintf("%s%s: %s = %s", indentStr(indent), tmp, typ, text), tmp
}

// withPackedSuppressed runs f with packed-decay materialization
// disabled (condition emission: copy-back placement cannot be
// guaranteed around the branch/loop guard).
func (c *fullConverter) withPackedSuppressed(f func() string) string {
	saved := c.suppressPacked
	c.suppressPacked = true
	defer func() { c.suppressPacked = saved }()
	return f()
}

// drainPostHoist returns and clears queued post-call lines (packed
// copy-back loops queued by emitCall during argument emission).
func (c *fullConverter) drainPostHoist() []string {
	out := c.postHoist
	c.postHoist = nil
	return out
}

// drainPostHoistFrom returns and clears only the post-call lines
// queued at or after index base (nested-call scoping, see hoistCall).
func (c *fullConverter) drainPostHoistFrom(base int) []string {
	if base < 0 || base > len(c.postHoist) {
		base = 0
	}
	out := append([]string{}, c.postHoist[base:]...)
	c.postHoist = c.postHoist[:base]
	return out
}

// slotDecayInfo records a pointer variable decayed from a slot
// array (`T *d = arr`): element accesses substitute the array base
// (the variable itself only holds &arr[0] / the element box, whose
// packed addressing is garbage). offVar is a runtime int temp
// holding the cursor offset, updated at every +=/++/rebind site so
// accesses read arr[offVar + i] with the CURRENT cursor value
// (loop-carried cursors included).
type slotDecayInfo struct {
	base   *clangNode
	offVar string
}

func (c *fullConverter) slotDecayInfoNode(n *clangNode) (slotDecayInfo, bool) {
	u := unwrapCasts(n)
	if u == nil || u.Kind != "DeclRefExpr" || u.Referenced == nil || c.slotDecay == nil {
		return slotDecayInfo{}, false
	}
	info, ok := c.slotDecay[u.Referenced.ID]
	return info, ok
}

// decayedParamBaseNode reports whether a decay base node is a
// decayed-array parameter DeclRef (`float (*)[3]`/`T arr[][3]`
// params, mapped intptr_t shells).
func decayedParamBaseNode(b *clangNode) bool {
	u := unwrapCasts(b)
	return u != nil && u.Kind == "DeclRefExpr" && u.Referenced != nil && u.Referenced.Kind == "ParmVarDecl" && isDecayedArrayParamQual(u.qualType())
}

// isMixedParamRowBase reports whether a decay base is the row-0
// subscript of a mixed-convention parameter (the normalized
// outer-shell spelling of *param; see decayBaseAndOffset).
func (c *fullConverter) isMixedParamRowBase(b *clangNode) bool {
	u := unwrapCasts(b)
	if u == nil || u.Kind != "ArraySubscriptExpr" || len(u.Inner) != 2 {
		return false
	}
	iu := unwrapCasts(u.Inner[0])
	return iu != nil && iu.Kind == "DeclRefExpr" && iu.Referenced != nil && decayedParamBaseNode(iu) && isZeroIndexNode(u.Inner[1]) && c.curFuncParamMixed(iu.Referenced.ID)
}

// slotDecayBaseNode returns the recorded slot-array base node when
// n (unwrapped) is a DeclRef to a slot-decay pointer variable.
func (c *fullConverter) slotDecayBaseNode(n *clangNode) *clangNode {
	if info, ok := c.slotDecayInfoNode(n); ok {
		return info.base
	}
	return nil
}

// pureOffsetExpr reports whether an offset operand can be safely
// re-emitted at tracking sites (no calls, increments, assignments).
func pureOffsetExpr(n *clangNode) bool {
	if n == nil {
		return true
	}
	switch n.Kind {
	case "CallExpr", "CXXOperatorCallExpr", "CXXConstructExpr":
		return false
	}
	if n.Kind == "UnaryOperator" && (n.Opcode == "++" || n.Opcode == "--") {
		return false
	}
	if (n.Kind == "BinaryOperator" && n.Opcode == "=") || n.Kind == "CompoundAssignOperator" {
		return false
	}
	for _, ch := range n.Inner {
		if !pureOffsetExpr(ch) {
			return false
		}
	}
	for _, ch := range n.ArrayFiller {
		if !pureOffsetExpr(ch) {
			return false
		}
	}
	return true
}

// slotDecayBaseForInit resolves an initializer/rhs node to a
// slot-array base: direct array decay, &arr[0], another slot-decay
// variable, cursor arithmetic on either, or a defined call
// returning param+const (returnOffsetInfoFor). Packed
// locals/fields and string-held arrays are excluded.
func (c *fullConverter) slotDecayBaseForInit(n *clangNode) *clangNode {
	b, _, ok := c.decayBaseAndOffset(n)
	if !ok {
		return nil
	}
	return b
}

// decayBaseAndOffset resolves (base, offsetNode): the offset node
// is nil exactly when the cursor sits at the array base; non-nil
// nodes are pure (evaluated once into the offset temp at bind).
// memberArgElem resolves a struct-element expression for a
// member-alias argument: either decayBaseAndOffset's
// subscriptNode(base, off), or the identity element for
// address-of-member arguments (`&box.node`, `&boxes[i].node`)
// whose value is already the element. Packed-field chains
// decline.
func (c *fullConverter) memberArgElem(arg *clangNode) (*clangNode, bool) {
	if b, off, ok := c.decayBaseAndOffset(arg); ok {
		if off == nil {
			off = intLitNode0()
		}
		return subscriptNode(b, off), true
	}
	u := unwrapCasts(arg)
	if u == nil {
		return nil, false
	}
	if u.Kind == "UnaryOperator" && u.Opcode == "&" && len(u.Inner) > 0 {
		inner := unwrapCasts(u.Inner[0])
		if inner == nil {
			return nil, false
		}
		if inner.Kind == "MemberExpr" {
			for m := inner; m != nil && m.Kind == "MemberExpr"; {
				if c.isPackedField(m) || c.isPackedField2(m) {
					return nil, false
				}
				if len(m.Inner) == 0 {
					break
				}
				m = unwrapCasts(m.Inner[0])
			}
			return inner, true
		}
		if inner.Kind == "DeclRefExpr" {
			if mt := mapCTypeToAhoy(inner.qualType()); c.structEmitted[mt] != nil || c.structs[mt] != nil {
				return inner, true
			}
		}
		return nil, false
	}
	// Plain struct-pointer argument (DeclRef/MemberExpr/
	// ArraySubscript of `<Struct> *` type): the expression
	// itself is the element (member access on it
	// auto-dereferences in Ahoy). Bare struct-VALUE arguments
	// decline: returning a pointer into a by-value copy is
	// dangling in C, so no faithful tracking exists.
	if u.Kind == "DeclRefExpr" || u.Kind == "MemberExpr" || u.Kind == "ArraySubscriptExpr" {
		if mt := strings.TrimSpace(mapCTypeToAhoy(u.qualType())); strings.HasSuffix(mt, "*") {
			if st := strings.TrimSpace(strings.TrimSuffix(mt, "*")); c.structEmitted[st] != nil || c.structs[st] != nil {
				return u, true
			}
		}
	}
	return nil, false
}

func (c *fullConverter) decayBaseAndOffset(n *clangNode) (*clangNode, *clangNode, bool) {
	if n == nil {
		return nil, nil, false
	}
	if info, ok := c.slotDecayInfoNode(n); ok {
		var off *clangNode
		if info.offVar != "" {
			off = &clangNode{Kind: "DeclRefExpr", Referenced: &clangRef{Name: info.offVar, ID: info.offVar}}
		}
		return info.base, off, true
	}
	u := unwrapCasts(n)
	if u == nil {
		return nil, nil, false
	}
	switch u.Kind {
	case "UnaryOperator":
		// Decay-to-element-pointer binding (`T *r = *param`): *param
		// is the first row, decaying to its first element. The
		// param's shell value is the substitution base (cursor
		// tracking handles offsets from there). Other unary shapes
		// (`&arr[0]`) fall through to the generic handling below.
		if u.Opcode == "*" && len(u.Inner) > 0 {
			if inner := unwrapCasts(u.Inner[0]); inner != nil && inner.Kind == "DeclRefExpr" && inner.Referenced != nil && inner.Referenced.Kind == "ParmVarDecl" && isDecayedArrayParamQual(inner.qualType()) {
				if c.curFuncParamMixed(inner.Referenced.ID) {
					// Mixed-convention callee normalized to the
					// outer shell: *param is row 0 (param[0]),
					// typed as *param.
					rowNode := subscriptNode(inner, intLitNode0())
					rowNode.Type = u.Type
					return rowNode, nil, true
				}
				return inner, nil, true
			}
		}
		if u.Opcode == "&" && len(u.Inner) > 0 {
			// `&arr[i]`: 1D parent resolves to (arr, i); ND parent
			// resolves to the row node itself as base (arr[i], 0)
			// so substituted accesses chain correctly. Packed
			// locals/fields and string-held tables stay untracked
			// (their lane addressing is already correct).
			//
			// The index must be pure: tracking re-emits it into
			// the offset temp while the generic store emits the
			// RHS again, so an impure index (`&g.codes[avail++]`)
			// would double-evaluate and drift (stb_image GIF LZW
			// broke exactly this way). Impure indices stay
			// untracked (single-eval slot-address lanes).
			if sub := unwrapCasts(u.Inner[0]); sub != nil && sub.Kind == "ArraySubscriptExpr" && len(sub.Inner) == 2 && pureOffsetExpr(sub.Inner[1]) {
				if b, off, ok := c.decayBaseAndOffset(sub.Inner[0]); ok && !strings.Contains(c.ahoyType(b.qualType()), "array[array[") {
					return b, addOffNode(off, sub.Inner[1]), true
				}
				bu := unwrapCasts(sub.Inner[0])
				packedBase := bu != nil && ((bu.Kind == "DeclRefExpr" && bu.Referenced != nil && (c.packedLocals[bu.Referenced.ID] || c.isStringTypedDeclRef(bu))) || (bu.Kind == "MemberExpr" && (c.isPackedField(bu) || c.isPackedField2(bu))))
				if !packedBase {
					if mt := mapCTypeToAhoy(sub.qualType()); strings.HasPrefix(mt, "array[") && !strings.Contains(mt, "array[array[") {
						return sub, nil, true
					}
				}
			}
		}
	case "BinaryOperator":
		if (u.Opcode == "+" || u.Opcode == "-") && len(u.Inner) == 2 {
			if b, off, ok := c.decayBaseAndOffset(u.Inner[0]); ok {
				if !pureOffsetExpr(u.Inner[1]) {
					return nil, nil, false
				}
				if u.Opcode == "-" {
					return b, subOffNode(off, u.Inner[1]), true
				}
				return b, addOffNode(off, u.Inner[1]), true
			}
			if u.Opcode == "+" {
				if b, off, ok := c.decayBaseAndOffset(u.Inner[1]); ok {
					if !pureOffsetExpr(u.Inner[0]) {
						return nil, nil, false
					}
					return b, addOffNode(off, u.Inner[0]), true
				}
			}
		}
		return nil, nil, false
	case "ConditionalOperator":
		// Ternary over two decays of the same base (`f ? r : r + 1`):
		// track with a conditional offset node.
		if len(u.Inner) != 3 {
			return nil, nil, false
		}
		bt, ot, okT := c.decayBaseAndOffset(u.Inner[1])
		bf, of, okF := c.decayBaseAndOffset(u.Inner[2])
		if !okT || !okF {
			return nil, nil, false
		}
		sameBase := bt == bf
		if !sameBase && bt != nil && bf != nil && bt.Kind == "DeclRefExpr" && bf.Kind == "DeclRefExpr" && bt.Referenced != nil && bf.Referenced != nil && bt.Referenced.ID == bf.Referenced.ID {
			sameBase = true
		}
		if !sameBase {
			return nil, nil, false
		}
		if ot == nil {
			ot = intLitNode0()
		}
		if of == nil {
			of = intLitNode0()
		}
		return bt, &clangNode{Kind: "ConditionalOperator", Inner: []*clangNode{u.Inner[0], ot, of}}, true
	case "CallExpr":
		if info := c.returnOffsetInfoFor(callCalleeName(u)); info != nil && !info.mixed {
			args := nonNilNodes(u.Inner)
			if info.paramIdx+1 < len(args) {
				if b, off, ok := c.decayBaseAndOffset(args[info.paramIdx+1]); ok {
					if info.delta == 0 {
						return b, off, true
					}
					return b, addOffNode(off, intLitNodeV(strconv.FormatInt(info.delta, 10))), true
				}
			}
		}
		// Library arg0-returners with exact delta (memcpy family):
		// compose like defined param+const callees.
		if idx, delta, mixed, ok := libArg0ReturnInfo(callCalleeName(u)); ok && !mixed {
			args := nonNilNodes(u.Inner)
			if idx+1 < len(args) {
				if b, off, ok := c.decayBaseAndOffset(args[idx+1]); ok {
					if delta == 0 {
						return b, off, true
					}
					return b, addOffNode(off, intLitNodeV(strconv.FormatInt(delta, 10))), true
				}
			}
		}
		// Member-alias callees (`return d->buf;`): compose the
		// member path onto the argument's decay base. Mixed
		// (variable) deltas decline here: caller tracking goes
		// through mixedCallInitOff's member branch instead.
		if mi, ok := c.returnMemberAliasInfoFor(callCalleeName(u)); ok && !mi.mixed {
			args := nonNilNodes(u.Inner)
			if mi.paramIdx+1 < len(args) {
				if elem, ok := c.memberArgElem(args[mi.paramIdx+1]); ok {
					inner := elem
					for i, f := range mi.path {
						m := &clangNode{Kind: "MemberExpr", Name: f, Inner: []*clangNode{inner}}
						if i == len(mi.path)-1 {
							m.Type = mi.fieldType
						}
						inner = m
					}
					var doff *clangNode
					if mi.delta != 0 {
						doff = intLitNodeV(strconv.FormatInt(mi.delta, 10))
					}
					return inner, doff, true
				}
			}
		}
		// Callees returning a pointer to their own static array
		// (`static float *f(void) { static float s[3]; return identF(s); }`,
		// `static float *gat(int i) { return gbuf + i; }`): the
		// static is the substitution base; runtime offsets
		// referencing callee params substitute the call's
		// argument expressions.
		if b, off, ok := c.returnStaticDecayBase(callCalleeName(u)); ok {
			if off != nil {
				off = c.substituteCallParams(off, callCalleeName(u), nonNilNodes(u.Inner))
			}
			return b, off, true
		}
		return nil, nil, false
	}
	base := decayBaseNode(n)
	if base == nil || (base.Kind != "DeclRefExpr" && base.Kind != "MemberExpr" && base.Kind != "ArraySubscriptExpr") {
		return nil, nil, false
	}
	if base.Kind == "DeclRefExpr" && base.Referenced != nil && c.packedLocals[base.Referenced.ID] {
		return nil, nil, false
	}
	if base.Kind == "MemberExpr" && (c.isPackedField(base) || c.isPackedField2(base)) {
		return nil, nil, false
	}
	if c.isStringTypedDeclRef(base) {
		return nil, nil, false
	}
	mapped := c.ahoyType(base.qualType())
	if !strings.HasPrefix(mapped, "array[") || strings.Contains(mapped, "array[array[") {
		return nil, nil, false
	}
	return base, nil, true
}

type returnOffsetInfo struct {
	paramIdx int
	delta    int64
	// mixed: returns resolve to the same param with DIFFERENT
	// const deltas (conditional/mixed shapes). delta is then
	// meaningless (first seen); consumers that need an exact
	// delta must check !mixed. Return-position packing handles
	// mixed callees via a runtime pointer-difference offset.
	mixed bool
}

// returnOffsetInfoFor analyzes a defined function whose every
// return is `paramP`, `paramP + const`, or `paramP - const`: the
// decayed-pointer helpers (tail2(p) { return p + 2; }). Anything
// else (mixed results, non-const deltas, other return shapes) is
// unsupported (nil). Results are cached (nil = unsupported).
func (c *fullConverter) returnOffsetInfoFor(name string) *returnOffsetInfo {
	if name == "" || !c.definedFuncs[name] {
		return nil
	}
	if c.retOffsetCache == nil {
		c.retOffsetCache = map[string]*returnOffsetInfo{}
	}
	if info, ok := c.retOffsetCache[name]; ok {
		return info
	}
	if c.retOffsetBusy == nil {
		c.retOffsetBusy = map[string]bool{}
	}
	if c.retOffsetBusy[name] {
		return nil // composition cycle (direct recursion)
	}
	c.retOffsetBusy[name] = true
	var result *returnOffsetInfo
	defer func() {
		c.retOffsetCache[name] = result
		delete(c.retOffsetBusy, name)
	}()
	var fn *clangNode
	for _, cand := range c.funcOrder {
		if cand.Name == name && c.funcHasBody(cand) {
			fn = cand
			break
		}
	}
	if fn == nil {
		return nil
	}
	sig := c.funcs[name]
	if sig == nil || sig.ret == "" || sig.ret == "void" {
		return nil
	}
	var params []*clangNode
	for _, ch := range fn.Inner {
		if ch != nil && ch.Kind == "ParmVarDecl" {
			params = append(params, ch)
		}
	}
	body := c.funcBody(fn)
	if body == nil {
		return nil
	}
	paramIdxOf := func(n *clangNode) (int, bool) {
		uu := unwrapCasts(n)
		if uu == nil || uu.Kind != "DeclRefExpr" || uu.Referenced == nil {
			return 0, false
		}
		for i, p := range params {
			if p.ID == uu.Referenced.ID {
				return i, true
			}
		}
		return 0, false
	}
	// Resolver: an expression's (paramIdx, delta) provenance,
	// composing through decay-bound locals (`float *r = *p`),
	// param±const arithmetic, and param+const-returning calls
	// (`return identF(r)`), so relay helpers classify too.
	type ptrRes struct {
		idx   int
		delta int64
		mixed bool // provenance passes through a mixed-delta callee
	}
	env := map[string]ptrRes{}
	isIntOffsetNode := func(n *clangNode) bool {
		uu := unwrapCasts(n)
		if uu == nil {
			return false
		}
		mt := strings.TrimSpace(mapCTypeToAhoy(uu.qualType()))
		return !(strings.HasSuffix(mt, "*") || mt == "string" || mt == "intptr_t" || mt == "uintptr_t" || strings.HasPrefix(mt, "array["))
	}
	var resolve func(n *clangNode) (ptrRes, bool)
	resolve = func(n *clangNode) (ptrRes, bool) {
		u := unwrapCasts(n)
		if u == nil {
			return ptrRes{}, false
		}
		switch u.Kind {
		case "DeclRefExpr":
			if u.Referenced == nil {
				return ptrRes{}, false
			}
			// Env first: mutated params carry adjusted provenance
			// in env (seeded by the walk's assignment handling).
			if r, ok := env[u.Referenced.ID]; ok {
				return r, true
			}
			if pi, ok := paramIdxOf(u); ok {
				return ptrRes{idx: pi}, true
			}
			return ptrRes{}, false
		case "UnaryOperator":
			// `*param` decay / `*local` over a decay-bound local.
			if u.Opcode == "*" && len(u.Inner) > 0 {
				inner := unwrapCasts(u.Inner[0])
				if inner != nil && inner.Kind == "DeclRefExpr" && inner.Referenced != nil {
					if _, isEnv := env[inner.Referenced.ID]; isEnv {
						return resolve(u.Inner[0])
					}
					if isDecayedArrayParamQual(inner.qualType()) {
						return resolve(u.Inner[0])
					}
				}
			}
			if (u.Opcode == "++" || u.Opcode == "--") && len(u.Inner) == 1 {
				r, ok := resolve(u.Inner[0])
				if !ok {
					return ptrRes{}, false
				}
				if u.IsPostfix {
					return r, true
				}
				if u.Opcode == "++" {
					r.delta++
				} else {
					r.delta--
				}
				return r, true
			}
			if u.Opcode == "&" && len(u.Inner) == 1 {
				// `&a[i]`: address-of-element provenance is the
				// base pointer provenance plus the index delta.
				if inner := unwrapCasts(u.Inner[0]); inner != nil && inner.Kind == "ArraySubscriptExpr" && len(inner.Inner) == 2 {
					r, ok := resolve(inner.Inner[0])
					if !ok {
						return ptrRes{}, false
					}
					if v, okc := c.evalConstNode(inner.Inner[1], c.switchConstValues()); okc {
						r.delta += v
						return r, true
					}
					if isIntOffsetNode(inner.Inner[1]) {
						r.mixed = true
						r.delta = 0
						return r, true
					}
				}
				return ptrRes{}, false
			}
			return ptrRes{}, false
		case "BinaryOperator":
			if (u.Opcode == "+" || u.Opcode == "-") && len(u.Inner) == 2 {
				// A variable (non-const) offset operand is a
				// runtime delta: mixed provenance, recovered by
				// pointer difference at designated sites. The
				// offset side must be integer-typed (pointer +
				// pointer is not a param offset).
				isIntOffset := func(n *clangNode) bool {
					uu := unwrapCasts(n)
					if uu == nil {
						return false
					}
					mt := strings.TrimSpace(mapCTypeToAhoy(uu.qualType()))
					return !(strings.HasSuffix(mt, "*") || mt == "string" || mt == "intptr_t" || mt == "uintptr_t" || strings.HasPrefix(mt, "array["))
				}
				if r, ok := resolve(u.Inner[0]); ok {
					if v, ok := c.evalConstNode(u.Inner[1], c.switchConstValues()); ok {
						if u.Opcode == "-" {
							v = -v
						}
						r.delta += v
						return r, true
					}
					if isIntOffset(u.Inner[1]) {
						r.mixed = true
						r.delta = 0
						return r, true
					}
					return ptrRes{}, false
				}
				if u.Opcode == "+" {
					if r, ok := resolve(u.Inner[1]); ok {
						if v, ok := c.evalConstNode(u.Inner[0], c.switchConstValues()); ok {
							r.delta += v
							return r, true
						}
						if isIntOffset(u.Inner[0]) {
							r.mixed = true
							r.delta = 0
							return r, true
						}
					}
				}
			}
			return ptrRes{}, false
		case "ConditionalOperator":
			// `f ? a : a + 1` (mixed when deltas differ) and
			// `f ? a : NULL` (mixed with the NULL guard at
			// designated sites) keep param provenance.
			if len(u.Inner) != 3 {
				return ptrRes{}, false
			}
			rt, okT := resolve(u.Inner[1])
			rf, okF := resolve(u.Inner[2])
			if okT && okF {
				if rt.idx != rf.idx {
					return ptrRes{}, false
				}
				if rt.mixed || rf.mixed || rt.delta != rf.delta {
					return ptrRes{idx: rt.idx, mixed: true}, true
				}
				return rt, true
			}
			if okT && !okF && isNullLiteralNode(u.Inner[2]) {
				rt.mixed = true
				rt.delta = 0
				return rt, true
			}
			if okF && !okT && isNullLiteralNode(u.Inner[1]) {
				rf.mixed = true
				rf.delta = 0
				return rf, true
			}
			return ptrRes{}, false
		case "CallExpr":
			cn := callCalleeName(u)
			info := c.returnOffsetInfoFor(cn)
			if info == nil {
				if idx, delta, mixed, ok := libArg0ReturnInfo(cn); ok {
					info = &returnOffsetInfo{paramIdx: idx, delta: delta, mixed: mixed}
				}
			}
			if info == nil {
				return ptrRes{}, false
			}
			args := nonNilNodes(u.Inner)
			if info.paramIdx+1 >= len(args) {
				return ptrRes{}, false
			}
			r, ok := resolve(args[info.paramIdx+1])
			if !ok {
				return ptrRes{}, false
			}
			if info.mixed {
				// Mixed-delta inner callee: provenance passes
				// through as mixed (exact delta unknowable).
				r.mixed = true
				r.delta = 0
				return r, true
			}
			r.delta += info.delta
			return r, true
		}
		return ptrRes{}, false
	}
	var walk func(n *clangNode) bool
	walk = func(n *clangNode) bool {
		if n == nil {
			return true
		}
		// Track decay-bound locals in document order so later
		// returns through them resolve to the param.
		if n.Kind == "VarDecl" {
			kids := nonNilNodes(n.Inner)
			if len(kids) > 0 && n.ID != "" {
				if r, ok := resolve(kids[len(kids)-1]); ok {
					env[n.ID] = r
				}
			}
			return true
		}
		// Track assignments flow-insensitively (document order):
		// rebinding to a different param drops provenance,
		// same-param merges go mixed (always sound for the
		// runtime-delta consumers), unresolved RHS drops.
		if n.Kind == "BinaryOperator" && n.Opcode == "=" && len(n.Inner) == 2 {
			if lu := unwrapCasts(n.Inner[0]); lu != nil && lu.Kind == "DeclRefExpr" && lu.Referenced != nil && lu.Referenced.ID != "" {
				lid := lu.Referenced.ID
				if r, ok := resolve(n.Inner[1]); ok {
					if prev, exists := env[lid]; exists {
						if prev.idx != r.idx {
							delete(env, lid)
						} else if prev.mixed || r.mixed || prev.delta != r.delta {
							env[lid] = ptrRes{idx: r.idx, mixed: true}
						} else {
							env[lid] = r
						}
					} else {
						env[lid] = r
					}
				} else {
					delete(env, lid)
				}
			}
			return true
		}
		if n.Kind == "UnaryOperator" && (n.Opcode == "++" || n.Opcode == "--") && len(n.Inner) == 1 {
			if lu := unwrapCasts(n.Inner[0]); lu != nil && lu.Kind == "DeclRefExpr" && lu.Referenced != nil && lu.Referenced.ID != "" {
				prev, exists := env[lu.Referenced.ID]
				if !exists {
					if pi, okP := paramIdxOf(lu); okP {
						prev, exists = ptrRes{idx: pi}, true
					}
				}
				if exists {
					if n.Opcode == "++" {
						prev.delta++
					} else {
						prev.delta--
					}
					env[lu.Referenced.ID] = prev
				}
			}
			return true
		}
		if n.Kind == "CompoundAssignOperator" && len(n.Inner) == 2 {
			if lu := unwrapCasts(n.Inner[0]); lu != nil && lu.Kind == "DeclRefExpr" && lu.Referenced != nil && lu.Referenced.ID != "" {
				lid := lu.Referenced.ID
				prev, exists := env[lid]
				if !exists {
					if pi, okP := paramIdxOf(lu); okP {
						prev, exists = ptrRes{idx: pi}, true
					}
				}
				if exists {
					if v, ok := c.evalConstNode(n.Inner[1], c.switchConstValues()); ok && (n.Opcode == "+=" || n.Opcode == "-=") {
						if n.Opcode == "-=" {
							v = -v
						}
						prev.delta += v
						env[lid] = prev
					} else {
						prev.mixed = true
						prev.delta = 0
						env[lid] = prev
					}
				}
			}
			return true
		}
		if n.Kind == "ReturnStmt" {
			kids := nonNilNodes(n.Inner)
			if len(kids) == 0 {
				return false
			}
			r, ok := resolve(kids[0])
			if !ok {
				return false
			}
			if result == nil {
				result = &returnOffsetInfo{paramIdx: r.idx, delta: r.delta, mixed: r.mixed}
			} else if result.paramIdx != r.idx {
				return false
			} else if r.mixed || r.delta != result.delta {
				result.mixed = true
			}
			return true
		}
		for _, ch := range n.Inner {
			if !walk(ch) {
				return false
			}
		}
		return true
	}
	if !walk(body) || result == nil {
		result = nil
		return nil
	}
	return result
}

// returnStaticDecayBase analyzes a zero-arg callee whose every
// return resolves (through ident-style calls and ±const) to a
// pointer into one static/local array variable, returning that
// base node and offset. Used for caller-side slot-decay tracking
// of `T *q = f()` where f returns its own static storage.
func (c *fullConverter) returnStaticDecayBase(name string) (*clangNode, *clangNode, bool) {
	if name == "" || !c.definedFuncs[name] {
		return nil, nil, false
	}
	key := "static:" + name
	if c.retOffsetBusy == nil {
		c.retOffsetBusy = map[string]bool{}
	}
	if c.retOffsetBusy[key] {
		return nil, nil, false
	}
	c.retOffsetBusy[key] = true
	defer delete(c.retOffsetBusy, key)
	var fn *clangNode
	for _, cand := range c.funcOrder {
		if cand.Name == name && c.funcHasBody(cand) {
			fn = cand
			break
		}
	}
	if fn == nil {
		return nil, nil, false
	}
	// Params are allowed: param-derived returns simply fail
	// resolution below (param provenance is returnOffsetInfoFor's
	// job; independently-derived relay returns still compose).
	body := c.funcBody(fn)
	if body == nil {
		return nil, nil, false
	}
	type staticRes struct {
		base *clangNode
		off  *clangNode // nil = element 0; may reference this fn's params (substituted at call sites)
	}
	env := map[string]staticRes{}
	var resolve func(n *clangNode) (staticRes, bool)
	resolve = func(n *clangNode) (staticRes, bool) {
		u := unwrapCasts(n)
		if u == nil {
			return staticRes{}, false
		}
		switch u.Kind {
		case "DeclRefExpr":
			if u.Referenced == nil {
				return staticRes{}, false
			}
			if r, ok := env[u.Referenced.ID]; ok {
				return r, true
			}
			decl := c.declByID[u.Referenced.ID]
			if decl != nil && strings.HasPrefix(mapCTypeToAhoy(decl.qualType()), "array[") {
				// Only file-scope slot storage is nameable from
				// callers; function-local statics are callee-scoped
				// (and usually packed-backed, correctly handled by
				// plain pointer values).
				if c.packedLocals[decl.ID] || !c.globalIDs[decl.ID] {
					return staticRes{}, false
				}
				return staticRes{base: u}, true
			}
			return staticRes{}, false
		case "UnaryOperator":
			if (u.Opcode == "++" || u.Opcode == "--") && len(u.Inner) == 1 {
				r, ok := resolve(u.Inner[0])
				if !ok {
					return staticRes{}, false
				}
				if u.IsPostfix {
					return r, true
				}
				if u.Opcode == "++" {
					r.off = addOffNode(r.off, intLitNodeV("1"))
				} else {
					r.off = subOffNode(r.off, intLitNodeV("1"))
				}
				return r, true
			}
			if u.Opcode == "&" && len(u.Inner) == 1 {
				if inner := unwrapCasts(u.Inner[0]); inner != nil && inner.Kind == "ArraySubscriptExpr" && len(inner.Inner) == 2 {
					r, ok := resolve(inner.Inner[0])
					if !ok {
						return staticRes{}, false
					}
					if v, okc := c.evalConstNode(inner.Inner[1], c.switchConstValues()); okc {
						r.off = addOffNode(r.off, intLitNodeV(strconv.FormatInt(v, 10)))
						return r, true
					}
					if uu := unwrapCasts(inner.Inner[1]); uu != nil && pureOffsetExpr(uu) {
						mt := strings.TrimSpace(mapCTypeToAhoy(uu.qualType()))
						if !(strings.HasSuffix(mt, "*") || mt == "string" || mt == "intptr_t" || mt == "uintptr_t" || strings.HasPrefix(mt, "array[")) {
							r.off = addOffNode(r.off, inner.Inner[1])
							return r, true
						}
					}
				}
				return staticRes{}, false
			}
			return staticRes{}, false
		case "ConditionalOperator":
			if len(u.Inner) != 3 {
				return staticRes{}, false
			}
			rt, okT := resolve(u.Inner[1])
			rf, okF := resolve(u.Inner[2])
			if !okT || !okF || rt.base == nil || rf.base == nil || rt.base.Referenced == nil || rf.base.Referenced == nil || rt.base.Referenced.ID != rf.base.Referenced.ID {
				return staticRes{}, false
			}
			ot, of := rt.off, rf.off
			if ot == nil {
				ot = intLitNode0()
			}
			if of == nil {
				of = intLitNode0()
			}
			return staticRes{base: rt.base, off: &clangNode{Kind: "ConditionalOperator", Inner: []*clangNode{u.Inner[0], ot, of}}}, true
		case "BinaryOperator":
			if (u.Opcode == "+" || u.Opcode == "-") && len(u.Inner) == 2 {
				isIntOffset := func(n *clangNode) bool {
					uu := unwrapCasts(n)
					if uu == nil || !pureOffsetExpr(uu) {
						return false
					}
					mt := strings.TrimSpace(mapCTypeToAhoy(uu.qualType()))
					return !(strings.HasSuffix(mt, "*") || mt == "string" || mt == "intptr_t" || mt == "uintptr_t" || strings.HasPrefix(mt, "array["))
				}
				if r, ok := resolve(u.Inner[0]); ok {
					if v, ok := c.evalConstNode(u.Inner[1], c.switchConstValues()); ok {
						if u.Opcode == "-" {
							v = -v
						}
						r.off = addOffNode(r.off, intLitNodeV(strconv.FormatInt(v, 10)))
						return r, true
					}
					if isIntOffset(u.Inner[1]) {
						if u.Opcode == "-" {
							r.off = subOffNode(r.off, u.Inner[1])
						} else {
							r.off = addOffNode(r.off, u.Inner[1])
						}
						return r, true
					}
				}
				if u.Opcode == "+" {
					if r, ok := resolve(u.Inner[1]); ok {
						if v, ok := c.evalConstNode(u.Inner[0], c.switchConstValues()); ok {
							r.off = addOffNode(r.off, intLitNodeV(strconv.FormatInt(v, 10)))
							return r, true
						}
						if isIntOffset(u.Inner[0]) {
							r.off = addOffNode(r.off, u.Inner[0])
							return r, true
						}
					}
				}
			}
			return staticRes{}, false
		case "CallExpr":
			cn := callCalleeName(u)
			if info := c.returnOffsetInfoFor(cn); info != nil && !info.mixed {
				args := nonNilNodes(u.Inner)
				if info.paramIdx+1 >= len(args) {
					return staticRes{}, false
				}
				r, ok := resolve(args[info.paramIdx+1])
				if !ok {
					return staticRes{}, false
				}
				if info.delta != 0 {
					r.off = addOffNode(r.off, intLitNodeV(strconv.FormatInt(info.delta, 10)))
				}
				return r, true
			}
			if idx, delta, mixed, ok := libArg0ReturnInfo(cn); ok && !mixed {
				args := nonNilNodes(u.Inner)
				if idx+1 >= len(args) {
					return staticRes{}, false
				}
				r, ok := resolve(args[idx+1])
				if !ok {
					return staticRes{}, false
				}
				if delta != 0 {
					r.off = addOffNode(r.off, intLitNodeV(strconv.FormatInt(delta, 10)))
				}
				return r, true
			}
			// Independent callee returning its own static storage:
			// the result base is the callee's static base (const
			// offsets only across the boundary: runtime offsets
			// reference callee params, substituted at call sites
			// by decayBaseAndOffset, not here).
			if b, off, ok := c.returnStaticDecayBase(cn); ok {
				dr := int64(0)
				if off != nil {
					if v, vok := c.evalConstNode(off, c.switchConstValues()); vok {
						dr = v
					} else {
						return staticRes{}, false
					}
				}
				res := staticRes{base: b}
				if dr != 0 {
					res.off = intLitNodeV(strconv.FormatInt(dr, 10))
				}
				return res, true
			}
			return staticRes{}, false
		}
		return staticRes{}, false
	}
	var result *staticRes
	okAll := true
	var walk func(n *clangNode)
	walk = func(n *clangNode) {
		if n == nil || !okAll {
			return
		}
		if n.Kind == "VarDecl" {
			kids := nonNilNodes(n.Inner)
			if len(kids) > 0 && n.ID != "" {
				if r, ok := resolve(kids[len(kids)-1]); ok {
					env[n.ID] = r
				}
			}
			return
		}
		if n.Kind == "UnaryOperator" && (n.Opcode == "++" || n.Opcode == "--") && len(n.Inner) == 1 {
			if lu := unwrapCasts(n.Inner[0]); lu != nil && lu.Kind == "DeclRefExpr" && lu.Referenced != nil && lu.Referenced.ID != "" {
				if prev, exists := env[lu.Referenced.ID]; exists {
					if n.Opcode == "++" {
						prev.off = addOffNode(prev.off, intLitNodeV("1"))
					} else {
						prev.off = subOffNode(prev.off, intLitNodeV("1"))
					}
					env[lu.Referenced.ID] = prev
				}
			}
			return
		}
		if n.Kind == "ReturnStmt" {
			kids := nonNilNodes(n.Inner)
			if len(kids) == 0 {
				okAll = false
				return
			}
			r, ok := resolve(kids[0])
			if !ok {
				okAll = false
				return
			}
			if result == nil {
				rr := r
				result = &rr
			} else if !c.staticOffEqual(result.off, r.off) || result.base.Referenced == nil || r.base.Referenced == nil || result.base.Referenced.ID != r.base.Referenced.ID {
				okAll = false
			}
			return
		}
		for _, ch := range n.Inner {
			walk(ch)
		}
	}
	walk(body)
	if !okAll || result == nil {
		return nil, nil, false
	}
	return result.base, result.off, true
}

// staticOffEqual compares offset trees: nil ~ 0, consts by
// value, otherwise node identity.
func (c *fullConverter) staticOffEqual(a, b *clangNode) bool {
	if a == nil && b == nil {
		return true
	}
	if a == b {
		return true
	}
	if a == nil {
		if v, ok := c.evalConstNode(b, c.switchConstValues()); ok {
			return v == 0
		}
		return false
	}
	if b == nil {
		if v, ok := c.evalConstNode(a, c.switchConstValues()); ok {
			return v == 0
		}
		return false
	}
	va, oka := c.evalConstNode(a, c.switchConstValues())
	vb, okb := c.evalConstNode(b, c.switchConstValues())
	return oka && okb && va == vb
}

// substituteCallParams replaces callee-param DeclRefs in a
// static-offset tree with the call's argument nodes.
func (c *fullConverter) substituteCallParams(off *clangNode, callee string, args []*clangNode) *clangNode {
	if off == nil {
		return nil
	}
	var fn *clangNode
	for _, cand := range c.funcOrder {
		if cand.Name == callee && c.funcHasBody(cand) {
			fn = cand
			break
		}
	}
	if fn == nil {
		return off
	}
	var params []*clangNode
	for _, ch := range fn.Inner {
		if ch != nil && ch.Kind == "ParmVarDecl" {
			params = append(params, ch)
		}
	}
	var rec func(n *clangNode) *clangNode
	rec = func(n *clangNode) *clangNode {
		if n == nil {
			return n
		}
		if n.Kind == "DeclRefExpr" && n.Referenced != nil {
			for i, p := range params {
				if p.ID == n.Referenced.ID && i+1 < len(args) {
					return args[i+1]
				}
			}
			return n
		}
		if len(n.Inner) == 0 {
			return n
		}
		cp := *n
		cp.Inner = make([]*clangNode, len(n.Inner))
		for i, ch := range n.Inner {
			cp.Inner[i] = rec(ch)
		}
		return &cp
	}
	return rec(off)
}

// strtokSeqState remembers a function-local strtok sequence:
// the first call's packed temp is kept alive (never freed) so
// libc's saved cursor stays valid; continuation calls
// (strtok(NULL, d)) copy the slot buffer back into the temp
// before the call and copy the mutated temp out after, so the
// runtime-delta slot spelling (and tracked-token writes through
// the slot) stay coherent.
type strtokSeqState struct {
	pk        string // packed offset text (base + first-arg offset)
	pkBase    string // packed temp base name (copy loops, free strip)
	slotTemp  string // typed slot-array temp bound at the first call
	setFn     string // ptr_set_* for the element lane
	atFn      string // ptr_*_at for the element lane
	castName  string // element cast for copy-back stores
	firstArg  *clangNode
	firstBase *clangNode
	firstOff  *clangNode
	firstCall *clangNode // unwrapCasts(first call node)
	// TU-level sequence (cross-function): the packed buffer and
	// slot base/offset live in __c2a_strtok_* globals, so any
	// later function's continuation can sync against them.
	tu       bool
	elemType string // mapped element type for TU typed binds
	fakeQual string // synthetic decayed qual for the TU base node
}

// strtokSyntheticBase returns the tracked-base node for TU
// sequences: a synthetic DeclRef to the base global carrying a
// decayed-array-param qual, so subscript emission temp-binds
// it typed exactly like a real decayed param.
func (c *fullConverter) strtokSyntheticBase() *clangNode {
	if c.strtokSeq == nil || !c.strtokSeq.tu {
		return nil
	}
	return &clangNode{Kind: "DeclRefExpr", Type: &clangQualType{QualType: c.strtokSeq.fakeQual}, Referenced: &clangRef{Name: "__c2a_strtok_base", ID: "__c2a_strtok_base", Kind: "ParmVarDecl"}}
}

// strtokOffRefNode is the synthetic offset reference for TU
// sequences (the first-call offset, stored TU-globally).
func strtokOffRefNode() *clangNode {
	return &clangNode{Kind: "DeclRefExpr", Referenced: &clangRef{Name: "__c2a_strtok_off", ID: "__c2a_strtok_off"}}
}

// isStrtokPassthrough reports whether defined function `name`'s
// every return is a strtok(NULL, ...) continuation call — the
// canonical tokNext() helper shape.
func (c *fullConverter) isStrtokPassthrough(name string) bool {
	if name == "" || !c.definedFuncs[name] {
		return false
	}
	var fn *clangNode
	for _, cand := range c.funcOrder {
		if cand.Name == name && c.funcHasBody(cand) {
			fn = cand
			break
		}
	}
	if fn == nil {
		return false
	}
	body := c.funcBody(fn)
	if body == nil {
		return false
	}
	saw := false
	ok := true
	var walk func(n *clangNode)
	walk = func(n *clangNode) {
		if n == nil || !ok {
			return
		}
		if n.Kind == "ReturnStmt" {
			kids := nonNilNodes(n.Inner)
			if len(kids) == 0 {
				ok = false
				return
			}
			u := unwrapCasts(kids[0])
			if u == nil || u.Kind != "CallExpr" || callCalleeName(u) != "strtok" {
				ok = false
				return
			}
			args := nonNilNodes(u.Inner)
			if len(args) < 2 || !isNullLiteralNode(args[1]) {
				ok = false
				return
			}
			saw = true
			return
		}
		for _, ch := range n.Inner {
			walk(ch)
		}
	}
	walk(body)
	return ok && saw
}

// tuUsesStrtok reports whether any defined function body calls
// strtok (syntactic prescan for emitting the TU sequence
// globals before any function body is converted).
func (c *fullConverter) tuUsesStrtok() bool {
	found := false
	var walk func(n *clangNode)
	walk = func(n *clangNode) {
		if n == nil || found {
			return
		}
		if n.Kind == "CallExpr" && callCalleeName(n) == "strtok" {
			found = true
			return
		}
		for _, ch := range n.Inner {
			walk(ch)
		}
		for _, ch := range n.ArrayFiller {
			walk(ch)
		}
	}
	for _, fn := range c.funcOrder {
		if b := c.funcBody(fn); b != nil {
			walk(b)
		}
		if found {
			return true
		}
	}
	return false
}

// isNullLiteralNode reports a C NULL literal argument.
func isNullLiteralNode(n *clangNode) bool {
	u := unwrapCasts(n)
	if u == nil {
		return false
	}
	if u.Kind == "IntegerLiteral" && u.stringValue() == "0" {
		return true
	}
	return u.Kind == "CXXNullPtrLiteralExpr"
}

// seqElemCanon resolves the scalar element canon for a packed
// shape root (paren-declarator decayed-array params included,
// where elemQualOf declines).
func (c *fullConverter) seqElemCanon(root *clangNode) string {
	if root == nil {
		return ""
	}
	if eq := elemQualOf(root.qualType()); eq != "" {
		return c.canonScalar(mapCTypeToAhoy(eq))
	}
	if et := decayedArrayElemType(root.qualType()); et != "" {
		return c.canonScalar(innermostArrayElem(et))
	}
	return ""
}

// seqLaneForCanon mirrors tryPackedStructDecay's scalar lane
// resolution (laneForCanon plus the u8/i8/intptr fallbacks).
func (c *fullConverter) seqLaneForCanon(canon string, root *clangNode) (string, bool) {
	if atFn, _, ok := laneForCanon(canon); ok {
		return atFn, true
	}
	switch canon {
	case "intptr_t", "uintptr_t", "size_t", "ssize_t", "ptrdiff_t":
		return "ptr_i64_at", true
	case "u8", "i8":
		return "ptr_u8_at", true
	case "char":
		if root != nil && root.Kind == "DeclRefExpr" {
			return "ptr_u8_at", true
		}
	}
	return "", false
}

// strtokSeqSlot resolves a strtok(NULL, ...) continuation's slot
// base through the sequence's first-call argument.
func (c *fullConverter) strtokSeqSlot(arg0 *clangNode) (*clangNode, *clangNode, *clangNode, bool) {
	if c.strtokSeq == nil || !isNullLiteralNode(arg0) {
		return nil, nil, nil, false
	}
	if c.strtokSeq.tu {
		return c.strtokSyntheticBase(), strtokOffRefNode(), c.strtokSeq.firstArg, true
	}
	b, off, ok := c.slotBaseAndOffset(c.strtokSeq.firstArg)
	if !ok {
		return nil, nil, nil, false
	}
	return b, off, c.strtokSeq.firstArg, true
}

type memberAliasInfo struct {
	paramIdx  int
	path      []string // field names root->leaf (leaf is an array field)
	delta     int64    // element delta within the leaf array (meaningless when mixed)
	mixed     bool     // returns carry varying/runtime leaf deltas
	fieldType *clangQualType
}

type memberCacheEntry struct {
	info memberAliasInfo
	ok   bool
}

// returnMemberAliasInfoFor analyzes a defined function whose
// every return resolves to the same inline-array member of one
// parameter (`return d->buf;`, `return d->buf + 2;`, variable
// or ternary-varying deltas -> mixed): the result addresses
// storage INSIDE the argument (unlike pointer-valued fields,
// which are independent).
func (c *fullConverter) returnMemberAliasInfoFor(name string) (memberAliasInfo, bool) {
	var info memberAliasInfo
	if name == "" || !c.definedFuncs[name] {
		return info, false
	}
	if c.retMemberCache != nil {
		if v, ok := c.retMemberCache[name]; ok {
			return v.info, v.ok
		}
	}
	key := "member:" + name
	if c.retOffsetBusy == nil {
		c.retOffsetBusy = map[string]bool{}
	}
	if c.retOffsetBusy[key] {
		return info, false
	}
	c.retOffsetBusy[key] = true
	okRes := false
	defer func() {
		delete(c.retOffsetBusy, key)
		if c.retMemberCache == nil {
			c.retMemberCache = map[string]memberCacheEntry{}
		}
		c.retMemberCache[name] = memberCacheEntry{info, okRes}
	}()
	var fn *clangNode
	for _, cand := range c.funcOrder {
		if cand.Name == name && c.funcHasBody(cand) {
			fn = cand
			break
		}
	}
	if fn == nil {
		return info, false
	}
	sig := c.funcs[name]
	if sig == nil || sig.ret == "" || sig.ret == "void" {
		return info, false
	}
	var params []*clangNode
	for _, ch := range fn.Inner {
		if ch != nil && ch.Kind == "ParmVarDecl" {
			params = append(params, ch)
		}
	}
	body := c.funcBody(fn)
	if body == nil {
		return info, false
	}
	paramIdxOf := func(n *clangNode) (int, bool) {
		uu := unwrapCasts(n)
		if uu == nil || uu.Kind != "DeclRefExpr" || uu.Referenced == nil {
			return 0, false
		}
		for i, p := range params {
			if p.ID == uu.Referenced.ID {
				return i, true
			}
		}
		return 0, false
	}
	type mres struct {
		idx   int
		path  []string
		delta int64
		mixed bool
	}
	env := map[string]mres{}
	var leafType *clangQualType
	var resolve func(n *clangNode) (mres, bool)
	resolve = func(n *clangNode) (mres, bool) {
		u := unwrapCasts(n)
		if u == nil {
			return mres{}, false
		}
		switch u.Kind {
		case "DeclRefExpr":
			if u.Referenced == nil {
				return mres{}, false
			}
			if r, ok := env[u.Referenced.ID]; ok {
				return r, true
			}
			if pi, ok := paramIdxOf(u); ok {
				return mres{idx: pi}, true
			}
			return mres{}, false
		case "UnaryOperator":
			if u.Opcode == "*" && len(u.Inner) > 0 {
				inner := unwrapCasts(u.Inner[0])
				if inner != nil && inner.Kind == "DeclRefExpr" && inner.Referenced != nil {
					if _, isEnv := env[inner.Referenced.ID]; isEnv {
						return resolve(u.Inner[0])
					}
					if isDecayedArrayParamQual(inner.qualType()) {
						return resolve(u.Inner[0])
					}
				}
			}
			if u.Opcode == "&" && len(u.Inner) > 0 {
				// Address of a struct-valued field (`&box->node`):
				// element provenance with the field path so far;
				// relays compose through it (path prepends).
				if r, ok := resolve(u.Inner[0]); ok {
					return r, true
				}
			}
			if (u.Opcode == "++" || u.Opcode == "--") && len(u.Inner) == 1 {
				r, ok := resolve(u.Inner[0])
				if !ok {
					return mres{}, false
				}
				if u.IsPostfix {
					return r, true
				}
				if u.Opcode == "++" {
					r.delta++
				} else {
					r.delta--
				}
				return r, true
			}
			return mres{}, false
		case "MemberExpr":
			if len(u.Inner) == 0 {
				return mres{}, false
			}
			base := unwrapCasts(u.Inner[0])
			r, ok := resolve(base)
			if !ok || base == nil {
				return mres{}, false
			}
			// Field must be inline storage: an array field (leaf)
			// or a struct-valued field (path continues). Pointer
			// fields are independence territory, not member alias.
			ft, fok := c.structFieldTypes[qualTypeBaseName(base.qualType())][u.Name]
			if !fok {
				return mres{}, false
			}
			if strings.HasPrefix(ft, "array[") {
				if leafType == nil {
					leafType = u.Type
				}
				r.path = append(append([]string{}, r.path...), u.Name)
				return r, true
			}
			if c.structEmitted[ft] != nil || c.structs[ft] != nil {
				r.path = append(append([]string{}, r.path...), u.Name)
				return r, true
			}
			return mres{}, false
		case "ArraySubscriptExpr":
			// `&d->buf[i]` / `d->buf[i]` address provenance: base
			// member path plus the index delta.
			if len(u.Inner) != 2 {
				return mres{}, false
			}
			r, ok := resolve(u.Inner[0])
			if !ok {
				return mres{}, false
			}
			if v, okc := c.evalConstNode(u.Inner[1], c.switchConstValues()); okc {
				r.delta += v
				return r, true
			}
			if uu := unwrapCasts(u.Inner[1]); uu != nil {
				mt := strings.TrimSpace(mapCTypeToAhoy(uu.qualType()))
				if !(strings.HasSuffix(mt, "*") || mt == "string" || mt == "intptr_t" || mt == "uintptr_t" || strings.HasPrefix(mt, "array[")) {
					r.mixed = true
					r.delta = 0
					return r, true
				}
			}
			return mres{}, false
		case "BinaryOperator":
			if (u.Opcode == "+" || u.Opcode == "-") && len(u.Inner) == 2 {
				isIntOffset := func(n *clangNode) bool {
					uu := unwrapCasts(n)
					if uu == nil {
						return false
					}
					mt := strings.TrimSpace(mapCTypeToAhoy(uu.qualType()))
					return !(strings.HasSuffix(mt, "*") || mt == "string" || mt == "intptr_t" || mt == "uintptr_t" || strings.HasPrefix(mt, "array["))
				}
				if r, ok := resolve(u.Inner[0]); ok {
					if v, ok := c.evalConstNode(u.Inner[1], c.switchConstValues()); ok {
						if u.Opcode == "-" {
							v = -v
						}
						r.delta += v
						return r, true
					}
					if isIntOffset(u.Inner[1]) {
						r.mixed = true
						r.delta = 0
						return r, true
					}
					return mres{}, false
				}
				if u.Opcode == "+" {
					if r, ok := resolve(u.Inner[1]); ok {
						if v, ok := c.evalConstNode(u.Inner[0], c.switchConstValues()); ok {
							r.delta += v
							return r, true
						}
						if isIntOffset(u.Inner[0]) {
							r.mixed = true
							r.delta = 0
							return r, true
						}
					}
				}
			}
			return mres{}, false
		case "ConditionalOperator":
			if len(u.Inner) != 3 {
				return mres{}, false
			}
			rt, okT := resolve(u.Inner[1])
			rf, okF := resolve(u.Inner[2])
			samePath := func(a, b []string) bool {
				if len(a) != len(b) {
					return false
				}
				for i := range a {
					if a[i] != b[i] {
						return false
					}
				}
				return true
			}
			if okT && okF {
				if rt.idx != rf.idx || !samePath(rt.path, rf.path) || len(rt.path) == 0 {
					return mres{}, false
				}
				if rt.mixed || rf.mixed || rt.delta != rf.delta {
					return mres{idx: rt.idx, path: rt.path, mixed: true}, true
				}
				return rt, true
			}
			if okT && len(rt.path) > 0 && isNullLiteralNode(u.Inner[2]) {
				rt.mixed = true
				rt.delta = 0
				return rt, true
			}
			if okF && len(rf.path) > 0 && isNullLiteralNode(u.Inner[1]) {
				rf.mixed = true
				rf.delta = 0
				return rf, true
			}
			return mres{}, false
		case "CallExpr":
			cn := callCalleeName(u)
			args := nonNilNodes(u.Inner)
			if mi, ok := c.returnMemberAliasInfoFor(cn); ok {
				if mi.paramIdx+1 >= len(args) {
					return mres{}, false
				}
				r, ok := resolve(args[mi.paramIdx+1])
				if !ok {
					return mres{}, false
				}
				// Argument may already carry a struct-field path
				// (address-of-member relays): composed path is
				// arg path followed by the callee's member path.
				r.path = append(append([]string{}, r.path...), mi.path...)
				if mi.mixed || r.mixed {
					r.mixed = true
					r.delta = 0
				} else {
					r.delta += mi.delta
				}
				return r, true
			}
			if inf := c.returnOffsetInfoFor(cn); inf != nil && !inf.mixed {
				if inf.paramIdx+1 >= len(args) {
					return mres{}, false
				}
				r, ok := resolve(args[inf.paramIdx+1])
				if !ok {
					return mres{}, false
				}
				r.delta += inf.delta
				return r, true
			}
			if idx, delta, mixed, ok := libArg0ReturnInfo(cn); ok && !mixed {
				if idx+1 >= len(args) {
					return mres{}, false
				}
				r, ok := resolve(args[idx+1])
				if !ok {
					return mres{}, false
				}
				r.delta += delta
				return r, true
			}
			return mres{}, false
		}
		return mres{}, false
	}
	var result *mres
	okAll := true
	sawReturn := false
	var walk func(n *clangNode)
	walk = func(n *clangNode) {
		if n == nil || !okAll {
			return
		}
		if n.Kind == "VarDecl" {
			kids := nonNilNodes(n.Inner)
			if len(kids) > 0 && n.ID != "" {
				if r, ok := resolve(kids[len(kids)-1]); ok {
					env[n.ID] = r
				}
			}
			return
		}
		if n.Kind == "UnaryOperator" && (n.Opcode == "++" || n.Opcode == "--") && len(n.Inner) == 1 {
			if lu := unwrapCasts(n.Inner[0]); lu != nil && lu.Kind == "DeclRefExpr" && lu.Referenced != nil && lu.Referenced.ID != "" {
				prev, exists := env[lu.Referenced.ID]
				if !exists {
					if pi, okP := paramIdxOf(lu); okP {
						prev, exists = mres{idx: pi}, true
					}
				}
				if exists {
					if n.Opcode == "++" {
						prev.delta++
					} else {
						prev.delta--
					}
					env[lu.Referenced.ID] = prev
				}
			}
			return
		}
		if n.Kind == "BinaryOperator" && n.Opcode == "=" && len(n.Inner) == 2 {
			if lu := unwrapCasts(n.Inner[0]); lu != nil && lu.Kind == "DeclRefExpr" && lu.Referenced != nil && lu.Referenced.ID != "" {
				lid := lu.Referenced.ID
				if r, ok := resolve(n.Inner[1]); ok {
					if prev, exists := env[lid]; exists {
						samePath := len(prev.path) == len(r.path)
						if samePath {
							for i := range r.path {
								if prev.path[i] != r.path[i] {
									samePath = false
								}
							}
						}
						if prev.idx != r.idx || !samePath {
							delete(env, lid)
						} else if prev.mixed || r.mixed || prev.delta != r.delta {
							env[lid] = mres{idx: r.idx, path: r.path, mixed: true}
						} else {
							env[lid] = r
						}
					} else {
						env[lid] = r
					}
				} else {
					delete(env, lid)
				}
			}
			return
		}
		if n.Kind == "CompoundAssignOperator" && len(n.Inner) == 2 {
			if lu := unwrapCasts(n.Inner[0]); lu != nil && lu.Kind == "DeclRefExpr" && lu.Referenced != nil && lu.Referenced.ID != "" {
				lid := lu.Referenced.ID
				prev, exists := env[lid]
				if !exists {
					if pi, okP := paramIdxOf(lu); okP {
						prev, exists = mres{idx: pi}, true
					}
				}
				if exists {
					if v, ok := c.evalConstNode(n.Inner[1], c.switchConstValues()); ok && (n.Opcode == "+=" || n.Opcode == "-=") {
						if n.Opcode == "-=" {
							v = -v
						}
						prev.delta += v
					} else {
						prev.mixed = true
						prev.delta = 0
					}
					env[lid] = prev
				}
			}
			return
		}
		if n.Kind == "ReturnStmt" {
			kids := nonNilNodes(n.Inner)
			if len(kids) == 0 {
				okAll = false
				return
			}
			sawReturn = true
			r, ok := resolve(kids[0])
			if !ok || len(r.path) == 0 {
				okAll = false
				return
			}
			if result == nil {
				rr := r
				result = &rr
			} else if result.idx != r.idx || len(result.path) != len(r.path) {
				okAll = false
				return
			} else {
				for i := range r.path {
					if result.path[i] != r.path[i] {
						okAll = false
						return
					}
				}
				if result.mixed || r.mixed || result.delta != r.delta {
					result.mixed = true
					result.delta = 0
				}
			}
			return
		}
		for _, ch := range n.Inner {
			walk(ch)
		}
	}
	walk(body)
	if !okAll || !sawReturn || result == nil {
		return info, false
	}
	info = memberAliasInfo{paramIdx: result.idx, path: result.path, delta: result.delta, mixed: result.mixed, fieldType: leafType}
	okRes = true
	return info, true
}

type twoArgAliasInfo struct {
	aIdx, bIdx     int
	aDelta, bDelta int64
	// aMixed/bMixed: that parameter's returns carry varying
	// const deltas (runtime delta recovered by pointer
	// difference at the call site; delta then meaningless).
	aMixed, bMixed bool
}

type twoArgCacheEntry struct {
	info twoArgAliasInfo
	ok   bool
}

// returnTwoArgInfoFor analyzes a defined function whose every
// return resolves to exactly two distinct parameters with exact
// const deltas (`if (f) return a; return b + 1;` shapes).
// Provenance is tracked as sets so relays composing through
// such callees classify too. Per-parameter mixed deltas and
// independent/unknown returns are unsupported (ok=false).
func (c *fullConverter) returnTwoArgInfoFor(name string) (twoArgAliasInfo, bool) {
	if name == "" || !c.definedFuncs[name] {
		return twoArgAliasInfo{}, false
	}
	if c.retTwoArgCache != nil {
		if v, ok := c.retTwoArgCache[name]; ok {
			return v.info, v.ok
		}
	}
	key := "two:" + name
	if c.retOffsetBusy == nil {
		c.retOffsetBusy = map[string]bool{}
	}
	if c.retOffsetBusy[key] {
		return twoArgAliasInfo{}, false
	}
	c.retOffsetBusy[key] = true
	var info twoArgAliasInfo
	okRes := false
	defer func() {
		delete(c.retOffsetBusy, key)
		if c.retTwoArgCache == nil {
			c.retTwoArgCache = map[string]twoArgCacheEntry{}
		}
		c.retTwoArgCache[name] = twoArgCacheEntry{info, okRes}
	}()
	var fn *clangNode
	for _, cand := range c.funcOrder {
		if cand.Name == name && c.funcHasBody(cand) {
			fn = cand
			break
		}
	}
	if fn == nil {
		return info, false
	}
	sig := c.funcs[name]
	if sig == nil || sig.ret == "" || sig.ret == "void" {
		return info, false
	}
	var params []*clangNode
	for _, ch := range fn.Inner {
		if ch != nil && ch.Kind == "ParmVarDecl" {
			params = append(params, ch)
		}
	}
	if len(params) < 2 {
		return info, false
	}
	body := c.funcBody(fn)
	if body == nil {
		return info, false
	}
	paramIdxOf := func(n *clangNode) (int, bool) {
		uu := unwrapCasts(n)
		if uu == nil || uu.Kind != "DeclRefExpr" || uu.Referenced == nil {
			return 0, false
		}
		for i, p := range params {
			if p.ID == uu.Referenced.ID {
				return i, true
			}
		}
		return 0, false
	}
	type prov struct {
		idx   int
		delta int64
		mixed bool // delta meaningless (runtime-varying)
	}
	env := map[string][]prov{}
	var resolveSet func(n *clangNode) ([]prov, bool)
	resolveSet = func(n *clangNode) ([]prov, bool) {
		u := unwrapCasts(n)
		if u == nil {
			return nil, false
		}
		switch u.Kind {
		case "DeclRefExpr":
			if u.Referenced == nil {
				return nil, false
			}
			if s, ok := env[u.Referenced.ID]; ok {
				return s, true
			}
			if pi, ok := paramIdxOf(u); ok {
				return []prov{{idx: pi}}, true
			}
			return nil, false
		case "UnaryOperator":
			if u.Opcode == "*" && len(u.Inner) > 0 {
				inner := unwrapCasts(u.Inner[0])
				if inner != nil && inner.Kind == "DeclRefExpr" && inner.Referenced != nil {
					if _, isEnv := env[inner.Referenced.ID]; isEnv {
						return resolveSet(u.Inner[0])
					}
					if isDecayedArrayParamQual(inner.qualType()) {
						return resolveSet(u.Inner[0])
					}
				}
			}
			if (u.Opcode == "++" || u.Opcode == "--") && len(u.Inner) == 1 {
				s, ok := resolveSet(u.Inner[0])
				if !ok {
					return nil, false
				}
				if u.IsPostfix {
					return s, true
				}
				v := int64(1)
				if u.Opcode == "--" {
					v = -1
				}
				out := make([]prov, len(s))
				for i, p := range s {
					out[i] = p
					if !out[i].mixed {
						out[i].delta += v
					}
				}
				return out, true
			}
			if u.Opcode == "&" && len(u.Inner) == 1 {
				if inner := unwrapCasts(u.Inner[0]); inner != nil && inner.Kind == "ArraySubscriptExpr" && len(inner.Inner) == 2 {
					s, ok := resolveSet(inner.Inner[0])
					if !ok {
						return nil, false
					}
					if v, okc := c.evalConstNode(inner.Inner[1], c.switchConstValues()); okc {
						out := make([]prov, len(s))
						for i, p := range s {
							out[i] = p
							if !out[i].mixed {
								out[i].delta += v
							}
						}
						return out, true
					}
					if uu := unwrapCasts(inner.Inner[1]); uu != nil {
						mt := strings.TrimSpace(mapCTypeToAhoy(uu.qualType()))
						if !(strings.HasSuffix(mt, "*") || mt == "string" || mt == "intptr_t" || mt == "uintptr_t" || strings.HasPrefix(mt, "array[")) {
							out := make([]prov, len(s))
							for i, p := range s {
								out[i] = prov{idx: p.idx, mixed: true}
							}
							return out, true
						}
					}
				}
				return nil, false
			}
			return nil, false
		case "BinaryOperator":
			if (u.Opcode == "+" || u.Opcode == "-") && len(u.Inner) == 2 {
				shift := func(s []prov, v int64) []prov {
					out := make([]prov, len(s))
					copy(out, s)
					for i := range out {
						if out[i].mixed {
							out[i].delta = 0
						} else {
							out[i].delta += v
						}
					}
					return out
				}
				isIntOffset := func(n *clangNode) bool {
					uu := unwrapCasts(n)
					if uu == nil {
						return false
					}
					mt := strings.TrimSpace(mapCTypeToAhoy(uu.qualType()))
					return !(strings.HasSuffix(mt, "*") || mt == "string" || mt == "intptr_t" || mt == "uintptr_t" || strings.HasPrefix(mt, "array["))
				}
				markMixed := func(s []prov) []prov {
					out := make([]prov, len(s))
					for i, p := range s {
						out[i] = prov{idx: p.idx, mixed: true}
					}
					return out
				}
				if s, ok := resolveSet(u.Inner[0]); ok {
					if v, ok := c.evalConstNode(u.Inner[1], c.switchConstValues()); ok {
						if u.Opcode == "-" {
							v = -v
						}
						return shift(s, v), true
					}
					if isIntOffset(u.Inner[1]) {
						return markMixed(s), true
					}
					return nil, false
				}
				if u.Opcode == "+" {
					if s, ok := resolveSet(u.Inner[1]); ok {
						if v, ok := c.evalConstNode(u.Inner[0], c.switchConstValues()); ok {
							return shift(s, v), true
						}
						if isIntOffset(u.Inner[0]) {
							return markMixed(s), true
						}
					}
				}
			}
			return nil, false
		case "ConditionalOperator":
			// Union of branch provenance sets (the walk's
			// per-param aggregation merges deltas/mixedness).
			if len(u.Inner) != 3 {
				return nil, false
			}
			st, okT := resolveSet(u.Inner[1])
			sf, okF := resolveSet(u.Inner[2])
			if okT && okF {
				return append(append([]prov{}, st...), sf...), true
			}
			return nil, false
		case "CallExpr":
			cn := callCalleeName(u)
			if cn != "" && c.returnIndependentOfParams(cn) {
				return nil, true // empty set: independent result
			}
			args := nonNilNodes(u.Inner)
			if info := c.returnOffsetInfoFor(cn); info != nil {
				if info.paramIdx+1 >= len(args) {
					return nil, false
				}
				s, ok := resolveSet(args[info.paramIdx+1])
				if !ok {
					return nil, false
				}
				out := make([]prov, len(s))
				for i, p := range s {
					if info.mixed || p.mixed {
						out[i] = prov{idx: p.idx, mixed: true}
					} else {
						out[i] = prov{idx: p.idx, delta: p.delta + info.delta}
					}
				}
				return out, true
			}
			if idx, delta, mixed, ok := libArg0ReturnInfo(cn); ok {
				if idx+1 >= len(args) {
					return nil, false
				}
				s, ok := resolveSet(args[idx+1])
				if !ok {
					return nil, false
				}
				out := make([]prov, len(s))
				for i, p := range s {
					if mixed || p.mixed {
						out[i] = prov{idx: p.idx, mixed: true}
					} else {
						out[i] = prov{idx: p.idx, delta: p.delta + delta}
					}
				}
				return out, true
			}
			if ti, ok := c.returnTwoArgInfoFor(cn); ok {
				var out []prov
				for _, pd := range []struct {
					idx   int
					delta int64
					mixed bool
				}{{ti.aIdx, ti.aDelta, ti.aMixed}, {ti.bIdx, ti.bDelta, ti.bMixed}} {
					if pd.idx+1 >= len(args) {
						return nil, false
					}
					s, ok := resolveSet(args[pd.idx+1])
					if !ok {
						return nil, false
					}
					for _, p := range s {
						if pd.mixed || p.mixed {
							out = append(out, prov{idx: p.idx, mixed: true})
						} else {
							out = append(out, prov{idx: p.idx, delta: p.delta + pd.delta})
						}
					}
				}
				return out, true
			}
			return nil, false
		}
		return nil, false
	}
	type agg struct {
		delta int64
		mixed bool
	}
	aggs := map[int]*agg{}
	okAll := true
	sawReturn := false
	var walk func(n *clangNode)
	walk = func(n *clangNode) {
		if n == nil || !okAll {
			return
		}
		if n.Kind == "VarDecl" {
			kids := nonNilNodes(n.Inner)
			if len(kids) > 0 && n.ID != "" {
				if s, ok := resolveSet(kids[len(kids)-1]); ok {
					env[n.ID] = s
				}
			}
			return
		}
		if n.Kind == "UnaryOperator" && (n.Opcode == "++" || n.Opcode == "--") && len(n.Inner) == 1 {
			if lu := unwrapCasts(n.Inner[0]); lu != nil && lu.Kind == "DeclRefExpr" && lu.Referenced != nil && lu.Referenced.ID != "" {
				s, exists := env[lu.Referenced.ID]
				if !exists {
					if pi, okP := paramIdxOf(lu); okP {
						s, exists = []prov{{idx: pi}}, true
					}
				}
				if exists {
					v := int64(1)
					if n.Opcode == "--" {
						v = -1
					}
					out := make([]prov, len(s))
					for i, p := range s {
						out[i] = p
						if !out[i].mixed {
							out[i].delta += v
						}
					}
					env[lu.Referenced.ID] = out
				}
			}
			return
		}
		if n.Kind == "BinaryOperator" && n.Opcode == "=" && len(n.Inner) == 2 {
			if lu := unwrapCasts(n.Inner[0]); lu != nil && lu.Kind == "DeclRefExpr" && lu.Referenced != nil && lu.Referenced.ID != "" {
				lid := lu.Referenced.ID
				if s, ok := resolveSet(n.Inner[1]); ok {
					if prev, exists := env[lid]; exists {
						same := len(prev) == len(s)
						if same {
							for i := range s {
								if prev[i].idx != s[i].idx {
									same = false
								}
							}
						}
						if !same {
							delete(env, lid)
						} else {
							out := make([]prov, len(s))
							for i := range s {
								if prev[i].mixed || s[i].mixed || prev[i].delta != s[i].delta {
									out[i] = prov{idx: s[i].idx, mixed: true}
								} else {
									out[i] = s[i]
								}
							}
							env[lid] = out
						}
					} else {
						env[lid] = s
					}
				} else {
					delete(env, lid)
				}
			}
			return
		}
		if n.Kind == "CompoundAssignOperator" && len(n.Inner) == 2 {
			if lu := unwrapCasts(n.Inner[0]); lu != nil && lu.Kind == "DeclRefExpr" && lu.Referenced != nil && lu.Referenced.ID != "" {
				lid := lu.Referenced.ID
				s, exists := env[lid]
				if !exists {
					if pi, okP := paramIdxOf(lu); okP {
						s, exists = []prov{{idx: pi}}, true
					}
				}
				if exists {
					if v, ok := c.evalConstNode(n.Inner[1], c.switchConstValues()); ok && (n.Opcode == "+=" || n.Opcode == "-=") {
						if n.Opcode == "-=" {
							v = -v
						}
						out := make([]prov, len(s))
						for i, p := range s {
							out[i] = p
							if !out[i].mixed {
								out[i].delta += v
							}
						}
						env[lid] = out
					} else {
						out := make([]prov, len(s))
						for i, p := range s {
							out[i] = prov{idx: p.idx, mixed: true}
						}
						env[lid] = out
					}
				}
			}
			return
		}
		if n.Kind == "ReturnStmt" {
			kids := nonNilNodes(n.Inner)
			if len(kids) == 0 {
				okAll = false
				return
			}
			sawReturn = true
			s, ok := resolveSet(kids[0])
			if !ok || len(s) == 0 {
				okAll = false
				return
			}
			for _, p := range s {
				e, exists := aggs[p.idx]
				if !exists {
					aggs[p.idx] = &agg{delta: p.delta, mixed: p.mixed}
					continue
				}
				if p.mixed || e.delta != p.delta {
					e.mixed = true
				}
			}
			return
		}
		for _, ch := range n.Inner {
			walk(ch)
		}
	}
	walk(body)
	if !okAll || !sawReturn || len(aggs) != 2 {
		return info, false
	}
	idxs := make([]int, 0, 2)
	for idx := range aggs {
		idxs = append(idxs, idx)
	}
	// Deterministic order: smaller param index first.
	if idxs[0] > idxs[1] {
		idxs[0], idxs[1] = idxs[1], idxs[0]
	}
	info = twoArgAliasInfo{aIdx: idxs[0], aDelta: aggs[idxs[0]].delta, aMixed: aggs[idxs[0]].mixed, bIdx: idxs[1], bDelta: aggs[idxs[1]].delta, bMixed: aggs[idxs[1]].mixed}
	okRes = true
	return info, true
}

// slotBaseAndOffset resolves an argument to its slot-decay
// (base, offset) pair (offset normalized to a 0 node when nil).
func (c *fullConverter) slotBaseAndOffset(arg *clangNode) (*clangNode, *clangNode, bool) {
	b, off, ok := c.decayBaseAndOffset(arg)
	if !ok || b == nil {
		return nil, nil, false
	}
	if off == nil {
		off = intLitNode0()
	}
	return b, off, true
}

// slotSpellingFromBase renders `&base[off]` for a resolved slot
// base (typed temp bind for param bases).
func (c *fullConverter) slotSpellingFromBase(b, off *clangNode) (string, []string, bool) {
	if b == nil || off == nil {
		return "", nil, false
	}
	if decayedParamBaseNode(b) {
		et := decayedArrayElemType(b.qualType())
		if et == "" || strings.Contains(et, "void") {
			return "", nil, false
		}
		savedHoist := c.hoist
		c.hoist = nil
		bText := c.emitExprTop(b, false)
		offText := c.emitExprTop(off, false)
		lines := c.hoist
		c.hoist = savedHoist
		tmp := c.nextTemp()
		decl := fmt.Sprintf("%s%s: %s = %s", indentStr(c.curIndent), tmp, et, bText)
		lines = append([]string{decl}, lines...)
		return "&" + tmp + "[" + offText + "]", lines, true
	}
	savedHoist := c.hoist
	c.hoist = nil
	text := "&" + c.emitExprTop(subscriptNode(b, off), false)
	lines := c.hoist
	c.hoist = savedHoist
	return text, lines, true
}

// returnIndependentOfParams reports whether defined function
// `name`'s every return value is independent of its parameters'
// storage (globals/statics, NULL, pointer-valued fields, and
// compositions thereof never point into a packed copy of an
// argument), so packing arguments at return/condition position
// is safe: copy-back + free cannot dangle the result. Results
// are cached; anything unrecognized is conservative (tainted).
func (c *fullConverter) returnIndependentOfParams(name string) bool {
	if name == "" || !c.definedFuncs[name] {
		return false
	}
	if c.retIndepCache != nil {
		if v, ok := c.retIndepCache[name]; ok {
			return v
		}
	}
	key := "indep:" + name
	if c.retOffsetBusy == nil {
		c.retOffsetBusy = map[string]bool{}
	}
	if c.retOffsetBusy[key] {
		return false
	}
	c.retOffsetBusy[key] = true
	result := false
	defer func() {
		delete(c.retOffsetBusy, key)
		if c.retIndepCache == nil {
			c.retIndepCache = map[string]bool{}
		}
		c.retIndepCache[key] = result
	}()
	var fn *clangNode
	for _, cand := range c.funcOrder {
		if cand.Name == name && c.funcHasBody(cand) {
			fn = cand
			break
		}
	}
	if fn == nil {
		return false
	}
	params := map[string]bool{}
	for _, ch := range fn.Inner {
		if ch != nil && ch.Kind == "ParmVarDecl" {
			params[ch.ID] = true
		}
	}
	body := c.funcBody(fn)
	if body == nil {
		return false
	}
	env := map[string]bool{}
	var tainted func(n *clangNode) bool
	tainted = func(n *clangNode) bool {
		u := unwrapCasts(n)
		if u == nil {
			return true
		}
		switch u.Kind {
		case "DeclRefExpr":
			if u.Referenced == nil {
				return true
			}
			if params[u.Referenced.ID] {
				return true
			}
			if t, ok := env[u.Referenced.ID]; ok {
				return t
			}
			return false // globals/statics/enums: independent storage
		case "MemberExpr":
			if len(u.Inner) == 0 {
				return true
			}
			base := unwrapCasts(u.Inner[0])
			// Pointer-valued fields hold pointers to elsewhere:
			// the packed copy carries the same pointer value.
			if base != nil {
				if ft, ok := c.structFieldTypes[qualTypeBaseName(base.qualType())][u.Name]; ok && strings.HasSuffix(strings.TrimSpace(ft), "*") {
					return false
				}
			}
			return tainted(base)
		case "ArraySubscriptExpr":
			if len(u.Inner) == 0 {
				return true
			}
			return tainted(unwrapCasts(u.Inner[0]))
		case "UnaryOperator":
			if u.Opcode == "&" && len(u.Inner) > 0 {
				inner := unwrapCasts(u.Inner[0])
				// &member: address of the field slot inside the
				// base object (aliases base storage).
				if inner != nil && inner.Kind == "MemberExpr" && len(inner.Inner) > 0 {
					return tainted(unwrapCasts(inner.Inner[0]))
				}
				return tainted(u.Inner[0])
			}
			return true // deref and other unops: conservative
		case "BinaryOperator":
			for _, ch := range u.Inner {
				if tainted(ch) {
					return true
				}
			}
			return false
		case "ConditionalOperator":
			kids := nonNilNodes(u.Inner)
			if len(kids) < 3 {
				return true
			}
			return tainted(kids[len(kids)-2]) || tainted(kids[len(kids)-1])
		case "CallExpr":
			cn := callCalleeName(u)
			if cn != "" && c.returnIndependentOfParams(cn) {
				return false
			}
			if info := c.returnOffsetInfoFor(cn); info != nil {
				args := nonNilNodes(u.Inner)
				if info.paramIdx+1 < len(args) {
					return tainted(args[info.paramIdx+1])
				}
			}
			return true
		case "IntegerLiteral":
			return false // NULL/0
		}
		return true
	}
	result = true
	sawReturn := false
	var walk func(n *clangNode)
	walk = func(n *clangNode) {
		if n == nil || !result {
			return
		}
		if n.Kind == "VarDecl" {
			kids := nonNilNodes(n.Inner)
			if len(kids) > 0 && n.ID != "" {
				env[n.ID] = tainted(kids[len(kids)-1])
			}
			return
		}
		if n.Kind == "ReturnStmt" {
			kids := nonNilNodes(n.Inner)
			if len(kids) == 0 {
				result = false
				return
			}
			sawReturn = true
			if tainted(kids[0]) {
				result = false
			}
			return
		}
		for _, ch := range n.Inner {
			walk(ch)
		}
	}
	walk(body)
	result = result && sawReturn
	return result
}

// memberSlotSpelling renders &base[off].path[delta] for a
// member-alias callee result (address of the leaf array element
// inside the argument's storage).
func (c *fullConverter) memberSlotSpelling(arg *clangNode, mi *memberAliasInfo, deltaNode *clangNode) (string, []string, bool) {
	var inner *clangNode
	if b, off, ok := c.slotBaseAndOffset(arg); ok {
		inner = subscriptNode(b, off)
	} else if elem, okE := c.memberArgElem(arg); okE {
		inner = elem
	} else {
		return "", nil, false
	}
	for _, f := range mi.path {
		m := &clangNode{Kind: "MemberExpr", Name: f, Inner: []*clangNode{inner}}
		inner = m
	}
	if deltaNode == nil {
		deltaNode = intLitNodeV(strconv.FormatInt(mi.delta, 10))
	}
	leaf := subscriptNode(inner, deltaNode)
	savedHoist := c.hoist
	c.hoist = nil
	text := "&" + c.emitExprTop(leaf, false)
	lines := c.hoist
	c.hoist = savedHoist
	return text, lines, true
}

// memberLeafBaseText renders &pk.path[0] for a mixed
// member-alias call's packed argument: the packed pointer is
// bound to a typed temp first (member access on a bare
// parenthesized pointer expression does not codegen).
func (c *fullConverter) memberLeafBaseText(pk, pt string, mi *memberAliasInfo) string {
	tmp := c.nextTemp()
	c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = (%s)", indentStr(c.curIndent), tmp, pt, pk))
	s := "&" + tmp
	for _, f := range mi.path {
		s += "." + f
	}
	return s + "[0]"
}

// slotReturnSpelling computes the slot-address spelling for a
// param+const callee's result in return position: after the
// packed copy-back frees the packed temp, the returned pointer
// must address the ORIGINAL slot array at base+off+delta.
// Returns the expression text and hoist lines (typed temp bind
// for param bases, chained-row temp binds) to sequence just
// before the return.
func (c *fullConverter) slotReturnSpelling(arg *clangNode, delta int64) (string, []string, bool) {
	b, off, ok := c.slotBaseAndOffset(arg)
	if !ok {
		return "", nil, false
	}
	if delta != 0 {
		off = addOffNode(off, intLitNodeV(strconv.FormatInt(delta, 10)))
	}
	return c.slotSpellingFromBase(b, off)
}

// packedTempBaseName extracts the packed temp name from a packed
// offset text (`__c2a_t1` or `(__c2a_t1 + (off))`).
func packedTempBaseName(ptrText string) string {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ptrText), "("))
	i := 0
	for i < len(s) && (s[i] == '_' || s[i] >= '0' && s[i] <= '9' || s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z') {
		i++
	}
	return s[:i]
}

// packTotalBytesText renders the total packed byte size of an
// argument's root (const dims product × element size), for
// packed-result identity range checks. ok=false when the root
// extent is not a compile-time constant.
func (c *fullConverter) packTotalBytesText(arg *clangNode) (string, bool) {
	root, _, _, ok := c.packedDecayShape(arg)
	if !ok || root == nil {
		return "", false
	}
	dims := c.rootArrayDims(root)
	if len(dims) == 0 {
		return "", false
	}
	total := int64(1)
	for _, d := range dims {
		if d <= 0 {
			return "", false
		}
		total *= int64(d)
	}
	return fmt.Sprintf("(%d * %s)", total, c.packElemSizeText(arg)), true
}

// packElemSizeText renders the element size divisor for a packed
// argument's runtime pointer-difference offset computation.
func (c *fullConverter) packElemSizeText(arg *clangNode) string {
	root, _, _, ok := c.packedDecayShape(arg)
	if !ok || root == nil {
		return "1"
	}
	mapped := c.ahoyType(root.qualType())
	if decayedParamBaseNode(root) {
		mapped = decayedArrayElemType(root.qualType())
	}
	if mapped == "" {
		return "1"
	}
	elem := innermostArrayElem(mapped)
	if _, isStruct := c.structEmitted[elem]; isStruct {
		return "sizeof(" + elem + ")"
	}
	if _, sz, ok := laneForCanon(c.canonScalar(elem)); ok {
		return strconv.Itoa(sz)
	}
	switch c.canonScalar(elem) {
	case "u8", "i8", "char":
		return "1"
	case "intptr_t", "uintptr_t", "size_t", "ssize_t", "ptrdiff_t", "i64", "u64":
		return "8"
	}
	return "1"
}

// paramUses classifies defined function `name`'s parameter idx:
// rowUse = accessed through deref/decay of the pointed-to row
// (`*p`, `(*p)[i]`, `T *r = *p`, scalar `p[i]` on a
// pointer-to-array param); outerUse = accessed as an outer shell
// of rows (chained `p[i][j]`, row decays `p[i]` with array
// result). Results are cached.
func (c *fullConverter) paramUses(name string, idx int) (bool, bool) {
	key := fmt.Sprintf("%s/%d", name, idx)
	if c.paramUseCache != nil {
		if v, ok := c.paramUseCache[key]; ok {
			return v[0], v[1]
		}
	}
	var result [2]bool
	defer func() {
		if c.paramUseCache == nil {
			c.paramUseCache = map[string][2]bool{}
		}
		c.paramUseCache[key] = result
	}()
	var fn *clangNode
	for _, cand := range c.funcOrder {
		if cand.Name == name && c.funcHasBody(cand) {
			fn = cand
			break
		}
	}
	if fn == nil {
		return false, false
	}
	var params []*clangNode
	for _, ch := range fn.Inner {
		if ch != nil && ch.Kind == "ParmVarDecl" {
			params = append(params, ch)
		}
	}
	if idx < 0 || idx >= len(params) {
		return false, false
	}
	body := c.funcBody(fn)
	if body == nil {
		return false, false
	}
	pid := params[idx].ID
	if pid == "" {
		return false, false
	}
	isParam := func(n *clangNode) bool {
		u := unwrapCasts(n)
		return u != nil && u.Kind == "DeclRefExpr" && u.Referenced != nil && u.Referenced.ID == pid
	}
	rowUse, outerUse := false, false
	var walk func(n *clangNode)
	walk = func(n *clangNode) {
		if n == nil {
			return
		}
		switch n.Kind {
		case "UnaryOperator":
			if n.Opcode == "*" && len(n.Inner) > 0 && isParam(n.Inner[0]) {
				rowUse = true
			}
		case "ArraySubscriptExpr":
			if len(n.Inner) == 2 {
				base := unwrapCasts(n.Inner[0])
				if base != nil && base.Kind == "ArraySubscriptExpr" && len(base.Inner) > 0 && isParam(base.Inner[0]) {
					outerUse = true // chained p[i][j]
				} else if base != nil && isParam(base) {
					if strings.HasPrefix(mapCTypeToAhoy(n.qualType()), "array[") {
						outerUse = true // row decay p[i]
					} else {
						rowUse = true // scalar/element read p[i]
					}
				}
			}
		}
		for _, ch := range n.Inner {
			walk(ch)
		}
		for _, ch := range n.ArrayFiller {
			walk(ch)
		}
	}
	walk(body)
	result = [2]bool{rowUse, outerUse}
	return result[0], result[1]
}

// paramFlatUse reports whether defined function `name`'s
// parameter idx is read flat across rows: scalar subscripts
// through a cast of the param (`((float *)p)[n]`) or through a
// decay-bound row local (`T *r = *p; r[n]`). Such callees must
// not be row-normalized (the parent rows are unreachable from a
// row shell); with deref uses they take the mixed (outer-shell)
// normalization so div/mod flat rewrites have a parent.
func (c *fullConverter) paramFlatUse(name string, idx int) bool {
	key := fmt.Sprintf("%s/%d", name, idx)
	if c.paramFlatCache != nil {
		if v, ok := c.paramFlatCache[key]; ok {
			return v
		}
	}
	found := false
	defer func() {
		if c.paramFlatCache == nil {
			c.paramFlatCache = map[string]bool{}
		}
		c.paramFlatCache[key] = found
	}()
	var fn *clangNode
	for _, cand := range c.funcOrder {
		if cand.Name == name && c.funcHasBody(cand) {
			fn = cand
			break
		}
	}
	if fn == nil {
		return false
	}
	var params []*clangNode
	for _, ch := range fn.Inner {
		if ch != nil && ch.Kind == "ParmVarDecl" {
			params = append(params, ch)
		}
	}
	if idx < 0 || idx >= len(params) {
		return false
	}
	body := c.funcBody(fn)
	if body == nil {
		return false
	}
	pid := params[idx].ID
	if pid == "" {
		return false
	}
	isParam := func(n *clangNode) bool {
		u := unwrapCasts(n)
		return u != nil && u.Kind == "DeclRefExpr" && u.Referenced != nil && u.Referenced.ID == pid
	}
	rowAlias := map[string]bool{}
	// Only reads that may cross the first row disqualify row
	// normalization (const in-row reads are served correctly by
	// the row shell).
	cols := int64(0)
	if dims := arrayDimsFromQual(params[idx].qualType()); len(dims) > 0 {
		cols = int64(dims[len(dims)-1])
	}
	mayCross := func(idxNode *clangNode) bool {
		if cols <= 0 {
			return true
		}
		if v, ok := c.evalConstNode(idxNode, c.switchConstValues()); ok {
			return v < 0 || v >= cols
		}
		return true
	}
	var walk func(n *clangNode)
	walk = func(n *clangNode) {
		if n == nil || found {
			return
		}
		if n.Kind == "VarDecl" && n.ID != "" {
			kids := nonNilNodes(n.Inner)
			if len(kids) > 0 {
				init := kids[len(kids)-1]
				if iu := unwrapCasts(init); iu != nil {
					if iu.Kind == "UnaryOperator" && iu.Opcode == "*" && len(iu.Inner) > 0 && isParam(iu.Inner[0]) {
						rowAlias[n.ID] = true
					}
					if iu.Kind == "ArraySubscriptExpr" && len(iu.Inner) > 0 && isParam(iu.Inner[0]) {
						rowAlias[n.ID] = true
					}
				}
			}
		}
		if n.Kind == "ArraySubscriptExpr" && len(n.Inner) == 2 && !strings.HasPrefix(mapCTypeToAhoy(n.qualType()), "array[") {
			base := n.Inner[0]
			bu := unwrapCasts(base)
			if bu != nil && bu.Kind == "DeclRefExpr" && bu.Referenced != nil && mayCross(n.Inner[1]) {
				if bu.Referenced.ID == pid && unwrapCasts(base) != base {
					found = true // cast flat ((T*)p)[n]
					return
				}
				if rowAlias[bu.Referenced.ID] {
					found = true // tracked row-local flat read r[n]
					return
				}
			}
		}
		for _, ch := range n.Inner {
			walk(ch)
		}
		for _, ch := range n.ArrayFiller {
			walk(ch)
		}
	}
	walk(body)
	return found
}

// paramRowConvention reports whether defined function `name`'s
// parameter idx is used exclusively by row convention (see
// paramUses). Only then may call sites hand a row shell over for
// `&arr[0]`/plain decay of an ND parent; outer/mixed/unknown uses
// keep the whole-shell convention.
func (c *fullConverter) paramRowConvention(name string, idx int) bool {
	row, outer := c.paramUses(name, idx)
	return row && !outer && !c.paramFlatUse(name, idx)
}

// paramMixedConvention reports whether the parameter is used by
// BOTH conventions (deref reads and chained reads). Mixed callees
// are normalized to the outer shell in their bodies (deref uses
// rewritten through row 0) and receive suffix shells for
// `&arr[i]` calls.
func (c *fullConverter) paramMixedConvention(name string, idx int) bool {
	row, outer := c.paramUses(name, idx)
	return (row && outer) || (row && c.paramFlatUse(name, idx))
}

// curFuncParamMixed reports whether DeclRef declID is a mixed-
// convention parameter of the function currently being emitted.
func (c *fullConverter) curFuncParamMixed(declID string) bool {
	if c.curFunc == "" || declID == "" {
		return false
	}
	var fn *clangNode
	for _, cand := range c.funcOrder {
		if cand.Name == c.curFunc && c.funcHasBody(cand) {
			fn = cand
			break
		}
	}
	if fn == nil {
		return false
	}
	pi := 0
	for _, ch := range fn.Inner {
		if ch != nil && ch.Kind == "ParmVarDecl" {
			if ch.ID == declID {
				return c.paramMixedConvention(c.curFunc, pi)
			}
			pi++
		}
	}
	return false
}

func dimsEqual(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// mixedSuffixShell materializes a suffix outer shell (rows
// idx..end, sharing row shells) for a mixed-convention callee
// called with `&arr[i]`: its chained reads are relative to row i,
// which neither the whole shell nor the bare row shell satisfies.
// Returns the temp. Bases: real slot-array variables (`.length`
// directly), or decayed-array params (intptr_t shells: temp-bind
// the typed outer array first so `.length`/row reads are
// well-typed; rows stay shared).
func (c *fullConverter) mixedSuffixShell(base, idx *clangNode, paramQual string) (string, bool) {
	if c.noHoist != 0 {
		return "", false
	}
	elemType := decayedArrayElemType(paramQual)
	if elemType == "" || strings.Contains(elemType, "void") {
		return "", false
	}
	bu := unwrapCasts(base)
	if bu == nil {
		return "", false
	}
	pre0 := indentStr(c.curIndent)
	var outerType, baseText string
	if decayedParamBaseNode(bu) {
		outerType = "array[" + decayedArrayElemType(bu.qualType()) + "]"
		if strings.Contains(outerType, "void") {
			return "", false
		}
		btmp := c.nextTemp()
		baseParamText := c.emitExprTop(base, false)
		c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s", pre0, btmp, outerType, baseParamText))
		baseText = btmp
	} else {
		if !strings.HasPrefix(c.ahoyType(bu.qualType()), "array[") {
			return "", false
		}
		// Temp type from the base's own mapped type
		// (spelling-identical to the variable the rows are
		// pushed from).
		outerType = c.ahoyType(bu.qualType())
		baseText = c.emitExprTop(base, false)
	}
	idxText := c.emitExprTop(idx, false)
	tmp := c.nextTemp()
	k := c.nextTemp()
	pre := indentStr(c.curIndent)
	c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = []", pre, tmp, outerType))
	c.hoist = append(c.hoist, fmt.Sprintf("%sloop %s:%s to (%s.length) do", pre, k, idxText, baseText))
	c.hoist = append(c.hoist, fmt.Sprintf("%s%s.push(%s[%s])", indentStr(c.curIndent+1), tmp, baseText, k))
	c.hoist = append(c.hoist, pre+"$")
	// The suffix shell shares row shells with the parent array:
	// null its elements right after the call (raw lane writes, so
	// no ownership assignment frees the rows) so scope teardown
	// does not deep-free the rows a second time.
	k2 := c.nextTemp()
	c.postHoist = append(c.postHoist, fmt.Sprintf("%sloop %s:0 to (%s.length) do ptr_set_i64(&%s[0], %s, 0) $", pre, k2, tmp, tmp, k2))
	return tmp, true
}

// subarrayRowArgMode decides the shell for a decayed-array param
// argument: 0 = keep the whole-shell convention, 1 = pass the
// parent's first row shell (parent dims[1:] == param dims and the
// callee uses the param by row convention), 2 = pass the parent
// shell itself (parent dims == param dims: pointer-to-whole).
func (c *fullConverter) subarrayRowArgMode(name string, idx int, paramQual string, parent *clangNode) int {
	qdims := arrayDimsFromQual(paramQual)
	if len(qdims) == 0 {
		return 0
	}
	// Cast-wrapped bases (`&arr[0]`'s inner decay cast) carry the
	// decayed pointer qualType; unwrap to the array value node.
	parent = unwrapCasts(parent)
	if parent == nil {
		return 0
	}
	dims := c.rootArrayDims(parent)
	if len(dims) == 0 {
		return 0
	}
	if dimsEqual(dims, qdims) {
		return 2
	}
	if len(dims) >= 2 && dims[0] > 0 && dimsEqual(dims[1:], qdims) && c.paramRowConvention(name, idx) {
		return 1
	}
	return 0
}

// mixedCallInitOff resolves a mixed-delta callee call bound to
// resultRef: the runtime delta (result - &base[off]) / 8 slots
// (slot stride is pointer-sized) composed with the argument's
// own offset. Returns base, the offset-init expression text, and
// hoist lines (slot temp binds) to sequence before it.
func (c *fullConverter) mixedCallInitOff(call, resultRef *clangNode) (*clangNode, string, []string, bool) {
	u := unwrapCasts(call)
	if u == nil || u.Kind != "CallExpr" || resultRef == nil {
		return nil, "", nil, false
	}
	paramIdx := -1
	if info := c.returnOffsetInfoFor(callCalleeName(u)); info != nil && info.mixed {
		paramIdx = info.paramIdx
	} else if idx, _, mixed, ok := libArg0ReturnInfo(callCalleeName(u)); ok && mixed {
		paramIdx = idx
	}
	// Member-alias binds with mixed (variable) leaf deltas: the
	// result slot spelling addresses the leaf array inside the
	// argument's storage; measure the leaf index against the
	// leaf base spelling and track through the member chain
	// base (mirrors decayBaseAndOffset's exact compose).
	if mi, okM := c.returnMemberAliasInfoFor(callCalleeName(u)); okM && mi.mixed {
		margs := nonNilNodes(u.Inner)
		if mi.paramIdx+1 < len(margs) {
			argNode := margs[mi.paramIdx+1]
			if elem, okB := c.memberArgElem(argNode); okB {
				inner := elem
				for i, f := range mi.path {
					m := &clangNode{Kind: "MemberExpr", Name: f, Inner: []*clangNode{inner}}
					if i == len(mi.path)-1 {
						m.Type = mi.fieldType
					}
					inner = m
				}
				mi0 := mi
				mi0.delta = 0
				mi0.mixed = false
				if slotText0, slotLines, okS := c.memberSlotSpelling(argNode, &mi0, intLitNode0()); okS {
					savedHoist := c.hoist
					c.hoist = nil
					resText := c.emitExprTop(resultRef, false)
					captured := c.hoist
					c.hoist = savedHoist
					lines := append(append([]string{}, slotLines...), captured...)
					text := fmt.Sprintf("((i64(%s) is 0) ?? 0 : ((i64(%s) - i64(%s)) / 8))", resText, resText, slotText0)
					return inner, text, lines, true
				}
			}
		}
	}
	if paramIdx < 0 {
		// Cross-function continuation binds: a tokNext()-style
		// passthrough callee returns the TU sequence's slot
		// spelling (its return was designated against the TU
		// base), so track through the synthetic TU base with
		// the generic slot formula.
		if c.strtokSeq != nil && c.strtokSeq.tu && c.isStrtokPassthrough(callCalleeName(u)) {
			b := c.strtokSyntheticBase()
			off := strtokOffRefNode()
			if b != nil {
				if _, isStruct := c.structEmitted[innermostArrayElem(decayedArrayElemType(c.strtokSeq.fakeQual))]; !isStruct {
					if slotText, slotLines, okS := c.slotSpellingFromBase(b, off); okS {
						savedHoist := c.hoist
						c.hoist = nil
						resText := c.emitExprTop(resultRef, false)
						offText := c.emitExprTop(off, false)
						captured := c.hoist
						c.hoist = savedHoist
						lines := append(append([]string{}, slotLines...), captured...)
						text := fmt.Sprintf("(%s + ((i64(%s) is 0) ?? 0 : ((i64(%s) - i64(%s)) / 8)))", offText, resText, resText, slotText)
						return b, text, lines, true
					}
				}
			}
		}
		return nil, "", nil, false
	}
	args := nonNilNodes(u.Inner)
	if paramIdx+1 >= len(args) {
		return nil, "", nil, false
	}
	// strtok sequence binds (first call and NULL continuations):
	// the result var holds a packed-temp pointer in value
	// position (runtime delta measured against the temp), but a
	// slot address when the call was cond-designated (applyOne
	// CondSlot substituted the slot spelling into the bind).
	// NULL-continuation args resolve their base through the
	// sequence's first argument.
	seqMatch := c.strtokSeq != nil && paramIdx == 0 && callCalleeName(u) == "strtok" && (u == c.strtokSeq.firstCall || isNullLiteralNode(args[paramIdx+1]))
	usePkDelta := seqMatch && !c.condPackCalls[unwrapCasts(u)]
	pkText := ""
	pkElemArg := args[paramIdx+1]
	if seqMatch {
		pkText = c.strtokSeq.pk
		pkElemArg = c.strtokSeq.firstArg
	}
	// Direct binds of plain-T*-param mixed callees (and lib
	// mixed calls) return pointers into the packed copy made
	// at this call site: measure the delta against the recorded
	// packed text. Cond-designated binds keep the slot formula
	// (applyCondSlot substituted the slot spelling).
	if !usePkDelta && !c.condPackCalls[unwrapCasts(u)] {
		if m := c.packedArgByCall[unwrapCasts(u)]; m != nil {
			if pk, ok := m[paramIdx]; ok && pk != "" {
				usePkDelta = true
				pkText = pk
			}
		}
	}
	b, off, ok := c.slotBaseAndOffset(args[paramIdx+1])
	if !ok && seqMatch {
		if c.strtokSeq.tu {
			b, off, ok = c.strtokSyntheticBase(), strtokOffRefNode(), true
		} else {
			b, off, ok = c.strtokSeq.firstBase, c.strtokSeq.firstOff, true
		}
	}
	if !ok {
		return nil, "", nil, false
	}
	// Struct elements are separately boxed heap objects: their
	// addresses are not stride-uniform, so a pointer-difference
	// delta is meaningless. Untracked lane/member access through
	// the boxed pointer returned by the slot spelling is correct
	// instead (shared box), so decline tracking for struct elems.
	{
		mapped := c.ahoyType(b.qualType())
		if decayedParamBaseNode(b) {
			mapped = decayedArrayElemType(b.qualType())
		}
		if _, isStruct := c.structEmitted[innermostArrayElem(mapped)]; isStruct {
			return nil, "", nil, false
		}
	}
	slotText := ""
	var slotLines []string
	if !usePkDelta {
		slotText, slotLines, ok = c.slotSpellingFromBase(b, off)
		if !ok {
			return nil, "", nil, false
		}
	}
	savedHoist := c.hoist
	c.hoist = nil
	resText := c.emitExprTop(resultRef, false)
	offText := c.emitExprTop(off, false)
	captured := c.hoist
	c.hoist = savedHoist
	lines := append(append([]string{}, slotLines...), captured...)
	// NULL results (strtok/strchr family with no match) carry no
	// meaningful delta: clamp to the argument offset instead of a
	// wild pointer-difference index. Defined mixed callees never
	// return NULL here (provenance), so the clamp is inert.
	var text string
	if usePkDelta {
		text = fmt.Sprintf("(%s + ((i64(%s) is 0) ?? 0 : ((i64(%s) - i64(%s)) / %s)))", offText, resText, resText, pkText, c.packElemSizeText(pkElemArg))
	} else {
		text = fmt.Sprintf("(%s + ((i64(%s) is 0) ?? 0 : ((i64(%s) - i64(%s)) / 8)))", offText, resText, resText, slotText)
	}
	return b, text, lines, true
}

// decayedPtrQualFor builds a pointer-to-array qualType spelling
// (`float [3]` -> `float (*)[3]`) for a synthetic selected-base
// node, so subscript emission temp-binds it typed like a real
// decayed-array parameter shell.
func (c *fullConverter) decayedPtrQualFor(base *clangNode) string {
	if base == nil {
		return ""
	}
	if q := base.qualType(); isDecayedArrayParamQual(q) {
		return q
	}
	dims := c.rootArrayDims(base)
	if len(dims) == 0 {
		return ""
	}
	elem := elemQualOf(base.qualType())
	if elem == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString(elem)
	b.WriteString(" (*)")
	for _, d := range dims[len(dims)-1:] {
		fmt.Fprintf(&b, "[%d]", d)
	}
	return b.String()
}

// twoArgCallInitOff resolves a two-argument conditional
// returner call bound to resultRef: the callee returns a slot
// spelling into argument A's or B's array (chosen by packed
// identity inside the callee). Caller tracking selects the
// base at runtime: a synthetic intptr_t shell temp holds the
// selected array's shell (identity: exact slot equality, or
// slot-range membership for mixed A), and synthetic accesses
// ride the standard slot-decay substitution through it. The
// base-temp declaration depends on the bound result value, so
// it is returned as a post-store line. Declines struct
// elements (boxed addresses are not stride-uniform) and
// mixed-A shapes without a constant slot extent.
func (c *fullConverter) twoArgCallInitOff(call, resultRef *clangNode) (*clangNode, string, []string, []string, bool) {
	u := unwrapCasts(call)
	if u == nil || u.Kind != "CallExpr" || resultRef == nil {
		return nil, "", nil, nil, false
	}
	ti, ok := c.returnTwoArgInfoFor(callCalleeName(u))
	if !ok {
		return nil, "", nil, nil, false
	}
	args := nonNilNodes(u.Inner)
	if ti.aIdx+1 >= len(args) || ti.bIdx+1 >= len(args) {
		return nil, "", nil, nil, false
	}
	argA, argB := args[ti.aIdx+1], args[ti.bIdx+1]
	baseA, offA, okA := c.slotBaseAndOffset(argA)
	baseB, offB, okB := c.slotBaseAndOffset(argB)
	if !okA || !okB {
		return nil, "", nil, nil, false
	}
	// Struct elements: boxed, not stride-uniform (same decline
	// as mixedCallInitOff).
	{
		mapped := c.ahoyType(baseA.qualType())
		if decayedParamBaseNode(baseA) {
			mapped = decayedArrayElemType(baseA.qualType())
		}
		if _, isStruct := c.structEmitted[innermostArrayElem(mapped)]; isStruct {
			return nil, "", nil, nil, false
		}
	}
	// Slot spellings for identity/offset arithmetic (captures
	// typed temp binds for param bases).
	slotA0, slotLinesA, okA2 := c.slotSpellingFromBase(baseA, offA)
	slotB0, slotLinesB, okB2 := c.slotSpellingFromBase(baseB, offB)
	if !okA2 || !okB2 {
		return nil, "", nil, nil, false
	}
	// Selector: exact A equality, or slot-range for mixed A.
	var selCond string
	if ti.aMixed {
		dims := c.rootArrayDims(baseA)
		if len(dims) == 0 {
			return nil, "", nil, nil, false
		}
		total := int64(1)
		for _, d := range dims {
			if d <= 0 {
				return nil, "", nil, nil, false
			}
			total *= int64(d)
		}
		selCond = fmt.Sprintf("((i64(%s) >= i64(%s)) and (i64(%s) < (i64(%s) + (%d * 8))))", "__RES__", slotA0, "__RES__", slotA0, total)
	} else {
		offA2 := offA
		if ti.aDelta != 0 {
			offA2 = addOffNode(offA, intLitNodeV(strconv.FormatInt(ti.aDelta, 10)))
		}
		slotAExact, slA, ok3 := c.slotSpellingFromBase(baseA, offA2)
		if !ok3 {
			return nil, "", nil, nil, false
		}
		_ = slA
		selCond = fmt.Sprintf("(i64(%s) is i64(%s))", "__RES__", slotAExact)
		slotLinesA = append(slotLinesA, slA...)
	}
	savedHoist := c.hoist
	c.hoist = nil
	resText := c.emitExprTop(resultRef, false)
	offAText := c.emitExprTop(offA, false)
	offBText := c.emitExprTop(offB, false)
	baseAText := c.emitExprTop(baseA, false)
	baseBText := c.emitExprTop(baseB, false)
	captured := c.hoist
	c.hoist = savedHoist
	selCond = strings.ReplaceAll(selCond, "__RES__", resText)
	selTmp := c.nextTemp()
	pre := indentStr(c.curIndent)
	lines := append(append([]string{}, slotLinesA...), slotLinesB...)
	lines = append(lines, captured...)
	postLines := []string{fmt.Sprintf("%s%s: intptr_t = (%s ?? i64(%s) : i64(%s))", pre, selTmp, selCond, baseAText, baseBText)}
	valA := fmt.Sprintf("(%s + ((i64(%s) - i64(%s)) / 8))", offAText, resText, slotA0)
	valB := fmt.Sprintf("(%s + ((i64(%s) - i64(%s)) / 8))", offBText, resText, slotB0)
	initOffText := fmt.Sprintf("((i64(%s) is 0) ?? %s : (%s ?? %s : %s))", resText, offAText, selCond, valA, valB)
	fakeQual := c.decayedPtrQualFor(baseA)
	if fakeQual == "" {
		return nil, "", nil, nil, false
	}
	baseNode := &clangNode{Kind: "DeclRefExpr", Type: &clangQualType{QualType: fakeQual}, Referenced: &clangRef{Name: selTmp, ID: selTmp, Kind: "ParmVarDecl"}}
	return baseNode, initOffText, lines, postLines, true
}

// addrIndexDecayBase resolves `&arr1d[idx]` (any index purity) to
// (base, off+idx). Used only by trackSlotDecay's impure-index
// path, which evaluates the index exactly once (see there);
// decayBaseAndOffset's own `&` case stays pure-gated for its
// other callers.
func (c *fullConverter) addrIndexDecayBase(n *clangNode) (*clangNode, *clangNode, bool) {
	u := unwrapCasts(n)
	if u == nil || u.Kind != "UnaryOperator" || u.Opcode != "&" || len(u.Inner) == 0 {
		return nil, nil, false
	}
	sub := unwrapCasts(u.Inner[0])
	if sub == nil || sub.Kind != "ArraySubscriptExpr" || len(sub.Inner) != 2 {
		return nil, nil, false
	}
	b, off, ok := c.decayBaseAndOffset(sub.Inner[0])
	if !ok || strings.Contains(c.ahoyType(b.qualType()), "array[array[") {
		return nil, nil, false
	}
	return b, addOffNode(off, sub.Inner[1]), true
}

// ndImpureRowBase resolves an ND-row decay shape (`&arr[i]`,
// `&arr[i][0]`, `arr[i]`) with an impure index to (parentArray
// node, idxNode, rowQualType, elemForm). elemForm is true for
// element-pointer binds (`&arr[i][0]`, `arr[i]`: base is the row
// node at the evaluated index) and false for pointer-to-row
// binds (`&arr[i]`: base is the parent, offset is the row
// index). Accepts the rhs node or an already-resolved decay base.
func (c *fullConverter) ndImpureRowBase(n *clangNode) (*clangNode, *clangNode, *clangQualType, bool, bool) {
	u := unwrapCasts(n)
	if u == nil {
		return nil, nil, nil, false, false
	}
	elemForm := false
	if u.Kind == "UnaryOperator" && u.Opcode == "&" && len(u.Inner) > 0 {
		inner := unwrapCasts(u.Inner[0])
		// `&arr[i][0]`: element-pointer bind into the row.
		if inner != nil && inner.Kind == "ArraySubscriptExpr" && len(inner.Inner) == 2 {
			if rowSub := unwrapCasts(inner.Inner[0]); rowSub != nil && rowSub.Kind == "ArraySubscriptExpr" && len(rowSub.Inner) == 2 && !pureOffsetExpr(rowSub.Inner[1]) {
				parent := unwrapCasts(rowSub.Inner[0])
				if parent != nil && strings.Contains(c.ahoyType(parent.qualType()), "array[array[") &&
					!(parent.Kind == "DeclRefExpr" && parent.Referenced != nil && (c.packedLocals[parent.Referenced.ID] || c.isStringTypedDeclRef(parent))) &&
					!(parent.Kind == "MemberExpr" && (c.isPackedField(parent) || c.isPackedField2(parent))) {
					return parent, rowSub.Inner[1], rowSub.Type, true, true
				}
				return nil, nil, nil, false, false
			}
		}
		u = inner
	} else {
		// Direct row-decay form (`arr[i]`): element-pointer bind.
		elemForm = true
	}
	if u == nil || u.Kind != "ArraySubscriptExpr" || len(u.Inner) != 2 {
		return nil, nil, nil, false, false
	}
	if pureOffsetExpr(u.Inner[1]) {
		return nil, nil, nil, false, false
	}
	mt := mapCTypeToAhoy(u.qualType())
	if !strings.HasPrefix(mt, "array[") || strings.Contains(mt, "array[array[") {
		return nil, nil, nil, false, false
	}
	parent := unwrapCasts(u.Inner[0])
	if parent == nil {
		return nil, nil, nil, false, false
	}
	if !strings.Contains(c.ahoyType(parent.qualType()), "array[array[") {
		return nil, nil, nil, false, false
	}
	if parent.Kind == "DeclRefExpr" && parent.Referenced != nil && (c.packedLocals[parent.Referenced.ID] || c.isStringTypedDeclRef(parent)) {
		return nil, nil, nil, false, false
	}
	if parent.Kind == "MemberExpr" && (c.isPackedField(parent) || c.isPackedField2(parent)) {
		return nil, nil, nil, false, false
	}
	return parent, u.Inner[1], u.Type, elemForm, true
}

// trackSlotDecay records (or clears) the slot-array base for a
// pointer variable bound from rhs, returning its cursor offset
// temp. isNew reports the temp still needs its declaration line;
// initOff (when non-nil) is the bind-time offset expression, and
// initOffText (when non-empty) is a pre-rendered offset
// expression for runtime-delta (mixed callee) binds, with
// extraLines to sequence before it. resultRef is a synthetic
// DeclRef to the bound variable (mixed-delta init only).
// idxTemp, when non-empty, is the temp the declaration emission
// already bound the index to (impure-index reuse at decl sites).
// storeText, when non-empty, replaces the generic store RHS
// (assignment sites: the index was already evaluated once here).
func (c *fullConverter) trackSlotDecay(declID string, rhs, resultRef *clangNode, idxTemp string, allowEmitIdx bool) (offVar string, isNew bool, tracked bool, initOff *clangNode, initOffText string, extraLines []string, storeText string, postLines []string) {
	if declID == "" {
		return "", false, false, nil, "", nil, "", nil
	}
	b, initOff, ok := c.decayBaseAndOffset(rhs)
	impure := false
	var ndParent, ndIdx *clangNode
	var ndRowType *clangQualType
	ndElemForm := false
	if ok {
		// ND row bases carrying impure indices would re-evaluate
		// the index at every substituted access: rebuild below.
		if pb, pi, rt, ef, isND := c.ndImpureRowBase(b); isND {
			ndParent, ndIdx, ndRowType, ndElemForm, impure, ok = pb, pi, rt, ef, true, false
		}
	}
	if !ok && ndParent == nil {
		if b2, txt, lines, ok2 := c.mixedCallInitOff(rhs, resultRef); ok2 {
			b, initOffText, extraLines, ok = b2, txt, lines, true
		} else if b2, txt, lines, plines, ok2 := c.twoArgCallInitOff(rhs, resultRef); ok2 {
			b, initOffText, extraLines, postLines, ok = b2, txt, lines, plines, true
		} else if b2, off2, ok2 := c.addrIndexDecayBase(rhs); ok2 {
			b, initOff, ok, impure = b2, off2, true, !pureOffsetExpr(off2)
		} else if pb, pi, rt, ef, ok2 := c.ndImpureRowBase(rhs); ok2 {
			ndParent, ndIdx, ndRowType, ndElemForm, impure, ok = pb, pi, rt, ef, true, true
		} else {
			if c.slotDecay != nil {
				delete(c.slotDecay, declID)
			}
			return "", false, false, nil, "", nil, "", nil
		}
	}
	// ND impure row: evaluate the row index once (extraLines from
	// the emission here at assignment sites, or reuse the
	// declaration emission's temp) and base the tracking on the
	// row node at that temp (element-pointer binds) or on the
	// parent with the index as offset (pointer-to-row binds).
	// Declines when no reusable temp exists (packed-materialized
	// decls keep their copy semantics).
	var ndBase *clangNode
	var ndStoreOff *clangNode
	if ndParent != nil {
		var idxText string
		if idxTemp != "" {
			idxText = idxTemp
		} else if allowEmitIdx {
			savedHoist := c.hoist
			c.hoist = nil
			idxText = c.emitExprTop(ndIdx, false)
			extraLines = append(extraLines, c.hoist...)
			c.hoist = savedHoist
		} else {
			if c.slotDecay != nil {
				delete(c.slotDecay, declID)
			}
			return "", false, false, nil, "", nil, "", nil
		}
		idxRef := &clangNode{Kind: "DeclRefExpr", Referenced: &clangRef{Name: idxText, ID: idxText}}
		if ndElemForm {
			ndBase = subscriptNode(ndParent, idxRef)
			ndBase.Type = ndRowType
			ndStoreOff = intLitNode0()
		} else {
			ndBase = ndParent
			ndStoreOff = idxRef
			initOffText = idxText
		}
		b = ndBase
		initOff = nil
	}
	if c.slotDecay == nil {
		c.slotDecay = map[string]slotDecayInfo{}
	}
	info, existed := c.slotDecay[declID]
	isNew = !existed || info.offVar == ""
	if isNew {
		info.offVar = c.nextTemp()
	}
	info.base = b
	c.slotDecay[declID] = info
	if impure && ndParent != nil && idxTemp == "" {
		// Assignment sites: spell the store value at the row
		// base (index already evaluated into extraLines above).
		if st, sl, ok := c.slotSpellingFromBase(ndBase, ndStoreOff); ok {
			storeText = st
			extraLines = append(extraLines, sl...)
		}
	}
	if impure && ndParent == nil {
		// Single-evaluation: emit the index exactly once (here, or
		// reuse the declaration emission's temp), compose the
		// offset init text, and spell the store value at the
		// offset temp so the generic store never re-emits it.
		var offPure, idxNode *clangNode
		if initOff.Kind == "BinaryOperator" && initOff.Opcode == "+" && len(initOff.Inner) == 2 {
			offPure, idxNode = initOff.Inner[0], initOff.Inner[1]
		} else {
			idxNode = initOff
		}
		savedHoist := c.hoist
		c.hoist = nil
		offText := "0"
		if offPure != nil {
			offText = c.emitExprTop(offPure, false)
		}
		idxText := idxTemp
		if idxText == "" {
			idxText = c.emitExprTop(idxNode, false)
		}
		captured := c.hoist
		c.hoist = savedHoist
		extraLines = append(extraLines, captured...)
		initOff = nil
		initOffText = fmt.Sprintf("(%s + %s)", offText, idxText)
		if idxTemp == "" {
			// Store spelling at the already-evaluated index temp
			// (the offset temp is only declared after the store
			// via pendingOffLine at assignment sites).
			idxRef := &clangNode{Kind: "DeclRefExpr", Referenced: &clangRef{Name: idxText, ID: idxText}}
			if st, sl, ok := c.slotSpellingFromBase(b, addOffNode(offPure, idxRef)); ok {
				storeText = st
				extraLines = append(extraLines, sl...)
			}
		}
	}
	return info.offVar, isNew, true, initOff, initOffText, extraLines, storeText, postLines
}

func intLitNode0() *clangNode {
	return &clangNode{Kind: "IntegerLiteral", Value: json.RawMessage(`"0"`)}
}

func intLitNodeV(s string) *clangNode {
	return &clangNode{Kind: "IntegerLiteral", Value: json.RawMessage(strconv.Quote(s))}
}

// slotDecayOffNode returns the cursor offset node for a tracked
// pointer variable: a synthetic DeclRef to its runtime offset temp.
func (c *fullConverter) slotDecayOffNode(dNode, base *clangNode) *clangNode {
	if info, ok := c.slotDecayInfoNode(dNode); ok && info.offVar != "" {
		return &clangNode{Kind: "DeclRefExpr", Referenced: &clangRef{Name: info.offVar, ID: info.offVar}}
	}
	return intLitNode0()
}

func addOffNode(off, idx *clangNode) *clangNode {
	if idx == nil {
		return off
	}
	if off == nil {
		return idx
	}
	return &clangNode{Kind: "BinaryOperator", Opcode: "+", Inner: []*clangNode{off, idx}}
}

func subOffNode(off, idx *clangNode) *clangNode {
	if idx == nil {
		return off
	}
	if off == nil {
		off = intLitNode0()
	}
	return &clangNode{Kind: "BinaryOperator", Opcode: "-", Inner: []*clangNode{off, idx}}
}

func subscriptNode(base, idx *clangNode) *clangNode {
	n := &clangNode{Kind: "ArraySubscriptExpr", Inner: []*clangNode{base, idx}}
	// Carry the element qualType so downstream typing (addr-temp
	// declarations in deep stores, lhsMappedType) sees the element
	// type instead of falling back to int.
	if base != nil {
		if q := elemQualOf(base.qualType()); q != "" {
			n.Type = &clangQualType{QualType: q}
		}
	}
	return n
}

// elemQualOf returns the C element type spelling for an array or
// pointer qualType (`struct Item[8]` -> `struct Item`,
// `struct Item *` -> `struct Item`), or "" when not derivable.
func elemQualOf(q string) string {
	t := strings.TrimSpace(q)
	if t == "" || strings.Contains(t, "(") {
		return ""
	}
	for strings.HasSuffix(t, "]") {
		i := strings.LastIndex(t, "[")
		if i < 0 {
			break
		}
		t = strings.TrimSpace(t[:i])
	}
	for strings.HasSuffix(t, "*") {
		t = strings.TrimSpace(strings.TrimSuffix(t, "*"))
		// after stripping one pointer level, arr-of-pointers suffix
		// brackets may follow (`T *[3]`): strip those too
		for strings.HasSuffix(t, "]") {
			i := strings.LastIndex(t, "[")
			if i < 0 {
				break
			}
			t = strings.TrimSpace(t[:i])
		}
	}
	return t
}

// subSlotDecayRoot rebuilds a Member/ArraySubscript chain whose root
// is a slot-decay DeclRef, substituting the array base node. Returns
// n unchanged when no substitution applies.
// flatIndexTextSuffix renders chained div/mod subscript
// segments spanning an ND array with the given innermost dims
// (plus one unknown outer level) for a flat index text.
func flatIndexTextSuffix(idxText string, dims []int) string {
	prod := 1
	for _, d := range dims {
		prod *= d
	}
	segs := []string{"(" + idxText + " / " + strconv.Itoa(prod) + ")"}
	rem := prod
	for i, d := range dims {
		rem /= d
		if i == len(dims)-1 {
			segs = append(segs, "("+idxText+" % "+strconv.Itoa(d)+")")
		} else {
			segs = append(segs, "(("+idxText+" / "+strconv.Itoa(rem)+") % "+strconv.Itoa(d)+")")
		}
	}
	out := ""
	for _, s := range segs {
		out += "[" + s + "]"
	}
	return out
}

// flatRewriteSubscript rewrites a scalar subscript on a row
// node (or a decayed-array param shell) whose flat index may
// cross row boundaries into a two-level div/mod chain on the
// parent array. Const indices inside the first row keep the
// plain form.
func (c *fullConverter) flatRewriteSubscript(cp, inner, off *clangNode) (*clangNode, bool) {
	if cp == nil || cp.Kind != "ArraySubscriptExpr" || len(cp.Inner) != 2 {
		return nil, false
	}
	if strings.HasPrefix(mapCTypeToAhoy(cp.qualType()), "array[") {
		return nil, false
	}
	// Only scalar element reads span rows; struct-element
	// subscripts (r[0].field) are row-relative by construction.
	if !isNumericAhoyType(c.canonScalar(mapCTypeToAhoy(cp.qualType()))) {
		return nil, false
	}
	iu := unwrapCasts(inner)
	if iu == nil {
		return nil, false
	}
	var parent, rowIdx *clangNode
	var cols int64
	var rowQual string
	if iu.Kind == "ArraySubscriptExpr" && len(iu.Inner) == 2 {
		p := unwrapCasts(iu.Inner[0])
		if p == nil {
			return nil, false
		}
		pdims := c.rootArrayDims(p)
		if len(pdims) < 2 {
			return nil, false
		}
		parent, rowIdx, cols = p, iu.Inner[1], int64(pdims[len(pdims)-1])
		pq := strings.TrimSpace(p.qualType())
		if bi := strings.Index(pq, "["); bi >= 0 {
			if bj := strings.Index(pq[bi:], "]"); bj >= 0 {
				rowQual = strings.TrimSpace(pq[:bi] + pq[bi+bj+1:])
			}
		}
		if rowQual == "" {
			return nil, false
		}
	} else if iu.Kind == "DeclRefExpr" && iu.Referenced != nil && iu.Referenced.Kind == "ParmVarDecl" && isDecayedArrayParamQual(iu.qualType()) {
		// Under row convention the param shell IS a row: div/mod
		// on it would reinterpret row slots as the outer array.
		// Synthetic bases (two-arg selected base, TU strtok base)
		// are not real params of this function: decline.
		rowConv := false
		isRealParam := false
		for _, cand := range c.funcOrder {
			if cand.Name != c.curFunc || !c.funcHasBody(cand) {
				continue
			}
			pi := 0
			for _, ch := range cand.Inner {
				if ch != nil && ch.Kind == "ParmVarDecl" {
					if ch.ID == iu.Referenced.ID {
						isRealParam = true
						if c.paramRowConvention(c.curFunc, pi) {
							rowConv = true
						}
					}
					pi++
				}
			}
		}
		if rowConv || !isRealParam {
			return nil, false
		}
		dims := arrayDimsFromQual(iu.qualType())
		if len(dims) < 1 {
			return nil, false
		}
		parent, rowIdx, cols = iu, intLitNode0(), int64(dims[len(dims)-1])
		rowQual = strings.Replace(iu.qualType(), " (*)", "", 1)
		if strings.Contains(rowQual, "(*") {
			rowQual = strings.Replace(rowQual, "(*)", "", 1)
		}
	} else {
		return nil, false
	}
	flatIdx := addOffNode(off, cp.Inner[1])
	if v, ok := c.evalConstNode(flatIdx, c.switchConstValues()); ok && v >= 0 && v < cols {
		return nil, false
	}
	idxNode := flatIdx
	if !pureOffsetExpr(flatIdx) {
		// Impure index: div/mod would evaluate it twice.
		// Bind it once into a temp (hoisted before the access).
		if c.noHoist != 0 {
			return nil, false
		}
		txt := c.emitExprTop(flatIdx, false)
		tmp := c.nextTemp()
		c.hoist = append(c.hoist, fmt.Sprintf("%s%s: int = %s", indentStr(c.curIndent), tmp, txt))
		idxNode = &clangNode{Kind: "DeclRefExpr", Referenced: &clangRef{Name: tmp, ID: tmp}}
	}
	colsLit := intLitNodeV(strconv.FormatInt(cols, 10))
	div := &clangNode{Kind: "BinaryOperator", Opcode: "/", Inner: []*clangNode{idxNode, colsLit}}
	mod := &clangNode{Kind: "BinaryOperator", Opcode: "%", Inner: []*clangNode{idxNode, colsLit}}
	lvl1 := subscriptNode(parent, addOffNode(rowIdx, div))
	lvl1.Type = &clangQualType{QualType: rowQual}
	lvl2 := subscriptNode(lvl1, mod)
	if cp.Type != nil {
		lvl2.Type = cp.Type
	}
	return lvl2, true
}

func (c *fullConverter) subSlotDecayRoot(n *clangNode) *clangNode {
	if n == nil {
		return n
	}
	if u := unwrapCasts(n); u != nil {
		n = u
	}
	var chain []*clangNode
	cur := n
	for cur != nil && (cur.Kind == "MemberExpr" || cur.Kind == "ArraySubscriptExpr") && len(cur.Inner) > 0 {
		chain = append(chain, cur)
		// Clang inserts decay casts between chained subscripts
		// (`rp[0][0]` parses as `(float*)rp[0]` inside): unwrap so
		// the walk reaches the true root (store LHSs hit this;
		// reads substituted via recursive descent before).
		cur = unwrapCasts(cur.Inner[0])
	}
	if len(chain) == 0 {
		return n
	}
	// `(*d).f` / `(*d)[i]`: the chain root is a (possibly
	// paren/cast-wrapped) deref of the decayed pointer; unwrap it
	// so the offset substitution applies.
	root := cur
	if u2 := unwrapCasts(root); u2 != nil {
		root = u2
	}
	if root.Kind == "UnaryOperator" && root.Opcode == "*" && len(root.Inner) == 1 {
		root = unwrapCasts(root.Inner[0])
	}
	base := c.slotDecayBaseNode(root)
	if base == nil {
		return n
	}
	off := c.slotDecayOffNode(root, base)
	inner := base
	for i := len(chain) - 1; i >= 0; i-- {
		cp := *chain[i]
		cp.Inner = append([]*clangNode{}, chain[i].Inner...)
		if i == len(chain)-1 {
			// Innermost access on the decayed pointer itself:
			// apply the cursor offset (d[i] -> arr[off+i],
			// d->f -> arr[off].f).
			if cp.Kind == "ArraySubscriptExpr" && len(cp.Inner) == 2 {
				// Flat read/write crossing row boundaries on an
				// ND row base (`q[4]` with q = arr[0]`): span
				// rows via div/mod on the parent array.
				if rw, okR := c.flatRewriteSubscript(&cp, inner, off); okR {
					inner = rw
					continue
				}
				cp.Inner[1] = addOffNode(off, cp.Inner[1])
				cp.Inner[0] = inner
				// The substituted base changes this level's element
				// type (e.g. row-node bases): retype from the base
				// so deep-store temp typing follows the new chain.
				// Strip exactly one bracket level (ND parents keep
				// their row type); paren declarators keep the old
				// type (already correct for param bases).
				if iq := strings.TrimSpace(inner.qualType()); strings.HasSuffix(iq, "]") {
					if bi := strings.LastIndex(iq, "["); bi >= 0 {
						if q := strings.TrimSpace(iq[:bi]); q != "" && !strings.Contains(q, "(") {
							cp.Type = &clangQualType{QualType: q}
						}
					}
				}
			} else {
				cp.Inner[0] = subscriptNode(inner, off)
			}
		} else {
			cp.Inner[0] = inner
		}
		inner = &cp
	}
	return inner
}

// hasTrackedLeafCond reports whether a loop condition
// dominantly reads a slot-decay-tracked leaf as a value (the
// direct-leaf transform in emitCondPacked must sequence
// pack/copy-back per iteration, so such guards take the
// in-body guard form instead of the simple loop-while form).
func (c *fullConverter) hasTrackedLeafCond(cond *clangNode) bool {
	if cond == nil {
		return false
	}
	if u := unwrapCasts(cond); u != nil && u.Kind == "DeclRefExpr" {
		return false
	}
	_, ok := c.trackedLeafForReturn(cond)
	return ok
}

// trackedLeafForReturn finds the single slot-decay-tracked
// variable whose VALUE reads dominate a return expression
// (`return r;`, `return r + i;`, `return f ? r : r + 1;`).
// Occurrences in non-value positions (subscript bases/indexes,
// call args, conditions), multiple distinct tracked vars, and
// string literals (word-replacement hazards) decline.
func (c *fullConverter) trackedLeafForReturn(expr *clangNode) (*clangNode, bool) {
	var leaf *clangNode
	leafID := ""
	bad := false
	var walk func(n *clangNode, inValue bool)
	walk = func(n *clangNode, inValue bool) {
		if n == nil || bad {
			return
		}
		u := unwrapCasts(n)
		if u == nil {
			return
		}
		switch u.Kind {
		case "DeclRefExpr":
			if u.Referenced != nil {
				if _, isTracked := c.slotDecayInfoNode(u); isTracked {
					if !inValue {
						bad = true
						return
					}
					if leaf != nil && leafID != u.Referenced.ID {
						bad = true
						return
					}
					leaf, leafID = u, u.Referenced.ID
				}
			}
			return
		case "StringLiteral":
			bad = true
			return
		case "ParenExpr":
			for _, ch := range u.Inner {
				walk(ch, inValue)
			}
			return
		case "ConditionalOperator":
			if len(u.Inner) != 3 {
				bad = true
				return
			}
			walk(u.Inner[0], false)
			walk(u.Inner[1], true)
			walk(u.Inner[2], true)
			return
		case "BinaryOperator":
			// Assignment targets are not value reads; arithmetic,
			// comparison and logical operands are.
			switch u.Opcode {
			case "=":
				if len(u.Inner) == 2 {
					walk(u.Inner[0], false)
					walk(u.Inner[1], true)
				}
			case "+", "-", "==", "!=", "<", ">", "<=", ">=", "&&", "||":
				for _, ch := range u.Inner {
					walk(ch, true)
				}
			default:
				for _, ch := range u.Inner {
					walk(ch, false)
				}
			}
			return
		case "UnaryOperator":
			v := u.Opcode == "-" || u.Opcode == "~" || u.Opcode == "!" || u.Opcode == "+"
			for _, ch := range u.Inner {
				walk(ch, v)
			}
			return
		}
		for _, ch := range u.Inner {
			walk(ch, false)
		}
		for _, ch := range u.ArrayFiller {
			walk(ch, false)
		}
	}
	walk(expr, true)
	if bad || leaf == nil || leaf.Referenced == nil {
		return nil, false
	}
	// A member field spelled like the leaf variable would be
	// corrupted by word replacement of the emitted ident.
	collide := false
	var walk2 func(n *clangNode)
	walk2 = func(n *clangNode) {
		if n == nil || collide {
			return
		}
		if n.Kind == "MemberExpr" && n.Name == leaf.Referenced.Name {
			collide = true
			return
		}
		for _, ch := range n.Inner {
			walk2(ch)
		}
	}
	walk2(expr)
	if collide {
		return nil, false
	}
	return leaf, true
}

// substituteLeafValue rebuilds a return expression with every
// VALUE occurrence of leaf replaced by repl (the packed pointer
// expression), descending only through conditional/binary/
// unary/cast spines — trackedLeafForReturn has already verified
// no leaf occurrences elsewhere. Emission then stays uniformly
// in the packed universe (the binary-operand slot-decay
// substitution would otherwise rewrite `r + 1` branches to
// slot addresses while plain `r` reads stay packed).
func (c *fullConverter) substituteLeafValue(expr, leaf, repl *clangNode) *clangNode {
	if expr == nil || leaf == nil || leaf.Referenced == nil {
		return expr
	}
	var rec func(n *clangNode) *clangNode
	rec = func(n *clangNode) *clangNode {
		if n == nil {
			return n
		}
		if u := unwrapCasts(n); u != nil && u.Kind == "DeclRefExpr" && u.Referenced != nil && u.Referenced.ID == leaf.Referenced.ID {
			return repl
		}
		switch n.Kind {
		case "ConditionalOperator":
			if len(n.Inner) != 3 {
				return n
			}
			cp := *n
			cp.Inner = []*clangNode{n.Inner[0], rec(n.Inner[1]), rec(n.Inner[2])}
			return &cp
		case "BinaryOperator":
			switch n.Opcode {
			case "+", "-", "==", "!=", "<", ">", "<=", ">=", "&&", "||":
				if len(n.Inner) == 2 {
					cp := *n
					cp.Inner = []*clangNode{rec(n.Inner[0]), rec(n.Inner[1])}
					return &cp
				}
			case "=":
				// Leave assignments unsubstituted: emitAssignment's
				// tracked-store substitution (base+offset through
				// the ternary decay tracking) handles the RHS
				// coherently; rewriting it to packed pointers
				// would break that tracking's base resolution.
				return n
			}
			return n
		case "UnaryOperator":
			if (n.Opcode == "-" || n.Opcode == "~" || n.Opcode == "!" || n.Opcode == "+") && len(n.Inner) == 1 {
				cp := *n
				cp.Inner = []*clangNode{rec(n.Inner[0])}
				return &cp
			}
			return n
		}
		if strings.HasSuffix(n.Kind, "CastExpr") || n.Kind == "ImplicitCastExpr" || n.Kind == "ParenListExpr" || n.Kind == "ParenExpr" {
			cp := *n
			cp.Inner = make([]*clangNode, len(n.Inner))
			for i, ch := range n.Inner {
				cp.Inner[i] = rec(ch)
			}
			return &cp
		}
		return n
	}
	return rec(expr)
}

// leafBaseIsParam reports whether a tracked leaf's slot base
// roots at parameter paramIdx of the current function.
func (c *fullConverter) leafBaseIsParam(leaf *clangNode, paramIdx int) bool {
	info, ok := c.slotDecayInfoNode(leaf)
	if !ok {
		return false
	}
	root := info.base
	for root != nil {
		ur := unwrapCasts(root)
		if ur == nil {
			return false
		}
		if (ur.Kind == "MemberExpr" || ur.Kind == "ArraySubscriptExpr") && len(ur.Inner) > 0 {
			root = ur.Inner[0]
			continue
		}
		root = ur
		break
	}
	if root == nil || root.Kind != "DeclRefExpr" || root.Referenced == nil {
		return false
	}
	var fn *clangNode
	for _, cand := range c.funcOrder {
		if cand.Name == c.curFunc && c.funcHasBody(cand) {
			fn = cand
			break
		}
	}
	if fn == nil {
		return false
	}
	params := []*clangNode{}
	for _, ch := range fn.Inner {
		if ch != nil && ch.Kind == "ParmVarDecl" {
			params = append(params, ch)
		}
	}
	if paramIdx < 0 || paramIdx >= len(params) {
		return false
	}
	return params[paramIdx].ID == root.Referenced.ID
}

// decayBranchText wraps a ternary branch that is a bare
// array decay (DeclRef/MemberExpr of array type) as &x[0]:
// the shell text alone is not the C decayed pointer, and
// mixed-branch ternaries otherwise mix shell/slot universes.
func (c *fullConverter) decayBranchText(node *clangNode, text string) string {
	u := unwrapCasts(node)
	if u == nil || (u.Kind != "DeclRefExpr" && u.Kind != "MemberExpr") {
		return text
	}
	if strings.HasPrefix(text, "&") || strings.HasPrefix(text, "string(") {
		return text
	}
	if u.Kind == "DeclRefExpr" && u.Referenced != nil && (c.packedLocals[u.Referenced.ID] || c.isStringTypedDeclRef(u)) {
		return text
	}
	if u.Kind == "MemberExpr" && (c.isPackedField(u) || c.isPackedField2(u)) {
		return text
	}
	if mt := mapCTypeToAhoy(u.qualType()); strings.HasPrefix(mt, "array[") {
		return "&" + text + "[0]"
	}
	return text
}

// trackedBranchSpelling rewrites a ternary branch that is a
// bare slot-decay-tracked pointer variable read to its slot
// spelling (&base[off]): the raw var value is a shell intptr
// (decay binds) or a packed/call result, either way not the
// uniform slot address the other branch forms produce.
func (c *fullConverter) trackedBranchSpelling(node *clangNode, text string) string {
	u := unwrapCasts(node)
	if u == nil || u.Kind != "DeclRefExpr" {
		return text
	}
	info, ok := c.slotDecayInfoNode(u)
	if !ok {
		return text
	}
	if st, lines, okS := c.slotSpellingFromBase(info.base, c.slotDecayOffNode(u, info.base)); okS {
		c.hoist = append(c.hoist, lines...)
		return st
	}
	return text
}

// decayBaseNode unwraps an array-to-pointer decay shape to the array
// value node: plain decays pass through; `&arr[0]` yields arr.
func decayBaseNode(a *clangNode) *clangNode {
	u := unwrapCasts(a)
	if u == nil {
		return nil
	}
	if u.Kind == "UnaryOperator" && u.Opcode == "&" && len(u.Inner) > 0 {
		if sub := unwrapCasts(u.Inner[0]); sub != nil && sub.Kind == "ArraySubscriptExpr" && len(sub.Inner) == 2 {
			if iu := unwrapCasts(sub.Inner[1]); iu != nil && iu.Kind == "IntegerLiteral" && iu.stringValue() == "0" {
				return unwrapCasts(sub.Inner[0])
			}
		}
	}
	return u
}

// tryPackedStructDecay materializes a slot array (array[T] storage:
// AhoyArray of intptr_t slots / boxed elements) into a packed
// malloc'd T* for a callee that expects the C layout (qsort base,
// memcpy, or a converted callee whose parameter is a typed T* whose
// body accesses elements through lanes), queueing a copy-back loop
// (plus free) to run right after the call. Returns the packed temp
// text. The pre-call copy goes to the hoist queue (runs before the
// call line); the copy-back goes to postHoist (drained by hoistCall
// right after the call line, or by emitStmtList after a top-level
// call statement).
// packedDecayShape resolves a decay/address argument to its slot-array
// root plus the subscript indices peeled (outermost first):
// `arr` -> (arr, []), `arr[i]` -> (arr, [i]), `&arr[i][j]` ->
// (arr, [i j]). Pointer variables decayed from a slot array
// (slotDecay) substitute their array base as the root.
func (c *fullConverter) packedDecayShape(a *clangNode) (*clangNode, []*clangNode, bool, bool) {
	u := unwrapCasts(a)
	if u == nil {
		return nil, nil, false, false
	}
	// `*param` decay arg (`sum3(*row)`): the param shell is the root.
	if u.Kind == "UnaryOperator" && u.Opcode == "*" && len(u.Inner) > 0 {
		if inner := unwrapCasts(u.Inner[0]); inner != nil && decayedParamBaseNode(inner) {
			if inner.Referenced != nil && c.curFuncParamMixed(inner.Referenced.ID) {
				// Mixed callee normalized to the outer shell: the
				// root is row 0 (param[0], typed as *param).
				root := &clangNode{Kind: "ArraySubscriptExpr", Inner: []*clangNode{inner, intLitNode0()}, Type: u.Type}
				return root, nil, false, true
			}
			return inner, nil, false, true
		}
	}
	if u.Kind == "UnaryOperator" && u.Opcode == "&" && len(u.Inner) == 1 {
		if inner := unwrapCasts(u.Inner[0]); inner != nil && inner.Kind == "ArraySubscriptExpr" {
			return c.packedDecayShape(inner)
		}
		u = unwrapCasts(u.Inner[0])
		if u == nil {
			return nil, nil, false, false
		}
	}
	var idxs []*clangNode
	for u != nil && u.Kind == "ArraySubscriptExpr" && len(u.Inner) == 2 {
		idxs = append(idxs, u.Inner[1])
		u = unwrapCasts(u.Inner[0])
	}
	if u == nil || (u.Kind != "DeclRefExpr" && u.Kind != "MemberExpr") {
		return nil, nil, false, false
	}
	var off *clangNode
	substituted := false
	if sb := c.slotDecayBaseNode(u); sb != nil {
		// Advanced cursor: the packed pointer must land at the
		// variable's runtime offset inside the packed copy.
		off = c.slotDecayOffNode(u, sb)
		u = sb
		substituted = true
	}
	for i, j := 0, len(idxs)-1; i < j; i, j = i+1, j-1 {
		idxs[i], idxs[j] = idxs[j], idxs[i]
	}
	if substituted && off != nil {
		idxs = append([]*clangNode{off}, idxs...)
	}
	return u, idxs, substituted, true
}

// rootArrayDims returns the declared extents of a slot-array root from
// its qualType suffix, chasing typedefs when needed.
func (c *fullConverter) rootArrayDims(root *clangNode) []int {
	t := strings.TrimSpace(root.qualType())
	for i := 0; i < 16; i++ {
		if dims := arrayDimsFromQual(t); len(dims) > 0 {
			return dims
		}
		b, ok := c.typedefs[t]
		if !ok {
			return nil
		}
		t = strings.TrimSpace(b)
	}
	return nil
}

func isZeroIndexNode(n *clangNode) bool {
	u := unwrapCasts(n)
	return u != nil && u.Kind == "IntegerLiteral" && u.stringValue() == "0"
}

// packedOffsetText renders the packed pointer for the root element at
// the peeled indices: pk itself for a zero offset, else pk + flat
// element offset (strides are element counts per dimension).
func (c *fullConverter) packedOffsetText(pk string, idxs []*clangNode, strides []int) string {
	var terms []string
	for k, n := range idxs {
		if isZeroIndexNode(n) {
			continue
		}
		txt := c.emitExprTop(n, false)
		if k < len(strides) && strides[k] > 1 {
			txt = "(" + txt + " * " + strconv.Itoa(strides[k]) + ")"
		}
		terms = append(terms, txt)
	}
	if len(terms) == 0 {
		return pk
	}
	return "(" + pk + " + (" + strings.Join(terms, " + ") + "))"
}

// libArg0ReturnInfo classifies C library callees whose result
// aliases argument idx: exact (delta 0: memcpy/memmove/memset/
// strcpy/strncpy/strcat/strncat) or runtime-delta (mixed:
// stpcpy/strchr/strrchr/strstr/strpbrk/memchr search into arg0,
// bsearch into arg1, strtok returns a runtime-offset token
// pointer into arg0 when arg0 is non-NULL — NULL continuation
// calls never designate: slotBaseAndOffset declines the NULL
// literal at every consumer). Used for return/condition packing
// designation and caller-side tracking of lib-call binds.
func libArg0ReturnInfo(name string) (idx int, delta int64, mixed bool, ok bool) {
	switch name {
	case "memcpy", "memmove", "memset", "strcpy", "strncpy", "strcat", "strncat":
		return 0, 0, false, true
	case "stpcpy", "strchr", "strrchr", "strstr", "strpbrk", "memchr", "strtok":
		return 0, 0, true, true
	case "bsearch":
		return 1, 0, true, true
	}
	return 0, 0, false, false
}

// returnPackUnsafe reports whether packing argument i in return
// position could hand the caller a pointer to the packed temp
// (which copy-back frees before the return): pointer-returning
// callees may alias their argument (memcpy returns dst, helpers
// return param+const). Scalar-returning callees are always safe.
func (c *fullConverter) returnPackUnsafe(name string, i int, csig *funcSig, callNode *clangNode) bool {
	if !(c.inReturn || c.condPack) || csig == nil {
		return false
	}
	ret := strings.TrimSpace(csig.ret)
	isPtrRet := strings.HasSuffix(ret, "*") || ret == "string" || ret == "intptr_t" || ret == "uintptr_t"
	if c.definedFuncs[name] {
		if info := c.returnOffsetInfoFor(name); info != nil && info.paramIdx == i {
			// Param+const/mixed returner: packable only for the
			// designated outermost return-position call whose
			// packed result is discarded in favour of the
			// slot-base spelling (retPackCall), or the designated
			// condition-position call sequenced by applyCondSlot
			// (condPackCall).
			if callNode != nil {
				u := unwrapCasts(callNode)
				if (c.retPackCall != nil && u == c.retPackCall) || c.condPackCalls[u] {
					return false
				}
			}
			return true
		}
		// Two-argument conditional returners: packable only for
		// the designated call (identity-selected slot spelling).
		if ti, ok := c.returnTwoArgInfoFor(name); ok && (i == ti.aIdx || i == ti.bIdx) {
			if callNode != nil {
				u := unwrapCasts(callNode)
				if (c.retPackCall != nil && u == c.retPackCall) || c.condPackCalls[u] {
					return false
				}
			}
			return true
		}
		// Member-alias returners (return d->buf): packable only
		// for the designated call (member slot spelling).
		if mi, ok := c.returnMemberAliasInfoFor(name); ok && i == mi.paramIdx {
			if callNode != nil {
				u := unwrapCasts(callNode)
				if (c.retPackCall != nil && u == c.retPackCall) || c.condPackCalls[u] {
					return false
				}
			}
			return true
		}
		// Independent returns (globals/statics, NULL, pointer
		// fields) never point into a packed temp: packing any
		// argument is safe in return/condition position.
		if isPtrRet && c.returnIndependentOfParams(name) {
			return false
		}
		return isPtrRet
	}
	// C callees: pointer-returning functions conventionally
	// return an argument (usually arg 0). Packing is
	// all-or-nothing per call in return position: a packed src
	// with an unpacked slot-address dst (memcpy) is worse than
	// neither, so exclude every arg — except designated
	// arg0-returning library calls (memcpy family), whose packed
	// result is replaced by the slot-base spelling.
	if _, _, _, ok := libArg0ReturnInfo(name); ok {
		if callNode != nil {
			u := unwrapCasts(callNode)
			if (c.retPackCall != nil && u == c.retPackCall) || c.condPackCalls[u] {
				return false
			}
		}
		return true
	}
	return isPtrRet
}

func (c *fullConverter) tryPackedStructDecay(a *clangNode, argText string) (string, bool) {
	if c.noHoist != 0 || c.suppressPacked {
		return "", false
	}
	root, idxs, substituted, ok := c.packedDecayShape(a)
	if !ok {
		return "", false
	}
	// Depth-1 interior decays (&arr[i], i != 0) keep their pre-ND
	// behavior: codegen slot addressing already yields the element
	// address for struct arrays (qoa's &s->lms[chan] relies on it),
	// and packing them here broke live conversions. Only whole-root
	// depth-1 decays pack (&arr[0] included), plus slot-decay
	// pointer vars: their shape idxs start with the runtime cursor
	// offset node, which packedOffsetText applies.
	if len(idxs) > 0 {
		depth := 0
		for t := c.ahoyType(root.qualType()); strings.HasPrefix(t, "array["); depth++ {
			t = strings.TrimSuffix(strings.TrimPrefix(t, "array["), "]")
		}
		if depth < 2 && !substituted {
			// &arr[0] is the whole-root decay in disguise.
			allZero := true
			for _, ix := range idxs {
				if !isZeroIndexNode(ix) {
					allZero = false
					break
				}
			}
			if !allZero {
				return "", false
			}
			idxs = nil
		}
	}
	mapped := c.ahoyType(root.qualType())
	if decayedParamBaseNode(root) {
		// Param roots are intptr_t shells; the slot-array type
		// comes from the decayed-array qualType.
		mapped = decayedArrayElemType(root.qualType())
	}
	if !strings.HasPrefix(mapped, "array[") || !strings.HasSuffix(mapped, "]") {
		return "", false
	}
	depth := 0
	for t := mapped; strings.HasPrefix(t, "array["); depth++ {
		t = strings.TrimSuffix(strings.TrimPrefix(t, "array["), "]")
	}
	elem := innermostArrayElem(mapped)
	// Already-packed locals (malloc'd pointer vars) are genuine
	// packed pointers — no materialization (and no .length).
	// String-held tables decay to the string value itself; their
	// storage must never be slot-packed (copy-back would assign
	// into an immutable string).
	if root.Kind == "DeclRefExpr" && root.Referenced != nil {
		if c.packedLocals[root.Referenced.ID] {
			return "", false
		}
		if c.isStringTypedDeclRef(root) {
			return "", false
		}
	}
	// Multi-dimensional roots need every declared extent (the packed
	// copy flattens the whole root); 1D roots keep the dynamic
	// .length path below.
	var dims []int
	var strides []int
	total := 0
	if depth >= 2 {
		dims = c.rootArrayDims(root)
		if len(dims) != depth {
			return "", false
		}
		strides = make([]int, depth)
		total = 1
		for k := depth - 1; k >= 0; k-- {
			if dims[k] <= 0 {
				return "", false
			}
			strides[k] = total
			total *= dims[k]
			if total > 262144 {
				return "", false
			}
		}
	}
	_, isStruct := c.structEmitted[elem]
	atFn := ""
	elemSize := 0
	canon := c.canonScalar(elem)
	if !isStruct {
		var lok bool
		atFn, elemSize, lok = laneForCanon(canon)
		if !lok {
			switch canon {
			case "intptr_t", "uintptr_t", "size_t", "ssize_t", "ptrdiff_t":
				atFn, elemSize, lok = "ptr_i64_at", 8, true
			case "u8", "i8":
				atFn, elemSize, lok = "ptr_u8_at", 1, true
			case "char":
				// 1D char roots are string-held unless proven
				// slot storage (string-typed DeclRefs were
				// excluded above); ND char arrays are always
				// slot storage.
				if depth >= 2 || root.Kind == "DeclRefExpr" {
					atFn, elemSize, lok = "ptr_u8_at", 1, true
				}
			}
		}
		if !lok {
			return "", false
		}
		// Byte fields already lane-addressed as packedFields keep
		// their existing spelling.
		if root.Kind == "MemberExpr" && (c.isPackedField(root) || c.isPackedField2(root)) {
			return "", false
		}
	}
	baseText := argText
	if len(idxs) > 0 || strings.HasPrefix(argText, "&") || c.slotDecayBaseNode(unwrapCasts(a)) != nil || decayedParamBaseNode(root) {
		// Interior/address spelling: re-derive the bare root text.
		baseText = c.emitExprTop(root, false)
	}
	if baseText == "" || strings.ContainsAny(baseText, " \t()") {
		return "", false
	}
	keyText := baseText
	// Same-root arguments of one call (memmove(&b[i][0], &b[j][0], n))
	// share a single packed temp: separate snapshots would let the
	// later copy-back clobber the earlier with pre-call contents.
	if c.packedCache != nil {
		if pk, hit := c.packedCache[keyText]; hit {
			return c.packedOffsetText(pk, idxs, strides), true
		}
	}
	pk := c.nextTemp()
	offsetText := c.packedOffsetText(pk, idxs, strides)
	pre := indentStr(c.curIndent)
	inner := indentStr(c.curIndent + 1)
	// Subscript-bearing bases (`stack[0].scale`) cannot be LHS
	// targets in the copy-back loop (Ahoy admits one subscript per
	// LHS): bind the array value (shared AhoyArray shell) to a temp.
	// Decayed-param roots bind too: the intptr_t shell has no
	// .length/subscript typing for the copy loops.
	if strings.Contains(baseText, "[") || decayedParamBaseNode(root) {
		btmp := c.nextTemp()
		c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s", pre, btmp, mapped, baseText))
		baseText = btmp
	}
	if c.packedCache != nil {
		c.packedCache[keyText] = pk
	}
	if depth >= 2 {
		idx1 := c.nextTemp()
		idx2 := c.nextTemp()
		totalText := strconv.Itoa(total)
		multiIdx := func(v string) []string {
			out := make([]string, depth)
			for k := 0; k < depth; k++ {
				if strides[k] == 1 {
					out[k] = "(" + v + " % " + strconv.Itoa(dims[k]) + ")"
				} else {
					out[k] = "((" + v + " / " + strconv.Itoa(strides[k]) + ") % " + strconv.Itoa(dims[k]) + ")"
				}
			}
			return out
		}
		elemText := func(v string) string {
			s := baseText
			for _, ix := range multiIdx(v) {
				s += "[" + ix + "]"
			}
			return s
		}
		// Copy-back lines for one element: bind each row prefix to a
		// temp (one subscript per LHS), store the leaf, write the
		// prefixes back out.
		backLines := func(valueText string) []string {
			ixs := multiIdx(idx2)
			var lines []string
			var temps []string
			prefix := baseText
			for k := 0; k < depth-1; k++ {
				tmp := c.nextTemp()
				typ := mapped
				for l := 0; l <= k; l++ {
					typ = strings.TrimSuffix(strings.TrimPrefix(typ, "array["), "]")
				}
				lines = append(lines, fmt.Sprintf("%s%s: %s = %s[%s]", inner, tmp, typ, prefix, ixs[k]))
				temps = append(temps, tmp)
				prefix = tmp
			}
			lines = append(lines, fmt.Sprintf("%s%s[%s] = %s", inner, prefix, ixs[depth-1], valueText))
			for k := depth - 2; k >= 0; k-- {
				parent := baseText
				if k > 0 {
					parent = temps[k-1]
				}
				lines = append(lines, fmt.Sprintf("%s%s[%s] = %s", inner, parent, ixs[k], temps[k]))
			}
			return lines
		}
		if isStruct {
			c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s * = malloc((%s * sizeof(%s)))", pre, pk, elem, totalText, elem))
			c.hoist = append(c.hoist, fmt.Sprintf("%sloop %s:0 to %s do", pre, idx1, totalText))
			c.hoist = append(c.hoist, fmt.Sprintf("%s%s[%s] = %s", inner, pk, idx1, elemText(idx1)))
			c.hoist = append(c.hoist, pre+"$")
			c.postHoist = append(c.postHoist, fmt.Sprintf("%sloop %s:0 to %s do", pre, idx2, totalText))
			c.postHoist = append(c.postHoist, backLines(pk+"["+idx2+"]")...)
			c.postHoist = append(c.postHoist, pre+"$")
		} else {
			setFn := ptrSetFn(atFn)
			pkElem := elem
			if pkElem == "char" {
				pkElem = "u8"
			}
			c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s * = malloc((%s * %d))", pre, pk, pkElem, totalText, elemSize))
			c.hoist = append(c.hoist, fmt.Sprintf("%sloop %s:0 to %s do", pre, idx1, totalText))
			c.hoist = append(c.hoist, fmt.Sprintf("%s%s(%s, %s, %s)", inner, setFn, pk, idx1, elemText(idx1)))
			c.hoist = append(c.hoist, pre+"$")
			castName := canon
			switch canon {
			case "intptr_t", "uintptr_t", "size_t", "ssize_t", "ptrdiff_t":
				castName = "i64" // intptr_t()/size_t() are not cast-calls in Ahoy
			}
			c.postHoist = append(c.postHoist, fmt.Sprintf("%sloop %s:0 to %s do", pre, idx2, totalText))
			c.postHoist = append(c.postHoist, backLines(fmt.Sprintf("%s(%s(%s, %s))", castName, atFn, pk, idx2))...)
			c.postHoist = append(c.postHoist, pre+"$")
		}
		// Plain free via an i64 cast: the packed temp holds SHALLOW
		// copies (struct/array fields shared with the slot array).
		// free() on a struct-typed pointer would route to the pool
		// Release fn, which deep-frees those shared fields (and
		// pool-links the malloc block) - corrupting the caller's
		// storage. The i64 argument infers non-struct, keeping the
		// plain C free.
		c.postHoist = append(c.postHoist, pre+"unsafe: free(i64("+pk+"))")
		return offsetText, true
	}
	idx1 := c.nextTemp()
	idx2 := c.nextTemp()
	lenText := "(" + baseText + ".length)"
	if isStruct {
		c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s * = malloc((%s * sizeof(%s)))", pre, pk, elem, lenText, elem))
		c.hoist = append(c.hoist, fmt.Sprintf("%sloop %s:0 to %s do", pre, idx1, lenText))
		c.hoist = append(c.hoist, fmt.Sprintf("%s%s[%s] = %s[%s]", inner, pk, idx1, baseText, idx1))
		c.hoist = append(c.hoist, pre+"$")
		c.postHoist = append(c.postHoist, fmt.Sprintf("%sloop %s:0 to %s do", pre, idx2, lenText))
		c.postHoist = append(c.postHoist, fmt.Sprintf("%s%s[%s] = %s[%s]", inner, baseText, idx2, pk, idx2))
		c.postHoist = append(c.postHoist, pre+"$")
	} else {
		setFn := ptrSetFn(atFn)
		pkElem := elem
		if pkElem == "char" {
			pkElem = "u8"
		}
		c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s * = malloc((%s * %d))", pre, pk, pkElem, lenText, elemSize))
		c.hoist = append(c.hoist, fmt.Sprintf("%sloop %s:0 to %s do", pre, idx1, lenText))
		c.hoist = append(c.hoist, fmt.Sprintf("%s%s(%s, %s, %s[%s])", inner, setFn, pk, idx1, baseText, idx1))
		c.hoist = append(c.hoist, pre+"$")
		castName := canon
		switch canon {
		case "intptr_t", "uintptr_t", "size_t", "ssize_t", "ptrdiff_t":
			castName = "i64" // intptr_t()/size_t() are not cast-calls in Ahoy
		}
		c.postHoist = append(c.postHoist, fmt.Sprintf("%sloop %s:0 to %s do", pre, idx2, lenText))
		c.postHoist = append(c.postHoist, fmt.Sprintf("%s%s[%s] = %s(%s(%s, %s))", inner, baseText, idx2, castName, atFn, pk, idx2))
		c.postHoist = append(c.postHoist, pre+"$")
	}
	// Plain free via an i64 cast (see the ND branch above): struct
	// packed temps are shallow copies; free() on the struct pointer
	// would deep-release shared fields.
	c.postHoist = append(c.postHoist, pre+"unsafe: free(i64("+pk+"))")
	return offsetText, true
}

// emitMemcpySlotRewrite rewrites memcpy(dst, src, n) when either side
// addresses a decayed 2D byte-array field (slot storage): the copy
// becomes a flat-index loop reading/writing slot elements on that side
// and packed bytes on the pointer side. Returns the dst expression
// text (memcpy's result). False when neither side is such a field.
func (c *fullConverter) emitMemcpySlotRewrite(argNodes []*clangNode) (string, bool) {
	dstType := mapCTypeToAhoy(argNodes[0].qualType())
	if strings.Contains(dstType, "(") {
		return "", false
	}
	dstRef, dstSlot := c.classifySlot2D(argNodes[0])
	srcRef, srcSlot := c.classifySlot2D(argNodes[1])
	if !dstSlot && !srcSlot {
		return "", false
	}
	if dstSlot {
		dstType = dstRef.leaf + " *"
		if dstRef.leaf == "char" {
			dstType = "char *"
		}
	}
	pre := indentStr(c.curIndent)
	savedHoist := c.hoist
	c.hoist = nil
	var dstText, srcPtrText string
	wrapDecay := func(node *clangNode, text string) string {
		if au := unwrapCasts(node); au != nil && c.isArrayDecayBase(au) {
			return "&" + text + "[0]"
		}
		return text
	}
	if dstSlot {
		dstText = "&" + dstRef.memberText + "[(" + dstRef.base + " / " + strconv.Itoa(dstRef.cols) + ")][(" + dstRef.base + " % " + strconv.Itoa(dstRef.cols) + ")]"
	} else {
		dstText = wrapDecay(argNodes[0], c.emitExprTop(argNodes[0], false))
	}
	if !srcSlot {
		srcPtrText = wrapDecay(argNodes[1], c.emitExprTop(argNodes[1], false))
	}
	nText := c.emitExprTop(argNodes[2], false)
	hoist := c.takeHoist()
	idx := c.nextTemp()
	lines := append(savedHoist, hoist...)
	lines = append(lines, fmt.Sprintf("%s%s: int = 0", pre, idx))
	lines = append(lines, fmt.Sprintf("%sloop while (%s < %s) do", pre, idx, nText))
	inner := indentStr(c.curIndent + 1)
	srcExpr := ""
	if srcSlot {
		srcExpr = srcRef.elemText("(" + srcRef.base + " + " + idx + ")")
	} else {
		srcExpr = "ptr_u8_at(" + srcPtrText + ", " + idx + ")"
	}
	if dstSlot {
		dstElem := dstRef.elemText("(" + dstRef.base + " + " + idx + ")")
		lines = append(lines, fmt.Sprintf("%s%s = u8(int(%s))", inner, dstElem, srcExpr))
	} else {
		lines = append(lines, fmt.Sprintf("%sptr_set_u8(%s, %s, int(%s))", inner, dstText, idx, srcExpr))
	}
	lines = append(lines, fmt.Sprintf("%s%s += 1", inner, idx))
	lines = append(lines, pre+"$")
	// Bind the result (memcpy returns dst) to a temp: a bare
	// parenthesized dst text re-emitted as a statement does not
	// generate valid C.
	retTmp := c.nextTemp()
	lines = append(lines, fmt.Sprintf("%s%s: %s = %s", pre, retTmp, dstType, dstText))
	c.hoist = lines
	return retTmp, true
}

// emitMemsetStructReset rewrites memset(p, 0, sizeof(T)) for Ahoy
// struct T as a defaults-applying reset. Returns the pointer text.
func (c *fullConverter) emitMemsetStructReset(call *clangNode, argNodes []*clangNode) (string, bool) {
	arg0 := argNodes[0]
	// Destination base type must be an emitted Ahoy struct.
	dest := unwrapCasts(arg0)
	isAddrOfPlace := false
	if dest != nil && dest.Kind == "UnaryOperator" && dest.Opcode == "&" && len(dest.Inner) > 0 {
		isAddrOfPlace = true
		dest = unwrapCasts(dest.Inner[0])
	}
	if dest == nil {
		return "", false
	}
	// Decayed multi-dim array parameter reset (`memset(hist, 0,
	// sizeof(hist))` with hist an intptr_t-mapped array parameter):
	// zero every slot through row temps — a raw memset over slot
	// storage would corrupt the AhoyArray shells.
	if dest.Kind == "DeclRefExpr" && !isAddrOfPlace {
		if dims := arrayDimsFromQual(dest.qualType()); len(dims) >= 1 && len(dims) <= 2 && dims[0] > 0 {
			if sz := unwrapCasts(argNodes[2]); sz != nil && sz.Kind == "UnaryExprOrTypeTraitExpr" && sz.Name == "sizeof" && c.emitExprTop(argNodes[1], false) == "0" {
				qt := dest.qualType()
				base := qt
				if i := strings.Index(qt, "["); i >= 0 {
					base = qt[:i]
				}
				var parts []string
				for _, f := range strings.Fields(base) {
					if f != "(*)" && f != "(&)" && f != "(*" && f != "(&" {
						parts = append(parts, f)
					}
				}
				elem := mapCTypeToAhoy(strings.Join(parts, " "))
				zero := c.zeroLiteralForType(elem)
				baseText := c.emitExprTop(dest, false)
				pre := indentStr(c.curIndent)
				if len(dims) == 1 {
					idx := c.nextTemp()
					c.hoist = append(c.hoist, fmt.Sprintf("%sloop %s:0 to %d do", pre, idx, dims[0]))
					c.hoist = append(c.hoist, fmt.Sprintf("%s%s[%s] = %s", indentStr(c.curIndent+1), baseText, idx, zero))
					c.hoist = append(c.hoist, pre+"$")
				} else {
					i0 := c.nextTemp()
					row := c.nextTemp()
					i1 := c.nextTemp()
					c.hoist = append(c.hoist, fmt.Sprintf("%sloop %s:0 to %d do", pre, i0, dims[0]))
					c.hoist = append(c.hoist, fmt.Sprintf("%s%s: array[%s] = %s[%s]", indentStr(c.curIndent+1), row, elem, baseText, i0))
					c.hoist = append(c.hoist, fmt.Sprintf("%sloop %s:0 to %d do", indentStr(c.curIndent+1), i1, dims[1]))
					c.hoist = append(c.hoist, fmt.Sprintf("%s%s[%s] = %s", indentStr(c.curIndent+2), row, i1, zero))
					c.hoist = append(c.hoist, indentStr(c.curIndent+1)+"$")
					c.hoist = append(c.hoist, pre+"$")
				}
				return baseText, true
			}
		}
	}
	mappedDest := mapCTypeToAhoy(dest.qualType())
	// Whole-array memset (sizeof(arr)): reset every struct element to
	// its defaults — a raw memset would null the AhoyArray* fields.
	if strings.HasPrefix(mappedDest, "array[") && strings.HasSuffix(mappedDest, "]") {
		elemBase := strings.TrimSuffix(strings.TrimPrefix(mappedDest, "array["), "]")
		if _, isStruct := c.structEmitted[elemBase]; !isStruct {
			return "", false
		}
		if c.emitExprTop(argNodes[1], false) != "0" {
			return "", false
		}
		sz := unwrapCasts(argNodes[2])
		if sz == nil || sz.Kind != "UnaryExprOrTypeTraitExpr" || sz.Name != "sizeof" || sz.ArgType != nil {
			return "", false
		}
		inner := nonNilNodes(sz.Inner)
		if len(inner) == 0 {
			return "", false
		}
		szNode := unwrapCasts(inner[0])
		if szNode == nil || mapCTypeToAhoy(szNode.qualType()) != mappedDest {
			return "", false
		}
		arrText := ""
		if isAddrOfPlace && dest.Kind == "ArraySubscriptExpr" && len(dest.Inner) == 2 {
			if iu := unwrapCasts(dest.Inner[1]); iu != nil && iu.Kind == "IntegerLiteral" && iu.stringValue() == "0" {
				arrText = c.emitExprTop(dest.Inner[0], false)
			}
		} else if !isAddrOfPlace {
			arrText = c.emitExprTop(dest, false)
		}
		if arrText == "" {
			return "", false
		}
		pre := indentStr(c.curIndent)
		idx := c.nextTemp()
		c.hoist = append(c.hoist, fmt.Sprintf("%sloop %s:0 to (%s.length) do", pre, idx, arrText))
		c.hoist = append(c.hoist, fmt.Sprintf("%s%s[%s] = %s{}", indentStr(c.curIndent+1), arrText, idx, elemBase))
		c.hoist = append(c.hoist, pre+"$")
		return c.emitExprTop(argNodes[0], false), true
	}
	base := strings.TrimSpace(strings.TrimSuffix(mappedDest, "*"))
	if isAddrOfPlace {
		base = mappedDest
	}
	fields, isStruct := c.structEmitted[base]
	if !isStruct || len(fields) == 0 {
		return "", false
	}
	// Value must be literal 0.
	if c.emitExprTop(argNodes[1], false) != "0" {
		return "", false
	}
	// Size must be sizeof(T) / sizeof(*p) / sizeof(place).
	sz := unwrapCasts(argNodes[2])
	if sz == nil || sz.Kind != "UnaryExprOrTypeTraitExpr" || sz.Name != "sizeof" {
		return "", false
	}
	sizeBase := ""
	if sz.ArgType != nil {
		sizeBase = mapCTypeToAhoy(sz.ArgType.QualType)
	} else if len(nonNilNodes(sz.Inner)) > 0 {
		inner := unwrapCasts(nonNilNodes(sz.Inner)[0])
		if inner != nil && inner.Kind == "UnaryOperator" && inner.Opcode == "*" && len(inner.Inner) > 0 {
			inner = unwrapCasts(inner.Inner[0])
		}
		if inner != nil {
			sizeBase = strings.TrimSpace(strings.TrimSuffix(mapCTypeToAhoy(inner.qualType()), "*"))
		}
	}
	if sizeBase != base {
		return "", false
	}
	pre := indentStr(c.curIndent)
	arg0Text := c.emitExprTop(arg0, false)
	if isAddrOfPlace {
		placeText := c.emitExprTop(dest, false)
		c.hoist = append(c.hoist, fmt.Sprintf("%s%s = %s{}", pre, placeText, base))
		// Statement-position calls append the return text as a
		// statement; `&g` would not parse there. The place text is
		// a harmless expression statement (nested-value uses of
		// memset(&g, ...) are vanishingly rare).
		return placeText, true
	}
	tmp := c.nextTemp()
	c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s{}", pre, tmp, base, base))
	for _, f := range fields {
		c.hoist = append(c.hoist, fmt.Sprintf("%s%s.%s = %s.%s", pre, arg0Text, f, tmp, f))
	}
	return arg0Text, true
}

// emitCallTop emits a call; top=true means statement position (the
// result is discarded), which permits packed-decay materialization
// even for callees whose return value aliases an argument buffer
// (memcpy/memmove/bsearch): copy-back frees the packed temp, so a
// used result must never point into it.
func (c *fullConverter) emitCallTop(e *clangNode, top bool) string {
	// Same-root packed arguments of this call share one packed temp
	// (see tryPackedStructDecay); nested calls get their own scope.
	savedPackedCache := c.packedCache
	c.packedCache = map[string]string{}
	defer func() { c.packedCache = savedPackedCache }()
	if len(e.Inner) == 0 {
		return "0"
	}
	callee := unwrapCasts(e.Inner[0])
	name := ""
	if callee != nil && callee.Kind == "DeclRefExpr" && callee.Referenced != nil {
		name = callee.Referenced.Name
		if name == "" {
			if decl := c.declByID[callee.Referenced.ID]; decl != nil {
				name = decl.Name
			}
		}
	}
	// Varargs lowering: va_start binds the va_list var to the current
	// function's cursor array and resets the cursor; va_end is a no-op.
	if name == "__builtin_va_start" && len(e.Inner) >= 2 {
		if ap := unwrapCasts(e.Inner[1]); ap != nil && ap.Kind == "DeclRefExpr" && ap.Referenced != nil && c.vaArgsSource != "" {
			if c.vaSources == nil {
				c.vaSources = map[string]string{}
			}
			c.vaSources[ap.Referenced.Name] = c.vaArgsSource
		}
		if c.noHoist == 0 {
			c.hoist = append(c.hoist, indentStr(c.curIndent)+"__va_cur = 0")
		}
		return "0"
	}
	if name == "__builtin_va_end" || name == "__builtin_va_copy" {
		return "0"
	}
	args := []string{}
	argNodes := e.Inner[1:]
	// memset(p, 0, sizeof(T)) on an Ahoy struct: C zeroes the object,
	// which would null its AhoyArray* fields (defaults never applied
	// because the struct came from malloc). Rewrite as a default
	// literal copy: temp T{} then per-field stores through p (pointer
	// identity preserved), or a whole-value assign for &place.
	if name == "memset" && len(argNodes) == 3 && c.noHoist == 0 {
		if txt, ok := c.emitMemsetStructReset(e, argNodes); ok {
			return txt
		}
	}
	// Byte swaps lower to shift/or trees over a typed temp value text.
	if (name == "__builtin_bswap16" || name == "__builtin_bswap32" || name == "__builtin_bswap64") && len(argNodes) == 1 {
		typ := "u16"
		if name == "__builtin_bswap32" {
			typ = "u32"
		} else if name == "__builtin_bswap64" {
			typ = "u64"
		}
		x := typ + "(" + c.emitExprTop(argNodes[0], false) + ")"
		switch typ {
		case "u16":
			return "((" + x + " << 8) | ((" + x + " >> 8) & 255))"
		case "u32":
			return "(((" + x + " << 24) & 4278190080) | ((" + x + " << 8) & 16711680) | ((" + x + " >> 8) & 65280) | ((" + x + " >> 24) & 255))"
		default:
			return "(((" + x + " & 0xFF) << 56) | ((" + x + " & 0xFF00) << 40) | ((" + x + " & 0xFF0000) << 24) | ((" + x + " & 0xFF000000) << 8) | ((" + x + " >> 8) & 0xFF000000) | ((" + x + " >> 24) & 0xFF0000) | ((" + x + " >> 40) & 0xFF00) | ((" + x + " >> 56) & 0xFF))"
		}
	}
	// __builtin_expect(x, v) is the identity.
	if name == "__builtin_expect" && len(argNodes) >= 1 {
		return c.emitExprTop(argNodes[0], false)
	}
	// __builtin_clz/ctz (and l/ll forms): counting loops over a temp.
	// Width follows the C form (int/long/long long = 4/8/8 bytes here).
	if (strings.HasPrefix(name, "__builtin_clz") || strings.HasPrefix(name, "__builtin_ctz")) && len(argNodes) == 1 && c.noHoist == 0 {
		isClz := strings.Contains(name, "clz")
		width := uint(32)
		if strings.HasSuffix(name, "ll") || strings.HasSuffix(name, "l") {
			width = 64
		}
		typ := "u32"
		if width == 64 {
			typ = "u64"
		}
		argText := c.emitExprTop(argNodes[0], false)
		tmp := c.nextTemp()
		cnt := c.nextTemp()
		pre := indentStr(c.curIndent)
		c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s(%s)", pre, tmp, typ, typ, argText))
		c.hoist = append(c.hoist, fmt.Sprintf("%s%s: int = 0", pre, cnt))
		var cond, step string
		if isClz {
			cond = fmt.Sprintf("((%s & %s) is 0)", tmp, typ+"(2147483648)")
			if width == 64 {
				cond = fmt.Sprintf("((%s & u64(9223372036854775808)) is 0)", tmp)
			}
			step = fmt.Sprintf("%s = %s(%s << 1)", tmp, typ, tmp)
		} else {
			cond = fmt.Sprintf("((%s & 1) is 0)", tmp)
			step = fmt.Sprintf("%s = %s(%s >> 1)", tmp, typ, tmp)
		}
		cond = "(" + cond + " and (" + tmp + " is not 0))"
		c.hoist = append(c.hoist, pre+"loop while "+cond+" do")
		c.hoist = append(c.hoist, indentStr(c.curIndent+1)+step)
		c.hoist = append(c.hoist, indentStr(c.curIndent+1)+cnt+" += 1")
		c.hoist = append(c.hoist, pre+"$")
		return cnt
	}
	// alloca(n) -> malloc(n): Ahoy has no stack allocation spelling;
	// the heap block simply leaks (sound) instead of dying at frame end.
	if (name == "alloca" || name == "__builtin_alloca") && len(argNodes) == 1 {
		argText := c.emitExprTop(argNodes[0], false)
		return "malloc(" + argText + ")"
	}
	// memcpy to/from a decayed 2D byte field: slot storage is not the
	// packed bytes memcpy copies, so rewrite as a per-byte loop over
	// flat element indices (see classifySlot2D).
	if name == "memcpy" && len(argNodes) == 3 && c.noHoist == 0 {
		if txt, ok := c.emitMemcpySlotRewrite(argNodes); ok {
			return txt
		}
	}
	if name != "" && c.definedFuncs[name] {
		// Only converted (Ahoy-defined) variadic functions truncate:
		// C library variadics (printf & friends) pass through untouched.
		if fsig, ok := c.funcs[name]; ok && fsig.variadic && !fsig.vaArray && len(fsig.params) < len(nonNilNodes(argNodes)) {
			argNodes = argNodes[:len(fsig.params)]
		}
	}
	if name != "" && callee != nil && callee.Kind == "DeclRefExpr" && callee.Referenced != nil {
		kind := callee.Referenced.Kind
		if kind == "" {
			if decl := c.declByID[callee.Referenced.ID]; decl != nil {
				kind = decl.Kind
			}
		}
		if kind == "FunctionDecl" {
			c.calledFuncs[name] = true
		}
	}
	// A DeclRef callee is only a *named function call* when it resolves
	// to a FunctionDecl. Parameters/globals holding function pointers
	// share the DeclRef shape (`func` the stbi_write_func* parameter):
	// those must fall through to the bind-before-calling path below,
	// not emit `func(...)` as if `func` were a function name.
	calleeIsFunc := false
	if name != "" && callee != nil && callee.Kind == "DeclRefExpr" && callee.Referenced != nil {
		kind := callee.Referenced.Kind
		if kind == "" {
			if decl := c.declByID[callee.Referenced.ID]; decl != nil {
				kind = decl.Kind
			}
		}
		calleeIsFunc = kind == "FunctionDecl"
	}
	var csig *funcSig
	if name != "" && calleeIsFunc {
		csig = c.funcs[name]
	}
	// Direct-recursion pair: self-calls emit the cross partner's
	// name (original pass -> helper, helper pass -> original).
	callName := name
	if calleeIsFunc && c.recAlias != "" && name == c.curFunc {
		callName = c.recAlias
	}
	var extraTexts []string
	for i, a := range argNodes {
		if a == nil {
			continue
		}
		// Varargs lowering: extras beyond the named parameters collect
		// into the array[int] the callee's __args parameter expects.
		if csig != nil && csig.vaArray && csig.variadic && i >= len(csig.params) {
			extraText := c.emitExprTop(a, false)
			extraTexts = append(extraTexts, c.wrapNumericCast("int", extraText, a))
			continue
		}
		argText := ""
		if au0 := unwrapCasts(a); au0 != nil && au0.Kind == "DeclRefExpr" && au0.Referenced != nil {
			if src, ok := c.vaSources[au0.Referenced.Name]; ok {
				argText = src
			}
		}
		if argText == "" {
			argText = c.emitExprTop(a, false)
		}
		// Callback-temp calls have no signature to consult: an array
		// argument still decays to its element address for the C
		// callback (drwav's read proc receiving &fourcc[0] bytes).
		if csig == nil && callee != nil && c.isFnValuedExpr(callee) {
			// Struct slot arrays decay packed for C callbacks
			// (materialize + copy-back) at statement position;
			// scalar arrays keep the plain element-address decay.
			// (Value position: the callback result might alias the
			// packed temp, which copy-back frees.)
			if top {
				pk, ok := c.tryPackedStructDecay(a, argText)
				if ok {
					argText = pk
				} else if au := unwrapCasts(a); au != nil && c.isArrayDecayBase(au) && !strings.HasPrefix(argText, "&") && !strings.HasPrefix(argText, "string(") {
					argText = "&" + argText + "[0]"
				}
			} else if au := unwrapCasts(a); au != nil && c.isArrayDecayBase(au) && !strings.HasPrefix(argText, "&") && !strings.HasPrefix(argText, "string(") {
				argText = "&" + argText + "[0]"
			}
		}
		if csig != nil && i < len(csig.params) {
			pt := strings.TrimSpace(csig.params[i])
			// Array-to-pointer decay: C passes `arr` where T* is
			// expected; Ahoy needs the explicit element address.
			// A `string` (char*) parameter decays the same way, but
			// needs the string() wrap: the bare array value would
			// pass the AhoyArray* struct pointer as the buffer.
			if strings.HasSuffix(pt, "*") || pt == "string" || pt == "intptr_t" || pt == "uintptr_t" {
				// Converted callees with intptr_t (decayed array) params
				// expect the slot-array pointer itself, not &arr[0]
				// (chained slot reads on the cast base). C callees keep
				// the &arr[0] packed-address convention.
				// Only decayed-array params ride the shell
				// convention; plain void* intptr_t params (byte
				// cursors) keep genuine address semantics.
				convertedSlotCallee := pt == "intptr_t" && c.definedFuncs[name] && csig != nil && i < len(csig.paramQuals) && isDecayedArrayParamQual(csig.paramQuals[i])
				// Struct slot arrays passed to C callees (qsort,
				// bsearch, memcpy...): &arr[0] addresses AhoyArray
				// slots, not packed C structs — materialize a packed
				// copy and copy back after the call instead.
				packedDone := false
				// strtok sequence handling: a first (non-NULL)
				// call on a slot buffer packs like a designated
				// call and keeps the packed temp alive for
				// NULL-continuation calls in this function; a
				// continuation call syncs slot<->temp around the
				// call and passes a genuine NULL (libc's saved
				// cursor points into the kept-alive temp).
				var seqCont *strtokSeqState
				strtokFirst := false
				if name == "strtok" && i == 0 && c.noHoist == 0 && !c.suppressPacked {
					if c.strtokSeq != nil && isNullLiteralNode(a) && c.recAlias == "" {
						seqCont = c.strtokSeq
					} else if c.recAlias == "" && !isNullLiteralNode(a) {
						_, _, ok0 := c.slotBaseAndOffset(a)
						if ok0 {
							root, idxs, _, ok1 := c.packedDecayShape(a)
							if ok1 && root != nil && len(idxs) <= 1 && len(c.rootArrayDims(root)) <= 1 {
								if canon := c.seqElemCanon(root); canon != "" {
									if _, ok2 := c.seqLaneForCanon(canon, root); ok2 {
										strtokFirst = true
									}
								}
							}
						}
					}
				}
				if seqCont != nil {
					pre := indentStr(c.curIndent)
					slotTemp := seqCont.slotTemp
					if seqCont.tu {
						// Cross-function: bind the TU base global
						// typed at this site (the first call's
						// slot temp is invisible here).
						slotTemp = c.nextTemp()
						c.hoist = append(c.hoist, fmt.Sprintf("%s%s: array[%s] = __c2a_strtok_base", pre, slotTemp, seqCont.elemType))
					}
					idx := c.nextTemp()
					c.hoist = append(c.hoist, fmt.Sprintf("%sloop %s:0 to (%s.length) do", pre, idx, slotTemp))
					c.hoist = append(c.hoist, fmt.Sprintf("%s%s(%s, %s, %s[%s])", indentStr(c.curIndent+1), seqCont.setFn, seqCont.pkBase, idx, slotTemp, idx))
					c.hoist = append(c.hoist, pre+"$")
					idx2 := c.nextTemp()
					c.postHoist = append(c.postHoist, fmt.Sprintf("%sloop %s:0 to (%s.length) do", pre, idx2, slotTemp))
					c.postHoist = append(c.postHoist, fmt.Sprintf("%s%s[%s] = %s(%s(%s, %s))", indentStr(c.curIndent+1), slotTemp, idx2, seqCont.castName, seqCont.atFn, seqCont.pkBase, idx2))
					c.postHoist = append(c.postHoist, pre+"$")
					argText = "null"
					packedDone = true
					if c.retPackCall != nil && unwrapCasts(e) == c.retPackCall {
						c.retPackPtrText = seqCont.pk
						if c.retPackPtrs == nil {
							c.retPackPtrs = map[int]string{}
						}
						c.retPackPtrs[0] = seqCont.pk
					}
					if rec := c.condRecs[unwrapCasts(e)]; rec != nil {
						if rec.ptrs == nil {
							rec.ptrs = map[int]string{}
						}
						rec.ptrs[0] = seqCont.pk
					}
				}
				// Slot-decay pointer vars passed to converted
				// intptr_t callees: hand over the bare array shell
				// (the slot convention), not the &arr[0] address
				// the variable holds.
				if convertedSlotCallee {
					if sb := c.slotDecayBaseNode(a); sb != nil {
						if c.paramMixedConvention(name, i) {
							// Mixed callee: hand over a suffix shell
							// (rows from the decay base offset) so
							// both deref and chained reads resolve.
							var baseNode, idxNode *clangNode
							if sb.Kind == "ArraySubscriptExpr" && len(sb.Inner) == 2 {
								baseNode = sb.Inner[0]
								idxNode = addOffNode(sb.Inner[1], c.slotDecayOffNode(a, sb))
							} else {
								baseNode = sb
								idxNode = c.slotDecayOffNode(a, sb)
							}
							if txt, ok := c.mixedSuffixShell(baseNode, idxNode, csig.paramQuals[i]); ok {
								argText = txt
							} else {
								argText = c.emitExprTop(sb, false)
							}
						} else {
							argText = c.emitExprTop(sb, false)
						}
					} else if au := unwrapCasts(a); au != nil && au.Kind == "UnaryOperator" && au.Opcode == "&" && len(au.Inner) == 1 {
						// `&arr[0]` decays to the whole array shell;
						// `&arr[i]` (i != 0) to the row shell at i.
						// Either way the slot convention hands over a
						// shell value, not the &arr[i] slot address.
						// Exception: an ND parent whose row shape
						// matches a subarray param the callee uses
						// by row convention passes the first row
						// shell even at index 0 (in C, &arr[0] IS
						// the first row pointer).
						if sub := unwrapCasts(au.Inner[0]); sub != nil && sub.Kind == "ArraySubscriptExpr" && len(sub.Inner) == 2 {
							if isZeroIndexNode(sub.Inner[1]) && c.subarrayRowArgMode(name, i, csig.paramQuals[i], sub.Inner[0]) == 1 {
								argText = c.emitExprTop(sub, false)
							} else if isZeroIndexNode(sub.Inner[1]) {
								argText = c.emitExprTop(sub.Inner[0], false)
							} else if c.paramMixedConvention(name, i) {
								// Mixed callee at &arr[i]: suffix shell
								// so chained reads stay relative to row i.
								if txt, ok := c.mixedSuffixShell(unwrapCasts(sub.Inner[0]), sub.Inner[1], csig.paramQuals[i]); ok {
									argText = txt
								} else {
									argText = c.emitExprTop(sub, false)
								}
							} else {
								argText = c.emitExprTop(sub, false)
							}
						}
					} else if au := unwrapCasts(a); au != nil && (au.Kind == "DeclRefExpr" || au.Kind == "MemberExpr" || au.Kind == "ArraySubscriptExpr") && c.subarrayRowArgMode(name, i, csig.paramQuals[i], au) == 1 {
						// Plain whole-array decay (`arr`) to a
						// subarray param used by row convention:
						// C decays to &arr[0], so hand over the
						// first row shell. (Outer-convention
						// callees keep the whole shell above.)
						argText = c.emitExprTop(subscriptNode(au, intLitNode0()), false)
					}
				}
				// Callees whose result aliases the first buffer
				// (memcpy/memmove return dst; bsearch returns an
				// element): packing the first arg in value position
				// would hand the caller a pointer copy-back frees.
				resultAliases := i == 0 && (name == "memcpy" || name == "memmove" || name == "bsearch")
				// Packed layout is expected by every C callee, and by
				// converted callees whose parameter is a typed T*
				// (their bodies access elements through lanes).
				// Converted callees with intptr_t params keep the
				// slot convention.
				packedCallee := !c.definedFuncs[name] || strings.HasSuffix(pt, "*")
				// Designated return/condition calls pack even for
				// string params (strtok/strcmp-family buffers):
				// the slot spelling replaces the packed result, so
				// the packed layout must materialize for the call
				// (and copy-back) to be meaningful. Non-designated
				// calls keep the string(&arr[0]) direct form below.
				designatedPack := (c.retPackCall != nil && unwrapCasts(e) == c.retPackCall) || c.condPackCalls[unwrapCasts(e)]
				strtokSeqPack := strtokFirst && seqCont == nil && !designatedPack
				hoistBeforePack := len(c.hoist)
				postBeforePack := len(c.postHoist)
				if (pt != "string" || designatedPack || strtokSeqPack || strtokFirst) && packedCallee && (top || !resultAliases) && !c.returnPackUnsafe(name, i, csig, e) {
					if pk, ok := c.tryPackedStructDecay(a, argText); ok {
						argText = pk
						packedDone = true
						// TU-level strtok sequence: redirect this
						// pack into the __c2a_strtok_buf global
						// (no free) and publish base/offset
						// globals, so NULL continuations in any
						// function sync against the same buffer.
						// Runs before the recordings below so
						// they capture the global name.
						if strtokFirst {
							origBase := packedTempBaseName(pk)
							for j := len(c.postHoist) - 1; j >= 0; j-- {
								if strings.Contains(c.postHoist[j], "free(i64("+origBase+"))") {
									c.postHoist = append(c.postHoist[:j], c.postHoist[j+1:]...)
									break
								}
							}
							reB := regexp.MustCompile(`\b` + regexp.QuoteMeta(origBase) + `\b`)
							for j := hoistBeforePack; j < len(c.hoist); j++ {
								l := c.hoist[j]
								if idx := strings.Index(l, origBase); idx >= 0 {
									if eq := strings.Index(l[idx:], "= malloc("); eq >= 0 && strings.Contains(l[idx:idx+eq], ":") {
										c.hoist[j] = l[:idx] + "__c2a_strtok_buf = malloc(" + l[idx+eq+len("= malloc("):]
										continue
									}
								}
								c.hoist[j] = reB.ReplaceAllLiteralString(l, "__c2a_strtok_buf")
							}
							for j := postBeforePack; j < len(c.postHoist); j++ {
								c.postHoist[j] = reB.ReplaceAllLiteralString(c.postHoist[j], "__c2a_strtok_buf")
							}
							pk = reB.ReplaceAllLiteralString(pk, "__c2a_strtok_buf")
							argText = pk
							if fb, fo, ok0 := c.slotBaseAndOffset(a); ok0 {
								savedH := c.hoist
								c.hoist = nil
								baseText := c.emitExprTop(fb, false)
								offText := c.emitExprTop(fo, false)
								capL := c.hoist
								c.hoist = savedH
								c.hoist = append(c.hoist, capL...)
								pre := indentStr(c.curIndent)
								c.hoist = append(c.hoist, fmt.Sprintf("%s__c2a_strtok_base = i64(%s)", pre, baseText))
								c.hoist = append(c.hoist, fmt.Sprintf("%s__c2a_strtok_off = %s", pre, offText))
								seq := &strtokSeqState{tu: true, pk: "(__c2a_strtok_buf + __c2a_strtok_off)", pkBase: "__c2a_strtok_buf", firstArg: a, firstBase: fb, firstOff: fo, firstCall: unwrapCasts(e)}
								if root, _, _, ok1 := c.packedDecayShape(a); ok1 && root != nil {
									if canon := c.seqElemCanon(root); canon != "" {
										if atFn, ok2 := c.seqLaneForCanon(canon, root); ok2 {
											seq.atFn = atFn
											seq.setFn = ptrSetFn(atFn)
											seq.castName = canon
											switch seq.castName {
											case "intptr_t", "uintptr_t", "size_t", "ssize_t", "ptrdiff_t":
												seq.castName = "i64"
											}
										}
									}
									mapped := c.ahoyType(root.qualType())
									if decayedParamBaseNode(root) {
										mapped = decayedArrayElemType(root.qualType())
									}
									seq.elemType = innermostArrayElem(mapped)
								}
								seq.fakeQual = c.decayedPtrQualFor(fb)
								if seq.atFn != "" && seq.elemType != "" && seq.fakeQual != "" {
									c.strtokSeq = seq
								} else {
									c.strtokSeq = nil
								}
							}
						}
						if c.packedArgByCall == nil {
							c.packedArgByCall = map[*clangNode]map[int]string{}
						}
						if c.packedArgByCall[unwrapCasts(e)] == nil {
							c.packedArgByCall[unwrapCasts(e)] = map[int]string{}
						}
						c.packedArgByCall[unwrapCasts(e)][i] = pk
						// Record the packed arg text for the
						// designated return-position call so a
						// mixed-delta callee's result offset can
						// be recovered by pointer difference.
						if c.retPackCall != nil && unwrapCasts(e) == c.retPackCall {
							if info := c.returnOffsetInfoFor(name); info != nil && info.paramIdx == i {
								c.retPackPtrText = pk
							}
							if idx, _, _, ok := libArg0ReturnInfo(name); ok && idx == i {
								c.retPackPtrText = pk
							}
							if mi, okM := c.returnMemberAliasInfoFor(name); okM && mi.mixed && mi.paramIdx == i {
								// Delta reference is the leaf array
								// base inside the packed copy (the
								// result points into the shared leaf
								// storage, not the struct temp).
								c.retPackPtrText = c.memberLeafBaseText(pk, pt, &mi)
							}
							if c.retPackPtrs == nil {
								c.retPackPtrs = map[int]string{}
							}
							c.retPackPtrs[i] = pk
						}
						if c.condPackCalls[unwrapCasts(e)] {
							if rec := c.condRecs[unwrapCasts(e)]; rec != nil {
								if rec.ptrs == nil {
									rec.ptrs = map[int]string{}
								}
								recPk := pk
								if mi, okM := c.returnMemberAliasInfoFor(name); okM && mi.mixed && mi.paramIdx == i {
									recPk = c.memberLeafBaseText(pk, pt, &mi)
								}
								rec.ptrs[i] = recPk
							}
						}
						// strtok first call: keep the packed temp
						// alive as the sequence buffer (strip its
						// free) and stash base/offset for
						// continuation sync and caller tracking.
						// Declined (normal free stands) when the
						// typed slot temp is not bound at function
						// top level, where later sites cannot see it.
						if strtokSeqPack && c.strtokSeq == nil {
							slotTemp := ""
							for _, l := range c.hoist[hoistBeforePack:] {
								if !strings.HasPrefix(l, indentStr(1)) || strings.HasPrefix(l, indentStr(2)) {
									continue
								}
								t := strings.TrimSpace(l)
								if ci := strings.Index(t, ": array["); ci > 0 {
									slotTemp = strings.TrimSpace(t[:ci])
									break
								}
							}
							if slotTemp != "" {
								if fb, fo, ok0 := c.slotBaseAndOffset(a); ok0 {
									seq := &strtokSeqState{pk: pk, pkBase: packedTempBaseName(pk), slotTemp: slotTemp, firstArg: a, firstBase: fb, firstOff: fo, firstCall: unwrapCasts(e)}
									if root, _, _, ok1 := c.packedDecayShape(a); ok1 && root != nil {
										if canon := c.seqElemCanon(root); canon != "" {
											if atFn, ok2 := c.seqLaneForCanon(canon, root); ok2 {
												seq.atFn = atFn
												seq.setFn = ptrSetFn(atFn)
												seq.castName = canon
												switch seq.castName {
												case "intptr_t", "uintptr_t", "size_t", "ssize_t", "ptrdiff_t":
													seq.castName = "i64"
												}
											}
										}
									}
									if seq.atFn != "" {
										c.strtokSeq = seq
										for j := len(c.postHoist) - 1; j >= 0; j-- {
											if strings.Contains(c.postHoist[j], "free(i64("+seq.pkBase+"))") {
												c.postHoist = append(c.postHoist[:j], c.postHoist[j+1:]...)
												break
											}
										}
									}
								}
							}
						}
					}
				}
				if au := unwrapCasts(a); au != nil && c.isArrayDecayBase(au) && !strings.HasPrefix(argText, "&") && !convertedSlotCallee && !packedDone {
					// Row decay of a decayed 2D array parameter
					// (`HTDC[i]` where HTDC is intptr_t): the generic
					// `&HTDC_c[i][0]` misgenerates (slot addressing on
					// an int). Spell the row address as byte-stride
					// arithmetic instead.
					rowDecayed := false
					if au.Kind == "ArraySubscriptExpr" && len(au.Inner) == 2 {
						if rowBytes, _, ok := c.decayedRowBytes(au); ok {
							baseText := c.emitExprTop(au.Inner[0], false)
							idxText := c.emitExprTop(au.Inner[1], false)
							argText = "(" + baseText + " + (" + idxText + " * " + rowBytes + "))"
							rowDecayed = true
						}
					}
					if !rowDecayed {
						argText = "&" + argText + "[0]"
					}
					if pt == "string" && !rowDecayed {
						argText = "string(" + argText + ")"
					}
				}
			}
			// Packed string tables (and other string values) passed
			// to a T* parameter: the checker rejects string->T*
			// directly; a typed temp bridges it. (intptr_t params
			// accept strings directly — and bridging those would
			// hide the argument from free-tracking analysis.)
			if strings.HasSuffix(pt, "*") || pt == "intptr_t" {
				if au := unwrapCasts(a); au != nil && (c.isStringTypedDeclRef(au) || strings.HasPrefix(argText, "string(") || au.Kind == "StringLiteral") && c.noHoist == 0 {
					if pt == "intptr_t" && c.definedFuncs[name] {
						// Converted-defined void* params are intptr_t; the
						// checker rejects string->intptr_t there (drwav's
						// pData). Bridge via a u8* temp + i64 cast.
						tmp := c.nextTemp()
						c.hoist = append(c.hoist, fmt.Sprintf("%s%s: u8 * = %s", indentStr(c.curIndent), tmp, argText))
						argText = "i64(" + tmp + ")"
					} else if strings.HasSuffix(pt, "*") {
						tmp := c.nextTemp()
						c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s", indentStr(c.curIndent), tmp, pt, argText))
						argText = tmp
					}
				}
			}
			if argText == "0" {
				if strings.HasSuffix(pt, "*") {
					argText = "null"
				} else if pt == "string" {
					argText = `""`
				} else if strings.HasPrefix(pt, "fn|") || strings.HasPrefix(c.typedefs[pt], "fn|") {
					// Null callback argument: Ahoy null lowers to the
					// zero AhoyFn at fn-typed slots.
					argText = "null"
				}
			}
			argText = c.wrapNumericCast(pt, argText, a)
		}
		// &function passed to a C callee (qsort's comparator when no
		// stdlib import carries its signature): the bare name decays
		// to the C function pointer; `&name` would become an AhoyFn
		// thunk value, which C callees cannot accept.
		if name != "" && !c.definedFuncs[name] && strings.HasPrefix(argText, "&") {
			// &fn arrives as a FunctionToPointerDecay cast (or unary &)
			// around the DeclRef; either way the bare name decays.
			if au := unwrapCasts(a); au != nil && au.Kind == "DeclRefExpr" && au.Referenced != nil && au.Referenced.Kind == "FunctionDecl" {
				argText = strings.TrimPrefix(argText, "&")
			}
		}
		args = append(args, argText)
	}
	if csig != nil && csig.vaArray && csig.variadic {
		args = append(args, "["+strings.Join(extraTexts, ", ")+"]")
	}
	if name != "" && calleeIsFunc {
		result := c.funcEmitName(callName) + "(" + strings.Join(args, ", ") + ")"
		if rec := c.condRecs[unwrapCasts(e)]; rec != nil {
			rec.retText = result
		}
		return result
	}
	if callee != nil {
		if c.isFnValuedExpr(e.Inner[0]) {
			// Callback fields must be bound to a name before calling
			// (checker-enforced Ahoy idiom). The temp type comes
			// from the ORIGINAL callee expression so casts to a
			// function type (`((intfn)p)(x)`) bind at the cast type,
			// not the unwrapped operand's intptr_t.
			calleeText := c.emitExprTop(callee, false)
			tmp := c.nextTemp()
			typ := c.ahoyType(e.Inner[0].qualType())
			if typ == "" || strings.Contains(typ, "(") {
				typ = c.ahoyType(callee.qualType())
			}
			c.hoist = append(c.hoist, indentStr(c.curIndent)+tmp+": "+typ+" = "+calleeText)
			return tmp + "(" + strings.Join(args, ", ") + ")"
		}
		return c.emitExprTop(callee, false) + "(" + strings.Join(args, ", ") + ")"
	}
	return "0"
}

var binaryOpMap = map[string]string{
	"&&": "and", "||": "or", "^": "~", "==": "is", "!=": "is not",
}

// isFnValuedExpr reports whether an expression's C type is a function
// pointer (mapped to an Ahoy fn type, an AhoyFn struct in C). Bare
// truthiness on such values (`if (s->io.read)`) must be spelled
// `is not null` — a struct cannot be a C condition.
func (c *fullConverter) isFnValuedExpr(n *clangNode) bool {
	if n == nil {
		return false
	}
	// Casts TO a function type (`((intfn)p)(x)`): unwrapCasts would
	// hide the cast behind the operand's intptr_t type, and the
	// bare passthrough text is not callable — the cast target is
	// what makes it fn-valued.
	if mapped0 := mapCTypeToAhoy(n.qualType()); strings.HasPrefix(mapped0, "fn|") {
		return true
	} else if base, ok := c.typedefs[strings.TrimSpace(strings.TrimSuffix(mapped0, "*"))]; ok && strings.HasPrefix(base, "fn|") {
		return true
	}
	u := unwrapCasts(n)
	if u == nil {
		return false
	}
	mapped := mapCTypeToAhoy(u.qualType())
	if strings.HasPrefix(mapped, "fn|") {
		return true
	}
	// Named function-pointer typedefs (`resample_row_func`): the field
	// type is the typedef name, but calls through it still need the
	// bind-to-a-name-before-calling treatment. Pointer-to-typedef
	// spellings (`stbi_write_func *`) strip to the alias first.
	if base, ok := c.typedefs[strings.TrimSpace(strings.TrimSuffix(mapped, "*"))]; ok && strings.HasPrefix(base, "fn|") {
		return true
	}
	return false
}

// punnedPtrElemSize reports how to spell C pointer arithmetic whose
// pointer side is carried in Ahoy as an integer or a differently-scaled
// pointer, so the integer operand must be rescaled: `(int*)p - 2` steps
// 8 bytes in C, but Ahoy intptr_t arithmetic steps 1 byte, u8*
// arithmetic 1, u8** arithmetic 8. Returns (ratio, viaI64): multiply
// the integer operand by ratio; when the emitted unit does not divide
// the C pointee size, the pointer side must first route through i64()
// (ratio is then the full C pointee size). The sbraw header arithmetic
// in stb_image_write (`((int *)sbraw(a)) - 2`-style offsets) corrupts
// the heap header without this — data slots overlap the count word.
func (c *fullConverter) punnedPtrElemSize(n *clangNode, text string) (int, bool, bool) {
	if n == nil {
		return 0, false, false
	}
	qt := c.canonType(mapCTypeToAhoy(n.qualType()))
	if !strings.HasSuffix(qt, "*") {
		return 0, false, false
	}
	sz, ok := scalarSizeOfMapped(c.canonScalar(strings.TrimSpace(strings.TrimSuffix(qt, "*"))))
	if !ok || sz <= 1 {
		return 0, false, false
	}
	if strings.HasPrefix(strings.TrimSpace(text), "i64(") {
		return sz, false, true
	}
	u := unwrapCasts(n)
	if u == nil {
		return 0, false, false
	}
	et := c.canonType(c.lhsMappedType(u))
	if et == "intptr_t" || et == "uintptr_t" || et == "i64" || et == "u64" {
		return sz, false, true
	}
	if strings.HasSuffix(et, "*") {
		unit, ok := ptrUnitSize(et, c)
		if !ok || unit == sz {
			return 0, false, false
		}
		if sz%unit == 0 {
			return sz / unit, false, true
		}
		return sz, true, true
	}
	return 0, false, false
}

// ptrUnitSize is the C arithmetic unit (bytes per step) of an emitted
// pointer type spelling: pointee size for T*, 8 for T** and deeper.
func ptrUnitSize(et string, c *fullConverter) (int, bool) {
	stars := 0
	for strings.HasSuffix(et, "*") {
		stars++
		et = strings.TrimSpace(strings.TrimSuffix(et, "*"))
	}
	if stars >= 2 {
		return 8, true
	}
	if stars == 1 {
		return scalarSizeOfMapped(c.canonScalar(et))
	}
	return 0, false
}

// assignValueText derives the post-store value text of an assignment
// used as a condition/value (`while ((p = next()))`, `return (x = 1)`):
// the lvalue text, read after the store lines emitAssignment already
// hoisted. Rendering the LHS may hoist its own side-effect lines;
// those are discarded (the store emitted them once).
func (c *fullConverter) assignValueText(cond *clangNode) string {
	u := unwrapCasts(cond)
	if u == nil || len(u.Inner) != 2 {
		return ""
	}
	if !(u.Kind == "CompoundAssignOperator" || (u.Kind == "BinaryOperator" && u.Opcode == "=")) {
		return ""
	}
	saved := c.hoist
	savedPost := c.postHoist
	c.hoist = nil
	c.postHoist = nil
	text := c.emitLHS(u.Inner[0])
	c.hoist = saved
	c.postHoist = savedPost
	return text
}

func (c *fullConverter) emitBinary(e *clangNode, top bool) string {
	if len(e.Inner) != 2 {
		return "0"
	}
	if e.Opcode == "=" {
		// At statement position the value text is discarded — and
		// emitting the LHS to compute it hoists side effects that
		// emitAssignment then repeats (`a[sbn(a)++] = v` incremented
		// twice: heap corruption in stb's sbpush). Skip it entirely;
		// condition sites that need the post-store value derive it via
		// assignValueText.
		var lhsText string
		if !top {
			lhsText = c.emitExprTop(e.Inner[0], false)
		}
		lines, ok := c.emitAssignment(e, c.curIndent)
		if ok {
			c.hoist = lines
		}
		return lhsText
	}
	if e.Opcode == "," {
		leftText := c.emitExprTop(e.Inner[0], true)
		if leftText != "" {
			c.hoist = append(c.hoist, indentStr(c.curIndent)+leftText)
		}
		return c.emitExprTop(e.Inner[1], top)
	}
	op, ok := binaryOpMap[e.Opcode]
	if !ok {
		op = e.Opcode
	}
	lhs := c.emitExprTop(e.Inner[0], false)
	rhs := c.emitExprTop(e.Inner[1], false)
	// char* (string-typed) pointer comparisons/differences: Ahoy
	// string relational ops are lexicographic (strcmp), C's are
	// address compares. Route through u8* temps.
	isCharPtrOperand := func(n *clangNode) bool {
		u := unwrapCasts(n)
		if u == nil {
			return false
		}
		if c.isStringTypedDeclRef(u) {
			return true
		}
		return mapCTypeToAhoy(u.qualType()) == "string" && isCharPointerType(u.qualType())
	}
	if op == "-" && isCharPtrOperand(e.Inner[0]) && isCharPtrOperand(e.Inner[1]) && c.noHoist == 0 {
		lt := c.charPtrTemp(lhs)
		rt := c.charPtrTemp(rhs)
		return "(" + lt + " - " + rt + ")"
	}
	switch op {
	case "<", "<=", ">", ">=", "is", "is not":
		if c.noHoist == 0 && (isCharPtrOperand(e.Inner[0]) || isCharPtrOperand(e.Inner[1])) {
			if isCharPtrOperand(e.Inner[0]) {
				lhs = c.charPtrTemp(lhs)
			}
			if isCharPtrOperand(e.Inner[1]) {
				rhs = c.charPtrTemp(rhs)
			}
			return "(" + lhs + " " + op + " " + rhs + ")"
		}
	}
	if op == "+" || op == "-" {
		// `(char *)p + n` reached us as `string(p) + n`: in Ahoy that
		// is string concatenation (fread then writes into a fresh
		// temp — heap corruption), and `string((p + n))` miscompiles
		// (cast-call of a non-var formats via sprintf). Do the
		// arithmetic on a hoisted u8* temp and return the temp:
		// `string((p))` cast forms unwrap to their pointer operand.
		arithOnTemp := func(ptrText, otherText string) string {
			tmp := c.charPtrTemp(ptrText)
			c.hoist = append(c.hoist, fmt.Sprintf("%s%s %s= %s", indentStr(c.curIndent), tmp, op, otherText))
			return tmp
		}
		if strings.HasPrefix(lhs, "string(") && strings.HasSuffix(lhs, ")") && c.noHoist == 0 {
			inner := lhs[len("string(") : len(lhs)-1]
			return arithOnTemp(inner, rhs)
		}
		if op == "+" && strings.HasPrefix(rhs, "string(") && strings.HasSuffix(rhs, ")") && c.noHoist == 0 {
			inner := rhs[len("string(") : len(rhs)-1]
			return arithOnTemp(inner, lhs)
		}
		if isCharPtrOperand(e.Inner[0]) && c.noHoist == 0 {
			return arithOnTemp(lhs, rhs)
		}
		if op == "+" {
			if isCharPtrOperand(e.Inner[1]) && c.noHoist == 0 {
				return arithOnTemp(rhs, lhs)
			}
		}
		// Pointer arithmetic on a decayed fixed array (`arr + n`):
		// the array value is an AhoyArray*, so arithmetic on it
		// steps by sizeof(AhoyArray). Decay to &arr[0] first.
		// Char-element arrays are byte buffers (fread targets,
		// img_buffer cursors): their arithmetic is byte-wise in C,
		// so route through i64 — &arr[0] is an intptr_t* slot
		// address whose C arithmetic would step 8 bytes per unit.
		lu := unwrapCasts(e.Inner[0])
		// Cast-wrapped operands are synthetic (e.g. the i64() casts
		// inside a slot-decay offset node): slot-decay substitution
		// must not re-fire on them or it regresses infinitely.
		castWrapped := e.Inner[0] != nil && (e.Inner[0].Kind == "CStyleCastExpr" ||
			strings.HasPrefix(e.Inner[0].Kind, "CXX") && strings.HasSuffix(e.Inner[0].Kind, "CastExpr"))
		if lu != nil && !castWrapped {
			if sb := c.slotDecayBaseNode(e.Inner[0]); sb != nil {
				if op == "+" || op == "-" {
					// `d + i` through an advanced slot-decay
					// cursor: element address &arr[off+i]
					// (off is d's runtime offset from &arr[0]).
					off := c.slotDecayOffNode(e.Inner[0], sb)
					var idxNode *clangNode
					if op == "+" {
						idxNode = addOffNode(off, e.Inner[1])
					} else {
						idxNode = subOffNode(off, e.Inner[1])
					}
					return "(&" + c.emitExprTop(subscriptNode(sb, idxNode), false) + ")"
				}
				// `d + i` through a slot-decay pointer: treat as
				// the array base (existing decay handling below
				// yields &arr[i] for struct elements).
				lu = sb
				lhs = c.emitExprTop(sb, false)
			}
		}
		if lu != nil && c.isArrayDecayBase(lu) {
			leaf := c.canonScalar(innermostArrayElem(mapCTypeToAhoy(lu.qualType())))
			if leaf == "u8" || leaf == "i8" || leaf == "char" {
				lhs = "i64(&" + lhs + "[0])"
			} else if op == "+" && c.structs[leaf] != nil {
				// Struct-element arrays are boxed separately:
				// &arr[0] + i would step by sizeof(elem) into
				// unrelated heap. &arr[i] yields slot i's box.
				return "(&" + lhs + "[" + rhs + "])"
			} else {
				lhs = "&" + lhs + "[0]"
			}
		}
		// Punned pointer arithmetic (see punnedPtrElemSize): rescale the
		// integer operand to the C pointee size, routing the pointer
		// side through i64() when the emitted unit does not divide it.
		if ratio, viaI64, ok := c.punnedPtrElemSize(e.Inner[0], lhs); ok {
			if it := mapCTypeToAhoy(e.Inner[1].qualType()); !strings.HasSuffix(strings.TrimSpace(it), "*") {
				if viaI64 {
					lhs = "i64(" + lhs + ")"
				}
				rhs = "(" + rhs + " * " + strconv.Itoa(ratio) + ")"
			}
		} else if op == "+" {
			if ratio, viaI64, ok := c.punnedPtrElemSize(e.Inner[1], rhs); ok {
				if it := mapCTypeToAhoy(e.Inner[0].qualType()); !strings.HasSuffix(strings.TrimSpace(it), "*") {
					if viaI64 {
						rhs = "i64(" + rhs + ")"
					}
					lhs = "(" + lhs + " * " + strconv.Itoa(ratio) + ")"
				}
			}
		}
	}
	if op == "and" || op == "or" {
		if c.isFnValuedExpr(e.Inner[0]) {
			lhs = "(" + lhs + " is not null)"
		}
		if c.isFnValuedExpr(e.Inner[1]) {
			rhs = "(" + rhs + " is not null)"
		}
	}
	// Integer width: a bare literal beside a 32/64-bit typed operand
	// promotes to 64-bit (Ahoy int) in generated C and loses the C
	// wrap — `u32n * 2654435721` then never wraps (sdefl's hash32
	// returned 31-bit garbage instead of a 15-bit bucket index).
	// Wrap digit-only literal text to the other operand's width.
	switch op {
	case "*", "+", "-", "&", "|", "~", "<<", ">>":
		isDigits := func(s string) bool {
			if s == "" {
				return false
			}
			for _, r := range s {
				if r < '0' || r > '9' {
					return false
				}
			}
			return true
		}
		isIntLit := func(n *clangNode) bool {
			u := unwrapCasts(n)
			return u != nil && u.Kind == "IntegerLiteral"
		}
		isWide := func(s string) bool {
			switch s {
			case "u32", "i32", "u64", "i64":
				return true
			}
			return false
		}
		canonOf := func(n *clangNode) string {
			return c.canonType(mapCTypeToAhoy(n.qualType()))
		}
		if isIntLit(e.Inner[0]) && isDigits(lhs) && isWide(canonOf(e.Inner[1])) {
			lhs = canonOf(e.Inner[1]) + "(" + lhs + ")"
		} else if isIntLit(e.Inner[1]) && isDigits(rhs) && isWide(canonOf(e.Inner[0])) {
			rhs = canonOf(e.Inner[0]) + "(" + rhs + ")"
		}
	}
	return "(" + lhs + " " + op + " " + rhs + ")"
}

// charPtrTemp hoists a u8* temp holding a char* (string-typed) value
// so pointer arithmetic on it is byte-wise (string + int would
// concatenate; i64(string) would parse).
func (c *fullConverter) charPtrTemp(text string) string {
	tmp := c.nextTemp()
	c.hoist = append(c.hoist, fmt.Sprintf("%s%s: u8 * = %s", indentStr(c.curIndent), tmp, text))
	return tmp
}

func (c *fullConverter) emitUnary(e *clangNode, top bool) string {
	if len(e.Inner) == 0 {
		return "0"
	}
	inner := e.Inner[0]
	switch e.Opcode {
	case "!":
		if c.isFnValuedExpr(inner) {
			return "(" + c.emitExprTop(inner, false) + " is null)"
		}
		return "not (" + c.emitExprTop(inner, false) + ")"
	case "~":
		return "!(" + c.emitExprTop(inner, false) + ")"
	case "-":
		return "(-" + c.emitExprTop(inner, false) + ")"
	case "+":
		return c.emitExprTop(inner, false)
	case "*":
		// Slot-decay derefs: *d == arr[off], *(d + i) == arr[off+i]
		// with off the cursor's runtime offset from the array base.
		if b := c.slotDecayBaseNode(inner); b != nil {
			return c.emitExprTop(subscriptNode(b, c.slotDecayOffNode(inner, b)), false)
		}
		if iu := unwrapCasts(inner); iu != nil && iu.Kind == "BinaryOperator" && (iu.Opcode == "+" || iu.Opcode == "-") && len(iu.Inner) == 2 {
			if b := c.slotDecayBaseNode(iu.Inner[0]); b != nil {
				idx := iu.Inner[1]
				if iu.Opcode == "-" {
					idx = subOffNode(c.slotDecayOffNode(iu.Inner[0], b), idx)
					return c.emitExprTop(subscriptNode(b, idx), false)
				}
				return c.emitExprTop(subscriptNode(b, addOffNode(c.slotDecayOffNode(iu.Inner[0], b), idx)), false)
			}
			if iu.Opcode == "+" {
				if b := c.slotDecayBaseNode(iu.Inner[1]); b != nil {
					return c.emitExprTop(subscriptNode(b, addOffNode(c.slotDecayOffNode(iu.Inner[1], b), iu.Inner[0])), false)
				}
			}
		}
		// *param on a decayed-array param is the pointed-to array
		// itself: its value is the param's shell (a bare ^param
		// would load the shell header bytes).
		if iu := unwrapCasts(inner); iu != nil && decayedParamBaseNode(iu) {
			if iu.Referenced != nil && c.curFuncParamMixed(iu.Referenced.ID) {
				// Mixed callee normalized to the outer shell:
				// *param is row 0, typed as *param.
				rowNode := subscriptNode(iu, intLitNode0())
				rowNode.Type = e.Type
				return c.emitExprTop(rowNode, false)
			}
			return c.emitExprTop(inner, false)
		}
		// *(param[i]): deref of a row decay is the row's first
		// element (param[i][0], temp-bound by the chained read).
		if iu := unwrapCasts(inner); iu != nil && iu.Kind == "ArraySubscriptExpr" && len(iu.Inner) == 2 && strings.HasPrefix(mapCTypeToAhoy(iu.qualType()), "array[") {
			if bu := unwrapCasts(iu.Inner[0]); bu != nil && decayedParamBaseNode(bu) {
				return c.emitExprTop(subscriptNode(iu, intLitNode0()), false)
			}
		}
		// *(T*)p through an explicit cast: lane read. Bare ^p on an
		// intptr_t-carried pointer loads 8 bytes (garbage radius in
		// par_shapes__torus's *(float*)userdata).
		if fn, isPtr := c.ptrAccessFns(inner); isPtr {
			if iu := unwrapCasts(inner); iu != nil && iu != inner {
				return fmt.Sprintf("%s(%s, 0)", fn, c.emitExprTop(inner, false))
			}
		}
		return "^" + c.emitExprTop(inner, false)
	case "&":
		// Address of an element of a raw pointer: the subscript
		// itself lowers to a ptr_*_at(p, i) *value* read, and
		// `&ptr_u8_at(p, i)` is not an lvalue in C ("lvalue required
		// as unary & operand"). The address is base + index.
		if u := unwrapCasts(inner); u != nil && u.Kind == "ArraySubscriptExpr" && len(u.Inner) == 2 {
			base := u.Inner[0]
			// &packedTable[0]: the string value itself is the decay.
			if bu := unwrapCasts(base); bu != nil && c.isStringTypedDeclRef(bu) {
				if iu := unwrapCasts(u.Inner[1]); iu != nil && iu.Kind == "IntegerLiteral" && iu.stringValue() == "0" {
					return c.emitExprTop(base, false)
				}
			}
			// &packedLocal[i]: the local is a packed pointer var.
			if bu := unwrapCasts(base); bu != nil && bu.Kind == "DeclRefExpr" && bu.Referenced != nil && c.packedLocals[bu.Referenced.ID] {
				baseText := c.emitExprTop(base, false)
				idxText := c.emitExprTop(u.Inner[1], false)
				return "(" + baseText + " + " + idxText + ")"
			}
			// &decayedParam[i][j]: byte-stride intptr_t arithmetic (the
			// intptr_t slot has no element type for Ahoy to scale by).
			if bu := unwrapCasts(base); bu != nil && bu.Kind == "ArraySubscriptExpr" && len(bu.Inner) == 2 {
				if rowBytes, elemBytes, ok := c.decayedRowBytes(bu); ok {
					baseText := c.emitExprTop(bu.Inner[0], false)
					iText := c.emitExprTop(bu.Inner[1], false)
					jText := c.emitExprTop(u.Inner[1], false)
					return "(" + baseText + " + ((" + iText + " * " + rowBytes + ") + (" + jText + " * " + elemBytes + ")))"
				}
			}
			if _, isPtr := c.ptrAccessFns(base); isPtr {
				baseText := c.emitExprTop(base, false)
				idxText := c.emitExprTop(u.Inner[1], false)
				return "(" + baseText + " + " + idxText + ")"
			}
			// char* base (or a DeclRef char-array local, which the
			// converter emits as a string): `s + i` would be string
			// concat in Ahoy, so go through intptr_t (pointer<->
			// intptr_t assignment is checker-legal). Struct-field
			// char arrays keep plain `&field[i]` slot addressing.
			qt := strings.TrimSpace(base.qualType())
			for strings.HasPrefix(qt, "const ") {
				qt = strings.TrimSpace(strings.TrimPrefix(qt, "const "))
			}
			isCharPtr := strings.HasSuffix(strings.ReplaceAll(qt, " *", "*"), "*")
			if isCharPointerType(base.qualType()) && (isCharPtr || isDeclRefBase(base)) {
				baseText := c.emitExprTop(base, false)
				idxText := c.emitExprTop(u.Inner[1], false)
				return "(intptr_t(" + baseText + ") + " + idxText + ")"
			}
		}
		// &arrayField decays to the first element in C; `&s.buffer`
		// alone would take the address of the AhoyArray* field slot
		// (the callback then writes shell bytes — length/capacity —
		// to the file instead of the buffer contents). Spell the
		// element address: &field[0].
		if iu := unwrapCasts(inner); iu != nil && iu.Kind == "MemberExpr" &&
			strings.HasPrefix(mapCTypeToAhoy(iu.qualType()), "array[") {
			return "&" + c.emitExprTop(inner, false) + "[0]"
		}
		return "&" + c.emitExprTop(inner, false)
	case "++", "--":
		return c.emitIncDec(e, inner)
	}
	c.skip("expr", "UnaryOperator:"+e.Opcode, e, "unsupported unary operator")
	return c.emitExprTop(inner, false)
}

func (c *fullConverter) emitIncDec(e *clangNode, inner *clangNode) string {
	u := unwrapCasts(inner)
	delta := "+= 1"
	sign := "+"
	if e.Opcode == "--" {
		delta = "-= 1"
		sign = "-"
	}
	pre := indentStr(c.curIndent)
	// Unsigned bitfield ++/--: mask the result to the field width.
	if u != nil && u.Kind == "MemberExpr" && len(c.bitfieldWidths) > 0 {
		if width, ok := c.bitfieldWidths[fieldKey(u)]; ok && width > 0 && width < 64 {
			mask := strconv.FormatUint((uint64(1)<<uint(width))-1, 10)
			text := c.emitExprTop(inner, false)
			if e.IsPostfix {
				tmp := c.nextTemp()
				typ := mapCTypeToAhoy(u.qualType())
				if typ == "" || strings.Contains(typ, "(") {
					typ = "int"
				}
				c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s", pre, tmp, typ, text))
				c.hoist = append(c.hoist, fmt.Sprintf("%s%s = ((%s %s 1) & %s)", pre, text, text, sign, mask))
				return tmp
			}
			c.hoist = append(c.hoist, fmt.Sprintf("%s%s = ((%s %s 1) & %s)", pre, text, text, sign, mask))
			return text
		}
	}
	// Deref ++/-- (`(*p)++`, `++*p`): lane read-modify-write.
	// Pointer pointees (`(*data)++` cursor idiom) ride the i64 lane
	// for the write-back and `^base` for the typed read.
	if u != nil && u.Kind == "UnaryOperator" && u.Opcode == "*" && len(u.Inner) > 0 {
		base := u.Inner[0]
		lane, lok := c.ptrAccessFns(base)
		if !lok {
			lane, lok = c.scalarPunLane(mapCTypeToAhoy(u.qualType()))
		}
		pointeeType := mapCTypeToAhoy(u.qualType())
		isPtrPointee := strings.HasSuffix(strings.TrimSpace(pointeeType), "*") || pointeeType == "intptr_t" || pointeeType == "uintptr_t"
		if !lok && isPtrPointee {
			lane, lok = "ptr_i64_at", true
		}
		if lok {
			baseText := c.emitExprTop(base, false)
			readText := fmt.Sprintf("%s(%s, 0)", lane, baseText)
			if isPtrPointee {
				readText = "^" + baseText
			}
			setText := fmt.Sprintf("%s(%s, 0, %s)", ptrSetFn(lane), baseText, c.wrapNumericCast(laneParamType(lane), "("+readText+" "+sign+" 1)", inner))
			if e.IsPostfix {
				tmp := c.nextTemp()
				typ := mapCTypeToAhoy(u.qualType())
				if typ == "" || strings.Contains(typ, "(") {
					typ = "int"
				}
				c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s", pre, tmp, typ, readText))
				c.hoist = append(c.hoist, pre+setText)
				return tmp
			}
			c.hoist = append(c.hoist, pre+setText)
			return readText
		}
	}
	// Punning-union leaf ++/--: lane read-modify-write over the scalar.
	if u != nil && u.Kind == "MemberExpr" && len(nonNilNodes(u.Inner)) > 0 && len(c.punningUnions) > 0 {
		if baseNode := unwrapCasts(u.Inner[0]); baseNode != nil && baseNode.Kind == "MemberExpr" && len(nonNilNodes(baseNode.Inner)) > 0 {
			if ubase := unwrapCasts(baseNode.Inner[0]); ubase != nil {
				if info, ok := c.punningUnions[qualTypeBaseName(ubase.qualType())]; ok {
					if off, isLeaf := info.leaves[baseNode.Name+"."+u.Name]; isLeaf {
						addrText := "&" + c.emitExprTop(ubase, false) + "." + info.scalarField
						offText := strconv.Itoa(off)
						readText := fmt.Sprintf("ptr_u8_at(%s, %s)", addrText, offText)
						if e.IsPostfix {
							tmp := c.nextTemp()
							c.hoist = append(c.hoist, fmt.Sprintf("%s%s: int = %s", pre, tmp, readText))
							c.hoist = append(c.hoist, fmt.Sprintf("%sptr_set_u8(%s, %s, int((%s %s 1)))", pre, addrText, offText, readText, sign))
							return tmp
						}
						c.hoist = append(c.hoist, fmt.Sprintf("%sptr_set_u8(%s, %s, int((%s %s 1)))", pre, addrText, offText, readText, sign))
						return readText
					}
				}
			}
		}
	}
	// Scalar-punning union ++/--: lane read-modify-write bitcast.
	if u != nil && u.Kind == "MemberExpr" && len(nonNilNodes(u.Inner)) > 0 && len(c.scalarPunUnions) > 0 {
		if baseNode := unwrapCasts(u.Inner[0]); baseNode != nil {
			if info, ok := c.scalarPunInfoForBase(baseNode); ok && u.Name != info.storageField {
				if ft, isField := info.fields[u.Name]; isField {
					if lane, lok := c.scalarPunLane(ft); lok {
						addrText := "&" + c.emitExprTop(baseNode, false) + "." + info.storageField
						readText := fmt.Sprintf("%s(%s, 0)", lane, addrText)
						setText := fmt.Sprintf("%s(%s, 0, %s)", ptrSetFn(lane), addrText, c.wrapNumericCast(c.canonScalar(ft), "("+readText+" "+sign+" 1)", inner))
						if e.IsPostfix {
							tmp := c.nextTemp()
							typ := ft
							if typ == "" || strings.Contains(typ, "(") {
								typ = "int"
							}
							c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s", pre, tmp, typ, readText))
							c.hoist = append(c.hoist, pre+setText)
							return tmp
						}
						c.hoist = append(c.hoist, pre+setText)
						return readText
					}
				}
			}
		}
	}
	// Plain lvalue text (variable, member, plain subscript): capture
	// for postfix, compound-assign for the side effect.
	plainText := ""
	plainType := ""
	switch {
	case u != nil && u.Kind == "DeclRefExpr" && u.Referenced != nil:
		plainText = c.declRefAhoyName(u.Referenced.ID, u.Referenced.Name)
		plainType = mapCTypeToAhoy(u.qualType())
	case u != nil && (u.Kind == "MemberExpr" || u.Kind == "ArraySubscriptExpr"):
		// Pointer-base subscripts lower to ptr_*_at reads (not
		// assignable) — handled by the lane branch below. Packed
		// locals behave the same (their [] text would bounds-check
		// against a malloc'd pointer in codegen).
		if u.Kind == "ArraySubscriptExpr" && len(u.Inner) == 2 {
			if _, isPtr := c.ptrAccessFns(u.Inner[0]); isPtr {
				break
			}
			if bu := unwrapCasts(u.Inner[0]); bu != nil && bu.Kind == "DeclRefExpr" && bu.Referenced != nil && c.packedLocals[bu.Referenced.ID] {
				break
			}
		}
		plainText = c.emitExprTop(inner, false)
		plainType = mapCTypeToAhoy(u.qualType())
	}
	if plainText != "" {
		// char* operand (mapped string): `x += 1` would concatenate;
		// advance through a u8* temp instead.
		isCharPtr := plainType == "string" && isCharPointerType(u.qualType())
		emitInc := func() {
			if isCharPtr {
				tmpPtr := c.nextTemp()
				c.hoist = append(c.hoist, fmt.Sprintf("%s%s: u8 * = %s", pre, tmpPtr, plainText))
				c.hoist = append(c.hoist, fmt.Sprintf("%s%s %s", pre, tmpPtr, delta))
				c.hoist = append(c.hoist, fmt.Sprintf("%s%s = string(%s)", pre, plainText, tmpPtr))
			} else {
				c.hoist = append(c.hoist, fmt.Sprintf("%s%s %s", pre, plainText, delta))
			}
			// Slot-decay cursor: keep the runtime offset temp in
			// step with the pointer variable.
			if u != nil && u.Kind == "DeclRefExpr" && u.Referenced != nil {
				if info, ok := c.slotDecay[u.Referenced.ID]; ok && info.offVar != "" {
					c.hoist = append(c.hoist, fmt.Sprintf("%s%s %s", pre, info.offVar, delta))
				}
			}
		}
		if e.IsPostfix {
			tmp := c.nextTemp()
			typ := plainType
			if typ == "" {
				typ = "int"
			}
			c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s", pre, tmp, typ, plainText))
			emitInc()
			return tmp
		}
		emitInc()
		return plainText
	}
	// Pointer subscript / deref operand: read-modify-write through
	// the ptr_set lane for the element type.
	var baseNode, idxNode *clangNode
	isSubscript := false
	if u != nil && u.Kind == "ArraySubscriptExpr" && len(u.Inner) == 2 {
		baseNode, idxNode, isSubscript = u.Inner[0], u.Inner[1], true
	} else if u != nil && u.Kind == "UnaryOperator" && u.Opcode == "*" && len(u.Inner) == 1 {
		baseNode = u.Inner[0]
		idxNode = nil
	} else {
		c.skip("expr", "++/--", e, "increment of non-variable operand not transformed")
		return c.emitExprTop(inner, false)
	}
	atFn, isPtr := c.ptrAccessFns(baseNode)
	if !isPtr {
		if bu := unwrapCasts(baseNode); bu != nil && bu.Kind == "DeclRefExpr" && bu.Referenced != nil && c.packedLocals[bu.Referenced.ID] {
			if fn, _, ok := laneForCanon(c.canonScalar(innermostArrayElem(mapCTypeToAhoy(bu.qualType())))); ok {
				atFn, isPtr = fn, true
			} else if leaf := c.canonScalar(innermostArrayElem(mapCTypeToAhoy(bu.qualType()))); leaf == "u8" || leaf == "i8" || leaf == "char" {
				atFn, isPtr = "ptr_u8_at", true
			}
		}
	}
	if !isPtr {
		c.skip("expr", "++/--", e, "increment of pointer operand with no ptr_set lane")
		return c.emitExprTop(inner, false)
	}
	setFn := ptrSetFn(atFn)
	baseText := c.emitExprTop(baseNode, false)
	if bu := unwrapCasts(baseNode); bu != nil && bu.Kind == "MemberExpr" && c.isPackedField(bu) {
		baseText = "&" + baseText + "[0]"
	}
	idxText := "0"
	if isSubscript {
		idxText = c.emitExprTop(idxNode, false)
	}
	readText := fmt.Sprintf("%s(%s, %s)", atFn, baseText, idxText)
	typ := mapCTypeToAhoy(u.qualType())
	if typ == "" {
		typ = "int"
	}
	if e.IsPostfix {
		tmp := c.nextTemp()
		c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s", pre, tmp, typ, readText))
		c.hoist = append(c.hoist, fmt.Sprintf("%s%s(%s, %s, %s((%s + 1)))", pre, setFn, baseText, idxText, typ, tmp))
		if e.Opcode == "--" {
			c.hoist[len(c.hoist)-1] = fmt.Sprintf("%s%s(%s, %s, %s((%s - 1)))", pre, setFn, baseText, idxText, typ, tmp)
		}
		return tmp
	}
	c.hoist = append(c.hoist, fmt.Sprintf("%s%s(%s, %s, %s(%s(%s, %s) %s 1))", pre, setFn, baseText, idxText, typ, atFn, baseText, idxText, sign))
	return readText
}

func (c *fullConverter) emitDeclRef(e *clangNode) string {
	// __func__ (assert.h's __ASSERT_FUNCTION in C): the enclosing
	// function's name as a string literal; the name is close enough
	// for diagnostics and always a valid string argument.
	if e.Referenced != nil && e.Referenced.Name == "__func__" {
		return `""`
	}
	if e.Referenced == nil {
		if s := c.srcSlice(e); s == "__func__" {
			return `""`
		}
		if s := c.srcSlice(e); s != "" {
			return s
		}
		return "0"
	}
	name := e.Referenced.Name
	if name == "" {
		if decl := c.declByID[e.Referenced.ID]; decl != nil {
			name = decl.Name
		}
	}
	if c.isMain && e.Referenced.Kind == "ParmVarDecl" {
		if name == "argc" {
			return "argc()"
		}
		if name == "argv" {
			c.skip("main-argv", "argv", e, "bare argv used as value; emitted argv(0)")
			return "argv(0)"
		}
	}
	if src, ok := c.vaSources[e.Referenced.Name]; ok {
		return src
	}
	if e.Referenced.Kind == "EnumConstantDecl" {
		// Named-enum members are accessed qualified in Ahoy
		// (`sdefl_blk_type.SDEFL_BLK_DYN`), but only when the enum type
		// was actually emitted; function-local enums (sinfl_states)
		// fold to their integer values. Anonymous-enum constants are
		// top-level consts (constRenames).
		if c.enumNegConsts[name] {
			if rn, ok := c.constRenames[name]; ok {
				return rn
			}
			return name
		}
		if ename, ok := c.enums[name]; ok && c.enumTypeNames[ename] {
			return ename + "." + name
		}
		if rn, ok := c.constRenames[name]; ok {
			return rn
		}
		if v, ok := c.enumConstValues[name]; ok {
			return strconv.FormatInt(v, 10)
		}
		return name
	}
	if rn, ok := c.constRenames[name]; ok {
		return rn
	}
	if ename, ok := c.enums[name]; ok {
		return ename + "." + name
	}
	if e.Referenced.Kind == "FunctionDecl" {
		return "&" + name
	}
	if rn, ok := c.renames[e.Referenced.ID]; ok {
		return rn
	}
	return c.identFor(name)
}

// decayedRowType computes the mapped row type after one subscript of
// a decayed multi-dimensional array parameter (mapped intptr_t, e.g.
// `float (*)[2]`): the type a typed temp must declare so element
// reads infer correctly in codegen.
func (c *fullConverter) decayedRowType(sub *clangNode) (string, bool) {
	root := unwrapCasts(sub)
	nSub := 0
	for root != nil && root.Kind == "ArraySubscriptExpr" && len(root.Inner) == 2 {
		nSub++
		root = unwrapCasts(root.Inner[0])
	}
	if nSub != 1 {
		return "", false
	}
	if root == nil || root.Kind != "DeclRefExpr" {
		return "", false
	}
	// Decayed array parameters (ParmVarDecl roots) and intptr_t-mapped
	// roots: codegen cannot infer element types from either.
	if root.Referenced == nil || (root.Referenced.Kind != "ParmVarDecl" && mapCTypeToAhoy(root.qualType()) != "intptr_t") {
		return "", false
	}
	t := strings.TrimSpace(root.qualType())
	levels := 0
	for strings.HasSuffix(t, "]") {
		i := strings.LastIndex(t, "[")
		if i < 0 {
			break
		}
		levels++
		t = strings.TrimSpace(t[:i])
	}
	if strings.HasSuffix(t, ")") {
		if i := strings.Index(t, "(*"); i >= 0 {
			t = strings.TrimSpace(t[:i])
			levels++
		}
	}
	if levels < 2 || t == "" {
		return "", false
	}
	row := mapCTypeToAhoy(t)
	for i := 0; i < levels-1; i++ {
		row = "array[" + row + "]"
	}
	return row, true
}

// decayedRowBytes returns (rowBytes, elemBytes) for one subscript of a
// decayed multi-dimensional array parameter (`const unsigned short
// HTDC[256][2]` -> `unsigned short (*)[2]`): the byte strides needed to
// spell `&HTDC[i][j]` as intptr_t arithmetic, since neither Ahoy
// subscript addressing nor pointer arithmetic on the intptr_t slot
// knows the C row size.
func (c *fullConverter) decayedRowBytes(sub *clangNode) (string, string, bool) {
	root := unwrapCasts(sub)
	nSub := 0
	for root != nil && root.Kind == "ArraySubscriptExpr" && len(root.Inner) == 2 {
		nSub++
		root = unwrapCasts(root.Inner[0])
	}
	if nSub != 1 || root == nil || root.Kind != "DeclRefExpr" {
		return "", "", false
	}
	if root.Referenced == nil || (root.Referenced.Kind != "ParmVarDecl" && mapCTypeToAhoy(root.qualType()) != "intptr_t") {
		return "", "", false
	}
	t := strings.TrimSpace(root.qualType())
	var dims []int
	for strings.HasSuffix(t, "]") {
		i := strings.LastIndex(t, "[")
		if i < 0 {
			break
		}
		inner := strings.TrimSpace(t[i+1 : len(t)-1])
		if inner == "" {
			// Unbounded outer dimension (`const float points[][3]`):
			// row stride only needs the inner dims.
			dims = append([]int{0}, dims...)
			t = strings.TrimSpace(t[:i])
			continue
		}
		n, err := strconv.Atoi(inner)
		if err != nil {
			return "", "", false
		}
		dims = append([]int{n}, dims...)
		t = strings.TrimSpace(t[:i])
	}
	if strings.HasSuffix(t, ")") {
		if i := strings.Index(t, "(*"); i >= 0 {
			t = strings.TrimSpace(t[:i])
		} else if i := strings.Index(t, "(&)"); i >= 0 {
			// Reference-to-array declarator (`unsigned int (&)[1024][3]`).
			t = strings.TrimSpace(t[:i])
		}
	}
	if len(dims) == 0 || t == "" {
		return "", "", false
	}
	elemBytes, ok := scalarSizeOfMapped(c.canonScalar(mapCTypeToAhoy(t)))
	if !ok || elemBytes <= 0 {
		return "", "", false
	}
	rowBytes := dims[len(dims)-1] * elemBytes
	return strconv.Itoa(rowBytes), strconv.Itoa(elemBytes), true
}

// isArrayDecayBase reports whether an (unwrapped) expression is a
// fixed-size C array used as a pointer (array-to-pointer decay).
// Char-array locals/globals are emitted as Ahoy strings, where the
// decayed value is already the string — those are excluded.
func (c *fullConverter) isArrayDecayBase(u *clangNode) bool {
	if u == nil || !strings.HasPrefix(mapCTypeToAhoy(u.qualType()), "array[") {
		return false
	}
	if u.Kind == "UnaryOperator" && u.Opcode == "&" {
		return false // already an address (`&g.pal[i]`), not a decay
	}
	if u.Kind == "StringLiteral" {
		return false // string literals already decay to their text
	}
	if u.Kind == "DeclRefExpr" && mapCTypeToAhoy(u.qualType()) == "array[char]" {
		return false
	}
	if c.isStringTypedDeclRef(u) {
		return false // emitted as Ahoy string; the value already decays
	}
	if u.Kind == "DeclRefExpr" && u.Referenced != nil && c.packedLocals[u.Referenced.ID] {
		return false // packed pointer var; the value already is the pointer
	}
	return true
}

// ptrAccessFns maps a raw-pointer subscript base to the ptr_* builtin
// family when the element type has a lane. char* bases stay string
// indexing (Ahoy string subscript), matching Ahoy semantics for reads.
// Element types resolve through typedefs (`stbi__int16 *` -> i16 lane).
func (c *fullConverter) ptrAccessFns(base *clangNode) (string, bool) {
	// Array bases (including clang's array-to-pointer decay casts)
	// index plainly; ptr lanes are for genuine pointer bases.
	if u := unwrapCasts(base); u != nil && strings.HasPrefix(mapCTypeToAhoy(u.qualType()), "array[") {
		return "", false
	}
	qt := strings.TrimSpace(base.qualType())
	for strings.HasPrefix(qt, "const ") {
		qt = strings.TrimSpace(strings.TrimPrefix(qt, "const "))
	}
	if !strings.HasSuffix(qt, "*") || strings.HasSuffix(qt, "**") {
		return "", false
	}
	elem := strings.TrimSpace(strings.TrimSuffix(qt, "*"))
	elem = strings.TrimPrefix(elem, "const ")
	canon := c.canonScalar(mapCTypeToAhoy(elem))
	switch canon {
	case "u8":
		return "ptr_u8_at", true
	case "i16":
		return "ptr_i16_at", true
	case "u16":
		return "ptr_u16_at", true
	case "int", "i32":
		return "ptr_i32_at", true
	case "u32":
		return "ptr_u32_at", true
	case "i64":
		return "ptr_i64_at", true
	case "u64":
		return "ptr_u64_at", true
	case "f32":
		return "ptr_f32_at", true
	case "float":
		return "ptr_f64_at", true
	}
	return "", false
}

// ptrSetFn derives the write lane from a read lane (`ptr_i16_at` ->
// `ptr_set_i16`).
func ptrSetFn(readFn string) string {
	s := strings.TrimPrefix(readFn, "ptr_")
	s = strings.TrimSuffix(s, "_at")
	return "ptr_set_" + s
}

// laneParamType is the Ahoy value type a ptr_set_* lane expects.
func laneParamType(readFn string) string {
	switch readFn {
	case "ptr_f32_at":
		return "f32"
	case "ptr_f64_at":
		return "float"
	case "ptr_i64_at":
		return "i64"
	case "ptr_u64_at":
		return "u64"
	default:
		return "int"
	}
}

func isDeclRefBase(n *clangNode) bool {
	u := unwrapCasts(n)
	return u != nil && u.Kind == "DeclRefExpr"
}

func isCharPointerType(qual string) bool {
	t := strings.TrimSpace(qual)
	for strings.HasPrefix(t, "const ") {
		t = strings.TrimSpace(strings.TrimPrefix(t, "const "))
	}
	t = strings.ReplaceAll(t, " *", "*")
	if t == "char*" || t == "signed char*" {
		return true
	}
	// Fixed char arrays become Ahoy strings for variables/globals
	// (callers gate on DeclRef bases so struct fields keep plain
	// array indexing).
	return mapCTypeToAhoy(t) == "array[char]"
}

var designatedRe = regexp.MustCompile(`\.([A-Za-z_][A-Za-z0-9_]*)\s*=`)

// initListValues returns an InitListExpr's element expressions,
// falling back to array_filler (clang's partial-list form) minus the
// ImplicitValueInitExpr filler placeholders.
func initListValues(e *clangNode) []*clangNode {
	values := nonNilNodes(e.Inner)
	if len(values) > 0 {
		return values
	}
	for _, f := range nonNilNodes(e.ArrayFiller) {
		if f.Kind != "ImplicitValueInitExpr" {
			values = append(values, f)
		}
	}
	return values
}

func (c *fullConverter) emitInitList(e *clangNode) string {
	qt := e.qualType()
	mapped := mapCTypeToAhoy(qt)
	values := initListValues(e)

	if fields, ok := c.structEmitted[mapped]; ok {
		if info, isPun := c.scalarPunUnions[mapped]; isPun && len(info.order) > 0 {
			// Scalar-pun union aggregate: the single emitted field
			// is the storage (largest) field; values for other
			// fields bitcast through a typed temp.
			src := c.srcSlice(e)
			designated := designatedRe.FindAllStringSubmatch(src, -1)
			if len(designated) == len(values) && len(designated) > 0 && len(nonNilNodes(e.Inner)) == 0 {
				field := designated[0][1]
				if _, known := info.fields[field]; known {
					return c.scalarPunAggregateText(mapped, info, field, values[0])
				}
			}
			for j, v := range values {
				if vu := unwrapCasts(v); vu != nil && vu.Kind == "ImplicitValueInitExpr" {
					continue
				}
				if j < len(info.order) {
					return c.scalarPunAggregateText(mapped, info, info.order[j], v)
				}
				break
			}
			return mapped + "{}"
		}
		// Designated initializers in source order?
		src := c.srcSlice(e)
		designated := designatedRe.FindAllStringSubmatch(src, -1)
		pairs := []string{}
		// Clang canonicalizes designated struct inits into field order
		// (with ImplicitValueInitExpr fillers) in Inner; only the
		// array_filler fallback keeps source order, where the
		// designated names must pair up.
		if len(designated) == len(values) && len(designated) > 0 && len(nonNilNodes(e.Inner)) == 0 {
			for i, v := range values {
				fname := ahoyFieldIdent(designated[i][1])
				known := false
				for _, f := range fields {
					if f == fname {
						known = true
					}
				}
				if !known {
					c.skip("init-field", mapped+"."+fname, e, "field not emitted in Ahoy struct (fixed array/bitfield?)")
					continue
				}
				text := c.emitExprTop(v, false)
				// `{0}`-style zero for a container field: omit it so the
				// declared Ahoy default (zero array etc.) applies —
				// `field: 0` would null the AhoyArray*.
				if text == "0" && c.isContainerFieldType(c.structFieldTypes[mapped][fname]) {
					continue
				}
				pairs = append(pairs, fname+": "+text)
			}
		} else {
			for i, v := range values {
				if i >= len(fields) {
					c.skip("init-list", mapped, e, "more initializers than emitted fields; extras dropped")
					break
				}
				text := c.emitExprTop(v, false)
				if text == "0" && c.isContainerFieldType(c.structFieldTypes[mapped][fields[i]]) {
					continue
				}
				pairs = append(pairs, fields[i]+": "+text)
			}
		}
		return mapped + "{" + strings.Join(pairs, ", ") + "}"
	}

	if strings.HasPrefix(mapped, "array[") {
		elem := strings.TrimSuffix(strings.TrimPrefix(mapped, "array["), "]")
		if len(values) == 0 {
			// Clang omits `inner` for `{0}`/`{}` array inits (only an
			// array_filler remains): all-zero by the declared count.
			if count := arrayTypeCount(qt); count > 0 && count <= 1024 {
				zero := c.arrayZeroElem(elem)
				parts := make([]string, count)
				for i := range parts {
					parts[i] = zero
				}
				return "[" + strings.Join(parts, ", ") + "]"
			}
			return "[]"
		}
		// `{ 0 }` zero-initializes the whole C array; expand it to
		// per-element zeros of the right kind.
		if len(values) == 1 {
			if t0 := c.emitExprTop(values[0], false); t0 == "0" {
				if count := arrayTypeCount(qt); count > 1 {
					zero := c.arrayZeroElem(elem)
					parts := make([]string, count)
					for i := range parts {
						parts[i] = zero
					}
					return "[" + strings.Join(parts, ", ") + "]"
				}
			}
		}
		parts := []string{}
		for _, v := range values {
			t := c.emitExprTop(v, false)
			if t == "0" && c.structEmitted != nil && c.structEmitted[elem] != nil {
				t = elem + "{}"
			}
			t = c.wrapNumericCast(elem, t, v)
			parts = append(parts, t)
		}
		// Partial lists zero-fill to the declared count in C.
		if count := arrayTypeCount(qt); count > len(parts) && count <= 4096 {
			zero := c.arrayZeroElem(elem)
			for len(parts) < count {
				parts = append(parts, zero)
			}
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	if len(values) > 0 {
		return c.emitExprTop(values[0], false)
	}
	return "0"
}

// arraySizeofLiteral computes sizeof for a fixed array type from its
// dimensions and scalar leaf size (LP64). Unknown leaf (struct) or
// unbounded dimension reports not-ok.
func (c *fullConverter) arraySizeofLiteral(qual, mapped string) (string, bool) {
	dims := arrayDimsFromQual(qual)
	if len(dims) == 0 {
		return "", false
	}
	leaf := c.canonScalar(innermostArrayElem(mapped))
	size := 0
	switch leaf {
	case "char", "i8", "u8", "bool":
		size = 1
	case "i16", "u16":
		size = 2
	case "int", "i32", "u32", "f32":
		size = 4
	case "float", "i64", "u64", "size_t", "ssize_t", "ptrdiff_t", "intptr_t", "uintptr_t", "string":
		size = 8
	default:
		if strings.HasSuffix(leaf, "*") {
			size = 8
		}
	}
	count := 1
	for _, d := range dims {
		if d <= 0 {
			return "", false
		}
		count *= d
	}
	if size == 0 {
		// Struct elements: symbolic byte count (sizeof(packets) over a
		// local struct array must give the C extent, not 8).
		if c.structs[leaf] != nil || (c.structEmitted != nil && c.structEmitted[leaf] != nil) {
			return fmt.Sprintf("(%d * sizeof(%s))", count, leaf), true
		}
		return "", false
	}
	return strconv.Itoa(size * count), true
}

func (c *fullConverter) emitSizeof(e *clangNode) string {
	if e.Name != "sizeof" {
		c.skip("expr", e.Name, e, "type-trait expression other than sizeof not supported")
		return "0"
	}
	inner := nonNilNodes(e.Inner)
	if e.ArgType != nil {
		mapped := mapCTypeToAhoy(e.ArgType.QualType)
		if strings.HasPrefix(mapped, "array[") {
			if lit, ok := c.arraySizeofLiteral(e.ArgType.QualType, mapped); ok {
				return lit
			}
			c.skip("sizeof", e.ArgType.QualType, e, "array-type sizeof has no Ahoy spelling; emitted 0")
			return "0"
		}
		return "sizeof(" + mapped + ")"
	}
	if len(inner) > 0 {
		// sizeof(*p) / sizeof(**p): spell the pointee type (also
		// order-safe when p is the variable being initialized).
		if iu := unwrapCasts(inner[0]); iu != nil && iu.Kind == "UnaryOperator" && iu.Opcode == "*" && len(iu.Inner) > 0 {
			depth := 0
			d := iu
			for d != nil && d.Kind == "UnaryOperator" && d.Opcode == "*" && len(d.Inner) > 0 {
				depth++
				d = unwrapCasts(d.Inner[0])
			}
			if d != nil && d.Kind == "DeclRefExpr" {
				pt := strings.TrimSpace(mapCTypeToAhoy(d.qualType()))
				for i := 0; i < depth && strings.HasSuffix(pt, "*"); i++ {
					pt = strings.TrimSpace(strings.TrimSuffix(pt, "*"))
				}
				if pt == "" {
					pt = "int"
				}
				if pt == "intptr_t" || pt == "uintptr_t" {
					return "sizeof(intptr_t)"
				}
				return "sizeof(" + pt + ")"
			}
		}
		// sizeof(data[i]) / sizeof(s.field): the operand is an
		// unevaluated lvalue; spell the element/field type instead of
		// emitting the subscript text inside sizeof().
		if iu := unwrapCasts(inner[0]); iu != nil && (iu.Kind == "ArraySubscriptExpr" || iu.Kind == "MemberExpr" || iu.Kind == "DeclRefExpr") {
			if mapped := mapCTypeToAhoy(iu.qualType()); mapped != "" && strings.HasPrefix(mapped, "array[") {
				// sizeof(vla): the byte-size temp captured at declaration.
				if iu.Kind == "DeclRefExpr" && iu.Referenced != nil {
					if sz, ok := c.vlaSizes[iu.Referenced.ID]; ok {
						return sz
					}
				}
				// sizeof(arr) / sizeof(s.field): Ahoy's sizeof of a
				// growable array field is sizeof(AhoyArray*) (8),
				// not the C fixed extent — emit the byte count.
				if lit, ok := c.arraySizeofLiteral(iu.qualType(), mapped); ok {
					return lit
				}
				c.skip("sizeof", iu.qualType(), e, "array sizeof with unknown element size; emitted sizeof(text)")
			} else if mapped != "" {
				return "sizeof(" + mapped + ")"
			}
		}
		c.noHoist++
		text := c.emitExprTop(inner[0], true)
		c.noHoist--
		return "sizeof(" + text + ")"
	}
	return "0"
}

func (c *fullConverter) emitCast(e *clangNode, top bool) string {
	inner := e.Inner[0]
	target := mapCTypeToAhoy(e.qualType())
	if target == "void" {
		return c.emitExprTop(inner, top)
	}
	if target == "bool" {
		// Ahoy has no bool() cast-call; C++ asserts wrap conditions
		// in static_cast<bool>. The inner text already carries the
		// truth value (comparisons/logic ops emit Ahoy bools).
		return c.emitExprTop(inner, top)
	}
	if target == "string" {
		// `(char *)arr` on a fixed array field: decay to the element
		// address. Passing the array value itself would hand the
		// AhoyArray* struct pointer to C as the buffer.
		if iu := unwrapCasts(inner); iu != nil && c.isArrayDecayBase(iu) {
			return "string(&" + c.emitExprTop(inner, false) + "[0])"
		}
	}
	// Typedef-named wide-int casts of pointers (`(drwav_uintptr)p % n`,
	// drwav_uintptr canonicalizing to u64): the bare pointer text cannot
	// do integer arithmetic; route i64. Call results keep passthrough
	// (their destination types carry the intent).

	if ct := c.canonType(target); ct == "intptr_t" || ct == "uintptr_t" || ct == "i64" || ct == "u64" || ct == "size_t" || ct == "ssize_t" || ct == "ptrdiff_t" {
		if iu := unwrapCasts(inner); iu != nil && iu.Kind != "CallExpr" && strings.HasSuffix(strings.TrimSpace(iu.qualType()), "*") &&
			!(iu.Kind == "UnaryOperator" && iu.Opcode == "&") &&
			!(iu.Kind == "DeclRefExpr" && iu.Referenced != nil && iu.Referenced.Kind == "FunctionDecl") {
			// &fn / bare fn decays stay bare: Ahoy &name in an int slot
			// is the raw symbol address; i64(&name) would wrap the
			// AhoyFn thunk aggregate.
			return "i64(" + c.emitExprTop(inner, false) + ")"
		}
		if ct == "size_t" {
			target = "int"
		}
	}
	// Typedef-named numeric casts (`(qoa_uint64_t)magic << 32`): emit
	// the canonical cast so the width survives (the bare literal is
	// 32-bit and the shift collapses).
	isCanonSpelling := false
	switch target {
	case "int", "i8", "u8", "i16", "u16", "i32", "u32", "i64", "u64", "float", "f32", "char", "bool", "intptr_t", "uintptr_t", "size_t", "ssize_t", "ptrdiff_t":
		isCanonSpelling = true
	}
	if ct := c.canonType(target); !isCanonSpelling && ct != target && isNumericAhoyType(ct) {
		if iu := unwrapCasts(inner); iu != nil && iu.Kind != "ConditionalOperator" {
			if ct == "int" && strings.HasSuffix(strings.TrimSpace(iu.qualType()), "*") {
				return "i64(" + c.emitExprTop(inner, false) + ")"
			}
			return ct + "(" + c.emitExprTop(inner, false) + ")"
		}
	}
	// Pointer/intptr reinterpret casts pass through: the destination
	// variable's declared type carries the intent (and the C call's
	// void* result is already pointer-typed for the checker). A cast
	// to a function-pointer type (dlsym-style) rides the same path:
	// the temp takes the fn type, and codegen wraps the raw pointer
	// behind a signature adapter when it lands in an fn-typed slot.
	if strings.HasSuffix(target, "*") || target == "intptr_t" || target == "uintptr_t" || strings.HasPrefix(target, "fn|") {
		// A call under a pointer cast hoists to a temp of the *cast* type:
		// an untyped intptr_t temp cannot be assigned to a T* variable.
		if innerU := unwrapCasts(inner); innerU != nil && innerU.Kind == "CallExpr" && c.noHoist == 0 {
			text := c.emitCallTop(innerU, false)
			tmp := c.nextTemp()
			typ := target
			if typ == "intptr_t" || typ == "uintptr_t" {
				// keep call's natural type below via declaration inference
				c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s", indentStr(c.curIndent), tmp, typ, text))
			} else {
				c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s", indentStr(c.curIndent), tmp, typ, text))
			}
			return tmp
		}
		return c.emitExprTop(inner, top)
	}
	if target == "size_t" {
		// `size_t(x)` is not a defined cast in Ahoy; int() carries the
		// value (sizes/differences in converted code fit, and the
		// destination variable keeps the size_t type). Pointer
		// sources must not truncate: route through i64.
		if iu := unwrapCasts(inner); iu != nil && strings.HasSuffix(strings.TrimSpace(iu.qualType()), "*") {
			return "i64(" + c.emitExprTop(inner, false) + ")"
		}
		target = "int"
	}
	switch target {
	case "int", "float", "f32", "char", "string", "bool",
		"i8", "u8", "i16", "u16", "i32", "u32", "i64", "u64":
		// Pointer -> int casts must not truncate to 32 bits.
		if target == "int" {
			if iu := unwrapCasts(inner); iu != nil && strings.HasSuffix(strings.TrimSpace(iu.qualType()), "*") {
				return "i64(" + c.emitExprTop(inner, false) + ")"
			}
		}
		// Casts of ternaries do not parse inside the cast call; bind first.
		if innerU := unwrapCasts(inner); innerU != nil && innerU.Kind == "ConditionalOperator" {
			txt := c.emitExprTop(innerU, true)
			tmp := c.nextTemp()
			typ := mapCTypeToAhoy(innerU.qualType())
			if typ == "" || typ == "void" {
				typ = "int"
			}
			c.hoist = append(c.hoist, fmt.Sprintf("%s%s: %s = %s", indentStr(c.curIndent), tmp, typ, txt))
			return target + "(" + tmp + ")"
		}
		return target + "(" + c.emitExprTop(inner, false) + ")"
	}
	return c.emitExprTop(inner, top)
}
