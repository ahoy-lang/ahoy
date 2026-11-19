package ahoy

// Stdlib namespaces. These are compile-time call prefixes, not packages: no
// import is needed. Bare forms (tan, fs_exists, rand_range, ...) keep working
// so existing code is unaffected; the namespaced forms exist mainly so tools
// can offer useful completion and so call sites say where a function comes
// from.
//
// Common operations (print, len, casts, string/array methods) deliberately
// stay un-namespaced.

var stdlibNamespaceFunctions = map[string]map[string]string{
	"math": {
		"abs": "abs", "min": "min", "max": "max", "clamp": "clamp",
		"lerp": "lerp", "sign": "sign", "floor": "floor", "ceil": "ceil",
		"round": "round", "sqrt": "sqrt", "pow": "pow", "hypot": "hypot",
		"mod": "mod", "sin": "sin", "cos": "cos", "tan": "tan",
		"asin": "asin", "acos": "acos", "atan": "atan", "atan2": "atan2",
		"fmod": "fmod", "ln": "ln", "exp": "exp",
		"rect_contains": "rect_contains", "rect_intersects": "rect_intersects",
	},
	"time": {
		"now": "time_now", "ms": "clock_ms", "string": "clock_string",
		"format": "time_format", "sleep": "sleep",
	},
	"file": {
		"exists": "fs_exists", "is_dir": "fs_is_dir", "mkdir": "fs_mkdir",
		"mkdirp": "fs_mkdirp", "write": "fs_write", "remove": "fs_remove",
		"copy": "fs_copy", "rename": "fs_rename", "list": "fs_list",
		"mtime": "fs_mtime", "read_text": "fs_read_text",
		"read_bytes": "fs_read_bytes", "write_bytes": "fs_write_bytes",
		"join": "path_join", "parent": "path_parent", "name": "path_name",
		"ends_with": "path_ends_with",
	},
	"os": {
		"cwd": "cwd", "exe_dir": "exe_dir", "spawn": "spawn_detached",
		"capture": "exec_capture", "getenv": "env_get",
		"pid_alive": "pid_alive", "kill": "proc_kill",
		"open_folder": "open_folder", "errno": "errno",
		"errno_str": "errno_str", "exit": "exit",
	},
	"rand": {
		"int": "rand", "rand_int": "rand", "range": "rand_range",
	},
}

// StdlibNamespaceFunction resolves `ns.method` to the canonical stdlib name.
func StdlibNamespaceFunction(ns, method string) (string, bool) {
	members, ok := stdlibNamespaceFunctions[ns]
	if !ok {
		return "", false
	}
	name, ok := members[method]
	return name, ok
}

// IsStdlibNamespace reports whether name is a known compile-time namespace.
func IsStdlibNamespace(name string) bool {
	if name == "reflect" {
		return true
	}
	_, ok := stdlibNamespaceFunctions[name]
	return ok
}

// StdlibNamespaceMembers returns the member -> canonical name map for a
// namespace. Used by tools for completion; callers must not mutate it.
func StdlibNamespaceMembers(ns string) map[string]string {
	members, ok := stdlibNamespaceFunctions[ns]
	if !ok {
		return nil
	}
	return members
}

// StdlibNamespaces lists the namespaces in a stable order for tooling.
func StdlibNamespaces() []string {
	return []string{"math", "time", "file", "os", "rand"}
}
