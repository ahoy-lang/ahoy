package ahoy

// Exhaustiveness checking for switches over enums, Odin style.
//
// A switch over an enum must handle every member unless it has a `_:` case.
// `_:` is both the catch-all and the explicit opt-out, so this needs no new
// syntax and no directive. The check runs in the semantic pass next to the
// duplicate-case check and is advisory: an incomplete switch still compiles.
//
// Coverage is by discriminant *value*, not by member name. Enums may give two
// names the same explicit value, and a case may name either spelling, so
// comparing values avoids both false positives and false negatives.

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type exhaustiveMember struct {
	name  string // member name, without the enum prefix
	value string // canonical discriminant ("0", "str:RED", ...)
}

type exhaustiveEnum struct {
	name    string // canonical enum name, as declared
	members []exhaustiveMember
}

// checkSwitchExhaustiveness checks whether a switch over an enum covers every
// member. It returns the enum name, the missing members, and whether a single
// enum universe was resolved (checked == false means the subject is not a
// resolvable enum or a case range made coverage ambiguous).
//
// A `_:` default is the opt-out for ordinary enums: it catches leftovers and
// deliberately silences the warning. Sum tag enums are different: the promise
// is that adding a variant reveals every switch that forgot it, so a missing
// sum variant is an error even when a default case exists. `_:` can still be
// written for an exhaustive sum switch, but it cannot hide a new variant.
func (c *checker) checkSwitchExhaustiveness(node *ASTNode) (enumName string, missing []string, checked bool) {
	if node == nil || len(node.Children) < 2 {
		return "", nil, false
	}
	if switchHasCaseRange(node) {
		return "", nil, false
	}
	e := c.switchEnum(node)
	if e == nil || len(e.members) == 0 {
		return "", nil, false
	}

	covered := map[string]bool{}
	for _, caseNode := range node.Children[1:] {
		if caseNode == nil || caseNode.Type != NODE_SWITCH_CASE || len(caseNode.Children) == 0 {
			continue
		}
		for _, v := range c.caseDiscriminants(caseNode.Children[0], e) {
			covered[v] = true
		}
	}

	missing = make([]string, 0, len(e.members))
	for _, m := range e.members {
		if !covered[m.value] {
			missing = append(missing, m.name)
		}
	}
	if len(missing) == 0 {
		return e.name, nil, true
	}

	shown := missing
	if len(shown) > 5 {
		shown = append([]string(nil), shown[:5]...)
	}
	tail := ""
	if len(missing) > len(shown) {
		tail = fmt.Sprintf(" and %d more", len(missing)-len(shown))
	}

	if c.sumTagEnum(e.name) {
		sum := strings.TrimSuffix(e.name, "Kind")
		c.errorAt(node,
			"switch over sum '%s' is not exhaustive: missing %s%s; add an 'on' case for every variant (a '_:' default cannot hide a new variant)",
			sum, strings.Join(shown, ", "), tail)
		return e.name, missing, true
	}
	if !switchHasDefault(node) {
		c.warningAt(node,
			"switch over enum %s is not exhaustive: missing %s%s; add an 'on' case for each member or a '_:' default",
			e.name, strings.Join(shown, ", "), tail)
	}
	return e.name, missing, true
}

// sumTagEnum reports whether an enum name is the generated tag enum of a sum
// (NameKind for sum Name). User enums that merely end in "Kind" are not
// affected unless a matching sum payload struct exists.
func (c *checker) sumTagEnum(name string) bool {
	if !strings.HasSuffix(name, "Kind") {
		return false
	}
	base := strings.TrimSuffix(name, "Kind")
	if c.p.sums[base] {
		return true
	}
	sd := c.p.structs[base]
	return sd != nil && sd.IsSum
}

// switchHasCaseRange reports whether any label uses `lo to hi`. Ranges are
// deliberately out of scope for v1: a range can cover members without naming
// them, so a "missing" report would be misleading.
func switchHasCaseRange(node *ASTNode) bool {
	if node == nil {
		return false
	}
	for _, caseNode := range node.Children[1:] {
		if caseNode != nil && len(caseNode.Children) > 0 && nodeHasCaseRange(caseNode.Children[0]) {
			return true
		}
	}
	return false
}

