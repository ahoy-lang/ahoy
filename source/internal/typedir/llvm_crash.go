package typedir

import "fmt"

// LLVM crash-location support mirrors the C11 backend's __ahoy_file/line/func
// stores and signal report. The values live in module globals updated at every
// source statement so a signal handler can name the Ahoy location.

func (g *llvmGen) crashString(value string) string {
	if name, ok := g.crashStrings[value]; ok {
		return name
	}
	name := fmt.Sprintf(".ahoy_crash_str%d", len(g.crashStrings))
	g.crashStrings[value] = name
	g.emit("@%s = private unnamed_addr constant [%d x i8] c\"%s\\00\", align 1",
		name, len(value)+1, llvmEscape(value))
	return name
}

func (g *llvmGen) emitCrashRuntime(program *Program) {
	file := program.SourceFile
	if file == "" {
		file = "program.ahoy"
	}
	g.crashFileGlobal = g.crashString(file)
	g.crashFuncGlobal = g.crashString("main")
	g.emit("@__ahoy_file = global ptr @%s, align 8", g.crashFileGlobal)
	g.emit("@__ahoy_line = global i32 0, align 4")
	g.emit("@__ahoy_func = global ptr @%s, align 8", g.crashFuncGlobal)
	crashFmt := "\nCRASH at %s:%d in %s\n\x00"
	g.emit("@.ahoy_crash_fmt = private unnamed_addr constant [%d x i8] c\"%s\", align 1", len(crashFmt), llvmEscape(crashFmt))
	g.emit("declare ptr @stderr()")
	g.emit("declare i32 @fprintf(ptr, ptr, ...)")
	g.emit("declare ptr @signal(i32, ptr)")
	g.emit("define void @ahoy_crash_handler(i32 %%sig) {")
	g.emit("entry:")
	g.emit("%%f = load ptr, ptr @__ahoy_file, align 8")
	g.emit("%%l = load i32, ptr @__ahoy_line, align 4")
	g.emit("%%fn = load ptr, ptr @__ahoy_func, align 8")
	g.emit("%%err = call ptr @stderr()")
	g.emit("call i32 (ptr, ptr, ...) @fprintf(ptr %%err, ptr @.ahoy_crash_fmt, ptr %%f, i32 %%l, ptr %%fn)")
	g.emit("ret void")
	g.emit("}")
	g.emit("define void @ahoy_setup_signal_handlers() {")
	g.emit("entry:")
	for _, sig := range []int{11, 6, 8, 4} { // SIGSEGV, SIGABRT, SIGFPE, SIGILL
		g.emit("%%h%d = call ptr @signal(i32 %d, ptr @ahoy_crash_handler)", sig, sig)
	}
	g.emit("ret void")
	g.emit("}")
	g.emit("")
}

func (g *llvmGen) emitCrashLocation(pos Position, funcName string) {
	funcGlobal := g.crashFuncGlobal
	if _, ok := g.crashStrings[funcName]; !ok {
		funcGlobal = g.crashString(funcName)
	} else {
		funcGlobal = g.crashStrings[funcName]
	}
	g.emit("store ptr @%s, ptr @__ahoy_file, align 8", g.crashFileGlobal)
	g.emit("store i32 %d, ptr @__ahoy_line, align 4", pos.Line)
	g.emit("store ptr @%s, ptr @__ahoy_func, align 8", funcGlobal)
}
