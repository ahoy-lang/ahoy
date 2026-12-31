package ahoy

import (
	"fmt"
	"strings"
)

type TokenType int

const (
	TOKEN_EOF TokenType = iota
	TOKEN_IDENTIFIER
	TOKEN_NUMBER
	TOKEN_STRING
	TOKEN_RAW_STRING // `raw string with newlines`
	TOKEN_CHAR
	TOKEN_F_STRING // f"string with {vars}"
	TOKEN_ASSIGN   // :
	TOKEN_IS       // is (==)
	TOKEN_NOT      // not (!)
	TOKEN_OR       // or (||)
	TOKEN_AND      // and (&&)
	TOKEN_THEN     // then
	TOKEN_ON       // on (for switch statements)
	TOKEN_IF
	TOKEN_GUARD
	TOKEN_ELSE
	TOKEN_ELSEIF // kept for the removal error; elseif was removed, use elif
	TOKEN_ELIF   // elif (the one else-if spelling)
	TOKEN_ANIF   // kept for the removal error; anif was removed, use elif
	TOKEN_SWITCH
	TOKEN_LOOP  // loop (replaces while/for)
	TOKEN_IN    // in (for loop element in array)
	TOKEN_TO    // to (for loop range)
	TOKEN_TILL  // till (removed; kept so use sites get the removal error)
	TOKEN_WHILE // while (plain while-true loop; same AST as bare loop-while)
	TOKEN_UNTIL // until (run-until loop; desugars to while-not)
	TOKEN_FUNC
	TOKEN_FN // fn|function type, e.g. fn|int(->int)
	TOKEN_RETURN
	TOKEN_IMPORT
	TOKEN_PROGRAM       // program (package declaration)
	TOKEN_WHEN          // when (compile time)
	TOKEN_AHOY          // ahoy (print shorthand)
	TOKEN_PRINT         // print
	TOKEN_LOG           // log (logging to file)
	TOKEN_PANIC         // panic (print and exit)
	TOKEN_PLUS          // +
	TOKEN_MINUS         // -
	TOKEN_MULTIPLY      // *
	TOKEN_DIVIDE        // /
	TOKEN_MODULO        // %
	TOKEN_POWER         // ** (exponentiation)
	TOKEN_BAND          // & (bitwise and; binary position, unary & is address-of)
	TOKEN_BOR           // | (bitwise or; infix, | also delimits signatures)
	TOKEN_BXOR          // ~ (bitwise xor)
	TOKEN_BNOT          // ! (bitwise not)
	TOKEN_SHL           // << (shift left)
	TOKEN_SHR           // >> (shift right)
	TOKEN_LESS          // <
	TOKEN_GREATER       // >
	TOKEN_LESS_EQUAL    // <=
	TOKEN_GREATER_EQUAL // >=
	TOKEN_PIPE          // |
	TOKEN_LPAREN        // (
	TOKEN_RPAREN        // )
	TOKEN_LBRACE        // {
	TOKEN_RBRACE        // }
	TOKEN_LBRACKET      // [
	TOKEN_RBRACKET      // ]
	TOKEN_LANGLE        // <
	TOKEN_RANGLE        // >
	TOKEN_COMMA         // ,
	TOKEN_DOT           // .
	TOKEN_SEMICOLON     // ;
	TOKEN_NEWLINE
	TOKEN_INDENT
	TOKEN_DEDENT
	TOKEN_INT_TYPE
	TOKEN_FLOAT_TYPE
	TOKEN_STRING_TYPE
	TOKEN_CHAR_TYPE
	TOKEN_BOOL_TYPE
	TOKEN_DICT_TYPE
	TOKEN_ARRAY_TYPE
	TOKEN_TRUE
	TOKEN_FALSE
	TOKEN_NULL // null (nil pointer / empty reference literal)
	TOKEN_ENUM
	TOKEN_SUM // sum (variant) type declaration
	TOKEN_STRUCT
	TOKEN_TYPE
	TOKEN_ALIAS    // alias (type alias)
	TOKEN_DISTINCT // distinct (newtype: same layout, checked strictly)
	TOKEN_CONTRACT // contract (compile-time method-set declaration)
	TOKEN_DO
	TOKEN_HALT            // halt (break from loop)
	TOKEN_NEXT            // next (continue to next iteration)
	TOKEN_GOTO            // goto (unconditional jump to label)
	TOKEN_LABEL           // label (label declaration)
	TOKEN_ASSERT          // assert (runtime assertion)
	TOKEN_DEFER           // defer (deferred execution)
	TOKEN_DOUBLE_COLON    // ::
	TOKEN_WALRUS          // := (for tuple assignment)
	TOKEN_QUESTION        // ? (loop counter variable)
	TOKEN_TERNARY         // ?? (ternary operator)
	TOKEN_EQUALS          // = (for default arguments)
	TOKEN_INFER           // infer (inferred return type)
	TOKEN_VOID            // void (no return value)
	TOKEN_ANY_TYPE        // any (generic type)
	TOKEN_END             // $ or ⚓ (block terminator)
	TOKEN_AT              // @ (function declaration prefix)
	TOKEN_PLUS_ASSIGN     // +=
	TOKEN_MINUS_ASSIGN    // -=
	TOKEN_MULTIPLY_ASSIGN // *=
	TOKEN_DIVIDE_ASSIGN   // /=
	TOKEN_MODULO_ASSIGN   // %=
	TOKEN_CARET           // ^ (pointer dereference; unary only, so ~ is xor)
	TOKEN_AMPERSAND       // & (address-of unary / bitwise-and binary)
	TOKEN_HASH            // # (static property prefix)
	TOKEN_UNDERSCORE      // _ (discard placeholder in multiple returns)
	TOKEN_STATIC          // static (function-local persistent storage)
	TOKEN_UNSAFE          // unsafe (explicit free / FFI escape hatch)
	TOKEN_EXTERN          // extern (foreign function declaration marker)
	TOKEN_IF_REMOVED      // when (removed; write if)
)

