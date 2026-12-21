package main

import (
	"bufio"
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// runReplCommand implements `ahoy repl`: a persistent compile-and-run
// scratchpad. The session source is rebuilt and executed after every input
// line, so declarations stay in scope exactly as they do in a program. A line
// that fails to compile is rolled back and reported.
func runReplCommand(args []string) int {
	fs := flag.NewFlagSet("ahoy repl", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	_ = fs.Bool("quiet", false, "accepted for symmetry with compile flags")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "ahoy repl: %v\n", err)
		return 1
	}
	tmp, err := os.MkdirTemp("", "ahoy-repl-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "ahoy repl: %v\n", err)
		return 1
	}
	defer os.RemoveAll(tmp)

	var imports []string
	var body []string
	var loaded string
	if fs.NArg() > 0 {
		loaded = fs.Arg(0)
		if err := loadReplSource(loaded, &imports, &body); err != nil {
			fmt.Fprintf(os.Stderr, "ahoy repl: %v\n", err)
			return 1
		}
		fmt.Printf("Loaded %s (%d statements)\n", loaded, len(body))
	}
	fmt.Println("Ahoy REPL — type :help for commands; :quit to exit")
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for {
		fmt.Print("ahoy> ")
		if !scanner.Scan() {
			fmt.Println()
			break
		}
		line := strings.TrimRight(scanner.Text(), "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		switch trimmed {
		case ":quit", ":q", ":exit":
			return 0
		case ":help", ":h", ":?":
			fmt.Println("  :quit              leave the REPL")
			fmt.Println("  :reset             clear all accumulated statements")
			fmt.Println("  :show              print the generated session program")
			fmt.Println("  :load FILE.ahoy    load imports and main-body statements from a file")
			fmt.Println("  import \"path\"      add an import at the top of the session")
			fmt.Println("  <statement>        execute (bare expressions are printed)")
			continue
		case ":reset":
			imports = nil
			body = nil
			fmt.Println("session cleared")
			continue
		case ":show":
			fmt.Println(buildReplProgram(imports, body))
			continue
		}
		if strings.HasPrefix(trimmed, ":load ") {
			path := strings.TrimSpace(strings.TrimPrefix(trimmed, ":load "))
			if err := loadReplSource(path, &imports, &body); err != nil {
				fmt.Fprintf(os.Stderr, "ahoy repl: %v\n", err)
				continue
			}
			if out, ok := compileAndRunRepl(exe, tmp, imports, body); ok {
				fmt.Print(out)
			}
			continue
		}
		if strings.HasPrefix(trimmed, "import ") {
			imports = append(imports, trimmed)
		} else {
			body = append(body, transformReplLine(trimmed))
		}
		out, ok := compileAndRunRepl(exe, tmp, imports, body)
		if !ok {
			if strings.HasPrefix(trimmed, "import ") {
				imports = imports[:len(imports)-1]
			} else {
				body = body[:len(body)-1]
			}
			fmt.Fprint(os.Stderr, out)
			continue
		}
		fmt.Print(out)
	}
	return 0
}

func transformReplLine(line string) string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return line
	}
	if strings.HasPrefix(trimmed, "?") {
		return trimmed
	}
	// Statements with declarations/assignments/control flow execute as-is.
	if strings.Contains(trimmed, "=") || strings.HasPrefix(trimmed, "print ") ||
		strings.HasPrefix(trimmed, "print(") || strings.HasPrefix(trimmed, "log ") ||
		strings.HasPrefix(trimmed, "if ") || strings.HasPrefix(trimmed, "loop ") ||
		strings.HasPrefix(trimmed, "return ") || strings.HasPrefix(trimmed, "@") ||
		strings.HasPrefix(trimmed, "assert(") || strings.HasPrefix(trimmed, "ahoy ") ||
		strings.HasPrefix(trimmed, "defer ") || strings.HasPrefix(trimmed, "guard ") ||
		strings.HasPrefix(trimmed, "switch ") || strings.HasPrefix(trimmed, "when ") {
		return trimmed
	}
	return "print(" + trimmed + ")"
}

func buildReplProgram(imports, body []string) string {
	var b strings.Builder
	b.WriteString("program ahoy_repl\n")
	for _, imp := range imports {
		b.WriteString(imp)
		b.WriteByte('\n')
	}
	b.WriteString("\n@ main || do\n")
	for _, line := range body {
		for _, part := range strings.Split(line, "\n") {
			b.WriteString("  ")
			b.WriteString(part)
			b.WriteByte('\n')
		}
	}
	b.WriteString("$\n")
	return b.String()
}

func loadReplSource(path string, imports, body *[]string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	inMain := false
	for _, raw := range lines {
		trim := strings.TrimSpace(raw)
		if !inMain {
			if strings.HasPrefix(trim, "import ") {
				*imports = append(*imports, trim)
			}
			if strings.HasPrefix(trim, "@ main") {
				inMain = true
			}
			continue
		}
		if trim == "$" {
			break
		}
		if trim == "" {
			continue
		}
		*body = append(*body, trim)
	}
	if !inMain {
		return fmt.Errorf("%s has no @ main block to load", path)
	}
	return nil
}

func compileAndRunRepl(exe, tmp string, imports, body []string) (string, bool) {
	src := buildReplProgram(imports, body)
	srcPath := filepath.Join(tmp, "repl.ahoy")
	if err := os.WriteFile(srcPath, []byte(src), 0644); err != nil {
		return err.Error() + "\n", false
	}
	bin := filepath.Join(tmp, "replbin")
	compile := exec.Command(exe, "-f", srcPath, "-no-run", "-quiet", "-output-dir", tmp, "-o", "replbin")
	var cout bytes.Buffer
	compile.Stdout = &cout
	compile.Stderr = &cout
	if err := compile.Run(); err != nil {
		return strings.TrimSpace(cout.String()) + "\n", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	run := exec.CommandContext(ctx, bin)
	var out bytes.Buffer
	run.Stdout = &out
	run.Stderr = &out
	err := run.Run()
	text := out.String()
	if ctx.Err() == context.DeadlineExceeded {
		return text + "[repl: timed out after 10s]\n", true
	}
	if err != nil {
		text += fmt.Sprintf("[exit status %v]\n", err)
	}
	return text, true
}
