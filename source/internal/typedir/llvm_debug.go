package typedir

import (
	"fmt"
	"path/filepath"
)

// Minimal LLVM debug metadata: one DIFile/DICompileUnit per module, one
// DISubprogram per function and a DILocation per source position. This gives
// gdb/lldb the same file/line attribution that the C11 backend gets from
// #line plus __ahoy_file/__ahoy_line/__ahoy_func.

func (g *llvmGen) emitDebugPrologue(program *Program) {
	file := program.SourceFile
	if file == "" {
		file = "program.ahoy"
	}
	g.emit("!llvm.dbg.cu = !{!0}")
	g.emit("!llvm.module.flags = !{!1}")
	g.emit("!0 = distinct !DICompileUnit(language: DW_LANG_C11, file: !2, producer: \"Ahoy typed IR\", isOptimized: false, runtimeVersion: 0, emissionKind: FullDebug)")
	g.emit("!1 = !{i32 2, !\"Debug Info Version\", i32 3}")
	g.emit("!2 = !DIFile(filename: %s, directory: %s)",
		quoteCString(filepath.Base(file)), quoteCString(filepath.Dir(file)))
	g.emit("!4 = !DISubroutineType(types: !{null})")
	g.nextMeta = 5
	g.dbgLocations = map[Position]int{}
}

func (g *llvmGen) newDebugScope(fn *Function) int {
	id := g.nextMeta
	g.nextMeta++
	name := fn.Name
	if name == "" {
		name = "anonymous"
	}
	line := max(1, fn.Position.Line)
	g.debugMeta = append(g.debugMeta,
		fmt.Sprintf("!%d = distinct !DISubprogram(name: %s, scope: !2, file: !2, line: %d, type: !4, scopeLine: %d, flags: DIFlagPrototyped, spFlags: DISPFlagDefinition, unit: !0, retainedNodes: !{})",
			id, quoteCString(name), line, line))
	g.dbgScope = id
	return id
}

func (g *llvmGen) setDebug(pos Position) {
	if pos.Line <= 0 || g.dbgScope == 0 {
		g.dbgLoc = 0
		return
	}
	g.emitCrashLocation(pos, g.currentFunc)
	if id, ok := g.dbgLocations[pos]; ok {
		g.dbgLoc = id
		return
	}
	id := g.nextMeta
	g.nextMeta++
	g.dbgLocations[pos] = id
	g.debugMeta = append(g.debugMeta,
		fmt.Sprintf("!%d = !DILocation(line: %d, column: %d, scope: !%d)", id, pos.Line, max(1, pos.Col), g.dbgScope))
	g.dbgLoc = id
}

func (g *llvmGen) emitDebugEpilogue() {
	for _, line := range g.debugMeta {
		g.emit("%s", line)
	}
}
