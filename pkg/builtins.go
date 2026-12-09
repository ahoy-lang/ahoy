package ahoy

// Names that resolve without being declared in the program under compilation.
//
// The authoritative registry for code generation is source/stdlib.go; this is
// the name set the front end resolves against when checking calls. A test in
// source/stdlib_test.go asserts the two agree, so adding a stdlib function
// cannot silently make the checker reject calls to it.
//
// The set is deliberately permissive: a name that is accepted here but is not
// really callable costs a missed diagnostic, whereas a name that is missing
// here turns working code into a build failure.

// builtinCallNames may be used as a bare call: name(args)
var builtinCallNames = map[string]bool{}

// builtinMethodNames may be used with method syntax: value.name(args)
var builtinMethodNames = map[string]bool{}

func init() {
	// stdlib.go, Category "builtin".
	for _, name := range []string{
		"assert", "exit", "float", "free", "input", "int", "len", "log",
		"panic", "print", "rand", "rand_range", "randi", "randf", "read_json", "sleep", "str",
		"typeof", "write_json", "f32",
		// concurrency: joins every task spawned by the current function
		"ahoy_wait",
		// concurrency introspection: outstanding count, group snapshot
		"ahoy_task_count", "ahoy_tasks",
		// fixed-width integer casts: i64(x), u32(x), ...
		"i8", "u8", "i16", "u16", "i32", "u32", "i64", "u64",
		// job system
		"jobs",
		// math and geometry
		"abs", "min", "max", "clamp", "lerp", "sign", "floor", "ceil",
		"round", "sqrt", "pow", "hypot", "mod",
		"sin", "cos", "tan", "asin", "acos", "atan", "atan2",
		"fmod", "ln", "exp",
		// monotonic clock (seconds since program start)
		"time_now",
		"rect_contains", "rect_intersects",
		// paths, filesystem, clock/place, processes
		"path_join", "path_parent", "path_name", "path_ends_with",
		"fs_exists", "fs_is_dir", "fs_mkdir", "fs_mkdirp", "fs_write",
		"fs_remove", "fs_copy", "fs_rename", "fs_list", "fs_mtime",
		"fs_read_text", "fs_read_bytes", "fs_write_bytes",
		"bytes_to_string", "string_to_bytes",
		"exec_capture", "shell_quote", "clipboard_set",
		"env_get",
		// command line: argc() and argv(i) read the real C main() arguments
		"argc", "argv",
		// Go-style flag package (define, parse, read by name)
		"flags_str", "flags_int", "flags_bool", "flags_float",
		"flags_parse", "flags_get_str", "flags_get_int", "flags_get_bool",
		"flags_get_float", "flags_arg", "flags_narg", "flags_args",
		"flags_usage",
		// compiler-friendly arenas: bump allocation with bulk reset/marks
		"compiler_arena", "arena_new", "arena_alloc", "arena_calloc",
		"arena_realloc", "arena_reset", "arena_destroy",
		"arena_mark", "arena_rewind", "arena_high_water",
		"ptr_u8_at", "ptr_set_u8", "ptr_i32_at", "ptr_set_i32",
		"ptr_f32_at", "ptr_set_f32", "ptr_str_at",
		"sb_new", "sb_add", "sb_add_int", "sb_add_float",
		"sb_text", "sb_length", "sb_clear", "sb_free", "sb_save",
		"clock_string", "clock_ms", "cwd", "exe_dir",
		"spawn_detached", "pid_alive", "proc_kill", "open_folder",
		"open_file", // (array[string], error): lines of a text file
		// stats.*
		"stats_mean", "stats_median", "stats_mode", "stats_head",
		// low-level OS errors for user-authored syscalls (Tier-3 Feature 1)
		"errno", "errno_str",
		// wall-clock formatting (strftime wrapper; complements clock_string)
		"time_format",
		// flat POD buffer constructor: buffer(n) -> buffer[f32]
		"buffer",
		// int-lane buffer constructor: buffer_int(n) -> buffer[int]
		"buffer_int",
		// buffer growth (realloc-copy): grow(buf, n) -> same buffer type
		"grow",
		// verified-load serialization (flat values): to_bytes(buf),
		// from_bytes(bytes), from_bytes_int(bytes), from_bytes_ok(bytes)
		"to_bytes", "from_bytes", "from_bytes_int", "from_bytes_ok",
	} {
		builtinCallNames[name] = true
		builtinMethodNames[name] = true
	}

	// Job pool methods: p.submit(fn, arg), p.wait(job), p.stop()
	for _, name := range []string{"submit", "wait", "stop"} {
		builtinMethodNames[name] = true
	}

	// stdlib.go array/dict/string methods, callable with method syntax and
	// tolerated as bare calls.
	for _, name := range []string{
		// array
		"length", "push", "pop", "total", "has", "sort", "sort_strings", "sort_by", "reverse", "shuffle",
		"pick", "fill", "remove", "dup", "dupe", "clear", "size",
		"slice", "index_of", "find", "reduce", "insert", "join", "append", "erase",
		// dict
		"has_all", "get", "remove", "delete", "keys", "values", "stable_sort", "merge",
		// string
		"upper", "lower", "replace", "contains", "contains_ci", "strip", "count", "lpad",
		"rpad", "pad", "match", "get_file", "camel_case", "snake_case",
		"pascal_case", "kebab_case", "split",
		// byte-level UTF-8-safe editing (Tier-3 Feature 2)
		"byte_at", "byte_len", "byte_slice", "prefix",
		"insert_at", "delete_range", "utf8_len",
	} {
		builtinMethodNames[name] = true
		builtinCallNames[name] = true
	}

	// Handled directly by the code generator rather than by stdlib.go.
	for _, name := range []string{
		"ahoy",      // alias for print
		"sprintf",   // C (dynamic sizing; see format)
		"format",    // safe dynamic formatter (snprintf probe + malloc)
		"from_code", // UTF-8 encode of a codepoint (Tier-3 Feature 2)
		"malloc",    // C
		"char",      // cast
		"string",    // cast
		"map",       // collection pipeline
		"filter",
		// no "each": a lambda body is a pure expression (calls do not
		// parse there), so each could only silently do nothing. A missing
		// name is a clean "no method" error instead of a C link error.
		"reduce",
		"any",
		"all",
		"find",
		"index_of",
		"slice",
		"append",
		"insert",
		"erase",
		"join",
		"type",                  // value.type property
		"dump_struct",           // debug helper
		"ahoy_scene_arena_swap", // runtime: double-buffer scene arena swap
	} {
		builtinCallNames[name] = true
		builtinMethodNames[name] = true
	}

	// Compile-time reflection. These fold to literals in the generated C and
	// are usable in `when` conditions and ordinary expressions.
	for _, name := range []string{
		"type_name",     // type_name(x) -> string literal
		"field_count",   // field_count(T) -> int literal
		"field_name",    // field_name(T, i) -> string literal
		"field_type",    // field_type(T, i) -> string literal
		"member_count",  // member_count(E) -> int literal
		"member_name",   // member_name(E, i) -> string literal
		"variant_count", // variant_count(S) -> int literal (sum types)
		"variant_name",  // variant_name(S, i) -> string literal
	} {
		builtinCallNames[name] = true
		builtinMethodNames[name] = true
	}

	// JSON helpers emitted by the code generator.
	for _, name := range []string{
		"ahoy_json_string", "ahoy_json_number", "ahoy_json_int",
		"ahoy_json_bool", "ahoy_json_get", "ahoy_json_get_index", "ahoy_json_len", "ahoy_json_key_at",
	} {
		builtinCallNames[name] = true
		builtinMethodNames[name] = true
	}
}

// ReflectionReturnType gives the static result type of a compile-time
// reflection builtin, or "" for other names. Both the checker (declaration
// inference) and codegen (format selection) use it so a folded literal gets
// the C type its value actually has.
func ReflectionReturnType(name string) string {
	switch name {
	case "type_name", "field_name", "field_type", "member_name", "variant_name":
		return "string"
	case "field_count", "member_count", "variant_count":
		return "int"
	}
	return ""
}

// IsBuiltinCallName reports whether name is callable as a bare call.
func IsBuiltinCallName(name string) bool { return builtinCallNames[name] }

// IsBuiltinMethodName reports whether name is callable with method syntax.
func IsBuiltinMethodName(name string) bool { return builtinMethodNames[name] }

// builtinFallibleNames are stdlib builtins whose last result is an `error`.
// The backend registry in source/stdlib.go declares the same shape; the front
// end needs its own copy because source imports pkg, not the other way round.
// Keep the two in sync when adding a fallible builtin.
var builtinFallibleNames = map[string]bool{
	"read_json": true, // (json, error)
	"open_file": true, // (array[string], error)
}

// IsBuiltinFallible reports whether a builtin returns (value, error).
func IsBuiltinFallible(name string) bool { return builtinFallibleNames[name] }
