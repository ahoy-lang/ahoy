package ahoy

// Stdlib namespaces. These are compile-time call prefixes, not packages: no
// import is needed. Bare forms (tan, fs_exists, rand_range, ...) keep working
// so existing code is unaffected; the namespaced forms exist mainly so tools
// can offer useful completion and so call sites say where a function comes
// from.
//
// Existing groups keep their own namespaces: math.*, time.*, file.*, os.*,
// rand.*. Built-ins that have no group of their own and are not used on every
// line live under std.* (std.read_json, std.sb_add, std.ptr_u8_at, ...).
// Common operations (print, len, free, assert, casts) deliberately stay
// un-namespaced.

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
	// Ungrouped built-ins: useful, but not so common that they need a bare
	// name in every file. The std prefix keeps the global namespace clear and
	// gives editors one discoverable completion list.
	"std": {
		"input": "input", "log": "log", "panic": "panic",
		"str": "str", "typeof": "typeof",
		"read_json": "read_json", "write_json": "write_json",
		"buffer": "buffer", "buffer_int": "buffer_int", "grow": "grow",
		"to_bytes": "to_bytes", "from_bytes": "from_bytes",
		"from_bytes_int": "from_bytes_int", "from_bytes_ok": "from_bytes_ok",
		"bytes_to_string": "bytes_to_string",
		"string_to_bytes": "string_to_bytes",
		"from_code":       "from_code",
		"clipboard_set":   "clipboard_set",
		"shell_quote":     "shell_quote",
		"sb_new":          "sb_new", "sb_add": "sb_add",
		"sb_add_int": "sb_add_int", "sb_add_float": "sb_add_float",
		"sb_text": "sb_text", "sb_length": "sb_length",
		"sb_clear": "sb_clear", "sb_free": "sb_free", "sb_save": "sb_save",
		"ptr_u8_at": "ptr_u8_at", "ptr_set_u8": "ptr_set_u8",
		"ptr_i32_at": "ptr_i32_at", "ptr_set_i32": "ptr_set_i32",
		"ptr_f32_at": "ptr_f32_at", "ptr_set_f32": "ptr_set_f32",
		"ptr_str_at": "ptr_str_at",
		"ahoy_wait":  "ahoy_wait", "ahoy_task_count": "ahoy_task_count",
		"ahoy_tasks": "ahoy_tasks", "jobs": "jobs",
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
	return []string{"math", "time", "file", "os", "rand", "std"}
}

// StdlibNamespaceFromNode reconstructs a dotted namespace path from an
// identifier/member-access chain. The std namespace is currently flat
// (`std.sb_add`), but the helper keeps nested paths working for future groups.
func StdlibNamespaceFromNode(node *ASTNode) string {
	if node == nil {
		return ""
	}
	switch node.Type {
	case NODE_IDENTIFIER:
		return node.Value
	case NODE_MEMBER_ACCESS, NODE_STATIC_MEMBER_ACCESS:
		if node.Value == "" || len(node.Children) != 1 {
			return ""
		}
		parent := StdlibNamespaceFromNode(node.Children[0])
		if parent == "" {
			return ""
		}
		return parent + "." + node.Value
	}
	return ""
}
