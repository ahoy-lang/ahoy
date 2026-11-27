package main

import "ahoy"

// The formatter lives in the shared ahoy package so the compiler (`-format`),
// its tests, and the language server all run exactly the same implementation.
// See ahoy/pkg/formatter.go for the rules and FormatOptions.

// formatterOptions is the style used by the -format path. The -format-width,
// -format-loop-width and -format-switch-width flags overwrite the width fields
// before formatting.
var formatterOptions = ahoy.DefaultFormatOptions()

func formatSource(source string) string {
	return formatSourceWithOptions(source, formatterOptions)
}

func formatSourceWithOptions(source string, options ahoy.FormatOptions) string {
	return ahoy.FormatSourceWithOptions(source, options)
}