type Token struct {
	Type   TokenType
	Value  string
	Line   int
	Column int
	// Indent is the indentation width of the line the token is on (a tab
	// counts as two). Column is a 1-based byte offset into the full source
	// line (leading indentation included) so diagnostics and carets line up.
	// Indent still tells the parser which level a token sits at.
	Indent int
}

// Keywords map for tokenization
var keywords = map[string]TokenType{
	"if":       TOKEN_IF,
	"guard":    TOKEN_GUARD,
	"else":     TOKEN_ELSE,
	"elif":     TOKEN_ELIF,
	"switch":   TOKEN_SWITCH,
	"loop":     TOKEN_LOOP,
	"in":       TOKEN_IN,
	"to":       TOKEN_TO,
	"till":     TOKEN_TILL,
	"while":    TOKEN_WHILE,
	"until":    TOKEN_UNTIL,
	"return":   TOKEN_RETURN,
	"import":   TOKEN_IMPORT,
	"program":  TOKEN_PROGRAM,
	"when":     TOKEN_IF_REMOVED, // removed: runtime conditionals are `if`
	"ahoy":     TOKEN_AHOY,
	"print":    TOKEN_PRINT,
	"log":      TOKEN_LOG,
	"panic":    TOKEN_PANIC,
	"is":       TOKEN_IS,
	"not":      TOKEN_NOT,
	"or":       TOKEN_OR,
	"and":      TOKEN_AND,
	"then":     TOKEN_THEN,
	"on":       TOKEN_ON,
	"fn":       TOKEN_FN,
	"int":      TOKEN_INT_TYPE,
	"float":    TOKEN_FLOAT_TYPE,
	"double":   TOKEN_FLOAT_TYPE,
	"string":   TOKEN_STRING_TYPE,
	"char":     TOKEN_CHAR_TYPE,
	"bool":     TOKEN_BOOL_TYPE,
	"dict":     TOKEN_DICT_TYPE,
	"array":    TOKEN_ARRAY_TYPE,
	"true":     TOKEN_TRUE,
	"false":    TOKEN_FALSE,
	"null":     TOKEN_NULL,
	"enum":     TOKEN_ENUM,
	"struct":   TOKEN_STRUCT,
	"type":     TOKEN_TYPE,
	"alias":    TOKEN_ALIAS,
	"distinct": TOKEN_DISTINCT,
	"contract": TOKEN_CONTRACT,
	"do":       TOKEN_DO,
	"halt":     TOKEN_HALT,
	"next":     TOKEN_NEXT,
	"continue": TOKEN_NEXT,
	"goto":     TOKEN_GOTO,
	"assert":   TOKEN_ASSERT,
	"defer":    TOKEN_DEFER,
	"infer":    TOKEN_INFER,
	"void":     TOKEN_VOID,
	"any":      TOKEN_ANY_TYPE,
	"static":   TOKEN_STATIC,
	"unsafe":   TOKEN_UNSAFE,
	"extern":   TOKEN_EXTERN,
	"error":    TOKEN_STRING_TYPE,
}

