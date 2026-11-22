package ahoy

import "strings"

// Function type strings are canonical and look like
// "fn|int,string|->void". They are produced wherever a type is parsed, so the
// code generator only has to look at one spelling. The pipes mirror the
// `|params|` of a function definition; calls use `()`.

// IsFunctionType reports whether a type string names a function value.
func IsFunctionType(t string) bool {
	// New canonical: fn|...|->... . Accept legacy fn(...) for back-compat
	// while old sources still exist.
	if strings.HasPrefix(t, "fn|") && strings.Contains(t, "|->") {
		return true
	}
	return strings.HasPrefix(t, "fn(") && strings.Contains(t, ")->")
}

// ParseFunctionType splits "fn|int,string|->void" into its parameter types and
// return type. ok is false when t is not a function type.
func ParseFunctionType(t string) (params []string, ret string, ok bool) {
	if strings.HasPrefix(t, "fn|") && strings.Contains(t, "|->") {
		body := strings.TrimPrefix(t, "fn|")
		closeAt := strings.Index(body, "|")
		if closeAt < 0 {
			return nil, "", false
		}
		paramPart := body[:closeAt]
		ret = strings.TrimPrefix(body[closeAt+1:], "->")
		if paramPart != "" {
			params = splitFunctionTypeParams(paramPart)
		}
		if ret == "" {
			ret = "void"
		}
		return params, ret, true
	}
	if !IsFunctionType(t) {
		return nil, "", false
	}
	body := strings.TrimPrefix(t, "fn(")
	closeAt := strings.Index(body, ")")
	if closeAt < 0 {
		return nil, "", false
	}
	paramPart := body[:closeAt]
	ret = strings.TrimPrefix(body[closeAt+1:], "->")
	if paramPart != "" {
		params = splitFunctionTypeParams(paramPart)
	}
	if ret == "" {
		ret = "void"
	}
	return params, ret, true
}

// splitFunctionTypeParams splits on top-level commas only, so
// dict<string,int> / array[map<int,string>] stay one parameter.
func splitFunctionTypeParams(s string) []string {
	var out []string
	depth := 0
	start := 0
	for i, r := range s {
		switch r {
		case '[', '<', '(':
			depth++
		case ']', '>', ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	out = append(out, strings.TrimSpace(s[start:]))
	return out
}

// FormatFunctionType builds the canonical function type string.
func FormatFunctionType(params []string, ret string) string {
	if ret == "" {
		ret = "void"
	}
	return "fn|" + strings.Join(params, ",") + "|->" + ret
}
