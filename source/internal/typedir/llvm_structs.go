package typedir

import (
	"fmt"
	"sort"
)

func structLLVMName(name string) string { return "ahoy_struct_" + sanitizeIdent(name) }

func (g *llvmGen) registerStructs(program *Program) {
	if g.structTypes == nil {
		g.structTypes = map[string]string{}
	}
	for _, def := range program.Structs {
		g.structTypes[def.Name] = structLLVMName(def.Name)
	}
}

func (g *llvmGen) emitStructTypes(program *Program) {
	defs := append([]*StructDef(nil), program.Structs...)
	sort.Slice(defs, func(i, j int) bool { return defs[i].Name < defs[j].Name })
	for _, def := range defs {
		fields := make([]string, 0, len(def.Fields))
		for _, field := range def.Fields {
			lt, err := llvmType(field.Type)
			if err != nil {
				lt = "ptr"
			}
			fields = append(fields, lt)
		}
		g.emit("%%%s = type { %s }", g.structTypes[def.Name], joinFields(fields))
	}
	g.emit("")
}

func joinFields(fields []string) string {
	out := ""
	for i, f := range fields {
		if i > 0 {
			out += ", "
		}
		out += f
	}
	return out
}

func (g *llvmGen) structDef(typ Type) *StructDef {
	if !typ.IsStruct() {
		return nil
	}
	for _, def := range g.program.Structs {
		if def.Name == typ.StructName() {
			return def
		}
	}
	return nil
}

func (g *llvmGen) structFieldIndex(typ Type, field string) (int, Type, error) {
	def := g.structDef(typ)
	if def == nil {
		return -1, TypeVoid, fmt.Errorf("LLVM backend: unknown struct %s", typ)
	}
	for i, f := range def.Fields {
		if f.Name == field {
			return i, f.Type, nil
		}
	}
	return -1, TypeVoid, fmt.Errorf("LLVM backend: unknown field %s.%s", typ, field)
}

func (g *llvmGen) structPointer(v llvmVar) (string, error) {
	if v.direct {
		return "%" + v.name, nil
	}
	return "%" + v.name, nil
}

// objectLiteral emits a struct value into a fresh temporary alloca and
// returns the loaded aggregate value.
func (g *llvmGen) objectLiteral(e *Expr) (string, error) {
	def := g.structDef(e.Type)
	if def == nil {
		return "", g.unsupported(e.Position, "struct literal "+string(e.Type))
	}
	name := g.structTypes[e.Type.StructName()]
	tmp := g.temp("obj")
	g.emit("%s = alloca %%%s, align 8", tmp, name)
	names := e.FieldNames
	if len(names) == 0 {
		names = make([]string, 0, len(def.Fields))
		for _, field := range def.Fields {
			names = append(names, field.Name)
		}
	}
	count := len(names)
	if count > len(e.Args) {
		count = len(e.Args)
	}
	for i := 0; i < count; i++ {
		idx, _, err := g.structFieldIndex(e.Type, names[i])
		if err != nil {
			return "", &Error{Pos: e.Position, Msg: err.Error()}
		}
		value, err := g.expr(e.Args[i])
		if err != nil {
			return "", err
		}
		ptr := g.temp("field")
		g.emit("%s = getelementptr %%%s, ptr %s, i32 0, i32 %d", ptr, name, tmp, idx)
		lt, _ := llvmType(e.Args[i].Type)
		g.emit("store %s %s, ptr %s, align 8", lt, value, ptr)
	}
	out := g.temp("struct")
	g.emit("%s = load %%%s, ptr %s, align 8", out, name, tmp)
	return out, nil
}

// memberExpr emits a struct field read. When the base is a local variable its
// alloca is used directly; otherwise the aggregate value is spilled.
func (g *llvmGen) memberExpr(e *Expr) (string, error) {
	base := e.Args[0]
	idx, fieldType, err := g.structFieldIndex(base.Type, e.Value)
	if err != nil {
		return "", &Error{Pos: e.Position, Msg: err.Error()}
	}
	name := g.structTypes[base.Type.StructName()]
	ptr := ""
	if base.Kind == ExprVar {
		if v, ok := g.lookup(base.Value); ok {
			ptr, err = g.structPointer(v)
			if err != nil {
				return "", err
			}
		}
	}
	if ptr == "" {
		value, err := g.expr(base)
		if err != nil {
			return "", err
		}
		ptr = g.temp("base")
		g.emit("%s = alloca %%%s, align 8", ptr, name)
		g.emit("store %%%s %s, ptr %s, align 8", name, value, ptr)
	}
	out := g.temp("field")
	g.emit("%s = getelementptr %%%s, ptr %s, i32 0, i32 %d", out, name, ptr, idx)
	lt, _ := llvmType(fieldType)
	loaded := g.temp("value")
	g.emit("%s = load %s, ptr %s, align 8", loaded, lt, out)
	return loaded, nil
}

// memberAssign emits a struct field write on a local receiver.
func (g *llvmGen) memberAssign(s *Stmt) error {
	v, ok := g.lookup(s.Name)
	if !ok {
		return &Error{Pos: s.Position, Msg: fmt.Sprintf("LLVM backend: unknown struct %q", s.Name)}
	}
	idx, fieldType, err := g.structFieldIndex(v.typ, s.Member)
	if err != nil {
		return &Error{Pos: s.Position, Msg: err.Error()}
	}
	name := g.structTypes[v.typ.StructName()]
	ptr, err := g.structPointer(v)
	if err != nil {
		return err
	}
	fieldPtr := g.temp("field")
	g.emit("%s = getelementptr %%%s, ptr %s, i32 0, i32 %d", fieldPtr, name, ptr, idx)
	value, err := g.expr(s.Expr)
	if err != nil {
		return err
	}
	lt, _ := llvmType(fieldType)
	g.emit("store %s %s, ptr %s, align 8", lt, value, fieldPtr)
	return nil
}