// Tokenize converts source code into tokens. Library callers that need lexical
// diagnostics should use TokenizeWithDiagnostics; Tokenize intentionally keeps
// the historical signature and simply discards them.
func Tokenize(input string) []Token {
	tokens, _ := TokenizeWithDiagnostics(input)
	return tokens
}

// TokenizeWithDiagnostics tokenizes source without writing to stdout. Stdout is
// the LSP transport when this package is embedded in a language server, so
// lexical problems must be returned as data rather than printed.
// opReplacement picks spacing for a foreign-operator fix so `x==1` and
// `x == 1` both rewrite to valid, readable Ahoy.
func opReplacement(content string, i, n int, text string) string {
	prevNeeds := i > 0 && !isSpace(content[i-1]) && content[i-1] != '(' && content[i-1] != '[' && content[i-1] != ','
	next := i + n
	nextNeeds := next < len(content) && !isSpace(content[next]) && content[next] != ')' && content[next] != ']' && content[next] != ',' && content[next] != ';'
	out := text
	if prevNeeds {
		out = " " + out
	}
	if nextNeeds {
		out = out + " "
	}
	return out
}

func TokenizeWithDiagnostics(input string) ([]Token, []ParseError) {
	// Multiline backtick literals are folded onto their opening line first
	// (with the same number of newlines appended as blank lines), because the
	// fast scanner below is line-oriented. See multiline_raw.go.
	input = rewriteMultilineRawStrings(input)
	// Block comments are blanked out before the line-based scanner runs. Newlines
	// and columns are preserved, so line numbers and diagnostics stay accurate.
	code, blockErrors := stripBlockComments(input)
	lexicalErrors := append([]ParseError(nil), blockErrors...)
	input = code
	lineCount := strings.Count(input, "\n") + 1
	// Pre-allocate the token slice. Atoy's engine+demos measure ~7.5 tokens
	// per non-empty line; 20/line over-allocated by ~2.7x (34MB vs 12MB for
	// 34.6k lines) and the resulting GC scanning showed up as a large share
	// of Tokenize's profile. Eight keeps the common case exact and lets the
	// append path grow the rare dense lines.
	tokens := make([]Token, 0, lineCount*8)
	indentStack := []int{0}

	lineOffset := 0
	for lineNum := 0; lineOffset <= len(input); lineNum++ {
		line := input[lineOffset:]
		if nl := strings.IndexByte(line, '\n'); nl >= 0 {
			line = line[:nl]
			lineOffset += nl + 1
		} else {
			lineOffset = len(input) + 1
		}
		trimmed := trimLineSpace(line)
		if trimmed == "" || isCommentPaddingOnly(trimmed) {
			continue
		}

		// Handle indentation. Space/tab only: byte loop avoids rune decoding.
		indent := 0
		for j := 0; j < len(line); j++ {
			switch line[j] {
			case ' ':
				indent++
			case '\t':
				indent += 2
			default:
				j = len(line)
			}
		}

		if indent > indentStack[len(indentStack)-1] {
			indentStack = append(indentStack, indent)
			tokens = append(tokens, Token{Type: TOKEN_INDENT, Line: lineNum + 1})
		} else if indent < indentStack[len(indentStack)-1] {
			for indent < indentStack[len(indentStack)-1] {
				indentStack = indentStack[:len(indentStack)-1]
				tokens = append(tokens, Token{Type: TOKEN_DEDENT, Line: lineNum + 1})
			}
		}

		// Tokenize the line content
		content := trimmed
		i := 0

		// Byte offset of the first non-whitespace character in the raw line.
		// Tokens store 1-based columns into the full line, which is what the
		// caret renderer and editors expect.
		leadBytes := 0
		for leadBytes < len(line) && (line[leadBytes] == ' ' || line[leadBytes] == '\t') {
			leadBytes++
		}

		// Every token of this line carries the line's indentation, so the
		// parser can tell which level a token sits at. Column values from
		// the scanner are relative to the trimmed text; shift them to
		// absolute byte columns here, once per line.
		lineStart := len(tokens)
		lexErrStart := len(lexicalErrors)
		markIndent := func() {
			for t := lineStart; t < len(tokens); t++ {
				tokens[t].Indent = indent
				if tokens[t].Column > 0 {
					tokens[t].Column += leadBytes
				}
			}
			for e := lexErrStart; e < len(lexicalErrors); e++ {
				if lexicalErrors[e].Column > 0 {
					lexicalErrors[e].Column += leadBytes
				}
				if lexicalErrors[e].Fix != nil {
					for i := range lexicalErrors[e].Fix.Edits {
						if lexicalErrors[e].Fix.Edits[i].Column > 0 {
							lexicalErrors[e].Fix.Edits[i].Column += leadBytes
						}
						if lexicalErrors[e].Fix.Edits[i].EndColumn > 0 {
							lexicalErrors[e].Fix.Edits[i].EndColumn += leadBytes
						}
					}
				}
			}
		}

		// Check if line starts with comment
		if len(content) > 0 && content[0] == '?' {
			tokens = append(tokens, Token{Type: TOKEN_NEWLINE, Line: lineNum + 1})
			markIndent()
			continue
		}
		// `# comment` (hash followed by space) is a common foreign comment
		// style. `#name` and `#if` are real syntax, so only the spaced form
		// gets the hint.
		if len(content) > 1 && content[0] == '#' && (content[1] == ' ' || content[1] == '\t') {
			lexicalErrors = append(lexicalErrors, ParseError{
				Message: "Ahoy comments start with '?', not '#'",
				Line:    lineNum + 1,
				Column:  1,
				Code:    "AH1005",
				Fix: &DiagnosticFix{Title: "Use '?' for a comment", Edits: []DiagnosticEdit{
					{Line: lineNum + 1, Column: 1, EndLine: lineNum + 1, EndColumn: 2, Text: "?"},
				}},
			})
			tokens = append(tokens, Token{Type: TOKEN_NEWLINE, Line: lineNum + 1})
			markIndent()
			continue
		}

		for i < len(content) {
			// Check for ⚓ (anchor emoji - easter egg block terminator)
			if i+2 < len(content) && content[i] == 0xE2 && content[i+1] == 0x9A && content[i+2] == 0x93 {
				tokens = append(tokens, Token{Type: TOKEN_END, Value: "⚓", Line: lineNum + 1, Column: i + 1})
				i += 3 // UTF-8 anchor emoji is 3 bytes
				continue
			}
			if isSpace(content[i]) {
				i++
				continue
			}

			// Check for ?? (ternary operator) first
			if i+1 < len(content) && content[i] == '?' && content[i+1] == '?' {
				tokens = append(tokens, Token{Type: TOKEN_TERNARY, Value: "??", Line: lineNum + 1, Column: i + 1})
				i += 2
				continue
			}

			// Check for inline comment (?) - skip rest of line
			if content[i] == '?' {
				break // Skip rest of line
			}

			// Numbers (supports underscores for readability like 1_000_000,
			// plus 0x/0b/0o prefixed integers). Prefixed forms keep C
			// spelling (0x stays, 0b/0o convert to hex/octal) so bit
			// patterns survive exactly.
			// ascii version: if isDigit(content[i]) {
			if isDigit(content[i]) {
				start := i
				if content[i] == '0' && i+1 < len(content) &&
					(content[i+1] == 'x' || content[i+1] == 'X' ||
						content[i+1] == 'b' || content[i+1] == 'B' ||
						content[i+1] == 'o' || content[i+1] == 'O') &&
					i+2 < len(content) && isBaseDigit(content[i+2], content[i+1]) {
					i += 2
					var sb strings.Builder
					for i < len(content) && (isBaseDigit(content[i], content[start+1]) || content[i] == '_') {
						if content[i] != '_' {
							sb.WriteByte(content[i])
						}
						i++
					}
					digits := sb.String()
					var numValue string
					switch content[start+1] {
					case 'x', 'X':
						numValue = "0x" + digits
					case 'b', 'B':
						numValue = "0x" + baseToHex(digits, 2)
					default:
						// Octal keeps its digits: C reads a leading 0
						// as base 8, exactly what 0o meant.
						numValue = "0" + digits
					}
					tokens = append(tokens, Token{
						Type:   TOKEN_NUMBER,
						Value:  numValue,
						Line:   lineNum + 1,
						Column: start + 1,
					})
					continue
				}
				// ascii version for i < len(content) && (isDigit(content[i]) || content[i] == '.' || content[i] == '_') {
				for i < len(content) && (isDigit(content[i]) || content[i] == '.' || content[i] == '_') {
					i++
				}
				// Scientific exponent (1.5e-32, 2E10): consumed only when
				// digits follow the optional sign, so a trailing `e`
				// identifier stays a separate token.
				if i < len(content) && (content[i] == 'e' || content[i] == 'E') {
					j := i + 1
					if j < len(content) && (content[j] == '+' || content[j] == '-') {
						j++
					}
					if j < len(content) && isDigit(content[j]) {
						i = j
						for i < len(content) && (isDigit(content[i]) || content[i] == '_') {
							i++
						}
					}
				}
				// Remove underscores from the number value (they're just for readability).
				// Most literals have none; avoid allocating a replacement string.
				numValue := content[start:i]
				if strings.IndexByte(numValue, '_') >= 0 {
					numValue = strings.ReplaceAll(numValue, "_", "")
				}
				tokens = append(tokens, Token{
					Type:   TOKEN_NUMBER,
					Value:  numValue,
					Line:   lineNum + 1,
					Column: start + 1,
				})
				continue
			}

			// Raw strings (backtick strings) - preserve newlines, no escape sequences
			if content[i] == '`' {
				i++
				start := i
				startLine := lineNum + 1
				startCol := i + 1

				// Raw strings can span multiple lines
				for i < len(content) && content[i] != '`' {
					i++
				}

				if i < len(content) {
					value := decodeRawString(content[start:i])
					tokens = append(tokens, Token{
						Type:   TOKEN_RAW_STRING,
						Value:  value,
						Line:   startLine,
						Column: startCol,
					})
					i++ // Skip closing backtick
				}
				continue
			}

			// Strings and chars (including f-strings)
			if content[i] == '"' || content[i] == '\'' {
				// Check for f-string prefix
				isFString := false
				if i > 0 && content[i-1] == 'f' {
					// Remove the previously added 'f' identifier token
					if len(tokens) > 0 && tokens[len(tokens)-1].Type == TOKEN_IDENTIFIER && tokens[len(tokens)-1].Value == "f" {
						tokens = tokens[:len(tokens)-1]
						isFString = true
					}
				}

				quote := content[i]
				i++
				start := i
				for i < len(content) && content[i] != quote {
					if content[i] == '\\' {
						i++ // Skip escaped character
					}
					i++
				}
				if i < len(content) {
					value := content[start:i]
					tokenType := TOKEN_STRING

					if isFString {
						tokenType = TOKEN_F_STRING
					}
					// Note: Removed automatic CHAR conversion to fix dictionary keys
					// Single-character strings remain as STRING tokens

					tokens = append(tokens, Token{
						Type:   tokenType,
						Value:  value,
						Line:   lineNum + 1,
						Column: start,
					})
					i++ // Skip closing quote
				}
				continue
			}

			// Identifiers and keywords
			// ascci version if isLetter(content[i]) || content[i] == '_' {
			if isLetter(content[i]) || content[i] == '_' {
				start := i
				for i < len(content) && isAlphaNum(content[i]) {
					i++
				}
				word := content[start:i]
				// `#if` is the compile-time spelling; a bare `if` is the
				// runtime conditional. The sigil is a separate token, so this
				// only changes the keyword chosen for the word after a `#`.
				if word == "if" && len(tokens) > 0 && tokens[len(tokens)-1].Type == TOKEN_HASH {
					tokens = append(tokens, Token{Type: TOKEN_WHEN, Value: word, Line: lineNum + 1, Column: start + 1})
					continue
				}
				if tokenType, exists := keywords[word]; exists {
					v := word
					if word == "double" {
						// double is spelled float internally: Ahoy float IS
						// double-precision, so double(x), x: double etc. behave
						// exactly like their float counterparts (§7.8).
						v = "float"
					}
					tokens = append(tokens, Token{
						Type:   tokenType,
						Value:  v,
						Line:   lineNum + 1,
						Column: start + 1,
					})
				} else {
					tokens = append(tokens, Token{
						Type:   TOKEN_IDENTIFIER,
						Value:  word,
						Line:   lineNum + 1,
						Column: start + 1,
					})
				}
				continue
			}

			// Two-character operators
			if i+1 < len(content) {
				twoChar := content[i : i+2]
				switch twoChar {
				case ":=":
					tokens = append(tokens, Token{Type: TOKEN_WALRUS, Value: ":=", Line: lineNum + 1, Column: i + 1})
					i += 2
					continue
				case "::":
					tokens = append(tokens, Token{Type: TOKEN_DOUBLE_COLON, Value: "::", Line: lineNum + 1, Column: i + 1})
					i += 2
					continue
				case "**":
					tokens = append(tokens, Token{Type: TOKEN_POWER, Value: "**", Line: lineNum + 1, Column: i + 1})
					i += 2
					continue
				case "<=":
					tokens = append(tokens, Token{Type: TOKEN_LESS_EQUAL, Value: "<=", Line: lineNum + 1, Column: i + 1})
					i += 2
					continue
				case ">=":
					tokens = append(tokens, Token{Type: TOKEN_GREATER_EQUAL, Value: ">=", Line: lineNum + 1, Column: i + 1})
					i += 2
					continue
				case "+=":
					tokens = append(tokens, Token{Type: TOKEN_PLUS_ASSIGN, Value: "+=", Line: lineNum + 1, Column: i + 1})
					i += 2
					continue
				case "-=":
					tokens = append(tokens, Token{Type: TOKEN_MINUS_ASSIGN, Value: "-=", Line: lineNum + 1, Column: i + 1})
					i += 2
					continue
				case "*=":
					tokens = append(tokens, Token{Type: TOKEN_MULTIPLY_ASSIGN, Value: "*=", Line: lineNum + 1, Column: i + 1})
					i += 2
					continue
				case "/=":
					tokens = append(tokens, Token{Type: TOKEN_DIVIDE_ASSIGN, Value: "/=", Line: lineNum + 1, Column: i + 1})
					i += 2
					continue
				case "%=":
					tokens = append(tokens, Token{Type: TOKEN_MODULO_ASSIGN, Value: "%=", Line: lineNum + 1, Column: i + 1})
					i += 2
					continue
				case "<<":
					tokens = append(tokens, Token{Type: TOKEN_SHL, Value: "<<", Line: lineNum + 1, Column: i + 1})
					i += 2
					continue
				case ">>":
					tokens = append(tokens, Token{Type: TOKEN_SHR, Value: ">>", Line: lineNum + 1, Column: i + 1})
					i += 2
					continue
				case "==":
					lexicalErrors = append(lexicalErrors, ParseError{
						Message: "Ahoy has no '=='; use 'is' instead",
						Line:    lineNum + 1,
						Column:  i + 1,
						Code:    "AH1001",
						Fix: &DiagnosticFix{Title: "Use 'is'", Edits: []DiagnosticEdit{
							{Line: lineNum + 1, Column: i + 1, EndLine: lineNum + 1, EndColumn: i + 3, Text: opReplacement(content, i, 2, "is")},
						}},
					})
					tokens = append(tokens, Token{Type: TOKEN_IS, Value: "is", Line: lineNum + 1, Column: i + 1})
					i += 2
					continue
				case "!=":
					lexicalErrors = append(lexicalErrors, ParseError{
						Message: "Ahoy has no '!='; use 'is not' instead",
						Line:    lineNum + 1,
						Column:  i + 1,
						Code:    "AH1002",
						Fix: &DiagnosticFix{Title: "Use 'is not'", Edits: []DiagnosticEdit{
							{Line: lineNum + 1, Column: i + 1, EndLine: lineNum + 1, EndColumn: i + 3, Text: opReplacement(content, i, 2, "is not")},
						}},
					})
					tokens = append(tokens,
						Token{Type: TOKEN_IS, Value: "is", Line: lineNum + 1, Column: i + 1},
						Token{Type: TOKEN_NOT, Value: "not", Line: lineNum + 1, Column: i + 2})
					i += 2
					continue
				case "&&":
					lexicalErrors = append(lexicalErrors, ParseError{
						Message: "Ahoy has no '&&'; use 'and' for booleans (or '&' for integers)",
						Line:    lineNum + 1,
						Column:  i + 1,
						Code:    "AH1003",
						Fix: &DiagnosticFix{Title: "Use 'and'", Edits: []DiagnosticEdit{
							{Line: lineNum + 1, Column: i + 1, EndLine: lineNum + 1, EndColumn: i + 3, Text: opReplacement(content, i, 2, "and")},
						}},
					})
					tokens = append(tokens, Token{Type: TOKEN_AND, Value: "and", Line: lineNum + 1, Column: i + 1})
					i += 2
					continue
				case "//":
					lexicalErrors = append(lexicalErrors, ParseError{
						Message: "Ahoy has no '//' operator or comment; comments start with '?' (use '/' for division)",
						Line:    lineNum + 1,
						Column:  i + 1,
						Code:    "AH1004",
						Fix: &DiagnosticFix{Title: "Use '?' for a comment", Edits: []DiagnosticEdit{
							{Line: lineNum + 1, Column: i + 1, EndLine: lineNum + 1, EndColumn: i + 3, Text: "?"},
						}},
					})
					i = len(content) // skip the rest of the line
					continue
				}
			}

			// Single-character operators
			switch content[i] {
			case '+':
				tokens = append(tokens, Token{Type: TOKEN_PLUS, Value: "+", Line: lineNum + 1, Column: i + 1})
			case '-':
				tokens = append(tokens, Token{Type: TOKEN_MINUS, Value: "-", Line: lineNum + 1, Column: i + 1})
			case '*':
				tokens = append(tokens, Token{Type: TOKEN_MULTIPLY, Value: "*", Line: lineNum + 1, Column: i + 1})
			case '/':
				tokens = append(tokens, Token{Type: TOKEN_DIVIDE, Value: "/", Line: lineNum + 1, Column: i + 1})
			case '%':
				tokens = append(tokens, Token{Type: TOKEN_MODULO, Value: "%", Line: lineNum + 1, Column: i + 1})
			case '~':
				tokens = append(tokens, Token{Type: TOKEN_BXOR, Value: "~", Line: lineNum + 1, Column: i + 1})
			case '!':
				tokens = append(tokens, Token{Type: TOKEN_BNOT, Value: "!", Line: lineNum + 1, Column: i + 1})
			case '<':
				tokens = append(tokens, Token{Type: TOKEN_LANGLE, Value: "<", Line: lineNum + 1, Column: i + 1})
			case '>':
				tokens = append(tokens, Token{Type: TOKEN_RANGLE, Value: ">", Line: lineNum + 1, Column: i + 1})
			case ':':
				tokens = append(tokens, Token{Type: TOKEN_ASSIGN, Value: ":", Line: lineNum + 1, Column: i + 1})
			case '|':
				tokens = append(tokens, Token{Type: TOKEN_PIPE, Value: "|", Line: lineNum + 1, Column: i + 1})
			case '(':
				tokens = append(tokens, Token{Type: TOKEN_LPAREN, Value: "(", Line: lineNum + 1, Column: i + 1})
			case ')':
				tokens = append(tokens, Token{Type: TOKEN_RPAREN, Value: ")", Line: lineNum + 1, Column: i + 1})
			case '{':
				tokens = append(tokens, Token{Type: TOKEN_LBRACE, Value: "{", Line: lineNum + 1, Column: i + 1})
			case '}':
				tokens = append(tokens, Token{Type: TOKEN_RBRACE, Value: "}", Line: lineNum + 1, Column: i + 1})
			case '[':
				tokens = append(tokens, Token{Type: TOKEN_LBRACKET, Value: "[", Line: lineNum + 1, Column: i + 1})
			case ']':
				tokens = append(tokens, Token{Type: TOKEN_RBRACKET, Value: "]", Line: lineNum + 1, Column: i + 1})
			case ',':
				tokens = append(tokens, Token{Type: TOKEN_COMMA, Value: ",", Line: lineNum + 1, Column: i + 1})
			case '.':
				tokens = append(tokens, Token{Type: TOKEN_DOT, Value: ".", Line: lineNum + 1, Column: i + 1})
			case ';':
				tokens = append(tokens, Token{Type: TOKEN_SEMICOLON, Value: ";", Line: lineNum + 1, Column: i + 1})
			case '=':
				tokens = append(tokens, Token{Type: TOKEN_EQUALS, Value: "=", Line: lineNum + 1, Column: i + 1})
			case '@':
				tokens = append(tokens, Token{Type: TOKEN_AT, Value: "@", Line: lineNum + 1, Column: i + 1})
			case '^':
				tokens = append(tokens, Token{Type: TOKEN_CARET, Value: "^", Line: lineNum + 1, Column: i + 1})
			case '&':
				tokens = append(tokens, Token{Type: TOKEN_AMPERSAND, Value: "&", Line: lineNum + 1, Column: i + 1})
			case '#':
				tokens = append(tokens, Token{Type: TOKEN_HASH, Value: "#", Line: lineNum + 1, Column: i + 1})
			case '$':
				// Check for $#N syntax (multiple block closures)
				if i+1 < len(content) && content[i+1] == '#' {
					i += 2 // skip $ and #
					// Read the number
					numStart := i
					for i < len(content) && content[i] >= '0' && content[i] <= '9' {
						i++
					}
					if i > numStart {
						countStr := content[numStart:i]
						tokens = append(tokens, Token{Type: TOKEN_END, Value: "$#" + countStr, Line: lineNum + 1, Column: numStart - 1})
						i-- // will be incremented at end of loop
					} else {
						// No number after #, treat as regular $
						tokens = append(tokens, Token{Type: TOKEN_END, Value: "$", Line: lineNum + 1, Column: i - 1})
						i-- // back up since we advanced past #
					}
				} else {
					tokens = append(tokens, Token{Type: TOKEN_END, Value: "$", Line: lineNum + 1, Column: i + 1})
				}
			// Remove TOKEN_QUESTION case - now handled as comment marker above
			default:
				lexicalErrors = append(lexicalErrors, ParseError{
					Message: fmt.Sprintf("Unknown character %q at line %d, column %d", content[i], lineNum+1, i+1),
					Line:    lineNum + 1,
					Column:  i + 1,
				})
			}
			i++
		}

		tokens = append(tokens, Token{Type: TOKEN_NEWLINE, Line: lineNum + 1})
		markIndent()
	}

	// Add final dedents
	for len(indentStack) > 1 {
		indentStack = indentStack[:len(indentStack)-1]
		tokens = append(tokens, Token{Type: TOKEN_DEDENT})
	}

	tokens = append(tokens, Token{Type: TOKEN_EOF})
	return tokens, lexicalErrors
}

