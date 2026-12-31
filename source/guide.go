package main

import (
	"embed"
	"flag"
	"fmt"
	"os"
	"strings"
)

// guideFS carries the prose reference docs so an installed compiler is
// self-describing: `ahoy guide` works without a checkout. The copies under
// source/guide are checked against ahoy/docs and the repo llms.txt by
// guide_sync_test.go.
//
//go:embed guide
var guideFS embed.FS

type guideTopic struct {
	Name    string
	File    string
	Summary string
}

var guideTopics = []guideTopic{
	{Name: "llms", File: "llms.txt", Summary: "compact one-file language reference (the default)"},
	{Name: "quickstart", File: "QUICKSTART.md", Summary: "first program, syntax tour, where to go next"},
	{Name: "testing", File: "TESTING.md", Summary: "ahoy test directives, seeds, tags, flags and exit codes"},
	{Name: "style", File: "STYLE_GUIDE.md", Summary: "formatting, naming and idiomatic Ahoy"},
	{Name: "errors", File: "ERROR_HANDLING.md", Summary: "(value, error) convention, guard, where to check"},
	{Name: "builtins", File: "BUILTINS.md", Summary: "builtin functions and methods"},
	{Name: "memory", File: "MEMORY_MODEL.md", Summary: "scope ownership, when values are freed, .dupe() rules"},
	{Name: "ownership", File: "MEMORY_OWNERSHIP.md", Summary: "compiler-side ownership implementation notes"},
	{Name: "compiletime", File: "COMPILETIME.md", Summary: "#if, compile-time reflection and sum types"},
	{Name: "constants", File: "CONSTANTS.md", Summary: "constants, typed constants and folding"},
	{Name: "methods", File: "METHODS.md", Summary: "receiver methods and associated functions"},
	{Name: "enums", File: "ENUMS.md", Summary: "enums and switch"},
	{Name: "switch", File: "SWITCH_STATEMENT.md", Summary: "switch statement and expression"},
	{Name: "arithmetic", File: "ARITHMETIC.md", Summary: "integer widths, conversions and operators"},
	{Name: "generics", File: "GENERICS.md", Summary: "generic functions and monomorphization"},
	{Name: "contracts", File: "CONTRACTS_VIEWS_SOA.md", Summary: "contracts (vtables), view[T] and struct:soa"},
	{Name: "spec", File: "SPEC_CORE.md", Summary: "core language specification"},
	{Name: "print", File: "PRINT_STATEMENTS.md", Summary: "print, f-strings and output rules"},
	{Name: "editions", File: "EDITIONS.md", Summary: "language editions and removed spellings"},
	{Name: "manifest", File: "MANIFEST.md", Summary: "ahoy.toml, dependencies, lockfile and registries"},
	{Name: "profiling", File: "PROFILING.md", Summary: "CPU profiling"},
	{Name: "alloc", File: "ALLOC_SAFETY_PROFILE.md", Summary: "allocation safety profile"},
	{Name: "ffi", File: "FFI_RETAIN_LIST.md", Summary: "FFI retain/free rules"},
}

// guideAliases maps short spellings to topics.
var guideAliases = map[string]string{
	"error":        "errors",
	"doc":          "llms",
	"reference":    "llms",
	"views":        "contracts",
	"soa":          "contracts",
	"alloc_safety": "alloc",
	"retain":       "ffi",
}

func guideContent(file string) (string, error) {
	data, err := guideFS.ReadFile("guide/" + file)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func guideTopicNames() string {
	names := make([]string, 0, len(guideTopics))
	for _, t := range guideTopics {
		names = append(names, t.Name)
	}
	return strings.Join(names, ", ")
}

func runGuideCommand(args []string) int {
	fs := flag.NewFlagSet("ahoy guide", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	list := fs.Bool("list", false, "list available topics")
	if err := fs.Parse(reorderFlags(args, map[string]bool{})); err != nil {
		return 2
	}
	if *list {
		for _, t := range guideTopics {
			fmt.Printf("%-14s %s\n", t.Name, t.Summary)
		}
		return 0
	}
	name := "llms"
	if rest := fs.Args(); len(rest) > 0 {
		name = strings.ToLower(strings.TrimSpace(rest[0]))
	}
	if alias, ok := guideAliases[name]; ok {
		name = alias
	}
	for _, t := range guideTopics {
		if t.Name == name {
			text, err := guideContent(t.File)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ahoy guide: %v\n", err)
				return 1
			}
			fmt.Print(text)
			return 0
		}
	}
	var matches []guideTopic
	for _, t := range guideTopics {
		if strings.HasPrefix(t.Name, name) || strings.Contains(t.Name, name) {
			matches = append(matches, t)
		}
	}
	if len(matches) == 1 {
		text, err := guideContent(matches[0].File)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ahoy guide: %v\n", err)
			return 1
		}
		fmt.Print(text)
		return 0
	}
	fmt.Fprintf(os.Stderr, "ahoy guide: unknown topic %q\n", name)
	fmt.Fprintf(os.Stderr, "topics: %s\n", guideTopicNames())
	fmt.Fprintln(os.Stderr, "run `ahoy guide --list` for summaries")
	return 2
}
