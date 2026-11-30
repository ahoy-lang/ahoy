package ahoy

// ProgramReference is an import discovered before a full AST exists.
type ProgramReference struct {
	Path      string
	Namespace string
}

// ProgramHeader is the small amount of top-level information the LSP needs to
// resolve package context before its single lint parse.
type ProgramHeader struct {
	ProgramName string
	Imports     []ProgramReference
}

// ScanProgramHeader reads program/import declarations directly from tokens.
// It is intentionally forgiving: the real parser still reports malformed
// declarations, while valid imports can be resolved without a disposable AST.
func ScanProgramHeader(tokens []Token) ProgramHeader {
	var header ProgramHeader
	for i := 0; i < len(tokens); i++ {
		switch tokens[i].Type {
		case TOKEN_PROGRAM:
			if header.ProgramName == "" && i+1 < len(tokens) && tokens[i+1].Type == TOKEN_IDENTIFIER {
				header.ProgramName = tokens[i+1].Value
			}
		case TOKEN_IMPORT:
			j := i + 1
			namespace := ""
			if j < len(tokens) && tokens[j].Type == TOKEN_IDENTIFIER {
				namespace = tokens[j].Value
				j++
			}
			if j < len(tokens) && tokens[j].Type == TOKEN_STRING {
				header.Imports = append(header.Imports, ProgramReference{Path: tokens[j].Value, Namespace: namespace})
				i = j
			}
		}
	}
	return header
}

func ProgramReferencesFromAST(ast *ASTNode) ProgramHeader {
	var header ProgramHeader
	if ast == nil {
		return header
	}
	for _, child := range ast.Children {
		if child == nil {
			continue
		}
		if child.Type == NODE_PROGRAM_DECLARATION && header.ProgramName == "" {
			header.ProgramName = child.Value
		}
		if child.Type == NODE_IMPORT_STATEMENT {
			header.Imports = append(header.Imports, ProgramReference{Path: child.Value, Namespace: child.DataType})
		}
	}
	return header
}