func nodeHasCaseRange(val *ASTNode) bool {
	if val == nil {
		return false
	}
	if val.Type == NODE_SWITCH_CASE_RANGE {
		return true
	}
	for _, ch := range val.Children {
		if nodeHasCaseRange(ch) {
			return true
		}
	}
	return false
}

// switchEnum resolves the enum a switch dispatches on. The subject's declared
// type wins; when it is absent (dispatch helpers are often typed `int`), the
// enum named by the case labels is used instead. If labels from more than one
// enum appear, no single universe can be checked and the warning is skipped.
func (c *checker) switchEnum(node *ASTNode) *exhaustiveEnum {
	if subject := childAt(node, 0); subject != nil {
		for _, name := range c.subjectTypeNames(subject) {
			if e := c.enumByName(name); e != nil {
				return e
			}
		}
	}
	return c.enumFromCaseLabels(node)
}

// subjectTypeNames gives the declared type of a switch subject, if any.
func (c *checker) subjectTypeNames(subject *ASTNode) []string {
	if subject == nil {
		return nil
	}
	switch subject.Type {
	case NODE_IDENTIFIER:
		var out []string
		if t := c.lookupType(subject.Value); t != "" {
			out = append(out, t)
		}
		if t := c.p.variableTypes[subject.Value]; t != "" {
			out = append(out, t)
		}
		return out
	case NODE_MEMBER_ACCESS:
		// `switch node.kind:` — resolve the field's declared type through the
		// receiver's struct, when the receiver has a known struct type.
		if len(subject.Children) == 0 || subject.Children[0].Type != NODE_IDENTIFIER {
			return nil
		}
		base := c.lookupType(subject.Children[0].Value)
		if base == "" {
			base = c.p.variableTypes[subject.Children[0].Value]
		}
		base = strings.TrimPrefix(base, "struct:")
		def := c.p.structs[base]
		if def == nil {
			return nil
		}
		for _, f := range def.Fields {
			if f.Name == subject.Value && f.Type != "" {
				return []string{f.Type}
			}
		}
	}
	return nil
}

// enumByName resolves a declared enum name case-insensitively, covering both
// user enums and enums imported from C headers.
func (c *checker) enumByName(name string) *exhaustiveEnum {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	for enumName, def := range c.p.enums {
		if strings.EqualFold(enumName, name) {
			return userExhaustiveEnum(def)
		}
	}
	for _, header := range c.allCHeaders() {
		for cname, cdef := range header.Enums {
			if strings.EqualFold(cname, name) {
				return cHeaderExhaustiveEnum(cdef)
			}
		}
	}
	return nil
}

func (c *checker) allCHeaders() []*CHeaderInfo {
	headers := make([]*CHeaderInfo, 0, len(c.p.cHeaders)+1)
	if c.p.cHeaderGlobal != nil {
		headers = append(headers, c.p.cHeaderGlobal)
	}
	for _, h := range c.p.cHeaders {
		if h != nil {
			headers = append(headers, h)
		}
	}
	return headers
}

// userExhaustiveEnum computes each member's C discriminant the same way codegen
// does: explicit numbers are used verbatim, then auto values continue at the
// previous explicit value + 1 (starting from 0).
func userExhaustiveEnum(def *EnumDefinition) *exhaustiveEnum {
	if def == nil {
		return nil
	}
	e := &exhaustiveEnum{name: def.Name}
	next := 0
	for _, m := range def.Members {
		if m == nil || m.Value == "" {
			continue
		}
		val := ""
		if len(m.Children) > 0 {
			v := m.Children[0]
			switch v.Type {
			case NODE_NUMBER:
				if n, err := strconv.ParseInt(v.Value, 0, 64); err == nil {
					val = strconv.FormatInt(n, 10)
					next = int(n) + 1
				} else {
					val = "num:" + v.Value
				}
			case NODE_STRING:
				val = "str:" + v.Value
			case NODE_BOOLEAN:
				val = "bool:" + v.Value
			default:
				val = "other:" + v.Value
			}
		}
		if val == "" {
			val = strconv.Itoa(next)
			next++
		}
		e.members = append(e.members, exhaustiveMember{name: m.Value, value: val})
	}
	return e
}

