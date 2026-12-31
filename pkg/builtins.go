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
		"assert", "exit", "float", "free", "input", "int", "log",
		"panic", "print", "rand", "rand_range", "randi", "randf", "read_json", "sleep", "str",
		"typeof", "write_json", "f32",
		// concurrency: joins every task spawned by the current function
		"ahoy_wait",
		// concurrency introspection: outstanding count, group snapshot
		"ahoy_task_count", "ahoy_tasks",
		// user-level synchronization primitives
		"mutex_new", "mutex_lock", "mutex_unlock", "mutex_trylock", "mutex_free",
		"atomic_new", "atomic_load", "atomic_store", "atomic_add", "atomic_sub",
		"atomic_exchange", "atomic_compare_exchange", "atomic_free",
		"channel_new", "channel_send", "channel_try_send", "channel_recv",
		"channel_try_recv", "channel_last", "channel_close", "channel_len",
		"channel_is_closed", "channel_free",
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
		// FNV-1a string hash (masked positive); promoted from atoy glue.h
		"str_hash",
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
		"scene_alloc", "scene_calloc",
		"ptr_u8_at", "ptr_set_u8", "ptr_i32_at", "ptr_set_i32",
		"ptr_i16_at", "ptr_set_i16", "ptr_u16_at", "ptr_set_u16", "ptr_u32_at", "ptr_set_u32",
		"ptr_i64_at", "ptr_set_i64", "ptr_u64_at", "ptr_set_u64", "ptr_f64_at", "ptr_set_f64",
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

	// Call-only helpers: dbg(x) returns x and logs its source/value to
	// stderr; test_seed() is the AHOY_TEST_SEED value for seeded test runs.
	builtinCallNames["dbg"] = true
	builtinCallNames["test_seed"] = true

	// Explicit checked-arithmetic builtins (15.6): checked_add for int plus
	// checked_<op>_<width> for i8/u8/i16/u16/i32/u32/i64/u64.
	for _, op := range []string{"add", "sub", "mul", "div", "mod"} {
		for _, suffix := range []string{"", "_int", "_i8", "_u8", "_i16", "_u16", "_i32", "_u32", "_i64", "_u64"} {
			name := "checked_" + op + suffix
			builtinCallNames[name] = true
			builtinMethodNames[name] = true
		}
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
		"codepoint_len", "codepoint_at", "codepoint_slice",
		"grapheme_len", "grapheme_at", "grapheme_slice", "graphemes",
		"reverse_graphemes", "is_valid_utf8", "upper_unicode", "lower_unicode",
	} {
		builtinMethodNames[name] = true
		builtinCallNames[name] = true
	}

	// Handled directly by the code generator rather than by stdlib.go.
	for _, name := range []string{
		"ahoy",      // task spawn keyword (print shorthand was removed; use print)
		"sprintf",   // C (dynamic sizing; see format)
		"format",    // safe dynamic formatter (snprintf probe + malloc)
		"from_code", // UTF-8 encode of a codepoint (Tier-3 Feature 2)
		"malloc",    // C
		"strdup",    // C (glibc/POSIX; converter preserve spelling)
		"strndup",   // C
		"realloc",   // C (converter preserve-mode spelling)
		"calloc",    // C (converter preserve-mode spelling)
		"sizeof",    // type/expression size in bytes (converter + systems code)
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

	// Standard C library passthroughs: the checker accepts the call and
	// the code generator emits it by name; prototypes come from the
	// system headers the program imports (the C header parser cannot
	// reliably extract them from glibc headers). This is also what the
	// C converter relies on for preserve-mode output. Only names with
	// no Ahoy stdlib meaning belong here.
	for _, name := range []string{
		// string.h / memory
		"strlen", "strcpy", "strncpy", "strcat", "strncat", "strcmp", "strncmp",
		"strchr", "strrchr", "strstr", "strtok", "strspn", "strcspn", "strpbrk",
		"memcpy", "memmove", "memset", "memcmp", "memchr",
		// stdio.h
		"fopen", "fclose", "fread", "fwrite", "fseek", "ftell", "rewind",
		"feof", "ferror", "perror", "getchar", "putchar", "fgetc", "fputc",
		"fgets", "fputs", "puts", "fprintf", "printf", "snprintf", "vfprintf", "vsnprintf", "vprintf", "fflush",
		"getc", "putc", "ungetc", "gets", "scanf", "fscanf", "sscanf",
		"remove", "rename", "tmpfile",
		// stdlib.h
		"abort", "atoi", "atol", "atoll", "atof", "strtol", "strtoul", "strtoll",
		"strtoull", "strtod", "qsort", "bsearch", "rand", "srand", "abs", "labs",
		"exit", "atexit", "getenv", "system", "div", "ldiv",
		// math.h
		"pow", "sqrt", "cbrt", "sin", "cos", "tan", "asin", "acos", "atan", "atan2",
		"sinh", "cosh", "tanh", "exp", "log", "log10", "log2", "floor", "ceil",
		"fabs", "fmod", "rint", "round", "trunc", "hypot", "fmax", "fmin",
		// assert.h (glibc's assert macro expansion calls this; the
		// prototype comes from the assert.h codegen always includes)
		"__assert_fail",
		// time.h / ctype.h
		"time", "clock", "difftime", "mktime", "strftime", "gmtime", "localtime",
		"ctime", "asctime", "isalpha", "isdigit", "isspace", "isalnum", "isupper",
		"islower", "toupper", "tolower", "isprint", "iscntrl", "ispunct", "isxdigit",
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