// trimLineSpace trims the ASCII whitespace that can appear around a source
// line. The language is byte-oriented here; strings.TrimSpace's unicode scan
// showed up in Tokenize profiles.
func trimLineSpace(s string) string {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r') {
		i++
	}
	j := len(s)
	for j > i && (s[j-1] == ' ' || s[j-1] == '\t' || s[j-1] == '\r') {
		j--
	}
	return s[i:j]
}

// isCommentPaddingOnly reports a line that contains only block-comment
// placeholders. Such a line is a comment continuation: it must not change the
// indent stack (a 3-space continuation at top level would otherwise emit an
// INDENT the parser rejects).
func isCommentPaddingOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case commentPadding[0], ' ', '\t', '\r':
		default:
			return false
		}
	}
	return true
}

// Fast ASCII check functions (avoid unicode package overhead)
func isSpace(c byte) bool {
	// \v is the placeholder used for blanked-out block comments. It keeps
	// token columns aligned but must not count toward indentation.
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\v'
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

// isBaseDigit reports whether c is a digit in the base named by prefix
// ('x' hex, 'b' binary, 'o' octal); upper- and lower-case both count.
func isBaseDigit(c byte, prefix byte) bool {
	switch prefix {
	case 'x', 'X':
		return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
	case 'b', 'B':
		return c == '0' || c == '1'
	default:
		return c >= '0' && c <= '7'
	}
}

// baseToHex renders base-2/8 digits as hexadecimal (no prefix), so 0b and
// 0o literals reach C in spelling every target accepts (tcc, gcc, emcc).
func baseToHex(digits string, base int) string {
	var n uint64
	for i := 0; i < len(digits); i++ {
		c := digits[i]
		var v uint64
		switch {
		case c >= '0' && c <= '9':
			v = uint64(c - '0')
		case c >= 'a' && c <= 'f':
			v = uint64(c-'a') + 10
		default:
			v = uint64(c-'A') + 10
		}
		n = n*uint64(base) + v
	}
	if n == 0 {
		return "0"
	}
	const hexdigits = "0123456789abcdef"
	var out []byte
	for n > 0 {
		out = append([]byte{hexdigits[n&0xf]}, out...)
		n >>= 4
	}
	return string(out)
}

func isLetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isAlphaNum(c byte) bool {
	return isLetter(c) || isDigit(c) || c == '_'
}