func cHeaderExhaustiveEnum(def *CEnum) *exhaustiveEnum {
	if def == nil {
		return nil
	}
	e := &exhaustiveEnum{name: def.Name}
	for name, value := range def.Values {
		e.members = append(e.members, exhaustiveMember{name: name, value: strconv.Itoa(value)})
	}
	sort.Slice(e.members, func(i, j int) bool {
		a, _ := strconv.Atoi(e.members[i].value)
		b, _ := strconv.Atoi(e.members[j].value)
		if a != b {
			return a < b
		}
		return e.members[i].name < e.members[j].name
	})
	return e
}

// enumFromCaseLabels infers the enum when labels use one enum's members but
// the subject has no enum type annotation (e.g. `|kind:int|` + `on Kind.X:`).
func (c *checker) enumFromCaseLabels(node *ASTNode) *exhaustiveEnum {
	counts := map[string]int{}
	for _, caseNode := range node.Children[1:] {
		if caseNode == nil || caseNode.Type != NODE_SWITCH_CASE || len(caseNode.Children) == 0 {
			continue
		}
		for _, name := range c.enumNamesInCaseValue(caseNode.Children[0]) {
			counts[name]++
		}
	}
	var chosen string
	for name := range counts {
		if chosen != "" {
			return nil // labels from two enums: no single universe to check
		}
		chosen = name
	}
	if chosen == "" {
		return nil
	}
	return c.enumByName(chosen)
}

func (c *checker) enumNamesInCaseValue(val *ASTNode) []string {
	if val == nil {
		return nil
	}
	switch val.Type {
	case NODE_SWITCH_CASE_LIST, NODE_SWITCH_CASE_RANGE:
		var out []string
		for _, ch := range val.Children {
			out = append(out, c.enumNamesInCaseValue(ch)...)
		}
		return out
	case NODE_MEMBER_ACCESS:
		if len(val.Children) > 0 && val.Children[0].Type == NODE_IDENTIFIER {
			if e := c.enumByName(val.Children[0].Value); e != nil {
				return []string{e.name}
			}
		}
	case NODE_IDENTIFIER:
		member := strings.TrimPrefix(val.Value, ".")
		if name := c.enumForMember(member); name != "" {
			if e := c.enumByName(name); e != nil {
				return []string{e.name}
			}
		}
	}
	return nil
}

// caseDiscriminants returns the canonical values a case label matches within
// enum e. Names outside e and unresolvable shapes contribute no coverage.
func (c *checker) caseDiscriminants(val *ASTNode, e *exhaustiveEnum) []string {
	if val == nil {
		return nil
	}
	switch val.Type {
	case NODE_SWITCH_CASE_LIST:
		var out []string
		for _, ch := range val.Children {
			out = append(out, c.caseDiscriminants(ch, e)...)
		}
		return out
	case NODE_SWITCH_CASE_RANGE:
		return nil
	case NODE_NUMBER:
		if n, err := strconv.ParseInt(val.Value, 0, 64); err == nil {
			return []string{strconv.FormatInt(n, 10)}
		}
		return []string{"num:" + val.Value}
	case NODE_STRING:
		return []string{"str:" + val.Value}
	case NODE_BOOLEAN:
		return []string{"bool:" + val.Value}
	case NODE_MEMBER_ACCESS:
		if len(val.Children) > 0 && val.Children[0].Type == NODE_IDENTIFIER {
			if !strings.EqualFold(val.Children[0].Value, e.name) {
				return nil
			}
			return e.valueForMember(val.Value)
		}
	case NODE_IDENTIFIER:
		return e.valueForMember(strings.TrimPrefix(val.Value, "."))
	}
	return nil
}

func (e *exhaustiveEnum) valueForMember(name string) []string {
	for _, m := range e.members {
		if m.name == name {
			return []string{m.value}
		}
	}
	return nil
}
