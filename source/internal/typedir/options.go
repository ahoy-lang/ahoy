package typedir

// RuntimeOptions are compiler flags that change emitted code without changing
// the lowered IR. The compiler sets them before emission; the C11 preamble
// records them so function-cache keys change with the flags.
type RuntimeOptions struct {
	Dbg          bool
	CheckedArith bool
}

// defaultRuntimeOptions keeps direct EmitC11 users (tests, tools) in debug
// mode with unchecked arithmetic, matching the legacy backend defaults.
var runtimeOptions = RuntimeOptions{Dbg: true}

// SetRuntimeOptions sets the emission flags for subsequent C11 emission.
func SetRuntimeOptions(opts RuntimeOptions) { runtimeOptions = opts }

// CurrentRuntimeOptions returns the active emission flags.
func CurrentRuntimeOptions() RuntimeOptions { return runtimeOptions }
